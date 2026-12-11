//go:build integration
// +build integration

package integration_test

// A base's changes in the admin audit log (airtable-17, CODE-REVIEWER-885
// item 8), against Postgres 12 with every migration. Sharing or closing a
// base changes who opens every table in it, a move between bases can open or
// close a table, and a copy of a base with its rows copies the data of every
// table its maker opens: each writes one row, as a table's own visibility
// change (table.visibility) and an export (table.exported) do, through the
// same writer. A rename, a close refused until confirmed, a move nowhere and
// a copy without rows write none.
//
// Run: PKGS='./tests/integration/' with -run TestBaseChangesAreAudited

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	baseController "github.com/akashc777/OneCamp/controllers/Base"
)

func TestBaseChangesAreAudited(t *testing.T) {
	w := newTableWorld(t, "maya", "bo")
	// audited is the rows action has for subject (the metadata key named),
	// once those asked for have been written (off the request).
	audited := func(t *testing.T, action, key, subject string, want int) []map[string]interface{} {
		t.Helper()
		read := func() []map[string]interface{} {
			rs, err := w.env.PG.Query(`SELECT metadata::text FROM admin_audit_log WHERE action = $1 AND metadata::jsonb ->> $2 = $3`, action, key, subject)
			if err != nil {
				t.Fatal(err)
			}
			defer rs.Close()
			var out []map[string]interface{}
			for rs.Next() {
				var raw string
				if err := rs.Scan(&raw); err != nil {
					t.Fatal(err)
				}
				m := map[string]interface{}{}
				_ = json.Unmarshal([]byte(raw), &m)
				out = append(out, m)
			}
			return out
		}
		got := read()
		for i := 0; i < 50 && len(got) < want; i++ {
			time.Sleep(100 * time.Millisecond)
			got = read()
		}
		time.Sleep(300 * time.Millisecond) // and no more come
		if got = read(); len(got) != want {
			t.Errorf("%s for %s: %d rows, want %d", action, subject, len(got), want)
		}
		return got
	}
	code, out := w.call("maya", http.MethodPost, "/bases", "/bases", baseController.CreateBase, `{"name":"Team","visibility":"workspace"}`)
	data, _ := out["data"].(map[string]interface{})
	base, _ := data["id"].(string)
	if code != http.StatusCreated || base == "" {
		t.Fatalf("make the base: %d %v", code, out)
	}
	roster := w.table("maya", "Roster")
	move := func(body string) int {
		code, _ := w.call("maya", http.MethodPost, "/tables/{id}/move", "/tables/"+roster.Id.String()+"/move", baseController.MoveTable, body)
		return code
	}
	if code := move(`{"base_id":"` + base + `"}`); code != http.StatusOK {
		t.Fatalf("the move answered %d", code)
	}
	if code := move(`{"base_id":"` + base + `"}`); code != http.StatusOK {
		t.Fatalf("a move nowhere answered %d", code)
	}
	if got := audited(t, "table.base", "table_id", roster.Id.String(), 1); len(got) == 1 && (got[0]["to"] != base || got[0]["from"] == base) {
		t.Errorf("the move's row: %v", got[0])
	}

	update := func(body string) int {
		code, _ := w.call("maya", http.MethodPost, "/bases/{id}/update", "/bases/"+base+"/update", baseController.UpdateBase, body)
		return code
	}
	if code := update(`{"name":"Team 2"}`); code != http.StatusOK {
		t.Fatalf("the rename answered %d", code)
	}
	if code := update(`{"visibility":"private"}`); code != http.StatusConflict {
		t.Fatalf("a close of a base holding a shown table answered %d, want 409", code)
	}
	if code := update(`{"visibility":"private","confirm":true}`); code != http.StatusOK {
		t.Fatalf("the confirmed close answered %d", code)
	}
	if got := audited(t, "base.visibility", "base_id", base, 1); len(got) == 1 && (got[0]["from"] != "workspace" || got[0]["to"] != "private") {
		t.Errorf("the close's row: %v", got[0])
	}

	duplicate := func(body string) int {
		code, _ := w.call("maya", http.MethodPost, "/bases/{id}/duplicate", "/bases/"+base+"/duplicate", baseController.DuplicateBase, body)
		return code
	}
	if code := duplicate(`{"with_rows":false}`); code != http.StatusCreated {
		t.Fatalf("a copy without rows answered %d", code)
	}
	if code := duplicate(`{"with_rows":true}`); code != http.StatusCreated {
		t.Fatalf("a copy with rows answered %d", code)
	}
	if got := audited(t, "base.duplicated", "base_id", base, 1); len(got) == 1 && (got[0]["with_rows"] != true || got[0]["tables"] != float64(1)) {
		t.Errorf("the copy's row: %v", got[0])
	}
}
