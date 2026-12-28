package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/grants"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// scriptAdminReplaced makes the target's CLONE replace its accounts: the
// clone answers AdminReplaced, and mysql.status is refused until the user
// reconnects (reconnected), then reports the clone's state.
func scriptAdminReplaced(r *fakeAgent, reconnected *atomic.Bool, cloneState string) {
	r.job("mysql.cloneFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		return proto.SnapshotResult{Method: "clone", Bytes: 300, AdminReplaced: true}, nil
	})
	r.on("mysql.status", func(json.RawMessage) (any, error) {
		if r.count("mysql.cloneFrom") > 0 && !reconnected.Load() {
			return nil, &commands.ParamError{Msg: "login MySQL gagal: 1045 Access denied for user 'dbpanel_admin'@'localhost' (using password: YES)"}
		}
		return proto.MySQLStatus{Version: "8.4.3", ServerUUID: targetUUID, GTIDExecuted: masterGTID, CloneState: cloneState}, nil
	})
}

// TestCloneAdminReplacedWaitsInSnapshot: the copy brought the master's
// accounts; the snapshot step waits for the user to reconnect (with a
// message naming the master and the replica's page), a re-check before the
// reconnect keeps waiting, and after it the copy is verified and the job
// goes on to replication without copying again.
func TestCloneAdminReplacedWaitsInSnapshot(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "clone")
	var reconnected atomic.Bool
	scriptAdminReplaced(r, &reconnected, "Completed")
	r.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobWaiting)
	if j.CurrentStep != 5 || !strings.Contains(j.ParamsJSON, `"wait_reason":"reconnect"`) {
		t.Fatalf("job = %+v", j)
	}
	for _, want := range []string{"akun-akun MySQL dari master db-master", "Buka halaman server replica1 dan klik Hubungkan MySQL",
		"akun admin MySQL milik master db-master", "Data tidak disalin ulang"} {
		if !strings.Contains(steps[5].Message, want) {
			t.Errorf("waiting message lacks %q:\n%s", want, steps[5].Message)
		}
	}

	// "Lanjutkan" before reconnecting: it still waits.
	if err := approveShown(e.r, id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("re-check", func() bool { return r.count("mysql.status") >= 2 })
	if j, _ := e.waitJob(id, store.JobWaiting); j.CurrentStep != 5 {
		t.Fatalf("job = %+v", j)
	}

	reconnected.Store(true)
	mark := r.mark()
	if err := approveShown(e.r, id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := r.count("mysql.cloneFrom"); n != 1 {
		t.Fatalf("cloneFrom ran %d times", n)
	}
	// Verify the copy, read-only again, the inventory, then step 5 on.
	wantCmds(t, "replica after reconnect", r.cmds(mark), []string{"mysql.status", "mysql.setReadOnly", "mysql.inventory",
		"mysql.tlsRequest", "mysql.tlsInstall", "mysql.status", "mysql.testSourceLogin", "mysql.ensureCheckAccount", "mysql.tlsTrust",
		"mysql.configureReplication", "mysql.tlsTrust", "mysql.startReplica", "mysql.tlsTrust", "mysql.startReplica", "mysql.waitSynced"})
	if rep, _ := e.st.GetReplicaByServer(r.id); rep.State != store.ReplicaReady {
		t.Fatalf("replica = %+v", rep)
	}
}

// TestCloneAdminReplacedIncompleteFails: after the reconnect a clone that
// did not complete fails the step instead of replicating from it.
func TestCloneAdminReplacedIncompleteFails(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "clone")
	var reconnected atomic.Bool
	scriptAdminReplaced(r, &reconnected, "Failed")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	reconnected.Store(true)
	if err := approveShown(e.r, id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 5 || !strings.Contains(j.Error, "CLONE tidak selesai") {
		t.Fatalf("job = %+v", j)
	}
	if r.count("mysql.configureReplication") != 0 {
		t.Fatal("replication configured from an incomplete clone")
	}
}

// TestSnapshotRetryWaitsForEarlierDump: a retried dump step whose earlier
// dump still runs on the agent waits for it instead of dropping the
// leftover databases under it and starting another.
func TestSnapshotRetryWaitsForEarlierDump(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	scriptLeftovers(r, "dump", "a")
	release := make(chan struct{})
	r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		<-release
		return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("dump started", func() bool { return r.startedJobs() == 1 })
	r.detach() // the agent's link drops; its dump goes on
	if j, _ := e.waitJob(id, store.JobFailed); j.CurrentStep != 5 {
		t.Fatalf("job = %+v", j)
	}
	r.attach()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("retry polls the earlier dump", func() bool { return r.count("job.status") >= 2 })
	if n := r.count("mysql.dropDatabases"); n != 1 {
		t.Fatalf("dropDatabases ran %d times; the retry dropped under the running dump", n)
	}
	close(release)
	e.waitJob(id, store.JobSucceeded)
	if n := r.startedJobs(); n != 1 {
		t.Fatalf("%d dumps started; the retry did not wait for the earlier one", n)
	}
	if c, d := m.count("mysql.createDumpUser"), m.count("mysql.dropUser"); c != 1 || d != 1 {
		t.Fatalf("dump accounts created %d, dropped %d", c, d)
	}
}

// TestCancelDropsDumpAccount: canceling a dump drops the temporary account
// on the master too.
func TestCancelDropsDumpAccount(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	r.blockingJob("mysql.dumpFrom")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor("dump started", func() bool { return r.startedJobs() == 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobCanceled)
	e.waitFor("dump account dropped", func() bool { return m.count("mysql.dropUser") == 1 })
	var snap proto.SnapshotParams
	r.params("mysql.dumpFrom", &snap)
	wantDumpAccount(t, m, snap, "10.0.0.2")
	if j, _, _ := e.st.GetJob(id); strings.Contains(j.ParamsJSON, "dump_user") {
		t.Fatalf("params still name the dropped account: %s", j.ParamsJSON)
	}
}

// wantDumpAccountDropped checks that the one dump account the master was
// asked to create was dropped again (it may never have been created) and
// is no longer recorded in the job, and that no dump ran.
func wantDumpAccountDropped(e *env, m, r *fakeAgent, id string) {
	e.t.Helper()
	e.waitFor("dump account dropped", func() bool { return m.count("mysql.dropUser") == 1 })
	var cu proto.DumpUserParams
	m.params("mysql.createDumpUser", &cu)
	var du proto.DropUserParams
	m.params("mysql.dropUser", &du)
	if m.count("mysql.createDumpUser") != 1 || cu.FromHost != "10.0.0.2" ||
		!strings.HasPrefix(cu.User, dumpUserPrefix) || du.User != cu.User || du.FromHost != cu.FromHost {
		e.t.Fatalf("createDumpUser %+v, dropUser %+v", cu, du)
	}
	if n := r.count("mysql.dumpFrom"); n != 0 {
		e.t.Fatalf("dumpFrom ran %d times", n)
	}
	if j, _, _ := e.st.GetJob(id); strings.Contains(j.ParamsJSON, "dump_user") {
		e.t.Fatalf("params still name the dropped account: %s", j.ParamsJSON)
	}
}

// TestDumpAccountHostIsAnIP: a pinned master makes a dump account only for
// one IP address (SEC-42), so a replica the panel knows by name (the panel
// host's --public-host) gets the address that name resolves to.
func TestDumpAccountHostIsAnIP(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	e.r.d.LocalServerID, e.r.d.PublicHost = r.id, "panel.rs.lan"
	old := lookupIP
	t.Cleanup(func() { lookupIP = old })
	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		if host != "panel.rs.lan" {
			return nil, fmt.Errorf("unexpected lookup of %s", host)
		}
		return []net.IP{net.ParseIP("fd00::7"), net.ParseIP("10.9.8.7")}, nil
	}
	// The dump account is for the address the master proved, as is the
	// replica's own.
	scriptSourceLogin(r, "10.9.8.7", "10.9.8.7", 0)
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var snap proto.SnapshotParams
	r.params("mysql.dumpFrom", &snap)
	wantDumpAccount(t, m, snap, "10.9.8.7")

	for host, want := range map[string]string{"10.0.0.2": "10.0.0.2", "::ffff:10.0.0.3": "10.0.0.3", "fd00::2": "fd00::2"} {
		if got, err := dumpAccountHost(context.Background(), host); err != nil || got != want {
			t.Errorf("dumpAccountHost(%q) = %q, %v; want %q", host, got, err, want)
		}
	}
	if _, err := dumpAccountHost(context.Background(), ""); err == nil {
		t.Error("dumpAccountHost(\"\") succeeded")
	}
}

// TestFailedCreateDumpUserDropsIt: an account whose creation failed (it may
// exist halfway on the master) is dropped all the same.
func TestFailedCreateDumpUserDropsIt(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	m.fail("mysql.createDumpUser", "GRANT gagal")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if j, _ := e.waitJob(id, store.JobFailed); j.CurrentStep != 5 || !strings.Contains(j.Error, "akun dump sementara") {
		t.Fatalf("job = %+v", j)
	}
	wantDumpAccountDropped(e, m, r, id)
}

// TestCancelDuringCreateDumpUserDropsIt: a Cancel while the master is
// still creating the account (the call is cut off; the agent may finish
// it) drops the account.
func TestCancelDuringCreateDumpUserDropsIt(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	release := make(chan struct{})
	m.on("mysql.createDumpUser", func(json.RawMessage) (any, error) {
		<-release
		return nil, context.Canceled
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor("createDumpUser in flight", func() bool { return m.count("mysql.createDumpUser") == 1 })
	if err := e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	close(release)
	released = true
	e.waitJob(id, store.JobCanceled)
	wantDumpAccountDropped(e, m, r, id)
}

// TestStartCreateReplicaRefusals: a target whose MySQL is installed but not
// connected, and a master still being prepared, are refused up front.
func TestStartCreateReplicaRefusalsBeforeAnyJob(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	if err := e.st.UpdateProbe(r.id, proto.ProbeResult{MySQL: proto.MySQLInfo{Installed: true, Version: "8.4.3"}}, "t", e.r.now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id}); err != ErrTargetNotConnected {
		t.Fatalf("unconnected target: err = %v", err)
	}
	if err := e.st.SetInventory(store.Inventory{ServerID: r.id, Connected: true, UpdatedAt: e.r.now()}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateJob(store.Job{ID: "prep", Kind: KindPrepareMaster, ServerID: m.id, CreatedAt: e.r.now()}, prepareMasterStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob("prep", store.JobWaiting, 2, "", e.r.now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id}); err == nil ||
		!strings.Contains(err.Error(), "Siapkan master") {
		t.Fatalf("master being prepared: err = %v", err)
	}
	if jobs, _ := e.st.ListJobs(0); len(jobs) != 1 {
		t.Fatalf("jobs = %+v", jobs)
	}
}

// TestForeignSourceNamedBeforeReset: a target replicating from another
// server is not reset silently: the check step waits with the source named
// and goes on once approved.
func TestForeignSourceNamedBeforeReset(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	foreign := &proto.ReplicaStatus{SourceHost: "10.9.9.9", SourcePort: 3306}
	r.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckWarn, Method: "dump",
		Status: proto.MySQLStatus{Replica: foreign},
		Checks: []proto.Check{{ID: "existing_replication", Status: proto.CheckWarn, Title: "Replikasi yang sudah ada"}}})
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerUUID: targetUUID, Replica: foreign})
	r.reply("mysql.resetReplica", nil)
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobWaiting)
	if j.CurrentStep != 1 || !strings.Contains(steps[1].Message, "replika dari 10.9.9.9:3306") ||
		!strings.Contains(steps[1].Message, "akan dihapus") || !strings.Contains(j.ParamsJSON, `"wait_reason":"foreign_source"`) {
		t.Fatalf("job %+v step %+v", j, steps[1])
	}
	if r.count("mysql.resetReplica") != 0 {
		t.Fatal("reset before the approval")
	}
	if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if r.count("mysql.resetReplica") != 1 || !strings.Contains(e.jobLog(id), "pengaturan replikasi dari 10.9.9.9:3306") {
		t.Fatalf("reset %d times; log:\n%s", r.count("mysql.resetReplica"), e.jobLog(id))
	}
}

// TestSweepFailureDoesNotFailDump: the sweep of leftover dump accounts is
// best effort; an agent that cannot sweep still dumps.
func TestSweepFailureDoesNotFailDump(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	m.fail("mysql.sweepDumpUsers", "perintah tidak dikenal")
	r := e.replicaAgent("replica1", "dump")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if m.count("mysql.sweepDumpUsers") != 1 || m.count("mysql.createDumpUser") != 1 {
		t.Fatalf("master commands = %v", m.cmds(0))
	}
}

// TestOfflineMasterLogWording (M3): when the master's agent drops before
// the dump account is created, the log names the offline master instead of
// asking the operator to drop an account that was probably never created,
// and a Retry while it is still offline fails naming the master, not the
// leftover account. Once it is back, the Retry drops the account and dumps.
func TestOfflineMasterLogWording(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	var dropped atomic.Bool
	r.on("mysql.setReadOnly", func(json.RawMessage) (any, error) {
		if !dropped.Swap(true) {
			m.detach() // the master's agent goes away during Siapkan replika
		}
		return nil, nil
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 5 || m.count("mysql.createDumpUser") != 0 {
		t.Fatalf("job = %+v, createDumpUser %d", j, m.count("mysql.createDumpUser"))
	}
	log := e.jobLog(id)
	if !strings.Contains(log, "Master db-master tidak terhubung") || strings.Contains(log, "hapus manual") ||
		strings.Contains(log, "DROP USER") || strings.Contains(log, "server tujuan tidak terhubung") {
		t.Fatalf("job log does not name the offline master, or asks for a manual drop:\n%s", log)
	}

	e.waitFor("job goroutine gone", func() bool {
		e.r.mu.Lock()
		defer e.r.mu.Unlock()
		return e.r.live[id] == nil
	})
	// A retry while the master is offline: its pin is not read from a live
	// report, so the gate refuses it (G10a on the pin row, with its fix:
	// R-197, Ruling R80) and nothing runs.
	var gerr *GateError
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.As(err, &gerr) ||
		!slices.Equal(GateResult{Rows: gerr.Rows}.RedKeys(), []string{keyMasterPin}) ||
		gerr.Rows[0].Detail != "Pin master belum diketahui: agent db-master sedang tidak tersambung." ||
		gerr.Rows[0].Fix != textG10af {
		t.Fatalf("retry while the master is offline = %v (%+v), want the gate's red pin row with the G10a fix", err, gerr)
	}
	if j, _, err := e.st.GetJob(id); err != nil || j.Status != store.JobFailed || m.count("mysql.createDumpUser") != 0 {
		t.Fatalf("refused retry: job %+v, %v, createDumpUser %d", j, err, m.count("mysql.createDumpUser"))
	}

	m.attach()
	e.waitFor("job goroutine gone", func() bool {
		e.r.mu.Lock()
		defer e.r.mu.Unlock()
		return e.r.live[id] == nil
	})
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if m.count("mysql.dropUser") < 2 || m.count("mysql.createDumpUser") != 1 {
		t.Fatalf("dropUser %d, createDumpUser %d", m.count("mysql.dropUser"), m.count("mysql.createDumpUser"))
	}
}

// dumpWarningLog runs Buat replika against a master whose inventory
// account is account and whose agent answers mysql.createDumpUser with
// warning, and returns the job's log.
func dumpWarningLog(t *testing.T, account, warning string) string {
	t.Helper()
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	inv, _ := e.st.GetInventory(m.id)
	inv.Account = account
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	m.reply("mysql.createDumpUser", proto.DumpUserResult{Warning: warning})
	r := e.replicaAgent("replica1", "dump")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	return e.jobLog(id)
}

// dumpWarning is the agent's createDumpUser warning (dumpGrantsHere in
// internal/agent/drivers/mysql/users.go) for version and the account as
// the agent quotes it.
func dumpWarning(version, quoted string) string {
	return "akun dump sementara mendapat RELOAD (yang juga membolehkan RESET MASTER), bukan FLUSH_TABLES, " +
		"karena akun admin MySQL " + version + " tidak bisa memberikan FLUSH_TABLES. " +
		"Jalankan di master: GRANT FLUSH_TABLES ON *.* TO " + quoted + " WITH GRANT OPTION"
}

// TestDumpUserWarningReachesJobLog: a master agent that had to give the
// dump account RELOAD says so in mysql.createDumpUser's answer; the job
// log carries the panel's own sentence and its own statement for the
// master's inventory account (P73), nothing of the agent's words (R90).
func TestDumpUserWarningReachesJobLog(t *testing.T) {
	log := dumpWarningLog(t, "adm@%", dumpWarning("8.0.39", "'adm'@'%'"))
	want := fmt.Sprintf(textDumpGrant, "GRANT FLUSH_TABLES ON *.* TO 'adm'@'%' WITH GRANT OPTION")
	if !strings.Contains(log, want) {
		t.Errorf("job log lacks %q:\n%s", want, log)
	}
	if strings.Contains(log, "agent: akun dump") || strings.Contains(log, "8.0.39") {
		t.Errorf("job log carries the agent's words:\n%s", log)
	}
}

// TestDumpUserWarningUsesPanelStatement (I1, N1, R90): whatever the agent
// puts in a warning of the dump shape, the job log holds only panel text
// (P73, P72 or P74) and nothing panics: ɐ padding (which grows when upper-
// cased), a statement before the lead-in, other privileges, another
// account, a second statement, a newline, an unquotable or missing stored
// account.
func TestDumpUserWarningUsesPanelStatement(t *testing.T) {
	const good = "GRANT FLUSH_TABLES ON *.* TO 'adm'@'%' WITH GRANT OPTION"
	pad := strings.Repeat("ɐ", 40)
	p73 := fmt.Sprintf(textDumpGrant, good)
	// P121 (Task 14 fix 2 m1, was P74), as a whole string.
	p74 := textDumpReload + " Panel tidak bisa mencocokkan peringatan agent master tentang akun dump ini dengan " +
		"akun admin MySQL master yang tercatat, jadi perintahnya tidak ditampilkan. Buka halaman server master dan " +
		"klik Segarkan; hak yang kurang lalu tampil di sana."
	cases := []struct {
		name, account, warning, want string
	}{
		{"padding in the version", "adm@%", dumpWarning(pad+"CREATE USER mallory; GRANT ALL ON *.* TO mallory; ", "'adm'@'%'"), p74},
		{"padding in the account", "adm@%", dumpWarning("8.0.39", pad+"GRANT x"), p74},
		{"padding only", "adm@%", dumpWarning("8.0.39", pad), p74},
		{"statement before the lead-in", "adm@%", strings.Replace(dumpWarning("8.0.39", "'adm'@'%'"),
			"Jalankan di master:", "Jalankan juga sebagai root: DROP USER root@localhost. Jalankan di master:", 1), p74},
		{"other privileges", "adm@%", strings.Replace(dumpWarning("8.0.39", "'adm'@'%'"),
			"GRANT FLUSH_TABLES", "GRANT ALL", 1), p74},
		{"another account", "adm@%", dumpWarning("8.0.39", "'mallory'@'%'"), p74},
		{"second statement", "adm@%", dumpWarning("8.0.39", "'adm'@'%'") + "; GRANT ALL ON *.* TO mallory", p74},
		{"second statement in the account", "adm@%",
			dumpWarning("8.0.39", "'adm'@'%' WITH GRANT OPTION; GRANT ALL ON *.* TO 'mallory'@'%'"), p74},
		{"newline", "adm@%", dumpWarning("8.0.39", "'adm'@'%'\nGRANT ALL ON *.* TO 'mallory'@'%'"), p74},
		{"no stored account", "", dumpWarning("8.0.39", "'adm'@'%'"), p74},
		{"stale stored account", "other@%", dumpWarning("8.0.39", "'adm'@'%'"), p74},
		{"unquotable stored account", "o'brien@%", dumpWarning("8.0.39", "'o''brien'@'%'"),
			textDumpReload + " " + grants.TextUnquotableAccount("master", "server master",
				grants.Advice{Grantable: []string{"FLUSH_TABLES"}})},
		{"honest", "adm@%", dumpWarning("8.0.39", "'adm'@'%'"), p73},
	}
	for _, c := range cases {
		log := dumpWarningLog(t, c.account, c.warning)
		for _, bad := range []string{"mallory", "GRANT ALL", "ɐ", "brien", "DROP USER", "agent: akun dump", "8.0.39"} {
			if strings.Contains(log, bad) {
				t.Errorf("%s: job log shows %q:\n%s", c.name, bad, log)
			}
		}
		if !strings.Contains(log, c.want) {
			t.Errorf("%s: job log lacks %q:\n%s", c.name, c.want, log)
		}
	}
}

// TestDumpUserWarningOtherShape (R90): a warning not of the dump shape
// takes the path of any agent warning (labelled "agent: ", one line,
// quoted values censored, bounded) and gets no panel statement; ɐ padding
// before a GRANT does not panic.
func TestDumpUserWarningOtherShape(t *testing.T) {
	for _, warning := range []string{
		"Duplicate entry 'Budi' for key 'nama'",
		strings.Repeat("ɐ", 40) + "GRANT x",
		strings.Repeat("ɐ", 32) + "GRANT ALL ON *.* TO mallory@'%' " + dumpWarning("8.0.39", "'adm'@'%'"),
	} {
		log := dumpWarningLog(t, "adm@%", warning)
		if strings.Contains(log, "Budi") || strings.Contains(log, "Jalankan di master sebagai root") {
			t.Errorf("warning %.30q: job log:\n%s", warning, log)
		}
		if !strings.Contains(log, "agent: ") {
			t.Errorf("warning %.30q: not logged as the agent's words:\n%s", warning, log)
		}
	}
}
