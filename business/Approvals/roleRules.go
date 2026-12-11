package business

// Status rules by role (jira-14): "who moves tasks here" may name roles, the
// built-in ones by name and the workspace's own by id, beside the project's
// admins, who always may (they change the rule). whoMay decides a move.

import (
	"context"
	"errors"
	"fmt"
	"slices"

	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	workRoleModel "github.com/akashc777/OneCamp/models/postgres/WorkRole"
	"github.com/google/uuid"
)

// MaxRoles bounds the roles a rule names.
const MaxRoles = 10

var (
	// ErrNoRoles is a rule for roles that names none.
	ErrNoRoles = errors.New("pick which roles may move tasks there")
	// ErrNotARole is a role that isn't a built-in one or one of the
	// workspace's own.
	ErrNotARole = errors.New("a rule names Members, Commenters, Viewers or the workspace's own roles")
)

// Seam for tests: the workspace's own roles.
var workRoles = workRoleModel.List

// builtInWords is how a refusal names a built-in role.
var builtInWords = map[workAccess.Role]string{
	workAccess.RoleMember:    "Members",
	workAccess.RoleCommenter: "Commenters",
	workAccess.RoleViewer:    "Viewers",
}

// cleanRoles is the roles a rule names, each once, in their order: the
// built-in ones below admin by name (an admin always may, so "admin" is
// dropped) and the workspace's live roles by id, read once.
func cleanRoles(ctx context.Context, in []string) ([]string, error) {
	var out []string
	var custom []string
	for _, r := range in {
		if role, ok := workAccess.ParseRole(r); ok {
			if role != workAccess.RoleAdmin && !slices.Contains(out, r) {
				out = append(out, r)
			}
			continue
		}
		id, err := uuid.Parse(r)
		if err != nil {
			return nil, ErrNotARole
		}
		if !slices.Contains(custom, id.String()) {
			custom = append(custom, id.String())
		}
	}
	if len(custom) > 0 {
		live, err := workRoles(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range custom {
			if !slices.ContainsFunc(live, func(w *workRoleModel.Role) bool { return w.ID.String() == id }) {
				return nil, ErrNotARole
			}
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoRoles
	}
	if len(out) > MaxRoles {
		return nil, errors.New("a rule names at most 10 roles")
	}
	return out, nil
}

// rolesWords names the project's admins and roles, for a refusal: a removed
// role of the workspace's own goes unnamed. Read only on a refusal, and the
// workspace's roles once, only when it names one of them.
func rolesWords(ctx context.Context, roles []string) string {
	words := []string{"the project's admins"}
	var live []*workRoleModel.Role
	if slices.ContainsFunc(roles, func(r string) bool { _, builtIn := workAccess.ParseRole(r); return !builtIn }) {
		live, _ = workRoles(ctx)
	}
	for _, r := range roles {
		if role, ok := workAccess.ParseRole(r); ok {
			if w, named := builtInWords[role]; named {
				words = append(words, w)
			}
			continue
		}
		if i := slices.IndexFunc(live, func(w *workRoleModel.Role) bool { return w.ID.String() == r }); i >= 0 {
			words = append(words, live[i].Name)
		}
	}
	return and(words)
}

// rolesRefusal is a rule for roles refusing a move into status, before its
// roles are worded (allowed is pure; worded reads their names once).
type rolesRefusal struct {
	roles  []string
	status string
}

func (r *rolesRefusal) Error() string {
	return "Only the roles this rule names move tasks to " + r.status + "."
}

// worded is err with a rolesRefusal put in words (rolesWords); any other
// error as it is.
func worded(ctx context.Context, err error) error {
	var r *rolesRefusal
	if errors.As(err, &r) {
		return &taskBusiness.StatusRefusal{Why: fmt.Sprintf("Only %s move tasks to %s.", rolesWords(ctx, r.roles), r.status)}
	}
	return err
}
