package orchestrator

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestGateReplicaPortsFull (R-118): a planned promote is red while the
// master's live report says its replica port list is full; no row when it
// is not, when the agent does not say, when the report is not live, for the
// continuation of a recorded promote, or for an emergency.
func TestGateReplicaPortsFull(t *testing.T) {
	has := func(res GateResult) bool {
		return slices.ContainsFunc(res.Rows, func(r GateRow) bool { return r.Key == "replica_ports" })
	}
	g := newGateRig(t)
	if res := g.gate(g.input(GatePromotePlanned)); has(res) {
		t.Fatalf("row without a full list (or from an older agent): %+v", res.Rows)
	}
	since := g.clock.Add(-time.Hour)
	g.snap(g.m, func(s *proto.HealthSnapshot) { s.ReplicaPortsFullSince, s.ReplicaPorts = since.Unix(), 8 })
	row := g.row(GatePromotePlanned, "replica_ports")
	if row.Status != GateRed || row.Label != "Daftar port replika" ||
		!strings.Contains(row.Detail, "db-master penuh sejak "+since.Local().Format("02-01-2006 15:04")+" (8 port)") ||
		!strings.Contains(row.Fix, "sudo dbpanel agent forget-replica-port semua") ||
		!strings.Contains(row.Fix, "sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua") {
		t.Errorf("row = %+v", row)
	}
	if !slices.Contains(g.gate(g.input(GatePromotePlanned)).RedKeys(), "replica_ports") {
		t.Error("the row does not hold the promote")
	}
	cont := g.input(GatePromotePlanned)
	cont.ContinueSent = true
	if has(g.gate(cont)) {
		t.Error("row on the continuation of a recorded promote")
	}
	if has(g.gate(g.input(GatePromoteEmergency))) {
		t.Error("row on an emergency promote")
	}
	g.clock = g.clock.Add(time.Hour)
	if has(g.gate(g.input(GatePromotePlanned))) {
		t.Error("row from a report that is not live")
	}
}
