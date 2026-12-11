//go:build integration

package notification_test

// An event's email (an invitation, a change, a guest's answer to its
// organiser, its call's recap) waits in the queue as any email may (the
// 15-minute window, quiet hours), and the event changes meanwhile. At the
// send the worker asks again of its event: the person is still on it (its
// organiser, a guest, the reader of the subscribed calendar it came from)
// and it isn't in the trash. Each of these emails is to them as its guest or
// its organiser, so someone taken off the event is sent none of them, even
// where a calendar they see shows it. business/Calendar hands the worker the
// event rule when the server starts: so this test lives outside the package
// and imports it.
//
// Run: go test -tags=integration ./business/Notification/ -run TestAnEventsEmailStillHoldsWhenItIsSent -v

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	notification "github.com/akashc777/OneCamp/business/Notification"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestAnEventsEmailStillHoldsWhenItIsSent(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	h := notification.NewRecheck(t)
	integration.StubMqttClient(t)
	integration.MarkCalendarMoved(t, h.Env.PG)
	type person = notification.Person
	ctx := context.Background()

	member := func(p person) *userModels.UserInfo {
		name := strings.SplitN(p.Email, "-", 2)[0]
		return &userModels.UserInfo{
			UserPostgresInfo: userModels.User{Id: p.ID, EmailID: p.Email},
			UserDgraphInfo:   dgraphStruct.DgraphUser{Uid: p.UID, Uuid: p.ID.String(), UserName: name, EmailID: p.Email},
		}
	}
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	at := func(t time.Time) calendarBusiness.When { return calendarBusiness.When{At: &t, Zone: "Europe/London"} }
	// event is organiser's event called title with guests on it, asking to
	// hear their answers by email.
	event := func(t *testing.T, organiser person, title string, guests ...person) *calendarBusiness.Event {
		t.Helper()
		yes := true
		in := calendarBusiness.EventInput{Title: title, Start: at(start), End: at(start.Add(time.Hour)), EmailOnAnswers: &yes}
		for _, g := range guests {
			in.Attendees = append(in.Attendees, calendarBusiness.GuestInput{UUID: g.ID.String()})
		}
		e, err := calendarBusiness.Events.Create(ctx, member(organiser), in)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// trash puts e in the trash as the store keeps it there (deleted_at),
	// telling no one: the emails already queued are what is asked.
	trash := func(t *testing.T, e *calendarBusiness.Event) {
		t.Helper()
		h.Exec(t, `UPDATE events SET deleted_at = NOW() WHERE id = $1`, e.ID)
	}
	// sentOnly checks p has one email of kind whose row ended as status, and,
	// when suppressed, a log line saying it was no longer told.
	sentOnly := func(t *testing.T, p person, kind, status string) {
		t.Helper()
		var n, logged int
		if err := h.Env.PG.QueryRow(`SELECT count(*), count(*) FILTER (WHERE EXISTS (SELECT 1 FROM notification_email_log l
			WHERE l.queue_id = q.id AND l.status = 'suppressed' AND l.error_message LIKE '%no longer told%'))
			FROM notification_email_queue q WHERE q.user_id = $1 AND q.event_type = $2 AND q.status = $3`, p.ID, kind, status).Scan(&n, &logged); err != nil {
			t.Fatal(err)
		}
		if n != 1 || (status == "suppressed" && logged != 1) {
			t.Errorf("%s has %d %s rows %s (%d logged as no longer told), want one", p.Email, n, kind, status, logged)
		}
	}

	t.Run("an invitation is asked again: a guest taken off before the send is sent only that, and no invitation", func(t *testing.T) {
		sam, maya, jonas := h.Person(t, "Sam"), h.Person(t, "Maya"), h.Person(t, "Jonas")
		e := event(t, sam, "Acquisition review", maya, jonas)
		h.Queued(t, []person{maya, jonas})
		// Sam takes Jonas off before the invitations go.
		keep := []calendarBusiness.GuestInput{{UUID: maya.ID.String()}}
		if _, err := calendarBusiness.Events.Update(ctx, member(sam), e.ID, calendarBusiness.EventPatch{Sequence: &e.Sequence, Attendees: &keep}); err != nil {
			t.Fatal(err)
		}
		got := h.Send(t)
		invited := false
		for _, o := range got[maya.Email] {
			invited = invited || strings.Contains(o.Subject+o.Text, "Acquisition review")
		}
		if !invited {
			t.Errorf("Maya, still a guest, was sent %v, want the invitation", got[maya.Email])
		}
		for _, o := range got[jonas.Email] {
			if strings.Contains(o.Subject+o.Text+o.HTML, "Acquisition review") {
				t.Errorf("Jonas, taken off, was sent %q", o.Subject)
			}
		}
		sentOnly(t, jonas, "calendar.invited", "suppressed")
	})

	t.Run("a change to an event put in the trash before the send is quoted to nobody; a live event's is sent", func(t *testing.T) {
		sam, maya, ada, lee := h.Person(t, "Sam"), h.Person(t, "Maya"), h.Person(t, "Ada"), h.Person(t, "Lee")
		gone, kept := event(t, sam, "Pricing sync", maya), event(t, ada, "Roadmap sync", lee)
		h.Queued(t, []person{maya, lee})
		h.Send(t) // the invitations
		later, end := at(start.Add(time.Hour)), at(start.Add(2*time.Hour))
		for _, c := range []struct {
			by person
			e  *calendarBusiness.Event
		}{{sam, gone}, {ada, kept}} {
			if _, err := calendarBusiness.Events.Update(ctx, member(c.by), c.e.ID, calendarBusiness.EventPatch{Sequence: &c.e.Sequence, Start: &later, End: &end}); err != nil {
				t.Fatal(err)
			}
		}
		h.Queued(t, []person{maya, lee})
		trash(t, gone)
		got := h.Send(t)
		if len(got[lee.Email]) != 1 || !strings.Contains(got[lee.Email][0].Subject+got[lee.Email][0].Text, "Roadmap sync") {
			t.Errorf("Lee, on a live event, was sent %v, want its change", got[lee.Email])
		}
		h.NotTold(t, got, maya, "Pricing sync")
	})

	t.Run("a guest's answer to the organiser of an event put in the trash before the send is sent nothing; a live event's is", func(t *testing.T) {
		sam, maya, ada, lee := h.Person(t, "Sam"), h.Person(t, "Maya"), h.Person(t, "Ada"), h.Person(t, "Lee")
		gone, kept := event(t, sam, "Budget review", maya), event(t, ada, "Hiring review", lee)
		h.Queued(t, []person{maya, lee})
		h.Send(t) // the invitations
		for _, c := range []struct {
			by person
			e  *calendarBusiness.Event
		}{{maya, gone}, {lee, kept}} {
			if _, err := calendarBusiness.Events.Answer(ctx, member(c.by), c.e.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Accepted}); err != nil {
				t.Fatal(err)
			}
		}
		h.Queued(t, []person{sam, ada})
		trash(t, gone)
		got := h.Send(t)
		if len(got[ada.Email]) != 1 || !strings.Contains(got[ada.Email][0].Subject+got[ada.Email][0].Text, "Hiring review") {
			t.Errorf("Ada, organiser of a live event, was sent %v, want Lee's answer", got[ada.Email])
		}
		h.NotTold(t, got, sam, "Budget review")
	})

	t.Run("a recap of an event put in the trash before the send is quoted to nobody; a live event's is sent", func(t *testing.T) {
		sam, ada := h.Person(t, "Sam"), h.Person(t, "Ada")
		gone, kept := event(t, sam, "Launch sync"), event(t, ada, "Beta sync")
		for _, c := range []struct {
			e    *calendarBusiness.Event
			text string
		}{{gone, "We cut the launch price."}, {kept, "We ship the beta on Friday."}} {
			if err := calendarBusiness.TellRecap(ctx, uuid.MustParse(c.e.ID), calendarBusiness.Recap{Key: "call:" + c.e.ID, Text: c.text}); err != nil {
				t.Fatal(err)
			}
		}
		h.Queued(t, []person{sam, ada})
		trash(t, gone)
		got := h.Send(t)
		if len(got[ada.Email]) != 1 || !strings.Contains(got[ada.Email][0].Subject+got[ada.Email][0].Text, "Beta sync") {
			t.Errorf("Ada, organiser of a live event, was sent %v, want its recap", got[ada.Email])
		}
		h.NotTold(t, got, sam, "We cut the launch price.")
	})
}
