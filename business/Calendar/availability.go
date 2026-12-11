package Calendar

// Availability: when people are busy, and the times that work. One engine for
// two things:
//
//   - Find a time: the first slots a group of teammates is free, inside
//     working hours, the way Google Calendar suggests times.
//   - Booking pages: the slots an outsider may book with someone, Calendly's
//     way, with buffers around meetings and a minimum notice.
//
// Busy is every OneCamp event a person created or was invited to, plus their
// Google calendars when connected (busy.go). Only start and end leave this
// file: never a title.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	"github.com/google/uuid"
)

// Interval is a stretch of time, start inclusive, end exclusive
// (weekHours.Interval). The calendar's own type, not an alias, so the
// unkeyed literals its tests write stay its own to vet.
type Interval weekHours.Interval

// The week of hours this engine reads is business/WeekHours's: these names
// stay the calendar's, so its callers read as they did, and a refusal Check
// gives is an AvailabilityError, which the controllers answer with its words.
type (
	// WorkingHours is when someone takes meetings, in their time zone
	// (weekHours.Hours): these weekdays between two wall-clock times, or,
	// with Week, each weekday's own ranges. Booking pages keep the first shape.
	WorkingHours = weekHours.Hours
	// Span is a stretch of a day, between two wall-clock times.
	Span = weekHours.Span
	// AvailabilityError is a request that can't be answered as asked; its
	// text is written for the person.
	AvailabilityError = weekHours.Refused
)

// Windows is the working time between from and to (weekHours.Windows). Pure.
func Windows(hours WorkingHours, from, to time.Time) []Interval {
	ws := weekHours.Windows(hours, from, to)
	if ws == nil {
		return nil
	}
	out := make([]Interval, len(ws))
	for i, w := range ws {
		out[i] = Interval(w)
	}
	return out
}

// MergeBusy sorts intervals and joins any that touch or overlap. Pure.
func MergeBusy(in []Interval) []Interval {
	busy := make([]Interval, 0, len(in))
	for _, b := range in {
		if b.End.After(b.Start) {
			busy = append(busy, b)
		}
	}
	sort.Slice(busy, func(i, j int) bool { return busy[i].Start.Before(busy[j].Start) })
	out := busy[:0]
	for _, b := range busy {
		if n := len(out); n > 0 && !b.Start.After(out[n-1].End) {
			if b.End.After(out[n-1].End) {
				out[n-1].End = b.End
			}
			continue
		}
		out = append(out, b)
	}
	return out
}

// SlotRules shape the slots FreeSlots offers.
type SlotRules struct {
	Duration time.Duration
	// Step between possible starts; defaults to 30 minutes, or the duration
	// when that is shorter.
	Step time.Duration
	// Buffer is kept free before and after every meeting.
	Buffer time.Duration
	// Earliest is the first moment a slot may start (now plus notice).
	Earliest time.Time
	// PerDay caps the slots offered on one day; 0 is no cap.
	PerDay int
	// Limit caps the slots offered in all; 0 is no cap.
	Limit int
}

// FreeSlots lists the slots between from and to that fall inside working
// hours and clear every busy interval (merged, sorted) by the buffer. Pure.
// Days are walked in the hours' zone, so a slot is always the same wall-clock
// time, across daylight-saving changes too.
func FreeSlots(busy []Interval, from, to time.Time, hours WorkingHours, r SlotRules) []Interval {
	loc, err := hours.Check()
	if err != nil || r.Duration <= 0 {
		return nil
	}
	step := r.Step
	if step <= 0 {
		step = 30 * time.Minute
		if r.Duration < step {
			step = r.Duration
		}
	}
	earliest := from
	if r.Earliest.After(earliest) {
		earliest = r.Earliest
	}

	var out []Interval
	i := 0 // busy is sorted: never look behind the current slot again
	local := from.In(loc)
	for day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc); day.Before(to); day = day.AddDate(0, 0, 1) {
		n := 0
		for _, span := range hours.SpansFor(day) {
			if r.PerDay > 0 && n >= r.PerDay {
				break
			}
			a, b, _ := span.Minutes()
			open := time.Date(day.Year(), day.Month(), day.Day(), a/60, a%60, 0, 0, loc)
			shut := time.Date(day.Year(), day.Month(), day.Day(), b/60, b%60, 0, 0, loc)
			for s := open; !s.Add(r.Duration).After(shut); s = s.Add(step) {
				end := s.Add(r.Duration)
				if s.Before(earliest) {
					continue
				}
				if end.After(to) {
					break
				}
				lo, hi := s.Add(-r.Buffer), end.Add(r.Buffer)
				for i < len(busy) && !busy[i].End.After(lo) {
					i++
				}
				clash := false
				for j := i; j < len(busy) && busy[j].Start.Before(hi); j++ {
					if busy[j].End.After(lo) {
						clash = true
						break
					}
				}
				if clash {
					continue
				}
				out = append(out, Interval{Start: s.UTC(), End: end.UTC()})
				n++
				if r.Limit > 0 && len(out) >= r.Limit {
					return out
				}
				if r.PerDay > 0 && n >= r.PerDay {
					break
				}
			}
		}
	}
	return out
}

// BusyFor is when a person is busy between from and to (ReadBusy), and
// whether a Google calendar of theirs couldn't be read: that time is unknown,
// not free, and every caller says so or keeps nothing of it.
func BusyFor(ctx context.Context, userUUID string, from, to time.Time) (Busy, error) {
	return ReadBusy(ctx, userUUID, from, to, BusyOptions{})
}

// PeopleSeenBy splits people into those whose busy times the asker may see,
// by the calendar's one rule (busySeenOf: the workspace's policy, then each
// person's own choice to keep it to themselves), and those kept private
// from them, each once and in the order asked. A workspace that keeps when
// members are busy to themselves (calendar.freebusy.members off) keeps it from
// everyone else, and someone who is no member now sees no one else's: the
// asker sees only their own, since even a free slot placed by someone's day
// tells the rest of it. Erring to privacy, a calendar shared with the asker
// doesn't count while the policy is off. Everything that tells when someone
// is busy asks this: their busy times, their status and their hours.
func PeopleSeenBy(ctx context.Context, askerUUID string, people []string) (seen, private []string, err error) {
	return peopleSeenBy(ctx, askerUUID, people, false)
}

// PeopleSeenByMember is PeopleSeenBy for an asker the caller already holds as
// a member now: the request's own account says so (notificationBusiness
// ActsAsPerson: not a guest, a connected org's person or a bot), so their
// membership is not read again. Everything else is PeopleSeenBy's rule.
func PeopleSeenByMember(ctx context.Context, askerUUID string, people []string) (seen, private []string, err error) {
	return peopleSeenBy(ctx, askerUUID, people, true)
}

func peopleSeenBy(ctx context.Context, askerUUID string, people []string, member bool) (seen, private []string, err error) {
	// An asker that names no one (uuid.Nil) sees no one else's times.
	asker, _ := uuid.Parse(askerUUID)
	shown, err := stored.busySeen(ctx, asker, people, member)
	if err != nil {
		return nil, nil, err
	}
	done := make(map[string]bool, len(people))
	for _, p := range people {
		if done[p] {
			continue
		}
		done[p] = true
		if p == askerUUID || shown[p] {
			seen = append(seen, p)
		} else {
			private = append(private, p)
		}
	}
	return seen, private, nil
}

// BusySeenBy is when each of people is busy between from and to, as the
// asker may see it (PeopleSeenBy): only those are read, and the rest are
// listed in private, once each.
func BusySeenBy(ctx context.Context, askerUUID string, people []string, from, to time.Time) (map[string]Busy, []string, error) {
	seen, private, err := PeopleSeenBy(ctx, askerUUID, people)
	if err != nil {
		return nil, nil, err
	}
	busy := make(map[string]Busy, len(seen))
	for _, p := range seen {
		b, err := BusyFor(ctx, p, from, to)
		if err != nil {
			return nil, nil, err
		}
		busy[p] = b
	}
	return busy, private, nil
}

// FindTimeInput asks for the first times a group is free.
type FindTimeInput struct {
	Participants    []string     `json:"participants"`
	DurationMinutes int          `json:"duration_minutes"`
	From            time.Time    `json:"from"`
	To              time.Time    `json:"to"`
	Hours           WorkingHours `json:"hours"`
	// HoursFrom is where Hours came from (HoursAsked, HoursAskedInvalid or
	// HoursNotGiven), set by the Go caller that made them; no request body
	// sets it, so a body's hours are HoursAsked.
	HoursFrom HoursSource `json:"-"`
	// DefaultHours is the default hours in the request's own location,
	// Monday to Friday 09:00 to 18:00 there, set by the Go caller that knows
	// that location (a fixed UTC offset, which Hours can only write in UTC);
	// no request body sets it. The Availability Engine searches someone whose
	// saved zone this server can't load (SearchedHours.NoZone) in them, in
	// place of the default hours in Hours' zone.
	DefaultHours WorkingHours `json:"-"`
	// Rooms are rooms the meeting needs: a time one is booked isn't offered.
	Rooms []string `json:"rooms,omitempty"`
}

// HoursSource is where the hours searched for someone came from. The
// Availability Engine says it for the asker (availabilityBusiness.Ranked),
// and it is all "Find a better time" (business/AI) says about those hours.
type HoursSource int

const (
	// HoursAsked is the hours a request gave, used as given: the zero, so
	// a request body's hours are these.
	HoursAsked HoursSource = iota
	// HoursAskedInvalid is the hours a request gave made usable (the
	// default hour for a start or end that can't be used).
	HoursAskedInvalid
	// HoursNotGiven is the default hours for a request that gave none.
	HoursNotGiven
	// HoursKept is the person's own saved hours.
	HoursKept
	// HoursKeptInvalid is the default hours in the person's zone in place
	// of saved hours that can't be used (KeptHoursOf); with no hours when
	// their saved zone is one this server can't load (SearchedHours.NoZone),
	// which the Availability Engine searches in the default hours where the
	// request is.
	HoursKeptInvalid
	// HoursNone is no hours: any time is in hours.
	HoursNone
)

// SearchedHours is the hours searched for someone and where they came from.
type SearchedHours struct {
	Hours  WorkingHours
	Source HoursSource
}

// NoZone is whether these are saved hours in a zone this server can't load:
// HoursKeptInvalid with no hours (KeptHoursOf), no zone to put the default
// hours in.
func (s SearchedHours) NoZone() bool {
	return s.Source == HoursKeptInvalid && s.Hours.TZ == ""
}

// FindTimeResult is the suggested slots and, per person, when they're busy.
// Unread is the people whose Google calendar couldn't be read: the slots
// count only what could be, so they may clash there. Private is the people
// whose busy times the workspace keeps to themselves: the slots don't count
// them at all.
type FindTimeResult struct {
	Slots   []Interval            `json:"slots"`
	Busy    map[string][]Interval `json:"busy"`
	Unread  []string              `json:"unread,omitempty"`
	Private []string              `json:"private,omitempty"`
}

const (
	maxFindTimePeople = 20
	maxFindTimeRange  = 14 * 24 * time.Hour
)

// FindTime suggests up to twelve slots, three a day at most, when the
// requester and everyone listed are free.
func FindTime(ctx context.Context, requesterUUID string, in FindTimeInput, now time.Time) (*FindTimeResult, error) {
	people := []string{requesterUUID}
	seen := map[string]bool{requesterUUID: true}
	for _, p := range in.Participants {
		if _, err := uuid.Parse(p); err != nil {
			return nil, &AvailabilityError{Msg: "One of those people isn't in this workspace."}
		}
		if !seen[p] {
			seen[p] = true
			people = append(people, p)
		}
	}
	if len(people) > maxFindTimePeople {
		return nil, &AvailabilityError{Msg: fmt.Sprintf("Find a time for up to %d people.", maxFindTimePeople)}
	}
	if in.DurationMinutes < 15 || in.DurationMinutes > 8*60 {
		return nil, &AvailabilityError{Msg: "Meetings run from 15 minutes to 8 hours."}
	}
	if _, err := in.Hours.Check(); err != nil {
		return nil, err
	}
	from, to := in.From, in.To
	if from.Before(now) {
		from = now
	}
	if !to.After(from) {
		return nil, &AvailabilityError{Msg: "Pick a range that ends after it starts."}
	}
	if to.Sub(from) > maxFindTimeRange {
		to = from.Add(maxFindTimeRange)
	}

	busy, private, err := BusySeenBy(ctx, requesterUUID, people, from, to)
	if err != nil {
		return nil, errors.New("couldn't read calendars")
	}
	res := &FindTimeResult{Busy: map[string][]Interval{}, Private: private}
	var all []Interval
	for _, p := range people {
		b, read := busy[p]
		if !read {
			continue
		}
		res.Busy[p] = b.Intervals
		all = append(all, b.Intervals...)
		if b.GoogleUnread {
			res.Unread = append(res.Unread, p)
		}
	}
	// Starts on the quarter hour after now, so the first suggestion isn't 10:07.
	earliest := now.Truncate(15 * time.Minute).Add(15 * time.Minute)
	res.Slots = FreeSlots(MergeBusy(all), from, to, in.Hours, SlotRules{
		Duration: time.Duration(in.DurationMinutes) * time.Minute,
		Earliest: earliest,
		PerDay:   3,
		Limit:    12,
	})
	if res.Slots == nil {
		res.Slots = []Interval{}
	}
	return res, nil
}
