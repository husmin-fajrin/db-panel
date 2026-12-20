package mysql_test

import (
	"context"
	"database/sql"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// statementsStartingWith is how many statements on the server start with prefix.
func statementsStartingWith(t *testing.T, db *sql.DB, prefix string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID() AND INFO LIKE CONCAT(?, '%')", prefix).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAbandonedNobodyNeverLandsReal (spec 6.10, rule S, real mysqld): the CLI's
// dbp-nobody write on a locked master (WriteNobodyFirst, a lift of
// super_read_only) while a dbpanel_repl session holds the backup lock and the
// S4 check is skipped (a hook, as if the lock were taken after S4 looked). The
// CLI's context is cancelled while its GRANT waits for the backup lock. The
// call returns only once PROCESSLIST no longer shows that GRANT, with the flags
// back at 1 1 and the lock marker untouched; after UNLOCK INSTANCE and a pause
// no new marker lands and the flags stay 1 1.
func TestAbandonedNobodyNeverLandsReal(t *testing.T) {
	ctx := innerDeadline(t, 6*time.Minute)
	inst := testmysql.Start(t, testmysql.Options{})
	replUser(t, inst)
	root := rootDB(t, inst)
	lift := filepath.Join(t.TempDir(), "agent", "lift.lock")
	g := mysql.NewLiftGate(lift)
	name := mysql.LockMarkerName("aaaaaaaabbbbccccddddeeeeeeeeeeee", "0123456789abcdef", 1_800_000_000)
	if err := mysql.MarkPromote(ctx, root, g, name, nil); err != nil {
		t.Fatal(err)
	}
	var replHost string
	if err := root.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_repl'").Scan(&replHost); err != nil {
		t.Fatal(err)
	}
	execAll(t, root, "GRANT BACKUP_ADMIN ON *.* TO 'dbpanel_repl'@'"+replHost+"'",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	wantOnOn := func(when string) {
		t.Helper()
		if sro, ro := readOnly(t, root); !sro || !ro {
			t.Errorf("%s: super_read_only=%v read_only=%v, want ON ON", when, sro, ro)
		}
	}
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = "dbpanel_repl", replPassword, "tcp"
	cfg.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(inst.Port))
	holderDB, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holderDB.Close() })
	holder, err := holderDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	var holderID uint64
	if err := holder.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&holderID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	defer mysql.SetBackupHolderRead(func(context.Context, mysql.RowQuerier) (uint64, string, bool, error) {
		return 0, "", false, nil
	})()
	pins := mustPins(t, t.TempDir())
	agentDB := rootDB(t, inst)

	// The CLI's context ends once the GRANT of the marker waits for the lock.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	seen := make(chan bool, 1)
	go func() {
		ok := cmWaitInfo(root, "GRANT", "Waiting for backup lock", 20*time.Second)
		seen <- ok
		cancel()
	}()
	start := time.Now()
	err = mysql.WriteNobodyFirst(cctx, agentDB, pins, lift)
	took := time.Since(start)
	// Read at once, before anything else is done: the call has returned.
	grantsAtReturn := statementsStartingWith(t, root, "GRANT")
	procs := cmProc(t, root)
	flagsAtReturn := cmFlagsStr(t, root)
	if !<-seen {
		t.Fatalf("the CLI's GRANT was never seen waiting for the backup lock; threads: %s", procs)
	}
	t.Logf("WriteNobodyFirst cancelled mid-GRANT: returned after %v: %v; threads at return: %s; flags %s", took.Round(time.Millisecond), err, procs, flagsAtReturn)
	if err == nil {
		t.Error("WriteNobodyFirst cancelled behind the backup lock = nil")
	}
	if grantsAtReturn != 0 {
		t.Errorf("%d GRANT statements on the server when the CLI returned, want 0 (reported before it was confirmed stopped); threads: %s", grantsAtReturn, procs)
	}
	if flagsAtReturn != cmOnOn {
		t.Errorf("flags when the CLI returned = %s, want %s", flagsAtReturn, cmOnOn)
	}
	if took > 20*time.Second {
		t.Errorf("returned after %v, want within the bound", took)
	}
	wantMarker(t, root, "when the CLI returned", int(mysql.MarkerLock))
	if !cmAlive(root, holderID) {
		t.Error("the backup lock holder was killed")
	}

	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	wantMarker(t, root, "3 s after the lock was released: nothing may land", int(mysql.MarkerLock))
	wantOnOn("3 s after the lock was released")
	if f := flags(t, root); f != "1 1" {
		t.Errorf("flags after the pause = %s, want 1 1", f)
	}
	if n := statementsStartingWith(t, root, "GRANT"); n != 0 {
		t.Errorf("%d GRANT statements still on the server after the pause", n)
	}
	var nobody int
	if err := root.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'dbp-nobody'").Scan(&nobody); err != nil || nobody != 0 {
		t.Errorf("rows of the nobody marker in mysql.db = %d (%v), want 0", nobody, err)
	}
}

// ud9QueuedGrantAndDDL is the second statement of TestPutBackKillsQueuedStatementsReal:
// two sessions behind the backup lock taken in the lift window. A root session
// queues another GRANT of the marker (its client keeps waiting), and, once that
// GRANT waits, an application session with SUPER sends CREATE DATABASE appx.
// The returned wait answers the DDL's error and fails the test unless the
// GRANT's client was told 1317 (query interrupted) as well.
func ud9QueuedGrantAndDDL(t *testing.T, r *cmRig, inWindow bool) (uint64, func() error) {
	gconn, gid := cmPin(t, rootDBOne(t, r))
	app, aid := cmPin(t, rootDBOne(t, r))
	gres := make(chan error, 1)
	ares := make(chan error, 1)
	go func() {
		gconn.ExecContext(context.Background(), "SET SESSION sql_log_bin=0")
		_, err := gconn.ExecContext(context.Background(), "GRANT SELECT ON `dbp-nobody`.* TO dbpanel_repl@'%'")
		gres <- err
	}()
	go func() {
		if !cmWaitState(r.admin, gid, "Waiting for backup lock", 10*time.Second) {
			t.Errorf("the queued GRANT (session %d) never waited for the backup lock: %s", gid, cmProc(t, r.admin))
		}
		_, err := app.ExecContext(context.Background(), "CREATE DATABASE appx")
		ares <- err
	}()
	t.Logf("queued GRANT of session %d (client waiting), application DDL of session %d (SUPER)", gid, aid)
	return aid, func() error {
		gerr := <-gres
		t.Logf("queued GRANT (session %d): %s", gid, cmErrno(gerr))
		if mysqlErrNumber(gerr) != 1317 {
			t.Errorf("the queued GRANT ended with %s, want errno 1317 (killed before the put-back)", cmErrno(gerr))
		}
		return <-ares
	}
}

// TestPutBackKillsQueuedStatementsReal (spec 6.10, R-D11, U-D9h on the CLI
// path, real mysqld): the CLI's marker path lifts super_read_only on a locked
// master, a backup lock is taken in the lift window, and a root session's
// queued GRANT and an application session's CREATE DATABASE (SUPER) wait
// behind it. Both are killed before the put-back (1317 to their clients), the
// backup lock holder is not killed, the path is back within its bound with the
// flags at 1 1 and no P425; after UNLOCK INSTANCE and a pause neither the
// database nor a marker exists.
func TestPutBackKillsQueuedStatementsReal(t *testing.T) {
	err := ud9OrdinaryPath().check(t, ud9QueuedGrantAndDDL, true, 1317)
	if err != nil && (strings.Contains(err.Error(), "belum terpasang lagi") || strings.Contains(err.Error(), "dikarantina")) {
		t.Errorf("the path ended with P425 (%v), want the put-back done and the flags at 1 1 without it", err)
	}
}
