package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task D5, fix round 1 (review I1 to I4, M1): the panel words a hold by the
// row's state and the buttons the page offers, says so on the server page
// when a held server has no row, and refuses a Start replika it cannot
// give the agent an account for.

// P239 (the brief's wording).
const wantP239 = `Panel tidak bisa menyiapkan akun master yang dipakai agent untuk membandingkan server ini dengan master, ` +
	`jadi "Start replika" tidak dikirim dan server ini tetap ditahan. Pastikan agent master dan agent server ini ` +
	`tersambung, lalu tekan lagi. Bila server master belum punya sertifikat MySQL dari panel, jalankan dulu Pasang ` +
	`sertifikat MySQL di halaman server master. Bila tetap ditolak, "Resync ulang" juga tidak akan berjalan; penyebabnya tercatat ` +
	`di log layanan panel dan perlu ditangani administrator panel.`

// P240 (new, not in the brief's table): the planned-promote reason of a held
// candidate whose way out is not "Start replika".
const wantP240 = `Ditahan sesudah promote batal: jalan keluarnya ada di halaman replikanya`

// TestHeldViewCarriesRowState (I1): the view carries the row's state, so
// the page can word the way out by it.
func TestHeldViewCarriesRowState(t *testing.T) {
	for _, state := range []string{store.ReplicaReady, store.ReplicaAttention, store.ReplicaFailed, store.ReplicaNeedsRebuild,
		store.ReplicaNeedsRepoint} {
		g := heldRig(t)
		if err := g.e.st.SetReplicaState(g.c.id, state, ""); err != nil {
			t.Fatal(err)
		}
		if hv := g.heldView(); hv.RowState != state {
			t.Errorf("state %q: HeldView.RowState = %q", state, hv.RowState)
		}
	}
}

// TestHeldWithoutRowConditions (I3): a held server with no replica row is
// read from the live report alone, with the pin replica or unassigned; not
// with a quarantined pin, not on a server that has a row, not without a live
// report.
func TestHeldWithoutRowConditions(t *testing.T) {
	cases := []struct {
		name  string
		pin   string
		row   bool
		stale bool
		want  bool
	}{
		{"pin replica, no row", "replica", false, false, true},
		{"pin unassigned, no row", "unassigned", false, false, true},
		{"pin quarantined", store.RoleQuarantined, false, false, false},
		{"a replica row exists", "replica", true, false, false},
		{"report not live", "replica", false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			id := g.c.id
			if !c.row {
				if err := g.e.st.RemoveReplica(id); err != nil {
					t.Fatal(err)
				}
			}
			v := heldReplica(c.pin)
			if c.stale {
				v.ReceivedAt = time.Now().Add(-time.Hour)
			}
			g.h.set(id, v)
			since, held := g.e.r.HeldWithoutRow(id)
			if held != c.want || (held && !since.Equal(heldSince)) {
				t.Fatalf("HeldWithoutRow = %v, %v; want held %v since %v", since, held, c.want, heldSince)
			}
		})
	}
	t.Run("a report without HeldSince", func(t *testing.T) {
		g := newPromoteRig(t)
		if err := g.e.st.RemoveReplica(g.c.id); err != nil {
			t.Fatal(err)
		}
		v := heldReplica("replica")
		s := *v.Snap
		s.HeldSince = 0
		v.Snap = &s
		g.h.set(g.c.id, v)
		if _, held := g.e.r.HeldWithoutRow(g.c.id); held {
			t.Error("held without a HeldSince in the report")
		}
	})
}

// heldAccountless is a held replica whose master account the panel cannot
// open (a password it did not seal), its report holding the hold.
func heldAccountless(t *testing.T, held bool) (*env, *fakeAgent, *bytes.Buffer) {
	t.Helper()
	e := newEnv(t)
	logs := &bytes.Buffer{}
	e.r.log = slog.New(slog.NewTextHandler(logs, nil))
	m := e.connectedMaster("db-master")
	topo, err := e.st.CreateTopology(m.id, "dbpanel_repl", []byte("not sealed by this panel"), "10.0.0.1", 3306)
	if err != nil {
		t.Fatal(err)
	}
	r := e.followingReplica(topo, "a")
	if held {
		e.health.set(r.id, heldReplica(""))
	}
	return e, r, logs
}

// TestStartReplicaHeldWithoutAccountRefusedByPanelP239 (I2): on a server the
// live report holds, with no account to send, the panel does not send
// mysql.startReplica: it answers P239, the cause only in its log.
func TestStartReplicaHeldWithoutAccountRefusedByPanelP239(t *testing.T) {
	e, r, logs := heldAccountless(t, true)
	released, err := e.r.StartReplica(context.Background(), r.id)
	if released || err == nil || !errors.Is(err, ErrHeldNoAccount) || err.Error() != wantP239 {
		t.Fatalf("StartReplica = %v, %v; want P239 verbatim", released, err)
	}
	if n := r.count("mysql.startReplica"); n != 0 {
		t.Errorf("mysql.startReplica sent %d times, want 0", n)
	}
	if !strings.Contains(logs.String(), "start replica without the master's account") {
		t.Errorf("the cause is not in the panel's log:\n%s", logs)
	}
	if strings.Contains(err.Error(), "sealed") || strings.Contains(err.Error(), "cipher") {
		t.Errorf("the text carries the cause: %q", err)
	}
}

// TestStartReplicaNotHeldWithoutAccountSendsAsToday: the same server whose
// report carries no hold gets the command, without Source, as today.
func TestStartReplicaNotHeldWithoutAccountSendsAsToday(t *testing.T) {
	e, r, _ := heldAccountless(t, false)
	if _, err := e.r.StartReplica(context.Background(), r.id); err != nil {
		t.Fatalf("StartReplica: %v", err)
	}
	got := startSources(t, r)
	if len(got) != 1 || got[0].Source != nil {
		t.Fatalf("mysql.startReplica params %v, want one without Source", r.allParams("mysql.startReplica"))
	}
}

// TestPlannedCandidateHeldNamesOnlyAWorkingExit (M1): P135 names "Start
// replika", which is the way out only for the exit Start; a held candidate
// whose exit is another one is refused with P240, which names no button.
func TestPlannedCandidateHeldNamesOnlyAWorkingExit(t *testing.T) {
	const p135 = `Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu`
	reasonOf := func(g *promoteRig) string {
		t.Helper()
		v, err := g.e.r.PromoteView(context.Background(), g.m.id)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range v.Candidates {
			if c.ServerID == g.c.id {
				if c.Eligible {
					t.Fatal("held candidate eligible")
				}
				return c.Reason
			}
		}
		t.Fatal("rep c is not a candidate")
		return ""
	}
	cases := []struct {
		name  string
		setup func(g *promoteRig)
		want  string
	}{
		{"start", func(g *promoteRig) {}, p135},
		{"no channel", func(g *promoteRig) {
			v := heldReplica("")
			s := *v.Snap
			s.Replica = nil
			v.Snap = &s
			g.h.set(g.c.id, v)
		}, wantP240},
		{"a standing lock record", func(g *promoteRig) { g.plantStanding(time.Now().Add(-10 * time.Minute)) }, wantP240},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := heldRig(t)
			c.setup(g)
			if got := reasonOf(g); got != c.want {
				t.Errorf("reason = %q, want %q", got, c.want)
			}
		})
	}
	if strings.Contains(wantP240, "Start replika") {
		t.Error("P240 names Start replika")
	}
	_ = monitor.StatusHeld
	_ = proto.PromotePlanned
}

// TestHeldViewCarriesMasterAddr (R146): the view carries the topology's
// master address as the agent must be given it, for P241's set-source; ""
// when the topology holds none.
func TestHeldViewCarriesMasterAddr(t *testing.T) {
	g := heldRig(t)
	if err := g.e.st.SetTopologySource(g.topo.ID, "10.9.9.9", 3307, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if hv := g.heldView(); hv.MasterAddr != "10.9.9.9:3307" {
		t.Errorf("MasterAddr = %q, want 10.9.9.9:3307", hv.MasterAddr)
	}
	if err := g.e.st.SetTopologySource(g.topo.ID, "2001:db8::9", 3306, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if hv := g.heldView(); hv.MasterAddr != "[2001:db8::9]:3306" {
		t.Errorf("MasterAddr = %q, want [2001:db8::9]:3306", hv.MasterAddr)
	}
}

// TestHeldViewMasterAddrShape (Task D6 carried item 2): the address P241 has
// root type as a command passes the shape check the panel applies to a
// master's replication address (ValidHost, port 1-65535); anything else leaves
// MasterAddr empty and sets MasterAddrBad. The topology's own, well formed,
// address still comes through.
func TestHeldViewMasterAddrShape(t *testing.T) {
	for _, host := range []string{"evil host", "a;b", "$(reboot)", "`reboot`", "a\nb", "a b;c$(x)`y`\nz", "10.0.0.1:99", "[::1]", ""} {
		t.Run(fmt.Sprintf("%q", host), func(t *testing.T) {
			g := heldRig(t)
			if err := g.e.st.SetTopologySource(g.topo.ID, host, 3306, "test", time.Now()); err != nil {
				t.Fatal(err)
			}
			hv := g.heldView()
			if hv.MasterAddr != "" {
				t.Errorf("MasterAddr = %q for host %q, want none", hv.MasterAddr, host)
			}
			if want := host != ""; hv.MasterAddrBad != want {
				t.Errorf("MasterAddrBad = %v for host %q, want %v", hv.MasterAddrBad, host, want)
			}
		})
	}
	g := heldRig(t)
	if err := g.e.st.SetTopologySource(g.topo.ID, "db-baru.example.com", 70000, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if hv := g.heldView(); hv.MasterAddr != "" || !hv.MasterAddrBad {
		t.Errorf("port 70000: MasterAddr %q, MasterAddrBad %v; want none, true", hv.MasterAddr, hv.MasterAddrBad)
	}
	if err := g.e.st.SetTopologySource(g.topo.ID, "db-baru.example.com", 3306, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if hv := g.heldView(); hv.MasterAddr != "db-baru.example.com:3306" || hv.MasterAddrBad {
		t.Errorf("a host name: MasterAddr %q, MasterAddrBad %v", hv.MasterAddr, hv.MasterAddrBad)
	}
}
