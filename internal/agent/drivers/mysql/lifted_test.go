package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
)

// ---- a scripted MySQL for liftedWrite (spec 6.10 steps 1-8) ----

// liftFakeSecond is what one second of lock_wait_timeout lasts in the fake.
const liftFakeSecond = 40 * time.Millisecond

// fakeSess is a session the lock tables show.
type fakeSess struct {
	id                     uint64
	typ, name, user, host  string
	command, state, info   string
	writer                 bool // GLOBAL IX
	holdsBackup            bool
	waitsBackup            bool
	blocks                 bool // keeps a put-back waiting while it stands
	killable               bool // KILL QUERY ends it (false: it rolls back, stays)
	retakeAfterKill        int  // a backup holder that takes the lock again this often
	killedQuery, killedCon int
}

// fakeRun is the fake server's run (server_uuid, start second).
var fakeRun = serverRun{uuid: "fake-uuid", boot: 1000}

// liftFake is the server.
type liftFake struct {
	mu        sync.Mutex
	ro, sro   bool
	nextID    uint64
	sessions  map[uint64]*fakeSess
	log       []string // "cN: statement"
	at        []time.Time
	pfsErr    error // the lock tables cannot be read
	offFails  error // SET GLOBAL super_read_only = OFF fails
	putBackOK bool  // the put-back lands whatever blocks (none blocking)

	// parkAfter: once this many put-back statements were sent, the next
	// one waits on park (up to liftFakeParkMax) before it is recorded or
	// answered. A test that counts the rounds a caller waited through uses
	// it to hold the background rounds still while it counts.
	parkAfter int
	// waiting are the connections whose put-back waits; a KILL QUERY of one
	// marks it ended (true).
	waiting map[uint64]bool
	park    chan struct{}
	onSent  int
}

// liftFakeParkMax is the longest a parked statement waits.
const liftFakeParkMax = 10 * time.Second

func newLiftFake(ro, sro bool) *liftFake {
	return &liftFake{ro: ro, sro: sro, nextID: 10, sessions: map[uint64]*fakeSess{}, waiting: map[uint64]bool{}}
}

func (f *liftFake) add(s *fakeSess) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[s.id] = s
}

func (f *liftFake) record(id uint64, q string) {
	f.log = append(f.log, "c"+strconv.FormatUint(id, 10)+": "+q)
	f.at = append(f.at, time.Now())
}

func (f *liftFake) stmts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// first is the index of the first statement containing sub, -1 if none.
func (f *liftFake) first(sub string) int {
	for i, s := range f.stmts() {
		if strings.Contains(s, sub) {
			return i
		}
	}
	return -1
}

func (f *liftFake) count(sub string) int {
	n := 0
	for _, s := range f.stmts() {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

type liftFakeConnector struct{ f *liftFake }

func (c liftFakeConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.nextID++
	return &liftFakeConn{f: c.f, id: c.f.nextID, lwt: 31536000}, nil
}
func (c liftFakeConnector) Driver() driver.Driver { return nil }

type liftFakeConn struct {
	f   *liftFake
	id  uint64
	lwt int
}

func (c *liftFakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no prepare") }
func (c *liftFakeConn) Close() error                        { return nil }
func (c *liftFakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("no tx") }

var reLWT = regexp.MustCompile(`^SET SESSION lock_wait_timeout = (\d+)$`)
var reKill = regexp.MustCompile(`^KILL (QUERY )?(\d+)$`)

func (c *liftFakeConn) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	if q == "SET GLOBAL super_read_only = ON" {
		if f.park != nil && f.onSent >= f.parkAfter {
			park := f.park
			f.mu.Unlock()
			select {
			case <-park:
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(liftFakeParkMax):
			}
			f.mu.Lock()
		}
		f.onSent++
	}
	f.record(c.id, q)
	switch {
	case reLWT.MatchString(q):
		c.lwt, _ = strconv.Atoi(reLWT.FindStringSubmatch(q)[1])
	case q == "SET GLOBAL super_read_only = OFF":
		if f.offFails != nil {
			f.mu.Unlock()
			return nil, f.offFails
		}
		f.sro = false
	case q == openSuperStmt:
		f.sro = false
	case q == openROStmt:
		f.ro, f.sro = false, false
	case q == "SET GLOBAL super_read_only = ON":
		deadline := time.Now().Add(time.Duration(c.lwt) * liftFakeSecond)
		f.waiting[c.id] = false
		defer func() { f.mu.Lock(); delete(f.waiting, c.id); f.mu.Unlock() }()
		for !f.putBackOK && f.blocked() {
			if f.waiting[c.id] {
				f.mu.Unlock()
				return nil, &gomysql.MySQLError{Number: 1317, Message: "Query execution was interrupted"}
			}
			if time.Now().After(deadline) {
				f.mu.Unlock()
				return nil, &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
			}
			f.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
			f.mu.Lock()
		}
		f.sro, f.ro = true, true
	case reKill.MatchString(q):
		m := reKill.FindStringSubmatch(q)
		id, _ := strconv.ParseUint(m[2], 10, 64)
		s := f.sessions[id]
		if _, ok := f.waiting[id]; ok {
			f.waiting[id] = true
			break
		}
		if s == nil {
			f.mu.Unlock()
			return nil, &gomysql.MySQLError{Number: 1094, Message: "Unknown thread id"}
		}
		if m[1] != "" {
			s.killedQuery++
			if s.killable {
				delete(f.sessions, id)
			} else if s.command != "Sleep" { // an idle session has no statement to end
				s.command = "Killed"
			}
		} else {
			s.killedCon++
			delete(f.sessions, id)
			if s.retakeAfterKill > 0 {
				s.retakeAfterKill--
				again := *s
				again.id = id + 1000
				f.sessions[again.id] = &again
			}
		}
	}
	f.mu.Unlock()
	return driver.RowsAffected(0), nil
}

// blocked: a session that keeps a put-back waiting stands (the caller
// holds f.mu).
func (f *liftFake) blocked() bool {
	for _, s := range f.sessions {
		if s.blocks {
			return true
		}
		if s.waitsBackup {
			for _, h := range f.sessions {
				if h.holdsBackup {
					return true
				}
			}
		}
	}
	return false
}

type liftFakeRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *liftFakeRows) Columns() []string { return r.cols }
func (r *liftFakeRows) Close() error      { return nil }
func (r *liftFakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

func one(vs ...driver.Value) *liftFakeRows {
	cols := make([]string, len(vs))
	for i := range cols {
		cols[i] = "c" + strconv.Itoa(i)
	}
	return &liftFakeRows{cols: cols, rows: [][]driver.Value{vs}}
}

func b2i(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func (c *liftFakeConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(c.id, q)
	switch {
	case q == ownIDQuery:
		return one(int64(c.id), fakeRun.uuid, fakeRun.boot), nil
	case q == "SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only":
		return one(b2i(f.ro), b2i(f.sro)), nil
	case q == "SELECT @@GLOBAL.super_read_only":
		return one(b2i(f.sro)), nil
	case q == "SELECT @@GLOBAL.read_only":
		return one(b2i(f.ro)), nil
	case q == "SELECT "+serverRunCols:
		return one(fakeRun.uuid, fakeRun.boot), nil
	case strings.HasPrefix(q, "SELECT INFO FROM information_schema.PROCESSLIST"):
		if _, ok := f.waiting[uint64(args[0].Value.(int64))]; ok {
			return one(putBackStatements[0]), nil
		}
		return &liftFakeRows{cols: []string{"i"}}, nil
	case strings.HasPrefix(q, "SELECT COMMAND FROM information_schema.PROCESSLIST"):
		return &liftFakeRows{cols: []string{"c"}}, nil
	case strings.Contains(q, "OBJECT_TYPE = 'BACKUP LOCK' AND l.LOCK_STATUS = 'GRANTED'"):
		if f.pfsErr != nil {
			return nil, f.pfsErr
		}
		for _, s := range f.sessions {
			if s.holdsBackup {
				return one(int64(s.id)), nil
			}
		}
		return &liftFakeRows{cols: []string{"id"}}, nil
	case strings.HasPrefix(q, "SELECT USER, HOST FROM information_schema.PROCESSLIST"):
		id := uint64(args[0].Value.(int64))
		if s := f.sessions[id]; s != nil {
			return one(s.user, s.host+":4000"), nil
		}
		return &liftFakeRows{cols: []string{"u", "h"}}, nil
	case q == lockSessionsQuery:
		if f.pfsErr != nil {
			return nil, f.pfsErr
		}
		r := &liftFakeRows{cols: make([]string, 13)}
		for _, s := range f.sessions {
			row := func(obj, lt, st string) {
				r.rows = append(r.rows, []driver.Value{int64(s.id), s.typ, s.name, obj, lt, st, s.user, s.host + ":4000", s.command, s.state, s.info,
					fakeRun.uuid, fakeRun.boot})
			}
			if s.writer {
				st := "GRANTED"
				if s.waitsBackup {
					row("BACKUP LOCK", "INTENTION_EXCLUSIVE", "PENDING")
				}
				row("GLOBAL", "INTENTION_EXCLUSIVE", st)
			}
			if s.holdsBackup {
				row("BACKUP LOCK", "SHARED", "GRANTED")
			}
		}
		return r, nil
	}
	return nil, fmt.Errorf("liftFake: unexpected query %q", q)
}

// liftEnvFake is an environment on f: admin session of its own, a gate on a
// temp lock file.
func liftEnvFake(t *testing.T, f *liftFake, place liftPlace) (liftEnv, *[]string) {
	t.Helper()
	db := sql.OpenDB(liftFakeConnector{f})
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	admin := newAdminSession(c, func(ctx context.Context) (*sql.Conn, error) { return db.Conn(ctx) })
	var mu sync.Mutex
	var reports []string
	g := newLiftGate(filepath.Join(t.TempDir(), "lift.lock"))
	env := liftEnv{gate: g, db: db, admin: admin, place: place, logf: func(string, string, ...any) {},
		report: func(s string) { mu.Lock(); reports = append(reports, "P:"+s); mu.Unlock() },
		escalated: func(s string) {
			mu.Lock()
			reports = append(reports, "E:"+s)
			mu.Unlock()
		}}
	return env, &reports
}

func shortRounds(t *testing.T) {
	t.Helper()
	oldEvery, oldMax, oldCLI := putBackRoundEvery, maxPutBackRounds, cliPutBackForV
	putBackRoundEvery = 0
	t.Cleanup(func() { putBackRoundEvery, maxPutBackRounds, cliPutBackForV = oldEvery, oldMax, oldCLI })
}

func nothing(context.Context, *sql.Conn) error { return nil }

// TestLiftedWriteEveryBranch is the one test of the helper (spec 13): every
// branch of steps 1 to 8 on a scripted server.
func TestLiftedWriteEveryBranch(t *testing.T) {
	ctx := context.Background()

	t.Run("not ON/ON: no put-back, nothing killed", func(t *testing.T) {
		shortRounds(t)
		f := newLiftFake(true, false)
		f.add(&fakeSess{id: 900, writer: true, blocks: true, killable: true, user: "app", host: "h", info: "UPDATE t"})
		env, _ := liftEnvFake(t, f, placeOrdinary)
		if err := liftedWrite(ctx, env, liftLoad, nothing); err != nil {
			t.Fatal(err)
		}
		if f.count("super_read_only = ON") != 0 || f.count("KILL") != 0 {
			t.Fatalf("put-back or kill sent: %q", f.stmts())
		}
	})

	t.Run("marker with a backup lock granted: no lift, the holder named", func(t *testing.T) {
		shortRounds(t)
		f := newLiftFake(true, true)
		f.add(&fakeSess{id: 77, holdsBackup: true, user: "dbpanel_repl", host: "10.1.1.1"})
		env, _ := liftEnvFake(t, f, placeQuarantine)
		ran := false
		err := liftedWrite(ctx, env, liftMarker, func(context.Context, *sql.Conn) error { ran = true; return nil })
		var held *backupHeldError
		if !errors.As(err, &held) || held.ID != 77 || held.Account != "dbpanel_repl@10.1.1.1" {
			t.Fatalf("err = %v, want the backup lock holder 77 dbpanel_repl@10.1.1.1", err)
		}
		if ran || f.count("SET GLOBAL super_read_only = OFF") != 0 {
			t.Fatalf("lifted or ran under a visible backup lock: %q", f.stmts())
		}
		if !strings.Contains(err.Error(), "sambungan id 77 (dbpanel_repl@10.1.1.1)") {
			t.Fatalf("text = %q", err)
		}
		if _, free, _ := env.gate.tryGuard(); !free {
			t.Fatal("lift lock kept after the S4 refusal")
		}
	})

	t.Run("performance_schema unreadable: goes on with S1 and S2", func(t *testing.T) {
		shortRounds(t)
		f := newLiftFake(true, true)
		f.pfsErr = &gomysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		env, _ := liftEnvFake(t, f, placeOrdinary)
		if err := liftedWrite(ctx, env, liftMarker, nothing); err != nil {
			t.Fatal(err)
		}
		if f.count("SET GLOBAL super_read_only = OFF") != 1 || !f.sro {
			t.Fatalf("lift and put-back expected: %q", f.stmts())
		}
	})

	for _, tc := range []struct {
		place liftPlace
		want  string
	}{{placeOrdinary, "SET SESSION lock_wait_timeout = 10"}, {placeQuarantine, "SET SESSION lock_wait_timeout = 2"}, {placeRebuildEnd, "SET SESSION lock_wait_timeout = 2"}} {
		t.Run(fmt.Sprintf("lift bound at place %d", tc.place), func(t *testing.T) {
			shortRounds(t)
			f := newLiftFake(true, true)
			env, _ := liftEnvFake(t, f, tc.place)
			if err := liftedWrite(ctx, env, liftLoad, nothing); err != nil {
				t.Fatal(err)
			}
			log := f.stmts()
			off := f.first("SET GLOBAL super_read_only = OFF")
			conn := strings.SplitN(log[off], ":", 2)[0]
			want := conn + ": " + tc.want
			found := -1
			for i := off - 1; i >= 0; i-- {
				if strings.HasPrefix(log[i], conn+": SET SESSION lock_wait_timeout") {
					found = i
					break
				}
			}
			if found < 0 || log[found] != want {
				t.Fatalf("the lift's own session bound = %q, want %q\n%q", log[max(found, 0)], want, log)
			}
		})
	}

	t.Run("put-back first, then KILL QUERY every 100 ms; exclusions spared", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 3 // a put-back that never lands fails the test, not hangs it
		f := newLiftFake(true, true)
		env, _ := liftEnvFake(t, f, placeOrdinary)
		dir := filepath.Dir(env.gate.path)
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			// Writers that came in through the window, and the excluded ones.
			f.add(&fakeSess{id: 501, writer: true, blocks: true, killable: true, user: "root", host: "localhost", info: "ALTER TABLE x"})
			f.add(&fakeSess{id: 502, writer: true, killable: true, user: "app", host: "10.0.0.5", info: "insert into t"})
			f.add(&fakeSess{id: 503, writer: true, typ: "BACKGROUND", user: "", host: "", info: ""})
			f.add(&fakeSess{id: 504, writer: true, name: "thread/sql/replica_sql", user: "system user", host: ""})
			f.add(&fakeSess{id: 505, holdsBackup: true, user: "backup", host: "10.0.0.9", info: "LOCK INSTANCE FOR BACKUP"})
			// A session that sets the agent's program_name itself, under
			// root or any account, is not spared: the mark decides nothing.
			f.add(&fakeSess{id: 506, writer: true, killable: true, user: "root", host: "localhost", info: "DROP DATABASE x"})
			f.add(&fakeSess{id: 507, writer: true, killable: true, user: "app", host: "10.0.0.5", info: "insert into t"})
			// The other process's own sessions (root's CLI, or the agent)
			// are its registry file's ids for this server run: 508 spared;
			// 509 is named for an earlier run, 510 in a file others can
			// read, 511 in a file named for a run of another server.
			f.add(&fakeSess{id: 508, writer: true, killable: true, user: "root", host: "localhost", info: "DROP DATABASE y"})
			f.add(&fakeSess{id: 509, writer: true, killable: true, user: "root", host: "localhost", info: "DROP DATABASE z"})
			f.add(&fakeSess{id: 510, writer: true, killable: true, user: "root", host: "localhost", info: "DROP DATABASE w"})
			f.add(&fakeSess{id: 511, writer: true, killable: true, user: "root", host: "localhost", info: "DROP DATABASE v"})
			writeRegistry(t, dir, "own-sessions.999999901", 0o600, fmt.Sprintf("508 %s %d\n509 %s %d\n", fakeRun.uuid, fakeRun.boot+1,
				fakeRun.uuid, fakeRun.boot-3600))
			writeRegistry(t, dir, "own-sessions.999999902", 0o644, fmt.Sprintf("510 %s %d\n", fakeRun.uuid, fakeRun.boot))
			writeRegistry(t, dir, "own-sessions.999999903", 0o600, fmt.Sprintf("511 other-uuid %d\n", fakeRun.boot))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		pb := f.first("SET GLOBAL super_read_only = ON")
		k := f.first("KILL QUERY")
		if pb < 0 || k < 0 || pb > k {
			t.Fatalf("put-back at %d, first KILL QUERY at %d: %q", pb, k, f.stmts())
		}
		if gap := f.at[k].Sub(f.at[pb]); gap < 80*time.Millisecond {
			t.Fatalf("first kill %v after the put-back, want about one 100 ms period", gap)
		}
		for _, id := range []string{"501", "502", "506", "507", "509", "510", "511"} {
			if f.count("KILL QUERY "+id) == 0 {
				t.Errorf("writer %s not killed: %q", id, f.stmts())
			}
		}
		for _, id := range []string{"503", "504", "505", "508"} {
			if f.count("KILL QUERY "+id)+f.count("KILL "+id) != 0 {
				t.Errorf("excluded session %s killed: %q", id, f.stmts())
			}
		}
		if !f.sro || !f.ro {
			t.Fatal("not 1 1 at the end")
		}
	})

	t.Run("5 s without 1 1: P425 at once, naming each blocker; lift lock held", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 2
		f := newLiftFake(true, true)
		env, reports := liftEnvFake(t, f, placeOrdinary)
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			f.add(&fakeSess{id: 601, writer: true, blocks: true, killable: false, user: "root", host: "localhost", info: "UPDATE big SET v = 1"})
			f.add(&fakeSess{id: 602, writer: true, blocks: true, name: "thread/sql/replica_sql", user: "system user", host: "", info: "ALTER TABLE y"})
			return nil
		})
		var pe *putBackPendingError
		if !errors.As(err, &pe) {
			t.Fatalf("err = %v, want P425", err)
		}
		for _, want := range []string{"kunci baca-saja penuh di MySQL server ini belum terpasang lagi",
			"sambungan id 601 (root@localhost), UPDATE, sedang dibatalkan", "sambungan id 602 (system user@), ALTER, berjalan",
			actionWaited} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("P425 lacks %q:\n%s", want, err)
			}
		}
		if strings.HasPrefix(err.Error(), "PERINGATAN") {
			t.Error("P425a on an ordinary server")
		}
		if len(*reports) == 0 || !strings.HasPrefix((*reports)[0], "P:kunci baca-saja penuh") {
			t.Fatalf("status not reported: %q", *reports)
		}
		if f.count("KILL 6") != 0 {
			t.Fatal("escalation on an ordinary server")
		}
	})

	t.Run("an idle session holding table locks: named as such in P425", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 2
		f := newLiftFake(true, true)
		env, _ := liftEnvFake(t, f, placeOrdinary)
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			// LOCK TABLES ... WRITE, then nothing: GLOBAL IX held between
			// statements (Sleep), no statement text; KILL QUERY does not
			// end it.
			f.add(&fakeSess{id: 603, writer: true, blocks: true, command: "Sleep", user: "app", host: "10.0.0.5"})
			return nil
		})
		var pe *putBackPendingError
		if !errors.As(err, &pe) {
			t.Fatalf("err = %v, want P425: %q", err, f.stmts())
		}
		if want := "sambungan id 603 (app@10.0.0.5), -, diam, memegang kunci tabel"; !strings.Contains(err.Error(), want) {
			t.Errorf("P425 lacks %q:\n%s", want, err)
		}
		if !strings.Contains(err.Error(), actionWaited) {
			t.Errorf("P425 lacks the waited sentence:\n%s", err)
		}
		if n := f.count("KILL 603"); n != 0 {
			t.Errorf("the idle session's connection was killed %d times: %q", n, f.stmts())
		}
	})

	t.Run("escalation only where the candidate is master and a blocker waits on the backup lock; repeated when retaken", func(t *testing.T) {
		shortRounds(t)
		for _, tc := range []struct {
			place liftPlace
			kill  bool
		}{{placeOrdinary, false}, {placeQuarantine, true}, {placeRebuildEnd, true}} {
			f := newLiftFake(true, true)
			env, reports := liftEnvFake(t, f, tc.place)
			env.background = false
			if !tc.kill {
				maxPutBackRounds = 2
			} else {
				maxPutBackRounds = 0
			}
			err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
				// An applier (excluded) waits for the backup lock; the holder
				// takes it again twice after being killed.
				f.add(&fakeSess{id: 701, writer: true, waitsBackup: true, name: "thread/sql/replica_sql", user: "system user", info: "CREATE TABLE z"})
				f.add(&fakeSess{id: 702, holdsBackup: true, retakeAfterKill: 2, user: "backup", host: "10.0.0.9", info: "LOCK INSTANCE FOR BACKUP"})
				return nil
			})
			kills := f.count("KILL 702") + f.count("KILL 1702") + f.count("KILL 2702")
			if !tc.kill {
				if kills != 0 || err == nil {
					t.Fatalf("place %d: kills %d err %v", tc.place, kills, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("place %d: %v", tc.place, err)
			}
			if kills != 3 {
				t.Fatalf("place %d: holder killed %d times, want 3 (taken again twice): %q", tc.place, kills, f.stmts())
			}
			if f.count("KILL QUERY 701") != 0 {
				t.Fatal("the applier was killed")
			}
			var esc string
			for _, r := range *reports {
				if strings.HasPrefix(r, "E:") {
					esc = r
				}
			}
			form := textEscalationQuarantine
			if tc.place == placeRebuildEnd {
				form = textEscalationRebuildEnd
			}
			if !strings.Contains(esc, form) || !strings.Contains(esc, "(backup@10.0.0.9)") {
				t.Fatalf("P427 = %q", esc)
			}
			if !strings.Contains(strings.Join(*reports, "\n"), "P:PERINGATAN: server ini dikarantina") {
				t.Fatalf("P425a not reported: %q", *reports)
			}
		}
	})

	t.Run("no escalation for a blocker that is rolling back", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 2
		f := newLiftFake(true, true)
		env, _ := liftEnvFake(t, f, placeQuarantine)
		env.background = false
		liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			// It waited on the backup lock, and is rolling back once killed:
			// rolling back is what it is now.
			f.add(&fakeSess{id: 801, writer: true, blocks: true, waitsBackup: true, user: "root", host: "localhost", info: "UPDATE big"})
			f.add(&fakeSess{id: 802, holdsBackup: true, user: "backup", host: "10.0.0.9"})
			return nil
		})
		if f.count("KILL 802") != 0 {
			t.Fatalf("backup holder killed for a rolling-back blocker: %q", f.stmts())
		}
	})

	t.Run("agent: answered after the first failed round, rounds go on holding the lock", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 3 // a caller kept waiting fails the test, not hangs it
		f := newLiftFake(true, true)
		env, reports := liftEnvFake(t, f, placeQuarantine)
		env.background = true
		s := &fakeSess{id: 901, writer: true, blocks: true, user: "root", host: "localhost", info: "UPDATE big"}
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error { f.add(s); return nil })
		var pe *putBackPendingError
		if !errors.As(err, &pe) || !strings.HasPrefix(err.Error(), "PERINGATAN") {
			t.Fatalf("err = %v, want P425a", err)
		}
		if _, free, _ := env.gate.tryGuard(); free {
			t.Fatal("lift lock released while not 1 1")
		}
		if _, berr := env.gate.beginEnv(ctx, env, liftLoad); berr == nil || !strings.HasPrefix(berr.Error(), "PERINGATAN") {
			t.Fatalf("a lift while the put-back is pending = %v, want P425a", berr)
		}
		f.mu.Lock()
		delete(f.sessions, 901) // its rollback ends
		f.mu.Unlock()
		deadline := time.Now().Add(5 * time.Second)
		for {
			release, free, _ := env.gate.tryGuard()
			release()
			if free {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("lift lock still held after the blocker went")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !f.sro {
			t.Fatal("not put back")
		}
		if last := (*reports)[len(*reports)-1]; last != "P:" {
			t.Fatalf("status not cleared: %q", last)
		}
	})

	t.Run("agent: answered after the first failed round also after an escalation (Mn-4, I1)", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 4 // a caller kept waiting fails the test, not hangs it
		f := newLiftFake(true, true)
		// The round that followed the escalation is the second put-back;
		// the background rounds start the moment the caller is answered
		// and, with no pause between rounds, would be counted on a slow
		// machine. A third put-back statement is held back, unrecorded,
		// until the count is made; a caller that waits through it is
		// counted after liftFakeParkMax.
		f.parkAfter, f.park = 2, make(chan struct{})
		var unpark sync.Once
		release := func() { unpark.Do(func() { close(f.park) }) }
		t.Cleanup(release)
		env, _ := liftEnvFake(t, f, placeQuarantine)
		env.background = true
		idle := &fakeSess{id: 703, writer: true, blocks: true, command: "Sleep", user: "root", host: "localhost"}
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			// An applier waits for the backup lock (escalation: the holder
			// is killed); an idle LOCK TABLES holder then keeps the
			// put-back waiting, and no KILL ends it.
			f.add(&fakeSess{id: 701, writer: true, waitsBackup: true, name: "thread/sql/replica_sql", user: "system user", info: "CREATE TABLE z"})
			f.add(&fakeSess{id: 702, holdsBackup: true, user: "backup", host: "10.0.0.9", info: "LOCK INSTANCE FOR BACKUP"})
			f.add(idle)
			return nil
		})
		var pe *putBackPendingError
		if !errors.As(err, &pe) || !strings.HasPrefix(err.Error(), "PERINGATAN") {
			t.Fatalf("err = %v, want P425a", err)
		}
		if f.count("KILL 702") != 1 {
			t.Fatalf("holder not killed once: %q", f.stmts())
		}
		if n := f.count("SET GLOBAL super_read_only = ON"); n != 2 {
			t.Errorf("the caller waited through %d put-back rounds, want the answer after the round that followed the escalation (2)", n)
		}
		release() // the background rounds go on
		if _, free, _ := env.gate.tryGuard(); free {
			t.Fatal("lift lock released while not 1 1: the rounds did not go on in the background")
		}
		f.mu.Lock()
		delete(f.sessions, 703) // UNLOCK TABLES
		f.mu.Unlock()
		deadline := time.Now().Add(5 * time.Second)
		for {
			release, free, _ := env.gate.tryGuard()
			release()
			if free {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("lift lock still held after the blocker went")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !f.sro {
			t.Fatal("not put back")
		}
	})

	t.Run("a pending record left by a failed start resume is honoured by the next lift (M1)", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 3
		// The agent stopped mid put-back: read_only ON, super_read_only
		// OFF, the record in the lift lock file; its start resume did not
		// run (the lock was busy then).
		f := newLiftFake(true, false)
		env, _ := liftEnvFake(t, f, placeOrdinary)
		env.background = false
		g := env.gate
		lf, err := g.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		g.lock = lf
		if err := g.setPutBackPending(liftLoad, time.Now()); err != nil {
			t.Fatal(err)
		}
		g.closeLock()
		if err := liftedWrite(ctx, env, liftMarker, nothing); err != nil {
			t.Fatalf("lift = %v", err)
		}
		if !f.sro {
			t.Errorf("super_read_only left OFF: the record was erased without the put-back it stood for: %q", f.stmts())
		}
		if rec, err := readPutBackPending(g.path); err != nil || rec != nil {
			t.Errorf("record after the put-back = %+v, %v", rec, err)
		}
	})

	t.Run("errors joined (S6)", func(t *testing.T) {
		shortRounds(t)
		maxPutBackRounds = 1
		f := newLiftFake(true, true)
		env, _ := liftEnvFake(t, f, placeOrdinary)
		env.background = false
		work := errors.New("the work failed")
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			f.add(&fakeSess{id: 1001, writer: true, blocks: true, user: "root", host: "localhost", info: "UPDATE big"})
			return work
		})
		var pe *putBackPendingError
		if !errors.Is(err, work) || !errors.As(err, &pe) {
			t.Fatalf("err = %v, want both the work's error and P425", err)
		}
	})

	t.Run("a failed lift puts back in the S5 order", func(t *testing.T) {
		shortRounds(t)
		f := newLiftFake(true, true)
		f.offFails = &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		env, _ := liftEnvFake(t, f, placeOrdinary)
		err := liftedWrite(ctx, env, liftLoad, nothing)
		if err == nil || !strings.Contains(err.Error(), "1205") {
			t.Fatalf("err = %v", err)
		}
		if f.first("SET GLOBAL super_read_only = ON") < f.first("SET GLOBAL super_read_only = OFF") {
			t.Fatalf("no put-back after the failed lift: %q", f.stmts())
		}
	})
}

// TestNoKillWithoutPutBack: a lift that is not put back (not ON/ON before,
// or already 1 1 when it ends) kills nothing.
func TestNoKillWithoutPutBack(t *testing.T) {
	shortRounds(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		ro, sro bool
		relock  bool
	}{{"read_only only", true, false, false}, {"writable", false, false, false}, {"put back by the work itself", true, true, true}} {
		f := newLiftFake(tc.ro, tc.sro)
		env, _ := liftEnvFake(t, f, placeQuarantine)
		err := liftedWrite(ctx, env, liftLoad, func(context.Context, *sql.Conn) error {
			f.add(&fakeSess{id: 1100, writer: true, blocks: true, user: "root", host: "localhost", info: "UPDATE t", killable: true})
			if tc.relock {
				f.mu.Lock()
				f.sro, f.ro = true, true
				f.mu.Unlock()
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if n := f.count("KILL"); n != 0 && !tc.relock {
			t.Fatalf("%s: %d kills: %q", tc.name, n, f.stmts())
		}
		if !tc.relock && (f.ro != tc.ro || f.sro != tc.sro) {
			t.Fatalf("%s: flags %v %v after the lift, want them as they were: %q", tc.name, f.ro, f.sro, f.stmts())
		}
	}
}

// TestEscalationP427Forms (Mn-1): the third %s of P427 by place.
func TestEscalationP427Forms(t *testing.T) {
	q := textBackupHolderKilled("42", "bk@10.0.0.1", placeQuarantine)
	r := textBackupHolderKilled("42", "bk@10.0.0.1", placeRebuildEnd)
	if !strings.HasPrefix(q, "agent memutus sambungan id 42 (bk@10.0.0.1) yang memegang kunci backup MySQL di server ini") {
		t.Fatalf("P427 = %q", q)
	}
	if !strings.Contains(q, "karena "+textEscalationQuarantine+", dan kunci") || !strings.Contains(r, "karena "+textEscalationRebuildEnd+", dan kunci") {
		t.Fatalf("forms:\n%s\n%s", q, r)
	}
	if !strings.Contains(q, "anggap cadangan itu tidak sah walau alatnya melapor berhasil") {
		t.Fatal("Mn-1 sentence missing")
	}
}

// TestP425ActionSentenceByBlocker (Mn-6).
func TestP425ActionSentenceByBlocker(t *testing.T) {
	killable := blocker{ID: 1, Account: "a@h", Verb: "UPDATE", State: stateRunning, killable: true}
	rolling := blocker{ID: 2, Account: "a@h", Verb: "UPDATE", State: stateRollingBack, killable: true}
	applier := blocker{ID: 3, Account: "system user@", Verb: "CREATE", State: stateWaitsBackup}
	for _, tc := range []struct {
		bs        []blocker
		adminLost bool
		want      string
	}{
		{[]blocker{killable}, false, actionKilled},
		{[]blocker{rolling}, false, actionWaited},
		{[]blocker{applier}, false, actionWaited},
		{[]blocker{killable}, true, actionAdminLost},
	} {
		if got := putBackAction(tc.bs, tc.adminLost); got != tc.want {
			t.Errorf("putBackAction(%v, %v) = %q, want %q", tc.bs, tc.adminLost, got, tc.want)
		}
	}
	p := textPutBackPending([]blocker{rolling}, actionWaited)
	if !strings.Contains(p, "Yang menahan: sambungan id 2 (a@h), UPDATE, sedang dibatalkan. Agent menunggu penahan itu selesai dan memasangnya lagi. Untuk mempercepat") {
		t.Fatalf("P425 = %q", p)
	}
	c := textPutBackCLI([]blocker{killable}, true)
	if !strings.HasSuffix(c, textPutBackCLIAgent+textPutBackCLISQL) {
		t.Fatalf("P426 with a lock file = %q", c)
	}
	if c = textPutBackCLI([]blocker{killable}, false); !strings.HasSuffix(c, ". "+textPutBackCLISQL) {
		t.Fatalf("P426 without = %q", c)
	}
}

// TestP426Sentences: the SQL sentence of P426 is always there; the agent
// sentence only while a promote lock file stands.
func TestP426Sentences(t *testing.T) {
	bs := []blocker{{ID: 7, Account: "app@10.0.0.5", Verb: "UPDATE", State: stateRunning, killable: true}}
	with, without := textPutBackCLI(bs, true), textPutBackCLI(bs, false)
	for _, s := range []string{with, without} {
		if !strings.Contains(s, textPutBackCLISQL) || !strings.Contains(s, "sambungan id 7 (app@10.0.0.5), UPDATE, berjalan") {
			t.Errorf("P426 lacks the SQL sentence or the blocker: %s", s)
		}
	}
	if !strings.Contains(with, textPutBackCLIAgent) || strings.Contains(without, textPutBackCLIAgent) {
		t.Errorf("agent sentence: with a lock file %q, without %q", with, without)
	}
}

// writeRegistry writes an own-session registry file as another process
// would.
func writeRegistry(t *testing.T, dir, name string, mode os.FileMode, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}
