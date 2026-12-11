//go:build integration

package integration_test

// A client's answer that nobody asked for (store audit F3, CR-783 F1 and F2).
// It is kept as a request born settled, so the ledger is one, but the team's
// approvals view shows only requests someone asked: the web card renders each
// request it gets as "<requester> asked for approval", and nobody did. The
// client's verdict still shows in the team's task panel. A member's decision
// on the same item, and its internal comment, never show as the client's
// verdict on the link's page or in that panel.
import (
	"context"
	"testing"

	"github.com/google/uuid"

	approvalsBusiness "github.com/akashc777/OneCamp/business/Approvals"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	model "github.com/akashc777/OneCamp/models/postgres/Approvals"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
)

// clientLink is a comment link on the work world's project and its grant.
func clientLink(t *testing.T, w *workWorld) *guestModel.GuestGrant {
	t.Helper()
	ctx := context.Background()
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	link, err := guestBusiness.CreateResourceGrant(ctx, w.account("ana").UserPostgresInfo.Id, guestModel.ResourceProject, w.project, guestModel.CapabilityComment, 0, false)
	if err != nil {
		t.Fatalf("a client link: %v", err)
	}
	grant, err := guestModel.GetByID(ctx, link.GrantID)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestAnUnaskedClientAnswerShowsTheTeamNoRequest(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana := w.account("ana")
	other, mine := uuid.MustParse(w.task), uuid.MustParse(w.mine)
	grant := clientLink(t, w)

	// shows checks one task: the approvals view has no request, and the
	// team's task panel has the client's verdict.
	shows := func(step string, id uuid.UUID, decision, note string) {
		t.Helper()
		if v, err := approvalsBusiness.ForTask(ctx, &ana, id); err != nil || v != nil {
			t.Errorf("%s: the approvals view shows a request nobody asked for: %+v %v", step, v, err)
		}
		if r, err := guestBusiness.LatestReview(ctx, id); err != nil || r == nil || r.Decision != decision || r.Name != "Dana" || r.Note != note {
			t.Errorf("%s: the team's task panel says %+v %v, want %s by Dana", step, r, err, decision)
		}
	}

	// Live: the client answers on a task nobody asked about.
	if _, err := guestBusiness.ReviewAsGuest(ctx, grant, w.task, "Dana", "changes", "The header"); err != nil {
		t.Fatalf("the client's answer: %v", err)
	}
	shows("a live answer", other, "changes", "The header")

	// The move: a review-only answer from before the one ledger.
	if _, err := w.env.PG.Exec(`INSERT INTO client_reviews (resource_kind, task_uuid, project_uuid, grant_id, decision, name, note, created_at)
		VALUES ('task', $1, $2, $3, 'approved', 'Dana', 'Ship it', NOW() - interval '1 hour')`, w.mine, w.project, grant.Id); err != nil {
		t.Fatal(err)
	}
	if n, err := model.MoveClientReviews(ctx); err != nil || n != 1 {
		t.Fatalf("the move moved %d %v, want 1", n, err)
	}
	shows("a moved answer", mine, "approved", "Ship it")

	// Both are still kept as requests settled by the client, one each.
	var n int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM approvals a JOIN approval_decisions d ON d.approval_id = a.id
		WHERE d.grant_id = $1 AND a.state <> 'pending'`, grant.Id).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d settled client requests %v, want 2", n, err)
	}
}

func TestAMembersDecisionNeverShowsAsTheClientsVerdict(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana, ben := w.account("ana"), w.account("ben")
	other := uuid.MustParse(w.task)
	grant := clientLink(t, w)

	if _, err := guestBusiness.ReviewAsGuest(ctx, grant, w.task, "Dana", "approved", "Looks good"); err != nil {
		t.Fatalf("the client's answer: %v", err)
	}
	// Then ana asks ben, and ben asks for changes with a note for the team.
	asked, _, err := model.Request(ctx, &model.Approval{TaskID: other, ProjectID: uuid.MustParse(w.project),
		RequestedBy: ana.UserPostgresInfo.Id, Approvers: []string{ben.UserPostgresInfo.Id.String()}, Needed: 1})
	if err != nil {
		t.Fatalf("ana's request: %v", err)
	}
	const internal = "Internal: our margin is too thin"
	if _, err := model.Decide(ctx, asked.ID, ben.UserPostgresInfo.Id, model.VerdictChanges, internal); err != nil {
		t.Fatalf("ben's decision: %v", err)
	}

	page, err := guestBusiness.GetGuestProject(ctx, grant)
	if err != nil {
		t.Fatal(err)
	}
	var onPage *guestBusiness.ReviewView
	for _, col := range page.Columns {
		for _, c := range col.Tasks {
			if c.ID == w.task {
				onPage = c.Review
			}
		}
	}
	client := func(where string, r *guestBusiness.ReviewView) {
		t.Helper()
		if r == nil || r.Decision != "approved" || r.Name != "Dana" || r.Note != "Looks good" {
			t.Errorf("%s shows %+v, want the client's approval by Dana; never ben's decision or note", where, r)
		}
	}
	client("the link's page", onPage)
	v, err := guestBusiness.GetGuestTask(ctx, grant, w.task)
	if err != nil {
		t.Fatal(err)
	}
	client("the link's task view", v.Review)
	r, err := guestBusiness.LatestReview(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	client("the team's client verdict panel", r)
}
