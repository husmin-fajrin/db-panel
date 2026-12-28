package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	healthmon "github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// resyncReplica is a ready replica of topo following dbs (none = all) that
// replicates from the master and holds onTarget (with their sizes in its
// inventory). Its preflight answers as the agent does on a resync: the
// databases on WipeList are confirmed, any other one the master has is a
// leftover to confirm, and CLONE is offered for all databases when
// nothing else is left.
func (e *env) resyncReplica(topo store.Topology, onTarget []proto.DatabaseInfo, dbs ...string) *fakeAgent {
	e.t.Helper()
	r := e.followingReplica(topo, dbs...)
	if err := e.st.SetInventory(store.Inventory{ServerID: r.id, Connected: true, Version: "8.4.3", Series: "8.4",
		Databases: onTarget, UpdatedAt: time.Now()}); err != nil {
		e.t.Fatal(err)
	}
	r.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: onTarget})
	r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerID: 77, ServerUUID: targetUUID,
		Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1", SourcePort: 3306, IORunning: "Yes", SQLRunning: "Yes"}})
	r.reply("mysql.resetReplica", nil)
	r.on("mysql.configure", func(raw json.RawMessage) (any, error) {
		var p proto.ConfigureParams
		json.Unmarshal(raw, &p)
		id := p.ServerID
		if id == 0 {
			id = 77 // kept
		}
		return proto.ConfigureResult{ServerID: id}, nil
	})
	r.on("mysql.preflight", func(raw json.RawMessage) (any, error) {
		var p proto.PreflightParams
		json.Unmarshal(raw, &p)
		var left []string
		for _, d := range onTarget {
			if !slices.Contains(p.WipeList, d.Name) {
				left = append(left, d.Name)
			}
		}
		method := "dump"
		if p.Resync && len(p.Databases) == 0 && len(left) == 0 {
			method = "clone"
		}
		if len(left) > 0 && !p.ConfirmWipe {
			return proto.PreflightResult{Worst: proto.CheckNeedsConfirm, Method: method, Checks: []proto.Check{
				{ID: "leftover", Status: proto.CheckNeedsConfirm, Title: "Database bernama sama dengan di master"}}}, nil
		}
		return proto.PreflightResult{Worst: proto.CheckOK, Method: method}, nil
	})
	return r
}

func resyncSteps() []string {
	return []string{"Periksa master", "Periksa server tujuan", stepAccountName, "Siapkan replika", "Salin data",
		"Pasang sertifikat MySQL", "Sambungkan replikasi", "Verifikasi"}
}

func TestResyncHappyPathOneConfirmation(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
	if err := e.st.SetReplicaPaused(r.id, true); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		<-release
		return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
	})
	// Where the sweep runs: what the replica had received by then.
	var sweptAfter []string
	m.on("mysql.sweepDumpUsers", func(json.RawMessage) (any, error) {
		sweptAfter = r.cmds(0)
		return proto.SweepDumpUsersResult{Dropped: []string{"'dbpanel_dump_0badc0de'@'10.0.0.2'"}}, nil
	})

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
	if err != nil {
		t.Fatalf("StartResync: %v", err)
	}
	e.waitFor("dump started", func() bool { return r.startedJobs() == 1 })
	if rep := e.replica(r.id); rep.State != store.ReplicaResyncing {
		t.Fatalf("replica state during resync = %q", rep.State)
	}
	close(release)
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindResyncReplica {
		t.Fatalf("job kind = %q", j.Kind)
	}
	var names []string
	for _, s := range steps {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, resyncSteps()) {
		t.Fatalf("steps = %v", names)
	}
	want := slices.Repeat([]string{store.StepDone}, 8)
	if got := stepStatuses(steps); !slices.Equal(got, want) {
		t.Fatalf("step statuses = %v (no step may wait)", got)
	}
	// The Monitor hears of resyncing, ready and the cleared pause.
	if n := e.alerts.changes(r.id); n < 3 {
		t.Fatalf("ReplicaChanged called %d times, want at least 3", n)
	}

	var pre proto.PreflightParams
	r.params("mysql.preflight", &pre)
	if !pre.Resync || !slices.Equal(pre.WipeList, []string{"a", "x"}) || pre.ReclaimBytes != 150 ||
		!slices.Equal(pre.Databases, []string{"a"}) || pre.ConfirmWipe {
		t.Fatalf("preflight params = %+v", pre)
	}
	if n := len(r.allParams("mysql.preflight")); n != 1 {
		t.Fatalf("preflight called %d times, want 1", n)
	}
	// The replica keeps its own server_id: no new one, no restart.
	var conf proto.ConfigureParams
	r.params("mysql.configure", &conf)
	if conf.ServerID != 0 || conf.Role != "replica" {
		t.Fatalf("configure params = %+v", conf)
	}
	wantCmds(t, "replica", r.cmds(0), []string{"probe", "mysql.preflight", "mysql.testSourceLogin",
		"mysql.testSourceLogin", "mysql.configure", "mysql.setReadOnly",
		"mysql.status", "mysql.ensureCheckAccount", "mysql.status", "mysql.resetReplica", "mysql.tlsTrust", "mysql.dropDatabases",
		"mysql.dumpFrom", "mysql.tlsRequest", "mysql.tlsInstall", "mysql.status", "mysql.testSourceLogin", "mysql.ensureCheckAccount", "mysql.tlsTrust",
		"mysql.configureReplication", "mysql.tlsTrust", "mysql.startReplica", "mysql.tlsTrust", "mysql.startReplica",
		"mysql.waitSynced"})
	var dr proto.DropDatabasesParams
	r.params("mysql.dropDatabases", &dr)
	if !slices.Equal(dr.Databases, []string{"a", "x"}) {
		t.Fatalf("dropDatabases = %v", dr.Databases)
	}
	// Leftover dump accounts are swept at the start of Siapkan replika,
	// before the target is configured and before the dump's own account.
	// The fresh read of the master's databases comes right before the
	// replica's preflight (enforceWipeOnly).
	wantCmds(t, "master", m.cmds(0), []string{"mysql.status", "mysql.inventory", "mysql.status", "mysql.ensureReplicaAccount",
		"mysql.status", "mysql.sweepDumpUsers", "mysql.createDumpUser", "mysql.dropUser", "mysql.ensureReplicaAccount",
		"mysql.status", "mysql.status", "mysql.recordReplicas"})
	// (The account's login test comes between them.)
	wantCmds(t, "replica before the sweep", sweptAfter, []string{"probe", "mysql.preflight", "mysql.testSourceLogin",
		"mysql.testSourceLogin"})
	var sw proto.SweepDumpUsersParams
	m.params("mysql.sweepDumpUsers", &sw)
	if sw.OlderThanSec != 86400 {
		t.Fatalf("sweep older_than_sec = %d", sw.OlderThanSec)
	}

	rep := e.replica(r.id)
	if rep.State != store.ReplicaReady || rep.Paused || rep.LastError != "" || !slices.Equal(rep.Databases, []string{"a"}) {
		t.Fatalf("replica after resync = %+v", rep)
	}
	if srv, _ := e.st.GetServer(r.id); srv.Role != store.RoleReplica {
		t.Fatalf("role = %q", srv.Role)
	}
	// The Monitor hears it right after the job is stored as finished.
	e.waitFor("JobEnded", func() bool {
		_, ended := e.alerts.lists()
		return slices.Contains(ended, fmt.Sprintf("%d %s", r.id, id))
	})
}

func TestResyncStopsForUnknownLeftover(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	// b showed up on the replica after the modal listed what is dropped.
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "b", Bytes: 200}}, "a")

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobWaiting)
	if j.CurrentStep != 1 || !strings.Contains(j.ParamsJSON, `"wait_reason":"wipe"`) {
		t.Fatalf("job = %+v", j)
	}
	if msg := steps[1].Message; !strings.Contains(msg, "b") || strings.Contains(msg, "a,") || strings.Contains(msg, ", a") {
		t.Fatalf("waiting message = %q, want only b", msg)
	}
	if n := r.count("mysql.dropDatabases"); n != 0 {
		t.Fatal("databases dropped before approval")
	}
	if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var dr proto.DropDatabasesParams
	r.params("mysql.dropDatabases", &dr)
	if !slices.Equal(dr.Databases, []string{"a", "b"}) {
		t.Fatalf("dropDatabases = %v", dr.Databases)
	}
	var pre proto.PreflightParams
	r.params("mysql.preflight", &pre)
	if !pre.Resync || !pre.ConfirmWipe || !slices.Equal(pre.WipeList, []string{"a", "b"}) {
		t.Fatalf("preflight after approval = %+v", pre)
	}
}

func TestResyncUsesCloneForAllDatabases(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "b", Bytes: 200}})

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	_, steps := e.waitJob(id, store.JobSucceeded)
	if got := stepStatuses(steps); !slices.Equal(got, slices.Repeat([]string{store.StepDone}, 8)) {
		t.Fatalf("step statuses = %v", got)
	}
	if r.count("mysql.cloneFrom") != 1 || r.count("mysql.dumpFrom") != 0 || r.count("mysql.dropDatabases") != 0 {
		t.Fatalf("replica commands = %v", r.cmds(0))
	}
	// A CLONE resync sweeps leftover dump accounts too.
	wantCmds(t, "master", m.cmds(0), []string{"mysql.status", "mysql.inventory", "mysql.status", "mysql.ensureReplicaAccount",
		"mysql.status", "mysql.sweepDumpUsers", "mysql.createDumpUser", "mysql.dropUser", "mysql.ensureReplicaAccount",
		"mysql.status", "mysql.status", "mysql.recordReplicas"})
	var pre proto.PreflightParams
	r.params("mysql.preflight", &pre)
	if !pre.Resync || len(pre.Databases) != 0 || pre.ReclaimBytes != 300 {
		t.Fatalf("preflight params = %+v", pre)
	}

	// ForceDump still dumps.
	id, err = e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "b"}, ForceDump: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if r.count("mysql.dumpFrom") != 1 || r.count("mysql.cloneFrom") != 1 {
		t.Fatalf("replica commands = %v", r.cmds(0))
	}
}

func TestResyncRefusedWhileBusy(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
	r.blockingJob("mysql.dumpFrom")
	ctx := context.Background()

	if _, err := e.r.StartResync(ctx, ResyncParams{ServerID: m.id}); err == nil || !strings.Contains(err.Error(), "bukan replika") {
		t.Fatalf("StartResync(master) = %v", err)
	}
	id, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor("dump started", func() bool { return r.startedJobs() == 1 })
	if _, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}}); err == nil {
		t.Fatal("second StartResync succeeded")
	}
	// No control runs while the job does.
	mark := r.mark()
	for name, fn := range map[string]func() error{
		"StopReplica":   func() error { return e.r.StopReplica(ctx, r.id) },
		"StartReplica":  func() error { _, err := e.r.StartReplica(ctx, r.id); return err },
		"Relock":        func() error { return e.r.Relock(ctx, r.id) },
		"DetachReplica": func() error { return detachErr(e.r, ctx, r.id) },
	} {
		if err := fn(); err == nil {
			t.Errorf("%s during a resync succeeded", name)
		}
	}
	if got := r.cmds(mark); len(got) != 0 {
		t.Fatalf("commands sent during a resync: %v", got)
	}

	// Canceled: the server stays a replica, failed, and can be resynced
	// again.
	if err := e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobCanceled)
	rep := e.replica(r.id)
	if rep.State != store.ReplicaFailed {
		t.Fatalf("replica after cancel = %+v", rep)
	}
	if srv, _ := e.st.GetServer(r.id); srv.Role != store.RoleReplica {
		t.Fatalf("role after cancel = %q", srv.Role)
	}
	if n := r.count("mysql.releaseRole"); n != 0 {
		t.Fatal("role released on a canceled resync")
	}
	r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
	})
	id, err = e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatalf("StartResync after cancel: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestJobFailedClosesOnLaterJob wires the real Monitor: a failed resync
// opens job_failed; a later resync that succeeds closes it, and so does
// detaching the replica after another failure.
func TestJobFailedClosesOnLaterJob(t *testing.T) {
	e := newEnv(t)
	mon := healthmon.New(healthmon.Deps{Store: e.st, Hub: e.hub, Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(mon.Close)
	e.r.d.Alerts = mon
	_, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
	ctx := context.Background()
	isOpen := func() bool {
		_, err := e.st.GetOpenAlert(healthmon.KindJobFailed, r.id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	failPreflight := func() {
		r.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckFail, Method: "dump",
			Checks: []proto.Check{{ID: "disk", Status: proto.CheckFail, Title: "Ruang disk", Detail: "penuh"}}})
	}

	failPreflight()
	a, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(a, store.JobFailed)
	e.waitFor("job_failed opened by the failed resync", isOpen)
	// A new resync B (not a retry of A) succeeds: the alert closes.
	r.reply("mysql.preflight", proto.PreflightResult{Worst: proto.CheckOK, Method: "dump"})
	b, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(b, store.JobSucceeded)
	e.waitFor("job_failed closed by a later resync succeeding", func() bool { return !isOpen() })

	// Detaching a replica whose resync failed closes it too.
	failPreflight()
	c, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(c, store.JobFailed)
	e.waitFor("job_failed opened by the second failed resync", isOpen)
	if _, err := e.r.DetachReplica(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	if isOpen() {
		t.Fatal("job_failed still open after the replica was detached")
	}
}

// TestResyncRefusedWhileLockMayStand (4b final review, parked Minor): after
// a failed planned promotion whose unlock was never confirmed, the
// master's guard may still hold the lock and, at its deadline, quarantine
// the master if a replica it has seen is writable. Resync ulang, Buat
// replika and Tambah database each make a replica writable for a while,
// so each is refused with T15b until the lock's deadline plus the guard's
// grace, and past it until a live report of the master with both
// read-only flags off proves the lock gone; then each is accepted again
// (here it goes on to its next check).
func TestResyncRefusedWhileLockMayStand(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.emergencyAfterFailedPlanned(func(json.RawMessage) (any, error) {
		return nil, &proto.Error{Code: proto.CodeOffline, Message: "agent offline"}
	})
	deadline := g.promotion().LockAt.Add(30 * time.Minute) // the rig's lock: LockedAt + 30 min
	planned := g.promotion().JobID
	// A replica following a subset, for Tambah database.
	sub := e.agent("rep-sub", "10.0.0.5")
	if _, err := e.st.AddReplica(g.topo.ID, sub.id, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(sub.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	target := e.agent("baru", "10.0.0.6")
	ctx := context.Background()
	// Failed jobs of b and sub, for Ulangi.
	failedJob := func(id, kind string, serverID int64, params string) string {
		t.Helper()
		if err := e.st.CreateJob(store.Job{ID: id, Kind: kind, ServerID: serverID, TopologyID: g.topo.ID, ParamsJSON: params,
			CreatedAt: time.Now()}, []string{"x"}); err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpdateJob(id, store.JobFailed, 0, "gagal", time.Now()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	failedResync := failedJob("failed-resync", KindResyncReplica, g.b.id, "{}")
	failedDrop := failedJob("failed-drop", KindRemoveDatabases, sub.id, `{"drop_data":true}`)
	starts := []struct {
		what  string
		start func() error
		// after is what refuses it once the lock has decided.
		after string
	}{
		{"Resync ulang", func() error {
			_, err := e.r.StartResync(ctx, ResyncParams{ServerID: g.b.id})
			return err
		}, "pekerjaan"},
		{"Buat replika", func() error {
			_, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: g.m.id, TargetServerID: target.id,
				Databases: []string{"tidak-ada"}})
			return err
		}, "tidak-ada"},
		{"Tambah database", func() error {
			_, err := e.r.StartAddDatabases(ctx, sub.id, []string{"tidak-ada"})
			return err
		}, "tidak ada di master"},
		// Dropping the data lifts read-only on the replica (fix round 1).
		{"Lepas database", func() error {
			_, err := e.r.StartRemoveDatabases(ctx, sub.id, []string{"tidak-ada"}, true)
			return err
		}, "tidak diikuti replika ini"},
		// Ulangi of a failed job of those kinds loads data the same way.
		{"Resync ulang", func() error { return e.r.Retry(failedResync, JobAck{}) }, "pekerjaan lain"},
		{"Lepas database", func() error { return e.r.Retry(failedDrop, JobAck{}) }, "pekerjaan lain"},
	}
	check := func(when string, now time.Time, refused bool) {
		t.Helper()
		e.r.now = func() time.Time { return now }
		for _, s := range starts {
			err := s.start()
			if refused {
				if err == nil {
					t.Fatalf("%s %s: accepted while the lock may stand", s.what, when)
				}
				// T15b, naming the planned promote job (K13); the master's agent
				// is away, so it names no button (P256).
				want := "Master db-master mungkin masih terkunci oleh promote terencana sebelumnya. " + s.what +
					" tidak dijalankan selama itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci " +
					`master bisa mengkarantina master. ` + fmt.Sprintf(wantP256, planned)
				if ls, ok := errors.AsType[*LockStandsError](err); !ok || err.Error() != want || ls.JobID != planned ||
					ls.Code != "load" || ls.What != s.what {
					t.Errorf("%s %s: refusal %q (%T), want %q", s.what, when, err, err, want)
				}
				continue
			}
			if err == nil || strings.Contains(err.Error(), "mungkin masih terkunci") || !strings.Contains(err.Error(), s.after) {
				t.Errorf("%s %s: %v, want past the lock check to %q", s.what, when, err, s.after)
			}
		}
	}
	check("now", time.Now(), true)
	// Lepas database without dropping the data lifts nothing: not refused.
	if _, err := e.r.StartRemoveDatabases(ctx, sub.id, []string{"tidak-ada"}, false); err == nil ||
		!strings.Contains(err.Error(), "tidak diikuti replika ini") {
		t.Fatalf("Lepas database without drop: %v", err)
	}
	// Past the deadline but within the grace: still refused.
	check("within the grace", deadline.Add(30*time.Second), true)
	// Past both, the master's agent still away: no live report proves the
	// lock gone, so still refused (N-2).
	later := deadline.Add(proto.PromoteLockGrace + time.Second)
	check("after the grace without a live master report", later, true)
	// Past both: the guard has decided. A busy b shows the resync got past
	// the lock check without starting a job.
	for _, srv := range []int64{g.b.id, sub.id} {
		if err := e.st.CreateJob(store.Job{ID: fmt.Sprintf("busy-%d", srv), Kind: KindMySQLTLS, ServerID: srv, ParamsJSON: "{}",
			CreatedAt: time.Now()}, []string{"x"}); err != nil {
			t.Fatal(err)
		}
	}
	// Tambah and Lepas database now meet sub's busy job first.
	starts[2].after, starts[3].after = "pekerjaan", "pekerjaan"
	// Its live report with both flags off proves it gone: accepted.
	g.m.attach()
	v := healthyView(healthmon.StatusHealthy, masterGTID, nil)
	v.ReceivedAt = later
	g.h.set(g.m.id, v)
	check("after the grace", later, false)
	if rep := e.replica(g.b.id); rep.State != store.ReplicaReady {
		t.Fatalf("b after the refusals = %s, want ready", rep.State)
	}
}

// failedResync starts a resync of r with wipe and only, and waits until the
// job fails at "Periksa server tujuan" (step 1), where the replica's
// preflight runs. Neither mysql.preflight nor mysql.dropDatabases may have
// reached the replica. It returns the job's error.
func failedResync(t *testing.T, e *env, r *fakeAgent, wipe, only []string) string {
	t.Helper()
	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: wipe, WipeOnly: only})
	if err != nil {
		t.Fatalf("StartResync: %v", err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 1 || steps[1].Status != store.StepFailed {
		t.Fatalf("job %+v steps %+v, want a failure at step 1", j, steps)
	}
	for _, cmd := range []string{"mysql.preflight", "mysql.dropDatabases", "mysql.dumpFrom", "mysql.cloneFrom"} {
		if n := r.count(cmd); n != 0 {
			t.Errorf("%s sent %d times to the replica of a refused resync", cmd, n)
		}
	}
	return j.Error
}

func TestPreflightRefusesUnacknowledgedReplicaOnly(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master") // the master has a and b
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "laporan", Bytes: 50}}, "a")

	got := failedResync(t, e, r, []string{"a", "laporan"}, nil)
	want := "database laporan hanya ada di replika dan belum diakui akan dibuang; mulai Resync ulang lagi dari halaman replika"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("job error = %q, want %q", got, want)
	}
	if rep, _ := e.st.GetReplicaByServer(r.id); rep.State != store.ReplicaFailed {
		t.Fatalf("replica state = %q", rep.State)
	}
}

func TestPreflightRefusesWhenMasterInventoryUnreadable(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
	// The stored inventory of the master is fine and lists a; only the
	// fresh read fails, and it is the only one that counts.
	m.fail("mysql.inventory", "login MySQL gagal: 1045 Access denied")

	got := failedResync(t, e, r, []string{"a"}, nil)
	if !strings.Contains(got, "inventaris master tidak bisa dibaca; pekerjaan ditolak agar tidak ada database yang dibuang tanpa dicek") {
		t.Fatalf("job error = %q", got)
	}
	if n := m.count("mysql.inventory"); n != 1 {
		t.Fatalf("master inventory read %d times, want 1", n)
	}
}

func TestPreflightUsesFreshMasterInventory(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	// The stored inventory is stale: it still lists laporan, which the
	// master no longer has (the agent's answer, below, is what counts).
	stale := []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "laporan", Bytes: 50}}
	if err := e.st.SetInventory(store.Inventory{ServerID: m.id, Connected: true, Version: "8.4.3", Series: "8.4",
		Databases: stale, MasterReady: true, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "laporan", Bytes: 50}}, "a")

	got := failedResync(t, e, r, []string{"a", "laporan"}, nil)
	if !strings.Contains(got, "database laporan hanya ada di replika") {
		t.Fatalf("job error = %q", got)
	}
	if inv, _ := e.st.GetInventory(m.id); len(inv.Databases) != 2 || inv.Databases[0].Name != "a" || inv.Databases[1].Name != "b" {
		t.Fatalf("stored master inventory after the fresh read = %+v", inv.Databases)
	}
}

func TestPreflightAcceptsAcknowledgedReplicaOnly(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	// a is on the master too: acknowledging it (a stale acknowledgement) is
	// harmless; a repeated name is stored once.
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "laporan", Bytes: 50}}, "a")

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id,
		WipeList: []string{"a", "laporan"}, WipeOnly: []string{"laporan", "a", "laporan"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	var pre proto.PreflightParams
	r.params("mysql.preflight", &pre)
	if !slices.Equal(pre.PeerDatabases, []string{"a", "b"}) {
		t.Fatalf("PeerDatabases = %v, want the fresh read [a b]", pre.PeerDatabases)
	}
	var dr proto.DropDatabasesParams
	r.params("mysql.dropDatabases", &dr)
	if !slices.Equal(dr.Databases, []string{"a", "laporan"}) {
		t.Fatalf("dropDatabases = %v", dr.Databases)
	}
	j, _, _ := e.st.GetJob(id)
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.WipeOnly, []string{"a", "laporan"}) {
		t.Fatalf("stored WipeOnly = %v, want sorted and unique", st.WipeOnly)
	}
	if st.ConfirmedAt.IsZero() || time.Since(st.ConfirmedAt) > time.Minute {
		t.Fatalf("ConfirmedAt = %v", st.ConfirmedAt)
	}
}

// Names are data and are compared exactly (byte for byte, like the wipe
// list's own validation): case, spaces, quotes, backticks, dots and unicode
// all count.
func TestPreflightComparesNamesExactly(t *testing.T) {
	odd := []string{"A", "my db", `it's`, "back`tick", "dot.ted", "ünï", "a ", " a", "a​"}
	for _, name := range odd {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: name, Bytes: 5}}, "a")
			// The master has a and b; name differs from them, so it is
			// replica-only and refused unacknowledged.
			got := failedResync(t, e, r, []string{"a", name}, nil)
			// A name with a character that does not print (the zero-width
			// space) is shown quoted, so the difference stays visible
			// (nameText).
			if !strings.Contains(got, "database "+nameText(name)+" hanya ada di replika") {
				t.Fatalf("job error = %q", got)
			}
		})
	}
}

// With nothing to drop there is nothing to acknowledge: the master's agent
// is not asked for its databases, and an unreadable master does not stop it.
func TestResyncWithEmptyWipeListDoesNotReadMasterInventory(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	m.fail("mysql.inventory", "login MySQL gagal: 1045 Access denied")
	r := e.resyncReplica(topo, nil, "a")

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := m.count("mysql.inventory"); n != 0 {
		t.Fatalf("master inventory read %d times with an empty wipe list", n)
	}
}

// failingCopyResync is a resync of a replica holding a and x (x only on
// the replica, acknowledged) whose first dump fails: the job fails at
// "Salin data" after the old databases were dropped.
func failingCopyResync(t *testing.T, e *env) (m, r *fakeAgent, id string) {
	t.Helper()
	m, topo := e.readyMaster("db-master")
	r = e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
	var dumps atomic.Int32
	r.job("mysql.dumpFrom", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		if dumps.Add(1) == 1 {
			return nil, errors.New("disk penuh")
		}
		return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
	})
	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "x"}, WipeOnly: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if steps[j.CurrentStep].Name != "Salin data" {
		t.Fatalf("job failed at %q, want Salin data", steps[j.CurrentStep].Name)
	}
	e.waitIdle(id)
	return m, r, id
}

// TestRetryResyncFailedAtCopyNeedsToken (spec 5.10): "Ulangi" of a resync
// that failed while copying needs a fresh confirmation; with it, the
// master's databases are read fresh and the preflight runs again before
// anything is dropped, although the job resumes at "Salin data".
func TestRetryResyncFailedAtCopyNeedsToken(t *testing.T) {
	e := newEnv(t)
	m, r, id := failingCopyResync(t, e)
	rmark, mmark := r.mark(), m.mark()

	if err := e.r.Retry(id, JobAck{WipeOnly: []string{"x"}}); !errors.Is(err, ErrJobNeedsConfirm) {
		t.Fatalf("Retry without confirmation = %v, want ErrJobNeedsConfirm", err)
	}
	// An acknowledgement of a database the job does not drop is refused.
	if err := e.r.Retry(id, JobAck{Confirmed: true, WipeOnly: []string{"x", "lain"}}); err == nil {
		t.Fatal("Retry acknowledging a database outside the wipe list was accepted")
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job after refused retries = %+v", j)
	}
	if st := e.storedState(id); !slices.Equal(st.WipeOnly, []string{"x"}) {
		t.Fatalf("refused retry changed WipeOnly to %v", st.WipeOnly)
	}
	wantCmds(t, "replica", r.cmds(rmark), nil)
	wantCmds(t, "master", m.cmds(mmark), nil)

	// The master's databases are read before the replica's preflight.
	var replicaBeforeInventory []string
	m.on("mysql.inventory", func(json.RawMessage) (any, error) {
		replicaBeforeInventory = r.cmds(rmark)
		return proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs}, nil
	})
	if err := e.r.Retry(id, JobAck{Confirmed: true, WipeOnly: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	if n := m.count("mysql.inventory"); n != 2 {
		t.Fatalf("master inventory read %d times, want 2 (start and retry)", n)
	}
	for _, c := range replicaBeforeInventory {
		if c == "mysql.preflight" || c == "mysql.dropDatabases" {
			t.Fatalf("replica got %s before the fresh master read: %v", c, replicaBeforeInventory)
		}
	}
	cmds := r.cmds(rmark)
	pre, drop := slices.Index(cmds, "mysql.preflight"), slices.Index(cmds, "mysql.dropDatabases")
	if pre < 0 || drop < 0 || pre > drop {
		t.Fatalf("replica commands after the retry = %v, want mysql.preflight before mysql.dropDatabases", cmds)
	}
	if slices.Contains(cmds, "probe") {
		t.Fatalf("the retry ran Periksa server tujuan again instead of resuming: %v", cmds)
	}
	if st := e.storedState(id); st.ConfirmedAt.IsZero() || time.Since(st.ConfirmedAt) > time.Minute {
		t.Fatalf("ConfirmedAt after the retry = %v", st.ConfirmedAt)
	}
}

// A retry whose fresh read finds the acknowledged database on the master
// no longer, and not acknowledged again, drops nothing.
func TestRetryResyncNeedsWipeOnlyAgain(t *testing.T) {
	e := newEnv(t)
	_, r, id := failingCopyResync(t, e)
	rmark := r.mark()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if !strings.Contains(j.Error, "database x hanya ada di replika dan belum diakui") {
		t.Fatalf("job error = %q", j.Error)
	}
	for _, c := range r.cmds(rmark) {
		if c == "mysql.dropDatabases" || c == "mysql.dumpFrom" || c == "mysql.preflight" {
			t.Fatalf("replica got %s although x was not acknowledged again", c)
		}
	}
}

// TestRetryRefusedAfter24h: a job that drops data is not retried more than
// 24 hours after its last confirmation; a job stored without ConfirmedAt
// counts from its creation.
func TestRetryRefusedAfter24h(t *testing.T) {
	for _, tc := range []struct {
		name               string
		created, confirmed time.Time
		stale              bool
	}{
		{"confirmed 25 h ago", time.Now().Add(-26 * time.Hour), time.Now().Add(-25 * time.Hour), true},
		{"no ConfirmedAt, created 25 h ago", time.Now().Add(-25 * time.Hour), time.Time{}, true},
		{"confirmed 23 h ago", time.Now().Add(-30 * time.Hour), time.Now().Add(-23 * time.Hour), false},
		{"no ConfirmedAt, created 23 h ago", time.Now().Add(-23 * time.Hour), time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
			if err := e.st.SetReplicaState(r.id, store.ReplicaFailed, "gagal"); err != nil {
				t.Fatal(err)
			}
			const id = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
			b, _ := json.Marshal(jobState{MasterServerID: topo.MasterServerID, Databases: []string{"a"}, ConfirmWipe: true,
				Resync: true, WipeList: []string{"a"}, ConfirmedAt: tc.confirmed})
			if err := e.st.CreateJob(store.Job{ID: id, Kind: KindResyncReplica, ServerID: r.id, TopologyID: topo.ID,
				ParamsJSON: string(b), CreatedAt: tc.created}, resyncSteps()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpdateJob(id, store.JobFailed, 0, "gagal", time.Now()); err != nil {
				t.Fatal(err)
			}
			mark := r.mark()
			err := e.r.Retry(id, JobAck{Confirmed: true})
			if !tc.stale {
				if err != nil {
					t.Fatalf("Retry = %v, want accepted", err)
				}
				e.waitJob(id, store.JobSucceeded)
				return
			}
			if !errors.Is(err, ErrConfirmStale) {
				t.Fatalf("Retry = %v, want ErrConfirmStale", err)
			}
			if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
				t.Fatalf("job after a refused retry = %+v", j)
			}
			if st := e.storedState(id); !st.ConfirmedAt.Equal(tc.confirmed) {
				t.Fatalf("refused retry stored ConfirmedAt %v", st.ConfirmedAt)
			}
			wantCmds(t, "replica", r.cmds(mark), nil)
		})
	}
}

// Ruling 15: StartResync keeps only acknowledgements of listed databases.
func TestResyncStoresOnlyListedWipeOnly(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "x"},
		WipeOnly: []string{"x", "lain", "X"}})
	if err != nil {
		t.Fatal(err)
	}
	if st := e.storedState(id); !slices.Equal(st.WipeOnly, []string{"x"}) {
		t.Fatalf("stored WipeOnly = %v, want [x]", st.WipeOnly)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestWipeOnlyRefusalAdviceFitsJobKind (ledger Task 11): a create (or an
// old master's rebuild) whose wipe list holds a database the master no
// longer has is told to acknowledge it in its own Ulangi dialog, not to
// start a Resync.
func TestWipeOnlyRefusalAdviceFitsJobKind(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master") // the master has a and b
	r := e.replicaAgent("replica1", "dump")
	if _, err := e.st.AddReplica(topo.ID, r.id, nil); err != nil {
		t.Fatal(err)
	}
	const id = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeee01"
	b, _ := json.Marshal(jobState{MasterServerID: m.id, ConfirmWipe: true, MasterUUID: masterUUID, Method: "dump",
		WipeList: []string{"laporan"}, ConfirmedAt: time.Now()})
	if err := e.st.CreateJob(store.Job{ID: id, Kind: KindCreateReplica, ServerID: r.id, TopologyID: topo.ID,
		ParamsJSON: string(b), CreatedAt: time.Now()}, createReplicaStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(id, store.JobFailed, 1, "gagal", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	want := "database laporan hanya ada di replika dan belum diakui akan dibuang; ulangi pekerjaan ini dari halamannya dan akui database itu di dialog Ulangi"
	if !strings.HasSuffix(j.Error, want) {
		t.Fatalf("job error = %q, want %q", j.Error, want)
	}
}

// TestResyncLogSaysDroppedOnlyAfterTheDrop (task D17 fix round 1, M4): the
// job log says the old databases "akan dibuang" where the checks end and
// "dibuang" only after the copy that replaced them ran; a refusal before
// the drop never leaves "dibuang" in the log.
func TestResyncLogSaysDroppedOnlyAfterTheDrop(t *testing.T) {
	const will = "Database replika lama yang akan dibuang sebelum salinan: a, x."
	const did = "Database replika lama yang dibuang sebelum salinan: a, x."
	t.Run("copied", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
		r.job("mysql.dumpFrom", func(*jobs.Job, json.RawMessage) (any, error) {
			return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
		})
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		log := e.jobLog(id)
		i, j := strings.Index(log, will), strings.Index(log, did)
		if i < 0 || j < 0 || i > j {
			t.Fatalf("log lacks %q before %q:\n%s", will, did, log)
		}
	})
	t.Run("copy failed after the agent began", func(t *testing.T) {
		const maybe = "Salinan gagal sesudah agent mulai bekerja di replika: database replika lama yang disebut tadi (a, x) mungkin " +
			"sudah dibuang dari server itu, karena pembuangan berjalan sebelum salinan dimulai."
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
		r.job("mysql.dumpFrom", func(*jobs.Job, json.RawMessage) (any, error) {
			return nil, errors.New("koneksi ke master terputus")
		})
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		log := e.jobLog(id)
		if !strings.Contains(log, will) || strings.Contains(log, did) || !strings.Contains(log, maybe) {
			t.Fatalf("log after a copy that failed once the agent began:\n%s", log)
		}
	})
	t.Run("copy start answer lost", func(t *testing.T) {
		// The agent started the copy, but its answer never arrived: it may
		// already have dropped the databases.
		const maybe = "mungkin sudah dibuang dari server itu"
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
		r.job("mysql.dumpFrom", func(*jobs.Job, json.RawMessage) (any, error) {
			return nil, errors.New("koneksi ke master terputus")
		})
		r.dropReply = map[string]bool{"mysql.dumpFrom": true}
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		if log := e.jobLog(id); !strings.Contains(log, maybe) {
			t.Fatalf("log after a lost start answer lacks the warning:\n%s", log)
		}
	})
	t.Run("copy never sent", func(t *testing.T) {
		// The target's agent is gone when the copy command is to be sent:
		// nothing reached it, so the databases cannot be dropped.
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
		m.on("mysql.createDumpUser", func(json.RawMessage) (any, error) {
			r.detach()
			return proto.DumpUserResult{}, nil
		})
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		if log := e.jobLog(id); strings.Contains(log, "mungkin sudah dibuang") {
			t.Fatalf("log of a copy that was never sent has the dropped-databases warning:\n%s", log)
		}
		if r.count("mysql.dumpFrom") != 0 {
			t.Fatalf("mysql.dumpFrom reached the detached agent")
		}
	})
	t.Run("refused before the drop", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
		r.fail("mysql.configure", "server ini ditahan")
		id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"x", "a"}, WipeOnly: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		log := e.jobLog(id)
		if !strings.Contains(log, will) || strings.Contains(log, did) || strings.Contains(log, "mungkin sudah dibuang") {
			t.Fatalf("log after a refusal before the drop:\n%s", log)
		}
	})
}
