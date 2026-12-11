package models

import (
	"errors"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// A recording read that found nothing is the shared "not found", so a caller that
// splits it from a failed read (errors.Is(err, helpers.ErrNotFound)) answers
// the refusal only when the read said no (C28, V-1679).
func TestNotFoundIsTheSharedNotFound(t *testing.T) {
	if !errors.Is(ErrNotFound, helpers.ErrNotFound) {
		t.Fatal("ErrNotFound isn't helpers.ErrNotFound")
	}
	if ErrNotFound.Error() != "failed to get dgraph recording" {
		t.Errorf("ErrNotFound lost its words: %q", ErrNotFound.Error())
	}
}
