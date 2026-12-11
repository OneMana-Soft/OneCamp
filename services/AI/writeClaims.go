package ai

import (
	"strings"
	"unicode"
)

// The single check for an answer that says it CHANGED something. Agent runs
// (business/AIAgent) compare it with the tools that actually wrote; the ask
// stream (business/AI's read loop) compares it with the writes it is about to
// show for confirmation. Bug audit C29 (V-1706) wires the same check into every
// other answer surface. Change a phrase here, once.

// FirstPersonWriteClaims are the assistant saying it made the change itself
// ("I've scheduled a 30-minute meeting"). Safe to check on any answer: a reply
// that only reports what a teammate did ("Maya scheduled it", "Kai created the
// doc") never matches, because each phrase must stand as whole words.
var FirstPersonWriteClaims = []string{
	"i've created", "i have created", "i created",
	"i've updated", "i have updated", "i updated",
	"i've posted", "i have posted", "i posted",
	"i've sent", "i have sent", "i sent",
	"i've added", "i have added", "i added",
	"i've assigned", "i have assigned", "i assigned",
	"i've scheduled", "i have scheduled", "i scheduled",
	"i've booked", "i have booked", "i booked",
	"i've deleted", "i have deleted", "i deleted",
	"i've moved", "i have moved", "i moved",
}

// ReportedWriteClaims are completion language with no subject ("has been
// created", "task created"). An agent run, which only reports its own work,
// checks them too. An answer about the workspace must not: "the task has been
// assigned to Sam" and "Maya created the doc" are ordinary read answers there.
var ReportedWriteClaims = []string{
	"has been created", "have been created",
	"has been updated", "have been updated",
	"has been posted", "has been sent", "has been added", "has been assigned",
	"has been scheduled", "has been deleted", "has been moved",
	"task created", "created the", "updated the", "posted the", "assigned the",
}

// failureAcknowledgedPhrases mean the answer already owns a failure or a
// limitation, so it is being honest and needs no correction. Matched as plain
// substrings ("failed" in "it failed to", "permission" in "permissions").
var failureAcknowledgedPhrases = []string{
	"couldn't", "could not", "wasn't able", "was not able", "unable to",
	"failed", "didn't", "did not", "not able to", "ran into", "went wrong",
	"try again", "retry", "needs a retry", "may need", "manually", "permission",
	"couldn’t", // curly apostrophe variant
}

// NoWriteCorrection is the single nudge for an answer that claimed a change no
// tool made. It names the ground truth rather than accusing, so the model can
// either call the tool it skipped (in the ask stream a write call becomes the
// card the member confirms) or restate what it actually did.
const NoWriteCorrection = "Your draft says you created, updated, sent or assigned something, but this run has not " +
	"successfully called any tool that changes data. Either call the tool that performs the action now, or rewrite " +
	"the reply to describe only what you actually did, and say plainly that the change was not made."

// AcknowledgesFailure reports whether an answer already says something failed
// or could not be done.
func AcknowledgesFailure(answer string) bool {
	s := strings.ToLower(answer)
	for _, p := range failureAcknowledgedPhrases {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// ClaimsWrite reports whether an answer asserts a change in any of the phrase
// sets given, and does not already own a failure. A phrase matches only as
// whole words in the answer's own words, so markdown ("**I've scheduled**"), a
// curly apostrophe or a colon after it ("Task created: Launch") do not hide a
// claim, and a longer word does not make one ("ai sent" is not "i sent"). A
// negation is not a claim: "I haven't scheduled it" matches none. Text the
// answer quotes, blockquotes or fences is not its own words (see ownWords).
func ClaimsWrite(answer string, phraseSets ...[]string) bool {
	if strings.TrimSpace(answer) == "" || AcknowledgesFailure(answer) {
		return false
	}
	words := " " + claimWords(ownWords(answer)) + " "
	for _, set := range phraseSets {
		for _, p := range set {
			if strings.Contains(words, " "+p+" ") {
				return true
			}
		}
	}
	return false
}

// claimWords lowercases an answer down to its words, each separated by one
// space: anything that is not a letter, a digit or an apostrophe splits words,
// and a curly apostrophe counts as a straight one.
func claimWords(answer string) string {
	s := strings.ReplaceAll(strings.ToLower(answer), "’", "'")
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return r != '\'' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// ownWords is an answer without the text it presents rather than says: fenced
// blocks (```), blockquote lines ("> ") and text between double quotes,
// straight or curly. A draft for the member or a quoted message is written in
// someone else's voice, so its "I've added" claims nothing. A quote left open
// is kept, so an unbalanced mark never hides the rest of the answer.
func ownWords(answer string) string {
	var kept []string
	fenced := false
	for _, line := range strings.Split(answer, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			fenced = !fenced
			continue
		}
		if fenced || strings.HasPrefix(trimmed, ">") {
			continue
		}
		kept = append(kept, line)
	}
	return withoutQuoted(strings.Join(kept, "\n"))
}

// withoutQuoted drops each closed pair of double quotes and what is between
// them. A straight quote closes a straight one, and a curly close quote closes a
// curly open one.
func withoutQuoted(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		closer := rune(0)
		switch rs[i] {
		case '"':
			closer = '"'
		case '\u201c':
			closer = '\u201d'
		}
		if closer != 0 {
			if j := indexRune(rs[i+1:], closer); j >= 0 {
				b.WriteRune(' ')
				i += j + 1
				continue
			}
		}
		b.WriteRune(rs[i])
	}
	return b.String()
}

func indexRune(rs []rune, r rune) int {
	for i, x := range rs {
		if x == r {
			return i
		}
	}
	return -1
}
