package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The leftover -u marker rule (spec 6.4, Task 10), against the scripted
// MySQL of the lease guard tests: no mysqld.

const (
	leftoverNonce = "0a1b2c3d4e5f6071"
	leftoverUUID  = "aaaaaaaabbbbccccddddeeeeeeeeeeee"

	// P418 and P418a, copied from spec section 9; %v is the cause.
	wantP418  = "tanda kunci promote lama masih ada di MySQL server ini (%v); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"
	wantP451  = "tanda kunci promote lama masih ada di MySQL server ini (%v), jadi server ini tidak dikunci atau dijadikan replika. Ulangi perintah ini untuk mencoba menggantinya lagi. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)"
	wantP450  = "master ini tidak dibuka: tanda kunci promote atau berkas kunci promote di server ini belum bisa diperiksa (%v), jadi tidak ada yang dibuka. Ulangi beberapa saat lagi; bila ini bertahan, lihat log agent atau jalankan di server ini sudo dbpanel agent unlock-master"
	wantP418a = "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (%v), dan selama tanda itu ada, kandidat promote lama bisa menerima server ini sebagai master yang terkunci. Agent mencoba menggantinya setiap 30 detik. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent), atau jalankan di server ini sudo dbpanel agent unlock-master tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"
)

// leftSeam stands for the marker of the server: what it reads, and what a
// write of dbp-nobody does.
type leftSeam struct {
	mu       sync.Mutex
	marker   mysql.PromoteMarker
	readErr  error
	fail     int   // writes that still fail; -1 for every one
	failWith error // their error
	calls    []string
}

func leftoverU() mysql.PromoteMarker {
	return mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: leftoverUUID, Nonce: leftoverNonce, Boot: 1700000000, Lease: true}
}

// newLeftSeam installs the seams with marker m.
func newLeftSeam(t *testing.T, m mysql.PromoteMarker) *leftSeam {
	t.Helper()
	s := &leftSeam{marker: m, failWith: errors.New("backup lock held by connection 55")}
	t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.marker, s.readErr
	}))
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, noLift bool) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		c := name
		if noLift {
			c += " (no lift)"
		}
		s.calls = append(s.calls, c)
		if s.fail != 0 {
			if s.fail > 0 {
				s.fail--
			}
			return s.failWith
		}
		if name == mysql.NobodyMarker {
			s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
		}
		return nil
	}))
	return s
}

func (s *leftSeam) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func (s *leftSeam) kind() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int(s.marker.Kind)
}

func wantNoFlagWrite(t *testing.T, f *lgFake) {
	t.Helper()
	for _, l := range f.stmts() {
		_, s, _ := strings.Cut(l, " ")
		if strings.HasPrefix(s, "SET PERSIST") || strings.HasPrefix(s, "SET GLOBAL") {
			t.Errorf("a flag statement was sent: %q", s)
		}
	}
}

func (r *lgRig) leftoverStatus() string {
	r.f.mu.Lock()
	ro, sro := r.f.ro, r.f.sro
	r.f.mu.Unlock()
	return r.d.LeftoverStatus(ro, sro)
}

func TestLeftoverUReadOnlyNoLockFileCleaned(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	s.fail = 1
	ctx := context.Background()
	if err := r.d.GuardTick(ctx, lgNow); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	// The first write fails (a backup lock is visible: S4, no lift): the
	// call is the lifted one, never a no-lift write, and P418a stands.
	if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
		t.Fatalf("writes after the first round = %q, want one dbp-nobody with the lift allowed", got)
	}
	want := fmt.Sprintf(wantP418a, s.failWith)
	if got := r.leftoverStatus(); got != want {
		t.Errorf("status = %q, want P418a with the cause", got)
	}
	// Ten seconds on: nothing is retried. Thirty: retried and written.
	_ = r.d.GuardTick(ctx, lgNow.Add(10*time.Second))
	if got := s.writes(); len(got) != 1 {
		t.Errorf("writes after 10 s = %q, want still one", got)
	}
	if err := r.d.GuardTick(ctx, lgNow.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := s.writes(); len(got) != 2 || s.kind() != int(mysql.MarkerNobody) {
		t.Errorf("writes after 30 s = %q, marker kind %d; want the retry to have written nobody", got, s.kind())
	}
	// P418a goes with the -u. The note the first round wrote on this
	// read-only master stays (ruling R284: only unlock-master or a rebuild
	// removes it), so Rule K's line may follow; this fake cannot answer its
	// persisted reads.
	if got, p418a := r.leftoverStatus(), wantP418a[:strings.Index(wantP418a, "%")]; strings.Contains(got, p418a) {
		t.Errorf("status after nobody = %q, want no P418a", got)
	}
	wantNoFlagWrite(t, r.f)
}

func TestLateUOnWritableMasterCleaned(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	s := newLeftSeam(t, leftoverU())
	armLeftover(t, r.dir)
	s.fail = 1
	ctx := context.Background()
	_ = r.d.GuardTick(ctx, lgNow)
	if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
		t.Fatalf("writes = %q, want one dbp-nobody", got)
	}
	// M writable: P418, with the cause, in the status and the log.
	want := fmt.Sprintf(wantP418, s.failWith)
	if got := r.leftoverStatus(); got != want {
		t.Errorf("status = %q, want P418", got)
	}
	if !strings.Contains(r.logs.String(), want) {
		t.Errorf("P418 is not in the log:\n%s", r.logs.String())
	}
	_ = r.d.GuardTick(ctx, lgNow.Add(mysql.LeftoverMarkerEvery))
	if s.kind() != int(mysql.MarkerNobody) || r.leftoverStatus() != "" {
		t.Errorf("marker kind %d, status %q after the retry", s.kind(), r.leftoverStatus())
	}
	wantNoFlagWrite(t, r.f)
}

func TestLeftoverMarkerRetriedEvery30s(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	s.fail = -1
	ctx := context.Background()
	for _, tc := range []struct {
		at   time.Duration
		want int
	}{{0, 1}, {10 * time.Second, 1}, {29 * time.Second, 1}, {30 * time.Second, 2}, {59 * time.Second, 2}, {60 * time.Second, 3}} {
		_ = r.d.GuardTick(ctx, lgNow.Add(tc.at))
		if got := len(s.writes()); got != tc.want {
			t.Errorf("after the round at +%v: %d writes, want %d", tc.at, got, tc.want)
		}
	}
}

func TestLeftoverDetectorUnderFlock(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	ctx := context.Background()
	// Another holder (CLI lock-master, lockForPromote) has the flock: the
	// guard skips the round, reads nothing, writes nothing, reports nothing.
	unlock, err := r.d.Pins().LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(ctx, lgNow)
	if got := s.writes(); len(got) != 0 {
		t.Errorf("writes while the flock is held = %q", got)
	}
	if got := r.leftoverStatus(); got != "" {
		t.Errorf("status while the flock is held = %q", got)
	}
	if strings.Contains(r.logs.String(), "tanda kunci promote lama masih ada") {
		t.Error("P418 logged while the flock is held")
	}
	unlock()
	// The skipped round is not counted: the next round, at the same time,
	// acts.
	_ = r.d.GuardTick(ctx, lgNow)
	if got := s.writes(); len(got) != 1 {
		t.Errorf("writes after the flock went = %q, want one", got)
	}
}

func TestLeftoverGuardSkipsDuringLockForPromote(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	ctx := context.Background()
	// lockForPromote's span: the marker is written, the lock file is not
	// yet, the flock is held. A guard round that runs inside it sees the
	// state "own marker -u, no lock file, M writable" and must leave it.
	var inside []string
	t.Cleanup(mysql.SetAfterLockMarker(func() {
		_ = r.d.GuardTick(ctx, lgNow)
		inside = s.writes()
	}))
	l := lgLock(leftoverNonce, func(l *mysql.PromoteLock) { l.Deadline = lgNow.Add(time.Hour) })
	_, written, err := r.d.Pins().WriteLockIfNoneMarked(l, func(*mysql.PromoteLock) (func(), error) { return nil, nil })
	if err != nil || !written {
		t.Fatalf("WriteLockIfNoneMarked = %v, %v", written, err)
	}
	if len(inside) != 0 {
		t.Errorf("the guard wrote %q between the marker and the lock file", inside)
	}
	if got := r.leftoverStatus(); got != "" {
		t.Errorf("status inside the span = %q", got)
	}
	// With the lock file there, the marker is its lock's: nothing to clean.
	_ = r.d.GuardTick(ctx, lgNow.Add(time.Minute))
	if got := s.writes(); len(got) != 0 {
		t.Errorf("writes with a lock file of the marker's nonce = %q", got)
	}
}

func TestLeftoverGuardSkipsWhileCLIHoldsFlock(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	unlock, err := r.d.Pins().LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	for i := range 3 {
		_ = r.d.GuardTick(context.Background(), lgNow.Add(time.Duration(i)*time.Minute))
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("three rounds took %v: the guard waited for the flock", took)
	}
	if got := s.writes(); len(got) != 0 {
		t.Errorf("writes = %q", got)
	}
}

func TestLeftoverOnlyWithOwnUAndNoLockOfItsNonce(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		m    mysql.PromoteMarker
		err  error
		lock *mysql.PromoteLock
		want bool
		fail bool
	}{
		{"-u, no lock file", leftoverU(), nil, nil, true, false},
		{"-u, lock file of another nonce", leftoverU(), nil, lockPtr(lgLock(lgOtherNonce, nil)), true, false},
		{"-u, lock file of its nonce", leftoverU(), nil, lockPtr(lgLock(leftoverNonce, nil)), false, false},
		{"62-character lock marker", func() mysql.PromoteMarker { m := leftoverU(); m.Lease = false; return m }(), nil, nil, false, false},
		{"nobody", mysql.PromoteMarker{Kind: mysql.MarkerNobody}, nil, nil, false, false},
		{"absent", mysql.PromoteMarker{}, nil, nil, false, false},
		{"no account", mysql.PromoteMarker{}, mysql.ErrNoReplAccountValue(), nil, false, false},
		{"unreadable marker", mysql.PromoteMarker{}, errors.New("two markers"), nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = true, false
			s := newLeftSeam(t, tc.m)
			s.readErr = tc.err
			if tc.lock != nil {
				r.writeLock(*tc.lock)
			}
			db, err := r.h.Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			unlock, err := r.d.Pins().LockFlockCLI()
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			left, ro, err := r.d.LeftoverMarker(ctx, db)
			if (err != nil) != tc.fail || left != tc.want || (left && !ro) {
				t.Errorf("leftoverMarker = %v, %v, %v; want left %v (read-only), error %v", left, ro, err, tc.want, tc.fail)
			}
		})
	}
}

func lockPtr(l mysql.PromoteLock) *mysql.PromoteLock { return &l }

func TestQuarantineNotCheckedForLeftover(t *testing.T) {
	ctx := context.Background()
	// The detector reads the marker and the lock file, never the role: on
	// a quarantined server it still reports the leftover marker ...
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	if err := r.d.Pins().SetQuarantinedAt("10.0.0.7:3306", ""); err != nil {
		t.Fatal(err)
	}
	db, err := r.h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	unlock, err := r.d.Pins().LockFlockCLI()
	if err != nil {
		t.Fatal(err)
	}
	left, _, err := r.d.LeftoverMarker(ctx, db)
	unlock()
	if err != nil || !left {
		t.Errorf("leftoverMarker on a quarantined server = %v, %v; want left", left, err)
	}
	// ... and the guard's round of a quarantined server does not run it (a
	// quarantine writes nobody itself and keeps the server read-only).
	before := len(s.writes())
	_ = r.d.GuardTick(ctx, lgNow)
	for _, c := range s.writes()[before:] {
		t.Errorf("a quarantined server's round wrote %q for the leftover rule", c)
	}
}

func TestLeaseKeptUntilNobody(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	s.fail = 1
	ctx := context.Background()
	r.takeLease(leftoverNonce)
	r.d.KeepLeaseUntilNobody(leftoverNonce)
	db, err := r.h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	held := func() bool {
		_, h, err := mysql.LockHolder(ctx, db, mysql.LeaseLockName(leftoverNonce))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	// No lock file, marker -u: the lease guard keeps the lease, so that a
	// candidate's poll never reads it free while the marker is -u.
	r.tick()
	_ = r.d.GuardTick(ctx, lgNow)
	if !held() || r.d.LeaseFor(leftoverNonce) == nil {
		t.Fatal("the lease was released while nobody was not written")
	}
	// The retry lands nobody: only now is the lease released.
	_ = r.d.GuardTick(ctx, lgNow.Add(mysql.LeftoverMarkerEvery))
	if s.kind() != int(mysql.MarkerNobody) {
		t.Fatal("nobody was not written")
	}
	if held() || r.d.LeaseFor(leftoverNonce) != nil {
		t.Error("the lease is still held after nobody was written")
	}
	if _, ok := r.d.LeaseKeptForNobody(); ok {
		t.Error("the keep mark stands after the lease went")
	}
}

func TestOpenPathsRefuseP418aWhileLeftoverU(t *testing.T) {
	ctx := context.Background()
	c := proto.PeerCred{Host: "10.0.0.7", Port: 3306}
	for _, tc := range []struct {
		name string
		run  func(r *lgRig) error
	}{
		{"setReadOnly{off}", func(r *lgRig) error { return r.d.OpenMasterWrites(ctx, r.h) }},
		{"unlockPromote", func(r *lgRig) error { return r.d.UnlockPromote(ctx, r.h, c) }},
	} {
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = true, true
		s := newLeftSeam(t, leftoverU())
		s.fail = -1
		// Before the guard has tried: the cause says it has not.
		err := tc.run(r)
		if err == nil || !strings.HasPrefix(err.Error(), "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (") {
			t.Fatalf("%s before a guard round = %v, want P418a", tc.name, err)
		}
		// A guard round that cannot write nobody for a read-only M notes the
		// candidate first (R278): from then on P462 answers, whatever the
		// state of the marker (promote_leftover_note_test.go).
		_ = r.d.GuardTick(ctx, lgNow.Add(time.Hour))
		err = tc.run(r)
		if err == nil || !strings.HasPrefix(err.Error(), "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid ") {
			t.Errorf("%s with a note standing = %v, want P462", tc.name, err)
		}
		wantNoFlagWrite(t, r.f)
	}
	// The marker replaced (and no note): the refusal is gone.
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	if err := r.d.RefuseLeftoverOpen(ctx, r.h); err != nil {
		t.Errorf("RefuseLeftoverOpen with nobody = %v", err)
	}
}

func TestOpenPathsAdmitWritableLeftover(t *testing.T) {
	// A writable M has nothing to open: the opening is not P418a's.
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	newLeftSeam(t, leftoverU())
	if err := r.d.RefuseLeftoverOpen(context.Background(), r.h); err != nil {
		t.Errorf("RefuseLeftoverOpen on a writable M = %v", err)
	}
}

func TestLockPathsWriteNobodyFirst(t *testing.T) {
	ctx := context.Background()
	f := newLGFake()
	f.ro, f.sro = false, false
	h := &lgHost{f: f}
	dir := pinDir(t, "replica", "127.0.0.1:3306")
	approveRebuild(t, dir, "127.0.0.1:3306")
	rig := newPinRig(t, h, dir)
	s := newLeftSeam(t, leftoverU())
	s.fail = -1
	// The server is pinned replica: no guard round retries there, so the
	// text is P451 and no status line is kept (fix round 1, I-3).
	want := fmt.Sprintf(wantP451, s.failWith)
	snap := proto.SnapshotParams{Host: "127.0.0.1", Port: 3306, User: "dump", Password: "pw"}
	for _, tc := range []struct {
		name, cmd string
		params    any
	}{
		{"setReadOnly{on}", "mysql.setReadOnly", proto.ReadOnlyParams{On: true}},
		{"configure{replica}", "mysql.configure", proto.ConfigureParams{Role: "replica"}},
		{"dumpFrom", "mysql.dumpFrom", snap},
		{"cloneFrom", "mysql.cloneFrom", snap},
	} {
		before := len(s.writes())
		resp := rig.dispatch(tc.cmd, tc.params)
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, want) {
			t.Errorf("%s = %+v; want a refusal holding P451 with the cause", tc.name, resp)
		}
		if got := s.writes()[before:]; len(got) != 1 || got[0] != mysql.NobodyMarker {
			t.Errorf("%s: writes = %q, want one dbp-nobody first", tc.name, got)
		}
	}
	wantNoFlagWrite(t, f)
	if got := rig.d.LeftoverStatus(true, true); got != "" {
		t.Errorf("status after a refusal on a replica = %q, want none", got)
	}
	// With nobody written (the cause gone), the same call goes on and the
	// first thing it does is not a refusal of this rule.
	s.mu.Lock()
	s.fail = 0
	s.mu.Unlock()
	resp := rig.dispatch("mysql.configure", proto.ConfigureParams{Role: "replica"})
	if resp.Error != nil && strings.Contains(resp.Error.Message, "tanda kunci promote lama masih ada") {
		t.Errorf("configure after nobody was written = %+v", resp)
	}
	if s.kind() != int(mysql.MarkerNobody) {
		t.Error("nobody was not written before the lock path went on")
	}
	_ = ctx
}

func TestLockPathsSendNothingExtraOnHonestMarker(t *testing.T) {
	// R223: a server whose marker is not -u is read once and nothing else
	// is sent for this rule: no write, no flock wait.
	for _, m := range []mysql.PromoteMarker{{Kind: mysql.MarkerNobody}, {}, {Kind: mysql.MarkerLock, UUID: leftoverUUID, Nonce: leftoverNonce, Boot: 1}} {
		r := newLGRig(t, nil)
		s := newLeftSeam(t, m)
		db, err := r.h.Open(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := r.d.Pins().LockFlockCLI() // a held flock must not matter
		if err != nil {
			t.Fatal(err)
		}
		if err := r.d.NobodyBeforeLock(context.Background(), db); err != nil {
			t.Errorf("marker kind %d: NobodyBeforeLock = %v", m.Kind, err)
		}
		unlock()
		db.Close()
		if got := s.writes(); len(got) != 0 {
			t.Errorf("marker kind %d: writes = %q", m.Kind, got)
		}
		if got := r.f.stmts(); len(got) != 0 {
			t.Errorf("marker kind %d: statements = %q", m.Kind, got)
		}
	}
}

func TestNobodyBeforeLockFlockBusyIsP449(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	t.Cleanup(mysql.SetLockFlockWait(100 * time.Millisecond))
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
	err = r.d.NobodyBeforeLock(context.Background(), db)
	if err == nil || !strings.HasPrefix(err.Error(), "server ini tidak dikunci dan tidak dijadikan replika karena tanda kunci promote") {
		t.Errorf("NobodyBeforeLock with the flock held = %v, want P449", err)
	}
	if got := s.writes(); len(got) != 0 {
		t.Errorf("writes = %q", got)
	}
}

func TestStatusPromoteMarkerLeft(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	s.fail = -1
	ctx := context.Background()
	if got := r.d.LeftoverStatus(false, false); got != "" {
		t.Errorf("status before any round = %q", got)
	}
	_ = r.d.GuardTick(ctx, lgNow)
	if got, want := r.d.LeftoverStatus(false, false), fmt.Sprintf(wantP418, s.failWith); got != want {
		t.Errorf("writable: %q, want P418", got)
	}
	for _, f := range [][2]bool{{true, true}, {true, false}, {false, true}} {
		if got, want := r.d.LeftoverStatus(f[0], f[1]), fmt.Sprintf(wantP418a, s.failWith); got != want {
			t.Errorf("flags %v: %q, want P418a", f, got)
		}
	}
	// The field is optional on the wire.
	b, err := json.Marshal(proto.MySQLStatus{})
	if err != nil || strings.Contains(string(b), "promote_marker_left") {
		t.Errorf("an empty status marshals as %s (%v)", b, err)
	}
	b, _ = json.Marshal(proto.MySQLStatus{PromoteMarkerLeft: "x"})
	if !strings.Contains(string(b), `"promote_marker_left":"x"`) {
		t.Errorf("status marshals as %s", b)
	}
}

func TestNobodyBeforeLockCLIUsesWriteNobodyFirst(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	db, err := r.h.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lift := filepath.Join(t.TempDir(), "lift.lock")
	var a, b []string
	rec := func(into *[]string, err error) func() {
		return mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, noLift bool) error {
			*into = append(*into, fmt.Sprintf("%s noLift=%v", name, noLift))
			return err
		})
	}
	cause := errors.New("backup lock held by connection 55")
	for _, tc := range []struct {
		name string
		err  error
	}{{"ok", nil}, {"fails", cause}, {"no account", mysql.ErrNoReplAccountValue()}} {
		a, b = nil, nil
		restore := rec(&a, tc.err)
		werr := mysql.WriteNobodyFirst(ctx, db, r.d.Pins(), lift)
		restore()
		restore = rec(&b, tc.err)
		cerr := mysql.NobodyBeforeLockCLI(ctx, db, r.d.Pins(), lift)
		restore()
		if fmt.Sprint(a) != fmt.Sprint(b) || len(a) != 1 || a[0] != "dbp-nobody noLift=false" {
			t.Errorf("%s: statements %q vs %q", tc.name, a, b)
		}
		switch tc.name {
		case "fails":
			if werr == nil || !errors.Is(werr, cause) {
				t.Errorf("WriteNobodyFirst = %v, want the cause", werr)
			}
			if cerr == nil || cerr.Error() != fmt.Sprintf(wantP418, cause) || !errors.Is(cerr, cause) {
				t.Errorf("NobodyBeforeLockCLI = %v, want P418 with the cause", cerr)
			}
		default:
			if werr != nil || cerr != nil {
				t.Errorf("%s: errors %v, %v; want none", tc.name, werr, cerr)
			}
		}
	}
}

func TestTextsAreVerbatim(t *testing.T) {
	cause := errors.New("sebab")
	if got, want := mysql.TextMarkerLeft(cause), fmt.Sprintf(wantP418, cause); got != want {
		t.Errorf("P418 = %q", got)
	}
	if got, want := mysql.TextLeftoverRefusesOpen(cause), fmt.Sprintf(wantP418a, cause); got != want {
		t.Errorf("P418a = %q", got)
	}
}
