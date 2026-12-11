//go:build integration
// +build integration

package integration_test

// BH1-P-C3, the Postgres side: a deactivated person stays out of what is
// listed, and is told the truth about their address.
//
//   - V-1490: a table's "Who can edit" list (the Share dialog, GET
//     /tables/{id}/editing) left out no one: a deactivated editor was listed.
//     Deactivation keeps the grant on purpose (reactivation restores it), so
//     the list reads only live people, and MaxEditors counts that same list.
//   - Sign-up with a live invitation for a deactivated account's address
//     answered "You already have an account; sign in instead.", and sign-in
//     then refuses that account. It now says the account is deactivated; a
//     live member keeps today's answer (TestSignUpNeverTouchesAnExistingAccount).
//
// Run: go test -tags=integration ./tests/integration/ -run '^(TestTableEditorsListNoDeactivatedPerson|TestSignUpForADeactivatedAccountSaysSo)$' -v

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	userBusiness "github.com/akashc777/OneCamp/business/User"
	authController "github.com/akashc777/OneCamp/controllers/Auth"
	dataTableController "github.com/akashc777/OneCamp/controllers/DataTable"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

func TestTableEditorsListNoDeactivatedPerson(t *testing.T) {
	w := newTableWorld(t, "ana", "ben", "cal")
	ben, cal := w.people["ben"], w.people["cal"]
	vendors := w.table("ana", "Vendors")
	base := "/tables/" + vendors.Id.String()
	code, out := w.call("ana", http.MethodPost, "/tables/{id}/editing", base+"/editing", dataTableController.SetTableEditing,
		`{"add":["`+ben.UserID.String()+`","`+cal.UserID.String()+`"]}`)
	if code != http.StatusOK {
		t.Fatalf("granting ben and cal: %d %v", code, out)
	}
	// Cal is deactivated as DeactivateUser stamps it; the grant stays.
	if _, err := w.env.PG.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, cal.UserID); err != nil {
		t.Fatal(err)
	}
	listed := func(what string, ids []string) {
		t.Helper()
		got := strings.Join(ids, " ")
		if !strings.Contains(got, ben.UserID.String()) {
			t.Errorf("%s: ben, a live editor, is missing", what)
		}
		if strings.Contains(got, cal.UserID.String()) {
			t.Errorf("%s: lists cal, who is DEACTIVATED", what)
		}
	}
	access, err := dataTableModel.EditAccessOf(w.ctx, vendors.Id)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, id := range access.EditorIDs() {
		ids = append(ids, id.String())
	}
	listed("EditAccessOf", ids)
	code, out = w.call("ana", http.MethodGet, "/tables/{id}/editing", base+"/editing", dataTableController.GetTableEditing, "")
	if code != http.StatusOK {
		t.Fatalf("who edits: %d %v", code, out)
	}
	b, _ := json.Marshal(out)
	listed("GET /tables/{id}/editing", []string{string(b)})
	// Cal's grant is kept, for when they come back.
	var kept int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM data_table_grants WHERE table_id = $1 AND user_id = $2 AND deleted_at IS NULL`,
		vendors.Id, cal.UserID).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("cal's grant: %d live, %v", kept, err)
	}
}

func TestSignUpForADeactivatedAccountSaysSo(t *testing.T) {
	lr := setupLandReady(t)
	id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, "gone.person@example.test", "Gone Person", nil, userModels.AuthMethodGoogle, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lr.env.PG.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	lr.invite("gone.person@example.test", "tok-deactivated")

	rec := postJSON(t, authController.EmailSignup, map[string]string{"token": "tok-deactivated", "name": "Gone Person", "password": "a password of my choosing"})
	var answer struct {
		Msg string `json:"msg"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	const want = "This address belongs to a deactivated account here. Ask a workspace admin to reactivate it."
	if rec.Code != http.StatusConflict || answer.Msg != want {
		t.Errorf("signing up for a deactivated account's address: %d %q, want 409 %q", rec.Code, answer.Msg, want)
	}
	var hash *string
	if err := lr.env.PG.QueryRow(`SELECT password_hash FROM users WHERE id = $1`, id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash != nil && *hash != "" {
		t.Fatal("signing up set a password on a deactivated account")
	}
	if strings.Contains(rec.Header().Get("Set-Cookie"), "Authorization") {
		t.Fatal("signing up for a deactivated account signed someone in")
	}
}
