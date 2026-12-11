//go:build integration
// +build integration

package integration_test

// A board's invites in Share, how an invite's access ends, its audit and the
// board's link history, and a person's "Access ends" on a board (the
// guest-invite head, R1; board_guest_invite_test.go has the world). The owner
// and co-owners list, change and revoke every invite; an editor who invited
// sees and revokes only their own, and a plain board link stays its managers'
// alone (miro-33 M-4). An inviter leaving hands their invites on or turns them
// off; an inviter losing the right to share leaves them be; the trash refuses
// an invite, a restore brings it back, a purge forgets it. The board's owner
// and co-owners read its link history, editors don't, admins read the whole
// log. A person given a board until a moment loses it when the moment passes.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/dgo/v230/protos/api"
	"github.com/google/uuid"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	departedBusiness "github.com/akashc777/OneCamp/business/Departed"
	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	retentionBusiness "github.com/akashc777/OneCamp/business/Retention"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	accessModels "github.com/akashc777/OneCamp/models/postgres/Access"
	"github.com/akashc777/OneCamp/tests/integration"
)

// shareRow is one row of a board's Share list.
type shareRow struct {
	ID           string     `json:"id"`
	Capability   string     `json:"capability"`
	ExpiresAt    *time.Time `json:"expires_at"`
	Mine         bool       `json:"mine"`
	InviteeEmail string     `json:"invitee_email"`
}

// shareList is who's list of board A's guest invites, as Share asks for it
// (GET /guest/links?kind=invite): the status and the rows.
func (w *inviteWorld) shareList(who string) (int, []shareRow) {
	w.t.Helper()
	return w.linkList(who, "&kind=invite")
}

// linkList is who's GET /guest/links on board A with more of a query: the
// status and the rows.
func (w *inviteWorld) linkList(who, more string) (int, []shareRow) {
	w.t.Helper()
	rec := w.as(who, http.MethodGet, "/guest/links?resource_type=board&resource_id="+w.board+more, nil)
	var out struct {
		Data []shareRow `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Data
}

// rowsByID is the rows by their ids.
func rowsByID(rows []shareRow) map[string]shareRow {
	out := map[string]shareRow{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

// drop takes edge from board A for who (DeleteJson), as the board's sharing does.
func (w *inviteWorld) drop(edge, who string) {
	w.t.Helper()
	del, _ := json.Marshal(map[string]any{"uid": w.uids["a"], edge: []map[string]any{{"uid": w.uids[who]}}})
	if _, err := dgraphInit.DoCommitNow(context.Background(), &api.Request{Mutations: []*api.Mutation{{DeleteJson: del}}}); err != nil {
		w.t.Fatalf("taking %s from %s: %v", edge, who, err)
	}
}

// admin makes who a workspace admin.
func (w *inviteWorld) admin(who string) {
	w.t.Helper()
	if _, err := w.pg.Exec(`INSERT INTO admin_users (email_id) SELECT email_id FROM users WHERE id = $1`, w.ids[who]); err != nil {
		w.t.Fatal(err)
	}
}

// auditCount waits up to ten seconds for at least want rows of action whose
// metadata names key, and answers how many there are and their metadata.
func (w *inviteWorld) auditCount(action, key string, want int) (int, string) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var n int
		var meta sql.NullString
		if err := w.pg.QueryRow(`SELECT count(*), string_agg(metadata::text, ' | ') FROM admin_audit_log
			WHERE action = $1 AND metadata::text LIKE '%' || $2 || '%'`, action, key).Scan(&n, &meta); err != nil {
			w.t.Fatal(err)
		}
		if n >= want || time.Now().After(end) {
			return n, meta.String
		}
	}
}

// Share rows: the owner and co-owners list every invite with its address,
// change its role, end and password ("never" refused on an invite) and revoke
// any; an editor lists only the invites they made, cannot change or revoke
// another's (the row unchanged), and revokes their own. A plain board link an
// editor made while a co-owner stays the managers' alone (M-4).
func TestInviteShareRows(t *testing.T) {
	w := newInviteWorld(t)
	byOwner := w.mustInvite("owner", guestAddr("one"), "comment", nil)
	byEditor := w.mustInvite("editor", guestAddr("two"), "view", nil)
	byCo := w.mustInvite("coowner", guestAddr("three"), "edit", nil)

	t.Run("managers", func(t *testing.T) {
		for _, who := range []string{"owner", "coowner"} {
			code, rows := w.shareList(who)
			got := rowsByID(rows)
			if code != http.StatusOK || len(got) < 3 {
				t.Errorf("the %s lists the board's invites: %d, %d rows, want 200 and all three", who, code, len(rows))
			}
			for _, inv := range []inviteRow{byOwner, byEditor, byCo} {
				if r, ok := got[inv.ID]; !ok || !strings.HasSuffix(r.InviteeEmail, "@example.com") {
					t.Errorf("the %s's list: invite %s %+v, want it with its address", who, inv.ID, r)
				}
			}
		}
		if rec := w.as("owner", http.MethodPatch, "/guest/links/"+byEditor.ID, map[string]any{"capability": "edit"}); rec.Code != http.StatusOK {
			t.Errorf("the owner makes the editor's invite edit: %s", said(rec))
		} else if r, _ := w.rowByID(byEditor.ID); r.Role != "edit" {
			t.Errorf("the changed invite's role: %q, want edit", r.Role)
		}
		if rec := w.as("coowner", http.MethodPatch, "/guest/links/"+byOwner.ID, map[string]any{"ttl_hours": 30 * 24}); rec.Code != http.StatusOK {
			t.Errorf("the co-owner moves the owner's invite's end: %s", said(rec))
		} else if r, _ := w.rowByID(byOwner.ID); !about(r.Expires, 30*24*time.Hour) {
			t.Errorf("the moved end: %v, want in 30 days", r.Expires)
		}
		before, _ := w.rowByID(byOwner.ID)
		if rec := w.as("owner", http.MethodPatch, "/guest/links/"+byOwner.ID, map[string]any{"never_expires": true}); rec.Code != http.StatusBadRequest {
			t.Errorf("an invite that never ends: %s, want 400", said(rec))
		}
		if r, _ := w.rowByID(byOwner.ID); r.Expires != before.Expires {
			t.Errorf("a refused 'never' moved the invite's end: %v -> %v", before.Expires, r.Expires)
		}
		if rec := w.as("owner", http.MethodPatch, "/guest/links/"+byCo.ID, map[string]any{"password": "plum-harbour-19"}); rec.Code != http.StatusOK {
			t.Errorf("the owner sets a password on the co-owner's invite: %s", said(rec))
		} else if r, _ := w.rowByID(byCo.ID); !r.HasPass {
			t.Error("the co-owner's invite keeps no password after the owner set one")
		}
		if rec := w.as("coowner", http.MethodPost, "/guest/links/"+byEditor.ID+"/revoke", nil); rec.Code != http.StatusOK {
			t.Errorf("the co-owner revokes the editor's invite: %s", said(rec))
		} else if r, _ := w.rowByID(byEditor.ID); !r.Revoked.Valid {
			t.Error("the editor's invite is still live after the co-owner revoked it")
		}
	})

	t.Run("editor", func(t *testing.T) {
		mine := w.mustInvite("editor", guestAddr("four"), "comment", nil)
		code, rows := w.shareList("editor")
		got := rowsByID(rows)
		if _, ok := got[mine.ID]; code != http.StatusOK || !ok || len(got) != 1 {
			t.Errorf("the editor lists the board's invites: %d %v, want 200 and only their own %s", code, rows, mine.ID)
		}
		before, _ := w.rowByID(byOwner.ID)
		if rec := w.as("editor", http.MethodPatch, "/guest/links/"+byOwner.ID, map[string]any{"capability": "edit"}); rec.Code != http.StatusForbidden {
			t.Errorf("the editor changes the owner's invite: %s, want 403", said(rec))
		}
		if rec := w.as("editor", http.MethodPost, "/guest/links/"+byOwner.ID+"/revoke", nil); rec.Code != http.StatusForbidden {
			t.Errorf("the editor revokes the owner's invite: %s, want 403", said(rec))
		}
		if after, _ := w.rowByID(byOwner.ID); after.Role != before.Role || after.Revoked.Valid || after.Expires != before.Expires {
			t.Errorf("the owner's invite after the editor's tries: %+v, want %+v", after, before)
		}
		if rec := w.as("editor", http.MethodPost, "/guest/links/"+mine.ID+"/revoke", nil); rec.Code != http.StatusOK {
			t.Errorf("the editor revokes their own invite: %s, want 200", said(rec))
		} else if r, _ := w.rowByID(mine.ID); !r.Revoked.Valid {
			t.Error("the editor's own invite is still live after they revoked it")
		}
	})

	// Passes today by design: the green must change invites only.
	t.Run("plain-link-stays-the-managers", func(t *testing.T) {
		w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_owning_users": []map[string]any{{"uid": w.uids["editor"]}}})
		rec := w.as("editor", http.MethodPost, "/guest/links", map[string]any{"resource_type": "board", "resource_id": w.board, "capability": "view", "ttl_hours": 24})
		gid, _ := linkAnswer(t, rec)["grant_id"].(string)
		if rec.Code != http.StatusOK || gid == "" {
			t.Fatalf("the editor, a co-owner for now, makes a plain link: %s", said(rec))
		}
		w.drop("board_owning_users", "editor")
		if rec := w.as("editor", http.MethodPost, "/guest/links/"+gid+"/revoke", nil); rec.Code != http.StatusForbidden {
			t.Errorf("the plain link's maker, an editor again, turns it off: %s, want 403 (M-4)", said(rec))
		}
		if r, err := w.rowByID(gid); err != nil || r.Revoked.Valid {
			t.Errorf("the plain link: %+v %v, want it on", r, err)
		}
	})
}

// GET /guest/links keeps its LIVE meaning, a resource's share links, and
// lists its guest invites only when asked (?kind=invite, with Share's own
// rules: the owner and co-owners every invite, an editor only their own). The
// LIVE web's board card turns "Anyone with the link" off by revoking every row
// that list returns; it must turn the links off and leave the invites be,
// whichever of the server and the web lands first. Any other kind is a 400.
func TestGuestLinksListInvitesOnlyWhenAsked(t *testing.T) {
	w := newInviteWorld(t)
	addr := guestAddr("kept")
	byOwner := w.mustInvite("owner", addr, "comment", nil)
	byEditor := w.mustInvite("editor", guestAddr("editors"), "view", nil)
	// The commenter is a second editor here, so an editor's list is read
	// beside another editor's invite (CR-765 N4).
	w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_editing_users": []map[string]any{{"uid": w.uids["commenter"]}}})
	byOther := w.mustInvite("commenter", guestAddr("others"), "view", nil)
	rec := w.as("owner", http.MethodPost, "/guest/links", map[string]any{"resource_type": "board", "resource_id": w.board, "capability": "view", "ttl_hours": 24})
	link, _ := linkAnswer(t, rec)["grant_id"].(string)
	if rec.Code != http.StatusOK || link == "" {
		t.Fatalf("the owner makes a share link: %s", said(rec))
	}

	t.Run("no-kind-lists-no-invite", func(t *testing.T) {
		for _, who := range []string{"owner", "coowner", "editor"} {
			code, rows := w.linkList(who, "")
			if code != http.StatusOK {
				t.Errorf("the %s lists the board's links: %d, want 200", who, code)
			}
			for _, r := range rows {
				if r.InviteeEmail != "" || r.ID == byOwner.ID || r.ID == byEditor.ID || r.ID == byOther.ID {
					t.Errorf("the %s's list with no kind carries the invite %s (%s), want share links only", who, r.ID, r.InviteeEmail)
				}
			}
			if _, ok := rowsByID(rows)[link]; ok == (who == "editor") {
				t.Errorf("the %s's list with no kind: the share link listed %v, want it listed to the board's managers alone (M-4)", who, ok)
			}
		}
	})

	t.Run("kind-invite", func(t *testing.T) {
		code, rows := w.shareList("owner")
		got := rowsByID(rows)
		_, a := got[byOwner.ID]
		_, b := got[byEditor.ID]
		_, c := got[byOther.ID]
		if code != http.StatusOK || !a || !b || !c || len(got) != 3 {
			t.Errorf("the owner's ?kind=invite: %d %v, want 200 and the three invites alone", code, rows)
		}
		// An editor who invited lists only their own invite: never the
		// owner's, never another editor's.
		for who, own := range map[string]string{"editor": byEditor.ID, "commenter": byOther.ID} {
			code, rows = w.shareList(who)
			if code != http.StatusOK || len(rows) != 1 || rows[0].ID != own {
				t.Errorf("the %s's ?kind=invite: %d %v, want 200 and only their own %s", who, code, rows, own)
			}
		}
		if rec := w.as("owner", http.MethodGet, "/guest/links?resource_type=board&resource_id="+w.board+"&kind=bogus", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("?kind=bogus: %s, want 400", said(rec))
		}
	})

	// The LIVE card's "Anyone with the link" off: revoke every row the list
	// with no kind returns.
	t.Run("the-old-client", func(t *testing.T) {
		_, rows := w.linkList("owner", "")
		for _, r := range rows {
			if rec := w.as("owner", http.MethodPost, "/guest/links/"+r.ID+"/revoke", nil); rec.Code != http.StatusOK {
				t.Errorf("the owner turns off %s: %s", r.ID, said(rec))
			}
		}
		if r, err := w.rowByID(link); err != nil || !r.Revoked.Valid {
			t.Errorf("the share link after links-off: %+v %v, want it revoked", r, err)
		}
		if r, err := w.rowByID(byOwner.ID); err != nil || r.Revoked.Valid {
			t.Errorf("the guest invite after links-off: %+v %v, want it live", r, err)
		}
		if rec := w.exchange(w.tokenOf(addr, byOwner), map[string]any{"display_name": "Kept"}); rec.Code != http.StatusOK {
			t.Errorf("the invite's token after links-off: %s, want it still opens the board", said(rec))
		}
	})
}

// An invite outlives what happens to its inviter: leaving hands it on (it
// stays live, the new holder its maker) or turns it off; losing the right to
// share leaves it be.
func TestAnInviteOutlivesItsInviter(t *testing.T) {
	w := newInviteWorld(t)
	ctx := context.Background()
	admin := accessBusiness.Subject{UserUID: w.uids["owner"], UserUUID: w.ids["owner"].String(), Admin: true}
	depart := func(who string) {
		t.Helper()
		if _, err := w.pg.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, w.ids[who]); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("departed-handover", func(t *testing.T) {
		addr := guestAddr("hana")
		r := w.mustInvite("coowner", addr, "comment", nil)
		token := w.tokenOf(addr, r)
		depart("coowner")
		if _, err := departedBusiness.HandOver(ctx, admin, w.ids["coowner"], w.ids["owner"]); err != nil {
			t.Fatalf("handing the co-owner's things to the owner: %v", err)
		}
		if got, err := w.rowByID(r.ID); err != nil || got.By != w.ids["owner"] || got.Revoked.Valid {
			t.Errorf("the handed-on invite: %+v %v, want it live with the owner as its maker", got, err)
		}
		w.live(token, "Hana")
	})
	t.Run("departed-turnoff", func(t *testing.T) {
		w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_editing_users": []map[string]any{{"uid": w.uids["commenter"]}}})
		addr := guestAddr("tess")
		r := w.mustInvite("commenter", addr, "view", nil)
		token := w.tokenOf(addr, r)
		depart("commenter")
		if _, err := departedBusiness.TurnOffLinks(ctx, admin, w.ids["commenter"]); err != nil {
			t.Fatalf("turning off the leaver's links: %v", err)
		}
		if got, err := w.rowByID(r.ID); err != nil || !got.Revoked.Valid {
			t.Errorf("the leaver's invite: %+v %v, want it revoked", got, err)
		}
		if rec := w.exchange(token, map[string]any{"display_name": "Tess"}); rec.Code != http.StatusNotFound {
			t.Errorf("opening a turned-off invite: %s, want 404", said(rec))
		}
	})
	t.Run("demoted", func(t *testing.T) {
		addr := guestAddr("dora")
		r := w.mustInvite("editor", addr, "comment", nil)
		token := w.tokenOf(addr, r)
		w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_editors_share": false})
		live := w.live(token, "Dora")
		if code, _, canComment := w.authorize(live, w.board); code != http.StatusOK || !canComment {
			t.Errorf("an invite whose inviter may no longer share: %d comment=%v, want it to hold", code, canComment)
		}
		if got, err := w.rowByID(r.ID); err != nil || got.Revoked.Valid || got.By != w.ids["editor"] {
			t.Errorf("the invite after its inviter lost sharing: %+v %v, want it unchanged", got, err)
		}
		if _, rows := w.shareList("owner"); !func() bool { _, ok := rowsByID(rows)[r.ID]; return ok }() {
			t.Error("the owner's Share no longer lists the invite")
		}
	})
}

// The trash refuses an invite at once and keeps its row; a restore brings it back.
func TestAnInviteFollowsTheBoardsTrash(t *testing.T) {
	w := newInviteWorld(t)
	addr := guestAddr("tia")
	r := w.mustInvite("owner", addr, "edit", nil)
	token := w.tokenOf(addr, r)
	live := w.live(token, "Tia")
	if rec := w.as("owner", http.MethodPost, "/board/deleteBoard", map[string]any{"board_uuid": w.board}); rec.Code != http.StatusOK {
		t.Fatalf("the owner puts the board in the trash: %s", said(rec))
	}
	if rec := w.exchange(token, map[string]any{"display_name": "Tia"}); rec.Code != http.StatusNotFound {
		t.Errorf("opening an invite to a board in the trash: %s, want 404", said(rec))
	}
	if code, _, _ := w.authorize(live, w.board); code != http.StatusUnauthorized {
		t.Errorf("a live token on a board in the trash: %d, want 401", code)
	}
	if got, err := w.rowByID(r.ID); err != nil || got.Revoked.Valid {
		t.Errorf("the invite while its board is in the trash: %+v %v, want the row kept, live", got, err)
	}
	if rec := w.as("owner", http.MethodPost, "/board/restore", map[string]any{"board_uuid": w.board}); rec.Code != http.StatusOK {
		t.Fatalf("the owner restores the board: %s", said(rec))
	}
	w.live(token, "Tia")
}

// A board purged past the trash forgets its invites.
func TestAPurgedBoardForgetsItsInvites(t *testing.T) {
	w := newInviteWorld(t)
	ctx := context.Background()
	startMinio(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatal(err)
	}
	r := w.mustInvite("owner", guestAddr("pat"), "view", nil)
	changer := policyBusiness.Changer{UserID: w.ids["owner"], Email: w.email("owner")}
	if _, err := policyBusiness.Admin.SetOwned(ctx, policyBusiness.OwnerRetention, policyBusiness.BoardRetentionDays.Key, json.RawMessage("30"), changer, "", nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = policyBusiness.Admin.SetOwned(context.Background(), policyBusiness.OwnerRetention, policyBusiness.BoardRetentionDays.Key, json.RawMessage("0"), changer, "", nil)
	})
	w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_deleted_at": "2025-01-01T00:00:00Z"})
	helpers.SettleBackground(30 * time.Second)
	if err := retentionBusiness.Sweep(ctx); err != nil {
		t.Fatalf("the retention sweep: %v", err)
	}
	for end := time.Now().Add(30 * time.Second); w.grants(w.board) != 0; time.Sleep(200 * time.Millisecond) {
		_ = outboxBusiness.Drain(ctx)
		if time.Now().After(end) {
			t.Fatalf("the purged board still holds %d guest grants (invite %s)", w.grants(w.board), r.ID)
		}
	}
}

// The invite's audit: made (guest.link.create + board.guest_invited, naming
// the address, never the token or the password), changed, used (once per
// grant and name per half hour) and revoked; admins read it in the whole log.
func TestInviteAuditRows(t *testing.T) {
	w := newInviteWorld(t)
	addr, password := guestAddr("ava"), "quince-meadow-31"
	r := w.mustInvite("owner", addr, "comment", map[string]any{"password": password})
	token := w.tokenOf(addr, r)
	for _, action := range []string{"guest.link.create", "board.guest_invited"} {
		n, meta := w.auditCount(action, r.ID, 1)
		if n != 1 || strings.Contains(meta, token) || strings.Contains(meta, password) {
			t.Errorf("%s rows for the invite: %d %s, want one without the token or password", action, n, meta)
		}
		if action == "board.guest_invited" && (!strings.Contains(meta, addr) || !strings.Contains(meta, w.board)) {
			t.Errorf("board.guest_invited: %s, want the address and the board", meta)
		}
	}
	t.Run("use-once", func(t *testing.T) {
		for _, name := range []string{"Ava", "Ava", "Ben"} {
			if rec := w.exchange(token, map[string]any{"display_name": name, "password": password}); rec.Code != http.StatusOK {
				t.Fatalf("%s opens the invite: %s", name, said(rec))
			}
		}
		if n, meta := w.auditCount("guest.resource.access", r.ID, 2); n != 2 {
			t.Errorf("uses: %d rows (%s), want 2 (Ava once, Ben once)", n, meta)
		}
	})
	if rec := w.as("owner", http.MethodPatch, "/guest/links/"+r.ID, map[string]any{"capability": "view"}); rec.Code != http.StatusOK {
		t.Errorf("the owner changes the invite: %s", said(rec))
	}
	if rec := w.as("owner", http.MethodPost, "/guest/links/"+r.ID+"/revoke", nil); rec.Code != http.StatusOK {
		t.Errorf("the owner revokes the invite: %s", said(rec))
	}
	for _, action := range []string{"guest.link.change", "board.guest_link_changed", "guest.link.revoke", "board.guest_link_turned_off"} {
		if n, meta := w.auditCount(action, r.ID, 1); n != 1 {
			t.Errorf("%s rows for the invite: %d %s, want 1", action, n, meta)
		}
	}
	t.Run("admin", func(t *testing.T) {
		w.admin("stranger")
		rec := w.as("stranger", http.MethodGet, "/admin/audit-log?limit=200", nil)
		if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "board.guest_invited") || !strings.Contains(body, r.ID) {
			t.Errorf("an admin reads the whole log: %s, want the invite's rows", said(rec))
		}
	})
}

// The board's link history: its owner and co-owners read this board's rows
// (the invite and its use), never another board's; an editor 403; someone who
// can't read the board 404.
func TestBoardLinkHistoryIsItsOwnersAndCoOwners(t *testing.T) {
	w := newInviteWorld(t)
	addr := guestAddr("hal")
	r := w.mustInvite("owner", addr, "comment", nil)
	w.live(w.tokenOf(addr, r), "Hal")
	rec := w.as("owner", http.MethodPost, "/guest/links", map[string]any{"resource_type": "board", "resource_id": w.other, "capability": "view", "ttl_hours": 24})
	otherLink, _ := linkAnswer(t, rec)["grant_id"].(string)
	if rec.Code != http.StatusOK || otherLink == "" {
		t.Fatalf("the owner makes a link to board B: %s", said(rec))
	}
	w.auditCount("guest.resource.access", r.ID, 1)
	w.auditCount("board.guest_link_made", otherLink, 1)
	history := func(who, board string) *httptest.ResponseRecorder {
		return w.as(who, http.MethodGet, "/board/guestLinkHistory?board_uuid="+board, nil)
	}
	for _, who := range []string{"owner", "coowner"} {
		rec := history(who, w.board)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, r.ID) || !strings.Contains(body, "board.guest_invited") || !strings.Contains(body, "guest.resource.access") {
			t.Errorf("the %s reads board A's link history: %s, want the invite and its use", who, said(rec))
		}
		if strings.Contains(body, otherLink) {
			t.Errorf("the %s's history of board A holds board B's link %s", who, otherLink)
		}
	}
	if rec := history("owner", w.other); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), otherLink) || strings.Contains(rec.Body.String(), r.ID) {
		t.Errorf("board B's history: %s, want its link and not board A's invite", said(rec))
	}
	if rec := history("editor", w.board); rec.Code != http.StatusForbidden {
		t.Errorf("an editor reads the link history: %s, want 403", said(rec))
	}
	if rec := history("stranger", w.board); rec.Code != http.StatusNotFound || strings.HasPrefix(rec.Body.String(), "404 page") {
		t.Errorf("someone who can't read the board reads its history: %s, want the board's own 404", said(rec))
	}
}

// expiry is a person's stored end on board A, if any.
func (w *inviteWorld) expiry(who string) (string, sql.NullTime) {
	w.t.Helper()
	var lvl string
	var at sql.NullTime
	err := w.pg.QueryRow(`SELECT level, expires_at FROM access_grant_expiry WHERE resource_kind = 'board' AND resource_uuid = $1
		AND principal_kind = 'user' AND principal_uuid = $2`, w.board, w.ids[who]).Scan(&lvl, &at)
	if err != nil && err != sql.ErrNoRows {
		w.t.Fatal(err)
	}
	return lvl, at
}

// A person's "Access ends" on a board: a future moment, stored; a past one
// refused 400; a co-owner's end the owner's alone (403 for a co-owner);
// getBoardPermissions answers each end; removing the person, or making the
// grant for good, clears it.
func TestABoardPersonEndIsSetByWhoMay(t *testing.T) {
	w := newInviteWorld(t)
	share := func(who string, in map[string]any) *httptest.ResponseRecorder {
		in["board_uuid"] = w.board
		return w.as(who, http.MethodPost, "/board/updateBoardPermissions", in)
	}
	week := time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	stranger := w.ids["stranger"].String()
	if rec := share("owner", map[string]any{"add_editors": []string{stranger}, "until": map[string]any{stranger: week}}); rec.Code != http.StatusOK {
		t.Fatalf("the owner adds an editor until next week: %s", said(rec))
	}
	if lvl, at := w.expiry("stranger"); lvl != "edit" || !about(at, 7*24*time.Hour) {
		t.Errorf("the new editor's end: %q %v, want edit in 7 days", lvl, at)
	}
	rec := w.as("owner", http.MethodGet, "/board/getBoardPermissions?board_uuid="+w.board, nil)
	var perms struct {
		Until map[string]time.Time `json:"until"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &perms)
	if at, ok := perms.Until[stranger]; rec.Code != http.StatusOK || !ok || !about(sql.NullTime{Time: at, Valid: true}, 7*24*time.Hour) {
		t.Errorf("getBoardPermissions: %s, want until[%s] in 7 days", said(rec), stranger)
	}
	editor := w.ids["editor"].String()
	if rec := share("owner", map[string]any{"until": map[string]any{editor: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}}); rec.Code != http.StatusBadRequest {
		t.Errorf("an end in the past: %s, want 400", said(rec))
	}
	if _, at := w.expiry("editor"); at.Valid {
		t.Errorf("a refused past end was stored: %v", at)
	}
	coowner := w.ids["coowner"].String()
	if rec := share("coowner", map[string]any{"until": map[string]any{coowner: week}}); rec.Code != http.StatusForbidden {
		t.Errorf("a co-owner sets a co-owner's end: %s, want 403", said(rec))
	}
	if _, at := w.expiry("coowner"); at.Valid {
		t.Errorf("a co-owner's end set by a co-owner was stored: %v", at)
	}
	if rec := share("owner", map[string]any{"until": map[string]any{coowner: week}}); rec.Code != http.StatusOK {
		t.Errorf("the owner sets a co-owner's end: %s", said(rec))
	} else if lvl, at := w.expiry("coowner"); lvl != "full" || !at.Valid {
		t.Errorf("the co-owner's end: %q %v, want full, stored", lvl, at)
	}
	if rec := share("coowner", map[string]any{"until": map[string]any{editor: week}}); rec.Code != http.StatusOK {
		t.Errorf("a co-owner sets an editor's end: %s", said(rec))
	} else if _, at := w.expiry("editor"); !at.Valid {
		t.Error("the editor's end set by a co-owner wasn't stored")
	}
	if rec := share("owner", map[string]any{"until": map[string]any{editor: nil}}); rec.Code != http.StatusOK {
		t.Errorf("the owner makes the editor's grant for good: %s", said(rec))
	} else if _, at := w.expiry("editor"); at.Valid {
		t.Errorf("a grant made for good keeps its end %v", at)
	}
	if rec := share("owner", map[string]any{"remove_editors": []string{stranger}}); rec.Code != http.StatusOK {
		t.Errorf("the owner removes the editor who had an end: %s", said(rec))
	} else if _, at := w.expiry("stranger"); at.Valid {
		t.Errorf("a removed person's end is still stored: %v", at)
	}
}

// Past a person's end the sweep takes their role on the board away as the
// system, forgets the end and writes board.access_ended.
func TestABoardPersonGrantEndsAtItsEnd(t *testing.T) {
	w := newInviteWorld(t)
	ctx := context.Background()
	if err := accessModels.SetExpiry(ctx, accessModels.Expiry{ResourceKind: "board", ResourceUUID: uuid.MustParse(w.board), PrincipalKind: "user",
		PrincipalUUID: w.ids["editor"], Level: "edit", ExpiresAt: time.Now().Add(-time.Minute), CreatedBy: &[]uuid.UUID{w.ids["owner"]}[0]}); err != nil {
		t.Fatal(err)
	}
	if err := accessBusiness.EndDueGrants(ctx); err != nil {
		t.Errorf("the sweep: %v", err)
	}
	got := string(w.dg.Query(t, `{ q(func: eq(board_uuid, "`+w.board+`")) { board_editing_users { user_uuid } } }`))
	if strings.Contains(got, w.ids["editor"].String()) {
		t.Errorf("past their end the editor still edits the board: %s", got)
	}
	if _, at := w.expiry("editor"); at.Valid {
		t.Errorf("the ended grant's end is still stored: %v", at)
	}
	if n, meta := w.auditCount("board.access_ended", w.board, 1); n != 1 || !strings.Contains(meta, w.ids["editor"].String()) {
		t.Errorf("board.access_ended rows: %d %s, want one naming the editor", n, meta)
	}
	if rec := w.as("editor", http.MethodGet, "/board/getBoardPermissions?board_uuid="+w.board, nil); rec.Code != http.StatusNotFound {
		t.Errorf("the editor past their end reads the private board's sharing: %s, want 404", said(rec))
	}
}
