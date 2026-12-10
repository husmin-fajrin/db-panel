package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// markerName is a lock marker schema name: "dbp-" + 32 hex + "-" + 16 hex +
// "-" + 8 hex (62 characters).
const markerName = "dbp-0123456789abcdef0123456789abcdef-fedcba9876543210-0a1b2c3d"

// markerRig is one instance with the replication account made as
// createReplUser makes it, plus a second host row that does not match the
// test connections.
type markerRig struct {
	inst *testmysql.Instance
	root *sql.DB
}

func newMarkerRig(t *testing.T) *markerRig {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	for _, host := range []string{"%", "10.9.9.9"} {
		if err := mysql.CreateReplUser(context.Background(), inst.Host(),
			proto.ReplUserParams{User: "dbpanel_repl", FromHost: host, Password: replPassword}); err != nil {
			t.Fatal(err)
		}
	}
	return &markerRig{inst: inst, root: rootDB(t, inst)}
}

// asUser opens a pool for user over the instance's socket.
func (r *markerRig) asUser(t *testing.T, user, password string) *sql.DB {
	t.Helper()
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd = user, password
	cfg.Net, cfg.Addr = "unix", r.inst.Socket
	cfg.AllowNativePasswords = true
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db
}

// grantLines runs SHOW GRANTS FOR CURRENT_USER() on one session, after
// sessionSets (statements run first on that session).
func grantLines(t *testing.T, db *sql.DB, sessionSets ...string) []string {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range sessionSets {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows, err := conn.QueryContext(ctx, "SHOW GRANTS FOR CURRENT_USER()")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func linesWith(lines []string, sub string) []string {
	var out []string
	for _, l := range lines {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return out
}

// grantMarker is how the old master's agent writes the marker: outside the
// binary log, as the admin account.
func grantMarker(t *testing.T, db *sql.DB, name string) error {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin=0"); err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, "GRANT SELECT ON `"+name+"`.* TO dbpanel_repl@'%'")
	return err
}

func mysqlErrNumber(err error) uint16 {
	var me *gomysql.MySQLError
	if errors.As(err, &me) {
		return me.Number
	}
	return 0
}

// TestMarkerMeasurements measures the MySQL facts the promote lock marker
// relies on (spec 12, U-AG1-1 ... U-AG1-5) on a real mysqld.
func TestMarkerMeasurements(t *testing.T) {
	if got := len(markerName); got != 62 {
		t.Fatalf("markerName is %d characters, want 62", got)
	}

	t.Run("U1_ShowGrantsReadsMarker", func(t *testing.T) {
		r := newMarkerRig(t)
		repl := r.asUser(t, "dbpanel_repl", replPassword)
		session := []string{"SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''"}
		want := "ON `" + markerName + "`.*"

		before := grantLines(t, repl, session...)
		t.Logf("before GRANT: %q", before)
		if got := linesWith(before, markerName); len(got) != 0 {
			t.Fatalf("marker present before the GRANT: %q", got)
		}

		if err := grantMarker(t, r.root, markerName); err != nil {
			t.Fatal(err)
		}
		check := func(label string, sets ...string) {
			lines := grantLines(t, repl, sets...)
			t.Logf("%s: %q", label, lines)
			got := linesWith(lines, want)
			if len(got) != 1 {
				t.Fatalf("%s: %d grant lines contain %s, want 1: %q", label, len(got), want, lines)
			}
			if n := len(linesWith(lines, markerName)); n != 1 {
				t.Fatalf("%s: %d lines name the marker, want 1", label, n)
			}
			if !strings.Contains(got[0], "GRANT SELECT ON") {
				t.Fatalf("%s: unexpected line %q", label, got[0])
			}
		}
		check("session sets only", session...)

		// Global ANSI_QUOTES and sql_quote_show_create=OFF; the session
		// sets still make the line read the same.
		var oldMode string
		if err := r.root.QueryRow("SELECT @@global.sql_mode").Scan(&oldMode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.root.Exec("SET GLOBAL sql_mode=?", oldMode) })
		execAll(t, r.root,
			"SET GLOBAL sql_mode = CONCAT(@@global.sql_mode, ',ANSI_QUOTES')",
			"SET GLOBAL sql_quote_show_create=OFF")
		var gm string
		var gq int
		if err := r.root.QueryRow("SELECT @@global.sql_mode, @@global.sql_quote_show_create").Scan(&gm, &gq); err != nil {
			t.Fatal(err)
		}
		t.Logf("global sql_mode=%q sql_quote_show_create=%d", gm, gq)
		if !strings.Contains(gm, "ANSI_QUOTES") || gq != 0 {
			t.Fatalf("global settings not applied: %q %d", gm, gq)
		}
		// A new pool, so the new connections take the new globals.
		repl2 := r.asUser(t, "dbpanel_repl", replPassword)
		t.Logf("global settings, no session sets (raw): %q", grantLines(t, repl2))
		lines := grantLines(t, repl2, session...)
		t.Logf("global ANSI_QUOTES + OFF, session sets: %q", lines)
		if got := linesWith(lines, want); len(got) != 1 {
			t.Fatalf("under global ANSI_QUOTES/OFF: %d lines contain %s, want 1: %q", len(got), want, lines)
		}
	})

	t.Run("U2_ReplAndDumpCannotGrant", func(t *testing.T) {
		r := newMarkerRig(t)
		execAll(t, r.root,
			"CREATE USER dbpanel_dump_x@'%' IDENTIFIED BY "+sqlLiteral(dumpPassword),
			"GRANT SELECT, FLUSH_TABLES, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT ON *.* TO dbpanel_dump_x@'%'")
		accounts := map[string]*sql.DB{
			"dbpanel_repl":   r.asUser(t, "dbpanel_repl", replPassword),
			"dbpanel_dump_x": r.asUser(t, "dbpanel_dump_x", dumpPassword),
		}
		allowed := map[uint16]bool{1044: true, 1045: true, 1227: true, 1410: true}
		for name, db := range accounts {
			for _, stmt := range []string{
				"GRANT SELECT ON `" + markerName + "`.* TO dbpanel_repl@'%'",
				"REVOKE SELECT ON `" + markerName + "`.* FROM dbpanel_repl@'%'",
			} {
				_, err := db.Exec(stmt)
				n := mysqlErrNumber(err)
				t.Logf("%s: %s -> error %d: %v", name, stmt, n, err)
				if err == nil || !allowed[n] {
					t.Fatalf("%s: %s: error %d (%v), want one of 1044, 1045, 1227, 1410", name, stmt, n, err)
				}
			}
		}
		// The failed attempts left nothing behind.
		if got := linesWith(grantLines(t, accounts["dbpanel_repl"]), markerName); len(got) != 0 {
			t.Fatalf("marker appeared: %q", got)
		}
	})

	t.Run("U3_NoBinlogAndReadOnlyRules", func(t *testing.T) {
		r := newMarkerRig(t)
		read := func() (gtid, file string, pos uint64) {
			if err := r.root.QueryRow("SELECT @@global.gtid_executed").Scan(&gtid); err != nil {
				t.Fatal(err)
			}
			var doDB, ignoreDB, execSet string
			if err := r.root.QueryRow("SHOW MASTER STATUS").Scan(&file, &pos, &doDB, &ignoreDB, &execSet); err != nil {
				t.Fatal(err)
			}
			return
		}
		g0, f0, p0 := read()
		if err := grantMarker(t, r.root, markerName); err != nil {
			t.Fatal(err)
		}
		g1, f1, p1 := read()
		t.Logf("before: gtid_executed=%q %s:%d; after GRANT with sql_log_bin=0: gtid_executed=%q %s:%d", g0, f0, p0, g1, f1, p1)
		if g0 != g1 || f0 != f1 || p0 != p1 {
			t.Fatalf("the GRANT changed the binary log state")
		}
		if got := linesWith(grantLines(t, r.asUser(t, "dbpanel_repl", replPassword)), markerName); len(got) != 1 {
			t.Fatalf("the GRANT did not take effect: %q", got)
		}
		// Control: the same GRANT with the binary log on is logged.
		// (A pooled connection may still carry sql_log_bin=0 from above.)
		cc, err := r.root.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{"SET SESSION sql_log_bin=1", "GRANT SELECT ON `" + markerName + "x`.* TO dbpanel_repl@'%'"} {
			if _, err := cc.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		cc.Close()
		g2, _, p2 := read()
		t.Logf("control, GRANT with sql_log_bin=1: gtid_executed=%q position %d", g2, p2)
		if g2 == g1 || p2 == p1 {
			t.Fatalf("control GRANT with the binary log on did not move gtid_executed/position: the measurement cannot tell")
		}

		// Read-only rules, on a second marker name so each GRANT does something.
		second := markerName[:len(markerName)-1] + "e"
		grantSecond := func() error {
			conn, err := r.root.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.ExecContext(context.Background(), "SET SESSION sql_log_bin=0"); err != nil {
				t.Fatal(err)
			}
			_, err = conn.ExecContext(context.Background(), "GRANT SELECT ON `"+second+"`.* TO dbpanel_repl@'%'")
			return err
		}
		t.Cleanup(func() { r.root.Exec("SET GLOBAL super_read_only=OFF"); r.root.Exec("SET GLOBAL read_only=OFF") })
		execAll(t, r.root, "SET GLOBAL read_only=ON", "SET GLOBAL super_read_only=ON")
		err = grantSecond()
		t.Logf("GRANT with super_read_only=ON: error %d: %v", mysqlErrNumber(err), err)
		if err == nil {
			t.Fatalf("GRANT succeeded with super_read_only=ON")
		}
		if got := linesWith(grantLines(t, r.asUser(t, "dbpanel_repl", replPassword)), second); len(got) != 0 {
			t.Fatalf("refused GRANT left a marker: %q", got)
		}
		execAll(t, r.root, "SET GLOBAL super_read_only=OFF") // read_only stays ON
		var ro, sro int
		if err := r.root.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		if ro != 1 || sro != 0 {
			t.Fatalf("flags are %d/%d, want read_only=1 super_read_only=0", ro, sro)
		}
		if err := grantSecond(); err != nil {
			t.Fatalf("GRANT with only read_only=ON failed: %v", err)
		}
		t.Logf("GRANT with only read_only=ON (admin): ok")
		if got := linesWith(grantLines(t, r.asUser(t, "dbpanel_repl", replPassword)), second); len(got) != 1 {
			t.Fatalf("GRANT with read_only=ON left %d lines, want 1", len(got))
		}
	})

	t.Run("U4_SurvivesRestart", func(t *testing.T) {
		r := newMarkerRig(t)
		if err := grantMarker(t, r.root, markerName); err != nil {
			t.Fatal(err)
		}
		r.inst.Restart(t)
		repl := r.asUser(t, "dbpanel_repl", replPassword)
		lines := grantLines(t, repl, "SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''")
		t.Logf("after restart: %q", lines)
		if got := linesWith(lines, "ON `"+markerName+"`.*"); len(got) != 1 {
			t.Fatalf("after restart %d marker lines, want 1: %q", len(got), lines)
		}
	})

	t.Run("U5_StartTimeAndInitFile", func(t *testing.T) {
		r := newMarkerRig(t)
		repl := r.asUser(t, "dbpanel_repl", replPassword)
		type reading struct {
			initFile string
			now      int64
			uptime   int64
		}
		read := func() reading {
			var x reading
			var name, up string
			var initFile sql.NullString
			if err := repl.QueryRow("SELECT @@global.init_file, UNIX_TIMESTAMP()").Scan(&initFile, &x.now); err != nil {
				t.Fatal(err)
			}
			x.initFile = initFile.String
			if err := repl.QueryRow("SHOW GLOBAL STATUS LIKE 'Uptime'").Scan(&name, &up); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Sscan(up, &x.uptime); err != nil {
				t.Fatal(err)
			}
			return x
		}

		// Without an init_file line the variable is empty (NULL reads as "").
		x := read()
		t.Logf("no init_file line: init_file=%q now=%d uptime=%d start=%d", x.initFile, x.now, x.uptime, x.now-x.uptime)
		if x.initFile != "" {
			t.Fatalf("init_file is %q before any line", x.initFile)
		}

		// Add the line and restart: the variable names the file.
		file := r.inst.Dir + "/files/" + mysql.StartLockFile
		if err := os.WriteFile(file, []byte(mysql.StartLockContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() == 0 {
			// Same owner as the instance directory.
			fi, err := os.Stat(r.inst.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				if err := os.Chown(file, int(st.Uid), int(st.Gid)); err != nil {
					t.Fatal(err)
				}
			}
		}
		cnf, err := os.ReadFile(r.inst.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		withLine := string(cnf) + "init_file=" + file + "\n"
		if err := os.WriteFile(r.inst.ConfigFile, []byte(withLine), 0o644); err != nil {
			t.Fatal(err)
		}
		r.inst.Restart(t)
		repl = r.asUser(t, "dbpanel_repl", replPassword)
		x1 := read()
		start1 := x1.now - x1.uptime
		t.Logf("after restart with the line: init_file=%q start=%d", x1.initFile, start1)
		if !strings.HasSuffix(x1.initFile, mysql.StartLockFile) {
			t.Fatalf("init_file is %q, want a path naming %s", x1.initFile, mysql.StartLockFile)
		}

		// The line is removed from the config, no restart: still named.
		if err := os.WriteFile(r.inst.ConfigFile, cnf, 0o644); err != nil {
			t.Fatal(err)
		}
		x2 := read()
		t.Logf("line removed, no restart: init_file=%q", x2.initFile)
		if !strings.HasSuffix(x2.initFile, mysql.StartLockFile) {
			t.Fatalf("init_file is %q after the line was removed, want it unchanged", x2.initFile)
		}

		// Start time stable over 5 reads in 10 s.
		var starts []int64
		for i := 0; i < 5; i++ {
			if i > 0 {
				time.Sleep(2500 * time.Millisecond)
			}
			y := read()
			starts = append(starts, y.now-y.uptime)
		}
		lo, hi := starts[0], starts[0]
		for _, s := range starts {
			lo, hi = min(lo, s), max(hi, s)
		}
		t.Logf("start time readings over ~10 s: %v (spread %d)", starts, hi-lo)
		if hi-lo > 2 {
			t.Fatalf("start time spread %d s over 5 reads, want <= 2: %v", hi-lo, starts)
		}

		// A restart moves it beyond the tolerance.
		r.inst.Restart(t)
		repl = r.asUser(t, "dbpanel_repl", replPassword)
		z := read()
		start2 := z.now - z.uptime
		t.Logf("after another restart: start=%d (moved %d s from %d)", start2, start2-start1, start1)
		if start2-start1 <= 2 {
			t.Fatalf("start time moved only %d s across a restart, want > 2", start2-start1)
		}
	})
}
