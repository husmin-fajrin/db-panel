package orchestrator

import (
	"context"
	"slices"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// bigMaster stores the panel's cut copy of the master's list and scripts
// the master's own answer: maxInventoryDBs names and, past the cut, "zzz".
func bigMaster(t *testing.T, e *env, m *fakeAgent) {
	t.Helper()
	inv, err := e.st.GetInventory(m.id)
	if err != nil {
		t.Fatal(err)
	}
	full := manyDatabases(maxInventoryDBs, "zzz")
	for i := range full {
		full[i].Bytes = 2
	}
	inv.Databases = full[:maxInventoryDBs]
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	m.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
		Databases: full})
}

// TestCreateReplicaListsLeftoversPastTheCut (R-130): the leftovers are
// worked out from the target's whole list, also names past the panel's cut.
func TestCreateReplicaListsLeftoversPastTheCut(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	scriptLeftovers(r, "dump", "a", "b")
	r.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
		Databases: manyDatabases(maxInventoryDBs, "a", "b")})

	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	if got := e.jobState(id).WaitList; !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("wait list = %v, want [a b]", got)
	}
}

// TestCreateReplicaOfBigMaster (R-130): a master with more databases than
// the panel keeps is copied onto an empty target; the agent is told all of
// them and their whole size, whether all or some are selected.
func TestCreateReplicaOfBigMaster(t *testing.T) {
	for name, selected := range map[string][]string{"all": nil, "selected": {"db0001"}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			bigMaster(t, e, m)
			r := e.replicaAgent("replica1", "dump")

			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: m.id, TargetServerID: r.id, Databases: selected})
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobSucceeded)
			var pre proto.PreflightParams
			r.params("mysql.preflight", &pre)
			// readyMaster may have left names of its own in the stored list;
			// the master's answer replaces them.
			bytes := uint64(2 * (maxInventoryDBs + 1))
			if selected != nil {
				bytes = 2
			}
			if len(pre.PeerDatabases) != maxInventoryDBs+1 || !slices.Contains(pre.PeerDatabases, "zzz") || pre.PeerDataBytes != bytes {
				t.Fatalf("preflight: %d peer databases, %d bytes; want %d and %d",
					len(pre.PeerDatabases), pre.PeerDataBytes, maxInventoryDBs+1, bytes)
			}
		})
	}
}
