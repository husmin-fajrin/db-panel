package mysql_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// TestMeasureAdmittedWriteAfterOnOn (point 3b, a measurement): a write
// that arrives while the quarantine's read_only statement waits (behind a
// running writer) queues behind it; once both flags are ON, does that
// queued write commit, or is it refused? The answer decides whether the
// quarantine needs the S5 kill of admitted writers. Measured: the account
// without SUPER gets 1290 when read_only lands; root's write lands between
// read_only and super_read_only (as any SUPER write may then), never after
// both are ON.
func TestMeasureAdmittedWriteAfterOnOn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE DATABASE m", "CREATE TABLE m.t (v INT)", "CREATE USER app@'%' IDENTIFIED BY 'app-pw'",
		"GRANT INSERT, SELECT ON m.* TO app@'%'")
	root := untaggedRootDB(t, inst)
	cfg, err := gomysql.ParseDSN(inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Passwd, cfg.ConnectionAttributes = "app", "app-pw", ""
	cfg.AllowNativePasswords = true
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	plain := sql.OpenDB(c)
	defer plain.Close()
	for _, tc := range []struct {
		who string
		app *sql.DB
	}{{"root (SUPER)", root}, {"app (no SUPER)", plain}} {
		who, app := tc.who, tc.app
		execAll(t, db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF", "DELETE FROM m.t")
		var onAt, qAt time.Time
		running := make(chan error, 1)
		go func() {
			_, err := app.ExecContext(ctx, "INSERT INTO m.t SELECT SLEEP(2)")
			running <- err
		}()
		time.Sleep(300 * time.Millisecond)
		locked := make(chan error, 1)
		go func() {
			_, err := db.ExecContext(ctx, "SET PERSIST read_only = ON")
			if err == nil {
				_, err = db.ExecContext(ctx, "SET PERSIST super_read_only = ON")
			}
			onAt = time.Now()
			locked <- err
		}()
		time.Sleep(300 * time.Millisecond)
		queued := make(chan error, 1)
		go func() {
			_, err := app.ExecContext(ctx, "INSERT INTO m.t VALUES (42)")
			qAt = time.Now()
			queued <- err
		}()
		time.Sleep(300 * time.Millisecond)
		t.Logf("%s: threads while the read_only statement waits: %s", who, cmProc(t, db))
		werr, lerr, qerr := <-running, <-locked, <-queued
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM m.t WHERE v = 42").Scan(&n); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: running writer: %v; lock statements: %v; the write queued behind read_only: %v; its row committed: %v; it ended %v after both flags were ON; flags %s",
			who, werr, lerr, qerr, n == 1, qAt.Sub(onAt), flags(t, db))
		// Measured (MySQL 8.0): no queued write commits once both flags are
		// ON; a SUPER one lands between read_only and super_read_only, as
		// any SUPER write may then. The quarantine needs no S5 kill.
		if n == 1 && qAt.After(onAt) {
			t.Errorf("%s: the queued write committed after both flags were ON", who)
		}
	}
}
