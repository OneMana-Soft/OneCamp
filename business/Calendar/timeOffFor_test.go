package Calendar

// V-1705 H1 (basecamp-37 C2): an admin sets someone's time off. Its rows:
// who may (an admin in the app; never a member, a token or an agent), for
// whom (a live member), what (one out-of-office event the person owns, set_by
// the admin), its limits (366 days, no overlap with their time off, nothing
// else of theirs read), its audit row before the change, the person's one
// notice, and set_by on reads (not to a busy-only viewer; gone once the person
// changes the event themselves). Dates come from the service's clock.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Calendar"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// auditCall is one row recordTimeOff was asked to write.
type auditCall struct {
	actor    uuid.UUID
	action   string
	category string
	metadata map[string]interface{}
}

// timeOffAudit stands in for the audit log: each row asked for is kept, and
// when fail is set none is written and the change never runs, as
// auditBusiness.RecordedAs answers when its row can't be written.
func timeOffAudit(t *testing.T, fail bool) *[]auditCall {
	t.Helper()
	var calls []auditCall
	was := recordTimeOff
	recordTimeOff = func(_ context.Context, p auditBusiness.Principal, action, category, _ string, metadata map[string]interface{}, change func() error) error {
		c := auditCall{action: action, category: category, metadata: metadata}
		if p.ID != nil {
			c.actor = *p.ID
		}
		calls = append(calls, c)
		if fail {
			return auditBusiness.ErrNotRecorded
		}
		return change()
	}
	t.Cleanup(func() { recordTimeOff = was })
	return &calls
}

// toldOf keeps the notices the calendar sends through tellNotice.
type toldOf struct {
	notices    []notificationBusiness.Notice
	recipients [][]notificationBusiness.NoticeRecipient
}

func catchNotices(t *testing.T) *toldOf {
	t.Helper()
	told := &toldOf{}
	was := tellNotice
	tellNotice = func(_ context.Context, n notificationBusiness.Notice, r []notificationBusiness.NoticeRecipient) []string {
		told.notices = append(told.notices, n)
		told.recipients = append(told.recipients, r)
		return nil
	}
	t.Cleanup(func() { tellNotice = was })
	return told
}

// adminOf is someone in the workspace who is its admin.
func (h *harness) adminOf(name string) *model.UserInfo {
	a := h.member(name)
	a.UserPostgresInfo.IsAdmin = true
	return a
}

// days is all-day time off from the day after next of the service's clock, for n days.
func (h *harness) days(fromDay, n int) TimeOffInput {
	first := h.clock.AddDate(0, 0, fromDay)
	return TimeOffInput{Start: When{Date: first.Format(dateLayout)}, End: When{Date: first.AddDate(0, 0, n).Format(dateLayout)}}
}

func (h *harness) eventsOf(person *model.UserInfo) []*models.Event {
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	var out []*models.Event
	for _, e := range h.store.events {
		if e.CreatedBy == personOf(person) {
			out = append(out, e)
		}
	}
	return out
}

func TestAnAdminSetsSomeonesTimeOffAndItIsTheirs(t *testing.T) {
	h := newHarness(t)
	audit := timeOffAudit(t, false)
	told := catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	got, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 3))
	if err != nil {
		t.Fatal(err)
	}
	stored := h.store.events[uuid.MustParse(got.ID)]
	if stored == nil || stored.CreatedBy != personOf(sam) || stored.Kind != string(EventAway) {
		t.Fatalf("the event is Sam's own time off: %+v", stored)
	}
	if cal, ok := h.store.calendars[personOf(sam)]; !ok || stored.CalendarID != cal {
		t.Fatalf("on Sam's own calendar, not %v", stored.CalendarID)
	}
	if stored.SetBy == nil || *stored.SetBy != personOf(ana) {
		t.Fatalf("set_by names Ana: %v", stored.SetBy)
	}
	if got.SetBy == nil || got.SetBy.UUID != ana.UserDgraphInfo.Uuid {
		t.Fatalf("the answer says Ana set it: %+v", got.SetBy)
	}
	// Every away reader reads it as Sam's (OwnKindOf by created_by).
	w := models.Window{From: h.clock, To: h.clock.AddDate(0, 0, 10), FromDate: h.clock.Format(dateLayout), ToDate: h.clock.AddDate(0, 0, 10).Format(dateLayout)}
	away, err := h.store.awayOf(context.Background(), []uuid.UUID{personOf(sam)}, w, 10)
	if err != nil || len(away) != 1 || away[0].ID != stored.ID {
		t.Fatalf("Sam's away read holds it: %v %v", away, err)
	}
	// The decline rule is off unless the admin turns it on.
	if rules, _ := h.store.oooRules(context.Background(), []uuid.UUID{stored.ID}); rules[stored.ID].Decline != "" && rules[stored.ID].Decline != models.OOODeclineNone {
		t.Fatalf("no decline rule: %+v", rules[stored.ID])
	}
	// The audit row, before the change, names Ana and holds no words of the event.
	if len(*audit) != 1 {
		t.Fatalf("one audit row: %+v", *audit)
	}
	row := (*audit)[0]
	if row.actor != personOf(ana) || row.action != "calendar.time_off_set_for" || row.category != auditBusiness.CategoryCalendar {
		t.Fatalf("the row: %+v", row)
	}
	// Its metadata is exactly these keys: never a title or notes.
	keys := make([]string, 0, len(row.metadata))
	for k := range row.metadata {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if strings.Join(keys, ",") != "decline,end,event,person,start" {
		t.Fatalf("metadata is exactly person, event, start, end and decline: %v", row.metadata)
	}
	if row.metadata["person"] != sam.UserDgraphInfo.Uuid || row.metadata["event"] != got.ID {
		t.Fatalf("metadata names Sam and the event: %v", row.metadata)
	}
	// Never copied to anyone's Google calendar (the admin's account is the
	// one a sync would write to).
	if h.effects.nCreated != 1 || h.effects.synced {
		t.Fatalf("created once, not synced to Google: %+v", h.effects)
	}
	// The calendar's own audit row (its sink reads the event's actor) names Ana.
	var made []resourceEventBusiness.Event
	for _, e := range h.emitted {
		if e.Kind == resourceEventBusiness.CalendarEventCreated && e.ResourceUUID == got.ID {
			made = append(made, e)
		}
	}
	if len(made) != 1 || made[0].Actor.UserUUID != ana.UserDgraphInfo.Uuid {
		t.Fatalf("the calendar's row names Ana as the actor: %+v", made)
	}
	// Sam is told once, by Ana, of these dates; it opens the event; no email.
	if len(told.notices) != 1 || len(told.recipients[0]) != 1 || told.recipients[0][0].UserUUID != sam.UserDgraphInfo.Uuid {
		t.Fatalf("one notice to Sam: %+v %+v", told.notices, told.recipients)
	}
	n := told.notices[0]
	if n.Actor == nil || n.Actor.Uuid != ana.UserDgraphInfo.Uuid || n.ResourceUUID != got.ID || n.Path != eventPath(got.ID) || n.Email != "" {
		t.Fatalf("the notice names Ana, opens the event, sends no email: %+v", n)
	}
	if !strings.Contains(n.Title, "Ana") || n.Data["date"] == "" {
		t.Fatalf("the notice names Ana and the dates: %q %v", n.Title, n.Data)
	}
}

func TestOnlyAnAdminInTheAppSetsSomeonesTimeOff(t *testing.T) {
	for _, c := range []struct {
		name  string
		ctx   func(context.Context) context.Context
		admin bool
		want  error
	}{
		{"a member", func(c context.Context) context.Context { return c }, false, ErrTimeOffAdminsOnly},
		{"an admin's API token", func(c context.Context) context.Context {
			return context.WithValue(c, helpers.ApiTokenIDContextKey, "token-1")
		}, true, ErrTimeOffThroughToken},
		{"an agent's run", helpers.WithAgentWrite, true, ErrTimeOffByAgent},
		{"a token bound to an agent", func(c context.Context) context.Context {
			return context.WithValue(c, helpers.ApiAgentIDContextKey, uuid.NewString())
		}, true, ErrTimeOffByAgent},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			audit := timeOffAudit(t, false)
			who, sam := h.member("Ana"), h.member("Sam")
			who.UserPostgresInfo.IsAdmin = c.admin
			_, err := h.s.setTimeOffFor(c.ctx(context.Background()), who, sam.UserDgraphInfo.Uuid, h.days(2, 3))
			if !errors.Is(err, c.want) {
				t.Fatalf("refused with %v, got %v", c.want, err)
			}
			var refused *EventRefusal
			if !errors.As(err, &refused) {
				t.Fatalf("a refusal (403): %v", err)
			}
			if len(h.eventsOf(sam)) != 0 || len(*audit) != 0 {
				t.Fatalf("nothing written, nothing recorded: %d %d", len(h.eventsOf(sam)), len(*audit))
			}
		})
	}
}

func TestTimeOffIsSetOnlyForALiveMember(t *testing.T) {
	for _, c := range []struct {
		name string
		mark func(h *harness, id uuid.UUID)
	}{
		{"a guest, a bot or someone deactivated", func(h *harness, id uuid.UUID) { h.store.notMembers[id] = true }},
		{"no one's id", func(h *harness, id uuid.UUID) { h.store.noAccount[id] = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			audit := timeOffAudit(t, false)
			ana, sam := h.adminOf("Ana"), h.member("Sam")
			c.mark(h, personOf(sam))
			_, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 3))
			if !errors.Is(err, ErrTimeOffNotForThem) {
				t.Fatalf("refused (422): %v", err)
			}
			if len(h.eventsOf(sam)) != 0 || len(*audit) != 0 {
				t.Fatal("nothing written, nothing recorded")
			}
		})
	}
	h := newHarness(t)
	timeOffAudit(t, false)
	if _, err := h.s.setTimeOffFor(context.Background(), h.adminOf("Ana"), "0x1f", h.days(2, 3)); !errors.Is(err, ErrTimeOffNotForThem) {
		t.Fatalf("a graph uid is not a person's id: %v", err)
	}
}

func TestTimeOffIsAtMost366Days(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam, jo := h.adminOf("Ana"), h.member("Sam"), h.member("Jo")
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 367)); !errors.Is(err, ErrTimeOffTooLong) {
		t.Fatalf("367 days refused (422): %v", err)
	}
	if len(h.eventsOf(sam)) != 0 {
		t.Fatal("nothing written")
	}
	if _, err := h.s.setTimeOffFor(context.Background(), ana, jo.UserDgraphInfo.Uuid, h.days(2, 366)); err != nil {
		t.Fatalf("366 days stand: %v", err)
	}
	start := h.clock.AddDate(0, 0, 2).Truncate(time.Hour)
	end := start.Add(367 * 24 * time.Hour)
	timedIn := TimeOffInput{Start: When{At: &start, Zone: "UTC"}, End: When{At: &end, Zone: "UTC"}}
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, timedIn); !errors.Is(err, ErrTimeOffTooLong) {
		t.Fatalf("367 days of hours refused too: %v", err)
	}
	end = start.Add(366 * 24 * time.Hour)
	timedIn = TimeOffInput{Start: When{At: &start, Zone: "UTC"}, End: When{At: &end, Zone: "UTC"}}
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, timedIn); err != nil {
		t.Fatalf("exactly 366 days of hours stand: %v", err)
	}
}

func TestTimeOffOverTheirTimeOffNamesItsDates(t *testing.T) {
	h := newHarness(t)
	audit := timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	own := h.days(4, 3)
	if _, err := h.s.Create(context.Background(), sam, EventInput{Kind: EventAway, Title: "Family visit", Start: own.Start, End: own.End}); err != nil {
		t.Fatal(err)
	}
	_, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 3))
	var overlap *TimeOffOverlapError
	if !errors.As(err, &overlap) {
		t.Fatalf("409 naming their time off: %v", err)
	}
	if overlap.Start != own.Start.Date || overlap.End != own.End.Date {
		t.Fatalf("its dates: %+v, want %s to %s", overlap, own.Start.Date, own.End.Date)
	}
	// Its words are the calendar's own: its first and last days, not the
	// exclusive end the data holds.
	if want := "They already have time off on Tue 20 Oct – Thu 22 Oct. Change that instead."; err.Error() != want {
		t.Fatalf("the refusal in words: %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "Family visit") {
		t.Fatalf("dates only, never its title: %q", err.Error())
	}
	if len(h.eventsOf(sam)) != 1 || len(*audit) != 0 {
		t.Fatal("nothing written, nothing recorded")
	}
	// Time off that ends the day theirs starts doesn't overlap it.
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 2)); err != nil {
		t.Fatalf("back to back stands: %v", err)
	}
}

// weeklyAway is who's all-day away series: one day a week, from fromDay days
// after the service's clock. Time off doesn't repeat through the app's own
// form yet, so the rule is written to the stored row directly.
func (h *harness) weeklyAway(who *model.UserInfo, fromDay int) *models.Event {
	h.t.Helper()
	first := h.days(fromDay, 1)
	e, err := h.s.Create(context.Background(), who, EventInput{Kind: EventAway, Title: "Gym mornings", Start: first.Start, End: first.End})
	if err != nil {
		h.t.Fatal(err)
	}
	series := h.store.events[uuid.MustParse(e.ID)]
	series.RRule = "FREQ=WEEKLY"
	return series
}

// Repeating time off is time off: a range over the third instance of a
// weekly away series is refused naming that instance's dates.
func TestTimeOffOverTheirRepeatingTimeOffNamesThatInstance(t *testing.T) {
	h := newHarness(t)
	audit := timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	h.weeklyAway(sam, 2)
	third := h.days(16, 1)
	_, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(15, 3))
	var overlap *TimeOffOverlapError
	if !errors.As(err, &overlap) {
		t.Fatalf("409 naming the third instance of their weekly time off: %v", err)
	}
	if overlap.Start != third.Start.Date || overlap.End != third.End.Date {
		t.Fatalf("its dates: %+v, want %s to %s", overlap, third.Start.Date, third.End.Date)
	}
	if strings.Contains(err.Error(), "Gym") {
		t.Fatalf("dates only, never its title: %q", err.Error())
	}
	if len(h.eventsOf(sam)) != 1 || len(*audit) != 0 {
		t.Fatal("nothing written, nothing recorded")
	}
}

// A range between two instances of their weekly time off, or over one taken
// off the series, overlaps none of it.
func TestTimeOffBetweenTheirRepeatingTimeOffOrOverARemovedInstanceStands(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	series := h.weeklyAway(sam, 2)
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(10, 5)); err != nil {
		t.Fatalf("between its second and third instances: %v", err)
	}
	// Its fourth instance is an exdate; its fifth a cancelled override.
	fourth, fifth := h.days(23, 1), h.days(30, 1)
	series.Exdates = []time.Time{utcMidnightOf(fourth.Start.Date)}
	rid := utcMidnightOf(fifth.Start.Date)
	cancelled := &models.Event{ID: uuid.New(), CalendarID: series.CalendarID, Kind: series.Kind, StartDate: fifth.Start.Date, EndDate: fifth.End.Date,
		TZ: series.TZ, SeriesID: &series.ID, RecurrenceID: &rid, Status: statusCancelled, CreatedBy: series.CreatedBy, Exdates: []time.Time{}, Rdates: []time.Time{}}
	h.store.events[cancelled.ID] = cancelled
	for _, in := range []TimeOffInput{h.days(22, 3), h.days(29, 3)} {
		if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, in); err != nil {
			t.Fatalf("over an instance taken off the series (%s): %v", in.Start.Date, err)
		}
	}
}

// A weekly away series that has ended (its UNTIL before the range) is no
// longer time off; while it runs, it is.
func TestTimeOffAfterTheirRepeatingTimeOffEndsStands(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	series := h.weeklyAway(sam, 2)
	third := utcMidnightOf(h.days(16, 1).Start.Date)
	series.RRule, series.UntilAt = "FREQ=WEEKLY;UNTIL="+third.Format("20060102"), &third
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(22, 3)); err != nil {
		t.Fatalf("over the day its fourth instance would have been: %v", err)
	}
	var overlap *TimeOffOverlapError
	if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(15, 3)); !errors.As(err, &overlap) {
		t.Fatalf("over its third, last instance: %v", err)
	}
}

// Timed time off overlaps a range only inside its hours: a range that ends
// as it starts, or starts as it ends, stands; a day over it, or hours inside
// it, are refused naming its day and hours.
func TestTimeOffOverTheirTimedTimeOff(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	day := h.clock.Truncate(24*time.Hour).AddDate(0, 0, 4)
	from, to := day.Add(13*time.Hour), day.Add(17*time.Hour)
	if _, err := h.s.Create(context.Background(), sam, EventInput{Kind: EventAway, Title: "Dentist", Start: When{At: &from, Zone: "UTC"}, End: When{At: &to, Zone: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	hours := func(a, b time.Time) TimeOffInput {
		return TimeOffInput{Start: When{At: &a, Zone: "UTC"}, End: When{At: &b, Zone: "UTC"}}
	}
	for name, in := range map[string]TimeOffInput{
		"a day over it":     h.days(4, 1),
		"hours overlapping": hours(day.Add(16*time.Hour), day.Add(18*time.Hour)),
	} {
		_, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, in)
		var overlap *TimeOffOverlapError
		if !errors.As(err, &overlap) {
			t.Fatalf("%s: 409 naming their afternoon: %v", name, err)
		}
		if overlap.Start != "2026-10-20" || overlap.End != "2026-10-21" {
			t.Fatalf("%s: its dates: %+v", name, overlap)
		}
		if want := "They already have time off on Tue 20 Oct, 13:00–17:00. Change that instead."; err.Error() != want {
			t.Fatalf("%s: the refusal in words: %q, want %q", name, err.Error(), want)
		}
	}
	if len(h.eventsOf(sam)) != 1 {
		t.Fatal("nothing written")
	}
	for name, in := range map[string]TimeOffInput{
		"a morning ending as it starts":  hours(day.Add(9*time.Hour), from),
		"an evening starting as it ends": hours(to, day.Add(20*time.Hour)),
	} {
		if _, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, in); err != nil {
			t.Fatalf("%s stands: %v", name, err)
		}
	}
}

// Time off set for someone is in their zone, not the admin's: an all-day
// day is their day, and an overlap is named on their clock, even when the
// request names the admin's zone.
func TestTimeOffForSomeoneIsInTheirZone(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	h.store.hints[personOf(sam)] = models.ZoneHints{Stored: "Asia/Kolkata"}
	h.store.hints[personOf(ana)] = models.ZoneHints{Stored: "America/Los_Angeles"}
	got, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 1))
	if err != nil {
		t.Fatal(err)
	}
	if e := h.store.events[uuid.MustParse(got.ID)]; e == nil || e.TZ != "Asia/Kolkata" {
		t.Fatalf("in Sam's zone: %+v", e)
	}
	// Sam's own 02:00-04:00 on 22 Oct in Kolkata is the afternoon of 21 Oct
	// in Los Angeles.
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 22, 2, 0, 0, 0, kolkata)
	to := from.Add(2 * time.Hour)
	if _, err := h.s.Create(context.Background(), sam, EventInput{Kind: EventAway, Title: "Flight", Start: When{At: &from, Zone: "Asia/Kolkata"}, End: When{At: &to, Zone: "Asia/Kolkata"}}); err != nil {
		t.Fatal(err)
	}
	a, b := from.Add(-time.Hour), to.Add(time.Hour)
	_, err = h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid,
		TimeOffInput{Start: When{At: &a, Zone: "America/Los_Angeles"}, End: When{At: &b, Zone: "America/Los_Angeles"}})
	var overlap *TimeOffOverlapError
	if !errors.As(err, &overlap) {
		t.Fatalf("409 naming Sam's flight: %v", err)
	}
	if overlap.Start != "2026-10-22" || overlap.End != "2026-10-23" {
		t.Fatalf("its dates are Sam's: %+v", overlap)
	}
	if want := "They already have time off on Thu 22 Oct, 02:00–04:00. Change that instead."; err.Error() != want {
		t.Fatalf("on Sam's clock: %q, want %q", err.Error(), want)
	}
}

// An overlap is named in the zone its time off was entered in, before the
// person's: Sam lives in Kolkata, and the evening he set off in Lisbon is
// named on Lisbon's clock, its dates Lisbon's.
func TestTimeOffOverTheirTimeOffIsNamedInItsOwnZone(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	h.store.hints[personOf(sam)] = models.ZoneHints{Stored: "Asia/Kolkata"}
	h.store.hints[personOf(ana)] = models.ZoneHints{Stored: "America/Los_Angeles"}
	lisbon, err := time.LoadLocation("Europe/Lisbon")
	if err != nil {
		t.Fatal(err)
	}
	// 20:00-22:00 in Lisbon, three days from now: past midnight in Kolkata.
	now := h.clock.In(lisbon)
	from := time.Date(now.Year(), now.Month(), now.Day()+3, 20, 0, 0, 0, lisbon)
	to := from.Add(2 * time.Hour)
	talk, err := h.s.Create(context.Background(), sam, EventInput{Kind: EventAway, Title: "Talk", Start: When{At: &from, Zone: "Europe/Lisbon"}, End: When{At: &to, Zone: "Europe/Lisbon"}})
	if err != nil {
		t.Fatal(err)
	}
	e := h.store.events[uuid.MustParse(talk.ID)]
	if e == nil || e.TZ != "Europe/Lisbon" {
		t.Fatalf("entered in Lisbon: %+v", e)
	}
	a, b := from.Add(-time.Hour), to.Add(time.Hour)
	_, err = h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid,
		TimeOffInput{Start: When{At: &a, Zone: "America/Los_Angeles"}, End: When{At: &b, Zone: "America/Los_Angeles"}})
	var overlap *TimeOffOverlapError
	if !errors.As(err, &overlap) {
		t.Fatalf("409 naming Sam's talk: %v", err)
	}
	if overlap.Start != from.Format(dateLayout) || overlap.End != from.AddDate(0, 0, 1).Format(dateLayout) {
		t.Fatalf("its dates are Lisbon's: %+v", overlap)
	}
	words := whenWords(e, lisbon)
	if !strings.HasSuffix(words, ", 20:00–22:00") {
		t.Fatalf("Lisbon's clock: %q", words)
	}
	if want := "They already have time off on " + words + ". Change that instead."; err.Error() != want {
		t.Fatalf("on Lisbon's clock: %q, want %q", err.Error(), want)
	}
}

// A date in a zone where midnight is skipped: Santiago's daylight time
// started at midnight on 3 Sep 2023 (00:00 was 01:00), and Apia skipped 30
// Dec 2011 (29 Dec 23:59:59 -10 was followed by 31 Dec 00:00 +14). A
// midnight built in such a zone lands on the day before, so these are
// fixed past instants, not today's.
func TestDateInWhereMidnightIsSkipped(t *testing.T) {
	for name, c := range map[string]struct {
		at   time.Time
		zone string
		end  bool
		want string
	}{
		"a start on Santiago's jump day":        {time.Date(2023, 9, 3, 15, 0, 0, 0, time.UTC), "America/Santiago", false, "2023-09-03"},
		"an end the day before Santiago's jump": {time.Date(2023, 9, 2, 22, 0, 0, 0, time.UTC), "America/Santiago", true, "2023-09-03"},
		"an end as Apia's 31 Dec 2011 begins":   {time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC), "Pacific/Apia", true, "2011-12-31"},
	} {
		if got := dateIn(c.at, c.zone, c.end); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// An admin's time off is set by another admin as anyone's is: it is Bo's,
// set by Ana.
func TestAnAdminSetsAnotherAdminsTimeOff(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, bo := h.adminOf("Ana"), h.adminOf("Bo")
	got, err := h.s.setTimeOffFor(context.Background(), ana, bo.UserDgraphInfo.Uuid, h.days(2, 3))
	if err != nil {
		t.Fatal(err)
	}
	if e := h.store.events[uuid.MustParse(got.ID)]; e == nil || e.CreatedBy != personOf(bo) || e.SetBy == nil || *e.SetBy != personOf(ana) {
		t.Fatalf("Bo's own, set by Ana: %+v", e)
	}
}

// An admin who sets their own time off through the admin route sets it as
// theirs: no one else set it, so it has no set_by and the card shows no
// "Set by". The audit row is still written first.
func TestAnAdminsOwnTimeOffHasNoSetBy(t *testing.T) {
	h := newHarness(t)
	audit := timeOffAudit(t, false)
	catchNotices(t)
	ana := h.adminOf("Ana")
	got, err := h.s.setTimeOffFor(context.Background(), ana, ana.UserDgraphInfo.Uuid, h.days(2, 3))
	if err != nil {
		t.Fatal(err)
	}
	if len(*audit) != 1 || (*audit)[0].action != timeOffSetFor || (*audit)[0].actor != personOf(ana) {
		t.Fatalf("the audit row is written as before: %+v", *audit)
	}
	if e := h.store.events[uuid.MustParse(got.ID)]; e == nil || e.SetBy != nil {
		t.Fatalf("their own time off has no set_by: %+v", e)
	}
	mine, err := h.s.Get(context.Background(), ana, got.ID)
	if err != nil || mine.SetBy != nil {
		t.Fatalf("Ana's card shows no Set by: %+v %v", mine, err)
	}
}

func TestTimeOffForSomeoneReadsNothingElseOfTheirs(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	at := h.clock.AddDate(0, 0, 3).Truncate(time.Hour).Add(10 * time.Hour)
	start, end := timed(at, 60, "UTC")
	meeting, err := h.s.Create(context.Background(), sam, EventInput{Title: "Secret board review", Notes: "Terms", Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 3))
	if err != nil {
		t.Fatalf("an ordinary meeting in the range is no overlap: %v", err)
	}
	if got.ID == meeting.ID || got.Title == meeting.Title || got.Notes != "" {
		t.Fatalf("the answer holds only the event written: %+v", got)
	}
	if asked := h.store.spanKinds(); !slices.Equal(asked, []string{string(EventAway)}) {
		t.Fatalf("the one read of Sam's calendar is their time off: %v", asked)
	}
}

func TestNoAuditRowNoTimeOff(t *testing.T) {
	h := newHarness(t)
	audit := timeOffAudit(t, true)
	told := catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	_, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(2, 3))
	if !errors.Is(err, auditBusiness.ErrNotRecorded) {
		t.Fatalf("no row, no change: %v", err)
	}
	if len(*audit) != 1 || len(h.eventsOf(sam)) != 0 || len(told.notices) != 0 || len(h.emitted) != 0 {
		t.Fatalf("no event, no notice: rows %d events %d notices %d emitted %d", len(*audit), len(h.eventsOf(sam)), len(told.notices), len(h.emitted))
	}
}

func TestSetByIsShownWithTheDetailsAndGoesWhenTheyChangeIt(t *testing.T) {
	h := newHarness(t)
	timeOffAudit(t, false)
	catchNotices(t)
	ana, sam := h.adminOf("Ana"), h.member("Sam")
	in := h.days(2, 3)
	in.OutOfOffice = &OOOInput{Decline: models.OOODeclineNew}
	got, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, in)
	if err != nil {
		t.Fatal(err)
	}
	if rules, _ := h.store.oooRules(context.Background(), []uuid.UUID{uuid.MustParse(got.ID)}); rules[uuid.MustParse(got.ID)].Decline != models.OOODeclineNew {
		t.Fatal("the decline rule the admin turned on is kept")
	}
	mine, err := h.s.Get(context.Background(), sam, got.ID)
	if err != nil || mine.SetBy == nil || mine.SetBy.UUID != ana.UserDgraphInfo.Uuid || mine.SetBy.Name == "" {
		t.Fatalf("Sam reads who set it: %+v %v", mine, err)
	}
	if busy := busyView(*mine); busy.SetBy != nil {
		t.Fatalf("a busy-only viewer never sees who set it: %+v", busy.SetBy)
	}
	title := "Away: Lisbon"
	if _, err := h.s.Update(context.Background(), sam, got.ID, EventPatch{Sequence: &mine.Sequence, Title: &title}); err != nil {
		t.Fatal(err)
	}
	if e := h.store.events[uuid.MustParse(got.ID)]; e.SetBy != nil {
		t.Fatalf("Sam's own change makes it theirs alone: set_by %v", e.SetBy)
	}
	after, err := h.s.Get(context.Background(), sam, got.ID)
	if err != nil || after.SetBy != nil {
		t.Fatalf("no one else set it now: %+v %v", after, err)
	}
}

// kindSpans is the person's own events of kind that could touch w, as
// models.KindSpansOf reads them: live single events touching w and live
// series starting by its end, then those series' overrides (trashed and
// cancelled ones too), each holding only its times and rules.
func (m *memStore) kindSpans(_ context.Context, person uuid.UUID, kind EventKind, w models.Window) ([]*models.Event, error) {
	m.countRead("kindSpans")
	m.readMu.Lock()
	m.spansAsked = append(m.spansAsked, string(kind))
	m.readMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*models.Event
	series := map[uuid.UUID]bool{}
	for _, e := range m.events {
		if e.CreatedBy != person || e.Kind != string(kind) || e.DeletedAt != nil || e.Status == statusCancelled || e.SeriesID != nil {
			continue
		}
		if e.RRule == "" && !inWindow(e, w) {
			continue
		}
		if start, _ := spanOf(e); e.RRule != "" && start.After(w.To) {
			continue
		}
		series[e.ID] = e.RRule != ""
		out = append(out, timesAndRules(e))
	}
	for _, e := range m.events {
		if e.SeriesID != nil && series[*e.SeriesID] {
			out = append(out, timesAndRules(e))
		}
	}
	return out, nil
}

// timesAndRules is e as models.KindSpansOf reads it: never a title or notes.
func timesAndRules(e *models.Event) *models.Event {
	return &models.Event{ID: e.ID, Kind: e.Kind, StartAt: e.StartAt, EndAt: e.EndAt, StartDate: e.StartDate, EndDate: e.EndDate, TZ: e.TZ,
		RRule: e.RRule, UntilAt: e.UntilAt, SeriesID: e.SeriesID, RecurrenceID: e.RecurrenceID, Exdates: e.Exdates, Rdates: e.Rdates,
		Status: e.Status, DeletedAt: e.DeletedAt}
}

// spanKinds is the kinds kindSpans was asked for, in order.
func (m *memStore) spanKinds() []string {
	m.readMu.Lock()
	defer m.readMu.Unlock()
	return slices.Clone(m.spansAsked)
}

// setForSam is Sam's time off for one day from fromDay, as Ana, an admin,
// set it for him: its stored row, set_by Ana. weekly makes it a series, its
// rule written to the row as weeklyAway's is.
func (h *harness) setForSam(ana, sam *model.UserInfo, fromDay int, weekly bool) *models.Event {
	h.t.Helper()
	got, err := h.s.setTimeOffFor(context.Background(), ana, sam.UserDgraphInfo.Uuid, h.days(fromDay, 1))
	if err != nil {
		h.t.Fatal(err)
	}
	e := h.store.events[uuid.MustParse(got.ID)]
	if e == nil || e.SetBy == nil || *e.SetBy != personOf(ana) {
		h.t.Fatalf("set_by names Ana: %+v", e)
	}
	if weekly {
		e.RRule = "FREQ=WEEKLY"
	}
	return e
}

// oldRouteDays is an /event route's change to all-day time off: its title,
// and its days from date for n days as the web sends them (the reader's
// midnights, UTC here).
func oldRouteDays(title, date string, n int) adapter.CreateOrUpdateEventInput {
	first, _ := time.Parse(dateLayout, date)
	return adapter.CreateOrUpdateEventInput{Title: title, StartTime: first.Format(time.RFC3339), EndTime: first.AddDate(0, 0, n).Format(time.RFC3339)}
}

// Whatever door Sam changes the time off Ana set for him through, the change
// makes it his alone: set_by goes (V-1705, 801-F1). The acting member
// decides: an agent or token acting for Sam (the AI schedule agent edits
// through the /event routes as its member) is Sam; one acting for Ana, the
// admin, can't change Sam's time off at all, so set_by stays.
func TestTheirOwnChangeOnEveryDoorMakesItTheirs(t *testing.T) {
	asToken := helpers.WithActsThroughToken(context.Background())
	start := func(t *testing.T) (*harness, *model.UserInfo, *model.UserInfo) {
		h := newHarness(t)
		timeOffAudit(t, false)
		catchNotices(t)
		return h, h.adminOf("Ana"), h.member("Sam")
	}
	theirs := func(t *testing.T, e *models.Event) {
		t.Helper()
		if e == nil || e.SetBy != nil {
			t.Fatalf("Sam's own change makes it his alone, set_by gone: %+v", e)
		}
	}
	t.Run("Sam's own agent on the old route (update)", func(t *testing.T) {
		h, ana, sam := start(t)
		e := h.setForSam(ana, sam, 2, false)
		if err := h.s.legacyUpdate(asToken, e.ID, oldRouteDays("Away in Lisbon", e.StartDate, 1), sam); err != nil {
			t.Fatal(err)
		}
		theirs(t, h.store.events[e.ID])
	})
	t.Run("Ana's own agent changes nothing of Sam's: set_by stays", func(t *testing.T) {
		h, ana, sam := start(t)
		e := h.setForSam(ana, sam, 2, false)
		if err := h.s.legacyUpdate(asToken, e.ID, oldRouteDays("Away in Lisbon", e.StartDate, 1), ana); err == nil {
			t.Fatal("Ana's agent changed Sam's time off")
		}
		if got := h.store.events[e.ID]; got.SetBy == nil || *got.SetBy != personOf(ana) || got.Title == "Away in Lisbon" {
			t.Fatalf("set_by still names Ana, the row unchanged: %+v", got)
		}
	})
	// Time off doesn't repeat yet: check refuses it on a series write (the
	// whole series, this and following), so no one's repeating time off has
	// set_by today. These two rows reach those writes' clear with Ana's
	// weekly row made a plain event: the clear holds for any event set_by is
	// on, the day time off may repeat.
	repeating := func(h *harness, ana, sam *model.UserInfo) *models.Event {
		e := h.setForSam(ana, sam, 2, true)
		e.Kind = string(EventPlain)
		return e
	}
	t.Run("the whole series on the old route (updateSeries)", func(t *testing.T) {
		h, ana, sam := start(t)
		e := repeating(h, ana, sam)
		if err := h.s.legacyUpdate(context.Background(), e.ID, oldRouteDays("Away in Lisbon", e.StartDate, 1), sam); err != nil {
			t.Fatal(err)
		}
		theirs(t, h.store.events[e.ID])
	})
	t.Run("one instance on the old route (updateThis)", func(t *testing.T) {
		h, ana, sam := start(t)
		e := h.setForSam(ana, sam, 2, true)
		second, _ := time.Parse(dateLayout, e.StartDate)
		date := second.AddDate(0, 0, 7).Format(dateLayout)
		if err := h.s.legacyUpdateAt(context.Background(), instanceRef(e.ID, utcMidnightOf(date), true), oldRouteDays("Away in Lisbon", date, 1), sam); err != nil {
			t.Fatal(err)
		}
		var changed *models.Event
		for _, o := range h.eventsOf(sam) {
			if o.SeriesID != nil && *o.SeriesID == e.ID && o.RecurrenceID != nil {
				changed = o
			}
		}
		theirs(t, changed)
	})
	t.Run("this and following on the calendar's own route (splitAt)", func(t *testing.T) {
		h, ana, sam := start(t)
		e := repeating(h, ana, sam)
		second, _ := time.Parse(dateLayout, e.StartDate)
		ref := instanceRef(e.ID, utcMidnightOf(second.AddDate(0, 0, 7).Format(dateLayout)), true)
		title := "Away in Lisbon"
		if _, err := h.s.Update(context.Background(), sam, ref, EventPatch{Sequence: &e.Sequence, Title: &title, Scope: "following"}); err != nil {
			t.Fatal(err)
		}
		var fresh *models.Event
		for _, o := range h.eventsOf(sam) {
			if o.ID != e.ID && o.SeriesID == nil && o.RRule != "" {
				fresh = o
			}
		}
		theirs(t, fresh)
	})
	t.Run("a CalDAV PUT by Sam's token (davEdit)", func(t *testing.T) {
		h, ana, sam := start(t)
		e := h.setForSam(ana, sam, 2, false)
		cal := e.CalendarID.String()
		ics, tag, err := h.s.DAVEvent(asToken, sam, cal, e.ID.String())
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(ics), "\r\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "SUMMARY:") {
				lines[i] = "SUMMARY:Away in Lisbon"
			}
		}
		if _, err := h.s.DAVPut(asToken, sam, cal, e.ID.String(), []byte(strings.Join(lines, "\r\n")), tag, ""); err != nil {
			t.Fatal(err)
		}
		if got := h.store.events[e.ID]; got.Title != "Away in Lisbon" {
			t.Fatalf("the PUT changed it: %q", got.Title)
		}
		theirs(t, h.store.events[e.ID])
	})
}
