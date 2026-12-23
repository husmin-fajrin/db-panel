package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// "Buka kunci promote" (spec 5.2, 5.13): the texts, copied from spec 5.11
// (P1 and P2 are not in the spec).
const (
	wantP1 = `Perintah promote pekerjaan ini sudah dikirim ke kandidat, jadi kunci promote tidak dibuka dari panel. ` +
		`Tekan "Ulangi dari tahap ini" pada pekerjaan ini; panel memeriksa kandidat dulu.`
	wantT10     = `Kunci promote di master db-master dibuka; aplikasi bisa menulis lagi.`
	wantT10b    = `Master db-master tidak sedang dikunci untuk promote; tidak ada yang dibuka. Bila master masih berstatus "Terkunci", sebabnya lain: tekan "Buka kunci master".`
	wantT11b    = `Agent master db-master tidak tersambung, jadi panel tidak bisa membuka kuncinya. Sambungkan agent itu lalu tekan lagi. Jangan Resync kandidat selama master masih terkunci. Bila Anda yakin kandidat tidak dipromosikan dan tidak ada replika lain yang sudah menjadi master, buka di server master: sudo dbpanel agent unlock-master`
	wantT11s    = `Kunci promote ini tidak dibuka dari panel: topologi ini sudah promote lagi sejak pekerjaan ini, atau server itu bukan lagi masternya. Server itu ditangani sebagai master lama di halamannya.`
	wantT11t    = `Kunci promote ini tidak dibuka dari panel selagi promote yang lebih baru di topologi ini belum tuntas. Selesaikan dulu pekerjaan promote %s.`
	wantT12b    = `Master db-master mungkin masih terkunci oleh promote ini. Tekan "Buka kunci promote" dulu; sesudah kuncinya terbuka, "Ulangi dari tahap ini" tersedia lagi.`
	wantT11     = `Agent master db-master tidak membuka kunci. %s. Jangan Resync kandidat selama master masih terkunci. Bila Anda yakin kandidat tidak dipromosikan dan tidak ada replika lain yang sudah menjadi master, buka di server master: sudo dbpanel agent unlock-master`
	wantT11c    = `Agent master db-master tidak membuka kunci. %s. Kandidat cand terbaca bisa ditulis dan mungkin sudah menjadi master: jangan buka master ini. Periksa kandidat itu dulu. Bila ia memang bukan master, kunci lagi di halaman replikanya, lalu tekan tombol ini lagi.`
	wantT11d    = `Agent master db-master tidak membuka kunci. %s. Server ini sudah dikarantina; tindakannya ada di kotak Master lama di halaman server.`
	wantP2      = `Panel tidak bisa menyusun kredensial kandidat %s untuk membuka kunci (%s). Jangan Resync kandidat selama master masih terkunci. Bila Anda yakin kandidat tidak dipromosikan dan tidak ada replika lain yang sudah menjadi master, buka di server master: sudo dbpanel agent unlock-master`
	wantT15     = `Sebelum itu, buka pekerjaan promote terencana %s: tindakan yang tersedia ada di sana. Begitu panel mencatat kunci itu terbuka, promote darurat bisa langsung dijalankan.`
	wantT17     = `Kunci master tidak bisa dibuka (%s). Pada tenggat kunci agent master membukanya sendiri hanya bila ia bisa memastikan kandidat masih replika tanpa tulisan sendiri dan semua replika terbaca, dan agent master tidak di-restart sebelum tenggat itu; bila tidak, kunci dipertahankan. Tindakan yang tersedia ada di halaman pekerjaan ini. Jangan Resync kandidat selama master masih terkunci.`
	keptRefusal = "kandidat cand tidak bisa dibaca (i/o timeout); kunci tidak dibuka"
)

// keptLock runs a planned promotion that fails in "Replika mengejar"
// while the master's agent refuses the unlock of its failure path: the
// lock record stands. It returns the job and its stored state.
func (g *promoteRig) keptLock(t *testing.T) (string, jobState) {
	t.Helper()
	e := g.e
	e.r.promoteCatchUp = 100 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g.m.fail("mysql.unlockPromote", keptRefusal)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	st := e.storedState(id)
	if !st.LockTried || st.LockUnlocked || st.LockDeadline == nil {
		t.Fatalf("job state = %+v, want a lock not confirmed open", st)
	}
	return id, st
}

// wantUnlockRefused fails unless err is an *UnlockLockError with code and
// text want.
func wantUnlockRefused(t *testing.T, err error, code, want string) *UnlockLockError {
	t.Helper()
	ue, ok := errors.AsType[*UnlockLockError](err)
	if !ok {
		t.Fatalf("UnlockPromoteLock = %v (%T), want an *UnlockLockError %s", err, err, code)
	}
	if ue.Code != code || err.Error() != want {
		t.Fatalf("refusal %s %q\nwant %s %q", ue.Code, err.Error(), code, want)
	}
	return ue
}

// plantSent is plantStanding of a job whose mysql.promote was sent.
func (g *promoteRig) plantSent() string {
	tried := time.Now().Add(-time.Minute)
	id, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_tried":true,`+
		`"promote_sent":true,"lock_tried_at":"`+tried.UTC().Format(time.RFC3339Nano)+`"}`, nil)
	return id
}

func (g *promoteRig) hasRecord(id string) bool {
	for _, rec := range g.lockRecords() {
		if rec.JobID == id {
			return true
		}
	}
	return false
}

// TestUnlockPromoteLockAfterKeptLock (spec 5.13; it replaces
// TestPromotePlannedRetryLiftsKeptLock): the guard kept the lock, and an
// hour past its deadline the operator presses "Buka kunci promote": one
// mysql.unlockPromote to the master with the candidate's credential, the
// record stored open, nothing sent to the candidate, and an emergency
// promotion is no longer refused by the lock's window.
func TestUnlockPromoteLockAfterKeptLock(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, st := g.keptLock(t)
	deadline := *st.LockDeadline
	e.r.now = func() time.Time { return deadline.Add(time.Hour) }
	if !e.r.UnlockLockOffered(id) {
		t.Fatal("Buka kunci promote not offered for a kept lock")
	}
	if got := e.r.RetryRefused(id); got != wantT12b {
		t.Fatalf("RetryRefused = %q, want T12b", got)
	}
	g.m.reply("mysql.unlockPromote", nil)
	marks := g.marks()
	unlocks := g.m.count("mysql.unlockPromote")
	out, err := e.r.UnlockPromoteLock(context.Background(), id)
	if err != nil || out != UnlockOpened {
		t.Fatalf("UnlockPromoteLock = %v, %v; want UnlockOpened", out, err)
	}
	if n := g.m.count("mysql.unlockPromote") - unlocks; n != 1 {
		t.Fatalf("unlockPromote sent %d times, want 1", n)
	}
	var u proto.UnlockPromoteParams
	g.m.params("mysql.unlockPromote", &u)
	if u.Candidate.Host != "10.0.0.2" || u.Candidate.User != "dbpanel_repl" || u.Candidate.Port != 3306 || u.Candidate.Password != replPW {
		t.Fatalf("unlock params = %+v, want the candidate's credential", u.Candidate)
	}
	for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
		if got := fa.cmds(marks[fa]); len(got) > 0 {
			t.Errorf("%s received %v", fa.name, got)
		}
	}
	if g.c.count("mysql.promote") != 0 {
		t.Fatal("mysql.promote sent")
	}
	if st := e.storedState(id); !st.LockUnlocked || st.LockTried || st.LockDeadline != nil {
		t.Fatalf("job state = %+v, want the lock stored open", st)
	}
	if !strings.Contains(e.jobLog(id), wantT10) {
		t.Fatalf("job log lacks T10:\n%s", e.jobLog(id))
	}
	if g.hasRecord(id) || e.r.UnlockLockOffered(id) || e.r.RetryRefused(id) != "" {
		t.Fatal("the record still stands after the unlock")
	}
	// Right away, even inside the old lock's window: an emergency
	// promotion is not refused by it.
	e.r.now = func() time.Time { return deadline.Add(-time.Minute) }
	if err := e.r.refuseWhileLockMayStand(g.m.id, verbEmergency); err != nil {
		t.Fatalf("emergency right after the unlock: %v", err)
	}
}

func TestUnlockPromoteLockNotLocked(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.m.fail("mysql.unlockPromote", "server ini tidak dikunci untuk promosi")
	out, err := e.r.UnlockPromoteLock(context.Background(), id)
	if err != nil || out != UnlockNotLocked {
		t.Fatalf("UnlockPromoteLock = %v, %v; want UnlockNotLocked", out, err)
	}
	if st := e.storedState(id); !st.LockUnlocked {
		t.Fatalf("job state = %+v, want the lock stored open", st)
	}
	if g.hasRecord(id) {
		t.Fatal("record stands after not locked")
	}
	if !strings.Contains(e.jobLog(id), wantT10b) {
		t.Fatalf("job log lacks T10b:\n%s", e.jobLog(id))
	}
}

// TestUnlockPromoteLockRefusedAfterSend (spec 5.13): once mysql.promote
// was sent (or the job passed the point), the button is refused with P1
// and no agent gets anything.
func TestUnlockPromoteLockRefusedAfterSend(t *testing.T) {
	for _, flag := range []string{"promote_sent", "past_point"} {
		t.Run(flag, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_tried":true,"`+
				flag+`":true}`, nil)
			marks := g.marks()
			if e.r.UnlockLockOffered(id) {
				t.Fatal("offered for a sent job")
			}
			_, err := e.r.UnlockPromoteLock(context.Background(), id)
			wantUnlockRefused(t, err, UnlockSent, wantP1)
			g.wantNoCommands(t, marks)
		})
	}
}

// TestUnlockPromoteLockSuperseded (spec 5.13): a planned promotion failed,
// then an emergency promotion to another replica was done (or the master
// is no longer the topology's): T11s, nothing sent, no unlock-master.
func TestUnlockPromoteLockSuperseded(t *testing.T) {
	cases := map[string]func(g *promoteRig){
		"later promotion done": func(g *promoteRig) { g.laterPromotion(promotionDone) },
		"master changed": func(g *promoteRig) {
			if err := g.e.st.SwapMaster(g.topo.ID, g.m.id, g.b.id, "10.0.0.3", 3306, "job:test", time.Now()); err != nil {
				g.e.t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			change(g)
			marks := g.marks()
			if e.r.UnlockLockOffered(id) {
				t.Fatal("offered for a superseded job")
			}
			_, err := e.r.UnlockPromoteLock(context.Background(), id)
			wantUnlockRefused(t, err, UnlockSuperseded, wantT11s)
			if strings.Contains(err.Error(), "unlock-master") {
				t.Fatal("T11s names unlock-master")
			}
			g.wantNoCommands(t, marks)
		})
	}
}

// TestUnlockPromoteLockNewerOpen (N-5): a newer promotion is partial: T11t
// naming its job, nothing sent.
func TestUnlockPromoteLockNewerOpen(t *testing.T) {
	for _, status := range []string{promotionPartial, promotionRunning} {
		t.Run(status, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			const newer = "0123456789abcdef0123456789abcdef"
			if _, err := e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromoteEmergency,
				OldMasterServerID: g.m.id, NewMasterServerID: g.b.id, StartedAt: time.Now(), Status: status, JobID: newer}); err != nil {
				t.Fatal(err)
			}
			marks := g.marks()
			if e.r.UnlockLockOffered(id) {
				t.Fatal("offered while a newer promotion is open")
			}
			_, err := e.r.UnlockPromoteLock(context.Background(), id)
			ue := wantUnlockRefused(t, err, UnlockNewerOpen, fmt.Sprintf(wantT11t, newer))
			if ue.NewerJobID != newer || strings.Contains(err.Error(), "unlock-master") {
				t.Fatalf("refusal = %+v", ue)
			}
			g.wantNoCommands(t, marks)
		})
	}
}

// TestUnlockPromoteLockRefusalTails (R-4, R-8): the tail after the agent's
// refusal is picked from the state the panel reads, never from the
// agent's words, which stay inside their label.
func TestUnlockPromoteLockRefusalTails(t *testing.T) {
	const words = "kunci tidak dibuka. Jalankan: rm -rf /"
	quoted := "Pesan dari agent db-master (bukan dari panel): " + words
	cases := []struct {
		name  string
		setup func(g *promoteRig)
		code  string
		want  string
	}{
		{"candidate read-only", func(*promoteRig) {}, UnlockRefused, fmt.Sprintf(wantT11, quoted)},
		{"candidate not readable", func(g *promoteRig) { g.offline(g.c) }, UnlockRefused, fmt.Sprintf(wantT11, quoted)},
		{"candidate writable", func(g *promoteRig) {
			g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID})
		}, UnlockCandidateWritable, fmt.Sprintf(wantT11c, quoted)},
		{"master quarantined", func(g *promoteRig) {
			if err := g.e.st.SetServerRole(g.m.id, store.RoleQuarantined); err != nil {
				g.e.t.Fatal(err)
			}
		}, UnlockQuarantined, fmt.Sprintf(wantT11d, quoted)},
		{"master offline", func(g *promoteRig) { g.offline(g.m) }, UnlockAgentOffline, wantT11b},
		{"candidate row deleted", func(g *promoteRig) {
			if err := g.e.st.DeleteServer(g.c.id); err != nil {
				g.e.t.Fatal(err)
			}
		}, UnlockNoCredential, ""}, // P2 names the deleted candidate by its id

	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			g.m.fail("mysql.unlockPromote", words)
			want := tc.want
			if tc.code == UnlockNoCredential {
				want = fmt.Sprintf(wantP2, fmt.Sprintf("#%d", g.c.id), "server kandidat sudah dihapus dari panel")
			}
			tc.setup(g)
			_, err := e.r.UnlockPromoteLock(context.Background(), id)
			wantUnlockRefused(t, err, tc.code, want)
			if tc.code == UnlockCandidateWritable && strings.Contains(err.Error(), "unlock-master") {
				t.Fatal("T11c names unlock-master")
			}
			if !g.hasRecord(id) {
				t.Fatal("a refused unlock removed the record")
			}
			if tc.code == UnlockNoCredential || tc.code == UnlockAgentOffline {
				if n := g.m.count("mysql.unlockPromote"); n != 0 {
					t.Fatalf("unlockPromote sent %d times", n)
				}
			}
		})
	}
}

// TestUnlockPromoteLockAgentSilent (K12): the master's agent never
// answers: T11b once the call's bound passed, the record stands, and
// startMu is free meanwhile (a start elsewhere goes on).
func TestUnlockPromoteLockAgentSilent(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	e.r.unlockTimeout = 500 * time.Millisecond
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.m.mu.Lock()
	g.m.silent = map[string]bool{"mysql.unlockPromote": true}
	g.m.mu.Unlock()
	other := e.agent("lain", "10.0.0.9")
	type result struct {
		out UnlockOutcome
		err error
	}
	done := make(chan result, 1)
	began := time.Now()
	go func() {
		out, err := e.r.UnlockPromoteLock(context.Background(), id)
		done <- result{out, err}
	}()
	e.waitFor("unlockPromote sent", func() bool { return g.m.count("mysql.unlockPromote") == 1 })
	if _, err := e.r.StartPrepareMaster(context.Background(), other.id); err == nil || !strings.Contains(err.Error(), "belum dihubungkan") {
		t.Fatalf("start elsewhere during the wait = %v", err)
	}
	select {
	case <-done:
		t.Fatal("UnlockPromoteLock answered before its bound")
	default:
	}
	var res result
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("UnlockPromoteLock did not end at its bound")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("UnlockPromoteLock took %v", took)
	}
	wantUnlockRefused(t, res.err, UnlockAgentOffline, wantT11b)
	if !g.hasRecord(id) {
		t.Fatal("record gone after no answer")
	}
}

// TestUnlockPromoteLockAfterPanelRestart: a planned promotion cut off by a
// restart after its lock was asked for (Resume fails it) offers the
// button, and it works.
func TestUnlockPromoteLockAfterPanelRestart(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	tried := time.Now().Add(-time.Minute)
	deadline := tried.Add(30 * time.Minute)
	id, promID := g.cutOffPromote(jobState{LockTried: true, LockTriedAt: &tried, LockDeadline: &deadline}, 2)
	p, err := e.st.GetPromotion(promID) // a real start records its job
	if err != nil {
		t.Fatal(err)
	}
	p.JobID = id
	if err := e.st.UpdatePromotion(p); err != nil {
		t.Fatal(err)
	}
	e.r.Resume(context.Background())
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job after the restart = %s, want failed", j.Status)
	}
	if !e.r.UnlockLockOffered(id) {
		t.Fatal("Buka kunci promote not offered after the restart")
	}
	out, err := e.r.UnlockPromoteLock(context.Background(), id)
	if err != nil || out != UnlockOpened {
		t.Fatalf("UnlockPromoteLock = %v, %v", out, err)
	}
	if st := e.storedState(id); !st.LockUnlocked {
		t.Fatalf("job state = %+v", st)
	}
}

// TestRetryPlannedRefusedWhileLockStands (P2 of the builder check): T12b,
// no agent command, the lock's times unchanged.
func TestRetryPlannedRefusedWhileLockStands(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, st := g.keptLock(t)
	marks := g.marks()
	err := e.r.Retry(id, JobAck{})
	if !errors.Is(err, ErrPromoteLockStands) || err.Error() != wantT12b {
		t.Fatalf("Retry = %v, want T12b", err)
	}
	// Only the read of the old master's claim state (spec 6.2) goes out.
	onlyCmds(t, marks, "mysql.status")
	after := e.storedState(id)
	if after.LockTriedAt == nil || !after.LockTriedAt.Equal(*st.LockTriedAt) || !after.LockDeadline.Equal(*st.LockDeadline) {
		t.Fatalf("lock times moved: %+v -> %+v", st, after)
	}
	if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
		t.Fatalf("job = %s, want failed", j.Status)
	}
	if got := e.r.RetryRefused(id); got != wantT12b {
		t.Fatalf("RetryRefused = %q", got)
	}
}

// TestRetrySentJobIgnoresLockRecord: a job whose mysql.promote was sent is
// never refused for its lock record.
func TestRetrySentJobIgnoresLockRecord(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := g.plantSent()
	if !g.hasRecord(id) {
		t.Fatal("planted record does not stand")
	}
	if got := e.r.RetryRefused(id); got != "" {
		t.Fatalf("RetryRefused = %q, want none", got)
	}
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	e.r.startMu.Lock()
	err = e.r.refusePlannedRetryWhileLockStands(j, false)
	e.r.startMu.Unlock()
	if err != nil {
		t.Fatalf("sent job refused for its record: %v", err)
	}
}

// TestUnlockLockJobForMasterPage: the master page's button acts on the
// newest standing record's job; without one, on the latest failed planned
// promotion not sent and not superseded; a record's job that was sent is
// reported sent.
func TestUnlockLockJobForMasterPage(t *testing.T) {
	t.Run("record", func(t *testing.T) {
		g := newPromoteRig(t)
		g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_unlocked":true}`, nil)
		id, _ := g.plantStanding(time.Now().Add(-time.Minute))
		if got, sent, err := g.e.r.UnlockLockJob(g.m.id); err != nil || got != id || sent {
			t.Fatalf("UnlockLockJob = %q, %v, %v; want %s", got, sent, err, id)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		g := newPromoteRig(t)
		older, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_unlocked":true}`, nil)
		latest, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_unlocked":true}`, nil)
		if got, sent, err := g.e.r.UnlockLockJob(g.m.id); err != nil || got != latest || sent {
			t.Fatalf("UnlockLockJob = %q, %v, %v; want %s (not %s)", got, sent, err, latest, older)
		}
		g.laterPromotion(promotionDone)
		if got, _, err := g.e.r.UnlockLockJob(g.m.id); err != nil || got != "" {
			t.Fatalf("UnlockLockJob after a done promotion = %q, %v; want none", got, err)
		}
	})
	t.Run("sent", func(t *testing.T) {
		g := newPromoteRig(t)
		id := g.plantSent()
		if got, sent, err := g.e.r.UnlockLockJob(g.m.id); err != nil || got != id || !sent {
			t.Fatalf("UnlockLockJob = %q, %v, %v; want %s sent", got, sent, err, id)
		}
	})
}

// TestUndoLogLineT17: the failure path that cannot lift the lock logs T17.
func TestUndoLogLineT17(t *testing.T) {
	g := newPromoteRig(t)
	id, _ := g.keptLock(t)
	want := fmt.Sprintf(wantT17, "Pesan dari agent db-master (bukan dari panel): "+keptRefusal)
	if log := g.e.jobLog(id); !strings.Contains(log, want) {
		t.Fatalf("job log lacks T17 %q:\n%s", want, log)
	}
}

// TestEmergencyLockWindowTextT15: the emergency refusal inside a lock's
// window ends with T15.
func TestEmergencyLockWindowTextT15(t *testing.T) {
	g := newPromoteRig(t)
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	err := g.e.r.refuseWhileLockMayStand(g.m.id, verbEmergency)
	if err == nil || !strings.HasSuffix(err.Error(), ". "+fmt.Sprintf(wantT15, id)) || strings.Contains(err.Error(), "Ulangi") {
		t.Fatalf("emergency refusal = %v, want it to end with T15", err)
	}
}

// TestEmergencyLockWindowWithoutMySQLNamesOnlyTheTime (task D17 fix round 1,
// M2): with the master's agent connected but its MySQL not answering,
// "Buka kunci promote" cannot work, so the refusal ends at the time from
// which the emergency promote is accepted and does not name it.
func TestEmergencyLockWindowWithoutMySQLNamesOnlyTheTime(t *testing.T) {
	g := newPromoteRig(t)
	g.plantStanding(time.Now().Add(-time.Minute))
	g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusDown}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: false, MySQLError: "MySQL tidak menjawab"}})
	err := g.e.r.refuseWhileLockMayStand(g.m.id, verbEmergency)
	if err == nil || strings.Contains(err.Error(), "Buka kunci promote") || !strings.Contains(err.Error(), "baru bisa dijalankan mulai") ||
		!strings.HasSuffix(err.Error(), "sesudah tenggat kunci itu lewat.") {
		t.Fatalf("emergency refusal = %v, want the time only", err)
	}
}

// Fix round 1 (C-1, I-1): an unlock in flight, and an unlock the panel
// could not record.
const (
	wantP10 = `Agent master db-master sudah membuka kunci promote, tetapi panel tidak mencatatnya karena pekerjaan atau topologi berubah saat perintah berjalan. Master itu sekarang tidak lagi dikunci oleh promote ini. Periksa pekerjaan promote yang lebih baru di halaman Pekerjaan sebelum melakukan apa pun pada master ini.`
	wantP11 = `Kunci promote master db-master sedang dibuka dari panel; tunggu sampai selesai (paling lama dua menit untuk "Buka kunci promote", empat menit untuk "Buka master"), lalu coba lagi.`
)

// unlockInFlightNow reports whether an unlock of master is marked in flight.
func (r *Runner) unlockInFlightNow(master int64) bool {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	return r.unlocking[master]
}

// heldUnlock starts UnlockPromoteLock of id with the master's agent
// holding its answer to mysql.unlockPromote until release is called; it
// returns once the command reached the agent.
func (g *promoteRig) heldUnlock(t *testing.T, id string) (release func(), result func() (UnlockOutcome, error)) {
	t.Helper()
	gate := make(chan struct{})
	g.m.on("mysql.unlockPromote", func(json.RawMessage) (any, error) {
		<-gate
		return nil, nil
	})
	type res struct {
		out UnlockOutcome
		err error
	}
	done := make(chan res, 1)
	before := g.m.count("mysql.unlockPromote")
	go func() {
		out, err := g.e.r.UnlockPromoteLock(context.Background(), id)
		done <- res{out, err}
	}()
	g.e.waitFor("unlockPromote reached the agent", func() bool { return g.m.count("mysql.unlockPromote") == before+1 })
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return release, func() (UnlockOutcome, error) {
		select {
		case r := <-done:
			return r.out, r.err
		case <-time.After(10 * time.Second):
			t.Fatal("UnlockPromoteLock did not end")
			return 0, nil
		}
	}
}

// TestUnlockInFlightRefusesRetry (C-1): while mysql.unlockPromote is on its
// way, Ulangi of a promote job of that master is refused with P11 and sends
// nothing; once the unlock returned, the mark is gone. Also for a job whose
// record was settled open (the master page's fallback offers it).
func TestUnlockInFlightRefusesRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(g *promoteRig) string
	}{
		{"record stands", func(g *promoteRig) string {
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			return id
		}},
		{"record settled open", func(g *promoteRig) string {
			id, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_unlocked":true}`, nil)
			if got, _, err := g.e.r.UnlockLockJob(g.m.id); err != nil || got != id {
				g.e.t.Fatalf("UnlockLockJob = %q, %v; want the fallback %s", got, err, id)
			}
			return id
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id := tc.plant(g)
			release, result := g.heldUnlock(t, id)
			if !e.r.unlockInFlightNow(g.m.id) {
				t.Fatal("no in-flight mark during the unlock")
			}
			marks := g.marks()
			if err := e.r.Retry(id, JobAck{}); err == nil || err.Error() != wantP11 {
				t.Fatalf("Retry during the unlock = %v, want P11", err)
			}
			onlyCmds(t, marks, "mysql.status") // the read of the claim state only
			if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
				t.Fatalf("job = %s, want failed", j.Status)
			}
			release()
			if out, err := result(); err != nil || out != UnlockOpened {
				t.Fatalf("UnlockPromoteLock = %v, %v", out, err)
			}
			if e.r.unlockInFlightNow(g.m.id) {
				t.Fatal("mark left after the unlock")
			}
		})
	}
}

// TestUnlockInFlightRefusesPromoteStart (C-1): planned and emergency starts
// in the master's topology are refused with P11 during the unlock, before
// any agent is asked; a start in another topology is not.
func TestUnlockInFlightRefusesPromoteStart(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	m2, _ := e.readyMaster("db-master-2")
	// Its start goes past the mark and reads its master (PromoteView).
	m2.reply("mysql.binlogTail", proto.BinlogTailResult{GTIDExecuted: masterGTID, File: "binlog.000007", MySQLRunning: true})
	release, result := g.heldUnlock(t, id)
	ctx := context.Background()
	marks := g.marks()
	for _, p := range []PromoteParams{
		{MasterServerID: g.m.id, CandidateServerID: g.c.id, Mode: proto.PromotePlanned},
		{MasterServerID: g.m.id, CandidateServerID: g.b.id, Mode: proto.PromoteEmergency, OldMasterDeadAck: true},
		{MasterServerID: g.m.id, CandidateServerID: g.b.id},
	} {
		if _, err := e.r.StartPromote(ctx, p); err == nil || err.Error() != wantP11 {
			t.Fatalf("StartPromote %+v during the unlock = %v, want P11", p, err)
		}
	}
	g.wantNoCommands(t, marks)
	if _, err := e.r.StartPromote(ctx, PromoteParams{MasterServerID: m2.id, CandidateServerID: g.c.id}); err != nil &&
		err.Error() == wantP11 {
		t.Fatal("a start in another topology refused with P11")
	}
	// A second Buka kunci promote for that master.
	if _, err := e.r.UnlockPromoteLock(ctx, id); err == nil || err.Error() != wantP11 {
		t.Fatalf("second unlock = %v, want P11", err)
	}
	release()
	if _, err := result(); err != nil {
		t.Fatalf("UnlockPromoteLock: %v", err)
	}
}

// TestUnlockInFlightMarkClearedOnEveryPath (C-1): the mark goes on an
// agent refusal, a timeout and a refusal of the repeated checks.
func TestUnlockInFlightMarkClearedOnEveryPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(g *promoteRig)
		code  string
	}{
		{"agent refusal", func(g *promoteRig) { g.m.fail("mysql.unlockPromote", "kunci tidak dibuka") }, UnlockRefused},
		{"timeout", func(g *promoteRig) {
			g.e.r.unlockTimeout = 200 * time.Millisecond
			g.m.mu.Lock()
			g.m.silent = map[string]bool{"mysql.unlockPromote": true}
			g.m.mu.Unlock()
		}, UnlockAgentOffline},
		{"repeated checks refuse", func(g *promoteRig) {
			g.m.reply("mysql.unlockPromote", nil)
			g.e.r.afterUnlockAnswer = func(string) { g.laterPromotion(promotionPartial) }
		}, UnlockOpenedUnrecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newPromoteRig(t)
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			tc.setup(g)
			_, err := g.e.r.UnlockPromoteLock(context.Background(), id)
			if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != tc.code {
				t.Fatalf("UnlockPromoteLock = %v, want code %s", err, tc.code)
			}
			if g.e.r.unlockInFlightNow(g.m.id) {
				t.Fatal("mark left")
			}
		})
	}
}

// TestUnlockOpenedUnrecorded (I-1): the agent lifted the lock, but a newer
// promotion appeared before the repeated checks: the record stands, the job
// log and the refusal say what happened (P10).
func TestUnlockOpenedUnrecorded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.m.reply("mysql.unlockPromote", nil)
	e.r.afterUnlockAnswer = func(string) { g.laterPromotion(promotionPartial) }
	_, err := e.r.UnlockPromoteLock(context.Background(), id)
	wantUnlockRefused(t, err, UnlockOpenedUnrecorded, wantP10)
	if st := e.storedState(id); st.LockUnlocked {
		t.Fatal("record stored open")
	}
	if !strings.Contains(e.jobLog(id), wantP10) {
		t.Fatalf("job log lacks P10:\n%s", e.jobLog(id))
	}
}

// Fix round 2 (C-1, open path): another job active on the master (a
// promote job B reopened by Retry before its promotion row is running
// again, or any other job) refuses the unlock before anything is sent.
func TestUnlockRefusedWhileOtherJobActiveOnMaster(t *testing.T) {
	t.Run("reopened promote job", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		a, _ := g.plantStanding(time.Now().Add(-2 * time.Minute))
		b, bProm := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_unlocked":true}`, nil)
		// As Retry leaves B under startMu: the job running, its promotion
		// still failed.
		if err := e.st.ReopenJob(b, time.Now()); err != nil {
			t.Fatal(err)
		}
		if p, _ := e.st.GetPromotion(bProm); p.Status != promotionFailed {
			t.Fatalf("B's promotion = %s", p.Status)
		}
		marks := g.marks()
		_, err := e.r.UnlockPromoteLock(context.Background(), a)
		ue := wantUnlockRefused(t, err, UnlockNewerOpen, fmt.Sprintf(wantT11t, b))
		if ue.NewerJobID != b {
			t.Fatalf("NewerJobID = %q, want %s", ue.NewerJobID, b)
		}
		g.wantNoCommands(t, marks)
		if e.r.unlockInFlightNow(g.m.id) {
			t.Fatal("mark left")
		}
	})
	t.Run("other job", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		a, _ := g.plantStanding(time.Now().Add(-time.Minute))
		if err := e.st.CreateJob(store.Job{ID: "otherjob0000000000000000000000001", Kind: KindMySQLTLS, ServerID: g.m.id,
			TopologyID: g.topo.ID, ParamsJSON: "{}", CreatedAt: time.Now()}, []string{"x"}); err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpdateJob("otherjob0000000000000000000000001", store.JobRunning, 0, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		marks := g.marks()
		_, err := e.r.UnlockPromoteLock(context.Background(), a)
		wantUnlockRefused(t, err, UnlockBusy,
			"master db-master masih punya pekerjaan yang belum selesai; tunggu sampai selesai")
		g.wantNoCommands(t, marks)
		if e.r.unlockInFlightNow(g.m.id) {
			t.Fatal("mark left")
		}
	})
}

// TestUnlockInFlightRefusesStartInsidePromoteView (C-1): a start already
// inside PromoteView when the mark is set is refused with P11 by its check
// under startMu.
func TestUnlockInFlightRefusesStartInsidePromoteView(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	hold := make(chan struct{})
	var once sync.Once
	g.m.on("mysql.binlogTail", func(json.RawMessage) (any, error) {
		<-hold
		return proto.BinlogTailResult{GTIDExecuted: masterGTID, File: "binlog.000007", MySQLRunning: true}, nil
	})
	t.Cleanup(func() { once.Do(func() { close(hold) }) })
	started := make(chan error, 1)
	go func() {
		_, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		started <- err
	}()
	e.waitFor("PromoteView reads the master", func() bool { return g.m.count("mysql.binlogTail") >= 1 })
	release, result := g.heldUnlock(t, id)
	once.Do(func() { close(hold) })
	select {
	case err := <-started:
		if err == nil || err.Error() != wantP11 {
			t.Fatalf("StartPromote = %v, want P11", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("StartPromote did not end")
	}
	if g.c.count("mysql.promote") != 0 || g.m.count("mysql.lockForPromote") != 0 {
		t.Fatal("the start sent a promote command")
	}
	release()
	if _, err := result(); err != nil {
		t.Fatalf("UnlockPromoteLock: %v", err)
	}
}

// TestUnlockTailFlagCombinations: after the agent's refusal, a candidate
// gets T11c unless both its flags are ON; only both ON gets T11.
func TestUnlockTailFlagCombinations(t *testing.T) {
	const words = "kunci tidak dibuka"
	quoted := "Pesan dari agent db-master (bukan dari panel): " + words
	for _, c := range flagCombos {
		t.Run(c.name, func(t *testing.T) {
			code, want := UnlockRefused, fmt.Sprintf(wantT11, quoted)
			if !(c.readOnly && c.superReadOnly) {
				code, want = UnlockCandidateWritable, fmt.Sprintf(wantT11c, quoted)
			}
			g := newPromoteRig(t)
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			g.m.fail("mysql.unlockPromote", words)
			g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
				ReadOnly: c.readOnly, SuperReadOnly: c.superReadOnly, TLSAvailable: true})
			_, err := g.e.r.UnlockPromoteLock(context.Background(), id)
			wantUnlockRefused(t, err, code, want)
			if !g.hasRecord(id) {
				t.Fatal("a refused unlock removed the record")
			}
		})
	}
}

// longestOwnRefusal is the agent's longest honest refusal of
// mysql.unlockPromote (unlockOwnText, internal/agent/drivers/mysql
// flags.go): a candidate holding transactions this master lacks, named by
// a 253-character host name with a port, read at such an address, its own
// transactions cut at 200 bytes. It ends with the root command.
func longestOwnRefusal() string {
	host := strings.Repeat("a", 253) + ":65535"
	own := strings.Repeat("x", 200-len(" …(dipotong)")) + " …(dipotong)"
	return "kandidat " + host + " (dibaca di " + host + ") memuat transaksi yang tidak ada di master ini (" + own +
		"), jadi kunci master ini tidak dibuka: bila dibuka, kedua server bisa berisi data yang berbeda. " +
		"Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent " +
		"unlock-master di server master ini, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan kandidat itu " +
		"bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri"
}

// TestUnlockRefusalShowsRootCommand (Task 20a r4): the agent's longest
// honest refusal is shown whole, root command and all; a longer text is
// cut at maxUnlockRefusal bytes on a character boundary, made one line
// and labelled as before.
func TestUnlockRefusalShowsRootCommand(t *testing.T) {
	words := longestOwnRefusal()
	if len(words) > maxUnlockRefusal {
		t.Fatalf("the longest refusal is %d bytes, over maxUnlockRefusal %d", len(words), maxUnlockRefusal)
	}
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.m.fail("mysql.unlockPromote", words)
	_, err := e.r.UnlockPromoteLock(context.Background(), id)
	wantUnlockRefused(t, err, UnlockRefused, fmt.Sprintf(wantT11, "Pesan dari agent db-master (bukan dari panel): "+words))

	// A longer text, of two-byte characters and a line break, is cut.
	long := "baris satu\n" + strings.Repeat("é", 1000)
	g2 := newPromoteRig(t)
	id2, _ := g2.plantStanding(time.Now().Add(-time.Minute))
	g2.m.fail("mysql.unlockPromote", long)
	_, err = g2.e.r.UnlockPromoteLock(context.Background(), id2)
	ue, ok := errors.AsType[*UnlockLockError](err)
	if !ok || ue.Code != UnlockRefused {
		t.Fatalf("UnlockPromoteLock = %v, want T11", err)
	}
	shown, ok := strings.CutPrefix(ue.AgentText, "Pesan dari agent db-master (bukan dari panel): ")
	if !ok || len(shown) > maxUnlockRefusal || !utf8.ValidString(shown) || strings.Contains(shown, "\n") ||
		!strings.HasPrefix(shown, "baris satu é") || !strings.HasSuffix(shown, "…") {
		t.Fatalf("agent text shown %q (%d bytes), want it labelled, one line, cut at %d bytes", ue.AgentText, len(shown), maxUnlockRefusal)
	}
}

// TestRefusedUnlockWritesJobLog: a "Buka kunci promote" the master's agent
// refuses writes one line to the job's log: the refusal as the page shows
// it (T11).
func TestRefusedUnlockWritesJobLog(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	const words = "kandidat cand tidak bisa dibaca (i/o timeout); kunci tidak dibuka"
	g.m.fail("mysql.unlockPromote", words)
	_, err := e.r.UnlockPromoteLock(context.Background(), id)
	want := fmt.Sprintf(wantT11, "Pesan dari agent db-master (bukan dari panel): "+words)
	wantUnlockRefused(t, err, UnlockRefused, want)
	lines := strings.Split(strings.TrimSuffix(e.jobLog(id), "\n"), "\n")
	if n := slices.Index(lines, want); n < 0 || slices.Index(lines[n+1:], want) >= 0 {
		t.Fatalf("job log %q, want the refusal once", lines)
	}
}

// TestRefusedUnlockLogBounded (review M5): a loop of refused "Buka kunci
// promote" writes at most one line a minute to the job's log; the line is
// at most maxLogLine bytes, its quoted literals censored, and keeps the
// panel's own end of T11 whole, root command and all (the agent's words
// are what is cut; the page shows them whole).
func TestRefusedUnlockLogBounded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	words := "'rahasia1' " + longestOwnRefusal()
	g.m.fail("mysql.unlockPromote", words)
	at := time.Now()
	e.r.now = func() time.Time { return at }
	const head = "Agent master db-master tidak membuka kunci. Pesan dari agent db-master (bukan dari panel): "
	refusals := func() []string {
		var out []string
		for _, l := range strings.Split(e.jobLog(id), "\n") {
			if strings.HasPrefix(l, head) {
				out = append(out, l)
			}
		}
		return out
	}
	for range 5 {
		_, err := e.r.UnlockPromoteLock(context.Background(), id)
		wantUnlockRefused(t, err, UnlockRefused, fmt.Sprintf(wantT11, "Pesan dari agent db-master (bukan dari panel): "+words))
	}
	lines := refusals()
	if len(lines) != 1 {
		t.Fatalf("%d refusal lines in one minute, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	line := lines[0]
	if len(line) > maxLogLine || !utf8.ValidString(line) || strings.Contains(line, "rahasia1") ||
		!strings.HasSuffix(line, "…. "+textUnlockNoResync) {
		t.Fatalf("log line (%d bytes) %q\nwant at most %d bytes, the literal censored, cut agent words and T11's end whole",
			len(line), line, maxLogLine)
	}
	at = at.Add(time.Minute)
	if _, err := e.r.UnlockPromoteLock(context.Background(), id); err == nil {
		t.Fatal("unlock not refused")
	}
	if n := len(refusals()); n != 2 {
		t.Fatalf("%d refusal lines after a minute, want 2", n)
	}
}

// TestAlreadyLockedAnswerKeepsUnlockButton: the master's agent answers
// mysql.lockForPromote "sudah dikunci" (bad_params: a lock stands, for
// another candidate): the job's lock record stands, not taken as "never
// locked", and "Buka kunci promote" stays on the failed job.
func TestAlreadyLockedAnswerKeepsUnlockButton(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	g.m.fail("mysql.lockForPromote", "server ini sudah dikunci untuk promosi (kandidat 10.0.0.9:3306, sampai "+
		time.Now().Add(20*time.Minute).UTC().Format(time.RFC3339)+"); kunci baru ditolak")
	g.m.fail("mysql.unlockPromote", "kunci promosi ini untuk kandidat 10.0.0.9:3306, bukan 10.0.0.2:3306; kunci tidak dibuka")
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	if steps[j.CurrentStep].Name != stepPromoteLock {
		t.Fatalf("job failed at %q, want %q", steps[j.CurrentStep].Name, stepPromoteLock)
	}
	if st := e.storedState(id); !st.LockTried || st.LockUnlocked {
		t.Fatalf("job state = %+v, want the lock record kept", st)
	}
	if !g.hasRecord(id) {
		t.Fatal("no lock record after the agent's \"sudah dikunci\"")
	}
	if !e.r.UnlockLockOffered(id) {
		t.Fatal("\"Buka kunci promote\" not offered")
	}
}

// candidateReadOnly is a candidate status with both flags ON and the
// given promote_request (nil: an agent before the field).
func candidateReadOnly(req *bool) proto.MySQLStatus {
	return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: true, PromoteRequest: req}
}

// TestUnlockRefusedWhilePromoteRunsTailP133: the master's agent refuses
// and the candidate reads read-only with its promote request still there:
// the agent's sentence, then P133; no unlock-master, no Resync advice.
func TestUnlockRefusedWhilePromoteRunsTailP133(t *testing.T) {
	const words = "kandidat cand sedang membuka tulis"
	quoted := "Pesan dari agent db-master (bukan dari panel): " + words
	const p133 = `Promote masih berjalan di kandidat cand: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi. Bila sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu tekan lagi.`
	g := newPromoteRig(t)
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.m.fail("mysql.unlockPromote", words)
	yes := true
	g.c.reply("mysql.status", candidateReadOnly(&yes))
	_, err := g.e.r.UnlockPromoteLock(context.Background(), id)
	want := "Agent master db-master tidak membuka kunci. " + quoted + ". " + p133
	wantUnlockRefused(t, err, UnlockPromoteRunning, want)
	if strings.Contains(err.Error(), "unlock-master") || strings.Contains(err.Error(), "Resync") {
		t.Fatalf("P133 names a command it must not: %q", err.Error())
	}
	if !g.hasRecord(id) {
		t.Fatal("a refused unlock removed the record")
	}
}

// TestUnlockRefusedTailsUnchangedOtherwise: T11, T11c and T11d stay as
// they were; a candidate of 0.2.0 (no promote_request) or one that says
// none is T11.
func TestUnlockRefusedTailsUnchangedOtherwise(t *testing.T) {
	const words = "kunci tidak dibuka"
	quoted := "Pesan dari agent db-master (bukan dari panel): " + words
	no := false
	cases := []struct {
		name  string
		setup func(g *promoteRig)
		code  string
		want  string
	}{
		{"candidate 0.2.0, no field", func(g *promoteRig) { g.c.reply("mysql.status", candidateReadOnly(nil)) },
			UnlockRefused, fmt.Sprintf(wantT11, quoted)},
		{"promote_request false", func(g *promoteRig) { g.c.reply("mysql.status", candidateReadOnly(&no)) },
			UnlockRefused, fmt.Sprintf(wantT11, quoted)},
		{"candidate writable", func(g *promoteRig) {
			yes := true
			s := candidateReadOnly(&yes)
			s.ReadOnly, s.SuperReadOnly = false, false
			g.c.reply("mysql.status", s)
		}, UnlockCandidateWritable, fmt.Sprintf(wantT11c, quoted)},
		{"master quarantined", func(g *promoteRig) {
			yes := true
			g.c.reply("mysql.status", candidateReadOnly(&yes))
			if err := g.e.st.SetServerRole(g.m.id, store.RoleQuarantined); err != nil {
				g.e.t.Fatal(err)
			}
		}, UnlockQuarantined, fmt.Sprintf(wantT11d, quoted)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newPromoteRig(t)
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			g.m.fail("mysql.unlockPromote", words)
			tc.setup(g)
			_, err := g.e.r.UnlockPromoteLock(context.Background(), id)
			wantUnlockRefused(t, err, tc.code, tc.want)
		})
	}
}
