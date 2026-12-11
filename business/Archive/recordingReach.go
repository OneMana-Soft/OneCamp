package business

// Settings > Archive restores a recording, and lists it, only for a workspace
// admin its own restore would let bring it back (CODE-REVIEWER-888 N1, MAIN
// 9 Dec 2026): a recording of a channel or a conversation they are in (a
// channel's: its moderators and a workspace admin in it; a group's: anyone in
// it; a direct conversation's: its starter or a workspace admin in it, so an
// admin in it), or of a calendar event's call when they may change the event
// (the calendar's rule for its call's recordings). The restore brought back
// any recording by its key, so an admin outside a direct conversation could
// undo what its starter had deleted, and the list showed them its key. A
// recording out of their reach is answered as a key that names nothing.

import (
	"context"
	"errors"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	recordingDomain "github.com/akashc777/OneCamp/domain/Recording"
	"github.com/akashc777/OneCamp/helpers"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
)

// The reads behind whose the archive's recordings are: production wiring,
// which tests replace.
var (
	recordingKeysHere       = recordingDomain.RecordingKeysHere
	archivedRecordingEvents = recordingDomain.ArchivedRecordingEvents
	mayChangeEvents         = calendarEventsTheyMayChange
)

// archiveAsker is whom the archive's recordings are read for: the request's
// workspace admin, nil for anyone else. Through an API token an admin is only
// a member (helpers.ActsThroughToken), as on every route a token reaches.
func archiveAsker(ctx context.Context) *userModel.UserInfo {
	who, ok := userModel.FromContext(ctx)
	if !ok || who == nil || !who.UserPostgresInfo.IsAdmin || helpers.ActsThroughToken(ctx) {
		return nil
	}
	return who
}

// calendarEventsTheyMayChange is which of the calendar events with these
// uuids who may change, by the calendar's rule for its call's recordings
// (Events.EventsTheyMayChange: CallArtefactKeysToChange's rule, a page in
// two reads): none of them while the calendar is off; an error only for a
// read that failed.
func calendarEventsTheyMayChange(ctx context.Context, who *userModel.UserInfo, events []string) (map[string]bool, error) {
	may, err := calendarBusiness.Events.EventsTheyMayChange(ctx, who, events)
	if errors.Is(err, calendarBusiness.ErrStoreOff) {
		return map[string]bool{}, nil
	}
	return may, err
}

// eventsTheyMayChange is which of events who may change (mayChangeEvents,
// asked once for them all), in events' order, each once.
func eventsTheyMayChange(ctx context.Context, who *userModel.UserInfo, events []string) ([]string, error) {
	asked := make(map[string]bool, len(events))
	distinct := make([]string, 0, len(events))
	for _, ev := range events {
		if !asked[ev] {
			asked[ev] = true
			distinct = append(distinct, ev)
		}
	}
	if len(distinct) == 0 {
		return nil, nil
	}
	changes, err := mayChangeEvents(ctx, who, distinct)
	if err != nil {
		return nil, err
	}
	var may []string
	for _, ev := range distinct {
		if changes[ev] {
			may = append(may, ev)
		}
	}
	return may, nil
}

// recordingsTheyMayRestore is the recordings' Lookup: which of keys name a
// recording the archive keeps that the asker (archiveAsker) may bring back,
// in keys' order. None for anyone but a workspace admin.
func recordingsTheyMayRestore(ctx context.Context, keys []string) ([]string, error) {
	who := archiveAsker(ctx)
	if who == nil {
		return nil, nil
	}
	reached, byEvent, err := recordingKeysHere(ctx, who.UserDgraphInfo.Uid, keys)
	if err != nil {
		return nil, err
	}
	events := make([]string, 0, len(byEvent))
	for _, key := range keys {
		if ev, ok := byEvent[key]; ok {
			events = append(events, ev)
		}
	}
	may, err := eventsTheyMayChange(ctx, who, events)
	if err != nil {
		return nil, err
	}
	changes := make(map[string]bool, len(may))
	for _, ev := range may {
		changes[ev] = true
	}
	allowed := make(map[string]bool, len(reached)+len(byEvent))
	for _, key := range reached {
		allowed[key] = true
	}
	for key, ev := range byEvent {
		allowed[key] = allowed[key] || changes[ev]
	}
	var known []string
	for _, key := range keys {
		if allowed[key] {
			known = append(known, key)
			delete(allowed, key)
		}
	}
	return known, nil
}

// archiveReachOf is what the archive's list of recordings deleted after
// cutoff reaches for the asker (archiveAsker): their channels and
// conversations, and the events of those recordings they may change; nothing
// for anyone but a workspace admin.
func archiveReachOf(ctx context.Context, cutoff string) (recordingDomain.ArchiveReach, error) {
	who := archiveAsker(ctx)
	if who == nil {
		return recordingDomain.ArchiveReach{}, nil
	}
	events, err := archivedRecordingEvents(ctx, cutoff)
	if err != nil {
		return recordingDomain.ArchiveReach{}, err
	}
	may, err := eventsTheyMayChange(ctx, who, events)
	if err != nil {
		return recordingDomain.ArchiveReach{}, err
	}
	return recordingDomain.ArchiveReach{UserUID: who.UserDgraphInfo.Uid, Events: may}, nil
}
