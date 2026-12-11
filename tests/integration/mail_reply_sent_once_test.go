//go:build integration

package integration_test

// V-1620's follow-up (bughunt-1 C5W-2): a mail reply sent again after a lost
// answer (the first reached Gmail, its answer did not reach the page) mailed
// the outside recipient twice: POST /connectors/gmail/threads/{id}/reply was
// mounted with no Idempotency-Key. It is made once per key now, as the task
// routes are (router.TaskCreates): the same member sending it again under its
// key is answered from the first answer and nothing is mailed twice. Two keys
// are two emails; another member's send under the same key is theirs, never
// given the first member's answer; without a key, every send mails one.
//
// The route runs as the app mounts it (router.Routes(), signed in by session
// cookie). Gmail is a local stand-in: the Gmail client clones
// http.DefaultTransport for each call, so a transport whose TLS dial reaches
// only the stand-in takes every Gmail request, and any other TLS dial is
// refused. No mail leaves the machine.
//
// Run: PKGS=./tests/integration/ ... -run 'TestMailReplyUnderItsKeyIsSentOnce'

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	integrationDomain "github.com/akashc777/OneCamp/domain/Integration"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/router"
)

func TestMailReplyUnderItsKeyIsSentOnce(t *testing.T) {
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	ctx := context.Background()
	people := livePeople(t, env, "ana", "ben")
	dg.Mutate(t, []map[string]any{
		{"uid": "_:ana", "dgraph.type": "User", "user_uuid": people["ana"].String(), "user_name": "ana"},
		{"uid": "_:ben", "dgraph.type": "User", "user_uuid": people["ben"].String(), "user_name": "ben"},
	})
	// Each member's own Gmail connection: the stand-in knows them by its token.
	for who, id := range people {
		token, err := helpers.EncryptSecret(who + "-gmail")
		if err != nil {
			t.Fatal(err)
		}
		if err := integrationDomain.UpsertIntegration(ctx, "user", id, "gmail", &token, nil, nil, nil, nil); err != nil {
			t.Fatalf("connect %s's Gmail: %v", who, err)
		}
	}
	gmail := standInGmail(t)

	routes := router.Routes()
	const thread = "t18c0ffee42"
	reply := func(who, key string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		token, err := helpers.SignSessionToken(people[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/connectors/gmail/threads/"+thread+"/reply", strings.NewReader(`{"body":"Thanks, the signed copy is attached."}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out.Data.ID
	}

	// One reply, sent twice under its key (a double press, or Try again after
	// a lost answer): one email, and the second answer is the first's.
	before := gmail.sent("ana")
	first, a := reply("ana", "reply-1")
	if first.Code != http.StatusOK || a == "" {
		t.Fatalf("ana's first reply answered %d: %s", first.Code, first.Body.String())
	}
	again, b := reply("ana", "reply-1")
	if again.Code != http.StatusOK || again.Header().Get("Idempotent-Replayed") != "true" || b != a {
		t.Errorf("ana's reply again under its key answered %d message %q (replayed %q), the first %q", again.Code, b, again.Header().Get("Idempotent-Replayed"), a)
	}
	if n := gmail.sent("ana") - before; n != 1 {
		t.Errorf("one key mailed %d emails, want 1", n)
	}

	// Two replies, two keys: two emails.
	before = gmail.sent("ana")
	reply("ana", "reply-2")
	reply("ana", "reply-3")
	if n := gmail.sent("ana") - before; n != 2 {
		t.Errorf("two keys mailed %d emails, want 2", n)
	}

	// Another member under ana's key: their own reply from their own Gmail, never ana's answer.
	before = gmail.sent("ben")
	bens, c := reply("ben", "reply-1")
	if bens.Code != http.StatusOK || bens.Header().Get("Idempotent-Replayed") == "true" || c == "" || c == a {
		t.Errorf("ben's reply under ana's key answered %d message %q (replayed %q); ana's message %s", bens.Code, c, bens.Header().Get("Idempotent-Replayed"), a)
	}
	if n := gmail.sent("ben") - before; n != 1 {
		t.Errorf("ben's reply mailed %d emails, want 1", n)
	}

	// Without a key, every send mails one, as before.
	before = gmail.sent("ana")
	reply("ana", "")
	reply("ana", "")
	if n := gmail.sent("ana") - before; n != 2 {
		t.Errorf("two replies without a key mailed %d emails, want 2", n)
	}
}

// fakeGmail answers the three calls a reply makes (the profile, the thread's
// headers, the send) and counts sends by the member whose token made them.
type fakeGmail struct {
	mu    sync.Mutex
	n     int
	sends map[string]int
}

func (f *fakeGmail) sent(who string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sends[who]
}

func (f *fakeGmail) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	who := strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-gmail")
	me := who + "@acme.test"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/gmail/v1/users/me/profile":
		fmt.Fprintf(w, `{"emailAddress":%q}`, me)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/gmail/v1/users/me/threads/"):
		id := path.Base(r.URL.Path)
		fmt.Fprintf(w, `{"id":%q,"messages":[{"id":"m1","threadId":%q,"payload":{"headers":[`+
			`{"name":"From","value":"Maya <maya@outside.test>"},{"name":"To","value":%q},`+
			`{"name":"Subject","value":"Contract"},{"name":"Message-ID","value":"<m1@outside.test>"}]}}]}`, id, id, me)
	case r.Method == http.MethodPost && r.URL.Path == "/gmail/v1/users/me/messages/send":
		f.mu.Lock()
		f.n++
		f.sends[who]++
		id := fmt.Sprintf("sent%d", f.n)
		f.mu.Unlock()
		fmt.Fprintf(w, `{"id":%q,"threadId":"t18c0ffee42"}`, id)
	default:
		http.NotFound(w, r)
	}
}

// standInGmail puts a local Gmail behind gmail.googleapis.com until the test
// ends: http.DefaultTransport becomes a copy whose TLS dial reaches only the
// stand-in (any other host is refused, so nothing goes out), with no proxy.
func standInGmail(t *testing.T) *fakeGmail {
	t.Helper()
	f := &fakeGmail{sends: map[string]int{}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	real := http.DefaultTransport
	base, ok := real.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is a %T, not an *http.Transport: the Gmail client would not clone it", real)
	}
	tr := base.Clone()
	tr.Proxy = nil
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "gmail.googleapis.com:443" {
			return nil, fmt.Errorf("refused %s: this test's only TLS host is its Gmail stand-in", addr)
		}
		d := tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // the local stand-in's own certificate
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = real })
	return f
}
