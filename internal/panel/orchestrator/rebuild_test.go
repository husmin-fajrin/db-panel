package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p60 is approvalQuarantineEndedText for the rebuild rig's old master.
const p60 = `Agent server db-master melaporkan karantinanya sudah diakhiri, tetapi jawaban itu tidak sampai ke panel; persetujuan root tidak diakhiri dari sini. Buka halaman server itu sebelum mengulang.`

// unsetNewMasterBackup clears the new master's backup folder: the gate's
// backup row then asks for the tick on a rebuild (G8u, NeedsAck).
func unsetNewMasterBackup(t *testing.T, g *promoteRig) {
	t.Helper()
	if err := g.e.st.SetServerBackup(g.c.id, "", 0); err != nil {
		t.Fatal(err)
	}
}

// storedJob is the job id as stored.
func storedJob(t *testing.T, e *env, id string) store.Job {
	t.Helper()
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// TestRebuildRetryAsksBackupTickBeforeDestruction: "Ulangi" of a rebuild
// whose failed attempt did not prove that it destroyed data on the old
// master asks the backup tick its start asks (ErrBackupAck), before
// anything is sent to change the old master; a tick without the
// confirmation does not count; with both the retry runs. Every state the
// panel cannot tell destruction from is treated as before it.
func TestRebuildRetryAsksBackupTickBeforeDestruction(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := failedRebuild(t, g, "mysql.preflight")
	unsetNewMasterBackup(t, g)
	scriptReplicaTarget(g.m, "db-master", "clone")

	mark := g.m.mark()
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("Retry without the tick = %v, want ErrBackupAck", err)
	}
	if err := e.r.Retry(id, JobAck{BackupAck: true}); err == nil {
		t.Fatal("Retry with the tick but no confirmation ran")
	}
	for _, c := range g.m.cmds(mark) {
		if c != "mysql.connections" && c != "mysql.rebuildApproval" {
			t.Fatalf("refused retry sent %s to the old master", c)
		}
	}
	if j := storedJob(t, e, id); j.Status != store.JobFailed {
		t.Fatalf("job after the refused retries = %+v", j)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true, BackupAck: true}); err != nil {
		t.Fatalf("Retry with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)

	// The states that do not prove destruction, by the job state alone.
	const copyStep = 5
	for _, c := range []struct {
		name string
		step int
		st   jobState
	}{
		{"before the copy step", 3, jobState{}},
		{"at the copy step, nothing sent", copyStep, jobState{}},
		{"copy sent, no proof of a change", copyStep, jobState{CopySent: true}},
		{"drop sent, its answer lost", copyStep, jobState{WipeList: []string{"toko"}, Method: "dump"}},
		{"stored before the copy flags, agent job at the copy step", copyStep, jobState{AgentJobID: "j1"}},
	} {
		c.st.RebuildOldMaster = true
		j := store.Job{Kind: KindCreateReplica, CurrentStep: c.step}
		if !rebuildBeforeDestruction(j, c.st) {
			t.Errorf("%s: rebuildBeforeDestruction = false, want true (ask)", c.name)
		}
	}
}

// TestRebuildApproveAsksBackupTickBeforeDestruction: "Setujui" of a
// rebuild waiting before its copy asks the same tick (ErrBackupAck), and
// runs on with it.
func TestRebuildApproveAsksBackupTickBeforeDestruction(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id := failedRebuild(t, g, "mysql.preflight")
	j := storedJob(t, e, id)
	if err := e.st.ReopenJob(id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateJob(id, store.JobWaiting, j.CurrentStep, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	e.setState(id, func(st *jobState) { st.WaitReason = WaitWipe })
	unsetNewMasterBackup(t, g)
	scriptReplicaTarget(g.m, "db-master", "clone")

	if err := approveShown(e.r, id, JobAck{Confirmed: true}); !errors.Is(err, ErrBackupAck) {
		t.Fatalf("Approve without the tick = %v, want ErrBackupAck", err)
	}
	if j := storedJob(t, e, id); j.Status != store.JobWaiting {
		t.Fatalf("job after the refused approval = %+v", j)
	}
	if err := approveShown(e.r, id, JobAck{Confirmed: true, BackupAck: true}); err != nil {
		t.Fatalf("Approve with the tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
}

// TestRebuildRetryNoTickAfterDestruction: once the failed attempt is
// known to have destroyed data on the old master (the copy began, its
// result came, it waits for the reconnect, the drop of its leftovers
// answered, or the job went past the copy), "Ulangi" asks for no tick:
// asking about a backup of data already gone would mislead.
func TestRebuildRetryNoTickAfterDestruction(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	g.m.fail("mysql.configureReplication", "CHANGE REPLICATION SOURCE gagal")
	id, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	unsetNewMasterBackup(t, g)
	scriptReplicaTarget(g.m, "db-master", "clone")
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatalf("Retry after the copy, no tick: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)

	const copyStep = 5
	for _, c := range []struct {
		name string
		step int
		st   jobState
	}{
		{"past the copy step", copyStep + 1, jobState{}},
		{"copy began", copyStep, jobState{CopySent: true, CopyBegan: true}},
		{"copy result", copyStep, jobState{SnapshotGTID: masterGTID}},
		{"waiting for the reconnect", copyStep, jobState{AdminReplaced: true}},
		{"leftovers dropped", copyStep, jobState{WipeList: []string{"toko"}, WipeDropped: true}},
		{"quarantine ended", copyStep + 2, jobState{QuarantineEnded: true}},
	} {
		c.st.RebuildOldMaster = true
		j := store.Job{Kind: KindCreateReplica, CurrentStep: c.step}
		if rebuildBeforeDestruction(j, c.st) {
			t.Errorf("%s: rebuildBeforeDestruction = true, want false", c.name)
		}
	}
	if rebuildBeforeDestruction(store.Job{Kind: KindCreateReplica}, jobState{}) {
		t.Error("an ordinary Buat replika asks the rebuild's tick")
	}
}

// liveRole scripts the old master's report: live (now) or older than any
// StaleAfter, with role pin role and pin error pinErr.
func liveRole(g *promoteRig, role, pinErr string, live bool) {
	at := time.Now()
	if !live {
		at = at.Add(-24 * time.Hour)
	}
	g.e.health.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: at,
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: role, PinError: pinErr}})
}

// TestEndApprovalSkippedWhenQuarantineEnded (re-review): a failed rebuild
// whose old master's live report says its role pin is no longer
// quarantined (the settle's answer was lost on the way) logs P60 whole
// and sends no mysql.endRebuildApproval. A report that is not live, or
// that has no readable role pin, proves nothing: the end request goes as
// before (T21).
func TestEndApprovalSkippedWhenQuarantineEnded(t *testing.T) {
	for _, c := range []struct {
		name, role, pinErr string
		live               bool
		skipped            bool
	}{
		{"live, replica", "replica", "", true, true},
		{"live, unassigned", "unassigned", "", true, true},
		{"live, quarantined", "quarantined", "", true, false},
		{"not live, replica", "replica", "", false, false},
		{"live, no role pin", "", "", true, false},
		{"live, pins unreadable", "", "role: berkas rusak", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			failingCopy(g.m)
			g.m.before("mysql.cloneFrom", func() { liveRole(g, c.role, c.pinErr, c.live) })
			id, err := g.startRebuild()
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobFailed)
			e.waitIdle(id)
			log := e.jobLog(id)
			n := g.m.count("mysql.endRebuildApproval")
			if c.skipped {
				if n != 0 || !strings.Contains(log, p60+"\n") || strings.Contains(log, t21) || strings.Contains(log, t21b) {
					t.Fatalf("end requests %d, log:\n%s\nwant P60 alone and no request", n, log)
				}
				return
			}
			if n != 1 || !strings.Contains(log, t21+"\n") || strings.Contains(log, p60) {
				t.Fatalf("end requests %d, log:\n%s\nwant one request and T21", n, log)
			}
		})
	}
}

// p12bMaster is P12b for db-master: the step needs root's approval there,
// with no code.
const p12bMaster = "Server db-master dikarantina (quarantined): langkah ini butuh persetujuan di server itu. Buka form " +
	"Bangun ulang sebagai replika, klik Periksa lagi, jalankan perintah yang ditampilkan di server itu, lalu klik Ulangi."

// TestStepErrorAfterApprovalNoStaleCode (M-1): a step of a rebuild that the
// old master refuses with needs_local_approval fails with P12b, which names
// no code: the failure then ends the approval and its request, so the code
// the agent holds now no longer works. Neither the job, its steps nor its
// log name it.
func TestStepErrorAfterApprovalNoStaleCode(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	agentText := "server ini dikarantina (quarantined) mengikuti sumber 10.0.0.1:3306; perintah mysql.configure butuh " +
		"persetujuan root di server ini. Jalankan di server ini: sudo dbpanel agent approve 654321 (kode berlaku 30 menit lagi)"
	g.m.on("mysql.configure", func(json.RawMessage) (any, error) {
		g.m.reply("mysql.rebuildApproval", notApproved("654321"))
		return nil, &commands.LocalActionError{Msg: agentText}
	})
	id, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if j.Error != p12bMaster {
		t.Fatalf("job error = %q, want P12b", j.Error)
	}
	if msg := steps[j.CurrentStep].Message; strings.Contains(msg, "654321") {
		t.Fatalf("step message names the stale code: %q", msg)
	}
	if log := e.jobLog(id); strings.Contains(log, "654321") || !strings.Contains(log, t21+"\n") {
		t.Fatalf("job log:\n%s\nwant T21 and no stale code", log)
	}
}

// TestEndRequestSentOnce: one failed attempt sends mysql.endRebuildApproval
// once, also when a Cancel arrives while the request is out; the next
// attempt sends its own.
func TestEndRequestSentOnce(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	failingCopy(g.m)
	var id string
	var once sync.Once
	g.m.on("mysql.endRebuildApproval", func(json.RawMessage) (any, error) {
		once.Do(func() {
			if err := e.r.Cancel(id); err != nil {
				t.Errorf("Cancel during the end request: %v", err)
			}
		})
		return proto.EndRebuildApprovalResult{Ended: true}, nil
	})
	var err error
	if id, err = g.startRebuild(); err != nil {
		t.Fatal(err)
	}
	e.waitFor("the end request", func() bool { return g.m.count("mysql.endRebuildApproval") > 0 })
	e.waitIdle(id)
	if n := g.m.count("mysql.endRebuildApproval"); n != 1 {
		t.Fatalf("mysql.endRebuildApproval sent %d times for one attempt, want once", n)
	}
	log := e.jobLog(id)
	if strings.Count(log, "untuk bangun ulang ini sudah diakhiri") != 1 {
		t.Fatalf("job log ends the approval more than once:\n%s", log)
	}
	if j := storedJob(t, e, id); j.Status != store.JobFailed {
		t.Fatalf("job = %+v, want failed (the cancel came after its end)", j)
	}

	// A second attempt fails too: it sends its own request, once.
	if err := e.r.Retry(id, JobAck{Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if n := g.m.count("mysql.endRebuildApproval"); n != 2 {
		t.Fatalf("mysql.endRebuildApproval sent %d times for two attempts, want 2", n)
	}
}

// deadlineConn records the time left before the deadline of each
// mysql.endRebuildApproval it is asked (0: none) and answers it ended;
// other commands go to the agent behind it.
type deadlineConn struct {
	hub.Conn
	mu   sync.Mutex
	left []time.Duration
}

func (c *deadlineConn) Call(ctx context.Context, cmd string, params, result any) error {
	if cmd != "mysql.endRebuildApproval" {
		return c.Conn.Call(ctx, cmd, params, result)
	}
	var left time.Duration
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	c.mu.Lock()
	c.left = append(c.left, left)
	c.mu.Unlock()
	b, _ := json.Marshal(proto.EndRebuildApprovalResult{Ended: true})
	return json.Unmarshal(b, result)
}

func (c *deadlineConn) lefts() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.left...)
}

// TestCancelTimeoutBoundsEndRequest (M-5): the end request of a failed and
// of a canceled rebuild has a deadline of cancelTimeout of its own, also
// when the caller has none or a later one.
func TestCancelTimeoutBoundsEndRequest(t *testing.T) {
	within := func(t *testing.T, what string, left []time.Duration) {
		t.Helper()
		if len(left) != 1 {
			t.Fatalf("%s: %d end requests, want 1", what, len(left))
		}
		if l := left[0]; l <= 0 || l > cancelTimeout || l < cancelTimeout-5*time.Second {
			t.Fatalf("%s: end request deadline %v away, want about %v", what, l, cancelTimeout)
		}
	}
	t.Run("failed", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		failingCopy(g.m)
		dc := &deadlineConn{Conn: g.m.conn}
		e.hub.Attach(g.m.id, dc)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		within(t, "failed", dc.lefts())
	})
	t.Run("canceled", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		g.m.blockingJob("mysql.cloneFrom")
		dc := &deadlineConn{Conn: g.m.conn}
		e.hub.Attach(g.m.id, dc)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitFor("the copy job", func() bool { return g.m.startedJobs() > 0 })
		if err := e.r.Cancel(id); err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobCanceled)
		e.waitIdle(id)
		within(t, "canceled", dc.lefts())
	})
	t.Run("direct, later caller deadline", func(t *testing.T) {
		g := rebuildRig(t)
		dc := &deadlineConn{Conn: g.m.conn}
		g.e.hub.Attach(g.m.id, dc)
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		if out, _ := g.e.r.endRebuildApproval(ctx, g.m.id, ""); out != endEnded {
			t.Fatal("not ended")
		}
		within(t, "direct", dc.lefts())
	})
}

// TestCancelRebuildAwaitingApproval: a rebuild waiting for the user's
// approval (here CLONE's, before its copy) that is canceled ends root's
// approval once and logs P14.
func TestCancelRebuildAwaitingApproval(t *testing.T) {
	g := rebuildRig(t)
	e := g.e
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: g.c.id,
		TargetServerID: g.m.id, RebuildOldMaster: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobWaiting)
	e.waitIdle(id)
	if n := g.m.count("mysql.endRebuildApproval"); n != 0 {
		t.Fatalf("a waiting rebuild sent %d end requests", n)
	}
	if err := e.r.Cancel(id); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobCanceled)
	e.waitIdle(id)
	if n := g.m.count("mysql.endRebuildApproval"); n != 1 {
		t.Fatalf("mysql.endRebuildApproval sent %d times, want once", n)
	}
	if log := e.jobLog(id); !strings.Contains(log, p14+"\n") || strings.Contains(log, t21) {
		t.Fatalf("job log does not hold P14 alone:\n%s", log)
	}
	if got := roleNow(e, g.m.id); got != store.RoleQuarantined {
		t.Fatalf("role after the cancel = %s, want quarantined", got)
	}
}
