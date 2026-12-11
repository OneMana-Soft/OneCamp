//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	chatAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Time off answers for you (calendar basecamp-37 B), over HTTP on the real
// stores: a member's DM to someone whose time off runs now gets ONE system
// line, "<first name> is away until <day>", once per DM per span; two people
// away get one line each and never a ping-pong; a guest's, a bot's and a
// group's sends get none; and a project's task list and timeline say
// due_while_away to a member, never to a guest or an API token.
func TestTimeOffRepliesOnceInADirectMessage(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	w := newDG10World(t)
	integration.MarkCalendarMoved(t, w.env.PG)
	integration.StubMqttClient(t)
	integration.SetupRedis(t)
	w.exec(`UPDATE users SET is_external = true WHERE id = $1`, w.people["cat"])
	w.addBot("dot")

	zone, _ := time.LoadLocation("Asia/Kolkata")
	today := time.Now().In(zone)
	day := func(d int) string { return today.AddDate(0, 0, d).Format("2006-01-02") }
	away := func(who string, back int) {
		t.Helper()
		makeEvent(t, w.info(who), `{"kind":"out_of_office","title":"Surgery recovery","notes":"knee",`+
			`"start":{"date":"`+day(-1)+`","zone":"Asia/Kolkata"},"end":{"date":"`+day(back)+`"}}`)
	}
	away("ben", 3)
	send := func(from, to string) {
		t.Helper()
		code, body := w.call(from, false, chatController.CreateChat, http.MethodPost, "/", nil,
			chatAdapter.ChatInfo{ToUuid: w.people[to].String(), TextHtml: "<p>lunch?</p>"})
		if from == "ana" || from == "ben" {
			if code != http.StatusOK {
				t.Fatalf("%s's DM to %s: %d %s", from, to, code, body)
			}
		}
	}

	send("ana", "ben")
	lines := w.awayLines(t)
	backDay, _ := time.Parse("2006-01-02", day(3))
	want := "ben is away until " + backDay.Format("Monday 2 January")
	if len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Fatalf("a member's DM to someone away wrote %q, want one line %q", lines, want)
	}
	for _, leak := range []string{"Surgery", "knee", "out_of_office"} {
		if strings.Contains(strings.Join(lines, " "), leak) {
			t.Errorf("the line carries %q", leak)
		}
	}
	send("ana", "ben")
	if got := w.awayLines(t); len(got) != 1 {
		t.Fatalf("a second send in the span wrote %d lines in all, want 1", len(got))
	}

	// Both away: each writes to the other several times; one line each.
	away("ana", 2)
	for i := 0; i < 3; i++ {
		send("ben", "ana")
		send("ana", "ben")
	}
	got := w.awayLines(t)
	if len(got) != 2 || strings.Count(strings.Join(got, "\n"), "ana is away until") != 1 {
		t.Fatalf("two people away wrote %q, want one line about each", got)
	}

	// A guest's and a bot's DM, and a group's message: no line.
	send("cat", "ben")
	send("dot", "ben")
	// A group names its people by their graph ids (PrepareGroupMessage), and
	// the message must really go: a refused one would prove nothing.
	var group []string
	for _, who := range []string{"ana", "ben", "cat"} {
		group = append(group, w.info(who).UserDgraphInfo.Uid)
	}
	code, body := w.call("ana", false, chatController.CreateGroupChat, http.MethodPost, "/", nil,
		chatAdapter.ChatInfo{Participants: group, TextHtml: "<p>all?</p>"})
	if code != http.StatusOK {
		t.Fatalf("the group's message: %d %s", code, body)
	}
	if got := w.awayLines(t); len(got) != 2 {
		t.Fatalf("a guest's, a bot's or a group's send wrote lines: %q", got)
	}

	// A new span is answered anew: ben's time off now runs to a later day, so
	// the next DM says that day once, and a repeat send says nothing more.
	away("ben", 6)
	send("ana", "ben")
	send("ana", "ben")
	later, _ := time.Parse("2006-01-02", day(6))
	wantLater := "ben is away until " + later.Format("Monday 2 January")
	got = w.awayLines(t)
	if len(got) != 3 || strings.Count(strings.Join(got, "\n"), wantLater) != 1 {
		t.Fatalf("ben's longer time off wrote %q, want one more line %q", got, wantLater)
	}

	// The task list and the timeline: ben's task due in his time off says so
	// to ana (a member), and to nobody reading as a guest or through a token.
	due := time.Date(today.Year(), today.Month(), today.Day(), 11, 30, 0, 0, zone).AddDate(0, 0, 1)
	w.taskAt("inside", "p", due.AddDate(0, 0, -1), due, nil, "ben")
	w.taskAt("after", "p", due, due.AddDate(0, 0, 9), nil, "ben")
	reads := map[string]func(who string, token bool) (int, string){
		"list": func(who string, token bool) (int, string) {
			return w.call(who, token, projectController.GetProjectTaskList, http.MethodGet, "/?pageSize=50&pageIndex=0", map[string]string{"project_uuid": w.p}, nil)
		},
		"timeline": func(who string, token bool) (int, string) {
			return w.call(who, token, projectController.ProjectTimeline, http.MethodGet, "/", map[string]string{"project_uuid": w.p}, nil)
		},
		// The board keeps its cards in its columns, and a column's next page
		// in that column (both tasks are to do), never in the list's rows.
		"board": func(who string, token bool) (int, string) {
			return w.call(who, token, projectController.GetProjectTaskListForKanban, http.MethodGet, "/", map[string]string{"project_uuid": w.p}, nil)
		},
		"column": func(who string, token bool) (int, string) {
			return w.call(who, token, projectController.GetProjectBoardColumn, http.MethodGet, "/?status=todo", map[string]string{"project_uuid": w.p}, nil)
		},
	}
	for name, read := range reads {
		code, body := read("ana", false)
		// WriteJSON indents its body ("key": value), so count without spaces.
		flagged := strings.Count(strings.Join(strings.Fields(body), ""), `"due_while_away":true`)
		if code != http.StatusOK || flagged != 1 {
			t.Errorf("%s for a member: %d, %d rows due while away, want 1", name, code, flagged)
		}
		for _, c := range []struct {
			who   string
			token bool
		}{{"cat", false}, {"ana", true}} {
			if _, body := read(c.who, c.token); strings.Contains(body, "due_while_away") {
				t.Errorf("%s read as %s (token %v) says due_while_away", name, c.who, c.token)
			}
		}
	}
}

// addBot adds name, a bot, to the world.
func (w *dg10World) addBot(name string) {
	w.t.Helper()
	id := uuid.New()
	w.people[name] = id
	w.exec(`INSERT INTO users (id, email_id, username, display_name, is_bot, created_at, updated_at) VALUES ($1, $2 || '@dg10.test', $2, $2, true, NOW(), NOW())`, id, name)
	w.dg.Mutate(w.t, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name,
		"user_deleted_at": "0001-01-01T00:00:00Z", "is_bot": true})
}

// info is who as the routes see them.
func (w *dg10World) info(who string) *userModels.UserInfo {
	w.t.Helper()
	ctx := context.Background()
	pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, w.people[who])
	if err != nil || pg == nil {
		w.t.Fatalf("load %s: %v", who, err)
	}
	gr, err := userDomain.GetActiveDgraphUserInfoByUUID(ctx, w.people[who].String())
	if err != nil || gr == nil {
		w.t.Fatalf("load %s's profile: %v", who, err)
	}
	return &userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr}
}

// awayLines are the words of every person.away line in the graph, with
// their facts.
func (w *dg10World) awayLines(t *testing.T) []string {
	t.Helper()
	var out struct {
		Lines []struct {
			Body   string `json:"chat_body_text"`
			System string `json:"chat_system"`
		} `json:"lines"`
	}
	raw := w.dg.Query(t, `{ lines(func: type(Chat)) @filter(has(chat_system)) { chat_body_text chat_system } }`)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("read the lines: %v", err)
	}
	var lines []string
	for _, l := range out.Lines {
		if strings.Contains(l.System, `"person.away"`) {
			lines = append(lines, l.Body+" "+l.System)
		}
	}
	return lines
}
