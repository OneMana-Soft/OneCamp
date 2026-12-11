//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	adapter "github.com/akashc777/OneCamp/adapter/Calendar"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	eventController "github.com/akashc777/OneCamp/controllers/Calendar"
	notificationController "github.com/akashc777/OneCamp/controllers/Notification"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	bookingModel "github.com/akashc777/OneCamp/models/postgres/Booking"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	emailService "github.com/akashc777/OneCamp/services/Email"
	"github.com/akashc777/OneCamp/tests/integration"
)

// gcal-7 H4b: a round-robin page gives each booking to one free person of its
// pool (its owner and every host who accepted), in turn. Over HTTP: three
// bookings land on Sam, Ana and Ben in turn, each on their own calendar, each
// told alone, the guest shown their name; a cancel gives the turn back; a slot
// only Ben is free for is his; a slot nobody is free for isn't offered; a move
// keeps its host and needs that host free; a host's booked event is a booking
// in their own calendar, and their move or delete of it tells the guest by
// their name, as the owner's does; a host who leaves drops out; nobody
// else edits the page or sees its bookings. And (CR-452 NB2) a collective
// booking's move and cancel check and tell the people on its event, not the
// page's hosts now.
func TestBookingRoundRobin(t *testing.T) {
	integration.ForEachCalendarStore(t, func(t *testing.T) {
		ctx := context.Background()
		calendarBusiness.ForgetBookingPagesForTest()
		t.Cleanup(calendarBusiness.ForgetBookingPagesForTest)
		env := integration.SetupEnv(t)
		if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
			t.Fatal(err)
		}
		integration.SetupRedis(t)
		integration.StubMqttClient(t)
		dg := integration.SetupDgraph(t)
		if helpers.CalendarInPostgres() {
			integration.MarkCalendarMoved(t, env.PG)
		}
		t.Setenv("RESEND_API_KEY", "re_booking_team_test")
		t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
		mailbox := &guestMailbox{}
		oldClient := emailService.SharedHTTPClient
		emailService.SharedHTTPClient = &http.Client{Transport: mailbox}
		t.Cleanup(func() { emailService.SharedHTTPClient = oldClient })
		emailService.LetReservedNamesThroughForTest(t)

		person := func(name, full string, bot bool) *userModels.UserInfo {
			id := uuid.New()
			email := name + "@acme.test"
			if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, is_bot) VALUES ($1, $2, $3, $4)`, id, email, name, bot); err != nil {
				t.Fatal(err)
			}
			dg.Mutate(t, map[string]any{"dgraph.type": "User", "user_uuid": id.String(), "user_name": full,
				"user_full_name": full, "user_email_id": email})
			du, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
			if err != nil || du == nil {
				t.Fatalf("%s: %v", name, err)
			}
			return &userModels.UserInfo{UserPostgresInfo: userModels.User{Id: id, EmailID: email}, UserDgraphInfo: *du}
		}
		sam, ana, ben := person("sam", "Sam Rivera", false), person("ana", "Ana Ortiz", false), person("ben", "Ben Okafor", false)
		eve, bot := person("eve", "Eve Stone", false), person("helper", "Helper Bot", true)

		r := chi.NewRouter()
		r.Get("/bookingPages", eventController.GetMyBookingPages)
		r.Post("/bookingPages", eventController.SaveMyBookingPage)
		r.Post("/bookingPages/delete", eventController.DeleteMyBookingPage)
		r.Get("/bookingPages/hosting", eventController.GetHostingBookingPages)
		r.Post("/bookingPages/hosting/accept", eventController.AcceptBookingHost)
		r.Post("/bookingPages/hosting/leave", eventController.LeaveBookingHost)
		r.Get("/public/book/{slug}", eventController.GetPublicBookingPage)
		r.Post("/public/book/{slug}", eventController.BookPublicSlot)
		r.Post("/public/booking/{token}/reschedule", eventController.ReschedulePublicBooking)
		r.Get("/user/notificationPreferences", notificationController.GetMyNotificationPreferences)
		call := func(t *testing.T, who *userModels.UserInfo, method, path string, body any, out any) (int, string) {
			t.Helper()
			var buf bytes.Buffer
			if body != nil {
				if err := json.NewEncoder(&buf).Encode(body); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(method, path, &buf)
			req.Header.Set("Content-Type", "application/json")
			if who != nil {
				req = req.WithContext(context.WithValue(req.Context(), helpers.UserInfoContextKey, *who))
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			var env struct {
				Data json.RawMessage `json:"data"`
				Msg  string          `json:"msg"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if out != nil && rec.Code == http.StatusOK {
				if err := json.Unmarshal(env.Data, out); err != nil {
					t.Fatalf("%s %s: %v in %s", method, path, err, rec.Body.String())
				}
			}
			return rec.Code, env.Msg
		}

		type host struct {
			UserId string `json:"user_id"`
			Name   string `json:"name"`
			State  string `json:"state"`
		}
		type page struct {
			Id       string `json:"id"`
			TeamMode string `json:"team_mode"`
			Hosts    []host `json:"hosts"`
		}
		_ = bot
		r.Get("/public/booking/{token}", eventController.GetPublicBooking)
		r.Post("/public/booking/{token}/cancel", eventController.CancelPublicBooking)
		input := func(id, slug, title, mode string, hosts ...*userModels.UserInfo) map[string]any {
			ids := []string{}
			for _, h := range hosts {
				ids = append(ids, h.UserPostgresInfo.Id.String())
			}
			return map[string]any{"id": id, "slug": slug, "title": title, "duration_minutes": 30,
				"max_days_ahead": 30, "active": true, "team_mode": mode, "hosts": ids,
				"hours": map[string]any{"days": []int{0, 1, 2, 3, 4, 5, 6}, "start": "00:00", "end": "24:00", "tz": "UTC"}}
		}
		for _, who := range []*userModels.UserInfo{sam, ana, ben} {
			if code, msg := call(t, who, http.MethodGet, "/user/notificationPreferences", nil, nil); code != http.StatusOK {
				t.Fatalf("preferences: %d %s", code, msg)
			}
		}
		queued := func(who *userModels.UserInfo, subject string) int {
			t.Helper()
			var n int
			if err := env.PG.QueryRow(`SELECT COUNT(*) FROM notification_email_queue WHERE user_id = $1 AND subject LIKE $2`,
				who.UserPostgresInfo.Id, "%"+subject+"%").Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		// told waits for each count to be what it should, then checks it stays.
		told := func(what, subject string, want map[*userModels.UserInfo]int) {
			t.Helper()
			for who, n := range want {
				if n > 0 {
					bookingEventually(t, what+": "+who.UserPostgresInfo.EmailID, func() bool { return queued(who, subject) >= n })
				}
			}
			time.Sleep(300 * time.Millisecond)
			for who, n := range want {
				if got := queued(who, subject); got != n {
					t.Fatalf("%s: %s told %d times of %q; want %d", what, who.UserPostgresInfo.EmailID, got, subject, n)
				}
			}
		}
		// toldOnce checks a change told each person in want n notices of any
		// kind since before (queued counts, read before the change): one
		// notice per person, not the booking's and the calendar's both.
		toldOnce := func(what string, before, want map[*userModels.UserInfo]int) {
			t.Helper()
			for who, n := range want {
				if got := queued(who, "") - before[who]; got != n {
					t.Fatalf("%s: %s got %d notices of any kind; want %d", what, who.UserPostgresInfo.EmailID, got, n)
				}
			}
		}
		counts := func(people ...*userModels.UserInfo) map[*userModels.UserInfo]int {
			out := map[*userModels.UserInfo]int{}
			for _, who := range people {
				out[who] = queued(who, "")
			}
			return out
		}

		// Ana is invited before Ben, so the pool's turn order is Sam, Ana, Ben
		// (hosts invited in one save share invited_at; their order is then
		// by id, not the order the owner listed them).
		var saved page
		if code, msg := call(t, sam, http.MethodPost, "/bookingPages", input("", "round-call", "Round call", "round_robin", ana), &saved); code != http.StatusOK {
			t.Fatalf("save: %d %s", code, msg)
		}
		if code, msg := call(t, sam, http.MethodPost, "/bookingPages", input(saved.Id, "round-call", "Round call", "round_robin", ana, ben), nil); code != http.StatusOK {
			t.Fatalf("save with Ben: %d %s", code, msg)
		}
		if saved.TeamMode != "round_robin" {
			t.Fatalf("saved %+v; want a round-robin page", saved)
		}
		pageID := map[string]string{"page_id": saved.Id}
		for _, who := range []*userModels.UserInfo{ana, ben} {
			if code, msg := call(t, who, http.MethodPost, "/bookingPages/hosting/accept", pageID, nil); code != http.StatusOK {
				t.Fatalf("accept: %d %s", code, msg)
			}
		}

		day := helpers.DayStart(time.Now().UTC(), time.UTC).AddDate(0, 0, 2)
		at := func(h int) time.Time { return day.Add(time.Duration(h) * time.Hour) }
		// ownEvent puts an event of their own on who's calendar at h. A page
		// shows an event made since within the minute (bookingCache.go), so
		// the page's cache is forgotten, as that minute running out would.
		ownEvent := func(who *userModels.UserInfo, h int) {
			t.Helper()
			if _, err := calendarBusiness.CreateEvent(ctx, who, adapter.CreateOrUpdateEventInput{Title: "Dentist",
				StartTime: at(h).Format(time.RFC3339), EndTime: at(h).Add(30 * time.Minute).Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			calendarBusiness.ForgetBookingPagesForTest()
		}
		busyAt := func(who *userModels.UserInfo, h int) bool {
			t.Helper()
			b, err := calendarBusiness.ReadBusy(ctx, who.UserPostgresInfo.Id.String(), day, day.Add(24*time.Hour), calendarBusiness.BusyOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range b.Intervals {
				if i.Start.Equal(at(h)) {
					return true
				}
			}
			return false
		}
		type public struct {
			HostNames []string `json:"host_names"`
			Slots     []struct {
				Start time.Time `json:"start"`
			} `json:"slots"`
		}
		offered := func(slug string, h int) (bool, public) {
			t.Helper()
			var p public
			if code, msg := call(t, nil, http.MethodGet, "/public/book/"+slug+"?from="+day.Format(time.RFC3339), nil, &p); code != http.StatusOK {
				t.Fatalf("public page: %d %s", code, msg)
			}
			for _, s := range p.Slots {
				if s.Start.Equal(at(h)) {
					return true, p
				}
			}
			return false, p
		}
		type booked struct {
			OwnerName   string `json:"owner_name"`
			CancelToken string `json:"cancel_token"`
		}
		book := func(slug string, h int, guest string) booked {
			t.Helper()
			var b booked
			if code, msg := call(t, nil, http.MethodPost, "/public/book/"+slug, map[string]any{"start": at(h),
				"name": guest, "email": guest + "@guest.test", "tz": "UTC"}, &b); code != http.StatusOK {
				t.Fatalf("book %s at %d:00: %d %s", slug, h, code, msg)
			}
			return b
		}
		hostOf := func(h int) string {
			t.Helper()
			var host string
			if err := env.PG.QueryRow(`SELECT COALESCE(host_id::text, 'owner') FROM bookings
				WHERE page_id = $1 AND starts_at = $2 AND cancelled_at IS NULL`, saved.Id, at(h)).Scan(&host); err != nil {
				t.Fatalf("booking at %d:00: %v", h, err)
			}
			return host
		}
		id := func(u *userModels.UserInfo) string { return u.UserPostgresInfo.Id.String() }
		// lands checks the booking at h went to want, its event on on's
		// calendar alone; own are busy at h with their own event already.
		lands := func(h int, want string, on *userModels.UserInfo, own ...*userModels.UserInfo) {
			t.Helper()
			if got := hostOf(h); got != want {
				t.Fatalf("%d:00 booked to %s; want %s", h, got, want)
			}
		people:
			for _, who := range []*userModels.UserInfo{sam, ana, ben} {
				for _, o := range own {
					if o == who {
						continue people
					}
				}
				if busyAt(who, h) != (who == on) {
					t.Fatalf("%d:00 busy for %s %v; want the event on %s's calendar alone", h, who.UserPostgresInfo.EmailID, busyAt(who, h), on.UserPostgresInfo.EmailID)
				}
			}
		}

		if _, p := offered("round-call", 9); len(p.HostNames) != 2 {
			t.Fatalf("host names %v; want Ana's and Ben's", p.HostNames)
		}
		// Everyone free: Sam, then Ana, then Ben.
		first := book("round-call", 9, "g1")
		lands(9, "owner", sam)
		second := book("round-call", 10, "g2")
		lands(10, id(ana), ana)
		third := book("round-call", 11, "g3")
		lands(11, id(ben), ben)
		if first.OwnerName != "Sam Rivera" || second.OwnerName != "Ana Ortiz" || third.OwnerName != "Ben Okafor" {
			t.Fatalf("confirmations name %q %q %q; want each booking's host", first.OwnerName, second.OwnerName, third.OwnerName)
		}
		var view struct {
			OwnerName string `json:"owner_name"`
		}
		if code, msg := call(t, nil, http.MethodGet, "/public/booking/"+second.CancelToken, nil, &view); code != http.StatusOK || view.OwnerName != "Ana Ortiz" {
			t.Fatalf("token view: %d %s %q; want Ana named", code, msg, view.OwnerName)
		}
		for _, m := range mailbox.to("g2@guest.test") {
			if !strings.Contains(m.Subject, "Ana Ortiz") {
				t.Fatalf("g2's mail %q; want Ana named", m.Subject)
			}
		}
		told("each booking", "booked Round call", map[*userModels.UserInfo]int{sam: 1, ana: 1, ben: 1})

		// The guest cancels Ben's: he alone is told, and his turn comes back.
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+third.CancelToken+"/cancel", nil, nil); code != http.StatusOK {
			t.Fatalf("cancel: %d %s", code, msg)
		}
		told("the cancel", "cancelled Round call", map[*userModels.UserInfo]int{sam: 0, ana: 0, ben: 1})
		for _, m := range mailbox.to("g3@guest.test") {
			if strings.HasPrefix(m.Subject, "Cancelled") && !strings.Contains(m.Subject, "Ben Okafor") {
				t.Fatalf("g3's cancel mail %q; want Ben named", m.Subject)
			}
		}
		fourth := book("round-call", 12, "g4")
		lands(12, id(ben), ben)

		// 13:00: Sam and Ana busy, Ben free (though not his turn): offered, his.
		ownEvent(sam, 13)
		ownEvent(ana, 13)
		if ok, _ := offered("round-call", 13); !ok {
			t.Fatal("13:00 not offered with Ben free")
		}
		book("round-call", 13, "g5")
		lands(13, id(ben), ben, sam, ana)
		// 14:00: everyone busy: not offered.
		ownEvent(sam, 14)
		ownEvent(ana, 14)
		ownEvent(ben, 14)
		if ok, _ := offered("round-call", 14); ok {
			t.Fatal("14:00 offered with everyone busy")
		}

		// Ana's booking moves: to 15:00, where she is busy and the others
		// aren't, refused; to 16:00 it goes, still hers, she alone told.
		ownEvent(ana, 15)
		if code, _ := call(t, nil, http.MethodPost, "/public/booking/"+second.CancelToken+"/reschedule",
			map[string]any{"start": at(15)}, nil); code == http.StatusOK {
			t.Fatal("moved to 15:00 with its host busy")
		}
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+second.CancelToken+"/reschedule",
			map[string]any{"start": at(16)}, nil); code != http.StatusOK {
			t.Fatalf("move to 16:00: %d %s", code, msg)
		}
		lands(16, id(ana), ana)
		told("the move", "moved Round call", map[*userModels.UserInfo]int{sam: 0, ana: 1, ben: 0})

		// A host's booked event is a booking in their own calendar, as the
		// owner's is in theirs: marked (whose, through which page, the guest
		// told of a change), and moving or deleting it there tells the guest,
		// naming the host, as the owner's move or delete does.
		eventAt := func(h int) uuid.UUID {
			t.Helper()
			var ev uuid.UUID
			if err := env.PG.QueryRow(`SELECT event_uuid FROM bookings
				WHERE page_id = $1 AND starts_at = $2 AND cancelled_at IS NULL`, saved.Id, at(h)).Scan(&ev); err != nil {
				t.Fatalf("event at %d:00: %v", h, err)
			}
			return ev
		}
		marked := func(who *userModels.UserInfo, ev uuid.UUID) (bool, map[string]any) {
			t.Helper()
			from, to := day.Add(-24*time.Hour), day.Add(48*time.Hour)
			events, err := calendarBusiness.GetEventsList(ctx, who, &from, &to)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range events {
				if e.Uuid == ev.String() {
					raw, _ := json.Marshal(e)
					var shape map[string]any
					_ = json.Unmarshal(raw, &shape)
					b, _ := shape["event_booking"].(map[string]any)
					return true, b
				}
			}
			return false, nil
		}
		samsEvent, bensEvent, bensOther := eventAt(9), eventAt(12), eventAt(13)
		ok, own := marked(sam, samsEvent)
		if !ok || own["guest_name"] != "g1" || own["page_title"] != "Round call" || own["guest_told"] != true {
			t.Errorf("Sam's calendar: 9:00 listed %v as %v; want g1's booking of Round call, the guest told", ok, own)
		}
		if ok, b := marked(ben, bensEvent); !ok || b["guest_name"] != "g4" || b["page_title"] != "Round call" || b["guest_told"] != own["guest_told"] {
			t.Errorf("Ben's calendar: 12:00 listed %v as %v; want g4's booking of Round call, the guest told as Sam's is", ok, b)
		}
		for _, who := range []*userModels.UserInfo{sam, ana} {
			if ok, _ := marked(who, bensEvent); ok {
				t.Errorf("%s's calendar lists Ben's booked event", who.UserPostgresInfo.EmailID)
			}
		}
		lastTo := func(addr, prefix string) (mailedMessage, bool) {
			sent := mailbox.to(addr)
			for i := len(sent) - 1; i >= 0; i-- {
				if strings.HasPrefix(sent[i].Subject, prefix) {
					return sent[i], true
				}
			}
			return mailedMessage{}, false
		}
		// CR-517 F3: g2's reminder of Ana's booking (16:00) names Ana, its
		// host, not Sam, whose scheduled job it is as the page's owner.
		var anasBooking string
		if err := env.PG.QueryRow(`SELECT id::text FROM bookings WHERE page_id = $1 AND starts_at = $2 AND cancelled_at IS NULL`,
			saved.Id, at(16)).Scan(&anasBooking); err != nil {
			t.Fatal(err)
		}
		reminders := pendingReminders(t, env.PG, sam.UserPostgresInfo.Id, anasBooking)
		if len(reminders) != 2 {
			t.Fatalf("Ana's booking's reminders %+v; want the day's and the hour's, Sam's jobs", reminders)
		}
		fireReminder(t, ctx, env.PG, sam.UserPostgresInfo.Id, reminders[1].id)
		bookingEventually(t, "g2's reminder", func() bool { _, ok := lastTo("g2@guest.test", "Reminder:"); return ok })
		if m, _ := lastTo("g2@guest.test", "Reminder:"); m.Subject != "Reminder: Round call with Ana Ortiz" || !strings.Contains(m.HTML, "Ana Ortiz") {
			t.Fatalf("g2's reminder %q; want Ana named as its host", m.Subject)
		}
		// Ben moves his 12:00 to 18:00 in his calendar: the booking follows,
		// still his, and g4 is told by Ben's name.
		if err := calendarBusiness.UpdateEvent(ctx, bensEvent, adapter.CreateOrUpdateEventInput{Title: "Round call with g4",
			StartTime: at(18).Format(time.RFC3339), EndTime: at(18).Add(30 * time.Minute).Format(time.RFC3339)}, ben); err != nil {
			t.Fatal(err)
		}
		lands(18, id(ben), ben)
		bookingEventually(t, "g4's move mail", func() bool { _, ok := lastTo("g4@guest.test", "Moved:"); return ok })
		if m, _ := lastTo("g4@guest.test", "Moved:"); m.Subject != "Moved: Round call with Ben Okafor" || !strings.Contains(m.HTML, "Ben Okafor moved your meeting") {
			t.Fatalf("g4's move mail %q; want Ben named as who moved it", m.Subject)
		}
		// Ben deletes his 13:00 in his calendar: the booking is cancelled, and
		// g5 is told by Ben's name.
		if err := calendarBusiness.DeleteEvent(ctx, bensOther, ben); err != nil {
			t.Fatal(err)
		}
		var cancelled bool
		if err := env.PG.QueryRow(`SELECT cancelled_at IS NOT NULL FROM bookings WHERE event_uuid = $1`, bensOther).Scan(&cancelled); err != nil || !cancelled {
			t.Fatalf("Ben's deleted event's booking cancelled %v %v; want cancelled", cancelled, err)
		}
		bookingEventually(t, "g5's cancel mail", func() bool { _, ok := lastTo("g5@guest.test", "Cancelled:"); return ok })
		if m, _ := lastTo("g5@guest.test", "Cancelled:"); m.Subject != "Cancelled: Round call with Ben Okafor" || !strings.Contains(m.HTML, "Ben Okafor cancelled your meeting") {
			t.Fatalf("g5's cancel mail %q; want Ben named as who cancelled it", m.Subject)
		}

		// Ben leaves: with Sam and Ana busy at 17:00 it isn't offered.
		ownEvent(sam, 17)
		ownEvent(ana, 17)
		if ok, _ := offered("round-call", 17); !ok {
			t.Fatal("17:00 not offered with Ben in the pool")
		}
		if code, msg := call(t, ben, http.MethodPost, "/bookingPages/hosting/leave", pageID, nil); code != http.StatusOK {
			t.Fatalf("Ben leaves: %d %s", code, msg)
		}
		if ok, p := offered("round-call", 17); ok || len(p.HostNames) != 1 || p.HostNames[0] != "Ana Ortiz" {
			t.Fatalf("after Ben left: 17:00 offered %v, hosts %v; want not, Ana alone named", ok, p.HostNames)
		}
		// CR-517 NB3: Ben's booking stays his after he left: g4 still moves
		// it (18:00 to 19:00) and cancels it, Ben alone told of each.
		beforeG4 := counts(sam, ana, ben)
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+fourth.CancelToken+"/reschedule",
			map[string]any{"start": at(19)}, nil); code != http.StatusOK {
			t.Fatalf("g4's move after Ben left: %d %s", code, msg)
		}
		lands(19, id(ben), ben)
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+fourth.CancelToken+"/cancel", nil, nil); code != http.StatusOK {
			t.Fatalf("g4's cancel after Ben left: %d %s", code, msg)
		}
		bookingEventually(t, "Ben told of g4's move and cancel", func() bool { return queued(ben, "") >= beforeG4[ben]+2 })
		settled()
		toldOnce("g4's move and cancel after Ben left", beforeG4, map[*userModels.UserInfo]int{sam: 0, ana: 0, ben: 2})

		// CR-517 F2: under the page's lock each free person's own clash is
		// read again, so two guests racing for 8:00 with a free list read
		// before it (Ben's alone, then Ben's and Ana's) never land two
		// bookings on Ben. The picker takes the first free person the lock's
		// read finds free; the page's turn order is unit-tested
		// (TestTheTurnGoesToWhoeverWaitedLongest).
		firstFree := func(free []uuid.UUID, turns []bookingModel.Turn) (uuid.UUID, bool) {
			busy := map[uuid.UUID]bool{}
			for _, tu := range turns {
				busy[tu.UserId] = tu.Clash
			}
			for _, f := range free {
				if !busy[f] {
					return f, true
				}
			}
			return uuid.UUID{}, false
		}
		reserve := func(guest string, free ...*userModels.UserInfo) (*bookingModel.Booking, error) {
			t.Helper()
			_, hash, sealed, err := helpers.NewSealedLinkSecret()
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]uuid.UUID, 0, len(free))
			for _, f := range free {
				ids = append(ids, f.UserPostgresInfo.Id)
			}
			return bookingModel.Reserve(bookingModel.Booking{PageId: uuid.MustParse(saved.Id), GuestName: guest,
				GuestEmail: guest + "@guest.test", StartsAt: at(8), EndsAt: at(8).Add(30 * time.Minute), GuestTZ: "UTC",
				CancelHash: hash, CancelSealed: sealed}, sam.UserPostgresInfo.Id, &bookingModel.Pool{Owner: sam.UserPostgresInfo.Id, Free: ids, Pick: firstFree}, bookingModel.Cap{})
		}
		if b, err := reserve("r1", ben); err != nil || b.HostId == nil || *b.HostId != ben.UserPostgresInfo.Id {
			t.Fatalf("first 8:00 reserve %v %v; want Ben's", b, err)
		}
		if b, err := reserve("r2", ben); !errors.Is(err, bookingModel.ErrSlotTaken) {
			t.Fatalf("second 8:00 reserve with Ben alone free %v %v; want ErrSlotTaken", b, err)
		}
		if b, err := reserve("r3", ben, ana); err != nil || b.HostId == nil || *b.HostId != ana.UserPostgresInfo.Id {
			t.Fatalf("second 8:00 reserve with Ben and Ana free %v %v; want Ana's", b, err)
		}
		// Ben and Ana now hold 8:00 on this page and Sam, its owner, is free
		// then. The owner's check counts only Sam's own bookings, never a
		// member's on this page, so a fourth guest at 8:00 is Sam's. It is
		// cancelled straight after, so the rest of the test reads 8:00 as before.
		if b, err := reserve("r4", sam, ben, ana); err != nil || b.HostId != nil {
			t.Fatalf("fourth 8:00 reserve with Sam free while Ben and Ana hold 8:00 on his round-robin page got %v %v; want Sam's (no host_id)", b, err)
		} else if _, err := env.PG.Exec(`UPDATE bookings SET cancelled_at = now() WHERE id = $1`, b.Id); err != nil {
			t.Fatal(err)
		}

		// Nobody but Sam edits the page or sees its bookings.
		for _, who := range []*userModels.UserInfo{ana, eve} {
			if code, _ := call(t, who, http.MethodPost, "/bookingPages", input(saved.Id, "round-call", "Mine now", "solo"), nil); code == http.StatusOK {
				t.Fatalf("%s edited Sam's page", who.UserPostgresInfo.EmailID)
			}
			var mine []page
			if code, msg := call(t, who, http.MethodGet, "/bookingPages", nil, &mine); code != http.StatusOK {
				t.Fatalf("list: %d %s", code, msg)
			}
			for _, p := range mine {
				if p.Id == saved.Id {
					t.Fatalf("%s sees Sam's page among theirs", who.UserPostgresInfo.EmailID)
				}
			}
		}
		var mode string
		if err := env.PG.QueryRow(`SELECT team_mode FROM booking_pages WHERE id = $1`, saved.Id).Scan(&mode); err != nil || mode != "round_robin" {
			t.Fatalf("page mode %q %v; want it unchanged", mode, err)
		}

		// CR-452 NB2: a collective booking's people are its event's. Ana
		// accepted before the booking, Ben after: the move neither checks nor
		// tells Ben; Ana leaves, and the cancel still tells her.
		var pair page
		if code, msg := call(t, sam, http.MethodPost, "/bookingPages", input("", "pair-call", "Pair call", "collective", ana, ben), &pair); code != http.StatusOK {
			t.Fatalf("save the pair page: %d %s", code, msg)
		}
		pairID := map[string]string{"page_id": pair.Id}
		if code, msg := call(t, ana, http.MethodPost, "/bookingPages/hosting/accept", pairID, nil); code != http.StatusOK {
			t.Fatalf("Ana accepts: %d %s", code, msg)
		}
		pb := book("pair-call", 18, "g6")
		told("the pair booking", "booked Pair call", map[*userModels.UserInfo]int{sam: 1, ana: 1, ben: 0})
		if code, msg := call(t, ben, http.MethodPost, "/bookingPages/hosting/accept", pairID, nil); code != http.StatusOK {
			t.Fatalf("Ben accepts: %d %s", code, msg)
		}
		ownEvent(ben, 19)
		before := counts(sam, ana, ben)
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+pb.CancelToken+"/reschedule",
			map[string]any{"start": at(19)}, nil); code != http.StatusOK {
			t.Fatalf("pair move to 19:00 (Ben busy, not on the booking): %d %s", code, msg)
		}
		told("the pair move", "moved Pair call", map[*userModels.UserInfo]int{sam: 1, ana: 1, ben: 0})
		toldOnce("the pair move", before, map[*userModels.UserInfo]int{sam: 1, ana: 1, ben: 0})
		if code, msg := call(t, ana, http.MethodPost, "/bookingPages/hosting/leave", pairID, nil); code != http.StatusOK {
			t.Fatalf("Ana leaves: %d %s", code, msg)
		}
		if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+pb.CancelToken+"/cancel", nil, nil); code != http.StatusOK {
			t.Fatalf("pair cancel: %d %s", code, msg)
		}
		told("the pair cancel", "cancelled Pair call", map[*userModels.UserInfo]int{sam: 1, ana: 1, ben: 0})

		// CR-518 F1, F1b: a guest's move and cancel tell the people on the
		// booking's meeting, whatever the page's mode now, each once: Eve,
		// whom its organiser added to a solo and to a round-robin booking's
		// meeting, and the hosts on a collective booking whose page is now
		// round robin. An email guest on it gets one updated invite and one
		// CANCEL (the store's iMIP; email guests are Postgres's alone).
		if code, msg := call(t, eve, http.MethodGet, "/user/notificationPreferences", nil, nil); code != http.StatusOK {
			t.Fatalf("Eve's preferences: %d %s", code, msg)
		}
		const client = "client@outside.test"
		invites := func(method string) int {
			n := 0
			for _, m := range mailbox.to(client) {
				if strings.Contains(m.invite(), "METHOD:"+method) {
					n++
				}
			}
			return n
		}
		addGuests := func(org *userModels.UserInfo, slug string, h int, email bool) {
			t.Helper()
			var ev string
			if err := env.PG.QueryRow(`SELECT b.event_uuid::text FROM bookings b JOIN booking_pages p ON p.id = b.page_id
				WHERE p.slug = $1 AND b.starts_at = $2 AND b.cancelled_at IS NULL`, slug, at(h)).Scan(&ev); err != nil {
				t.Fatalf("%s's booking at %d:00: %v", slug, h, err)
			}
			if err := calendarBusiness.UpdateEvent(ctx, uuid.MustParse(ev), adapter.CreateOrUpdateEventInput{Title: "Booked call",
				StartTime: at(h).Format(time.RFC3339), EndTime: at(h).Add(30 * time.Minute).Format(time.RFC3339),
				Participants: []string{eve.UserDgraphInfo.Uuid}}, org); err != nil {
				t.Fatal(err)
			}
			if email {
				_, got := v2(t, eventController.GetCalendarEvent, http.MethodGet, "/calendar/events/"+ev, org, "", ev)
				body := `{"sequence":` + strconv.Itoa(dataEvent(t, got).Sequence) + `,"attendees":[{"user_uuid":"` + eve.UserDgraphInfo.Uuid + `"},{"email":"` + client + `"}]}`
				if code, out := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+ev, org, body, ev); code != http.StatusOK {
					t.Fatalf("adding the email guest: %d %v", code, out)
				}
				bookingEventually(t, "the email guest's invite", func() bool { return invites("REQUEST") == 1 })
			}
			time.Sleep(time.Second)
		}
		guestMoves := func(what, token string, h int) {
			t.Helper()
			if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+token+"/reschedule", map[string]any{"start": at(h)}, nil); code != http.StatusOK {
				t.Fatalf("%s: %d %s", what, code, msg)
			}
		}
		guestCancels := func(what, token string) {
			t.Helper()
			if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+token+"/cancel", nil, nil); code != http.StatusOK {
				t.Fatalf("%s: %d %s", what, code, msg)
			}
		}
		var solo page
		if code, msg := call(t, sam, http.MethodPost, "/bookingPages", input("", "solo-call", "Solo call", "solo"), &solo); code != http.StatusOK {
			t.Fatalf("save the solo page: %d %s", code, msg)
		}
		sb := book("solo-call", 6, "g7")
		addGuests(sam, "solo-call", 6, helpers.CalendarInPostgres())
		before = counts(sam, eve)
		guestMoves("the solo move", sb.CancelToken, 7)
		told("the solo move", "moved Solo call", map[*userModels.UserInfo]int{sam: 1, eve: 1})
		toldOnce("the solo move", before, map[*userModels.UserInfo]int{sam: 1, eve: 1})
		before = counts(sam, eve)
		guestCancels("the solo cancel", sb.CancelToken)
		told("the solo cancel", "cancelled Solo call", map[*userModels.UserInfo]int{sam: 1, eve: 1})
		toldOnce("the solo cancel", before, map[*userModels.UserInfo]int{sam: 1, eve: 1})
		if helpers.CalendarInPostgres() {
			bookingEventually(t, "the email guest's CANCEL", func() bool { return invites("CANCEL") == 1 })
			time.Sleep(300 * time.Millisecond)
			if up, gone := invites("REQUEST"), invites("CANCEL"); up != 2 || gone != 1 {
				t.Fatalf("the email guest got %d invites and %d CANCELs; want the first, one update and one CANCEL", up, gone)
			}
		}

		// A round-robin booking given to Ana: Sam is busy at 20:00. Sam and Ana
		// were told of this page's moves and cancels before: their counts here
		// are since before (toldOnce).
		ownEvent(sam, 20)
		rb := book("round-call", 20, "g8")
		if got := hostOf(20); got != id(ana) {
			t.Fatalf("20:00 booked to %s; want Ana", got)
		}
		addGuests(ana, "round-call", 20, false)
		before = counts(sam, ana, eve)
		guestMoves("the round-robin move", rb.CancelToken, 21)
		told("the round-robin move", "moved Round call", map[*userModels.UserInfo]int{eve: 1})
		toldOnce("the round-robin move", before, map[*userModels.UserInfo]int{sam: 0, ana: 1, eve: 1})
		before = counts(sam, ana, eve)
		guestCancels("the round-robin cancel", rb.CancelToken)
		told("the round-robin cancel", "cancelled Round call", map[*userModels.UserInfo]int{eve: 1})
		toldOnce("the round-robin cancel", before, map[*userModels.UserInfo]int{sam: 0, ana: 1, eve: 1})

		// F1b: a collective booking (Sam and Ben), its page now round robin.
		cb := book("pair-call", 22, "g9")
		told("the second pair booking", "booked Pair call", map[*userModels.UserInfo]int{ben: 1})
		if code, msg := call(t, sam, http.MethodPost, "/bookingPages", input(pair.Id, "pair-call", "Pair call", "round_robin", ben), nil); code != http.StatusOK {
			t.Fatalf("the pair page to round robin: %d %s", code, msg)
		}
		// CR-518 F2: Ben, on the booking, is busy at 3:00. A move there is
		// refused as on a collective page: nothing moves, nobody is told. G:
		// it stays refused after Ben leaves the page (the booking's people are
		// checked, not the page's hosts now).
		ownEvent(ben, 3)
		refused := func(what string) {
			t.Helper()
			before := counts(sam, ben)
			if code, msg := call(t, nil, http.MethodPost, "/public/booking/"+cb.CancelToken+"/reschedule",
				map[string]any{"start": at(3)}, nil); code != http.StatusBadRequest || !strings.Contains(msg, "just taken") {
				t.Fatalf("%s: the switched pair booking moved to 3:00 with Ben, on it, busy: %d %s", what, code, msg)
			}
			var n int
			if err := env.PG.QueryRow(`SELECT count(*) FROM bookings WHERE page_id = $1 AND starts_at = $2
				AND cancelled_at IS NULL`, pair.Id, at(22)).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s: %d bookings still at 22:00 (%v); want 1", what, n, err)
			}
			time.Sleep(300 * time.Millisecond)
			toldOnce(what, before, map[*userModels.UserInfo]int{sam: 0, ben: 0})
		}
		refused("the switched pair move to Ben's busy 3:00")
		if code, msg := call(t, ben, http.MethodPost, "/bookingPages/hosting/leave", pairID, nil); code != http.StatusOK {
			t.Fatalf("Ben leaves the pair page: %d %s", code, msg)
		}
		refused("the move to Ben's busy 3:00 after he left the page")
		before = counts(sam, ben)
		guestMoves("the switched pair move", cb.CancelToken, 23)
		told("the switched pair move", "moved Pair call", map[*userModels.UserInfo]int{ben: 1})
		toldOnce("the switched pair move", before, map[*userModels.UserInfo]int{sam: 1, ben: 1})
		before = counts(sam, ben)
		guestCancels("the switched pair cancel", cb.CancelToken)
		told("the switched pair cancel", "cancelled Pair call", map[*userModels.UserInfo]int{ben: 1})
		toldOnce("the switched pair cancel", before, map[*userModels.UserInfo]int{sam: 1, ben: 1})
	})
}
