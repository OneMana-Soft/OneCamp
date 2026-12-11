package business

// Formula fields (business/Formula). A formula's values are worked
// out each time rows are read, never stored, so every reader (the grid, the
// guest link, the rows API, totals and a table's questions, AI columns) gets
// the same value, and one that reads TODAY() is never stale. A field's config
// stores the formula with fields named by id ({"formula": "{#<id>} * 2"}), so
// renaming a field doesn't break it; readers get it with names.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	formula "github.com/akashc777/OneCamp/business/Formula"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/topo"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// WithZone carries the time zone the request's reader is in, where a
// formula's TODAY() is (helpers.WithZone, as task fields' formulas read it).
func WithZone(ctx context.Context, tz string) context.Context {
	return helpers.WithZone(ctx, tz)
}

func zoneFrom(ctx context.Context) *time.Location { return helpers.ZoneOf(ctx) }

// kindOf is how a field's cells read in a formula: as its kind says
// (business/FieldTypes), text for one nothing knows.
func kindOf(fieldType string) formula.Kind {
	return fieldTypes.FormulaKindOf(fieldType)
}

// kindOfField is how a field's cells read in a formula: a rollup by what it
// gives, any other field by its type.
func kindOfField(f *model.Field) formula.Kind {
	if cfg, ok := rollupOf(f); ok {
		if cfg.Aggregate == rollupByFormula {
			return rollupProgram(cfg.Formula).Kind(rollupDraftID)
		}
		if k, ok := rollupGives[cfg.Aggregate]; ok {
			return k
		}
		return formula.KindText
	}
	return kindOf(f.Type)
}

// withLinked gives each link field among in the fields of the table it
// links to, which its formulas read as {Link}.{Field}; theirs is a table's
// fields, nil when the reader can't open it (nothing to read there).
func withLinked(in []formula.Field, fields []*model.Field, theirs func(table uuid.UUID) []*model.Field) []formula.Field {
	links := map[string]uuid.UUID{}
	for _, f := range fields {
		if l, ok := linkOf(f); ok {
			links[f.Id.String()] = l.table
		}
	}
	for i := range in {
		if table, ok := links[in[i].ID]; ok {
			if their := theirs(table); len(their) > 0 {
				in[i].Linked = formulaInputs(their)
			}
		}
	}
	return in
}

// linkedFieldsFor is the fields of each table a formula being saved or
// previewed may read through a link: those of tables the actor can open,
// loaded once each.
func linkedFieldsFor(ctx context.Context, actor Actor) func(table uuid.UUID) []*model.Field {
	loaded := map[uuid.UUID][]*model.Field{}
	return func(table uuid.UUID) []*model.Field {
		if fs, ok := loaded[table]; ok {
			return fs
		}
		loaded[table] = nil
		t, err := model.GetTableByID(ctx, table)
		if err != nil || t == nil || !opens(ctx, t, actor) {
			return nil
		}
		fs, err := model.ListFields(ctx, table)
		if err != nil {
			return nil
		}
		loaded[table] = liveOnly(fs)
		return loaded[table]
	}
}

// formulaRow is what a row's formulas read of the row itself: RECORD_ID(),
// CREATED_TIME() and LAST_MODIFIED_TIME().
func formulaRow(r *model.Row) formula.Row {
	return formula.Row{ID: r.Id.String(), Created: r.CreatedAt, Modified: r.UpdatedAt}
}

// storedFormula is a formula field's formula as stored.
func storedFormula(f *model.Field) string {
	var cfg struct {
		Formula string `json:"formula"`
	}
	_ = json.Unmarshal([]byte(f.Config), &cfg)
	return cfg.Formula
}

// formulaInputs is a table's fields as formulas see them.
func formulaInputs(fields []*model.Field) []formula.Field {
	out := make([]formula.Field, 0, len(fields))
	for _, f := range fields {
		in := formula.Field{ID: f.Id.String(), Name: f.Name, Kind: kindOfField(f)}
		if f.Type == model.FieldFormula {
			in.IsFormula, in.Formula = true, storedFormula(f)
		}
		out = append(out, in)
	}
	return out
}

// withComputed works out a page of rows' computed cells, as one read
// (computed.go): the labels of the rows they link to, the links other tables
// make to them, rollups and formulas. It writes them into each row's stored
// text, where every reader finds a cell, and returns what it found, for
// presentComputedFields.
func withComputed(ctx context.Context, fields []*model.Field, rows []*model.Row) *computed {
	c := planComputed(ctx, fields)
	c.apply(ctx, rows)
	return c
}

// withComputedFor is withComputed for only the computed cells of the fields
// ids names, and of those they read: a query's, which reads no others.
func withComputedFor(ctx context.Context, fields []*model.Field, rows []*model.Row, ids []string) {
	if len(ids) > 0 {
		planComputedFor(ctx, fields, computedNeeds(fields, ids)).apply(ctx, rows)
	}
}

// member is one of the cells in a row's stored text: its key, and where it
// lies, as `"key": value` from start to end, with the value from value.
type member struct {
	key               string
	start, value, end int
}

// rowMembers finds the cells in a row's stored text, a JSON object, without
// decoding them. ok is false when the text isn't one.
func rowMembers(s string) ([]member, bool) {
	i := skipSpace(s, 0)
	if i == len(s) || s[i] != '{' {
		return nil, false
	}
	var ms []member
	if i = skipSpace(s, i+1); i < len(s) && s[i] == '}' {
		return ms, skipSpace(s, i+1) == len(s)
	}
	for {
		if i == len(s) || s[i] != '"' {
			return nil, false
		}
		start := i
		end, ok := skipString(s, i)
		if !ok {
			return nil, false
		}
		key := s[i+1 : end-1]
		if strings.IndexByte(key, '\\') >= 0 && json.Unmarshal([]byte(s[i:end]), &key) != nil {
			return nil, false
		}
		if i = skipSpace(s, end); i == len(s) || s[i] != ':' {
			return nil, false
		}
		value := skipSpace(s, i+1)
		if i, ok = skipValue(s, value); !ok {
			return nil, false
		}
		ms = append(ms, member{key: key, start: start, value: value, end: i})
		if i = skipSpace(s, i); i == len(s) {
			return nil, false
		}
		switch s[i] {
		case ',':
			i = skipSpace(s, i+1)
		case '}':
			return ms, skipSpace(s, i+1) == len(s)
		default:
			return nil, false
		}
	}
}

// canonicalMembers is for text rowMembers can't read: written again by
// encoding/json, which every JSON object survives, and read from that; an
// empty object when it isn't one.
func canonicalMembers(s string) ([]member, string) {
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(s), &raw) == nil && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			if cells, ok := rowMembers(string(b)); ok {
				return cells, string(b)
			}
		}
	}
	return nil, "{}"
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

// skipString is where the JSON string opening at s[i] ends, after its quote.
func skipString(s string, i int) (int, bool) {
	for j := i + 1; j < len(s); {
		k := strings.IndexAny(s[j:], `"\`)
		if k < 0 {
			break
		}
		if j += k; s[j] == '\\' {
			j += 2
			continue
		}
		return j + 1, true
	}
	return 0, false
}

// skipValue is where the JSON value starting at s[i] ends.
func skipValue(s string, i int) (int, bool) {
	if i == len(s) {
		return 0, false
	}
	switch s[i] {
	case '"':
		return skipString(s, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(s); j++ {
			switch s[j] {
			case '"':
				end, ok := skipString(s, j)
				if !ok {
					return 0, false
				}
				j = end - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return j + 1, true
				}
			}
		}
		return 0, false
	}
	// A number, true, false or null runs to the next comma, brace or space.
	j := i
	for j < len(s) && s[j] != ',' && s[j] != '}' && s[j] != ']' && s[j] != ' ' && s[j] != '\t' && s[j] != '\n' && s[j] != '\r' {
		j++
	}
	return j, j > i
}

// withValues is a row's stored text with its computed values (out, by field
// id, as JSON values; nil for none): the stored cells of the fields keep
// names as they were, less any under a computed field's id, then the values.
func withValues(s string, cells []member, out map[string]interface{}, keep map[string]bool) string {
	ids := make([]string, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	b.Grow(len(s) + 64*len(ids))
	b.WriteByte('{')
	n := 0
	next := func() {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
	}
	for _, m := range cells {
		if _, computed := out[m.key]; !computed && keep[m.key] {
			next()
			b.WriteString(s[m.start:m.end])
		}
	}
	for _, id := range ids {
		j := out[id]
		if j == nil {
			continue
		}
		v, err := json.Marshal(j)
		if err != nil {
			continue
		}
		key, _ := json.Marshal(id)
		next()
		b.Write(key)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.String()
}

// keepCells is a row's stored text with the cells of the fields keep names
// (by id) alone: the text itself when it has no others.
func keepCells(s string, keep map[string]bool) string {
	cells, ok := rowMembers(s)
	if !ok {
		cells, s = canonicalMembers(s)
	}
	for _, m := range cells {
		if !keep[m.key] {
			return withValues(s, cells, nil, keep)
		}
	}
	return s
}

// listFields reads a table's fields for the rows a read works out: a seam,
// so a test can count those reads (one per read of cells, CR-228 F1).
var listFields = model.ListFields

// readWithComputed loads a table's fields and works out its computed cells
// for rows, which the rows API loads on its own. Without the fields no row
// goes out: it would go as stored, its deleted fields' cells and all
// (errRowsUnavailable).
func readWithComputed(ctx context.Context, tableID uuid.UUID, rows []*model.Row) ([]*model.Row, error) {
	rows, _, err := readWorkedOut(ctx, tableID, rows)
	return rows, err
}

// readWorkedOut is readWithComputed that also gives the fields it read (none
// when there are no rows), so a caller that needs them reads them once.
func readWorkedOut(ctx context.Context, tableID uuid.UUID, rows []*model.Row) ([]*model.Row, []*model.Field, error) {
	if len(rows) == 0 {
		return rows, nil, nil
	}
	fields, err := listFields(ctx, tableID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/DataTable readWithComputed: %v", err)
		return nil, nil, errRowsUnavailable
	}
	withComputed(ctx, fields, rows)
	return rows, fields, nil
}

// stripComputed takes what each read works out out of a row being written,
// as the grid sends a row back with it in: formula and rollup values, the
// cells of links to tables, which aren't stored in a row's values (a write
// sets them with takeLinks), and what is read from the row itself (its
// number, when it was made and last changed, and by whom), which nobody
// writes.
func stripComputed(fields []*model.Field, values map[string]interface{}) map[string]interface{} {
	for _, f := range fields {
		if readsWorkOut(f) {
			delete(values, f.Id.String())
		}
	}
	return values
}

// readsWorkOut is whether f's cells are worked out on every read rather than
// stored in a row's values: a formula, a rollup, a link to a table, or what
// is read from the row itself. Pure.
func readsWorkOut(f *model.Field) bool {
	_, isLink := linkOf(f)
	return isLink || f.Type == model.FieldFormula || f.Type == model.FieldRollup || rowStamp(f) != nil
}

// How many fields a table can have of each kind worked out on every read,
// for every row: formulas, rollups, and relations linking to tables (each
// reads another table).
var maxComputed = map[string]int{
	model.FieldFormula:  100,
	model.FieldRollup:   100,
	model.FieldRelation: 50,
}

// computedName is how the limit names each kind of field.
var computedName = map[string]string{
	model.FieldFormula:  "formula fields",
	model.FieldRollup:   "rollups",
	model.FieldRelation: "fields linking to tables",
}

// roomFor is why field self can't be of a kind worked out on every read
// (fieldType; for a relation, linking is whether it links to a table): the
// table already has as many as it can, not counting self.
func roomFor(fields []*model.Field, self uuid.UUID, fieldType string, linking bool) error {
	limit, ok := maxComputed[fieldType]
	if !ok || (fieldType == model.FieldRelation && !linking) {
		return nil
	}
	n := 0
	for _, f := range fields {
		if f.Id == self || f.Type != fieldType {
			continue
		}
		if _, isLink := linkOf(f); fieldType != model.FieldRelation || isLink {
			n++
		}
	}
	if n >= limit {
		return fmt.Errorf("A table can have at most %d %s", limit, computedName[fieldType])
	}
	return nil
}

// roomForFormula is roomFor a formula field.
func roomForFormula(fields []*model.Field, self uuid.UUID) error {
	return roomFor(fields, self, model.FieldFormula, false)
}

// draftID is how a formula check names the field being saved: its id, or
// "new" for one that isn't saved yet.
func draftID(self uuid.UUID) string {
	if self == uuid.Nil {
		return "new"
	}
	return self.String()
}

// formulaConfigWith checks a formula field's formula against the table's
// other fields, and returns the config to store: the formula with fields by
// id. self is the field being saved (uuid.Nil for a new one); theirs is the
// fields of the tables its links link to, for {Link}.{Field} (nil for none).
func formulaConfigWith(fields []*model.Field, self uuid.UUID, cfg map[string]interface{}, theirs func(uuid.UUID) []*model.Field) (map[string]interface{}, error) {
	if err := roomForFormula(fields, self); err != nil {
		return nil, err
	}
	src, _ := cfg["formula"].(string)
	inputs := formulaInputs(fields)
	if theirs != nil {
		inputs = withLinked(inputs, fields, theirs)
	}
	if _, err := formula.Check(src, inputs, draftID(self)); err != nil {
		return nil, err
	}
	stored, err := formula.Canonical(src, inputs)
	if err != nil {
		return nil, err
	}
	out := map[string]interface{}{}
	for k, v := range cfg {
		out[k] = v
	}
	out["formula"] = stored
	format, err := resultFormat(cfg["format"])
	if err != nil {
		return nil, err
	}
	delete(out, "format")
	if format != nil {
		out["format"] = format
	}
	// Worked out on each read; never stored.
	delete(out, "result")
	delete(out, "error")
	return out, nil
}

// formulasInOrder puts a template's formula fields in an order where each
// comes after the formulas it reads, so one pass adds them all. Formulas that
// read each other in a loop come last, and fail their check.
func formulasInOrder(fis []FieldInput) []FieldInput {
	byName := map[string]int{}
	for i, fi := range fis {
		name := strings.ToLower(strings.TrimSpace(fi.Name))
		if _, taken := byName[name]; !taken {
			byName[name] = i
		}
	}
	idx := make([]int, len(fis))
	for i := range fis {
		idx[i] = i
	}
	ordered, looped := topo.Order(idx, func(i int) []int {
		src, _ := fis[i].Config["formula"].(string)
		var reads []int
		for _, ref := range formula.Refs(src) {
			if j, ok := byName[strings.ToLower(ref)]; ok {
				reads = append(reads, j)
			}
		}
		return reads
	})
	out := make([]FieldInput, 0, len(fis))
	for _, i := range append(ordered, looped...) {
		out = append(out, fis[i])
	}
	return out
}

// FormulaPreview is a formula being written, checked against the table's
// fields: what it gives and its values in the first rows, or why it can't be
// read (formula.Preview, as task fields answer theirs).
type FormulaPreview = formula.Preview

// previewRows is how many rows a preview works out.
const previewRows = 5

// PreviewFormula checks a formula for a field (uuid.Nil for a new one) on a
// table the actor may manage, without saving it.
func PreviewFormula(ctx context.Context, tableID, fieldID uuid.UUID, src string, actor Actor) (*FormulaPreview, error) {
	if _, err := loadManageable(ctx, tableID, actor); err != nil {
		return nil, err
	}
	fields, err := model.ListFields(ctx, tableID)
	if err != nil {
		return nil, fmt.Errorf("failed to load fields")
	}
	if err := roomForFormula(fields, fieldID); err != nil {
		return &FormulaPreview{Result: formula.KindText.Name(), Error: err.Error(), Values: []interface{}{}}, nil
	}
	inputs := withLinked(formulaInputs(fields), fields, linkedFieldsFor(ctx, actor))
	return previewOn(ctx, tableID, fieldID, src, actor, fields, inputs)
}

// previewOn is PreviewFormula once the table is known to be the actor's to
// manage and its fields are read: the AI's formula (formulaAssist.go) is
// previewed on the same read it was checked against.
func previewOn(ctx context.Context, tableID, fieldID uuid.UUID, src string, actor Actor, fields []*model.Field, inputs []formula.Field) (*FormulaPreview, error) {
	kind, err := formula.Check(src, inputs, draftID(fieldID))
	if err != nil {
		return &FormulaPreview{Result: kind.Name(), Error: err.Error(), Values: []interface{}{}}, nil
	}
	stored, err := formula.Canonical(src, inputs)
	if err != nil {
		return &FormulaPreview{Result: kind.Name(), Error: err.Error(), Values: []interface{}{}}, nil
	}
	// The draft stands in for the field, and runs on the first rows.
	draft := &model.Field{Id: uuid.New(), TableId: tableID, Name: "", Type: model.FieldFormula}
	if fieldID != uuid.Nil {
		draft.Id = fieldID
	}
	cfg, _ := json.Marshal(map[string]string{"formula": stored})
	draft.Config = string(cfg)
	with := make([]*model.Field, 0, len(fields)+1)
	for _, f := range fields {
		if f.Id != draft.Id {
			with = append(with, f)
		}
	}
	with = append(with, draft)
	rows, err := model.ListRows(ctx, tableID, previewRows, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to load rows")
	}
	withComputed(asViewer(ctx, actor), with, rows)
	out := &FormulaPreview{Result: kind.Name(), Values: make([]interface{}, 0, len(rows))}
	for _, r := range rows {
		out.Values = append(out.Values, parseRowValues(r.Values)[draft.Id.String()])
	}
	return out, nil
}
