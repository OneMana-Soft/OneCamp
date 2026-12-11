package domain

import (
	"strings"
	"testing"

	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Recording"
)

// CODE-REVIEWER-888 N1: the archive's list and its restore read only the
// recordings their asker reaches: those of their channels and conversations,
// by the graph's one membership rule (MemberRecordingsBlock), and those of the
// events the caller found they may change. The asker and the events are query
// variables, never query text, and an asker who reaches nothing reads nothing.
func TestTheArchiveReadsOnlyWhatItsAskerReaches(t *testing.T) {
	list, vars := archivedRecordingsQuery(ArchiveReach{UserUID: "0x9", Events: []string{"ev-one", "ev-two"}}, true)
	archived := `gt(recording_deleted_at, $cutoff) AND ` + restorableRecording
	for _, want := range []string{
		dgraphModels.MemberRecordingsBlock("uid($userUid)", archived),
		`ev_recs as var(func: eq(recording_event, [$v0, $v1])) @filter(` + archived + `)`,
		`recording_count(func: uid(ch_recs, dm_recs, ev_recs))`,
		`recordingInfo(func: uid(ch_recs, dm_recs, ev_recs), first: $first, offset: $offset, orderdesc: recording_deleted_at)`,
		`$userUid: string, $v0: string, $v1: string`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the list's read lacks %q:\n%s", want, list)
		}
	}
	if vars["$userUid"] != "0x9" || vars["$v0"] != "ev-one" || vars["$v1"] != "ev-two" || strings.Contains(list, "0x9") || strings.Contains(list, "ev-one") {
		t.Errorf("the asker and the events aren't query variables: %v", vars)
	}
	if q, _ := archivedRecordingsQuery(ArchiveReach{UserUID: "0x9"}, true); strings.Contains(q, "ev_recs") || !strings.Contains(q, "uid(ch_recs, dm_recs)") {
		t.Errorf("with no events the list reads them all the same:\n%s", q)
	}
	for _, nobody := range []ArchiveReach{{}, {UserUID: `0x9") { a as uid } x(func: uid(a)`}} {
		if q, _ := archivedRecordingsQuery(nobody, true); q != "" {
			t.Errorf("%+v reaches nothing, yet the list reads:\n%s", nobody, q)
		}
	}
	// The Archive's stats count what the list would hold (MAIN, 9 Dec 2026):
	// the same reach, its count alone, no page.
	count, _ := archivedRecordingsQuery(ArchiveReach{UserUID: "0x9", Events: []string{"ev-one"}}, false)
	if !strings.Contains(count, `recording_count(func: uid(ch_recs, dm_recs, ev_recs))`) || !strings.Contains(count, dgraphModels.MemberRecordingsBlock("uid($userUid)", archived)) ||
		strings.Contains(count, "recordingInfo") || strings.Contains(count, "$first") {
		t.Errorf("the stats' count isn't the list's reach counted alone:\n%s", count)
	}
	if q, _ := archivedRecordingsQuery(ArchiveReach{}, false); q != "" {
		t.Errorf("a stats count for no one reads:\n%s", q)
	}

	keys, kvars := recordingKeysQuery("0x9", []string{"EG_aaaaaaaaaaaa", "EG_bbbbbbbbbbbb"})
	asked := `eq(recording_egress_id, [$e0, $e1]) AND ` + restorableRecording
	for _, want := range []string{
		dgraphModels.MemberRecordingsBlock("uid($userUid)", asked),
		`recordingInfo(func: eq(recording_egress_id, [$e0, $e1])) @filter(` + restorableRecording + ` AND (uid(ch_recs, dm_recs) OR has(recording_event)))`,
		"recording_event", channelHome.standing, dmHome.standing,
		`query Recordings($e0: string, $e1: string, $userUid: string)`,
	} {
		if !strings.Contains(keys, want) {
			t.Errorf("the restore's read lacks %q:\n%s", want, keys)
		}
	}
	if kvars["$userUid"] != "0x9" || kvars["$e0"] != "EG_aaaaaaaaaaaa" || strings.Contains(keys, "EG_aaaaaaaaaaaa") {
		t.Errorf("the asker and the keys aren't query variables: %v", kvars)
	}
	if q, v := recordingKeysQuery("", []string{"EG_aaaaaaaaaaaa"}); strings.Contains(q, "ch_recs") || strings.Contains(q, "$userUid") || v["$userUid"] != "" {
		t.Errorf("an asker with no graph uid reaches a conversation:\n%s", q)
	}
}
