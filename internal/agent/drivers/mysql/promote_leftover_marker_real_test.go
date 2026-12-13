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

// TestWriteNobodyFirstAgainstBackupLock (real mysqld; Task 10 step 3): the
// nobody-first helper on a locked M while a dbpanel_repl session holds the
// backup lock. S4 returns at once with no lift and an error naming the
// session; with S4 skipped the statement is bounded and nothing lands later;
// once the lock is released nobody is written. Both flags read 1 1 throughout.
func TestWriteNobodyFirstAgainstBackupLock(t *testing.T) {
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
	// The backup lock is held by a dbpanel_repl session, as a backup tool
	// run with that account would.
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
	pins := mustPins(t, t.TempDir())
	agentDB := rootDB(t, inst)

	// S4: at once, no lift, the error names the holder.
	start := time.Now()
	err = mysql.WriteNobodyFirst(ctx, agentDB, pins, lift)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("WriteNobodyFirst behind the backup lock took %v, want it at once", took)
	}
	if err == nil || !strings.Contains(err.Error(), strconv.FormatUint(holderID, 10)) {
		t.Errorf("WriteNobodyFirst = %v, want an error naming session %d", err, holderID)
	}
	wantOnOn("after the S4 refusal")
	wantMarker(t, root, "after the S4 refusal", int(mysql.MarkerLock))

	// S4 skipped (a hook): the lift statement is bounded, the call comes
	// back within 12 s, and nothing lands once the lock is released.
	restore := mysql.SetBackupHolderRead(func(context.Context, mysql.RowQuerier) (uint64, string, bool, error) {
		return 0, "", false, nil
	})
	start = time.Now()
	err = mysql.WriteNobodyFirst(ctx, agentDB, pins, lift)
	took := time.Since(start)
	restore()
	if took > 12*time.Second {
		t.Errorf("WriteNobodyFirst with S4 skipped took %v, want within 12 s", took)
	}
	if err == nil {
		t.Error("WriteNobodyFirst with S4 skipped = nil behind the backup lock")
	}
	wantOnOn("after the bounded attempt")
	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	wantMarker(t, root, "3 s after the lock was released: nothing may land", int(mysql.MarkerLock))
	wantOnOn("3 s after the lock was released")
	var queued int
	if err := root.QueryRowContext(ctx, "SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_COMMAND = 'Query' AND PROCESSLIST_INFO LIKE '%dbp-%' AND PROCESSLIST_ID <> CONNECTION_ID()").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Errorf("%d marker statements still queued", queued)
	}

	// Released: nobody is written, the flags stay 1 1.
	if err := mysql.WriteNobodyFirst(ctx, agentDB, pins, lift); err != nil {
		t.Fatalf("WriteNobodyFirst after the release = %v", err)
	}
	wantMarker(t, root, "after the release", int(mysql.MarkerNobody))
	wantOnOn("after nobody")
}
