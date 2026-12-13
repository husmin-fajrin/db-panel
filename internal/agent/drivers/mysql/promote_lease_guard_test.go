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
	// onRelease runs (without the lock) when a RELEASE_LOCK arrives.
	onRelease func()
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
	defer f.mu.Unlock()
	if f.lost[c.id] {
		return nil, driver.ErrBadConn
	}
	f.log = append(f.log, fmt.Sprintf("c%d %s", c.id, q))
	return driver.RowsAffected(0), nil
}

func (c *lgConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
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
		b := func(v bool) int64 {
			if v {
				return 1
			}
			return 0
		}
		return &fakeRows{cols: []string{"ro", "sro"}, rows: [][]driver.Value{{b(f.ro), b(f.sro)}}}, nil
	}
	f.mu.Unlock()
	return nil, fmt.Errorf("lgFake: unexpected query %q", q)
}

type lgHost struct {
	mysql.Host
	f *lgFake
}

func (h *lgHost) Open(context.Context) (*sql.DB, error) { return sql.OpenDB(lgConnector{h.f}), nil }
func (h *lgHost) Layout() mysql.Layout                  { return mysql.Layout{} }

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
	d.Register(commands.NewRegistry())
	f := newLGFake()
	h := &lgHost{f: f}
	d.SetHost(h)
	r := &lgRig{t: t, f: f, h: h, d: d, dir: dir, logs: logs}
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
		l.ClaimHolder = "77 dbpanel_repl@10.0.0.5"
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
	var atRelease mysql.PromoteLock
	r.f.onRelease = func() { atRelease, _, _ = r.d.Pins().ReadLock() }
	r.tick()
	wantClaimed(t, atRelease, mysql.ClaimCauseClaimed, "77 dbpanel_repl@10.0.0.5")
	l, _ := r.lock()
	wantClaimed(t, l, mysql.ClaimCauseClaimed, "77 dbpanel_repl@10.0.0.5")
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
		r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
	r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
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
		{mysql.ClaimCauseClaimed, "77 dbpanel_repl@10.0.0.5", "diklaim sambungan 77 dbpanel_repl@10.0.0.5 pada " + at},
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
		`Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote itu; ini juga berlaku sesudah batas waktu kunci lewat, ` +
		"selama kandidat menerimanya. Bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; " +
		"perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu"
	if got := mysql.TextP400(lgUUID, mysql.ClaimWhy(l)); got != want {
		t.Errorf("P400 =\n%s\nwant\n%s", got, want)
	}
}

// TestLeaseReleasedWithin20sUnderFlockContention (Review Focus 1): another
// writer takes the flock in short holds with 10 ms gaps for 2 s; with the
// claim held the lease is released and Claimed written well inside the
// candidate's 20 s, every time. A busy flock skips one round only.
func TestLeaseReleasedWithin20sUnderFlockContention(t *testing.T) {
	for run := range 10 {
		func() {
			r := newLGRig(t, func() time.Time { return time.Now().UTC().Truncate(time.Second) })
			r.takeLease(leaseNonce)
			r.writeLock(lgLock(leaseNonce, nil))
			r.f.holdClaim(77, "dbpanel_repl", "10.0.0.5:51234")
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			wg.Go(func() {
				end := time.Now().Add(2 * time.Second)
				for time.Now().Before(end) {
					unlock, err := r.d.Pins().LockFlockCLI()
					if err != nil {
						continue
					}
					time.Sleep(40 * time.Millisecond)
					unlock()
					time.Sleep(10 * time.Millisecond)
				}
			})
			wg.Go(func() { r.d.RunLeaseGuard(ctx) })
			start := time.Now()
			for {
				l, _ := r.lock()
				if l.Claimed && r.d.LeaseFor(leaseNonce) == nil {
					break
				}
				if time.Since(start) > 20*time.Second {
					cancel()
					wg.Wait()
					t.Fatalf("run %d: not claimed and released after 20 s", run)
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			wg.Wait()
			if el := time.Since(start); el > 20*time.Second {
				t.Errorf("run %d: %v", run, el)
			}
		}()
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
	if d.LeaseReallyGone(ctx, l) {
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
	if !d.LeaseReallyGone(ctx, l) {
		t.Error("leaseReallyGone is false after MySQL restarted")
	}
}
