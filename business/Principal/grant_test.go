package business

import (
	"context"
	"errors"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// OnlyMembers answers without a read when it names no one to look up: ""
// names no one and is skipped, and an id that isn't a uuid is no one's. Who
// is a member is the integration tests' (TestDocShareGuard, TestBoardShareGuard).
func TestOnlyMembersWithoutARead(t *testing.T) {
	for _, c := range []struct {
		name string
		ids  []string
		want bool
	}{
		{"no one", nil, true},
		{"an empty id", []string{""}, true},
		{"not a uuid", []string{"not-a-uuid"}, false},
		{"an empty id, then not a uuid", []string{"", "not-a-uuid"}, false},
	} {
		got, err := OnlyMembers(context.Background(), c.ids)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v, want %v", c.name, got, err, c.want)
		}
	}
}

// One person with no id is no one, so no member: IsAMember says no, and
// MayBeGiven refuses them as it refuses someone from outside, without a read.
func TestNoOneWithoutAnIdIsGivenAnything(t *testing.T) {
	ctx := context.Background()
	for _, id := range []string{"", "  "} {
		if ok, err := IsAMember(ctx, id); ok || err != nil {
			t.Errorf("IsAMember(%q) = %v, %v; want no", id, ok, err)
		}
	}
	for _, u := range []*dgraphStruct.DgraphUser{nil, {}, {Uid: "0x1"}} {
		if err := MayBeGiven(ctx, u, Promoted); !errors.Is(err, ErrNotAMember) {
			t.Errorf("MayBeGiven(%+v) = %v; want ErrNotAMember", u, err)
		}
	}
}
