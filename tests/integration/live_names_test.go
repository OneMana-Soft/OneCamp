//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	dmAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	channelController "github.com/akashc777/OneCamp/controllers/Channel"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	conversationController "github.com/akashc777/OneCamp/controllers/Conversation"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	teamController "github.com/akashc777/OneCamp/controllers/Team"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	teamDomain "github.com/akashc777/OneCamp/domain/Team"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// nameAnswer is a handler's JSON answer: what the client acts on (code), what the
// person reads (msg), and the rest.
type nameAnswer map[string]any

func (a nameAnswer) str(k string) string { s, _ := a[k].(string); return s }

// hitAs runs handler as who (the auth middleware's UserInfo), with the
// route's parameters, a query and a JSON body; it answers the status and the
// JSON body.
func hitAs(t *testing.T, who userModels.UserInfo, h http.HandlerFunc, method, target string, params map[string]string, body any) (int, nameAnswer) {
	t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	rc := chi.NewRouteContext()
	for k, v := range params {
		rc.URLParams.Add(k, v)
	}
	ctx := context.WithValue(context.WithValue(context.Background(), helpers.UserInfoContextKey, who), chi.RouteCtxKey, rc)
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, rd).WithContext(ctx))
	got := nameAnswer{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	return rec.Code, got
}

// nameTaken checks a clash's one answer: 409, code name_taken, the name, and
// these words.
func nameTaken(t *testing.T, what string, code int, got nameAnswer, name, words string) {
	t.Helper()
	if code != http.StatusConflict || got.str("code") != "name_taken" || got.str("name") != name || got.str("msg") != words {
		t.Errorf("%s: %d code=%q name=%q msg=%q; want 409 code=name_taken name=%q msg=%q", what, code, got.str("code"), got.str("name"), got.str("msg"), name, words)
	}
}

func stubSearch(t *testing.T) {
	t.Helper()
	search := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(rw, `{"took":1,"errors":false,"items":[],"updated":0,"failures":[],"result":"updated","_id":"x"}`)
	}))
	t.Cleanup(search.Close)
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client
	t.Cleanup(firebaseInit.ObservePushesForTest(func(map[string]string, []string) {}))
}

// V-1470: every delete is soft, and a deleted project kept its name taken in
// its team for ever: New project with that name answered 409 "This team
// already has a project named ..." while the team showed none. A project's
// name is unique among the team's LIVE projects now; a restore or a rename
// onto a live one's name is the one 409 name_taken.
func TestADeletedProjectFreesItsName(t *testing.T) {
	w := seedWorkWorld(t)
	stubSearch(t)
	ctx := context.Background()
	team := uuid.MustParse(w.team)
	liveID := func(name string) string {
		t.Helper()
		var id string
		if err := w.env.PG.QueryRow(`SELECT id FROM projects WHERE team_id = $1 AND project_name = $2 AND deleted_at IS NULL`, team, name).Scan(&id); err != nil {
			t.Fatalf("the live %q: %v", name, err)
		}
		return id
	}
	create := func(name string) (int, nameAnswer) {
		return hitAs(t, w.account("dee"), projectController.CreateProject, http.MethodPost, "/", nil, map[string]string{"project_team_uuid": w.team, "project_name": name})
	}

	if code, got := hitAs(t, w.account("ana"), projectController.ArchiveProject, http.MethodPost, "/", nil, map[string]string{"project_uuid": w.project}); code != http.StatusOK {
		t.Fatalf("archiving Website: %d %v", code, got)
	}
	// The pre-checks count live projects only.
	if exist, err := projectDomain.CheckIfProjectExistByProjectNameAndTeamID(ctx, "Website", team); err != nil || exist {
		t.Errorf("an archived Website still counts as taken: %v %v", exist, err)
	}
	if taken, err := projectBusiness.TakenProjectNames(ctx, team, []string{"Website"}); err != nil || taken["Website"] {
		t.Errorf("TakenProjectNames counts the archived Website: %v %v", taken, err)
	}
	// addFile is the Files tab's add (POST /project/addAttachment) of a file
	// who uploaded to the project, as /uploadFile leaves its row.
	addFile := func(who, project string) (int, nameAnswer) {
		t.Helper()
		file := uuid.NewString()
		if _, err := w.env.PG.Exec(`INSERT INTO attachments (id, obj_key, src_key, src_value, created_by) VALUES ($1, $2, 'project', $3, $4)`,
			file, w.people[who].String()+"/"+file+"_brief.txt", project, w.people[who]); err != nil {
			t.Fatalf("%s's upload: %v", who, err)
		}
		return hitAs(t, w.account(who), projectController.AddAttachmentToProjectDgraph, http.MethodPost, "/", nil, map[string]any{
			"project_uuid": project,
			"project_attachments": []map[string]any{{"attachment_uuid": file, "attachment_file_name": "brief.txt", "attachment_size": 9,
				"attachment_type": "document", "attachment_raw_type": "text/plain"}},
		})
	}
	// refused is the archived refusal (V-1491, BH1-C3): an archived project
	// takes no new files until it is restored, so the add never reaches the
	// write that used to bring it back.
	refused := func(what string, code int, got nameAnswer) {
		t.Helper()
		if s := fmt.Sprint(got); code != http.StatusForbidden || !strings.Contains(s, "archived") || !strings.Contains(s, "Restore it first") {
			t.Errorf("%s: %d %v; want 403 with the archived refusal", what, code, got)
		}
	}
	stillArchived := func(name, id string) {
		t.Helper()
		var archived bool
		if err := w.env.PG.QueryRow(`SELECT deleted_at IS NOT NULL FROM projects WHERE id = $1`, id).Scan(&archived); err != nil || !archived {
			t.Errorf("adding a file brought the archived %s back (archived=%v, %v)", name, archived, err)
		}
	}

	code, got := create("Website")
	if code != http.StatusOK {
		t.Fatalf("a new Website after the old one was deleted: %d %v", code, got)
	}
	website := liveID("Website")

	// Adding a file to the archived Website set deleted_at back to NULL, so
	// with a live Website it failed on the live name key, and without one it
	// quietly took the name back. Now the archived project refuses the file.
	code, got = addFile("ben", w.project)
	refused("ben adds a file to the archived Website while a live one exists", code, got)
	stillArchived("Website", w.project)
	var liveWebsites int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM projects WHERE team_id = $1 AND project_name = 'Website' AND deleted_at IS NULL`, team).Scan(&liveWebsites); err != nil || liveWebsites != 1 || liveID("Website") != website {
		t.Errorf("after the add, live Websites = %d (%v); want only %s", liveWebsites, err, website)
	}

	code, got = hitAs(t, w.account("ana"), projectController.UnArchiveProject, http.MethodPost, "/", nil, map[string]string{"project_uuid": w.project})
	nameTaken(t, "restoring the old Website", code, got, "Website", `This team already has a project named "Website". Rename that one, then restore this one.`)

	code, got = create("Website")
	nameTaken(t, "a second live Website", code, got, "Website", `This team already has a project named "Website".`)

	if code, got := create("Docs"); code != http.StatusOK {
		t.Fatalf("making Docs: %d %v", code, got)
	}
	code, got = hitAs(t, w.account("dee"), projectController.UpdateProjectName, http.MethodPost, "/", nil, map[string]string{"project_uuid": liveID("Docs"), "project_name": "Website"})
	nameTaken(t, "renaming Docs onto Website", code, got, "Website", `This team already has a project named "Website".`)

	// With no live twin, a file offered to the archived Docs leaves it
	// archived, and its name free for a new Docs.
	docs := liveID("Docs")
	if code, got := hitAs(t, w.account("dee"), projectController.ArchiveProject, http.MethodPost, "/", nil, map[string]string{"project_uuid": docs}); code != http.StatusOK {
		t.Fatalf("archiving Docs: %d %v", code, got)
	}
	code, got = addFile("dee", docs)
	refused("dee adds a file to the archived Docs", code, got)
	stillArchived("Docs", docs)
	if code, got := create("Docs"); code != http.StatusOK {
		t.Errorf("a new Docs after a file was added to the archived one: %d %v; want 200", code, got)
	}
}

// V-1480: a deleted team kept its name taken: create answered 400 "team name
// already exists", a rename onto a name 400 "Failed to update team name", and
// a restore "Failed to archive team". A team's name is unique among live
// teams now, and every clash is the one 409 name_taken.
func TestADeletedTeamFreesItsName(t *testing.T) {
	w := seedWorkWorld(t)
	stubSearch(t)
	ctx := context.Background()
	wes := w.account("wes")
	if !wes.UserPostgresInfo.IsAdmin {
		t.Fatal("wes isn't a workspace admin")
	}
	liveID := func(name string) string {
		t.Helper()
		var id string
		if err := w.env.PG.QueryRow(`SELECT id FROM teams WHERE team_name = $1 AND deleted_at IS NULL`, name).Scan(&id); err != nil {
			t.Fatalf("the live team %q: %v", name, err)
		}
		return id
	}
	create := func(name string) (int, nameAnswer) {
		return hitAs(t, wes, teamController.CreateTeam, http.MethodPost, "/", nil, map[string]string{"team_name": name})
	}

	if code, got := create("Ops"); code != http.StatusOK {
		t.Fatalf("making Ops: %d %v", code, got)
	}
	ops := liveID("Ops")
	if code, got := hitAs(t, wes, teamController.ArchiveTeam, http.MethodPost, "/", nil, map[string]string{"team_uuid": ops}); code != http.StatusOK {
		t.Fatalf("deleting Ops: %d %v", code, got)
	}
	if exist, err := teamDomain.CheckIfTeamExistByTeamName(ctx, "Ops"); err != nil || exist {
		t.Errorf("a deleted Ops still counts as taken: %v %v", exist, err)
	}
	if code, got := hitAs(t, wes, teamController.CheckIfTeamNameExist, http.MethodGet, "/?team_name=Ops", nil, nil); code != http.StatusOK || got["exists"] != false {
		t.Errorf("the name check while typing says a deleted team's name is taken: %d %v", code, got)
	}
	if code, got := create("Ops"); code != http.StatusOK {
		t.Fatalf("a new Ops after the old one was deleted: %d %v", code, got)
	}

	code, got := hitAs(t, wes, teamController.UnArchiveTeam, http.MethodPost, "/", nil, map[string]string{"team_uuid": ops})
	nameTaken(t, "restoring the old Ops", code, got, "Ops", `A team named "Ops" already exists. Rename that one, then restore this one.`)

	code, got = create("Web")
	nameTaken(t, "a second live Web", code, got, "Web", `A team named "Web" already exists.`)

	if code, got := create("Infra"); code != http.StatusOK {
		t.Fatalf("making Infra: %d %v", code, got)
	}
	code, got = hitAs(t, w.account("wes"), teamController.UpdateTeamName, http.MethodPost, "/", nil, map[string]string{"team_uuid": liveID("Infra"), "team_name": "Ops"})
	nameTaken(t, "renaming Infra onto Ops", code, got, "Ops", `A team named "Ops" already exists.`)
}

// V-1479, as main ruled on 24 Nov: an archived channel keeps its name
// (Slack), and every place a name meets one says so and offers Restore to
// those who may restore it. A live channel's name keeps today's words; every
// clash is the one 409 name_taken.
func TestAnArchivedChannelKeepsItsNameAndSaysSo(t *testing.T) {
	w := newIndexWorld(t, "mod", "member", "wsadmin")
	t.Cleanup(firebaseInit.ObservePushesForTest(func(map[string]string, []string) {}))
	mod, member, wsadmin := *w.info(t, "mod"), *w.info(t, "member"), *w.info(t, "wsadmin")
	mod.UserPostgresInfo.IsAdmin, member.UserPostgresInfo.IsAdmin, wsadmin.UserPostgresInfo.IsAdmin = false, false, true
	chID := func(name string) string {
		t.Helper()
		var id string
		if err := w.env.PG.QueryRow(`SELECT id FROM channels WHERE ch_name = $1`, name).Scan(&id); err != nil {
			t.Fatalf("#%s: %v", name, err)
		}
		return id
	}
	create := func(name string) (int, nameAnswer) {
		return hitAs(t, mod, channelController.CreateChannel, http.MethodPost, "/", nil, map[string]any{"channel_name": name})
	}
	rename := func(id, name string) (int, nameAnswer) {
		return hitAs(t, mod, channelController.UpdateChannelInfo, http.MethodPost, "/", nil, map[string]any{"channel_uuid": id, "channel_name": name})
	}
	check := func(who userModels.UserInfo, name string) nameAnswer {
		t.Helper()
		code, got := hitAs(t, who, channelController.GetIfChannelNameIsAvailable, http.MethodGet, "/?ch_name="+name, nil, nil)
		if code != http.StatusOK {
			t.Fatalf("checking #%s: %d %v", name, code, got)
		}
		return got
	}
	archivedWords := "#launch belongs to an archived channel. Restore it or choose another name."

	for _, name := range []string{"launch", "live", "other"} {
		if code, got := create(name); code != http.StatusOK {
			t.Fatalf("making #%s: %d %v", name, code, got)
		}
	}
	launch := chID("launch")
	if code, got := hitAs(t, mod, channelController.UpdateChannelInfo, http.MethodPost, "/", nil, map[string]any{"channel_uuid": launch, "channel_name": "launch", "channel_archived": true}); code != http.StatusOK {
		t.Fatalf("archiving #launch: %d %v", code, got)
	}

	code, got := create("launch")
	nameTaken(t, "a new #launch", code, got, "launch", archivedWords)
	code, got = create("live")
	nameTaken(t, "a second #live", code, got, "live", `A channel named "live" already exists.`)

	// The check while typing says which, and offers the restore to those the
	// restore route lets restore it: its admins and the workspace's admins.
	for who, info := range map[string]userModels.UserInfo{"its admin": mod, "a workspace admin": wsadmin} {
		got := check(info, "launch")
		if got["exists"] != true || got["archived"] != true || got["may_restore"] != true || got.str("channel_uuid") != launch {
			t.Errorf("%s checking #launch: %v; want exists, archived, may_restore and its id", who, got)
		}
	}
	if got := check(member, "launch"); got["exists"] != true || got["archived"] != true || got["may_restore"] == true || got["channel_uuid"] != nil {
		t.Errorf("a member who may not restore it checking #launch: %v; want archived, no restore, no id", got)
	}
	if got := check(member, "live"); got["exists"] != true || got["archived"] == true {
		t.Errorf("checking the live #live: %v", got)
	}

	code, got = rename(chID("other"), "launch")
	nameTaken(t, "renaming #other onto the archived #launch", code, got, "launch", archivedWords)
	code, got = rename(chID("other"), "live")
	nameTaken(t, "renaming #other onto #live", code, got, "live", `A channel named "live" already exists.`)

	// A group made a private channel.
	ids := []string{w.people["mod"].String(), w.people["member"].String(), w.people["wsadmin"].String()}
	grp, err := helpers.GenerateGroupID(ids)
	if err != nil {
		t.Fatal(err)
	}
	if code, got := hitAs(t, mod, chatController.CreateGroupChat, http.MethodPost, "/", nil, dmAdapter.ChatInfo{Participants: []string{w.uids["mod"], w.uids["member"], w.uids["wsadmin"]}, TextHtml: "<p>Plan?</p>"}); code != http.StatusOK {
		t.Fatalf("the group's first message: %d %v", code, got)
	}
	private := func(name string) (int, nameAnswer) {
		return hitAs(t, mod, conversationController.MakePrivateChannel, http.MethodPost, "/",
			map[string]string{"kind": conversationBusiness.KindGroup, "id": grp}, map[string]any{"name": name})
	}
	code, got = private("launch")
	nameTaken(t, "a group made a private #launch", code, got, "launch", archivedWords)
	code, got = private("live")
	nameTaken(t, "a group made a private #live", code, got, "live", "There's a channel called that already.")

	if n := strings.Count(fmt.Sprint(check(mod, "launch")), "archived"); n == 0 {
		t.Error("the archived #launch lost its mark")
	}
}
