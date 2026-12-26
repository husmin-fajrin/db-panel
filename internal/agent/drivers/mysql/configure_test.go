package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// gtidOff starts an instance the way a fresh distro MySQL runs: no GTID.
var gtidOff = []string{"--gtid-mode=OFF", "--enforce-gtid-consistency=OFF"}

// dispatch runs cmd through a registry holding a driver over h.
func dispatch(t *testing.T, h mysql.Host, cmd string, params any) proto.Response {
	t.Helper()
	reg := commands.NewRegistry()
	(&mysql.Driver{Host: h}).Register(reg)
	raw, err := json.Marshal(verified(t, h, params))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: raw})
}

// decode fails the test unless r is OK and unmarshals its result into T.
func decode[T any](t *testing.T, r proto.Response) T {
	t.Helper()
	var v T
	if !r.OK {
		t.Fatalf("response = %+v", r.Error)
	}
	if err := json.Unmarshal(r.Result, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func configure(t *testing.T, h mysql.Host, p proto.ConfigureParams) proto.ConfigureResult {
	t.Helper()
	return decode[proto.ConfigureResult](t, dispatch(t, h, "mysql.configure", p))
}

func status(t *testing.T, h mysql.Host) proto.MySQLStatus {
	t.Helper()
	db, err := h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := mysql.Status(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func variable(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var n, v string
	if err := db.QueryRow("SHOW GLOBAL VARIABLES LIKE '"+name+"'").Scan(&n, &v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

func TestRenderConfig(t *testing.T) {
	fresh := mysql.BinlogBlock{LogBin: "binlog", ExpireSeconds: "604800"}
	master := mysql.RenderConfig("master", 1234, false, fresh)
	want := "[mysqld]\nlog_bin=binlog\nbinlog_expire_logs_seconds=604800\ngtid_mode=ON\nenforce_gtid_consistency=ON\n" +
		"server_id=1234\nbinlog_format=ROW\n"
	if master != want {
		t.Errorf("master config =\n%s\nwant\n%s", master, want)
	}
	if got := mysql.RenderConfig("master", 1234, true, fresh); got != want+"bind_address=0.0.0.0\n" {
		t.Errorf("master config with bindAll =\n%s", got)
	}
	replica := mysql.RenderConfig("replica", 99, false, fresh)
	want = "[mysqld]\nlog_bin=binlog\nbinlog_expire_logs_seconds=604800\ngtid_mode=ON\nenforce_gtid_consistency=ON\n" +
		"server_id=99\nbinlog_format=ROW\nread_only=ON\nsuper_read_only=ON\nrelay_log=relay\nlog_replica_updates=ON\n"
	if replica != want {
		t.Errorf("replica config =\n%s\nwant\n%s", replica, want)
	}
	// A server that already logs keeps its base name and its retention.
	kept := mysql.RenderConfig("master", 7, false, mysql.BinlogBlock{LogBin: "/www/server/data/mysql-bin"})
	if want := "[mysqld]\nlog_bin=/www/server/data/mysql-bin\ngtid_mode=ON\nenforce_gtid_consistency=ON\n" +
		"server_id=7\nbinlog_format=ROW\n"; kept != want {
		t.Errorf("config keeping the binlog =\n%s\nwant\n%s", kept, want)
	}
}

func TestTLSAvailable(t *testing.T) {
	for _, c := range []struct {
		have      string
		known     bool
		tls, cert string
		want      bool
	}{
		{"YES", true, "TLSv1.2,TLSv1.3", "server-cert.pem", true},
		{"DISABLED", true, "TLSv1.2", "server-cert.pem", false},
		{"", false, "TLSv1.2,TLSv1.3", "server-cert.pem", true}, // 8.4: have_ssl is gone
		{"", false, "TLSv1.2", "", false},
		{"", false, "", "server-cert.pem", false},
	} {
		if got := mysql.TLSAvailable(c.have, c.known, c.tls, c.cert); got != c.want {
			t.Errorf("TLSAvailable(%q, %v, %q, %q) = %v, want %v", c.have, c.known, c.tls, c.cert, got, c.want)
		}
	}
}

func TestRestartReasons(t *testing.T) {
	healthy := proto.MySQLStatus{LogBin: true, BindAddress: "*"}
	if got := mysql.RestartReasons("master", healthy); len(got) != 0 {
		t.Errorf("healthy master: %v", got)
	}
	got := mysql.RestartReasons("master", proto.MySQLStatus{LogBin: false, BindAddress: "127.0.0.1"})
	if len(got) != 2 || !strings.Contains(got[0], "log_bin masih OFF") || !strings.Contains(got[1], "bind-address hanya localhost") {
		t.Errorf("master reasons = %q", got)
	}
	if got := mysql.RestartReasons("master", proto.MySQLStatus{LogBin: true, BindAddress: "127.0.0.1,::1"}); len(got) != 1 {
		t.Errorf("loopback-only bind: %q", got)
	}
	if got := mysql.RestartReasons("replica", healthy); len(got) != 1 {
		t.Errorf("replica reasons = %q, want one", got)
	}
}

func TestParseOptionsAndNotInEffect(t *testing.T) {
	want := mysql.ParseOptions("[mysqld]\n# comment\nlog-bin=binlog\nserver_id = 7\nsuper_read_only=ON\nrelay_log=relay\nskip_name_resolve\n")
	if !reflect.DeepEqual(want, map[string]string{
		"log_bin": "binlog", "server_id": "7", "super_read_only": "ON", "relay_log": "relay", "skip_name_resolve": "ON",
	}) {
		t.Fatalf("ParseOptions = %v", want)
	}
	have := map[string]string{"log_bin": "ON", "server_id": "7", "super_read_only": "1", "relay_log": "relay", "skip_name_resolve": "ON"}
	if got := mysql.NotInEffect(want, have); len(got) != 0 {
		t.Errorf("all in effect, got %q", got)
	}
	have["super_read_only"] = "OFF"
	have["log_bin"] = "OFF"
	delete(have, "relay_log")
	got := mysql.NotInEffect(want, have)
	// relay_log is not a variable of this server: not checked.
	if strings.Join(got, "; ") != "log_bin=OFF (diminta ON); super_read_only=OFF (diminta ON)" {
		t.Errorf("NotInEffect = %q", got)
	}
}

func TestConfigureMasterSetsGTIDAndWritesBlock(t *testing.T) {
	// aaPanel-like: its own binary log name and retention, MIXED format.
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: append([]string{"binlog-format=MIXED", "log-bin=mysql-bin",
		"binlog-expire-logs-seconds=86400"}, gtidOff...)})
	h := inst.Host()
	root, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}

	res := configure(t, h, proto.ConfigureParams{Role: "master", GTID: true, EnableClone: true})
	st := status(t, h)
	if st.GTIDMode != "ON" || !st.EnforceGTID || st.BinlogFormat != "ROW" {
		t.Errorf("after configure: gtid_mode=%s enforce=%v binlog_format=%s", st.GTIDMode, st.EnforceGTID, st.BinlogFormat)
	}
	// A server_id other than the default is kept.
	if res.ServerID != inst.ServerID || st.ServerID != inst.ServerID {
		t.Errorf("ServerID = %d (server %d), want %d", res.ServerID, st.ServerID, inst.ServerID)
	}
	wantApplied := []string{"binlog_format=ROW", "enforce_gtid_consistency=ON", "gtid_mode=OFF_PERMISSIVE",
		"gtid_mode=ON_PERMISSIVE", "gtid_mode=ON", "plugin clone"}
	if !reflect.DeepEqual(res.Applied, wantApplied) {
		t.Errorf("Applied = %q, want %q", res.Applied, wantApplied)
	}
	// The harness binds 127.0.0.1: a master must listen beyond loopback.
	if !res.NeedsRestart || len(res.RestartReasons) != 1 || !strings.Contains(res.RestartReasons[0], "bind-address") {
		t.Errorf("NeedsRestart = %v %q", res.NeedsRestart, res.RestartReasons)
	}
	var plugin string
	if err := root.QueryRow("SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'clone'").Scan(&plugin); err != nil || plugin != "ACTIVE" {
		t.Errorf("clone plugin = %q, %v", plugin, err)
	}
	// Online changes survive a restart through mysqld-auto.cnf.
	var persisted int
	if err := root.QueryRow(`SELECT COUNT(*) FROM performance_schema.persisted_variables
		WHERE VARIABLE_NAME IN ('gtid_mode', 'enforce_gtid_consistency', 'binlog_format')`).Scan(&persisted); err != nil || persisted != 3 {
		t.Errorf("persisted variables = %d, %v", persisted, err)
	}

	if res.ConfigPath != inst.ConfigFile {
		t.Errorf("ConfigPath = %q, want %q", res.ConfigPath, inst.ConfigFile)
	}
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	// The binary log keeps its name and retention: no stranded mysql-bin.*
	// files and no changed expiry at the next restart.
	base := filepath.Join(inst.DataDir, "mysql-bin")
	block := "# BEGIN dbpanel\n" + mysql.RenderConfig("master", inst.ServerID, true, mysql.BinlogBlock{LogBin: base}) + "# END dbpanel\n"
	if !strings.HasSuffix(string(cnf), block) {
		t.Errorf("my.cnf does not end with the block:\n%s", cnf)
	}
	if err := h.ValidateConfig(context.Background()); err != nil {
		t.Errorf("ValidateConfig: %v", err)
	}

	// A second run changes nothing online; an explicit server_id is applied.
	res = configure(t, h, proto.ConfigureParams{Role: "master", ServerID: 4242, GTID: true, EnableClone: true})
	if !reflect.DeepEqual(res.Applied, []string{"server_id=4242"}) || res.ServerID != 4242 {
		t.Errorf("second run: Applied = %q, ServerID = %d", res.Applied, res.ServerID)
	}
	if got := variable(t, root, "server_id"); got != "4242" {
		t.Errorf("server_id = %s", got)
	}
	root.Close() // before its connections die in the restart below

	// A config mysqld refuses is rolled back.
	before, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	r := dispatch(t, invalidConfig{h}, "mysql.configure", proto.ConfigureParams{Role: "replica"})
	if r.OK || !strings.Contains(r.Error.Message, "tidak valid") {
		t.Fatalf("configure with invalid config = %+v", r)
	}
	after, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("config not restored:\n%s", after)
	}

	// After the restart the master listens beyond loopback, and configuring
	// again keeps the line that makes it do so.
	decode[proto.RestartResult](t, dispatch(t, h, "mysql.restart", struct{}{}))
	if st := status(t, h); st.BindAddress != "0.0.0.0" || st.ServerID != 4242 {
		t.Errorf("after restart: bind_address=%s server_id=%d", st.BindAddress, st.ServerID)
	}
	root, err = sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if v := variable(t, root, "log_bin_basename"); v != base {
		t.Errorf("log_bin_basename after restart = %s, want %s", v, base)
	}
	if v := variable(t, root, "binlog_expire_logs_seconds"); v != "86400" {
		t.Errorf("binlog_expire_logs_seconds after restart = %s, want the server's own 86400", v)
	}
	root.Close()
	res = configure(t, h, proto.ConfigureParams{Role: "master", GTID: true, EnableClone: true})
	if res.NeedsRestart || len(res.Applied) != 0 || res.ServerID != 4242 {
		t.Errorf("after restart: NeedsRestart=%v %q Applied=%q ServerID=%d", res.NeedsRestart, res.RestartReasons, res.Applied, res.ServerID)
	}
	if cnf, err := os.ReadFile(inst.ConfigFile); err != nil || !strings.Contains(string(cnf), "bind_address=0.0.0.0\n") {
		t.Errorf("bind_address line dropped (%v):\n%s", err, cnf)
	}
}

// invalidConfig is a Host whose mysqld refuses every config.
type invalidConfig struct{ mysql.Host }

func (invalidConfig) ValidateConfig(context.Context) error {
	return errors.New("konfigurasi MySQL tidak valid: unknown variable")
}

func TestConfigureRefusesDisabledClonePlugin(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"plugin-load-add=mysql_clone.so", "clone=OFF"}})
	root := rootDB(t, inst)
	var plugin string
	if err := root.QueryRow("SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'clone'").Scan(&plugin); err != nil || plugin != "DISABLED" {
		t.Fatalf("clone plugin = %q, %v; want DISABLED", plugin, err)
	}
	r := dispatch(t, inst.Host(), "mysql.configure", proto.ConfigureParams{Role: "master", EnableClone: true})
	if r.OK || !strings.Contains(r.Error.Message, "plugin clone terpasang tetapi tidak aktif (status DISABLED)") {
		t.Errorf("configure with a disabled clone plugin = %+v", r)
	}
}

func TestConfigureReportsRestartWhenLogBinOff(t *testing.T) {
	// server_id 1 is the default: configure picks a new one.
	inst := testmysql.Start(t, testmysql.Options{ServerID: 1, ExtraArgs: append([]string{"skip-log-bin", "bind-address=0.0.0.0"}, gtidOff...)})
	h := inst.Host()

	res := configure(t, h, proto.ConfigureParams{Role: "master"})
	if !res.NeedsRestart || len(res.RestartReasons) != 1 || !strings.Contains(res.RestartReasons[0], "log_bin masih OFF") {
		t.Errorf("NeedsRestart = %v %q", res.NeedsRestart, res.RestartReasons)
	}
	if res.ServerID < 2 || res.ServerID == 1 {
		t.Errorf("ServerID = %d, want a new one", res.ServerID)
	}
	st := status(t, h)
	if st.ServerID != res.ServerID {
		t.Errorf("server_id = %d, want %d", st.ServerID, res.ServerID)
	}
	// GTID not requested: gtid_mode is left for the restart.
	if st.GTIDMode != "OFF" {
		t.Errorf("gtid_mode = %s, want OFF", st.GTIDMode)
	}
	if !reflect.DeepEqual(res.Applied, []string{"server_id=" + strconv.FormatUint(uint64(res.ServerID), 10)}) {
		t.Errorf("Applied = %q", res.Applied)
	}
	// The binary log is off: the block turns it on under dbpanel's name.
	if cnf, err := os.ReadFile(inst.ConfigFile); err != nil || !strings.Contains(string(cnf), "\nlog_bin=binlog\n") {
		t.Errorf("block without log_bin=binlog (%v):\n%s", err, cnf)
	}
}

func TestRestartAppliesReplicaConfig(t *testing.T) {
	// Binary logs that never expire get dbpanel's seven days.
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: append([]string{"binlog-expire-logs-seconds=0"}, gtidOff...)})
	h := inst.Host()

	res := configure(t, h, proto.ConfigureParams{Role: "replica", GTID: true})
	if !res.NeedsRestart || len(res.RestartReasons) == 0 {
		t.Errorf("replica must restart: %v %q", res.NeedsRestart, res.RestartReasons)
	}
	if st := status(t, h); st.SuperReadOnly {
		t.Fatal("super_read_only already ON before the restart")
	}

	rr := decode[proto.RestartResult](t, dispatch(t, h, "mysql.restart", struct{}{}))
	if rr.TookMs <= 0 {
		t.Errorf("TookMs = %d", rr.TookMs)
	}
	st := status(t, h)
	if !st.ReadOnly || !st.SuperReadOnly || !st.LogBin || st.GTIDMode != "ON" || !st.EnforceGTID || st.ServerID != res.ServerID {
		t.Errorf("after restart: %+v", st)
	}
	root, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	if v := variable(t, root, "log_replica_updates"); v != "ON" {
		t.Errorf("log_replica_updates = %s", v)
	}
	if v := variable(t, root, "binlog_expire_logs_seconds"); v != "604800" {
		t.Errorf("binlog_expire_logs_seconds = %s", v)
	}
	root.Close() // before its connection dies in the next restart

	// read_only off is persisted and overrides the block on the next
	// restart: mysql.restart names what is not in effect.
	if r := dispatch(t, h, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !r.OK {
		t.Fatalf("setReadOnly off: %+v", r.Error)
	}
	if st := status(t, h); st.ReadOnly || st.SuperReadOnly {
		t.Errorf("after setReadOnly off: read_only=%v super_read_only=%v", st.ReadOnly, st.SuperReadOnly)
	}
	r := dispatch(t, h, "mysql.restart", struct{}{})
	if r.OK || !strings.Contains(r.Error.Message, "read_only=OFF (diminta ON); super_read_only=OFF (diminta ON)") {
		t.Errorf("restart with persisted read_only off = %+v", r)
	}

	if r := dispatch(t, h, "mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !r.OK {
		t.Fatalf("setReadOnly on: %+v", r.Error)
	}
	if st := status(t, h); !st.ReadOnly || !st.SuperReadOnly {
		t.Errorf("after setReadOnly on: read_only=%v super_read_only=%v", st.ReadOnly, st.SuperReadOnly)
	}
}

// TestConfigureInstallsClonePluginUnderSuperReadOnly: a target an earlier
// attempt left super_read_only still gets the clone plugin; read-only is
// lifted for INSTALL PLUGIN only and is on again afterwards.
func TestConfigureInstallsClonePluginUnderSuperReadOnly(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"read-only=ON", "super-read-only=ON"}})
	h := inst.Host()
	if st := status(t, h); !st.SuperReadOnly {
		t.Fatal("super_read_only is off before configure")
	}
	res := configure(t, h, proto.ConfigureParams{Role: "replica", EnableClone: true, GTID: true})
	if !slices.Contains(res.Applied, "plugin clone") {
		t.Errorf("Applied = %q, want the clone plugin installed", res.Applied)
	}
	if st := status(t, h); !st.SuperReadOnly || !st.ReadOnly {
		t.Errorf("after configure: read_only=%v super_read_only=%v, want both on", st.ReadOnly, st.SuperReadOnly)
	}
}

// agentStatements is every statement in inst's general log (log_output
// TABLE) that names read_only or super_read_only, or installs a plugin,
// excluding reads (SELECT, SHOW).
func agentStatements(t *testing.T, inst *testmysql.Instance) []string {
	t.Helper()
	var out []string
	withDB(t, inst, func(db *sql.DB) {
		rows, err := db.Query(`SELECT CONVERT(argument USING utf8mb4) FROM mysql.general_log WHERE command_type = 'Query'
			AND (argument LIKE '%read_only%' OR argument LIKE '%INSTALL PLUGIN%') AND argument NOT LIKE 'SELECT%' AND argument NOT LIKE 'SHOW%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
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
	})
	return out
}

// lockedMasterForConfigure is a pinned master with both read-only flags
// ON and stored, no clone plugin, and the general log on (TABLE), cleared.
func lockedMasterForConfigure(t *testing.T) (*testmysql.Instance, *pinRig, string) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "master", "")
	r := newPinRig(t, inst.Host(), dir)
	withDB(t, inst, func(db *sql.DB) {
		var plugin string
		if err := db.QueryRow("SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'clone'").Scan(&plugin); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("clone plugin before configure = %q, %v; want none", plugin, err)
		}
		execAll(t, db, "SET GLOBAL log_output = 'TABLE'", "TRUNCATE TABLE mysql.general_log",
			"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON", "SET GLOBAL general_log = ON")
	})
	return inst, r, dir
}

// TestConfigureDoesNotLiftReadOnlyUnderPromoteLock (rider R45): while a
// promote lock stands (a planned promotion's, lock-master's, or a lock
// file that cannot be read), mysql.configure with the clone plugin not
// ACTIVE refuses with the lock's text: it never sends a statement that
// changes read_only or super_read_only, nor INSTALL PLUGIN; both flags
// stay ON, running and stored.
func TestConfigureDoesNotLiftReadOnlyUnderPromoteLock(t *testing.T) {
	inst, r, dir := lockedMasterForConfigure(t)
	deadline := time.Now().Add(time.Hour)
	for _, c := range []struct {
		name, want string
		lock       func()
	}{
		{"planned promotion", configureLockedText, func() {
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: "10.9.9.9:3306", Deadline: deadline}); err != nil {
				t.Fatal(err)
			}
		}},
		{"lock-master", p55, func() {
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: deadline}); err != nil {
				t.Fatal(err)
			}
		}},
		{"unreadable lock file", "kunci promosi tidak bisa dibaca", func() {
			if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{bukan json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		c.lock()
		resp := r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master", EnableClone: true, GTID: true})
		if resp.OK || !strings.Contains(resp.Error.Message, c.want) {
			t.Errorf("%s: configure = %+v; want refused with %q", c.name, resp, c.want)
		}
		wantFlags(t, inst, c.name, runFlags{RO: true, SRO: true})
		if got := agentStatements(t, inst); len(got) != 0 {
			t.Errorf("%s: statements sent = %q; want none changing read-only and no INSTALL PLUGIN", c.name, got)
		}
		withDB(t, inst, func(db *sql.DB) {
			var plugin string
			if err := db.QueryRow("SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'clone'").Scan(&plugin); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("%s: clone plugin = %q, %v; want not installed", c.name, plugin, err)
			}
		})
	}
}

// configureLockedText is the refusal of mysql.configure's clone step
// under a promote lock.
const configureLockedText = "server ini sedang dikunci untuk promote; plugin clone tidak dipasang selama itu supaya server tetap " +
	"tidak bisa ditulis. Jalankan lagi sesudah promote selesai atau kuncinya dibuka"

// TestConfigureLiftsAsBeforeWithoutPromoteLock (rider R45): without a
// promote lock mysql.configure lifts super_read_only around INSTALL
// PLUGIN as before, and both flags are ON again afterwards, running and
// stored.
func TestConfigureLiftsAsBeforeWithoutPromoteLock(t *testing.T) {
	inst, r, _ := lockedMasterForConfigure(t)
	res := decode[proto.ConfigureResult](t, r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master", EnableClone: true, GTID: true}))
	if !slices.Contains(res.Applied, "plugin clone") {
		t.Errorf("Applied = %q, want the clone plugin installed", res.Applied)
	}
	wantFlags(t, inst, "after configure", runFlags{RO: true, SRO: true})
	got := strings.Join(agentStatements(t, inst), "\n")
	for _, want := range []string{"SET GLOBAL super_read_only = OFF", "INSTALL PLUGIN clone", "SET GLOBAL super_read_only = ON"} {
		if !strings.Contains(got, want) {
			t.Errorf("statements sent = %q; want %q among them", got, want)
		}
	}
}

// p42 is P42 (not in the spec), word for word: mysql.configure's refusal
// to lift read-only for the clone plugin on a master whose promote lock
// file cannot be read; %v is the cause.
const p42 = "kunci promosi tidak bisa dibaca (%v); plugin clone tidak dipasang dan keadaan baca-saja server ini tidak diubah. " +
	"Bila tidak ada promote yang sedang berjalan, buka di server ini: sudo dbpanel agent unlock-master"

// TestConfigureLockUnreadableTextP42 (Task 20 M1): on a pinned master
// whose promote lock file cannot be read, configureMayLift refuses with
// P42 in full, the read's error as its cause. unlock-master, which P42
// names, runs only on a master: on a server pinned otherwise the refusal
// names no command.
func TestConfigureLockUnreadableTextP42(t *testing.T) {
	for _, role := range []string{"master", "replica"} {
		dir := pinDir(t, role, "")
		if role == "replica" {
			dir = pinDir(t, role, "127.0.0.1:3306")
		}
		if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{bukan json"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := newPinRig(t, nil, dir)
		_, _, cause := r.d.Pins().ReadLock()
		if cause == nil {
			t.Fatal("ReadLock read the broken lock file")
		}
		release, err := r.d.ConfigureMayLift()
		if err == nil {
			release()
			t.Fatalf("%s: configureMayLift allowed the lift with an unreadable lock file", role)
		}
		if role == "master" {
			if want := fmt.Sprintf(p42, cause); err.Error() != want {
				t.Errorf("master: refusal = %q\nwant %q", err, want)
			}
			continue
		}
		if !strings.Contains(err.Error(), "kunci promosi tidak bisa dibaca") || strings.Contains(err.Error(), "unlock-master") {
			t.Errorf("%s: refusal = %q; want the unreadable lock said, and no unlock-master", role, err)
		}
	}
}

// p55 is P55, word for word: mysql.configure's refusal to lift read-only
// for the clone plugin under a lock-master lock, where unlock-master opens
// it (a server pinned master or unassigned).
const p55 = "server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa " +
	"ditulis. Jalankan lagi sesudah kuncinya dibuka di server ini: sudo dbpanel agent unlock-master"

// p100 is P100 (not in the spec, changed by M1): the same refusal on a
// server pinned replica or quarantined, where unlock-master removes the lock
// file after asking and does not open MySQL. It names no role.
const p100 = "server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa " +
	"ditulis. Hapus kunci itu di server ini dengan sudo dbpanel agent unlock-master (di server yang dipin replika atau " +
	"dikarantina perintah itu bertanya dulu, hanya menghapus berkas kunci, dan tidak membuka MySQL), lalu ulangi"

// TestConfigureLockedVariants (Task 25b TX10): configureMayLift's refusal
// under a standing lock, in full, in every state that reaches it: a
// planned promotion's lock keeps its text; a lock-master lock is P55 where
// unlock-master opens it (master, unassigned) and P100 where it does not
// (replica, quarantined).
func TestConfigureLockedVariants(t *testing.T) {
	const src = "10.0.0.1:3306"
	for _, c := range []struct {
		name, role, source, candidate, want string
	}{
		{"promote lock on a master", "master", "", "10.9.9.9:3306", configureLockedText},
		{"lock-master on a master", "master", "", mysql.CLILockCandidate, p55},
		{"lock-master on an unassigned server", "", "", mysql.CLILockCandidate, p55},
		{"lock-master on a replica", "replica", src, mysql.CLILockCandidate, p100},
		{"lock-master on a quarantined server", "quarantined", src, mysql.CLILockCandidate, p100},
		// A candidate's lock on a server pinned otherwise: TestConfigureStaleLockTextP177.
	} {
		r := newPinRig(t, nil, pinDir(t, c.role, c.source))
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: c.candidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		release, err := r.d.ConfigureMayLift()
		if err == nil {
			release()
			t.Errorf("%s: configureMayLift allowed the lift", c.name)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, err, c.want)
		}
	}
}

// TestConfigureStaleLockTextP177 (R113, N-6): under a candidate's promote
// lock left from when the server was a master, mysql.configure's refusal
// to lift read-only for the clone plugin is P177 with the role on a
// server pinned replica, quarantined or unassigned, naming unlock-master,
// which removes that lock there after asking; a master keeps the refusal
// of a standing promotion's lock.
func TestConfigureStaleLockTextP177(t *testing.T) {
	const src = "10.0.0.1:3306"
	for _, c := range []struct {
		role, source, pinned, want string
	}{
		{"replica", src, "replica", fmt.Sprintf(p177, "replica")},
		{"quarantined", src, "quarantined", fmt.Sprintf(p177, "quarantined")},
		{"", "", "unassigned", fmt.Sprintf(p177, "unassigned")},
		{"master", "", "master", configureLockedText},
	} {
		r := newPinRig(t, nil, pinDir(t, c.role, c.source))
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: "10.9.9.9:3306", Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		release, err := r.d.ConfigureMayLift()
		if err == nil {
			release()
			t.Errorf("%s: configureMayLift allowed the lift", c.pinned)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.pinned, err, c.want)
		}
	}
}

// p379 is P379 (review o3): the refusal under a lock-master lock when the
// pins cannot be read, where unlock-master refuses. Argument: the pins'
// read error.
const p379 = "server ini dikunci dengan lock-master, tetapi pin peran server ini tidak bisa dibaca (%v); plugin clone " +
	"tidak dipasang selama itu supaya server tetap tidak bisa ditulis. sudo dbpanel agent unlock-master menolak kunci ini " +
	"sampai pin itu bisa dibaca lagi. Perbaiki dulu berkas pin itu (untuk isi yang tidak valid, keterangan di dalam " +
	"kurung menyebut perintahnya), lalu jalankan sudo dbpanel agent unlock-master di server ini, dan ulangi"

// TestConfigureCLILockUnreadablePinsP379 (review o3): with a lock-master
// lock and pins that cannot be read (a role file or a source file that is
// not valid), the refusal is P379 with the read's error, not P55, which
// names an unlock-master that refuses there.
func TestConfigureCLILockUnreadablePinsP379(t *testing.T) {
	for _, c := range []struct{ name, role, source string }{
		{"role file not valid", "bukan-peran", ""},
		{"source file not valid", "replica", "bukan sumber"},
	} {
		r := newPinRig(t, nil, pinDir(t, c.role, c.source))
		p := r.d.Pins()
		if err := p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		_, perr := p.RoleErr()
		if perr == nil {
			t.Fatalf("%s: pins read; the case needs pins that cannot be read", c.name)
		}
		release, err := r.d.ConfigureMayLift()
		if err == nil {
			release()
			t.Errorf("%s: configureMayLift allowed the lift", c.name)
			continue
		}
		if want := fmt.Sprintf(p379, perr); err.Error() != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, err, want)
		}
	}
}
