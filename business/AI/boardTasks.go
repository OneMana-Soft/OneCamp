package business

// Action items from a board's themes (claude-boards-02). The client sends the outward text of the notes in scope (a
// selection, a frame or the whole board; private notes never leave the tab), grouped under their themes when the board
// has been clustered, and the person approves the drafts in one list (CreateTasksFromProposals). The server reads
// nothing of the board but whether the person may edit it, and writes nothing until the drafts are approved.

import (
	"context"
	"net/http"
	"strings"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// boardEditable is boardBusiness.EditableBy (CanEdit, the rule Cluster's and Ask about this' gate applies): a seam
// for tests.
var boardEditable = boardBusiness.EditableBy

// boardTaskPrompt asks for the next steps a board's themes call for, as the same JSON object every source answers.
const boardTaskPrompt = `You turn a whiteboard's notes into ACTION ITEMS: the next steps its themes call for, as tasks.
The notes come grouped under their themes ("## <theme>" lines, then "- <note>" lines) when the board has been clustered, else as one list.
Return ONLY a JSON object (no prose, no markdown fences) of this shape:
{"tasks": [
  {
    "title": "<short imperative task title>",
    "assignee": "<the person a note names as doing it, else empty>",
    "due": "<YYYY-MM-DD if a note states a deadline, else empty>",
    "due_phrase": "<the words a note states the deadline in, as written ('tomorrow', 'by Friday', '3 Dec'), else empty>",
    "priority": "urgent" | "high" | "medium" | "low" | "" (empty unless a note says how urgent it is),
    "details": "<the theme it comes from, and one short line of why>"
  }
]}

Rules:
- Propose the concrete things someone should DO about each theme. A note that states a problem or an idea becomes the step that acts on it ("Signup copy confuses people" becomes "Rewrite the signup copy"). Skip praise, and questions that ask for nothing.
- One task per piece of work, at most 3 for a theme. Never repeat a task under two themes.
- The assignee is a person a note names as the owner ("@Priya", "Priya:", "Priya to ..."). Never guess an owner.
- Resolve relative dates against today's date. Never invent a deadline.
- Title is a short imperative ("Rewrite the signup copy"), not a note copied verbatim.
- Return at most 20 items. If nothing calls for action, return exactly: {"tasks": []}
- Output MUST be valid JSON. No trailing commas, no comments.`

// errNotABoardEditor refuses a draft to anyone who can't edit the board.
var errNotABoardEditor = ai.ForPeople(http.StatusForbidden, "Only people who can edit this board can draft tasks from it.")

// mayDraftFromBoard lets on the board's editors and owner only (CanEdit), as Cluster's gate does: anyone else, a
// board that isn't there to them and an id that is no board's are refused in the same words, with Cluster's 403; a
// graph that can't say is a try-again. It reads the board's access and nothing else.
func mayDraftFromBoard(ctx context.Context, userInfo *userModels.UserInfo, boardID string) error {
	id, err := uuid.Parse(strings.TrimSpace(boardID))
	if err != nil {
		return errNotABoardEditor
	}
	editable, err := boardEditable(ctx, id.String(), userInfo.UserDgraphInfo.Uuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AI mayDraftFromBoard couldn't check board %s: %v", id, err)
		return ai.ForPeople(http.StatusServiceUnavailable, "Couldn't check this board just now. Try again in a moment.")
	}
	if !editable {
		return errNotABoardEditor
	}
	return nil
}

// boardTaskSource is the outward text of a board's notes in scope, as the client sent it, at most
// extractMaxSourceChars of it, read with the board's prompt.
func boardTaskSource(rawText string) taskSource {
	return taskSource{
		read: func(context.Context) (string, int, error) {
			return helpers.TruncateRunes(strings.TrimSpace(rawText), extractMaxSourceChars), 0, nil
		},
		prompt:    boardTaskPrompt,
		noun:      "Board",
		maxTokens: 1200,
		tooShort:  "There aren't enough notes here to draft tasks from.",
		noneFound: "No clear next steps in these notes.",
	}
}
