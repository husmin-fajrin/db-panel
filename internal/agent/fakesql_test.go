package agent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A minimal database/sql driver for tests that need no MySQL: a query is
// answered by the first handler whose key the query contains. It exists so
// that the reads of root's unlock-master (IS_USED_LOCK, Uptime, the process
// list) can be shown values a real server would not give on demand (NULL, a
// start time that differs).

type fakeRows struct {
	cols []string
	rows [][]driver.Value
}

type fakeSQL struct {
	mu       sync.Mutex
	handlers []fakeHandler
	queries  []string
}

type fakeHandler struct {
	key string
	fn  func(args []driver.NamedValue) (fakeRows, error)
}

var (
	fakeSQLMu  sync.Mutex
	fakeSQLSeq atomic.Int64
	fakeSQLAll = map[string]*fakeSQL{}
)

func init() { sql.Register("fakesql", fakeDriver{}) }

// newFakeSQL is a pool on a fresh fake server; handlers added with on.
func newFakeSQL(t *testing.T) (*sql.DB, *fakeSQL) {
	t.Helper()
	name := fmt.Sprintf("f%d", fakeSQLSeq.Add(1))
	f := &fakeSQL{}
	fakeSQLMu.Lock()
	fakeSQLAll[name] = f
	fakeSQLMu.Unlock()
	db, err := sql.Open("fakesql", name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, f
}

// on answers every query that contains key (the first handler added wins).
func (f *fakeSQL) on(key string, fn func(args []driver.NamedValue) (fakeRows, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers = append(f.handlers, fakeHandler{key, fn})
}

// onRow answers key with one row.
func (f *fakeSQL) onRow(key string, cols []string, vals ...driver.Value) {
	f.on(key, func([]driver.NamedValue) (fakeRows, error) { return fakeRows{cols, [][]driver.Value{vals}}, nil })
}

func (f *fakeSQL) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

type fakeDriver struct{}

func (fakeDriver) Open(name string) (driver.Conn, error) {
	fakeSQLMu.Lock()
	f := fakeSQLAll[name]
	fakeSQLMu.Unlock()
	if f == nil {
		return nil, fmt.Errorf("no fake server %q", name)
	}
	return &fakeConn{f}, nil
}

type fakeConn struct{ f *fakeSQL }

func (c *fakeConn) Prepare(q string) (driver.Stmt, error) { return &fakeStmt{c.f, q}, nil }
func (c *fakeConn) Close() error                          { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)             { return nil, fmt.Errorf("no transactions") }

func (c *fakeConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.f.answer(q, args)
}

func (c *fakeConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if _, err := c.f.answer(q, args); err != nil {
		return nil, err
	}
	return driver.ResultNoRows, nil
}

func (f *fakeSQL) answer(q string, args []driver.NamedValue) (driver.Rows, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	var fn func([]driver.NamedValue) (fakeRows, error)
	for _, h := range f.handlers {
		if strings.Contains(q, h.key) {
			fn = h.fn
			break
		}
	}
	f.mu.Unlock()
	if fn == nil {
		return nil, fmt.Errorf("fake server: no answer for %q", q)
	}
	rows, err := fn(args)
	if err != nil {
		return nil, err
	}
	return &fakeRowsIter{rows: rows}, nil
}

type fakeStmt struct {
	f *fakeSQL
	q string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	return nil, fmt.Errorf("use ExecContext")
}
func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	return nil, fmt.Errorf("use QueryContext")
}

type fakeRowsIter struct {
	rows fakeRows
	i    int
}

func (r *fakeRowsIter) Columns() []string { return r.rows.cols }
func (r *fakeRowsIter) Close() error      { return nil }
func (r *fakeRowsIter) Next(dest []driver.Value) error {
	if r.i >= len(r.rows.rows) {
		return io.EOF
	}
	copy(dest, r.rows.rows[r.i])
	r.i++
	return nil
}
