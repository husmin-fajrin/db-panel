package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// callPreflight runs mysql.preflight through the registry on h.
func callPreflight(t *testing.T, h mysql.Host, p proto.PreflightParams) proto.PreflightResult {
	t.Helper()
	r := dispatchPreflight(t, h, p)
	if !r.OK {
		t.Fatalf("mysql.preflight: %+v", r.Error)
	}
	var res proto.PreflightResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func dispatchPreflight(t *testing.T, h mysql.Host, p any) proto.Response {
	t.Helper()
	reg := commands.NewRegistry()
	(&mysql.Driver{Host: h}).Register(reg)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.preflight", Params: raw})
}

func checkIDs(res proto.PreflightResult) []string {
	var ids []string
	for _, c := range res.Checks {
		ids = append(ids, c.ID)
	}
	return ids
}

// check returns the check with id, failing the test when there is none.
func check(t *testing.T, res proto.PreflightResult, id string) proto.Check {
	t.Helper()
	for _, c := range res.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no check %q in %v", id, checkIDs(res))
	return proto.Check{}
}

func wantCheck(t *testing.T, res proto.PreflightResult, id, status string) proto.Check {
	t.Helper()
	c := check(t, res, id)
	if c.Status != status {
		t.Errorf("check %s = %s (%s), want %s", id, c.Status, c.Detail, status)
	}
	return c
}

// binlogStatusStatement is the statement this server takes to show its
// current binary log position: SHOW MASTER STATUS, renamed in 8.2 and
// removed in 8.4. Both answer the same five columns.
func binlogStatusStatement(t *testing.T, db *sql.DB) string {
	t.Helper()
	var v string
	if err := db.QueryRow("SELECT @@version").Scan(&v); err != nil {
		t.Fatalf("read the version: %v", err)
	}
	d, err := mysql.ParseVersion(v)
	if err != nil {
		t.Fatalf("version %q: %v", v, err)
	}
	if d.Major == 8 && d.Minor < 2 {
		return "SHOW MASTER STATUS"
	}
	return "SHOW BINARY LOG STATUS"
}

// resetStatement is the statement this server takes to clear its binary logs
// and GTID history (RESET MASTER is gone in newer releases).
func resetStatement(t *testing.T, db *sql.DB) string {
	t.Helper()
	var v string
	if err := db.QueryRow("SELECT @@version").Scan(&v); err != nil {
		t.Fatalf("read the version: %v", err)
	}
	d, err := mysql.ParseVersion(v)
	if err != nil {
		t.Fatalf("version %q: %v", v, err)
	}
	return d.ResetBinaryLogs()
}

func execAll(t *testing.T, db *sql.DB, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// closedPort is a 127.0.0.1 port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// memCreds is a CredentialStore holding one account in memory.
type memCreds struct{ p proto.ConnectParams }

func (m *memCreds) Load() (proto.ConnectParams, bool, error) { return m.p, true, nil }
func (m *memCreds) Save(p proto.ConnectParams) error         { m.p = p; return nil }
func (m *memCreds) Clear() error                             { return errors.New("not supported") }

// smallDisk is a Host whose data directory has free bytes left.
type smallDisk struct {
	mysql.Host
	free uint64
}

func (h smallDisk) DiskFree(string) (uint64, uint64, error) { return h.free, 4 * h.free, nil }

const gib = 1 << 30

func TestPreflightMasterHealthy(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"bind-address=0.0.0.0", "plugin-load-add=mysql_clone.so"}})
	root := rootDB(t, inst)
	execAll(t, root,
		"CREATE DATABASE demo", "CREATE TABLE demo.t (id INT PRIMARY KEY, v VARCHAR(100)) ENGINE=InnoDB",
		"INSERT INTO demo.t VALUES (1, 'x'), (2, 'y')",
		"CREATE USER 'dbpanel_cek'@'%' IDENTIFIED BY 'pw-repl-1'")

	res := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master", ReplUser: "dbpanel_cek"})
	want := []string{"version", "grants", "server_id", "log_bin", "binlog_format", "gtid_mode",
		"enforce_gtid_consistency", "clone_plugin", "bind_address", "repl_user", "non_innodb",
		"existing_replication", "data_size"}
	if got := checkIDs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("checks = %v, want %v", got, want)
	}
	for _, c := range res.Checks {
		if c.Status != proto.CheckOK {
			t.Errorf("check %s = %s (%s), want ok", c.ID, c.Status, c.Detail)
		}
		if c.Title == "" || c.Detail == "" {
			t.Errorf("check %s has no title or detail: %+v", c.ID, c)
		}
	}
	if res.Worst != proto.CheckOK || res.Method != "" {
		t.Errorf("Worst = %q, Method = %q", res.Worst, res.Method)
	}
	if res.Status.Version == "" || res.Status.ServerID != inst.ServerID || res.Status.DataDir == "" || len(res.Status.ServerUUID) != 36 {
		t.Errorf("Status = %+v", res.Status)
	}
	if res.DataBytes == 0 {
		t.Error("DataBytes = 0 with a demo table")
	}
	if d := check(t, res, "data_size").Detail; !strings.Contains(d, " GB") {
		t.Errorf("data_size detail = %q, want GB", d)
	}
	if d := check(t, res, "grants").Detail; d != "hak yang diperiksa lengkap untuk peran master" {
		t.Errorf("grants detail = %q", d)
	}

	// A replication user that does not exist yet is created later: a warning.
	res = callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master", ReplUser: "belum_ada"})
	if c := wantCheck(t, res, "repl_user", proto.CheckWarn); !strings.Contains(c.Detail, "akan dibuat") {
		t.Errorf("repl_user detail = %q", c.Detail)
	}
	if res.Worst != proto.CheckWarn {
		t.Errorf("Worst = %q, want warn", res.Worst)
	}
}

// TestPreflightMasterReportsFixes: settings that can change online are
// reported with the statement that fixes them; server_id 0 and a binlog
// format other than ROW are warnings, as Siapkan master sets both.
func TestPreflightMasterReportsFixes(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst),
		"SET GLOBAL server_id = 0", "SET GLOBAL binlog_format = 'STATEMENT'", "SET GLOBAL gtid_mode = ON_PERMISSIVE")

	res := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master"})
	c := wantCheck(t, res, "server_id", proto.CheckWarn)
	if len(c.FixSQL) != 1 {
		t.Fatalf("server_id FixSQL = %q", c.FixSQL)
	}
	m := regexp.MustCompile(`^SET PERSIST server_id=(\d+)$`).FindStringSubmatch(c.FixSQL[0])
	if m == nil {
		t.Fatalf("server_id FixSQL = %q", c.FixSQL)
	}
	if n, err := strconv.ParseUint(m[1], 10, 32); err != nil || n < 2 {
		t.Errorf("new server_id %s outside [2, 4294967295]: %v", m[1], err)
	}
	c = wantCheck(t, res, "binlog_format", proto.CheckWarn)
	if !reflect.DeepEqual(c.FixSQL, []string{"SET PERSIST binlog_format='ROW'"}) {
		t.Errorf("binlog_format FixSQL = %q", c.FixSQL)
	}
	if !strings.Contains(c.Detail, "koneksi aplikasi yang sudah terbuka tetap memakai format lama") {
		t.Errorf("binlog_format detail = %q", c.Detail)
	}
	if c := wantCheck(t, res, "gtid_mode", proto.CheckWarn); !strings.Contains(c.Detail, "akan dinaikkan bertahap tanpa restart") {
		t.Errorf("gtid_mode detail = %q", c.Detail)
	}
	wantCheck(t, res, "enforce_gtid_consistency", proto.CheckOK)
	wantCheck(t, res, "existing_replication", proto.CheckOK)
	// Only the loopback bind (the harness's) needs more than a warning.
	if res.Worst != proto.CheckNeedsRestart {
		t.Errorf("Worst = %q, want needs_restart", res.Worst)
	}
}

func TestPreflightMasterNonInnoDBOnlyInSelectedDBs(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	execAll(t, root,
		"CREATE DATABASE app", "CREATE TABLE app.orders (id INT PRIMARY KEY) ENGINE=InnoDB",
		"INSERT INTO app.orders VALUES (1), (2), (3)",
		"CREATE VIEW app.v AS SELECT id FROM app.orders",
		"CREATE DATABASE arsip")
	for i := 0; i < 21; i++ {
		execAll(t, root, fmt.Sprintf("CREATE TABLE arsip.t%02d (id INT) ENGINE=MyISAM", i))
	}

	selected := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master", Databases: []string{"app"}})
	wantCheck(t, selected, "non_innodb", proto.CheckOK)
	all := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master"})
	if all.DataBytes <= selected.DataBytes || selected.DataBytes == 0 {
		t.Errorf("DataBytes: app only %d, all %d", selected.DataBytes, all.DataBytes)
	}

	for _, dbs := range [][]string{nil, {"arsip"}} {
		res := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master", Databases: dbs})
		c := wantCheck(t, res, "non_innodb", proto.CheckFail)
		if !strings.Contains(c.Detail, "arsip.t00 (MyISAM)") || !strings.Contains(c.Detail, "arsip.t19 (MyISAM)") {
			t.Errorf("databases %v: detail = %q", dbs, c.Detail)
		}
		if strings.Contains(c.Detail, "arsip.t20") || !strings.Contains(c.Detail, "dan 1 lainnya") {
			t.Errorf("databases %v: detail lists more than 20 tables: %q", dbs, c.Detail)
		}
		if strings.Contains(c.Detail, "app.") {
			t.Errorf("databases %v: InnoDB table or view listed: %q", dbs, c.Detail)
		}
		if res.Worst != proto.CheckFail {
			t.Errorf("Worst = %q", res.Worst)
		}
	}

	// A selected database the server does not have is an error, not 0 bytes.
	res := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master", Databases: []string{"app", "hilang"}})
	if c := wantCheck(t, res, "data_size", proto.CheckFail); !strings.Contains(c.Detail, "hilang") {
		t.Errorf("data_size detail = %q", c.Detail)
	}
}

func TestPreflightMasterBindLocalhost(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{}) // the harness binds 127.0.0.1
	res := callPreflight(t, inst.Host(), proto.PreflightParams{Role: "master"})
	c := wantCheck(t, res, "bind_address", proto.CheckNeedsRestart)
	if c.FixConfig != "bind-address=0.0.0.0" || !strings.Contains(c.Detail, "127.0.0.1") {
		t.Errorf("bind_address = %+v", c)
	}
	// Without the clone plugin loaded that is only a warning.
	wantCheck(t, res, "clone_plugin", proto.CheckWarn)
	if res.Worst != proto.CheckNeedsRestart {
		t.Errorf("Worst = %q, want needs_restart", res.Worst)
	}
}

func TestPreflightMasterMissingGrantsFails(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst),
		"CREATE USER 'limited'@'%' IDENTIFIED BY 'pw-1'", "GRANT SELECT ON *.* TO 'limited'@'%'")
	h := inst.HostWith(&memCreds{proto.ConnectParams{User: "limited", Password: "pw-1", Host: "127.0.0.1", Port: inst.Port}})

	for _, role := range []string{"master", "replica"} {
		p := proto.PreflightParams{Role: role}
		if role == "replica" {
			p.PeerHost, p.PeerPort, p.PeerVersion = "127.0.0.1", inst.Port, "8.0.46"
		}
		res := callPreflight(t, h, p)
		// The other checks would read a partial picture with this account.
		want := []string{"version", "grants"}
		if role == "replica" {
			want = []string{"version", "same_series", "self_peer", "grants"}
		}
		if got := checkIDs(res); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: checks = %v, want %v", role, got, want)
		}
		c := wantCheck(t, res, "grants", proto.CheckFail)
		if len(c.FixSQL) == 0 || !strings.HasPrefix(c.FixSQL[0], "GRANT ") || !strings.Contains(c.FixSQL[0], "'limited'@'%'") {
			t.Errorf("%s: FixSQL = %q", role, c.FixSQL)
		}
		if !strings.Contains(c.Detail, "limited@%") {
			t.Errorf("%s: detail = %q, want the account", role, c.Detail)
		}
		// A replica also loads data with a dump: it needs the data privileges.
		if hasDrop := strings.Contains(c.FixSQL[0], "DROP, CREATE, INSERT"); hasDrop != (role == "replica") {
			t.Errorf("%s: FixSQL[0] = %q", role, c.FixSQL[0])
		}
		if res.Worst != proto.CheckFail || res.Method != "" {
			t.Errorf("%s: Worst = %q, Method = %q", role, res.Worst, res.Method)
		}
	}
}

// otherUUID is a master server_uuid no test instance has.
const otherUUID = "3e11fa47-71ca-11e1-9e33-c80aa9429562"

// replicaParams preflights inst as a replica of another master (otherUUID)
// that listens at inst's own port (reachable) and runs the same version.
func replicaParams(t *testing.T, inst *testmysql.Instance) proto.PreflightParams {
	t.Helper()
	var version string
	if err := rootDB(t, inst).QueryRow("SELECT @@version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	return proto.PreflightParams{Role: "replica", PeerHost: "127.0.0.1", PeerPort: inst.Port, PeerVersion: version,
		PeerServerUUID: otherUUID, PeerDataBytes: 1 << 20}
}

func TestPreflightReplicaUnreachable(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	p := replicaParams(t, inst)

	res := callPreflight(t, inst.Host(), p)
	want := []string{"version", "same_series", "self_peer", "grants", "reachable", "disk", "dedicated", "leftover", "not_master", "clone_patch"}
	if got := checkIDs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("checks = %v, want %v", got, want)
	}
	for _, c := range res.Checks {
		if c.Status != proto.CheckOK {
			t.Errorf("check %s = %s (%s), want ok", c.ID, c.Status, c.Detail)
		}
	}
	if res.Worst != proto.CheckOK || res.Method != "clone" {
		t.Errorf("Worst = %q, Method = %q; want ok, clone", res.Worst, res.Method)
	}

	port := closedPort(t)
	p.PeerPort = port
	res = callPreflight(t, inst.Host(), p)
	c := wantCheck(t, res, "reachable", proto.CheckFail)
	if want := fmt.Sprintf("tidak bisa menjangkau 127.0.0.1:%d dari server ini; periksa firewall dan bind-address master", port); c.Detail != want {
		t.Errorf("reachable detail = %q, want %q", c.Detail, want)
	}
	if res.Worst != proto.CheckFail {
		t.Errorf("Worst = %q", res.Worst)
	}

	// Free space below 1.2 × the master's data fails with both sizes in GB.
	p.PeerPort = inst.Port
	p.PeerDataBytes = 10 * gib
	res = callPreflight(t, smallDisk{inst.Host(), 11 * gib}, p) // 11 < 12
	if c := wantCheck(t, res, "disk", proto.CheckFail); !strings.Contains(c.Detail, "11.00 GB") || !strings.Contains(c.Detail, "12.00 GB") {
		t.Errorf("disk detail = %q", c.Detail)
	}
	res = callPreflight(t, smallDisk{inst.Host(), 12 * gib}, p)
	wantCheck(t, res, "disk", proto.CheckOK)
}

func TestPreflightReplicaNotDedicated(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE lain", "CREATE DATABASE shop")
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"shop", "crm"}

	res := callPreflight(t, inst.Host(), p)
	c := wantCheck(t, res, "dedicated", proto.CheckFail)
	if want := "server ini masih berisi database lain (lain); versi ini hanya mendukung server replika khusus"; c.Detail != want {
		t.Errorf("dedicated detail = %q, want %q", c.Detail, want)
	}
	wantCheck(t, res, "leftover", proto.CheckNeedsConfirm)
	if res.Worst != proto.CheckFail || res.Method != "dump" {
		t.Errorf("Worst = %q, Method = %q", res.Worst, res.Method)
	}
	// Confirming the wipe covers leftovers only, never foreign databases.
	p.ConfirmWipe = true
	res = callPreflight(t, inst.Host(), p)
	wantCheck(t, res, "dedicated", proto.CheckFail)
}

func TestPreflightReplicaLeftoverNeedsConfirm(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE shop", "CREATE DATABASE crm")
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"crm", "shop", "web"}

	res := callPreflight(t, inst.Host(), p)
	c := wantCheck(t, res, "leftover", proto.CheckNeedsConfirm)
	if want := "database bernama sama dengan di master akan dibuang: crm, shop"; c.Detail != want {
		t.Errorf("leftover detail = %q, want %q", c.Detail, want)
	}
	wantCheck(t, res, "dedicated", proto.CheckOK)
	if res.Worst != proto.CheckNeedsConfirm {
		t.Errorf("Worst = %q, want needs_confirm", res.Worst)
	}

	p.ConfirmWipe = true
	res = callPreflight(t, inst.Host(), p)
	wantCheck(t, res, "leftover", proto.CheckOK)
	if res.Worst != proto.CheckOK {
		t.Errorf("Worst with ConfirmWipe = %q, want ok", res.Worst)
	}
	// The server still holds databases, so CLONE is not chosen.
	if res.Method != "dump" {
		t.Errorf("Method = %q, want dump", res.Method)
	}
}

// TestPreflightReplicaRefusesSelfAsPeer: the master's own server picked as
// the target would have every database count as a leftover to wipe.
func TestPreflightReplicaRefusesSelfAsPeer(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	execAll(t, root, "CREATE DATABASE shop")
	var uuid string
	if err := root.QueryRow("SELECT @@server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	p := replicaParams(t, inst)
	p.PeerServerUUID = strings.ToUpper(uuid)
	p.PeerDatabases = []string{"shop"}
	p.ConfirmWipe = true

	res := callPreflight(t, inst.Host(), p)
	c := wantCheck(t, res, "self_peer", proto.CheckFail)
	if want := "server tujuan sama dengan master (server_uuid identik); pilih server lain"; c.Detail != want {
		t.Errorf("self_peer detail = %q, want %q", c.Detail, want)
	}
	ids := strings.Join(checkIDs(res), " ")
	if !strings.HasPrefix(ids, "version same_series self_peer ") {
		t.Errorf("checks = %s, want self_peer right after same_series", ids)
	}
	// Even with ConfirmWipe nothing offers to drop the master's databases.
	if c := wantCheck(t, res, "leftover", proto.CheckFail); strings.Contains(c.Detail, "akan dibuang") {
		t.Errorf("leftover detail = %q", c.Detail)
	}
	if c := check(t, res, "dedicated"); strings.Contains(c.Detail, "akan dibuang") {
		t.Errorf("dedicated detail = %q", c.Detail)
	}
	if res.Worst != proto.CheckFail || res.Method != "" {
		t.Errorf("Worst = %q, Method = %q; want fail, none", res.Worst, res.Method)
	}
}

func TestPreflightReplicaMethodDumpWhenSubset(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"shop", "crm"}

	if res := callPreflight(t, inst.Host(), p); res.Method != "clone" {
		t.Errorf("all databases, empty server: Method = %q, want clone", res.Method)
	}
	sub := p
	sub.Databases = []string{"shop"}
	if res := callPreflight(t, inst.Host(), sub); res.Method != "dump" {
		t.Errorf("subset: Method = %q, want dump", res.Method)
	}

	// Before 8.0.37 CLONE needs the same patch release on both sides; no
	// later series asks for more than the same series.
	_, series := instanceVersion(t, inst)
	old := p
	want, method := proto.CheckWarn, "dump"
	old.PeerVersion = "8.0.36"
	if series != "8.0" {
		old.PeerVersion, want, method = series+".0", proto.CheckOK, "clone"
	}
	res := callPreflight(t, inst.Host(), old)
	wantCheck(t, res, "clone_patch", want)
	if res.Method != method {
		t.Errorf("master %s: Method = %q, want %s", old.PeerVersion, res.Method, method)
	}

	other := p
	other.PeerVersion = "8.4.3"
	res = callPreflight(t, inst.Host(), other)
	if c := wantCheck(t, res, "same_series", proto.CheckFail); !strings.Contains(c.Detail, "8.4") {
		t.Errorf("same_series detail = %q", c.Detail)
	}
}

// TestPreflightResyncTreatsWipeListAsNotLeftover: on a resync the
// databases the user agreed to drop are neither leftovers to confirm again
// nor foreign databases, even one the master no longer has.
func TestPreflightResyncTreatsWipeListAsNotLeftover(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE shop", "CREATE DATABASE crm", "CREATE DATABASE lama")
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"crm", "shop", "web"}

	// Without Resync the list changes nothing.
	p.WipeList = []string{"shop", "crm", "lama"}
	res := callPreflight(t, inst.Host(), p)
	wantCheck(t, res, "leftover", proto.CheckNeedsConfirm)
	wantCheck(t, res, "dedicated", proto.CheckFail)

	p.Resync = true
	res = callPreflight(t, inst.Host(), p)
	wantCheck(t, res, "dedicated", proto.CheckOK)
	c := wantCheck(t, res, "leftover", proto.CheckOK)
	for _, name := range []string{"crm", "lama", "shop"} {
		if !strings.Contains(c.Detail, name) {
			t.Errorf("leftover detail = %q, want it to name %s", c.Detail, name)
		}
	}
	if res.Worst != proto.CheckOK {
		t.Errorf("Worst = %q, want ok", res.Worst)
	}
}

// TestPreflightResyncAllowsCloneOnNonEmptyTarget: CLONE is chosen on a
// resync when every database is selected and every database on the target
// is on the wipe list; otherwise dump, as before.
func TestPreflightResyncAllowsCloneOnNonEmptyTarget(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE shop", "CREATE DATABASE crm")
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"crm", "shop"}
	p.WipeList = []string{"crm", "shop"}

	if res := callPreflight(t, inst.Host(), p); res.Method != "dump" {
		t.Errorf("not a resync: Method = %q, want dump", res.Method)
	}
	p.Resync = true
	if res := callPreflight(t, inst.Host(), p); res.Method != "clone" {
		t.Errorf("resync, all databases wiped: Method = %q, want clone", res.Method)
	}
	sub := p
	sub.Databases = []string{"shop"}
	if res := callPreflight(t, inst.Host(), sub); res.Method != "dump" {
		t.Errorf("resync, subset: Method = %q, want dump", res.Method)
	}
	part := p
	part.WipeList = []string{"shop"}
	if res := callPreflight(t, inst.Host(), part); res.Method != "dump" {
		t.Errorf("resync, crm not on the wipe list: Method = %q, want dump", res.Method)
	}
}

// TestPreflightResyncUnknownDatabaseStillLeftover: a database the user did
// not agree to drop still needs confirming (or is foreign) on a resync.
func TestPreflightResyncUnknownDatabaseStillLeftover(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE shop", "CREATE DATABASE crm", "CREATE DATABASE lain")
	p := replicaParams(t, inst)
	p.PeerDatabases = []string{"crm", "shop"}
	p.Resync = true
	p.WipeList = []string{"shop"}

	res := callPreflight(t, inst.Host(), p)
	c := wantCheck(t, res, "leftover", proto.CheckNeedsConfirm)
	if want := "database bernama sama dengan di master akan dibuang: crm"; c.Detail != want {
		t.Errorf("leftover detail = %q, want %q", c.Detail, want)
	}
	if c := wantCheck(t, res, "dedicated", proto.CheckFail); !strings.Contains(c.Detail, "(lain)") {
		t.Errorf("dedicated detail = %q", c.Detail)
	}
	if res.Method != "dump" {
		t.Errorf("Method = %q, want dump", res.Method)
	}

	// Names compare under the server's lower_case_table_names: exact with
	// 0, without case otherwise.
	f := mysql.PreflightFacts{
		Status:    proto.MySQLStatus{Version: "8.0.46", Series: "8.0", DataDir: "/var/lib/mysql"},
		Databases: []proto.DatabaseInfo{{Name: "shop"}},
		DiskFree:  100 * gib,
	}
	q := proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 3306, PeerVersion: "8.0.46",
		PeerDatabases: []string{"shop"}, Resync: true, WipeList: []string{"SHOP"}}
	wantCheck(t, mysql.EvaluatePreflight(q, f), "leftover", proto.CheckNeedsConfirm)
	f.Status.LowerCaseTableNames = 1
	res = mysql.EvaluatePreflight(q, f)
	wantCheck(t, res, "leftover", proto.CheckOK)
	if res.Method != "clone" {
		t.Errorf("lower_case_table_names=1: Method = %q, want clone", res.Method)
	}

	// An invalid name on the list is refused before it reaches SQL.
	bad := p
	bad.WipeList = []string{"shop`; DROP"}
	if r := dispatchPreflight(t, nil, bad); r.OK || r.Error == nil || r.Error.Code != proto.CodeBadParams {
		t.Errorf("bad wipe list: response = %+v, want bad_params", r)
	}
}

// TestPreflightDiskCountsReclaim: on a resync the replica's current data,
// which is dropped first, counts as free space.
func TestPreflightDiskCountsReclaim(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	p := replicaParams(t, inst)
	p.PeerDataBytes = 10 * gib
	p.ReclaimBytes = 2 * gib
	h := smallDisk{inst.Host(), 11 * gib} // 11 < 12 <= 11 + 2

	// Not a resync: ReclaimBytes is ignored.
	if c := wantCheck(t, callPreflight(t, h, p), "disk", proto.CheckFail); strings.Contains(c.Detail, " 2.00 GB") || strings.Contains(c.Detail, "replika") {
		t.Errorf("disk detail without resync = %q", c.Detail)
	}
	p.Resync = true
	if c := wantCheck(t, callPreflight(t, h, p), "disk", proto.CheckOK); !strings.Contains(c.Detail, "11.00 GB") ||
		!strings.Contains(c.Detail, " 2.00 GB") || !strings.Contains(c.Detail, "12.00 GB") {
		t.Errorf("disk detail = %q", c.Detail)
	}
	p.ReclaimBytes = gib / 2
	if c := wantCheck(t, callPreflight(t, h, p), "disk", proto.CheckFail); !strings.Contains(c.Detail, "0.50 GB") ||
		!strings.Contains(c.Detail, "12.00 GB") {
		t.Errorf("disk detail = %q", c.Detail)
	}

	// The sum saturates instead of wrapping around.
	f := mysql.PreflightFacts{Status: proto.MySQLStatus{Version: "8.0.46", Series: "8.0", DataDir: "/var/lib/mysql"},
		DiskFree: math.MaxUint64 - 1}
	q := proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 3306, PeerVersion: "8.0.46",
		PeerDataBytes: 10 * gib, Resync: true, ReclaimBytes: 10}
	wantCheck(t, mysql.EvaluatePreflight(q, f), "disk", proto.CheckOK)
}

// TestPreflightSeriesIsTheReleaseLine: a replica is refused a master of
// another release line, 9.0 beside 9.7 included; another patch of the same
// line passes.
func TestPreflightSeriesIsTheReleaseLine(t *testing.T) {
	for _, tc := range []struct {
		local, peer string
		same        bool
	}{
		{"9.7.4", "9.0.1", false},
		{"9.0.1", "9.7.4", false},
		{"9.7.4", "8.0.46", false},
		{"8.0.46", "9.7.4", false},
		{"9.7.4", "9.7.0", true},
		{"8.0.46", "8.0.36", true},
	} {
		f := mysql.PreflightFacts{Status: proto.MySQLStatus{Version: tc.local, DataDir: "/var/lib/mysql"}, DiskFree: 100 * gib}
		res := mysql.EvaluatePreflight(proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 3306,
			PeerVersion: tc.peer}, f)
		want := proto.CheckFail
		if tc.same {
			want = proto.CheckOK
		}
		if c := check(t, res, "same_series"); c.Status != want {
			t.Errorf("master %s, replica %s: same_series = %s (%s), want %s", tc.peer, tc.local, c.Status, c.Detail, want)
		}
		if !tc.same && res.Method != "" {
			t.Errorf("master %s, replica %s: Method = %q, want none", tc.peer, tc.local, res.Method)
		}
	}
}

func TestPreflightRejectsMariaDBVersion(t *testing.T) {
	for _, vc := range [][2]string{
		{"10.11.6-MariaDB-0ubuntu0.24.04.1", "Ubuntu 24.04"},
		{"10.11.6", "mariadb.org binary distribution"},
		{"8.0.36-28", "Percona Server (GPL), Release 28, Revision 47601f19"},
		{"5.7.44-log", "MySQL Community Server (GPL)"},
		{"8.0.25", "MySQL Community Server - GPL"},
	} {
		v := vc[0]
		for _, role := range []string{"master", "replica"} {
			// Facts that would fail most other checks: none of them may run.
			f := mysql.PreflightFacts{
				VersionComment: vc[1],
				Status:         proto.MySQLStatus{Version: v, BinlogFormat: "STATEMENT", BindAddress: "127.0.0.1", BinlogDumpThreads: 2},
				MissingGrants:  []string{"GRANT RELOAD ON *.* TO 'x'@'%'"},
				NonInnoDB:      []string{"a.b (MyISAM)"}, NonInnoDBCount: 1,
				Unreachable: errors.New("refused"),
				Databases:   []proto.DatabaseInfo{{Name: "lain"}},
			}
			p := proto.PreflightParams{Role: role, PeerHost: "10.0.0.1", PeerPort: 3306, PeerVersion: "8.0.46"}
			res := mysql.EvaluatePreflight(p, f)
			if got := checkIDs(res); !reflect.DeepEqual(got, []string{"version"}) {
				t.Fatalf("%s %s: checks = %v, want [version]", role, v, got)
			}
			c := res.Checks[0]
			if c.Status != proto.CheckFail || !strings.Contains(c.Detail, mysql.ErrUnsupported.Error()) || !strings.Contains(c.Detail, v) {
				t.Errorf("%s %s: version = %+v", role, v, c)
			}
			if res.Worst != proto.CheckFail || res.Method != "" {
				t.Errorf("%s %s: Worst = %q, Method = %q", role, v, res.Worst, res.Method)
			}
		}
	}
}

// TestPreflightRules covers rules that need states a single test server
// cannot easily reach (replicas attached, a non-GTID master with replicas).
func TestPreflightRules(t *testing.T) {
	healthy := func() mysql.PreflightFacts {
		return mysql.PreflightFacts{
			Status: proto.MySQLStatus{Version: "8.0.46", Series: "8.0", ServerID: 7, LogBin: true, GTIDMode: "ON",
				EnforceGTID: true, BinlogFormat: "ROW", BindAddress: "*", DataDir: "/var/lib/mysql"},
			ClonePlugin: "ACTIVE", DiskFree: 100 * gib,
		}
	}
	master := proto.PreflightParams{Role: "master"}

	f := healthy()
	f.Status.BinlogDumpThreads = 2
	res := mysql.EvaluatePreflight(master, f)
	if c := wantCheck(t, res, "existing_replication", proto.CheckWarn); !strings.Contains(c.Detail, "2") {
		t.Errorf("existing_replication detail = %q", c.Detail)
	}

	f.Status.GTIDMode, f.Status.EnforceGTID = "OFF", false
	res = mysql.EvaluatePreflight(master, f)
	if c := wantCheck(t, res, "existing_replication", proto.CheckFail); !strings.Contains(c.Detail, "menaikkan gtid_mode akan memutus replika lama yang belum GTID") {
		t.Errorf("existing_replication detail = %q", c.Detail)
	}
	wantCheck(t, res, "gtid_mode", proto.CheckWarn)
	wantCheck(t, res, "enforce_gtid_consistency", proto.CheckWarn)

	// The server itself replicating from elsewhere is a warning with GTID on,
	// and a failure when raising gtid_mode would break that replication.
	f = healthy()
	f.Status.Replica = &proto.ReplicaStatus{SourceHost: "10.0.0.9", SourcePort: 3306}
	res = mysql.EvaluatePreflight(master, f)
	if c := wantCheck(t, res, "existing_replication", proto.CheckWarn); !strings.Contains(c.Detail, "10.0.0.9:3306") {
		t.Errorf("existing_replication detail = %q", c.Detail)
	}
	f.Status.GTIDMode = "OFF"
	res = mysql.EvaluatePreflight(master, f)
	if c := wantCheck(t, res, "existing_replication", proto.CheckFail); !strings.Contains(c.Detail,
		"server ini sudah menjadi replika tanpa GTID; menaikkan gtid_mode akan memutus replikasinya") {
		t.Errorf("existing_replication detail = %q", c.Detail)
	}

	f = healthy()
	f.Status.LogBin = false
	f.SkipNetworking = true
	f.ClonePlugin = ""
	res = mysql.EvaluatePreflight(master, f)
	wantCheck(t, res, "log_bin", proto.CheckNeedsRestart)
	if c := wantCheck(t, res, "bind_address", proto.CheckNeedsRestart); c.FixConfig != "skip-networking=OFF" {
		t.Errorf("bind_address FixConfig = %q", c.FixConfig)
	}
	if c := wantCheck(t, res, "clone_plugin", proto.CheckWarn); !strings.Contains(c.Detail, "akan diaktifkan") {
		t.Errorf("clone_plugin detail = %q", c.Detail)
	}
	if res.Worst != proto.CheckNeedsRestart {
		t.Errorf("Worst = %q", res.Worst)
	}

	for _, bind := range []string{"127.0.0.1", "::1", "localhost", "127.0.0.1,::1"} {
		f = healthy()
		f.Status.BindAddress = bind
		wantCheck(t, mysql.EvaluatePreflight(master, f), "bind_address", proto.CheckNeedsRestart)
	}
	for _, bind := range []string{"*", "0.0.0.0", "::", "10.0.0.5", "127.0.0.1,10.0.0.5"} {
		f = healthy()
		f.Status.BindAddress = bind
		wantCheck(t, mysql.EvaluatePreflight(master, f), "bind_address", proto.CheckOK)
	}

	// A replica that is itself a source refuses; a patch mismatch before
	// 8.0.37 on either side means dump.
	replica := proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 3306, PeerVersion: "8.0.46"}
	f = healthy()
	f.Status.BinlogDumpThreads = 1
	res = mysql.EvaluatePreflight(replica, f)
	wantCheck(t, res, "not_master", proto.CheckFail)
	if res.Method != "clone" {
		t.Errorf("Method = %q", res.Method)
	}
	f = healthy()
	f.Status.Version = "8.0.30"
	res = mysql.EvaluatePreflight(replica, f)
	wantCheck(t, res, "clone_patch", proto.CheckWarn)
	if res.Method != "dump" {
		t.Errorf("Method = %q, want dump", res.Method)
	}
	f.Status.Version = "8.0.46"
	if res := mysql.EvaluatePreflight(replica, f); res.Method != "clone" {
		t.Errorf("same patch: Method = %q, want clone", res.Method)
	}
	// A master version that cannot be read or is another series: no method,
	// and clone_patch does not claim CLONE is possible.
	for peerVersion, detail := range map[string]string{"": "versi master tidak bisa dibaca", "8.4.3": "seri berbeda"} {
		p := replica
		p.PeerVersion = peerVersion
		res := mysql.EvaluatePreflight(p, f)
		wantCheck(t, res, "same_series", proto.CheckFail)
		if c := wantCheck(t, res, "clone_patch", proto.CheckWarn); c.Detail != detail {
			t.Errorf("peer %q: clone_patch detail = %q, want %q", peerVersion, c.Detail, detail)
		}
		if res.Method != "" || res.Worst != proto.CheckFail {
			t.Errorf("peer %q: Method = %q, Worst = %q", peerVersion, res.Method, res.Worst)
		}
	}
	// The same server as the master is refused; no method.
	self := replica
	self.PeerServerUUID = "3E11FA47-71CA-11E1-9E33-C80AA9429562"
	f.Status.ServerUUID = otherUUID
	res = mysql.EvaluatePreflight(self, f)
	wantCheck(t, res, "self_peer", proto.CheckFail)
	if res.Method != "" {
		t.Errorf("self as peer: Method = %q", res.Method)
	}
	// lower_case_table_names must match the master's when it is known.
	f = healthy()
	one, zero := 1, 0
	lctn := replica
	if res := mysql.EvaluatePreflight(lctn, f); slices.Contains(checkIDs(res), "lower_case_table_names") {
		t.Error("lower_case_table_names checked without the master's value")
	}
	lctn.PeerLowerCaseTableNames = &zero
	wantCheck(t, mysql.EvaluatePreflight(lctn, f), "lower_case_table_names", proto.CheckOK)
	lctn.PeerLowerCaseTableNames = &one
	res = mysql.EvaluatePreflight(lctn, f)
	if c := wantCheck(t, res, "lower_case_table_names", proto.CheckFail); !strings.Contains(c.Detail, "lower_case_table_names=1, server ini 0") ||
		!strings.Contains(c.Detail, "pasang ulang MySQL") {
		t.Errorf("lower_case_table_names detail = %q", c.Detail)
	}
	if res.Worst != proto.CheckFail {
		t.Errorf("lctn mismatch: Worst = %q", res.Worst)
	}
	// A target that already replicates from somewhere is named: the
	// snapshot step resets that replication.
	f = healthy()
	f.Status.Replica = &proto.ReplicaStatus{SourceHost: "10.9.9.9", SourcePort: 3307}
	if c := wantCheck(t, mysql.EvaluatePreflight(replica, f), "existing_replication", proto.CheckWarn); !strings.Contains(c.Detail, "10.9.9.9:3307") {
		t.Errorf("replica existing_replication detail = %q", c.Detail)
	}

	f.Status.ServerUUID = ""
	f.DiskErr = errors.New("statfs: no such file")
	if c := wantCheck(t, mysql.EvaluatePreflight(replica, f), "disk", proto.CheckFail); !strings.Contains(c.Detail, "statfs") {
		t.Errorf("disk detail = %q", c.Detail)
	}
}

func TestPreflightBadParams(t *testing.T) {
	for _, p := range []any{
		"not an object",
		proto.PreflightParams{Role: "primary"},
		proto.PreflightParams{Role: "replica", PeerPort: 3306, PeerVersion: "8.0.46"},
		proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 0, PeerVersion: "8.0.46"},
		proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1", PeerPort: 3306},
		proto.PreflightParams{Role: "master", Databases: []string{"shop`; DROP"}},
		proto.PreflightParams{Role: "master", ReplUser: "repl'@'%"},
		proto.PreflightParams{Role: "replica", PeerHost: "10.0.0.1 --x", PeerPort: 3306, PeerVersion: "8.0.46"},
		proto.PreflightParams{Role: "replica", PeerHost: "db:3306", PeerPort: 3306, PeerVersion: "8.0.46"},
	} {
		r := dispatchPreflight(t, nil, p)
		if r.OK || r.Error == nil || r.Error.Code != proto.CodeBadParams {
			t.Errorf("%+v: response = %+v / %+v, want bad_params", p, r, r.Error)
		}
	}
}

// The texts of the checks on a quarantined server (spec 5.8 T13, T14).
const (
	t13 = `Untuk tiap database itu jalankan di server ini: sudo dbpanel agent drop-database <nama> (perintah itu membuat cadangan dulu), lalu tekan "Ulangi dari tahap ini".`
	t14 = `akun %s belum punya semua hak yang dibutuhkan. Jalankan di server ini: sudo dbpanel agent grant-admin, lalu tekan "Ulangi dari tahap ini" pada pekerjaan di panel.`
)

// preflightPinned runs mysql.preflight on h through a driver whose role pin
// is role.
func preflightPinned(t *testing.T, h mysql.Host, role string, p proto.PreflightParams) proto.PreflightResult {
	t.Helper()
	r := newPinRig(t, h, pinDir(t, role, "10.0.0.1:3306"))
	resp := r.dispatch("mysql.preflight", p)
	if !resp.OK {
		t.Fatalf("mysql.preflight: %+v", resp.Error)
	}
	return decode[proto.PreflightResult](t, resp)
}

// TestDedicatedCheckPointsToCommandOnQuarantined: on a quarantined server
// the dedicated check ends with T13; on any other role it reads as before.
func TestDedicatedCheckPointsToCommandOnQuarantined(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "CREATE DATABASE lain")
	p := replicaParams(t, inst)
	const before = "server ini masih berisi database lain (lain); versi ini hanya mendukung server replika khusus"
	c := wantCheck(t, preflightPinned(t, inst.Host(), "quarantined", p), "dedicated", proto.CheckFail)
	if want := before + ". " + t13; c.Detail != want {
		t.Errorf("quarantined: detail = %q\nwant %q", c.Detail, want)
	}
	for _, role := range []string{"master", "replica", "unassigned"} {
		c := wantCheck(t, preflightPinned(t, inst.Host(), role, p), "dedicated", proto.CheckFail)
		if c.Detail != before {
			t.Errorf("%s: detail = %q, want %q", role, c.Detail, before)
		}
	}
}

// TestGrantsCheckOnQuarantinedHasNoFixSQL: on a quarantined server an
// account that lacks privileges gets T14 and no GRANT statements, for
// either role; on another role the check reads as before, with them.
func TestGrantsCheckOnQuarantinedHasNoFixSQL(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst),
		"CREATE USER 'limited'@'%' IDENTIFIED BY 'pw-1'", "GRANT SELECT ON *.* TO 'limited'@'%'")
	h := inst.HostWith(&memCreds{proto.ConnectParams{User: "limited", Password: "pw-1", Host: "127.0.0.1", Port: inst.Port}})
	for _, role := range []string{"master", "replica"} {
		p := proto.PreflightParams{Role: role}
		if role == "replica" {
			p.PeerHost, p.PeerPort, p.PeerVersion = "127.0.0.1", inst.Port, "8.0.46"
		}
		c := wantCheck(t, preflightPinned(t, h, "quarantined", p), "grants", proto.CheckFail)
		if want := fmt.Sprintf(t14, "limited@%"); c.Detail != want || len(c.FixSQL) != 0 {
			t.Errorf("%s on a quarantined server: detail %q, FixSQL %q\nwant %q and none", role, c.Detail, c.FixSQL, want)
		}
		c = wantCheck(t, preflightPinned(t, h, "master", p), "grants", proto.CheckFail)
		if len(c.FixSQL) == 0 || strings.Contains(c.Detail, "grant-admin") {
			t.Errorf("%s on a master: detail %q, FixSQL %q; want the GRANT statements", role, c.Detail, c.FixSQL)
		}
	}
}

// lockHalfway is the clause P190, P210 and P211 share (R138, N2-2): what
// to run when the root session stops half-way or drops.
const lockHalfway = "Catat dulu dua nilai yang dijawab pernyataan pertama (SELECT @@global.read_only, " +
	"@@global.super_read_only): nilai pertama untuk read_only, nilai kedua untuk super_read_only. Bila satu pernyataan " +
	"gagal di tengah jalan, tetap jalankan dua pernyataan terakhir di sesi yang sama. Bila sesinya terputus, kembalikan " +
	"kedua nilai yang dicatat itu sebagai root di sesi baru: SET GLOBAL super_read_only = <nilai kedua>; SET GLOBAL " +
	"read_only = <nilai pertama>. Bila yang dicatat 0 lalu 1, super_read_only berakhir 0, dan itu tidak apa-apa: " +
	"aplikasi tetap bisa menulis seperti sebelumnya"

// lockSessionText is the root session as P190 and P211 write it.
const lockSessionText = "SELECT @@global.read_only, @@global.super_read_only; SET SESSION sql_log_bin = 0; SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = " +
	"@@global.super_read_only; SET GLOBAL super_read_only = OFF; pernyataan GRANT itu; SET GLOBAL super_read_only = " +
	"@dbpanel_sro; SET GLOBAL read_only = @dbpanel_ro"

// p210 and p211 are the grants check's texts on a server locked
// read-only for everyone (read_only and super_read_only ON) and on one
// whose flags cannot be read.
const (
	p210 = "akun %s belum punya semua hak yang dibutuhkan. Server ini terkunci baca-saja (read_only dan super_read_only ON), " +
		"jadi GRANT biasa ditolak MySQL (galat 1290): jalankan pernyataan berikut di server ini sebagai root MySQL, semuanya " +
		"dalam satu sesi (SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, dan dua pernyataan terakhir " +
		"mengembalikan kunci seperti semula), lalu periksa ulang. " + lockHalfway
	p211 = "akun %s belum punya semua hak yang dibutuhkan; jalankan perintah GRANT berikut sebagai root lalu periksa ulang. " +
		"Kunci baca-saja server ini tidak bisa dibaca (%v): bila MySQL menolak GRANT itu dengan galat 1290 (super_read_only), " +
		"jalankan dalam satu sesi root: " + lockSessionText + ". " + lockHalfway
	grantsPlain = "akun %s belum punya semua hak yang dibutuhkan; jalankan perintah GRANT berikut sebagai root lalu periksa ulang"
)

// TestGrantsFixFollowsReadOnlyLock (R134, R138): the grants check's fix
// is true for the flags the server reads: the recipe only from (ON,ON),
// where root's plain GRANT is refused (TestGrantsFourFlagStatesRealMysqld);
// the plain GRANT from (ON,OFF), (OFF,OFF) and (OFF,ON); either flag
// unread, the plain GRANT with what to do on error 1290.
func TestGrantsFixFollowsReadOnlyLock(t *testing.T) {
	missing := []string{"GRANT SYSTEM_VARIABLES_ADMIN ON *.* TO 'adm'@'localhost'", "GRANT USAGE ON *.* TO 'adm'@'localhost' WITH GRANT OPTION"}
	base := mysql.PreflightFacts{Status: proto.MySQLStatus{Version: "8.0.46"}, Account: "adm@localhost", MissingGrants: missing}
	p := proto.PreflightParams{Role: "master"}
	wantSQL := append(append([]string{"SELECT @@global.read_only, @@global.super_read_only", "SET SESSION sql_log_bin = 0",
		"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
		"SET GLOBAL super_read_only = OFF"}, missing...),
		"SET GLOBAL super_read_only = @dbpanel_sro", "SET GLOBAL read_only = @dbpanel_ro")
	for _, s := range fourLockStates {
		f := base
		f.ReadOnly, f.SuperReadOnly = s.ro, s.sro
		c := wantCheck(t, mysql.EvaluatePreflight(p, f), "grants", proto.CheckFail)
		detail, sql := fmt.Sprintf(grantsPlain, "adm@localhost"), missing
		if s.ro && s.sro {
			detail, sql = fmt.Sprintf(p210, "adm@localhost"), wantSQL
		}
		if c.Detail != detail || !reflect.DeepEqual(c.FixSQL, sql) {
			t.Errorf("%s:\n detail %q\nFixSQL %q\nwant %q\n%q", s, c.Detail, c.FixSQL, detail, sql)
		}
	}

	unread := base
	unread.LockErr = errors.New("Error 2013: Lost connection")
	c := wantCheck(t, mysql.EvaluatePreflight(p, unread), "grants", proto.CheckFail)
	if c.Detail != fmt.Sprintf(p211, "adm@localhost", unread.LockErr) || !reflect.DeepEqual(c.FixSQL, missing) {
		t.Errorf("lock unread:\n detail %q\nwant   %q\nFixSQL %q", c.Detail, fmt.Sprintf(p211, "adm@localhost", unread.LockErr), c.FixSQL)
	}
}

// TestGrantsFixRunsOnLockedReplica (R134): on a real replica locked
// read-only, the printed FixSQL run as root in one session gives the
// account its privileges, leaves super_read_only ON and gtid_executed as
// it was; the preflight then passes the grants check.
func TestGrantsFixRunsOnLockedReplica(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	execAll(t, root, "CREATE USER 'limited'@'%' IDENTIFIED BY 'pw-1'", "GRANT SELECT ON *.* TO 'limited'@'%'",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	h := inst.HostWith(&memCreds{proto.ConnectParams{User: "limited", Password: "pw-1", Host: "127.0.0.1", Port: inst.Port}})
	p := proto.PreflightParams{Role: "replica", PeerHost: "127.0.0.1", PeerPort: inst.Port, PeerVersion: "8.0.46"}
	c := wantCheck(t, callPreflight(t, h, p), "grants", proto.CheckFail)
	if c.Detail != fmt.Sprintf(p210, "limited@%") || len(c.FixSQL) < 3 || c.FixSQL[0] != "SELECT @@global.read_only, @@global.super_read_only" {
		t.Fatalf("locked replica: detail %q, FixSQL %q", c.Detail, c.FixSQL)
	}
	// R137: nothing in them forces the lock ON; the last puts back what
	// the second saved.
	if slices.Contains(c.FixSQL, "SET GLOBAL super_read_only = ON") ||
		c.FixSQL[len(c.FixSQL)-1] != "SET GLOBAL read_only = @dbpanel_ro" {
		t.Errorf("FixSQL %q forces the lock or does not restore it", c.FixSQL)
	}
	before := gtidExecuted(t, root)
	conn, err := root.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range c.FixSQL {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	conn.Close()
	if after := gtidExecuted(t, root); after != before {
		t.Errorf("gtid_executed %q -> %q", before, after)
	}
	if sro, ro := readOnly(t, root); !sro || !ro {
		t.Errorf("after the fix: super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
	wantCheck(t, callPreflight(t, h, p), "grants", proto.CheckOK)
}

// TestGrantsLockRestoreSequenceRealMysqld (D0c fix round 2, R137)
// measures the sequence that saves the lock in the session and puts it
// back: (a) on a locked server the privilege is granted, both flags stay
// ON and gtid_executed is unchanged; (b) on a server with both flags OFF
// both stay OFF; (c) read_only after the OFF and after the restore; (d) a
// session dropped after the OFF. Since fix round 3 (R138) both flags are
// saved and put back, super_read_only first.
func TestGrantsLockRestoreSequenceRealMysqld(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	ctx := context.Background()
	for i, locked := range []bool{true, false} {
		user := fmt.Sprintf("seq%d", i)
		flag := map[bool]string{true: "ON", false: "OFF"}[locked]
		execAll(t, root, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF",
			"CREATE USER '"+user+"'@'%' IDENTIFIED BY 'pw-1'",
			"SET PERSIST read_only = "+flag, "SET PERSIST super_read_only = "+flag)
		before := gtidExecuted(t, root)
		conn, err := root.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readRO := func(what string) {
			var sro, ro string
			if err := conn.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err != nil {
				t.Fatal(err)
			}
			t.Logf("locked=%v %s: super_read_only=%s read_only=%s", locked, what, sro, ro)
		}
		readRO("before")
		for _, q := range []string{"SET SESSION sql_log_bin = 0",
			"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
			"SET GLOBAL super_read_only = OFF", "GRANT SYSTEM_VARIABLES_ADMIN ON *.* TO '" + user + "'@'%'",
			"SET GLOBAL super_read_only = @dbpanel_sro", "SET GLOBAL read_only = @dbpanel_ro"} {
			_, err := conn.ExecContext(ctx, q)
			t.Logf("locked=%v %s -> err %v", locked, q, err)
			if err != nil {
				t.Fatalf("%s refused: %v", q, err)
			}
			if q == "SET GLOBAL super_read_only = OFF" {
				readRO("after OFF")
			}
		}
		readRO("after the restore")
		conn.Close()
		if after := gtidExecuted(t, root); after != before {
			t.Errorf("locked=%v: gtid_executed %q -> %q", locked, before, after)
		}
		if sro, ro := readOnly(t, root); sro != locked || ro != locked {
			t.Errorf("locked=%v: after: super_read_only=%v read_only=%v; want both %v", locked, sro, ro, locked)
		}
		var n int
		if err := root.QueryRow(`SELECT COUNT(*) FROM mysql.global_grants WHERE USER = ? AND PRIV = 'SYSTEM_VARIABLES_ADMIN'`,
			user).Scan(&n); err != nil || n != 1 {
			t.Errorf("locked=%v: privilege rows %d, %v; want 1", locked, n, err)
		}
		// (d) the session dropped after the OFF: the saved value is gone;
		// read_only still tells a locked server from an unlocked one, and
		// the last statement in a new session sets nothing.
		c1, err := root.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
			"SET GLOBAL super_read_only = OFF"} {
			if _, err := c1.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		c1.Raw(func(any) error { return driver.ErrBadConn }) // drop it
		c1.Close()
		c2, err := root.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c2.ExecContext(ctx, "SET GLOBAL super_read_only = @dbpanel_sro")
		_, err2 := c2.ExecContext(ctx, "SET GLOBAL read_only = @dbpanel_ro")
		t.Logf("locked=%v (d) the last two statements in a new session -> err %v; %v", locked, err, err2)
		if err2 == nil {
			t.Errorf("locked=%v (d): SET GLOBAL read_only = NULL accepted", locked)
		}
		c2.Close()
		sro, ro := readOnly(t, root)
		t.Logf("locked=%v (d) after a dropped session: super_read_only=%v read_only=%v", locked, sro, ro)
		if err == nil || sro || ro != locked {
			t.Errorf("locked=%v (d): err %v, super_read_only=%v read_only=%v; want an error, OFF, read_only %v", locked, err, sro, ro, locked)
		}
		execAll(t, root, "SET GLOBAL super_read_only = "+flag)
	}
}

// lockState is one (read_only, super_read_only) start state.
type lockState struct{ ro, sro bool }

func (s lockState) String() string {
	on := map[bool]string{true: "ON", false: "OFF"}
	return "(" + on[s.ro] + "," + on[s.sro] + ")"
}

// fourLockStates are the four start states; (OFF,ON) is reached as a
// promoted master reaches it: an option file with super_read_only=ON, a
// stored read_only=OFF, then a MySQL start (TestRestartReadOnlyMeasured).
var fourLockStates = []lockState{{true, true}, {true, false}, {false, false}, {false, true}}

// enterLockState puts inst in s, with base its first option file.
func enterLockState(t *testing.T, inst *testmysql.Instance, root *sql.DB, base []byte, s lockState) {
	t.Helper()
	execAll(t, root, "RESET PERSIST IF EXISTS read_only", "RESET PERSIST IF EXISTS super_read_only")
	if s == (lockState{false, true}) {
		setOptionFlags(t, inst, base, mysql.FlagValues{SuperReadOnly: "ON"})
		execAll(t, root, "SET PERSIST_ONLY read_only = OFF")
		inst.Restart(t)
		setOptionFlags(t, inst, base, mysql.FlagValues{})
	} else {
		execAll(t, root, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
		if s.ro {
			execAll(t, root, "SET GLOBAL read_only = ON")
		}
		if s.sro {
			execAll(t, root, "SET GLOBAL super_read_only = ON")
		}
	}
	if sro, ro := readOnly(t, root); sro != s.sro || ro != s.ro {
		t.Fatalf("state %s not reached: read_only=%v super_read_only=%v", s, ro, sro)
	}
}

// appWrites reports whether an ordinary account (no SUPER, no
// CONNECTION_ADMIN) can write, and the error when it cannot.
func appWrites(t *testing.T, app *sql.DB, id int) error {
	t.Helper()
	_, err := app.Exec("INSERT INTO toko.t VALUES (?)", id)
	return err
}

// runSession runs qs as root in one session; it stops at the first error.
func runSession(t *testing.T, root *sql.DB, qs []string) error {
	t.Helper()
	conn, err := root.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range qs {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

// TestGrantsFourFlagStatesRealMysqld (D0c fix round 3, R138) measures,
// from each of the four (read_only, super_read_only) start states: (i)
// root's plain GRANT, accepted or refused; (ii) the recipe that saves
// both flags and puts both back (super_read_only first, then read_only):
// the flags after it, whether an ordinary account writes before and
// after, gtid_executed unchanged.
func TestGrantsFourFlagStatesRealMysqld(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	base, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	root := rootDB(t, inst)
	execAll(t, root, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)",
		"CREATE USER 'app'@'localhost'", "GRANT INSERT ON toko.* TO 'app'@'localhost'",
		"CREATE USER 'fs0'@'localhost'", "CREATE USER 'fs1'@'localhost'", "CREATE USER 'fs2'@'localhost'",
		"CREATE USER 'fs3'@'localhost'")
	app := accountDB(t, inst, "app")
	recipe := func(grant string) []string {
		return []string{"SET SESSION sql_log_bin = 0",
			"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
			"SET GLOBAL super_read_only = OFF", grant,
			"SET GLOBAL super_read_only = @dbpanel_sro", "SET GLOBAL read_only = @dbpanel_ro"}
	}
	for i, s := range fourLockStates {
		u := fmt.Sprintf("fs%d", i)
		enterLockState(t, inst, root, base, s)
		before := appWrites(t, app, 100+i)
		// (i) root's plain GRANT.
		_, plain := root.Exec("GRANT SELECT ON toko.* TO '" + u + "'@'localhost'")
		enterLockState(t, inst, root, base, s) // as it was, whatever the GRANT did
		// (ii) the recipe.
		gtid := gtidExecuted(t, root)
		rerr := runSession(t, root, recipe("GRANT SYSTEM_VARIABLES_ADMIN ON *.* TO '"+u+"'@'localhost'"))
		gtidSame := gtidExecuted(t, root) == gtid
		sro, ro := readOnly(t, root)
		after := appWrites(t, app, 200+i)
		t.Logf("%s: plain GRANT -> %v | recipe -> %v; after: read_only=%v super_read_only=%v | app writes before: %v, after: %v | gtid unchanged: %v",
			s, plain, rerr, ro, sro, before, after, gtidSame)
		if rerr != nil {
			t.Errorf("%s: the recipe refused: %v", s, rerr)
		}
		if (before == nil) != (after == nil) {
			t.Errorf("%s: an application wrote before: %v, after: %v", s, before == nil, after == nil)
		}
		if s.ro && s.sro && (!ro || !sro) {
			t.Errorf("%s: a server locked for everyone is not locked again", s)
		}
		// Measured: root's plain GRANT is refused (1290) only from
		// (ON,ON); the recipe puts both flags back exactly except from
		// (OFF,ON), which ends (OFF,OFF) (setting read_only OFF turns
		// super_read_only OFF), applications writing as before.
		if wantRefused := s.ro && s.sro; (plain != nil) != wantRefused {
			t.Errorf("%s: plain GRANT -> %v; want refused %v", s, plain, wantRefused)
		}
		wantEnd := s
		if s == (lockState{false, true}) {
			wantEnd = lockState{false, false}
		}
		if (lockState{ro, sro}) != wantEnd {
			t.Errorf("%s: ends %s; want %s", s, lockState{ro, sro}, wantEnd)
		}
		if !gtidSame {
			t.Errorf("%s: gtid_executed changed", s)
		}
	}
}

// TestGrantsFixFromWritableSuperLockedState (R138) runs the grants check
// end to end from (read_only OFF, super_read_only ON), the state a
// promoted master reaches with a replica's super_read_only=ON in its
// option file: the preflight gives the plain GRANT, root runs the printed
// statements, an ordinary account still writes, and the check passes.
func TestGrantsFixFromWritableSuperLockedState(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	base, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	root := rootDB(t, inst)
	execAll(t, root, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)",
		"CREATE USER 'app'@'localhost'", "GRANT INSERT ON toko.* TO 'app'@'localhost'",
		"CREATE USER 'limited'@'%' IDENTIFIED BY 'pw-1'", "GRANT SELECT ON *.* TO 'limited'@'%'")
	enterLockState(t, inst, root, base, lockState{false, true})
	app := accountDB(t, inst, "app")
	if err := appWrites(t, app, 1); err != nil {
		t.Fatalf("before: the application cannot write: %v", err)
	}
	h := inst.HostWith(&memCreds{proto.ConnectParams{User: "limited", Password: "pw-1", Host: "127.0.0.1", Port: inst.Port}})
	p := proto.PreflightParams{Role: "master"}
	c := wantCheck(t, callPreflight(t, h, p), "grants", proto.CheckFail)
	if c.Detail != fmt.Sprintf(grantsPlain, "limited@%") || slices.ContainsFunc(c.FixSQL, func(q string) bool {
		return strings.Contains(q, "read_only")
	}) {
		t.Fatalf("(OFF,ON): detail %q, FixSQL %q; want the plain GRANT", c.Detail, c.FixSQL)
	}
	if err := runSession(t, root, c.FixSQL); err != nil {
		t.Fatalf("the printed statements: %v", err)
	}
	if err := appWrites(t, app, 2); err != nil {
		t.Errorf("after: the application cannot write: %v", err)
	}
	if sro, ro := readOnly(t, root); ro || !sro {
		t.Errorf("after: read_only=%v super_read_only=%v; want as before (OFF,ON)", ro, sro)
	}
	wantCheck(t, callPreflight(t, h, p), "grants", proto.CheckOK)
}

// droppedAdvice is what the texts tell root to run in a new session after
// the recipe's session dropped (R139): the two values the recipe's first
// statement answered, super_read_only first, then read_only. Round 3's
// advice (read_only 1 -> SET GLOBAL super_read_only = ON, else nothing)
// failed this test from (ON,OFF) and from (OFF,ON).
func droppedAdvice(noted lockState) []string {
	v := map[bool]string{true: "1", false: "0"}
	return []string{"SET GLOBAL super_read_only = " + v[noted.sro], "SET GLOBAL read_only = " + v[noted.ro]}
}

// TestGrantsDroppedSessionAdviceRealMysqld (D0c fix round 4, R139): from
// each of the four start states the recipe's session is dropped after
// SET GLOBAL super_read_only = OFF and, separately, between the two
// restores; the advised statements then run in a new root session. An
// ordinary account writes exactly what it could before, the noted state
// comes back (from (OFF,ON): (OFF,OFF), applications writing as before),
// and gtid_executed is unchanged.
func TestGrantsDroppedSessionAdviceRealMysqld(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	base, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	root := rootDB(t, inst)
	execAll(t, root, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)",
		"CREATE USER 'app'@'localhost'", "GRANT INSERT ON toko.* TO 'app'@'localhost'")
	app := accountDB(t, inst, "app")
	ctx := context.Background()
	id := 1000
	for _, s := range fourLockStates {
		for _, dropAfter := range []string{"SET GLOBAL super_read_only = OFF", "SET GLOBAL super_read_only = @dbpanel_sro"} {
			enterLockState(t, inst, root, base, s)
			id++
			before := appWrites(t, app, id)
			gtid := gtidExecuted(t, root)
			conn, err := root.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var noted lockState
			if err := conn.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&noted.ro, &noted.sro); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{"SET SESSION sql_log_bin = 0",
				"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
				"SET GLOBAL super_read_only = OFF", "GRANT SELECT ON toko.* TO 'app'@'localhost'",
				"SET GLOBAL super_read_only = @dbpanel_sro"} {
				if _, err := conn.ExecContext(ctx, q); err != nil {
					t.Fatalf("%s: %s: %v", s, q, err)
				}
				if q == dropAfter {
					break
				}
			}
			conn.Raw(func(any) error { return driver.ErrBadConn }) // the session drops
			conn.Close()
			advice := droppedAdvice(noted)
			if err := runSession(t, root, advice); err != nil {
				t.Fatalf("%s: advice: %v", s, err)
			}
			gtidSame := gtidExecuted(t, root) == gtid
			sro, ro := readOnly(t, root)
			id++
			after := appWrites(t, app, id)
			end := lockState{ro, sro}
			t.Logf("%s, dropped after %q: noted %s, advice %q -> ends %s | app writes before: %v, after: %v | gtid unchanged: %v",
				s, dropAfter, noted, advice, end, before == nil, after == nil, gtidSame)
			if (before == nil) != (after == nil) {
				t.Errorf("%s, dropped after %q: an application wrote before: %v, after: %v", s, dropAfter, before == nil, after == nil)
			}
			wantEnd := s
			if s == (lockState{false, true}) {
				wantEnd = lockState{false, false}
			}
			if end != wantEnd {
				t.Errorf("%s, dropped after %q: ends %s; want %s", s, dropAfter, end, wantEnd)
			}
			if !gtidSame {
				t.Errorf("%s, dropped after %q: gtid_executed changed", s, dropAfter)
			}
		}
	}
}

// p289 is the grants check's text on a pinned replica whose root GRANT is
// accepted (flags not both ON): the statements run out of the binary log.
const p289 = "akun %s belum punya semua hak yang dibutuhkan; jalankan pernyataan berikut sebagai root, semuanya dalam satu sesi " +
	"(SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik replika ini sendiri), " +
	"lalu periksa ulang"

// TestGrantsFixOnPinnedReplicaStaysOutOfBinlog (deferred D0c): on a server
// pinned replica the plain GRANT (read_only ON, super_read_only OFF, as in
// the other states where root's GRANT is accepted) runs with
// sql_log_bin = 0, so it does not become a transaction of the replica's
// own that a later promote comparison reads as own writes. Other pins keep
// the plain statements.
func TestGrantsFixOnPinnedReplicaStaysOutOfBinlog(t *testing.T) {
	missing := []string{"GRANT SYSTEM_VARIABLES_ADMIN ON *.* TO 'adm'@'localhost'", "GRANT USAGE ON *.* TO 'adm'@'localhost' WITH GRANT OPTION"}
	base := mysql.PreflightFacts{Status: proto.MySQLStatus{Version: "8.0.46"}, Account: "adm@localhost", MissingGrants: missing}
	p := proto.PreflightParams{Role: "master"}
	for _, s := range fourLockStates {
		if s.ro && s.sro {
			continue
		}
		f := base
		f.ReadOnly, f.SuperReadOnly = s.ro, s.sro
		f.PinnedReplica = true
		c := wantCheck(t, mysql.EvaluatePreflight(p, f), "grants", proto.CheckFail)
		want := append([]string{"SET SESSION sql_log_bin = 0"}, missing...)
		if c.Detail != fmt.Sprintf(p289, "adm@localhost") || !reflect.DeepEqual(c.FixSQL, want) {
			t.Errorf("%s on a pinned replica:\n detail %q\nFixSQL %q\nwant %q\n%q", s, c.Detail, c.FixSQL, fmt.Sprintf(p289, "adm@localhost"), want)
		}
	}
}

// TestPreflightReportsClientCertAccounts: a master preflight says which
// accounts would make the certificate install refuse; an unreadable
// mysql.user is a failure, never "no such accounts".
func TestPreflightReportsClientCertAccounts(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	p := proto.PreflightParams{Role: "master", ReplUser: "dbpanel_cek"}
	first := callPreflight(t, inst.Host(), p)
	if got := first.ClientCertRefusal; got != "" {
		t.Errorf("without such an account: %q", got)
	}
	if !first.ServedCertCheck {
		t.Error("preflight does not say the agent can check the served certificate")
	}
	execAll(t, root, "CREATE USER 'aplikasi'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE X509")
	if got := callPreflight(t, inst.Host(), p).ClientCertRefusal; !strings.Contains(got, "akun aplikasi@% "+proto.PhraseClientCertAccounts) {
		t.Errorf("foreign ssl_ca and a REQUIRE X509 account: %q", got)
	}

	// The same server with an admin that cannot read mysql.user.
	execAll(t, root, "SET GLOBAL partial_revokes = ON",
		"CREATE USER 'adm'@'%' IDENTIFIED BY 'pw-adm-1'",
		"GRANT ALL PRIVILEGES ON *.* TO 'adm'@'%' WITH GRANT OPTION",
		"REVOKE SELECT ON mysql.* FROM 'adm'@'%'")
	h := inst.HostWith(&memCreds{proto.ConnectParams{User: "adm", Password: "pw-adm-1", Host: "127.0.0.1", Port: inst.Port}})
	if r := dispatchPreflight(t, h, proto.PreflightParams{Role: "master"}); r.OK {
		t.Errorf("unreadable mysql.user: %s", r.Result)
	} else if !strings.Contains(r.Error.Message, "bersertifikat klien") {
		t.Errorf("unreadable mysql.user: %+v", r.Error)
	}

	// With the panel's CA as ssl_ca the install would go on.
	execAll(t, root, "DROP USER 'aplikasi'@'%'")
	installCert(t, inst, testMySQLCA(t))
	execAll(t, root, "CREATE USER 'aplikasi'@'%' IDENTIFIED BY 'Rahasia-123' REQUIRE X509")
	if got := callPreflight(t, inst.Host(), p).ClientCertRefusal; got != "" {
		t.Errorf("with the panel's CA: %q", got)
	}
}
