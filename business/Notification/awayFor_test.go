package notification

import (
	"context"
	"errors"
	"testing"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	"github.com/akashc777/OneCamp/helpers"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	"github.com/google/uuid"
)

// AwayFor answers the span a DM's answer is kept to once (B37B): the day back
// and the instant the time off ends (AwayBackFor answers its day). A refused viewer
// costs no read; no time off, or a failed read, is nothing.
func TestAwayForAnswersTheDayBackAndTheSpansEnd(t *testing.T) {
	was := awayHoldOf
	t.Cleanup(func() { awayHoldOf = was })
	end := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	reads := 0
	var hold prefModels.CalendarHold
	var fail error
	awayHoldOf = func(context.Context, uuid.UUID) (prefModels.CalendarHold, error) { reads++; return hold, fail }
	ctx := context.Background()

	hold = prefModels.CalendarHold{AwayUntil: &end, AwayBack: "2026-11-28"}
	if back, until := AwayFor(ctx, person(), uuid.New()); back != "2026-11-28" || !until.Equal(end) || reads != 1 {
		t.Fatalf("a member read %q until %v in %d reads", back, until, reads)
	}
	bot := person()
	bot.UserDgraphInfo.IsBot = true
	for name, c := range map[string]context.Context{
		"a bot":        ctx,
		"an API token": context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString()),
		"an agent run": auditBusiness.WithInitiator(ctx, auditBusiness.InitiatorPerson),
	} {
		who := person()
		if name == "a bot" {
			who = bot
		}
		reads = 0
		if back, until := AwayFor(c, who, uuid.New()); back != "" || !until.IsZero() || reads != 0 {
			t.Errorf("%s read %q until %v in %d reads", name, back, until, reads)
		}
	}
	hold = prefModels.CalendarHold{}
	if back, until := AwayFor(ctx, person(), uuid.New()); back != "" || !until.IsZero() {
		t.Errorf("no time off read %q until %v", back, until)
	}
	hold, fail = prefModels.CalendarHold{AwayUntil: &end, AwayBack: "2026-11-28"}, errors.New("down")
	if back, until := AwayFor(ctx, person(), uuid.New()); back != "" || !until.IsZero() {
		t.Errorf("a failed read answered %q until %v", back, until)
	}
}
