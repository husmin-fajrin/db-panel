package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// wantTooMany checks that job id failed with P756 about server and that
// replica r was sent nothing that drops or copies.
func wantTooMany(t *testing.T, e *env, id, server string, r *fakeAgent) {
	t.Helper()
	j, _ := e.waitJob(id, store.JobFailed)
	want := fmt.Sprintf("database di %s lebih dari %d, lebih banyak daripada yang bisa didaftar panel", server, maxInventoryDBs)
	if !strings.Contains(j.Error, want) || !strings.Contains(j.Error, "administrator MySQL") {
		t.Fatalf("job error = %q, want %q", j.Error, want)
	}
	wantNoDrop(t, r, 0)
	if n := r.count("mysql.configureReplication"); n != 0 {
		t.Fatalf("replica got configureReplication: %v", r.cmds(0))
	}
}

// TestCreateReplicaRefusesTruncatedLeftoverList (R-130): a target whose
// database list is cut cannot say which databases are leftovers; the job
// stops instead of asking to approve a partial list.
func TestCreateReplicaRefusesTruncatedLeftoverList(t *testing.T) {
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
	wantTooMany(t, e, id, "server tujuan (replica1)", r)
}

// TestCreateReplicaRefusesTruncatedMasterList (R-130): the stored master
// list is full and the master's own answer is longer: the job stops before
// the target is touched.
func TestCreateReplicaRefusesTruncatedMasterList(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	inv, err := e.st.GetInventory(m.id)
	if err != nil {
		t.Fatal(err)
	}
	inv.Databases = manyDatabases(maxInventoryDBs)
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	m.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
		Databases: manyDatabases(maxInventoryDBs, "zzz")})
	r := e.replicaAgent("replica1", "dump")

	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id})
	if err != nil {
		t.Fatal(err)
	}
	wantTooMany(t, e, id, "server master (db-master)", r)
	if n := r.count("mysql.preflight"); n != 0 {
		t.Fatalf("replica preflighted: %v", r.cmds(0))
	}
}

// TestCreateReplicaAcceptsFullButCompleteMasterList: exactly as many
// databases as the panel keeps is not a cut list.
func TestCreateReplicaAcceptsFullButCompleteMasterList(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	inv, err := e.st.GetInventory(m.id)
	if err != nil {
		t.Fatal(err)
	}
	inv.Databases = manyDatabases(maxInventoryDBs)
	if err := e.st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	m.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
		Databases: manyDatabases(maxInventoryDBs)})
	r := e.replicaAgent("replica1", "dump")

	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
}
