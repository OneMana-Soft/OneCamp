package domain

// What the reconcile sweep reads and claims of a call's recordings
// (business/CallControl's sweepEgress.go). The text lives here;
// models/postgres/CallState runs it through pgexec (sweepModel.go).

const (
	// liveKitRemembers is how long LiveKit answers for an egress after it
	// ended: the line between the recordings the sweep asks LiveKit about
	// (RunningRecordingsQuery) and those it says it can't know the end of
	// (forgottenRecording). One text, so the two stay each other's
	// complement.
	liveKitRemembers = `interval '24 hours'`

	// RunningRecordingsQuery is the recordings whose end hasn't reached us,
	// with their call's room, oldest first, at most $1 of them: a backlog is
	// drained across passes. Only those of a call going on, or ended in the
	// last 24 h: LiveKit forgets an egress 24 h after it ended (livekit-server
	// v1.11.0 pkg/service/redisstore.go CleanEndedEgress) and then answers
	// NotFound for it, and a room's egresses end when the room closes if not
	// before, so a recording of a call that ended longer ago is one LiveKit
	// can no longer answer for. Asked about anyway, such recordings would hold
	// the oldest slots for ever. A call going on stays in, whatever its length.
	RunningRecordingsQuery = `SELECT r.egress_id, s.room FROM call_recordings r
		JOIN call_sessions s ON s.id = r.session_id
		WHERE r.ended_at IS NULL
		AND (s.ended_at IS NULL OR s.ended_at > now() - ` + liveKitRemembers + `)
		ORDER BY r.started_at, r.egress_id LIMIT $1`

	// forgottenRecording is a recording (r) whose end hasn't reached us and
	// whose call (s) ended longer ago than LiveKit remembers: one
	// RunningRecordingsQuery leaves out, which no lookup can settle any more
	// (V-1724: a webhook lost before zoom-17, or during an outage longer than
	// a day). One text for the read and the write that follows it.
	forgottenRecording = `s.id = r.session_id AND r.ended_at IS NULL
		AND s.ended_at <= now() - ` + liveKitRemembers

	// ForgottenRecordingsQuery is the egress ids of the forgotten recordings,
	// oldest first, at most $1 of them: the sweep ends each one's node
	// (V-1748), then its row (ForgottenRecordingsEndQuery), and a backlog is
	// drained across passes.
	ForgottenRecordingsQuery = `SELECT r.egress_id FROM call_recordings r, call_sessions s
		WHERE ` + forgottenRecording + `
		ORDER BY r.started_at, r.egress_id LIMIT $1`

	// ForgottenRecordingsEndQuery ends, in one statement, the recordings of
	// $1 (ForgottenRecordingsQuery's, their nodes ended first) that are still
	// forgotten. Its status becomes 'unknown' and its end its call's: a room's
	// egresses end when the room closes, if not before, so it ended no later
	// than that. Left alone, the call's record would list it as running for
	// ever. Nothing is deleted. A row whose end is stamped meanwhile
	// (ClaimRecordingEndQuery) keeps it: Postgres re-checks ended_at IS NULL
	// on a row another transaction changed.
	ForgottenRecordingsEndQuery = `UPDATE call_recordings r SET status = 'unknown', ended_at = s.ended_at
		FROM call_sessions s
		WHERE ` + forgottenRecording + ` AND r.egress_id = ANY($1)`

	// ClaimRecordingEndQuery stamps how a recording ($1) ended ($2, at $3)
	// and answers whether this end is the one to settle it: true when it
	// stamped the row, or when no row lists the recording (a start filed
	// before its call's, settled as it always was); false when the row had
	// its end already. The row's lock decides between two ends racing.
	ClaimRecordingEndQuery = `WITH ended AS (
			UPDATE call_recordings SET ended_at = $3, status = $2
			WHERE egress_id = $1 AND ended_at IS NULL RETURNING 1
		)
		SELECT EXISTS (SELECT 1 FROM ended) OR NOT EXISTS (SELECT 1 FROM call_recordings WHERE egress_id = $1)`
)
