// Package business (WorkRole) is a workspace's own project roles (jira-14):
// a name and the member's capabilities it adds to reading, which
// business/WorkAccess decides by (customRoles.go). Who may do what:
//
//   - every member of the workspace reads them (a project's role picker
//     lists them); a guest reads none, since a guest holds no project role;
//   - the workspace's admins make, change and remove them, in the app (the
//     /admin routes; an API token carries no admin powers);
//   - whoever manages a project's people gives one to someone in it
//     (business/Project.SetCustomRole).
//
// A removed role is kept, marked; those who held it hold their row's role
// again, never more, since every read joins live roles only.
package business

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	model "github.com/akashc777/OneCamp/models/postgres/WorkRole"
	"github.com/google/uuid"
)

// MaxName is how long a role's name may be, in characters.
const MaxName = 40

// Most is how many live roles a workspace keeps.
const Most = model.Most

var (
	// ErrName is a name that's empty, too long, or a built-in role's.
	ErrName = errors.New("give the role a name of up to 40 characters that isn't Admin, Member, Commenter or Viewer")
	// ErrNothingAdded is a role that adds nothing to reading: that is a
	// viewer.
	ErrNothingAdded = errors.New("pick at least one thing the role can do: a role that only reads is a Viewer")
	// ErrNotACapability is a capability the app doesn't know.
	ErrNotACapability = errors.New("a role adds only what a member can do")
)

// Re-exported so controllers name the model's refusals without importing it.
var (
	ErrFull      = model.ErrFull
	ErrNameTaken = model.ErrNameTaken
	ErrNotFound  = model.ErrNotFound
)

// Role is one of the workspace's own roles.
type Role = model.Role

// Input is a role as an admin writes it.
type Input struct {
	Name string   `json:"name"`
	Adds []string `json:"adds"`
}

// Seams for tests: the rows.
var (
	list   = model.List
	get    = model.Get
	create = model.Create
	update = model.Update
	remove = model.Remove
)

// clean is the input's name trimmed and its capabilities in the app's order,
// each once, or why not. Pure.
func clean(in Input) (string, []string, error) {
	name := strings.Join(strings.Fields(in.Name), " ")
	if name == "" || utf8.RuneCountInString(name) > MaxName {
		return "", nil, ErrName
	}
	if _, builtIn := workAccess.ParseRole(strings.ToLower(name)); builtIn {
		return "", nil, ErrName
	}
	for _, a := range in.Adds {
		if _, ok := workAccess.CapabilityNamed(a); !ok {
			return "", nil, ErrNotACapability
		}
	}
	var adds []string
	for _, c := range workAccess.Capabilities {
		if slices.Contains(in.Adds, c.Name) {
			adds = append(adds, c.Name)
		}
	}
	if len(adds) == 0 {
		return "", nil, ErrNothingAdded
	}
	return name, adds, nil
}

// List is the workspace's live roles, by name.
func List(ctx context.Context) ([]*Role, error) { return list(ctx) }

// Get is the live role with id.
func Get(ctx context.Context, id uuid.UUID) (*Role, error) { return get(ctx, id) }

// Create makes a role, by an admin (the route's gate).
func Create(ctx context.Context, in Input, by uuid.UUID) (*Role, error) {
	name, adds, err := clean(in)
	if err != nil {
		return nil, err
	}
	return create(ctx, name, adds, by)
}

// Update renames a role and sets what it adds, by an admin. Its holders hold
// the new set from their next request, and their rows its floor (FloorOf).
func Update(ctx context.Context, id uuid.UUID, in Input, by uuid.UUID) (*Role, error) {
	name, adds, err := clean(in)
	if err != nil {
		return nil, err
	}
	return update(ctx, id, name, adds, string(workAccess.FloorOf(adds)), by)
}

// Remove takes a role away, by an admin.
func Remove(ctx context.Context, id, by uuid.UUID) error { return remove(ctx, id, by) }
