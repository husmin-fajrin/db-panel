package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// mysqlDownRig is the rig whose master's agent is online and whose MySQL
// is down (an emergency): the binary log read still answers, the last
// report carries no server uuid; snapUUID / lastUUID are what the report
// and the Monitor's kept uuid say. cand holds 3 transactions of its own
// that the master never had.
func mysqlDownRig(t *testing.T, snapUUID, lastUUID string) *promoteRig {
	g := newPromoteRig(t)
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: false, ServerUUID: snapUUID}, LastServerUUID: lastUUID})
	own := masterGTID + "," + otherUUID + ":1-3"
	g.h.set(g.c.id, replicaView(own, masterGTID))
	return g
}

func emergencyStartOf(g *promoteRig, cand int64) (string, error) {
	return g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: cand,
		Mode: proto.PromoteEmergency, OldMasterDeadAck: true})
}

// N11: with the master's agent online and its MySQL down, a candidate
// holding transactions the master lacks is refused as it is when the
// report carries the uuid: from the report, or from the uuid the Monitor
// kept from an earlier report.
func TestEmergencyErrantRefusedWithKeptUUID(t *testing.T) {
	for _, tc := range []struct{ name, snap, last string }{
		{"report", masterUUID, masterUUID},
		{"kept", "", masterUUID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := mysqlDownRig(t, tc.snap, tc.last)
			c := g.candidateView(g.c.id)
			if c.OwnCount != 3 || c.OwnUnknown || c.Reason != "Mempunyai transaksi di luar master" {
				t.Fatalf("candidate: own %d unknown %v reason %q; want 3, false, refused", c.OwnCount, c.OwnUnknown, c.Reason)
			}
			_, err := emergencyStartOf(g, g.c.id)
			if want := "cand tidak bisa dipromosikan: Mempunyai transaksi di luar master"; err == nil || err.Error() != want {
				t.Fatalf("StartPromote = %v, want %q", err, want)
			}
			noPromotionStarted(t, g)
		})
	}
}

// N11: no uuid of the master is known at all (also none a replica could
// name: a retrieved set is not used for this count); the count is unknown,
// not 0, and the promote is not refused for it.
func TestEmergencyErrantUnknownWithoutUUIDNotRefused(t *testing.T) {
	g := mysqlDownRig(t, "", "")
	c := g.candidateView(g.c.id)
	if !c.OwnUnknown || c.OwnCount != 0 || !c.Eligible {
		t.Fatalf("candidate: own %d unknown %v eligible %v reason %q; want unknown and eligible", c.OwnCount, c.OwnUnknown, c.Eligible, c.Reason)
	}
	id, err := emergencyStartOf(g, g.c.id)
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

// N11: a planned promote counts against the master's live set as before
// (no uuid is skipped): a candidate with its own transactions is refused,
// and the count is never unknown.
func TestPlannedErrantUnchanged(t *testing.T) {
	g := newPromoteRig(t)
	g.h.set(g.c.id, replicaView(masterGTID+","+otherUUID+":1-3", masterGTID))
	c := g.candidateView(g.c.id)
	if c.OwnCount != 3 || c.OwnUnknown || c.Reason != "Mempunyai transaksi di luar master" {
		t.Fatalf("planned candidate: own %d unknown %v reason %q", c.OwnCount, c.OwnUnknown, c.Reason)
	}
}
