package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestJobLogRedacts: an agent error quoting row data reaches the job log,
// the step, jobs.error, the replica's last error and the published
// updates only censored; the panel's own quotes in a log line's format
// stay.
func TestJobLogRedacts(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a", "b")
	r.fail("mysql.dropDatabases", `Error 1062 (23000): Duplicate entry 'O\'Budi' for key 'nama' at end_log_pos 123456789`)

	id, err := e.r.StartRemoveDatabases(context.Background(), r.id, []string{"b"}, true)
	if err != nil {
		t.Fatalf("StartRemoveDatabases: %v", err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	jr := &jobRun{r: e.r, job: j}
	jr.logf("warn", "Agent menjawab: %s; tekan \"Ulangi\".", "Duplicate entry 'a''Budi' for key")
	jr.logf("warn", "galat: %v", errors.New("Duplicate entry \"Budi\" for key"))

	log := e.jobLog(id)
	for _, leak := range []string{"Budi", `O\'`} {
		if strings.Contains(log, leak) {
			t.Errorf("job log holds %q:\n%s", leak, log)
		}
	}
	for _, kept := range []string{"Duplicate entry '…' for key '…' at end_log_pos 123456789", `tekan "Ulangi".`} {
		if !strings.Contains(log, kept) {
			t.Errorf("job log lost %q:\n%s", kept, log)
		}
	}
	if strings.Contains(j.Error, "Budi") || !strings.Contains(j.Error, "Duplicate entry '…'") {
		t.Errorf("jobs.error = %q", j.Error)
	}
	for _, s := range steps {
		if strings.Contains(s.Message, "Budi") {
			t.Errorf("step %d message = %q", s.Idx, s.Message)
		}
	}
	if rep := e.replica(r.id); strings.Contains(rep.LastError, "Budi") || !strings.Contains(rep.LastError, "'…'") {
		t.Errorf("replica last error = %q", rep.LastError)
	}
	e.pubMu.Lock()
	b, _ := json.Marshal(e.pubs)
	e.pubMu.Unlock()
	if strings.Contains(string(b), "Budi") {
		t.Errorf("published updates hold Budi: %s", b)
	}
}

// storedState is the job's jobState as stored.
func (e *env) storedState(id string) jobState {
	e.t.Helper()
	j, _, err := e.st.GetJob(id)
	if err != nil {
		e.t.Fatal(err)
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

// setState rewrites the stored jobState of a job no goroutine runs.
func (e *env) setState(id string, change func(*jobState)) {
	e.t.Helper()
	st := e.storedState(id)
	change(&st)
	b, err := json.Marshal(st)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SetJobParams(id, string(b)); err != nil {
		e.t.Fatal(err)
	}
}

// waitIdle waits until no goroutine runs the job.
func (e *env) waitIdle(id string) {
	e.t.Helper()
	e.waitFor("job goroutine gone", func() bool {
		e.r.mu.Lock()
		defer e.r.mu.Unlock()
		return e.r.live[id] == nil
	})
}

func TestDropsData(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		st   jobState
		want bool
	}{
		{"resync", KindResyncReplica, jobState{Resync: true}, true},
		{"resync, nothing listed", KindResyncReplica, jobState{}, true},
		{"create, wipe list", KindCreateReplica, jobState{WipeList: []string{"a"}}, true},
		{"create, rebuild", KindCreateReplica, jobState{RebuildOldMaster: true}, true},
		{"create, leftover wait", KindCreateReplica, jobState{WaitReason: WaitWipe}, true},
		{"create, clone wait", KindCreateReplica, jobState{WaitReason: WaitClone}, true},
		// FR-15: before its copy every create drops data (it may still
		// run mysql.cloneFrom, ruling 16, or load a dump over the target).
		{"create, foreign source wait", KindCreateReplica, jobState{WaitReason: WaitForeignSource}, true},
		{"create, reconnect wait", KindCreateReplica, jobState{WaitReason: WaitReconnect}, true},
		{"create, reconnect wait after the copy", KindCreateReplica, jobState{WaitReason: WaitReconnect, AdminReplaced: true}, false},
		{"create, plain", KindCreateReplica, jobState{}, true},
		{"create, clone not copied", KindCreateReplica, jobState{Method: "clone", ConfirmWipe: true}, true},
		{"create, clone copied", KindCreateReplica, jobState{Method: "clone", SnapshotGTID: "uuid:1-5"}, false},
		{"create, clone copied, reconnect wait", KindCreateReplica, jobState{Method: "clone", AdminReplaced: true}, false},
		{"create, dump onto empty target", KindCreateReplica, jobState{Method: "dump", ConfirmWipe: true}, true},
		{"create, dump copied", KindCreateReplica, jobState{Method: "dump", SnapshotGTID: "uuid:1-5"}, false},
		{"remove, drop", KindRemoveDatabases, jobState{DropData: true}, true},
		{"remove, keep", KindRemoveDatabases, jobState{}, false},
		{"add", KindAddDatabases, jobState{WipeList: []string{"a"}}, false},
		{"prepare master", KindPrepareMaster, jobState{WaitReason: WaitRestart}, false},
		{"certificate", KindMySQLTLS, jobState{}, false},
		{"tighten TLS", KindTightenTLS, jobState{}, false},
		{"promote planned", KindPromotePlanned, jobState{}, false},
		{"promote emergency", KindPromoteEmergency, jobState{}, false},
		{"leftover check", KindLeftover, jobState{}, false},
		{"salvage", KindSalvage, jobState{}, false},
	} {
		if got := dropsData(tc.kind, tc.st); got != tc.want {
			t.Errorf("%s: dropsData = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestApproveLeftoverNeedsToken: a create_replica waiting to drop the
// leftovers of an earlier attempt is not approved without a fresh
// confirmation; nothing reaches the target and the job keeps waiting.
func TestApproveLeftoverNeedsToken(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	scriptLeftovers(r, "dump", "a", "b")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	e.waitIdle(id)
	if drops, err := e.r.DropsData(id); err != nil || !drops {
		t.Fatalf("DropsData = %v, %v; want true", drops, err)
	}
	mark := r.mark()
	if err := e.r.Approve(id, JobAck{}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Approve without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobWaiting || j.CurrentStep != 1 {
		t.Fatalf("job after a refused approve = %+v", j)
	}
	if st := e.storedState(id); !st.ConfirmedAt.IsZero() {
		t.Fatalf("refused approve stored ConfirmedAt %v", st.ConfirmedAt)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)

	if err := e.r.Approve(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var drop proto.DropDatabasesParams
	r.params("mysql.dropDatabases", &drop)
	if !slices.Equal(drop.Databases, []string{"a", "b"}) {
		t.Fatalf("dropDatabases = %v", drop.Databases)
	}
}

// TestApproveRefreshesConfirmedAt: a confirmed Approve stores when, before
// the job runs on; an old confirmation does not stop an Approve (it is a
// fresh one).
func TestApproveRefreshesConfirmedAt(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	scriptLeftovers(r, "dump", "a")
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	e.waitIdle(id)
	old := time.Now().Add(-30 * time.Hour)
	e.setState(id, func(st *jobState) { st.ConfirmedAt = old })
	// The first step to run after the approval sees the new time stored.
	var seen time.Time
	r.on("probe", func(json.RawMessage) (any, error) {
		if seen.IsZero() {
			seen = e.storedState(id).ConfirmedAt
		}
		return proto.ProbeResult{Hostname: "replica1", MySQL: proto.MySQLInfo{Installed: true, Version: "8.4.3"}}, nil
	})
	before := time.Now()
	if err := e.r.Approve(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	e.waitJob(id, store.JobSucceeded)
	if seen.Before(before) || seen.After(after) {
		t.Fatalf("ConfirmedAt when the step ran = %v, want between %v and %v", seen, before, after)
	}
	if got := e.storedState(id).ConfirmedAt; !got.Equal(seen) {
		t.Fatalf("ConfirmedAt after the job = %v, want %v", got, seen)
	}
}

// TestPromoteRetryTokenOnlyBeforeSend (it replaces
// TestPromoteRetryStillTokenless; spec 5.1, 5.2 row 1): a promote drops
// nothing (no database list), but a planned one's Retry before
// mysql.promote was sent needs a confirmation, as its start did; past the
// point of no return no promote's Retry does
// (TestPromoteRetryPastPointTokenlessAndUngated).
func TestPromoteRetryTokenOnlyBeforeSend(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	e.r.promoteCatchUp = 100 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitFor("unlockPromote", func() bool { return g.m.count("mysql.unlockPromote") == 1 })
	if drops, err := e.r.DropsData(id); err != nil || drops {
		t.Fatalf("DropsData = %v, %v; want false", drops, err)
	}
	if need, err := e.r.NeedsConfirm(id); err != nil || !need {
		t.Fatalf("NeedsConfirm = %v, %v; want true", need, err)
	}
	e.waitIdle(id)
	if err := e.r.Retry(id, JobAck{}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Retry of a planned promote not sent without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("confirmed Retry: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	if n := g.m.count("mysql.lockForPromote"); n != 2 {
		t.Fatalf("lockForPromote sent %d times, want 2 (the retry ran)", n)
	}
}

// TestTightenTLSRetryTokenless: tightening TLS drops nothing; its Retry
// needs no confirmation and no 24-hour limit applies.
func TestTightenTLSRetryTokenless(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	const id = "dddddddddddddddddddddddddddddddd"
	b, _ := json.Marshal(jobState{})
	if err := e.st.CreateJob(store.Job{ID: id, Kind: KindTightenTLS, ServerID: m.id, TopologyID: topo.ID,
		ParamsJSON: string(b), CreatedAt: time.Now().Add(-72 * time.Hour)}, tightenStepNames(nil)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(id, store.JobFailed, 0, "gagal", time.Now()); err != nil {
		t.Fatal(err)
	}
	m.fail("mysql.tlsRequest", "gagal lagi")
	if drops, err := e.r.DropsData(id); err != nil || drops {
		t.Fatalf("DropsData = %v, %v; want false", drops, err)
	}
	mark := m.mark()
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry of tighten TLS without confirmation: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	if len(m.cmds(mark)) == 0 {
		t.Fatal("the retry sent nothing to the master")
	}
	if st := e.storedState(id); !st.ConfirmedAt.IsZero() {
		t.Fatalf("tokenless retry stored ConfirmedAt %v", st.ConfirmedAt)
	}
}

// TestRetryRebuildRechecksConnections (decision 13): a Retry of the old
// master's rebuild reads its connections again; the acknowledgement given
// when the job started does not count, only the Retry's own.
func TestRetryRebuildRechecksConnections(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	pid, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(pid, store.JobSucceeded)
	if err := e.st.SetCutoverPending(g.topo.ID, false); err != nil {
		t.Fatal(err)
	}
	greenGate(t, e, g.c.id) // the new master
	row := proto.ConnectionRow{Host: "10.0.0.9", User: "app", DB: "simrs", Count: 2, Kind: "sql"}
	g.m.reply("mysql.connections", proto.ConnectionsResult{Rows: []proto.ConnectionRow{row}, Typed: true, TakenAt: time.Now()})
	scriptReplicaTarget(g.m, "db-master", "clone")
	g.m.fail("mysql.preflight", "pemeriksaan gagal")
	g.c.reply("mysql.status", masterStatus())
	g.c.reply("mysql.createDumpUser", nil)
	g.c.reply("mysql.dropUser", nil)
	g.c.reply("mysql.sweepDumpUsers", proto.SweepDumpUsersResult{})
	id, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id,
		RebuildOldMaster: true, ConfirmWipe: true, AcceptConnections: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if st := e.storedState(id); !st.AcceptConnections {
		t.Fatal("the start's acknowledgement was not stored")
	}

	reads := g.m.count("mysql.connections")
	mark := g.m.mark()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrConnectionsRemain) {
		t.Fatalf("Retry without acknowledging the connections = %v, want ErrConnectionsRemain", err)
	}
	if n := g.m.count("mysql.connections"); n != reads+1 {
		t.Fatalf("connections read %d times by the retry, want 1", n-reads)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job after a refused retry = %+v", j)
	}
	// Only reads: the connections and root's approval.
	for _, c := range g.m.cmds(mark) {
		if c != "mysql.connections" && c != "mysql.rebuildApproval" {
			t.Fatalf("refused retry sent %s to the old master", c)
		}
	}
	// An unreadable list is not clear either.
	g.m.fail("mysql.connections", "login admin gagal")
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrConnectionsRemain) {
		t.Fatalf("Retry with unreadable connections = %v, want ErrConnectionsRemain", err)
	}
	// Without the token the connections are not even read.
	reads = g.m.count("mysql.connections")
	if err := e.r.Retry(id, JobAck{AcceptConnections: true}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Retry without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	if n := g.m.count("mysql.connections"); n != reads {
		t.Fatalf("an unconfirmed retry read the connections")
	}

	scriptReplicaTarget(g.m, "db-master", "clone")
	if err := e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true}); err != nil {
		t.Fatalf("acknowledged retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestApproveRebuildRechecksConnections (SP-1): approving the rebuild of
// the old master (here its wait to drop leftovers) reads its connections
// again, as job start and Retry do: with connections left and no
// acknowledgement the approval is refused, the job keeps waiting and
// nothing but the read reaches the old master; acknowledged, it runs.
func TestApproveRebuildRechecksConnections(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	pid, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(pid, store.JobSucceeded)
	if err := e.st.SetCutoverPending(g.topo.ID, false); err != nil {
		t.Fatal(err)
	}
	greenGate(t, e, g.c.id) // the new master
	g.m.reply("mysql.connections", proto.ConnectionsResult{Typed: true, TakenAt: time.Now()})
	scriptReplicaTarget(g.m, "db-master", "clone")
	g.m.fail("mysql.preflight", "pemeriksaan gagal")
	g.c.reply("mysql.status", masterStatus())
	g.c.reply("mysql.createDumpUser", nil)
	g.c.reply("mysql.dropUser", nil)
	g.c.reply("mysql.sweepDumpUsers", proto.SweepDumpUsersResult{})
	id, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id,
		RebuildOldMaster: true, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	// The job waits at its preflight to drop leftovers, for any length of
	// time; meanwhile an application connects again.
	j, _, _ := e.st.GetJob(id)
	if err := e.st.ReopenJob(id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(id, store.JobWaiting, j.CurrentStep, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	e.setState(id, func(st *jobState) { st.WaitReason = WaitWipe })
	row := proto.ConnectionRow{Host: "10.0.0.9", User: "app", DB: "simrs", Count: 2, Kind: "sql"}
	g.m.reply("mysql.connections", proto.ConnectionsResult{Rows: []proto.ConnectionRow{row}, Typed: true, TakenAt: time.Now()})

	reads := g.m.count("mysql.connections")
	mark := g.m.mark()
	if err := e.r.Approve(id, JobAck{Confirmed: true}); !errors.Is(err, ErrConnectionsRemain) {
		t.Fatalf("Approve without acknowledging the connections = %v, want ErrConnectionsRemain", err)
	}
	if n := g.m.count("mysql.connections"); n != reads+1 {
		t.Fatalf("connections read %d times by the approval, want 1", n-reads)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobWaiting {
		t.Fatalf("job after a refused approval = %+v", j)
	}
	// Only reads: the connections and root's approval.
	for _, c := range g.m.cmds(mark) {
		if c != "mysql.connections" && c != "mysql.rebuildApproval" {
			t.Fatalf("refused approval sent %s to the old master", c)
		}
	}
	// An unreadable list is not clear either.
	g.m.fail("mysql.connections", "login admin gagal")
	if err := e.r.Approve(id, JobAck{Confirmed: true}); !errors.Is(err, ErrConnectionsRemain) {
		t.Fatalf("Approve with unreadable connections = %v, want ErrConnectionsRemain", err)
	}

	scriptReplicaTarget(g.m, "db-master", "clone")
	if err := e.r.Approve(id, JobAck{Confirmed: true, AcceptConnections: true}); err != nil {
		t.Fatalf("acknowledged approval: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// A remove_databases that drops the data is confirmed when it is created
// (its Retry counts 24 hours from then); one that keeps the data is not.
func TestRemoveDatabasesDropConfirmedAtStart(t *testing.T) {
	for _, drop := range []bool{true, false} {
		t.Run(fmt.Sprintf("drop %v", drop), func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a", "b")
			before := time.Now()
			id, err := e.r.StartRemoveDatabases(context.Background(), r.id, []string{"b"}, drop)
			if err != nil {
				t.Fatal(err)
			}
			got := e.storedState(id).ConfirmedAt
			if drop && (got.Before(before) || got.After(time.Now())) {
				t.Fatalf("ConfirmedAt = %v, want the start time", got)
			}
			if !drop && !got.IsZero() {
				t.Fatalf("ConfirmedAt of a remove keeping the data = %v", got)
			}
			e.waitJob(id, store.JobSucceeded)
		})
	}
}

// failedCloneCreate is a create_replica by CLONE (the form's ConfirmWipe
// pre-approves it) whose first CLONE fails: the job fails at "Salin data".
func failedCloneCreate(t *testing.T, e *env) (r *fakeAgent, id string) {
	t.Helper()
	m, _ := e.readyMaster("db-master")
	r = e.replicaAgent("replica1", "clone")
	var clones atomic.Int32
	r.job("mysql.cloneFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		if clones.Add(1) == 1 {
			return nil, errors.New("koneksi ke donor terputus")
		}
		return proto.SnapshotResult{Method: "clone", Bytes: 300, GTIDExecuted: masterGTID}, nil
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if steps[j.CurrentStep].Name != "Salin data" {
		t.Fatalf("job failed at %q, want Salin data", steps[j.CurrentStep].Name)
	}
	e.waitIdle(id)
	return r, id
}

// TestRetryDumpCreateFailedAtCopyNeedsToken (FR-15, SP-7): a dump-based
// create that failed while copying loads over whatever the target holds
// on its retry: the retry needs a token and runs the preflight again
// before mysql.dumpFrom.
func TestRetryDumpCreateFailedAtCopyNeedsToken(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	var dumps atomic.Int32
	r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		if dumps.Add(1) == 1 {
			return nil, errors.New("koneksi ke master terputus")
		}
		return proto.SnapshotResult{Method: "dump", Bytes: 300, GTIDExecuted: masterGTID}, nil
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if steps[j.CurrentStep].Name != "Salin data" {
		t.Fatalf("job failed at %q, want Salin data", steps[j.CurrentStep].Name)
	}
	e.waitIdle(id)
	mark := r.mark()
	if err := e.r.Retry(id, JobAck{}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Retry without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	cmds := r.cmds(mark)
	pre, dump := slices.Index(cmds, "mysql.preflight"), slices.Index(cmds, "mysql.dumpFrom")
	if pre < 0 || dump < 0 || pre > dump {
		t.Fatalf("replica commands after the retry = %v, want mysql.preflight before mysql.dumpFrom", cmds)
	}
}

// TestCreateReplicaDropsUntilCopied (FR-15): a create_replica drops data
// (its Approve and Retry need a token) for as long as its copy is not made
// (no SnapshotGTID and no AdminReplaced), whatever its method, wipe list
// or wait; once copied, only a wipe list, a rebuild, or a wait to drop
// leftovers or for CLONE does.
func TestCreateReplicaDropsUntilCopied(t *testing.T) {
	for _, method := range []string{"", "dump", "clone"} {
		for _, gtid := range []string{"", "uuid:1-5"} {
			for _, replaced := range []bool{false, true} {
				for _, wipe := range [][]string{nil, {"a"}} {
					for _, wait := range []string{"", WaitWipe, WaitClone, WaitForeignSource, WaitReconnect, WaitRestart} {
						for _, rebuild := range []bool{false, true} {
							st := jobState{Method: method, SnapshotGTID: gtid, AdminReplaced: replaced, WipeList: wipe,
								WaitReason: wait, RebuildOldMaster: rebuild}
							copied := gtid != "" || replaced
							want := !copied || len(wipe) > 0 || rebuild || wait == WaitWipe || wait == WaitClone
							if got := dropsData(KindCreateReplica, st); got != want {
								t.Errorf("%+v: dropsData = %v, want %v", st, got, want)
							}
						}
					}
				}
			}
		}
	}
}

// TestRetryCloneCreateFailedAtCopyNeedsToken (ruling 16): mysql.cloneFrom
// replaces everything on the target, so "Ulangi" of a clone create that
// failed while copying needs a fresh confirmation, and the preflight runs
// again before the CLONE.
func TestRetryCloneCreateFailedAtCopyNeedsToken(t *testing.T) {
	e := newEnv(t)
	r, id := failedCloneCreate(t, e)
	if drops, err := e.r.DropsData(id); err != nil || !drops {
		t.Fatalf("DropsData = %v, %v; want true", drops, err)
	}
	before, _, _ := e.st.GetJob(id)
	mark := r.mark()
	if err := e.r.Retry(id, JobAck{}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Retry without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed || j.ParamsJSON != before.ParamsJSON {
		t.Fatalf("job changed by a refused retry: %+v", j)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)

	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	cmds := r.cmds(mark)
	pre, clone := slices.Index(cmds, "mysql.preflight"), slices.Index(cmds, "mysql.cloneFrom")
	if pre < 0 || clone < 0 || pre > clone {
		t.Fatalf("replica commands after the retry = %v, want mysql.preflight before mysql.cloneFrom", cmds)
	}
	if st := e.storedState(id); st.ConfirmedAt.IsZero() || time.Since(st.ConfirmedAt) > time.Minute {
		t.Fatalf("ConfirmedAt after the retry = %v", st.ConfirmedAt)
	}
}

// A clone create left by a failed CLONE holding some of the master's
// databases: the fresh preflight shows them as leftovers and waits for an
// approval (with a token), then copies by dump; no dead end.
func TestRetryHalfClonedTargetWaitsForApproval(t *testing.T) {
	e := newEnv(t)
	r, id := failedCloneCreate(t, e)
	scriptLeftovers(r, "dump", "a")
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	_, steps := e.waitJob(id, store.JobWaiting)
	if want := "database dari percobaan sebelumnya akan dihapus lalu disalin ulang dari master: a"; steps[4].Message != want {
		t.Fatalf("waiting message = %q, want %q", steps[4].Message, want)
	}
	e.waitIdle(id)
	if err := e.r.Approve(id, JobAck{}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Approve without confirmation = %v", err)
	}
	if err := e.r.Approve(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var drop proto.DropDatabasesParams
	r.params("mysql.dropDatabases", &drop)
	if !slices.Equal(drop.Databases, []string{"a"}) || r.count("mysql.dumpFrom") != 1 {
		t.Fatalf("dropDatabases = %v, dumps %d", drop.Databases, r.count("mysql.dumpFrom"))
	}
}

// The 24-hour limit holds for a clone create too.
func TestRetryCloneCreateRefusedAfter24h(t *testing.T) {
	e := newEnv(t)
	r, id := failedCloneCreate(t, e)
	e.setState(id, func(st *jobState) { st.ConfirmedAt = time.Now().Add(-25 * time.Hour) })
	mark := r.mark()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrConfirmStale) {
		t.Fatalf("Retry = %v, want ErrConfirmStale", err)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job after a refused retry = %+v", j)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)
}

// stepClock is a settable clock for a Runner built in a test.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *stepClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// TestJobLogRateLimited: a job writes at most maxJobLogPerMinute lines a
// minute; the lines over it are counted, and one P36 with the exact count
// is written when the next minute's first line comes or when the run
// ends (succeeded, failed, panicked or interrupted), before the lines
// that tell how the job ended, which are never cut. The clock set back
// starts a new minute; nothing locks up.
func TestJobLogRateLimited(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-master", "10.0.0.1")
	t0 := time.Date(2026, 11, 2, 9, 0, 5, 0, time.UTC)
	clk := &stepClock{t: t0}
	r := New(Deps{Store: e.st, Hub: e.hub, Publish: e.publish, Alerts: e.alerts,
		Logger: slog.New(slog.DiscardHandler), Now: clk.Now})
	t.Cleanup(r.Close)
	cut := func(n int) string { return fmt.Sprintf(textJobLogCut, maxJobLogPerMinute, n) }
	if cut(100) != "Log pekerjaan ini dibatasi 300 baris per menit; 100 baris dilewati." {
		t.Fatalf("P36 = %q", cut(100))
	}

	n := 0
	// runJob runs a one-step job whose step is body, from t0, and returns
	// its log lines.
	runJob := func(body func(jr *jobRun) error) []string {
		t.Helper()
		n++
		clk.Set(t0)
		id := fmt.Sprintf("log-%d", n)
		if err := e.st.CreateJob(store.Job{ID: id, Kind: KindPrepareMaster, ServerID: fa.id, ParamsJSON: "{}", CreatedAt: t0},
			[]string{"Langkah"}); err != nil {
			t.Fatal(err)
		}
		j, _, err := e.st.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		jr := &jobRun{r: r, lj: &liveJob{id: id, ctx: ctx, cancel: cancel}, job: j}
		jr.steps = []step{{title: "Langkah", fn: func(context.Context, bool) (outcome, error) {
			if err := body(jr); err != nil {
				return outcome{}, err
			}
			return outcome{status: store.StepDone}, nil
		}}}
		func() {
			defer func() { _ = recover() }()
			jr.run(0, false)
		}()
		lines, err := e.st.JobLog(id, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range lines {
			out = append(out, l.Message)
		}
		return out
	}
	write := func(jr *jobRun, k int, prefix string) {
		for i := range k {
			jr.logf("info", "%s %d", panelText(prefix), i)
		}
	}
	check := func(name string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: log tail = %q\nwant %q", name, got, want)
		}
	}
	count := func(lines []string, prefix string) int {
		k := 0
		for _, l := range lines {
			if strings.HasPrefix(l, prefix+" ") {
				k++
			}
		}
		return k
	}

	// 400 lines in one minute, then the job succeeds.
	got := runJob(func(jr *jobRun) error { write(jr, 400, "baris"); return nil })
	if c := count(got, "baris"); c != maxJobLogPerMinute || len(got) != maxJobLogPerMinute+2 {
		t.Fatalf("succeeded: %d lines of the step, %d in all", c, len(got))
	}
	check("succeeded", got[maxJobLogPerMinute:], cut(100), "Pekerjaan selesai.")

	// 350 lines, then the step fails: the failure is written after P36.
	got = runJob(func(jr *jobRun) error { write(jr, 350, "baris"); return errors.New("rusak") })
	check("failed", got[maxJobLogPerMinute:], cut(50), "Langkah: rusak")

	// The next minute's first line brings P36 of the minute before.
	got = runJob(func(jr *jobRun) error {
		write(jr, 310, "baris")
		clk.Set(t0.Add(time.Minute))
		write(jr, 2, "menit2")
		return nil
	})
	check("next minute", got[maxJobLogPerMinute:], cut(10), "menit2 0", "menit2 1", "Pekerjaan selesai.")

	// The clock set back an hour: a new minute at once.
	got = runJob(func(jr *jobRun) error {
		write(jr, 305, "baris")
		clk.Set(t0.Add(-time.Hour))
		write(jr, 1, "mundur")
		return nil
	})
	check("clock set back", got[maxJobLogPerMinute:], cut(5), "mundur 0", "Pekerjaan selesai.")

	// A panic in the step: P36 is still written as the run unwinds.
	got = runJob(func(jr *jobRun) error { write(jr, 320, "baris"); panic("boom") })
	check("panic", got[maxJobLogPerMinute:], cut(20))

	// Interrupted (Close, or a cancel): P36 is written before the run
	// returns.
	got = runJob(func(jr *jobRun) error {
		write(jr, 330, "baris")
		jr.lj.cancel()
		return context.Canceled
	})
	check("interrupted", got[maxJobLogPerMinute:], cut(30))

	// Nothing cut: no P36.
	got = runJob(func(jr *jobRun) error { write(jr, 5, "baris"); return nil })
	check("under the limit", got, "baris 0", "baris 1", "baris 2", "baris 3", "baris 4", "Pekerjaan selesai.")
}

// TestRunEndsWithItsFinalState: the job's final state (done, failed,
// waiting, canceled) is the last thing its run stores and publishes, and
// the run reads nothing of the Runner after it (not even the clock), with
// or without lines skipped by the log limit: a page that stops at the
// final state has every line, P36 and the end line included, and a test
// may change the Runner's hooks once it saw the state.
func TestRunEndsWithItsFinalState(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-master", "10.0.0.1")
	var (
		mu    sync.Mutex
		ended bool     // a final job_update was published
		late  []string // what came after it
	)
	publish := func(event string, data any) {
		mu.Lock()
		defer mu.Unlock()
		if ended {
			late = append(late, event)
		}
		if m, ok := data.(map[string]any); ok && event == "job_update" {
			if s, ok := m["status"].(string); ok && s != store.JobRunning {
				ended = true
			}
		}
	}
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if ended {
			late = append(late, "now")
		}
		return time.Now()
	}
	r := New(Deps{Store: e.st, Hub: e.hub, Publish: publish, Alerts: e.alerts,
		Logger: slog.New(slog.DiscardHandler), Now: now})
	t.Cleanup(r.Close)

	n := 0
	// newJob stores a one-step job and returns a run of it.
	newJob := func() *jobRun {
		t.Helper()
		n++
		id := fmt.Sprintf("end-%d", n)
		if err := e.st.CreateJob(store.Job{ID: id, Kind: KindPrepareMaster, ServerID: fa.id, ParamsJSON: "{}",
			CreatedAt: time.Now()}, []string{"Langkah"}); err != nil {
			t.Fatal(err)
		}
		j, _, err := e.st.GetJob(id)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		mu.Lock()
		ended, late = false, nil
		mu.Unlock()
		return &jobRun{r: r, lj: &liveJob{id: id, ctx: ctx, cancel: cancel}, job: j}
	}
	check := func(name string, jr *jobRun, status, lastLine string) {
		t.Helper()
		j, _, err := e.st.GetJob(jr.job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status != status {
			t.Errorf("%s: status %s, want %s", name, j.Status, status)
		}
		mu.Lock()
		if len(late) > 0 {
			t.Errorf("%s: after the final state: %q", name, late)
		}
		mu.Unlock()
		lines, err := e.st.JobLog(jr.job.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(lines) == 0 || lines[len(lines)-1].Message != lastLine {
			t.Errorf("%s: last log line %v, want %q", name, lines[len(lines)-max(len(lines)-1, 0):], lastLine)
		}
	}
	oneStep := func(jr *jobRun, lines int, out outcome, err error) {
		jr.steps = []step{{title: "Langkah", fn: func(context.Context, bool) (outcome, error) {
			for i := range lines {
				jr.logf("info", "baris %d", i)
			}
			return out, err
		}}}
		jr.run(0, false)
	}

	for _, lines := range []int{3, maxJobLogPerMinute + 40} {
		name := func(s string) string { return fmt.Sprintf("%s, %d lines", s, lines) }

		jr := newJob()
		oneStep(jr, lines, outcome{status: store.StepDone}, nil)
		check(name("succeeded"), jr, store.JobSucceeded, "Pekerjaan selesai.")

		jr = newJob()
		oneStep(jr, lines, outcome{}, errors.New("rusak"))
		check(name("failed"), jr, store.JobFailed, "Langkah: rusak")

		jr = newJob()
		oneStep(jr, lines, outcome{status: store.StepWaiting, message: "setujui"}, nil)
		check(name("waiting"), jr, store.JobWaiting, "Menunggu persetujuan: setujui")

		// Canceled while running: the run returns, then cancelJob ends the
		// job on the same goroutine (Runner.execute).
		jr = newJob()
		jr.steps = []step{{title: "Langkah", fn: func(context.Context, bool) (outcome, error) {
			for i := range lines {
				jr.logf("info", "baris %d", i)
			}
			jr.lj.cancel()
			return outcome{}, context.Canceled
		}}}
		jr.run(0, false)
		j, steps, err := e.st.GetJob(jr.job.ID)
		if err != nil {
			t.Fatal(err)
		}
		r.cancelJob(jr.lj, j, steps)
		check(name("canceled"), jr, store.JobCanceled, "Pekerjaan dibatalkan.")
	}
}
