package orchestrator

import (
	"encoding/json"
	"errors"
	"testing"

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
	{name: "clone, another method state", kind: KindCreateReplica,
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
			var a, b any
			json.Unmarshal([]byte(after.ParamsJSON), &a)
			want := tc.later
			if want == "" {
				want = tc.params
			}
			json.Unmarshal([]byte(want), &b)
			if after.Status != store.JobWaiting || after.ParamsJSON != want {
				t.Fatalf("job = %s %s, want it untouched", after.Status, after.ParamsJSON)
			}
			if n := fa.mark(); n != before {
				t.Fatalf("%d agent calls", n-before)
			}
		})
	}
}

// TestQueuedApprovalDropsAChangedRequest: an approval that reaches the job's
// goroutine after the request changed (a re-check ran in between) approves
// nothing.
func TestQueuedApprovalDropsAChangedRequest(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-x")
	if err := e.st.CreateJob(store.Job{ID: "j", Kind: KindPrepareMaster, ServerID: fa.id,
		ParamsJSON: `{"wait_reason":"restart","needs_restart":true}`, CreatedAt: e.r.now()}, prepareMasterStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob("j", store.JobWaiting, 2, "", e.r.now()); err != nil {
		t.Fatal(err)
	}
	if err := e.r.launch("j", action{kind: actApprove, step: 2, shown: "an earlier request"}); err != nil {
		t.Fatal(err)
	}
	e.waitIdle("j")
	j, _, err := e.st.GetJob("j")
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != store.JobWaiting || fa.count("mysql.restart") != 0 {
		t.Fatalf("job %s, %d restarts", j.Status, fa.count("mysql.restart"))
	}
}
