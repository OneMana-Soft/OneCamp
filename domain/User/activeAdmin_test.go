package domain

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/google/uuid"
)

// adminRead stands in for Postgres under loadActiveUserWithAdminFlag's one
// query: it fails the query with err, or answers it with row (nil: no row).
// No Redis in a unit test, so every lookup reaches it.
type adminRead struct {
	row []driver.Value
	err error
}

func (a adminRead) Connect(context.Context) (driver.Conn, error) { return a, nil }
func (a adminRead) Driver() driver.Driver                        { return a }
func (a adminRead) Open(string) (driver.Conn, error)             { return a, nil }
func (adminRead) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("no statements") }
func (adminRead) Close() error                                   { return nil }
func (adminRead) Begin() (driver.Tx, error)                      { return nil, errors.New("no transactions") }

func (a adminRead) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if a.err != nil {
		return nil, a.err
	}
	r := &adminRows{}
	if a.row != nil {
		r.rows = [][]driver.Value{a.row}
	}
	return r, nil
}

type adminRows struct{ rows [][]driver.Value }

func (*adminRows) Columns() []string {
	return []string{"id", "email_id", "created_at", "updated_at", "deleted_at", "is_admin", "is_external", "is_bot"}
}
func (*adminRows) Close() error { return nil }
func (r *adminRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// ActiveAdmin tells a no from a read that failed: a read that failed is its
// error and never an admin (callers that drop the error then fail closed:
// safefetch.EndpointPolicy(false)); no live account is (false, nil); an
// admin's row is (true, nil), and a member's (false, nil).
func TestActiveAdminTellsANoFromAReadThatFailed(t *testing.T) {
	was := postgresInit.DBConn
	t.Cleanup(func() { postgresInit.DBConn = was })
	use := func(a adminRead) {
		postgresInit.DBConn = &postgresInit.DB{SqlDB: sql.OpenDB(a), DBTimeout: time.Second}
	}
	id := uuid.New()
	row := func(admin bool) []driver.Value {
		return []driver.Value{id.String(), "someone@example.com", time.Now(), time.Now(), nil, admin, false, false}
	}
	down := errors.New("pq: connection refused")

	use(adminRead{err: down})
	if admin, err := ActiveAdmin(context.Background(), &id); admin || !errors.Is(err, down) {
		t.Errorf("a read that failed: (%v, %v), want (false, %v)", admin, err, down)
	}

	for _, c := range []struct {
		name string
		read adminRead
		want bool
	}{
		{"no live account", adminRead{}, false},
		{"an admin", adminRead{row: row(true)}, true},
		{"a member", adminRead{row: row(false)}, false},
	} {
		use(c.read)
		if admin, err := ActiveAdmin(context.Background(), &id); admin != c.want || err != nil {
			t.Errorf("%s: (%v, %v), want (%v, nil)", c.name, admin, err, c.want)
		}
	}
}
