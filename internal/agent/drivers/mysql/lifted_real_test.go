package mysql_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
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
