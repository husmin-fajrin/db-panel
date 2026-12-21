package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// heldSinceUnix is the time the held reports below carry.
var heldSince = time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

// heldReplica is a replica's view as a held server reports: replication
// stopped, both flags on, HeldSince set, a pin of pin ("" = replica).
func heldReplica(pin string) monitor.View {
	v := replicaView(masterGTID, masterGTID)
	if pin == "" {
		pin = "replica"
	}
	v.Status = monitor.Status{Code: monitor.StatusHeld, Severity: monitor.SevCrit, HeldSince: heldSince}
	s := *v.Snap
	s.RolePin, s.HeldSince = pin, heldSince.Unix()
	rs := *s.Replica
	rs.IORunning, rs.SQLRunning = "No", "No"
	s.Replica = &rs
	v.Snap = &s
	return v
}

// TestPlannedCandidateHeldReasonP135: in a planned promote a held replica is
// refused with P135, the way out (Start replika) in its words.
func TestPlannedCandidateHeldReasonP135(t *testing.T) {
	g := newPromoteRig(t)
	g.h.set(g.b.id, heldReplica(""))
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Mode != proto.PromotePlanned {
		t.Fatalf("mode %q, want planned", v.Mode)
	}
	const p135 = `Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu`
	var found bool
	for _, c := range v.Candidates {
		if c.ServerID != g.b.id {
			if !c.Eligible {
				t.Errorf("%s is not eligible: %q", c.Name, c.Reason)
			}
			continue
		}
		found = true
		if c.Eligible || c.Reason != p135 {
			t.Errorf("held candidate: eligible %v, reason %q; want not eligible, %q", c.Eligible, c.Reason, p135)
		}
	}
	if !found {
		t.Fatal("rep-b is not a candidate")
	}
}

// TestStoppedNotHeldCandidateKeepsTodaysReason: a replica that stopped with
// an error, or outside the panel, without a hold keeps today's reasons, in a
// planned promote.
func TestStoppedNotHeldCandidateKeepsTodaysReason(t *testing.T) {
	g := newPromoteRig(t)
	withErr := replicaView(masterGTID, masterGTID)
	withErr.Status = monitor.Status{Code: monitor.StatusStopped}
	g.h.set(g.b.id, withErr)
	outside := replicaView(masterGTID, masterGTID)
	outside.Status = monitor.Status{Code: monitor.StatusStoppedOutside}
	g.h.set(g.d.id, outside)
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{g.b.id: "Berhenti dengan error", g.d.id: "Dihentikan di luar panel"}
	for _, c := range v.Candidates {
		if w, ok := want[c.ServerID]; ok && c.Reason != w {
			t.Errorf("%s: reason %q, want %q", c.Name, c.Reason, w)
		}
	}
}

// TestHeldEmergencyCandidateStaysRefused: with other replicas registered a
// held replica in an emergency promote is refused with P168, never eligible
// (D6 words the rule; promote_held_test.go has the rest).
func TestHeldEmergencyCandidateStaysRefused(t *testing.T) {
	g := emergencyRigFrom(newPromoteRig(t))
	g.h.set(g.b.id, heldReplica(""))
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Candidates {
		if c.ServerID == g.b.id && (c.Eligible || c.Reason != heldOthersReason([]string{"cand", "rep-d"})) {
			t.Errorf("held candidate in an emergency promote: eligible %v, reason %q", c.Eligible, c.Reason)
		}
	}
}

// heldRig is the promote rig with candidate c held.
func heldRig(t *testing.T) *promoteRig {
	g := newPromoteRig(t)
	g.h.set(g.c.id, heldReplica(""))
	return g
}

func (g *promoteRig) heldView() HeldView {
	g.e.t.Helper()
	hv, err := g.e.r.HeldView(g.c.id)
	if err != nil {
		g.e.t.Fatalf("HeldView: %v", err)
	}
	return hv
}

// TestHeldViewRows: the rows of the table of the design (Perilaku 7), top
// down: a running job of the server (no sentence); no replication channel;
// a standing lock record of a planned promote to this server; a master that
// is down (three ways), not connected or not fresh; else Start replika.
func TestHeldViewRows(t *testing.T) {
	type row struct {
		name  string
		setup func(g *promoteRig)
		want  HeldExit
		job   bool
	}
	rows := []row{
		{"master read, not locked for this server", func(g *promoteRig) {}, HeldExitStart, false},
		{"master read, with a gap to this server", func(g *promoteRig) {
			g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterUUID+":1-130", nil))
		}, HeldExitStart, false},
		{"a standing lock record for this server", func(g *promoteRig) { g.plantStanding(time.Now().Add(-10 * time.Minute)) },
			HeldExitPromoteJob, true},
		{"master Diduga tumbang (MySQL tidak menjawab)", func(g *promoteRig) {
			g.h.set(g.m.id, healthyView(monitor.StatusDown, "", nil))
		}, HeldExitMasterDown, false},
		{"master Diduga tumbang (agent offline)", func(g *promoteRig) {
			g.offline(g.m)
			g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: time.Now(),
				Snap: &proto.HealthSnapshot{MySQLOK: true}})
		}, HeldExitMasterDown, false},
		{"master agent not connected, report still young", func(g *promoteRig) { g.m.detach() }, HeldExitMasterDown, false},
		{"master report not fresh", func(g *promoteRig) {
			v := healthyView(monitor.StatusHealthy, masterGTID, nil)
			v.ReceivedAt = time.Now().Add(-time.Hour)
			g.h.set(g.m.id, v)
		}, HeldExitMasterDown, false},
		{"no replication channel", func(g *promoteRig) {
			v := heldReplica("")
			s := *v.Snap
			s.Replica = nil
			v.Snap = &s
			g.h.set(g.c.id, v)
		}, HeldExitNoChannel, false},
		{"no channel beats a standing lock record", func(g *promoteRig) {
			v := heldReplica("")
			s := *v.Snap
			s.Replica = nil
			v.Snap = &s
			g.h.set(g.c.id, v)
			g.plantStanding(time.Now().Add(-10 * time.Minute))
		}, HeldExitNoChannel, false},
		{"a lock record beats a master that is down", func(g *promoteRig) {
			g.plantStanding(time.Now().Add(-10 * time.Minute))
			g.h.set(g.m.id, healthyView(monitor.StatusDown, "", nil))
		}, HeldExitPromoteJob, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			g := heldRig(t)
			r.setup(g)
			hv := g.heldView()
			if !hv.Held || hv.Quarantined || !hv.Since.Equal(heldSince) || hv.Exit != r.want || (hv.JobID != "") != r.job {
				t.Fatalf("HeldView = %+v, want held since %v, exit %d, job %v", hv, heldSince, r.want, r.job)
			}
		})
	}

	t.Run("a running job of the server: no sentence", func(t *testing.T) {
		g := heldRig(t)
		if err := g.e.st.CreateJob(store.Job{ID: "busyjob000000000000000000000000x", Kind: KindResyncReplica, ServerID: g.c.id,
			TopologyID: g.topo.ID, ParamsJSON: "{}", CreatedAt: time.Now()}, []string{"a"}); err != nil {
			t.Fatal(err)
		}
		if err := g.e.st.UpdateJob("busyjob000000000000000000000000x", store.JobRunning, 0, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		hv := g.heldView()
		if !hv.Held || hv.Exit != HeldExitNone || hv.JobID != "" {
			t.Fatalf("HeldView = %+v, want held with no way out named", hv)
		}
	})
}

// TestHeldViewQuarantinedPin (R117/R2): HeldSince with a quarantined pin is
// not a hold: Held false, Quarantined true, Since from the report.
func TestHeldViewQuarantinedPin(t *testing.T) {
	g := newPromoteRig(t)
	g.h.set(g.c.id, heldReplica(store.RoleQuarantined))
	hv := g.heldView()
	if hv.Held || !hv.Quarantined || !hv.Since.Equal(heldSince) || hv.Exit != HeldExitNone || hv.JobID != "" {
		t.Fatalf("HeldView = %+v, want not held, quarantined, since %v", hv, heldSince)
	}
}

// TestHeldFieldAbsentBehavesAsToday: a report without HeldSince (an agent
// 0.2.0) is no hold, whatever else it says; neither is a report that is not
// live, nor a server that is no replica.
func TestHeldFieldAbsentBehavesAsToday(t *testing.T) {
	g := newPromoteRig(t)
	stopped := heldReplica("")
	s := *stopped.Snap
	s.HeldSince, s.RolePin = 0, ""
	stopped.Snap = &s
	stopped.Status = monitor.Status{Code: monitor.StatusStoppedOutside}
	g.h.set(g.c.id, stopped)
	if hv := g.heldView(); hv != (HeldView{}) {
		t.Errorf("a report without HeldSince: %+v, want the zero view", hv)
	}
	old := heldReplica("")
	old.ReceivedAt = time.Now().Add(-time.Hour)
	g.h.set(g.c.id, old)
	if hv := g.heldView(); hv != (HeldView{}) {
		t.Errorf("a report not live: %+v, want the zero view", hv)
	}
	if hv, err := g.e.r.HeldView(g.m.id); err != nil || hv != (HeldView{}) {
		t.Errorf("the master: %+v, %v; want the zero view", hv, err)
	}
}

// startSources are the parameters of every mysql.startReplica fa received.
func startSources(t *testing.T, fa *fakeAgent) []proto.StartReplicaParams {
	t.Helper()
	var out []proto.StartReplicaParams
	for _, raw := range fa.allParams("mysql.startReplica") {
		var p proto.StartReplicaParams
		if raw != "" && raw != "null" {
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				t.Fatalf("startReplica params %q: %v", raw, err)
			}
		}
		out = append(out, p)
	}
	return out
}

// wantSource checks that every one of want mysql.startReplica calls fa
// received carries the topology's account for the master at 10.0.0.1:3306
// (what a replica needs to read its master, verifying its certificate when
// verify).
func wantSource(t *testing.T, what string, fa *fakeAgent, want int, verify bool) {
	t.Helper()
	got := startSources(t, fa)
	if len(got) != want {
		t.Fatalf("%s: mysql.startReplica sent %d times (%v), want %d", what, len(got), fa.allParams("mysql.startReplica"), want)
	}
	for i, p := range got {
		s := p.Source
		if s == nil || s.Host != "10.0.0.1" || s.Port != 3306 || s.User != "dbpanel_repl" || s.Password != replPW ||
			s.Verify != verify || (verify && s.SSLCA != fakeCAPath) {
			t.Errorf("%s: mysql.startReplica #%d Source = %+v, want the master's account (verify %v)", what, i+1, s, verify)
		}
	}
}

// TestStartReplicaSendsMasterAccount: the button sends the topology's
// replication account, the master's address as the replica reaches it, and
// the CA when the master has the panel's certificate.
func TestStartReplicaSendsMasterAccount(t *testing.T) {
	for _, verify := range []bool{false, true} {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		if verify {
			if err := e.st.SetServerTLS(store.ServerTLS{ServerID: m.id, CertSerial: "01", NotAfter: time.Now().AddDate(1, 0, 0),
				InstalledAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.r.StartReplica(context.Background(), r.id); err != nil {
			t.Fatalf("StartReplica: %v", err)
		}
		wantSource(t, "the button", r, 1, verify)
	}
}

// TestStartReplicaNoCredentialSendsNone: when the account cannot be
// assembled (its password cannot be opened) the command goes without Source
// and the agent answers P138 on a held server.
func TestStartReplicaNoCredentialSendsNone(t *testing.T) {
	e := newEnv(t)
	m := e.connectedMaster("db-master")
	// A sealed password the panel cannot open.
	topo, err := e.st.CreateTopology(m.id, "dbpanel_repl", []byte("not sealed by this panel"), "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	r := e.followingReplica(topo, "a")
	if _, err := e.r.StartReplica(context.Background(), r.id); err != nil {
		t.Fatalf("StartReplica: %v", err)
	}
	got := startSources(t, r)
	if len(got) != 1 || got[0].Source != nil {
		t.Fatalf("mysql.startReplica params %v, want one without Source", r.allParams("mysql.startReplica"))
	}
	if raw := r.allParams("mysql.startReplica")[0]; raw == "null" || raw == "" {
		t.Errorf("params %q: want an object", raw)
	}
}

// TestStartReplicaReleasedFlashP140: StartReplica reports the agent's
// release of the hold, and only that.
func TestStartReplicaReleasedFlashP140(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	r.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", HoldReleased: true}, nil
	})
	if released, err := e.r.StartReplica(context.Background(), r.id); err != nil || !released {
		t.Fatalf("StartReplica = %v, %v; want released", released, err)
	}
	r.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		return proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}, nil
	})
	if released, err := e.r.StartReplica(context.Background(), r.id); err != nil || released {
		t.Fatalf("StartReplica = %v, %v; want not released", released, err)
	}
	// The agent's refusal of the proof is the error, its words intact.
	r.fail("mysql.startReplica", "server ini memuat transaksi yang tidak ada di master")
	if _, err := e.r.StartReplica(context.Background(), r.id); err == nil ||
		!strings.Contains(e.r.agentErrText(err), "server ini memuat transaksi yang tidak ada di master") {
		t.Fatalf("StartReplica with a refusing agent: %v", err)
	}
}

// TestEveryStartReplicaSenderCarriesSource runs the panel's senders of mysql.startReplica, as
// measured at b4b2fe2: the button, the closing steps of Buat replika and
// Resync ulang (replicaConnect and the repeat in replicaVerify), the two of
// the change-databases job, the two of the certificate job. Each is run
// here against a fake agent that records what it received.
func TestEveryStartReplicaSenderCarriesSource(t *testing.T) {
	ctx := context.Background()

	t.Run("Buat replika: replicaConnect and replicaVerify", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		id, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"},
			ConfirmWipe: true})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantSource(t, "Buat replika", r, 2, false)
	})

	t.Run("Buat replika with the master's certificate", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		if err := e.st.SetServerTLS(store.ServerTLS{ServerID: m.id, CertSerial: "01", NotAfter: time.Now().AddDate(2, 0, 0),
			InstalledAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		r := e.replicaAgent("replica1", "dump")
		id, err := e.r.StartCreateReplica(ctx, CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"},
			ConfirmWipe: true})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantSource(t, "Buat replika with TLS", r, 2, true)
	})

	t.Run("Resync ulang: replicaConnect and replicaVerify", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
		id, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantSource(t, "Resync ulang", r, 2, false)
	})

	t.Run("Tambah database: setFilter", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		id, err := e.r.StartAddDatabases(ctx, r.id, []string{"b"})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		// The filter is set twice (step 0 puts the old one back) and
		// replication is started after each.
		if n := len(startSources(t, r)); n < 1 {
			t.Fatalf("startReplica sent %d times", n)
		}
		wantSource(t, "Tambah database", r, len(startSources(t, r)), false)
	})

	t.Run("Lepas database dengan hapus data: removeDrop", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a", "b")
		r.reply("mysql.dropDatabases", proto.DropDatabasesResult{Dropped: []string{"b"}})
		id, err := e.r.StartRemoveDatabases(ctx, r.id, []string{"b"}, true)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantSource(t, "Lepas database", r, len(startSources(t, r)), false)
		if len(startSources(t, r)) < 2 {
			t.Fatalf("startReplica sent %d times, want the filter's and the drop's", len(startSources(t, r)))
		}
	})

	t.Run("Wajibkan pemeriksaan sertifikat TLS: the redirect's start", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		id, err := e.r.StartTightenTLS(ctx, m.id)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		wantSource(t, "tighten TLS", r, 1, true)
	})

	t.Run("Wajibkan pemeriksaan sertifikat TLS: restartReplica", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		r.fail("mysql.configureReplication", "CHANGE REPLICATION SOURCE gagal")
		id, err := e.r.StartTightenTLS(ctx, m.id)
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		wantSource(t, "restartReplica after a failed redirect", r, 1, true)
	})

	t.Run("the button", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		if _, err := e.r.StartReplica(ctx, r.id); err != nil {
			t.Fatal(err)
		}
		wantSource(t, "the button", r, 1, false)
	})
}

// TestNoStartReplicaWithoutParamsInSource: every call of mysql.startReplica
// in the panel's sources (tests aside) takes its parameters from
// startReplicaParams: none passes nil.
func TestNoStartReplicaWithoutParamsInSource(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	named := regexp.MustCompile(`"mysql\.startReplica"`)
	// The button builds its parameters first (it refuses a held server it
	// has no account for, P239) and passes them as params.
	viaHelper := regexp.MustCompile(`"mysql\.startReplica",\s*((jr\.r\.|r\.)startReplicaParams\(|params,)`)
	paramsFromHelper := regexp.MustCompile(`params := r\.startReplicaParams\(`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all, ok := len(named.FindAll(b, -1)), len(viaHelper.FindAll(b, -1))
		if bytes.Contains(b, []byte(`"mysql.startReplica", params,`)) && !paramsFromHelper.Match(b) {
			t.Errorf("%s passes params to mysql.startReplica that startReplicaParams did not build", f)
		}
		if all != ok {
			t.Errorf("%s names mysql.startReplica %d times, %d of them with startReplicaParams", f, all, ok)
		}
		seen += all
	}
	// The button (controls.go), the jobs' startReplicaOn (held.go) and the
	// redirect's restart through the hub (tls.go).
	if seen != 3 {
		t.Errorf("%d places send mysql.startReplica, want 3; a new sender belongs in TestEveryStartReplicaSenderCarriesSource", seen)
	}
}

// TestJobLogsP140WhenHoldReleased: a job whose mysql.startReplica the agent
// answered with HoldReleased writes P140 to the job log, and a refusal of the
// proof (P136) is the failing step's error.
func TestJobLogsP140WhenHoldReleased(t *testing.T) {
	ctx := context.Background()
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
		released := false
		r.on("mysql.startReplica", func(json.RawMessage) (any, error) {
			rs := proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", HoldReleased: !released}
			released = true
			return rs, nil
		})
		id, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobSucceeded)
		log := e.jobLog(id)
		if n := strings.Count(log, "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi."); n != 1 {
			t.Fatalf("P140 appears %d times in the job log, want once:\n%s", n, log)
		}
	})
	t.Run("a refused proof fails the step", func(t *testing.T) {
		e := newEnv(t)
		_, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
		const p136 = `server ini memuat transaksi yang tidak ada di master 10.0.0.1:3306 (x:1-2); replikasi tidak dijalankan`
		r.fail("mysql.startReplica", p136)
		id, err := e.r.StartResync(ctx, ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if !strings.Contains(j.Error, p136) || !strings.Contains(j.Error, "Pesan dari agent") {
			t.Fatalf("job error %q, want the agent's refusal labelled", j.Error)
		}
	})
}

// TestDetachRefusedByAgentOnHeldShownWhole (R117/R1): Lepas replika with the
// stop option on a server holding a promote record: the agent refuses
// mysql.resetReplica (P183 on a held server); the release stops there, the
// agent's words come back whole under "hapus pengaturan replikasi", the
// replica row stays and mysql.releaseRole is not sent. This locks what
// DetachReplica does today; Task D5 does not change it.
func TestDetachRefusedByAgentOnHeldShownWhole(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo)
	const p183 = `server ini menyimpan catatan promote yang belum selesai (master lama 10.0.0.1:3306, sejak 2026-12-03T09:30:00Z) ` +
		`dan penahanan replikasinya: perintah mysql.resetReplica ditolak. Untuk menyelesaikan promote itu, ikuti petunjuk pada ` +
		`pekerjaan promote tersebut di halaman Pekerjaan ("Ulangi dari tahap ini"). Bila tulisan di server ini memang hendak dibuang ` +
		`dan server ini dimuat ulang dari sumbernya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi ` +
		`pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel`
	r.reply("mysql.stopReplica", nil)
	r.fail("mysql.resetReplica", p183)
	mark := r.mark()
	err := e.r.DetachReplica(context.Background(), r.id, true)
	if err == nil {
		t.Fatal("DetachReplica succeeded although the agent refused mysql.resetReplica")
	}
	shown := ShownError(err, e.r.nameOf)
	if !strings.HasPrefix(err.Error(), "hapus pengaturan replikasi: ") || !strings.Contains(shown, p183) ||
		!strings.Contains(shown, "Pesan dari agent replica1 (bukan dari panel): ") {
		t.Fatalf("shown error %q, want P183 whole, labelled, under 'hapus pengaturan replikasi'", shown)
	}
	wantCmds(t, "replica", r.cmds(mark), []string{"mysql.stopReplica", "mysql.resetReplica"})
	if _, err := e.st.GetReplicaByServer(r.id); err != nil {
		t.Errorf("the replica row is gone: %v", err)
	}
}

// TestDetachWithoutStopSendsNothing: without the stop option nothing is sent
// to the agent of a full replica and the row is deleted, as today (a
// selective one gets the replication account first).
func TestDetachWithoutStopSendsNothing(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo)
	mark := r.mark()
	if err := e.r.DetachReplica(context.Background(), r.id, false); err != nil {
		t.Fatalf("DetachReplica: %v", err)
	}
	wantCmds(t, "replica", r.cmds(mark), nil)
	if _, err := e.st.GetReplicaByServer(r.id); err == nil {
		t.Error("the replica row stays after a detach without the stop option")
	}
}

// TestQuarantinedHeldResyncReachesApproval (check-first e, P188): on a
// replica whose pin is quarantined and that is held, with no sent promote
// job, Resync ulang is not refused by the panel; its first guarded step
// reaches the approval request and the job names the code to approve.
func TestQuarantinedHeldResyncReachesApproval(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master")
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}}, "a")
	e.health.set(r.id, heldReplica(store.RoleQuarantined))
	if hv, err := e.r.HeldView(r.id); err != nil || !hv.Quarantined || hv.JobID != "" {
		t.Fatalf("HeldView = %+v, %v; want quarantined with no promote job", hv, err)
	}
	r.failCode("mysql.preflight", "butuh persetujuan")
	r.reply("mysql.rebuildApproval", notApproved("222222"))

	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a"}})
	if err != nil {
		t.Fatalf("StartResync on a quarantined held replica: %v", err)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if !strings.Contains(j.Error, "sudo dbpanel agent approve 222222, lalu klik Ulangi.") {
		t.Fatalf("job error = %q, want the approval request with its code", j.Error)
	}
}

// TestDetachOfflineReplicaWhileMasterDown (U14, design D6 step 1): the master
// reads down and its agent is away; another replica's agent is disconnected.
// Lepas replika without the stop option on that other replica succeeds,
// sends nothing to its agent, and leaves the held server the only replica
// row of the topology.
func TestDetachOfflineReplicaWhileMasterDown(t *testing.T) {
	g := newPromoteRig(t)
	if err := g.e.st.RemoveReplica(g.c.id); err != nil {
		t.Fatal(err)
	}
	g.m.detach()
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: masterGTID}})
	g.h.set(g.b.id, heldReplica(""))
	g.offline(g.d)
	markD, markB, markM := g.d.mark(), g.b.mark(), g.m.mark()

	if err := g.e.r.DetachReplica(context.Background(), g.d.id, false); err != nil {
		t.Fatalf("DetachReplica of the offline replica while the master is down: %v", err)
	}
	wantCmds(t, "offline replica", g.d.cmds(markD), nil)
	wantCmds(t, "held replica", g.b.cmds(markB), nil)
	wantCmds(t, "master", g.m.cmds(markM), nil)
	reps, err := g.e.st.ListReplicas(g.topo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 || reps[0].ServerID != g.b.id {
		t.Fatalf("replica rows after the detach = %+v, want only the held server", reps)
	}
}
