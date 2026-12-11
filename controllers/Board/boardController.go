package boardController

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	adapter "github.com/akashc777/OneCamp/adapter/Board"
	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	business "github.com/akashc777/OneCamp/business/Board"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	teamBusiness "github.com/akashc777/OneCamp/business/Team"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	projectaccess "github.com/akashc777/OneCamp/controllers/ProjectAccess"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// CreateBoard POST /board/createBoard
func CreateBoard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputCreateBoard
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/CreateBoard Failed to parse body err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	dgraphBoard, err := business.CreateBoard(ctx, &userInfo.UserDgraphInfo, &input)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/CreateBoard Failed to create board err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to create board", "err": err})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "created board successfully!", "data": dgraphBoard})
}

// GetBoardInfo GET /board/getBoardInfo/{board_uuid}
func GetBoardInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	boardUUIDString := chi.URLParam(r, "board_uuid")
	if _, err := uuid.Parse(boardUUIDString); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	dgraphBoard, err := business.GetBoardByBoardUUID(ctx, boardUUIDString, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GetBoardInfo")
		return
	}

	if !business.CanRead(dgraphBoard, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	dgraphBoard.MqttTopic = helpers.GetMqttTopicForBoard(dgraphBoard.Uuid)
	// Whether the board offers this reader Protect and Lift protection (miro-44).
	dgraphBoard.CanProtect = business.CanProtect(dgraphBoard, userInfo.UserDgraphInfo.Uuid, userDomain.IsWorkspaceAdmin(ctx, userInfo.UserDgraphInfo.Uuid))
	// What the board offers this reader of its roles (miro-32): sharing it,
	// and its owner's and co-owners' settings.
	dgraphBoard.CanShare = business.MayShare(dgraphBoard, userInfo.UserDgraphInfo.Uuid)
	dgraphBoard.CanManage = business.CanManage(dgraphBoard, userInfo.UserDgraphInfo.Uuid)
	// Whether it offers this reader the comment box (miro-32 Can comment).
	dgraphBoard.CanComment = business.CanComment(dgraphBoard, userInfo.UserDgraphInfo.Uuid)

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "got boardInfo successfully!", "data": dgraphBoard})
}

// UpdateBoard POST /board/updateBoard — title / privacy. Requires edit access or
// ownership.
func UpdateBoard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputUpdateBoard
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/UpdateBoard")
		return
	}
	// Its title is anyone's who may edit it; its general access and the
	// editors-may-share switch its owner's and co-owners' (miro-32).
	if err := business.SettingsRefusal(boardDgraph, userInfo.UserDgraphInfo.Uuid, input); err != nil {
		helpers.WriteForbidden(w, err.Error())
		return
	}
	// Who can open one of the demo's own boards stays as it is for its shared
	// visitor, as with its docs (httpx.RefuseDemoSharing); its title doesn't.
	if (input.IsPrivate != nil || input.EditorsShare != nil) && httpx.RefuseDemoSharing(w, userInfo, func() *time.Time { return boardDgraph.CreatedAt }) {
		return
	}

	if err := business.UpdateBoard(ctx, &input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to update board", "err": err})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "updated board successfully!"})
}

// DeleteBoard POST /board/deleteBoard — soft delete. Owner only (CanDelete).
func DeleteBoard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputUpdateBoard
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/DeleteBoard")
		return
	}
	// Its owner's alone: never a co-owner's (miro-32, the lead's R5).
	if !business.CanDelete(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteForbidden(w, business.ErrNotDeleter.Error())
		return
	}

	if err := business.DeleteBoard(ctx, input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to delete board", "err": err})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "deleted board successfully!"})
}

// UpdateBoardFromCollab POST /boardColab/updateBoard — internal-service only;
// persists serialized Yjs board state from the collaboration server.
func UpdateBoardFromCollab(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var input adapter.InputBoardCollabUpdate
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/UpdateBoardFromCollab Failed to parse body err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	if err := business.UpdateBoardFromCollab(ctx, &input); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/UpdateBoardFromCollab Failed to persist board err: %+v", err)
		// Retried by the collaboration service (a 4xx would read as a refusal
		// of the content: collaboration-service/saveFailures.js isTransient).
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Failed to update board state", "err": err})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "updated boardInfo successfully!"})
}

// BoardCollabAuthorize POST /boardColab/authorize - verifies (via the user's
// bearer token) that the caller may join the board's live Yjs session. Mirrors
// DocCollabAuthorize but allows read/comment access too, since the canvas is the
// live collaboration document (viewers join read-only on the client).
func BoardCollabAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputUpdateBoard
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/BoardCollabAuthorize Failed to parse body err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err == nil && boardDgraph == nil {
		err = helpers.ErrNotFound
	}
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/BoardCollabAuthorize")
		return
	}

	canRead := business.CanRead(boardDgraph, userInfo.UserDgraphInfo.Uuid)
	canEdit := business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid)
	// A board on the stage of a call they are in now adds to its own rights
	// (calls package B): they see it, and draw as the call says. Never on a
	// deleted board, and never through an API token (BoardAccess).
	var grant *callStateBusiness.Grant
	if !canEdit && !helpers.IsSoftDeleted(boardDgraph.DeletedAt) {
		if grant, err = callStateBusiness.BoardGrant(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid); err != nil {
			helpers.LogErrorWithContext(ctx, "controllers/BoardCollabAuthorize couldn't read the board's calls err: %+v", err)
			helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't check the board's calls. Try again."})
			return
		}
	}
	read, edit := callStateBusiness.BoardAccess(canRead, canEdit, grant, helpers.ActsThroughToken(ctx))
	if !read {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Unauthorized board access"})
		return
	}

	// canEdit drives server-side read-only enforcement in the collaboration
	// service: viewers (no edit access, not owner) join the live session but
	// their document writes are rejected. Adding a picture asks the same rule.
	// name is who opens it, as their presence names them to everyone on the
	// board (a call's guests too): a session token carries no name, so the
	// service takes this one. Never an address (NameForGuests).
	// canComment tells the web to offer the comment box, which writes through
	// POST /board/comment: the live canvas stays read-only for a commenter
	// (the collaboration service reads canEdit alone, failing closed).
	canComment := edit || (read && !helpers.ActsThroughToken(ctx) && business.CanComment(boardDgraph, userInfo.UserDgraphInfo.Uuid))
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Authorised", "canEdit": edit, "canComment": canComment, "name": userDomain.NameForGuests(ctx, userInfo.UserPostgresInfo.Id)})
}

// GetBoardForCollab GET /boardColab/getBoard/{board_uuid} - internal-service
// only; returns board state for seeding the Yjs document.
func GetBoardForCollab(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	boardUUIDString := chi.URLParam(r, "board_uuid")

	// A deleted board opens to nobody, so the service seeds no document from
	// it, whoever's socket asked: a member's or a guest's.
	live, err := business.Live(ctx, boardUUIDString)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetBoardForCollab couldn't tell whether board %s is live err: %+v", boardUUIDString, err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Failed to get board info"})
		return
	}
	if !live {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "There's no such board."})
		return
	}

	dgraphBoard, err := business.GetSystemBoardByUUID(ctx, boardUUIDString)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GetBoardForCollab")
		return
	}
	if dgraphBoard == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "There's no such board."})
		return
	}
	// A canvas kept in object storage that could not be read is not an empty
	// board: served empty, its first stroke was saved over the real one. The
	// collaboration service refuses to open it and the client tries again.
	if dgraphBoard.State == "" && dgraphBoard.StateKey != "" {
		helpers.LogErrorWithContext(ctx, "controllers/GetBoardForCollab board %s: its state %s could not be read", boardUUIDString, dgraphBoard.StateKey)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "The board's canvas could not be read just now."})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": dgraphBoard})
}

// GenerateBoardDiagram POST /board/aiGenerate - generates a validated diagram
// graph from a prompt and returns it laid out for the client to render as
// editable Excalidraw elements. Requires edit access (or ownership).
func GenerateBoardDiagram(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputGenerateBoardDiagram
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}

	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	// Edit-access gate (same rule as UpdateBoard).
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GenerateBoardDiagram")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	result, err := aiBusiness.GenerateBoardDiagram(ctx, userInfo.UserDgraphInfo.Uuid, input.Prompt, input.Type, input.Detailed)
	if err != nil {
		if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/GenerateBoardDiagram failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(ctx, err)})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "generated diagram successfully!", "data": result})
}

// PlanBoardDiagram POST /board/aiPlan — the Sidekick's clarify/plan preamble.
// Given a goal it returns either clarifying questions (when underspecified) or
// an ordered plan + suggested type (when clear). It NEVER draws; the client
// builds via aiGenerate(Stream) only after the user approves the plan. Requires
// edit access (or ownership), same as generation.
func PlanBoardDiagram(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputGenerateBoardDiagram
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/PlanBoardDiagram")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	plan, err := aiBusiness.PlanBoardDiagram(ctx, userInfo.UserDgraphInfo.Uuid, input.Prompt, input.Type)
	if err != nil {
		if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/PlanBoardDiagram failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(ctx, err)})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "planned successfully!", "data": plan})
}

// GenerateBoardDiagramStream POST /board/aiGenerateStream - same as
// GenerateBoardDiagram but streams the pipeline's stages (understanding ->
// planning -> expanding -> laying out) as Server-Sent Events, then a final
// result frame. This gives the "step by step" UX for Detailed (deep) diagrams,
// which run several model calls and otherwise leave the user staring at a
// spinner. Requires edit access (or ownership).
func GenerateBoardDiagramStream(w http.ResponseWriter, r *http.Request) {
	// Bound the stream so a hung model can't hold the connection open forever.
	ctx, cancel := context.WithTimeout(r.Context(), ai.StreamTimeout())
	defer cancel()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputGenerateBoardDiagram
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	// Edit-access gate (same rule as GenerateBoardDiagram) BEFORE switching to
	// the event-stream content type, so a denial is a normal JSON 4xx.
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GenerateBoardDiagramStream")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if _, ok := w.(http.Flusher); !ok {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "Streaming not supported"})
		return
	}

	result, genErr := aiBusiness.GenerateBoardDiagramWithProgress(
		ctx, userInfo.UserDgraphInfo.Uuid, input.Prompt, input.Type, input.Detailed,
		func(stage string) { helpers.WriteSSEFrame(w, map[string]interface{}{"stage": stage}) },
	)
	if genErr != nil {
		// Our words, never the provider's (V-157).
		helpers.WriteSSEFrame(w, map[string]interface{}{"error": ai.ClientWords(ctx, genErr)})
		return
	}
	helpers.WriteSSEFrame(w, map[string]interface{}{"result": result})
	helpers.WriteSSEFrame(w, map[string]interface{}{"done": true})
}

// change to an existing generated diagram and returns the full updated, laid-out
// graph. Requires edit access (or ownership), same as generation.
func RefineBoardDiagram(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputRefineBoardDiagram
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	// Edit-access gate (same rule as UpdateBoard / GenerateBoardDiagram).
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/RefineBoardDiagram")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	// Rebuild the current graph from the client payload for the model to edit.
	current := &aiBusiness.BoardGenerateResult{Title: input.Title, Type: input.Type}
	for _, n := range input.Nodes {
		current.Nodes = append(current.Nodes, aiBusiness.BoardLaidNode{ID: n.ID, Label: n.Label, Shape: n.Shape})
	}
	for _, e := range input.Edges {
		current.Edges = append(current.Edges, aiBusiness.BoardLaidEdge{From: e.From, To: e.To, Label: e.Label})
	}

	result, err := aiBusiness.RefineBoardDiagram(ctx, userInfo.UserDgraphInfo.Uuid, input.Instruction, input.Type, current)
	if err != nil {
		if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/RefineBoardDiagram failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(ctx, err)})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "refined diagram successfully!", "data": result})
}

// editableBoardBody decodes a board AI request's body into a T and lets on only the board's editors and owner
// (ClusterBoard, AskBoard): 400 for a body or board uuid it can't read, the read's own answer for a board the person
// can't see (404), 403 for one they see but can't edit. ok is false once it has answered.
func editableBoardBody[T any](w http.ResponseWriter, r *http.Request, where string, boardOf func(*T) string) (input *T, userInfo userModels.UserInfo, ok bool) {
	ctx := r.Context()
	userInfo = ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	input = new(T)
	if err := json.NewDecoder(r.Body).Decode(input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return nil, userInfo, false
	}
	if _, err := uuid.Parse(boardOf(input)); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return nil, userInfo, false
	}
	// Edit-access gate (same rule as UpdateBoard / GenerateBoardDiagram).
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, boardOf(input), userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", where)
		return nil, userInfo, false
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return nil, userInfo, false
	}
	return input, userInfo, true
}

// answerBoardAIFailure answers a board AI request the model couldn't serve: 429 with the provider's friendly words
// for a rate limit or an open circuit, else 400 with the client's words (logged).
func answerBoardAIFailure(w http.ResponseWriter, r *http.Request, where string, err error) {
	if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
		helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
		return
	}
	helpers.LogErrorWithContext(r.Context(), "%s failed err: %+v", where, err)
	helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(r.Context(), err)})
}

// boardClusterItems maps the adapter's items onto the business input shape.
func boardClusterItems(in []adapter.BoardClusterItem) []aiBusiness.BoardClusterInput {
	items := make([]aiBusiness.BoardClusterInput, 0, len(in))
	for _, it := range in {
		items = append(items, aiBusiness.BoardClusterInput{ID: it.ID, Text: it.Text})
	}
	return items
}

// ClusterBoard POST /board/aiCluster - groups the supplied canvas text items
// into themes and returns a synthesis plus a laid-out summary mind map. The
// canvas is not modified. Requires edit access (or ownership), same as
// generation.
func ClusterBoard(w http.ResponseWriter, r *http.Request) {
	input, userInfo, ok := editableBoardBody(w, r, "controllers/ClusterBoard", func(in *adapter.InputClusterBoard) string { return in.BoardId })
	if !ok {
		return
	}
	result, err := aiBusiness.ClusterBoardItems(r.Context(), userInfo.UserDgraphInfo.Uuid, boardClusterItems(input.Items))
	if err != nil {
		answerBoardAIFailure(w, r, "controllers/ClusterBoard", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "clustered board successfully!", "data": result})
}

// AskBoard POST /board/aiAsk - Ask about this (an answer read only from the
// items sent, with the ids it cites) or What's missing? (steps a flow lacks,
// for the client to list as drafts). Nothing is stored and the canvas is not
// modified. Editors and owners only, exactly as ClusterBoard.
func AskBoard(w http.ResponseWriter, r *http.Request) {
	input, userInfo, ok := editableBoardBody(w, r, "controllers/AskBoard", func(in *adapter.InputAskBoard) string { return in.BoardId })
	if !ok {
		return
	}
	links := make([]aiBusiness.BoardAskLink, 0, len(input.Links))
	for _, l := range input.Links {
		links = append(links, aiBusiness.BoardAskLink{From: l.From, To: l.To})
	}
	result, err := aiBusiness.AskBoardItems(r.Context(), userInfo.UserDgraphInfo.Uuid, input.Mode, input.Question, boardClusterItems(input.Items), links)
	if err != nil {
		answerBoardAIFailure(w, r, "controllers/AskBoard", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "asked the board successfully!", "data": result})
}

// as Tailwind-styled HTML for the design studio. Requires edit access (or
// ownership), same as diagram generation.
func GenerateBoardUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputGenerateBoardUI
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	// Edit-access gate (same rule as UpdateBoard / GenerateBoardDiagram).
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GenerateBoardUI")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	html, device, err := aiBusiness.GenerateBoardUIHTML(ctx, userInfo.UserDgraphInfo.Uuid, input.Prompt, input.Device)
	if err != nil {
		if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/GenerateBoardUI failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(ctx, err)})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "generated UI successfully!", "data": map[string]string{"html": html, "device": device}})
}

// RefineBoardUI POST /board/aiRefineUI - refines an existing generated screen.
// With an instruction it applies the described change; with an empty
// instruction it runs an autonomous design-QA pass to fix visual bugs. Requires
// edit access (or ownership), same as generation.
func RefineBoardUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputRefineBoardUI
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	// Edit-access gate (same rule as GenerateBoardUI).
	boardDgraph, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/RefineBoardUI")
		return
	}
	if !business.CanEdit(boardDgraph, userInfo.UserDgraphInfo.Uuid) {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Not Authorised"})
		return
	}

	html, device, err := aiBusiness.RefineBoardUIHTML(ctx, userInfo.UserDgraphInfo.Uuid, input.Html, input.Instruction, input.Device)
	if err != nil {
		if errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen) {
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/RefineBoardUI failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ai.ClientWords(ctx, err)})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "refined UI successfully!", "data": map[string]string{"html": html, "device": device}})
}

// UpdateBoardPermissions POST /board/updateBoardPermissions - owner manages
// collaborators (add/remove editors/viewers/commenters by user UUID).
func UpdateBoardPermissions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputUpdateBoardPermissions
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}
	if !helpers.AllCanonicalUUIDs(input.AddEditors, input.RemoveEditors, input.AddViewers, input.RemoveViewers, input.AddCommenters, input.RemoveCommenters, input.AddCoOwners, input.RemoveCoOwners,
		slices.Collect(maps.Keys(input.Until))) {
		helpers.WriteBadRequest(w, "Share the board with people by their ids.")
		return
	}
	// Who can open one of the demo's own boards stays as it is for its shared
	// visitor, as with its docs: the board is read for the visitor alone.
	if httpx.RefuseDemoSharing(w, userInfo, func() *time.Time {
		if b, err := business.GetBasicBoardByUUID(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid); err == nil && b != nil {
			return b.CreatedAt
		}
		return nil
	}) {
		return
	}

	if err := business.UpdateBoardPermissions(ctx, input, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid); err != nil {
		// Who may change which role is the board's rule, refused in words.
		var refused business.Refusal
		if errors.As(err, &refused) {
			helpers.WriteForbidden(w, refused.Error())
			return
		}
		// An end that isn't to come, or for someone with no role: 400 in words.
		if helpers.WriteRefusal(w, err) {
			return
		}
		// A role taken away is made only once it's recorded (no record, no action).
		if auditBusiness.RefusedUnrecorded(w, r, err, "controllers/UpdateBoardPermissions") {
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/UpdateBoardPermissions failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to update board permissions", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "updated board permissions successfully!"})
}

// RecordBoardExport POST /board/recordExport - tells the admin audit log that
// the person made an export of the board in their browser, where the canvas
// makes its files. A board they can't read answers 404, as if it weren't there.
func RecordBoardExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var input adapter.InputRecordBoardExport
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteBadRequest(w, "Send the board's id and the export's format.")
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteBadRequest(w, "Send the board's id and the export's format.")
		return
	}
	switch err := business.RecordBoardExport(ctx, input.BoardId, input.Format, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid); {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Recorded"})
	case errors.Is(err, business.ErrBoardExportFormat):
		helpers.WriteBadRequest(w, "A board exports as a PDF, a picture, a CSV of its notes or a board file.")
	case errors.Is(err, business.ErrBoardNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Board not found"})
	case helpers.WriteRefusal(w, err):
		// A sensitivity label's refusal (business/Label), in its words.
	default:
		helpers.LogErrorWithContext(ctx, "controllers/RecordBoardExport err: %+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't record the export. Try again."})
	}
}

// ProtectBoardElements POST /board/protect - protects objects on a board, or
// lifts their protection (miro-44). Only the board's owner or a workspace
// admin may (403 for anyone else, recorded as refused); a board they can't
// read answers 404, as if it weren't there. Every lock and lift is in the
// admin audit log before it is made (503 if it can't be recorded).
func ProtectBoardElements(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var input adapter.InputProtectBoardElements
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Protect == nil {
		helpers.WriteBadRequest(w, "Send the board's id, the objects' ids and whether to protect or lift them.")
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteBadRequest(w, "Send the board's id, the objects' ids and whether to protect or lift them.")
		return
	}
	user := userInfo.UserDgraphInfo
	changed, err := business.ProtectElements(ctx, input.BoardId, input.ElementIds, *input.Protect, user.Uid, user.Uuid, user.DisplayName())
	switch {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"changed": changed})
	case errors.Is(err, business.ErrProtectIDs):
		helpers.WriteBadRequest(w, fmt.Sprintf("Name between 1 and %d objects to protect or lift.", business.MaxProtect))
	case errors.Is(err, business.ErrBoardNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Board not found"})
	case errors.Is(err, business.ErrCannotProtect):
		helpers.WriteForbidden(w, "Only the board's owner and admins can protect objects or lift their protection.")
	case auditBusiness.RefusedUnrecorded(w, r, err, "controllers/ProtectBoardElements"):
	default:
		helpers.LogErrorWithContext(ctx, "controllers/ProtectBoardElements err: %+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't change the protection. Try again."})
	}
}

// GetBoardPermissions GET /board/getBoardPermissions?board_uuid= - returns
// collaborators for the sharing UI, and under "until" when each person's
// access ends (business.Ends; people whose access lasts aren't in it).
// Requires edit access or ownership: a board the person can't open is a 404
// like no board, one they may only read a 403 (business.ErrSharingRefused).
func GetBoardPermissions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	boardUUID := r.URL.Query().Get("board_uuid")
	if _, err := uuid.Parse(boardUUID); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	board, err := business.GetBoardPermissions(ctx, boardUUID, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid)
	if err != nil {
		if helpers.WriteRefusal(w, err) {
			return
		}
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GetBoardPermissions")
		return
	}
	ends, err := business.Ends(ctx, boardUUID)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/GetBoardPermissions")
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": board, "until": ends})
}

// SearchUsersForBoard POST /board/searchUsers - find users to invite.
func SearchUsersForBoard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputSearchBoardUser
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse request body", "err": err})
		return
	}

	users, err := business.SearchUsersForBoard(ctx, userInfo.UserDgraphInfo.Uuid, userInfo.UserPostgresInfo.EmailID, input.SearchText)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to search users", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": users})
}

// BoardCommentMention POST /board/commentMention - mirrors a canvas comment that
// @mentions users into the activity subsystem (persisted Mention node + realtime
// activity). The canvas thread itself remains in Yjs. Requires comment/edit
// access or ownership (enforced in the business layer).
func BoardCommentMention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputBoardCommentMention
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}
	if strings.TrimSpace(input.CommentText) == "" || strings.TrimSpace(input.CommentID) == "" {
		// Nothing to mirror (the comment already lives in Yjs for display).
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success"})
		return
	}

	dgraphUser := userInfo.UserDgraphInfo
	if err := business.SyncBoardComment(ctx, &dgraphUser, userInfo.UserPostgresInfo.Id, input.BoardId, input.CommentID, input.CommentText, input.MentionedUserUUIDs); err != nil {
		if mirrorRefused(w, err) {
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/BoardCommentMention failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to record board comment", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success"})
}

// CommentOnBoard POST /board/comment - a comment on a board written by the
// server (miro-32 Can comment): add a pin, reply, or delete one's own
// message. Its owners, co-owners, editors and commenters may (403 with words
// for anyone else who may read it, 404 for whoever can't); the comment is
// always the caller's, whatever the body says.
func CommentOnBoard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var input adapter.InputBoardComment
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteRefusal(w, business.ErrCommentInput)
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteBadRequest(w, "Send the board's id.")
		return
	}
	if len(input.MentionedUserUUIDs) > 50 || !helpers.AllCanonicalUUIDs(input.MentionedUserUUIDs) {
		helpers.WriteBadRequest(w, "Mention at most 50 people, each by their id.")
		return
	}
	user := userInfo.UserDgraphInfo
	answer, err := business.CommentOnBoard(ctx, input.BoardId, &user, userInfo.UserPostgresInfo.Id, business.BoardCommentRequest{
		Action: input.Action, CommentID: input.CommentID, MessageID: input.MessageID, X: input.X, Y: input.Y,
		Text: input.CommentText, Mentioned: input.MentionedUserUUIDs,
	})
	var refused business.Refusal
	switch {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": answer})
	case errors.As(err, &refused):
		helpers.WriteForbidden(w, refused.Error())
	case errors.Is(err, business.ErrBoardNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Board not found"})
	case helpers.WriteRefusal(w, err):
		// A request the board can't take (400), or a comment it no longer holds (404).
	default:
		helpers.LogErrorWithContext(ctx, "controllers/CommentOnBoard err: %+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't comment just now. Try again."})
	}
}

// mirrorRefused answers the web's mirror routes' refusals: 403 in words for
// one who may not write the canvas, 404 for a board they can't read.
func mirrorRefused(w http.ResponseWriter, err error) bool {
	var refused business.Refusal
	switch {
	case errors.As(err, &refused):
		helpers.WriteForbidden(w, refused.Error())
	case errors.Is(err, business.ErrBoardNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Board not found"})
	default:
		return false
	}
	return true
}

// BoardCommentDelete removes a board comment's server-side mirror (search index
// + AI embedding + activity) when it is deleted on the canvas.
func BoardCommentDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputBoardCommentDelete
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}
	if strings.TrimSpace(input.CommentID) == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "board_comment_id is required"})
		return
	}

	dgraphUser := userInfo.UserDgraphInfo
	if err := business.DeleteBoardComment(ctx, &dgraphUser, input.BoardId, input.CommentID); err != nil {
		if mirrorRefused(w, err) {
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/BoardCommentDelete failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to delete board comment", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success"})
}

// GetBoardSnapshots GET /board/getBoardSnapshots?board_uuid=&before= - returns
// the board's version history (snapshots) for recovery: every version it
// keeps in one page at the default retention; before (RFC 3339) asks for the
// next page, and next is its cursor while there may be more. The board's
// owner, co-owners and editors only (403), as every version route.
func GetBoardSnapshots(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	boardUUID := r.URL.Query().Get("board_uuid")
	if _, err := uuid.Parse(boardUUID); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}
	var before time.Time
	if raw := r.URL.Query().Get("before"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a time in this board's history."})
			return
		}
		before = t
	}

	list, err := business.ListBoardSnapshots(ctx, boardUUID, before, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid)
	if versionFailed(w, r, err, "controllers/GetBoardSnapshots") {
		return
	}

	data := helpers.Envolope{"msg": "Success", "data": list}
	if len(list) > 0 && len(list) == business.SnapshotListPage() {
		data["next"] = list[len(list)-1].CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	helpers.WriteJSON(w, http.StatusOK, data)
}

// RestoreBoardSnapshot POST /board/restoreBoardSnapshot - restores a board to a
// chosen snapshot. Requires edit access or ownership. The restored state takes
// effect when the board is next opened with no active collaborators.
func RestoreBoardSnapshot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputRestoreBoardSnapshot
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}
	snapshotUUID, err := uuid.Parse(input.SnapshotId)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse snapshotId", "err": err})
		return
	}

	if err := business.RestoreBoardSnapshot(ctx, input.BoardId, snapshotUUID, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid); err != nil {
		if errors.Is(err, business.ErrCannotProtect) {
			helpers.WriteForbidden(w, "This version changes which objects are protected, so only the board's owner or an admin can restore it.")
			return
		}
		if auditBusiness.RefusedUnrecorded(w, r, err, "controllers/RestoreBoardSnapshot") {
			return
		}
		if errors.Is(err, business.ErrVersionsRefused) || errors.Is(err, helpers.ErrNotFound) || errors.Is(err, business.ErrVersionUnreadable) {
			versionFailed(w, r, err, "controllers/RestoreBoardSnapshot")
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/RestoreBoardSnapshot failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to restore board", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Board restored. Reopen the board (ensure everyone has closed it) to see the restored version."})
}

// GetBoardSnapshot GET /board/getBoardSnapshot?board_uuid=&snapshot_id= -
// one version's drawing, to preview before a restore: the board's owner,
// co-owners and editors only (403), a version of this board only (404).
func GetBoardSnapshot(w http.ResponseWriter, r *http.Request) {
	user, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	boardUUID, snapshotID, ok := versionParams(w, q.Get("board_uuid"), q.Get("snapshot_id"))
	if !ok {
		return
	}
	v, err := business.PreviewBoardSnapshot(r.Context(), boardUUID, snapshotID, user.UserDgraphInfo.Uid, user.UserDgraphInfo.Uuid)
	if versionFailed(w, r, err, "controllers/GetBoardSnapshot") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": v})
}

// CopyBoardSnapshot POST /board/copyBoardSnapshot - restores a version into a
// copy: a new private board of the caller's, named for the version, carrying
// the board's label; the board itself is left as it is. The board's owner,
// co-owners and editors only (403), a version of this board only (404).
func CopyBoardSnapshot(w http.ResponseWriter, r *http.Request) {
	user, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var input adapter.InputRestoreBoardSnapshot
	if !httpx.ReadJSON(w, r, 1<<12, &input) {
		return
	}
	boardUUID, snapshotID, ok := versionParams(w, input.BoardId, input.SnapshotId)
	if !ok {
		return
	}
	made, err := business.CopyBoardSnapshot(r.Context(), boardUUID, snapshotID, &user.UserDgraphInfo)
	if versionFailed(w, r, err, "controllers/CopyBoardSnapshot") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": map[string]string{"board_uuid": made}})
}

// versionParams is a version's board and id, answering 400 when either isn't one.
func versionParams(w http.ResponseWriter, board, snapshot string) (string, uuid.UUID, bool) {
	if _, err := uuid.Parse(board); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a board."})
		return "", uuid.Nil, false
	}
	id, err := uuid.Parse(snapshot)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a version."})
		return "", uuid.Nil, false
	}
	return board, id, true
}

// versionFailed answers a version's read or copy that failed, with words.
func versionFailed(w http.ResponseWriter, r *http.Request, err error, where string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, business.ErrVersionsRefused):
		helpers.WriteForbidden(w, "Only the board's editors can open its versions.")
	case errors.Is(err, helpers.ErrNotFound):
		helpers.WriteNotFound(w, "That version isn't on this board any more.")
	case errors.Is(err, business.ErrVersionUnreadable):
		helpers.LogErrorWithContext(r.Context(), "%s unreadable version err: %+v", where, err)
		helpers.WriteRefusal(w, err)
	default:
		helpers.LogErrorWithContext(r.Context(), "%s failed err: %+v", where, err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "That version couldn't be opened. Try again."})
	}
	return true
}

// RecordBoardView POST /board/recordView - records (deduped, throttled) that the
// caller opened the board, for the "Viewed by" list. Best-effort: a failure
// never blocks the user, so it always returns success to the client.
func RecordBoardView(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	var input adapter.InputRecordBoardView
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse the body of the req", "err": err})
		return
	}
	if _, err := uuid.Parse(input.BoardId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	if err := business.RecordBoardView(ctx, input.BoardId, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid); err != nil {
		// View tracking is non-critical; log and still return success.
		helpers.LogErrorWithContext(ctx, "controllers/RecordBoardView failed err: %+v", err)
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success"})
}

// GetBoardViewers GET /board/getViewers?board_uuid= - returns the board's
// distinct viewers (most-recent first). Restricted to owner/editors.
func GetBoardViewers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	boardUUID := r.URL.Query().Get("board_uuid")
	if _, err := uuid.Parse(boardUUID); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to parse boardUUID", "err": err})
		return
	}

	pageSize, offset := parseViewerPagination(r)
	page, err := business.ListBoardViewers(ctx, boardUUID, userInfo.UserDgraphInfo.Uid, pageSize, offset)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetBoardViewers failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to get board viewers", "err": err.Error()})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": page.Viewers, "count": page.Total, "has_more": page.HasMore})
}

// parseViewerPagination reads pageSize (default 50, max 200) and pageIndex
// (default 0) from the query, returning the page size and the row offset.
func parseViewerPagination(r *http.Request) (pageSize int, offset int) {
	q := r.URL.Query()
	pageSize = helpers.SizeParam(q, "pageSize", 50, 200)
	pageIndex := 0
	if v := q.Get("pageIndex"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			pageIndex = n
		}
	}
	return pageSize, pageIndex * pageSize
}

// regexp (alphanumerics, space, underscore, hyphen) and caps the length, so a
// search string can never break the query or inject regex.
func sanitizeBoardSearch(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > 64 {
		raw = raw[:64]
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ' ', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// GetBoardList GET /board/getBoardList?pageSize=&pageIndex=&search=&editable=
// &owner=&project=|team= - returns the boards the caller can access (owned or
// shared), newest-edited first. editable=1 lists only the boards they may
// edit: a call's Present a board picker, since present_board refuses any
// other (board_not_editable). The rest only narrow that list, inside the
// query, so data.count and pageCount are the narrowed list's: owner=mine is
// the boards they made, owner=shared the rest; project=<uuid> is the boards
// linked from that project's home, archived or not, for anyone Work Access
// lets view it; team=<uuid> is the boards linked from the team's live
// projects (as the team page lists them), for anyone who may read the team
// (teamBusiness.CanReadTeam: a member, a team admin or a workspace admin).
// A project and a team at once, an unknown owner or an id that isn't one is
// a 400; a project or team that isn't there, a deleted team or one they may
// not read is a 404 with one body.
func GetBoardList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)

	q := r.URL.Query()
	pageSize := helpers.SizeParam(q, "pageSize", 30, 100)
	pageIndex := 0
	if v := q.Get("pageIndex"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			pageIndex = n
		}
	}
	search := sanitizeBoardSearch(q.Get("search"))
	filter, ok := boardListFilter(w, r, q, userInfo)
	if !ok {
		return
	}

	list, err := business.GetBoardList(ctx, userInfo.UserDgraphInfo.Uid, search, pageSize, pageIndex*pageSize, filter)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetBoardList failed err: %+v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Failed to get board list", "err": err.Error()})
		return
	}

	pageCount := uint64(1)
	if list != nil && pageSize > 0 {
		pageCount = (list.Count + uint64(pageSize) - 1) / uint64(pageSize)
		if pageCount == 0 {
			pageCount = 1
		}
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "pageCount": pageCount, "data": list})
}

// boardListFilter reads the board list's narrowing (miro-46): editable=1,
// owner=mine|shared, and project=<uuid> or team=<uuid>, checking the caller
// may read the project or team named, by the checks those routes make: Work
// Access's NeedView for a project, archived or not (its members open an
// archived project, to restore it); the team's CanReadTeam (a member, a team
// admin or a workspace admin) for a team. The filter only narrows the list
// of boards the caller may read, so a workspace admin outside a team lists
// only those of its boards they may read. An owner it doesn't know, a
// project and a team at once, or an id that isn't one is a 400. A project
// or team that isn't there, a deleted team, or one the caller may not read
// is a 404, alike, so the answer never says that one exists. caller is who
// is asking. When ok is false the answer is written.
func boardListFilter(w http.ResponseWriter, r *http.Request, q url.Values, caller userModels.UserInfo) (filter business.BoardListFilter, ok bool) {
	filter = business.BoardListFilter{Editable: q.Get("editable") == "1", Owner: q.Get("owner")}
	switch filter.Owner {
	case "", business.BoardsMine, business.BoardsShared:
	default:
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "owner is mine or shared."})
		return filter, false
	}
	project, team := q.Get("project"), q.Get("team")
	switch {
	case project != "" && team != "":
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Filter by a project or a team, not both."})
		return filter, false
	case project != "":
		id, _, ok := projectaccess.RequireID(w, r, project, workAccess.NeedView, "")
		if !ok {
			return filter, false
		}
		filter.ProjectUUID = id.String()
	case team != "":
		id, err := uuid.Parse(team)
		if err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a team."})
			return filter, false
		}
		t, err := teamBusiness.GetBasicDgraphTeamInfoByUUID(r.Context(), id.String(), caller.UserDgraphInfo.Uid)
		if err == nil && (t == nil || t.Uuid == "" || helpers.IsSoftDeleted(t.DeletedAt) || !teamBusiness.CanReadTeam(t, caller.UserPostgresInfo.IsAdmin)) {
			err = helpers.ErrNotFound
		}
		if err != nil {
			helpers.WriteReadFailure(w, r, err, "team", "controllers/GetBoardList")
			return filter, false
		}
		filter.TeamUUID = id.String()
	}
	return filter, true
}
