package mysql_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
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
// processes, R231): the own sessions of the agent and of root's CLI are
// known by connection id through the registry beside the lift lock. A
// write running in another process through the agent's bounded path, or
// in root's CLI lift, is not killed while a put-back waits: the put-back
// waits for it. A root session that carries the agent's program_name tag
// itself is killed (KILL QUERY ends SLEEP: it returns 1), and so is a
// session the registry names for an earlier run of the server.
func TestPutBackSparesTheOtherProcessSessions(t *testing.T) {
	ctx := innerDeadline(t, 4*time.Minute)
	inst, db, g, path := liftedServer(t, "1 1")
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "CREATE DATABASE IF NOT EXISTS xp", "CREATE TABLE IF NOT EXISTS xp.t (v INT)",
		"SET GLOBAL super_read_only = ON")
	var uuid string
	var boot int64
	if err := db.QueryRowContext(ctx, `SELECT @@server_uuid, CAST(UNIX_TIMESTAMP() - (SELECT VARIABLE_VALUE FROM performance_schema.global_status
		WHERE VARIABLE_NAME = 'Uptime') AS SIGNED)`).Scan(&uuid, &boot); err != nil {
		t.Fatal(err)
	}
	const write = "INSERT INTO xp.t SELECT SLEEP(3)"
	// sleeping waits until a session runs the write's SLEEP; its id.
	sleeping := func() int64 {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var id int64
			err := db.QueryRowContext(ctx, "SELECT ID FROM information_schema.PROCESSLIST WHERE INFO = ? AND STATE = 'User sleep'", write).Scan(&id)
			if err == nil {
				return id
			}
		}
		t.Fatal("the write never reached its SLEEP")
		return 0
	}
	for _, tc := range []struct {
		name  string
		spare bool
		// start runs the write; it answers what the write's own side saw.
		start func(t *testing.T) (answer func() string)
		// registry, when set, writes a registry file for the write's id.
		registry func(id int64) string
	}{
		{name: "agent process", spare: true, start: func(t *testing.T) func() string { return ownSessionChild(t, "agent", inst, path, write) }},
		{name: "root CLI process", spare: true, start: func(t *testing.T) func() string { return ownSessionChild(t, "cli", inst, path, write) }},
		{name: "self-tagged root session", start: func(t *testing.T) func() string { return goWrite(ctx, rootDB(t, inst), write) }},
		{name: "registered for this run", spare: true, start: func(t *testing.T) func() string { return goWrite(ctx, untaggedRootDB(t, inst), write) },
			registry: func(id int64) string { return fmt.Sprintf("%d %s %d\n", id, uuid, boot) }},
		{name: "registered for an earlier run", start: func(t *testing.T) func() string { return goWrite(ctx, untaggedRootDB(t, inst), write) },
			registry: func(id int64) string { return fmt.Sprintf("%d %s %d\n", id, uuid, boot-3600) }},
	} {
		h, err := g.Begin(ctx, db, func(string, string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		answer := tc.start(t)
		id := sleeping()
		reg := filepath.Join(filepath.Dir(path), "own-sessions.999999990")
		if tc.registry != nil {
			if err := os.WriteFile(reg, []byte(tc.registry(id)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		eerr := h.End()
		took := time.Since(start)
		got := answer()
		os.Remove(reg)
		var v int
		if err := db.QueryRow("SELECT v FROM xp.t ORDER BY v DESC LIMIT 1").Scan(&v); err != nil {
			t.Fatalf("%s: %v (the write's side: %s)", tc.name, err, got)
		}
		execAll(t, db, "SET GLOBAL super_read_only = OFF", "DELETE FROM xp.t", "SET GLOBAL super_read_only = ON")
		t.Logf("%s (session %d): put-back %v after %v; SLEEP returned %d; the write's side: %s", tc.name, id, eerr,
			took.Round(time.Millisecond), v, got)
		if eerr != nil {
			t.Errorf("%s: put-back = %v", tc.name, eerr)
		}
		if f := flags(t, db); f != "1 1" {
			t.Errorf("%s: flags = %s, want 1 1", tc.name, f)
		}
		if tc.spare {
			if v != 0 || took < time.Second {
				t.Errorf("%s: SLEEP returned %d, put-back after %v; want it spared (0) and the put-back after it", tc.name, v, took)
			}
		} else if v != 1 || took > time.Second {
			t.Errorf("%s: SLEEP returned %d, put-back after %v; want it killed (1) and the put-back at once", tc.name, v, took)
		}
	}
}

// goWrite runs q on db in the background; answer waits for its error.
func goWrite(ctx context.Context, db *sql.DB, q string) func() string {
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, q)
		done <- err
	}()
	return func() string { return fmt.Sprintf("%v", <-done) }
}

// ownSessionChild runs q in a process of its own (TestOwnSessionChild):
// as the agent does (boundedExec) or as root's CLI does (LiftedCLI), on an
// untagged session; answer waits for the child's last line.
func ownSessionChild(t *testing.T, as string, inst *testmysql.Instance, lock, q string) func() string {
	t.Helper()
	cfg, err := gomysql.ParseDSN(inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnectionAttributes = ""
	cmd := exec.Command(os.Args[0], "-test.run=^TestOwnSessionChild$", "-test.v")
	cmd.Env = append(os.Environ(), "DBP_OWN_CHILD="+as, "DBP_OWN_DSN="+cfg.FormatDSN(), "DBP_OWN_LOCK="+lock, "DBP_OWN_Q="+q)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		last := ""
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "DONE ") {
				last = sc.Text()
			}
		}
		cmd.Wait()
		done <- last
	}()
	return func() string { return <-done }
}

// TestOwnSessionChild is the other process of
// TestPutBackSparesTheOtherProcessSessions; it does nothing on its own.
func TestOwnSessionChild(t *testing.T) {
	as := os.Getenv("DBP_OWN_CHILD")
	if as == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := sql.Open("mysql", os.Getenv("DBP_OWN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	lock, q := os.Getenv("DBP_OWN_LOCK"), os.Getenv("DBP_OWN_Q")
	switch as {
	case "agent":
		mysql.NewLiftGate(lock) // the driver's gate: its directory is the registry's
		err = mysql.BoundedExec(ctx, c, nil, q, 20*time.Second, nil)
	case "cli":
		// The CLI tries the lift lock first (held here by the test's lift).
		if release, lerr := mysql.AcquireLiftLock(lock); lerr == nil {
			release()
		}
		err = mysql.LiftedCLI(ctx, db, c, func() bool { return false }, func(string, string, ...any) {},
			func(ctx context.Context, c *sql.Conn) error {
				_, err := c.ExecContext(ctx, q)
				return err
			})
	}
	fmt.Printf("DONE %v\n", err)
}
