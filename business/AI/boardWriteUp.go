package business

// "Write this up" (claude-boards-09 item 1, miro-30 item 2): a board, a
// frame or a selection on it becomes a OneCamp doc with its themes,
// decisions and actions, each linked back to the items it came from.
//
// Two calls, both board editors' only (writeUpPlace):
//   - WriteUpBoard previews: the server reads the board's OWN stored scene,
//     cuts it to the scope (an id that isn't on the board is a 400) and asks
//     the workspace's own model for ONE object wrapping every list.
//   - WriteUpBoardDoc writes the outline the person kept into ONE doc in the
//     board's project (or their private docs), with no second model call. The
//     doc carries the board's label (business/Label InheritAcross) before its
//     body is written, so a write-up never launders it.
//
// Both ask the board's label first (business/Label Kept): words read through
// an API token, or for a remote brain, leave only as the label allows.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/google/uuid"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/business/Board/scene"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	entityLinkDomain "github.com/akashc777/OneCamp/domain/EntityLink"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/services/collab"
)

// The scopes a write-up reads.
const (
	WriteUpScopeBoard     = "board"
	WriteUpScopeFrame     = "frame"
	WriteUpScopeSelection = "selection"
)

// Bounds on what a write-up reads and writes.
const (
	writeUpMaxSelected  = 2000 // element ids one selection may name
	writeUpMaxThemes    = 8
	writeUpMaxPoints    = 8 // a theme's points
	writeUpMaxDecisions = 20
	writeUpMaxActions   = 30
	writeUpMaxItemIDs   = 20 // the items one line links to
	writeUpTitleLen     = 120
	writeUpLineLen      = 300
)

// WriteUpScope is what a write-up reads: a board, one of its frames, or the
// elements selected on it. Every id is the client's, checked against the
// board's own scene.
type WriteUpScope struct {
	BoardUUID  string
	Scope      string
	FrameID    string
	ElementIDs []string
}

// WriteUpTheme is one theme: its title, its points, the items it came from.
type WriteUpTheme struct {
	Title   string   `json:"title"`
	Points  []string `json:"points"`
	ItemIDs []string `json:"itemIds"`
}

// WriteUpDecision is one decision the items record.
type WriteUpDecision struct {
	Text    string   `json:"text"`
	ItemIDs []string `json:"itemIds"`
}

// WriteUpOwner is an action's owner: always a member of the board's project.
type WriteUpOwner struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// WriteUpAction is one thing to do, its owner and due date when the items
// name them (null when they don't, or name nobody in the project).
type WriteUpAction struct {
	Text    string        `json:"text"`
	Owner   *WriteUpOwner `json:"owner"`
	Due     *string       `json:"due"`
	ItemIDs []string      `json:"itemIds"`
}

// WriteUpDestination is where the doc goes, shown before it is written: a
// project's docs, or the writer's private docs.
type WriteUpDestination struct {
	Kind string `json:"kind"` // "project" or "private"
	ID   string `json:"id"`
	Name string `json:"name"`
}

// BoardWriteUp is a write-up's outline: the preview's answer and the create
// call's outline. Empty is a scope with no words on it (no model call).
type BoardWriteUp struct {
	Title       string              `json:"title"`
	Themes      []WriteUpTheme      `json:"themes"`
	Decisions   []WriteUpDecision   `json:"decisions"`
	Actions     []WriteUpAction     `json:"actions"`
	Empty       bool                `json:"empty"`
	Destination *WriteUpDestination `json:"destination,omitempty"`
}

// WriteUpDoc is the doc a write-up made.
type WriteUpDoc struct {
	DocID       string             `json:"docId"`
	URL         string             `json:"url"`
	Destination WriteUpDestination `json:"destination"`
}

// writeUpRefusal is the one refusal a write-up answers to someone who may not
// make it (contract: 403 "forbidden").
func writeUpRefusal(where string) error {
	msg := "Only board editors can write this up."
	if where != "" {
		msg = fmt.Sprintf("Only board editors who can add docs to %s can write this up.", where)
	}
	return &helpers.Refusal{Code: "forbidden", Msg: msg}
}

// writeUpBad is a request that names something not on the board: 400.
func writeUpBad(msg string) error {
	return &helpers.Refusal{Code: "bad_request", Msg: msg, Status: http.StatusBadRequest}
}

// writeUpUnavailable is a write-up the model or the store can't serve now: 503.
func writeUpUnavailable(msg string) error {
	return &helpers.Refusal{Code: "unavailable", Msg: msg, Status: http.StatusServiceUnavailable}
}

// writeUpPlace is a write-up's board and where its doc goes, once u may make
// it: a board editor (CanEdit) who is no guest and may add docs to the
// board's project. A board no project links goes to u's private docs; one
// that projects link goes to the first of them, by name, that is u's and
// whose space admits u (writeUpEnter). ErrBoardNotFound for a board u can't
// read; writeUpRefusal (403) for one they may not write up, naming a project
// only when it is u's (writeUpNamed).
func writeUpPlace(ctx context.Context, u *userModels.UserInfo, boardUUID string) (*dgraphStruct.DgraphBoard, docBusiness.Space, error) {
	me := u.UserDgraphInfo
	board, err := boardBusiness.ReadableBoard(ctx, boardUUID, me.Uid, me.Uuid)
	if err != nil {
		return nil, docBusiness.Space{}, err
	}
	// Every live linking project decides, u's or not: a board only others'
	// projects link is refused, never sent to u's private docs. The refusal's
	// words name only a project of u's.
	_, linked, err := entityLinkDomain.GetReverseLinksForRef(ctx, entityLinkDomain.RefBoard, board.Uuid, me.Uid)
	if err != nil {
		return nil, docBusiness.Space{}, err
	}
	projects := writeUpProjects(linked)
	who := accessBusiness.SubjectFor(ctx, u)
	if !boardBusiness.CanEdit(board, me.Uuid) || userDomain.ReadsAsGuest(ctx, me.Uuid) {
		return nil, docBusiness.Space{}, writeUpRefusal(writeUpNamed(projects, who))
	}
	if len(projects) == 0 {
		return board, docBusiness.Space{}, nil
	}
	sp, err := writeUpEnter(projects, who, func(projectUUID string) (docBusiness.Space, error) {
		return accessBusiness.EnterSpace(ctx, who, "project", projectUUID)
	})
	if err != nil {
		return nil, docBusiness.Space{}, err
	}
	return board, sp, nil
}

// writeUpTheirs is whether p is who's to write up into: they are in it, or
// they are a workspace admin acting themselves. Pure.
func writeUpTheirs(p *dgraphStruct.DgraphProject, who accessBusiness.Subject) bool {
	return p.ReaderIsIn() || who.ActingAdmin()
}

// writeUpNamed is the project a refusal may name to who: the first of
// projects (by name) that is theirs (writeUpTheirs). When projects link the
// board but none is theirs, "this board's project": no name reaches someone
// who can't open the project. "" when none links it. Pure.
func writeUpNamed(projects []*dgraphStruct.DgraphProject, who accessBusiness.Subject) string {
	for _, p := range projects {
		if writeUpTheirs(p, who) {
			return p.Name
		}
	}
	if len(projects) > 0 {
		return "this board's project"
	}
	return ""
}

// writeUpEnter is the space a write-up's doc goes to: the first of projects
// (by name) that is who's (writeUpTheirs) and that enter, the space's own
// rule (EnterSpace), admits; when it refuses one, the next of theirs is
// asked. The link's counts only choose which to ask. writeUpRefusal when it
// admits none.
func writeUpEnter(projects []*dgraphStruct.DgraphProject, who accessBusiness.Subject, enter func(projectUUID string) (docBusiness.Space, error)) (docBusiness.Space, error) {
	for _, p := range projects {
		if !writeUpTheirs(p, who) {
			continue
		}
		sp, err := enter(p.Uuid)
		if errors.Is(err, accessBusiness.ErrNotInSpace) || errors.Is(err, docBusiness.ErrNoSuchSpace) {
			continue
		}
		if err != nil {
			return docBusiness.Space{}, err
		}
		return sp, nil
	}
	return docBusiness.Space{}, writeUpRefusal(writeUpNamed(projects, who))
}

// writeUpProjects is the live projects linking a board, by name (then id), each
// once. Pure.
func writeUpProjects(linked []*dgraphStruct.DgraphProject) []*dgraphStruct.DgraphProject {
	seen := map[string]bool{}
	out := make([]*dgraphStruct.DgraphProject, 0, len(linked))
	for _, p := range linked {
		if p == nil || p.Uuid == "" || seen[p.Uuid] {
			continue
		}
		seen[p.Uuid] = true
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Uuid < out[j].Uuid
	})
	return out
}

// writeUpDestination is where a doc in sp goes, in the person's words.
func writeUpDestination(sp docBusiness.Space) WriteUpDestination {
	if sp.Kind == "" {
		return WriteUpDestination{Kind: "private", Name: "Your private docs"}
	}
	return WriteUpDestination{Kind: "project", ID: sp.UUID, Name: sp.Name}
}

// writeUpItems is the words in scope on the board's own stored scene, cleaned
// and bounded as every board AI request's are (cleanBoardItems), with the
// frame's name for a frame's write-up.
func writeUpItems(ctx context.Context, boardUUID string, in WriteUpScope) ([]BoardClusterInput, string, error) {
	stored, err := boardBusiness.GetSystemBoardByUUID(ctx, boardUUID)
	if err != nil || stored == nil || (stored.State == "" && stored.StateKey != "") {
		helpers.LogErrorWithContext(ctx, "business/WriteUpBoard: board %s's document couldn't be read: %+v", boardUUID, err)
		return nil, "", writeUpUnavailable("The board couldn't be read just now. Try again in a moment.")
	}
	elements := map[string]any{}
	if stored.State != "" {
		roots, err := scene.StateRoots(stored.State)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/WriteUpBoard: board %s's document isn't readable: %+v", boardUUID, err)
			return nil, "", writeUpUnavailable("The board couldn't be read just now. Try again in a moment.")
		}
		for id, v := range roots["elements"] {
			elements[id] = v
		}
	}
	items, err := writeUpCut(elements, in)
	if err != nil {
		return nil, "", err
	}
	frameName := ""
	in2 := make([]BoardClusterInput, 0, len(items))
	for _, it := range items {
		if it.Kind == "frame" && it.ID == in.FrameID {
			frameName = it.Text
		}
		in2 = append(in2, BoardClusterInput{ID: it.ID, Text: it.Text})
	}
	clean, _ := cleanBoardItems(in2, boardClusterMaxItems)
	return clean, frameName, nil
}

// writeUpCut is what the board says (scene.TextItems) within the scope: the
// whole board; a live frame's name and the words in it; or the selected
// elements' words, with a selected frame's words and the container of a
// selected bound text. A frame or element that isn't live on the board is a
// 400, as is a scope it doesn't know. Pure.
func writeUpCut(elements map[string]any, in WriteUpScope) ([]scene.TextItem, error) {
	all := scene.TextItems(elements)
	switch in.Scope {
	case WriteUpScopeBoard:
		return all, nil
	case WriteUpScopeFrame:
		if !scene.Frames(elements)[in.FrameID] {
			return nil, writeUpBad("That frame isn't on this board.")
		}
		var out []scene.TextItem
		for _, it := range all {
			if it.Frame == in.FrameID {
				out = append(out, it)
			}
		}
		return out, nil
	case WriteUpScopeSelection:
		if len(in.ElementIDs) == 0 || len(in.ElementIDs) > writeUpMaxSelected {
			return nil, writeUpBad(fmt.Sprintf("Select between 1 and %d items to write up.", writeUpMaxSelected))
		}
		picked := make(map[string]bool, len(in.ElementIDs))
		for _, id := range in.ElementIDs {
			el, ok := elements[id].(map[string]any)
			if !ok || el["isDeleted"] == true {
				return nil, writeUpBad("Something selected isn't on this board.")
			}
			picked[id] = true
			if c, _ := el["containerId"].(string); c != "" {
				picked[c] = true
			}
		}
		var out []scene.TextItem
		for _, it := range all {
			if picked[it.ID] || (it.Frame != "" && picked[it.Frame]) {
				out = append(out, it)
			}
		}
		return out, nil
	}
	return nil, writeUpBad("Write up the board, a frame or a selection.")
}

// oneOrMany is a list the model may answer as one value instead (JSON mode
// answers an object; a small model still writes a lone item bare): either
// reads as the list.
type oneOrMany[T any] []T

func (l *oneOrMany[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*l = nil
		return nil
	}
	if b[0] == '[' {
		var many []T
		if err := json.Unmarshal(b, &many); err != nil {
			return err
		}
		*l = many
		return nil
	}
	var one T
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*l = oneOrMany[T]{one}
	return nil
}

// writeUpRaw is the ONE object the model answers with, every list in it.
type writeUpRaw struct {
	Title  string `json:"title"`
	Themes oneOrMany[struct {
		Title   string            `json:"title"`
		Points  oneOrMany[string] `json:"points"`
		ItemIDs oneOrMany[string] `json:"item_ids"`
	}] `json:"themes"`
	Decisions oneOrMany[struct {
		Text    string            `json:"text"`
		ItemIDs oneOrMany[string] `json:"item_ids"`
	}] `json:"decisions"`
	Actions oneOrMany[struct {
		Text    string            `json:"text"`
		Owner   string            `json:"owner"`
		Due     string            `json:"due"`
		ItemIDs oneOrMany[string] `json:"item_ids"`
	}] `json:"actions"`
}

// parseWriteUp reads the model's answer into an outline with owners named as
// the model named them (Owner.Name, no uuid yet); ok is false when it isn't
// one object or says nothing at all.
func parseWriteUp(out string) (BoardWriteUp, bool) {
	var raw writeUpRaw
	js := helpers.ExtractJSON(out, '{')
	if js == "" || json.Unmarshal([]byte(js), &raw) != nil {
		return BoardWriteUp{}, false
	}
	w := BoardWriteUp{Title: raw.Title}
	for _, t := range raw.Themes {
		w.Themes = append(w.Themes, WriteUpTheme{Title: t.Title, Points: t.Points, ItemIDs: t.ItemIDs})
	}
	for _, d := range raw.Decisions {
		w.Decisions = append(w.Decisions, WriteUpDecision{Text: d.Text, ItemIDs: d.ItemIDs})
	}
	for _, a := range raw.Actions {
		act := WriteUpAction{Text: a.Text, ItemIDs: a.ItemIDs}
		if a.Owner != "" {
			act.Owner = &WriteUpOwner{Name: a.Owner}
		}
		if a.Due != "" {
			due := a.Due
			act.Due = &due
		}
		w.Actions = append(w.Actions, act)
	}
	return w, len(w.Themes)+len(w.Decisions)+len(w.Actions) > 0
}

// cleanWriteUp bounds an outline, the model's or the client's: every text
// cleaned (cleanLabel), empty lines dropped, ids kept only when they are items
// in scope (known), due dates as YYYY-MM-DD or none, lists capped and never
// null. A due is the day of the instant a Draft task keeps (normalizeDueDate:
// a stated day at its midnight where the asker is, ctx's reader zone, else
// noon UTC), so it is the stated day. Owners are left as they came:
// resolveWriteUpOwners decides them. Pure but for ctx's reader zone.
func cleanWriteUp(ctx context.Context, w BoardWriteUp, known map[string]string) BoardWriteUp {
	ids := func(in []string) []string {
		out := []string{}
		seen := map[string]bool{}
		for _, id := range in {
			id = strings.TrimSpace(id)
			if known[id] != "" && !seen[id] && len(out) < writeUpMaxItemIDs {
				seen[id] = true
				out = append(out, id)
			}
		}
		return out
	}
	out := BoardWriteUp{Title: cleanLabel(w.Title, writeUpTitleLen), Themes: []WriteUpTheme{}, Decisions: []WriteUpDecision{}, Actions: []WriteUpAction{}}
	for _, t := range w.Themes {
		th := WriteUpTheme{Title: cleanLabel(t.Title, writeUpTitleLen), Points: []string{}, ItemIDs: ids(t.ItemIDs)}
		for _, p := range t.Points {
			if p = cleanLabel(p, writeUpLineLen); p != "" && len(th.Points) < writeUpMaxPoints {
				th.Points = append(th.Points, p)
			}
		}
		if th.Title != "" && len(out.Themes) < writeUpMaxThemes {
			out.Themes = append(out.Themes, th)
		}
	}
	for _, d := range w.Decisions {
		if text := cleanLabel(d.Text, writeUpLineLen); text != "" && len(out.Decisions) < writeUpMaxDecisions {
			out.Decisions = append(out.Decisions, WriteUpDecision{Text: text, ItemIDs: ids(d.ItemIDs)})
		}
	}
	for _, a := range w.Actions {
		text := cleanLabel(a.Text, writeUpLineLen)
		if text == "" || len(out.Actions) >= writeUpMaxActions {
			continue
		}
		act := WriteUpAction{Text: text, ItemIDs: ids(a.ItemIDs)}
		if a.Owner != nil {
			act.Owner = &WriteUpOwner{UUID: strings.TrimSpace(a.Owner.UUID), Name: cleanLabel(a.Owner.Name, writeUpTitleLen)}
		}
		if a.Due != nil {
			if d := normalizeDueDate(ctx, *a.Due); d != "" {
				day := d[:10]
				act.Due = &day
			}
		}
		out.Actions = append(out.Actions, act)
	}
	return out
}

// resolveWriteUpOwners keeps an action's owner only when they are a person in
// sp (the board's project): by uuid when the outline names one (the create
// call's), else by name (the model's) as a name means someone (personNamed,
// strict). Anyone else, a bot, someone who has left, or no project, is no
// owner. One read of the project's people by user_uuid (sp.Members' keys; the
// graph-uid read refuses them), and none when no action names an owner.
func resolveWriteUpOwners(ctx context.Context, w *BoardWriteUp, sp docBusiness.Space) error {
	named := false
	for _, a := range w.Actions {
		named = named || a.Owner != nil
	}
	if !named {
		return nil
	}
	var people []*dgraphStruct.DgraphUser
	if sp.Kind != "" && len(sp.Members) > 0 {
		ids := make([]string, 0, len(sp.Members))
		for id := range sp.Members {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		found, err := userDomain.GetActiveDgraphUsersByUUIDsLight(ctx, ids)
		if err != nil {
			return err
		}
		for _, p := range found {
			if p != nil && !p.IsBot && sp.Members[strings.ToLower(p.Uuid)] {
				people = append(people, p)
			}
		}
	}
	for i := range w.Actions {
		w.Actions[i].Owner = writeUpOwner(people, w.Actions[i].Owner)
	}
	return nil
}

// writeUpOwner is the person among people (the project's) an owner means, by
// uuid or else by name; nil for nobody. Pure.
func writeUpOwner(people []*dgraphStruct.DgraphUser, o *WriteUpOwner) *WriteUpOwner {
	if o == nil {
		return nil
	}
	var p *dgraphStruct.DgraphUser
	if o.UUID != "" {
		for _, c := range people {
			if strings.EqualFold(c.Uuid, o.UUID) {
				p = c
			}
		}
	} else if name := strings.TrimPrefix(strings.TrimSpace(o.Name), "@"); name != "" {
		p = personNamed(people, name, true)
	}
	if p == nil {
		return nil
	}
	return &WriteUpOwner{UUID: p.Uuid, Name: helpers.FirstNonEmpty(strings.TrimSpace(p.UserFullName), p.UserName)}
}

// writeUpWho is the person as the board's label names them.
func writeUpWho(ctx context.Context, u *userModels.UserInfo) labelBusiness.Who {
	return labelBusiness.WhoOf(ctx, u.UserDgraphInfo.Uid, u.UserDgraphInfo.Uuid, false, "")
}

// WriteUpBoard previews a write-up of the scope: who may (writeUpPlace), the
// board's label (Kept: its own words when the read leaves through a token or
// to a remote brain), the words in scope, then ONE model call answering one
// object. An empty scope answers Empty with no model call.
func WriteUpBoard(ctx context.Context, u *userModels.UserInfo, in WriteUpScope) (*BoardWriteUp, error) {
	board, sp, err := writeUpPlace(ctx, u, in.BoardUUID)
	if err != nil {
		return nil, err
	}
	items, frameName, err := writeUpItems(ctx, board.Uuid, in)
	if err != nil {
		return nil, err
	}
	if err := labelBusiness.Kept(ctx, writeUpWho(ctx, u), boardBusiness.KindBoard, board.Uuid); err != nil {
		return nil, err
	}
	dest := writeUpDestination(sp)
	if len(items) == 0 {
		return &BoardWriteUp{Themes: []WriteUpTheme{}, Decisions: []WriteUpDecision{}, Actions: []WriteUpAction{}, Empty: true, Destination: &dest}, nil
	}
	llm, cb, err := boardAIModel(ctx, u.UserDgraphInfo.Uuid)
	if errors.Is(err, errBoardAIOff) {
		return nil, writeUpUnavailable(ai.AIOffWords)
	}
	if err != nil {
		return nil, err
	}
	system, user := writeUpPrompt(board.Title, frameName, items)
	out, err := ai.ChatJSONWithRetry(ctx, llm, cb, system, user, ai.ChatOptions{Temperature: 0.2, MaxTokens: 2000}, func(out string) bool {
		_, ok := parseWriteUp(out)
		return ok
	})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/WriteUpBoard: the model failed: %+v", err)
	}
	raw, ok := parseWriteUp(out)
	if err != nil || !ok {
		return nil, writeUpUnavailable("The AI couldn't write this up right now. Try again in a moment.")
	}
	_, known := cleanBoardItems(items, boardClusterMaxItems)
	w := cleanWriteUp(ctx, raw, known)
	if err := resolveWriteUpOwners(ctx, &w, sp); err != nil {
		return nil, err
	}
	if w.Title == "" {
		w.Title = writeUpTitle(board.Title, frameName)
	}
	w.Destination = &dest
	return &w, nil
}

// WriteUpBoardDoc writes outline into ONE new doc where writeUpPlace says,
// after the same checks as the preview (the scope re-read: an outline's ids
// are kept only when they are items in it). Its label goes on first
// (InheritAcross, board to doc), then the doc, then its body, seeded into its
// live copy: the doc's first state is its body.
func WriteUpBoardDoc(ctx context.Context, u *userModels.UserInfo, in WriteUpScope, outline BoardWriteUp) (*WriteUpDoc, error) {
	if in.Scope == WriteUpScopeSelection && len(in.ElementIDs) == 0 {
		in.Scope = WriteUpScopeBoard // the outline's ids are checked against the whole board
	}
	board, sp, err := writeUpPlace(ctx, u, in.BoardUUID)
	if err != nil {
		return nil, err
	}
	items, frameName, err := writeUpItems(ctx, board.Uuid, in)
	if err != nil {
		return nil, err
	}
	who := writeUpWho(ctx, u)
	if err := labelBusiness.Kept(ctx, who, boardBusiness.KindBoard, board.Uuid); err != nil {
		return nil, err
	}
	_, known := cleanBoardItems(items, boardClusterMaxItems)
	w := cleanWriteUp(ctx, outline, known)
	if len(w.Themes)+len(w.Decisions)+len(w.Actions) == 0 {
		return nil, writeUpBad("There's nothing in this write-up to put in a doc.")
	}
	if err := resolveWriteUpOwners(ctx, &w, sp); err != nil {
		return nil, err
	}
	if w.Title == "" {
		w.Title = writeUpTitle(board.Title, frameName)
	}
	dest := writeUpDestination(sp)
	space := "private"
	if sp.Kind != "" {
		space = sp.Kind + ":" + sp.UUID
	}
	docUUID := uuid.NewString()
	if err := labelBusiness.InheritAcross(ctx, who, boardBusiness.KindBoard, docBusiness.LabelKind, map[string]string{board.Uuid: docUUID}); err != nil {
		return nil, err
	}
	doc, err := docBusiness.CreateDocInTree(ctx, &u.UserDgraphInfo, docBusiness.NewDoc{Title: w.Title, Space: space, UUID: docUUID}, nil)
	if err != nil {
		return nil, err
	}
	body := MarkAIGenerated(writeUpHTML(w, board, in, frameName))
	if _, err := seedDocBody(ctx, doc.Uuid, body, collab.By{UserUUID: u.UserDgraphInfo.Uuid}); err != nil {
		helpers.LogErrorWithContext(ctx, "business/WriteUpBoardDoc: doc %s was made but its body wasn't written: %+v", doc.Uuid, err)
		return nil, writeUpUnavailable("The doc was made, but its words couldn't be written. Try again in a moment.")
	}
	return &WriteUpDoc{DocID: doc.Uuid, URL: "/app/doc/" + doc.Uuid, Destination: dest}, nil
}

// writeUpTitle is a write-up's title when the outline has none.
func writeUpTitle(boardTitle, frameName string) string {
	what := helpers.FirstNonEmpty(strings.TrimSpace(frameName), strings.TrimSpace(boardTitle), "the board")
	return cleanLabel("Write-up: "+what, writeUpTitleLen)
}

// writeUpPrompt is the model's instructions and the items it reads.
func writeUpPrompt(boardTitle, frameName string, items []BoardClusterInput) (string, string) {
	var b strings.Builder
	b.WriteString("BOARD: " + cleanLabel(boardTitle, writeUpTitleLen) + "\n")
	if frameName != "" {
		b.WriteString("FRAME: " + frameName + "\n")
	}
	b.WriteString("ITEMS ([id] text):\n")
	b.WriteString(boardItemLines(items))
	return `You write up what a whiteboard's items say, for a document. Read ONLY the items; never add anything ` +
		`they don't say. Group them into a few THEMES (at most 8), each with a short title and a few one-line points. ` +
		`List the DECISIONS the items record, and the ACTIONS they ask for: an action's owner only when an item names ` +
		`a person, and its due date (YYYY-MM-DD) only when an item gives one. Every theme, decision and action lists ` +
		`the ids of the items it comes from. Reply with ONLY one JSON object, every list inside it, even a list of ` +
		`one: {"title": "a short title", "themes": [{"title": "...", "points": ["..."], "item_ids": ["an id"]}], ` +
		`"decisions": [{"text": "...", "item_ids": ["an id"]}], "actions": [{"text": "...", "owner": "a name or empty", ` +
		`"due": "YYYY-MM-DD or empty", "item_ids": ["an id"]}]}. Use empty lists for what the items don't have. ` +
		`Use only ids from the list. No prose outside the JSON, no code fences.`, b.String()
}

// writeUpHTML is the doc's body: where it came from (the board, and the
// frame), then Themes, Decisions and Actions, each line linked to the first
// item it came from. Everything is escaped: the words are the model's and
// the board's. Pure.
func writeUpHTML(w BoardWriteUp, board *dgraphStruct.DgraphBoard, in WriteUpScope, frameName string) string {
	boardPath := "/app/board/" + url.PathEscape(board.Uuid)
	link := func(href, text string) string {
		return `<a href="` + html.EscapeString(href) + `">` + html.EscapeString(text) + `</a>`
	}
	source := func(ids []string) string {
		if len(ids) == 0 {
			return ""
		}
		return " (" + link(boardPath+"?element="+url.QueryEscape(ids[0]), "on the board") + ")"
	}
	var b strings.Builder
	b.WriteString("<p>Written up from the board " + link(boardPath, helpers.FirstNonEmpty(strings.TrimSpace(board.Title), "Untitled board")))
	if in.Scope == WriteUpScopeFrame && in.FrameID != "" {
		b.WriteString(", frame " + link(boardPath+"?frame="+url.QueryEscape(in.FrameID), helpers.FirstNonEmpty(frameName, "Frame")))
	}
	b.WriteString(".</p>")
	section := func(title string, n int, line func(i int) string) {
		b.WriteString("<h2>" + title + "</h2>")
		if n == 0 {
			b.WriteString("<p>None on the board.</p>")
			return
		}
		b.WriteString("<ul>")
		for i := 0; i < n; i++ {
			b.WriteString("<li><p>" + line(i) + "</p></li>")
		}
		b.WriteString("</ul>")
	}
	b.WriteString("<h2>Themes</h2>")
	if len(w.Themes) == 0 {
		b.WriteString("<p>None on the board.</p>")
	}
	for _, t := range w.Themes {
		b.WriteString("<h3>" + html.EscapeString(t.Title) + "</h3>")
		if len(t.Points) > 0 {
			b.WriteString("<ul>")
			for _, p := range t.Points {
				b.WriteString("<li><p>" + html.EscapeString(p) + "</p></li>")
			}
			b.WriteString("</ul>")
		}
		if s := source(t.ItemIDs); s != "" {
			b.WriteString("<p>From" + s + "</p>")
		}
	}
	section("Decisions", len(w.Decisions), func(i int) string {
		return html.EscapeString(w.Decisions[i].Text) + source(w.Decisions[i].ItemIDs)
	})
	section("Actions", len(w.Actions), func(i int) string {
		a := w.Actions[i]
		line := html.EscapeString(a.Text)
		if a.Owner != nil {
			line += " — " + html.EscapeString(a.Owner.Name)
		}
		if a.Due != nil {
			line += " — due " + html.EscapeString(*a.Due)
		}
		return line + source(a.ItemIDs)
	})
	return b.String()
}
