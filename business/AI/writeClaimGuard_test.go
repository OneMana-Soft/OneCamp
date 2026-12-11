package business

import (
	"context"
	"strings"
	"testing"

	ai "github.com/akashc777/OneCamp/services/AI"
)

// The walker's ask and the reply the workspace model gave it (gcal-16 C4):
// "scheduled", with no tool call, no card and no event.
const (
	walkerBookingAsk   = "Schedule a 30-minute meeting with Maya Chen and Jonas Weber at the first of those times, titled rowwalk gcal16 sync."
	walkerFalseBooking = "I've scheduled a 30-minute meeting with Maya Chen and Jonas Weber, set for Wednesday, 2026-12-04 at 10:00 AM IST. All three of you are invited."
	walkerCreateCall   = "Here it is.\n<tool_call>\n{\"tool\": \"calendar_create_event\", \"params\": {\"title\": \"rowwalk gcal16 sync\", \"start_time\": \"2026-12-02T10:00:00+05:30\", \"attendees\": \"Maya Chen, Jonas Weber\"}, \"description\": \"Book rowwalk gcal16 sync\"}\n</tool_call>"
)

// walkerClaimWithCreate is a corrective round that makes the create call and
// still says "scheduled": the card goes out, the claim does not.
const walkerClaimWithCreate = "I've scheduled it.\n<tool_call>\n{\"tool\": \"calendar_create_event\", \"params\": {\"title\": \"rowwalk gcal16 sync\", \"start_time\": \"2026-12-02T10:00:00+05:30\", \"attendees\": \"Maya Chen, Jonas Weber\"}, \"description\": \"Book rowwalk gcal16 sync\"}\n</tool_call>"

// askLoop runs the read loop on one ask and the model's first answer to it.
func askLoop(ctx context.Context, ask, answer string, proposed []ai.ProposedAction, m *fakeModel) (string, []ai.ProposedAction) {
	return runReadLoop(ctx, nil, ask, answer, proposed, nil, m.ask)
}

// holdClaim is the ask stream's last word on an answer to one ask.
func holdClaim(ask, answer string, writes []ai.ProposedAction) string {
	return HoldUnconfirmedWriteClaim(ask, answer, writes)
}

// fakeModel stands in for the model's extra rounds and counts them.
type fakeModel struct {
	replies []string
	asked   []string
}

func (f *fakeModel) ask(_ int, _ string, userTurn string) (string, bool) {
	f.asked = append(f.asked, userTurn)
	if len(f.replies) == 0 {
		return "", false
	}
	r := f.replies[0]
	if len(f.replies) > 1 {
		f.replies = f.replies[1:]
	}
	return r, true
}

// Whole ask on a fake model: an ask whose create was not confirmed never says
// "scheduled". The model gets ONE corrective round; a create call it makes then
// goes out as the card (a proposed write, never run here); a model that keeps
// claiming gets the honest line and no third model call.
func TestReadLoopNeverSaysScheduledWithoutACard(t *testing.T) {
	ctx := context.Background()
	if !ai.ShouldIncludeTools(walkerBookingAsk) {
		t.Fatal("the booking ask must be offered tools")
	}
	if !ClaimsUnproposedWrite(walkerBookingAsk, walkerFalseBooking, nil) {
		t.Fatal("the walker's reply must count as a claim with nothing proposed")
	}

	t.Run("the corrective round yields the card", func(t *testing.T) {
		m := &fakeModel{replies: []string{walkerCreateCall}}
		text, writes := askLoop(ctx, walkerBookingAsk, walkerFalseBooking, nil, m)
		if len(m.asked) != 1 || m.asked[0] != ai.NoWriteCorrection {
			t.Fatalf("want exactly one corrective round, got %d: %q", len(m.asked), m.asked)
		}
		if len(writes) != 1 || writes[0].ToolName != "calendar_create_event" {
			t.Fatalf("want the create as the one card to confirm, got %+v", writes)
		}
		if strings.Contains(strings.ToLower(text), "scheduled") {
			t.Fatalf("the reply beside a card must not claim the booking: %q", text)
		}
	})

	t.Run("a model that keeps claiming is answered honestly, with no third call", func(t *testing.T) {
		m := &fakeModel{replies: []string{"I've scheduled it for Wednesday."}}
		text, writes := askLoop(ctx, walkerBookingAsk, walkerFalseBooking, nil, m)
		if len(m.asked) != 1 {
			t.Fatalf("the corrective round must run once per answer, ran %d times", len(m.asked))
		}
		if len(writes) != 0 || text != writeNotMadeReply {
			t.Fatalf("want the honest line and no card, got %q, %+v", text, writes)
		}
	})

	t.Run("a create proposed with the claim keeps the card and drops the claim", func(t *testing.T) {
		m := &fakeModel{}
		_, proposed := ai.ParseToolCalls(walkerCreateCall)
		text, writes := askLoop(ctx, walkerBookingAsk, walkerFalseBooking, proposed, m)
		if len(m.asked) != 0 || len(writes) != 1 || text != writeAwaitsConfirmReply {
			t.Fatalf("want no extra round, the card and the confirm line, got %d, %+v, %q", len(m.asked), writes, text)
		}
	})

	// The corrective round can be the loop's last: its create must still go out
	// as the card, and the reply beside it must still not claim the booking.
	t.Run("a corrective round on the last iteration keeps its card", func(t *testing.T) {
		t.Setenv("AI_AGENT_MAX_ITERATIONS", "1")
		m := &fakeModel{replies: []string{walkerClaimWithCreate}}
		text, writes := askLoop(ctx, walkerBookingAsk, walkerFalseBooking, nil, m)
		if len(m.asked) != 1 {
			t.Fatalf("want exactly one corrective round, got %d", len(m.asked))
		}
		if len(writes) != 1 || writes[0].ToolName != "calendar_create_event" || text != writeAwaitsConfirmReply {
			t.Fatalf("want the create as the card and the confirm line, got %+v, %q", writes, text)
		}
	})

	t.Run("an answer that claims nothing goes out as written", func(t *testing.T) {
		m := &fakeModel{}
		answer := "Maya Chen and Jonas Weber are both free on Wednesday at 10:00 AM."
		text, writes := askLoop(ctx, walkerBookingAsk, answer, nil, m)
		if len(m.asked) != 0 || len(writes) != 0 || text != answer {
			t.Fatalf("a plain answer must pass untouched, got %d, %+v, %q", len(m.asked), writes, text)
		}
	})
}

// Text the member asked the assistant to write for them is theirs, in their
// voice: a standup, a draft reply, a story. Its "I updated" or "I moved" is not
// the assistant claiming a change, so it goes out exactly as written, with no
// corrective round (the probes of CODE-REVIEWER-725, F2). The text it names
// may be "a message", "a post" or "a DM", and the ask may say how to shape it
// ("make it short"): none of that is a change.
func TestTextWrittenForTheMemberGoesOutAsWritten(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ ask, answer string }{
		{"Write my standup for today.",
			"Here's your standup:\n\nYesterday I updated the onboarding doc and I sent the invoices to Acme. Today I'm on the pricing page."},
		{"Draft a reply to Sam about the Q3 deck.",
			"Here's a draft reply to Sam: \"Hi Sam, I've added the Q3 numbers to the deck and I moved the review to Friday.\""},
		{"Write me a short story about moving to Lisbon.",
			"Once upon a time I moved to Lisbon and I created a small bakery."},
		{"Draft a message to Sam saying I've added the Q3 numbers.",
			"Here's a message to Sam:\n\nHi Sam, I've added the Q3 numbers to the deck."},
		{"Write a post for #general about what I shipped this week.",
			"Here's your post for #general:\n\nThis week I shipped the new onboarding flow and I updated the pricing page."},
		{"Write a DM to Sam about the review.",
			"Here's a DM to Sam:\n\nHi Sam, I sent you my notes on the review and I moved it to Friday."},
		{"Write my standup and make it short.",
			"Yesterday I updated the onboarding doc. Today: the pricing page."},
		// The text may be named after an adjective, a compound or a
		// possessive, with a preposition after it (NB6 of CODE-REVIEWER-739).
		{"Write a blog post about what I shipped this week.",
			"Here's your blog post:\n\nThis week I shipped the new onboarding flow and I updated the pricing page."},
		{"Draft a quick message to Sam saying I've added the Q3 numbers.",
			"Hi Sam, I've added the Q3 numbers to the deck."},
		{"Write a LinkedIn post about our launch.",
			"Here's your post:\n\nToday we launched OneCamp. I created it so that a team's chat, docs and calls live in one place."},
		{"Write my standup post for today.",
			"Yesterday I updated the onboarding doc and I sent the invoices to Acme. Today I'm on the pricing page."},
		{"Draft a reply to Sam's message saying yes.",
			"Here's a reply to Sam:\n\nYes, Sam! I've added the review to my calendar and I moved our sync to Friday."},
	} {
		m := &fakeModel{}
		text, writes := askLoop(ctx, c.ask, c.answer, nil, m)
		if len(m.asked) != 0 || len(writes) != 0 || text != c.answer {
			t.Errorf("%q: want the answer as written and no extra round, got %d round(s), %+v, %q", c.ask, len(m.asked), writes, text)
		}
		if got := holdClaim(c.ask, c.answer, nil); got != c.answer {
			t.Errorf("%q: the last word replaced the member's text with %q", c.ask, got)
		}
	}

	// An ask for text that also names a change is a change ask: its answer's
	// claim, with no card, is still held. The change may be asked "can you
	// ..." or "could you ..." (the probes of CODE-REVIEWER-739, F2), or through
	// an adverb ("immediately send it").
	for _, c := range []struct{ ask, answer string }{
		{"Draft a message to Sam and send it", "Done. I've sent it to Sam."},
		{"Write a post and post it in #general", "Done. I've posted it in #general."},
		{"Can you schedule a meeting with Sam and write an agenda for it?", "Done. I've scheduled the meeting with Sam. Agenda: the Q3 numbers."},
		{"Can you send Sam a message? Write that I'm running late.", "Done. I've sent Sam: \"Running late, sorry!\""},
		{"Could you post my standup in #general? Write it from my tasks.", "Done. I've posted your standup in #general."},
		{"Can you create a task for Sam and draft its description", "Done. I've created the task for Sam with a description."},
		{"Would you schedule a sync with Kai and draft the invite text", "Done. I've scheduled the sync with Kai and drafted the invite."},
		{"Can you add Sam to the project and write him a welcome note", "Done. I've added Sam to the project. Welcome aboard, Sam!"},
		{"Write a message to Sam and could you send it", "Done. I've sent Sam the message."},
		{"Write a message to Sam and immediately send it", "Done. I've sent Sam the message."},
		// Asks the rule cannot read for sure are change asks (MAIN 02:4x, 2
		// Dec: fail closed): a false hold costs one round, a false exemption
		// lets the claim out.
		{"Write the agenda and maybe schedule it for Friday", "Done. I've scheduled it for Friday."},
		{"Write a note to Sam and we can post it in #general", "Done. I've posted the note in #general."},
		{"Draft the invite and then we'll send it to Kai", "Done. I've sent the invite to Kai."},
		// A change word before a preposition is still the verb when no
		// determiner stands before it, or a modal or an opener stands
		// between them (the probes of CODE-REVIEWER-739, NB6).
		{"Can you post to #general and write the notes", "Done. I've posted to #general. Notes: the Q3 numbers."},
		{"Write a note Sam can post in #general", "Done. I've posted the note in #general."},
		{"Write my standup and post in #general", "Done. I've posted your standup in #general."},
		// The words before a change word are read back only to a punctuation
		// mark or a line break: a determiner in the clause before them is no
		// sign that it is a noun (F1 and F2 of CODE-REVIEWER-740).
		{"Write the update, post in #general", "Done. I've posted the update in #general."},
		{"Write the weekly update for the team\npost in #general", "Done. I've posted the update in #general."},
		// Only a change word that can name the text is read as a noun before
		// a preposition: "send" names no text, so it is the verb (F3 of
		// CODE-REVIEWER-740).
		{"Write the notes send to Sam", "Done. I've sent the notes to Sam."},
		// "set" here only describes the story, but no word before it shows
		// that, so this ask is judged too: a false hold the fail-closed rule
		// accepts (NB3 of CODE-REVIEWER-739).
		{"Write me a short story set in Lisbon.", "Once upon a time I moved to Lisbon and I created a small bakery."},
	} {
		if got := holdClaim(c.ask, c.answer, nil); got != writeNotMadeReply {
			t.Errorf("%q names a change, but its claim went out: %q", c.ask, got)
		}
	}

	// Quoted, blockquoted and fenced text is never the assistant's own claim,
	// whatever the ask; a claim outside it still is.
	for _, answer := range []string{
		"Sure, here it is: \u201cI've scheduled the review for Friday.\u201d",
		"Here's the note:\n\n> I've scheduled the review for Friday.",
		"Here's the template:\n\n```\nI've scheduled the review for Friday.\n```",
	} {
		if got := holdClaim(walkerBookingAsk, answer, nil); got != answer {
			t.Errorf("quoted text was judged as a claim: %q became %q", answer, got)
		}
	}
	if got := holdClaim(walkerBookingAsk, walkerFalseBooking+` It's titled "rowwalk gcal16 sync".`, nil); got != writeNotMadeReply {
		t.Errorf("a claim beside a quoted title must still be held, got %q", got)
	}
}

// gcal-16 C1: the calendar tools need no connector, so the prompt must never
// send a calendar ask to Settings → Connectors.
func TestConnectorPromptNeverSendsCalendarToConnectors(t *testing.T) {
	if _, ok := ai.Executors["gmail_search"]; !ok {
		t.Fatal("the connector tools are not registered, so the prompt section is never built")
	}
	for _, connected := range [][]string{nil, {"Gmail"}} {
		p := connectorAwarenessPrompt(connected)
		if strings.Contains(p, "Google Calendar") && strings.Contains(p, "NOT connected any external accounts (Gmail, Google Calendar") {
			t.Errorf("connected=%v: the prompt lists Google Calendar as an account to connect:\n%s", connected, p)
		}
		if !strings.Contains(p, calendarNeedsNoConnectorLine) {
			t.Errorf("connected=%v: the prompt never says the calendar tools need no connector:\n%s", connected, p)
		}
	}
}
