package Calendar

// gcal-7 H4a: team booking pages. A collective page is booked with its owner
// and every member who accepted to host it: its free time is when all of them
// are free, its meetings land on the owner's calendar with the hosts on them,
// and each host is told as the owner is.
//
// Permissions: the owner alone edits the page and its host list (SavePage's
// id and user_id). A member sees a page among the ones they host only through
// their own host row, and accepts or leaves only that row; they never edit
// the page. A host's busy time counts from accepting until leaving. The public
// page names accepted hosts, nothing more.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userDgraphModels "github.com/akashc777/OneCamp/models/dgraph/User"
	bookingModel "github.com/akashc777/OneCamp/models/postgres/Booking"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

const (
	teamSolo       = "solo"
	teamCollective = "collective"
	teamRoundRobin = "round_robin"
	maxHosts       = 9 // besides the owner
	// teamBusyReads is how many of a team page's people have their calendars
	// read at once: each is their own provider call (their own Google token).
	teamBusyReads = 4
)

// teamBusyTimeout bounds a team page's whole busy read, every person's
// together (swapped in tests).
var teamBusyTimeout = busyReadTimeout

// checkTeam is a page's team mode and its hosts, each once. Pure.
func checkTeam(in PageInput) (string, []uuid.UUID, error) {
	mode := strings.TrimSpace(in.TeamMode)
	switch mode {
	case "", teamSolo:
		if len(in.Hosts) > 0 {
			return "", nil, &AvailabilityError{Msg: "Only a team page has hosts: make it a team page, or take its hosts off."}
		}
		return teamSolo, nil, nil
	case teamCollective, teamRoundRobin:
	default:
		return "", nil, &AvailabilityError{Msg: "A page is yours alone or a team's."}
	}
	seen := map[uuid.UUID]bool{}
	hosts := []uuid.UUID{}
	for _, h := range in.Hosts {
		id, err := uuid.Parse(strings.TrimSpace(h))
		if err != nil {
			return "", nil, &AvailabilityError{Msg: "A host must be a member of this workspace."}
		}
		if !seen[id] {
			seen[id] = true
			hosts = append(hosts, id)
		}
	}
	if len(hosts) > maxHosts {
		return "", nil, &AvailabilityError{Msg: fmt.Sprintf("A team page has up to %d hosts besides you.", maxHosts)}
	}
	return mode, hosts, nil
}

// pageKeptFrom is the owner's stored page when an update leaves out its team
// mode or its hosts, to keep them from; nil on a create, when both are sent,
// or when the id is no uuid (CheckPage refuses it).
func pageKeptFrom(owner uuid.UUID, in PageInput) (*bookingModel.Page, error) {
	if in.Id == "" || (strings.TrimSpace(in.TeamMode) != "" && in.Hosts != nil) {
		return nil, nil
	}
	id, err := uuid.Parse(in.Id)
	if err != nil {
		return nil, nil
	}
	p, err := bookingModel.PageById(id)
	if err != nil {
		return nil, err
	}
	if p == nil || p.UserId != owner || p.DeletedAt != nil {
		return nil, &AvailabilityError{Msg: "That isn't one of your pages."}
	}
	return p, nil
}

// keepsHosts is whether an update leaves stored's host rows as they are: its
// host list was left out (nil, not []), and the save doesn't make a team
// page solo, which has nobody. Pure.
func keepsHosts(stored *bookingModel.Page, hosts []string, mode string) bool {
	return stored != nil && hosts == nil && !(mode == teamSolo && stored.TeamMode != teamSolo)
}

// checkHosts refuses the owner as a host of their own page, then anyone who
// isn't an active human member, in one read.
func checkHosts(ctx context.Context, owner uuid.UUID, hosts []uuid.UUID) error {
	for _, h := range hosts {
		if h == owner {
			return &AvailabilityError{Msg: "You own this page: add other members as its hosts."}
		}
	}
	if len(hosts) == 0 {
		return nil
	}
	ok, err := bookingModel.EligibleHosts(ctx, hosts)
	if err != nil {
		return err
	}
	for _, h := range hosts {
		if !ok[h] {
			return &AvailabilityError{Msg: "Only active members of this workspace can host a page: not bots, guests or people who have left."}
		}
	}
	return nil
}

// hostsOf is pages' host rows with their names and who of them has left the
// workspace (named): one read of the rows, one of the people.
func hostsOf(ctx context.Context, pages []uuid.UUID) ([]bookingModel.Host, error) {
	hosts, err := bookingModel.HostsOfPages(ctx, pages)
	if err != nil || len(hosts) == 0 {
		return hosts, err
	}
	ids := make([]string, 0, len(hosts))
	for _, h := range hosts {
		ids = append(ids, h.UserId.String())
	}
	people, err := userDomain.GetPeopleByUUIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	return named(hosts, people), nil
}

// named is hosts with each one's name from people, and Departed for one who
// has left the workspace or isn't found (departed, CR-517 F1). Pure.
func named(hosts []bookingModel.Host, people []*dgraphStruct.DgraphUser) []bookingModel.Host {
	byID := firstNodes(people)
	for i := range hosts {
		p := byID[hosts[i].UserId.String()]
		if p != nil {
			hosts[i].Name = bookingOwnerName(p)
		}
		hosts[i].Departed = departed(p)
	}
	return hosts
}

// firstNodes is people by uuid: a person's own node comes first, an import's
// later copies are not read. Pure.
func firstNodes(people []*dgraphStruct.DgraphUser) map[string]*dgraphStruct.DgraphUser {
	byID := make(map[string]*dgraphStruct.DgraphUser, len(people))
	for _, p := range people {
		if p == nil {
			continue
		}
		if _, seen := byID[p.Uuid]; !seen {
			byID[p.Uuid] = p
		}
	}
	return byID
}

// departed is whether a person as read (nil: not found) has left the
// workspace, as bookingHost reads them. Pure.
func departed(p *dgraphStruct.DgraphUser) bool {
	return p == nil || helpers.IsSoftDeleted(p.DeletedAt)
}

// namesOf is each person's display name by uuid, in one read.
func namesOf(ctx context.Context, ids []string) (map[string]string, error) {
	people, err := userDomain.GetPeopleByUUIDs(ctx, ids)
	out := make(map[string]string, len(people))
	for _, p := range people {
		if p != nil {
			out[p.Uuid] = bookingOwnerName(p)
		}
	}
	return out, err
}

// accepted is the hosts whose time counts: they accepted and haven't left the
// page nor the workspace (Departed).
func accepted(hosts []bookingModel.Host) []bookingModel.Host {
	out := []bookingModel.Host{}
	for _, h := range hosts {
		if h.State == bookingModel.HostAccepted && !h.Departed {
			out = append(out, h)
		}
	}
	return out
}

// people is whose calendars the page's free time is cut from: its owner,
// then every host who accepted (a round-robin page's pool, in turn order); a
// move's, its booking's own people alone (only).
func (l *livePage) people() []string {
	if l.only != nil {
		return l.only
	}
	out := []string{l.page.UserId.String()}
	for _, h := range accepted(l.hosts) {
		out = append(out, h.UserId.String())
	}
	return out
}

// hostIDs is the page's accepted hosts, the people its meetings carry.
func (l *livePage) hostIDs() []string { return l.people()[1:] }

// hostNames is what the public page shows of the hosts: accepted ones' names.
func (l *livePage) hostNames() []string {
	var out []string
	for _, h := range accepted(l.hosts) {
		out = append(out, h.Name)
	}
	return out
}

// busyRead is one person's busy time, read for a page's answer.
type busyRead func(ctx context.Context, who string) (Busy, error)

// readEach is each of people's busy time and its read's error. Each person is
// one provider call (their own calendars, their own Google token: no read
// spans two people's), so the calls run side by side, at most teamBusyReads
// at once, under one timeout from ctx (CR-452 F4); a read that never answers
// is ErrCalendarUnread.
func readEach(ctx context.Context, people []string, read busyRead) ([]Busy, []error) {
	ctx, cancel := context.WithTimeout(ctx, teamBusyTimeout)
	defer cancel()
	each := make([]Busy, len(people))
	errs := make([]error, len(people))
	at := make([]int, len(people))
	for i := range people {
		at[i], errs[i] = i, ErrCalendarUnread // until its read answers
	}
	helpers.EachBounded("calendar.team-busy", at, teamBusyReads, func(i int) {
		each[i], errs[i] = read(ctx, people[i])
	})
	return each, errs
}

// teamBusy is when any of people is busy: a solo or a collective page's, all
// of whom meet the guest. Any one read that fails, or never answers, fails
// the whole answer; anyone's Google calendar that can't be read marks it
// GoogleUnread, which a booking or a move refuses (ErrCalendarUnread) and a
// public page shows but never keeps. A round-robin page reads each person
// alone instead (freeSlotsOf).
func teamBusy(ctx context.Context, people []string, read busyRead) (Busy, error) {
	each, errs := readEach(ctx, people, read)
	var all Busy
	for i, b := range each {
		if errs[i] != nil {
			return Busy{}, errs[i]
		}
		all.Intervals = append(all.Intervals, b.Intervals...)
		all.Spans = append(all.Spans, b.Spans...)
		all.GoogleUnread = all.GoogleUnread || b.GoogleUnread
	}
	// Each person's are sorted, the whole isn't: FreeSlots walks them in
	// order, so a host's 11:00 after the owner's 13:00 went unseen.
	all.Intervals = MergeBusy(all.Intervals)
	return all, nil
}

// MyBookingPages is the owner's pages, each team page with its hosts by
// name and state.
func MyBookingPages(ctx context.Context, owner uuid.UUID) ([]bookingModel.Page, error) {
	pages, err := bookingModel.ListPages(owner)
	if err != nil {
		return nil, err
	}
	ids := []uuid.UUID{}
	for _, p := range pages {
		if p.TeamMode != teamSolo {
			ids = append(ids, p.Id)
		}
	}
	if len(ids) == 0 {
		return pages, nil
	}
	hosts, err := hostsOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range pages {
		for _, h := range hosts {
			if h.PageId == pages[i].Id {
				pages[i].Hosts = append(pages[i].Hosts, h)
			}
		}
	}
	return pages, nil
}

// HostingBookingPages is the pages member hosts or is invited to, with their
// owners' names.
func HostingBookingPages(ctx context.Context, member uuid.UUID) ([]bookingModel.Hosted, error) {
	list, err := bookingModel.Hosting(ctx, member)
	if err != nil || len(list) == 0 {
		return list, err
	}
	ids := make([]string, 0, len(list))
	for _, h := range list {
		ids = append(ids, h.OwnerId.String())
	}
	names, err := namesOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].OwnerName = names[list[i].OwnerId.String()]
	}
	return list, nil
}

// AnswerBookingHost is member accepting (or leaving) page through their own
// host row; ErrNoPage when they have none on a live page. The page's answers
// are cut afresh: the member's time counts from now, or stops.
func AnswerBookingHost(ctx context.Context, page, member uuid.UUID, accept bool) error {
	owner, ok, err := bookingModel.AnswerHost(ctx, page, member, accept)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoPage
	}
	pageCache.forgetOwner(owner.String())
	return nil
}

// tellInvited tells each member just invited to host page p, owner's. The
// owner's name is the session's (owner); only a caller without one, or a
// session with no name, reads it.
func tellInvited(ctx context.Context, p *bookingModel.Page, owner *dgraphStruct.DgraphUser, invited []uuid.UUID) {
	if len(invited) == 0 {
		return
	}
	name := ""
	if owner != nil {
		name = bookingOwnerName(owner)
	}
	if name == "" {
		names, err := namesOf(ctx, []string{p.UserId.String()})
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/Calendar/tellInvited owner name err: %+v", err)
		}
		name = names[p.UserId.String()]
	}
	hosts := make([]string, 0, len(invited))
	for _, h := range invited {
		hosts = append(hosts, h.String())
	}
	notificationBusiness.TellBookingHostInvited(ctx, notificationBusiness.HostInvite{
		HostUUIDs: hosts, OwnerName: name, PageID: p.Id.String(),
		PageTitle: p.Title, InvitedAt: p.UpdatedAt,
	})
}

// freeSet is free slots and whose they are.
type freeSet struct {
	who   []string
	slots []Interval
}

// together is whether l's people are free only when all of them are, an
// unread calendar refusing: a solo or a collective page's, and a move that
// checks several people (a collective booking's on a page since switched to
// round robin, CR-518 F2). A round-robin pool, and a round-robin booking's
// host alone, are each read alone.
func (l *livePage) together() bool {
	return l.page.TeamMode != teamRoundRobin || len(l.only) > 1
}

// freeSlotsOf is the page's free slots in from..to by its people's busy time
// (read): together, one set, everyone's at once; else one per pool member,
// theirs. partial is an answer read without someone's calendar: a pool
// leaves that person out (the rest still answer; nobody readable is
// ErrCalendarUnread), together is GoogleUnread.
func (l *livePage) freeSlotsOf(ctx context.Context, read busyRead, from, to, now time.Time) ([]freeSet, bool, error) {
	people := l.people()
	if l.together() {
		busy, err := teamBusy(ctx, people, read)
		if err != nil {
			return nil, false, err
		}
		return []freeSet{{who: people, slots: FreeSlots(busy.Intervals, from, to, l.hours, l.rules(now))}}, busy.GoogleUnread, nil
	}
	each, errs := readEach(ctx, people, read)
	out := make([]freeSet, 0, len(people))
	var unread []string
	for i, b := range each {
		if errs[i] != nil || b.GoogleUnread {
			unread = append(unread, people[i])
			continue
		}
		out = append(out, freeSet{who: people[i : i+1], slots: FreeSlots(MergeBusy(b.Intervals), from, to, l.hours, l.rules(now))})
	}
	if len(unread) > 0 {
		helpers.LogErrorWithContext(ctx, "business/Calendar/freeSlotsOf page %s: %d of %d calendars unread, left out: %v", l.page.Id, len(unread), len(people), unread)
	}
	if len(out) == 0 {
		return nil, true, ErrCalendarUnread
	}
	return out, len(unread) > 0, nil
}

// freeAt is who of the page's people is free for start..end, read now, in
// their order: together, everyone; else those of the pool free then. own is
// the event a move moves, left out of everyone's busy time. Nobody free is
// "just taken".
func (l *livePage) freeAt(ctx context.Context, start, end, now time.Time, own *dgraphStruct.DgraphEvent) ([]string, error) {
	if slotChecking != nil {
		slotChecking()
	}
	from, to := start.Add(-time.Hour), end.Add(time.Hour)
	sets, partial, err := l.freeSlotsOf(ctx, func(ctx context.Context, who string) (Busy, error) {
		return readBusy(ctx, who, from.Add(-24*time.Hour), to.Add(24*time.Hour), BusyOptions{Except: own})
	}, from, to, now)
	if err != nil {
		return nil, err
	}
	// Time a calendar couldn't be read for is never free to everyone at once.
	if partial && l.together() {
		return nil, ErrCalendarUnread
	}
	var free []string
	for _, set := range sets {
		for _, s := range set.slots {
			if s.Start.Equal(start) {
				free = append(free, set.who...)
				break
			}
		}
	}
	if len(free) == 0 {
		return nil, &AvailabilityError{Msg: "That time was just taken. Pick another."}
	}
	return free, nil
}

// slotsOf is every slot of sets, each start once, in order. Pure.
func slotsOf(sets []freeSet) []Interval {
	var all []Interval
	for _, set := range sets {
		all = append(all, set.slots...)
	}
	if len(sets) < 2 {
		return all
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Start.Before(all[j].Start) })
	out := all[:0]
	for _, s := range all {
		if len(out) == 0 || !out[len(out)-1].Start.Equal(s.Start) {
			out = append(out, s)
		}
	}
	return out
}

// nextInTurn is whose turn a round-robin booking is, of free (in pool order:
// owner, then hosts by invite): whoever was never booked live on the page
// goes first, then whoever's newest live booking is oldest; a tie goes to
// the earlier in free. Someone whose live booking overlaps the slot is out
// (turns, the page's, read under its lock). Pure.
func nextInTurn(free []uuid.UUID, turns []bookingModel.Turn) (uuid.UUID, bool) {
	newest := make(map[uuid.UUID]bookingModel.Turn, len(turns))
	for _, t := range turns {
		newest[t.UserId] = t
	}
	var who uuid.UUID
	var at time.Time
	found := false
	for _, f := range free {
		var when time.Time // never booked: before anyone
		if t, ok := newest[f]; ok {
			if t.Clash {
				continue
			}
			when = t.Newest
		}
		if !found || when.Before(at) {
			who, at, found = f, when, true
		}
	}
	return who, found
}

// pool is a round-robin page's Pool of free at a slot (nil for any other
// page): Reserve's, or a move's with its host alone.
func (l *livePage) pool(free []string) (*bookingModel.Pool, error) {
	if l.page.TeamMode != teamRoundRobin {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(free))
	for _, f := range free {
		id, err := uuid.Parse(f)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return &bookingModel.Pool{Owner: l.page.UserId, Free: ids, Pick: nextInTurn}, nil
}

// bookingPeople is booking b's own people, never page p's mode or hosts now
// (CR-452 NB2, CR-518 F1b and NB1), who organises its meeting (its host, or
// p's owner) first. told is everyone on its event ev (nil: unread), whom a
// move and a cancel tell; checked is whose free time a move checks: a
// booking's with a host of its own (round robin), that host alone, else
// everyone on ev still in the workspace (in: onEvent's read of them; not
// departed), even one who has since left p or whatever p's mode is now. Pure.
func bookingPeople(p *bookingModel.Page, b *bookingModel.Booking, ev *dgraphStruct.DgraphEvent, in []*dgraphStruct.DgraphUser) (checked, told []string) {
	lead := p.UserId.String()
	if b.HostId != nil {
		lead, in = b.HostId.String(), nil
	}
	checked, told = []string{lead}, []string{lead}
	if ev == nil {
		return checked, told
	}
	stays := firstNodes(in)
	seen := map[string]bool{lead: true}
	for _, x := range ev.Participants {
		if x == nil || seen[x.Uuid] {
			continue
		}
		seen[x.Uuid] = true
		told = append(told, x.Uuid)
		if !departed(stays[x.Uuid]) {
			checked = append(checked, x.Uuid)
		}
	}
	return checked, told
}

// onEvent is everyone on hostless booking b's event ev as read, for
// bookingPeople to check those still in the workspace: one read, none for a
// booking with a host of its own or an unread event.
func onEvent(ctx context.Context, b *bookingModel.Booking, ev *dgraphStruct.DgraphEvent) ([]*dgraphStruct.DgraphUser, error) {
	if b.HostId != nil || ev == nil {
		return nil, nil
	}
	return userDomain.GetPeopleByUUIDs(ctx, eventPeople(ev))
}

// bookingHost is who booking b is with: its host's account and the name its
// guest knows them by, or with no host the page owner's (owner, name). Every
// confirmation, token view, guest mail and reminder names them. One read for
// a host; a host who has left the workspace is ErrNoPage.
func bookingHost(ctx context.Context, owner *model.UserInfo, name string, b *bookingModel.Booking) (*model.UserInfo, string, error) {
	if b.HostId == nil {
		return owner, name, nil
	}
	du, err := userDomain.GetDgraphUserInfoByUUID(ctx, b.HostId.String())
	if err != nil && !errors.Is(err, userDgraphModels.ErrNotFound) {
		return nil, "", err
	}
	if du == nil || helpers.IsSoftDeleted(du.DeletedAt) {
		return nil, "", ErrNoPage
	}
	return &model.UserInfo{UserPostgresInfo: model.User{Id: *b.HostId}, UserDgraphInfo: *du}, bookingOwnerName(du), nil
}
