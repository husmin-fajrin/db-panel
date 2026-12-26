package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// ---- a scripted MySQL for the old master's lease guard ----

// lgFake answers the few statements the lease session and the lease guard
// send, by their exact text, and logs every statement with its connection.
type lgFake struct {
	mu      sync.Mutex
	next    int64
	log     []string
	holders map[string]int64    // lock name -> connection id
	lost    map[int64]bool      // connections on which every statement fails
	acct    map[int64][2]string // connection id -> user, host:port
	// ownsErr and ownsNull answer IS_USED_LOCK(?) = CONNECTION_ID().
	ownsErr  error
	ownsNull bool
	ro, sro  bool
	// flagsErr fails the read of both flags.
	flagsErr error
	// onRelease runs (without the lock) when a RELEASE_LOCK arrives.
	onRelease func()
	// extra answers a query the cases below do not know (the opening paths'
	// reads); ok false leaves it unknown. It runs without the lock.
	extra func(c int64, q string, args []driver.NamedValue) (rows driver.Rows, ok bool)
	// execHook runs (without the lock) for every statement sent with Exec; a
	// non-nil error fails it.
	execHook func(c int64, q string) error
	// queryHook runs (without the lock) before every query is answered.
	queryHook func(c int64, q string)
	// holderErr fails SELECT IS_USED_LOCK(?) (the claim cannot be read).
	holderErr error
}

func newLGFake() *lgFake {
	return &lgFake{holders: map[string]int64{}, lost: map[int64]bool{}, acct: map[int64][2]string{}}
}

func (f *lgFake) stmts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// sent counts the statements that start with prefix once their connection
// prefix ("c3 ") is cut.
func (f *lgFake) sent(prefix string) int {
	n := 0
	for _, l := range f.stmts() {
		if _, s, ok := strings.Cut(l, " "); ok && strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func (f *lgFake) holdClaim(id int64, user, host string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holders[mysql.ClaimLockName] = id
	f.acct[id] = [2]string{user, host}
}

func (f *lgFake) freeClaim() {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.holders, mysql.ClaimLockName)
}

type lgConnector struct{ f *lgFake }

func (c lgConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.next++
	return &lgConn{f: c.f, id: c.f.next}, nil
}
func (c lgConnector) Driver() driver.Driver { return nil }

type lgConn struct {
	f  *lgFake
	id int64
}

func (c *lgConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c *lgConn) Close() error                        { return nil }
func (c *lgConn) Begin() (driver.Tx, error)           { return nil, errors.New("tx unsupported") }
func (c *lgConn) ResetSession(context.Context) error  { return nil }

func (c *lgConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	f := c.f
	f.mu.Lock()
	if f.lost[c.id] {
		f.mu.Unlock()
		return nil, driver.ErrBadConn
	}
	f.log = append(f.log, fmt.Sprintf("c%d %s", c.id, q))
	hook := f.execHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(c.id, q); err != nil {
			return nil, err
		}
	}
	return driver.RowsAffected(0), nil
}

func (c *lgConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	hook := f.queryHook
	f.mu.Unlock()
	if hook != nil {
		hook(c.id, q)
	}
	f.mu.Lock()
	if f.lost[c.id] {
		f.mu.Unlock()
		return nil, driver.ErrBadConn
	}
	f.log = append(f.log, fmt.Sprintf("c%d %s", c.id, q))
	one := func(v driver.Value) (driver.Rows, error) {
		return &fakeRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}}, nil
	}
	name := ""
	if len(args) > 0 {
		name, _ = args[0].Value.(string)
	}
	switch {
	case q == mysql.OwnIDQuery:
		f.mu.Unlock()
		return &fakeRows{cols: []string{"id", "uuid", "boot"}, rows: [][]driver.Value{{c.id, "fake-uuid", int64(1000)}}}, nil
	case strings.HasPrefix(q, "SELECT GET_LOCK('") && strings.HasSuffix(q, "', 0)"):
		// A sign taken by its literal name (takeSign): always free here.
		f.mu.Unlock()
		return one(int64(1))
	case q == "SELECT CONNECTION_ID()":
		f.mu.Unlock()
		return one(c.id)
	case q == "SELECT 1":
		f.mu.Unlock()
		return one(int64(1))
	case q == "SELECT GET_LOCK(?, 0)":
		defer f.mu.Unlock()
		if h, held := f.holders[name]; held && h != c.id {
			return one(int64(0))
		}
		f.holders[name] = c.id
		return one(int64(1))
	case q == "SELECT RELEASE_LOCK(?)":
		hook := f.onRelease
		if f.holders[name] == c.id {
			delete(f.holders, name)
		}
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		return one(int64(1))
	case q == "SELECT IS_USED_LOCK(?)":
		defer f.mu.Unlock()
		if f.holderErr != nil {
			return nil, f.holderErr
		}
		if h, held := f.holders[name]; held {
			return one(h)
		}
		return one(nil)
	case q == "SELECT IS_USED_LOCK(?) = CONNECTION_ID()":
		defer f.mu.Unlock()
		switch {
		case f.ownsErr != nil:
			return nil, f.ownsErr
		case f.ownsNull:
			return one(nil)
		}
		h, held := f.holders[name]
		if !held {
			return one(nil)
		}
		if h == c.id {
			return one(int64(1))
		}
		return one(int64(0))
	case q == "SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = ?":
		defer f.mu.Unlock()
		id, _ := args[0].Value.(int64)
		a, ok := f.acct[id]
		if !ok {
			return &fakeRows{cols: []string{"u", "h"}}, nil
		}
		return &fakeRows{cols: []string{"u", "h"}, rows: [][]driver.Value{{a[0], a[1]}}}, nil
	case q == "SELECT @@global.read_only, @@global.super_read_only":
		defer f.mu.Unlock()
		if f.flagsErr != nil {
			return nil, f.flagsErr
		}
		b := func(v bool) int64 {
			if v {
				return 1
			}
			return 0
		}
		return &fakeRows{cols: []string{"ro", "sro"}, rows: [][]driver.Value{{b(f.ro), b(f.sro)}}}, nil
	}
	extra := f.extra
	f.mu.Unlock()
	if extra != nil {
		if rows, ok := extra(c.id, q, args); ok {
			return rows, nil
		}
	}
	return nil, fmt.Errorf("lgFake: unexpected query %q", q)
}

type lgHost struct {
	data string // where the CA file of a verified request goes
	mysql.Host
	f *lgFake
}

func (h *lgHost) Open(context.Context) (*sql.DB, error) { return sql.OpenDB(lgConnector{h.f}), nil }
func (h *lgHost) Layout() mysql.Layout                  { return mysql.Layout{DataDir: h.data} }

// syncBuf is a log buffer safe for the guard goroutine and the test.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var lgNow = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

const (
	lgUUID       = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	lgOtherNonce = "aabbccddeeff0011"
)

// lgRig is a pinned master with a fake MySQL, no mysqld.
type lgRig struct {
	t    *testing.T
	f    *lgFake
	h    *lgHost
	d    *mysql.Driver
	dir  string
	logs *syncBuf
	reg  *commands.Registry
}

// newLGRig registers a driver on a pin directory of a master, then gives it
// the fake host. clock nil keeps lgNow.
func newLGRig(t *testing.T, clock func() time.Time) *lgRig {
	t.Helper()
	dir := pinDir(t, "master", "")
	logs := &syncBuf{}
	if clock == nil {
		clock = func() time.Time { return lgNow }
	}
	d := &mysql.Driver{PinDir: dir, SeenPath: filepath.Join(t.TempDir(), "replicas-seen"),
		SalvageDir: filepath.Join(t.TempDir(), "salvage"), Now: clock,
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	reg := commands.NewRegistry()
	d.Register(reg)
	f := newLGFake()
	h := &lgHost{f: f, data: t.TempDir()}
	d.SetHost(h)
	r := &lgRig{t: t, f: f, h: h, d: d, dir: dir, logs: logs, reg: reg}
	t.Cleanup(d.DropLease)
	return r
}

// takeLease opens the lease session for nonce on the fake and gives it to
// the driver, as lockForPromote will.
func (r *lgRig) takeLease(nonce string) *mysql.LeaseSession {
	r.t.Helper()
	s, err := mysql.OpenLease(context.Background(), r.h, nonce)
	if err != nil {
		r.t.Fatal(err)
	}
	r.d.SetLease(s)
	return s
}

func lgLock(nonce string, mut func(*mysql.PromoteLock)) mysql.PromoteLock {
	l := mysql.PromoteLock{Candidate: "10.0.0.7:3306", Deadline: lgNow.Add(-time.Hour), CandidateUUID: lgUUID,
		Nonce: nonce, Boot: 1700000000, ClaimRule: 1, LeaseConn: 1, LeaseStart: lgNow.Add(-time.Hour)}
	if mut != nil {
		mut(&l)
	}
	return l
}

func (r *lgRig) writeLock(l mysql.PromoteLock) {
	r.t.Helper()
	if err := r.d.Pins().WriteLock(l); err != nil {
		r.t.Fatal(err)
	}
}

func (r *lgRig) lock() (mysql.PromoteLock, bool) {
	r.t.Helper()
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil {
		r.t.Fatal(err)
	}
	return l, ok
}

func (r *lgRig) tick() {
	r.t.Helper()
	if err := r.d.LeaseTick(context.Background()); err != nil {
		r.t.Fatalf("LeaseTick: %v", err)
	}
}

// writeRawLock writes a lock file of another nonce straight to disk, as a
// writer that does not go through the flock would.
func writeRawLock(t *testing.T, dir, nonce string) {
	t.Helper()
	body := `{"candidate":"10.0.0.7:3306","deadline":"2026-12-12T09:00:00Z","nonce":"` + nonce + `","boot":1,"claim_rule":1}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantClaimed(t *testing.T, l mysql.PromoteLock, cause, holder string) {
	t.Helper()
	if !l.Claimed || l.ClaimCause != cause || l.ClaimHolder != holder || !l.ClaimedAt.Equal(lgNow) {
		t.Errorf("lock = Claimed %v cause %q holder %q at %v; want true, %q, %q, %v",
			l.Claimed, l.ClaimCause, l.ClaimHolder, l.ClaimedAt, cause, holder, lgNow)
	}
}

// ---- the lock file fields ----

func TestLockFileClaimFieldsRoundTrip(t *testing.T) {
	r := newLGRig(t, nil)
	want := lgLock(leaseNonce, func(l *mysql.PromoteLock) {
		l.OpenedAt = lgNow.Add(-3 * time.Minute)
		l.OpenDone = lgNow.Add(-2 * time.Minute)
		l.Claimed = true
		l.ClaimedAt = lgNow.Add(-time.Minute)
		l.ClaimCause = mysql.ClaimCauseLeaseLost
		l.ClaimHolder = "77 dbpanel_cek@10.0.0.5"
		l.LeaseConn = 4242
		l.Readable = []string{"10.0.0.9:3306"}
		l.ReadableAt = map[string]string{"10.0.0.9:3306": "10.0.0.9"}
	})
	r.writeLock(want)
	got, ok := r.lock()
	if !ok {
		t.Fatal("no lock read back")
	}
	check := func(got mysql.PromoteLock) {
		t.Helper()
		if got.ClaimRule != 1 || got.LeaseConn != 4242 || !got.LeaseStart.Equal(want.LeaseStart) ||
			!got.OpenedAt.Equal(want.OpenedAt) || !got.OpenDone.Equal(want.OpenDone) || !got.Claimed ||
			!got.ClaimedAt.Equal(want.ClaimedAt) || got.ClaimCause != want.ClaimCause || got.ClaimHolder != want.ClaimHolder {
			t.Errorf("read back %+v, want %+v", got, want)
		}
		if got.Nonce != want.Nonce || got.CandidateUUID != want.CandidateUUID || got.Boot != want.Boot {
			t.Errorf("the older fields changed: %+v", got)
		}
	}
	check(got)
	// A writer that rewrites the file whole (forget-replica) keeps the new
	// fields.
	if n, err := r.d.Pins().ForgetLockHost("10.0.0.9"); err != nil || n != 1 {
		t.Fatalf("ForgetLockHost = %d, %v", n, err)
	}
	got, _ = r.lock()
	want.Readable, want.ReadableAt = nil, nil
	check(got)

	// A cause that is none of the three, or a ClaimRule above 1, is a file
	// that cannot be trusted: never read as a lock to act on.
	for _, extra := range []string{`"claimed":true,"claim_cause":"x"`, `"claim_rule":2`} {
		body := `{"candidate":"10.0.0.7:3306","deadline":"2026-12-12T09:00:00Z","nonce":"` + leaseNonce + `",` + extra + "}\n"
		if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.d.Pins().ReadLock(); err == nil {
			t.Errorf("a lock file with %s was read", extra)
		}
	}
}

func TestOldLockFileReadsClaimRuleZero(t *testing.T) {
	r := newLGRig(t, nil)
	body := `{"candidate":"10.0.0.7:3306","deadline":"2026-12-12T09:00:00Z","nonce":"` + leaseNonce + `","boot":1}` + "\n"
	if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	l, ok := r.lock()
	if !ok || l.ClaimRule != 0 || l.Claimed || !l.OpenedAt.IsZero() || !l.OpenDone.IsZero() || !l.ClaimedAt.IsZero() ||
		l.LeaseConn != 0 || !l.LeaseStart.IsZero() || l.ClaimCause != "" || l.ClaimHolder != "" {
		t.Fatalf("an older lock file read as %+v", l)
	}
}

// ---- the guard's rounds ----

func TestLeaseTickClaimHeldMarksClaimedThenReleases(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	var atRelease mysql.PromoteLock
	r.f.onRelease = func() { atRelease, _, _ = r.d.Pins().ReadLock() }
	r.tick()
	wantClaimed(t, atRelease, mysql.ClaimCauseClaimed, "77 dbpanel_cek@10.0.0.5")
	l, _ := r.lock()
	wantClaimed(t, l, mysql.ClaimCauseClaimed, "77 dbpanel_cek@10.0.0.5")
	if r.d.LeaseFor(leaseNonce) != nil {
		t.Error("the lease is still held after the claim was seen")
	}
	if r.f.sent("SELECT RELEASE_LOCK(") != 1 {
		t.Errorf("RELEASE_LOCK sent %d times, want once", r.f.sent("SELECT RELEASE_LOCK("))
	}
	if _, held := r.f.holders[mysql.LeaseLockName(leaseNonce)]; held {
		t.Error("the fake still holds the lease")
	}
	// The log quotes the message, so the check stops before P400's quoted
	// "Ulangi dari tahap ini".
	p400 := "master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid " + lgUUID + " (" + mysql.ClaimWhy(l) + ")"
	if !strings.Contains(r.logs.String(), p400) {
		t.Errorf("P400 is not in the log:\n%s", r.logs.String())
	}
}

func TestLeaseTickFlockBusySkips(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	unlock, err := r.d.Pins().LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r.tick()
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("a round with the flock busy took %v, want under 50 ms", d)
	}
	if l, _ := r.lock(); l.Claimed {
		t.Error("Claimed written while the flock was held by another")
	}
	if r.d.LeaseFor(leaseNonce) == nil {
		t.Error("the lease was released without the file written")
	}
	unlock()
	r.tick()
	if l, _ := r.lock(); !l.Claimed {
		t.Error("the first round after the flock was freed did not mark Claimed")
	}
}

func TestLeaseTickNonceChangedStops(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	defer mysql.SetLeaseTickHook(func(stage string) {
		if stage == "flocked" {
			writeRawLock(t, r.dir, lgOtherNonce)
		}
	})()
	r.tick()
	l, ok := r.lock()
	if !ok || l.Nonce != lgOtherNonce || l.Claimed {
		t.Errorf("lock = %+v; the round must leave the other nonce's file alone", l)
	}
	if r.d.LeaseFor(leaseNonce) == nil || r.f.sent("SELECT RELEASE_LOCK(") != 0 {
		t.Error("the round that saw another nonce released the lease")
	}
}

func TestLeaseTickLockGoneDropsLease(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.tick()
	if r.d.LeaseFor(leaseNonce) != nil {
		t.Error("the lease is kept with no lock file")
	}
	if r.f.sent("SELECT RELEASE_LOCK(") != 1 {
		t.Errorf("RELEASE_LOCK sent %d times, want once", r.f.sent("SELECT RELEASE_LOCK("))
	}

	// Another nonce in the file is the same: the lease belongs to no lock.
	r2 := newLGRig(t, nil)
	r2.takeLease(leaseNonce)
	writeRawLock(t, r2.dir, lgOtherNonce)
	r2.tick()
	if r2.d.LeaseFor(leaseNonce) != nil {
		t.Error("the lease is kept for a lock file of another nonce")
	}
}

func TestLeaseTickKeepsLeaseKeptForNobody(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.d.KeepLeaseUntilNobody(leaseNonce)
	if n, ok := r.d.LeaseKeptForNobody(); !ok || n != leaseNonce {
		t.Fatalf("LeaseKeptForNobody = %q, %v", n, ok)
	}
	r.tick()
	r.tick()
	if r.d.LeaseFor(leaseNonce) == nil || r.f.sent("SELECT RELEASE_LOCK(") != 0 {
		t.Error("the lease kept for nobody was released with the file gone")
	}
	// Once nobody is written the owner drops it, and the mark goes with it.
	r.d.DropLease()
	if _, ok := r.d.LeaseKeptForNobody(); ok {
		t.Error("the keep mark survived the drop")
	}
	if r.f.sent("SELECT RELEASE_LOCK(") != 1 {
		t.Error("DropLease did not release")
	}
}

func TestLeaseTickClaimRuleZeroOnlyDrops(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.ClaimRule = 0 }))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	r.tick()
	if l, _ := r.lock(); l.Claimed {
		t.Error("a lock file without ClaimRule was marked Claimed")
	}
	if r.d.LeaseFor(leaseNonce) == nil {
		t.Error("the lease was dropped while its lock file stands")
	}
	if err := r.d.Pins().ClearLock(); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if r.d.LeaseFor(leaseNonce) != nil {
		t.Error("the lease outlived its lock file")
	}
}

func TestLeasePingFailureMarksClaimed(t *testing.T) {
	r := newLGRig(t, nil)
	s := r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.mu.Lock()
	r.f.lost[int64(s.ConnID)] = true
	r.f.mu.Unlock()
	r.tick()
	l, _ := r.lock()
	wantClaimed(t, l, mysql.ClaimCauseLeaseLost, "")
	if r.d.LeaseFor(leaseNonce) != nil {
		t.Error("a lost lease is still kept")
	}
}

func TestSettleLeaseAtStartMarksRestart(t *testing.T) {
	r := newLGRig(t, nil)
	r.writeLock(lgLock(leaseNonce, nil))
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Fatal(err)
	}
	l, _ := r.lock()
	wantClaimed(t, l, mysql.ClaimCauseRestart, "")

	// Already Claimed: the cause on disk stays.
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
		l.Claimed, l.ClaimedAt, l.ClaimCause = true, lgNow.Add(-time.Hour), mysql.ClaimCauseClaimed
		l.ClaimHolder = "9 x@y"
	}))
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Fatal(err)
	}
	if l, _ := r.lock(); l.ClaimCause != mysql.ClaimCauseClaimed || l.ClaimHolder != "9 x@y" {
		t.Errorf("a claimed lock was rewritten: %+v", l)
	}

	// No ClaimRule: not this rule's file.
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.ClaimRule = 0 }))
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Fatal(err)
	}
	if l, _ := r.lock(); l.Claimed {
		t.Error("a lock without ClaimRule was marked Claimed at start")
	}
}

func TestLeaseNeverRetaken(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	r.tick()
	gets := r.f.sent("SELECT GET_LOCK(")
	if gets != 1 {
		t.Fatalf("GET_LOCK sent %d times for the lease, want 1", gets)
	}
	r.f.freeClaim()
	for range 5 {
		r.tick()
	}
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Fatal(err)
	}
	if n := r.f.sent("SELECT GET_LOCK("); n != gets {
		t.Errorf("the guard took a lease again: %d GET_LOCK statements", n)
	}
	if r.d.LeaseFor(leaseNonce) != nil {
		t.Error("a lease reappeared")
	}
}

func TestLeaseGuardWritesNoSQL(t *testing.T) {
	allowed := []string{"SELECT IS_USED_LOCK(", "SELECT USER, HOST FROM information_schema.PROCESSLIST", "SELECT 1", "SELECT RELEASE_LOCK("}
	check := func(t *testing.T, r *lgRig, from int) {
		t.Helper()
		got := r.f.stmts()[from:]
		if len(got) == 0 {
			t.Fatal("no statement sent at all")
		}
		for _, l := range got {
			_, s, _ := strings.Cut(l, " ")
			ok := false
			for _, p := range allowed {
				ok = ok || strings.HasPrefix(s, p)
			}
			if !ok {
				t.Errorf("the lease guard sent %q", s)
			}
		}
	}
	t.Run("claim held", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.writeLock(lgLock(leaseNonce, nil))
		r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
		from := len(r.f.stmts())
		r.tick()
		check(t, r, from)
	})
	t.Run("ping fails", func(t *testing.T) {
		r := newLGRig(t, nil)
		s := r.takeLease(leaseNonce)
		r.writeLock(lgLock(leaseNonce, nil))
		r.f.mu.Lock()
		r.f.lost[int64(s.ConnID)] = true
		r.f.mu.Unlock()
		from := len(r.f.stmts())
		r.tick()
		// The failed ping is not in the log (the connection is lost); the
		// release is.
		for _, l := range r.f.stmts()[from:] {
			_, s, _ := strings.Cut(l, " ")
			if !strings.HasPrefix(s, "SELECT ") {
				t.Errorf("the lease guard sent %q", s)
			}
		}
	})
	t.Run("lock file gone", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		from := len(r.f.stmts())
		r.tick()
		check(t, r, from)
	})
}

func TestLeaseGuardIgnoresPromoteMu(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	r.writeLock(lgLock(leaseNonce, nil))
	r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
	release := r.d.HoldPromoteMu()
	defer release()
	done := make(chan struct{})
	go func() { r.tick(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the lease guard waited for promoteMu")
	}
	if l, _ := r.lock(); !l.Claimed {
		t.Error("Claimed not written while promoteMu was held")
	}
}

func TestStatusPromoteLockClaimed(t *testing.T) {
	r := newLGRig(t, nil)
	if c, why := r.d.LockClaimed(); c != nil || why != "" {
		t.Errorf("no lock: %v, %q; want nil", c, why)
	}
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.ClaimRule = 0 }))
	if c, why := r.d.LockClaimed(); c != nil || why != "" {
		t.Errorf("lock without ClaimRule: %v, %q; want nil", c, why)
	}
	r.writeLock(lgLock(leaseNonce, nil))
	if c, why := r.d.LockClaimed(); c == nil || *c || why != "" {
		t.Errorf("unclaimed lock with ClaimRule: %v, %q; want false", c, why)
	}
	at := "2026-12-12 10:00:00 UTC"
	for _, tc := range []struct{ cause, holder, why string }{
		{mysql.ClaimCauseClaimed, "77 dbpanel_cek@10.0.0.5", "diklaim sambungan 77 dbpanel_cek@10.0.0.5 pada " + at},
		{mysql.ClaimCauseLeaseLost, "", "sesi sewa terputus pada " + at},
		{mysql.ClaimCauseRestart, "", "agent menyala ulang pada " + at},
	} {
		r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, lgNow, tc.cause, tc.holder
		}))
		c, why := r.d.LockClaimed()
		if c == nil || !*c || why != tc.why {
			t.Errorf("cause %q: %v, %q; want true, %q", tc.cause, c, why, tc.why)
		}
	}
	// P400 verbatim (spec 9), with the why as its second %s.
	l, _ := r.lock()
	want := "master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid " + lgUUID + " (agent menyala ulang pada " + at +
		"), jadi kandidat itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. " +
		`Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas waktu kunci lewat. ` +
		"Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; " +
		"perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu"
	if got := mysql.TextP400(lgUUID, mysql.ClaimWhy(l)); got != want {
		t.Errorf("P400 =\n%s\nwant\n%s", got, want)
	}
}

// TestLeaseReleasedWithin20sUnderFlockContention (Review Focus 1, as amended
// by R249). The guard only tries the flock and skips a busy round, so the
// release is bounded by the holders' free gaps, not by 10 ms gaps. The model
// is the real holders, with time shrunk 20 times (the guard round is 12.5 ms
// instead of 250 ms, a 2 s hold is 100 ms, a 5 s period is 250 ms):
//
//	(a) agent-shaped: ensureLocked holds the flock 2 s every 5 s (here 100 ms
//	    every 250 ms), repeated, plus a short hold each round like
//	    settleStanding (here 5 ms every 25 ms). With the claim held, Claimed is
//	    written and the lease released within one free gap plus one round
//	    (150 ms + 12.5 ms, plus scheduling slack), in each of 10 runs.
//	(b) CLI-shaped: the flock is held without any gap. While it is held
//	    nothing is released and no Claimed is written, every round returns
//	    fast (never blocks), and the first round after the flock is let go
//	    writes Claimed and releases.
func TestLeaseReleasedWithin20sUnderFlockContention(t *testing.T) {
	runs := 10
	if testing.Short() {
		runs = 3
	}
	t.Run("agent-shaped holders", func(t *testing.T) {
		defer mysql.SetLeaseGuardEvery(12500 * time.Microsecond)()
		for run := range runs {
			func() {
				r := newLGRig(t, func() time.Time { return time.Now().UTC().Truncate(time.Second) })
				r.takeLease(leaseNonce)
				r.writeLock(lgLock(leaseNonce, nil))
				ctx, cancel := context.WithCancel(context.Background())
				var wg sync.WaitGroup
				hold := func(every, d time.Duration) {
					for ctx.Err() == nil {
						if unlock, err := r.d.Pins().LockFlockCLI(); err == nil {
							time.Sleep(d)
							unlock()
						}
						time.Sleep(every - d)
					}
				}
				wg.Go(func() { hold(250*time.Millisecond, 100*time.Millisecond) })
				wg.Go(func() { hold(25*time.Millisecond, 5*time.Millisecond) })
				wg.Go(func() { r.d.RunLeaseGuard(ctx) })
				time.Sleep(time.Duration(run*23) * time.Millisecond) // another phase each run
				r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
				start := time.Now()
				limit := 163*time.Millisecond + 250*time.Millisecond // gap + round, with slack
				for {
					l, _ := r.lock()
					if l.Claimed && r.d.LeaseFor(leaseNonce) == nil {
						break
					}
					if time.Since(start) > time.Second {
						cancel()
						wg.Wait()
						t.Fatalf("run %d: not claimed and released after %v", run, time.Since(start))
					}
					time.Sleep(2 * time.Millisecond)
				}
				if el := time.Since(start); el > limit {
					t.Errorf("run %d: released after %v, want within one free gap plus one round (%v)", run, el, limit)
				}
				cancel()
				wg.Wait()
			}()
		}
	})
	t.Run("no gap (CLI-shaped)", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.writeLock(lgLock(leaseNonce, nil))
		r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
		unlock, err := r.d.Pins().LockFlockCLI()
		if err != nil {
			t.Fatal(err)
		}
		for range 30 {
			start := time.Now()
			if err := r.d.LeaseTick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d > 50*time.Millisecond {
				t.Fatalf("a round with the flock held took %v: it must never block", d)
			}
			if l, _ := r.lock(); l.Claimed {
				t.Fatal("Claimed written while the flock was held")
			}
			if r.d.LeaseFor(leaseNonce) == nil || r.f.sent("SELECT RELEASE_LOCK(") != 0 {
				t.Fatal("the lease was released while the flock was held")
			}
			time.Sleep(10 * time.Millisecond)
		}
		unlock()
		r.tick()
		l, _ := r.lock()
		wantClaimed(t, l, mysql.ClaimCauseClaimed, "77 dbpanel_cek@10.0.0.5")
		if r.d.LeaseFor(leaseNonce) != nil {
			t.Error("the first round after the flock was let go did not release")
		}
	})
}

// A standing file with OpenDone means M was opened by this path and is
// writable: the guard never writes Claimed there (P400 would say M stays
// locked), and never releases a lease kept until nobody is written.
func TestLeaseTickOpenDoneKeepsLease(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
	}{{"claim held", false}, {"ping failed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			s := r.takeLease(leaseNonce)
			r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
				l.OpenedAt, l.OpenDone = lgNow.Add(-time.Minute), lgNow.Add(-30*time.Second)
			}))
			r.d.KeepLeaseUntilNobody(leaseNonce)
			if tc.lost {
				r.f.mu.Lock()
				r.f.lost[int64(s.ConnID)] = true
				r.f.mu.Unlock()
			} else {
				r.f.holdClaim(77, "dbpanel_cek", "10.0.0.5:51234")
			}
			r.tick()
			r.tick()
			if l, _ := r.lock(); l.Claimed {
				t.Errorf("Claimed written on a file with OpenDone: %+v", l)
			}
			if r.d.LeaseFor(leaseNonce) == nil || r.f.sent("SELECT RELEASE_LOCK(") != 0 {
				t.Error("the lease kept until nobody was released")
			}
			if strings.Contains(r.logs.String(), "master ini tidak lagi memegang") {
				t.Error("P400 logged on an opened master")
			}
			if c, _ := r.d.LockClaimed(); c != nil && *c {
				t.Error("status reports claimed on a file with OpenDone")
			}
		})
	}
}

func TestSettleLeaseAtStartOpenDoneNotClaimed(t *testing.T) {
	r := newLGRig(t, nil)
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
		l.OpenedAt, l.OpenDone = lgNow.Add(-time.Minute), lgNow.Add(-30*time.Second)
	}))
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Fatal(err)
	}
	l, _ := r.lock()
	if l.Claimed || l.OpenedAt.IsZero() || l.OpenDone.IsZero() {
		t.Errorf("lock after the start settle = %+v; want it untouched", l)
	}
	if strings.Contains(r.logs.String(), "master ini tidak lagi memegang") {
		t.Error("P400 logged on an opened master")
	}
}

// A caller's context that ended decides nothing: no Claimed on a live lease.
func TestLeaseReallyGoneCancelledContextNotDecided(t *testing.T) {
	r := newLGRig(t, nil)
	r.takeLease(leaseNonce)
	l := lgLock(leaseNonce, nil)
	r.writeLock(l)
	db, err := r.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if gone, decided := r.d.LeaseReallyGone(ctx, l); gone || decided {
		t.Errorf("cancelled context: gone %v decided %v, want neither", gone, decided)
	}
	if _, err := r.d.SettleOpeningFlocked(ctx, db, l); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.lock(); got.Claimed {
		t.Error("Claimed written on a live lease because the context ended")
	}
	// A live context with a dead session is gone and decided.
	r.f.mu.Lock()
	r.f.lost[1] = true
	r.f.mu.Unlock()
	if gone, decided := r.d.LeaseReallyGone(context.Background(), l); !gone || !decided {
		t.Errorf("dead session: gone %v decided %v, want both", gone, decided)
	}
	if _, err := r.d.SettleOpeningFlocked(context.Background(), db, l); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.lock(); !got.Claimed {
		t.Error("a dead session was not marked Claimed")
	}
}

// TestStartSettleBeforeFirstGuardTick (Review Focus 2, the file half): an
// unclaimed lock with ClaimRule and a deadline long past reads Claimed with
// cause "agent menyala ulang" as soon as the driver has started, before any
// guard round can run.
func TestStartSettleBeforeFirstGuardTick(t *testing.T) {
	dir := pinDir(t, "master", "")
	body := `{"candidate":"10.0.0.7:3306","deadline":"2026-12-12T08:00:00Z","candidate_uuid":"` + lgUUID +
		`","nonce":"` + leaseNonce + `","boot":1,"claim_rule":1,"lease_conn":5,"lease_start":"2026-12-12T07:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newPinRig(t, nil, dir)
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	if !l.Claimed || l.ClaimCause != mysql.ClaimCauseRestart || l.ClaimedAt.IsZero() {
		t.Errorf("after the start: %+v; want Claimed, cause %q", l, mysql.ClaimCauseRestart)
	}
}

// TestLeaseReallyGoneAfterMySQLRestart (real mysqld): the lease session is
// live before the restart; after it the connection is dead and a new
// connection may carry the same id: leaseReallyGone is true and never reads
// the stored id.
func TestLeaseReallyGoneAfterMySQLRestart(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	d := &mysql.Driver{}
	s, err := mysql.OpenLease(ctx, inst.Host(), leaseNonce)
	if err != nil {
		t.Fatal(err)
	}
	d.SetLease(s)
	defer d.DropLease()
	l := mysql.PromoteLock{Nonce: leaseNonce, ClaimRule: 1, LeaseConn: s.ConnID}
	if gone, _ := d.LeaseReallyGone(ctx, l); gone {
		t.Fatal("leaseReallyGone is true for a live lease session")
	}
	inst.Restart(t)
	// A new connection may reuse the id the lease session had.
	var reused *sql.DB
	for range 20 {
		db, err := inst.Host().Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var id uint64
		if err := db.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err == nil && id == s.ConnID {
			reused = db
			break
		}
		db.Close()
	}
	if reused != nil {
		defer reused.Close()
		t.Logf("a new connection carries the lease session's old id %d", s.ConnID)
	}
	if gone, decided := d.LeaseReallyGone(ctx, l); !gone || !decided {
		t.Error("leaseReallyGone is not gone and decided after MySQL restarted")
	}
}

// TestSnapshotPromoteLockClaimed (R261): the health report carries the claim
// from the same source as mysql.status, only while it is claimed; no lock,
// an unclaimed lock and a lock without ClaimRule report neither field.
func TestSnapshotPromoteLockClaimed(t *testing.T) {
	r := newLGRig(t, nil)
	ctx := context.Background()
	check := func(name string, wantClaimed bool) {
		t.Helper()
		s := r.d.Snapshot(ctx)
		c, why := r.d.LockClaimed()
		wantWhy := ""
		if wantClaimed {
			wantWhy = why
		}
		if s.PromoteLockClaimed != wantClaimed || s.PromoteLockClaimedWhy != wantWhy || (wantClaimed && why == "") {
			t.Errorf("%s: snapshot claimed %v %q; status %v %q; want claimed %v", name, s.PromoteLockClaimed, s.PromoteLockClaimedWhy, c, why, wantClaimed)
		}
	}
	check("no lock", false)
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.ClaimRule = 0 }))
	check("no claim rule", false)
	r.writeLock(lgLock(leaseNonce, nil))
	check("unclaimed", false)
	r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
		l.Claimed, l.ClaimedAt, l.ClaimCause = true, lgNow, mysql.ClaimCauseLeaseLost
	}))
	check("claimed", true)
}

// TestSettleLeaseAtStartUnreadableLockSilent: a lock file that cannot be read
// is nothing this step settles, now or later; it is no error of its own.
func TestSettleLeaseAtStartUnreadableLockSilent(t *testing.T) {
	r := newLGRig(t, nil)
	if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte("{rusak"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.d.SettleLeaseAtStart(); err != nil {
		t.Errorf("SettleLeaseAtStart = %v, want nil", err)
	}
}

// TestClaimWhyWithoutTime: a claimed lock whose file carries no time says so,
// never the year 1.
func TestClaimWhyWithoutTime(t *testing.T) {
	for _, cause := range []string{"diklaim", "sesi sewa putus", "agent menyala ulang", ""} {
		got := mysql.ClaimWhy(mysql.PromoteLock{Claimed: true, ClaimRule: 1, ClaimCause: cause})
		if !strings.HasSuffix(got, " pada waktu yang tidak tercatat") || strings.Contains(got, "0001") {
			t.Errorf("cause %q: %q", cause, got)
		}
	}
	cs := mysql.DoubtClaimState(mysql.PromoteLock{Claimed: true, ClaimRule: 1, ClaimCause: "diklaim", ClaimHolder: "a@b"})
	if cs.Cause != "diklaim sambungan a@b pada waktu yang tidak tercatat" {
		t.Errorf("P404's cause = %q", cs.Cause)
	}
}
