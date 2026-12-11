//go:build integration

package integration_test

// Store audit D3: the three things the one link writer (domain/EntityLink
// links.go) takes from Dgraph, each checked on the test Dgraph: (1) an empty
// uid(var) is ONE new node across every mutation of a request (an event's
// node is made once, however many links it gets in one call); (2) an
// unquoted RFC3339Nano facet value is kept as a datetime and reads back
// under "linked_docs|added_at"; (3) dgexec.List reads with nil vars.
//
// Run: integ_rel.sh <wt> <log> '^TestStoreAuditD3DgraphAssumptions$'

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	"github.com/akashc777/OneCamp/models/dgexec"
	"github.com/google/uuid"
)

func TestStoreAuditD3DgraphAssumptions(t *testing.T) {
	w := newRefsWorld(t)
	ctx := context.Background()
	board := uuid.NewString()
	w.dg.Mutate(t, []map[string]any{{"dgraph.type": "Board", "board_uuid": board, "board_title": "Retro",
		"board_private": false, "board_deleted_at": "0001-01-01T00:00:00Z"}})
	event := uuid.NewString()
	at := time.Date(2026, 12, 3, 8, 0, 0, 123456789, time.UTC)
	put, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent, []entityLinkBusiness.Link{
		{Source: event, Kind: entityLinkBusiness.RefDoc, ID: w.id["plan"], At: at},
		{Source: event, Kind: entityLinkBusiness.RefBoard, ID: board, At: at.Add(time.Second)},
		{Source: event, Kind: entityLinkBusiness.RefTask, ID: w.id["task"], At: at.Add(2 * time.Second)},
	}, false)
	if err != nil || len(put) != 3 {
		t.Fatalf("put on a nodeless event: %d changed, err %v", len(put), err)
	}

	t.Run("(1) an empty uid(var) is one node across the request's mutations", func(t *testing.T) {
		var res struct {
			Q []struct {
				Type   []string         `json:"dgraph.type"`
				Docs   []map[string]any `json:"linked_docs"`
				Boards []map[string]any `json:"linked_boards"`
				Tasks  []map[string]any `json:"linked_tasks"`
			} `json:"q"`
		}
		q := `{ q(func: eq(cal_event_uuid, "` + event + `")) { dgraph.type linked_docs { uid } linked_boards { uid } linked_tasks { uid } } }`
		if err := json.Unmarshal(w.dg.Query(t, q), &res); err != nil {
			t.Fatal(err)
		}
		if len(res.Q) != 1 {
			t.Fatalf("nodes for the event: %d, want 1 (one blank node across three mutations)", len(res.Q))
		}
		n := res.Q[0]
		if len(n.Docs) != 1 || len(n.Boards) != 1 || len(n.Tasks) != 1 || strings.Join(n.Type, ",") != "CalEvent" {
			t.Fatalf("the node: type %v, %d docs, %d boards, %d tasks; want CalEvent with one of each", n.Type, len(n.Docs), len(n.Boards), len(n.Tasks))
		}
	})

	t.Run("(2) an unquoted RFC3339Nano facet is a datetime under linked_docs|added_at", func(t *testing.T) {
		raw := string(w.dg.Query(t, `{ q(func: eq(cal_event_uuid, "`+event+`")) { linked_docs @facets(added_at) { doc_uuid } } }`))
		if !strings.Contains(raw, `"linked_docs|added_at"`) {
			t.Fatalf("no linked_docs|added_at in %s", raw)
		}
		// 09:00+05:00 is 04:00Z: before the facet as a time, after it as text.
		raw = string(w.dg.Query(t, `{ q(func: eq(cal_event_uuid, "`+event+`")) { linked_docs @facets(ge(added_at, "2026-12-03T09:00:00+05:00")) { doc_uuid } } }`))
		if !strings.Contains(raw, w.id["plan"]) {
			t.Fatalf("the facet compares as text, not as a time: %s", raw)
		}
		got, err := entityLinkBusiness.EventLinks(ctx, []string{event})
		if err != nil || len(got[event]) != 3 {
			t.Fatalf("event links: %v, err %v", got, err)
		}
		if l := got[event][0]; l.Kind != entityLinkBusiness.RefDoc || !l.At.Equal(at) {
			t.Fatalf("first link %s at %s, want the doc at %s (nanoseconds kept)", l.Kind, l.At.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
		}
	})

	t.Run("(3) dgexec.List reads with nil vars", func(t *testing.T) {
		got, err := dgexec.List[struct {
			ID string `json:"cal_event_uuid"`
		}](ctx, `{ q(func: eq(cal_event_uuid, "`+event+`")) { cal_event_uuid } }`, nil, "q")
		if err != nil || len(got) != 1 || got[0].ID != event {
			t.Fatalf("List with nil vars: %v, err %v", got, err)
		}
	})
}
