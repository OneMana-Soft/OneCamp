package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	slaBusiness "github.com/akashc777/OneCamp/business/SLA"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	triageModel "github.com/akashc777/OneCamp/models/postgres/Triage"
	"github.com/google/uuid"
)

// A message is sent to triage only by one who may read it, to a project that
// takes triage, and who asked is its author as the server reads it: a bad
// reference, a project with triage off and a message they may not read are
// refused before anything is made, the last two alike whether the message
// exists or not, and a deleted message as one that isn't there (the readers
// answer it gone).
func TestOnlyAMessageTheSenderMayReadIsSentToTriage(t *testing.T) {
	project, msg, author, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ctx := context.Background()
	w := newWorld(t)
	w.on[project.String()] = true
	w.entities = map[string]entityLinkBusiness.Entity{
		"message:" + msg.String():  {Access: entityLinkBusiness.AccessOK, Data: map[string]any{"by_uuid": author.String(), "by_name": "Asha"}},
		"message:" + gone.String(): {Access: entityLinkBusiness.AccessGone},
	}
	r, err := AskerOf(ctx, member(), project, MessageRef{Kind: MessagePost, ID: " " + strings.ToUpper(msg.String()) + " "})
	if err != nil || r.UserUUID == nil || *r.UserUUID != author || r.Name != "Asha" || r.Message != (MessageRef{Kind: MessagePost, ID: msg.String()}) {
		t.Fatalf("asked by %+v, %v", r, err)
	}
	for _, c := range []struct {
		name string
		ref  MessageRef
		want error
		read bool
	}{
		{"a kind that is no message", MessageRef{Kind: "doc", ID: msg.String()}, ErrMessageUnseen, false},
		{"an id that is no id", MessageRef{Kind: MessagePost, ID: "0x1"}, ErrMessageUnseen, false},
		{"a message they may not read", MessageRef{Kind: MessageChat, ID: msg.String()}, ErrMessageUnseen, true},
		{"one that isn't there", MessageRef{Kind: MessagePost, ID: uuid.NewString()}, ErrMessageUnseen, true},
		{"a deleted message", MessageRef{Kind: MessagePost, ID: gone.String()}, ErrMessageUnseen, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := w.entityReads
			if _, err := AskerOf(ctx, member(), project, c.ref); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
			if read := w.entityReads > before; read != c.read {
				t.Errorf("read the message: %v, want %v", read, c.read)
			}
		})
	}
	before := w.entityReads
	if _, err := AskerOf(ctx, member(), uuid.New(), MessageRef{Kind: MessagePost, ID: msg.String()}); !errors.Is(err, ErrTriageOff) || w.entityReads != before {
		t.Errorf("a project with triage off: %v, reads %d", err, w.entityReads-before)
	}
	if _, err := AskerOf(ctx, nil, project, MessageRef{Kind: MessagePost, ID: msg.String()}); !errors.Is(err, ErrMessageUnseen) {
		t.Errorf("nobody: %v", err)
	}
	w.entityErr = errors.New("graph down")
	if _, err := AskerOf(ctx, member(), project, MessageRef{Kind: MessagePost, ID: msg.String()}); err == nil || errors.Is(err, ErrMessageUnseen) {
		t.Errorf("a failed read is an error, not a refusal: %v", err)
	}
}

// What arrives from a message keeps the message; every other door keeps
// none, and a kind that is no message's is never stored.
func TestAnItemKeepsTheMessageItWasSentFrom(t *testing.T) {
	project, msg := uuid.New(), uuid.New().String()
	w := newWorld(t)
	w.on[project.String()] = true
	if _, err := HoldAll(context.Background(), project, FromChat, []Arrival{
		{TaskID: uuid.New(), From: Requester{Message: MessageRef{Kind: MessageChat, ID: msg}}},
		{TaskID: uuid.New(), From: Requester{Message: MessageRef{Kind: "doc", ID: msg}}},
		{TaskID: uuid.New(), From: Requester{Name: "A visitor"}},
	}); err != nil || len(w.puts) != 3 {
		t.Fatalf("put %+v, %v", w.puts, err)
	}
	if p := w.puts[0]; p.MessageKind != MessageChat || p.MessageID != msg {
		t.Errorf("the message: %+v", p)
	}
	for _, p := range w.puts[1:] {
		if p.MessageKind != "" || p.MessageID != "" {
			t.Errorf("kept a message it wasn't sent from: %+v", p)
		}
	}
}

// The queue shows a request's SLA timer and the message it was sent from
// only to a reader who may see each (the SLA rule and the message rule
// decide), with one read of the messages for the whole queue; a deleted
// message is linked for nobody; a read that fails shows no message and still
// lists the work.
func TestTheQueueShowsTimersAndMessagesOnlyToThoseWhoMaySeeThem(t *testing.T) {
	project := uuid.New()
	seen, hidden, plain, deleted := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	mSeen, mHidden, mGone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	w := newWorld(t)
	w.on[project.String()] = true
	w.items = []triageModel.Item{
		{TaskUUID: seen, ProjectUUID: project, Source: "chat", MessageKind: MessagePost, MessageID: mSeen},
		{TaskUUID: hidden, ProjectUUID: project, Source: "chat", MessageKind: MessageChat, MessageID: mHidden},
		{TaskUUID: plain, ProjectUUID: project, Source: "form"},
		{TaskUUID: deleted, ProjectUUID: project, Source: "chat", MessageKind: MessagePost, MessageID: mGone},
	}
	w.readable = map[string]taskBusiness.ReadableTask{}
	for _, id := range []uuid.UUID{seen, hidden, plain, deleted} {
		w.readable[id.String()] = taskBusiness.ReadableTask{Name: "t"}
	}
	w.entities = map[string]entityLinkBusiness.Entity{
		"message:" + mSeen: {Access: entityLinkBusiness.AccessOK, Data: map[string]any{"channel_id": "c1"}},
		"chat:" + mHidden:  {Access: entityLinkBusiness.AccessNone},
		"message:" + mGone: {Access: entityLinkBusiness.AccessGone},
	}
	due := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	risk := due.Add(-2 * time.Hour)
	w.states = map[string]*dgraphStruct.TaskSLA{seen.String(): {State: string(slaBusiness.AtRisk), DueAt: &due, RiskAt: &risk}}
	got, err := Triage.Waiting(context.Background(), member(), project)
	if err != nil || len(got) != 4 {
		t.Fatalf("waiting %+v, %v", got, err)
	}
	if w.entityReads != 1 {
		t.Errorf("read the messages %d times, want once", w.entityReads)
	}
	by := map[uuid.UUID]Request{}
	for _, r := range got {
		by[r.TaskUUID] = r
	}
	if m := by[seen].Message; m == nil || m.Kind != MessagePost || m.ID != mSeen || m.ChannelID != "c1" {
		t.Errorf("the message it was sent from: %+v", m)
	}
	// The lists' shape (state, due, at risk from), so the queue's chip draws the lists' band.
	if raw, _ := json.Marshal(by[seen]); !strings.Contains(string(raw), `"sla":{"state":"at_risk","due_at":"2026-12-09T10:00:00Z","risk_at":"2026-12-09T08:00:00Z"}`) {
		t.Errorf("the timer: %s", raw)
	}
	if by[hidden].Message != nil || by[plain].Message != nil || by[hidden].SLA != nil || by[plain].SLA != nil {
		t.Errorf("showed what the reader may not see: %+v %+v", by[hidden], by[plain])
	}
	if by[deleted].Message != nil {
		t.Errorf("linked a deleted message: %+v", by[deleted].Message)
	}
	w.entityErr = errors.New("graph down")
	if got, err := Triage.Waiting(context.Background(), member(), project); err != nil || len(got) != 4 || got[0].Message != nil {
		t.Errorf("a failed message read: %+v, %v", got, err)
	}
}

// A requester who may not read the task (a message's author sent to a
// project they aren't in) is told only that it was taken up or closed, by
// whom: a closed notice that names nothing of the task and opens nothing.
func TestARequesterWhoCantReadTheTaskIsToldOnlyThatItWasDecided(t *testing.T) {
	project, asker := uuid.New(), uuid.New()
	for _, c := range []struct {
		choice Choice
		words  string
	}{
		{Choice{Decision: Accept}, "took up your request"},
		{Choice{Decision: Decline, Reason: "Secret roadmap says no"}, "closed your request"},
	} {
		t.Run(string(c.choice.Decision), func(t *testing.T) {
			w := newWorld(t)
			w.on[project.String()] = true
			w.asker = &asker
			w.readers = map[string]bool{asker.String(): false}
			task := w.task("Secret launch plan", project)
			if err := Triage.Decide(context.Background(), member(), task, c.choice); err != nil {
				t.Fatal(err)
			}
			if len(w.told) != 1 || w.toldTo[0][0].UserUUID != asker.String() {
				t.Fatalf("told %+v to %+v", w.told, w.toldTo)
			}
			n := w.told[0]
			if !n.Closed || n.Path != "" || n.ResourceTitle != "" || n.Body != "" || !strings.Contains(n.Title, c.words) {
				t.Errorf("the notice %+v", n)
			}
			if strings.Contains(n.Title+n.Body+n.ResourceTitle, "Secret") {
				t.Errorf("the notice names what its reader can't read: %+v", n)
			}
		})
	}
}

// New task's list marks the projects that take triage, on and uncounted,
// reading the policies once for the whole list.
func TestTheNewTaskListSaysWhichProjectsTakeTriage(t *testing.T) {
	w := newWorld(t)
	on, off := uuid.NewString(), uuid.NewString()
	w.on[on] = true
	projects := []*dgraphStruct.DgraphProject{{Uuid: on}, {Uuid: off}, nil}
	LayTakes(context.Background(), projects)
	if projects[0].Triage == nil || !projects[0].Triage.On || projects[0].Triage.Waiting != nil || projects[1].Triage != nil {
		t.Errorf("laid %+v %+v", projects[0].Triage, projects[1].Triage)
	}
	// Uncounted, so the list says no count at all: what waits is the queue's to count.
	if b, err := json.Marshal(projects[0].Triage); err != nil || string(b) != `{"on":true}` {
		t.Errorf("New task's list says %s (%v), want {\"on\":true}", b, err)
	}
	if len(w.primed) != 2 {
		t.Errorf("primed %v, want both at once", w.primed)
	}
	LayTakes(context.Background(), nil)
}
