package business

// A call's recording goes on after its breakout rooms (meet-10, zoom-02). A
// recording is LiveKit's egress in the call's own room, and LiveKit closes that
// room 20 seconds after its last person leaves it for a breakout room
// (livekitInit's roomDepartureGrace): a recorder isn't a person, so it doesn't
// hold the room open, and the recording ends with the room. Nothing recorded the
// call again when everyone came back, so its record had one recording that
// stopped at the rooms. Now the call records again, as whoever started its
// recording, once its own room is made again and the cut recording's end is
// known. A person's Stop clears who keeps the call recorded
// (model.KeepRecording), so a stopped recording never comes back.

import (
	"context"
	"errors"
	"strings"
	"time"

	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	recordingBusiness "github.com/akashc777/OneCamp/business/Recording"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	model "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/google/uuid"
	"github.com/livekit/protocol/livekit"
)

// resumeLocks keeps two starts of one call's recording from racing: its room
// made again (restoreRoom) and the cut recording's end (OnRecordingEnded) can
// arrive together.
var resumeLocks helpers.KeyedLock

// OnRecordingEnded stamps a recording's end, length, size and how it ended
// (egress_ended).
//
// A failed egress (out of memory on a small box, storage refused the upload)
// used to be stamped like a good one: it was listed at full length and played
// a black frame. Its status is kept now, and lists and the player say it
// failed. One that captured nothing (LiveKit aborts an egress stopped before
// anything came through: "Start signal not received") is empty, 0 s long, and
// says so: it isn't a fault. A webhook without its egress is ignored rather
// than dereferenced.
//
// A recording of the web's layout page (meet-17) that recorded nothing of the
// stage, because the page failed early or never said it started, is recorded
// again on LiveKit's grid and goes on there (settleRoom): nothing ended,
// so nothing is stamped. Any other end takes the recording off its room.
//
// A recording LiveKit cut short by closing the call's own room while everyone
// was in its breakout rooms may end after they are back (an upload takes a
// while): if the room has been made again since, the call records again there
// (resumeRecording).
func OnRecordingEnded(ctx context.Context, info *livekit.EgressInfo) {
	if info == nil || strings.TrimSpace(info.EgressId) == "" {
		return
	}
	// Its recorder's ticket dies with it, while it is still its room's.
	livekitInit.RevokeStageTicket(ctx, info)
	status, durationSec, fileSize := recordingBusiness.EndOfEgress(info)
	// A stage page that failed early is recorded again on the grid, and the
	// same recording goes on: nothing ended. Any other end takes the
	// recording off its room, when the room still says it records it, unless
	// the recording was settled already (the sweep's or a copy of this
	// webhook's end came first): then nothing is settled again.
	if !settleRoom(ctx, info, status) {
		return
	}
	// LiveKit's reason goes to the log, never on screen.
	switch {
	case recordingBusiness.Failed(status):
		helpers.LogErrorWithContext(ctx, "business/CallControl recording %s ended %s: %s", info.EgressId, info.Status, livekitInit.EgressReason(info))
	case recordingBusiness.Empty(status):
		helpers.LogInfoWithContext(ctx, "business/CallControl recording %s captured nothing (%s: %s)", info.EgressId, info.Status, livekitInit.EgressReason(info))
	}
	_ = recordingBusiness.UpdateStopRecordingTime(ctx, info.EgressId, durationSec, fileSize, info.StartedAt, status)
	// Its transcript lines go back to the call's own session from here.
	liveKitBusiness.ForgetRecording(ctx, info.RoomName, info.EgressId)

	room, recorded := info.RoomName, info.RoomId
	helpers.GoSafeNamed("calls.recording.again", func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		resumeWhereMadeAgain(ctx, room, recorded)
	})
}

// settleRoom settles what a room says of its recording after one of its
// egresses ended, and answers whether this end settles the recording. A stage
// page's recording that failed early is recorded again on LiveKit's grid
// (business/LiveKit's RecordAgainOnGrid), the room names the grid's egress,
// and the recording goes on (false). Otherwise the call's record notes how
// it ended (model.ClaimRecordingEnd, status), once: an end that finds it
// noted already, the reconcile sweep's or a copy of the webhook's, settles
// nothing (false), and one that can't note it settles nothing either: the
// record still lists the recording as running, so the sweep comes back to
// it. The claim comes after the grid's, which moves the record's running
// recording onto the grid's egress. Any other end, one nobody asked for
// (failed, aborted, a limit) as much as a stop, leaves the room saying it records only while it
// names a recording that still runs (livekitInit's ClearStaleRecording,
// V-630): a recording that failed on its own left "Recording" on everyone's
// screen until the call ended. Everyone who hears of the call is told.
//
// Under the room's resumeLocks, so it never races the call's recording again
// after its breakout rooms, nor a second end of the same egress (a copy of
// this webhook, or the reconcile sweep's), which then finds no running
// recording under the failed egress, starts nothing on the grid, and
// leaves the grid's recording named: the ended egress is compared with the
// one the room names. Past the webhook's own request: a start half done when
// LiveKit gives up on the request would leave a recording nobody files.
func settleRoom(ctx context.Context, info *livekit.EgressInfo, status string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if info.RoomName != "" {
		resumeLocks.Acquire(info.RoomName, 0)
		defer resumeLocks.Release(info.RoomName)
		if liveKitBusiness.RecordAgainOnGrid(ctx, info) {
			return false
		}
	}
	first, err := model.ClaimRecordingEnd(ctx, info.EgressId, status, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not note the end of recording %s on its call, so the sweep settles it: %+v", info.EgressId, err)
		return false
	}
	if !first || info.RoomName == "" {
		return first
	}
	cleared, err := livekitInit.LiveKitService.ClearStaleRecording(ctx, info.RoomName, info.EgressId)
	switch {
	case err != nil && !errors.Is(err, livekitInit.ErrRoomNotFound):
		helpers.LogErrorWithContext(ctx, "business/CallControl could not take the ended recording %s off %s: %+v", info.EgressId, info.RoomName, err)
	case cleared:
		callStateBusiness.Publish(ctx, info.RoomName)
	}
	return true
}

// resumeWhereMadeAgain is resumeRecording for the call in a room whose
// recording of an earlier LiveKit room of that name (recorded, the room's sid)
// just ended: the call has taken on the room made again since, so everyone
// came back from its breakout rooms before this end reached us. A recording
// that ended in the room the call is in now is the call's own business: it
// was stopped, or it failed.
func resumeWhereMadeAgain(ctx context.Context, room, recorded string) {
	if room == "" || recorded == "" || callStateBusiness.IsBreakoutRoom(room) {
		return
	}
	open, err := model.OpenSessionOf(ctx, room)
	if err != nil || open == nil || open.RoomSID == "" || open.RoomSID == recorded {
		return
	}
	s, err := callStateBusiness.Get(ctx, open.ID.String())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not read the call in %s to record it again: %+v", room, err)
		return
	}
	resumeRecording(ctx, s)
}

// resumeRecording records a call again in its own room, made again after
// LiveKit closed it while everyone was in the call's breakout rooms. It records
// as the person who keeps the call recorded, through the one start
// (StartCallRecording), so the call's record and its home (its channel, or the
// event whose call it is) both list both parts. It does nothing for a call
// nobody keeps recorded, while a recording of the call runs or its end hasn't
// reached us (OnRecordingEnded comes back here), or for a breakout room's call
// (rooms aren't recorded). A channel's call and a meeting's have breakout
// rooms; a DM's or a group's has none, and an instant meeting isn't recorded.
func resumeRecording(ctx context.Context, s *callStateBusiness.Session) {
	if s == nil || !s.Live || s.Parent != "" {
		return
	}
	id, err := uuid.Parse(s.ID)
	if err != nil {
		return
	}
	resumeLocks.Acquire(s.Room, 0)
	defer resumeLocks.Release(s.Room)
	by, running, err := model.RecordingWanted(ctx, id)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not read who keeps the call in %s recorded: %+v", s.Room, err)
		return
	}
	if by == nil || running {
		return
	}
	who, err := userBusiness.GetDgraphUserInfoByUUID(ctx, by.String())
	if err != nil || who == nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not find %s to record the call in %s again: %+v", by, s.Room, err)
		return
	}
	if err := liveKitBusiness.StartCallRecording(ctx, s.Room, who); err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not record the call in %s again after its breakout rooms: %+v", s.Room, err)
	}
}
