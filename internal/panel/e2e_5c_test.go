package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

// The end-to-end proof of the per-replica replication accounts and of the
// mandatory certificate checks. Every replica of these topologies has the
// same address, so their accounts differ by name only.

// e5cCheckUser is the login, without any privilege, that every replica of a
// topology shares and the master's agent reads them with.
const e5cCheckUser = "dbpanel_cek"

// movedIP is the address a test says a replica's account is for, instead of
// the one the replica connects from (TEST-NET-1: no server has it).
const movedIP = "192.0.2.10"

// e5cThree is the master of databases a and b with three replicas made
// through the UI: ra follows every database (copied with CLONE), rc too
// (copied with a full dump the form forces) and rb only database a.
type e5cThree struct {
	*e2ePromoteTopology
	rc *e2eNode
	// jobs are the Buat replika jobs, by server name.
	jobs map[string]string
}

// e5cDatabases makes databases a and b, each with one row, on the master.
func e5cDatabases(t *testing.T) func(*e2eNode) {
	return func(master *e2eNode) {
		t.Helper()
		execSQL(t, master.db,
			"CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO a.t VALUES (1, 'awal')",
			"CREATE DATABASE b", "CREATE TABLE b.t (id INT PRIMARY KEY, v VARCHAR(64))", "INSERT INTO b.t VALUES (1, 'awal')")
	}
}

// startE5C is a rig of the named servers: the first is the prepared master of
// databases a and b, the rest are not used yet.
func startE5C(t *testing.T, names ...string) *e2ePromoteTopology {
	t.Helper()
	e := newE2ERig(t, nil, e5cDatabases(t), names...)
	e.master = e.nodes[0]
	e.prepare(t)
	return e
}

func startE5CThree(t *testing.T) *e5cThree {
	t.Helper()
	e := &e5cThree{e2ePromoteTopology: startE5C(t, "master-e2e", "replika-a", "replika-b", "replika-c"),
		jobs: map[string]string{}}
	e.ra, e.rb, e.rc = e.nodes[1], e.nodes[2], e.nodes[3]
	e.onlyDBs = map[string][]string{e.rb.name: {"a"}}
	e.jobs[e.ra.name] = e.createReplica(t, e.master, e.ra, false, false)
	e.jobs[e.rc.name] = e.createReplicaDump(t, e.master, e.rc)
	e.jobs[e.rb.name] = e.createReplica(t, e.master, e.rb, false, false)
	for _, n := range []*e2eNode{e.ra, e.rb, e.rc} {
		waitRow(t, n.db, "a", 1, "awal")
	}
	return e
}

// createReplicaDump is createReplica with "Salin dengan dump" ticked.
func (e *e2ePromoteTopology) createReplicaDump(t *testing.T, master, target *e2eNode) string {
	t.Helper()
	_, vals := e.replicaForm(t, master, target, false)
	vals.Set("force_dump", "1")
	id := e.ui.postJob(fmt.Sprintf("/masters/%d/replicas", master.srv()), vals)
	job := waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	if job.Status != store.JobSucceeded {
		t.Fatalf("create_replica of %s with a dump ended %s: %s\n%s", target.name, job.Status, job.Error, jobLogText(t, e.p, id))
	}
	return id
}

// account is the active replication account the panel records for n.
func (e *e2ePromoteTopology) account(t *testing.T, n *e2eNode) store.ReplicaAccount {
	t.Helper()
	acc, err := e.p.Store.ActiveReplicaAccount(n.srv())
	if err != nil {
		t.Fatalf("active account of %s: %v", n.name, err)
	}
	if want := fmt.Sprintf("dbpanel_r%d_", n.srv()); !strings.HasPrefix(acc.Name, want) {
		t.Fatalf("account of %s = %q, want %s…", n.name, acc.Name, want)
	}
	return acc
}

// replicaStatusRow is SHOW REPLICA STATUS as a map; nil without a channel.
func replicaStatusRow(t *testing.T, db *sql.DB) map[string]string {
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
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for i, c := range cols {
		out[c] = vals[i].String
	}
	return out
}

// sqlStrings is the first column of q's rows.
func sqlStrings(t *testing.T, db *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(q, args...)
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

// accountHostsOn are the hosts of the accounts called name on db.
func accountHostsOn(t *testing.T, db *sql.DB, name string) []string {
	t.Helper()
	return sqlStrings(t, db, "SELECT host FROM mysql.user WHERE user = ? ORDER BY host", name)
}

// wantAccountRow requires that master holds acc once, for ip, with TLS
// required and REPLICATION SLAVE alone.
func wantAccountRow(t *testing.T, master *e2eNode, name, ip string) {
	t.Helper()
	if hosts := accountHostsOn(t, master.db, name); !slices.Equal(hosts, []string{ip}) {
		t.Fatalf("hosts of %s on %s = %q, want [%s]", name, master.name, hosts, ip)
	}
	want := "GRANT REPLICATION SLAVE ON *.* TO `" + name + "`@`" + ip + "`"
	if got := sqlStrings(t, master.db, "SHOW GRANTS FOR '"+name+"'@'"+ip+"'"); !slices.Equal(got, []string{want}) {
		t.Fatalf("grants of %s = %q, want %q", name, got, want)
	}
	if ssl := sqlStrings(t, master.db, "SELECT ssl_type FROM mysql.user WHERE user = ?", name); !slices.Equal(ssl, []string{"ANY"}) {
		t.Fatalf("ssl_type of %s = %q, want ANY (REQUIRE SSL)", name, ssl)
	}
}

// seedReplicaAccount puts a replica account on n as root MySQL, out of its
// binary log, and puts n's read-only flags back.
func seedReplicaAccount(t *testing.T, n *e2eNode, name, ip string) {
	t.Helper()
	ro, sro := flagsOf(t, n.db)
	conn, err := n.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	account := "'" + name + "'@'" + ip + "'"
	for _, q := range []string{
		"SET GLOBAL read_only = OFF",
		"SET SESSION sql_log_bin = 0",
		"CREATE USER " + account + " IDENTIFIED BY 'Benih-Sandi-e2e-1' REQUIRE SSL",
		"GRANT REPLICATION SLAVE ON *.* TO " + account,
		"SET SESSION sql_log_bin = 1",
		"SET GLOBAL read_only = " + ro,
		"SET GLOBAL super_read_only = " + sro,
	} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s on %s: %v", q, n.name, err)
		}
	}
}

// wantFollows waits until n receives and applies from master with the account
// name, verifying master's certificate.
func wantFollows(t *testing.T, master, n *e2eNode, name string) {
	t.Helper()
	var last map[string]string
	ok := func() bool {
		last = replicaStatusRow(t, n.db)
		return last != nil && last["Source_User"] == name && last["Source_Port"] == strconv.Itoa(master.inst.Port) &&
			last["Replica_IO_Running"] == "Yes" && last["Replica_SQL_Running"] == "Yes" &&
			last["Source_SSL_Verify_Server_Cert"] == "Yes"
	}
	deadline := time.Now().Add(e2eWait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s does not follow %s with %s: user %q port %q IO %q SQL %q verify %q, errors %q / %q",
				n.name, master.name, name, last["Source_User"], last["Source_Port"], last["Replica_IO_Running"],
				last["Replica_SQL_Running"], last["Source_SSL_Verify_Server_Cert"], last["Last_IO_Error"], last["Last_SQL_Error"])
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// wantNoCopyAccounts requires that no server holds the shared replication
// account of older releases or a temporary account of a copy.
func wantNoCopyAccounts(t *testing.T, nodes []*e2eNode) {
	t.Helper()
	for _, n := range nodes {
		left := sqlStrings(t, n.db, `SELECT CONCAT(user, '@', host) FROM mysql.user WHERE user = 'dbpanel_repl'
			OR user LIKE 'dbpanel!_klon!_%' ESCAPE '!' OR user LIKE 'dbpanel!_dump!_%' ESCAPE '!'`)
		if len(left) != 0 {
			t.Fatalf("accounts left on %s: %q", n.name, left)
		}
	}
}

// checkPassword is the password of the check login, as the panel stores it.
func (e *e2ePromoteTopology) checkPassword(t *testing.T) string {
	t.Helper()
	topo, err := e.p.Store.GetTopologyByMaster(e.master.srv())
	if err != nil {
		t.Fatal(err)
	}
	box, err := secrets.LoadOrCreate(filepath.Join(e.opts.ConfigDir, secretsKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := box.Open(topo.ReplPasswordEnc)
	if err != nil {
		t.Fatalf("open the stored password: %v", err)
	}
	return string(plain)
}

// e5cFrom2 is the dial network whose connections come from 127.0.0.2.
const e5cFrom2 = "e5cfrom2"

// dialAs logs in to addr as user over TLS; the error is the login's.
func dialAs(t *testing.T, network, addr, user, password string) (*sql.DB, error) {
	t.Helper()
	c := drv.NewConfig()
	c.Net, c.Addr, c.User, c.Passwd, c.TLSConfig = network, addr, user, password, "skip-verify"
	c.Timeout = 10 * time.Second
	db, err := sql.Open("mysql", c.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, db.PingContext(context.Background())
}

func mysqlErrno(err error) int {
	if me, ok := errors.AsType[*drv.MySQLError](err); ok {
		return int(me.Number)
	}
	return 0
}

// wantSQLRefused requires that MySQL refuses q with one of numbers.
func wantSQLRefused(t *testing.T, db *sql.DB, q string, numbers ...int) {
	t.Helper()
	rows, err := db.Query(q)
	if err == nil {
		rows.Close()
	}
	if !slices.Contains(numbers, mysqlErrno(err)) {
		t.Fatalf("%s = %v, want refused with one of %v", q, err, numbers)
	}
}

// wantCloneRefused runs a remote CLONE of master on recipient, a server
// nothing else uses, with the login: the donor refuses it for want of
// BACKUP_ADMIN.
func wantCloneRefused(t *testing.T, recipient *sql.DB, master *e2eNode, user, password string) {
	t.Helper()
	q := fmt.Sprintf("CLONE INSTANCE FROM '%s'@'%s':%d IDENTIFIED BY '%s' REQUIRE SSL", user, master.host, master.inst.Port, password)
	_, err := recipient.Exec(q)
	if err == nil || !strings.Contains(err.Error(), "BACKUP_ADMIN") {
		t.Fatalf("CLONE with the login of %s = %v, want the donor to refuse it for BACKUP_ADMIN", user, err)
	}
}

// cloneRecipient is a server of its own that can run CLONE of master.
func cloneRecipient(t *testing.T, master *e2eNode) *sql.DB {
	t.Helper()
	db := openInstance(t, testmysql.Start(t, testmysql.Options{BindHostIP: true}))
	execSQL(t, db, "INSTALL PLUGIN clone SONAME 'mysql_clone.so'",
		"SET GLOBAL clone_valid_donor_list = '"+master.addr()+"'")
	return db
}

func TestE2E5cCreateReplicaAccounts(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5CThree(t)
	for name, want := range map[string]string{e.ra.name: "clone", e.rc.name: "dump", e.rb.name: "dump"} {
		if log := jobLogText(t, e.p, e.jobs[name]); !strings.Contains(log, "Metode salinan awal: "+want+".") {
			t.Fatalf("%s was not copied with %s:\n%s", name, want, log)
		}
	}
	ip := testmysql.HostIP(t)
	names := map[string]bool{}
	for _, n := range []*e2eNode{e.ra, e.rb, e.rc} {
		acc := e.account(t, n)
		names[acc.Name] = true
		wantFollows(t, e.master, n, acc.Name)
		wantAccountRow(t, e.master, acc.Name, ip)
	}
	if len(names) != 3 {
		t.Fatalf("account names of three replicas = %v, want three", names)
	}
	execSQL(t, e.master.db, "INSERT INTO a.t VALUES (2, 'sesudah')")
	for _, n := range []*e2eNode{e.ra, e.rb, e.rc} {
		waitRow(t, n.db, "a", 2, "sesudah")
	}
	wantNoCopyAccounts(t, e.nodes)
	password := e.checkPassword(t)
	for _, n := range e.nodes {
		db, err := dialAs(t, "tcp", n.addr(), e5cCheckUser, password)
		if err != nil {
			t.Fatalf("%s on %s: %v", e5cCheckUser, n.name, err)
		}
		if got := sqlStrings(t, db, "SHOW GRANTS"); !slices.Equal(got, []string{"GRANT USAGE ON *.* TO `" + e5cCheckUser + "`@`%`"}) {
			t.Fatalf("grants of %s on %s = %q, want USAGE alone", e5cCheckUser, n.name, got)
		}
	}
}

func TestE2E5cStolenPassword(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5C(t, "master-e2e", "replika-a")
	e.ra = e.nodes[1]
	e.createReplica(t, e.master, e.ra, false, false)
	waitRow(t, e.ra.db, "a", 1, "awal")
	acc := e.account(t, e.ra)

	// What root of the replica's server can read.
	var user, password string
	if err := e.ra.db.QueryRow("SELECT User_name, User_password FROM mysql.slave_master_info").Scan(&user, &password); err != nil {
		t.Fatal(err)
	}
	if user != acc.Name || password == "" {
		t.Fatalf("slave_master_info names %q, want %q with a password", user, acc.Name)
	}

	// From another address the password is worth nothing.
	drv.RegisterDialContext(e5cFrom2, testmysql.DialFrom("127.0.0.2"))
	t.Cleanup(func() { drv.DeregisterDialContext(e5cFrom2) })
	loop := net.JoinHostPort("127.0.0.1", strconv.Itoa(e.master.inst.Port))
	if _, err := dialAs(t, e5cFrom2, loop, user, password); mysqlErrno(err) != 1045 {
		t.Fatalf("the stolen password from 127.0.0.2 = %v, want 1045", err)
	}

	// From the replica's address it logs in, and can read and copy nothing.
	stolen, err := dialAs(t, "tcp", e.master.addr(), user, password)
	if err != nil {
		t.Fatalf("the stolen password from the replica's address: %v", err)
	}
	recipient := cloneRecipient(t, e.master)
	wantSQLRefused(t, stolen, "SELECT * FROM a.t", 1044, 1142)
	wantSQLRefused(t, stolen, "SELECT * FROM mysql.user", 1044, 1142)
	wantCloneRefused(t, recipient, e.master, user, password)

	// The shared check login: no data, no binary log, no CLONE.
	check := e.checkPassword(t)
	for _, n := range []*e2eNode{e.master, e.ra} {
		db, err := dialAs(t, "tcp", n.addr(), e5cCheckUser, check)
		if err != nil {
			t.Fatalf("%s on %s: %v", e5cCheckUser, n.name, err)
		}
		wantSQLRefused(t, db, "SELECT * FROM a.t", 1044, 1142)
		wantSQLRefused(t, db, "SELECT * FROM mysql.user", 1044, 1142)
		wantSQLRefused(t, db, "SHOW BINARY LOGS", 1227)
		wantSQLRefused(t, db, "SHOW BINLOG EVENTS", 1227)
		wantSQLRefused(t, db, "SHOW REPLICAS", 1045, 1227)
	}
	wantCloneRefused(t, recipient, e.master, e5cCheckUser, check)
}

// detach is "Lepas replika" of n over the UI; it returns the page it leads to.
func (e *e2ePromoteTopology) detach(t *testing.T, n *e2eNode) string {
	t.Helper()
	path := "/replicas/" + strconv.FormatInt(n.srv(), 10) + "/detach"
	loc := e.ui.postRedirect(path, url.Values{"confirm_name": {n.name},
		"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", n.srv())}})
	return pageText(e.ui.get(loc))
}

// wantGone requires that the master holds no account called name and that no
// session of it reads the binary log.
func wantGone(t *testing.T, master *e2eNode, name string) {
	t.Helper()
	if hosts := accountHostsOn(t, master.db, name); len(hosts) != 0 {
		t.Fatalf("account %s is still on %s for %q", name, master.name, hosts)
	}
	if ids := sqlStrings(t, master.db, "SELECT ID FROM information_schema.PROCESSLIST WHERE USER = ?", name); len(ids) != 0 {
		t.Fatalf("sessions of %s on %s: %v", name, master.name, ids)
	}
}

func TestE2E5cDetach(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5C(t, "master-e2e", "replika-a", "replika-b")
	e.ra, e.rb = e.nodes[1], e.nodes[2]
	for _, n := range []*e2eNode{e.ra, e.rb} {
		e.createReplica(t, e.master, n, false, false)
		waitRow(t, n.db, "a", 1, "awal")
	}

	// A running replica.
	acc := e.account(t, e.ra)
	wantFollows(t, e.master, e.ra, acc.Name)
	var password string
	if err := e.ra.db.QueryRow("SELECT User_password FROM mysql.slave_master_info").Scan(&password); err != nil {
		t.Fatal(err)
	}
	e.detach(t, e.ra)
	wantGone(t, e.master, acc.Name)
	if _, err := dialAs(t, "tcp", e.master.addr(), acc.Name, password); mysqlErrno(err) != 1045 {
		t.Fatalf("the detached replica's password from its own address = %v, want 1045", err)
	}
	waitVar(t, e.ra.db, "super_read_only", "ON")
	if rs := replicaStatusRow(t, e.ra.db); rs != nil {
		t.Fatalf("detached replica still has a channel: %v", rs["Source_User"])
	}
	if role := readPin(t, e.ra.agent.dir, "role"); role == "replica" {
		t.Fatalf("role pin of the detached replica = %q, want released", role)
	}

	// A replica that is down (MySQL and agent) while the master's agent is
	// away too.
	accB := e.account(t, e.rb)
	e.rb.agent.stop(t)
	killMySQL(t, e.rb.inst)
	e.master.agent.stop(t)
	page := e.detach(t, e.rb)
	wantP547 := fmt.Sprintf("MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. "+
		"Akunnya di master %s juga belum terhapus", e.rb.name, e.master.name)
	if !strings.Contains(page, wantP547) {
		t.Fatalf("page after the detach lacks %q:\n%s", wantP547, page)
	}
	if hosts := accountHostsOn(t, e.master.db, accB.Name); len(hosts) != 1 {
		t.Fatalf("account of %s on the master with its agent away = %q, want still there", e.rb.name, hosts)
	}
	e.master.agent.start(t)
	waitForWithin(t, time.Minute, "the debt of "+accB.Name+" paid", func() bool {
		return len(accountHostsOn(t, e.master.db, accB.Name)) == 0
	})

	restartMySQL(t, e.rb.inst)
	e.rb.agent.start(t)
	waitForWithin(t, 2*time.Minute, "the release of "+e.rb.name+" finished", func() bool {
		takeHealthReports(t, e.p, e.rb.srv(), 1)
		return replicaStatusRow(t, e.rb.db) == nil && readPin(t, e.rb.agent.dir, "role") != "replica"
	})
	waitVar(t, e.rb.db, "super_read_only", "ON")
	waitForWithin(t, e2eWait, "P561 gone from the server page", func() bool {
		return !strings.Contains(pageText(e.ui.get(serverPath(e.rb.srv()))), "pengaturan replikasi di dalamnya belum dihapus")
	})
	wantGone(t, e.master, accB.Name)
}

// noLoginRefusal requires that no replica's error log and neither the panel's
// nor the agents' log tells of a refused replica account.
func noLoginRefusal(t *testing.T, e *e2ePromoteTopology, jobs ...string) {
	t.Helper()
	for _, id := range jobs {
		log := jobLogText(t, e.p, id)
		for _, bad := range []string{"Access denied", "Error 1045", "Error 1130", "menolak dibaca", "menolak akun"} {
			if strings.Contains(log, bad) {
				t.Fatalf("job %s log tells of a refusal (%q):\n%s", id, bad, log)
			}
		}
	}
	for _, n := range e.nodes {
		b, err := os.ReadFile(n.inst.ErrorLog)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "Access denied") && strings.Contains(line, "dbpanel_r") {
				t.Fatalf("error log of %s: %s", n.name, line)
			}
		}
	}
	if strings.Contains(e.logs.String(), "Access denied for user 'dbpanel_r") {
		t.Fatal("the panel or agent log tells of a refused replica account")
	}
}

func TestE2E5cPlannedPromote(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5CThree(t)
	m, ra, rb, rc := e.master, e.ra, e.rb, e.rc
	accA, accB, accC := e.account(t, ra), e.account(t, rb), e.account(t, rc)
	e.waitReplicasSeen(t)
	id, _ := e.startPromote(t, ra, proto.PromotePlanned, nil)
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("planned promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	e.wantQuarantined(t, m)
	e.confirmCutover(t, ra)
	noLoginRefusal(t, e.e2ePromoteTopology, id)

	ip := testmysql.HostIP(t)
	for n, acc := range map[*e2eNode]store.ReplicaAccount{rb: accB, rc: accC} {
		wantFollows(t, ra, n, acc.Name)
		wantAccountRow(t, ra, acc.Name, ip)
		if now := e.account(t, n); now.Name != acc.Name {
			t.Fatalf("account of %s after the promote = %s, want the same %s", n.name, now.Name, acc.Name)
		}
		rep, err := e.p.Store.GetReplicaByServer(n.srv())
		if err != nil || rep.State != store.ReplicaReady || !rep.TLSVerified {
			t.Fatalf("%s after the promote = %+v, %v; want ready and verified", n.name, rep, err)
		}
	}
	execSQL(t, ra.db, "INSERT INTO a.t VALUES (2, 'di-master-baru')")
	waitRow(t, rb.db, "a", 2, "di-master-baru")
	waitRow(t, rc.db, "a", 2, "di-master-baru")
	waitForWithin(t, time.Minute, "the account of the new master gone from it", func() bool {
		return len(accountHostsOn(t, ra.db, accA.Name)) == 0
	})

	e.master = ra // the helpers' master from here on
	e.rebuildOldMaster(t, ra, m, 3, false)
	accM := e.account(t, m)
	if accM.Name == accA.Name || accM.Name == accB.Name || accM.Name == accC.Name {
		t.Fatalf("the rebuilt old master got the account %s of another replica", accM.Name)
	}
	wantFollows(t, ra, m, accM.Name)
	wantAccountRow(t, ra, accM.Name, ip)
}

func TestE2E5cEmergencyPromoteToPartial(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5C(t, "master-e2e", "replika-a", "replika-b", "replika-c")
	m, ra, rb, rc := e.master, e.nodes[1], e.nodes[2], e.nodes[3]
	e.ra, e.rb = ra, rb
	e.onlyDBs = map[string][]string{rb.name: {"a"}}
	for _, n := range []*e2eNode{ra, rc, rb} {
		e.createReplica(t, m, n, false, false)
		waitRow(t, n.db, "a", 1, "awal")
	}
	accA, accC := e.account(t, ra), e.account(t, rc)
	e.waitReplicasSeen(t)

	// The candidate is behind while another replica's account is dropped.
	execSQL(t, rb.db, "STOP REPLICA SQL_THREAD")
	execSQL(t, m.db, "INSERT INTO a.t VALUES (2, 'tertinggal')")
	e.detach(t, rc)
	wantGone(t, m, accC.Name)
	execSQL(t, rb.db, "START REPLICA SQL_THREAD")
	waitRow(t, rb.db, "a", 2, "tertinggal")
	waitRow(t, ra.db, "a", 2, "tertinggal")
	// This stands for a candidate that had the account: its copy of database a
	// alone never brought it, and the drop above did not reach it.
	seedReplicaAccount(t, rb, accC.Name, testmysql.HostIP(t))
	wantAccountRow(t, rb, accC.Name, testmysql.HostIP(t))

	killMySQL(t, m.inst)
	waitForWithin(t, e2eWait, "the master's report of MySQL down", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.Snap.MySQLOK
	})
	for _, n := range []*e2eNode{ra, rb} {
		takeHealthReports(t, e.p, n.srv(), 1)
	}
	id, _ := e.startPromote(t, rb, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}, "confirm_replica_name": {rb.name},
		"accept_partial": {strconv.FormatInt(rb.srv(), 10)}})
	job := waitJob(t, e.p, id, e2ePromoteTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("emergency promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	if v := globalVar(t, rb.db, "super_read_only"); v != "OFF" {
		t.Fatalf("super_read_only on the new master = %s", v)
	}

	// Every replica connects with no operator step.
	wantFollows(t, rb, ra, accA.Name)
	wantAccountRow(t, rb, accA.Name, testmysql.HostIP(t))
	if rep, err := e.p.Store.GetReplicaByServer(ra.srv()); err != nil || rep.State != store.ReplicaReady {
		t.Fatalf("%s after the promote = %+v, %v; want ready", ra.name, rep, err)
	}
	execSQL(t, rb.db, "INSERT INTO a.t VALUES (3, 'di-master-baru')")
	waitRow(t, ra.db, "a", 3, "di-master-baru")
	// The dropped account does not come back.
	waitForWithin(t, time.Minute, "the dropped account gone from the new master", func() bool {
		return len(accountHostsOn(t, rb.db, accC.Name)) == 0
	})
	// The CREATE USER that reached a replica which had the account already
	// (U-11) stopped no applier.
	if rs := replicaStatusRow(t, ra.db); rs["Replica_SQL_Running"] != "Yes" || rs["Last_SQL_Errno"] != "0" {
		t.Fatalf("applier of %s: %q, errno %q: %s", ra.name, rs["Replica_SQL_Running"], rs["Last_SQL_Errno"], rs["Last_SQL_Error"])
	}
}

// moveAccount makes it true that the master refuses n's account because it is
// for another address: the account on the master and the panel's record of it
// are for movedIP, and the session that reads the binary log is cut.
func (e *e2ePromoteTopology) moveAccount(t *testing.T, n *e2eNode) store.ReplicaAccount {
	t.Helper()
	acc := e.account(t, n)
	ip := testmysql.HostIP(t)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.opts.DataDir, dbFile)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE replica_accounts SET host = ?, agent_ip = ? WHERE id = ?", movedIP, movedIP, acc.ID); err != nil {
		t.Fatal(err)
	}
	// The rig's agents connect over loopback, so the panel records no address
	// for them; a real replica's agent connects from the replica's address.
	if _, err := db.Exec("UPDATE servers SET agent_ip = ? WHERE id = ?", ip, n.srv()); err != nil {
		t.Fatal(err)
	}
	execSQL(t, e.master.db, fmt.Sprintf("RENAME USER '%s'@'%s' TO '%s'@'%s'", acc.Name, ip, acc.Name, movedIP))
	for _, id := range sqlStrings(t, e.master.db, "SELECT ID FROM information_schema.PROCESSLIST WHERE USER = ?", acc.Name) {
		execSQL(t, e.master.db, "KILL "+id)
	}
	waitForWithin(t, time.Minute, "1045 on "+n.name, func() bool {
		rs := replicaStatusRow(t, n.db)
		return rs["Last_IO_Errno"] == "1045" && rs["Replica_IO_Running"] != "Yes"
	})
	takeHealthReports(t, e.p, n.srv(), 1)
	return acc
}

func TestE2E5cAddressChange(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5C(t, "master-e2e", "replika-a", "replika-b")
	m, ra, rb := e.master, e.nodes[1], e.nodes[2]
	e.ra, e.rb = ra, rb
	var held atomic.Bool
	rb.agent.stop(t)
	rb.agent.commands = holdAccounts(t, &held)
	rb.agent.start(t)
	for _, n := range []*e2eNode{ra, rb} {
		e.createReplica(t, m, n, false, false)
		waitRow(t, n.db, "a", 1, "awal")
	}
	ctx := context.Background()

	// A backlog in the relay log that is not applied while the repair runs:
	// a READ lock holds the applier back.
	lock, err := ra.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.ExecContext(ctx, "LOCK TABLES a.t READ"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, m.db, "INSERT INTO a.t VALUES (2, 'relay-1')", "INSERT INTO a.t VALUES (3, 'relay-2')")
	var masterGTID string
	if err := m.db.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&masterGTID); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, e2eWait, "the transactions in the relay log", func() bool {
		var ok bool
		return ra.db.QueryRow("SELECT GTID_SUBSET(GTID_SUBTRACT(?, @@GLOBAL.gtid_executed), RECEIVED_TRANSACTION_SET) "+
			"FROM performance_schema.replication_connection_status", masterGTID).Scan(&ok) == nil && ok
	})
	old := e.moveAccount(t, ra)
	before := replicaStatusRow(t, ra.db)["Retrieved_Gtid_Set"]
	if before == "" {
		t.Fatal("nothing in the relay log before the repair")
	}

	path := "/replicas/" + strconv.FormatInt(ra.srv(), 10)
	page := pageText(e.ui.get(path))
	wantP539 := fmt.Sprintf("Replikasi berhenti karena alamat %s berubah dari %s ke %s.", ra.name, movedIP, testmysql.HostIP(t))
	if !strings.Contains(page, wantP539) || !strings.Contains(page, "Ya, perbaiki") {
		t.Fatalf("replica page lacks the banner %q or its button:\n%s", wantP539, page)
	}
	id := e.ui.postJob(path+"/repair-link", nil)
	job := waitJob(t, e.p, id, e2eCreateTimeout, nil)
	if job.Status != store.JobSucceeded {
		t.Fatalf("repair_link ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	var kept bool
	if err := ra.db.QueryRow("SELECT GTID_SUBSET(?, ?)", before, replicaStatusRow(t, ra.db)["Retrieved_Gtid_Set"]).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Fatalf("the relay log was discarded: retrieved %q before, %q after", before,
			replicaStatusRow(t, ra.db)["Retrieved_Gtid_Set"])
	}
	if _, err := lock.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	waitRow(t, ra.db, "a", 2, "relay-1")
	waitRow(t, ra.db, "a", 3, "relay-2")
	now := e.account(t, ra)
	if now.Name == old.Name {
		t.Fatalf("the repair kept the account %s", old.Name)
	}
	wantFollows(t, m, ra, now.Name)
	wantAccountRow(t, m, now.Name, testmysql.HostIP(t))
	if mine := sqlStrings(t, m.db, "SELECT CONCAT(user, '@', host) FROM mysql.user WHERE user LIKE ? ESCAPE '!'",
		fmt.Sprintf("dbpanel!_r%d!_%%", ra.srv())); len(mine) != 1 {
		t.Fatalf("accounts of %s on the master = %q, want one", ra.name, mine)
	}

	// Again, and this time another replica is promoted before the button.
	now = e.moveAccount(t, ra)
	e.waitReplicasSeenOf(t, rb)
	promotePath := fmt.Sprintf("/masters/%d/promote", m.srv())
	screen := pageText(e.ui.get(promotePath))
	const wantP568 = "Master menolak akun replikasi replika ini (error 1045)"
	if !strings.Contains(screen, wantP568) {
		t.Fatalf("promote screen lacks %q:\n%s", wantP568, screen)
	}
	status, body := e.ui.post(promotePath, url.Values{"candidate": {strconv.FormatInt(ra.srv(), 10)},
		"mode": {proto.PromotePlanned}, "backup_ack": {"1"},
		"confirm_token": {e.ui.confirmToken(web.ActPromote, "master", m.srv())}})
	if status == http.StatusSeeOther || !strings.Contains(pageText(body), wantP568) {
		t.Fatalf("promote of the refused replica = %d, want refused with P568:\n%s", status, pageText(body))
	}
	// With the replica reachable the promote repoints it by itself, making
	// the account for its real address. The new master answers that a backup
	// holds account statements back, so this time the button is needed.
	held.Store(true)
	pid, _ := e.startPromote(t, rb, proto.PromotePlanned, nil)
	// "Selesai sebagian": everything but the held replica.
	waitForWithin(t, e2ePromoteTimeout, "the promote to end partially", func() bool {
		job, _, err = e.p.Store.GetJob(pid)
		if err != nil {
			t.Fatal(err)
		}
		return job.Status == store.JobPartial || job.Status == store.JobFailed || job.Status == store.JobSucceeded
	})
	log := jobLogText(t, e.p, pid)
	if job.Status != store.JobPartial {
		t.Fatalf("planned promote ended %s: %s\n%s", job.Status, job.Error, log)
	}
	rep, err := e.p.Store.GetReplicaByServer(ra.srv())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s after the promote: state %s; promote log:\n%s", ra.name, rep.State, log)
	if rep.State != store.ReplicaNeedsRepoint {
		t.Fatalf("%s after the promote = %s, want %s", ra.name, rep.State, store.ReplicaNeedsRepoint)
	}
	held.Store(false)
	if page := e.ui.get(path); !strings.Contains(page, "Arahkan sekarang") {
		t.Fatalf("replica page lacks Arahkan sekarang:\n%s", textOf(page))
	}
	if loc := e.ui.postRedirect(path+"/repoint", nil); loc != path+"?pesan=diarahkan" {
		t.Fatalf("Arahkan sekarang redirected to %q", loc)
	}
	after := e.account(t, ra)
	wantFollows(t, rb, ra, after.Name)
	wantAccountRow(t, rb, after.Name, testmysql.HostIP(t))
	execSQL(t, rb.db, "INSERT INTO a.t VALUES (4, 'di-master-baru')")
	waitRow(t, ra.db, "a", 4, "di-master-baru")
	t.Logf("account of %s: %s before the promote, %s after", ra.name, now.Name, after.Name)
}

// holdAccounts makes an agent answer mysql.ensureReplicaAccount, while held,
// as it does when a backup holds account statements back.
func holdAccounts(t *testing.T, held *atomic.Bool) func(*commands.Registry) {
	return func(reg *commands.Registry) {
		handlers := registryHandlers(reg)
		ensure := handlers["mysql.ensureReplicaAccount"]
		if ensure == nil {
			t.Error("the agent registers no mysql.ensureReplicaAccount")
			return
		}
		handlers["mysql.ensureReplicaAccount"] = func(ctx context.Context, params json.RawMessage) (any, error) {
			if held.Load() {
				return nil, &commands.ParamError{Msg: proto.PhraseAccountBlocked + ", biasanya karena cadangan sedang berjalan"}
			}
			return ensure(ctx, params)
		}
	}
}

// waitReplicasSeenOf waits until the master agent's replicas-seen file lists
// the host of n, which reads the binary log.
func (e *e2ePromoteTopology) waitReplicasSeenOf(t *testing.T, n *e2eNode) {
	t.Helper()
	path := filepath.Join(e.master.agent.dir, "replicas-seen")
	waitForWithin(t, e2eWait, path+" to list "+n.host, func() bool {
		b, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(b), n.host)
	})
}

// retryJobUI is "Ulangi" of the failed job id of the server, with the dialog
// and the token when the job page asks for them.
func (e *e2ePromoteTopology) retryJobUI(t *testing.T, id string, srv int64) store.Job {
	t.Helper()
	var form url.Values
	if page := e.ui.get("/jobs/" + id); strings.Contains(page, `data-confirm-action="job_retry:`+id+`"`) {
		form = e.ui.retryForm(id, srv, false)
	}
	e.ui.postRedirect("/jobs/"+id+"/retry", form)
	return waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
}

// execSession runs stmts on one session of db (the pool keeps no idle one).
func execSession(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range stmts {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// The texts of an account that logs in with a client certificate.
const (
	e5cClientCert  = "Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut."
	e5cClientWords = "REQUIRE X509"
)

func TestE2E5cCertFailureFailsJob(t *testing.T) {
	skipWithoutE2E(t)
	e := newE2ERig(t, nil, e5cDatabases(t), "master-e2e", "replika-a")
	m, ra := e.nodes[0], e.nodes[1]
	e.master, e.ra = m, ra
	execSQL(t, m.db, "CREATE USER 'aplikasi'@'%' IDENTIFIED BY 'Rahasia-123' "+e5cClientWords)

	// Siapkan master.
	id := e.ui.prepareMaster(m.srv())
	job := waitJob(t, e.p, id, e2ePrepareTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	log := jobLogText(t, e.p, id)
	if job.Status != store.JobFailed {
		t.Fatalf("prepare_master ended %s, want failed:\n%s", job.Status, log)
	}
	t.Logf("Siapkan master failed with: %s", job.Error)
	if !strings.Contains(job.Error, e5cClientCert) || !strings.Contains(job.Error, "aplikasi@%") {
		t.Fatalf("prepare_master error lacks P532 or the account:\n%s\n%s", job.Error, log)
	}
	if got := accountHostsOn(t, m.db, e5cCheckUser); len(got) != 0 {
		t.Fatalf("%s on the master after the failed Siapkan master: %q", e5cCheckUser, got)
	}
	for _, n := range e.nodes {
		if rs := replicaStatusRow(t, n.db); rs != nil {
			t.Fatalf("%s has a replication channel", n.name)
		}
	}
	execSQL(t, m.db, "ALTER USER 'aplikasi'@'%' REQUIRE SSL")
	if job = e.retryJobUI(t, id, m.srv()); job.Status != store.JobSucceeded {
		t.Fatalf("Ulangi of Siapkan master ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	if got := accountHostsOn(t, m.db, e5cCheckUser); len(got) != 1 {
		t.Fatalf("%s on the master after Ulangi: %q", e5cCheckUser, got)
	}
	takeHealthReports(t, e.p, m.srv(), 1)

	// Buat replika. The account is the target's own, on a database copy that
	// leaves the target's accounts alone.
	execSession(t, ra.db, "SET SESSION sql_log_bin = 0", "CREATE USER 'aplikasi_r'@'%' IDENTIFIED BY 'Rahasia-123' "+e5cClientWords)
	e.onlyDBs = map[string][]string{ra.name: {"a"}}
	_, vals := e.replicaForm(t, m, ra, false)
	id = e.ui.postJob(fmt.Sprintf("/masters/%d/replicas", m.srv()), vals)
	job = waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	log = jobLogText(t, e.p, id)
	if job.Status != store.JobFailed {
		t.Fatalf("create_replica ended %s, want failed:\n%s", job.Status, log)
	}
	t.Logf("Buat replika failed with: %s", job.Error)
	wantP531 := fmt.Sprintf("Sertifikat MySQL tidak bisa dipasang di replika %s. Replikasi belum disambungkan.", ra.name)
	if !strings.Contains(job.Error, wantP531) || !strings.Contains(job.Error, e5cClientCert) {
		t.Fatalf("create_replica error lacks P531 and P532:\n%s\n%s", job.Error, log)
	}
	if rs := replicaStatusRow(t, ra.db); rs != nil {
		t.Fatalf("the replica has a channel after the failed certificate: %v", rs["Source_User"])
	}
	execSession(t, ra.db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "SET SESSION sql_log_bin = 0",
		"ALTER USER 'aplikasi_r'@'%' REQUIRE SSL", "SET GLOBAL super_read_only = ON")
	if job = e.retryJobUI(t, id, ra.srv()); job.Status != store.JobSucceeded {
		t.Fatalf("Ulangi of Buat replika ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	wantFollows(t, m, ra, e.account(t, ra).Name)
	waitRow(t, ra.db, "a", 1, "awal")
}

func TestE2E5cTightenGone(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2ETopology(t)
	page := e.ui.get(fmt.Sprintf("/masters/%d", e.masterSrv))
	for _, gone := range []string{"tighten", "Wajibkan pemeriksaan"} {
		if strings.Contains(page, gone) {
			t.Fatalf("master page still holds %q:\n%s", gone, textOf(page))
		}
	}
	path := fmt.Sprintf("/masters/%d/tighten-tls", e.masterSrv)
	if status, body := e.ui.post(path, url.Values{}); status != http.StatusNotFound {
		t.Fatalf("POST %s = %d, want 404:\n%s", path, status, body)
	}
	if rep, err := e.p.Store.GetReplicaByServer(e.replicaSrv); err != nil || !rep.TLSVerified {
		t.Fatalf("replica of a new topology = %+v, %v; want verified", rep, err)
	}
	wantVerifiedReplication(t, e.replicaDB)
}

func TestE2E5cOldAgent(t *testing.T) {
	skipWithoutE2E(t)
	e := startE5C(t, "master-e2e", "replika-a")
	m, ra := e.master, e.nodes[1]
	e.ra = ra
	ra.agent.stop(t)
	ra.agent.omit = []string{"mysql.ensureReplicaAccount", "mysql.dropReplicaAccount", "mysql.replicaAccounts",
		"mysql.testSourceLogin", "mysql.setReplicationAccount"}
	ra.agent.start(t)
	execSQL(t, ra.db, "CREATE DATABASE a", "CREATE TABLE a.lama (id INT PRIMARY KEY)", "INSERT INTO a.lama VALUES (7)")

	_, vals := e.replicaForm(t, m, ra, false)
	id := e.ui.postJob(fmt.Sprintf("/masters/%d/replicas", m.srv()), vals)
	job := waitJob(t, e.p, id, e2eCreateTimeout, func(j store.Job) bool {
		e.ui.approveJob(j)
		return true
	})
	log := jobLogText(t, e.p, id)
	if job.Status != store.JobFailed {
		t.Fatalf("create_replica ended %s, want failed:\n%s", job.Status, log)
	}
	want := fmt.Sprintf("Agent di %s versi lama dan belum mengenal akun per replika. Belum ada data yang diubah.", ra.name)
	if !strings.Contains(job.Error, want) {
		t.Fatalf("create_replica error lacks P556:\n%s\n%s", job.Error, log)
	}
	_, steps, err := e.p.Store.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if name := steps[job.CurrentStep].Name; name != "Buat akun replikasi" {
		t.Fatalf("create_replica failed at %q, want Buat akun replikasi:\n%s", name, log)
	}
	if got := sqlStrings(t, ra.db, "SELECT id FROM a.lama"); !slices.Equal(got, []string{"7"}) {
		t.Fatalf("the target's data = %q, want [7]", got)
	}
	if rs := replicaStatusRow(t, ra.db); rs != nil {
		t.Fatal("the target has a replication channel")
	}
	if got := sqlStrings(t, m.db, `SELECT user FROM mysql.user WHERE user LIKE 'dbpanel!_r%' ESCAPE '!'`); len(got) != 0 {
		t.Fatalf("replica accounts on the master: %q", got)
	}
}
