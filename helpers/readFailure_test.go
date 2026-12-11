package helpers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNotFoundErrorsAreTheSharedNotFound(t *testing.T) {
	task := NotFound("failed to get dgraph task")
	project := NotFound("failed to get dgraph project")
	if !errors.Is(task, ErrNotFound) || !errors.Is(fmt.Errorf("reading: %w", task), ErrNotFound) {
		t.Fatal("a NotFound error, or one wrapping it, isn't ErrNotFound")
	}
	if task.Error() != "failed to get dgraph task" {
		t.Errorf("a NotFound error lost its words: %q", task.Error())
	}
	// Each stays its own sentinel: a caller matching the task's doesn't catch the project's.
	if errors.Is(project, task) || errors.Is(NotFound("failed to get dgraph task"), task) {
		t.Error("two NotFound sentinels match each other")
	}
	if errors.Is(errors.New("not found"), ErrNotFound) {
		t.Error("an unrelated error with the same words matched ErrNotFound")
	}
}

func TestWriteReadFailureAnswersNotFoundAs404AndAFailedReadAs503(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/task/info/x", nil)
	for _, c := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"nothing by that id", NotFound("failed to get dgraph task"), http.StatusNotFound, "Task not found"},
		{"wrapped", fmt.Errorf("business: %w", NotFound("failed to get dgraph task")), http.StatusNotFound, "Task not found"},
		{"a failed read", errors.New("rpc error: Unavailable"), http.StatusServiceUnavailable, "Couldn't load the task. Try again in a moment."},
	} {
		w := httptest.NewRecorder()
		WriteReadFailure(w, r, c.err, "task", "helpers/test")
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != c.code || body["msg"] != c.msg {
			t.Errorf("%s: got %d %v, want %d %q", c.name, w.Code, body["msg"], c.code, c.msg)
		}
	}
}

// WriteFailedRead answers only a read that failed; a read that worked and one
// that found nothing (wrapped or not) are left to the caller, unanswered.
func TestWriteFailedReadAnswersOnlyAReadThatFailed(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/ch/x", nil)
	for _, c := range []struct {
		name     string
		err      error
		answered bool
	}{
		{"a read that worked", nil, false},
		{"nothing by that id", NotFound("channel not found in dgraph"), false},
		{"wrapped", fmt.Errorf("business: %w", NotFound("channel not found in dgraph")), false},
		{"a failed read", errors.New("rpc error: Unavailable"), true},
	} {
		w := httptest.NewRecorder()
		got := WriteFailedRead(w, r, c.err, "channel", "helpers/test")
		if got != c.answered || (w.Body.Len() > 0) != c.answered {
			t.Errorf("%s: answered %v with %d %q, want answered %v", c.name, got, w.Code, w.Body.String(), c.answered)
		}
		if c.answered && (w.Code != http.StatusServiceUnavailable || !json.Valid(w.Body.Bytes())) {
			t.Errorf("%s: %d %s, want 503 try again", c.name, w.Code, w.Body.String())
		}
	}
}

// WriteWriteFailure answers a change that failed by its cause: a clash is a
// 409, a cause the asker can act on (a helpers.Refused, wrapped or not) a 400
// in its own words, and anything else the server's, a 503 to try again
// (ERRCODES-2, M13: the handlers lean on the 400 for "GitHub not connected",
// a mention that isn't a person and GitHub refusing a pull request).
func TestWriteWriteFailureAnswersARefusalAs400AndAFailureAs503(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/task/rename", nil)
	for _, c := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"a refusal", Refused("GitHub not connected"), http.StatusBadRequest, "GitHub not connected"},
		{"a wrapped refusal", fmt.Errorf("failed to get default branch: %w", Refused("GitHub API error 404")), http.StatusBadRequest, "GitHub API error 404"},
		{"a clash", Conflict("That name is taken.", nil), http.StatusConflict, "That name is taken."},
		{"a failed write", errors.New("rpc error: Unavailable"), http.StatusServiceUnavailable, "Couldn't rename the task. Try again in a moment."},
	} {
		w := httptest.NewRecorder()
		WriteWriteFailure(w, r, c.err, "Couldn't rename the task.", "helpers/test")
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != c.code || body["msg"] != c.msg {
			t.Errorf("%s: got %d %v, want %d %q", c.name, w.Code, body["msg"], c.code, c.msg)
		}
	}
}
