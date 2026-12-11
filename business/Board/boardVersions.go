package business

// A board's versions before a restore (miro-35): one version's drawing read
// for a preview, and a version restored into a copy, a new board of the
// person's own. Both are the board's owner's, co-owners' and editors' (the
// list's gate, versionsBoard); a guest is never an editor.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"

	adapter "github.com/akashc777/OneCamp/adapter/Board"
	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	"github.com/akashc777/OneCamp/business/Board/scene"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	attachmentDomain "github.com/akashc777/OneCamp/domain/Attachment"
	domain "github.com/akashc777/OneCamp/domain/Board"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	postgresStruct "github.com/akashc777/OneCamp/models/postgres"
	snapshotModels "github.com/akashc777/OneCamp/models/postgres/BoardSnapshot"
)

// ErrVersionsRefused is a person who may not open a board's versions: only
// its owner, co-owners and editors may (CanEdit).
var ErrVersionsRefused = errors.New("only the board's editors can open its versions")

// ErrVersionUnreadable is a version whose stored drawing can't be read any
// more: its blob is gone (the age sweep removes blobs before rows), cut short
// or not a board. That is permanent, so its preview, copy and restore all
// answer this one refusal (410), never a 500 that asks to try again. Each
// failure wraps it (%w) beside its cause.
var ErrVersionUnreadable = &helpers.Refusal{Code: "version_unreadable", Msg: "That version can't be read any more.", Status: http.StatusGone}

// versionsBoard is the board whose versions the person (userUID in the
// graph, userUUID) opens: helpers.ErrNotFound when there is none they can
// see, ErrVersionsRefused unless they may edit it.
func versionsBoard(ctx context.Context, boardUUID, userUID, userUUID string) (*dgraphStruct.DgraphBoard, error) {
	board, err := domain.GetBasicDgraphBoardByUUID(ctx, boardUUID, userUID)
	if err != nil {
		return nil, err
	}
	if board == nil || isDeleted(board) {
		return nil, helpers.ErrNotFound
	}
	if !CanEdit(board, userUUID) {
		return nil, ErrVersionsRefused
	}
	return board, nil
}

// boardVersion is version id of board and the state it holds; helpers.ErrNotFound
// when the board has no such version (another board's id included).
func boardVersion(ctx context.Context, boardUUID string, id uuid.UUID) (*snapshotModels.BoardSnapshot, string, error) {
	snap, err := snapshotModels.GetSnapshotByID(ctx, id, boardUUID)
	if err != nil {
		return nil, "", err
	}
	if snap == nil {
		return nil, "", helpers.ErrNotFound
	}
	state, err := snapshotState(ctx, snap)
	return snap, state, err
}

// BoardVersionScene is one version's drawing as a preview draws it: the
// elements that show, in Excalidraw's stacking order, and the pictures they
// name ({ id, objectUuid, mimeType }, read through the board's file route).
type BoardVersionScene struct {
	ID        string           `json:"id"`
	CreatedAt time.Time        `json:"created_at"`
	Elements  []scene.Element  `json:"elements"`
	Files     []map[string]any `json:"files"`
}

// PreviewBoardSnapshot is one of a board's versions as it was drawn, for a
// look before it is restored. It changes nothing.
func PreviewBoardSnapshot(ctx context.Context, boardUUID string, snapshotID uuid.UUID, userUID, userUUID string) (*BoardVersionScene, error) {
	if _, err := versionsBoard(ctx, boardUUID, userUID, userUUID); err != nil {
		return nil, err
	}
	snap, state, err := boardVersion(ctx, boardUUID, snapshotID)
	if err != nil {
		return nil, err
	}
	roots, err := scene.StateRoots(state)
	if err != nil {
		return nil, fmt.Errorf("%w: reading version %s: %w", ErrVersionUnreadable, snap.ID, err)
	}
	return &BoardVersionScene{ID: snap.ID.String(), CreatedAt: snap.CreatedAt, Elements: shownElements(roots, nil), Files: rootValues(roots["files"])}, nil
}

// CopyBoardSnapshot restores a version of a board into a copy: a new board,
// private to the person by, named "<board> (version of <date>)", with the
// board's label (put on before anything is drawn on it, as every copy's is)
// and the version's drawing (versionCopy). The board itself is left as it is.
// Its pictures are the copy's too: each stored file it shows gets a row of
// the copy's own on the same stored object, as a doc's copy does, since a
// file is reached through its place. Answers the copy's id.
func CopyBoardSnapshot(ctx context.Context, boardUUID string, snapshotID uuid.UUID, by *dgraphStruct.DgraphUser) (string, error) {
	board, err := versionsBoard(ctx, boardUUID, by.Uid, by.Uuid)
	if err != nil {
		return "", err
	}
	snap, state, err := boardVersion(ctx, boardUUID, snapshotID)
	if err != nil {
		return "", err
	}
	copyID := uuid.New()
	files, err := copyVersionFiles(ctx, state, boardUUID, copyID.String(), by.Uuid)
	if err != nil {
		return "", err
	}
	drawn, live, err := versionCopy(uint32(scene.Seed(copyID.String())), state, files)
	if err != nil {
		return "", fmt.Errorf("copying version %s: %w", snap.ID, err)
	}
	who := labelBusiness.WhoOf(ctx, by.Uid, by.Uuid, false, "")
	if err := labelBusiness.Inherit(ctx, who, KindBoard, map[string]string{boardUUID: copyID.String()}); err != nil {
		return "", err
	}
	title := fmt.Sprintf("%s (version of %s)", board.Title, snap.CreatedAt.UTC().Format("2 Jan 2006"))
	if _, err := CreateBoard(ctx, by, &adapter.InputCreateBoard{BoardTitle: title, BoardPrivate: true, BoardUUID: copyID.String()}); err != nil {
		return "", err
	}
	if err := UpdateBoardFromCollab(ctx, &adapter.InputBoardCollabUpdate{
		BoardUuid: copyID.String(), State: drawn, Snippet: fmt.Sprintf("%d elements", live), Contributors: []string{by.Uuid},
	}); err != nil {
		return "", err
	}
	return copyID.String(), nil
}

// copyVersionFiles gives the copy a row of its own for each stored file of
// the board's that the version shows, on the same stored object, made by
// by: what each picture's objectUuid becomes in the copy. A picture the
// board no longer keeps is left as it was (it shows as missing, as on the
// board).
func copyVersionFiles(ctx context.Context, state, boardUUID, copyUUID, by string) (map[string]string, error) {
	roots, err := scene.StateRoots(state)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrVersionUnreadable, err)
	}
	var ids []string
	for _, f := range rootValues(roots["files"]) {
		if id, _ := f["objectUuid"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	stored, err := attachmentBusiness.StoredFilesOfPlace(ctx, ids, postgresStruct.ATTACHMENT_SRC_BOARD, boardUUID)
	if err != nil {
		return nil, err
	}
	maker, err := uuid.Parse(by)
	if err != nil {
		return nil, err
	}
	moved := make(map[string]string, len(stored))
	rows := make(map[uuid.UUID]string, len(stored))
	for id, att := range stored {
		to := uuid.New()
		rows[to] = att.ObjKey
		moved[id] = to.String()
	}
	if err := attachmentDomain.CreateAttachmentsOfPlace(ctx, rows, maker, postgresStruct.ATTACHMENT_SRC_BOARD, copyUUID); err != nil {
		return nil, err
	}
	return moved, nil
}

// heldNote is whether an element is a note held in private mode (miro-25):
// its customData names who holds it (web lib/board/privateRecord.ts).
func heldNote(el map[string]any) bool {
	data, _ := el["customData"].(map[string]any)
	_, held := data["privateBy"]
	return held
}

// shownElements is the elements a state shows, in Excalidraw's stacking
// order (fractional index, then id): never a deleted one, nor one in skip,
// nor one bound inside one of them.
func shownElements(roots map[string]map[string]any, skip map[string]bool) []scene.Element {
	out := make([]scene.Element, 0, len(roots["elements"]))
	for id, v := range roots["elements"] {
		el, ok := v.(map[string]any)
		if !ok || el["isDeleted"] == true || skip[id] {
			continue
		}
		if c, _ := el["containerId"].(string); c != "" && skip[c] {
			continue
		}
		out = append(out, el)
	}
	sort.Slice(out, func(i, j int) bool { return scene.StackedBefore(out[i], out[j]) })
	return out
}

// rootValues is a root map's values that are objects, in key order.
func rootValues(root map[string]any) []map[string]any {
	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if v, ok := root[k].(map[string]any); ok {
			out = append(out, v)
		}
	}
	return out
}

// versionCopy is a version's drawing as a board of its own, written as
// client: the elements it shows, its pictures (each objectUuid as files
// moves it), its look (boardMeta) and the makers of the notes it keeps.
// Never its comments, votes, guests' record, protection or facilitation,
// which are the board's, and never a note held in private mode nor what is
// bound inside one: the held words never reach the copy. Pure.
func versionCopy(client uint32, stateB64 string, files map[string]string) (string, int, error) {
	roots, err := scene.StateRoots(stateB64)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrVersionUnreadable, err)
	}
	held := map[string]bool{}
	for id, v := range roots["elements"] {
		if el, ok := v.(map[string]any); ok && heldNote(el) {
			held[id] = true
		}
	}
	elements := shownElements(roots, held)
	kept := make(map[string]bool, len(elements))
	for _, el := range elements {
		kept[fmt.Sprint(el["id"])] = true
	}
	var pictures []scene.File
	for _, f := range rootValues(roots["files"]) {
		id, _ := f["id"].(string)
		obj, _ := f["objectUuid"].(string)
		mime, _ := f["mimeType"].(string)
		if to, ok := files[obj]; ok {
			obj = to
		}
		if id != "" {
			pictures = append(pictures, scene.File{ID: id, ObjectUUID: obj, MimeType: mime})
		}
	}
	var makers []scene.Entry
	for id, v := range roots["noteAuthors"] {
		if kept[id] {
			makers = append(makers, scene.Entry{Key: id, Value: v})
		}
	}
	sort.Slice(makers, func(i, j int) bool { return makers[i].Key < makers[j].Key })
	return scene.State(client, elements, pictures, roots["boardMeta"], scene.Root{Name: "noteAuthors", Entries: makers})
}
