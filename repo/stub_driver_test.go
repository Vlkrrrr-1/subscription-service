package repo

// A minimal database/sql/driver stub (stdlib only — no sqlmock for
// forty lines of interface). It records begin/exec/commit/rollback in
// order and can serve one query result, which is exactly enough to
// unit-test the Committer's transaction semantics and GetByID's scan
// paths.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
)

type stubConn struct {
	log     []string
	execErr error     // returned by every ExecContext when set
	rows    *stubRows // served by QueryContext; nil means an empty result set
}

// driver.Conn

func (c *stubConn) Prepare(string) (driver.Stmt, error) {
	return nil, fmt.Errorf("prepared statements not supported by stub")
}
func (c *stubConn) Close() error { return nil }
func (c *stubConn) Begin() (driver.Tx, error) {
	c.log = append(c.log, "begin")
	return stubTx{conn: c}, nil
}

// driver.ExecerContext — lets *sql.Tx route ExecContext straight here.

func (c *stubConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.log = append(c.log, "exec")
	if c.execErr != nil {
		return nil, c.execErr
	}
	return driver.RowsAffected(1), nil
}

// driver.QueryerContext — backs QueryRowContext in GetByID.

func (c *stubConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.rows == nil {
		return &stubRows{}, nil // empty set -> sql.ErrNoRows on Scan
	}
	return c.rows, nil
}

type stubTx struct{ conn *stubConn }

func (t stubTx) Commit() error {
	t.conn.log = append(t.conn.log, "commit")
	return nil
}
func (t stubTx) Rollback() error {
	t.conn.log = append(t.conn.log, "rollback")
	return nil
}

type stubRows struct {
	cols []string
	data [][]driver.Value
	pos  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.pos])
	r.pos++
	return nil
}

type stubDriver struct{ conn *stubConn }

func (d *stubDriver) Open(string) (driver.Conn, error) { return d.conn, nil }

var stubSeq atomic.Int64

// newStubDB registers a uniquely-named stub driver (sql.Register panics
// on duplicates) and returns a *sql.DB backed by conn.
func newStubDB(t *testing.T, conn *stubConn) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("stub-%d", stubSeq.Add(1))
	sql.Register(name, &stubDriver{conn: conn})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("open stub db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
