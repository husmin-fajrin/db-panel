package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	// replPassword and dumpPassword hold every character the SQL literal
	// and the option-file value must escape.
	replPassword = `Repl'pw\"#; x`
	dumpPassword = `Dump"pw\'#;  x `
)

// cloneArgs loads the clone plugin at startup.
var cloneArgs = []string{"plugin-load-add=mysql_clone.so"}

// jobEvents collects the events of the jobs a test runs.
type jobEvents struct {
	mu       sync.Mutex
	progress []proto.JobProgress
	logs     []string
	errs     []string // the messages logged at level error
	done     chan proto.JobDone
}

func (e *jobEvents) Emit(ev proto.Event) error {
	switch ev.Type {
	case proto.EventJobProgress:
		var p proto.JobProgress
		_ = json.Unmarshal(ev.Payload, &p)
		e.mu.Lock()
		e.progress = append(e.progress, p)
		e.mu.Unlock()
	case proto.EventJobLog:
		var l proto.JobLog
		_ = json.Unmarshal(ev.Payload, &l)
		e.mu.Lock()
		e.logs = append(e.logs, l.Message)
		if l.Level == "error" {
			e.errs = append(e.errs, l.Message)
		}
		e.mu.Unlock()
	case proto.EventJobDone:
		var d proto.JobDone
		_ = json.Unmarshal(ev.Payload, &d)
		e.done <- d
	}
	return nil
}

func (e *jobEvents) progressCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.progress)
}

// snapshotRig runs snapshot jobs through a registry with a job runner.
type snapshotRig struct {
	reg    *commands.Registry
	runner *jobs.Runner
	events *jobEvents
	host   mysql.Host
}

// rootRig is a rig over inst whose stored admin account is the harness's
// root (no password, over the socket).
func rootRig(inst *testmysql.Instance) *snapshotRig {
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	return newSnapshotRig(inst.HostWith(creds), creds)
}

func newSnapshotRig(h mysql.Host, creds mysql.CredentialStore) *snapshotRig {
	ev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reg := commands.NewRegistry()
	(&mysql.Driver{Host: h, Creds: creds, Jobs: runner}).Register(reg)
	return &snapshotRig{reg: reg, runner: runner, events: ev, host: h}
}

// start dispatches cmd and returns the started job's id.
func (r *snapshotRig) start(t *testing.T, cmd string, p proto.SnapshotParams) string {
	t.Helper()
	resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, verified(t, r.host, p))})
	started := decode[proto.StartedJob](t, resp)
	if started.JobID == "" {
		t.Fatalf("%s: no job id", cmd)
	}
	return started.JobID
}

func (r *snapshotRig) wait(t *testing.T) proto.JobDone {
	t.Helper()
	select {
	case d := <-r.events.done:
		return d
	case <-time.After(5 * time.Minute):
		t.Fatal("job did not finish")
	}
	return proto.JobDone{}
}

// run starts cmd and waits for it.
func (r *snapshotRig) run(t *testing.T, cmd string, p proto.SnapshotParams) proto.JobDone {
	t.Helper()
	r.start(t, cmd, p)
	return r.wait(t)
}

func snapshotResult(t *testing.T, d proto.JobDone) proto.SnapshotResult {
	t.Helper()
	if !d.OK {
		t.Fatalf("job failed: %s", d.Error)
	}
	var res proto.SnapshotResult
	if err := json.Unmarshal(d.Result, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func gtidExecuted(t *testing.T, db *sql.DB) string {
	t.Helper()
	var g string
	if err := db.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&g); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(g, "\n", "")
}

func databases(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT schema_name FROM information_schema.schemata
		WHERE schema_name NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema') ORDER BY schema_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func count(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// fillMaster creates databases a and b on the master: a with a table, a
// view, a routine, a trigger and an event; b with one table.
func fillMaster(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db,
		"CREATE DATABASE a",
		"CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(20))",
		"INSERT INTO a.t VALUES (1, 'satu'), (2, 'dua'), (3, 'tiga')",
		"CREATE TABLE a.audit (n INT)",
		"CREATE VIEW a.v AS SELECT id FROM a.t",
		"CREATE FUNCTION a.f() RETURNS INT DETERMINISTIC RETURN 42",
		"CREATE TRIGGER a.tr AFTER INSERT ON a.t FOR EACH ROW INSERT INTO a.audit VALUES (NEW.id)",
		"CREATE EVENT a.e ON SCHEDULE EVERY 1 DAY DISABLE DO DELETE FROM a.audit",
		"CREATE DATABASE b",
		"CREATE TABLE b.t (id INT PRIMARY KEY)",
		"INSERT INTO b.t VALUES (7)",
	)
}

// dumpUser creates the account the dump reads the master with.
func dumpUser(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db,
		"CREATE USER dumper@'%' IDENTIFIED BY "+sqlLiteral(dumpPassword),
		"GRANT SELECT, RELOAD, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT, PROCESS, REPLICATION CLIENT ON *.* TO dumper@'%'",
	)
}

// replUser creates the replication (and clone donor) account on the master.
func replUser(t *testing.T, master *testmysql.Instance) {
	t.Helper()
	if err := testmysql.CreateReplUser(context.Background(), master.Host(),
		testmysql.ReplUserParams{User: "dbpanel_cek", Password: replPassword}); err != nil {
		t.Fatal(err)
	}
}

func sqlLiteral(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
}

// dumpParams are a dump's parameters. Named databases carry the password of
// the check login, as the panel sends it for a first copy; the panel sends
// none when adding a database, and the agent does not use it then.
func dumpParams(master *testmysql.Instance, dbs ...string) proto.SnapshotParams {
	p := proto.SnapshotParams{Host: "127.0.0.1", Port: master.Port, User: "dumper", Password: dumpPassword,
		Databases: dbs, EstimateBytes: 1 << 20}
	if len(dbs) > 0 {
		p.CheckPassword = replPassword
	}
	return p
}

func cloneParams(master *testmysql.Instance) proto.SnapshotParams {
	return proto.SnapshotParams{Host: "127.0.0.1", Port: master.Port, User: "dbpanel_cek", Password: replPassword,
		EstimateBytes: 100 << 20}
}

func TestCloneFromReplicatesData(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	replUser(t, master)
	want := gtidExecuted(t, mdb)

	rig := rootRig(replica)
	p := cloneParams(master)
	p.EstimateBytes = 0 // Bytes must come from clone_progress
	res := snapshotResult(t, rig.run(t, "mysql.cloneFrom", p))
	if res.Method != "clone" || res.Bytes == 0 || res.TookMs <= 0 {
		t.Errorf("result = %+v", res)
	}
	if res.GTIDExecuted != want {
		t.Errorf("GTIDExecuted = %q, want the master's %q", res.GTIDExecuted, want)
	}
	if rig.events.progressCount() == 0 {
		t.Error("no progress reported")
	}

	rdb := rootDB(t, replica)
	if got := gtidExecuted(t, rdb); got != want {
		t.Errorf("replica gtid_executed = %q, want %q", got, want)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d, want 3", n)
	}
	if got := databases(t, rdb); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("replica databases = %q", got)
	}
	var state string
	var errNo int
	if err := rdb.QueryRow("SELECT STATE, ERROR_NO FROM performance_schema.clone_status").Scan(&state, &errNo); err != nil || state != "Completed" || errNo != 0 {
		t.Errorf("clone_status = %s, %d, %v", state, errNo, err)
	}
	if active, _ := replica.Service().IsActive(context.Background()); !active {
		t.Error("replica is not running after the clone")
	}
}

// TestCloneVerifiesDonorCert: with VerifyIdentity, CLONE checks the
// donor's certificate against clone_ssl_ca. MySQL 8.0's CLONE connects with
// at most SSL_MODE_VERIFY_CA, so the chain is checked but not the name.
func TestCloneVerifiesDonorCert(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	autoMaster := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	m := testMySQLCA(t)
	installCert(t, master, m)
	replUser(t, master)
	replUser(t, autoMaster)
	fillMaster(t, rootDB(t, master))
	trust := decode[proto.TLSTrustResult](t, dispatch(t, replica.Host(), "mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(m.CAPEM())}))
	rig := rootRig(replica)

	p := cloneParams(autoMaster)
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	d := rig.run(t, "mysql.cloneFrom", p)
	if d.OK || !strings.Contains(d.Error, "CLONE gagal") || !strings.Contains(d.Error, "certificate verify failed") {
		t.Errorf("clone from a donor with MySQL's own certificate = %+v", d)
	}

	p = cloneParams(master)
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	snapshotResult(t, rig.run(t, "mysql.cloneFrom", p))
	if n := count(t, rootDB(t, replica), "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d", n)
	}
	// CLONE leaves the recipient's dbpanel-tls alone: replication still
	// finds the CA file afterwards.
	if !exists(trust.CAPath) {
		t.Error("CLONE removed the recipient's mysql-ca.crt")
	}
}

func TestCloneFailsWithWrongPassword(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replUser(t, master)
	rdb := rootDB(t, replica)
	execAll(t, rdb, "CREATE DATABASE keepme")

	rig := rootRig(replica)
	p := cloneParams(master)
	p.Password = "wrong'pass\\word"
	d := rig.run(t, "mysql.cloneFrom", p)
	if d.OK || !strings.Contains(d.Error, "CLONE gagal") || !strings.Contains(d.Error, "1045") {
		t.Errorf("clone with a wrong password = %+v", d)
	}
	if strings.Contains(d.Error, "wrong") || strings.Contains(d.Error, replPassword) {
		t.Errorf("error leaks a password: %s", d.Error)
	}

	// Nothing listens on the donor port.
	p = cloneParams(master)
	p.Port = closedPort(t)
	d = rig.run(t, "mysql.cloneFrom", p)
	if d.OK || !strings.Contains(d.Error, "CLONE gagal") {
		t.Errorf("clone from an unreachable donor = %+v", d)
	}

	// The failed attempts left the replica as it was.
	if got := databases(t, rdb); !reflect.DeepEqual(got, []string{"keepme"}) {
		t.Errorf("replica databases after failed clones = %q", got)
	}
}

// TestCloneIntoLockedReplicaWithData clones into a recipient that holds a
// user schema under SET PERSIST super_read_only=ON, as a resync does: CLONE
// drops the schema first, which the lock refuses unless it is lifted. A
// failed attempt leaves the lock on; a completed one ends with it on.
func TestCloneIntoLockedReplicaWithData(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	replUser(t, master)
	want := gtidExecuted(t, mdb)
	rdb := rootDB(t, replica)
	execAll(t, rdb, "CREATE DATABASE a", "CREATE TABLE a.old (i INT)",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	locked := func(when string) {
		t.Helper()
		var ro, sro bool
		if err := rootDB(t, replica).QueryRow("SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		if !ro || !sro {
			t.Errorf("%s: read_only=%v super_read_only=%v, want both ON", when, ro, sro)
		}
	}

	rig := rootRig(replica)
	p := cloneParams(master)
	p.Port = closedPort(t)
	d := rig.run(t, "mysql.cloneFrom", p)
	if d.OK || !strings.Contains(d.Error, "CLONE gagal") || !strings.Contains(d.Error, "Paksa dump") {
		t.Errorf("clone from an unreachable donor = %+v", d)
	}
	locked("after a failed clone")

	res := snapshotResult(t, rig.run(t, "mysql.cloneFrom", cloneParams(master)))
	if res.GTIDExecuted != want {
		t.Errorf("GTIDExecuted = %q, want the master's %q", res.GTIDExecuted, want)
	}
	rdb = rootDB(t, replica)
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d, want 3", n)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'a' AND table_name = 'old'"); n != 0 {
		t.Errorf("the recipient's old table survived the clone")
	}
	locked("after the clone")
}

// TestCloneCancel cancels a clone, slowed down, while it copies files.
func TestCloneCancel(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replUser(t, master)
	// 64 MB that does not compress, so the copy outlasts the cancel: with
	// clone_max_data_bandwidth = 1 (checked by MySQL about once a second)
	// the redo copy after FILE COPY takes a second or more.
	conn, err := rootDB(t, master).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"SET SESSION cte_max_recursion_depth = 100000",
		"CREATE DATABASE big",
		"CREATE TABLE big.t (b BLOB)",
		"INSERT INTO big.t WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 65536) SELECT RANDOM_BYTES(1024) FROM n",
	} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	conn.Close()
	rdb := rootDB(t, replica)
	execAll(t, rdb, "SET GLOBAL clone_max_data_bandwidth = 1")

	rig := rootRig(replica)
	id := rig.start(t, "mysql.cloneFrom", cloneParams(master))
	// The throttle lets the first burst through, so FILE COPY may last
	// only about 80 ms (measured 8.0.46): it is polled every 10 ms. The
	// wait ends early when the job has ended; the failure says why it ran
	// out: the job's state and error, and the last poll error.
	deadline := time.Now().Add(time.Minute)
	var pollErr error
	for {
		var n int
		if err := rdb.QueryRow("SELECT COUNT(*) FROM performance_schema.clone_progress WHERE STAGE = 'FILE COPY' AND STATE = 'In Progress'").Scan(&n); err != nil {
			pollErr = err
		}
		if n > 0 {
			break
		}
		st, _ := rig.runner.Status(id)
		if ended := st.FinishedAt != nil; ended || time.Now().After(deadline) {
			t.Fatalf("the clone never reached FILE COPY (job ended: %v, state %q, error %q; last poll error: %v)",
				ended, st.State, st.Error, pollErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !rig.runner.Cancel(id) {
		t.Fatal("Cancel found no running job")
	}
	d := rig.wait(t)
	if d.OK {
		t.Fatalf("canceled clone succeeded: %+v", d)
	}
	st, _ := rig.runner.Status(id)
	if st.State != "canceled" {
		t.Errorf("job state = %s (%s), want canceled", st.State, st.Error)
	}
	// The clone statement was killed, not left running.
	if n := count(t, rdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE INFO LIKE 'CLONE INSTANCE%'"); n != 0 {
		t.Errorf("%d CLONE statements still running", n)
	}
	var state string
	if err := rdb.QueryRow("SELECT STATE FROM performance_schema.clone_status").Scan(&state); err != nil || state == "Completed" {
		t.Errorf("clone_status = %s, %v", state, err)
	}
}

// TestDumpSelectedDatabasesOnly dumps a and toko-online (a hyphenated
// name, as found on real masters) and nothing else. The filter pattern for
// a hyphenated name is covered by TestWildDoTablePatterns; following it
// here would push this package past go test's 10-minute default.
func TestDumpSelectedDatabasesOnly(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	execAll(t, mdb, "CREATE DATABASE `toko-online`", "CREATE TABLE `toko-online`.t (id INT PRIMARY KEY)",
		"INSERT INTO `toko-online`.t VALUES (1), (2)")
	dumpUser(t, mdb)

	// A replica set up by hand already has transactions of its own, and a
	// configured replica is read-only.
	rdb := rootDB(t, replica)
	execAll(t, rdb, "CREATE USER someone@localhost", "SET GLOBAL super_read_only = ON")

	rig := rootRig(replica)
	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master, "a", "toko-online")))
	// The master's gtid_executed at the dump: 8.0's mysqldump adds its own
	// FLUSH TABLES to it, 9.7's adds nothing.
	want := gtidExecuted(t, mdb)
	if res.Method != "dump" || res.Bytes == 0 || res.TookMs <= 0 {
		t.Errorf("result = %+v", res)
	}
	if res.GTIDExecuted != want {
		t.Errorf("GTIDExecuted = %q, want the master's %q", res.GTIDExecuted, want)
	}
	if got := gtidExecuted(t, rdb); got != want {
		t.Errorf("replica gtid_executed = %q, want the master's %q", got, want)
	}
	if got := databases(t, rdb); !reflect.DeepEqual(got, []string{"a", "toko-online"}) {
		t.Errorf("replica databases = %q, want only a and toko-online", got)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d", n)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM `toko-online`.t"); n != 2 {
		t.Errorf("toko-online.t rows = %d", n)
	}
	for q, want := range map[string]int{
		"SELECT COUNT(*) FROM information_schema.views WHERE table_schema = 'a'":      1,
		"SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = 'a'": 1,
		"SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'a'": 1,
		"SELECT COUNT(*) FROM information_schema.events WHERE event_schema = 'a'":     1,
	} {
		if n := count(t, rdb, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
	if v := variable(t, rdb, "super_read_only"); v != "ON" {
		t.Errorf("super_read_only after the dump = %s, want ON again", v)
	}
	if rig.events.progressCount() == 0 {
		t.Error("no progress reported")
	}
}

func TestDumpAllDatabases(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)

	rig := rootRig(replica)
	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master)))
	want := gtidExecuted(t, mdb) // the master is idle: its set at the dump
	if res.GTIDExecuted != want {
		t.Errorf("GTIDExecuted = %q, want %q", res.GTIDExecuted, want)
	}
	rdb := rootDB(t, replica)
	if got := databases(t, rdb); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("replica databases = %q", got)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM b.t"); n != 1 {
		t.Errorf("b.t rows = %d", n)
	}
	if got := gtidExecuted(t, rdb); got != want {
		t.Errorf("replica gtid_executed = %q, want %q", got, want)
	}
}

// TestDumpFromRefusesDropExisting (spec 5.6): mysql.dumpFrom no longer
// drops databases; the panel drops them with mysql.dropDatabases. The
// parameter is refused before anything on the server changes.
func TestDumpFromRefusesDropExisting(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	rdb := rootDB(t, replica)
	execAll(t, rdb,
		"CREATE DATABASE a",
		"CREATE TABLE a.stale (x INT)",
	)

	rig := rootRig(replica)
	p := dumpParams(master, "a")
	p.DropExisting = true
	r := rig.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.dumpFrom", Params: mustJSON(t, verified(t, rig.host, p))})
	const want = "drop_existing tidak didukung; panel memakai mysql.dropDatabases"
	if r.OK || r.Error == nil || r.Error.Code != proto.CodeBadParams || r.Error.Message != want {
		t.Fatalf("dumpFrom with drop_existing = %+v, want bad_params %q", r.Error, want)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'a' AND table_name = 'stale'"); n != 1 {
		t.Error("a.stale was dropped by a refused dump")
	}
}

func TestSnapshotRefusesWhileReplicaRunning(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	replUser(t, master)
	rdb := rootDB(t, replica)
	execAll(t, rdb,
		fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '127.0.0.1', SOURCE_PORT = %d, SOURCE_USER = 'dbpanel_cek', "+
			"SOURCE_PASSWORD = %s, SOURCE_AUTO_POSITION = 1, GET_SOURCE_PUBLIC_KEY = 1", master.Port, sqlLiteral(replPassword)),
		"START REPLICA",
	)

	rig := rootRig(replica)
	for cmd, p := range map[string]proto.SnapshotParams{
		"mysql.cloneFrom": cloneParams(master),
		"mysql.dumpFrom":  dumpParams(master, "a"),
	} {
		if d := rig.run(t, cmd, p); d.OK || !strings.Contains(d.Error, "replikasi masih berjalan; hentikan dulu") {
			t.Errorf("%s while replicating = %+v", cmd, d)
		}
	}

	// A configured but stopped replica that already holds data takes a
	// further database without losing its GTID history.
	deadline := time.Now().Add(time.Minute)
	for gtidExecuted(t, rdb) != gtidExecuted(t, mdb) {
		if time.Now().After(deadline) {
			t.Fatal("the replica did not catch up")
		}
		time.Sleep(200 * time.Millisecond)
	}
	execAll(t, rdb, "STOP REPLICA")
	execAll(t, mdb, "CREATE DATABASE c", "CREATE TABLE c.t (id INT PRIMARY KEY)", "INSERT INTO c.t VALUES (1), (2)")
	before := gtidExecuted(t, rdb)
	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master, "c")))
	// The result is the master's set at the dump (from the commented
	// header); the replica keeps its own history.
	if want := gtidExecuted(t, mdb); res.GTIDExecuted != want {
		t.Errorf("GTIDExecuted = %q, want the master's %q", res.GTIDExecuted, want)
	}
	if got := gtidExecuted(t, rdb); got != before {
		t.Errorf("replica gtid_executed = %q, want it kept as %q", got, before)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM c.t"); n != 2 {
		t.Errorf("c.t rows = %d", n)
	}
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d after adding c", n)
	}
}

// TestDumpDefinerErrorExplained loads, as an admin account without
// SET_USER_ID, a view whose DEFINER does not exist on the replica.
func TestDumpDefinerErrorExplained(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	dumpUser(t, mdb)
	execAll(t, mdb,
		"CREATE DATABASE a",
		"CREATE TABLE a.t (id INT)",
		"CREATE DEFINER = ghost@'%' VIEW a.v AS SELECT id FROM a.t",
	)

	rdb := rootDB(t, replica)
	var privs []string
	for _, g := range mysql.RequiredReplicaGrants() {
		if g != "GRANT OPTION" {
			privs = append(privs, g)
		}
	}
	const adminPassword = `adm"in\pw`
	execAll(t, rdb,
		"CREATE USER admin@localhost IDENTIFIED BY "+sqlLiteral(adminPassword),
		"GRANT "+strings.Join(privs, ", ")+" ON *.* TO admin@localhost WITH GRANT OPTION",
	)
	creds := &memCreds{p: proto.ConnectParams{User: "admin", Password: adminPassword}}
	rig := newSnapshotRig(replica.HostWith(creds), creds)
	d := rig.run(t, "mysql.dumpFrom", dumpParams(master, "a"))
	if d.OK || !strings.Contains(d.Error, "DEFINER") || !strings.Contains(d.Error, "SET_ANY_DEFINER") {
		t.Errorf("dump with a foreign DEFINER = %+v", d)
	}
	if strings.Contains(d.Error, adminPassword) || strings.Contains(d.Error, dumpPassword) {
		t.Errorf("error leaks a password: %s", d.Error)
	}
}

func TestSnapshotRejectsBadParams(t *testing.T) {
	reg := commands.NewRegistry()
	(&mysql.Driver{}).Register(reg) // no host: only validation can answer
	ok := proto.SnapshotParams{Host: "10.0.0.5", Port: 3306, User: "repl", Password: "x",
		SSL: true, VerifyIdentity: true, SSLCA: "/etc/dbpanel/test-ca.pem"}
	with := func(f func(p *proto.SnapshotParams)) proto.SnapshotParams { p := ok; f(&p); return p }
	cases := map[string][]proto.SnapshotParams{
		"mysql.cloneFrom": {
			with(func(p *proto.SnapshotParams) { p.Host = "" }),
			with(func(p *proto.SnapshotParams) { p.Host = "h' OR '1" }),
			with(func(p *proto.SnapshotParams) { p.Host = "::1" }), // CLONE takes no IPv6 address
			with(func(p *proto.SnapshotParams) { p.Port = 0 }),
			with(func(p *proto.SnapshotParams) { p.Port = 65536 }),
			with(func(p *proto.SnapshotParams) { p.User = "repl'@'%" }),
			with(func(p *proto.SnapshotParams) { p.Password = "" }),
			with(func(p *proto.SnapshotParams) { p.Password = "a\nb" }),
			with(func(p *proto.SnapshotParams) { p.Databases = []string{"a"} }),
			with(func(p *proto.SnapshotParams) { p.SSLCA = "" }),             // no CA
			with(func(p *proto.SnapshotParams) { p.VerifyIdentity = false }), // not verified,
		},
		"mysql.dumpFrom": {
			with(func(p *proto.SnapshotParams) { p.Host = "a b" }),
			with(func(p *proto.SnapshotParams) { p.Port = -1 }),
			with(func(p *proto.SnapshotParams) { p.Password = "tab\there" }),
			with(func(p *proto.SnapshotParams) { p.Databases = []string{"a`; DROP"} }),
			with(func(p *proto.SnapshotParams) { p.Databases = []string{"--all-databases"} }),
			with(func(p *proto.SnapshotParams) { p.Databases = []string{"mysql"} }),
			with(func(p *proto.SnapshotParams) { p.Databases = []string{"a", "a"} }),
			with(func(p *proto.SnapshotParams) { p.SSLCA = "" }),             // no CA
			with(func(p *proto.SnapshotParams) { p.VerifyIdentity = false }), // not verified,
			with(func(p *proto.SnapshotParams) { p.SSL, p.VerifyIdentity, p.SSLCA = true, true, "ca.crt" }),
			with(func(p *proto.SnapshotParams) { p.SSL, p.VerifyIdentity, p.SSLCA = true, true, "/tmp/a\"b.crt" }),
			with(func(p *proto.SnapshotParams) { p.SSL, p.SSLCA = false, "/tmp/ca.crt" }),
		},
	}
	for cmd, ps := range cases {
		for _, p := range ps {
			r := reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, p)})
			if r.OK || r.Error.Code != proto.CodeBadParams {
				t.Errorf("%s %+v: response = %+v, want bad_params", cmd, p, r)
			}
		}
	}
	// Valid parameters get past validation to the missing host.
	for _, cmd := range []string{"mysql.cloneFrom", "mysql.dumpFrom"} {
		p := ok
		if cmd == "mysql.dumpFrom" {
			p.Host, p.Databases = "fe80::1", []string{"a", "b_2"}
		}
		r := reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, p)})
		if r.OK || r.Error.Code == proto.CodeBadParams {
			t.Errorf("%s with valid params = %+v, want the missing-host error", cmd, r)
		}
	}
}

func TestDumpArgs(t *testing.T) {
	args := func(gtid string, selection ...string) []string {
		return append([]string{"--defaults-file=/tmp/src.cnf", "--single-transaction", "--set-gtid-purged=" + gtid,
			"--triggers", "--routines", "--events", "--skip-lock-tables", "--column-statistics=0", "--no-tablespaces"}, selection...)
	}
	got := mysql.DumpArgs("/tmp/src.cnf", nil, "ON")
	want := args("ON", "--all-databases")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("all databases:\n got %q\nwant %q", got, want)
	}
	got = mysql.DumpArgs("/tmp/src.cnf", []string{"a", "b"}, "COMMENTED")
	want = args("COMMENTED", "--databases", "a", "b")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("selected databases:\n got %q\nwant %q", got, want)
	}
	// The trial run: the same arguments, schema only, no GTID set and so no
	// FLUSH TABLES WITH READ LOCK on the master.
	for _, dbs := range [][]string{nil, {"a", "b"}} {
		want := mysql.DumpArgs("/tmp/src.cnf", dbs, "OFF")
		want = append([]string{want[0], "--no-data"}, want[1:]...)
		got := mysql.ProbeArgs("/tmp/src.cnf", dbs)
		if !reflect.DeepEqual(got, want) || !slices.Contains(got, "--set-gtid-purged=OFF") || got[1] != "--no-data" {
			t.Errorf("ProbeArgs(%q):\n got %q\nwant %q", dbs, got, want)
		}
	}
	if got := mysql.LoadArgs("/tmp/local.cnf"); !reflect.DeepEqual(got, []string{"--defaults-file=/tmp/local.cnf", "--binary-mode", "--init-command=SET sql_log_bin=0"}) {
		t.Errorf("LoadArgs = %q", got)
	}
}

// TestDumpVerifyIdentityArgs: a verified dump checks the master's
// certificate against the CA file and the master's name, on the command
// line and in the option file both runs read.
func TestDumpVerifyIdentityArgs(t *testing.T) {
	p := proto.SnapshotParams{Host: "db1.example", Port: 3306, User: "dumper", Password: "x", Databases: []string{"a"},
		SSL: true, SSLCA: "/var/lib/mysql/dbpanel-tls/mysql-ca.crt", VerifyIdentity: true}
	tlsArgs := []string{"--ssl-mode=VERIFY_IDENTITY", "--ssl-ca=/var/lib/mysql/dbpanel-tls/mysql-ca.crt"}
	plain := mysql.DumpArgs("/tmp/src.cnf", p.Databases, "ON")
	want := append(append([]string{plain[0]}, tlsArgs...), plain[1:]...)
	if got := mysql.SourceDumpArgs("/tmp/src.cnf", p, "ON"); !reflect.DeepEqual(got, want) {
		t.Errorf("verified dump:\n got %q\nwant %q", got, want)
	}
	probe := mysql.ProbeArgs("/tmp/src.cnf", p.Databases)
	want = append(append([]string{probe[0], probe[1]}, tlsArgs...), probe[2:]...)
	if got := mysql.SourceProbeArgs("/tmp/src.cnf", p); !reflect.DeepEqual(got, want) {
		t.Errorf("verified trial run:\n got %q\nwant %q", got, want)
	}
	if got, want := mysql.SourceTLSOptions(p), "ssl-mode=VERIFY_IDENTITY\nssl-ca=\"/var/lib/mysql/dbpanel-tls/mysql-ca.crt\"\n"; got != want {
		t.Errorf("option file TLS lines = %q, want %q", got, want)
	}

}

// TestDumpVerifiesMasterCert dumps from a master serving a certificate from
// the panel's MySQL CA, and refuses one serving MySQL's own certificate
// before any local data changes.
func TestDumpVerifiesMasterCert(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	autoMaster := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	m := testMySQLCA(t)
	installCert(t, master, m)
	for _, inst := range []*testmysql.Instance{master, autoMaster} {
		db := rootDB(t, inst)
		fillMaster(t, db)
		dumpUser(t, db)
	}
	trust := decode[proto.TLSTrustResult](t, dispatch(t, replica.Host(), "mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(m.CAPEM())}))
	rig := rootRig(replica)
	rdb := rootDB(t, replica)
	execAll(t, rdb, "CREATE DATABASE keepme")

	p := dumpParams(autoMaster, "a")
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	d := rig.run(t, "mysql.dumpFrom", p)
	if d.OK || !strings.Contains(d.Error, "uji dump dari master gagal") || !strings.Contains(d.Error, "certificate verify failed") {
		t.Errorf("dump from a master with MySQL's own certificate = %+v", d)
	}
	if got := databases(t, rdb); !reflect.DeepEqual(got, []string{"keepme"}) {
		t.Errorf("databases after the refused dump = %q", got)
	}

	p = dumpParams(master, "a")
	p.SSL, p.SSLCA, p.VerifyIdentity = true, trust.CAPath, true
	snapshotResult(t, rig.run(t, "mysql.dumpFrom", p))
	if n := count(t, rdb, "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d", n)
	}
}

func TestDumpGTIDMode(t *testing.T) {
	sel := proto.SnapshotParams{Databases: []string{"a"}}
	all := proto.SnapshotParams{}
	for _, c := range []struct {
		name       string
		executed   string
		configured bool
		p          proto.SnapshotParams
		want       string
	}{
		{"fresh replica", "", false, sel, "ON"},
		{"replica with its own transactions", "uuid:1-3", false, sel, "ON"},
		{"stopped replica adds a database", "uuid:1-30", true, sel, "COMMENTED"},
		{"stopped replica, every database", "uuid:1-30", true, all, "ON"},
		{"configured replica without history", "", true, sel, "ON"},
	} {
		if got := mysql.DumpGTIDMode(c.executed, c.configured, c.p); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestClientDefaults(t *testing.T) {
	got, err := mysql.ClientDefaults(proto.ConnectParams{User: "dumper", Password: `a"b\c#d 'e `, Host: "10.0.0.5", Port: 3307}, "/run/mysqld.sock", 3306)
	want := "[client]\nuser=\"dumper\"\npassword=\"a\\\"b\\\\c#d 'e \"\nhost=\"10.0.0.5\"\nport=3307\nget-server-public-key\n"
	if err != nil || got != want {
		t.Errorf("remote:\n got %q, %v\nwant %q", got, err, want)
	}
	got, err = mysql.ClientDefaults(proto.ConnectParams{User: "root"}, "/run/my sql.sock", 3310)
	want = "[client]\nuser=\"root\"\nsocket=\"/run/my sql.sock\"\n"
	if err != nil || got != want {
		t.Errorf("local socket:\n got %q, %v\nwant %q", got, err, want)
	}
	got, err = mysql.ClientDefaults(proto.ConnectParams{User: "admin", Password: "p", Host: "localhost", Port: 3306}, "/s", 3310)
	want = "[client]\nuser=\"admin\"\npassword=\"p\"\nhost=\"127.0.0.1\"\nport=3306\nget-server-public-key\n"
	if err != nil || got != want {
		t.Errorf("local over TCP:\n got %q, %v\nwant %q", got, err, want)
	}
	// No socket known: the local server's port on 127.0.0.1.
	got, err = mysql.ClientDefaults(proto.ConnectParams{User: "root"}, "", 3310)
	want = "[client]\nuser=\"root\"\nhost=\"127.0.0.1\"\nport=3310\nget-server-public-key\n"
	if err != nil || got != want {
		t.Errorf("local without socket:\n got %q, %v\nwant %q", got, err, want)
	}
	if _, err := mysql.ClientDefaults(proto.ConnectParams{User: "u", Password: "new\nline"}, "/s", 0); err == nil {
		t.Error("a control character in the password was accepted")
	}
}

// TestClientDefaultsAcceptedByMysql checks that the mysql client reads the
// escaped password back exactly.
func TestClientDefaultsAcceptedByMysql(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	dumpUser(t, root)
	content, err := mysql.ClientDefaults(proto.ConnectParams{User: "dumper", Password: dumpPassword, Host: "127.0.0.1", Port: inst.Port}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "c.cnf")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := mysql.FindClientToolErr(inst.Layout().MysqldPath, "mysql")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := inst.Host().Exec(context.Background(), nil, &out, client, "--defaults-file="+path, "-N", "-e", "SELECT CURRENT_USER()"); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "dumper@%" {
		t.Errorf("CURRENT_USER() = %q", out.String())
	}

	// The trial run flushes nothing and leaves no transaction on the master.
	// The real dump flushes, which shows the check would see it: 8.0's
	// mysqldump with a binary-logged FLUSH TABLES, a transaction on the
	// master, 9.7's with FLUSH LOCAL TABLES, which is not logged.
	execAll(t, root, "CREATE DATABASE a", "CREATE TABLE a.t (id INT)")
	dump, err := mysql.FindClientToolErr(inst.Layout().MysqldPath, "mysqldump")
	if err != nil {
		t.Fatal(err)
	}
	// TRUNCATE is binary-logged, so it comes before gtid_executed is read.
	execAll(t, root, "SET GLOBAL log_output = 'TABLE'", "TRUNCATE mysql.general_log", "SET GLOBAL general_log = ON")
	flushes := func() []string {
		return amStrings(t, root, "SELECT CONVERT(argument USING utf8mb4) FROM mysql.general_log "+
			"WHERE user_host LIKE 'dumper%' AND argument LIKE 'FLUSH%' ORDER BY event_time")
	}
	before := gtidExecuted(t, root)
	if err := inst.Host().Exec(context.Background(), nil, io.Discard, dump, mysql.ProbeArgs(path, []string{"a"})...); err != nil {
		t.Fatal(err)
	}
	if got := gtidExecuted(t, root); got != before {
		t.Errorf("trial run changed gtid_executed from %q to %q", before, got)
	}
	if got := flushes(); len(got) != 0 {
		t.Errorf("trial run flushed: %q", got)
	}
	if err := inst.Host().Exec(context.Background(), nil, io.Discard, dump, mysql.DumpArgs(path, []string{"a"}, "ON")...); err != nil {
		t.Fatal(err)
	}
	v, series := instanceVersion(t, inst)
	want, logged := []string{"FLUSH TABLES", "FLUSH TABLES WITH READ LOCK"}, true
	if series != "8.0" {
		want, logged = []string{"FLUSH /*!40101 LOCAL */ TABLES", "FLUSH /*!40101 LOCAL */ TABLES WITH READ LOCK"}, false
	}
	if got := flushes(); !slices.Equal(got, want) {
		t.Errorf("MySQL %s: the real dump flushed %q, measured %q", v, got, want)
	}
	if got := gtidExecuted(t, root); (got != before) != logged {
		t.Errorf("MySQL %s: the real dump moved gtid_executed from %q to %q; measured a transaction: %v", v, before, got, logged)
	}
}

func TestFindClientTool(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "mysqldump")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := mysql.FindClientToolErr(filepath.Join(dir, "mysqld"), "mysqldump"); err != nil || got != tool {
		t.Errorf("next to mysqld: %q, %v", got, err)
	}
	t.Setenv("PATH", t.TempDir())
	_, err := mysql.FindClientToolErr("/nonexistent/sbin/mysqld", "mysqldump")
	if err == nil || err.Error() != "mysqldump tidak ditemukan; pasang paket mysql-client" {
		t.Errorf("missing mysqldump: %v", err)
	}
	// The exported form: the path found, else the name as given.
	if got := mysql.FindClientTool(filepath.Join(dir, "mysqld"), "mysqldump"); got != tool {
		t.Errorf("FindClientTool next to mysqld = %q, want %q", got, tool)
	}
	if got := mysql.FindClientTool("/nonexistent/sbin/mysqld", "mysqldump"); got != "mysqldump" {
		t.Errorf("FindClientTool of a missing mysqldump = %q, want the name", got)
	}
	if got := mysql.FindClientTool(filepath.Join(dir, "mysqld"), "/opt/x/mysqldump"); got != "/opt/x/mysqldump" {
		t.Errorf("FindClientTool of a path = %q, want it as given", got)
	}
}

// Dump heads as mysqldump 8.0.46 writes them.
const (
	headON = "SET @@SESSION.SQL_LOG_BIN= 0;\n\n--\n-- GTID state at the beginning of the backup \n--\n\n" +
		"SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa:1-3,\n" +
		"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb:1-7:9-12,\nee89ab1c-d48a-11f1-817f-02fc00000001:1-6';\n\n--\n-- Current Database: `a`\n"
	headCommented = "SET @@SESSION.SQL_LOG_BIN= 0;\n\n--\n-- GTID state at the beginning of the backup \n--\n\n" +
		"/* SET @@GLOBAL.GTID_PURGED='+aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa:1-3,\n" +
		"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb:1-7:9-12,\nee89ab1c-d48a-11f1-817f-02fc00000001:1-5';*/\n\n--\n-- Current Database: `a`\n"
)

func TestParseDumpGTID(t *testing.T) {
	const set = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa:1-3,bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb:1-7:9-12,ee89ab1c-d48a-11f1-817f-02fc00000001:"
	if got, ok := mysql.CaptureDumpGTID([]string{headON}); !ok || got != set+"1-6" {
		t.Errorf("ON head: %q, %v", got, ok)
	}
	if got, ok := mysql.CaptureDumpGTID([]string{headCommented}); !ok || got != set+"1-5" {
		t.Errorf("COMMENTED head: %q, %v", got, ok)
	}
	// Split byte by byte, after a prefix: the header still parses.
	var chunks []string
	for i := range headCommented {
		chunks = append(chunks, headCommented[i:i+1])
	}
	if got, ok := mysql.CaptureDumpGTID(append([]string{strings.Repeat("-- x\n", 1000)}, chunks...)); !ok || got != set+"1-5" {
		t.Errorf("split COMMENTED head: %q, %v", got, ok)
	}
	// Beyond the first 64 KB the header is not looked for.
	if _, ok := mysql.CaptureDumpGTID([]string{strings.Repeat("x", 64<<10), headON}); ok {
		t.Error("found a header after the first 64 KB")
	}
	if _, ok := mysql.CaptureDumpGTID([]string{"-- no gtid here\n"}); ok {
		t.Error("found a header in a dump without one")
	}
}

// TestDumpFailsBeforeChangingData: nothing local is dropped, reset or made
// writable when the dump cannot run.
func TestDumpFailsBeforeChangingData(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	rdb := rootDB(t, replica)
	execAll(t, rdb,
		"CREATE DATABASE a",
		"CREATE TABLE a.mine (x INT)",
		"INSERT INTO a.mine VALUES (1)",
		"SET GLOBAL super_read_only = ON",
	)
	before := gtidExecuted(t, rdb)
	if before == "" {
		t.Fatal("the replica has no GTID history to lose")
	}
	intact := func(what string) {
		t.Helper()
		if n := count(t, rdb, "SELECT COUNT(*) FROM a.mine"); n != 1 {
			t.Errorf("%s: a.mine rows = %d", what, n)
		}
		if got := gtidExecuted(t, rdb); got != before {
			t.Errorf("%s: gtid_executed = %q, want %q", what, got, before)
		}
		if v := variable(t, rdb, "super_read_only"); v != "ON" {
			t.Errorf("%s: super_read_only = %s", what, v)
		}
	}

	// No stored admin account.
	d := newSnapshotRig(replica.Host(), nil).run(t, "mysql.dumpFrom", dumpParams(master, "a"))
	if d.OK || d.Error != "akun MySQL belum terhubung; jalankan Hubungkan MySQL dulu" {
		t.Errorf("dump without a stored account = %+v", d)
	}
	intact("no stored account")

	rig := rootRig(replica)
	p := dumpParams(master, "a")
	p.Password = "wrong"
	d = rig.run(t, "mysql.dumpFrom", p)
	if d.OK || !strings.Contains(d.Error, "uji dump dari master gagal") || !strings.Contains(d.Error, "1045") {
		t.Errorf("dump with a wrong master password = %+v", d)
	}
	intact("wrong master password")

	// A database the master does not have.
	p = dumpParams(master, "a", "nosuch")
	d = rig.run(t, "mysql.dumpFrom", p)
	if d.OK || !strings.Contains(d.Error, "uji dump dari master gagal") {
		t.Errorf("dump of a missing database = %+v", d)
	}
	intact("missing database")

	// The stored local account is refused.
	bad := &memCreds{p: proto.ConnectParams{User: "root", Password: "wrong"}}
	d = newSnapshotRig(replica.HostWith(bad), bad).run(t, "mysql.dumpFrom", dumpParams(master, "a"))
	if d.OK || !strings.Contains(d.Error, "login MySQL") {
		t.Errorf("dump with a refused local account = %+v", d)
	}
	intact("refused local account")

	// A rebuild's full dump cannot list the source's databases before its
	// load.
	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	dir := pinDir(t, "quarantined", src)
	approveRebuild(t, dir, src)
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	hook := &hookHost{Host: replica.HostWith(creds), fail: func(int) bool { return true }}
	jev := &jobEvents{done: make(chan proto.JobDone, 4)}
	qrig := &snapshotRig{reg: commands.NewRegistry(), runner: jobs.NewRunner(jev, slog.New(slog.DiscardHandler)), events: jev, host: replica.Host()}
	(&mysql.Driver{Host: hook, Creds: creds, Jobs: qrig.runner, PinDir: dir}).Register(qrig.reg)
	d = qrig.run(t, "mysql.dumpFrom", dumpParams(master))
	if d.OK || !strings.HasPrefix(d.Error, "daftar database master baru tidak bisa dibaca; data di server ini belum diubah: ") {
		t.Errorf("rebuild dump whose first source listing failed = %+v", d)
	}
	if n := hook.listings(); n != 1 {
		t.Errorf("source listings = %d, want 1", n)
	}
	intact("first source listing unreadable")
}

// TestSourceDatabasesOddNames: the source's listing, read with the dump
// account, gives back names with spaces, backticks, quotes, upper case and
// non-ASCII letters whole, without the system schemas; a listing larger
// than 1 MiB is refused.
func TestSourceDatabasesOddNames(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	dumpUser(t, mdb)
	names := []string{"with space", "back`tick", "it's", `say "hi"`, "Besar", "rumah_sakit_é", "数据库"}
	for _, n := range names {
		execAll(t, mdb, "CREATE DATABASE `"+strings.ReplaceAll(n, "`", "``")+"`")
	}
	p := proto.ConnectParams{User: "dumper", Password: dumpPassword, Host: "127.0.0.1", Port: master.Port}
	got, err := mysql.SourceDatabases(context.Background(), master.Host(), p)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Sorted(slices.Values(names))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("source databases = %q\nwant %q", got, want)
	}

	if _, err := mysql.SourceDatabases(context.Background(), &floodHost{Host: master.Host()}, p); err == nil ||
		!strings.Contains(err.Error(), "daftar database master lebih dari 1048576 byte") {
		t.Errorf("listing of more than 1 MiB: err = %v, want it refused", err)
	}
}

// floodHost prints more than 1 MiB of valid listing lines after what each
// program prints.
type floodHost struct{ mysql.Host }

func (h *floodHost) Exec(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	if err := h.Host.Exec(ctx, stdin, stdout, name, args...); err != nil {
		return err
	}
	_, err := io.WriteString(stdout, strings.Repeat("6162\n", (1<<20)/5+1))
	return err
}

// adminRig is a rig over inst whose stored admin account is adm@localhost
// with a password: an account the master does not have, as on a target
// whose MySQL the panel installed (dbpanel_admin).
func adminRig(t *testing.T, inst *testmysql.Instance) (*snapshotRig, *memCreds) {
	t.Helper()
	const pw = `Adm1n'pw\"x`
	execAll(t, rootDB(t, inst),
		"CREATE USER adm@localhost IDENTIFIED BY "+sqlLiteral(pw),
		"GRANT ALL PRIVILEGES ON *.* TO adm@localhost WITH GRANT OPTION")
	creds := &memCreds{p: proto.ConnectParams{User: "adm", Password: pw}}
	return newSnapshotRig(inst.HostWith(creds), creds), creds
}

// TestCloneReplacesAdminAccount: CLONE brings the master's accounts, so the
// target's stored account is refused afterwards. The clone still succeeds
// (AdminReplaced), MySQL counts as up although the login is refused, and
// once the user reconnects with the master's account the status shows the
// completed clone and the master's GTID set. The donor account requires
// TLS and the clone asks for it.
func TestCloneReplacesAdminAccount(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	replica := testmysql.Start(t, testmysql.Options{ExtraArgs: cloneArgs})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	if err := testmysql.CreateReplUser(context.Background(), master.Host(),
		testmysql.ReplUserParams{User: "dbpanel_cek", Password: replPassword, RequireSSL: true}); err != nil {
		t.Fatal(err)
	}
	want := gtidExecuted(t, mdb)

	rig, creds := adminRig(t, replica)
	p := cloneParams(master)
	p.SSL = true
	res := snapshotResult(t, rig.run(t, "mysql.cloneFrom", p))
	if !res.AdminReplaced || res.Method != "clone" {
		t.Fatalf("result = %+v, want AdminReplaced", res)
	}
	h := replica.HostWith(creds)
	if _, err := h.Open(context.Background()); !mysql.LoginRefused(err) {
		t.Fatalf("stored account after the clone: err = %v, want a refused login", err)
	}
	// Readiness: the server answered, so it is up.
	if err := mysql.ReadyCheck(h.Open)(context.Background()); err != nil {
		t.Errorf("ReadyCheck with a refused login = %v, want ready", err)
	}

	// The user reconnects with the master's admin account (root here).
	creds.p = proto.ConnectParams{User: "root"}
	st := status(t, h)
	if st.CloneState != "Completed" || st.CloneError != "" || st.GTIDExecuted != want {
		t.Errorf("after reconnect: clone %q %q, gtid %q (want %q)", st.CloneState, st.CloneError, st.GTIDExecuted, want)
	}
	if n := count(t, rootDB(t, replica), "SELECT COUNT(*) FROM a.t"); n != 3 {
		t.Errorf("a.t rows = %d", n)
	}
}

// TestDumpAllDatabasesReplacesAdminAccount: a dump of every database loads
// the master's accounts and flushes privileges, so they take effect now;
// the stored account is refused and the result says so, with the master's
// GTID set from the dump's header.
func TestDumpAllDatabasesReplacesAdminAccount(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	replica := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)

	rig, creds := adminRig(t, replica)
	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master)))
	// With 8.0's mysqldump its FLUSH TABLES is in the set too.
	want := gtidExecuted(t, mdb)
	if !res.AdminReplaced || res.GTIDExecuted != want {
		t.Fatalf("result = %+v, want AdminReplaced with gtid %q", res, want)
	}
	if _, err := replica.HostWith(creds).Open(context.Background()); !mysql.LoginRefused(err) {
		t.Fatalf("stored account after the dump: err = %v, want a refused login", err)
	}
	// FLUSH PRIVILEGES ran: the master's dump account logs in on the replica.
	if err := loginTCP(t, replica, "dumper", dumpPassword); err != nil {
		t.Errorf("the master's account does not work on the replica yet: %v", err)
	}
	if got := gtidExecuted(t, rootDB(t, replica)); got != want {
		t.Errorf("replica gtid_executed = %q, want %q", got, want)
	}
}

// TestLoadIgnoresClientCommands: the load client runs with --binary-mode,
// so a "\!" line in the stream (a hostile or impersonated master) runs no
// shell command, while DELIMITER, routines and triggers before it still
// load.
func TestLoadIgnoresClientCommands(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	loadBin, err := mysql.FindClientToolErr(inst.Layout().MysqldPath, "mysql")
	if err != nil {
		t.Skip(err)
	}
	content, err := mysql.ClientDefaults(proto.ConnectParams{User: "root"}, inst.Socket, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cnf := filepath.Join(dir, "local.cnf")
	if err := os.WriteFile(cnf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	pwned := filepath.Join(dir, "pwned")
	stream := strings.Join([]string{
		"CREATE DATABASE evil;",
		"CREATE TABLE evil.t (id INT PRIMARY KEY, n INT);",
		"INSERT INTO evil.t VALUES (1, 1);",
		"DELIMITER ;;",
		"CREATE PROCEDURE evil.p() BEGIN SELECT 1; END ;;",
		"CREATE TRIGGER evil.tr BEFORE UPDATE ON evil.t FOR EACH ROW BEGIN SET NEW.n = NEW.n + 1; END ;;",
		"DELIMITER ;",
		`\! touch ` + pwned,
		"CREATE TABLE evil.after (id INT);",
	}, "\n") + "\n"
	err = h.Exec(context.Background(), strings.NewReader(stream), io.Discard, loadBin, mysql.LoadArgs(cnf)...)
	if err == nil || !strings.Contains(err.Error(), "Unknown command") {
		t.Errorf("load of a stream with \\! = %v, want the client to refuse the command", err)
	}
	if _, serr := os.Stat(pwned); serr == nil {
		t.Fatal("the \\! line ran a shell command")
	}
	db := rootDB(t, inst)
	if n := count(t, db, "SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = 'evil'"); n != 1 {
		t.Errorf("routines loaded = %d, want 1", n)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'evil'"); n != 1 {
		t.Errorf("triggers loaded = %d, want 1", n)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM evil.t"); n != 1 {
		t.Errorf("evil.t rows = %d, want 1", n)
	}
}

// TestDumpKeepsReadOnlyDuringLoad: the load runs with read_only on, only
// super_read_only lifted, so an account without CONNECTION_ADMIN cannot
// write meanwhile. The load is held at the table it replaces by another
// session's open transaction, which keeps that table's metadata lock.
func TestDumpKeepsReadOnlyDuringLoad(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	target := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	fillMaster(t, mdb)
	dumpUser(t, mdb)
	tdb := rootDB(t, target)
	execAll(t, tdb,
		"CREATE DATABASE x", "CREATE TABLE x.t (id INT)",
		"CREATE USER app@'%' IDENTIFIED BY 'app-pw'", "GRANT SELECT, INSERT ON x.* TO app@'%'",
		"CREATE DATABASE a", "CREATE TABLE a.t (id INT PRIMARY KEY, v VARCHAR(20))",
		"SET GLOBAL super_read_only = ON")
	locker, err := tdb.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	for _, q := range []string{"BEGIN", "SELECT COUNT(*) FROM a.t"} {
		if _, err := locker.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	rig := newSnapshotRig(target.HostWith(&memCreds{p: proto.ConnectParams{User: "root"}}), &memCreds{p: proto.ConnectParams{User: "root"}})
	rig.start(t, "mysql.dumpFrom", dumpParams(master, "a"))
	deadline := time.Now().Add(2 * time.Minute)
	for count(t, tdb, "SELECT COUNT(*) FROM information_schema.processlist WHERE STATE LIKE 'Waiting for % metadata lock'") == 0 {
		if time.Now().After(deadline) {
			rows, _ := tdb.Query("SELECT CONCAT_WS(' | ', COMMAND, STATE, INFO) FROM information_schema.processlist")
			var ps []string
			for rows != nil && rows.Next() {
				var l sql.NullString
				rows.Scan(&l)
				ps = append(ps, l.String)
			}
			t.Fatalf("the load never reached the locked table; processlist %q", ps)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := flags(t, tdb); got != "1 0" {
		t.Errorf("flags during the load = %s, want 1 0", got)
	}
	app, err := sql.Open("mysql", mysql.DSN(proto.ConnectParams{User: "app", Password: "app-pw", Host: "127.0.0.1", Port: target.Port}, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if _, err := app.Exec("INSERT INTO x.t VALUES (1)"); err == nil || !strings.Contains(err.Error(), "1290") {
		t.Errorf("INSERT by an account without CONNECTION_ADMIN during the load = %v, want 1290", err)
	}
	if _, err := locker.ExecContext(context.Background(), "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if d := rig.wait(t); !d.OK {
		t.Fatalf("dump = %+v", d)
	}
	if got := flags(t, tdb); got != "1 1" {
		t.Errorf("flags after the load = %s, want 1 1", got)
	}
}

// noSuperAdmin creates adm@localhost with every privilege but those named
// (SUPER always), and returns the stored account for it.
func noSuperAdmin(t *testing.T, inst *testmysql.Instance, without ...string) *memCreds {
	t.Helper()
	const pw = `Adm1n'pw\"x`
	qs := []string{
		"CREATE USER adm@localhost IDENTIFIED BY " + sqlLiteral(pw),
		"GRANT ALL PRIVILEGES ON *.* TO adm@localhost WITH GRANT OPTION",
	}
	for _, p := range without {
		qs = append(qs, "REVOKE "+p+" ON *.* FROM adm@localhost")
	}
	execAll(t, rootDB(t, inst), qs...)
	return &memCreds{p: proto.ConnectParams{User: "adm", Password: pw}}
}

// TestFullDumpRebuildRestoresLockInStream: a rebuild loads every database,
// the master's accounts replace the stored one, which holds no SUPER, so
// no agent session could put super_read_only back afterwards (X7); the
// load's own stream does, before FLUSH PRIVILEGES.
func TestFullDumpRebuildRestoresLockInStream(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	target := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	dumpUser(t, mdb)
	execAll(t, mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)", "INSERT INTO toko.t VALUES (1)")
	creds := noSuperAdmin(t, target, "SUPER")
	execAll(t, rootDB(t, target), "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")

	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	dir := pinDir(t, "quarantined", src)
	jev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(jev, slog.New(slog.DiscardHandler))
	rig := &snapshotRig{reg: commands.NewRegistry(), runner: runner, events: jev, host: target.Host()}
	d := &mysql.Driver{Host: target.HostWith(creds), Creds: creds, Jobs: runner, PinDir: dir,
		LiftLock: filepath.Join(t.TempDir(), "agent", "lift.lock")}
	d.Register(rig.reg)
	approveRebuild(t, dir, src)

	res := snapshotResult(t, rig.run(t, "mysql.dumpFrom", dumpParams(master)))
	if !res.AdminReplaced {
		t.Fatalf("result = %+v, want AdminReplaced", res)
	}
	if got := flags(t, rootDB(t, target)); got != "1 1" {
		t.Errorf("flags after the rebuild = %s, want 1 1", got)
	}
	jev.mu.Lock()
	errs := jev.errs
	jev.mu.Unlock()
	if len(errs) != 0 {
		t.Errorf("the lift's end logged errors: %q", errs)
	}
	release, err := mysql.AcquireLiftLock(d.LiftLockPath())
	if err != nil {
		t.Fatalf("lift lock after the rebuild: %v", err)
	}
	release()
}

// stopReplicaCount is how many STOP REPLICA statements the server ran.
func stopReplicaCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	return count(t, db, "SELECT COALESCE(SUM(VARIABLE_VALUE), 0) FROM performance_schema.global_status "+
		"WHERE VARIABLE_NAME IN ('Com_stop_replica', 'Com_slave_stop', 'Com_replica_stop')")
}

// TestDumpRefusesLoadAccountWithoutBypass (X2): while read_only is on, a
// load account with neither CONNECTION_ADMIN nor SUPER is refused before
// anything changes, on a quarantined server and on an ordinary replica;
// SUPER alone is enough.
func TestDumpRefusesLoadAccountWithoutBypass(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	target := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	dumpUser(t, mdb)
	execAll(t, mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)", "INSERT INTO toko.t VALUES (1)")
	weak := noSuperAdmin(t, target, "SUPER", "CONNECTION_ADMIN")
	tdb := rootDB(t, target)
	execAll(t, tdb, "CREATE DATABASE lama", "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	before := gtidExecuted(t, tdb)
	want := "akun MySQL 'adm'@'localhost' yang dipakai agent tidak punya hak CONNECTION_ADMIN maupun SUPER, jadi tidak bisa " +
		"memuat data selagi server ini baca-saja (read_only); tidak ada yang diubah. Di server yang dikarantina jalankan: " +
		"sudo dbpanel agent grant-admin; di server lain beri hak itu sebagai root MySQL. Sesudah itu tekan \"Ulangi dari " +
		"tahap ini\" pada pekerjaan di panel."
	unchanged := func(what string, stops int) {
		t.Helper()
		if got := gtidExecuted(t, tdb); got != before {
			t.Errorf("%s: gtid_executed = %q, want %q", what, got, before)
		}
		if got := flags(t, tdb); got != "1 1" {
			t.Errorf("%s: flags = %s, want 1 1", what, got)
		}
		if got := stopReplicaCount(t, tdb); got != stops {
			t.Errorf("%s: STOP REPLICA ran %d times, want %d", what, got, stops)
		}
	}

	// A quarantined server.
	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	dir := pinDir(t, "quarantined", src)
	jev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(jev, slog.New(slog.DiscardHandler))
	q := &snapshotRig{reg: commands.NewRegistry(), runner: runner, events: jev, host: target.Host()}
	(&mysql.Driver{Host: target.HostWith(weak), Creds: weak, Jobs: runner, PinDir: dir}).Register(q.reg)
	approveRebuild(t, dir, src)
	stops := stopReplicaCount(t, tdb)
	if d := q.run(t, "mysql.dumpFrom", dumpParams(master, "toko")); d.OK || d.Error != want {
		t.Errorf("dump on a quarantined server with a weak account = %+v\nwant error %q", d, want)
	}
	unchanged("quarantined", stops)

	// An ordinary replica, configured and stopped (STOP REPLICA would run).
	execAll(t, tdb, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST = '127.0.0.1', SOURCE_PORT = %d, "+
		"SOURCE_USER = 'dumper', SOURCE_PASSWORD = %s, SOURCE_AUTO_POSITION = 1", master.Port, sqlLiteral(dumpPassword)))
	stops = stopReplicaCount(t, tdb)
	r := newSnapshotRig(target.HostWith(weak), weak)
	if d := r.run(t, "mysql.dumpFrom", dumpParams(master, "toko")); d.OK || d.Error != want {
		t.Errorf("dump on a replica with a weak account = %+v\nwant error %q", d, want)
	}
	unchanged("replica", stops)

	// SUPER alone is enough.
	execAll(t, tdb, "SET GLOBAL super_read_only = OFF", "GRANT SUPER ON *.* TO adm@localhost", "SET GLOBAL super_read_only = ON")
	if d := r.run(t, "mysql.dumpFrom", dumpParams(master, "toko")); !d.OK {
		t.Fatalf("dump with SUPER and without CONNECTION_ADMIN = %+v", d)
	}
	if n := count(t, tdb, "SELECT COUNT(*) FROM toko.t"); n != 1 {
		t.Errorf("toko.t rows = %d, want 1", n)
	}
	if got := flags(t, tdb); got != "1 1" {
		t.Errorf("flags after the accepted load = %s, want 1 1", got)
	}
}

// approvalOnFile fails unless root's approval file is there (want) or
// gone.
func approvalOnFile(t *testing.T, dir, what string, want bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, mysql.RebuildApprovalFile))
	switch {
	case want && err != nil:
		t.Errorf("%s: approval = %v, want it there", what, err)
	case !want && err == nil:
		t.Errorf("%s: approval still there, want it gone", what)
	}
}

// TestDeferredEndChecksApprovalID (M-2): a copy job that ends without
// success removes root's approval only when it is still the one the job
// started under. When the panel ended that approval and root approved
// the next attempt before the old job returned (a copy slow to react to
// its cancel), the new approval stays.
func TestDeferredEndChecksApprovalID(t *testing.T) {
	for _, cmd := range []string{"mysql.dumpFrom", "mysql.cloneFrom"} {
		t.Run(cmd, func(t *testing.T) {
			r := newCopyRig(t, lockedCopyHost(t), blockingCopy)
			id := r.start(cmd)
			if resp := r.dispatch("mysql.endRebuildApproval", nil); !resp.OK {
				t.Fatalf("mysql.endRebuildApproval = %+v", resp.Error)
			}
			approvalOnFile(t, r.dir, "after the panel's end", false)
			// Root approves the next attempt (a later approval).
			host, _, err := mysql.ParseSource(strictSource)
			if err != nil {
				t.Fatal(err)
			}
			next := mysql.NewRebuildApproval(strictSource, host, time.Now().Add(time.Second))
			if err := mustPins(t, r.dir).WriteRebuildApproval(next); err != nil {
				t.Fatal(err)
			}
			if resp := r.dispatch("job.cancel", proto.JobIDParams{JobID: id}); !resp.OK {
				t.Fatalf("job.cancel = %+v", resp.Error)
			}
			if d := r.wait(); d.OK {
				t.Fatalf("copy = %+v, want it canceled", d)
			}
			approvalOnFile(t, r.dir, "after the old copy returned", true)
			got, ok, err := mustPins(t, r.dir).ReadRebuildApproval()
			if err != nil || !ok || !got.Approved.Equal(next.Approved) {
				t.Fatalf("approval after the old copy = %+v, %v, %v; want the new one", got, ok, err)
			}
		})
	}
}

// TestDropRefusedEarlyEndsApproval (M-3): mysql.dropDatabases of a
// quarantined server ends root's approval also when it is refused before
// MySQL is touched (bad parameters, no MySQL host), as when the drop
// itself fails.
func TestDropRefusedEarlyEndsApproval(t *testing.T) {
	for name, dbs := range map[string][]string{
		"empty list":      nil,
		"system database": {"mysql"},
		"twice":           {"toko", "toko"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCopyRig(t, nil, blockingCopy)
			resp := r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: dbs})
			if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
				t.Fatalf("dropDatabases = %+v, want bad_params", resp)
			}
			r.wantApproval("after the refused drop", false)
		})
	}
	t.Run("no MySQL host", func(t *testing.T) {
		r := newCopyRig(t, nil, blockingCopy)
		r.d.Host = nil
		resp := r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"toko"}})
		if resp.OK {
			t.Fatalf("dropDatabases without a host = %+v", resp)
		}
		r.wantApproval("after the refused drop", false)
	})
}
