package business

// A table as a live entity (business/EntityLink): what a chip, a conversation
// tab (chat B16) and business/Access ReadableTitles name a table by, for one
// reader, decided by the tables' own rule (decideTables, the Access
// Resolver's "table" kind) in one read of the tables and one of the grants,
// however many are asked. A table the reader can't open is left out, so it
// reads as access "none" and its name never reaches them; a deleted one is
// "gone".

import (
	"context"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

func init() {
	entityLinkBusiness.RegisterKind(tableAccess.KindTable, readTableEntities)
	entityLinkBusiness.RegisterKind(tableAccess.KindTableRow, readRowEntities)
}

// Where the tables and their decisions are read from (seams for tests).
var (
	entityTables   = model.TablesByIDs
	entityDecides  = decideTables
	rowDecides     = accessBusiness.ResolveAll
	rowEntityNames = RowTitles
)

func readTableEntities(ctx context.Context, who accessBusiness.Subject, ids []string) (map[string]entityLinkBusiness.Entity, error) {
	asked := map[uuid.UUID][]string{}
	wanted := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(strings.TrimSpace(id))
		if err != nil {
			continue
		}
		if _, seen := asked[parsed]; !seen {
			wanted = append(wanted, parsed)
		}
		asked[parsed] = append(asked[parsed], id)
	}
	out := map[string]entityLinkBusiness.Entity{}
	user, err := uuid.Parse(who.UserUUID)
	if err != nil || len(wanted) == 0 {
		return out, nil
	}
	tables, err := entityTables(ctx, wanted)
	if err != nil {
		return nil, err
	}
	decided, err := entityDecides(ctx, tables, Actor{UserID: user, IsAdmin: who.Admin})
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		if t == nil {
			continue
		}
		e, ok := tableEntity(t, decided[t.Id])
		if !ok {
			continue
		}
		for _, id := range asked[t.Id] {
			out[id] = e
		}
	}
	return out, nil
}

// tableEntity is a table as its reader may see it, decided d: gone once
// deleted, its name and icon when they may open it, and nothing (ok false)
// otherwise. Pure.
func tableEntity(t *model.DataTable, d accessBusiness.Decision) (entityLinkBusiness.Entity, bool) {
	switch {
	case t.DeletedAt != nil || d.Deleted:
		return entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessGone}, true
	case d.Level < accessBusiness.LevelView:
		return entityLinkBusiness.Entity{}, false
	}
	data := map[string]any{"name": t.Name, "title": t.Name}
	if t.Icon != nil && *t.Icon != "" {
		data["icon"] = *t.Icon
	}
	return entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessOK, Title: t.Name, Data: data}, true
}

// readRowEntities: a row (a form's answer among them) as a live entity, for a
// customer request quoted from it (business/Customer) or a chip naming it.
// The Access Resolver's "table_row" decides (rowAccess.go: the row's own
// table, never a table the asker names), every row in one call; a row they
// can't open is left out, so it reads as access "none" and its name never
// reaches them; one in the trash is "gone". Its name is as its links name it,
// with its table's.
func readRowEntities(ctx context.Context, who accessBusiness.Subject, ids []string) (map[string]entityLinkBusiness.Entity, error) {
	asked := map[uuid.UUID][]string{}
	res := make([]accessBusiness.Resource, 0, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(strings.TrimSpace(id))
		if err != nil {
			continue
		}
		if _, seen := asked[parsed]; !seen {
			res = append(res, accessBusiness.Resource{Kind: tableAccess.KindTableRow, UUID: parsed.String()})
		}
		asked[parsed] = append(asked[parsed], id)
	}
	out := map[string]entityLinkBusiness.Entity{}
	if len(res) == 0 {
		return out, nil
	}
	decided, err := rowDecides(ctx, who, res)
	if err != nil {
		return nil, err
	}
	var open []uuid.UUID
	for _, r := range res {
		d := decided[r]
		switch {
		case d.Level >= accessBusiness.LevelView:
			open = append(open, uuid.MustParse(r.UUID))
		case d.Was >= accessBusiness.LevelView:
			for _, id := range asked[uuid.MustParse(r.UUID)] {
				out[id] = entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessGone}
			}
		}
	}
	if len(open) == 0 {
		return out, nil
	}
	names, err := rowEntityNames(ctx, open)
	if err != nil {
		return nil, err
	}
	for _, id := range open {
		n, ok := names[id]
		if !ok {
			continue
		}
		e := entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessGone}
		if !n.Deleted {
			e = entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessOK, Title: n.Title,
				Data: map[string]any{"title": n.Title, "table_id": n.Table.String(), "table_name": n.TableName}}
		}
		for _, a := range asked[id] {
			out[a] = e
		}
	}
	return out, nil
}
