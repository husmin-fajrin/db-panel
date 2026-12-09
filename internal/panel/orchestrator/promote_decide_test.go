package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	ownUUID = "5a33bc69-93ec-33a3-b0e1-e02cc1641784"
	// ownCandidateGTID is the candidate's set: the master's plus one
	// transaction of its own.
	ownCandidateGTID = masterGTID + "," + ownUUID + ":1"
	// unlockOwnWords is the start of the agent's refusal of a candidate
	// holding transactions the master lacks (unlockOwnText).
	unlockOwnWords = "kandidat cand memuat transaksi yang tidak ada di master ini (" + ownUUID + ":1), jadi kunci master ini " +
		"tidak dibuka. Hubungi administrator MySQL"
	// heldCandidateGTID is what the hold command answers in the tests: not
	// the set the box read, so that the one sent on can be told.
	heldCandidateGTID = masterGTID + "," + heldUUID + ":7"
	heldUUID          = "7c1e9f40-2b6d-3f10-9a55-0d5f2a8b6c11"

	wantP149Head = "Master db-master tetap terkunci: kandidat cand memuat 1 transaksi yang tidak ada di master. " +
		"Panel tidak memilih sendiri dan tidak mengubah apa pun. "
	wantP149a = `cand sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di cand.`
	wantP149b = `cand belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di cand. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.`
	wantP152  = "Kunci master db-master dibuka atas pilihan admin. 1 transaksi yang hanya ada di cand tidak ikut ke master dan tetap tersimpan di sana; replikasi cand ditahan. Langkah berikutnya untuk cand ada di halaman replikanya."
	wantP156  = "Kunci master tidak dibuka: kandidat cand memuat transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
	wantP157  = "Kandidat cand memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
	wantP165  = "Master db-master tetap terkunci dan cand tetap ditahan. Pilihan di halaman ini masih berlaku."
	wantP166  = "Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu."
)

// ownCandidate makes the rig's candidate read both flags ON with one
// transaction of its own, and the master refuse the unlock as its agent
// does for such a candidate.
func (g *promoteRig) ownCandidate() {
	g.candidateReads(ownCandidateGTID, true, true)
	g.m.fail("mysql.unlockPromote", unlockOwnWords)
}

// candidateReads sets what the candidate's mysql.status answers.
func (g *promoteRig) candidateReads(gtid string, readOnly, superReadOnly bool) {
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: gtid,
		ReadOnly: readOnly, SuperReadOnly: superReadOnly, TLSAvailable: true})
}

// holdAnswers makes the candidate's hold command answer set, both flags ON.
func (g *promoteRig) holdAnswers(set string) {
	g.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true, GTIDExecuted: set,
		HeldSince: time.Now().Unix()})
}

func (g *promoteRig) decision() UnsentBox {
	g.e.t.Helper()
	box, err := g.e.r.UnsentDecision(context.Background(), g.jobForBox)
	if err != nil {
		g.e.t.Fatalf("UnsentDecision: %v", err)
	}
	return box
}

// TestOwnWritesCandidateShowsBox (U9 turned: it was
// TestOwnWritesCandidateDeadEndToday, which showed that a planned promote
// that was not sent, with a candidate reading both flags ON and holding a
// transaction of its own, had no action left: "Buka kunci promote"
// refused with the agent's sentence, Ulangi refused (T12b), Resync ulang
// of the candidate refused (T15b)). Those three refusals stand; the page
// now has the box.
func TestOwnWritesCandidateShowsBox(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.jobForBox = id
	g.ownCandidate()
	_, err := e.r.UnlockPromoteLock(context.Background(), id)
	ue, ok := errors.AsType[*UnlockLockError](err)
	if !ok || ue.Code != UnlockRefused || !strings.Contains(ue.AgentText, "memuat transaksi yang tidak ada di master ini") {
		t.Fatalf("UnlockPromoteLock = %v, want the agent's refusal of the own-transactions candidate", err)
	}
	if err := e.r.Retry(id, JobAck{Confirmed: true}); !errors.Is(err, ErrPromoteLockStands) {
		t.Fatalf("Retry = %v, want T12b", err)
	}
	_, err = e.r.StartResync(context.Background(), ResyncParams{ServerID: g.c.id})
	if ls, ok := errors.AsType[*LockStandsError](err); !ok || ls.Code != "load" {
		t.Fatalf("StartResync of the candidate = %v, want T15b", err)
	}
	box := g.decision()
	want := UnsentBox{Show: true, JobID: id, Master: "db-master", Candidate: "cand", OwnCount: 1, CandidateHasAll: true,
		CandidateGTID: ownCandidateGTID}
	if box != want {
		t.Fatalf("box = %+v, want %+v", box, want)
	}
}

// TestUnsentBoxOnlyInItsState: every condition of the box taken away one
// at a time, Show is false.
func TestUnsentBoxOnlyInItsState(t *testing.T) {
	cases := []struct {
		name  string
		setup func(g *promoteRig, id string)
	}{
		{"sent", func(g *promoteRig, id string) {
			g.e.setState(id, func(st *jobState) { st.PromoteSent = true })
		}},
		{"lock record opened", func(g *promoteRig, id string) {
			g.e.setState(id, func(st *jobState) { st.LockUnlocked = true })
		}},
		{"candidate read_only OFF", func(g *promoteRig, id string) { g.candidateReads(ownCandidateGTID, false, true) }},
		{"candidate super_read_only OFF", func(g *promoteRig, id string) { g.candidateReads(ownCandidateGTID, true, false) }},
		{"no difference", func(g *promoteRig, id string) { g.candidateReads(masterGTID, true, true) }},
		{"candidate holds less", func(g *promoteRig, id string) { g.candidateReads(masterUUID+":1-100", true, true) }},
		{"candidate not readable", func(g *promoteRig, id string) { g.offline(g.c) }},
		{"master not readable", func(g *promoteRig, id string) { g.offline(g.m) }},
		{"candidate set not readable", func(g *promoteRig, id string) { g.candidateReads("not a set", true, true) }},
		{"superseded by a newer promotion", func(g *promoteRig, id string) {
			if _, err := g.e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromotePlanned,
				OldMasterServerID: g.m.id, NewMasterServerID: g.b.id, StartedAt: time.Now(), Status: promotionDone}); err != nil {
				g.e.t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			g.jobForBox = id
			g.ownCandidate()
			if !g.decision().Show {
				t.Fatal("the box is not shown in its own state")
			}
			c.setup(g, id)
			if box := g.decision(); box.Show {
				t.Fatalf("box shown: %+v", box)
			}
			if box, _ := g.e.r.unsentBoxState(id); box {
				t.Fatal("unsentBoxState still true after a read that did not show it")
			}
		})
	}
}

// TestUnsentBoxEvidenceSentences: P149 with P149a when the master holds
// nothing the candidate lacks, with P149b otherwise, word for word.
func TestUnsentBoxEvidenceSentences(t *testing.T) {
	g := newPromoteRig(t)
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.jobForBox = id
	g.ownCandidate()
	if got, want := g.decision().Text(), wantP149Head+wantP149a; got != want {
		t.Fatalf("P149 + P149a:\n%q\nwant\n%q", got, want)
	}
	// The master holds 101-120 that the candidate lacks.
	g.candidateReads(masterUUID+":1-100,"+ownUUID+":1", true, true)
	box := g.decision()
	if box.CandidateHasAll {
		t.Fatal("CandidateHasAll with a master that holds more")
	}
	if got, want := box.Text(), wantP149Head+wantP149b; got != want {
		t.Fatalf("P149 + P149b:\n%q\nwant\n%q", got, want)
	}
	wantButton := "Buka master db-master; tinggalkan transaksi cand"
	wantConfirm := "Buka master db-master lagi? Aplikasi bisa menulis ke sana lagi. 1 transaksi yang hanya ada di cand tidak ikut ke master: tetap tersimpan di cand sampai server itu di-Resync. Sesudah master dibuka, promote ke cand tidak bisa lagi dituntaskan, dan replikasinya ditahan."
	if box.ButtonText() != wantButton || box.ConfirmText() != wantConfirm ||
		box.TickText() != "Saya mengerti 1 transaksi itu tidak ada di master." {
		t.Fatalf("P150: %q %q %q", box.ButtonText(), box.ConfirmText(), box.TickText())
	}
}

// TestUnsentBoxOldAgentP157: an agent too old on the master, on the
// candidate, or none.
func TestUnsentBoxOldAgentP157(t *testing.T) {
	for _, c := range []struct{ name, old string }{{"master", "db-master"}, {"candidate", "cand"}, {"none", ""}} {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _ := g.plantStanding(time.Now().Add(-time.Minute))
			g.jobForBox = id
			g.ownCandidate()
			e.r.d.Version = "1.4.0"
			for _, srv := range []struct {
				id   int64
				name string
			}{{g.m.id, "db-master"}, {g.c.id, "cand"}} {
				v := "1.4.0"
				if srv.name == c.old {
					v = "0.2.0"
				}
				if err := e.st.UpdateProbe(srv.id, proto.ProbeResult{Hostname: srv.name}, v, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			box := g.decision()
			if !box.Show || box.OldAgent != c.old {
				t.Fatalf("box = %+v, want shown with OldAgent %q", box, c.old)
			}
			if c.old == "" {
				return
			}
			if got, want := box.OldAgentText(), fmt.Sprintf(wantP157, c.old); got != want {
				t.Fatalf("P157:\n%q\nwant\n%q", got, want)
			}
			// The server refuses it too, and sends nothing.
			_, err := e.r.OpenMaster(context.Background(), id, "admin", 1)
			if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockOldAgent || err.Error() != box.OldAgentText() {
				t.Fatalf("OpenMaster = %v, want P157", err)
			}
			if g.c.count("mysql.holdCandidate") != 0 || g.m.count("mysql.unlockPromote") != 0 {
				t.Fatal("a command was sent to an old agent's server")
			}
		})
	}
}

// openRig is a rig in the box's state with the hold command scripted to
// answer heldCandidateGTID; the master's agent opens when asked with that
// set. It records the order of the two commands and the set the unlock
// carried.
type openRig struct {
	*promoteRig
	id string

	mu     sync.Mutex
	order  []string
	approv string
	sent   bool
}

func newOpenRig(t *testing.T) *openRig {
	g := newPromoteRig(t)
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.jobForBox = id
	g.ownCandidate()
	o := &openRig{promoteRig: g, id: id}
	g.c.on("mysql.holdCandidate", func(json.RawMessage) (any, error) {
		o.mu.Lock()
		o.order = append(o.order, "hold")
		o.mu.Unlock()
		return proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true, GTIDExecuted: heldCandidateGTID,
			HeldSince: time.Now().Unix()}, nil
	})
	g.m.on("mysql.unlockPromote", func(raw json.RawMessage) (any, error) {
		var p proto.UnlockPromoteParams
		json.Unmarshal(raw, &p)
		o.mu.Lock()
		o.order = append(o.order, "unlock")
		o.approv, o.sent = p.CandidateGTID, p.CandidateGTID != ""
		o.mu.Unlock()
		return nil, nil
	})
	return o
}

// TestOpenMasterSendsHoldThenUnlockWithAnsweredSet: the hold command goes
// first, the unlock second, and it carries the set the hold command
// answered, not the one the box read.
func TestOpenMasterSendsHoldThenUnlockWithAnsweredSet(t *testing.T) {
	o := newOpenRig(t)
	box := o.decision()
	if box.CandidateGTID == heldCandidateGTID {
		t.Fatal("the test cannot tell the two sets apart")
	}
	if err := o.e.r.OpenMasterLeaving(context.Background(), o.id, "admin", 1); err != nil {
		t.Fatalf("OpenMasterLeaving: %v", err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if strings.Join(o.order, ",") != "hold,unlock" || !o.sent || o.approv != heldCandidateGTID {
		t.Fatalf("order %v, unlock carried %q (sent %v), want hold then unlock with %q", o.order, o.approv, o.sent, heldCandidateGTID)
	}
}

// TestOpenMasterOpenedLogsP152AndRecordsLockOpened: the record is stored
// open, the job logs P152 with the operator's name and the count read from
// the held set, and the box is gone.
func TestOpenMasterOpenedLogsP152AndRecordsLockOpened(t *testing.T) {
	o := newOpenRig(t)
	if !o.decision().Show {
		t.Fatal("no box")
	}
	out, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if err != nil || out != UnlockOpened {
		t.Fatalf("OpenMaster = %v, %v", out, err)
	}
	if o.hasRecord(o.id) {
		t.Fatal("the lock record stands after Buka master")
	}
	if st := o.e.storedState(o.id); !st.LockUnlocked {
		t.Fatalf("job state %+v, want the lock stored open", st)
	}
	if lines := strings.Split(o.e.jobLog(o.id), "\n"); !contains(lines, wantP152) {
		t.Fatalf("job log %q lacks P152", lines)
	}
	if box, _ := o.e.r.unsentBoxState(o.id); box {
		t.Fatal("the box state stands after Buka master")
	}
	if box := o.decision(); box.Show {
		t.Fatalf("box still shown: %+v", box)
	}
}

func contains(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// TestOpenMasterHoldRefusedChangesNothing: the candidate's agent refuses
// (P154): its words are shown labelled, no unlock goes out, the record
// stands.
func TestOpenMasterHoldRefusedChangesNothing(t *testing.T) {
	o := newOpenRig(t)
	const words = "server ini tidak ditahan: pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi"
	o.c.fail("mysql.holdCandidate", words)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	ue, ok := errors.AsType[*UnlockLockError](err)
	if !ok || ue.Code != UnlockHoldRefused || err.Error() != "Pesan dari agent cand (bukan dari panel): "+words {
		t.Fatalf("OpenMaster = %v, want the hold refusal in the agent's words", err)
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times after a refused hold", n)
	}
	if !o.hasRecord(o.id) {
		t.Fatal("the record was removed")
	}
}

// TestOpenMasterHoldUnansweredDoesNotUnlock: the hold answer is lost, or
// does not prove the flags: the master is not opened and the box stays.
func TestOpenMasterHoldUnansweredDoesNotUnlock(t *testing.T) {
	cases := map[string]func(g *promoteRig){
		"lost": func(g *promoteRig) {
			// Never answered: the call ends at its bound.
			g.e.r.unlockTimeout = 200 * time.Millisecond
			g.c.mu.Lock()
			g.c.silent = map[string]bool{"mysql.holdCandidate": true}
			g.c.mu.Unlock()
		},
		"flags not ON": func(g *promoteRig) {
			g.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, GTIDExecuted: heldCandidateGTID})
		},
		"empty set": func(g *promoteRig) {
			g.c.reply("mysql.holdCandidate", proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true})
		},
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			o := newOpenRig(t)
			script(o.promoteRig)
			_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
			want := wantP252
			if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldUnanswered || err.Error() != want {
				t.Fatalf("OpenMaster = %v, want P252", err)
			}
			if n := o.m.count("mysql.unlockPromote"); n != 0 {
				t.Fatalf("mysql.unlockPromote sent %d times", n)
			}
			if !o.hasRecord(o.id) || !o.decision().Show {
				t.Fatal("the record or the box is gone")
			}
		})
	}
}

// TestOpenMasterUnlockRefusedTailP165: the master's agent refuses (P153):
// the answer is T11's head, its words and P165; the candidate stays held
// (nothing is sent to release it), the record stands, the box stays.
func TestOpenMasterUnlockRefusedTailP165(t *testing.T) {
	o := newOpenRig(t)
	const words = "isi kandidat 10.0.0.2:3306 berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. " +
		"Buka pekerjaan promote itu lagi dan periksa angkanya"
	o.m.fail("mysql.unlockPromote", words)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	want := "Agent master db-master tidak membuka kunci. Pesan dari agent db-master (bukan dari panel): " + words + ". " + wantP165
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockOpenRefused || err.Error() != want {
		t.Fatalf("OpenMaster = %v\nwant %q", err, want)
	}
	if !o.hasRecord(o.id) || !o.decision().Show {
		t.Fatal("the record or the box is gone")
	}
	if n := o.c.count("mysql.holdCandidate"); n != 1 {
		t.Fatalf("hold sent %d times", n)
	}
	if lines := strings.Split(o.e.jobLog(o.id), "\n"); !contains(lines, want) {
		t.Fatalf("job log %q lacks the refusal line", lines)
	}
}

// TestOpenMasterUnlockUnanswered: the master's agent does not answer: P253,
// the record stands (the panel cannot tell), the box stays.
func TestOpenMasterUnlockUnanswered(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.unlockTimeout = 200 * time.Millisecond
	o.m.mu.Lock()
	o.m.silent = map[string]bool{"mysql.unlockPromote": true}
	o.m.mu.Unlock()
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockOpenUnanswered || err.Error() != wantP253 {
		t.Fatalf("OpenMaster = %v, want P253:\n%s", err, wantP253)
	}
	if !o.hasRecord(o.id) {
		t.Fatal("the record was removed")
	}
}

// TestOpenMasterRefusedOutsideBoxState: not in the box's state, nothing is
// sent (P254).
func TestOpenMasterRefusedOutsideBoxState(t *testing.T) {
	o := newOpenRig(t)
	o.candidateReads(masterGTID, true, true) // nothing of its own
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockNotBox {
		t.Fatalf("OpenMaster = %v, want P254", err)
	}
	if o.c.count("mysql.holdCandidate") != 0 || o.m.count("mysql.unlockPromote") != 0 {
		t.Fatal("a command was sent outside the box's state")
	}
	// A job whose mysql.promote was sent is refused by the checks of the
	// unlock, before any read.
	id := o.plantSent()
	if _, err := o.e.r.OpenMaster(context.Background(), id, "admin", 1); err == nil {
		t.Fatal("a sent job was opened")
	}
}

// TestResyncAllowedAfterOpenMaster: once the master is opened, Resync ulang
// of the candidate is no longer refused by T15b.
func TestResyncAllowedAfterOpenMaster(t *testing.T) {
	o := newOpenRig(t)
	if _, err := o.e.r.StartResync(context.Background(), ResyncParams{ServerID: o.c.id}); err == nil {
		t.Fatal("Resync ulang allowed while the master stands locked")
	}
	if err := o.e.r.OpenMasterLeaving(context.Background(), o.id, "admin", 1); err != nil {
		t.Fatalf("OpenMasterLeaving: %v", err)
	}
	if _, err := o.e.r.StartResync(context.Background(), ResyncParams{ServerID: o.c.id}); err != nil {
		var ls *LockStandsError
		if errors.As(err, &ls) {
			t.Fatalf("Resync ulang still refused by the lock record: %v", err)
		}
		t.Logf("Resync ulang refused for another reason: %v", err)
	}
}

// failedOwnPromote runs a planned promotion that fails in "Replika
// mengejar" with the candidate reading status and the master's agent
// refusing the unlock with words; it returns the job log.
func (g *promoteRig) failedOwnPromote(t *testing.T, candidateGTID, words string) string {
	t.Helper()
	e := g.e
	e.r.promoteCatchUp = 100 * time.Millisecond
	g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g.candidateReads(candidateGTID, true, true)
	g.m.fail("mysql.unlockPromote", words)
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobFailed)
	e.waitIdle(id)
	g.jobForBox = id
	return e.jobLog(id)
}

// TestUndoLogsP156InBoxState: the master's agent refuses at the end of a
// failed promote and the panel's own reads show the candidate with
// transactions the master lacks: P156, not T17 (P98).
func TestUndoLogsP156InBoxState(t *testing.T) {
	g := newPromoteRig(t)
	log := g.failedOwnPromote(t, ownCandidateGTID, unlockOwnWords)
	lines := strings.Split(log, "\n")
	if !contains(lines, wantP156) {
		t.Fatalf("job log %q lacks P156", lines)
	}
	if strings.Contains(log, "Kunci master tidak bisa dibuka") {
		t.Fatalf("job log has T17 as well:\n%s", log)
	}
	// "Buka kunci promote" refused on the master's agent's refusal: the job
	// log's line is P156 too.
	if _, err := g.e.r.UnlockPromoteLock(context.Background(), g.jobForBox); err == nil {
		t.Fatal("unlock not refused")
	}
	if n := strings.Count(g.e.jobLog(g.jobForBox), wantP156); n != 2 {
		t.Fatalf("P156 written %d times, want 2:\n%s", n, g.e.jobLog(g.jobForBox))
	}
}

// TestUndoLogsT17Otherwise: the same refusal with a candidate holding
// nothing of its own: T17, whatever the agent's words say.
func TestUndoLogsT17Otherwise(t *testing.T) {
	g := newPromoteRig(t)
	log := g.failedOwnPromote(t, masterGTID, unlockOwnWords)
	if strings.Contains(log, wantP156) {
		t.Fatalf("job log has P156 for a candidate without transactions of its own:\n%s", log)
	}
	if !strings.Contains(log, "Kunci master tidak bisa dibuka (") {
		t.Fatalf("job log lacks T17:\n%s", log)
	}
	// Both flags must be ON: a writable candidate with a difference is T17.
	g2 := newPromoteRig(t)
	g2.e.r.promoteCatchUp = 100 * time.Millisecond
	g2.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g2.candidateReads(ownCandidateGTID, true, false)
	g2.m.fail("mysql.unlockPromote", unlockOwnWords)
	id, err := g2.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g2.m.id, CandidateServerID: g2.c.id})
	if err != nil {
		t.Fatal(err)
	}
	g2.e.waitJob(id, store.JobFailed)
	g2.e.waitIdle(id)
	if log := g2.e.jobLog(id); strings.Contains(log, wantP156) || !strings.Contains(log, "Kunci master tidak bisa dibuka (") {
		t.Fatalf("job log for a writable candidate:\n%s", log)
	}
}

// TestLockStandsTailsP166InBoxState: in the box's state the refusals of a
// new planned promote (T12c) and of a load (T15b) for a job not sent end
// with P166 instead of the sentence naming "Buka kunci promote".
func TestLockStandsTailsP166InBoxState(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.jobForBox = id
	g.ownCandidate()
	g.e.r.noteBoxState(id, false, false) // as after a restart
	// Before anything read the state it is unknown: P256, not P166.
	_, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.d.id})
	if ls, ok := errors.AsType[*LockStandsError](err); !ok || ls.Box || strings.Contains(err.Error(), "pilih salah satu tindakan") {
		t.Fatalf("StartResync before the box = %v", err)
	}
	if !g.decision().Show {
		t.Fatal("no box")
	}
	pointer := fmt.Sprintf(wantP166, id)
	_, err = e.r.StartResync(context.Background(), ResyncParams{ServerID: g.d.id})
	wantLoad := "Master db-master mungkin masih terkunci oleh promote terencana sebelumnya. Resync ulang tidak dijalankan selama itu: " +
		"memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa mengkarantina master. " + pointer
	if err == nil || err.Error() != wantLoad {
		t.Fatalf("T15b in the box state:\n%v\nwant\n%s", err, wantLoad)
	}
	_, err = e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	wantPlanned := "Master db-master masih terkunci, atau kunci promote terencana sebelumnya belum terbukti dibuka. " + pointer
	if err == nil || err.Error() != wantPlanned {
		t.Fatalf("T12c in the box state:\n%v\nwant\n%s", err, wantPlanned)
	}
}

// TestLockStandsSentVariantsUntouched: a job that sent mysql.promote keeps
// P112 to P115 whatever the box state says.
func TestLockStandsSentVariantsUntouched(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id := g.plantSent()
	e.r.noteUnsentBox(id, true)
	_, err := e.r.StartResync(context.Background(), ResyncParams{ServerID: g.d.id})
	ls, ok := errors.AsType[*LockStandsError](err)
	if !ok || !ls.Sent || ls.Box {
		t.Fatalf("StartResync = %v, want the sent variant without the box tail", err)
	}
	want := fmt.Sprintf(textLoadLockStandsSent, "db-master", "Resync ulang", id)
	if err.Error() != want || strings.Contains(err.Error(), "pilih salah satu tindakan") {
		t.Fatalf("P112 changed:\n%v\nwant\n%s", err, want)
	}
	_, err = e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if want := fmt.Sprintf(textPlannedLockStandsSent, "db-master", id); err == nil || err.Error() != want {
		t.Fatalf("P113 changed:\n%v\nwant\n%s", err, want)
	}
}

const (
	// wantRootClause is the last clause of P157, as P252, P253 and the tail
	// after a second press carry it.
	wantRootClause = "Atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, " +
		"hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
	wantHoldExits = `Tekan "Buka master" lagi; bila berulang, mungkin ada sesi lain di MySQL kandidat yang memegang kunci tabel ` +
		"(misalnya cadangan): tunggu sampai sesi itu berakhir. " + wantRootClause
	wantP252 = "Agent kandidat cand tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu sudah ditahan. " +
		"Master db-master tidak dibuka. Pilihan di halaman ini masih berlaku. " + wantHoldExits
	wantP253 = "Agent master db-master tidak menjawab, jadi panel tidak tahu apakah master itu sudah dibuka. cand tetap ditahan. " +
		`Sambungkan agent itu bila terputus lalu tekan "Buka master" lagi di halaman ini; bila master sudah terbuka, tekanan itu ` +
		"mencatatnya sebagai terbuka dan kotak ini hilang. " + wantRootClause
	wantP257Tail = "Penahanan dari penekanan sebelumnya tidak dijawab dan mungkin masih berjalan di kandidat. " +
		"Master db-master tidak dibuka. Pilihan di halaman ini masih berlaku. " + wantHoldExits
	// signHeldWords is the agent's P130 as it answers a second hold while
	// the first still holds the sign (hold_command.go: takeSign, signHeldError).
	signHeldWords = `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id 4711): ` +
		"perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; " +
		"tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini"
	wantP258 = "Kandidat cand sesudah ditahan memuat 2 transaksi yang tidak ada di master, bukan 1 yang Anda setujui. " +
		"Master db-master tidak dibuka dan cand tetap ditahan. Kotak keputusan dengan angka yang baru masih berlaku: muat ulang halaman pekerjaan ini."
	wantP259 = "Kandidat cand sesudah ditahan tidak lagi memuat transaksi yang tidak ada di master (tadi 1 yang Anda setujui). " +
		"Master db-master tidak dibuka dan cand tetap ditahan. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
	wantP254 = "Keadaan yang ditunjukkan kotak keputusan ini tidak terbaca atau sudah berubah, jadi master db-master tidak " +
		"dibuka dan tidak ada yang berubah. Muat ulang halaman pekerjaan ini."
)

const wantP256 = "Buka pekerjaan promote %s: tindakan yang tersedia ada di sana."

// lockStandsEndings returns the T15b and T12c refusals of the rig's master.
func (g *promoteRig) lockStandsEndings(t *testing.T) (load, planned string) {
	t.Helper()
	_, err := g.e.r.StartResync(context.Background(), ResyncParams{ServerID: g.d.id})
	if err == nil {
		t.Fatal("StartResync not refused")
	}
	load = err.Error()
	_, err = g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err == nil {
		t.Fatal("StartPromote not refused")
	}
	return load, err.Error()
}

// TestBoxStateKnownAfterFailedPromoteWithoutPageRead (I1): a planned
// promote fails with the candidate holding transactions of its own and
// the master's agent refusing the unlock; promoteUndo notes the state, so
// the refusals of a load and of a new promote end with P166 although no
// job page was read.
func TestBoxStateKnownAfterFailedPromoteWithoutPageRead(t *testing.T) {
	g := newPromoteRig(t)
	g.failedOwnPromote(t, ownCandidateGTID, unlockOwnWords)
	id := g.jobForBox
	load, planned := g.lockStandsEndings(t)
	for _, got := range []string{load, planned} {
		if !strings.HasSuffix(got, fmt.Sprintf(wantP166, id)) || strings.Contains(got, `Tekan "Buka kunci promote"`) {
			t.Fatalf("ending after a failed promote, no page read:\n%s", got)
		}
	}
}

// TestBoxStateUnknownGivesBothStatesEnding (I1): after a restart (nothing
// noted) the endings are P256, which names no button.
func TestBoxStateUnknownGivesBothStatesEnding(t *testing.T) {
	g := newPromoteRig(t)
	id, _ := g.plantStanding(time.Now().Add(-time.Minute))
	g.jobForBox = id
	g.ownCandidate()
	g.e.r.noteBoxState(id, false, false) // as after a restart
	load, planned := g.lockStandsEndings(t)
	for _, got := range []string{load, planned} {
		if !strings.HasSuffix(got, fmt.Sprintf(wantP256, id)) || strings.Contains(got, `Tekan "Buka kunci promote"`) ||
			strings.Contains(got, "pilih salah satu tindakan") {
			t.Fatalf("ending with the state unknown:\n%s", got)
		}
	}
	// A failed read of the candidate when the job failed leaves it unknown too.
	g2 := newPromoteRig(t)
	g2.e.r.promoteCatchUp = 100 * time.Millisecond
	g2.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: false, Executed: lagUUIDs,
		Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
	g2.c.fail("mysql.status", "tidak bisa dibaca")
	g2.m.fail("mysql.unlockPromote", unlockOwnWords)
	jid, err := g2.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g2.m.id, CandidateServerID: g2.c.id})
	if err != nil {
		t.Fatal(err)
	}
	g2.e.waitJob(jid, store.JobFailed)
	g2.e.waitIdle(jid)
	if _, known := g2.e.r.unsentBoxState(jid); known {
		t.Fatal("state known after a failed read")
	}
}

// TestBoxStateKnownNotBoxKeepsTodaysEnding (I1): when the panel knows the
// job is not in the box state, the old ending naming the button stands.
func TestBoxStateKnownNotBoxKeepsTodaysEnding(t *testing.T) {
	g := newPromoteRig(t)
	g.failedOwnPromote(t, masterGTID, unlockOwnWords) // holds nothing of its own
	id := g.jobForBox
	if box, known := g.e.r.unsentBoxState(id); box || !known {
		t.Fatalf("state = %v, %v; want known, not the box", box, known)
	}
	load, planned := g.lockStandsEndings(t)
	if want := fmt.Sprintf(textLoadLockStands, "db-master", "Resync ulang", id); load != want {
		t.Fatalf("T15b:\n%s\nwant\n%s", load, want)
	}
	if want := fmt.Sprintf(textPlannedLockStands, "db-master", id); planned != want {
		t.Fatalf("T12c:\n%s\nwant\n%s", planned, want)
	}
}

// TestOpenMasterHoldStalledGivesFullP252 (I2): the hold command is not
// answered (a table lock on the candidate keeps super_read_only waiting):
// the operator reads P252 with the cause and every exit, and the unlock
// is not sent.
func TestOpenMasterHoldStalledGivesFullP252(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.unlockTimeout = 200 * time.Millisecond
	o.c.mu.Lock()
	o.c.silent = map[string]bool{"mysql.holdCandidate": true}
	o.c.mu.Unlock()
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldUnanswered || err.Error() != wantP252 {
		t.Fatalf("OpenMaster = %v, want\n%s", err, wantP252)
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
}

// TestOpenMasterSecondPressWhileFirstHoldWaits (I2): after a hold that was
// not answered, the agent (still waiting in the first one, its sign held)
// refuses the second with P130; the operator reads the agent's words, then
// the panel's tail with the same exits, and nothing is unlocked. Without an
// earlier unanswered hold the refusal is the agent's words alone.
func TestOpenMasterSecondPressWhileFirstHoldWaits(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.unlockTimeout = 200 * time.Millisecond
	o.c.mu.Lock()
	o.c.silent = map[string]bool{"mysql.holdCandidate": true}
	o.c.mu.Unlock()
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err == nil || err.Error() != wantP252 {
		t.Fatalf("first press = %v, want P252", err)
	}
	o.c.mu.Lock()
	o.c.silent = nil
	o.c.mu.Unlock()
	o.c.fail("mysql.holdCandidate", signHeldWords)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	want := "Pesan dari agent cand (bukan dari panel): " + signHeldWords + ". " + wantP257Tail
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldRefused || err.Error() != want {
		t.Fatalf("second press = %v, want\n%s", err, want)
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
	// A hold that answers clears what the first press left.
	o.holdAnswers(heldCandidateGTID)
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err != nil {
		t.Fatalf("third press: %v", err)
	}
	// Another job's refusal is the agent's words alone.
	o2 := newOpenRig(t)
	o2.c.fail("mysql.holdCandidate", signHeldWords)
	_, err = o2.e.r.OpenMaster(context.Background(), o2.id, "admin", 1)
	if want := "Pesan dari agent cand (bukan dari panel): " + signHeldWords; err == nil || err.Error() != want {
		t.Fatalf("refusal without an earlier press = %v, want\n%s", err, want)
	}
}

// TestOpenMasterUnansweredThenNextPressRecordsOpened (P253's clause): the
// unlock is not answered; the master was in fact opened. The next press
// holds again, the master's agent answers "tidak dikunci untuk promosi",
// and the existing path records the lock as opened (UnlockNotLocked,
// storeLockOpened): the record goes and so does the box.
func TestOpenMasterUnansweredThenNextPressRecordsOpened(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.unlockTimeout = 200 * time.Millisecond
	o.m.mu.Lock()
	o.m.silent = map[string]bool{"mysql.unlockPromote": true}
	o.m.mu.Unlock()
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err == nil || err.Error() != wantP253 {
		t.Fatalf("first press = %v, want P253", err)
	}
	if !o.hasRecord(o.id) {
		t.Fatal("record gone after an unanswered unlock")
	}
	o.m.mu.Lock()
	o.m.silent = nil
	o.m.mu.Unlock()
	o.m.fail("mysql.unlockPromote", notLockedForPromote)
	out, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if err != nil || out != UnlockNotLocked {
		t.Fatalf("next press = %v, %v; want UnlockNotLocked", out, err)
	}
	if o.hasRecord(o.id) {
		t.Fatal("record still stands after the master answered not locked")
	}
	if box := o.decision(); box.Show {
		t.Fatal("the box shows after the record was stored as opened")
	}
}

// TestOpenMasterInFlightRefusalP11IsTrueForBothActions (I3): while "Buka
// master" waits for the hold, "Buka kunci promote" and a second "Buka
// master" are refused with P11, whose words are true for the four minutes
// the mark spans.
func TestOpenMasterInFlightRefusalP11IsTrueForBothActions(t *testing.T) {
	o := newOpenRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	o.c.on("mysql.holdCandidate", func(json.RawMessage) (any, error) {
		close(entered)
		<-release
		return proto.HoldCandidateResult{ReadOnly: true, SuperReadOnly: true, GTIDExecuted: heldCandidateGTID,
			HeldSince: time.Now().Unix()}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the hold was not sent")
	}
	_, err := o.e.r.UnlockPromoteLock(context.Background(), o.id)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockInFlight || err.Error() != wantP11 {
		t.Fatalf("Buka kunci promote while Buka master runs = %v, want\n%s", err, wantP11)
	}
	_, err = o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockInFlight || err.Error() != wantP11 {
		t.Fatalf("second Buka master = %v, want\n%s", err, wantP11)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first press: %v", err)
	}
}

// TestOpenMasterConsentedCount (M2, M3): the count the operator ticked is
// compared with the pre-read and with the count of the hold answer.
func TestOpenMasterConsentedCount(t *testing.T) {
	t.Run("pre-read differs", func(t *testing.T) {
		for _, posted := range []int{0, 2, -1} {
			o := newOpenRig(t)
			_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", posted)
			if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockNotBox || err.Error() != wantP254 {
				t.Fatalf("posted %d: OpenMaster = %v, want P254", posted, err)
			}
			if o.c.count("mysql.holdCandidate") != 0 || o.m.count("mysql.unlockPromote") != 0 {
				t.Fatalf("posted %d: something was sent", posted)
			}
		}
	})
	t.Run("hold answer has more", func(t *testing.T) {
		o := newOpenRig(t)
		o.holdAnswers(masterGTID + "," + heldUUID + ":7-8")
		_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
		if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockCountChanged || err.Error() != wantP258 {
			t.Fatalf("OpenMaster = %v, want\n%s", err, wantP258)
		}
		if o.m.count("mysql.unlockPromote") != 0 {
			t.Fatal("mysql.unlockPromote sent")
		}
		if !o.hasRecord(o.id) {
			t.Fatal("record gone")
		}
	})
	t.Run("hold answer has none", func(t *testing.T) {
		o := newOpenRig(t)
		o.holdAnswers(masterGTID)
		_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
		if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockCountChanged || err.Error() != wantP259 {
			t.Fatalf("OpenMaster = %v, want\n%s", err, wantP259)
		}
		if o.m.count("mysql.unlockPromote") != 0 {
			t.Fatal("mysql.unlockPromote sent")
		}
	})
	t.Run("equal", func(t *testing.T) {
		o := newOpenRig(t)
		if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(o.e.jobLog(o.id), "\n"); !contains(lines, wantP152) {
			t.Fatalf("job log %q lacks P152 with the count 1", lines)
		}
	})
}

// TestOpenMasterEveryRefusalAfterUnansweredHoldCarriesP257 (re-review N1):
// the note of an unanswered hold is cleared only by an answered hold, never
// by a refusal: every refused press carries P257 while the first hold
// stalls, and once a hold is answered a later refusal is the agent's words
// alone.
func TestOpenMasterEveryRefusalAfterUnansweredHoldCarriesP257(t *testing.T) {
	o := newOpenRig(t)
	o.e.r.unlockTimeout = 200 * time.Millisecond
	o.c.mu.Lock()
	o.c.silent = map[string]bool{"mysql.holdCandidate": true}
	o.c.mu.Unlock()
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err == nil || err.Error() != wantP252 {
		t.Fatalf("first press = %v, want P252", err)
	}
	o.c.mu.Lock()
	o.c.silent = nil
	o.c.mu.Unlock()
	o.c.fail("mysql.holdCandidate", signHeldWords)
	want := "Pesan dari agent cand (bukan dari panel): " + signHeldWords + ". " + wantP257Tail
	for i := 2; i <= 4; i++ {
		_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
		if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldRefused || err.Error() != want {
			t.Fatalf("press %d = %v, want\n%s", i, err, want)
		}
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
	// An answered hold clears the note (here the unlock then refuses, the
	// box stays); a later hold refusal is the agent's words alone.
	o.holdAnswers(heldCandidateGTID)
	o.m.fail("mysql.unlockPromote", "ditolak")
	if _, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1); err == nil {
		t.Fatal("press 5: unlock not refused")
	}
	o.c.fail("mysql.holdCandidate", signHeldWords)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	if want := "Pesan dari agent cand (bukan dari panel): " + signHeldWords; err == nil || err.Error() != want {
		t.Fatalf("press 6 = %v, want the agent's words alone:\n%s", err, want)
	}
}

// TestOpenMasterHoldRefusedForLockHeldByAnotherSession (carried item of
// Task D12): the candidate's agent answers P262 after it waited for a lock
// another session holds. It is an answer, not silence: the operator reads
// the agent's words alone (no P252, no P257 tail), the master is not
// opened, the record and the box stay. After an earlier unanswered hold
// the same words carry P257's tail.
func TestOpenMasterHoldRefusedForLockHeldByAnotherSession(t *testing.T) {
	const words = "server ini tidak ditahan: sesi lain di MySQL server ini memegang kunci, jadi penguncian server ini " +
		"menunggu 20 detik lalu dibatalkan. Replikasi server ini sudah dihentikan. Tunggu sampai sesi itu berakhir " +
		"(misalnya cadangan) lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu"
	o := newOpenRig(t)
	o.c.fail("mysql.holdCandidate", words)
	_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
	want := "Pesan dari agent cand (bukan dari panel): " + words
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldRefused || err.Error() != want {
		t.Fatalf("OpenMaster = %v, want\n%s", err, want)
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
	if !o.hasRecord(o.id) || !o.decision().Show {
		t.Fatal("the record or the box is gone")
	}

	o2 := newOpenRig(t)
	o2.e.r.unlockTimeout = 200 * time.Millisecond
	o2.c.mu.Lock()
	o2.c.silent = map[string]bool{"mysql.holdCandidate": true}
	o2.c.mu.Unlock()
	if _, err := o2.e.r.OpenMaster(context.Background(), o2.id, "admin", 1); err == nil || err.Error() != wantP252 {
		t.Fatalf("first press = %v, want P252", err)
	}
	o2.c.mu.Lock()
	o2.c.silent = nil
	o2.c.mu.Unlock()
	o2.c.fail("mysql.holdCandidate", words)
	_, err = o2.e.r.OpenMaster(context.Background(), o2.id, "admin", 1)
	want = "Pesan dari agent cand (bukan dari panel): " + words + ". " + wantP257Tail
	if err == nil || err.Error() != want {
		t.Fatalf("press after an unanswered hold = %v, want\n%s", err, want)
	}
}

// TestOpenMasterHoldRefusedForStopReplicaWait (fix round 1, I2): the
// candidate's agent answers P263 (its STOP REPLICA waits for another
// session's lock). It is an answer: the operator reads the agent's words
// alone behind the label, the master is not opened, the box stays. Pressed
// again while the abandoned statement still holds the sign, the agent's
// answer is P130, read the same way.
func TestOpenMasterHoldRefusedForStopReplicaWait(t *testing.T) {
	const words = "server ini tidak ditahan: replikasi server ini belum berhenti: perintah berhentinya menunggu sesi lain " +
		"di MySQL server ini yang memegang kunci (misalnya cadangan), dan sesudah 20 detik tidak ditunggu lagi. Perintah itu " +
		"tetap menunggu di server ini dan selesai sendiri begitu sesi itu berakhir; sebelum itu, penekanan lagi dijawab bahwa " +
		"tanda pembuka tulis masih dipegang. Tunggu sampai sesi itu berakhir lalu tekan lagi, atau minta administrator MySQL " +
		"mengakhiri sesi itu"
	o := newOpenRig(t)
	for _, w := range []string{words, signHeldWords} {
		o.c.fail("mysql.holdCandidate", w)
		_, err := o.e.r.OpenMaster(context.Background(), o.id, "admin", 1)
		want := "Pesan dari agent cand (bukan dari panel): " + w
		if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockHoldRefused || err.Error() != want {
			t.Fatalf("OpenMaster = %v, want\n%s", err, want)
		}
	}
	if n := o.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
	if !o.hasRecord(o.id) || !o.decision().Show {
		t.Fatal("the record or the box is gone")
	}
}
