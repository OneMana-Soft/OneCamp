package business

import (
	"context"
	"errors"
	"testing"

	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	"github.com/google/uuid"
)

// Every kind of message an edit saves (a channel post, a DM's or a group's
// message, a thread reply of either) keeps its taken-off cards: KeepOff
// reads that message's stored text by its kind and id and carries the marks
// into the edit's HTML. A message it can't read keeps the edit's HTML.
func TestAnEditKeepsTheCardsTakenOffForEveryKind(t *testing.T) {
	old := readText
	t.Cleanup(func() { readText = old })
	stored := `<p><a data-preview="off" href="https://example.com/launch">launch</a> <a href="https://other.example/">other</a></p>`
	edit := `<p><a href="https://example.com/launch">launch</a> <a href="https://other.example/">other</a> <a href="https://new.example/">new</a></p>`
	want := `<p><a data-preview="off" href="https://example.com/launch">launch</a> <a href="https://other.example/">other</a> <a href="https://new.example/">new</a></p>`
	for _, of := range []messageDomain.TextOf{messageDomain.PostText, messageDomain.ChatText, messageDomain.CommentText} {
		id := uuid.New()
		var asked []string
		readText = func(_ context.Context, got messageDomain.TextOf, gotID uuid.UUID) (string, error) {
			asked = append(asked, got.Type+" "+gotID.String())
			if got != of || gotID != id {
				return "", errors.New("another message")
			}
			return stored, nil
		}
		if got := KeepOff(context.Background(), of, id, edit); got != want {
			t.Errorf("%s: %s; want the launch link kept off and the rest as edited", of.Type, got)
		}
		if len(asked) != 1 || asked[0] != of.Type+" "+id.String() {
			t.Errorf("%s: read %v; want its own text read once", of.Type, asked)
		}
	}
	readText = func(context.Context, messageDomain.TextOf, uuid.UUID) (string, error) {
		return "", errors.New("graph down")
	}
	if got := KeepOff(context.Background(), messageDomain.PostText, uuid.New(), edit); got != edit {
		t.Errorf("an unreadable message: %s; want the edit as it came", got)
	}
}
