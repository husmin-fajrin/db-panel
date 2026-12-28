package mysql_test

import (
	"context"
	"database/sql"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Every account the product creates names caching_sha2_password, which both
// supported series have: an account left to the server's default may get a
// plugin MySQL 9 removed.

const (
	plDump  = "dbpanel_dump_0a1b2c3d"
	plClone = "dbpanel_klon_00000002"
	plRepl  = "dbpanel_r12_4fa19c03"
	plPw    = "Plugin-Sandi-123"
)

// otherDefault makes the server's default plugin another one than the
// product names: mysql_native_password on 8.0; 9.x has not got that one, so
// sha256_password.
func otherDefault(t *testing.T, inst *testmysql.Instance, db *sql.DB) string {
	t.Helper()
	plugin := "mysql_native_password"
	if _, series := instanceVersion(t, inst); series != "8.0" {
		plugin = "sha256_password"
		execAll(t, db, "SET GLOBAL authentication_policy = 'sha256_password'")
	}
	execAll(t, db, "CREATE USER kontrol@'%' IDENTIFIED BY '"+plPw+"'")
	if got := pluginOf(t, db, "kontrol", "%"); got != plugin {
		t.Fatalf("an account without a named plugin got %q, want the server's default %q", got, plugin)
	}
	return plugin
}

// nativeDefault are the arguments that make mysql_native_password the default
// on 8.0; --loose- so that 9.x, without the option, starts too.
var nativeDefault = []string{"--loose-default-authentication-plugin=mysql_native_password"}

func pluginOf(t *testing.T, db *sql.DB, user, host string) string {
	t.Helper()
	return amString(t, db, "SELECT plugin FROM mysql.user WHERE user = "+sqlLiteral(user)+" AND host = "+sqlLiteral(host))
}

func makeCopyAccounts(t *testing.T, r *pinRig) {
	t.Helper()
	host := testmysql.HostIP(t)
	for _, p := range []proto.DumpUserParams{
		{User: plDump, Password: plPw, FromHost: host, RequireSSL: true},
		{User: plClone, Password: plPw, FromHost: host, RequireSSL: true, Purpose: "clone"},
	} {
		if resp := r.dispatch("mysql.createDumpUser", p); !resp.OK {
			t.Fatalf("createDumpUser %s: %+v", p.User, resp.Error)
		}
	}
}

func TestProductAccountsNameThePlugin(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: nativeDefault})
	db := rootDB(t, inst)
	t.Logf("server default: %s", otherDefault(t, inst, db))
	r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	ensureLogin(t, r, plPw)
	makeCopyAccounts(t, r)
	raEnsure(t, r, plRepl, testmysql.HostIP(t), plPw)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := mysql.ResetAdmin(context.Background(), conn, &memCreds{}); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][2]string{{"dbpanel_cek", "%"}, {plDump, testmysql.HostIP(t)}, {plClone, testmysql.HostIP(t)},
		{plRepl, testmysql.HostIP(t)}, {"dbpanel_admin", "localhost"}} {
		if got := pluginOf(t, db, a[0], a[1]); got != "caching_sha2_password" {
			t.Errorf("%s@%s has plugin %s, want caching_sha2_password", a[0], a[1], got)
		}
	}
}

// TestProductAccountPaths: the accounts, made by the product on servers whose
// default is another plugin, over every connection the product makes with
// them. FLUSH PRIVILEGES empties caching_sha2_password's cache before each, so
// that every login is a full one.
func TestProductAccountPaths(t *testing.T) {
	args := append(append([]string{}, cloneArgs...), nativeDefault...)
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: args, BindHostIP: true})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: args})
	mdb, rdb := rootDB(t, master), rootDB(t, replica)
	m := testMySQLCA(t)
	host := testmysql.HostIP(t)
	certPEM, _, _ := requestCert(t, master, m, host)
	decode[proto.TLSInstallResult](t, dispatch(t, master.Host(), "mysql.tlsInstall",
		proto.TLSInstallParams{CertPEM: string(certPEM), CAPEM: string(m.CAPEM()), VerifyHost: host}))
	fillMaster(t, mdb)
	otherDefault(t, master, mdb)
	trust := decode[proto.TLSTrustResult](t, dispatch(t, replica.Host(), "mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(m.CAPEM())}))
	r := newPinRig(t, master.Host(), pinDir(t, "master", ""))
	cold := func() { execAll(t, mdb, "FLUSH PRIVILEGES") }

	// The check login: over the socket with TLS, and over TCP with the
	// certificate verified (the peer read).
	cold()
	if res := ensureLogin(t, r, plPw); !res.LoginOK {
		t.Fatalf("check login over the socket: %+v", res)
	}
	cold()
	peer := mysql.ReadPeer(t.Context(), proto.PeerCred{Host: host, Port: master.Port, User: "dbpanel_cek",
		Password: plPw, SSLCA: trust.CAPath, Verify: true}, 5*time.Second)
	if !peer.Reachable || peer.Err != "" || peer.ServerUUID == "" {
		t.Fatalf("check login over TCP: %+v", peer)
	}
	makeCopyAccounts(t, r)

	// The replica's admin account, which the load runs under (mysql client,
	// over the socket).
	admin := &memCreds{p: proto.ConnectParams{User: "root"}}
	conn, err := rdb.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := mysql.ResetAdmin(context.Background(), conn, admin); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	// mysqldump and the mysql client, as the dump account.
	cold()
	p := dumpParams(master, "a")
	p.Host = host
	p.User, p.Password, p.CheckPassword = plDump, plPw, plPw
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	snapshotResult(t, newSnapshotRig(replica.HostWith(admin), admin).run(t, "mysql.dumpFrom", p))
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Fatalf("a.t rows after the dump = %d", n)
	}

	// CLONE, as the clone account.
	cold()
	p = cloneParams(master)
	p.Host, p.User, p.Password = host, plClone, plPw
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	snapshotResult(t, rootRig(replica).run(t, "mysql.cloneFrom", p))
	rdb = rootDB(t, replica)

	// The replication channel, as the replica's account.
	raEnsure(t, r, plRepl, host, plPw)
	cold()
	sp := sourceParams(master)
	sp.Host, sp.User, sp.Password = host, plRepl, plPw
	sp.SSL, sp.VerifyServerCert, sp.SSLCA = true, true, filepath.Clean(trust.CAPath)
	decode[proto.ReplicaStatus](t, dispatch(t, replica.Host(), "mysql.configureReplication", sp))
	decode[proto.ReplicaStatus](t, dispatch(t, replica.Host(), "mysql.startReplica", nil))
	execAll(t, mdb, "INSERT INTO a.t VALUES (99, 'x')")
	am2Until(t, "the row on the replica", 30*time.Second, func() (bool, string) {
		st := amReplStatus(t, rdb)
		return count(t, rdb, "SELECT COUNT(*) FROM a.t WHERE id = 99") == 1,
			st["Replica_IO_Running"] + " " + st["Last_IO_Errno"] + " " + st["Last_IO_Error"] + " " + st["Last_SQL_Error"]
	})
	if st := amReplStatus(t, rdb); st["Source_SSL_Verify_Server_Cert"] != "Yes" {
		t.Errorf("channel: %v", st)
	}

	// Read only, over TCP, without TLS: no account is let in, so no path
	// needs the server's RSA key.
	for _, user := range []string{"dbpanel_cek", plRepl} {
		if err := loginNoTLS(t, master, user, plPw); err == nil {
			t.Errorf("%s logged in without TLS (port %s)", user, strconv.Itoa(master.Port))
		}
	}
}

// TestCheckAccountOtherPlugin: an existing check login with
// mysql_native_password is reported and left as it is. 8.0 lets it in; on
// 9.x, where the row comes from an upgrade in place (written here as the
// upgrade leaves it), the server has no such plugin. Dropping it has the
// next call make one that works.
func TestCheckAccountOtherPlugin(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	_, series := instanceVersion(t, inst)
	if res := ensureLogin(t, r, plPw); !res.LoginOK || res.NativePlugin || res.PluginMissing {
		t.Fatalf("a new login = %+v", res)
	}
	if series == "8.0" {
		execAll(t, db, "ALTER USER 'dbpanel_cek'@'%' IDENTIFIED WITH mysql_native_password BY '"+plPw+"'")
	} else {
		execAll(t, db, "UPDATE mysql.user SET plugin = 'mysql_native_password', authentication_string = "+
			"'*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9' WHERE user = 'dbpanel_cek'", "FLUSH PRIVILEGES")
	}
	rows := accountRows(t, db)
	res := ensureLogin(t, r, plPw)
	missing := series != "8.0"
	if res.Created || !res.NativePlugin || res.PluginMissing != missing || res.LoginOK == missing {
		t.Errorf("a native login = %+v", res)
	}
	if got := accountRows(t, db); len(got) != len(rows) || pluginOf(t, db, "dbpanel_cek", "%") != "mysql_native_password" {
		t.Errorf("the account was changed: %q -> %q", rows, got)
	}
	execAll(t, db, "DROP USER IF EXISTS 'dbpanel_cek'@'%'")
	if res := ensureLogin(t, r, plPw); !res.Created || !res.LoginOK || res.NativePlugin || res.PluginMissing {
		t.Errorf("after the drop = %+v", res)
	}
}

// loginNoTLS logs in to inst over TCP without TLS.
func loginNoTLS(t *testing.T, inst *testmysql.Instance, user, password string) error {
	t.Helper()
	cfg := drv.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = user, password, "tcp"
	cfg.Addr = net.JoinHostPort(testmysql.HostIP(t), strconv.Itoa(inst.Port))
	c, err := drv.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	defer db.Close()
	return db.Ping()
}

// TestCheckAccountRefusedByOtherRow: an anonymous row with the old plugin
// takes the server's own logins under the check login's name. 9.x answers
// 1524 for it, 8.0 refuses the password (1045): both judge the '%' row's
// stored hash, which is the row the peers log in to.
func TestCheckAccountRefusedByOtherRow(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	r := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	_, series := instanceVersion(t, inst)
	ensureLogin(t, r, plPw)
	if series == "8.0" {
		execAll(t, db, "CREATE USER ''@'localhost' IDENTIFIED WITH mysql_native_password BY 'lain'")
	} else {
		execAll(t, db, "CREATE USER ''@'localhost'")
		oldPlugin(t, db, "")
	}
	res := ensureLogin(t, r, plPw)
	want := proto.EnsureCheckAccountResult{LoginOK: true, CapturedBy: "''@'localhost'"}
	if res != want {
		t.Errorf("anonymous row beside a good login = %+v, want %+v", res, want)
	}
	// Another password than the row's: the login's own fault, proven.
	if res := ensureLogin(t, r, "sandi-lain-9"); res != (proto.EnsureCheckAccountResult{}) {
		t.Errorf("wrong password behind the anonymous row = %+v", res)
	}
	// A row whose password cannot be checked cannot be proven.
	execAll(t, db, "UPDATE mysql.user SET plugin = 'authentication_ldap_simple' WHERE user = 'dbpanel_cek'", "FLUSH PRIVILEGES")
	want = proto.EnsureCheckAccountResult{CapturedBy: "''@'localhost'", PluginRefused: series != "8.0"}
	if res := ensureLogin(t, r, plPw); res != want {
		t.Errorf("unprovable behind the anonymous row = %+v, want %+v", res, want)
	}
	execAll(t, db, "UPDATE mysql.user SET plugin = 'caching_sha2_password' WHERE user = 'dbpanel_cek'", "FLUSH PRIVILEGES")
	execAll(t, db, "DROP USER ''@'localhost'")
	if res := ensureLogin(t, r, plPw); res != (proto.EnsureCheckAccountResult{LoginOK: true}) {
		t.Errorf("after the other row is dropped = %+v", res)
	}
	// The login's own row with the old plugin, behind an anonymous row
	// that would take the login: the peers still cannot use it.
	if series == "8.0" {
		return
	}
	oldPlugin(t, db, "dbpanel_cek")
	execAll(t, db, "CREATE USER ''@'localhost'")
	want = proto.EnsureCheckAccountResult{NativePlugin: true, PluginMissing: true}
	if res := ensureLogin(t, r, plPw); res != want {
		t.Errorf("own old row behind an anonymous one = %+v, want %+v", res, want)
	}
}

// oldPlugin leaves user's row as an upgrade in place to 9.x leaves a
// mysql_native_password one.
func oldPlugin(t *testing.T, db *sql.DB, user string) {
	t.Helper()
	execAll(t, db, "UPDATE mysql.user SET plugin = 'mysql_native_password', authentication_string = "+
		"'*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9' WHERE user = "+sqlLiteral(user), "FLUSH PRIVILEGES")
}

// TestSelectiveCopyAnonymousOldRow: a selective replica keeps its own
// accounts through the first copy (only the panel's are dropped and the
// check login made again), so an anonymous row with the old plugin stays
// and takes the server's own logins. The new login is good: it has to be
// accepted, or the job can never finish.
func TestSelectiveCopyAnonymousOldRow(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	_, series := instanceVersion(t, inst)
	if series == "8.0" {
		execAll(t, db, "CREATE USER ''@'localhost' IDENTIFIED WITH mysql_native_password BY 'lain'")
	} else {
		execAll(t, db, "CREATE USER ''@'localhost'")
		oldPlugin(t, db, "")
	}
	r := newPinRig(t, inst.Host(), pinDir(t, "replica", ""))
	want := proto.EnsureCheckAccountResult{LoginOK: true, CapturedBy: "''@'localhost'"}
	for _, copyNo := range []string{"first copy", "Buat replika dari awal"} {
		if err := mysql.CleanCopyAccounts(context.Background(), db, plPw); err != nil {
			t.Fatal(err)
		}
		if res := ensureLogin(t, r, plPw); res != want {
			t.Errorf("%s: %+v, want %+v", copyNo, res, want)
		}
	}
}
