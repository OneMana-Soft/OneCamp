//go:build integration
// +build integration

// A huddle in a channel rings only the people you invite (V-1436): the one
// door that names them, POST /calls/{session_id}/ring with people, read
// against #launch's real members and levels (newReachWorld).
package integration_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	callsController "github.com/akashc777/OneCamp/controllers/Calls"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// Maya, in a huddle in #launch, invites. Naming nobody is a 400. Naming
// @channel, @here, @everyone, the team "design" and Zed (not in #launch)
// names nobody: nothing rings, nobody is pushed (CR-571 NOTE 1, at the
// door). Inviting Jonas, Ada and the bot Scout rings Jonas and Ada live, and
// pushes Jonas (on "Mentions" there, pushed at once); never Sam, Zed, the
// bot or Maya. Inviting Jonas again while he rings is a ring again too soon
// (still_ringing). The door's other answers: Sam, a member not in the call,
// may not invite (409); Zed, not a member, sees no call (404). Only whom its
// invites rang may decline it: Sam and Zed see no call to decline (404,
// nothing recorded, nobody told); Ada, rung, declines: her ring stops and
// Maya hears it. Inviting Jonas again once his ring is over rings him loud,
// as a DM's ring again does, though his push went once, with the first
// invite (CR-586 F1, F2, NOTE 4). His join stops his ring; the end stops
// every ring it rang.
func TestAChannelHuddleRingsOnlyThePeopleYouInvite(t *testing.T) {
	w := newReachWorld(t)
	rec := integration.RecordMqtt(t)
	ctx := context.Background()
	person := func(name string) *dgraphStruct.DgraphUser {
		return &dgraphStruct.DgraphUser{Uid: w.uids[name], Uuid: w.people[name].String(), UserName: name}
	}
	room := w.channel.String()
	s := ringJoin(t, ctx, room, person("maya"))
	if s.Resource.Kind != "channel" {
		t.Fatalf("Maya's huddle is a %q's call, want the channel's", s.Resource.Kind)
	}
	settle(t)
	invite := func(people ...string) (int, string, int) {
		t.Helper()
		body, _ := json.Marshal(map[string][]string{"people": people})
		code, got := callRead(t, callsController.RingCall, http.MethodPost, "/calls/"+s.ID+"/ring", person("maya"), string(body), s.ID)
		data := struct {
			Rung *int `json:"rung"`
		}{}
		_ = json.Unmarshal(got["data"], &data)
		rung := -1
		if data.Rung != nil {
			rung = *data.Rung
		}
		return code, string(got["msg"]) + string(got["code"]), rung
	}
	everyone := []string{"maya", "jonas", "sam", "ada", "scout", "zed"}
	rang := func() map[string]string {
		out := map[string]string{}
		for _, name := range everyone {
			if st := statesOf(ringsTo(t, rec, person(name)), s.ID); st != "" {
				out[name] = st
			}
		}
		return out
	}
	pushed := func() []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		var names []string
		for _, p := range w.pushes {
			if p.data[firebaseInit.FIREBASE_PUSH_DATA_TYPE] != firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL_CALL {
				continue
			}
			for _, tok := range p.tokens {
				if n := strings.TrimPrefix(tok, "tok-"); !slices.Contains(names, n) {
					names = append(names, n)
				}
			}
		}
		sort.Strings(names)
		return names
	}

	if code, msg, _ := invite(); code != http.StatusBadRequest {
		t.Errorf("inviting nobody: %d %s, want 400", code, msg)
	}
	if code, msg, n := invite("@channel", "@here", "@everyone", w.team.String(), w.people["zed"].String()); code != http.StatusOK || n != 0 {
		t.Errorf("inviting groups, a team and a non-member: %d %s, rang %d; want 200 ringing nobody", code, msg, n)
	}
	settle(t)
	if got := rang(); len(got) != 0 {
		t.Errorf("a huddle naming groups rang %v, want nobody", got)
	}
	if got := pushed(); len(got) != 0 {
		t.Errorf("a huddle naming groups pushed %v, want nobody", got)
	}

	if code, msg, n := invite(w.people["jonas"].String(), w.people["ada"].String(), w.people["scout"].String()); code != http.StatusOK || n != 2 {
		t.Fatalf("inviting Jonas, Ada and the bot: %d %s, rang %d; want Jonas and Ada", code, msg, n)
	}
	settle(t)
	if got, want := rang(), map[string]string{"jonas": "ring", "ada": "ring", "maya": "ringing"}; !maps.Equal(got, want) {
		t.Errorf("the invite rang %v, want %v", got, want)
	}
	if got := ringsTo(t, rec, person("jonas")); len(got) == 0 || got[len(got)-1].Quiet || got[len(got)-1].Resource == nil || got[len(got)-1].Resource.Kind != "channel" {
		t.Errorf("Jonas was told %+v, want a loud ring from the channel's call", got)
	}
	if got := pushed(); !slices.Contains(got, "jonas") || slices.ContainsFunc(got, func(n string) bool { return n != "jonas" && n != "ada" }) {
		t.Errorf("the invite pushed %v, want Jonas (and Ada at most)", got)
	}
	if code, msg, _ := invite(w.people["jonas"].String()); code != http.StatusTooManyRequests || !strings.Contains(msg, "still_ringing") {
		t.Errorf("inviting Jonas again while he rings: %d %s, want 429 still_ringing", code, msg)
	}

	pushesTo := func(name string) (n int, bodies []string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, p := range w.pushes {
			if p.data[firebaseInit.FIREBASE_PUSH_DATA_TYPE] == firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL_CALL && slices.Contains(p.tokens, "tok-"+name) {
				n, bodies = n+1, append(bodies, p.data[firebaseInit.FIREBASE_PUSH_DATA_BODY])
			}
		}
		return n, bodies
	}
	jonasPushes, bodies := pushesTo("jonas")
	if !slices.Equal(bodies, []string{"started call"}) {
		t.Errorf("Maya's invite pushed Jonas %q, want \"started call\" once (she started it)", bodies)
	}
	for name, want := range map[string]int{"sam": http.StatusConflict, "zed": http.StatusNotFound} {
		body, _ := json.Marshal(map[string][]string{"people": {w.people["ada"].String()}})
		if code, got := callRead(t, callsController.RingCall, http.MethodPost, "/calls/"+s.ID+"/ring", person(name), string(body), s.ID); code != want {
			t.Errorf("%s invites: %d %s, want %d", name, code, got["msg"], want)
		}
	}

	for _, name := range []string{"sam", "zed"} {
		if code, msg := decline(t, person(name), s.ID); code != http.StatusNotFound {
			t.Errorf("%s declines a call that never rang them: %d %s, want 404", name, code, msg)
		}
	}
	settle(t)
	if st := statesOf(ringsTo(t, rec, person("maya")), s.ID); st != "ringing" {
		t.Errorf("Maya, after Sam's and Zed's declines: told %q, want her ringing alone", st)
	}
	if code, msg := decline(t, person("ada"), s.ID); code != http.StatusOK {
		t.Errorf("Ada declines: %d %s, want 200", code, msg)
	}
	settle(t)
	if st := statesOf(ringsTo(t, rec, person("ada")), s.ID); st != "ring,stop" {
		t.Errorf("Ada, declining: told %q, want the ring then stop", st)
	}
	if st := statesOf(ringsTo(t, rec, person("maya")), s.ID); st != "ringing,declined" {
		t.Errorf("Maya, after Ada's decline: told %q, want that Ada declined", st)
	}
	if got, err := callStateModel.Declines(ctx, uuid.MustParse(s.ID)); err != nil || !slices.Equal(got, []uuid.UUID{w.people["ada"]}) {
		t.Errorf("the call's declines (its card's): %v %v, want Ada's alone", got, err)
	}

	again := chatBusiness.RingingCall{Session: s.ID, Kind: "channel", Resource: room, StartedAt: s.StartedAt,
		InCall: []string{w.people["maya"].String()}, Invited: []string{w.people["jonas"].String()}}
	if n, err := chatBusiness.RingAgain(ctx, again, w.people["maya"].String(), time.Now().Add(chatBusiness.RingFor+time.Second)); err != nil || n != 1 {
		t.Fatalf("inviting Jonas again once his ring is over: rang %d (%v), want him", n, err)
	}
	settle(t)
	if got := ringsTo(t, rec, person("jonas")); len(got) < 2 || got[len(got)-1].State != "ring" || got[len(got)-1].Quiet {
		t.Errorf("Jonas, invited again once his ring is over: told %+v, want a loud ring last, as a DM's ring again", got)
	}
	if n, _ := pushesTo("jonas"); n != jonasPushes {
		t.Errorf("the second invite pushed Jonas again (%d pushes, was %d), want once a call", n, jonasPushes)
	}

	ringJoin(t, ctx, room, person("jonas"))
	settle(t)
	if st := statesOf(ringsTo(t, rec, person("jonas")), s.ID); st != "ring,ring,stop" {
		t.Errorf("Jonas, joining: told %q, want both rings then stop", st)
	}
	if _, did, err := callStateBusiness.End(ctx, room, "", callStateModel.EndedLastLeft); err != nil || !did {
		t.Fatalf("the end: %v %v", did, err)
	}
	settle(t)
	for name, want := range map[string]string{"jonas": "ring,ring,stop,stop", "ada": "ring,stop,stop", "sam": "", "zed": ""} {
		if st := statesOf(ringsTo(t, rec, person(name)), s.ID); st != want {
			t.Errorf("%s, after the end: told %q, want %q", name, st, want)
		}
	}
}
