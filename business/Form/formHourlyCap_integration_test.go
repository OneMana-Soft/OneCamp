//go:build integration

package business

// A public form's hourly cap (maxPerFormPerHour) against a real Postgres 12:
// the count and the answer it lets in are one step.
// Run: go test -tags=integration ./business/Form/ -run '^TestSubmissionsAtOnceStopAtTheFormsHourlyCap$' -v

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/business/Formula"
	taskWriter "github.com/akashc777/OneCamp/business/TaskWriter"
	triageBusiness "github.com/akashc777/OneCamp/business/Triage"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	formModel "github.com/akashc777/OneCamp/models/postgres/Form"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// V-1600. With room for one more answer this hour, answers sent together
// (a flood from many addresses) let one in, make one task, and tell the rest
// the form is taking a lot of answers. The count (countSince) and the claim
// (claimSubmission, keepSubmission) are the real ones; who the form files as,
// the Task Writer, triage and the rules are stand-ins, outside the claim.
func TestSubmissionsAtOnceStopAtTheFormsHourlyCap(t *testing.T) {
	ctx := context.Background()
	env, p := formWithOnePlaceLeft(t)
	f, made := p.f, &p.made

	const senders = 5
	var mu sync.Mutex
	var sent int
	var capped, other []error
	submit := func() {
		err := Submit(ctx, f.Token, map[string]any{"what": "a flood"}, formula.NumberSigns{}, "", "", time.Now())
		var busy *FormError
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			sent++
		case errors.As(err, &busy) && strings.Contains(busy.Error(), "taking a lot of answers"):
			capped = append(capped, err)
		default:
			other = append(other, err)
		}
	}
	racers := make([]func(), senders)
	for i := range racers {
		racers[i] = submit
	}
	env.RaceToTheWrite(t, `LOCK TABLE form_submissions IN SHARE MODE`, nil, racers...)

	if len(other) > 0 {
		t.Errorf("an answer was refused for another reason: %v", other)
	}
	n, err := countSince(ctx, f.Id, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sent != 1 || len(capped) != senders-1 || made.Load() != 1 || n != maxPerFormPerHour {
		t.Errorf("FAIL: with room for one more answer this hour, %d answers sent together: %d let in, %d told the form is busy, %d tasks made; the form holds %d answers this hour, cap %d; want 1, %d, 1, %d",
			senders, sent, len(capped), made.Load(), n, maxPerFormPerHour, senders-1, maxPerFormPerHour)
	}
}

// onePlaceLeft is a live form with room for one more answer this hour
// (maxPerFormPerHour-1 kept), its count and claim the real ones; its link
// loads it, and who it files as, the Task Writer (made counts the tasks it
// makes; while fail is set it makes none), triage and the rules are
// stand-ins.
type onePlaceLeft struct {
	f    *formModel.Form
	made atomic.Int64
	fail atomic.Bool
}

func formWithOnePlaceLeft(t *testing.T) (*integration.Env, *onePlaceLeft) {
	t.Helper()
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	owner := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username) VALUES ($1, $2, $3)`,
		owner, owner.String()+"@example.test", "o-"+owner.String()[:8]); err != nil {
		t.Fatal(err)
	}
	fields := []Field{{Id: "what", Label: "What do you need?", Type: ShortText, Required: true}}
	raw, _ := json.Marshal(fields)
	f, err := formModel.Create(ctx, formModel.Form{ProjectUUID: uuid.New(), Token: strings.Repeat("c", 24), Title: "Requests",
		Fields: raw, TitleField: "what", Priority: "medium", Active: true, CreatedBy: owner})
	if err != nil {
		t.Fatalf("create the form: %v", err)
	}
	// The form already took maxPerFormPerHour-1 answers this hour: room for one.
	for i := 0; i < maxPerFormPerHour-1; i++ {
		task := uuid.New()
		if _, err := formModel.Record(ctx, f.Id, &task, nil, json.RawMessage(`[]`)); err != nil {
			t.Fatalf("answer %d: %v", i, err)
		}
	}

	ownerInfo := &userModels.UserInfo{}
	ownerInfo.UserPostgresInfo.Id = owner
	ownerInfo.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: "0x1", Uuid: owner.String()}
	l := &live{form: f, fields: fields, owner: ownerInfo, project: &dgraphStruct.DgraphProject{Uuid: f.ProjectUUID.String(), Name: "Launch"}}
	saved := struct {
		load   func(context.Context, string) (*live, error)
		make   func(context.Context, *userModels.UserInfo, uuid.UUID, taskWriter.NewTask) (uuid.UUID, error)
		arrive func(context.Context, string, uuid.UUID, uuid.UUID, triageBusiness.Source, triageBusiness.Requester) bool
		tell   func(context.Context, map[string]interface{})
	}{loadLive, makeTask, arriveInTriage, tellRules}
	t.Cleanup(func() {
		loadLive, makeTask, arriveInTriage, tellRules = saved.load, saved.make, saved.arrive, saved.tell
	})
	p := &onePlaceLeft{f: f}
	loadLive = func(context.Context, string) (*live, error) { return l, nil }
	makeTask = func(context.Context, *userModels.UserInfo, uuid.UUID, taskWriter.NewTask) (uuid.UUID, error) {
		if p.fail.Load() {
			return uuid.Nil, errors.New("the task writer is down")
		}
		p.made.Add(1)
		return uuid.New(), nil
	}
	arriveInTriage = func(context.Context, string, uuid.UUID, uuid.UUID, triageBusiness.Source, triageBusiness.Requester) bool {
		return false
	}
	tellRules = func(context.Context, map[string]interface{}) {}
	return env, p
}

// V-1600, the place given back. With room for one more answer this hour, an
// answer whose task can't be made gives its place under the cap back (no
// claim of it stays), so the next sender gets in, and the one after is told
// the form is busy. A claim a stopped server left behind (no task, no row)
// counts against its hour's cap only: the form's list and its count of
// answers skip it.
func TestAnAnswerWhoseTaskFailsGivesItsPlaceBack(t *testing.T) {
	ctx := context.Background()
	_, p := formWithOnePlaceLeft(t)
	send := func() error {
		return Submit(ctx, p.f.Token, map[string]any{"what": "a request"}, formula.NumberSigns{}, "", "", time.Now())
	}
	thisHour := func() int {
		t.Helper()
		n, err := countSince(ctx, p.f.Id, time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	p.fail.Store(true)
	if err := send(); err == nil {
		t.Fatal("an answer whose task couldn't be made was taken")
	}
	if n := thisHour(); n != maxPerFormPerHour-1 {
		t.Fatalf("after its task failed the form holds %d answers this hour; want %d (its place given back)", n, maxPerFormPerHour-1)
	}
	p.fail.Store(false)
	if err := send(); err != nil {
		t.Fatalf("the next sender, in the place given back: %v", err)
	}
	var busy *FormError
	if err := send(); !errors.As(err, &busy) || !strings.Contains(busy.Error(), "taking a lot of answers") {
		t.Fatalf("the sender after the last place: %v; want the form is busy", err)
	}
	if p.made.Load() != 1 {
		t.Errorf("%d tasks made; want 1", p.made.Load())
	}

	// A claim whose server stopped before its task was linked.
	if _, err := formModel.Record(ctx, p.f.Id, nil, nil, json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	if n := thisHour(); n != maxPerFormPerHour+1 {
		t.Errorf("the cap counts %d answers this hour; want %d (the left claim counts)", n, maxPerFormPerHour+1)
	}
	listed, err := formModel.Latest(ctx, p.f.Id, 2*maxPerFormPerHour)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range listed {
		if s.TaskUUID == nil && s.RowID == nil {
			t.Errorf("the form lists claim %s, which made no task or row", s.Id)
		}
	}
	if len(listed) != maxPerFormPerHour {
		t.Errorf("the form lists %d answers; want %d", len(listed), maxPerFormPerHour)
	}
	shown, err := formModel.ByToken(ctx, p.f.Token)
	if err != nil {
		t.Fatal(err)
	}
	if shown.Submissions != maxPerFormPerHour {
		t.Errorf("the form counts %d answers; want %d (the left claim skipped)", shown.Submissions, maxPerFormPerHour)
	}
}
