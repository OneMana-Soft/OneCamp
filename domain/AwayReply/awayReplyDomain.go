// Package domain is the text of the claims that keep a DM's answer for
// someone away to one line per span of time off (business/Conversation
// AnswerForAway); models/postgres/AwayReply runs it.
package domain

// Claim is the claim on one line about person $1 in DM $2 for the time off
// that ends at $3: a row when it is the first, none when that line is
// written already (or being written by a send at the same moment), so the
// one that gets the row writes the line and the other writes nothing.
const Claim = `INSERT INTO away_replies (person_id, grouping_id, away_until)
	VALUES ($1::uuid, $2, $3::timestamptz)
	ON CONFLICT (person_id, grouping_id, away_until) DO NOTHING
	RETURNING 1`
