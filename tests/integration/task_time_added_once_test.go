//go:build integration

package integration_test

// V-1596 (bughunt-1 C5): time added by hand on a task is billable, and a
// double press or a resend after a lost answer logged it twice. The web sends
// one Idempotency-Key per submit now, and POST /task/time/{task_uuid} is made
// once per key (router.TaskCreates, as a task, a sub-task and a comment are):
// the same member sending it again under its key is answered from the first
// answer, and nothing is logged twice. Two keys are two entries; another
// member's send under the same key is theirs, never given the first member's
// answer. The key names the caller, the route and the key (helpers/idempotency):
// every send here goes to the same task's path, so this holds whether or not
// the key also carries the request's path.
//
// Run: PKGS=./tests/integration/ ... -run 'TestTimeAddedByHandUnderItsKeyIsLoggedOnce'

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestTimeAddedByHandUnderItsKeyIsLoggedOnce(t *testing.T) {
	w := seedWorkWorld(t)
	integration.SetupRedis(t)

	// The task routes made once per key, as router/ mounts them, after a
	// sign-in stand-in that puts the member named in X-Test-Member on the
	// request, as VerifyAuth does.
	tasks := chi.NewRouter()
	tasks.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), helpers.UserInfoContextKey, w.account(r.Header.Get("X-Test-Member")))))
		})
	})
	router.TaskCreates(tasks)

	add := func(who, key string, span map[string]any) (*httptest.ResponseRecorder, string) {
		t.Helper()
		raw, _ := json.Marshal(span)
		req := httptest.NewRequest(http.MethodPost, "/time/"+w.task, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-Member", who)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		tasks.ServeHTTP(rec, req)
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out.Data.ID
	}
	entries := func() int {
		t.Helper()
		var n int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM task_time_entries WHERE task_uuid = $1`, w.task).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	span := func(note string) map[string]any {
		return map[string]any{"started_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "minutes": 15, "note": note, "billable": true}
	}

	// One submit, sent twice under its key (a double press, or a resend after
	// a lost answer): one entry, and the second answer is the first's.
	review := span("Reviewed the venue contract")
	before := entries()
	first, a := add("ana", "time-1", review)
	if first.Code != http.StatusOK || a == "" {
		t.Fatalf("ana's first add answered %d: %s", first.Code, first.Body.String())
	}
	again, b := add("ana", "time-1", review)
	if again.Code != http.StatusOK || again.Header().Get("Idempotent-Replayed") != "true" || b != a {
		t.Errorf("ana's add again under its key answered %d entry %q (replayed %q), the first %q", again.Code, b, again.Header().Get("Idempotent-Replayed"), a)
	}
	if n := entries() - before; n != 1 {
		t.Errorf("one key logged %d entries, want 1", n)
	}

	// Two submits, two keys: two entries.
	before = entries()
	add("ana", "time-2", span("Called the caterer"))
	add("ana", "time-3", span("Called the caterer"))
	if n := entries() - before; n != 2 {
		t.Errorf("two keys logged %d entries, want 2", n)
	}

	// Another member under ana's key, with the same span: theirs, never ana's answer.
	before = entries()
	bens, c := add("ben", "time-1", review)
	if bens.Code != http.StatusOK || bens.Header().Get("Idempotent-Replayed") == "true" || c == "" || c == a {
		t.Errorf("ben's add under ana's key answered %d entry %q (replayed %q); ana's entry %s", bens.Code, c, bens.Header().Get("Idempotent-Replayed"), a)
	}
	if n := entries() - before; n != 1 {
		t.Errorf("ben's add logged %d entries, want 1", n)
	}

	// Without a key, every add logs one, as before.
	before = entries()
	add("ana", "", span("Booked the room"))
	add("ana", "", span("Booked the room"))
	if n := entries() - before; n != 2 {
		t.Errorf("two adds without a key logged %d entries, want 2", n)
	}
}
