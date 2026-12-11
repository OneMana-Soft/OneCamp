//go:build integration
// +build integration

// A huddle in a channel rings only those it names (V-1419), read against the
// channel's real people and levels (newReachWorld's #launch).
package integration_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
)

// Maya starts a huddle in #launch. Naming Jonas (on mentions there), Zed
// (with no row for #launch) and herself rings Jonas alone; Ada, on "all"
// there but not named, isn't rung. Naming nobody, as every door does until
// V-1436, rings nobody and records no ring, so its end tells nobody it was
// missed.
func TestAChannelHuddleRingsOnlyThoseItNames(t *testing.T) {
	w := newReachWorld(t)
	ctx := context.Background()
	channel := w.channel.String()
	// Ada hears everything in #launch: before V-1419 every huddle rang her.
	if _, err := w.env.PG.Exec(`UPDATE users_channel_notification SET notification_type = 'all' WHERE user_id = $1 AND channel_id = $2`, w.people["ada"], w.channel); err != nil {
		t.Fatal(err)
	}
	ring := func(named ...string) (rang []string, ringID string) {
		t.Helper()
		var ids []string
		for _, name := range named {
			ids = append(ids, w.people[name].String())
		}
		ringID = resourceEventBusiness.CallRingID("channel", channel, uuid.NewString())
		told := notifyBusiness.Tell(ctx, notifyBusiness.Event{ID: ringID, Cause: notifyBusiness.CauseCall, Actor: w.people["maya"].String(),
			Place: notifyBusiness.Place{Kind: notifyBusiness.PlaceChannel, ID: channel}, Mentions: ids,
			Push: map[string]string{
				firebaseInit.FIREBASE_PUSH_DATA_TYPE:    firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL,
				firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID: channel,
				firebaseInit.FIREBASE_PUSH_DATA_TITLE:   "#launch - maya",
			}})
		for _, d := range told {
			rang = append(rang, w.names[strings.ToLower(d.UserID)])
		}
		slices.Sort(rang)
		return rang, ringID
	}
	if got, _ := ring("jonas", "zed", "maya"); !slices.Equal(got, []string{"jonas"}) {
		t.Errorf("a huddle naming jonas, zed and maya rang %v, want jonas alone", got)
	}
	got, ringID := ring()
	if len(got) != 0 {
		t.Errorf("a huddle naming nobody rang %v, want nobody", got)
	}
	if rows, err := notifyBusiness.WhomTold(ctx, ringID); err != nil || len(rows) != 0 {
		t.Errorf("a huddle naming nobody recorded a ring of %v (%v), want none", rows, err)
	}
}
