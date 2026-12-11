package business

// The reconcile sweep settles a recording whose egress_ended webhook never
// came (zoom-17). LiveKit sends each webhook once: one lost on the way left
// the call's room saying "Recording" on everyone's screen, the call's record
// listing it as running, and the recording unstamped, until the call ended.
// Each pass asks LiveKit about the recordings this server filed and holds as
// running, and settles one only on LiveKit's own word that it ended, through
// the webhook's own OnRecordingEnded: whichever of the two comes first settles
// it, and the other finds it settled (ClaimRecordingEnd). A LiveKit that
// can't answer, or doesn't know the recording, changes nothing.

import (
	"context"

	recordingBusiness "github.com/akashc777/OneCamp/business/Recording"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	model "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/livekit/protocol/livekit"
)

// settleLimit is how many recordings without an end one pass asks about,
// oldest first: a backlog drains across passes.
const settleLimit = 50

// ForgottenLimit is how many recordings LiveKit forgot one pass ends, oldest
// first: a backlog drains across passes, and each pass's one write of their
// nodes stays small. Exported for the test that files one more than a pass
// ends.
const ForgottenLimit = 1000

// settleLostRecordings is the sweep's pass over the recordings whose end
// hasn't reached us. Those of a call that ended longer ago than LiveKit
// remembers are ended as "unknown" (endForgottenRecordings); then one read of
// the rest, one listing of what LiveKit still runs, and a lookup of each
// recording missing from it (at most settleLimit): only a recording that
// ended there is settled.
func settleLostRecordings(ctx context.Context) {
	endForgottenRecordings(ctx)
	running, err := model.RunningRecordings(ctx, settleLimit)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not read the recordings still running: %+v", err)
		return
	}
	if len(running) == 0 {
		return
	}
	active, err := livekitInit.LiveKitService.ListEgresses(ctx, &livekit.ListEgressRequest{Active: true})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not list the recordings LiveKit runs, so none is settled this pass: %+v", err)
		return
	}
	runs := make(map[string]bool, len(active))
	for _, e := range active {
		if e != nil {
			runs[e.EgressId] = true
		}
	}
	for _, r := range running {
		if runs[r.EgressID] {
			continue
		}
		listed, err := livekitInit.LiveKitService.ListEgresses(ctx, &livekit.ListEgressRequest{EgressId: r.EgressID})
		info, ok := settleable(r.EgressID, listed, err)
		if !ok {
			if err != nil {
				helpers.LogErrorWithContext(ctx, "business/CallControl could not read the recording %s in %s, so it is left as it is: %+v", r.EgressID, r.Room, err)
			}
			continue
		}
		helpers.LogInfoWithContext(ctx, "calls.session.reconcile settles the recording %s in %s: it ended %s and its end never reached us", r.EgressID, r.Room, info.Status)
		OnRecordingEnded(ctx, info)
	}
}

// endForgottenRecordings ends the recordings whose end never reached us, of a
// call that ended longer ago than LiveKit remembers an egress: no lookup can
// settle them any more. One read of at most ForgottenLimit of them and, only
// when it finds some, one write of their nodes, so the player and the lists
// show each one ended, as "unknown" (V-1748), then one of their rows, so the
// call's record does (V-1724). The rows come last: a node write that fails
// leaves them for the next pass to find again, and a row write that fails
// finds their nodes ended already.
func endForgottenRecordings(ctx context.Context) {
	ids, err := model.ForgottenRecordings(ctx, ForgottenLimit)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not read the recordings LiveKit no longer knows: %+v", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	if err := recordingBusiness.EndUnheardRecordings(ctx, ids); err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not end %d recordings LiveKit no longer knows, so the next pass tries again: %+v", len(ids), err)
		return
	}
	if n, err := model.EndForgottenRecordings(ctx, ids); err != nil {
		helpers.LogErrorWithContext(ctx, "business/CallControl could not end the call's record of %d recordings LiveKit no longer knows: %+v", len(ids), err)
	} else if n > 0 {
		helpers.LogInfoWithContext(ctx, "calls.session.reconcile ends %d recordings as unknown: their calls ended over a day ago and their ends never reached us", n)
	}
}

// settleable answers LiveKit's own end of the egress id from what LiveKit
// listed of it: only a recording LiveKit says completed, failed, was aborted
// or reached its limit. A listing that failed, one without the egress, or the
// egress still starting, active or ending is no end. Pure.
func settleable(id string, listed []*livekit.EgressInfo, err error) (*livekit.EgressInfo, bool) {
	if err != nil {
		return nil, false
	}
	for _, e := range listed {
		if e == nil || e.EgressId != id {
			continue
		}
		switch e.Status {
		case livekit.EgressStatus_EGRESS_COMPLETE, livekit.EgressStatus_EGRESS_FAILED,
			livekit.EgressStatus_EGRESS_ABORTED, livekit.EgressStatus_EGRESS_LIMIT_REACHED:
			return e, true
		}
		return nil, false
	}
	return nil, false
}
