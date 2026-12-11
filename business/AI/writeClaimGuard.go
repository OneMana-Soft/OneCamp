package business

import (
	ai "github.com/akashc777/OneCamp/services/AI"
)

// The ask stream never runs a write: every write the model proposes goes to
// the member as a card, and runs only when they confirm it (ExecuteAction).
// So at the moment an answer leaves, nothing it asked for has been made, and an
// answer that says "I've scheduled ..." is false whether or not a card goes
// with it (V-1697: the assistant said it had booked a meeting, showed no card
// and wrote nothing).

// writeAwaitsConfirmReply replaces a claim that goes out beside a card.
const writeAwaitsConfirmReply = "Here's what I'd do. Nothing changes until you confirm it below."

// writeNotMadeReply replaces a claim with no card: the model said it made a
// change and proposed none, even after the corrective round.
const writeNotMadeReply = "I haven't made that change, so nothing was written. Ask me again and I'll show you what I'd do, for you to confirm first."

// claimsChange reports whether an answer to question says, in the first
// person and in its own words, that it made a change. An answer to an ask for
// text only (ai.AsksOnlyForText: "write my standup", "draft a reply to Sam") is
// the member's text in the member's voice, and quoted, blockquoted or fenced
// text is never the answer's own words (ai.ClaimsWrite), so neither claims.
// Only first-person claims count: an answer about the workspace ("Maya created
// the doc") reports, it does not claim.
func claimsChange(question, answer string) bool {
	return !ai.AsksOnlyForText(question) && ai.ClaimsWrite(answer, ai.FirstPersonWriteClaims)
}

// ClaimsUnproposedWrite reports whether an answer to question claims a change
// (claimsChange) while no write goes out with it for the member to confirm.
func ClaimsUnproposedWrite(question, answer string, writes []ai.ProposedAction) bool {
	return len(writes) == 0 && claimsChange(question, answer)
}

// HoldUnconfirmedWriteClaim is the last word on an ask-stream answer: one that
// claims a change (claimsChange) is replaced by a line that says what is true,
// that the card below waits for the member's confirm, or, with no card, that
// nothing was written. Any other answer is returned as it is.
func HoldUnconfirmedWriteClaim(question, answer string, writes []ai.ProposedAction) string {
	if !claimsChange(question, answer) {
		return answer
	}
	if len(writes) > 0 {
		return writeAwaitsConfirmReply
	}
	return writeNotMadeReply
}
