//go:build integration
// +build integration

package integration_test

// BH1-C5W2 K2: a doc comment resent after a lost answer was made twice: POST
// /doc/createComment took no Idempotency-Key, so the web's retry of the same
// comment (a double press, or Send again after a dropped answer) left two
// comments in the thread. The rule (C5W, V-1596): one comment intent keeps one
// key across its retries, and the server answers a resend under that key from
// the first answer, as the task creates do (router.TaskCreates).
//
// The route runs as the app mounts it (router.Routes(), signed in by session
// cookie), so the key is read where the app reads it. The key is the caller's
// own: another member sending the same key makes a comment of their own.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

// docCommentRig is a doc ana and ben can both comment on, with comment sending
// one comment as who (under key, when not "") through the app's routes, and
// comments counting who's comment rows.
type docCommentRig struct {
	env      *integration.Env
	people   map[string]uuid.UUID
	comment  func(who, key string) *httptest.ResponseRecorder
	comments func(who string) int
}

func newDocCommentRig(t *testing.T) docCommentRig {
	t.Helper()
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[]}`)
	}))
	t.Cleanup(search.Close)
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
		{"uid": "_:doc", "dgraph.type": "Doc", "doc_uuid": doc, "doc_title": "launch plan",
			"doc_private": true, "doc_public_comment": true, "doc_deleted_at": "0001-01-01T00:00:00Z",
			"doc_created_by":    map[string]any{"uid": "_:ana"},
			"doc_editing_users": []map[string]any{{"uid": "_:ana"}, {"uid": "_:ben"}}},
	})

	routes := router.Routes()
	comment := func(who, key string) *httptest.ResponseRecorder {
		t.Helper()
		token, err := helpers.SignSessionToken(people[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"doc_uuid":%q,"doc_comment_body":"<p>The dates look right to me.</p>"}`, doc)
		req := httptest.NewRequest(http.MethodPost, "/doc/createComment", strings.NewReader(body))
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
	comments := func(who string) (n int) {
		t.Helper()
		if err := env.PG.QueryRowContext(context.Background(), `SELECT count(*) FROM comments WHERE created_by = $1`, people[who]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return docCommentRig{env: env, people: people, comment: comment, comments: comments}
}

func TestDocCommentUnderItsKeyIsMadeOnce(t *testing.T) {
	rig := newDocCommentRig(t)
	comment, comments := rig.comment, rig.comments

	// One comment, sent twice under its key (a double press, or Send again
	// after a lost answer): one comment, and the second answer is the first's.
	first := comment("ana", "doc-comment-1")
	if first.Code != http.StatusOK {
		t.Fatalf("ana's first comment answered %d: %s", first.Code, first.Body.String())
	}
	again := comment("ana", "doc-comment-1")
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("ana's comment again under its key answered %d %q (replayed %q), the first %q", again.Code, again.Body.String(), again.Header().Get("Idempotent-Replayed"), first.Body.String())
	}
	if n := comments("ana"); n != 1 {
		t.Errorf("one key made %d comments, want 1", n)
	}

	// A new comment intent is a new key: it is made.
	if rec := comment("ana", "doc-comment-2"); rec.Code != http.StatusOK {
		t.Fatalf("ana's second comment answered %d: %s", rec.Code, rec.Body.String())
	}
	if n := comments("ana"); n != 2 {
		t.Errorf("two keys made %d comments, want 2", n)
	}

	// The key is the caller's own: ben under ana's key makes his own comment.
	if bens := comment("ben", "doc-comment-1"); bens.Code != http.StatusOK || bens.Body.String() == first.Body.String() {
		t.Errorf("ben's comment under ana's key answered %d %q (replayed %q)", bens.Code, bens.Body.String(), bens.Header().Get("Idempotent-Replayed"))
	}
	if n := comments("ben"); n != 1 {
		t.Errorf("ben's comment made %d comments, want 1", n)
	}

	// Without a key, every send makes one, as before.
	comment("ben", "")
	comment("ben", "")
	if n := comments("ben"); n != 3 {
		t.Errorf("two comments without a key made %d more, want 2", n-1)
	}
}

// BH1-C5W2 b5: a comment that failed on our side (the create could not be
// written) answers 503, which lets its key go, so the same comment sent again
// under that key is tried afresh and made once. Kept as a 4xx, the failure
// would be replayed to every retry and the comment could never be posted.
func TestADocCommentThatFailedOnOurSideIsTriedAgainUnderItsKey(t *testing.T) {
	rig := newDocCommentRig(t)
	ana := rig.people["ana"]

	// Ana's comment rows can't be written for one send (the store failing).
	const check = "c5w2_b5_comment_write_fails"
	exec := func(q string) {
		t.Helper()
		if _, err := rig.env.PG.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf(`ALTER TABLE comments ADD CONSTRAINT %s CHECK (created_by <> '%s') NOT VALID`, check, ana))
	t.Cleanup(func() { _, _ = rig.env.PG.Exec(`ALTER TABLE comments DROP CONSTRAINT IF EXISTS ` + check) })

	failed := rig.comment("ana", "doc-comment-failed-1")
	if failed.Code != http.StatusServiceUnavailable {
		t.Errorf("a comment whose write failed answered %d %q, want 503 (a failure of ours lets the key go)", failed.Code, failed.Body.String())
	}
	if n := rig.comments("ana"); n != 0 {
		t.Fatalf("a failed write left %d comments, want 0", n)
	}

	// The store is back: the same comment under the same key is made.
	exec(`ALTER TABLE comments DROP CONSTRAINT ` + check)
	again := rig.comment("ana", "doc-comment-failed-1")
	if again.Code != http.StatusOK || again.Header().Get("Idempotent-Replayed") != "" {
		t.Errorf("the comment again under its key answered %d %q (replayed %q), want a fresh 200", again.Code, again.Body.String(), again.Header().Get("Idempotent-Replayed"))
	}
	if n := rig.comments("ana"); n != 1 {
		t.Errorf("the retry made %d comments, want 1", n)
	}
}
