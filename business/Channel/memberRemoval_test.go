package business

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	ucnDomain "github.com/akashc777/OneCamp/domain/UserChannelNotification"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
)

// removal stands in for every step of DeleteChannelMemberEdge and keeps the
// order they ran in.
type removal struct {
	mu        sync.Mutex
	steps     []string
	was       *ucnDomain.Level // the row retireLevel answers
	retireErr error
	edgeErr   error
	cancel    context.CancelFunc // when set, the graph write cancels the call's ctx
	putBack   *ucnDomain.Level
	putCtxErr error
	told      int
}

func (r *removal) step(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

func (r *removal) ran() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steps...)
}

func fakeRemoval(t *testing.T, r *removal) {
	t.Helper()
	oldRemove, oldRetire, oldPut, oldDrop, oldTell := removeFromConversation, retireLevel, putBackLevel, dropMemberEdge, tellRemoved
	t.Cleanup(func() {
		removeFromConversation, retireLevel, putBackLevel, dropMemberEdge, tellRemoved = oldRemove, oldRetire, oldPut, oldDrop, oldTell
	})
	removeFromConversation = func(ctx context.Context, kind, ref string, members []string, write func() error) error {
		r.step("out of the index")
		err := write()
		if err != nil {
			r.step("back in the index")
		}
		return err
	}
	retireLevel = func(ctx context.Context, user, channel string) (*ucnDomain.Level, error) {
		r.step("level retired")
		if r.retireErr != nil {
			return nil, r.retireErr
		}
		return r.was, nil
	}
	putBackLevel = func(ctx context.Context, was *ucnDomain.Level) error {
		r.step("level put back")
		r.mu.Lock()
		r.putBack, r.putCtxErr = was, ctx.Err()
		r.mu.Unlock()
		return nil
	}
	dropMemberEdge = func(ctx context.Context, channelUID, userUID string) error {
		r.step("edge dropped")
		if r.cancel != nil {
			r.cancel()
		}
		return r.edgeErr
	}
	tellRemoved = func(ctx context.Context, channelUUID, memberUUID, userUID string) {
		r.mu.Lock()
		r.told++
		r.mu.Unlock()
	}
}

func remove(t *testing.T, ctx context.Context) error {
	t.Helper()
	return DeleteChannelMemberEdge(ctx, "0xc", "0xu", "member-uuid", "channel-uuid")
}

// Their level row goes in the removal's own write step, before it answers:
// once it returns, Members() no longer counts them and nothing is sent to
// them about the channel.
func TestARemovalRetiresTheLevelRowBeforeItAnswers(t *testing.T) {
	r := &removal{was: &ucnDomain.Level{UserID: "member-uuid", ChannelID: "channel-uuid", Type: postgressStruct.NOTIFICATION_TYPE_MENTION, UpdatedAt: time.Unix(1700000000, 0)}}
	fakeRemoval(t, r)

	if err := remove(t, context.Background()); err != nil {
		t.Fatalf("the removal answered %v", err)
	}
	if want := []string{"out of the index", "level retired", "edge dropped"}; !reflect.DeepEqual(r.ran(), want) {
		t.Errorf("when the removal answered, its steps were %q, want %q", r.ran(), want)
	}
	if r.told != 1 {
		t.Errorf("a removal that happened was told %d times, want 1", r.told)
	}
}

// A level row that can't go stops the removal before the graph: they stay a
// member, row and all, and nobody is told they left.
func TestALevelRowThatCantGoKeepsThemInTheChannel(t *testing.T) {
	rowErr := errors.New("the row would not go")
	r := &removal{retireErr: rowErr}
	fakeRemoval(t, r)

	if err := remove(t, context.Background()); !errors.Is(err, rowErr) {
		t.Fatalf("the removal answered %v, want the row's error", err)
	}
	if want := []string{"out of the index", "level retired", "back in the index"}; !reflect.DeepEqual(r.ran(), want) {
		t.Errorf("the steps were %q, want %q (the graph edge is never touched)", r.ran(), want)
	}
	if r.told != 0 {
		t.Errorf("a removal that didn't happen was told %d times", r.told)
	}
}

// A graph write that fails after the row went puts the row back as it was,
// level and updated_at, even when the call's ctx is gone by then.
func TestAGraphWriteThatFailsPutsTheLevelRowBack(t *testing.T) {
	graphErr := errors.New("the graph refused")
	was := &ucnDomain.Level{UserID: "member-uuid", ChannelID: "channel-uuid", Type: postgressStruct.NOTIFICATION_TYPE_MENTION, UpdatedAt: time.Unix(1700000000, 0)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &removal{was: was, edgeErr: graphErr, cancel: cancel}
	fakeRemoval(t, r)

	if err := remove(t, ctx); !errors.Is(err, graphErr) {
		t.Fatalf("the removal answered %v, want the graph's error", err)
	}
	if want := []string{"out of the index", "level retired", "edge dropped", "level put back", "back in the index"}; !reflect.DeepEqual(r.ran(), want) {
		t.Errorf("the steps were %q, want %q", r.ran(), want)
	}
	if !reflect.DeepEqual(r.putBack, was) {
		t.Errorf("the row put back was %+v, want it as it was: %+v", r.putBack, was)
	}
	if r.putCtxErr != nil {
		t.Errorf("the row was put back on a ctx that was already gone: %v", r.putCtxErr)
	}
	if r.told != 0 {
		t.Errorf("a removal that didn't happen was told %d times", r.told)
	}
}
