package models

import (
	"context"
	"time"

	callStateDomain "github.com/akashc777/OneCamp/domain/CallState"
	"github.com/akashc777/OneCamp/models/pgexec"
)

// RunningRecording is a recording whose end hasn't reached us, and its call's
// room.
type RunningRecording struct {
	EgressID string
	Room     string
}

// RunningRecordings answers the recordings whose end hasn't reached us, of a
// call going on or ended in the last day (what LiveKit can still answer for),
// oldest first, at most limit (callStateDomain.RunningRecordingsQuery).
func RunningRecordings(ctx context.Context, limit int) ([]RunningRecording, error) {
	return pgexec.Query(ctx, callStateDomain.RunningRecordingsQuery, func(r pgexec.Row) (RunningRecording, error) {
		var rr RunningRecording
		err := r.Scan(&rr.EgressID, &rr.Room)
		return rr, err
	}, limit)
}

// ForgottenRecordings answers the egress ids of the recordings whose end
// hasn't reached us, of a call that ended longer ago than LiveKit remembers
// an egress, oldest first, at most limit
// (callStateDomain.ForgottenRecordingsQuery).
func ForgottenRecordings(ctx context.Context, limit int) ([]string, error) {
	return pgexec.Query(ctx, callStateDomain.ForgottenRecordingsQuery, pgexec.Text, limit)
}

// EndForgottenRecordings ends those of the recordings ids names that are
// still forgotten: status "unknown", ended when its call ended. It answers
// how many (callStateDomain.ForgottenRecordingsEndQuery).
func EndForgottenRecordings(ctx context.Context, ids []string) (int64, error) {
	return pgexec.Exec(ctx, callStateDomain.ForgottenRecordingsEndQuery, pgexec.Array(ids))
}

// ClaimRecordingEnd records how a recording ended (status, at), and answers
// whether this end is the one to settle it: true when it noted the end, or
// when the call's record never listed the recording (its start came before
// the call's, and it is settled as it always was); false when an end was
// noted already. Of two ends racing, in any process, exactly one is first
// (callStateDomain.ClaimRecordingEndQuery).
func ClaimRecordingEnd(ctx context.Context, egressID, status string, at time.Time) (bool, error) {
	first, _, err := pgexec.QueryOne(ctx, callStateDomain.ClaimRecordingEndQuery, func(r pgexec.Row) (bool, error) {
		var first bool
		err := r.Scan(&first)
		return first, err
	}, egressID, status, at)
	return first, err
}
