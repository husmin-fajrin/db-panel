package mysql_test

import (
	"context"
	"strings"
	"testing"
	"time"


	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The tests of rule S (spec 6.10) against a real mysqld. Each runs in its
// own process under the shared mysqld lock.

// abandonedGrant sends a GRANT without lock_wait_timeout from a root session
// and gives up on it after limit: it stays queued on the server, as a
// statement abandoned by its client does (U-D9c, U-D9g).
func abandonedGrant(t *testing.T, r *cmRig, limit time.Duration) {
	t.Helper()
	g, gid := cmPin(t, rootDBOne(t, r))
	gctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	g.ExecContext(gctx, "SET SESSION sql_log_bin=0")
	g.ExecContext(gctx, "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
	t.Logf("GRANT of session %d abandoned after %v; threads: %s", gid, limit, cmProc(t, r.admin))
}

func TestBoundedExecAbandonedNeverLands(t *testing.T) {
	r := cmStart(t)
	b := r.holdBackup(t)
	conn, err := r.admin.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	admin, err := mysql.OpenCLIAdminSession(context.Background(), r.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	// The client gives up long before the 10 s on the server: the context
	// that ends the statement is cut short from outside.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	const grant = "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'"
	start := time.Now()
	err = mysql.BoundedExec(ctx, conn, admin, grant, 10*time.Second, nil)
	took := time.Since(start)
	procAtReturn := cmProc(t, r.admin)
	t.Logf("boundedExec(GRANT) with the backup lock held, client gave up at 3 s: returned after %v: %v; threads at return: %s", took.Round(time.Millisecond), err, procAtReturn)
	if err == nil {
		t.Fatal("the GRANT returned no error under a held backup lock")
	}
	if took < 2*time.Second || took > 10*time.Second {
		t.Errorf("returned after %v, want about 3 s plus the confirmation", took)
	}
	if procAtReturn != "none" {
		t.Errorf("threads at return = %s, want none: the statement must be confirmed stopped before boundedExec returns", procAtReturn)
	}
	b.release(t)
	time.Sleep(3 * time.Second)
	if g := cmGrants(t, r.admin); len(g) != 0 {
		t.Errorf("a marker landed after the backup lock went: %q", g)
	}
	t.Logf("after UNLOCK INSTANCE and 3 s: grants %q; threads %s", cmGrants(t, r.admin), cmProc(t, r.admin))
}

func TestEnsureLockedBoundedWait(t *testing.T) {
	// U-D10 as measured: behind a backup lock alone the re-lock is not held
	// up; behind a statement queued ahead of it, it would wait for its
	// lock_wait_timeout. Since Task 3c the re-lock is a put-back in the S5
	// order: it is sent first, and the writer queued ahead of it (the
	// abandoned GRANT, holding the global lock in IX) is killed, so the
	// re-lock lands within its 2 s; the backup lock holder is spared.
	r := newLockRig(t, guardCandidateKey)
	r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-3"})
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
	replUser(t, r.inst)
	execAll(t, r.db, "SET GLOBAL super_read_only = ON")
	cm := &cmRig{inst: r.inst, admin: r.db}
	r.tick(-time.Hour) // the guard has seen MySQL up and locked
	r.wantLocked("before the race")
	b := cm.holdBackup(t)
	abandonedGrant(t, cm, time.Second)
	// Someone lifted super_read_only (the lift needs nothing from the queue: U-D17a).
	execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
	if sro, ro := readOnly(t, r.db); sro || !ro {
		t.Fatalf("setup: super_read_only=%v read_only=%v, want OFF, ON", sro, ro)
	}
	start := time.Now()
	err := r.d.GuardTick(context.Background(), r.deadline.Add(-time.Hour+time.Second))
	took := time.Since(start)
	procs := cmProc(t, r.db)
	t.Logf("GuardTick behind the backup lock and a queued GRANT: %v after %v; threads: %s", err, took.Round(time.Millisecond), procs)
	if err != nil {
		t.Errorf("GuardTick = %v, want the re-lock to land (S5)", err)
	}
	if took > 4*time.Second {
		t.Errorf("GuardTick took %v, want within the 2 s bound plus a kill round", took)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after the round: super_read_only=%v read_only=%v, want ON, ON", sro, ro)
	}
	if !r.d.TryLockPromoteMu() {
		t.Error("promoteMu is still held after the round returned")
	}
	for _, p := range strings.Split(procs, "] [") {
		if strings.Contains(p, "SET PERSIST") || strings.Contains(p, "GRANT SELECT") {
			t.Errorf("a statement is still on the server: %s", p)
		}
	}
	// The backup lock holder was not killed: it releases its lock itself.
	b.release(t)
	time.Sleep(3 * time.Second)
	var markers int
	if err := r.db.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-nobody'").Scan(&markers); err != nil {
		t.Fatal(err)
	}
	if markers != 0 {
		t.Errorf("the killed GRANT landed after the backup lock went: %d rows", markers)
	}
	wantFlags(t, r.inst, "after the backup lock went", bothOn)
}

func TestLockForPromoteLockWritesBounded(t *testing.T) {
	// Gate case (iii) on today's lockForPromote: its LockWrites behind a
	// statement queued ahead of it (a backup lock, and a GRANT abandoned by
	// its client, both appearing once the marker is written, as the first
	// lock statement leaves). M is writable and stays so.
	m := newLockedMaster(t)
	cm := &cmRig{inst: m.master, admin: rootDB(t, m.master)}
	var b *cmBackup
	armed := false
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		if !armed {
			armed = true
			b = cm.holdBackup(t)
			abandonedGrant(t, cm, time.Second)
		}
		return e
	}))
	start := time.Now()
	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	took := time.Since(start)
	procAtReturn := cmProc(t, cm.admin)
	t.Logf("mysql.lockForPromote behind a queued GRANT and a backup lock: %v after %v; threads at return: %s", resp.Error, took.Round(time.Millisecond), procAtReturn)
	if !armed {
		t.Fatal("the lock statements were never reached")
	}
	if resp.OK || resp.Error == nil {
		t.Fatalf("mysql.lockForPromote = %+v, want a refusal of the lock", resp)
	}
	// Today's text: the first lock statement's own error.
	if !strings.Contains(resp.Error.Message, "kunci master (SET PERSIST super_read_only = ON)") || !strings.Contains(resp.Error.Message, "1205") {
		t.Errorf("answer = %q, want today's text of a first lock statement that failed with 1205", resp.Error.Message)
	}
	if resp.Error.Code == proto.CodeBadParams {
		t.Errorf("answered bad_params after a lock statement was sent: %q", resp.Error.Message)
	}
	// 10 s for the lock statement, then the marker is returned to nobody
	// with its own bound (best effort); never more than the two.
	if took < 9*time.Second || took > 45*time.Second {
		t.Errorf("took %v, want the 10 s of the lock statement plus the confirmation", took)
	}
	for _, p := range strings.Split(procAtReturn, "] [") {
		if strings.Contains(p, "SET PERSIST") {
			t.Errorf("a lock statement is still on the server at return: %s", p)
		}
	}
	b.release(t)
	cmSettle(t, cm.admin, 20*time.Second)
	time.Sleep(3 * time.Second)
	if ro, sro := cmFlags(t, cm.admin); ro || sro {
		t.Errorf("flags %v/%v after the backup lock went, want M writable (OFF/OFF): a lock landed after the failure", ro, sro)
	}
	t.Logf("after UNLOCK INSTANCE and 3 s: flags %s; threads %s", cmFlagsStr(t, cm.admin), cmProc(t, cm.admin))
}
