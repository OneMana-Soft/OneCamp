package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	globalSearch "github.com/akashc777/OneCamp/business/GlobalSearch"
	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	taskViewBusiness "github.com/akashc777/OneCamp/business/TaskView"
	"github.com/google/uuid"
)

func savedSearchIs(t *testing.T, spec querySpec.Spec, err error) *[]uuid.UUID {
	t.Helper()
	saved := savedSearch
	t.Cleanup(func() { savedSearch = saved })
	var asked []uuid.UUID
	savedSearch = func(_ context.Context, who accessBusiness.Subject, id uuid.UUID) (querySpec.Spec, error) {
		if who.UserUUID != sam.UserDgraphInfo.Uuid {
			t.Errorf("the saved search was read for %q, not the asker", who.UserUUID)
		}
		asked = append(asked, id)
		return spec, err
	}
	return &asked
}

// A saved search runs what it keeps, as the asker; the text it sends back is
// what it keeps as the asker reads it, never anything they typed beside it.
func TestASavedSearchRunsWhatItKeepsAsTheAsker(t *testing.T) {
	got := searchWith(t, globalSearch.Result{Totals: map[string]int{}}, nil)
	kept := querySpec.Spec{Scope: querySpec.Scope{Kind: querySpec.ScopeSearch},
		Filter: &querySpec.Filter{Field: "text", Operator: querySpec.OperatorContains, Values: []querySpec.Value{{Text: "launch"}}}}
	id := uuid.New()
	asked := savedSearchIs(t, kept, nil)
	rec := postSearch(t, `{"view": "`+id.String()+`", "q": "something else"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var answer struct {
		Data struct {
			Query struct {
				Runs bool   `json:"runs"`
				Text string `json:"text"`
			} `json:"query"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 1 || (*asked)[0] != id {
		t.Errorf("the saved search read: %v, want %s", *asked, id)
	}
	if got.calls != 1 || got.spec.Filter == nil || got.spec.Filter.Values[0].Text != "launch" || got.reach.UserUUID != sam.UserDgraphInfo.Uuid {
		t.Errorf("ran %+v as %q, want what the view keeps as the asker", got.spec.Filter, got.reach.UserUUID)
	}
	if !answer.Data.Query.Runs || answer.Data.Query.Text != "launch" {
		t.Errorf("the query as read: %+v, want the kept search's text", answer.Data.Query)
	}
}

// A saved search the asker may not read answers exactly as one that isn't
// there, and as an id that isn't one; a store that fails says so, and none
// of them runs anything.
func TestASavedSearchNobodyMayReadIsNotFound(t *testing.T) {
	for name, tc := range map[string]struct {
		view string
		err  error
		want int
	}{
		"someone else's":  {uuid.NewString(), taskViewBusiness.ErrNotFound, http.StatusNotFound},
		"not an id":       {"not-an-id", nil, http.StatusNotFound},
		"the store fails": {uuid.NewString(), errors.New("down"), http.StatusServiceUnavailable},
	} {
		got := searchWith(t, globalSearch.Result{}, nil)
		asked := savedSearchIs(t, querySpec.Spec{}, tc.err)
		rec := postSearch(t, `{"view": "`+tc.view+`"}`)
		if rec.Code != tc.want || got.calls != 0 {
			t.Errorf("%s: status %d (want %d), searches run %d", name, rec.Code, tc.want, got.calls)
		}
		if name == "not an id" && len(*asked) != 0 {
			t.Errorf("an id that isn't one was looked up")
		}
	}
}

// A saved search goes back to its reader only in their own terms: what its
// saver's tree points at that the reader may not see is "(hidden)" in the
// spec, with no id, as in the text, and the saver's label never goes; the
// search still runs the tree as kept.
func TestASavedSearchNeverSendsItsSaversNames(t *testing.T) {
	got := searchWith(t, globalSearch.Result{Totals: map[string]int{}}, nil)
	kept := querySpec.Spec{Scope: querySpec.Scope{Kind: querySpec.ScopeSearch},
		Filter: &querySpec.Filter{Field: "text", Operator: querySpec.OperatorContains,
			Values: []querySpec.Value{{Text: "budget", ID: "7d1f0a52-0000-4000-8000-00000000c0de", Label: "#secret-merger"}}}}
	savedSearchIs(t, kept, nil)
	rec := postSearch(t, `{"view": "`+uuid.NewString()+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, leak := range []string{"secret-merger", "00000000c0de"} {
		if strings.Contains(body, leak) {
			t.Errorf("the reader was sent the saver's %q: %s", leak, body)
		}
	}
	var answer struct {
		Data struct {
			Query struct {
				Text string         `json:"text"`
				Spec querySpec.Spec `json:"spec"`
			} `json:"query"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	q := answer.Data.Query
	if q.Spec.Filter == nil || len(q.Spec.Filter.Values) != 1 || q.Spec.Filter.Values[0] != (querySpec.Value{Label: "(hidden)"}) || q.Text != `"(hidden)"` {
		t.Errorf("the reader's query: %q %+v, want the value (hidden) in both", q.Text, q.Spec.Filter)
	}
	if got.calls != 1 || got.spec.Filter == nil || got.spec.Filter.Values[0].ID != kept.Filter.Values[0].ID {
		t.Errorf("ran %+v, want the tree as kept", got.spec.Filter)
	}
}
