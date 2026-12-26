package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	wantTightenGone = `Pekerjaan jenis ini sudah tidak ada di panel ini, jadi tidak bisa diulang. Bila halaman master ` +
		`menandai sebuah replika "Sambungan replikasi belum diverifikasi", buka halaman replika itu.`
	wantG4Offered = "Buka halaman replika %s dan tekan Perbaiki sambungan replikasi."
	wantG4Busy    = "Pekerjaan di %s belum selesai. Buka halaman Pekerjaan, selesaikan atau tunggu pekerjaan itu, lalu muat " +
		"ulang halaman ini."
	wantG4Held = "Replikasi di %s sedang ditahan. Buka halaman replika itu dan ikuti langkah yang tertulis di sana, lalu " +
		"muat ulang halaman ini."
	wantG4Source      = "Replikasi di %s tidak mengikuti master ini. Buka halaman replika itu dan jalankan Resync ulang."
	wantG4Quarantined = "Server %s tercatat sebagai master lama (karantina). Buka halaman server itu dan ikuti " +
		"langkah pada kotak \"Master lama\" di sana. Setelah itu baris ini menunjukkan langkah berikutnya bila masih ada."
	wantG4Pinned = "Server %s dipin karantina di servernya, sedangkan panel mencatatnya sebagai replika. Untuk " +
		"membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu. Sesudahnya muat ulang halaman " +
		"ini; baris ini menunjukkan langkah berikutnya bila masih ada."
)

// TestOldTightenJobStillShown: a tighten_tls job of an older panel, its
// stored params and step titles as that panel wrote them. One cut off by the
// restart is failed with the restart text, offers no Ulangi, and leaves no
// replica marked paused: replication is started again when the agent is
// online.
func TestOldTightenJobStillShown(t *testing.T) {
	for _, online := range []bool{true, false} {
		t.Run(fmt.Sprintf("online %v", online), func(t *testing.T) {
			e := newEnv(t)
			m, topo := e.readyMaster("db-master")
			r := e.followingReplica(topo, "a")
			r.reply("mysql.startReplica", nil)
			if !online {
				r.detach()
			}
			const id = "dddddddddddddddddddddddddddddddd"
			if err := e.st.CreateJob(store.Job{ID: id, Kind: "tighten_tls", ServerID: m.id, TopologyID: topo.ID,
				ParamsJSON: fmt.Sprintf(`{"tighten_replicas":[%d],"tighten_paused":%d}`, r.id, r.id)},
				[]string{"Pasang sertifikat di master", "Pasang sertifikat di replica1",
					"Arahkan ulang replica1 dengan verifikasi"}); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpdateJob(id, store.JobRunning, 2, "", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetReplicaPaused(r.id, true); err != nil {
				t.Fatal(err)
			}
			mark := r.mark()
			e.r.Resume(context.Background())
			j, _ := e.waitJob(id, store.JobFailed)
			if j.Error != resumeError {
				t.Fatalf("job error = %q", j.Error)
			}
			if e.replica(r.id).Paused {
				t.Fatal("replica still marked paused after the restart")
			}
			want := []string(nil)
			if online {
				want = []string{"mysql.tlsTrust", "mysql.startReplica"}
			}
			wantCmds(t, "replica", r.cmds(mark), want)
			if got := e.r.RetryRefused(id); got != wantTightenGone {
				t.Fatalf("RetryRefused = %q", got)
			}
			if err := e.r.Retry(id, JobAck{}); err == nil || err.Error() != wantTightenGone {
				t.Fatalf("Retry = %v", err)
			}
			if j, _, err := e.st.GetJob(id); err != nil || j.Status != store.JobFailed {
				t.Fatalf("job after Retry = %+v, %v", j, err)
			}
		})
	}
}

// TestGateTLSNamesAnExitThatExists: the fix of a replica that does not verify
// the master's certificate follows what RepairOffer answers for it, over
// every case of the offer's table.
func TestGateTLSNamesAnExitThatExists(t *testing.T) {
	unverified := func(g *repairRig) {
		t.Helper()
		reps, err := g.e.st.ListReplicas(g.topo.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, rep := range reps {
			if err := g.e.st.SetReplicaTLSVerified(rep.ServerID, rep.ServerID != g.b.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	tlsRow := func(g *repairRig) GateRow {
		t.Helper()
		res, err := g.e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: g.m.id, TargetID: g.b.id})
		if err != nil {
			t.Fatal(err)
		}
		return gateRow(t, res, "tls")
	}
	newRig := func(t *testing.T) *repairRig {
		g := newRepairRig(t)
		g.e.giveCert(g.m.id)
		return g
	}
	seen := map[RepairState]bool{}
	for _, c := range offerCases() {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			unverified(g)
			c.setup(g)
			rep := g.e.replica(g.b.id)
			if !ReplicaUnverified(rep) {
				// The record says verified again, or the row is not counted.
				if rep.TLSVerified {
					unverified(g)
				} else {
					wantRow(t, tlsRow(g), GateGreen, "", "")
					return
				}
			}
			o := g.offer()
			seen[o.State] = true
			var want string
			switch o.State {
			case RepairOffered:
				want = fmt.Sprintf(wantG4Offered, g.b.name)
			case RepairBusy:
				want = fmt.Sprintf(wantG4Busy, g.b.name)
			case RepairHeld:
				want = fmt.Sprintf(wantG4Held, g.b.name)
			case RepairOtherSource:
				want = fmt.Sprintf(wantG4Source, g.b.name)
			case RepairOtherState:
				// Only a quarantined server: here the panel's own role.
				if c.name != "quarantined" {
					t.Fatalf("RepairOtherState for a counted replica: %s", c.name)
				}
				want = fmt.Sprintf(wantG4Quarantined, g.b.name)
			default:
				t.Fatalf("state %d for a replica that does not verify", o.State)
			}
			wantRow(t, tlsRow(g), GateRed, "Replika "+g.b.name+" belum memeriksa sertifikat master.", want)
		})
	}
	for _, s := range []RepairState{RepairOffered, RepairBusy, RepairHeld, RepairOtherSource, RepairOtherState} {
		if !seen[s] {
			t.Errorf("no case reached state %d", s)
		}
	}

	// The agent is pinned quarantined while the panel holds a replica: the
	// server page says nothing about that, so the command is named.
	t.Run("pinned quarantined", func(t *testing.T) {
		g := newRig(t)
		unverified(g)
		v := replicaView(masterGTID, masterGTID)
		v.Snap.RolePin = store.RoleQuarantined
		g.h.set(g.b.id, v)
		if o := g.offer(); o.State != RepairOtherState {
			t.Fatalf("offer state = %d", o.State)
		}
		wantRow(t, tlsRow(g), GateRed, "Replika "+g.b.name+" belum memeriksa sertifikat master.",
			fmt.Sprintf(wantG4Pinned, g.b.name))
	})

	// The unfinished job is on the master: that server is named.
	t.Run("job on the master", func(t *testing.T) {
		g := newRig(t)
		unverified(g)
		if err := g.e.st.CreateJob(store.Job{ID: "prep", Kind: KindPrepareMaster, ServerID: g.m.id,
			TopologyID: g.topo.ID, ParamsJSON: "{}", CreatedAt: time.Now()}, []string{"x"}); err != nil {
			t.Fatal(err)
		}
		if got := tlsRow(g).Fix; got != fmt.Sprintf(wantG4Busy, g.m.name) {
			t.Fatalf("fix = %q", got)
		}
	})

	t.Run("two replicas", func(t *testing.T) {
		g := newRig(t)
		unverified(g)
		g.report(goodLink())
		reps, err := g.e.st.ListReplicas(g.topo.ID)
		if err != nil {
			t.Fatal(err)
		}
		other := slices.IndexFunc(reps, func(r store.Replica) bool { return r.ServerID != g.b.id })
		if other < 0 {
			t.Fatal("the rig has one replica")
		}
		id := reps[other].ServerID
		if err := g.e.st.SetReplicaTLSVerified(id, false); err != nil {
			t.Fatal(err)
		}
		v := replicaView(masterGTID, masterGTID)
		v.Snap.Replica = &proto.ReplicaStatus{SourceHost: "10.0.0.77", SourcePort: 3306}
		g.h.set(id, v)
		var want []string
		for _, rep := range reps {
			switch rep.ServerID {
			case g.b.id:
				want = append(want, fmt.Sprintf(wantG4Offered, g.b.name))
			case id:
				want = append(want, fmt.Sprintf(wantG4Source, g.e.r.nameOf(id)))
			}
		}
		if got := tlsRow(g).Fix; got != strings.Join(want, " ") {
			t.Fatalf("fix = %q, want %q", got, strings.Join(want, " "))
		}
	})

	// Without the master's certificate every repair fails: only that is
	// named.
	t.Run("master without certificate", func(t *testing.T) {
		g := newGateRig(t)
		if err := g.e.st.SetReplicaTLSVerified(g.rep.id, false); err != nil {
			t.Fatal(err)
		}
		m, _ := g.e.masterWithoutCert("db-lain")
		topo, err := g.e.st.GetTopologyByMaster(m.id)
		if err != nil {
			t.Fatal(err)
		}
		other := g.e.agent("db-lain-replika", "10.0.0.9")
		if _, err := g.e.st.AddReplica(topo.ID, other.id, nil); err != nil {
			t.Fatal(err)
		}
		if err := g.e.st.SetReplicaState(other.id, store.ReplicaReady, ""); err != nil {
			t.Fatal(err)
		}
		res, err := g.e.r.Gate(GateInput{Action: GatePromotePlanned, MasterID: m.id, TargetID: other.id})
		if err != nil {
			t.Fatal(err)
		}
		row := gateRow(t, res, "tls")
		if row.Fix != "Pasang sertifikat MySQL di halaman server master, lalu muat ulang halaman ini." {
			t.Fatalf("row = %+v", row)
		}
	})
}
