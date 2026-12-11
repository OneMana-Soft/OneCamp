package customerBusiness

import (
	"context"
	"errors"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	domain "github.com/akashc777/OneCamp/domain/Customer"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// The Customers table as the tests hold it: renamed columns in a shuffled
// order, so the layout is picked by kind and the primary flag, never by name.
var (
	tableID   = uuid.MustParse("00000000-0000-4000-8000-0000000000c1")
	fName     = &model.Field{Id: uuid.MustParse("00000000-0000-4000-8000-0000000000f1"), Name: "Company", Type: model.FieldText, Primary: true, Position: 1}
	fSite     = &model.Field{Id: uuid.MustParse("00000000-0000-4000-8000-0000000000f2"), Name: "Website", Type: model.FieldURL, Position: 3}
	fARR      = &model.Field{Id: uuid.MustParse("00000000-0000-4000-8000-0000000000f3"), Name: "ARR", Type: model.FieldNumber, Position: 2}
	fPlan     = &model.Field{Id: uuid.MustParse("00000000-0000-4000-8000-0000000000f4"), Name: "Plan", Type: model.FieldSelect, Position: 4, Config: `{"options":[{"id":"t1","label":"Enterprise"}]}`}
	fNotes    = &model.Field{Id: uuid.MustParse("00000000-0000-4000-8000-0000000000f5"), Name: "Notes", Type: model.FieldText, Position: 0}
	acme      = &model.Row{Id: uuid.MustParse("00000000-0000-4000-8000-00000000a001"), Values: `{"00000000-0000-4000-8000-0000000000f1":"Acme","00000000-0000-4000-8000-0000000000f2":"https://www.Acme.com/","00000000-0000-4000-8000-0000000000f3":12000,"00000000-0000-4000-8000-0000000000f4":"t1"}`}
	globex    = &model.Row{Id: uuid.MustParse("00000000-0000-4000-8000-00000000a002"), Values: `{"00000000-0000-4000-8000-0000000000f1":"Globex","00000000-0000-4000-8000-0000000000f3":500}`}
	taskShown = "00000000-0000-4000-8000-0000000000b1"
	taskHid   = "00000000-0000-4000-8000-0000000000b2"
)

func person(admin bool) *userModel.UserInfo {
	u := &userModel.UserInfo{}
	u.UserPostgresInfo.Id = uuid.MustParse("00000000-0000-4000-8000-0000000000e1")
	u.UserPostgresInfo.IsAdmin = admin
	u.UserDgraphInfo.Uid = "0xme"
	u.UserDgraphInfo.Uuid = u.UserPostgresInfo.Id.String()
	return u
}

func guest() *userModel.UserInfo {
	u := person(false)
	u.UserPostgresInfo.IsExternal = true
	return u
}

func bot() *userModel.UserInfo {
	u := person(false)
	u.UserPostgresInfo.IsBot = true
	return u
}

// seamTable has every read of the table answer the table above.
func seamTable(t *testing.T) {
	t.Helper()
	old := []any{readConfig, readTable, readFields, rowsByID, listRows}
	readConfig = func(context.Context) (string, error) { return tableID.String(), nil }
	readTable = func(context.Context, uuid.UUID) (*model.DataTable, error) {
		return &model.DataTable{Id: tableID, CreatedBy: uuid.MustParse("00000000-0000-4000-8000-0000000000ad")}, nil
	}
	readFields = func(context.Context, uuid.UUID) ([]*model.Field, error) {
		return []*model.Field{fSite, fName, fPlan, fARR, fNotes}, nil
	}
	rowsByID = func(_ context.Context, _ uuid.UUID, a dataTableBusiness.Actor, ids []uuid.UUID) ([]*model.Row, error) {
		if a.UserID.String() != "00000000-0000-4000-8000-0000000000ad" {
			t.Errorf("the table is read as %s, not its owner", a.UserID)
		}
		var out []*model.Row
		for _, id := range ids {
			for _, r := range []*model.Row{acme, globex} {
				if r.Id == id {
					out = append(out, r)
				}
			}
		}
		return out, nil
	}
	listRows = func(context.Context, uuid.UUID, dataTableBusiness.Actor, int, int) ([]*model.Row, error) {
		return []*model.Row{acme, globex}, nil
	}
	t.Cleanup(func() {
		readConfig = old[0].(func(context.Context) (string, error))
		readTable = old[1].(func(context.Context, uuid.UUID) (*model.DataTable, error))
		readFields = old[2].(func(context.Context, uuid.UUID) ([]*model.Field, error))
		rowsByID = old[3].(func(context.Context, uuid.UUID, dataTableBusiness.Actor, []uuid.UUID) ([]*model.Row, error))
		listRows = old[4].(func(context.Context, uuid.UUID, dataTableBusiness.Actor, int, int) ([]*model.Row, error))
	})
}

func TestDomainOfIsTheHostAsACustomerShowsIt(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.Acme.com/pricing": "acme.com",
		"acme.io":                      "acme.io",
		" globex.co.uk ":               "globex.co.uk",
		"":                             "",
		"http://":                      "",
	} {
		if got := domainOf(in); got != want {
			t.Errorf("domainOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestACustomerIsReadByKindNotByColumnName(t *testing.T) {
	l := layoutFrom(&model.DataTable{Id: tableID}, []*model.Field{fSite, fName, fPlan, fARR, fNotes})
	if l.name != fName || l.domain != fSite || l.revenue != fARR || l.tier != fPlan {
		t.Fatalf("picked name %v domain %v revenue %v tier %v", l.name, l.domain, l.revenue, l.tier)
	}
	c := l.customerOf(acme, false)
	if c.Name != "Acme" || c.Domain != "acme.com" || c.Tier != "Enterprise" || c.Revenue != nil {
		t.Fatalf("without money: %+v", c)
	}
	if c := l.customerOf(acme, true); c.Revenue == nil || *c.Revenue != 12000 {
		t.Fatalf("with money: %+v", c)
	}
}

func TestOnlyMembersUseCustomers(t *testing.T) {
	seamTable(t)
	for name, who := range map[string]*userModel.UserInfo{"guest": guest(), "bot": bot(), "nobody": nil} {
		if _, err := Customers(context.Background(), who, ""); !errors.Is(err, ErrNotMember) {
			t.Errorf("%s listed customers: %v", name, err)
		}
		if _, err := DemandFor(context.Background(), who, []string{taskShown}); !errors.Is(err, ErrNotMember) {
			t.Errorf("%s read counts: %v", name, err)
		}
		if _, err := AddRequest(context.Background(), who, RequestInput{Task: taskShown, Quote: "x"}); !errors.Is(err, ErrNotMember) {
			t.Errorf("%s added a request: %v", name, err)
		}
	}
}

func TestRevenueIsListedForAdminsOnly(t *testing.T) {
	seamTable(t)
	member, err := Customers(context.Background(), person(false), "acme")
	if err != nil || len(member) != 1 || member[0].Revenue != nil {
		t.Fatalf("a member's list: %+v, %v", member, err)
	}
	admin, err := Customers(context.Background(), person(true), "")
	if err != nil || len(admin) != 2 || admin[0].Revenue == nil {
		t.Fatalf("an admin's list: %+v, %v", admin, err)
	}
}

func TestSourceOKKeepsLinksInTheApp(t *testing.T) {
	for link, kept := range map[string]bool{
		"/app/channel/1?post=2": true, "/app/doc/café": true, "//evil.example/x": false, "https://evil.example": false,
		"javascript:alert(1)": false, "/\\evil.example/x": false,
		// A browser drops a tab or a newline when it reads a link, so
		// "/\t/evil.example" goes to evil.example: no control character
		// (C0, or DEL) is kept, inside or not.
		"/a\nb": false, "/a\rb": false, "/\t/evil.example/x": false, "/\v/evil.example/x": false, "/\f/evil.example/x": false,
		"/\x00/evil.example/x": false, "/\x1b/evil.example/x": false, "/\x1f/evil.example/x": false, "/\x7f/evil.example/x": false,
	} {
		in := RequestInput{SourceKind: SourceMessage, SourceID: "p1", SourceLink: link}
		if err := sourceOK(&in); err != nil {
			t.Fatal(err)
		}
		if (in.SourceLink != "") != kept {
			t.Errorf("link %q kept=%v", link, in.SourceLink != "")
		}
	}
	in := RequestInput{SourceKind: "mailbox", SourceID: "m1"}
	var r *Refusal
	if err := sourceOK(&in); !errors.As(err, &r) {
		t.Errorf("an unknown source kind passed: %v", err)
	}
	// A mail's id names its owner and the conversation; a form's answer is a
	// row's id. An id past the bound isn't one.
	mail := RequestInput{SourceKind: SourceMail, SourceID: "7d0b5e6a-3c1e-4f55-9a43-1f0a8b0c2d11:18c2f3a9b0d4e5f6", SourceLink: "/app/mail?thread=18c2f3a9b0d4e5f6"}
	answer := RequestInput{SourceKind: SourceRow, SourceID: "2b7e3a1f-9a43-4f55-8d11-0c2d1f0a8b7e"}
	if err := sourceOK(&mail); err != nil || mail.SourceLink == "" {
		t.Errorf("a mail: %v %+v", err, mail)
	}
	if err := sourceOK(&answer); err != nil {
		t.Errorf("a form's answer: %v", err)
	}
	long := RequestInput{SourceKind: SourceMail, SourceID: strings.Repeat("a", maxSourceID+1)}
	if err := sourceOK(&long); !errors.As(err, &r) {
		t.Errorf("an id past the bound passed: %v", err)
	}
}

// seamDemand has the graph answer two tasks: one the reader sees (asked by
// Acme twice, Globex once, and a customer since taken out of the table), and
// one they don't.
func seamDemand(t *testing.T, role workAccess.Role) {
	t.Helper()
	seamTable(t)
	oldDemand, oldJudge := demandOf, judgeTasks
	demandOf = func(_ context.Context, tasks []string, _ string) (map[string]domain.Asked, error) {
		return map[string]domain.Asked{
			taskShown: {Task: &dgraphStruct.DgraphTask{Uuid: taskShown}, Customers: []string{acme.Id.String(), acme.Id.String(), globex.Id.String(), uuid.NewString()}},
			taskHid:   {Task: &dgraphStruct.DgraphTask{Uuid: taskHid}, Customers: []string{acme.Id.String()}},
		}, nil
	}
	judgeTasks = func(_ context.Context, _, _ string, ts ...*dgraphStruct.DgraphTask) (map[string]workAccess.Verdict, error) {
		out := map[string]workAccess.Verdict{}
		for _, task := range ts {
			out[task.Uuid] = workAccess.Verdict{See: task.Uuid == taskShown, Standing: workAccess.Standing{Role: role}}
		}
		return out, nil
	}
	t.Cleanup(func() { demandOf, judgeTasks = oldDemand, oldJudge })
}

func TestDemandCountsEachCustomerOnceAndHidesWhatTheyCantSee(t *testing.T) {
	seamDemand(t, workAccess.RoleMember)
	got, err := DemandFor(context.Background(), person(false), []string{taskShown, taskHid})
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := got[taskHid]; leaked {
		t.Fatal("a task the reader can't see was counted")
	}
	d := got[taskShown]
	if d.Customers != 2 || d.Requests != 3 {
		t.Fatalf("counts %+v, want 2 customers in 3 requests", d)
	}
	if d.Revenue != nil {
		t.Fatal("a member was sent revenue")
	}
}

func TestRevenueGoesToProjectAndWorkspaceAdmins(t *testing.T) {
	seamDemand(t, workAccess.RoleAdmin)
	got, err := DemandFor(context.Background(), person(false), []string{taskShown})
	if err != nil || got[taskShown].Revenue == nil || *got[taskShown].Revenue != 12500 {
		t.Fatalf("a project admin's revenue: %+v, %v", got[taskShown], err)
	}
	seamDemand(t, workAccess.RoleMember)
	got, err = DemandFor(context.Background(), person(true), []string{taskShown})
	if err != nil || got[taskShown].Revenue == nil {
		t.Fatalf("a workspace admin's revenue: %+v, %v", got[taskShown], err)
	}
}

// seamTask has the task read answer the shown task for a member, and the
// source reader open only "p-open".
func seamTask(t *testing.T, move bool) {
	t.Helper()
	oldTask, oldEntities, oldJudge := taskFor, readEntities, judgeTasks
	taskFor = func(_ context.Context, id uuid.UUID, _ *userModel.UserInfo, _ workAccess.Need) (*dgraphStruct.DgraphTask, workAccess.Standing, error) {
		if id.String() != taskShown {
			return nil, workAccess.Standing{}, ErrNotVisible
		}
		return &dgraphStruct.DgraphTask{Uuid: taskShown}, workAccess.Standing{Role: workAccess.RoleMember}, nil
	}
	readEntities = func(_ context.Context, _ accessBusiness.Subject, refs []entityLinkBusiness.Ref) ([]entityLinkBusiness.Entity, error) {
		var out []entityLinkBusiness.Entity
		for _, r := range refs {
			access := entityLinkBusiness.AccessNone
			if r.ID == "p-open" {
				access = entityLinkBusiness.AccessOK
			}
			out = append(out, entityLinkBusiness.Entity{Kind: r.Kind, ID: r.ID, Access: access})
		}
		return out, nil
	}
	judgeTasks = func(_ context.Context, _, _ string, ts ...*dgraphStruct.DgraphTask) (map[string]workAccess.Verdict, error) {
		return map[string]workAccess.Verdict{taskShown: {See: true, Move: move}}, nil
	}
	t.Cleanup(func() { taskFor, readEntities, judgeTasks = oldTask, oldEntities, oldJudge })
}

func TestARequestNeedsASourceTheyCanOpenAndAListedCustomer(t *testing.T) {
	seamTable(t)
	seamTask(t, false)
	added := 0
	oldAdd, oldRead := addRequest, taskRequests
	addRequest = func(context.Context, domain.Add, string) (string, bool, error) { added++; return "r1", true, nil }
	taskRequests = func(context.Context, string) ([]domain.Request, error) { return nil, nil }
	t.Cleanup(func() { addRequest, taskRequests = oldAdd, oldRead })
	ctx, me := context.Background(), person(false)
	base := RequestInput{Task: taskShown, Customer: acme.Id.String(), Quote: "We need SSO", SourceKind: SourceMessage, SourceID: "p-open", SourceLink: "/app/x"}
	shut := base
	shut.SourceID = "p-shut"
	if _, err := AddRequest(ctx, me, shut); !errors.Is(err, ErrNotVisible) {
		t.Errorf("a source they can't open: %v", err)
	}
	hidden := base
	hidden.Task = taskHid
	if _, err := AddRequest(ctx, me, hidden); !errors.Is(err, ErrNotVisible) {
		t.Errorf("a task they can't see: %v", err)
	}
	gone := base
	gone.Customer = uuid.NewString()
	var r *Refusal
	if _, err := AddRequest(ctx, me, gone); !errors.As(err, &r) {
		t.Errorf("a customer not listed: %v", err)
	}
	empty := base
	empty.Quote = "  "
	if _, err := AddRequest(ctx, me, empty); !errors.As(err, &r) {
		t.Errorf("no quote: %v", err)
	}
	if added != 0 {
		t.Fatalf("a refused request was written %d times", added)
	}
	if _, err := AddRequest(ctx, me, base); err != nil || added != 1 {
		t.Fatalf("a good request: %v, written %d", err, added)
	}
}

func TestARequestIsRemovedByItsAdderOrTheTasksEditors(t *testing.T) {
	seamTable(t)
	dropped := 0
	oldBy, oldDrop := requestByID, dropRequest
	adder := "0xsomeoneelse"
	requestByID = func(_ context.Context, id string) (*domain.Request, string, error) {
		return &domain.Request{UUID: id, Task: &dgraphStruct.DgraphTask{Uuid: taskShown}, CreatedBy: &dgraphStruct.DgraphUser{Uid: adder}}, "0x1", nil
	}
	dropRequest = func(context.Context, string, string, string) (bool, error) { dropped++; return true, nil }
	t.Cleanup(func() { requestByID, dropRequest = oldBy, oldDrop })
	ctx, task := context.Background(), uuid.MustParse(taskShown)

	seamTask(t, false)
	if err := RemoveRequest(ctx, person(false), task, "r1"); !errors.Is(err, workAccess.ErrNotAllowed) {
		t.Fatalf("a member who can't change the task removed another's request: %v", err)
	}
	adder = "0xme"
	if err := RemoveRequest(ctx, person(false), task, "r1"); err != nil {
		t.Fatalf("its adder: %v", err)
	}
	adder = "0xsomeoneelse"
	seamTask(t, true)
	if err := RemoveRequest(ctx, person(false), task, "r1"); err != nil {
		t.Fatalf("the task's editor: %v", err)
	}
	if err := RemoveRequest(ctx, person(false), uuid.MustParse(taskHid), "r1"); !errors.Is(err, ErrNotVisible) {
		t.Fatalf("a task they can't see: %v", err)
	}
	if dropped != 2 {
		t.Fatalf("removed %d times, want 2", dropped)
	}
}

// seamAdd has every add answer request "r1", changing something while
// *changed, and keeps each add's source.
func seamAdd(t *testing.T, changed *bool) *[]domain.Add {
	t.Helper()
	var adds []domain.Add
	oldAdd, oldRead := addRequest, taskRequests
	addRequest = func(_ context.Context, a domain.Add, _ string) (string, bool, error) {
		adds = append(adds, a)
		return "r1", *changed, nil
	}
	taskRequests = func(context.Context, string) ([]domain.Request, error) { return nil, nil }
	t.Cleanup(func() { addRequest, taskRequests = oldAdd, oldRead })
	return &adds
}

func TestEachQuoteTypedByHandIsItsOwnRequest(t *testing.T) {
	seamTable(t)
	seamTask(t, false)
	changed := true
	adds := seamAdd(t, &changed)
	ctx, me := context.Background(), person(false)
	for _, q := range []string{"Acme wants SSO", "Acme: SSO must speak Okta", " acme wants sso "} {
		got, err := AddRequest(ctx, me, RequestInput{Task: taskShown, Customer: acme.Id.String(), Quote: q})
		if err != nil || got.Added != "r1" {
			t.Fatalf("%q: %+v %v", q, got, err)
		}
	}
	a := *adds
	if a[0].SourceKind != SourceNone || len(a[0].SourceID) != 12 || a[0].SourceLink != "" {
		t.Errorf("a typed quote's source: %+v", a[0])
	}
	if a[0].SourceID == a[1].SourceID {
		t.Errorf("two quotes typed by hand are one request: %q", a[0].SourceID)
	}
	if a[0].SourceID != a[2].SourceID {
		t.Errorf("the same quote again (case and spaces aside) is another request: %q and %q", a[0].SourceID, a[2].SourceID)
	}
	// A quoted source keeps its own id.
	if _, err := AddRequest(ctx, me, RequestInput{Task: taskShown, Customer: acme.Id.String(), Quote: "Acme wants SSO", SourceKind: SourceMessage, SourceID: "p-open"}); err != nil || (*adds)[3].SourceID != "p-open" {
		t.Errorf("a message's request: %v %+v", err, (*adds)[3])
	}
}

func TestAnAddThatChangesNothingOffersNoUndo(t *testing.T) {
	seamTable(t)
	seamTask(t, false)
	changed := false
	seamAdd(t, &changed)
	got, err := AddRequest(context.Background(), person(false), RequestInput{Task: taskShown, Customer: acme.Id.String(), Quote: "Acme wants SSO"})
	if err != nil || got.Added != "" {
		t.Errorf("an add that changed nothing named %q (%v): its Undo would take off the request that was there", got.Added, err)
	}
}

func TestAnAddReadsTheCustomersTableOnce(t *testing.T) {
	seamTable(t)
	seamTask(t, false)
	changed := true
	seamAdd(t, &changed)
	reads := map[string]int{}
	cfg, tbl, fld := readConfig, readTable, readFields
	readConfig = func(ctx context.Context) (string, error) { reads["config"]++; return cfg(ctx) }
	readTable = func(ctx context.Context, id uuid.UUID) (*model.DataTable, error) {
		reads["table"]++
		return tbl(ctx, id)
	}
	readFields = func(ctx context.Context, id uuid.UUID) ([]*model.Field, error) {
		reads["fields"]++
		return fld(ctx, id)
	}
	oldCreate := createRow
	createRow = func(context.Context, uuid.UUID, dataTableBusiness.RowInput, dataTableBusiness.Actor) (*dataTableBusiness.Written, error) {
		return &dataTableBusiness.Written{Row: globex}, nil
	}
	// The task holds a request, so the answer reads its customers too.
	taskRequests = func(context.Context, string) ([]domain.Request, error) {
		return []domain.Request{{UUID: "r1", Customer: acme.Id.String(), Quote: "Acme wants SSO"}}, nil
	}
	t.Cleanup(func() { createRow = oldCreate })
	ctx, me := context.Background(), person(false)
	// A new customer named by a listed domain, and one with no domain (a new row).
	for _, c := range []NewCustomer{{Name: "Acme", Domain: "acme.com"}, {Name: "Globex"}} {
		clear(reads)
		got, err := AddRequest(ctx, me, RequestInput{Task: taskShown, NewCustomer: &c, Quote: "Acme wants SSO"})
		if err != nil || len(got.Requests) != 1 {
			t.Fatalf("%s: %+v %v", c.Name, got, err)
		}
		if reads["config"] != 1 || reads["table"] != 1 || reads["fields"] != 1 {
			t.Errorf("%s: an add read the Customers table %v times, want once", c.Name, reads)
		}
	}
}
