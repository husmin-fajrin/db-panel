package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R288, removal case A9: the armed entry of a lock attempt is cleared,
// in the flock hold that decides the refusal, when the MySQL server answered
// with an error before any GRANT of the attempt's -u marker took effect, even
// though dbp-nobody could not be put back. Anything that is not such an answer
// (a client-side bound, a lost connection, a -u GRANT that succeeded on one
// row) keeps the entry, as before. The marker writer is the product's own
// (markPromoteOpt), sending its statements to the scripted MySQL.

// a9Rig is an ogRig on a master that reads writable, with every read takeLock
// makes answered, flags that follow the statements sent, and the product's
// marker writer behind a switch: while weak is set, every statement of a
// marker write (the -u GRANT's and the repair's) is refused by the server as
// it is for an account without SYSTEM_VARIABLES_ADMIN; once the account is
// fixed, the marker writes succeed.
type a9Rig struct {
	*ogRig
	db *sql.DB
	mu sync.Mutex
	// refuse answers the statements of a marker write; nil sends them.
	refuse func(q string) error
	// hosts are the rows of the replication account.
	hosts []string
	// real is true while marker writes go to the product's writer.
	real bool
}

const (
	a9SessionSet = "SET SESSION sql_log_bin=0"
	a9Denied     = 1227
	a9NextNonce  = "a9a9a9a9a9a9a902"
)

func a9Err(n uint16, msg string) error { return &gomysql.MySQLError{Number: n, Message: msg} }

// deniedSet is the weak account's answer to the session set of a marker
// write.
func deniedSet(q string) error {
	if q == a9SessionSet {
		return a9Err(a9Denied, "Access denied; you need (at least one of) the SUPER, SYSTEM_VARIABLES_ADMIN or SESSION_VARIABLES_ADMIN privilege(s) for this operation")
	}
	return nil
}

func newA9Rig(t *testing.T) *a9Rig {
	t.Helper()
	og := newOGRig(t)
	r := &a9Rig{ogRig: og, hosts: []string{"%"}}
	og.f.ro, og.f.sro = false, false
	markerReads(t)
	bootIs(t, armBootSec)
	ogExtra := og.f.extra
	og.f.extra = func(c int64, q string, args []driver.NamedValue) (driver.Rows, bool) {
		one := func(v driver.Value) driver.Rows { return &fakeRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}} }
		switch {
		case q == "SELECT IS_FREE_LOCK(?)", q == "SELECT @@global.persisted_globals_load":
			return one(int64(1)), true
		case q == "SELECT UNIX_TIMESTAMP()":
			return one(armBootSec + 100), true
		case q == "SHOW GLOBAL STATUS LIKE 'Uptime'":
			return &fakeRows{cols: []string{"n", "v"}, rows: [][]driver.Value{{"Uptime", int64(100)}}}, true
		case q == "SELECT @@global.server_uuid, @@global.gtid_executed":
			return &fakeRows{cols: []string{"u", "g"}, rows: [][]driver.Value{{lgUUID, lgUUID + ":1-9"}}}, true
		case q == "SELECT @@GLOBAL.super_read_only":
			og.f.mu.Lock()
			defer og.f.mu.Unlock()
			if og.f.sro {
				return one(int64(1)), true
			}
			return one(int64(0)), true
		case strings.HasPrefix(q, "SELECT host FROM mysql.user"):
			r.mu.Lock()
			defer r.mu.Unlock()
			rows := &fakeRows{cols: []string{"host"}}
			for _, h := range r.hosts {
				rows.rows = append(rows.rows, []driver.Value{h})
			}
			return rows, true
		case strings.HasPrefix(q, "SELECT COMMAND FROM information_schema.PROCESSLIST"):
			// A statement the client gave up on reads as gone: stopped.
			return &fakeRows{cols: []string{"c"}}, true
		}
		return ogExtra(c, q, args)
	}
	og.f.execHook = func(_ int64, q string) error {
		r.mu.Lock()
		refuse := r.refuse
		r.mu.Unlock()
		if refuse != nil {
			if err := refuse(q); err != nil {
				return err
			}
		}
		// The flags follow what is sent (the lock and the openings).
		og.f.mu.Lock()
		defer og.f.mu.Unlock()
		switch q {
		case "SET PERSIST super_read_only = ON", "SET GLOBAL super_read_only = ON":
			og.f.ro, og.f.sro = true, true
		case "SET PERSIST read_only = ON", "SET GLOBAL read_only = ON":
			og.f.ro = true
		case "SET PERSIST super_read_only = OFF", "SET GLOBAL super_read_only = OFF":
			og.f.sro = false
		case "SET PERSIST read_only = OFF", "SET GLOBAL read_only = OFF":
			og.f.ro, og.f.sro = false, false
		}
		return nil
	}
	t.Cleanup(mysql.SetMarkPromoteOpt(func(ctx context.Context, db *sql.DB, name string, noLift bool) error {
		r.mu.Lock()
		real := r.real
		r.mu.Unlock()
		og.event("marker " + name)
		if real {
			return og.d.MarkPromoteReal(ctx, db, name, noLift)
		}
		return nil
	}))
	t.Cleanup(mysql.SetBackupHolderRead(func(context.Context, mysql.RowQuerier) (uint64, string, bool, error) {
		return 0, "", false, nil
	}))
	// Each lock takes a new nonce: leaseNonce first, then a9NextNonce.
	var nonces int
	t.Cleanup(mysql.SetNewLockNonce(func() (string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		nonces++
		if nonces == 1 {
			return leaseNonce, nil
		}
		return a9NextNonce, nil
	}))
	t.Cleanup(mysql.SetReadLeaseStart(func(context.Context, *sql.Conn) (time.Time, error) { return lgNow.Add(-time.Hour), nil }))
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
	db, err := og.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.db = db
	return r
}

// weakLock is a lock whose marker writes go to the product's writer with
// refuse answering their statements; it must be refused with P310.
func (r *a9Rig) weakLock(refuse func(q string) error) {
	r.t.Helper()
	r.mu.Lock()
	r.refuse, r.real = refuse, true
	r.mu.Unlock()
	_, err := r.d.TakeLockForTest(context.Background(), r.db, guardCandidate, lgUUID)
	r.mu.Lock()
	r.refuse, r.real = nil, false
	r.mu.Unlock()
	if err == nil {
		r.t.Fatal("lock taken, want P310")
	}
	if !strings.HasPrefix(err.Error(), "tanda kunci promote untuk kandidat "+guardCandidateKey+" tidak bisa dipasang di MySQL server ini (") ||
		!strings.HasSuffix(err.Error(), "); master tidak dikunci") {
		r.t.Fatalf("lock = %v, want P310", err)
	}
	if _, ok := r.lock(); ok {
		r.t.Fatal("a refused lock left its lock file")
	}
}

// lockAgain is the operator's next lock once the account is fixed: the
// lock's preflight, then the lock, which succeeds.
func (r *a9Rig) lockAgain() {
	r.t.Helper()
	if err := r.d.LockPreflight(context.Background(), r.db, guardCandidateKey); err != nil {
		r.t.Fatalf("preflight of the next lock = %v", err)
	}
	if _, err := r.d.TakeLockForTest(context.Background(), r.db, guardCandidate, lgUUID); err != nil {
		r.t.Fatalf("next lock = %v", err)
	}
	if _, ok := r.lock(); !ok {
		r.t.Fatal("next lock left no lock file")
	}
	r.f.mu.Lock()
	ro, sro := r.f.ro, r.f.sro
	r.f.mu.Unlock()
	if !ro || !sro {
		r.t.Fatalf("next lock left read_only=%v super_read_only=%v", ro, sro)
	}
}

// wantOpenClean: the master reads writable, nothing of the promote stands
// (no lock file, no note, no armed entry).
func (r *a9Rig) wantOpenClean(when string) {
	r.t.Helper()
	r.f.mu.Lock()
	ro, sro := r.f.ro, r.f.sro
	r.f.mu.Unlock()
	if ro || sro {
		r.t.Errorf("%s: read_only=%v super_read_only=%v, want the master open", when, ro, sro)
	}
	if _, ok := r.lock(); ok {
		r.t.Errorf("%s: lock file stands", when)
	}
	wantNoteUUIDs(r.t, r.dir)
	wantArmed(r.t, r.dir)
}

// wantNoP462 fails on an answer that is P462 (the note's refusal).
func wantNoP462(t *testing.T, what, answer string) {
	t.Helper()
	if strings.HasPrefix(answer, "master ini terkunci dengan tanda kunci promote") {
		t.Errorf("%s answered P462: %q", what, answer)
	}
}

// TestArmedClearedWhenServerRefusedLockMarker (A9): the server answered the
// lock's marker write with an error before any -u GRANT took effect, and the
// repair could not write dbp-nobody either: P310, and the armed entry is gone
// with no note.
func TestArmedClearedWhenServerRefusedLockMarker(t *testing.T) {
	cases := []struct {
		name   string
		refuse func(q string) error
		// uGrants is how many -u GRANTs reach the server.
		uGrants int
	}{
		// An account without SYSTEM_VARIABLES_ADMIN: the session set of every
		// marker write is refused, before any GRANT.
		{"session set refused", deniedSet, 0},
		// The -u GRANT itself is answered with an error (on the only row), and
		// the repair's GRANT of dbp-nobody too.
		{"the -u GRANT answered", func(q string) error {
			if strings.HasPrefix(q, "GRANT SELECT ON `dbp-") {
				return a9Err(1205, "Lock wait timeout exceeded; try restarting transaction")
			}
			return nil
		}, 1},
		// No -u GRANT was sent, so none can stand, however the write ended.
		{"a session set's connection was lost", func(q string) error {
			if q == a9SessionSet {
				return driver.ErrBadConn
			}
			return nil
		}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newA9Rig(t)
			r.f.mu.Lock()
			r.f.extra = withGrants(r.f.extra)
			r.f.mu.Unlock()
			r.weakLock(c.refuse)
			r.wantUGrants(c.uGrants)
			wantArmed(t, r.dir)
			wantNoteUUIDs(t, r.dir)
		})
	}
}

// TestArmedKeptWhenLockMarkerNotProvenUnset: the same refused lock and failed
// repair, but a -u GRANT was sent and did not end with an answer of the server before
// any took effect: armed(N) stays (R284-0, fail closed).
func TestArmedKeptWhenLockMarkerNotProvenUnset(t *testing.T) {
	uGrant := func(q string) bool {
		return strings.HasPrefix(q, "GRANT SELECT ON `dbp-") && strings.HasSuffix(strings.SplitN(q, "`", 3)[1], "-u")
	}
	nobodyGrant := func(q string) bool { return strings.HasPrefix(q, "GRANT SELECT ON `dbp-nobody`") }
	denied := a9Err(a9Denied, "Access denied")
	cases := []struct {
		name    string
		hosts   []string
		refuse  func(q string) error
		uGrants int
	}{
		{"the -u GRANT ended by the client-side bound", nil, func(q string) error {
			switch {
			case uGrant(q):
				return context.DeadlineExceeded
			case nobodyGrant(q):
				return denied
			}
			return nil
		}, 1},
		{"the -u GRANT's connection was lost", nil, func(q string) error {
			switch {
			case uGrant(q):
				return driver.ErrBadConn
			case nobodyGrant(q):
				return denied
			}
			return nil
		}, 1},
		// The -u GRANT took effect on the first row; the second row's is
		// answered with an error.
		{"the -u GRANT succeeded on another row", []string{"%", "10.%"}, func(q string) error {
			switch {
			case uGrant(q) && strings.HasSuffix(q, "@'10.%'"):
				return denied
			case nobodyGrant(q):
				return denied
			}
			return nil
		}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newA9Rig(t)
			if c.hosts != nil {
				r.hosts = c.hosts
			}
			r.f.mu.Lock()
			r.f.extra = withGrants(r.f.extra)
			r.f.mu.Unlock()
			r.weakLock(c.refuse)
			r.wantUGrants(c.uGrants)
			wantArmed(t, r.dir, leaseNonce)
		})
	}
}

// wantUGrants checks how many GRANTs of a -u marker were sent.
func (r *a9Rig) wantUGrants(n int) {
	r.t.Helper()
	got := 0
	for _, l := range r.f.stmts() {
		if _, q, _ := strings.Cut(l, " "); strings.HasPrefix(q, "GRANT SELECT ON `dbp-") && strings.Contains(q, "-u`.* TO ") {
			got++
		}
	}
	if got != n {
		r.t.Errorf("%d -u GRANTs were sent, want %d: %q", got, n, r.f.stmts())
	}
}

// withGrants answers SHOW GRANTS with the usage line only (no marker).
func withGrants(next func(c int64, q string, args []driver.NamedValue) (driver.Rows, bool)) func(c int64, q string, args []driver.NamedValue) (driver.Rows, bool) {
	return func(c int64, q string, args []driver.NamedValue) (driver.Rows, bool) {
		if strings.HasPrefix(q, "SHOW GRANTS FOR ") {
			return &fakeRows{cols: []string{"g"}, rows: [][]driver.Value{{usageLine}}}, true
		}
		return next(c, q, args)
	}
}

// TestRefusedLockThenHonestFlowOpens (ruling R288, finding I-1): an operator
// whose account cannot write the marker gets P310, fixes the account, and
// goes on. Each honest way out ends with the master open, no P462, no note
// and no armed entry.
func TestRefusedLockThenHonestFlowOpens(t *testing.T) {
	t.Run("lock again, cancel by unlockPromote", func(t *testing.T) {
		r := newA9Rig(t)
		r.weakLock(deniedSet)
		r.lockAgain()
		resp := r.unlock()
		wantNoP462(t, "unlockPromote", errText(resp))
		if !resp.OK {
			t.Fatalf("unlockPromote = %q", errText(resp))
		}
		r.wantOpenClean("after unlockPromote")
	})
	t.Run("lock again, opened by the deadline guard", func(t *testing.T) {
		r := newA9Rig(t)
		r.weakLock(deniedSet)
		r.lockAgain()
		l, _ := r.lock()
		for i := range 4 {
			if _, ok := r.lock(); !ok {
				break
			}
			if err := r.d.GuardTick(context.Background(), l.Deadline.Add(time.Duration(i+1)*2*time.Minute)); err != nil {
				wantNoP462(t, "the deadline guard", err.Error())
				t.Fatalf("GuardTick: %v", err)
			}
		}
		wantNoP462(t, "the deadline guard", r.logs.String())
		r.wantOpenClean("after the deadline")
	})
	t.Run("read-only by hand, setReadOnly{off}", func(t *testing.T) {
		r := newA9Rig(t)
		r.weakLock(deniedSet)
		r.f.mu.Lock()
		r.f.ro, r.f.sro = true, true
		r.f.mu.Unlock()
		resp := r.setRO()
		wantNoP462(t, "setReadOnly{off}", errText(resp))
		if !resp.OK {
			t.Fatalf("setReadOnly{off} = %q", errText(resp))
		}
		r.wantOpenClean("after setReadOnly{off}")
	})
}
