//go:build integration
// +build integration

package integration_test

// A guest invited to one board by email (claude-boards-08 to_win 2, miro-33),
// through the real router. Whoever may share the board (its owner, its
// co-owners, its editors while "Editors can share" is on) invites an address
// to view, comment on or edit it, at most at their own level and never as a
// co-owner, for 7, 14 (the default), 30 or 90 days under the workspace's link
// cap, with an optional password that is never in the mail. The guest is a
// named guest grant (a guest_grants row with the address), never a user: its
// token opens that one board and nothing else, and it views, comments or
// draws by its role. A revoke, its end passing, a refused mail (the grant is
// revoked) and the demo (no mail at all) each answer as the plan says.
//
// Run: go test -tags=integration ./tests/integration/ -run 'Invite|AnInvite|AnUnsentInvite|WhoInvites|EditorsShareOff|ViewersAndCommenters|GuestPolicyOff|BoardLinkHistory|ABoardPerson|APurgedBoard' -v

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/router"
	emailService "github.com/akashc777/OneCamp/services/Email"
	"github.com/akashc777/OneCamp/tests/integration"
)

// inviteMailbox stands in for Resend: it keeps every message's raw body, or
// refuses every one with refuse's status when refuse is set.
type inviteMailbox struct {
	mu     sync.Mutex
	raw    []string
	refuse int
}

func (m *inviteMailbox) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	refuse := m.refuse
	if refuse == 0 {
		m.raw = append(m.raw, string(raw))
	}
	m.mu.Unlock()
	if refuse != 0 {
		return &http.Response{StatusCode: refuse, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"statusCode":422,"name":"validation_error","message":"The address was refused."}`)), Request: r}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"sent"}`)), Request: r}, nil
}

// to is every raw message sent to addr, oldest first.
func (m *inviteMailbox) to(addr string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, raw := range m.raw {
		var msg struct {
			To []string `json:"to"`
		}
		_ = json.Unmarshal([]byte(raw), &msg)
		for _, to := range msg.To {
			if strings.EqualFold(to, addr) {
				out = append(out, raw)
				break
			}
		}
	}
	return out
}

// inviteWorld is two boards of one workspace, A (owner, a co-owner, an
// editor, a commenter, a viewer; private, so a stranger can't read it;
// "Editors can share" on) and B (the owner's alone), the real router, a mail
// catcher and the collaboration service's port.
type inviteWorld struct {
	t      *testing.T
	pg     *sql.DB
	dg     *integration.DgraphEnv
	ops    *boardOps
	mail   *inviteMailbox
	routes http.Handler
	board  string
	other  string
	ids    map[string]uuid.UUID
	uids   map[string]string
	ip     int
}

var inviteRoles = []string{"owner", "coowner", "editor", "commenter", "viewer", "stranger"}

func newInviteWorld(t *testing.T) *inviteWorld {
	t.Helper()
	env, dg := liveSessionStores(t)
	ops := recordBoardOps(t)
	t.Setenv("CSRF_DISABLED", "true")
	t.Setenv("RESEND_API_KEY", "re_board_guest_invite_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	mail := &inviteMailbox{}
	oldClient := emailService.SharedHTTPClient
	emailService.SharedHTTPClient = &http.Client{Transport: mail}
	t.Cleanup(func() { emailService.SharedHTTPClient = oldClient })
	emailService.LetReservedNamesThroughForTest(t)

	ids := livePeople(t, env, inviteRoles...)
	board, other := uuid.NewString(), uuid.NewString()
	nodes := []map[string]any{}
	for _, n := range inviteRoles {
		nodes = append(nodes, map[string]any{"uid": "_:" + n, "dgraph.type": "User", "user_uuid": ids[n].String(), "user_name": n})
	}
	nodes = append(nodes,
		map[string]any{"uid": "_:a", "dgraph.type": "Board", "board_uuid": board, "board_title": "Launch retro", "board_private": true,
			"board_deleted_at": "0001-01-01T00:00:00Z", "board_created_by": map[string]any{"uid": "_:owner"},
			"board_owning_users":     []map[string]any{{"uid": "_:coowner"}},
			"board_editing_users":    []map[string]any{{"uid": "_:editor"}, {"uid": "_:coowner"}},
			"board_commenting_users": []map[string]any{{"uid": "_:commenter"}},
			"board_reading_users":    []map[string]any{{"uid": "_:viewer"}},
			"board_editors_share":    true},
		map[string]any{"uid": "_:b", "dgraph.type": "Board", "board_uuid": other, "board_title": "Payroll plan", "board_private": true,
			"board_deleted_at": "0001-01-01T00:00:00Z", "board_created_by": map[string]any{"uid": "_:owner"}, "board_editors_share": true},
	)
	uids := dg.Mutate(t, nodes)
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	return &inviteWorld{t: t, pg: env.PG, dg: dg, ops: ops, mail: mail, routes: router.Routes(), board: board, other: other, ids: ids, uids: uids}
}

// email is a member's own address.
func (w *inviteWorld) email(who string) string { return w.ids[who].String() + "@example.test" }

// session is a signed-in session of who.
func (w *inviteWorld) session(who string) string {
	w.t.Helper()
	token, err := helpers.SignSessionToken(w.ids[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
	if err != nil {
		w.t.Fatal(err)
	}
	return token
}

// as is a request by a member, signed in (body JSON-encoded unless a string).
func (w *inviteWorld) as(who, method, target string, body any) *httptest.ResponseRecorder {
	w.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(inviteBody(body)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "Authorization", Value: w.session(who)})
	req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-" + who})
	rec := httptest.NewRecorder()
	w.routes.ServeHTTP(rec, req)
	return rec
}

// public is a request with no session: a guest's, bearer its live token when set.
func (w *inviteWorld) public(method, target string, body any, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(inviteBody(body)))
	req.Header.Set("Content-Type", "application/json")
	w.ip++
	req.RemoteAddr = fmt.Sprintf("198.51.100.%d:40000", 10+w.ip%200)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.routes.ServeHTTP(rec, req)
	return rec
}

func inviteBody(body any) string {
	switch b := body.(type) {
	case nil:
		return ""
	case string:
		return b
	}
	out, _ := json.Marshal(body)
	return string(out)
}

// said is an answer for a failure message, naming a missing route when the
// router itself answered 404.
func said(rec *httptest.ResponseRecorder) string {
	body := rec.Body.String()
	if len(body) > 300 {
		body = body[:300]
	}
	if rec.Code == http.StatusNotFound && strings.HasPrefix(body, "404 page not found") {
		return fmt.Sprintf("%d %q: the route isn't registered yet", rec.Code, body)
	}
	return fmt.Sprintf("%d %q", rec.Code, body)
}

// invite is who inviting addr to board A as role, with extra fields.
func (w *inviteWorld) invite(who, addr, role string, extra map[string]any) *httptest.ResponseRecorder {
	w.t.Helper()
	in := map[string]any{"board_uuid": w.board, "email": addr, "role": role}
	for k, v := range extra {
		in[k] = v
	}
	return w.as(who, http.MethodPost, "/board/inviteGuest", in)
}

// inviteRow is an invite as stored.
type inviteRow struct {
	ID      string
	Role    string
	By      uuid.UUID
	Expires sql.NullTime
	Revoked sql.NullTime
	Hash    []byte
	HasPass bool
}

// row is the invite to addr on board, or an error (sql.ErrNoRows for none;
// before migration 630 the invitee_email column itself is missing).
func (w *inviteWorld) row(board, addr string) (inviteRow, error) {
	var r inviteRow
	err := w.pg.QueryRow(`SELECT id::text, capability, created_by, expires_at, revoked_at, token_hash, password_hash IS NOT NULL
		FROM guest_grants WHERE resource_type = 'board' AND resource_id = $1 AND invitee_email = $2 ORDER BY created_at DESC LIMIT 1`, board, addr).
		Scan(&r.ID, &r.Role, &r.By, &r.Expires, &r.Revoked, &r.Hash, &r.HasPass)
	return r, err
}

// rowByID is a grant as stored, by its id.
func (w *inviteWorld) rowByID(id string) (inviteRow, error) {
	var r inviteRow
	err := w.pg.QueryRow(`SELECT id::text, capability, created_by, expires_at, revoked_at, token_hash, password_hash IS NOT NULL
		FROM guest_grants WHERE id = $1`, id).Scan(&r.ID, &r.Role, &r.By, &r.Expires, &r.Revoked, &r.Hash, &r.HasPass)
	return r, err
}

// grants is how many guest grants board has, live or not.
func (w *inviteWorld) grants(board string) int {
	w.t.Helper()
	var n int
	if err := w.pg.QueryRow(`SELECT count(*) FROM guest_grants WHERE resource_type = 'board' AND resource_id = $1`, board).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// mustInvite is who inviting addr, which must work: the stored invite.
func (w *inviteWorld) mustInvite(who, addr, role string, extra map[string]any) inviteRow {
	w.t.Helper()
	rec := w.invite(who, addr, role, extra)
	if rec.Code != http.StatusOK {
		w.t.Fatalf("%s invites %s as %s: %s, want 200", who, addr, role, said(rec))
	}
	r, err := w.row(w.board, addr)
	if err != nil {
		w.t.Fatalf("the invite to %s as stored: %v", addr, err)
	}
	return r
}

var linkSecretShape = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

// tokenOf is the raw token of invite r, found in the mail to addr: the one
// string there whose hash is the grant's.
func (w *inviteWorld) tokenOf(addr string, r inviteRow) string {
	w.t.Helper()
	for _, raw := range w.mail.to(addr) {
		for _, s := range linkSecretShape.FindAllString(raw, -1) {
			if string(helpers.LinkSecretHash(s)) == string(r.Hash) {
				return s
			}
		}
	}
	w.t.Fatalf("no mail to %s carries the invite's token (%d mails to it)", addr, len(w.mail.to(addr)))
	return ""
}

// exchange is the guest opening their invite: the answer.
func (w *inviteWorld) exchange(token string, body map[string]any) *httptest.ResponseRecorder {
	return w.public(http.MethodPost, "/guest/collab/"+token, body, "")
}

// live is the guest named name opening the invite: their live token.
func (w *inviteWorld) live(token, name string) string {
	w.t.Helper()
	rec := w.exchange(token, map[string]any{"display_name": name})
	live, _ := linkAnswer(w.t, rec)["collab_token"].(string)
	if rec.Code != http.StatusOK || live == "" {
		w.t.Fatalf("the guest opens the invite: %s", said(rec))
	}
	return live
}

// authorize is the collaboration service asking about a live token on board:
// the status and canEdit / canComment.
func (w *inviteWorld) authorize(live, board string) (int, bool, bool) {
	rec := w.public(http.MethodPost, "/boardColab/guestAuthorize", map[string]any{"board_uuid": board}, live)
	if rec.Code != http.StatusOK {
		return rec.Code, false, false
	}
	var out struct {
		CanEdit    bool `json:"canEdit"`
		CanComment bool `json:"canComment"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.CanEdit, out.CanComment
}

// guestAddr is a new outside address.
func guestAddr(name string) string { return name + "-" + uuid.NewString()[:8] + "@example.com" }

// about is whether d is within five minutes of want from now.
func about(d sql.NullTime, want time.Duration) bool {
	if !d.Valid {
		return false
	}
	off := time.Until(d.Time) - want
	return off > -5*time.Minute && off < 5*time.Minute
}

// noInvite says when board holds a grant more than before, or addr got mail.
func (w *inviteWorld) noInvite(what string, before int, addr string) {
	w.t.Helper()
	if n := w.grants(w.board); n != before {
		w.t.Errorf("%s: the board's grants went from %d to %d, want no new row", what, before, n)
	}
	if got := w.mail.to(addr); len(got) != 0 {
		w.t.Errorf("%s: %d mails went to %s, want none", what, len(got), addr)
	}
}

// The owner invites an address to comment: one row (the address, the role,
// 14 days, the owner as its maker, no password), one mail tagged board_guest
// with the token and the owner's reply-to, the token nowhere in the answer.
// The guest is no user and takes no seat; its token opens board A and only A:
// board B of the same workspace, a doc's routes and every session route
// refuse it, and it shares nothing.
func TestInvitedGuestReachesThatBoardAlone(t *testing.T) {
	w := newInviteWorld(t)
	ctx := context.Background()
	var usersBefore int
	if err := w.pg.QueryRow(`SELECT count(*) FROM users`).Scan(&usersBefore); err != nil {
		t.Fatal(err)
	}
	seatsBefore, _, err := userDomain.SeatUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	addr := guestAddr("priya")
	rec := w.invite("owner", "  "+strings.ToUpper(addr[:1])+addr[1:]+" ", "comment", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("the owner invites %s to comment: %s, want 200", addr, said(rec))
	}
	r, err := w.row(w.board, addr)
	if err != nil {
		t.Fatalf("the invite as stored under its address, written in lower case and trimmed: %v", err)
	}
	if r.Role != "comment" || r.By != w.ids["owner"] || r.Revoked.Valid || r.HasPass || !about(r.Expires, 14*24*time.Hour) {
		t.Errorf("the invite: %+v, want comment, by the owner, live, no password, ending in 14 days", r)
	}
	// One invite is one grant, for its one board: the owner made no other.
	var more int
	if err := w.pg.QueryRow(`SELECT count(*) FROM guest_grants WHERE created_by = $1 AND id::text <> $2`, w.ids["owner"], r.ID).Scan(&more); err != nil || more != 0 {
		t.Errorf("the invite made %d grants beyond its own row (%v): one invite is one grant, for one board", more, err)
	}
	mails := w.mail.to(addr)
	if len(mails) != 1 {
		t.Fatalf("%d mails to %s, want 1", len(mails), addr)
	}
	var msg struct {
		ReplyTo string `json:"reply_to"`
		Tags    []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"tags"`
	}
	_ = json.Unmarshal([]byte(mails[0]), &msg)
	tagged := false
	for _, tag := range msg.Tags {
		tagged = tagged || tag.Name == "category" && tag.Value == "board_guest"
	}
	if !tagged || msg.ReplyTo != w.email("owner") || !strings.Contains(mails[0], "Launch retro") {
		t.Errorf("the mail: tags %v, reply-to %q, want category board_guest, the owner's address and the board's title", msg.Tags, msg.ReplyTo)
	}
	token := w.tokenOf(addr, r)
	if strings.Contains(rec.Body.String(), token) {
		t.Error("the invite's answer carries the raw token: it goes only into the mail")
	}
	var usersAfter int
	if err := w.pg.QueryRow(`SELECT count(*) FROM users`).Scan(&usersAfter); err != nil || usersAfter != usersBefore {
		t.Errorf("users went from %d to %d (%v): an invited guest became a user", usersBefore, usersAfter, err)
	}
	if seats, _, err := userDomain.SeatUsage(ctx); err != nil || seats != seatsBefore {
		t.Errorf("seats went from %d to %d (%v): an invited guest took a seat", seatsBefore, seats, err)
	}

	live := w.live(token, "Priya")
	if code, _, canComment := w.authorize(live, w.board); code != http.StatusOK || !canComment {
		t.Errorf("the guest on board A: %d comment=%v, want 200 and comment", code, canComment)
	}
	t.Run("board-B", func(t *testing.T) {
		if code, _, _ := w.authorize(live, w.other); code == http.StatusOK {
			t.Errorf("the guest's live token opens board B of the same workspace: %d", code)
		}
		if rec := w.public(http.MethodPost, "/guest/board-comment", map[string]any{"board_id": w.other, "action": "add", "x": 1, "y": 1, "text": "hi"}, live); rec.Code == http.StatusOK {
			t.Errorf("the guest comments on board B: %s", said(rec))
		}
	})
	t.Run("other-kind", func(t *testing.T) {
		if rec := w.public(http.MethodPost, "/docColab/guestAuthorize", map[string]any{"doc_uuid": w.board}, live); rec.Code == http.StatusOK {
			t.Errorf("the board invite's token opens a doc's live session: %s", said(rec))
		}
		if rec := w.public(http.MethodGet, "/guest/doc-comments/"+token, nil, ""); rec.Code == http.StatusOK {
			t.Errorf("the board invite's token reads a doc's comments: %s", said(rec))
		}
	})
	t.Run("session-routes", func(t *testing.T) {
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/user/allUsers"}, {http.MethodGet, "/search/unifiedSearch/owner"},
			{http.MethodPost, "/board/searchUsers"}, {http.MethodGet, "/activity/mentions"},
			{http.MethodGet, "/board/guestLinkHistory?board_uuid=" + w.board},
		} {
			for _, bearer := range []string{live, token} {
				rec := w.public(c.method, c.path, map[string]any{"search_text": "owner"}, bearer)
				if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
					t.Errorf("%s %s with the guest's token: %s, want 401 or 403", c.method, c.path, said(rec))
				}
			}
		}
	})
	t.Run("no-share", func(t *testing.T) {
		before := w.grants(w.board)
		for _, path := range []string{"/guest/links", "/board/inviteGuest"} {
			for _, bearer := range []string{live, token} {
				rec := w.public(http.MethodPost, path, map[string]any{"resource_type": "board", "resource_id": w.board, "board_uuid": w.board,
					"capability": "edit", "email": guestAddr("friend"), "role": "edit"}, bearer)
				if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
					t.Errorf("the guest shares by POST %s: %s, want 401 or 403", path, said(rec))
				}
			}
		}
		if n := w.grants(w.board); n != before {
			t.Errorf("the guest's shares left %d grants, want %d", n, before)
		}
	})
}

// Who may invite: a co-owner, an editor while "Editors can share" is on; a
// stranger who can't read the board 404; a label with no_guest_links refuses
// an invite as it refuses a link, with the same answer.
func TestWhoInvitesABoardsGuest(t *testing.T) {
	w := newInviteWorld(t)
	t.Run("co-owner", func(t *testing.T) {
		addr := guestAddr("cora")
		r := w.mustInvite("coowner", addr, "edit", nil)
		if r.By != w.ids["coowner"] || r.Role != "edit" || len(w.mail.to(addr)) != 1 {
			t.Errorf("the co-owner's invite: %+v, %d mails, want edit by the co-owner and one mail", r, len(w.mail.to(addr)))
		}
	})
	t.Run("editor-switch-on", func(t *testing.T) {
		addr := guestAddr("eddie")
		r := w.mustInvite("editor", addr, "view", nil)
		if r.By != w.ids["editor"] || r.Role != "view" {
			t.Errorf("the editor's invite: %+v, want view by the editor", r)
		}
	})
	t.Run("non-reader", func(t *testing.T) {
		addr, before := guestAddr("sam"), w.grants(w.board)
		if rec := w.invite("stranger", addr, "view", nil); rec.Code != http.StatusNotFound || strings.HasPrefix(rec.Body.String(), "404 page") {
			t.Errorf("someone who can't read the board invites: %s, want the board's own 404", said(rec))
		}
		w.noInvite("a stranger's invite", before, addr)
	})
	t.Run("label", func(t *testing.T) {
		ctx := context.Background()
		owner := labelBusiness.Who{UserUID: w.uids["owner"], UserUUID: w.ids["owner"].String(), UserID: w.ids["owner"], Admin: true}
		name, rules := "Internal", []string{labelBusiness.RuleNoGuestLinks}
		label, err := labelBusiness.Define(ctx, owner, labelBusiness.Input{Name: &name, Rules: &rules})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := labelBusiness.Put(ctx, owner, "board", w.board, &label.ID); err != nil {
			t.Fatal(err)
		}
		link := w.as("owner", http.MethodPost, "/guest/links", map[string]any{"resource_type": "board", "resource_id": w.board, "capability": "view", "ttl_hours": 24})
		if link.Code == http.StatusOK {
			t.Fatalf("a link on a board labelled no_guest_links: %s", said(link))
		}
		_, linkWords := linkRefusal(t, link)
		addr, before := guestAddr("lena"), w.grants(w.board)
		rec := w.invite("owner", addr, "view", nil)
		if _, words := linkRefusal(t, rec); rec.Code != link.Code || words != linkWords {
			t.Errorf("an invite on a board labelled no_guest_links: %s, want %d %q as a link gets", said(rec), link.Code, linkWords)
		}
		w.noInvite("an invite under no_guest_links", before, addr)
	})
}

// With "Editors can share" off an editor may not invite (403, no row); the
// owner still may.
func TestEditorsShareOffRefusesEditors(t *testing.T) {
	w := newInviteWorld(t)
	w.dg.Mutate(t, map[string]any{"uid": w.uids["a"], "board_editors_share": false})
	addr, before := guestAddr("ed"), w.grants(w.board)
	if rec := w.invite("editor", addr, "view", nil); rec.Code != http.StatusForbidden {
		t.Errorf("an editor invites with the switch off: %s, want 403", said(rec))
	}
	w.noInvite("an editor's invite with the switch off", before, addr)
	w.mustInvite("owner", addr, "view", nil)
}

// Viewers and commenters can't share the board: 403, no row, no mail.
func TestViewersAndCommentersCannotInvite(t *testing.T) {
	w := newInviteWorld(t)
	for _, who := range []string{"viewer", "commenter"} {
		addr, before := guestAddr(who), w.grants(w.board)
		if rec := w.invite(who, addr, "view", nil); rec.Code != http.StatusForbidden {
			t.Errorf("the %s invites: %s, want 403", who, said(rec))
		}
		w.noInvite("the "+who+"'s invite", before, addr)
	}
}

// The workspace's guest policy off refuses every invite, the owner's too.
func TestGuestPolicyOffRefusesEveryInvite(t *testing.T) {
	w := newInviteWorld(t)
	if err := settingsBusiness.SetGuestAccessEnabled(false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settingsBusiness.SetGuestAccessEnabled(true) })
	for _, who := range []string{"owner", "coowner", "editor"} {
		addr, before := guestAddr(who), w.grants(w.board)
		if rec := w.invite(who, addr, "view", nil); rec.Code != http.StatusForbidden {
			t.Errorf("the %s invites with guest access off: %s, want 403", who, said(rec))
		}
		w.noInvite("an invite with guest access off", before, addr)
	}
}

// A member's address is refused 409 (whatever its case and spaces): they are
// added as a person. A second live invite to one address is refused 409; once
// the first is revoked, the address may be invited again.
func TestInviteAddresses(t *testing.T) {
	w := newInviteWorld(t)
	t.Run("member", func(t *testing.T) {
		before := w.grants(w.board)
		for _, addr := range []string{w.email("stranger"), "  " + strings.ToUpper(w.email("stranger")) + " "} {
			if rec := w.invite("owner", addr, "view", nil); rec.Code != http.StatusConflict {
				t.Errorf("inviting a member's address %q as a guest: %s, want 409", addr, said(rec))
			}
		}
		w.noInvite("a member's address", before, w.email("stranger"))
	})
	addr := guestAddr("gia")
	first := w.mustInvite("owner", addr, "view", nil)
	t.Run("second", func(t *testing.T) {
		before := w.grants(w.board)
		if rec := w.invite("coowner", strings.ToUpper(addr), "edit", nil); rec.Code != http.StatusConflict {
			t.Errorf("a second live invite to %s: %s, want 409", addr, said(rec))
		}
		if n := w.grants(w.board); n != before || len(w.mail.to(addr)) != 1 {
			t.Errorf("after a second invite: %d grants (want %d), %d mails (want 1)", n, before, len(w.mail.to(addr)))
		}
	})
	t.Run("after-revoke", func(t *testing.T) {
		if rec := w.as("owner", http.MethodPost, "/guest/links/"+first.ID+"/revoke", nil); rec.Code != http.StatusOK {
			t.Fatalf("the owner revokes the first invite: %s", said(rec))
		}
		second := w.mustInvite("owner", addr, "comment", nil)
		if second.ID == first.ID || second.Revoked.Valid {
			t.Errorf("the address invited again: %+v, want a new live invite", second)
		}
	})
}

// A guest invite is for someone from outside: an address of the workspace's
// own that is no live member's, a deactivated (removed) member's, is refused
// 409 (whatever its case and spaces), no row and no mail, so a board's invite
// is never a way back in for someone the workspace turned off; the one member
// check (principalBusiness.MembersAmong) says who is live. An outsider's
// external account (a GitHub contributor's stub, an imported Slack guest) is
// someone from outside, invited on purpose.
func TestADeactivatedMembersAddressIsNoGuest(t *testing.T) {
	w := newInviteWorld(t)
	former, outsider := uuid.New(), uuid.New()
	formerAddr, outsiderAddr := guestAddr("former"), guestAddr("outsider")
	if _, err := w.pg.Exec(`INSERT INTO users (id, email_id, username, display_name, deleted_at, created_at, updated_at)
		VALUES ($1, $2, $3, 'Former', NOW(), NOW(), NOW())`, former, formerAddr, "former-"+former.String()[:8]); err != nil {
		t.Fatalf("seed a deactivated member: %v", err)
	}
	if _, err := w.pg.Exec(`INSERT INTO users (id, email_id, username, display_name, is_external, created_at, updated_at)
		VALUES ($1, $2, $3, 'Outsider', true, NOW(), NOW())`, outsider, outsiderAddr, "outsider-"+outsider.String()[:8]); err != nil {
		t.Fatalf("seed an outsider's external account: %v", err)
	}
	// A legacy row's address stored as typed, in mixed case, before addresses
	// were normalised: the member is found whatever case it was stored in.
	legacy, legacyAddr := uuid.New(), guestAddr("legacy")
	if _, err := w.pg.Exec(`INSERT INTO users (id, email_id, username, display_name, deleted_at, created_at, updated_at)
		VALUES ($1, $2, $3, 'Legacy', NOW(), NOW(), NOW())`, legacy, strings.ToUpper(legacyAddr[:1])+legacyAddr[1:], "legacy-"+legacy.String()[:8]); err != nil {
		t.Fatalf("seed a deactivated member stored in mixed case: %v", err)
	}
	t.Run("deactivated", func(t *testing.T) {
		before := w.grants(w.board)
		for _, addr := range []string{formerAddr, "  " + strings.ToUpper(formerAddr) + " "} {
			if rec := w.invite("owner", addr, "view", nil); rec.Code != http.StatusConflict {
				t.Errorf("inviting a deactivated member's address %q as a guest: %s, want 409", addr, said(rec))
			}
		}
		w.noInvite("a deactivated member's address", before, formerAddr)
	})
	t.Run("stored-mixed-case", func(t *testing.T) {
		before := w.grants(w.board)
		rec := w.invite("owner", legacyAddr, "view", nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "deactivated member's") {
			t.Errorf("inviting %q, a deactivated member's address stored in mixed case: %s, want 409 deactivated", legacyAddr, said(rec))
		}
		w.noInvite("a deactivated member's address stored in mixed case", before, legacyAddr)
	})
	t.Run("external", func(t *testing.T) {
		w.mustInvite("owner", outsiderAddr, "view", nil)
	})
}

// The role cap: an editor invites at most at edit, so co-owner is above them
// (403); anyone else asking co-owner is told a guest takes no such role
// (400); no row either way.
func TestEditorInviteIsCappedAtTheirRole(t *testing.T) {
	w := newInviteWorld(t)
	for _, c := range []struct {
		who, role string
		want      int
	}{
		{"editor", "co-owner", http.StatusForbidden},
		{"owner", "co-owner", http.StatusBadRequest},
		{"coowner", "co-owner", http.StatusBadRequest},
		{"owner", "owner", http.StatusBadRequest},
		{"owner", "", http.StatusBadRequest},
	} {
		addr, before := guestAddr("cap"), w.grants(w.board)
		if rec := w.invite(c.who, addr, c.role, nil); rec.Code != c.want {
			t.Errorf("the %s invites as %q: %s, want %d", c.who, c.role, said(rec), c.want)
		}
		w.noInvite("an invite as "+c.role, before, addr)
	}
	w.mustInvite("editor", guestAddr("ok"), "edit", nil)
}

// The guest's role is the token's: view neither comments nor draws, comment
// comments but doesn't draw, edit draws; each comment is the grant's.
func TestInviteRoleByToken(t *testing.T) {
	w := newInviteWorld(t)
	for _, c := range []struct {
		role            string
		comments, draws bool
	}{{"view", false, false}, {"comment", true, false}, {"edit", true, true}} {
		addr := guestAddr(c.role)
		r := w.mustInvite("owner", addr, c.role, nil)
		live := w.live(w.tokenOf(addr, r), "Guest "+c.role)
		code, canEdit, canComment := w.authorize(live, w.board)
		if code != http.StatusOK || canEdit != c.draws || canComment != c.comments {
			t.Errorf("a %s guest: %d edit=%v comment=%v, want 200 edit=%v comment=%v", c.role, code, canEdit, canComment, c.draws, c.comments)
		}
		rec := w.public(http.MethodPost, "/guest/board-comment", map[string]any{"board_id": w.board, "action": "add", "x": 5, "y": 5, "text": "From " + c.role}, live)
		if (rec.Code == http.StatusOK) != c.comments {
			t.Errorf("a %s guest comments: %s, want allowed=%v", c.role, said(rec), c.comments)
		}
	}
}

// An invite lasts 7, 14 (the default), 30 or 90 days; "never" and any other
// number are refused 400; under a workspace link cap of 30 days, 90 lasts 30.
func TestInviteEnds(t *testing.T) {
	w := newInviteWorld(t)
	for _, days := range []int{7, 30, 90} {
		r := w.mustInvite("owner", guestAddr(fmt.Sprintf("d%d", days)), "view", map[string]any{"days": days})
		if !about(r.Expires, time.Duration(days)*24*time.Hour) {
			t.Errorf("an invite for %d days ends at %v", days, r.Expires)
		}
	}
	for _, extra := range []map[string]any{{"never_expires": true}, {"days": 5}, {"days": 365}, {"days": -7}} {
		addr, before := guestAddr("bad"), w.grants(w.board)
		if rec := w.invite("owner", addr, "view", extra); rec.Code != http.StatusBadRequest {
			t.Errorf("an invite with %v: %s, want 400", extra, said(rec))
		}
		w.noInvite(fmt.Sprintf("an invite with %v", extra), before, addr)
	}
	t.Run("cap", func(t *testing.T) {
		ctx := context.Background()
		changer := policyBusiness.Changer{UserID: w.ids["owner"], Email: w.email("owner")}
		if _, err := policyBusiness.Admin.Set(ctx, policyBusiness.GuestLinkMaxDays.Key, json.RawMessage("30"), changer); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = policyBusiness.Admin.Set(context.Background(), policyBusiness.GuestLinkMaxDays.Key, json.RawMessage("0"), changer)
		})
		r := w.mustInvite("owner", guestAddr("capped"), "view", map[string]any{"days": 90})
		if !about(r.Expires, 30*24*time.Hour) {
			t.Errorf("a 90-day invite under a 30-day cap ends at %v, want in 30 days", r.Expires)
		}
	})
}

// A password is optional and never in the mail; the token then needs it (or
// an unlock it gave); a new password ends every unlock given before.
func TestInvitePasswordNeverMailed(t *testing.T) {
	w := newInviteWorld(t)
	addr, password := guestAddr("pia"), "tangerine-cliff-42"
	r := w.mustInvite("owner", addr, "comment", map[string]any{"password": password})
	if !r.HasPass {
		t.Error("the invite keeps no password")
	}
	for _, raw := range w.mail.to(addr) {
		if strings.Contains(raw, password) {
			t.Error("the password is in the mail")
		}
	}
	token := w.tokenOf(addr, r)
	if rec := w.exchange(token, map[string]any{"display_name": "Pia"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("opening without the password: %s, want 401", said(rec))
	}
	rec := w.exchange(token, map[string]any{"display_name": "Pia", "password": password})
	unlock, _ := linkAnswer(t, rec)["unlock"].(string)
	if rec.Code != http.StatusOK || unlock == "" {
		t.Fatalf("opening with the password: %s, want 200 and an unlock", said(rec))
	}
	if rec := w.public(http.MethodGet, "/guest/board-polls/"+token+"?k="+unlock, nil, ""); rec.Code != http.StatusOK {
		t.Errorf("reading the board's polls with the unlock: %s", said(rec))
	}
	if rec := w.public(http.MethodGet, "/guest/board-polls/"+token, nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("reading the board's polls without the unlock: %s, want 404", said(rec))
	}
	t.Run("new-password", func(t *testing.T) {
		if rec := w.as("owner", http.MethodPatch, "/guest/links/"+r.ID, map[string]any{"password": "mango-river-77"}); rec.Code != http.StatusOK {
			t.Fatalf("the owner sets a new password: %s", said(rec))
		}
		if rec := w.exchange(token, map[string]any{"display_name": "Pia", "unlock": unlock}); rec.Code != http.StatusUnauthorized {
			t.Errorf("the old unlock after a new password: %s, want 401", said(rec))
		}
		if rec := w.public(http.MethodGet, "/guest/board-polls/"+token+"?k="+unlock, nil, ""); rec.Code != http.StatusNotFound {
			t.Errorf("the old unlock reads the polls after a new password: %s, want 404", said(rec))
		}
	})
}

// A revoke ends an invite in place: revoked_at set, the row kept, its token
// and its live token refused at once.
func TestRevokeEndsAnInviteInPlace(t *testing.T) {
	w := newInviteWorld(t)
	addr := guestAddr("rae")
	r := w.mustInvite("owner", addr, "edit", nil)
	token := w.tokenOf(addr, r)
	live := w.live(token, "Rae")
	if rec := w.as("coowner", http.MethodPost, "/guest/links/"+r.ID+"/revoke", nil); rec.Code != http.StatusOK {
		t.Fatalf("the co-owner revokes the invite: %s", said(rec))
	}
	got, err := w.rowByID(r.ID)
	if err != nil || !got.Revoked.Valid {
		t.Errorf("the revoked invite: %+v %v, want the row kept with revoked_at", got, err)
	}
	if rec := w.exchange(token, map[string]any{"display_name": "Rae"}); rec.Code != http.StatusNotFound {
		t.Errorf("opening a revoked invite: %s, want 404", said(rec))
	}
	if code, _, _ := w.authorize(live, w.board); code != http.StatusUnauthorized {
		t.Errorf("a revoked invite's live token: %d, want 401", code)
	}
}

// Past its end an invite is refused at once, before any sweep, its row kept.
func TestAnInviteEndsAtItsEnd(t *testing.T) {
	w := newInviteWorld(t)
	addr := guestAddr("eli")
	r := w.mustInvite("owner", addr, "comment", map[string]any{"days": 7})
	token := w.tokenOf(addr, r)
	live := w.live(token, "Eli")
	if _, err := w.pg.Exec(`UPDATE guest_grants SET expires_at = NOW() - interval '1 minute' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if rec := w.exchange(token, map[string]any{"display_name": "Eli"}); rec.Code != http.StatusNotFound {
		t.Errorf("opening an invite past its end: %s, want 404", said(rec))
	}
	if code, _, _ := w.authorize(live, w.board); code != http.StatusUnauthorized {
		t.Errorf("a live token past its invite's end: %d, want 401", code)
	}
	if got, err := w.rowByID(r.ID); err != nil || got.Revoked.Valid {
		t.Errorf("the ended invite's row: %+v %v, want it kept, not revoked", got, err)
	}
}

// A mail the mailer refuses leaves no live invite: the grant is revoked (its
// row kept) and the inviter is told 503 with the mailer's reason.
func TestAnUnsentInviteIsRevoked(t *testing.T) {
	w := newInviteWorld(t)
	w.mail.refuse = http.StatusUnprocessableEntity
	addr := guestAddr("una")
	rec := w.invite("owner", addr, "comment", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("an invite the mailer refuses: %s, want 503", said(rec))
	}
	if _, words := linkRefusal(t, rec); words == "" {
		t.Errorf("a refused mail's answer says nothing: %s", said(rec))
	}
	r, err := w.row(w.board, addr)
	if err != nil || !r.Revoked.Valid {
		t.Errorf("the unsent invite: %+v %v, want its row kept and revoked", r, err)
	}
}

// On the demo no mail is sent to anyone: the invite is made and the answer
// says it was not sent on the demo.
func TestAnInviteOnTheDemoSendsNoMail(t *testing.T) {
	w := newInviteWorld(t)
	t.Setenv("DEMO_MODE", "true")
	addr := guestAddr("dee")
	rec := w.invite("owner", addr, "view", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not sent on the demo") {
		t.Errorf("an invite on the demo: %s, want 200 saying it was not sent on the demo", said(rec))
	}
	if got := w.mail.to(addr); len(got) != 0 {
		t.Errorf("%d mails on the demo, want none", len(got))
	}
	if r, err := w.row(w.board, addr); err != nil || r.Revoked.Valid {
		t.Errorf("the demo's invite: %+v %v, want a live row", r, err)
	}
}
