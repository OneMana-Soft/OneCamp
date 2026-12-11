package business

import (
	"context"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	"reflect"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
	taskReadGeneration "github.com/akashc777/OneCamp/models/taskread/generation"
	"github.com/google/uuid"
)

// PageTasks is the one gather a page is readied over: the list's rows, then
// every board column's cards, each once.
func TestPageTasksGathersTheListAndEveryColumnOnce(t *testing.T) {
	if PageTasks(nil) != nil {
		t.Fatal("no page, yet tasks")
	}
	row, todo, done := &dgraphStruct.DgraphTask{Uuid: "row"}, &dgraphStruct.DgraphTask{Uuid: "todo"}, &dgraphStruct.DgraphTask{Uuid: "done"}
	p := &dgraphStruct.DgraphProject{Tasks: []*dgraphStruct.DgraphTask{row}}
	*p.Column("todo") = []*dgraphStruct.DgraphTask{todo}
	*p.Column("done") = []*dgraphStruct.DgraphTask{done}
	got := PageTasks(p)
	seen := map[string]int{}
	for _, task := range got {
		seen[task.Uuid]++
	}
	if len(got) != 3 || got[0] != row || seen["todo"] != 1 || seen["done"] != 1 {
		t.Fatalf("gathered %d tasks %v, want the row first and each card once", len(got), seen)
	}
	got[0] = nil
	if p.Tasks[0] != row {
		t.Fatal("the gather wrote through to the page's own list")
	}
}

// The read filter and the page's rights ask the reader's role in the same
// project: a reading request reads it once, and only projects not yet asked
// about; a write (no kept place) reads fresh each time.
func TestRolesOnceReadsEachProjectOncePerReadingRequest(t *testing.T) {
	old := rolesIn
	t.Cleanup(func() { rolesIn = old })
	me, p1, p2 := uuid.New(), uuid.New(), uuid.New()
	var asked [][]uuid.UUID
	rolesIn = func(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]roleModel.Held, bool, error) {
		asked = append(asked, ids)
		out := map[uuid.UUID]string{}
		for _, id := range ids {
			if id == p1 {
				out[id] = "admin"
			}
		}
		return rolesOnly(out), true, nil
	}
	ctx := taskReadGeneration.Cacheable(taskread.Install(context.Background()))
	for range 2 {
		rows, guest, err := rolesOnce(ctx, me, []uuid.UUID{p1})
		if err != nil || rows[p1].Role != "admin" || !guest {
			t.Fatalf("rows %v guest %v err %v", rows, guest, err)
		}
	}
	rows, guest, err := rolesOnce(ctx, me, []uuid.UUID{p1, p2})
	if err != nil || rows[p1].Role != "admin" || rows[p2].Role != "" || len(rows) != 1 || !guest {
		t.Fatalf("rows %v guest %v err %v", rows, guest, err)
	}
	if len(asked) != 2 || len(asked[0]) != 1 || len(asked[1]) != 1 || asked[1][0] != p2 {
		t.Fatalf("a reading request read roles %v, want [p1] then only [p2]", asked)
	}
	asked = nil
	for range 2 {
		if _, _, err := rolesOnce(context.Background(), me, []uuid.UUID{p1}); err != nil {
			t.Fatal(err)
		}
	}
	if len(asked) != 2 {
		t.Fatalf("a write read roles %d times for two asks, want 2 (fresh each time)", len(asked))
	}
}

// The memo is its reader's own (CR-720 F2): readers asked about through one
// reading request's ctx, an admin and a viewer of the same project and one
// with no role there, each get their own role rows and guest mark, and their
// standing from them, in either order; none is served another's, and each is
// still read once.
func TestRolesOnceKeepsEachReadersOwnRolesInOneReadingRequest(t *testing.T) {
	fieldWorld(t, "", FieldRules{}, false, false)
	p := uuid.New()
	admin, viewer, none := uuid.New(), uuid.New(), uuid.New()
	name := map[uuid.UUID]string{admin: "the admin", viewer: "the viewer", none: "the one with no role"}
	rows := map[uuid.UUID]map[uuid.UUID]string{admin: {p: "admin"}, viewer: {p: "viewer"}, none: {}}
	guests := map[uuid.UUID]bool{viewer: true}
	reads := map[uuid.UUID]int{}
	rolesIn = func(_ context.Context, user uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]roleModel.Held, bool, error) {
		reads[user]++
		out := map[uuid.UUID]string{}
		for _, id := range ids {
			if role, ok := rows[user][id]; ok {
				out[id] = role
			}
		}
		return rolesOnly(out), guests[user], nil
	}
	for _, order := range [][]uuid.UUID{{admin, viewer, none}, {none, viewer, admin}} {
		clear(reads)
		ctx := taskReadGeneration.Cacheable(taskread.Install(context.Background()))
		for range 2 {
			for _, who := range order {
				got, guest, err := rolesOnce(ctx, who, []uuid.UUID{p})
				if err != nil || !reflect.DeepEqual(got, rolesOnly(rows[who])) || guest != guests[who] {
					t.Fatalf("%s got rows %v guest %v (err %v), want their own %v guest %v", name[who], got, guest, err, rows[who], guests[who])
				}
			}
		}
		for _, who := range order {
			if reads[who] != 1 {
				t.Errorf("%s's roles were read %d times in one reading request, want 1", name[who], reads[who])
			}
		}
	}
	// Their standing, which the page's rights and read filter use: the graph
	// holds both in the project, and each one's own row lowers only theirs.
	graph := map[uuid.UUID]*dgraphStruct.DgraphProject{
		admin:  {Uuid: p.String(), IsProjectAdmin: 1, IsProjectMember: 1},
		viewer: {Uuid: p.String(), IsProjectMember: 1},
	}
	want := map[uuid.UUID]Role{admin: RoleAdmin, viewer: RoleViewer}
	for _, order := range [][]uuid.UUID{{admin, viewer}, {viewer, admin}} {
		ctx := taskReadGeneration.Cacheable(taskread.Install(context.Background()))
		for _, who := range order {
			s, err := Of(ctx, who.String(), graph[who])
			if err != nil || s.Role != want[who] || s.Guest != guests[who] {
				t.Fatalf("%s stands as %q guest %v (err %v), want %q guest %v", name[who], s.Role, s.Guest, err, want[who], guests[who])
			}
		}
	}
}
