package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// promoted runs a planned promotion of the rig's candidate: the master is
// then the quarantined old master.
func (g *promoteRig) promoted(t *testing.T) {
	t.Helper()
	id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id,
		AcceptUnreachable: []int64{}})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	g.e.waitJob(id, store.JobSucceeded)
}

func TestLeftoverJobStoresResultAndSendsText(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var mu sync.Mutex
	var sent []string
	e.r.d.SendText = func(_ context.Context, text string) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, text)
		return nil
	}
	ctx := context.Background()
	// Not an old master yet.
	if _, err := e.r.StartLeftover(ctx, g.m.id); err == nil {
		t.Fatal("leftover on a master accepted")
	}
	g.promoted(t)
	from := time.Date(2026, 11, 5, 9, 41, 20, 0, time.Local)
	to := from.Add(11 * time.Second)
	g.m.reply("mysql.leftover", proto.LeftoverResult{GTIDSet: masterUUID + ":121-123", Transactions: 3,
		Tables: []proto.TableTouch{{Schema: "simrs", Table: "pasien", Rows: 2}, {Schema: "simrs", Table: "kunjungan", Rows: 1}},
		From:   &from, To: &to, Binlogs: []string{"binlog.000007"}})
	// Salvage before any check is refused.
	if _, err := e.r.StartSalvage(ctx, g.m.id); err == nil || !strings.Contains(err.Error(), "Periksa data tertinggal dulu") {
		t.Fatalf("salvage before a check: %v", err)
	}
	id, err := e.r.StartLeftover(ctx, g.m.id)
	if err != nil {
		t.Fatalf("StartLeftover: %v", err)
	}
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindLeftover || len(steps) != 1 || steps[0].Name != "Periksa data tertinggal" {
		t.Fatalf("job %+v steps %+v", j, steps)
	}
	want := "Ada 3 transaksi yang tidak sampai ke master baru, menyentuh simrs.pasien (2 baris), simrs.kunjungan (1 baris), antara 09:41:20 dan 09:41:31"
	if !strings.Contains(steps[0].Message, want) {
		t.Fatalf("step message = %q", steps[0].Message)
	}
	var lp proto.LeftoverParams
	g.m.params("mysql.leftover", &lp)
	if lp.NewMaster.Host != "10.0.0.2" || lp.NewMaster.Port != 3306 || lp.NewMaster.User != replUser || lp.NewMaster.Password != replPW {
		t.Fatalf("leftover params = %+v", lp)
	}
	check, ok := LeftoverOf(g.promotion())
	if !ok || check.Transactions != 3 || check.GTIDSet != masterUUID+":121-123" || check.JobID != id || len(check.Tables) != 2 {
		t.Fatalf("stored check = %+v, %v", check, ok)
	}
	mu.Lock()
	if len(sent) != 1 || !strings.Contains(sent[0], "db-master") || !strings.Contains(sent[0], want) {
		t.Fatalf("telegram = %q", sent)
	}
	mu.Unlock()

	// Amankan extracts the checked set.
	g.m.reply("mysql.salvage", proto.SalvageFile{Name: "20261105T094500Z-1.sql", Size: 2048,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(7 * 24 * time.Hour)})
	id, err = e.r.StartSalvage(ctx, g.m.id)
	if err != nil {
		t.Fatalf("StartSalvage: %v", err)
	}
	j, steps = e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindSalvage || !strings.Contains(steps[0].Message, "20261105T094500Z-1.sql") {
		t.Fatalf("salvage job %+v steps %+v", j, steps)
	}
	var sp proto.SalvageParams
	g.m.params("mysql.salvage", &sp)
	if sp.GTIDSet != masterUUID+":121-123" {
		t.Fatalf("salvage params = %+v", sp)
	}
}

// TestLeftoverUnsavedShownWhole: the agent's answer that Periksa's result
// cannot be stored (mysql.AdviceTexts) fails the Periksa job, labelled as
// the agent's words and whole.
func TestLeftoverUnsavedShownWhole(t *testing.T) {
	var text string
	for _, a := range mysql.AdviceTexts() {
		if strings.HasPrefix(a, "hasil Periksa data tertinggal tidak bisa disimpan") {
			text = a
		}
	}
	if text == "" {
		t.Fatal("the leftover-not-stored text is not among mysql.AdviceTexts")
	}
	g := newPromoteRig(t)
	g.promoted(t)
	g.m.on("mysql.leftover", func(json.RawMessage) (any, error) { return nil, errors.New(text) })
	id, err := g.e.r.StartLeftover(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	j, steps := g.e.waitJob(id, store.JobFailed)
	want := labelled(steps[j.CurrentStep].Name, "db-master", text)
	if j.Error != want || steps[j.CurrentStep].Message != want {
		t.Errorf("job error %q\nstep message %q\nwant %q", j.Error, steps[j.CurrentStep].Message, want)
	}
}

func TestSalvageRefusedWithoutLeftover(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.promoted(t)
	g.m.reply("mysql.leftover", proto.LeftoverResult{})
	id, err := e.r.StartLeftover(context.Background(), g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	_, steps := e.waitJob(id, store.JobSucceeded)
	if steps[0].Message != "Tidak ada data tertinggal" {
		t.Fatalf("step message = %q", steps[0].Message)
	}
	if _, err := e.r.StartSalvage(context.Background(), g.m.id); err == nil || !strings.Contains(err.Error(), "tidak menemukan data tertinggal") {
		t.Fatalf("salvage without leftover: %v", err)
	}
}

func TestSalvageDirectCallsValidateName(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	ctx := context.Background()
	for _, name := range []string{"../etc/passwd", "20261105T094500Z-1.sql/..", "x.sql", ""} {
		if _, err := e.r.SalvageRead(ctx, g.m.id, name, 0); err == nil {
			t.Errorf("SalvageRead(%q) accepted", name)
		}
		if err := e.r.SalvageDelete(ctx, g.m.id, name); err == nil {
			t.Errorf("SalvageDelete(%q) accepted", name)
		}
	}
	if n := g.m.count("mysql.salvageRead") + g.m.count("mysql.salvageDelete"); n != 0 {
		t.Fatalf("%d calls reached the agent", n)
	}
	g.m.reply("mysql.salvageRead", proto.SalvageReadResult{Data: []byte("-- sql"), EOF: true, Size: 6})
	res, err := e.r.SalvageRead(ctx, g.m.id, "20261105T094500Z-1.sql", 0)
	if err != nil || string(res.Data) != "-- sql" || !res.EOF {
		t.Fatalf("SalvageRead = %+v, %v", res, err)
	}
	g.m.reply("mysql.connections", proto.ConnectionsResult{Rows: []proto.ConnectionRow{{Host: "10.0.0.9", User: "app", DB: "simrs", Count: 4}}})
	c, err := e.r.Connections(ctx, g.m.id)
	if err != nil || len(c.Rows) != 1 || c.Rows[0].Count != 4 {
		t.Fatalf("Connections = %+v, %v", c, err)
	}
}

// An agent that does not know a salvage command answers ErrAgentOutdated,
// whose text is the panel's own sentence, still shown as it is by a job.
func TestSalvageOldAgentIsErrAgentOutdated(t *testing.T) {
	g := newPromoteRig(t)
	g.m.oldAgent("mysql.salvageList")
	_, err := g.e.r.SalvageList(context.Background(), g.m.id)
	if !errors.Is(err, ErrAgentOutdated) || !strings.Contains(err.Error(), "versi lama") {
		t.Fatalf("SalvageList on an old agent: %v", err)
	}
	var se stepError
	if !errors.As(err, &se) {
		t.Fatalf("not a stepError: %T", err)
	}
}

// The job log lines after a failed or canceled rebuild of an old master
// (spec 5.11 T21, T21b), for the rig's old master db-master.
const (
	t21 = `Persetujuan root di server db-master untuk bangun ulang ini sudah diakhiri. Untuk mengulang: tekan "Ulangi dari tahap ini", lalu jalankan di server itu perintah approve dengan kode yang ditampilkan.`
	// p14 replaces T21 on the cancel path (ruling R47): a canceled job has
	// no "Ulangi dari tahap ini".
	p14  = `Persetujuan root di server db-master untuk bangun ulang ini sudah diakhiri. Untuk mengulang: buka form "Bangun ulang sebagai replika" pada master lama itu, klik "Periksa lagi", lalu jalankan di server itu perintah approve dengan kode yang ditampilkan.`
	t21b = `Persetujuan root di server db-master mungkin masih berlaku sampai 24 jam sejak disetujui. Bila bangun ulang tidak dilanjutkan, akhiri di server itu: sudo dbpanel agent approve batal`
)

// failingCopy scripts fa's CLONE as a job that fails.
func failingCopy(fa *fakeAgent) {
	fa.job("mysql.cloneFrom", func(*jobs.Job, json.RawMessage) (any, error) {
		return nil, errors.New("CLONE gagal: koneksi ke donor terputus")
	})
}

// endSeen is the status of a job when its old master's agent was asked
// to end the approval.
type endSeen struct {
	status atomic.Value // string
}

// endApprovalSeenWhile scripts fa's mysql.endRebuildApproval to answer
// Ended and records the status of fa's create_replica job then.
func endApprovalSeenWhile(e *env, fa *fakeAgent) *endSeen {
	seen := &endSeen{}
	fa.on("mysql.endRebuildApproval", func(json.RawMessage) (any, error) {
		all, err := e.st.ListJobs(0)
		if err != nil {
			e.t.Errorf("list jobs: %v", err)
		}
		for _, j := range all {
			if j.ServerID == fa.id && j.Kind == KindCreateReplica { // newest first
				seen.status.Store(j.Status)
				break
			}
		}
		return proto.EndRebuildApprovalResult{Ended: true}, nil
	})
	return seen
}

// TestRebuildFailureEndsApproval (R-203): a rebuild of an old master that
// fails asks its agent to end root's approval after the panel's own
// clean-up, before the job is marked failed (a Retry cannot start under
// it), and logs T21: at the copy step (no clean-up there) and at the
// connect step (stopReplica first).
func TestRebuildFailureEndsApproval(t *testing.T) {
	for _, c := range []struct {
		name   string
		script func(fa *fakeAgent)
		tail   []string
	}{
		{"copy", failingCopy, []string{"mysql.cloneFrom", "mysql.endRebuildApproval"}},
		{"connect", func(fa *fakeAgent) {
			fa.fail("mysql.configureReplication", "CHANGE REPLICATION SOURCE gagal")
		}, []string{"mysql.configureReplication", "mysql.stopReplica", "mysql.endRebuildApproval"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			c.script(g.m)
			seen := endApprovalSeenWhile(e, g.m)
			id, err := g.startRebuild()
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobFailed)
			e.waitIdle(id)
			cmds := g.m.cmds(0)
			if len(cmds) < len(c.tail) || !slices.Equal(cmds[len(cmds)-len(c.tail):], c.tail) {
				t.Fatalf("old master commands end %v, want %v", cmds, c.tail)
			}
			if n := g.m.count("mysql.endRebuildApproval"); n != 1 {
				t.Errorf("mysql.endRebuildApproval sent %d times, want once", n)
			}
			if got, _ := seen.status.Load().(string); got != store.JobRunning {
				t.Errorf("job status when the approval was ended = %q, want %s", got, store.JobRunning)
			}
			if log := e.jobLog(id); !strings.Contains(log, t21+"\n") {
				t.Errorf("job log does not hold T21:\n%s", log)
			}
		})
	}
}

// TestRebuildCancelEndsApproval (R-203): a canceled rebuild of an old
// master asks its agent to end root's approval after the panel's own
// clean-up (job.cancel during the copy; stopReplica and resetReplica
// after the connect step), before the job is marked canceled, and logs
// P14 (a canceled job has no "Ulangi dari tahap ini", ruling R47).
func TestRebuildCancelEndsApproval(t *testing.T) {
	t.Run("copy", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		g.m.blockingJob("mysql.cloneFrom")
		seen := endApprovalSeenWhile(e, g.m)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		e.waitFor("the copy job", func() bool { return g.m.startedJobs() > 0 })
		mark := g.m.mark()
		if err := e.r.Cancel(id); err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobCanceled)
		wantCmds(t, "old master", g.m.cmds(mark), []string{"job.cancel", "mysql.endRebuildApproval"})
		if got, _ := seen.status.Load().(string); got == "" || got == store.JobCanceled {
			t.Errorf("job status when the approval was ended = %q, want it not yet canceled", got)
		}
		if log := e.jobLog(id); !strings.Contains(log, p14+"\n") || strings.Contains(log, t21) {
			t.Errorf("job log does not hold P14 alone:\n%s", log)
		}
	})
	t.Run("connect", func(t *testing.T) {
		g := rebuildRig(t)
		e := g.e
		g.m.reply("mysql.resetReplica", nil)
		connecting, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		g.m.on("mysql.configureReplication", func(json.RawMessage) (any, error) {
			once.Do(func() { close(connecting) })
			<-release
			return nil, errors.New("dibatalkan")
		})
		seen := endApprovalSeenWhile(e, g.m)
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		<-connecting
		mark := g.m.mark()
		if err := e.r.Cancel(id); err != nil {
			t.Fatal(err)
		}
		close(release)
		e.waitJob(id, store.JobCanceled)
		wantCmds(t, "old master", g.m.cmds(mark), []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.endRebuildApproval"})
		if got, _ := seen.status.Load().(string); got == "" || got == store.JobCanceled {
			t.Errorf("job status when the approval was ended = %q, want it not yet canceled", got)
		}
		if log := e.jobLog(id); !strings.Contains(log, p14+"\n") || strings.Contains(log, t21) {
			t.Errorf("job log does not hold P14 alone:\n%s", log)
		}
	})
}

// TestEndApprovalTexts: the job log line follows the agent's answer only:
// ended → T21; an agent without the command (unknown_command), one whose
// answer never comes, or one that does not say ended → T21b. An unknown
// command here does not mark the agent as needing an upgrade.
func TestEndApprovalTexts(t *testing.T) {
	for _, c := range []struct {
		name   string
		script func(fa *fakeAgent)
		want   string
	}{
		{"ended", func(*fakeAgent) {}, t21},
		{"unknown command", func(fa *fakeAgent) { fa.oldAgent("mysql.endRebuildApproval") }, t21b},
		{"no answer", func(fa *fakeAgent) {
			fa.mu.Lock()
			fa.dropReply = map[string]bool{"mysql.endRebuildApproval": true}
			fa.mu.Unlock()
		}, t21b},
		{"not ended", func(fa *fakeAgent) { fa.reply("mysql.endRebuildApproval", proto.EndRebuildApprovalResult{}) }, t21b},
		{"error", func(fa *fakeAgent) { fa.fail("mysql.endRebuildApproval", "berkas tidak bisa dihapus") }, t21b},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			failingCopy(g.m)
			c.script(g.m)
			id, err := g.startRebuild()
			if err != nil {
				t.Fatal(err)
			}
			e.waitJob(id, store.JobFailed)
			e.waitIdle(id)
			log := e.jobLog(id)
			other := t21b
			if c.want == t21b {
				other = t21
			}
			if !strings.Contains(log, c.want+"\n") || strings.Contains(log, other) || strings.Contains(log, p14) {
				t.Errorf("job log:\n%s\nwant the line %q only", log, c.want)
			}
			if ids := e.alerts.needsUpgrade(); len(ids) != 0 {
				t.Errorf("AgentNeedsUpgrade(%v) after mysql.endRebuildApproval, want none", ids)
			}
		})
	}
	// The cancel path: P14 when ended (ruling R47), T21b otherwise.
	for _, c := range []struct {
		name   string
		script func(fa *fakeAgent)
		want   string
	}{
		{"canceled, ended", func(*fakeAgent) {}, p14},
		{"canceled, unknown command", func(fa *fakeAgent) { fa.oldAgent("mysql.endRebuildApproval") }, t21b},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := rebuildRig(t)
			e := g.e
			g.m.blockingJob("mysql.cloneFrom")
			c.script(g.m)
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
			log := e.jobLog(id)
			for _, other := range []string{t21, p14, t21b} {
				if other != c.want && strings.Contains(log, other) {
					t.Errorf("job log holds %q:\n%s", other, log)
				}
			}
			if !strings.Contains(log, c.want+"\n") {
				t.Errorf("job log:\n%s\nwant the line %q", log, c.want)
			}
			if ids := e.alerts.needsUpgrade(); len(ids) != 0 {
				t.Errorf("AgentNeedsUpgrade(%v) after mysql.endRebuildApproval, want none", ids)
			}
		})
	}
	// A silent agent: the request ends at cancelTimeout, or at the
	// caller's earlier deadline.
	g := rebuildRig(t)
	g.m.mu.Lock()
	g.m.silent = map[string]bool{"mysql.endRebuildApproval": true}
	g.m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if out, _ := g.e.r.endRebuildApproval(ctx, g.m.id, ""); out == endEnded {
		t.Error("a silent agent counted as ended")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("silent agent took %v", took)
	}
}

// TestOrdinaryReplicaFailureSendsNoEndApproval: only a rebuild of an old
// master whose quarantine has not ended asks for the end of an approval:
// not a failed or canceled Buat replika, and not a rebuild that failed
// after its agent ended the quarantine.
func TestOrdinaryReplicaFailureSendsNoEndApproval(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "clone")
	failingCopy(r)
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id,
		ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)

	r2 := e.replicaAgent("replica2", "clone")
	r2.blockingJob("mysql.cloneFrom")
	id2, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r2.id,
		ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor("the copy job", func() bool { return r2.startedJobs() > 0 })
	if err := e.r.Cancel(id2); err != nil {
		t.Fatal(err)
	}
	e.waitJob(id2, store.JobCanceled)

	g := rebuildRig(t)
	g.m.fail("mysql.startReplica", "START REPLICA gagal")
	id3, err := g.startRebuild()
	if err != nil {
		t.Fatal(err)
	}
	g.e.waitJob(id3, store.JobFailed)
	g.e.waitIdle(id3)
	for _, fa := range []*fakeAgent{r, r2, g.m} {
		if n := fa.count("mysql.endRebuildApproval"); n != 0 {
			t.Errorf("%s: mysql.endRebuildApproval sent %d times, want none", fa.name, n)
		}
	}
	for _, j := range []struct {
		e  *env
		id string
	}{{e, id}, {e, id2}, {g.e, id3}} {
		if log := j.e.jobLog(j.id); strings.Contains(log, "Persetujuan root") {
			t.Errorf("job %s logged an approval line:\n%s", j.id, log)
		}
	}
}
