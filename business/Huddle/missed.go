package business

// A missed call (M9): when a channel's, a DM's or a group's call ends, those
// its ring told who never came hear once that they missed it, through the
// one door (business/Notify Tell, cause chat.call.missed: an inbox item, the
// badge, a push and a desktop notice; never a sound or an email).
//
// Who: the ring's people are whom its event told (business/Notify WhomTold:
// the ring is named by the call, business/ResourceEvent CallRingID, so its
// recorded deliveries are everyone its plan decided to tell, held or waiting
// too). Of them, never someone who came, on any device (the call's People),
// its starter, or someone who declined it; Plan then keeps those still
// members there whom their level there still lets hear it (in a channel, as
// a mention), never wider than the ring (Within). Their inbox items are one
// write for all of them (business/Notification Tell, inbox alone: the door
// pushed them), each named
// by the call (call.missed:<session>|<person>), so a rerun tells nobody twice,
// as the door's deliveries are recorded once by the event's id.
//
// Reading the conversation after the call clears the item (business/Activity
// activityScope: a missed call is in its conversation, M6's one rule).

import (
	"context"
	"strconv"
	"strings"

	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	"github.com/google/uuid"
)

// declinesOnce is the call's declines (Declines: every decliner, and the
// card's named few), read when first asked and at most once: the post's facts
// and the missed call share the read. A read that fails is logged once and
// answers its error to each asker: the post, if the call has one, goes
// without the declines, and the missed call tells nobody, since a decliner
// can't be told from someone who never came.
func declinesOnce(ctx context.Context, s *callStateBusiness.Session) func() (Declines, error) {
	var d Declines
	var err error
	read := false
	return func() (Declines, error) {
		if !read {
			read = true
			if d, err = seams.declined(ctx, s.ID); err != nil {
				helpers.LogErrorWithContext(ctx, "business/Huddle: call %s's declines couldn't be read (nobody is told it was missed, and its card, if it has one, goes without them): %+v", s.ID, err)
			}
		}
		return d, err
	}
}

// missedPlace is where a call rang, for the door, and its inbox items'
// resource kind (the conversation's notice kinds: business/Channel "channel",
// business/UserChatNotification "conversation"). A meeting rang no
// conversation. Pure.
func missedPlace(s *callStateBusiness.Session) (notifyBusiness.Place, string, bool) {
	switch s.Resource.Kind {
	case "channel":
		return notifyBusiness.Place{Kind: notifyBusiness.PlaceChannel, ID: s.Resource.ID}, "channel", true
	case "dm":
		return notifyBusiness.Place{Kind: notifyBusiness.PlaceDM, ID: s.Resource.ID}, "conversation", true
	case "group":
		return notifyBusiness.Place{Kind: notifyBusiness.PlaceGroup, ID: s.Resource.ID}, "conversation", true
	}
	return notifyBusiness.Place{}, "", false
}

// whoMissed is who of rung never came to the call s, on any device, isn't
// its starter and isn't one of declined (every decliner's id), in the ring's
// order, each once. Pure.
func whoMissed(s *callStateBusiness.Session, rung, declined []string) []string {
	out := map[string]bool{strings.ToLower(s.StartedBy): true}
	for _, p := range s.People {
		out[strings.ToLower(p.UserUUID)] = true
	}
	for _, id := range declined {
		out[strings.ToLower(id)] = true
	}
	var missed []string
	for _, id := range rung {
		k := strings.ToLower(id)
		if k == "" || out[k] {
			continue
		}
		out[k] = true
		missed = append(missed, id)
	}
	return missed
}

// tellMissed tells those the ended call s rang who never came (above): one
// read of the ring, then, only when someone missed it, one of its starter,
// one plan and push (the door) and one inbox write. When the call's
// declines can't be read, it tells nobody.
func tellMissed(ctx context.Context, s *callStateBusiness.Session, declined func() (Declines, error)) {
	place, noticeKind, ok := missedPlace(s)
	if !ok || s.EndedAt == nil {
		return
	}
	rung, err := seams.rung(ctx, resourceEventBusiness.CallRingID(s.Resource.Kind, s.Resource.ID, s.ID))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Huddle: call %s's ring couldn't be read, telling nobody it was missed: %+v", s.ID, err)
		return
	}
	if len(whoMissed(s, rung, nil)) == 0 {
		return
	}
	declines, err := declined()
	if err != nil {
		return
	}
	missed := whoMissed(s, rung, declines.IDs)
	if len(missed) == 0 {
		return
	}
	starterID, err := uuid.Parse(s.StartedBy)
	if err != nil {
		return
	}
	starter, err := seams.actor(ctx, starterID)
	if err != nil || starter == nil {
		helpers.LogErrorWithContext(ctx, "business/Huddle: call %s's starter couldn't be read, telling nobody it was missed: %+v", s.ID, err)
		return
	}
	by := &starter.UserDgraphInfo
	pushType := firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHAT
	if place.Kind == notifyBusiness.PlaceChannel {
		pushType = firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL
	}
	told := seams.tellMissed(ctx, notifyBusiness.Event{
		ID:     "missed_call:" + s.ID,
		Cause:  notifyBusiness.CauseCallMissed,
		Actor:  s.StartedBy,
		Place:  place,
		Within: missed,
		// The conversation's own push: it opens the conversation, and never
		// rings as an incoming call would.
		Push: map[string]string{
			firebaseInit.FIREBASE_PUSH_DATA_TYPE:     pushType,
			firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID:  s.Resource.ID,
			firebaseInit.FIREBASE_PUSH_DATA_TITLE:    "Missed call from " + by.DisplayName(),
			firebaseInit.FIREBASE_PUSH_DATA_USERNAME: by.DisplayName(),
		},
	})
	inbox := notifyBusiness.By(told, notifyBusiness.ToInbox)
	if len(inbox) == 0 {
		return
	}
	to := make([]notificationBusiness.NoticeRecipient, 0, len(inbox))
	for _, id := range inbox {
		to = append(to, notificationBusiness.NoticeRecipient{UserUUID: id, Reason: "subject", InboxOnly: true})
	}
	seams.noteMissed(ctx, notificationBusiness.Notice{
		Kind:         activityBusiness.MissedCallNotice,
		ResourceKind: noticeKind,
		ResourceUUID: s.Resource.ID,
		Actor:        by,
		Data:         map[string]string{"session": s.ID, "by": s.StartedBy, "seconds": strconv.Itoa(int(s.EndedAt.Sub(s.StartedAt).Seconds()))},
		DedupKey:     activityBusiness.MissedCallNotice + ":" + s.ID,
	}, to)
}
