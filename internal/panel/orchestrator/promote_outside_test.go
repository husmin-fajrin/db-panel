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
const wantP330 = `Server %s melaporkan dirinya master (pin master) dan bisa ditulis, padahal ia bukan master atau replika topologi mana pun di panel, jadi mungkin sudah dijadikan master di luar panel; promote darurat ditolak agar tidak ada dua master yang bisa ditulis. Bila %s memang master baru yang dipakai aplikasi: jangan promote; memindahkan replika ke server itu dilakukan administrator MySQL, panel tidak punya langkah untuk itu. Bila %s bukan master baru: jalankan di server itu sudo dbpanel agent set-role unassigned, tunggu laporan berikutnya dari agent-nya, lalu buka halaman ini lagi.`

func masterPinView(pin string) monitor.View {
	return monitor.View{Role: store.RoleUnassigned, Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, GTIDExecuted: masterGTID}}
}

func emergencyStart(g *promoteRig) (string, error) {
	return g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		Mode: proto.PromoteEmergency, OldMasterDeadAck: true, AcceptUnreachable: []int64{g.b.id, g.d.id}})
}

func TestEmergencyRefusedByRootMadeMaster(t *testing.T) {
	g := emergencyRigFrom(newPromoteRig(t))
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
	g := emergencyRigFrom(newPromoteRig(t))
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
			g := emergencyRigFrom(newPromoteRig(t))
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
	g := emergencyRigFrom(newPromoteRig(t))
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
