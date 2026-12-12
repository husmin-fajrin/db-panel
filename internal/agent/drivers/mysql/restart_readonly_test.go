package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The rule's table (restartReadOnly), one row per stored pair over each
// option-file pair, from TestRestartReadOnlyMeasured on mysqld 8.0.46
// (which extends Task 15's premis-1..4 and its two questions): true when
// MySQL starts with read_only or super_read_only ON. Columns: stored
// read_only/super_read_only -/-, -/ON, -/OFF, ON/-, ON/ON, ON/OFF,
// OFF/-, OFF/ON, OFF/OFF ("-": not stored).
//
// Two rows differ from the plan's first rule ("a flag is ON at start when
// its stored value is ON, or when it is not stored and the option file
// says ON"):
//   - an option file's super_read_only=ON also turns read_only ON at
//     start (whatever its read_only line says), and a stored
//     super_read_only=OFF does not turn it off again: stored -/OFF over
//     option file -/ON or OFF/ON starts ON/OFF;
//   - stored OFF/ON starts ON/ON when read_only was stored first and
//     OFF/OFF when super_read_only was: persisted_variables does not say
//     which, so the table, the rule with the order not known, answers
//     true (the repair stores OFF/OFF, which clears it); the report reads
//     the order from mysqld-auto.cnf (TestNoFalseT20WhenSuperStoredFirst).
//
// Stored OFF/- over an option file's super_read_only=ON starts with
// read_only OFF and super_read_only ON: a flag is ON, so true.
var ruleTable = []struct {
	of   mysql.FlagValues
	want [9]bool
}{
	{mysql.FlagValues{}, [9]bool{false, true, false, true, true, true, false, true, false}},
	{mysql.FlagValues{ReadOnly: "ON", SuperReadOnly: "ON"}, [9]bool{true, true, true, true, true, true, true, true, false}},
	{mysql.FlagValues{ReadOnly: "ON"}, [9]bool{true, true, true, true, true, true, false, true, false}},
	{mysql.FlagValues{SuperReadOnly: "ON"}, [9]bool{true, true, true, true, true, true, true, true, false}},
	{mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "ON"}, [9]bool{true, true, true, true, true, true, true, true, false}},
}

// ruleStored are the stored pairs of ruleTable's columns, in order.
var ruleStored = [9]mysql.FlagValues{{}, {SuperReadOnly: "ON"}, {SuperReadOnly: "OFF"}, {ReadOnly: "ON"},
	{ReadOnly: "ON", SuperReadOnly: "ON"}, {ReadOnly: "ON", SuperReadOnly: "OFF"}, {ReadOnly: "OFF"},
	{ReadOnly: "OFF", SuperReadOnly: "ON"}, {ReadOnly: "OFF", SuperReadOnly: "OFF"}}

// ruleWant is ruleTable's answer for stored over of.
func ruleWant(t *testing.T, stored, of mysql.FlagValues) bool {
	t.Helper()
	for _, row := range ruleTable {
		if row.of != of {
			continue
		}
		for i, p := range ruleStored {
			if p == stored {
				return row.want[i]
			}
		}
	}
	t.Fatalf("no row for stored %s over option file %s", fv(stored), fv(of))
	return false
}

// TestRestartReadOnlyRule holds restartReadOnly to ruleTable, and to
// the plan's named rows.
func TestRestartReadOnlyRule(t *testing.T) {
	for _, row := range ruleTable {
		for i, stored := range ruleStored {
			if got := mysql.RestartReadOnly(stored, row.of); got != row.want[i] {
				t.Errorf("restartReadOnly(stored %s, option file %s) = %v, want %v", fv(stored), fv(row.of), got, row.want[i])
			}
		}
	}
	onOn := mysql.FlagValues{ReadOnly: "ON", SuperReadOnly: "ON"}
	for _, c := range []struct {
		name       string
		stored, of mysql.FlagValues
		want       bool
	}{
		{"stored read_only=ON only", mysql.FlagValues{ReadOnly: "ON"}, mysql.FlagValues{}, true},
		// Measured: starts read_only OFF, super_read_only ON.
		{"stored read_only=OFF only over option file ON/ON", mysql.FlagValues{ReadOnly: "OFF"}, onOn, true},
		{"stored OFF/OFF over option file ON/ON", mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "OFF"}, onOn, false},
		{"nothing stored, no option file", mysql.FlagValues{}, mysql.FlagValues{}, false},
		// read_only OFF with super_read_only ON, stored or in the option
		// file: classified explicitly.
		{"stored OFF/ON, no option file", mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "ON"}, mysql.FlagValues{}, true},
		{"nothing stored over option file OFF/ON", mysql.FlagValues{}, mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "ON"}, true},
		{"stored OFF/OFF over option file OFF/ON", mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "OFF"},
			mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "ON"}, false},
	} {
		if got := mysql.RestartReadOnly(c.stored, c.of); got != c.want {
			t.Errorf("%s: restartReadOnly = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestOptionFlagValue: what one --print-defaults argument says about a
// flag, as mysqld reads boolean options.
func TestOptionFlagValue(t *testing.T) {
	for arg, want := range map[string]string{
		"--read_only=ON":               "ON",
		"--read-only=1":                "ON",
		"--read_only=true":             "ON",
		"--read_only":                  "ON",
		"--enable-read-only":           "ON",
		"--loose-read-only=ON":         "ON",
		"--read_only=OFF":              "OFF",
		"--read_only=0":                "OFF",
		"--skip-read-only":             "OFF",
		"--disable-super-read-only":    "OFF",
		"--loose-skip-super_read_only": "OFF",
		"--super_read_only=FALSE":      "OFF",
		// A value mysqld would not take counts as ON: a warning that is
		// wrong is cleared by the repair, a missing one is not.
		"--read_only=perhaps": "ON",
		// maximum- sets a limit, not the value.
		"--maximum-read_only=OFF": "",
	} {
		if got := mysql.OptionFlagValue(arg); got != want {
			t.Errorf("OptionFlagValue(%q) = %q, want %q", arg, got, want)
		}
	}
}

// fv spells a FlagValues pair for a log line: "-" when not set.
func fv(v mysql.FlagValues) string { return orDash(v.ReadOnly) + "/" + orDash(v.SuperReadOnly) }

// setOptionFlags makes inst's option file its first content base plus
// the lines of of (none for ""), read at the next start. A plain option
// file for measuring what mysqld does, not dbpanel's managed block.
func setOptionFlags(t *testing.T, inst *testmysql.Instance, base []byte, of mysql.FlagValues) {
	t.Helper()
	var b strings.Builder
	b.Write(base)
	if of.ReadOnly != "" {
		b.WriteString("read_only=" + of.ReadOnly + "\n")
	}
	if of.SuperReadOnly != "" {
		b.WriteString("super_read_only=" + of.SuperReadOnly + "\n")
	}
	if err := os.WriteFile(inst.ConfigFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// measuredCase is one combination of stored and option-file values
// measured on mysqld: srFirst stores super_read_only before read_only.
type measuredCase struct {
	persisted, of mysql.FlagValues
	srFirst       bool
}

// persistStmts stores c.persisted with SET PERSIST_ONLY (the running
// values are not touched: the restart decides them), in c's order.
func (c measuredCase) persistStmts() []string {
	ro := "SET PERSIST_ONLY read_only = " + c.persisted.ReadOnly
	sro := "SET PERSIST_ONLY super_read_only = " + c.persisted.SuperReadOnly
	var qs []string
	switch {
	case c.persisted.ReadOnly != "" && c.persisted.SuperReadOnly != "" && c.srFirst:
		qs = []string{sro, ro}
	case c.persisted.ReadOnly != "" && c.persisted.SuperReadOnly != "":
		qs = []string{ro, sro}
	case c.persisted.ReadOnly != "":
		qs = []string{ro}
	case c.persisted.SuperReadOnly != "":
		qs = []string{sro}
	}
	return qs
}

func (c measuredCase) String() string {
	s := "persisted " + fv(c.persisted) + ", option file " + fv(c.of)
	if c.persisted.ReadOnly != "" && c.persisted.SuperReadOnly != "" {
		if c.srFirst {
			s += " (super_read_only stored first)"
		} else {
			s += " (read_only stored first)"
		}
	}
	return s
}

// measuredCases: every stored pair over each option-file pair a server
// can carry, one mysqld restart each. Stored OFF/ON is measured in both
// orders: it starts ON/ON with read_only stored first and OFF/OFF with
// super_read_only stored first. The other pairs with both flags stored
// (ON/ON, ON/OFF, OFF/OFF) are measured with read_only stored first only:
// when both orders were measured on 8.0.46, each of these started with
// the same flags in either order over every option file, and the order
// cannot change them (only read_only=OFF
// turns super_read_only off, and only super_read_only=ON turns read_only
// on, so the order matters only for OFF/ON).
func measuredCases() []measuredCase {
	vals := []string{"", "ON", "OFF"}
	ofs := []mysql.FlagValues{{}, {ReadOnly: "ON", SuperReadOnly: "ON"}, {ReadOnly: "ON"}, {SuperReadOnly: "ON"},
		{ReadOnly: "OFF", SuperReadOnly: "ON"}}
	var cs []measuredCase
	for _, of := range ofs {
		for _, ro := range vals {
			for _, sro := range vals {
				p := mysql.FlagValues{ReadOnly: ro, SuperReadOnly: sro}
				cs = append(cs, measuredCase{persisted: p, of: of})
				if ro == "OFF" && sro == "ON" {
					cs = append(cs, measuredCase{persisted: p, of: of, srFirst: true})
				}
			}
		}
	}
	return cs
}

// TestRestartReadOnlyMeasured measures on mysqld, for every case of
// measuredCases, whether MySQL starts with read_only or super_read_only
// ON, and holds restartReadOnly to it. It extends Task 15's table
// (TestReadOnlyAcrossRestart: premis-1..4 and the two questions) to the
// combinations that table has no row for.
func TestRestartReadOnlyMeasured(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	logVersion(t, inst)
	base, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range measuredCases() {
		setOptionFlags(t, inst, base, c.of)
		execOn(t, inst, append([]string{"RESET PERSIST IF EXISTS read_only", "RESET PERSIST IF EXISTS super_read_only"},
			c.persistStmts()...)...)
		s := restartAndRead(t, inst)
		if s.PersistedRO != c.persisted.ReadOnly || s.PersistedSRO != c.persisted.SuperReadOnly {
			t.Fatalf("%s: persisted_variables %s/%s after the restart", c, orDash(s.PersistedRO), orDash(s.PersistedSRO))
		}
		measured := s.RO || s.SRO
		t.Logf("measured: %s -> starts %s", c, s.running())
		// Stored OFF/ON with super_read_only stored first starts OFF/OFF;
		// ruleTable is the rule with the order not known, which answers
		// true there.
		orderUnseen := c.persisted == offOn && c.srFirst
		if want := ruleWant(t, c.persisted, c.of); want != measured && !(orderUnseen && want) {
			t.Errorf("ruleTable says %v for %s, but mysqld starts %s", want, c, s.running())
		}
		// The order as the report reads it from mysqld-auto.cnf.
		stored := c.persisted
		if c.persisted == offOn {
			if first := mysql.SuperStoredFirst(inst.DataDir, c.persisted); first != c.srFirst {
				t.Errorf("%s: SuperStoredFirst = %v, want %v", c, first, c.srFirst)
			}
			if c.srFirst {
				stored = mysql.StoredSuperFirst(stored)
			}
		}
		if got := mysql.RestartReadOnly(stored, c.of); got != measured {
			t.Errorf("restartReadOnly(%s) = %v, but mysqld starts %s", c, got, s.running())
		}
	}
}

// oldUnlock are the three statements an unlock sent before Task 16: the
// stored read_only=ON stays.
var oldUnlock = []string{"RESET PERSIST IF EXISTS super_read_only", "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF"}

// reportRig is inst with the driver of an agent whose pins are in dir,
// reporting health with root's account.
func reportRig(t *testing.T, inst *testmysql.Instance, dir string) *pinRig {
	t.Helper()
	r := newPinRig(t, inst.Host(), dir)
	r.d.Creds = &memCreds{p: proto.ConnectParams{User: "root"}}
	return r
}

// report is one health snapshot of d; MySQL must answer (a monitor
// connection from before a restart is dropped by the first, failed one).
func report(t *testing.T, d *mysql.Driver) proto.HealthSnapshot {
	t.Helper()
	s := d.Snapshot(context.Background())
	if !s.MySQLOK {
		s = d.Snapshot(context.Background())
	}
	if !s.MySQLOK {
		t.Fatalf("snapshot: MySQL does not answer: %s", s.MySQLError)
	}
	return s
}

// wantRestartReadOnly fails unless d's report carries restart_read_only
// as want says; false means the field is not sent at all.
func wantRestartReadOnly(t *testing.T, d *mysql.Driver, want bool, when string) {
	t.Helper()
	s := report(t, d)
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	sent := bytes.Contains(b, []byte(`"restart_read_only"`))
	if s.RestartReadOnly != want || sent != want {
		t.Errorf("%s: RestartReadOnly = %v (field sent %v), want %v", when, s.RestartReadOnly, sent, want)
	}
}

// openWrites runs mysql.OpenWrites on inst.
func openWrites(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	withDB(t, inst, func(db *sql.DB) {
		if err := mysql.CLIOpenWrites(context.Background(), db); err != nil {
			t.Fatal(err)
		}
	})
	logged(t, inst, "OpenWrites")
}

// TestRestartReadOnlyReported: a pinned master whose writes are open now
// but whose stored values or managed block make its next start
// read-only reports restart_read_only; OpenWrites clears it, and a
// restart then starts writable.
func TestRestartReadOnlyReported(t *testing.T) {
	t.Run("quarantine-then-old-unlock", func(t *testing.T) {
		inst := testmysql.Start(t, testmysql.Options{})
		logVersion(t, inst)
		dir := pinDir(t, "master", "")
		r := reportRig(t, inst, dir)
		execOn(t, inst, "CREATE DATABASE toko")
		peer := &fakePeer{}
		t.Cleanup(mysql.SetReadPeer(peer.read))
		var uuid string
		withDB(t, inst, func(db *sql.DB) {
			if err := db.QueryRow("SELECT @@global.server_uuid").Scan(&uuid); err != nil {
				t.Fatal(err)
			}
		})
		peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + uuid + ":1-9",
			ServerUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"})
		if err := mysql.RecordReplicasSeen(r.d.SeenPath, []string{guardCandidate.Host}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if res := decode[proto.QuarantineResult](t, r.dispatch("mysql.quarantine", quarantineParams)); !res.Applied {
			t.Fatalf("mysql.quarantine = %+v, want applied", res)
		}
		logged(t, inst, "mysql.quarantine")
		cliAgentDir(t, dir, inst)
		runAgentCLI(t, inst, "set-role", "master", "--ya", "--dir", dir)
		execOn(t, inst, oldUnlock...)
		if s := logged(t, inst, "the three statements of the old unlock"); s.running() != bothOff || s.PersistedRO != "ON" || s.PersistedSRO != "" {
			t.Fatalf("after the old unlock: %s; want running OFF/OFF, persisted ON/-", s)
		}
		// The guard's round clears the start lock state set by the
		// quarantine (its line went with set-role master).
		if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
			t.Fatalf("GuardTick: %v", err)
		}
		if s := report(t, r.d); s.StartLock != nil {
			t.Fatalf("StartLock = %+v after set-role master and a guard round", *s.StartLock)
		}
		wantRestartReadOnly(t, r.d, true, "after the old unlock")
		openWrites(t, inst)
		wantRestartReadOnly(t, r.d, false, "after OpenWrites")
		if s := restarted(t, inst); s.running() != bothOff {
			t.Errorf("after a restart: %s, want running OFF/OFF", s)
		}
		wantRestartReadOnly(t, r.d, false, "after the restart")
	})
	t.Run("managed-block", func(t *testing.T) {
		// A promoted replica keeps the block mysql.configure wrote for it
		// (read_only=ON, super_read_only=ON), read here through
		// mysqld --print-defaults.
		inst := testmysql.Start(t, testmysql.Options{})
		logVersion(t, inst)
		configure(t, inst.Host(), proto.ConfigureParams{Role: "replica", GTID: true})
		content, _, err := mysql.ReadManagedContent(inst.Host().Layout())
		if err != nil || !strings.Contains(content, "read_only=ON") || !strings.Contains(content, "super_read_only=ON") {
			t.Fatalf("managed block = %q (%v), want read_only=ON and super_read_only=ON", content, err)
		}
		// mysqld --print-defaults reads the block's lines.
		flags, err := mysql.EffectiveFlags(context.Background(), inst.Host())
		if want := []mysql.FlagValues{{ReadOnly: "ON", SuperReadOnly: "ON"}}; err != nil || !reflect.DeepEqual(flags, want) {
			t.Fatalf("--print-defaults flags = %+v (%v), want %+v", flags, err, want)
		}
		r := reportRig(t, inst, pinDir(t, "master", ""))
		if s := logged(t, inst, "mysql.configure (replica block)"); s.running() != bothOff || s.PersistedRO != "" || s.PersistedSRO != "" {
			t.Fatalf("after mysql.configure: %s; want running OFF/OFF, nothing persisted", s)
		}
		wantRestartReadOnly(t, r.d, true, "with the replica block and nothing stored")
		// The warning was right: the next start is read-only.
		if s := restarted(t, inst); s.running() != bothOn {
			t.Fatalf("after a restart: %s, want running ON/ON", s)
		}
		wantRestartReadOnly(t, r.d, false, "while read-only now")
		openWrites(t, inst)
		wantRestartReadOnly(t, r.d, false, "after OpenWrites")
		if s := restarted(t, inst); s.running() != bothOff {
			t.Errorf("after a restart: %s, want running OFF/OFF", s)
		}
		wantRestartReadOnly(t, r.d, false, "after the restart")
	})
}

// TestRestartReadOnlyOnlyOnOpenPinnedMaster: the field is sent only by a
// server pinned master, with no promote lock and no start lock, whose
// flags are both OFF now.
func TestRestartReadOnlyOnlyOnOpenPinnedMaster(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	logVersion(t, inst)
	// Stored read_only=ON, both flags OFF now: the next start is
	// read-only.
	execOn(t, inst, "SET PERSIST read_only = ON", "SET GLOBAL read_only = OFF")
	if s := logged(t, inst, "stored read_only=ON, opened with SET GLOBAL"); s.running() != bothOff || s.PersistedRO != "ON" {
		t.Fatalf("%s; want running OFF/OFF, persisted ON", s)
	}
	t.Run("pinned-master", func(t *testing.T) {
		wantRestartReadOnly(t, reportRig(t, inst, pinDir(t, "master", "")).d, true, "pinned master")
	})
	t.Run("pinned-replica", func(t *testing.T) {
		wantRestartReadOnly(t, reportRig(t, inst, pinDir(t, "replica", "10.0.0.1:3306")).d, false, "pinned replica")
	})
	// Snapshot reports a start lock on every quarantined pin, so this
	// subtest cannot tell the role check from the start lock check;
	// TestPinnedQuarantinedIsolatesRole tests each alone.
	t.Run("pinned-quarantined", func(t *testing.T) {
		wantRestartReadOnly(t, reportRig(t, inst, pinDir(t, "quarantined", "10.0.0.1:3306")).d, false, "pinned quarantined")
	})
	t.Run("not-pinned", func(t *testing.T) {
		wantRestartReadOnly(t, reportRig(t, inst, pinDir(t, "", "")).d, false, "no role pin")
	})
	t.Run("promote-lock", func(t *testing.T) {
		r := reportRig(t, inst, pinDir(t, "master", ""))
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		wantRestartReadOnly(t, r.d, false, "promote lock file")
	})
	t.Run("start-lock", func(t *testing.T) {
		cnf, err := os.ReadFile(inst.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		path, err := mysql.StartLockPath(inst.Host().Layout())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(inst.ConfigFile, cnf, 0o644); err != nil {
				t.Error(err)
			}
			os.Remove(path)
		})
		if err := mysql.WriteStartLock(context.Background(), inst.Host()); err != nil {
			t.Fatal(err)
		}
		wantRestartReadOnly(t, reportRig(t, inst, pinDir(t, "master", "")).d, false, "start lock line in the config")
	})
	t.Run("read-only-now", func(t *testing.T) {
		r := reportRig(t, inst, pinDir(t, "master", ""))
		execOn(t, inst, "SET GLOBAL read_only = ON")
		wantRestartReadOnly(t, r.d, false, "read_only ON now")
		execOn(t, inst, "SET GLOBAL super_read_only = ON")
		wantRestartReadOnly(t, r.d, false, "read_only and super_read_only ON now")
		execOn(t, inst, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
		wantRestartReadOnly(t, r.d, true, "both OFF again")
	})
}

// flagRecord is everything MySQL keeps about the two flags: the running
// values, the stored ones, where each value came from and when and by
// whom it was last set, and the bytes of mysqld-auto.cnf and the option
// file.
type flagRecord struct {
	State      flagState
	Info       []string
	AutoCnf    []byte
	OptionFile []byte
}

func readFlagRecord(t *testing.T, inst *testmysql.Instance) flagRecord {
	t.Helper()
	rec := flagRecord{State: readFlags(t, inst)}
	withDB(t, inst, func(db *sql.DB) {
		rows, err := db.Query("SELECT VARIABLE_NAME, VARIABLE_SOURCE, IFNULL(SET_TIME, ''), SET_USER, SET_HOST " +
			"FROM performance_schema.variables_info WHERE VARIABLE_NAME IN ('read_only', 'super_read_only') ORDER BY VARIABLE_NAME")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name, source, at, user, host string
			if err := rows.Scan(&name, &source, &at, &user, &host); err != nil {
				t.Fatal(err)
			}
			rec.Info = append(rec.Info, strings.Join([]string{name, source, at, user, host}, " "))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	})
	var err error
	if rec.AutoCnf, err = os.ReadFile(filepath.Join(inst.DataDir, "mysqld-auto.cnf")); err != nil {
		t.Fatal(err)
	}
	if rec.OptionFile, err = os.ReadFile(inst.ConfigFile); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestRestartReadOnlyNeverWrites: reporting the field changes no flag
// and no stored value: everything MySQL keeps about the two flags is the
// same before and after ten reports that carry it.
func TestRestartReadOnlyNeverWrites(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	logVersion(t, inst)
	execOn(t, inst, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	execOn(t, inst, oldUnlock...)
	r := reportRig(t, inst, pinDir(t, "master", ""))
	before := readFlagRecord(t, inst)
	t.Logf("before: %s; %q", before.State, before.Info)
	for i := range 10 {
		if s := report(t, r.d); !s.RestartReadOnly {
			t.Fatalf("report %d: RestartReadOnly false, want true", i+1)
		}
	}
	after := readFlagRecord(t, inst)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("after ten reports:\n%s; %q\n%s\nwant as before:\n%s; %q\n%s", after.State, after.Info, after.AutoCnf,
			before.State, before.Info, before.AutoCnf)
	}
}

// TestPersistedFlagsWithoutPerfSchema measures that with
// performance_schema=OFF, performance_schema.persisted_variables still
// returns the stored read_only and super_read_only (before and after a
// restart), so the report sees them: a master carrying the replica block
// reports restart_read_only with nothing stored, and no longer once
// OpenWrites stored both OFF, also after a restart.
func TestPersistedFlagsWithoutPerfSchema(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"performance_schema=OFF"}})
	logVersion(t, inst)
	withDB(t, inst, func(db *sql.DB) {
		var ps bool
		if err := db.QueryRow("SELECT @@global.performance_schema").Scan(&ps); err != nil || ps {
			t.Fatalf("performance_schema = %v (%v), want OFF", ps, err)
		}
	})
	execOn(t, inst, "SET PERSIST read_only = ON", "SET GLOBAL read_only = OFF")
	if s := logged(t, inst, "SET PERSIST read_only = ON, SET GLOBAL read_only = OFF"); s.PersistedRO != "ON" || s.PersistedSRO != "" {
		t.Fatalf("persisted_variables with performance_schema OFF: %s, want persisted ON/-", s)
	}
	configure(t, inst.Host(), proto.ConfigureParams{Role: "replica", GTID: true})
	r := reportRig(t, inst, pinDir(t, "master", ""))
	wantRestartReadOnly(t, r.d, true, "stored read_only=ON, replica block")
	execOn(t, inst, "RESET PERSIST IF EXISTS read_only")
	wantRestartReadOnly(t, r.d, true, "nothing stored, replica block")
	openWrites(t, inst)
	if s := readFlags(t, inst); s.PersistedRO != "OFF" || s.PersistedSRO != "OFF" {
		t.Fatalf("after OpenWrites: %s, want persisted OFF/OFF", s)
	}
	wantRestartReadOnly(t, r.d, false, "after OpenWrites")
	if s := restarted(t, inst); s.running() != bothOff || s.PersistedRO != "OFF" || s.PersistedSRO != "OFF" {
		t.Fatalf("after a restart: %s, want running OFF/OFF, persisted OFF/OFF", s)
	}
	wantRestartReadOnly(t, r.d, false, "after the restart")
}

// offOn is stored read_only=OFF with super_read_only=ON.
var offOn = mysql.FlagValues{ReadOnly: "OFF", SuperReadOnly: "ON"}

// TestSuperStoredFirstReadsAutoCnf: the order the two flags were stored
// in comes from the timestamps mysqld-auto.cnf keeps (the file lists
// them in another order: read_only first here); anything it cannot show
// (no file, garbage, a flag or timestamp missing, equal timestamps,
// values other than the stored ones) is not "super_read_only first".
func TestSuperStoredFirstReadsAutoCnf(t *testing.T) {
	autoCnf := func(roValue string, roAt, sroAt string) string {
		return `{"Version": 2, "mysql_dynamic_variables": {"read_only": {"Value": "` + roValue + `", "Metadata": {"Host": "localhost", "User": "root", "Timestamp": ` + roAt +
			`}}, "super_read_only": {"Value": "ON", "Metadata": {"Host": "localhost", "User": "root", "Timestamp": ` + sroAt + `}}}}`
	}
	for _, c := range []struct {
		what    string
		content string // "" for no file
		want    bool
	}{
		{"super_read_only stored first", autoCnf("OFF", "1796670140500551", "1796670140499299"), true},
		{"read_only stored first", autoCnf("OFF", "1796670140499299", "1796670140500551"), false},
		{"equal timestamps", autoCnf("OFF", "1796670140499299", "1796670140499299"), false},
		{"stored value differs", autoCnf("ON", "1796670140500551", "1796670140499299"), false},
		{"timestamp missing", `{"Version": 2, "mysql_dynamic_variables": {"read_only": {"Value": "OFF"}, "super_read_only": {"Value": "ON", "Metadata": {"Timestamp": 1}}}}`, false},
		{"version 1 layout", `{"Version": 1, "mysql_server": {"read_only": {"Value": "OFF", "Metadata": {"Timestamp": 20}}, "super_read_only": {"Value": "ON", "Metadata": {"Timestamp": 10}}, "mysql_server_static_options": {}}}`, true},
		{"garbage", `{"Version": 2, "mysql_dyn`, false},
		{"no file", "", false},
	} {
		dir := t.TempDir()
		if c.content != "" {
			if err := os.WriteFile(filepath.Join(dir, "mysqld-auto.cnf"), []byte(c.content), 0o640); err != nil {
				t.Fatal(err)
			}
		}
		if got := mysql.SuperStoredFirst(dir, offOn); got != c.want {
			t.Errorf("%s: SuperStoredFirst = %v, want %v", c.what, got, c.want)
		}
	}
}

// TestNoFalseT20WhenSuperStoredFirst (T19 M1): stored read_only=OFF with
// super_read_only=ON starts writable (OFF/OFF) when super_read_only was
// stored first and read-only (ON/ON) when read_only was; a flag stored
// again counts as stored last. The report reads the order and sends
// restart_read_only exactly when the restart that follows starts
// read-only.
func TestNoFalseT20WhenSuperStoredFirst(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	logVersion(t, inst)
	r := reportRig(t, inst, pinDir(t, "master", ""))
	const ro, sro = "SET PERSIST_ONLY read_only = OFF", "SET PERSIST_ONLY super_read_only = ON"
	for _, c := range []struct {
		what     string
		stmts    []string
		readOnly bool
	}{
		{"super_read_only stored first", []string{sro, ro}, false},
		{"read_only stored first", []string{ro, sro}, true},
		{"read_only stored again, last", []string{ro, sro, ro}, false},
		{"super_read_only stored again, last", []string{sro, ro, sro}, true},
	} {
		execOn(t, inst, "RESET PERSIST IF EXISTS read_only", "RESET PERSIST IF EXISTS super_read_only",
			"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
		execOn(t, inst, c.stmts...)
		// Two statements in one microsecond would leave the order
		// unknown (answered as read_only first).
		time.Sleep(time.Millisecond)
		wantRestartReadOnly(t, r.d, c.readOnly, c.what)
		s := restarted(t, inst)
		if s.PersistedRO != "OFF" || s.PersistedSRO != "ON" {
			t.Fatalf("%s: %s, want persisted OFF/ON", c.what, s)
		}
		if got := s.RO || s.SRO; got != c.readOnly {
			t.Errorf("%s: mysqld starts %s; want read-only %v", c.what, s.running(), c.readOnly)
		}
	}
	execOn(t, inst, "RESET PERSIST IF EXISTS read_only", "RESET PERSIST IF EXISTS super_read_only",
		"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
}

// TestNoT20ForStoredOffOnWritableAfterRestart (T19 M1 and M2): stored
// OFF/ON with super_read_only stored first starts OFF/OFF over every
// option-file pair (TestRestartReadOnlyMeasured), so the rule answers
// false for each; on a promoted replica that keeps its managed block
// (read_only=ON, super_read_only=ON) the report sends no
// restart_read_only, and the restart indeed starts writable. Stored
// OFF/ON with read_only first, and stored OFF/- over an option file's
// super_read_only=ON (starts OFF/ON: the plan's R-188 note has no
// measurement of whether that start takes writes), keep the warning.
func TestNoT20ForStoredOffOnWritableAfterRestart(t *testing.T) {
	for _, row := range ruleTable {
		if mysql.RestartReadOnly(mysql.StoredSuperFirst(offOn), row.of) {
			t.Errorf("stored OFF/ON, super_read_only first, over option file %s: restartReadOnly = true, want false", fv(row.of))
		}
		if !mysql.RestartReadOnly(offOn, row.of) {
			t.Errorf("stored OFF/ON, order unknown, over option file %s: restartReadOnly = false, want true", fv(row.of))
		}
		if row.of.SuperReadOnly == "ON" && !mysql.RestartReadOnly(mysql.FlagValues{ReadOnly: "OFF"}, row.of) {
			t.Errorf("stored OFF/- over option file %s: restartReadOnly = false, want true (unchanged)", fv(row.of))
		}
	}
	inst := testmysql.Start(t, testmysql.Options{})
	logVersion(t, inst)
	configure(t, inst.Host(), proto.ConfigureParams{Role: "replica", GTID: true})
	r := reportRig(t, inst, pinDir(t, "master", ""))
	execOn(t, inst, "SET PERSIST_ONLY super_read_only = ON", "SET PERSIST_ONLY read_only = OFF")
	if s := logged(t, inst, "replica block, stored OFF/ON with super_read_only first"); s.running() != bothOff ||
		s.PersistedRO != "OFF" || s.PersistedSRO != "ON" {
		t.Fatalf("%s; want running OFF/OFF, persisted OFF/ON", s)
	}
	wantRestartReadOnly(t, r.d, false, "replica block, stored OFF/ON with super_read_only first")
	if s := restarted(t, inst); s.running() != bothOff {
		t.Errorf("after a restart: %s, want running OFF/OFF", s)
	}
	wantRestartReadOnly(t, r.d, false, "after the restart")
}

// TestPinnedQuarantinedIsolatesRole (T19 M3): restartReadOnlyNow with
// everything else holding (MySQL answers, both flags OFF now, stored
// read_only=ON, no promote lock, no start lock line, no start lock
// reported): the field is sent for a master pin only. A reported start
// lock on a master pin alone also stops it. Snapshot always reports a
// start lock on a quarantined pin, so these conditions are tested here
// one at a time.
func TestPinnedQuarantinedIsolatesRole(t *testing.T) {
	tmp := t.TempDir()
	cnf := filepath.Join(tmp, "my.cnf")
	if err := os.WriteFile(cnf, []byte("[mysqld]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := mysql.NewHost(mysql.Layout{ConfigFile: cnf, ConfigFiles: []string{cnf}, DataDir: filepath.Join(tmp, "data")}, nil, nil, nil, nil)
	stored := mysql.FlagValues{ReadOnly: "ON"}
	for _, c := range []struct {
		what      string
		pin       string
		startLock *proto.StartLockState
		want      bool
	}{
		{"master pin", "master", nil, true},
		{"quarantined pin, no start lock", "quarantined", nil, false},
		{"replica pin", "replica", nil, false},
		{"no pin", "", nil, false},
		{"master pin, start lock reported", "master", &proto.StartLockState{Reason: "test"}, false},
	} {
		r := newPinRig(t, h, pinDir(t, c.pin, ""))
		s := proto.HealthSnapshot{MySQLOK: true, RolePin: c.pin, StartLock: c.startLock}
		if got := r.d.RestartReadOnlyNow(context.Background(), h, s, &stored); got != c.want {
			t.Errorf("%s: restartReadOnlyNow = %v, want %v", c.what, got, c.want)
		}
	}
}

// TestSuperStoredFirstHostileFile (fix round 1, I-1): mysqld-auto.cnf
// lives in the data directory the mysql OS user owns, and the report
// reads it as root: a FIFO in its place does not block the read, a
// symlink is not followed, and a file over the size cap is not read; each
// leaves the order unknown (the warning stays). A plain file still
// gives the order.
func TestSuperStoredFirstHostileFile(t *testing.T) {
	good := []byte(`{"Version": 2, "mysql_dynamic_variables": {"read_only": {"Value": "OFF", "Metadata": {"Timestamp": 20}}, ` +
		`"super_read_only": {"Value": "ON", "Metadata": {"Timestamp": 10}}}}`)
	read := func(t *testing.T, dir string) bool {
		t.Helper()
		got := make(chan bool, 1)
		go func() { got <- mysql.SuperStoredFirst(dir, offOn) }()
		select {
		case b := <-got:
			return b
		case <-time.After(5 * time.Second):
			t.Fatalf("SuperStoredFirst still reading after 5 s")
			return false
		}
	}
	t.Run("plain file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "mysqld-auto.cnf"), good, 0o640); err != nil {
			t.Fatal(err)
		}
		if !read(t, dir) {
			t.Errorf("plain file: SuperStoredFirst = false, want true")
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mysqld-auto.cnf")
		if err := syscall.Mkfifo(path, 0o640); err != nil {
			t.Fatal(err)
		}
		// Unblock a reader stuck in open(2), so a failing run ends.
		t.Cleanup(func() {
			if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
		})
		if read(t, dir) {
			t.Errorf("fifo: SuperStoredFirst = true, want false")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir, other := t.TempDir(), t.TempDir()
		target := filepath.Join(other, "real.cnf")
		if err := os.WriteFile(target, good, 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "mysqld-auto.cnf")); err != nil {
			t.Fatal(err)
		}
		if read(t, dir) {
			t.Errorf("symlink: SuperStoredFirst = true, want false (not followed)")
		}
	})
	t.Run("over the cap", func(t *testing.T) {
		dir := t.TempDir()
		// Valid JSON: leading white space, then the good content.
		big := append(bytes.Repeat([]byte(" "), mysql.AutoCnfMax), good...)
		if err := os.WriteFile(filepath.Join(dir, "mysqld-auto.cnf"), big, 0o640); err != nil {
			t.Fatal(err)
		}
		if read(t, dir) {
			t.Errorf("file of %d bytes: SuperStoredFirst = true, want false", len(big))
		}
	})
}
