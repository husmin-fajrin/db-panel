package mysql_test

import (
	"context"
	"database/sql"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// s3LockExec is the flag execer of TestLateLockWritesLandsAfterS3KillReal:
// when the first lock statement of lockForPromote leaves, it (1) takes a
// backup lock with a dbpanel_repl session, (2) queues a root statement that
// holds the global lock in IX while it waits for the backup lock (a waiter
// ahead of LockWrites), (3) ends the driver's admin session for good (S3: the
// statement can no longer be ended from here), and (4) sends the statement
// with a client context that ends well before its bound on the server, so the
// client gives up while it is queued.
type s3LockExec struct {
	mysql.Execer
	fire func()
	once *atomic.Bool
}

func (x s3LockExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if q == "SET PERSIST super_read_only = ON" && x.once.CompareAndSwap(false, true) {
		x.fire()
		gctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return x.Execer.ExecContext(gctx, q, args...)
	}
	return x.Execer.ExecContext(ctx, q, args...)
}

// TestLateLockWritesLandsAfterS3KillReal (spec 6.10 S3, R277; real mysqld):
// lockForPromote on a writable master with a waiter queued ahead of its
// LockWrites behind a backup lock, the driver's admin session gone, and the
// client giving up. The answer is the internal error "master mungkin sudah
// dikunci, jadi kunci promosi dibiarkan berdiri" and the lock file stands.
// When the blocker finishes the late LockWrites lands under that lock: M
// reads 1 1, the marker is the -u marker, the lock file is there.
func TestLateLockWritesLandsAfterS3KillReal(t *testing.T) {
	m := newLockedMaster(t)
	cm := &cmRig{inst: m.master, admin: rootDB(t, m.master)}
	var b *cmBackup
	var waiterDone chan error
	var logged []string
	t.Cleanup(mysql.SetBoundedLog(func(msg string, args ...any) { logged = append(logged, msg) }))
	fired := &atomic.Bool{}
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return s3LockExec{Execer: e, once: fired, fire: func() {
			b = cm.holdBackup(t)
			t.Cleanup(func() { b.conn.ExecContext(context.Background(), "UNLOCK INSTANCE") })
			waiter, wid := cmPin(t, rootDBOne(t, cm))
			waiterDone = make(chan error, 1)
			go func() {
				_, err := waiter.ExecContext(context.Background(), "CREATE DATABASE waiter_ahead")
				waiterDone <- err
			}()
			if !cmWaitState(cm.admin, wid, "Waiting for backup lock", 10*time.Second) {
				t.Errorf("the waiter never waited for the backup lock: %s", cmProc(t, cm.admin))
			}
			a, err := m.r.d.KillSession(context.Background())
			if err != nil {
				t.Errorf("admin session: %v", err)
				return
			}
			a.Close()
		}}
	}))
	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	if !fired.Load() {
		t.Fatal("the lock statements were never reached")
	}
	if resp.OK || resp.Error == nil {
		t.Fatalf("mysql.lockForPromote = %+v, want a refusal", resp)
	}
	t.Logf("lockForPromote answered (code %s): %s", resp.Error.Code, resp.Error.Message)
	t.Logf("S3 log lines: %q", logged)
	marker := func() mysql.PromoteMarker {
		t.Helper()
		mk, err := mysql.ReadOwnMarker(context.Background(), cm.admin)
		if err != nil {
			t.Fatalf("read the marker: %v", err)
		}
		return mk
	}
	t.Logf("after the refusal: flags %s; marker %+v; threads: %s", cmFlagsStr(t, cm.admin), marker(), cmProc(t, cm.admin))

	b.release(t)
	if err := <-waiterDone; err != nil {
		t.Logf("waiter ended with %v", err)
	}
	cmSettle(t, cm.admin, 20*time.Second)
	time.Sleep(3 * time.Second)
	lock, standing, lerr := m.r.d.Pins().ReadLock()
	mk := marker()
	t.Logf("after the blocker finished: flags %s; marker %+v; lock file standing %v (err %v)", cmFlagsStr(t, cm.admin), mk, standing, lerr)
	if got := cmFlagsStr(t, cm.admin); got != cmOnOn {
		t.Errorf("flags after the late LockWrites = %s, want %s", got, cmOnOn)
	}
	if mk.Kind != mysql.MarkerLock || !mk.Lease {
		t.Errorf("marker after the late LockWrites = %+v, want the -u lock marker", mk)
	}
	if lerr != nil {
		t.Fatalf("lock file: %v", lerr)
	}
	// R277: an unconfirmed first lock statement is not a refusal. The answer
	// is the internal error that says the master may be locked already, the
	// lock file is kept (promote_lock.go firstLockFailed), and the late
	// LockWrites lands under that standing lock, so no "-u marker without a
	// lock file" comes of this path.
	const wantTail = "master mungkin sudah dikunci, jadi kunci promosi dibiarkan berdiri"
	if resp.Error.Code != "internal" || !strings.HasSuffix(resp.Error.Message, wantTail) {
		t.Errorf("answer = code %q, %q; want code internal and a text ending %q", resp.Error.Code, resp.Error.Message, wantTail)
	}
	if !standing {
		t.Errorf("no lock file stands after the late LockWrites; want the lock file kept (%+v)", lock)
	}
}
