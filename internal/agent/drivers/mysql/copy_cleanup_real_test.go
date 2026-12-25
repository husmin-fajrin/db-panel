package mysql_test

// Plan 5c task 7: before the first copy of a replica that takes some
// databases only, the agent removes the panel's leftover service accounts
// and makes the check login itself (U-1); every other copy leaves the
// accounts to the copy (U-14).

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// wantP567 is typed here on its own so that the code's copy is checked.
const wantP567 = "perintah mysql.dumpFrom ditolak: salinan pertama sebagian database butuh sandi login pemeriksaan " +
	"(check_password); tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi"

// leakPassword is looked for by leakMark, which no quoting changes.
const (
	leakMark     = "Bocor4fa19c03"
	leakPassword = `Rahasia'9\` + leakMark
)

// A password that only a right quoting carries, under either sql_mode.
const checkPassword = `Cek'sandi\"4fa19c03`

// accountRows are the rows of mysql.user with what an account change alters.
func accountRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT CONCAT(User, '@', Host, ' ', HEX(authentication_string), ' ', ssl_type) " +
		"FROM mysql.user ORDER BY BINARY User, Host")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func accountNamesOf(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var out []string
	for _, r := range accountRows(t, db) {
		out = append(out, strings.Fields(r)[0])
	}
	return out
}

// leftovers are panel service accounts a server may still carry, and
// accounts that only look like them.
var (
	leftoverAccounts = []string{
		"'dbpanel_r9_00000001'@'192.0.2.2'",
		"'dbpanel_r9_00000001'@'192.0.2.3'",
		"'dbpanel_klon_00000002'@'192.0.2.3'",
		"'dbpanel_repl'@'192.0.2.4'",
		"'dbpanel_repl'@'%'",
	}
	foreignAccounts = []string{
		"'app'@'%'",
		"'DBPANEL_R9_00000001'@'%'",
		"'dbpanel_r9_0000001'@'%'",
		"'dbpanel_r9_00000001x'@'%'",
		"'dbpanel_repl2'@'%'",
		"'DBPANEL_REPL'@'%'",
		"'dbpanel_klon_00000002x'@'%'",
	}
)

func makeAccounts(t *testing.T, db *sql.DB, names []string) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "SET SESSION sql_log_bin = 0"); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, err := conn.ExecContext(context.Background(), "CREATE USER "+n+" IDENTIFIED BY 'lama-Sandi-1'"); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
}

// wantCheckLogin checks that inst has one check login, at '%', that takes
// password over TLS only and holds today's grants.
func wantCheckLogin(t *testing.T, inst *testmysql.Instance, password string) {
	t.Helper()
	db := rootDB(t, inst)
	var rows []string
	for _, n := range accountNamesOf(t, db) {
		if strings.HasPrefix(n, "dbpanel_repl@") {
			rows = append(rows, n)
		}
	}
	if !slices.Equal(rows, []string{"dbpanel_repl@%"}) {
		t.Fatalf("check login rows = %q", rows)
	}
	want := []string{
		"GRANT REPLICATION SLAVE ON *.* TO `dbpanel_repl`@`%`",
		"GRANT BACKUP_ADMIN ON *.* TO `dbpanel_repl`@`%`",
	}
	var got []string
	for _, g := range showGrants(t, db, "dbpanel_repl", "%") {
		if !strings.Contains(g, "`dbp-") {
			got = append(got, g)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("check login grants = %q, want %q", got, want)
	}
	if _, err := loginAt(t, inst, "dbpanel_repl", password, true); err != nil {
		t.Errorf("check login with the new password: %v", err)
	}
	if _, err := loginAt(t, inst, "dbpanel_repl", password, false); err == nil {
		t.Error("check login without TLS was let through")
	}
	if _, err := loginAt(t, inst, "dbpanel_repl", "lama-Sandi-1", true); err == nil {
		t.Error("the old password of the check login still works")
	}
}

// cleanupRig is a master with databases a and b and a target that may be logged
// in to over TCP.
func cleanupRig(t *testing.T) (master, target *testmysql.Instance, mdb, tdb *sql.DB) {
	t.Helper()
	master = testmysql.Start(t, testmysql.Options{})
	target = testmysql.Start(t, testmysql.Options{BindHostIP: true})
	mdb, tdb = rootDB(t, master), rootDB(t, target)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	return master, target, mdb, tdb
}

func TestPartialFirstCopyCleansAccounts(t *testing.T) {
	master, target, mdb, tdb := cleanupRig(t)
	makeAccounts(t, tdb, append(slices.Clone(leftoverAccounts), foreignAccounts...))
	var foreign []string
	for _, r := range accountRows(t, tdb) {
		if !strings.HasPrefix(r, "dbpanel_r9_00000001@") && !strings.HasPrefix(r, "dbpanel_klon_00000002@") &&
			!strings.HasPrefix(r, "dbpanel_repl@") {
			foreign = append(foreign, r)
		}
	}
	// The quoting follows the session's sql_mode.
	execAll(t, tdb, "SET GLOBAL sql_mode = CONCAT(@@GLOBAL.sql_mode, ',NO_BACKSLASH_ESCAPES')",
		"SET GLOBAL super_read_only = ON")

	p := dumpParams(master, "a")
	p.CheckPassword = checkPassword
	rig := rootRig(target)
	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", p))

	var rest []string
	for _, r := range accountRows(t, tdb) {
		if !strings.HasPrefix(r, "dbpanel_repl@") {
			rest = append(rest, r)
		}
	}
	if !slices.Equal(rest, foreign) {
		t.Errorf("accounts besides the check login:\n%q\nwant, untouched:\n%q", rest, foreign)
	}
	wantCheckLogin(t, target, checkPassword)
	want := gtidExecuted(t, mdb)
	if got := gtidExecuted(t, tdb); got != want || res.GTIDExecuted != want {
		t.Errorf("gtid_executed = %q, result %q, want the dump's set %q", got, res.GTIDExecuted, want)
	}
	if v := variable(t, tdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only = %s", v)
	}
}

func TestFullCopyDoesNotClean(t *testing.T) {
	master, target, mdb, tdb := cleanupRig(t)
	execAll(t, mdb, "CREATE USER 'dbpanel_r5_0000000a'@'192.0.2.9' IDENTIFIED BY 'r5-Sandi-1'",
		"CREATE USER 'app'@'%' IDENTIFIED BY 'app-Sandi-1'")
	replUser(t, master)
	p := dumpParams(master)
	p.CheckPassword = checkPassword
	execAll(t, tdb, "SET GLOBAL super_read_only = ON")
	snapshotResult(t, rootRig(target).run(t, "mysql.dumpFrom", p))
	want, got := accountRows(t, mdb), accountRows(t, rootDB(t, target))
	if !slices.Equal(got, want) {
		t.Errorf("accounts after a full copy:\n%q\nwant the master's:\n%q", got, want)
	}
}

func TestAddDatabasesKeepsAccounts(t *testing.T) {
	master, target, _, tdb := cleanupRig(t)
	snapshotResult(t, rootRig(target).run(t, "mysql.dumpFrom", dumpParams(master, "a")))
	execAll(t, tdb, "CHANGE REPLICATION SOURCE TO SOURCE_HOST = '127.0.0.1', SOURCE_PORT = "+strconv.Itoa(master.Port),
		"SET GLOBAL super_read_only = OFF")
	makeAccounts(t, tdb, []string{"'dbpanel_r9_00000001'@'192.0.2.2'", "'dbpanel_klon_00000002'@'192.0.2.3'"})
	execAll(t, tdb, "SET GLOBAL super_read_only = ON")
	before, executed := accountRows(t, tdb), gtidExecuted(t, tdb)

	p := dumpParams(master, "b")
	p.CheckPassword = checkPassword
	snapshotResult(t, rootRig(target).run(t, "mysql.dumpFrom", p))
	if got := accountRows(t, tdb); !slices.Equal(got, before) {
		t.Errorf("accounts after adding a database:\n%q\nwant unchanged:\n%q", got, before)
	}
	if got := gtidExecuted(t, tdb); got != executed {
		t.Errorf("gtid_executed = %q, want %q", got, executed)
	}
	if n := count(t, tdb, "SELECT COUNT(*) FROM b.t"); n != 1 {
		t.Errorf("b.t rows = %d", n)
	}
}

// binaryLogs is SHOW BINARY LOGS as name:size.
func binaryLogs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SHOW BINARY LOGS")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, encrypted string
		var size int64
		if err := rows.Scan(&name, &size, &encrypted); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s:%d", name, size))
	}
	return out
}

func TestPartialFirstCopyNeedsCheckPassword(t *testing.T) {
	master, target, _, tdb := cleanupRig(t)
	execAll(t, tdb, "CREATE DATABASE lama", "CREATE TABLE lama.t (id INT PRIMARY KEY)")
	makeAccounts(t, tdb, leftoverAccounts)
	execAll(t, tdb, "SET GLOBAL super_read_only = ON")
	accounts, logs, executed, dbs := accountRows(t, tdb), binaryLogs(t, tdb), gtidExecuted(t, tdb), databases(t, tdb)

	p := dumpParams(master, "a")
	p.CheckPassword = ""
	done := rootRig(target).run(t, "mysql.dumpFrom", p)
	if done.OK || done.Error != wantP567 {
		t.Errorf("job = ok %v %q, want %q", done.OK, done.Error, wantP567)
	}
	if got := accountRows(t, tdb); !slices.Equal(got, accounts) {
		t.Errorf("accounts changed:\n%q\nwas:\n%q", got, accounts)
	}
	if got := binaryLogs(t, tdb); !slices.Equal(got, logs) {
		t.Errorf("binary logs = %q, were %q", got, logs)
	}
	if got := gtidExecuted(t, tdb); got != executed {
		t.Errorf("gtid_executed = %q, was %q", got, executed)
	}
	if got := databases(t, tdb); !slices.Equal(got, dbs) {
		t.Errorf("databases = %q, were %q", got, dbs)
	}
	if v := variable(t, tdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only = %s", v)
	}
}

// A cleanup that cannot finish fails the job before anything is loaded,
// names no password and leaves the server read-only.
func TestPartialFirstCopyCleanupFailureStopsLoad(t *testing.T) {
	master, target, _, tdb := cleanupRig(t)
	makeAccounts(t, tdb, leftoverAccounts)
	execAll(t, tdb, "SET GLOBAL super_read_only = ON")
	accounts := accountRows(t, tdb)
	ctx := context.Background()
	holder, err := untaggedRootDB(t, target).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	p := dumpParams(master, "a")
	p.CheckPassword = checkPassword
	start := time.Now()
	done := rootRig(target).run(t, "mysql.dumpFrom", p)
	t.Logf("job after %v: %s", time.Since(start).Round(time.Second), done.Error)
	if done.OK || !strings.Contains(done.Error, "dbpanel_") {
		t.Errorf("job = ok %v %q, want the account statement's failure", done.OK, done.Error)
	}
	if strings.Contains(done.Error, "sandi") {
		t.Errorf("the failure shows the password: %s", done.Error)
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	if got := accountRows(t, tdb); !slices.Equal(got, accounts) {
		t.Errorf("accounts changed:\n%q\nwas:\n%q", got, accounts)
	}
	if got := databases(t, tdb); len(got) != 0 {
		t.Errorf("databases = %q, want nothing loaded", got)
	}
	if v := variable(t, tdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only = %s", v)
	}
}

// The check login's CREATE is the statement that fails: the job names no
// password, and the same command run again finishes what was left undone.
func TestPartialFirstCopyBlockedCreateThenRetry(t *testing.T) {
	master, target, mdb, tdb := cleanupRig(t)
	execAll(t, tdb, "SET GLOBAL super_read_only = ON")
	ctx := context.Background()
	holder, err := untaggedRootDB(t, target).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	p := dumpParams(master, "a")
	p.CheckPassword = leakPassword
	rig := rootRig(target)
	done := rig.run(t, "mysql.dumpFrom", p)
	if done.OK || !strings.HasPrefix(done.Error, "buat akun 'dbpanel_repl'@'%': MySQL menahan perubahan akun") {
		t.Errorf("job = ok %v %q, want the check login's CREATE held back (P565)", done.OK, done.Error)
	}
	rig.events.mu.Lock()
	said := append([]string{done.Error}, rig.events.logs...)
	rig.events.mu.Unlock()
	for _, line := range said {
		if strings.Contains(line, leakMark) {
			t.Errorf("the password is shown: %s", line)
		}
	}
	if got := databases(t, tdb); len(got) != 0 {
		t.Errorf("databases = %q, want nothing loaded", got)
	}
	if v := variable(t, tdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only after the failure = %s", v)
	}

	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	res := snapshotResult(t, rootRig(target).run(t, "mysql.dumpFrom", p))
	wantCheckLogin(t, target, leakPassword)
	if want := gtidExecuted(t, mdb); res.GTIDExecuted != want || gtidExecuted(t, tdb) != want {
		t.Errorf("gtid_executed after the retry = %q, result %q, want %q", gtidExecuted(t, tdb), res.GTIDExecuted, want)
	}
	if v := variable(t, tdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only after the retry = %s", v)
	}
}

// Unreadable is never none: an account that cannot read mysql.user fails the
// cleanup before anything is dropped.
func TestCleanCopyAccountsUnreadableList(t *testing.T) {
	target := testmysql.Start(t, testmysql.Options{BindHostIP: true})
	tdb := rootDB(t, target)
	makeAccounts(t, tdb, leftoverAccounts)
	execAll(t, tdb, "CREATE USER blind@'%' IDENTIFIED BY 'blind-Sandi-1'", "GRANT CREATE USER ON *.* TO blind@'%'")
	before := accountRows(t, tdb)
	blind, err := loginAt(t, target, "blind", "blind-Sandi-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := mysql.CleanCopyAccounts(context.Background(), blind, checkPassword); err == nil {
		t.Error("cleanup without the account list succeeded")
	}
	if got := accountRows(t, tdb); !slices.Equal(got, before) {
		t.Errorf("accounts changed:\n%q\nwas:\n%q", got, before)
	}
}

// A rebuild by a partial copy still ends with dbp-nobody, now on the check
// login the cleanup made.
func TestRebuildPartialMarkerStillWritten(t *testing.T) {
	r := newRebuildRig(t, false)
	p := dumpParams(r.master, "toko")
	p.CheckPassword = checkPassword
	var old string
	if err := r.tdb.QueryRow("SELECT HEX(authentication_string) FROM mysql.user WHERE User = 'dbpanel_repl'").Scan(&old); err != nil {
		t.Fatal(err)
	}
	snapshotResult(t, r.rig.run(t, "mysql.dumpFrom", p))
	tdb := rootDB(t, r.target)
	wantMarker(t, tdb, "after the rebuild's load", int(mysql.MarkerNobody))
	var got, ssl string
	if err := tdb.QueryRow("SELECT HEX(authentication_string), ssl_type FROM mysql.user WHERE User = 'dbpanel_repl' AND Host = '%'").
		Scan(&got, &ssl); err != nil {
		t.Fatal(err)
	}
	if got == old || ssl != "ANY" {
		t.Errorf("check login not made anew: same password %v, ssl_type %q", got == old, ssl)
	}
	if sro, ro := readOnly(t, tdb); !sro || !ro {
		t.Errorf("after the load super_read_only=%v read_only=%v", sro, ro)
	}
}
