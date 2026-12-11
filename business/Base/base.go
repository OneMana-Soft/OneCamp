package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	model "github.com/akashc777/OneCamp/models/postgres/Base"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	"github.com/google/uuid"
)

// Bases: make, list, open, change, share, delete, and move a table between
// them (airtable-17). Who may is business/TableAccess base.go; every answer
// about a base someone can't open is the same 404 as one that isn't there
// (tableBusiness.IsBaseNotFound), and a base's tables are listed as their
// reader opens them (tableBusiness.TablesInBase), never named otherwise.

const (
	maxNameLen        = 120
	maxDescriptionLen = 2000
	maxIconLen        = 64
	// maxBases is the most bases a list answers.
	maxBases = 500
)

// The words of a refusal the person can act on (400).
var (
	errNoName        = refused("Give the base a name")
	errNameLong      = refused("A base's name is %d characters at most", maxNameLen)
	errDescLong      = refused("A base's description is %d characters at most", maxDescriptionLen)
	errIconLong      = refused("That icon is too long")
	errBadChar       = refused("A base's name can't hold that character")
	errVisibility    = refused("Pick who sees the base: private or workspace")
	errLevel         = refused("Pick what the workspace does in the base: edit or view")
	errTablesBase    = refused("The Tables base stays open to the whole workspace, so nothing anyone opens today closes")
	errDeleteTables  = refused("Move or delete the base's tables first")
	errDeleteDefault = refused("The Tables base holds every table not in another base, so it stays")
	errNotMember     = refused("Only members of the workspace make bases")
)

// A delete refused while the base holds tables its deleter can't open (%s,
// how many): words that never ask them to move those.
const (
	deleteUnseenShown  = "This base holds %s you can't open: the people who made them move them out, or an admin does"
	deleteUnseenClosed = "This base holds %s you can't open: show the base to the workspace again so the people who made them can move them out, or ask an admin"
)

// guestLinksWords refuses closing a table to the workspace while guests open
// it by link: they would keep reading what the workspace no longer does.
const guestLinksWords = "Guests open %s by link: stop those links first, so nobody outside the base keeps reading"

// Refusal is a base refused in words, or a change that would close tables to
// people who open them now (Loses), which the asker must confirm.
type Refusal struct {
	Words string
	Loses *Loss
}

func (r *Refusal) Error() string { return r.Words }

func refused(format string, args ...any) error {
	return &Refusal{Words: fmt.Sprintf(format, args...)}
}

// RefusalOf is err's Refusal, when it is one.
func RefusalOf(err error) (*Refusal, bool) {
	var r *Refusal
	ok := errors.As(err, &r)
	return r, ok
}

// Loss is who stops opening a table when it moves into a base, or when its
// base closes: the whole workspace (beside the base's owner and admins), and
// the person who made it. A change with a loss is made only when confirmed.
type Loss struct {
	Workspace bool `json:"workspace,omitempty"`
	Maker     bool `json:"maker,omitempty"`
	// Tables is how many tables a base's close shuts anyone out of: those
	// shown to the workspace, and the private tables of people beside the
	// base's owner (Makers of them). Counted, never named.
	Tables int `json:"tables,omitempty"`
	Makers int `json:"makers,omitempty"`
}

func (l Loss) any() bool { return l.Workspace || l.Maker }

func confirmFirst(l Loss) error {
	who := "everyone in the workspace who opens it today"
	if !l.Workspace {
		who = "the person who made it"
	}
	return &Refusal{Words: "This closes the table to " + who + ": confirm to go on", Loses: &l}
}

// Input is a base as it is made.
type Input struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	// Visibility is private (the default) or workspace; Level, for a
	// workspace base, edit (the default: members add tables) or view.
	Visibility string `json:"visibility"`
	Level      string `json:"general_level"`
}

// Patch changes what it names of a base.
type Patch struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Icon        *string `json:"icon"`
	Visibility  *string `json:"visibility"`
	Level       *string `json:"general_level"`
	// Confirm makes a change that closes tables to people who open them.
	Confirm bool `json:"confirm,omitempty"`
}

// Item is a base as its reader sees it: what they may do with it, and how
// many of its tables they open.
type Item struct {
	*model.Base
	Tables    int  `json:"tables"`
	Mine      bool `json:"mine"`
	CanAdd    bool `json:"can_add"`
	CanChange bool `json:"can_change"`
	IsDefault bool `json:"is_default,omitempty"`
	// WasVisibility is who saw it before Update changed that (the audit
	// log's "from"); "" when Update didn't.
	WasVisibility string `json:"-"`
}

// Home is a base and the tables its reader opens in it: the first
// MaxBaseTables of the base's by name (Tables counts every one they open,
// so the home says how many it doesn't list).
type Home struct {
	Item
	TableList []*tableModel.DataTable `json:"table_list"`
}

func itemOf(b *model.Base, actor tableBusiness.Actor, tables int) Item {
	a, who := tableBusiness.AudienceOf(b), tableBusiness.BaseWho(actor)
	return Item{Base: b, Tables: tables, Mine: b.CreatedBy != uuid.Nil && b.CreatedBy == actor.UserID,
		CanAdd: tableAccess.BaseAdds(a, who), CanChange: tableAccess.BaseChanges(a, who), IsDefault: b.Id == DefaultBase}
}

func cleanName(s string) (string, error) {
	name := strings.TrimSpace(s)
	switch {
	case name == "":
		return "", errNoName
	case !utf8.ValidString(name) || strings.ContainsRune(name, 0):
		return "", errBadChar
	case utf8.RuneCountInString(name) > maxNameLen:
		return "", errNameLong
	}
	return name, nil
}

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func audience(visibility, level string) (string, string, error) {
	if visibility == "" {
		visibility = tableAccess.BaseVisibilityPrivate
	}
	if level == "" {
		level = tableAccess.BaseLevelEdit
	}
	if visibility != tableAccess.BaseVisibilityPrivate && visibility != tableAccess.BaseVisibilityWorkspace {
		return "", "", errVisibility
	}
	if level != tableAccess.BaseLevelEdit && level != tableAccess.BaseLevelView {
		return "", "", errLevel
	}
	return visibility, level, nil
}

// Create makes a base for a member: theirs, private unless they show it to
// the workspace.
func Create(ctx context.Context, in Input, actor tableBusiness.Actor) (*Item, error) {
	if actor.UserID == uuid.Nil {
		return nil, errNotMember
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(in.Description) > maxDescriptionLen {
		return nil, errDescLong
	}
	if len(in.Icon) > maxIconLen {
		return nil, errIconLong
	}
	visibility, level, err := audience(strings.TrimSpace(in.Visibility), strings.TrimSpace(in.Level))
	if err != nil {
		return nil, err
	}
	b, err := model.Create(ctx, model.Base{Id: uuid.New(), Name: name, Description: optional(in.Description), Icon: optional(in.Icon),
		Visibility: visibility, GeneralLevel: level, CreatedBy: actor.UserID})
	if err != nil {
		return nil, failed(ctx, "make the base", err)
	}
	it := itemOf(b, actor, 0)
	return &it, nil
}

// List is the bases that open to actor, by name, each with how many of its
// tables they open: two reads, whatever the number of bases.
func List(ctx context.Context, actor tableBusiness.Actor) ([]Item, error) {
	bases, err := model.ListOpenTo(ctx, actor.UserID, actor.IsAdmin, maxBases)
	if err != nil {
		return nil, failed(ctx, "load bases", err)
	}
	tables, err := tableBusiness.ListTables(ctx, actor)
	if err != nil {
		return nil, err
	}
	count := make(map[uuid.UUID]int, len(bases))
	for _, t := range tables {
		count[t.BaseID]++
	}
	out := make([]Item, 0, len(bases))
	for _, b := range bases {
		out = append(out, itemOf(b, actor, count[b.Id]))
	}
	return out, nil
}

// opened is live base id when it opens to actor, else IsBaseNotFound's error.
func opened(ctx context.Context, id uuid.UUID, actor tableBusiness.Actor) (*model.Base, error) {
	b, err := model.Get(ctx, id)
	if err != nil {
		return nil, failed(ctx, "load the base", err)
	}
	if b == nil || !tableAccess.BaseOpens(tableBusiness.AudienceOf(b), tableBusiness.BaseWho(actor)) {
		return nil, baseGone
	}
	return b, nil
}

// baseGone is tableBusiness's one answer for a base not there or not opened.
var baseGone = tableBusiness.ErrBaseGone

// failed is the store's failure at what, logged: a 503 to try again.
func failed(ctx context.Context, what string, err error) error {
	helpers.LogErrorWithContext(ctx, "base %s: %v", what, err)
	return tableBusiness.StoreFailed("failed to " + what)
}

// Get is base id and the tables actor opens in it.
func Get(ctx context.Context, id uuid.UUID, actor tableBusiness.Actor) (*Home, error) {
	b, err := opened(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	tables, n, err := tableBusiness.FirstTablesInBase(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	return &Home{Item: itemOf(b, actor, n), TableList: tables}, nil
}

// tooBig is err in a walk's words when the base holds more tables than one
// walk covers (tableBusiness.BaseTooBig): "This base has N tables; what at
// most 500." Any other err as it is.
func tooBig(err error, what string) error {
	if big, ok := tableBusiness.BaseTooBigOf(err); ok {
		return refused("This base has %d tables; %s at most %d.", big.Tables, what, tableBusiness.MaxBaseTables)
	}
	return err
}

// changeable is live base id when actor may change it.
func changeable(ctx context.Context, id uuid.UUID, actor tableBusiness.Actor) (*model.Base, error) {
	b, err := opened(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	if !tableAccess.BaseChanges(tableBusiness.AudienceOf(b), tableBusiness.BaseWho(actor)) {
		return nil, tableBusiness.ErrForbidden
	}
	return b, nil
}

// Update changes what p names of base id, for its owner or an admin. Closing
// it (workspace to private) is refused while guests open any of its tables
// by link, and made only when confirmed, as it closes its tables to the
// workspace; the "Tables" base's audience never changes.
func Update(ctx context.Context, id uuid.UUID, p Patch, actor tableBusiness.Actor) (*Item, error) {
	b, err := changeable(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	var c model.Change
	if p.Name != nil {
		name, err := cleanName(*p.Name)
		if err != nil {
			return nil, err
		}
		c.Name = &name
	}
	if p.Description != nil {
		if utf8.RuneCountInString(*p.Description) > maxDescriptionLen {
			return nil, errDescLong
		}
		c.SetDescription, c.Description = true, optional(*p.Description)
	}
	if p.Icon != nil {
		if len(*p.Icon) > maxIconLen {
			return nil, errIconLong
		}
		c.SetIcon, c.Icon = true, optional(*p.Icon)
	}
	if p.Visibility != nil || p.Level != nil {
		if id == DefaultBase {
			return nil, errTablesBase
		}
		v, l := b.Visibility, b.GeneralLevel
		if p.Visibility != nil {
			v = strings.TrimSpace(*p.Visibility)
		}
		if p.Level != nil {
			l = strings.TrimSpace(*p.Level)
		}
		if v, l, err = audience(v, l); err != nil {
			return nil, err
		}
		c.Visibility, c.Level = &v, &l
		if v != b.Visibility {
			all, err := tableBusiness.BaseTables(ctx, id)
			if err != nil {
				return nil, tooBig(err, "sharing or closing it reaches")
			}
			if v == tableAccess.BaseVisibilityPrivate {
				if err := mayClose(ctx, b, all, p.Confirm); err != nil {
					return nil, err
				}
			}
		}
	}
	var out *model.Base
	var was string
	err = pgexec.InTx(ctx, func(ctx context.Context) error {
		var err error
		if out, was, err = model.Update(ctx, id, c); err != nil || out == nil {
			return err
		}
		if out.Visibility != was {
			return tableBusiness.BaseAudienceChanged(ctx, id)
		}
		return nil
	})
	if _, big := tableBusiness.BaseTooBigOf(err); big {
		return nil, tooBig(err, "sharing or closing it reaches")
	}
	if err != nil {
		return nil, failed(ctx, "change the base", err)
	}
	if out == nil {
		return nil, baseGone
	}
	_, n, err := tableBusiness.FirstTablesInBase(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	it := itemOf(out, actor, n)
	if out.Visibility != was {
		it.WasVisibility = was
	}
	return &it, nil
}

// mayClose is whether base b, holding all, may close to the workspace: never
// while guests open one of its tables by link (they would keep reading what
// the workspace no longer does), and only when confirmed while the close
// shuts anyone out of a table they open: the workspace out of those shown to
// it, and each person beside the base's owner out of the private tables they
// made (counted, never named: the closer may not see them).
func mayClose(ctx context.Context, b *model.Base, all []*tableModel.DataTable, confirm bool) error {
	ids := make([]string, 0, len(all))
	var l Loss
	shown, theirs, makers := 0, 0, map[uuid.UUID]bool{}
	for _, t := range all {
		ids = append(ids, t.Id.String())
		other := t.CreatedBy != uuid.Nil && t.CreatedBy != b.CreatedBy
		l.Maker = l.Maker || other
		switch {
		case t.Visibility == tableModel.VisibilityWorkspace:
			shown++
		case other:
			theirs++
			makers[t.CreatedBy] = true
		}
	}
	if err := noGuestLinks(ctx, ids); err != nil {
		return err
	}
	if confirm || shown+theirs == 0 {
		return nil
	}
	l.Workspace, l.Tables, l.Makers = shown > 0, shown+theirs, len(makers)
	return &Refusal{Words: closeWords(shown, theirs, len(makers)), Loses: &l}
}

// closeWords says what a base's close shuts who out of: shown tables to the
// workspace, theirs (private tables of makers beside its owner) to who made
// them. Pure.
func closeWords(shown, theirs, makers int) string {
	var parts []string
	if shown > 0 {
		parts = append(parts, plural(shown, "table")+" to everyone in the workspace but the base's owner and admins")
	}
	if theirs > 0 {
		who := "the member who made them"
		if makers > 1 {
			who = "the members who made them"
		}
		parts = append(parts, fmt.Sprintf("%s of %s to %s", plural(theirs, "private table"), plural(makers, "member"), who))
	}
	return "This closes " + strings.Join(parts, ", and ") + ": confirm to go on"
}

// plural is n things, in words. Pure.
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// noGuestLinks refuses while a live guest link opens any of tables.
func noGuestLinks(ctx context.Context, tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	links, err := guestModel.LiveGrantIDsOf(ctx, "table", tables)
	if err != nil {
		return failed(ctx, "load guest links", err)
	}
	if len(links) > 0 {
		what := "this table"
		if len(tables) > 1 {
			what = "tables in this base"
		}
		return refused(guestLinksWords, what)
	}
	return nil
}

// Delete puts base id in the trash, for its owner or an admin, once it holds
// no live table. The "Tables" base stays.
func Delete(ctx context.Context, id uuid.UUID, actor tableBusiness.Actor) error {
	if id == DefaultBase {
		return errDeleteDefault
	}
	b, err := changeable(ctx, id, actor)
	if err != nil {
		return err
	}
	done, err := model.SoftDelete(ctx, id, actor.UserID)
	if err != nil {
		return failed(ctx, "delete the base", err)
	}
	if !done {
		return notEmpty(ctx, b, actor)
	}
	return nil
}

// notEmpty is why base b couldn't be deleted for actor: its tables, in words
// that never ask them to move tables they can't open (those are counted).
func notEmpty(ctx context.Context, b *model.Base, actor tableBusiness.Actor) error {
	all, err := tableBusiness.BaseTables(ctx, b.Id)
	if err != nil {
		return tooBig(err, "a delete reads")
	}
	seen, err := tableBusiness.TablesInBase(ctx, b.Id, actor)
	if err != nil {
		return tooBig(err, "a delete reads")
	}
	unseen := len(all) - len(seen)
	switch {
	case len(all) == 0:
		// Emptied, or deleted, just now.
		return refused("Its tables changed just now: try again")
	case unseen == 0:
		return errDeleteTables
	case b.Visibility == tableAccess.BaseVisibilityWorkspace:
		return refused(deleteUnseenShown, plural(unseen, "table"))
	}
	return refused(deleteUnseenClosed, plural(unseen, "table"))
}

// MoveInput is where a table moves, and the confirmation a move closing it
// to people who open it needs.
type MoveInput struct {
	Base    uuid.UUID `json:"base_id"`
	Confirm bool      `json:"confirm,omitempty"`
}

// Moved is a table after its move, as the table reads (JSON), with where it
// came from and who the move closed it to (the audit log's).
type Moved struct {
	*tableModel.DataTable
	From  uuid.UUID `json:"-"`
	Loses Loss      `json:"-"`
}

// MoveTable moves table into base: for someone who manages the table and may
// add to the base. A move that closes the table to people who open it now
// (Loss) is made only when confirmed; one into a closed base is refused while
// guests open the table by link.
func MoveTable(ctx context.Context, table uuid.UUID, in MoveInput, actor tableBusiness.Actor) (*Moved, error) {
	if err := tableBusiness.CanManage(ctx, table, actor); err != nil {
		return nil, err
	}
	t, err := tableModel.GetTableByID(ctx, table)
	if err != nil {
		return nil, failed(ctx, "load the table", err)
	}
	if t == nil {
		return nil, tableBusiness.ErrNotFound
	}
	to, err := tableBusiness.BaseToAdd(ctx, in.Base, actor)
	if err != nil {
		return nil, err
	}
	if to == t.BaseID {
		return &Moved{DataTable: t, From: t.BaseID}, nil
	}
	target, err := model.Get(ctx, to)
	if err == nil && target == nil {
		err = errors.New("the base BaseToAdd answered is gone")
	}
	if err != nil {
		return nil, failed(ctx, "load the base", err)
	}
	after := tableBusiness.AudienceOf(target)
	if after.Closed {
		if err := noGuestLinks(ctx, []string{table.String()}); err != nil {
			return nil, err
		}
	}
	loss := lossOf(t, after)
	if loss.any() && !in.Confirm {
		return nil, confirmFirst(loss)
	}
	var moved bool
	err = pgexec.InTx(ctx, func(ctx context.Context) error {
		var err error
		if moved, err = model.MoveTable(ctx, table, to); err == nil && moved {
			tableBusiness.TableMoved(ctx, table)
		}
		return err
	})
	if err != nil {
		return nil, failed(ctx, "move the table", err)
	}
	if !moved {
		return nil, tableBusiness.ErrNotFound
	}
	now, err := tableModel.GetTableByID(ctx, table)
	if err != nil || now == nil {
		return nil, failed(ctx, "load the table", errors.Join(err, errors.New("moved, then not read back")))
	}
	return &Moved{DataTable: now, From: t.BaseID, Loses: loss}, nil
}

// lossOf is who stops opening t when its base's audience becomes after:
// the workspace, when t is shown to it and its base was open; its maker,
// when its base opened to them and after doesn't. Pure.
func lossOf(t *tableModel.DataTable, after tableAccess.BaseAudience) Loss {
	before := tableBusiness.BaseAudienceOf(t)
	var l Loss
	l.Workspace = t.Visibility == tableModel.VisibilityWorkspace && !before.Closed && after.Closed
	maker := tableAccess.Who{User: t.CreatedBy}
	l.Maker = t.CreatedBy != uuid.Nil && tableAccess.BaseOpens(before, maker) && !tableAccess.BaseOpens(after, maker)
	return l
}
