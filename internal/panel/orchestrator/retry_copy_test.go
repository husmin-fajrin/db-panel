package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestRetrySkipsCopyMatchesTheRunner (E12b): RetrySkipsCopy, which words the
// Ulangi dialog, answers true exactly when the Retry that follows sends no
// command that drops or copies data.
func TestRetrySkipsCopyMatchesTheRunner(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fail makes the first attempt fail; the copy answers replaced.
		failPrepare, failCopy, replaced, failConnect bool
		// reconnected: after the reconnect wait, approve and fail later.
		reconnected bool
		step        string
		skips       bool
	}{
		{name: "failed before the copy step", failPrepare: true, step: "Siapkan replika"},
		{name: "failed past the drop, copy not finished", failCopy: true, step: "Salin data"},
		{name: "copy done, accounts replaced", replaced: true, step: "Salin data", skips: true},
		{name: "copy done, later step failed", failConnect: true, step: "Sambungkan replikasi", skips: true},
		{name: "accounts replaced, reconnected, later step failed", replaced: true, reconnected: true, failConnect: true,
			step: "Sambungkan replikasi", skips: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, topo := e.readyMaster("db-master")
			r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a", Bytes: 100}, {Name: "x", Bytes: 50}}, "a")
			var fixed atomic.Bool
			if tc.failPrepare {
				r.on("mysql.configure", func(json.RawMessage) (any, error) {
					if !fixed.Load() {
						return nil, errors.New("disk penuh")
					}
					return proto.ConfigureResult{}, nil
				})
			}
			r.job("mysql.dumpFrom", func(*jobs.Job, json.RawMessage) (any, error) {
				if tc.failCopy && !fixed.Load() {
					return nil, errors.New("disk penuh")
				}
				return proto.SnapshotResult{Method: "dump", Bytes: 100, GTIDExecuted: masterGTID, AdminReplaced: tc.replaced}, nil
			})
			if tc.failConnect {
				r.fail("mysql.configureReplication", "gagal menyambung")
			}
			id, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: r.id, WipeList: []string{"a", "x"}, WipeOnly: []string{"x"}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.replaced {
				e.waitJob(id, store.JobWaiting)
				e.waitIdle(id)
			}
			if tc.reconnected {
				r.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerUUID: targetUUID, GTIDExecuted: masterGTID})
				if err := approveShown(e.r, id, JobAck{Confirmed: true}); err != nil {
					t.Fatal(err)
				}
			}
			status := store.JobFailed
			if tc.replaced && !tc.reconnected {
				status = store.JobWaiting
			}
			j, steps := e.waitJob(id, status)
			e.waitIdle(id)
			if steps[j.CurrentStep].Name != tc.step {
				t.Fatalf("job stopped at %q (%s), want %q", steps[j.CurrentStep].Name, j.Error, tc.step)
			}
			skips := RetrySkipsCopy(j, steps)
			if skips != tc.skips {
				t.Errorf("RetrySkipsCopy = %v, want %v (params %s)", skips, tc.skips, j.ParamsJSON)
			}

			fixed.Store(true)
			mark := r.mark()
			if err := e.r.Retry(id, JobAck{Confirmed: true, WipeOnly: []string{"x"}}); err != nil {
				t.Fatal(err)
			}
			// The retried attempt ends again: succeeded, failed or waiting.
			e.waitIdle(id)
			cmds := r.cmds(mark)
			if len(cmds) == 0 {
				t.Fatal("the retry sent nothing to the replica")
			}
			touched := slices.ContainsFunc(cmds, func(c string) bool {
				return c == "mysql.dropDatabases" || c == "mysql.dumpFrom" || c == "mysql.cloneFrom"
			})
			if touched == skips {
				t.Errorf("RetrySkipsCopy = %v, but the retry sent %v", skips, cmds)
			}
		})
	}
}

// TestRetrySkipsCopyWhenUnsure: what cannot be proven answers false, so the
// dialog keeps saying data may be dropped; CopyMayHaveDropped answers true
// once the copy step was reached, or when that cannot be told.
func TestRetrySkipsCopyWhenUnsure(t *testing.T) {
	var full []store.JobStep
	for _, n := range createReplicaStepNames() {
		full = append(full, store.JobStep{Name: n})
	}
	const done = `{"snapshot_gtid":"u:1","copy_began":true}`
	for _, tc := range []struct {
		name, kind, params string
		step               int
		steps              []store.JobStep
		skips, maybe       bool
	}{
		{"before the copy step", KindCreateReplica, `{}`, copyStepIndex - 1, full, false, false},
		{"stopped in the copy step after the GTID was stored", KindCreateReplica, done, copyStepIndex, full, false, true},
		{"past the copy step", KindCreateReplica, `{}`, copyStepIndex + 1, full, true, false},
		{"unreadable params", KindCreateReplica, `{`, copyStepIndex + 1, full, false, true},
		{"another step list", KindCreateReplica, done, copyStepIndex + 1, full[1:], false, true},
		{"unknown step list", KindCreateReplica, done, 0, nil, false, true},
		{"another kind", KindAddDatabases, `{"admin_replaced":true}`, copyStepIndex + 1, full, false, false},
	} {
		j := store.Job{Kind: tc.kind, ParamsJSON: tc.params, CurrentStep: tc.step}
		if got := RetrySkipsCopy(j, tc.steps); got != tc.skips {
			t.Errorf("%s: RetrySkipsCopy = %v, want %v", tc.name, got, tc.skips)
		}
		if got := CopyMayHaveDropped(j, tc.steps); got != tc.maybe {
			t.Errorf("%s: CopyMayHaveDropped = %v, want %v", tc.name, got, tc.maybe)
		}
	}
}
