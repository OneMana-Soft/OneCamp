package business

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	calendarAPIBusiness "github.com/akashc777/OneCamp/business/CalendarAPI"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	ai "github.com/akashc777/OneCamp/services/AI"
)

const (
	ftAsker = "11111111-1111-4111-8111-111111111111"
	ftMaya  = "22222222-2222-4222-8222-222222222222"
	ftJonas = "33333333-3333-4333-8333-333333333333"
)

// fakeTeammates stands in for the resolver calendar_create_event uses: the
// people it knows, by the names the model gives.
func fakeTeammates(t *testing.T) {
	t.Helper()
	known := map[string]*dgraphStruct.DgraphUser{
		"maya":   {Uuid: ftMaya, UserName: "Maya Rao", UserFullName: "Maya Rao"},
		"@jonas": {Uuid: ftJonas, UserName: "Jonas Berg", UserFullName: "Jonas Berg"},
	}
	was := teammateRef
	teammateRef = func(_ context.Context, acting, ref string, strict bool) (*dgraphStruct.DgraphUser, error) {
		if acting != ftAsker || !strict {
			t.Errorf("resolver asked as %q (strict %v), want the asker, strictly", acting, strict)
		}
		if u, ok := known[strings.ToLower(strings.TrimSpace(ref))]; ok {
			return u, nil
		}
		return nil, errors.New("no such teammate")
	}
	t.Cleanup(func() { teammateRef = was })
}

// fakeEngine stands in for the Availability engine find_time runs, and keeps
// what it was asked.
type fakeEngine struct {
	asker string
	in    calendarBusiness.FindTimeInput
	calls int
	out   *availabilityBusiness.Ranked
	err   error
}

func (f *fakeEngine) install(t *testing.T) {
	t.Helper()
	was := suggestTimes
	suggestTimes = func(_ context.Context, asker string, in calendarBusiness.FindTimeInput, _ time.Time) (*availabilityBusiness.Ranked, error) {
		f.calls++
		f.asker, f.in = asker, in
		return f.out, f.err
	}
	t.Cleanup(func() { suggestTimes = was })
}

func findTimeCall(params map[string]string) ai.ProposedAction {
	return ai.ProposedAction{ToolName: "calendar_find_time", Params: params}
}

// The assistant asks the same engine the calendar API's find_time asks, as the
// member asking, for the people it resolved the way an invitation does, and
// answers the best five at most, in the member's zone, with who is free.
func TestFindTimeAsksTheEngineAsTheMember(t *testing.T) {
	fakeTeammates(t)
	start := time.Date(2026, 11, 24, 9, 30, 0, 0, time.UTC)
	var slots []availabilityBusiness.Suggestion
	for i := 0; i < 7; i++ {
		s := start.Add(time.Duration(i) * 24 * time.Hour)
		slots = append(slots, availabilityBusiness.Suggestion{Start: s, End: s.Add(45 * time.Minute), Free: []string{ftAsker, ftMaya, ftJonas}, Reason: "Everyone's free"})
	}
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{Suggestions: slots}}
	eng.install(t)

	ctx := WithReaderZone(context.Background(), "Asia/Kolkata")
	out, meta, err := executeCalendarFindTime(ctx, findTimeCall(map[string]string{"participants": "Maya and @jonas", "duration_minutes": "45"}), ftAsker)
	if err != nil {
		t.Fatalf("find time: %v", err)
	}
	if eng.calls != 1 || eng.asker != ftAsker {
		t.Fatalf("engine asked %d times as %q, want once as the asker", eng.calls, eng.asker)
	}
	if strings.Join(eng.in.Participants, ",") != ftMaya+","+ftJonas || eng.in.DurationMinutes != 45 {
		t.Errorf("engine asked for %v for %d minutes, want Maya and Jonas for 45", eng.in.Participants, eng.in.DurationMinutes)
	}
	if got := eng.in.To.Sub(eng.in.From); got != 7*24*time.Hour {
		t.Errorf("default range %v, want a week", got)
	}
	if n := strings.Count(out, "Everyone's free"); n != 5 {
		t.Errorf("answered %d slots, want the best 5:\n%s", n, out)
	}
	if !strings.Contains(out, "15:00–15:45") {
		t.Errorf("slot not in the member's zone (Asia/Kolkata 15:00):\n%s", out)
	}
	if !strings.Contains(out, "Maya Rao") || !strings.Contains(out, "Jonas Berg") {
		t.Errorf("answer doesn't say who is free:\n%s", out)
	}
	if meta["tool"] != "calendar_find_time" {
		t.Errorf("meta %v", meta)
	}
}

// from, to and days are passed through as the range; the engine trims it.
func TestFindTimeTakesTheRangeAsked(t *testing.T) {
	fakeTeammates(t)
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{}}
	eng.install(t)
	_, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{
		"participants": "maya", "duration_minutes": "30", "from": "2026-12-01T09:00:00+05:30", "days": "3"}), ftAsker)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 1, 3, 30, 0, 0, time.UTC)
	if !eng.in.From.Equal(want) || !eng.in.To.Equal(want.AddDate(0, 0, 3)) {
		t.Errorf("range %v – %v, want %v for 3 days", eng.in.From, eng.in.To, want)
	}
	_, _, _ = executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{
		"participants": "maya", "duration_minutes": "30", "from": "2026-12-01T09:00:00Z", "to": "2026-12-02T18:00:00Z"}), ftAsker)
	if !eng.in.To.Equal(time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("to %v, want the one asked", eng.in.To)
	}
	out, _, _ := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{
		"participants": "maya", "duration_minutes": "30", "from": "next tuesday"}), ftAsker)
	if !strings.Contains(out, "RFC3339") {
		t.Errorf("a from that isn't a time should be answered in words, got %q", out)
	}
}

// Nothing fits: said in words, not an empty list.
func TestFindTimeSaysNoTimeFits(t *testing.T) {
	fakeTeammates(t)
	(&fakeEngine{out: &availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{}}}).install(t)
	out, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "maya", "duration_minutes": "60"}), ftAsker)
	if err != nil || !strings.Contains(out, "No time fits") {
		t.Errorf("got %q, %v; want it said that no time fits", out, err)
	}
}

// Someone it can't find is named in the answer, and the others are still
// looked for; when it finds nobody it asks, and the engine isn't asked.
func TestFindTimeSaysWhoCouldntBeFound(t *testing.T) {
	fakeTeammates(t)
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{}}}
	eng.install(t)
	out, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "Maya, Zed", "duration_minutes": "30"}), ftAsker)
	if err != nil || !strings.Contains(out, "Zed") {
		t.Errorf("got %q, %v; want it to name Zed", out, err)
	}
	if strings.Join(eng.in.Participants, ",") != ftMaya {
		t.Errorf("engine asked for %v, want Maya alone", eng.in.Participants)
	}
	eng.calls = 0
	out, _, err = executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "Zed", "duration_minutes": "30"}), ftAsker)
	if err != nil || !strings.Contains(out, "Zed") || eng.calls != 0 {
		t.Errorf("got %q, %v, %d engine calls; want Zed named and no search", out, err, eng.calls)
	}
}

// The duration bounds are the engine's own (MinMeetingMinutes and
// MaxMeetingMinutes, find_time's schema): the real engine refuses before any
// read, and the refusal is answered in words.
func TestFindTimeKeepsTheEnginesDurationBounds(t *testing.T) {
	was := teammateRef
	teammateRef = func(_ context.Context, _, _ string, _ bool) (*dgraphStruct.DgraphUser, error) {
		return &dgraphStruct.DgraphUser{Uuid: ftMaya, UserName: "maya"}, nil
	}
	t.Cleanup(func() { teammateRef = was })
	for _, d := range []int{availabilityBusiness.MinMeetingMinutes - 1, availabilityBusiness.MaxMeetingMinutes + 1} {
		out, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "maya", "duration_minutes": strconv.Itoa(d)}), ftAsker)
		if err != nil || !strings.Contains(out, "Meetings run from 15 minutes to 8 hours") {
			t.Errorf("%d minutes: got %q, %v; want the engine's words", d, out, err)
		}
	}
}

// A duration that isn't a whole number of minutes ("1 hour", from a small
// model) is asked for again in words, with the engine's bounds, and nothing
// is searched; 30 minutes is the default only when no duration is given.
func TestFindTimeAsksForAWholeNumberOfMinutes(t *testing.T) {
	fakeTeammates(t)
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{}}}
	eng.install(t)
	bounds := fmt.Sprintf("give a whole number from %d to %d", availabilityBusiness.MinMeetingMinutes, availabilityBusiness.MaxMeetingMinutes)
	for _, d := range []string{"60 minutes", "1 hour", "1.5"} {
		out, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "maya", "duration_minutes": d}), ftAsker)
		if err != nil || !strings.Contains(out, "duration_minutes isn't a number of minutes") || !strings.Contains(out, bounds) || eng.calls != 0 {
			t.Errorf("%q: got %q, %v, %d engine calls; want it asked for again in words (%s), no search", d, out, err, eng.calls, bounds)
		}
	}
	if _, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": "maya"}), ftAsker); err != nil || eng.calls != 1 || eng.in.DurationMinutes != 30 {
		t.Errorf("no duration: %v, %d engine calls for %d minutes; want one search for 30", err, eng.calls, eng.in.DurationMinutes)
	}
}

// "No time fits" reads out the range the engine searched, not the one asked:
// a to past the engine's limit is trimmed to it, and a from in the past is
// raised to now.
func TestFindTimeSaysTheRangeItSearched(t *testing.T) {
	fakeTeammates(t)
	(&fakeEngine{out: &availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{}}}).install(t)
	ctx := WithReaderZone(context.Background(), "UTC")
	out, _, err := executeCalendarFindTime(ctx, findTimeCall(map[string]string{"participants": "maya", "duration_minutes": "30",
		"from": "2030-03-04T09:00:00Z", "to": "2030-04-03T09:00:00Z"}), ftAsker)
	if err != nil || !strings.Contains(out, "between Mon 4 Mar 09:00 and Mon 18 Mar 09:00") {
		t.Errorf("30 days asked: got %q, %v; want the 14 days searched read out", out, err)
	}
	now := time.Now().UTC()
	out, _, err = executeCalendarFindTime(ctx, findTimeCall(map[string]string{"participants": "maya", "duration_minutes": "30",
		"from": "2020-01-06T09:00:00Z", "to": now.Add(72 * time.Hour).Format(time.RFC3339)}), ftAsker)
	today, later := now.Format("Mon 2 Jan"), time.Now().UTC().Format("Mon 2 Jan")
	if err != nil || strings.Contains(out, "6 Jan") || !(strings.Contains(out, "between "+today) || strings.Contains(out, "between "+later)) {
		t.Errorf("a from in the past: got %q, %v; want it read out from now (%s)", out, err, today)
	}
}

// A list longer than the engine's cap is refused in the engine's words
// before any name is read, so 100 names never make 100 reads.
func TestFindTimeCapsTheListBeforeReadingNames(t *testing.T) {
	reads := 0
	was := teammateRef
	teammateRef = func(_ context.Context, _, ref string, _ bool) (*dgraphStruct.DgraphUser, error) {
		reads++
		return &dgraphStruct.DgraphUser{Uuid: fmt.Sprintf("%08d-0000-4000-8000-000000000000", reads), UserName: ref}, nil
	}
	t.Cleanup(func() { teammateRef = was })
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{}}
	eng.install(t)

	// The engine's own refusal for too many people, which it gives before
	// any read.
	many := make([]string, 25)
	for i := range many {
		many[i] = fmt.Sprintf("%08d-0000-4000-8000-000000000000", i+1)
	}
	now := time.Now()
	_, capErr := availabilityBusiness.Suggestions(context.Background(), ftAsker, calendarBusiness.FindTimeInput{Participants: many, DurationMinutes: 30, From: now, To: now.Add(24 * time.Hour)}, now)
	var refusal *availabilityBusiness.Refusal
	if !errors.As(capErr, &refusal) {
		t.Fatalf("the engine took 26 people: %v", capErr)
	}

	names := make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("Person %d", i+1)
	}
	out, _, err := executeCalendarFindTime(context.Background(), findTimeCall(map[string]string{"participants": strings.Join(names, ", "), "duration_minutes": "30"}), ftAsker)
	if err != nil || out != refusal.Msg || reads != 0 || eng.calls != 0 {
		t.Errorf("100 names: got %q, %v, %d name reads, %d engine calls; want %q before any read", out, err, reads, eng.calls, refusal.Msg)
	}
}

// An app has no calendar, here as on the API's find_time.
func TestFindTimeRefusesApps(t *testing.T) {
	eng := &fakeEngine{out: &availabilityBusiness.Ranked{}}
	eng.install(t)
	ctx := context.WithValue(context.Background(), helpers.ApiAppIDContextKey, "44444444-4444-4444-8444-444444444444")
	_, _, err := executeCalendarFindTime(ctx, findTimeCall(map[string]string{"participants": "maya", "duration_minutes": "30"}), ftAsker)
	if err == nil || !strings.Contains(err.Error(), calendarAPIBusiness.NoApps) || eng.calls != 0 {
		t.Errorf("app: %v, %d engine calls; want refused before the engine", err, eng.calls)
	}
}

// The find_time tool is registered as the executor the assistant runs.
func TestFindTimeIsRegistered(t *testing.T) {
	if ai.Executors["calendar_find_time"] == nil {
		t.Fatal("calendar_find_time has no executor")
	}
}
