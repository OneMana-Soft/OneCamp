package helpers

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/akashc777/OneCamp/helpers/safefetch"
)

// A read of whether someone is an admin that failed is never an admin's,
// whatever came back with the error (V-1440): the reach goes on as a
// member's, an address only an admin's reach lifts is ours, and one no one
// reaches is refused in everyone's words. Fed a yes WITH its error, so the
// rule can't lean on the store answering no on every failure.
func TestAFailedAdminReadIsNeverAdmin(t *testing.T) {
	ctx := context.Background()
	down := errors.New("pq: connection refused")

	var asked []bool
	insideForMembers := errors.New("only an admin's reach lifts this")
	inside := func(admin bool) error {
		asked = append(asked, admin)
		if admin {
			return nil
		}
		return insideForMembers
	}
	admin, err := ReachRefusedUnless(ctx, "helpers test inside", true, down, inside)
	if admin || err == nil || !IsCheckFailed(err) || errors.Is(err, insideForMembers) {
		t.Errorf("an address only an admin reaches, on a read that said yes and failed: (%v, %v), want (false, ours)", admin, err)
	}
	if len(asked) == 0 || asked[0] {
		t.Errorf("asked under %v first, want a member's reach first", asked)
	}

	admin, err = ReachRefusedUnless(ctx, "helpers test public", true, down, func(bool) error { return nil })
	if admin || err != nil {
		t.Errorf("an address in everyone's reach, on a read that said yes and failed: (%v, %v), want (false, nil): a member's reach", admin, err)
	}

	noOne := errors.New("no one reaches this")
	admin, err = ReachRefusedUnless(ctx, "helpers test no one", true, down, func(bool) error { return noOne })
	if admin || err != noOne {
		t.Errorf("an address no one reaches, on a read that said yes and failed: (%v, %v), want (false, everyone's refusal)", admin, err)
	}

	// The read that answered keeps its answer.
	if admin, err := ReachRefusedUnless(ctx, "helpers test yes", true, nil, inside); !admin || err != nil {
		t.Errorf("an admin's read that answered: (%v, %v), want (true, nil)", admin, err)
	}
	if admin, err := ReachRefusedUnless(ctx, "helpers test no", false, nil, inside); admin || err != insideForMembers {
		t.Errorf("a member's read that answered: (%v, %v), want (false, their refusal)", admin, err)
	}
}

// A connection that failed is answered under the same rule: only a refusal an
// admin's reach could lift hangs on a failed read (ours); one no one reaches,
// a port or a scheme reads the same for everyone; anything else is the
// caller's to word (nil). A read that said yes and failed is a member's, as
// in ReachRefusedUnless (V-1440).
func TestAConnectionRefusedOnAFailedAdminReadHangsOnItOnlyWhereAnAdminsReachLiftsIt(t *testing.T) {
	ctx := context.Background()
	down := errors.New("pq: connection refused")
	inside := fmt.Errorf("dial tcp: %w", safefetch.ErrResolvesInside)
	noOnes := fmt.Errorf("dial tcp: %w", errors.Join(safefetch.ErrResolvesInside, safefetch.ErrSpecial))
	port := fmt.Errorf("dial tcp: %w", safefetch.ErrPort)
	timeout := errors.New("dial tcp: i/o timeout")
	words := func(err error, admin bool) string { return "could not connect: " + EndpointRefusal(err, admin) }
	const ours = "ours"
	for _, c := range []struct {
		name    string
		admin   bool
		readErr error
		err     error
		want    string // "" for nil, ours for a check that failed
	}{
		{"an admin's, read answered, no one's", true, nil, noOnes, words(noOnes, true)},
		{"a member's, read answered, inside", false, nil, inside, words(inside, false)},
		{"a member's, read answered, no one's", false, nil, noOnes, words(noOnes, false)},
		{"no one by that id, inside", false, ErrNotFound, inside, words(inside, false)},
		{"read failed, inside", false, down, inside, ours},
		{"read said yes and failed, inside", true, down, inside, ours},
		{"read said yes and failed, no one's", true, down, noOnes, words(noOnes, true)},
		{"read failed, no one's", false, down, noOnes, words(noOnes, true)},
		{"read failed, port", false, down, port, words(port, false)},
		{"read failed, timeout", false, down, timeout, ""},
		{"an admin's, read answered, timeout", true, nil, timeout, ""},
	} {
		err := ConnectRefusedUnless(ctx, "helpers test connect", c.admin, c.readErr, c.err, func(w string) error {
			return errors.New("could not connect: " + w)
		})
		got := ""
		switch {
		case IsCheckFailed(err):
			got = ours
		case err != nil:
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
