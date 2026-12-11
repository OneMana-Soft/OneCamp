package domain

// What the recorder's board token asks of a call (business/LiveKit's
// RecorderBoard): the text lives here; models/postgres/CallState runs it
// through pgexec (recorderModel.go).

// RecorderStageQuery is the board on the stage of the call $1 (uuid) while it
// goes on in the room $2 and a recording of it runs: no row once the call
// ended, for another room's call, or with no recording running; a row with
// no board while its stage has none. The call by its primary key, and its
// recordings through call_recordings_session_idx.
const RecorderStageQuery = `SELECT s.board_uuid FROM call_sessions s
	WHERE s.id = $1 AND s.room = $2 AND s.ended_at IS NULL
	AND EXISTS (SELECT 1 FROM call_recordings r WHERE r.session_id = s.id AND r.ended_at IS NULL)`
