package domain

import (
	"context"
	"errors"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// A mention that isn't a person's graph uid came from the asker, so it is
// refused in words for them (a helpers.Refused: 400), before the graph is
// asked, never answered as the graph failing (ERRCODES-2, M8).
func TestAMentionThatIsntAPersonIsTheAskersToCorrect(t *testing.T) {
	for _, ids := range [][]string{{"x"}, {"0x1", "Maya"}, {"0x2) OR uid(0x3"}} {
		_, err := GetDgraphUserInfoByUUIDs(context.Background(), ids)
		if !errors.Is(err, helpers.ErrRefused) {
			t.Errorf("%q: %v, want a helpers.Refused", ids, err)
		}
	}
}
