package business

// A chat thread's follow choice is business/Follow's (store audit F5): one row
// in resource_follows, kind "thread", the thread's id (its root message's
// uuid), or none. The thread's menu (Follow, ChoiceFor) and /follows write and
// read the same row, and the thread's lists and who a reply tells join it
// (models/postgres/Thread followJoin):
//
//	auto  no row: follows while taking part (wrote it, replied, or was
//	      mentioned), as the thread's role in thread_participants says;
//	on    "all": follows whatever their part;
//	off   "none": never follows;
//	      "mentions" (only through /follows): as auto, follows while taking
//	      part (business/Follow's "replies and mentions"), and reads as auto.
//
// thread_participants keeps who took part (role) and how far each has read;
// its old follow column is read once, by FollowMove, and written by nothing.

import (
	"context"
	"fmt"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	repairBusiness "github.com/akashc777/OneCamp/business/Repair"
	followModels "github.com/akashc777/OneCamp/models/postgres/Follow"
	models "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/google/uuid"
)

// Seams for tests: the thread's choice, who took part, and the move.
var (
	join        = models.Join
	setChoice   = followModels.SetFollow
	tookPart    = models.TookPart
	resolveFor  = conversationBusiness.ResolveAllFor
	moveChoices = followModels.MoveThreadChoices
)

func init() {
	followBusiness.RegisterKind(models.FollowKind, followRule)
	followBusiness.RegisterJoiner(models.FollowKind, joinThread)
}

// followRule is who may follow a chat thread through /follows, the thread's
// own rule (readable): whoever may read its conversation. With no choice
// made, they follow it ("all") while they take part in it, and hear of it
// only when mentioned ("none") otherwise.
func followRule(ctx context.Context, who accessBusiness.Subject, resourceUUID string) (string, error) {
	ref := conversationBusiness.Ref{Kind: conversationBusiness.KindThread, ID: resourceUUID}
	readable, err := resolveFor(ctx, who, []conversationBusiness.Ref{ref})
	if err != nil {
		return "", err
	}
	if _, ok := readable[ref]; !ok {
		return "", followBusiness.ErrNotFound
	}
	me, err := uuid.Parse(who.UserUUID)
	if err != nil {
		return "", followBusiness.ErrNotFound
	}
	id, _ := uuid.Parse(resourceUUID) // checked by business/Follow before the rule
	took, err := tookPart(ctx, id, me)
	if err != nil {
		return "", err
	}
	if took {
		return followBusiness.ModeAll, nil
	}
	return followBusiness.ModeNone, nil
}

// joinThread makes someone choosing through /follows one of the thread's
// people, as its menu does (Follow): the thread a row from its root if it
// wasn't, and them a reader read to now.
func joinThread(ctx context.Context, me uuid.UUID, resourceUUID string) error {
	id, err := uuid.Parse(resourceUUID)
	if err != nil {
		return followBusiness.ErrNotFound
	}
	if err := ensure(ctx, id); err != nil {
		return err
	}
	return join(ctx, id, me, now())
}

// setThreadFollow records user's choice from thread id's menu (FollowOn or
// FollowOff) as their resource_follows row, making them one of its people
// first: a reader read to readAt, so following brings only later replies.
func setThreadFollow(ctx context.Context, id, user uuid.UUID, follow string, readAt time.Time) error {
	if err := join(ctx, id, user, readAt); err != nil {
		return err
	}
	mode := followBusiness.ModeNone
	if follow == models.FollowOn {
		mode = followBusiness.ModeAll
	}
	return setChoice(ctx, user, models.FollowKind, id.String(), mode)
}

// followMoveKey records that an install has moved its thread choices.
const followMoveKey = "chat_thread_follow_move_v1"

// FollowMoveCount is what the move did: the choices it wrote.
type FollowMoveCount struct{ Moved int64 }

func (c FollowMoveCount) String() string {
	return fmt.Sprintf("moved %d chat-thread follow choices into resource_follows", c.Moved)
}

// FollowMove moves every chat-thread follow choice made before they were
// resource_follows rows (thread_participants.follow on or off), once per
// install, in one set-based statement: a choice made since wins, and a
// second run writes nothing. Start it after the server has started.
var FollowMove = repairBusiness.Once[FollowMoveCount]{
	Key: followMoveKey, Name: "chat-thread.follow-move", Tries: 8, Repair: moveFollows,
}

func moveFollows(ctx context.Context) (FollowMoveCount, error) {
	n, err := moveChoices(ctx)
	return FollowMoveCount{Moved: n}, err
}
