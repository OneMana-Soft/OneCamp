//go:build integration
// +build integration

package integration_test

// Every /v1 route that acts on one thing (a table and the rows, fields, views
// and comments in it; a task, or the project a new one goes in; an event, or
// the calendar one is read from or put on; the channel or the person a
// message goes to; a doc, or the page a new one goes under; a call's
// recording and the lines of its transcript) answers a member who can't see
// that thing the same as an id that names nothing (404), and a member who
// sees it but may not act on it 403. What each route must answer is
// router/testdata/v1-refusals.tsv's; a "?" there is logged and not checked.
//
// Three callers ask every route, each with a token holding every scope:
//   - the stranger, a member who can't see the thing (the owner's private
//     table and doc, a task in a project they aren't in, a private channel,
//     an event they aren't on, on a calendar whose busy times its owner keeps
//     to themselves, a call in a channel they aren't in);
//   - the viewer, a member who sees it and may not change it (a workspace
//     table whose rows only its owner edits, a project they only view, a doc
//     shared with them to view, an announcement channel they're in, an event
//     they're a guest on that guests may not change, a calendar shared with
//     them to see, a call they were in whose line someone else said);
//   - the stranger again, naming ids that name nothing ("made-up").
//
// The thing's owner then asks each route as the stranger did, and must be
// answered 2xx, so a case that names its thing wrongly shows. Real Postgres,
// Dgraph and Redis behind router.Routes(); search and the live doc service
// are the fakes.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestEveryV1RefusalSaysOnlyWhatTheCallerMayKnow$' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	channelAdapter "github.com/akashc777/OneCamp/adapter/Channel"
	docAdapter "github.com/akashc777/OneCamp/adapter/Doc"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	recordingDomain "github.com/akashc777/OneCamp/domain/Recording"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/services/collab"
	"github.com/akashc777/OneCamp/tests/integration"
)

// The callers, as v1-refusals.tsv's columns and the SWEEP lines name them.
const (
	callerStranger = "stranger"
	callerViewer   = "viewer"
	callerMadeUp   = "made-up"
	callerOwner    = "owner"
)

// refusalLine is one route's line in v1-refusals.tsv.
type refusalLine struct {
	method, pattern, family string
	// unseen is the status the stranger and a made-up id are answered,
	// viewer the viewer's: a number, or "?" to log the answer only.
	unseen, viewer string
}

func (l refusalLine) route() string { return l.method + " " + l.pattern }

// readRefusals reads v1-refusals.tsv: its lines in order, and by route.
func readRefusals(t *testing.T) ([]refusalLine, map[string]refusalLine) {
	t.Helper()
	raw, err := os.ReadFile("../../router/testdata/v1-refusals.tsv")
	if err != nil {
		t.Fatal(err)
	}
	var lines []refusalLine
	byRoute := map[string]refusalLine{}
	for n, text := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(text) == "" || strings.HasPrefix(text, "#") {
			continue
		}
		cols := strings.Split(text, "\t")
		if len(cols) != 6 {
			t.Fatalf("v1-refusals.tsv line %d has %d columns, want METHOD PATTERN FAMILY UNSEEN VIEWER NOTE", n+1, len(cols))
		}
		l := refusalLine{method: cols[0], pattern: cols[1], family: cols[2], unseen: cols[3], viewer: cols[4]}
		if _, twice := byRoute[l.route()]; twice {
			t.Errorf("v1-refusals.tsv has two lines for %s", l.route())
		}
		lines = append(lines, l)
		byRoute[l.route()] = l
	}
	return lines, byRoute
}

// wantStatus is the status a column asks for, or false for "?" (log only).
func wantStatus(t *testing.T, route, col string) (int, bool) {
	t.Helper()
	if col == "?" {
		return 0, false
	}
	n, err := strconv.Atoi(col)
	if err != nil {
		t.Errorf("v1-refusals.tsv: %s's status %q is neither a number nor ?", route, col)
		return 0, false
	}
	return n, true
}

// refusalWords is what an answer says, on one line: the API's error code and
// message, or a route's msg or message.
func refusalWords(out map[string]any) string {
	var words string
	if e, ok := out["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		msg, _ := e["message"].(string)
		words = code + " " + msg
	} else if msg, ok := out["msg"].(string); ok {
		words = msg
	} else if msg, ok := out["message"].(string); ok {
		words = msg
	}
	return strings.Join(strings.Fields(words), " ")
}

// byCaller is one thing's id as each caller names it: the hidden thing's for
// the stranger and the owner, the shared thing's for the viewer, and one that
// names nothing for a made-up call.
type byCaller struct{ hidden, shared, madeUp string }

func (b byCaller) of(caller string) string {
	switch caller {
	case callerViewer:
		return b.shared
	case callerMadeUp:
		return b.madeUp
	}
	return b.hidden
}

// tableIDs is a table and what's in it: its Name field, a row, a row in its
// trash, a field, a view, a thread on the row with its first comment, and a
// change in the row's history (set) that a put back goes back to.
type tableIDs struct{ table, name, row, spare, field, view, thread, comment, set, version string }

// madeUpTable is a table whose every id names nothing.
func madeUpTable() tableIDs {
	n := uuid.NewString
	return tableIDs{table: n(), name: n(), row: n(), spare: n(), field: n(), view: n(), thread: n(), comment: n(), set: n(), version: n()}
}

// hex12 is twelve hex digits, as a call recording's key carries.
func hex12() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }

// stringAt is the string at path in an answer ("data", "uuid"), or the test
// stops.
func stringAt(t *testing.T, out map[string]any, path ...string) string {
	t.Helper()
	at := out
	for i, key := range path {
		if i == len(path)-1 {
			if s, _ := at[key].(string); s != "" {
				return s
			}
			break
		}
		next, _ := at[key].(map[string]any)
		if next == nil {
			break
		}
		at = next
	}
	t.Fatalf("no %s in %v", strings.Join(path, "."), out)
	return ""
}

// v1Case is one route asked by a caller, with a body that route takes.
type v1Case struct {
	route string // "METHOD /v1/pattern" as the router has it
	run   func(caller string) (int, map[string]any)
}

func TestEveryV1RefusalSaysOnlyWhatTheCallerMayKnow(t *testing.T) {
	t.Setenv("JWT_SECRET", "v1-refusals-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	// The calendar's routes answer from its one store, moved already: a fresh
	// database has nothing to move.
	t.Setenv("CALENDAR_STORE", "postgres")
	integration.MarkCalendarMoved(t, env.PG)
	// Search answers with nothing found; writes are accepted.
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[],"timed_out":false,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]},"responses":[]}`)
	}))
	t.Cleanup(search.Close)
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	savedLive := collab.Live
	collab.Live = liveAccepts{}
	t.Cleanup(func() { collab.Live = savedLive })

	person := func(email, name string) userModels.UserInfo {
		t.Helper()
		id, _, err := userBusiness.CreateUserWithMethod(ctx, email, name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
		pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, id)
		if err != nil || pg == nil {
			t.Fatalf("load %s: %v", name, err)
		}
		node, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
		if err != nil || node == nil {
			t.Fatalf("load %s's node: %v", name, err)
		}
		return userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *node}
	}
	// The owner is a workspace admin, as the first person in is; through a
	// token they act as a member. The stranger and the viewer are members.
	owner := person("owner@refusals.test", "Olu Owner")
	if err := userBusiness.CreateAdminUser(ctx, "owner@refusals.test"); err != nil {
		t.Fatal(err)
	}
	owner.UserPostgresInfo.IsAdmin = true
	stranger := person("stranger@refusals.test", "Sid Stranger")
	viewer := person("viewer@refusals.test", "Vee Viewer")

	token := func(who userModels.UserInfo) string {
		t.Helper()
		made, err := apiTokenBusiness.CreateToken(ctx, "refusals", apiTokenBusiness.AllScopes, 30, who.UserPostgresInfo.Id, nil, who.UserPostgresInfo.IsAdmin)
		if err != nil {
			t.Fatalf("make %s's token: %v", who.UserDgraphInfo.UserFullName, err)
		}
		return made.Plaintext
	}
	strangerToken := token(stranger)
	tokens := map[string]string{callerOwner: token(owner), callerStranger: strangerToken, callerMadeUp: strangerToken, callerViewer: token(viewer)}

	routes := router.Routes()
	call := func(caller, method, path string, body any) (int, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Authorization", "Bearer "+tokens[caller])
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	// must is the owner's call in the setup, which has to work.
	must := func(method, path string, body any) map[string]any {
		t.Helper()
		code, out := call(callerOwner, method, path, body)
		if code < 200 || code > 299 {
			t.Fatalf("setup: the owner's %s %s answered %d: %v", method, path, code, out)
		}
		return out
	}

	// Tables: the owner's private table, and a workspace table whose rows
	// only its owner edits (the rest comment), each with a row, a row in its
	// trash, a field, a view, a thread and a named version; and one of each in
	// the tables' trash.
	commentOnly := dataTableModel.GeneralComment
	newTable := func(name, visibility string) string {
		t.Helper()
		id := stringAt(t, must("POST", "/v1/tables", map[string]any{"name": name, "visibility": visibility}), "id")
		if visibility == dataTableModel.VisibilityWorkspace {
			if _, _, err := dataTableBusiness.SetEditing(ctx, uuid.MustParse(id), dataTableBusiness.EditingChange{General: &commentOnly},
				dataTableBusiness.Actor{UserID: owner.UserPostgresInfo.Id}); err != nil {
				t.Fatalf("setup: only %s's owner edits its rows: %v", name, err)
			}
		}
		return id
	}
	filledTable := func(name, visibility string) tableIDs {
		t.Helper()
		ids := tableIDs{table: newTable(name, visibility)}
		cols, err := dataTableModel.ListFields(ctx, uuid.MustParse(ids.table))
		if err != nil || len(cols) == 0 {
			t.Fatalf("setup: %s's Name field: %v", name, err)
		}
		ids.name = cols[0].Id.String()
		base := "/v1/tables/" + ids.table
		made, _ := must("POST", base+"/rows/batch", map[string]any{"create": []any{
			map[string]any{"values": map[string]any{ids.name: "Release notes"}},
			map[string]any{"values": map[string]any{ids.name: "Launch post"}}}})["created"].([]any)
		if len(made) != 2 {
			t.Fatalf("setup: %s's rows: %v", name, made)
		}
		first, _ := made[0].(map[string]any)
		second, _ := made[1].(map[string]any)
		ids.row, ids.spare = stringAt(t, first, "id"), stringAt(t, second, "id")
		// The row's making, its only change so far: what a put back goes back to.
		history, _ := must("GET", base+"/rows/"+ids.row+"/history", nil)["items"].([]any)
		if len(history) == 0 {
			t.Fatalf("setup: %s's row has no history to put back to", name)
		}
		change, _ := history[len(history)-1].(map[string]any)
		ids.set = stringAt(t, change, "change_set")
		must("DELETE", base+"/rows/"+ids.spare, nil)
		ids.field = stringAt(t, must("POST", base+"/fields", map[string]any{"name": "Region", "type": "text"}), "id")
		ids.view = stringAt(t, must("POST", base+"/views", map[string]any{"name": "Pipeline", "type": "board"}), "id")
		thread := must("POST", base+"/rows/"+ids.row+"/comments", map[string]any{"text": "Out on Monday?"})
		ids.thread, ids.comment = stringAt(t, thread, "thread_id"), stringAt(t, thread, "comment_uuid")
		ids.version = stringAt(t, must("POST", base+"/versions", map[string]any{"name": "Before the launch"}), "id")
		return ids
	}
	trashedTable := func(name, visibility string) string {
		t.Helper()
		id := newTable(name, visibility)
		must("DELETE", "/v1/tables/"+id, nil)
		return id
	}
	hiddenTable := filledTable("Salaries", dataTableModel.VisibilityPrivate)
	sharedTable := filledTable("Roadmap", dataTableModel.VisibilityWorkspace)
	noTable := madeUpTable()
	tableOf := func(caller string) tableIDs {
		switch caller {
		case callerViewer:
			return sharedTable
		case callerMadeUp:
			return noTable
		}
		return hiddenTable
	}
	goneTable := byCaller{hidden: trashedTable("Old salaries", dataTableModel.VisibilityPrivate),
		shared: trashedTable("Old roadmap", dataTableModel.VisibilityWorkspace), madeUp: uuid.NewString()}

	// Tasks: the Website project, which the stranger isn't in and the viewer
	// only views, and a task in it.
	project := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name, created_by) VALUES ($1, 'Website', $2)`, project, owner.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	dg.Mutate(t, []map[string]any{
		{"uid": owner.UserDgraphInfo.Uid, "user_projects": []map[string]any{{"uid": "_:p"}}},
		{"uid": viewer.UserDgraphInfo.Uid, "user_projects": []map[string]any{{"uid": "_:p"}}},
		{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project.String(), "project_name": "Website",
			"project_deleted_at": "0001-01-01T00:00:00Z",
			"project_members":    []map[string]any{{"uid": owner.UserDgraphInfo.Uid}, {"uid": viewer.UserDgraphInfo.Uid}},
			"project_admins":     []map[string]any{{"uid": owner.UserDgraphInfo.Uid}},
			"project_team":       map[string]any{"dgraph.type": "Team", "team_uuid": uuid.NewString(), "team_name": "Web"}},
	})
	if err := roleModel.Set(ctx, project, viewer.UserPostgresInfo.Id, roleModel.Viewer, owner.UserPostgresInfo.Id); err != nil {
		t.Fatalf("setup: the viewer only views Website: %v", err)
	}
	task := stringAt(t, must("POST", "/v1/tasks", map[string]any{"task_name": "Ship the release notes", "project_uuid": project.String()}), "data", "task_uuid")
	projectOf := byCaller{hidden: project.String(), shared: project.String(), madeUp: uuid.NewString()}
	taskOf := byCaller{hidden: task, shared: task, madeUp: uuid.NewString()}

	// The calendar: the owner keeps when they're busy to themselves, and
	// shares their calendar with the viewer to see its details. On it, an
	// event nobody else is on, and one the viewer is a guest on that guests
	// may not change; and one of each in the trash.
	events := calendarBusiness.Events
	if _, err := calendarBusiness.SetMyFreeBusy(ctx, &owner, true); err != nil {
		t.Fatalf("setup: the owner keeps their busy times: %v", err)
	}
	ownerCalendar, err := events.PersonCalendar(ctx, &owner, owner.UserDgraphInfo.Uuid)
	if err != nil {
		t.Fatalf("setup: the owner's calendar: %v", err)
	}
	if err := events.Share(ctx, &owner, ownerCalendar.String(), viewer.UserDgraphInfo.Uuid, "details"); err != nil {
		t.Fatalf("setup: the owner's calendar shared with the viewer: %v", err)
	}
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	at := func(h int) time.Time { return start.Add(time.Duration(h) * time.Hour) }
	newEvent := func(title string, h int, guest *userModels.UserInfo, trash bool) string {
		t.Helper()
		from, to := at(h), at(h+1)
		in := calendarBusiness.EventInput{Title: title, Notify: "none",
			Start: calendarBusiness.When{At: &from, Zone: "UTC"}, End: calendarBusiness.When{At: &to, Zone: "UTC"}}
		if guest != nil {
			guestsMayChange := false
			in.Attendees = []calendarBusiness.GuestInput{{UUID: guest.UserPostgresInfo.Id.String()}}
			in.GuestsCanModify = &guestsMayChange
		}
		e, err := events.Create(ctx, &owner, in)
		if err != nil {
			t.Fatalf("setup: the owner's %q: %v", title, err)
		}
		if trash {
			if err := events.Delete(ctx, &owner, e.ID, "", nil); err != nil {
				t.Fatalf("setup: %q to the trash: %v", title, err)
			}
		}
		return e.ID
	}
	calendarOf := byCaller{hidden: ownerCalendar.String(), shared: ownerCalendar.String(), madeUp: uuid.NewString()}
	eventOf := byCaller{hidden: newEvent("Salary review", 0, nil, false), shared: newEvent("Roadmap sync", 2, &viewer, false), madeUp: uuid.NewString()}
	goneEvent := byCaller{hidden: newEvent("Old salary review", 4, nil, true), shared: newEvent("Old roadmap sync", 6, &viewer, true), madeUp: uuid.NewString()}
	// sequence is an event's sequence now, which a change names so it isn't
	// refused as stale; 0 for an id that names nothing.
	sequence := func(id string) int {
		if e, err := events.Get(ctx, &owner, id); err == nil {
			return e.Sequence
		}
		return 0
	}
	window := "from=" + at(-1).Format(time.RFC3339) + "&to=" + at(12).Format(time.RFC3339)
	// As set up: the owner's calendar holds nothing the stranger is shown,
	// not even when the owner is busy, and its events for the viewer.
	shown := func(who *userModels.UserInfo) int {
		t.Helper()
		got, _, err := events.CalendarEvents(ctx, who, []string{ownerCalendar.String()}, at(-1), at(12))
		if err != nil {
			t.Fatalf("setup: the owner's calendar as %s reads it: %v", who.UserDgraphInfo.UserFullName, err)
		}
		return len(got)
	}
	if n := shown(&stranger); n != 0 {
		t.Fatalf("setup: the stranger is shown %d events on the owner's calendar, want none", n)
	}
	if n := shown(&viewer); n == 0 {
		t.Fatal("setup: the viewer is shown nothing on the owner's calendar, want its events")
	}

	// Messages: #leads, private to the owner, and #announcements, where the
	// viewer is and only its admins post. A DM goes to a person: someone
	// deactivated, an outside author with no account, or an id that names
	// no one; the owner messages the viewer.
	err, leads := channelBusiness.CreateChannel(ctx, &channelAdapter.InputCreateChannel{ChannelName: "leads", ChannelPrivate: true}, &owner)
	if err != nil {
		t.Fatalf("setup: #leads: %v", err)
	}
	err, announcements := channelBusiness.CreateChannel(ctx, &channelAdapter.InputCreateChannel{ChannelName: "announcements"}, &owner)
	if err != nil {
		t.Fatalf("setup: #announcements: %v", err)
	}
	if err := channelBusiness.SetChannelPostPolicy(ctx, announcements, channelBusiness.ChannelPostPolicyAdminsOnly); err != nil {
		t.Fatalf("setup: #announcements admins-only: %v", err)
	}
	if err := channelBusiness.AddChannelMemberEdge(ctx, announcements, &viewer.UserDgraphInfo, viewer.UserPostgresInfo.Id); err != nil {
		t.Fatalf("setup: the viewer in #announcements: %v", err)
	}
	channelOf := byCaller{hidden: leads.String(), shared: announcements.String(), madeUp: uuid.NewString()}
	gone := person("gone@refusals.test", "Gil Gone")
	if err := userBusiness.DeactivateUser(ctx, gone.UserPostgresInfo.Id); err != nil {
		t.Fatalf("setup: deactivate Gil: %v", err)
	}
	outsider := person("outsider@refusals.test", "Oz Outsider")
	if _, err := env.PG.Exec(`UPDATE users SET is_external = true WHERE id = $1`, outsider.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	dg.Mutate(t, []map[string]any{{"uid": outsider.UserDgraphInfo.Uid, "is_external": true}})
	recipientOf := byCaller{hidden: gone.UserDgraphInfo.Uuid, shared: outsider.UserDgraphInfo.Uuid, madeUp: uuid.NewString()}

	// Docs: the owner's own doc at the top, and one shared with the viewer to
	// view.
	newDoc := func(markdown string) string {
		t.Helper()
		return stringAt(t, must("POST", "/v1/docs", map[string]any{"markdown": markdown}), "data", "uuid")
	}
	privateDoc, viewOnlyDoc := newDoc("# Salaries\n\nThe owner's alone."), newDoc("# Roadmap\n\nShared to view.")
	if err := docBusiness.UpdateDocPermissions(ctx, docAdapter.InputUpdateDocPermissions{DocId: viewOnlyDoc,
		AddViewers: []string{viewer.UserDgraphInfo.Uuid}}, owner.UserDgraphInfo.Uid); err != nil {
		t.Fatalf("setup: the roadmap shared with the viewer: %v", err)
	}
	docOf := byCaller{hidden: privateDoc, shared: viewOnlyDoc, madeUp: uuid.NewString()}

	// A call's recording in #launch, where the owner and the viewer are, with
	// a line the owner said.
	recording := "EG_" + hex12()
	started := time.Now().Add(-2 * time.Hour).UTC()
	dg.Mutate(t, []map[string]any{{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": uuid.NewString(), "ch_name": "launch",
		"ch_members": []map[string]any{{"uid": owner.UserDgraphInfo.Uid}, {"uid": viewer.UserDgraphInfo.Uid}},
		"ch_recording": []map[string]any{{"uid": "_:r", "dgraph.type": "Recording", "recording_egress_id": recording,
			"recording_stared_at": started.Format(time.RFC3339), "recording_ended_at": started.Add(30 * time.Minute).Format(time.RFC3339),
			"recording_obj_key": "recordings/" + recording + ".mp4", "recording_channel": map[string]any{"uid": "_:ch"}}}}})
	const said = "the launch budget is ninety thousand"
	offset := int64(4200)
	spoke := started.Add(time.Duration(offset) * time.Millisecond).UnixMilli()
	line, err := recordingDomain.AttachTranscriptLine(ctx, recording, &dgraphStruct.DgraphTranscript{Text: said, TimeStamp: &spoke, OffsetMs: &offset,
		From: &dgraphStruct.DgraphUser{Uid: owner.UserDgraphInfo.Uid}})
	if err != nil || line == "" {
		t.Fatalf("setup: the owner's line: %q %v", line, err)
	}
	recordingOf := byCaller{hidden: recording, shared: recording, madeUp: "EG_" + hex12()}
	lineOf := byCaller{hidden: line, shared: line, madeUp: "0xf" + hex12()[:9]}

	// One case per route, in an order where each has what it needs: reads
	// first, then writes, then what deletes, each asked by the stranger, the
	// viewer, a made-up id and last the owner.
	row := func(c string) string { return "/v1/tables/" + tableOf(c).table + "/rows/" + tableOf(c).row }
	thread := func(c string) string { return row(c) + "/threads/" + tableOf(c).thread }
	version := func(c string) string { return "/v1/tables/" + tableOf(c).table + "/versions/" + tableOf(c).version }
	cases := []v1Case{
		{"GET /v1/tables/{id}", func(c string) (int, map[string]any) { return call(c, "GET", "/v1/tables/"+tableOf(c).table, nil) }},
		{"POST /v1/tables/{id}/aggregate", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/aggregate", map[string]any{"aggregate": "count"})
		}},
		{"GET /v1/tables/{id}/fields", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/tables/"+tableOf(c).table+"/fields", nil)
		}},
		{"GET /v1/tables/{id}/views", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/tables/"+tableOf(c).table+"/views", nil)
		}},
		{"GET /v1/tables/{id}/versions", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/tables/"+tableOf(c).table+"/versions", nil)
		}},
		{"POST /v1/tables/{id}/rows/query", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/rows/query", map[string]any{"limit": 10})
		}},
		{"POST /v1/tables/{id}/rows/get", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/rows/get", map[string]any{"ids": []any{tableOf(c).row}})
		}},
		{"GET /v1/tables/{id}/rows/{row}", func(c string) (int, map[string]any) { return call(c, "GET", row(c), nil) }},
		{"GET /v1/tables/{id}/rows/{row}/history", func(c string) (int, map[string]any) { return call(c, "GET", row(c)+"/history", nil) }},
		{"GET /v1/tables/{id}/rows/{row}/comments", func(c string) (int, map[string]any) { return call(c, "GET", row(c)+"/comments", nil) }},
		{"GET /v1/tables/{id}/trash", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/tables/"+tableOf(c).table+"/trash", nil)
		}},
		{"POST /v1/tables/{id}/rows", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/rows", map[string]any{"values": map[string]any{}})
		}},
		{"POST /v1/tables/{id}/rows/batch", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/rows/batch", map[string]any{"create": []any{
				map[string]any{"values": map[string]any{tableOf(c).name: "Press kit"}}}})
		}},
		{"PATCH /v1/tables/{id}/rows/{row}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", row(c), map[string]any{"values": map[string]any{tableOf(c).name: "Release notes, out"}})
		}},
		{"POST /v1/tables/{id}/rows/{row}/comments", func(c string) (int, map[string]any) {
			return call(c, "POST", row(c)+"/comments", map[string]any{"text": "Out on Tuesday?"})
		}},
		{"POST /v1/tables/{id}/rows/{row}/threads/{thread}/resolve", func(c string) (int, map[string]any) {
			return call(c, "POST", thread(c)+"/resolve", nil)
		}},
		{"POST /v1/tables/{id}/rows/{row}/threads/{thread}/reopen", func(c string) (int, map[string]any) {
			return call(c, "POST", thread(c)+"/reopen", nil)
		}},
		{"PATCH /v1/tables/{id}/rows/{row}/threads/{thread}/comments/{comment}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", thread(c)+"/comments/"+tableOf(c).comment, map[string]any{"text": "Out on Wednesday?"})
		}},
		{"POST /v1/tables/{id}/trash/restore", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/trash/restore", map[string]any{"rows": []any{tableOf(c).spare}})
		}},
		// A put back: the owner's puts the row back as it was made (undoing
		// the PATCH above), and the table back to now, which changes nothing.
		{"POST /v1/tables/{id}/rows/{row}/restore", func(c string) (int, map[string]any) {
			return call(c, "POST", row(c)+"/restore", map[string]any{"change_set": tableOf(c).set})
		}},
		{"POST /v1/tables/{id}/rows/restore-to", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/rows/restore-to", map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano)})
		}},
		{"POST /v1/tables/{id}/fields", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/fields", map[string]any{"name": "Notes", "type": "text"})
		}},
		{"PATCH /v1/tables/{id}/fields/{field}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", "/v1/tables/"+tableOf(c).table+"/fields/"+tableOf(c).field, map[string]any{"name": "Area"})
		}},
		{"POST /v1/tables/{id}/fields/batch", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/fields/batch", map[string]any{"key": "refusals-fields-" + c,
				"create": []any{map[string]any{"name": "Due", "type": "date"}}})
		}},
		{"POST /v1/tables/{id}/views", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/views", map[string]any{"name": "Board", "type": "board"})
		}},
		{"PATCH /v1/tables/{id}/views/{view}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", "/v1/tables/"+tableOf(c).table+"/views/"+tableOf(c).view, map[string]any{"name": "Kanban"})
		}},
		{"POST /v1/tables/{id}/views/batch", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/views/batch", map[string]any{"key": "refusals-views-" + c,
				"create": []any{map[string]any{"name": "Calendar grid", "type": "grid"}}})
		}},
		{"POST /v1/tables/{id}/versions", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+tableOf(c).table+"/versions", map[string]any{"name": "Launch day"})
		}},
		{"PATCH /v1/tables/{id}/versions/{version}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", version(c), map[string]any{"name": "Launch week"})
		}},
		{"PATCH /v1/tables/{id}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", "/v1/tables/"+tableOf(c).table, map[string]any{"name": "Pay bands", "icon": "📊"})
		}},
		{"DELETE /v1/tables/{id}/rows/{row}/threads/{thread}/comments/{comment}", func(c string) (int, map[string]any) {
			return call(c, "DELETE", thread(c)+"/comments/"+tableOf(c).comment, nil)
		}},
		{"DELETE /v1/tables/{id}/fields/{field}", func(c string) (int, map[string]any) {
			return call(c, "DELETE", "/v1/tables/"+tableOf(c).table+"/fields/"+tableOf(c).field, nil)
		}},
		{"DELETE /v1/tables/{id}/views/{view}", func(c string) (int, map[string]any) {
			return call(c, "DELETE", "/v1/tables/"+tableOf(c).table+"/views/"+tableOf(c).view, nil)
		}},
		{"DELETE /v1/tables/{id}/versions/{version}", func(c string) (int, map[string]any) { return call(c, "DELETE", version(c), nil) }},
		{"DELETE /v1/tables/{id}/rows/{row}", func(c string) (int, map[string]any) { return call(c, "DELETE", row(c), nil) }},
		{"POST /v1/tables/{id}/restore", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tables/"+goneTable.of(c)+"/restore", nil)
		}},
		{"DELETE /v1/tables/{id}", func(c string) (int, map[string]any) { return call(c, "DELETE", "/v1/tables/"+tableOf(c).table, nil) }},

		{"GET /v1/tasks/{id}/links", func(c string) (int, map[string]any) { return call(c, "GET", "/v1/tasks/"+taskOf.of(c)+"/links", nil) }},
		{"POST /v1/tasks", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tasks", map[string]any{"task_name": "Write the launch post", "project_uuid": projectOf.of(c), "priority": "high"})
		}},
		{"POST /v1/tasks/{id}/status", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/tasks/"+taskOf.of(c)+"/status", map[string]any{"status": "inProgress"})
		}},

		{"GET /v1/events", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/events?"+window+"&calendar_id="+calendarOf.of(c), nil)
		}},
		{"GET /v1/events/{id}", func(c string) (int, map[string]any) { return call(c, "GET", "/v1/events/"+eventOf.of(c), nil) }},
		{"POST /v1/events", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/events", map[string]any{"title": "Launch review", "calendar_id": calendarOf.of(c),
				"start": map[string]any{"at": at(8).Format(time.RFC3339), "zone": "UTC"}, "end": map[string]any{"at": at(9).Format(time.RFC3339), "zone": "UTC"}})
		}},
		{"PATCH /v1/events/{id}", func(c string) (int, map[string]any) {
			id := eventOf.of(c)
			return call(c, "PATCH", "/v1/events/"+id, map[string]any{"title": "Moved", "sequence": sequence(id)})
		}},
		{"DELETE /v1/events/{id}", func(c string) (int, map[string]any) { return call(c, "DELETE", "/v1/events/"+eventOf.of(c), nil) }},
		{"POST /v1/events/{id}/restore", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/events/"+goneEvent.of(c)+"/restore", nil)
		}},

		{"POST /v1/messages/channel", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/messages/channel", map[string]any{"channel_uuid": channelOf.of(c), "text": "Deployed v2.82.0"})
		}},
		{"POST /v1/messages/dm", func(c string) (int, map[string]any) {
			to := recipientOf.of(c)
			if c == callerOwner {
				to = viewer.UserDgraphInfo.Uuid // a member, who may be messaged
			}
			return call(c, "POST", "/v1/messages/dm", map[string]any{"to_uuid": to, "text": "The deploy is out."})
		}},

		{"GET /v1/docs/{id}", func(c string) (int, map[string]any) { return call(c, "GET", "/v1/docs/"+docOf.of(c), nil) }},
		{"POST /v1/docs/{id}/append", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/docs/"+docOf.of(c)+"/append", map[string]any{"markdown": "Shipped at 9."})
		}},
		{"POST /v1/docs", func(c string) (int, map[string]any) {
			return call(c, "POST", "/v1/docs", map[string]any{"markdown": "# Launch notes\n\nUnder the page.", "parent_uuid": docOf.of(c)})
		}},

		{"GET /v1/calls/recordings/{key}/transcript", func(c string) (int, map[string]any) {
			return call(c, "GET", "/v1/calls/recordings/"+recordingOf.of(c)+"/transcript?format=txt", nil)
		}},
		{"PATCH /v1/calls/recordings/{key}/transcript/lines/{line_uid}", func(c string) (int, map[string]any) {
			return call(c, "PATCH", "/v1/calls/recordings/"+recordingOf.of(c)+"/transcript/lines/"+lineOf.of(c),
				map[string]any{"text": "the launch budget is ninety-one thousand", "was": said})
		}},
	}

	lines, byRoute := readRefusals(t)
	mounted := map[string]bool{}
	if err := chi.Walk(routes.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// The registry's own tests register routes of their own, "/test-…"
		// (public_api_shape_test.go): they aren't public.
		if strings.HasPrefix(route, "/v1/") && !strings.HasPrefix(route, "/v1/test-") {
			mounted[method+" "+strings.TrimSuffix(route, "/")] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(mounted) == 0 {
		t.Fatal("found no /v1 routes to ask")
	}
	for route := range mounted {
		if _, ok := byRoute[route]; !ok {
			t.Errorf("%s has no line in v1-refusals.tsv: add one, with its family or -", route)
		}
	}
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.route] = true
	}
	for _, l := range lines {
		if l.family != "-" && !covered[l.route()] {
			t.Errorf("no case for %s", l.route())
		}
	}

	// heard is what a caller was answered.
	type heard struct {
		code  int
		words string
	}
	for _, c := range cases {
		l, ok := byRoute[c.route]
		if !ok || l.family == "-" {
			t.Errorf("no line in v1-refusals.tsv for %s", c.route)
			continue
		}
		if !mounted[c.route] {
			continue // a route this edition doesn't mount
		}
		got := map[string]heard{}
		for _, caller := range []string{callerStranger, callerViewer, callerMadeUp} {
			code, out := c.run(caller)
			words := refusalWords(out)
			t.Logf("SWEEP\t%s\t%s %s\t%s\t%d\t%s", l.family, l.method, l.pattern, caller, code, words)
			got[caller] = heard{code, words}
			col := l.unseen
			if caller == callerViewer {
				col = l.viewer
			}
			if want, ok := wantStatus(t, c.route, col); ok && code != want {
				t.Errorf("%s %s as %s answered %d, want %d: %s", l.method, l.pattern, caller, code, want, words)
			}
		}
		if _, ok := wantStatus(t, c.route, l.unseen); ok && got[callerStranger] != got[callerMadeUp] {
			a, m := got[callerStranger], got[callerMadeUp]
			t.Errorf("%s %s: a caller who can't see it is answered %d %q, an id that names nothing %d %q", l.method, l.pattern, a.code, a.words, m.code, m.words)
		}
		// The owner asks last: their own call must work, or the case names
		// its thing wrongly and the refusals above say nothing.
		if code, out := c.run(callerOwner); code < 200 || code > 299 {
			t.Errorf("%s %s as the thing's owner answered %d, want 2xx: the case's setup is wrong: %s %v", l.method, l.pattern, code, refusalWords(out), out)
		}
	}
}
