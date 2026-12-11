//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	calendarAdapter "github.com/akashc777/OneCamp/adapter/Calendar"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	notificationController "github.com/akashc777/OneCamp/controllers/Notification"
	userController "github.com/akashc777/OneCamp/controllers/User"
	fcmDomain "github.com/akashc777/OneCamp/domain/UserFCMToken"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Time off holds a teammate's pushes as focus time does, and a member reading
// the person's profile sees the day they're back, nothing else of it; a
// guest's and an API token's reads see nothing. Before the move (the graph
// store) no time off is known: nothing is held and no profile says away.
func TestTimeOffHoldsPushAndShowsAwayUntil(t *testing.T) {
	integration.ForEachCalendarStore(t, timeOffHoldsPushAndShowsAwayUntil)
}

func timeOffHoldsPushAndShowsAwayUntil(t *testing.T) {
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	integration.SetupLiveKit(t)
	ctx := context.Background()
	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	guest := seedCalendarPerson(t, env.PG, dg, "Gus")
	if _, err := env.PG.Exec(`UPDATE users SET is_external = true WHERE id = $1`, guest.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	guest.UserPostgresInfo.IsExternal = true
	moved := helpers.CalendarReadsFromStore()

	// Ben is off from yesterday to tomorrow, whole days in Kolkata: back the day after.
	zone, _ := time.LoadLocation("Asia/Kolkata")
	today := time.Now().In(zone)
	day := func(d int) string { return today.AddDate(0, 0, d).Format("2006-01-02") }
	back := day(2)
	if moved {
		makeEvent(t, ben, `{"kind":"out_of_office","title":"Surgery recovery","notes":"knee",`+
			`"start":{"date":"`+day(-1)+`","zone":"Asia/Kolkata"},"end":{"date":"`+back+`"}}`)
	} else {
		away := true
		if err := createGraphAway(ctx, ben, &away); err != nil {
			t.Fatal(err)
		}
	}

	profile := func(viewer *userModels.UserInfo, c context.Context) string {
		t.Helper()
		rc := chi.NewRouteContext()
		rc.URLParams.Add("user_id", ben.UserPostgresInfo.Id.String())
		c = context.WithValue(context.WithValue(c, helpers.UserInfoContextKey, *viewer), chi.RouteCtxKey, rc)
		rec := httptest.NewRecorder()
		userController.GetProfileByUserId(rec, httptest.NewRequest(http.MethodGet, "/user/profile/x", nil).WithContext(c))
		if rec.Code != http.StatusOK {
			t.Fatalf("profile read: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"Surgery", "knee", "out_of_office"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("a profile read carries %q", leak)
			}
		}
		var got string
		_ = json.Unmarshal(out.Data["away_until"], &got)
		return got
	}
	want := back
	if !moved {
		want = "" // no time off known before the move
	}
	if got := profile(ana, ctx); got != want {
		t.Errorf("a member reads away_until %q, want %q", got, want)
	}
	if got := profile(guest, ctx); got != "" {
		t.Errorf("a guest reads away_until %q", got)
	}
	if got := profile(ana, context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString())); got != "" {
		t.Errorf("an API token reads away_until %q", got)
	}

	// The status a DM shows (GET /user/notificationStatus/{id}): a member
	// reads "away" and the day back; a guest reads what it read before time
	// off held anything, no "away" and no day.
	status := func(viewer *userModels.UserInfo) string {
		t.Helper()
		rc := chi.NewRouteContext()
		rc.URLParams.Add("user_uuid", ben.UserPostgresInfo.Id.String())
		c := context.WithValue(context.WithValue(ctx, helpers.UserInfoContextKey, *viewer), chi.RouteCtxKey, rc)
		rec := httptest.NewRecorder()
		notificationController.TeammateNotificationStatus(rec, httptest.NewRequest(http.MethodGet, "/user/notificationStatus/x", nil).WithContext(c))
		if rec.Code != http.StatusOK {
			t.Fatalf("status read: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body := status(guest); strings.Contains(body, "away") || strings.Contains(body, back) {
		t.Errorf("a guest's status read of Ben carries his time off: %s", body)
	}
	var member struct {
		Data struct{ Reason, Back string } `json:"data"`
	}
	body := status(ana)
	if err := json.Unmarshal([]byte(body), &member); err != nil {
		t.Fatal(err)
	}
	if moved && (member.Data.Reason != "away" || member.Data.Back != back) {
		t.Errorf("a member's status read of Ben: %s", body)
	}

	// The gate: Ana's push to Ben is held; urgent (and a VIP's) goes through.
	held, _, err := fcmDomain.ReachableNow(ctx, []string{ben.UserPostgresInfo.Id.String(), ana.UserPostgresInfo.Id.String()})
	if err != nil {
		t.Fatal(err)
	}
	benHeld := !containsFold(held, ben.UserPostgresInfo.Id.String())
	if benHeld != moved || !containsFold(held, ana.UserPostgresInfo.Id.String()) {
		t.Errorf("reachable now %v: Ben held %v, want %v", held, benHeld, moved)
	}
	through, _, err := fcmDomain.ReachableThroughPause(ctx, []string{ben.UserPostgresInfo.Id.String()})
	if err != nil || !containsFold(through, ben.UserPostgresInfo.Id.String()) {
		t.Errorf("an urgent push to Ben is held: %v %v", through, err)
	}
}

func containsFold(ids []string, id string) bool {
	for _, x := range ids {
		if strings.EqualFold(x, id) {
			return true
		}
	}
	return false
}

// createGraphAway makes a day off through the old event API, as the graph
// store keeps one: from yesterday to two days on.
func createGraphAway(ctx context.Context, who *userModels.UserInfo, away *bool) error {
	no := false
	iso := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z07:00") }
	_, err := calendarBusiness.CreateEvent(ctx, who, calendarAdapter.CreateOrUpdateEventInput{
		Title: "Surgery recovery", Description: "knee", StartTime: iso(time.Now().Add(-24 * time.Hour)),
		EndTime: iso(time.Now().Add(48 * time.Hour)), Participants: []string{}, IsFocus: &no, IsAway: away,
	})
	return err
}
