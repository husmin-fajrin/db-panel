package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// fullDisk scripts fa's last report with its disk full (red at any
// critical threshold).
func (e *env) fullDisk(fa *fakeAgent) {
	e.health.set(fa.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, DiskTotal: 100, DiskFree: 0}})
}

// rootAccount makes fa's agent log in to MySQL as root.
func (e *env) rootAccount(fa *fakeAgent) {
	e.t.Helper()
	inv, err := e.st.GetInventory(fa.id)
	if errors.Is(err, store.ErrNotFound) {
		inv = store.Inventory{ServerID: fa.id, Connected: true, Version: "8.4.3", Series: "8.4", UpdatedAt: time.Now()}
	} else if err != nil {
		e.t.Fatal(err)
	}
	inv.Connected, inv.Account = true, "root@localhost"
	if err := e.st.SetInventory(inv); err != nil {
		e.t.Fatal(err)
	}
}

// noJob fails when serverID has a job of any status.
func noJob(t *testing.T, e *env, serverID int64) {
	t.Helper()
	jobs, err := e.st.ListJobsForServer(serverID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) > 0 {
		t.Fatalf("refused start left jobs on server %d: %+v", serverID, jobs)
	}
}

// onlyCmds fails when an agent received, since its mark, a command other
// than those allowed (the reads before the start lock).
func onlyCmds(t *testing.T, marks map[*fakeAgent]int, allowed ...string) {
	t.Helper()
	for fa, n := range marks {
		for _, c := range fa.cmds(n) {
			if !slices.Contains(allowed, c) {
				t.Errorf("%s received %s after a refused start (allowed: %v)", fa.name, c, allowed)
			}
		}
	}
}

func markAll(e *env) map[*fakeAgent]int {
	out := map[*fakeAgent]int{}
	for _, fa := range e.agents {
		out[fa] = fa.mark()
	}
	return out
}

func wantGateRed(t *testing.T, err error, labels string) {
	t.Helper()
	if !errors.Is(err, ErrGateRed) {
		t.Fatalf("err = %v, want ErrGateRed", err)
	}
	var ge *GateError
	if !errors.As(err, &ge) {
		t.Fatalf("err = %T, want *GateError", err)
	}
	if want := "prasyarat belum terpenuhi: " + labels; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
}

// Each gated start, with one row red that applies to it, is refused before
// anything is written: no job, no replica row, no promotion, and no agent
// command after the reads the start makes before its lock.
func TestStartRefusesOnRedRow(t *testing.T) {
	ctx := context.Background()
	t.Run("prepare_master", func(t *testing.T) {
		e := newEnv(t)
		m := e.connectedMaster("db-master")
		e.rootAccount(m)
		marks := markAll(e)
		_, err := e.r.StartPrepareMaster(ctx, m.id)
		wantGateRed(t, err, "Akun panel")
		noJob(t, e, m.id)
		onlyCmds(t, marks)
	})
	t.Run("create_replica", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		tgt := e.replicaAgent("db-target", "clone")
		e.fullDisk(tgt)
		marks := markAll(e)
		_, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: m.id, TargetServerID: tgt.id, ConfirmWipe: true})
		wantGateRed(t, err, "Ruang disk")
		if _, err := e.st.GetReplicaByServer(tgt.id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused start registered a replica: %v", err)
		}
		noJob(t, e, tgt.id)
		onlyCmds(t, marks)
	})
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		rep := e.resyncReplica(topo, nil)
		e.fullDisk(rep)
		marks := markAll(e)
		_, err := e.r.StartResync(ctx, ResyncParams{ServerID: rep.id})
		wantGateRed(t, err, "Ruang disk")
		if got := e.replica(rep.id).State; got != store.ReplicaReady {
			t.Fatalf("replica state after a refused resync = %s", got)
		}
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("add_databases", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		rep := e.followingReplica(topo, "a")
		off := false
		e.health.set(m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
			Snap: &proto.HealthSnapshot{MySQLOK: true, PerfSchema: &off}})
		marks := markAll(e)
		_, err := e.r.StartAddDatabases(ctx, rep.id, []string{"b"})
		wantGateRed(t, err, "performance_schema")
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("remove_databases_drop", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		rep := e.followingReplica(topo, "a", "b")
		e.rootAccount(rep)
		marks := markAll(e)
		_, err := e.r.StartRemoveDatabases(ctx, rep.id, []string{"b"}, true)
		wantGateRed(t, err, "Akun panel")
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("promote_planned", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		if err := e.st.SetReplicaTLSVerified(g.b.id, false); err != nil {
			t.Fatal(err)
		}
		marks := markAll(e)
		_, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		wantGateRed(t, err, "Pemeriksaan sertifikat TLS")
		if _, err := e.st.LatestPromotion(g.topo.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused promote recorded a promotion: %v", err)
		}
		noJob(t, e, g.m.id)
		onlyCmds(t, marks, "mysql.binlogTail", "mysql.probeSource")
	})
	t.Run("rebuild_old_master", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		e.r.d.Version = "9.9.9" // no agent reported it
		marks := markAll(e)
		_, err := g.startRebuild()
		wantGateRed(t, err, "Versi agent")
		noRebuildStarted(t, g)
		onlyCmds(t, marks, "mysql.connections", "mysql.rebuildApproval", "job.cancel")
	})
}

// Yellow rows are shown, never refused: the start goes on.
func TestStartPassesWithYellowRows(t *testing.T) {
	ctx := context.Background()
	t.Run("create_replica", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		tgt := e.replicaAgent("db-target", "clone")
		e.noReport(tgt)
		res, err := e.r.Gate(GateInput{Action: GateCreateReplica, MasterID: m.id, TargetID: tgt.id})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Red()) > 0 || !slices.ContainsFunc(res.Rows, func(r GateRow) bool { return r.Status == GateYellow }) {
			t.Fatalf("rows = %+v, want yellow and no red", res.Rows)
		}
		if _, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: m.id, TargetServerID: tgt.id,
			ConfirmWipe: true}); err != nil {
			t.Fatalf("StartCreateReplica with yellow rows: %v", err)
		}
	})
	t.Run("promote_planned", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		// The marks of Pengaturan unset and the master's port open to the
		// panel host: yellow only.
		e.r.d.PortProbe = func(context.Context, string) bool { return true }
		res, err := e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: g.m.id, TargetID: g.c.id})
		if err != nil {
			t.Fatal(err)
		}
		yellow := 0
		for _, r := range res.Rows {
			if r.Status == GateYellow {
				yellow++
			}
		}
		if len(res.Red()) > 0 || yellow < 3 {
			t.Fatalf("rows = %+v, want three yellow and no red", res.Rows)
		}
		id, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatalf("StartPromote with yellow rows: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	})
}

// noReport scripts fa's last report without a snapshot (its disk not
// reported yet).
func (e *env) noReport(fa *fakeAgent) {
	e.health.set(fa.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now()})
}

// An emergency promote is never refused by a row.
func TestEmergencyPromoteNotGated(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.offline(g.m)
	g.offline(g.d)
	if err := e.st.SetReplicaTLSVerified(g.b.id, false); err != nil {
		t.Fatal(err)
	}
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	res, err := e.r.Gate(GateInput{Action: GatePromoteEmergency, MasterID: g.m.id, TargetID: g.c.id})
	if err != nil || len(res.Red()) == 0 {
		t.Fatalf("gate = %+v, %v; want red rows", res.Rows, err)
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("emergency promote with red rows: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestEmergencyNotRefusedByChangedRows (spec 5.1): the rows this plan
// changed hold no emergency promote: a disk at 96% under a threshold of
// 99 and a backup folder whose state is pending.
func TestEmergencyNotRefusedByChangedRows(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	for k, v := range map[string]string{store.SettingDiskWarn: "90", store.SettingDiskCrit: "99"} {
		if err := e.st.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, fa := range []*fakeAgent{g.m, g.c} {
		v, _ := g.h.View(fa.id)
		s := *v.Snap
		s.DiskTotal, s.DiskFree = 100, 4
		if fa == g.m {
			s.Backup = &proto.BackupState{Status: proto.BackupPending}
		}
		v.Snap = &s
		g.h.set(fa.id, v)
	}
	g.offline(g.d)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	// The planned gate asks for the tick on the same reports.
	if res, err := e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: g.m.id, TargetID: g.c.id}); err != nil ||
		!res.NeedsBackupAck() {
		t.Fatalf("planned gate = %+v, %v; want the backup tick asked", res.Rows, err)
	}
	// The master's MySQL goes down, its agent still connected and its
	// backup folder still pending: an emergency.
	now := time.Now()
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: now,
		Snap: &proto.HealthSnapshot{MySQLOK: false, RolePin: "master", ClockUnixMS: now.UnixMilli(), DiskTotal: 100,
			DiskFree: 4, Backup: &proto.BackupState{Status: proto.BackupPending}}})
	g.h.mu.Lock()
	delete(g.h.green, g.m.id) // the scripted report, as it is
	g.h.mu.Unlock()
	if mode := e.r.PromoteMode(g.m.id); mode != proto.PromoteEmergency {
		t.Fatalf("mode = %q, want emergency", mode)
	}
	res, err := e.r.Gate(GateInput{Action: GatePromoteEmergency, MasterID: g.m.id, TargetID: g.c.id})
	if err != nil || res.NeedsBackupAck() {
		t.Fatalf("emergency gate = %+v, %v; want no tick asked", res.Rows, err)
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id,
		CandidateServerID: g.c.id, Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("emergency promote with the disk at 96%% under 99 and the backup pending: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

func TestPlannedPromoteNeedsBackupAck(t *testing.T) {
	ctx := context.Background()
	// A folder set and a fresh backup in it: the tick is not asked.
	g := newPromoteRig(t)
	id, err := g.e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote with a fresh backup: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)

	// No folder set: refused without the tick, nothing written; with it,
	// the promote runs.
	g = newPromoteRig(t)
	e := g.e
	if err := e.st.SetServerBackup(g.m.id, "", 0); err != nil {
		t.Fatal(err)
	}
	marks := markAll(e)
	if _, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("StartPromote without the tick = %v, want ErrBackupAck", err)
	}
	if _, err := e.st.LatestPromotion(g.topo.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused promote recorded a promotion: %v", err)
	}
	noJob(t, e, g.m.id)
	onlyCmds(t, marks, "mysql.binlogTail", "mysql.probeSource")
	id, err = e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id, BackupAck: true})
	if err != nil {
		t.Fatalf("StartPromote with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

func TestRebuildNeedsBackupAck(t *testing.T) {
	// A folder set and a fresh backup in it: the tick is not asked.
	g := rebuildRig(t)
	id, err := g.startRebuild()
	if err != nil {
		t.Fatalf("rebuild with a fresh backup: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)

	g = rebuildRig(t)
	e := g.e
	if err := e.st.SetServerBackup(g.c.id, "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := g.startRebuild(); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("rebuild without the tick = %v, want ErrBackupAck", err)
	}
	noRebuildStarted(t, g)
	id, err = e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: g.c.id,
		TargetServerID: g.m.id, RebuildOldMaster: true, ConfirmWipe: true, BackupAck: true})
	if err != nil {
		t.Fatalf("rebuild with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

func TestRetryGatedOnlyWhenDataIsDropped(t *testing.T) {
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		rep := e.resyncReplica(topo, nil)
		m.fail("mysql.status", "MySQL master tidak menjawab")
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: rep.id})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		m.reply("mysql.status", masterStatus())
		e.fullDisk(rep)
		marks := markAll(e)
		confirmed := e.storedState(id).ConfirmedAt
		time.Sleep(10 * time.Millisecond)
		wantGateRed(t, e.r.Retry(id, JobAck{Confirmed: true}), "Ruang disk")
		if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
			t.Fatalf("job after a refused retry = %+v", j)
		}
		onlyCmds(t, marks)
		if got := e.storedState(id).ConfirmedAt; !got.Equal(confirmed) {
			t.Fatalf("refused retry stored a confirmation: %v, was %v", got, confirmed)
		}
		// The disk freed: its report is green again.
		e.health.mu.Lock()
		delete(e.health.views, rep.id)
		e.health.mu.Unlock()
		if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
			t.Fatalf("retry once the row is green: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	})
	t.Run("promote", func(t *testing.T) {
		// A planned promote not sent is judged again, as its start
		// (spec 5.2 row 1); past the point it never is
		// (TestPromoteRetryPastPointTokenlessAndUngated).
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
		e.waitIdle(id)
		if err := e.st.SetReplicaTLSVerified(g.b.id, false); err != nil {
			t.Fatal(err)
		}
		if res, _ := e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: g.m.id, TargetID: g.c.id}); len(res.Red()) == 0 {
			t.Fatalf("gate = %+v, want a red row", res.Rows)
		}
		wantGateRed(t, e.r.Retry(id, JobAck{Confirmed: true}), "Pemeriksaan sertifikat TLS")
		if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
			t.Fatalf("job after a refused retry = %+v", j)
		}
	})
	t.Run("rebuild_approval", func(t *testing.T) {
		// Approve of a rebuild without root's approval is refused as before
		// (the approval is read before the gate).
		g := rebuildRig(t)
		e := g.e
		g.m.fail("mysql.preflight", "pemeriksaan gagal")
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		j, _, _ := e.st.GetJob(id)
		if err := e.st.ReopenJob(id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpdateJob(id, store.JobWaiting, j.CurrentStep, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		e.setState(id, func(st *jobState) { st.WaitReason = WaitWipe })
		g.m.reply("mysql.rebuildApproval", notApproved("123456"))
		if err := approveShown(e.r, id, JobAck{Confirmed: true}); !errors.Is(err, ErrRebuildNeedsApproval) {
			t.Fatalf("Approve = %v, want ErrRebuildNeedsApproval", err)
		}
		// Approved, but a row red: refused by the gate.
		scriptReplicaTarget(g.m, "db-master", "clone")
		e.fullDisk(g.m)
		wantGateRed(t, approveShown(e.r, id, JobAck{Confirmed: true}), "Ruang disk")
		if j, _, _ := e.st.GetJob(id); j.Status != store.JobWaiting {
			t.Fatalf("job after a refused approval = %+v", j)
		}
	})
}

func TestRemoveDatabasesWithoutDropNotGated(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	rep := e.followingReplica(topo, "a", "b")
	e.rootAccount(rep)
	_, err := e.r.StartRemoveDatabases(context.Background(), rep.id, []string{"b"}, true)
	wantGateRed(t, err, "Akun panel")
	id, err := e.r.StartRemoveDatabases(context.Background(), rep.id, []string{"b"}, false)
	if err != nil {
		t.Fatalf("remove without drop with a red row: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

func TestGateActionForJob(t *testing.T) {
	for _, c := range []struct {
		kind   string
		st     jobState
		action GateAction
		ok     bool
	}{
		{KindCreateReplica, jobState{}, GateCreateReplica, true},
		{KindCreateReplica, jobState{RebuildOldMaster: true}, GateRebuildOldMaster, true},
		{KindResyncReplica, jobState{}, GateResync, true},
		{KindAddDatabases, jobState{}, GateAddDatabases, true},
		{KindRemoveDatabases, jobState{DropData: true}, GateRemoveWithDrop, true},
		{KindPromotePlanned, jobState{}, GatePromotePlanned, true},
		{KindPromotePlanned, jobState{PromoteSent: true}, "", false},
		{KindPromotePlanned, jobState{PromoteSent: true, PastPoint: true}, "", false},
		{KindPromoteEmergency, jobState{}, "", false},
		{KindPrepareMaster, jobState{}, "", false},
	} {
		a, ok := gateActionForJob(c.kind, c.st)
		if a != c.action || ok != c.ok {
			t.Errorf("gateActionForJob(%s, %+v) = %q, %v; want %q, %v", c.kind, c.st, a, ok, c.action, c.ok)
		}
	}
}

// errGateFault is the store failure TestStartRefusesWhenGateCannotJudge
// makes the gate meet.
var errGateFault = errors.New("prasyarat: pengaturan: database terkunci")

// gateCannotJudge makes every Gate call of e fail with errGateFault.
func gateCannotJudge(e *env) {
	e.r.gateFault = func(GateInput) error { return errGateFault }
}

// wantGateFault fails unless err is the gate's own failure (not a red row).
func wantGateFault(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errGateFault) || errors.Is(err, ErrGateRed) {
		t.Fatalf("err = %v, want the gate's failure %v", err, errGateFault)
	}
}

// A gate that cannot judge (Gate fails) refuses each gated start, and a
// Retry of a data-dropping job, before anything is written; an emergency
// promote, which no row refuses, still starts.
func TestStartRefusesWhenGateCannotJudge(t *testing.T) {
	ctx := context.Background()
	t.Run("prepare_master", func(t *testing.T) {
		e := newEnv(t)
		m := e.connectedMaster("db-master")
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartPrepareMaster(ctx, m.id)
		wantGateFault(t, err)
		noJob(t, e, m.id)
		onlyCmds(t, marks)
	})
	t.Run("create_replica", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		tgt := e.replicaAgent("db-target", "clone")
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: m.id, TargetServerID: tgt.id, ConfirmWipe: true})
		wantGateFault(t, err)
		if _, err := e.st.GetReplicaByServer(tgt.id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused start registered a replica: %v", err)
		}
		noJob(t, e, tgt.id)
		onlyCmds(t, marks)
	})
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		rep := e.resyncReplica(topo, nil)
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartResync(ctx, ResyncParams{ServerID: rep.id})
		wantGateFault(t, err)
		if got := e.replica(rep.id).State; got != store.ReplicaReady {
			t.Fatalf("replica state after a refused resync = %s", got)
		}
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("add_databases", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		rep := e.followingReplica(topo, "a")
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartAddDatabases(ctx, rep.id, []string{"b"})
		wantGateFault(t, err)
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("remove_databases_drop", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		rep := e.followingReplica(topo, "a", "b")
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartRemoveDatabases(ctx, rep.id, []string{"b"}, true)
		wantGateFault(t, err)
		noJob(t, e, rep.id)
		onlyCmds(t, marks)
	})
	t.Run("promote_planned", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		wantGateFault(t, err)
		if _, err := e.st.LatestPromotion(g.topo.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused promote recorded a promotion: %v", err)
		}
		noJob(t, e, g.m.id)
		onlyCmds(t, marks, "mysql.binlogTail", "mysql.probeSource")
	})
	t.Run("rebuild_old_master", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		gateCannotJudge(e)
		marks := markAll(e)
		_, err := g.startRebuild()
		wantGateFault(t, err)
		noRebuildStarted(t, g)
		onlyCmds(t, marks, "mysql.connections", "mysql.rebuildApproval", "job.cancel")
	})
	t.Run("retry_resync", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		rep := e.resyncReplica(topo, nil)
		m.fail("mysql.status", "MySQL master tidak menjawab")
		id, err := e.r.StartResync(ctx, ResyncParams{ServerID: rep.id})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		m.reply("mysql.status", masterStatus())
		gateCannotJudge(e)
		marks := markAll(e)
		wantGateFault(t, e.r.Retry(id, JobAck{Confirmed: true}))
		if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
			t.Fatalf("job after a refused retry = %+v", j)
		}
		onlyCmds(t, marks)
	})
	t.Run("promote_emergency", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.offline(g.m)
		g.offline(g.d)
		for _, fa := range []*fakeAgent{g.c, g.b} {
			fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
		}
		gateCannotJudge(e)
		id, err := e.r.StartPromote(ctx, PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id, CandidateServerID: g.c.id,
			Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}})
		if err != nil {
			t.Fatalf("emergency promote while the gate cannot judge: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	})
}

// TestEmergencyPromoteNotRefusedByStaleRows (anti-goal, R-197): reports
// that are not live turn rows yellow and the pin red (T23b), and an
// emergency promote still starts.
func TestEmergencyPromoteNotRefusedByStaleRows(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	old := time.Now().Add(-20 * time.Minute)
	// The master's MySQL is down, its agent connected, its last report
	// twenty minutes old. (A candidate's own report must be fresh for it to
	// be chosen at all: that is the consideration data, not a row.)
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: old,
		Snap: &proto.HealthSnapshot{MySQLOK: false, RolePin: "master", ClockUnixMS: old.UnixMilli(), DiskTotal: 100,
			DiskFree: 0, Backup: &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 1024}}})
	g.h.mu.Lock()
	delete(g.h.green, g.m.id) // the scripted report, as it is
	g.h.mu.Unlock()
	g.offline(g.d)
	for _, fa := range []*fakeAgent{g.c, g.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	if mode := e.r.PromoteMode(g.m.id); mode != proto.PromoteEmergency {
		t.Fatalf("mode = %q, want emergency", mode)
	}
	res, err := e.r.Gate(GateInput{Action: GatePromoteEmergency, MasterID: g.m.id, TargetID: g.c.id})
	if err != nil {
		t.Fatal(err)
	}
	if pin := gateRow(t, res, keyMasterPin); pin.Status != GateRed || !strings.HasPrefix(pin.Detail, "Pin master belum terbaca") {
		t.Fatalf("pin row = %+v, want T23b", pin)
	}
	if clock := gateRow(t, res, keyClock); clock.Status != GateYellow || !strings.Contains(clock.Detail, "sudah lama (20 menit lalu)") {
		t.Fatalf("clock row = %+v, want P33", clock)
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id,
		CandidateServerID: g.c.id, Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{g.d.id}})
	if err != nil {
		t.Fatalf("emergency promote on stale reports: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// wantT22b is T22b (spec 5.11), word for word.
const wantT22b = "Folder cadangan %s berada di bawah direktori sistem dan tidak lagi diterima. Pilih folder lain di halaman server."

// TestStoredSystemFolderIsRedT22b (spec 5.6, R-200): a stored backup
// folder the form now refuses (under a system folder) keeps the backup row
// red with T22b and the G8 fix, whatever the agent reports and whether or
// not it is connected; a planned promote and a rebuild still ask for the
// backup tick; an emergency promote is never refused by the row.
func TestStoredSystemFolderIsRedT22b(t *testing.T) {
	g := newGateRig(t)
	if err := g.e.st.SetServerBackup(g.m.id, "/etc/backup", 0); err != nil {
		t.Fatal(err)
	}
	t22b := fmt.Sprintf(wantT22b, "/etc/backup")
	for _, a := range []GateAction{GatePromotePlanned, GatePromoteEmergency, GateRebuildOldMaster} {
		got := g.row(a, "backup")
		wantRow(t, got, GateRed, t22b, wantG8f)
		if want := a != GatePromoteEmergency; got.NeedsAck != want {
			t.Errorf("%s: NeedsAck = %v, want %v", a, got.NeedsAck, want)
		}
	}
	// The agent's own verdict does not turn it green or yellow.
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.Backup = &proto.BackupState{Status: proto.BackupPending} })
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed, t22b, wantG8f)
	g.m.detach()
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed, t22b, wantG8f)
	g.m.attach()
	// Every refused tree; /usr/local stays accepted.
	for dir, red := range map[string]bool{"/usr/share/b": true, "/var/lib/dpkg/info": true, "/var": true,
		"/usr/local/backup": false, "/var/lib/mysql/b": false, "/run/backup": false} {
		if err := g.e.st.SetServerBackup(g.m.id, dir, 0); err != nil {
			t.Fatal(err)
		}
		got := g.row(GatePromotePlanned, "backup")
		if red {
			wantRow(t, got, GateRed, fmt.Sprintf(wantT22b, dir), wantG8f)
		} else if got.Status == GateRed {
			t.Errorf("%s: row %+v", dir, got)
		}
	}
	// The folder in the row is bounded like the row's other values.
	long := "/etc/" + strings.Repeat("a", 400)
	if err := g.e.st.SetServerBackup(g.m.id, long, 0); err != nil {
		t.Fatal(err)
	}
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateRed, fmt.Sprintf(wantT22b, long[:300]+"…"), wantG8f)

	// Start functions: a planned promote without the tick is refused for
	// it (TestStoredSystemFolderTickPasses has the tick); an emergency
	// starts.
	p := newPromoteRig(t)
	e := p.e
	if err := e.st.SetServerBackup(p.m.id, "/etc/backup", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: p.m.id,
		CandidateServerID: p.c.id}); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("planned promote with a system backup folder, no tick = %v, want ErrBackupAck", err)
	}
	now := time.Now()
	p.h.set(p.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: now,
		Snap: &proto.HealthSnapshot{MySQLOK: false, RolePin: "master", ClockUnixMS: now.UnixMilli(), DiskTotal: 100,
			DiskFree: 50, Backup: &proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonInvalid}}})
	p.h.mu.Lock()
	delete(p.h.green, p.m.id) // the scripted report, as it is
	p.h.mu.Unlock()
	p.offline(p.d)
	for _, fa := range []*fakeAgent{p.c, p.b} {
		fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
	}
	if mode := e.r.PromoteMode(p.m.id); mode != proto.PromoteEmergency {
		t.Fatalf("mode = %q, want emergency", mode)
	}
	res, err := e.r.Gate(GateInput{Action: GatePromoteEmergency, MasterID: p.m.id, TargetID: p.c.id})
	if err != nil {
		t.Fatal(err)
	}
	if row := gateRow(t, res, keyBackup); row.Status != GateRed || row.Detail != t22b || row.NeedsAck {
		t.Fatalf("emergency backup row = %+v, want red T22b without the tick", row)
	}
	id, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: p.m.id,
		CandidateServerID: p.c.id, Mode: proto.PromoteEmergency, AcceptUnreachable: []int64{p.d.id}})
	if err != nil {
		t.Fatalf("emergency promote with a system backup folder: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestBackupCardNoExtrapolation (spec 5.10): the gate's backup row judges
// only a live report of the master, as the backup alert does: a connected
// agent silent longer than StaleAfter does not turn the row red by the
// time since its report (its file was an hour old then). A planned promote
// and a rebuild ask for the tick (T8); the other actions say why the row
// is not judged (P33).
func TestBackupCardNoExtrapolation(t *testing.T) {
	g := newGateRig(t)
	g.snap(g.m, func(s *proto.HealthSnapshot) {
		s.Backup = &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 10}
	})
	wantGreen(t, g.row(GatePromotePlanned, "backup"))
	g.advance(3 * 24 * time.Hour)
	for _, a := range []GateAction{GatePromotePlanned, GateRebuildOldMaster} {
		got := g.row(a, "backup")
		wantRow(t, got, GateYellow, wantT8, "")
		if !got.NeedsAck {
			t.Errorf("%s: no tick asked", a)
		}
	}
	got := g.row(GatePromoteEmergency, "backup")
	wantRow(t, got, GateYellow, "Cadangan (backup) di db-master belum diketahui: laporan terakhir server ini sudah lama (3 hari lalu).", "")
	if got.NeedsAck || strings.Contains(got.Detail, "berumur") {
		t.Errorf("emergency row %+v", got)
	}
	// A report from the agent's backlog is not live either, whatever its
	// age.
	v, _ := g.h.View(g.m.id)
	v.ReceivedAt, v.Backlog = g.now(), true
	v.Snap.Backup = &proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 30 * 24 * 3600, NewestSize: 10}
	g.h.set(g.m.id, v)
	wantRow(t, g.row(GatePromotePlanned, "backup"), GateYellow, wantT8, "")
	wantRow(t, g.row(GatePromoteEmergency, "backup"), GateYellow,
		"Cadangan (backup) belum diketahui: agent db-master belum melaporkannya.", "")
}

// TestStoredSystemFolderTickPasses (Ruling R83, spec 5.6): the red T22b
// row asks for the backup tick on a planned promote and a rebuild, and the
// tick passes it, as it passes T8; without the tick both are refused. The
// tick clears no other red row: TLS on a planned promote, and a backup row
// red for another reason (no file in the folder).
func TestStoredSystemFolderTickPasses(t *testing.T) {
	ctx := context.Background()
	plan := func(p *promoteRig, ack bool) (string, error) {
		return p.e.r.StartPromote(ctx, PromoteParams{MasterServerID: p.m.id, CandidateServerID: p.c.id, BackupAck: ack})
	}
	refusedFor := func(err error, key string) bool {
		var ge *GateError
		return errors.As(err, &ge) && slices.Contains((GateResult{Rows: ge.Rows}).RedKeys(), key)
	}

	// Planned promote: refused without the tick, started with it.
	p := newPromoteRig(t)
	if err := p.e.st.SetServerBackup(p.m.id, "/etc/backup", 0); err != nil {
		t.Fatal(err)
	}
	res, err := p.e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: p.m.id, TargetID: p.c.id})
	if row := gateRow(t, res, keyBackup); err != nil || row.Status != GateRed || !row.NeedsAck {
		t.Fatalf("backup row = %+v, %v; want red with the tick asked", row, err)
	}
	if _, err := plan(p, false); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("planned promote without the tick = %v, want ErrBackupAck", err)
	}
	id, err := plan(p, true)
	if err != nil {
		t.Fatalf("planned promote with the tick: %v", err)
	}
	p.e.waitJob(id, store.JobSucceeded)

	// Another red row still refuses with the tick.
	p = newPromoteRig(t)
	if err := p.e.st.SetServerBackup(p.m.id, "/etc/backup", 0); err != nil {
		t.Fatal(err)
	}
	if err := p.e.st.SetReplicaTLSVerified(p.b.id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := plan(p, true); !refusedFor(err, keyTLS) || refusedFor(err, keyBackup) {
		t.Fatalf("planned promote with the tick and TLS red = %v, want refused for tls only", err)
	}
	// A backup row red for another reason still refuses with the tick.
	p = newPromoteRig(t)
	p.h.set(p.m.id, func() monitor.View {
		v, _ := p.h.View(p.m.id)
		s := *v.Snap
		s.Backup = &proto.BackupState{Status: proto.BackupNone}
		v.Snap = &s
		return v
	}())
	p.h.mu.Lock()
	delete(p.h.green, p.m.id) // the scripted report, as it is
	p.h.mu.Unlock()
	if _, err := plan(p, true); !refusedFor(err, keyBackup) {
		t.Fatalf("planned promote with the tick and an empty folder = %v, want refused for backup", err)
	}

	// Rebuild: refused without the tick, started with it.
	g := rebuildRig(t)
	e := g.e
	if err := e.st.SetServerBackup(g.c.id, "/etc/backup", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := g.startRebuild(); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("rebuild without the tick = %v, want ErrBackupAck", err)
	}
	noRebuildStarted(t, g)
	id, err = e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.c.id,
		TargetServerID: g.m.id, RebuildOldMaster: true, ConfirmWipe: true, BackupAck: true})
	if err != nil {
		t.Fatalf("rebuild with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}
