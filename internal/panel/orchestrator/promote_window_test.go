package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// sqlExec writes into the rig's store behind the panel's back.
func (g *promoteRig) sqlExec(query string, args ...any) {
	t := g.e.t
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+g.e.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// TestRepointNowReadsTheWindowUnderTheLock: "Arahkan sekarang" that passed
// its checks and waited for the target lock while a promote was sent sends
// nothing.
func TestRepointNowReadsTheWindowUnderTheLock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	if err := e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRepoint, "menunggu"); err != nil {
		t.Fatal(err)
	}
	waiting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.r.lockTargetHook = func(id int64) {
		if id != g.b.id {
			return
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(waiting)
			<-goOn
		}
	}
	done := make(chan error, 1)
	go func() { done <- e.r.RepointNow(context.Background(), g.b.id) }()
	<-waiting
	if err := e.st.SetReplicaState(g.b.id, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	id, _, release := g.sentUnanswered(t, true)
	close(release)
	if err := e.st.SetReplicaState(g.b.id, store.ReplicaNeedsRepoint, "menunggu"); err != nil {
		t.Fatal(err)
	}
	g.m.mu.Lock()
	g.m.silent, g.m.statusUUID = nil, masterUUID
	g.m.mu.Unlock()
	g.m.attach()
	g.h.set(g.m.id, replicaView(masterGTID, masterGTID))
	scriptLink(g.b, "10.0.0.3", masterUUID)
	before := g.linkCounts()
	close(goOn)
	err := <-done
	if after := g.linkCounts(); after != before {
		t.Errorf("commands %v -> %v", before, after)
	}
	if shown, ok := errors.AsType[*RepointShown](err); !ok || !strings.Contains(shown.Msg, "promote "+id+" belum selesai") {
		t.Errorf("RepointNow = %v", err)
	}
	if rep := e.replica(g.b.id); rep.State != store.ReplicaNeedsRepoint {
		t.Errorf("replica = %s", rep.State)
	}
}

// TestPromoteRecordUnreadableHoldsTheWindow: a promote job that cannot be
// read, or whose stored params cannot, is not a finished one: no repoint and
// no account command reaches the old master, and "Arahkan sekarang" says it
// could not read (P649).
func TestPromoteRecordUnreadableHoldsTheWindow(t *testing.T) {
	for name, damage := range map[string]string{
		"params": `UPDATE jobs SET params_json = '{' WHERE id = ?`,
		"job":    `UPDATE jobs SET created_at = 'x' WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			g, id := waitingDuringSentPromote(t)
			g.sqlExec(damage, id)
			before := g.linkCounts()
			err := g.e.r.RepointNow(context.Background(), g.b.id)
			g.e.r.retryRepointsOn(g.m.id)
			g.e.r.onOnline(g.b.id)
			drops := g.m.count("mysql.dropReplicaAccount")
			g.e.r.payDebtsPass(context.Background(), g.topo.ID)
			if after := g.linkCounts(); after != before {
				t.Errorf("commands (ensure, master login, replica login, repoint) %v -> %v", before, after)
			}
			if n := g.m.count("mysql.dropReplicaAccount"); n != drops {
				t.Errorf("%d drops sent to the old master", n-drops)
			}
			want := "Replika rep-b belum diarahkan: panel tidak bisa membaca catatan promote topologi ini, jadi belum pasti " +
				"master yang tercatat masih boleh diikuti; tidak ada yang dikirim. Tekan \"Arahkan sekarang\" lagi; bila " +
				"tetap begitu, penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel."
			if shown, ok := errors.AsType[*RepointShown](err); !ok || shown.Msg != want {
				t.Errorf("RepointNow = %v", err)
			}
		})
	}
}

// TestUnreadableParamsOfAFinishedPromotionHoldNothing: a promotion marked
// failed (nothing sent) is finished whatever its job's params read.
func TestUnreadableParamsOfAFinishedPromotionHoldNothing(t *testing.T) {
	g, id := waitingDuringSentPromote(t)
	g.sqlExec(`UPDATE jobs SET params_json = '{' WHERE id = ?`, id)
	g.sqlExec(`UPDATE promotions SET status = 'failed' WHERE job_id = ?`, id)
	if g.e.r.promoteUnfinished(g.topoNow()) {
		t.Error("a failed promotion holds")
	}
}

// windowActions are the operator's actions that would attach a replica of the
// rig to its master. Each prepares its replica before the promote and returns
// the action, run inside the window.
var windowActions = map[string]func(g *promoteRig) (what string, fa *fakeAgent, run func() error){
	"Buat replika": func(g *promoteRig) (string, *fakeAgent, func() error) {
		n := g.e.replicaAgent("baru", "dump")
		greenGate(g.e.t, g.e, n.id)
		return "Buat replika", n, func() error {
			_, err := g.e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: g.m.id, TargetServerID: n.id, ConfirmWipe: true})
			return err
		}
	},
	"Resync ulang": func(g *promoteRig) (string, *fakeAgent, func() error) {
		return "Resync ulang", g.b, func() error {
			g.setState(g.b, store.ReplicaFailed)
			_, err := g.e.r.StartResync(context.Background(), ResyncParams{ServerID: g.b.id})
			return err
		}
	},
	"Tambah database": func(g *promoteRig) (string, *fakeAgent, func() error) {
		g.sqlExec(`UPDATE replicas SET databases_json = '["a"]' WHERE server_id = ?`, g.b.id)
		return "Tambah database", g.b, func() error {
			g.setState(g.b, store.ReplicaReady)
			_, err := g.e.r.StartAddDatabases(context.Background(), g.b.id, []string{"b"})
			return err
		}
	},
	"Start replika, held in the report": func(g *promoteRig) (string, *fakeAgent, func() error) {
		return "Start replika", g.b, func() error {
			g.setState(g.b, store.ReplicaReady)
			v := replicaView(masterGTID, masterGTID)
			v.Snap.HeldSince = 1796000000
			g.h.set(g.b.id, v)
			_, err := g.e.r.StartReplica(context.Background(), g.b.id)
			return err
		}
	},
	"Start replika, held in the status only": func(g *promoteRig) (string, *fakeAgent, func() error) {
		return "Start replika", g.b, func() error {
			g.setState(g.b, store.ReplicaReady)
			g.b.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, HeldSince: 1796000000})
			_, err := g.e.r.StartReplica(context.Background(), g.b.id)
			return err
		}
	},
}

func (g *promoteRig) setState(fa *fakeAgent, s string) {
	g.e.t.Helper()
	if err := g.e.st.SetReplicaState(fa.id, s, ""); err != nil {
		g.e.t.Fatal(err)
	}
}

var windowCommands = []string{"mysql.ensureReplicaAccount", "mysql.startReplica", "mysql.setReplicationAccount",
	"mysql.repoint", "mysql.testSourceLogin"}

func (g *promoteRig) sentTo(fas ...*fakeAgent) (n int) {
	for _, fa := range fas {
		for _, c := range windowCommands {
			n += fa.count(c)
		}
	}
	return n
}

// TestNoAttachToAMasterBeingReplaced: in the window nothing that would
// attach a replica to the old master is started (P651).
func TestNoAttachToAMasterBeingReplaced(t *testing.T) {
	for name, prepare := range windowActions {
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			what, fa, run := prepare(g)
			id, _, release := g.sentUnanswered(t, true)
			close(release)
			g.m.mu.Lock()
			g.m.silent, g.m.statusUUID = nil, masterUUID
			g.m.mu.Unlock()
			g.m.attach()
			g.h.set(g.m.id, replicaView(masterGTID, masterGTID))
			before := g.sentTo(g.m, fa)
			jobs := g.jobCount()
			err := run()
			want := what + " tidak dijalankan: promote " + id + " belum selesai dan master topologi ini masih db-master, " +
				"master lama yang sedang digantikannya, jadi tidak ada replika yang boleh disambungkan ke master itu. " +
				"Belum ada yang diubah. Selesaikan dulu promote itu di halaman pekerjaannya (\"Ulangi dari tahap ini\", " +
				"lalu ikuti pilihan yang ditampilkan halaman itu), lalu coba lagi."
			if err == nil || err.Error() != want {
				t.Errorf("%s = %v", what, err)
			}
			if n := g.sentTo(g.m, fa); n != before {
				t.Errorf("%d commands sent", n-before)
			}
			if n := g.jobCount(); n != jobs {
				t.Errorf("%d jobs made", n-jobs)
			}
		})
	}
}

// TestNoAttachWhenPromoteRecordUnread: P652 when the record cannot be read.
func TestNoAttachWhenPromoteRecordUnread(t *testing.T) {
	g, id := waitingDuringSentPromote(t)
	g.sqlExec(`UPDATE jobs SET params_json = '{' WHERE id = ?`, id)
	g.setState(g.b, store.ReplicaFailed)
	_, err := g.e.r.StartResync(context.Background(), ResyncParams{ServerID: g.b.id})
	const want = "Resync ulang tidak dijalankan: panel tidak bisa membaca catatan promote topologi ini, jadi belum pasti " +
		"master yang tercatat masih boleh diikuti. Belum ada yang diubah. Coba lagi; bila tetap begitu, penyebabnya " +
		"tercatat di log layanan panel dan perlu ditangani administrator panel."
	if err == nil || err.Error() != want {
		t.Errorf("StartResync = %v", err)
	}
}

// TestNoRetryOfACopyJobTowardAMasterBeingReplaced: Ulangi of a copy job that
// failed before the promote.
func TestNoRetryOfACopyJobTowardAMasterBeingReplaced(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.setState(g.b, store.ReplicaFailed)
	g.m.fail("mysql.ensureReplicaAccount", "akses ditolak")
	job := e.startResync(g.b)
	e.waitJob(job, store.JobFailed)
	e.waitIdle(job)
	scriptAccounts(g.m)
	id, _, release := g.sentUnanswered(t, true)
	close(release)
	g.m.mu.Lock()
	g.m.silent = nil
	g.m.mu.Unlock()
	g.m.attach()
	g.h.set(g.m.id, replicaView(masterGTID, masterGTID))
	greenGate(t, e, g.m.id, g.b.id)
	before := g.sentTo(g.m, g.b)
	err := e.r.Retry(job, JobAck{Confirmed: true})
	if err == nil || !strings.HasPrefix(err.Error(), "Resync ulang tidak dijalankan: promote "+id+" belum selesai") {
		t.Errorf("Retry = %v", err)
	}
	if now := g.sentTo(g.m, g.b); now != before {
		t.Errorf("%d commands sent", now-before)
	}
}

// TestAttachAfterPromoteSettled: a promote failed before mysql.promote was
// sent, and one partial after the swap, hold no action back.
func TestAttachAfterPromoteSettled(t *testing.T) {
	t.Run("failed before the send", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.c.fail("mysql.waitSynced", "tidak sempat")
		id, err := e.r.StartPromote(context.Background(), g.promoteParams())
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobFailed)
		e.waitIdle(id)
		g.setState(g.b, store.ReplicaFailed)
		if _, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.b.id}); err != nil {
			t.Errorf("StartResync = %v", err)
		}
	})
	t.Run("partial after the swap", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.b.fail("mysql.repoint", "gagal")
		id, err := e.r.StartPromote(context.Background(), g.promoteParams())
		if err != nil {
			t.Fatal(err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		g.setState(g.b, store.ReplicaFailed)
		if _, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.b.id}); err != nil &&
			strings.Contains(err.Error(), "tidak dijalankan: promote") {
			t.Errorf("StartResync = %v", err)
		}
	})
}

func (g *promoteRig) jobCount() int {
	g.e.t.Helper()
	jobs, err := g.e.st.ListJobs(100)
	if err != nil {
		g.e.t.Fatal(err)
	}
	return len(jobs)
}
