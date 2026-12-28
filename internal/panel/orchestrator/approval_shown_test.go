package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// shownCases is one waiting request of every approval kind, and the request
// the job may be waiting for by the time a form that showed it is posted.
var shownCases = []struct {
	name, kind, params, message string
	later, laterMessage         string // "" keeps params or message
}{
	{name: "restart", kind: KindPrepareMaster,
		params: `{"wait_reason":"restart","restart_reasons":["log_bin"]}`, message: "restart: log_bin",
		later: `{"wait_reason":"restart","restart_reasons":["log_bin","bind_address"]}`, laterMessage: "restart: log_bin, bind"},
	{name: "wipe list grew", kind: KindCreateReplica,
		params: `{"wait_reason":"wipe","wait_list":["a","b"],"wipe_hash":"h1"}`, message: "a, b",
		later: `{"wait_reason":"wipe","wait_list":["a","b","c"],"wipe_hash":"h2"}`, laterMessage: "a, b, c"},
	{name: "wipe list, same cut message", kind: KindResyncReplica,
		params: `{"wait_reason":"wipe","wait_list":["a","b"],"wipe_hash":"h1"}`, message: "a, b (dipotong)",
		later: `{"wait_reason":"wipe","wait_list":["a","b","c"],"wipe_hash":"h2"}`},
	{name: "wipe became clone", kind: KindCreateReplica,
		params: `{"wait_reason":"wipe","wait_list":["a","b"],"wipe_hash":"h1"}`, message: "a, b",
		later: `{"wait_reason":"clone","wipe_hash":"h1"}`, laterMessage: "CLONE akan menghapus SEMUA database"},
	{name: "foreign source", kind: KindCreateReplica,
		params: `{"wait_reason":"foreign_source","wipe_hash":"h1"}`, message: "dari 10.0.0.7",
		later: `{"wait_reason":"foreign_source","wipe_hash":"h2"}`, laterMessage: "dari 10.0.0.8"},
	{name: "clone became reconnect", kind: KindCreateReplica,
		params: `{"wait_reason":"clone"}`, message: "CLONE",
		later: `{"wait_reason":"reconnect","admin_replaced":true}`, laterMessage: "hubungkan ulang"},
	{name: "reconnect", kind: KindCreateReplica,
		params: `{"wait_reason":"reconnect","admin_replaced":true}`, message: "hubungkan ulang",
		later: `{"wait_reason":"wipe","wait_list":["a"],"wipe_hash":"h"}`, laterMessage: "a"},
	{name: "add existing", kind: KindAddDatabases,
		params: `{"wait_reason":"add_existing","add_existing":["a"],"add_existing_hash":"h1"}`, message: "a",
		later: `{"wait_reason":"add_existing","add_existing":["a","b"],"add_existing_hash":"h2"}`, laterMessage: "a, b"},
}

// TestApproveRefusesWhatTheFormDidNotShow: an approval posted from a form
// that showed an earlier request (or nothing) is refused and changes nothing.
func TestApproveRefusesWhatTheFormDidNotShow(t *testing.T) {
	for _, tc := range shownCases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			fa := e.connectedMaster("db-x")
			if err := e.st.CreateJob(store.Job{ID: "j", Kind: tc.kind, ServerID: fa.id, ParamsJSON: tc.params,
				CreatedAt: e.r.now()}, []string{"satu", "dua", "tiga"}); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetStep("j", 1, store.StepWaiting, tc.message, e.r.now()); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpdateJob("j", store.JobWaiting, 1, "", e.r.now()); err != nil {
				t.Fatal(err)
			}
			j, steps, err := e.st.GetJob("j")
			if err != nil {
				t.Fatal(err)
			}
			shown := ApprovalFingerprint(j, steps)
			if tc.later != "" {
				if err := e.st.SetJobParams("j", tc.later); err != nil {
					t.Fatal(err)
				}
			}
			if tc.laterMessage != "" {
				if err := e.st.SetStep("j", 1, store.StepWaiting, tc.laterMessage, e.r.now()); err != nil {
					t.Fatal(err)
				}
			}
			before := fa.mark()
			for _, s := range []string{shown, ""} {
				ack := JobAck{Confirmed: true, AcceptConnections: true, TypedDatabases: []string{"a", "b"}, Shown: s}
				if err := e.r.Approve("j", ack); !errors.Is(err, ErrApprovalStale) {
					t.Fatalf("Approve with %q = %v, want ErrApprovalStale", s, err)
				}
			}
			after, _, err := e.st.GetJob("j")
			if err != nil {
				t.Fatal(err)
			}
			want := tc.later
			if want == "" {
				want = tc.params
			}
			if after.Status != store.JobWaiting || after.ParamsJSON != want {
				t.Fatalf("job = %s %s, want it untouched", after.Status, after.ParamsJSON)
			}
			if n := fa.mark(); n != before {
				t.Fatalf("%d agent calls", n-before)
			}
		})
	}
}

// queuedApproval is a prepare_master job waiting at "Mulai ulang MySQL"
// whose goroutine is still live, so Approve queues behind it.
func queuedApproval(t *testing.T) (*env, *fakeAgent, *liveJob, chan error) {
	t.Helper()
	const step = 3
	e := newEnv(t)
	fa := e.connectedMaster("db-x")
	if err := e.st.CreateJob(store.Job{ID: "j", Kind: KindPrepareMaster, ServerID: fa.id,
		ParamsJSON: `{"wait_reason":"restart","needs_restart":true}`, CreatedAt: e.r.now()}, prepareMasterStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob("j", store.JobWaiting, step, "", e.r.now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lj := &liveJob{id: "j", ctx: ctx, cancel: cancel, notify: make(chan struct{}, 1)}
	e.r.mu.Lock()
	e.r.live["j"] = lj
	e.r.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		e.r.mu.Lock()
		delete(e.r.live, "j")
		e.r.mu.Unlock()
	})
	return e, fa, lj, make(chan error, 1)
}

// takePending waits for the queued action and takes it, as the job's
// goroutine does.
func takePending(t *testing.T, r *Runner, lj *liveJob) action {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		r.mu.Lock()
		p := lj.pending
		lj.pending = nil
		r.mu.Unlock()
		if p != nil {
			return *p
		}
	}
	t.Fatal("no queued action")
	return action{}
}

func jobLogHas(t *testing.T, e *env, want string) bool {
	t.Helper()
	lines, err := e.st.JobLog("j", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if strings.Contains(l.Message, want) {
			return true
		}
	}
	return false
}

// TestQueuedApprovalDropsAChangedRequest: an approval that reaches the job's
// goroutine after the request changed (a re-check ran in between) approves
// nothing, is refused to its caller and is said in the job log.
func TestQueuedApprovalDropsAChangedRequest(t *testing.T) {
	e, fa, lj, res := queuedApproval(t)
	go func() { res <- approveShown(e.r, "j", JobAck{Confirmed: true}) }()
	act := takePending(t, e.r, lj)
	if err := e.st.SetJobParams("j", `{"wait_reason":"restart","needs_restart":true,"restart_reasons":["bind_address"]}`); err != nil {
		t.Fatal(err)
	}
	e.r.execute(lj, act)
	if err := <-res; !errors.Is(err, ErrApprovalStale) {
		t.Fatalf("Approve = %v, want ErrApprovalStale", err)
	}
	j, _, err := e.st.GetJob("j")
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != store.JobWaiting || fa.count("mysql.restart") != 0 {
		t.Fatalf("job %s, %d restarts", j.Status, fa.count("mysql.restart"))
	}
	if !jobLogHas(t, e, "Persetujuan tidak dipakai") {
		t.Fatal("the job log does not say the approval was not used")
	}
}

// TestQueuedApprovalNotTakenIsWithdrawn: while the running step goes on,
// Approve gives up, leaves nothing queued and does not report success.
func TestQueuedApprovalNotTakenIsWithdrawn(t *testing.T) {
	e, _, lj, _ := queuedApproval(t)
	e.r.approveWait = 10 * time.Millisecond
	if err := approveShown(e.r, "j", JobAck{Confirmed: true}); !errors.Is(err, errBusy) {
		t.Fatalf("Approve = %v, want errBusy", err)
	}
	e.r.mu.Lock()
	p := lj.pending
	e.r.mu.Unlock()
	if p != nil {
		t.Fatal("the approval is still queued")
	}
	if !jobLogHas(t, e, "Persetujuan tidak dipakai") {
		t.Fatal("the job log does not say the approval was not used")
	}
}

// TestQueuedApprovalReplacedByCancel: a Cancel that takes the queued
// approval's place is what its caller hears.
func TestQueuedApprovalReplacedByCancel(t *testing.T) {
	e, _, lj, res := queuedApproval(t)
	go func() { res <- approveShown(e.r, "j", JobAck{Confirmed: true}) }()
	for queued := false; !queued; time.Sleep(time.Millisecond) {
		e.r.mu.Lock()
		queued = lj.pending != nil
		e.r.mu.Unlock()
	}
	if err := e.r.Cancel("j"); err != nil {
		t.Fatal(err)
	}
	if err := <-res; !errors.Is(err, errCanceling) {
		t.Fatalf("Approve = %v, want errCanceling", err)
	}
	if !jobLogHas(t, e, "Persetujuan tidak dipakai") {
		t.Fatal("the job log does not say the approval was not used")
	}
}
