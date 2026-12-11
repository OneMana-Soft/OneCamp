package business

import (
	"context"
	"sync"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	"github.com/google/uuid"
)

// A KindRule is one kind of thing people follow, as the kind's own package
// says it: whether who may follow the one named, and what they hear with no
// choice made. Someone who can't open it, and one that isn't there, are
// ErrNotFound alike, so following tells nobody what exists. The id has been
// checked to be a uuid before the rule is asked.
type KindRule func(ctx context.Context, who accessBusiness.Subject, resourceUUID string) (string, error)

// kinds is every kind of thing that can be followed: docs and tasks (this
// package's own, follow.go) and whatever another package registers, such as a
// table's rows (business/TableComments).
var kinds = struct {
	sync.RWMutex
	m map[string]KindRule
}{m: map[string]KindRule{}}

// RegisterKind makes a kind of thing followable by its rule. It is called from
// the kind's package's init: a kind with no name, or one registered twice,
// panics there, which fails the build's tests.
func RegisterKind(kind string, rule KindRule) {
	kinds.Lock()
	defer kinds.Unlock()
	if kind == "" || rule == nil {
		panic("follow: a kind needs a name and a rule")
	}
	if _, taken := kinds.m[kind]; taken {
		panic("follow: kind " + kind + " is registered twice")
	}
	kinds.m[kind] = rule
}

// kindRule is the rule a kind registered, if any.
func kindRule(kind string) (KindRule, bool) {
	kinds.RLock()
	defer kinds.RUnlock()
	rule, ok := kinds.m[kind]
	return rule, ok
}

// A Joiner is what a kind does as someone makes a choice about one of its
// things, before Set writes it, for a kind whose lists read only its own
// people: a chat thread makes them one of its readers, read to now
// (business/ChatThread), so following one brings only its later replies.
type Joiner func(ctx context.Context, me uuid.UUID, resourceUUID string) error

// joins is each kind's Joiner, for the kinds that have one.
var joins = struct {
	sync.RWMutex
	m map[string]Joiner
}{m: map[string]Joiner{}}

// RegisterJoiner gives a registered kind its Joiner, from the kind's
// package's init, after RegisterKind; a second one panics there.
func RegisterJoiner(kind string, join Joiner) {
	if _, ok := kindRule(kind); !ok || join == nil {
		panic("follow: a joiner needs a registered kind and a function")
	}
	joins.Lock()
	defer joins.Unlock()
	if _, taken := joins.m[kind]; taken {
		panic("follow: kind " + kind + " has a joiner already")
	}
	joins.m[kind] = join
}

// joinerOf is the Joiner a kind registered, if any.
func joinerOf(kind string) (Joiner, bool) {
	joins.RLock()
	defer joins.RUnlock()
	j, ok := joins.m[kind]
	return j, ok
}
