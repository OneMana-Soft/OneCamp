// Package business (Follow) is who hears about what (docs programme A6, D-13):
// follows, the rules that turn a Resource Event into the people to tell, and
// the bus's other sinks (the audit, MQTT meta events for open tabs, webhooks)
// with the inbox's reading of notices. Everything is registered from init()
// (sinks.go), so linking this package is what switches it on.
//
// FOLLOW MODES. A person may choose, for one thing:
//
//	all       every comment and proposal on it they may read;
//	mentions  "replies and mentions": comments on what they take part in, and
//	          @mentions of them;
//	none      only an @mention of them.
//
// With no choice, someone who takes part (the owner, an editor, anyone who has
// commented) follows "replies and mentions", and everyone else "none", which is
// exactly the participants rule a comment has always followed. A mention, and
// being shared with, reach a reader whatever they chose.
package business

import (
	"context"
	"errors"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	businessComment "github.com/akashc777/OneCamp/business/Comment"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	docDomain "github.com/akashc777/OneCamp/domain/Doc"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	followModels "github.com/akashc777/OneCamp/models/postgres/Follow"
	"github.com/google/uuid"
)

// The modes, as the API spells them.
const (
	ModeAll      = followModels.ModeAll
	ModeMentions = followModels.ModeMentions
	ModeNone     = followModels.ModeNone
)

var (
	// ErrNotFound is a thing that isn't there, or that the person can't open:
	// the two answer alike, so following tells nobody what exists.
	ErrNotFound = errors.New("follow: there's nothing like that to follow")
	// ErrUnknownKind is a kind of thing that can't be followed yet.
	ErrUnknownKind = errors.New("follow: that kind of thing can't be followed")
	// ErrBadMode is a mode other than all, mentions and none.
	ErrBadMode = followModels.ErrBadMode
)

// State is someone's follow on one thing, as the app shows it.
type State struct {
	ResourceKind string `json:"resource_kind"`
	ResourceUUID string `json:"resource_uuid"`
	// Mode is what they hear now.
	Mode string `json:"mode"`
	// Chosen is whether they chose it; otherwise Mode is their default.
	Chosen bool `json:"chosen"`
	// Default is what they'd hear with no choice made.
	Default string `json:"default"`
}

// Seams for tests: the Access Resolver, the doc's people, and the store.
var (
	resolve = func(ctx context.Context, who accessBusiness.Subject, res accessBusiness.Resource) (accessBusiness.Decision, error) {
		return accessBusiness.Rules.Resolve(ctx, who, res)
	}
	docPeople   = docDomain.GetDocCommentParticipants
	getFollow   = followModels.GetFollow
	setFollow   = followModels.SetFollow
	clearFollow = followModels.ClearFollow
	// A task's read rule as it stands (domain/Task MayRead, restricted tasks
	// included; a deleted task, or one in a deleted project, has no reader)
	// and auto-follow's one write.
	taskReaders  = taskDomain.LiveReaders
	followIfNone = followModels.FollowIfNone
)

// Get is the person's follow on the thing.
func Get(ctx context.Context, who accessBusiness.Subject, kind, resourceUUID string) (State, error) {
	me, def, err := defaultFor(ctx, who, kind, resourceUUID)
	if err != nil {
		return State{}, err
	}
	st := State{ResourceKind: kind, ResourceUUID: resourceUUID, Mode: def, Default: def}
	f, err := getFollow(ctx, me, kind, resourceUUID)
	switch {
	case errors.Is(err, followModels.ErrNotFound):
		return st, nil
	case err != nil:
		return State{}, err
	}
	st.Mode, st.Chosen = f.Mode, true
	return st, nil
}

// Set records the person's choice.
func Set(ctx context.Context, who accessBusiness.Subject, kind, resourceUUID, mode string) (State, error) {
	if !followModels.ValidMode(mode) {
		return State{}, ErrBadMode
	}
	me, def, err := defaultFor(ctx, who, kind, resourceUUID)
	if err != nil {
		return State{}, err
	}
	if join, ok := joinerOf(kind); ok {
		if err := join(ctx, me, resourceUUID); err != nil {
			return State{}, err
		}
	}
	if err := setFollow(ctx, me, kind, resourceUUID, mode); err != nil {
		return State{}, err
	}
	return State{ResourceKind: kind, ResourceUUID: resourceUUID, Mode: mode, Chosen: true, Default: def}, nil
}

// Clear forgets the person's choice: their default applies again.
func Clear(ctx context.Context, who accessBusiness.Subject, kind, resourceUUID string) (State, error) {
	me, def, err := defaultFor(ctx, who, kind, resourceUUID)
	if err != nil {
		return State{}, err
	}
	if err := clearFollow(ctx, me, kind, resourceUUID); err != nil {
		return State{}, err
	}
	return State{ResourceKind: kind, ResourceUUID: resourceUUID, Mode: def, Default: def}, nil
}

// defaultFor decides whether the person may follow the thing at all, and what
// they follow with no choice made, by the rule its kind registered
// (RegisterKind): docs' own (docRule), tasks' (taskRule), a table's rows', a
// chat thread's (business/ChatThread), and any after them.
func defaultFor(ctx context.Context, who accessBusiness.Subject, kind, resourceUUID string) (uuid.UUID, string, error) {
	me, err := uuid.Parse(who.UserUUID)
	if err != nil {
		return uuid.Nil, "", ErrNotFound
	}
	rule, ok := kindRule(kind)
	if !ok {
		return uuid.Nil, "", ErrUnknownKind
	}
	if _, err := uuid.Parse(resourceUUID); err != nil {
		return uuid.Nil, "", ErrNotFound
	}
	def, err := rule(ctx, who, resourceUUID)
	if err != nil {
		return uuid.Nil, "", err
	}
	return me, def, nil
}

func init() { RegisterKind(accessBusiness.KindDoc, docRule) }

// docRule is who may follow a doc (they must be able to open it, through the
// Access Resolver) and what they follow with no choice made: "replies and
// mentions" for whoever takes part, and "none" for everyone else.
func docRule(ctx context.Context, who accessBusiness.Subject, resourceUUID string) (string, error) {
	d, err := resolve(ctx, who, accessBusiness.Resource{Kind: accessBusiness.KindDoc, UUID: resourceUUID})
	switch {
	case errors.Is(err, docBusiness.ErrNotFound) || errors.Is(err, docBusiness.ErrDocDeleted):
		return "", ErrNotFound
	case err != nil:
		return "", err
	case d.Deleted || d.Level < accessBusiness.LevelView:
		return "", ErrNotFound
	case d.Owner || d.Level >= accessBusiness.LevelEdit:
		return ModeMentions, nil
	}
	doc, err := docPeople(ctx, resourceUUID)
	if err != nil {
		return "", err
	}
	// As the person's id is written once parsed (defaultFor parsed it).
	if me, _ := uuid.Parse(who.UserUUID); tookPart(doc, me.String()) {
		return ModeMentions, nil
	}
	return ModeNone, nil
}

// tookPart is whether someone takes part in a doc: made it, may edit it, or has
// commented on it. doc is read as GetDocCommentParticipants reads it. Pure.
func tookPart(doc *dgraphStruct.DgraphDoc, userUUID string) bool {
	if doc == nil || userUUID == "" {
		return false
	}
	if doc.CreatedBy != nil && doc.CreatedBy.Uuid == userUUID {
		return true
	}
	for _, u := range doc.EditingUser {
		if u != nil && u.Uuid == userUUID {
			return true
		}
	}
	for _, c := range doc.Comments {
		if c != nil && c.CommentBy != nil && c.CommentBy.Uuid == userUUID {
			return true
		}
	}
	return false
}

func init() {
	RegisterKind(accessBusiness.KindTask, taskRule)
	businessComment.RegisterTaskFollower(AutoFollowTask)
}

// taskRule is who may follow a task (someone who may read it now: domain/Task
// MayRead through taskReaders, restricted tasks included; a deleted task, or
// one in a deleted project, is not there for anyone, as the lists drop it)
// and what they follow with no choice made: nothing. A task is followed by choice or by taking part
// (AutoFollowTask), never by default.
func taskRule(ctx context.Context, who accessBusiness.Subject, resourceUUID string) (string, error) {
	readers, err := taskReaders(ctx, resourceUUID, []string{who.UserUUID})
	if err != nil {
		return "", err
	}
	if !readers[who.UserUUID] {
		return "", ErrNotFound
	}
	return ModeNone, nil
}

// AutoFollowTask follows the task, Linear's way, for whoever took part in it:
// modes is each person's mode by user uuid ("all" for a commenter, "mentions"
// for someone mentioned). Only those who may read it now follow it (their
// read is asked, never assumed), in one write that leaves any row already
// there as it is, so an unfollow (a kept "none") is never undone. A quiet
// write (an import, a sync, the demo seed: helpers.Quiet) follows nobody. A
// failure is logged; it never fails what called it.
func AutoFollowTask(ctx context.Context, taskUUID string, modes map[string]string) {
	if helpers.Quiet(ctx) || len(modes) == 0 {
		return
	}
	people := make([]string, 0, len(modes))
	for p := range modes {
		people = append(people, p)
	}
	readers, err := taskReaders(ctx, taskUUID, people)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AutoFollowTask Failed to read who may read task %s: %+v", taskUUID, err)
		return
	}
	follow := map[uuid.UUID]string{}
	for p, mode := range modes {
		if id, err := uuid.Parse(p); err == nil && readers[p] {
			follow[id] = mode
		}
	}
	if len(follow) == 0 {
		return
	}
	if err := followIfNone(ctx, accessBusiness.KindTask, taskUUID, follow); err != nil {
		helpers.LogErrorWithContext(ctx, "business/AutoFollowTask Failed to follow task %s: %+v", taskUUID, err)
	}
}

// FollowMentioned is AutoFollowTask for the people a save of a task's words
// newly names (ids): each follows it with "mentions" when they may read it
// now, whether or not they were told of the mention (a muted project, a
// mention told once before). A new comment names its mentions the same way
// (business/Comment), with its writer's "all" in the same write.
func FollowMentioned(ctx context.Context, taskUUID string, ids []string) {
	modes := make(map[string]string, len(ids))
	for _, id := range ids {
		modes[id] = ModeMentions
	}
	AutoFollowTask(ctx, taskUUID, modes)
}
