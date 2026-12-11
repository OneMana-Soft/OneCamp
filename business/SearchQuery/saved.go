package business

// Saved searches (rows asana-13, jira-13 and linear-31): a search kept by name
// as a view on the 'search' scope of the one saved-view model
// (business/TaskView, task_views). Its state is the text as its saver typed
// it and the tree Build made of that text as them, so the search means what
// they meant whenever anyone runs it, and it runs as whoever runs it: the
// compilers read the tree's ids inside the runner's own reach, and Format
// writes it back for the runner, a value they may not see as "(hidden)".
//
// A saved search's state never goes back to anyone as kept: the text names
// what its saver saw, and the tree holds ids.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
)

// ErrNoSearch is a saved search's state without a search that runs.
var ErrNoSearch = errors.New("no search that runs, to save")

// savedState is a saved search's state as kept.
type savedState struct {
	Q    string          `json:"q"`
	Spec *querySpec.Spec `json:"spec,omitempty"`
}

// SavedState is the state a saved search keeps for the state sent
// ({"q": text}): the text, and its tree built as who in search mode.
// ErrNoSearch for no text, or text that doesn't run as it stands.
func SavedState(ctx context.Context, who accessBusiness.Subject, state json.RawMessage) (json.RawMessage, error) {
	var in savedState
	if err := json.Unmarshal(state, &in); err != nil || strings.TrimSpace(in.Q) == "" {
		return nil, ErrNoSearch
	}
	asker, err := AskerOf(ctx, who)
	if err != nil {
		return nil, err
	}
	spec, issues := Build(ctx, asker, in.Q, querySpec.Scope{Kind: querySpec.ScopeSearch}, ModeSearch)
	if !Runs(issues) || spec.Filter == nil {
		return nil, ErrNoSearch
	}
	return json.Marshal(savedState{Q: in.Q, Spec: &spec})
}

// SavedSpec is the tree a saved search's state keeps; false when it keeps
// none.
func SavedSpec(state json.RawMessage) (querySpec.Spec, bool) {
	var kept savedState
	if json.Unmarshal(state, &kept) != nil || kept.Spec == nil || kept.Spec.Filter == nil {
		return querySpec.Spec{}, false
	}
	return *kept.Spec, true
}

// AskerOf is who as Build and Format read them: with their address, by
// which the public demo keeps people from its shared visitor.
func AskerOf(ctx context.Context, who accessBusiness.Subject) (Asker, error) {
	email, _, _, err := userEmail(ctx, who.UserUUID)
	return Asker{Subject: who, Email: email}, err
}
