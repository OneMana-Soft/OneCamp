package business

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// awayWorld is AnswerForAway's seams over a few people: who is away until
// when, the DM's people, the claims (a unique key, as the table's), and the
// lines written.
type awayWorld struct {
	mu      sync.Mutex
	away    map[string]time.Time // person uuid -> the end of their time off
	people  map[string]*dgraphStruct.DgraphUser
	claims  map[string]bool
	lines   []Line
	words   []string
	authors []string
	reads   int
}

func newAwayWorld(t *testing.T) *awayWorld {
	w := &awayWorld{away: map[string]time.Time{}, people: map[string]*dgraphStruct.DgraphUser{}, claims: map[string]bool{}}
	wasAway, wasPeople, wasClaim, wasWrite := awayFor, peopleOf, claimAway, writeAwayLine
	t.Cleanup(func() { awayFor, peopleOf, claimAway, writeAwayLine = wasAway, wasPeople, wasClaim, wasWrite })
	awayFor = func(_ context.Context, _ *userModels.UserInfo, person uuid.UUID) (string, time.Time) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.reads++
		end, ok := w.away[person.String()]
		if !ok {
			return "", time.Time{}
		}
		return end.Format("2006-01-02"), end
	}
	peopleOf = func(_ context.Context, grp string) ([]*dgraphStruct.DgraphUser, error) {
		var out []*dgraphStruct.DgraphUser
		for id, p := range w.people {
			if strings.Contains(grp, id) {
				out = append(out, p)
			}
		}
		return out, nil
	}
	claimAway = func(_ context.Context, person uuid.UUID, grp string, until time.Time) (bool, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		k := person.String() + "|" + grp + "|" + until.UTC().String()
		if w.claims[k] {
			return false, nil
		}
		w.claims[k] = true
		return true, nil
	}
	writeAwayLine = func(_ context.Context, _ Ref, actor *dgraphStruct.DgraphUser, l Line, text string) (string, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.lines, w.words, w.authors = append(w.lines, l), append(w.words, text), append(w.authors, actor.Uuid)
		return uuid.NewString(), nil
	}
	return w
}

// member is a workspace member named name, at the keyboard, in w.
func (w *awayWorld) member(name string) *userModels.UserInfo {
	u := &userModels.UserInfo{}
	u.UserPostgresInfo.Id = uuid.New()
	u.UserPostgresInfo.EmailID = name + "@example.com"
	u.UserDgraphInfo.Uuid = u.UserPostgresInfo.Id.String()
	u.UserDgraphInfo.Uid = "0x" + name
	u.UserDgraphInfo.UserFullName = name + " Sharma"
	w.people[u.UserDgraphInfo.Uuid] = &u.UserDgraphInfo
	return u
}

func dmOf(a, b *userModels.UserInfo) Ref {
	return Ref{Kind: KindDM, ID: helpers.GetGroupingId(a.UserDgraphInfo.Uuid, b.UserDgraphInfo.Uuid)}
}

// A member writing to someone whose time off runs now gets ONE line in the
// DM, "<first name> is away until <day>", by the sender's send (never a
// message from the away person), with nothing of the time off but the day;
// a second send in the same span writes nothing; a new span writes again.
func TestADirectMessageToSomeoneAwayAnswersOncePerSpan(t *testing.T) {
	w := newAwayWorld(t)
	maya, priya := w.member("Maya"), w.member("Priya")
	end := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	w.away[priya.UserDgraphInfo.Uuid] = end
	ctx := context.Background()

	AnswerForAway(ctx, maya, dmOf(maya, priya))
	AnswerForAway(ctx, maya, dmOf(maya, priya))
	if len(w.lines) != 1 {
		t.Fatalf("two sends in one span wrote %d lines, want 1", len(w.lines))
	}
	l := w.lines[0]
	if l.Kind != LinePersonAway || l.Actor != priya.UserDgraphInfo.Uuid || l.Back != "2026-11-28" || len(l.Targets) != 0 || l.Name != "" {
		t.Errorf("the line's facts are %+v", l)
	}
	if w.words[0] != "Priya is away until Saturday 28 November" {
		t.Errorf("the line says %q", w.words[0])
	}
	if w.authors[0] != maya.UserDgraphInfo.Uuid {
		t.Errorf("the line is by %s, want the sender's send, never the away person's", w.authors[0])
	}
	w.away[priya.UserDgraphInfo.Uuid] = end.Add(72 * time.Hour)
	AnswerForAway(ctx, maya, dmOf(maya, priya))
	if len(w.lines) != 2 {
		t.Errorf("a new span wrote %d lines in all, want 2", len(w.lines))
	}
}

// Two sends at the same moment write one line: the claim is the table's
// unique key, so only one of them gets it.
func TestTwoSendsAtOnceWriteOneLine(t *testing.T) {
	w := newAwayWorld(t)
	maya, priya := w.member("Maya"), w.member("Priya")
	w.away[priya.UserDgraphInfo.Uuid] = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); AnswerForAway(context.Background(), maya, dmOf(maya, priya)) }()
	}
	wg.Wait()
	if len(w.lines) != 1 {
		t.Fatalf("eight sends at once wrote %d lines, want 1", len(w.lines))
	}
}

// Loop safety: A and B are both away and write to each other several times:
// one line about B and one about A for those spans, never a ping-pong.
func TestTwoPeopleAwayGetOneLineEachAndNoPingPong(t *testing.T) {
	w := newAwayWorld(t)
	a, b := w.member("Asha"), w.member("Ben")
	w.away[a.UserDgraphInfo.Uuid] = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	w.away[b.UserDgraphInfo.Uuid] = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		AnswerForAway(ctx, a, dmOf(a, b))
		AnswerForAway(ctx, b, dmOf(b, a))
	}
	about := map[string]int{}
	for _, l := range w.lines {
		about[l.Actor]++
	}
	if len(w.lines) != 2 || about[a.UserDgraphInfo.Uuid] != 1 || about[b.UserDgraphInfo.Uuid] != 1 {
		t.Fatalf("both away wrote %d lines (%v), want one about each", len(w.lines), about)
	}
}

// No line for a sender who isn't a person at the keyboard (a guest, a
// connected org's external, a bot, an API token, an agent run or a
// schedule): nothing is read for them. None to a bot, none in a group or a
// channel, none for an import, and none for the away person's own sends.
func TestOnlyAPersonWritingToAPersonInADirectMessageIsAnswered(t *testing.T) {
	w := newAwayWorld(t)
	maya, priya := w.member("Maya"), w.member("Priya")
	w.away[priya.UserDgraphInfo.Uuid] = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	guest, external, bot := w.member("Guest"), w.member("Ext"), w.member("Bot")
	guest.UserPostgresInfo.IsExternal = true
	external.UserDgraphInfo.IsExternal = true
	bot.UserDgraphInfo.IsBot = true
	refused := map[string]struct {
		ctx context.Context
		who *userModels.UserInfo
	}{
		"a guest":                    {ctx, guest},
		"a connected org's external": {ctx, external},
		"a bot":                      {ctx, bot},
		"an API token":               {context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString()), maya},
		"work a token queued":        {helpers.WithActsThroughToken(ctx), maya},
		"an agent run or schedule":   {auditBusiness.WithInitiator(ctx, auditBusiness.InitiatorPerson), maya},
		"an import":                  {context.WithValue(ctx, helpers.BulkImportContextKey, true), maya},
	}
	for name, c := range refused {
		w.reads = 0
		AnswerForAway(c.ctx, c.who, dmOf(c.who, priya))
		if len(w.lines) != 0 || w.reads != 0 {
			t.Errorf("%s: %d lines, %d reads", name, len(w.lines), w.reads)
		}
	}
	AnswerForAway(ctx, priya, dmOf(priya, maya))
	if len(w.lines) != 0 {
		t.Errorf("the away person's own send wrote a line")
	}
	agent := w.member("Agent")
	agent.UserDgraphInfo.IsBot = true
	w.away[agent.UserDgraphInfo.Uuid] = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	AnswerForAway(ctx, maya, dmOf(maya, agent))
	if len(w.lines) != 0 {
		t.Errorf("a bot recipient wrote %d lines", len(w.lines))
	}
	// Nor for a person who has left (deactivated) with time off still on
	// their calendar: no one is there to be away.
	gone := w.member("Gone")
	since := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	gone.UserDgraphInfo.DeletedAt = &since
	w.away[gone.UserDgraphInfo.Uuid] = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	AnswerForAway(ctx, maya, dmOf(maya, gone))
	if len(w.lines) != 0 {
		t.Errorf("a person who has left wrote %d lines", len(w.lines))
	}
	// A group or a channel whose id names Maya and Priya (as a DM's does):
	// only its kind holds it, so nothing is read and no line is written.
	w.reads = 0
	both := dmOf(maya, priya).ID
	for _, ref := range []Ref{{Kind: KindGroup, ID: both}, {Kind: KindChannel, ID: both}} {
		AnswerForAway(ctx, maya, ref)
	}
	if len(w.lines) != 0 || w.reads != 0 {
		t.Errorf("a group or a channel wrote %d lines, %d reads", len(w.lines), w.reads)
	}
}
