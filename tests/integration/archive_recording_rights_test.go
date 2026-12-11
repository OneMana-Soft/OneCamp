//go:build integration
// +build integration

package integration_test

// Settings > Archive restores a recording, and lists it, only for a workspace
// admin its own restore would let bring it back (CODE-REVIEWER-888 N1, MAIN
// 9 Dec 2026): one in its channel or its conversation (in a direct
// conversation, its starter or a workspace admin in it: an admin in it), or
// one who may change the event its call was for. The restore brought back any
// recording by its key, so an admin outside a direct conversation could undo
// what its starter had deleted, and the list showed them its key.
//
// End to end over the real graph and the archive's own handlers, as the
// router chains them behind the admin gate. An admin outside a recording's
// place is answered as for a key that names nothing (404 not_in_archive, the
// same words), its batch restores nothing, and its list never shows it.
//
// Run: go test -tags=integration ./tests/integration/ -run TestTheArchiveRestoresARecordingOnlyForAnAdminInItsPlace -v

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	archiveController "github.com/akashc777/OneCamp/controllers/Archive"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestTheArchiveRestoresARecordingOnlyForAnAdminInItsPlace(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	// The calendar's one store answers at once: a fresh database has nothing
	// to move.
	integration.MarkCalendarMoved(t, env.PG)

	key := func() string { return "EG_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }
	dmKey, groupKey, opsKey, allKey, eventKey, nothingKey := key(), key(), key(), key(), key(), key()
	anaEventKey, guestEventKey := key(), key()

	// Ana is a workspace admin in a direct conversation with Ben, who started
	// its recording; Cleo is a workspace admin outside it. Ana, Ben and Dev
	// are a group; Ben and Dev are #ops; Ana and Cleo are #all. One recording
	// was of a calendar event's call that neither admin may change (its event
	// names nothing here). Two were of real events' calls, both started by
	// Ben (CODE-REVIEWER-898 item 2): Ana's review, which Ana organised, so
	// she may change it; and Ben's planning, where Ana is a guest Ben doesn't
	// let change it, so she may only read it. Cleo is on neither.
	anaID, benID, cleoID, devID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	started, ended, deleted := time.Now().Add(-3*time.Hour), time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	for name, id := range map[string]uuid.UUID{"ana": anaID, "ben": benID, "cleo": cleoID} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"-"+id.String()[:8]+"@example.test", name+id.String()[:4], name); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	anaEvent := integration.InsertStoreEvent(t, env.PG, integration.StoreEvent{By: anaID, Title: "Ana's review", Start: started, End: ended})
	guestEvent := integration.InsertStoreEvent(t, env.PG, integration.StoreEvent{By: benID, Title: "Ben's planning", Start: started, End: ended})
	if _, err := env.PG.Exec(`INSERT INTO event_attendees (event_id, user_id) VALUES ($1, $2)`, guestEvent, anaID); err != nil {
		t.Fatalf("Ana as a guest of Ben's planning: %v", err)
	}
	rec := func(blank, egress, starter string, home map[string]any) map[string]any {
		r := map[string]any{"uid": "_:" + blank, "dgraph.type": "Recording", "recording_egress_id": egress,
			"recording_stared_at": started, "recording_ended_at": ended, "recording_deleted_at": deleted,
			"recording_obj_key": "recordings/" + egress + ".mp4", "recording_started_by": map[string]any{"uid": "_:" + starter}}
		for edge, to := range home {
			r[edge] = to
		}
		return r
	}
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:ana", "dgraph.type": "User", "user_uuid": anaID.String(), "user_name": "Ana"},
		{"uid": "_:ben", "dgraph.type": "User", "user_uuid": benID.String(), "user_name": "Ben"},
		{"uid": "_:cleo", "dgraph.type": "User", "user_uuid": cleoID.String(), "user_name": "Cleo"},
		{"uid": "_:dev", "dgraph.type": "User", "user_uuid": devID.String(), "user_name": "Dev"},
		{"uid": "_:dm", "dgraph.type": "Dm", "dm_grouping_id": helpers.GetGroupingId(anaID.String(), benID.String()),
			"dm_participants": []map[string]any{{"uid": "_:ana"}, {"uid": "_:ben"}},
			"dm_recording":    []map[string]any{rec("dmrec", dmKey, "ben", map[string]any{"recording_dm": map[string]any{"uid": "_:dm"}})}},
		{"uid": "_:grp", "dgraph.type": "Dm", "dm_grouping_id": uuid.NewString(),
			"dm_participants": []map[string]any{{"uid": "_:ana"}, {"uid": "_:ben"}, {"uid": "_:dev"}},
			"dm_recording":    []map[string]any{rec("grprec", groupKey, "dev", map[string]any{"recording_dm": map[string]any{"uid": "_:grp"}})}},
		{"uid": "_:ops", "dgraph.type": "Channel", "ch_uuid": uuid.NewString(), "ch_name": "ops",
			"ch_members":   []map[string]any{{"uid": "_:ben"}, {"uid": "_:dev"}},
			"ch_recording": []map[string]any{rec("opsrec", opsKey, "ben", map[string]any{"recording_channel": map[string]any{"uid": "_:ops"}})}},
		{"uid": "_:all", "dgraph.type": "Channel", "ch_uuid": uuid.NewString(), "ch_name": "all",
			"ch_members":   []map[string]any{{"uid": "_:ana"}, {"uid": "_:cleo"}},
			"ch_recording": []map[string]any{rec("allrec", allKey, "ana", map[string]any{"recording_channel": map[string]any{"uid": "_:all"}})}},
		rec("evrec", eventKey, "ben", map[string]any{"recording_event": uuid.NewString()}),
		rec("anaevrec", anaEventKey, "ben", map[string]any{"recording_event": anaEvent.String()}),
		rec("guestevrec", guestEventKey, "ben", map[string]any{"recording_event": guestEvent.String()}),
	})

	person := func(id uuid.UUID, uid string, admin bool) userModels.UserInfo {
		var u userModels.UserInfo
		u.UserPostgresInfo.Id = id
		u.UserPostgresInfo.IsAdmin = admin
		u.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uid, Uuid: id.String()}
		return u
	}
	ana, cleo := person(anaID, uids["ana"], true), person(cleoID, uids["cleo"], true)

	// viaToken, when set, is the API token the calls act through.
	viaToken := ""
	call := func(who userModels.UserInfo, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx := context.WithValue(req.Context(), helpers.UserInfoContextKey, who)
				if viaToken != "" {
					ctx = context.WithValue(ctx, helpers.ApiTokenIDContextKey, viaToken)
				}
				next.ServeHTTP(w, req.WithContext(ctx))
			})
		})
		r.Use(customMiddleware.VerifyAdminAuthOnlyPostgres)
		r.Get("/admin/archive/recent-items/{entityType}", archiveController.HandleGetRecentArchivedItems)
		r.Post("/admin/archive/restore", archiveController.HandleRestore)
		r.Get("/admin/archive/stats", archiveController.HandleGetStats)
		var payload bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&payload).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, &payload))
		return rec
	}
	listed := func(who userModels.UserInfo) []string {
		t.Helper()
		rec := call(who, http.MethodGet, "/admin/archive/recent-items/recordings?limit=100", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("the Archive's recordings answered %d: %s", rec.Code, rec.Body)
		}
		var body struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("the Archive's recordings %q: %v", rec.Body, err)
		}
		var ids []string
		for _, it := range body.Items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	restore := func(who userModels.UserInfo, keys ...string) (int, string) {
		t.Helper()
		rec := call(who, http.MethodPost, "/admin/archive/restore", map[string]any{"entity_type": "recordings", "entity_ids": keys})
		return rec.Code, rec.Body.String()
	}
	// counted is the recordings the Archive's stats count for who (MAIN 9 Dec:
	// only those their own restore would let them bring back).
	counted := func(who userModels.UserInfo) int64 {
		t.Helper()
		rec := call(who, http.MethodGet, "/admin/archive/stats", nil)
		var body struct {
			Stats struct {
				Recordings int64 `json:"total_archived_recordings"`
			} `json:"stats"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("the Archive's stats answered %d: %s", rec.Code, rec.Body)
		}
		return body.Stats.Recordings
	}
	// live is whether the recording with this key is live in the graph.
	live := func(k string) bool {
		t.Helper()
		var got struct {
			Q []struct {
				DeletedAt *time.Time `json:"recording_deleted_at"`
			} `json:"q"`
		}
		raw := dg.Query(t, `{ q(func: eq(recording_egress_id, "`+k+`")) { recording_deleted_at } }`)
		if err := json.Unmarshal(raw, &got); err != nil || len(got.Q) != 1 {
			t.Fatalf("reading %s: %v %s", k, err, raw)
		}
		return !helpers.IsSoftDeleted(got.Q[0].DeletedAt)
	}

	// Each admin's list shows what they may bring back, and nothing else.
	for _, c := range []struct {
		who       string
		as        userModels.UserInfo
		in, notIn []string
	}{
		{"Cleo, outside the conversation, the group, #ops and the events", cleo, []string{allKey},
			[]string{dmKey, groupKey, opsKey, eventKey, anaEventKey, guestEventKey}},
		{"Ana, in the conversation, the group and #all, organiser of her review", ana, []string{dmKey, groupKey, allKey, anaEventKey},
			[]string{opsKey, eventKey, guestEventKey}},
	} {
		got := listed(c.as)
		for _, k := range c.in {
			if !slices.Contains(got, k) {
				t.Errorf("%s: the Archive doesn't list %s: %v", c.who, k, got)
			}
		}
		for _, k := range c.notIn {
			if slices.Contains(got, k) {
				t.Errorf("%s: the Archive lists %s, which they may not bring back", c.who, k)
			}
		}
	}

	// Each admin's stats count what their list holds: Cleo's #all's alone,
	// never the conversation's, the group's, #ops' or any event's; Ana's the
	// conversation's, the group's, #all's and her review's, never the
	// planning's she may only read.
	cleoCount, anaCount := counted(cleo), counted(ana)
	if cleoCount != 1 || anaCount != 4 {
		t.Errorf("the Archive's stats count %d recordings for Cleo and %d for Ana, want 1 (#all's) and 4", cleoCount, anaCount)
	}
	// Ana through an API token reaches none (a token is a member): a reach of
	// nothing counts nothing, never every recording.
	viaToken = uuid.NewString()
	if got := counted(ana); got != 0 {
		t.Errorf("the Archive's stats count %d recordings for Ana through a token; want none", got)
	}
	viaToken = ""

	// Cleo is refused each recording outside her places as for a key that
	// names nothing, in the same words, and a batch holding one restores
	// nothing.
	code, nothing := restore(cleo, nothingKey)
	if code != http.StatusNotFound || !strings.Contains(nothing, `"not_in_archive"`) {
		t.Fatalf("a key naming nothing answered %d %s, want 404 not_in_archive", code, nothing)
	}
	for _, k := range []string{dmKey, groupKey, opsKey, eventKey, anaEventKey, guestEventKey} {
		code, body := restore(cleo, k)
		if code != http.StatusNotFound || strings.ReplaceAll(body, k, nothingKey) != nothing {
			t.Errorf("Cleo's restore of %s answered %d %s; want the answer for a key naming nothing: %s", k, code, body, nothing)
		}
	}
	if code, body := restore(cleo, allKey, dmKey); code != http.StatusNotFound {
		t.Errorf("Cleo's batch of #all's and the conversation's answered %d %s, want 404", code, body)
	}
	// Ana is refused the planning's, an event she may only read, as for a key
	// that names nothing.
	if code, body := restore(ana, guestEventKey); code != http.StatusNotFound || strings.ReplaceAll(body, guestEventKey, nothingKey) != nothing {
		t.Errorf("Ana's restore of the planning's answered %d %s; want the answer for a key naming nothing: %s", code, body, nothing)
	}
	for _, k := range []string{dmKey, groupKey, opsKey, eventKey, allKey, anaEventKey, guestEventKey} {
		if live(k) {
			t.Errorf("a refused restore brought %s back", k)
		}
	}

	// Ana, an admin in the conversation who didn't start its recording,
	// brings it back, and the group's; Cleo brings back #all's.
	if code, body := restore(ana, dmKey, groupKey); code != http.StatusOK {
		t.Errorf("Ana's restore of the conversation's and the group's answered %d %s, want 200", code, body)
	}
	if code, body := restore(cleo, allKey); code != http.StatusOK {
		t.Errorf("Cleo's restore of #all's answered %d %s, want 200", code, body)
	}
	// Ana, the organiser of her review, brings back its call's recording by
	// the calendar's rule, over the real graph and the calendar's store.
	if code, body := restore(ana, anaEventKey); code != http.StatusOK {
		t.Errorf("Ana's restore of her review's recording answered %d %s, want 200", code, body)
	}
	for _, k := range []string{dmKey, groupKey, allKey, anaEventKey} {
		if !live(k) {
			t.Errorf("%s isn't back after its restore", k)
		}
	}
	// What Ana brought back leaves Cleo's count as it was: no number tells
	// her of recordings she may not restore.
	if got := counted(cleo); got != cleoCount-1 {
		t.Errorf("after the restores Cleo's stats count %d recordings, want %d (#all's back, nothing else of hers)", got, cleoCount-1)
	}
	if got := counted(ana); got != anaCount-4 {
		t.Errorf("after the restores Ana's stats count %d recordings, want %d", got, anaCount-4)
	}
	for _, k := range []string{opsKey, eventKey, guestEventKey} {
		if live(k) {
			t.Errorf("%s came back, and nobody here may restore it", k)
		}
	}
}
