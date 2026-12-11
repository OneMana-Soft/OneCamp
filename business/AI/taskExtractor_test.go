package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

type fakeLLM struct{ ai.LLMProvider }

// fakedExtraction counts what an extraction asked for: the person's model
// (one of their AI requests spent) and the model's answer.
type fakedExtraction struct{ models, chats int }

// fakeExtraction makes AI on and the model answer with out, as
// ChatJSONWithRetry does: an answer that never reads as task JSON is an error.
// check, when given, sees the prompt and the message. The clock is a Tuesday,
// and Priya is a member.
func fakeExtraction(t *testing.T, out string, check func(system, user string)) *fakedExtraction {
	t.Helper()
	savedOn, savedModel, savedChat, savedNow, savedWho := extractionOn, extractionModel, chatExtraction, extractionNow, assigneeOf
	t.Cleanup(func() {
		extractionOn, extractionModel, chatExtraction, extractionNow, assigneeOf = savedOn, savedModel, savedChat, savedNow, savedWho
	})
	faked := &fakedExtraction{}
	extractionOn = func() bool { return true }
	extractionModel = func(context.Context, string) (ai.LLMProvider, *ai.CircuitBreaker, error) {
		faked.models++
		return fakeLLM{}, ai.NewCircuitBreaker(5, time.Minute), nil
	}
	chatExtraction = func(_ context.Context, _ ai.LLMProvider, _ *ai.CircuitBreaker, system, user string, _ ai.ChatOptions, valid func(string) bool) (string, error) {
		faked.chats++
		if check != nil {
			check(system, user)
		}
		if !valid(out) {
			return "", errors.New("the model's answer never read as JSON")
		}
		return out, nil
	}
	extractionNow = func() time.Time { return time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC) }
	assigneeOf = func(_ context.Context, _, name string, _ bool) (*dgraphStruct.DgraphUser, error) {
		if strings.EqualFold(name, "Priya") {
			return &dgraphStruct.DgraphUser{Uuid: "u-priya", UserName: "Priya Nair"}, nil
		}
		return nil, errors.New("no such member")
	}
	return faked
}

const standup = "Priya will send the Q4 numbers to finance by Friday, and someone should book the room for the offsite."

// extractFromText is "turn discussion into tasks" on pasted text.
func extractFromText(t *testing.T, text string) *ExtractTasksResult {
	t.Helper()
	res, err := ExtractActionItems(context.Background(), member(), "text", "", text)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Each item becomes a proposed task: an item with no title is dropped, the
// owner is resolved to a member (or kept as written), the due date is the end
// of that working day and the priority the words name, or none (UX-PROJECTS-H1-BE).
func TestTheModelsItemsBecomeProposedTasks(t *testing.T) {
	fakeExtraction(t, "```json\n"+`[
      {"title": "Draft the pricing doc", "assignee": "Priya", "due": "2026-07-03", "priority": "high", "details": "for the launch"},
      {"title": "  ", "assignee": "Bob"},
      {"title": "Follow up on vendor contract", "assignee": "Alice", "priority": "weird"}
    ]`+"\n```", func(system, user string) {
		if system != taskExtractionPrompt || !strings.Contains(user, "Text:\n"+standup) || !strings.Contains(user, "Fri 2026-10-16") {
			t.Errorf("asked with %q", user)
		}
	})
	res := extractFromText(t, standup)
	if !res.Enabled || len(res.Tasks) != 2 || res.Note != "" {
		t.Fatalf("got %+v", res)
	}
	want := []ProposedTask{
		{Title: "Draft the pricing doc", Description: "for the launch", AssigneeName: "Priya Nair", AssigneeUUID: "u-priya", Due: "2026-07-03T12:00:00Z", Priority: dgraphStruct.TASK_PRIORITY_HIGH},
		{Title: "Follow up on vendor contract", AssigneeName: "Alice"},
	}
	for i := range want {
		if res.Tasks[i] != want[i] {
			t.Errorf("task %d: got %+v, want %+v", i, res.Tasks[i], want[i])
		}
	}
}

// A title is cleaned and bounded the same way whatever it came from (batch 16
// audit: the two flows had drifted): one line, no control characters, at most
// extractMaxTitleLen characters and never a character cut in half. A board
// label once cut a title at 120 bytes, mid-character.
func TestATitleIsCleanedTheSameWayFromEverySource(t *testing.T) {
	title := "aa\t" + strings.Repeat("€", 200) + "\u0007\nend"
	out := `{"tasks":[{"title":` + quote(title) + `,"details":` + quote(strings.Repeat("é ", 300)) + `,"assignee":" Priya ","block":3}]}`

	fakeExtraction(t, out, nil)
	fromText := extractFromText(t, standup).Tasks
	fakeTasksDoc(t, meetingNotes, out)
	fromDoc, err := ExtractDocActionItems(context.Background(), member(), recDoc)
	if err != nil || len(fromText) != 1 || len(fromDoc.Tasks) != 1 {
		t.Fatalf("text %+v, doc %+v %v", fromText, fromDoc, err)
	}
	got := fromText[0]
	if fromDoc.Tasks[0].ProposedTask != got {
		t.Errorf("the sources disagree:\n text %+v\n doc  %+v", got, fromDoc.Tasks[0].ProposedTask)
	}
	if n := utf8.RuneCountInString(got.Title); n != extractMaxTitleLen || !utf8.ValidString(got.Title) || got.Title != "aa "+strings.Repeat("€", extractMaxTitleLen-3) {
		t.Errorf("title of %d characters: %q", n, got.Title)
	}
	if n := utf8.RuneCountInString(got.Description); n > extractMaxDescLen || n < extractMaxDescLen-1 || strings.HasSuffix(got.Description, " ") {
		t.Errorf("details of %d characters: %q", n, got.Description)
	}
	if got.AssigneeUUID != "u-priya" {
		t.Errorf("owner: %+v", got)
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// No more than extractMaxTasks tasks come back, whatever the model returns.
func TestNoMoreThanTwentyTasksAreProposed(t *testing.T) {
	items := make([]string, extractMaxTasks+5)
	for i := range items {
		items[i] = `{"title":"t"}`
	}
	fakeExtraction(t, `{"tasks":[`+strings.Join(items, ",")+`]}`, nil)
	if got := extractFromText(t, standup); len(got.Tasks) != extractMaxTasks {
		t.Errorf("got %d tasks", len(got.Tasks))
	}
}

// Too little to read is said without asking for the person's model, so it
// spends none of their AI requests.
func TestTooLittleToReadAsksNoModel(t *testing.T) {
	faked := fakeExtraction(t, `{"tasks":[]}`, nil)
	if res := extractFromText(t, "  Sounds good.  "); !res.Enabled || res.Note != "There isn't enough here to pull action items from." || faked.models != 0 || faked.chats != 0 {
		t.Errorf("got %+v, model asked for %d times", res, faked.models)
	}
}

// A model that never answers in JSON gives a note, not an error; nothing found
// says so; AI off hides the surface and asks nothing.
func TestWhatTheExtractionSaysWhenThereAreNoTasks(t *testing.T) {
	fakeExtraction(t, "There are no tasks here.", nil)
	if res := extractFromText(t, standup); !res.Enabled || len(res.Tasks) != 0 || res.Note != "Couldn't read the action items just now. Try again in a moment." {
		t.Errorf("a failed model: %+v", res)
	}
	fakeExtraction(t, `{"tasks":[]}`, nil)
	if res := extractFromText(t, standup); res.Note != "No clear action items found." {
		t.Errorf("nothing found: %+v", res)
	}
	faked := fakeExtraction(t, `{"tasks":[]}`, nil)
	extractionOn = func() bool { return false }
	if res := extractFromText(t, standup); res.Enabled || res.Note != "" || faked.models != 0 {
		t.Errorf("AI off: %+v", res)
	}
}

// A doc asked for through "turn discussion into tasks" is read as a doc: its
// numbered lines, with the doc's own prompt.
func TestADocIsReadAsADocWhereverItIsAskedFor(t *testing.T) {
	fakeTasksDoc(t, meetingNotes, `{"tasks":[{"title":"Send the deck","assignee":"Priya","block":3}]}`)
	res, err := ExtractActionItems(context.Background(), member(), "doc", recDoc, "")
	if err != nil || len(res.Tasks) != 1 || res.Tasks[0].AssigneeUUID != "u-priya" || res.ScannedCount != 4 {
		t.Errorf("got %+v %v", res, err)
	}
}

func TestNormalizeDueDate(t *testing.T) {
	ctx := context.Background()
	if got := normalizeDueDate(ctx, ""); got != "" {
		t.Fatalf("empty should stay empty, got %q", got)
	}
	if got := normalizeDueDate(ctx, "nonsense"); got != "" {
		t.Fatalf("unparseable should be empty, got %q", got)
	}
	got := normalizeDueDate(ctx, "2026-07-03")
	want := time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if got != want {
		t.Fatalf("a day with no zone known should be noon UTC, got %q want %q", got, want)
	}
	// RFC3339 passes through (normalized to UTC).
	if got := normalizeDueDate(ctx, "2026-07-03T09:30:00Z"); got != "2026-07-03T09:30:00Z" {
		t.Fatalf("RFC3339 should pass through, got %q", got)
	}
}

// TestMeetingRoomAccessible covers the pure permission boundary for pulling a
// call room's transcript: channel/group membership (from the access graph)
// and DM participation (the requester must be one of the room's two UUIDs).
func TestMeetingRoomAccessible(t *testing.T) {
	me := uuid.New()
	peer := uuid.New()
	stranger := uuid.New()

	channelUUID := uuid.New().String()               // hyphenated UUID → channel room
	groupID := "abcdef0123456789abcdef0123456789"    // 32-char hex, no hyphen → group room
	otherGroup := "00112233445566778899aabbccddeeff" // group the user isn't in

	// User is in channelUUID and groupID.
	user := makeUser(me, []string{channelUUID}, nil, []string{groupID})

	cases := []struct {
		name string
		room string
		want bool
	}{
		{"channel member", channelUUID, true},
		{"channel non-member", uuid.New().String(), false},
		{"group member", groupID, true},
		{"group non-member", otherGroup, false},
		{"dm participant (self first)", me.String() + " " + peer.String(), true},
		{"dm participant (self second)", peer.String() + " " + me.String(), true},
		{"dm non-participant", peer.String() + " " + stranger.String(), false},
		{"dm that isn't one (three people)", me.String() + " " + peer.String() + " " + stranger.String(), false},
		{"a meeting's room, which no conversation holds", "meet-" + uuid.New().String(), false},
		// A breakout room's transcripts are its call's: a channel call's
		// breakouts are read by the channel's members and nobody else.
		{"a breakout of my channel's call", channelUUID + "~b2", true},
		{"a breakout of a channel I'm not in", uuid.New().String() + "~b1", false},
		{"a meeting's breakout, which no conversation holds", "meet-" + uuid.New().String() + "~b1", false},
		{"empty room", "", false},
		{"whitespace room", "   ", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := meetingRoomAccessible(user, tc.room); got != tc.want {
				t.Fatalf("meetingRoomAccessible(%q) = %v, want %v", tc.room, got, tc.want)
			}
		})
	}
}

// A request in chat is usually a question ("can we get X in by Thursday?").
// The prompt once told the model to ignore questions, and a message asking for
// work came back with "No clear action items found".
func TestTaskExtractionPromptKeepsRequestsPhrasedAsQuestions(t *testing.T) {
	if !strings.Contains(taskExtractionPrompt, "phrased as questions") {
		t.Fatal("the extraction prompt must say a request phrased as a question is an action item")
	}
	if strings.Contains(taskExtractionPrompt, "opinions, and questions.") {
		t.Fatal("the extraction prompt must not tell the model to ignore every question")
	}
}

// JSON mode (response_format json_object) forbids a top-level array, so the
// answer comes back as an object. Before the prompt asked for {"tasks": [...]},
// a single action item came back as the bare item and was dropped.
func TestTheModelsAnswerIsReadInEveryShape(t *testing.T) {
	cases := map[string]struct {
		raw   string
		want  []string
		valid bool
	}{
		"wrapped":       {`{"tasks": [{"title": "Add the rollback steps"}, {"title": "Send the numbers"}]}`, []string{"Add the rollback steps", "Send the numbers"}, true},
		"wrapped empty": {`{"tasks": []}`, nil, true},
		"lone item":     {`{"title": "Send the Q4 numbers to finance", "due": "2026-10-02"}`, []string{"Send the Q4 numbers to finance"}, true},
		"bare array":    {`[{"title": "Draft the spec"}]`, []string{"Draft the spec"}, true},
		"fenced":        {"```json\n{\"tasks\": [{\"title\": \"Book the room\"}]}\n```", []string{"Book the room"}, true},
		"a doc's line":  {`{"title": "Send the deck", "block": "[3]"}`, []string{"Send the deck"}, true},
		"other object":  {`{"answer": "none"}`, nil, false},
		"prose":         {"There are no tasks here.", nil, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := isValidTaskJSON(c.raw); got != c.valid {
				t.Fatalf("isValidTaskJSON = %v, want %v", got, c.valid)
			}
			got, _ := decodeTaskItems(c.raw)
			if len(got) != len(c.want) {
				t.Fatalf("got %d tasks %+v, want %v", len(got), got, c.want)
			}
			for i := range got {
				if got[i].Title != c.want[i] {
					t.Fatalf("task %d = %q, want %q", i, got[i].Title, c.want[i])
				}
			}
		})
	}
}

func TestTaskExtractionPromptAsksForAnObject(t *testing.T) {
	if !strings.Contains(taskExtractionPrompt, `{"tasks": [`) {
		t.Fatal("JSON mode forbids a top-level array; the prompt must ask for {\"tasks\": [...]}")
	}
}

func TestExtractionCalendar(t *testing.T) {
	now := time.Date(2026, 9, 29, 9, 0, 0, 0, time.UTC) // a Tuesday
	got := extractionCalendar(now)
	for _, want := range []string{"Today is Tuesday 2026-09-29", "Thu 2026-10-01", "Fri 2026-10-02", "Tue 2026-10-06"} {
		if !strings.Contains(got, want) {
			t.Fatalf("calendar %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "Wed 2026-10-07") {
		t.Fatalf("calendar runs past seven days: %q", got)
	}
}

// Ask AI's tools set due dates, so its prompt carries the calendar; a plain
// answer does not need one.
func TestAskAIPromptCarriesTheCalendarWithTools(t *testing.T) {
	got := askAIDatePrompt(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC))
	for _, want := range []string{"Today is Saturday 2026-10-03", "Fri 2026-10-09", "Fri 2026-10-16"} {
		if !strings.Contains(got, want) {
			t.Errorf("date prompt lacks %q: %s", want, got)
		}
	}
	if strings.Contains(AskAISystemPrompt(false), "The coming days:") {
		t.Error("a prompt without tools needs no calendar")
	}
}

// relativeNotes are notes whose deadlines are said relative to today.
const relativeNotes = "Priya sends the deck tomorrow, and Sam books the room by Friday for the offsite."

// extractAt is "turn discussion into tasks" on relativeNotes for a reader in
// zone ("" when their app said none) at now, the model answering answer; it
// returns the proposed tasks and the calendar the model was given.
func extractAt(t *testing.T, zone string, now time.Time, answer string) (tasks []ProposedTask, calendar string) {
	t.Helper()
	fakeExtraction(t, answer, func(_, user string) { calendar = user })
	extractionNow = func() time.Time { return now }
	res, err := ExtractActionItems(WithReaderZone(context.Background(), zone), member(), "text", "", relativeNotes)
	if err != nil {
		t.Fatal(err)
	}
	return res.Tasks, calendar
}

// A relative due date is the asker's day, not UTC's (V-1688). The model reads
// the calendar where the asker is, and the day a phrase names ("tomorrow",
// "by Friday") is counted by code from that today, whatever date the model
// wrote: at 00:47 IST on 1 Dec "tomorrow" became 1 Dec (UTC's calendar), and
// a "Friday" came back as 2 Dec, a Wednesday. 1 Dec 2026 is a Tuesday. A day
// is kept at its midnight where the reader is, or noon UTC with no zone.
func TestARelativeDueDateIsTheAskersDayNotUTCs(t *testing.T) {
	for _, c := range []struct {
		name, zone, now, today string
		// the dates the model wrote for "tomorrow" and "by Friday": a model
		// counting from UTC's day, or guessing
		tomorrowSaid, fridaySaid string
		// the due instants the two tasks keep
		tomorrow, friday string
	}{
		{"IST just after midnight, UTC still on the day before", "Asia/Kolkata", "2026-11-30T19:17:00Z", "Today is Tuesday 2026-12-01 (Asia/Kolkata).",
			"2026-12-01", "2026-12-04", "2026-12-02T00:00:00+05:30", "2026-12-04T00:00:00+05:30"},
		{"IST late evening, the same day in UTC: nothing moves a day on", "Asia/Kolkata", "2026-12-01T18:00:00Z", "Today is Tuesday 2026-12-01 (Asia/Kolkata).",
			"", "2026-12-02", "2026-12-02T00:00:00+05:30", "2026-12-04T00:00:00+05:30"},
		{"Los Angeles late evening, UTC already on the next day", "America/Los_Angeles", "2026-12-02T07:30:00Z", "Today is Tuesday 2026-12-01 (America/Los_Angeles).",
			"2026-12-03", "2026-12-02", "2026-12-02T00:00:00-08:00", "2026-12-04T00:00:00-08:00"},
		{"Pago Pago (UTC-11) late evening, UTC well into the next day", "Pacific/Pago_Pago", "2026-12-02T10:30:00Z", "Today is Tuesday 2026-12-01 (Pacific/Pago_Pago).",
			"2026-12-03", "2026-12-02", "2026-12-02T00:00:00-11:00", "2026-12-04T00:00:00-11:00"},
		{"a name that isn't a zone is UTC", "Mars/Olympus_Mons", "2026-11-30T19:17:00Z", "Today is Monday 2026-11-30 (UTC).",
			"", "2026-12-02", "2026-12-01T12:00:00Z", "2026-12-04T12:00:00Z"},
		{"no zone is UTC", "", "2026-11-30T19:17:00Z", "Today is Monday 2026-11-30 (UTC).",
			"2026-12-02", "", "2026-12-01T12:00:00Z", "2026-12-04T12:00:00Z"},
		{"UTC+14 has its own day", "Pacific/Kiritimati", "2026-12-01T18:00:00Z", "Today is Wednesday 2026-12-02 (Pacific/Kiritimati).",
			"2026-12-02", "2026-12-02", "2026-12-03T00:00:00+14:00", "2026-12-04T00:00:00+14:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, c.now)
			if err != nil {
				t.Fatal(err)
			}
			answer := `{"tasks": [` +
				`{"title": "Send the deck", "due": "` + c.tomorrowSaid + `", "due_phrase": "tomorrow"},` +
				`{"title": "Book the room", "due": "` + c.fridaySaid + `", "due_phrase": "by Friday"}]}`
			tasks, calendar := extractAt(t, c.zone, now, answer)
			if !strings.Contains(calendar, c.today) {
				t.Errorf("the model's calendar should say %q: %q", c.today, calendar)
			}
			if len(tasks) != 2 {
				t.Fatalf("got %+v", tasks)
			}
			if tasks[0].Due != c.tomorrow || tasks[1].Due != c.friday {
				t.Errorf("tomorrow is due %q (want %q), by Friday %q (want %q)", tasks[0].Due, c.tomorrow, tasks[1].Due, c.friday)
			}
		})
	}
}

// Only a phrase code can count is counted: the walker's bare "Friday" that
// came back as Wednesday 2 Dec is Friday 4 Dec, while a stated date ("3 Dec"),
// a phrase code doesn't count ("the Friday after next") and a date with no
// phrase stay as the model gave them. 23:30 IST on Tuesday 1 Dec.
func TestOnlyARelativePhraseIsCountedByCode(t *testing.T) {
	answer := `{"tasks": [` +
		`{"title": "Send the deck", "due": "2026-12-02", "due_phrase": "Friday"},` +
		`{"title": "Book the room", "due": "2026-12-03", "due_phrase": "3 Dec"},` +
		`{"title": "Plan the offsite", "due": "2026-12-11", "due_phrase": "the Friday after next"},` +
		`{"title": "Send the minutes", "due": "2026-12-02"}]}`
	tasks, _ := extractAt(t, "Asia/Kolkata", time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC), answer)
	want := []string{"2026-12-04T00:00:00+05:30", "2026-12-03T00:00:00+05:30", "2026-12-11T00:00:00+05:30", "2026-12-02T00:00:00+05:30"}
	if len(tasks) != len(want) {
		t.Fatalf("got %+v", tasks)
	}
	for i, w := range want {
		if tasks[i].Due != w {
			t.Errorf("%s: due %q, want %q", tasks[i].Title, tasks[i].Due, w)
		}
	}
}

// "next Friday" is counted by code from the asker's today, whatever date the
// model wrote: the whiteboard's drafts of "Maya to cut the launch video next
// Friday" came back as Wednesday 9 or 16 Dec and Tuesday 15 Dec. It is the
// first Friday after today, as "by Friday" is: the next day when asked on a
// Thursday, a week on when asked on a Friday.
func TestNextWeekdayIsCountedByCodeNotTheModel(t *testing.T) {
	for _, c := range []struct{ zone, now, said, want string }{
		{"Asia/Kolkata", "2026-12-03T15:27:04Z", "2026-12-09", "2026-12-04T00:00:00+05:30"},       // Thursday 20:57
		{"Pacific/Pago_Pago", "2026-12-05T09:13:32Z", "2026-12-09", "2026-12-11T00:00:00-11:00"},  // Friday 22:13, Saturday in UTC
		{"Asia/Kolkata", "2026-12-05T09:34:09Z", "2026-12-16", "2026-12-11T00:00:00+05:30"},       // Saturday 15:04
		{"Pacific/Kiritimati", "2026-12-05T10:01:30Z", "2026-12-15", "2026-12-11T00:00:00+14:00"}, // Sunday 00:01, Saturday in UTC
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		answer := `{"tasks": [{"title": "Cut the launch video", "due": "` + c.said + `", "due_phrase": "next Friday"}]}`
		tasks, _ := extractAt(t, c.zone, now, answer)
		if len(tasks) != 1 || tasks[0].Due != c.want {
			t.Errorf("%s at %s, the model saying %s: got %+v, want due %s", c.zone, c.now, c.said, tasks, c.want)
		}
	}
}

// Every source asks the model for the words a deadline was said in, so code,
// not the model, counts the day they name.
func TestEveryTaskPromptAsksForTheDeadlinesWords(t *testing.T) {
	for name, prompt := range map[string]string{"text": taskExtractionPrompt, "board": boardTaskPrompt, "doc": docTaskExtractionPrompt} {
		if !strings.Contains(prompt, `"due_phrase"`) {
			t.Errorf("the %s prompt doesn't ask for due_phrase", name)
		}
	}
}
