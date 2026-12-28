package mysql_test

// Plan 5c task 16: mysql.ensureCheckAccount and the privilege-free check
// login dbpanel_cek@'%'.

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const ensureCheck = "mysql.ensureCheckAccount"

// ensureLogin sends mysql.ensureCheckAccount and requires an answer.
func ensureLogin(t *testing.T, r *pinRig, password string) proto.EnsureCheckAccountResult {
	t.Helper()
	return decode[proto.EnsureCheckAccountResult](t, r.dispatch(ensureCheck, proto.EnsureCheckAccountParams{Password: password}))
}

func ownGrants(t *testing.T, db *sql.DB, account string) []string {
	t.Helper()
	return amStrings(t, db, "SHOW GRANTS FOR "+account)
}

// wantShape checks that db has one check login, at '%', that requires TLS
// and holds nothing.
func wantShape(t *testing.T, db *sql.DB) {
	t.Helper()
	if got := amStrings(t, db, "SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'"); !slices.Equal(got, []string{"%"}) {
		t.Fatalf("check login hosts = %q, want only %%", got)
	}
	if got := sslType(t, db, "dbpanel_cek", "%"); got != "ANY" {
		t.Errorf("ssl_type = %q, want ANY (REQUIRE SSL)", got)
	}
	want := []string{"GRANT USAGE ON *.* TO `dbpanel_cek`@`%`"}
	if got := ownGrants(t, db, "'dbpanel_cek'@'%'"); !slices.Equal(got, want) {
		t.Errorf("grants = %q, want %q", got, want)
	}
}

// loginTLS logs in to inst over TCP with TLS.
func loginTLS(t *testing.T, inst *testmysql.Instance, user, password string) error {
	t.Helper()
	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = user, password, "tcp"
	cfg.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(inst.Port))
	cfg.TLS = &tls.Config{InsecureSkipVerify: true}
	c, err := drv.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	defer db.Close()
	return db.Ping()
}

// TestCheckAccountShape: on a master the login is made with one CREATE that
// reaches the binary log; on a read-only replica it is made through the lift
// without one, and read-only stands again. Both hold no privilege.
func TestCheckAccountShape(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "SET GLOBAL log_output = 'TABLE'", "SET GLOBAL general_log = 'ON'")
	const password = `Cek'sandi\"4fa19c03`
	master := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	before := gtidExecuted(t, db)
	if res := ensureLogin(t, master, password); !res.Created || !res.LoginOK {
		t.Fatalf("on a master = %+v, want created and login ok", res)
	}
	wantShape(t, db)
	if after := gtidExecuted(t, db); after == before {
		t.Error("the master's login did not reach the binary log")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM mysql.general_log WHERE command_type = 'Query' AND "+
		"CONVERT(argument USING utf8mb4) LIKE 'GRANT %'"); n != 0 {
		t.Errorf("%d GRANT statements sent", n)
	}
	if err := loginTLS(t, inst, "dbpanel_cek", password); err != nil {
		t.Errorf("login: %v", err)
	}
	if err := loginTCP(t, inst, "dbpanel_cek", password); err == nil {
		t.Error("login without TLS accepted")
	}

	execAll(t, db, "DROP USER 'dbpanel_cek'@'%'", "SET GLOBAL super_read_only = ON")
	replica := newPinRig(t, inst.Host(), pinDir(t, "replica", "127.0.0.1:3306"))
	before = gtidExecuted(t, db)
	if res := ensureLogin(t, replica, password); !res.Created || !res.LoginOK {
		t.Fatalf("on a replica = %+v, want created and login ok", res)
	}
	wantShape(t, db)
	if ro, sro := variable(t, db, "read_only"), variable(t, db, "super_read_only"); ro != "ON" || sro != "ON" {
		t.Errorf("after the command: read_only %s, super_read_only %s; want ON, ON", ro, sro)
	}
	if after := gtidExecuted(t, db); after != before {
		t.Errorf("gtid_executed changed on the replica: %q -> %q", before, after)
	}
}

// TestCheckAccountExisting: an existing login is never altered; login_ok
// says whether the password sent opens it.
func TestCheckAccountExisting(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	r := newPinRig(t, inst.Host(), pinDir(t, "replica", "127.0.0.1:3306"))
	if res := ensureLogin(t, r, "rahasia-satu"); !res.Created || !res.LoginOK {
		t.Fatalf("first = %+v", res)
	}
	rows := accountRows(t, db)
	if res := ensureLogin(t, r, "rahasia-satu"); res.Created || !res.LoginOK {
		t.Errorf("same password = %+v, want not created, login ok", res)
	}
	if res := ensureLogin(t, r, "rahasia-dua"); res.Created || res.LoginOK {
		t.Errorf("another password = %+v, want not created, login not ok", res)
	}
	execAll(t, db, "ALTER USER 'dbpanel_cek'@'%' ACCOUNT LOCK")
	rows2 := accountRows(t, db)
	if res := ensureLogin(t, r, "rahasia-satu"); res.Created || res.LoginOK {
		t.Errorf("locked account = %+v, want not created, login not ok", res)
	}
	if got := accountRows(t, db); !slices.Equal(got, rows2) {
		t.Errorf("accounts changed: %q -> %q", rows2, got)
	}
	execAll(t, db, "ALTER USER 'dbpanel_cek'@'%' ACCOUNT UNLOCK")
	if got := accountRows(t, db); !slices.Equal(got, rows) {
		t.Errorf("accounts changed: %q -> %q", rows, got)
	}

	// A row at another host alone: a pinned server gets no second row.
	execAll(t, db, "DROP USER 'dbpanel_cek'@'%'", "CREATE USER 'dbpanel_cek'@'10.9.9.9' IDENTIFIED BY 'lain'")
	rows = accountRows(t, db)
	wantRefused(t, "a row at another host", r.dispatch(ensureCheck, proto.EnsureCheckAccountParams{Password: "rahasia-satu"}),
		"sudah ada di master yang dipin", "'dbpanel_cek'@'10.9.9.9'")
	if got := accountRows(t, db); !slices.Equal(got, rows) {
		t.Errorf("accounts changed: %q -> %q", rows, got)
	}
}

// TestCheckAccountLeavesOtherAccounts (R317): the command takes no name, so
// it can neither touch nor re-key another dbpanel_ account.
func TestCheckAccountLeavesOtherAccounts(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	others := []string{
		"'dbpanel_r12_4fa19c03'@'%'", "'dbpanel_dump_0123abcd'@'%'", "'dbpanel_klon_00000002'@'%'", "'dbpanel_repl'@'%'",
	}
	makeAccounts(t, db, others)
	before := accountRows(t, db)
	r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	res := decode[proto.EnsureCheckAccountResult](t, r.dispatch(ensureCheck,
		map[string]string{"user": "dbpanel_r12_4fa19c03", "from_host": "10.0.0.5", "password": "rahasia-satu"}))
	if !res.Created || !res.LoginOK {
		t.Fatalf("result = %+v", res)
	}
	var rest []string
	for _, row := range accountRows(t, db) {
		if !strings.HasPrefix(row, "dbpanel_cek@") {
			rest = append(rest, row)
		}
	}
	if !slices.Equal(rest, before) {
		t.Errorf("other accounts changed: %q -> %q", before, rest)
	}
	wantShape(t, db)
}

// TestCheckAccountCanOnlyLook (U-2): the login the command makes reads what
// the peer reads and the claim need, and gets no data, no binary log and no
// CLONE out of the server.
func TestCheckAccountCanOnlyLook(t *testing.T) {
	ctx := t.Context()
	mInst, m := amStart(t, cloneArgs...)
	_, r := amStart(t, cloneArgs...)
	host := testmysql.HostIP(t)
	execAll(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)")
	rig := newPinRig(t, mInst.Host(), pinDir(t, "master", ""))
	if res := ensureLogin(t, rig, amPassword); !res.LoginOK {
		t.Fatalf("result = %+v", res)
	}
	var uuid string
	if err := m.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}

	cred := vc(t, mInst.Host(), proto.PeerCred{Host: host, Port: mInst.Port, User: "dbpanel_cek", Password: amPassword})
	if st := mysql.ReadPeer(ctx, cred, 5*time.Second); !st.Reachable || st.ServerUUID != uuid || st.GTIDExecuted == "" {
		t.Errorf("ReadPeer = %+v", st)
	}
	if st := mysql.ReadPeerMarked(ctx, cred, 5*time.Second, cmSewa); func() bool { _, err := st.MarkerReadable(); return err != nil }() {
		t.Errorf("marked read = %+v", st)
	}
	claim, err := mysql.RealOpenClaim(ctx, cred)
	if err != nil {
		t.Fatalf("open claim: %v", err)
	}
	defer claim.Close()
	if _, err := claim.WaitLeaseFree(ctx, cmSewa, 100*time.Millisecond, 5*time.Second); err != nil {
		t.Errorf("WaitLeaseFree: %v", err)
	}
	if st, err := claim.FinalRead(ctx, "", cmSewa); err != nil || !st.LeaseFree || st.MarkerErr != nil {
		t.Errorf("FinalRead = %+v, %v", st, err)
	}

	u, err := loginAt(t, mInst, "dbpanel_cek", amPassword, true)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	for q, errno := range map[string]uint16{"SELECT * FROM db.t": 1142, "SHOW BINARY LOGS": 1227, "SHOW BINLOG EVENTS": 1227} {
		rows, err := u.QueryContext(ctx, q)
		if err == nil {
			rows.Close()
		}
		if mysqlErrNumber(err) != errno {
			t.Errorf("%s = %s, want errno %d", q, cmErrno(err), errno)
		}
	}
	port := strconv.Itoa(mInst.Port)
	common := []string{"--no-defaults", "--host=" + host, "--port=" + port, "--user=dbpanel_cek", "--ssl-mode=REQUIRED"}
	out, err := amTool(t, "mysqldump", append(slices.Clone(common), "--databases", "db")...)
	if err == nil || !strings.Contains(out, "Got error: 1044") {
		t.Errorf("mysqldump --databases db: %v\n%s", err, out)
	}
	logFile := amStrings(t, m, "SELECT File_name FROM performance_schema.log_status, "+
		"JSON_TABLE(LOCAL, '$' COLUMNS (File_name VARCHAR(255) PATH '$.binary_log_file')) j")[0]
	for _, protocol := range []string{"BINLOG-DUMP-NON-GTIDS", "BINLOG-DUMP-GTIDS"} {
		out, err := amTool(t, "mysqlbinlog", append(slices.Clone(common), "--read-from-remote-source="+protocol, logFile)...)
		if err == nil || !strings.Contains(out, "REPLICATION SLAVE") || strings.Contains(out, "CREATE DATABASE") {
			t.Errorf("mysqlbinlog %s: %v\n%s", protocol, err, out)
		}
	}
	execAll(t, r, "SET GLOBAL clone_valid_donor_list = '"+net.JoinHostPort(host, port)+"'")
	_, err = r.ExecContext(ctx, fmt.Sprintf("CLONE INSTANCE FROM 'dbpanel_cek'@'%s':%s IDENTIFIED BY '%s' REQUIRE SSL", host, port, amPassword))
	if mysqlErrNumber(err) != 3862 || !strings.Contains(err.Error(), "1227") {
		t.Errorf("CLONE = %s, want 3862 (donor error 1227)", cmErrno(err))
	}
}

// TestEnsureCheckAccountSerialized: concurrent commands on a pinned master
// run one at a time, so one CREATE makes the account, nothing alters it, and
// only its password logs in.
func TestEnsureCheckAccountSerialized(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "SET GLOBAL log_output = 'TABLE'", "SET GLOBAL general_log = 'ON'")
	r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	statements := func(prefix string) int {
		t.Helper()
		return count(t, db, "SELECT COUNT(*) FROM mysql.general_log WHERE command_type = 'Query' AND "+
			"CONVERT(argument USING utf8mb4) LIKE '"+prefix+"%dbpanel_cek%'")
	}
	const callers = 6
	for round := range 4 {
		execAll(t, db, "SET GLOBAL general_log = 'OFF'", "DROP USER IF EXISTS 'dbpanel_cek'@'%'",
			"TRUNCATE TABLE mysql.general_log", "SET GLOBAL general_log = 'ON'")
		resps := make([]proto.Response, callers)
		start, done := make(chan struct{}), make(chan struct{})
		for i := range callers {
			go func() {
				defer func() { done <- struct{}{} }()
				<-start
				resps[i] = r.dispatch(ensureCheck, proto.EnsureCheckAccountParams{Password: fmt.Sprintf("sandi-%d", i)})
			}()
		}
		close(start)
		for range callers {
			<-done
		}
		winner := -1
		for i, resp := range resps {
			res := decode[proto.EnsureCheckAccountResult](t, resp)
			if res.Created {
				if winner >= 0 {
					t.Errorf("round %d: callers %d and %d both made the account", round, winner, i)
				}
				winner = i
			}
			if res.Created != res.LoginOK {
				t.Errorf("round %d: caller %d = %+v", round, i, res)
			}
		}
		if winner < 0 {
			t.Fatalf("round %d: no caller made the account", round)
		}
		if c, a, g := statements("CREATE USER"), statements("ALTER USER"), statements("GRANT"); c != 1 || a != 0 || g != 0 {
			t.Errorf("round %d: CREATE USER %d, ALTER USER %d, GRANT %d; want 1, 0, 0", round, c, a, g)
		}
	}
	execAll(t, db, "SET GLOBAL general_log = 'OFF'")
}

// TestEnsureCheckAccountRoles: the command gets past the pins on a master, a
// replica and an unassigned server, on a quarantined server only with
// root's approval; the old command is gone.
func TestEnsureCheckAccountRoles(t *testing.T) {
	p := proto.EnsureCheckAccountParams{Password: "rahasia"}
	for _, role := range []string{"master", "replica", ""} {
		r := newPinRig(t, nil, pinDir(t, role, ""))
		wantPastPins(t, "ensureCheckAccount on "+role, r.dispatch(ensureCheck, p))
	}
	dir := pinDir(t, "quarantined", strictSource)
	q := newPinRig(t, nil, dir)
	resp := q.dispatch(ensureCheck, p)
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeNeedsLocalApproval {
		t.Errorf("quarantined without approval = %+v, want needs_local_approval", resp)
	}
	approveRebuild(t, dir, strictSource)
	wantPastPins(t, "quarantined with approval", q.dispatch(ensureCheck, p))
	for name, bad := range map[string]string{"empty": "", "control": "a\nb"} {
		resp := q.dispatch(ensureCheck, proto.EnsureCheckAccountParams{Password: bad})
		if resp.OK || resp.Error.Code != proto.CodeBadParams {
			t.Errorf("%s password = %+v", name, resp)
		}
	}
	old := newPinRig(t, nil, pinDir(t, "master", "")).dispatch("mysql.createReplUser", map[string]string{"user": "dbpanel_cek", "password": "x"})
	if old.OK || old.Error == nil || old.Error.Code != proto.CodeUnknownCommand {
		t.Errorf("mysql.createReplUser = %+v, want unknown_command", old)
	}
}

// TestPromoteRefusesOldLogin: the old login's name is refused before the
// job starts, and mysql.repoint takes no channel without the replica's
// account.
func TestPromoteRefusesOldLogin(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	r := newPinRig(t, lazyHost{opened: &atomic.Int32{}, data: t.TempDir()}, dir)
	peer := proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}
	resp := r.dispatch("mysql.promote", proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: peer,
		ReplUser: "dbpanel_repl", ReplPassword: "rahasia"})
	wantRefused(t, "promote with the old login", resp, "dbpanel_cek")
	if resp.Error != nil && resp.Error.Code != proto.CodeBadParams {
		t.Errorf("code = %q", resp.Error.Code)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q", got)
	}
	nm := peer
	nm.Host = "10.0.0.2"
	resp = r.dispatch("mysql.repoint", proto.RepointParams{NewMaster: nm})
	wantRefused(t, "repoint without repl_user", resp, "parameter repl_user wajib diisi")
}

// TestListedAddressReusedNamesForgetReplica: a listed address that answers
// as another MySQL and refuses the login is P405, with the command that
// takes it off the list.
func TestListedAddressReusedNamesForgetReplica(t *testing.T) {
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		return mysql.PeerState{Answered: true, Cause: "galat MySQL 1045", Err: "refused"}
	}))
	cand := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: replPassword}
	_, refused := mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, []string{"10.0.0.5"}, []int{3306})
	if len(refused) != 1 {
		t.Fatalf("refused = %+v", refused)
	}
	text := mysql.TextListedReplicaRefused(refused[0].Host, refused[0].Cause)
	for _, part := range []string{"sudo dbpanel agent forget-replica 10.0.0.5", "login dbpanel_cek"} {
		if !strings.Contains(text, part) {
			t.Errorf("P405 = %q, lacks %q", text, part)
		}
	}
}

// A master preflight reports every row of the old shared account, ready
// quoted, and none when there is no such account.
func TestCheckAccountPreflightReportsLegacy(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	params := proto.PreflightParams{Role: "master", ReplUser: "dbpanel_cek"}
	if got := preflightPinned(t, inst.Host(), "master", params); len(got.LegacyAccounts) != 0 {
		t.Fatalf("legacy accounts = %q, want none", got.LegacyAccounts)
	}
	makeAccounts(t, db, []string{"'dbpanel_repl'@'%'", "'dbpanel_repl'@'10.0.0.%'"})
	got := preflightPinned(t, inst.Host(), "master", params).LegacyAccounts
	slices.Sort(got)
	want := []string{"'dbpanel_repl'@'%'", "'dbpanel_repl'@'10.0.0.%'"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("legacy accounts = %q, want %q", got, want)
	}
}

// An anonymous ”@'localhost' account (left by installs upgraded from 5.x)
// takes the server's own connections before dbpanel_cek@'%'. The login just
// made is not reported refused; an existing one is judged by its stored
// hash, which is what the peers meet; the row is named either way.
func TestCheckAccountAnonymousLocalLogin(t *testing.T) {
	const anonymous = "''@'localhost'"
	for _, role := range []string{"", "replica"} {
		t.Run("role="+role, func(t *testing.T) {
			inst := testmysql.Start(t, testmysql.Options{})
			db := rootDB(t, inst)
			execAll(t, db, "CREATE USER "+anonymous)
			source := ""
			if role != "" {
				source = "10.0.0.1:3306"
				execAll(t, db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
			}
			r := newPinRig(t, inst.Host(), pinDir(t, role, source))
			want := proto.EnsureCheckAccountResult{Created: true, LoginOK: true, CapturedBy: anonymous}
			if got := ensureLogin(t, r, "rahasia-satu"); got != want {
				t.Fatalf("first: %+v, want %+v", got, want)
			}
			want.Created = false
			if got := ensureLogin(t, r, "rahasia-satu"); got != want {
				t.Errorf("again: %+v, want %+v", got, want)
			}
			// Another password is the login's own fault: nothing else is named.
			if got, bad := ensureLogin(t, r, "rahasia-dua"), (proto.EnsureCheckAccountResult{}); got != bad {
				t.Errorf("other password: %+v, want %+v", got, bad)
			}
			// The command the panel prints for a captured login, and the
			// login is tried again for real.
			execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "DROP USER ``@`localhost`")
			if got, ok := ensureLogin(t, r, "rahasia-satu"), (proto.EnsureCheckAccountResult{LoginOK: true}); got != ok {
				t.Errorf("after the drop: %+v, want %+v", got, ok)
			}
		})
	}
}

// The stored hash of every plugin a server may default to is read as MySQL
// wrote it; a locked login is not usable.
func TestCheckAccountCapturedStoredHash(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE USER ''@'localhost'")
	r := newPinRig(t, inst.Host(), pinDir(t, "", ""))
	plugins := []string{"caching_sha2_password", "sha256_password"}
	// MySQL 9 removed mysql_native_password; where it is loaded it stays
	// covered.
	var native int
	if err := db.QueryRow("SELECT COUNT(*) FROM information_schema.plugins WHERE plugin_name = 'mysql_native_password' AND plugin_status = 'ACTIVE'").Scan(&native); err != nil {
		t.Fatal(err)
	}
	if native > 0 {
		plugins = append(plugins, "mysql_native_password")
	} else if v, series := instanceVersion(t, inst); series == "8.0" {
		t.Fatalf("MySQL %s without mysql_native_password", v)
	}
	for _, plugin := range plugins {
		for _, password := range []string{"a", "rahasia-satu", "K7m2Qp9xR4vT8wY1zB5nC3dF", strings.Repeat("x", 80)} {
			execAll(t, db, "DROP USER IF EXISTS 'dbpanel_cek'@'%'",
				"CREATE USER 'dbpanel_cek'@'%' IDENTIFIED WITH "+plugin+" BY '"+password+"' REQUIRE SSL")
			if got := ensureLogin(t, r, password); !got.LoginOK || got.Created {
				t.Errorf("%s, %d bytes: %+v", plugin, len(password), got)
			}
			if got := ensureLogin(t, r, password+"z"); got.LoginOK {
				t.Errorf("%s, %d bytes, wrong password: %+v", plugin, len(password), got)
			}
		}
	}
	execAll(t, db, "ALTER USER 'dbpanel_cek'@'%' ACCOUNT LOCK")
	if got := ensureLogin(t, r, strings.Repeat("x", 80)); got.LoginOK {
		t.Errorf("locked: %+v", got)
	}
}

// A server that offers no TLS yet makes the login and says it was not tried.
func TestCheckAccountWithoutTLS(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--tls-version="}})
	db := rootDB(t, inst)
	execAll(t, db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	r := newPinRig(t, inst.Host(), pinDir(t, "replica", "10.0.0.1:3306"))
	for _, created := range []bool{true, false} {
		want := proto.EnsureCheckAccountResult{Created: created, NoTLS: true}
		if got := ensureLogin(t, r, "rahasia-satu"); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
	wantShape(t, db)
}

// On a server whose default plugin is sha256_password the agent's own login
// still gets the named one, and a row of the other plugin is still checked.
func TestCheckAccountCapturedOtherDefaultPlugin(t *testing.T) {
	// --loose-: MySQL 9 removed the option and its variable, and would not
	// start with it.
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--loose-default-authentication-plugin=sha256_password"}})
	db := rootDB(t, inst)
	var old string
	err := db.QueryRow("SELECT @@default_authentication_plugin").Scan(&old)
	if v, series := instanceVersion(t, inst); series == "8.0" {
		if err != nil || old != "sha256_password" {
			t.Fatalf("MySQL %s: default_authentication_plugin = %q, %v", v, old, err)
		}
	} else {
		if mysqlErrNumber(err) != 1193 {
			t.Fatalf("MySQL %s: default_authentication_plugin = %q, %v; measured errno 1193, unknown variable", v, old, err)
		}
		// The first factor of authentication_policy names the default here.
		execAll(t, db, "SET GLOBAL authentication_policy = 'sha256_password'")
	}
	execAll(t, db, "CREATE USER ''@'localhost'", "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	r := newPinRig(t, inst.Host(), pinDir(t, "replica", "10.0.0.1:3306"))
	for _, created := range []bool{true, false} {
		want := proto.EnsureCheckAccountResult{Created: created, LoginOK: true, CapturedBy: "''@'localhost'"}
		if got := ensureLogin(t, r, "rahasia-satu"); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
	if got := amStrings(t, db, "SELECT plugin FROM mysql.user WHERE User = 'dbpanel_cek'"); !slices.Equal(got, []string{"caching_sha2_password"}) {
		t.Errorf("plugin = %q, want the named one whatever the default", got)
	}
	// An existing login of the other default is still checked against its
	// stored hash.
	execAll(t, db, "SET GLOBAL read_only = OFF", "ALTER USER 'dbpanel_cek'@'%' IDENTIFIED WITH sha256_password BY 'rahasia-satu'")
	want := proto.EnsureCheckAccountResult{LoginOK: true, CapturedBy: "''@'localhost'"}
	if got := ensureLogin(t, r, "rahasia-satu"); got != want {
		t.Errorf("sha256_password row: %+v, want %+v", got, want)
	}
	if got := ensureLogin(t, r, "rahasia-dua"); got.LoginOK {
		t.Errorf("another password: %+v", got)
	}
}
