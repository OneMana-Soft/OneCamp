package business

// The engine's read (calendar A3a): who a meeting is for, as the asker may
// see them (calendarBusiness.PeopleSeenBy, Find a time's rule), each one's
// busy times (BusyFor), their own working hours in their zone (Person
// Preferences: calendar.working_hours and zone), and their names for the
// reasons, then Rank. A person who keeps no hours can be asked any time, as
// before; the request's hours, when it sends some, stand for the asker's
// until they keep their own.

import (
	"context"
	"errors"
	"fmt"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

// Ranked is what a request for times is answered with: the suggestions, the
// people whose Google calendar couldn't be read (their times may clash
// there), and those whose busy times the workspace keeps from the asker (the
// times don't count them).
type Ranked struct {
	Suggestions []Suggestion `json:"suggestions"`
	Unread      []string     `json:"unread,omitempty"`
	Private     []string     `json:"private,omitempty"`
	// AskerHours is the hours searched for the asker and where they came
	// from: their own saved hours (or the defaults in place of saved hours
	// that can't be used: in their saved zone, or where the request is when
	// that zone can't be loaded here), else the hours asked with the asker's
	// request's own account of them (FindTimeInput.HoursFrom), else none.
	// Go's alone: the reply leaves it out, and it names only the asker's own
	// hours, for the asker.
	AskerHours calendarBusiness.SearchedHours `json:"-"`
}

const (
	// MaxPeople is the most people one search compares.
	MaxPeople = 20
	maxRange  = 14 * 24 * time.Hour
)

// Seams for tests. busyFor is the calendar's one busy read (ReadBusy).
var (
	busyFor      = calendarBusiness.ReadBusy
	hoursOf      = calendarBusiness.KeptHoursOf
	peopleSeenBy = calendarBusiness.PeopleSeenBy
	roomsBusy    = calendarBusiness.RoomsBusy
	peopleOf     = func(ctx context.Context, ids []string) ([]*dgraphStruct.DgraphUser, error) {
		return userDomain.GetPeopleByUUIDs(ctx, ids)
	}
)

// How long a meeting may run, in minutes. find_time's schema
// (business/CalendarAPI) says it from these.
const (
	MinMeetingMinutes = 15
	MaxMeetingMinutes = 8 * 60
)

// Suggestions answers a request for times between in.From and in.To: the
// asker and everyone it names, each in their own hours and zone, ranked
// with reasons (Rank).
func Suggestions(ctx context.Context, askerUUID string, in calendarBusiness.FindTimeInput, now time.Time) (*Ranked, error) {
	m, err := suggest(ctx, askerUUID, in, nil, now)
	if err != nil {
		return nil, err
	}
	return &m.Ranked, nil
}

// Move is the engine's answer for a meeting being moved: the times it could
// move to (Ranked); Now, who can make the time it is at now and who can't
// (busy, or outside their own hours); and Read, whose times count (the asker
// first, then each one named whom the asker may see). Now and the times come
// from one read.
type Move struct {
	Ranked
	Now  Suggestion
	Read []string
}

// Moving is Suggestions for ev, a meeting being moved: everyone's busy times
// are read with ev left out (calendarBusiness.BusyOptions.Except, its Google
// copy too), so its own time is no clash with itself. The read also covers
// ev's own time, for Now, when that and the range searched fit in twice the
// engine's range; past that Now judges nobody. Which event is left out is
// Go's alone: FindTimeInput carries none, so no request body can name one.
func Moving(ctx context.Context, askerUUID string, in calendarBusiness.FindTimeInput, ev *dgraphStruct.DgraphEvent, now time.Time) (*Move, error) {
	if ev == nil || ev.StartTime == nil || ev.EndTime == nil {
		return nil, refused("That meeting has no time to move from.")
	}
	return suggest(ctx, askerUUID, in, ev, now)
}

// suggest is Suggestions, and Moving when moving is set.
func suggest(ctx context.Context, askerUUID string, in calendarBusiness.FindTimeInput, moving *dgraphStruct.DgraphEvent, now time.Time) (*Move, error) {
	ids := []string{askerUUID}
	seen := map[string]bool{askerUUID: true}
	for _, p := range in.Participants {
		if _, err := uuid.Parse(p); err != nil {
			return nil, refused("One of those people isn't in this workspace.")
		}
		if !seen[p] {
			seen[p] = true
			ids = append(ids, p)
		}
	}
	if err := PeopleOverCap(len(ids)); err != nil {
		return nil, err
	}
	if in.DurationMinutes < MinMeetingMinutes || in.DurationMinutes > MaxMeetingMinutes {
		return nil, refused("Meetings run from 15 minutes to 8 hours.")
	}
	from, to := SearchedRange(in.From, in.To, now)
	if !to.After(from) {
		return nil, refused("Pick a range that ends after it starts.")
	}

	readFrom, readTo, judgeNow := from, to, false
	if moving != nil {
		s, e := *moving.StartTime, *moving.EndTime
		if from.Before(s) {
			s = from
		}
		if to.After(e) {
			e = to
		}
		if e.Sub(s) <= 2*maxRange {
			readFrom, readTo, judgeNow = s, e, true
		}
	}
	people, zone, res, err := readPeople(ctx, askerUUID, ids, readFrom, readTo, calendarBusiness.SearchedHours{Hours: in.Hours, Source: in.HoursFrom}, in.DefaultHours, moving)
	if err != nil {
		return nil, err
	}
	booked, err := roomsBusy(ctx, askerUUID, in.Rooms, from, to)
	if err != nil {
		return nil, err
	}
	res.Suggestions = Rank(people, Ask{
		RoomsBusy: booked,
		Duration:  time.Duration(in.DurationMinutes) * time.Minute,
		Step:      15 * time.Minute,
		From:      from,
		To:        to,
		// From the quarter hour after now, so the first isn't 10:07.
		Earliest: now.Truncate(15 * time.Minute).Add(15 * time.Minute),
		Zone:     zone,
		PerDay:   3,
		Limit:    12,
	})
	if res.Suggestions == nil {
		res.Suggestions = []Suggestion{}
	}
	m := &Move{Ranked: *res}
	for _, p := range people {
		m.Read = append(m.Read, p.ID)
	}
	if judgeNow {
		m.Now = At(people, *moving.StartTime, *moving.EndTime)
	}
	return m, nil
}

// readPeople is the engine's read for ids (the asker first) between from and
// to: those the asker may see, each with their busy times, hours and name,
// and the asker's zone; asked (the request's hours and where they came from)
// stands for the asker's hours until they keep their own; someone whose
// saved zone this server can't load (SearchedHours.NoZone) is searched in
// the default hours where the request is, never at any hour: defaults, when
// the caller hands them (FindTimeInput.DefaultHours: it knows a location,
// a fixed UTC offset, that the hours asked can only write in UTC), else the
// default hours in the zone of the hours asked (UTC when that zone doesn't
// load). except, when set,
// is a meeting being moved, left out of every busy time read
// (calendarBusiness.BusyOptions.Except). The answer carries who is private,
// whose Google calendar went unread, and the hours the asker was searched in
// and where they came from (AskerHours). Suggestions, Moving and PlanWeek
// all read through it.
func readPeople(ctx context.Context, askerUUID string, ids []string, from, to time.Time, asked calendarBusiness.SearchedHours, defaults calendarBusiness.WorkingHours, except *dgraphStruct.DgraphEvent) ([]Person, *time.Location, *Ranked, error) {
	// Only those the asker may see when they're busy count (the calendar's
	// one rule, as for Find a time): the rest are named private, unread.
	ids, private, err := peopleSeenBy(ctx, askerUUID, ids)
	if err != nil {
		return nil, nil, nil, errors.New("couldn't read calendars")
	}
	uuids := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		uuids[i] = uuid.MustParse(id)
	}
	hours, err := hoursOf(ctx, uuids)
	if err != nil {
		return nil, nil, nil, errors.New("couldn't read working hours")
	}
	// Names are for the reasons, which name only the others: none read for
	// the asker alone (a plan).
	names := map[string]string{}
	if len(ids) > 1 {
		if found, err := peopleOf(ctx, ids); err == nil {
			for _, u := range found {
				if u != nil {
					names[u.Uuid] = u.DisplayName()
				}
			}
		}
	}

	// Everyone's busy times at once, eight reads at a time (twenty people in
	// one wait, not twenty).
	busy := make([]calendarBusiness.Busy, len(ids))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for i, id := range ids {
		g.Go(func() error {
			b, err := busyFor(gctx, id, from, to, calendarBusiness.BusyOptions{Except: except})
			busy[i] = b
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, nil, errors.New("couldn't read calendars")
	}
	res := &Ranked{Private: private}
	people := make([]Person, len(ids))
	zone := time.UTC
	// The default hours where the request is, for a NoZone person: those the
	// caller handed, else in the zone of the hours asked when it loads
	// (LoadLocation reads "" as UTC).
	noZone := defaults
	if _, err := noZone.Check(); err != nil {
		where := "UTC"
		if loc, err := time.LoadLocation(asked.Hours.TZ); err == nil {
			where = loc.String()
		}
		noZone = weekHours.Default(where)
	}
	for i, id := range ids {
		b := busy[i]
		if b.GoogleUnread {
			res.Unread = append(res.Unread, id)
		}
		p := Person{ID: id, Name: names[id], Busy: b.Intervals}
		if p.Name == "" {
			p.Name = "Someone"
		}
		if h, ok := hours[uuids[i]]; ok {
			h := h
			if h.NoZone() {
				h.Hours = noZone
			}
			p.Hours = &h.Hours
			if i == 0 {
				res.AskerHours = h
			}
		} else if i == 0 {
			// The asker's hours as the request sends them, until they keep their own.
			res.AskerHours = calendarBusiness.SearchedHours{Source: calendarBusiness.HoursNone}
			if _, err := asked.Hours.Check(); err == nil {
				h := asked
				p.Hours = &h.Hours
				res.AskerHours = asked
			}
		}
		if i == 0 && p.Hours != nil {
			if loc, err := time.LoadLocation(p.Hours.TZ); err == nil {
				zone = loc
			}
		}
		people[i] = p
	}
	return people, zone, res, nil
}

// PeopleOverCap is the engine's refusal for a search of n people, or nil
// when they fit. Suggestions asks it with the asker counted; the
// assistant's calendar_find_time asks it of the names it was given, before
// it reads any of them.
func PeopleOverCap(n int) error {
	if n > MaxPeople {
		return refused(fmt.Sprintf("Find a time for up to %d people.", MaxPeople))
	}
	return nil
}

// SearchedRange is the range the engine searches when asked for from to to
// at now: from raised to now, and to trimmed to the engine's limit after
// from. Suggestions searches it, and the assistant reads it out when no
// time fits. A range that ends before it starts is left so; Suggestions
// refuses it.
func SearchedRange(from, to, now time.Time) (time.Time, time.Time) {
	if from.Before(now) {
		from = now
	}
	if to.Sub(from) > maxRange {
		to = from.Add(maxRange)
	}
	return from, to
}

// refused is a request answered with words for the person.
func refused(msg string) error { return &Refusal{msg} }

// Refusal is a request for times that can't be answered as asked.
type Refusal struct{ Msg string }

func (r *Refusal) Error() string { return r.Msg }
