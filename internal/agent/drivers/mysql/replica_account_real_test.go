package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The per-replica accounts on a real master: each test runs alone under the
// mysqld lock.

// raMaster is a mysqld pinned master, its root account, and a rig over it.
func raMaster(t *testing.T) (*testmysql.Instance, *sql.DB, *pinRig) {
	t.Helper()
	inst, db := amStart(t)
	return inst, db, newPinRig(t, inst.Host(), pinDir(t, "master", ""))
}

func raEnsure(t *testing.T, r *pinRig, name, host, password string) proto.EnsureReplicaAccountResult {
	t.Helper()
	return decode[proto.EnsureReplicaAccountResult](t, r.dispatch("mysql.ensureReplicaAccount",
		proto.EnsureReplicaAccountParams{Name: name, Host: host, Password: password}))
}

// raP537 asserts resp is P537 for the accounts.
func raP537(t *testing.T, what string, resp proto.Response, accounts string) {
	t.Helper()
	want := "akun " + accounts + " sudah ada di master dengan alamat, hak, atau aturan TLS yang berbeda; agent tidak mengubah akun yang sudah ada dan tidak ada yang diubah"
	if resp.OK || resp.Error == nil || resp.Error.Message != want {
		t.Errorf("%s = %+v, want %q", what, resp.Error, want)
	}
}

// raState is everything of name: each row's definition and grants, and the
// server's executed GTIDs (any statement that changes an account moves them).
func raState(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var b strings.Builder
	for _, host := range amStrings(t, db, "SELECT host FROM mysql.user WHERE user = "+sqlLiteral(name)+" ORDER BY host") {
		acct := am2Account(name, host)
		b.WriteString(amString(t, db, "SHOW CREATE USER "+acct) + "\n")
		b.WriteString(strings.Join(amStrings(t, db, "SHOW GRANTS FOR "+acct), "\n") + "\n")
	}
	b.WriteString(amString(t, db, "SELECT @@global.gtid_executed"))
	return b.String()
}

func TestEnsureReplicaAccountShape(t *testing.T) {
	_, db, r := raMaster(t)
	res := raEnsure(t, r, raName, "10.0.0.5", "Replica-'q\\uote-Pw1")
	if !res.Created {
		t.Fatal("Created = false on the first ensure")
	}
	acct := am2Account(raName, "10.0.0.5")
	create := amString(t, db, "SHOW CREATE USER "+acct)
	for _, want := range []string{"caching_sha2_password", "REQUIRE SSL"} {
		if !strings.Contains(create, want) {
			t.Errorf("SHOW CREATE USER = %q, lacks %q", create, want)
		}
	}
	want := []string{"GRANT REPLICATION SLAVE ON *.* TO `" + raName + "`@`10.0.0.5`"}
	if got := amStrings(t, db, "SHOW GRANTS FOR "+acct); !slices.Equal(got, want) {
		t.Errorf("SHOW GRANTS = %q, want %q", got, want)
	}
	before := raState(t, db, raName)
	pos := amString(t, db, "SELECT CONCAT_WS(' ', File_name, Position) FROM (SELECT JSON_UNQUOTE(JSON_EXTRACT(LOCAL, '$.binary_log_file')) File_name, "+
		"JSON_EXTRACT(LOCAL, '$.binary_log_position') Position FROM performance_schema.log_status) s")
	// The same address in its mapped form is the same account.
	for _, host := range []string{"10.0.0.5", "::ffff:10.0.0.5"} {
		if again := raEnsure(t, r, raName, host, "another-password"); again.Created {
			t.Errorf("ensure of %s again: Created = true", host)
		}
	}
	if after := raState(t, db, raName); after != before {
		t.Errorf("the second ensure changed the account or wrote the binary log:\n%s\nbefore\n%s", after, before)
	}
	if after := amString(t, db, "SELECT CONCAT_WS(' ', File_name, Position) FROM (SELECT JSON_UNQUOTE(JSON_EXTRACT(LOCAL, '$.binary_log_file')) File_name, "+
		"JSON_EXTRACT(LOCAL, '$.binary_log_position') Position FROM performance_schema.log_status) s"); after != pos {
		t.Errorf("binary log position %s, before %s", after, pos)
	}

	// A master whose sql_mode quotes identifiers differently and takes
	// backslashes literally: the same account is still recognised.
	amExec(t, db, "SET GLOBAL sql_mode = 'ANSI_QUOTES,NO_BACKSLASH_ESCAPES'")
	const other = "dbpanel_r13_0000000a"
	if !raEnsure(t, r, other, "10.0.0.6", "back\\slash-'quote-Pw1").Created {
		t.Error("Created = false under ANSI_QUOTES")
	}
	if raEnsure(t, r, other, "10.0.0.6", "back\\slash-'quote-Pw1").Created {
		t.Error("second ensure under ANSI_QUOTES: Created = true")
	}

	// A master whose SHOW GRANTS does not quote names: still recognised.
	amExec(t, db, "SET GLOBAL sql_mode = ''", "SET GLOBAL sql_quote_show_create = 0")
	const bare = "dbpanel_r14_0000000b"
	raEnsure(t, r, bare, "10.0.0.7", raPw)
	if raEnsure(t, r, bare, "10.0.0.7", raPw).Created {
		t.Error("second ensure with sql_quote_show_create = 0: Created = true")
	}
	for _, a := range decode[proto.ReplicaAccountsResult](t, r.dispatch("mysql.replicaAccounts", nil)).Accounts {
		if !a.ShapeOK {
			t.Errorf("sql_quote_show_create = 0: ShapeOK = false for %s", a.Name)
		}
	}
}

func TestEnsureReplicaAccountRefusesOtherShape(t *testing.T) {
	_, db, r := raMaster(t)
	const host = "10.0.0.5"
	for i, c := range []struct {
		what, at string
		stmts    []string // %s is the account
	}{
		{"at another host", "10.0.0.6", []string{"CREATE USER %s IDENTIFIED BY 'x' REQUIRE SSL", "GRANT REPLICATION SLAVE ON *.* TO %s"}},
		{"without grants", host, []string{"CREATE USER %s IDENTIFIED BY 'x' REQUIRE SSL"}},
		{"with BACKUP_ADMIN too", host, []string{"CREATE USER %s IDENTIFIED BY 'x' REQUIRE SSL",
			"GRANT REPLICATION SLAVE ON *.* TO %s", "GRANT BACKUP_ADMIN ON *.* TO %s"}},
		{"with GRANT OPTION", host, []string{"CREATE USER %s IDENTIFIED BY 'x' REQUIRE SSL",
			"GRANT REPLICATION SLAVE ON *.* TO %s WITH GRANT OPTION"}},
		{"with REQUIRE NONE", host, []string{"CREATE USER %s IDENTIFIED BY 'x' REQUIRE NONE", "GRANT REPLICATION SLAVE ON *.* TO %s"}},
	} {
		name := "dbpanel_r7_0000000" + string(rune('1'+i))
		acct := am2Account(name, c.at)
		for _, q := range c.stmts {
			amExec(t, db, strings.Replace(q, "%s", acct, 1))
		}
		before := raState(t, db, name)
		raP537(t, c.what, r.dispatch("mysql.ensureReplicaAccount",
			proto.EnsureReplicaAccountParams{Name: name, Host: host, Password: raPw}), "'"+name+"'@'"+c.at+"'")
		if after := raState(t, db, name); after != before {
			t.Errorf("%s: the refusal changed something:\n%s\nbefore\n%s", c.what, after, before)
		}
	}
	// The right row and a second one at another host: refused too.
	const two = "dbpanel_r8_00000001"
	raEnsure(t, r, two, host, raPw)
	amExec(t, db, "CREATE USER "+am2Account(two, "10.0.0.9")+" IDENTIFIED BY 'x'")
	before := raState(t, db, two)
	raP537(t, "a second row", r.dispatch("mysql.ensureReplicaAccount",
		proto.EnsureReplicaAccountParams{Name: two, Host: host, Password: raPw}),
		"'"+two+"'@'"+host+"', '"+two+"'@'10.0.0.9'")
	if after := raState(t, db, two); after != before {
		t.Errorf("a second row: the refusal changed something")
	}
}

func TestNoLoneGrantInBinlog(t *testing.T) {
	_, db, r := raMaster(t)
	const lone, whole = "dbpanel_r12_0000000a", "dbpanel_r12_0000000b"
	restore := mysql.SetEnsureAccountHook(func(stage string) error {
		if stage == "after-create" {
			return errors.New("aborted between the statements")
		}
		return nil
	})
	defer restore()
	resp := r.dispatch("mysql.ensureReplicaAccount", proto.EnsureReplicaAccountParams{Name: lone, Host: "10.0.0.5", Password: raPw})
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "aborted between the statements") {
		t.Fatalf("the aborted ensure = %+v", resp.Error)
	}
	restore()
	raP537(t, "the next ensure", r.dispatch("mysql.ensureReplicaAccount",
		proto.EnsureReplicaAccountParams{Name: lone, Host: "10.0.0.5", Password: raPw}), "'"+lone+"'@'10.0.0.5'")
	raEnsure(t, r, whole, "10.0.0.5", raPw)

	nameRe := regexp.MustCompile(`dbpanel_r[0-9]+_[0-9a-f]{8}`)
	created := map[string]bool{}
	grants := 0
	for _, file := range am2BinaryLogs(t, db) {
		rows, err := db.Query("SHOW BINLOG EVENTS IN '" + file + "'")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var logName, typ, info string
			var pos, server, end int64
			if err := rows.Scan(&logName, &pos, &typ, &server, &end, &info); err != nil {
				t.Fatal(err)
			}
			name := nameRe.FindString(info)
			if name == "" {
				continue
			}
			switch {
			case strings.Contains(info, "CREATE USER IF NOT EXISTS"):
				created[name] = true
			case strings.Contains(info, "GRANT "):
				grants++
				if !created[name] {
					t.Errorf("GRANT for %s without a CREATE USER IF NOT EXISTS before it: %q", name, info)
				}
				if name == lone {
					t.Errorf("a GRANT for the aborted account is in the binary log: %q", info)
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	if !created[lone] || !created[whole] || grants != 1 {
		t.Errorf("binary log: created %v, %d GRANTs; want both names created and one GRANT", created, grants)
	}
}

func TestEnsureReplicaAccountUnderBackupLock(t *testing.T) {
	ctx := context.Background()
	_, db, r := raMaster(t)
	const old = "dbpanel_r12_0000000c"
	raEnsure(t, r, old, "10.0.0.5", raPw)
	holder, _ := cmPin(t, db)
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cmd    string
		params any
		name   string
	}{
		{"mysql.ensureReplicaAccount", proto.EnsureReplicaAccountParams{Name: raName, Host: "10.0.0.5", Password: raPw}, raName},
		{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: old}, old},
	} {
		start := time.Now()
		resp := r.dispatch(c.cmd, c.params)
		took := time.Since(start)
		want := "MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan; akun '" + c.name + "'@'10.0.0.5' belum selesai dibuat atau dihapus"
		if resp.OK || resp.Error == nil || resp.Error.Message != want {
			t.Errorf("%s under a backup lock = %+v, want %q", c.cmd, resp.Error, want)
		}
		if took > 20*time.Second {
			t.Errorf("%s answered after %v, want within 20 s", c.cmd, took)
		}
		if n := amString(t, db, "SELECT COUNT(*) FROM performance_schema.metadata_locks WHERE LOCK_STATUS = 'PENDING'"); n != "0" {
			t.Errorf("%s: %s statements still queued", c.cmd, n)
		}
		if q := amStrings(t, db, "SELECT IFNULL(INFO, '') FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID() AND (INFO LIKE 'CREATE USER%' OR INFO LIKE 'DROP USER%' OR INFO LIKE 'GRANT %')"); len(q) != 0 {
			t.Errorf("%s: statements still running: %q", c.cmd, q)
		}
	}
	if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if amHas(t, db, raName) {
		t.Error("the account was created after the backup lock was released")
	}
	if !amHas(t, db, old) {
		t.Error("the account was dropped after the backup lock was released")
	}
}

func TestDropReplicaAccountEndsBinlogDump(t *testing.T) {
	for _, c := range []struct {
		name  string
		other bool // another account matches the replica's address
		errno string
	}{
		{"with dbpanel_cek at any host", true, "1045"},
		{"with no other account for the address", false, "1130"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mInst, m, r := raMaster(t)
			_, rep := amStart(t)
			host := testmysql.HostIP(t)
			if c.other {
				am2Create(t, m, "dbpanel_cek", "%", amPassword, "")
			}
			raEnsure(t, r, raName, host, amPassword)
			am2Point(t, rep, mInst, raName, "")
			am2Streaming(t, m, rep)
			am2OneDump(t, m, raName)

			res := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount",
				proto.DropReplicaAccountParams{Name: raName}))
			if res.Killed < 1 || res.Remaining != 0 {
				t.Errorf("drop = %+v, want Killed >= 1 and Remaining 0", res)
			}
			if amHas(t, m, raName) {
				t.Error("the account is still there")
			}
			am2Until(t, "the replica is refused", 30*time.Second, func() (bool, string) {
				st := amReplStatus(t, rep)
				return st["Last_IO_Errno"] == c.errno, st["Last_IO_Errno"] + " " + st["Last_IO_Error"]
			})
			if ids := am2Dumps(t, m, raName); len(ids) != 0 {
				t.Errorf("Binlog Dump sessions left: %v", ids)
			}
			again := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount",
				proto.DropReplicaAccountParams{Name: raName}))
			if again != (proto.DropReplicaAccountResult{}) {
				t.Errorf("dropping again = %+v, want 0, 0", again)
			}
		})
	}
}

func TestReplicaAccountsLists(t *testing.T) {
	mInst, m, r := raMaster(t)
	_, rep := amStart(t)
	host := testmysql.HostIP(t)
	const streaming, idle, odd = "dbpanel_r1_00000001", "dbpanel_r2_00000002", "dbpanel_r3_00000003"
	raEnsure(t, r, streaming, host, amPassword)
	raEnsure(t, r, idle, "10.0.0.5", raPw)
	raEnsure(t, r, odd, "10.0.0.6", raPw)
	amExec(t, m, "GRANT SELECT ON *.* TO "+am2Account(odd, "10.0.0.6"),
		"CREATE USER 'app'@'%' IDENTIFIED BY 'x'", "GRANT ALL ON *.* TO 'app'@'%'")
	am2Create(t, m, "dbpanel_dump_0123abcd", "10.0.0.5", amPassword, "")
	am2Create(t, m, "dbpanel_repl", "%", amPassword, "REPLICATION SLAVE")
	am2Point(t, rep, mInst, streaming, "")
	am2Streaming(t, m, rep)
	am2OneDump(t, m, streaming)

	res := decode[proto.ReplicaAccountsResult](t, r.dispatch("mysql.replicaAccounts", nil))
	want := []proto.ReplicaAccount{
		{Name: streaming, Host: host, Sessions: 1, ShapeOK: true},
		{Name: idle, Host: "10.0.0.5", ShapeOK: true},
		{Name: odd, Host: "10.0.0.6"},
	}
	if !slices.Equal(res.Accounts, want) {
		t.Errorf("accounts = %+v, want %+v", res.Accounts, want)
	}
}

// Without performance_schema its thread table is empty; the process list
// alone, read by an account that holds PROCESS, answers.
func TestDropReplicaAccountWithoutPerformanceSchema(t *testing.T) {
	mInst, m := amStart(t, "performance_schema=OFF")
	r := newPinRig(t, mInst.Host(), pinDir(t, "master", ""))
	_, rep := amStart(t)
	host := testmysql.HostIP(t)
	raEnsure(t, r, raName, host, amPassword)
	am2Point(t, rep, mInst, raName, "")
	am2Streaming(t, m, rep)
	am2OneDump(t, m, raName)

	list := decode[proto.ReplicaAccountsResult](t, r.dispatch("mysql.replicaAccounts", nil))
	if want := []proto.ReplicaAccount{{Name: raName, Host: host, Sessions: 1, ShapeOK: true}}; !slices.Equal(list.Accounts, want) {
		t.Errorf("accounts = %+v, want %+v", list.Accounts, want)
	}
	res := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}))
	if res.Killed < 1 || res.Remaining != 0 {
		t.Errorf("drop = %+v, want Killed >= 1 and Remaining 0", res)
	}
	if amHas(t, m, raName) {
		t.Error("the account is still there")
	}
	again := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}))
	if again != (proto.DropReplicaAccountResult{}) {
		t.Errorf("dropping again = %+v, want 0, 0", again)
	}
}

// raHost is inst's host with another admin account.
type raHost struct {
	mysql.Host
	dsn string
}

func (h raHost) Open(context.Context) (*sql.DB, error) { return sql.Open("mysql", h.dsn) }

// raLimited makes an admin account that may manage accounts and end sessions,
// with the extra global privileges given, and a rig that logs in with it.
func raLimited(t *testing.T, inst *testmysql.Instance, db *sql.DB, extra string) *pinRig {
	t.Helper()
	const acct = "'ra_admin'@'localhost'"
	amExec(t, db, "CREATE USER "+acct+" IDENTIFIED BY '"+amPassword+"'",
		"GRANT CREATE USER, CONNECTION_ADMIN, REPLICATION SLAVE"+extra+" ON *.* TO "+acct+" WITH GRANT OPTION",
		"GRANT SELECT ON mysql.* TO "+acct)
	return newPinRig(t, raHost{inst.Host(), "ra_admin:" + amPassword + "@unix(" + inst.Socket + ")/"}, pinDir(t, "master", ""))
}

// A view of the sessions that cannot be read is an error, never "none".
func TestReplicaAccountSessionsUnreadable(t *testing.T) {
	// performance_schema is on, but its thread table is refused.
	inst, db := amStart(t)
	r := raLimited(t, inst, db, ", PROCESS")
	raEnsure(t, r, raName, "10.0.0.5", raPw)
	for _, c := range []pinCase{
		{"mysql.replicaAccounts", nil},
		{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}},
	} {
		resp := r.dispatch(c.cmd, c.params)
		if resp.OK || resp.Error == nil || !strings.HasPrefix(resp.Error.Message, "baca sesi "+raName+": ") {
			t.Errorf("%s without SELECT on performance_schema = %+v, want the session read to fail", c.cmd, resp)
		}
	}
}

// Without performance_schema and without PROCESS the process list shows the
// admin's own sessions only: that is not "no session".
func TestReplicaAccountSessionsNeedProcess(t *testing.T) {
	inst, db := amStart(t, "performance_schema=OFF")
	r := raLimited(t, inst, db, "")
	raEnsure(t, r, raName, "10.0.0.5", raPw)
	want := "akun admin MySQL 'ra_admin'@'localhost' tidak memegang hak PROCESS, jadi agent tidak bisa melihat sambungan akun lain; " +
		"jalankan di server ini sebagai root MySQL: GRANT PROCESS ON *.* TO 'ra_admin'@'localhost'; lalu ulangi"
	for _, c := range []pinCase{
		{"mysql.replicaAccounts", nil},
		{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}},
		{"mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}},
	} {
		resp := r.dispatch(c.cmd, c.params)
		if resp.OK || resp.Error == nil || resp.Error.Message != want {
			t.Errorf("%s without PROCESS = %+v, want %q", c.cmd, resp.Error, want)
		}
	}
	// The exit the text names.
	amExec(t, db, "GRANT PROCESS ON *.* TO 'ra_admin'@'localhost'")
	res := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}))
	if res != (proto.DropReplicaAccountResult{}) {
		t.Errorf("drop with PROCESS = %+v, want 0, 0", res)
	}
}

// A session keeps the global privileges it logged in with: a GRANT PROCESS
// that lands after the command's session was opened passes the PROCESS check,
// so the process list is read on a session opened after that check.
func TestSessionsReadAfterProcessCheck(t *testing.T) {
	inst, db := amStart(t, "performance_schema=OFF")
	raLimited(t, inst, db, "")
	amExec(t, db, "CREATE USER 'ra_other'@'%' IDENTIFIED BY '"+amPassword+"'")
	openAs(t, inst, "ra_other", amPassword, "", 1)
	h := raHost{inst.Host(), "ra_admin:" + amPassword + "@unix(" + inst.Socket + ")/"}
	n, err := mysql.SessionsAfter(context.Background(), h, "ra_other", func() {
		amExec(t, db, "GRANT PROCESS ON *.* TO 'ra_admin'@'localhost'")
	})
	if n != 1 || err != nil {
		t.Errorf("sessions of ra_other after the grant = %d, %v; want 1, nil", n, err)
	}
}

// MySQL account names differ by case; the sessions of another account whose
// name differs only so are neither counted nor killed.
func TestDropReplicaAccountSparesOtherCaseName(t *testing.T) {
	inst, db, r := raMaster(t)
	upper := strings.ToUpper(raName)
	raEnsure(t, r, raName, "10.0.0.5", raPw)
	amExec(t, db, "CREATE USER '"+upper+"'@'%' IDENTIFIED BY '"+amPassword+"'")
	openAs(t, inst, upper, amPassword, "", 2)
	sessions := func() string {
		return amString(t, db, "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE CAST(USER AS BINARY) = ?", upper)
	}
	for _, a := range decode[proto.ReplicaAccountsResult](t, r.dispatch("mysql.replicaAccounts", nil)).Accounts {
		if a.Name == raName && a.Sessions != 0 {
			t.Errorf("Sessions of %s = %d, want 0", raName, a.Sessions)
		}
	}
	res := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}))
	if res != (proto.DropReplicaAccountResult{}) {
		t.Errorf("drop = %+v, want 0, 0", res)
	}
	if n := sessions(); n != "2" {
		t.Errorf("sessions of %s after the drop = %s, want 2", upper, n)
	}
}

// The process list hides a killed session before its thread ends (U-13): the
// drop waits for the thread. A large open transaction makes the rollback
// outlast the drop's next read.
func TestDropReplicaAccountWaitsForTheThread(t *testing.T) {
	ctx := context.Background()
	inst, db, r := raMaster(t)
	host := testmysql.HostIP(t)
	raEnsure(t, r, raName, host, amPassword)
	amExec(t, db, "CREATE DATABASE db", "CREATE TABLE db.big (id INT AUTO_INCREMENT PRIMARY KEY, v CHAR(200) NOT NULL)",
		"GRANT SELECT, INSERT ON db.* TO "+am2Account(raName, host))
	pool, err := sql.Open("mysql", raName+":"+amPassword+"@tcp("+net.JoinHostPort(host, strconv.Itoa(inst.Port))+")/?tls=skip-verify")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	c, id := cmPin(t, pool)
	for i, q := range append([]string{"BEGIN", "INSERT INTO db.big (v) VALUES ('x')"},
		slices.Repeat([]string{"INSERT INTO db.big (v) SELECT v FROM db.big"}, 19)...) {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatalf("statement %d: %v", i, err)
		}
	}
	res := decode[proto.DropReplicaAccountResult](t, r.dispatch("mysql.dropReplicaAccount", proto.DropReplicaAccountParams{Name: raName}))
	alive := am2Thread(t, db, strconv.FormatUint(id, 10))
	if res.Killed != 1 || res.Remaining != 0 || alive {
		t.Errorf("drop = %+v, thread still there = %v; want Killed 1, Remaining 0 and the thread ended", res, alive)
	}
}
