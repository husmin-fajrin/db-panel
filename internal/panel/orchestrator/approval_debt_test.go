package orchestrator

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The two texts of Task D19, for the rig's old master db-master.
const (
	p147 = `Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server db-master mengakhiri persetujuan root begitu agent itu tersambung.`
	// p164 is P164 with its reason (P203 or P204) filled in, followed by T21b.
	p164NoAnswer = `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di db-master (agent tidak menjawab), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung. ` + t21b
	p164Refused  = `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di db-master (agent tidak mengakhirinya), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung. ` + t21b
)

const idA = "10.0.0.1:3306|2026-12-01T10:00:00Z"

func approvedWithID(id string) proto.RebuildApprovalResult {
	return proto.RebuildApprovalResult{Required: true, Approved: true, RemainingSec: 86000, AgeSec: 60,
		Source: "10.0.0.1:3306", Addr: "10.0.0.1", ApprovalID: id}
}

// owedRebuild runs a rebuild under approval idA whose copy fails and whose
// end request is refused, so the job fails owing the end of idA. The rig's
// agent is left answering as a healthy target again (end answers ended).
func owedRebuild(t *testing.T, g *promoteRig) string {
	t.Helper()
	e := g.e
	g.m.reply("mysql.rebuildApproval", approvedWithID(idA))
	failingCopy(g.m)
	g.m.fail("mysql.endRebuildApproval", "berkas tidak bisa dihapus")
	id, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	st := e.storedState(id)
	if !st.ApprovalEndDebt || st.ApprovalID != idA {
		t.Fatalf("state after the refused end = debt %v, id %q; want the debt of %q", st.ApprovalEndDebt, st.ApprovalID, idA)
	}
	scriptReplicaTarget(g.m, "db-master", "clone")
	g.m.reply("mysql.rebuildApproval", approvedWithID(idA))
	return id
}

func endIDs(g *promoteRig) []string {
	var ids []string
	for _, raw := range g.m.allParams("mysql.endRebuildApproval") {
		var p proto.EndRebuildApprovalParams
		_ = json.Unmarshal([]byte(raw), &p)
		ids = append(ids, p.ApprovalID)
	}
	return ids
}

// TestRestartMidRebuildRecordsDebtAndLogsP147: a panel restart that fails a
// running rebuild of an old master records the owed end of its approval and
// logs P147; any other running job gets no debt.
func TestRestartMidRebuildRecordsDebtAndLogsP147(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := storeRebuild(t, g, "88888888888888888888888888888901", store.JobRunning, 4, createReplicaStepNames())
	e.setState(id, func(st *jobState) { st.ApprovalID = idA })
	// Not a rebuild of an old master: no debt.
	other := "88888888888888888888888888888902"
	if err := e.st.CreateJob(store.Job{ID: other, Kind: KindCreateReplica, ServerID: g.c.id, TopologyID: g.topo.ID,
		ParamsJSON: `{"master_server_id":1}`}, createReplicaStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(other, store.JobRunning, 2, "", e.r.now()); err != nil {
		t.Fatal(err)
	}

	e.r.Resume(t.Context())

	st := e.storedState(id)
	if !st.ApprovalEndDebt || st.ApprovalID != idA {
		t.Fatalf("state after the restart = debt %v, id %q", st.ApprovalEndDebt, st.ApprovalID)
	}
	if log := e.jobLog(id); !strings.Contains(log, p147+"\n") {
		t.Fatalf("job log does not hold P147:\n%s", log)
	}
	if e.storedState(other).ApprovalEndDebt || strings.Contains(e.jobLog(other), "Panel dimulai ulang selagi") {
		t.Fatal("a job that is no rebuild of an old master was given the debt")
	}
	if n := g.m.count("mysql.endRebuildApproval"); n != 0 {
		t.Fatalf("the restart sent %d end requests; the debt is paid on connect", n)
	}
}

// TestDebtPaidOnAgentConnect: the owed end is sent, naming the stored id,
// when the agent connects; T21 is logged and the debt is gone.
func TestDebtPaidOnAgentConnect(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := owedRebuild(t, g)
	before := g.m.count("mysql.endRebuildApproval")

	e.r.OnOnline(g.m.id)
	e.waitFor("the debt paid", func() bool { return !e.storedState(id).ApprovalEndDebt })

	ids := endIDs(g)
	if len(ids) != before+1 || ids[len(ids)-1] != idA {
		t.Fatalf("end requests carried %q, want the last to name %q", ids, idA)
	}
	if log := e.jobLog(id); !strings.Contains(log, t21+"\n") {
		t.Fatalf("job log does not hold T21:\n%s", log)
	}
	// Paid once: a second connect sends nothing.
	e.r.OnOnline(g.m.id)
	e.r.wg.Wait()
	if n := g.m.count("mysql.endRebuildApproval"); n != before+1 {
		t.Fatalf("end requests = %d, want %d", n, before+1)
	}
}

// TestDebtPaidOnRetry: "Ulangi" pays the debt before anything else is
// asked of the agent; the fresh request the agent then shows stops the
// job at the approval with its new code.
func TestDebtPaidOnRetry(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := owedRebuild(t, g)
	g.m.on("mysql.endRebuildApproval", func(json.RawMessage) (any, error) {
		g.m.reply("mysql.rebuildApproval", notApproved("654321"))
		return proto.EndRebuildApprovalResult{Ended: true}, nil
	})
	mark := g.m.mark()
	err := e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true})
	if !errors.Is(err, ErrRebuildNeedsApproval) || !strings.Contains(err.Error(), "sudo dbpanel agent approve 654321") {
		t.Fatalf("Retry = %v, want the refusal with the new code", err)
	}
	cmds := g.m.cmds(mark)
	var protected []string
	for _, c := range cmds {
		if c != "mysql.connections" && c != "mysql.endRebuildApproval" && c != "mysql.rebuildApproval" {
			protected = append(protected, c)
		}
	}
	if len(protected) != 0 {
		t.Fatalf("Retry sent %v", protected)
	}
	if ids := endIDs(g); ids[len(ids)-1] != idA {
		t.Fatalf("end request named %q, want %q", ids[len(ids)-1], idA)
	}
	if e.storedState(id).ApprovalEndDebt {
		t.Fatal("debt kept after it was paid")
	}
	if log := e.jobLog(id); !strings.Contains(log, t21+"\n") {
		t.Fatalf("job log does not hold T21:\n%s", log)
	}
}

// TestDebtPaidOnNewRebuild: a new rebuild of the server pays the debt of
// the earlier attempt first, and the job runs once root approved again.
func TestDebtPaidOnNewRebuild(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	old := owedRebuild(t, g)
	mark := g.m.mark()
	id, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	cmds := g.m.cmds(mark)
	endAt, protectedAt := -1, -1
	for i, c := range cmds {
		if c == "mysql.endRebuildApproval" && endAt < 0 {
			endAt = i
		}
		if c == "mysql.cloneFrom" && protectedAt < 0 {
			protectedAt = i
		}
	}
	if endAt < 0 || protectedAt < 0 || endAt > protectedAt {
		t.Fatalf("the end request must precede the copy: %v", cmds)
	}
	if e.storedState(old).ApprovalEndDebt {
		t.Fatal("debt of the earlier attempt kept")
	}
	if log := e.jobLog(old); !strings.Contains(log, t21+"\n") {
		t.Fatalf("earlier job log does not hold T21:\n%s", log)
	}
}

// TestRetryWithDebtSendsNoProtectedCommandP164: while the end cannot be
// paid, "Ulangi" and a new rebuild send nothing protected and answer P164
// followed by T21b; the debt stays.
func TestRetryWithDebtSendsNoProtectedCommandP164(t *testing.T) {
	for _, c := range []struct {
		name string
		brk  func(g *promoteRig)
		want string
	}{
		{"refused", func(g *promoteRig) { g.m.fail("mysql.endRebuildApproval", "berkas tidak bisa dihapus") }, p164Refused},
		{"not ended", func(g *promoteRig) { g.m.reply("mysql.endRebuildApproval", proto.EndRebuildApprovalResult{}) }, p164Refused},
		{"offline", func(g *promoteRig) { g.m.detach() }, p164NoAnswer},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			id := owedRebuild(t, g)
			c.brk(g)
			mark := g.m.mark()

			err := e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true})
			if err == nil || err.Error() != c.want {
				t.Fatalf("Retry = %v\nwant %s", err, c.want)
			}
			_, err = g.e.r.StartCreateReplica(t.Context(), CreateReplicaParams{MasterServerID: g.c.id,
				TargetServerID: g.m.id, RebuildOldMaster: true, ConfirmWipe: true, AcceptConnections: true})
			if err == nil || err.Error() != c.want {
				t.Fatalf("StartCreateReplica = %v\nwant %s", err, c.want)
			}
			for _, cmd := range g.m.cmds(mark) {
				if cmd != "mysql.endRebuildApproval" && cmd != "mysql.connections" && cmd != "mysql.rebuildApproval" {
					t.Fatalf("a refused attempt sent %s", cmd)
				}
			}
			if !e.storedState(id).ApprovalEndDebt {
				t.Fatal("the debt was cleared although the end was not answered ended")
			}
			if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
				t.Fatalf("job after the refused retry = %+v", j)
			}
			noOtherJob(t, g, id)
		})
	}
}

// noOtherJob fails when the server has a job besides keep.
func noOtherJob(t *testing.T, g *promoteRig, keep string) {
	t.Helper()
	jobs, err := g.e.st.ListJobsForServer(g.m.id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.ID != keep && j.Kind == KindCreateReplica {
			t.Fatalf("a refused rebuild left the job %s", j.ID)
		}
	}
}

// TestNewApprovalBeforeDebtPaidSurvives: root approved again before the
// debt was paid; the end request names the old approval, the agent answers
// ended and keeps the new one, and the retry runs under it.
func TestNewApprovalBeforeDebtPaidSurvives(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := owedRebuild(t, g)
	const idB = "10.0.0.1:3306|2026-12-02T09:00:00Z"
	var mu sync.Mutex
	current, removed := idB, false
	g.m.on("mysql.rebuildApproval", func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return approvedWithID(current), nil
	})
	g.m.on("mysql.endRebuildApproval", func(raw json.RawMessage) (any, error) {
		var p proto.EndRebuildApprovalParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		defer mu.Unlock()
		if p.ApprovalID == "" || p.ApprovalID == current {
			current, removed = "", true
		}
		return proto.EndRebuildApprovalResult{Ended: true}, nil
	})
	if err := e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	mu.Lock()
	defer mu.Unlock()
	if removed || current != idB {
		t.Fatalf("the new approval did not survive: current %q, removed %v", current, removed)
	}
	if ids := endIDs(g); ids[len(ids)-1] != idA {
		t.Fatalf("end request named %q, want the old %q", ids[len(ids)-1], idA)
	}
	if got := e.storedState(id).ApprovalID; got != idB {
		t.Fatalf("job holds approval %q, want the one the retry used, %q", got, idB)
	}
}

// TestDebtClearedOnOldAgent: an agent 0.2.0 does not know the request: T21b
// as today, and the debt is gone (no refusal, "Ulangi" goes on).
func TestDebtClearedOnOldAgent(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := owedRebuild(t, g)
	g.m.oldAgent("mysql.endRebuildApproval")
	e.r.OnOnline(g.m.id)
	e.waitFor("the debt cleared", func() bool { return !e.storedState(id).ApprovalEndDebt })
	if log := e.jobLog(id); strings.Count(log, t21b+"\n") < 2 {
		t.Fatalf("job log does not hold T21b for the unpaid debt:\n%s", log)
	}

	// A failure on such an agent records no debt at all.
	g2 := rebuildRig(t)
	g2.m.oldAgent("mysql.endRebuildApproval")
	failingCopy(g2.m)
	id2, err := g2.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	g2.e.waitJob(id2, store.JobFailed)
	g2.e.waitIdle(id2)
	if g2.e.storedState(id2).ApprovalEndDebt {
		t.Fatal("an agent that cannot end the approval was owed one")
	}
}

// TestEndRequestCarriesStoredID: the end request after a failed attempt
// names the approval the attempt began under; an answer without an id
// sends no field.
func TestEndRequestCarriesStoredID(t *testing.T) {
	t.Run("id", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		g.m.reply("mysql.rebuildApproval", approvedWithID(idA))
		failingCopy(g.m)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		if got := e.storedState(id).ApprovalID; got != idA {
			t.Fatalf("stored id = %q, want %q", got, idA)
		}
		if ids := endIDs(g); len(ids) != 1 || ids[0] != idA {
			t.Fatalf("end requests carried %q, want [%q]", ids, idA)
		}
		if e.storedState(id).ApprovalEndDebt {
			t.Fatal("debt recorded although the agent answered ended")
		}
	})
	t.Run("no id", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		failingCopy(g.m)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		raw := g.m.allParams("mysql.endRebuildApproval")
		if len(raw) != 1 || strings.Contains(raw[0], "approval_id") {
			t.Fatalf("end request params = %q, want no approval_id field", raw)
		}
	})
}

// p164With is P164 with reason and T21b, for db-master.
func p164With(reason string) string {
	return `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di db-master (` + reason +
		`), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung. ` + t21b
}

// TestDebtRefusalReasonIsTrue (M2): the reason in P164 names the true
// cause, and no Go error text reaches the operator.
func TestDebtRefusalReasonIsTrue(t *testing.T) {
	t.Run("store", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		id := owedRebuild(t, g)
		db, err := sql.Open("sqlite", "file:"+e.dbPath+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`CREATE TRIGGER no_params BEFORE UPDATE OF params_json ON jobs
			BEGIN SELECT RAISE(ABORT, 'disk penuh'); END`); err != nil {
			t.Fatal(err)
		}
		err = e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true})
		want := p164With("panel tidak bisa membaca atau menyimpan catatannya sendiri")
		if err == nil || err.Error() != want {
			t.Fatalf("Retry = %v\nwant %s", err, want)
		}
	})
	t.Run("running", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		id := owedRebuild(t, g)
		if err := e.st.ReopenJob(id, e.r.now()); err != nil {
			t.Fatal(err)
		}
		_, err := g.e.r.StartCreateReplica(t.Context(), CreateReplicaParams{MasterServerID: g.c.id,
			TargetServerID: g.m.id, RebuildOldMaster: true, ConfirmWipe: true, AcceptConnections: true})
		want := p164With("pekerjaan sebelumnya belum selesai berakhir")
		if err == nil || err.Error() != want {
			t.Fatalf("StartCreateReplica = %v\nwant %s", err, want)
		}
	})
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestDebtNotLostWhenSaveFails (M1): the debt of a failed attempt whose
// state could not be written is logged and still paid by "Ulangi".
func TestDebtNotLostWhenSaveFails(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	var logs lockedBuf
	e.r.log = slog.New(slog.NewTextHandler(&logs, nil))
	e.r.paramsStore = func(jobID, params string) error {
		if strings.Contains(params, `"approval_end_debt":true`) {
			return errors.New("disk penuh")
		}
		return e.st.SetJobParams(jobID, params)
	}
	g.m.reply("mysql.rebuildApproval", approvedWithID(idA))
	failingCopy(g.m)
	g.m.fail("mysql.endRebuildApproval", "berkas tidak bisa dihapus")
	id, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	out := logs.String()
	if !strings.Contains(out, "could not store the owed end of a rebuild approval") || !strings.Contains(out, "job="+id) ||
		!strings.Contains(out, fmt.Sprintf("server_id=%d", g.m.id)) {
		t.Fatalf("the lost write was not logged with job and server:\n%s", out)
	}

	scriptReplicaTarget(g.m, "db-master", "clone")
	g.m.reply("mysql.rebuildApproval", approvedWithID(idA))
	before := g.m.count("mysql.endRebuildApproval")
	if err := e.r.Retry(id, JobAck{Confirmed: true, AcceptConnections: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if n := g.m.count("mysql.endRebuildApproval"); n != before+1 {
		t.Fatalf("Retry sent %d end requests, want %d: the debt was lost", n, before+1)
	}
	if ids := endIDs(g); ids[len(ids)-1] != idA {
		t.Fatalf("end request named %q, want %q", ids[len(ids)-1], idA)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestRetryPaysEveryDebtOfTheServer (M4): "Ulangi" pays the debts of the
// server's older jobs too, not only its own.
func TestRetryPaysEveryDebtOfTheServer(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	const older = "99999999999999999999999999999901"
	if err := e.st.CreateJob(store.Job{ID: older, Kind: KindCreateReplica, ServerID: g.m.id, TopologyID: g.topo.ID,
		ParamsJSON: `{"master_server_id":1,"rebuild_old_master":true}`, CreatedAt: e.r.now()}, createReplicaStepNames()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(older, store.JobFailed, 0, "x", e.r.now()); err != nil {
		t.Fatal(err)
	}
	newer := owedRebuild(t, g)
	const idOld = "10.0.0.1:3306|2026-11-01T10:00:00Z"
	e.setState(older, func(st *jobState) { st.ApprovalEndDebt, st.ApprovalID = true, idOld })
	before := len(endIDs(g))
	if err := e.r.Retry(newer, JobAck{Confirmed: true, AcceptConnections: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	ids := endIDs(g)[before:]
	if len(ids) != 2 || !slices.Contains(ids, idOld) || !slices.Contains(ids, idA) {
		t.Fatalf("Retry paid %q, want the debts of both jobs (%q, %q)", ids, idOld, idA)
	}
	if e.storedState(older).ApprovalEndDebt {
		t.Fatal("the older job's debt is kept")
	}
}

// TestApprovalIDOfKeepsOnlyIDsThatSurviveJSON (M6): an id that is not
// printable ASCII counts as none.
func TestApprovalIDOfKeepsOnlyIDsThatSurviveJSON(t *testing.T) {
	for _, c := range []struct{ name, id, want string }{
		{"agent shape", idA, idA},
		{"host name", "db-1.example.org:3306|2026-12-01T10:00:00.123456789Z", "db-1.example.org:3306|2026-12-01T10:00:00.123456789Z"},
		{"invalid utf-8", "10.0.0.1:3306|\xff\xfe", ""},
		{"non-ascii", "h\u00e9:3306|2026", ""},
		{"control", "a\nb", ""},
		{"too long", strings.Repeat("a", maxApprovalID+1), ""},
	} {
		res := proto.RebuildApprovalResult{Required: true, Approved: true, ApprovalID: c.id}
		if got := approvalIDOf(ApprovalSeen{Read: true, Result: res}); got != c.want {
			t.Errorf("%s: approvalIDOf = %q, want %q", c.name, got, c.want)
		}
		if c.want != "" {
			b, _ := json.Marshal(proto.EndRebuildApprovalParams{ApprovalID: c.want})
			var back proto.EndRebuildApprovalParams
			if json.Unmarshal(b, &back) != nil || back.ApprovalID != c.id {
				t.Errorf("%s: id changes in the JSON round trip", c.name)
			}
		}
	}
}
