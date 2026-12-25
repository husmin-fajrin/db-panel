package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// ---- a fake MySQL with a statement log, for rule S (spec 6.10) ----

// bfake is a scripted MySQL. Every connection has an id; the log holds one
// entry per connection opened ("connect cN") and per statement ("cN stmt").
type bfake struct {
	mu   sync.Mutex
	next int64
	log  []string
	proc map[int64]string // connection id -> COMMAND; absent: gone
	lost map[int64]bool   // connections on which every statement fails (a lost session)
	// polls counts the process list reads of each connection id and sleeps
	// those that answered Sleep.
	polls map[int64]int
	slept map[int64]bool
	// exec, when set, answers a statement (not SET SESSION, KILL): it may
	// block until ctx ends.
	exec func(ctx context.Context, f *bfake, id int64, q string) error
	// onKillQuery and onKill run (without the lock) when a KILL QUERY or KILL
	// of target reaches the server.
	onKillQuery func(f *bfake, target int64, n int)
	onKill      func(f *bfake, target int64)
	kills       map[int64]int
	// flags answers the settle read: name -> (runtime, persisted).
	flags map[string][2]string
	// rows answers any other query by prefix.
	rows map[string]func(args []driver.NamedValue) ([]string, [][]driver.Value, error)
}

func newBFake() *bfake {
	return &bfake{proc: map[int64]string{}, lost: map[int64]bool{}, polls: map[int64]int{}, slept: map[int64]bool{},
		kills: map[int64]int{}, flags: map[string][2]string{}, rows: map[string]func([]driver.NamedValue) ([]string, [][]driver.Value, error){}}
}

func (f *bfake) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *bfake) add(s string) {
	f.mu.Lock()
	f.log = append(f.log, s)
	f.mu.Unlock()
}

// of is the log of connection id, statements only.
func (f *bfake) of(id int64) []string {
	var out []string
	p := "c" + strconv.FormatInt(id, 10) + " "
	for _, l := range f.logged() {
		if s, ok := strings.CutPrefix(l, p); ok {
			out = append(out, s)
		}
	}
	return out
}

func (f *bfake) db(t *testing.T) *sql.DB {
	t.Helper()
	db := sql.OpenDB(bConnector{f})
	t.Cleanup(func() { db.Close() })
	return db
}

type bConnector struct{ f *bfake }

func (c bConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	c.f.next++
	id := c.f.next
	c.f.log = append(c.f.log, "connect c"+strconv.FormatInt(id, 10))
	c.f.mu.Unlock()
	return &bConn{f: c.f, id: id}, nil
}
func (c bConnector) Driver() driver.Driver { return nil }

type bConn struct {
	f  *bfake
	id int64
}

func (c *bConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c *bConn) Close() error                        { return nil }
func (c *bConn) Begin() (driver.Tx, error)           { return nil, errors.New("tx unsupported") }
func (c *bConn) Ping(context.Context) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.f.lost[c.id] {
		return driver.ErrBadConn
	}
	return nil
}

var reKill = regexp.MustCompile(`^KILL (QUERY )?(\d+)$`)

func (c *bConn) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	if f.lost[c.id] {
		f.mu.Unlock()
		return nil, driver.ErrBadConn
	}
	f.log = append(f.log, "c"+strconv.FormatInt(c.id, 10)+" "+q)
	f.mu.Unlock()
	if m := reKill.FindStringSubmatch(q); m != nil {
		target, _ := strconv.ParseInt(m[2], 10, 64)
		f.mu.Lock()
		f.kills[target]++
		n := f.kills[target]
		f.mu.Unlock()
		if m[1] != "" && f.onKillQuery != nil {
			f.onKillQuery(f, target, n)
		}
		if m[1] == "" && f.onKill != nil {
			f.onKill(f, target)
		}
		return driver.RowsAffected(0), nil
	}
	if strings.HasPrefix(q, "SET SESSION") || f.exec == nil {
		return driver.RowsAffected(0), nil
	}
	if err := f.exec(ctx, f, c.id, q); err != nil {
		return nil, err
	}
	return driver.RowsAffected(0), nil
}

func (c *bConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost[c.id] {
		return nil, driver.ErrBadConn
	}
	f.log = append(f.log, "c"+strconv.FormatInt(c.id, 10)+" "+q)
	switch {
	case q == mysql.OwnIDQuery:
		return &fakeRows{cols: []string{"id", "uuid", "boot"}, rows: [][]driver.Value{{c.id, "fake-uuid", int64(1000)}}}, nil
	case strings.HasPrefix(q, "SELECT COMMAND FROM information_schema.PROCESSLIST"):
		target := args[0].Value.(int64)
		f.polls[target]++
		cmd, ok := f.proc[target]
		if !ok {
			return &fakeRows{cols: []string{"c"}}, nil
		}
		if cmd == "Sleep" {
			f.slept[target] = true
		}
		return &fakeRows{cols: []string{"c"}, rows: [][]driver.Value{{[]byte(cmd)}}}, nil
	case strings.HasPrefix(q, "SELECT @@global."):
		name := strings.TrimPrefix(q, "SELECT @@global.")
		name, _, _ = strings.Cut(name, ",")
		v, ok := f.flags[name]
		if !ok {
			return nil, errors.New("fake: no flags for " + name)
		}
		rt, _ := strconv.ParseInt(v[0], 10, 64)
		return &fakeRows{cols: []string{"r", "p"}, rows: [][]driver.Value{{rt, []byte(v[1])}}}, nil
	}
	for prefix, fn := range f.rows {
		if strings.HasPrefix(q, prefix) {
			cols, rows, err := fn(args)
			if err != nil {
				return nil, err
			}
			return &fakeRows{cols: cols, rows: rows}, nil
		}
	}
	return nil, fmt.Errorf("fake: unexpected query %q", q)
}

// blockUntilCancelled is a statement queued on the server: it sits in the
// process list as Query until its client gives up, and until a KILL QUERY
// (after killsNeeded of them) turns it into Sleep.
func (f *bfake) blockStatement(started chan<- int64) func(ctx context.Context, f *bfake, id int64, q string) error {
	return func(ctx context.Context, f *bfake, id int64, q string) error {
		f.mu.Lock()
		f.proc[id] = "Query"
		f.mu.Unlock()
		if started != nil {
			started <- id
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

func (f *bfake) setProc(id int64, cmd string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cmd == "" {
		delete(f.proc, id)
		return
	}
	f.proc[id] = cmd
}

// boundedRig is a fake MySQL, a statement connection and an admin session
// opened before it.
type boundedRig struct {
	f     *bfake
	db    *sql.DB
	conn  *sql.Conn
	admin *mysql.AdminSession
	stmt  int64 // the statement connection's id
	adm   int64 // the admin connection's id
}

func newBoundedRig(t *testing.T, f *bfake) *boundedRig {
	t.Helper()
	db := f.db(t)
	ctx := context.Background()
	admin, err := mysql.OpenCLIAdminSession(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	r := &boundedRig{f: f, db: db, conn: conn, admin: admin}
	// Ids are handed out in the order of the connects: the admin first.
	r.adm, r.stmt = 1, 2
	return r
}

const bStmt = "SET PERSIST super_read_only = ON"

func fastKill(t *testing.T) {
	t.Helper()
	t.Cleanup(mysql.SetKillConfirm(5*time.Millisecond, 200*time.Millisecond))
}

func TestBoundedExecSetsLockWaitTimeoutFirst(t *testing.T) {
	for name, want := range map[string]struct {
		wait time.Duration
		n    string
	}{
		"relock":         {mysql.Waits()["relock"], "2"},
		"marker":         {mysql.Waits()["marker"], "10"},
		"lockWrites":     {mysql.Waits()["lockWrites"], "10"},
		"openWrites":     {mysql.Waits()["openWrites"], "10"},
		"holdCandidate":  {mysql.Waits()["holdCandidate"], "20"},
		"putBack":        {mysql.Waits()["putBack"], "5"},
		"markerLifted":   {mysql.Waits()["markerLifted"], "2"},
		"lift":           {mysql.Waits()["lift"], "10"},
		"fraction rises": {1500 * time.Millisecond, "2"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newBoundedRig(t, newBFake())
			if err := mysql.BoundedExec(context.Background(), r.conn, r.admin, bStmt, want.wait, nil); err != nil {
				t.Fatal(err)
			}
			got := r.f.of(r.stmt)
			wantLog := []string{"SET SESSION lock_wait_timeout = " + want.n, mysql.OwnIDQuery, bStmt}
			if !slices.Equal(got, wantLog) {
				t.Errorf("statement connection log = %q, want %q", got, wantLog)
			}
		})
	}
	// The constants are the spec's.
	for k, v := range map[string]time.Duration{"marker": 10, "markerLifted": 2, "lift": 10, "putBack": 5, "relock": 2,
		"lockWrites": 10, "holdCandidate": 20, "openWrites": 10, "clientMargin": 5} {
		if got := mysql.Waits()[k]; got != v*time.Second {
			t.Errorf("wait %s = %v, want %v s", k, got, v)
		}
	}
	if every, forD := mysql.KillConfirmDefaults(); every != time.Second || forD != 15*time.Second {
		t.Errorf("kill confirm = every %v for %v, want 1s and 15s", every, forD)
	}
}

func TestBoundedExecClientContextLongerThanWait(t *testing.T) {
	for _, wait := range []time.Duration{2 * time.Second, 10 * time.Second, 20 * time.Second} {
		f := newBFake()
		var left time.Duration
		f.exec = func(ctx context.Context, _ *bfake, _ int64, _ string) error {
			dl, ok := ctx.Deadline()
			if !ok {
				t.Error("the statement's context has no deadline")
			}
			left = time.Until(dl)
			return nil
		}
		r := newBoundedRig(t, f)
		if err := mysql.BoundedExec(context.Background(), r.conn, r.admin, bStmt, wait, nil); err != nil {
			t.Fatal(err)
		}
		if want := wait + 5*time.Second; left > want || left < want-time.Second {
			t.Errorf("wait %v: client context has %v left, want about %v (wait + 5 s)", wait, left, want)
		}
	}
}

// givenUp runs boundedExec on a statement that sits queued on the server
// until its client gives up: the parent context is cancelled once it is
// queued, as an agent that stops or a CLI that is interrupted does.
func givenUp(t *testing.T, r *boundedRig, settle func(context.Context) (bool, error)) (err error, returnedAfterSleep bool) {
	t.Helper()
	started := make(chan int64, 1)
	r.f.exec = r.f.blockStatement(started)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- mysql.BoundedExec(ctx, r.conn, r.admin, bStmt, 2*time.Second, settle) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the statement was never sent")
	}
	cancel()
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("boundedExec did not return")
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return err, r.f.slept[r.stmt]
}

func TestBoundedExecKillQueryThenConfirm(t *testing.T) {
	fastKill(t)
	f := newBFake()
	// The thread stays Query for the first two KILL QUERY and is Sleep after.
	f.onKillQuery = func(f *bfake, target int64, n int) {
		if n >= 3 {
			f.setProc(target, "Sleep")
		}
	}
	r := newBoundedRig(t, f)
	err, afterSleep := givenUp(t, r, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation the client gave up on", err)
	}
	if !afterSleep {
		t.Error("returned before the process list showed the thread idle")
	}
	killsOnAdmin := 0
	for _, l := range r.f.of(r.adm) {
		if l == "KILL QUERY "+strconv.FormatInt(r.stmt, 10) {
			killsOnAdmin++
		}
		if l == "KILL "+strconv.FormatInt(r.stmt, 10) {
			t.Error("KILL of the connection sent though KILL QUERY was confirmed")
		}
	}
	if killsOnAdmin != 3 {
		t.Errorf("KILL QUERY on the admin session = %d, want 3 (confirmed on the third read)", killsOnAdmin)
	}
	for _, l := range r.f.of(r.stmt) {
		if strings.HasPrefix(l, "KILL") {
			t.Errorf("the statement's own connection sent %q", l)
		}
	}
}

func TestBoundedExecKillAfter15s(t *testing.T) {
	// 15 s is shortened by the seam: the thread never leaves Query for
	// KILL QUERY, so the connection itself is killed once killConfirmFor ran
	// out, and its absence is confirmed.
	t.Cleanup(mysql.SetKillConfirm(5*time.Millisecond, 100*time.Millisecond))
	f := newBFake()
	f.onKill = func(f *bfake, target int64) { f.setProc(target, "") }
	r := newBoundedRig(t, f)
	start := time.Now()
	err, _ := givenUp(t, r, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Errorf("returned after %v, before killConfirmFor", time.Since(start))
	}
	log := r.f.of(r.adm)
	plain := slices.Index(log, "KILL "+strconv.FormatInt(r.stmt, 10))
	if plain < 0 {
		t.Fatalf("KILL of the connection never sent: %q", log)
	}
	if n := slices.IndexFunc(log[plain:], func(s string) bool { return strings.HasPrefix(s, "KILL QUERY") }); n >= 0 {
		t.Errorf("KILL QUERY after the KILL: %q", log[plain:])
	}
	if before := log[:plain]; len(before) < 10 {
		t.Errorf("only %d admin statements before the KILL; KILL QUERY should repeat until killConfirmFor: %q", len(before), before)
	}
}

func TestBoundedExecUnconfirmedLogsS3(t *testing.T) {
	fastKill(t)
	var lines []string
	t.Cleanup(mysql.SetBoundedLog(func(msg string, args ...any) { lines = append(lines, msg) }))
	f := newBFake()
	r := newBoundedRig(t, f)
	f.mu.Lock()
	f.lost[r.adm] = true // the admin session was lost
	f.mu.Unlock()
	err, _ := givenUp(t, r, nil)
	if !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Errorf("error = %q, want the failure as it was (%q)", err, context.Canceled)
	}
	if len(lines) != 1 {
		t.Errorf("log lines = %q, want exactly one", lines)
	}
}

func TestBoundedExecSettleCountsLanded(t *testing.T) {
	fastKill(t)
	for _, c := range []struct {
		name    string
		done    bool
		serr    error
		wantErr bool
	}{
		{"landed just before the KILL", true, nil, false},
		{"did not land", false, nil, true},
		{"re-read failed", false, errors.New("baca gagal"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newBFake()
			f.onKillQuery = func(f *bfake, target int64, _ int) { f.setProc(target, "Sleep") }
			r := newBoundedRig(t, f)
			settled := false
			err, _ := givenUp(t, r, func(context.Context) (bool, error) { settled = true; return c.done, c.serr })
			if !settled {
				t.Error("settle never ran")
			}
			if (err != nil) != c.wantErr {
				t.Errorf("error = %v, want error %v", err, c.wantErr)
			}
			if c.serr != nil && (err == nil || !strings.Contains(err.Error(), c.serr.Error())) {
				t.Errorf("error = %v, want it to carry the failed re-read (%v)", err, c.serr)
			}
			if c.serr != nil && errors.Is(err, c.serr) {
				t.Errorf("the failed re-read is in the error chain; it must not make the outcome look known")
			}
		})
	}
	t.Run("an answer of the server never runs settle", func(t *testing.T) {
		f := newBFake()
		f.exec = func(context.Context, *bfake, int64, string) error {
			return &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		}
		r := newBoundedRig(t, f)
		err := mysql.BoundedExec(context.Background(), r.conn, r.admin, bStmt, 2*time.Second,
			func(context.Context) (bool, error) {
				t.Error("settle ran after an answer of the server")
				return true, nil
			})
		var me *gomysql.MySQLError
		if !errors.As(err, &me) || me.Number != 1205 {
			t.Errorf("error = %v, want errno 1205", err)
		}
		for _, l := range r.f.of(r.adm) {
			t.Errorf("admin session used after an answer: %q", l)
		}
	})
}

func TestBoundedExecAdminOpenedBefore(t *testing.T) {
	fastKill(t)
	f := newBFake()
	f.onKillQuery = func(f *bfake, target int64, _ int) { f.setProc(target, "Sleep") }
	r := newBoundedRig(t, f)
	givenUp(t, r, nil)
	log := f.logged()
	connectAdmin := slices.Index(log, "connect c"+strconv.FormatInt(r.adm, 10))
	firstStmt := slices.Index(log, "c"+strconv.FormatInt(r.stmt, 10)+" "+bStmt)
	if connectAdmin < 0 || firstStmt < 0 || connectAdmin > firstStmt {
		t.Errorf("admin connect at %d, statement at %d: the admin session must exist before the statement: %q", connectAdmin, firstStmt, log)
	}

	// The agent's: LockWrites through the Driver's guard session opens it first.
	g := newBFake()
	g.exec = func(ctx context.Context, _ *bfake, _ int64, q string) error { return nil }
	h := &bHost{db: g.db(t)}
	d := &mysql.Driver{Host: h}
	ctx := context.Background()
	if _, err := d.LockWritesOn(ctx, h.db, mysql.Waits()["lockWrites"]); err != nil {
		t.Fatal(err)
	}
	gl := g.logged()
	first := slices.IndexFunc(gl, func(s string) bool { return strings.HasSuffix(s, " SET PERSIST super_read_only = ON") })
	adminConn := slices.IndexFunc(gl, func(s string) bool { return strings.HasPrefix(s, "connect ") })
	if first < 0 || adminConn < 0 || adminConn > first {
		t.Errorf("agent path: the guard's admin session must be connected before the first statement: %q", gl)
	}
	// And reused, not opened again, by the next call; reopened when lost.
	a1, err := d.KillSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := d.KillSession(ctx)
	if a1 != a2 {
		t.Error("the guard's admin session was not reused")
	}
	connects := func() int {
		n := 0
		for _, l := range g.logged() {
			if strings.HasPrefix(l, "connect ") {
				n++
			}
		}
		return n
	}
	before := connects()
	g.mu.Lock()
	for id := int64(1); id <= g.next; id++ {
		g.lost[id] = true
	}
	g.mu.Unlock()
	a3, err := d.KillSession(ctx)
	if err != nil {
		t.Fatalf("lost admin session not reopened: %v", err)
	}
	if connects() <= before {
		t.Error("the lost admin session was not replaced by a new connection")
	}
	if err := a3.Exec(ctx, "KILL QUERY 1"); err != nil {
		t.Errorf("the reopened admin session does not work: %v", err)
	}
}

// bHost is a Host whose Open gives a fake MySQL; nothing else is used.
type bHost struct {
	mysql.Host
	db *sql.DB
}

func (h *bHost) Open(context.Context) (*sql.DB, error) { return h.db, nil }

// ---- every site of the Files table ----

func TestBoundedSitesUseBoundedExec(t *testing.T) {
	ctx := context.Background()
	wantSession := func(t *testing.T, f *bfake, secs string, stmts ...string) {
		t.Helper()
		// Lines keep their connection prefix ("c1 ..."): the SET SESSION must
		// stand on the statement's own connection. That every queueable
		// statement of the agent goes through a helper is the source scan's
		// job (TestBoundedSitesUseBoundedExec's static half), and the
		// completeness over raw statements is Task 3c's test.
		var lines []string
		for _, l := range f.logged() {
			if strings.HasPrefix(l, "c") {
				lines = append(lines, l)
			}
		}
		for _, stmt := range stmts {
			i := -1
			conn := ""
			for k, l := range lines {
				if c, s2, _ := strings.Cut(l, " "); s2 == stmt {
					i, conn = k, c
					break
				}
			}
			if i < 1 {
				t.Errorf("%q not sent (or first): %q", stmt, lines)
				continue
			}
			j := slices.Index(lines[:i], conn+" SET SESSION lock_wait_timeout = "+secs)
			if j < 0 {
				t.Errorf("%q has no SET SESSION lock_wait_timeout = %s before it: %q", stmt, secs, lines[:i])
			}
		}
	}

	t.Run("CLI lock-master: LockWrites 10 s", func(t *testing.T) {
		f := newBFake()
		if locked, err := mysql.CLILockWrites(ctx, f.db(t)); !locked || err != nil {
			t.Fatal(locked, err)
		}
		wantSession(t, f, "10", "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	})
	t.Run("CLI unlock-master without a sign: OpenWrites 10 s", func(t *testing.T) {
		f := newBFake()
		if err := mysql.CLIOpenWrites(ctx, f.db(t)); err != nil {
			t.Fatal(err)
		}
		wantSession(t, f, "10", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	})
	t.Run("LockWrites in ensureLocked 2 s, in takeLock 10 s", func(t *testing.T) {
		for wait, secs := range map[string]string{"relock": "2", "lockWrites": "10"} {
			f := newBFake()
			h := &bHost{db: f.db(t)}
			d := &mysql.Driver{Host: h}
			if locked, err := d.LockWritesOn(ctx, h.db, mysql.Waits()[wait]); !locked || err != nil {
				t.Fatal(locked, err)
			}
			wantSession(t, f, secs, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
		}
	})
	t.Run("setReadOnly{on}: both statements 10 s, read_only first", func(t *testing.T) {
		f := newBFake()
		if _, err := mysql.SetReadOnlyWith(ctx, &bHost{db: f.db(t)}, true, false, nil, nil); err != nil {
			t.Fatal(err)
		}
		wantSession(t, f, "10", "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		var stmts []string
		for _, l := range f.logged() {
			if _, s, ok := strings.Cut(l, " SET PERSIST "); ok {
				stmts = append(stmts, s)
			}
		}
		if !slices.Equal(stmts, []string{"read_only = ON", "super_read_only = ON"}) {
			t.Errorf("order = %q, want read_only first as before", stmts)
		}
	})
	t.Run("setReadOnly{off} on the beforeOpen connection: OpenWrites 10 s", func(t *testing.T) {
		f := newBFake()
		before := false
		if _, err := mysql.SetReadOnlyWith(ctx, &bHost{db: f.db(t)}, false, false, nil,
			func(context.Context, *sql.Conn) error { before = true; return nil }); err != nil {
			t.Fatal(err)
		}
		if !before {
			t.Error("beforeOpen did not run")
		}
		wantSession(t, f, "10", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	})
	t.Run("setReadOnly{off}: OpenWrites 10 s", func(t *testing.T) {
		f := newBFake()
		if _, err := mysql.SetReadOnlyWith(ctx, &bHost{db: f.db(t)}, false, false, nil, nil); err != nil {
			t.Fatal(err)
		}
		wantSession(t, f, "10", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	})
	t.Run("marker GRANT and REVOKE without a lift: 10 s", func(t *testing.T) {
		name := mysql.LockMarkerName(testUUID, testNonce, 5)
		old := mysql.LockMarkerName(testUUID, "1111111111111111", 5)
		m := newFakeMy(false, "%")
		m.grants["%"] = append(m.grants["%"], "GRANT SELECT ON `"+old+"`.* TO `dbpanel_repl`@`%`")
		if err := mysql.MarkPromote(ctx, fakeDB(t, m), mysql.NewLiftGate(lockPath(t)), name, (&liftLog{}).logf); err != nil {
			t.Fatal(err)
		}
		log := m.log()
		for _, prefix := range []string{"GRANT SELECT ON ", "REVOKE ALL PRIVILEGES ON "} {
			i := m.index(prefix, 0)
			if i < 0 {
				t.Fatalf("%s never sent: %q", prefix, log)
			}
			if j := slices.Index(log[:i], "SET SESSION lock_wait_timeout = 10"); j < 0 {
				t.Errorf("%s has no SET SESSION lock_wait_timeout = 10 before it: %q", prefix, log[:i])
			}
		}
	})
	t.Run("the source: every site passes the wait the spec gives it", func(t *testing.T) {
		checkSiteWaits(t)
	})
}

// siteWait is where a LockWrites, OpenWrites, boundedExec or lockWritesOn
// call may stand and the wait it must pass.
var siteWaits = map[string]string{
	"promote_lock.go:takeLock":                "waitLockWrites",
	"promote_lock.go:ensureLocked":            "waitRelock",
	"configure.go:setReadOnlyWith":            "waitOpenWrites waitLockWrites",
	"hold_command.go:holdCandidate":           "holdLockWait",
	"promote_unlock_sign.go:openMasterWrites": "waitOpenWrites",
	"promote_unlock_sign.go:openByOrder":      "waitOpenWrites",
	// P424's path locks the master again with the guard's own bound (spec 6.4).
	"promote_unlock_sign.go:relockAfterOpenDoneFailed": "waitRelock",
	"cli_unlock_sign.go:OpenWrites":                    "waitOpenWrites",
	"promote_open.go:openExec":                         "waitOpenWrites",
	"promote_marker.go:markPromoteOpt":                 "waitMarker waitMarkerLifted",
	"promote_marker.go:deleteOrphanRows":               "wait",
	"lifted.go:writeMarker":                            "wait",
	"replica_account.go:accountExec":                   "accountWait",
	"bounded.go:boundedDBExec":                         "wait",
	"users.go:sweepDumpUsers":                          "sweepLockWait",
	"clone.go:cloneFrom":                               "waitSetting",
	"dump.go:dumpFrom":                                 "waitSetting",
	"configure.go:configure":                           "waitSetting",
	"replica_start.go:replicaStartDB":                  "waitSetting",
	"lifted.go:beginEnv":                               "liftWait",
	"lifted.go:putBackSend":                            "waitPutBackV",
	"bounded.go:relockWritesOn":                        "wait",
	"bounded.go:relockS5":                              "wait",
	"quarantine.go:guardQuarantined":                   "guardLockWaitTimeout",
	"quarantine.go:quarantineExec":                     "quarantineWait",
	"bounded.go:CLILockWrites":                         "waitLockWrites",
	"bounded.go:CLIOpenWrites":                         "waitOpenWrites",
	"bounded.go:lockWritesOn":                          "wait",
	"load_rule.go:lockBeforeLoad":                      "waitLockWrites",
	// R223 (spec 5.2a): the server locks itself, 10 s through LockWrites and boundedExecOn.
	"load_rule.go:lockCore": "waitLockWrites",
	// R225 (spec 5.2b): a former replica stores ON/ON before a restart, same bounded statement.
	"release_rule.go:relockAfterRestart":     "waitLockWrites",
	"bounded.go:boundedExec":                 "wait",
	"readonly.go:openFlags":                  "wait", // OpenWrites' two statements
	"readonly.go:LockWrites":                 "wait",
	"../../cli.go:mainLockMaster":            "CLILockWrites",
	"../../cli.go:mainUnlockMaster":          "CLIOpenWrites",
	"../../cli_unlock_claimed.go:OpenWrites": "CLIOpenWrites",
	"../../cli_unlock_claimed.go:LockWrites": "CLILockWrites",
	// the opening itself goes through the session's methods of those names
	"../../cli_unlock_claimed.go:openMaster": "ctx",
	// 5b-3d (spec 6.4 CLI): the opening on the connection that holds the claim.
	"cli_claim.go:OpenWrites": "waitOpenWrites",
	// Ruling R284: Rule A-boot's lock (the guard's leftover round, the
	// observation round; root's CLI through CLILockWrites, which passes
	// waitLockWrites itself) and Rule K's lock, all 10 s.
	"promote_leftover_marker.go:writeNobodyForLeftover": "waitLockWrites",
	"promote_leftover_note.go:nobodyForLeftover":        "ctx",
	"promote_armed.go:observeArmed":                     "waitLockWrites",
	"promote_armed.go:ruleK":                            "waitLockWrites",
	// Ruling R285 m-c: Rule A-boot's lock in the conversion of an opening or
	// lock path (the driver's lockWritesOn; root's CLI through CLILockWrites,
	// which passes waitLockWrites itself), 10 s.
	"promote_armed.go:armedConvFor": "waitLockWrites",
	"promote_armed.go:convertArmed": "ctx",
}

// checkSiteWaits parses the agent's non-test sources: every call of
// LockWrites, OpenWrites, boundedExec, boundedExecOn, lockWritesOn or the
// CLI wrappers stands in a function of siteWaits and names its wait; a call
// elsewhere is a statement sent outside rule S.
func checkSiteWaits(t *testing.T) {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	cli, _ := filepath.Glob("../../cli.go")
	files = append(files, cli...)
	cliOpen, _ := filepath.Glob("../../cli_unlock_claimed.go")
	files = append(files, cliOpen...)
	fset := token.NewFileSet()
	names := map[string]bool{"LockWrites": true, "OpenWrites": true, "boundedExec": true, "boundedExecOn": true,
		"lockWritesOn": true, "CLILockWrites": true, "CLIOpenWrites": true,
		"relockWritesOn": true, "relockS5": true, "writeMarker": true, "boundedDBExec": true}
	seen := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range af.Decls {
			var name string
			var body ast.Node
			switch dd := decl.(type) {
			case *ast.FuncDecl:
				if dd.Body == nil {
					continue
				}
				name, body = dd.Name.Name, dd.Body
			case *ast.GenDecl:
				if dd.Tok != token.VAR || len(dd.Specs) != 1 {
					continue
				}
				vs := dd.Specs[0].(*ast.ValueSpec)
				name, body = vs.Names[0].Name, decl
			default:
				continue
			}
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var fn string
				switch f := call.Fun.(type) {
				case *ast.Ident:
					fn = f.Name
				case *ast.SelectorExpr:
					fn = f.Sel.Name
				}
				if !names[fn] {
					return true
				}
				key := file + ":" + name
				allowed, ok := siteWaits[key]
				if !ok {
					t.Errorf("%s calls %s, which is not a known site of rule S", key, fn)
					return true
				}
				seen[key] = true
				var src strings.Builder
				for _, a := range call.Args {
					src.WriteString(types(a, fset) + " ")
				}
				text := src.String()
				if strings.HasSuffix(file, "cli.go") || strings.HasSuffix(file, "cli_unlock_claimed.go") {
					return true
				}
				ok = false
				for _, w := range strings.Fields(allowed) {
					if strings.Contains(text, w) {
						ok = true
					}
				}
				if !ok {
					t.Errorf("%s: %s(%s) does not pass %q", key, fn, strings.TrimSpace(text), allowed)
				}
				return true
			})
		}
	}
	for _, key := range []string{"promote_lock.go:takeLock", "promote_lock.go:ensureLocked", "configure.go:setReadOnlyWith",
		"hold_command.go:holdCandidate", "promote_unlock_sign.go:openMasterWrites", "promote_unlock_sign.go:openByOrder", "promote_unlock_sign.go:relockAfterOpenDoneFailed",
		"cli_unlock_sign.go:OpenWrites", "promote_open.go:openExec", "promote_marker.go:markPromoteOpt", "promote_marker.go:deleteOrphanRows", "quarantine.go:quarantineExec", "../../cli.go:mainLockMaster", "../../cli.go:mainUnlockMaster",
		"../../cli_unlock_claimed.go:OpenWrites", "cli_claim.go:OpenWrites"} {
		if !seen[key] {
			t.Errorf("site %s is gone or no longer calls the helper", key)
		}
	}
}

// types renders an expression as source text.
func types(e ast.Expr, fset *token.FileSet) string {
	var b strings.Builder
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			b.WriteString(id.Name + " ")
		}
		return true
	})
	return b.String()
}

// ---- promoteMu and the flock are held until the statement is confirmed ----

func TestFlockAndPromoteMuHeldUntilConfirmed(t *testing.T) {
	// A re-lock whose client gives up (the 2 s bound plus margin is cut to
	// nothing by a cancelled context) and whose thread stays on the server
	// for several confirmation rounds. ensureLocked must neither return, nor
	// release promoteMu (the guard's caller), nor the lock file's flock
	// (ClearLock waits for it) until the thread is confirmed stopped.
	t.Cleanup(mysql.SetKillConfirm(20*time.Millisecond, 5*time.Second))
	f := newBFake()
	dir := t.TempDir()
	h := &bHost{db: f.db(t)}
	d := &mysql.Driver{PinDir: dir, Host: h}
	d.Register(commands.NewRegistry())
	if err := d.Pins().WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	started := make(chan int64, 1)
	f.exec = f.blockStatement(started)
	var stoppedAt time.Time
	var kills int
	release := make(chan struct{})
	f.onKillQuery = func(f *bfake, target int64, n int) {
		kills = n
		if n == 5 {
			close(release)
			stoppedAt = time.Now()
			f.setProc(target, "Sleep")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	var returned time.Time
	go func() {
		_, err := d.EnsureLockedUnderMu(ctx, h.db) // as GuardTick runs it: promoteMu held across the call
		returned = time.Now()
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the lock statement was never sent")
	}
	cleared := make(chan time.Time, 1)
	go func() {
		other := mustPins(t, dir)
		other.ClearLock() // waits for the flock ensureLocked holds
		cleared <- time.Now()
	}()
	cancel()
	// While the kill loop has not confirmed, nothing is released.
	select {
	case <-cleared:
		t.Fatal("the lock file's flock was released before the statement was confirmed stopped")
	case <-done:
		t.Fatal("ensureLocked returned before the statement was confirmed stopped")
	case <-time.After(60 * time.Millisecond):
	}
	if d.TryLockPromoteMu() {
		t.Error("promoteMu was free while the statement was unconfirmed")
	}
	<-release
	err := <-done
	if err == nil {
		t.Error("ensureLocked = nil, want the failure of the statement that was killed")
	}
	if returned.Before(stoppedAt) {
		t.Errorf("returned %v before the thread was confirmed at %v", returned, stoppedAt)
	}
	if !d.TryLockPromoteMu() {
		t.Error("promoteMu is still held after ensureLocked returned")
	}
	select {
	case at := <-cleared:
		if at.Before(stoppedAt) {
			t.Errorf("flock released at %v, before confirmation at %v", at, stoppedAt)
		}
	case <-time.After(5 * time.Second):
		t.Error("the flock was never released after ensureLocked returned")
	}
	if kills != 5 {
		t.Errorf("KILL QUERY sent %d times, want 5 (one per confirmation round)", kills)
	}
}

// ---- the backup lock reader ----

func TestBackupLockHolderReadsPerformanceSchema(t *testing.T) {
	ctx := context.Background()
	t.Run("a holder: id and user@host", func(t *testing.T) {
		f := newBFake()
		f.rows["SELECT t.PROCESSLIST_ID"] = func([]driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"id"}, [][]driver.Value{{int64(42)}}, nil
		}
		f.rows["SELECT USER, HOST FROM information_schema.PROCESSLIST"] = func(a []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if got := a[0].Value; got != int64(42) {
				return nil, nil, fmt.Errorf("asked for connection %v", got)
			}
			return []string{"USER", "HOST"}, [][]driver.Value{{[]byte("dbpanel_repl"), []byte("10.0.0.7:51234")}}, nil
		}
		id, account, ok, err := mysql.BackupLockHolder(ctx, f.db(t))
		if err != nil || !ok || id != 42 || account != "dbpanel_repl@10.0.0.7" {
			t.Errorf("= %d, %q, %v, %v; want 42, dbpanel_repl@10.0.0.7, true, nil", id, account, ok, err)
		}
		qs := strings.Join(f.logged(), "\n")
		for _, part := range []string{"performance_schema.metadata_locks", "OBJECT_TYPE = 'BACKUP LOCK'", "LOCK_STATUS = 'GRANTED'", "PROCESSLIST_ID",
			// A DDL takes the backup lock in IX: it is not a holder (as in
			// the put-back's blocker query).
			"LOCK_TYPE <> 'INTENTION_EXCLUSIVE'"} {
			if !strings.Contains(qs, part) {
				t.Errorf("the query does not mention %q:\n%s", part, qs)
			}
		}
	})
	t.Run("no holder: ok is false", func(t *testing.T) {
		f := newBFake()
		f.rows["SELECT t.PROCESSLIST_ID"] = func([]driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"id"}, nil, nil
		}
		if id, account, ok, err := mysql.BackupLockHolder(ctx, f.db(t)); err != nil || ok || id != 0 || account != "" {
			t.Errorf("= %d, %q, %v, %v; want none", id, account, ok, err)
		}
	})
	t.Run("not readable: an error, never none", func(t *testing.T) {
		f := newBFake()
		f.rows["SELECT t.PROCESSLIST_ID"] = func([]driver.NamedValue) ([]string, [][]driver.Value, error) {
			return nil, nil, &gomysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		}
		if _, _, ok, err := mysql.BackupLockHolder(ctx, f.db(t)); err == nil || ok {
			t.Errorf("ok = %v, err = %v; want an error", ok, err)
		}
	})
	t.Run("holder found, account not readable: the holder is still reported", func(t *testing.T) {
		f := newBFake()
		f.rows["SELECT t.PROCESSLIST_ID"] = func([]driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"id"}, [][]driver.Value{{int64(7)}}, nil
		}
		id, _, ok, err := mysql.BackupLockHolder(ctx, f.db(t))
		if !ok || id != 7 || err == nil {
			t.Errorf("= %d, %v, %v; want the id, ok and the account's error", id, ok, err)
		}
	})
	t.Run("holderAccount strips the port", func(t *testing.T) {
		f := newBFake()
		f.rows["SELECT USER, HOST FROM information_schema.PROCESSLIST"] = func([]driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"USER", "HOST"}, [][]driver.Value{{[]byte("root"), []byte("localhost")}}, nil
		}
		if got, err := mysql.HolderAccount(ctx, f.db(t), 9); err != nil || got != "root@localhost" {
			t.Errorf("= %q, %v", got, err)
		}
	})
}

// TestBoundedExecWithoutAdminSession: with no admin session (S3) a statement
// whose client gave up is reported as failed with one log line, nothing is
// killed, and a re-read that says "done" is not enough to report success
// while the thread is unconfirmed (it fails too).
func TestBoundedExecWithoutAdminSession(t *testing.T) {
	fastKill(t)
	for _, c := range []struct {
		name   string
		settle func(context.Context) (bool, error)
	}{
		{"no settle", nil},
		{"settle reads done", func(context.Context) (bool, error) { return true, nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var lines []string
			t.Cleanup(mysql.SetBoundedLog(func(msg string, args ...any) { lines = append(lines, msg) }))
			f := newBFake()
			r := newBoundedRig(t, f)
			started := make(chan int64, 1)
			f.exec = f.blockStatement(started)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- mysql.BoundedExec(ctx, r.conn, nil, bStmt, 2*time.Second, c.settle) }()
			<-started
			cancel()
			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("boundedExec did not return")
			}
			if err == nil || !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want the failure as it was", err)
			}
			if len(lines) != 1 {
				t.Errorf("log lines = %q, want exactly one", lines)
			}
			for _, l := range f.logged() {
				if strings.Contains(l, "KILL") {
					t.Errorf("a KILL was sent without an admin session: %q", l)
				}
			}
		})
	}
}

// TestLeaveLockQueuedCannotOpenItsSession (point 3c): when the left-queued
// statement's session cannot be opened, nothing is left (false, logged),
// and the slot is free again: the next request that ends tries anew.
func TestLeaveLockQueuedCannotOpenItsSession(t *testing.T) {
	f := newBFake()
	d := &mysql.Driver{Host: &bHost{db: f.db(t)}}
	opened := 0
	defer mysql.SetLeaveOpen(func(context.Context, mysql.Host) (*sql.DB, error) {
		opened++
		return nil, errors.New("no session (test)")
	})()
	for i := range 2 {
		if d.LeaveLockQueued("SET PERSIST read_only = ON") {
			t.Fatalf("try %d: left queued with no session", i+1)
		}
	}
	if opened != 2 {
		t.Errorf("opened %d times, want 2: the slot is not freed after a failed open", opened)
	}
	if strings.Contains(strings.Join(f.logged(), "\n"), "SET PERSIST") {
		t.Errorf("a statement was sent: %q", f.logged())
	}
}
