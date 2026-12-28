package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// fakeHealth is the Monitor as the Runner sees it: scripted views, and
// CheckNow recorded. A server marked green (markGreen) reports what a
// healthy agent does for the gate: its view, or a healthy one when none is
// scripted, gets what its snapshot leaves out (greenView); a scripted view
// without a snapshot (an agent away) stays as it is.
type fakeHealth struct {
	mu     sync.Mutex
	views  map[int64]monitor.View
	checks []int64
	green  map[int64]bool
	st     *store.Store // the role pin of a green server; nil: none
	// answers: what the agent of a server says when CheckNow asks, stamped
	// with clock (time.Now when nil).
	answers map[int64]proto.HealthSnapshot
	clock   func() time.Time
	mute    map[int64]bool // CheckNow of these fails
}

func (h *fakeHealth) markGreen(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.green == nil {
		h.green = map[int64]bool{}
	}
	h.green[id] = true
}

// greenView is v (ok: scripted) of the green server id as a healthy agent
// reports it: the role pin of its role now (quarantined, master of a
// topology, else replica of one), its clock equal to the panel's when the report came,
// performance_schema on, half of the disk free and a backup an hour old.
// What the snapshot already says is kept.
func (h *fakeHealth) greenView(id int64, v monitor.View, ok bool) (monitor.View, bool) {
	if ok && v.Snap == nil {
		return v, ok
	}
	if !ok {
		v = monitor.View{ServerID: id, Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
			Snap: &proto.HealthSnapshot{MySQLOK: true}}
	}
	s := *v.Snap
	if s.RolePin == "" && h.st != nil {
		if srv, err := h.st.GetServer(id); err == nil && srv.Role == store.RoleQuarantined {
			// A quarantined server's agent pins quarantined, also while a
			// rebuild registered its replica row.
			s.RolePin = store.RoleQuarantined
		} else if _, err := h.st.GetTopologyByMaster(id); err == nil {
			s.RolePin = "master"
		} else if _, err := h.st.GetReplicaByServer(id); err == nil {
			s.RolePin = "replica"
		}
	}
	if s.ClockUnixMS == 0 {
		s.ClockUnixMS = v.ReceivedAt.UnixMilli()
	}
	if s.PerfSchema == nil {
		on := true
		s.PerfSchema = &on
	}
	if s.DiskTotal == 0 {
		s.DiskTotal, s.DiskFree = 1000, 500
	}
	if s.Backup == nil {
		s.Backup = &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 1024}
	}
	v.Snap = &s
	return v, true
}

func (h *fakeHealth) CheckNow(_ context.Context, id int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checks = append(h.checks, id)
	if h.mute[id] {
		return errors.New("no answer")
	}
	if snap, ok := h.answers[id]; ok {
		now := time.Now()
		if h.clock != nil {
			now = h.clock()
		}
		h.views[id] = monitor.View{ServerID: id, Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: now,
			ArrivedAt: now, Snap: &snap}
	}
	return nil
}

// answer makes the agent of id answer CheckNow with snap; nil: no answer.
func (h *fakeHealth) answer(id int64, snap *proto.HealthSnapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.answers == nil {
		h.answers = map[int64]proto.HealthSnapshot{}
	}
	if h.mute == nil {
		h.mute = map[int64]bool{}
	}
	h.mute[id] = snap == nil
	if snap == nil {
		delete(h.answers, id)
		delete(h.views, id)
		return
	}
	h.answers[id] = *snap
}

func (h *fakeHealth) View(id int64) (monitor.View, bool) {
	h.mu.Lock()
	v, ok := h.views[id]
	green := h.green[id]
	h.mu.Unlock()
	if green {
		return h.greenView(id, v, ok)
	}
	return v, ok
}

func (h *fakeHealth) set(id int64, v monitor.View) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v.ServerID = id
	h.views[id] = v
}

func (h *fakeHealth) checked() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.checks)
}

const (
	otherUUID = "5a33bc69-93ec-33a3-b02c-e01cc1641784"
	lagUUIDs  = masterUUID + ":1-118"
)

// promoteRig is a master with three ready replicas: c (the candidate,
// 10.0.0.2), b (10.0.0.3) and d (10.0.0.4), every agent online and every
// report fresh, the master Sehat.
type promoteRig struct {
	// jobForBox is the job the decision-box tests read.
	jobForBox string
	e         *env
	h         *fakeHealth
	m, c, b   *fakeAgent
	d         *fakeAgent
	topo      store.Topology
}

func healthyView(code, gtid string, replica *proto.ReplicaStatus) monitor.View {
	return monitor.View{Status: monitor.Status{Code: code}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: gtid, Replica: replica}}
}

func replicaView(executed, retrieved string) monitor.View {
	lag := int64(0)
	return monitor.View{Role: store.RoleReplica, Status: monitor.Status{Code: monitor.StatusSynced, LagSec: &lag}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: executed, ReadOnly: true, SuperReadOnly: true,
			Replica: &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", ExecutedGTID: executed, RetrievedGTID: retrieved}}}
}

func newPromoteRig(t *testing.T) *promoteRig {
	e := newEnv(t)
	h := e.health
	e.r.promoteCatchUp = 2 * time.Second
	e.r.sentReuse = 0 // a page view reads fresh unless a test asks for reuse
	m, topo := e.readyMaster("db-master")
	g := &promoteRig{e: e, h: h, m: m, topo: topo}
	h.set(m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	now := time.Now()
	m.reply("mysql.lockForPromote", proto.LockForPromoteResult{LockedAt: now, Deadline: now.Add(30 * time.Minute),
		ServerUUID: masterUUID, GTIDExecuted: masterGTID})
	m.reply("mysql.unlockPromote", nil)
	m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true})
	m.reply("mysql.binlogTail", proto.BinlogTailResult{GTIDExecuted: masterGTID, File: "binlog.000007", MySQLRunning: true})
	m.reply("mysql.releaseRole", nil)
	// The old master as the sent promote's Ulangi reads it (D16b): both
	// flags ON, as a locked master reads (row 5 of the table: send).
	m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: true, TLSAvailable: true})

	add := func(name, addr string, dbs ...string) *fakeAgent {
		fa := e.agent(name, addr)
		if _, err := e.st.AddReplica(topo.ID, fa.id, dbs); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SetReplicaState(fa.id, store.ReplicaReady, ""); err != nil {
			t.Fatal(err)
		}
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: true, Host: "10.0.0.1", Port: 3306})
		fa.reply("mysql.repoint", proto.RepointResult{IORunning: true})
		fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
			SuperReadOnly: true, ReadOnly: true, TLSAvailable: true})
		h.set(fa.id, replicaView(masterGTID, masterGTID))
		// Its link to the candidate once that is the master: the login
		// tests, and a verified receiver.
		e.giveCert(fa.id)
		scriptLink(fa, addr, targetUUID)
		// Any of them may be the new master.
		scriptAccounts(fa)
		return fa
	}
	g.c = add("cand", "10.0.0.2")
	g.b = add("rep-b", "10.0.0.3")
	g.d = add("rep-d", "10.0.0.4")
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g.c.statusUUID, g.b.statusUUID = targetUUID, targetUUID // either may be the new master
	g.c.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
	scriptAccounts(g.c)
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306,
		GTIDExecuted: masterGTID, SuperReadOnly: true, ReadOnly: true, TLSAvailable: true,
		// A replica until it is promoted: repointed by a later promote.
		Replica: &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true}})
	e.r.verifyIOWait = 200 * time.Millisecond
	// The swap step re-reads the new master's inventory.
	g.c.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
	g.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
		var p proto.PromoteParams
		json.Unmarshal(raw, &p)
		j.Logf("info", "replika dipromosikan (%s)", p.Mode)
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: p.Mode}, nil
	})
	greenGate(t, e, m.id, g.c.id, g.b.id, g.d.id)
	return g
}

// offline takes fa's agent away and its report with it.
func (g *promoteRig) offline(fa *fakeAgent) {
	fa.detach()
	g.h.set(fa.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}})
}

// offlineAtLock takes fa's agent away once the master is asked to lock: a
// replica that answered the consideration data (a planned promote refuses
// one it cannot read, T24c) and is gone by the time it is repointed.
func (g *promoteRig) offlineAtLock(fa *fakeAgent) {
	now := time.Now()
	g.m.on("mysql.lockForPromote", func(json.RawMessage) (any, error) {
		g.offline(fa)
		return proto.LockForPromoteResult{LockedAt: now, Deadline: now.Add(30 * time.Minute), ServerUUID: masterUUID,
			GTIDExecuted: masterGTID}, nil
	})
}

func (g *promoteRig) promotion() store.Promotion {
	g.e.t.Helper()
	p, err := g.e.st.LatestPromotion(g.topo.ID)
	if err != nil {
		g.e.t.Fatal(err)
	}
	return p
}

func plannedSteps() []string {
	return []string{"Buat login pemeriksaan di replika", "Kunci master", "Replika mengejar", "Jadikan master baru",
		"Karantina master lama", "Perbarui data panel", "Arahkan replika lain", "Selesai"}
}

func TestPromotePlannedStepsAndCommands(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// d is read-only but does not answer its probe of the master, and its
	// agent is gone by the time the replicas are repointed.
	g.d.fail("mysql.probeSource", "tidak terjangkau")
	g.offlineAtLock(g.d)
	ctx := context.Background()

	// d is unreachable: refused until the user accepts it.
	if _, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}); err == nil ||
		!strings.Contains(err.Error(), "rep-d") {
		t.Fatalf("StartPromote with an unreachable replica not accepted: %v", err)
	}
	e.seqMu.Lock()
	e.seq = nil
	e.seqMu.Unlock()
	id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindPromotePlanned || j.ServerID != g.m.id || j.TopologyID != g.topo.ID {
		t.Fatalf("job = %+v", j)
	}
	if got := stepNames(steps); !slices.Equal(got, plannedSteps()) {
		t.Fatalf("steps = %v", got)
	}
	if got := stepStatuses(steps); got[0] != store.StepSkipped || slices.ContainsFunc(got[1:], func(s string) bool { return s != store.StepDone }) {
		t.Fatalf("step statuses = %v", got)
	}

	// The commands, across the agents, in order (the probes and snapshots
	// of the consideration data come first).
	e.seqMu.Lock()
	var seq []string
	for _, s := range e.seq {
		if !strings.HasSuffix(s, "mysql.probeSource") && !strings.HasSuffix(s, "mysql.binlogTail") {
			seq = append(seq, s)
		}
	}
	e.seqMu.Unlock()
	wantCmds(t, "all agents", seq, []string{"cand mysql.status", "db-master mysql.tlsTrust", "db-master mysql.lockForPromote",
		"cand mysql.waitSynced", "cand mysql.tlsTrust", "cand mysql.promote", "db-master mysql.tlsTrust", "db-master mysql.quarantine",
		"cand mysql.inventory",
		// rep-b: its address as the new master sees it, its account there
		// and the login with it, then the repoint and the verified link.
		// (cand mysql.status: the fake Monitor keeps no server_uuid.)
		"rep-b mysql.testSourceLogin", "cand mysql.status", "cand mysql.ensureReplicaAccount", "rep-b mysql.testSourceLogin",
		"cand mysql.status",
		"rep-b mysql.tlsTrust", "rep-b mysql.repoint", "rep-b mysql.status", "cand mysql.recordReplicas"})

	var lock proto.LockForPromoteParams
	g.m.params("mysql.lockForPromote", &lock)
	if lock.TimeoutSec != 1800 || lock.Candidate.Host != "10.0.0.2" || lock.Candidate.Port != 3306 ||
		lock.Candidate.User != replUser || lock.Candidate.Password != replPW {
		t.Fatalf("lockForPromote params = %+v", lock)
	}
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.Mode != proto.PromotePlanned || pp.OldSource.Host != "10.0.0.1" || pp.OldSource.Port != 3306 ||
		pp.LockDeadline == nil || pp.ReplUser != replUser || pp.ReplPassword != replPW {
		t.Fatalf("promote params = %+v", pp)
	}
	// NotBefore lets a retry find this promotion in the candidate's record.
	if started := g.promotion().StartedAt; pp.NotBefore.IsZero() || pp.NotBefore.After(started) || started.Sub(pp.NotBefore) > 10*time.Minute {
		t.Fatalf("promote NotBefore = %v, promotion started %v", pp.NotBefore, started)
	}
	var w proto.WaitSyncedParams
	g.c.params("mysql.waitSynced", &w)
	if w.GTIDSet != masterGTID {
		t.Fatalf("waitSynced params = %+v", w)
	}
	var q proto.QuarantineParams
	g.m.params("mysql.quarantine", &q)
	if q.NewMaster.Host != "10.0.0.2" || q.NewMaster.Port != 3306 || q.NewMaster.Password != replPW {
		t.Fatalf("quarantine params = %+v", q)
	}
	var rp proto.RepointParams
	g.b.params("mysql.repoint", &rp)
	if rp.NewMaster.Host != "10.0.0.2" || rp.NewMaster.Port != 3306 || !rp.Verify || rp.CAPEM == "" || rp.NewMaster.User != replUser || rp.ReplUser == replUser || rp.ReplPassword == replPW {
		t.Fatalf("repoint params = %+v", rp)
	}

	// The panel's data: swapped, d waits for its agent, b follows c.
	topo, err := e.st.GetTopology(g.topo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if topo.MasterServerID != g.c.id || topo.SourceHost != "10.0.0.2" || topo.SourcePort != 3306 ||
		!topo.CutoverPending || topo.OldMasterServerID != g.m.id {
		t.Fatalf("topology after promote = %+v", topo)
	}
	// The address is recorded as set by the promote job (K25).
	if topo.SourceChangedBy != "job:"+id || topo.SourceChangedAt == nil || topo.SourceChangedAt.IsZero() {
		t.Fatalf("topology after promote: address set by %q at %v, want job:%s", topo.SourceChangedBy, topo.SourceChangedAt, id)
	}
	if srv, _ := e.st.GetServer(g.m.id); srv.Role != store.RoleQuarantined {
		t.Fatalf("old master role = %s", srv.Role)
	}
	if srv, _ := e.st.GetServer(g.c.id); srv.Role != store.RoleMaster {
		t.Fatalf("new master role = %s", srv.Role)
	}
	if _, err := e.st.GetReplicaByServer(g.c.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("candidate's replica row: %v", err)
	}
	if st := e.replica(g.d.id).State; st != store.ReplicaNeedsRepoint {
		t.Fatalf("offline replica state = %s, want needs_repoint", st)
	}
	if st := e.replica(g.b.id).State; st != store.ReplicaReady {
		t.Fatalf("repointed replica state = %s, want ready", st)
	}
	p := g.promotion()
	if p.Status != "done" || p.Mode != proto.PromotePlanned || p.OldMasterServerID != g.m.id || p.NewMasterServerID != g.c.id ||
		p.JobID != id || p.LockAt == nil || p.FinishedAt == nil || p.LastMasterGTID != masterGTID || QuarantinePending(p) {
		t.Fatalf("promotion = %+v", p)
	}
	// Only one promotion per topology at a time; the master is gone anyway.
	if _, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.c.id, CandidateServerID: g.b.id}); err == nil {
		t.Fatal("a second promote while cutover is pending was accepted")
	}
}

func TestPromotePlannedCatchUpTimeoutUnlocks(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	e.r.promoteCatchUp = 100 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 2 || !strings.Contains(j.Error, "Replika mengejar") {
		t.Fatalf("failed at %d: %q (%v)", j.CurrentStep, j.Error, stepStatuses(steps))
	}
	e.waitFor("unlockPromote", func() bool { return g.m.count("mysql.unlockPromote") == 1 })
	if g.c.count("mysql.promote") != 0 || g.m.count("mysql.quarantine") != 0 {
		t.Fatalf("promote went on: candidate %v, master %v", g.c.cmds(0), g.m.cmds(0))
	}
	var u proto.UnlockPromoteParams
	g.m.params("mysql.unlockPromote", &u)
	if u.Candidate.Host != "10.0.0.2" {
		t.Fatalf("unlock params = %+v", u)
	}
	topo, _ := e.st.GetTopology(g.topo.ID)
	if topo.MasterServerID != g.m.id || topo.CutoverPending {
		t.Fatalf("topology changed: %+v", topo)
	}
	if p := g.promotion(); p.Status != "failed" {
		t.Fatalf("promotion status = %s", p.Status)
	}
	// Before the send it needs a token, as its start did.
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry of a failed promote before the point of no return: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	// The retry took the lock again before waiting, and lifted it again.
	if g.m.count("mysql.lockForPromote") != 2 || g.m.count("mysql.unlockPromote") != 2 {
		t.Fatalf("master commands after retry: %v", g.m.cmds(0))
	}
}

func TestPromotePartialThenRetryResumes(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.m.fail("mysql.quarantine", "master lama tidak menjawab")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobPartial)
	if j.CurrentStep != 4 || steps[4].Status != store.StepFailed {
		t.Fatalf("partial at %d, steps %v", j.CurrentStep, stepStatuses(steps))
	}
	// Everything after the quarantine ran.
	if steps[5].Status != store.StepDone || steps[6].Status != store.StepDone {
		t.Fatalf("steps after the quarantine = %v", stepStatuses(steps))
	}
	if topo, _ := e.st.GetTopology(g.topo.ID); topo.MasterServerID != g.c.id {
		t.Fatalf("topology not swapped: %+v", topo)
	}
	if p := g.promotion(); p.Status != "partial" || !QuarantinePending(p) {
		t.Fatalf("promotion = %+v", p)
	}
	// A partial job cannot be canceled, only retried.
	if err := e.r.Cancel(id); !errors.Is(err, store.ErrJobFinished) {
		t.Fatalf("Cancel of a partial job: %v", err)
	}

	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.m.count("mysql.quarantine"); n != 2 {
		t.Fatalf("quarantine sent %d times, want 2", n)
	}
	if n := g.c.count("mysql.promote"); n != 1 {
		t.Fatalf("promote sent %d times, want 1", n)
	}
	if n := g.b.count("mysql.repoint"); n != 1 {
		t.Fatalf("b repointed %d times, want 1", n)
	}
	if p := g.promotion(); p.Status != "done" || QuarantinePending(p) {
		t.Fatalf("promotion after retry = %+v", p)
	}
}

func TestPromoteEmergencyQuarantineDeferredUntilOnline(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.offline(g.m)
	g.offline(g.d)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	ctx := context.Background()
	if _, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, Mode: proto.PromotePlanned,
		AcceptUnreachable: []int64{g.d.id}}); err == nil {
		t.Fatal("planned promote of an offline master accepted")
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindPromoteEmergency {
		t.Fatalf("kind = %s", j.Kind)
	}
	if got := stepNames(steps); !slices.Equal(got, []string{"Jadikan master baru", "Perbarui data panel", "Karantina master lama",
		"Arahkan replika lain", "Selesai"}) {
		t.Fatalf("steps = %v", got)
	}
	if steps[2].Status != store.StepSkipped {
		t.Fatalf("quarantine step = %s, want skipped (deferred)", steps[2].Status)
	}
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.Mode != proto.PromoteEmergency || pp.LockDeadline != nil {
		t.Fatalf("promote params = %+v", pp)
	}
	p := g.promotion()
	if !QuarantinePending(p) || p.Status != "done" {
		t.Fatalf("promotion = %+v", p)
	}
	if st := e.replica(g.d.id).State; st != store.ReplicaNeedsRepoint {
		t.Fatalf("d = %s", st)
	}

	// The old master comes back: quarantined at once.
	g.m.attach()
	g.h.answer(g.m.id, &proto.HealthSnapshot{RolePin: "master"})
	e.r.OnOnline(g.m.id)
	e.waitFor("quarantine", func() bool { return g.m.count("mysql.quarantine") == 1 })
	e.waitFor("quarantine recorded", func() bool { return !QuarantinePending(g.promotion()) })
	var q proto.QuarantineParams
	g.m.params("mysql.quarantine", &q)
	if q.NewMaster.Host != "10.0.0.2" {
		t.Fatalf("quarantine params = %+v", q)
	}
	// So does d: pointed at the new master.
	g.d.attach()
	e.r.OnOnline(g.d.id)
	e.waitFor("repoint", func() bool { return e.replica(g.d.id).State == store.ReplicaReady })
	if n := g.d.count("mysql.repoint"); n != 1 {
		t.Fatalf("d repointed %d times", n)
	}
	// Nothing more on a second reconnect.
	e.r.OnOnline(g.m.id)
	e.r.OnOnline(g.d.id)
	time.Sleep(50 * time.Millisecond)
	if g.m.count("mysql.quarantine") != 1 || g.d.count("mysql.repoint") != 1 {
		t.Fatalf("resent: quarantine %d, repoint %d", g.m.count("mysql.quarantine"), g.d.count("mysql.repoint"))
	}
}

// TestPendingQuarantineSentAfterSecondPromote (ruling D58): master A dies
// and an emergency promote A→C defers A's quarantine; C dies before A's
// agent returns and an emergency promote C→B moves the old-master marker
// to C. When A's agent connects it still gets mysql.quarantine, under the
// topology's current master B; the pending state ends only once the agent
// answered OK, and a failure keeps it pending for the next connect.
func TestPendingQuarantineSentAfterSecondPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	g.offline(g.m)
	g.offline(g.d)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("first promote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	first, err := e.st.PromotionByOldMaster(g.m.id)
	if err != nil || !QuarantinePending(first) {
		t.Fatalf("first promotion = %+v, %v; want its quarantine pending", first, err)
	}

	if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
		t.Fatal(err)
	}
	g.h.set(g.b.id, replicaView(masterGTID, masterGTID))
	g.emergencyOnC()
	id, err = e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("second promote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if _, err := e.st.GetTopologyByOldMaster(g.m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a topology still names the first old master: %v", err)
	}

	// A's agent connects; its quarantine fails: still pending.
	g.m.fail("mysql.quarantine", "master baru tidak bisa dibaca")
	g.m.attach()
	g.h.answer(g.m.id, &proto.HealthSnapshot{RolePin: "master"})
	e.r.OnOnline(g.m.id)
	e.waitFor("quarantine sent", func() bool { return g.m.count("mysql.quarantine") == 1 })
	e.waitFor("the failure recorded", func() bool {
		p, err := e.st.PromotionByOldMaster(g.m.id)
		for _, s := range PromotionServers(p) {
			if err == nil && s.Role == PromotionOldMaster && strings.Contains(s.Detail, "master baru tidak bisa dibaca") {
				return true
			}
		}
		return false
	})
	if p, err := e.st.PromotionByOldMaster(g.m.id); err != nil || !QuarantinePending(p) {
		t.Fatalf("after a failed quarantine: %+v, %v; want still pending", p, err)
	}
	var q proto.QuarantineParams
	g.m.params("mysql.quarantine", &q)
	if q.NewMaster.Host != "10.0.0.3" || q.NewMaster.Port != 3306 {
		t.Fatalf("quarantine params = %+v, want the topology's current master 10.0.0.3:3306", q)
	}

	// The next connect: the agent answers OK, the pending state ends.
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true})
	e.r.OnOnline(g.m.id)
	e.waitFor("quarantine recorded", func() bool {
		p, err := e.st.PromotionByOldMaster(g.m.id)
		return err == nil && !QuarantinePending(p)
	})
	if n := g.m.count("mysql.quarantine"); n != 2 {
		t.Fatalf("quarantine sent %d times, want 2", n)
	}
}

// TestPromoteViewWaitingMasterIsEmergency: a master whose agent connected
// again but has not reported since (Menunggu laporan pertama) is judged
// like one whose agent is away: its last report is old, so the mode is
// emergency, as before the waiting status existed.
func TestPromoteViewWaitingMasterIsEmergency(t *testing.T) {
	g := newPromoteRig(t)
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil || v.Mode != proto.PromotePlanned {
		t.Fatalf("healthy master: mode %q, err %v", v.Mode, err)
	}
	g.h.set(g.m.id, healthyView(monitor.StatusAwaitingReport, masterGTID, nil))
	v, err = g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatalf("PromoteView: %v", err)
	}
	if v.Mode != proto.PromoteEmergency {
		t.Fatalf("waiting master: mode %q, want emergency", v.Mode)
	}
}

// TestPromoteModeMatchesView: PromoteMode (no agent call) answers the mode
// PromoteView answers, for a healthy, a waiting and an offline master.
func TestPromoteModeMatchesView(t *testing.T) {
	g := newPromoteRig(t)
	check := func(want string) {
		t.Helper()
		mark := g.m.mark()
		if got := g.e.r.PromoteMode(g.m.id); got != want {
			t.Fatalf("PromoteMode = %q, want %q", got, want)
		}
		if cmds := g.m.cmds(mark); len(cmds) > 0 {
			t.Fatalf("PromoteMode called the agent: %v", cmds)
		}
		if v, err := g.e.r.PromoteView(context.Background(), g.m.id); err != nil || v.Mode != want {
			t.Fatalf("PromoteView mode %q, err %v; want %q", v.Mode, err, want)
		}
	}
	check(proto.PromotePlanned)
	g.h.set(g.m.id, healthyView(monitor.StatusAwaitingReport, masterGTID, nil))
	check(proto.PromoteEmergency)
	g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	check(proto.PromotePlanned)
	g.offline(g.m)
	check(proto.PromoteEmergency)
}

func TestPromoteViewMarksPartialAndMostCurrent(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// b follows only database a, and is 2 transactions behind with 1 of
	// them received but not applied.
	if err := e.st.SetReplicaDatabases(g.b.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	g.h.set(g.b.id, replicaView(lagUUIDs, masterUUID+":1-119"))
	g.offline(g.d)

	v, err := e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatalf("PromoteView: %v", err)
	}
	if v.Mode != proto.PromotePlanned || v.Branched || v.LastMasterGTID != masterGTID || v.BinlogTail == nil || v.WritePause == "" {
		t.Fatalf("view = %+v", v)
	}
	if got := g.h.checked(); !slices.Contains(got, g.m.id) || !slices.Contains(got, g.c.id) || !slices.Contains(got, g.b.id) {
		t.Fatalf("CheckNow for %v", got)
	}
	by := map[int64]Candidate{}
	for _, c := range v.Candidates {
		by[c.ServerID] = c
	}
	c, b, d := by[g.c.id], by[g.b.id], by[g.d.id]
	if !c.Eligible || !c.MostCurrent || c.Partial || c.GapToMaster != 0 || c.ProbeOK == nil || !*c.ProbeOK {
		t.Fatalf("candidate c = %+v", c)
	}
	if !b.Eligible || b.MostCurrent || !b.Partial || !slices.Equal(b.MissingDatabases, []string{"b"}) ||
		b.GapToMaster != 1 || b.ApplyBacklog != 1 {
		t.Fatalf("candidate b = %+v", b)
	}
	if d.Eligible || d.Reason != "Agent offline" || d.ProbeOK != nil || !d.Unread {
		t.Fatalf("candidate d = %+v", d)
	}
	// A planned promote reads every replica (T24c): d's agent back, its
	// report read-only.
	g.d.attach()
	g.h.set(g.d.id, replicaView(masterGTID, masterGTID))

	// A partial candidate needs AcceptPartial; an outdated agent is refused.
	if _, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id,
		AcceptUnreachable: []int64{g.d.id}}); err == nil || !strings.Contains(err.Error(), "sebagian") {
		t.Fatalf("partial candidate without AcceptPartial: %v", err)
	}
	e.r.d.Version = "1.2.3"
	if err := e.st.UpdateProbe(g.c.id, proto.ProbeResult{}, "1.2.2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateProbe(g.m.id, proto.ProbeResult{}, "1.2.3", time.Now()); err != nil {
		t.Fatal(err)
	}
	v, err = e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Candidates {
		if c.ServerID == g.c.id && (c.Eligible || c.Reason != "Agent perlu dimutakhirkan") {
			t.Fatalf("outdated candidate = %+v", c)
		}
	}
	if _, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		AcceptUnreachable: []int64{g.d.id}}); err == nil || !strings.Contains(err.Error(), "Agent perlu dimutakhirkan") {
		t.Fatalf("outdated candidate: %v", err)
	}
}

func TestPromoteViewBranchedNeedsAcceptance(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// The master is gone with no report kept; c and b each hold
	// transactions the other lacks.
	g.offline(g.m)
	g.offline(g.d)
	g.h.set(g.c.id, replicaView(masterUUID+":1-120,"+otherUUID+":1-2", masterUUID+":1-120"))
	g.h.set(g.b.id, replicaView(masterUUID+":1-121", masterUUID+":1-121"))
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "timeout"})
	}
	v, err := e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatalf("PromoteView: %v", err)
	}
	if v.Mode != proto.PromoteEmergency || !v.Branched || v.BinlogTail != nil {
		t.Fatalf("view = %+v", v)
	}
	for _, c := range v.Candidates {
		if c.MostCurrent {
			t.Fatalf("most current marked although branched: %+v", c)
		}
		if want := c.ServerID != g.d.id; c.Branched != want {
			t.Fatalf("candidate %s branched = %v, want %v", c.Name, c.Branched, want)
		}
	}
	accept := PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id, AcceptUnreachable: []int64{g.d.id}}
	if _, err := e.r.StartPromote(context.Background(), accept); err == nil || !strings.Contains(err.Error(), "bercabang") {
		t.Fatalf("StartPromote on branched replicas: %v", err)
	}
	if g.c.count("mysql.promote") != 0 {
		t.Fatal("promote sent")
	}

	// Chosen with the acceptance: b, holding what c lacks, is rebuilt.
	g.b.reply("mysql.repoint", proto.RepointResult{NeedsRebuild: true, Errant: masterUUID + ":121"})
	accept.AcceptBranched = true
	id, err := e.r.StartPromote(context.Background(), accept)
	if err != nil {
		t.Fatalf("StartPromote with AcceptBranched: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if st := e.replica(g.b.id).State; st != store.ReplicaNeedsRebuild {
		t.Fatalf("b = %s, want needs_rebuild", st)
	}
}

func TestPromoteRefusesWritableReplica(t *testing.T) {
	g := newPromoteRig(t)
	v := replicaView(masterGTID, masterGTID)
	v.Snap.SuperReadOnly = false
	g.h.set(g.b.id, v)
	g.b.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID})
	if _, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}); err == nil ||
		!strings.Contains(err.Error(), "Replika rep-b melaporkan bisa ditulis") {
		t.Fatalf("StartPromote with a writable replica: %v", err)
	}
}

// failedPromoteJob stores a running promote job cut off at step idx with
// st (a restart), and its promotion.
func (g *promoteRig) cutOffPromote(st jobState, idx int) (string, int64) {
	e := g.e
	e.t.Helper()
	promID, err := e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromotePlanned, OldMasterServerID: g.m.id,
		NewMasterServerID: g.c.id, StartedAt: time.Now(), Status: "running"})
	if err != nil {
		e.t.Fatal(err)
	}
	st.PromotionID, st.MasterServerID, st.CandidateServerID = promID, g.m.id, g.c.id
	id := fmt.Sprintf("%032x", promID+100)
	e.storeOldJob(id, KindPromotePlanned, g.m.id, g.topo.ID, plannedSteps(), st, idx, store.JobRunning)
	return id, promID
}

func TestPromoteResumeAfterRestart(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// Cut off while mysql.promote ran: the outcome is unknown, so partial.
	sent, sentProm := g.cutOffPromote(jobState{PromoteSent: true, LockTried: true}, 3)
	e.r.Resume(context.Background())
	if j, _, _ := e.st.GetJob(sent); j.Status != store.JobPartial {
		t.Fatalf("job cut off during the promote = %s, want partial", j.Status)
	}
	if p, _ := e.st.GetPromotion(sentProm); p.Status != "partial" {
		t.Fatalf("its promotion = %s", p.Status)
	}
	// A partial promotion blocks a new one.
	if _, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id}); err == nil ||
		!strings.Contains(err.Error(), "belum tuntas") {
		t.Fatalf("StartPromote after an unfinished promote: %v", err)
	}
}

func TestPromoteResumeBeforePromoteFails(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, prom := g.cutOffPromote(jobState{LockTried: true}, 2)
	e.r.Resume(context.Background())
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job cut off while catching up = %s, want failed", j.Status)
	}
	if p, _ := e.st.GetPromotion(prom); p.Status != "failed" {
		t.Fatalf("its promotion = %s", p.Status)
	}
}

func TestPromoteCancelRefusedOncePromoteSent(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.blockingJob("mysql.promote")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("promote agent job", func() bool { return g.c.startedJobs() == 1 })
	if err := e.r.Cancel(id); err == nil || !strings.Contains(err.Error(), "tidak bisa dibatalkan") {
		t.Fatalf("Cancel during the promote: %v", err)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobRunning {
		t.Fatalf("job = %s", j.Status)
	}
	if g.m.count("mysql.unlockPromote") != 0 {
		t.Fatal("master unlocked during the promote")
	}
}

func TestPromoteLockFailureStillUnlocks(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.m.fail("mysql.lockForPromote", "master sudah dikunci, tetapi server_uuid/gtid_executed gagal dibaca")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 1 || g.m.count("mysql.unlockPromote") != 1 {
		t.Fatalf("failed at %d; master %v", j.CurrentStep, g.m.cmds(0))
	}
}

func TestPromoteExpiredLockIsTakenAgain(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	// The first lock's deadline is already past (its guard may have lifted
	// it); the job does not trust it and locks again before the promote.
	var n int
	future := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	g.m.on("mysql.lockForPromote", func(json.RawMessage) (any, error) {
		n++
		deadline := time.Now().Add(-time.Minute)
		if n > 1 {
			deadline = future
		}
		return proto.LockForPromoteResult{LockedAt: time.Now(), Deadline: deadline, GTIDExecuted: masterGTID}, nil
	})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if g.m.count("mysql.lockForPromote") != 2 || pp.LockDeadline == nil || !pp.LockDeadline.Equal(future) {
		t.Fatalf("locks %d, promote deadline %v; want 2 and %v", g.m.count("mysql.lockForPromote"), pp.LockDeadline, future)
	}
}

func TestRepointNowNeedsRebuildState(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SwapMaster(g.topo.ID, g.m.id, g.c.id, "10.0.0.2", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	g.b.reply("mysql.repoint", proto.RepointResult{NeedsRebuild: true, Errant: otherUUID + ":1-3"})
	err := e.r.RepointNow(context.Background(), g.b.id)
	if !errors.Is(err, ErrNeedsRebuild) {
		t.Fatalf("RepointNow: %v", err)
	}
	rep := e.replica(g.b.id)
	if rep.State != store.ReplicaNeedsRebuild || !strings.Contains(rep.LastError, otherUUID) {
		t.Fatalf("replica = %+v", rep)
	}
	var rp proto.RepointParams
	g.b.params("mysql.repoint", &rp)
	if rp.NewMaster.Host != "10.0.0.2" || rp.NewMaster.User != replUser {
		t.Fatalf("repoint params = %+v", rp)
	}
	// Only a replica waiting for its repoint is repointed.
	if err := e.r.RepointNow(context.Background(), g.b.id); err == nil {
		t.Fatal("RepointNow of a needs_rebuild replica accepted")
	}
}

func TestPromoteFailureAtNewMasterUnlocksOrGoesPartial(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	failPromote := func() {
		g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
			return nil, errors.New("master lama tidak read-only")
		})
	}
	failPromote()
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	// The candidate is still read-only: the lock is lifted, the job fails.
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 3 || g.m.count("mysql.unlockPromote") != 1 {
		t.Fatalf("failed at %d; master %v", j.CurrentStep, g.m.cmds(0))
	}
	if p := g.promotion(); p.Status != "failed" {
		t.Fatalf("promotion = %s", p.Status)
	}

	// It fails again, but the candidate answers writable this time: past
	// the point of no return, nothing is undone and the job is partial.
	g.c.reply("mysql.status", proto.MySQLStatus{Port: 3306, GTIDExecuted: masterGTID})
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil { // not sent: a token
		t.Fatalf("Retry: %v", err)
	}
	j, _ = e.waitJob(id, store.JobPartial)
	if j.CurrentStep != 3 || g.m.count("mysql.lockForPromote") != 2 || g.m.count("mysql.unlockPromote") != 1 {
		t.Fatalf("partial at %d; master %v", j.CurrentStep, g.m.cmds(0))
	}
	if p := g.promotion(); p.Status != "partial" {
		t.Fatalf("promotion = %s", p.Status)
	}
	if err := e.r.Cancel(id); !errors.Is(err, store.ErrJobFinished) {
		t.Fatalf("Cancel of a partial promote: %v", err)
	}

	// The agent resumes its promote; the job finishes.
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, Resumed: true, Mode: proto.PromotePlanned}, nil
	})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if g.m.count("mysql.lockForPromote") != 2 {
		t.Fatalf("the master was locked again after the point of no return: %v", g.m.cmds(0))
	}
	if p := g.promotion(); p.Status != "done" {
		t.Fatalf("promotion = %s", p.Status)
	}
}

func TestPromoteRetrySupersededByTopologyChange(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	e.r.promoteCatchUp = 50 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Executed: lagUUIDs, Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	// Another promotion made b the master since.
	if err := e.st.SwapMaster(g.topo.ID, g.m.id, g.b.id, "10.0.0.3", 3306, "job:test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.r.Retry(id, JobAck{}); err == nil || !strings.Contains(err.Error(), "sudah berganti") {
		t.Fatalf("Retry after the master changed: %v", err)
	}
	if reason := e.r.Superseded(id); reason == "" {
		t.Fatal("Superseded is empty")
	}
}

// A planned promotion whose promote was sent, with an unknown outcome,
// retried after the lock's deadline: mysql.promote goes again directly
// (the candidate's agent verifies), not after a relock the quarantined
// old master would refuse; the swap follows.
func TestPromoteRetryAfterDeadlineSkipsRelock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var statusFails atomic.Bool
	g.c.on("mysql.status", func(json.RawMessage) (any, error) {
		if statusFails.Load() {
			return nil, errors.New("MySQL tidak menjawab")
		}
		return proto.MySQLStatus{Port: 3306, ReadOnly: true, SuperReadOnly: true}, nil
	})
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		statusFails.Store(true)
		return nil, errors.New("koneksi ke MySQL terputus")
	})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, _ := e.waitJob(id, store.JobPartial)
	if j.CurrentStep != 3 {
		t.Fatalf("partial at %d", j.CurrentStep)
	}

	// Past the lock's deadline; the guard quarantined the master, which
	// refuses a lock now. The candidate opened writes (Ulangi reads it
	// first) and answers from its promotion record.
	e.r.now = func() time.Time { return time.Now().Add(time.Hour) }
	g.c.reply("mysql.status", proto.MySQLStatus{Port: 3306, GTIDExecuted: masterGTID})
	g.m.fail("mysql.lockForPromote", "perintah mysql.lockForPromote hanya untuk server yang dipin sebagai master; server ini dipin sebagai quarantined")
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Resumed: true, Mode: proto.PromotePlanned}, nil
	})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := g.m.count("mysql.lockForPromote"); n != 1 {
		t.Fatalf("lockForPromote sent %d times, want 1 (no relock)", n)
	}
	if g.c.count("mysql.promote") != 2 {
		t.Fatalf("promote sent %d times", g.c.count("mysql.promote"))
	}
	if topo, _ := e.st.GetTopology(g.topo.ID); topo.MasterServerID != g.c.id {
		t.Fatalf("not swapped: %+v", topo)
	}
}

// The wait for the promote ends (the agent seemed to have lost the job)
// while the job is in fact still running: the candidate still reads
// read-only, but the job ends partial, not failed, and the lock stays.
func TestPromoteWaitEndsWhileAgentJobRuns(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.blockingJob("mysql.promote")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitFor("promote agent job", func() bool { return g.c.startedJobs() == 1 })
	g.c.forgetJobs.Store(1) // the next poll: "job tidak dikenal"; then running again
	j, _ := e.waitJob(id, store.JobPartial)
	if j.CurrentStep != 3 {
		t.Fatalf("partial at %d", j.CurrentStep)
	}
	if g.m.count("mysql.unlockPromote") != 0 {
		t.Fatal("master unlocked while the promote may still run")
	}
	if p := g.promotion(); p.Status != "partial" {
		t.Fatalf("promotion = %s", p.Status)
	}
	if !strings.Contains(e.jobLog(id), "masih berjalan") {
		t.Fatalf("log:\n%s", e.jobLog(id))
	}
}

// The start call of mysql.promote fails without an answer from the agent
// (it may have started the job): partial and the lock kept. Refused by
// the agent (a definite answer): failed and unlocked, as before.
func TestPromoteStartCallLostEndsPartial(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.blockingJob("mysql.promote")
	g.c.mu.Lock()
	g.c.dropReply = map[string]bool{"mysql.promote": true}
	g.c.mu.Unlock()
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, _ := e.waitJob(id, store.JobPartial)
	if j.CurrentStep != 3 || g.m.count("mysql.unlockPromote") != 0 {
		t.Fatalf("partial at %d; master %v", j.CurrentStep, g.m.cmds(0))
	}
	if p := g.promotion(); p.Status != "partial" {
		t.Fatalf("promotion = %s", p.Status)
	}
}

// A refusal carries no job id, so the start stays unanswered (spec 5.2):
// the candidate's agent saying no promote request is pending (this
// version) is what fails the job.
func TestPromoteStartRefusedFails(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.fail("mysql.promote", "master lama: password wajib diisi")
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
		SuperReadOnly: true, ReadOnly: true, TLSAvailable: true, PromoteRequest: new(false)})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 3 || g.m.count("mysql.unlockPromote") != 1 {
		t.Fatalf("failed at %d; master %v", j.CurrentStep, g.m.cmds(0))
	}
}

// TestPromoteNewMasterReadyForReplicas: the swap marks the new master's
// inventory MasterReady and re-reads it (its databases, copied after its
// inventory was taken), so "Buat replika" and the old master's rebuild
// start from it without "Siapkan master" or "Segarkan".
func TestPromoteNewMasterReadyForReplicas(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	// The candidate's inventory as connecting it as an empty replica
	// target left it: connected, never prepared, no database yet.
	if err := e.st.SetInventory(store.Inventory{ServerID: g.c.id, Connected: true, Version: "8.4.3", Series: "8.4",
		UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	fresh := e.replicaAgent("replica-new", "clone")
	if _, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: fresh.id}); err == nil {
		t.Fatal("Buat replika from a replica accepted")
	}

	id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if inv, err := e.st.GetInventory(g.c.id); err != nil || !inv.MasterReady || !inv.Connected || len(inv.Databases) != 2 {
		t.Fatalf("new master's inventory = %+v, %v", inv, err)
	}

	finished := func(id string) {
		e.waitFor("job "+id+" to end", func() bool {
			j, _, err := e.st.GetJob(id)
			return err == nil && (j.Status == store.JobSucceeded || j.Status == store.JobFailed)
		})
	}
	newID, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: fresh.id})
	if err != nil {
		t.Fatalf("Buat replika from the new master: %v", err)
	}
	finished(newID)

	if err := e.st.SetCutoverPending(g.topo.ID, false); err != nil {
		t.Fatal(err)
	}
	greenGate(t, e, g.c.id) // the new master
	g.m.reply("mysql.connections", proto.ConnectionsResult{Typed: true})
	// Root on the old master approved its rebuild.
	g.m.reply("mysql.rebuildApproval", proto.RebuildApprovalResult{Required: true, Approved: true,
		Source: "10.0.0.2:3306", Addr: "10.0.0.2"})
	// A failed rebuild ends that approval (R-203).
	g.m.reply("mysql.endRebuildApproval", proto.EndRebuildApprovalResult{Ended: true})
	rebuildID, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id,
		RebuildOldMaster: true})
	if err != nil {
		t.Fatalf("rebuild of the old master from the new master: %v", err)
	}
	finished(rebuildID)
}

// TestPromoteSwapInventoryRefreshFailureOnlyLogged: when the new master's
// inventory cannot be re-read, the swap step still succeeds (MasterReady
// set) and the job log tells the user to press Segarkan.
func TestPromoteSwapInventoryRefreshFailureOnlyLogged(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.c.on("mysql.inventory", func(json.RawMessage) (any, error) { return nil, errors.New("inventaris gagal dibaca") })
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if inv, err := e.st.GetInventory(g.c.id); err != nil || !inv.MasterReady {
		t.Fatalf("new master's inventory = %+v, %v; want MasterReady", inv, err)
	}
	if log := e.jobLog(id); !strings.Contains(log, "Tekan Segarkan") {
		t.Fatalf("job log lacks the Segarkan advice:\n%s", log)
	}
}

// emergencyAfterFailedPlanned runs a planned promotion to the candidate
// that fails in "Replika mengejar" with unlockPromote answering unlock,
// then takes the master's agent away (its replicas cannot reach it
// either), so that the master's status allows only an emergency.
func (g *promoteRig) emergencyAfterFailedPlanned(unlock func(json.RawMessage) (any, error)) {
	e := g.e
	e.r.promoteCatchUp = 100 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g.m.on("mysql.unlockPromote", unlock)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		e.t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitFor("unlockPromote", func() bool { return g.m.count("mysql.unlockPromote") == 1 })
	if p := g.promotion(); p.Status != promotionFailed {
		e.t.Fatalf("promotion status = %s, want failed", p.Status)
	}
	g.offline(g.m)
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
}

// TestPromoteEmergencyRefusedWhileLockMayStand (SEC-66): a planned
// promotion to X fails before the point of no return and its unlock fails
// (the master's agent dropped off); the master now only allows an
// emergency. An emergency promotion of Y is refused, saying from when it
// is possible and naming unlock-master, until the lock's deadline plus
// the guard's grace has passed.
func TestPromoteEmergencyRefusedWhileLockMayStand(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.emergencyAfterFailedPlanned(func(json.RawMessage) (any, error) {
		return nil, &proto.Error{Code: proto.CodeOffline, Message: "agent offline"}
	})
	deadline := *g.promotion().LockAt // the rig's lock: LockedAt + 30 min
	deadline = deadline.Add(30 * time.Minute)
	ctx := context.Background()
	_, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.b.id})
	if err == nil {
		t.Fatal("emergency promote while the earlier lock may stand was accepted")
	}
	until := deadline.Add(proto.PromoteLockGrace).Local().Format("02-01-2006 15:04:05")
	for _, part := range []string{"mungkin masih terkunci", "Promote darurat baru bisa dijalankan mulai " + until} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("refusal %q lacks %q", err, part)
		}
	}
	// The master does not answer here: the job page has nothing that can
	// open the lock, so the text names only the time.
	if strings.Contains(err.Error(), "Buka kunci promote") || !strings.HasSuffix(err.Error(), "sesudah tenggat kunci itu lewat.") {
		t.Errorf("refusal %q names Buka kunci promote or does not end at the time", err)
	}
	if strings.Contains(err.Error(), "memuat data") {
		t.Errorf("emergency refusal %q carries the data-load reason", err)
	}
	if g.b.count("mysql.promote") != 0 {
		t.Fatal("candidate Y was asked to promote")
	}
	// Past the deadline but within the grace: still refused.
	e.r.now = func() time.Time { return deadline.Add(30 * time.Second) }
	if _, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.b.id}); err == nil ||
		!strings.Contains(err.Error(), "mungkin masih terkunci") {
		t.Fatalf("emergency promote within the grace = %v, want refused", err)
	}
	// Past the deadline and the grace: the guard has decided; allowed.
	later := deadline.Add(proto.PromoteLockGrace + time.Second)
	e.r.now = func() time.Time { return later }
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		v := replicaView(masterGTID, masterGTID)
		v.ReceivedAt = later
		g.h.set(fa.id, v)
	}
	g.b.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
	})
	g.b.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.b.id})
	if err != nil {
		t.Fatalf("emergency promote after the deadline and grace: %v", err)
	}
	if j, _ := e.waitJob(id, store.JobSucceeded); j.Kind != KindPromoteEmergency {
		t.Fatalf("kind = %s", j.Kind)
	}
}

// TestPromoteEmergencyAllowedAfterConfirmedUnlock: the same failed planned
// promotion whose unlock the master's agent confirmed records it, and an
// emergency promotion is not held back by the old lock.
func TestPromoteEmergencyAllowedAfterConfirmedUnlock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.emergencyAfterFailedPlanned(func(json.RawMessage) (any, error) { return nil, nil })
	j, _, err := e.st.GetJob(g.promotion().JobID)
	if err != nil {
		t.Fatal(err)
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		t.Fatal(err)
	}
	if !st.LockUnlocked || st.LockTried || st.LockTriedAt == nil {
		t.Fatalf("job state after a confirmed unlock = %+v", st)
	}
	g.b.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
	})
	g.b.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.b.id})
	if err != nil {
		t.Fatalf("emergency promote after a confirmed unlock: %v", err)
	}
	if j, _ := e.waitJob(id, store.JobSucceeded); j.Kind != KindPromoteEmergency {
		t.Fatalf("kind = %s", j.Kind)
	}
}

// TestPromoteSendsLockRemaining (SEC-73): a planned mysql.promote carries
// the seconds left on the lock, counted on the panel when it is sent, with
// the deadline.
func TestPromoteSendsLockRemaining(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	var pp proto.PromoteParams
	g.c.params("mysql.promote", &pp)
	if pp.LockDeadline == nil || pp.LockRemainingSec == nil {
		t.Fatalf("promote params = %+v; want the deadline and the seconds left", pp)
	}
	if left := *pp.LockRemainingSec; left < 29*60 || left > 30*60 {
		t.Fatalf("lock_remaining_sec = %d, want about 1800", left)
	}
}

// TestRebuiltOldMasterIsNoLongerOldMaster (C-2): a completed rebuild of
// the old master clears it as the topology's old master, so a later
// failed attempt on that server is not taken for a failed rebuild and the
// server is not quarantined again; deleting an old master clears it too.
func TestRebuiltOldMasterIsNoLongerOldMaster(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if err := e.st.SetCutoverPending(g.topo.ID, false); err != nil {
		t.Fatal(err)
	}
	greenGate(t, e, g.c.id) // the new master
	if topo, err := e.st.GetTopologyByOldMaster(g.m.id); err != nil || topo.ID != g.topo.ID {
		t.Fatalf("old master before the rebuild: %+v, %v", topo, err)
	}
	// The old master's agent answers a rebuild like an empty target.
	scriptReplicaTarget(g.m, "db-master", "clone")
	g.c.reply("mysql.status", masterStatus())
	g.c.reply("mysql.createDumpUser", nil)
	g.c.reply("mysql.dropUser", nil)
	g.c.reply("mysql.sweepDumpUsers", proto.SweepDumpUsersResult{})
	g.m.reply("mysql.connections", proto.ConnectionsResult{Typed: true})
	rebuildID, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id,
		RebuildOldMaster: true, ConfirmWipe: true})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	e.waitJob(rebuildID, store.JobSucceeded)
	if _, err := e.st.GetTopologyByOldMaster(g.m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old master after the rebuild: %v, want none", err)
	}
	if srv, _ := e.st.GetServer(g.m.id); srv.Role != store.RoleReplica {
		t.Fatalf("rebuilt server role = %s, want replica", srv.Role)
	}
	// A later attempt on it that failed, then another: not quarantined.
	if err := e.st.SetReplicaState(g.m.id, store.ReplicaFailed, "uji"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id, TargetServerID: g.m.id}); err != nil {
		t.Fatalf("new attempt on the rebuilt server: %v", err)
	}
	if srv, _ := e.st.GetServer(g.m.id); srv.Role == store.RoleQuarantined {
		t.Fatal("rebuilt server quarantined again by a later attempt")
	}
}

// TestDeleteServerClearsOldMaster (C-2): deleting the old master leaves
// no topology naming it.
func TestDeleteServerClearsOldMaster(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if err := e.st.DeleteServer(g.m.id); err != nil {
		t.Fatal(err)
	}
	topo, err := e.st.GetTopology(g.topo.ID)
	if err != nil || topo.OldMasterServerID != 0 {
		t.Fatalf("topology after deleting the old master = %+v, %v", topo, err)
	}
}

// SEC-75: an agent error quoting row data on the promote paths (the
// quarantine, a repoint refusal, a receiver's IO error) reaches no step
// message, replicas.last_error, promotion detail, job error or job log
// uncensored.
func TestPromoteAgentErrorsCensored(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	const quoted = "Error 'Duplicate entry 'Budi' for key 'PRIMARY'' on query. Default database: 'rs'. Query: 'INSERT INTO p VALUES ('Budi')'"
	g.m.fail("mysql.quarantine", "quarantine: "+quoted)
	g.b.fail("mysql.repoint", "repoint: "+quoted)
	g.d.reply("mysql.repoint", proto.RepointResult{IORunning: false, IOError: "receiver: Duplicate entry 'Budi' for key 'k'"})
	g.d.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, ServerUUID: targetUUID, GTIDExecuted: masterGTID,
		ReadOnly: true, SuperReadOnly: true, Replica: &proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes"}})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobPartial)
	check := func(what, s string) {
		t.Helper()
		if strings.Contains(s, "Budi") {
			t.Errorf("%s holds Budi: %q", what, s)
		}
	}
	check("jobs.error", j.Error)
	sawQuarantine := false
	for _, s := range steps {
		check("step "+s.Name, s.Message)
		if s.Idx == 4 && strings.Contains(s.Message, "'…'") {
			sawQuarantine = true
		}
	}
	if !sawQuarantine {
		t.Errorf("quarantine step message = %q, want the censored agent error", steps[4].Message)
	}
	for _, fa := range []*fakeAgent{g.b, g.d} {
		rep, err := e.st.GetReplicaByServer(fa.id)
		if err != nil {
			t.Fatal(err)
		}
		check("replicas.last_error", rep.LastError)
	}
	if rep, _ := e.st.GetReplicaByServer(g.b.id); !strings.Contains(rep.LastError, "Arahkan ulang gagal") {
		t.Errorf("b last_error = %q, want the repoint failure", rep.LastError)
	}
	p := g.promotion()
	check("promotion replicas", p.ReplicasJSON)
	if !strings.Contains(p.ReplicasJSON, "receiver") || !strings.Contains(p.ReplicasJSON, "quarantine") {
		t.Errorf("promotion replicas = %s, want the censored details", p.ReplicasJSON)
	}
	lines, err := e.st.JobLog(id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		check("job log", l.Message)
	}
}

// TestRecordReplicasOutsideTargetLocks (FR-12): the new master records its
// replicas after the repoints, with no target lock held, so a hung agent's
// recordReplicas never holds back a quarantine or another repoint.
func TestRecordReplicasOutsideTargetLocks(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var held, calls atomic.Int32
	g.c.on("mysql.recordReplicas", func(json.RawMessage) (any, error) {
		calls.Add(1)
		e.r.targetMu.Lock()
		if len(e.r.targets) > 0 {
			held.Add(1)
		}
		e.r.targetMu.Unlock()
		return proto.RecordReplicasResult{}, nil
	})
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if calls.Load() == 0 {
		t.Fatal("the new master never recorded its replicas")
	}
	if n := held.Load(); n != 0 {
		t.Fatalf("mysql.recordReplicas ran %d times with a target lock held", n)
	}
}

// ---- a second promotion while the first old master is pending ----

// oldMasterPendingText is T4 for db-master.
const oldMasterPendingText = "master lama db-master dari promote sebelumnya belum dibangun ulang atau dihapus; selesaikan itu dulu"

// quarantinedReason is T24, the reason a quarantined server with a replica
// row cannot be chosen.
const quarantinedReason = "Master lama yang dikarantina"

// secondPromoteRig is a promote rig after a planned promotion of c and its
// cutover: c is the healthy master, b and d its replicas, m the
// quarantined old master (read-only, as its quarantine leaves it) the
// topology still names.
func secondPromoteRig(t *testing.T) *promoteRig {
	t.Helper()
	g := rebuildRig(t)
	g.h.set(g.c.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	g.c.reply("mysql.binlogTail", proto.BinlogTailResult{GTIDExecuted: masterGTID, File: "binlog.000003", MySQLRunning: true})
	g.h.set(g.m.id, monitor.View{Role: store.RoleQuarantined, Status: monitor.Status{Code: monitor.StatusQuarantined},
		ReceivedAt: time.Now(), Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: masterGTID, SuperReadOnly: true}})
	for _, fa := range []*fakeAgent{g.b, g.d} {
		g.h.set(fa.id, replicaView(masterGTID, masterGTID))
	}
	greenGate(t, g.e, g.c.id, g.b.id, g.d.id)
	return g
}

// marks is every rig agent's call count.
func (g *promoteRig) marks() map[*fakeAgent]int {
	out := map[*fakeAgent]int{}
	for _, fa := range []*fakeAgent{g.m, g.c, g.b, g.d} {
		out[fa] = fa.mark()
	}
	return out
}

// wantNoCommands fails when any rig agent received a command since from.
func (g *promoteRig) wantNoCommands(t *testing.T, from map[*fakeAgent]int) {
	t.Helper()
	for fa, n := range from {
		if got := fa.cmds(n); len(got) > 0 {
			t.Errorf("%s received %v", fa.name, got)
		}
	}
}

// emergencyOnC makes the master c unreachable (only an emergency is
// possible) and b ready to be promoted in one.
func (g *promoteRig) emergencyOnC() {
	g.offline(g.c)
	g.b.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
	})
	g.b.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
}

// TestPlannedPromoteRefusedWhileOldMasterPending (spec 5.1, T4): while the
// topology's old master is quarantined, without a replica row, with a
// running or waiting rebuild's row or with a failed one, a planned
// promotion is refused with T4 before any agent is asked anything and
// before anything is stored; resolved from the master's status ("" mode)
// it is refused under the lock before any promote command.
func TestPlannedPromoteRefusedWhileOldMasterPending(t *testing.T) {
	for _, row := range []string{"", store.ReplicaCreating, store.ReplicaFailed} {
		t.Run("row "+row, func(t *testing.T) {
			g := secondPromoteRig(t)
			e := g.e
			if row != "" {
				if _, err := e.st.AddReplica(g.topo.ID, g.m.id, nil); err != nil {
					t.Fatal(err)
				}
				if err := e.st.SetReplicaState(g.m.id, row, ""); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			v, err := e.r.PromoteView(ctx, g.c.id)
			if err != nil {
				t.Fatal(err)
			}
			if v.Mode != proto.PromotePlanned || v.PendingOldMaster != "db-master" {
				t.Fatalf("view mode %s, pending old master %q", v.Mode, v.PendingOldMaster)
			}
			checks := len(g.h.checked())
			from := g.marks()
			_, err = e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.c.id, CandidateServerID: g.b.id, Mode: proto.PromotePlanned})
			if err == nil || err.Error() != oldMasterPendingText || !errors.Is(err, errOldMasterPending) {
				t.Fatalf("planned promote = %v, want %q", err, oldMasterPendingText)
			}
			g.wantNoCommands(t, from)
			if n := len(g.h.checked()); n != checks {
				t.Errorf("reports asked for: %v", g.h.checked()[checks:])
			}
			// The mode the master's status allows (planned): refused under
			// the lock, before any promote command.
			from = g.marks()
			_, err = e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.c.id, CandidateServerID: g.b.id})
			if err == nil || err.Error() != oldMasterPendingText {
				t.Fatalf("promote in the status's mode = %v, want %q", err, oldMasterPendingText)
			}
			for fa, n := range from {
				for _, cmd := range fa.cmds(n) {
					switch cmd {
					case "mysql.binlogTail", "mysql.probeSource": // the consideration data's reads
					default:
						t.Errorf("%s received %s", fa.name, cmd)
					}
				}
			}
			if p := g.promotion(); p.OldMasterServerID != g.m.id {
				t.Fatalf("a promotion was stored: %+v", p)
			}
			if _, busy, err := e.st.ActiveJobForTopology(g.topo.ID); err != nil || busy {
				t.Fatalf("a job was stored: %v, %v", busy, err)
			}
		})
	}
	// An old master that is gone, or no longer quarantined, holds nothing
	// back.
	g := secondPromoteRig(t)
	if err := g.e.st.DeleteServer(g.m.id); err != nil {
		t.Fatal(err)
	}
	v, err := g.e.r.PromoteView(context.Background(), g.c.id)
	if err != nil || v.PendingOldMaster != "" {
		t.Fatalf("view after the old master was deleted: %q, %v", v.PendingOldMaster, err)
	}
}

// TestEmergencyPromoteNotRefused (spec 5.1, T5): an emergency promotion is
// never held back by a pending old master: the view names it, and the
// promotion runs; the topology's old master is then the master it
// replaced.
func TestEmergencyPromoteNotRefused(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	g.emergencyOnC()
	ctx := context.Background()
	v, err := e.r.PromoteView(ctx, g.c.id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Mode != proto.PromoteEmergency || v.PendingOldMaster != "db-master" {
		t.Fatalf("view mode %s, pending old master %q", v.Mode, v.PendingOldMaster)
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency})
	if err != nil {
		t.Fatalf("emergency promote with a pending old master: %v", err)
	}
	if j, _ := e.waitJob(id, store.JobSucceeded); j.Kind != KindPromoteEmergency {
		t.Fatalf("kind = %s", j.Kind)
	}
	topo, err := e.st.GetTopology(g.topo.ID)
	if err != nil || topo.MasterServerID != g.b.id || topo.OldMasterServerID != g.c.id {
		t.Fatalf("topology after = %+v, %v", topo, err)
	}
	if got := roleNow(e, g.m.id); got != store.RoleQuarantined {
		t.Fatalf("first old master role = %s, want quarantined", got)
	}
}

// TestPromoteScreenNamesQuarantinedCandidate (spec 5.1, T24): a
// quarantined server with a replica row is a candidate that cannot be
// chosen, for T24 whatever its row's state or its agent; a request naming
// it anyway is refused before any agent is asked anything.
func TestPromoteScreenNamesQuarantinedCandidate(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	failedRebuild(t, g, "mysql.preflight")
	g.emergencyOnC()
	ctx := context.Background()
	v, err := e.r.PromoteView(ctx, g.c.id)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(v.Candidates, func(c Candidate) bool { return c.ServerID == g.m.id })
	if i < 0 {
		t.Fatalf("candidates %+v lack db-master", v.Candidates)
	}
	if c := v.Candidates[i]; c.Eligible || c.Reason != quarantinedReason || c.ProbeOK != nil || c.ProbeErr != "" {
		t.Fatalf("db-master candidate = %+v", c)
	}
	if g.m.count("mysql.probeSource") != 0 {
		t.Fatal("the quarantined server was asked to probe the master")
	}
	g.m.detach()
	v, err = e.r.PromoteView(ctx, g.c.id)
	if err != nil {
		t.Fatal(err)
	}
	if c := v.Candidates[slices.IndexFunc(v.Candidates, func(c Candidate) bool { return c.ServerID == g.m.id })]; c.Reason != quarantinedReason {
		t.Fatalf("offline db-master candidate reason = %q", c.Reason)
	}
	g.m.attach()
	from := g.marks()
	checks := len(g.h.checked())
	_, err = e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.c.id, CandidateServerID: g.m.id, Mode: proto.PromoteEmergency})
	if want := "db-master tidak bisa dipromosikan: " + quarantinedReason; err == nil || err.Error() != want {
		t.Fatalf("promote of the quarantined server = %v, want %q", err, want)
	}
	g.wantNoCommands(t, from)
	if n := len(g.h.checked()); n != checks {
		t.Errorf("reports asked for: %v", g.h.checked()[checks:])
	}
}

// TestOldMasterAfterSecondPromote (spec 5.1): after an emergency promotion
// while the first old master's rebuild had failed, no topology names that
// server; it keeps the role quarantined, so Periksa is refused with the
// existing text, Ulangi of its rebuild is refused because the topology's
// master changed, and deleting it works, with job.cancel for the agent job
// stored on its rebuild.
func TestOldMasterAfterSecondPromote(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	rebuild := failedRebuild(t, g, "mysql.preflight")
	e.setState(rebuild, func(st *jobState) {
		st.AgentServerID, st.AgentJobID, st.AgentCmd = g.m.id, "agent-copy-9", "mysql.cloneFrom"
	})
	g.emergencyOnC()
	ctx := context.Background()
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency})
	if err != nil {
		t.Fatalf("second promote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if _, err := e.st.GetTopologyByOldMaster(g.m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a topology still names the first old master: %v", err)
	}
	if got := roleNow(e, g.m.id); got != store.RoleQuarantined {
		t.Fatalf("first old master role = %s, want quarantined", got)
	}
	if rep, err := e.st.GetReplicaByServer(g.m.id); err != nil || rep.State != store.ReplicaFailed {
		t.Fatalf("first old master row = %+v, %v; want failed", rep, err)
	}
	from := g.marks()
	if _, err := e.r.StartLeftover(ctx, g.m.id); err == nil || err.Error() != "server ini bukan lagi master lama sebuah topologi" {
		t.Fatalf("Periksa = %v", err)
	}
	g.wantNoCommands(t, from)
	if err := e.r.Retry(rebuild, JobAck{Confirmed: true, AcceptConnections: true}); err == nil ||
		!strings.Contains(err.Error(), "master topologi ini sudah berganti sejak pekerjaan ini dibuat") {
		t.Fatalf("Ulangi = %v", err)
	}
	mark := g.m.mark()
	if err := e.r.DeleteServer(ctx, g.m.id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	wantCmds(t, "first old master", g.m.cmds(mark), []string{"job.cancel"})
	var p proto.JobIDParams
	g.m.params("job.cancel", &p)
	if p.JobID != "agent-copy-9" {
		t.Fatalf("job.cancel for %q", p.JobID)
	}
	if _, err := e.st.GetServer(g.m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("server after the delete: %v", err)
	}
}

// quarantinedView is the report of a quarantined old master with
// gtid_executed gtid and super_read_only as given.
func quarantinedView(gtid string, superReadOnly bool) monitor.View {
	return monitor.View{Role: store.RoleQuarantined, Status: monitor.Status{Code: monitor.StatusQuarantined},
		ReceivedAt: time.Now(), Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: gtid, SuperReadOnly: superReadOnly}}
}

// TestEmergencyPromoteIgnoresWritableOldMaster (spec 5.1): an earlier old
// master, quarantined with a failed row and writable in its last report
// (a failed rebuild's load lifted read-only), does not hold back an
// emergency promotion: it is accepted, the job sends that server nothing,
// the promotion ends complete, and the server keeps its role and row while
// the marker moves on. An ordinary writable replica still refuses a
// promotion with the existing text.
func TestEmergencyPromoteIgnoresWritableOldMaster(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	failedRebuild(t, g, "mysql.preflight")
	g.h.set(g.m.id, quarantinedView(masterGTID, false))
	g.emergencyOnC()
	ctx := context.Background()
	mark, checks := g.m.mark(), len(g.h.checked())
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency})
	if err != nil {
		t.Fatalf("emergency promote with a writable quarantined old master: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if got := g.m.cmds(mark); len(got) > 0 {
		t.Errorf("the quarantined server received %v", got)
	}
	if slices.Contains(g.h.checked()[checks:], g.m.id) {
		t.Error("a report of the quarantined server was asked for")
	}
	if p := g.promotion(); p.Status != promotionDone || p.OldMasterServerID != g.c.id {
		t.Fatalf("promotion = %+v, want done", p)
	}
	if got := roleNow(e, g.m.id); got != store.RoleQuarantined {
		t.Fatalf("role = %s, want quarantined", got)
	}
	if rep, err := e.st.GetReplicaByServer(g.m.id); err != nil || rep.State != store.ReplicaFailed {
		t.Fatalf("row = %+v, %v; want failed", rep, err)
	}
	if _, err := e.st.GetTopologyByOldMaster(g.m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("marker = %v, want gone", err)
	}

	// No pending old master, an ordinary writable replica: refused as before.
	g2 := newPromoteRig(t)
	v := replicaView(masterGTID, masterGTID)
	v.Snap.SuperReadOnly = false
	g2.h.set(g2.b.id, v)
	g2.b.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID})
	_, err = g2.e.r.StartPromote(ctx, PromoteParams{MasterServerID: g2.m.id, CandidateServerID: g2.c.id, Mode: proto.PromotePlanned})
	if want := "Replika rep-b melaporkan bisa ditulis (super_read_only mati), jadi mungkin sudah menjadi master"; err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("planned promote with a writable replica = %v, want %q", err, want)
	}
}

// TestOldMasterLeftoverNotBranched (spec 5.1): an earlier old master
// holding transactions no replica has (its leftover data), quarantined
// with a failed row, does not make the replicas branched, needs no
// AcceptBranched, has no gaps of its own and is not the most current.
func TestOldMasterLeftoverNotBranched(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	failedRebuild(t, g, "mysql.preflight")
	g.h.set(g.m.id, quarantinedView(masterUUID+":1-100,"+otherUUID+":1-5", true))
	g.emergencyOnC()
	// The master's last report is known: the gaps are counted against it.
	g.h.set(g.c.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: masterGTID, ServerUUID: targetUUID}})
	ctx := context.Background()
	v, err := e.r.PromoteView(ctx, g.c.id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Branched {
		t.Fatal("view branched by the quarantined old master")
	}
	for _, c := range v.Candidates {
		if c.ServerID == g.m.id {
			if c.Eligible || c.Reason != quarantinedReason || c.MostCurrent || c.Branched || c.Writable ||
				c.GapToMaster != 0 || c.GapToLastReport != 0 || c.ApplyBacklog != 0 || c.Partial {
				t.Fatalf("quarantined candidate = %+v", c)
			}
			continue
		}
		if !c.Eligible || !c.MostCurrent || c.Branched || c.GapToMaster != 0 {
			t.Fatalf("replica candidate = %+v", c)
		}
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency})
	if err != nil {
		t.Fatalf("emergency promote without AcceptBranched: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	if rep, err := e.st.GetReplicaByServer(g.m.id); err != nil || rep.State != store.ReplicaFailed {
		t.Fatalf("row = %+v, %v; want failed", rep, err)
	}
}

// TestBusyLabelForQuarantinedOldMaster: a promote refused because the
// quarantined old master's row has an unfinished job names it "master
// lama", not "replika".
func TestBusyLabelForQuarantinedOldMaster(t *testing.T) {
	g := secondPromoteRig(t)
	e := g.e
	failedRebuild(t, g, "mysql.preflight")
	g.emergencyOnC()
	if err := e.st.CreateJob(store.Job{ID: "6666666666666666666666666666666a", Kind: KindMySQLTLS, ServerID: g.m.id,
		ParamsJSON: "{}", CreatedAt: time.Now()}, mysqlTLSStepNames()); err != nil {
		t.Fatal(err)
	}
	_, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.c.id, CandidateServerID: g.b.id,
		Mode: proto.PromoteEmergency})
	if !errors.Is(err, ErrBusy) || !strings.HasPrefix(err.Error(), "master lama db-master ") {
		t.Fatalf("StartPromote with the old master busy = %v, want busy naming master lama db-master", err)
	}
}

// agentAnswerConn answers cmd with err as the agent's answer (an
// *hub.AgentError, as the hub hands an agent's error on) or, for a plain
// *proto.Error, as the hub's own failure; other commands go to Conn.
type agentAnswerConn struct {
	hub.Conn
	cmd string
	err error
}

func (c agentAnswerConn) Call(ctx context.Context, cmd string, params, result any) error {
	if cmd == c.cmd {
		return c.err
	}
	return c.Conn.Call(ctx, cmd, params, result)
}

// TestAgentSentOfflineIsNotDisconnect: an agent answering mysql.quarantine
// or mysql.repoint with the code offline answered: the quarantine step
// fails (it is not skipped as deferred) while the quarantine stays pending
// for the resend, and the replica records the failure; a link that really
// dropped still defers both.
func TestAgentSentOfflineIsNotDisconnect(t *testing.T) {
	for _, sent := range []bool{true, false} {
		name := "hub"
		if sent {
			name = "agent"
		}
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			var err error = &proto.Error{Code: proto.CodeOffline, Message: "koneksi agent terputus"}
			if sent {
				err = &hub.AgentError{Err: &proto.Error{Code: proto.CodeOffline, Message: "koneksi agent terputus"}}
			}
			e.hub.Attach(g.m.id, agentAnswerConn{Conn: g.m.conn, cmd: "mysql.quarantine", err: err})
			e.hub.Attach(g.b.id, agentAnswerConn{Conn: g.b.conn, cmd: "mysql.repoint", err: err})
			id, perr := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
			if perr != nil {
				t.Fatalf("StartPromote: %v", perr)
			}
			if sent {
				_, steps := e.waitJob(id, store.JobPartial)
				e.waitIdle(id)
				if steps[4].Status != store.StepFailed || strings.HasPrefix(steps[4].Message, "tertunda: agent master lama terputus") {
					t.Errorf("quarantine step = %s %q, want failed", steps[4].Status, steps[4].Message)
				}
				if !QuarantinePending(g.promotion()) {
					t.Error("quarantine not pending after the failure: it would not be resent")
				}
				if rep := e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint ||
					!strings.HasPrefix(rep.LastError, "Arahkan ulang gagal: ") {
					t.Errorf("b = %s %q, want needs_repoint with the failure", rep.State, rep.LastError)
				}
				return
			}
			_, steps := e.waitJob(id, store.JobSucceeded)
			e.waitIdle(id)
			if steps[4].Status != store.StepSkipped || !strings.HasPrefix(steps[4].Message, "tertunda: agent master lama terputus") {
				t.Errorf("quarantine step = %s %q, want skipped as deferred", steps[4].Status, steps[4].Message)
			}
			if rep := e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint || strings.HasPrefix(rep.LastError, "Arahkan ulang gagal") {
				t.Errorf("b = %s %q, want needs_repoint waiting", rep.State, rep.LastError)
			}
		})
	}
}

// emergencyRig is a promote rig whose master is gone (emergency): c and b
// cannot reach it, d's agent is offline.
func emergencyRig(t *testing.T) *promoteRig {
	g := newPromoteRig(t)
	g.offline(g.m)
	g.offline(g.d)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	return g
}

// noPromotionStarted fails when g's topology has a promotion or an
// unfinished job.
func noPromotionStarted(t *testing.T, g *promoteRig) {
	t.Helper()
	if _, err := g.e.st.LatestPromotion(g.topo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused promote recorded a promotion: %v", err)
	}
	if _, busy, err := g.e.st.ActiveJobForTopology(g.topo.ID); err != nil || busy {
		t.Fatalf("a refused promote left a job: %v, %v", busy, err)
	}
}

// TestEmergencyPromoteNeedsDeadMasterTick (D5): an emergency promote
// without the tick that the old master is dead or cut off is refused with
// ErrOldMasterAck before anything is written, whether the mode was posted
// or follows the master's state; with the tick it runs. A planned promote
// does not ask for it.
func TestEmergencyPromoteNeedsDeadMasterTick(t *testing.T) {
	ctx := context.Background()
	g := emergencyRig(t)
	e := g.e
	for _, mode := range []string{proto.PromoteEmergency, ""} {
		marks := markAll(e)
		_, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, Mode: mode,
			AcceptUnreachable: []int64{g.d.id}})
		if !errors.Is(err, ErrOldMasterAck) {
			t.Fatalf("mode %q without the tick = %v, want ErrOldMasterAck", mode, err)
		}
		noPromotionStarted(t, g)
		onlyCmds(t, marks, "mysql.probeSource", "mysql.status") // the consideration data's probes and live reads
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}, OldMasterDeadAck: true})
	if err != nil {
		t.Fatalf("emergency promote with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)

	// Planned: never asked.
	g = newPromoteRig(t)
	id, err = g.e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromotePlanned, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("planned promote without the dead-master tick: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// TestEmergencyPromoteStartsWithEveryRowRed: the master's agent is
// connected but its MySQL is down (emergency) and every row that can be
// red is: the master's agent version differs, its role pin is gone, its
// clock is 5 minutes off, it has no certificate, the candidate's agent
// logs in as root, the master's backup is stale. The emergency promote
// starts all the same.
func TestEmergencyPromoteStartsWithEveryRowRed(t *testing.T) {
	ctx := context.Background()
	g := newPromoteRig(t)
	e := g.e
	g.offline(g.d)
	e.r.d.Version = "1.4.0"
	now := time.Now()
	for _, fa := range []*fakeAgent{g.c, g.b} {
		if err := e.st.UpdateProbe(fa.id, proto.ProbeResult{Hostname: fa.name}, "1.4.0", now); err != nil {
			t.Fatal(err)
		}
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	if err := e.st.UpdateProbe(g.m.id, proto.ProbeResult{Hostname: g.m.name}, "1.3.0", now); err != nil {
		t.Fatal(err)
	}
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: now,
		Snap: &proto.HealthSnapshot{MySQLOK: false, RolePin: "", ClockUnixMS: now.Add(-5 * time.Minute).UnixMilli(),
			Backup: &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 100 * 3600, NewestSize: 1024}}})
	g.h.mu.Lock()
	delete(g.h.green, g.m.id) // the scripted report, as it is
	g.h.mu.Unlock()
	db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM server_tls WHERE server_id = ?`, g.m.id); err != nil {
		t.Fatal(err)
	}
	e.rootAccount(g.c)

	if mode := e.r.PromoteMode(g.m.id); mode != proto.PromoteEmergency {
		t.Fatalf("mode = %q, want emergency", mode)
	}
	res, err := e.r.Gate(GateInput{Action: GatePromoteEmergency, MasterID: g.m.id, TargetID: g.c.id})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{keyAgentVersion, keyMasterPin, keyClock, keyTLS, keyAccount, keyBackup}
	if got := res.RedKeys(); !slices.Equal(got, want) {
		t.Fatalf("red rows = %v, want %v\n%+v", got, want, res.Rows)
	}
	id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}, OldMasterDeadAck: true})
	if err != nil {
		t.Fatalf("emergency promote with every row red: %v", err)
	}
	if job, _ := e.waitJob(id, store.JobSucceeded); job.Kind != KindPromoteEmergency {
		t.Fatalf("job kind = %s", job.Kind)
	}
}

// TestEmergencyPromoteCandidateRulesUnchanged (K1, K2): the tick does not
// loosen the emergency's own checks: a candidate whose agent is of
// another version still cannot be chosen, and an unfinished job of the
// topology still refuses.
func TestEmergencyPromoteCandidateRulesUnchanged(t *testing.T) {
	ctx := context.Background()
	g := emergencyRig(t)
	e := g.e
	e.r.d.Version = "1.4.0"
	now := time.Now()
	for _, fa := range []*fakeAgent{g.m, g.b} {
		if err := e.st.UpdateProbe(fa.id, proto.ProbeResult{Hostname: fa.name}, "1.4.0", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.UpdateProbe(g.c.id, proto.ProbeResult{Hostname: g.c.name}, "1.3.0", now); err != nil {
		t.Fatal(err)
	}
	v, err := e.r.PromoteView(ctx, g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Candidates {
		if c.ServerID == g.c.id && (c.Eligible || c.Reason != reasonAgentOutdated) {
			t.Fatalf("outdated candidate = %+v", c)
		}
	}
	params := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, Mode: proto.PromoteEmergency,
		AcceptUnreachable: []int64{g.d.id}, OldMasterDeadAck: true}
	if _, err := e.r.StartPromote(ctx, params); err == nil || !strings.Contains(err.Error(), reasonAgentOutdated) {
		t.Fatalf("outdated candidate with the tick: %v", err)
	}
	noPromotionStarted(t, g)

	// An unfinished job of the topology refuses, tick or not.
	params.CandidateServerID = g.b.id
	const jobID = "77777777777777777777777777777777"
	if err := e.st.CreateJob(store.Job{ID: jobID, Kind: KindCreateReplica, ServerID: g.d.id, TopologyID: g.topo.ID,
		ParamsJSON: "{}", CreatedAt: now}, []string{"Langkah"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartPromote(ctx, params); !errors.Is(err, ErrBusy) {
		t.Fatalf("emergency promote with an unfinished job = %v, want ErrBusy", err)
	}
	if _, err := e.st.LatestPromotion(g.topo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused promote recorded a promotion: %v", err)
	}
}

// ---- deleting a server while its topology's promote is unfinished ----

// wantP180 is P180 (P61 without its promise of a delete) naming job.
func wantP180(job string) string {
	return "Server ini belum bisa dihapus: promote di topologinya (pekerjaan " + job + ") sudah dikirim dan belum tuntas. " +
		`Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
}

// wantDeleteP180 fails unless err is ErrPromoteUnfinished with P180 naming
// job, and the server and the job are still stored.
func wantDeleteP180(t *testing.T, e *env, what string, err error, serverID int64, job string) {
	t.Helper()
	if !errors.Is(err, ErrPromoteUnfinished) || err.Error() != wantP180(job) {
		t.Fatalf("%s = %v, want P180 %q", what, err, wantP180(job))
	}
	if _, err := e.st.GetServer(serverID); err != nil {
		t.Fatalf("%s: server gone after the refusal: %v", what, err)
	}
	if _, _, err := e.st.GetJob(job); err != nil {
		t.Fatalf("%s: promote job gone after the refusal: %v", what, err)
	}
}

// partialAtRepoint runs a planned promote of g whose repoint of d fails
// (the agent refuses): past the point of no return, the master swapped,
// the job partial at "Arahkan replika lain"; the candidate then reads
// writable. The old master's quarantine is refused when refuseQuarantine,
// so the job is partial at its quarantine as well.
func (g *promoteRig) partialAtRepoint(t *testing.T, refuseQuarantine bool) string {
	t.Helper()
	e := g.e
	g.d.fail("mysql.repoint", "replikasi tidak bisa diarahkan")
	if refuseQuarantine {
		g.m.fail("mysql.quarantine", "master lama menolak karantina")
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if st := e.storedState(id); !st.PastPoint {
		t.Fatalf("job state = %+v, want past the point", st)
	}
	// The promoted candidate reads applications-writable from now on.
	candStatus(g.c, false, nil)
	return id
}

// TestDeleteServerRefusedWhilePromoteUnfinished: deleting a server of the
// topology of a promote job that was sent, or is past the point of no
// return, and is not finished would take the job with it (its server is
// the old master: ON DELETE CASCADE) or its topology, and leave a
// promotion that refuses every later promote with no job to finish it.
// Delete and Hapus tanpa karantina refuse it with P180 naming the job, the
// candidate with P87; a registered third replica keeps its own refusal
// (Lepas replika is its exit). The candidate reads writable (the rig's
// default): readable, so the refusals apply (R99).
func TestDeleteServerRefusedWhilePromoteUnfinished(t *testing.T) {
	ctx := context.Background()
	t.Run("past the point", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id := g.partialAtRepoint(t, false)
		g.offline(g.m)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		wantDeleteP180(t, e, "delete of the old master", e.r.DeleteServer(ctx, g.m.id), g.m.id, id)
		wantCandidateRefused(t, e, "delete of the new master", e.r.DeleteServer(ctx, g.c.id), wantP87(id), g.c.id, id)
		if err := e.r.DeleteServer(ctx, g.d.id); !errors.Is(err, ErrServerIsReplica) {
			t.Fatalf("delete of a replica = %v, want ErrServerIsReplica", err)
		}
	})
	t.Run("past the point, quarantine pending", func(t *testing.T) {
		// An emergency promote with the old master away: its quarantine
		// is pending; b refuses its repoint.
		g := emergencyRig(t)
		e := g.e
		g.b.fail("mysql.repoint", "replikasi tidak bisa diarahkan")
		id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id,
			AcceptUnreachable: []int64{g.d.id}})
		if err != nil {
			t.Fatalf("StartPromote: %v", err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		candStatus(g.c, false, nil) // promoted: writable
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		if err := e.r.DeleteServer(ctx, g.m.id); !errors.Is(err, ErrQuarantinePending) {
			t.Fatalf("delete of the unquarantined old master = %v, want ErrQuarantinePending", err)
		}
		wantDeleteP180(t, e, "Hapus tanpa karantina", e.r.DeleteUnquarantined(ctx, g.m.id), g.m.id, id)
	})
	t.Run("sent", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, false)
		wantDeleteP180(t, e, "delete of the master", e.r.DeleteServer(ctx, g.m.id), g.m.id, id)
		// The candidate gets the promote's refusal, not "lepas replika
		// dulu" (review I2).
		wantCandidateRefused(t, e, "delete of the candidate", e.r.DeleteServer(ctx, g.c.id), wantP87(id), g.c.id, id)
		if err := e.r.DeleteServer(ctx, g.d.id); !errors.Is(err, ErrServerIsReplica) {
			t.Fatalf("delete of a replica = %v, want ErrServerIsReplica", err)
		}
	})
}

// TestDeleteServerAllowedForUnsentPromote: a planned promote that failed
// before mysql.promote was sent is not half done: it holds back no delete.
// With every replica row gone, the master is deleted (with its topology).
func TestDeleteServerAllowedForUnsentPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := g.failedAtCatchUp(t)
	if st := e.storedState(id); st.PromoteSent || st.PastPoint {
		t.Fatalf("job state = %+v, want not sent", st)
	}
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		if err := e.st.RemoveReplica(fa.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.r.DeleteServer(context.Background(), g.m.id); err != nil {
		t.Fatalf("delete of the master of an unsent promote: %v", err)
	}
}

// TestRetryFinishesAfterOldMasterDeadForGood: past the point of no return,
// the old master gone for good (its agent never connects again), the
// promote job's Ulangi finishes it, as P180 says: the old master's
// quarantine is left pending and needs nothing of it. Then the old master
// is deleted (Hapus tanpa karantina) and the topology may be promoted
// again.
func TestRetryFinishesAfterOldMasterDeadForGood(t *testing.T) {
	ctx := context.Background()
	t.Run("planned, its quarantine refused", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id := g.partialAtRepoint(t, true)
		g.offline(g.m)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		// The refused quarantine is pending: Hapus tanpa karantina.
		if err := e.r.DeleteServer(ctx, g.m.id); !errors.Is(err, ErrQuarantinePending) {
			t.Fatalf("delete of the unquarantined old master = %v, want ErrQuarantinePending", err)
		}
		wantDeleteP180(t, e, "Hapus tanpa karantina", e.r.DeleteUnquarantined(ctx, g.m.id), g.m.id, id)
		g.d.reply("mysql.repoint", proto.RepointResult{IORunning: true})
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry with the old master dead: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
		e.waitIdle(id)
		if p := g.promotion(); p.Status != promotionDone || !QuarantinePending(p) {
			t.Fatalf("promotion = %s (quarantine pending %v), want done with the quarantine pending", p.Status, QuarantinePending(p))
		}
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		if err := e.r.DeleteUnquarantined(ctx, g.m.id); err != nil {
			t.Fatalf("Hapus tanpa karantina after the promote finished: %v", err)
		}
	})
	t.Run("emergency", func(t *testing.T) {
		g := emergencyRig(t)
		e := g.e
		g.b.fail("mysql.repoint", "replikasi tidak bisa diarahkan")
		id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id,
			AcceptUnreachable: []int64{g.d.id}})
		if err != nil {
			t.Fatalf("StartPromote: %v", err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		candStatus(g.c, false, nil) // promoted: writable
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		wantDeleteP180(t, e, "Hapus tanpa karantina", e.r.DeleteUnquarantined(ctx, g.m.id), g.m.id, id)
		g.b.reply("mysql.repoint", proto.RepointResult{IORunning: true})
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry with the old master dead: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
		e.waitIdle(id)
		if err := e.r.DeleteUnquarantined(ctx, g.m.id); err != nil {
			t.Fatalf("Hapus tanpa karantina after the promote finished: %v", err)
		}
		if p := g.promotion(); p.Status != promotionDone {
			t.Fatalf("promotion = %s, want done: a later promote of the topology is not refused", p.Status)
		}
	})
}

// ---- the refusals follow the candidate's reading (review C1, I2; R99) ----

// wantP87 is P87 naming job: Delete of the candidate.
func wantP87(job string) string {
	return "Server ini belum bisa dihapus: ia kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan belum " +
		`tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
}

// wantP86 is P86 naming job: Lepas replika of the candidate.
func wantP86(job string) string {
	return "Replika ini belum bisa dilepas: ia kandidat promote (pekerjaan " + job + ") yang sudah dikirim dan belum " +
		"tuntas, dan melepasnya sekarang membuat promote itu tidak bisa diselesaikan. Buka pekerjaan itu dan tekan " +
		`"Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
}

// wantCandidateRefused fails unless err is ErrPromoteUnfinished with text
// want, and the server and the job are still stored.
func wantCandidateRefused(t *testing.T, e *env, what string, err error, want string, serverID int64, job string) {
	t.Helper()
	if !errors.Is(err, ErrPromoteUnfinished) || err.Error() != want {
		t.Fatalf("%s = %v, want %q", what, err, want)
	}
	if _, err := e.st.GetServer(serverID); err != nil {
		t.Fatalf("%s: server gone after the refusal: %v", what, err)
	}
	if _, _, err := e.st.GetJob(job); err != nil {
		t.Fatalf("%s: promote job gone after the refusal: %v", what, err)
	}
}

// wantStillReplica fails unless fa is still a registered replica and no
// stop was sent to it.
func wantStillReplica(t *testing.T, e *env, fa *fakeAgent) {
	t.Helper()
	if _, err := e.st.GetReplicaByServer(fa.id); err != nil {
		t.Fatalf("replica row gone after the refusal: %v", err)
	}
	if n := fa.count("mysql.stopReplica") + fa.count("mysql.resetReplica"); n != 0 {
		t.Fatalf("%d stop/reset commands sent to a refused detach", n)
	}
}

// TestSentPromoteRefusalsWhileCandidateReadable (SNP rows with the
// candidate readable): Delete of the master (P180), of the candidate (P87)
// and Lepas replika of the candidate (P86) are refused, and the exit they
// name finishes: Ulangi continues a writable candidate to the end, or
// fails a promote proven over, after which the candidate is let go.
func TestSentPromoteRefusalsWhileCandidateReadable(t *testing.T) {
	ctx := context.Background()
	t.Run("writable: Ulangi finishes the promote", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, release := g.sentUnanswered(t, false)
		close(release)
		e.waitFor("agent job ended", func() bool {
			s, ok := g.c.jobs.Status(g.c.lastJob())
			return ok && s.State != "running"
		})
		candStatus(g.c, false, new(false))
		g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
			return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Resumed: true, Mode: proto.PromotePlanned}, nil
		})
		wantDeleteP180(t, e, "delete of the master", e.r.DeleteServer(ctx, g.m.id), g.m.id, id)
		wantCandidateRefused(t, e, "delete of the candidate", e.r.DeleteServer(ctx, g.c.id), wantP87(id), g.c.id, id)
		wantCandidateRefused(t, e, "Lepas replika (stop) of the candidate", detachErr(e.r, ctx, g.c.id), wantP86(id), g.c.id, id)
		wantCandidateRefused(t, e, "Lepas replika of the candidate", detachErr(e.r, ctx, g.c.id), wantP86(id), g.c.id, id)
		wantStillReplica(t, e, g.c)
		for _, cmd := range detachCmds {
			g.d.reply(cmd, nil)
		}
		if _, err := e.r.DetachReplica(ctx, g.d.id); err != nil {
			t.Fatalf("Lepas replika of a third replica: %v", err)
		}
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
		e.waitIdle(id)
	})
	t.Run("running, then over: Ulangi fails it and the candidate is let go", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, false)
		candStatus(g.c, true, new(true))
		wantDeleteP180(t, e, "delete of the master", e.r.DeleteServer(ctx, g.m.id), g.m.id, id)
		wantCandidateRefused(t, e, "delete of the candidate", e.r.DeleteServer(ctx, g.c.id), wantP87(id), g.c.id, id)
		wantCandidateRefused(t, e, "Lepas replika of the candidate", detachErr(e.r, ctx, g.c.id), wantP86(id), g.c.id, id)
		wantStillReplica(t, e, g.c)
		if pe, ok := errors.AsType[*PromoteSentError](e.r.Retry(id, JobAck{})); !ok || pe.Code != PromoteSentRunning {
			t.Fatalf("Retry while the candidate's job runs = %v, want T14b", pe)
		}
		candStatus(g.c, true, new(false))
		sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentOverPlanned, fmt.Sprintf(wantT13b, "cand"))
		if err := e.r.DeleteServer(ctx, g.c.id); !errors.Is(err, ErrServerIsReplica) {
			t.Fatalf("delete of the candidate after the promote failed = %v, want ErrServerIsReplica", err)
		}
		for _, cmd := range detachCmds {
			g.c.reply(cmd, nil)
		}
		if _, err := e.r.DetachReplica(ctx, g.c.id); err != nil {
			t.Fatalf("Lepas replika of the candidate after the promote failed: %v", err)
		}
	})
}

// TestSentPromoteCandidateUnreadableKeepsRules (SNP rows with the
// candidate unreadable, R99 (a)): Ulangi cannot finish there (T14 again
// and again, or P45 for a candidate read read_only ON, super_read_only
// OFF, until it is locked again), so no promote refusal is shown; Delete and Lepas replika
// follow the rules from before Task 23 (residual R1 in the report).
func TestSentPromoteCandidateUnreadableKeepsRules(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		set  func(g *promoteRig)
		code string
	}{
		{"agent offline", func(g *promoteRig) { g.offline(g.c) }, PromoteSentUnreadable},
		{"read_only on, super_read_only off", func(g *promoteRig) {
			g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, ReadOnly: true})
		}, PromoteSentHalfLocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _, _ := g.sentUnanswered(t, false)
			tc.set(g)
			if pe, ok := errors.AsType[*PromoteSentError](e.r.Retry(id, JobAck{})); !ok || pe.Code != tc.code {
				t.Fatalf("Retry = %v, want %s", pe, tc.code)
			}
			if err := e.r.DeleteServer(ctx, g.m.id); !errors.Is(err, ErrServerIsMaster) {
				t.Fatalf("delete of the master = %v, want ErrServerIsMaster (as before Task 23)", err)
			}
			if err := e.r.DeleteServer(ctx, g.c.id); !errors.Is(err, ErrServerIsReplica) {
				t.Fatalf("delete of the candidate = %v, want ErrServerIsReplica (as before Task 23)", err)
			}
			for _, cmd := range detachCmds {
				g.c.reply(cmd, nil)
			}
			if _, err := e.r.DetachReplica(ctx, g.c.id); err != nil {
				t.Fatalf("Lepas replika of the candidate = %v, want allowed (as before Task 23)", err)
			}
		})
	}
}

// TestPastPointRefusalsFollowCandidateReading (PP rows): with the
// candidate readable and applications-writable, Delete of the old master
// (P180) and of the new master (P87) are refused and Ulangi finishes; with
// the candidate dead for good and the old master's agent connected
// (review C1) Ulangi cannot finish (the quarantine is refused again), and
// Delete, Hapus tanpa karantina and the new master's delete follow the
// rules from before Task 23 (residual R2, R3); so do a candidate read
// read-only and a refused quarantine while the old master is connected.
func TestPastPointRefusalsFollowCandidateReading(t *testing.T) {
	ctx := context.Background()
	t.Run("readable: refused, Ulangi finishes", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id := g.partialAtRepoint(t, false)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		wantDeleteP180(t, e, "delete of the old master", e.r.DeleteServer(ctx, g.m.id), g.m.id, id)
		wantCandidateRefused(t, e, "delete of the new master", e.r.DeleteServer(ctx, g.c.id), wantP87(id), g.c.id, id)
		g.d.reply("mysql.repoint", proto.RepointResult{IORunning: true})
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
		e.waitIdle(id)
		if err := e.r.DeleteServer(ctx, g.m.id); err != nil {
			t.Fatalf("delete of the old master after the promote finished: %v", err)
		}
	})
	t.Run("candidate dead, old master connected: as before", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id := g.partialAtRepoint(t, true)
		g.offline(g.c)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		// Ulangi cannot finish: the quarantine is refused again.
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		if p := g.promotion(); !QuarantinePending(p) {
			t.Fatal("quarantine not pending after Ulangi")
		}
		if err := e.r.DeleteServer(ctx, g.c.id); !errors.Is(err, ErrServerIsMaster) {
			t.Fatalf("delete of the new master = %v, want ErrServerIsMaster (as before Task 23)", err)
		}
		// The swap ran again: the cutover is to be confirmed again.
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		if err := e.r.DeleteServer(ctx, g.m.id); !errors.Is(err, ErrQuarantinePending) {
			t.Fatalf("delete of the old master = %v, want ErrQuarantinePending", err)
		}
		if err := e.r.DeleteUnquarantined(ctx, g.m.id); err != nil {
			t.Fatalf("Hapus tanpa karantina = %v, want allowed (as before Task 23)", err)
		}
	})
	t.Run("candidate readable, quarantine refused by the connected old master: as before", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.partialAtRepoint(t, true)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		if err := e.r.DeleteServer(ctx, g.c.id); !errors.Is(err, ErrServerIsMaster) {
			t.Fatalf("delete of the new master = %v, want ErrServerIsMaster (as before Task 23)", err)
		}
		if err := e.r.DeleteUnquarantined(ctx, g.m.id); err != nil {
			t.Fatalf("Hapus tanpa karantina = %v, want allowed (as before Task 23)", err)
		}
	})
	t.Run("candidate read read-only: as before", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.partialAtRepoint(t, false)
		if _, err := e.r.ConfirmCutover(g.topo.ID); err != nil {
			t.Fatalf("ConfirmCutover: %v", err)
		}
		candStatus(g.c, true, nil)
		if err := e.r.DeleteServer(ctx, g.m.id); err != nil {
			t.Fatalf("delete of the old master = %v, want allowed (as before Task 23)", err)
		}
	})
}

// wantPromoteRunning fails unless err refuses because a promote runs in
// the topology (ErrBusy), not with a lock refusal (T15b names a button
// the running job does not have).
func wantPromoteRunning(t *testing.T, what string, err error) {
	t.Helper()
	if _, lock := errors.AsType[*LockStandsError](err); lock || !errors.Is(err, ErrBusy) ||
		!strings.Contains(err.Error(), "promote sedang berjalan di topologinya") {
		t.Errorf("%s = %v (%T), want ErrBusy: promote sedang berjalan di topologinya", what, err, err)
	}
}

// TestRefuseBusyBeforeT15b (final review M-1): while the planned promote
// whose lock record stands is still running, a load (started, retried or
// approved) is refused because the promote runs, not with T15b, which
// names "Buka kunci promote", a button a running job does not offer.
func TestRefuseBusyBeforeT15b(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.h.set(g.m.id, lockedMaster())
	if err := e.st.ReopenJob(id, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, s := range g.loadStarts() {
		wantPromoteRunning(t, s.what+" "+s.how, s.run())
	}

	// Approving a waiting resync of a topology whose promote runs.
	e2 := newEnv(t)
	m, topo := e2.readyMaster("db-master")
	r := e2.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "b", Bytes: 200}}, "a")
	waiting, err := e2.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e2.waitJob(waiting, store.JobWaiting)
	e2.waitIdle(waiting)
	cand := e2.agent("cand", "10.0.0.9")
	planted := e2.plantRecordOf(topo, m.id, cand.id)
	if err := e2.st.ReopenJob(planted, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantPromoteRunning(t, "Setujui", approveShown(e2.r, waiting, JobAck{Confirmed: true}))
}

// TestJobRereadAfterSettle (final review M-4): the Retry of a planned job
// whose lock record a live report past its Until proves gone stores
// LockUnlocked on it (settle), and its confirmation, written next, keeps
// it: the job is read again after the settle.
func TestJobRereadAfterSettle(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := g.failedAtCatchUp(t)
	// The record stands again: a lock tried two hours ago, never confirmed
	// open; the master now reports writable.
	e.setState(id, func(st *jobState) {
		tried := time.Now().Add(-2 * time.Hour)
		deadline := tried.Add(30 * time.Minute)
		st.LockTried, st.LockUnlocked, st.LockTriedAt, st.LockDeadline = true, false, &tried, &deadline
	})
	g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	var reopened jobState
	e.r.afterReopen = func(jobID string) { reopened = e.storedState(jobID) }
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitIdle(id)
	if !reopened.LockUnlocked {
		t.Fatalf("state stored before the run = %+v, want LockUnlocked kept from the settle", reopened)
	}
	if n := strings.Count(e.jobLog(id), textP9); n != 1 {
		t.Fatalf("P9 logged %d times, want once:\n%s", n, e.jobLog(id))
	}
}

// TestLockRecordNeedsReportAfterUntil (final review M-3): a live report of
// the master with both flags off proves a lock record gone only when it
// was received at or after the record's Until. With a summary interval of
// an hour a report stays live for three, so one from before the lock's
// end is live too: it proves nothing.
func TestLockRecordNeedsReportAfterUntil(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetSetting(store.SettingMonitorSummaryEvery, "3600"); err != nil {
		t.Fatal(err)
	}
	id, _ := g.plantStanding(time.Now().Add(-2 * time.Hour))
	g.h.forget(g.m.id)
	recs := g.lockRecords()
	if len(recs) != 1 || !recs[0].Until.Before(time.Now()) {
		t.Fatalf("records = %+v, want one past its Until", recs)
	}
	until := recs[0].Until
	open := func(at time.Time) monitor.View {
		return monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: at,
			Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: masterGTID}}
	}
	g.h.set(g.m.id, open(until.Add(-time.Minute)))
	if got := recordJobs(g.lockRecords()); len(got) != 1 || got[0] != id {
		t.Fatalf("records %v with a report from before Until, want %s standing", got, id)
	}
	e.r.startMu.Lock()
	recs, err := e.r.settleLockRecords(g.m.id)
	e.r.startMu.Unlock()
	if err != nil || len(recs) != 1 {
		t.Fatalf("settleLockRecords = %+v, %v; want the record", recs, err)
	}
	if st := e.storedState(id); st.LockUnlocked {
		t.Fatal("LockUnlocked stored from a report taken before the lock's end")
	}
	g.h.set(g.m.id, open(until))
	if got := g.lockRecords(); len(got) != 0 {
		t.Fatalf("records %v with a report at Until, want none", recordJobs(got))
	}
}

// storeFailedPromote stores a promote job of topology topoID on serverID
// that ended with status (failed unless said) with st, and its promotion
// (failed), as an earlier promotion leaves them.
func (g *promoteRig) storeFailedPromote(id string, serverID, topoID int64, st jobState, status string) {
	e := g.e
	e.t.Helper()
	promID, err := e.st.AddPromotion(store.Promotion{TopologyID: topoID, Mode: proto.PromotePlanned, OldMasterServerID: serverID,
		NewMasterServerID: g.c.id, StartedAt: time.Now(), Status: promotionFailed, JobID: id})
	if err != nil {
		e.t.Fatal(err)
	}
	st.PromotionID, st.MasterServerID, st.CandidateServerID = promID, serverID, g.c.id
	e.storeOldJob(id, KindPromotePlanned, serverID, topoID, plannedSteps(), st, 0, status)
}

// endedBy is the servers whose job_failed the Runner closed for job id
// (JobEnded with that job), in order.
func (g *promoteRig) endedBy(id string) []string {
	_, ended := g.e.alerts.lists()
	var out []string
	for _, s := range ended {
		if strings.HasSuffix(s, " "+id) {
			out = append(out, strings.TrimSuffix(s, " "+id))
		}
	}
	return out
}

// TestJobFailedClosedBySupersedingPromote (K54): a promote that succeeds
// closes the job_failed of every promote of its topology that failed
// before mysql.promote was sent and that promoteSupersededBy now names
// superseded by it, also on another server (an old master the topology
// had before); the job's own server is told once.
func TestJobFailedClosedBySupersedingPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	x := e.agent("db-lama-dulu", "10.0.0.8")
	g.storeFailedPromote(fmt.Sprintf("%032x", 1), x.id, g.topo.ID, jobState{}, store.JobFailed)
	g.storeFailedPromote(fmt.Sprintf("%032x", 2), g.m.id, g.topo.ID, jobState{}, store.JobFailed)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	want := []string{fmt.Sprint(g.m.id), fmt.Sprint(x.id)}
	e.waitFor("job_failed of the superseded promote closed", func() bool { return len(g.endedBy(id)) >= len(want) })
	if got := g.endedBy(id); !slices.Equal(got, want) {
		t.Fatalf("job_failed closed by the promote for servers %v, want %v", got, want)
	}
}

// TestJobFailedKeptWhenNotSuperseded (K54): a promote that succeeds
// leaves the job_failed of a failed promote that was sent, of one whose
// server had a job since (its alert may be that job's), and of a promote
// that was canceled, not failed. (A promote of another topology is never
// listed: the case was dropped as one that cannot fail, Task 19.)
func TestJobFailedKeptWhenNotSuperseded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	sent, newer, canceled := e.agent("db-terkirim", "10.0.0.8"), e.agent("db-baru-lagi", "10.0.0.9"), e.agent("db-batal", "10.0.0.10")
	g.storeFailedPromote(fmt.Sprintf("%032x", 1), sent.id, g.topo.ID, jobState{PromoteSent: true}, store.JobFailed)
	g.storeFailedPromote(fmt.Sprintf("%032x", 2), newer.id, g.topo.ID, jobState{}, store.JobFailed)
	e.storeOldJob(fmt.Sprintf("%032x", 3), KindPrepareMaster, newer.id, 0, []string{"Langkah"}, jobState{}, 0, store.JobFailed)
	g.storeFailedPromote(fmt.Sprintf("%032x", 4), canceled.id, g.topo.ID, jobState{}, store.JobCanceled)

	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	e.waitFor("the promote's own JobEnded", func() bool { return len(g.endedBy(id)) >= 1 })
	if got, want := g.endedBy(id), []string{fmt.Sprint(g.m.id)}; !slices.Equal(got, want) {
		t.Fatalf("job_failed closed by the promote for servers %v, want only its own %v", got, want)
	}
}

// TestJobFailedKeptWhenJobFailsDuringEnd (K54, Task 19): a job that
// starts and fails on the superseded promote's server after the
// superseded failures were read, before the Monitor is told, keeps its
// fresh job_failed: the newer-job check is made again just before
// JobEnded.
func TestJobFailedKeptWhenJobFailsDuringEnd(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	x := e.agent("db-lama-dulu", "10.0.0.8")
	g.storeFailedPromote(fmt.Sprintf("%032x", 1), x.id, g.topo.ID, jobState{}, store.JobFailed)
	var once sync.Once
	e.alerts.mu.Lock()
	e.alerts.onEnded = func(serverID int64, _ string) {
		if serverID != g.m.id {
			return
		}
		once.Do(func() {
			e.storeOldJob(fmt.Sprintf("%032x", 2), KindPrepareMaster, x.id, 0, []string{"Langkah"}, jobState{}, 0, store.JobFailed)
		})
	}
	e.alerts.mu.Unlock()
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	e.waitFor("the promote's own JobEnded", func() bool { return len(g.endedBy(id)) >= 1 })
	if got, want := g.endedBy(id), []string{fmt.Sprint(g.m.id)}; !slices.Equal(got, want) {
		t.Fatalf("job_failed closed by the promote for servers %v, want only its own %v", got, want)
	}
}

// scriptLink scripts fa, a replica at addr, so that a repoint of it succeeds:
// the master uuid sees it at addr, its account logs in, and its receiver is
// connected with verification.
func scriptLink(fa *fakeAgent, addr, uuid string) {
	fa.on("mysql.testSourceLogin", func(raw json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		json.Unmarshal(raw, &p)
		return proto.TestSourceLoginResult{SeenHost: addr, LocalAddr: addr, ServerUUID: uuid, TestOK: p.TestUser != ""}, nil
	})
	fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
		ServerUUID: uuid, SuperReadOnly: true, ReadOnly: true, TLSAvailable: true,
		Replica: &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true}})
	fa.reply("mysql.setReplicationAccount", proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true})
}

// TestPromoteLogsUnanswered: the replicas that did not answer when the
// master was locked are named in the job log (P553); none, no line.
func TestPromoteLogsUnanswered(t *testing.T) {
	for _, unanswered := range [][]string{{"10.0.0.5:3306", "db-x:3306"}, nil} {
		g := newPromoteRig(t)
		now := time.Now()
		g.m.reply("mysql.lockForPromote", proto.LockForPromoteResult{LockedAt: now, Deadline: now.Add(30 * time.Minute),
			ServerUUID: masterUUID, GTIDExecuted: masterGTID, Unanswered: unanswered})
		id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatalf("StartPromote: %v", err)
		}
		g.e.waitJob(id, store.JobSucceeded)
		log := g.e.jobLog(id)
		want := "Replika yang tidak menjawab saat master dikunci: 10.0.0.5:3306, db-x:3306. " +
			"Bila promote ini batal, master membacanya sekali lagi sebelum dibuka untuk ditulis."
		if unanswered != nil && !strings.Contains(log, want) {
			t.Errorf("job log lacks %q:\n%s", want, log)
		}
		if unanswered == nil && strings.Contains(log, "tidak menjawab saat master dikunci") {
			t.Errorf("job log names unanswered replicas when there are none:\n%s", log)
		}
	}
}
