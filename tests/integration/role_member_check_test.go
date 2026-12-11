//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"

	commandAdapter "github.com/akashc777/OneCamp/adapter/Command"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	appBusiness "github.com/akashc777/OneCamp/business/App"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	commandBusiness "github.com/akashc777/OneCamp/business/Command"
	teamBusiness "github.com/akashc777/OneCamp/business/Team"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	teamController "github.com/akashc777/OneCamp/controllers/Team"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	bookingModel "github.com/akashc777/OneCamp/models/postgres/Booking"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

// nodeUID is the graph uid of the one node whose key is id.
func nodeUID(t *testing.T, dg *integration.DgraphEnv, key, id string) string {
	t.Helper()
	var got struct {
		N []struct {
			UID string `json:"uid"`
		} `json:"n"`
	}
	if err := json.Unmarshal(dg.Query(t, `{ n(func: eq(`+key+`, "`+id+`")) { uid } }`), &got); err != nil || len(got.N) != 1 {
		t.Fatalf("the node with %s %s: %+v %v", key, id, got, err)
	}
	return got.N[0].UID
}

// edgeHolders is who holds edge on the node whose key is id, by user uuid.
func edgeHolders(t *testing.T, dg *integration.DgraphEnv, key, id, edge string) map[string]bool {
	t.Helper()
	var got struct {
		N []map[string][]struct {
			UUID string `json:"user_uuid"`
		} `json:"n"`
	}
	if err := json.Unmarshal(dg.Query(t, `{ n(func: eq(`+key+`, "`+id+`")) { `+edge+` { user_uuid } } }`), &got); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, n := range got.N {
		for _, u := range n[edge] {
			out[u.UUID] = true
		}
	}
	return out
}

// deactivatedEverywhere writes id's deletion time in both stores; the graph
// node is found by its user uuid.
func deactivatedEverywhere(t *testing.T, env *integration.Env, dg *integration.DgraphEnv, id uuid.UUID) {
	t.Helper()
	deactivatedInPostgres(t, env, id)
	dg.Mutate(t, []map[string]any{{"uid": nodeUID(t, dg, "user_uuid", id.String()), "user_deleted_at": time.Now().UTC().Format(time.RFC3339)}})
}

// deactivatedInPostgres writes id's deletion time in Postgres alone: the
// graph's write hasn't landed yet (DeactivateUser writes Postgres first).
func deactivatedInPostgres(t *testing.T, env *integration.Env, id uuid.UUID) {
	t.Helper()
	if _, err := env.PG.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// refusedAsDeactivated is a role change answered 409 in words that say the
// person's account is deactivated.
func refusedAsDeactivated(t *testing.T, what string, code int, body string) {
	t.Helper()
	if code != http.StatusConflict || !strings.Contains(body, "deactivated") {
		t.Errorf("%s: %d %s, want 409 saying their account is deactivated", what, code, body)
	}
}

// Only a live member of the workspace is made a channel's manager. Someone on
// the channel who is deactivated, in both stores or in Postgres alone, is
// refused in the channel's words, and an app's bot placed on it is refused as
// the channel refuses anyone from outside; none of them is written to the
// channel's managers (ch_moderators). A member on it is made one.
func TestAChannelsManagerIsAMember(t *testing.T) {
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	ctx := context.Background()
	people := livePeople(t, env, "sam", "lee", "gone", "drift")
	open, roomID := false, uuid.New()
	room := roomID.String()
	seedChannelPeople(t, dg, people, map[string]seededChannel{"room": {id: roomID, private: &open, members: []string{"lee", "gone", "drift"}}})
	deactivatedEverywhere(t, env, dg, people["gone"])
	deactivatedInPostgres(t, env, people["drift"])
	app, err := userBusiness.EnsureAppBot(ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	if err := channelBusiness.AddChannelBotMemberEdge(ctx, roomID, app.DgraphUID); err != nil {
		t.Fatalf("place the app's bot on the channel: %v", err)
	}
	ask := channelAsker(t, people)
	promote := func(id string) (int, string) {
		return ask("sam", http.MethodPost, "/ch/addModerator", `{"channel_id":"`+room+`","user_id":"`+id+`"}`)
	}
	for _, c := range []struct{ who, id string }{
		{"someone deactivated in both stores", people["gone"].String()},
		{"someone deactivated in Postgres alone", people["drift"].String()},
	} {
		code, body := promote(c.id)
		refusedAsDeactivated(t, "making "+c.who+" a manager", code, body)
		if edgeHolders(t, dg, "ch_uuid", room, "ch_moderators")[c.id] {
			t.Errorf("%s manages the channel after the request, want nothing written", c.who)
		}
	}
	if code, body := promote(app.UUID); code != http.StatusBadRequest {
		t.Errorf("making an app's bot a manager: %d %s, want 400", code, body)
	}
	if edgeHolders(t, dg, "ch_uuid", room, "ch_moderators")[app.UUID] {
		t.Errorf("an app's bot manages the channel after the request, want nothing written")
	}
	if code, body := promote(people["lee"].String()); code != http.StatusOK || !edgeHolders(t, dg, "ch_uuid", room, "ch_moderators")[people["lee"].String()] {
		t.Errorf("making a member a manager: %d %s, want 200 and a manager", code, body)
	}
}

// A project role is given only to a live member of the workspace: someone in
// the project who is deactivated, in Postgres alone or in both stores, is
// refused whether given a role or made an admin, and neither their role row
// nor the project's admin edge is written.
func TestAProjectRoleIsGivenOnlyToAMember(t *testing.T) {
	w := seedWorkWorld(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	deactivatedInPostgres(t, w.env, w.people["ben"])
	cy := w.people["cy"]
	deactivatedEverywhere(t, w.env, w.dg, cy)
	w.dg.Mutate(t, []map[string]any{{"uid": nodeUID(t, w.dg, "project_uuid", w.project),
		"project_members": []map[string]any{{"uid": nodeUID(t, w.dg, "user_uuid", cy.String())}}}})
	call := func(h http.HandlerFunc, person string, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		rc := chi.NewRouteContext()
		rc.URLParams.Add("project_uuid", w.project)
		rc.URLParams.Add("user_uuid", person)
		c := context.WithValue(context.WithValue(ctx, helpers.UserInfoContextKey, w.account("ana")), chi.RouteCtxKey, rc)
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(c))
		return rec.Code, rec.Body.String()
	}
	for _, p := range []struct{ who, name string }{
		{"someone deactivated in Postgres alone", "ben"},
		{"someone deactivated in both stores", "cy"},
	} {
		id := w.people[p.name].String()
		for _, r := range []struct {
			what string
			h    http.HandlerFunc
			body any
		}{
			{"giving " + p.who + " the admin role", projectController.SetMemberRole, map[string]string{"role": "admin"}},
			{"making " + p.who + " an admin", projectController.AddAdminMemberToProject, map[string]string{"project_uuid": w.project, "user_uuid": id}},
		} {
			code, body := call(r.h, id, r.body)
			refusedAsDeactivated(t, r.what, code, body)
		}
		if edgeHolders(t, w.dg, "project_uuid", w.project, "project_admins")[id] {
			t.Errorf("%s is on the project's admins after the requests, want nothing written", p.who)
		}
		var rows int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM project_roles WHERE project_id = $1 AND user_id = $2`, w.project, id).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Errorf("%s has %d role rows after the requests, want none written", p.who, rows)
		}
	}
	// An app's bot on the project is given no role either (bots are external by class).
	t.Setenv("APP_SECRET_KEK", "role-member-check-project-kek")
	bot, err := userBusiness.EnsureAppBot(ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	w.dg.Mutate(t, []map[string]any{{"uid": nodeUID(t, w.dg, "project_uuid", w.project),
		"project_members": []map[string]any{{"uid": nodeUID(t, w.dg, "user_uuid", bot.UUID)}}}})
	for _, r := range []struct {
		what string
		h    http.HandlerFunc
		body any
	}{
		{"giving an app's bot the admin role", projectController.SetMemberRole, map[string]string{"role": "admin"}},
		{"making an app's bot an admin", projectController.AddAdminMemberToProject, map[string]string{"project_uuid": w.project, "user_uuid": bot.UUID}},
	} {
		if code, body := call(r.h, bot.UUID, r.body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", r.what, code, body)
		}
	}
	if edgeHolders(t, w.dg, "project_uuid", w.project, "project_admins")[bot.UUID] {
		t.Error("an app's bot is on the project's admins after the requests, want nothing written")
	}
}

// asOwner runs handler as the workspace's owner with body, and answers its
// status and words.
func asOwner(lr *landReady, handler http.HandlerFunc, body any) (int, string) {
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
		WithContext(context.WithValue(lr.ctx, helpers.UserInfoContextKey, lr.owner)))
	return rec.Code, rec.Body.String()
}

// A team's admin is a live member of the workspace: someone on the team who
// is deactivated, in both stores or in Postgres alone, is refused and not
// written to the team's admins.
func TestATeamsAdminIsAMember(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "role-member-check-team-kek")
	lr := setupLandReady(t)
	team, err := teamBusiness.CreateTeam(lr.ctx, "Field crew", &lr.owner)
	if err != nil {
		t.Fatal(err)
	}
	people := map[string]uuid.UUID{}
	for _, name := range []string{"sam", "kim"} {
		id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, name+"@example.test", name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatal(err)
		}
		act(t, lr, teamController.AddMemberToTeam, http.MethodPost, map[string]string{"team_uuid": team.Uuid, "member_uuid": id.String()})
		people[name] = id
	}
	act(t, lr, userController.DeactivateUser, http.MethodPost, map[string]string{"user_uuid": people["sam"].String()})
	deactivatedInPostgres(t, lr.env, people["kim"])
	for _, p := range []struct{ who, name string }{
		{"someone deactivated in both stores", "sam"},
		{"someone deactivated in Postgres alone", "kim"},
	} {
		id := people[p.name].String()
		code, body := asOwner(lr, teamController.AddAdminMemberToTeam, map[string]string{"team_uuid": team.Uuid, "member_uuid": id})
		refusedAsDeactivated(t, "making "+p.who+" the team's admin", code, body)
		if edgeHolders(t, lr.dg, "team_uuid", team.Uuid, "team_admins")[id] {
			t.Errorf("%s is the team's admin after the request, want nothing written", p.who)
		}
	}
	// An app's bot on the team is made no admin of it either (bots are external by class).
	bot, err := userBusiness.EnsureAppBot(lr.ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	lr.dg.Mutate(t, []map[string]any{{"uid": nodeUID(t, lr.dg, "team_uuid", team.Uuid),
		"team_members": []map[string]any{{"uid": nodeUID(t, lr.dg, "user_uuid", bot.UUID)}}}})
	if code, body := asOwner(lr, teamController.AddAdminMemberToTeam, map[string]string{"team_uuid": team.Uuid, "member_uuid": bot.UUID}); code != http.StatusBadRequest {
		t.Errorf("making an app's bot the team's admin: %d %s, want 400", code, body)
	}
	if edgeHolders(t, lr.dg, "team_uuid", team.Uuid, "team_admins")[bot.UUID] {
		t.Error("an app's bot is the team's admin after the request, want nothing written")
	}
}

// A workspace admin is a live member of the workspace: someone deactivated,
// in both stores or in Postgres alone, and an app's bot are refused, and no
// admin row is written for their address.
func TestAWorkspaceAdminIsAMember(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "role-member-check-admin-kek")
	lr := setupLandReady(t)
	people := map[string]uuid.UUID{}
	for _, name := range []string{"dana", "kit"} {
		id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, name+"@example.test", name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatal(err)
		}
		people[name] = id
	}
	act(t, lr, userController.DeactivateUser, http.MethodPost, map[string]string{"user_uuid": people["dana"].String()})
	deactivatedInPostgres(t, lr.env, people["kit"])
	app, err := userBusiness.EnsureAppBot(lr.ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	adminRows := func(id string) int {
		t.Helper()
		var n int
		if err := lr.env.PG.QueryRow(`SELECT count(*) FROM admin_users a JOIN users u ON LOWER(a.email_id) = LOWER(u.email_id)
			WHERE u.id = $1 AND a.deleted_at IS NULL`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, p := range []struct {
		who, id string
		code    int
	}{
		{"someone deactivated in both stores", people["dana"].String(), http.StatusConflict},
		{"someone deactivated in Postgres alone", people["kit"].String(), http.StatusConflict},
		{"an app's bot", app.UUID, http.StatusBadRequest},
	} {
		code, body := asOwner(lr, userController.CreateAdmin, map[string]string{"user_uuid": p.id})
		if p.code == http.StatusConflict {
			refusedAsDeactivated(t, "making "+p.who+" a workspace admin", code, body)
		} else if code != p.code {
			t.Errorf("making %s a workspace admin: %d %s, want %d", p.who, code, body, p.code)
		}
		if n := adminRows(p.id); n != 0 {
			t.Errorf("%s has %d live admin rows after the request, want none written", p.who, n)
		}
	}
}

// An app's bot never acts as a workspace admin: whatever the admin screen was
// asked to do for it, neither a session in the bot's name nor its app's own
// credential gets through a route that only an admin may use, even with a
// live admin row: the session check refuses the bot as no member.
func TestAnAppsBotNeverActsAsAWorkspaceAdmin(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "role-member-check-bot-kek")
	lr := setupLandReady(t)
	view, err := commandBusiness.CreateApp(lr.ctx, commandAdapter.CreateAppRequest{Slug: "kite-app", Name: "Kite app", Kind: "external"}, lr.owner.UserPostgresInfo.Id)
	if err != nil {
		t.Fatalf("the app: %v", err)
	}
	appID := uuid.MustParse(view.ID)
	if _, err := appBusiness.SetAccess(lr.ctx, appID, []string{"tables:read"}, appBusiness.Audience{}, ""); err != nil {
		t.Fatalf("the app's access: %v", err)
	}
	made, err := appBusiness.MintToken(lr.ctx, appID, "ci", []string{"tables:read"}, 0)
	if err != nil {
		t.Fatalf("the app's credential: %v", err)
	}
	auth, err := apiTokenBusiness.Validate(lr.ctx, made.Plaintext)
	if err != nil || auth == nil || auth.AppBotUserID == nil || *auth.AppBotUserID != auth.UserID {
		t.Fatalf("the app's credential does not act as its bot: %+v %v", auth, err)
	}
	bot := auth.UserID.String()

	code, body := asOwner(lr, userController.CreateAdmin, map[string]string{"user_uuid": bot})
	t.Logf("asking to make the app's bot a workspace admin: %d %s", code, body)
	// Whatever the admin screen answered, the bot holds a live admin row from
	// here on, written directly: every probe below meets a bot Postgres calls
	// an admin, so what refuses it is the session's member check, never a
	// missing admin row.
	if _, err := lr.env.PG.Exec(`INSERT INTO admin_users (email_id) SELECT email_id FROM users WHERE id = $1
		ON CONFLICT (email_id) DO UPDATE SET deleted_at = NULL`, bot); err != nil {
		t.Fatalf("the bot's admin row: %v", err)
	}
	var rows int
	if err := lr.env.PG.QueryRow(`SELECT count(*) FROM admin_users a JOIN users u ON LOWER(a.email_id) = LOWER(u.email_id)
		WHERE u.id = $1 AND a.deleted_at IS NULL`, bot).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the app's bot has %d live admin rows after writing one, want 1", rows)
	}

	routes := router.Routes()
	send := func(req *http.Request) (int, string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	session, err := helpers.SignSessionToken(bot, helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	// A session in the bot's name is no session at all: the session check
	// (middleware.VerifyAuthOnlyPostgres) finds the bot live and refuses it as
	// no member (401), where the owner's session, signed the same way, is let
	// through, so nothing before that check refuses it.
	ownerSession, err := helpers.SignSessionToken(lr.owner.UserPostgresInfo.Id.String(), helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	profile := func(s string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/basicSelfProfile", nil)
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: s})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		return send(req)
	}
	if code, body := profile(ownerSession); code != http.StatusOK {
		t.Fatalf("the owner's own session on /basicSelfProfile: %d %.200s, want 200", code, body)
	}
	if code, body := profile(session); code != http.StatusUnauthorized {
		t.Errorf("a session in the app's bot's name read /basicSelfProfile: %d %.200s, want 401 (no member, no session)", code, body)
	}
	for _, path := range []string{"/admin/getAllAdminUsers", "/admin/getAllUsersList"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: session})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		if code, body := send(req); code < 400 {
			t.Errorf("a session in the app's bot's name read %s: %d %.200s, want it refused", path, code, body)
		}
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+made.Plaintext)
		if code, body := send(req); code < 400 {
			t.Errorf("the app's own credential read %s: %d %.200s, want it refused", path, code, body)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+made.Plaintext)
	code, body = send(req)
	t.Logf("the app's credential on /v1/me: %d %.200s", code, body)
}

// A booking page's hosts are the people the member rule names, the same as
// before it was built from userDomain.MemberWhere: a live member is one, and
// someone deactivated or an app's bot is not.
func TestABookingPagesHostsAreLiveMembers(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "role-member-check-hosts-kek")
	lr := setupLandReady(t)
	people := map[string]uuid.UUID{}
	for _, name := range []string{"hal", "ida"} {
		id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, name+"@example.test", name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatal(err)
		}
		people[name] = id
	}
	deactivatedInPostgres(t, lr.env, people["ida"])
	app, err := userBusiness.EnsureAppBot(lr.ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	ids := []uuid.UUID{people["hal"], people["ida"], uuid.MustParse(app.UUID)}

	before := map[uuid.UUID]bool{}
	rows, err := lr.env.PG.Query(`SELECT id FROM users WHERE id = ANY($1::uuid[])
	AND deleted_at IS NULL AND is_bot = false AND is_external = false`, pq.Array(ids))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		before[id] = true
	}
	rows.Close()
	now, err := bookingModel.EligibleHosts(lr.ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]bool{people["hal"]: true}
	for _, got := range []map[uuid.UUID]bool{before, now} {
		if len(got) != len(want) || !got[people["hal"]] {
			t.Errorf("the hosts %v, want only the live member %s (before %v)", got, people["hal"], before)
		}
	}
}
