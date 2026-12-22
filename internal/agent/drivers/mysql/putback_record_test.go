package mysql_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

const putBackRecordJSON = `{"put_back_pending":{"kind":"marker","at":"2026-12-12T10:00:00Z"}}`

// putPutBackRecord writes a put-back record in a lift lock file of its own.
func putPutBackRecord(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(putBackRecordJSON), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantNoPutBackRecord(t *testing.T, path string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(data)) != "" {
		t.Errorf("lift lock file = %q (%v), want the put-back record removed", data, err)
	}
}

// Both openings of the agent remove the put-back record an earlier lift
// left: the next agent start would lock the opened master again.
func TestAgentOpeningsClearPutBackRecord(t *testing.T) {
	t.Run("openMasterWrites", func(t *testing.T) {
		r := newOGRig(t)
		r.d.LiftLock = filepath.Join(t.TempDir(), "lift.lock")
		putPutBackRecord(t, r.d.LiftLock)
		if err := r.d.OpenMasterWrites(context.Background(), r.h); err != nil {
			t.Fatal(err)
		}
		wantNoPutBackRecord(t, r.d.LiftLock)
	})
	t.Run("unlockPromote", func(t *testing.T) {
		r := newOGRig(t)
		r.d.LiftLock = filepath.Join(t.TempDir(), "lift.lock")
		putPutBackRecord(t, r.d.LiftLock)
		r.lockFor(nil)
		if resp := r.unlock(); !resp.OK {
			t.Fatalf("unlock = %+v", resp.Error)
		}
		wantNoPutBackRecord(t, r.d.LiftLock)
	})
}

// TestResumedPutBackLeavesOpenedMasterReal: an agent that starts with a
// stale put-back record beside a live, writable master sends nothing and
// removes the record.
func TestResumedPutBackLeavesOpenedMasterReal(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	r := newRealLd(t, "master", "", testmysql.Options{})
	execAll(t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	path := lockPath(t)
	putPutBackRecord(t, path)
	d := &mysql.Driver{Host: r.d.Host, Creds: r.d.Creds, PinDir: r.dir, Jobs: r.d.Jobs, LiftLock: path}
	d.Register(commands.NewRegistry())
	if !pollLift(ctx, func() bool { release, free := d.LiftGate().TryGuard(); release(); return free }) {
		t.Fatal("the start resume does not end")
	}
	if ro, sro, _ := r.state(); ro || sro {
		t.Errorf("flags after the agent start = %v %v, want the live master writable", ro, sro)
	}
	wantNoPutBackRecord(t, path)
	if p, _ := d.LiftStatus(); p != "" {
		t.Errorf("status = %q, want empty", p)
	}
}

// TestOpeningDuringBackgroundPutBackReal: a put-back is held up by a session
// under LOCK TABLES and its rounds go on in the background; the panel opens
// the master meanwhile. The opening goes through, and once the session ends
// the master is still writable, with the lift lock free and no record.
func TestOpeningDuringBackgroundPutBackReal(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	r := newRealLd(t, "master", "", testmysql.Options{})
	replUser(t, r.inst)
	execAll(t, r.db, "CREATE DATABASE bg_t", "CREATE TABLE bg_t.t (v INT)",
		"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	holder, err := rootDB(t, r.inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	restore := mysql.SetLiftedHook(func(string) {
		if _, err := holder.ExecContext(ctx, "LOCK TABLES bg_t.t WRITE"); err != nil {
			t.Errorf("LOCK TABLES in the lift window: %v", err)
		}
	})
	err = r.d.RealMarkPromote(ctx, r.db, "dbp-nobody")
	restore()
	if _, pending := mysql.IsPutBackPending(err); !pending {
		t.Fatalf("marker write = %v, want P425", err)
	}
	time.Sleep(time.Second) // a background round's put-back waits by now
	start := time.Now()
	if err := r.d.OpenMasterWrites(ctx, r.inst.Host()); err != nil {
		t.Fatalf("opening: %v", err)
	}
	t.Logf("MEASURE opening while a put-back waits: %v", time.Since(start).Round(time.Millisecond))
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if !pollLift(ctx, func() bool { release, free := r.d.LiftGate().TryGuard(); release(); return free }) {
		t.Fatal("the background rounds go on on an opened master")
	}
	if ro, sro, stored := r.state(); ro || sro || stored["super_read_only"] != "OFF" || stored["read_only"] != "OFF" {
		t.Errorf("flags after the blocker ended = %v %v stored %v, want writable", ro, sro, stored)
	}
	wantNoPutBackRecord(t, r.d.LiftLock)
	if p, _ := r.d.LiftStatus(); p != "" {
		t.Errorf("status = %q, want empty", p)
	}
}
