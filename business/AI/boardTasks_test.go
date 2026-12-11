package business

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	ai "github.com/akashc777/OneCamp/services/AI"
)

// Action items from a board's themes (claude-boards-02): the client sends the scope's outward text (its themes as
// "## " lines, then their notes), and only the board's editors get drafts from it, as only they may Cluster.

const theBoard = "6f1c2a9e-3b7d-4c11-9a52-0d8e4b7f2c10"

const retroThemes = "## Onboarding\n- Signup copy confuses people: Priya to rewrite it by Friday\n- The welcome email lands in spam\n\n" +
	"## Pricing\n- Nobody finds the yearly plan"

const (
	onlyBoardEditors = "Only people who can edit this board can draft tasks from it."
	boardUnchecked   = "Couldn't check this board just now. Try again in a moment."
)

// fakeBoardEdit stands in for the board's edit rule (boardBusiness.EditableBy, CanEdit: the rule Cluster's gate
// applies): edit is whether the asker may change theBoard, err a graph that didn't answer. It counts the reads, and
// any read of another board or for anyone but the asker is an error.
func fakeBoardEdit(t *testing.T, edit bool, err error) *int {
	t.Helper()
	saved := boardEditable
	t.Cleanup(func() { boardEditable = saved })
	reads := 0
	boardEditable = func(_ context.Context, boardUUID, userUUID string) (bool, error) {
		reads++
		if boardUUID != theBoard || userUUID != member().UserDgraphInfo.Uuid {
			t.Errorf("the edit rule read board %q for %q, want %q for the asker", boardUUID, userUUID, theBoard)
		}
		return edit, err
	}
	return &reads
}

// An editor's drafts: the board's own prompt reads the text sent (under "Board:", with the calendar), each item is a
// proposed task, a named owner resolves to a member and a stated day is that day's end; nothing else is made up.
func TestABoardsEditorGetsDraftsFromItsThemes(t *testing.T) {
	reads := fakeBoardEdit(t, true, nil)
	faked := fakeExtraction(t, `{"tasks": [
		{"title": "Rewrite the signup copy", "assignee": "Priya", "due": "2026-10-16", "details": "Onboarding: people are confused"},
		{"title": "Get the welcome email out of spam", "details": "Onboarding"}
	]}`, func(system, user string) {
		if system != boardTaskPrompt || !strings.Contains(user, "Board:\n"+retroThemes) || !strings.Contains(user, "Fri 2026-10-16") {
			t.Errorf("the model was asked %q with %q, want the board prompt, the calendar and the text under Board:", system, user)
		}
	})
	res, err := ExtractActionItems(context.Background(), member(), " Board ", theBoard, retroThemes)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Enabled || len(res.Tasks) != 2 || res.Note != "" {
		t.Fatalf("got %+v, want two drafts", res)
	}
	if p := res.Tasks[0]; p.Title != "Rewrite the signup copy" || p.AssigneeUUID != "u-priya" || p.AssigneeName != "Priya Nair" ||
		p.Due != "2026-10-16T12:00:00Z" || p.Description != "Onboarding: people are confused" {
		t.Errorf("the first draft is %+v", p)
	}
	if p := res.Tasks[1]; p.AssigneeName != "" || p.AssigneeUUID != "" || p.Due != "" || p.Priority != "" {
		t.Errorf("the second draft names no owner or day, yet is %+v", p)
	}
	if *reads != 1 || faked.models != 1 || faked.chats != 1 {
		t.Errorf("edit rule read %d times, model asked for %d, chats %d; want 1, 1, 1", *reads, faked.models, faked.chats)
	}
}

// Whoever can't edit the board (a viewer, a commenter, a guest, an outsider, or a board that isn't there to them) is
// refused in words, with Cluster's 403; a graph that can't say is a try-again; an id that is no board's is refused
// before anything is read. None of them spends a model request.
func TestOnlyABoardsEditorsMayDraftFromIt(t *testing.T) {
	for _, c := range []struct {
		name   string
		board  string
		edit   bool
		err    error
		reads  int
		status int
		says   string
	}{
		{"someone who can't edit it", theBoard, false, nil, 1, http.StatusForbidden, onlyBoardEditors},
		{"a graph that can't say", theBoard, true, errors.New("dgraph: rpc error: unavailable"), 1, http.StatusServiceUnavailable, boardUnchecked},
		{"an id that is no board's", "not-a-board", true, nil, 0, http.StatusForbidden, onlyBoardEditors},
		{"no id at all", "  ", true, nil, 0, http.StatusForbidden, onlyBoardEditors},
	} {
		t.Run(c.name, func(t *testing.T) {
			reads := fakeBoardEdit(t, c.edit, c.err)
			faked := fakeExtraction(t, `{"tasks": [{"title": "Rewrite the signup copy"}]}`, nil)
			res, err := ExtractActionItems(context.Background(), member(), "board", c.board, retroThemes)
			if err == nil || res != nil {
				t.Fatalf("got %+v %v, want a refusal", res, err)
			}
			if status, says := ai.ClientError(context.Background(), err); status != c.status || says != c.says {
				t.Errorf("refused %d %q, want %d %q", status, says, c.status, c.says)
			}
			if *reads != c.reads || faked.models != 0 || faked.chats != 0 {
				t.Errorf("edit rule read %d times (want %d), model asked for %d, chats %d", *reads, c.reads, faked.models, faked.chats)
			}
		})
	}
}

// With AI off an editor gets the hidden surface and no model is asked. The order is Cluster's: the edit gate first,
// so someone who can't edit is refused whether or not AI is on.
func TestBoardDraftsWithAIOffAskNoModel(t *testing.T) {
	faked := fakeExtraction(t, `{"tasks": [{"title": "Rewrite the signup copy"}]}`, nil)
	extractionOn = func() bool { return false }
	fakeBoardEdit(t, true, nil)
	res, err := ExtractActionItems(context.Background(), member(), "board", theBoard, retroThemes)
	if err != nil || res == nil || res.Enabled || len(res.Tasks) != 0 || res.Note != "" {
		t.Fatalf("AI off: %+v %v, want the hidden surface", res, err)
	}
	fakeBoardEdit(t, false, nil)
	if _, err := ExtractActionItems(context.Background(), member(), "board", theBoard, retroThemes); err == nil ||
		ai.ClientWords(context.Background(), err) != onlyBoardEditors {
		t.Errorf("AI off, someone who can't edit: %v, want the refusal", err)
	}
	if faked.models != 0 || faked.chats != 0 {
		t.Errorf("AI off asked for the model %d times, chats %d", faked.models, faked.chats)
	}
}

// Too few notes is said in the board's words without a model request; a long board is read up to the bound, and a
// board with nothing to do says so.
func TestABoardsDraftsAreBoundedAndSayWhyThereAreNone(t *testing.T) {
	fakeBoardEdit(t, true, nil)
	faked := fakeExtraction(t, `{"tasks": []}`, func(_, user string) {
		_, text, _ := strings.Cut(user, "Board:\n")
		if n := utf8.RuneCountInString(text); n > extractMaxSourceChars || n < extractMaxSourceChars-20 {
			t.Errorf("the model read %d characters of the board, want up to %d", n, extractMaxSourceChars)
		}
	})
	res, err := ExtractActionItems(context.Background(), member(), "board", theBoard, "## Ideas\n- ship")
	if err != nil || res == nil || !res.Enabled || res.Note != "There aren't enough notes here to draft tasks from." || faked.models != 0 {
		t.Fatalf("too few notes: %+v %v, models %d", res, err, faked.models)
	}
	res, err = ExtractActionItems(context.Background(), member(), "board", theBoard, "## Ideas\n"+strings.Repeat("- ship the dark theme\n", 1500))
	if err != nil || res == nil || res.Note != "No clear next steps in these notes." || faked.chats != 1 {
		t.Fatalf("a long board with nothing to do: %+v %v, chats %d", res, err, faked.chats)
	}
}
