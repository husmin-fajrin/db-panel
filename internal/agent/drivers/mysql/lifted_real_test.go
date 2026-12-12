package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// innerDeadline is the test's own bound, well below the process timeout, so
// that a hang fails the test and its cleanup stops its mysqld.
func innerDeadline(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// pollLift polls cond every 100 ms until ctx ends.
func pollLift(ctx context.Context, cond func() bool) bool {
	for {
		if cond() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// TestPutBackPendingResumedAtStart (Mn-3): an agent that stopped with a
// put-back pending finds the record in the lift lock file at its start and
// puts super_read_only back before any lift: a lift meanwhile is refused,
// P425 is in the status while a writer holds the put-back up, and 1 1 is
// reached without a new lift; the record is then removed.
func TestPutBackPendingResumedAtStart(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, _, _ := liftedServer(t, "1 0")
	path := lockPath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := `{"put_back_pending":{"kind":"load","at":"2026-12-12T10:00:00Z"}}`
	if err := os.WriteFile(path, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	// A root session under LOCK TABLES ... WRITE holds the global lock in
	// IX until it unlocks: KILL QUERY does not end it (it runs nothing), so
	// the first rounds fail.
	execAll(t, db, "CREATE DATABASE IF NOT EXISTS resume_t", "CREATE TABLE IF NOT EXISTS resume_t.t (v INT)")
	holder, err := rootDB(t, inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "LOCK TABLES resume_t.t WRITE"); err != nil {
		t.Fatal(err)
	}

	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	ev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := &mysql.Driver{Host: inst.HostWith(creds), Creds: creds, Jobs: runner, LiftLock: path}
	d.Register(commands.NewRegistry())

	if _, err := d.LiftGate().Begin(ctx, db, func(string, string, ...any) {}); err == nil {
		t.Fatal("a lift while the put-back is pending at start was not refused")
	} else {
		t.Logf("lift during the resumed put-back: %v", err)
	}
	if !pollLift(ctx, func() bool { p, _ := d.LiftStatus(); return strings.Contains(p, "sambungan id") }) {
		t.Fatalf("no P425 in the status while the writer holds the put-back up; flags %s", flags(t, db))
	}
	p, _ := d.LiftStatus()
	t.Logf("status while held up: %s", p)
	if got := flags(t, db); got != "1 0" {
		t.Fatalf("flags while held up = %s, want 1 0", got)
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if !pollLift(ctx, func() bool { return flags(t, db) == "1 1" }) {
		t.Fatal("not back at 1 1 after the writer went")
	}
	if !pollLift(ctx, func() bool {
		release, free := d.LiftGate().TryGuard()
		release()
		return free
	}) {
		t.Fatal("lift lock still held after 1 1")
	}
	if p, _ := d.LiftStatus(); p != "" {
		t.Errorf("status after 1 1 = %q, want empty", p)
	}
	if data, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(data)) != "" {
		t.Errorf("lift lock file after 1 1 = %q (%v), want the record removed", data, err)
	}
}

// TestAgentCommandFailsWithP425AfterFirstRound (Mn-4): a panel command
// whose lift cannot be put back (a writer under LOCK TABLES holds the
// global lock) is answered as failed with P425 after the first round,
// about 5 s; the rounds go on holding the lift lock and reach 1 1 once the
// writer goes, without a new command.
func TestAgentCommandFailsWithP425AfterFirstRound(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, _, _ := liftedServer(t, "1 0")
	execAll(t, db, "CREATE DATABASE IF NOT EXISTS mn4", "CREATE TABLE IF NOT EXISTS mn4.t (v INT)", "SET GLOBAL super_read_only = ON")
	reg := commands.NewRegistry()
	d := &mysql.Driver{Host: inst.Host(), PinDir: pinDir(t, "replica", "127.0.0.1:3306"), LiftLock: lockPath(t),
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	d.Register(reg)
	r := &pinRig{t: t, reg: reg, d: d}

	holder, err := rootDB(t, inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	// A root session arriving in the lift window takes LOCK TABLES ...
	// WRITE: it holds the global lock in IX until it unlocks, and KILL
	// QUERY does not end it (it runs nothing).
	defer mysql.SetLiftedHook(func(string) {
		if _, err := holder.ExecContext(ctx, "LOCK TABLES mn4.t WRITE"); err != nil {
			t.Errorf("LOCK TABLES in the lift window: %v", err)
		}
	})()
	start := time.Now()
	resp := r.dispatch("mysql.createReplUser", proto.ReplUserParams{User: "dbpanel_repl", FromHost: "%", Password: "rahasia-mn4"})
	took := time.Since(start)
	t.Logf("createReplUser with the put-back held up: %+v after %v", resp.Error, took.Round(time.Millisecond))
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "belum terpasang lagi") {
		t.Fatalf("createReplUser = %+v, want failed with P425", resp)
	}
	if took > 20*time.Second {
		t.Errorf("answered after %v, want after the first 5 s round", took)
	}
	if p, _ := d.LiftStatus(); !strings.Contains(p, "belum terpasang lagi") {
		t.Errorf("status = %q, want P425", p)
	}
	release, free := d.LiftGate().TryGuard()
	release()
	if free {
		t.Error("lift lock released while not 1 1")
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if !pollLift(ctx, func() bool { return flags(t, db) == "1 1" }) {
		t.Fatal("not back at 1 1 after the writer went")
	}
	if !pollLift(ctx, func() bool { p, _ := d.LiftStatus(); return p == "" }) {
		t.Error("status not cleared after 1 1")
	}
}

// TestStatusPutBackPending: mysql.status and the health snapshot carry P425
// while a put-back is pending, and nothing once 1 1 is back.
func TestStatusPutBackPending(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, _, _ := liftedServer(t, "1 0")
	execAll(t, db, "CREATE DATABASE IF NOT EXISTS st", "CREATE TABLE IF NOT EXISTS st.t (v INT)", "SET GLOBAL super_read_only = ON")
	reg := commands.NewRegistry()
	d := &mysql.Driver{Host: inst.Host(), PinDir: pinDir(t, "replica", "127.0.0.1:3306"), LiftLock: lockPath(t),
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	d.Register(reg)
	r := &pinRig{t: t, reg: reg, d: d}
	holder, err := rootDB(t, inst).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	defer mysql.SetLiftedHook(func(string) {
		if _, err := holder.ExecContext(ctx, "LOCK TABLES st.t WRITE"); err != nil {
			t.Errorf("LOCK TABLES in the lift window: %v", err)
		}
	})()
	status := func() proto.MySQLStatus {
		t.Helper()
		resp := r.dispatch("mysql.status", nil)
		if !resp.OK {
			t.Fatalf("mysql.status = %+v", resp.Error)
		}
		var st proto.MySQLStatus
		if err := json.Unmarshal(resp.Result, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); st.PutBackPending != "" || st.LiftEscalated != "" {
		t.Fatalf("status before any lift = %q %q, want empty", st.PutBackPending, st.LiftEscalated)
	}
	r.dispatch("mysql.createReplUser", proto.ReplUserParams{User: "dbpanel_repl", FromHost: "%", Password: "rahasia-st"})
	st := status()
	t.Logf("status while pending: %q", st.PutBackPending)
	if !strings.Contains(st.PutBackPending, "belum terpasang lagi") || !strings.Contains(st.PutBackPending, "sambungan id") {
		t.Errorf("PutBackPending = %q, want P425 naming the blocker", st.PutBackPending)
	}
	if snap := d.Snapshot(ctx); snap.PutBackPending != st.PutBackPending {
		t.Errorf("snapshot PutBackPending = %q, want the status's", snap.PutBackPending)
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if !pollLift(ctx, func() bool { return flags(t, db) == "1 1" }) {
		t.Fatal("not back at 1 1")
	}
	if !pollLift(ctx, func() bool { return status().PutBackPending == "" }) {
		t.Error("PutBackPending not cleared at 1 1")
	}
}

// TestRebuildEndWaitsBackupLockThenP428 (Mn-2, 10 min shortened by a seam):
// at rebuild end, dbp-nobody waits while a backup lock is visible (S4: no
// GRANT is sent behind it) and is retried; past the bound the job fails
// with P428 naming the holder. Released in time, the marker is written.
func TestRebuildEndWaitsBackupLockThenP428(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	r := cmStart(t)
	execAll(t, r.admin, "SET GLOBAL super_read_only = ON")
	defer mysql.SetRebuildNobodyBounds(300*time.Millisecond, 2*time.Second)()
	markers := func() int {
		var n int
		if err := r.admin.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	g := mysql.NewLiftGate(lockPath(t))
	log := &liftLog{}

	b := r.holdBackup(t)
	start := time.Now()
	err := mysql.MarkNobodyAtRebuildEnd(ctx, r.admin, g, log.logf)
	took := time.Since(start)
	t.Logf("backup lock held throughout: %v after %v", err, took.Round(time.Millisecond))
	want := "sambungan id " + strconv.FormatUint(b.id, 10)
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Ulangi dari tahap ini") {
		t.Fatalf("err = %v, want P428 naming %s", err, want)
	}
	if took < 2*time.Second || took > 10*time.Second {
		t.Errorf("gave up after %v, want the 2 s bound", took)
	}
	if n := markers(); n != 0 {
		t.Errorf("%d marker rows written behind the backup lock", n)
	}
	if got := flags(t, r.admin); got != "1 1" {
		t.Errorf("flags = %s, want 1 1 (nothing lifted)", got)
	}
	if procs := cmProc(t, r.admin); strings.Contains(procs, "GRANT") {
		t.Errorf("a GRANT is queued behind the backup lock: %s", procs)
	}

	// Released within the bound: the next try writes the marker.
	time.AfterFunc(700*time.Millisecond, func() { b.conn.ExecContext(context.Background(), "UNLOCK INSTANCE") })
	if err := mysql.MarkNobodyAtRebuildEnd(ctx, r.admin, g, log.logf); err != nil {
		t.Fatalf("with the backup lock released in time: %v", err)
	}
	if n := markers(); n == 0 {
		t.Error("dbp-nobody not written after the backup lock went")
	}
	if got := flags(t, r.admin); got != "1 1" {
		t.Errorf("flags after the marker = %s, want 1 1", got)
	}
}

// TestQuarantineNobodyWaitsOnBackupLock: on a quarantined server whose
// lock marker must become dbp-nobody, a visible backup lock makes the
// guard wait (S4): no lift, no GRANT queued behind the lock, the round
// only logs; the next round after the lock went writes dbp-nobody.
func TestQuarantineNobodyWaitsOnBackupLock(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	r, ml := quarantinedWithLockMarker(t)
	holder, err := r.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	before := ml.n()
	start := time.Now()
	err = r.d.GuardTick(ctx, time.Now())
	took := time.Since(start)
	t.Logf("guard round with the backup lock held: %v after %v; marker calls %+v", err, took.Round(time.Millisecond), ml.all()[before:])
	if took > 5*time.Second {
		t.Errorf("guard round took %v behind the backup lock", took)
	}
	if procs := cmProc(t, r.db); strings.Contains(procs, "GRANT") || strings.Contains(procs, "super_read_only") {
		t.Errorf("a statement is queued behind the backup lock: %s", procs)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("flags after the round: super_read_only=%v read_only=%v, want ON ON", sro, ro)
	}
	if m, err := mysql.ReadOwnMarker(ctx, r.db); err != nil || m.Kind == mysql.MarkerNobody {
		t.Errorf("marker after the round = %v (%v), want the old one kept while the backup lock stands", m, err)
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	// The next try comes after the guard's back-off.
	if err := r.d.GuardTick(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, r.db, "after the backup lock went", int(mysql.MarkerNobody))
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("flags after nobody: super_read_only=%v read_only=%v, want ON ON", sro, ro)
	}
}

// TestPutBackSparesTheOtherProcessSessions (S5 exclusion, across
// processes): a root session tagged as the agent's or root's CLI's
// (program_name, as DSN tags them) running a write while a put-back waits
// is not killed: the put-back waits for it. The same write from an
// untagged session is killed (1317).
func TestPutBackSparesTheOtherProcessSessions(t *testing.T) {
	ctx := innerDeadline(t, 3*time.Minute)
	inst, db, g, _ := liftedServer(t, "1 1")
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE IF NOT EXISTS xp", "CREATE TABLE IF NOT EXISTS xp.t (v INT)",
		"SET GLOBAL super_read_only = ON")
	open := func(tag bool) *sql.DB {
		if tag {
			return rootDB(t, inst) // DSN tags every session as the agent's
		}
		return untaggedRootDB(t, inst)
	}
	for _, tc := range []struct {
		name   string
		tagged bool
	}{{"tagged", true}, {"untagged", false}} {
		writer := open(tc.tagged)
		h, err := g.Begin(ctx, db, func(string, string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := writer.ExecContext(ctx, "INSERT INTO xp.t SELECT SLEEP(3)")
			done <- err
		}()
		time.Sleep(500 * time.Millisecond)
		start := time.Now()
		eerr := h.End()
		took := time.Since(start)
		werr := <-done
		var v int
		if err := db.QueryRow("SELECT v FROM xp.t ORDER BY v DESC LIMIT 1").Scan(&v); err != nil {
			t.Fatal(err)
		}
		execAll(t, db, "SET GLOBAL super_read_only = OFF", "DELETE FROM xp.t", "SET GLOBAL super_read_only = ON")
		t.Logf("%s writer: put-back %v after %v; the writer's INSERT: %v", tc.name, eerr, took.Round(time.Millisecond), werr)
		if eerr != nil {
			t.Errorf("%s: put-back = %v", tc.name, eerr)
		}
		if got := flags(t, db); got != "1 1" {
			t.Errorf("%s: flags = %s, want 1 1", tc.name, got)
		}
		if tc.tagged {
			if werr != nil {
				t.Errorf("tagged: the other process's write was ended: %v", werr)
			}
			if v != 0 {
				t.Errorf("tagged: SLEEP returned %d, want 0 (not killed)", v)
			}
			if took < time.Second {
				t.Errorf("tagged: put-back landed after %v, before the write it waits for ended", took)
			}
		} else {
			// KILL QUERY ends SLEEP early (it returns 1).
			if v != 1 || took > time.Second {
				t.Errorf("untagged: SLEEP returned %d, put-back after %v; want it killed (1) and the put-back at once", v, took)
			}
		}
	}
}
