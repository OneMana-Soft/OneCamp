package business

// The assistant's calendar_find_time (calendar gcal-16 C): when the member
// and the teammates they name are free. It runs the Availability engine the
// calendar API's find_time runs (business/CalendarAPI serveFindTime), as the
// member asking, and reads people's names as calendar_create_event does
// (teammatesNamed), so there is one rule for both. It shows free or busy
// only, through the engine's own visibility rules, and writes nothing: an
// event is made by calendar_create_event, once the member confirms it.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	calendarAPIBusiness "github.com/akashc777/OneCamp/business/CalendarAPI"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// suggestTimes is the engine's answer, find_time's own: a seam for tests.
var suggestTimes = availabilityBusiness.Suggestions

// findTimeShown is how many times the assistant reads out, best first.
const findTimeShown = 5

func executeCalendarFindTime(ctx context.Context, action ai.ProposedAction, userUUID string) (string, map[string]string, error) {
	if helpers.GetApiAppID(ctx) != "" {
		return "", nil, ai.ForPeople(http.StatusForbidden, calendarAPIBusiness.NoApps)
	}
	meta := map[string]string{"tool": "calendar_find_time"}
	// The engine's cap bounds the names read: a longer list is refused in
	// its words before any name is read.
	refs := splitPeople(action.Params["participants"])
	var refusal *availabilityBusiness.Refusal
	if errors.As(availabilityBusiness.PeopleOverCap(len(refs)), &refusal) {
		return refusal.Msg, meta, nil
	}
	// 30 minutes only when none is given; one that isn't a whole number
	// ("1 hour") is asked for again, never read as 30.
	duration := 30
	if v := strings.TrimSpace(action.Params["duration_minutes"]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Sprintf("duration_minutes isn't a number of minutes: give a whole number from %d to %d (e.g. 60).",
				availabilityBusiness.MinMeetingMinutes, availabilityBusiness.MaxMeetingMinutes), meta, nil
		}
		duration = n
	}
	ids, names, unknown := teammatesNamed(ctx, userUUID, refs)
	if len(ids) == 0 && len(unknown) > 0 {
		return fmt.Sprintf("I couldn't tell who %s is in this workspace, so I didn't look for a time. Name them by their @handle, then ask again.", quotedNames(unknown)), meta, nil
	}

	now := time.Now()
	from, to := now, time.Time{}
	if v := strings.TrimSpace(action.Params["from"]); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return "from isn't a time I can read: give it in RFC3339 with the user's offset (e.g. 2026-03-25T09:00:00+05:30).", meta, nil
		}
		from = t
	}
	if v := strings.TrimSpace(action.Params["to"]); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return "to isn't a time I can read: give it in RFC3339 with the user's offset (e.g. 2026-03-27T18:00:00+05:30).", meta, nil
		}
		to = t
	} else {
		// The engine trims a range longer than it searches.
		to = from.AddDate(0, 0, max(parseIntDefault(action.Params["days"], 7), 1))
	}

	res, err := suggestTimes(ctx, userUUID, calendarBusiness.FindTimeInput{
		Participants:    ids,
		DurationMinutes: duration,
		From:            from,
		To:              to,
	}, now)
	if errors.As(err, &refusal) {
		return refusal.Msg, meta, nil
	}
	if err != nil || res == nil {
		return "", nil, fmt.Errorf("couldn't read the calendars: %w", err)
	}
	loc, _ := readerZone(ctx)
	searchedFrom, searchedTo := availabilityBusiness.SearchedRange(from, to, now)
	return findTimeAnswer(res, userUUID, ids, names, unknown, searchedFrom, searchedTo, loc), meta, nil
}

// findTimeAnswer reads the engine's ranking out: the best few times in the
// reader's zone, each with who is free, then whom the times don't count;
// when none fits, the range the engine searched (from, to). Pure.
func findTimeAnswer(res *availabilityBusiness.Ranked, userUUID string, ids, names, unknown []string, from, to time.Time, loc *time.Location) string {
	nameOf := map[string]string{userUUID: "you"}
	for i, id := range ids {
		nameOf[id] = names[i]
	}
	who := func(list []string) string {
		out := make([]string, 0, len(list))
		for _, id := range list {
			if n, ok := nameOf[id]; ok {
				out = append(out, n)
			} else {
				out = append(out, "someone")
			}
		}
		return joinNames(out)
	}

	var b strings.Builder
	everyone := who(append([]string{userUUID}, ids...))
	if len(res.Suggestions) == 0 {
		fmt.Fprintf(&b, "No time fits for %s between %s and %s, in everyone's working hours.", everyone,
			from.In(loc).Format("Mon 2 Jan 15:04"), to.In(loc).Format("Mon 2 Jan 15:04"))
	} else {
		fmt.Fprintf(&b, "Times for %s, best first:", everyone)
		for i, s := range res.Suggestions[:min(len(res.Suggestions), findTimeShown)] {
			start, end := s.Start, s.End
			fmt.Fprintf(&b, "\n%d. %s: %s (free: %s)", i+1, eventSpan(&dgraphStruct.DgraphEvent{StartTime: &start, EndTime: &end}, loc), s.Reason, who(s.Free))
		}
	}
	if len(unknown) > 0 {
		fmt.Fprintf(&b, "\nI couldn't tell who %s is, so these times don't count them.", quotedNames(unknown))
	}
	if len(res.Private) > 0 {
		fmt.Fprintf(&b, "\nThese times don't count %s: the workspace keeps their busy times private.", who(res.Private))
	}
	if len(res.Unread) > 0 {
		fmt.Fprintf(&b, "\nThese times may clash with %s's Google Calendar, which couldn't be read.", who(res.Unread))
	}
	if len(res.Suggestions) > 0 {
		b.WriteString("\nSay which one suits and I'll put it on the calendar once you confirm.")
	}
	return b.String()
}

// quotedNames lists refs the model gave, quoted: "\"Zed\" and \"Ana\"".
func quotedNames(refs []string) string {
	q := make([]string, len(refs))
	for i, r := range refs {
		q[i] = fmt.Sprintf("%q", r)
	}
	return joinNames(q)
}
