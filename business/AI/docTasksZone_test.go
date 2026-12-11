package business_test

// A day a doc states is that day where its reader is (V-1545, bughunt-1 C6;
// CR-643 F3): "Find action items" is asked from the doc with the reader's
// zone (?tz=), as "extract tasks" is, and the controller passes it on, so a
// task "by 16 Oct" read in Auckland is due 16 Oct there. Without it the day
// is kept at noon UTC, already 17 Oct at UTC+12 and east.
//
// Run: go test ./business/AI/ -run TestADocsTaskIsDueOnItsDayWhereItsReaderIs -v

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	business "github.com/akashc777/OneCamp/business/AI"
	controllers "github.com/akashc777/OneCamp/controllers/AI"
	"github.com/akashc777/OneCamp/helpers"
)

func TestADocsTaskIsDueOnItsDayWhereItsReaderIs(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	business.FakeTasksDoc(t, business.MeetingNotes, `{"tasks":[{"title":"Send the deck","assignee":"Priya","due":"2026-10-16","priority":"high","block":3}]}`)
	req := httptest.NewRequest(http.MethodPost, "/doc/ai/tasks?tz=Pacific%2FAuckland",
		strings.NewReader(`{"doc_uuid":"`+business.RecDoc+`"}`))
	req = req.WithContext(context.WithValue(req.Context(), helpers.UserInfoContextKey, *business.Member()))
	w := httptest.NewRecorder()
	controllers.FindDocActionItems(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /doc/ai/tasks answered %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Data struct {
			Tasks []struct {
				Due string `json:"due"`
			} `json:"tasks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Data.Tasks) != 1 {
		t.Fatalf("POST /doc/ai/tasks answered %s (%v)", w.Body.String(), err)
	}
	due, err := time.Parse(time.RFC3339, out.Data.Tasks[0].Due)
	if err != nil {
		t.Fatalf("the task's due %q: %v", out.Data.Tasks[0].Due, err)
	}
	if got := due.In(auckland).Format("2 Jan"); got != "16 Oct" {
		t.Errorf("a doc's \"by 16 Oct\" read in Auckland is due %s there (kept %s); want 16 Oct", got, due.UTC().Format(time.RFC3339))
	}
}
