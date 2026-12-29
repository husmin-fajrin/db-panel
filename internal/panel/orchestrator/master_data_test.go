package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func wantMasterData(t *testing.T, st *store.Store, serverID int64, uuid string, txn uint64) store.MasterData {
	t.Helper()
	d, err := st.GetMasterData(serverID)
	if err != nil {
		t.Fatalf("GetMasterData(%d): %v", serverID, err)
	}
	if d.ServerUUID != uuid || d.Txn != txn || d.Alarm != "" || d.After.IsZero() {
		t.Fatalf("record = %+v, want %s at %d, no alarm, a settle time", d, uuid, txn)
	}
	return d
}

// TestPrepareMasterRecordsMasterData: Siapkan master records the master's
// uuid and number, and run again it replaces a latched record.
func TestPrepareMasterRecordsMasterData(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)
	run := func(gtid string) {
		t.Helper()
		st := masterStatus()
		st.ServerUUID, st.GTIDExecuted = masterUUID, gtid
		fa.reply("mysql.status", st)
		id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
		if err != nil {
			t.Fatalf("StartPrepareMaster: %v", err)
		}
		e.waitJob(id, store.JobSucceeded)
	}
	run(masterUUID + ":1-12")
	wantMasterData(t, e.st, fa.id, masterUUID, 12)

	topo, err := e.st.GetTopologyByMaster(fa.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.LatchMasterData(topo.ID, fa.id, store.MasterDataBack, masterUUID, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	run(masterUUID + ":1-4")
	wantMasterData(t, e.st, fa.id, masterUUID, 4)
}

// TestPromoteSwitchesMasterData: a planned and an emergency promote leave
// the new master's record, from the promote's own answer, and none of the
// old master's.
func TestPromoteSwitchesMasterData(t *testing.T) {
	set := targetUUID + ":1-7," + masterUUID + ":1-90"
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		t.Run(mode, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			if err := e.st.BaselineMasterData(store.MasterData{TopologyID: g.topo.ID, ServerID: g.m.id,
				ServerUUID: masterUUID, Txn: 90, RecordedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
				return proto.PromoteResult{GTIDExecuted: set, ServerUUID: targetUUID, Mode: mode}, nil
			})
			p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}
			if mode == proto.PromoteEmergency {
				g.offline(g.m)
				p.OldMasterDeadAck = true
			}
			id, err := e.r.StartPromote(context.Background(), p)
			if err != nil {
				t.Fatalf("StartPromote: %v", err)
			}
			j, _ := e.waitJob(id, store.JobSucceeded)
			if topo, err := e.st.GetTopology(g.topo.ID); err != nil || topo.MasterServerID != g.c.id {
				t.Fatalf("topology = %+v, %v (job %+v)", topo, err, j)
			}
			wantMasterData(t, e.st, g.c.id, targetUUID, 7)
			if _, err := e.st.GetMasterData(g.m.id); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("old master's record: %v", err)
			}
		})
	}
}
