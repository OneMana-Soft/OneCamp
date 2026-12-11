//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	userBusiness "github.com/akashc777/OneCamp/business/User"
	userController "github.com/akashc777/OneCamp/controllers/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// A job title or hobbies emptied in the profile stay empty.
//
// The profile form sends every field, and a field it sent empty was dropped by
// the person node's omitempty set, so the old job title and hobbies came back
// on the next load and the people search still found the person by the title
// they had cleared. The profile save now empties them in the same upsert; the
// other writers, which send only what they change, still keep what they leave
// out.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestAProfileSaveClearsAJobTitleAndHobbiesSentEmpty$' -v
func TestAProfileSaveClearsAJobTitleAndHobbiesSentEmpty(t *testing.T) {
	lr := setupLandReady(t)
	ctx := lr.ctx
	id := uuid.New()
	if _, err := lr.env.PG.Exec(`INSERT INTO users (id, email_id, username, created_at, updated_at) VALUES ($1, $2, $3, NOW(), NOW())`,
		id, "noor@example.test", "noor"); err != nil {
		t.Fatal(err)
	}
	lr.dg.Mutate(t, map[string]any{"uid": "_:n", "dgraph.type": "User", "user_uuid": id.String(),
		"user_email_id": "noor@example.test", "user_name": "noor", "user_full_name": "Noor Haddad"})
	save := func(body map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		who := lr.info(id)
		userController.UpdateUserProfile(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
			WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, who)))
		if rec.Code != http.StatusOK {
			t.Fatalf("saving %v: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	stored := func() (title, hobbies string) {
		t.Helper()
		node, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
		if err != nil || node == nil {
			t.Fatalf("reading the person: %v", err)
		}
		return node.Title, node.Hobbies
	}
	foundBy := func(term string) bool {
		t.Helper()
		people, err := userDomain.SearchPeople(ctx, term, 10)
		if err != nil {
			t.Fatalf("SearchPeople(%q): %v", term, err)
		}
		for _, p := range people {
			if p.Uuid == id.String() {
				return true
			}
		}
		return false
	}

	// The form sends the whole profile, as useSelfProfile does.
	form := func(title, hobbies string) map[string]any {
		return map[string]any{"user_name": "noor", "user_full_name": "Noor Haddad",
			"user_job_title": title, "user_hobbies": hobbies, "user_app_lang": "en"}
	}
	save(form("Cartographer", "Bouldering"))
	if title, hobbies := stored(); title != "Cartographer" || hobbies != "Bouldering" {
		t.Fatalf("after saving: title %q, hobbies %q", title, hobbies)
	}
	if !foundBy("cartographer") {
		t.Fatal("the people search doesn't find the person by the job title just saved")
	}

	// 1. Each field cleared on its own goes, and the other stays.
	save(form("", "Bouldering"))
	if title, hobbies := stored(); title != "" || hobbies != "Bouldering" {
		t.Errorf("after clearing the job title: title %q, hobbies %q", title, hobbies)
	}
	if foundBy("cartographer") {
		t.Error("the people search still finds the person by the job title they cleared")
	}
	if !foundBy("haddad") {
		t.Error("clearing the job title lost the full name from the search name")
	}
	save(form("Cartographer", ""))
	if title, hobbies := stored(); title != "Cartographer" || hobbies != "" {
		t.Errorf("after clearing the hobbies: title %q, hobbies %q", title, hobbies)
	}

	// 2. Both cleared at once, and every read of the person says so: their
	// own profile, the card others open (read once before, so it was cached),
	// a list of people by id, the people list, and the people search. Each
	// answers the web without the field, as for someone who never set it.
	save(form("Cartographer", "Bouldering"))
	if card, err := userDomain.GetActiveDgraphUserInfoByUUID(ctx, id.String()); err != nil || card == nil || card.Title != "Cartographer" {
		t.Fatalf("the card before clearing: %+v %v", card, err)
	}
	save(form("", ""))
	if title, hobbies := stored(); title != "" || hobbies != "" {
		t.Errorf("after clearing both: title %q, hobbies %q", title, hobbies)
	}
	reads := map[string]*dgraphStruct.DgraphUser{}
	if card, err := userDomain.GetActiveDgraphUserInfoByUUID(ctx, id.String()); err != nil || card == nil {
		t.Fatalf("the card: %v", err)
	} else {
		reads["the card others open"] = card
	}
	// Despite its name, the list by id takes graph uids.
	node, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
	if err != nil || node == nil || node.Uid == "" {
		t.Fatalf("the person's graph uid: %+v %v", node, err)
	}
	byID, err := userDomain.GetDgraphUserInfoByUUIDs(ctx, []string{node.Uid})
	if err != nil || len(byID) != 1 {
		t.Fatalf("people by id: %d %v", len(byID), err)
	}
	reads["people by id"] = byID[0]
	first, err := userDomain.GetDgraphUsersFirst(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range first {
		if p.Uuid == id.String() {
			reads["the people list"] = p
		}
	}
	found, err := userDomain.SearchPeople(ctx, "haddad", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range found {
		if p.Uuid == id.String() {
			reads["the people search"] = p
		}
	}
	if len(reads) != 4 {
		t.Fatalf("the person is missing from a read: %v", reads)
	}
	for read, p := range reads {
		raw, _ := json.Marshal(p)
		if p.Title != "" || p.Hobbies != "" || bytes.Contains(raw, []byte("user_job_title")) || bytes.Contains(raw, []byte("user_hobbies")) {
			t.Errorf("%s after clearing: title %q, hobbies %q (%s)", read, p.Title, p.Hobbies, raw)
		}
	}

	// 3. A writer that sends only what it changes keeps what it leaves out.
	save(form("Cartographer", "Bouldering"))
	if _, err := userBusiness.CreateOrUpdateDgraphUser(ctx, &dgraphStruct.DgraphUser{Uuid: id.String(), UserFullName: "Noor H. Haddad"}); err != nil {
		t.Fatal(err)
	}
	if title, hobbies := stored(); title != "Cartographer" || hobbies != "Bouldering" {
		t.Errorf("a partial write cleared what it left out: title %q, hobbies %q", title, hobbies)
	}
}
