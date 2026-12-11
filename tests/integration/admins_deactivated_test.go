//go:build integration
// +build integration

package integration_test

// A deactivated admin keeps their admin_users row (deactivation takes the
// person away, not the role, so a reactivation brings them back as they
// were), and the workspace's admins were read from that table alone: the
// Admins card listed the deactivated admin, and a join the seat limit
// refused told the joiner "Your admin has been told" when the only admin
// was deactivated and nobody was told (notification.Tell tells active
// people alone). domain/User GetAllAdminUsers reads live people only.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	_ "github.com/akashc777/OneCamp/business/Seats"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userController "github.com/akashc777/OneCamp/controllers/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// deactivatedAdmin makes an admin and deactivates them as DeactivateUser
// does: users.deleted_at set, the admin_users row left as it was.
func deactivatedAdmin(t *testing.T, lr *landReady, email string) uuid.UUID {
	t.Helper()
	id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, email, "Gone", nil, userModels.AuthMethodEmail, false)
	if err != nil {
		t.Fatalf("make %s: %v", email, err)
	}
	if err := userBusiness.CreateAdminUser(lr.ctx, email); err != nil {
		t.Fatalf("make %s an admin: %v", email, err)
	}
	if _, err := lr.env.PG.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, id); err != nil {
		t.Fatalf("deactivate %s: %v", email, err)
	}
	return id
}

func TestAdminsListLeavesOutADeactivatedAdmin(t *testing.T) {
	lr := setupLandReady(t)
	gone := deactivatedAdmin(t, lr, "gone-admin@example.test")
	admins, _, err := userBusiness.GetAllAdminUsers(lr.ctx, userDomain.LiveAdmins, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var owner bool
	for _, u := range admins {
		if u == nil {
			continue
		}
		if u.Id == gone {
			t.Errorf("the admins list (the Admins card, and who hears of seat refusals, departures and imports) names the DEACTIVATED admin %s", u.EmailID)
		}
		owner = owner || u.Id == lr.owner.UserPostgresInfo.Id
	}
	if !owner {
		t.Errorf("the admins list leaves out the live admin")
	}
}

// adminsAnswer asks the admin-only /admin/getAllAdminUsers, as the owner,
// with query, and gives back the status and the account ids it names.
func adminsAnswer(t *testing.T, lr *landReady, query string) (int, map[uuid.UUID]bool) {
	t.Helper()
	ctx := context.WithValue(lr.ctx, helpers.UserInfoContextKey, lr.owner)
	rec := httptest.NewRecorder()
	userController.GetAllAdminUsers(rec, httptest.NewRequest(http.MethodGet, "/admin/getAllAdminUsers"+query, nil).WithContext(ctx))
	ids := map[uuid.UUID]bool{}
	if rec.Code != http.StatusOK {
		return rec.Code, ids
	}
	var body struct {
		Data []userModels.User `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%q: %v", query, err)
	}
	for _, u := range body.Data {
		ids[u.Id] = true
	}
	return rec.Code, ids
}

// The Members tab says who HOLDS the admin role, a deactivated admin
// included (Reactivate brings the role back), so it asks for held=true; the
// default answer (the Admins card) stays live admins only, and the flag is
// true or false, nothing else.
func TestTheHeldAdminsListNamesADeactivatedAdmin(t *testing.T) {
	lr := setupLandReady(t)
	gone := deactivatedAdmin(t, lr, "held-admin@example.test")
	owner := lr.owner.UserPostgresInfo.Id

	code, held := adminsAnswer(t, lr, "?held=true")
	if code != http.StatusOK {
		t.Fatalf("held=true answers %d", code)
	}
	if !held[gone] {
		t.Errorf("the held admins list (the Members tab's Role column) leaves out the DEACTIVATED admin, whose role comes back on reactivation")
	}
	if !held[owner] {
		t.Errorf("the held admins list leaves out the live admin")
	}

	for _, q := range []string{"", "?held=false"} {
		code, live := adminsAnswer(t, lr, q)
		if code != http.StatusOK {
			t.Fatalf("%q answers %d", q, code)
		}
		if live[gone] {
			t.Errorf("%q: the default admins list (the Admins card) names the DEACTIVATED admin", q)
		}
		if !live[owner] {
			t.Errorf("%q: the default admins list leaves out the live admin", q)
		}
	}

	if code, _ := adminsAnswer(t, lr, "?held=yes"); code != http.StatusBadRequest {
		t.Errorf("held=yes answers %d, want 400: the flag is true or false", code)
	}
}

func TestSeatRefusalSaysNobodyWasToldWhenEveryAdminIsDeactivated(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	lr := setupLandReady(t)
	ctx := lr.ctx
	gone := deactivatedAdmin(t, lr, "gone-admin@example.test")
	// The owner's role is taken away: the deactivated admin is the only one.
	if _, err := lr.env.PG.Exec(`UPDATE admin_users SET deleted_at = NOW() WHERE email_id = 'owner@example.test'`); err != nil {
		t.Fatal(err)
	}
	used, _, err := userDomain.SeatUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := helpers.SeatLimit
	t.Cleanup(func() { helpers.SeatLimit = old })
	helpers.SeatLimit = strconv.Itoa(used)

	_, err = userBusiness.JoinAsMember(ctx, "late@example.test", "Late", nil, userModels.AuthMethodEmail, false)
	var seat *helpers.SeatLimitError
	if !errors.As(err, &seat) {
		t.Fatalf("joining a full plan: %v, want the seat limit", err)
	}
	if seat.Told {
		t.Errorf("the joiner hears %q, but the only admin is deactivated and nobody was told", err.Error())
	}
	var n int
	if err := lr.env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE kind = 'member.seat_refused' AND user_uuid = $1`, gone).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the deactivated admin has %d seat-refusal notices, want none", n)
	}
}
