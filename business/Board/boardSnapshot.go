package business

// Board snapshots: a recoverable version history that protects boards against
// accidental mass-deletion of the canvas.
//
// Storage is a hybrid by design (see migration 85): the snapshot INDEX lives in
// Postgres (board_snapshots) while the snapshot BLOB - a gzipped copy of the
// base64 Yjs document - lives in MinIO. This keeps the hot databases lean and
// scales regardless of board size. Retention is bounded two ways so storage
// never grows without limit:
//   - a per-board cap (keep the most recent N, plus the newest of each
//     earlier day), pruned on every write
//   - a global age sweep (drop snapshots older than the retention window)
//
// Snapshots are captured opportunistically on the persist path (no extra
// timers per board): periodically while a board is being edited, and - the key
// protection - the PRIOR state is captured whenever the incoming state shrinks
// sharply (the signature of a select-all-delete or a bad import).

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/business/Access/level"
	domain "github.com/akashc777/OneCamp/domain/Board"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	minioInit "github.com/akashc777/OneCamp/initializers/minioInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	snapshotModels "github.com/akashc777/OneCamp/models/postgres/BoardSnapshot"
	collab "github.com/akashc777/OneCamp/services/collab"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// Tuning. All are conservative defaults; the retention window is env-tunable.
const (
	// Minimum spacing between periodic (interval) snapshots of an active board.
	snapshotMinInterval = 10 * time.Minute
	// Most recent snapshots to keep per board (older ones are pruned).
	snapshotKeepPerBoard = 15
	// Mass-delete heuristic: the incoming state must be below this fraction of
	// the prior state's size, and the prior state must have been at least
	// snapshotMassDeleteMinBytes, to count as a sharp shrink worth preserving.
	snapshotMassDeleteRatio    = 0.4
	snapshotMassDeleteMinBytes = 2048
	// Below this many elements a person sees, a drop isn't a mass deletion
	// (two notes are four: a note and its words).
	snapshotMassDeleteMinElements = 4
	// Default age retention (days); override with BOARD_SNAPSHOT_RETENTION_DAYS.
	// 90 days (miro-35): past the snapshotKeepPerBoard newest, a board keeps
	// the newest version of each earlier day, so the window holds a version
	// of every day the board changed.
	defaultSnapshotRetentionDays = 90
)

// snapshotBucket returns the object-storage bucket for snapshots, reusing the
// shared user-upload bucket (same as board images and import staging).
func snapshotBucket() string {
	return helpers.UserUploadBucket()
}

func snapshotObjectKey(boardUUID string) string {
	return fmt.Sprintf("boardSnapshot/%s/%s.gz", boardUUID, uuid.New().String())
}

// boardSave is what the mass-deletion check reads of a save: the state's
// size, and how many elements its snippet says it holds (counted false when
// it says nothing readable).
type boardSave struct {
	bytes    int
	elements int
	counted  bool
}

// saveOf reads a save for the mass-deletion check. Pure.
func saveOf(state, snippet string) boardSave {
	n, ok := elementCount(snippet)
	return boardSave{bytes: len(state), elements: n, counted: ok}
}

// massDeletion reports whether going from prev to next is a sharp shrink, so
// prev is worth keeping as a version to restore. Pure.
//
// What a person sees decides it: the elements a snippet counts (the
// collaboration service counts the ones not deleted). A deletion only marks
// elements deleted, so an undo or a select-all delete barely moves the
// state's size; and when the service prunes deleted elements ten minutes
// later, the size drops with nothing more deleted, and the board before it
// was already empty (W-0b). The size still decides on its own for a save
// that has no count (one saved before counts were kept).
func massDeletion(prev, next boardSave) bool {
	if prev.counted && next.counted {
		return prev.elements >= snapshotMassDeleteMinElements && float64(next.elements) < float64(prev.elements)*snapshotMassDeleteRatio
	}
	return prev.bytes >= snapshotMassDeleteMinBytes && float64(next.bytes) < float64(prev.bytes)*snapshotMassDeleteRatio
}

// parseElementCount extracts the leading integer from a collab snippet such as
// "42 elements". Returns 0 when not parseable.
func parseElementCount(snippet string) int {
	n, _ := elementCount(snippet)
	return n
}

// elementCount is a collab snippet's count ("42 elements"), and whether it
// had one. Pure.
func elementCount(snippet string) (int, bool) {
	fields := strings.Fields(strings.TrimSpace(snippet))
	if len(fields) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(fields[0])
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	// Cap the decompressed size defensively (states are bounded by the board
	// element cap; 64 MB is far above any legitimate board).
	return io.ReadAll(io.LimitReader(zr, 64<<20))
}

func putSnapshotObject(ctx context.Context, key string, body []byte) error {
	_, err := minioInit.MinioClient.PutObject(ctx, snapshotBucket(), key,
		bytes.NewReader(body), int64(len(body)),
		minio.PutObjectOptions{ContentType: "application/gzip"})
	return err
}

func getSnapshotObject(ctx context.Context, key string) ([]byte, error) {
	obj, err := minioInit.MinioClient.GetObject(ctx, snapshotBucket(), key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	return io.ReadAll(io.LimitReader(obj, 64<<20))
}

func removeSnapshotObject(ctx context.Context, key string) {
	if key == "" {
		return
	}
	_ = minioInit.MinioClient.RemoveObject(ctx, snapshotBucket(), key, minio.RemoveObjectOptions{})
}

// removeSnapshotObjects is removeSnapshotObject for many keys (a purge's
// snapshots and live drawings), in one multi-delete of object storage. A key
// already gone is no error; one that can't be removed is logged and left, as
// removeSnapshotObject leaves it.
func removeSnapshotObjects(ctx context.Context, keys []string) {
	if len(keys) == 0 || minioInit.MinioClient == nil {
		return
	}
	objects := make(chan minio.ObjectInfo, len(keys))
	for _, k := range keys {
		if k != "" {
			objects <- minio.ObjectInfo{Key: k}
		}
	}
	close(objects)
	for res := range minioInit.MinioClient.RemoveObjects(ctx, snapshotBucket(), objects, minio.RemoveObjectsOptions{}) {
		if res.Err != nil {
			helpers.LogErrorWithContext(ctx, "business/Board removeSnapshotObjects %s: %v", res.ObjectName, res.Err)
		}
	}
}

// liveStateObjectKey is the stable object-storage key for a board's current
// canvas state. It is overwritten on every save (history lives in snapshots),
// so a board never accumulates live-state objects.
func liveStateObjectKey(boardUUID string) string {
	return fmt.Sprintf("boardState/%s.gz", boardUUID)
}

// putLiveBoardState gzips the base64 canvas state and uploads it to object
// storage, returning the stable key. Keeping the blob in MinIO (not dgraph)
// is what makes large boards production-safe: dgraph holds only the pointer.
func putLiveBoardState(ctx context.Context, boardUUID, stateB64 string) (string, error) {
	gz, err := gzipBytes([]byte(stateB64))
	if err != nil {
		return "", err
	}
	key := liveStateObjectKey(boardUUID)
	if err := putSnapshotObject(ctx, key, gz); err != nil {
		return "", err
	}
	return key, nil
}

// resolveBoardState fills b.State from object storage when the board stores its
// canvas via the pointer (board_state_key). Legacy boards keep their inline
// board_state and are left untouched, so reads work during and after migration.
func resolveBoardState(ctx context.Context, b *dgraphStruct.DgraphBoard) {
	if b == nil {
		return
	}
	// Inline board_state, when present, is always the freshest: a successful
	// object-storage save purges it, so a non-empty inline value means either a
	// legacy (un-migrated) board or an object-storage-unavailable fallback write.
	// Only resolve from object storage when there is no inline value.
	if b.State != "" || b.StateKey == "" {
		return
	}
	raw, err := getSnapshotObject(ctx, b.StateKey)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/resolveBoardState fetch failed key=%s err: %+v", b.StateKey, err)
		return
	}
	plain, err := gunzipBytes(raw)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/resolveBoardState gunzip failed key=%s err: %+v", b.StateKey, err)
		return
	}
	b.State = string(plain)
}

// boardStateReads is how many boards' state objects resolveBoardStates reads
// at once.
const boardStateReads = 8

// resolveBoardStates is resolveBoardState for several boards: the objects of
// those that keep their state there are read side by side, boardStateReads at
// a time, as object storage has no read of many.
func resolveBoardStates(ctx context.Context, boards []*dgraphStruct.DgraphBoard) {
	var stored []*dgraphStruct.DgraphBoard
	for _, b := range boards {
		if b != nil && b.State == "" && b.StateKey != "" {
			stored = append(stored, b)
		}
	}
	helpers.EachBounded("board.state-reads", stored, boardStateReads, func(b *dgraphStruct.DgraphBoard) { resolveBoardState(ctx, b) })
}

// storeSnapshot gzips and uploads the state blob, records the index row, then
// prunes the board to the per-board cap (removing the orphaned objects).
// contributors is the set of editor uuids attributed to this version.
func storeSnapshot(ctx context.Context, boardUUID, stateB64 string, elementCount int, reason string, contributors []string) error {
	if strings.TrimSpace(stateB64) == "" {
		return nil
	}
	gz, err := gzipBytes([]byte(stateB64))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/storeSnapshot gzip failed err: %+v", err)
		return err
	}

	key := snapshotObjectKey(boardUUID)
	if err := putSnapshotObject(ctx, key, gz); err != nil {
		helpers.LogErrorWithContext(ctx, "business/storeSnapshot upload failed err: %+v", err)
		return err
	}

	if _, err := snapshotModels.CreateSnapshot(ctx, &snapshotModels.BoardSnapshot{
		BoardUUID:        boardUUID,
		ObjectKey:        key,
		ElementCount:     elementCount,
		StateBytes:       len(stateB64),
		Reason:           reason,
		ContributorUUIDs: level.Unique(contributors),
	}); err != nil {
		// Don't leave an orphaned object if the index write failed.
		removeSnapshotObject(context.Background(), key)
		return err
	}

	// Enforce the per-board cap; delete the backing objects of pruned rows.
	if keys, perr := snapshotModels.PruneBoardSnapshots(ctx, boardUUID, snapshotKeepPerBoard); perr == nil {
		for _, k := range keys {
			removeSnapshotObject(context.Background(), k)
		}
	}
	return nil
}

// MaybeSnapshotBoard decides whether to capture a snapshot for a persist event
// and does so. Intended to be called in a goroutine off the persist path.
//
//   - If the incoming state shrank sharply versus the prior state, the PRIOR
//     state is snapshotted (mass-delete protection) and we stop - there is no
//     value in also snapshotting the tiny new state.
//   - Otherwise, the current state is snapshotted at most once per interval.
func MaybeSnapshotBoard(ctx context.Context, boardUUID, oldState, oldSnippet, newState, newSnippet string, contributors []string) {
	defer func() {
		if r := recover(); r != nil {
			helpers.LogErrorWithContext(ctx, "business/MaybeSnapshotBoard recovered from panic: %v", r)
		}
	}()

	newBytes := len(newState)

	if massDeletion(saveOf(oldState, oldSnippet), saveOf(newState, newSnippet)) {
		if err := storeSnapshot(ctx, boardUUID, oldState, parseElementCount(oldSnippet), snapshotModels.ReasonMassDelete, contributors); err != nil {
			helpers.LogErrorWithContext(ctx, "business/MaybeSnapshotBoard mass-delete snapshot failed err: %+v", err)
		}
		return
	}

	if newBytes == 0 {
		return
	}

	latest, err := snapshotModels.GetLatestSnapshot(ctx, boardUUID)
	if err != nil {
		return
	}
	if latest == nil || time.Since(latest.CreatedAt) >= snapshotMinInterval {
		if err := storeSnapshot(ctx, boardUUID, newState, parseElementCount(newSnippet), snapshotModels.ReasonInterval, contributors); err != nil {
			helpers.LogErrorWithContext(ctx, "business/MaybeSnapshotBoard interval snapshot failed err: %+v", err)
		}
	}
}

// SnapshotContributor is a resolved editor shown in the version-history UI.
type SnapshotContributor = userDomain.UserDisplay

// BoardSnapshotView is the version-history row returned to the client: snapshot
// metadata plus its resolved contributors (avatars/names).
type BoardSnapshotView struct {
	ID           string                `json:"id"`
	ElementCount int                   `json:"element_count"`
	StateBytes   int                   `json:"state_bytes"`
	Reason       string                `json:"reason"`
	CreatedAt    time.Time             `json:"created_at"`
	Contributors []SnapshotContributor `json:"contributors"`
}

// SnapshotListPage is how many versions one page of a board's history lists:
// every version the board keeps (its snapshotKeepPerBoard newest, the newest
// of each earlier day of the retention window, the guests' spare), 106 at the
// default 90 days, so the whole history is one page. A window longer than
// the model's page (BOARD_SNAPSHOT_RETENTION_DAYS above 184) goes on by
// before.
func SnapshotListPage() int {
	return min(snapshotKeepPerBoard+snapshotRetentionDays()+1, snapshotModels.MaxListPage)
}

// ListBoardSnapshots returns a page of a board's version history for the UI
// (SnapshotListPage of them, older than before when it is set), with each
// snapshot's contributors resolved to name/avatar. Its owner, co-owners and
// editors only (versionsBoard, the gate every version route shares).
func ListBoardSnapshots(ctx context.Context, boardUUID string, before time.Time, userUID, userUUID string) ([]*BoardSnapshotView, error) {
	if _, err := versionsBoard(ctx, boardUUID, userUID, userUUID); err != nil {
		return nil, err
	}

	rows, err := snapshotModels.ListSnapshots(ctx, boardUUID, before, SnapshotListPage())
	if err != nil {
		return nil, err
	}

	// Resolve every distinct contributor in ONE batch query (no N+1 loop).
	uuidSet := make(map[string]struct{})
	for _, r := range rows {
		for _, u := range r.ContributorUUIDs {
			if u != "" {
				uuidSet[u] = struct{}{}
			}
		}
	}
	allUUIDs := make([]string, 0, len(uuidSet))
	for u := range uuidSet {
		allUUIDs = append(allUUIDs, u)
	}
	resolved, err := userDomain.ResolveUserDisplays(ctx, allUUIDs)
	if err != nil {
		// Degrade gracefully: still return snapshots, just without names.
		resolved = map[string]userDomain.UserDisplay{}
	}

	views := make([]*BoardSnapshotView, 0, len(rows))
	for _, r := range rows {
		contributors := make([]SnapshotContributor, 0, len(r.ContributorUUIDs))
		for _, uuidStr := range r.ContributorUUIDs {
			if c, ok := resolved[uuidStr]; ok {
				contributors = append(contributors, c)
			}
		}
		views = append(views, &BoardSnapshotView{
			ID:           r.ID.String(),
			ElementCount: r.ElementCount,
			StateBytes:   r.StateBytes,
			Reason:       r.Reason,
			CreatedAt:    r.CreatedAt,
			Contributors: contributors,
		})
	}
	return views, nil
}

// RestoreBoardSnapshot rewrites the board's persisted state to a chosen
// snapshot. The current state is first captured as a 'manual' snapshot so the
// restore is itself reversible. Requires edit access or ownership; one that
// lifts or brings back protection on its objects, its owner or a workspace
// admin (ErrCannotProtect, recorded as refused).
//
// Note: the restored state takes effect when the board is next opened with no
// active collaborators connected (the live Yjs document, if loaded, keeps its
// in-memory state until all clients disconnect). The controller surfaces this
// to the user.
func RestoreBoardSnapshot(ctx context.Context, boardUUID string, snapshotID uuid.UUID, userUID string, userUUID string) error {
	board, err := versionsBoard(ctx, boardUUID, userUID, userUUID)
	if err != nil {
		return err
	}
	snap, stateB64, err := boardVersion(ctx, boardUUID, snapshotID)
	if err != nil {
		return err
	}

	// The board as it is now, from the business read so the current canvas is
	// resolved from object storage when applicable. What the restore does to
	// its protected objects (miro-44) is read from it and from the version: a
	// restore that lifts or brings back protection is the owner's or an
	// admin's, recorded (restoreRecorded). Neither read is guessed past: a
	// canvas that couldn't be fetched refuses the restore (restoreProtectionOver).
	cur, cerr := GetSystemBoardByUUID(ctx, boardUUID)
	if cerr != nil {
		helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot current read failed err: %+v", cerr)
		return errors.New("could not restore the board")
	}
	lifted, again, perr := restoreProtectionOver(cur, stateB64)
	if perr != nil {
		helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot protection read failed err: %+v", perr)
		return errors.New("could not restore the board")
	}
	return restoreRecorded(ctx, board, userUUID, lifted, again, func() error {
		return persistRestore(ctx, boardUUID, cur, snap, stateB64, userUUID)
	})
}

// persistRestore writes a version's state as the board's, once the board as
// it was (cur) is kept as a 'manual' snapshot so the restore can be undone.
func persistRestore(ctx context.Context, boardUUID string, cur *dgraphStruct.DgraphBoard, snap *snapshotModels.BoardSnapshot, stateB64, userUUID string) error {
	// Capture the current (pre-restore) state so the restore can be undone.
	// Attribute it to the user performing the restore.
	if cur != nil && cur.State != "" {
		if serr := storeSnapshot(ctx, boardUUID, cur.State, parseElementCount(cur.Snippet), snapshotModels.ReasonManual, []string{userUUID}); serr != nil {
			helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot pre-restore snapshot failed err: %+v", serr)
		}
	}

	now := time.Now()
	snippet := fmt.Sprintf("%d elements", snap.ElementCount)
	// Persist the restored canvas the same way as a live save: blob to object
	// storage, pointer in dgraph. Fall back to an inline write only if object
	// storage is unavailable (inline always wins on read, so this stays correct).
	if key, uerr := putLiveBoardState(ctx, boardUUID, stateB64); uerr == nil {
		if serr := domain.SetBoardStateRef(ctx, boardUUID, key, snippet); serr != nil {
			helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot persist ref failed err: %+v", serr)
			return errors.New("could not restore the board")
		}
	} else {
		helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot object-storage write failed, falling back to inline err: %+v", uerr)
		restored := &dgraphStruct.DgraphBoard{
			Uid:       "uid(board)",
			Uuid:      boardUUID,
			State:     stateB64,
			Snippet:   snippet,
			UpdatedAt: &now,
		}
		if _, err := domain.CreateOrUpdateDgraphBoard(ctx, restored); err != nil {
			helpers.LogErrorWithContext(ctx, "business/RestoreBoardSnapshot persist failed err: %+v", err)
			return errors.New("could not restore the board")
		}
	}
	boardTexts.Ask(boardUUID, stateB64)
	return nil
}

// snapshotState is a version's board state (base64), from object storage.
// A blob that is gone, corrupt or empty is ErrVersionUnreadable; object
// storage failing otherwise is not (it may answer on a retry).
func snapshotState(ctx context.Context, snap *snapshotModels.BoardSnapshot) (string, error) {
	gz, err := getSnapshotObject(ctx, snap.ObjectKey)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Board snapshotState fetch blob failed err: %+v", err)
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return "", fmt.Errorf("%w: its blob is gone: %w", ErrVersionUnreadable, err)
		}
		return "", fmt.Errorf("could not load the snapshot: %w", err)
	}
	stateBytes, err := gunzipBytes(gz)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Board snapshotState decompress failed err: %+v", err)
		return "", fmt.Errorf("%w: the snapshot is corrupted: %w", ErrVersionUnreadable, err)
	}
	stateB64 := string(stateBytes)
	if strings.TrimSpace(stateB64) == "" {
		return "", fmt.Errorf("%w: the snapshot is empty", ErrVersionUnreadable)
	}
	return stateB64, nil
}

// ErrNoGuestsVersion is a board with no version kept from before a call's
// guests drew on it.
var ErrNoGuestsVersion = errors.New("no version from before guests drew")

// KeepForGuests stores a board as it was before a call's guests could draw
// on it (calls package B): a version with the reason 'guests', which "Undo
// guests' drawing" goes back to, and which the board's history shows.
func KeepForGuests(ctx context.Context, boardUUID string, v collab.BoardVersion) error {
	return storeSnapshot(ctx, boardUUID, v.State, v.Elements, snapshotModels.ReasonGuests, nil)
}

// GuestsVersion answers the state of the version KeepForGuests last kept of a
// board; ErrNoGuestsVersion when there is none.
func GuestsVersion(ctx context.Context, boardUUID string) (string, error) {
	snap, err := snapshotModels.GetLatestSnapshot(ctx, boardUUID, snapshotModels.ReasonGuests)
	if err != nil {
		return "", err
	}
	if snap == nil {
		return "", ErrNoGuestsVersion
	}
	return snapshotState(ctx, snap)
}

// snapshotRetentionDays resolves the age retention window from the environment.
func snapshotRetentionDays() int {
	if v := os.Getenv("BOARD_SNAPSHOT_RETENTION_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultSnapshotRetentionDays
}

// StartBoardSnapshotCleanupLoop runs daily and deletes snapshots past the age
// retention window (both the MinIO object and the index row), bounded per tick
// so a backlog can't hammer object storage. Wire from the router alongside the
// other background loops.
func StartBoardSnapshotCleanupLoop() {
	helpers.GoSafeLoop("business/Board/boardSnapshot:StartBoardSnapshotCleanupLoop", func() {
		// Stagger the first run so it doesn't line up with other startup loops.
		time.Sleep(20 * time.Minute)
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			runBoardSnapshotCleanupTick()
			<-t.C
		}
	})
}

func runBoardSnapshotCleanupTick() {
	ctx := context.Background()
	defer func() {
		if r := recover(); r != nil {
			helpers.LogErrorWithContext(ctx, "business/board snapshot cleanup recovered from panic: %v", r)
		}
	}()

	cutoff := time.Now().AddDate(0, 0, -snapshotRetentionDays())
	expired, err := snapshotModels.ListExpiredSnapshots(ctx, cutoff, 200)
	if err != nil || len(expired) == 0 {
		return
	}

	ids := make([]uuid.UUID, 0, len(expired))
	for _, e := range expired {
		removeSnapshotObject(ctx, e.ObjectKey)
		ids = append(ids, e.ID)
	}
	if err := snapshotModels.DeleteByIDs(ctx, ids); err != nil {
		helpers.LogErrorWithContext(ctx, "business/board snapshot cleanup delete rows failed err: %+v", err)
	}
}
