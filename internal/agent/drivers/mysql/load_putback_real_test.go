package mysql_test

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// TestRebuildNamedEndWaitsWithoutLift (I3): a rebuild of named databases
// meets a backup lock at its end-of-rebuild marker. The marker waits (Mn-2)
// without a lift: the load's own lift is put back first, so both flags
// read ON while it waits, and the job ends with P428 at the (shortened)
// bound.
func TestRebuildNamedEndWaitsWithoutLift(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	r := newRebuildRig(t, false)
	defer mysql.SetRebuildNobodyBounds(300*time.Millisecond, 4*time.Second)()
	holder, err := untaggedRootDB(t, r.target).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	reader := rootDB(t, r.target)
	var mu sync.Mutex
	var during []string
	sampled := make(chan struct{})
	defer mysql.SetRebuildEndBegins(func() {
		if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Errorf("LOCK INSTANCE FOR BACKUP: %v", err)
			close(sampled)
			return
		}
		go func() {
			defer close(sampled)
			for i := 0; i < 6; i++ {
				time.Sleep(400 * time.Millisecond)
				var sro, ro bool
				if err := reader.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
					t.Errorf("read flags: %v", err)
					return
				}
				mu.Lock()
				during = append(during, flagsWord(ro, sro))
				mu.Unlock()
			}
		}()
	})()
	start := time.Now()
	done := r.rig.run(t, "mysql.dumpFrom", dumpParams(r.master, "toko"))
	took := time.Since(start)
	<-sampled
	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	t.Logf("job after %v: ok=%v %s; flags while the marker waited: %v", took.Round(time.Millisecond), done.OK, done.Error, during)
	for _, f := range during {
		if f != "1 1" {
			t.Errorf("flags %s while the end-of-rebuild marker waited for the backup lock: it waits under a lift", f)
		}
	}
	mu.Unlock()
	if done.OK || !strings.Contains(done.Error, "kunci backup") {
		t.Errorf("job = ok %v %q, want P428", done.OK, done.Error)
	}
	if sro, ro := readOnly(t, reader); !sro || !ro {
		t.Errorf("flags at the end super_read_only=%v read_only=%v", sro, ro)
	}
}

func flagsWord(ro, sro bool) string {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return b(ro) + " " + b(sro)
}

// TestFullLoadPutBackBehindQueuedDDL (I4): at the end of a full rebuild
// load a backup lock is held and a root DDL waits on it, holding the
// global intention lock (U-D9f's setup on the load path). The put-back is
// bounded and in the S5 order: the DDL is killed (1317) and never runs,
// the flags end ON/ON, the job ends well within a minute.
func TestFullLoadPutBackBehindQueuedDDL(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	r := newRebuildRig(t, false)
	defer mysql.SetRebuildNobodyBounds(300*time.Millisecond, 30*time.Second)()
	app := untaggedRootDB(t, r.target)
	backup, err := app.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	ddl, err := app.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ddl.Close()
	reader := rootDB(t, r.target)
	ddlErr := make(chan error, 1)
	released := make(chan struct{})
	var once sync.Once
	release := func(why string) {
		once.Do(func() {
			t.Logf("backup lock released: %s", why)
			backup.ExecContext(context.WithoutCancel(ctx), "UNLOCK INSTANCE")
			close(released)
		})
	}
	defer release("test end")
	defer mysql.SetTrailerBegins(func() {
		// The body is in: wait until no other session runs a statement.
		quiet := 0
		for quiet < 5 && ctx.Err() == nil {
			var n int
			reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.PROCESSLIST
				WHERE ID <> CONNECTION_ID() AND COMMAND = 'Query' AND USER <> 'event_scheduler'`).Scan(&n)
			if n == 0 {
				quiet++
			} else {
				quiet = 0
			}
			time.Sleep(100 * time.Millisecond)
		}
		if _, err := backup.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Errorf("LOCK INSTANCE FOR BACKUP: %v", err)
			return
		}
		go func() {
			_, err := ddl.ExecContext(ctx, "CREATE TABLE toko.app_ddl (v INT)")
			ddlErr <- err
			release("the DDL ended: " + cmErrno(err))
		}()
		for i := 0; i < 100; i++ {
			var n int
			reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.PROCESSLIST
				WHERE STATE = 'Waiting for backup lock' AND INFO LIKE 'CREATE TABLE toko.app_ddl%'`).Scan(&n)
			if n > 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("trailer about to go in; locks %s", cmMDL(t, reader))
		go func() {
			// The old trailer waits behind the DDL as long as the backup
			// runs: release it after a minute so the test ends.
			select {
			case <-released:
			case <-time.After(60 * time.Second):
				release("watchdog: the put-back stayed queued for a minute")
			}
		}()
	})()
	start := time.Now()
	done := r.rig.run(t, "mysql.dumpFrom", dumpParams(r.master))
	took := time.Since(start)
	var derr error
	select {
	case derr = <-ddlErr:
	case <-time.After(30 * time.Second):
		t.Fatal("the DDL never ended")
	}
	t.Logf("job after %v: ok=%v %s; the DDL: %s", took.Round(time.Millisecond), done.OK, done.Error, cmErrno(derr))
	if mysqlErrNumber(derr) != 1317 {
		t.Errorf("the queued DDL = %s, want 1317 (killed by the put-back's kill loop)", cmErrno(derr))
	}
	var n int
	if err := reader.QueryRow("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'toko' AND TABLE_NAME = 'app_ddl'").Scan(&n); err != nil || n != 0 {
		t.Errorf("the DDL ran on the quarantined server (%d, %v)", n, err)
	}
	if sro, ro := readOnly(t, reader); !sro || !ro {
		t.Errorf("flags at the end super_read_only=%v read_only=%v", sro, ro)
	}
	if !done.OK && !strings.Contains(done.Error, "belum terpasang lagi") {
		t.Errorf("job failed without P425/P425a: %s", done.Error)
	}
	if took > 50*time.Second {
		t.Errorf("job took %v: the put-back was not bounded", took)
	}
}

// TestCloneRebuildEndWaitsWithoutLift (I3, clone path): a clone rebuild's
// restarted server meets a backup lock at the end of the rebuild, with
// super_read_only off (the restart applying whatever CLONE left in
// mysqld-auto.cnf). Read-only is put back before the end-of-rebuild marker
// waits: while it waits both flags read ON, or the put-back answers with
// P425/P425a; never a 10-minute wait with super_read_only off.
func TestCloneRebuildEndWaitsWithoutLift(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	r := newRebuildRig(t, true)
	defer mysql.SetRebuildNobodyBounds(300*time.Millisecond, 8*time.Second)()
	var holder interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
		Close() error
	}
	var mu sync.Mutex
	var during []string
	sampled := make(chan struct{})
	defer mysql.SetRebuildEndBegins(func() {
		// The server has restarted: fresh pools.
		reader := rootDB(t, r.target)
		var sro, ro bool
		if err := reader.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
			t.Errorf("read flags: %v", err)
		}
		t.Logf("flags after the clone restart: %s", flagsWord(ro, sro))
		c, err := untaggedRootDB(t, r.target).Conn(ctx)
		if err != nil {
			t.Errorf("holder session: %v", err)
			close(sampled)
			return
		}
		holder = c
		if _, err := c.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
			t.Errorf("SET GLOBAL super_read_only = OFF: %v", err)
		}
		if _, err := c.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Errorf("LOCK INSTANCE FOR BACKUP: %v", err)
			close(sampled)
			return
		}
		go func() {
			defer close(sampled)
			for i := 0; i < 6; i++ {
				time.Sleep(400 * time.Millisecond)
				var sro, ro bool
				if err := reader.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
					t.Errorf("read flags: %v", err)
					return
				}
				mu.Lock()
				during = append(during, flagsWord(ro, sro))
				mu.Unlock()
			}
		}()
	})()
	start := time.Now()
	done := r.rig.run(t, "mysql.cloneFrom", cloneParams(r.master))
	took := time.Since(start)
	<-sampled
	if holder != nil {
		if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
			t.Fatal(err)
		}
		holder.Close()
	}
	mu.Lock()
	t.Logf("job after %v: ok=%v %s; flags while the end of the rebuild waited: %v", took.Round(time.Millisecond), done.OK, done.Error, during)
	p425 := strings.Contains(done.Error, "belum terpasang lagi")
	off := false
	for _, f := range during {
		if f != "1 1" {
			off = true
		}
	}
	mu.Unlock()
	if off && !p425 {
		t.Errorf("flags %v while the end-of-rebuild marker waited for the backup lock, and no P425/P425a: it waits with read-only off", during)
	}
	if done.OK {
		t.Errorf("job ok with a backup lock held at its end, want P428 or P425/P425a")
	}
	reader := rootDB(t, r.target)
	deadline := time.Now().Add(30 * time.Second)
	for {
		sro, ro := readOnly(t, reader)
		if sro && ro {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("flags at the end super_read_only=%v read_only=%v", sro, ro)
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
}
