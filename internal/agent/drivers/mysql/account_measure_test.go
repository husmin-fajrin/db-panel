package mysql_test

// Measurements of plan 5c (one replication account per replica, mandatory
// certificate check) on a real mysqld: U-1, U-2, U-3, U-6, U-7 and U-11.
// They stay as regression guards: a MySQL release that behaves otherwise
// fails here before the code that relies on it does.
//
// Measured 2026-12-25 on mysqld 8.0.46-0ubuntu0.24.04.5 (servers listen on
// 127.0.0.1 and the machine's own IPv4 address; admin = root over the
// socket; kernel without IPv6):
//
//	U-1  a replica with REPLICATE_WILD_DO_TABLE=('db.%') skips CREATE USER,
//	     GRANT and DROP USER, all three, also for accounts it has of its own
//	     (its grants stay, the account stays after the master's DROP USER),
//	     for a lone GRANT for an account it lacks, and with db as the
//	     session's default database; its SQL thread runs, errno 0. A full
//	     replica applies all three.
//	U-2  an account with REQUIRE SSL and no grant answers every statement of
//	     ReadPeer, ReadPeerSign, the marked read and the claim session.
//	     Refused: SELECT from a user table 1142; mysqldump --databases 1044;
//	     a replica configured with it IO errno 13120 (COM_REGISTER_REPLICA,
//	     1045); a binary log dump without registering, COM_BINLOG_DUMP and
//	     COM_BINLOG_DUMP_GTID alike (mysqlbinlog: "you need ... the
//	     REPLICATION SLAVE privilege(s)"; the same command with that
//	     privilege reads the log); CLONE INSTANCE FROM 3862 (donor 1227, BACKUP_ADMIN). mysqldump
//	     --all-databases is not refused: exit 0 with an empty dump (no
//	     schema, no row), as no database is visible to the account.
//	U-3  REPLICATION SLAVE alone replicates with GTID auto-position over TLS;
//	     BACKUP_ADMIN alone is enough for a CLONE donor account.
//	U-6  an account @'<IPv4>' logs in with skip_name_resolve ON and OFF, with
//	     and without a reverse name (a hosts file in mysqld's own mount
//	     namespace). With lookup on and a name, USER() and PROCESSLIST.HOST
//	     give the name; CURRENT_USER() gives the account's host.
//	U-7  mysql.user.host keeps the written form, lower-cased. Matching is
//	     against the canonical short form: @'::1' and @'2001:db8::a' (also
//	     written upper case) match, the long forms match nothing, and
//	     @'::ffff:<IPv4>' matches nothing: a v4-mapped client is seen and
//	     matched as plain IPv4. IPv6 client addresses are simulated
//	     (LD_PRELOAD getpeername, amPeerShim); the transport is IPv4.
//	U-11 CREATE USER IF NOT EXISTS and GRANT replicated to a replica that
//	     has the account: SQL thread runs, its password and TLS requirement
//	     stay, the GRANT applies, no errant GTID.

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const amPassword = "Am-measure-Pw1"

// amStart is an instance that also listens on the machine's own address,
// and its root account over the socket.
func amStart(t *testing.T, extra ...string) (*testmysql.Instance, *sql.DB) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{BindHostIP: true, ExtraArgs: extra})
	return inst, rootDB(t, inst)
}

func amExec(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// amUnlogged runs stmts in one session that writes no binary log.
func amUnlogged(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range append(append([]string{"SET SESSION sql_log_bin=0"}, stmts...), "SET SESSION sql_log_bin=1") {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func amString(t *testing.T, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var v sql.NullString
	if err := db.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v.String
}

// amStrings are the first column of every row of q.
func amStrings(t *testing.T, db *sql.DB, q string) []string {
	t.Helper()
	rows, err := db.Query(q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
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

// amReplStatus is SHOW REPLICA STATUS by column name.
func amReplStatus(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SHOW REPLICA STATUS")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	out := map[string]string{}
	if rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, c := range cols {
			out[c] = vals[i].String
		}
	}
	return out
}

// amFollow points replica at source's server with user (TLS required, GTID
// auto-position), with filter when given, and starts it.
func amFollow(t *testing.T, replica *sql.DB, source *testmysql.Instance, user, filter string) {
	t.Helper()
	amExec(t, replica, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='%s', SOURCE_PORT=%d, "+
		"SOURCE_USER='%s', SOURCE_PASSWORD='%s', SOURCE_AUTO_POSITION=1, SOURCE_SSL=1",
		testmysql.HostIP(t), source.Port, user, amPassword))
	if filter != "" {
		amExec(t, replica, filter)
	}
	amExec(t, replica, "START REPLICA")
}

// amSync waits for replica to have executed everything source has, at most
// 15 s, and returns its status; caught is false when it did not get there.
func amSync(t *testing.T, source, replica *sql.DB) (st map[string]string, caught bool) {
	t.Helper()
	set := amString(t, source, "SELECT @@global.gtid_executed")
	got := amString(t, replica, "SELECT WAIT_FOR_EXECUTED_GTID_SET(?, 15)", set)
	return amReplStatus(t, replica), got == "0"
}

func amHas(t *testing.T, db *sql.DB, user string) bool {
	t.Helper()
	return amString(t, db, "SELECT COUNT(*) FROM mysql.user WHERE user = ?", user) != "0"
}

// amTopology is a master, a full replica and a replica of database db only.
type amTopology struct {
	mInst, fInst, paInst *testmysql.Instance
	m, f, pa             *sql.DB
}

func amReplicas(t *testing.T) *amTopology {
	t.Helper()
	a := &amTopology{}
	a.mInst, a.m = amStart(t)
	a.fInst, a.f = amStart(t)
	a.paInst, a.pa = amStart(t)
	amExec(t, a.m,
		"CREATE USER am_feed@'%' IDENTIFIED BY '"+amPassword+"'", "GRANT REPLICATION SLAVE ON *.* TO am_feed@'%'",
		"CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)",
		"CREATE DATABASE other", "CREATE TABLE other.t (id INT PRIMARY KEY)")
	amFollow(t, a.f, a.mInst, "am_feed", "")
	amFollow(t, a.pa, a.mInst, "am_feed", "CHANGE REPLICATION FILTER REPLICATE_WILD_DO_TABLE=('db.%')")
	for _, r := range []*sql.DB{a.f, a.pa} {
		if st, ok := amSync(t, a.m, r); !ok {
			t.Fatalf("replica not caught up: %v", st)
		}
	}
	if got := amStrings(t, a.pa, "SHOW DATABASES LIKE 'other'"); len(got) != 0 {
		t.Fatalf("the filtered replica has database other: the filter is not in force")
	}
	return a
}

// check waits for both replicas after the statement what and requires both
// SQL threads to run without an error.
func (a *amTopology) check(t *testing.T, what string) {
	t.Helper()
	for name, r := range map[string]*sql.DB{"F": a.f, "Pa": a.pa} {
		st, ok := amSync(t, a.m, r)
		t.Logf("after %s: %s caught up=%v Replica_SQL_Running=%s Last_SQL_Errno=%s %s", what, name, ok,
			st["Replica_SQL_Running"], st["Last_SQL_Errno"], st["Last_SQL_Error"])
		if !ok || st["Replica_SQL_Running"] != "Yes" || st["Last_SQL_Errno"] != "0" {
			t.Errorf("after %s: %s SQL thread %s, errno %s, caught up %v; want running, 0, true",
				what, name, st["Replica_SQL_Running"], st["Last_SQL_Errno"], ok)
		}
	}
}

// amOpen is a TLS pool over TCP to the instance's own address.
func amOpen(t *testing.T, inst *testmysql.Instance, user string) *sql.DB {
	t.Helper()
	return amOpenDial(t, "tcp", net.JoinHostPort(testmysql.HostIP(t), strconv.Itoa(inst.Port)), user)
}

func amOpenDial(t *testing.T, network, addr, user string) *sql.DB {
	t.Helper()
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net, cfg.Addr = user, amPassword, network, addr
	cfg.TLSConfig = "skip-verify"
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	t.Cleanup(func() { db.Close() })
	return db
}

// amTool runs a MySQL client program with the account's password.
func amTool(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "MYSQL_PWD="+amPassword)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// amRunAs stops the instance and runs its mysqld again as a child of the
// test, through the wrapper command (when given) and with env added, until
// the test ends.
func amRunAs(t *testing.T, inst *testmysql.Instance, wrapper []string, env ...string) {
	t.Helper()
	inst.Stop(t)
	l := inst.Layout()
	argv := append(append([]string{}, wrapper...), l.MysqldPath, "--defaults-file="+l.ConfigFile)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = inst.Dir
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(time.Minute):
			cmd.Process.Kill()
			<-done
			t.Error("mysqld run by the test did not stop on SIGTERM")
		}
	})
	db := rootDB(t, inst)
	for deadline := time.Now().Add(time.Minute); db.Ping() != nil; time.Sleep(200 * time.Millisecond) {
		select {
		case <-done:
			b, _ := os.ReadFile(inst.ErrorLog)
			t.Fatalf("mysqld run by the test exited:\n%s", b)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("mysqld run by the test did not start")
		}
	}
}

// amPeerShim replaces getpeername in mysqld: a client that connects from
// 127.0.0.1N is seen with the address listed for N. It is the only way to
// give mysqld an IPv6 client on a kernel without IPv6; what MySQL then does
// with the address (formatting, matching) is its own code.
const amPeerShim = `
#define _GNU_SOURCE
#include <arpa/inet.h>
#include <dlfcn.h>
#include <netinet/in.h>
#include <string.h>
#include <sys/socket.h>

int getpeername(int fd, struct sockaddr *addr, socklen_t *len) {
	static int (*real)(int, struct sockaddr *, socklen_t *);
	static const char *fake[] = {"::1", "2001:db8::a", "::ffff:%s"};
	if (!real) real = dlsym(RTLD_NEXT, "getpeername");
	socklen_t size = *len;
	int rc = real(fd, addr, len);
	if (rc != 0 || addr->sa_family != AF_INET || size < sizeof(struct sockaddr_in6)) return rc;
	struct sockaddr_in *in = (struct sockaddr_in *)addr;
	unsigned n = ntohl(in->sin_addr.s_addr) - 0x7f00000b; /* 127.0.0.11 */
	if (n >= 3) return rc;
	struct sockaddr_in6 six;
	memset(&six, 0, sizeof six);
	six.sin6_family = AF_INET6;
	six.sin6_port = in->sin_port;
	inet_pton(AF_INET6, fake[n], &six.sin6_addr);
	memcpy(addr, &six, sizeof six);
	*len = sizeof six;
	return rc;
}
`

func TestAccountMeasurements(t *testing.T) {
	ctx := context.Background()

	t.Run("U1_AccountStatementsOnAFilteredReplica", func(t *testing.T) {
		a := amReplicas(t)
		host := testmysql.HostIP(t)
		acct := func(u string) string { return "'" + u + "'@'" + host + "'" }

		// CREATE USER.
		amExec(t, a.m, "CREATE USER IF NOT EXISTS "+acct("am_c")+" IDENTIFIED BY '"+amPassword+"'")
		a.check(t, "CREATE USER")
		if f, pa := amHas(t, a.f, "am_c"), amHas(t, a.pa, "am_c"); !f || pa {
			t.Errorf("CREATE USER: on F %v, on Pa %v; want applied on F, skipped on Pa", f, pa)
		}
		// GRANT, the account absent on Pa.
		amExec(t, a.m, "GRANT REPLICATION SLAVE ON *.* TO "+acct("am_c"))
		a.check(t, "GRANT")
		if amHas(t, a.pa, "am_c") {
			t.Error("GRANT: the account is on Pa")
		}
		// DROP USER.
		amExec(t, a.m, "DROP USER IF EXISTS "+acct("am_c"))
		a.check(t, "DROP USER")
		if f := amHas(t, a.f, "am_c"); f {
			t.Error("DROP USER: still on F")
		}

		// The same three for accounts Pa has of its own: are GRANT and DROP
		// USER skipped there too, or applied?
		mk := "CREATE USER " + acct("am_k") + " IDENTIFIED BY '" + amPassword + "'"
		for _, db := range []*sql.DB{a.m, a.f, a.pa} {
			amUnlogged(t, db, mk)
		}
		amExec(t, a.m, "GRANT REPLICATION SLAVE ON *.* TO "+acct("am_k"))
		a.check(t, "GRANT to an account Pa has")
		fg := amStrings(t, a.f, "SHOW GRANTS FOR "+acct("am_k"))
		pg := amStrings(t, a.pa, "SHOW GRANTS FOR "+acct("am_k"))
		t.Logf("grants of am_k: F %q, Pa %q", fg, pg)
		if !strings.Contains(strings.Join(fg, ";"), "REPLICATION SLAVE") || strings.Contains(strings.Join(pg, ";"), "REPLICATION SLAVE") {
			t.Errorf("GRANT to an account Pa has: F %q, Pa %q; want applied on F, skipped on Pa", fg, pg)
		}
		amExec(t, a.m, "DROP USER IF EXISTS "+acct("am_k"))
		a.check(t, "DROP USER of an account Pa has")
		if f, pa := amHas(t, a.f, "am_k"), amHas(t, a.pa, "am_k"); f || !pa {
			t.Errorf("DROP USER of an account Pa has: on F %v, on Pa %v; want gone on F, kept on Pa", f, pa)
		}

		// A GRANT alone, for an account the master and F have and Pa lacks.
		for _, db := range []*sql.DB{a.m, a.f} {
			amUnlogged(t, db, "CREATE USER "+acct("am_g")+" IDENTIFIED BY '"+amPassword+"'")
		}
		amExec(t, a.m, "GRANT REPLICATION SLAVE ON *.* TO "+acct("am_g"))
		a.check(t, "a lone GRANT for an account Pa lacks")
		if amHas(t, a.pa, "am_g") {
			t.Error("lone GRANT: the account is on Pa")
		}

		// With the replicated database as the session's default database.
		c, err := a.m.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for _, q := range []string{"USE db", "CREATE USER IF NOT EXISTS " + acct("am_u") + " IDENTIFIED BY '" + amPassword + "'",
			"GRANT REPLICATION SLAVE ON *.* TO " + acct("am_u")} {
			if _, err := c.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		a.check(t, "CREATE USER and GRANT after USE db")
		if f, pa := amHas(t, a.f, "am_u"), amHas(t, a.pa, "am_u"); !f || pa {
			t.Errorf("after USE db: on F %v, on Pa %v; want applied on F, skipped on Pa", f, pa)
		}
	})

	t.Run("U2_AccountWithNoGrant", func(t *testing.T) {
		mInst, m := amStart(t, cloneArgs...)
		_, r := amStart(t, cloneArgs...)
		host := testmysql.HostIP(t)
		// The name is the one the product's marker read accepts, so that
		// its helpers run to their end.
		const user = "dbpanel_cek"
		acct := "'" + user + "'@'" + host + "'"
		amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)",
			"CREATE USER "+acct+" IDENTIFIED BY '"+amPassword+"' REQUIRE SSL")
		grants := amStrings(t, m, "SHOW GRANTS FOR "+acct)
		t.Logf("grants: %q", grants)
		if len(grants) != 1 || !strings.HasPrefix(grants[0], "GRANT USAGE ON *.* TO ") {
			t.Fatalf("grants = %q, want USAGE only", grants)
		}
		uuid := amString(t, m, "SELECT @@global.server_uuid")
		gtids := amString(t, m, "SELECT @@global.gtid_executed")

		conn, _ := cmPin(t, amOpen(t, mInst, user))
		for _, q := range []string{
			"SELECT @@global.server_uuid", "SELECT @@global.read_only", "SELECT @@global.super_read_only",
			"SELECT @@global.gtid_executed", "SELECT @@global.init_file", "SELECT CONNECTION_ID()", "SELECT CURRENT_USER()",
			"SELECT IS_USED_LOCK('" + cmSewa + "')", "SELECT IS_FREE_LOCK('" + cmSewa + "')",
			"SELECT GET_LOCK('" + cmClaim + "', 0)", "SELECT IS_USED_LOCK('" + cmClaim + "') = CONNECTION_ID()",
			"SELECT RELEASE_LOCK('" + cmClaim + "')", "SELECT UNIX_TIMESTAMP()", "SHOW GLOBAL STATUS LIKE 'Uptime'",
			"SHOW GRANTS FOR CURRENT_USER()", "SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''", "SELECT 1",
		} {
			rows, err := conn.QueryContext(ctx, q)
			if err == nil {
				for rows.Next() {
				}
				err = rows.Err()
				rows.Close()
			}
			t.Logf("%-60s %s", q, cmErrno(err))
			if err != nil {
				t.Errorf("needed read %q: %s", q, cmErrno(err))
			}
		}

		// The product's own reads and the claim session.
		cred := vc(t, mInst.Host(), proto.PeerCred{Host: host, Port: mInst.Port, User: user, Password: amPassword})
		st := mysql.ReadPeer(ctx, cred, 5*time.Second)
		t.Logf("ReadPeer: reachable=%v uuid=%s ro=%v sro=%v gtid=%q err=%q", st.Reachable, st.ServerUUID, st.ReadOnly, st.SuperReadOnly, st.GTIDExecuted, st.Err)
		if !st.Reachable || st.ServerUUID != uuid || st.GTIDExecuted != gtids || st.ReadOnly || st.SuperReadOnly {
			t.Errorf("ReadPeer = %+v", st)
		}
		const lease = cmSewa
		admin, adminID := cmPin(t, m)
		if v := cmMustQ(t, admin, "SELECT GET_LOCK(?, 0)", lease); v.Int64 != 1 {
			t.Fatalf("admin GET_LOCK = %s", cmShow(v))
		}
		st = mysql.ReadPeerSign(ctx, cred, 5*time.Second, lease)
		if !st.Reachable || !st.SignHeld || st.SignHolder != adminID {
			t.Errorf("ReadPeerSign = %+v, want the sign held by %d", st, adminID)
		}
		st = mysql.ReadPeerMarked(ctx, cred, 5*time.Second, lease)
		if _, err := st.MarkerReadable(); err != nil {
			t.Errorf("marked read: %v (%+v)", err, st)
		}
		claim, err := mysql.RealOpenClaim(ctx, cred)
		if err != nil {
			t.Fatalf("open claim: %v", err)
		}
		defer claim.Close()
		holder, err := claim.WaitLeaseFree(ctx, lease, 100*time.Millisecond, time.Second)
		t.Logf("WaitLeaseFree while held: holder=%d err=%v", holder, err)
		if err == nil || holder != adminID {
			t.Errorf("WaitLeaseFree while held = %d, %v; want holder %d and the held error", holder, err, adminID)
		}
		cmMustQ(t, admin, "SELECT RELEASE_LOCK(?)", lease)
		if _, err := claim.WaitLeaseFree(ctx, lease, 100*time.Millisecond, 5*time.Second); err != nil {
			t.Errorf("WaitLeaseFree: %v", err)
		}
		st, err = claim.FinalRead(ctx, "", lease)
		if err != nil || !st.LeaseRead || !st.LeaseFree || st.MarkerErr != nil {
			t.Errorf("FinalRead = %+v, %v", st, err)
		}
		// There is no marker: every statement answers and the answer is
		// "the marker changed", not a read error.
		err = claim.RecheckBeforeOpen(ctx, "0123456789abcdef", uuid)
		t.Logf("RecheckBeforeOpen: %v", err)
		if err == nil || err.Error() != "tanda kunci berubah" {
			t.Errorf("RecheckBeforeOpen = %v, want the changed-marker answer", err)
		}
		claim.Close()

		// The refusals.
		u := amOpen(t, mInst, user)
		_, err = u.ExecContext(ctx, "SELECT * FROM db.t")
		t.Logf("SELECT from a user table: %s", cmErrno(err))
		if mysqlErrNumber(err) != 1142 {
			t.Errorf("SELECT = %s, want errno 1142", cmErrno(err))
		}
		t.Logf("SHOW DATABASES: %q", amStrings(t, u, "SHOW DATABASES"))

		common := []string{"--no-defaults", "--host=" + host, "--port=" + strconv.Itoa(mInst.Port), "--user=" + user, "--ssl-mode=REQUIRED"}
		dump := func(what ...string) (string, error) {
			out, err := amTool(t, "mysqldump", append(append([]string{}, common...), what...)...)
			t.Logf("mysqldump %v: %v\n%s", what, err, out)
			for _, data := range []string{"CREATE DATABASE", "CREATE TABLE", "INSERT INTO"} {
				if strings.Contains(out, data) {
					t.Errorf("mysqldump %v got %q out of the server", what, data)
				}
			}
			return out, err
		}
		if out, err := dump("--databases", "db"); err == nil || !strings.Contains(out, "Got error: 1044") {
			t.Errorf("mysqldump --databases db: %v, want refused with 1044", err)
		}
		// Surprising: with no visible database there is nothing to
		// refuse, and mysqldump succeeds with an empty dump.
		if _, err := dump("--all-databases"); err != nil {
			t.Errorf("mysqldump --all-databases: %v, measured: exit 0 with an empty dump", err)
		}

		amFollow(t, r, mInst, user, "")
		var st2 map[string]string
		waitFor := time.Now().Add(30 * time.Second)
		for st2 = amReplStatus(t, r); st2["Last_IO_Errno"] == "0" && time.Now().Before(waitFor); st2 = amReplStatus(t, r) {
			time.Sleep(200 * time.Millisecond)
		}
		t.Logf("replica configured with it: Replica_IO_Running=%s Last_IO_Errno=%s %s", st2["Replica_IO_Running"], st2["Last_IO_Errno"], st2["Last_IO_Error"])
		if st2["Replica_IO_Running"] == "Yes" || st2["Last_IO_Errno"] != "13120" {
			t.Errorf("replica IO = %s, errno %s; want refused with 13120", st2["Replica_IO_Running"], st2["Last_IO_Errno"])
		}
		if got := amStrings(t, r, "SHOW DATABASES LIKE 'db'"); len(got) != 0 {
			t.Error("the replica received the master's data")
		}
		amExec(t, r, "STOP REPLICA", "RESET REPLICA ALL")
		// A binary log dump without registering first, by both protocol
		// commands: COM_BINLOG_DUMP and COM_BINLOG_DUMP_GTID. The same
		// command with an account that holds REPLICATION SLAVE is the
		// control that it reads the log at all.
		const reader = "am_reader"
		amExec(t, m, "CREATE USER '"+reader+"'@'"+host+"' IDENTIFIED BY '"+amPassword+"'",
			"GRANT REPLICATION SLAVE ON *.* TO '"+reader+"'@'"+host+"'")
		logs := amStrings(t, m, "SELECT File_name FROM performance_schema.log_status, "+
			"JSON_TABLE(LOCAL, '$' COLUMNS (File_name VARCHAR(255) PATH '$.binary_log_file')) j")
		for _, protocol := range []string{"BINLOG-DUMP-NON-GTIDS", "BINLOG-DUMP-GTIDS"} {
			binlog := func(account string) (string, error) {
				return amTool(t, "mysqlbinlog", "--no-defaults", "--host="+host, "--port="+strconv.Itoa(mInst.Port),
					"--user="+account, "--ssl-mode=REQUIRED", "--read-from-remote-source="+protocol, logs[0])
			}
			out, err := binlog(reader)
			if err != nil || !strings.Contains(out, "CREATE DATABASE db") {
				t.Fatalf("%s with REPLICATION SLAVE must read the log: %v\n%s", protocol, err, out)
			}
			out, err = binlog(user)
			t.Logf("mysqlbinlog --read-from-remote-source=%s: %v\n%s", protocol, err, out)
			if err == nil || !strings.Contains(out, "you need (at least one of) the REPLICATION SLAVE privilege(s)") {
				t.Errorf("%s was not refused for the missing privilege: %v\n%s", protocol, err, out)
			}
			for _, data := range []string{"CREATE DATABASE", "CREATE TABLE", "INSERT INTO", "SET @@SESSION.GTID_NEXT= '" + uuid} {
				if strings.Contains(out, data) {
					t.Errorf("%s got %q out of the server", protocol, data)
				}
			}
		}

		amExec(t, r, "SET GLOBAL clone_valid_donor_list = '"+host+":"+strconv.Itoa(mInst.Port)+"'")
		_, err = r.ExecContext(ctx, fmt.Sprintf("CLONE INSTANCE FROM '%s'@'%s':%d IDENTIFIED BY '%s' REQUIRE SSL", user, host, mInst.Port, amPassword))
		t.Logf("CLONE INSTANCE FROM: %s", cmErrno(err))
		if mysqlErrNumber(err) != 3862 || !strings.Contains(err.Error(), "1227") {
			t.Errorf("CLONE = %s, want 3862 (donor error 1227)", cmErrno(err))
		}
	})

	t.Run("U3_MinimalPrivileges", func(t *testing.T) {
		mInst, m := amStart(t, cloneArgs...)
		_, r := amStart(t)
		cInst, c := amStart(t, cloneArgs...)
		host := testmysql.HostIP(t)
		repl, donor := "'am_repl'@'"+host+"'", "'am_clone'@'"+host+"'"
		amExec(t, m,
			"CREATE USER "+repl+" IDENTIFIED BY '"+amPassword+"' REQUIRE SSL", "GRANT REPLICATION SLAVE ON *.* TO "+repl,
			"CREATE USER "+donor+" IDENTIFIED BY '"+amPassword+"' REQUIRE SSL", "GRANT BACKUP_ADMIN ON *.* TO "+donor,
			"CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)")
		for _, a := range []string{repl, donor} {
			t.Logf("grants: %q", amStrings(t, m, "SHOW GRANTS FOR "+a))
		}

		amFollow(t, r, mInst, "am_repl", "")
		amExec(t, m, "INSERT INTO db.t VALUES (2)")
		st, ok := amSync(t, m, r)
		t.Logf("replication with REPLICATION SLAVE only: caught up=%v IO=%s SQL=%s IO errno=%s SQL errno=%s auto position=%s",
			ok, st["Replica_IO_Running"], st["Replica_SQL_Running"], st["Last_IO_Errno"], st["Last_SQL_Errno"], st["Auto_Position"])
		if !ok || st["Replica_IO_Running"] != "Yes" || st["Replica_SQL_Running"] != "Yes" || st["Auto_Position"] != "1" {
			t.Fatalf("REPLICATION SLAVE alone is not enough: %v", st)
		}
		if n := amString(t, r, "SELECT COUNT(*) FROM db.t"); n != "2" {
			t.Errorf("rows on the replica = %s, want 2", n)
		}

		done := rootRig(cInst).run(t, "mysql.cloneFrom", proto.SnapshotParams{Host: host, Port: mInst.Port,
			User: "am_clone", Password: amPassword, SSL: true})
		res := snapshotResult(t, done)
		t.Logf("CLONE with BACKUP_ADMIN only: ok, method %s, gtid %q", res.Method, res.GTIDExecuted)
		if n := amString(t, c, "SELECT COUNT(*) FROM db.t"); n != "2" {
			t.Errorf("rows after CLONE = %s, want 2", n)
		}
	})

	t.Run("U6_NameLookup", func(t *testing.T) {
		const name = "dbp-measure.test"
		for _, skip := range []string{"ON", "OFF"} {
			for _, named := range []bool{false, true} {
				t.Run("skip_name_resolve_"+skip+map[bool]string{false: "_no_name", true: "_with_name"}[named], func(t *testing.T) {
					inst, root := amStart(t, "skip-name-resolve="+skip)
					host := testmysql.HostIP(t)
					amExec(t, root, "CREATE USER 'am_ip'@'"+host+"' IDENTIFIED BY '"+amPassword+"'")
					if named {
						// A hosts file in a mount namespace of mysqld's
						// own: the machine's is not touched.
						hosts := filepath.Join(t.TempDir(), "hosts")
						if err := os.WriteFile(hosts, []byte("127.0.0.1 localhost\n"+host+" "+name+"\n"), 0o644); err != nil {
							t.Fatal(err)
						}
						if out, err := exec.Command("unshare", "-m", "--propagation", "private", "true").CombinedOutput(); err != nil {
							t.Skipf("not measurable here: no private mount namespace: %v %s", err, out)
						}
						amRunAs(t, inst, []string{"unshare", "-m", "--propagation", "private", "sh", "-c",
							`mount --bind "$0" /etc/hosts && exec "$@"`, hosts})
						root = rootDB(t, inst)
					}
					if got := amString(t, root, "SELECT @@global.skip_name_resolve"); got != map[string]string{"ON": "1", "OFF": "0"}[skip] {
						t.Fatalf("skip_name_resolve = %s", got)
					}
					db := amOpen(t, inst, "am_ip")
					var user, current, plHost string
					err := db.QueryRow("SELECT USER(), CURRENT_USER(), (SELECT HOST FROM information_schema.PROCESSLIST WHERE ID = CONNECTION_ID())").
						Scan(&user, &current, &plHost)
					t.Logf("account @'%s': login %s; USER()=%q CURRENT_USER()=%q PROCESSLIST.HOST=%q", host, cmErrno(err), user, current, plHost)
					if err != nil {
						t.Fatalf("the IP account does not log in: %v", err)
					}
					seen := host
					if named && skip == "OFF" {
						seen = name
					}
					if user != "am_ip@"+seen || current != "am_ip@"+host || !strings.HasPrefix(plHost, seen+":") {
						t.Errorf("USER()=%q CURRENT_USER()=%q HOST=%q; want the client seen as %s, the account %s", user, current, plHost, seen, host)
					}
				})
			}
		}
	})

	t.Run("U7_AddressForms", func(t *testing.T) {
		host := testmysql.HostIP(t)
		accounts := []struct{ user, host string }{
			{"v4", host},
			{"lo", "::1"},
			{"lo_long", "0:0:0:0:0:0:0:1"},
			{"short", "2001:db8::a"},
			{"long", "2001:0db8:0000:0000:0000:0000:0000:000a"},
			{"upper", "2001:DB8::A"},
			{"mapped", "::ffff:" + host},
		}
		dir := t.TempDir()
		src, lib := filepath.Join(dir, "peer.c"), filepath.Join(dir, "peer.so")
		if err := os.WriteFile(src, []byte(strings.Replace(amPeerShim, "%s", host, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("gcc", "-shared", "-fPIC", "-o", lib, src, "-ldl").CombinedOutput(); err != nil {
			t.Skipf("not measurable here: no C compiler: %v %s", err, out)
		}
		inst, root := amStart(t, "skip-name-resolve=ON")
		for _, a := range accounts {
			amExec(t, root, "CREATE USER '"+a.user+"'@'"+a.host+"' IDENTIFIED BY '"+amPassword+"'")
			stored := amString(t, root, "SELECT Host FROM mysql.user WHERE User = ?", a.user)
			t.Logf("CREATE USER @'%s': mysql.user.Host = %q", a.host, stored)
			// MySQL stores the name as written, lower-cased.
			if stored != strings.ToLower(a.host) {
				t.Errorf("stored host of @'%s' = %q, want %q", a.host, stored, strings.ToLower(a.host))
			}
		}
		amRunAs(t, inst, nil, "LD_PRELOAD="+lib)

		port := strconv.Itoa(inst.Port)
		for i, client := range []struct {
			from, to, seen string
			match          []string
		}{
			{host, host, host, []string{"v4"}},
			{"127.0.0.11", "127.0.0.1", "::1", []string{"lo"}},
			{"127.0.0.12", "127.0.0.1", "2001:db8::a", []string{"short", "upper"}},
			{"127.0.0.13", "127.0.0.1", host, []string{"v4"}},
		} {
			network := "amfrom" + strconv.Itoa(i)
			gomysql.RegisterDialContext(network, testmysql.DialFrom(client.from))
			defer gomysql.DeregisterDialContext(network)
			var matched []string
			for _, a := range accounts {
				db := amOpenDial(t, network, net.JoinHostPort(client.to, port), a.user)
				var user string
				err := db.QueryRow("SELECT USER()").Scan(&user)
				switch {
				case err == nil:
					matched = append(matched, a.user)
					if user != a.user+"@"+client.seen {
						t.Errorf("USER() = %q, want %s@%s", user, a.user, client.seen)
					}
				case mysqlErrNumber(err) != 1045 && mysqlErrNumber(err) != 1130:
					t.Errorf("client %s as %s: %s", client.seen, a.user, cmErrno(err))
				}
				db.Close()
			}
			t.Logf("client seen as %s (from %s): accounts that log in: %v", client.seen, client.from, matched)
			if fmt.Sprint(matched) != fmt.Sprint(client.match) {
				t.Errorf("client %s matches %v, want %v", client.seen, matched, client.match)
			}
		}
	})

	t.Run("U11_CreateWhereTheReplicaHasTheAccount", func(t *testing.T) {
		a := amReplicas(t)
		host := testmysql.HostIP(t)
		acct := "'am_u'@'" + host + "'"
		amUnlogged(t, a.f, "CREATE USER "+acct+" IDENTIFIED BY 'Own-password-of-F1' REQUIRE SSL")
		auth := func(db *sql.DB) string {
			return amString(t, db, "SELECT CONCAT(HEX(authentication_string), ' ', ssl_type) FROM mysql.user WHERE user = 'am_u'")
		}
		before := auth(a.f)
		run := func(what string) {
			t.Helper()
			amExec(t, a.m, "CREATE USER IF NOT EXISTS "+acct+" IDENTIFIED BY '"+amPassword+"'",
				"GRANT REPLICATION SLAVE ON *.* TO "+acct)
			a.check(t, what)
			errant := amString(t, a.f, "SELECT GTID_SUBTRACT(@@global.gtid_executed, ?)",
				amString(t, a.m, "SELECT @@global.gtid_executed"))
			grants := amStrings(t, a.f, "SHOW GRANTS FOR "+acct)
			t.Logf("%s: F's password and TLS requirement unchanged=%v, errant GTIDs %q, F's grants %q", what, auth(a.f) == before, errant, grants)
			if auth(a.f) != before {
				t.Errorf("%s: F's account changed", what)
			}
			if errant != "" {
				t.Errorf("%s: F has errant GTIDs %q", what, errant)
			}
			if !strings.Contains(strings.Join(grants, ";"), "REPLICATION SLAVE") {
				t.Errorf("%s: the replicated GRANT did not apply on F: %q", what, grants)
			}
		}
		run("CREATE USER IF NOT EXISTS where the master lacked it")
		run("CREATE USER IF NOT EXISTS where the master had it")
		if _, err := amOpen(t, a.fInst, "am_u").ExecContext(ctx, "SELECT 1"); mysqlErrNumber(err) != 1045 {
			t.Errorf("login on F with the master's password = %s, want errno 1045", cmErrno(err))
		}
	})
}
