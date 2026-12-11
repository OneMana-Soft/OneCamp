package business

import (
	"errors"
	"net/http"
	"testing"

	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
)

// A restore of a table whose base was deleted, through the API's
// tables.table.restore (tableChange answers its error by schemaErr), is
// answered 400 invalid_argument in the words the app's 409 carries, with no
// hint: the answer it always was. The words are the answer's, never the error
// value's (staticcheck ST1005).
func TestARestoreIntoADeletedBaseAnswersTheAPIInTheSameWords(t *testing.T) {
	var e *v1api.Error
	if !errors.As(schemaErr(errBaseDeleted), &e) {
		t.Fatalf("the API's answer is no API error: %v", schemaErr(errBaseDeleted))
	}
	const words = "Its base was deleted. Pick a base to restore it into."
	if e.Status != http.StatusBadRequest || e.Code != "invalid_argument" || e.Message != words || e.Hint != "" || e.Details != nil || e.RetryAfter != 0 {
		t.Errorf("the API's answer: %+v; want 400 invalid_argument %q, no hint", *e, words)
	}
}
