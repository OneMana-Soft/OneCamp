package business

// A DM's answer for someone away (calendar basecamp-37 B): when a teammate
// writes to a person whose time off runs now, the server writes ONE system
// line into that DM, "<first name> is away until <day>", once per DM per span
// of time off. A system line, never a message from the away person: it has no
// chats row, so it is never pushed, emailed or counted unread, and it is
// written by WriteLine, never sent through the pipeline, so a line never
// answers a line (the loop guard).

import (
	"context"
	"strings"
	"time"

	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	awayReplyModels "github.com/akashc777/OneCamp/models/postgres/AwayReply"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// LinePersonAway is a DM's line: Actor is away until Back (the day they are
// back), written when the other person writes during that time off.
const LinePersonAway = "person.away"

// AnswerForAway's reads and writes: seams for tests.
var (
	awayFor       = notificationBusiness.AwayFor
	claimAway     = awayReplyModels.Claim
	writeAwayLine = WriteLine
)

// AnswerForAway answers sender's message in the DM ref for the other person
// when their time off runs now: one line, once per DM per span (a claim on
// the person, the DM and the instant the span ends: of two sends at once one
// gets it). Only for a person writing (notificationBusiness.ActsAsPerson: no
// bot, guest, connected org's external, API token, agent run or schedule),
// with nothing read for anyone else; never to a bot or a person who has left
// (deactivated, access.go's left), never for the away
// person's own sends, never in a group or a channel (each person there would
// answer for the others) and never for an import. Nothing of the time off
// leaves but the day. Best effort: a failure is logged and the message stands.
func AnswerForAway(ctx context.Context, sender *userModels.UserInfo, ref Ref) {
	if ref.Kind != KindDM || helpers.IsBulkImport(ctx) || !notificationBusiness.ActsAsPerson(ctx, sender) {
		return
	}
	me := sender.UserDgraphInfo.Uuid
	other := ref.Other(me)
	person, err := uuid.Parse(other)
	if err != nil || other == me {
		return
	}
	back, until := awayFor(ctx, sender, person)
	if back == "" {
		return
	}
	people, err := peopleOf(ctx, ref.ID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Conversation AnswerForAway people of %s: %+v", ref.ID, err)
		return
	}
	var away *dgraphStruct.DgraphUser
	for _, p := range people {
		if p != nil && p.Uuid == other {
			away = p
		}
	}
	if away == nil || away.IsBot || left(away) {
		return
	}
	if first, err := claimAway(ctx, person, ref.ID, until); err != nil || !first {
		return
	}
	l := Line{Kind: LinePersonAway, Actor: other, Back: back}
	if _, err := writeAwayLine(ctx, ref, &sender.UserDgraphInfo, l, awayWords(away, back)); err != nil {
		helpers.LogErrorWithContext(ctx, "business/Conversation AnswerForAway line in %s: %+v", ref.ID, err)
	}
}

// awayWords is the line's words: "Priya is away until Monday 1 December",
// the first word of the person's name and the day they're back. Pure.
func awayWords(p *dgraphStruct.DgraphUser, back string) string {
	name := "Someone"
	if f := strings.Fields(p.DisplayName()); len(f) > 0 {
		name = f[0]
	}
	day := back
	if d, err := time.Parse(time.DateOnly, back); err == nil {
		day = d.Format("Monday 2 January")
	}
	return name + " is away until " + day
}
