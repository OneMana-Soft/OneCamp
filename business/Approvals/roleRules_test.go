package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/Approvals"
	workRoleModel "github.com/akashc777/OneCamp/models/postgres/WorkRole"
	"github.com/google/uuid"
)

func TestARuleForRolesLetsInTheAdminsAndTheRolesItNames(t *testing.T) {
	qa := uuid.NewString()
	rule := &model.StatusRule{Who: "roles", Roles: []string{"member", qa}}
	for _, c := range []struct {
		name string
		held roleHeld
		want bool
	}{
		{"the project's admin", roleHeld{manages: true, role: "admin"}, true},
		{"a member", roleHeld{role: "member"}, true},
		{"QA", roleHeld{role: "commenter", custom: qa}, true},
		{"a commenter", roleHeld{role: "commenter"}, false},
		{"another custom role on a member's floor", roleHeld{role: "member", custom: uuid.NewString()}, false},
		{"someone outside the project", roleHeld{}, false},
	} {
		if got := whoMay(rule, uuid.NewString(), func() roleHeld { return c.held }); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	asked := false
	if !whoMay(&model.StatusRule{Who: "people", People: []string{"p"}}, "p", func() roleHeld { asked = true; return roleHeld{} }) || asked {
		t.Error("a rule for people asks no standing")
	}
	if heldBy(workAccess.Standing{Role: workAccess.RoleAdmin, ProjectUUID: "p"}, errors.New("unread")).manages {
		t.Error("a standing that couldn't be read holds nothing")
	}
}

func TestARuleNamesRolesThatExist(t *testing.T) {
	live := &workRoleModel.Role{ID: uuid.New(), Name: "QA"}
	old := workRoles
	t.Cleanup(func() { workRoles = old })
	reads := 0
	workRoles = func(context.Context) ([]*workRoleModel.Role, error) {
		reads++
		return []*workRoleModel.Role{live}, nil
	}
	got, err := cleanRoles(context.Background(), []string{"admin", "member", live.ID.String(), "member", strings.ToUpper(live.ID.String())})
	if err != nil || strings.Join(got, ",") != "member,"+live.ID.String() || reads != 1 {
		t.Errorf("cleaned %v %v (reads %d): admin dropped, each once, one read", got, err, reads)
	}
	for _, bad := range [][]string{nil, {"admin"}, {"owner"}, {uuid.NewString()}} {
		if _, err := cleanRoles(context.Background(), bad); err == nil {
			t.Errorf("%v was kept", bad)
		}
	}
	if words := rolesWords(context.Background(), []string{"member", live.ID.String(), uuid.NewString()}); words != "the project's admins, Members and QA" {
		t.Errorf("the refusal names %q", words)
	}
	// Built-in roles are worded without a read.
	reads = 0
	if words := rolesWords(context.Background(), []string{"member", "viewer"}); words != "the project's admins, Members and Viewers" || reads != 0 {
		t.Errorf("the refusal names %q (reads %d)", words, reads)
	}
	// allowed refuses unworded, without a read; worded names the roles once.
	refused := allowed(&model.StatusRule{Who: "roles", Roles: []string{live.ID.String()}}, &dgraphStruct.DgraphTask{}, "Done",
		&dgraphStruct.DgraphUser{Uuid: uuid.NewString()}, func() roleHeld { return roleHeld{role: "member"} })
	var r *taskBusiness.StatusRefusal
	if reads != 0 || errors.As(refused, &r) {
		t.Errorf("allowed read %d times or worded it: %v", reads, refused)
	}
	if err := worded(context.Background(), refused); !errors.As(err, &r) || r.Why != "Only the project's admins and QA move tasks to Done." || reads != 1 {
		t.Errorf("worded: %v (reads %d)", err, reads)
	}
	if other := errors.New("other"); worded(context.Background(), other) != other {
		t.Error("worded changed another error")
	}
}
