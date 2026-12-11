package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	chatAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	postAdapter "github.com/akashc777/OneCamp/adapter/Post"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	sendBusiness "github.com/akashc777/OneCamp/business/Send"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

const (
	maya    = "11111111-1111-4111-8111-111111111111"
	jonas   = "22222222-2222-4222-8222-222222222222"
	session = "33333333-3333-4333-8333-333333333333"
	channel = "44444444-4444-4444-8444-444444444444"
)

var started = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

type written struct {
	where, client string
	post          *postAdapter.InputCreateOrUpdatePostInfo
	chat          *chatAdapter.ChatInfo
}

// fake answers the session as given, Maya as the starter, and keeps what is
// written and attached. Each write answers the post id the client id names,
// as the durable path answers a repeat with the first post.
func fake(t *testing.T, s *callStateBusiness.Session) (*[]written, *[]uuid.UUID) {
	t.Helper()
	old := seams
	t.Cleanup(func() { seams = old })
	var writes []written
	var attached []uuid.UUID
	ids := map[string]string{}
	idFor := func(client string) string {
		if ids[client] == "" {
			ids[client] = uuid.NewString()
		}
		return ids[client]
	}
	seams.session = func(context.Context, string) (*callStateBusiness.Session, error) { return s, nil }
	seams.actor = func(_ context.Context, id uuid.UUID) (*userModels.UserInfo, error) {
		u := &userModels.UserInfo{}
		u.UserDgraphInfo = dgraphStruct.DgraphUser{Uuid: id.String(), UserName: "Maya Chen", Uid: "0x1"}
		return u, nil
	}
	seams.writeChannel = func(_ context.Context, _ *userModels.UserInfo, in *postAdapter.InputCreateOrUpdatePostInfo, client string) (string, error) {
		writes = append(writes, written{where: "channel", client: client, post: in})
		return idFor(client), nil
	}
	seams.writeDM = func(_ context.Context, _ *userModels.UserInfo, in *chatAdapter.ChatInfo, client string) (string, error) {
		writes = append(writes, written{where: "dm", client: client, chat: in})
		return idFor(client), nil
	}
	seams.writeGroup = func(_ context.Context, _ *userModels.UserInfo, in *chatAdapter.ChatInfo, client string) (string, error) {
		writes = append(writes, written{where: "group", client: client, chat: in})
		return idFor(client), nil
	}
	seams.attach = func(_ context.Context, _ *callStateBusiness.Session, post uuid.UUID) (bool, error) {
		won := s.PostUUID == ""
		if won {
			s.PostUUID = post.String()
		}
		attached = append(attached, post)
		return won, nil
	}
	seams.declined = func(context.Context, string) (Declines, error) { return Declines{}, nil }
	// Nobody was rung unless a test says so (M9).
	seams.rung = func(context.Context, string) ([]string, error) { return nil, nil }
	seams.tellMissed = func(context.Context, notifyBusiness.Event) []notifyBusiness.Decision {
		t.Error("told of a missed call nobody was rung for")
		return nil
	}
	seams.noteMissed = func(context.Context, notificationBusiness.Notice, []notificationBusiness.NoticeRecipient) []string {
		return nil
	}
	published = nil
	seams.publish = func(_ context.Context, room string) { published = append(published, room) }
	return &writes, &attached
}

// published is the rooms told their call changed, as fake records them.
var published []string

func callIn(kind, id string) *callStateBusiness.Session {
	return &callStateBusiness.Session{ID: session, Kind: "huddle", Room: id, Resource: callStateBusiness.Ref{Kind: kind, ID: id}, Live: true, StartedAt: started}
}

func startedEvent() resourceEventBusiness.Event {
	return resourceEventBusiness.Event{
		Kind: resourceEventBusiness.CallStarted, Actor: resourceEventBusiness.Actor{UserUUID: maya},
		Data: map[string]string{"session": session, "kind": "huddle"},
	}
}

// A channel's call writes one post into the channel as whoever started it:
// a huddle, carrying the call's facts, written once by its client id, and
// the call takes it.
func TestAChannelsCallWritesItsPostAndTakesIt(t *testing.T) {
	s := callIn("channel", channel)
	writes, attached := fake(t, s)
	run(context.Background(), startedEvent())
	if len(*writes) != 1 || (*writes)[0].where != "channel" {
		t.Fatalf("writes: %+v", *writes)
	}
	w := (*writes)[0]
	if w.client != "call:"+session || w.post.ChannelUuid != channel || w.post.ChannelUUID.String() != channel || w.post.Kind != helpers.KindHuddle {
		t.Errorf("the post: %+v (client %q)", w.post, w.client)
	}
	var facts Facts
	if err := json.Unmarshal([]byte(w.post.System), &facts); err != nil || facts.Session != session || !facts.Started.Equal(started) || facts.Ended != nil {
		t.Errorf("the facts: %q, %v", w.post.System, err)
	}
	if w.post.HTMLText != "<p>Maya Chen started a call</p>" {
		t.Errorf("the words: %q", w.post.HTMLText)
	}
	if len(*attached) != 1 || s.PostUUID != (*attached)[0].String() {
		t.Errorf("attached %v, the call's post %q", *attached, s.PostUUID)
	}
	// Its people's apps learn the call has its post (and so its chat) now.
	if len(published) != 1 || published[0] != channel {
		t.Errorf("published %v", published)
	}

	// Again (a retry, or a second instance): the call has its post already.
	run(context.Background(), startedEvent())
	if len(*writes) != 1 {
		t.Errorf("a second post was written: %+v", *writes)
	}
}

// Two instances that raced both write and attach the same post: the
// durable write answers the client id's first post.
func TestARacedStartAttachesOnePost(t *testing.T) {
	s := callIn("channel", channel)
	writes, attached := fake(t, s)
	post(context.Background(), startedEvent(), s)
	other := *s
	other.PostUUID = ""
	post(context.Background(), startedEvent(), &other)
	if len(*writes) != 2 || len(*attached) != 2 || (*attached)[0] != (*attached)[1] {
		t.Errorf("writes %d, attached %v", len(*writes), *attached)
	}
	if len(published) != 1 {
		t.Errorf("the call was published %d times, want once, by the instance that attached", len(published))
	}
}

// A DM's call writes to the other person; a group's, into the group.
func TestADMsAndAGroupsCallWriteTheirPost(t *testing.T) {
	writes, _ := fake(t, callIn("dm", maya+" "+jonas))
	run(context.Background(), startedEvent())
	if len(*writes) != 1 || (*writes)[0].where != "dm" || (*writes)[0].chat.ToUuid != jonas || (*writes)[0].chat.Kind != helpers.KindHuddle {
		t.Errorf("a DM: %+v", *writes)
	}
	writes, _ = fake(t, callIn("group", "0123456789abcdef0123456789abcdef"))
	run(context.Background(), startedEvent())
	if len(*writes) != 1 || (*writes)[0].where != "group" || (*writes)[0].chat.GrpUuid != "0123456789abcdef0123456789abcdef" {
		t.Errorf("a group: %+v", *writes)
	}
}

// A meeting has no conversation, so no post; a write that fails leaves the
// call without one, and nothing is attached.
func TestNoPostForAMeetingOrAFailedWrite(t *testing.T) {
	writes, attached := fake(t, callIn("meeting", "m1"))
	run(context.Background(), startedEvent())
	if len(*writes) != 0 || len(*attached) != 0 {
		t.Errorf("a meeting: %+v %v", *writes, *attached)
	}
	s := callIn("channel", channel)
	_, attached = fake(t, s)
	seams.writeChannel = func(context.Context, *userModels.UserInfo, *postAdapter.InputCreateOrUpdatePostInfo, string) (string, error) {
		return "", errors.New("an announcement channel: only admins post")
	}
	run(context.Background(), startedEvent())
	if len(*attached) != 0 || s.PostUUID != "" {
		t.Errorf("a failed write attached %v", *attached)
	}
	if wants(resourceEventBusiness.Event{Kind: resourceEventBusiness.CallStarted, Data: map[string]string{"kind": "meeting"}}) {
		t.Error("a meeting's start is wanted")
	}
}

// When the call ends, its post's facts gain the end and the length, in a
// write of the facts alone: the card is never edited.
func TestTheCallsEndGoesOnItsPost(t *testing.T) {
	ended := started.Add(23*time.Minute + 5*time.Second)
	for _, c := range []struct{ kind, id, store string }{{"channel", channel, "post"}, {"dm", maya + " " + jonas, "chat"}, {"group", "0123456789abcdef0123456789abcdef", "chat"}} {
		s := callIn(c.kind, c.id)
		s.Live, s.EndedAt, s.PostUUID = false, &ended, uuid.NewString()
		fake(t, s)
		var store, id, system string
		seams.setPostFacts = func(_ context.Context, post, facts string) error { store, id, system = "post", post, facts; return nil }
		seams.setChatFacts = func(_ context.Context, chat, facts string) error { store, id, system = "chat", chat, facts; return nil }
		run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
		var facts Facts
		if err := json.Unmarshal([]byte(system), &facts); err != nil || store != c.store || id != s.PostUUID || facts.Ended == nil || !facts.Ended.Equal(ended) || facts.Seconds != 23*60+5 || facts.Session != session {
			t.Errorf("%s: %s %s %q, %v", c.kind, store, id, system, err)
		}
	}
	// A call that never got its post: nothing to write.
	s := callIn("channel", channel)
	s.Live, s.EndedAt = false, &ended
	fake(t, s)
	wrote := false
	seams.setPostFacts = func(context.Context, string, string) error { wrote = true; return nil }
	run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
	if wrote {
		t.Error("facts written for a call with no post")
	}
}

// slack-06's card: an ended call's post says who came (members' faces, at
// most FactsFaces, guests counted) and whether it was missed: nobody but its
// starter was ever in it.
func TestTheCallsEndSaysWhoCameAndAMissedCall(t *testing.T) {
	ended := started.Add(4 * time.Minute)
	person := func(user string) callStateBusiness.Person {
		return callStateBusiness.Person{Identity: "id-" + user, UserUUID: user, Name: user}
	}
	guest := callStateBusiness.Person{Identity: "guest-1", Name: "Kai", Guest: true}
	many := []callStateBusiness.Person{person(maya)}
	for i := 0; i < 9; i++ {
		many = append(many, person(fmt.Sprintf("44444444-4444-4444-8444-%012d", i)))
	}
	for _, c := range []struct {
		name   string
		people []callStateBusiness.Person
		came   []string
		count  int
		missed bool
	}{
		{"answered", []callStateBusiness.Person{person(maya), person(jonas), guest}, []string{maya, jonas}, 3, false},
		{"missed", []callStateBusiness.Person{person(maya)}, []string{maya}, 1, true},
		{"only a guest besides", []callStateBusiness.Person{person(maya), guest}, []string{maya}, 2, false},
		{"ten people", many, nil, 10, false},
	} {
		s := callIn("dm", maya+" "+jonas)
		s.Live, s.EndedAt, s.PostUUID, s.StartedBy, s.People = false, &ended, uuid.NewString(), maya, c.people
		fake(t, s)
		var system string
		seams.setChatFacts = func(_ context.Context, _, facts string) error { system = facts; return nil }
		run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
		var facts Facts
		if err := json.Unmarshal([]byte(system), &facts); err != nil {
			t.Fatalf("%s: %q, %v", c.name, system, err)
		}
		if c.came == nil && len(facts.Came) != FactsFaces {
			t.Errorf("%s: %d faces kept, want the first %d", c.name, len(facts.Came), FactsFaces)
		}
		// Each face carries its name as the call knew it, so the card draws
		// it without a lookup per person.
		var came []string
		for _, f := range facts.Came {
			came = append(came, f.UUID)
			if f.Name != f.UUID {
				t.Errorf("%s: face %s is named %q, want its name in the call", c.name, f.UUID, f.Name)
			}
		}
		if c.came != nil && strings.Join(came, ",") != strings.Join(c.came, ",") {
			t.Errorf("%s: came %v, want %v", c.name, came, c.came)
		}
		if facts.People != c.count || facts.Missed != c.missed {
			t.Errorf("%s: people %d missed %v, want %d %v", c.name, facts.People, facts.Missed, c.count, c.missed)
		}
		// slack-06 H2: the card says who started the call, so a missed card
		// offers "Call back" to the people it rang and "Call again" to its
		// starter, never "Call back" to the starter.
		if facts.By != maya {
			t.Errorf("%s: by %q, want the starter %q", c.name, facts.By, maya)
		}
	}
}

// slack-06 H2: an ended call's post says who declined it, first declined
// first, at most FactsFaces, named; a call nobody declined says nothing of it,
// and one whose declines can't be read still gets its end.
func TestTheCallsEndSaysWhoDeclined(t *testing.T) {
	ended := started.Add(time.Minute)
	ana := Face{UUID: "55555555-5555-4555-8555-555555555555", Name: "Ana"}
	many := []Face{{UUID: jonas, Name: "Jonas"}}
	for i := 0; i < 9; i++ {
		many = append(many, Face{UUID: fmt.Sprintf("66666666-6666-4666-8666-%012d", i), Name: fmt.Sprintf("P%d", i)})
	}
	for _, c := range []struct {
		name     string
		declined []Face
		err      error
		want     []Face
	}{
		{"two declined", []Face{{UUID: jonas, Name: "Jonas"}, ana}, nil, []Face{{UUID: jonas, Name: "Jonas"}, ana}},
		{"nobody declined", nil, nil, nil},
		{"ten declined", many, nil, many[:FactsFaces]},
		{"the declines can't be read", nil, errors.New("down"), nil},
	} {
		s := callIn("dm", maya+" "+jonas)
		s.Live, s.EndedAt, s.PostUUID, s.StartedBy = false, &ended, uuid.NewString(), maya
		s.People = []callStateBusiness.Person{{Identity: "id-maya", UserUUID: maya, Name: "Maya"}}
		fake(t, s)
		asked := ""
		seams.declined = func(_ context.Context, id string) (Declines, error) {
			asked = id
			return Declines{Faces: c.declined}, c.err
		}
		var system string
		seams.setChatFacts = func(_ context.Context, _, facts string) error { system = facts; return nil }
		run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
		var facts Facts
		if err := json.Unmarshal([]byte(system), &facts); err != nil || facts.Ended == nil {
			t.Fatalf("%s: the end wasn't written: %q, %v", c.name, system, err)
		}
		if asked != session {
			t.Errorf("%s: the declines read were call %q's, want %q's", c.name, asked, session)
		}
		if fmt.Sprint(facts.Declined) != fmt.Sprint(c.want) {
			t.Errorf("%s: declined %v, want %v", c.name, facts.Declined, c.want)
		}
		if c.want == nil && strings.Contains(system, "declined") {
			t.Errorf("%s: the facts name declines nobody made: %s", c.name, system)
		}
	}
}

// repairable answers the session as the sweep would, live, without a post,
// not refused, and keeps what the sweep noted (CHAT-LEAD-2's review: the sink
// runs once, so a write that failed is the sweep's).
func repairable(t *testing.T, s *callStateBusiness.Session) *[]string {
	t.Helper()
	var noted []string
	refused := false
	seams.postless = func(context.Context, time.Time, int, int) ([]string, error) {
		if s.PostUUID != "" || refused {
			return nil, nil
		}
		return []string{s.ID}, nil
	}
	seams.noteTry = func(_ context.Context, _ string, r bool) error {
		if r {
			refused = true
			noted = append(noted, "refused")
		} else {
			noted = append(noted, "try")
		}
		return nil
	}
	return &noted
}

// A call whose post wasn't written (a hiccup, or a restart between the start
// and the sink) gets it from the sweep, as its starter, once.
func TestTheSweepWritesACallsMissingPost(t *testing.T) {
	ctx := context.Background()
	s := callIn("channel", channel)
	s.StartedBy = maya
	writes, attached := fake(t, s)
	noted := repairable(t, s)
	write := seams.writeChannel
	seams.writeChannel = func(context.Context, *userModels.UserInfo, *postAdapter.InputCreateOrUpdatePostInfo, string) (string, error) {
		return "", errors.New("the graph is away")
	}
	if err := repair(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*attached) != 0 || len(*noted) != 1 || (*noted)[0] != "try" {
		t.Fatalf("a hiccup: attached %v, noted %v", *attached, *noted)
	}
	seams.writeChannel = write
	if err := repair(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*writes) != 1 || (*writes)[0].client != "call:"+session || len(*attached) != 1 || s.PostUUID == "" {
		t.Fatalf("the repair: writes %+v, attached %v", *writes, *attached)
	}
	if err := repair(ctx); err != nil || len(*writes) != 1 {
		t.Errorf("a third pass wrote again: %+v, %v", *writes, err)
	}
}

// A starter who may not post there is refused for good: the sweep tries once,
// records the refusal, and never asks again.
func TestTheSweepRecordsARefusalOnce(t *testing.T) {
	ctx := context.Background()
	s := callIn("channel", channel)
	s.StartedBy = maya
	fake(t, s)
	noted := repairable(t, s)
	tried := 0
	seams.writeChannel = func(context.Context, *userModels.UserInfo, *postAdapter.InputCreateOrUpdatePostInfo, string) (string, error) {
		tried++
		return "", &sendBusiness.Rejection{Status: 403, Msg: "Only admins post in this channel"}
	}
	for i := 0; i < 3; i++ {
		if err := repair(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if tried != 1 || len(*noted) != 1 || (*noted)[0] != "refused" {
		t.Errorf("tried %d, noted %v", tried, *noted)
	}
}

// missedTold is what a call's end asked of the ring and the missed call's door.
type missedTold struct {
	ringAsked []string
	events    []notifyBusiness.Event
	notices   []notificationBusiness.Notice
	inbox     [][]notificationBusiness.NoticeRecipient
	facts     []Facts // the end's post facts written
	// How many times the declines were read: once a call, shared by its
	// card and its missed call (declinesOnce).
	declinesAsked int
}

// missedEnd ends a call in kind/id, started by maya at started and over four
// minutes later, that people came to, whose ring told rung, and that declined
// declined; it answers what the end asked.
func missedEnd(t *testing.T, kind, id string, people []callStateBusiness.Person, rung []string, declined []Face) *missedTold {
	t.Helper()
	return missedEndWith(t, kind, id, people, rung, declined, nil)
}

// missedEndWith is missedEnd whose declines read answers declinesErr.
func missedEndWith(t *testing.T, kind, id string, people []callStateBusiness.Person, rung []string, declined []Face, declinesErr error) *missedTold {
	t.Helper()
	d := Declines{Faces: declined}
	for _, f := range declined {
		d.IDs = append(d.IDs, f.UUID)
	}
	return missedEndBy(t, kind, id, people, rung, func(context.Context, string) (Declines, error) { return d, declinesErr })
}

// missedEndBy is missedEnd whose declines are read by declined.
func missedEndBy(t *testing.T, kind, id string, people []callStateBusiness.Person, rung []string, declined func(context.Context, string) (Declines, error)) *missedTold {
	t.Helper()
	ended := started.Add(4 * time.Minute)
	s := callIn(kind, id)
	s.Live, s.EndedAt, s.PostUUID, s.StartedBy, s.People = false, &ended, uuid.NewString(), maya, people
	fake(t, s)
	got := &missedTold{}
	seams.declined = func(ctx context.Context, session string) (Declines, error) {
		got.declinesAsked++
		return declined(ctx, session)
	}
	seams.rung = func(_ context.Context, event string) ([]string, error) {
		got.ringAsked = append(got.ringAsked, event)
		return rung, nil
	}
	seams.tellMissed = func(_ context.Context, ev notifyBusiness.Event) []notifyBusiness.Decision {
		got.events = append(got.events, ev)
		var ds []notifyBusiness.Decision
		for _, who := range ev.Within {
			ds = append(ds, notifyBusiness.Decision{UserID: who, Cause: ev.Cause, To: []notifyBusiness.Delivery{notifyBusiness.ToInbox, notifyBusiness.ToPush}})
		}
		return ds
	}
	seams.noteMissed = func(_ context.Context, n notificationBusiness.Notice, to []notificationBusiness.NoticeRecipient) []string {
		got.notices, got.inbox = append(got.notices, n), append(got.inbox, to)
		return nil
	}
	wrote := func(_ context.Context, _, facts string) error {
		var f Facts
		if err := json.Unmarshal([]byte(facts), &f); err != nil {
			t.Fatalf("the end's facts %q: %v", facts, err)
		}
		got.facts = append(got.facts, f)
		return nil
	}
	seams.setPostFacts, seams.setChatFacts = wrote, wrote
	run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
	return got
}

func person(user, device string) callStateBusiness.Person {
	return callStateBusiness.Person{Identity: user + "-" + device, UserUUID: user, Name: user}
}

// M9: when a channel's call ends, those its ring told who never came hear
// once that they missed it, through business/Notify's door (cause
// chat.call.missed, named by the call): its starter never, someone who came
// on another device never, someone who declined it never. Their inbox items
// are one write for all of them, each named by the call (call.missed:<session>).
func TestAMissedCallTellsWhomItRangWhoNeverCame(t *testing.T) {
	ann, bo, cy := "55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777"
	// jonas rang on his phone and came on his laptop.
	got := missedEnd(t, "channel", channel, []callStateBusiness.Person{person(maya, "web"), person(jonas, "laptop")}, []string{jonas, ann, bo, cy, maya}, []Face{{UUID: cy, Name: "Cy"}})
	if want := []string{"channel_call:" + channel + ":" + session}; fmt.Sprint(got.ringAsked) != fmt.Sprint(want) {
		t.Fatalf("the ring read %v, want %v", got.ringAsked, want)
	}
	if len(got.events) != 1 {
		t.Fatalf("told %d times, want once: %+v", len(got.events), got.events)
	}
	ev := got.events[0]
	if ev.ID != "missed_call:"+session || ev.Cause != notifyBusiness.CauseCallMissed || ev.Actor != maya ||
		ev.Place != (notifyBusiness.Place{Kind: notifyBusiness.PlaceChannel, ID: channel}) || fmt.Sprint(ev.Within) != fmt.Sprint([]string{ann, bo}) {
		t.Errorf("the event %+v, want missed_call:%s by maya in the channel, within [ann bo]", ev, session)
	}
	if len(got.notices) != 1 || len(got.inbox[0]) != 2 {
		t.Fatalf("inbox writes %+v to %+v, want one write for ann and bo", got.notices, got.inbox)
	}
	n := got.notices[0]
	if n.Kind != "call.missed" || n.ResourceKind != "channel" || n.ResourceUUID != channel || n.DedupKey != "call.missed:"+session ||
		n.Data["session"] != session || n.Data["by"] != maya || n.Data["seconds"] != "240" || n.Email != "" {
		t.Errorf("the notice %+v", n)
	}
	for _, r := range got.inbox[0] {
		if !r.InboxOnly || (r.UserUUID != ann && r.UserUUID != bo) {
			t.Errorf("inbox recipient %+v: want ann or bo, inbox alone (the door pushed them)", r)
		}
	}
}

// A DM's or a group's call is the conversation's: its ring is the chat's, and
// its items are the conversation's.
func TestADMsMissedCallIsTheConversations(t *testing.T) {
	grp := uuid.NewString()
	for _, kind := range []string{"dm", "group"} {
		got := missedEnd(t, kind, grp, []callStateBusiness.Person{person(maya, "web")}, []string{jonas}, nil)
		if len(got.events) != 1 || got.ringAsked[0] != "chat_call:"+grp+":"+session || got.events[0].Within[0] != jonas {
			t.Fatalf("%s: ring %v, told %+v", kind, got.ringAsked, got.events)
		}
		if p := got.events[0].Place; p.ID != grp || (kind == "dm") != (p.Kind == notifyBusiness.PlaceDM) {
			t.Errorf("%s: place %+v", kind, p)
		}
		if len(got.notices) != 1 || got.notices[0].ResourceKind != "conversation" || got.notices[0].ResourceUUID != grp {
			t.Errorf("%s: notices %+v", kind, got.notices)
		}
	}
}

// V-1443: who missed a call is read against every decline, not the card's
// few faces: when more people decline a group call than its card has faces
// for, none of them is told they missed it (the 9th and later were), someone
// rung who neither came nor declined still is, and the card still names only
// the first FactsFaces decliners, first declined first. The declines are
// read once, for both, and only the card's are named.
func TestAGroupCallsLateDeclinersAreNotToldTheyMissedIt(t *testing.T) {
	var ring []string
	var stored []uuid.UUID
	shown := map[string]userDomain.UserDisplay{}
	for i := 0; i < FactsFaces+2; i++ {
		id := uuid.New()
		stored, ring = append(stored, id), append(ring, id.String())
		shown[id.String()] = userDomain.UserDisplay{Display: fmt.Sprintf("Decliner %d", i)}
	}
	ann, grp := "55555555-5555-4555-8555-555555555555", uuid.NewString()
	ring = append(ring, ann, maya)
	old := declineReads
	t.Cleanup(func() { declineReads = old })
	declineReads.ids = func(context.Context, uuid.UUID) ([]uuid.UUID, error) { return stored, nil }
	declineReads.names = func(_ context.Context, ids []string) (map[string]userDomain.UserDisplay, error) {
		if len(ids) > FactsFaces {
			t.Errorf("named %d decliners, want the card's %d at most", len(ids), FactsFaces)
		}
		out := map[string]userDomain.UserDisplay{}
		for _, id := range ids {
			if n, ok := shown[id]; ok {
				out[id] = n
			}
		}
		return out, nil
	}
	got := missedEndBy(t, "group", grp, []callStateBusiness.Person{person(maya, "web")}, ring, readDeclines)
	if got.declinesAsked != 1 {
		t.Errorf("the declines were read %d times, want once for the card and the missed call", got.declinesAsked)
	}
	var told []string
	for _, ev := range got.events {
		told = append(told, ev.Within...)
	}
	if len(told) != 1 || told[0] != ann {
		t.Errorf("%d declined: told %v, want only %s", len(stored), told, ann)
	}
	if len(got.facts) != 1 || len(got.facts[0].Declined) != FactsFaces || got.facts[0].Declined[0].UUID != ring[0] || got.facts[0].Declined[FactsFaces-1].UUID != ring[FactsFaces-1] {
		t.Errorf("the card's declined faces %+v, want the first %d", got.facts, FactsFaces)
	}
}

// V-1367: when the call's declines can't be read, nobody hears it was
// missed: those who declined can't be told from those who never came, and
// telling a decliner they missed a call is wrong. (The end's post goes
// without the declines, TestTheCallsEndSaysWhoDeclined.)
func TestAMissedCallWhoseDeclinesCantBeReadTellsNobody(t *testing.T) {
	ann := "55555555-5555-4555-8555-555555555555"
	got := missedEndWith(t, "channel", channel, []callStateBusiness.Person{person(maya, "web")}, []string{jonas, ann, maya}, nil, errors.New("declines unreadable"))
	if len(got.events) != 0 || len(got.notices) != 0 {
		t.Errorf("a failed declines read told %+v and wrote notices %+v, want nobody told", got.events, got.notices)
	}
	if got.declinesAsked != 1 {
		t.Errorf("the declines were read %d times, want once for the card and the missed call", got.declinesAsked)
	}
}

// A call everyone it rang came to tells nobody; a meeting rings no
// conversation, so nothing is read; a ring that can't be read tells nobody.
func TestACallNobodyMissedTellsNobody(t *testing.T) {
	got := missedEnd(t, "channel", channel, []callStateBusiness.Person{person(maya, "web"), person(jonas, "phone")}, []string{jonas, maya}, nil)
	if len(got.ringAsked) != 1 || len(got.events) != 0 || len(got.notices) != 0 {
		t.Errorf("everyone came: ring %v, told %+v, notices %+v", got.ringAsked, got.events, got.notices)
	}
	got = missedEnd(t, "meeting", uuid.NewString(), []callStateBusiness.Person{person(maya, "web")}, []string{jonas}, nil)
	if len(got.ringAsked) != 0 || len(got.events) != 0 {
		t.Errorf("a meeting: ring %v, told %+v", got.ringAsked, got.events)
	}
	ended := started.Add(time.Minute)
	s := callIn("channel", channel)
	s.Live, s.EndedAt, s.StartedBy, s.People = false, &ended, maya, []callStateBusiness.Person{person(maya, "web")}
	fake(t, s)
	seams.rung = func(context.Context, string) ([]string, error) {
		return []string{jonas}, errors.New("the store is away")
	}
	run(context.Background(), resourceEventBusiness.Event{Kind: resourceEventBusiness.CallEnded, Data: map[string]string{"session": session, "kind": "huddle"}})
}

// V-1419: a channel call that named nobody rang nobody, so its end tells
// nobody it was missed: its ring is read once and is empty.
func TestAChannelCallThatRangNobodyTellsNobodyItWasMissed(t *testing.T) {
	got := missedEnd(t, "channel", channel, []callStateBusiness.Person{person(maya, "web")}, nil, nil)
	if len(got.ringAsked) != 1 || len(got.events) != 0 || len(got.notices) != 0 {
		t.Errorf("an empty ring: ring %v, told %+v, notices %+v", got.ringAsked, got.events, got.notices)
	}
}
