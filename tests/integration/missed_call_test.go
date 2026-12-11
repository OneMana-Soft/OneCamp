//go:build integration
// +build integration

package integration_test

// M9: a call that rang someone who never came tells them they missed it.
// The Postgres half, under business/Huddle tellMissed: a conversation call's
// ring records its deliveries under the call's ring id
// (resourceEventBusiness.CallRingID); when the call ends, WhomTold reads who
// the ring told, each person once, whatever the state (sent, held, waiting)
// and however many deliveries; and the missed-call notice
// (notificationBusiness.Tell, InboxOnly, call.missed) writes one Inbox row
// for each of them, and a second end of the same call writes none.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	deliveryModels "github.com/akashc777/OneCamp/models/postgres/NotificationDelivery"
)

func TestAMissedCallReadsWhomItsRingToldAndTellsEachOnce(t *testing.T) {
	env, _ := notifyWorld(t)
	ctx := context.Background()
	starter, ana, ben, cy, dan := seedUser(t, env.PG), seedUser(t, env.PG), seedUser(t, env.PG), seedUser(t, env.PG), seedUser(t, env.PG)
	channel, session, other := uuid.NewString(), uuid.NewString(), uuid.NewString()

	ring := resourceEventBusiness.CallRingID("channel", channel, session)
	if want := "channel_call:" + channel + ":" + session; ring != want {
		t.Fatalf("the ring is named %q, want %q", ring, want)
	}
	// The ring told ana twice (her inbox and her phone), held ben's push for
	// his quiet hours, and is waiting on cy, who is active elsewhere. Another
	// call in the same channel rang dan.
	now, later := time.Now().UTC(), time.Now().UTC().Add(time.Hour)
	cause := "chat.call"
	if _, err := deliveryModels.Record(ctx, []deliveryModels.Row{
		{EventID: ring, UserID: ana, Delivery: "inbox", Cause: cause, State: "sent", SentAt: &now},
		{EventID: ring, UserID: ana, Delivery: "push", Cause: cause, State: "sent", SentAt: &now},
		{EventID: ring, UserID: ben, Delivery: "push", Cause: cause, State: "held", HoldUntil: &later},
		{EventID: ring, UserID: cy, Delivery: "push", Cause: cause, State: "waiting", HoldUntil: &later},
		{EventID: resourceEventBusiness.CallRingID("channel", channel, other), UserID: dan, Delivery: "push", Cause: cause, State: "sent", SentAt: &now},
	}); err != nil {
		t.Fatal(err)
	}

	sorted := func(ids ...string) []string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = strings.ToLower(id)
		}
		slices.Sort(out)
		return out
	}
	told, err := notifyBusiness.WhomTold(ctx, ring)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sorted(told...), sorted(ana, ben, cy); !slices.Equal(got, want) {
		t.Fatalf("the ring told %v, want ana, ben and cy once each %v (not dan, whom another call rang)", got, want)
	}
	if none, err := notifyBusiness.WhomTold(ctx, resourceEventBusiness.CallRingID("channel", channel, uuid.NewString())); err != nil || len(none) != 0 {
		t.Fatalf("a ring that told nobody answered %v, %v; want nobody", none, err)
	}

	// The call ends: each of them is told they missed it, in the Inbox alone.
	notice := notificationBusiness.Notice{
		Kind:         activityBusiness.MissedCallNotice,
		ResourceKind: "channel",
		ResourceUUID: channel,
		Actor:        &dgraphStruct.DgraphUser{Uuid: starter},
		Data:         map[string]string{"session": session, "by": starter, "seconds": "42"},
		DedupKey:     activityBusiness.MissedCallNotice + ":" + session,
	}
	to := make([]notificationBusiness.NoticeRecipient, 0, len(told))
	for _, id := range told {
		to = append(to, notificationBusiness.NoticeRecipient{UserUUID: id, Reason: "subject", InboxOnly: true})
	}
	rows := func() []string {
		t.Helper()
		r, err := env.PG.Query(`SELECT lower(user_uuid::text) || ' ' || dedup_key FROM resource_notices WHERE kind = $1 AND resource_uuid = $2`, activityBusiness.MissedCallNotice, channel)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []string
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		slices.Sort(out)
		return out
	}
	var want []string
	for _, id := range sorted(ana, ben, cy) {
		want = append(want, id+" "+notice.DedupKey+"|"+id)
	}
	slices.Sort(want)
	if got := notificationBusiness.Tell(ctx, notice, to); !slices.Equal(sorted(got...), sorted(ana, ben, cy)) {
		t.Fatalf("Tell told %v, want ana, ben and cy", got)
	}
	if got := rows(); !slices.Equal(got, want) {
		t.Fatalf("the Inbox rows are %v, want one each %v", got, want)
	}
	// The same call's end, run again (a retried sink), writes nothing more.
	if again := notificationBusiness.Tell(ctx, notice, to); len(again) != 0 {
		t.Errorf("a second end of the call told %v again", again)
	}
	if got := rows(); !slices.Equal(got, want) {
		t.Errorf("after a second end the Inbox rows are %v, want still %v", got, want)
	}
}

// M9 end to end through the real Plan: when the call ends, whom its ring told
// (WhomTold) is asked again, by the same Plan the ring used, against today's
// #launch: its members and their levels (users_channel_notification).
// Of those it rang who never came, each still in #launch whom their level
// there lets hear it is told, by the inbox, the badge, a push and a desktop
// notice. In a channel a missed call is heard as its ring was, as a mention
// is (V-1419: a channel's ring names them): Maya, on everything, and Jonas,
// on "Mentions and threads"; not Sam, who muted #launch since the ring; not
// Zed, rung but not in #launch now (no member row); never Ada, who started it.
// One Inbox row and one push each, Maya's and Jonas's; the same call's end run
// again (a retried sink) tells nobody and writes nothing.
func TestAMissedCallsPlanTellsOnlyThoseItRangWhoAreStillThere(t *testing.T) {
	w := newReachWorld(t)
	ctx := context.Background()
	if _, err := w.env.PG.Exec(`UPDATE users_channel_notification SET notification_type = 'block' WHERE user_id = $1 AND channel_id = $2`, w.people["sam"], w.channel); err != nil {
		t.Fatal(err)
	}
	channel, session := w.channel.String(), uuid.NewString()
	ring := resourceEventBusiness.CallRingID("channel", channel, session)
	now := time.Now().UTC()
	var rang []deliveryModels.Row
	for _, name := range []string{"maya", "jonas", "sam", "zed", "ada"} {
		rang = append(rang, deliveryModels.Row{EventID: ring, UserID: w.people[name].String(), Delivery: "push", Cause: "chat.call", State: "sent", SentAt: &now})
	}
	if _, err := deliveryModels.Record(ctx, rang); err != nil {
		t.Fatal(err)
	}
	within, err := notifyBusiness.WhomTold(ctx, ring)
	if err != nil || len(within) != len(rang) {
		t.Fatalf("the ring told %d (%v), want %d", len(within), err, len(rang))
	}

	ada := w.people["ada"].String()
	ev := notifyBusiness.Event{ID: "missed_call:" + session, Cause: notifyBusiness.CauseCallMissed, Actor: ada,
		Place: notifyBusiness.Place{Kind: notifyBusiness.PlaceChannel, ID: channel}, Within: within,
		Push: map[string]string{
			firebaseInit.FIREBASE_PUSH_DATA_TYPE:    firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL,
			firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID: channel,
			firebaseInit.FIREBASE_PUSH_DATA_TITLE:   "Missed call from ada",
		}}
	told := notifyBusiness.Tell(ctx, ev)
	wantTo := []notifyBusiness.Delivery{notifyBusiness.ToInbox, notifyBusiness.ToBadge, notifyBusiness.ToPush, notifyBusiness.ToDesktop}
	var names []string
	for _, d := range told {
		names = append(names, w.names[strings.ToLower(d.UserID)])
		if d.Cause != notifyBusiness.CauseCallMissed || !slices.Equal(d.To, wantTo) {
			t.Errorf("the call's end told %s %s by %v, want %s by %v", w.names[strings.ToLower(d.UserID)], d.Cause, d.To, notifyBusiness.CauseCallMissed, wantTo)
		}
	}
	if slices.Sort(names); !slices.Equal(names, []string{"jonas", "maya"}) {
		t.Fatalf("the call's end told %v (%+v), want Jonas and Maya", names, told)
	}

	inbox := notifyBusiness.By(told, notifyBusiness.ToInbox)
	to := make([]notificationBusiness.NoticeRecipient, 0, len(inbox))
	for _, id := range inbox {
		to = append(to, notificationBusiness.NoticeRecipient{UserUUID: id, Reason: "subject", InboxOnly: true})
	}
	notice := notificationBusiness.Notice{
		Kind:         activityBusiness.MissedCallNotice,
		ResourceKind: "channel",
		ResourceUUID: channel,
		Actor:        &dgraphStruct.DgraphUser{Uuid: ada},
		Data:         map[string]string{"session": session, "by": ada, "seconds": "42"},
		DedupKey:     activityBusiness.MissedCallNotice + ":" + session,
	}
	if got := notificationBusiness.Tell(ctx, notice, to); len(got) != 2 {
		t.Fatalf("the Inbox told %v, want Jonas and Maya", got)
	}
	inboxRows := func() []string {
		t.Helper()
		r, err := w.env.PG.Query(`SELECT lower(user_uuid::text) FROM resource_notices WHERE kind = $1 AND resource_uuid = $2`, activityBusiness.MissedCallNotice, channel)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []string
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, w.names[s])
		}
		slices.Sort(out)
		return out
	}
	if got := inboxRows(); !slices.Equal(got, []string{"jonas", "maya"}) {
		t.Errorf("the Inbox rows are %v, want Jonas's and Maya's", got)
	}
	pushedTo := func() []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		var out []string
		for _, p := range w.pushes {
			if p.data[firebaseInit.FIREBASE_PUSH_DATA_TITLE] == "Missed call from ada" {
				out = append(out, p.tokens...)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := pushedTo(); !slices.Equal(got, []string{"tok-jonas", "tok-maya"}) {
		t.Errorf("the missed call pushed to %v, want Jonas's and Maya's phones", got)
	}

	if again := notifyBusiness.Tell(ctx, ev); len(again) != 0 {
		t.Errorf("a second end of the call told %+v again", again)
	}
	if again := notificationBusiness.Tell(ctx, notice, to); len(again) != 0 {
		t.Errorf("a second end of the call wrote %v to the Inbox again", again)
	}
	if got, pushes := inboxRows(), pushedTo(); !slices.Equal(got, []string{"jonas", "maya"}) || len(pushes) != 2 {
		t.Errorf("after a second end the Inbox rows are %v and the pushes %v, want Jonas's and Maya's, one each", got, pushes)
	}
}

// V-1443: a group call that more people decline than its card has faces for
// (business/Huddle FactsFaces, 8) tells none of them it was missed, by its
// door or in their Inbox, and still tells the one it rang who neither
// declined nor came. Only the real declines read shows it: the card's faces
// stop at 8, who missed the call doesn't.
func TestAGroupCallsDeclinersPastTheCardsFacesAreNotToldTheyMissedIt(t *testing.T) {
	ctx, pg, dg, _ := ringEnv(t)
	members := []ringMember{{name: "maya"}, {name: "zed"}}
	var decliners []string
	for i := range 9 {
		name := fmt.Sprintf("dee%d", i)
		decliners, members = append(decliners, name), append(members, ringMember{name: name})
	}
	grp, p := seedRingConversation(t, pg, dg, true, members...)
	session, post := uuid.New(), uuid.NewString()
	dg.Mutate(t, []map[string]any{{"uid": "_:c", "dgraph.type": "Chat", "chat_uuid": post, "chat_kind": "huddle", "chat_system": fmt.Sprintf(`{"session":%q}`, session)}})
	if _, err := pg.PG.Exec(`INSERT INTO call_sessions (id, room, kind, resource_kind, resource_id, started_by, started_at, post_uuid)
		VALUES ($1, $2, 'huddle', 'group', $2, $3, NOW() - interval '1 minute', $4)`, session, grp, p["maya"].Uuid, post); err != nil {
		t.Fatal(err)
	}
	// The call rang everyone in the group but Maya, who started it.
	ring := resourceEventBusiness.CallRingID("group", grp, session.String())
	now := time.Now().UTC()
	var rang []deliveryModels.Row
	for _, name := range append([]string{"zed"}, decliners...) {
		rang = append(rang, deliveryModels.Row{EventID: ring, UserID: p[name].Uuid, Delivery: "push", Cause: "chat.call", State: "sent", SentAt: &now})
	}
	if _, err := deliveryModels.Record(ctx, rang); err != nil {
		t.Fatal(err)
	}
	for _, name := range decliners {
		if code, msg := decline(t, p[name], session.String()); code != http.StatusOK {
			t.Fatalf("%s declines: %d %s", name, code, msg)
		}
	}
	if _, did, err := callStateBusiness.End(ctx, grp, "", callStateModel.EndedLastLeft); err != nil || !did {
		t.Fatalf("the end: %v %v", did, err)
	}
	settle(t)

	byID := map[string]string{}
	for name, u := range p {
		byID[strings.ToLower(u.Uuid)] = name
	}
	named := func(ids []string) []string {
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			out = append(out, byID[strings.ToLower(id)])
		}
		slices.Sort(out)
		return out
	}
	door, err := notifyBusiness.WhomTold(ctx, "missed_call:"+session.String())
	if err != nil {
		t.Fatal(err)
	}
	if got := named(door); !slices.Equal(got, []string{"zed"}) {
		t.Errorf("%d declined; the door told %v, want zed alone", len(decliners), got)
	}
	rows, err := pg.PG.Query(`SELECT user_uuid::text FROM resource_notices WHERE kind = $1 AND resource_uuid = $2`, activityBusiness.MissedCallNotice, grp)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var inbox []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		inbox = append(inbox, id)
	}
	if got := named(inbox); !slices.Equal(got, []string{"zed"}) {
		t.Errorf("%d declined; the Inbox told %v, want zed alone", len(decliners), got)
	}
}
