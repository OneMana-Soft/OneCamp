package business

// An import that couldn't make someone a member of a team or a project says
// so in its report. The four adds dropped their errors (`_ =`), and a failed
// lookup of who came across ended the project's adds without a word: the
// report read as if everyone was added. The import goes on (the team or
// project is made and mapped, and a re-run skips it), so the report's line is
// how an admin learns whom to add by hand.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
)

func TestAMemberAnImportCouldNotAddIsInItsReport(t *testing.T) {
	ctx := context.Background()
	job := &importModels.Job{Id: uuid.New()}
	ana, bo := uuid.New(), uuid.New()
	var notes []importModels.ImportError
	prevUid, prevNote := dgraphUidOf, noteImport
	t.Cleanup(func() { dgraphUidOf, noteImport = prevUid, prevNote })
	noteImport = func(_ context.Context, id uuid.UUID, n []importModels.ImportError) {
		if id != job.Id {
			t.Errorf("a note for import %s, want %s", id, job.Id)
		}
		notes = append(notes, n...)
	}
	graph := func(context.Context, uuid.UUID) (string, error) { return "0x1", nil }
	ok := func(context.Context, uuid.UUID, string, string) error { return nil }
	down := func(context.Context, uuid.UUID, string, string) error { return errors.New("graph unreachable") }
	both := []sourceMember{{id: ana, name: "Ana Lima", admin: true}, {id: bo, name: "Bo Chen"}}

	for _, c := range []struct {
		name   string
		adds   joinerAdds
		uid    func(context.Context, uuid.UUID) (string, error)
		lookup error
		want   []string // the names the report's line gives; none for no line
		what   string
	}{
		{"a team's member adds failing", joinerAdds{entity: importModels.EntityTeam, add: down, addAdmin: ok}, graph, nil, []string{"Ana Lima", "Bo Chen"}, "team"},
		{"a project's admin add failing", joinerAdds{entity: importModels.EntityProject, add: ok, addAdmin: down}, graph, nil, []string{"Ana Lima"}, "project"},
		{"a member's graph user not found", joinerAdds{entity: importModels.EntityTeam, add: ok, addAdmin: ok},
			func(_ context.Context, id uuid.UUID) (string, error) {
				if id == bo {
					return "", errors.New("graph unreachable")
				}
				return "0x1", nil
			}, nil, []string{"Bo Chen"}, "team"},
		{"who came across unreadable", joinerAdds{entity: importModels.EntityProject, add: ok, addAdmin: ok}, graph, errors.New("store unreachable"), nil, "project"},
		{"every add made", joinerAdds{entity: importModels.EntityProject, add: ok, addAdmin: ok}, graph, nil, nil, ""},
	} {
		notes = nil
		dgraphUidOf = c.uid
		in := both
		if c.lookup != nil {
			in = nil
		}
		addJoiners(ctx, job, c.adds, uuid.New(), "SRC-1", in, c.lookup)
		if c.what == "" {
			if len(notes) != 0 {
				t.Errorf("%s: the report says %+v, want nothing", c.name, notes)
			}
			continue
		}
		if len(notes) != 1 {
			t.Errorf("%s: %d report lines, want 1 (no silent drop)", c.name, len(notes))
			continue
		}
		n := notes[0]
		if n.Severity != importModels.SeverityError || n.Code != "MEMBER_ADD_FAILED" || n.EntityType != c.adds.entity || n.SourceID != "SRC-1" {
			t.Errorf("%s: report line %+v, want an error MEMBER_ADD_FAILED on %s SRC-1", c.name, n, c.adds.entity)
		}
		if !strings.Contains(n.Message, c.what) {
			t.Errorf("%s: %q doesn't say it's the %s", c.name, n.Message, c.what)
		}
		for _, who := range c.want {
			if !strings.Contains(n.Message, who) {
				t.Errorf("%s: %q doesn't name %s", c.name, n.Message, who)
			}
		}
		if c.lookup == nil && len(c.want) == 1 && strings.Contains(n.Message, "Ana Lima") == strings.Contains(n.Message, "Bo Chen") {
			t.Errorf("%s: %q names someone who was added", c.name, n.Message)
		}
	}
}
