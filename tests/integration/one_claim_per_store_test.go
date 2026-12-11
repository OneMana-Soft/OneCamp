//go:build integration
// +build integration

package integration_test

// One claim per store: a check and the write it guards are one step. Each
// test here races two (or more) callers of the real business function, met
// at the write by RaceToTheWrite (harness racebarrier.go): every caller's
// check runs before any caller's write, so a check made apart from its write
// lets them all through, and a claim (a transaction lock on the natural key,
// an advisory lock) lets one.
// Run: go test -tags=integration ./tests/integration/ -run '^(TestTwoInvitationsOfOneAddressAtOnceMakeOne|TestTwoArchiveRunsOfOneKindAtOnceStartOne|TestAnArchiveRunAfterARefusedOneStillStarts|TestTwoVotesAtOnceInASingleChoicePollHoldOneChoice|TestTwoBookingsOfOneHostAtOneTimeOnTwoPagesMakeOne|TestOneAddressBookingOnePageFiveTimesAtOnceMakesThree|TestAMoveAndABookingOfOneHostAtOneTimeOnTwoPagesMakeOne)$' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	archiveBusiness "github.com/akashc777/OneCamp/business/Archive"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	pollBusiness "github.com/akashc777/OneCamp/business/Poll"
	userController "github.com/akashc777/OneCamp/controllers/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	pollModel "github.com/akashc777/OneCamp/models/postgres/Poll"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	emailService "github.com/akashc777/OneCamp/services/Email"
	"github.com/akashc777/OneCamp/tests/integration"
)

// V-1597. Two admins invite one address at the same moment (or a client
// retries POST /user/addInvitation): one invitation is made and one email
// goes; the other is told the address is already invited.
func TestTwoInvitationsOfOneAddressAtOnceMakeOne(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESEND_API_KEY", "re_one_claim_test")
	t.Setenv("EMAIL_DAILY_CAP", "100")
	mailbox := &guestMailbox{}
	oldClient := emailService.SharedHTTPClient
	emailService.SharedHTTPClient = &http.Client{Transport: mailbox}
	t.Cleanup(func() { emailService.SharedHTTPClient = oldClient })
	emailService.LetReservedNamesThroughForTest(t)

	asAdmin := func(email string) context.Context {
		id := uuid.New()
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username) VALUES ($1, $2, $3)`, id, email, strings.Split(email, "@")[0]); err != nil {
			t.Fatal(err)
		}
		return context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{
			UserPostgresInfo: userModels.User{Id: id, EmailID: email, IsAdmin: true},
		})
	}
	ana, ben := asAdmin("ana@onemana.dev"), asAdmin("ben@onemana.dev")

	type answer struct {
		code int
		msg  string
	}
	var mu sync.Mutex
	var answers []answer
	invite := func(as context.Context, email string) func() {
		return func() {
			raw, _ := json.Marshal(map[string]string{"email": email})
			rec := httptest.NewRecorder()
			userController.AddInvitation(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(as))
			var body struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			mu.Lock()
			answers = append(answers, answer{rec.Code, body.Msg})
			mu.Unlock()
		}
	}
	// The same address as two people type it.
	env.RaceToTheWrite(t, `LOCK TABLE invitations IN SHARE MODE`, nil,
		invite(ana, "ada@example.com"), invite(ben, "Ada@Example.com"))

	var live int
	if err := env.PG.QueryRow(`SELECT count(*) FROM invitations WHERE LOWER(email) = 'ada@example.com' AND deleted_at IS NULL`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	made, refused := 0, 0
	for _, a := range answers {
		switch {
		case a.code < 300:
			made++
		case a.code == http.StatusConflict && strings.Contains(a.msg, "already invited"):
			refused++
		default:
			t.Errorf("an invitation answered %d %q", a.code, a.msg)
		}
	}
	if live != 1 || mailbox.count() != 1 || made != 1 || refused != 1 {
		t.Errorf("FAIL: two invitations of one address at once: %d live invitations, %d emails sent, %d made, %d told it's already invited; want 1, 1, 1, 1",
			live, mailbox.count(), made, refused)
	}
}

// V-1598. Two archive runs of one kind start together (Run now beside the
// hourly auto-archiver, or two replicas' ticks): one runs, and the other is
// told one is already running.
func TestTwoArchiveRunsOfOneKindAtOnceStartOne(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)

	var mu sync.Mutex
	var started []string
	var held, other []error
	run := func() {
		job, err := archiveBusiness.RunArchiveJob(ctx, "posts", nil)
		var running *archiveBusiness.ArchiveAlreadyRunningError
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			started = append(started, job)
		case errors.As(err, &running) && running.EntityType == "posts":
			held = append(held, err)
		default:
			other = append(other, err)
		}
	}
	env.RaceToTheWrite(t, `LOCK TABLE archive_jobs IN SHARE MODE`, nil, run, run)
	// The runs that started finish before the database goes.
	eventually(t, "the posts runs finish", func() bool {
		var running int
		_ = env.PG.QueryRow(`SELECT count(*) FROM archive_jobs WHERE entity_type = 'posts' AND status = 'running'`).Scan(&running)
		return running == 0
	})

	var runs int
	if err := env.PG.QueryRow(`SELECT count(*) FROM archive_jobs WHERE entity_type = 'posts'`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if len(other) > 0 {
		t.Errorf("a posts run answered %v", other)
	}
	if len(started) != 1 || len(held) != 1 || runs != 1 {
		t.Errorf("FAIL: two posts archive runs at once: %d started, %d told one is already running, %d run records; want 1, 1, 1",
			len(started), len(held), runs)
	}
}

// V-1598. A run refused after it took its kind's run lock (here by the
// database check, a run another server recorded) lets the lock go, so the
// next run of the kind still starts once the other has ended.
func TestAnArchiveRunAfterARefusedOneStillStarts(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)

	other := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO archive_jobs (id, entity_type, status, started_at, created_at) VALUES ($1, 'posts', 'running', now(), now())`, other); err != nil {
		t.Fatal(err)
	}
	var running *archiveBusiness.ArchiveAlreadyRunningError
	if _, err := archiveBusiness.RunArchiveJob(ctx, "posts", nil); !errors.As(err, &running) || running.EntityType != "posts" {
		t.Fatalf("a posts run while another server's posts run is recorded: %v; want ArchiveAlreadyRunningError for posts", err)
	}
	if _, err := env.PG.Exec(`UPDATE archive_jobs SET status = 'completed', completed_at = now() WHERE id = $1`, other); err != nil {
		t.Fatal(err)
	}

	job, err := archiveBusiness.RunArchiveJob(ctx, "posts", nil)
	// The run that started finishes before the database goes.
	eventually(t, "the posts run finishes", func() bool {
		var n int
		_ = env.PG.QueryRow(`SELECT count(*) FROM archive_jobs WHERE entity_type = 'posts' AND status = 'running'`).Scan(&n)
		return n == 0
	})
	if err != nil || job == "" {
		t.Errorf("FAIL: a posts run after a refused one, once the other run ended: job %q, %v; want it started", job, err)
	}
}

// V-1599. One voter's two votes in flight together on a single-choice poll
// (a quick change of mind, or on purpose): the poll holds one choice of theirs.
func TestTwoVotesAtOnceInASingleChoicePollHoldOneChoice(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	p := &pollModel.Poll{ID: uuid.New(), ChannelID: uuid.New(), Question: "Lunch?", CreatedBy: uuid.New(),
		Options: []pollModel.Option{{ID: "a", Text: "Pizza"}, {ID: "b", Text: "Salad"}}}
	if err := pollModel.Create(ctx, p); err != nil {
		t.Fatalf("make the poll: %v", err)
	}
	voter := uuid.New()

	var mu sync.Mutex
	var errs []error
	vote := func(option string) func() {
		return func() {
			if err := pollBusiness.VoteInCall(ctx, p, voter, []string{option}); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}
	}
	// A vote's insert checks its poll (the foreign key); the delete before it
	// doesn't.
	env.RaceToTheWrite(t, `SELECT 1 FROM polls WHERE id = $1 FOR UPDATE`, []any{p.ID}, vote("a"), vote("b"))

	if len(errs) > 0 {
		t.Errorf("a vote answered %v", errs)
	}
	var held int
	var chosen string
	if err := env.PG.QueryRow(`SELECT count(*), COALESCE(string_agg(option_id, ',' ORDER BY option_id), '') FROM poll_votes WHERE poll_id = $1 AND user_id = $2`,
		p.ID, voter).Scan(&held, &chosen); err != nil {
		t.Fatal(err)
	}
	if held != 1 {
		t.Errorf("FAIL: a single-choice poll holds %d choices (%s) for one voter after two votes at once; want 1", held, chosen)
	}
}

// V-1601. Two visitors book one host for the same time through two of the
// host's booking pages: one is booked, and the other is told the time was
// just taken.
func TestTwoBookingsOfOneHostAtOneTimeOnTwoPagesMakeOne(t *testing.T) {
	integration.ForEachCalendarStore(t, func(t *testing.T) {
		ctx := context.Background()
		env, sam := samsBookingPages(t, "intro-call", "office-hours")
		at := time.Now().UTC().Truncate(24 * time.Hour).Add(48*time.Hour + 10*time.Hour)

		var mu sync.Mutex
		var booked int
		var taken, other []error
		book := func(slug, name, email string) func() {
			return func() {
				_, err := calendarBusiness.Book(ctx, slug, calendarBusiness.BookInput{Start: at, Name: name, Email: email, TZ: "UTC"}, time.Now())
				var refused *calendarBusiness.AvailabilityError
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					booked++
				case errors.As(err, &refused) && strings.Contains(refused.Msg, "just taken"):
					taken = append(taken, err)
				default:
					other = append(other, err)
				}
			}
		}
		env.RaceToTheWrite(t, `LOCK TABLE bookings IN SHARE MODE`, nil,
			book("intro-call", "Ada", "ada@guest.test"), book("office-hours", "Bo", "bo@guest.test"))

		if len(other) > 0 {
			t.Errorf("a booking answered %v", other)
		}
		if held := samsActiveBookingsAt(t, env, sam, at); booked != 1 || len(taken) != 1 || held != 1 {
			t.Errorf("FAIL: two bookings of one host at one time on two of their pages: %d booked, %d told the time was just taken, %d bookings held; want 1, 1, 1",
				booked, len(taken), held)
		}
	})
}

// V-1601 (CR-745 F1), when one of the host's pages takes turns. Sam has a
// solo page and a round-robin page whose pool is Sam alone. One after the
// other, the round-robin page's booking at the solo page's time is refused.
// At once, the solo page's booking first (it checked, and waits at its held
// write holding Sam's host lock) and the round-robin page's as it does: the
// round-robin page gives the slot to Sam, so it must see Sam's booking on his
// other page too. One is booked, and the other told the time was just taken.
func TestASoloAndARoundRobinBookingOfOneHostAtOneTimeMakeOne(t *testing.T) {
	integration.ForEachCalendarStore(t, func(t *testing.T) {
		ctx := context.Background()
		env, sam := samsBookingPages(t, "intro-call", "round-call")
		if _, err := env.PG.Exec(`UPDATE booking_pages SET team_mode = 'round_robin' WHERE slug = 'round-call'`); err != nil {
			t.Fatal(err)
		}
		calendarBusiness.ForgetBookingPagesForTest()
		day := time.Now().UTC().Truncate(24 * time.Hour).Add(48 * time.Hour)
		at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
		book := func(slug string, hour int, name, email string) error {
			_, err := calendarBusiness.Book(ctx, slug, calendarBusiness.BookInput{Start: at(hour), Name: name, Email: email, TZ: "UTC"}, time.Now())
			return err
		}

		// One after the other: Cy has 11:00 on intro-call, and Di's booking
		// of round-call at 11:00 is refused.
		if err := book("intro-call", 11, "Cy", "cy@guest.test"); err != nil {
			t.Fatalf("Cy's booking: %v", err)
		}
		err := book("round-call", 11, "Di", "di@guest.test")
		var refused *calendarBusiness.AvailabilityError
		if held := samsActiveBookingsAt(t, env, sam, at(11)); !errors.As(err, &refused) || held != 1 {
			t.Errorf("FAIL (one after the other): Di's booking of round-call at 11:00, which Cy has on Sam's solo page: %v, %d bookings held at 11:00; want refused, 1",
				err, held)
		}

		// At once: Bo books intro-call at 13:00 and waits at the held write,
		// holding Sam's host lock; Ada books round-call at 13:00 as he does.
		var mu sync.Mutex
		var booked int
		var taken, other []error
		tell := func(err error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				booked++
			case errors.As(err, &refused) && strings.Contains(refused.Msg, "just taken"):
				taken = append(taken, err)
			default:
				other = append(other, err)
			}
		}
		env.RaceToTheWrite(t, `LOCK TABLE bookings IN SHARE MODE`, nil,
			func() { tell(book("intro-call", 13, "Bo", "bo@guest.test")) },
			func() {
				err := env.UntilWaitingOnALock(1)
				if err == nil {
					err = book("round-call", 13, "Ada", "ada@guest.test")
				}
				tell(err)
			})

		if len(other) > 0 {
			t.Errorf("a booking answered %v", other)
		}
		if held := samsActiveBookingsAt(t, env, sam, at(13)); booked != 1 || len(taken) != 1 || held != 1 {
			t.Errorf("FAIL: Sam's solo page and his round-robin page booked at one time at once: %d booked, %d told the time was just taken, %d bookings of Sam held at 13:00; want 1, 1, 1",
				booked, len(taken), held)
		}
	})
}

// samsBookingPages readies a calendar store for one solo host's bookings:
// Sam, with a page for each slug, open every hour of every day in UTC, and
// guest mail caught (never sent). It returns the environment and Sam's id.
func samsBookingPages(t *testing.T, slugs ...string) (*integration.Env, uuid.UUID) {
	t.Helper()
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
	t.Setenv("RESEND_API_KEY", "re_one_claim_test")
	mailbox := &guestMailbox{}
	oldClient := emailService.SharedHTTPClient
	emailService.SharedHTTPClient = &http.Client{Transport: mailbox}
	t.Cleanup(func() { emailService.SharedHTTPClient = oldClient })
	emailService.LetReservedNamesThroughForTest(t)

	sam := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username) VALUES ($1, 'sam@acme.test', 'sam')`, sam); err != nil {
		t.Fatal(err)
	}
	dg.Mutate(t, map[string]any{"dgraph.type": "User", "user_uuid": sam.String(), "user_name": "Sam Rivera",
		"user_full_name": "Samuel Rivera", "user_email_id": "sam@acme.test"})
	if du, err := userDomain.GetDgraphUserInfoByUUID(ctx, sam.String()); err != nil || du == nil {
		t.Fatalf("sam: %v", err)
	}
	for _, slug := range slugs {
		if _, err := calendarBusiness.SaveBookingPage(ctx, sam, calendarBusiness.PageInput{
			Slug: slug, Title: slug, DurationMinutes: 30, MaxDaysAhead: 30, Active: true,
			Hours: calendarBusiness.WorkingHours{Days: []int{0, 1, 2, 3, 4, 5, 6}, Start: "00:00", End: "24:00", TZ: "UTC"},
		}); err != nil {
			t.Fatalf("sam's page %s: %v", slug, err)
		}
	}
	return env, sam
}

// samsActiveBookingsAt is how many of Sam's live bookings, on any page of
// theirs, start at at.
func samsActiveBookingsAt(t *testing.T, env *integration.Env, sam uuid.UUID, at time.Time) int {
	t.Helper()
	var held int
	if err := env.PG.QueryRow(`
		SELECT count(*) FROM bookings b JOIN booking_pages p ON p.id = b.page_id
		WHERE p.user_id = $1 AND b.starts_at = $2 AND b.cancelled_at IS NULL`, sam, at).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// K5 (V-1600's class, a booking page's daily cap). One address books five
// free times of one page at once: three are booked, the three a day an
// address may book a page, and the other two are told to try tomorrow.
func TestOneAddressBookingOnePageFiveTimesAtOnceMakesThree(t *testing.T) {
	integration.ForEachCalendarStore(t, func(t *testing.T) {
		ctx := context.Background()
		env, sam := samsBookingPages(t, "intro-call")
		day := time.Now().UTC().Truncate(24 * time.Hour).Add(48 * time.Hour)

		var mu sync.Mutex
		var booked int
		var capped, other []error
		book := func(hour int) func() {
			return func() {
				_, err := calendarBusiness.Book(ctx, "intro-call", calendarBusiness.BookInput{
					Start: day.Add(time.Duration(hour) * time.Hour), Name: "Ada", Email: "ada@guest.test", TZ: "UTC"}, time.Now())
				var refused *calendarBusiness.AvailabilityError
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					booked++
				case errors.As(err, &refused) && strings.Contains(refused.Msg, "a few times today"):
					capped = append(capped, err)
				default:
					other = append(other, err)
				}
			}
		}
		env.RaceToTheWrite(t, `LOCK TABLE bookings IN SHARE MODE`, nil, book(9), book(10), book(11), book(12), book(13))

		if len(other) > 0 {
			t.Errorf("a booking answered %v", other)
		}
		var held int
		if err := env.PG.QueryRow(`
			SELECT count(*) FROM bookings b JOIN booking_pages p ON p.id = b.page_id
			WHERE p.user_id = $1 AND lower(b.guest_email) = 'ada@guest.test' AND b.cancelled_at IS NULL`, sam).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if booked != 3 || len(capped) != 2 || held != 3 {
			t.Errorf("FAIL: one address booking one page five times at once: %d booked, %d told to try tomorrow, %d bookings held; want 3, 2, 3",
				booked, len(capped), held)
		}
	})
}

// K6 (V-1601's class, the move path). A guest moves their booking on one of
// Sam's pages to a time another guest books on Sam's other page at once:
// one of them has it, and the other is told the time was just taken. The
// booking's check runs first (it waits at the held write when the move
// starts), so the move's calendar read sees no meeting of it: only a claim
// both take stops the second. Before that, one after the other: a move to a
// time already booked on the other page is refused.
func TestAMoveAndABookingOfOneHostAtOneTimeOnTwoPagesMakeOne(t *testing.T) {
	integration.ForEachCalendarStore(t, func(t *testing.T) {
		ctx := context.Background()
		env, sam := samsBookingPages(t, "intro-call", "office-hours")
		day := time.Now().UTC().Truncate(24 * time.Hour).Add(48 * time.Hour)
		at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
		book := func(slug string, hour int, name, email string) (*calendarBusiness.Booked, error) {
			return calendarBusiness.Book(ctx, slug, calendarBusiness.BookInput{Start: at(hour), Name: name, Email: email, TZ: "UTC"}, time.Now())
		}
		ada, err := book("intro-call", 9, "Ada", "ada@guest.test")
		if err != nil {
			t.Fatalf("Ada's booking: %v", err)
		}

		// One after the other: Cy has 11:00 on office-hours, and Ada's move
		// on intro-call to 11:00 is refused.
		if _, err := book("office-hours", 11, "Cy", "cy@guest.test"); err != nil {
			t.Fatalf("Cy's booking: %v", err)
		}
		_, err = calendarBusiness.RescheduleBooking(ctx, ada.CancelToken, at(11), time.Now())
		var refused *calendarBusiness.AvailabilityError
		if held := samsActiveBookingsAt(t, env, sam, at(11)); !errors.As(err, &refused) || held != 1 {
			t.Errorf("FAIL (one after the other): Ada's move to 11:00, which Cy has on Sam's other page: %v, %d bookings held at 11:00; want refused, 1",
				err, held)
		}

		// At once: Bo books 13:00 on office-hours as Ada moves there.
		var mu sync.Mutex
		said := map[string]error{}
		record := func(who string, err error) {
			mu.Lock()
			defer mu.Unlock()
			said[who] = err
		}
		env.RaceToTheWrite(t, `LOCK TABLE bookings IN SHARE MODE`, nil,
			func() {
				_, err := book("office-hours", 13, "Bo", "bo@guest.test")
				record("Bo's booking", err)
			},
			func() {
				err := env.UntilWaitingOnALock(1)
				if err == nil {
					_, err = calendarBusiness.RescheduleBooking(ctx, ada.CancelToken, at(13), time.Now())
				}
				record("Ada's move", err)
			})

		var done int
		var taken []string
		other := map[string]error{}
		for who, err := range said {
			var refused *calendarBusiness.AvailabilityError
			switch {
			case err == nil:
				done++
			case errors.As(err, &refused) && strings.Contains(refused.Msg, "just taken"):
				taken = append(taken, who)
			default:
				other[who] = err
			}
		}
		if len(other) > 0 {
			t.Errorf("answered %v", other)
		}
		if held := samsActiveBookingsAt(t, env, sam, at(13)); done != 1 || len(taken) != 1 || held != 1 {
			t.Errorf("FAIL: a move on one of Sam's pages and a booking on the other, at one time at once: %d done, %d told the time was just taken (%v), %d bookings held; want 1, 1, 1",
				done, len(taken), taken, held)
		}
	})
}
