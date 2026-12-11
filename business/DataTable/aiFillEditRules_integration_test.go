//go:build integration

package business

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// TestAnAIFillWritesALockedColumnOnlyForWhomItsRuleLets: an AI fill writes
// cells for its person, so a column locked to others is filled only by those
// its rule lets. A member who edits the table's rows is refused a fill of a
// locked AI column in the rule's words before the model is asked; the
// autofill a member's write starts leaves a locked auto column's cell as it
// was; the table's owner fills both.
func TestAnAIFillWritesALockedColumnOnlyForWhomItsRuleLets(t *testing.T) {
	s := newFillScene(t)
	gist := s.auto("Gist")
	lock := model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{s.summary.Id.String(): {}, gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, lock, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.allowed = 100
	as := func(a Actor, uid string) { s.person = dgraphStruct.DgraphUser{Uid: uid, Uuid: a.UserID.String()} }
	drain := func() {
		for i := 0; i < 10 && len(s.queued) > 0; i++ {
			_ = s.turn()
		}
	}
	autofill := func(a Actor) {
		row, err := model.GetRowByID(s.w.ctx, s.tb.Id, s.rows[3])
		if err != nil || row == nil {
			t.Fatal(err)
		}
		fields, err := model.ListFields(s.w.ctx, s.tb.Id)
		if err != nil {
			t.Fatal(err)
		}
		AutofillRowOnWrite(s.w.ctx, s.tb, fields, row, map[string]bool{s.notes.Id.String(): true}, nil, a)
		drain()
	}

	// The member edits the rows' unlocked columns.
	if _, err := PatchRow(s.w.ctx, s.tb.Id, s.rows[3], map[string]interface{}{s.notes.Id.String(): "note 3, again"}, s.w.member); err != nil {
		t.Fatalf("the member's edit of an unlocked column: %v", err)
	}
	as(s.w.member, "0x2")
	for _, in := range []FillInput{{}, {RowIds: s.rows[3:5]}} {
		_, err := FillAIColumnWith(s.w.ctx, s.tb.Id, s.summary.Id, in, s.w.member)
		if words, locked := tableAccess.RefusalWords(err); !locked || !strings.Contains(words, `"Summary"`) {
			t.Fatalf("the member's fill (%d rows named) of a locked column: %v, want its refusal", len(in.RowIds), err)
		}
	}
	if s.model.n != 0 {
		t.Fatalf("the model was asked %d times for cells the member couldn't write", s.model.n)
	}
	autofill(s.w.member)
	if got := s.cell(3, gist); got != "" {
		t.Fatalf("the member's autofill wrote the locked Gist cell %q", got)
	}
	if s.model.n != 0 {
		t.Fatalf("the member's autofill asked the model %d times for the locked Gist cell it couldn't write", s.model.n)
	}

	as(s.w.me, "0x1")
	if _, err := FillAIColumnWith(s.w.ctx, s.tb.Id, s.summary.Id, FillInput{}, s.w.me); err != nil {
		t.Fatalf("the owner's fill of a locked column: %v", err)
	}
	drain()
	for i, v := range s.cells(3, 8) {
		if v == "" {
			t.Fatalf("the owner's fill left row %d's Summary empty", 3+i)
		}
	}
	autofill(s.w.me)
	if s.cell(3, gist) == "" {
		t.Fatal("the owner's autofill left the Gist cell empty")
	}
}

// TestAMembersAutofillLeavesALockedColumnOutOfWhatItQueues: the columns a
// member's write would autofill are asked of the edit rules before the model
// and before the background: a locked one is neither asked for now nor left
// to a turn, while an unlocked one is.
func TestAMembersAutofillLeavesALockedColumnOutOfWhatItQueues(t *testing.T) {
	s := newFillScene(t)
	tags := s.auto("Tags")
	gist := s.auto("Gist")
	lock := model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, lock, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.person = dgraphStruct.DgraphUser{Uid: "0x2", Uuid: s.w.member.UserID.String()}
	s.allowed = 0 // the AI's rate is used up: what the autofill would ask goes to the background
	row, err := model.GetRowByID(s.w.ctx, s.tb.Id, s.rows[3])
	if err != nil || row == nil {
		t.Fatal(err)
	}
	fields, err := model.ListFields(s.w.ctx, s.tb.Id)
	if err != nil {
		t.Fatal(err)
	}
	AutofillRowOnWrite(s.w.ctx, s.tb, fields, row, map[string]bool{s.notes.Id.String(): true}, nil, s.w.member)
	if len(s.queued) != 1 {
		t.Fatalf("the member's autofill queued %d turns, want 1 for the Tags column", len(s.queued))
	}
	if queued := s.queued[0].Entities["fields"]; queued != tags.Id.String() {
		t.Fatalf("the member's autofill queued the columns %q, want Tags (%s) alone: never the locked Gist (%s)", queued, tags.Id, gist.Id)
	}
	s.allowed = 100
	if err := s.turn(); err != nil {
		t.Fatal(err)
	}
	if s.model.n != 1 || s.cell(3, tags) == "" || s.cell(3, gist) != "" {
		t.Fatalf("the member's queued autofill: the model asked %d times, Tags %q, Gist %q; want once, Tags filled, Gist empty", s.model.n, s.cell(3, tags), s.cell(3, gist))
	}
}

// TestAMembersFillAsksTheModelOnlyForRowsTheirRowRuleLets: under a row rule
// (a row is edited by whoever added it and its assignees) a member's fill of
// a column, its background turns and a fill again of named rows ask the
// model only for the rows the member may edit; the others' cells are passed
// by, not asked for and thrown away, and the fill still ends.
func TestAMembersFillAsksTheModelOnlyForRowsTheirRowRuleLets(t *testing.T) {
	s := newFillScene(t)
	theirs := len(s.rows)
	for i := 0; i < 2; i++ {
		r, err := CreateRow(s.w.ctx, s.tb.Id, RowInput{Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("their note %d", i)}}, s.w.member)
		if err != nil {
			t.Fatal(err)
		}
		s.rows = append(s.rows, r.Id)
	}
	rule := model.EditRules{RowsBy: model.RowsByOwner}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, rule, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.person = dgraphStruct.DgraphUser{Uid: "0x2", Uuid: s.w.member.UserID.String()}
	s.allowed = 3 // the request's share; the rest goes to the background
	if _, err := FillAIColumnWith(s.w.ctx, s.tb.Id, s.summary.Id, FillInput{}, s.w.member); err != nil {
		t.Fatalf("the member's fill: %v", err)
	}
	s.allowed = 100
	for i := 0; i < 20 && len(s.queued) > 0; i++ {
		if err := s.turn(); err != nil && !errors.Is(err, errAIFillWaits) {
			t.Fatal(err)
		}
	}
	if len(s.queued) > 0 {
		t.Fatal("the member's fill never ended")
	}
	if s.model.n != 2 {
		t.Fatalf("the member's fill asked the model %d times, want 2: once for each row of theirs", s.model.n)
	}
	for i := theirs; i < len(s.rows); i++ {
		if s.cell(i, s.summary) == "" {
			t.Fatalf("the member's fill left their own row %d's Summary empty", i)
		}
	}
	for i, v := range s.cells(3, theirs) {
		if v != "" {
			t.Fatalf("the member's fill wrote %q into the owner's row %d", v, 3+i)
		}
	}
	if running, err := model.RunningAIFill(s.w.ctx, s.tb.Id, s.summary.Id); err != nil || running != nil {
		t.Fatalf("the member's fill still runs (%v, %v)", running, err)
	}

	res, err := FillAIColumnWith(s.w.ctx, s.tb.Id, s.summary.Id, FillInput{RowIds: []uuid.UUID{s.rows[4], s.rows[theirs]}}, s.w.member)
	if err != nil {
		t.Fatalf("the member's fill again: %v", err)
	}
	if s.model.n != 3 || res.Filled != 1 || res.Skipped != 1 {
		t.Fatalf("the member's fill again of the owner's row and theirs: the model asked %d times in all, %+v; want 3, one filled, one skipped", s.model.n, res)
	}
	if s.cell(4, s.summary) != "" {
		t.Fatal("the member's fill again wrote the owner's row")
	}
}

// queuedAutofillOfALockedColumn queues row 3's autofill of a new auto column
// as by, on ctx, while nothing locks it and the AI's rate is used up; locks
// the column to the table's owner and admins while the turn waits; and runs
// the turn, as person. It answers the column's cell after the turn.
func queuedAutofillOfALockedColumn(t *testing.T, s *fillScene, ctx context.Context, by Actor, person dgraphStruct.DgraphUser) string {
	t.Helper()
	gist := s.auto("Gist")
	row, err := model.GetRowByID(s.w.ctx, s.tb.Id, s.rows[3])
	if err != nil || row == nil {
		t.Fatal(err)
	}
	fields, err := model.ListFields(s.w.ctx, s.tb.Id)
	if err != nil {
		t.Fatal(err)
	}
	s.allowed = 0
	AutofillRowOnWrite(ctx, s.tb, fields, row, map[string]bool{s.notes.Id.String(): true}, nil, by)
	if len(s.queued) != 1 {
		t.Fatalf("the autofill queued %d turns, want 1", len(s.queued))
	}
	lock := model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, lock, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.allowed = 100
	s.person = person
	if err := s.turn(); err != nil {
		t.Fatal(err)
	}
	if s.model.n != 0 {
		t.Errorf("the queued turn asked the model %d times for a cell it couldn't write", s.model.n)
	}
	return s.cell(3, gist)
}

// TestAQueuedAutofillTurnIsRuledAsTheAgentsAskerToo: an agent writes as its
// sponsor (here the table's owner, whom no rule asks) for the member who
// asked it (AlsoFor), and its row's autofill is ruled as both. A turn the
// rate left to the background is ruled the same way: it keeps the asker, so
// a column locked while it waits stays as it was.
func TestAQueuedAutofillTurnIsRuledAsTheAgentsAskerToo(t *testing.T) {
	s := newFillScene(t)
	sponsor := s.w.me
	sponsor.Kind = rowLedger.ActorAgent
	got := queuedAutofillOfALockedColumn(t, s, AlsoFor(s.w.ctx, s.w.member), sponsor, dgraphStruct.DgraphUser{Uid: "0x1", Uuid: s.w.me.UserID.String()})
	if got != "" {
		t.Fatalf("the agent's queued autofill wrote the locked column %q for the member who asked it", got)
	}
}

// TestAQueuedAutofillTurnOfAnAdminsTokenIsRuledAsAMember: an API token acts
// as a member, its owner an admin or not (helpers.ActsThroughToken), and so
// does a turn its write left to the background: the worker doesn't give the
// admin flag back, so a column locked while it waits stays as it was.
func TestAQueuedAutofillTurnOfAnAdminsTokenIsRuledAsAMember(t *testing.T) {
	s := newFillScene(t)
	admin := s.w.member // an admin of the workspace, writing through an API token
	fillIsAdmin = func(_ context.Context, id *uuid.UUID) bool { return id != nil && *id == admin.UserID }
	token := admin
	token.IsAdmin, token.Kind = false, rowLedger.ActorAPI // as the public API builds it
	got := queuedAutofillOfALockedColumn(t, s, helpers.WithActsThroughToken(s.w.ctx), token, dgraphStruct.DgraphUser{Uid: "0x2", Uuid: admin.UserID.String()})
	if got != "" {
		t.Fatalf("the admin's token's queued autofill wrote the locked column %q", got)
	}
}

// TestAQueuedAutofillTurnOfAnAgentAskedThroughATokenRulesItsAskerAsAMember:
// an admin who asks an agent through an API or MCP token is that agent's
// asker as a member (business/AI/requesterReach.go), and so is the asker of a
// turn the agent's write left to the background: the worker doesn't give the
// asker's admin flag back, so a column locked while it waits stays as it was.
func TestAQueuedAutofillTurnOfAnAgentAskedThroughATokenRulesItsAskerAsAMember(t *testing.T) {
	s := newFillScene(t)
	asker := s.w.member // an admin of the workspace, asking the agent through a token
	fillIsAdmin = func(_ context.Context, id *uuid.UUID) bool { return id != nil && *id == asker.UserID }
	asker.IsAdmin = false // as requesterReach builds a token's asker
	sponsor := s.w.me     // the table's owner, whom no rule asks
	sponsor.Kind = rowLedger.ActorAgent
	ctx := AlsoFor(helpers.WithActsThroughToken(s.w.ctx), asker)
	got := queuedAutofillOfALockedColumn(t, s, ctx, sponsor, dgraphStruct.DgraphUser{Uid: "0x1", Uuid: s.w.me.UserID.String()})
	if got != "" {
		t.Fatalf("the agent's queued autofill wrote the locked column %q for the admin who asked it through a token", got)
	}
}

// TestEveryTurnABatchsAutofillQueuesKeepsItsAskerAndItsToken: a batch's
// autofill queues the turns of all its rows in one write to the outbox, and
// each turn keeps whom the write was for (AlsoFor's asker) and that a token
// asked for it, not just the first row's. Here an agent writes as its sponsor
// (the table's owner, whom no rule asks) for an admin who asked it through a
// token, so the asker counts as a member. The AI's rate is used up, so all
// three rows' Gist goes to the background; Gist is then locked to the table's
// owner and admins while the turns wait, and no turn writes it.
func TestEveryTurnABatchsAutofillQueuesKeepsItsAskerAndItsToken(t *testing.T) {
	s := newFillScene(t)
	asker := s.w.member // an admin of the workspace, asking the agent through a token
	fillIsAdmin = func(_ context.Context, id *uuid.UUID) bool { return id != nil && *id == asker.UserID }
	asker.IsAdmin = false // as requesterReach builds a token's asker
	sponsor := s.w.me     // the table's owner, whom no rule asks
	sponsor.Kind = rowLedger.ActorAgent
	gist := s.auto("Gist")
	var mu sync.Mutex
	writes := 0
	enqueueFill = func(_ context.Context, es ...outboxBusiness.Entry) error {
		mu.Lock()
		defer mu.Unlock()
		writes++
		s.queued = append(s.queued, es...)
		return nil
	}
	written := func() int {
		mu.Lock()
		defer mu.Unlock()
		return writes
	}
	s.allowed = 0 // the AI's rate is used up: every row's autofill goes to the background
	rows := s.rows[3:6]
	paste := BatchInput{Kind: "paste", Patch: make([]PatchInput, len(rows))}
	for i, r := range rows {
		paste.Patch[i] = PatchInput{Row: r, Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("pasted note %d", i)}}
	}
	ctx := AlsoFor(helpers.WithActsThroughToken(s.w.ctx), asker)
	if _, err := Batch(ctx, s.tb.Id, paste, sponsor); err != nil {
		t.Fatalf("the agent's paste: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Minute); written() == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	mu.Lock()
	queued := append([]outboxBusiness.Entry(nil), s.queued...)
	mu.Unlock()
	if len(queued) != len(rows) {
		t.Fatalf("the paste's autofill queued %d turns, want %d: one for each row", len(queued), len(rows))
	}
	for _, q := range queued {
		if q.Entities["also"] != asker.UserID.String() || q.Entities["token"] != "true" {
			t.Fatalf("row %s's turn is for %q with token %q; want every turn for the asker %s, through a token (true)", q.Entities["row"], q.Entities["also"], q.Entities["token"], asker.UserID)
		}
	}
	lock := model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, lock, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.allowed = 100
	s.person = dgraphStruct.DgraphUser{Uid: "0x1", Uuid: s.w.me.UserID.String()}
	s.turns(len(rows))
	if s.model.n != 0 {
		t.Errorf("the queued turns asked the model %d times for cells they couldn't write", s.model.n)
	}
	for i := 3; i < 6; i++ {
		if got := s.cell(i, gist); got != "" {
			t.Fatalf("row %d's queued turn wrote the locked column %q for the admin who asked the agent through a token", i, got)
		}
	}
}

// TestABatchsAutofillAsksTheEditRulesOnceForAllItsRows: a member's paste
// over a thousand rows of theirs (a batch's most) under a row rule, each
// row's auto AI columns due, asks the table's edit rules before the model
// once for the whole batch: one read of the rules and one of all its rows'
// owners, not one of each per row (V-1520). The write itself reads each once
// more, in its transaction, so the paste sends two of each in all. Each row
// is still decided alone: its column locked to the table's owner and admins
// is left out of the turn each row's autofill queues, the AI's rate being
// used up.
func TestABatchsAutofillAsksTheEditRulesOnceForAllItsRows(t *testing.T) {
	s := newFillScene(t)
	brief := s.auto("Brief")
	gist := s.auto("Gist")
	rule := model.EditRules{RowsBy: model.RowsByOwner, Columns: map[string][]uuid.UUID{gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, rule, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	const n = 1000
	made, err := Batch(s.w.ctx, s.tb.Id, BatchInput{Create: make([]RowInput, n)}, s.w.member)
	if err != nil || len(made.Created) != n {
		t.Fatalf("the member's %d rows: %v", n, err)
	}
	s.person = dgraphStruct.DgraphUser{Uid: "0x2", Uuid: s.w.member.UserID.String()}
	s.allowed = 0 // the AI's rate is used up: every row's autofill goes to the background
	var mu sync.Mutex
	queued := map[string]string{} // row: the columns its turn fills
	enqueueFill = func(_ context.Context, es ...outboxBusiness.Entry) error {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range es {
			queued[e.Entities["row"]] = e.Entities["fields"]
		}
		return nil
	}
	turns := func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(queued)
	}
	paste := BatchInput{Kind: "paste", Patch: make([]PatchInput, n)}
	for i, r := range made.Created {
		paste.Patch[i] = PatchInput{Row: r.Id, Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("pasted note %d", i)}}
	}
	calls := integration.CountStoreCalls(t, s.w.env, noGraph)
	if _, err := Batch(calls.Context(s.w.ctx), s.tb.Id, paste, s.w.member); err != nil {
		t.Fatalf("the member's paste: %v", err)
	}
	for deadline := time.Now().Add(3 * time.Minute); len(turns()) < n && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	settled(calls)
	rules, owners := calls.Sent(tableDomain.EditRulesSQL), calls.Sent(tableDomain.RowOwnersSQL)
	got := turns()
	t.Logf("the %d-row paste: %d reads of the edit rules, %d of the rows' owners, %d turns queued, %d statements in all", n, rules, owners, len(got), calls.Statements())
	if len(got) != n {
		t.Fatalf("the paste's autofill queued %d rows' turns, want %d: one a row", len(got), n)
	}
	for _, r := range made.Created {
		if got[r.Id.String()] != brief.Id.String() {
			t.Fatalf("row %s's autofill queued the columns %q, want Brief (%s) alone: never the locked Gist (%s)", r.Id, got[r.Id.String()], brief.Id, gist.Id)
		}
	}
	if rules != 2 || owners != 2 {
		t.Fatalf("the %d-row paste read the edit rules %d times and the rows' owners %d times, want 2 and 2: the write's own read of each in its transaction, then the autofill's one of each for all its rows", n, rules, owners)
	}
}

// TestABatchsAutofillStartsOneChangeSetAndQueuesItsRestOnce: a paste is one
// action, and so is its autofill. Over all its rows it takes one filler
// (fillerFor), starts one change set of the writer's (StartChangeSet) and,
// for the cells the AI's rate doesn't reach now, writes once to the outbox
// (enqueueFill): a turn a row, each with that row's columns left, all in that
// one call. Not one of each per row: a 40-row paste with two auto AI columns
// due made 40 fillers, 40 change sets and a write to the outbox per row the
// rate left. A batch of one row is as a single write's: one of each. What
// the autofill writes now and what its turns write later all go into that
// one change set, so the writer's undo that names it puts every row of the
// paste back as one step (an intended change: each row's was its own).
func TestABatchsAutofillStartsOneChangeSetAndQueuesItsRestOnce(t *testing.T) {
	for _, c := range []struct{ rows, allowed int }{{1, 0}, {40, 15}} {
		t.Run(fmt.Sprintf("%d rows", c.rows), func(t *testing.T) {
			s := newFillScene(t)
			if c.rows > len(s.rows) {
				s.withRows(c.rows - len(s.rows))
			}
			gist, tone := s.auto("Gist"), s.auto("Tone")
			var mu sync.Mutex
			fillers, enqueues := 0, 0
			fillerOf := fillerFor
			fillerFor = func(ctx context.Context, user string) (filler, bool) {
				mu.Lock()
				fillers++
				mu.Unlock()
				return fillerOf(ctx, user)
			}
			enqueueFill = func(_ context.Context, es ...outboxBusiness.Entry) error {
				mu.Lock()
				defer mu.Unlock()
				enqueues++
				s.queued = append(s.queued, es...)
				return nil
			}
			counted := func() (int, int) {
				mu.Lock()
				defer mu.Unlock()
				return fillers, enqueues
			}
			s.allowed = c.allowed // the AI's rate reaches this many cells now; the rest go to the background
			paste := BatchInput{Kind: "paste", Patch: make([]PatchInput, c.rows)}
			for i := range paste.Patch {
				paste.Patch[i] = PatchInput{Row: s.rows[i], Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("pasted note %d", i)}}
			}
			calls := integration.CountStoreCalls(t, s.w.env, noGraph)
			if _, err := Batch(calls.Context(s.w.ctx), s.tb.Id, paste, s.w.me); err != nil {
				t.Fatalf("the paste: %v", err)
			}
			for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if _, e := counted(); e > 0 {
					break
				}
			}
			settled(calls)
			f, e := counted()
			sets := s.fillSets()
			t.Logf("the %d-row paste's autofill: %d fillers, %d change sets, %d writes to the outbox holding %d turns, %d statements in all", c.rows, f, len(sets), e, len(s.queued), calls.Statements())
			if f != 1 || len(sets) != 1 || e != 1 {
				t.Fatalf("the %d-row paste's autofill took %d fillers, started %d change sets and wrote to the outbox %d times; want 1, 1 and 1: one of each for the whole batch, not one a row", c.rows, f, len(sets), e)
			}
			now := min(c.allowed, 2*c.rows) // the cells filled in the request, two a row in the rows' order
			left, rows := 0, map[string]bool{}
			for _, q := range s.queued {
				if rows[q.Entities["row"]] {
					t.Fatalf("row %s has two turns queued; want one a row", q.Entities["row"])
				}
				rows[q.Entities["row"]] = true
				left += len(strings.Split(q.Entities["fields"], ","))
			}
			if len(s.queued) != c.rows-now/2 || left != 2*c.rows-now {
				t.Fatalf("the outbox write holds %d turns with %d columns left; want %d (a turn for each row the rate left) with %d", len(s.queued), left, c.rows-now/2, 2*c.rows-now)
			}
			s.allowed = 2 * c.rows
			s.turns(len(s.queued))
			for i := 0; i < c.rows; i++ {
				if s.cell(i, gist) == "" || s.cell(i, tone) == "" {
					t.Fatalf("after the turns row %d's Gist and Tone are %q and %q; want both filled", i, s.cell(i, gist), s.cell(i, tone))
				}
			}
			if after := s.fillSets(); len(after) != 1 || after[0] != sets[0] {
				t.Fatalf("after the turns the paste's autofill is the change sets %v; want the one it started, %s", after, sets[0])
			}
			if _, err := Undo(s.w.ctx, s.tb.Id, &sets[0], s.w.me); err != nil {
				t.Fatalf("the writer undoes the paste's autofill: %v", err)
			}
			for i := 0; i < c.rows; i++ {
				if g, o := s.cell(i, gist), s.cell(i, tone); g != "" || o != "" {
					t.Fatalf("after one undo of the paste's autofill row %d's Gist and Tone are %q and %q; want every row's both empty again", i, g, o)
				}
			}
		})
	}
}

// autofillCount counts, from when it starts, the fillers the scene's
// autofill takes (fillerFor) and its writes to the outbox (enqueueFill),
// which still queue their turns on the scene.
type autofillCount struct {
	mu                sync.Mutex
	fillers, enqueues int
}

func (s *fillScene) countAutofill() *autofillCount {
	c := &autofillCount{}
	fillerOf := fillerFor
	fillerFor = func(ctx context.Context, user string) (filler, bool) {
		c.mu.Lock()
		c.fillers++
		c.mu.Unlock()
		return fillerOf(ctx, user)
	}
	enqueueFill = func(_ context.Context, es ...outboxBusiness.Entry) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.enqueues++
		s.queued = append(s.queued, es...)
		return nil
	}
	return c
}

// counted is the fillers taken and the writes to the outbox so far.
func (c *autofillCount) counted() (fillers, enqueues int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fillers, c.enqueues
}

// queued waits, for at most a minute, for the autofill a write started off
// its request to write to the outbox.
func (c *autofillCount) queued() {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, e := c.counted(); e > 0 {
			return
		}
	}
}

// newRows is n new rows for a batch to make, each with a note.
func (s *fillScene) newRows(n int) []RowInput {
	out := make([]RowInput, n)
	for i := range out {
		out[i] = RowInput{Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("new note %d", i)}}
	}
	return out
}

// TestABatchsNewRowsAutofillAsOneAction (V-1532): the rows a batch makes (a
// paste past the last row, an import) have their auto AI columns filled, as
// the row CreateRow makes has. A batch named only its changed cells to its
// autofill, so a new row's AI columns were left empty: a member's 1000-row
// import queued no turn. A batch's new rows are one action, so one autofill:
// one filler, one change set of the writer's, whose one undo empties every
// new row's AI cells, and one write to the outbox for the cells the AI's rate
// doesn't reach now, a turn a row. A batch of one new row is as CreateRow's
// one row: one of each, its turn the same columns.
func TestABatchsNewRowsAutofillAsOneAction(t *testing.T) {
	for _, c := range []struct{ rows, allowed int }{{1, 0}, {40, 15}} {
		t.Run(fmt.Sprintf("%d rows", c.rows), func(t *testing.T) {
			s := newFillScene(t)
			gist, tone := s.auto("Gist"), s.auto("Tone")
			member := s.w.member.UserID
			s.person = dgraphStruct.DgraphUser{Uid: "0x2", Uuid: member.String()}
			count := s.countAutofill()
			s.allowed = c.allowed // the AI's rate reaches this many cells now; the rest go to the background
			calls := integration.CountStoreCalls(t, s.w.env, noGraph)
			made, err := Batch(calls.Context(s.w.ctx), s.tb.Id, BatchInput{Kind: "paste", Create: s.newRows(c.rows)}, s.w.member)
			if err != nil || len(made.Created) != c.rows {
				t.Fatalf("the member's %d new rows: %v", c.rows, err)
			}
			first := len(s.rows)
			for _, r := range made.Created {
				s.rows = append(s.rows, r.Id)
			}
			count.queued()
			settled(calls)
			f, e := count.counted()
			sets := s.fillSetsOf(member)
			t.Logf("the member's %d new rows' autofill: %d fillers, %d change sets, %d writes to the outbox holding %d turns, %d statements in all", c.rows, f, len(sets), e, len(s.queued), calls.Statements())
			if f != 1 || len(sets) != 1 || e != 1 {
				t.Fatalf("the %d new rows' autofill took %d fillers, started %d change sets and wrote to the outbox %d times; want 1, 1 and 1: the batch's new rows filled as one action", c.rows, f, len(sets), e)
			}
			now := min(c.allowed, 2*c.rows) // the cells filled in the request, two a row in the rows' order
			if len(s.queued) != c.rows-now/2 {
				t.Fatalf("the outbox write holds %d turns; want %d, one for each new row the rate left", len(s.queued), c.rows-now/2)
			}
			turn := s.queued[0].Entities["fields"]
			s.allowed = 2 * c.rows
			s.turns(len(s.queued))
			for i := first; i < len(s.rows); i++ {
				if s.cell(i, gist) == "" || s.cell(i, tone) == "" {
					t.Fatalf("new row %d's Gist and Tone are %q and %q; want both filled", i-first, s.cell(i, gist), s.cell(i, tone))
				}
			}
			if after := s.fillSetsOf(member); len(after) != 1 || after[0] != sets[0] {
				t.Fatalf("after the turns the new rows' autofill is the change sets %v; want the one it started, %s", after, sets[0])
			}
			if _, err := Undo(s.w.ctx, s.tb.Id, &sets[0], s.w.member); err != nil {
				t.Fatalf("the member undoes their new rows' autofill: %v", err)
			}
			for i := first; i < len(s.rows); i++ {
				if g, o := s.cell(i, gist), s.cell(i, tone); g != "" || o != "" {
					t.Fatalf("after one undo new row %d's Gist and Tone are %q and %q; want every new row's both empty again", i-first, g, o)
				}
			}
			if c.rows > 1 {
				return
			}
			// The one row CreateRow makes: the same autofill as the 1-row batch's.
			byRow := s.countAutofill()
			s.queued, s.allowed = nil, 0
			if _, err := CreateRow(s.w.ctx, s.tb.Id, s.newRows(1)[0], s.w.member); err != nil {
				t.Fatalf("the member's CreateRow: %v", err)
			}
			byRow.queued()
			f, e = byRow.counted()
			if sets := s.fillSetsOf(member); f != 1 || e != 1 || len(sets) != 2 || len(s.queued) != 1 || s.queued[0].Entities["fields"] != turn {
				t.Fatalf("CreateRow's new row's autofill: %d fillers, %d change sets in all, %d writes to the outbox holding %d turns; want as the 1-row batch's: 1, 2 (its and the batch's), 1 holding 1 of the columns %q", f, len(sets), e, len(s.queued), turn)
			}
		})
	}
}

// TestAMixedBatchsAutofillIsOneForItsNewAndItsChangedRows (V-1532): a batch
// that makes rows and changes others (a paste running past the last row) is
// one action, so one autofill fills its new rows' AI columns with its
// changed rows': one filler, one change set and one write to the outbox, not
// one autofill for the changed rows and none for the new.
func TestAMixedBatchsAutofillIsOneForItsNewAndItsChangedRows(t *testing.T) {
	s := newFillScene(t)
	gist, tone := s.auto("Gist"), s.auto("Tone")
	count := s.countAutofill()
	s.allowed = 10 // five rows' two cells now; the rest go to the background
	paste := BatchInput{Kind: "paste", Create: s.newRows(20)}
	for i, r := range s.rows {
		paste.Patch = append(paste.Patch, PatchInput{Row: r, Values: map[string]interface{}{s.notes.Id.String(): fmt.Sprintf("pasted note %d", i)}})
	}
	calls := integration.CountStoreCalls(t, s.w.env, noGraph)
	made, err := Batch(calls.Context(s.w.ctx), s.tb.Id, paste, s.w.me)
	if err != nil || len(made.Created) != 20 || len(made.Updated) != len(s.rows) {
		t.Fatalf("the paste of 20 new rows over %d: %v", len(s.rows), err)
	}
	for _, r := range made.Created {
		s.rows = append(s.rows, r.Id)
	}
	count.queued()
	settled(calls)
	f, e := count.counted()
	sets := s.fillSets()
	t.Logf("the mixed paste's autofill: %d fillers, %d change sets, %d writes to the outbox holding %d turns, %d statements in all", f, len(sets), e, len(s.queued), calls.Statements())
	if f != 1 || len(sets) != 1 || e != 1 {
		t.Fatalf("the mixed paste's autofill took %d fillers, started %d change sets and wrote to the outbox %d times; want 1, 1 and 1: one autofill for its new and its changed rows", f, len(sets), e)
	}
	if len(s.queued) != len(s.rows)-5 {
		t.Fatalf("the outbox write holds %d turns; want %d, one for each new or changed row the rate left", len(s.queued), len(s.rows)-5)
	}
	s.allowed = 2 * len(s.rows)
	s.turns(len(s.queued))
	for i := range s.rows {
		if s.cell(i, gist) == "" || s.cell(i, tone) == "" {
			t.Fatalf("after the turns row %d's Gist and Tone are %q and %q; want both filled, new or changed", i, s.cell(i, gist), s.cell(i, tone))
		}
	}
}

// TestAMembersNewRowsNeverAskOrQueueAColumnLockedToOthers (V-1532): the
// autofill of the rows a member's batch makes is ruled as the member, as
// their changed rows' is: a column the edit rules lock to the owner and the
// admins is left out before anything else, never asked of the model and
// never queued, and the columns the member may write are filled.
func TestAMembersNewRowsNeverAskOrQueueAColumnLockedToOthers(t *testing.T) {
	s := newFillScene(t)
	tags, gist := s.auto("Tags"), s.auto("Gist")
	lock := model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{gist.Id.String(): {}}}
	if _, _, err := model.SetEditRules(s.w.ctx, s.tb.Id, s.w.me.UserID, lock, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatal(err)
	}
	s.person = dgraphStruct.DgraphUser{Uid: "0x2", Uuid: s.w.member.UserID.String()}
	count := s.countAutofill()
	s.allowed = 5 // five cells now; the rest go to the background
	const n = 30
	made, err := Batch(s.w.ctx, s.tb.Id, BatchInput{Kind: "import", Create: s.newRows(n)}, s.w.member)
	if err != nil || len(made.Created) != n {
		t.Fatalf("the member's import of %d rows: %v", n, err)
	}
	first := len(s.rows)
	for _, r := range made.Created {
		s.rows = append(s.rows, r.Id)
	}
	count.queued()
	if f, e := count.counted(); f != 1 || e != 1 || s.model.n != 5 || len(s.queued) != n-5 {
		t.Fatalf("the member's import's autofill took %d fillers, asked the model %d times and wrote to the outbox %d times holding %d turns; want 1, 5 (Tags alone), 1 and %d", f, s.model.n, e, len(s.queued), n-5)
	}
	for _, q := range s.queued {
		if q.Entities["fields"] != tags.Id.String() {
			t.Fatalf("row %s's turn fills the columns %q; want Tags (%s) alone: never the locked Gist (%s)", q.Entities["row"], q.Entities["fields"], tags.Id, gist.Id)
		}
	}
	s.allowed = 2 * n
	s.turns(len(s.queued))
	if s.model.n != n {
		t.Fatalf("the member's import's autofill asked the model %d times; want %d, Tags alone", s.model.n, n)
	}
	for i := first; i < len(s.rows); i++ {
		if s.cell(i, tags) == "" || s.cell(i, gist) != "" {
			t.Fatalf("new row %d's Tags and Gist are %q and %q; want Tags filled, the locked Gist empty", i-first, s.cell(i, tags), s.cell(i, gist))
		}
	}
}
