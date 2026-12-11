package business

import (
	"context"
	"strings"

	"github.com/google/uuid"

	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// OnlyMembers is the share guard every sharing path asks of the people it
// gives access to (a board's roles, a doc's levels, a table's editors, a doc
// handed on, a calendar shared, a channel's members): whether each of ids is
// a live member of the workspace, not deactivated, not an external guest and
// not a bot, an app's included (MembersAmong), in one read. "" names no one and is skipped,
// as sharing skips it; an id that isn't a uuid is no one's. A path refuses a
// false in its own words, the same words for everyone it refuses, and never
// asks it of the people it takes access from.
func OnlyMembers(ctx context.Context, ids []string) (bool, error) {
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, raw := range ids {
		if raw == "" {
			continue
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return false, nil
		}
		parsed = append(parsed, id)
	}
	members, err := MembersAmong(ctx, parsed)
	if err != nil {
		return false, err
	}
	for _, id := range parsed {
		if !members[id] {
			return false, nil
		}
	}
	return true, nil
}

// MembersAmong is OnlyMembers' filter form, for a path that offers or keeps
// people rather than refusing a change: which of ids are live members
// (userDomain.MembersAmong, the one rule's text MemberWhere), in one read.
// Anyone else is absent.
func MembersAmong(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	return userDomain.MembersAmong(ctx, ids)
}

// MembersOf is MembersAmong for a list of people a path offers (a share or
// add picker): the people who are live members, in the order given, in one
// read. Anyone else is left out, an entry without a uuid too; the list is
// never nil, so nobody left is [].
func MembersOf(ctx context.Context, people []*dgraphStruct.DgraphUser) ([]*dgraphStruct.DgraphUser, error) {
	ids := make([]uuid.UUID, len(people))
	asked := make([]uuid.UUID, 0, len(people))
	for i, p := range people {
		if p == nil {
			continue
		}
		if id, err := uuid.Parse(p.Uuid); err == nil && id != uuid.Nil {
			ids[i] = id
			asked = append(asked, id)
		}
	}
	members, err := MembersAmong(ctx, asked)
	if err != nil {
		return nil, err
	}
	kept := make([]*dgraphStruct.DgraphUser, 0, len(asked))
	for i, p := range people {
		if ids[i] != uuid.Nil && members[ids[i]] {
			kept = append(kept, p)
		}
	}
	return kept, nil
}

// IsAMember is OnlyMembers for one person, by their user uuid. No id is no
// one, so it is a no: OnlyMembers skips an empty id and says yes to what is
// left, which for one person would be everyone. Every single-id check asks this.
func IsAMember(ctx context.Context, id string) (bool, error) {
	if strings.TrimSpace(id) == "" {
		return false, nil
	}
	return OnlyMembers(ctx, []string{id})
}

// ErrNotAMember is the refusal of someone from outside the workspace, or of a
// bot (an app's bot never holds a person's place or role), answered 400 in
// these words (helpers.Refused, helpers.WriteWriteFailure).
var ErrNotAMember = helpers.Refused("Only a member of the workspace can be given that, never someone from outside it or a bot.")

// MayBeGiven is whether u may be given a place or a role (as: Added,
// Promoted), the one check every such change asks before it writes: nil for
// a live member of the workspace (IsAMember: Postgres decides); ErrNotAMember
// for someone from outside it or a bot; and for someone deactivated
// Unassignable's 409 in the asker's words ("Sam Rivera can't be given that
// role: their account is deactivated."), or, while their graph row still
// says otherwise, the same in general words. Asked when someone is given
// something or raised, never when it is taken away.
func MayBeGiven(ctx context.Context, u *dgraphStruct.DgraphUser, as string) error {
	if u == nil {
		return ErrNotAMember
	}
	ok, err := IsAMember(ctx, u.Uuid)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return NotGiven(u, as)
}

// NotGiven is MayBeGiven's answer for someone a member read (IsAMember,
// MembersOf) has already left out, in the same words: ErrNotAMember for no
// one, someone from outside the workspace or a bot; Unassignable's 409 for
// someone deactivated; else the same in general words. It reads no store and
// never says yes: the member read alone decides who is in.
func NotGiven(u *dgraphStruct.DgraphUser, as string) error {
	if u == nil || u.IsExternal || u.IsBot || strings.TrimSpace(u.Uuid) == "" {
		return ErrNotAMember
	}
	if err := Unassignable(u, as); err != nil {
		return err
	}
	return helpers.Conflict("They can't be "+as+": their account is deactivated.", nil)
}
