// Package models (ProjectRole) keeps people's roles in projects: admin,
// member, commenter or viewer (migration 320), and the workspace's own role a
// row may carry (custom_role_id, migration 638: jira-14). The graph's member and admin
// edges say who is in a project; a row says how much they may do there
// (business/WorkAccess decides, business/Project writes).
//
// A role taken away is kept (V-184 head 3, migration 549): the row is marked
// deleted_at and deleted_by (whoever took it; NULL for the parity sweep), every
// read says softDelete.Live, and giving the role again brings the same row
// back, live.
package models

import (
	"context"
	"database/sql"
	"errors"

	workRoleDomain "github.com/akashc777/OneCamp/domain/WorkRole"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	softDelete "github.com/akashc777/OneCamp/models/postgres/SoftDelete"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Roles, as rows spell them.
const (
	Admin     = "admin"
	Member    = "member"
	Commenter = "commenter"
	Viewer    = "viewer"
)

// Held is someone's row in a project: its role and, when it carries one of the
// workspace's own roles that is live, that role (Custom, CustomName) and the
// capabilities it adds (Adds). A removed custom role reads as none, so the
// row's role alone holds.
type Held struct {
	Role       string
	Custom     uuid.UUID
	CustomName string
	Adds       []string
}

// ErrNoDatabase is a read or write with no database.
var ErrNoDatabase = errors.New("project roles: not connected")

func connected() bool {
	return postgresInit.DBConn != nil && postgresInit.DBConn.SqlDB != nil
}

// RolesIn is someone's role in each of the projects that has a row for them,
// by project, and whether they are a guest of the workspace (an external
// person, not a bot), read with the rows in one statement. Whether they are a
// guest is read from the person, whatever rows they have: a role with no row
// is the graph's (an admin by the graph alone), and a guest holding one is
// still a guest. Their rows are read whatever person row there is: one with
// no person row (an id that never signed in, a person row gone) still has
// only the role its rows give, never the graph's alone, and is no guest. With
// no database at all (a test, a tool run without one) nobody has a row, so
// the graph's answer stands. A row's live custom role comes with it, in the
// same statement.
func RolesIn(ctx context.Context, userID uuid.UUID, projectIDs []uuid.UUID) (map[uuid.UUID]Held, bool, error) {
	out := map[uuid.UUID]Held{}
	if len(projectIDs) == 0 || !connected() {
		return out, false, nil
	}
	type row struct {
		project uuid.NullUUID
		role    sql.NullString
		custom  heldCustom
		guest   bool
	}
	rows, err := pgexec.Query(ctx,
		`SELECT r.project_id, r.role, w.id, w.name, w.adds::text, COALESCE(u.is_external AND NOT u.is_bot, false)
		   FROM (SELECT $1::uuid AS id) me
		   LEFT JOIN users u ON u.id = me.id
		   LEFT JOIN project_roles r
		     ON r.user_id = me.id AND r.project_id = ANY($2) AND r.deleted_at IS NULL
		   LEFT JOIN work_roles w ON w.id = r.custom_role_id AND `+softDelete.Live("w"),
		func(r pgexec.Row) (row, error) {
			var x row
			err := r.Scan(&x.project, &x.role, &x.custom.id, &x.custom.name, &x.custom.adds, &x.guest)
			return x, err
		}, userID, projectIDs)
	if err != nil {
		return nil, false, err
	}
	guest := false
	for _, x := range rows {
		if x.project.Valid && x.role.Valid {
			out[x.project.UUID] = x.custom.held(x.role.String)
		}
		guest = guest || x.guest
	}
	return out, guest, nil
}

// heldCustom is a row's custom role as a LEFT JOIN of live work_roles reads
// it: all NULL for none.
type heldCustom struct {
	id   uuid.NullUUID
	name sql.NullString
	adds pq.StringArray
}

// held is the row with role and this custom role.
func (c heldCustom) held(role string) Held {
	h := Held{Role: role}
	if c.id.Valid {
		h.Custom, h.CustomName, h.Adds = c.id.UUID, c.name.String, []string(c.adds)
		if h.Adds == nil {
			h.Adds = []string{}
		}
	}
	return h
}

// Roles is everyone's role in a project, by person, each with its live
// custom role.
func Roles(ctx context.Context, projectID uuid.UUID) (map[uuid.UUID]Held, error) {
	if !connected() {
		return nil, ErrNoDatabase
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(c,
		`SELECT r.user_id, r.role, w.id, w.name, w.adds::text FROM project_roles r
		   LEFT JOIN work_roles w ON w.id = r.custom_role_id AND w.deleted_at IS NULL
		  WHERE r.project_id = $1 AND `+softDelete.Live("r"), projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]Held{}
	for rows.Next() {
		var u uuid.UUID
		var role string
		var custom heldCustom
		if err := rows.Scan(&u, &role, &custom.id, &custom.name, &custom.adds); err != nil {
			return nil, err
		}
		out[u] = custom.held(role)
	}
	return out, rows.Err()
}

// RolesOfMany is everyone's role in each of projects, by project then person,
// in one statement (the parity sweep reads a page at a time); a project with
// no rows is missing.
func RolesOfMany(ctx context.Context, projects []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]string, error) {
	if !connected() {
		return nil, ErrNoDatabase
	}
	out := map[uuid.UUID]map[uuid.UUID]string{}
	if len(projects) == 0 {
		return out, nil
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(c,
		`SELECT project_id, user_id, role FROM project_roles WHERE project_id = ANY($1) AND `+softDelete.Live(""), projects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, u uuid.UUID
		var role string
		if err := rows.Scan(&p, &u, &role); err != nil {
			return nil, err
		}
		if out[p] == nil {
			out[p] = map[uuid.UUID]string{}
		}
		out[p][u] = role
	}
	return out, rows.Err()
}

// Set gives someone a role in a project, by whom (uuid.Nil for nobody: the
// parity sweep). A project with no row of its own (one the graph has and
// Postgres doesn't) takes no role: the graph's answer stands for it. A role
// taken away earlier comes back on its own row, live, even when it is the
// same role. A custom role the row carried goes: the role given is all they
// hold (SetCustom gives one).
func Set(ctx context.Context, projectID, userID uuid.UUID, role string, by uuid.UUID) error {
	if !connected() {
		return ErrNoDatabase
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	var grantedBy any
	if by != uuid.Nil {
		grantedBy = by
	}
	_, err := postgresInit.DBConn.SqlDB.ExecContext(c, `
		INSERT INTO project_roles (project_id, user_id, role, granted_by, granted_at)
		SELECT $1, $2, $3, $4, NOW() WHERE EXISTS (SELECT 1 FROM projects WHERE id = $1)
		ON CONFLICT (project_id, user_id) DO UPDATE SET role = EXCLUDED.role, granted_by = EXCLUDED.granted_by, granted_at = NOW(),
		 deleted_at = NULL, deleted_by = NULL, custom_role_id = NULL
		 WHERE project_roles.role <> EXCLUDED.role OR project_roles.deleted_at IS NOT NULL OR project_roles.custom_role_id IS NOT NULL`,
		projectID, userID, role, grantedBy)
	return err
}

// SetCustom gives someone in a project the workspace's live role custom, on
// a row whose role is floor (the custom role's floor: business/WorkAccess),
// by whom. False when nothing changed: the role isn't live, the project has
// no row, or they hold it already.
func SetCustom(ctx context.Context, projectID, userID uuid.UUID, floor string, custom, by uuid.UUID) (bool, error) {
	if !connected() {
		return false, ErrNoDatabase
	}
	n, err := pgexec.Exec(ctx, workRoleDomain.GiveCustom, projectID, userID, floor, custom, softDelete.By(by))
	return n > 0, err
}

// Delete takes someone's role in a project away, by whom (uuid.Nil for
// nobody). The row stays, marked: no read sees it, and Set brings it back.
func Delete(ctx context.Context, projectID, userID, by uuid.UUID) error {
	if !connected() {
		return ErrNoDatabase
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	_, err := postgresInit.DBConn.SqlDB.ExecContext(c,
		`UPDATE project_roles SET deleted_at = NOW(), deleted_by = $3 WHERE project_id = $1 AND user_id = $2 AND `+softDelete.Live(""),
		projectID, userID, softDelete.By(by))
	return err
}

// DeleteIn takes someone's roles in all of the projects away, by whom: they
// left the projects' team. The rows stay, marked, as Delete's.
func DeleteIn(ctx context.Context, userID uuid.UUID, projectIDs []uuid.UUID, by uuid.UUID) error {
	if len(projectIDs) == 0 {
		return nil
	}
	if !connected() {
		return ErrNoDatabase
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	_, err := postgresInit.DBConn.SqlDB.ExecContext(c,
		`UPDATE project_roles SET deleted_at = NOW(), deleted_by = $3 WHERE user_id = $1 AND project_id = ANY($2) AND `+softDelete.Live(""),
		userID, projectIDs, softDelete.By(by))
	return err
}

// Keep makes a project's live rows say exactly roles (by person): it adds,
// changes and brings back rows, and takes away those of people who aren't in
// roles (marked, as Delete's), in one transaction; a row it changes or
// brings back carries no custom role (its floor no longer holds). For the parity sweep; by
// is nobody, so a row it brings back has no granter and one it takes away no
// taker.
func Keep(ctx context.Context, projectID uuid.UUID, roles map[uuid.UUID]string) (changed int, err error) {
	if !connected() {
		return 0, ErrNoDatabase
	}
	err = postgresInit.InTx(ctx, postgresInit.DBConn.DBTimeout, func(ctx context.Context, tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, projectID).Scan(&exists); err != nil || !exists {
			return err
		}
		people := make([]uuid.UUID, 0, len(roles))
		for person, role := range roles {
			people = append(people, person)
			res, err := tx.ExecContext(ctx, `
				INSERT INTO project_roles (project_id, user_id, role) VALUES ($1, $2, $3)
				ON CONFLICT (project_id, user_id) DO UPDATE SET role = EXCLUDED.role, granted_at = NOW(),
				 granted_by = CASE WHEN project_roles.deleted_at IS NULL THEN project_roles.granted_by END,
				 deleted_at = NULL, deleted_by = NULL, custom_role_id = NULL
				 WHERE project_roles.role <> EXCLUDED.role OR project_roles.deleted_at IS NOT NULL`, projectID, person, role)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				changed++
			}
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE project_roles SET deleted_at = NOW(), deleted_by = NULL WHERE project_id = $1 AND NOT (user_id = ANY($2)) AND `+softDelete.Live(""),
			projectID, people)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed += int(n)
		}
		return nil
	})
	return changed, err
}

// RolesAmong is RolesIn for many people at once: each one's role rows in
// the projects, by person and then project. One read.
func RolesAmong(ctx context.Context, userIDs, projectIDs []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]string, error) {
	out := map[uuid.UUID]map[uuid.UUID]string{}
	if len(userIDs) == 0 || len(projectIDs) == 0 || !connected() {
		return out, nil
	}
	type row struct {
		user, project uuid.UUID
		role          string
	}
	rows, err := pgexec.Query(ctx,
		`SELECT user_id, project_id, role FROM project_roles WHERE user_id = ANY($1) AND project_id = ANY($2) AND `+softDelete.Live(""),
		func(r pgexec.Row) (row, error) {
			var x row
			err := r.Scan(&x.user, &x.project, &x.role)
			return x, err
		}, userIDs, projectIDs)
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		if out[x.user] == nil {
			out[x.user] = map[uuid.UUID]string{}
		}
		out[x.user][x.project] = x.role
	}
	return out, nil
}
