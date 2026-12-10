package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// wantP330 is the refusal of an emergency promote over a master made
// outside the panel; the name three times.
const wantP330 = `Server %s terdaftar di panel tetapi bukan master atau replika topologi mana pun, melaporkan dirinya master (pin master) dan bisa ditulis, dan memuat transaksi dari master topologi ini, jadi mungkin sudah dijadikan master di luar panel; promote darurat ditolak agar tidak ada dua master yang bisa ditulis. Bila %s memang master baru yang dipakai aplikasi: jangan promote; memindahkan replika ke server itu dilakukan administrator MySQL, panel tidak punya langkah untuk itu. Bila %s bukan master baru dan tidak seharusnya terdaftar: tekan Hapus server di halaman server itu (kata sandi dan nama server diminta); server itu keluar dari panel, panel meminta agent-nya melepas pin perannya, dan MySQL-nya tidak diubah. Bila Anda root di server itu, ada jalan lain: sudo dbpanel agent set-role unassigned, yang hanya melepas pin. Kedua jalan itu tidak mengunci MySQL, jadi server itu tetap bisa ditulis, dan server tanpa pin boleh disiapkan ulang oleh panel (sesudah Hapus server: bila didaftarkan lagi), termasuk membuang semua datanya; jangan pakai keduanya di master yang dipakai aplikasi. Sesudah Hapus server, buka halaman ini lagi; sesudah perintah itu, tunggu laporan berikutnya dari agent-nya, lalu buka halaman ini lagi.`

func masterPinView(pin string) monitor.View {
	return monitor.View{Role: store.RoleUnassigned, Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, GTIDExecuted: masterUUID + ":1-100"}}
}

// tiedRig is the emergency rig whose offline master keeps its last report
// (the Monitor keeps the last report of an offline agent), so its server
// uuid is known to the panel.
func tiedRig(t *testing.T) *promoteRig {
	g := emergencyRigFrom(newPromoteRig(t))
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}, ReceivedAt: time.Now().Add(-time.Hour),
		Snap: &proto.HealthSnapshot{MySQLOK: true, ServerUUID: masterUUID, GTIDExecuted: masterGTID}})
	return g
}

func emergencyStart(g *promoteRig) (string, error) {
	return g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromoteEmergency, OldMasterDeadAck: true, AcceptUnreachable: []int64{g.b.id, g.d.id}})
}

func TestEmergencyRefusedByRootMadeMaster(t *testing.T) {
	g := tiedRig(t)
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	_, err := emergencyStart(g)
	if want := strings.ReplaceAll(wantP330, "%s", "luar"); err == nil || err.Error() != want {
		t.Fatalf("StartPromote = %v, want %q", err, want)
	}
	var we *PromoteWritableError
	if !errors.As(err, &we) || we.Code != "outside" {
		t.Fatalf("err = %#v, want outside", err)
	}
	noPromotionStarted(t, g)
}

func TestEmergencyNotRefusedByOtherTopologyMaster(t *testing.T) {
	g := tiedRig(t)
	om, _ := g.e.readyMaster("other-master")
	g.h.set(om.id, masterPinView("master"))
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("another topology's master blocked the promote: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

func TestEmergencyNotRefusedByStaleOrOfflineOutsideMaster(t *testing.T) {
	for _, name := range []string{"stale", "offline", "no pin", "read-only"} {
		t.Run(name, func(t *testing.T) {
			g := tiedRig(t)
			out := g.e.agent("luar", "10.0.0.9")
			v := masterPinView("master")
			switch name {
			case "stale":
				v.ReceivedAt = time.Now().Add(-time.Hour)
			case "offline":
				out.detach()
			case "no pin":
				v.Snap.RolePin = ""
			case "read-only":
				v.Snap.ReadOnly, v.Snap.SuperReadOnly = true, true
			}
			g.h.set(out.id, v)
			id, err := emergencyStart(g)
			if err != nil {
				t.Fatalf("%s outside master blocked the promote: %v", name, err)
			}
			g.e.waitJob(id, store.JobSucceeded)
		})
	}
}

// TestEmergencyOutsideMasterExitClears: the exit the text names (set-role
// unassigned on that server; its next report carries the new pin) lets the
// same emergency promote start.
func TestEmergencyOutsideMasterExitClears(t *testing.T) {
	g := tiedRig(t)
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	if _, err := emergencyStart(g); err == nil {
		t.Fatal("promote not refused")
	}
	g.h.set(out.id, masterPinView("unassigned"))
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("after the exit: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// N4: an outside master that holds no transaction of this master is not
// tied to this topology and does not block it.
func TestEmergencyNotRefusedByUnrelatedOutsideMaster(t *testing.T) {
	g := tiedRig(t)
	out := g.e.agent("luar", "10.0.0.9")
	v := masterPinView("master")
	v.Snap.GTIDExecuted = otherUUID + ":1-5"
	g.h.set(out.id, v)
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("an unrelated outside master blocked the promote: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// A tied outside master blocks its own topology and no other: the check
// for a topology with another master uuid does not name it.
func TestOutsideMasterTiedToOneTopologyOnly(t *testing.T) {
	g := tiedRig(t)
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	if got, err := g.e.r.outsideMasters(masterUUID); err != nil || len(got) != 1 || got[0] != "luar" {
		t.Fatalf("outsideMasters(T) = %v, %v; want [luar]", got, err)
	}
	if got, err := g.e.r.outsideMasters(otherUUID); err != nil || len(got) != 0 {
		t.Fatalf("outsideMasters(U) = %v, %v; want none", got, err)
	}
	if got, err := g.e.r.outsideMasters(""); err != nil || len(got) != 0 {
		t.Fatalf("outsideMasters(no uuid known) = %v, %v; want none", got, err)
	}
}

// A server stored as quarantined and the old master of a topology are not
// counted, whatever their report says.
func TestOutsideMasterQuarantinedAndOldMasterNotCounted(t *testing.T) {
	g := tiedRig(t)
	q := g.e.agent("karantina", "10.0.0.8")
	g.h.set(q.id, masterPinView("master"))
	if err := g.e.st.SetServerRole(q.id, store.RoleQuarantined); err != nil {
		t.Fatal(err)
	}
	um, utopo := g.e.readyMaster("u-master")
	nm := g.e.agent("u-new", "10.0.0.7")
	if err := g.e.st.SwapMaster(utopo.ID, um.id, nm.id, "10.0.0.7", 3306, "job:x", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := g.e.st.SetServerRole(um.id, store.RoleUnassigned); err != nil { // only the old-master link excludes it
		t.Fatal(err)
	}
	g.h.set(um.id, masterPinView("master"))
	if got, err := g.e.r.outsideMasters(masterUUID); err != nil || len(got) != 0 {
		t.Fatalf("outsideMasters = %v, %v; want none", got, err)
	}
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("a quarantined server or an old master blocked the promote: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// The panel exit P330 names: Hapus server (DeleteServer) takes the server
// out, and the same emergency promote then starts.
func TestEmergencyOutsideMasterDeleteServerClears(t *testing.T) {
	g := tiedRig(t)
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	if _, err := emergencyStart(g); err == nil {
		t.Fatal("promote not refused")
	}
	out.reply("mysql.releaseRole", nil)
	if err := g.e.r.DeleteServer(context.Background(), out.id); err != nil {
		t.Fatalf("Hapus server on the outside master: %v", err)
	}
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("after Hapus server: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// noUUIDRig is the emergency rig whose master's last report came while its
// MySQL did not answer (no server uuid in it), and whose replicas' reports
// name no retrieved transaction; lastUUID is the uuid the Monitor kept from
// an earlier report ("" none).
func noUUIDRig(t *testing.T, lastUUID string) *promoteRig {
	g := emergencyRigFrom(newPromoteRig(t))
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}, ReceivedAt: time.Now().Add(-time.Hour),
		Snap: &proto.HealthSnapshot{MySQLOK: false}, LastServerUUID: lastUUID})
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		g.h.set(fa.id, replicaView(masterGTID, ""))
	}
	return g
}

// N8: the master's last report has no uuid (MySQL down, agent still
// reporting); the uuid the panel kept from an earlier report ties the
// root-made master to this topology.
func TestEmergencyRefusedByRootMadeMasterWhenLastReportHasNoUUID(t *testing.T) {
	g := noUUIDRig(t, masterUUID)
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	_, err := emergencyStart(g)
	if want := strings.ReplaceAll(wantP330, "%s", "luar"); err == nil || err.Error() != want {
		t.Fatalf("StartPromote = %v, want %q", err, want)
	}
	noPromotionStarted(t, g)
}

// N8: the master never reported a uuid; a registered replica's report
// names it (its retrieved GTID set), and that ties the root-made master.
func TestEmergencyRefusedByRootMadeMasterTiedThroughReplica(t *testing.T) {
	g := noUUIDRig(t, "")
	g.h.set(g.b.id, replicaView(masterGTID, masterGTID))
	out := g.e.agent("luar", "10.0.0.9")
	g.h.set(out.id, masterPinView("master"))
	_, err := emergencyStart(g)
	if want := strings.ReplaceAll(wantP330, "%s", "luar"); err == nil || err.Error() != want {
		t.Fatalf("StartPromote = %v, want %q", err, want)
	}
	noPromotionStarted(t, g)
}

// N8: with the uuid known through either way, an outside master holding
// no transaction of it still does not block.
func TestEmergencyNotRefusedByUnrelatedOutsideMasterWithKeptOrReplicaUUID(t *testing.T) {
	for _, name := range []string{"kept", "replica"} {
		t.Run(name, func(t *testing.T) {
			g := noUUIDRig(t, masterUUID)
			if name == "replica" {
				g = noUUIDRig(t, "")
				g.h.set(g.b.id, replicaView(masterGTID, masterGTID))
			}
			out := g.e.agent("luar", "10.0.0.9")
			v := masterPinView("master")
			v.Snap.GTIDExecuted = otherUUID + ":1-5"
			g.h.set(out.id, v)
			id, err := emergencyStart(g)
			if err != nil {
				t.Fatalf("an unrelated outside master blocked the promote: %v", err)
			}
			g.e.waitJob(id, store.JobSucceeded)
		})
	}
}

// N8: an agent-supplied uuid is untrusted text: a malformed one, from the
// master's report or a replica's, ties nothing.
func TestOutsideMasterMalformedUUIDTiesNothing(t *testing.T) {
	const bad = "zz"
	g := noUUIDRig(t, "")
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}, ReceivedAt: time.Now().Add(-time.Hour),
		Snap: &proto.HealthSnapshot{MySQLOK: true, ServerUUID: bad}})
	g.h.set(g.b.id, replicaView(masterGTID, bad+":1-5"))
	out := g.e.agent("luar", "10.0.0.9")
	v := masterPinView("master")
	v.Snap.GTIDExecuted = bad + ":1-5"
	g.h.set(out.id, v)
	if got := g.e.r.topologyMasterUUIDs(g.m.id); len(got) != 0 {
		t.Fatalf("uuids = %v, want none", got)
	}
	id, err := emergencyStart(g)
	if err != nil {
		t.Fatalf("a malformed uuid tied the outside master: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}
