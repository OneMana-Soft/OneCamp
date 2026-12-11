package business

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	"github.com/google/uuid"
)

// A channel's call rings only whom its door names (V-1436): of them, its
// members, never a bot or a guest, loud for whom the router's plan pushes
// to. A group's mention or a team names nobody: nobody is told and nothing
// rings (CR-571 NOTE 1). An invite after the first is a ring again, by its
// rule (not while the last one rings, at most RingAgainMax), and emails
// nobody twice.
func TestAChannelCallRingsOnlyWhomItsDoorNames(t *testing.T) {
	maya, jonas, ana, bot, guest, team := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	members := map[string]*dgraphStruct.DgraphUser{maya: ringPerson(maya), jonas: ringPerson(jonas), ana: ringPerson(ana),
		bot: {Uuid: bot, IsBot: true}, guest: {Uuid: guest, IsExternal: true}}
	type tellAsk struct{ named, first []string }
	var asked []string
	var told []tellAsk
	var rang []string
	was := invite
	t.Cleanup(func() { invite = was })
	invite.among = func(_ context.Context, _ string, ids []uuid.UUID) ([]*dgraphStruct.DgraphUser, error) {
		var out []*dgraphStruct.DgraphUser
		for _, id := range ids {
			asked = append(asked, id.String())
			if m := members[id.String()]; m != nil {
				out = append(out, m)
			}
		}
		return out, nil
	}
	invite.tell = func(_ context.Context, _, _ string, _ *dgraphStruct.DgraphUser, named, first []string, _ bool) []string {
		told = append(told, tellAsk{named, first})
		return []string{jonas} // the router's plan pushes to Jonas alone
	}
	invite.ring = func(_ *dgraphStruct.DgraphUser, _ string, where mqttStruct.CallRingResource, whom []rung, _ time.Time, _ string) {
		if where.Kind != "channel" {
			t.Errorf("rang in a %q, want the channel", where.Kind)
		}
		rang = append(rang, ringIDs(whom))
	}
	session, channel := uuid.NewString(), uuid.NewString()
	call := func(invited ...string) RingingCall {
		return RingingCall{Session: session, Kind: "channel", Resource: channel, StartedAt: time.Now().Add(-time.Minute), InCall: []string{maya}, Invited: invited}
	}
	ctx, now := context.Background(), time.Now()

	n, err := RingAgain(ctx, call("@channel", "@here", "@everyone", "channel", "everyone", team), maya, now)
	if err != nil || n != 0 || len(told) != 0 || len(rang) != 0 {
		t.Fatalf("a huddle naming groups and a team: rang %d (%v), told %v, rang %v; want nobody told, nothing rung", n, err, told, rang)
	}
	for _, id := range asked {
		if id != team && id != maya {
			t.Errorf("the door read %q as a person", id)
		}
	}

	n, err = RingAgain(ctx, call(jonas, ana, bot, guest, maya, jonas), maya, now)
	if err != nil || n != 2 {
		t.Fatalf("inviting Jonas, Ana, a bot, a guest and herself: rang %d (%v), want Jonas and Ana", n, err)
	}
	want := tellAsk{named: []string{jonas, ana}, first: []string{jonas, ana}}
	if len(told) != 1 || !slices.Equal(told[0].named, want.named) || !slices.Equal(told[0].first, want.first) {
		t.Errorf("told %+v, want the router to hear of %+v", told, want)
	}
	if len(rang) != 1 || rang[0] != jonas+","+ana+":quiet" {
		t.Errorf("rang %v, want Jonas loud and Ana quietly", rang)
	}

	if _, err := RingAgain(ctx, call(jonas), maya, now.Add(10*time.Second)); !errors.Is(err, ErrStillRinging) {
		t.Errorf("inviting Jonas again while he rings: %v, want ErrStillRinging", err)
	}
	for i := 1; i <= RingAgainMax; i++ {
		at := now.Add(time.Duration(i) * (RingFor + time.Second))
		if n, err := RingAgain(ctx, call(jonas), maya, at); err != nil || n != 1 {
			t.Fatalf("ring again %d of Jonas: rang %d (%v), want him", i, n, err)
		}
		if got := told[len(told)-1]; len(got.first) != 0 {
			t.Errorf("ring again %d emails %v, want nobody twice", i, got.first)
		}
	}
	if _, err := RingAgain(ctx, call(jonas), maya, now.Add(time.Hour)); !errors.Is(err, ErrRingLimit) {
		t.Errorf("one more invite than RingAgainMax: %v, want ErrRingLimit", err)
	}
}

// Only whom a channel call's invites rang may decline it (CR-586 F2): Ana,
// once rung, may (any case of her id); Jonas, a member nobody rang, may not,
// nor may Ana a call that never rang her. Its push says who rings: its
// starter "started call", anyone else in it invites (NOTE 1).
func TestOnlyWhomAChannelCallRangMayDeclineIt(t *testing.T) {
	maya, jonas, ana := uuid.NewString(), uuid.NewString(), uuid.NewString()
	members := map[string]*dgraphStruct.DgraphUser{maya: ringPerson(maya), jonas: ringPerson(jonas), ana: ringPerson(ana)}
	var started []bool
	was := invite
	t.Cleanup(func() { invite = was })
	invite.among = func(_ context.Context, _ string, ids []uuid.UUID) ([]*dgraphStruct.DgraphUser, error) {
		var out []*dgraphStruct.DgraphUser
		for _, id := range ids {
			if m := members[id.String()]; m != nil {
				out = append(out, m)
			}
		}
		return out, nil
	}
	invite.tell = func(_ context.Context, _, _ string, _ *dgraphStruct.DgraphUser, _, _ []string, startedIt bool) []string {
		started = append(started, startedIt)
		return nil
	}
	invite.ring = func(*dgraphStruct.DgraphUser, string, mqttStruct.CallRingResource, []rung, time.Time, string) {}
	session, now := uuid.NewString(), time.Now()
	call := RingingCall{Session: session, Kind: "channel", Resource: uuid.NewString(), StartedBy: maya, StartedAt: now,
		InCall: []string{maya, jonas}, Invited: []string{ana}}
	if n, err := RingAgain(context.Background(), call, maya, now); err != nil || n != 1 {
		t.Fatalf("Maya invites Ana: rang %d (%v), want Ana", n, err)
	}
	if a, j, other := RangInChannel(session, strings.ToUpper(ana)), RangInChannel(session, jonas), RangInChannel(uuid.NewString(), ana); !a || j || other {
		t.Errorf("rang by the call: Ana %v, Jonas %v, Ana by another call %v; want Ana alone, by this call", a, j, other)
	}
	if n, err := RingAgain(context.Background(), call, jonas, now.Add(RingFor+time.Second)); err != nil || n != 1 {
		t.Fatalf("Jonas invites Ana again: rang %d (%v), want Ana", n, err)
	}
	if !slices.Equal(started, []bool{true, false}) {
		t.Errorf("the invites' pushes said started %v; want Maya's as its starter, then Jonas's invite", started)
	}
}
