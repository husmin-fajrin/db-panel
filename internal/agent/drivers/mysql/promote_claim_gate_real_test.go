package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The opening order and the claim gate against real mysqld (spec 6.4): the
// crash table of the agent rows, the blip of the claim, the session of the
// lease that dies. Each test locks M through lockForPromote (so the lock is
// the one this version writes: -u marker, ClaimRule, the agent's lease) and
// opens it with mysql.unlockPromote; each runs in a process of its own under
// the mysqld lock.

// crashRun is M under a lock of this version with a candidate that follows it
// and reads as a replica (read-only for every account).
type crashRun struct {
	t   *testing.T
	m   *lockedMaster
	mdb *sql.DB
	l   mysql.PromoteLock
}

func newCrashRun(t *testing.T) *crashRun {
	t.Helper()
	m := leaseMaster(t)
	mdb := rootDB(t, m.master)
	execAll(t, rootDB(t, m.cand), "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	wantLockTaken(t, "lock", m, mdb)
	l, ok, err := m.r.d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	return &crashRun{t: t, m: m, mdb: mdb, l: l}
}

// unlock runs mysql.unlockPromote for the candidate.
func (c *crashRun) unlock() proto.Response {
	c.t.Helper()
	return c.m.r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: c.m.cred})
}

// unlockCrashingAt runs mysql.unlockPromote with the process ending at point:
// the lease session's connection closes as a dying process's would, the
// opening path stops where it stands (a panic nothing cleans up after: disk
// and MySQL keep what they have), and the driver of the test is not used again.
func (c *crashRun) unlockCrashingAt(point string) proto.Response {
	c.t.Helper()
	fired := false
	t := c.t
	defer mysql.SetOpenCrashHook(func(p string) {
		if p == point {
			fired = true
			c.m.r.d.DropLease()
			panic("crash at " + point)
		}
	})()
	resp := c.unlock()
	if !fired {
		t.Fatalf("the opening path never reached %q: %+v", point, resp)
	}
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "crash at "+point) {
		t.Fatalf("crashed unlock = %+v, want the crash", resp)
	}
	return resp
}

// restart is a new agent on the same pin directory and MySQL: the start settle
// runs when it registers. Its log is returned too.
func (c *crashRun) restart() (*mysql.Driver, *syncBuf) {
	c.t.Helper()
	logs := &syncBuf{}
	d := &mysql.Driver{Host: c.m.master.Host(), PinDir: c.m.dir, SeenPath: filepath.Join(c.t.TempDir(), "replicas-seen"),
		SalvageDir: filepath.Join(c.t.TempDir(), "salvage"),
		Logger:     slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	d.Register(commands.NewRegistry())
	c.t.Cleanup(d.DropLease)
	return d, logs
}

func (c *crashRun) flags() (sro, ro bool) {
	c.t.Helper()
	return readOnly(c.t, c.mdb)
}

func (c *crashRun) lockFile() (mysql.PromoteLock, bool) {
	c.t.Helper()
	l, ok, err := c.m.r.d.Pins().ReadLock()
	if err != nil {
		c.t.Fatal(err)
	}
	return l, ok
}

func (c *crashRun) wantLocked(when string) {
	c.t.Helper()
	if sro, ro := c.flags(); !sro || !ro {
		c.t.Errorf("%s: super_read_only=%v read_only=%v, want both ON", when, sro, ro)
	}
}

// wantCandidateRefusesWhileWritable is the safety rule of the table: whenever M
// can be written, a candidate that holds the claim and checks right before its
// opening statement refuses (RecheckBeforeOpen: flags ON, marker still -u).
func (c *crashRun) wantCandidateRefusesWhileWritable(when string) {
	c.t.Helper()
	sro, ro := c.flags()
	cs, err := mysql.OpenClaim(context.Background(), vc(c.t, c.m.master.Host(), proto.PeerCred{Host: "127.0.0.1", Port: c.m.master.Port, User: "dbpanel_cek", Password: replPassword}))
	if err != nil {
		c.t.Fatalf("%s: the candidate's claim: %v", when, err)
	}
	defer cs.Close()
	rerr := cs.RecheckBeforeOpen(context.Background(), c.l.Nonce, strings.ReplaceAll(c.l.CandidateUUID, "-", ""))
	if !sro && !ro && rerr == nil {
		c.t.Errorf("%s: M is writable and the candidate's last check passed: two masters", when)
	}
	if (!sro || !ro) && rerr == nil {
		c.t.Errorf("%s: M is not locked for everyone (%v/%v) and the candidate's last check passed", when, sro, ro)
	}
}

func (c *crashRun) wantClaimedBy(l mysql.PromoteLock, cause string) {
	c.t.Helper()
	if !l.Claimed || l.ClaimCause != cause {
		c.t.Errorf("lock = Claimed %v cause %q, want Claimed with %q", l.Claimed, l.ClaimCause, cause)
	}
}

func (c *crashRun) wantP400Logged(logs *syncBuf) {
	c.t.Helper()
	if !strings.Contains(logs.String(), "master ini tidak lagi memegang kunci sewa promote") {
		c.t.Errorf("the log has no P400:\n%s", logs.String())
	}
}

// TestOpenCrashAgentBeforeOpenedAt: the agent dies before OpenedAt: M stays
// locked, the new agent marks the lock Claimed (agent menyala ulang) with P400.
func TestOpenCrashAgentBeforeOpenedAt(t *testing.T) {
	c := newCrashRun(t)
	c.unlockCrashingAt("before1")
	c.wantLocked("after the crash")
	if l, _ := c.lockFile(); !l.OpenedAt.IsZero() || l.Claimed {
		t.Errorf("lock after the crash = %+v, want it as it was written", l)
	}
	d, logs := c.restart()
	l, ok := c.lockFile()
	if !ok {
		t.Fatal("the lock file is gone")
	}
	c.wantClaimedBy(l, "agent menyala ulang")
	c.wantP400Logged(logs)
	if err := d.GuardTick(context.Background(), time.Now().Add(time.Hour)); err != nil {
		t.Logf("GuardTick: %v", err)
	}
	c.wantLocked("after the first guard round")
	c.wantCandidateRefusesWhileWritable("after the restart")
}

// TestOpenCrashAgentAfterOpenedAt: between OpenedAt and OpenWrites: OpenedAt is
// cleared by the new agent, the lock is Claimed, P400, M stays locked.
func TestOpenCrashAgentAfterOpenedAt(t *testing.T) {
	c := newCrashRun(t)
	c.unlockCrashingAt("after1")
	c.wantLocked("after the crash")
	if l, _ := c.lockFile(); l.OpenedAt.IsZero() {
		t.Fatal("OpenedAt was not written before the crash point")
	}
	d, logs := c.restart()
	l, _ := c.lockFile()
	if !l.OpenedAt.IsZero() {
		t.Errorf("OpenedAt = %v after the restart, want it cleared", l.OpenedAt)
	}
	c.wantClaimedBy(l, "agent menyala ulang")
	c.wantP400Logged(logs)
	_ = d.GuardTick(context.Background(), time.Now().Add(time.Hour))
	c.wantLocked("after the first guard round")
	c.wantCandidateRefusesWhileWritable("after the restart")
}

// TestOpenLeaseKilledAfterOpenedAtAgentAlive (Mn5): the lease session is ended
// by an admin KILL between OpenedAt and OpenWrites with the agent alive: the
// ownership check refuses, nothing opens, OpenedAt is cleared, Claimed (sesi
// sewa putus), P400.
func TestOpenLeaseKilledAfterOpenedAtAgentAlive(t *testing.T) {
	c := newCrashRun(t)
	defer mysql.SetOpenCrashHook(func(p string) {
		if p == "after1" {
			execAll(t, c.mdb, fmt.Sprintf("KILL %d", c.l.LeaseConn))
			time.Sleep(300 * time.Millisecond)
		}
	})()
	resp := c.unlock()
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "master ini tidak lagi memegang kunci sewa promote") ||
		!strings.Contains(resp.Error.Message, "sesi sewa terputus pada") {
		t.Fatalf("unlock with the lease session killed = %+v, want P400 (sesi sewa terputus)", resp)
	}
	c.wantLocked("after the refusal")
	l, _ := c.lockFile()
	if !l.OpenedAt.IsZero() || !l.OpenDone.IsZero() {
		t.Errorf("lock = OpenedAt %v OpenDone %v, want both clear", l.OpenedAt, l.OpenDone)
	}
	c.wantClaimedBy(l, "sesi sewa putus")
	c.wantCandidateRefusesWhileWritable("after the refusal")
}

// TestOpenPathLeaseConnDroppedNoOpen: the lease session is gone before the
// opening: nothing opens, and the next attempt is P400 again.
func TestOpenPathLeaseConnDroppedNoOpen(t *testing.T) {
	c := newCrashRun(t)
	execAll(t, c.mdb, fmt.Sprintf("KILL %d", c.l.LeaseConn))
	time.Sleep(300 * time.Millisecond)
	for i := 1; i <= 2; i++ {
		resp := c.unlock()
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "master ini tidak lagi memegang kunci sewa promote") {
			t.Fatalf("attempt %d = %+v, want P400", i, resp)
		}
		c.wantLocked(fmt.Sprintf("after attempt %d", i))
	}
	l, _ := c.lockFile()
	c.wantClaimedBy(l, "sesi sewa putus")
}

// TestOpenCrashMidOpenWrites: the agent dies inside OpenWrites, between its two
// statements (super_read_only OFF, read_only ON): the candidate refuses at
// that moment; the new agent locks M again, Claimed, P400.
func TestOpenCrashMidOpenWrites(t *testing.T) {
	c := newCrashRun(t)
	c.unlockCrashingAt("mid2")
	if sro, ro := c.flags(); sro || !ro {
		t.Fatalf("mid OpenWrites: super_read_only=%v read_only=%v, want OFF/ON", sro, ro)
	}
	c.wantCandidateRefusesWhileWritable("mid OpenWrites")
	d, logs := c.restart()
	_ = d.GuardTick(context.Background(), time.Now().Add(time.Hour))
	c.wantLocked("after the first guard round")
	l, _ := c.lockFile()
	c.wantClaimedBy(l, "agent menyala ulang")
	c.wantP400Logged(logs)
	if !l.OpenDone.IsZero() || !l.OpenedAt.IsZero() {
		t.Errorf("lock = OpenedAt %v OpenDone %v, want both clear", l.OpenedAt, l.OpenDone)
	}
}

// TestOpenCrashAgentAfterOpenWritesBeforeDone: OpenWrites succeeded, the agent
// dies before OpenDone: read as not opened, M locked again, Claimed, P400; the
// job never reported done.
func TestOpenCrashAgentAfterOpenWritesBeforeDone(t *testing.T) {
	c := newCrashRun(t)
	resp := c.unlockCrashingAt("after2")
	if resp.OK {
		t.Fatal("the job reported done")
	}
	if sro, ro := c.flags(); sro || ro {
		t.Fatalf("after OpenWrites: super_read_only=%v read_only=%v, want OFF/OFF", sro, ro)
	}
	c.wantCandidateRefusesWhileWritable("M writable before OpenDone")
	d, logs := c.restart()
	_ = d.GuardTick(context.Background(), time.Now().Add(time.Hour))
	c.wantLocked("after the first guard round")
	l, ok := c.lockFile()
	if !ok {
		t.Fatal("the lock file is gone")
	}
	c.wantClaimedBy(l, "agent menyala ulang")
	c.wantP400Logged(logs)
}

// TestOpenCrashAfterOpenDone: the agent dies between OpenDone and the removal:
// the new agent never locks M again (no LockWrites), writes nobody if the
// marker was still -u, and removes the file; also when read_only was turned ON
// by hand before the restart.
func TestOpenCrashAfterOpenDone(t *testing.T) {
	for _, variant := range []string{"-u marker", "nobody written", "read_only ON by hand"} {
		t.Run(variant, func(t *testing.T) {
			c := newCrashRun(t)
			// nobody fails in the crashed run, so that the marker is still -u there.
			failNobody := &atomic.Bool{}
			failNobody.Store(true)
			defer mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
				if name == mysql.NobodyMarker && failNobody.Load() {
					return errors.New("kunci backup dipegang dalam test")
				}
				return c.m.r.d.RealMarkPromote(ctx, db, name)
			})()
			c.unlockCrashingAt("after3")
			failNobody.Store(false)
			if l, ok := c.lockFile(); !ok || l.OpenDone.IsZero() {
				t.Fatalf("lock after the crash = %+v (found %v), want OpenDone written", l, ok)
			}
			switch variant {
			case "nobody written":
				if err := c.m.r.d.RealMarkPromote(context.Background(), c.mdb, mysql.NobodyMarker); err != nil {
					t.Fatal(err)
				}
			case "read_only ON by hand":
				execAll(t, c.mdb, "SET GLOBAL read_only = ON")
			}
			enableGeneralLog(t, c.mdb)
			c.wantCandidateRefusesWhileWritable("M open, OpenDone written")
			d, _ := c.restart()
			_ = d.GuardTick(context.Background(), time.Now().Add(time.Hour))
			for _, s := range loggedStatements(t, c.mdb) {
				if s.Text == "SET PERSIST super_read_only = ON" || s.Text == "SET PERSIST read_only = ON" {
					t.Errorf("M was locked again after OpenDone: %q", s.Text)
				}
			}
			if _, ok := c.lockFile(); ok {
				t.Error("the lock file stands after the new agent's round")
			}
			if mk, err := ownMarker(t, c.mdb); err != nil || mk.Kind != mysql.MarkerNobody {
				t.Errorf("marker = %+v, %v; want dbp-nobody", mk, err)
			}
			if variant == "read_only ON by hand" {
				if _, ro := c.flags(); !ro {
					t.Error("read_only was changed by the new agent")
				}
			}
		})
	}
}

// TestOpenCrashAfterFileRemoved: the agent dies between the removal of the file
// and the release of the lease with the marker still -u (nobody had failed): M
// is writable with no file, the status shows P418, nobody lands within 30
// seconds (the leftover-marker rule) and P418 clears; the candidate refuses
// throughout.
func TestOpenCrashAfterFileRemoved(t *testing.T) {
	c := newCrashRun(t)
	failNobody := &atomic.Bool{}
	failNobody.Store(true)
	defer mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		if name == mysql.NobodyMarker && failNobody.Load() {
			return errors.New("kunci backup dipegang dalam test")
		}
		return c.m.r.d.RealMarkPromote(ctx, db, name)
	})()
	c.unlockCrashingAt("after5")
	if _, ok := c.lockFile(); ok {
		t.Fatal("the lock file stands after the removal")
	}
	if sro, ro := c.flags(); sro || ro {
		t.Fatalf("M after the crash: super_read_only=%v read_only=%v, want writable", sro, ro)
	}
	c.wantCandidateRefusesWhileWritable("M open, no file")
	d, _ := c.restart()
	now := time.Now()
	_ = d.GuardTick(context.Background(), now)
	if cause := d.MarkerLeftCause(); cause == "" {
		t.Error("no P418 cause after a failed nobody write")
	}
	if mk, err := ownMarker(t, c.mdb); err != nil || !mk.Lease {
		t.Fatalf("marker = %+v, %v; want the -u marker still", mk, err)
	}
	c.wantCandidateRefusesWhileWritable("P418 standing")
	failNobody.Store(false)
	_ = d.GuardTick(context.Background(), now.Add(31*time.Second))
	if mk, err := ownMarker(t, c.mdb); err != nil || mk.Kind != mysql.MarkerNobody {
		t.Errorf("marker = %+v, %v; want dbp-nobody within the next round", mk, err)
	}
	if cause := d.MarkerLeftCause(); cause != "" {
		t.Errorf("P418 still shown after nobody landed: %q", cause)
	}
}

// TestOpenWritesKilledThenReread (rule S, spec 6.10 S2): the second statement
// of OpenWrites is given up by its client. Case landed: it had opened M (the
// statement landed before the KILL), so it counts and the OpenDone rule goes
// on; case not landed: no OpenDone, OpenedAt cleared.
func TestOpenWritesKilledThenReread(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed=%v", landed), func(t *testing.T) {
			c := newCrashRun(t)
			defer mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
				return giveUpExec{Execer: e, query: "SET PERSIST read_only = OFF", run: landed}
			})()
			resp := c.unlock()
			l, ok := c.lockFile()
			if landed {
				if !resp.OK {
					t.Fatalf("unlock = %+v, want it done (the statement landed)", resp)
				}
				if ok {
					t.Errorf("lock file stands after an opening that counted: %+v", l)
				}
				if sro, ro := c.flags(); sro || ro {
					t.Errorf("flags %v/%v, want OFF/OFF", sro, ro)
				}
				return
			}
			if resp.OK {
				t.Fatal("unlock reported done though the statement did not land")
			}
			if !ok || !l.OpenDone.IsZero() || !l.OpenedAt.IsZero() {
				t.Errorf("lock = %+v (found %v), want no OpenDone and OpenedAt cleared", l, ok)
			}
		})
	}
}

// giveUpExec sends query as its client giving up: with run it is executed
// first (it lands), then the client reports it ended by its own context.
type giveUpExec struct {
	mysql.Execer
	query string
	run   bool
}

func (g giveUpExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if q != g.query {
		return g.Execer.ExecContext(ctx, q, args...)
	}
	if g.run {
		if _, err := g.Execer.ExecContext(ctx, q, args...); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("klien menyerah dalam test: " + context.DeadlineExceeded.Error())
}

// TestClaimBlipLeavesMasterSelfOpenable (Review Focus 3): a dbpanel_cek
// session takes the claim and drops it again while no lease guard runs: M
// opens itself through its lease session afterwards. With the guard running the
// blip is seen: Claimed, P400, M stays locked.
func TestClaimBlipLeavesMasterSelfOpenable(t *testing.T) {
	blip := func(t *testing.T, c *crashRun, hold time.Duration) {
		t.Helper()
		cs, err := mysql.OpenClaim(context.Background(), vc(c.t, c.m.master.Host(), proto.PeerCred{Host: "127.0.0.1", Port: c.m.master.Port, User: "dbpanel_cek", Password: replPassword}))
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		time.Sleep(hold)
		cs.Close()
	}
	t.Run("guard paused", func(t *testing.T) {
		c := newCrashRun(t)
		blip(t, c, 300*time.Millisecond)
		resp := c.unlock()
		if !resp.OK {
			t.Fatalf("unlock after a blip with no guard = %+v, want M opened through the lease", resp)
		}
		if sro, ro := c.flags(); sro || ro {
			t.Errorf("flags %v/%v, want OFF/OFF", sro, ro)
		}
		if _, ok := c.lockFile(); ok {
			t.Error("the lock file stands")
		}
	})
	t.Run("guard running", func(t *testing.T) {
		defer mysql.SetLeaseGuardEvery(20 * time.Millisecond)()
		c := newCrashRun(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { c.m.r.d.RunLeaseGuard(ctx); close(done) }()
		defer func() { cancel(); <-done }()
		blip(t, c, 600*time.Millisecond)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if l, ok := c.lockFile(); ok && l.Claimed {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		resp := c.unlock()
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "master ini tidak lagi memegang kunci sewa promote") {
			t.Fatalf("unlock after a seen blip = %+v, want P400", resp)
		}
		c.wantLocked("after the refusal")
		l, _ := c.lockFile()
		c.wantClaimedBy(l, "diklaim")
	})
}
