package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

var (
	_ monitor.PromoteGuard = (*mysql.Driver)(nil)
	_ mysql.Emitter        = (*eventLog)(nil)
)

// eventLog records the events a driver emits. While offline an Emit is
// refused (the panel not connected). flush, when set (the driver's
// FlushEvents), sends what the driver has queued before the log is read:
// the guard only queues its events, a sender delivers them.
type eventLog struct {
	mu      sync.Mutex
	evs     []proto.Event
	offline bool
	flush   func() bool
}

func (e *eventLog) Emit(ev proto.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.offline {
		return proto.ErrOffline
	}
	e.evs = append(e.evs, ev)
	return nil
}

// setOffline refuses every Emit while on.
func (e *eventLog) setOffline(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.offline = on
}

// all sends what the driver has queued (flush), then is what reached the
// log.
func (e *eventLog) all() []proto.Event {
	if e.flush != nil {
		e.flush()
	}
	return e.delivered()
}

// delivered is what has reached the log so far, without sending what the
// driver has queued.
func (e *eventLog) delivered() []proto.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]proto.Event(nil), e.evs...)
}

// payload is event i's payload as a map.
func (e *eventLog) payload(t *testing.T, i int) map[string]string {
	t.Helper()
	evs := e.all()
	if i >= len(evs) {
		t.Fatalf("event %d of %d", i, len(evs))
	}
	var m map[string]string
	if err := json.Unmarshal(evs[i].Payload, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// fakePeer answers ReadPeer with state and counts the reads.
type fakePeer struct {
	mu    sync.Mutex
	state mysql.PeerState
	reads int
	creds []proto.PeerCred
	// at answers for one host:port instead of state.
	at map[string]mysql.PeerState
}

// setAt makes the peer at key (host:port) answer st.
func (f *fakePeer) setAt(key string, st mysql.PeerState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at == nil {
		f.at = map[string]mysql.PeerState{}
	}
	f.at[key] = st
}

func (f *fakePeer) set(st mysql.PeerState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = st
}

func (f *fakePeer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakePeer) read(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.creds = append(f.creds, c)
	if st, ok := f.at[net.JoinHostPort(c.Host, strconv.Itoa(c.Port))]; ok {
		return st
	}
	return f.state
}

// guardCandidate is the candidate of the guard tests: an address nothing
// answers on; the fake peer stands in for it.
var guardCandidate = proto.PeerCred{Host: "10.9.9.9", Port: 3306, User: "dbpanel_cek", Password: replPassword}

const guardCandidateKey = "10.9.9.9:3306"

// lockRig is a pinned master under a promote lock for candidate, whose
// guard reads the candidate through a fake peer.
type lockRig struct {
	*pinRig
	inst     *testmysql.Instance
	db       *sql.DB
	dir      string
	ev       *eventLog
	peer     *fakePeer
	deadline time.Time
	uuid     string
	// leaseConn is the connection id of the lease session the rig took last.
	leaseConn uint64
}

func newLockRig(t *testing.T, candidate string) *lockRig {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "master", "")
	r := &lockRig{pinRig: newPinRig(t, inst.Host(), dir), inst: inst, db: rootDB(t, inst), dir: dir,
		ev: &eventLog{}, peer: &fakePeer{}, deadline: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	r.d.Events = r.ev
	r.ev.flush = r.d.FlushEvents
	t.Cleanup(mysql.SetReadPeer(r.peer.read))
	// Nine transactions of its own, so that the fake candidates' sets
	// (this server's uuid:1-3, :1-9) hold nothing this master lacks: the
	// guard keeps the lock for a candidate with transactions of its own.
	execAll(t, r.db, "CREATE DATABASE lockrig", "CREATE TABLE lockrig.t (id INT PRIMARY KEY)")
	for i := 1; i <= 7; i++ {
		execAll(t, r.db, fmt.Sprintf("INSERT INTO lockrig.t VALUES (%d)", i))
	}
	execAll(t, r.db, "SET PERSIST super_read_only = ON")
	// The lock is the one lockForPromote of this version writes: ClaimRule 1
	// and the lease session this agent holds for its nonce (spec 6.1, 6.3), so
	// that the opening paths judge it as they judge a real one (claimGate).
	// Tests that stand for an older agent's lock write their own.
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: candidate, Deadline: r.deadline, Nonce: rigNonce, ClaimRule: 1}); err != nil {
		t.Fatal(err)
	}
	r.takeRigLease()
	if candidate == guardCandidateKey {
		r.d.ArmGuard(guardCandidate)
	}
	if err := r.db.QueryRow("SELECT @@global.server_uuid").Scan(&r.uuid); err != nil {
		t.Fatal(err)
	}
	return r
}

// rigNonce is the nonce of the lock newLockRig writes.
const rigNonce = "0123456789abcdef"

// takeRigLease gives the rig's driver the lease session for rigNonce, as
// lockForPromote does, and drops it when the test ends.
func (r *lockRig) takeRigLease() {
	r.t.Helper()
	if r.d.LeaseFor(rigNonce) != nil {
		return // a case that opened nothing left the lease held
	}
	s, err := mysql.OpenLease(context.Background(), r.inst.Host(), rigNonce)
	if err != nil {
		r.t.Fatal(err)
	}
	r.d.SetLease(s)
	r.leaseConn = s.ConnID
	r.t.Cleanup(r.d.DropLease)
}

// asReplica gives inst, a real candidate standing for a replica of the
// rig's master, the master's transactions, as such a replica holds them:
// the guard and mysql.unlockPromote take an empty candidate set for
// unknown and keep the lock.
func (r *lockRig) asReplica(inst *testmysql.Instance) {
	r.t.Helper()
	set := strings.ReplaceAll(gtidExecuted(r.t, r.db), "\n", "")
	execAll(r.t, rootDB(r.t, inst), "SET GLOBAL gtid_purged = '"+set+"'")
}

// tick runs the guard at deadline+after.
func (r *lockRig) tick(after time.Duration) {
	r.t.Helper()
	if err := r.d.GuardTick(context.Background(), r.deadline.Add(after)); err != nil {
		r.t.Fatalf("GuardTick(+%v): %v", after, err)
	}
}

// readOnly is the server's super_read_only and read_only.
func readOnly(t *testing.T, db *sql.DB) (sro, ro bool) {
	t.Helper()
	if err := db.QueryRow("SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
		t.Fatal(err)
	}
	return sro, ro
}

// persisted is the PERSISTed value of name, "" when none.
func persisted(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var v string
	err := db.QueryRow("SELECT VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME = ?", name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (r *lockRig) wantLocked(when string) {
	r.t.Helper()
	if sro, ro := readOnly(r.t, r.db); !sro || !ro {
		r.t.Errorf("%s: super_read_only=%v read_only=%v, want both ON", when, sro, ro)
	}
	if got := pinFile(r.t, r.dir, mysql.LockFile); got == "" {
		r.t.Errorf("%s: lock file gone", when)
	}
	if got := pinFile(r.t, r.dir, mysql.RoleFile); got != "master" {
		r.t.Errorf("%s: role pin = %q, want master", when, got)
	}
}

func (r *lockRig) wantEvents(types ...string) {
	r.t.Helper()
	var got []string
	for _, ev := range r.ev.all() {
		got = append(got, ev.Type)
	}
	if strings.Join(got, ",") != strings.Join(types, ",") {
		r.t.Errorf("events = %v, want %v", got, types)
	}
}

// TestLockRequiresConnectedCandidate: the lock is refused while the
// candidate has no Binlog Dump thread on the master, and for an address
// that is not the replica's; with the replica connected it is taken,
// PERSISTed, and unlockPromote (the candidate is still a replica, read
// through the real ReadPeer) opens it again.
func TestLockRequiresConnectedCandidate(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	// The candidate takes the replication account too (the lock logs in
	// to it before locking).
	candReplUser(t, replica)
	mdb := rootDB(t, master)
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
	key := "127.0.0.1:" + strconv.Itoa(replica.Port)
	p := proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}

	resp := r.dispatch("mysql.lockForPromote", p)
	if resp.OK || !strings.Contains(resp.Error.Message, key) {
		t.Fatalf("lock without a connected candidate = %+v", resp)
	}
	if strings.Contains(resp.Error.Message, replPassword) {
		t.Errorf("error shows the password: %s", resp.Error.Message)
	}
	for _, sec := range []int{59, 3601} {
		bad := p
		bad.TimeoutSec = sec
		if resp := r.dispatch("mysql.lockForPromote", bad); resp.OK || resp.Error.Code != proto.CodeBadParams {
			t.Errorf("lock with timeout %d = %+v", sec, resp)
		}
	}
	if sro, _ := readOnly(t, mdb); sro || pinFile(t, dir, mysql.LockFile) != "" {
		t.Fatalf("refused lock left super_read_only=%v, lock file %q", sro, pinFile(t, dir, mysql.LockFile))
	}

	follow(t, master, replica)
	deadline := time.Now().Add(time.Minute)
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
	other := p
	other.Candidate.Host = "127.0.0.2"
	if resp := r.dispatch("mysql.lockForPromote", other); resp.OK || !strings.Contains(resp.Error.Message, "127.0.0.2") {
		t.Fatalf("lock for an address no replica connects from = %+v", resp)
	}

	// The lock file is written first: when it cannot be, MySQL is not
	// locked.
	restore := mysql.SetWriteLock(func(*mysql.Pins, mysql.PromoteLock) error { return errors.New("disk penuh") })
	if resp := r.dispatch("mysql.lockForPromote", p); resp.OK || !strings.Contains(resp.Error.Message, "disk penuh") {
		t.Errorf("lock with a failing lock file = %+v", resp)
	}
	restore()
	if sro, _ := readOnly(t, mdb); sro || pinFile(t, dir, mysql.LockFile) != "" {
		t.Errorf("failed lock file write left super_read_only=%v, lock file %q", sro, pinFile(t, dir, mysql.LockFile))
	}
	// An account without SYSTEM_VARIABLES_ADMIN cannot write the lock
	// marker (its session sets are refused): P310 before the lock file,
	// the master not locked. The server refused the marker write before
	// any -u GRANT, so nothing of the attempt stands (ruling R288, A9): no
	// -u, no armed entry, no note, no lock file. The lock, lock refusal
	// and unlock below then run as for an operator who fixed the account.
	execAll(t, mdb, "CREATE USER 'adm'@'localhost' IDENTIFIED BY 'Adm-pw-1'", "GRANT PROCESS ON *.* TO 'adm'@'localhost'")
	weak := newPinRig(t, master.HostWith(&memCreds{p: proto.ConnectParams{User: "adm", Password: "Adm-pw-1"}}), dir)
	resp = weak.dispatch("mysql.lockForPromote", p)
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams ||
		!strings.HasPrefix(resp.Error.Message, "tanda kunci promote untuk kandidat "+key+" tidak bisa dipasang di MySQL server ini (") ||
		!strings.HasSuffix(resp.Error.Message, "); master tidak dikunci") {
		t.Errorf("lock with an account that cannot write the marker = %+v", resp)
	}
	if sro, _ := readOnly(t, mdb); sro || pinFile(t, dir, mysql.LockFile) != "" {
		t.Errorf("refused marker left super_read_only=%v, lock file %q", sro, pinFile(t, dir, mysql.LockFile))
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker after the refused lock = %+v, %v; want dbp-nobody (no -u)", mk, err)
	}
	if a := r.d.Pins().ReadArmed(); a.Err != nil || len(a.Entries) != 0 {
		t.Errorf("armed record after the refused lock = %+v, want empty", a)
	}
	if n, stands := readNote(t, dir); stands {
		t.Errorf("note after the refused lock = %+v, want none", n)
	}

	var uuid string
	if err := mdb.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	lockedAt := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return lockedAt.Add(400 * time.Millisecond) }
	res := decode[proto.LockForPromoteResult](t, r.dispatch("mysql.lockForPromote", p))
	if !res.LockedAt.Equal(lockedAt) || !res.Deadline.Equal(lockedAt.Add(600*time.Second)) {
		t.Errorf("locked at %v, deadline %v; want %v and 10 minutes later", res.LockedAt, res.Deadline, lockedAt)
	}
	if res.ServerUUID != uuid || res.GTIDExecuted != gtidExecuted(t, mdb) || res.GTIDExecuted == "" {
		t.Errorf("result = %+v; want uuid %s, executed %q", res, uuid, gtidExecuted(t, mdb))
	}
	if sro, ro := readOnly(t, mdb); !sro || !ro {
		t.Errorf("after lock: super_read_only=%v read_only=%v", sro, ro)
	}
	if s, ro := persisted(t, mdb, "super_read_only"), persisted(t, mdb, "read_only"); s != "ON" || ro != "ON" {
		t.Errorf("persisted after lock: super_read_only=%q read_only=%q, want ON, ON", s, ro)
	}
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil || !ok || l.Candidate != key || !l.Deadline.Equal(res.Deadline) {
		t.Errorf("lock file = %+v, %v, %v", l, ok, err)
	}
	if resp := r.dispatch("mysql.lockForPromote", p); resp.OK || !strings.Contains(resp.Error.Message, "dikunci") {
		t.Errorf("second lock = %+v", resp)
	}
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); resp.OK {
		t.Error("setReadOnly{off} accepted under the lock")
	}

	// The candidate is still a replica: unlockPromote opens the master.
	execAll(t, rootDB(t, replica), "SET GLOBAL super_read_only = ON")
	if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand}); !resp.OK {
		t.Fatalf("unlockPromote = %+v", resp.Error)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("after unlock: super_read_only=%v read_only=%v", sro, ro)
	}
	if s, ro := persisted(t, mdb, "super_read_only"), persisted(t, mdb, "read_only"); s != "OFF" || ro != "OFF" {
		t.Errorf("persisted after unlock: super_read_only=%q read_only=%q, want OFF, OFF", s, ro)
	}
	if got := pinFile(t, dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after unlock = %q", got)
	}

}

// TestGuardQuarantinesWhenCandidateIsMaster: nothing happens before the
// deadline; a writable candidate without this server's transactions is
// not taken for its successor (the lock stays); once the candidate is
// writable and holds them, the server quarantines itself under it.
func TestGuardQuarantinesWhenCandidateIsMaster(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-3", ServerUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
	r.tick(-time.Second)
	if n := r.peer.count(); n != 0 {
		t.Fatalf("peer read %d times before the deadline", n)
	}
	r.wantLocked("before the deadline")

	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-9"})
	r.tick(0)
	r.wantLocked("candidate writable without this server's transactions")
	r.wantEvents(proto.EventLockExpired)
	if a := r.ev.payload(t, 0)["action"]; a != "kept" {
		t.Errorf("lockExpired action = %q, want kept", a)
	}

	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-9,\n" + r.uuid + ":1-3"})
	r.tick(30 * time.Second)
	r.wantLocked("half a minute later (no read yet)")
	r.tick(time.Minute)
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("quarantined: super_read_only=%v read_only=%v", sro, ro)
	}
	if persisted(t, r.db, "super_read_only") != "ON" || persisted(t, r.db, "read_only") != "ON" {
		t.Errorf("quarantined: persisted super_read_only=%q read_only=%q",
			persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"))
	}
	if role, src := pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.SourceFile); role != "quarantined" || src != guardCandidateKey {
		t.Errorf("pins = %q, %q; want quarantined, %s", role, src, guardCandidateKey)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after quarantine = %q", got)
	}
	r.wantEvents(proto.EventLockExpired, proto.EventQuarantined)
	if src := r.ev.payload(t, 1)["new_source"]; src != guardCandidateKey {
		t.Errorf("quarantined event new_source = %q", src)
	}
	if p := r.peer.creds[len(r.peer.creds)-1]; p != guardCandidate {
		t.Errorf("peer read with %+v", p)
	}
	n := r.peer.count()
	r.tick(time.Hour)
	if r.peer.count() != n || len(r.ev.all()) != 2 {
		t.Error("guard still acts after the quarantine")
	}
}

// TestGuardUnlocksAfterGraceWhenStillReplica: a read-only candidate at
// the deadline starts a 60 s grace; still read-only after it, the
// master is opened (read_only too) and the lock removed.
func TestGuardUnlocksAfterGraceWhenStillReplica(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(0)
	r.wantLocked("at the deadline")
	r.tick(45 * time.Second)
	r.wantLocked("during the grace")
	if n := r.peer.count(); n != 1 {
		t.Errorf("peer read %d times during the grace, want 1", n)
	}
	r.wantEvents()
	r.tick(60 * time.Second)
	// The two reads of the grace, and one more under the master's unlock
	// sign right before it opens.
	if n := r.peer.count(); n != 3 {
		t.Errorf("peer read %d times, want 3", n)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("after the grace: super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
	if s, ro := persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"); s != "OFF" || ro != "OFF" {
		t.Errorf("persisted after unlock: super_read_only=%q read_only=%q, want OFF, OFF", s, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after unlock = %q", got)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin after unlock = %q", got)
	}
	r.wantEvents(proto.EventLockExpired)
	if m := r.ev.payload(t, 0); m["action"] != "unlocked" || m["candidate"] != guardCandidateKey {
		t.Errorf("lockExpired payload = %v", m)
	}
}

// TestGuardKeepsLockWhenUnreachable: an unreachable candidate keeps the
// lock; it is read again every minute, and "kept" is reported once, then
// at most once an hour. A candidate that turns read-only during the grace
// is not opened on until it was read-only at both reads.
func TestGuardKeepsLockWhenUnreachable(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Err: "dial tcp 10.9.9.9:3306: i/o timeout"})
	r.tick(0)
	r.wantLocked("unreachable at the deadline")
	r.wantEvents(proto.EventLockExpired)
	if a := r.ev.payload(t, 0)["action"]; a != "kept" {
		t.Errorf("action = %q, want kept", a)
	}
	for s := 15; s < 60; s += 15 {
		r.tick(time.Duration(s) * time.Second)
	}
	if n := r.peer.count(); n != 1 {
		t.Errorf("peer read %d times in the first minute, want 1", n)
	}
	for m := 1; m < 60; m++ {
		r.tick(time.Duration(m) * time.Minute)
	}
	if n := r.peer.count(); n != 60 {
		t.Errorf("peer read %d times in an hour, want 60", n)
	}
	r.wantEvents(proto.EventLockExpired)
	r.tick(time.Hour)
	r.wantEvents(proto.EventLockExpired, proto.EventLockExpired)
	r.wantLocked("an hour later")

	// Read-only once, then unreachable again: the grace starts over.
	replica := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	r.peer.set(replica)
	r.tick(time.Hour + time.Minute)
	r.peer.set(mysql.PeerState{Err: "unreachable"})
	r.tick(time.Hour + 2*time.Minute)
	r.peer.set(replica)
	r.tick(time.Hour + 3*time.Minute)
	r.wantLocked("read-only once after unreachable")
	r.tick(time.Hour + 4*time.Minute)
	if sro, _ := readOnly(t, r.db); sro {
		t.Error("not opened after two read-only reads a minute apart")
	}
}

// TestGuardKeepsLockWithoutCandidateAccount: after an agent restart the
// candidate's account (never stored) is gone: the guard cannot check the
// candidate and keeps the lock.
func TestGuardKeepsLockWithoutCandidateAccount(t *testing.T) {
	r := newLockRig(t, "10.9.9.8:3306")
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true})
	r.tick(0)
	r.tick(2 * time.Minute)
	if n := r.peer.count(); n != 0 {
		t.Errorf("peer read %d times without an account", n)
	}
	r.wantLocked("without the candidate's account")
	r.wantEvents(proto.EventLockExpired)
	if a := r.ev.payload(t, 0)["action"]; a != "kept" {
		t.Errorf("action = %q, want kept", a)
	}
}

// TestGuardIgnoresCLILock: a lock-master lock has no candidate; the guard
// never reads a peer, opens or quarantines under it.
func TestGuardIgnoresCLILock(t *testing.T) {
	r := newLockRig(t, mysql.CLILockCandidate)
	r.d.ArmGuard(guardCandidate)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true})
	for _, after := range []time.Duration{0, time.Minute, 2 * time.Minute, 48 * time.Hour} {
		r.tick(after)
	}
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1"})
	r.tick(49 * time.Hour)
	if n := r.peer.count(); n != 0 {
		t.Errorf("peer read %d times under a cli lock", n)
	}
	r.wantLocked("cli lock")
	r.wantEvents()
	resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	if resp.OK || !strings.Contains(resp.Error.Message, "unlock-master") {
		t.Errorf("unlockPromote under a cli lock = %+v", resp)
	}
	r.wantLocked("unlockPromote under a cli lock")
}

// TestUnlockPromoteRefusedWhenCandidateWritable: unlockPromote opens the
// master only while the lock's own candidate is reachable and read-only.
func TestUnlockPromoteRefusedWhenCandidateWritable(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	unlock := func(c proto.PeerCred) proto.Response {
		return r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: c})
	}
	other := guardCandidate
	other.Host = "10.9.9.7"
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true})
	if resp := unlock(other); resp.OK || !strings.Contains(resp.Error.Message, guardCandidateKey) {
		t.Errorf("unlock naming another candidate = %+v", resp)
	}
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1"})
	if resp := unlock(guardCandidate); resp.OK || !strings.Contains(resp.Error.Message, guardCandidateKey) {
		t.Errorf("unlock while the candidate is writable = %+v", resp)
	}
	r.wantLocked("candidate writable")
	r.peer.set(mysql.PeerState{Err: "unreachable"})
	if resp := unlock(guardCandidate); resp.OK {
		t.Errorf("unlock while the candidate is unreachable = %+v", resp)
	}
	r.wantLocked("candidate unreachable")
	if resp := unlock(guardCandidate); resp.OK || strings.Contains(resp.Error.Message, replPassword) {
		t.Errorf("unlock error = %+v", resp.Error)
	}

	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	if resp := unlock(guardCandidate); !resp.OK {
		t.Fatalf("unlock with a read-only candidate = %+v", resp.Error)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("after unlock: super_read_only=%v read_only=%v", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after unlock = %q", got)
	}
	if resp := unlock(guardCandidate); resp.OK {
		t.Error("unlock without a lock accepted")
	}
}

// TestLockReappliedAfterRestart: the lock survives a MySQL restart
// (PERSIST), and while the lock file exists on a master the guard puts
// super_read_only back on before anything else, even before the deadline.
func TestLockReappliedAfterRestart(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.tick(-10 * time.Minute)
	r.inst.Restart(t)
	r.wantLocked("after a restart")
	// A persisted value lost behind the agent's back.
	execAll(t, r.db, "RESET PERSIST super_read_only", "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	r.tick(-9 * time.Minute)
	r.wantLocked("after the guard's check")
	if s, ro := persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"); s != "ON" || ro != "ON" {
		t.Errorf("persisted: super_read_only=%q read_only=%q, want ON, ON", s, ro)
	}
	if n := r.peer.count(); n != 0 {
		t.Errorf("peer read %d times before the deadline", n)
	}
	r.wantEvents()
}

// TestLockRecordsMatchedAddress: a candidate named by a host with several
// addresses is locked for the one a Binlog Dump thread comes from; the
// lock records it, and the guard, unlockPromote and quarantine read the
// candidate at that address only (the name kept for TLS), never at the
// other one. A quarantine pins the name and records the address.
func TestLockRecordsMatchedAddress(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	mdb := rootDB(t, master)
	execAll(t, mdb, "CREATE DATABASE toko")
	follow(t, master, replica)
	deadline := time.Now().Add(time.Minute)
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
	dns := fakeDNS{
		fwd: map[string][]string{
			"cand.example":  {"6.6.6.6", "127.0.0.1"},
			"other.example": {"6.6.6.6"},
			"localhost":     {"127.0.0.1"},
		},
		rev: map[string][]string{"127.0.0.1": {"localhost"}, "6.6.6.6": {"localhost"}},
	}
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	peer := &fakePeer{}
	t.Cleanup(mysql.SetReadPeer(peer.read))
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	ev := &eventLog{}
	r.d.Events = ev
	ev.flush = r.d.FlushEvents
	r.d.SeenPath = filepath.Join(t.TempDir(), "replicas-seen") // none: the lock is what counts
	lockedAt := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	r.d.Now = func() time.Time { return lockedAt }
	cand := proto.PeerCred{Host: "cand.example", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
	key := "cand.example:" + strconv.Itoa(replica.Port)

	// A name whose only address is not a replica's (its PTR is a lie).
	other := cand
	other.Host = "other.example"
	wantRefused(t, "lock for a name with no replica address", r.dispatch("mysql.lockForPromote",
		proto.LockForPromoteParams{Candidate: other, TimeoutSec: 600}), "tidak sedang tersambung")

	wantAt := func(what string) {
		t.Helper()
		for _, c := range peer.creds {
			if c.Host != "127.0.0.1" || c.ServerName != "cand.example" {
				t.Errorf("%s: candidate read at %q (name %q), want 127.0.0.1 (cand.example)", what, c.Host, c.ServerName)
			}
		}
	}
	// The candidate does not take the credential (another password):
	// refused before anything is locked.
	peer.set(mysql.PeerState{Err: "Error 1045: Access denied for user 'dbpanel_cek'"})
	wantRefused(t, "lock with a credential the candidate refuses", r.dispatch("mysql.lockForPromote",
		proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}), "tidak bisa dibaca dengan login pemeriksaan")
	if sro, _ := readOnly(t, mdb); sro || pinFile(t, dir, mysql.LockFile) != "" {
		t.Fatalf("refused lock left super_read_only=%v, lock file %q", sro, pinFile(t, dir, mysql.LockFile))
	}
	peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, ServerUUID: "0a1b2c3d-4e5f-6789-abcd-ef0123456789"})
	decode[proto.LockForPromoteResult](t, r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}))
	// The replica's processlist name is a recorded host too: the lock
	// reads it as another replica, at its address (R-202), the name kept
	// for the certificate check.
	peer.creds = slices.DeleteFunc(peer.creds, func(c proto.PeerCred) bool { return c.Host == "127.0.0.1" && c.ServerName == "localhost" })
	wantAt("lockForPromote")
	peer.creds, peer.reads = nil, 0
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil || !ok || l.Candidate != key || l.Addr != "127.0.0.1" {
		t.Fatalf("lock = %+v, %v, %v; want candidate %s at 127.0.0.1", l, ok, err, key)
	}

	// unlockPromote: writable candidate, refused; read at the address.
	var uuid string
	if err := mdb.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1"})
	if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand}); resp.OK {
		t.Error("unlockPromote with a writable candidate accepted")
	}
	wantAt("unlockPromote")

	// The guard past the deadline: writable without this server's
	// transactions, kept; read at the address.
	if err := r.d.GuardTick(context.Background(), lockedAt.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if peer.count() != 2 {
		t.Errorf("candidate read %d times, want 2", peer.count())
	}
	wantAt("guard")

	// Quarantine on the lock's path: read at the address, pinned at it.
	peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: uuid + ":1-5"})
	res := decode[proto.QuarantineResult](t, r.dispatch("mysql.quarantine", proto.QuarantineParams{NewMaster: cand}))
	if !res.Applied {
		t.Errorf("quarantine = %+v", res)
	}
	wantAt("quarantine")
	if role, src, addr := pinFile(t, dir, mysql.RoleFile), pinFile(t, dir, mysql.SourceFile), pinFile(t, dir, mysql.SourceAddrFile); role != "quarantined" || src != key || addr != "127.0.0.1" {
		t.Errorf("pins = %q, %q, addr %q; want quarantined, %s at 127.0.0.1", role, src, addr, key)
	}
	evs := ev.all()
	if len(evs) == 0 || evs[len(evs)-1].Type != proto.EventQuarantined || ev.payload(t, len(evs)-1)["new_source"] != key {
		t.Errorf("events = %+v; want monitor.quarantined naming %s", evs, key)
	}
	// Asked again under the name: the same server (the name resolves to
	// the pinned address).
	if res := decode[proto.QuarantineResult](t, r.dispatch("mysql.quarantine", proto.QuarantineParams{NewMaster: cand})); !res.Already {
		t.Errorf("quarantine again = %+v, want already", res)
	}
}

// TestGuardChecksListedReplicasBeforeUnlock (SEC-66, R-033): with the
// candidate read-only at both reads, the guard reads every replica the lock
// lists as readable when it was set, with the lock's account, before it
// opens the master. A writable replica without this server's transactions
// does not stop the unlock; one that is writable and holds them (a replica
// promoted in an emergency while the lock stood) quarantines this server
// under it.
func TestGuardChecksListedReplicasBeforeUnlock(t *testing.T) {
	// The other replica, a real MySQL, listed by the address and port it
	// was read at when the lock was set.
	other := testmysql.Start(t, testmysql.Options{})
	replUser(t, other)
	odb := rootDB(t, other)
	key := "10.9.9.9:" + strconv.Itoa(other.Port)
	cand := guardCandidate
	cand.Port = other.Port
	want := "127.0.0.1:" + strconv.Itoa(other.Port)
	r := newLockRig(t, key)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: key, Deadline: r.deadline, Readable: []string{want}}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(vc(t, r.d.Host, cand))
	// The candidate (fake) stays a read-only replica; anything else is
	// read for real.
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	var mu sync.Mutex
	var otherReads []mysql.PeerState
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		if c.Host == "10.9.9.9" {
			return r.peer.read(ctx, c, timeout)
		}
		st := mysql.ReadPeer(ctx, c, timeout)
		mu.Lock()
		otherReads = append(otherReads, st)
		mu.Unlock()
		return st
	}))
	reads := func() []mysql.PeerState {
		mu.Lock()
		defer mu.Unlock()
		return append([]mysql.PeerState(nil), otherReads...)
	}

	// Writable, but none of this server's transactions: unlocked.
	r.tick(0)
	if n := len(reads()); n != 0 {
		t.Fatalf("other replica read %d times at the first read of the candidate, want 0", n)
	}
	r.tick(time.Minute)
	// Once before the master's unlock sign is taken and once under it.
	if got := reads(); len(got) != 2 || !got[0].Reachable || got[0].SuperReadOnly || !got[1].Reachable || got[1].SuperReadOnly {
		t.Fatalf("other replica reads = %+v, want two writable", got)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("other replica writable without this server's transactions: super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	r.wantEvents(proto.EventLockExpired)
	if a := r.ev.payload(t, 0)["action"]; a != "unlocked" {
		t.Errorf("lockExpired action = %q, want unlocked", a)
	}

	// Lock again; the other replica now holds this server's transactions
	// and takes writes: quarantined under it, never opened.
	execAll(t, r.db, "SET PERSIST super_read_only = ON")
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: key, Deadline: r.deadline, Readable: []string{want}}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(vc(t, r.d.Host, cand))
	execAll(t, odb, resetStatement(t, odb), "SET GLOBAL gtid_purged = '"+r.uuid+":1-3'")
	r.tick(0)
	r.tick(time.Minute)
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("quarantined: super_read_only=%v read_only=%v", sro, ro)
	}
	if persisted(t, r.db, "super_read_only") != "ON" || persisted(t, r.db, "read_only") != "ON" {
		t.Errorf("quarantined: persisted super_read_only=%q read_only=%q",
			persisted(t, r.db, "super_read_only"), persisted(t, r.db, "read_only"))
	}
	if role, src := pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.SourceFile); role != "quarantined" || src != want {
		t.Errorf("pins = %q, %q; want quarantined, %s", role, src, want)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after quarantine = %q", got)
	}
	r.wantEvents(proto.EventLockExpired, proto.EventQuarantined)
	if src := r.ev.payload(t, 1)["new_source"]; src != want {
		t.Errorf("quarantined event new_source = %q, want %s", src, want)
	}
}

// TestGuardTickSkipsWhileBusy (SEC-69): while a promote command holds the
// lock (a repoint probing its old source), the guard's tick returns at
// once without reading anything; the next tick does its work.
func TestGuardTickSkipsWhileBusy(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	release := r.d.HoldPromoteMu()
	done := make(chan error, 1)
	go func() { done <- r.d.GuardTick(context.Background(), r.deadline) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("GuardTick while busy: %v", err)
		}
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("GuardTick waited for the promote lock")
	}
	release()
	if n := r.peer.count(); n != 0 {
		t.Errorf("busy tick read the candidate %d times", n)
	}
	r.tick(0)
	if n := r.peer.count(); n != 1 {
		t.Errorf("tick after the command read the candidate %d times, want 1", n)
	}
}

// TestLockForPromoteRecordsCandidate: with nothing recorded yet and no
// monitor tick, a successful lockForPromote has put the candidate's host
// and port in the seen files; a refused lock records nothing, and a failing
// record (an unusable seen directory) never fails the lock. The address the
// candidate was matched at is recorded even when its Binlog Dump thread is
// gone by the time the replicas are recorded.
func TestLockForPromoteRecordsCandidate(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master)
	replUser(t, replica)
	mdb := rootDB(t, master)
	follow(t, master, replica)
	deadline := time.Now().Add(time.Minute)
	for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var host string
	if err := mdb.QueryRow(`SELECT HOST FROM information_schema.PROCESSLIST WHERE COMMAND LIKE 'Binlog Dump%'`).Scan(&host); err != nil {
		t.Fatal(err)
	}
	host = mysql.HostWithoutPort(host)
	cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: replPassword}
	p := proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600}

	// A record that cannot be written does not fail the lock.
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.d.SeenPath = filepath.Join(blocker, "sub", "replicas-seen")
	decode[proto.LockForPromoteResult](t, r.dispatch("mysql.lockForPromote", p))
	if _, ok, _ := r.d.Pins().ReadLock(); !ok {
		t.Fatal("no lock file after a lock whose record failed")
	}

	seenDir := t.TempDir()
	dir2 := pinDir(t, "master", "")
	r2 := newPinRig(t, master.Host(), dir2)
	r2.d.SeenPath = filepath.Join(seenDir, "replicas-seen")
	if ok, err := mysql.ReplicaSeen(r2.d.SeenPath, host); ok || err != nil {
		t.Fatalf("host seen before the lock: %v, %v", ok, err)
	}
	// A port recorded earlier: the master's own, where the replication
	// account logs in too, so 127.0.0.1 at it reads as another replica.
	if err := mysql.RecordReplicaPortsSeen(filepath.Join(seenDir, "replica-ports-seen"), []int{master.Port}, time.Now()); err != nil {
		t.Fatal(err)
	}
	execAll(t, mdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	// Each rig is the same server's agent: the armed record of the lock
	// before goes with it (ruling R284 invariant A), else its -u reads as
	// armed by no one and is noted.
	copyArmed := func(from, to string) {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(from, mysql.ArmedMarkerFile)); err == nil {
			if err := os.WriteFile(filepath.Join(to, mysql.ArmedMarkerFile), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	copyArmed(dir, dir2)
	decode[proto.LockForPromoteResult](t, r2.dispatch("mysql.lockForPromote", p))
	if ok, err := mysql.ReplicaSeen(r2.d.SeenPath, host); !ok || err != nil {
		t.Errorf("ReplicaSeen(%q) after the lock = %v, %v; want true", host, ok, err)
	}
	ports, err := mysql.ReadSeenPorts(filepath.Join(seenDir, "replica-ports-seen"))
	if err != nil || ports[replica.Port].IsZero() {
		t.Errorf("ports after the lock = %v, %v; want %d", ports, err, replica.Port)
	}
	// The lock lists what was readable: the recorded host at the recorded
	// port, never the candidate at its own port.
	readableAt := "127.0.0.1:" + strconv.Itoa(master.Port)
	candAt := "127.0.0.1:" + strconv.Itoa(replica.Port)
	if l, ok, err := r2.d.Pins().ReadLock(); !ok || err != nil || !slices.Contains(l.Readable, readableAt) || slices.Contains(l.Readable, candAt) {
		t.Errorf("lock = %+v, %v, %v; want readable to hold %s and not %s", l, ok, err, readableAt, candAt)
	}

	// The command's context ends while the other replicas are read: the
	// lock is refused and no lock file is left.
	dir4 := pinDir(t, "master", "")
	copyArmed(dir2, dir4)
	r4 := newPinRig(t, master.Host(), dir4)
	r4.d.SeenPath = filepath.Join(seenDir, "replicas-seen")
	cctx, ccancel := context.WithCancel(context.Background())
	defer ccancel()
	restore := mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		if c.Port == master.Port {
			ccancel()
		}
		return mysql.ReadPeer(ctx, c, timeout)
	})
	resp := r4.reg.Dispatch(cctx, proto.Request{ID: "1", Cmd: "mysql.lockForPromote", Params: mustJSON(t, verified(t, r4.d.Host, p))})
	restore()
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "belum selesai dibaca") {
		t.Errorf("lock whose replica reads were cut short = %+v, want refused", resp)
	}
	if got := pinFile(t, dir4, mysql.LockFile); got != "" {
		t.Errorf("refused lock left lock file %q", got)
	}

	// The candidate's Binlog Dump thread drops after it was matched and
	// before the replicas are recorded: the address it was matched at is
	// recorded all the same.
	dir3 := pinDir(t, "master", "")
	// The lock before ended as an opening ends it: dbp-nobody replaces its
	// -u, so no armed entry goes with this rig.
	if err := r2.d.RealMarkPromote(context.Background(), mdb, "dbp-nobody"); err != nil {
		t.Fatal(err)
	}
	execAll(t, mdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	r3 := newPinRig(t, master.Host(), dir3)
	r3.d.SeenPath = filepath.Join(t.TempDir(), "replicas-seen")
	rdb := rootDB(t, replica)
	t.Cleanup(mysql.SetBeforeLockRecord(func() {
		execAll(t, rdb, "STOP REPLICA")
		deadline := time.Now().Add(time.Minute)
		for count(t, mdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") > 0 {
			if time.Now().After(deadline) {
				t.Fatal("dump thread never left")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}))
	decode[proto.LockForPromoteResult](t, r3.dispatch("mysql.lockForPromote", p))
	if ok, err := mysql.ReplicaSeen(r3.d.SeenPath, "127.0.0.1"); !ok || err != nil {
		t.Errorf("candidate address seen after its dump thread dropped = %v, %v; want true", ok, err)
	}
}

// lockEvent is event i as a lockExpired payload.
func (e *eventLog) lockEvent(t *testing.T, i int) proto.LockExpiredEvent {
	t.Helper()
	evs := e.all()
	if i >= len(evs) || evs[i].Type != proto.EventLockExpired {
		t.Fatalf("event %d of %v is not %s", i, evs, proto.EventLockExpired)
	}
	var ev proto.LockExpiredEvent
	if err := json.Unmarshal(evs[i].Payload, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// countingReadPeer makes the driver read peers for real and counts the
// reads; it returns the count.
func countingReadPeer(t *testing.T) func() int {
	var mu sync.Mutex
	n := 0
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		mu.Lock()
		n++
		mu.Unlock()
		return mysql.ReadPeer(ctx, c, timeout)
	}))
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// TestLockKeptWhileListedReplicaDownThenOpens (spec 5.10): a replica that
// was readable when the lock was set and is down at the deadline keeps the
// lock, reported once with its host:port; the guard does not read again
// before the recheck, and opens the master once the replica answers
// read-only again (two candidate reads a grace apart, as always).
func TestLockKeptWhileListedReplicaDownThenOpens(t *testing.T) {
	b := testmysql.Start(t, testmysql.Options{})
	c := testmysql.Start(t, testmysql.Options{})
	candReplUser(t, b)
	candReplUser(t, c)
	execAll(t, rootDB(t, b), "SET PERSIST super_read_only = ON")
	execAll(t, rootDB(t, c), "SET PERSIST super_read_only = ON")
	keyB := "127.0.0.1:" + strconv.Itoa(b.Port)
	keyC := "127.0.0.1:" + strconv.Itoa(c.Port)
	r := newLockRig(t, keyB)
	r.asReplica(b)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: keyB, Deadline: r.deadline, Readable: []string{keyC}}); err != nil {
		t.Fatal(err)
	}
	testmysql.WithPanelCert(t, c, "127.0.0.1")
	r.d.ArmGuard(vc(t, r.d.Host, proto.PeerCred{Host: "127.0.0.1", Port: b.Port, User: "dbpanel_cek", Password: replPassword}))
	reads := countingReadPeer(t)

	r.tick(0)
	c.Stop(t)
	r.tick(lockGrace)
	r.wantLocked("listed replica down")
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || strings.Join(ev.Hosts, ",") != keyC {
		t.Errorf("lockExpired = %+v, want kept with hosts [%s]", ev, keyC)
	}
	n := reads()
	r.tick(lockGrace + 30*time.Second)
	if got := reads(); got != n {
		t.Errorf("%d reads 30 s after the lock was kept, want none", got-n)
	}
	r.wantEvents(proto.EventLockExpired)

	c.Restart(t)
	r.tick(lockGrace + time.Minute)
	r.wantLocked("first read after the recheck")
	r.tick(lockGrace + time.Minute + lockGrace)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("listed replica back read-only: super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after the unlock = %q", got)
	}
	r.wantEvents(proto.EventLockExpired, proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 1); ev.Action != "unlocked" {
		t.Errorf("second lockExpired = %+v, want unlocked", ev)
	}
}

// TestKeptHostsReportedAtOnceAfterAnotherKeepReason (FR-3): the lock was
// kept first because the candidate did not answer; a minute later the
// candidate reads read-only but a listed replica does not: the kept
// event that names that replica is sent at once, not an hour after the
// first. A change of the unreadable set is reported at once too
// (TestKeptHostsChangeReported); an unchanged set waits for the hour.
func TestKeptHostsReportedAtOnceAfterAnotherKeepReason(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	const a, b = "10.9.9.7:3306", "10.9.9.8:3306"
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{a, b}}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(guardCandidate)
	r.peer.set(mysql.PeerState{Err: "dial tcp 10.9.9.9:3306: i/o timeout"})
	r.tick(0)
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || len(ev.Hosts) != 0 {
		t.Fatalf("first lockExpired = %+v, want kept without hosts", ev)
	}

	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.peer.setAt(a, mysql.PeerState{Err: "dial tcp 10.9.9.7:3306: i/o timeout"})
	r.tick(time.Minute)
	r.tick(time.Minute + lockGrace)
	r.wantLocked("listed replica unreadable")
	r.wantEvents(proto.EventLockExpired, proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 1); ev.Action != "kept" || strings.Join(ev.Hosts, ",") != a {
		t.Fatalf("second lockExpired = %+v, want kept with hosts [%s]", ev, a)
	}

	t.Run("TestKeptHostsChangeReported", func(t *testing.T) {
		// The same set a recheck later: nothing new within the hour.
		r.tick(2*time.Minute + lockGrace)
		r.tick(3*time.Minute + lockGrace)
		r.wantEvents(proto.EventLockExpired, proto.EventLockExpired)
		// A second replica stops answering: reported at once.
		r.peer.setAt(b, mysql.PeerState{Err: "dial tcp 10.9.9.8:3306: i/o timeout"})
		r.tick(4*time.Minute + lockGrace)
		r.tick(5*time.Minute + lockGrace)
		r.wantEvents(proto.EventLockExpired, proto.EventLockExpired, proto.EventLockExpired)
		if ev := r.ev.lockEvent(t, 2); strings.Join(ev.Hosts, ",") != a+","+b {
			t.Errorf("third lockExpired = %+v, want kept with hosts [%s %s]", ev, a, b)
		}
	})
}

// lockGrace is the guard's grace between two read-only reads.
const lockGrace = proto.PromoteLockGrace

// TestPartialReplicaUnreadableAtLockDoesNotHoldLock (spec 5.10): a replica
// the candidate's account cannot log in to (a partial replica) is not
// readable when the lock is set, so it is not listed and the lock opens at
// its deadline as before.
func TestPartialReplicaUnreadableAtLockDoesNotHoldLock(t *testing.T) {
	b := testmysql.Start(t, testmysql.Options{})
	c := testmysql.Start(t, testmysql.Options{}) // no dbpanel_cek
	candReplUser(t, b)
	execAll(t, rootDB(t, b), "SET GLOBAL super_read_only = ON")
	keyB := "127.0.0.1:" + strconv.Itoa(b.Port)
	cand := proto.PeerCred{Host: "127.0.0.1", Port: b.Port, User: "dbpanel_cek", Password: replPassword}
	r := newLockRig(t, keyB)
	r.asReplica(b)
	countingReadPeer(t)
	// c's certificate is good: its login is what fails.
	cand = vc(t, r.d.Host, cand)
	testmysql.WithPanelCert(t, c, "127.0.0.1")
	list, _ := mysql.ReadableAtLock(context.Background(), cand, "127.0.0.1", b.Port, []string{"127.0.0.1"}, []int{c.Port})
	if len(list) != 0 {
		t.Fatalf("readable at lock = %v, want none (the partial replica cannot be read)", list)
	}
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: keyB, Deadline: r.deadline, Readable: list}); err != nil {
		t.Fatal(err)
	}
	r.d.ArmGuard(cand)
	r.tick(0)
	r.tick(lockGrace)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "unlocked" {
		t.Errorf("lockExpired = %+v, want unlocked", ev)
	}
}

// TestReadableAtLockParallel: every recorded host is read at the
// candidate's port and every recorded port (the candidate itself only at
// its own port is skipped), at most MaxPeerReads at once: 20 reads of 5 s
// each take two rounds, not 100 s. Only the readable ones are listed,
// sorted.
func TestReadableAtLockParallel(t *testing.T) {
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	tried := map[string]bool{}
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, timeout time.Duration) mysql.PeerState {
		key := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
		mu.Lock()
		tried[key] = true
		inFlight++
		maxInFlight = max(maxInFlight, inFlight)
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return mysql.PeerState{Err: ctx.Err().Error()}
		}
		if c.Host == "10.0.0.1" || c.ServerName != "" {
			return mysql.PeerState{Err: "refused"}
		}
		return mysql.PeerState{Reachable: true, SuperReadOnly: true}
	}))
	cand := proto.PeerCred{Host: "db-b.example", Port: 3306, User: "dbpanel_cek", Password: replPassword}
	hosts := []string{"10.0.0.7", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5", "10.0.0.6", "10.0.0.1"}
	start := time.Now()
	got, _ := mysql.ReadableAtLock(context.Background(), cand, "10.0.0.7", 3306, hosts, []int{3308, 3307, 3306})
	if el := time.Since(start); el >= 15*time.Second {
		t.Errorf("ReadableAtLock took %v, want < 15 s (parallel)", el)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tried) != 20 {
		t.Errorf("tried %d peers, want 20: %v", len(tried), tried)
	}
	if tried["10.0.0.7:3306"] {
		t.Error("the candidate was read at its own port")
	}
	for _, k := range []string{"10.0.0.2:3306", "10.0.0.2:3307", "10.0.0.2:3308", "10.0.0.7:3307"} {
		if !tried[k] {
			t.Errorf("%s not tried", k)
		}
	}
	if maxInFlight > mysql.MaxPeerReads {
		t.Errorf("%d reads at once, want at most %d", maxInFlight, mysql.MaxPeerReads)
	}
	var want []string
	for _, h := range []string{"10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5", "10.0.0.6", "10.0.0.7"} {
		for _, p := range []string{"3306", "3307", "3308"} {
			if h == "10.0.0.7" && p == "3306" {
				continue
			}
			want = append(want, h+":"+p)
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("readable = %v, want %v", got, want)
	}
}

// switchDNS is a resolver whose answers a test changes midway; it counts
// the lookups of each name.
type switchDNS struct {
	mu      sync.Mutex
	dns     fakeDNS
	lookups map[string]int
}

func (s *switchDNS) set(fwd map[string][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dns = fakeDNS{fwd: fwd}
}

func (s *switchDNS) ip(ctx context.Context, host string) ([]net.IP, error) {
	s.mu.Lock()
	if s.lookups == nil {
		s.lookups = map[string]int{}
	}
	s.lookups[strings.ToLower(host)]++
	dns := s.dns
	s.mu.Unlock()
	return dns.ip(ctx, host)
}

func (s *switchDNS) addr(context.Context, string) ([]string, error) { return nil, nil }

func (s *switchDNS) count(host string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookups[host]
}

// TestLockRecordsAnsweringAddress (R-202): at lock time each listed name
// is resolved once and read at each of its addresses, the name kept for
// the certificate check; the address that answered is recorded. A name
// that is an IP address is recorded as itself, without a lookup.
func TestLockRecordsAnsweringAddress(t *testing.T) {
	dns := &switchDNS{}
	dns.set(map[string][]string{"db-c.example": {"10.0.0.5", "10.0.0.6"}})
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	peer := &fakePeer{}
	peer.setAt("10.0.0.6:3306", mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true})
	peer.setAt("10.0.0.8:3306", mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true})
	peer.set(mysql.PeerState{Err: "dial tcp: i/o timeout"})
	t.Cleanup(mysql.SetReadPeer(peer.read))
	list, at := mysql.ReadableAtLock(context.Background(), guardCandidate, "10.9.9.9", 3306, []string{"db-c.example", "10.0.0.8"}, nil)
	if want := "10.0.0.8:3306,db-c.example:3306"; strings.Join(list, ",") != want {
		t.Errorf("readable = %v, want %s", list, want)
	}
	if want := map[string]string{"db-c.example:3306": "10.0.0.6", "10.0.0.8:3306": "10.0.0.8"}; !maps.Equal(at, want) {
		t.Errorf("recorded addresses = %v, want %v", at, want)
	}
	if n := dns.count("db-c.example"); n != 1 {
		t.Errorf("db-c.example looked up %d times, want once", n)
	}
	if n := dns.count("10.0.0.8"); n != 0 {
		t.Errorf("an IP address was looked up %d times", n)
	}
	var got []string
	for _, c := range peer.creds {
		got = append(got, c.Host+"/"+c.ServerName)
	}
	slices.Sort(got)
	if want := "10.0.0.5/db-c.example,10.0.0.6/db-c.example,10.0.0.8/"; strings.Join(got, ",") != want {
		t.Errorf("reads (address/name) = %v, want %s", got, want)
	}
}

// TestListedReplicaReadAtRecordedAddress (R-202): a listed replica is
// read, by the guard and by mysql.unlockPromote, at the address recorded
// when the lock was set, never at what its name resolves to later (here a
// decoy that would answer as a promoted master): the master opens on the
// replica's read-only answer at the recorded address.
func TestListedReplicaReadAtRecordedAddress(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	dns := &switchDNS{}
	dns.set(map[string][]string{"db-c.example": {"10.0.0.5"}})
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	const key = "db-c.example:3306"
	replica := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	r.peer.setAt(guardCandidateKey, replica)
	r.peer.setAt("10.0.0.5:3306", replica)
	// Anything else answers as the master that took over from this one.
	r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-9"})
	list, at := mysql.ReadableAtLock(context.Background(), guardCandidate, "10.9.9.9", 3306, []string{"db-c.example"}, nil)
	if strings.Join(list, ",") != key || at[key] != "10.0.0.5" {
		t.Fatalf("readable at lock = %v at %v, want %s at 10.0.0.5", list, at, key)
	}
	lock := mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: list, ReadableAt: at}
	if err := r.d.Pins().WriteLock(lock); err != nil {
		t.Fatal(err)
	}
	// From now on the name answers the decoy.
	dns.set(map[string][]string{"db-c.example": {"10.6.6.6"}})
	lookups := dns.count("db-c.example")
	wantListedAtA := func(what string) {
		t.Helper()
		r.peer.mu.Lock()
		defer r.peer.mu.Unlock()
		n := 0
		for _, c := range r.peer.creds {
			if c.Host == "10.9.9.9" {
				continue
			}
			n++
			if c.Host != "10.0.0.5" || c.ServerName != "db-c.example" || c.Port != 3306 {
				t.Errorf("%s: listed replica read at %s:%d (name %q), want 10.0.0.5:3306 (db-c.example)", what, c.Host, c.Port, c.ServerName)
			}
		}
		if n == 0 {
			t.Errorf("%s: the listed replica was not read", what)
		}
		r.peer.creds = nil
	}
	r.peer.creds = nil

	r.tick(0)
	r.tick(lockGrace)
	wantListedAtA("guard")
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("guard: super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "unlocked" {
		t.Errorf("lockExpired = %+v, want unlocked", ev)
	}

	execAll(t, r.db, "SET PERSIST super_read_only = ON")
	if err := r.d.Pins().WriteLock(lock); err != nil {
		t.Fatal(err)
	}
	// The opening above released the lease with its lock: the second lock has
	// a lease of its own, as lockForPromote would take.
	r.takeRigLease()
	if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
		t.Fatalf("unlockPromote = %+v", resp)
	}
	wantListedAtA("unlockPromote")
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("unlockPromote: super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role = %q, want master (the decoy never read)", got)
	}
	if n := dns.count("db-c.example"); n != lookups {
		t.Errorf("db-c.example looked up %d times after the lock was set", n-lookups)
	}
}

// TestOldLockFileReadByName (R-202): a lock file without recorded
// addresses (an older agent's) is read as before: each listed replica by
// its name, no address substituted.
func TestOldLockFileReadByName(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	const key = "db-c.example:3306"
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{key}}); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); strings.Contains(got, "readable_at") {
		t.Fatalf("lock file = %s, want an older agent's (no readable_at)", got)
	}
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(0)
	r.tick(lockGrace)
	var listed []proto.PeerCred
	for _, c := range r.peer.creds {
		if c.Host != "10.9.9.9" {
			listed = append(listed, c)
		}
	}
	// Read before the master's unlock sign is taken, and again under it.
	if len(listed) != 2 || listed[0].Host != "db-c.example" || listed[0].ServerName != "" ||
		listed[1].Host != "db-c.example" || listed[1].ServerName != "" {
		t.Errorf("listed replica reads = %+v, want two by the name db-c.example", listed)
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
}

// TestGuardKeepsLockWhenRecordedAddressSilent (R-202): a listed replica
// that does not answer at its recorded address cannot be read, whatever
// its name answers now (a decoy reading read-only): the guard keeps the
// lock with the Critical event naming the entry, and mysql.unlockPromote
// refuses naming it.
func TestGuardKeepsLockWhenRecordedAddressSilent(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	dns := &switchDNS{}
	dns.set(map[string][]string{"db-c.example": {"10.6.6.6"}})
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	const key = "db-c.example:3306"
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{key},
		ReadableAt: map[string]string{key: "10.0.0.5"}}); err != nil {
		t.Fatal(err)
	}
	// Everything reads read-only, the decoy and the name included; the
	// recorded address does not answer.
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.peer.setAt("10.0.0.5:3306", mysql.PeerState{Err: "dial tcp 10.0.0.5:3306: i/o timeout"})
	r.tick(0)
	r.tick(lockGrace)
	r.wantLocked("recorded address silent")
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "kept" || strings.Join(ev.Hosts, ",") != key {
		t.Errorf("lockExpired = %+v, want kept naming %s", ev, key)
	}
	if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); resp.OK || !strings.Contains(resp.Error.Message, key) {
		t.Errorf("unlockPromote with the recorded address silent = %+v", resp)
	}
	r.wantLocked("unlockPromote refused")
	for _, c := range r.peer.creds {
		if c.Host == "10.6.6.6" || c.Host == "db-c.example" {
			t.Errorf("listed replica read at %s (name %q), want only its recorded address", c.Host, c.ServerName)
		}
	}
}

// TestPromoteLockReadsListedReplicaByAddress (R-202, real MySQL): a lock
// over two running instances, the candidate b and a replica c listed by a
// name mapped to c's address at lock time. Later the name resolves
// nowhere; the guard reads c at the recorded address and opens the master.
// With certificate verification the dialled address is what is verified
// (R259): a certificate for c's address makes the listed name readable, a
// certificate for another address or from another CA does not.
func TestPromoteLockReadsListedReplicaByAddress(t *testing.T) {
	b := testmysql.Start(t, testmysql.Options{})
	c := testmysql.Start(t, testmysql.Options{})
	candReplUser(t, b)
	candReplUser(t, c)
	execAll(t, rootDB(t, b), "SET GLOBAL super_read_only = ON")
	execAll(t, rootDB(t, c), "SET GLOBAL super_read_only = ON")
	const name = "db-c.dbpanel.test"
	dns := &switchDNS{}
	dns.set(map[string][]string{name: {"127.0.0.1"}})
	t.Cleanup(mysql.SetResolver(dns.ip, dns.addr))
	keyB := "127.0.0.1:" + strconv.Itoa(b.Port)
	keyC := name + ":" + strconv.Itoa(c.Port)
	cand := proto.PeerCred{Host: "127.0.0.1", Port: b.Port, User: "dbpanel_cek", Password: replPassword}
	r := newLockRig(t, keyB)
	r.asReplica(b)
	cand = vc(t, r.d.Host, cand)
	testmysql.WithPanelCert(t, c, "127.0.0.1")
	var mu sync.Mutex
	var reads []proto.PeerCred
	var errs []string // the errors of the reads of c
	t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, pc proto.PeerCred, timeout time.Duration) mysql.PeerState {
		st := mysql.ReadPeer(ctx, pc, timeout)
		mu.Lock()
		reads = append(reads, pc)
		if pc.Port == c.Port && st.Err != "" {
			errs = append(errs, st.Err)
		}
		mu.Unlock()
		return st
	}))
	list, at := mysql.ReadableAtLock(context.Background(), cand, "127.0.0.1", b.Port, []string{name}, []int{c.Port})
	if !slices.Contains(list, keyC) || at[keyC] != "127.0.0.1" {
		t.Fatalf("readable at lock = %v at %v, want %s at 127.0.0.1", list, at, keyC)
	}
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: keyB, Deadline: r.deadline, Readable: list, ReadableAt: at}); err != nil {
		t.Fatal(err)
	}
	dns.set(nil) // the name resolves nowhere now
	mu.Lock()
	reads, errs = nil, nil
	mu.Unlock()
	r.d.ArmGuard(cand)
	r.tick(0)
	r.tick(lockGrace)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want unlocked (c read at its recorded address)", sro, ro)
	}
	r.wantEvents(proto.EventLockExpired)
	if ev := r.ev.lockEvent(t, 0); ev.Action != "unlocked" {
		t.Errorf("lockExpired = %+v, want unlocked", ev)
	}
	mu.Lock()
	sawC := false
	for _, pc := range reads {
		if pc.Port == c.Port {
			sawC = true
			if pc.Host != "127.0.0.1" || pc.ServerName != name {
				t.Errorf("c read at %q (name %q), want 127.0.0.1 (%s)", pc.Host, pc.ServerName, name)
			}
		}
	}
	mu.Unlock()
	if !sawC {
		t.Error("c was not read by the guard")
	}

	// Certificate verification (R259): a listed replica is identified by
	// the address that was dialled, not by the name it is listed under.
	// c serves a certificate for 127.0.0.1 only, and is read at 127.0.0.1:
	// readable under its name too, because the dialled address is in the
	// certificate. A certificate for another address, and one from another
	// CA for the right address, are refused.
	m := testMySQLCA(t)
	installCert(t, c, m)
	caPath := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caPath, m.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	vcand := cand
	vcand.Verify, vcand.SSLCA = true, caPath
	dns.set(map[string][]string{name: {"127.0.0.1"}})
	mu.Lock()
	errs = nil
	mu.Unlock()
	list, at = mysql.ReadableAtLock(context.Background(), vcand, "127.0.0.1", b.Port, []string{name}, []int{c.Port})
	if !slices.Contains(list, keyC) || at[keyC] != "127.0.0.1" {
		t.Errorf("verified read of %s at 127.0.0.1 with a certificate for 127.0.0.1: listed %v at %v, want it listed at 127.0.0.1", keyC, list, at)
	}
	mu.Lock()
	if len(errs) != 0 {
		t.Errorf("errors reading c with a certificate for the dialled address = %q, want none", errs)
	}
	mu.Unlock()
	list, _ = mysql.ReadableAtLock(context.Background(), vcand, "127.0.0.1", b.Port, []string{"127.0.0.1"}, []int{c.Port})
	if want := "127.0.0.1:" + strconv.Itoa(c.Port); !slices.Contains(list, want) {
		t.Errorf("verified read of %s = %v, want it listed", want, list)
	}

	refused := []struct {
		what string
		ca   *ca.MySQLCA // the CA that signs c's certificate
		host string      // the only address the certificate names
		why  string      // what the error says
	}{
		{"a panel certificate for another address only", m, "10.9.9.9", "tidak berlaku untuk alamat"},
		{"a certificate for the dialled address from another CA", testMySQLCA(t), "127.0.0.1", "unknown authority"},
	}
	for _, rc := range refused {
		certPEM, _, _ := requestCert(t, c, rc.ca, rc.host)
		decode[proto.TLSInstallResult](t, dispatch(t, c.Host(), "mysql.tlsInstall",
			proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(rc.ca.CAPEM()), VerifyHost: rc.host}))
		mu.Lock()
		errs = nil
		mu.Unlock()
		list, at = mysql.ReadableAtLock(context.Background(), vcand, "127.0.0.1", b.Port, []string{name}, []int{c.Port})
		if slices.Contains(list, keyC) {
			t.Errorf("verified read of %s with %s: listed (%v at %v), want refused", keyC, rc.what, list, at)
		}
		mu.Lock()
		if len(errs) != 1 || !strings.Contains(errs[0], "127.0.0.1:"+strconv.Itoa(c.Port)) || !strings.Contains(errs[0], rc.why) {
			t.Errorf("errors reading c with %s = %q, want one error at 127.0.0.1 saying %q", rc.what, errs, rc.why)
		}
		mu.Unlock()
	}
}

// TestUnlockUsesOwnContext: the tick's context ends as the last replica
// read returns; the master is opened all the same with the unlock's own
// context, never left half open.
func TestUnlockUsesOwnContext(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	const other = "10.9.9.8:3306"
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{other}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		if c.Host == "10.9.9.8" {
			defer cancel()
		}
		return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	}))
	r.tick(0)
	if err := r.d.GuardTick(ctx, r.deadline.Add(lockGrace)); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the listed replica was not read")
	}
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("super_read_only=%v read_only=%v, want unlocked", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want removed", got)
	}
	r.wantEvents(proto.EventLockExpired)
}

// TestLockRefusedWhenCandidateUnreadable (spec 5.4): a connected candidate
// the given credential cannot log in to refuses the lock at once:
// nothing is locked and no lock file is left.
func TestLockRefusedWhenCandidateUnreadable(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	replUser(t, master) // replicated to the candidate too
	mdb := rootDB(t, master)
	follow(t, master, replica)
	waitDumpThread(t, mdb)
	dir := pinDir(t, "master", "")
	r := newPinRig(t, master.Host(), dir)
	// A password the candidate refuses: it cannot be read with the account.
	const wrong = "sandi-yang-salah"
	cand := proto.PeerCred{Host: "127.0.0.1", Port: replica.Port, User: "dbpanel_cek", Password: wrong}
	resp := r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: cand, TimeoutSec: 600})
	wantRefused(t, "lock with an unreadable candidate", resp, "127.0.0.1:"+strconv.Itoa(replica.Port), "tidak bisa dibaca", "Master tidak dikunci")
	if resp.Error != nil && strings.Contains(resp.Error.Message, wrong) {
		t.Errorf("error shows the password: %s", resp.Error.Message)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("refused lock: super_read_only=%v read_only=%v", sro, ro)
	}
	if got := pinFile(t, dir, mysql.LockFile); got != "" {
		t.Errorf("refused lock left lock file %q", got)
	}
}

// waitDumpThread waits until a replica reads db's binary log.
func waitDumpThread(t *testing.T, db *sql.DB) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for count(t, db, "SELECT COUNT(*) FROM information_schema.processlist WHERE COMMAND IN ('Binlog Dump GTID', 'Binlog Dump')") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("replica never connected")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestGuardFaultWarningsLimited (FR-11): a guard warning that repeats every
// round while its fault lasts (here super_read_only turned off again and
// again under a promote lock) is logged at most once a minute; the lock
// is put back every round all the same.
func TestGuardFaultWarningsLimited(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	var logs syncBuffer
	r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	r.tick(-time.Hour)
	for i := 1; i <= 3; i++ {
		execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
		r.tick(-time.Hour + time.Duration(i)*5*time.Second)
		if sro, _ := readOnly(t, r.db); !sro {
			t.Fatalf("round %d: super_read_only not put back", i)
		}
	}
	if n := strings.Count(logs.String(), "super_read_only was off"); n != 1 {
		t.Errorf("warning logged %d times in three rounds, want 1:\n%s", n, logs.String())
	}
}

// syncBuffer is a bytes.Buffer safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestUnlockPromoteReadsListedReplicas (final review, Recommendation 4):
// the panel's rollback of a planned promote reads the replicas the lock
// lists, as the guard does: one that cannot be read keeps the lock; one
// that is a writable master holding this server's transactions (another
// replica promoted meanwhile) quarantines this server instead of opening
// it.
func TestUnlockPromoteReadsListedReplicas(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	const a = "10.9.9.7:3306"
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline, Readable: []string{a}}); err != nil {
		t.Fatal(err)
	}
	unlock := func() proto.Response {
		return r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	}
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.peer.setAt(a, mysql.PeerState{Err: "dial tcp 10.9.9.7:3306: i/o timeout"})
	if resp := unlock(); resp.OK || !strings.Contains(resp.Error.Message, a) {
		t.Fatalf("unlock with a listed replica unreadable = %+v", resp)
	}
	r.wantLocked("listed replica unreadable")

	r.peer.setAt(a, mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-9"})
	if resp := unlock(); resp.OK || !strings.Contains(resp.Error.Message, a) {
		t.Fatalf("unlock with a listed replica promoted = %+v", resp)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "quarantined" {
		t.Fatalf("role after the unlock found another master = %q, want quarantined", got)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("quarantined: super_read_only=%v read_only=%v", sro, ro)
	}
}

// failExec is an execer that answers err to the statement fail and sends
// every other one on.
type failExec struct {
	mysql.Execer
	fail string
	err  error
}

func (f failExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if q == f.fail {
		return nil, f.err
	}
	return f.Execer.ExecContext(ctx, q, args...)
}

// failFlagStatement makes the driver's lock and unlock paths fail the
// statement q with err, for the rest of the test.
func failFlagStatement(t *testing.T, q string, err error) {
	t.Helper()
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer { return failExec{Execer: e, fail: q, err: err} }))
}

// wantFlags fails unless inst runs and persists both flags as want.
func wantFlags(t *testing.T, inst *testmysql.Instance, what string, want runFlags) {
	t.Helper()
	s := readFlags(t, inst)
	if s.running() != want || s.PersistedRO != onOff(want.RO) || s.PersistedSRO != onOff(want.SRO) {
		t.Errorf("%s: %s; want running and persisted %s", what, s, want)
	}
}

// TestUnlockPathsPersistBothOff (R-188): every path that opens a master
// stores read_only=OFF and super_read_only=OFF, from a server that had
// both persisted ON (as a quarantine leaves them), so that no MySQL
// restart makes it read-only again.
func TestUnlockPathsPersistBothOff(t *testing.T) {
	// lockedRig is a lock rig with read_only persisted ON as well, the
	// candidate a read-only replica.
	lockedRig := func(t *testing.T) *lockRig {
		r := newLockRig(t, guardCandidateKey)
		execAll(t, r.db, "SET PERSIST read_only = ON")
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		wantFlags(t, r.inst, "before the unlock", bothOn)
		return r
	}
	rows := []struct {
		name string
		open func(t *testing.T) *testmysql.Instance
	}{
		{"unlockPromote", func(t *testing.T) *testmysql.Instance {
			r := lockedRig(t)
			if resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate}); !resp.OK {
				t.Fatalf("mysql.unlockPromote = %+v", resp.Error)
			}
			return r.inst
		}},
		{"guard at the deadline", func(t *testing.T) *testmysql.Instance {
			r := lockedRig(t)
			r.tick(0)
			r.tick(60 * time.Second)
			if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
				t.Fatalf("lock file after the guard's unlock = %q", got)
			}
			return r.inst
		}},
		{"setReadOnly(false)", func(t *testing.T) *testmysql.Instance {
			inst := testmysql.Start(t, testmysql.Options{})
			execOn(t, inst, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
			r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
			if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
				t.Fatalf("mysql.setReadOnly{on:false} = %+v", resp.Error)
			}
			return inst
		}},
		{"agent unlock-master", func(t *testing.T) *testmysql.Instance {
			r := lockedRig(t)
			cliAgentDir(t, r.dir, r.inst)
			runAgentCLI(t, r.inst, "unlock-master", "--ya", "--dir", r.dir)
			return r.inst
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			inst := row.open(t)
			wantFlags(t, inst, "after "+row.name, bothOff)
			inst.Restart(t)
			wantFlags(t, inst, "after a restart", bothOff)
		})
	}
}

// TestLockPathsPersistBothOn (R-188): every path that locks a master
// stores read_only=ON and super_read_only=ON, from a server that had
// both persisted OFF (as a promotion leaves them), so that no MySQL
// restart opens it whatever the option file says.
func TestLockPathsPersistBothOn(t *testing.T) {
	rows := []struct {
		name string
		lock func(t *testing.T) *testmysql.Instance
	}{
		{"lockForPromote", func(t *testing.T) *testmysql.Instance {
			m := newLockedMaster(t)
			execOn(t, m.master, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			m.lock(t)
			return m.master
		}},
		{"ensureLocked", func(t *testing.T) *testmysql.Instance {
			inst := testmysql.Start(t, testmysql.Options{})
			execOn(t, inst, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
				t.Fatalf("GuardTick: %v", err)
			}
			return inst
		}},
		{"agent lock-master", func(t *testing.T) *testmysql.Instance {
			inst, dir := cliMaster(t)
			execOn(t, inst, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			runAgentCLI(t, inst, "lock-master", "--dir", dir)
			return inst
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			inst := row.lock(t)
			wantFlags(t, inst, "after "+row.name, bothOn)
			inst.Restart(t)
			wantFlags(t, inst, "after a restart", bothOn)
		})
	}
}

// TestLockSecondStatementFailureStillLocks (spec 5.4 item 2): when
// SET PERSIST read_only = ON fails after super_read_only went on,
// lockForPromote answers that the lock is taken, keeps the lock file,
// and logs one warning: the master is locked, now and after a restart.
func TestLockSecondStatementFailureStillLocks(t *testing.T) {
	m := newLockedMaster(t)
	var logs syncBuffer
	m.r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	failFlagStatement(t, "SET PERSIST read_only = ON", errors.New("connection reset"))
	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	if !resp.OK {
		t.Fatalf("mysql.lockForPromote with its second statement failing = %+v; want the lock taken", resp.Error)
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got == "" {
		t.Error("lock file gone after a lock whose second statement failed")
	}
	if n := strings.Count(logs.String(), "read_only not persisted"); n != 1 {
		t.Errorf("warning logged %d times, want 1:\n%s", n, logs.String())
	}
	s := readFlags(t, m.master)
	if s.running() != bothOn || s.PersistedSRO != "ON" || s.PersistedRO == "ON" {
		t.Errorf("after the lock: %s; want running ON/ON, super_read_only persisted ON, read_only not", s)
	}
	if s := restartAndRead(t, m.master); s.running() != bothOn {
		t.Errorf("after a restart: %s; want running ON/ON", s)
	}
}

// TestOpenSecondStatementFailureKeepsLockFile (spec 5.4 item 2): when
// SET PERSIST read_only = OFF fails after super_read_only went off,
// unlockPromote answers an error and keeps the lock file, and the
// guard's next round puts super_read_only back on (fail closed).
func TestOpenSecondStatementFailureKeepsLockFile(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(-time.Hour) // the guard has seen MySQL up: the next round reads the flags
	failFlagStatement(t, "SET PERSIST read_only = OFF", errors.New("connection reset"))
	resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
	if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeBadParams {
		t.Fatalf("mysql.unlockPromote with its second statement failing = %+v; want an error that is not a refusal", resp)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got == "" {
		t.Fatal("lock file removed by an unlock that failed")
	}
	if sro, ro := readOnly(t, r.db); sro || !ro {
		t.Fatalf("after the failed unlock: super_read_only=%v read_only=%v; want OFF, ON", sro, ro)
	}
	r.tick(-time.Hour + 5*time.Second)
	r.wantLocked("after the guard's next round")
	wantFlags(t, r.inst, "after the guard's next round", bothOn)
}

// TestLockForPromoteNeverRefusesAfterLockWritten: the panel takes a
// bad_params answer to mysql.lockForPromote as "refused before the lock
// was written" (orchestrator lockRefused). Once the lock file is being
// written, or a lock statement was sent, no failure may answer
// bad_params, even one whose cause is a ParamError.
func TestLockForPromoteNeverRefusesAfterLockWritten(t *testing.T) {
	m := newLockedMaster(t)
	refusal := &commands.ParamError{Msg: "a refusal-shaped cause"}
	lock := func() proto.Response {
		return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	}
	wantNoRefusal := func(what string, resp proto.Response) {
		t.Helper()
		if resp.OK || resp.Error == nil {
			t.Fatalf("%s = %+v; want an error", what, resp)
		}
		if resp.Error.Code == proto.CodeBadParams {
			t.Errorf("%s answered bad_params (%q) after the lock was written", what, resp.Error.Message)
		}
	}

	restore := mysql.SetWriteLock(func(p *mysql.Pins, l mysql.PromoteLock) error {
		if err := p.WriteLock(l); err != nil {
			return err
		}
		return fmt.Errorf("written, then: %w", refusal)
	})
	wantNoRefusal("lock file write failing after writing", lock())
	restore()
	if err := m.r.d.Pins().ClearLock(); err != nil {
		t.Fatal(err)
	}

	restore = mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: "SET PERSIST super_read_only = ON", err: refusal}
	})
	wantNoRefusal("SET PERSIST super_read_only = ON failing", lock())
	restore()
	// No answer from MySQL: the statement may still be applied, so the
	// lock file stays (M-4, TestTakeLockKeepsFileAfterUnknownStatement).
	if got := pinFile(t, m.dir, mysql.LockFile); got == "" {
		t.Error("lock file removed after a first statement with an unknown outcome; want it kept")
	}
	if err := m.r.d.Pins().ClearLock(); err != nil {
		t.Fatal(err)
	}

	// A second statement failing is no failure at all: the lock is taken.
	restore = mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: "SET PERSIST read_only = ON", err: refusal}
	})
	defer restore()
	if resp := lock(); !resp.OK {
		t.Errorf("lock with SET PERSIST read_only = ON failing = %+v; want taken", resp.Error)
	}
}

// TestEnsureLockedRereadsLockFile (M-6): the guard reads the lock file
// again right before it locks MySQL and right before it opens it. An
// unlock-master that opened MySQL and removed the lock file after the
// round read it is not undone (the master stays writable, with no lock
// file); and a lock that replaced the round's one before the guard's open
// (unlock-master, then lock-master) is not opened or removed.
func TestEnsureLockedRereadsLockFile(t *testing.T) {
	t.Run("unlock-master before the lock", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		r.tick(-time.Hour) // the guard has seen MySQL up and locked
		r.wantLocked("before the race")
		var once sync.Once
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage != "lock-read" {
				return
			}
			once.Do(func() {
				// What unlock-master does: open MySQL, then remove the file.
				if err := mysql.CLIOpenWrites(context.Background(), r.db); err != nil {
					t.Error(err)
				}
				if err := r.d.Pins().ClearLock(); err != nil {
					t.Error(err)
				}
			})
		}))
		r.tick(-time.Hour + time.Second)
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("after unlock-master crossed the guard: super_read_only=%v read_only=%v, want both OFF", sro, ro)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
			t.Errorf("lock file = %q, want none", got)
		}
		r.tick(-time.Hour + 2*time.Second)
		if sro, ro := readOnly(t, r.db); sro || ro {
			t.Errorf("a round later: super_read_only=%v read_only=%v, want both OFF", sro, ro)
		}
	})

	t.Run("lock-master before the open", func(t *testing.T) {
		r := newLockRig(t, guardCandidateKey)
		r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
		r.tick(0)
		r.wantLocked("at the deadline")
		cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: r.deadline.Add(24 * time.Hour)}
		var once sync.Once
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage != "before-open" {
				return
			}
			once.Do(func() {
				// unlock-master, then lock-master, while the guard read the
				// candidate and the replicas.
				if err := mysql.CLIOpenWrites(context.Background(), r.db); err != nil {
					t.Error(err)
				}
				if err := r.d.Pins().ClearLock(); err != nil {
					t.Error(err)
				}
				if _, err := mysql.CLILockWrites(context.Background(), r.db); err != nil {
					t.Error(err)
				}
				if _, written, err := r.d.Pins().WriteLockIfNone(cli); err != nil || !written {
					t.Errorf("lock-master's lock: written %v, %v", written, err)
				}
			})
		}))
		r.tick(60 * time.Second)
		r.wantLocked("after the grace, under lock-master's lock")
		l, ok, err := r.d.Pins().ReadLock()
		if err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
			t.Errorf("lock after the round = %+v, %v, %v; want lock-master's", l, ok, err)
		}
		for _, ev := range r.ev.all() {
			if ev.Type == proto.EventLockExpired && strings.Contains(string(ev.Payload), "unlocked") {
				t.Errorf("guard reported the master unlocked: %s", ev.Payload)
			}
		}
	})
}

// TestLockForPromoteWritesReadableAt (Task 20 M2): mysql.lockForPromote
// itself writes the address each other replica answered at (ReadableAt)
// into the lock file, not only its name (Readable).
func TestLockForPromoteWritesReadableAt(t *testing.T) {
	m := newLockedMaster(t)
	// The master's own port, recorded as a replica's: the replication
	// account logs in there too, so 127.0.0.1 at it reads as another
	// replica.
	if err := mysql.RecordReplicaPortsSeen(filepath.Join(filepath.Dir(m.r.d.SeenPath), "replica-ports-seen"),
		[]int{m.master.Port}, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.lock(t)
	at := "127.0.0.1:" + strconv.Itoa(m.master.Port)
	l, ok, err := m.r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("lock = %+v, %v, %v; want one", l, ok, err)
	}
	if !slices.Contains(l.Readable, at) || l.ReadableAt[at] != "127.0.0.1" {
		t.Errorf("lock readable %v, readable_at %v; want %s answered at 127.0.0.1", l.Readable, l.ReadableAt, at)
	}
	if raw := pinFile(t, m.dir, mysql.LockFile); !strings.Contains(raw, `"readable_at"`) {
		t.Errorf("lock file %s; want readable_at in it", raw)
	}
}

// applyThenFail is an execer that sends the statement fail and then
// answers err all the same (MySQL changed the value and failed after).
type applyThenFail struct {
	mysql.Execer
	fail string
	err  error
}

func (f applyThenFail) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := f.Execer.ExecContext(ctx, q, args...)
	if q == f.fail && err == nil {
		return nil, f.err
	}
	return res, err
}

// TestTakeLockKeepsFileAfterUnknownStatement (M-4): when the first lock
// statement fails, the lock file is removed only when the outcome is
// known (an error packet) and both flags then read OFF. An unknown outcome
// (no answer: the statement may still be applied), or an error packet
// after which a flag reads ON, keeps the lock file: the answer is an error
// that is not a refusal, and the guard's next round locks the master.
func TestTakeLockKeepsFileAfterUnknownStatement(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	const first = "SET PERSIST super_read_only = ON"
	lock := func() proto.Response {
		return m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	}
	key := "127.0.0.1:" + strconv.Itoa(m.cand.Port)
	wantKept := func(what string, resp proto.Response) {
		t.Helper()
		if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeBadParams {
			t.Fatalf("%s = %+v; want an error that is not a refusal", what, resp)
		}
		if !strings.Contains(resp.Error.Message, "master mungkin sudah dikunci, jadi kunci promosi dibiarkan berdiri") {
			t.Errorf("%s: message %q; want it to say the lock is kept", what, resp.Error.Message)
		}
		if l, ok, err := m.r.d.Pins().ReadLock(); err != nil || !ok || l.Candidate != key {
			t.Errorf("%s: lock = %+v, %v, %v; want the lock for %s kept", what, l, ok, err, key)
		}
	}
	unlock := func() {
		t.Helper()
		if err := m.r.d.Pins().ClearLock(); err != nil {
			t.Fatal(err)
		}
		execAll(t, mdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	}

	// No answer: kept, and the guard's next round locks the master.
	restore := mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: first, err: errors.New("invalid connection")}
	})
	wantKept("first statement without an answer", lock())
	restore()
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Fatalf("before the guard: super_read_only=%v read_only=%v; want both OFF (the statement never left)", sro, ro)
	}
	if err := m.r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if sro, ro := readOnly(t, mdb); !sro || !ro {
		t.Errorf("after the guard's round: super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
	unlock()

	// An error packet after MySQL changed the value: kept.
	restore = mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return applyThenFail{Execer: e, fail: first, err: &gomysql.MySQLError{Number: 3, Message: "Error writing file"}}
	})
	wantKept("first statement applied, then an error packet", lock())
	restore()
	unlock()

	// An error packet with both flags OFF after it: nothing was locked,
	// the lock file is removed (as before).
	restore = mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return failExec{Execer: e, fail: first, err: &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}}
	})
	resp := lock()
	restore()
	if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeBadParams {
		t.Fatalf("error packet, flags OFF = %+v; want an error that is not a refusal", resp)
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after an error packet with both flags OFF = %q; want it removed", got)
	}
	// Task 20b M2: no "lock kept" text (P89) over a removed lock, and the
	// guard disarmed: its next round locks nothing.
	if strings.Contains(resp.Error.Message, "dibiarkan berdiri") {
		t.Errorf("error packet, flags OFF: message %q says the lock is kept; it was removed", resp.Error.Message)
	}
	if err := m.r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("after the guard's round: super_read_only=%v read_only=%v; want both OFF (nothing locked)", sro, ro)
	}
}

// recordExec records every statement sent through it.
type recordExec struct {
	mysql.Execer
	mu   *sync.Mutex
	sent *[]string
}

func (r recordExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	r.mu.Lock()
	*r.sent = append(*r.sent, q)
	r.mu.Unlock()
	return r.Execer.ExecContext(ctx, q, args...)
}

// TestFirstLockDoesNotReplaceLockMaster (M-5, O6): a lock-master lock
// written while lockForPromote reads the replicas is not replaced by the
// candidate's lock: the lock is refused (nothing written, nothing sent)
// and the lock-master lock stays.
func TestFirstLockDoesNotReplaceLockMaster(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	t.Cleanup(mysql.SetBeforeLockRecord(func() {
		// What lock-master does: MySQL first, then its file.
		execAll(t, mdb, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
		if _, written, err := m.r.d.Pins().WriteLockIfNone(mysql.PromoteLock{Candidate: mysql.CLILockCandidate,
			Deadline: time.Now().Add(time.Hour)}); err != nil || !written {
			t.Errorf("lock-master's lock: written %v, %v", written, err)
		}
	}))
	// Task 20b M3: every flag statement the lock would send is recorded.
	var mu sync.Mutex
	var sent []string
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer { return recordExec{Execer: e, mu: &mu, sent: &sent} }))
	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams ||
		!strings.Contains(resp.Error.Message, "sudah dikunci untuk promosi (kandidat cli") {
		t.Fatalf("lock over a lock-master lock = %+v; want refused naming the cli lock", resp)
	}
	mu.Lock()
	if len(sent) != 0 {
		t.Errorf("statements sent by the refused lock: %q; want none", sent)
	}
	mu.Unlock()
	if l, ok, err := m.r.d.Pins().ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock = %+v, %v, %v; want lock-master's kept", l, ok, err)
	}
	if sro, ro := readOnly(t, mdb); !sro || !ro {
		t.Errorf("super_read_only=%v read_only=%v; want both ON (lock-master's)", sro, ro)
	}
}

// emptySetAdminExit ends both texts about a candidate whose gtid_executed
// reads empty or without a GTID: the exit that works, the root command.
const emptySetAdminExit = "Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent " +
	"unlock-master di server master ini, hanya sesudah memastikan kandidat itu tidak memuat transaksi yang tidak ada di master " +
	"ini dan kandidat itu bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri"

// TestEmptyCandidateSetKeepsLock (Task 20a M5): a candidate read-only for
// every account whose gtid_executed reads empty, or holds no GTID, is not
// taken for one without transactions of its own: what it holds is
// unknown, so the guard keeps the lock past the grace and mysql.unlockPromote
// is refused, both with a text that names the root command, and nothing is
// opened. With the master's own set, the master opens after the grace as
// before.
func TestEmptyCandidateSetKeepsLock(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	after := time.Duration(0)
	for i, set := range []string{"", " \n"} {
		r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: set})
		head := "gtid_executed kandidat " + guardCandidateKey + " (dibaca di " + guardCandidateKey + ") kosong atau tidak memuat " +
			"GTID, jadi tidak bisa dipastikan bahwa kandidat itu tidak memuat transaksi yang tidak ada di master ini; kunci master ini "
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		wantRefused(t, fmt.Sprintf("unlock with set %q", set), resp)
		if want := head + "tidak dibuka. " + emptySetAdminExit; resp.Error != nil && resp.Error.Message != want {
			t.Errorf("unlock with set %q refused with\n%q\nwant\n%q", set, resp.Error.Message, want)
		}
		r.wantLocked(fmt.Sprintf("after the unlock with set %q", set))

		r.tick(after)
		r.tick(after + lockGrace)
		r.tick(after + 2*lockGrace)
		r.wantLocked(fmt.Sprintf("guard with set %q", set))
		ev := r.ev.lockEvent(t, i)
		want := head + "dipertahankan. Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, " +
			"ikuti petunjuk pada pekerjaan itu dulu. " + emptySetAdminExit
		if ev.Action != "kept" || ev.Reason != want {
			t.Errorf("set %q: kept event = %+v\nwant reason %q", set, ev, want)
		}
		after += 2*lockGrace + time.Hour // the next keep is reported again
	}

	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: gtidExecuted(t, r.db)})
	r.tick(after)
	r.wantLocked("master's own set: the grace starts")
	r.tick(after + lockGrace)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("master's own set, after the grace: super_read_only=%v read_only=%v, want the master opened", sro, ro)
	}
}

// TestSelfQuarantineUsesRecordedAddress (Task 20 review): a listed replica
// found a writable master with this server's transactions quarantines this
// server under its name, and the address the lock recorded for it
// (ReadableAt) is pinned with it, from the guard and from
// mysql.unlockPromote alike.
func TestSelfQuarantineUsesRecordedAddress(t *testing.T) {
	const name, at = "other.example:3306", "10.9.9.8"
	for _, path := range []string{"guard", "unlock"} {
		t.Run(path, func(t *testing.T) {
			r := newLockRig(t, guardCandidateKey)
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline,
				Readable: []string{name}, ReadableAt: map[string]string{name: at}}); err != nil {
				t.Fatal(err)
			}
			r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
			r.peer.setAt(at+":3306", mysql.PeerState{Reachable: true, GTIDExecuted: r.uuid + ":1-9"})
			if path == "guard" {
				r.tick(0)
				r.tick(lockGrace)
			} else {
				resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
				wantRefused(t, "unlock with a listed replica promoted", resp, name, "dikarantina")
			}
			if role, src, addr := pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.SourceFile),
				pinFile(t, r.dir, mysql.SourceAddrFile); role != "quarantined" || src != name || addr != at {
				t.Errorf("pins = %q, %q, addr %q; want quarantined, %s at %s", role, src, addr, name, at)
			}
		})
	}
}

// TestAddrsPerNameCapped (Task 20 M4): a replica name is read at no more
// than maxAddrsPerName of its addresses at lock time, the first ones in
// the resolver's order; an IP address is itself.
func TestAddrsPerNameCapped(t *testing.T) {
	var many []net.IP
	for i := 1; i <= 20; i++ {
		many = append(many, net.ParseIP(fmt.Sprintf("10.1.0.%d", i)))
	}
	t.Cleanup(mysql.SetResolver(func(context.Context, string) ([]net.IP, error) { return many, nil },
		func(context.Context, string) ([]string, error) { return nil, nil }))
	got := mysql.LockAddrs(context.Background(), []proto.PeerCred{{Host: "many.example", Port: 3306}, {Host: "10.2.0.1", Port: 3306}})
	if mysql.MaxAddrsPerName != 8 {
		t.Errorf("maxAddrsPerName = %d, want 8", mysql.MaxAddrsPerName)
	}
	var want []string
	for _, ip := range many[:8] {
		want = append(want, ip.String())
	}
	if !slices.Equal(got["many.example"], want) {
		t.Errorf("addresses of many.example = %v, want %v", got["many.example"], want)
	}
	if !slices.Equal(got["10.2.0.1"], []string{"10.2.0.1"}) {
		t.Errorf("addresses of 10.2.0.1 = %v", got["10.2.0.1"])
	}
}

// p58 is P58: mysql.lockForPromote's refusal when the promote lock file
// cannot be read, whether or not MySQL is locked already; %v is the cause.
const p58 = "kunci promosi tidak bisa dibaca, jadi kunci baru tidak dipasang: %v"

// TestLockForPromoteUnreadableP58 (Task 25b TX13): on a pinned master whose
// promote lock file cannot be read, mysql.lockForPromote refuses with P58
// in full before it opens MySQL (the host here has none) and writes
// nothing: the file stays as it was.
func TestLockForPromoteUnreadableP58(t *testing.T) {
	dir := pinDir(t, "master", "")
	const broken = "{bukan json"
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &openFailHost{data: t.TempDir()} // MySQL never answers: the refusal comes first
	h.fails.Store(1 << 20)
	r := newPinRig(t, h, dir)
	_, _, cause := r.d.Pins().ReadLock()
	if cause == nil {
		t.Fatal("ReadLock read the broken lock file")
	}
	resp := r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: guardCandidate, TimeoutSec: 600})
	wantRefusalText(t, "lockForPromote with an unreadable lock file", resp, fmt.Sprintf(p58, cause))
	if got := pinFile(t, dir, mysql.LockFile); got != broken {
		t.Errorf("lock file after the refusal = %q, want it untouched", got)
	}
}

// keptAppsLockedP102 is the guard's reason for keeping the lock when the
// candidate reads locked for applications only (Task 25b TX15): the
// candidate's text, then P102 (not in the spec), which names the
// conditions under which the master opens itself instead of a time.
const keptAppsLockedP102 = "kandidat " + guardCandidateKey + " (dibaca di " + guardCandidateKey + ") terkunci untuk aplikasi saja " +
	"(read_only=ON, super_read_only=OFF): aplikasi biasa tidak bisa menulis ke sana, tetapi akun dengan hak SUPER atau " +
	"CONNECTION_ADMIN bisa, jadi belum pasti masih replika; kunci penuh kandidat itu dulu dengan tombol \"Kunci kembali\" di " +
	"halaman replikanya (bila kandidat itu sedang memuat data, tunggu sampai selesai); sesudah itu master ini membuka " +
	"kuncinya sendiri bila kandidat itu terbaca terkunci penuh pada dua pemeriksaan berturut-turut, gtid_executed-nya " +
	"memuat GTID dan tidak memuat transaksi yang tidak ada di master ini, setiap replika yang terbaca saat kunci dipasang " +
	"terbaca lagi dan terkunci penuh, dan agent master ini tidak dimulai ulang sejak kunci dipasang. Bila halaman " +
	"Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk pada pekerjaan itu dulu"

// TestGuardKeptAppsLockedAfterDeadline (Task 25b TX15): the guard reads
// the candidate only at or past the lock's deadline, so its reason for a
// candidate read read_only ON, super_read_only OFF appears only then; it
// is the whole text above. Once the candidate is locked fully, the master
// opens at the second read in a row that finds it so.
func TestGuardKeptAppsLockedAfterDeadline(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(-30 * time.Second)
	if n := r.peer.count(); n != 0 {
		t.Errorf("candidate read %d times before the deadline, want 0", n)
	}
	r.wantEvents()
	r.tick(0)
	r.wantLocked("apps-locked candidate at the deadline")
	r.wantEvents(proto.EventLockExpired)
	if m := r.ev.payload(t, 0); m["action"] != "kept" || m["reason"] != keptAppsLockedP102 {
		t.Errorf("kept event = %v\nwant reason %q", m, keptAppsLockedP102)
	}
	r.peer.set(mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(time.Minute)
	r.wantLocked("first read locked fully")
	r.tick(2 * time.Minute)
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Errorf("after the second read locked fully: super_read_only=%v read_only=%v, want both OFF", sro, ro)
	}
}

// TestEnsureLockedHoldsFlockThroughLock (Task 20a M1): the guard's re-read
// of the lock file and its lock of MySQL are one critical section under
// the lock file's flock. unlock-master's removal of the file (ClearLock,
// from another process) waits until the guard's lock is sent, so the
// flags unlock-master reads after the removal show that lock.
func TestEnsureLockedHoldsFlockThroughLock(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	other := mustPins(t, r.dir) // unlock-master's own Pins
	cleared := make(chan error, 1)
	var fired bool
	t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
		if stage != "before-lock" || fired {
			return
		}
		fired = true
		go func() { cleared <- other.ClearLock() }()
		select {
		case err := <-cleared:
			t.Errorf("ClearLock returned (%v) while the guard was between its re-read and its lock", err)
			cleared <- err
		case <-time.After(300 * time.Millisecond):
		}
	}))
	r.tick(-time.Hour)
	if !fired {
		t.Fatal("the guard never reached its lock")
	}
	select {
	case err := <-cleared:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ClearLock still waiting after the round")
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after the round: super_read_only=%v read_only=%v; want both ON (the guard locked before the removal)", sro, ro)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q, want none", got)
	}
}

// TestGuardLocksMasterUnderUnreadableLockFile (final review M-2): a lock
// file that cannot be read when the guard's round starts keeps a pinned
// master locked, as at the round's re-read: it is never left open.
func TestGuardLocksMasterUnderUnreadableLockFile(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.tick(-time.Hour)
	r.wantLocked("before")
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.d.GuardTick(context.Background(), r.deadline.Add(-time.Hour+time.Second)); err == nil {
		t.Error("GuardTick under an unreadable lock file = nil; want the read's error")
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after the round: super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
}

// TestGuardOpenKeepsLockWrittenInItsWindow (Task 20a M2): an unlock-master
// then lock-master run between the guard's own open and its removal of
// the lock file wait for it (the lock file's flock), so the guard removes
// only the lock it opened and lock-master's lock stays.
func TestGuardOpenKeepsLockWrittenInItsWindow(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	r.tick(0)
	r.wantLocked("at the deadline")
	other := mustPins(t, r.dir) // the CLI's own Pins
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: r.deadline.Add(24 * time.Hour)}
	done := make(chan error, 1)
	var fired bool
	t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
		if stage != "open-window" || fired {
			return
		}
		fired = true
		go func() {
			if err := other.ClearLock(); err != nil {
				done <- err
				return
			}
			_, written, err := other.WriteLockIfNone(cli)
			if err == nil && !written {
				err = errors.New("lock-master's lock not written")
			}
			done <- err
		}()
		time.Sleep(300 * time.Millisecond)
	}))
	r.tick(60 * time.Second)
	if !fired {
		t.Fatal("the guard never opened")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("unlock-master and lock-master still waiting after the round")
	}
	if l, ok, err := r.d.Pins().ReadLock(); err != nil || !ok || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock after the round = %+v, %v, %v; want lock-master's", l, ok, err)
	}
}

// relock puts the rig back under its promote lock, both flags ON, after a
// case that opened it.
func (r *lockRig) relock() {
	r.t.Helper()
	execAll(r.t, r.db, "SET PERSIST super_read_only = ON")
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Nonce: rigNonce, ClaimRule: 1, Candidate: guardCandidateKey, Deadline: r.deadline}); err != nil {
		r.t.Fatal(err)
	}
	r.takeRigLease()
	r.d.ArmGuard(guardCandidate)
}

const candUUID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

// TestUnlockWithCandidateGTIDMatrix: mysql.unlockPromote opens beside a
// candidate holding a transaction of its own only with the field, both
// flags ON, the open sign free and the candidate's set exactly the
// approved one; every other cell leaves the lock. Without the field the
// candidate's own transaction still refuses.
func TestUnlockWithCandidateGTIDMatrix(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	s := newSignReads(t, r)
	base := gtidExecuted(t, r.db)
	actual := base + "," + candUUID + ":1"
	const textBadSet = "set GTID kandidat yang disetujui tidak sah; kunci tidak dibuka"
	sets := []struct {
		name  string
		field string
		same  bool
	}{
		{"same", actual, true},
		{"same reordered", candUUID + ":1," + base, true},
		{"more than approved", base, false}, // the candidate holds more than was approved
		{"less than approved", actual + "," + candUUID + ":3-4", false},
		{"invalid", "bukan set gtid", false},
	}
	flags := []struct {
		name    string
		sro, ro bool
	}{{"ON/ON", true, true}, {"ON/OFF", false, true}, {"OFF/OFF", false, false}}
	for _, set := range sets {
		for _, fl := range flags {
			for _, signHeld := range []bool{false, true} {
				name := fmt.Sprintf("field %s, flags %s, sign held %v", set.name, fl.name, signHeld)
				t.Run(name, func(t *testing.T) {
					r.relock()
					s.candState = mysql.PeerState{Reachable: true, SuperReadOnly: fl.sro, ReadOnly: fl.ro, GTIDExecuted: actual}
					s.candHeld = nil
					if signHeld {
						s.candHeld = func(int) int { return 88 }
					}
					resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate, CandidateGTID: set.field})
					wantOpened := set.same && fl.sro && fl.ro && !signHeld
					if wantOpened {
						if !resp.OK {
							t.Fatalf("unlock = %+v, want it to open", resp.Error)
						}
						wantOpen(t, r, name)
						return
					}
					if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
						t.Fatalf("unlock = %+v, want refused", resp)
					}
					r.wantLocked(name)
					msg := resp.Error.Message
					switch {
					case set.name == "invalid":
						if msg != textBadSet {
							t.Errorf("message = %q, want %q", msg, textBadSet)
						}
					case signHeld:
						if !strings.Contains(msg, "sedang membuka tulis") {
							t.Errorf("message = %q, want P132", msg)
						}
					case fl.ro && fl.sro:
						if msg != textChanged {
							t.Errorf("message = %q, want P153 %q", msg, textChanged)
						}
					default:
						if msg == textChanged {
							t.Errorf("P153 with the candidate's flags %s: %q", fl.name, msg)
						}
					}
				})
			}
		}
	}
	t.Run("without the field the own transaction still refuses", func(t *testing.T) {
		r.relock()
		s.candState = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: actual}
		s.candHeld = nil
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		wantRefused(t, "unlock without the field", resp, "memuat transaksi yang tidak ada di master ini ("+candUUID+":1)")
		r.wantLocked("no field")
	})
	t.Run("without the field a candidate with nothing own opens as before", func(t *testing.T) {
		r.relock()
		s.candState = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: base}
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		if !resp.OK {
			t.Fatalf("unlock = %+v", resp.Error)
		}
		wantOpen(t, r, "no field, nothing own")
	})
	t.Run("an empty field is a parameter error", func(t *testing.T) {
		r.relock()
		s.candState = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: actual}
		resp := r.dispatch("mysql.unlockPromote", map[string]any{"candidate": vc(t, r.d.Host, guardCandidate), "candidate_gtid": ""})
		wantRefused(t, "unlock with an empty field", resp, textBadSet)
		r.wantLocked("empty field")
	})
	t.Run("an invalid field is refused before anything is read", func(t *testing.T) {
		r.relock()
		before := len(s.reads())
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate, CandidateGTID: "x:y"})
		wantRefused(t, "unlock with an invalid field", resp, textBadSet)
		if n := len(s.reads()); n != before {
			t.Errorf("%d reads of other servers made for an invalid field", n-before)
		}
		r.wantLocked("invalid field")
	})
}

// TestUnlockWithCandidateGTIDStillReadsListed: with the field the replicas
// the lock lists are read as before: an unreadable one keeps the lock, a
// writable one with this server's transactions quarantines it, and all
// read-only ones let it open.
func TestUnlockWithCandidateGTIDStillReadsListed(t *testing.T) {
	r := listedRig(t)
	s := newSignReads(t, r)
	base := gtidExecuted(t, r.db)
	actual := base + "," + candUUID + ":1"
	s.candState = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: actual}
	params := proto.UnlockPromoteParams{Candidate: guardCandidate, CandidateGTID: actual}

	s.listedSt = mysql.PeerState{Err: "connection refused"}
	resp := r.dispatch("mysql.unlockPromote", params)
	wantRefused(t, "unlock with the listed replica unreadable", resp, "replika yang terbaca saat kunci dipasang tidak bisa dibaca sekarang ("+listedKey+")")
	r.wantLocked("listed unreadable")

	s.listedSt = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"}
	s.listedHeld = func(int) int { return 77 }
	resp = r.dispatch("mysql.unlockPromote", params)
	wantRefused(t, "unlock with the listed replica's sign held", resp, textOpenHeld("replika", listedKey, listedKey, 77))
	r.wantLocked("listed sign held")
	s.listedHeld = nil

	resp = r.dispatch("mysql.unlockPromote", params)
	if !resp.OK {
		t.Fatalf("unlock with every listed replica read-only = %+v", resp.Error)
	}
	wantOpen(t, r, "listed read-only")
	if n := len(s.reads()); n == 0 {
		t.Error("nothing was read")
	}
	listed := 0
	for _, rd := range s.reads() {
		if strings.HasPrefix(rd, "listed") {
			listed++
		}
	}
	if listed < 3 {
		t.Errorf("listed replica read %d times over three unlocks, want at least 3", listed)
	}
}

// ownMarker is the promote lock marker on every dbpanel_cek row of inst.
func ownMarker(t *testing.T, db *sql.DB) (mysql.PromoteMarker, error) {
	t.Helper()
	return mysql.ReadOwnMarker(context.Background(), db)
}

// TestLockWritesMarkerBeforeLockFile: the lock marker is on the server when
// the lock file is about to be written, and not before the lock was
// decided; the lock file keeps the nonce and the start time the marker
// names; two locks take two nonces.
func TestLockWritesMarkerBeforeLockFile(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	var atWrite struct {
		marker   mysql.PromoteMarker
		err      error
		lockFile string
		ran      int
	}
	t.Cleanup(mysql.SetAfterLockMarker(func() {
		atWrite.ran++
		atWrite.marker, atWrite.err = ownMarker(t, mdb)
		atWrite.lockFile = pinFile(t, m.dir, mysql.LockFile)
	}))
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerAbsent {
		t.Fatalf("marker before the lock = %+v, %v; want none", mk, err)
	}

	check := func(what string) (nonce string) {
		t.Helper()
		l, ok, err := m.r.d.Pins().ReadLock()
		if err != nil || !ok {
			t.Fatalf("%s: ReadLock = %+v, %v, %v", what, l, ok, err)
		}
		uuid32 := strings.ReplaceAll(l.CandidateUUID, "-", "")
		if l.Nonce == "" || len(l.Nonce) != 16 || l.Boot <= 0 {
			t.Fatalf("%s: lock file nonce %q boot %d; want a 16 digit nonce and a start time", what, l.Nonce, l.Boot)
		}
		want := mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: uuid32, Nonce: l.Nonce, Boot: l.Boot, Lease: true}
		if atWrite.err != nil || atWrite.marker != want {
			t.Errorf("%s: marker when the lock file was about to be written = %+v, %v; want %+v", what, atWrite.marker, atWrite.err, want)
		}
		if atWrite.lockFile != "" {
			t.Errorf("%s: lock file already written when the marker was written: %q", what, atWrite.lockFile)
		}
		if mk, err := ownMarker(t, mdb); err != nil || mk != want {
			t.Errorf("%s: marker after the lock = %+v, %v; want %+v", what, mk, err, want)
		}
		var boot int64
		withDB(t, m.master, func(db *sql.DB) {
			c, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			boot, err = mysql.ReadBootEpoch(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
		})
		if !mysql.SameBoot(boot, l.Boot) {
			t.Errorf("%s: start time in the lock %d, the server's own %d", what, l.Boot, boot)
		}
		return l.Nonce
	}

	m.lock(t)
	first := check("first lock")
	// The first lock ends as the product ends it (a bare ClearLock leaves
	// its -u marker and armed entry behind, which the second lock refuses
	// under the note, ruling R284): unlockPromote writes dbp-nobody, removes
	// the lock file and clears the armed entry.
	m.unlock(t)
	atWrite.ran = 0
	m.lock(t)
	if atWrite.ran != 1 {
		t.Errorf("hook ran %d times for the second lock, want 1", atWrite.ran)
	}
	if second := check("second lock"); second == first {
		t.Errorf("two locks took the same nonce %q", first)
	}
}

// TestLockMarkerFailureRefusesP310: a marker that cannot be written (here a
// table-level dbp- grant written by hand, which nothing revokes) refuses the
// lock with P310, carrying the cause, before any lock file or lock
// statement; the refusal is bad_params ("not locked"). Once the hand-written
// grant is gone the retry locks.
func TestLockMarkerFailureRefusesP310(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	ctx := context.Background()
	conn, err := mdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var host string
	if err := mdb.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'").Scan(&host); err != nil {
		t.Fatal(err)
	}
	account := "'dbpanel_cek'@" + sqlLiteral(host)
	for _, q := range []string{
		"SET SESSION sql_log_bin = 0",
		"CREATE DATABASE `dbp-hand`",
		"CREATE TABLE `dbp-hand`.t (id INT)",
		"GRANT SELECT ON `dbp-hand`.t TO " + account,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var wrote int
	t.Cleanup(mysql.SetAfterLockMarker(func() { wrote++ }))
	restore := mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		wrote += 100 // any lock statement
		return e
	})

	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	restore()
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
		t.Fatalf("lock with an unwritable marker = %+v; want bad_params", resp)
	}
	key := peerKeyOf(m.cred)
	head := "tanda kunci promote untuk kandidat " + key + " tidak bisa dipasang di MySQL server ini ("
	tail := "); master tidak dikunci"
	msg := resp.Error.Message
	if !strings.HasPrefix(msg, head) || !strings.HasSuffix(msg, tail) {
		t.Errorf("message = %q; want P310 %q ... %q", msg, head, tail)
	}
	if !strings.Contains(msg, "dbp-hand") {
		t.Errorf("message = %q; the cause must name the hand-written grant", msg)
	}
	if len(msg) > 2000 {
		t.Errorf("message is %d bytes long; the cause must be bounded", len(msg))
	}
	if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file = %q after a marker refusal, want none", got)
	}
	if wrote != 0 {
		t.Errorf("lock file hook or lock statements ran (%d); want neither", wrote)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("flags after the refusal: super_read_only=%v read_only=%v; want both OFF (not locked)", sro, ro)
	}
	// The marker state is unknown after the refusal: here the new marker
	// was granted and the old one could not be revoked, so two stand, and
	// every reader takes that as unreadable.
	if mk, err := ownMarker(t, mdb); err == nil {
		t.Errorf("marker after the refusal = %+v; want unreadable (two markers)", mk)
	}

	if _, err := conn.ExecContext(ctx, "REVOKE SELECT ON `dbp-hand`.t FROM "+account); err != nil {
		t.Fatal(err)
	}
	m.lock(t)
	l, ok, err := m.r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("retry: ReadLock = %v, %v", ok, err)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerLock || mk.Nonce != l.Nonce {
		t.Errorf("marker after the retry = %+v, %v; want the lock marker of nonce %q", mk, err, l.Nonce)
	}
}

// TestLockMarkerAndFileUnderOneFlock: markNobodyIfUnlocked started between
// the marker and the lock file waits for the flock, then finds the lock
// file and writes nothing: the lock marker stays.
func TestLockMarkerAndFileUnderOneFlock(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	done := make(chan error, 1)
	var early bool
	var fired bool
	t.Cleanup(mysql.SetAfterLockMarker(func() {
		fired = true
		go func() { done <- m.r.d.MarkNobodyIfUnlocked(context.Background(), mdb) }()
		select {
		case err := <-done:
			early = true
			done <- err
		case <-time.After(500 * time.Millisecond):
		}
	}))
	m.lock(t)
	if !fired {
		t.Fatal("the hook between marker and lock file never ran")
	}
	if early {
		t.Error("markNobodyIfUnlocked returned between the marker and the lock file")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("markNobodyIfUnlocked = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("markNobodyIfUnlocked still waiting after the lock")
	}
	l, ok, err := m.r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	if mk, err := ownMarker(t, mdb); err != nil || mk.Kind != mysql.MarkerLock || mk.Nonce != l.Nonce {
		t.Errorf("marker = %+v, %v; want the lock marker of nonce %q (nobody must not overwrite it)", mk, err, l.Nonce)
	}
}

// TestMarkNobodyIfUnlockedOnlyWithoutLockFile: nobody is written when no
// lock file stands, and never over a lock file (a lock-master lock too, or a
// lock file that cannot be read).
func TestMarkNobodyIfUnlockedOnlyWithoutLockFile(t *testing.T) {
	r := newLockRig(t, mysql.CLILockCandidate)
	replUserOnRig(t, r)
	ctx := context.Background()
	g := mysql.NewLiftGate(lockPath(t))
	name := mysql.LockMarkerName(strings.Repeat("ab", 16), testNonce, time.Now().Unix())
	if err := mysql.MarkPromote(ctx, r.db, g, name, func(string, string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.MarkNobodyIfUnlocked(ctx, r.db); err != nil {
		t.Fatalf("with a lock file: %v", err)
	}
	if mk, err := ownMarker(t, r.db); err != nil || mk.Kind != mysql.MarkerLock {
		t.Errorf("marker with a lock file = %+v, %v; want unchanged", mk, err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = r.d.MarkNobodyIfUnlocked(ctx, r.db)
	if mk, err := ownMarker(t, r.db); err != nil || mk.Kind != mysql.MarkerLock {
		t.Errorf("marker with an unreadable lock file = %+v, %v; want unchanged", mk, err)
	}
	if err := os.Remove(filepath.Join(r.dir, mysql.LockFile)); err != nil {
		t.Fatal(err)
	}
	if err := r.d.MarkNobodyIfUnlocked(ctx, r.db); err != nil {
		t.Fatalf("without a lock file: %v", err)
	}
	if mk, err := ownMarker(t, r.db); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker without a lock file = %+v, %v; want nobody", mk, err)
	}
}

// replUserOnRig creates the replication account on a lock rig's master,
// which is read-only: the account is made with super_read_only lifted for
// the statement, then both flags are ON again.
func replUserOnRig(t *testing.T, r *lockRig) {
	t.Helper()
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
	replUser(t, r.inst)
	execAll(t, r.db, "SET GLOBAL super_read_only = ON")
}

// addHandGrant writes a table-level dbp- grant for the replication account
// by hand (outside the binary log): markPromote can grant beside it but
// never revoke it, so every later marker write fails.
func addHandGrant(t *testing.T, mdb *sql.DB) {
	t.Helper()
	ctx := context.Background()
	conn, err := mdb.Conn(ctx)
	if err != nil {
		t.Error(err)
		return
	}
	defer conn.Close()
	var host string
	if err := mdb.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'").Scan(&host); err != nil {
		t.Error(err)
		return
	}
	for _, q := range []string{
		"SET SESSION sql_log_bin = 0",
		"CREATE DATABASE IF NOT EXISTS `dbp-hand`",
		"CREATE TABLE IF NOT EXISTS `dbp-hand`.t (id INT)",
		"GRANT SELECT ON `dbp-hand`.t TO 'dbpanel_cek'@" + sqlLiteral(host),
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Errorf("%s: %v", q, err)
			return
		}
	}
}

// TestLockFileWriteFailureReturnsMarkerToNobody (spec 5.3, one rule): the
// lock file cannot be written after the marker was: still inside the flock
// the marker goes back to dbp-nobody; when that fails too it is only logged
// and the answer is the same.
func TestLockFileWriteFailureReturnsMarkerToNobody(t *testing.T) {
	for _, repairFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair fails=%v", repairFails), func(t *testing.T) {
			m := newLockedMaster(t)
			mdb := rootDB(t, m.master)
			var logs syncBuffer
			m.r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			lockPathDir := filepath.Join(m.dir, mysql.LockFile)
			t.Cleanup(mysql.SetAfterLockMarker(func() {
				// A directory where the file goes: the write fails.
				if err := os.Mkdir(lockPathDir, 0o700); err != nil {
					t.Error(err)
				}
				if repairFails {
					addHandGrant(t, mdb)
				}
			}))
			resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
			os.Remove(lockPathDir)
			if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "kunci promosi gagal ditulis, master tidak dikunci") {
				t.Fatalf("lock with a failing lock file = %+v", resp)
			}
			mk, err := ownMarker(t, mdb)
			if repairFails {
				if err == nil && mk.Kind == mysql.MarkerNobody {
					t.Errorf("marker = nobody although the repair could not run")
				}
				if !strings.Contains(logs.String(), "not returned to dbp-nobody") {
					t.Errorf("log = %q; want the failed repair logged", logs.String())
				}
			} else if err != nil || mk.Kind != mysql.MarkerNobody {
				t.Errorf("marker = %+v, %v; want nobody (no lock marker without its lock file)", mk, err)
			}
			if sro, ro := readOnly(t, mdb); sro || ro {
				t.Errorf("flags: super_read_only=%v read_only=%v; want both OFF", sro, ro)
			}
		})
	}
}

// TestFirstLockFailureReturnsMarkerToNobody: the first lock statement fails
// with an error packet and both flags read OFF: the lock file is removed and
// the marker returns to nobody (after the removal); a repair that fails is
// only logged and the answer is the statement's own error.
func TestFirstLockFailureReturnsMarkerToNobody(t *testing.T) {
	for _, repairFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair fails=%v", repairFails), func(t *testing.T) {
			m := newLockedMaster(t)
			mdb := rootDB(t, m.master)
			var logs syncBuffer
			m.r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			if repairFails {
				t.Cleanup(mysql.SetAfterLockMarker(func() { addHandGrant(t, mdb) }))
			}
			restore := mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
				return failExec{Execer: e, fail: "SET PERSIST super_read_only = ON", err: &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}}
			})
			resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
			restore()
			if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeBadParams ||
				!strings.Contains(resp.Error.Message, "Lock wait timeout exceeded") || strings.Contains(resp.Error.Message, "dibiarkan berdiri") {
				t.Fatalf("first lock statement failing = %+v", resp)
			}
			if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
				t.Errorf("lock file = %q, want removed", got)
			}
			mk, err := ownMarker(t, mdb)
			if repairFails {
				if err == nil && mk.Kind == mysql.MarkerNobody {
					t.Errorf("marker = nobody although the repair could not run")
				}
				if !strings.Contains(logs.String(), "not returned to dbp-nobody") {
					t.Errorf("log = %q; want the failed repair logged", logs.String())
				}
			} else if err != nil || mk.Kind != mysql.MarkerNobody {
				t.Errorf("marker = %+v, %v; want nobody", mk, err)
			}
		})
	}
}

// TestLockMarkerErrorAfterGrantReturnsToNobody: markPromote answers an error
// after its GRANT was applied (P310): still inside the flock the marker goes
// back to nobody; when that fails too the P310 text is the same.
func TestLockMarkerErrorAfterGrantReturnsToNobody(t *testing.T) {
	for _, repairFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair fails=%v", repairFails), func(t *testing.T) {
			m := newLockedMaster(t)
			mdb := rootDB(t, m.master)
			ctx := context.Background()
			t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
				if name == mysql.NobodyMarker {
					if repairFails {
						return errors.New("repair refused")
					}
					return m.r.d.RealMarkPromote(ctx, db, name)
				}
				if err := m.r.d.RealMarkPromote(ctx, db, name); err != nil {
					return err
				}
				return errors.New("answer lost after the grant")
			}))
			resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
			want := "tanda kunci promote untuk kandidat " + peerKeyOf(m.cred) +
				" tidak bisa dipasang di MySQL server ini (answer lost after the grant); master tidak dikunci"
			if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams || resp.Error.Message != want {
				t.Fatalf("lock = %+v; want bad_params %q", resp, want)
			}
			if got := pinFile(t, m.dir, mysql.LockFile); got != "" {
				t.Errorf("lock file = %q, want none", got)
			}
			mk, err := mysql.ReadOwnMarker(ctx, mdb)
			if repairFails {
				if err != nil || mk.Kind != mysql.MarkerLock {
					t.Errorf("marker = %+v, %v; want the lock marker left (repair refused)", mk, err)
				}
			} else if err != nil || mk.Kind != mysql.MarkerNobody {
				t.Errorf("marker = %+v, %v; want nobody", mk, err)
			}
		})
	}
}
