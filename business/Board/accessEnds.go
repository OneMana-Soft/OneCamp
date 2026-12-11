package business

// A person's "Access ends" on a board (claude-boards-08): a role given until
// a moment, kept in access_grant_expiry as a doc's grants' ends are.
// UpdateBoardPermissions sets and clears it (whoever may set the person's
// role, as EndRefusal allows), getBoardPermissions answers it (Ends), and
// once it passes the access sweep (business/Access EndDueGrants, every
// minute) takes the role away by EndAccess, then forgets the end.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Board"
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	domain "github.com/akashc777/OneCamp/domain/Board"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	accessModels "github.com/akashc777/OneCamp/models/postgres/Access"
	"github.com/google/uuid"
)

func init() { accessBusiness.RegisterEnder(KindBoard, EndAccess) }

// endPrincipal is the principal kind a person's end on a board is kept under.
var endPrincipal = string(accessBusiness.PrincipalUser)

// holdersOf is who holds which role on the board (as GetBoardPermissions
// reads it), by lower case uuid: "full" a co-owner, then "edit", "comment",
// "view". Pure.
func holdersOf(held *dgraphStruct.DgraphBoard) map[string]string {
	if held == nil {
		return map[string]string{}
	}
	holders := dgraphStruct.RoleHolders(held.EditingUser, held.CommentingUser, held.ReadingUser)
	for _, u := range held.CoOwners {
		if u != nil && u.Uuid != "" {
			holders[strings.ToLower(u.Uuid)] = "full"
		}
	}
	return holders
}

// shiftsOf is how the (one-role-each) change moves each person it names from
// the roles holders says they hold. Pure.
func shiftsOf(holders map[string]string, in adapter.InputUpdateBoardPermissions) []auditBusiness.AccessShift {
	return auditBusiness.RoleShifts(holders,
		map[string][]string{"full": in.AddCoOwners, "edit": in.AddEditors, "comment": in.AddCommenters, "view": in.AddViewers},
		map[string][]string{"full": in.RemoveCoOwners, "edit": in.RemoveEditors, "comment": in.RemoveCommenters, "view": in.RemoveViewers})
}

// rolesAfter is who holds which role once the shifts are made. Pure.
func rolesAfter(holders map[string]string, shifts []auditBusiness.AccessShift) map[string]string {
	after := maps.Clone(holders)
	for _, s := range shifts {
		if s.To == "" {
			delete(after, s.UserUUID)
		} else {
			after[s.UserUUID] = s.To
		}
	}
	return after
}

// namedInRoles is everyone the change names in a role list. Pure.
func namedInRoles(in adapter.InputUpdateBoardPermissions) []string {
	return slices.Concat(in.AddEditors, in.RemoveEditors, in.AddCommenters, in.RemoveCommenters,
		in.AddViewers, in.RemoveViewers, in.AddCoOwners, in.RemoveCoOwners)
}

// namesRoles is whether the change names anyone in a role list, rather than
// only setting ends. Pure.
func namesRoles(in adapter.InputUpdateBoardPermissions) bool { return len(namedInRoles(in)) > 0 }

// endsAsRoles is the change as the role rule (roleChangeRefusal) reads it
// with its ends: a person given an end, or made to last, whom no role list
// names is asked to keep the role they hold, so whoever may set that role
// sets their end (a co-owner's the owner's alone, an editor's on people they
// add only). The owner's access never ends (ErrOwnersAccess); someone with no
// role on the board has none to end (ErrEndNotOnBoard). Pure.
func endsAsRoles(board *dgraphStruct.DgraphBoard, in adapter.InputUpdateBoardPermissions, holders map[string]string) (adapter.InputUpdateBoardPermissions, error) {
	named := map[string]bool{}
	for _, id := range namedInRoles(in) {
		named[strings.ToLower(id)] = true
	}
	keep := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(in.Until)) {
		lower := strings.ToLower(id)
		switch {
		case named[lower]:
		case board.CreatedBy != nil && strings.EqualFold(id, board.CreatedBy.Uuid):
			return in, ErrOwnersAccess
		case holders[lower] == "":
			return in, ErrEndNotOnBoard
		default:
			keep[holders[lower]] = append(keep[holders[lower]], id)
		}
	}
	asked := in
	asked.AddCoOwners = slices.Concat(in.AddCoOwners, keep["full"])
	asked.AddEditors = slices.Concat(in.AddEditors, keep["edit"])
	asked.AddCommenters = slices.Concat(in.AddCommenters, keep["comment"])
	asked.AddViewers = slices.Concat(in.AddViewers, keep["view"])
	return asked, nil
}

// endsRefusal is why the change's ends may not be set, nil when they may:
// each end is for someone the change leaves holding a role (after), and
// EndRefusal's (a co-owner's, before or after the change, is the owner's).
// A null end makes access last and is refused nothing more. Pure.
func endsRefusal(board *dgraphStruct.DgraphBoard, userUUID string, until map[string]*time.Time, holders, after map[string]string, now time.Time) error {
	for _, id := range slices.Sorted(maps.Keys(until)) {
		if until[id] == nil {
			continue
		}
		lower := strings.ToLower(id)
		if after[lower] == "" {
			return ErrEndNotOnBoard
		}
		if err := EndRefusal(IsOwner(board, userUUID), holders[lower] == "full" || after[lower] == "full", *until[id], now); err != nil {
			return err
		}
	}
	return nil
}

// setEnds stores the change's ends once its roles are written: each end at
// the role its person now holds (after), a null one forgotten, and the end of
// everyone the change took off the board forgotten with their role. It runs
// both statements and reports either's failure.
func setEnds(ctx context.Context, in adapter.InputUpdateBoardPermissions, byUUID string, after map[string]string, shifts []auditBusiness.AccessShift) error {
	board, err := uuid.Parse(in.BoardId)
	if err != nil {
		return err
	}
	var by *uuid.UUID
	if u, err := uuid.Parse(byUUID); err == nil {
		by = &u
	}
	// One statement forgets every end that goes and one sets every end that
	// stays, whatever the number of people (models/postgres/Access).
	var forget []uuid.UUID
	for _, s := range shifts {
		if p, err := uuid.Parse(s.UserUUID); err == nil && s.To == "" {
			forget = append(forget, p)
		}
	}
	ends := map[uuid.UUID]accessModels.GrantEnd{}
	for id, until := range in.Until {
		p, err := uuid.Parse(id)
		switch {
		case err != nil:
		case until == nil:
			forget = append(forget, p)
		default:
			ends[p] = accessModels.GrantEnd{Level: after[strings.ToLower(id)], At: until.UTC()}
		}
	}
	return errors.Join(accessModels.ClearExpiry(ctx, KindBoard, []uuid.UUID{board}, endPrincipal, forget...),
		accessModels.SetExpiries(ctx, KindBoard, board, endPrincipal, by, ends))
}

// Ends is when each person's role on the board ends, by their uuid: the
// roles given until a moment, as a doc's readers read theirs
// (business/Doc docReaders). People whose access lasts aren't in it.
func Ends(ctx context.Context, boardUUID string) (map[string]time.Time, error) {
	id, err := uuid.Parse(boardUUID)
	if err != nil {
		return nil, helpers.ErrNotFound
	}
	rows, err := accessModels.ListExpiry(ctx, KindBoard, id)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range rows {
		if e != nil && e.PrincipalKind == endPrincipal {
			out[e.PrincipalUUID.String()] = e.ExpiresAt
		}
	}
	return out, nil
}

// EndAccess is the board's ender (business/Access RegisterEnder): once a
// person's end has passed, the sweep (EndDueGrants) takes their role on the
// board away as the system, by the role write UpdateBoardPermissions makes
// without its who-may rules (changeRoles: recorded as board.access_ended
// before it is made, no record, no action), then forgets the end. A board in
// the trash loses the role too, so a restore brings back only what was meant
// to last. A team holds no role on a board and the owner's access never
// ends: nothing to take. accessBusiness.ErrNotFound for a board gone for good.
func EndAccess(ctx context.Context, boardUUID, principalKind, principalUUID string) error {
	if principalKind != endPrincipal {
		return nil
	}
	held, err := domain.GetBoardPermissions(ctx, boardUUID)
	if errors.Is(err, helpers.ErrNotFound) || (err == nil && (held == nil || held.Uuid == "")) {
		return accessBusiness.ErrNotFound
	}
	if err != nil {
		return err
	}
	id := strings.ToLower(principalUUID)
	holders := holdersOf(held)
	if holders[id] == "" || (held.CreatedBy != nil && strings.EqualFold(held.CreatedBy.Uuid, id)) {
		return nil
	}
	gone := []string{id}
	in := oneRoleEach(adapter.InputUpdateBoardPermissions{BoardId: boardUUID,
		RemoveEditors: gone, RemoveCommenters: gone, RemoveViewers: gone, RemoveCoOwners: gone})
	if err := changeRoles(ctx, auditBusiness.Principal{Kind: auditBusiness.ActorSystem}, "board.access_ended",
		"A person's access to a board ended", held, in, shiftsOf(holders, in)); err != nil {
		return err
	}
	// Search stops granting the board to whoever's end came before this returns.
	SettleBoardSearch(ctx, boardUUID)
	return nil
}
