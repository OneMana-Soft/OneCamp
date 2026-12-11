package business

// AI scheduling — Wave 3, Requirement 4. "Find a time that works for these
// people."
//
// ProposeSchedule resolves the named participants, reads each one's FREE/BUSY
// windows from the existing calendar model (no parallel store), and computes
// candidate meeting slots deterministically — business hours, weekdays, and
// the free/busy intersection. The slot math is intentionally deterministic
// rather than an LLM guess: scheduling must be correct, and a calendar
// intersection is exactly computable. The feature is gated by and surfaced
// through the AI assistant (it respects AI enablement) and reuses the AI
// service as its on/off chokepoint.
//
// ConfirmSchedule creates the chosen event AS the requester through the same
// business.CreateEvent path the calendar UI uses, so permissions, Google sync,
// and the data model are identical to a hand-created event.
//
// Privacy: only free/busy intervals (start/end) are read for other
// participants — never event titles/descriptions — and the response exposes
// only aggregate availability per slot, so scheduling never leaks what someone
// else's meetings are about.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/AI"
	calendarAdapter "github.com/akashc777/OneCamp/adapter/Calendar"
	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

const (
	scheduleSlotStepMins    = 30
	scheduleMaxCandidates   = 6
	scheduleMaxParticipants = 20
	scheduleDefaultDuration = 30
	scheduleMaxDuration     = 480
	scheduleDefaultWindow   = 7
	scheduleMaxWindow       = 30
)

// busyInterval is a single occupied [start,end) window (UTC). Pure value type.
type busyInterval struct {
	start time.Time
	end   time.Time
}

func overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(bEnd) && bStart.Before(aEnd)
}

// readBusy is the calendar's one busy engine (business/Calendar.ReadBusy):
// OneCamp events and Google calendars, the same answer Find a time and
// booking pages give. moveTimes is the Availability Engine's answer for a
// meeting being moved. Seams for tests.
var (
	readBusy     = calendarBusiness.ReadBusy
	peopleSeenBy = calendarBusiness.PeopleSeenBy
	moveTimes    = availabilityBusiness.Moving
)

// gatherFreeBusy reads each user's busy windows in [from,to) through the
// calendar's engine, keeping only start and end, never an event's content.
// It read OneCamp events alone, never Google, and took a calendar it couldn't
// read for a free one. Now someone whose calendar can't be read, wholly or in
// part, is in unread: their time is unknown, and no slot counts them free.
// except, when set, is an event being moved, which is no clash with itself.
// Only those whose busy times asker (the person asking) may see are read: the
// calendar's one rule (PeopleSeenBy: the workspace's policy, then whether
// they are a member now), the one Find a time asks. The rest are not counted
// at all, as Find a time counts them: counted is who the slots count, and
// when the rule can't be read nobody's time counts as free. ProposeSchedule
// reads through it; the reschedule offer asks the Availability Engine
// (rescheduleSlots).
func gatherFreeBusy(ctx context.Context, asker string, userIDs []string, from, to time.Time, except *dgraphStruct.DgraphEvent) (map[string][]busyInterval, map[string]bool, []string) {
	busyByUser := make(map[string][]busyInterval, len(userIDs))
	unread := map[string]bool{}
	seen, _, err := peopleSeenBy(ctx, asker, userIDs)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AI/gatherFreeBusy: whose busy times show couldn't be read: %v", err)
		for _, uid := range userIDs {
			unread[uid] = true
		}
		return busyByUser, unread, userIDs
	}
	for _, uid := range seen {
		b, err := readBusy(ctx, uid, from, to, calendarBusiness.BusyOptions{Except: except})
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/AI/gatherFreeBusy: a calendar couldn't be read: %v", err)
			unread[uid] = true
			continue
		}
		if b.GoogleUnread {
			unread[uid] = true
		}
		intervals := make([]busyInterval, 0, len(b.Intervals))
		for _, iv := range b.Intervals {
			intervals = append(intervals, busyInterval{start: iv.Start.UTC(), end: iv.End.UTC()})
		}
		busyByUser[uid] = intervals
	}
	return busyByUser, unread, seen
}

// scheduleZone is the zone business hours are read in: the request's IANA
// zone, else the one the assistant was told, else the request's fixed offset.
// An offset is wrong on the far side of a daylight-saving change, so it is
// only for an app that sends nothing better.
func scheduleZone(ctx context.Context, timezone string, utcOffsetMins int) *time.Location {
	if loc, ok := helpers.FirstLocation(timezone, ai.GetLocalization(ctx)["timezone"]); ok {
		return loc
	}
	return time.FixedZone("", utcOffsetMins*60)
}

// scheduleBusinessHours is a request's business hours, the hour its day
// starts and the hour it ends (exclusive), and where they came from: the
// default hours (weekHours.DefaultStartHour, DefaultEndHour) for a request
// that gives none (both 0, HoursNotGiven); else each its default when out of
// range, the end too when it isn't after the start, and both when the start
// is still not before the end (HoursAskedInvalid), so the hours searched are
// never empty or unbounded; else the pair as given (HoursAsked; a start of 0
// with a real end is midnight). Pure.
func scheduleBusinessHours(start, end int) (int, int, calendarBusiness.HoursSource) {
	if start == 0 && end == 0 {
		return weekHours.DefaultStartHour, weekHours.DefaultEndHour, calendarBusiness.HoursNotGiven
	}
	from := calendarBusiness.HoursAsked
	if start < 0 || start > 23 {
		start, from = weekHours.DefaultStartHour, calendarBusiness.HoursAskedInvalid
	}
	if end <= start || end > 24 {
		end, from = weekHours.DefaultEndHour, calendarBusiness.HoursAskedInvalid
	}
	if start >= end {
		start, end, from = weekHours.DefaultStartHour, weekHours.DefaultEndHour, calendarBusiness.HoursAskedInvalid
	}
	return start, end, from
}

// hoursUsedNote says which hours were searched for the asker when they
// aren't ones the asker chose, from the engine's account of them alone
// (searched: the hours and where they came from), read where the asker is
// (hoursOnADay): in the request's zone (loc), except the default hours in
// place of saved hours that can't be used, which are the asker's saved
// zone's (KeptHoursOf, searched.Hours.TZ), read there and named, unless
// they are defaults, the default hours where the request is (askedHours(loc,
// 0, 0), as handed to the engine): the saved zone's when it is the
// request's, or those the engine searched when the saved zone can't be
// loaded here (SearchedHours.NoZone), read in loc as "your time zone";
// else "". Pure.
func hoursUsedNote(searched calendarBusiness.SearchedHours, defaults calendarBusiness.WorkingHours, loc *time.Location, now time.Time) string {
	var why string
	where := "in your time zone"
	switch searched.Source {
	case calendarBusiness.HoursNotGiven:
		why = "No working hours were given"
	case calendarBusiness.HoursAskedInvalid:
		why = "The working hours given weren't valid"
	case calendarBusiness.HoursKeptInvalid:
		why = "Your saved working hours weren't valid"
		if saved, err := searched.Hours.Check(); err == nil && !reflect.DeepEqual(searched.Hours, defaults) {
			loc, where = saved, fmt.Sprintf("in your saved time zone (%s)", saved)
		}
	default:
		return ""
	}
	start, end, ok := hoursOnADay(searched.Hours, loc, now)
	if !ok {
		return why + "."
	}
	return fmt.Sprintf("%s, so I looked between %s and %s, Monday to Friday, %s.", why, start, end, where)
}

// hoursOnADay is the first stretch of time h covers on one day, the first
// from now's that it covers any of within a week, as loc's clock shows its
// start and its end ("24:00" for a stretch to that day's end): h read where
// the asker is, whatever zone it is written in (askedHours writes a fixed
// offset's hours in UTC, a day's hours split at midnight there). ok is false
// when h covers no time that week. Pure.
func hoursOnADay(h calendarBusiness.WorkingHours, loc *time.Location, now time.Time) (string, string, bool) {
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	for i := 0; i < 7; i++ {
		from, to := today.AddDate(0, 0, i), today.AddDate(0, 0, i+1)
		stretches := weekHours.Windows(h, from, to)
		if len(stretches) == 0 {
			continue
		}
		start, end := stretches[0].Start, stretches[0].End
		for _, s := range stretches[1:] {
			if !s.Start.Equal(end) {
				break
			}
			end = s.End
		}
		shut := end.In(loc).Format("15:04")
		if end.Equal(to) {
			shut = "24:00"
		}
		return start.In(loc).Format("15:04"), shut, true
	}
	return "", "", false
}

// askedHours is a reschedule request's business hours as the engine reads a
// person's own: Monday to Friday, bhStart to bhEnd (scheduleBusinessHours),
// in loc (scheduleZone) by its name; or, when loc is a fixed UTC offset (no
// zone name carries one), the same hours written in UTC, a day's hours that
// cross midnight there split across the two days. The engine asks them for
// the asker until the asker keeps hours of their own. Pure.
func askedHours(loc *time.Location, bhStart, bhEnd int) calendarBusiness.WorkingHours {
	bhStart, bhEnd, _ = scheduleBusinessHours(bhStart, bhEnd)
	clock := func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }
	if name := loc.String(); name != "" {
		return weekHours.Weekdays(name, bhStart, bhEnd)
	}
	// Minutes after Sunday 00:00 UTC, around the week.
	const day, week = 24 * 60, 7 * 24 * 60
	_, off := time.Unix(0, 0).In(loc).Zone()
	shift := ((-off/60)%week + week) % week
	spans := map[string][]calendarBusiness.Span{}
	for d := 1; d <= 5; d++ {
		at, left := (d*day+bhStart*60+shift)%week, (bhEnd-bhStart)*60
		for left > 0 {
			key, from := strconv.Itoa(at/day), at%day
			n := min(left, day-from)
			spans[key] = append(spans[key], calendarBusiness.Span{Start: clock(from), End: clock(from + n)})
			at, left = (at+n)%week, left-n
		}
	}
	return calendarBusiness.WorkingHours{Week: spans, TZ: "UTC"}
}

// unreadNote says whose calendars couldn't be read, by the names the answer
// shows ("You" for the asker). Pure.
func unreadNote(names []string) string {
	var out []string
	for _, n := range names {
		if n == "You" {
			out = append(out, "Couldn't read your calendar, so no time counts as free for you.")
			continue
		}
		if n = strings.TrimSpace(n); n == "" {
			n = "Someone"
		}
		out = append(out, fmt.Sprintf("Couldn't read %s's calendar, so no time counts as free for %s.", n, n))
	}
	return strings.Join(out, " ")
}

// uncountedNote says the slots leave out someone whose busy times the asker
// may not see (counted is fewer than people), naming nobody. Pure.
func uncountedNote(counted, people []string) string {
	if len(counted) < len(people) {
		return "These times count only the calendars you may see."
	}
	return ""
}

// joinNotes joins the sentences an answer's note carries.
func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, " ")
}

// ProposeSchedule produces candidate meeting times for the requester plus the
// named participants. Best-effort and permission-safe; never errors on a
// participant whose calendar can't be read: the note names them, and no slot
// counts them free.
func ProposeSchedule(ctx context.Context, userInfo *userModels.UserInfo, req adapter.ScheduleProposeRequest) (*adapter.ScheduleProposeResponse, error) {
	resp := &adapter.ScheduleProposeResponse{
		Enabled:      false,
		Candidates:   []adapter.ScheduleCandidate{},
		Participants: []adapter.ScheduleParticipant{},
		Unresolved:   []string{},
	}

	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return resp, nil // AI off → caller hides the surface
	}
	resp.Enabled = true

	duration := req.DurationMins
	if duration <= 0 || duration > scheduleMaxDuration {
		duration = scheduleDefaultDuration
	}
	windowDays := req.WindowDays
	if windowDays <= 0 || windowDays > scheduleMaxWindow {
		windowDays = scheduleDefaultWindow
	}
	resp.DurationMins = duration

	// Resolve invitees. The requester is always included so the result is a
	// time that works for them too.
	requesterUUID := userInfo.UserDgraphInfo.Uuid
	userIDs := []string{requesterUUID}
	seen := map[string]bool{requesterUUID: true}
	resp.Participants = append(resp.Participants, adapter.ScheduleParticipant{UUID: requesterUUID, Name: "You"})

	for _, ref := range req.Participants {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if len(userIDs) >= scheduleMaxParticipants {
			break
		}
		u, err := resolveAssigneeRef(ctx, requesterUUID, ref, false)
		if err != nil || u == nil {
			resp.Unresolved = append(resp.Unresolved, ref)
			continue
		}
		if seen[u.Uuid] {
			continue
		}
		seen[u.Uuid] = true
		userIDs = append(userIDs, u.Uuid)
		name := strings.TrimSpace(u.UserName)
		if name == "" {
			name = strings.TrimSpace(u.UserFullName)
		}
		resp.Participants = append(resp.Participants, adapter.ScheduleParticipant{UUID: u.Uuid, Name: name})
	}

	proposeSlots(ctx, resp, requesterUUID, userIDs, time.Now().UTC(), windowDays, duration, scheduleZone(ctx, req.Timezone, req.UTCOffsetMins), req.BusinessStart, req.BusinessEnd)
	return resp, nil
}

// proposeSlots fills an answer's candidates and note for the people in
// resp.Participants (userIDs, in the same order), from the busy times over the
// next windowDays of those asker (the person asking) may see. bhStart and
// bhEnd are the request's hours as given (0 and 0 when it gave none):
// proposeSlots makes them the hours it searches with scheduleBusinessHours,
// its one call for this flow, as rescheduleSlots does.
func proposeSlots(ctx context.Context, resp *adapter.ScheduleProposeResponse, asker string, userIDs []string, now time.Time, windowDays, duration int, loc *time.Location, bhStart, bhEnd int) {
	busyByUser, unread, counted := gatherFreeBusy(ctx, asker, userIDs, now, now.AddDate(0, 0, windowDays), nil)

	usedStart, usedEnd, _ := scheduleBusinessHours(bhStart, bhEnd)
	resp.Candidates = computeCandidateSlots(now, windowDays, duration, loc, usedStart, usedEnd, scheduleMaxCandidates, busyByUser, unread, counted)
	noSlots := ""
	if len(resp.Candidates) == 0 {
		noSlots = fmt.Sprintf("No open slots in the next %d days during business hours. Try a longer window or a shorter meeting.", windowDays)
	}
	var unreadNames []string
	for _, p := range resp.Participants {
		if unread[p.UUID] {
			unreadNames = append(unreadNames, p.Name)
		}
	}
	resp.Note = joinNotes(noSlots, unreadNote(unreadNames), uncountedNote(counted, userIDs))
}

// computeCandidateSlots is the pure scheduling core: it walks the search window
// in fixed steps, keeps slots that fall on a weekday within business hours on
// loc's wall clock, scores each by how many invitees are free, and returns the
// best (all-free first, then most-free, then earliest). UTC in, UTC out. Someone
// in unknown (a calendar that couldn't be read) is never counted free.
// Deterministic + unit tested.
func computeCandidateSlots(now time.Time, windowDays, durationMins int, loc *time.Location, bhStart, bhEnd, maxCandidates int, busyByUser map[string][]busyInterval, unknown map[string]bool, userIDs []string) []adapter.ScheduleCandidate {
	out := []adapter.ScheduleCandidate{}
	if len(userIDs) == 0 {
		return out
	}
	now = now.UTC()
	step := time.Duration(scheduleSlotStepMins) * time.Minute
	dur := time.Duration(durationMins) * time.Minute

	// Earliest start = next step boundary at/after now.
	start := now.Truncate(step)
	if start.Before(now) {
		start = start.Add(step)
	}
	horizon := now.AddDate(0, 0, windowDays)
	if loc == nil {
		loc = time.UTC
	}

	for t := start; !t.After(horizon); t = t.Add(step) {
		slotEnd := t.Add(dur)
		if slotEnd.After(horizon) {
			break
		}
		// The wall clock in the asker's zone, for the business-hours and
		// weekday gate: the zone's rules, so a daylight-saving change moves
		// nothing.
		local := t.In(loc)
		if wd := local.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		// Whole slot must sit within local business hours on the start day.
		// Since bhEnd <= 24, start+duration <= bhEnd*60 also forbids crossing
		// local midnight, so no day-boundary special-casing is needed.
		startMin := local.Hour()*60 + local.Minute()
		if startMin < bhStart*60 || startMin+durationMins > bhEnd*60 {
			continue
		}

		freeCount := 0
		for _, uid := range userIDs {
			if unknown[uid] {
				continue
			}
			busy := false
			for _, iv := range busyByUser[uid] {
				if overlaps(t, slotEnd, iv.start, iv.end) {
					busy = true
					break
				}
			}
			if !busy {
				freeCount++
			}
		}
		out = append(out, adapter.ScheduleCandidate{
			Start:     t.Format(time.RFC3339),
			End:       slotEnd.Format(time.RFC3339),
			AllFree:   freeCount == len(userIDs),
			FreeCount: freeCount,
			Total:     len(userIDs),
		})
	}

	// Rank: all-free first, then most invitees free, then earliest.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AllFree != out[j].AllFree {
			return out[i].AllFree
		}
		if out[i].FreeCount != out[j].FreeCount {
			return out[i].FreeCount > out[j].FreeCount
		}
		return out[i].Start < out[j].Start
	})
	if len(out) > maxCandidates {
		out = out[:maxCandidates]
	}
	return out
}

// ConfirmSchedule creates the chosen meeting AS the requester through the
// normal calendar create path (permissions, Google sync, and data model are
// identical to a hand-created event).
func ConfirmSchedule(ctx context.Context, userInfo *userModels.UserInfo, req adapter.ScheduleConfirmRequest) (*adapter.ScheduleConfirmResponse, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, fmt.Errorf("title is required")
	}
	st, err := time.Parse(time.RFC3339, strings.TrimSpace(req.Start))
	if err != nil {
		return nil, fmt.Errorf("invalid start time (expected RFC3339)")
	}
	et, err := time.Parse(time.RFC3339, strings.TrimSpace(req.End))
	if err != nil {
		return nil, fmt.Errorf("invalid end time (expected RFC3339)")
	}
	if !et.After(st) {
		return nil, fmt.Errorf("end must be after start")
	}

	input := calendarAdapter.CreateOrUpdateEventInput{
		Title:                title,
		Description:          strings.TrimSpace(req.Description),
		StartTime:            st.Format(time.RFC3339),
		EndTime:              et.Format(time.RFC3339),
		Participants:         req.ParticipantUUIDs,
		SyncToGoogleCalendar: req.SyncToGoogle,
	}
	out, cerr := calendarBusiness.CreateEvent(ctx, userInfo, input)
	if cerr != nil || out == nil {
		return nil, fmt.Errorf("failed to create the event")
	}
	return &adapter.ScheduleConfirmResponse{
		EventUUID: out.EventUuid,
		Title:     out.Title,
		Start:     req.Start,
		End:       req.End,
	}, nil
}

// RescheduleOptions reports who currently has a conflict at an event's time and
// proposes alternative slots that work across its participants. Read-only.
// Visible to the event's creator or a participant; only the creator may apply
// (ConfirmReschedule enforces that). The slots and "Currently" are one read
// of the Availability Engine (rescheduleSlots): each person's own hours and
// zone, the event itself left out so its own slot isn't a conflict. The
// request's business hours in its zone (Monday to Friday) stand for the
// asker's own until the asker keeps some (the engine's rule); everyone else is
// in their own.
func RescheduleOptions(ctx context.Context, userInfo *userModels.UserInfo, req adapter.ScheduleRescheduleRequest) (*adapter.ScheduleRescheduleResponse, error) {
	resp := &adapter.ScheduleRescheduleResponse{
		Enabled:      false,
		EventUUID:    strings.TrimSpace(req.EventUUID),
		Participants: []adapter.ScheduleParticipant{},
		Conflicts:    []string{},
		Candidates:   []adapter.ScheduleCandidate{},
	}
	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return resp, nil
	}
	resp.Enabled = true

	eventUUID := strings.TrimSpace(req.EventUUID)
	if eventUUID == "" {
		return nil, fmt.Errorf("event_uuid is required")
	}
	event, err := calendarEventFor(ctx, userInfo, eventUUID)
	if err != nil || event.StartTime == nil || event.EndTime == nil {
		return nil, fmt.Errorf("event not found")
	}

	// Authorization: only people in the meeting can see its reschedule options.
	me := userInfo.UserDgraphInfo.Uuid
	isCreator := event.CreatedBy != nil && event.CreatedBy.Uuid == me
	allowed := isCreator
	for _, p := range event.Participants {
		if p != nil && p.Uuid == me {
			allowed = true
		}
	}
	if !allowed {
		return nil, fmt.Errorf("you are not on this event")
	}

	curStart := event.StartTime.UTC()
	curEnd := event.EndTime.UTC()
	duration := int(curEnd.Sub(curStart).Minutes())
	if duration <= 0 || duration > scheduleMaxDuration {
		duration = scheduleDefaultDuration
	}
	resp.Title = strings.TrimSpace(event.Title)
	resp.CurrentStart = curStart.Format(time.RFC3339)
	resp.CurrentEnd = curEnd.Format(time.RFC3339)
	resp.DurationMins = duration

	windowDays := req.WindowDays
	if windowDays <= 0 || windowDays > scheduleMaxWindow {
		windowDays = scheduleDefaultWindow
	}

	rescheduleSlots(ctx, resp, me, event, time.Now().UTC(), windowDays, duration, scheduleZone(ctx, req.Timezone, req.UTCOffsetMins), req.BusinessStart, req.BusinessEnd)
	return resp, nil
}

// rescheduleSlots fills a reschedule answer's participants, the conflicts at
// the event's current time, its candidates and its note from one read of the
// Availability Engine (availabilityBusiness.Moving): each person in their own
// hours and zone, only those me (the person asking) may see counted (the
// calendar's PeopleSeenBy rule), the event itself left out of everyone's busy
// times, over the next windowDays as far as the engine searches (14 days),
// the request's business hours in loc (askedHours) standing for the asker's
// until they keep their own; when the hours searched for the asker aren't
// ones they chose, the note says which, from the engine's own account of
// them (hoursUsedNote). Someone whose Google calendar couldn't be read
// is named and never counted free; someone kept private isn't counted at all.
// A meeting of more people than the engine compares, or an engine that
// couldn't read the calendars, gets no times and plain words, naming no one.
func rescheduleSlots(ctx context.Context, resp *adapter.ScheduleRescheduleResponse, me string, event *dgraphStruct.DgraphEvent, now time.Time, windowDays, duration int, loc *time.Location, bhStart, bhEnd int) {
	// Build the invitee set (creator + participants) and a name lookup.
	userIDs := make([]string, 0, len(event.Participants)+1)
	nameByID := map[string]string{}
	addUser := func(uuid, name string) {
		if uuid == "" {
			return
		}
		if _, ok := nameByID[uuid]; ok {
			return
		}
		display := strings.TrimSpace(name)
		nameByID[uuid] = display
		userIDs = append(userIDs, uuid)
		label := display
		if uuid == me {
			label = "You"
		}
		resp.Participants = append(resp.Participants, adapter.ScheduleParticipant{UUID: uuid, Name: label})
	}
	if event.CreatedBy != nil {
		addUser(event.CreatedBy.Uuid, displayName(event.CreatedBy.UserName, event.CreatedBy.UserFullName))
	}
	for _, p := range event.Participants {
		if p != nil {
			addUser(p.Uuid, displayName(p.UserName, p.UserFullName))
		}
	}

	// The engine's cap, asked before anything is read (as calendar_find_time
	// asks it), in words for a meeting the person can't make smaller here.
	if availabilityBusiness.PeopleOverCap(len(userIDs)) != nil {
		resp.Note = fmt.Sprintf("This meeting has more than %d people, so I can't find a time that suits everyone.", availabilityBusiness.MaxPeople)
		return
	}
	from, to := availabilityBusiness.SearchedRange(now, now.AddDate(0, 0, windowDays), now)
	days := int(to.Sub(from) / (24 * time.Hour))
	usedStart, usedEnd, given := scheduleBusinessHours(bhStart, bhEnd)
	// The default hours where the request is, for an asker whose saved zone
	// can't be loaded here (FindTimeInput.DefaultHours), and the words for them.
	defaults := askedHours(loc, 0, 0)
	// The engine asks about meetings of its shortest length or more; a
	// shorter meeting fits wherever that does.
	move, err := moveTimes(ctx, me, calendarBusiness.FindTimeInput{
		Participants:    userIDs,
		DurationMinutes: max(duration, availabilityBusiness.MinMeetingMinutes),
		From:            from,
		To:              to,
		Hours:           askedHours(loc, usedStart, usedEnd),
		HoursFrom:       given,
		DefaultHours:    defaults,
	}, event, now)
	if err != nil {
		var refusal *availabilityBusiness.Refusal
		if errors.As(err, &refusal) {
			resp.Note = refusal.Msg
			return
		}
		// Nobody's time is known, so no time is offered and nobody is
		// counted or named: whom the asker may see is the engine's answer
		// (PeopleSeenBy), and it didn't give one.
		helpers.LogErrorWithContext(ctx, "business/AI/rescheduleSlots: the calendars couldn't be read: %v", err)
		resp.Note = "I couldn't read the calendars just now, so I can't suggest a time."
		return
	}
	unread := map[string]bool{}
	for _, id := range move.Unread {
		unread[id] = true
	}
	var unreadNames []string
	for _, p := range resp.Participants {
		if unread[p.UUID] {
			unreadNames = append(unreadNames, p.Name)
		}
	}

	// "Currently": who can't make the event's own time, from the same read.
	away := map[string]bool{}
	for _, id := range move.Now.Away {
		away[id] = true
	}
	for _, p := range resp.Participants {
		if away[p.UUID] {
			name := p.Name
			if name == "" {
				name = "Someone"
			}
			resp.Conflicts = append(resp.Conflicts, name)
		}
	}
	resp.ConflictCount = len(resp.Conflicts)

	// The engine's times in its order (everyone free first), each counting
	// only those whose times were read, an unread calendar never free.
	for _, s := range move.Suggestions {
		if len(resp.Candidates) == scheduleMaxCandidates {
			break
		}
		free := 0
		for _, id := range s.Free {
			if !unread[id] {
				free++
			}
		}
		resp.Candidates = append(resp.Candidates, adapter.ScheduleCandidate{
			Start:     s.Start.UTC().Format(time.RFC3339),
			End:       s.Start.Add(time.Duration(duration) * time.Minute).UTC().Format(time.RFC3339),
			AllFree:   free == len(move.Read),
			FreeCount: free,
			Total:     len(move.Read),
		})
	}
	noSlots := ""
	if len(resp.Candidates) == 0 {
		noSlots = fmt.Sprintf("No open slots in the next %d days within everyone's working hours.", days)
	}
	resp.Note = joinNotes(hoursUsedNote(move.AskerHours, defaults, loc, now), noSlots, unreadNote(unreadNames), uncountedNote(move.Read, userIDs))
}

// ConfirmReschedule moves the event to the chosen slot through the normal
// calendar update path (creator-only, enforced by business.UpdateEvent), so
// permissions + Google sync are identical to a hand edit. Title, description,
// and participants are preserved; only the time changes.
func ConfirmReschedule(ctx context.Context, userInfo *userModels.UserInfo, req adapter.ScheduleConfirmRescheduleRequest) (*adapter.ScheduleConfirmResponse, error) {
	eventUUID := strings.TrimSpace(req.EventUUID)
	// One instance of a repeating event moves on its own.
	instance := calendarBusiness.IsInstanceID(eventUUID)
	id, perr := uuid.Parse(eventUUID)
	if perr != nil && !instance {
		return nil, fmt.Errorf("invalid event id")
	}
	st, err := time.Parse(time.RFC3339, strings.TrimSpace(req.Start))
	if err != nil {
		return nil, fmt.Errorf("invalid start time (expected RFC3339)")
	}
	et, err := time.Parse(time.RFC3339, strings.TrimSpace(req.End))
	if err != nil {
		return nil, fmt.Errorf("invalid end time (expected RFC3339)")
	}
	if !et.After(st) {
		return nil, fmt.Errorf("end must be after start")
	}

	event, gerr := calendarEventFor(ctx, userInfo, eventUUID)
	if gerr != nil {
		return nil, gerr
	}

	// Preserve everything but the time. Participant UUIDs from the existing
	// event so the invite list is unchanged.
	var participantUUIDs []string
	for _, p := range event.Participants {
		if p != nil && p.Uuid != "" {
			participantUUIDs = append(participantUUIDs, p.Uuid)
		}
	}
	input := calendarAdapter.CreateOrUpdateEventInput{
		Title:                strings.TrimSpace(event.Title),
		Description:          strings.TrimSpace(event.Description),
		StartTime:            st.Format(time.RFC3339),
		EndTime:              et.Format(time.RFC3339),
		Participants:         participantUUIDs,
		SyncToGoogleCalendar: req.SyncToGoogle,
	}
	update := func() error { return calendarBusiness.UpdateEvent(ctx, id, input, userInfo) }
	if instance {
		update = func() error { return calendarBusiness.UpdateEventInstance(ctx, eventUUID, input, userInfo) }
	}
	if uerr := update(); uerr != nil {
		// UpdateEvent returns a friendly "only the creator can edit" error.
		return nil, uerr
	}
	return &adapter.ScheduleConfirmResponse{
		EventUUID: eventUUID,
		Title:     strings.TrimSpace(event.Title),
		Start:     req.Start,
		End:       req.End,
	}, nil
}

// displayName is the one name rule (helpers.PersonDisplayName) for a person
// whose address isn't at hand: display name, else full name.
func displayName(userName, fullName string) string {
	return helpers.PersonDisplayName(userName, fullName, "")
}
