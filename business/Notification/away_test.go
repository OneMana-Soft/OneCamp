package notification

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	"github.com/google/uuid"
)

// Time off holds as focus time does, and a teammate is told the day the
// person is back: "away" wins the words over focus time (the longer
// absence); a pause lasting to the end still says "paused". The instant time
// off ends never leaves in JSON: only the day.
func TestHeldForTimeOffSaysTheDayBack(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 27, 18, 30, 0, 0, time.UTC) // 28 Nov's midnight in Kolkata
	focus := now.Add(time.Hour)
	later := now.Add(96 * time.Hour)
	ended := now.Add(-24 * time.Hour)
	cases := map[string]struct {
		p            prefModels.UserNotificationPreference
		reason, back string
	}{
		"time off":                 {prefModels.UserNotificationPreference{AwayUntil: &end, AwayBack: "2026-11-28"}, "away", "2026-11-28"},
		"time off and focus":       {prefModels.UserNotificationPreference{AwayUntil: &end, AwayBack: "2026-11-28", FocusUntil: &focus}, "away", "2026-11-28"},
		"a pause past it":          {prefModels.UserNotificationPreference{AwayUntil: &end, AwayBack: "2026-11-28", NotificationsPausedUntil: &later}, "paused", ""},
		"time off ended yesterday": {prefModels.UserNotificationPreference{AwayUntil: &ended, AwayBack: "2026-11-24"}, "", ""},
		"focus alone":              {prefModels.UserNotificationPreference{FocusUntil: &focus}, "focus", ""},
	}
	for name, c := range cases {
		got := HeldFor(&c.p, now)
		if got.Reason != c.reason || got.Back != c.back {
			t.Errorf("%s: held %q back %q, want %q back %q", name, got.Reason, got.Back, c.reason, c.back)
		}
		b, _ := json.Marshal(got)
		if c.reason == "away" && (strings.Contains(string(b), "until") || strings.Contains(string(b), "T18:30")) {
			t.Errorf("%s: time off's end left as an instant: %s", name, b)
		}
	}
}

// Notices raised during time off wait for its end as after a pause, and every
// batched one is due at that one instant: window-mates the worker's claim
// takes together (claimMates) and sends as one email, never one each.
func TestNoticesRaisedDuringTimeOffGoOutAsOneEmail(t *testing.T) {
	start := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	end := start.Add(14 * 24 * time.Hour)
	p := &prefModels.UserNotificationPreference{AwayUntil: &end, AwayBack: "2026-11-24"}
	for _, raised := range []time.Duration{0, time.Hour, 3 * 24 * time.Hour, 13 * 24 * time.Hour} {
		got, deferred := dueAt(EventChatDM, false, start.Add(raised), p)
		if !deferred || !got.Equal(end) {
			t.Errorf("a DM raised %v into time off is due %v, want its end %v", raised, got, end)
		}
	}
	if !batched(EventChatDM) {
		t.Fatal("a DM isn't batched")
	}
}

// Only a person in the app sees another's time off: a member, not a guest,
// a connected org's external, a bot, an API token (or work one queued), nor
// an agent run or a schedule. A refused viewer costs no read. A read that
// fails is no time off known, never an error for the profile.
func TestOnlyAMemberInTheAppSeesAwayUntil(t *testing.T) {
	was := awayHoldOf
	t.Cleanup(func() { awayHoldOf = was })
	end := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	reads := 0
	hold := prefModels.CalendarHold{AwayUntil: &end, AwayBack: "2026-11-28"}
	var fail error
	awayHoldOf = func(context.Context, uuid.UUID) (prefModels.CalendarHold, error) { reads++; return hold, fail }
	ctx := context.Background()
	subject := uuid.New()
	if got := AwayBackFor(ctx, person(), subject); got != "2026-11-28" || reads != 1 {
		t.Fatalf("a member saw %q in %d reads", got, reads)
	}
	// AwayFor's one rule: a day back with no instant the span ends names no
	// span, so it is no time off known (the store fills both or neither).
	hold = prefModels.CalendarHold{AwayBack: "2026-11-28"}
	if got := AwayBackFor(ctx, person(), subject); got != "" {
		t.Errorf("a day back with no end said away until %q", got)
	}
	hold = prefModels.CalendarHold{AwayUntil: &end, AwayBack: "2026-11-28"}
	guest := person()
	guest.UserPostgresInfo.IsExternal = true
	external := person()
	external.UserDgraphInfo.IsExternal = true
	bot := person()
	bot.UserPostgresInfo.IsBot = true
	agent := person()
	agent.UserDgraphInfo.IsBot = true
	cases := map[string]struct {
		ctx    context.Context
		viewer *userModels.UserInfo
	}{
		"a guest":                    {ctx, guest},
		"a connected org's external": {ctx, external},
		"a bot":                      {ctx, bot},
		"an agent's principal":       {ctx, agent},
		"an API token":               {context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString()), person()},
		"work a token queued":        {helpers.WithActsThroughToken(ctx), person()},
		"an agent run":               {auditBusiness.WithInitiator(ctx, auditBusiness.InitiatorPerson), person()},
		"a schedule":                 {auditBusiness.WithInitiator(ctx, auditBusiness.InitiatorSchedule), person()},
		"no one":                     {ctx, nil},
	}
	for name, c := range cases {
		reads = 0
		if got := AwayBackFor(c.ctx, c.viewer, subject); got != "" || reads != 0 {
			t.Errorf("%s saw %q in %d reads", name, got, reads)
		}
	}
	fail = errors.New("down")
	if got := AwayBackFor(ctx, person(), subject); got != "" {
		t.Errorf("a failed read said away until %q", got)
	}
}
