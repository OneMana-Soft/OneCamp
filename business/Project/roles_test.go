package business

import (
	"context"
	"errors"
	"fmt"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	"reflect"
	"strings"
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	workRoleModel "github.com/akashc777/OneCamp/models/postgres/WorkRole"
	"github.com/google/uuid"
)

// fakeStores records each write to the rows and the graph, in order; a write
// whose name is in fail fails.
func fakeStores(t *testing.T, fail ...string) *[]string {
	t.Helper()
	sr, kr, ae, de, pp, im, ro, rm, mg := setRow, keepRows, addAdminEdge, dropAdminEdge, projectsPage, invalidateMemberships, rowsOf, rowsOfMany, mayBeGiven
	t.Cleanup(func() {
		setRow, keepRows, addAdminEdge, dropAdminEdge, projectsPage, invalidateMemberships, rowsOf, rowsOfMany, mayBeGiven = sr, kr, ae, de, pp, im, ro, rm, mg
	})
	var ops []string
	failing := func(op string) error {
		ops = append(ops, op)
		for _, f := range fail {
			if strings.HasPrefix(op, f) {
				return errors.New(op + " failed")
			}
		}
		return nil
	}
	setRow = func(_ context.Context, _, _ uuid.UUID, role string, _ uuid.UUID) error { return failing("row " + role) }
	addAdminEdge = func(context.Context, uuid.UUID, string) error { return failing("admin edge on") }
	dropAdminEdge = func(context.Context, string, string) error { return failing("admin edge off") }
	invalidateMemberships = func(context.Context, string) { ops = append(ops, "profile") }
	rowsOf = func(context.Context, uuid.UUID) (map[uuid.UUID]roleModel.Held, error) { return nil, nil }
	mayBeGiven = func(context.Context, *dgraphStruct.DgraphUser, string) error { return failing("asked") }
	return &ops
}

// A change of role writes the row first, then the admin edge, so a write that
// fails halfway leaves the person with less, never more (Work Access takes
// the lower of the two).
func TestSetRoleWritesTheLowerFirst(t *testing.T) {
	person := &dgraphStruct.DgraphUser{Uid: "0xben", Uuid: uuid.NewString()}
	for _, c := range []struct {
		name      string
		adminEdge bool
		to        workAccess.Role
		fail      []string
		want      []string
		err       bool
	}{
		{"a member made a viewer", false, workAccess.RoleViewer, nil, []string{"row viewer"}, false},
		{"an admin made a member", true, workAccess.RoleMember, nil, []string{"row member", "admin edge off", "profile"}, false},
		{"an admin made a commenter", true, workAccess.RoleCommenter, nil, []string{"row commenter", "admin edge off", "profile"}, false},
		{"a member made an admin", false, workAccess.RoleAdmin, nil, []string{"asked", "row admin", "admin edge on", "profile"}, false},
		{"a member the check refuses made an admin", false, workAccess.RoleAdmin, []string{"asked"}, []string{"asked"}, true},
		{"an admin kept one", true, workAccess.RoleAdmin, nil, []string{"row admin"}, false},
		{"the row can't be written", true, workAccess.RoleMember, []string{"row"}, []string{"row member"}, true},
		{"the edge can't be taken off", true, workAccess.RoleMember, []string{"admin edge off"}, []string{"row member", "admin edge off"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ops := fakeStores(t, c.fail...)
			err := SetRole(context.Background(), uuid.New(), uuid.New(), "0xproject", person, c.adminEdge, c.to)
			if (err != nil) != c.err || !reflect.DeepEqual(*ops, c.want) {
				t.Errorf("%v %v, want %v (error %v)", *ops, err, c.want, c.err)
			}
		})
	}
	ops := fakeStores(t)
	if err := SetRole(context.Background(), uuid.New(), uuid.New(), "0xproject", &dgraphStruct.DgraphUser{}, false, workAccess.RoleViewer); !errors.Is(err, ErrNotInProject) || len(*ops) != 0 {
		t.Errorf("someone with no graph node: %v %v", err, *ops)
	}
}

// A workspace role removed between its read and its row's write (CR-870 a)
// changes nothing more: no admin edge comes off, and the asker hears it's gone
// (the handler answers 404). Someone who holds it already keeps going as before.
func TestACustomRoleRemovedBeforeItsWriteChangesNothingMore(t *testing.T) {
	person := &dgraphStruct.DgraphUser{Uid: "0xben", Uuid: uuid.NewString()}
	qa := &workRoleModel.Role{ID: uuid.New(), Name: "QA", Adds: []string{"comment", "set_status"}}
	sc, lr := setCustomRow, liveRole
	t.Cleanup(func() { setCustomRow, liveRole = sc, lr })
	for _, c := range []struct {
		name    string
		changed bool
		live    error
		want    []string
		err     error
	}{
		{"given", true, nil, []string{"asked", "row commenter", "admin edge off", "profile"}, nil},
		{"held already", false, nil, []string{"asked", "row commenter", "live?", "admin edge off", "profile"}, nil},
		{"removed since its read", false, workRoleModel.ErrNotFound, []string{"asked", "row commenter", "live?"}, workRoleModel.ErrNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			ops := fakeStores(t)
			setCustomRow = func(_ context.Context, _, _ uuid.UUID, floor string, id, _ uuid.UUID) (bool, error) {
				*ops = append(*ops, "row "+floor)
				if id != qa.ID {
					t.Errorf("the row carries %v, want %v", id, qa.ID)
				}
				return c.changed, nil
			}
			liveRole = func(_ context.Context, id uuid.UUID) (*workRoleModel.Role, error) {
				*ops = append(*ops, "live?")
				return qa, c.live
			}
			err := SetCustomRole(context.Background(), uuid.New(), uuid.New(), "0xproject", person, true, qa)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) || !reflect.DeepEqual(*ops, c.want) {
				t.Errorf("%v %v, want %v (error %v)", *ops, err, c.want, c.err)
			}
		})
	}
}

// The sweep settles each project toward the lower of its edges and its rows.
func TestTheParitySweepGoesTowardTheLower(t *testing.T) {
	ana, ben, cy, dee := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	user := func(id uuid.UUID, uid string) *dgraphStruct.DgraphUser {
		return &dgraphStruct.DgraphUser{Uid: uid, Uuid: id.String()}
	}
	p := &dgraphStruct.DgraphProject{
		Uid: "0xp", Uuid: uuid.NewString(),
		Members: []*dgraphStruct.DgraphUser{user(ana, "0xana"), user(ben, "0xben"), user(cy, "0xcy")},
		Admins:  []*dgraphStruct.DgraphUser{user(ana, "0xana"), user(cy, "0xcy")},
	}
	rows := map[uuid.UUID]string{
		ana: "admin",  // as the graph
		cy:  "viewer", // lower than its admin edge: the edge goes
		dee: "member", // off the project: the row goes
	}
	want, drop := settled(p, rows)
	if got := map[uuid.UUID]string{ana: "admin", ben: "member", cy: "viewer"}; !reflect.DeepEqual(want, got) {
		t.Errorf("rows: %v, want %v", want, got)
	}
	if !reflect.DeepEqual(drop, []string{"0xcy"}) {
		t.Errorf("admin edges taken off: %v", drop)
	}

	// The pass: every project of every page, its rows read once for the
	// page (PR3, the BE audit's #34: a read per project, 15,000 an hour), and
	// a project already in step writes nothing.
	ops := fakeStores(t)
	steady := &dgraphStruct.DgraphProject{Uid: "0xq", Uuid: uuid.NewString(), Members: []*dgraphStruct.DgraphUser{user(ben, "0xben")}}
	projectsPage = func(_ context.Context, after string, _ int) ([]*dgraphStruct.DgraphProject, error) {
		if after != "" {
			t.Errorf("a second page was read after a short one (after %q)", after)
		}
		return []*dgraphStruct.DgraphProject{steady, p}, nil
	}
	rowsOf = func(context.Context, uuid.UUID) (map[uuid.UUID]roleModel.Held, error) {
		t.Error("a project's rows were read on their own")
		return nil, nil
	}
	reads := 0
	rowsOfMany = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]string, error) {
		reads++
		return map[uuid.UUID]map[uuid.UUID]string{uuid.MustParse(p.Uuid): rows, uuid.MustParse(steady.Uuid): {ben: "member"}}, nil
	}
	var kept map[uuid.UUID]string
	keepRows = func(_ context.Context, id uuid.UUID, roles map[uuid.UUID]string) (int, error) {
		kept = roles
		*ops = append(*ops, fmt.Sprintf("keep %d", len(roles)))
		return 2, nil
	}
	changed, err := SettleRoles(context.Background())
	if err != nil || reads != 1 || changed != 3 || !reflect.DeepEqual(*ops, []string{"admin edge off", "keep 3"}) || kept[cy] != "viewer" {
		t.Errorf("reads %d, changed %d %v, ops %v, kept %v", reads, changed, err, *ops, kept)
	}
	// A page whose rows can't be read stops the pass; the next starts over.
	rowsOfMany = func(context.Context, []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]string, error) {
		return nil, errors.New("rows unreadable")
	}
	if _, err := SettleRoles(context.Background()); err == nil {
		t.Error("an unreadable page didn't stop the pass")
	}
}

// The member list shows each person's role as Work Access decides it.
func TestTheMemberListShowsTheLowerRole(t *testing.T) {
	ana, ben, cy := uuid.New(), uuid.New(), uuid.New()
	fakeStores(t)
	rowsOf = func(context.Context, uuid.UUID) (map[uuid.UUID]roleModel.Held, error) {
		return map[uuid.UUID]roleModel.Held{ana: {Role: "member"}, ben: {Role: "commenter"}, cy: {Role: "admin"}}, nil
	}
	p := &dgraphStruct.DgraphProject{Uuid: uuid.NewString(), Members: []*dgraphStruct.DgraphUser{
		{Uuid: ana.String(), IsAdmin: true}, {Uuid: ben.String()}, {Uuid: cy.String()},
	}}
	if err := FillRoles(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range p.Members {
		got = append(got, m.ProjectRole)
	}
	// An admin edge with a member row is a member; a row above the edge is
	// the edge's.
	if want := []string{"member", "commenter", "member"}; !reflect.DeepEqual(got, want) {
		t.Errorf("roles %v, want %v", got, want)
	}
}

// Only a raise asks the one member check: a role above the one someone holds
// (the lower of their row and the admin edge) asks it, and a role taken down,
// or kept, does not.
func TestOnlyARaiseAsksTheMemberCheck(t *testing.T) {
	person := &dgraphStruct.DgraphUser{Uid: "0xben", Uuid: uuid.NewString()}
	who := uuid.MustParse(person.Uuid)
	for _, c := range []struct {
		name      string
		row       string
		adminEdge bool
		to        workAccess.Role
		asks      bool
	}{
		{"a viewer made a member", "viewer", false, workAccess.RoleMember, true},
		{"a member made a commenter", "", false, workAccess.RoleCommenter, false},
		{"a member kept one", "member", false, workAccess.RoleMember, false},
		{"an admin made a viewer", "admin", true, workAccess.RoleViewer, false},
		{"an admin by the edge whose row says viewer, made an admin", "viewer", true, workAccess.RoleAdmin, true},
		{"an admin kept one", "admin", true, workAccess.RoleAdmin, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ops := fakeStores(t)
			rowsOf = func(context.Context, uuid.UUID) (map[uuid.UUID]roleModel.Held, error) {
				return map[uuid.UUID]roleModel.Held{who: {Role: c.row}}, nil
			}
			if err := SetRole(context.Background(), uuid.New(), uuid.New(), "0xproject", person, c.adminEdge, c.to); err != nil {
				t.Fatal(err)
			}
			if asked := len(*ops) > 0 && (*ops)[0] == "asked"; asked != c.asks {
				t.Errorf("asked the member check: %v, want %v (%v)", asked, c.asks, *ops)
			}
		})
	}
}
