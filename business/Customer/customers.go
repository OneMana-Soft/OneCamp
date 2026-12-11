package customerBusiness

// Customers (linear-25): the people and companies who ask for work, as rows of
// the workspace's Customers table. A customer is a table row, never a model of
// its own: the tables (business/DataTable) keep it, show it, sort, filter and
// export it, and an admin adds columns to it as for any table. Its name is the
// table's primary field; its domain the first link (url) field, its revenue
// the first number field and its tier the first select, whatever an admin has
// called them since.
//
// THE TABLE. The workspace has one, made the first time it is needed (a list
// of customers, a customer added) and named in the config key tableKey. It is
// private and owned by a workspace admin (the person asking, when they are
// one, else the first live admin), so only admins open it: its revenue is
// money, which the billing-rates rule keeps for admins. A trashed table is
// replaced by a new one the next time it is needed.
//
// WHO. Members (never a guest or a bot) list customers by name, domain and
// tier, and add one by name and domain, through here: the table writes it as
// its owner, the way a form writes its answers (business/Form row.go).
// Revenue is answered to workspace admins only; on a task, to the task's
// project's admins too (requests.go).

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	configModel "github.com/akashc777/OneCamp/models/postgres/Config"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// tableKey is the config key naming the workspace's Customers table.
const tableKey = "customers.table"

// MaxListed is how many customers one list answers, in the table's order.
const MaxListed = 1000

// maxName and maxDomain bound what a member types for a new customer.
const (
	maxName   = 200
	maxDomain = 253
)

// The tiers a new table offers; an admin changes them as any select's.
var tiers = []string{"Enterprise", "Business", "Starter"}

// ErrNotMember is a person who isn't a member: a guest, a bot or nobody.
var ErrNotMember = errors.New("customers: only members see customers")

// Refusal is a request the person can fix, in words.
type Refusal struct{ Words string }

func (r *Refusal) Error() string { return r.Words }

// Customer is one customer as a member reads it. Revenue is set for an admin
// only.
type Customer struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Domain  string   `json:"domain,omitempty"`
	Tier    string   `json:"tier,omitempty"`
	Revenue *float64 `json:"revenue,omitempty"`
}

// Where the table and its config are read and written (seams for tests).
var (
	readConfig = func(ctx context.Context) (string, error) {
		got, err := configModel.GetMultipleConfigsByKeys([]string{tableKey})
		if err != nil || len(got) == 0 || got[0] == nil {
			return "", err
		}
		return got[0].Value, nil
	}
	swapConfig = configModel.Swap
	readTable  = model.GetTableByID
	readFields = model.ListFields
	firstAdmin = func(ctx context.Context) (uuid.UUID, error) {
		admins, _, err := userDomain.GetAllAdminUsers(ctx, userDomain.LiveAdmins, 0, 1)
		if err != nil || len(admins) == 0 {
			return uuid.Nil, errors.Join(err, errors.New("customers: the workspace has no admin to own its customers"))
		}
		return admins[0].Id, nil
	}
	importBase = dataTableBusiness.ImportBaseAs
	listRows   = dataTableBusiness.ListRows
	rowsByID   = dataTableBusiness.RowsByID
	createRow  = dataTableBusiness.CreateRow
	dropTable  = dataTableBusiness.DeleteTable
)

// layout is the Customers table and the fields a customer is read by.
type layout struct {
	table                       *model.DataTable
	name, domain, revenue, tier *model.Field
	tierLabels                  map[string]string
}

// asOwner is how the table is read and written for a member: as its owner,
// as a form writes its answers.
func (l *layout) asOwner() dataTableBusiness.Actor {
	return dataTableBusiness.Actor{UserID: l.table.CreatedBy, Kind: rowLedger.ActorForm}
}

// isMember is whether who may use customers at all: a member, never a guest
// (an external person) or a bot.
func isMember(who *userModel.UserInfo) bool {
	return who != nil && who.UserPostgresInfo.IsMember() && who.UserPostgresInfo.Id != uuid.Nil
}

// isAdmin is whether who sees revenue anywhere: a workspace admin.
func isAdmin(who *userModel.UserInfo) bool {
	return isMember(who) && who.UserPostgresInfo.IsAdmin
}

// making holds one making of the table per server at a time; Swap decides
// between servers.
var making sync.Mutex

// tableFor is the workspace's Customers table, made when there is none (or
// the one named was trashed), with its fields read.
func tableFor(ctx context.Context, who *userModel.UserInfo) (*layout, error) {
	if l, err := namedTable(ctx); l != nil || err != nil {
		return l, err
	}
	making.Lock()
	defer making.Unlock()
	named, err := readConfig(ctx)
	if err != nil {
		return nil, err
	}
	if l, err := layoutOf(ctx, named); l != nil || err != nil {
		return l, err
	}
	owner := who.UserPostgresInfo.Id
	if !isAdmin(who) {
		if owner, err = firstAdmin(ctx); err != nil {
			return nil, err
		}
	}
	made, err := importBase(ctx, dataTableBusiness.Actor{UserID: owner, IsAdmin: true}, dataTableBusiness.ImportBase{
		Private: true,
		Tables: []dataTableBusiness.ImportTable{{
			Key: "customers", Name: "Customers", Icon: "🤝",
			Description: "Who asks for your work: each customer's domain, revenue and tier. Requests added from messages and comments count here.",
			Fields: []dataTableBusiness.ImportField{
				{Key: "name", Name: "Name", Type: model.FieldText},
				{Key: "domain", Name: "Domain", Type: model.FieldURL},
				{Key: "revenue", Name: "Revenue", Type: model.FieldNumber, Config: map[string]any{"format": map[string]any{"currency": "USD", "decimals": 0.0}}},
				tierField(),
			},
			Views: []dataTableBusiness.ImportView{{Name: "All customers", Type: tableDomain.ViewGrid}},
		}},
	})
	if err != nil {
		return nil, err
	}
	id := made.Tables["customers"]
	won, err := swapConfig(ctx, tableKey, named, id.String())
	if err != nil || !won {
		// Another server made one first: it stands, and this one goes.
		_ = dropTable(ctx, id, dataTableBusiness.Actor{UserID: owner, IsAdmin: true})
		if err != nil {
			return nil, err
		}
		return namedTable(ctx)
	}
	return layoutOf(ctx, id.String())
}

// namedTable is the table the config names, while it is live; nil when there
// is none.
func namedTable(ctx context.Context) (*layout, error) {
	named, err := readConfig(ctx)
	if err != nil || named == "" {
		return nil, err
	}
	return layoutOf(ctx, named)
}

// layoutOf is table id's layout, or nil when it isn't a live table.
func layoutOf(ctx context.Context, id string) (*layout, error) {
	tid, err := uuid.Parse(id)
	if err != nil {
		return nil, nil
	}
	t, err := readTable(ctx, tid)
	if err != nil || t == nil || t.DeletedAt != nil {
		return nil, nil
	}
	fields, err := readFields(ctx, tid)
	if err != nil {
		return nil, err
	}
	return layoutFrom(t, fields), nil
}

// layoutFrom picks the fields a customer is read by: the primary field, then
// the first url, number and select fields in the table's order. Pure.
func layoutFrom(t *model.DataTable, fields []*model.Field) *layout {
	sort.SliceStable(fields, func(i, j int) bool { return fields[i].Position < fields[j].Position })
	l := &layout{table: t, tierLabels: map[string]string{}}
	for _, f := range fields {
		if f == nil || f.DeletedAt != nil {
			continue
		}
		switch {
		case f.Primary && l.name == nil:
			l.name = f
		case f.Type == model.FieldURL && l.domain == nil:
			l.domain = f
		case f.Type == model.FieldNumber && l.revenue == nil:
			l.revenue = f
		case f.Type == model.FieldSelect && l.tier == nil:
			l.tier = f
			var c struct {
				Options []struct{ ID, Label string } `json:"options"`
			}
			if json.Unmarshal([]byte(f.Config), &c) == nil {
				for _, o := range c.Options {
					l.tierLabels[o.ID] = o.Label
				}
			}
		}
	}
	return l
}

// tierField is the new table's Tier select.
func tierField() dataTableBusiness.ImportField {
	opts := make([]any, len(tiers))
	for i, t := range tiers {
		opts[i] = map[string]any{"id": "tier-" + strings.ToLower(t), "label": t}
	}
	return dataTableBusiness.ImportField{Key: "tier", Name: "Tier", Type: model.FieldSelect, Config: map[string]any{"options": opts}}
}

// customerOf is row as a customer, revenue included only with money. Pure.
func (l *layout) customerOf(row *model.Row, money bool) Customer {
	var values map[string]any
	_ = json.Unmarshal([]byte(row.Values), &values)
	text := func(f *model.Field) string {
		if f == nil {
			return ""
		}
		s, _ := values[f.Id.String()].(string)
		return s
	}
	c := Customer{ID: row.Id.String(), Name: strings.TrimSpace(text(l.name)), Domain: domainOf(text(l.domain))}
	if l.tier != nil {
		c.Tier = l.tierLabels[text(l.tier)]
	}
	if money && l.revenue != nil {
		if n, ok := values[l.revenue.Id.String()].(float64); ok {
			c.Revenue = &n
		}
	}
	return c
}

// revenueOf is row's revenue, 0 when it has none. Pure.
func (l *layout) revenueOf(row *model.Row) float64 {
	if c := l.customerOf(row, true); c.Revenue != nil {
		return *c.Revenue
	}
	return 0
}

// domainOf is a domain as a customer shows it: a link's host, lower case,
// without "www.". Pure.
func domainOf(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// orTable is l, or the workspace's Customers table read now when l is nil:
// an add reads the table once for all it does.
func orTable(ctx context.Context, who *userModel.UserInfo, l *layout) (*layout, error) {
	if l != nil {
		return l, nil
	}
	return tableFor(ctx, who)
}

// Customers is the workspace's customers for who (a member), at most
// MaxListed, those whose name or domain holds q (any case) when q is given;
// revenue for an admin only.
func Customers(ctx context.Context, who *userModel.UserInfo, q string) ([]Customer, error) {
	return customers(ctx, who, q, nil)
}

// customers is Customers in the table l (read here when nil).
func customers(ctx context.Context, who *userModel.UserInfo, q string, l *layout) ([]Customer, error) {
	if !isMember(who) {
		return nil, ErrNotMember
	}
	l, err := orTable(ctx, who, l)
	if err != nil {
		return nil, err
	}
	rows, err := listRows(ctx, l.table.Id, l.asOwner(), MaxListed, 0)
	if err != nil {
		return nil, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	out := make([]Customer, 0, len(rows))
	for _, r := range rows {
		c := l.customerOf(r, isAdmin(who))
		if c.Name == "" && c.Domain == "" {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(c.Name), q) && !strings.Contains(c.Domain, q) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// NewCustomer is a customer a member adds: a name, and a domain if they know
// one.
type NewCustomer struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
}

// AddCustomer adds in to the workspace's customers for who (a member), and
// answers it; a customer already listed with the same domain is answered
// instead of a second one.
func AddCustomer(ctx context.Context, who *userModel.UserInfo, in NewCustomer) (*Customer, error) {
	return addCustomer(ctx, who, in, nil)
}

// addCustomer is AddCustomer in the table l (read here when nil).
func addCustomer(ctx context.Context, who *userModel.UserInfo, in NewCustomer, l *layout) (*Customer, error) {
	if !isMember(who) {
		return nil, ErrNotMember
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > maxName {
		return nil, &Refusal{"A customer needs a name of at most 200 characters."}
	}
	domain := domainOf(in.Domain)
	if strings.TrimSpace(in.Domain) != "" && (domain == "" || len(domain) > maxDomain || !strings.Contains(domain, ".")) {
		return nil, &Refusal{"That domain doesn't look right: try one like acme.com."}
	}
	l, err := orTable(ctx, who, l)
	if err != nil {
		return nil, err
	}
	if domain != "" {
		listed, err := customers(ctx, who, domain, l)
		if err != nil {
			return nil, err
		}
		for i := range listed {
			if listed[i].Domain == domain {
				return &listed[i], nil
			}
		}
	}
	values := map[string]any{}
	if l.name == nil {
		return nil, &Refusal{"The Customers table has no name column: an admin can add one back."}
	}
	values[l.name.Id.String()] = name
	if domain != "" && l.domain != nil {
		values[l.domain.Id.String()] = "https://" + domain
	}
	w, err := createRow(ctx, l.table.Id, dataTableBusiness.RowInput{Values: values}, l.asOwner())
	if err != nil {
		return nil, err
	}
	c := l.customerOf(w.Row, isAdmin(who))
	return &c, nil
}

// customersByID is the live customers of ids in the table, by lower-case
// id, each with its revenue (the caller decides who sees it).
func customersByID(ctx context.Context, l *layout, ids []string) (map[string]*model.Row, error) {
	seen := map[uuid.UUID]bool{}
	var want []uuid.UUID
	for _, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil && !seen[parsed] {
			seen[parsed] = true
			want = append(want, parsed)
		}
	}
	out := map[string]*model.Row{}
	// One read a page: RowsByID names at most MaxRowsByID rows at once.
	for len(want) > 0 {
		page := want[:min(len(want), dataTableBusiness.MaxRowsByID)]
		want = want[len(page):]
		rows, err := rowsByID(ctx, l.table.Id, l.asOwner(), page)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r != nil && r.DeletedAt == nil {
				out[strings.ToLower(r.Id.String())] = r
			}
		}
	}
	return out, nil
}
