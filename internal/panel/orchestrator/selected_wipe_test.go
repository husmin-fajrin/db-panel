package orchestrator

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// recordLoad records what the target's agent is told to drop and to copy.
func recordLoad(r *fakeAgent) (read func() (dropped, copied []string)) {
	var mu sync.Mutex
	var drop, dump []string
	r.on("mysql.dropDatabases", func(raw json.RawMessage) (any, error) {
		var p proto.DropDatabasesParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		drop = append(drop, p.Databases...)
		return proto.DropDatabasesResult{Dropped: p.Databases}, nil
	})
	r.job("mysql.dumpFrom", func(_ *jobs.Job, raw json.RawMessage) (any, error) {
		var p proto.SnapshotParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		dump = append(dump, p.Databases...)
		return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID}, nil
	})
	return func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(drop), slices.Clone(dump)
	}
}

// TestSelectedCopyDropsWhatItDoesNotCopy (E12b): a job that copies only
// selected databases drops every database of its wipe list, also one the
// master has and that is not selected, and does not copy that one. The
// dialogs word their groups on this.
func TestSelectedCopyDropsWhatItDoesNotCopy(t *testing.T) {
	e := newEnv(t)
	_, topo := e.readyMaster("db-master") // databases a and b
	r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}, {Name: "b"}, {Name: "x"}}, "a")
	read := recordLoad(r)
	id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "b", "x"},
		WipeOnly: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	dropped, copied := read()
	if !slices.Equal(dropped, []string{"a", "b", "x"}) || !slices.Equal(copied, []string{"a"}) {
		t.Fatalf("dropped %v, copied %v", dropped, copied)
	}
}

// TestWaitWipeSaysWhatIsNotCopied (E12b): the wait for the leftovers of a
// copy of selected databases names the ones it drops and does not copy.
func TestWaitWipeSaysWhatIsNotCopied(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected []string
		want     string
		not      string
	}{
		{"selected", []string{"a"}, "database dari percobaan sebelumnya akan dihapus: a, b. " +
			"Pekerjaan ini hanya menyalin database yang dipilih. Tidak dipilih, jadi dihapus dan tidak disalin lagi " +
			"(salinannya di master tidak disentuh): b", "disalin ulang dari master: a, b"},
		{"all", nil, "database dari percobaan sebelumnya akan dihapus lalu disalin ulang dari master: a, b", "tidak dipilih"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			m, _ := e.readyMaster("db-master")
			r := e.replicaAgent("replica1", "dump")
			r.on("mysql.preflight", func(raw json.RawMessage) (any, error) {
				var p proto.PreflightParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				res := proto.PreflightResult{Method: "dump", Worst: proto.CheckOK,
					Status: proto.MySQLStatus{Version: "8.4.3", ServerUUID: targetUUID}}
				if !p.ConfirmWipe {
					res.Worst = proto.CheckNeedsConfirm
					res.Checks = []proto.Check{{ID: "leftover", Status: proto.CheckNeedsConfirm, Title: "sisa", Detail: "a, b"}}
				}
				return res, nil
			})
			r.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
				Databases: []proto.DatabaseInfo{{Name: "a"}, {Name: "b"}}})
			read := recordLoad(r)
			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: m.id, TargetServerID: r.id, Databases: tc.selected})
			if err != nil {
				t.Fatal(err)
			}
			j, steps := e.waitJob(id, store.JobWaiting)
			msg := steps[j.CurrentStep].Message
			if !strings.Contains(msg, tc.want) || strings.Contains(msg, tc.not) {
				t.Errorf("waiting message:\n%s", msg)
			}
			e.waitIdle(id)
			if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
				t.Fatal(err)
			}
			e.waitFor("the copy", func() bool { _, c := read(); return r.count("mysql.dumpFrom") > 0 && (c != nil || tc.selected == nil) })
			dropped, copied := read()
			if !slices.Equal(dropped, []string{"a", "b"}) || !slices.Equal(copied, tc.selected) {
				t.Fatalf("dropped %v, copied %v", dropped, copied)
			}
		})
	}
}
