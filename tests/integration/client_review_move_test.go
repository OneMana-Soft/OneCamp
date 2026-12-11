//go:build integration

package integration_test

// The move of clients' verdicts out of client_reviews into the approval
// decisions (store audit F3): on a database migrated from blank it moves
// nothing; on one with verdicts it moves each verdict that has no decision
// once, keeps client_reviews as it was, and a second run changes nothing.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/Approvals"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestTheClientReviewMoveOnABlankDatabase(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if n, err := model.MoveClientReviews(ctx); err != nil || n != 0 {
			t.Fatalf("run %d on a blank database moved %d: %v", run, n, err)
		}
	}
	var n int
	if err := env.PG.QueryRow(`SELECT (SELECT count(*) FROM approvals) + (SELECT count(*) FROM approval_decisions)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a blank database has %d approval rows: %v", n, err)
	}
}

func TestTheClientReviewMoveKeepsEveryVerdictOnce(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana := w.account("ana")
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	link, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, guestModel.ResourceProject, w.project, guestModel.CapabilityComment, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	doc := uuid.NewString()
	dlink, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, guestModel.ResourceDoc, doc, guestModel.CapabilityComment, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	task := `INSERT INTO client_reviews (resource_kind, task_uuid, project_uuid, grant_id, decision, name, note, created_at)
		VALUES ('task', $1, $2, $3, $4, 'Dana', $5, NOW() - $6::interval)`
	for _, r := range [][]any{
		{w.task, "approved", "", "3 hours"},            // no request: moves
		{w.mine, "changes", "Swap the logo", "1 hour"}, // an earlier answer, since answered again: moves
		{w.mine, "approved", "", "2 seconds"},          // counted on an open request too, below: stays
	} {
		if _, err := w.env.PG.Exec(task, r[0], w.project, link.GrantID, r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.env.PG.Exec(`INSERT INTO client_reviews (resource_kind, doc_uuid, grant_id, decision, name, note, created_at)
		VALUES ('doc', $1, $2, 'changes', 'Dana', 'Fix the intro', NOW() - interval '1 day')`, doc, dlink.GrantID); err != nil {
		t.Fatal(err)
	}
	// The newest answer on mine was counted on the request that named the link.
	open, _, err := model.Open(ctx, &model.Approval{ResourceKind: model.KindTask, ResourceID: w.mine, TaskID: uuid.MustParse(w.mine),
		ProjectID: uuid.MustParse(w.project), RequestedBy: ana.UserPostgresInfo.Id, ClientGrants: []string{link.GrantID.String()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.env.PG.Exec(`UPDATE approvals SET created_at = NOW() - interval '1 day' WHERE id = $1`, open.ID); err != nil {
		t.Fatal(err) // it was open before the answer
	}
	if _, err := model.DecideAs(ctx, open.ID, model.Decider{Grant: link.GrantID, Name: "Dana"}, model.VerdictApprove, ""); err != nil {
		t.Fatal(err)
	}

	reviews := `SELECT count(*) FROM client_reviews`
	decisions := `SELECT count(*) FROM approval_decisions WHERE grant_id IS NOT NULL`
	if r, d := w.count(reviews), w.count(decisions); r != 4 || d != 1 {
		t.Fatalf("before the move: %d reviews, %d client decisions", r, d)
	}
	if n, err := model.MoveClientReviews(ctx); err != nil || n != 3 {
		t.Fatalf("the move moved %d, want 3: %v", n, err)
	}
	if r, d := w.count(reviews), w.count(decisions); r != 4 || d != 4 {
		t.Fatalf("after the move: %d reviews, %d client decisions; want 4 and 4", r, d)
	}
	// A second run finds every verdict kept.
	if n, err := model.MoveClientReviews(ctx); err != nil || n != 0 {
		t.Fatalf("a second run moved %d: %v", n, err)
	}
	if r, d, a := w.count(reviews), w.count(decisions), w.count(`SELECT count(*) FROM approvals`); r != 4 || d != 4 || a != 4 {
		t.Fatalf("after a second run: %d reviews, %d client decisions, %d requests", r, d, a)
	}
	// Each moved verdict is a request it settled, asked by who shared the link.
	if n := w.count(`SELECT count(*) FROM approvals WHERE state IN ('approved', 'changes') AND needed = 0 AND requested_by = $1
		AND client_grants IN (ARRAY[$2::uuid], ARRAY[$3::uuid])`, ana.UserPostgresInfo.Id, link.GrantID, dlink.GrantID); n != 3 {
		t.Errorf("%d moved verdicts are settled requests of their own, want 3", n)
	}
	// What each item shows is its newest verdict.
	for _, c := range []struct{ kind, id, verdict, note string }{
		{model.KindTask, w.task, model.VerdictApprove, ""},
		{model.KindTask, w.mine, model.VerdictApprove, ""},
		{model.KindDoc, doc, model.VerdictChanges, "Fix the intro"},
	} {
		v, err := model.LatestClientVerdict(ctx, c.kind, c.id)
		if err != nil || v == nil || v.Verdict != c.verdict || v.Comment != c.note || v.Name != "Dana" {
			t.Errorf("%s %s shows %+v %v", c.kind, c.id, v, err)
		}
	}
}

// Two answers by one link on one item inside a minute are two decisions: the
// move never takes one answer's decision for another's. On the task, an
// answer kept only as a review, then one counted on the request that named
// the link too; on mine, approve, changes and approve again on one open
// request, whose one decision row stands for the newest of them.
func TestTheClientReviewMoveNeverMergesTwoAnswersInAMinute(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana := w.account("ana")
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	link, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, guestModel.ResourceProject, w.project, guestModel.CapabilityComment, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	review := `INSERT INTO client_reviews (resource_kind, task_uuid, project_uuid, grant_id, decision, name, note, created_at)
		VALUES ('task', $1, $2, $3, $4, 'Dana', '', NOW() - $5::interval)`
	for _, r := range [][]any{
		{w.task, "approved", "40 seconds"}, // no request named the link yet: a review only
		{w.task, "approved", "5 seconds"},  // the request below named it: counted there too
		{w.mine, "approved", "50 seconds"}, // three answers on one open request ...
		{w.mine, "changes", "30 seconds"},
		{w.mine, "approved", "5 seconds"}, // ... whose one decision row is the newest
	} {
		if _, err := w.env.PG.Exec(review, r[0], w.project, link.GrantID, r[1], r[2]); err != nil {
			t.Fatal(err)
		}
	}
	// The live path's second write: each item's newest answer, as a decision
	// on a request that was open before it.
	for _, id := range []string{w.task, w.mine} {
		open, _, err := model.Open(ctx, &model.Approval{ResourceKind: model.KindTask, ResourceID: id, TaskID: uuid.MustParse(id),
			ProjectID: uuid.MustParse(w.project), RequestedBy: ana.UserPostgresInfo.Id, ClientGrants: []string{link.GrantID.String()}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.env.PG.Exec(`UPDATE approvals SET created_at = NOW() - interval '1 hour' WHERE id = $1`, open.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := model.DecideAs(ctx, open.ID, model.Decider{Grant: link.GrantID, Name: "Dana"}, model.VerdictApprove, ""); err != nil {
			t.Fatal(err)
		}
	}
	on := func(id string) int {
		return w.count(`SELECT count(*) FROM approval_decisions d JOIN approvals a ON a.id = d.approval_id
			WHERE d.grant_id = $1 AND a.task_id = $2`, link.GrantID, id)
	}
	if a, b := on(w.task), on(w.mine); a != 1 || b != 1 {
		t.Fatalf("before the move: %d and %d client decisions, want 1 and 1", a, b)
	}
	for run, want := range []int64{3, 0} {
		if n, err := model.MoveClientReviews(ctx); err != nil || n != want {
			t.Errorf("run %d moved %d, want %d: %v", run+1, n, want, err)
		}
		if a, b := on(w.task), on(w.mine); a != 2 || b != 3 {
			t.Fatalf("after run %d: the task has %d client decisions, want 2; mine has %d, want 3", run+1, a, b)
		}
	}
	// Each moved answer's request carries its review's id: the exact key.
	if n := w.count(`SELECT count(*) FROM approvals a JOIN client_reviews r ON r.id = a.id`); n != 3 {
		t.Errorf("%d moved requests carry their review's id, want 3", n)
	}
}
