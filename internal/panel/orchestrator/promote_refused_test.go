package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func refusedRig(t *testing.T) *promoteRig {
	g := newPromoteRig(t)
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusRefused}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLRefused: true, MySQLError: "Port MySQL dijawab program lain", RolePin: "master"}})
	return g
}

// The agent refused the program on the master's port: the master may be
// alive, so no emergency is offered or started, and a planned promote cannot
// lock it. The refusal names what to do.
func TestRefusedMasterOffersNoEmergency(t *testing.T) {
	g := refusedRig(t)
	if mode := g.e.r.PromoteMode(g.m.id); mode == proto.PromoteEmergency {
		t.Error("PromoteMode = emergency for a master that may be alive")
	}
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Mode == proto.PromoteEmergency || !v.MasterRefused {
		t.Errorf("view: mode %q, MasterRefused %v", v.Mode, v.MasterRefused)
	}
	for _, mode := range []string{proto.PromoteEmergency, proto.PromotePlanned, ""} {
		_, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
			Mode: mode, OldMasterDeadAck: true})
		var refused *MasterRefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("mode %q: StartPromote = %v, want MasterRefusedError", mode, err)
		}
		for _, want := range []string{"db-master", "Hubungkan MySQL", "sudo ss -ltnp"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("mode %q: refusal lacks %q: %v", mode, want, err)
			}
		}
	}
	noPromotionStarted(t, g)
}

// Once the program is gone and MySQL is silent, or the agent is gone, the
// emergency is there again: the refusal is no dead end.
func TestRefusedMasterGoneAllowsEmergency(t *testing.T) {
	g := refusedRig(t)
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusUnreachable}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLError: "MySQL tidak menjawab: connection refused"}})
	if mode := g.e.r.PromoteMode(g.m.id); mode != proto.PromoteEmergency {
		t.Errorf("silent MySQL: mode %q", mode)
	}
	g = refusedRig(t)
	g.m.detach()
	if mode := g.e.r.PromoteMode(g.m.id); mode != proto.PromoteEmergency {
		t.Errorf("agent offline: mode %q", mode)
	}
}
