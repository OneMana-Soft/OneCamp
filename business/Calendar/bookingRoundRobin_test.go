package Calendar

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	bookingModel "github.com/akashc777/OneCamp/models/postgres/Booking"
	"github.com/google/uuid"
)

// gcal-7 H4b: a round-robin page's pool is its owner and every host who
// accepted; a slot is free when one of them is.

func roundRobinPage(t *testing.T, owner uuid.UUID, hosts ...bookingModel.Host) *livePage {
	t.Helper()
	l := teamPage(t, owner, hosts...)
	l.page.TeamMode = teamRoundRobin
	return l
}

// rrHosts are Ana and Dan, who accepted, and Ben, only invited. The owner is
// busy at 10:00 and 11:00, Ana at 10:00 and 12:00, Dan at 10:00, Ben always.
func rrHosts() (ana, dan, ben bookingModel.Host, busy func(owner uuid.UUID) map[string][]Interval) {
	then := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ana = bookingModel.Host{UserId: uuid.New(), Name: "Ana", State: bookingModel.HostAccepted, AcceptedAt: &then}
	dan = bookingModel.Host{UserId: uuid.New(), Name: "Dan", State: bookingModel.HostAccepted, AcceptedAt: &then}
	ben = bookingModel.Host{UserId: uuid.New(), Name: "Ben", State: bookingModel.HostInvited}
	half := func(h int) Interval { return Interval{Start: teamAt(h), End: teamAt(h).Add(30 * time.Minute)} }
	busy = func(owner uuid.UUID) map[string][]Interval {
		return map[string][]Interval{
			owner.String():      {half(10), half(11)},
			ana.UserId.String(): {half(10), half(12)},
			dan.UserId.String(): {half(10)},
			ben.UserId.String(): {half(11), half(12), half(13)},
		}
	}
	return
}

func TestARoundRobinPageIsChecked(t *testing.T) {
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	a := uuid.New()
	p, err := CheckPage(teamInput("round_robin", a.String(), a.String()), now)
	if err != nil {
		t.Fatalf("round robin: %v; want it taken", err)
	}
	if p.TeamMode != teamRoundRobin || !reflect.DeepEqual(p.HostIds, []uuid.UUID{a}) {
		t.Errorf("mode %q hosts %v; want round_robin with %s once", p.TeamMode, p.HostIds, a)
	}
	var ae *AvailabilityError
	if _, err := CheckPage(teamInput("round_robin", "sam@acme.test"), now); !errors.As(err, &ae) {
		t.Errorf("a host who isn't a uuid: %v; want a refusal as a collective page's", err)
	}
}

// Free when one person of the pool is; who is free is said in the pool's
// order (owner first). An unreadable calendar takes only its person out; all
// unreadable is ErrCalendarUnread. An invited host is never read.
func TestARoundRobinSlotIsFreeWhenOneOfThePoolIs(t *testing.T) {
	owner := uuid.New()
	ana, dan, ben, busyOf := rrHosts()
	busy := busyOf(owner)
	l := roundRobinPage(t, owner, ana, dan, ben)
	unread, failed := map[string]bool{}, map[string]bool{}
	var mu sync.Mutex
	read := map[string]int{}
	oldRead := readBusy
	t.Cleanup(func() { readBusy = oldRead })
	readBusy = func(_ context.Context, who string, _, _ time.Time, _ BusyOptions) (Busy, error) {
		mu.Lock()
		read[who]++
		mu.Unlock()
		if failed[who] {
			return Busy{}, errors.New("provider down")
		}
		return Busy{Intervals: busy[who], GoogleUnread: unread[who]}, nil
	}
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	freeAt := func(h int) ([]string, error) {
		t.Helper()
		start, end, err := l.slotTimes(teamAt(h), now)
		if err != nil {
			t.Fatal(err)
		}
		return l.freeAt(context.Background(), start, end, now, nil)
	}
	o, a, d := owner.String(), ana.UserId.String(), dan.UserId.String()
	var ae *AvailabilityError
	if who, err := freeAt(10); !errors.As(err, &ae) {
		t.Errorf("10:00, everyone busy: %v %v; want taken", who, err)
	}
	if who, err := freeAt(11); err != nil || !reflect.DeepEqual(who, []string{a, d}) {
		t.Errorf("11:00: %v %v; want Ana and Dan", who, err)
	}
	if who, err := freeAt(12); err != nil || !reflect.DeepEqual(who, []string{o, d}) {
		t.Errorf("12:00: %v %v; want the owner and Dan", who, err)
	}
	if who, err := freeAt(13); err != nil || !reflect.DeepEqual(who, []string{o, a, d}) {
		t.Errorf("13:00 (Ben, invited, busy): %v %v; want all three", who, err)
	}
	if read[ben.UserId.String()] != 0 {
		t.Errorf("read Ben, who only is invited")
	}
	if err := l.slotFree(context.Background(), teamAt(11), teamAt(11).Add(30*time.Minute), now, nil); err != nil {
		t.Errorf("slotFree at 11:00: %v; want free", err)
	}
	unread[a] = true
	if who, err := freeAt(11); err != nil || !reflect.DeepEqual(who, []string{d}) {
		t.Errorf("11:00, Ana's Google unread: %v %v; want Dan alone", who, err)
	}
	failed[d] = true
	if who, err := freeAt(11); !errors.As(err, &ae) {
		t.Errorf("11:00, Ana unread, Dan's read failed: %v %v; want taken (the owner is busy)", who, err)
	}
	if who, err := freeAt(12); err != nil || !reflect.DeepEqual(who, []string{o}) {
		t.Errorf("12:00, Ana unread, Dan failed: %v %v; want the owner", who, err)
	}
	unread[o] = true
	if who, err := freeAt(13); !errors.Is(err, ErrCalendarUnread) {
		t.Errorf("13:00, nobody readable: %v %v; want ErrCalendarUnread", who, err)
	}
}

// A collective page still fails a whole answer on one unreadable calendar.
func TestACollectivePageStillFailsOnOneUnreadCalendar(t *testing.T) {
	owner := uuid.New()
	ana, dan, _, busyOf := rrHosts()
	busy := busyOf(owner)
	l := teamPage(t, owner, ana, dan)
	oldRead := readBusy
	t.Cleanup(func() { readBusy = oldRead })
	readBusy = func(_ context.Context, who string, _, _ time.Time, _ BusyOptions) (Busy, error) {
		return Busy{Intervals: busy[who], GoogleUnread: who == dan.UserId.String()}, nil
	}
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	if _, err := l.freeAt(context.Background(), teamAt(13), teamAt(13).Add(30*time.Minute), now, nil); !errors.Is(err, ErrCalendarUnread) {
		t.Errorf("collective, Dan unread: %v; want ErrCalendarUnread", err)
	}
}

// The public page offers the union of the pool's free time and names the
// accepted hosts; with a calendar unread it offers the rest and keeps nothing.
func TestARoundRobinPagesPublicSlotsAndNames(t *testing.T) {
	owner := uuid.New()
	ana, dan, ben, busyOf := rrHosts()
	busy := busyOf(owner)
	reads := withPage(t, owner, nil)
	loadLive = func(context.Context, string) (*livePage, error) { return roundRobinPage(t, owner, ana, dan, ben), nil }
	unread := ""
	busyFor = func(_ context.Context, who string, _, _ time.Time) (Busy, error) {
		reads.Add(1)
		if who == ben.UserId.String() {
			t.Errorf("read Ben, who only is invited")
		}
		return Busy{Intervals: busy[who], GoogleUnread: who == unread}, nil
	}
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	look := func(at time.Time) map[time.Time]bool {
		t.Helper()
		p, err := GetPublicPage(context.Background(), "team-call", teamDay, at)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(p.HostNames, []string{"Ana", "Dan"}) {
			t.Errorf("host names %v; want [Ana Dan]", p.HostNames)
		}
		offered := map[time.Time]bool{}
		for _, s := range p.Slots {
			offered[s.Start] = true
		}
		return offered
	}
	if o := look(now); o[teamAt(10)] || !o[teamAt(11)] || !o[teamAt(12)] || !o[teamAt(13)] {
		t.Errorf("10:00 %v 11:00 %v 12:00 %v 13:00 %v; want 10:00 alone taken", o[teamAt(10)], o[teamAt(11)], o[teamAt(12)], o[teamAt(13)])
	}
	pageCache.forgetBusy(dan.UserId.String()) // Dan's calendar changed, and can't be read now
	unread = dan.UserId.String()
	if o := look(now); o[teamAt(10)] || o[teamAt(11)] != true || !o[teamAt(12)] {
		t.Errorf("Dan unread: 11:00 %v 12:00 %v; want Ana's 11:00 and the owner's 12:00", o[teamAt(11)], o[teamAt(12)])
	}
	// Past an unread calendar's own short keep, a kept answer would read
	// nothing; one not kept reads Dan again.
	before := reads.Load()
	look(now.Add(unreadBusyTTL + time.Second))
	if reads.Load() == before {
		t.Error("an answer read with Dan's calendar unread was kept")
	}
}

// The turn: whoever is free and was never booked on the page goes first, in
// the pool's order; then whoever's newest live booking is oldest; a person
// whose live booking overlaps the slot is out.
func TestTheTurnGoesToWhoeverWaitedLongest(t *testing.T) {
	owner, ana, dan := uuid.New(), uuid.New(), uuid.New()
	at := func(m int) time.Time { return time.Date(2026, 11, 18, 9, m, 0, 0, time.UTC) }
	turn := func(who uuid.UUID, m int, clash bool) bookingModel.Turn {
		return bookingModel.Turn{UserId: who, Newest: at(m), Clash: clash}
	}
	cases := []struct {
		what  string
		free  []uuid.UUID
		turns []bookingModel.Turn
		want  uuid.UUID
		ok    bool
	}{
		{"nobody booked yet: the owner", []uuid.UUID{owner, ana, dan}, nil, owner, true},
		{"the owner booked: Ana", []uuid.UUID{owner, ana, dan}, []bookingModel.Turn{turn(owner, 1, false)}, ana, true},
		{"owner and Ana booked: Dan", []uuid.UUID{owner, ana, dan}, []bookingModel.Turn{turn(owner, 1, false), turn(ana, 2, false)}, dan, true},
		{"all booked: the oldest newest", []uuid.UUID{owner, ana, dan}, []bookingModel.Turn{turn(owner, 5, false), turn(ana, 2, false), turn(dan, 3, false)}, ana, true},
		{"a tie: the earlier in the pool", []uuid.UUID{owner, ana, dan}, []bookingModel.Turn{turn(owner, 4, false), turn(ana, 2, false), turn(dan, 2, false)}, ana, true},
		{"never booked but busy: not offered here", []uuid.UUID{owner, ana}, []bookingModel.Turn{turn(owner, 1, false), turn(ana, 2, false)}, owner, true},
		{"a clash is out", []uuid.UUID{owner, ana}, []bookingModel.Turn{turn(owner, 1, true), turn(ana, 2, false)}, ana, true},
		{"everyone clashes", []uuid.UUID{owner}, []bookingModel.Turn{turn(owner, 1, true)}, uuid.Nil, false},
		{"a turn of someone not free counts for nothing", []uuid.UUID{dan}, []bookingModel.Turn{turn(owner, 1, false)}, dan, true},
		{"nobody free", nil, nil, uuid.Nil, false},
	}
	for _, c := range cases {
		got, ok := nextInTurn(c.free, c.turns)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: %v %v; want %v %v", c.what, got, ok, c.want, c.ok)
		}
	}
}

// A booking's people: who organises it (its host, or the owner) first; told,
// everyone on its event in every mode; checked, a round-robin booking's host
// alone, else everyone on its event still in the workspace (in: the read of
// them). Never the page's mode or hosts now (CR-518 F1b and NB1).
func TestABookingsPeopleAreItsOwn(t *testing.T) {
	owner, ana, dan := uuid.New(), uuid.New(), uuid.New()
	ev := &dgraphStruct.DgraphEvent{CreatedBy: &dgraphStruct.DgraphUser{Uuid: owner.String()},
		Participants: []*dgraphStruct.DgraphUser{{Uuid: ana.String()}, nil, {Uuid: owner.String()}}}
	page := func(mode string) *bookingModel.Page {
		return &bookingModel.Page{Id: uuid.New(), UserId: owner, TeamMode: mode}
	}
	o, a, d := owner.String(), ana.String(), dan.String()
	left := time.Now()
	anaIn := []*dgraphStruct.DgraphUser{{Uuid: o}, {Uuid: a}}
	anaGone := []*dgraphStruct.DgraphUser{{Uuid: o}, {Uuid: a, DeletedAt: &left}}
	cases := []struct {
		what          string
		p             *bookingModel.Page
		b             *bookingModel.Booking
		ev            *dgraphStruct.DgraphEvent
		in            []*dgraphStruct.DgraphUser
		checked, told []string
	}{
		// CR-518 NB1, the lead's decision: a booking without a host checks
		// everyone on its event still in the workspace, in whatever mode its
		// page is now and whoever hosts it now (the page's hosts are no input).
		{"solo, Ana added to its meeting", page(teamSolo), &bookingModel.Booking{}, ev, anaIn, []string{o, a}, []string{o, a}},
		{"collective: the event's", page(teamCollective), &bookingModel.Booking{}, ev, anaIn, []string{o, a}, []string{o, a}},
		{"collective, Ana left the page, not the workspace", page(teamCollective), &bookingModel.Booking{}, ev, anaIn, []string{o, a}, []string{o, a}},
		{"collective, its page now solo", page(teamSolo), &bookingModel.Booking{}, ev, anaIn, []string{o, a}, []string{o, a}},
		{"collective, Ana left the workspace", page(teamCollective), &bookingModel.Booking{}, ev, anaGone, []string{o}, []string{o, a}},
		{"collective, Ana not found", page(teamCollective), &bookingModel.Booking{}, ev, anaIn[:1], []string{o}, []string{o, a}},
		{"collective, event unread", page(teamCollective), &bookingModel.Booking{}, nil, anaIn, []string{o}, []string{o}},
		{"collective, its page now round robin", page(teamRoundRobin), &bookingModel.Booking{}, ev, anaIn, []string{o, a}, []string{o, a}},
		{"round robin, Dan's, Ana added", page(teamRoundRobin), &bookingModel.Booking{HostId: &dan},
			&dgraphStruct.DgraphEvent{CreatedBy: &dgraphStruct.DgraphUser{Uuid: d}, Participants: []*dgraphStruct.DgraphUser{{Uuid: a}}},
			anaIn, []string{d}, []string{d, a}},
		{"round robin, Dan's, its page now collective", page(teamCollective), &bookingModel.Booking{HostId: &dan},
			&dgraphStruct.DgraphEvent{CreatedBy: &dgraphStruct.DgraphUser{Uuid: d}}, anaIn, []string{d}, []string{d}},
	}
	for _, c := range cases {
		checked, told := bookingPeople(c.p, c.b, c.ev, c.in)
		if !reflect.DeepEqual(checked, c.checked) || !reflect.DeepEqual(told, c.told) {
			t.Errorf("%s: checked %v, told %v; want %v, %v", c.what, checked, told, c.checked, c.told)
		}
	}
}

// CR-517 F1, V-1355: a host who has left the workspace stays an accepted row
// but is out of every page: never in a round-robin pool (so never given the
// turn) and not named, and a collective page neither reads nor counts their
// busy time.
func TestAHostWhoLeftTheWorkspaceIsOutOfThePage(t *testing.T) {
	owner := uuid.New()
	ana, dan, _, busyOf := rrHosts()
	cy := bookingModel.Host{UserId: uuid.New(), Name: "Cy", State: bookingModel.HostAccepted, AcceptedAt: ana.AcceptedAt}
	people := []*dgraphStruct.DgraphUser{{Uuid: ana.UserId.String(), UserFullName: "Ana"}, {Uuid: dan.UserId.String(), UserFullName: "Dan"},
		{Uuid: cy.UserId.String(), UserFullName: "Cy", DeletedAt: ana.AcceptedAt}}
	hosts := named([]bookingModel.Host{ana, dan, cy, {UserId: uuid.New(), State: bookingModel.HostAccepted}}, people)
	if hosts[0].Departed || hosts[1].Departed || !hosts[2].Departed || !hosts[3].Departed || hosts[2].Name != "Cy" {
		t.Fatalf("named %+v; want Cy, and the one not found, departed", hosts)
	}
	busy := busyOf(owner)
	busy[cy.UserId.String()] = []Interval{{Start: teamAt(9), End: teamAt(9).Add(30 * time.Minute)}}
	withPage(t, owner, nil)
	mode := teamRoundRobin
	loadLive = func(context.Context, string) (*livePage, error) {
		l := teamPage(t, owner, hosts...)
		l.page.TeamMode = mode
		return l, nil
	}
	busyFor = func(_ context.Context, who string, _, _ time.Time) (Busy, error) {
		if who == cy.UserId.String() {
			t.Errorf("%s: read Cy, who left the workspace", mode)
		}
		return Busy{Intervals: busy[who]}, nil
	}
	now := time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC)
	for _, m := range []string{teamRoundRobin, teamCollective} {
		mode = m
		pageCache.forgetOwner(owner.String())
		p, err := GetPublicPage(context.Background(), "team-call", teamDay, now)
		if err != nil {
			t.Fatal(err)
		}
		offered := map[time.Time]bool{}
		for _, s := range p.Slots {
			offered[s.Start] = true
		}
		// Everyone else is busy at 10:00, Cy alone free; Cy alone busy at 9:00.
		if !reflect.DeepEqual(p.HostNames, []string{"Ana", "Dan"}) || offered[teamAt(10)] || !offered[teamAt(9)] {
			t.Errorf("%s: names %v, 10:00 %v, 9:00 %v; want Ana and Dan named, 10:00 taken, 9:00 offered", m, p.HostNames, offered[teamAt(10)], offered[teamAt(9)])
		}
	}
}
