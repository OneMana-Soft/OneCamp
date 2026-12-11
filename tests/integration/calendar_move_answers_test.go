//go:build integration
// +build integration

package integration_test

// V-816: moving an event asks its guests again. An answer given before an
// event's time moved reads as awaiting for the new time, with the earlier
// answer kept and shown; the answer rows themselves are never rewritten.

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	eventController "github.com/akashc777/OneCamp/controllers/Calendar"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func timesSetAtMigration(t *testing.T, dir string) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "migrations", "*_calendar_event_times_set_at."+dir+".sql"))
	if len(matches) != 1 {
		t.Fatalf("want one calendar_event_times_set_at %s migration, found %v", dir, matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The migration goes up, down and up again on Postgres 12, and an event
// written before it keeps every answer (the column is NULL).
func TestCalendarTimesSetAtMigrationUpDownUp(t *testing.T) {
	up, down := timesSetAtMigration(t, "up"), timesSetAtMigration(t, "down")
	if strings.Contains(strings.ToUpper(up), "DEFAULT") || strings.Contains(strings.ToUpper(up), "UPDATE ") {
		t.Fatal("no default and no back-fill: NULL means every answer stands")
	}
	env := integration.SetupEnv(t)
	for i, step := range []struct {
		sql  string
		want bool
	}{{"", true}, {down, false}, {up, true}, {down, false}, {up, true}, {up, true}} {
		if step.sql != "" {
			if _, err := env.PG.Exec(step.sql); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		if got := columnExists(t, env, "events", "times_set_at"); got != step.want {
			t.Fatalf("step %d: events.times_set_at exists = %v", i, got)
		}
	}
	var nullable string
	if err := env.PG.QueryRow(`SELECT is_nullable FROM information_schema.columns WHERE table_name = 'events' AND column_name = 'times_set_at'`).Scan(&nullable); err != nil || nullable != "YES" {
		t.Fatalf("times_set_at nullable = %q (%v)", nullable, err)
	}
}

func TestMovingAnEventAsksItsGuestsAgain(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	ctx := context.Background()
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	jo := seedCalendarPerson(t, env.PG, dg, "Jo")

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2)
	at := func(hour int) string { return day.Add(time.Duration(hour) * time.Hour).Format(time.RFC3339) }
	from, to := day.Format(time.RFC3339), day.Add(24*time.Hour).Format(time.RFC3339)

	code, body := v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"title":"Planning","start":{"at":"`+at(9)+`","zone":"UTC"},"end":{"at":"`+at(10)+`"},`+
			`"attendees":[{"user_uuid":"`+ana.UserDgraphInfo.Uuid+`"},{"user_uuid":"`+ben.UserDgraphInfo.Uuid+`"}]}`, "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, body)
	}
	id := dataEvent(t, body).ID
	say := func(name, a string) {
		t.Helper()
		who := ana
		if name == "Ben" {
			who = ben
		}
		if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+id+"/answer", who, `{"answer":"`+a+`"}`, id); code != 200 {
			t.Fatalf("%s says %s: %d %v", name, a, code, body)
		}
	}
	say("Ana", "declined")
	say("Ben", "accepted")

	read := func() calendarBusiness.Event {
		t.Helper()
		for _, e := range apiList(t, sam, from, to) {
			if e.ID == id {
				return e
			}
		}
		t.Fatal("Sam's event isn't on his calendar")
		return calendarBusiness.Event{}
	}
	declines := func(e calendarBusiness.Event) int {
		n := 0
		for _, a := range e.Attendees {
			if a.Response == "declined" {
				n++
			}
		}
		return n
	}
	type row struct{ response, at string }
	stored := func() map[string]row {
		t.Helper()
		rs, err := env.PG.Query(`SELECT u.display_name, a.response, COALESCE(a.responded_at::text, '') FROM event_attendees a JOIN users u ON u.id = a.user_id WHERE a.event_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		out := map[string]row{}
		for rs.Next() {
			var name string
			var r row
			if err := rs.Scan(&name, &r.response, &r.at); err != nil {
				t.Fatal(err)
			}
			out[name] = r
		}
		return out
	}
	sequence := func() (int, bool) {
		t.Helper()
		var seq int
		var set bool
		if err := env.PG.QueryRow(`SELECT sequence, times_set_at IS NOT NULL FROM events WHERE id = $1`, id).Scan(&seq, &set); err != nil {
			t.Fatal(err)
		}
		return seq, set
	}

	// A title edit: both answers stand, and the event's time was never set.
	e := read()
	if code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+id, sam,
		`{"sequence":`+itoa(e.Sequence)+`,"notify":"none","title":"Planning (room 2)"}`, id); code != 200 {
		t.Fatalf("title edit: %d %v", code, body)
	}
	e = read()
	if a, b := guestOf(e, "Ana"), guestOf(e, "Ben"); a == nil || b == nil || a.Response != "declined" || b.Response != "accepted" || a.EarlierAnswer != nil || b.EarlierAnswer != nil {
		t.Fatalf("after a title edit: Ana %+v, Ben %+v", a, b)
	}
	if _, set := sequence(); set {
		t.Fatal("a title edit set times_set_at")
	}

	// A time move: both read as awaiting, with what they said before.
	before := stored()
	seqBefore, _ := sequence()
	if code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+id, sam,
		`{"sequence":`+itoa(e.Sequence)+`,"notify":"none","start":{"at":"`+at(14)+`","zone":"UTC"},"end":{"at":"`+at(15)+`"}}`, id); code != 200 {
		t.Fatalf("move: %d %v", code, body)
	}
	e = read()
	for name, was := range map[string]string{"Ana": "declined", "Ben": "accepted"} {
		g := guestOf(e, name)
		if g == nil || g.Response != "needs_action" || g.EarlierAnswer == nil || g.EarlierAnswer.Response != was || g.EarlierAnswer.AnsweredAt == nil || g.EarlierAnswer.AnsweredAt.IsZero() {
			t.Errorf("after the move, %s: %+v (earlier %+v), want needs_action with earlier %s", name, g, g.EarlierAnswer, was)
		}
	}
	if n := declines(e); n != 0 {
		t.Errorf("after the move, %d can't go, want 0", n)
	}
	// The store's answers are as they were: the answer row is the history.
	after := stored()
	for _, name := range []string{"Ana", "Ben"} {
		if before[name] != after[name] || after[name].at == "" {
			t.Errorf("%s's stored answer %v became %v", name, before[name], after[name])
		}
	}
	if seq, set := sequence(); seq != seqBefore+1 || !set {
		t.Errorf("the move: sequence %d -> %d (want one UPDATE), times_set_at set %v", seqBefore, seq, set)
	}

	// Ben's export says he hasn't answered the new time.
	var ics bytes.Buffer
	if _, err := calendarBusiness.Events.Export(ctx, ben, &ics); err != nil {
		t.Fatal(err)
	}
	unfolded := strings.ReplaceAll(ics.String(), "\r\n ", "")
	found := false
	for _, line := range strings.Split(unfolded, "\r\n") {
		if strings.HasPrefix(line, "ATTENDEE") && strings.Contains(strings.ToLower(line), strings.ToLower(ben.UserDgraphInfo.EmailID)) {
			found = true
			if !strings.Contains(line, "PARTSTAT=NEEDS-ACTION") {
				t.Errorf("Ben's export after the move: %s", line)
			}
		}
	}
	if !found {
		t.Errorf("Ben isn't in his own export")
	}

	// Jo sees Sam's calendar as busy alone: no guests, no earlier answers.
	samCal, err := calendarBusiness.Events.PersonCalendar(ctx, jo, sam.UserDgraphInfo.Uuid)
	if err != nil {
		t.Fatal(err)
	}
	req := call(t, eventController.ListEventsOnCalendars, http.MethodGet, "/calendar/calendars/events?ids="+samCal.String()+"&from="+from+"&to="+to, jo, "", nil)
	if req.Code != http.StatusOK {
		t.Fatalf("Jo's look: %d %s", req.Code, req.Body.String())
	}
	if s := req.Body.String(); !strings.Contains(s, "Busy") || strings.Contains(s, "earlier_answer") || strings.Contains(s, "Planning") || strings.Contains(s, ana.UserDgraphInfo.Uuid) {
		t.Errorf("Jo, who sees busy alone, sees: %.400s", s)
	}

	// Ana says yes to the new time: her answer stands, the earlier one goes.
	say("Ana", "accepted")
	if a := guestOf(read(), "Ana"); a == nil || a.Response != "accepted" || a.EarlierAnswer != nil {
		t.Errorf("Ana answered again: %+v", a)
	}

	// One occurrence of a series moved on its own resets that one alone.
	code, body = v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"title":"Stand-up","start":{"at":"`+at(8)+`","zone":"UTC"},"end":{"at":"`+day.Add(8*time.Hour+15*time.Minute).Format(time.RFC3339)+`"},`+
			`"recurrence":{"rule":"FREQ=DAILY;COUNT=3"},"attendees":[{"user_uuid":"`+ana.UserDgraphInfo.Uuid+`"}]}`, "")
	if code != http.StatusCreated {
		t.Fatalf("create series: %d %v", code, body)
	}
	series := dataEvent(t, body).ID
	if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+series+"/answer", ana, `{"answer":"accepted"}`, series); code != 200 {
		t.Fatalf("Ana says yes to all: %d %v", code, body)
	}
	threeDays := day.Add(72 * time.Hour).Format(time.RFC3339)
	standUps := func() []calendarBusiness.Event {
		var out []calendarBusiness.Event
		for _, e := range apiList(t, sam, from, threeDays) {
			if e.Title == "Stand-up" {
				out = append(out, e)
			}
		}
		if len(out) != 3 {
			t.Fatalf("%d stand-ups, want 3", len(out))
		}
		return out
	}
	in := standUps()
	moved := day.Add(24*time.Hour + 9*time.Hour)
	if code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+in[1].ID, sam,
		`{"sequence":`+itoa(in[1].Sequence)+`,"notify":"none","scope":"this","start":{"at":"`+moved.Format(time.RFC3339)+`","zone":"UTC"},"end":{"at":"`+moved.Add(15*time.Minute).Format(time.RFC3339)+`"}}`, in[1].ID); code != 200 {
		t.Fatalf("moving one stand-up: %d %v", code, body)
	}
	want := []string{"accepted", "needs_action", "accepted"}
	for i, e := range standUps() {
		g := guestOf(e, "Ana")
		if g == nil || g.Response != want[i] || (want[i] == "needs_action") != (g.EarlierAnswer != nil) {
			t.Errorf("stand-up %d after one moved: %+v, want %s", i, g, want[i])
		}
	}
}

// A guest who may change the event moves it (V-816, CR-545 F2/F5/F1,
// CR-544 FIX-1): their own answer stands for the time they picked, in the
// PATCH's own reply and in a fresh read, while the other guest is asked
// again. A mover whose answer was already for an older time is not given it
// back. A zone written under its other name moves nothing. An all-day move
// and a whole-series move ask again too.
func TestAGuestWhoMovesAnEventKeepsTheirOwnAnswer(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2)
	at := func(hour int) string { return day.Add(time.Duration(hour) * time.Hour).Format(time.RFC3339) }
	from, to := day.Format(time.RFC3339), day.Add(72*time.Hour).Format(time.RFC3339)

	code, body := v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"title":"Review","guests_can_modify":true,"start":{"at":"`+at(9)+`","zone":"Asia/Kolkata"},"end":{"at":"`+at(10)+`"},`+
			`"attendees":[{"user_uuid":"`+ana.UserDgraphInfo.Uuid+`"},{"user_uuid":"`+ben.UserDgraphInfo.Uuid+`"}]}`, "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, body)
	}
	id := dataEvent(t, body).ID
	say := func(name, event, a string) {
		t.Helper()
		who := ana
		if name == "Ben" {
			who = ben
		}
		if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+event+"/answer", who, `{"answer":"`+a+`"}`, event); code != 200 {
			t.Fatalf("%s says %s: %d %v", name, a, code, body)
		}
	}
	readAs := func(name string) calendarBusiness.Event {
		t.Helper()
		viewer := sam
		switch name {
		case "Ana":
			viewer = ana
		case "Ben":
			viewer = ben
		}
		for _, e := range apiList(t, viewer, from, to) {
			if e.ID == id {
				return e
			}
		}
		t.Fatalf("the event isn't on %s's calendar", name)
		return calendarBusiness.Event{}
	}
	// stands checks each guest's answer on e: "accepted" stands with no
	// earlier answer, "asked" reads awaiting with the earlier answer kept.
	stands := func(what string, e calendarBusiness.Event, want map[string]string) {
		t.Helper()
		for name, w := range want {
			g := guestOf(e, name)
			switch {
			case g == nil:
				t.Errorf("%s: %s isn't a guest", what, name)
			case w == "asked" && (g.Response != "needs_action" || g.EarlierAnswer == nil):
				t.Errorf("%s: %s %+v (earlier %+v), want asked again", what, name, g, g.EarlierAnswer)
			case w != "asked" && (g.Response != w || g.EarlierAnswer != nil):
				t.Errorf("%s: %s %+v (earlier %+v), want %s standing", what, name, g, g.EarlierAnswer, w)
			}
		}
	}
	timesSet := func() bool {
		t.Helper()
		var set bool
		if err := env.PG.QueryRow(`SELECT times_set_at IS NOT NULL FROM events WHERE id = $1`, id).Scan(&set); err != nil {
			t.Fatal(err)
		}
		return set
	}
	patch := func(what, name, event, json string) calendarBusiness.Event {
		t.Helper()
		who := sam
		switch name {
		case "Ana":
			who = ana
		case "Ben":
			who = ben
		}
		code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+event, who, json, event)
		if code != 200 {
			t.Fatalf("%s: %d %v", what, code, body)
		}
		return dataEvent(t, body)
	}
	say("Ana", id, "accepted")
	say("Ben", id, "accepted")

	// The same zone under its other name: nobody is asked again (one rule
	// with the changed-event notice, helpers.SameZone).
	e := readAs("Sam")
	patch("the zone's other name", "Sam", id, `{"sequence":`+itoa(e.Sequence)+`,"notify":"none","start":{"at":"`+at(9)+`","zone":"Asia/Calcutta"},"end":{"at":"`+at(10)+`"}}`)
	stands("after the zone's other name", readAs("Sam"), map[string]string{"Ana": "accepted", "Ben": "accepted"})
	if timesSet() {
		t.Error("the zone's other name set times_set_at")
	}

	// Ana moves it: her answer stands in her reply and in fresh reads.
	e = readAs("Ana")
	reply := patch("Ana moves it", "Ana", id, `{"sequence":`+itoa(e.Sequence)+`,"notify":"none","start":{"at":"`+at(11)+`","zone":"Asia/Kolkata"},"end":{"at":"`+at(12)+`"}}`)
	stands("Ana's own reply to her move", reply, map[string]string{"Ana": "accepted", "Ben": "asked"})
	stands("Ana's read after her move", readAs("Ana"), map[string]string{"Ana": "accepted", "Ben": "asked"})
	stands("Sam's read after Ana's move", readAs("Sam"), map[string]string{"Ana": "accepted", "Ben": "asked"})

	// Ben, whose yes was for 9:00, moves it again: his old yes isn't given
	// back for a time he never said yes to, and Ana's is now for an older time.
	e = readAs("Ben")
	reply = patch("Ben moves it", "Ben", id, `{"sequence":`+itoa(e.Sequence)+`,"notify":"none","start":{"at":"`+at(13)+`","zone":"Asia/Kolkata"},"end":{"at":"`+at(14)+`"}}`)
	stands("Ben's own reply to his move", reply, map[string]string{"Ana": "asked", "Ben": "asked"})
	stands("Sam's read after Ben's move", readAs("Sam"), map[string]string{"Ana": "asked", "Ben": "asked"})

	// An all-day move asks again.
	say("Ana", id, "accepted")
	e = readAs("Sam")
	date := func(d time.Time) string { return d.Format("2006-01-02") }
	patch("all day", "Sam", id, `{"sequence":`+itoa(e.Sequence)+`,"notify":"none","start":{"date":"`+date(day)+`"},"end":{"date":"`+date(day.AddDate(0, 0, 1))+`"}}`)
	stands("after an all-day move", readAs("Sam"), map[string]string{"Ana": "asked", "Ben": "asked"})

	// A whole series moved asks again on every occurrence.
	code, body = v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"title":"Sync","start":{"at":"`+at(7)+`","zone":"UTC"},"end":{"at":"`+day.Add(7*time.Hour+30*time.Minute).Format(time.RFC3339)+`"},`+
			`"recurrence":{"rule":"FREQ=DAILY;COUNT=3"},"attendees":[{"user_uuid":"`+ana.UserDgraphInfo.Uuid+`"}]}`, "")
	if code != http.StatusCreated {
		t.Fatalf("create series: %d %v", code, body)
	}
	series := dataEvent(t, body)
	say("Ana", series.ID, "accepted")
	patch("the whole series moves", "Sam", series.ID, `{"sequence":`+itoa(series.Sequence)+`,"notify":"none","scope":"all","start":{"at":"`+at(8)+`","zone":"UTC"},"end":{"at":"`+day.Add(8*time.Hour+30*time.Minute).Format(time.RFC3339)+`"}}`)
	n := 0
	for _, e := range apiList(t, sam, from, to) {
		if e.Title == "Sync" {
			n++
			stands("an occurrence after the whole series moved", e, map[string]string{"Ana": "asked"})
		}
	}
	if n != 3 {
		t.Errorf("%d syncs after the series moved, want 3", n)
	}
}

// TestAGuestWhoMovesPartOfASeriesKeepsTheirOwnAnswer: a guest who may change
// a series (guests_can_modify) moves one occurrence, "this and following" or
// all of it; their reply and a re-read keep their own answer where it stood,
// and the other guest is asked again. A mover is kept only for the
// occurrence they moved, and only where their answer stood: an occurrence
// someone else moved since still asks them (V-816, CR-555 N2/F6, CR-554 N3,
// the probe zz_probe554 adopted).
func TestAGuestWhoMovesPartOfASeriesKeepsTheirOwnAnswer(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	people := map[string]*userModels.UserInfo{"Sam": sam, "Ana": ana, "Ben": ben}
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2)
	from, to := day.Format(time.RFC3339), day.Add(5*24*time.Hour).Format(time.RFC3339)
	// series makes title, daily four times, with Ana and Ben, who both said
	// yes to all of it, and answers its occurrences as Sam reads them.
	series := func(title string) func() []calendarBusiness.Event {
		t.Helper()
		code, body := v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
			`{"title":"`+title+`","guests_can_modify":true,"start":{"at":"`+day.Add(7*time.Hour).Format(time.RFC3339)+`","zone":"UTC"},"end":{"at":"`+day.Add(7*time.Hour+30*time.Minute).Format(time.RFC3339)+`","zone":"UTC"},`+
				`"recurrence":{"rule":"FREQ=DAILY;COUNT=4"},"attendees":[{"user_uuid":"`+ana.UserDgraphInfo.Uuid+`"},{"user_uuid":"`+ben.UserDgraphInfo.Uuid+`"}]}`, "")
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		id := dataEvent(t, body).ID
		for _, who := range []string{"Ana", "Ben"} {
			if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+id+"/answer", people[who], `{"answer":"accepted"}`, id); code != 200 {
				t.Fatalf("%s answers %s: %d %v", who, title, code, body)
			}
		}
		return func() []calendarBusiness.Event {
			var out []calendarBusiness.Event
			for _, e := range apiList(t, sam, from, to) {
				if e.Title == title {
					out = append(out, e)
				}
			}
			if len(out) != 4 {
				t.Fatalf("%s: %d occurrences, want 4", title, len(out))
			}
			return out
		}
	}
	expect := func(what string, e calendarBusiness.Event, want map[string]string) {
		t.Helper()
		for name, response := range want {
			if g := guestOf(e, name); g == nil || g.Response != response {
				t.Errorf("%s: %s reads %+v, want %s", what, name, g, response)
			}
		}
	}
	move := func(what, who string, e calendarBusiness.Event, scope string, shift time.Duration) calendarBusiness.Event {
		t.Helper()
		s := (*e.Start.At).Add(shift)
		code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+e.ID, people[who],
			`{"sequence":`+itoa(e.Sequence)+`,"notify":"none","scope":"`+scope+`","start":{"at":"`+s.Format(time.RFC3339)+`","zone":"UTC"},"end":{"at":"`+s.Add(30*time.Minute).Format(time.RFC3339)+`","zone":"UTC"}}`, e.ID)
		if code != 200 {
			t.Fatalf("%s: %d %v", what, code, body)
		}
		return dataEvent(t, body)
	}
	const yes, asked, maybe = "accepted", "needs_action", "tentative"

	// Ana answers one occurrence alone and moves it alone; Ben moves another
	// alone; Ana moves "this and following".
	list := series("Stand-up 554")
	in := list()
	if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+in[1].ID+"/answer", ana, `{"answer":"tentative","scope":"this"}`, in[1].ID); code != 200 {
		t.Fatalf("Ana answers occurrence 1 alone: %d %v", code, body)
	}
	in = list()
	expect("Ana's reply to moving occurrence 1", move("Ana moves occurrence 1", "Ana", in[1], "this", time.Hour), map[string]string{"Ana": maybe, "Ben": asked})
	expect("occurrence 1 re-read", list()[1], map[string]string{"Ana": maybe, "Ben": asked})
	in = list()
	expect("Ben's reply to moving occurrence 2", move("Ben moves occurrence 2", "Ben", in[2], "this", time.Hour), map[string]string{"Ben": yes, "Ana": asked})
	expect("occurrence 2 re-read", list()[2], map[string]string{"Ben": yes, "Ana": asked})
	in = list()
	expect("Ana's reply to moving 3 and following", move("Ana moves 3 and following", "Ana", in[3], "following", 2*time.Hour), map[string]string{"Ana": yes, "Ben": asked})
	expect("occurrence 3 re-read", list()[3], map[string]string{"Ana": yes, "Ben": asked})
	expect("occurrence 0 re-read", list()[0], map[string]string{"Ana": yes, "Ben": yes})

	// The 555 scenario: Sam moves occurrence 1 alone, Ana moves occurrence 2
	// alone; Ana's answer for occurrence 1 still awaits.
	list = series("Stand-up 555")
	in = list()
	move("Sam moves occurrence 1", "Sam", in[1], "this", time.Hour)
	in = list()
	expect("Ana's reply to moving occurrence 2", move("Ana moves occurrence 2", "Ana", in[2], "this", time.Hour), map[string]string{"Ana": yes, "Ben": asked})
	in = list()
	expect("occurrence 1 after Ana moved 2", in[1], map[string]string{"Ana": asked, "Ben": asked})
	expect("occurrence 2 re-read", in[2], map[string]string{"Ana": yes, "Ben": asked})
	expect("occurrence 3 untouched", in[3], map[string]string{"Ana": yes, "Ben": yes})

	// Ana moves all of it while occurrence 1 keeps Sam's time: her yes is
	// stale there, so she is asked again like anyone.
	list = series("Stand-up all stale")
	in = list()
	move("Sam moves occurrence 1", "Sam", in[1], "this", 2*time.Hour)
	in = list()
	expect("Ana's reply to moving all", move("Ana moves all", "Ana", in[0], "all", time.Hour), map[string]string{"Ana": asked, "Ben": asked})
	in = list()
	expect("occurrence 0 after Ana moved all", in[0], map[string]string{"Ana": asked, "Ben": asked})
	expect("occurrence 1 at Sam's time", in[1], map[string]string{"Ana": asked})

	// Ana moves all of it, nothing moved by hand: she keeps her yes.
	list = series("Stand-up all")
	in = list()
	expect("Ana's reply to moving all", move("Ana moves all", "Ana", in[0], "all", time.Hour), map[string]string{"Ana": yes, "Ben": asked})
	for i, e := range list() {
		expect("occurrence "+itoa(i)+" after Ana moved all", e, map[string]string{"Ana": yes, "Ben": asked})
	}

	// Sam moves occurrence 1 alone; Ana then answers it alone and moves it
	// alone: her own answer stands there though her series yes does not, so
	// she keeps it (CR-559 F2). Then she lengthens all of it, start kept: the
	// answer she gave occurrence 1 alone does not block her yes on the rest,
	// and she keeps her own answer there (CR-559 F1).
	list = series("Stand-up 559")
	in = list()
	move("Sam moves occurrence 1", "Sam", in[1], "this", time.Hour)
	in = list()
	if code, body := v2(t, eventController.AnswerCalendarEvent, http.MethodPost, "/calendar/events/"+in[1].ID+"/answer", ana, `{"answer":"tentative","scope":"this"}`, in[1].ID); code != 200 {
		t.Fatalf("Ana answers occurrence 1 alone after Sam's move: %d %v", code, body)
	}
	in = list()
	expect("Ana's reply to moving occurrence 1 she answered alone", move("Ana moves occurrence 1", "Ana", in[1], "this", time.Hour), map[string]string{"Ana": maybe, "Ben": asked})
	expect("occurrence 1 re-read", list()[1], map[string]string{"Ana": maybe, "Ben": asked})
	in = list()
	s := *in[0].Start.At
	code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+in[0].ID, ana,
		`{"sequence":`+itoa(in[0].Sequence)+`,"notify":"none","scope":"all","start":{"at":"`+s.Format(time.RFC3339)+`","zone":"UTC"},"end":{"at":"`+s.Add(45*time.Minute).Format(time.RFC3339)+`","zone":"UTC"}}`, in[0].ID)
	if code != 200 {
		t.Fatalf("Ana lengthens all of it: %d %v", code, body)
	}
	expect("Ana's reply to lengthening all", dataEvent(t, body), map[string]string{"Ana": yes, "Ben": asked})
	for i, e := range list() {
		want := map[string]string{"Ana": yes, "Ben": asked}
		if i == 1 {
			want["Ana"] = maybe
		}
		expect("occurrence "+itoa(i)+" after Ana lengthened all", e, want)
	}
}
