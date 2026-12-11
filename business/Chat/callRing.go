package business

// A DM's or a small group's call rings its people (slack-06, head H2 "Ring
// in DMs"): when the call starts (call.started, from business/CallState),
// each person it rings is told on their own activity topic, so every device
// they have open rings at once, until ring_until, until they join or say no
// (POST /calls/{session_id}/decline), or until the call ends. The push, the
// desktop notice and the email of callStartedPush.go stay as they are: this
// rings an open app, they reach a closed one.
//
// Who is rung (whoRings): the conversation's people but the caller, never a
// bot (V-126), never an external guest, never someone deactivated; a group
// of more than RingGroupMax people (its guests count, its bots don't) rings
// nobody (the push alone). Someone the conversation's push wouldn't reach now
// (muted there, or paused) is rung quietly: their devices show the call
// without a tone.
//
// A channel's call rings nobody by itself: only whom its door names
// (V-1436, RingAgain with Invited), by the ring again's rule.
//
// Nothing is stored: the end stops whoever whoRings answers then, the
// starter too (a ring again may have rung them once they left), so someone
// who joined the conversation during the call hears a stop that matches no
// ring, which their app passes over; someone who left it stops at ring_until.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/google/uuid"
)

const (
	// RingFor is how long a call rings: ring_until is its start and this.
	RingFor = 30 * time.Second
	// RingGroupMax is the most people a group may have for its calls to
	// ring; a bigger group's call is told by the push alone.
	RingGroupMax = 8
	// RingAgainMax is how many times someone in a call may ring its people
	// again (POST /calls/{session_id}/ring).
	RingAgainMax = 3
	// InviteMax is how many people one invite to a channel's call names:
	// with its asker, a group whoRings still rings (RingGroupMax).
	InviteMax = RingGroupMax - 1
)

var (
	// ErrStillRinging is a ring again while the call's last ring still rings.
	ErrStillRinging = errors.New("chat: the call is still ringing")
	// ErrRingLimit is a ring again past RingAgainMax.
	ErrRingLimit = errors.New("chat: the call was rung again as often as it may be")
)

// ringState is what a call's rings have been: until when the last one rings,
// and how many times it was rung again.
type ringState struct {
	Until time.Time
	Again int
}

// RingingCall is a DM's or group's call going on, as Call State reads it, for
// a ring again: its session, conversation, start, and the people in it now.
type RingingCall struct {
	Session, Kind, Resource string
	// StartedBy is who started the call: a channel call's invite by them
	// says they started it, anyone else's that they invite (CR-586 NOTE 1).
	StartedBy string
	StartedAt time.Time
	InCall    []string
	// Invited is whom a channel's call rings (V-1436): its door names them,
	// as a channel rings nobody by itself. A DM's or group's rings its people.
	Invited []string
}

// invite is what a channel call's ring reads and tells through: of whom it
// names, the channel's members (among), the router's notice (tell: who of
// them its push reaches now), and the ring (ring). Seams for its tests.
var invite = struct {
	among func(ctx context.Context, channel string, ids []uuid.UUID) ([]*dgraphStruct.DgraphUser, error)
	tell  func(ctx context.Context, ring, channel string, from *dgraphStruct.DgraphUser, named, first []string, started bool) []string
	ring  func(from *dgraphStruct.DgraphUser, session string, where mqttStruct.CallRingResource, whom []rung, until time.Time, teller string)
}{among: conversationDomain.ChannelPeopleAmong, tell: channelBusiness.TellCallInvite, ring: ringPeople}

// rings is each ringing call's ringState, and whom its rings again rang
// since they last declined, in memory, as the sinks hold theirs. A restart
// forgets it: a ring again then reads the call's first ring from its start
// and counts its rings again from none, so at most RingAgainMax more.
var rings = struct {
	sync.Mutex
	m map[string]*ringMemo
}{m: map[string]*ringMemo{}}

type ringMemo struct {
	ringState
	rungAgain map[string]bool
	// rang is whom a channel's call rang at all: its end stops them.
	rang map[string]bool
}

// forgetRingsAfter is how long past its last ring a call's memo is kept
// when its end was never heard.
const forgetRingsAfter = time.Hour

// remember notes that the call session rings until then, and, for a ring
// again (again), whom; it forgets every memo long past its last ring. The
// caller holds rings' lock.
func remember(session string, st ringState, again []rung, now time.Time) {
	memo := rings.m[session]
	if memo == nil {
		memo = &ringMemo{rungAgain: map[string]bool{}}
		rings.m[session] = memo
	}
	memo.ringState = st
	for _, r := range again {
		memo.rungAgain[strings.ToLower(r.UUID)] = true
	}
	for id, m := range rings.m {
		if now.Sub(m.Until) > forgetRingsAfter {
			delete(rings.m, id)
		}
	}
}

// forgetRings forgets a call's rings, at its end.
func forgetRings(session string) {
	rings.Lock()
	delete(rings.m, session)
	rings.Unlock()
}

// DeclinesRingAgain is whether user's decline of the call session answers a
// ring again that rang them (their first decline is told anyway), and then
// it no longer does: a repeat tells nobody again.
func DeclinesRingAgain(session, user string) bool {
	rings.Lock()
	defer rings.Unlock()
	memo := rings.m[session]
	key := strings.ToLower(user)
	if memo == nil || !memo.rungAgain[key] {
		return false
	}
	delete(memo.rungAgain, key)
	return true
}

// RingAgain rings again, at now, the people of the call c who aren't in it,
// for asker, someone in it (Call State's MayRingAgain): whoever whoRings
// answers, a decliner too, since ringing again is the asker's own ask. Each
// rings until RingFor from now, and the asker is told who ("ringing"). It
// answers how many it rang: none, uncounted, when everyone is in already;
// ErrStillRinging while the last ring rings, and ErrRingLimit after
// RingAgainMax.
//
// A channel's call rings by the same rule only whom c.Invited names
// (V-1436): of them, the channel's members (one read), as whoRings keeps
// them. Its first invite is its first ring; each after is a ring again. The
// router tells them (TellCallInvite, cause chat.call with them as Mentions,
// so its preference step decides who hears) and the ring is loud for whom
// its plan pushes to now, each invite (TellLoud), as a DM's ring again is
// (loudNow). A group's mention or a team is no one's uuid, nor a
// member: it names nobody.
func RingAgain(ctx context.Context, c RingingCall, asker string, now time.Time) (int, error) {
	channel := c.Kind == "channel"
	people, err := ringable(ctx, c, asker)
	if err != nil {
		return 0, err
	}
	from := personOf(people, asker)
	if from == nil {
		return 0, nil
	}
	var loud []string
	if !channel {
		loud = loudNow(ctx, c.Resource, asker)
	}
	in := make(map[string]bool, len(c.InCall))
	for _, id := range c.InCall {
		in[strings.ToLower(id)] = true
	}
	var out []rung
	for _, r := range whoRings(people, asker, loud) {
		if !in[strings.ToLower(r.UUID)] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return 0, nil
	}
	until := now.Add(RingFor)
	rings.Lock()
	st := ringState{Until: c.StartedAt.Add(RingFor)}
	memo := rings.m[c.Session]
	if memo != nil {
		st = memo.ringState
	} else if channel {
		st = ringState{} // its start rang nobody
	}
	if err := mayRingAgain(st, now); err != nil {
		rings.Unlock()
		return 0, err
	}
	next, again := ringState{Until: until, Again: st.Again + 1}, out
	var first []string // a channel's: whom no ring of its call rang yet
	if channel {
		if memo == nil {
			next, again = ringState{Until: until}, nil // its first ring
		}
		first = rangFirst(c.Session, out)
	}
	remember(c.Session, next, again, now)
	rings.Unlock()
	if channel {
		ids := make([]string, len(out))
		for i, r := range out {
			ids[i] = r.UUID
		}
		pushed := invite.tell(ctx, resourceEventBusiness.CallRingID(c.Kind, c.Resource, c.Session), c.Resource, from, ids, first,
			strings.EqualFold(asker, c.StartedBy))
		for i := range out {
			out[i].Quiet = !slices.ContainsFunc(pushed, func(p string) bool { return strings.EqualFold(p, out[i].UUID) })
		}
	}
	invite.ring(from, c.Session, mqttStruct.CallRingResource{Kind: c.Kind, UUID: c.Resource}, out, until, asker)
	return len(out), nil
}

// ringable is whom the call c may ring, the asker among them: a DM's or
// group's people, or of whom a channel's call invites (uuids only, deduped),
// those the channel has as members.
func ringable(ctx context.Context, c RingingCall, asker string) ([]*dgraphStruct.DgraphUser, error) {
	if c.Kind != "channel" {
		return conversationDomain.PeopleOf(ctx, c.Resource)
	}
	var ids []uuid.UUID
	for _, s := range append([]string{asker}, c.Invited...) {
		if id, err := uuid.Parse(s); err == nil && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return invite.among(ctx, c.Resource, ids)
}

// rangFirst notes that a channel's call session rings out, and answers whom
// of them no ring of it rang before (its end stops them all, and each is
// emailed once). The caller holds rings' lock.
func rangFirst(session string, out []rung) []string {
	memo := rings.m[session]
	if memo == nil {
		memo = &ringMemo{rungAgain: map[string]bool{}}
		rings.m[session] = memo
	}
	if memo.rang == nil {
		memo.rang = map[string]bool{}
	}
	var first []string
	for _, r := range out {
		if key := strings.ToLower(r.UUID); !memo.rang[key] {
			memo.rang[key] = true
			first = append(first, r.UUID)
		}
	}
	return first
}

// RangInChannel is whether a ring of the channel call session rang user, so
// they may decline it (CR-586 F2): a channel rings nobody by itself, only
// whom its invites name. Its memo, in memory: a restart forgets it, but by
// then the ring has stopped (its ring_until), so a late decline has nothing
// to answer.
func RangInChannel(session, user string) bool {
	rings.Lock()
	defer rings.Unlock()
	memo := rings.m[session]
	return memo != nil && memo.rang[strings.ToLower(user)]
}

// mayRingAgain is whether a call whose rings have been st may ring again at
// now: never past RingAgainMax (the answer that holds), nor while its last
// ring rings. Pure.
func mayRingAgain(st ringState, now time.Time) error {
	if st.Again >= RingAgainMax {
		return ErrRingLimit
	}
	if now.Before(st.Until) {
		return ErrStillRinging
	}
	return nil
}

func init() {
	resourceEventBusiness.Sinks.Register(resourceEventBusiness.Sink{Name: "chat.call.ring", Wants: chatCallStarted, Run: ringChatPeople})
	resourceEventBusiness.Sinks.Register(resourceEventBusiness.Sink{Name: "chat.call.ring.stop", Wants: chatCallRingStops, Run: stopChatRing})
}

// rung is one person a call rings, and whether without a tone.
type rung struct {
	UUID    string
	Name    string
	Profile string
	Quiet   bool
}

// whoRings is who a call in a conversation of these people rings when caller
// starts it, in the conversation's order: everyone but the caller, bots,
// external guests and anyone deactivated, and nobody at all in a
// conversation of more than RingGroupMax people (guests count, bots don't).
// Those not in loud (who the conversation's push reaches now) are rung
// quietly. Pure.
func whoRings(people []*dgraphStruct.DgraphUser, caller string, loud []string) []rung {
	live := make([]*dgraphStruct.DgraphUser, 0, len(people))
	n := 0 // the conversation's people: a guest is one, a bot isn't
	for _, p := range people {
		if p != nil && p.Uuid != "" && !helpers.IsSoftDeleted(p.DeletedAt) {
			live = append(live, p)
			if !p.IsBot {
				n++
			}
		}
	}
	if n > RingGroupMax {
		return nil
	}
	heard := make(map[string]bool, len(loud))
	for _, id := range loud {
		heard[strings.ToLower(id)] = true
	}
	var out []rung
	for _, p := range live {
		if strings.EqualFold(p.Uuid, caller) || p.IsBot || p.IsExternal {
			continue
		}
		profile := ""
		if p.ProfileKey != nil {
			profile = *p.ProfileKey
		}
		out = append(out, rung{UUID: p.Uuid, Name: p.DisplayName(), Profile: profile, Quiet: !heard[strings.ToLower(p.Uuid)]})
	}
	return out
}

// chatCallRingStops is what stops a DM's, a group's or a channel's call
// ringing: someone joining it, or its end. Pure.
func chatCallRingStops(e resourceEventBusiness.Event) bool {
	return (e.Kind == resourceEventBusiness.CallJoined || e.Kind == resourceEventBusiness.CallEnded) &&
		(e.ResourceKind == "dm" || e.ResourceKind == "group" || e.ResourceKind == "channel")
}

// ringChatPeople rings the people of a DM's or group's call that just
// started, each on their own activity topic, as its caller is named in the
// conversation.
func ringChatPeople(ctx context.Context, e resourceEventBusiness.Event) {
	caller, session := e.Actor.UserUUID, e.Data["session"]
	if caller == "" || session == "" {
		return
	}
	people, err := conversationDomain.PeopleOf(ctx, e.ResourceUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Chat could not read who is in %s to ring them: %+v", e.ResourceUUID, err)
		return
	}
	from := personOf(people, caller)
	if from == nil {
		// Someone outside the conversation (in by a call's invite) rings nobody.
		return
	}
	whom := whoRings(people, caller, loudNow(ctx, e.ResourceUUID, caller))
	if len(whom) == 0 {
		return
	}
	started := e.At
	if t, err := time.Parse(time.RFC3339Nano, e.Data["started_at"]); err == nil {
		started = t
	}
	until := started.Add(RingFor)
	rings.Lock()
	remember(session, ringState{Until: until}, nil, time.Now())
	rings.Unlock()
	ringPeople(from, session, mqttStruct.CallRingResource{Kind: e.ResourceKind, UUID: e.ResourceUUID}, whom, until, caller)
}

// personOf is the one of people with the id who, or nil. Pure.
func personOf(people []*dgraphStruct.DgraphUser, who string) *dgraphStruct.DgraphUser {
	for _, p := range people {
		if p != nil && strings.EqualFold(p.Uuid, who) {
			return p
		}
	}
	return nil
}

// ringPeople rings each of whom on their own activity topic until then, as
// from calls them in the conversation where, and tells teller (who rings)
// whom it rings, so their call can show each one's answer.
func ringPeople(from *dgraphStruct.DgraphUser, session string, where mqttStruct.CallRingResource, whom []rung, until time.Time, teller string) {
	caller := mqttStruct.CallRingPerson{UUID: from.Uuid, Name: from.DisplayName()}
	if from.ProfileKey != nil {
		caller.Profile = *from.ProfileKey
	}
	ring := mqttStruct.MqttCallRing{State: mqttStruct.CallRingRing, Session: session, RingUntil: &until, Caller: &caller, Resource: &where}
	told := make([]mqttStruct.CallRingPerson, 0, len(whom))
	var loud, quiet []string
	for _, r := range whom {
		if r.Quiet {
			quiet = append(quiet, helpers.GetMqttTopicForUserActivity(r.UUID))
		} else {
			loud = append(loud, helpers.GetMqttTopicForUserActivity(r.UUID))
		}
		told = append(told, mqttStruct.CallRingPerson{UUID: r.UUID, Name: r.Name, Profile: r.Profile, Quiet: r.Quiet})
	}
	// One publish per kind of ring, not one per person: the loud ring and the
	// quiet one differ only in Quiet.
	if len(loud) > 0 {
		ring.Quiet = false
		mqttBusiness.PublishToTopics(loud, mqttStruct.MESSAGE_CALL_RING, ring)
	}
	if len(quiet) > 0 {
		ring.Quiet = true
		mqttBusiness.PublishToTopics(quiet, mqttStruct.MESSAGE_CALL_RING, ring)
	}
	mqttBusiness.PublishMessageToUser(teller, mqttStruct.MESSAGE_CALL_RING, mqttStruct.MqttCallRing{State: mqttStruct.CallRingRinging, Session: session, RingUntil: &until, People: told})
}

// loudNow is who of the conversation grp's people its call's push reaches
// now: the router's plan of the call (business/Notify, cause chat.call: those
// who hear everything there), and of them those it doesn't hold (pause, quiet
// hours, focus time), so the ring is loud for whom the call's push is sent
// now. A VIP's call passes a hold, as its push does. Nobody when the plan
// can't be made: everyone is rung, quietly.
func loudNow(ctx context.Context, grp, caller string) []string {
	ds, err := notifyBusiness.Notices.Plan(ctx, notifyBusiness.Event{Cause: notifyBusiness.CauseCall, Actor: caller,
		Place: notifyBusiness.Place{Kind: notifyBusiness.PlaceDM, ID: grp}})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Chat could not plan who in %s hears its calls now, so it rings quietly: %+v", grp, err)
		return nil
	}
	return notifyBusiness.Pushed(ds)
}

// stopChatRing stops a DM's or group's call ringing: whoever joined it, on
// every device, but for its starter's first join, which started it (nothing
// had rung them; a ring again may ring them once they left, so their join
// back stops it), or, at its end, everyone it may have rung, its starter too.
//
// A channel's call stops only whom its invites rang (rangFirst's memo, so a
// call nobody invited to reads nothing); after a restart, at ring_until.
func stopChatRing(ctx context.Context, e resourceEventBusiness.Event) {
	session := e.Data["session"]
	id, err := uuid.Parse(session)
	if err != nil {
		return
	}
	if e.ResourceKind == "channel" {
		stopInvited(e, session)
		return
	}
	s, err := callStateModel.SessionByID(ctx, id)
	if err != nil || s == nil {
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/Chat could not read call %s to stop its ring: %+v", session, err)
		}
		return
	}
	starter := ""
	if s.StartedBy != nil {
		starter = s.StartedBy.String()
	}
	if e.Kind == resourceEventBusiness.CallJoined {
		if who := e.Actor.UserUUID; who != "" && (!strings.EqualFold(who, starter) || e.Data["rejoin"] == "true") {
			stopRinging(who, session)
		}
		return
	}
	forgetRings(session)
	people, err := conversationDomain.PeopleOf(ctx, e.ResourceUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Chat could not read who is in %s to stop its call's ring: %+v", e.ResourceUUID, err)
		return
	}
	var topics []string
	for _, r := range whoRings(people, "", nil) {
		topics = append(topics, helpers.GetMqttTopicForUserActivity(r.UUID))
	}
	if len(topics) > 0 {
		mqttBusiness.PublishToTopics(topics, mqttStruct.MESSAGE_CALL_RING, mqttStruct.MqttCallRing{State: mqttStruct.CallRingStop, Session: session})
	}
}

// stopInvited stops a channel's call ringing: whoever joined it, of those
// its invites rang, or at its end all of them; the memo goes with the end.
func stopInvited(e resourceEventBusiness.Event, session string) {
	rings.Lock()
	var whom []string
	if memo := rings.m[session]; memo != nil {
		for id := range memo.rang {
			if e.Kind == resourceEventBusiness.CallEnded || strings.EqualFold(id, e.Actor.UserUUID) {
				whom = append(whom, id)
			}
		}
	}
	if e.Kind == resourceEventBusiness.CallEnded {
		delete(rings.m, session)
	}
	rings.Unlock()
	topics := make([]string, 0, len(whom))
	for _, id := range whom {
		topics = append(topics, helpers.GetMqttTopicForUserActivity(id))
	}
	if len(topics) > 0 {
		mqttBusiness.PublishToTopics(topics, mqttStruct.MESSAGE_CALL_RING, mqttStruct.MqttCallRing{State: mqttStruct.CallRingStop, Session: session})
	}
}

// stopRinging tells every device of someone's that the call session no longer
// rings them.
func stopRinging(user, session string) {
	mqttBusiness.PublishMessageToUser(user, mqttStruct.MESSAGE_CALL_RING, mqttStruct.MqttCallRing{State: mqttStruct.CallRingStop, Session: session})
}

// CallDeclined tells of a member's decline of a call ringing them (business/
// CallState Decline): their devices stop ringing, and the call's starter hears
// who said no. Nobody else is told.
func CallDeclined(session, starter string, by mqttStruct.CallRingPerson) {
	stopRinging(by.UUID, session)
	if starter == "" || strings.EqualFold(starter, by.UUID) {
		return
	}
	mqttBusiness.PublishMessageToUser(starter, mqttStruct.MESSAGE_CALL_RING, mqttStruct.MqttCallRing{State: mqttStruct.CallRingDeclined, Session: session, By: &by})
}
