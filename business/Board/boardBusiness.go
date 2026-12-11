package business

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Board"
	"github.com/akashc777/OneCamp/business/Access/level"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	resourceViewBusiness "github.com/akashc777/OneCamp/business/ResourceView"
	domain "github.com/akashc777/OneCamp/domain/Board"
	commentDomain "github.com/akashc777/OneCamp/domain/Comment"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphActivityModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	openSearchBoardModels "github.com/akashc777/OneCamp/models/openSearch/Board"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/services/collab"
	"github.com/google/uuid"
)

// boardCommentNamespace seeds the deterministic UUID derived from a board's id
// and a Yjs comment id, so the server-side mirror of a board comment keeps a
// stable primary key across create/update/delete (the canvas comment id is not
// itself a UUID).
var boardCommentNamespace = uuid.MustParse("b0a4d1e2-0000-4000-8000-000000000001")

// boardCommentUUID maps a (board, Yjs comment id) pair to a stable UUID used as
// the mirror's id in Postgres, Dgraph, OpenSearch and the embedding index.
func boardCommentUUID(boardUUID, commentID string) uuid.UUID {
	return uuid.NewSHA1(boardCommentNamespace, []byte(boardUUID+":"+commentID))
}

// CreateBoard creates a board owned by createdByUser, who is also added as an
// editor (so the creator has edit access), and shared to edit with editors:
// people the caller read on the server (a call's conversation), never a list
// a client sent. Mirrors business/Doc.CreateDoc but without OpenSearch/AI-embed
// (boards are not text-indexed in v1).
func CreateBoard(ctx context.Context, createdByUser *dgraphStruct.DgraphUser, input *adapter.InputCreateBoard, editors ...*dgraphStruct.DgraphUser) (dgraphBoard *dgraphStruct.DgraphBoard, err error) {
	newBoardUUID := uuid.New()
	if input.BoardUUID != "" {
		id, perr := uuid.Parse(input.BoardUUID)
		if perr != nil {
			return nil, perr
		}
		newBoardUUID = id
	}
	currentTime := time.Now()
	zeroUnixTime := time.Time{}

	boolFalse := false
	isPrivate := boolFalse
	if input.BoardPrivate {
		isPrivate = true
	}

	title := input.BoardTitle
	if title == "" {
		title = "Untitled board"
	}

	editing := []*dgraphStruct.DgraphUser{{Uid: createdByUser.Uid}}
	editingUUIDs := []string{createdByUser.Uuid}
	for _, e := range editors {
		editing = append(editing, &dgraphStruct.DgraphUser{Uid: e.Uid})
		editingUUIDs = append(editingUUIDs, e.Uuid)
	}

	dgraphBoard = &dgraphStruct.DgraphBoard{
		DType: []string{"Board"},
		Uuid:  newBoardUUID.String(),
		Title: title,
		CreatedBy: &dgraphStruct.DgraphUser{
			Uid: createdByUser.Uid,
		},
		IsPrivate:   &isPrivate,
		EditingUser: editing,
		CreatedAt:   &currentTime,
		UpdatedAt:   &currentTime,
		DeletedAt:   &zeroUnixTime,
	}

	_, err = domain.CreateOrUpdateDgraphBoard(ctx, dgraphBoard)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateBoard Failed to create board in dgraph err: %+v", err)
		return
	}

	// Index in OpenSearch for global search (async, best-effort), with the
	// same editors.
	helpers.GoSafeNamed("openSearchBoardModels.CreateBoardInOpenSearch", func() {
		openSearchBoardModels.CreateBoardInOpenSearch(context.Background(), &openSearchStruct.OpenSearchBoard{
			Uuid:                   newBoardUUID.String(),
			BoardTitle:             title,
			BoardCreatedByUserUuid: createdByUser.Uuid,
			BoardCreatedByFullName: createdByUser.DisplayName(),
			BoardCreatedByProfile:  createdByUser.ProfileKey,
			BoardPrivate:           isPrivate,
			BoardEditingUsers:      editingUUIDs,
			BoardCreatedAt:         currentTime.Unix(),
			BoardUpdatedAt:         currentTime.Unix(),
		})
	})

	return
}

// GetBoardByBoardUUID returns the board with the caller's access for opening it.
func GetBoardByBoardUUID(ctx context.Context, boardUUID string, userDgraphUID string) (dgraphBoard *dgraphStruct.DgraphBoard, err error) {
	dgraphBoard, err = domain.GetDgraphBoardByUUID(ctx, boardUUID, userDgraphUID)
	helpers.LogReadFailure(ctx, err, "business/GetBoardByBoardUUID failed to get board in dgraph")
	return
}

// GetBasicBoardByUUID returns minimal access/ownership info for authorization.
func GetBasicBoardByUUID(ctx context.Context, boardUUID string, userDgraphUID string) (dgraphBoard *dgraphStruct.DgraphBoard, err error) {
	return domain.GetBasicDgraphBoardByUUID(ctx, boardUUID, userDgraphUID)
}

// GetSystemBoardByUUID returns board state for the collaboration service. The
// canvas blob is resolved from object storage (board_state_key) when present,
// falling back to the legacy inline board_state for un-migrated boards.
func GetSystemBoardByUUID(ctx context.Context, boardUUID string) (dgraphBoard *dgraphStruct.DgraphBoard, err error) {
	dgraphBoard, err = domain.GetSystemBoardByUUID(ctx, boardUUID)
	if err != nil {
		return
	}
	resolveBoardState(ctx, dgraphBoard)
	return
}

// UpdateBoard updates board metadata (title / privacy). Bumps board_updated_at.
func UpdateBoard(ctx context.Context, input *adapter.InputUpdateBoard) (err error) {
	dgraphBoard := &dgraphStruct.DgraphBoard{
		Uid:  "uid(board)",
		Uuid: input.BoardId,
	}
	if input.Title != nil {
		dgraphBoard.Title = *input.Title
	}
	if input.IsPrivate != nil {
		dgraphBoard.IsPrivate = input.IsPrivate
	}
	if input.ThumbnailKey != nil {
		dgraphBoard.ThumbnailKey = *input.ThumbnailKey
	}
	// The editors-may-share switch (miro-32): the route let only its owner
	// or a co-owner turn it (SettingsRefusal).
	if input.EditorsShare != nil {
		dgraphBoard.EditorsShare = input.EditorsShare
	}
	// Bump updated_at only for real edits, not for periodic thumbnail refreshes
	// (which would otherwise constantly reorder the recents list).
	if input.Title != nil || input.IsPrivate != nil {
		currentTime := time.Now()
		dgraphBoard.UpdatedAt = &currentTime
	}

	_, err = domain.CreateOrUpdateDgraphBoard(ctx, dgraphBoard)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateBoard Failed to update board in dgraph err: %+v", err)
		return
	}
	// Made private, it is closed to everyone it isn't shared with: every live
	// socket on it is authorised afresh (I10).
	if input.IsPrivate != nil && *input.IsPrivate {
		collab.ReauthBoardLater(input.BoardId, nil)
	}

	// Keep the search index's title and edit time in sync.
	if input.Title != nil || input.IsPrivate != nil {
		fields := map[string]interface{}{"updated_date": time.Now().Unix()}
		if input.Title != nil {
			fields["board_title"] = *input.Title
		}
		go openSearchBoardModels.UpdateBoardFieldsInOpenSearch(context.Background(), input.BoardId, fields)
	}
	// A change of privacy is a change of who may read the board: its search
	// entry, its AI entries and its comments' entries are written from the
	// graph, as for any change of sharing (writeBoardSearchNow). Made private,
	// search stops granting it before this returns; made public, search and
	// the AI grant it once the background write lands.
	switch {
	case input.IsPrivate != nil && *input.IsPrivate:
		SettleBoardSearch(ctx, input.BoardId)
	case input.IsPrivate != nil:
		syncBoardSearchLater(input.BoardId)
	}
	return
}

// UpdateBoardFromCollab persists the serialized Yjs board state + snippet from
// the collaboration service, bumping board_updated_at. Idempotent upsert.
func UpdateBoardFromCollab(ctx context.Context, input *adapter.InputBoardCollabUpdate) (err error) {
	newBytes := len(input.State)
	next := saveOf(input.State, input.Snippet)

	// Only read the (potentially large) prior state when a mass-deletion is
	// plausible. The previous size and count are cached cheaply in Redis, so a
	// normal edit skips the full-state read entirely. On a cache miss (first
	// save, expiry, or Redis unavailable) we fall back to reading it so
	// detection is never silently lost.
	needOld := true
	if cached, ok := resourceViewBusiness.CachedStateSize(ctx, resourceViewBusiness.ResourceBoard, input.BoardUuid); ok {
		prev := boardSave{bytes: cached}
		if n, counted := resourceViewBusiness.CachedStateSize(ctx, resourceViewBusiness.ResourceBoardElements, input.BoardUuid); counted {
			prev.elements, prev.counted = n, true
		}
		needOld = massDeletion(prev, next)
	}

	var oldState, oldSnippet string
	if needOld {
		if prev, perr := GetSystemBoardByUUID(ctx, input.BoardUuid); perr == nil && prev != nil {
			oldState = prev.State
			oldSnippet = prev.Snippet
		}
	}

	// Persist the canvas blob to object storage (MinIO) and keep only a pointer
	// in dgraph, so a board's growing Yjs state never bloats the graph DB or
	// trips gRPC message limits. Fall back to an inline write if object storage
	// is unavailable, so a save is never lost.
	if key, uerr := putLiveBoardState(ctx, input.BoardUuid, input.State); uerr == nil {
		if err = domain.SetBoardStateRef(ctx, input.BoardUuid, key, input.Snippet); err != nil {
			helpers.LogErrorWithContext(ctx, "business/UpdateBoardFromCollab Failed to persist board state ref err: %+v", err)
			return
		}
	} else {
		helpers.LogErrorWithContext(ctx, "business/UpdateBoardFromCollab object-storage write failed, falling back to inline err: %+v", uerr)
		currentTime := time.Now()
		dgraphBoard := &dgraphStruct.DgraphBoard{
			Uid:       "uid(board)",
			Uuid:      input.BoardUuid,
			State:     input.State,
			Snippet:   input.Snippet,
			UpdatedAt: &currentTime,
		}
		if _, err = domain.CreateOrUpdateDgraphBoard(ctx, dgraphBoard); err != nil {
			helpers.LogErrorWithContext(ctx, "business/UpdateBoardFromCollab Failed to persist board state err: %+v", err)
			return
		}
	}

	// Cache the new size and count for the next save's cheap shrink check.
	resourceViewBusiness.SetCachedStateSize(ctx, resourceViewBusiness.ResourceBoard, input.BoardUuid, newBytes)
	if next.counted {
		resourceViewBusiness.SetCachedStateSize(ctx, resourceViewBusiness.ResourceBoardElements, input.BoardUuid, next.elements)
	}

	// What the board says, for search and the AI, after a short wait.
	boardTexts.Ask(input.BoardUuid, input.State)

	// Evaluate/capture a snapshot off the persist path (version history +
	// mass-delete recovery). Never blocks or fails the persist.
	helpers.GoSafeNamed("MaybeSnapshotBoard", func() {
		MaybeSnapshotBoard(context.Background(), input.BoardUuid, oldState, oldSnippet, input.State, input.Snippet, input.Contributors)
	})
	return
}

// DeleteBoard soft-deletes a board (sets board_deleted_at).
func DeleteBoard(ctx context.Context, boardUUID string) (err error) {
	return deleteBoard(ctx, boardUUID, false)
}

// DiscardBoard deletes a board the app made and takes away again, one that
// was never anyone's to keep (an import's board it couldn't record, a demo
// seed's spare): deleted as DeleteBoard deletes a board, softly, and marked
// scratch, so Deleted boards never lists it and no restore brings it back.
func DiscardBoard(ctx context.Context, boardUUID string) error {
	return deleteBoard(ctx, boardUUID, true)
}

func deleteBoard(ctx context.Context, boardUUID string, scratch bool) (err error) {
	currentTime := time.Now()
	dgraphBoard := &dgraphStruct.DgraphBoard{
		DType:     []string{"Board"},
		Uid:       "uid(board)",
		Uuid:      boardUUID,
		DeletedAt: &currentTime,
	}
	if scratch {
		dgraphBoard.Scratch = &scratch
	}

	_, err = domain.CreateOrUpdateDgraphBoard(ctx, dgraphBoard)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/DeleteBoard Failed to delete board in dgraph err: %+v", err)
		return
	}
	// Deleted, it opens to nobody: every live socket on it is closed, and the
	// reconnect is refused (CanRead reads the deletion).
	collab.ReauthBoardLater(boardUUID, nil)
	// The board's entry and its comments' are marked deleted, and search sees
	// it, before the delete answers (docs C2-1); the Dgraph comments drop from
	// activity via the board_deleted_at filter on the comment_board edge.
	settleBoardDelete(ctx, boardUUID, currentTime.Unix())
	helpers.GoSafeNamed("globalSearchDomain.SyncCascadingDeletionInOpenSearch", func() {
		globalSearchDomain.SyncCascadingDeletionInOpenSearch(
			[]string{"board_uuid"},
			boardUUID,
			currentTime.Unix(),
			[]string{"ai_embeddings"},
			"cascade",
		)
	})
	return
}

// UpdateBoardPermissions adds/removes collaborators, as the person (graph
// uid and uuid) may (roleChangeRefusal, miro-32): the owner any role; a
// co-owner the roles below co-owner; an editor, while the switch is on, adds
// people only; then the board share guard (grantRefusal). A refusal is a Refusal.
// Enforces a single role per user (adding to one role removes them from the
// others); a co-owner is an editor too, so making one adds the edit role and
// taking edit takes co-owner. Its ends (input.Until, claude-boards-08) are
// set by whoever may set that person's role (endsAsRoles) as EndRefusal
// allows, stored once the roles are written (setEnds).
func UpdateBoardPermissions(ctx context.Context, input adapter.InputUpdateBoardPermissions, userUID, userUUID string) (err error) {
	checkBoard, err := domain.GetBasicDgraphBoardByUUID(ctx, input.BoardId, userUID)
	if err != nil {
		return err
	}
	if checkBoard == nil {
		return errors.New("board not found")
	}
	// Someone who may change no roles is refused before the change is read:
	// an end (until{}) on the owner, on someone on the board and on someone
	// not on it would each answer in its own words, and tell a private
	// board's people apart to someone who may not read its sharing.
	if !mayChangeRoles(checkBoard, userUUID) {
		return ErrNotManager
	}
	// Who held which role before it: what the change is judged against, and,
	// so that a change taking anyone's role away, or lowering it, is made only
	// once its audit row is written (no record, no action), what it records.
	held, err := domain.GetBoardPermissions(ctx, input.BoardId)
	if err != nil {
		return err
	}
	holders := holdersOf(held)
	asked, err := endsAsRoles(checkBoard, input, holders)
	if err != nil {
		return err
	}
	if err := roleChangeRefusal(checkBoard, userUUID, holders, asked); err != nil {
		return err
	}
	if err := grantRefusal(ctx, input); err != nil {
		return err
	}

	input = oneRoleEach(input)
	shifts := shiftsOf(holders, input)
	after := rolesAfter(holders, shifts)
	if err := endsRefusal(checkBoard, userUUID, input.Until, holders, after, time.Now()); err != nil {
		return err
	}
	if namesRoles(input) {
		if err := changeRoles(ctx, auditBusiness.ContextPrincipal(ctx, ""), "board.access.remove",
			"Took away or lowered people's roles on a board", checkBoard, input, shifts); err != nil {
			return err
		}
		// Sync the search index's access lists so shared boards are findable by the
		// right people (and removed users stop seeing them in search).
		// Search stops granting the board to whoever lost it before this returns.
		SettleBoardSearch(ctx, input.BoardId)
	}
	return setEnds(ctx, input, userUUID, after, shifts)
}

// changeRoles writes the (one-role-each) change to who holds which role on
// the board as p, made only once any taking is recorded under action (no
// record, no action); then whoever it gave a place, or a higher one, is told,
// and whoever's place moved is authorised afresh on its live canvas. Who may
// make the change is the caller's to have decided, and settling search
// (SettleBoardSearch) is the caller's too, in its own flow, so every path
// that takes access away is seen to settle (helpers revokeSettlesGuard).
func changeRoles(ctx context.Context, p auditBusiness.Principal, action, summary string, board *dgraphStruct.DgraphBoard,
	input adapter.InputUpdateBoardPermissions, shifts []auditBusiness.AccessShift) error {
	if err := auditBusiness.RecordedTaking(ctx, p, action, summary, "board", input.BoardId, shifts, nil,
		func() error { return domain.UpdateBoardPermissions(ctx, &input) }); err != nil {
		return err
	}
	// Whoever it gave a place, or a higher one, is told now it's made (the
	// admin audit log's "boards"; a taking was recorded before it, above).
	emitBoardShared(ctx, board, shifts)
	// Whoever's place on it moved is authorised afresh on its live canvas:
	// taken off it, refused; made a viewer, read-only; made an editor, editing.
	if moved := level.Unique(slices.Concat(input.RemoveEditors, input.RemoveViewers, input.RemoveCommenters)); len(moved) > 0 {
		collab.ReauthBoardLater(input.BoardId, moved)
	}
	return nil
}

// ErrSharingRefused is someone who may read a board but not see who it is
// shared with: only its owner, co-owners and editors do (CanEdit).
var ErrSharingRefused = &helpers.Refusal{Code: "sharing_refused", Msg: "Only the board's editors can see who it's shared with."}

// GetBoardPermissions returns collaborators for the sharing UI: the board as
// the person (userUID in the graph, userUUID) may read it, ReadableBoard, so
// one they can't open, however they came not to (never on it, their role
// taken or ended), is ErrBoardNotFound like a board that isn't there; then
// ErrSharingRefused unless they may edit it. Any other error is the graph's.
func GetBoardPermissions(ctx context.Context, boardUUID, userUID, userUUID string) (dgraphBoard *dgraphStruct.DgraphBoard, err error) {
	board, err := ReadableBoard(ctx, boardUUID, userUID, userUUID)
	if err != nil {
		return nil, err
	}
	if !CanEdit(board, userUUID) {
		return nil, ErrSharingRefused
	}
	return domain.GetBoardPermissions(ctx, boardUUID)
}

// SearchUsersForBoard finds the people a board can be shared with (the shared
// user search). On the public
// demo its shared visitor (viewerEmail) finds only the demo's own people.
func SearchUsersForBoard(ctx context.Context, userDgraphUUID string, viewerEmail string, searchText string) (usersList []*dgraphStruct.DgraphUser, err error) {
	dgraphUsers, err := userDomain.GetUserListWithSearchText(ctx, userDgraphUUID, searchText)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/SearchUsersForBoard Failed to get users list err: %+v", err)
		return nil, err
	}
	// Members only (principalBusiness.MembersOf): the search finds by name,
	// and a deactivated member or a bot is no one a board can be shared with.
	people, err := principalBusiness.MembersOf(ctx, dgraphUsers)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/SearchUsersForBoard Failed to keep the members err: %+v", err)
		return nil, err
	}
	return userDomain.DemoVisibleUsers(viewerEmail, people), nil
}

// BoardListFilter narrows a board list: domain/Board's, for its callers.
type BoardListFilter = domain.BoardListFilter

// Whose boards a board list keeps (BoardListFilter.Owner).
const (
	BoardsMine   = domain.BoardsMine
	BoardsShared = domain.BoardsShared
)

// GetBoardList returns the boards the user can access (owned or shared), with
// optional title search and pagination, narrowed by filter: with Editable,
// only the boards they may edit (CanEdit); by owner, project or team as
// BoardListFilter says. The caller has checked the viewer is in a project or
// team it filters by.
func GetBoardList(ctx context.Context, userUID string, search string, first int, offset int, filter BoardListFilter) (list *dgraphStruct.DgraphBoardList, err error) {
	if first <= 0 {
		first = 30
	}
	if offset < 0 {
		offset = 0
	}
	list, err = domain.GetDgraphBoardList(ctx, userUID, search, first, offset, filter)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBoardList Failed to get board list err: %+v", err)
		return
	}
	return
}

// CreateBoardCommentMention persists a board-associated Comment (+ inline
// Mention node) when a board canvas comment @mentions users, then publishes
// realtime activity so the mention appears in the mentioned users' activity
// feed and the board owner is notified of the new comment. The canvas comment
// thread itself lives in Yjs; this only mirrors the mention/comment into the
// activity subsystem (like doc comments) for notifications and the feed.
//
// createdByUser is the comment author (full dgraph info).
//
// SyncBoardComment mirrors a board comment (held in Yjs) into the server-side
// stores that power activity, global search, and the permission-scoped AI
// assistant: a Postgres row, a Dgraph Comment (with comment_board edge), an
// OpenSearch comment doc, and an embedding. It is keyed by the stable Yjs
// comment id via a deterministic UUID, so repeated calls (edits / new replies)
// UPSERT the same rows instead of duplicating them. Mentioned users, when any,
// additionally get a Mention node plus a realtime activity notification.
// This is the web's mirror of a comment written on the live canvas, which only
// the board's editors write (CanEdit; ErrMirrorEditorsOnly for anyone else,
// ErrBoardNotFound for whoever can't read it): a commenter's comment is
// mirrored by CommentOnBoard.
func SyncBoardComment(ctx context.Context, createdByUser *dgraphStruct.DgraphUser, createdByPostgresID uuid.UUID, boardUUID string, commentID string, commentText string, mentionedUserUUIDs []string) (err error) {
	board, err := ReadableBoard(ctx, boardUUID, createdByUser.Uid, createdByUser.Uuid)
	if err != nil {
		return err
	}
	if !CanEdit(board, createdByUser.Uuid) {
		return ErrMirrorEditorsOnly
	}
	return syncBoardComment(ctx, board, createdByUser, createdByPostgresID, commentID, commentText, mentionedUserUUIDs)
}

// syncBoardComment is SyncBoardComment's mirror, for one already allowed it.
func syncBoardComment(ctx context.Context, board *dgraphStruct.DgraphBoard, createdByUser *dgraphStruct.DgraphUser, createdByPostgresID uuid.UUID, commentID string, commentText string, mentionedUserUUIDs []string) (err error) {
	boardUUID := board.Uuid
	commentText = strings.TrimSpace(commentText)
	commentID = strings.TrimSpace(commentID)
	if commentID == "" || commentText == "" {
		return errors.New("board_comment_id and comment_text are required")
	}

	// Resolve mentioned users in ONE batch query, skipping self, blanks and
	// duplicates. Preserve the caller's order for the activity notifications.
	seen := make(map[string]bool)
	orderedUUIDs := make([]string, 0, len(mentionedUserUUIDs))
	for _, mentionUUID := range mentionedUserUUIDs {
		if mentionUUID == "" || mentionUUID == createdByUser.Uuid || seen[mentionUUID] {
			continue
		}
		seen[mentionUUID] = true
		orderedUUIDs = append(orderedUUIDs, mentionUUID)
	}

	var mentionUserRefs []*dgraphStruct.DgraphUser
	var resolvedUsers []*dgraphStruct.DgraphUser
	if len(orderedUUIDs) > 0 {
		userMap, mErr := userDomain.GetUserDisplayMapByUUIDs(ctx, orderedUUIDs)
		if mErr != nil {
			helpers.LogErrorWithContext(ctx, "business/SyncBoardComment Failed to resolve mentioned users err: %+v", mErr)
		} else {
			for _, mentionUUID := range orderedUUIDs {
				mentionedUser, ok := userMap[mentionUUID]
				if !ok || mentionedUser == nil || mentionedUser.Uid == "" {
					continue
				}
				resolvedUsers = append(resolvedUsers, mentionedUser)
				mentionUserRefs = append(mentionUserRefs, &dgraphStruct.DgraphUser{
					DType: []string{"User"},
					Uid:   mentionedUser.Uid,
				})
			}
		}
	}

	// Stable mirror id derived from the Yjs comment id, so an edit re-syncs the
	// same rows (upsert) and a delete can target them.
	commentUUIDObj := boardCommentUUID(boardUUID, commentID)
	commentUUID := commentUUIDObj.String()
	currentTime := time.Now()
	zeroUnixTime := time.Time{}

	dgraphComment := &dgraphStruct.DgraphComment{
		DType: []string{"Comment"},
		Uid:   "uid(co)",
		Uuid:  commentUUID,
		Text:  commentText,
		Board: &dgraphStruct.DgraphBoard{
			Uid: "uid(board)",
		},
		CommentBy: &dgraphStruct.DgraphUser{
			Uid: createdByUser.Uid,
		},
		CreatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}
	// Attach the Mention block only when this call carries new mentions, so a
	// plain re-sync (edit / non-mention reply) never spawns duplicate Mention
	// nodes / activity entries.
	if len(mentionUserRefs) > 0 {
		dgraphComment.Mentions = &dgraphStruct.DgraphMentions{
			DType:       []string{"Mention"},
			CreatedAt:   &currentTime,
			Mentions:    mentionUserRefs,
			CommentUuid: commentUUID,
			Comment: &dgraphStruct.DgraphComment{
				Uid: "uid(co)",
			},
		}
	}
	if board.CreatedBy != nil {
		dgraphComment.ContentAddedBy = &dgraphStruct.DgraphUser{Uid: board.CreatedBy.Uid}
	}

	// Parity with doc/post/task/chat comments: idempotent Postgres `comments`
	// row so any shared comment lookup by id resolves it. Best-effort.
	if cErr := commentDomain.UpsertComment(ctx, commentUUIDObj, createdByPostgresID, currentTime); cErr != nil {
		helpers.LogErrorWithContext(ctx, "business/SyncBoardComment Failed to upsert postgres comment row err: %+v", cErr)
	}

	// Upsert the Dgraph comment (keyed by comment_uuid, so an edit updates it).
	if _, err = domain.CreateBoardCommentInDgraph(ctx, dgraphComment, boardUUID, commentUUID); err != nil {
		helpers.LogErrorWithContext(ctx, "business/SyncBoardComment Failed to persist comment err: %+v", err)
		return err
	}

	// Mirror to global search + the AI embedding index with the board's
	// permissions so retrieval is scoped exactly like the board (idempotent).
	go indexAndEmbedBoardComment(context.WithoutCancel(ctx), boardUUID, commentUUID, commentText, createdByUser, currentTime)

	// Realtime activity: a MENTION for each mentioned user, and a COMMENT for the
	// board owner. Only when this call carried mentions.
	if len(resolvedUsers) > 0 {
		helpers.GoSafeNamed("publishBoardCommentActivity", func() {
			publishBoardCommentActivity(createdByUser, board, commentUUID, commentText, currentTime, resolvedUsers, seen)
		})
	}

	return nil
}

// DeleteBoardComment removes a board comment's server-side mirror when it is
// deleted in the canvas: it soft-deletes the Postgres row and Dgraph node (so
// it drops from activity) and removes the OpenSearch comment doc + embedding (so
// it stops surfacing in global search and the AI assistant). Keyed by the same
// deterministic UUID as the create/update path. Authorization mirrors the
// canvas gate: the board's editors (CanEdit; ErrMirrorEditorsOnly for anyone
// else), as only they delete on the live canvas; a commenter's deletion is
// mirrored by CommentOnBoard. Idempotent: a no-op when nothing was ever
// mirrored.
func DeleteBoardComment(ctx context.Context, createdByUser *dgraphStruct.DgraphUser, boardUUID string, commentID string) (err error) {
	if strings.TrimSpace(commentID) == "" {
		return errors.New("board_comment_id is required")
	}
	board, err := ReadableBoard(ctx, boardUUID, createdByUser.Uid, createdByUser.Uuid)
	if err != nil {
		return err
	}
	if !CanEdit(board, createdByUser.Uuid) {
		return ErrMirrorEditorsOnly
	}
	return unsyncBoardComment(ctx, board.Uuid, commentID)
}

// unsyncBoardComment is DeleteBoardComment's soft delete of the mirror, for
// one already allowed it.
func unsyncBoardComment(ctx context.Context, boardUUID string, commentID string) error {
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return errors.New("board_comment_id is required")
	}
	commentUUIDObj := boardCommentUUID(boardUUID, commentID)
	commentUUID := commentUUIDObj.String()
	now := time.Now()

	if pErr := commentDomain.SoftDeletePostByUUIUD(ctx, commentUUIDObj, now); pErr != nil {
		helpers.LogErrorWithContext(ctx, "business/DeleteBoardComment Failed to soft-delete postgres row err: %+v", pErr)
	}
	if dErr := domain.SoftDeleteBoardCommentInDgraph(ctx, commentUUID, now); dErr != nil {
		helpers.LogErrorWithContext(ctx, "business/DeleteBoardComment Failed to soft-delete dgraph comment err: %+v", dErr)
	}

	// Remove from global search and the AI embedding index (soft-delete via the
	// shared cascading-deletion path the other comment surfaces use), marked
	// as deleted by a person, which no restore of a parent brings back.
	go commentDomain.DeleteCommentWithAttachmentsInOpenSearch(
		&openSearchStruct.OpenSearchComment{Uuid: commentUUID, CommentDeletedAt: helpers.Int64Pointer(now.Unix())},
		nil,
	)
	go globalSearchDomain.SyncCascadingDeletionInOpenSearch(
		[]string{"content_uuid"},
		commentUUID,
		now.Unix(),
		[]string{"ai_embeddings"},
		"user",
	)
	ai.DeleteMemoryBySourceAsync("comment", commentUUID)

	return nil
}

// indexAndEmbedBoardComment mirrors a board comment into OpenSearch (global
// search) and the AI embedding index (assistant / unified search), carrying the
// board's permission fields so retrieval is scoped exactly like the board. Runs
// in the background; every step is best-effort and independently guarded.
func indexAndEmbedBoardComment(ctx context.Context, boardUUID, commentUUID, commentText string, createdByUser *dgraphStruct.DgraphUser, currentTime time.Time) {
	perms, err := domain.GetBoardPermissions(ctx, boardUUID)
	if err != nil || perms == nil {
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/indexAndEmbedBoardComment Failed to load board permissions err: %+v", err)
		}
		return
	}

	access := boardAccessOf(perms)

	var byProfile *string
	if createdByUser.ProfileKey != nil {
		byProfile = createdByUser.ProfileKey
	}
	osComment := &openSearchStruct.OpenSearchComment{
		Uuid:                          commentUUID,
		CommentBody:                   commentText,
		CommentByUserUuid:             createdByUser.Uuid,
		CommentByUserFullName:         createdByUser.DisplayName(),
		CommentByProfile:              byProfile,
		CommentBoardUuid:              boardUUID,
		CommentBoardTitle:             perms.Title,
		CommentBoardPublic:            access.Public,
		CommentBoardReadingUsers:      access.Reading,
		CommentBoardEditingUsers:      access.Editing,
		CommentBoardCommentingUsers:   access.Commenting,
		CommentBoardCreatedByUserUuid: access.CreatedBy,
		CommentCreatedAt:              currentTime.Unix(),
		CommentDeletedAt:              nil,
	}
	if osErr := commentDomain.CreateCommentInOpenSearch(osComment); osErr != nil {
		// The doc already exists (a re-sync on edit): fall back to an update so
		// the indexed text/permissions stay current.
		commentDomain.UpdateCommentInOpenSearch(*osComment)
	}

	ai.EmbedBoardCommentContent(commentText, commentUUID, createdByUser.Uuid, createdByUser.DisplayName(), boardUUID, access)
}

// boardUserUUIDs extracts the user UUIDs from a board's role-user list, skipping
// any unresolved entries.
func boardUserUUIDs(users []*dgraphStruct.DgraphUser) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		if u != nil && u.Uuid != "" {
			out = append(out, u.Uuid)
		}
	}
	return out
}

// publishBoardCommentActivity emits the realtime MENTION/COMMENT activity items
// for a persisted board comment. The board context (uuid + title) lets the
// client navigate to the board from the activity feed. A mention reaches only
// someone who may read the board, as a doc comment's does: it carries the
// comment's text and the board's title.
func publishBoardCommentActivity(createdByUser *dgraphStruct.DgraphUser, board *dgraphStruct.DgraphBoard, commentUUID string, commentText string, currentTime time.Time, mentionedUsers []*dgraphStruct.DgraphUser, mentionedSet map[string]bool) {
	boardRef := func() *dgraphStruct.DgraphBoard {
		return &dgraphStruct.DgraphBoard{
			Uuid:  board.Uuid,
			Title: board.Title,
		}
	}
	authorRef := func() *dgraphStruct.DgraphUser {
		return &dgraphStruct.DgraphUser{
			Uuid:     createdByUser.Uuid,
			UserName: createdByUser.DisplayName(),
		}
	}

	for _, mentionedUser := range mentionedUsers {
		if !readableBy(context.Background(), board.Uuid, mentionedUser.Uuid) {
			continue
		}
		activityItem := &dgraphActivityModels.UnifiedActivityItem{
			ActivityType: mqttStruct.MESSAGE_ACTIVITY_MENTION,
			Time:         time.Now().UTC().Format(time.RFC3339Nano),
			Mention: &dgraphStruct.DgraphMentions{
				CommentUuid: commentUUID,
				CreatedAt:   &currentTime,
				Comment: &dgraphStruct.DgraphComment{
					Uuid:      commentUUID,
					Text:      commentText,
					CommentBy: authorRef(),
					Board:     boardRef(),
					CreatedAt: &currentTime,
				},
			},
		}
		publishActivity(mentionedUser.Uuid, activityItem)
	}

	if board.CreatedBy != nil && board.CreatedBy.Uuid != "" &&
		board.CreatedBy.Uuid != createdByUser.Uuid && !mentionedSet[board.CreatedBy.Uuid] {
		activityItem := &dgraphActivityModels.UnifiedActivityItem{
			ActivityType: mqttStruct.MESSAGE_ACTIVITY_COMMENT,
			Time:         time.Now().UTC().Format(time.RFC3339Nano),
			Comment: &dgraphStruct.DgraphComment{
				Uuid:      commentUUID,
				Text:      commentText,
				CommentBy: authorRef(),
				Board:     boardRef(),
				CreatedAt: &currentTime,
			},
		}
		publishActivity(board.CreatedBy.Uuid, activityItem)
	}
}

// RecordBoardView records (deduplicated, throttled) that a user opened the
// board, and reads their notices about it (resourceView Opened). Any user who
// can access the board (owner, granted access, or a public board) may be
// recorded; callers without access are rejected, and read nothing.
func RecordBoardView(ctx context.Context, boardUUID, userUID, userUUID string) error {
	board, err := domain.GetBasicDgraphBoardByUUID(ctx, boardUUID, userUID)
	if err != nil {
		return err
	}
	if board == nil {
		return errors.New("board not found")
	}
	if !CanRead(board, userUUID) {
		return errors.New("unauthorized")
	}
	return resourceViewBusiness.Opened(ctx, resourceViewBusiness.ResourceBoard, boardUUID, userUUID)
}

// ListBoardViewers returns one page of the board's distinct viewers
// (most-recent first). Restricted to the board owner and editors - viewers and
// commenters cannot see who else has viewed.
func ListBoardViewers(ctx context.Context, boardUUID, userUID string, limit, offset int) (*resourceViewBusiness.ViewersPage, error) {
	board, err := domain.GetBasicDgraphBoardByUUID(ctx, boardUUID, userUID)
	if err != nil {
		return nil, err
	}
	if board == nil {
		return nil, errors.New("board not found")
	}
	isOwner := board.CreatedBy != nil && board.CreatedBy.Uid == userUID
	if !isOwner && board.HasEditAccess == 0 {
		return nil, errors.New("unauthorized")
	}
	return resourceViewBusiness.ListViewersResolved(ctx, resourceViewBusiness.ResourceBoard, boardUUID, limit, offset)
}
