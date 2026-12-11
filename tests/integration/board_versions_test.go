//go:build integration
// +build integration

package integration_test

// A board's versions (miro-35 "Version history and recovery"): kept for 90
// days without the per-board cap hollowing them out, previewed before a
// restore, and restored into a copy, each only by the board's editors.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	boardAdapter "github.com/akashc777/OneCamp/adapter/Board"
	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/business/Board/scene"
	boardController "github.com/akashc777/OneCamp/controllers/Board"
	labelController "github.com/akashc777/OneCamp/controllers/Label"
	boardDomain "github.com/akashc777/OneCamp/domain/Board"
	postgresStruct "github.com/akashc777/OneCamp/models/postgres"
	snapshotModels "github.com/akashc777/OneCamp/models/postgres/BoardSnapshot"
	labelModel "github.com/akashc777/OneCamp/models/postgres/Label"
)

// TestABoardKeepsItsNewestVersionsAndTheLastOfEachDay: a board with 40
// versions over 60 days (two a day, every third day) keeps its 15 newest and,
// of each earlier day, the newest of that day: the cap never hollows out the
// days the retention window keeps.
func TestABoardKeepsItsNewestVersionsAndTheLastOfEachDay(t *testing.T) {
	ctx := context.Background()
	w := newDocsWorld(t, []string{"ada"})
	board := uuid.NewString()
	midnight := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	type version struct {
		key string
		at  time.Time
	}
	var all []version
	for i := 0; i < 20; i++ {
		day := midnight.AddDate(0, 0, -3*i)
		for _, h := range []int{2, 14} {
			v := version{key: fmt.Sprintf("boards/%s/v-%02d-%02d", board, i, h), at: day.Add(time.Duration(h) * time.Hour)}
			all = append(all, v)
			if _, err := w.env.PG.Exec(`INSERT INTO board_snapshots (board_uuid, object_key, element_count, state_bytes, reason, created_at)
				VALUES ($1, $2, 1, 10, 'interval', $3)`, board, v.key, v.at); err != nil {
				t.Fatal(err)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	want := map[string]bool{}
	newestOfDay := map[string]bool{}
	for i, v := range all {
		day := v.at.Format("2006-01-02")
		if i < 15 || !newestOfDay[day] {
			want[v.key] = true
		}
		newestOfDay[day] = true
	}

	removed, err := snapshotModels.PruneBoardSnapshots(ctx, board, 15)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := w.env.PG.Query(`SELECT object_key FROM board_snapshots WHERE board_uuid = $1`, board)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	kept := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		kept[k] = true
	}
	if len(kept) != len(want) || len(removed) != len(all)-len(want) {
		t.Fatalf("kept %d versions and removed %d, want the 15 newest and the newest of each earlier day: %d kept, %d removed",
			len(kept), len(removed), len(want), len(all)-len(want))
	}
	for k := range want {
		if !kept[k] {
			t.Errorf("version %s went, and it is one of the 15 newest or the newest of its day", k)
		}
	}
}

// TestPruningOneBoardsVersionsLeavesEveryOtherBoards: pruning is one board's.
// A second board's 20 versions, two a day on every other day and an hour after
// the first board's on the days they share (so newer than most of the first's),
// all stay when the first board is pruned, and none of their stored blobs is
// among the keys the prune answers for removal.
func TestPruningOneBoardsVersionsLeavesEveryOtherBoards(t *testing.T) {
	ctx := context.Background()
	w := newDocsWorld(t, []string{"ada"})
	board, other := uuid.NewString(), uuid.NewString()
	midnight := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	insert := func(boardUUID, key string, at time.Time) {
		t.Helper()
		if _, err := w.env.PG.Exec(`INSERT INTO board_snapshots (board_uuid, object_key, element_count, state_bytes, reason, created_at)
			VALUES ($1, $2, 1, 10, 'interval', $3)`, boardUUID, key, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		for _, h := range []int{2, 14} {
			insert(board, fmt.Sprintf("boards/%s/v-%02d-%02d", board, i, h), midnight.AddDate(0, 0, -3*i).Add(time.Duration(h)*time.Hour))
		}
	}
	otherKeys := map[string]bool{}
	for i := 0; i < 10; i++ {
		for _, h := range []int{3, 15} {
			k := fmt.Sprintf("boards/%s/v-%02d-%02d", other, i, h)
			otherKeys[k] = true
			insert(other, k, midnight.AddDate(0, 0, -2*i).Add(time.Duration(h)*time.Hour))
		}
	}

	removed, err := snapshotModels.PruneBoardSnapshots(ctx, board, 15)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range removed {
		if otherKeys[k] {
			t.Errorf("pruning board %s answered the other board's version %s for removal", board, k)
		}
	}
	var left int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM board_snapshots WHERE board_uuid = $1`, other).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != len(otherKeys) {
		t.Errorf("the other board has %d versions after pruning board %s, want all %d", left, board, len(otherKeys))
	}
	// The first board's 40 keep the 15 newest and the newest of each earlier
	// day: the 2 a.m. version of its 8th to 20th days goes, 13 keys, all its own.
	mine := 0
	for _, k := range removed {
		if strings.HasPrefix(k, "boards/"+board+"/") {
			mine++
		}
	}
	if mine != 13 || len(removed) != 13 {
		t.Errorf("pruning board %s removed %d keys, %d of them its own; want 13, all its own", board, len(removed), mine)
	}
}

// TestABoardsHistoryListsEveryVersionItKeeps: a board that changed on each
// of its last 70 days keeps a version of every one of them (the newest of
// each day, inside the 90 days), more than 50; its history lists them all,
// so each can be previewed and restored, not only the 50 newest.
func TestABoardsHistoryListsEveryVersionItKeeps(t *testing.T) {
	w := newDocsWorld(t, []string{"ada", "maya", "sam"})
	startMinio(t)
	board, _, _ := versionsBoard(t, w, "Roadmap")
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	for i := 1; i <= 70; i++ {
		if _, err := w.env.PG.Exec(`INSERT INTO board_snapshots (board_uuid, object_key, element_count, state_bytes, reason, created_at)
			VALUES ($1, $2, 1, 10, 'interval', $3)`, board, fmt.Sprintf("boards/%s/day-%02d", board, i), midnight.AddDate(0, 0, -i).Add(12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	var kept int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM board_snapshots WHERE board_uuid = $1`, board).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	rec := w.callQuery(boardController.GetBoardSnapshots, "maya", "?board_uuid="+board)
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("maya lists the board's versions: %d %v (%s)", rec.Code, err, rec.Body)
	}
	if len(out.Data) != kept {
		t.Errorf("the history lists %d of the board's %d kept versions, want every one", len(out.Data), kept)
	}
}

// versionsBoard is a board of ada's with maya as its editor and sam a member
// who may only read it, with one version kept: its id and the state it holds.
func versionsBoard(t *testing.T, w *docsWorld, title string) (board, version, state string) {
	t.Helper()
	state = boardState(t, "undo-before.b64")
	board, version = versionsBoardOf(t, w, title, state)
	return board, version, state
}

// versionsBoardOf is versionsBoard with the state its first save keeps.
func versionsBoardOf(t *testing.T, w *docsWorld, title, state string) (board, version string) {
	t.Helper()
	ctx := context.Background()
	board = uuid.NewString()
	w.dg.Mutate(t, []map[string]any{{"uid": "_:b", "dgraph.type": "Board", "board_uuid": board, "board_title": title,
		"board_private": false, "board_deleted_at": "0001-01-01T00:00:00Z",
		"board_created_by":    map[string]any{"uid": w.uids["ada"]},
		"board_editing_users": []map[string]any{{"uid": w.uids["ada"]}, {"uid": w.uids["maya"]}}}})
	if err := boardBusiness.UpdateBoardFromCollab(ctx, &boardAdapter.InputBoardCollabUpdate{BoardUuid: board, State: state, Snippet: "4 elements"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline) && version == ""; time.Sleep(100 * time.Millisecond) {
		_ = w.env.PG.QueryRow(`SELECT id FROM board_snapshots WHERE board_uuid = $1`, board).Scan(&version)
	}
	if version == "" {
		t.Fatal("the board's first save kept no version")
	}
	return board, version
}

// liveIDs is the ids of the elements a board state shows, sorted.
func liveIDs(t *testing.T, state string) []string {
	t.Helper()
	roots, err := scene.StateRoots(state)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for id, v := range roots["elements"] {
		if el, ok := v.(map[string]any); ok && el["isDeleted"] != true {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// TestABoardsVersionIsPreviewedOnlyByItsEditors: the board's owner and its
// editors read one version's drawing; a member who may only read the board
// is refused, and a version of another board is not found by its id. The
// history list and the restore answer the same: one gate (versionsBoard).
func TestABoardsVersionIsPreviewedOnlyByItsEditors(t *testing.T) {
	w := newDocsWorld(t, []string{"ada", "maya", "sam"})
	startMinio(t)
	board, version, state := versionsBoard(t, w, "Launch retro")
	other, otherVersion, _ := versionsBoard(t, w, "Hiring plan")
	_ = other

	read := func(who, b, v string) (int, []string) {
		rec := w.callQuery(boardController.GetBoardSnapshot, who, "?board_uuid="+b+"&snapshot_id="+v)
		if rec.Code != http.StatusOK {
			return rec.Code, nil
		}
		var out struct {
			Data struct {
				Elements []map[string]any `json:"elements"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s's preview: %v (%s)", who, err, rec.Body)
		}
		var ids []string
		for _, el := range out.Data.Elements {
			ids = append(ids, fmt.Sprint(el["id"]))
		}
		sort.Strings(ids)
		return rec.Code, ids
	}
	want := liveIDs(t, state)
	for _, who := range []string{"ada", "maya"} {
		code, ids := read(who, board, version)
		if code != http.StatusOK || strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("%s previews the version: %d %v, want 200 with %v", who, code, ids, want)
		}
	}
	if code, _ := read("sam", board, version); code != http.StatusForbidden {
		t.Errorf("sam, who may only read the board, previews its version: %d, want 403", code)
	}
	if code, _ := read("ada", board, otherVersion); code != http.StatusNotFound {
		t.Errorf("another board's version read by this board's id: %d, want 404", code)
	}

	// The list and the restore share the gate: sam is refused both, and so
	// is sam as a workspace admin who doesn't edit the board; another board's
	// version is not restored through this one; ada and maya list and restore.
	list := func(who string) int {
		return w.callQuery(boardController.GetBoardSnapshots, who, "?board_uuid="+board).Code
	}
	restore := func(who string, admin bool, v string) int {
		return w.callAt(boardController.RestoreBoardSnapshot, who, admin, `{"board_uuid":"`+board+`","snapshot_id":"`+v+`"}`).Code
	}
	if code := list("sam"); code != http.StatusForbidden {
		t.Errorf("sam, who may only read the board, lists its versions: %d, want 403", code)
	}
	for _, admin := range []bool{false, true} {
		if code := restore("sam", admin, version); code != http.StatusForbidden {
			t.Errorf("sam (admin %v), who doesn't edit the board, restores its version: %d, want 403", admin, code)
		}
	}
	if code := restore("ada", false, otherVersion); code != http.StatusNotFound {
		t.Errorf("another board's version restored by this board's id: %d, want 404", code)
	}
	for _, who := range []string{"ada", "maya"} {
		if code := list(who); code != http.StatusOK {
			t.Errorf("%s lists the board's versions: %d, want 200", who, code)
		}
		if code := restore(who, false, version); code != http.StatusOK {
			t.Errorf("%s restores the board's version: %d, want 200", who, code)
		}
	}
}

// TestAVersionRestoredIntoACopyIsTheirsWithTheLabel: an editor restores a
// version into a copy: a new private board of theirs, named for the version,
// holding its drawing and carrying the board's label; the board it came from
// is as it was. A member who may only read the board makes no copy.
func TestAVersionRestoredIntoACopyIsTheirsWithTheLabel(t *testing.T) {
	ctx := context.Background()
	w := newDocsWorld(t, []string{"ada", "maya", "sam"}, "ada")
	startMinio(t)
	board, version, state := versionsBoard(t, w, "Launch retro")

	rec := w.callAt(labelController.DefineLabel, "ada", true, `{"name":"Confidential","colour":"red","rank":2,"rules":["no_guest_links"]}`)
	var defined struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &defined); err != nil || defined.Data.ID == "" {
		t.Fatalf("define the label: %d %s", rec.Code, rec.Body)
	}
	if rec := w.callAt(labelController.PutItemLabel, "ada", false, `{"label_id":"`+defined.Data.ID+`"}`, "kind", "board", "id", board); rec.Code != http.StatusOK {
		t.Fatalf("ada labels her board: %d %s", rec.Code, rec.Body)
	}
	body := `{"board_uuid":"` + board + `","snapshot_id":"` + version + `"}`

	if rec := w.callAt(boardController.CopyBoardSnapshot, "sam", false, body); rec.Code != http.StatusForbidden {
		t.Errorf("sam, who may only read the board, restores its version into a copy: %d, want 403", rec.Code)
	}
	rec = w.callAt(boardController.CopyBoardSnapshot, "maya", false, body)
	var made struct {
		Data struct {
			BoardUUID string `json:"board_uuid"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &made) != nil || made.Data.BoardUUID == "" {
		t.Fatalf("maya restores the version into a copy: %d %s", rec.Code, rec.Body)
	}
	copied, err := boardBusiness.GetSystemBoardByUUID(ctx, made.Data.BoardUUID)
	if err != nil || copied == nil {
		t.Fatalf("the copy: %v", err)
	}
	// The system read leaves the owner out; the sharing read carries it.
	owner := ""
	if owned, err := boardDomain.GetBoardPermissions(ctx, made.Data.BoardUUID); err == nil && owned != nil && owned.CreatedBy != nil {
		owner = owned.CreatedBy.Uuid
	}
	if owner != w.people["maya"].String() {
		t.Errorf("the copy is made by %q, want maya", owner)
	}
	if copied.IsPrivate == nil || !*copied.IsPrivate {
		t.Error("the copy is open to the workspace, want maya's own private board")
	}
	if !strings.HasPrefix(copied.Title, "Launch retro (version of ") {
		t.Errorf("the copy is called %q, want \"Launch retro (version of <date>)\"", copied.Title)
	}
	if got, want := strings.Join(liveIDs(t, copied.State), ","), strings.Join(liveIDs(t, state), ","); got != want {
		t.Errorf("the copy shows %s, want the version's %s", got, want)
	}
	l, err := labelModel.OfItem(ctx, "board", uuid.MustParse(made.Data.BoardUUID))
	if err != nil || l == nil || l.Name != "Confidential" {
		t.Errorf("the copy's label: %+v %v, want Confidential, the board's", l, err)
	}
	source, err := boardBusiness.GetSystemBoardByUUID(ctx, board)
	if err != nil || source == nil || source.State != state {
		t.Errorf("the board the version came from changed (%v)", err)
	}
	if b, _ := boardDomain.GetSystemBoardByUUID(ctx, board); b == nil || b.Title != "Launch retro" {
		t.Error("the board the version came from lost its name")
	}
}

// TestAVersionsPicturesAreTheCopysOwnFiles: each picture a version shows gets
// a file row of the copy's own, on the same stored object and made by the
// person who restored it, and the copy's picture points at that row; the
// board's own rows stay the board's.
func TestAVersionsPicturesAreTheCopysOwnFiles(t *testing.T) {
	ctx := context.Background()
	w := newDocsWorld(t, []string{"ada", "maya"}, "ada")
	startMinio(t)
	pics := map[string]string{uuid.NewString(): "boards/ada/sketch.png", uuid.NewString(): "boards/ada/photo.jpg"}
	var files []scene.File
	for id := range pics {
		files = append(files, scene.File{ID: "file-" + id[:8], ObjectUUID: id, MimeType: "image/png"})
	}
	state, _, err := scene.State(1, []scene.Element{{"id": "note", "type": "rectangle", "x": 0, "y": 0, "width": 40, "height": 40}}, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	board, version := versionsBoardOf(t, w, "Moodboard", state)
	for id, key := range pics {
		if err := attachmentBusiness.CreateAttachment(ctx, uuid.MustParse(id), key, w.people["ada"], postgresStruct.ATTACHMENT_SRC_BOARD, board); err != nil {
			t.Fatal(err)
		}
	}
	rec := w.callAt(boardController.CopyBoardSnapshot, "maya", false, `{"board_uuid":"`+board+`","snapshot_id":"`+version+`"}`)
	var made struct {
		Data struct {
			BoardUUID string `json:"board_uuid"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &made) != nil || made.Data.BoardUUID == "" {
		t.Fatalf("maya restores the version into a copy: %d %s", rec.Code, rec.Body)
	}
	rows, err := w.env.PG.Query(`SELECT id, obj_key, created_by FROM attachments WHERE src_key = $1 AND src_value = $2`, postgresStruct.ATTACHMENT_SRC_BOARD, made.Data.BoardUUID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	copyRows := map[string]string{}
	for rows.Next() {
		var id, key, by string
		if err := rows.Scan(&id, &key, &by); err != nil {
			t.Fatal(err)
		}
		if _, theBoards := pics[id]; theBoards || by != w.people["maya"].String() {
			t.Errorf("the copy's file %s on %s is the board's row or made by %s, want a new row made by maya", id, key, by)
		}
		copyRows[id] = key
	}
	if len(copyRows) != len(pics) {
		t.Fatalf("the copy has %d file rows, want one for each of the version's %d pictures", len(copyRows), len(pics))
	}
	copied, err := boardBusiness.GetSystemBoardByUUID(ctx, made.Data.BoardUUID)
	if err != nil || copied == nil {
		t.Fatalf("the copy: %v", err)
	}
	roots, err := scene.StateRoots(copied.State)
	if err != nil {
		t.Fatal(err)
	}
	shown := 0
	for _, v := range roots["files"] {
		f, _ := v.(map[string]any)
		obj, _ := f["objectUuid"].(string)
		key, ok := copyRows[obj]
		if !ok {
			t.Errorf("the copy's picture %v points at %q, want one of the copy's own rows", f["id"], obj)
		}
		for id, k := range pics {
			if f["id"] == "file-"+id[:8] && k != key {
				t.Errorf("the copy's picture %v is on %q, want %q, the version's", f["id"], key, k)
			}
		}
		shown++
	}
	if shown != len(pics) {
		t.Errorf("the copy shows %d pictures, want the version's %d", shown, len(pics))
	}
	var left int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM attachments WHERE src_key = $1 AND src_value = $2`, postgresStruct.ATTACHMENT_SRC_BOARD, board).Scan(&left); err != nil || left != len(pics) {
		t.Errorf("the board keeps %d file rows (%v), want its %d", left, err, len(pics))
	}
}

// TestAVersionWhoseDrawingIsGoneIsRefusedOnce: a version listed on the board
// whose stored drawing is gone (the age sweep removes blobs before rows) can't
// be read again, so its preview, its copy and its restore all answer the one
// refusal, 410 with words, never a 500 that asks to try again.
func TestAVersionWhoseDrawingIsGoneIsRefusedOnce(t *testing.T) {
	w := newDocsWorld(t, []string{"ada", "maya", "sam"})
	startMinio(t)
	board, _, _ := versionsBoard(t, w, "Sprint board")
	var lost string
	if err := w.env.PG.QueryRow(`INSERT INTO board_snapshots (board_uuid, object_key, element_count, state_bytes, reason, created_at)
		VALUES ($1, $2, 1, 10, 'interval', now() - interval '1 hour') RETURNING id`, board, "boards/"+board+"/no-such-object").Scan(&lost); err != nil {
		t.Fatal(err)
	}
	body := `{"board_uuid":"` + board + `","snapshot_id":"` + lost + `"}`
	for what, rec := range map[string]*httptest.ResponseRecorder{
		"preview": w.callQuery(boardController.GetBoardSnapshot, "maya", "?board_uuid="+board+"&snapshot_id="+lost),
		"copy":    w.callAt(boardController.CopyBoardSnapshot, "maya", false, body),
		"restore": w.callAt(boardController.RestoreBoardSnapshot, "maya", false, body),
	} {
		var out struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != http.StatusGone || out.Msg != "That version can't be read any more." {
			t.Errorf("the %s of a version whose drawing is gone: %d %q, want 410 \"That version can't be read any more.\"", what, rec.Code, out.Msg)
		}
	}
}
