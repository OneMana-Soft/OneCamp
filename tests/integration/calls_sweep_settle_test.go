//go:build integration

package integration_test

// zoom-17: the reconcile sweep settles what a lost webhook left unsettled. A
// recording whose egress_ended never came stops saying "Recording" on
// everyone's screen, and a call whose room closed without its room_finished
// gets its transcript ended. It settles through the webhook's own code, once
// whoever comes first, and never on a call server it can't read.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livekit/protocol/livekit"

	callControlBusiness "github.com/akashc777/OneCamp/business/CallControl"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	channelController "github.com/akashc777/OneCamp/controllers/Channel"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// sweepSettleEnv is a call server with a fake egress, and a way to seat Asha
// and Ben in a channel's call of its own: recorded on LiveKit's grid (web
// "") or on the web's stage page.
func sweepSettleEnv(t *testing.T) (context.Context, *integration.Env, *integration.DgraphEnv, *integration.LiveKitEnv, *integration.FakeEgress,
	func(t *testing.T, web string) (string, map[string]*dgraphStruct.DgraphUser)) {
	ctx, pg, dg, lk := breakoutEnv(t)
	egress := lk.UseFakeEgress(t)
	stageServers(t)
	seat := func(t *testing.T, web string) (string, map[string]*dgraphStruct.DgraphUser) {
		t.Helper()
		t.Setenv("FRONTEND_DOMAIN", web)
		room := uuid.NewString()
		people := stageChannel(t, pg, dg, room)
		enterCall(t, ctx, lk, room, people, "Asha", "Ben")
		return room, people
	}
	return ctx, pg, dg, lk, egress, seat
}

// recordingRowEnd is when the call's record says a recording ended, nil
// while it says it runs.
func recordingRowEnd(t *testing.T, pg *integration.Env, egressID string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := pg.PG.QueryRow(`SELECT ended_at FROM call_recordings WHERE egress_id = $1`, egressID).Scan(&at); err != nil {
		t.Fatalf("the call's record of %s: %v", egressID, err)
	}
	return at
}

// nodeEnd is the recording_ended_at of the recording or transcript node
// keyed key, "" when it has none.
func nodeEnd(t *testing.T, dg *integration.DgraphEnv, key string) string {
	t.Helper()
	var got struct {
		Q []struct {
			Ended string `json:"recording_ended_at"`
		} `json:"q"`
	}
	raw := dg.Query(t, `{ q(func: eq(recording_egress_id, "`+key+`")) { uid recording_ended_at } }`)
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Q) != 1 {
		t.Fatalf("the node of %s: %s (%v)", key, raw, err)
	}
	return got.Q[0].Ended
}

func roomSays(t *testing.T, ctx context.Context, room string, on bool, egressID string) {
	t.Helper()
	if got, _, id := roomRecording(t, ctx, room); got != on || id != egressID {
		t.Errorf("the room says recording %v as %q, want %v as %q", got, id, on, egressID)
	}
}

func TestTheSweepEndsARecordingWhoseEndNeverCame(t *testing.T) {
	ctx, pg, dg, _, egress, seat := sweepSettleEnv(t)
	lost, lostPeople := seat(t, "")
	still, stillPeople := seat(t, "")
	a := startRecordingOf(t, egress, lost, lostPeople["Asha"])
	b := startRecordingOf(t, egress, still, stillPeople["Asha"])
	// a ends, and its egress_ended never reaches the server.
	egress.End(t, a.EgressId)
	roomSays(t, ctx, lost, true, a.EgressId)
	// A pass lists what LiveKit runs once, and asks by id only about a
	// recording missing from that list: never one the list shows running.
	var mu sync.Mutex
	lists, asked := 0, map[string]int{}
	egress.Listing = func(r *livekit.ListEgressRequest) error {
		mu.Lock()
		defer mu.Unlock()
		if r.EgressId != "" {
			asked[r.EgressId]++
		} else if r.Active && r.RoomName == "" {
			lists++
		}
		return nil
	}
	t.Cleanup(func() { egress.Listing = nil })

	sweepCalls(t, ctx)
	mu.Lock()
	if lists != 1 || asked[b.EgressId] != 0 {
		t.Errorf("one pass listed what LiveKit runs %d times (want 1) and asked about the running recording by id %d times (want 0)", lists, asked[b.EgressId])
	}
	mu.Unlock()
	roomSays(t, ctx, lost, false, "")
	if recordingRowEnd(t, pg, a.EgressId) == nil {
		t.Error("the call's record still says the ended recording runs")
	}
	if nodeEnd(t, dg, a.EgressId) == "" {
		t.Error("the ended recording was never stamped with its end")
	}
	// A recording still running is left as it is.
	roomSays(t, ctx, still, true, b.EgressId)
	if recordingRowEnd(t, pg, b.EgressId) != nil {
		t.Error("the sweep ended a recording that still runs")
	}
}

func TestTheSweepEndsATranscriptWhoseCallEndedUnheard(t *testing.T) {
	ctx, _, dg, _, _, seat := sweepSettleEnv(t)
	room, people := seat(t, "")
	key := transcribed(t, ctx, room, people["Asha"])
	if nodeEnd(t, dg, key) != "" {
		t.Fatal("a live call's transcript has an end")
	}
	// LiveKit closes the room, and its room_finished never reaches the server.
	liveKitBusiness.DeleteRoom(ctx, room)
	sweepCalls(t, ctx)
	if nodeEnd(t, dg, key) == "" {
		t.Error("the transcript of a call whose room closed unheard is still pending")
	}
}

// A room everyone left that LiveKit still holds ends its call on the sweep,
// but not its transcript: the transcriber writes the last words after the
// last person leaves, and the room's own room_finished ends it
// (business/CallControl's endReconciled).
func TestTheSweepLeavesAnEmptiedRoomsTranscriptToRoomFinished(t *testing.T) {
	ctx, pg, dg, lk, _, _ := sweepSettleEnv(t)
	t.Setenv("FRONTEND_DOMAIN", "")
	room := uuid.NewString()
	people := stageChannel(t, pg, dg, room)
	_, in := enterCall(t, ctx, lk, room, people, "Asha", "Ben")
	key := transcribed(t, ctx, room, people["Asha"])
	lkRoom, err := livekitInit.LiveKitService.GetRoom(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	// Everyone leaves and their leaves never reach the server; LiveKit keeps
	// the emptied room for its departure timeout.
	for _, j := range in {
		j.room.Disconnect()
	}
	eventually(t, "everyone to be gone from LiveKit", func() bool {
		for _, name := range []string{"Asha", "Ben"} {
			if p, _ := livekitInit.LiveKitService.Participant(ctx, room, people[name].Uid); p != nil {
				return false
			}
		}
		return true
	})
	// The call began longer ago than an empty call's grace (emptyGrace).
	if _, err := pg.PG.Exec(`UPDATE call_sessions SET started_at = started_at - interval '1 minute' WHERE room = $1 AND ended_at IS NULL`, room); err != nil {
		t.Fatal(err)
	}

	sweepCalls(t, ctx)
	var reason string
	if err := pg.PG.QueryRow(`SELECT COALESCE(ended_reason, '') FROM call_sessions WHERE room = $1 ORDER BY started_at DESC LIMIT 1`, room).Scan(&reason); err != nil {
		t.Fatalf("the call's end: %v", err)
	}
	if reason != callStateModel.EndedReconciled {
		t.Fatalf("the emptied call ended %q, want %q", reason, callStateModel.EndedReconciled)
	}
	if nodeEnd(t, dg, key) != "" {
		t.Error("the sweep ended the transcript of a room LiveKit still holds, whose last words may still come")
	}
	// LiveKit closes the room, and its room_finished ends the transcript.
	liveKitBusiness.DeleteRoom(ctx, room)
	lkWebhook(t, lk, &livekit.WebhookEvent{Event: "room_finished", Room: lkRoom})
	settle(t)
	if nodeEnd(t, dg, key) == "" {
		t.Error("the room's room_finished left its transcript pending")
	}
}

// transcribed turns a call's transcription on and keeps a line of it, and
// answers its transcript's key.
func transcribed(t *testing.T, ctx context.Context, room string, who *dgraphStruct.DgraphUser) string {
	t.Helper()
	// The people's own browsers transcribe: no agent is needed.
	t.Setenv("TRANSCRIPTION_MODE", "frontend")
	if _, err := liveKitBusiness.SetTranscription(ctx, room, who.Uid, "Asha", true); err != nil {
		t.Fatal(err)
	}
	line := liveKitBusiness.CallLine{RoomName: room, Identity: who.Uid, Text: "the budget is approved", Timestamp: time.Now().UnixMilli()}
	if err := liveKitBusiness.StoreCallLine(ctx, line); err != nil {
		t.Fatal(err)
	}
	lkRoom, err := livekitInit.LiveKitService.GetRoom(ctx, room)
	if err != nil || lkRoom.Sid == "" {
		t.Fatalf("the call's room: %v", err)
	}
	return helpers.CallSessionKeyFor(lkRoom.Sid)
}

func TestTheSweepChangesNothingWhenLiveKitCantAnswer(t *testing.T) {
	ctx, pg, _, _, egress, seat := sweepSettleEnv(t)
	room, people := seat(t, "")
	a := startRecordingOf(t, egress, room, people["Asha"])
	egress.End(t, a.EgressId)
	// A recording the call's record lists and LiveKit doesn't know.
	unknown := "EG_unknown" + uuid.NewString()[:8]
	if _, err := callStateModel.RecordingStarted(ctx, room, unknown, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	unchanged := func(t *testing.T, why string) {
		t.Helper()
		roomSays(t, ctx, room, true, a.EgressId)
		if recordingRowEnd(t, pg, a.EgressId) != nil {
			t.Errorf("%s: the sweep ended the recording", why)
		}
	}
	for _, c := range []struct {
		name    string
		listing func(*livekit.ListEgressRequest) error
	}{
		{"the egress service is down", func(*livekit.ListEgressRequest) error { return errors.New("connection refused") }},
		{"one egress can't be read", func(r *livekit.ListEgressRequest) error {
			if r.EgressId != "" {
				return errors.New("twirp error internal")
			}
			return nil
		}},
	} {
		egress.Listing = c.listing
		sweepCalls(t, ctx)
		unchanged(t, c.name)
	}
	egress.Listing = nil
	// Read again, LiveKit's own end settles it; the one it doesn't know stays.
	sweepCalls(t, ctx)
	roomSays(t, ctx, room, false, "")
	if recordingRowEnd(t, pg, unknown) != nil {
		t.Error("the sweep ended a recording LiveKit doesn't know")
	}
}

func TestTheSweepAndALateWebhookSettleOnce(t *testing.T) {
	ctx, pg, dg, lk, egress, seat := sweepSettleEnv(t)
	race := func(sweep, webhook func()) {
		var wg sync.WaitGroup
		for _, f := range []func(){sweep, webhook} {
			wg.Add(1)
			go func() { defer wg.Done(); f() }()
		}
		wg.Wait()
		settle(t)
	}
	reconcile := func() {
		if err := callControlBusiness.Reconcile(ctx); err != nil {
			t.Errorf("the reconcile sweep: %v", err)
		}
	}

	t.Run("a recording", func(t *testing.T) {
		room, people := seat(t, "")
		a := startRecordingOf(t, egress, room, people["Asha"])
		end := egress.End(t, a.EgressId)
		race(reconcile, func() { callControlBusiness.OnRecordingEnded(ctx, end) })
		roomSays(t, ctx, room, false, "")
		row, node := recordingRowEnd(t, pg, a.EgressId), nodeEnd(t, dg, a.EgressId)
		if row == nil || node == "" {
			t.Fatalf("the recording was not settled: row %v, node %q", row, node)
		}
		// A copy of the webhook comes later still: nothing is settled again.
		time.Sleep(20 * time.Millisecond)
		lkWebhook(t, lk, &livekit.WebhookEvent{Event: "egress_ended", EgressInfo: end})
		settle(t)
		sweepCalls(t, ctx)
		if again := recordingRowEnd(t, pg, a.EgressId); again == nil || !again.Equal(*row) {
			t.Errorf("the call's record of the end moved from %v to %v", row, again)
		}
		if again := nodeEnd(t, dg, a.EgressId); again != node {
			t.Errorf("the recording's end was stamped again: %q, then %q", node, again)
		}
	})

	t.Run("a stage page that failed early goes on on the grid once", func(t *testing.T) {
		room, people := seat(t, "team.example.test")
		first := startRecordingOf(t, egress, room, people["Asha"])
		end := egress.EndAs(t, first.EgressId, func(e *livekit.EgressInfo) { e.SetFailed(errors.New("the page never started")) })
		race(reconcile, func() { callControlBusiness.OnRecordingEnded(ctx, end) })
		lkWebhook(t, lk, &livekit.WebhookEvent{Event: "egress_ended", EgressInfo: end})
		settle(t)
		sweepCalls(t, ctx)
		started := egress.Started(room)
		if len(started) != 2 {
			t.Fatalf("%d recordings started, want the first and one on the grid", len(started))
		}
		roomSays(t, ctx, room, true, started[1].EgressId)
		if recordingRowEnd(t, pg, started[1].EgressId) != nil {
			t.Error("the grid's recording is said to have ended")
		}
	})

	t.Run("a transcript", func(t *testing.T) {
		room, people := seat(t, "")
		key := transcribed(t, ctx, room, people["Asha"])
		lkRoom, err := livekitInit.LiveKitService.GetRoom(ctx, room)
		if err != nil {
			t.Fatal(err)
		}
		liveKitBusiness.DeleteRoom(ctx, room)
		finished := &livekit.WebhookEvent{Event: "room_finished", Room: lkRoom}
		race(reconcile, func() { lkWebhook(t, lk, finished) })
		ended := nodeEnd(t, dg, key)
		if ended == "" {
			t.Fatal("the transcript was not ended")
		}
		time.Sleep(20 * time.Millisecond)
		lkWebhook(t, lk, finished)
		settle(t)
		sweepCalls(t, ctx)
		if again := nodeEnd(t, dg, key); again != ended {
			t.Errorf("the transcript's end was stamped again: %q, then %q", ended, again)
		}
	})
}

// A pass asks LiveKit about at most 50 recordings without an end (settleLimit
// in business/CallControl/sweepEgress.go), oldest first: 51 lost ends settle
// 50 on one pass and the 51st on the next, so a backlog drains across passes
// and no pass grows with it.
func TestTheSweepSettlesFiftyLostRecordingsAPass(t *testing.T) {
	ctx, pg, _, _, egress, seat := sweepSettleEnv(t)
	room, _ := seat(t, "")
	var session string
	if err := pg.PG.QueryRow(`SELECT id FROM call_sessions WHERE room = $1 ORDER BY started_at DESC LIMIT 1`, room).Scan(&session); err != nil {
		t.Fatalf("the call's session: %v", err)
	}
	// Older than anything another test files, so these are the 51 oldest.
	long := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		_, _ = pg.PG.Exec(`DELETE FROM call_recordings WHERE session_id = $1 AND started_at < $2`, session, long.AddDate(1, 0, 0))
	})
	ids := make([]string, 51)
	for i := range ids {
		info, err := egress.StartRoomCompositeEgress(ctx, &livekit.RoomCompositeEgressRequest{RoomName: room})
		if err != nil {
			t.Fatalf("recording %d: %v", i, err)
		}
		ids[i] = info.EgressId
		if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at) VALUES ($1, $2, $3)`,
			info.EgressId, session, long.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("filing recording %d: %v", i, err)
		}
		// It ends, and its egress_ended never reaches the server.
		egress.End(t, info.EgressId)
	}
	unended := func() []string {
		t.Helper()
		rows, err := pg.PG.Query(`SELECT egress_id FROM call_recordings WHERE session_id = $1 AND started_at < $2 AND ended_at IS NULL`,
			session, long.AddDate(1, 0, 0))
		if err != nil {
			t.Fatalf("the recordings still running: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("a recording still running: %v", err)
			}
			out = append(out, id)
		}
		return out
	}

	sweepCalls(t, ctx)
	if got := unended(); len(got) != 1 || got[0] != ids[50] {
		t.Fatalf("after one pass %d of 51 lost recordings still run (%v), want only the newest, %s", len(got), got, ids[50])
	}
	sweepCalls(t, ctx)
	if got := unended(); len(got) != 0 {
		t.Errorf("after the next pass %d still run (%v), want none", len(got), got)
	}
}

// LiveKit forgets an egress a day after it ended (livekit-server v1.11.0
// pkg/service/redisstore.go CleanEndedEgress), and asked about it by id then
// answers NotFound. A call's recordings end by the time its room does, so a
// pass asks only about recordings of a call going on or ended within the day:
// settleLimit recordings LiveKit forgot never hold the pass's window shut on a
// newer lost end it still knows, and cost no request a pass.
func TestTheSweepAsksOnlyAboutRecordingsLiveKitStillKnows(t *testing.T) {
	ctx, pg, _, _, egress, seat := sweepSettleEnv(t)
	room, _ := seat(t, "")
	var session string
	if err := pg.PG.QueryRow(`SELECT id FROM call_sessions WHERE room = $1 ORDER BY started_at DESC LIMIT 1`, room).Scan(&session); err != nil {
		t.Fatalf("the call's session: %v", err)
	}
	// A call in the same channel that ended two days ago.
	gone := uuid.NewString()
	if _, err := pg.PG.Exec(`INSERT INTO call_sessions (id, room, kind, resource_kind, resource_id, started_at, ended_at, ended_reason)
		SELECT $1, room || '-gone', kind, resource_kind, resource_id, now() - interval '49 hours', now() - interval '48 hours', 'room_finished'
		FROM call_sessions WHERE id = $2`, gone, session); err != nil {
		t.Fatalf("the call that ended two days ago: %v", err)
	}
	fresh := ""
	t.Cleanup(func() {
		_, _ = pg.PG.Exec(`DELETE FROM call_recordings WHERE session_id = $1 OR egress_id = $2`, gone, fresh)
		_, _ = pg.PG.Exec(`DELETE FROM call_sessions WHERE id = $1`, gone)
	})
	// settleLimit (50) of its recordings whose ends were lost, older than
	// anything another test files: LiveKit forgot them a day ago.
	long := time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	forgot := map[string]bool{}
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("EG_forgot_%s_%02d", gone[:8], i)
		forgot[id] = true
		if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at) VALUES ($1, $2, $3)`,
			id, gone, long.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("filing forgotten recording %d: %v", i, err)
		}
	}
	// One lost end of the call going on, which LiveKit still knows, filed
	// after them.
	info, err := egress.StartRoomCompositeEgress(ctx, &livekit.RoomCompositeEgressRequest{RoomName: room})
	if err != nil {
		t.Fatal(err)
	}
	fresh = info.EgressId
	if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at) VALUES ($1, $2, $3)`,
		fresh, session, long.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	egress.End(t, fresh)
	var mu sync.Mutex
	asked := 0
	egress.Listing = func(r *livekit.ListEgressRequest) error {
		mu.Lock()
		defer mu.Unlock()
		if forgot[r.EgressId] {
			asked++
		}
		return nil
	}
	t.Cleanup(func() { egress.Listing = nil })

	sweepCalls(t, ctx)
	if recordingRowEnd(t, pg, fresh) == nil {
		t.Errorf("one pass left the lost end LiveKit knows (%s) running behind 50 recordings LiveKit forgot", fresh)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 0 {
		t.Errorf("one pass asked LiveKit by id about %d recordings of a call that ended two days ago, want none", asked)
	}
}

// V-1724: a recording whose end never reached us, of a call that ended over
// a day ago (lost before zoom-17, or in an outage longer than a day), is one
// LiveKit has forgotten: no lookup can settle it. One pass says so on the
// call's record: "unknown", ended when its call ended. A recording of a call
// that ended an hour ago is still LiveKit's to answer for, and is left as it
// is when LiveKit doesn't know it. A recording of a call going on (its call
// has no end) is never touched by the write, whatever LiveKit says.
func TestTheSweepMarksARecordingLiveKitForgotUnknown(t *testing.T) {
	ctx, pg, _, _, _, seat := sweepSettleEnv(t)
	room, _ := seat(t, "")
	var session string
	if err := pg.PG.QueryRow(`SELECT id FROM call_sessions WHERE room = $1 ORDER BY started_at DESC LIMIT 1`, room).Scan(&session); err != nil {
		t.Fatalf("the call's session: %v", err)
	}
	// The seat's call is going on: a recording of it, which LiveKit doesn't
	// know either, filed as a start is.
	live := "EG_v1724_live_" + session[:8]
	if _, err := callStateModel.RecordingStarted(ctx, room, live, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	var going bool
	if err := pg.PG.QueryRow(`SELECT s.ended_at IS NULL FROM call_recordings r JOIN call_sessions s ON s.id = r.session_id
		WHERE r.egress_id = $1`, live).Scan(&going); err != nil || !going {
		t.Fatalf("the recording %s, filed on the call going on (has no end: %v): %v", live, going, err)
	}
	// Two calls in the same channel: one ended two days ago, one an hour ago.
	old, recent := uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		id, suffix, ended string
	}{{old, "-v1724-old", "48 hours"}, {recent, "-v1724-recent", "1 hour"}} {
		if _, err := pg.PG.Exec(`INSERT INTO call_sessions (id, room, kind, resource_kind, resource_id, started_at, ended_at, ended_reason)
			SELECT $1, room || $3, kind, resource_kind, resource_id, now() - $4::interval - interval '1 hour', now() - $4::interval, 'room_finished'
			FROM call_sessions WHERE id = $2`, c.id, session, c.suffix, c.ended); err != nil {
			t.Fatalf("the call that ended %s ago: %v", c.ended, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pg.PG.Exec(`DELETE FROM call_recordings WHERE session_id = $1 OR session_id = $2`, old, recent)
		_, _ = pg.PG.Exec(`DELETE FROM call_sessions WHERE id = $1 OR id = $2`, old, recent)
	})
	// Each has a recording the call's record still lists as running.
	lost, waits := "EG_v1724_old_"+old[:8], "EG_v1724_recent_"+recent[:8]
	for id, s := range map[string]string{lost: old, waits: recent} {
		if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at)
			SELECT $1, id, started_at + interval '1 minute' FROM call_sessions WHERE id = $2`, id, s); err != nil {
			t.Fatalf("filing the recording %s: %v", id, err)
		}
	}

	sweepCalls(t, ctx)
	read := func(id string) (status string, ended *time.Time, atCallsEnd bool) {
		t.Helper()
		if err := pg.PG.QueryRow(`SELECT r.status, r.ended_at, r.ended_at IS NOT DISTINCT FROM s.ended_at
			FROM call_recordings r JOIN call_sessions s ON s.id = r.session_id WHERE r.egress_id = $1`, id).Scan(&status, &ended, &atCallsEnd); err != nil {
			t.Fatalf("the call's record of %s: %v", id, err)
		}
		return status, ended, atCallsEnd
	}
	if status, ended, atEnd := read(lost); status != "unknown" || ended == nil || !atEnd {
		t.Errorf("one pass left the recording of a call that ended two days ago as %q ended %v (at the call's end: %v), want \"unknown\" ended when its call did",
			status, ended, atEnd)
	}
	if status, ended, _ := read(waits); status != "recording" || ended != nil {
		t.Errorf("one pass changed the recording of a call that ended an hour ago, which LiveKit doesn't know, to %q ended %v; want it left running for LiveKit's word",
			status, ended)
	}
	if status, ended, _ := read(live); status != "recording" || ended != nil {
		t.Errorf("one pass changed the recording of the call going on, which has no end, to %q ended %v; want it left \"recording\" with no end: the write never touches a running call's recording",
			status, ended)
	}
}

// V-1748: V-1724's "unknown" reached the call's record only. The recording's
// own node kept no end, so its player answered "recording" for ever and its
// channel's list, which shows only ended recordings, left it out. One pass now
// ends the node as well, as "unknown": the player offers its file, and the
// list shows it. A node its webhook ended already (one filed before zoom-17,
// whose call's record never heard of the end) keeps its own end and status.
func TestTheSweepEndsTheNodeOfARecordingLiveKitForgot(t *testing.T) {
	ctx, pg, dg, _, _, seat := sweepSettleEnv(t)
	// The store the player's link points into.
	integration.SetupMinio(t, "v1748-forgot-test")
	room, people := seat(t, "")
	// A call that ended two days ago, with two recordings its record lists
	// as running.
	old := callEndedTwoDaysAgo(t, pg, room)
	forgot, heard := "EG_v1748_forgot_"+old[:8], "EG_v1748_heard_"+old[:8]
	for _, id := range []string{forgot, heard} {
		if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at)
			SELECT $1, id, started_at + interval '1 minute' FROM call_sessions WHERE id = $2`, id, old); err != nil {
			t.Fatalf("filing the recording %s: %v", id, err)
		}
	}
	// Their nodes in a channel Asha and Ben are in: forgot as a start files
	// it (its end the zero time, no status), heard ended by its webhook.
	began := time.Now().Add(-48 * time.Hour).Add(-50 * time.Minute).UTC().Truncate(time.Second)
	heardEnd := began.Add(30 * time.Minute)
	node := func(key, id string, end time.Time, status string) map[string]any {
		n := map[string]any{"uid": "_:" + key, "dgraph.type": "Recording", "recording_egress_id": id,
			"recording_stared_at": began.Format(time.RFC3339), "recording_ended_at": end.Format(time.RFC3339),
			"recording_obj_key": "recordings/" + id + ".mp4", "recording_channel": map[string]any{"uid": "_:ch"}}
		if status != "" {
			n["recording_status"] = status
			n["recording_duration"] = 1800
		}
		return n
	}
	channel := uuid.NewString()
	dg.Mutate(t, map[string]any{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": channel, "ch_name": "v1748",
		"ch_members":   []map[string]any{{"uid": people["Asha"].Uid}, {"uid": people["Ben"].Uid}},
		"ch_recording": []map[string]any{node("forgot", forgot, time.Time{}, ""), node("heard", heard, heardEnd, "ready")}})

	sweepCalls(t, ctx)

	if ended, status := recordingNodeSays(t, dg, forgot); !ended.After(time.Unix(0, 0)) || status != "unknown" {
		t.Errorf("one pass left the node of the recording LiveKit forgot ended %v as %q; want an end, as \"unknown\"", ended, status)
	}
	if ended, status := recordingNodeSays(t, dg, heard); !ended.Equal(heardEnd) || status != "ready" {
		t.Errorf("one pass changed the node its webhook ended to ended %v as %q; want its own end %v, \"ready\"", ended, status, heardEnd)
	}
	for _, id := range []string{forgot, heard} {
		var status string
		if err := pg.PG.QueryRow(`SELECT status FROM call_recordings WHERE egress_id = $1`, id).Scan(&status); err != nil || status != "unknown" {
			t.Errorf("the call's record of %s says %q (%v), want \"unknown\"", id, status, err)
		}
	}

	// The player, opened from the channel by a member: its file, no longer
	// "still recording".
	ben := &userModels.UserInfo{UserDgraphInfo: *people["Ben"]}
	got := call(t, userController.GetChannelRecordingURL, http.MethodGet, "/ch/getRecordingURL/"+channel+"/"+forgot, ben, "",
		map[string]string{"channel_uuid": channel, "egress_id": forgot})
	var played map[string]any
	if err := json.Unmarshal(got.Body.Bytes(), &played); err != nil {
		t.Fatalf("the player's answer: %v (%s)", err, got.Body.String())
	}
	if got.Code != http.StatusOK || played["status"] != "ready" || played["url"] == nil {
		t.Errorf("the player is told %d %v, want status \"ready\" with a link to its file", got.Code, played)
	}
	// The channel's recordings list it.
	listed := call(t, channelController.GetAllChannelRecordingList, http.MethodGet, "/ch/getRecordingList/"+channel, ben, "",
		map[string]string{"channel_uuid": channel})
	var page struct {
		Info struct {
			Recordings []struct {
				Egress string `json:"recording_egress_id"`
				Status string `json:"recording_status"`
			} `json:"recordings"`
		} `json:"channel_info"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &page); err != nil || listed.Code != http.StatusOK {
		t.Fatalf("the channel's recordings: %d %v", listed.Code, err)
	}
	shown := map[string]string{}
	for _, r := range page.Info.Recordings {
		shown[r.Egress] = r.Status
	}
	if status, ok := shown[forgot]; !ok || status != "unknown" {
		t.Errorf("the channel's list shows %v; want the recording LiveKit forgot listed, as \"unknown\"", shown)
	}
	if status, ok := shown[heard]; !ok || status != "ready" {
		t.Errorf("the channel's list shows %v; want the recording its webhook ended listed, as \"ready\"", shown)
	}
}

// V-1748 (CR-772 F2): a pass reads at most ForgottenLimit forgotten
// recordings, oldest first, and ends their nodes, then their rows: only
// theirs (ForgottenRecordingsEndQuery's egress_id = ANY($1)). A row beyond
// them that a pass ended too would never be read again, so its node would
// say "recording" for ever. One more than a pass ends: the first pass leaves
// the youngest, row and node, and the next one ends it.
func TestASweepPassEndsNoForgottenRecordingBeyondTheOnesItRead(t *testing.T) {
	ctx, pg, dg, _, _, seat := sweepSettleEnv(t)
	room, _ := seat(t, "")
	old := callEndedTwoDaysAgo(t, pg, room)
	n := callControlBusiness.ForgottenLimit + 1
	prefix := "EG_v1748f_" + old[:8] + "_"
	id := func(g int) string { return fmt.Sprintf("%s%05d", prefix, g) }
	// The g-th began g seconds into the call, so the last is the youngest.
	if _, err := pg.PG.Exec(`INSERT INTO call_recordings (egress_id, session_id, started_at)
		SELECT $1 || lpad(g::text, 5, '0'), id, started_at + g * interval '1 second'
		FROM call_sessions, generate_series(1, $3::int) g WHERE id = $2`, prefix, old, n); err != nil {
		t.Fatalf("filing %d recordings LiveKit forgot: %v", n, err)
	}
	began := time.Now().Add(-49 * time.Hour).UTC().Format(time.RFC3339)
	nodes := make([]map[string]any, 0, n)
	for g := 1; g <= n; g++ {
		nodes = append(nodes, map[string]any{"dgraph.type": "Recording", "recording_egress_id": id(g), "recording_stared_at": began,
			"recording_ended_at": time.Time{}.Format(time.RFC3339), "recording_obj_key": "recordings/" + id(g) + ".mp4"})
	}
	dg.Mutate(t, nodes)

	// rows: how many of the call's recordings its record ends as "unknown",
	// how many it lists as running, and the first of those.
	rows := func() (unknown, running int, first string) {
		t.Helper()
		if err := pg.PG.QueryRow(`SELECT count(*) FILTER (WHERE status = 'unknown' AND ended_at IS NOT NULL),
			count(*) FILTER (WHERE status = 'recording' AND ended_at IS NULL),
			coalesce(min(egress_id) FILTER (WHERE status = 'recording' AND ended_at IS NULL), '')
			FROM call_recordings WHERE session_id = $1`, old).Scan(&unknown, &running, &first); err != nil {
			t.Fatalf("the call's record of its recordings: %v", err)
		}
		return unknown, running, first
	}
	openNodes := func() int {
		t.Helper()
		var got struct {
			Q []struct {
				N int `json:"n"`
			} `json:"q"`
		}
		raw := dg.Query(t, `{ q(func: has(recording_egress_id)) @filter(regexp(recording_egress_id, /^`+prefix+`/) AND `+
			dgraphquery.Live("recording_ended_at")+`) { n: count(uid) } }`)
		if err := json.Unmarshal(raw, &got); err != nil || len(got.Q) != 1 {
			t.Fatalf("the recordings' nodes still running: %s (%v)", raw, err)
		}
		return got.Q[0].N
	}

	sweepCalls(t, ctx)
	if unknown, running, first := rows(); unknown != n-1 || running != 1 || first != id(n) {
		t.Errorf("one pass ended %d of %d forgotten rows and left %d running (first %q); want %d ended and only the youngest, %s, left for the next pass",
			unknown, n, running, first, n-1, id(n))
	}
	if open := openNodes(); open != 1 {
		t.Errorf("one pass left %d of %d nodes running; want only the youngest's", open, n)
	}
	if ended, status := recordingNodeSays(t, dg, id(n)); ended.After(time.Unix(0, 0)) || status != "" {
		t.Errorf("one pass ended the youngest's node %v as %q; want it left running for the next pass", ended, status)
	}

	sweepCalls(t, ctx)
	if unknown, running, first := rows(); unknown != n || running != 0 {
		t.Errorf("two passes ended %d of %d forgotten rows and left %d running (first %q); want all ended", unknown, n, running, first)
	}
	if open := openNodes(); open != 0 {
		t.Errorf("two passes left %d of %d nodes running; want none", open, n)
	}
}

// callEndedTwoDaysAgo files a call like room's that ended two days ago,
// longer ago than LiveKit remembers an egress, and removes it and its
// recordings' rows when the test ends. Its id.
func callEndedTwoDaysAgo(t *testing.T, pg *integration.Env, room string) string {
	t.Helper()
	var session string
	if err := pg.PG.QueryRow(`SELECT id FROM call_sessions WHERE room = $1 ORDER BY started_at DESC LIMIT 1`, room).Scan(&session); err != nil {
		t.Fatalf("the call's session: %v", err)
	}
	old := uuid.NewString()
	if _, err := pg.PG.Exec(`INSERT INTO call_sessions (id, room, kind, resource_kind, resource_id, started_at, ended_at, ended_reason)
		SELECT $1, room || '-v1748', kind, resource_kind, resource_id, now() - interval '49 hours', now() - interval '48 hours', 'room_finished'
		FROM call_sessions WHERE id = $2`, old, session); err != nil {
		t.Fatalf("the call that ended two days ago: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.PG.Exec(`DELETE FROM call_recordings WHERE session_id = $1`, old)
		_, _ = pg.PG.Exec(`DELETE FROM call_sessions WHERE id = $1`, old)
	})
	return old
}

// recordingNodeSays is the end and the status the node of this egress id
// holds.
func recordingNodeSays(t *testing.T, dg *integration.DgraphEnv, id string) (ended time.Time, status string) {
	t.Helper()
	var got struct {
		Q []struct {
			Ended  time.Time `json:"recording_ended_at"`
			Status string    `json:"recording_status"`
		} `json:"q"`
	}
	raw := dg.Query(t, `{ q(func: eq(recording_egress_id, "`+id+`")) { recording_ended_at recording_status } }`)
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Q) != 1 {
		t.Fatalf("the node of %s: %s (%v)", id, raw, err)
	}
	return got.Q[0].Ended, got.Q[0].Status
}
