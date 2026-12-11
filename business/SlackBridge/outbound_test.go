package business

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/SlackBridge"
	"github.com/google/uuid"
)

// slackCalls counts the fake Slack's calls by method, a reply's under
// "chat.postMessage?thread_ts=<ts>".
type slackCalls struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *slackCalls) to(method string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[method]
}

// bridgeWith points the bridge at a fake Slack and one linked channel, and
// reads its record of a post through read (a test may set recordSent after).
// It returns the calls the bridge made to Slack, the post, and a
// post.created for it.
func bridgeWith(t *testing.T, read func(uuid.UUID) (*model.Message, error)) (*slackCalls, uuid.UUID, map[string]interface{}) {
	t.Helper()
	calls := &slackCalls{n: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/")
		if ts := r.FormValue("thread_ts"); ts != "" {
			key += "?thread_ts=" + ts
		}
		calls.mu.Lock()
		calls.n[key]++
		calls.mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true,"ts":"123.456"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(PointAtSlackForTest(srv.URL + "/"))

	channel, post, creator := uuid.New(), uuid.New(), uuid.New()
	withState(t, &state{token: "xoxb-t", byChannel: map[uuid.UUID]model.Link{
		channel: {SlackChannelID: "C1", SlackChannelName: "launch", ChannelUUID: channel, CreatedBy: &creator},
	}})
	pText, pBridged, pRecord, pForget, pReads, pWait := postText, bridgedPost, recordSent, forgetSent, readsChannel, bridgedWait
	t.Cleanup(func() {
		postText, bridgedPost, recordSent, forgetSent, readsChannel, bridgedWait = pText, pBridged, pRecord, pForget, pReads, pWait
	})
	readsChannel = func(context.Context, string, string) (bool, error) { return true, nil }
	postText = func(context.Context, string) (*dgraphStruct.DgraphPost, error) {
		return &dgraphStruct.DgraphPost{Text: "<p>the plan</p>"}, nil
	}
	bridgedPost = func(_ context.Context, id uuid.UUID) (*model.Message, error) { return read(id) }
	recordSent = func(context.Context, model.Message) error { return nil }
	forgetSent = func(context.Context, string, string) error { return nil }
	bridgedWait = 0

	data := map[string]interface{}{"channel_id": channel.String(), "post_id": post.String(), "event_id": uuid.NewString(), "author_name": "Priya"}
	return calls, post, data
}

// failingFor is a read of the bridge's record that fails its first n times,
// then answers rec; it counts every read.
func failingFor(n int32, rec *model.Message) (func(uuid.UUID) (*model.Message, error), *int32) {
	reads := new(int32)
	return func(uuid.UUID) (*model.Message, error) {
		if atomic.AddInt32(reads, 1) <= n {
			return nil, errors.New("pg: connection reset")
		}
		return rec, nil
	}, reads
}

// captureLogs points the default logger at a buffer for one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// failedReadLine is the bridge's last "couldn't be read" line in logs, or "".
func failedReadLine(logs *bytes.Buffer) string {
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, "SlackBridge outbound") && strings.Contains(l, "couldn't be read") {
			line = l
		}
	}
	return line
}

// slack-23 H1: a message's events run again until they are queued (the
// outbox's events sink), so the bridge hears the same post.created more than
// once; it posts the post to Slack once, and a run after that finds it posted.
func TestTheBridgePostsAnEventOnce(t *testing.T) {
	var mu sync.Mutex
	sent := map[uuid.UUID]*model.Message{}
	calls, _, data := bridgeWith(t, func(id uuid.UUID) (*model.Message, error) {
		mu.Lock()
		defer mu.Unlock()
		return sent[id], nil
	})
	recordSent = func(_ context.Context, m model.Message) error {
		mu.Lock()
		defer mu.Unlock()
		if m.CommentUUID == nil && m.PostUUID != nil {
			m.Origin = model.OriginOneCamp
			sent[*m.PostUUID] = &m
		}
		return nil
	}

	for run := 0; run < 2; run++ {
		handleEvent(context.Background(), "post.created", data)
	}
	if n := calls.to("chat.postMessage"); n != 1 {
		t.Fatalf("one post.created heard twice was posted to Slack %d times, want once", n)
	}
}

// slack-23 H1 1b: the bridge is a listener nobody runs again, so a post whose
// record couldn't be read at once is read again, and still reaches Slack.
func TestABridgeReadThatFailsOnceStillPostsOnce(t *testing.T) {
	read, reads := failingFor(1, nil)
	calls, _, data := bridgeWith(t, read)

	handleEvent(context.Background(), "post.created", data)
	if n := calls.to("chat.postMessage"); n != 1 {
		t.Errorf("a post whose record read failed once was posted to Slack %d times, want once", n)
	}
	if n := atomic.LoadInt32(reads); n != 2 {
		t.Errorf("the record was read %d times, want 2 (the failure, then the answer)", n)
	}
}

// A record that can't be read at all is no reason to lose the post: it is
// sent anyway (a rare second copy beats a post lost for good), after three
// reads and no more.
func TestABridgeReadThatKeepsFailingPostsAnyway(t *testing.T) {
	read, reads := failingFor(1<<30, nil)
	calls, _, data := bridgeWith(t, read)

	handleEvent(context.Background(), "post.created", data)
	if n := calls.to("chat.postMessage"); n != 1 {
		t.Errorf("a post whose record could never be read was posted to Slack %d times, want once", n)
	}
	if n := atomic.LoadInt32(reads); n != 3 {
		t.Errorf("the record was read %d times, want 3", n)
	}
}

// The second read is what keeps a post out of Slack twice: when it finds the
// record, the post is already there.
func TestABridgeReadThatFailsThenFindsTheRecordSkips(t *testing.T) {
	read, _ := failingFor(1, &model.Message{SlackChannelID: "C1", SlackTs: "1.2", Origin: model.OriginOneCamp})
	calls, _, data := bridgeWith(t, read)

	handleEvent(context.Background(), "post.created", data)
	if n := calls.to("chat.postMessage"); n != 0 {
		t.Errorf("a post whose second read found it in Slack was posted %d more times, want 0", n)
	}
}

// The failed read's log line names the post by its hash, never its id.
func TestABridgeReadFailureLogsNoRawPostID(t *testing.T) {
	read, _ := failingFor(1<<30, nil)
	_, post, data := bridgeWith(t, read)
	logs := captureLogs(t)

	handleEvent(context.Background(), "post.created", data)
	line := failedReadLine(logs)
	if line == "" {
		t.Fatalf("no failed-read line logged; got:\n%s", logs.String())
	}
	if strings.Contains(line, post.String()) {
		t.Errorf("the failed-read line holds the raw post id: %s", line)
	}
	if !strings.Contains(line, helpers.HashString(post.String())) {
		t.Errorf("the failed-read line doesn't name the post by its hash: %s", line)
	}
}

// slack-23 H1 FIX F1: a reply, an edit and a delete hang on the post's Slack
// copy, so they read the same record the same way: a read that fails once is
// read again and the call reaches Slack once; one that never answers sends
// nothing (there is no ts to hang it on) and says so by the post's hash.
func TestAReplyEditOrDeleteReadsTheRecordAgain(t *testing.T) {
	rec := &model.Message{SlackChannelID: "C1", SlackTs: "1.2", Origin: model.OriginOneCamp}
	for _, c := range []struct{ event, method string }{
		{"post.comment.created", "chat.postMessage?thread_ts=1.2"},
		{"post.updated", "chat.update"},
		{"post.deleted", "chat.delete"},
	} {
		t.Run(c.event+"/fails once", func(t *testing.T) {
			read, reads := failingFor(1, rec)
			calls, _, data := bridgeWith(t, read)
			data["comment_uuid"], data["text"] = uuid.NewString(), "on it"

			handleEvent(context.Background(), c.event, data)
			if n := calls.to(c.method); n != 1 {
				t.Errorf("%s whose record read failed once called %s %d times, want once", c.event, c.method, n)
			}
			if n := atomic.LoadInt32(reads); n != 2 {
				t.Errorf("the record was read %d times, want 2 (the failure, then the answer)", n)
			}
		})
		t.Run(c.event+"/never answers", func(t *testing.T) {
			read, _ := failingFor(1<<30, rec)
			calls, post, data := bridgeWith(t, read)
			data["comment_uuid"], data["text"] = uuid.NewString(), "on it"
			logs := captureLogs(t)

			handleEvent(context.Background(), c.event, data)
			if n := calls.to(c.method); n != 0 {
				t.Errorf("%s whose record could never be read called %s %d times, want 0", c.event, c.method, n)
			}
			line := failedReadLine(logs)
			if line == "" {
				t.Errorf("%s whose record could never be read logged no failed-read line", c.event)
			} else if strings.Contains(line, post.String()) || !strings.Contains(line, helpers.HashString(post.String())) {
				t.Errorf("the failed-read line must name the post by its hash, not its id: %s", line)
			}
		})
	}
}
