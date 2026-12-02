package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// recordExec is an execer that records every statement the driver's lock
// and unlock paths send, and sends each one on.
type recordExec struct {
	mysql.Execer
	mu   *sync.Mutex
	seen *[]string
}

func (r recordExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	r.mu.Lock()
	*r.seen = append(*r.seen, q)
	r.mu.Unlock()
	return r.Execer.ExecContext(ctx, q, args...)
}

// recordFlagStatements records the flag statements of the lock and unlock
// paths for the rest of the test; it returns what was sent so far.
func recordFlagStatements(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer { return recordExec{Execer: e, mu: &mu, seen: &seen} }))
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// lockFileBytes is the promote lock file of dir as it is on disk.
func lockFileBytes(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, mysql.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLockForPromoteRenewsStandingLockForSameCandidate (ruling R43): a
// second mysql.lockForPromote for the candidate of the lock that stands
// renews it. The checks of a first lock run again; the record is replaced,
// its deadline never earlier than the standing one and nothing the standing
// lock listed dropped; the answer has the shape of a first lock's. The
// master stays read-only for every account throughout: no statement that
// opens it is sent, and the flags and their stored values do not change.
// The guard starts over for the new record: a grace that ran under the old
// deadline does not open the master, and past the new deadline the guard
// opens it as for any lock whose candidate is still a replica.
func TestLockForPromoteRenewsStandingLockForSameCandidate(t *testing.T) {
	m := newLockedMaster(t)
	execOn(t, m.cand, "SET GLOBAL super_read_only = ON") // a replica: read-only for every account
	key := "127.0.0.1:" + strconv.Itoa(m.cand.Port)
	t0 := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	now := t0
	m.r.d.Now = func() time.Time { return now }
	ev := &eventLog{}
	m.r.d.Events = ev
	ev.flush = m.r.d.FlushEvents
	// A replica the standing lock lists, read like the candidate. candReads
	// counts the reads of the candidate at the address it is locked at (the
	// lock also lists it under the name MySQL shows for that address).
	const listed = "10.9.9.7:3306"
	var mu sync.Mutex
	candReads := 0
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		if c.Host == "10.9.9.7" {
			return mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
		}
		if c.Host == m.cred.Host && c.Port == m.cand.Port {
			mu.Lock()
			candReads++
			mu.Unlock()
		}
		return mysql.ReadPeer(ctx, c, timeout)
	}))
	reads := func() int {
		mu.Lock()
		defer mu.Unlock()
		return candReads
	}
	lock := func(sec int) proto.Response {
		return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: sec})
	}
	tick := func(at time.Time) {
		t.Helper()
		if err := m.r.d.GuardTick(context.Background(), at); err != nil {
			t.Fatalf("GuardTick(%s): %v", at.Format(time.TimeOnly), err)
		}
	}
	wantStanding := func(when string, deadline time.Time) mysql.PromoteLock {
		t.Helper()
		wantFlags(t, m.master, when, bothOn)
		l, ok, err := m.r.d.Pins().ReadLock()
		if err != nil || !ok || l.Candidate != key || !l.Deadline.Equal(deadline) || l.Addr != "127.0.0.1" {
			t.Fatalf("%s: lock = %+v, %v, %v; want candidate %s at 127.0.0.1 until %s", when, l, ok, err, key, deadline.Format(time.RFC3339))
		}
		return l
	}

	first := decode[proto.LockForPromoteResult](t, lock(600))
	l := wantStanding("after the first lock", t0.Add(600*time.Second))
	l.Readable = append(l.Readable, listed)
	if err := m.r.d.Pins().WriteLock(l); err != nil {
		t.Fatal(err)
	}

	// The panel may ask again while the standing deadline is still ahead
	// (its own, capped, deadline passed): the deadline never moves earlier.
	now = t0.Add(10 * time.Second)
	early := decode[proto.LockForPromoteResult](t, lock(60))
	if !early.LockedAt.Equal(now) || !early.Deadline.Equal(first.Deadline) {
		t.Errorf("renewal that would end earlier: locked at %s, deadline %s; want %s and the standing deadline %s",
			early.LockedAt.Format(time.RFC3339), early.Deadline.Format(time.RFC3339), now.Format(time.RFC3339), first.Deadline.Format(time.RFC3339))
	}
	if l := wantStanding("after the renewal that would end earlier", first.Deadline); !slices.Contains(l.Readable, listed) {
		t.Errorf("renewed lock lists %v; the listed replica %s was dropped", l.Readable, listed)
	}

	// The deadline passes; the guard reads the candidate read-only and
	// starts its grace.
	now = first.Deadline.Add(time.Second)
	tick(now)
	if g := m.r.d.GuardState(); !g.GraceAt.Equal(now) {
		t.Fatalf("guard state at the deadline = %+v; want the grace started", g)
	}
	wantStanding("at the deadline", first.Deadline)

	// The renewal, half a minute into that grace.
	now = first.Deadline.Add(30 * time.Second)
	sent := recordFlagStatements(t)
	t.Cleanup(mysql.SetBeforeLockRecord(func() {
		if s := readFlags(t, m.master); s.running() != bothOn {
			t.Errorf("during the renewal: %s; want running ON/ON", s)
		}
		if got := pinFile(t, m.dir, mysql.LockFile); got == "" {
			t.Error("during the renewal: no lock file")
		}
	}))
	res := decode[proto.LockForPromoteResult](t, lock(600))
	renewed := now.Add(600 * time.Second)
	if !res.LockedAt.Equal(now) || !res.Deadline.Equal(renewed) {
		t.Errorf("renewal: locked at %s, deadline %s; want %s and %s", res.LockedAt.Format(time.RFC3339),
			res.Deadline.Format(time.RFC3339), now.Format(time.RFC3339), renewed.Format(time.RFC3339))
	}
	if res.ServerUUID != first.ServerUUID || res.ServerUUID == "" || res.GTIDExecuted != first.GTIDExecuted || res.GTIDExecuted == "" {
		t.Errorf("renewal result = %+v; want the server_uuid and gtid_executed of the first lock (%+v)", res, first)
	}
	l = wantStanding("after the renewal", renewed)
	if !slices.Contains(l.Readable, listed) {
		t.Errorf("renewed lock lists %v; the listed replica %s was dropped", l.Readable, listed)
	}
	for _, q := range sent() {
		if strings.Contains(q, "OFF") {
			t.Errorf("the renewal sent %q", q)
		}
	}
	if got := sent(); !slices.Equal(got, []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"}) {
		t.Errorf("flag statements of the renewal = %q; want the two lock statements only", got)
	}
	g := m.r.d.GuardState()
	if g.Cred == nil || *g.Cred != m.cred || !g.GraceAt.IsZero() || !g.NextRead.IsZero() || !g.KeptAt.IsZero() || len(g.KeptHosts) != 0 {
		t.Errorf("guard state after the renewal = %+v; want the candidate's account and nothing left of the old record", g)
	}

	// The old grace ends: nothing is read and nothing opens before the new
	// deadline.
	n := reads()
	tick(first.Deadline.Add(time.Second + lockGrace))
	tick(renewed.Add(-time.Second))
	if reads() != n {
		t.Errorf("the guard read the candidate %d times before the renewed deadline", reads()-n)
	}
	wantStanding("before the renewed deadline", renewed)
	if evs := ev.all(); len(evs) != 0 {
		t.Errorf("events before the renewed deadline = %v", evs)
	}

	// Past it the candidate is still a replica: two reads a grace apart,
	// the listed replica, then the master opens.
	tick(renewed)
	wantStanding("at the renewed deadline", renewed)
	tick(renewed.Add(lockGrace))
	if reads() != n+2 {
		t.Errorf("the guard read the candidate %d times past the renewed deadline, want 2", reads()-n)
	}
	wantFlags(t, m.master, "a grace past the renewed deadline", bothOff)
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after the guard opened the master = %q", got)
	}
	if e := ev.lockEvent(t, 0); e.Action != "unlocked" || e.Candidate != key {
		t.Errorf("event = %+v; want unlocked for %s", e, key)
	}
}

// TestLockForPromoteRefusesStandingLockForOtherCandidate: a promote lock
// for another candidate, and a lock-master lock, refuse a new lock as
// before; the standing record is not touched.
func TestLockForPromoteRefusesStandingLockForOtherCandidate(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	execAll(t, r.db, "SET PERSIST read_only = ON")
	other := proto.PeerCred{Host: "10.9.9.8", Port: 3306, User: "dbpanel_repl", Password: replPassword}
	lock := func(c proto.PeerCred) proto.Response {
		return r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: c, TimeoutSec: 600})
	}
	until := r.deadline.Format(time.RFC3339)

	before, guard := lockFileBytes(t, r.dir), r.d.GuardState()
	wantRefused(t, "lock for another candidate", lock(other), "server ini sudah dikunci untuk promosi", "kandidat "+guardCandidateKey,
		"sampai "+until, "kunci baru ditolak")
	if got := lockFileBytes(t, r.dir); string(got) != string(before) {
		t.Errorf("lock file after the refusal = %s, before %s", got, before)
	}
	if got := r.d.GuardState(); !reflect.DeepEqual(got, guard) {
		t.Errorf("guard state after the refusal = %+v, before %+v", got, guard)
	}
	if n := r.peer.count(); n != 0 {
		t.Errorf("the refused lock read a peer %d times", n)
	}
	wantFlags(t, r.inst, "after the refusal", bothOn)

	// A lock-master lock has no candidate: no request renews it.
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: r.deadline}); err != nil {
		t.Fatal(err)
	}
	before = lockFileBytes(t, r.dir)
	for _, c := range []proto.PeerCred{other, guardCandidate} {
		wantRefused(t, "lock under a lock-master lock", lock(c), "server ini sudah dikunci untuk promosi",
			"kandidat "+mysql.CLILockCandidate, "kunci baru ditolak")
	}
	if got := lockFileBytes(t, r.dir); string(got) != string(before) {
		t.Errorf("lock-master lock after the refusals = %s, before %s", got, before)
	}
	wantFlags(t, r.inst, "under the lock-master lock", bothOn)
}

// TestLockRenewalFailedCheckLeavesStandingLock: a renewal whose check
// fails (the credential, the candidate not connected) or whose record
// cannot be written leaves the standing lock byte for byte, the master
// read-only and the guard as it was, and its answer says that the master
// stays locked, never that it is not locked.
func TestLockRenewalFailedCheckLeavesStandingLock(t *testing.T) {
	m := newLockedMaster(t)
	execOn(t, m.cand, "SET GLOBAL super_read_only = ON")
	key := "127.0.0.1:" + strconv.Itoa(m.cand.Port)
	t0 := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	now := t0
	m.r.d.Now = func() time.Time { return now }
	lock := func(c proto.PeerCred) proto.Response {
		return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: c, TimeoutSec: 600})
	}
	first := decode[proto.LockForPromoteResult](t, lock(m.cred))
	before, guard := lockFileBytes(t, m.dir), m.r.d.GuardState()
	until := first.Deadline.Format(time.RFC3339)
	now = first.Deadline.Add(time.Second) // the deadline has passed
	sent := recordFlagStatements(t)
	untouched := func(what string, resp proto.Response) {
		t.Helper()
		if resp.OK || resp.Error == nil {
			t.Fatalf("%s = %+v; want an error", what, resp)
		}
		msg := resp.Error.Message
		if strings.Contains(strings.ToLower(msg), "master tidak dikunci") {
			t.Errorf("%s says the master is not locked while the standing lock stands: %s", what, msg)
		}
		if !strings.Contains(msg, "master tetap dikunci") {
			t.Errorf("%s does not say the master stays locked: %s", what, msg)
		}
		if strings.Contains(msg, replPassword) {
			t.Errorf("%s shows the password: %s", what, msg)
		}
		if got := lockFileBytes(t, m.dir); string(got) != string(before) {
			t.Errorf("%s: lock file = %s, before %s", what, got, before)
		}
		if got := m.r.d.GuardState(); !reflect.DeepEqual(got, guard) {
			t.Errorf("%s: guard state = %+v, before %+v", what, got, guard)
		}
		wantFlags(t, m.master, what, bothOn)
		if got := sent(); len(got) != 0 {
			t.Errorf("%s sent flag statements %q", what, got)
		}
	}

	// The credential no longer logs in to the candidate.
	bad := m.cred
	bad.Password = "sandi-yang-salah"
	resp := lock(bad)
	wantRefused(t, "renewal with a refused credential", resp, key, "tidak bisa dibaca dengan akun replikasi", "sampai "+until, "tidak diperbarui")
	untouched("renewal with a refused credential", resp)

	// The lock record cannot be written: an error that is no refusal.
	release, err := mysql.HoldLockFlock(m.r.d.Pins())
	if err != nil {
		t.Fatal(err)
	}
	restore := mysql.SetLockFlockWait(200 * time.Millisecond)
	resp = lock(m.cred)
	restore()
	release()
	if resp.Error != nil && resp.Error.Code == proto.CodeBadParams {
		t.Errorf("renewal whose record could not be written answered bad_params: %s", resp.Error.Message)
	}
	untouched("renewal whose record could not be written", resp)

	// The candidate is not connected.
	execOn(t, m.cand, "STOP REPLICA")
	withDB(t, m.master, func(db *sql.DB) {
		deadline := time.Now().Add(time.Minute)
		for count(t, db, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") > 0 {
			if time.Now().After(deadline) {
				t.Fatal("dump thread never left")
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	resp = lock(m.cred)
	wantRefused(t, "renewal for a candidate that is not connected", resp, key, "tidak sedang tersambung ke master ini sebagai replika",
		"sampai "+until, "tidak diperbarui")
	untouched("renewal for a candidate that is not connected", resp)

	// Connected again, the renewal is taken.
	execOn(t, m.cand, "START REPLICA")
	withDB(t, m.master, func(db *sql.DB) { waitBinlogDump(t, db) })
	res := decode[proto.LockForPromoteResult](t, lock(m.cred))
	if want := now.Add(600 * time.Second); !res.Deadline.Equal(want) {
		t.Errorf("renewal deadline = %s, want %s", res.Deadline.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	wantFlags(t, m.master, "after the renewal", bothOn)
}

// TestRenewedLockKeptWhileCandidateHoldsOwnTransactions walks the agent
// commands of finding I-A on real servers. A candidate that holds a
// transaction of its own and is behind the locked master is refused by the
// promote with nothing changed; the unlock is refused and the guard keeps
// the lock past its deadline. A second mysql.lockForPromote for the
// candidate renews the lock, and the guard goes on keeping it while the
// candidate holds its transaction. Once the candidate caught up, the
// promote opens it, and the old master's guard, armed by the renewal,
// quarantines the old master under it.
func TestRenewedLockKeptWhileCandidateHoldsOwnTransactions(t *testing.T) {
	r := newPromoteRig(t)
	mdir := pinDir(t, "master", "")
	mr := newPinRig(t, r.master.Host(), mdir)
	ev := &eventLog{}
	mr.d.Events = ev
	ev.flush = mr.d.FlushEvents
	t0 := time.Now().UTC().Truncate(time.Second)
	now := t0
	mr.d.Now = func() time.Time { return now }
	cand := proto.PeerCred{Host: "127.0.0.1", Port: r.replica.Port, User: "dbpanel_repl", Password: replPassword}
	key := "127.0.0.1:" + strconv.Itoa(r.replica.Port)
	lock := func() proto.Response {
		return mr.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600})
	}
	unlock := func() proto.Response {
		return mr.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand})
	}
	tick := func(at time.Time) {
		t.Helper()
		if err := mr.d.GuardTick(context.Background(), at); err != nil {
			t.Fatalf("GuardTick(%s): %v", at.Format(time.TimeOnly), err)
		}
	}
	wantKept := func(when string, deadline time.Time) {
		t.Helper()
		wantFlags(t, r.master, when, bothOn)
		if l, ok, err := mr.d.Pins().ReadLock(); err != nil || !ok || l.Candidate != key || !l.Deadline.Equal(deadline) {
			t.Fatalf("%s: lock = %+v, %v, %v; want it kept for %s until %s", when, l, ok, err, key, deadline.Format(time.RFC3339))
		}
		if got := pinFile(t, mdir, mysql.RoleFile); got != "master" {
			t.Fatalf("%s: role pin = %q, want master", when, got)
		}
	}
	promote := func() proto.JobDone {
		p := r.params(proto.PromotePlanned)
		left := 600
		p.LockRemainingSec = &left
		return r.run(p)
	}

	// The candidate stops applying and the master takes one more write
	// before it is locked: the candidate is behind, its receiver connected.
	execAll(t, r.rdb, "STOP REPLICA SQL_THREAD")
	execAll(t, r.mdb, "INSERT INTO toko.t VALUES (1)")
	waitBinlogDump(t, r.mdb)
	first := decode[proto.LockForPromoteResult](t, lock())
	// Applications wrote to the candidate while it was open; it is locked
	// fully again.
	execAll(t, r.rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "INSERT INTO toko.t VALUES (500)",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")

	// The promote is refused with nothing changed.
	d := promote()
	if d.OK || !strings.Contains(d.Error, "belum menerapkan semua transaksi") || !strings.Contains(d.Error, "Jangan buka kunci master lama") {
		t.Fatalf("promote on a candidate with its own transaction that is behind = ok %v, %q", d.OK, d.Error)
	}
	// The unlock is refused: the lock and its record stay.
	wantRefused(t, "unlock while the candidate holds its own transaction", unlock(), key, r.replicaServerID, "Ulangi", "kunci tidak dibuka")
	// Past the deadline the guard keeps the lock.
	tick(first.Deadline)
	tick(first.Deadline.Add(lockGrace))
	wantKept("past the first deadline", first.Deadline)
	if e := ev.lockEvent(t, 0); e.Action != "kept" || !strings.Contains(e.Reason, r.replicaServerID) {
		t.Errorf("event past the first deadline = %+v; want kept for the candidate's own transaction", e)
	}

	// Locking again for the same candidate renews the standing lock.
	now = first.Deadline.Add(2 * lockGrace)
	res := decode[proto.LockForPromoteResult](t, lock())
	renewed := now.Add(600 * time.Second)
	if !res.Deadline.Equal(renewed) {
		t.Fatalf("renewal deadline = %s, want %s", res.Deadline.Format(time.RFC3339), renewed.Format(time.RFC3339))
	}
	wantKept("after the renewal", renewed)

	// The guard still keeps the renewed lock, and says so at once.
	tick(renewed)
	tick(renewed.Add(lockGrace))
	tick(renewed.Add(2 * lockGrace))
	wantKept("past the renewed deadline", renewed)
	if n := len(ev.all()); n != 2 {
		t.Fatalf("%d events, want 2 (a kept lock reported for each record)", n)
	}
	if e := ev.lockEvent(t, 1); e.Action != "kept" || !strings.Contains(e.Reason, r.replicaServerID) || !strings.Contains(e.Reason, "Ulangi") {
		t.Errorf("event past the renewed deadline = %+v; want kept for the candidate's own transaction", e)
	}
	wantRefused(t, "unlock under the renewed lock", unlock(), key, r.replicaServerID, "kunci tidak dibuka")
	wantKept("after the refused unlock", renewed)

	// The candidate catches up; the promote opens it as the master in fact.
	execAll(t, r.rdb, "START REPLICA SQL_THREAD")
	deadline := time.Now().Add(time.Minute)
	for count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id = 1") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the candidate never caught up")
		}
		time.Sleep(200 * time.Millisecond)
	}
	d = promote()
	if !d.OK {
		t.Fatalf("promote on the caught-up candidate = %q; want writes opened", d.Error)
	}
	if got := promoteResult(t, d); got.Mode != proto.PromotePlanned {
		t.Errorf("promote result = %+v", got)
	}
	wantFlags(t, r.replica, "after the promote", bothOff)
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("candidate role pin = %q, want master", got)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id IN (1, 500)"); n != 2 {
		t.Errorf("the new master holds %d of the two rows", n)
	}

	// The old master's guard reads the candidate with the account the
	// renewal gave it and quarantines the old master under its successor.
	tick(renewed.Add(2*lockGrace + mysql.LockRecheck))
	wantFlags(t, r.master, "after the guard found the new master", bothOn)
	if role, src := pinFile(t, mdir, mysql.RoleFile), pinFile(t, mdir, mysql.SourceFile); role != "quarantined" || src != key {
		t.Errorf("old master pins = %q, %q; want quarantined under %s", role, src, key)
	}
}

// TestLockRenewalFailureNeverRemovesLock: once a renewal writes, no
// failure removes the lock, opens MySQL or answers bad_params. A record
// that was replaced before its write failed leaves no grace of the old
// record behind; a lock statement that fails leaves the renewed record in
// place (a first lock removes its file there), and the guard sends the
// statements again at its next round.
func TestLockRenewalFailureNeverRemovesLock(t *testing.T) {
	m := newLockedMaster(t)
	execOn(t, m.cand, "SET GLOBAL super_read_only = ON")
	key := "127.0.0.1:" + strconv.Itoa(m.cand.Port)
	t0 := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	now := t0
	m.r.d.Now = func() time.Time { return now }
	lock := func() proto.Response {
		return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	}
	wantStands := func(what string, resp proto.Response, deadline time.Time) {
		t.Helper()
		if resp.OK || resp.Error == nil {
			t.Fatalf("%s = %+v; want an error", what, resp)
		}
		if resp.Error.Code == proto.CodeBadParams {
			t.Errorf("%s answered bad_params after the record was written: %s", what, resp.Error.Message)
		}
		if msg := resp.Error.Message; strings.Contains(strings.ToLower(msg), "master tidak dikunci") || !strings.Contains(msg, "tetap terpasang") {
			t.Errorf("%s: %s; want a text that says the lock stays", what, msg)
		}
		if l, ok, err := m.r.d.Pins().ReadLock(); err != nil || !ok || l.Candidate != key || !l.Deadline.Equal(deadline) {
			t.Errorf("%s: lock = %+v, %v, %v; want it standing for %s until %s", what, l, ok, err, key, deadline.Format(time.RFC3339))
		}
		wantFlags(t, m.master, what, bothOn)
	}
	first := decode[proto.LockForPromoteResult](t, lock())
	// The guard's grace runs under the first deadline.
	now = first.Deadline.Add(time.Second)
	if err := m.r.d.GuardTick(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if g := m.r.d.GuardState(); g.GraceAt.IsZero() {
		t.Fatalf("guard state at the deadline = %+v; want the grace started", g)
	}

	// The record is replaced, then its write reports a failure.
	refusal := &commands.ParamError{Msg: "a refusal-shaped cause"}
	restore := mysql.SetRenewLock(func(p *mysql.Pins, l mysql.PromoteLock) (mysql.PromoteLock, bool, error) {
		if _, _, err := p.RenewLock(l); err != nil {
			return mysql.PromoteLock{}, false, err
		}
		return mysql.PromoteLock{}, false, fmt.Errorf("written, then: %w", refusal)
	})
	now = first.Deadline.Add(10 * time.Second)
	second := now.Add(600 * time.Second)
	resp := lock()
	restore()
	wantStands("renewal whose write failed after writing", resp, second)
	if g := m.r.d.GuardState(); !g.GraceAt.IsZero() || !g.NextRead.IsZero() || g.Cred == nil {
		t.Errorf("guard state after that renewal = %+v; want no grace left from the old record, the account kept", g)
	}

	// The first lock statement fails: the renewed record is not removed.
	restore = mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: "SET PERSIST super_read_only = ON", err: refusal}
	})
	now = second.Add(time.Second)
	third := now.Add(600 * time.Second)
	resp = lock()
	wantStands("renewal whose lock statement failed", resp, third)
	// The guard's next round sends the lock statements again, even with
	// the flags found off meanwhile.
	restore()
	sent := recordFlagStatements(t)
	if err := m.r.d.GuardTick(context.Background(), now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !slices.Equal(got, []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"}) {
		t.Errorf("flag statements of the guard's next round = %q; want the two lock statements", got)
	}
	wantFlags(t, m.master, "after the guard's next round", bothOn)
}

// TestRenewLockKeepsWhatTheStandingLockHeld: Pins.RenewLock replaces the
// lock of the same candidate and drops nothing the guard waits for: the
// deadline is the later one, the list is both lists, and the address the
// candidate was read at before stays listed when it was matched at another
// one. A lock for another candidate, a lock-master lock, and a lock file
// another writer holds are left as they are; with no lock, the new one is
// written as a first lock.
func TestRenewLockKeepsWhatTheStandingLockHeld(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	t1 := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	standing := mysql.PromoteLock{Candidate: "db2.example:3306", Addr: "10.0.0.2", Deadline: t1,
		Readable: []string{"10.0.0.3:3306", "10.0.0.4:3306"}}
	if err := p.WriteLock(standing); err != nil {
		t.Fatal(err)
	}
	same := func(what string, got mysql.PromoteLock, renewed bool, err error, want mysql.PromoteLock, wantRenewed bool) {
		t.Helper()
		disk, ok, derr := p.ReadLock()
		for _, l := range []mysql.PromoteLock{got, disk} {
			if err != nil || derr != nil || !ok || renewed != wantRenewed || l.Candidate != want.Candidate || l.Addr != want.Addr ||
				!l.Deadline.Equal(want.Deadline) || !slices.Equal(l.Readable, want.Readable) {
				t.Fatalf("%s: returned %+v (renewed %v, %v), on disk %+v (%v, %v); want %+v, renewed %v",
					what, got, renewed, err, disk, ok, derr, want, wantRenewed)
			}
		}
	}

	// A later deadline, the candidate matched at another address, another list.
	later := mysql.PromoteLock{Candidate: "DB2.example:3306", Addr: "10.0.0.22", Deadline: t1.Add(30 * time.Minute),
		Readable: []string{"10.0.0.4:3306", "10.0.0.5:3306"}}
	got, renewed, err := p.RenewLock(later)
	want := later
	want.Readable = []string{"10.0.0.2:3306", "10.0.0.3:3306", "10.0.0.4:3306", "10.0.0.5:3306"}
	same("renewal", got, renewed, err, want, true)

	// An earlier deadline and a shorter list take nothing away.
	earlier := mysql.PromoteLock{Candidate: "db2.example:3306", Addr: "10.0.0.22", Deadline: t1}
	got, renewed, err = p.RenewLock(earlier)
	want.Candidate = earlier.Candidate
	same("renewal with an earlier deadline", got, renewed, err, want, true)

	// Another candidate, a lock-master lock, a held flock: nothing is written.
	before := pinFile(t, dir, mysql.LockFile)
	if _, _, err := p.RenewLock(mysql.PromoteLock{Candidate: "db9.example:3306", Deadline: t1.Add(time.Hour)}); err == nil {
		t.Error("RenewLock replaced the lock of another candidate")
	}
	release, err := mysql.HoldLockFlock(mustPins(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	restore := mysql.SetLockFlockWait(200 * time.Millisecond)
	if _, _, err := p.RenewLock(later); err == nil {
		t.Error("RenewLock succeeded while another holder had the flock")
	}
	restore()
	release()
	if got := pinFile(t, dir, mysql.LockFile); got != before {
		t.Errorf("lock file after the refused renewals = %s, want %s", got, before)
	}
	if err := p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: t1}); err != nil {
		t.Fatal(err)
	}
	before = pinFile(t, dir, mysql.LockFile)
	for _, c := range []string{later.Candidate, mysql.CLILockCandidate} {
		if _, _, err := p.RenewLock(mysql.PromoteLock{Candidate: c, Deadline: t1.Add(time.Hour)}); err == nil {
			t.Errorf("RenewLock for %q replaced a lock-master lock", c)
		}
	}
	if got := pinFile(t, dir, mysql.LockFile); got != before {
		t.Errorf("lock-master lock after the refused renewals = %s, want %s", got, before)
	}

	// No lock any more: written as it is, and not a renewal.
	if err := p.ClearLock(); err != nil {
		t.Fatal(err)
	}
	got, renewed, err = p.RenewLock(later)
	same("renewal without a standing lock", got, renewed, err, later, false)
}
