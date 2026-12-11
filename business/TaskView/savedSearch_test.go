package business

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

const keptSearch = `{"q":"from:@sam in:#launch","spec":{"scope":{"kind":"search"},"filter":{"field":"text","operator":"contains","values":[{"text":"launch"}]}}}`

// readerIs makes every read of who as a view's reader say me, and records
// whether their standing outside the workspace was asked for. As
// workAccess.ViewReaderOf reads it, that standing is known only when asked:
// a guest or a bot read without asking is taken for a member.
func readerIs(t *testing.T, me workAccess.ViewReader) *[]bool {
	t.Helper()
	savedReader, savedStandings := readerOf, standingsOf
	t.Cleanup(func() { readerOf, standingsOf = savedReader, savedStandings })
	var external []bool
	readerOf = func(_ context.Context, _ accessBusiness.Subject, needExternal bool) (workAccess.ViewReader, error) {
		external = append(external, needExternal)
		read := me
		read.External = me.External && needExternal
		return read, nil
	}
	standingsOf = func(context.Context, accessBusiness.Subject, []string) (map[string]workAccess.Standing, error) {
		return nil, nil
	}
	return &external
}

// A saved search is kept as SavedState builds it, as its saver; text that
// doesn't run is refused as a state that can't be saved; other lists' views
// keep their state as sent.
func TestASavedSearchIsKeptAsItsSaverBuiltIt(t *testing.T) {
	saved := searchState
	t.Cleanup(func() { searchState = saved })
	var builtFor string
	searchState = func(_ context.Context, who accessBusiness.Subject, state json.RawMessage) (json.RawMessage, error) {
		builtFor = who.UserUUID
		if string(state) == `{"q":""}` {
			return nil, searchQuery.ErrNoSearch
		}
		return json.RawMessage(keptSearch), nil
	}
	who := accessBusiness.Subject{UserUUID: "sam"}
	got, err := keptState(context.Background(), who, workAccess.ViewScopeSearch, json.RawMessage(`{"q":"from:@sam in:#launch"}`))
	if err != nil || string(got) != keptSearch || builtFor != "sam" {
		t.Errorf("kept %s (%v) built for %q", got, err, builtFor)
	}
	if _, err := keptState(context.Background(), who, workAccess.ViewScopeSearch, json.RawMessage(`{"q":""}`)); !errors.Is(err, ErrBadState) {
		t.Errorf("an empty search: %v, want ErrBadState", err)
	}
	builtFor = ""
	if got, err := keptState(context.Background(), who, workAccess.ViewScopeMine, json.RawMessage(`{"filters":[]}`)); err != nil || string(got) != `{"filters":[]}` || builtFor != "" {
		t.Errorf("a My Tasks view: %s %v (built for %q)", got, err, builtFor)
	}
	if err := CheckScope(workAccess.ViewScopeSearch); err != nil {
		t.Errorf("the search scope: %v", err)
	}
}

// The list of saved searches never carries what one keeps: not its saver's
// text, not its tree; whether a guest may read shared ones is always asked;
// someone else's own search isn't listed.
func TestSavedSearchesAreListedWithoutWhatTheyKeep(t *testing.T) {
	me, other := uuid.New(), uuid.New()
	external := readerIs(t, workAccess.ViewReader{Person: me})
	saved := visibleIn
	t.Cleanup(func() { visibleIn = saved })
	visibleIn = func(_ context.Context, _ uuid.UUID, scope string, withWorkspace bool, _ int) ([]taskViewModel.TaskView, error) {
		return []taskViewModel.TaskView{
			{Id: uuid.New(), Owner: me, Scope: scope, Name: "Mine", State: json.RawMessage(keptSearch), Visibility: taskViewModel.Personal},
			{Id: uuid.New(), Owner: other, Scope: scope, Name: "Shared", State: json.RawMessage(keptSearch), Visibility: taskViewModel.Workspace},
			{Id: uuid.New(), Owner: other, Scope: scope, Name: "Theirs", State: json.RawMessage(keptSearch), Visibility: taskViewModel.Personal},
		}, nil
	}
	list, err := ListFor(context.Background(), accessBusiness.Subject{UserUUID: me.String()}, workAccess.ViewScopeSearch)
	if err != nil {
		t.Fatal(err)
	}
	if len(*external) != 1 || !(*external)[0] {
		t.Errorf("whether the reader is outside the workspace was asked: %v", *external)
	}
	if len(list.Views) != 2 || list.Views[0].Name != "Mine" || list.Views[1].Name != "Shared" {
		t.Fatalf("listed %+v", list.Views)
	}
	for _, v := range list.Views {
		if string(v.State) != "{}" {
			t.Errorf("%s was listed with its state %s", v.Name, v.State)
		}
	}
	if !list.Save[taskViewModel.Workspace] || !list.Views[1].Rights.Read || list.Views[1].Rights.Change {
		t.Errorf("rights: save %v, shared %+v", list.Save, list.Views[1].Rights)
	}
}

// A saved search runs for whoever may read it, and for nobody else the same
// not found as for one that isn't there or isn't a search.
func TestASavedSearchRunsOnlyForItsReaders(t *testing.T) {
	owner, member := uuid.New(), uuid.New()
	personal, shared, list, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	saved := liveViews
	t.Cleanup(func() { liveViews = saved })
	liveViews = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]taskViewModel.TaskView, error) {
		all := map[uuid.UUID]taskViewModel.TaskView{
			personal: {Id: personal, Owner: owner, Scope: workAccess.ViewScopeSearch, Visibility: taskViewModel.Personal, State: json.RawMessage(keptSearch)},
			shared:   {Id: shared, Owner: owner, Scope: workAccess.ViewScopeSearch, Visibility: taskViewModel.Workspace, State: json.RawMessage(keptSearch)},
			list:     {Id: list, Owner: owner, Scope: workAccess.ViewScopeMine, Visibility: taskViewModel.Workspace, State: json.RawMessage(`{"filters":[]}`)},
		}
		out := map[uuid.UUID]taskViewModel.TaskView{}
		for _, id := range ids {
			if v, ok := all[id]; ok {
				out[id] = v
			}
		}
		return out, nil
	}
	for name, tc := range map[string]struct {
		me   workAccess.ViewReader
		id   uuid.UUID
		runs bool
	}{
		"the owner, their own":      {workAccess.ViewReader{Person: owner}, personal, true},
		"a member, someone's own":   {workAccess.ViewReader{Person: member}, personal, false},
		"an admin, someone's own":   {workAccess.ViewReader{Person: member, Admin: true}, personal, false},
		"a member, a shared one":    {workAccess.ViewReader{Person: member}, shared, true},
		"a guest, a shared one":     {workAccess.ViewReader{Person: member, External: true}, shared, false},
		"a member, a My Tasks view": {workAccess.ViewReader{Person: member}, list, false},
		"a member, one that's gone": {workAccess.ViewReader{Person: member}, gone, false},
	} {
		readerIs(t, tc.me)
		spec, err := SearchSpec(context.Background(), accessBusiness.Subject{UserUUID: tc.me.Person.String()}, tc.id)
		if tc.runs != (err == nil) || !tc.runs && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
		if tc.runs && (spec.Filter == nil || spec.Filter.Values[0].Text != "launch" || spec.Scope.Kind != querySpec.ScopeSearch) {
			t.Errorf("%s: ran %+v", name, spec)
		}
	}
}

// A guest or a bot may keep a search to themselves, never share it: changing
// their own search's visibility to the workspace is refused before anything
// is stored, and the store is never reached.
func TestAGuestOrABotNeverSharesTheirOwnSearch(t *testing.T) {
	outsider, id := uuid.New(), uuid.New()
	readerIs(t, workAccess.ViewReader{Person: outsider, External: true})
	savedOwners := ownersOf
	t.Cleanup(func() { ownersOf = savedOwners })
	ownersOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]taskViewModel.Owner, error) {
		return map[uuid.UUID]taskViewModel.Owner{id: {Person: outsider, Scope: workAccess.ViewScopeSearch, Visibility: taskViewModel.Personal}}, nil
	}
	ws := taskViewModel.Workspace
	var err error
	stored := false
	func() {
		// The store isn't there in a unit test: reaching it is a panic.
		defer func() { stored = recover() != nil }()
		_, err = Update(context.Background(), accessBusiness.Subject{UserUUID: outsider.String()}, id, Change{Visibility: &ws})
	}()
	if stored || !errors.Is(err, ErrVisibility) {
		t.Errorf("an outsider shares their own search: reached the store %v, %v; want ErrVisibility", stored, err)
	}
}
