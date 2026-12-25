package mysql_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	noEvidenceTouched = "tidak ada: tidak menghapus E1, E2, E3 atau E4 dan tidak mengubah pin atau catatan"
	needsOtherRole    = "tidak ada: ditolak di peran unassigned oleh tabel peran; " + noEvidenceTouched
)

// panelCommandRow is a command's row of the table of spec 5.4: the evidence
// it removes and what is left. send is the parameters the test sends it on
// a former replica that is unassigned (valid there); ok false means the
// command is not valid there and is not sent.
type panelCommandRow struct {
	row  string
	send bool
	args any
}

// panelCommandTable has one row for every mysql.* command an agent
// registers (spec 5.4). A command registered without a row fails
// TestPanelCommandTableKeepsEvidence.
var panelCommandTable = map[string]panelCommandRow{
	// The rows of spec 5.4.
	"mysql.stopReplica":          {row: "evidence removed: none; left: E3", send: true},
	"mysql.resetReplica":         {row: "evidence removed: E3; left: E2 written before the reset", send: true},
	"mysql.releaseRole":          {row: "evidence removed: the replica role; left: E1 (source pin stays), E2", send: true},
	"mysql.dropDatabases":        {row: "evidence removed: none, GTID untouched; left: all", send: true, args: proto.DropDatabasesParams{Databases: []string{"toko"}}},
	"mysql.dumpFrom":             {row: "evidence removed: E3 and E4 (RESET BINARY LOGS AND GTIDS); left: E1 claimed by the load, E2 (sent by TestE2EHostileReleaseThenOpenRefused)"},
	"mysql.cloneFrom":            {row: "evidence removed: E4 replaced by the donor's, the channel (U-D8); left: E1 claimed by the load, E2. NOT sent here: it needs the clone plugin on both servers and replaces all data; its evidence effects are not exercised by any test of task 3 (reported)"},
	"mysql.configureReplication": {row: "evidence removed: none (adds E3); left: E1 claimed (sent: toward the pinned source, then startReplica and stopReplica)", send: true},
	"mysql.install":              {row: "evidence removed: MySQL's data on a reinstall; left: E1, E2 in the pin directory (refused on a configured server)"},
	"mysql.promote":              {row: "evidence removed: E3, only on a replica with the old master's sign, ending in PromoteToMaster; left: nothing here (refused on unassigned)"},
	"mysql.configure":            {row: "evidence removed: none; configure{replica} makes it a replica that cannot be opened (sent by TestConfigureMasterRefusedWithEvidence)"},

	// Every other command: outside the table because it touches no evidence.
	"mysql.status":               {row: noEvidenceTouched + " (read)", send: true},
	"mysql.inventory":            {row: noEvidenceTouched + " (read; needs mysql.connect first)"},
	"mysql.connections":          {row: noEvidenceTouched + " (read)", send: true},
	"mysql.binlogTail":           {row: noEvidenceTouched + " (read)"},
	"mysql.preflight":            {row: noEvidenceTouched + " (read)"},
	"mysql.probeSource":          {row: noEvidenceTouched + " (reads the pinned source)"},
	"mysql.waitSynced":           {row: noEvidenceTouched + " (reads GTIDs)"},
	"mysql.connect":              {row: noEvidenceTouched + " (stores the admin account)"},
	"mysql.createReplUser":       {row: noEvidenceTouched, send: true, args: proto.ReplUserParams{User: "dbpanel_repl", Password: "rahasia"}},
	"mysql.createDumpUser":       {row: noEvidenceTouched, send: true},
	"mysql.ensureReplicaAccount": {row: needsOtherRole},
	"mysql.dropReplicaAccount":   {row: needsOtherRole},
	"mysql.replicaAccounts":      {row: needsOtherRole},
	"mysql.dropUser":             {row: noEvidenceTouched, send: true},
	"mysql.sweepDumpUsers":       {row: noEvidenceTouched, send: true, args: proto.SweepDumpUsersParams{OlderThanSec: 3600}},
	"mysql.setReadOnly":          {row: "evidence removed: none; {on:true} only locks, {on:false} is the rule under test", send: true, args: proto.ReadOnlyParams{On: true}},
	"mysql.setReplicationFilter": {row: noEvidenceTouched + " (refused without a replication channel)", send: true},
	"mysql.startReplica":         {row: noEvidenceTouched + " (E3 stays)", send: true},
	"mysql.startUntil":           {row: noEvidenceTouched + " (E3 stays)"},
	"mysql.restart":              {row: noEvidenceTouched + " (restarts mysqld; the pin directory is outside it)", send: true},
	"mysql.tlsRequest":           {row: noEvidenceTouched},
	"mysql.tlsInstall":           {row: noEvidenceTouched},
	"mysql.tlsTrust":             {row: noEvidenceTouched},
	"mysql.testSourceLogin":      {row: noEvidenceTouched + " (logs in to another server; needs no MySQL here)"},
	"mysql.leftover":             {row: needsOtherRole},
	"mysql.salvage":              {row: needsOtherRole},
	"mysql.salvageList":          {row: needsOtherRole},
	"mysql.salvageRead":          {row: noEvidenceTouched + " (reads the salvage directory)"},
	"mysql.salvageDelete":        {row: noEvidenceTouched + " (salvage files are outside MySQL)"},
	"mysql.quarantine":           {row: needsOtherRole},
	"mysql.recordReplicas":       {row: noEvidenceTouched + " (the replicas-seen file)"},
	"mysql.rebuildApproval":      {row: noEvidenceTouched + " (a request file)"},
	"mysql.endRebuildApproval":   {row: noEvidenceTouched + " (ends an approval)"},
	"mysql.lockForPromote":       {row: needsOtherRole},
	"mysql.unlockPromote":        {row: needsOtherRole},
	"mysql.holdCandidate":        {row: needsOtherRole},
	"mysql.repoint":              {row: needsOtherRole},
	// Refused on unassigned by the role table.
	"mysql.setReplicationAccount": {row: needsOtherRole},
}

// TestPanelCommandTableKeepsEvidence: the table of spec 5.4 has a row for
// every registered mysql.* command (a new command without a row fails
// here), and on a real unassigned former replica (E1; E2) no command that
// is valid there lets configure{master} or setReadOnly{off} through.
func TestPanelCommandTableKeepsEvidence(t *testing.T) {
	probe := newPinRig(t, nil, pinDir(t, "", ""))
	registered := map[string]bool{}
	for _, name := range probe.reg.Names() {
		if !strings.HasPrefix(name, "mysql.") {
			continue
		}
		registered[name] = true
		if _, ok := panelCommandTable[name]; !ok {
			t.Errorf("%s is registered without a row in the table of spec 5.4 (panelCommandTable)", name)
		}
	}
	for name := range panelCommandTable {
		if !registered[name] {
			t.Errorf("panelCommandTable has a row for %s, which is not registered", name)
		}
	}
	if t.Failed() {
		return
	}

	master, replica := sourceWithReplica(t)
	rdb := rootDB(t, replica)
	if _, err := rdb.Exec("CREATE DATABASE IF NOT EXISTS toko"); err != nil {
		t.Fatal(err)
	}
	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	type step struct {
		cmd  string
		args any
	}
	dump := proto.DumpUserParams{User: "dbpanel_dump_0123abcd", FromHost: "10.0.0.2", Password: "rahasia", RequireSSL: true}
	// Reads and harmless writes first, then replication (stop, reset, point
	// at the pinned source again, filter, start, stop, reset), then the
	// changes of MySQL's own state; the restart is last.
	sequence := []step{
		{"mysql.status", nil}, {"mysql.connections", nil},
		{"mysql.createReplUser", proto.ReplUserParams{User: "dbpanel_repl", Password: "rahasia"}},
		{"mysql.sweepDumpUsers", proto.SweepDumpUsersParams{OlderThanSec: 3600}},
		{"mysql.createDumpUser", dump}, {"mysql.dropUser", proto.DropUserParams{User: dump.User, FromHost: dump.FromHost}},
		{"", nil}, // from here on the server is read-only, as a former replica is
		{"mysql.stopReplica", nil}, {"mysql.resetReplica", nil},
		{"mysql.configureReplication", sourceParams(master)},
		{"mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"toko"}}},
		{"mysql.startReplica", nil}, {"mysql.stopReplica", nil}, {"mysql.resetReplica", nil},
		{"mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"toko"}}},
		{"mysql.setReadOnly", proto.ReadOnlyParams{On: true}},
		{"mysql.releaseRole", nil},
		{"mysql.restart", nil},
	}
	inSequence := map[string]bool{}
	for _, st := range sequence {
		if st.cmd == "" {
			continue
		}
		inSequence[st.cmd] = true
		if row, ok := panelCommandTable[st.cmd]; !ok || !row.send {
			t.Errorf("%s is in the sequence but its row does not say send", st.cmd)
		}
	}
	for name, row := range panelCommandTable {
		if row.send && !inSequence[name] {
			t.Errorf("%s says send but is not in the sequence", name)
		}
	}

	for _, scenario := range []struct {
		name  string
		setup func(dir string)
		dir   string
		e1    bool
	}{
		{"E1: the source pin, with the channel", func(string) {}, pinDir(t, "", src), true},
		{"E2: the record only", func(dir string) {
			frWriteRecord(t, dir, mysql.FormerReplica{Source: src, At: frWhen, Origin: mysql.OriginReplica})
		}, pinDir(t, "", ""), false},
	} {
		scenario.setup(scenario.dir)
		r := newPinRig(t, replica.Host(), scenario.dir)
		roOn, claimed := false, false
		// The E1 scenario is a replica made by hand: nothing proves a copy
		// until the sequence's configureReplication.
		proved := !scenario.e1
		check := func(after string) {
			t.Helper()
			// The proofs on disk and in MySQL, read directly: erasing any one
			// of them must turn this red, not be covered by the others.
			pin := strings.TrimSpace(pinFile(t, scenario.dir, mysql.SourceFile))
			_, recErr := os.Stat(filepath.Join(scenario.dir, mysql.FormerReplicaFile))
			var channels int
			if err := rdb.QueryRow("SELECT COUNT(*) FROM performance_schema.replication_connection_configuration").Scan(&channels); err != nil {
				t.Fatal(err)
			}
			if scenario.e1 && pin != src {
				t.Errorf("%s: after %s the source pin is %q, want %q (E1)", scenario.name, after, pin, src)
			}
			if !scenario.e1 && recErr != nil {
				t.Errorf("%s: after %s the former-replica record is gone: %v (E2)", scenario.name, after, recErr)
			}
			if !scenario.e1 && !claimed && pin != "" {
				t.Errorf("%s: after %s the source pin is %q before any command pointed MySQL at a source", scenario.name, after, pin)
			}
			// The exact refusal, by the precedence of spec 5.5: the channel
			// (P393), then the source pin (P392 a), then the record (P392 b).
			want := ""
			switch {
			case channels > 0:
				want = wantP393
			case pin != "" && !proved:
				want = wantP515(src)
			case pin != "":
				want = wantP392("sumber yang dipin " + src)
			case recErr == nil:
				want = wantP392("dilepas dari replika " + src + " pada " + frWhenText)
			default:
				t.Fatalf("%s: after %s no proof of a former replica is left", scenario.name, after)
			}
			wantRefusalText(t, scenario.name+" after "+after+" configure{master}", r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"}), want)
			wantRefusalText(t, scenario.name+" after "+after+" setReadOnly{off}", r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}), want)
			// After the rule of spec 5.2b every step, the restart included,
			// leaves both flags ON (the restart's check came first, or the
			// stored values did).
			if roOn {
				if ro, sro := variable(t, rdb, "read_only"), variable(t, rdb, "super_read_only"); ro != "ON" || sro != "ON" {
					t.Errorf("%s: after %s read_only=%s super_read_only=%s, want both ON", scenario.name, after, ro, sro)
				}
			}
		}
		check("nothing")
		for _, st := range sequence {
			if st.cmd == "" {
				execAll(t, rdb, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
				roOn = true
				check("making the server read-only")
				continue
			}
			resp := r.dispatch(st.cmd, st.args)
			if !resp.OK {
				t.Errorf("%s: %s = %+v; the table lists it as valid on an unassigned former replica", scenario.name, st.cmd, resp.Error)
			}
			if st.cmd == "mysql.configureReplication" {
				claimed, proved = true, proved || resp.OK
			}
			check(st.cmd)
		}
		if role := pinFile(t, scenario.dir, mysql.RoleFile); role != "" && role != "unassigned" {
			t.Errorf("%s: role pin = %q after the commands", scenario.name, role)
		}
		// The next scenario starts with a server that is writable and has no channel.
		execAll(t, rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	}
}

// storedReadOnly reads the stored (SET PERSIST) values of the two flags,
// "" when one is not stored.
func storedReadOnly(t *testing.T, db *sql.DB) (ro, sro string) {
	t.Helper()
	rows, err := db.Query("SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('read_only', 'super_read_only')")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n, v string
		if err := rows.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		if n == "read_only" {
			ro = v
		} else {
			sro = v
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ro, sro
}

// TestPanelCommandTableKeepsEvidenceHandLocked (spec 5.2b, R225): a
// replica locked with SET GLOBAL only (made by hand, or locked by root) is
// sent stopReplica, resetReplica, releaseRole and restart in that order.
// The rule stores ON/ON before the reset, so the server starts read-only.
func TestPanelCommandTableKeepsEvidenceHandLocked(t *testing.T) {
	for _, sc := range []struct {
		name string
		role string
	}{
		{"unassigned with the channel (E3)", ""},
		{"pinned replica", "replica"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			master, replica := sourceWithReplica(t)
			rdb := rootDB(t, replica)
			src := "127.0.0.1:" + strconv.Itoa(master.Port)
			pinSrc := ""
			if sc.role == "replica" {
				pinSrc = src
			}
			dir := pinDir(t, sc.role, pinSrc)
			r := newPinRig(t, replica.Host(), dir)
			execAll(t, rdb, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
			if ro, sro := storedReadOnly(t, rdb); ro != "" || sro != "" {
				t.Fatalf("the setup stored read_only=%q super_read_only=%q; the case needs SET GLOBAL only", ro, sro)
			}
			for _, cmd := range []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"} {
				if resp := r.dispatch(cmd, nil); !resp.OK {
					t.Fatalf("%s = %+v", cmd, resp.Error)
				}
			}
			if ro, sro := storedReadOnly(t, rdb); ro != "ON" || sro != "ON" {
				t.Errorf("after releaseRole the stored values are read_only=%q super_read_only=%q, want ON and ON", ro, sro)
			}
			if resp := r.dispatch("mysql.restart", nil); !resp.OK {
				t.Fatalf("mysql.restart = %+v", resp.Error)
			}
			db := rootDB(t, replica)
			if ro, sro := variable(t, db, "read_only"), variable(t, db, "super_read_only"); ro != "ON" || sro != "ON" {
				t.Errorf("after the restart read_only=%s super_read_only=%s, want both ON", ro, sro)
			}
			resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
			// A channel on a server pinned replica proved the copy (P392); a
			// replica made by hand with no role proves none (P515).
			ok := resp.Error != nil && resp.Error.Message == wantP515(src)
			if sc.role == "replica" {
				ok = resp.Error != nil && strings.HasPrefix(resp.Error.Message, wantP392Head) && strings.HasSuffix(resp.Error.Message, wantP392Tail)
			}
			if resp.OK || !ok {
				t.Errorf("setReadOnly{off} after the restart = %+v", resp.Error)
			}
		})
	}
}

// TestNoPanelCommandStopsPinnedMaster (spec 5.7): every registered command,
// sent with plausible parameters to a pinned, configured master on a real
// mysqld, leaves mysqld answering and running (its uptime never goes back).
func TestNoPanelCommandStopsPinnedMaster(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	probe := newPinRig(t, nil, pinDir(t, "", ""))

	params := map[string]any{
		"mysql.connect":              proto.ConnectParams{User: "root", Password: "rahasia"},
		"mysql.preflight":            proto.PreflightParams{Role: "master"},
		"mysql.waitSynced":           proto.WaitSyncedParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 1},
		"mysql.leftover":             proto.LeftoverParams{NewMaster: proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}},
		"mysql.salvage":              proto.SalvageParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"},
		"mysql.salvageRead":          proto.SalvageReadParams{Name: "20261112T080000Z-1.sql"},
		"mysql.salvageDelete":        proto.SalvageDeleteParams{Name: "20261112T080000Z-1.sql"},
		"mysql.quarantine":           proto.QuarantineParams{NewMaster: proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}},
		"mysql.setReadOnly":          proto.ReadOnlyParams{On: true},
		"mysql.dropDatabases":        proto.DropDatabasesParams{Databases: []string{"toko"}},
		"mysql.dumpFrom":             validSnapshot,
		"mysql.cloneFrom":            validSnapshot,
		"mysql.configureReplication": validSource,
		"mysql.setReplicationFilter": proto.ReplicationFilterParams{Databases: []string{"toko"}},
		"mysql.startUntil":           proto.StartUntilParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 10},
		"mysql.configure":            proto.ConfigureParams{Role: "master"},
		"mysql.createReplUser":       proto.ReplUserParams{User: "dbpanel_repl", Password: "rahasia"},
		"mysql.createDumpUser":       proto.DumpUserParams{User: "dbpanel_dump_0123abcd", FromHost: "10.0.0.2", Password: "rahasia", RequireSSL: true},
		"mysql.dropUser":             proto.DropUserParams{User: "dbpanel_dump_0123abcd", FromHost: "10.0.0.2"},
		"mysql.sweepDumpUsers":       proto.SweepDumpUsersParams{OlderThanSec: 3600},
		"mysql.ensureReplicaAccount": proto.EnsureReplicaAccountParams{Name: "dbpanel_r12_4fa19c03", Host: "10.0.0.2", Password: "rahasia"},
		"mysql.testSourceLogin":      proto.TestSourceLoginParams{Source: proto.PeerCred{Host: "127.0.0.1", Port: 1, User: "dbpanel_cek", Password: "rahasia"}, CAPEM: selfSignedCAPEM()},
		"mysql.dropReplicaAccount":   proto.DropReplicaAccountParams{Name: "dbpanel_r12_4fa19c03"},
		"mysql.tlsInstall":           proto.TLSInstallParams{CertPEM: "x", CAPEM: "y", VerifyHost: "db1"},
		"mysql.install":              proto.InstallParams{Series: "8.0"},
		"mysql.lockForPromote":       proto.LockForPromoteParams{Candidate: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}, TimeoutSec: 60},
		"mysql.unlockPromote":        proto.UnlockPromoteParams{Candidate: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}},
		"mysql.repoint":              proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}},
		"mysql.promote":              proto.PromoteParams{Mode: "planned", OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}},
		// Refused by the role before the CA file is looked at.
		"mysql.setReplicationAccount": accountParams("/var/lib/mysql/dbpanel-tls/mysql-ca.crt"),
	}

	uptime := func() int64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var name string
		var v int64
		if err := root.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Uptime'").Scan(&name, &v); err != nil {
			t.Fatalf("mysqld does not answer: %v", err)
		}
		return v
	}
	last := uptime()
	n := 0
	for _, name := range probe.reg.Names() {
		if !strings.HasPrefix(name, "mysql.") {
			continue
		}
		n++
		// A fresh master pin, as a configured master has it, for each
		// command; MySQL is made writable again after each.
		dir := pinDir(t, "master", "")
		r := newPinRig(t, inst.Host(), dir)
		resp := r.dispatch(name, params[name])
		_ = resp // the answer is not the point: whatever it is, mysqld must be there
		now := uptime()
		if now < last {
			t.Errorf("%s: uptime went from %d to %d s: mysqld was restarted", name, last, now)
		}
		last = now
		execAll(t, root, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	}
	if n < 40 {
		t.Errorf("only %d mysql.* commands were sent", n)
	}
}
