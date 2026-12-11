package business

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/safefetch"
	model "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// What a remote agent may reach follows whoever set it up, read as it is
// checked and as it runs, under the one rule for a failed admin read
// (helpers.ReachRefusedUnless, V-1431): never an admin's reach, never "not an
// admin" in its words. An address only an admin's reach lifts is ours, in the
// plain words; one no one reaches is everyone's refusal.

var errRemoteAdminReadDown = errors.New("pq: connection refused")

const (
	remoteUncheckedWords = "Couldn't check whether that address can be used. Please try again."
	remoteEveryoneWords  = "That address can't be reached from here: it is a cloud metadata, link-local or other special address."
)

// answersRemoteAdminRead makes the read of whether an agent's creator is an
// admin answer (admin, err) until the test ends.
func answersRemoteAdminRead(t *testing.T, admin bool, err error) {
	t.Helper()
	old := creatorIsAdmin
	t.Cleanup(func() { creatorIsAdmin = old })
	creatorIsAdmin = func(context.Context, *uuid.UUID) (bool, error) { return admin, err }
}

// A run is refused before anything is sent where its reach hangs on a read
// that failed, even one that said yes with its error: a failed read never
// runs under an admin's reach.
func TestARemoteRunOnAFailedAdminReadIsOurs(t *testing.T) {
	ctx := context.Background()
	a := &model.AiAgent{Id: uuid.New(), CreatedBy: uuid.New(), AGUIEndpoint: "http://10.0.0.5:8080/agent"}
	for _, said := range []bool{false, true} {
		answersRemoteAdminRead(t, said, errRemoteAdminReadDown)
		p, err := remoteProvider(ctx, a, "run")
		if p != nil || err == nil || !helpers.IsCheckFailed(err) || err.Error() != remoteUncheckedWords {
			t.Errorf("an inside endpoint on a read that said %v and failed: provider %v, %v; want none and %q", said, p != nil, err, remoteUncheckedWords)
		}
	}

	a.AGUIEndpoint = "http://169.254.169.254/latest/"
	answersRemoteAdminRead(t, false, errRemoteAdminReadDown)
	if p, err := remoteProvider(ctx, a, "run"); p != nil || err == nil || helpers.IsCheckFailed(err) || err.Error() != remoteEveryoneWords {
		t.Errorf("the metadata address on a read that failed: provider %v, %v; want none and %q", p != nil, err, remoteEveryoneWords)
	}

	a.AGUIEndpoint = "https://agent.example.com/run"
	if p, err := remoteProvider(ctx, a, "run"); p == nil || err != nil {
		t.Errorf("a public endpoint on a read that failed: provider %v, %v; want it to run under a member's reach", p != nil, err)
	}
}

// A check of a stored agent reads its creator; on a read that failed it says
// so in plain words, never "only an admin" (V-1431), before anything is sent,
// and words a refusal met as it connects under the same rule.
func TestACheckOnAFailedAdminReadIsOurs(t *testing.T) {
	ctx := context.Background()
	agent := &model.AiAgent{Id: uuid.New(), CreatedBy: uuid.New(), AGUIEndpoint: "http://10.0.0.5:8080/agent"}
	oldAgent, oldCard := remoteAgentByID, fetchA2ACardFn
	t.Cleanup(func() { remoteAgentByID, fetchA2ACardFn = oldAgent, oldCard })
	remoteAgentByID = func(context.Context, uuid.UUID) (*model.AiAgent, error) { return agent, nil }
	actor := Actor{UserID: uuid.New(), IsAdmin: true}
	check := func(endpoint, protocol string) *RemoteBrainResult {
		t.Helper()
		res, err := CheckRemoteBrain(ctx, RemoteBrainCheck{AgentID: agent.Id.String(), Endpoint: endpoint, AuthSecret: "typed", Protocol: protocol}, actor)
		if err != nil || res == nil {
			t.Fatalf("check %s: %v", endpoint, err)
		}
		return res
	}

	answersRemoteAdminRead(t, false, errRemoteAdminReadDown)
	if res := check("http://10.0.0.5:8080/agent", ""); res.OK || res.Error != remoteUncheckedWords {
		t.Errorf("an inside endpoint on a read that failed: %+v, want %q", res, remoteUncheckedWords)
	}
	if res := check("http://169.254.169.254/latest/", ""); res.OK || res.Error != remoteEveryoneWords {
		t.Errorf("the metadata address on a read that failed: %+v, want %q", res, remoteEveryoneWords)
	}

	// An A2A card read whose name pointed inside as it connected.
	for _, c := range []struct {
		refused error
		want    string
	}{
		{safefetch.ErrResolvesInside, remoteUncheckedWords},
		{errors.Join(safefetch.ErrResolvesInside, safefetch.ErrSpecial), remoteEveryoneWords},
	} {
		fetchA2ACardFn = func(_ context.Context, given, _, _ string, _ safefetch.Policy) (*ai.A2ACard, error) {
			return nil, fmt.Errorf("a2a: Get %q: %w", given, c.refused)
		}
		if res := check("https://agent.example.com", model.RemoteA2A); res.OK || res.Error != c.want {
			t.Errorf("a card read refused (%v) on a read that failed: %+v, want %q", c.refused, res, c.want)
		}
	}
}

// A save reads an A2A agent's card under the reach its one admin read
// answered: on a read that said yes and failed, a member's. A card read
// refused where an admin's reach might have gone is ours (500), never "only
// an admin"; one no one reaches is everyone's 400 (V-1431, CreateAgent and
// UpdateAgent).
func TestASavesCardReadOnAFailedAdminReadIsOurs(t *testing.T) {
	ctx := context.Background()
	oldCard := fetchA2ACardFn
	t.Cleanup(func() { fetchA2ACardFn = oldCard })
	const endpoint = "https://agent.example.com"
	for _, c := range []struct {
		refused error
		want    string
		ours    bool
	}{
		{safefetch.ErrResolvesInside, remoteUncheckedWords, true},
		{errors.Join(safefetch.ErrResolvesInside, safefetch.ErrSpecial), remoteEveryoneWords, false},
	} {
		var reach []bool
		fetchA2ACardFn = func(_ context.Context, given, _, _ string, p safefetch.Policy) (*ai.A2ACard, error) {
			reach = append(reach, p.PrivateNetwork)
			return nil, fmt.Errorf("a2a: Get %q: %w", given, c.refused)
		}
		answersRemoteAdminRead(t, true, errRemoteAdminReadDown)
		admin, readErr, err := remoteReach(ctx, uuid.New(), endpoint)
		if admin || err != nil {
			t.Fatalf("a public name on a read that said yes and failed: reach (%v, %v), want a member's", admin, err)
		}
		_, err = resolveRemoteCard(ctx, model.RemoteA2A, endpoint, "", "s", admin, readErr)
		var refusal *helpers.Refusal
		switch {
		case err == nil || err.Error() != c.want:
			t.Errorf("a card read refused (%v) on a failed read: %v, want %q", c.refused, err, c.want)
		case helpers.IsCheckFailed(err) != c.ours:
			t.Errorf("a card read refused (%v) on a failed read: ours %v, want %v", c.refused, helpers.IsCheckFailed(err), c.ours)
		case !c.ours && (!errors.As(err, &refusal) || refusal.Status != http.StatusBadRequest):
			t.Errorf("a card read refused (%v) on a failed read: %#v, want a 400 refusal", c.refused, err)
		}
		if len(reach) != 1 || reach[0] {
			t.Errorf("the card was read under %v, want once under a member's reach", reach)
		}
	}
}
