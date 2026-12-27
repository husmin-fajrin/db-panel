package panel

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Honest flows under the load rule (spec 5.2a, R223): the panel's own
// flows find their target locked already, so the agent sends no lock, adds
// no step and refuses nothing. Each flow's agent command sequence must
// equal the one recorded at the commit before the rule (goldenCommands),
// and the agent's log must hold no refusal of the rule and, unless the
// flow is one the table says gets it, no line that the rule locked a
// server (the agent logs one for each lock it sends; P431 is that lock's
// warning, which the panel ignores until Task 5).

const (
	logRuleLocked = `msg="mysql server locked read-only before a load"`
	logRuleStored = `stored_only=true`
	// logReleaseLocked is the line of the release rule (spec 5.2b) when it
	// locks a server before resetReplica, releaseRole or restart.
	logReleaseLocked = `msg="mysql server locked read-only before a command that changes how it starts"`
	// The heads of P432 and P433, which no honest flow may show.
	textP432Mark = "tidak bisa memastikan MySQL di server ini tetap baca-saja sesudah dinyalakan ulang"
	textP433Mark = "menyala bisa ditulis (read_only="
)

// stateChanging are the commands that change a server or its replication;
// the others (polling, monitoring, reads) come on timers and are left out
// of the lists.
var stateChanging = map[string]bool{
	"mysql.configure": true, "mysql.restart": true, "mysql.setReadOnly": true, "mysql.resetReplica": true,
	"mysql.cloneFrom": true, "mysql.dumpFrom": true, "mysql.dropDatabases": true, "mysql.configureReplication": true,
	"mysql.startReplica": true, "mysql.startUntil": true, "mysql.stopReplica": true, "mysql.setReplicationFilter": true,
	"mysql.promote": true, "mysql.repoint": true, "mysql.quarantine": true, "mysql.lockForPromote": true,
	"mysql.releaseRole": true, "mysql.tlsRequest": true, "mysql.tlsInstall": true, "mysql.ensureCheckAccount": true,
	"mysql.createDumpUser": true, "mysql.dropReplUser": true,
}

// agentCommands are the state-changing commands the agent called name
// received in logs since offset, repeats of one command in a row collapsed.
func agentCommands(logs string, offset int, name string) []string {
	var out []string
	for _, line := range strings.Split(logs[offset:], "\n") {
		if !strings.Contains(line, "msg=command ") || !strings.Contains(line, "agent="+name+" ") && !strings.HasSuffix(line, "agent="+name) {
			continue
		}
		i := strings.Index(line, "cmd=")
		if i < 0 {
			continue
		}
		cmd := strings.Fields(line[i+4:])[0]
		if !stateChanging[cmd] {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == cmd {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// ruleLocks counts the lines of the agent name that say the rule locked it.
func ruleLocks(logs string, offset int, name string) (locks, storedOnly int) {
	for _, line := range strings.Split(logs[offset:], "\n") {
		if strings.Contains(line, logRuleLocked) && strings.Contains(line, "agent="+name) {
			locks++
			if strings.Contains(line, logRuleStored) {
				storedOnly++
			}
		}
	}
	return
}

// goldenCommands are the sequences recorded at 7cc4b58, plus the
// mysql.ensureCheckAccount a new replica gets since plan 5c; a flow with no
// entry is only logged.
var goldenCommands = map[string][]string{
	"apps-only routine/replika-a":          {"mysql.stopReplica", "mysql.startReplica", "mysql.setReplicationFilter", "mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.resetReplica", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"create at setup/replika-a":            {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"create at setup/replika-b":            {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"create fresh/replika-c":               {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"create fresh/master-e2e":              {"mysql.createDumpUser"}, // the CLONE's temporary account
	"create released/replika-b":            {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.dropDatabases", "mysql.dumpFrom", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"resync/replika-a":                     {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.resetReplica", "mysql.cloneFrom", "mysql.setReadOnly", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
	"resync/master-e2e":                    {"mysql.createDumpUser"},
	"normal replica routine/replika-b":     {"mysql.setReplicationFilter", "mysql.stopReplica", "mysql.startReplica"},
	"planned promote/replika-a":            {"mysql.promote"},
	"planned promote/replika-b":            {"mysql.repoint"},
	"planned promote/master-e2e":           {"mysql.lockForPromote", "mysql.quarantine"},
	"database change startUntil/replika-b": {"mysql.startUntil", "mysql.startReplica"},
	"emergency promote/replika-a":          {"mysql.promote"},
	"emergency promote/replika-b":          {"mysql.repoint"},
	"quarantine rebuild/master-e2e":        {"mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.dropDatabases", "mysql.dumpFrom", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.ensureCheckAccount", "mysql.configureReplication", "mysql.startReplica"},
}

// wantFlow checks the agent of node n for the flow since offset: the
// command list against its golden, no P430, and the number of locks the
// rule sent (wantLocks, 0 for an honest flow).
func (e *e2ePromoteTopology) wantFlow(t *testing.T, flow string, offset int, n *e2eNode, wantLocks int) {
	t.Helper()
	logs := e.logs.String()
	got := agentCommands(logs, offset, n.name)
	t.Logf("GOLDEN %s/%s: %q", flow, n.name, got)
	key := flow + "/" + n.name
	if want, ok := goldenCommands[key]; ok && !slices.Equal(got, want) {
		t.Errorf("%s: agent commands of %s\n%q\nwant (recorded before the rule)\n%q", flow, n.name, got, want)
	}
	if strings.Contains(logs[offset:], "tidak bisa dipastikan baca-saja") {
		t.Errorf("%s: the log holds P430 in an honest flow", flow)
	}
	for _, mark := range []string{textP432Mark, textP433Mark} {
		if strings.Contains(logs[offset:], mark) {
			t.Errorf("%s: the log holds P432 or P433 (%q) in an honest flow", flow, mark)
		}
	}
	if locks, _ := ruleLocks(logs, offset, n.name); locks != wantLocks {
		t.Errorf("%s: the rule locked %s %d times, want %d", flow, n.name, locks, wantLocks)
	}
}

// wantNoReleaseLock: the release rule locked no server in the flow since
// offset (a panel-made replica holds ON/ON stored, so nothing is sent and
// the answer has no P431).
func (e *e2ePromoteTopology) wantNoReleaseLock(t *testing.T, flow string, offset int) {
	t.Helper()
	if strings.Contains(e.logs.String()[offset:], logReleaseLocked) {
		t.Errorf("%s: the release rule locked a server in an honest flow", flow)
	}
}

// wantLockedBoth: both flags ON now and stored ON/ON.
func wantLockedBoth(t *testing.T, e *e2ePromoteTopology, n *e2eNode, what string) {
	t.Helper()
	if ro, sro := flagsOf(t, n.db); ro != "1" && ro != "ON" || sro != "1" && sro != "ON" {
		t.Errorf("%s: %s has read_only=%s super_read_only=%s, want both ON", what, n.name, ro, sro)
	}
	if v := storedFlags(t, n.db); v["read_only"] != "ON" || v["super_read_only"] != "ON" {
		t.Errorf("%s: %s stored = %v, want ON/ON", what, n.name, v)
	}
}

// TestE2ECreateReplicaUnaffected: "Buat replika" onto a fresh server, onto
// the servers the topology made (clone or dump, as the panel picks), and
// onto a released server: no lock by the rule, no P430, the same commands.
func TestE2ECreateReplicaUnaffected(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	// The topology's own two creates, from the start of the log.
	for _, n := range []*e2eNode{e.ra, e.rb} {
		e.wantFlow(t, "create at setup", 0, n, 0)
	}
	t.Run("fresh server", func(t *testing.T) {
		c := e.fresh(t, "replika-c", testmysql.Options{})
		off := len(e.logs.String())
		e.createReplica(t, e.master, c, false, false)
		e.wantFlow(t, "create fresh", off, c, 0)
		e.wantFlow(t, "create fresh", off, e.master, 0)
		e.wantNoReleaseLock(t, "create fresh", off)
		wantLockedBoth(t, e, c, "after the create")
	})
	t.Run("released server", func(t *testing.T) {
		rb := e.rb
		if status, body := e.ui.post("/replicas/"+strconv.FormatInt(rb.srv(), 10)+"/detach", url.Values{"confirm_name": {rb.name},
			"confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", rb.srv())}}); status != http.StatusSeeOther {
			t.Fatalf("Lepas replika of %s = %d:\n%s", rb.name, status, pageText(body))
		}
		off := len(e.logs.String())
		e.createReplica(t, e.master, rb, false, false)
		e.wantFlow(t, "create released", off, rb, 0)
		e.wantNoReleaseLock(t, "create released", 0)
		wantLockedBoth(t, e, rb, "after the create")
	})
}

// TestE2EAppsOnlyReplicaRoutineWork: a replica whose super_read_only is
// OFF (apps-only: ordinary accounts cannot write, SUPER can) does its
// routine work through the panel with no P430; the first command that
// loads it locks it, once (P431), and it ends ON/ON, stored ON/ON.
func TestE2EAppsOnlyReplicaRoutineWork(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	ra := e.ra
	execSQL(t, ra.db, "SET GLOBAL super_read_only = OFF")
	if _, sro := flagsOf(t, ra.db); sro != "0" && sro != "OFF" {
		t.Fatalf("setup: super_read_only = %s", sro)
	}
	off := len(e.logs.String())
	// Mulai replikasi: the first load; it locks and says so.
	if got := e.callAgent(t, ra, "mysql.stopReplica", nil); got != "" {
		t.Fatalf("stopReplica: %s", got)
	}
	var rs proto.ReplicaStatus
	if got := e.callAgentResult(t, ra, "mysql.startReplica", nil, &rs); got != "" {
		t.Fatalf("Mulai replikasi on an apps-only replica refused: %s", got)
	}
	if !strings.Contains(rs.Warning, "dikunci baca-saja penuh sebelum mysql.startReplica") {
		t.Errorf("Mulai replikasi warning = %q, want P431", rs.Warning)
	}
	wantLockedBoth(t, e, ra, "after Mulai replikasi")
	// The routine work after it: filter change, resync (TLS change and
	// database copy included): no P430 and no second lock.
	if got := e.callAgent(t, ra, "mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"a"}}); got != "" {
		t.Fatalf("filter change: %s", got)
	}
	resyncThroughUI(t, e.p, e.ui, ra.srv(), ra.name)
	e.wantFlow(t, "apps-only routine", off, ra, 1)
	wantLockedBoth(t, e, ra, "at the end")
}

// TestE2EHonestFlowsNoNewRefusal: the panel's flows on a normal replica,
// a planned promote, and the rebuild of the old master (with the stored
// values left OFF by root: the flow's own relock repairs them, the rule
// sends nothing).
func TestE2EHonestFlowsNoNewRefusal(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)

	t.Run("resync", func(t *testing.T) {
		off := len(e.logs.String())
		resyncThroughUI(t, e.p, e.ui, e.ra.srv(), e.ra.name)
		e.wantFlow(t, "resync", off, e.ra, 0)
		e.wantFlow(t, "resync", off, e.master, 0)
		wantLockedBoth(t, e, e.ra, "after the resync")
	})
	t.Run("normal replica filter and Mulai replikasi", func(t *testing.T) {
		off := len(e.logs.String())
		rb := e.rb
		for _, step := range []struct {
			cmd    string
			params any
		}{
			{"mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"a"}}},
			{"mysql.stopReplica", nil},
			{"mysql.startReplica", nil},
		} {
			if got := e.callAgent(t, rb, step.cmd, step.params); got != "" {
				t.Fatalf("%s on a normal replica refused: %s", step.cmd, got)
			}
		}
		e.wantFlow(t, "normal replica routine", off, rb, 0)
		wantLockedBoth(t, e, rb, "after the routine work")
	})
	t.Run("database change: startUntil on a normal replica", func(t *testing.T) {
		// The database change catches the replica up to the master's GTID
		// set with mysql.startUntil (change_databases.go): on a replica
		// locked as the panel left it, the rule sends nothing.
		off := len(e.logs.String())
		rb := e.rb
		var gtid string
		if err := e.master.db.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&gtid); err != nil {
			t.Fatal(err)
		}
		gtid = strings.ReplaceAll(gtid, "\n", "")
		var rs proto.ReplicaStatus
		if got := e.callAgentResult(t, rb, "mysql.startUntil", proto.StartUntilParams{GTIDSet: gtid, TimeoutSec: 60}, &rs); got != "" {
			t.Fatalf("startUntil on a normal replica refused: %s", got)
		}
		if rs.Warning != "" {
			t.Errorf("startUntil answered with a warning on a locked replica: %s", rs.Warning)
		}
		if got := e.callAgent(t, rb, "mysql.startReplica", nil); got != "" {
			t.Fatalf("startReplica after startUntil: %s", got)
		}
		e.wantFlow(t, "database change startUntil", off, rb, 0)
		wantLockedBoth(t, e, rb, "after startUntil")
	})
	t.Run("planned promote", func(t *testing.T) {
		off := len(e.logs.String())
		e.promotePlannedTo(t, e.ra)
		for _, n := range []*e2eNode{e.ra, e.rb, e.master} {
			e.wantFlow(t, "planned promote", off, n, 0)
		}
	})
	t.Run("quarantine rebuild, stored values OFF", func(t *testing.T) {
		old, nm := e.master, e.ra
		// Root leaves the stored values OFF while both flags stay ON. The
		// rebuild's own relock (mysql.setReadOnly before the load) stores
		// both ON, so the load finds it locked: no lock by the rule.
		execSQL(t, old.db, "SET PERSIST_ONLY read_only = OFF", "SET PERSIST_ONLY super_read_only = OFF")
		off := len(e.logs.String())
		e.rebuildOldMaster(t, nm, old, 7, false)
		e.wantFlow(t, "quarantine rebuild", off, old, 0)
		wantLockedBoth(t, e, old, "after the rebuild")
	})
}

// TestE2EHonestFlowsEmergencyPromote: an emergency promote (the old
// master's MySQL down) of a candidate with a backlog of two transactions,
// which mysql.promote applies itself (the panel sends no mysql.startUntil
// in a promote; that command is the database change's): no lock by the
// rule, no P430.
func TestE2EHonestFlowsEmergencyPromote(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	// Two transactions reach the candidate's relay log and a READ lock on
	// a.t holds its applier back: the promote must apply them first.
	execSQL(t, ra.db, "STOP REPLICA SQL_THREAD")
	execSQL(t, m.db, "INSERT INTO a.t VALUES (2, 'relay-1')", "INSERT INTO a.t VALUES (3, 'relay-2')")
	var masterGTID string
	if err := m.db.QueryRow("SELECT @@GLOBAL.gtid_executed").Scan(&masterGTID); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, e2eWait, "the candidate to receive the two transactions", func() bool {
		var ok int
		err := ra.db.QueryRow("SELECT GTID_SUBSET(GTID_SUBTRACT(?, @@GLOBAL.gtid_executed), RECEIVED_TRANSACTION_SET) "+
			"FROM performance_schema.replication_connection_status", masterGTID).Scan(&ok)
		return err == nil && ok == 1
	})
	waitRow(t, rb.db, "a", 3, "relay-2")
	lock, err := ra.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.ExecContext(context.Background(), "LOCK TABLES a.t READ"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, ra.db, "START REPLICA SQL_THREAD")
	e.waitReplicasSeen(t)
	off := len(e.logs.String())
	killMySQL(t, m.inst)
	waitForWithin(t, e2eWait, "the master's report of MySQL down", func() bool {
		v, ok := e.p.Monitor.View(m.srv())
		return ok && v.Snap != nil && !v.Snap.MySQLOK
	})
	for _, n := range []*e2eNode{ra, rb} {
		waitStatus(t, e.p, n.srv(), healthmon.StatusDisconnected)
	}
	id, _ := e.startPromote(t, ra, proto.PromoteEmergency, url.Values{"confirm_name": {m.name}})
	// The promote waits for the held transactions; the lock goes, and it
	// applies them itself inside mysql.promote.
	waitForWithin(t, 2*time.Minute, "the promote to apply the relay log", func() bool {
		return strings.Contains(jobLogText(t, e.p, id), "menerapkan 2 transaksi relay log yang tersisa")
	})
	if _, err := lock.ExecContext(context.Background(), "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	if job := waitJob(t, e.p, id, e2ePromoteTimeout, nil); job.Status != store.JobSucceeded {
		t.Fatalf("emergency promote ended %s: %s\n%s", job.Status, job.Error, jobLogText(t, e.p, id))
	}
	for _, n := range []*e2eNode{ra, rb} {
		e.wantFlow(t, "emergency promote", off, n, 0)
	}
}
