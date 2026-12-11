package business

// On-demand "turn discussion into tasks" — extract action items from a
// conversation (channel / DM / group) or pasted text, then let the user
// batch-approve creating them as real tasks.
//
// This is the discussion->action loop a collaboration tool needs: a thread
// says "Alice will draft the spec by Friday, and we should follow up on
// pricing" and the user one-clicks those into the tracker instead of
// copy-pasting. Read-then-approve: extraction is read-only and proposes
// tasks; nothing is created until the user confirms with a target project.
//
// Properties:
//   - Provider-agnostic via the AI service chokepoint (per-user model, rate
//     limit, circuit breaker, JSON mode).
//   - Permission-correct: the source transcript is pulled through the same
//     access-scoped helper the assistant uses, and creation goes through the
//     normal task path (project-admin enforced), so it can never do more than
//     the user could by hand.
//   - Grounded + bounded: the model uses only the supplied text and returns a
//     capped, strict-JSON array; the parser is pure and defensively validated.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	taskAdapter "github.com/akashc777/OneCamp/adapter/Task"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	commandBusiness "github.com/akashc777/OneCamp/business/Command"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	"github.com/akashc777/OneCamp/business/Import/provider"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	triageBusiness "github.com/akashc777/OneCamp/business/Triage"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	transcriptDomain "github.com/akashc777/OneCamp/domain/LiveKit"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

const (
	extractMaxTasks       = 20
	extractMaxTitleLen    = 160
	extractMaxDescLen     = 400
	extractMaxNameLen     = 120
	extractMinSourceChars = 40
	extractMaxSourceChars = 16000
	extractTranscriptMsgs = 80
)

// ProposedTask is one candidate task the model extracted (+ resolved assignee).
type ProposedTask struct {
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
	AssigneeName string `json:"assignee_name,omitempty"` // display name (resolved or as-stated)
	AssigneeUUID string `json:"assignee_uuid,omitempty"` // resolved user UUID, else empty
	Due          string `json:"due,omitempty"`           // RFC3339, else empty
	Priority     string `json:"priority,omitempty"`      // urgent|high|medium|low, or none ("")
}

// ExtractTasksResult is the proposal returned to the batch-approve UI.
type ExtractTasksResult struct {
	Enabled bool           `json:"enabled"`
	Tasks   []ProposedTask `json:"tasks"`
	Note    string         `json:"note,omitempty"`
	// ScannedCount is how many recent messages (or transcript lines) the
	// assistant looked at to produce this proposal. It powers a transparent
	// "scanned N recent messages" caption so the user understands the scope
	// (the recent window, not the whole history) without exposing any internal
	// cap. 0 for pasted-text sources (the user supplied the content directly).
	ScannedCount int `json:"scanned_count,omitempty"`
}

// taskExtractionPrompt asks for a strict JSON array of action items.
const taskExtractionPrompt = `You extract ACTION ITEMS from workspace text and turn them into tasks.
Return ONLY a JSON object (no prose, no markdown fences) of this shape:
{"tasks": [
  {
    "title": "<short imperative task title>",
    "assignee": "<person name if a specific owner is stated, else empty>",
    "due": "<YYYY-MM-DD if a deadline is stated, else empty>",
    "due_phrase": "<the words the deadline is stated in, as written ('tomorrow', 'by Friday', '3 Dec'), else empty>",
    "priority": "urgent" | "high" | "medium" | "low" | "" (empty unless the text says how urgent it is),
    "details": "<one short line of context, optional>"
  }
]}

Rules:
- Extract only CONCRETE things someone should DO (commitments, follow-ups, requests). Ignore decisions, opinions, and questions that only ask for information.
- In chat, most requests are phrased as questions: "can we get the rollback steps in before Thursday?" or "could you send the numbers?" asks for work, so it IS an action item. Title it as the work ("Add the rollback steps before Thursday").
- Use ONLY what the text says. Never invent owners, dates, or work.
- Title is a short imperative ("Draft the pricing doc"), not a sentence copied verbatim.
- Resolve relative dates against today's date if the text states one; otherwise leave "due" empty.
- Return at most 20 items. If there are no clear action items, return exactly: {"tasks": []}
- Output MUST be valid JSON. No trailing commas, no comments.`

// rawProposedTask is the model's per-item JSON shape. DuePhrase is the words
// the deadline was stated in ("by Friday"), which code counts the day from
// (dueOf). Block is the line a doc's item came from, as the model wrote it (3,
// "3" or "[3]"; docTasks.go).
type rawProposedTask struct {
	Title     string          `json:"title"`
	Assignee  string          `json:"assignee"`
	Due       string          `json:"due"`
	DuePhrase string          `json:"due_phrase"`
	Priority  string          `json:"priority"`
	Details   string          `json:"details"`
	Block     json.RawMessage `json:"block,omitempty"`
}

// ExtractActionItems proposes the action items in a conversation, a call or
// pasted text (or a doc, or a board), read-only. sourceType is one of channel
// | dm | group | meeting | text | doc | board; for text, rawText carries the
// content, for meeting, sourceID is the call room name (its transcript is
// used), and for board, sourceID is the board and rawText the outward text of
// its notes in scope, drafted only for its editors (mayDraftFromBoard, before
// anything else, as Cluster's gate).
func ExtractActionItems(ctx context.Context, userInfo *userModels.UserInfo, sourceType, sourceID, rawText string) (*ExtractTasksResult, error) {
	src := talkSource(userInfo, sourceType, sourceID, rawText)
	switch strings.ToLower(strings.TrimSpace(sourceType)) {
	case "doc":
		src = docTaskSource(userInfo, sourceID, nil)
	case "board":
		if err := mayDraftFromBoard(ctx, userInfo, sourceID); err != nil {
			return nil, err
		}
		src = boardTaskSource(rawText)
	}
	x, err := extractTasks(ctx, userInfo, src)
	if err != nil {
		return nil, err
	}
	resp := &ExtractTasksResult{Enabled: x.enabled, Note: x.note, ScannedCount: x.scanned, Tasks: make([]ProposedTask, 0, len(x.tasks))}
	for _, t := range x.tasks {
		resp.Tasks = append(resp.Tasks, t.ProposedTask)
	}
	return resp, nil
}

// talkSource is a conversation, a call's transcript or pasted text, read as
// the person may read it, at most extractMaxSourceChars of it.
func talkSource(userInfo *userModels.UserInfo, sourceType, sourceID, rawText string) taskSource {
	return taskSource{
		read: func(ctx context.Context) (string, int, error) {
			text, scanned := gatherExtractionSource(ctx, userInfo, sourceType, sourceID, rawText)
			return helpers.TruncateRunes(strings.TrimSpace(text), extractMaxSourceChars), scanned, nil
		},
		prompt:    taskExtractionPrompt,
		noun:      "Text",
		maxTokens: 1200,
		tooShort:  "There isn't enough here to pull action items from.",
		noneFound: "No clear action items found.",
	}
}

// ---------------------------------------------------------------------------
// One flow for every source
// ---------------------------------------------------------------------------

// taskSource is where action items are read from (a conversation, a call's
// transcript, pasted text, a doc) and how the model is asked about it: all
// that differs between the sources. extractTasks is the rest.
type taskSource struct {
	// read is the text the model reads, already bounded, and how many
	// messages or lines it came from. It is called only when AI is on, and
	// reads only what the person may: an error ends the extraction.
	read func(ctx context.Context) (text string, scanned int, err error)
	// prompt is the model's instructions; noun names the text in the
	// message ("Text", "Document").
	prompt, noun string
	// maxTokens bounds the model's answer.
	maxTokens int
	// tooShort and noneFound are the notes for too little to read and for
	// nothing found.
	tooShort, noneFound string
}

// extractedTask is a proposed task, with the model's item it was made from
// (a doc reads the line it names).
type extractedTask struct {
	ProposedTask
	raw rawProposedTask
}

// extraction is what extractTasks found: enabled is false when AI is off (the
// surface is hidden); note says why there are no tasks.
type extraction struct {
	enabled bool
	tasks   []extractedTask
	note    string
	scanned int
}

// extractionOn reports whether AI is on, so the surface shows: a seam for
// tests.
var extractionOn = func() bool {
	svc := ai.GetService()
	return svc != nil && svc.IsEnabled()
}

// extractionModel is the person's model, asked for only once there is enough
// to read: it spends one of their AI requests. nil when AI is off. A seam for
// tests.
var extractionModel = func(ctx context.Context, userUUID string) (ai.LLMProvider, *ai.CircuitBreaker, error) {
	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return nil, nil, nil
	}
	if err := svc.Resiliency.CheckRateLimit(ctx, userUUID); err != nil {
		return nil, nil, err
	}
	llm, cb := svc.ResolveUserModel(ctx, userUUID)
	return llm, cb, nil
}

// chatExtraction asks the model for the items as JSON: a seam for tests.
var chatExtraction = ai.ChatJSONWithRetry

// extractionNow is the time the calendar is written from: a seam for tests.
var extractionNow = time.Now

// assigneeOf resolves an owner the text names to a member: a seam for tests.
var assigneeOf = resolveAssigneeRef

// extractTasks finds the action items in a source and proposes them as tasks,
// read-only: the person's model, its rate limit and breaker, the calendar,
// the JSON answer retried until it reads, and each item made a proposed task
// (proposedTaskFrom), at most extractMaxTasks. A model that fails gives a
// note, never an error.
func extractTasks(ctx context.Context, u *userModels.UserInfo, src taskSource) (extraction, error) {
	if !extractionOn() {
		return extraction{}, nil
	}
	text, scanned, err := src.read(ctx)
	if err != nil {
		return extraction{}, err
	}
	x := extraction{enabled: true, scanned: scanned}
	if utf8.RuneCountInString(text) < extractMinSourceChars {
		x.note = src.tooShort
		return x, nil
	}
	asker := u.UserDgraphInfo.Uuid
	llm, cb, err := extractionModel(ctx, asker)
	if err != nil {
		return extraction{}, err
	}
	if llm == nil || cb == nil {
		return extraction{}, nil // AI went off: the surface is hidden
	}
	if err := cb.Allow(); err != nil {
		return extraction{}, err
	}
	// The asker's today, where they are (V-1688): UTC's day was a day behind
	// east of UTC after midnight there, and a day ahead west of it in the
	// evening. UTC only when their zone isn't known.
	loc, _ := readerZone(ctx)
	today := extractionNow().In(loc)
	user := extractionCalendar(today) + "\n\n" + src.noun + ":\n" + text
	out, err := chatExtraction(ctx, llm, cb, src.prompt, user, ai.ChatOptions{Temperature: 0.2, MaxTokens: src.maxTokens}, isValidTaskJSON)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AI/extractTasks model call failed: %v", err)
		x.note = "Couldn't read the action items just now. Try again in a moment."
		return x, nil
	}
	items, _ := decodeTaskItems(out)
	for _, it := range items {
		pt, ok := proposedTaskFrom(ctx, asker, it, today)
		if !ok {
			continue
		}
		x.tasks = append(x.tasks, extractedTask{ProposedTask: pt, raw: it})
		if len(x.tasks) >= extractMaxTasks {
			break
		}
	}
	if len(x.tasks) == 0 {
		x.note = src.noneFound
	}
	return x, nil
}

// proposedTaskFrom is one item of the model's answer as a proposed task: its
// title, details and owner's name cleaned and bounded (cleanLabel), its
// priority and due date normalised (the day counted from today, the asker's,
// where code can: dueOf), and its owner resolved to a member where one
// matches; a name that matches nobody is kept as written, for the person to
// see. ok is false for an item with no title.
func proposedTaskFrom(ctx context.Context, askerUUID string, rt rawProposedTask, today time.Time) (ProposedTask, bool) {
	title := cleanLabel(rt.Title, extractMaxTitleLen)
	if title == "" {
		return ProposedTask{}, false
	}
	pt := ProposedTask{
		Title:       title,
		Description: cleanLabel(rt.Details, extractMaxDescLen),
		Priority:    normalizeTaskPriority(rt.Priority),
		Due:         normalizeDueDate(ctx, dueOf(rt, today)),
	}
	if name := cleanLabel(rt.Assignee, extractMaxNameLen); name != "" {
		pt.AssigneeName = name
		if du, err := assigneeOf(ctx, askerUUID, name, false); err == nil && du != nil {
			pt.AssigneeUUID = du.Uuid
			if du.UserName != "" {
				pt.AssigneeName = du.UserName
			}
		}
	}
	return pt, true
}

// gatherExtractionSource returns the source text for extraction (permission
// scoped) plus the number of messages/lines it scanned. For conversations it
// reuses the same access-checked transcript helper the assistant uses; for
// "text" it returns the caller-supplied body with a scanned count of 0 (the
// user supplied the content directly, so there's nothing to disclose).
func gatherExtractionSource(ctx context.Context, userInfo *userModels.UserInfo, sourceType, sourceID, rawText string) (string, int) {
	switch strings.ToLower(strings.TrimSpace(sourceType)) {
	case "channel":
		return GetRecentConversationTranscriptWithCount(ctx, userInfo, "channel_uuid", sourceID, extractTranscriptMsgs)
	case "dm", "group":
		return GetRecentConversationTranscriptWithCount(ctx, userInfo, "chat_grp_id", sourceID, extractTranscriptMsgs)
	case "meeting", "recap":
		return gatherMeetingTranscript(ctx, userInfo, sourceID)
	default: // "text"
		return rawText, 0
	}
}

// gatherMeetingTranscript returns the formatted transcript of a call room for
// task extraction, but ONLY after verifying the requester has access to the
// surface the room maps to. Room-name shape mirrors the recap agent's delivery
// routing (deliverRecap):
//   - contains a space → DM (space-joined sorted user UUIDs)
//   - 32-char hex      → group chat (grouping id)
//   - UUID             → channel
//
// Transcripts live only as edges on a recording node, so this returns the
// full transcript of the room's most-recent recording plus the line count it
// scanned. Returns ("", 0) when the room is empty/unknown, the caller lacks
// access, or there's no transcript — the caller treats an empty/short result
// as "nothing to extract".
func gatherMeetingTranscript(ctx context.Context, userInfo *userModels.UserInfo, roomName string) (string, int) {
	roomName = strings.TrimSpace(roomName)
	// A live call's transcript is for the people connected to it (V-860).
	if roomName == "" || !meetingRoomAccessible(userInfo, roomName) ||
		!liveKitBusiness.NewestTranscriptOpenTo(ctx, roomName, userInfo.UserDgraphInfo.Uid) {
		return "", 0
	}
	lines, _, err := transcriptDomain.GetTranscriptLinesByRoom(ctx, roomName, maxRecapLines)
	if err != nil || len(lines) == 0 {
		return "", 0
	}
	nameByUID := resolveParticipantNames(ctx, lines)
	transcript, _ := formatTranscriptForRecap(lines, nameByUID)
	return transcript, len(lines)
}

// meetingRoomAccessible reports whether the user may read the transcript of a
// call room, using only their in-memory access graph (no extra queries). This
// is the same permission boundary the rest of AI enforces: a member of the
// channel or group the call belongs to, or one of the DM's two people. A
// breakout room ("<channel>~bN") belongs to its call's conversation, so a
// channel call's breakout transcripts are read by the channel's members, as
// the call's own are, and by nobody else. A meeting's call (and so a
// meeting's breakout) belongs to no conversation, and a name no call uses to
// none.
func meetingRoomAccessible(userInfo *userModels.UserInfo, roomName string) bool {
	ref, _, ok := callStateBusiness.RefOfRoom(roomName)
	if !ok {
		return false
	}
	switch ref.Kind {
	case conversationBusiness.KindDM:
		return ref.Other(userInfo.UserDgraphInfo.Uuid) != ""
	case conversationBusiness.KindGroup:
		return containsStr(accessibleGroupingIDs(userInfo), ref.ID)
	case conversationBusiness.KindChannel:
		channels, _ := getAccessibleResourceUUIDs(userInfo)
		return containsStr(channels, ref.ID)
	}
	return false
}

// decodeTaskItems reads the model's answer in any of the shapes it comes in.
// The prompt asks for {"tasks": [...]}, the one shape every provider's JSON
// mode allows. JSON mode forbids a top-level array, and before the prompt
// asked for an object, small models answered a single action item with the
// bare item object, which an array-only parser dropped: every one-request
// message came back "No clear action items found". So it also accepts a bare
// array (providers without JSON mode) and a lone item. ok is false only when
// there is no JSON of a known shape at all. Pure.
func decodeTaskItems(out string) (items []rawProposedTask, ok bool) {
	s := strings.TrimSpace(out)
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "```json"), "```"), "```")
	s = strings.TrimSpace(s)
	if open, arr := strings.IndexByte(s, '{'), strings.IndexByte(s, '['); open != -1 && (arr == -1 || open < arr) {
		obj := helpers.ExtractJSON(s, '{')
		var wrapped struct {
			Tasks *[]rawProposedTask `json:"tasks"`
		}
		if json.Unmarshal([]byte(obj), &wrapped) == nil && wrapped.Tasks != nil {
			return *wrapped.Tasks, true
		}
		var one rawProposedTask
		if json.Unmarshal([]byte(obj), &one) == nil && strings.TrimSpace(one.Title) != "" {
			return []rawProposedTask{one}, true
		}
	}
	if js := helpers.ExtractJSON(s, '['); js != "" {
		if json.Unmarshal([]byte(js), &items) == nil {
			return items, true
		}
	}
	return nil, false
}

// extractionCalendar tells the model today's date and weekday where now is
// (its zone named: "(Asia/Kolkata)", or "(UTC)" when the asker's isn't known)
// and lists the next seven days. Given only "Today is 2026-09-29", a small
// model resolved "by Friday" to a Wednesday and "before Thursday" to the day
// before; with the days written out it looks the date up instead of counting.
// Pure.
func extractionCalendar(now time.Time) string {
	return "Today is " + now.Format("Monday 2006-01-02") + " (" + now.Location().String() + "). " + UpcomingDays(now, 7) +
		" A deadline \"by\", \"before\", \"this\" or \"next\" a weekday is that day in the coming week."
}

// dueOf is the day an item is due: the day its due_phrase names ("tomorrow",
// "by Friday", "next Friday"), counted by code from today
// (commandBusiness.RelativeDay), else the date the model gave. A model counts
// the days itself and varies between runs: one gave Wednesday 2 Dec for
// "Friday" with the calendar in front of it (V-1688), and "next Friday" came
// back as a Wednesday in most of one walk's asks. A stated date ("3 Dec") and
// a phrase code doesn't count ("the Friday after next") keep the model's.
// The calendar states the code's rule for when the model gives no phrase.
// Pure.
func dueOf(rt rawProposedTask, today time.Time) string {
	if day, ok := commandBusiness.RelativeDay(rt.DuePhrase, today); ok {
		return day.Format(time.DateOnly)
	}
	return rt.Due
}

// UpcomingDays writes out the next n days with their weekdays, so a model looks
// a date up instead of counting. Every small model benchmarked for OneCamp
// Cloud (llama3.2:3b, qwen3:4b-instruct, 3 Oct 2026) turned "next Friday",
// asked on a Friday, into a Wednesday when given only today's date.
//
// n is the caller's: task extraction lists 7 so "by Friday" can only mean the
// coming one; an agent lists 14 so "next Friday" is there too. Pure.
func UpcomingDays(now time.Time, n int) string {
	var b strings.Builder
	b.WriteString("The coming days:")
	for i := 1; i <= n; i++ {
		b.WriteString(" " + now.AddDate(0, 0, i).Format("Mon 2006-01-02") + ";")
	}
	return b.String()
}

// isValidTaskJSON reports whether out holds task JSON of a known shape (an
// empty list is valid: it means "no action items"). Used as the retry-validity
// check. Pure.
func isValidTaskJSON(out string) bool {
	_, ok := decodeTaskItems(out)
	return ok
}

// normalizeDueDate is a due the model read as the RFC3339 instant a task
// keeps: a time as given, in UTC; a stated day ("2026-11-24") at its midnight
// where the reader is (readerZone), else noon UTC. "" when it is neither.
func normalizeDueDate(ctx context.Context, s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	// A stated day stays that day (V-1545): its midnight where the reader is,
	// as the app keeps a day someone picks, or noon UTC when their zone isn't
	// known (provider.Day.At(nil)). The meeting action-item path carries no
	// reader zone, so it always takes noon UTC.
	//
	// The fallback's limit: noon UTC is that day only from UTC−12 to UTC+11.
	// A reader at UTC+12 or east of it (Fiji, New Zealand, Tonga, Samoa,
	// Kiribati) whose zone isn't known sees a task due a day late. Accepted:
	// the world's zones span 26 hours, so no one instant is the same day in
	// all of them; noon UTC is the app's one choice for a day with no zone
	// (the import keeps a day the same way) and misses the fewest people; and
	// the extract and doc paths take their reader's zone (?tz=), so only a
	// caller that never says one, and the meeting path, meet it. Pinned by
	// TestAZonelessDueDayIsTheNextDayFromUTCPlus12.
	if d, ok := provider.ParseDay(s); ok {
		var at time.Time
		if loc, known := readerZone(ctx); known {
			at = d.At(loc)
		} else {
			at = d.At(nil)
		}
		return at.Format(time.RFC3339)
	}
	return ""
}

// CreateTasksFromProposals creates the chosen tasks in the target project AS
// the user, through the normal task path (Work Access checked once). Each
// task's assignee is resolved (uuid or name) and its due date set when
// present. Returns the count created, any per-task failures (best-effort;
// one bad task never aborts the batch) and how many of those made wait in
// the project's triage (work from a conversation is triage's, linear-21
// H1). Generic: works for any source.
func CreateTasksFromProposals(ctx context.Context, userInfo *userModels.UserInfo, projectUUID string, tasks []ProposedTask) (created, failed, held int, err error) {
	if len(tasks) == 0 {
		return 0, 0, 0, fmt.Errorf("no tasks to create")
	}
	projectParsed, dgraphProject, err := projectToAddTasksTo(ctx, userInfo, projectUUID)
	if err != nil {
		return 0, 0, 0, err
	}

	for _, t := range tasks {
		taskUUID, cerr := createProposedTask(ctx, userInfo, projectParsed, dgraphProject, t, strings.TrimSpace(t.Description))
		if cerr != nil {
			failed++
			continue
		}
		created++
		if arriveInTriage(ctx, "business/AI CreateTasksFromProposals", projectParsed, taskUUID, triageBusiness.FromChat,
			triageBusiness.Requester{UserUUID: &userInfo.UserPostgresInfo.Id}) {
			held++
		}
	}
	return created, failed, held, nil
}

// ProjectRefusal is a project someone may not add tasks to: there is no such
// project, they can't see it, or Work Access doesn't let them add tasks to
// it. Its words say which, as the person may be told.
type ProjectRefusal struct {
	msg string
	err error
}

func (e *ProjectRefusal) Error() string { return e.msg }

// Unwrap is Work Access's refusal, when it is one.
func (e *ProjectRefusal) Unwrap() error { return e.err }

// projectToAddTasksTo is the project (by its uuid) as the person sees it, when
// they may add tasks to it (Work Access, checked once): the one rule every
// way of making tasks from talk keeps. A ProjectRefusal for any other.
func projectToAddTasksTo(ctx context.Context, userInfo *userModels.UserInfo, projectUUID string) (uuid.UUID, *dgraphStruct.DgraphProject, error) {
	projectParsed, perr := uuid.Parse(strings.TrimSpace(projectUUID))
	if perr != nil {
		return uuid.Nil, nil, &ProjectRefusal{msg: "invalid project id"}
	}
	dgraphProject, derr := projectDomain.GetBasicDgraphProjectInfo(ctx, projectUUID, userInfo.UserDgraphInfo.Uid)
	if derr != nil || dgraphProject == nil || dgraphProject.Uuid == "" {
		return uuid.Nil, nil, &ProjectRefusal{msg: "project not found or you don't have access"}
	}
	if !dgraphProject.ReaderIsIn() {
		return uuid.Nil, nil, &ProjectRefusal{msg: "project not found or you don't have access"}
	}
	standing, serr := workAccess.Of(ctx, userInfo.UserDgraphInfo.Uuid, dgraphProject)
	if serr != nil {
		return uuid.Nil, nil, fmt.Errorf("couldn't check what you can do in project '%s': %w", dgraphProject.Name, serr)
	}
	if err := standing.Check(workAccess.NeedCreateTask); err != nil {
		return uuid.Nil, nil, &ProjectRefusal{msg: fmt.Sprintf("project '%s': %v", dgraphProject.Name, err), err: err}
	}
	return projectParsed, dgraphProject, nil
}

// createProposedTask makes one proposed task in a project the person is an
// admin of, AS them, through the normal task path: its assignee resolved (uuid
// or name; unresolved leaves it unassigned), its due date set when there is
// one. description is what the task's description holds.
func createProposedTask(ctx context.Context, userInfo *userModels.UserInfo, projectParsed uuid.UUID, dgraphProject *dgraphStruct.DgraphProject, t ProposedTask, description string) (uuid.UUID, error) {
	title := strings.TrimSpace(t.Title)
	if title == "" {
		return uuid.Nil, fmt.Errorf("a task needs a title")
	}
	// Prefer the resolved uuid; fall back to the name so "assign to John"
	// still works. Empty is unassigned.
	ref := strings.TrimSpace(t.AssigneeUUID)
	if ref == "" {
		ref = strings.TrimSpace(t.AssigneeName)
	}
	assigneeDgraph, rerr := resolveAssigneeRef(ctx, userInfo.UserDgraphInfo.Uuid, ref, false)
	if rerr != nil {
		assigneeDgraph = nil // unresolved assignee: created unassigned rather than failed
	}
	input := taskAdapter.CreateOrUpdateTaskInput{
		TaskName:        title,
		TaskDescription: description,
		Priority:        normalizeTaskPriority(t.Priority),
		Status:          "todo",
	}
	taskUUID, err := taskBusiness.CreateTask(ctx, projectParsed, userInfo, dgraphProject, assigneeDgraph, input, nil)
	if err != nil {
		return uuid.Nil, err
	}
	// The due date is a second call: CreateTask does not keep one.
	if due := strings.TrimSpace(t.Due); due != "" {
		if dt, terr := time.Parse(time.RFC3339, due); terr == nil {
			if _, _, dgTask, lerr := loadTaskForUpdate(ctx, taskUUID.String(), userInfo.UserDgraphInfo.Uuid, workAccess.NeedSetDates); lerr == nil {
				_ = taskBusiness.UpdateTaskDueDateByTaskUUID(ctx, taskUUID, &dt, dgTask, &userInfo.UserDgraphInfo)
			}
		}
	}
	return taskUUID, nil
}
