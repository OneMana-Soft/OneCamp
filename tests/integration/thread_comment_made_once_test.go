//go:build integration
// +build integration

package integration_test

// BH1-C5W2 K2t: the doc composer starts a thread (POST /threads) and replies
// (POST /threads/{thread_id}/replies), and neither route took an
// Idempotency-Key: a resend after a lost answer (Send again, or a double
// press) left two threads, or the same reply twice. The rule (C5W, V-1596):
// one comment intent keeps one key across its retries, and the server answers
// a resend under that key from the first answer, as the task creates do
// (router.TaskCreates).
//
// The routes run as the app mounts them (router.Routes(), signed in by session
// cookie). The key is the caller's own: another member sending the same key
// makes a comment of their own. Without a key, every send makes one.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/router"
)

func TestThreadCommentsUnderTheirKeyAreMadeOnce(t *testing.T) {
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[]}`)
	}))
	defer search.Close()
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client

	people := livePeople(t, env, "ana", "ben")
	doc := uuid.NewString()
	dg.Mutate(t, []map[string]any{
		{"uid": "_:ana", "dgraph.type": "User", "user_uuid": people["ana"].String(), "user_name": "ana"},
		{"uid": "_:ben", "dgraph.type": "User", "user_uuid": people["ben"].String(), "user_name": "ben"},
		{"uid": "_:doc", "dgraph.type": "Doc", "doc_uuid": doc, "doc_title": "Launch notes",
			"doc_private": true, "doc_public_comment": false, "doc_deleted_at": "0001-01-01T00:00:00Z",
			"doc_created_by":       map[string]any{"uid": "_:ana"},
			"doc_editing_users":    []map[string]any{{"uid": "_:ana"}},
			"doc_commenting_users": []map[string]any{{"uid": "_:ben"}}},
	})

	routes := router.Routes()
	send := func(who, method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		token, err := helpers.SignSessionToken(people[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		var raw string
		if body != nil {
			b, _ := json.Marshal(body)
			raw = string(b)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	threads := func() []threadBusiness.View {
		t.Helper()
		rec := send("ana", http.MethodGet, "/threads?resource_kind=doc&resource_uuid="+doc, "", nil)
		var out struct {
			Data struct {
				Threads []threadBusiness.View `json:"threads"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("listing the doc's threads: %d %v %s", rec.Code, err, rec.Body.String())
		}
		return out.Data.Threads
	}
	comments := func(id string) int {
		t.Helper()
		rec := send("ana", http.MethodGet, "/threads/"+id, "", nil)
		var out struct {
			Data threadBusiness.View `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("reading thread %s: %d %v %s", id, rec.Code, err, rec.Body.String())
		}
		return len(out.Data.Comments)
	}

	// A new thread, sent twice under its key: one thread, and the second
	// answer is the first's.
	anchor := map[string]any{"kind": "yrange", "start": base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}),
		"end": base64.StdEncoding.EncodeToString([]byte{5, 6, 7}), "lineage": "epoch-1", "quote": "Ship on Thursday"}
	newThread := map[string]any{"resource_kind": "doc", "resource_uuid": doc, "anchor": anchor, "body": "<p>Are we sure?</p>"}
	first := send("ana", http.MethodPost, "/threads", "thread-1", newThread)
	if first.Code != http.StatusOK {
		t.Fatalf("ana starting a thread answered %d: %s", first.Code, first.Body.String())
	}
	again := send("ana", http.MethodPost, "/threads", "thread-1", newThread)
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("POST /threads: ana's thread again under its key answered %d (replayed %q), not the first answer", again.Code, again.Header().Get("Idempotent-Replayed"))
	}
	got := threads()
	if len(got) == 0 {
		t.Fatal("POST /threads: no thread was started")
	}
	if len(got) != 1 {
		t.Errorf("POST /threads: one key started %d threads, want 1", len(got))
	}
	id := got[0].ID

	// A reply, sent twice under its key: one reply.
	reply := map[string]any{"body": "<p>Thursday works.</p>"}
	replies := "/threads/" + id + "/replies"
	r1 := send("ben", http.MethodPost, replies, "reply-1", reply)
	if r1.Code != http.StatusOK {
		t.Fatalf("ben's reply answered %d: %s", r1.Code, r1.Body.String())
	}
	r2 := send("ben", http.MethodPost, replies, "reply-1", reply)
	if r2.Code != http.StatusOK || r2.Body.String() != r1.Body.String() {
		t.Errorf("POST /threads/{id}/replies: ben's reply again under its key answered %d (replayed %q), not the first answer", r2.Code, r2.Header().Get("Idempotent-Replayed"))
	}
	if n := comments(id); n != 2 {
		t.Errorf("POST /threads/{id}/replies: one key left %d comments in the thread, want 2 (the first and one reply)", n)
	}

	// The key is the caller's own: ana under ben's key replies for herself.
	if mine := send("ana", http.MethodPost, replies, "reply-1", reply); mine.Code != http.StatusOK || mine.Body.String() == r1.Body.String() {
		t.Errorf("ana's reply under ben's key answered %d (replayed %q)", mine.Code, mine.Header().Get("Idempotent-Replayed"))
	}
	// Without a key, every send makes one, as before.
	send("ben", http.MethodPost, replies, "", reply)
	send("ben", http.MethodPost, replies, "", reply)
	if n := comments(id); n != 5 {
		t.Errorf("the thread has %d comments, want 5 (ana's own reply and two without a key)", n)
	}
}
