package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestARoleIsANameAndAMembersCapabilities(t *testing.T) {
	for _, c := range []struct {
		in       Input
		name     string
		adds     string
		want     error
		describe string
	}{
		{Input{Name: "  Release   manager ", Adds: []string{"set_status", "comment", "set_status"}}, "Release manager", "comment,set_status", nil, "trimmed, each capability once, in the app's order"},
		{Input{Name: "", Adds: []string{"comment"}}, "", "", ErrName, "no name"},
		{Input{Name: strings.Repeat("é", MaxName+1), Adds: []string{"comment"}}, "", "", ErrName, "a name too long"},
		{Input{Name: "Viewer", Adds: []string{"comment"}}, "", "", ErrName, "a built-in role's name"},
		{Input{Name: "Readers"}, "", "", ErrNothingAdded, "adding nothing"},
		{Input{Name: "Boss", Adds: []string{"manage_people"}}, "", "", ErrNotACapability, "an admin's power"},
	} {
		name, adds, err := clean(c.in)
		if !errors.Is(err, c.want) || name != c.name || strings.Join(adds, ",") != c.adds {
			t.Errorf("%s: %q %v %v", c.describe, name, adds, err)
		}
	}
}

func TestAChangedRoleGivesItsRowsItsFloor(t *testing.T) {
	old := update
	t.Cleanup(func() { update = old })
	var floor string
	update = func(_ context.Context, _ uuid.UUID, _ string, _ []string, f string, _ uuid.UUID) (*Role, error) {
		floor = f
		return &Role{}, nil
	}
	for adds, want := range map[string]string{"comment,create_tasks": "commenter", "create_tasks": "viewer"} {
		if _, err := Update(context.Background(), uuid.New(), Input{Name: "R", Adds: strings.Split(adds, ",")}, uuid.New()); err != nil || floor != want {
			t.Errorf("%s: floor %q %v, want %q", adds, floor, err, want)
		}
	}
}
