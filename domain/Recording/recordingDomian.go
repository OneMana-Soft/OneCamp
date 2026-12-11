package domain

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Recording"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	opensearchModels "github.com/akashc777/OneCamp/models/openSearch/GlobalSearch"
)

func CreateOrUpdateDgraphRecording(ctx context.Context, dgraphRecording *dgraphStruct.DgraphRecording) (recordingUid string, err error) {

	dgraphRecording.DType = []string{"Recording"}
	query := fmt.Sprintf(`query {
									  recording as var(func: eq(recording_egress_id, "%+v"))
								  }`, dgraphRecording.EgressId)

	recordingUid, err = dgraphModels.CreateOrUpdateDgraphRecording(ctx, dgraphRecording, query, "")

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateOrUpdateDgraphRecording Failed to create/update recording err: %+v",
			err)
		return
	}
	return

}

// recordingHome is a conversation a recording is filed under, as its delete
// and its restore read it there: the edge from the recording, and the asker's
// standing at its other end (counts, so none is 0).
type recordingHome struct{ edge, standing string }

var (
	channelHome = recordingHome{"recording_channel", `ch_uuid
						ch_is_member: count(ch_members @filter(uid($userUid)))
						ch_is_admin: count(ch_moderators @filter(uid($userUid)))`}
	dmHome = recordingHome{"recording_dm", `dm_grouping_id
						dm_is_member: count(dm_participants @filter(uid($userUid)))`}
)

// recordingStarter is who started a recording, which a direct conversation's
// rule reads (controllers/Recording inChat, UXA4-1: there only its starter or a
// workspace admin changes it): its delete, its restore and a transcript
// correction read it beside the asker's standing. A single uid edge.
const recordingStarter = `recording_started_by { uid }`

// recordingInfoQuery reads a recording by its egress id in one state, state
// being dgraphquery.Live (to delete it) or Deleted (to bring it back) on
// recording_deleted_at: ended, and filed under home, with the asker's standing
// there. A recording that was deleted or archived stayed deletable, and so
// re-stamped, before the delete asked for a live one. The read takes the
// first node it finds, and a stray node an old archive or delete made holds
// the same egress id with no home, so asking for the home keeps it out. The
// ids are query variables, never query text. Pure.
func recordingInfoQuery(home recordingHome, state string) string {
	return `query RecordingInfo($id: string, $userUid: string){
				recordingInfo(func: eq(recording_egress_id, $id)) @filter(` + dgraphquery.Deleted("recording_ended_at") + ` AND ` + state + ` AND has(` + home.edge + `)) {
					recording_egress_id
					recording_obj_key
					` + recordingStarter + `
					` + home.edge + ` {
						` + home.standing + `
					}
				}
			}`
}

// recordingInfoRead reads one recording for its delete or its restore (a seam
// for tests).
var recordingInfoRead = dgraphModels.GetDgraphRecordingInfo

// recordingInfo reads a recording with recordingInfoQuery: ErrNotFound when
// there is none, and a read that failed logged under where.
func recordingInfo(ctx context.Context, where string, home recordingHome, state, egressId, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	rec, err := recordingInfoRead(ctx, recordingInfoQuery(home, state), map[string]string{"$id": egressId, "$userUid": userDgraphUID})
	if err != nil && !errors.Is(err, ErrNotFound) {
		helpers.LogErrorWithContext(ctx, "domain/%s Failed to get recording in dgraph err: %+v", where, err)
	}
	return rec, err
}

// GetDgraphChannelRecordingInfoByEgressId reads a channel's live recording to
// delete it, with the asker's standing in the channel (member, moderator).
func GetDgraphChannelRecordingInfoByEgressId(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	return recordingInfo(ctx, "GetDgraphChannelRecordingInfoByEgressId", channelHome, dgraphquery.Live("recording_deleted_at"), egressId, userDgraphUID)
}

// GetDeletedChannelRecordingInfo reads a channel's deleted recording to bring
// it back, as GetDgraphChannelRecordingInfoByEgressId reads a live one.
func GetDeletedChannelRecordingInfo(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	return recordingInfo(ctx, "GetDeletedChannelRecordingInfo", channelHome, dgraphquery.Deleted("recording_deleted_at"), egressId, userDgraphUID)
}

// GetDgraphDmRecordingInfoByEgressId reads a DM's or a group's live recording
// to delete it, with whether the asker is in the conversation.
func GetDgraphDmRecordingInfoByEgressId(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	return recordingInfo(ctx, "GetDgraphDmRecordingInfoByEgressId", dmHome, dgraphquery.Live("recording_deleted_at"), egressId, userDgraphUID)
}

// GetDeletedDmRecordingInfo reads a DM's or a group's deleted recording to
// bring it back, as GetDgraphDmRecordingInfoByEgressId reads a live one.
func GetDeletedDmRecordingInfo(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	return recordingInfo(ctx, "GetDeletedDmRecordingInfo", dmHome, dgraphquery.Deleted("recording_deleted_at"), egressId, userDgraphUID)
}

// EndRecording writes the end of the recording with this egress id: when it
// ended, its length, size and status. Nothing is written for an egress id no
// recording here has (its webhook was for another server's call).
func EndRecording(ctx context.Context, egressID string, fields map[string]interface{}) error {
	return endRecordings(ctx, []string{egressID}, egressRecording, fields)
}

// EndRunningRecordings writes, in one upsert, the end of each recording these
// egress ids name that is still running: one whose end is stamped already
// keeps it, and nothing is written for an egress id no recording here has.
func EndRunningRecordings(ctx context.Context, egressIDs []string, fields map[string]interface{}) error {
	return endRecordings(ctx, egressIDs, runningRecording, fields)
}

// endRecordings writes fields onto the recordings these egress ids name that
// filter admits, in one upsert (dgraphModels.SetFoundRecordingsFields): one
// text for a webhook's end of one recording and the sweep's of many. The ids
// are query variables, never query text (egressIDVars). Nothing is written
// when there are none.
func endRecordings(ctx context.Context, egressIDs []string, filter string, fields map[string]interface{}) error {
	if len(egressIDs) == 0 {
		return nil
	}
	params, names, variables := egressIDVars(egressIDs)
	query := fmt.Sprintf(`query Recordings(%s) {
		recording as var(func: eq(recording_egress_id, [%s])) @filter(%s)
	}`, params, names, filter)
	return dgraphModels.SetFoundRecordingsFields(ctx, query, variables, "recording", fields)
}

// playFields is what the player needs to know about a recording: when it
// began (which call made it, for the read rule its transcript follows),
// whether it has ended, how long it is, how it ended, and whether it is a
// transcript with no media. Not filtered by ending, so the player can say
// "still recording" rather than "not found".
const playFields = `
						recording_egress_id
						recording_obj_key
						recording_stared_at
						recording_ended_at
						recording_duration
						recording_transcript_only
						recording_status`

// ErrNotFound: no recording matched (any other error means the read failed).
var ErrNotFound = dgraphModels.ErrNotFound

// GetChannelRecordingForPlay answers a channel's recording by egress id for
// the player, with the asker's membership of the channel. A recording that is
// deleted or archived is not found.
func GetChannelRecordingForPlay(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	query := `query RecordingInfo($id: string, $userUid: string){
				recordingInfo(func: eq(recording_egress_id, $id)) @filter(not gt(recording_deleted_at, "1970-01-01T00:00:00Z")) {` + playFields + `
						recording_channel {
							ch_uuid
							ch_is_member: count(ch_members @filter(uid($userUid)))
						}
				}
			}`
	return dgraphModels.GetDgraphRecordingInfo(ctx, query, map[string]string{"$id": egressId, "$userUid": userDgraphUID})
}

// GetDmRecordingForPlay is GetChannelRecordingForPlay for a DM's or a group's
// recording.
func GetDmRecordingForPlay(ctx context.Context, egressId string, userDgraphUID string) (*dgraphStruct.DgraphRecording, error) {
	query := `query RecordingInfo($id: string, $userUid: string){
				recordingInfo(func: eq(recording_egress_id, $id)) @filter(not gt(recording_deleted_at, "1970-01-01T00:00:00Z")) {` + playFields + `
						recording_dm {
							dm_grouping_id
							dm_is_member: count(dm_participants @filter(uid($userUid)))
						}
				}
			}`
	return dgraphModels.GetDgraphRecordingInfo(ctx, query, map[string]string{"$id": egressId, "$userUid": userDgraphUID})
}

// GetEventRecordingForPlay is GetChannelRecordingForPlay for a recording filed
// under a calendar event (recording_event, meet-02): whoever may read the
// event may play it, which the caller decides.
func GetEventRecordingForPlay(ctx context.Context, egressId string) (*dgraphStruct.DgraphRecording, error) {
	return getEventRecording(ctx, egressId, dgraphquery.Live("recording_deleted_at"))
}

// GetDeletedEventRecording is a recording filed under a calendar event that
// was deleted, read as GetEventRecordingForPlay reads a live one, to bring it
// back: whoever may change the event may, which the caller decides.
func GetDeletedEventRecording(ctx context.Context, egressId string) (*dgraphStruct.DgraphRecording, error) {
	return getEventRecording(ctx, egressId, dgraphquery.Deleted("recording_deleted_at"))
}

// GetEventRecordingTranscript is one page of the transcript of a live
// recording filed under a calendar event (meet-02): its lines in the order
// they were said, their count, and the recording's start, which the player
// places them against. It answers in the shape a conversation's recording
// transcript does (GetChannelRecordingTranscript), so the one player reads
// both. Whoever may read the event may read it, which the caller decides.
// The id is a query variable, never query text, and the page is two numbers;
// a page so far on that its offset overflows reads as none.
func GetEventRecordingTranscript(ctx context.Context, egressId string, page helpers.Page) (*dgraphStruct.DgraphRecording, error) {
	if page.Size < 1 || page.Offset() < 0 {
		return nil, ErrNotFound
	}
	query := fmt.Sprintf(`query RecordingTranscript($id: string){
				recordingInfo(func: eq(recording_egress_id, $id)) @filter(%s AND has(recording_event)) {
					recording_egress_id
					recording_stared_at
					recording_ended_at
					recording_transcript_only
					recording_event
					recording_transcript_count: count(recording_transcript)
					recording_transcript (orderasc: transcript_timestamp, first: %d, offset: %d) {
						uid
						transcript_text
						transcript_timestamp
						transcript_offset_ms
						transcript_original_text
						transcript_corrected_at
						transcript_translations
						transcript_corrected_by { user_uuid user_full_name }
						transcript_from {
							user_name
							user_full_name
							user_uuid
							user_profile_object_key
						}
					}
				}
			}`, dgraphquery.Live("recording_deleted_at"), page.Size, page.Offset())
	return dgraphModels.GetDgraphRecordingInfo(ctx, query, map[string]string{"$id": egressId})
}

// getEventRecording reads a recording filed under an event in one state:
// state is dgraphquery.Live or Deleted on recording_deleted_at. The id is a
// query variable, never query text.
func getEventRecording(ctx context.Context, egressId, state string) (*dgraphStruct.DgraphRecording, error) {
	query := `query RecordingInfo($id: string){
				recordingInfo(func: eq(recording_egress_id, $id)) @filter(` + state + ` AND has(recording_event)) {` + playFields + `
						recording_event
				}
			}`
	return dgraphModels.GetDgraphRecordingInfo(ctx, query, map[string]string{"$id": egressId})
}

// GetRecordingEgressIdsOlderThan returns egress IDs of completed recordings older than cutoff.
func GetRecordingEgressIdsOlderThan(ctx context.Context, cutoff time.Time) ([]string, error) {
	cutoffStr := cutoff.Format(time.RFC3339)
	variables := make(map[string]string)
	variables["$cutoff"] = cutoffStr
	// The block is named recordingInfo because that is the key
	// GetDgraphRecordingsList reads; under any other name the list parses as
	// empty and the policy archives nothing. See recordingListName_test.go.
	query := `query Recordings($cutoff: string){
		recordingInfo(func: has(recording_egress_id)) @filter(lt(recording_stared_at, $cutoff) AND gt(recording_ended_at, "1970-01-01T00:00:00Z") AND not gt(recording_deleted_at, "1970-01-01T00:00:00Z")) {
			recording_egress_id
		}
	}`

	recordings, err := dgraphModels.GetDgraphRecordingsList(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetRecordingEgressIdsOlderThan failed: %v", err)
		return nil, err
	}

	var ids []string
	for _, r := range recordings {
		if r.EgressId != "" {
			ids = append(ids, r.EgressId)
		}
	}
	return ids, nil
}

// BulkArchiveRecordings soft-deletes the recordings with these egress ids.
// Their transcript lines leave search with them, settled before this
// answers; a search that fails is logged (counts only) and never fails the
// delete: each page of hits is checked against the graph as well.
func BulkArchiveRecordings(ctx context.Context, egressIds []string) error {
	at := time.Now()
	err := setRecordingsDeletedAt(ctx, egressIds, at)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/BulkArchiveRecordings failed: %v", err)
		return err
	}
	if err := opensearchModels.SyncCascadingDeletionInOpenSearchMulti(ctx, openSearchStruct.TRANSCRIPT_RECORDING_FIELD, egressIds,
		at.Unix(), []string{openSearchStruct.TRANSCRIPT_INDEX}, TranscriptCascade); err != nil {
		helpers.LogErrorWithContext(ctx, "domain/BulkArchiveRecordings: the transcripts of %d recordings are still live in search", len(egressIds))
	}
	return nil
}

// BulkRestoreRecordings clears recording_deleted_at on the recordings with
// these egress ids, and their transcript lines come back to search (what
// their delete marked, nothing else).
func BulkRestoreRecordings(ctx context.Context, egressIds []string) error {
	if err := setRecordingsDeletedAt(ctx, egressIds, time.Time{}); err != nil {
		return err
	}
	if err := opensearchModels.SyncCascadingUnarchiveInOpenSearchMulti(ctx, openSearchStruct.TRANSCRIPT_RECORDING_FIELD, egressIds,
		[]string{openSearchStruct.TRANSCRIPT_INDEX}, TranscriptCascade); err != nil {
		helpers.LogErrorWithContext(ctx, "domain/BulkRestoreRecordings: the transcripts of %d recordings are still deleted in search", len(egressIds))
	}
	return nil
}

// TranscriptCascade marks a transcript entry deleted with its recording, as
// the archive's cascades do, so a restore unmarks only what a delete marked.
const TranscriptCascade = "cascade"

// recordingBatch bounds the egress ids one upsert names.
const recordingBatch = 200

// setRecordingsDeletedAt stamps recording_deleted_at on the recordings with
// these egress ids.
//
// The mutations used to name no node, and a node in a mutation that names none
// is a new one: each archive or restore made a node holding only an egress id
// and the time, once per recording per run, and never touched the recording.
// So an archived recording was never archived, and the purge, finding those
// stray nodes, removed them and never the recordings' files. Now the upsert's
// query finds the recordings (recordingsDeletedAtQuery) and the mutation names
// what it found; an id that finds nothing changes nothing.
func setRecordingsDeletedAt(ctx context.Context, egressIds []string, at time.Time) error {
	for start := 0; start < len(egressIds); start += recordingBatch {
		query, variables := recordingsDeletedAtQuery(egressIds[start:min(start+recordingBatch, len(egressIds))])
		if err := dgraphModels.SetDgraphRecordingsDeletedAt(ctx, query, variables, "recordings", at); err != nil {
			return err
		}
	}
	return nil
}

// recordingsDeletedAtQuery is setRecordingsDeletedAt's upsert query for one
// batch of egress ids, and its variables. It finds every node a list shows
// under those ids: a recording, which has a start time from the moment it
// starts, and a call's transcript-only node, which may have none (the boot
// repair ends one with no start, MarkCallSessionNodeEnded) and which the
// lists show all the same. A stray node an old archive or delete made holds
// only an egress id and a time, with neither, and is never touched. The ids
// are query variables, never query text. Pure.
func recordingsDeletedAtQuery(batch []string) (string, map[string]string) {
	params, names, variables := egressIDVars(batch)
	return fmt.Sprintf(`query Recordings(%s) {
			recordings as var(func: eq(recording_egress_id, [%s])) @filter(has(recording_stared_at) OR eq(recording_transcript_only, true))
		}`, params, names), variables
}

// egressIDVars names egress ids as query variables, $e0, $e1 and on: their
// declarations, for the query's parameters; their names, for a list (as in
// eq(recording_egress_id, [<names>])); and their values. Pure.
func egressIDVars(ids []string) (params, names string, variables map[string]string) {
	decls := make([]string, len(ids))
	list := make([]string, len(ids))
	variables = make(map[string]string, len(ids))
	for i, id := range ids {
		list[i] = "$e" + strconv.Itoa(i)
		decls[i] = list[i] + ": string"
		variables[list[i]] = id
	}
	return strings.Join(decls, ", "), strings.Join(list, ", "), variables
}

// restorableRecording is the filter for a recording the archive keeps, which
// its list, its count and a restore's lookup share, so the list never shows
// what a restore can't bring back: a recording (it has a start time) or a
// call's transcript-only node (which may have none), ended, and filed under a
// channel, a conversation or an event. A stray node an old archive or delete
// made holds only an egress id and a time, and a recording still running has
// no end: neither is listed, and neither is restored.
var restorableRecording = `(has(recording_stared_at) OR eq(recording_transcript_only, true)) AND ` +
	dgraphquery.Deleted("recording_ended_at") +
	` AND (has(recording_channel) OR has(recording_dm) OR has(recording_event))`

// ArchiveReach is whose the archive's recordings are, as its list and its
// restore read them for an asker (CODE-REVIEWER-888 N1): those of the
// channels and conversations they are in now, by the graph's one membership
// rule (dgraphModels.MemberRecordingsBlock, as the recordings list and the
// transcript search's reach), and those of the calendar events in Events,
// which the caller has found they may change. An asker reaches nothing else.
type ArchiveReach struct {
	// UserUID is the asker's graph uid; one that isn't a graph uid reaches
	// no channel or conversation.
	UserUID string
	// Events are the uuids of the events whose calls' recordings they reach.
	Events []string
}

// memberReach is the query block that sets ch_recs and dm_recs to the
// recordings of filter in the channels and conversations of the asker with
// this graph uid (dgraphModels.MemberRecordingsBlock, read as $userUid);
// false for one that isn't a graph uid, who reaches none. Pure.
func memberReach(userUID, filter string) (string, bool) {
	if userUID == "" || !dgraphquery.AllUIDs([]string{userUID}) {
		return "", false
	}
	return dgraphModels.MemberRecordingsBlock("uid($userUid)", filter), true
}

// RecordingKeysHere is which of keys (egress ids, or call session keys) name a
// recording the archive keeps here (restorableRecording), deleted or live,
// that the asker (userUID, their graph uid) is in the channel or the
// conversation of: by the graph's membership rule (MemberRecordingsBlock, as
// the archive's list reads it) and by their standing read on the recording
// (ReaderIsIn, as its own delete and restore read it), both. In keys' order,
// each once. Of the rest, each one filed under a calendar event is in byEvent
// with its event's uuid, for the caller to ask the calendar whether they may
// change it.
func RecordingKeysHere(ctx context.Context, userUID string, keys []string) (reached []string, byEvent map[string]string, err error) {
	if len(keys) == 0 {
		return nil, nil, nil
	}
	query, variables := recordingKeysQuery(userUID, keys)
	recs, err := dgraphModels.GetDgraphRecordingsList(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/RecordingKeysHere failed: %v", err)
		return nil, nil, err
	}
	found := make(map[string]bool, len(recs))
	byEvent = map[string]string{}
	for _, r := range recs {
		if r.ReaderIsIn("") {
			found[r.EgressId] = true
		}
	}
	for _, r := range recs {
		if !found[r.EgressId] && r.Event != "" {
			byEvent[r.EgressId] = r.Event
		}
	}
	for _, key := range keys {
		if found[key] {
			reached = append(reached, key)
			delete(found, key)
		}
	}
	return reached, byEvent, nil
}

// recordingKeysQuery is RecordingKeysHere's read, in one query (a restore
// names at most the archive controller's cap), and its variables: the keys'
// recordings the asker reaches by membership (memberReach) with their
// standing in its channel or conversation, and those filed under an event,
// with it. The keys and the asker are query variables, never query text. Pure.
func recordingKeysQuery(userUID string, keys []string) (string, map[string]string) {
	params, names, variables := egressIDVars(keys)
	reach, homes := `has(recording_event)`, ""
	member, ok := memberReach(userUID, `eq(recording_egress_id, [`+names+`]) AND `+restorableRecording)
	if ok {
		params += ", $userUid: string"
		variables["$userUid"] = userUID
		reach = `uid(ch_recs, dm_recs) OR has(recording_event)`
		homes = channelHome.edge + ` {
						` + channelHome.standing + `
					}
					` + dmHome.edge + ` {
						` + dmHome.standing + `
					}`
	}
	return fmt.Sprintf(`query Recordings(%s) {
			%s
			recordingInfo(func: eq(recording_egress_id, [%s])) @filter(%s AND (%s)) {
				recording_egress_id
				recording_event
				%s
			}
		}`, params, member, names, restorableRecording, reach, homes), variables
}

// ArchivedRecordingEvents are the uuids of the calendar events whose calls'
// recordings were deleted after cutoff and the archive keeps
// (restorableRecording), each once: whose recordings an archive list may
// hold, for the caller to ask the calendar which the asker may change.
func ArchivedRecordingEvents(ctx context.Context, cutoffRFC3339 string) ([]string, error) {
	recs, err := dgraphModels.GetDgraphRecordingsList(ctx, `query Recordings($cutoff: string){
		recordingInfo(func: has(recording_event)) @filter(gt(recording_deleted_at, $cutoff) AND `+restorableRecording+`) {
			recording_event
		}
	}`, map[string]string{"$cutoff": cutoffRFC3339})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/ArchivedRecordingEvents failed: %v", err)
		return nil, err
	}
	seen := make(map[string]bool, len(recs))
	events := make([]string, 0, len(recs))
	for _, r := range recs {
		if r.Event != "" && !seen[r.Event] {
			seen[r.Event] = true
			events = append(events, r.Event)
		}
	}
	return events, nil
}

// CountRecentlyArchivedRecordings is how many recordings deleted after
// cutoff the archive keeps that reach reaches: GetRecentlyArchivedRecordings'
// total, by its read without the page, so the Archive's stats never count a
// recording the asker's own restore wouldn't bring back (MAIN, 9 Dec 2026).
// None for a reach of nothing, unread.
func CountRecentlyArchivedRecordings(ctx context.Context, cutoffRFC3339 string, reach ArchiveReach) (int64, error) {
	query, variables := archivedRecordingsQuery(reach, false)
	if query == "" {
		return 0, nil
	}
	variables["$cutoff"] = cutoffRFC3339
	list, err := dgraphModels.GetDgraphRecordingsWithCount(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/CountRecentlyArchivedRecordings failed: %v", err)
		return 0, err
	}
	return int64(list.Count), nil
}

// GetRecentlyArchivedRecordings returns the recordings soft-deleted after cutoff
// that the archive keeps (restorableRecording) and the asker reaches (reach),
// paginated, and how many there are: what a restore by their keys brings back
// for them. One that reaches nothing gets none, unread.
func GetRecentlyArchivedRecordings(ctx context.Context, cutoffRFC3339 string, reach ArchiveReach, first, offset int) ([]*dgraphStruct.DgraphRecording, int64, error) {
	query, variables := archivedRecordingsQuery(reach, true)
	if query == "" {
		return nil, 0, nil
	}
	variables["$cutoff"] = cutoffRFC3339
	variables["$first"] = strconv.Itoa(first)
	variables["$offset"] = strconv.Itoa(offset)
	list, err := dgraphModels.GetDgraphRecordingsWithCount(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetRecentlyArchivedRecordings failed: %v", err)
		return nil, 0, err
	}
	return list.Recordings, int64(list.Count), nil
}

// archivedRecordingsQuery is GetRecentlyArchivedRecordings' read of what reach
// reaches, with its variables but the cutoff and the page's: the recordings
// of the asker's channels and conversations (memberReach) and of reach's
// events, deleted after the cutoff, counted, and with page a page of them
// (without, CountRecentlyArchivedRecordings' count alone); "" when reach
// reaches nothing. The asker and the events are query variables, never query
// text. Pure.
func archivedRecordingsQuery(reach ArchiveReach, page bool) (string, map[string]string) {
	params, variables := []string{}, map[string]string{}
	var blocks, uidVars []string
	if member, ok := memberReach(reach.UserUID, `gt(recording_deleted_at, $cutoff) AND `+restorableRecording); ok {
		blocks, uidVars = append(blocks, member), append(uidVars, "ch_recs", "dm_recs")
		params, variables["$userUid"] = append(params, "$userUid: string"), reach.UserUID
	}
	if len(reach.Events) > 0 {
		names := make([]string, len(reach.Events))
		for i, ev := range reach.Events {
			names[i] = "$v" + strconv.Itoa(i)
			params, variables[names[i]] = append(params, names[i]+": string"), ev
		}
		blocks = append(blocks, `ev_recs as var(func: eq(recording_event, [`+strings.Join(names, ", ")+`])) @filter(gt(recording_deleted_at, $cutoff) AND `+restorableRecording+`)`)
		uidVars = append(uidVars, "ev_recs")
	}
	if len(uidVars) == 0 {
		return "", nil
	}
	reached := strings.Join(uidVars, ", ")
	paging, read := "", ""
	if page {
		paging = ", $first: int, $offset: int"
		read = `
		recordingInfo(func: uid(` + reached + `), first: $first, offset: $offset, orderdesc: recording_deleted_at) {
				uid
				recording_egress_id
				recording_deleted_at
			}`
	}
	return `query Recordings($cutoff: string` + paging + `, ` + strings.Join(params, ", ") + `){
		` + strings.Join(blocks, "\n\t\t") + `
		recording_count(func: uid(` + reached + `)) { count(uid) }` + read + `
	}`, variables
}

// egressRecording is a recording an egress makes: it started, and has a file
// (a call session's transcript node has neither).
const egressRecording = `has(recording_stared_at) AND has(recording_obj_key)`

// runningRecording is egressRecording's recordings that have not ended: a
// running one's end is the zero time (fileRecording), never after the epoch.
var runningRecording = egressRecording + ` AND ` + dgraphquery.Live("recording_ended_at")

// RunningRecordingStart answers when the running recording with this egress
// id started, and whether there is one here: another server's egress, or one
// whose end was stamped, is none.
func RunningRecordingStart(ctx context.Context, egressID string) (time.Time, bool, error) {
	recs, err := dgraphModels.GetDgraphRecordingsList(ctx, `query Recording($id: string) {
		recordingInfo(func: eq(recording_egress_id, $id)) @filter(`+runningRecording+`) {
			recording_stared_at
		}
	}`, map[string]string{"$id": egressID})
	if err != nil || len(recs) == 0 {
		return time.Time{}, false, err
	}
	if recs[0].StartedAt == nil {
		return time.Time{}, true, nil
	}
	return *recs[0].StartedAt, true, nil
}

// MoveRecording moves the running recording with egress id from onto the
// egress to, which records the call on in its place and writes its file at
// objectKey. It stays the same recording: its home, who started it, when, and
// its transcript lines. Nothing moves for an egress id no running recording
// here has.
func MoveRecording(ctx context.Context, from, to, objectKey string) error {
	query := `query Recording($id: string) {
		recording as var(func: eq(recording_egress_id, $id)) @filter(` + runningRecording + `)
	}`
	return dgraphModels.SetFoundRecordingsFields(ctx, query, map[string]string{"$id": from}, "recording",
		map[string]interface{}{"recording_egress_id": to, "recording_obj_key": objectKey})
}
