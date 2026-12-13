package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// markerCalls records what the marker writer was asked.
type markerCalls struct {
	mu    sync.Mutex
	calls []string
}

func (m *markerCalls) add(name string, noLift bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := name
	if noLift {
		s += " (no lift)"
	}
	m.calls = append(m.calls, s)
}

func (m *markerCalls) got() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

// replaceMarker makes markPromote answer err and records its calls.
func replaceMarker(t *testing.T, err error) (*markerCalls, func()) {
	t.Helper()
	m := &markerCalls{}
	restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, noLift bool) error {
		m.add(name, noLift)
		return err
	})
	return m, restore
}

func noLockStatement(t *testing.T, f *lgFake) {
	t.Helper()
	for _, l := range f.stmts() {
		_, s, _ := strings.Cut(l, " ")
		if strings.HasPrefix(s, "SET PERSIST") || strings.HasPrefix(s, "SET GLOBAL") {
			t.Errorf("a lock statement was sent: %q", s)
		}
	}
}

// ---- the standing-file rule ----

// TestEnsureLockedNeverRelocksOpenDone: a lock file with OpenDone means this
// path opened M. ensureLocked never locks it again, whatever read_only reads
// (also ON by hand); it finishes nobody and the removal.
func TestEnsureLockedNeverRelocksOpenDone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ro, sro bool
	}{{"flags OFF", false, false}, {"read_only ON by hand", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.takeLease(leaseNonce)
			r.f.ro, r.f.sro = tc.ro, tc.sro
			r.writeLock(lgLock(leaseNonce, func(l *mysql.PromoteLock) {
				l.OpenedAt = lgNow.Add(-time.Minute)
				l.OpenDone = lgNow.Add(-30 * time.Second)
			}))
			calls, restore := replaceMarker(t, nil)
			defer restore()
			r.d.ArmGuardUp(true)
			db, err := r.h.Open(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			gone, err := r.d.EnsureLockedUnderMu(context.Background(), db)
			if err != nil || !gone {
				t.Fatalf("EnsureLocked = %v, %v; want gone", gone, err)
			}
			noLockStatement(t, r.f)
			if got := calls.got(); len(got) != 1 || got[0] != "dbp-nobody (no lift)" {
				t.Errorf("marker writes = %q, want one nobody without a lift", got)
			}
			if _, ok := r.lock(); ok {
				t.Error("the lock file still stands")
			}
			if r.d.LeaseFor(leaseNonce) != nil {
				t.Error("the lease is kept although nobody was written")
			}
		})
	}
}

// TestFinishOpeningNobodyFailsKeepsLease: steps 4-6 only. The file goes
// whatever nobody did; the lease is released only once nobody is written.
func TestFinishOpeningNobodyFailsKeepsLease(t *testing.T) {
	l := lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.OpenDone = lgNow })
	run := func(t *testing.T, markErr error) (*lgRig, error) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.writeLock(l)
		_, restore := replaceMarker(t, markErr)
		t.Cleanup(restore)
		db, err := r.h.Open(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		unlock, err := r.d.Pins().LockFlockCLI()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		return r, r.d.FinishOpening(context.Background(), db, l)
	}
	t.Run("nobody fails", func(t *testing.T) {
		r, err := run(t, errors.New("backup lock held"))
		if err == nil {
			t.Error("the nobody failure was not returned")
		}
		if _, ok := r.lock(); ok {
			t.Error("the lock file stands although nobody failing must not keep it")
		}
		if n, ok := r.d.LeaseKeptForNobody(); !ok || n != leaseNonce {
			t.Errorf("LeaseKeptForNobody = %q, %v", n, ok)
		}
		if r.d.LeaseFor(leaseNonce) == nil || r.f.sent("SELECT RELEASE_LOCK(") != 0 {
			t.Error("the lease was released before nobody was written")
		}
	})
	t.Run("nobody written", func(t *testing.T) {
		r, err := run(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := r.lock(); ok {
			t.Error("the lock file stands")
		}
		if r.d.LeaseFor(leaseNonce) != nil {
			t.Error("the lease is kept after nobody was written")
		}
		if _, ok := r.d.LeaseKeptForNobody(); ok {
			t.Error("the keep mark stands after the lease went")
		}
	})
	t.Run("no replication account counts as written", func(t *testing.T) {
		r, err := run(t, mysql.ErrNoReplAccountValue())
		if err != nil {
			t.Fatal(err)
		}
		if r.d.LeaseFor(leaseNonce) != nil {
			t.Error("the lease is kept on a server without the account")
		}
	})
}

// TestClaimedOnlyWhenLeaseReallyGone: a lock with ClaimRule is marked
// Claimed by the standing-file rule only when the agent's live lease session
// is gone. The stored LeaseConn never decides.
func TestClaimedOnlyWhenLeaseReallyGone(t *testing.T) {
	ctx := context.Background()
	settle := func(t *testing.T, r *lgRig, mut func(*mysql.PromoteLock)) mysql.PromoteLock {
		t.Helper()
		l := lgLock(leaseNonce, mut)
		r.writeLock(l)
		db, err := r.h.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		fin, err := r.d.SettleOpeningFlocked(ctx, db, l)
		if fin || err != nil {
			t.Fatalf("SettleOpening = %v, %v; a lock without OpenDone is not finished", fin, err)
		}
		got, _ := r.lock()
		return got
	}
	p400 := func(r *lgRig) bool {
		return strings.Contains(r.logs.String(), "master ini tidak lagi memegang kunci sewa promote")
	}

	t.Run("lease still held: not claimed, the 5b-3c texts", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		l := settle(t, r, func(l *mysql.PromoteLock) { l.LeaseConn = 999 })
		if l.Claimed {
			t.Errorf("claimed while the agent holds the lease: %+v", l)
		}
		if p400(r) {
			t.Error("P400 logged while the agent holds the lease")
		}
		if c, _ := r.d.LockClaimed(); c == nil || *c {
			t.Errorf("status claimed = %v, want false", c)
		}
	})
	t.Run("no session", func(t *testing.T) {
		r := newLGRig(t, nil)
		l := settle(t, r, nil)
		wantClaimed(t, l, mysql.ClaimCauseRestart, "")
		if !p400(r) {
			t.Error("P400 not logged")
		}
	})
	t.Run("failed ping", func(t *testing.T) {
		r := newLGRig(t, nil)
		s := r.takeLease(leaseNonce)
		r.f.mu.Lock()
		r.f.lost[int64(s.ConnID)] = true
		r.f.mu.Unlock()
		wantClaimed(t, settle(t, r, nil), mysql.ClaimCauseLeaseLost, "")
	})
	t.Run("another connection holds the lease name", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.f.mu.Lock()
		r.f.holders[mysql.LeaseLockName(leaseNonce)] = 55
		r.f.mu.Unlock()
		wantClaimed(t, settle(t, r, nil), mysql.ClaimCauseLeaseLost, "")
	})
	t.Run("NULL", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.f.ownsNull = true
		wantClaimed(t, settle(t, r, nil), mysql.ClaimCauseLeaseLost, "")
	})
	t.Run("error", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.takeLease(leaseNonce)
		r.f.ownsErr = errors.New("boom")
		wantClaimed(t, settle(t, r, nil), mysql.ClaimCauseLeaseLost, "")
	})
	t.Run("LeaseConn equal to an unrelated live connection: still claimed", func(t *testing.T) {
		r := newLGRig(t, nil)
		// Connection 1 is some other session of the server; the agent has
		// no lease session. The stored id points at it and must not matter.
		other, err := r.h.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		var one int
		if err := other.QueryRow("SELECT 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
		wantClaimed(t, settle(t, r, func(l *mysql.PromoteLock) { l.LeaseConn = 1 }), mysql.ClaimCauseRestart, "")
	})
	t.Run("no ClaimRule: never claimed by this rule", func(t *testing.T) {
		r := newLGRig(t, nil)
		l := settle(t, r, func(l *mysql.PromoteLock) { l.ClaimRule = 0 })
		if l.Claimed {
			t.Errorf("a lock without ClaimRule was marked Claimed: %+v", l)
		}
	})
}

// TestSetOpenedAtFsyncs: OpenedAt and OpenDone reach the disk before they
// are relied on: the file is synced, then the directory.
func TestSetOpenedAtFsyncs(t *testing.T) {
	r := newLGRig(t, nil)
	r.writeLock(lgLock(leaseNonce, nil))
	var mu sync.Mutex
	var events []string
	defer mysql.SetSyncHooks(
		func(path string) {
			mu.Lock()
			events = append(events, "file "+filepath.Base(filepath.Dir(path)))
			mu.Unlock()
		},
		func(path string) {
			mu.Lock()
			events = append(events, "dir "+filepath.Base(path))
			mu.Unlock()
		})()
	unlock, err := r.d.Pins().FlockLock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := r.d.Pins().SetOpenedAtLocked(leaseNonce, lgNow); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(r.dir)
	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "file "+base || got[1] != "dir "+base {
		t.Errorf("sync events = %q, want the file then the directory %q", got, base)
	}
	if l, _ := r.lock(); !l.OpenedAt.Equal(lgNow) {
		t.Errorf("OpenedAt = %v", l.OpenedAt)
	}
	// A nonce that is not the file's writes nothing.
	if err := r.d.Pins().SetOpenDoneLocked(lgOtherNonce, lgNow); err == nil {
		t.Error("OpenDone written for another nonce")
	}
	if l, _ := r.lock(); !l.OpenDone.IsZero() {
		t.Error("OpenDone stands after a refused write")
	}
	if err := r.d.Pins().SetOpenDoneLocked(leaseNonce, lgNow); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().ClearOpenedAtLocked(leaseNonce); err != nil {
		t.Fatal(err)
	}
	if l, _ := r.lock(); !l.OpenedAt.IsZero() || !l.OpenDone.Equal(lgNow) {
		t.Errorf("after clear: OpenedAt %v OpenDone %v", l.OpenedAt, l.OpenDone)
	}
}

// TestCLIExportsUseSameWriter: the exported functions for the CLI write the
// file through the same writer (writeLockFile: atomic, fsynced), under the
// flock LockFlockCLI gives, and keep every other field.
func TestCLIExportsUseSameWriter(t *testing.T) {
	r := newLGRig(t, nil)
	l := lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.ClaimHolder = "" })
	r.writeLock(l)
	var mu sync.Mutex
	syncs := 0
	defer mysql.SetSyncHooks(func(string) { mu.Lock(); syncs++; mu.Unlock() }, func(string) {})()
	p := r.d.Pins()

	unlock, err := p.LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	// The flock is the lock file's own: a guard round cannot take it.
	if u2, ok, err := p.TryFlockLock(); err != nil || ok {
		if ok {
			u2()
		}
		t.Fatalf("TryFlockLock while LockFlockCLI is held = %v, %v", ok, err)
	}
	if err := p.SetOpenedAtCLI(l, lgNow); err != nil {
		t.Fatal(err)
	}
	if err := p.SetOpenDoneCLI(l, lgNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearOpenedAtCLI(l); err != nil {
		t.Fatal(err)
	}
	unlock()
	mu.Lock()
	n := syncs
	mu.Unlock()
	if n != 3 {
		t.Errorf("%d fsynced writes for three CLI calls, want 3", n)
	}
	got, _ := r.lock()
	if !got.OpenedAt.IsZero() || !got.OpenDone.Equal(lgNow.Add(time.Second)) || got.ClaimRule != 1 || got.Nonce != leaseNonce ||
		got.CandidateUUID != lgUUID || got.Candidate != l.Candidate || got.Boot != l.Boot {
		t.Errorf("lock after the CLI calls = %+v", got)
	}
	// A lock of another nonce is never written.
	other := lgLock(lgOtherNonce, nil)
	unlock, _ = p.LockFlockCLI()
	defer unlock()
	if err := p.SetOpenDoneCLI(other, lgNow); err == nil {
		t.Error("SetOpenDoneCLI wrote a lock of another nonce")
	}
}

// ---- on a real mysqld: one test per process ----

// TestEnsureLockedOpenedAtWithoutDoneRelocks: OpenedAt without OpenDone is
// "not opened by this path": OpenedAt is cleared and 5b-3c's behaviour is
// unchanged (read_only OFF is locked again; the quarantine branch still runs
// when the candidate reads writable).
func TestEnsureLockedOpenedAtWithoutDoneRelocks(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	withOpenedAt := func() {
		t.Helper()
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: r.deadline, Nonce: leaseNonce,
			ClaimRule: 1, OpenedAt: r.deadline.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	withOpenedAt()
	execAll(t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	r.d.ArmGuardUp(true)
	gone, err := r.d.EnsureLockedUnderMu(context.Background(), r.db)
	if err != nil || gone {
		t.Fatalf("EnsureLocked = %v, %v", gone, err)
	}
	r.wantLocked("after ensureLocked")
	if l, ok, err := r.d.Pins().ReadLock(); err != nil || !ok || !l.OpenedAt.IsZero() || l.OpenDone.After(time.Time{}) {
		t.Errorf("lock after ensureLocked = %+v, %v, %v; want OpenedAt cleared", l, ok, err)
	}

	// The quarantine branch still runs: the candidate reads writable with
	// this server's transactions, a grace apart.
	withOpenedAt()
	const cand = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: cand + ":1-9"})
	r.tick(0)
	r.wantLocked("candidate writable without this server's transactions")
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: cand + ":1-9,\n" + r.uuid + ":1-3"})
	r.tick(30 * time.Second)
	r.tick(time.Minute)
	if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
		t.Errorf("role = %q, want quarantined", role)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("quarantined: super_read_only=%v read_only=%v", sro, ro)
	}
}

// TestGuardTickHonoursOpenDone: a deadline GuardTick on a lock file with
// OpenDone never locks M again (it is writable, as the opening left it),
// reads no candidate and finishes: the file is gone.
func TestGuardTickHonoursOpenDone(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: r.deadline, Nonce: leaseNonce,
		CandidateUUID: lgUUID, ClaimRule: 1, OpenedAt: r.deadline.Add(-time.Minute), OpenDone: r.deadline.Add(-30 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	r.tick(time.Hour)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("M was locked again: super_read_only=%v read_only=%v", sro, ro)
	}
	if n := r.peer.count(); n != 0 {
		t.Errorf("the candidate was read %d times", n)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after the round = %q, want removed", got)
	}
	r.wantEvents()
}
