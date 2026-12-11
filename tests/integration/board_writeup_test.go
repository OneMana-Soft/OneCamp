//go:build integration

package integration_test

// "Write this up" (business/AI boardWriteUp.go): who may write a board up,
// where its doc goes, and the board's label on the way out and on the doc.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestWriteUp' -v

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	boardAdapter "github.com/akashc777/OneCamp/adapter/Board"
	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/business/Board/scene"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	aiController "github.com/akashc777/OneCamp/controllers/AI"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	labelModel "github.com/akashc777/OneCamp/models/postgres/Label"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
)

// writeUpWorld is three boards and the people around them: Launch (linked
// from the Launch project, labelled Confidential: no_export), Pair (linked
// from Alpha and Zeta) and Loose (linked from no project).
type writeUpWorld struct {
	ctx                  context.Context
	pg                   *sql.DB
	dg                   *integration.DgraphEnv
	people               map[string]userModels.UserInfo
	launch, pair, loose  string
	project, alpha, zeta string
}

func setupWriteUpWorld(t *testing.T) *writeUpWorld {
	env := integration.SetupEnv(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("create the indices: %v", err)
	}
	integration.SetupMinio(t, "board-writeup")

	w := &writeUpWorld{ctx: ctx, pg: env.PG, people: map[string]userModels.UserInfo{},
		launch: uuid.NewString(), pair: uuid.NewString(), loose: uuid.NewString(),
		project: uuid.NewString(), alpha: uuid.NewString(), zeta: uuid.NewString()}
	ids := map[string]string{}
	var nodes []map[string]any
	// olu owns the boards; mia edits them and is in Launch and Zeta; vic only
	// views Launch and Pair and is in Launch and Zeta; ned edits Launch and
	// Pair and is in no project; gus is a guest (an external identity) who
	// edits Launch and has a member's place; ada is a workspace admin who edits
	// Pair and is in no project; rob is a bot in Launch.
	for _, name := range []string{"olu", "mia", "vic", "ned", "gus", "ada"} {
		ids[name] = seedPerson(t, env.PG, name)
		nodes = append(nodes, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": ids[name],
			"user_name": name, "user_full_name": strings.ToUpper(name[:1]) + name[1:]})
	}
	ids["rob"] = uuid.NewString()
	nodes = append(nodes, map[string]any{"uid": "_:rob", "dgraph.type": "User", "user_uuid": ids["rob"],
		"user_name": "rob", "user_full_name": "Rob", "is_bot": true})
	if _, err := env.PG.Exec(`UPDATE users SET is_external = true WHERE id = $1`, ids["gus"]); err != nil {
		t.Fatal(err)
	}
	live := "0001-01-01T00:00:00Z"
	ref := func(names ...string) []map[string]any {
		out := []map[string]any{}
		for _, n := range names {
			out = append(out, map[string]any{"uid": "_:" + n})
		}
		return out
	}
	board := func(key, id, title string, editors, readers []string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Board", "board_uuid": id, "board_title": title,
			"board_private": true, "board_deleted_at": live, "board_created_by": map[string]any{"uid": "_:olu"},
			"board_editing_users": ref(editors...), "board_reading_users": ref(readers...)}
	}
	project := func(key, id, name string, members []string, boards ...string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Project", "project_uuid": id, "project_name": name,
			"project_deleted_at": live, "project_members": ref(members...), "project_admins": ref("olu"),
			"project_created_by": map[string]any{"uid": "_:olu"}, "linked_boards": ref(boards...)}
	}
	nodes = append(nodes,
		board("launchb", w.launch, "Launch plan", []string{"mia", "ned", "gus"}, []string{"vic"}),
		board("pairb", w.pair, "Pair board", []string{"mia", "ned", "ada"}, []string{"vic"}),
		board("looseb", w.loose, "Loose board", []string{"mia"}, nil),
		project("launchp", w.project, "Launch", []string{"olu", "mia", "vic", "gus", "rob"}, "launchb"),
		project("zetap", w.zeta, "Zeta", []string{"olu", "mia", "vic"}, "pairb"),
		project("alphap", w.alpha, "Alpha", []string{"olu"}, "pairb"),
	)
	uids := dg.Mutate(t, nodes)
	w.dg = dg
	for name, id := range ids {
		info := userModels.UserInfo{}
		info.UserPostgresInfo.Id = uuid.MustParse(id)
		info.UserPostgresInfo.EmailID = id[:8] + "@example.test"
		info.UserPostgresInfo.IsAdmin = name == "ada"
		info.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids[name], Uuid: id, UserName: name}
		w.people[name] = info
	}
	frame := scene.Frame("f1", "Plans", 0, 0, 400, 400, 1)
	note := scene.Text("t1", 10, 10, 300, "Ship the beta on 2026-12-01, Mia owns it.", scene.TextStyle{}, 1)
	note["frameId"] = "f1"
	loose := scene.Text("t2", 500, 10, 300, "We decided to keep the free plan.", scene.TextStyle{}, 1)
	state, _, err := scene.State(11, []scene.Element{frame, note, loose}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{w.launch, w.pair, w.loose} {
		if err := boardBusiness.UpdateBoardFromCollab(ctx, &boardAdapter.InputBoardCollabUpdate{BoardUuid: b, State: state, Snippet: "3 elements"}); err != nil {
			t.Fatalf("save board %s: %v", b, err)
		}
	}
	owner := uuid.MustParse(ids["olu"])
	name, rules := "Confidential", []string{labelBusiness.RuleNoExport}
	l, err := labelBusiness.Define(ctx, labelBusiness.Who{Admin: true, UserID: owner}, labelBusiness.Input{Name: &name, Rules: &rules})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := labelBusiness.Put(ctx, labelBusiness.Who{UserUID: uids["olu"], UserUUID: ids["olu"], UserID: owner}, "board", w.launch, &l.ID); err != nil {
		t.Fatalf("label the launch board: %v", err)
	}
	return w
}

// writeUpOutline is an outline the person kept, its ids the board's own.
func writeUpOutline() aiBusiness.BoardWriteUp {
	due := "2026-12-01"
	return aiBusiness.BoardWriteUp{Title: "Beta write-up",
		Themes:    []aiBusiness.WriteUpTheme{{Title: "Shipping", Points: []string{"Beta ships in December"}, ItemIDs: []string{"t1"}}},
		Decisions: []aiBusiness.WriteUpDecision{{Text: "Keep the free plan", ItemIDs: []string{"t2", "not-on-the-board"}}},
		Actions:   []aiBusiness.WriteUpAction{{Text: "Ship the beta", Due: &due, ItemIDs: []string{"t1"}}},
	}
}

// refusedAs is the refusal err is, failing unless it is one with code.
func refusedAs(t *testing.T, err error, code string) *helpers.Refusal {
	t.Helper()
	var r *helpers.Refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("want a %q refusal, got %v", code, err)
	}
	return r
}

// writeUpStored is what a write-up could add to the store: every doc, and
// every doc's label row. A refused call changes neither.
func writeUpStored(t *testing.T, w *writeUpWorld) [2]int {
	t.Helper()
	var docs struct {
		Q []struct {
			N int `json:"n"`
		} `json:"q"`
	}
	if err := json.Unmarshal(w.dg.Query(t, `{ q(func: type(Doc)) { n: count(uid) } }`), &docs); err != nil || len(docs.Q) != 1 {
		t.Fatalf("count the docs: %+v, %v", docs, err)
	}
	var labels int
	if err := w.pg.QueryRow(`SELECT count(*) FROM item_labels WHERE kind = $1`, docBusiness.LabelKind).Scan(&labels); err != nil {
		t.Fatalf("count the docs' labels: %v", err)
	}
	return [2]int{docs.Q[0].N, labels}
}

// writeUpBody is a doc's body as stored.
func writeUpBody(t *testing.T, w *writeUpWorld, docID string) string {
	t.Helper()
	var got struct {
		Q []struct {
			Body string `json:"doc_body"`
		} `json:"q"`
	}
	if err := json.Unmarshal(w.dg.Query(t, `{ q(func: eq(doc_uuid, "`+docID+`")) { doc_body } }`), &got); err != nil || len(got.Q) != 1 {
		t.Fatalf("read doc %s: %+v, %v", docID, got, err)
	}
	return got.Q[0].Body
}

// A refusal names the board's project only to someone in it (vic, a viewer;
// gus, a guest); anyone else (ned, in no project) is told there is one, never
// its name. A refused call writes nothing: no doc, no label row. An action's
// owner is a person in the project: never a bot in it, nor someone outside.
func TestWriteUpOnlyEditorsWhoMayAddDocsToTheProject(t *testing.T) {
	w := setupWriteUpWorld(t)
	scope := aiBusiness.WriteUpScope{BoardUUID: w.launch, Scope: aiBusiness.WriteUpScopeBoard}
	before := writeUpStored(t, w)
	for _, who := range []string{"vic", "ned", "gus"} {
		where := map[string]string{"vic": "Launch", "gus": "Launch", "ned": "this board's project"}[who]
		want := "Only board editors who can add docs to " + where + " can write this up."
		u := w.people[who]
		_, err := aiBusiness.WriteUpBoardDoc(w.ctx, &u, scope, writeUpOutline())
		if r := refusedAs(t, err, "forbidden"); r.Msg != want || r.Status != 0 {
			t.Errorf("%s's refusal = %q (%d), want %q", who, r.Msg, r.Status, want)
		}
		_, err = aiBusiness.WriteUpBoard(w.ctx, &u, scope)
		if r := refusedAs(t, err, "forbidden"); r.Msg != want {
			t.Errorf("%s's preview refusal = %q, want %q", who, r.Msg, want)
		}
	}
	if after := writeUpStored(t, w); after != before {
		t.Errorf("refused calls wrote [docs, doc labels] %v -> %v", before, after)
	}
	mia := w.people["mia"]
	outline := writeUpOutline()
	outline.Actions[0].Owner = &aiBusiness.WriteUpOwner{UUID: mia.UserDgraphInfo.Uuid}
	outline.Actions = append(outline.Actions,
		aiBusiness.WriteUpAction{Text: "Run the numbers", Owner: &aiBusiness.WriteUpOwner{UUID: w.people["rob"].UserDgraphInfo.Uuid, Name: "Rob"}, ItemIDs: []string{"t1"}},
		aiBusiness.WriteUpAction{Text: "Book the room", Owner: &aiBusiness.WriteUpOwner{UUID: w.people["ned"].UserDgraphInfo.Uuid, Name: "Ned"}, ItemIDs: []string{"t2"}})
	made, err := aiBusiness.WriteUpBoardDoc(w.ctx, &mia, scope, outline)
	if err != nil {
		t.Fatalf("an editor in the project: %v", err)
	}
	body := writeUpBody(t, w, made.DocID)
	for _, want := range []string{"Ship the beta — Mia", "Run the numbers", "Book the room"} {
		if !strings.Contains(body, want) {
			t.Errorf("the stored body lacks %q: %s", want, body)
		}
	}
	for _, owner := range []string{"— Rob", "— Ned"} {
		if strings.Contains(body, owner) {
			t.Errorf("the stored body names %q, a bot or someone outside the project, as an owner: %s", owner, body)
		}
	}
	if made.Destination.Kind != "project" || made.Destination.ID != w.project || made.URL != "/app/doc/"+made.DocID {
		t.Errorf("the doc went to %+v at %s", made.Destination, made.URL)
	}
	rows, err := docBusiness.DocRows(w.ctx, []string{made.DocID}, mia.UserDgraphInfo.Uid)
	if err != nil || len(rows) != 1 || rows[0].SpaceUUID != w.project || rows[0].IsPrivate == nil || !*rows[0].IsPrivate {
		t.Fatalf("the doc isn't the project's alone: %+v, %v", rows, err)
	}
}

func TestWriteUpKeepsTheBoardsLabelOnTheWayOutAndOnTheDoc(t *testing.T) {
	w := setupWriteUpWorld(t)
	mia := w.people["mia"]
	scope := aiBusiness.WriteUpScope{BoardUUID: w.launch, Scope: aiBusiness.WriteUpScopeFrame, FrameID: "f1"}
	// A doc call the label refuses (through an API token, for a remote brain)
	// writes nothing: no doc, no label row.
	before := writeUpStored(t, w)
	for how, ctx := range map[string]context.Context{
		"through an API token": helpers.WithActsThroughToken(w.ctx),
		"for a remote brain":   helpers.WithRemoteBrain(w.ctx, uuid.NewString()),
	} {
		_, err := aiBusiness.WriteUpBoardDoc(ctx, &mia, scope, writeUpOutline())
		if r := refusedAs(t, err, labelBusiness.CodeForbids); !strings.Contains(r.Msg, "Confidential") {
			t.Errorf("a doc call %s: the refusal isn't in the label's words: %q", how, r.Msg)
		}
		_, err = aiBusiness.WriteUpBoard(ctx, &mia, scope)
		refusedAs(t, err, labelBusiness.CodeForbids)
		if after := writeUpStored(t, w); after != before {
			t.Fatalf("a doc call %s that the label refused wrote [docs, doc labels] %v -> %v", how, before, after)
		}
	}

	made, err := aiBusiness.WriteUpBoardDoc(w.ctx, &mia, scope, writeUpOutline())
	if err != nil {
		t.Fatalf("in the app the labelled board's write-up is refused: %v", err)
	}
	labels, err := labelModel.OfItems(w.ctx, docBusiness.LabelKind, []uuid.UUID{uuid.MustParse(made.DocID)})
	if err != nil || labels[uuid.MustParse(made.DocID)] == nil || labels[uuid.MustParse(made.DocID)].Name != "Confidential" {
		t.Fatalf("the write-up's doc doesn't carry the board's label: %+v, %v", labels, err)
	}
	came, err := labelModel.SourceOf(w.ctx, docBusiness.LabelKind, uuid.MustParse(made.DocID))
	if err != nil || came == nil || came.Kind != boardBusiness.KindBoard || came.Item.String() != w.launch {
		t.Errorf("the doc's label doesn't answer to the board: %+v, %v", came, err)
	}
	before = writeUpStored(t, w)
	_, err = aiBusiness.WriteUpBoardDoc(w.ctx, &mia, aiBusiness.WriteUpScope{BoardUUID: w.launch, Scope: aiBusiness.WriteUpScopeFrame, FrameID: "no-such-frame"}, writeUpOutline())
	if r := refusedAs(t, err, "bad_request"); r.Status != 400 {
		t.Errorf("a frame not on the board answered %d", r.Status)
	}
	if after := writeUpStored(t, w); after != before {
		t.Errorf("a 400 wrote [docs, doc labels] %v -> %v", before, after)
	}
}

func TestWriteUpGoesToTheFirstProjectByNameOrToPrivateDocs(t *testing.T) {
	w := setupWriteUpWorld(t)
	mia, ned, vic, ada := w.people["mia"], w.people["ned"], w.people["vic"], w.people["ada"]
	pair := aiBusiness.WriteUpScope{BoardUUID: w.pair, Scope: aiBusiness.WriteUpScopeBoard}
	made, err := aiBusiness.WriteUpBoardDoc(w.ctx, &mia, pair, writeUpOutline())
	if err != nil || made.Destination.ID != w.zeta || made.Destination.Name != "Zeta" {
		t.Fatalf("Mia (in Zeta, not Alpha) wrote up to %+v: %v", made, err)
	}
	// Ned, in neither project, is told there is one and never Alpha's name
	// (the first by name); Vic, who views Pair and is in Zeta alone, is told
	// Zeta. Neither refused call writes anything.
	before := writeUpStored(t, w)
	_, err = aiBusiness.WriteUpBoardDoc(w.ctx, &ned, pair, writeUpOutline())
	if r := refusedAs(t, err, "forbidden"); r.Msg != "Only board editors who can add docs to this board's project can write this up." {
		t.Errorf("Ned (in neither) was refused as %q", r.Msg)
	}
	_, err = aiBusiness.WriteUpBoardDoc(w.ctx, &vic, pair, writeUpOutline())
	if r := refusedAs(t, err, "forbidden"); r.Msg != "Only board editors who can add docs to Zeta can write this up." {
		t.Errorf("Vic (a viewer in Zeta, not Alpha) was refused as %q", r.Msg)
	}
	if after := writeUpStored(t, w); after != before {
		t.Errorf("refused calls wrote [docs, doc labels] %v -> %v", before, after)
	}
	// A workspace admin acting themselves, in neither project, writes up to
	// the first by name.
	made, err = aiBusiness.WriteUpBoardDoc(w.ctx, &ada, pair, writeUpOutline())
	if err != nil || made.Destination.Kind != "project" || made.Destination.ID != w.alpha || made.Destination.Name != "Alpha" {
		t.Fatalf("an acting admin in neither project wrote up to %+v: %v", made, err)
	}
	made, err = aiBusiness.WriteUpBoardDoc(w.ctx, &mia, aiBusiness.WriteUpScope{BoardUUID: w.loose, Scope: aiBusiness.WriteUpScopeSelection, ElementIDs: []string{"t2"}}, writeUpOutline())
	if err != nil || made.Destination.Kind != "private" || made.Destination.ID != "" {
		t.Fatalf("a board no project links: %+v, %v", made, err)
	}
	rows, err := docBusiness.DocRows(w.ctx, []string{made.DocID}, mia.UserDgraphInfo.Uid)
	if err != nil || len(rows) != 1 || rows[0].SpaceUUID != "" || rows[0].IsPrivate == nil || !*rows[0].IsPrivate {
		t.Fatalf("the loose board's doc isn't Mia's private doc: %+v, %v", rows, err)
	}
}

// writeUpRoutes is the two routes behind the app's own gate (VerifyAuth), and
// a call to them as one of the world's people ("" for nobody signed in).
func writeUpRoutes(t *testing.T, w *writeUpWorld) func(as, path string, body map[string]any) (int, string) {
	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Post("/board/aiWriteUp", aiController.WriteUpBoard)
	r.Post("/board/aiWriteUpDoc", aiController.WriteUpBoardDoc)
	return writeUpCaller(t, w, r)
}

// writeUpCaller is a call to h as one of the world's people ("" for nobody
// signed in).
func writeUpCaller(t *testing.T, w *writeUpWorld, h http.Handler) func(as, path string, body map[string]any) (int, string) {
	return func(as, path string, body map[string]any) (int, string) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		if as != "" {
			token, err := helpers.SignSessionToken(w.people[as].UserDgraphInfo.Uuid, helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
			req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
}

// Each route refuses everyone but a board editor who may add docs to the
// board's project, through the app's own gate: nobody signed in and a guest
// (an external identity is no session: the gate's 401; writeUpPlace's own
// guest refusal is TestWriteUpOnlyEditorsWhoMayAddDocsToTheProject's); a
// viewer and an editor in no project (403, one shape, naming the project only
// to the viewer, who is in it). The app's own routes cap the body: an
// oversize one is refused before anything reads it.
func TestWriteUpRoutesRefuseEveryoneButAnEditorWhoMayAddDocs(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-writeup-secret")
	t.Setenv("ALLOWED_USERS", "")
	w := setupWriteUpWorld(t)
	call := writeUpRoutes(t, w)
	body := map[string]any{"boardId": w.launch, "scope": "board", "outline": writeUpOutline()}
	for _, path := range []string{"/board/aiWriteUp", "/board/aiWriteUpDoc"} {
		for _, who := range []string{"", "gus"} {
			if code, got := call(who, path, body); code != http.StatusUnauthorized {
				t.Errorf("%s as %q: %d %s", path, who, code, got)
			}
		}
		for _, who := range []string{"vic", "ned"} {
			where := map[string]string{"vic": "Launch", "ned": "this board's project"}[who]
			code, got := call(who, path, body)
			if code != http.StatusForbidden || !strings.Contains(got, `"code":"forbidden"`) ||
				!strings.Contains(got, "Only board editors who can add docs to "+where+" can write this up.") {
				t.Errorf("%s as %s: %d %s", path, who, code, got)
			}
		}
	}
	if code, got := call("mia", "/board/aiWriteUpDoc", body); code != http.StatusOK || !strings.Contains(got, `"docId"`) {
		t.Errorf("an editor in the project: %d %s", code, got)
	}
	// The app's whole router, its CSRF origin check off as the app's other
	// route tests have it (a test request has no browser Origin): the body cap
	// is what answers.
	t.Setenv("CSRF_DISABLED", "true")
	app := writeUpCaller(t, w, router.Routes())
	big := map[string]any{"boardId": w.launch, "scope": "board", "outline": writeUpOutline(), "pad": strings.Repeat("x", 1<<20)}
	before := writeUpStored(t, w)
	for _, path := range []string{"/board/aiWriteUp", "/board/aiWriteUpDoc"} {
		if code, got := app("mia", path, big); code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s with a body over 1 MiB: %d %.200s", path, code, got)
		}
	}
	if after := writeUpStored(t, w); after != before {
		t.Errorf("an oversize body wrote [docs, doc labels] %v -> %v", before, after)
	}
}

// writeUpModel is the workspace's model: every chat it is sent, each answered
// with one outline; fakeOllama answers the rest.
type writeUpModel struct {
	mu    sync.Mutex
	chats []string
}

func (m *writeUpModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/chat" {
		fakeOllama{}.ServeHTTP(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.chats = append(m.chats, string(raw))
	m.mu.Unlock()
	outline := `{"title":"Launch write-up","themes":[{"title":"Shipping","points":["The beta ships in December"],"itemIds":["t1"]}],"decisions":[],"actions":[]}`
	_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": outline}, "done": true})
}

func (m *writeUpModel) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.chats...)
}

// A write-up's words reach the model only from the board's own stored scene,
// as the frame's sync wrote it (lib/board/privateNotes: a note held in private
// mode is stored as its veiled copy, its last public words or none, locked and
// named as its author's), never from the request; and only once the board's
// label lets them leave: a read through an API token or for a remote brain is
// refused (C10, business/Label Kept) before the model is asked anything.
func TestWriteUpSendsTheModelOnlyTheStoredVeiledWordsOnceTheLabelLetsThem(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-writeup-secret")
	t.Setenv("ALLOWED_USERS", "")
	w := setupWriteUpWorld(t)
	mia := w.people["mia"]

	// Launch as the frame's sync stores it while Mia holds two notes: one
	// edited in private (its last public words) and one made in private (none).
	veiled := func(n scene.Note) []scene.Element {
		els := n.Elements(2)
		for _, el := range els {
			data, _ := el["customData"].(map[string]any)
			if data == nil {
				data = map[string]any{}
			}
			data["privateBy"], data["privateName"] = mia.UserDgraphInfo.Uuid, "Mia"
			el["customData"], el["locked"] = data, true
		}
		return els
	}
	note := scene.Text("t1", 10, 10, 300, "Ship the beta on 2026-12-01, Mia owns it.", scene.TextStyle{}, 1)
	note["frameId"] = "f1"
	elements := []scene.Element{scene.Frame("f1", "Plans", 0, 0, 400, 400, 1), note,
		scene.Text("t2", 500, 10, 300, "We decided to keep the free plan.", scene.TextStyle{}, 1)}
	elements = append(elements, veiled(scene.Note{ID: "p1", X: 900, Y: 10, W: 200, H: 200, Text: "Old public words"})...)
	elements = append(elements, veiled(scene.Note{ID: "p2", X: 1200, Y: 10, W: 200, H: 200, Text: ""})...)
	state, _, err := scene.State(12, elements, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := boardBusiness.UpdateBoardFromCollab(w.ctx, &boardAdapter.InputBoardCollabUpdate{BoardUuid: w.launch, State: state, Snippet: "7 elements"}); err != nil {
		t.Fatal(err)
	}

	model := &writeUpModel{}
	srv := httptest.NewServer(model)
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)
	if _, err := w.pg.Exec(`UPDATE ai_settings SET embedding_dimension = $1, rate_limit_per_min = 1000`, fakeEmbeddingDim); err != nil {
		t.Fatal(err)
	}
	if err := ai.InitAIService(); err != nil || !ai.GetService().IsEnabled() {
		t.Fatalf("the AI did not come up: %v", err)
	}
	t.Cleanup(func() {
		_, _ = w.pg.Exec(`UPDATE ai_settings SET enabled = false`)
		_ = ai.ReloadAIService(context.Background())
	})

	scope := aiBusiness.WriteUpScope{BoardUUID: w.launch, Scope: aiBusiness.WriteUpScopeBoard}
	for how, ctx := range map[string]context.Context{
		"through an API token": helpers.WithActsThroughToken(w.ctx),
		"for a remote brain":   helpers.WithRemoteBrain(w.ctx, uuid.NewString()),
	} {
		_, err := aiBusiness.WriteUpBoard(ctx, &mia, scope)
		refusedAs(t, err, labelBusiness.CodeForbids)
		if n := len(model.sent()); n != 0 {
			t.Fatalf("a read %s: the model was asked %d times before the label refused", how, n)
		}
	}

	// In the app the label lets it: one model call, with the stored words and
	// no others, though the request carries an old client's words beside its ids.
	held := "HELD cut the price in half"
	code, got := writeUpRoutes(t, w)("mia", "/board/aiWriteUp", map[string]any{"boardId": w.launch, "scope": "board",
		"items":    []map[string]string{{"id": "p1", "text": held}},
		"elements": []map[string]any{{"id": "p1-label", "type": "text", "text": held, "containerId": "p1"}}})
	if code != http.StatusOK || !strings.Contains(got, "Launch write-up") {
		t.Fatalf("Mia's preview: %d %s", code, got)
	}
	sent := model.sent()
	if len(sent) != 1 {
		t.Fatalf("the model was asked %d times, want once", len(sent))
	}
	for _, want := range []string{"Ship the beta on 2026-12-01", "We decided to keep the free plan.", "Old public words"} {
		if !strings.Contains(sent[0], want) {
			t.Errorf("the model wasn't sent the stored %q", want)
		}
	}
	if strings.Contains(sent[0], "cut the price in half") {
		t.Errorf("words the request carried reached the model")
	}
}
