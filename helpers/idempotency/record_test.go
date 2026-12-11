package idempotency

// A kept answer is the record it was kept for. A caller may reuse one key
// across records (a key per sync run; a DELETE has no body, and one row's
// change reads like the next's): the second record's write runs, as its own,
// and is never answered with the first record's answer. A write sent again on
// another version (If-Match) is another request under its key. These run
// against an in-process Redis (tests/redisfake), never a real server.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	"github.com/akashc777/OneCamp/tests/redisfake"
)

// keyedSend sends method path body under key as the token tok-1 to h, with
// If-Match when ifMatch isn't "".
func keyedSend(h http.Handler, method, path, body, key, ifMatch string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Idempotency-Key", key)
	if ifMatch != "" {
		r.Header.Set("If-Match", ifMatch)
	}
	r = r.WithContext(context.WithValue(r.Context(), helpers.ApiTokenIDContextKey, "tok-1"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// deletesTables serves DELETE /v1/tables/{id} as the public API wraps a
// write, keyed by its route's pattern, and notes each table it deletes.
func deletesTables(ran *[]string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("DELETE /v1/tables/{id}", Middleware("DELETE /tables/{id}", InWords)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*ran = append(*ran, r.PathValue("id"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"deleted":"`+r.PathValue("id")+`"}`)
	})))
	return mux
}

func TestAKeptAnswerIsTheRecordItWasKeptFor(t *testing.T) {
	redisfake.Use(t)
	var ran []string
	h := deletesTables(&ran)
	if w := keyedSend(h, http.MethodDelete, "/v1/tables/A", "", "sync-1", ""); w.Code != http.StatusOK || len(ran) != 1 {
		t.Fatalf("the first write answered %d after %d runs", w.Code, len(ran))
	}
	w := keyedSend(h, http.MethodDelete, "/v1/tables/B", "", "sync-1", "")
	replayedA := w.Header().Get("Idempotent-Replayed") == "true" && strings.Contains(w.Body.String(), `"A"`)
	ranB := len(ran) == 2 && ran[1] == "B"
	if replayedA || (w.Code < 400 && !ranB) {
		t.Errorf("a write to table B under a key first used for table A was answered %d %s (replayed=%q) after runs %v: want B's own write run, or the key refused as reused",
			w.Code, strings.TrimSpace(w.Body.String()), w.Header().Get("Idempotent-Replayed"), ran)
	}
	// Table A's retry is still answered from its first answer, never run again.
	again := keyedSend(h, http.MethodDelete, "/v1/tables/A", "", "sync-1", "")
	if again.Header().Get("Idempotent-Replayed") != "true" || !strings.Contains(again.Body.String(), `"A"`) || countOf(ran, "A") != 1 {
		t.Errorf("table A's retry was answered %d %s (replayed=%q) after runs %v: want A's first answer, A run once",
			again.Code, strings.TrimSpace(again.Body.String()), again.Header().Get("Idempotent-Replayed"), ran)
	}
}

func TestAWriteMadeOnAnotherVersionIsAnotherRequest(t *testing.T) {
	redisfake.Use(t)
	runs := 0
	mux := http.NewServeMux()
	mux.Handle("PATCH /v1/tables/{id}/rows/{row}", Middleware("PATCH /tables/{id}/rows/{row}", InWords)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runs++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"made_on":`+r.Header.Get("If-Match")+`}`)
	})))
	const body = `{"values":{"Status":"Done"}}`
	if w := keyedSend(mux, http.MethodPatch, "/v1/tables/T/rows/R", body, "k-1", `"1"`); w.Code != http.StatusOK || runs != 1 {
		t.Fatalf("the first write answered %d after %d runs", w.Code, runs)
	}
	if w := keyedSend(mux, http.MethodPatch, "/v1/tables/T/rows/R", body, "k-1", `"1"`); w.Header().Get("Idempotent-Replayed") != "true" || runs != 1 {
		t.Errorf("the same write sent again on the same version was answered %d (replayed=%q) after %d runs: want its first answer, run once",
			w.Code, w.Header().Get("Idempotent-Replayed"), runs)
	}
	w := keyedSend(mux, http.MethodPatch, "/v1/tables/T/rows/R", body, "k-1", `"2"`)
	if w.Code != http.StatusUnprocessableEntity || runs != 1 {
		t.Errorf("the same key and body made on version 2 was answered %d %s (replayed=%q) after %d runs: want it refused as the key reused (422), never version 1's answer",
			w.Code, strings.TrimSpace(w.Body.String()), w.Header().Get("Idempotent-Replayed"), runs)
	}
}

// A path's ":" never reads as part of the key: the key's parts are joined by
// ":", so table "a:b" under key "k" and table "a" under key "b:k" are two
// writes, each its own.
func TestAPathNeverReadsAsPartOfTheKey(t *testing.T) {
	redisfake.Use(t)
	var ran []string
	h := deletesTables(&ran)
	if w := keyedSend(h, http.MethodDelete, "/v1/tables/a:b", "", "k", ""); w.Code != http.StatusOK {
		t.Fatalf("table a:b answered %d", w.Code)
	}
	w := keyedSend(h, http.MethodDelete, "/v1/tables/a", "", "b:k", "")
	if w.Header().Get("Idempotent-Replayed") == "true" || len(ran) != 2 || ran[1] != "a" {
		t.Errorf(`table a under key "b:k", after table a:b under key "k", was answered %d %s (replayed=%q) after runs %v: want its own write run`,
			w.Code, strings.TrimSpace(w.Body.String()), w.Header().Get("Idempotent-Replayed"), ran)
	}
}

// An answer kept before keys named their record (caller, route, key) is never
// replayed: it can't say which record it was kept for, so a write under its
// key runs as a first send. Only a retry across the deploy runs twice.
func TestAnAnswerKeptBeforeKeysNamedTheirRecordIsNeverReplayed(t *testing.T) {
	redisfake.Use(t)
	answer, _ := json.Marshal(kept{BodyHash: fingerprint("", nil), Status: http.StatusOK, ContentType: "application/json", Body: []byte(`{"deleted":"A"}`)})
	if err := redisStore.SetStringWithTTL(context.Background(), registry.ApiIdempotency, []string{"tok-1", "DELETE /tables/{id}", "sync-1"}, string(answer), keptFor); err != nil {
		t.Fatal(err)
	}
	var ran []string
	w := keyedSend(deletesTables(&ran), http.MethodDelete, "/v1/tables/B", "", "sync-1", "")
	if w.Header().Get("Idempotent-Replayed") == "true" || len(ran) != 1 || ran[0] != "B" {
		t.Errorf("table B under a key kept in the old shape was answered %d %s (replayed=%q) after runs %v: want B's own write run",
			w.Code, strings.TrimSpace(w.Body.String()), w.Header().Get("Idempotent-Replayed"), ran)
	}
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}
