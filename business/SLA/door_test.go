package business

import (
	"context"
	"slices"
	"testing"

	workFeed "github.com/akashc777/OneCamp/business/WorkFeed"
	triageDomain "github.com/akashc777/OneCamp/domain/Triage"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	taskKeyModel "github.com/akashc777/OneCamp/models/postgres/TaskKey"
	"github.com/google/uuid"
)

// A task is timed by the door it came through: a public form's as "form",
// the mail door's as "mail", a message sent to triage as "chat", an issue as
// "github"; anyone else's by the feed's source.
func TestATimerNamesTheDoorAStrangersTaskCameThrough(t *testing.T) {
	old := typesOf
	t.Cleanup(func() { typesOf = old })
	typesOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]taskKeyModel.Facts, error) { return nil, nil }
	for _, c := range []struct {
		ctx  context.Context
		want string
	}{
		{context.Background(), "app"},
		{helpers.WithPublicSubmission(context.Background()), "form"},
		{helpers.WithSubmissionDoor(context.Background(), "mail"), "mail"},
		// A member's door: a message sent to triage, an issue from GitHub.
		{helpers.WithArrivalDoor(context.Background(), "chat"), "chat"},
		{helpers.WithGitHubOrigin(context.Background()), "github"},
	} {
		got, err := timerTask(c.ctx, uuid.New(), uuid.New(), &dgraphStruct.DgraphTask{}, workFeed.Entry{Source: "app"})
		if err != nil || got.Facts.Source != c.want {
			t.Errorf("source %q (err %v), want %q", got.Facts.Source, err, c.want)
		}
	}
}

// A rule can name every door work arrives in triage by, from triage's own
// list, and the board: what arrives by mail or from a message gets its own
// target, and a door no list has is refused.
func TestARuleNamesEveryDoorTriageTakes(t *testing.T) {
	want := append([]string{"app"}, triageDomain.Doors...)
	if !slices.Equal(Sources, want) {
		t.Errorf("sources %v, want %v", Sources, want)
	}
	for _, door := range []string{"mail", "chat", "github", "import"} {
		if !slices.Contains(Sources, door) {
			t.Errorf("a rule can't name %q", door)
		}
		r, err := RuleInput{Name: "By " + door, Sources: []string{door}, TargetMinutes: 60}.ruleOf(Rule{})
		if err != nil || !slices.Equal(r.Sources, []string{door}) {
			t.Errorf("a rule on %q: %+v, %v", door, r.Sources, err)
		}
		if !Matches(r, Facts{Source: door}) || Matches(r, Facts{Source: "app"}) {
			t.Errorf("a rule on %q matches the wrong tasks", door)
		}
	}
	if _, err := (RuleInput{Name: "x", Sources: []string{"fax"}, TargetMinutes: 60}).ruleOf(Rule{}); err == nil {
		t.Error("a door no list has was taken")
	}
}
