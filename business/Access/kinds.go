package business

// Kinds other than docs. A doc is decided here (resolver.go, through
// business/Doc's rule); every other kind of resource brings its own rule and
// registers it once, from its package's init:
//
//	func init() { accessBusiness.RegisterKind("channel", channelRules{}) }
//
// so Rules.Resolve, ResolveAll and Filter answer for it like a doc, and this
// package imports none of them (the chat kinds live in business/Conversation,
// the calendar's in business/Calendar).

import (
	"context"
	"fmt"
	"sync"
)

// KindRules decides one kind of resource for one person, many at a time: a
// decision per id that is there, keyed as given; an id that isn't there is
// left out.
type KindRules interface {
	DecideMany(ctx context.Context, who Subject, ids []string) (map[string]Decision, error)
}

var (
	kindsMu sync.RWMutex
	kinds   = map[string]KindRules{}
)

// RegisterKind adds the rule for a kind of resource. A second rule for one
// kind, or one for docs, is a mistake two packages made in parallel, and panics
// where it happened.
func RegisterKind(kind string, r KindRules) { registerOnce(kinds, kind, r, r == nil, "rule") }

// HandOn makes toUserUUID the owner of a resource of a kind other than a doc,
// the owner before keeping full access, and answers that owner's uuid (""
// for none). A kind registers its own once (RegisterHandOn), so Recover hands
// it on as it hands on a doc (docs C6-2; a board: business/Board, miro-32).
type HandOn func(ctx context.Context, resUUID, toUserUUID string) (string, error)

var handOns = map[string]HandOn{}

// RegisterHandOn adds a kind's hand-on. A second one for a kind, or one for
// docs, panics where it happened, as RegisterKind does.
func RegisterHandOn(kind string, h HandOn) { registerOnce(handOns, kind, h, h == nil, "hand-on") }

// Ender takes a person's or a team's grant on a resource of a kind other than
// a doc away, once the moment it was given until has passed (EndDueGrants),
// recorded as that kind records a taking; ErrNotFound when the resource is
// gone for good. A kind registers its own once (RegisterEnder), so its grants
// end as a doc's do (a board: business/Board, claude-boards-08). A kind with
// none keeps the grant; only its end is forgotten.
type Ender func(ctx context.Context, resUUID, principalKind, principalUUID string) error

var enders = map[string]Ender{}

// RegisterEnder adds a kind's ender. A second one for a kind, or one for
// docs, panics where it happened, as RegisterKind does.
func RegisterEnder(kind string, e Ender) { registerOnce(enders, kind, e, e == nil, "ender") }

// registerOnce adds kind's f (missing when it is nil) to into: a kind with no
// name, docs (decided here), no f, or a second f for one kind panics where it
// happened, what naming it.
func registerOnce[F any](into map[string]F, kind string, f F, missing bool, what string) {
	if kind == "" || kind == KindDoc || missing {
		panic(fmt.Sprintf("access: no %s can be registered for the kind %q", what, kind))
	}
	kindsMu.Lock()
	defer kindsMu.Unlock()
	if _, taken := into[kind]; taken {
		panic(fmt.Sprintf("access: the kind %q has a second %s", kind, what))
	}
	into[kind] = f
}

// registered is kind's entry in from, if one was registered.
func registered[F any](from map[string]F, kind string) (F, bool) {
	kindsMu.RLock()
	defer kindsMu.RUnlock()
	f, ok := from[kind]
	return f, ok
}

// handOnFor is a registered kind's hand-on.
func handOnFor(kind string) (HandOn, bool) { return registered(handOns, kind) }

// enderFor is a registered kind's ender.
func enderFor(kind string) (Ender, bool) { return registered(enders, kind) }

// rulesFor is a registered kind's rule.
func rulesFor(kind string) (KindRules, bool) { return registered(kinds, kind) }

// resolveOthers decides the resources that aren't docs into out, one read per
// kind as its rule allows; ErrUnknownKind for a kind nothing registered.
func resolveOthers(ctx context.Context, who Subject, res []Resource, out map[Resource]Decision) error {
	byKind := map[string][]string{}
	var order []string
	for _, r := range res {
		if _, seen := byKind[r.Kind]; !seen {
			order = append(order, r.Kind)
		}
		byKind[r.Kind] = append(byKind[r.Kind], r.UUID)
	}
	for _, kind := range order {
		rule, ok := rulesFor(kind)
		if !ok {
			return ErrUnknownKind
		}
		got, err := rule.DecideMany(ctx, who, byKind[kind])
		if err != nil {
			return err
		}
		for id, d := range got {
			out[Resource{Kind: kind, UUID: id}] = d
		}
	}
	return nil
}
