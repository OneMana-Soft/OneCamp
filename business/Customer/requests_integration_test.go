//go:build integration

package customerBusiness

// Customer requests (linear-25) against a real Postgres and Dgraph with the
// production schema: the Customers table made on first use, requests added
// from a channel message, a direct message and a comment, and every rule of
// who may add, read, see revenue and remove, by every kind of person.
// Run: PKGS=./business/Customer/ integ_rel.sh <tree> <log> TestCustomerRequestsKeepEveryRule

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// TestCustomerRequestsKeepEveryRule: Ada is a workspace admin who only views
// project Launch; Pat runs it (its admin); Mem is in it and changes tasks;
// Vic only views it; Out is a member outside it; Gus is a guest. Mem, Pat,
// Vic and Ada are in the private channel #sales; Vic and Mem have a direct
// conversation, which nobody else reads.
func TestCustomerRequestsKeepEveryRule(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	integration.AcceptingOpenSearch(t)
	dg := integration.SetupDgraph(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	live := "0001-01-01T00:00:00Z"
	now := time.Now().UTC().Format(time.RFC3339Nano)

	type person struct {
		admin, guest bool
		role         string // their project_roles row in Launch, "" for none
		edge         string // "admin", "member" or "" in Launch's graph
	}
	people := map[string]person{
		"ada": {admin: true, role: "viewer", edge: "member"},
		"pat": {edge: "admin"},
		"mem": {role: "member", edge: "member"},
		"vic": {role: "viewer", edge: "member"},
		"out": {},
		"gus": {guest: true, role: "member", edge: "member"},
	}
	ids := map[string]string{}
	names := make([]string, 0, len(people))
	for n := range people {
		names = append(names, n)
	}
	sort.Strings(names)
	project, task, channel, post, chat, comment := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO projects (id, project_name) VALUES ($1, 'Launch')`, project)
	var nodes, admins, members []map[string]any
	for _, n := range names {
		p := people[n]
		ids[n] = uuid.NewString()
		exec(`INSERT INTO users (id, email_id, username, display_name, is_external, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, NOW(), NOW())`,
			ids[n], n+"@acme.test", n, strings.ToUpper(n[:1])+n[1:], p.guest)
		if p.admin {
			exec(`INSERT INTO admin_users (email_id) VALUES ($1)`, n+"@acme.test")
		}
		if p.role != "" {
			exec(`INSERT INTO project_roles (project_id, user_id, role) VALUES ($1, $2, $3)`, project, ids[n], p.role)
		}
		nodes = append(nodes, map[string]any{"uid": "_:" + n, "dgraph.type": "User", "user_uuid": ids[n], "user_name": n,
			"user_full_name": strings.ToUpper(n[:1]) + n[1:], "user_deleted_at": live})
		switch p.edge {
		case "admin":
			admins = append(admins, map[string]any{"uid": "_:" + n})
		case "member":
			members = append(members, map[string]any{"uid": "_:" + n})
		}
	}
	// #sales: a private channel, its index rows and its people.
	exec(`INSERT INTO channels (id, ch_name, ch_private, created_by) VALUES ($1, 'sales', true, $2)`, channel, ids["pat"])
	exec(`INSERT INTO conversations (id, kind, ref) VALUES ($1, 'channel', $2)`, channel, channel)
	in := []map[string]any{}
	for _, n := range []string{"ada", "pat", "mem", "vic"} {
		exec(`INSERT INTO conversation_members (conversation_id, user_id) VALUES ($1, $2)`, channel, ids[n])
		in = append(in, map[string]any{"uid": "_:" + n})
	}
	exec(`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, post, channel, ids["mem"])
	// Vic and Mem's direct conversation, by its grouping (their two ids).
	pair := []string{ids["vic"], ids["mem"]}
	sort.Strings(pair)
	grouping := strings.Join(pair, " ")
	dm := uuid.NewString()
	exec(`INSERT INTO conversations (id, kind, ref) VALUES ($1, 'dm', $2)`, dm, grouping)
	for _, n := range []string{"vic", "mem"} {
		exec(`INSERT INTO conversation_members (conversation_id, user_id) VALUES ($1, $2)`, dm, ids[n])
	}
	exec(`INSERT INTO chats (id, grp_id, created_by) VALUES ($1, $2, $3)`, chat, grouping, ids["mem"])
	exec(`INSERT INTO comments (id, created_by) VALUES ($1, $2)`, comment, ids["pat"])
	nodes = append(nodes,
		map[string]any{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project, "project_name": "Launch", "project_deleted_at": live,
			"project_admins": admins, "project_members": members},
		map[string]any{"uid": "_:task", "dgraph.type": "Task", "task_uuid": task, "task_name": "Single sign-on", "task_status": "todo",
			"task_deleted_at": live, "task_project": map[string]any{"uid": "_:p"}, "task_created_by": map[string]any{"uid": "_:pat"},
			"task_comments": []map[string]any{{"uid": "_:comment"}}},
		map[string]any{"uid": "_:sales", "dgraph.type": "Channel", "ch_uuid": channel, "ch_name": "sales", "ch_private": true,
			"ch_deleted_at": live, "ch_members": in},
		map[string]any{"uid": "_:post", "dgraph.type": "Post", "post_uuid": post, "post_by": map[string]any{"uid": "_:mem"},
			"post_channel": map[string]any{"uid": "_:sales"}, "post_text": "Acme can't buy without SSO", "post_created_at": now, "post_deleted_at": live},
		map[string]any{"uid": "_:dm", "dgraph.type": "Dm", "dm_grouping_id": grouping,
			"dm_participants": []map[string]any{{"uid": "_:vic"}, {"uid": "_:mem"}}},
		map[string]any{"uid": "_:chat", "dgraph.type": "Chat", "chat_uuid": chat, "chat_from": map[string]any{"uid": "_:mem"},
			"chat_dm": map[string]any{"uid": "_:dm"}, "chat_text": "Acme asked again for SSO", "chat_created_at": now, "chat_deleted_at": live},
		map[string]any{"uid": "_:comment", "dgraph.type": "Comment", "comment_uuid": comment, "comment_by": map[string]any{"uid": "_:pat"},
			"comment_task": map[string]any{"uid": "_:task"}, "comment_text": "Globex needs this for their audit", "comment_created_at": now,
			"comment_deleted_at": live},
	)
	uids := dg.Mutate(t, nodes)

	as := func(n string) *userModel.UserInfo {
		var u userModel.UserInfo
		u.UserPostgresInfo.Id = uuid.MustParse(ids[n])
		u.UserPostgresInfo.EmailID = n + "@acme.test"
		u.UserPostgresInfo.IsAdmin = people[n].admin
		u.UserPostgresInfo.IsExternal = people[n].guest
		u.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids[n], Uuid: ids[n], UserName: n}
		return &u
	}
	taskID := uuid.MustParse(task)
	add := func(who string, in RequestInput) (*TaskRequests, error) {
		t.Helper()
		in.Task = task
		return AddRequest(ctx, as(who), in)
	}
	requestsAs := func(who string) *TaskRequests {
		t.Helper()
		got, err := RequestsOf(ctx, as(who), taskID)
		if err != nil {
			t.Fatalf("%s reading the task's requests: %v", who, err)
		}
		return got
	}
	byKind := func(got *TaskRequests, kind string) Request {
		t.Helper()
		for _, r := range got.Requests {
			if r.SourceKind == kind {
				return r
			}
		}
		t.Fatalf("no %q request in %+v", kind, got.Requests)
		return Request{}
	}

	var acme, globex string
	t.Run("a member adds requests from a message, a chat and a comment, each once", func(t *testing.T) {
		// Mem is the first to need the table, and isn't an admin: it is made
		// private, owned by the workspace's first admin.
		got, err := add("mem", RequestInput{NewCustomer: &NewCustomer{Name: "Acme", Domain: "https://www.Acme.com/pricing"},
			Quote: "Acme can't buy without SSO", SourceKind: SourceMessage, SourceID: post, SourceLink: "/app/channel/" + channel})
		if err != nil {
			t.Fatalf("from the message: %v", err)
		}
		acme = got.Requests[0].Customer.ID
		if c := got.Requests[0].Customer; c.Name != "Acme" || c.Domain != "acme.com" || c.Revenue != nil {
			t.Errorf("the new customer as Mem reads it: %+v", c)
		}
		l, err := tableFor(ctx, as("mem"))
		if err != nil || l.table.Visibility != model.VisibilityPrivate || l.table.CreatedBy.String() != ids["ada"] {
			t.Fatalf("the Customers table: %+v %v", l, err)
		}
		// Vic, who only views the task, adds from the direct message, naming
		// Acme by its domain again: the same customer, not a second.
		if got, err = add("vic", RequestInput{NewCustomer: &NewCustomer{Name: "ACME Inc", Domain: "acme.com"},
			Quote: "Acme asked again for SSO", SourceKind: SourceChat, SourceID: chat, SourceLink: "/app/chat/" + grouping}); err != nil {
			t.Fatalf("from the chat: %v", err)
		}
		if c := byKind(got, SourceChat).Customer; c.ID != acme {
			t.Errorf("Acme added twice: %s and %s", acme, c.ID)
		}
		// Pat adds Globex from the comment on the task.
		if got, err = add("pat", RequestInput{NewCustomer: &NewCustomer{Name: "Globex", Domain: "globex.com"},
			Quote: "Globex needs this for their audit", SourceKind: SourceComment, SourceID: comment}); err != nil {
			t.Fatalf("from the comment: %v", err)
		}
		globex = byKind(got, SourceComment).Customer.ID
		// The same quote again changes nothing.
		if got, err = add("mem", RequestInput{Customer: acme, Quote: "Acme can't buy without SSO", SourceKind: SourceMessage, SourceID: post}); err != nil {
			t.Fatalf("the message again: %v", err)
		}
		if got.Demand.Customers != 2 || got.Demand.Requests != 3 || len(got.Requests) != 3 || got.Added != "" {
			t.Errorf("two customers in three requests, nothing added, got %+v (%d) %q", got.Demand, len(got.Requests), got.Added)
		}
		if r := byKind(requestsAs("mem"), SourceChat); r.SourceLink != "/app/chat/"+grouping || r.AddedBy != "Vic" {
			t.Errorf("the chat request as Mem, who is in the chat: %+v", r)
		}
	})

	t.Run("a source the person can't open is refused, and its link is kept from them", func(t *testing.T) {
		// Pat isn't in Vic and Mem's conversation.
		if _, err := add("pat", RequestInput{Customer: acme, Quote: "Acme asked again for SSO", SourceKind: SourceChat, SourceID: chat}); !errors.Is(err, ErrNotVisible) {
			t.Errorf("Pat quoting a chat he can't read: %v", err)
		}
		if r := byKind(requestsAs("pat"), SourceChat); r.SourceLink != "" || r.Quote == "" {
			t.Errorf("the chat request as Pat names its link: %+v", r)
		}
	})

	t.Run("a guest is refused everything", func(t *testing.T) {
		gus := as("gus")
		if _, err := add("gus", RequestInput{Customer: acme, Quote: "Me too", SourceKind: SourceComment, SourceID: comment}); !errors.Is(err, ErrNotMember) {
			t.Errorf("Gus adding: %v", err)
		}
		if _, err := RequestsOf(ctx, gus, taskID); !errors.Is(err, ErrNotMember) {
			t.Errorf("Gus reading: %v", err)
		}
		if _, err := DemandFor(ctx, gus, []string{task}); !errors.Is(err, ErrNotMember) {
			t.Errorf("Gus counting: %v", err)
		}
		if _, err := Customers(ctx, gus, ""); !errors.Is(err, ErrNotMember) {
			t.Errorf("Gus listing customers: %v", err)
		}
		if _, err := AddCustomer(ctx, gus, NewCustomer{Name: "Initech"}); !errors.Is(err, ErrNotMember) {
			t.Errorf("Gus adding a customer: %v", err)
		}
	})

	t.Run("a task the person can't see is refused and never counted", func(t *testing.T) {
		if _, err := add("out", RequestInput{Customer: acme, Quote: "Acme can't buy without SSO", SourceKind: SourceNone}); err == nil {
			t.Error("Out added a request to a task he can't see")
		}
		if got, err := RequestsOf(ctx, as("out"), taskID); err == nil {
			t.Errorf("Out read the task's requests: %+v", got)
		}
		got, err := DemandFor(ctx, as("out"), []string{task})
		if err != nil || len(got) != 0 {
			t.Errorf("Out's counts: %v %v", got, err)
		}
		if got := requestsAs("mem"); len(got.Requests) != 3 {
			t.Errorf("a refusal changed the requests: %d", len(got.Requests))
		}
	})

	t.Run("revenue is for workspace and project admins only", func(t *testing.T) {
		l, err := tableFor(ctx, as("ada"))
		if err != nil {
			t.Fatal(err)
		}
		owner := dataTableBusiness.Actor{UserID: l.table.CreatedBy, IsAdmin: true}
		for id, n := range map[string]float64{acme: 12000, globex: 3000} {
			if _, err := dataTableBusiness.PatchRow(ctx, l.table.Id, uuid.MustParse(id), map[string]any{l.revenue.Id.String(): n}, owner); err != nil {
				t.Fatalf("setting revenue: %v", err)
			}
		}
		for who, sees := range map[string]bool{"ada": true, "pat": true, "mem": false, "vic": false} {
			got := requestsAs(who)
			if sees != (got.Demand.Revenue != nil) || (sees && *got.Demand.Revenue != 15000) {
				t.Errorf("%s's task revenue: %v", who, got.Demand.Revenue)
			}
			for _, r := range got.Requests {
				if sees != (r.Customer.Revenue != nil) {
					t.Errorf("%s's revenue of %s: %v", who, r.Customer.Name, r.Customer.Revenue)
				}
			}
			counts, err := DemandFor(ctx, as(who), []string{task})
			d, ok := counts[strings.ToLower(task)]
			if err != nil || !ok || d.Customers != 2 || d.Requests != 3 || sees != (d.Revenue != nil) || (sees && *d.Revenue != 15000) {
				t.Errorf("%s's counts: %+v %v", who, d, err)
			}
		}
		// The workspace's list of customers is money for workspace admins only.
		for who, sees := range map[string]bool{"ada": true, "pat": false, "mem": false} {
			list, err := Customers(ctx, as(who), "acme")
			if err != nil || len(list) != 1 || sees != (list[0].Revenue != nil) {
				t.Errorf("%s's list: %+v %v", who, list, err)
			}
		}
	})

	t.Run("a request is removed by its adder, the task's editors and admins only", func(t *testing.T) {
		reqs := requestsAs("mem")
		message, chatReq, commentReq := byKind(reqs, SourceMessage), byKind(reqs, SourceChat), byKind(reqs, SourceComment)
		// Vic only views the task: Mem's request isn't hers to take off.
		if err := RemoveRequest(ctx, as("vic"), taskID, message.ID); !errors.Is(err, workAccess.ErrNotAllowed) {
			t.Errorf("Vic removing Mem's request: %v", err)
		}
		// Out can't see the task at all.
		if err := RemoveRequest(ctx, as("out"), taskID, message.ID); err == nil {
			t.Error("Out removed a request")
		}
		if len(requestsAs("mem").Requests) != 3 {
			t.Fatal("a refused removal took a request off")
		}
		// Vic added the chat request, so she takes it off.
		if err := RemoveRequest(ctx, as("vic"), taskID, chatReq.ID); err != nil {
			t.Errorf("Vic removing her own request: %v", err)
		}
		// Mem changes the task: he takes off Pat's request.
		if err := RemoveRequest(ctx, as("mem"), taskID, commentReq.ID); err != nil {
			t.Errorf("Mem, an editor, removing Pat's request: %v", err)
		}
		// Ada only views the task, but she is a workspace admin.
		if err := RemoveRequest(ctx, as("ada"), taskID, message.ID); err != nil {
			t.Errorf("Ada, an admin, removing Mem's request: %v", err)
		}
		if got := requestsAs("mem"); len(got.Requests) != 0 || got.Demand.Customers != 0 {
			t.Errorf("left after removing all three: %+v", got)
		}
		// Adding it again brings back the same request.
		got, err := add("mem", RequestInput{Customer: acme, Quote: "Acme can't buy without SSO, still", SourceKind: SourceMessage, SourceID: post})
		if err != nil || len(got.Requests) != 1 || got.Requests[0].ID != message.ID || got.Added != message.ID || got.Requests[0].Quote != "Acme can't buy without SSO, still" {
			t.Errorf("the message request again: %+v %v", got, err)
		}
	})

	t.Run("a mail is its owner's alone, and a form's answer is its table's", func(t *testing.T) {
		thread := "18c2f3a9b0d4e5f6"
		mine := entityLinkBusiness.MailRef(ids["mem"], thread)
		if _, err := add("vic", RequestInput{Customer: acme, Quote: "Acme wrote in about SSO", SourceKind: SourceMail, SourceID: mine}); !errors.Is(err, ErrNotVisible) {
			t.Errorf("Vic quoting Mem's mail: %v", err)
		}
		if _, err := add("mem", RequestInput{Customer: acme, Quote: "Acme wrote in about SSO", SourceKind: SourceMail, SourceID: mine,
			SourceLink: "/app/mail?thread=" + thread}); err != nil {
			t.Errorf("Mem quoting his own mail: %v", err)
		}
		// The Customers table is private: Globex's row (its answer, as a
		// form writes one) opens for Ada, who owns it, and not for Mem.
		if _, err := add("mem", RequestInput{Customer: globex, Quote: "Globex: audit logs", SourceKind: SourceRow, SourceID: globex}); !errors.Is(err, ErrNotVisible) {
			t.Errorf("Mem quoting a row he can't open: %v", err)
		}
		if _, err := add("ada", RequestInput{Customer: globex, Quote: "Globex: audit logs", SourceKind: SourceRow, SourceID: globex,
			SourceLink: "/app/tables"}); err != nil {
			t.Errorf("Ada quoting her table's row: %v", err)
		}
		if r := byKind(requestsAs("mem"), SourceMail); r.SourceLink != "/app/mail?thread="+thread {
			t.Errorf("the mail request as Mem: %+v", r)
		}
		if r := byKind(requestsAs("vic"), SourceMail); r.SourceLink != "" || r.Quote != "Acme wrote in about SSO" {
			t.Errorf("the mail request as Vic names its link: %+v", r)
		}
		if r := byKind(requestsAs("mem"), SourceRow); r.SourceLink != "" {
			t.Errorf("the row request as Mem names its link: %+v", r)
		}
		if got := requestsAs("pat"); got.Demand.Customers != 2 || got.Demand.Requests != 3 {
			t.Errorf("after the mail and the row: %+v", got.Demand)
		}
	})

	t.Run("an add never takes a node that names this request but asks for another task", func(t *testing.T) {
		dg.Mutate(t, []map[string]any{
			{"uid": "_:other", "dgraph.type": "Task", "task_uuid": uuid.NewString(), "task_name": "Other", "task_status": "todo",
				"task_deleted_at": live, "task_project": map[string]any{"uid": uids["p"]}},
			{"uid": "_:bad", "dgraph.type": "CustomerRequest", "custreq_uuid": uuid.NewString(),
				"custreq_key":      strings.ToLower(globex) + ":" + strings.ToLower(task) + ":chat:" + strings.ToLower(chat),
				"custreq_customer": globex, "custreq_quote": "x", "custreq_source_kind": "chat", "custreq_source_id": chat,
				"custreq_task": map[string]any{"uid": "_:other"}, "custreq_created_at": now, "custreq_deleted_at": "2026-01-01T00:00:00Z"},
		})
		if _, err := add("vic", RequestInput{Customer: globex, Quote: "Globex asked too", SourceKind: SourceChat, SourceID: chat}); !errors.Is(err, ErrNotVisible) {
			t.Errorf("an add took a node on another task: %v", err)
		}
	})

	t.Run("each quote typed by hand is its own request, and the same one again adds nothing", func(t *testing.T) {
		before := len(requestsAs("mem").Requests)
		first, err := add("mem", RequestInput{Customer: acme, Quote: "Acme wants SSO by March"})
		if err != nil || first.Added == "" || len(first.Requests) != before+1 {
			t.Fatalf("the first typed quote: %v %q (%d)", err, first.Added, len(first.Requests))
		}
		second, err := add("mem", RequestInput{Customer: acme, Quote: "Acme: SSO must speak Okta"})
		if err != nil || second.Added == "" || second.Added == first.Added || len(second.Requests) != before+2 {
			t.Fatalf("a second typed quote for the same customer: %v %q (%d)", err, second.Added, len(second.Requests))
		}
		again, err := add("mem", RequestInput{Customer: acme, Quote: " acme wants SSO by march "})
		if err != nil || again.Added != "" || len(again.Requests) != before+2 {
			t.Errorf("the first quote again: %v %q (%d)", err, again.Added, len(again.Requests))
		}
		// Undo of the second takes off that one alone.
		if err := RemoveRequest(ctx, as("mem"), taskID, second.Added); err != nil {
			t.Fatalf("undo: %v", err)
		}
		if got := requestsAs("mem"); len(got.Requests) != before+1 || got.Requests[0].ID != first.Added {
			t.Errorf("after the undo: %+v", got.Requests)
		}
	})
}
