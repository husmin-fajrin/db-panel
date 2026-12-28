package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Texts of Task D15, spelled out (P160 and P186 verbatim from the design).
const (
	wantP160 = `Master lama db-master terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini tidak ada di master cand; ambil lewat kotak "Master lama" di halaman server itu.`
	wantP186 = `Promote ini tidak dituntaskan: kandidat cand sekarang baca-saja, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap db-master. Langkah berikutnya untuk cand ada di halaman replikanya.`
	// wantP186Q is P186, quarantine form.
	wantP186Q = `Promote ini tidak dituntaskan: kandidat cand sekarang baca-saja dan dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap db-master. Untuk membuang isi cand dan menyalinnya ulang dari master: "Resync ulang" di halaman replikanya, disetujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu dipin karantina tanpa sumber, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, lalu ulangi. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu lihat halaman replikanya.`
)

// writableMaster is a live report of a master that reads read_only OFF.
func writableMaster(at time.Time) monitor.View {
	v := healthyView(monitor.StatusHealthy, masterGTID, nil)
	v.ReceivedAt = at
	return v
}

// blockedPromote makes the candidate's mysql.promote job wait until the
// returned channel is closed (or it is canceled), then answer success.
func (g *promoteRig) blockedPromote() chan struct{} {
	hold := make(chan struct{})
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		select {
		case <-hold:
		case <-j.Context().Done():
		}
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromotePlanned}, nil
	})
	return hold
}

// TestPastPointOnlyFromJobResult: the point of no return is recorded from
// the result of the mysql.promote job, never from a read of the
// candidate's flags.
func TestPastPointOnlyFromJobResult(t *testing.T) {
	t.Run("Ulangi reads the candidate writable", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, release := g.sentUnanswered(t, false)
		close(release)
		e.waitFor("agent job ended", func() bool {
			s, ok := g.c.jobs.Status(g.c.lastJob())
			return ok && s.State != "running"
		})
		candStatus(g.c, false, new(false))
		hold := g.blockedPromote()
		unlocks := g.m.count("mysql.unlockPromote")
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		if st := e.storedState(id); st.PastPoint || !st.PromoteSent {
			t.Fatalf("job state = %+v, want sent and not past the point while the job runs", st)
		}
		close(hold)
		e.waitJob(id, store.JobSucceeded)
		if st := e.storedState(id); !st.PastPoint {
			t.Fatalf("job state = %+v, want past the point from the result", st)
		}
		if n := g.m.count("mysql.unlockPromote") - unlocks; n != 0 {
			t.Fatalf("mysql.unlockPromote sent %d times", n)
		}
	})
	t.Run("failure path reads the candidate writable", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		// The agent answers "job started", the candidate opens, and the
		// job then refuses (a 0.2.0 agent's refusal after the start).
		g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
			candStatus(g.c, false, nil)
			return nil, &commands.ParamError{Msg: "promote ditolak"}
		})
		unlocks := g.m.count("mysql.unlockPromote")
		id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatalf("StartPromote: %v", err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		if st := e.storedState(id); st.PastPoint || !st.PromoteSent {
			t.Fatalf("job state = %+v, want sent, not past the point, after a refusal read writable", st)
		}
		if n := g.m.count("mysql.unlockPromote") - unlocks; n != 0 {
			t.Fatalf("mysql.unlockPromote sent %d times while the candidate may be a master", n)
		}
		if p := g.promotion(); p.Status != promotionPartial {
			t.Fatalf("promotion = %s, want partial", p.Status)
		}
		// Ulangi reads the candidate again, and the refusal ends the same way.
		reads := g.c.count("mysql.status")
		if err := e.r.Retry(id, JobAck{}); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		e.waitJob(id, store.JobPartial)
		e.waitIdle(id)
		if n := g.c.count("mysql.status"); n <= reads {
			t.Fatalf("candidate read %d times by Ulangi, want at least one more than %d", n, reads)
		}
		if st := e.storedState(id); st.PastPoint {
			t.Fatalf("job state = %+v, want still not past the point", st)
		}
		// The candidate closed again with no job at the agent: Ulangi ends it.
		candStatus(g.c, true, new(false))
		if err := e.r.Retry(id, JobAck{}); err == nil {
			t.Fatal("Retry of a job proven over succeeded")
		}
		if j, _, _ := e.st.GetJob(id); j.Status != store.JobFailed {
			t.Fatalf("job = %s, want failed", j.Status)
		}
	})
}

// TestSentLogLineStillWritten: the log line of a mysql.promote sent to a
// candidate read writable stays.
func TestSentLogLineStillWritten(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _, release := g.sentUnanswered(t, false)
	close(release)
	e.waitFor("agent job ended", func() bool {
		s, ok := g.c.jobs.Status(g.c.lastJob())
		return ok && s.State != "running"
	})
	candStatus(g.c, false, new(false))
	g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Resumed: true, Mode: proto.PromotePlanned}, nil
	})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	const line = "Kandidat sudah menerima tulisan: promote dilanjutkan tanpa membuka kunci master."
	if log := e.jobLog(id); !strings.Contains(log, line) {
		t.Fatalf("job log lacks %q:\n%s", line, log)
	}
}

// evidenceAt is the stored evidence of job id; nil when none.
func (e *env) evidenceAt(id string) *time.Time { return e.storedState(id).OldMasterOpenedAt }

// TestEvidencePlanned: a planned promote's evidence comes from a live
// report of the old master, from a direct read of it, or from a lock
// record such a report proved gone.
func TestEvidencePlanned(t *testing.T) {
	t.Run("live report", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, sent, _ := g.sentUnanswered(t, false)
		if e.evidenceAt(id) != nil {
			t.Fatal("evidence before any report")
		}
		at := sent.Add(time.Minute)
		e.r.onWritableReport(g.m.id, at)
		got := e.evidenceAt(id)
		if got == nil || !got.Equal(at) {
			t.Fatalf("evidence = %v, want %v", got, at)
		}
		if ok, err := e.r.OldMasterOpened(id); err != nil || !ok {
			t.Fatalf("OldMasterOpened = %v, %v; want true", ok, err)
		}
	})
	t.Run("installed in the Monitor", func(t *testing.T) {
		h := &reportHealth{}
		g := newPromoteRig(t)
		e := g.e
		d := e.r.d
		d.Health = h
		r := New(d)
		defer r.Close()
		if h.f == nil {
			t.Fatal("New did not install the report hook")
		}
		id, sent, _ := g.sentUnanswered(t, false)
		at := sent.Add(time.Minute)
		h.f(g.m.id, at)
		e.waitFor("evidence stored", func() bool { return e.evidenceAt(id) != nil })
	})
	t.Run("lock record proven gone", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _ := g.plantSentAt(time.Now().Add(-time.Hour))
		e.r.now = func() time.Time { return time.Now().Add(time.Minute) }
		g.h.set(g.m.id, writableMaster(time.Now()))
		e.r.startMu.Lock()
		_, err := e.r.settleLockRecords(g.m.id)
		e.r.startMu.Unlock()
		if err != nil {
			t.Fatalf("settleLockRecords: %v", err)
		}
		if !e.storedState(id).LockUnlocked {
			t.Fatal("the record was not proven gone")
		}
		if e.evidenceAt(id) == nil {
			t.Fatal("a record proven gone by a live report left no evidence")
		}
	})
}

// reportHealth is a Health that takes SetWritableReport.
type reportHealth struct {
	fakeHealth
	f func(int64, time.Time)
}

func (h *reportHealth) SetWritableReport(f func(int64, time.Time)) { h.f = f }

// TestEvidenceEmergencyNeedsRelockedFirst: an emergency promote's old
// master was away; its first writable report proves nothing. Only after
// T14u's tail was applied (the master back and read-only) does a later
// writable read count.
func TestEvidenceEmergencyNeedsRelockedFirst(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, sent, _ := g.sentUnanswered(t, true)
	e.r.onWritableReport(g.m.id, sent.Add(time.Minute))
	if e.evidenceAt(id) != nil {
		t.Fatal("evidence from a writable report before the old master was seen locked")
	}
	g.c.fail("mysql.status", "MySQL tidak menjawab")
	g.m.attach()
	g.h.set(g.m.id, lockedMaster())
	// The old master is back and Terkunci: T14 with T14u's tail (the
	// panel holds no planned lock record of it: P47's).
	err := e.r.Retry(id, JobAck{})
	if pe, ok := errors.AsType[*PromoteSentError](err); !ok || pe.Code != PromoteSentUnreadable ||
		pe.Tail != PromoteSentTailOldMasterUnlocked {
		t.Fatalf("Retry = %v, want T14 with the tail of an old master back and read-only", err)
	}
	if st := e.storedState(id); !st.SawOldMasterRelocked {
		t.Fatalf("job state = %+v, want the relocked flag", st)
	}
	if e.evidenceAt(id) != nil {
		t.Fatal("evidence while the old master reads locked")
	}
	e.r.onWritableReport(g.m.id, sent.Add(2*time.Minute))
	if e.evidenceAt(id) == nil {
		t.Fatal("no evidence from a writable report after the relock")
	}
}

// TestEvidenceNotBeforeSend: a report taken before the send, or at the
// send, is no evidence.
func TestEvidenceNotBeforeSend(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, sent, _ := g.sentUnanswered(t, false)
	e.r.onWritableReport(g.m.id, sent.Add(-time.Minute))
	e.r.onWritableReport(g.m.id, sent)
	if e.evidenceAt(id) != nil {
		t.Fatalf("evidence %v from a report not after the send", e.evidenceAt(id))
	}
	e.r.onWritableReport(g.m.id, sent.Add(time.Nanosecond))
	if e.evidenceAt(id) == nil {
		t.Fatal("no evidence from a report after the send")
	}
}

// TestEvidenceSurvivesPanelRestart: the evidence is in the job's state.
func TestEvidenceSurvivesPanelRestart(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, sent, _ := g.sentUnanswered(t, false)
	if err := e.r.noteOldMaster(id, false, sent.Add(time.Minute)); err != nil {
		t.Fatalf("noteOldMaster: %v", err)
	}
	e.r.Close()
	e.r = New(e.r.d)
	e.r.Resume(context.Background())
	if ok, err := e.r.OldMasterOpened(id); err != nil || !ok {
		t.Fatalf("OldMasterOpened after the restart = %v, %v; want true", ok, err)
	}
}

// TestEvidenceClearedOnNotSent: recording the job "not sent" clears the
// evidence, and the evidence is shown only while the job is partial and
// not past the point.
func TestEvidenceClearedOnNotSent(t *testing.T) {
	t.Run("over by Ulangi", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, sent, _ := g.sentUnanswered(t, false)
		if err := e.r.noteOldMaster(id, false, sent.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		candStatus(g.c, true, new(false))
		if err := e.r.Retry(id, JobAck{}); err == nil {
			t.Fatal("Retry of a job proven over succeeded")
		}
		if e.evidenceAt(id) != nil {
			t.Fatal("evidence left after the job was recorded not sent")
		}
		if ok, _ := e.r.OldMasterOpened(id); ok {
			t.Fatal("OldMasterOpened true for a job recorded not sent")
		}
	})
	t.Run("storeNotSent", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, sent, _ := g.sentUnanswered(t, false)
		if err := e.r.noteOldMaster(id, false, sent.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		j, _, _ := e.st.GetJob(id)
		jr := &jobRun{r: e.r, job: j, st: e.storedState(id)}
		if err := jr.storeNotSent(); err != nil {
			t.Fatalf("storeNotSent: %v", err)
		}
		if e.evidenceAt(id) != nil {
			t.Fatal("evidence left after storeNotSent")
		}
	})
	t.Run("shown only while partial and not past the point", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, sent, _ := g.sentUnanswered(t, false)
		if err := e.r.noteOldMaster(id, false, sent.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if ok, _ := e.r.OldMasterOpened(id); !ok {
			t.Fatal("not shown while partial")
		}
		e.setState(id, func(st *jobState) { st.PastPoint = true })
		if ok, _ := e.r.OldMasterOpened(id); ok {
			t.Fatal("shown past the point of no return")
		}
		e.setState(id, func(st *jobState) { st.PastPoint = false })
		if err := e.st.ReopenJob(id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpdateJob(id, store.JobSucceeded, 7, "", time.Now()); err != nil {
			t.Fatal(err)
		}
		if ok, _ := e.r.OldMasterOpened(id); ok {
			t.Fatal("shown for a succeeded job")
		}
	})
}

// TestPendingQuarantineLogsP160WhenOldMasterWritable: the pending
// quarantine goes out as it did; when the old master's live report reads
// it writable, the promote job's log says so (P160), once.
func TestPendingQuarantineLogsP160WhenOldMasterWritable(t *testing.T) {
	t.Run("writable", func(t *testing.T) {
		g := pendingRig(t, nil)
		e := g.e
		id := g.promotion().JobID
		g.m.attach()
		g.h.set(g.m.id, writableMaster(time.Now()))
		g.h.answer(g.m.id, writableMaster(time.Now()).Snap)
		e.r.OnOnline(g.m.id)
		e.waitFor("quarantine recorded", func() bool { return !g.pending() })
		if n := strings.Count(e.jobLog(id), wantP160); n != 1 {
			t.Fatalf("P160 in the job log %d times, want 1:\n%s", n, e.jobLog(id))
		}
		// A second send of the same promotion does not repeat it.
		e.r.sendPendingQuarantine(g.m.id)
		if n := strings.Count(e.jobLog(id), wantP160); n > 1 {
			t.Fatalf("P160 repeated %d times", n)
		}
	})
	t.Run("read-only", func(t *testing.T) {
		g := pendingRig(t, nil)
		e := g.e
		id := g.promotion().JobID
		g.m.attach()
		v := writableMaster(time.Now())
		v.Snap.ReadOnly, v.Snap.SuperReadOnly = true, true
		g.h.set(g.m.id, v)
		e.r.OnOnline(g.m.id)
		e.waitFor("quarantine recorded", func() bool { return !g.pending() })
		if strings.Contains(e.jobLog(id), "terbaca bisa ditulis saat agent-nya tersambung lagi") {
			t.Fatalf("P160 for a read-only old master:\n%s", e.jobLog(id))
		}
	})
	t.Run("a report from before the promote", func(t *testing.T) {
		g := pendingRig(t, nil)
		e := g.e
		id := g.promotion().JobID
		g.m.attach()
		g.h.set(g.m.id, writableMaster(g.promotion().StartedAt.Add(-time.Minute)))
		e.r.OnOnline(g.m.id)
		e.waitFor("quarantine recorded", func() bool { return !g.pending() })
		if strings.Contains(e.jobLog(id), "terbaca bisa ditulis saat agent-nya tersambung lagi") {
			t.Fatalf("P160 from a report older than the promote:\n%s", e.jobLog(id))
		}
	})
}

// TestPendingQuarantineSentWithoutQuestion: the pending quarantine of a
// writable old master is sent as before, with no question and no gate.
func TestPendingQuarantineSentWithoutQuestion(t *testing.T) {
	g := pendingRig(t, nil)
	e := g.e
	g.m.attach()
	g.h.set(g.m.id, writableMaster(time.Now()))
	before := g.m.count("mysql.quarantine")
	e.r.OnOnline(g.m.id)
	e.waitFor("quarantine sent", func() bool { return g.m.count("mysql.quarantine") > before })
	e.waitFor("quarantine recorded", func() bool { return !g.pending() })
}

// overReading scripts the candidate's reading for the "over" tests: both
// flags ON, no promote request, with the fields of the agent's report.
func (g *promoteRig) overReading(heldSince int64, oldSource string, pin string) {
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false), HeldSince: heldSince, PromoteOldSource: oldSource})
	if pin != "" {
		v := replicaView(masterGTID, masterGTID)
		v.Snap.RolePin = pin
		g.h.set(g.c.id, v)
	}
}

// TestSentOverTextTruthful: the "sudah berakhir" answer says what the
// candidate's agent reports. P186 when it reports a promote record or a
// hold, P186 in quarantine form when its pin is quarantine, T13 and T13b
// otherwise.
func TestSentOverTextTruthful(t *testing.T) {
	held := time.Now().Add(-time.Hour).Unix()
	cases := []struct {
		name      string
		emergency bool
		heldSince int64
		oldSource string
		pin       string
		code      string
		want      string
	}{
		{"planned held", false, held, "", "", PromoteSentOverHeld, wantP186},
		{"planned promote record", false, 0, "10.0.0.1:3306", "", PromoteSentOverHeld, wantP186},
		{"emergency held", true, held, "", "", PromoteSentOverHeld, wantP186},
		{"emergency promote record", true, 0, "10.0.0.1:3306", "", PromoteSentOverHeld, wantP186},
		{"planned quarantined", false, 0, "", store.RoleQuarantined, PromoteSentOverQuarantined, wantP186Q},
		{"emergency quarantined", true, 0, "", store.RoleQuarantined, PromoteSentOverQuarantined, wantP186Q},
		{"quarantined with a promote record", false, held, "10.0.0.1:3306", store.RoleQuarantined, PromoteSentOverQuarantined, wantP186Q},
		{"emergency nothing reported", true, 0, "", "", PromoteSentOverEmergency, fmt.Sprintf(wantT13, "cand")},
		{"planned nothing reported", false, 0, "", "", PromoteSentOverPlanned, fmt.Sprintf(wantT13b, "cand")},
		{"planned replica pin", false, 0, "", store.RoleReplica, PromoteSentOverPlanned, fmt.Sprintf(wantT13b, "cand")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _, _ := g.sentUnanswered(t, c.emergency)
			g.overReading(c.heldSince, c.oldSource, c.pin)
			sentRefusal(t, e.r.Retry(id, JobAck{}), c.code, c.want)
			e.waitIdle(id)
			j, _ := e.waitJob(id, store.JobFailed)
			if j.Error != c.want {
				t.Fatalf("job error = %q\nwant %q", j.Error, c.want)
			}
			if c.code == PromoteSentOverHeld || c.code == PromoteSentOverQuarantined {
				if strings.Contains(j.Error, "tidak ada yang berubah") {
					t.Fatalf("a text that says nothing changed: %q", j.Error)
				}
			}
		})
	}
	t.Run("failure path", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
			return nil, &commands.ParamError{Msg: "promote ditolak"}
		})
		g.overReading(held, "", "")
		id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatalf("StartPromote: %v", err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if j.Error != wantP186 {
			t.Fatalf("job error = %q\nwant P186 %q", j.Error, wantP186)
		}
	})
}

// TestSentOverBoxStateWinsP172: while the decision box applies the answer
// is P172, whatever the candidate reports (a hold, or a promote record).
func TestSentOverBoxStateWinsP172(t *testing.T) {
	for _, c := range []struct {
		name      string
		heldSince int64
		oldSource string
	}{
		{"held", time.Now().Add(-time.Hour).Unix(), ""},
		{"promote record", 0, "10.0.0.1:3306"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newContinueRig(t)
			e := rig.e
			var readable atomic.Bool
			rig.refusedAfterSend(&readable)
			if err := rig.cont(1); err != nil {
				t.Fatalf("ContinueUnsent: %v", err)
			}
			e.waitJob(rig.id, store.JobPartial)
			e.waitIdle(rig.id)
			readable.Store(true)
			rig.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true,
				SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false), HeldSince: c.heldSince, PromoteOldSource: c.oldSource})
			v := replicaView(ownCandidateGTID, ownCandidateGTID)
			v.Snap.RolePin = store.RoleQuarantined
			rig.h.set(rig.c.id, v)
			rig.m.fail("mysql.unlockPromote", unlockOwnWords)
			err := e.r.Retry(rig.id, JobAck{Confirmed: true, BackupAck: true})
			if err == nil || err.Error() != wantP172 {
				t.Fatalf("Retry = %v\nwant P172 %q", err, wantP172)
			}
		})
	}
}

// TestQuarantinedCandidateUlangiEndsPromote (S-1): an emergency promote
// was sent, the candidate took writes, and root has pinned it quarantined
// with both flags ON since. Ulangi does not send mysql.promote again: the
// job fails recorded not sent with P186 in quarantine form, the load of
// the candidate is no longer refused for the promote, and a new promote of
// the topology is not refused as unfinished.
func TestQuarantinedCandidateUlangiEndsPromote(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _, release := g.sentUnanswered(t, true)
	close(release)
	e.waitFor("agent job ended", func() bool {
		s, ok := g.c.jobs.Status(g.c.lastJob())
		return ok && s.State != "running"
	})
	g.overReading(0, "", store.RoleQuarantined)
	sends := g.c.count("mysql.promote")
	sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentOverQuarantined, wantP186Q)
	e.waitIdle(id)
	if n := g.c.count("mysql.promote"); n != sends {
		t.Fatalf("mysql.promote sent %d more times by Ulangi", n-sends)
	}
	j, _ := e.waitJob(id, store.JobFailed)
	if j.Error != wantP186Q {
		t.Fatalf("job error = %q, want P186 in quarantine form", j.Error)
	}
	if st := e.storedState(id); st.PromoteSent || st.PastPoint {
		t.Fatalf("job state = %+v, want recorded not sent", st)
	}
	if p := g.promotion(); p.Status != promotionFailed {
		t.Fatalf("promotion = %s, want failed", p.Status)
	}
	if err := e.r.refuseCandidateLoad(g.c.id, "pemuatan"); err != nil {
		t.Fatalf("the load of the candidate is still refused: %v", err)
	}
	emergencyRigFrom(g)
	_, err := e.r.StartPromote(context.Background(), PromoteParams{OldMasterDeadAck: true, MasterServerID: g.m.id,
		CandidateServerID: g.b.id, Mode: proto.PromoteEmergency})
	if err != nil && strings.Contains(err.Error(), "belum tuntas") {
		t.Fatalf("a new promote is refused as unfinished: %v", err)
	}
}

// TestPageViewMakesNoReadOfOldMaster: OldMasterOpened (what a GET of the
// job page or the old master's page asks) only reports what is stored: no
// call to the old master, no write of the job's params. Evidence from a
// live report shows on the next view.
func TestPageViewMakesNoReadOfOldMaster(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, sent, _ := g.sentUnanswered(t, false)
	g.m.silence("mysql.status")
	params := e.paramsOf(id)
	marks := g.marks()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if ok, err := e.r.OldMasterOpened(id); err != nil || ok {
			t.Errorf("OldMasterOpened = %v, %v; want false", ok, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("OldMasterOpened waited for the silent old master")
	}
	g.wantNoCommands(t, marks)
	if got := e.paramsOf(id); got != params {
		t.Fatalf("a view wrote the job's params:\n%s\nwas %s", got, params)
	}
	e.r.onWritableReport(g.m.id, sent.Add(time.Minute))
	if ok, _ := e.r.OldMasterOpened(id); !ok {
		t.Fatal("evidence from a live report does not show on the next view")
	}
}

// TestWritableReportHookIsBounded: the hook starts no goroutine and reads
// no store for a server that is no old master of a partly done promote;
// while one note runs, further reports start nothing.
func TestWritableReportHookIsBounded(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	var looked atomic.Int32
	e.r.reportLookupHook = func(int64) { looked.Add(1) }
	id, sent, _ := g.sentUnanswered(t, false)
	at := sent.Add(time.Minute)
	e.r.reportedWritable(g.b.id, at) // a replica, not an old master
	e.r.reportedWritable(g.d.id, at)
	e.r.wg.Wait()
	if n := looked.Load(); n != 0 {
		t.Fatalf("%d lookups for servers with no partly done promote", n)
	}
	// A stalled note: reports meanwhile start nothing.
	e.r.retryMu.Lock()
	e.r.noteBusy = true
	e.r.retryMu.Unlock()
	for range 50 {
		e.r.reportedWritable(g.m.id, at)
	}
	e.r.wg.Wait()
	if n := looked.Load(); n != 0 {
		t.Fatalf("%d lookups while a note was running", n)
	}
	e.r.retryMu.Lock()
	e.r.noteBusy = false
	e.r.retryMu.Unlock()
	e.r.reportedWritable(g.m.id, at)
	e.waitFor("evidence stored", func() bool { return e.evidenceAt(id) != nil })
	if n := looked.Load(); n != 1 {
		t.Fatalf("%d lookups, want 1", n)
	}
}

// TestEvidenceNotLostWhileJobActive: a report that arrives while the job
// runs is applied when the job ends partial, with no later report.
func TestEvidenceNotLostWhileJobActive(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	id, _, release := g.sentUnanswered(t, false)
	close(release)
	e.waitFor("agent job ended", func() bool {
		s, ok := g.c.jobs.Status(g.c.lastJob())
		return ok && s.State != "running"
	})
	candStatus(g.c, false, new(false))
	hold := make(chan struct{})
	sends := g.c.count("mysql.promote")
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		select {
		case <-hold:
		case <-j.Context().Done():
		}
		return nil, &commands.ParamError{Msg: "promote ditolak"}
	})
	if err := e.r.Retry(id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.waitFor("promote resent", func() bool { return g.c.count("mysql.promote") > sends })
	e.r.onWritableReport(g.m.id, time.Now().Add(time.Second))
	if e.evidenceAt(id) != nil {
		t.Fatal("evidence stored into a running job")
	}
	close(hold)
	e.waitJob(id, store.JobPartial)
	e.waitFor("evidence applied at the end of the job", func() bool { return e.evidenceAt(id) != nil })
}

// TestPendingQuarantineP160OnlyWhenSent: P160 says "karantina dikirim
// sekarang", so it is written only in the step that sends a pending
// quarantine, never by a report alone and never when nothing is sent.
func TestPendingQuarantineP160OnlyWhenSent(t *testing.T) {
	t.Run("a report while the quarantine is pending", func(t *testing.T) {
		g := pendingRig(t, nil)
		e := g.e
		id := g.promotion().JobID
		e.r.onWritableReport(g.m.id, time.Now().Add(time.Minute))
		if strings.Contains(e.jobLog(id), "karantina dikirim sekarang") {
			t.Fatalf("P160 written with nothing sent:\n%s", e.jobLog(id))
		}
	})
	t.Run("nothing owed", func(t *testing.T) {
		g := pendingRig(t, nil)
		e := g.e
		id := g.promotion().JobID
		g.m.attach()
		g.h.set(g.m.id, writableMaster(time.Now()))
		e.r.OnOnline(g.m.id)
		e.waitFor("quarantine recorded", func() bool { return !g.pending() })
		e.r.writableNoted = nil
		before := strings.Count(e.jobLog(id), "karantina dikirim sekarang")
		if e.r.sendPendingQuarantine(g.m.id) {
			t.Fatal("sent with nothing owed")
		}
		if n := strings.Count(e.jobLog(id), "karantina dikirim sekarang"); n != before {
			t.Fatalf("P160 written by a step that sent nothing (%d, was %d)", n, before)
		}
	})
}

// TestFailurePathBoxStateWinsP172: on the failure path, with no "Teruskan
// promote" behind it, the decision box state still wins over what the
// candidate reports.
func TestFailurePathBoxStateWinsP172(t *testing.T) {
	c := newContinueRig(t)
	e := c.e
	sent := time.Now().Add(-time.Minute)
	e.setState(c.id, func(st *jobState) {
		st.PromoteSent, st.PromoteUnanswered, st.PromoteSentAt = true, true, &sent
		st.CandidatePort = 3306
	})
	var reads atomic.Int32
	status := proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true, SuperReadOnly: true,
		TLSAvailable: true}
	c.c.on("mysql.status", func(json.RawMessage) (any, error) {
		s := status
		if reads.Add(1) > 1 { // the first read is Ulangi's verdict: writable
			s.PromoteRequest, s.HeldSince = new(false), time.Now().Add(-time.Hour).Unix()
		} else {
			s.ReadOnly, s.SuperReadOnly = false, false
		}
		return s, nil
	})
	c.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "promote ditolak"}
	})
	c.m.fail("mysql.unlockPromote", unlockOwnWords)
	if err := e.r.Retry(c.id, JobAck{Confirmed: true, BackupAck: true}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	j, _ := e.waitJob(c.id, store.JobFailed)
	if j.Error != wantP172 {
		t.Fatalf("job error = %q\nwant P172 %q", j.Error, wantP172)
	}
}
