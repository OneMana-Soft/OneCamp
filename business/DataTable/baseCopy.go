package business

import (
	"context"
	"encoding/json"
	"fmt"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A copy of tables (airtable-17, a base's Duplicate): the tables a person
// opens, as an import brings them (ImportBase), so the copy is made through
// the one importer of every source, all or nothing (ImportBaseAs). Its keys
// are the ids the tables have (KeysAreIDs): fields, with their configs as
// they are; the links between the tables copied, each pair once, and no
// link to a table left behind (its field is left out and said); rollups by
// the relation they read through and the field they read; formulas as their
// text; the views their copier sees; and, when asked, the rows a page at a
// time with their links among the copied tables. A file stays with its
// table: a files field comes without its cells, said once.

// MaxCopyRows is the most rows a copy of tables brings, in all of them: past
// it the copy is refused, as one that would hold the importer for long.
const MaxCopyRows = 50000

// copyPage is how many rows a copy reads at once; maxCopyViews the most
// views it brings, in all its tables.
const (
	copyPage     = 1000
	maxCopyViews = 10000
)

func countViews(m map[uuid.UUID][]*model.View) int {
	n := 0
	for _, v := range m {
		n += len(v)
	}
	return n
}

var errCopyTooBig = badInput("A copy with its rows brings %d rows at most: copy it without its rows, or copy fewer tables", MaxCopyRows)

// CopyOfTables is tables as a source brings them, for actor, who opens each
// (the caller decided: a base's tables as TablesInBase answers them): with
// their rows when withRows, refused past MaxCopyRows. Each table keeps its
// own audience (a private one stays private), in the base the import makes.
func CopyOfTables(ctx context.Context, tables []*model.DataTable, withRows bool, actor Actor) (ImportBase, error) {
	ids := make([]uuid.UUID, 0, len(tables))
	copied := make(map[uuid.UUID]bool, len(tables))
	for _, t := range tables {
		if canView(t, actor) {
			ids = append(ids, t.Id)
			copied[t.Id] = true
		}
	}
	if withRows {
		n, err := model.CountRowsOfTables(ctx, ids, MaxCopyRows)
		if err != nil {
			return ImportBase{}, storeFailed("failed to count the tables' rows")
		}
		if n > MaxCopyRows {
			return ImportBase{}, errCopyTooBig
		}
	}
	fieldsOf, err := model.FieldsOfTables(ctx, ids)
	if err != nil {
		return ImportBase{}, storeFailed("failed to load the tables' fields")
	}
	viewsOf, err := model.ViewsOfTables(ctx, ids, actor.UserID, maxCopyViews)
	if err != nil {
		return ImportBase{}, storeFailed("failed to load the tables' views")
	}
	out := ImportBase{KeysAreIDs: true}
	if n := countViews(viewsOf); n >= maxCopyViews {
		out.Notes = append(out.Notes, ImportNote{Code: "VIEWS_LEFT_OUT", Msg: fmt.Sprintf("A copy brings %d views at most, so some aren't copied.", maxCopyViews)})
	}
	for _, t := range tables {
		if !copied[t.Id] {
			continue
		}
		it, owned, notes := copyOfTable(t, fieldsOf[t.Id], viewsOf[t.Id], copied)
		out.Notes = append(out.Notes, notes...)
		if withRows {
			it.Rows = newRowCopy(ctx, t.Id, it.Fields, owned).rows
		}
		out.Tables = append(out.Tables, it)
	}
	return out, nil
}

// copyOfTable is table t with its fields and views, as an import brings it,
// and the relations whose links its rows carry (owned: those that store
// their links, to a table copied). A field's config is copied whole; the
// importer makes its ids the copy's own.
func copyOfTable(t *model.DataTable, fields []*model.Field, views []*model.View, copied map[uuid.UUID]bool) (ImportTable, []uuid.UUID, []ImportNote) {
	it := ImportTable{Key: t.Id.String(), Name: t.Name, Icon: deref(t.Icon), Description: deref(t.Description),
		Private: t.Visibility != model.VisibilityWorkspace}
	var owned []uuid.UUID
	var notes []ImportNote
	// The field naming the rows comes first, as an import makes it.
	ordered := make([]*model.Field, 0, len(fields))
	for _, f := range fields {
		if f.Primary {
			ordered = append(ordered, f)
		}
	}
	for _, f := range fields {
		if !f.Primary {
			ordered = append(ordered, f)
		}
	}
	for _, f := range ordered {
		cfg := map[string]any{}
		_ = json.Unmarshal([]byte(f.Config), &cfg)
		in := ImportField{Key: f.Id.String(), Name: f.Name, Type: f.Type, Description: deref(f.Description), Config: cfg}
		switch f.Type {
		case model.FieldRelation:
			l, ok := linkOf(f)
			if !ok {
				// A link to OneCamp's items (tasks, docs): its importer
				// knows only links between tables.
				notes = append(notes, ImportNote{Table: it.Key, Field: in.Key, Code: "LINK_LEFT_OUT", Msg: fmt.Sprintf("%q links to items, not rows, so it isn't copied.", f.Name)})
				continue
			}
			// A link to a table not copied is left out by the importer, and
			// said; its rows' links are never read.
			// Its pair is the field showing its links, or, on the showing
			// side, the field whose links it shows.
			in.LinksTo, in.Pair, in.Config = l.table.String(), l.inverse, nil
			if l.inverseOf != "" {
				in.Pair = l.inverseOf
			}
			if copied[l.table] && l.inverseOf == "" {
				owned = append(owned, f.Id)
			}
		case model.FieldRollup:
			in.Through, _ = cfg["relation"].(string)
			in.Of, _ = cfg["field"].(string)
			in.Aggregate, _ = cfg["aggregate"].(string)
		case model.FieldFormula:
			in.Formula, _ = cfg["formula"].(string)
			delete(cfg, "formula")
		case model.FieldAttachment:
			notes = append(notes, ImportNote{Table: it.Key, Field: in.Key, Code: "FILES_LEFT_OUT", Msg: fmt.Sprintf("%q's files stay with the table they're in, so the copy's cells are empty.", f.Name)})
		}
		it.Fields = append(it.Fields, in)
	}
	for _, v := range views {
		cfg := map[string]any{}
		_ = json.Unmarshal([]byte(v.Config), &cfg)
		it.Views = append(it.Views, ImportView{Name: v.Name, Type: v.Type, Config: cfg})
	}
	return it, owned, notes
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// rowCopy is a table's rows as a copy reads them: each row's stored cells of
// fields (a files cell left out; what a read works out is never stored), and
// its links through owned, each to the rows of a copied table, by their ids.
type rowCopy struct {
	ctx   context.Context
	table uuid.UUID
	keep  map[string]bool
	owned []uuid.UUID
}

func newRowCopy(ctx context.Context, table uuid.UUID, fields []ImportField, owned []uuid.UUID) *rowCopy {
	keep := map[string]bool{}
	for _, f := range fields {
		k, ok := fieldTypes.Kinds.Lookup(f.Type)
		if ok && k.Stored && f.Type != model.FieldRelation && f.Type != model.FieldAttachment {
			keep[f.Key] = true
		}
	}
	return &rowCopy{ctx: ctx, table: table, keep: keep, owned: owned}
}

// rows hands the table's live rows to page a page at a time, in their
// order (ImportTable.Rows): each page is one read of its rows and one of
// their links, so a copy's reads grow with its pages, not its rows.
func (c *rowCopy) rows(page func([]ImportRow) error) error {
	key, after := "", uuid.Nil
	for {
		out, last, err := c.page(key, after)
		if err != nil || len(out) == 0 {
			return err
		}
		if err := page(out); err != nil {
			return err
		}
		if len(out) < copyPage {
			return nil
		}
		key, after = last.PositionKey, last.Id
	}
}

// page is the rows after the row after (with key key), at most copyPage,
// with their links, and the last of them.
func (c *rowCopy) page(key string, after uuid.UUID) ([]ImportRow, *model.Row, error) {
	rows, err := model.ListRowsAfter(c.ctx, c.table, key, after, copyPage)
	if err != nil {
		return nil, nil, storeFailed("failed to load the table's rows")
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}
	ids := make([]uuid.UUID, len(rows))
	limits := make([]int, len(rows))
	for i, r := range rows {
		ids[i], limits[i] = r.Id, maxLinks
	}
	reads := make([]model.LinkRead, len(c.owned))
	for i, f := range c.owned {
		reads[i] = model.LinkRead{Field: f, Rows: ids, Limits: limits}
	}
	links, err := model.LinksOfMany(c.ctx, reads)
	if err != nil {
		return nil, nil, storeFailed("failed to load the table's links")
	}
	out := make([]ImportRow, 0, len(rows))
	for _, r := range rows {
		values := map[string]any{}
		_ = json.Unmarshal([]byte(r.Values), &values)
		cells := make(map[string]any, len(values))
		for k, v := range values {
			if c.keep[k] {
				cells[k] = v
			}
		}
		ir := ImportRow{Key: r.Id.String(), Cells: cells}
		for i, f := range c.owned {
			for _, to := range links[i][r.Id] {
				if ir.Links == nil {
					ir.Links = map[string][]string{}
				}
				ir.Links[f.String()] = append(ir.Links[f.String()], to.String())
			}
		}
		out = append(out, ir)
	}
	return out, rows[len(rows)-1], nil
}
