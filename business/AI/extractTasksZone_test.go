package business_test

// "Tomorrow" is the asker's tomorrow when tasks are drawn from a board, a
// channel, a call or pasted text (V-1688; CR-731 F2): the app asks POST
// /ai/extract-tasks with the reader's zone (?tz=), and the controller passes
// it on, so the model's calendar is the reader's and the day "tomorrow" names
// is counted from the reader's today. Asked at 00:47 IST on Tuesday 1 Dec
// (19:17 UTC on Monday 30 Nov), "tomorrow" is Wednesday 2 Dec in Kolkata;
// without the zone it is counted from UTC's Monday and kept as 1 Dec.
// The twin of docTasksZone_test.go, for the other extraction route.
//
// Run: go test ./business/AI/ -run TestAnExtractedTomorrowIsTheAskersTomorrow -v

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

func TestAnExtractedTomorrowIsTheAskersTomorrow(t *testing.T) {
	var calendar string
	// The model counts from UTC's day, as it did on 1 Dec: "tomorrow" is 1 Dec.
	business.FakeExtractionAt(t, `{"tasks":[{"title":"Send the deck","due":"2026-12-01","due_phrase":"tomorrow"}]}`,
		time.Date(2026, 11, 30, 19, 17, 0, 0, time.UTC), func(user string) { calendar = user })
	req := httptest.NewRequest(http.MethodPost, "/ai/extract-tasks?tz=Asia%2FKolkata",
		strings.NewReader(`{"source_type":"text","text":"Priya sends the deck tomorrow, and Sam books the room by Friday for the offsite."}`))
	req = req.WithContext(context.WithValue(req.Context(), helpers.UserInfoContextKey, *business.Member()))
	w := httptest.NewRecorder()
	controllers.ExtractTasks(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /ai/extract-tasks answered %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(calendar, "Today is Tuesday 2026-12-01 (Asia/Kolkata).") {
		t.Errorf("the model's calendar should be the reader's, in Kolkata (Asia/Kolkata): %q", calendar)
	}
	var out struct {
		Data struct {
			Tasks []struct {
				Due string `json:"due"`
			} `json:"tasks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Data.Tasks) != 1 {
		t.Fatalf("POST /ai/extract-tasks answered %s (%v)", w.Body.String(), err)
	}
	if got := out.Data.Tasks[0].Due; got != "2026-12-02T00:00:00+05:30" {
		t.Errorf("\"tomorrow\" asked at 00:47 IST on Tue 1 Dec is due %q; want 2026-12-02T00:00:00+05:30", got)
	}
}
