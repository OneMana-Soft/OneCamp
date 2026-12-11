//go:build integration

package integration_test

// A client's verdict is kept in one ledger (store audit F3): approval
// decisions. A client answers through their link, once on an item whose open
// request names the link and once on an item with no request, and every
// place that shows the verdict says the same thing: the link's page, the
// team's task panel or doc, and the approvals view. Each answer is one
// decision row, and nothing is written to client_reviews any more.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	approvalsBusiness "github.com/akashc777/OneCamp/business/Approvals"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	taskWriter "github.com/akashc777/OneCamp/business/TaskWriter"
	model "github.com/akashc777/OneCamp/models/postgres/Approvals"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
)

// clientDecision is the one client decision on an approval, or nil.
func clientDecision(a *model.Approval) *model.Decision {
	if a == nil {
		return nil
	}
	for i := range a.Decisions {
		if a.Decisions[i].Client {
			return &a.Decisions[i]
		}
	}
	return nil
}

func TestAClientsVerdictIsKeptInOneLedger(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana, ben := w.account("ana"), w.account("ben")
	project, mine, other := uuid.MustParse(w.project), uuid.MustParse(w.mine), uuid.MustParse(w.task)
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	link, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, guestModel.ResourceProject, w.project, guestModel.CapabilityComment, 0, false)
	if err != nil {
		t.Fatalf("a client link: %v", err)
	}
	grant, err := guestModel.GetByID(ctx, link.GrantID)
	if err != nil {
		t.Fatal(err)
	}

	// Done waits for the client alone; ben's move opens a request naming the link.
	if _, err := approvalsBusiness.SaveRule(ctx, ana.UserPostgresInfo.Id, project, approvalsBusiness.RuleInput{Status: "done", Who: "anyone", Client: true}); err != nil {
		t.Fatal(err)
	}
	done := []taskWriter.Op{{Kind: taskWriter.OpStatus, Value: json.RawMessage(`"done"`)}}
	_, _, err = taskWriter.Tasks.Apply(ctx, &ben, mine, done, 0)
	if r, ok := taskBusiness.RefusedStatus(err); !ok || r.ApprovalID == "" {
		t.Fatalf("a move that waits for the client: %v", err)
	}

	// The client approves both: mine, whose request names the link, and the
	// other task, which has no request.
	for _, id := range []string{w.mine, w.task} {
		if _, err := guestBusiness.ReviewAsGuest(ctx, grant, id, "Dana", "approved", ""); err != nil {
			t.Fatalf("the client's approval of %s: %v", id, err)
		}
	}

	// One ledger row per answer; nothing in client_reviews.
	ledger := `SELECT count(*) FROM approval_decisions d JOIN approvals a ON a.id = d.approval_id
		WHERE d.grant_id = $1 AND a.resource_kind = $2 AND COALESCE(a.resource_id, a.task_id::text) = $3`
	for _, id := range []string{w.mine, w.task} {
		if n := w.count(ledger, grant.Id, "task", id); n != 1 {
			t.Errorf("task %s: %d decision rows for one answer, want 1", id, n)
		}
	}
	if n := w.count(`SELECT count(*) FROM client_reviews WHERE grant_id = $1`, grant.Id); n != 0 {
		t.Errorf("client_reviews took %d rows; approval decisions are the one ledger", n)
	}

	// Every surface says approved: the link's page, the link's task view,
	// the team's task panel and, where someone asked, the approvals view.
	// Nobody asked about the other task, so its view has no request (F1).
	page, err := guestBusiness.GetGuestProject(ctx, grant)
	if err != nil {
		t.Fatal(err)
	}
	onPage := map[string]string{}
	for _, col := range page.Columns {
		for _, c := range col.Tasks {
			if c.Review != nil {
				onPage[c.ID] = c.Review.Decision
			}
		}
	}
	for _, id := range []uuid.UUID{mine, other} {
		if onPage[id.String()] != "approved" {
			t.Errorf("the link's page says %q for %s", onPage[id.String()], id)
		}
		if v, err := guestBusiness.GetGuestTask(ctx, grant, id.String()); err != nil || v.Review == nil || v.Review.Decision != "approved" {
			t.Errorf("the link's task view of %s: %+v %v", id, v, err)
		}
		if r, err := guestBusiness.LatestReview(ctx, id); err != nil || r == nil || r.Decision != "approved" {
			t.Errorf("the team's task panel for %s: %+v %v", id, r, err)
		}
		v, err := approvalsBusiness.ForTask(ctx, &ana, id)
		if id == other {
			if err != nil || v != nil {
				t.Errorf("the approvals view of %s shows a request nobody asked for: %+v %v", id, v, err)
			}
			continue
		}
		if err != nil || v == nil || v.State != model.Approved {
			t.Errorf("the approvals view of %s: %+v %v", id, v, err)
			continue
		}
		if d := clientDecision(v.Approval); d == nil || d.Verdict != model.VerdictApprove || d.Name != "Dana" {
			t.Errorf("the approvals view of %s has no client approval: %+v", id, v.Decisions)
		}
	}

	// A doc: the first answer meets a request naming its link, the second none.
	doc := uuid.NewString()
	dlink, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, guestModel.ResourceDoc, doc, guestModel.CapabilityComment, 0, true)
	if err != nil {
		t.Fatalf("a doc's client link: %v", err)
	}
	dgrant, err := guestModel.GetByID(ctx, dlink.GrantID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := model.Open(ctx, &model.Approval{ResourceKind: model.KindDoc, ResourceID: doc, RequestedBy: ana.UserPostgresInfo.Id,
		ClientGrants: []string{dgrant.Id.String()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := guestBusiness.ReviewDocAsGuest(ctx, dgrant, "Dana", "approved", ""); err != nil {
		t.Fatalf("the doc's first approval: %v", err)
	}
	if _, err := model.PendingForItem(ctx, model.KindDoc, doc); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("the client's approval left the doc's request open: %v", err)
	}
	if _, err := guestBusiness.ReviewDocAsGuest(ctx, dgrant, "Dana", "approved", "Ship it"); err != nil {
		t.Fatalf("the doc's second approval: %v", err)
	}
	if n := w.count(ledger, dgrant.Id, "doc", doc); n != 2 {
		t.Errorf("the doc: %d decision rows for two answers, want 2", n)
	}
	if n := w.count(`SELECT count(*) FROM client_reviews WHERE grant_id = $1`, dgrant.Id); n != 0 {
		t.Errorf("client_reviews took %d doc rows", n)
	}
	if r, err := guestBusiness.LatestDocReview(ctx, doc); err != nil || r == nil || r.Decision != "approved" || r.Note != "Ship it" {
		t.Errorf("the doc's client verdict: %+v %v", r, err)
	}
	// The approvals view is the request ana asked, which the first answer
	// settled; nobody asked for the second (F1), so it never shows there.
	a, err := model.LatestForItem(ctx, model.KindDoc, doc)
	if err != nil || a.State != model.Approved {
		t.Fatalf("the doc's approvals view: %+v %v", a, err)
	}
	if d := clientDecision(a); d == nil || d.Verdict != model.VerdictApprove || d.Comment != "" {
		t.Errorf("the doc's approvals view is not ana's request with the first approval: %+v", a.Decisions)
	}
}

// Two links answer one item (store audit F3): each answer is a decision, and
// a link that no open request names settles a request of its own. The team
// sees what it saw at 34ec99425: the task panel and the doc show the newest
// client answer, whichever link gave it (client_reviews' newest row then),
// and the approvals view shows the open request, else the one decided last,
// so an unnamed link's earlier answer never hides the request a named link
// settled after it.
func TestTwoClientLinksOnOneItemShowTheTeamTheNewestVerdict(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	ana, ben := w.account("ana"), w.account("ben")
	project, mine, other := uuid.MustParse(w.project), uuid.MustParse(w.mine), uuid.MustParse(w.task)
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	link := func(kind, id string) *guestModel.GuestGrant {
		t.Helper()
		l, err := guestBusiness.CreateResourceGrant(ctx, ana.UserPostgresInfo.Id, kind, id, guestModel.CapabilityComment, 0, kind == guestModel.ResourceDoc)
		if err != nil {
			t.Fatalf("a client link: %v", err)
		}
		g, err := guestModel.GetByID(ctx, l.GrantID)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	verdict := map[string]string{"approved": model.VerdictApprove, "changes": model.VerdictChanges}
	sees := func(step string, a *model.Approval, err error, decision, name, state string) {
		t.Helper()
		if err != nil || a == nil || a.State != state {
			t.Errorf("%s: the approvals view: %+v %v, want %s", step, a, err, state)
			return
		}
		if d := clientDecision(a); state != model.Pending && (d == nil || d.Verdict != verdict[decision] || d.Name != name) {
			t.Errorf("%s: the approvals view's client answer: %+v, want %s by %s", step, a.Decisions, decision, name)
		}
	}
	task := func(step string, id uuid.UUID, decision, name, state string) *model.Approval {
		t.Helper()
		if r, err := guestBusiness.LatestReview(ctx, id); err != nil || r == nil || r.Decision != decision || r.Name != name {
			t.Errorf("%s: the team's task panel says %+v %v, want %s by %s", step, r, err, decision, name)
		}
		v, err := approvalsBusiness.ForTask(ctx, &ana, id)
		if state == "" { // nobody asked: no request to show (F1)
			if err != nil || v != nil {
				t.Errorf("%s: the approvals view shows a request nobody asked for: %+v %v", step, v, err)
			}
			return nil
		}
		if v == nil {
			sees(step, nil, err, decision, name, state)
			return nil
		}
		sees(step, v.Approval, err, decision, name, state)
		return v.Approval
	}
	answer := func(g *guestModel.GuestGrant, id uuid.UUID, name, decision, note string) {
		t.Helper()
		if _, err := guestBusiness.ReviewAsGuest(ctx, g, id.String(), name, decision, note); err != nil {
			t.Fatalf("%s's %s on %s: %v", name, decision, id, err)
		}
	}

	// Done waits for the client; ben's move opens a request naming Dana's
	// link. Lee's link is made after it, so the request doesn't name it.
	dana := link(guestModel.ResourceProject, w.project)
	if _, err := approvalsBusiness.SaveRule(ctx, ana.UserPostgresInfo.Id, project, approvalsBusiness.RuleInput{Status: "done", Who: "anyone", Client: true}); err != nil {
		t.Fatal(err)
	}
	done := []taskWriter.Op{{Kind: taskWriter.OpStatus, Value: json.RawMessage(`"done"`)}}
	_, _, err := taskWriter.Tasks.Apply(ctx, &ben, mine, done, 0)
	held, ok := taskBusiness.RefusedStatus(err)
	if !ok || held.ApprovalID == "" {
		t.Fatalf("a move that waits for the client: %v", err)
	}
	lee := link(guestModel.ResourceProject, w.project)

	// No request on the other task: Dana approves, Lee asks for changes,
	// Dana approves again; the newest answer is what the task panel shows,
	// and the approvals view has no request, since nobody asked (F1).
	answer(dana, other, "Dana", "approved", "")
	task("dana first", other, "approved", "Dana", "")
	answer(lee, other, "Lee", "changes", "The header")
	task("lee after dana", other, "changes", "Lee", "")
	answer(dana, other, "Dana", "approved", "Fixed")
	task("dana again", other, "approved", "Dana", "")

	// Mine: Lee answers first, on a request of its own; the open request
	// stays first in the approvals view until Dana settles it, and then it
	// is still what the view shows (decided last), not Lee's earlier one.
	answer(lee, mine, "Lee", "changes", "Not yet")
	task("lee on mine", mine, "changes", "Lee", model.Pending)
	answer(dana, mine, "Dana", "approved", "")
	if a := task("dana on mine", mine, "approved", "Dana", model.Approved); a != nil && a.ID.String() != held.ApprovalID {
		t.Errorf("the approvals view of mine is %s, want the request Dana settled (%s)", a.ID, held.ApprovalID)
	}

	// A doc with two links: its request names Dana's.
	doc := uuid.NewString()
	dDana, dLee := link(guestModel.ResourceDoc, doc), link(guestModel.ResourceDoc, doc)
	if _, _, err := model.Open(ctx, &model.Approval{ResourceKind: model.KindDoc, ResourceID: doc, RequestedBy: ana.UserPostgresInfo.Id,
		ClientGrants: []string{dDana.Id.String()}}); err != nil {
		t.Fatal(err)
	}
	// The doc's verdict is the newest answer; its approvals view is the
	// request ana asked (viewDecision by viewName), never one nobody asked.
	docAnswer := func(step string, g *guestModel.GuestGrant, name, decision, note, state, viewDecision, viewName string) {
		t.Helper()
		if _, err := guestBusiness.ReviewDocAsGuest(ctx, g, name, decision, note); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if r, err := guestBusiness.LatestDocReview(ctx, doc); err != nil || r == nil || r.Decision != decision || r.Name != name || r.Note != note {
			t.Errorf("%s: the doc's client verdict %+v %v, want %s by %s", step, r, err, decision, name)
		}
		a, err := model.LatestForItem(ctx, model.KindDoc, doc)
		sees(step, a, err, viewDecision, viewName, state)
	}
	docAnswer("lee on the doc", dLee, "Lee", "changes", "Fix the intro", model.Pending, "", "")
	docAnswer("dana on the doc", dDana, "Dana", "approved", "", model.Approved, "approved", "Dana")
	docAnswer("lee again on the doc", dLee, "Lee", "changes", "Still the intro", model.Approved, "approved", "Dana")
}
