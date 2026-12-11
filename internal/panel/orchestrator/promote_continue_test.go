package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// Texts of Task D12, spelled out (P151 and P172 verbatim from the design).
const (
	wantP151Button  = "Teruskan promote ke cand"
	wantP151Confirm = "Teruskan promote ke cand? cand menjadi master beserta 1 transaksinya sendiri; db-master menjadi master lama. Tidak ada data yang ditinggalkan."
	wantP172        = "Promote ini belum mengganti master: kandidat cand masih baca-saja. Pekerjaan ini digagalkan. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
	wantP260        = "Promote diteruskan atas pilihan admin: cand menjadi master beserta 1 transaksinya sendiri, dengan kunci master db-master sebagaimana adanya (tanpa mengunci lagi dan tanpa menunggu replika)."
)

// continueRig is the box state of a planned promote that was not sent:
// the master locked (both flags ON, reads Terkunci), the lock record of the
// job standing with its deadline long past, the candidate both flags ON
// holding one transaction of its own and all of the master's, and the
// candidate held (its report reads held, which the normal rules refuse).
type continueRig struct {
	*promoteRig
	id string
}

func newContinueRig(t *testing.T) *continueRig {
	t.Helper()
	g := newPromoteRig(t)
	tried := time.Now().Add(-2 * time.Hour)
	id, _ := g.plantPlanned(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_tried":true,`+
		`"candidate_port":3306,"old_source_host":"10.0.0.1","old_source_port":3306,`+
		`"lock_tried_at":"`+tried.UTC().Format(time.RFC3339Nano)+`","lock_deadline":"`+
		tried.Add(30*time.Minute).UTC().Format(time.RFC3339Nano)+`"}`, nil)
	g.jobForBox = id
	g.ownCandidate()
	g.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", ServerUUID: masterUUID, GTIDExecuted: masterGTID,
		Port: 3306, ReadOnly: true, SuperReadOnly: true, TLSAvailable: true})
	g.h.set(g.m.id, lockedMasterView())
	g.holdsOwn(monitor.StatusHeld)
	// The job failed at "Replika mengejar" with its lock standing.
	g.e.setState(id, func(st *jobState) { st.LockDeadline = new(tried.Add(30 * time.Minute)) })
	return &continueRig{promoteRig: g, id: id}
}

// holdsOwn gives the candidate a report of one transaction of its own with
// the status code.
func (g *promoteRig) holdsOwn(code string) {
	v := replicaView(ownCandidateGTID, ownCandidateGTID)
	v.Status.Code = code
	if code == monitor.StatusHeld {
		v.Snap.HeldSince = time.Now().Add(-time.Hour).Unix()
	}
	g.h.set(g.c.id, v)
}

// lockedMasterView is the report of a master locked for a promote: both
// flags ON (a report that shows them OFF past the lock's time proves the
// record gone), pinned master.
func lockedMasterView() monitor.View {
	v := healthyView(monitor.StatusLocked, masterGTID, nil)
	v.Snap.ReadOnly, v.Snap.SuperReadOnly, v.Snap.RolePin = true, true, store.RoleMaster
	return v
}

func (c *continueRig) cont(consented int) error {
	return c.e.r.ContinueUnsent(context.Background(), c.id, "admin", consented, true)
}

// TestContinueUnsentOfferedOnlyWithP149a: the box offers "Teruskan promote"
// only while the candidate holds everything the master holds, and its
// button and dialog are P151 word for word.
func TestContinueUnsentOfferedOnlyWithP149a(t *testing.T) {
	c := newContinueRig(t)
	box := c.decision()
	if !box.Show || !box.CanContinue() {
		t.Fatalf("box = %+v, want shown with Teruskan promote", box)
	}
	if box.ContinueButtonText() != wantP151Button || box.ContinueConfirmText() != wantP151Confirm {
		t.Fatalf("P151: %q %q", box.ContinueButtonText(), box.ContinueConfirmText())
	}
	// P149b: the master holds 101-120 the candidate lacks.
	c.candidateReads(masterUUID+":1-100,"+ownUUID+":1", true, true)
	box = c.decision()
	if !box.Show || box.CandidateHasAll || box.CanContinue() {
		t.Fatalf("box = %+v, want shown without Teruskan promote (P149b)", box)
	}
	marks := markAll(c.e)
	err := c.cont(1)
	if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockNotBox {
		t.Fatalf("ContinueUnsent on a candidate that lacks master transactions = %v, want P254", err)
	}
	onlyCmds(t, marks, "mysql.status")
	// An old agent replaces the box (P157): no button.
	c2 := newContinueRig(t)
	c2.e.r.d.Version = "1.4.0"
	if err := c2.e.st.UpdateProbe(c2.c.id, proto.ProbeResult{Hostname: "cand"}, "0.2.0", time.Now()); err != nil {
		t.Fatal(err)
	}
	if box := c2.decision(); !box.Show || box.OldAgent == "" || box.CanContinue() {
		t.Fatalf("box with an old agent = %+v, want P157 and no Teruskan promote", box)
	}
}

// TestContinueUnsentSendsNoLockNoCatchUp: the master's agent gets no
// lockForPromote, the candidate no waitSynced, the candidate gets
// mysql.promote once; the job runs on from "Jadikan master baru" to its
// end, the steps it did not run are marked skipped, the standing lock is
// sent as it stands (nothing left of its time), P260 is logged.
func TestContinueUnsentSendsNoLockNoCatchUp(t *testing.T) {
	c := newContinueRig(t)
	e := c.e
	var sent proto.PromoteParams
	c.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
		json.Unmarshal(raw, &sent)
		return proto.PromoteResult{GTIDExecuted: ownCandidateGTID, ServerUUID: targetUUID, Mode: sent.Mode}, nil
	})
	if err := c.cont(1); err != nil {
		t.Fatalf("ContinueUnsent: %v", err)
	}
	j, steps := e.waitJob(c.id, store.JobSucceeded)
	if c.m.count("mysql.lockForPromote") != 0 {
		t.Error("the master was asked to lock again")
	}
	if c.c.count("mysql.waitSynced") != 0 {
		t.Error("the candidate was asked to catch up")
	}
	if n := c.c.count("mysql.promote"); n != 1 {
		t.Errorf("mysql.promote sent %d times, want 1", n)
	}
	if sent.Mode != proto.PromotePlanned || sent.LockRemainingSec == nil || *sent.LockRemainingSec != 0 {
		t.Errorf("promote params = %+v, want planned with no lock time left", sent)
	}
	want := []string{store.StepSkipped, store.StepSkipped, store.StepSkipped, store.StepDone, store.StepDone, store.StepDone, store.StepDone, store.StepDone}
	if got := stepStatuses(steps); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if steps[1].Message != textContinueSkipped || steps[2].Message != textContinueSkipped {
		t.Errorf("skipped steps say %q and %q", steps[1].Message, steps[2].Message)
	}
	if !strings.Contains(e.jobLog(c.id), wantP260) {
		t.Errorf("job log lacks P260:\n%s", e.jobLog(c.id))
	}
	if !e.storedState(c.id).PastPoint || j.Status != store.JobSucceeded {
		t.Errorf("job = %s, state %+v", j.Status, e.storedState(c.id))
	}
	if c.m.count("mysql.quarantine") != 1 {
		t.Error("the old master was not quarantined by the existing step")
	}
}

// TestContinueUnsentMasterQuarantined: the old master read live pinned
// quarantined (by this promote's own quarantine step, or by its guard) does
// not stop "Teruskan promote": the gate's pin row and the panel guard both
// pass, the candidate gets mysql.promote once, and the job runs to its end
// although its quarantine step meets a master that is already quarantined.
func TestContinueUnsentMasterQuarantined(t *testing.T) {
	c := newContinueRig(t)
	v := lockedMasterView()
	v.Snap.RolePin = store.RoleQuarantined
	c.h.set(c.m.id, v)
	c.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, Already: true})
	var sent proto.PromoteParams
	c.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
		json.Unmarshal(raw, &sent)
		return proto.PromoteResult{GTIDExecuted: ownCandidateGTID, ServerUUID: targetUUID, Mode: sent.Mode}, nil
	})
	if err := c.cont(1); err != nil {
		t.Fatalf("ContinueUnsent with the master quarantined: %v", err)
	}
	c.e.waitJob(c.id, store.JobSucceeded)
	if n := c.c.count("mysql.promote"); n != 1 {
		t.Errorf("mysql.promote sent %d times, want 1", n)
	}
	if n := c.m.count("mysql.lockForPromote"); n != 0 {
		t.Errorf("the master was asked to lock again (%d)", n)
	}
	// The same master, pinned quarantined, with another red row still
	// refuses at the gate.
	c2 := newContinueRig(t)
	v2 := lockedMasterView()
	v2.Snap.RolePin = store.RoleQuarantined
	v2.Snap.ClockUnixMS = v2.ReceivedAt.Add(time.Hour).UnixMilli()
	c2.h.set(c2.m.id, v2)
	if err := c2.cont(1); !errors.Is(err, ErrGateRed) {
		t.Fatalf("ContinueUnsent, master quarantined and the clock off = %v, want ErrGateRed", err)
	}
}

// TestContinueUnsentOfCanceledJob: a job canceled before it sent anything
// is continued too.
func TestContinueUnsentOfCanceledJob(t *testing.T) {
	c := newContinueRig(t)
	if err := c.e.st.ReopenJob(c.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.e.st.UpdateJob(c.id, store.JobCanceled, 2, "dibatalkan oleh pengguna", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.cont(1); err != nil {
		t.Fatalf("ContinueUnsent of a canceled job: %v", err)
	}
	c.e.waitJob(c.id, store.JobSucceeded)
}

// TestContinueUnsentSkipsOnlyNamedRules: the two rules it passes
// (ditahan atau berhenti, memuat transaksi di luar master) do not refuse;
// every other candidate rule, and the gate, still do.
func TestContinueUnsentSkipsOnlyNamedRules(t *testing.T) {
	// The skipped rules, one status each: Reason refuses, ContinueReason does not.
	for _, code := range []string{monitor.StatusHeld, monitor.StatusStopped, monitor.StatusStoppedOutside, monitor.StatusPaused, monitor.StatusSynced} {
		t.Run("skipped/"+code, func(t *testing.T) {
			c := newContinueRig(t)
			c.holdsOwn(code)
			cand := c.candidateView(c.c.id)
			if cand.Reason == "" || cand.ContinueReason != "" {
				t.Fatalf("status %q: Reason %q, ContinueReason %q; want the first to refuse and the second not", code, cand.Reason, cand.ContinueReason)
			}
		})
	}
	// Every other rule keeps refusing, on the view and on the action.
	stays := []struct {
		name  string
		setup func(c *continueRig)
		want  string // part of the refusal; "" when only "an error" is known
	}{
		{"agent offline", func(c *continueRig) { c.offline(c.c) }, ""},
		{"agent of another version", func(c *continueRig) {
			c.e.r.d.Version = "1.4.0"
			if err := c.e.st.UpdateProbe(c.c.id, proto.ProbeResult{Hostname: "cand"}, "0.2.0", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"stale report", func(c *continueRig) {
			v := replicaView(ownCandidateGTID, ownCandidateGTID)
			v.Status.Code = monitor.StatusHeld
			v.Snap.HeldSince = time.Now().Add(-time.Hour).Unix()
			v.ReceivedAt = time.Now().Add(-2 * time.Hour)
			c.h.set(c.c.id, v)
		}, "Data tidak segar"},
		{"start lock", func(c *continueRig) {
			v := replicaView(ownCandidateGTID, ownCandidateGTID)
			v.Status.Code = monitor.StatusHeld
			v.Snap.HeldSince = time.Now().Add(-time.Hour).Unix()
			v.Snap.StartLock = &proto.StartLockState{Present: true}
			c.h.set(c.c.id, v)
		}, "Kunci start dari karantina lama"},
		{"replica not ready", func(c *continueRig) {
			if err := c.e.st.SetReplicaState(c.c.id, store.ReplicaFailed, "x"); err != nil {
				t.Fatal(err)
			}
		}, "Replika"},
		{"no report", func(c *continueRig) { c.h.forget(c.c.id) }, ""},
		{"candidate not answering MySQL", func(c *continueRig) {
			v := replicaView(ownCandidateGTID, ownCandidateGTID)
			v.Snap.MySQLOK = false
			c.h.set(c.c.id, v)
		}, "MySQL replika tidak menjawab"},
		{"another replica writable", func(c *continueRig) {
			c.b.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, TLSAvailable: true})
			v := replicaView(masterGTID, masterGTID)
			v.Snap.ReadOnly, v.Snap.SuperReadOnly = false, false
			c.h.set(c.b.id, v)
		}, ""},
	}
	for _, tc := range stays {
		t.Run("stays/"+tc.name, func(t *testing.T) {
			c := newContinueRig(t)
			tc.setup(c)
			marks := markAll(c.e)
			err := c.cont(1)
			if err == nil {
				t.Fatal("ContinueUnsent passed a rule it must not pass")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %q does not hold %q", err, tc.want)
			}
			onlyCmds(t, marks, "mysql.status", "mysql.binlogTail", "mysql.probeSource")
			if j, _, _ := c.e.st.GetJob(c.id); j.Status != store.JobFailed {
				t.Fatalf("job = %s after a refusal, want failed as it was", j.Status)
			}
			if c.e.storedState(c.id).ContinueStanding {
				t.Fatal("a refused action stored ContinueStanding")
			}
		})
	}
	// The gate is not passed: a red row refuses.
	t.Run("stays/gate red", func(t *testing.T) {
		c := newContinueRig(t)
		v := lockedMasterView()
		v.Snap.ClockUnixMS = v.ReceivedAt.Add(time.Hour).UnixMilli()
		c.h.set(c.m.id, v)
		err := c.cont(1)
		if !errors.Is(err, ErrGateRed) {
			t.Fatalf("ContinueUnsent with a red gate row = %v, want ErrGateRed", err)
		}
	})
}

// TestContinueUnsentPanelGuard: the master read live pinned master with
// both flags ON, this job's lock record standing, no newer promotion, the
// candidate as in the box, the count the operator saw: any one of them
// not so and nothing is sent.
func TestContinueUnsentPanelGuard(t *testing.T) {
	cases := []struct {
		name  string
		setup func(c *continueRig)
		code  string
	}{
		{"master pinned replica", func(c *continueRig) {
			v := lockedMasterView()
			v.Snap.RolePin = store.RoleReplica
			c.h.set(c.m.id, v)
		}, UnlockNotBox},
		{"master pin unknown", func(c *continueRig) {
			v := lockedMasterView()
			v.Snap.RolePin = "other"
			c.h.set(c.m.id, v)
		}, UnlockNotBox},
		{"master report not live", func(c *continueRig) {
			v := lockedMasterView()
			v.ReceivedAt = time.Now().Add(-time.Hour)
			c.h.set(c.m.id, v)
		}, UnlockNotBox},
		{"master read_only OFF", func(c *continueRig) {
			c.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", GTIDExecuted: masterGTID, Port: 3306, SuperReadOnly: true})
		}, UnlockNotBox},
		{"master super_read_only OFF", func(c *continueRig) {
			c.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", GTIDExecuted: masterGTID, Port: 3306, ReadOnly: true})
		}, UnlockNotBox},
		{"lock record opened", func(c *continueRig) {
			c.e.setState(c.id, func(st *jobState) { st.LockUnlocked = true })
		}, UnlockNotBox},
		{"newer promotion", func(c *continueRig) {
			if _, err := c.e.st.AddPromotion(store.Promotion{TopologyID: c.topo.ID, Mode: proto.PromotePlanned,
				OldMasterServerID: c.m.id, NewMasterServerID: c.b.id, StartedAt: time.Now(), Status: promotionDone}); err != nil {
				t.Fatal(err)
			}
		}, UnlockSuperseded},
		{"candidate read_only OFF", func(c *continueRig) { c.candidateReads(ownCandidateGTID, false, true) }, UnlockNotBox},
		{"candidate holds nothing of its own", func(c *continueRig) { c.candidateReads(masterGTID, true, true) }, UnlockNotBox},
		{"candidate changed since the box", func(c *continueRig) { c.candidateReads(ownCandidateGTID+","+ownUUID+":2", true, true) }, UnlockNotBox},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newContinueRig(t)
			tc.setup(c)
			marks := markAll(c.e)
			err := c.cont(1)
			ue, ok := errors.AsType[*UnlockLockError](err)
			if !ok || ue.Code != tc.code {
				t.Fatalf("ContinueUnsent = %v, want code %s", err, tc.code)
			}
			onlyCmds(t, marks, "mysql.status")
			if j, _, _ := c.e.st.GetJob(c.id); j.Status != store.JobFailed {
				t.Fatalf("job = %s, want failed as it was", j.Status)
			}
		})
	}
	t.Run("count the operator saw differs", func(t *testing.T) {
		c := newContinueRig(t)
		marks := markAll(c.e)
		for _, saw := range []int{0, 2} {
			err := c.cont(saw)
			if ue, ok := errors.AsType[*UnlockLockError](err); !ok || ue.Code != UnlockNotBox {
				t.Fatalf("ContinueUnsent with a count of %d = %v, want P254", saw, err)
			}
		}
		onlyCmds(t, marks, "mysql.status")
		if !c.decision().Show {
			t.Fatal("the page does not show the box again")
		}
	})
}

// refusedAfterSend makes the candidate's mysql.promote start and then fail
// with a refusal while its mysql.status does not answer (the evidence
// reads unreadable): the job ends partial, stored sent.
func (c *continueRig) refusedAfterSend(readable *atomic.Bool) {
	c.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "promote ditolak dan tidak ada yang diubah"}
	})
	status := proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true, SuperReadOnly: true,
		TLSAvailable: true}
	c.c.on("mysql.status", func(json.RawMessage) (any, error) {
		if c.c.count("mysql.promote") > 0 && !readable.Load() {
			return nil, &commands.ParamError{Msg: "tidak menjawab"}
		}
		return status, nil
	})
}

// TestContinueUnsentRefusalDoesNotRecordNotSent: the candidate's agent
// refuses and the candidate cannot be read: the job is stored sent and
// ends partial ("selesai sebagian"), not recorded not sent, and the
// master's lock is not lifted. Only the evidence (both flags ON, no promote
// request at the agent) records it not sent, on the next Ulangi.
func TestContinueUnsentRefusalDoesNotRecordNotSent(t *testing.T) {
	c := newContinueRig(t)
	e := c.e
	var readable atomic.Bool
	c.refusedAfterSend(&readable)
	unlocks := c.m.count("mysql.unlockPromote")
	if err := c.cont(1); err != nil {
		t.Fatalf("ContinueUnsent: %v", err)
	}
	j, _ := e.waitJob(c.id, store.JobPartial)
	e.waitIdle(c.id)
	st := e.storedState(c.id)
	if !st.PromoteSent || st.PastPoint {
		t.Fatalf("state after the refusal = %+v, want stored sent, not past the point", st)
	}
	if j.Status != store.JobPartial {
		t.Fatalf("job = %s, want partial", j.Status)
	}
	if got := c.m.count("mysql.unlockPromote"); got != unlocks {
		t.Fatalf("the master was asked to unlock %d times after a refusal that proved nothing", got-unlocks)
	}
	if p := c.promotion(); p.Status != promotionPartial {
		t.Fatalf("promotion = %s, want partial", p.Status)
	}
	// The evidence: both flags ON and no promote request at the agent.
	readable.Store(true)
	c.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true,
		SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false)})
	err := e.r.Retry(c.id, JobAck{Confirmed: true, BackupAck: true})
	if pe, ok := errors.AsType[*PromoteSentError](err); !ok || pe.Code != PromoteSentOverPlannedBox {
		t.Fatalf("Retry with the evidence = %v, want the over answer of the box (P172)", err)
	}
	if st := e.storedState(c.id); st.PromoteSent || st.ContinueStanding {
		t.Fatalf("state after the evidence = %+v, want recorded not sent and the continue flag gone", st)
	}
}

// TestContinueRefusedThenOverShowsBoxNotT13b: after the refusal the
// evidence arrives: "Ulangi" answers P172 word for word (no "Buka kunci
// promote"), the job log has P156, and the box shows again. The same when
// the candidate already is held by an earlier "Buka master" whose master
// refused (P153) and reports HeldSince: still P172, not a text about a held
// candidate.
func TestContinueRefusedThenOverShowsBoxNotT13b(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			c := newContinueRig(t)
			e := c.e
			var readable atomic.Bool
			c.refusedAfterSend(&readable)
			if err := c.cont(1); err != nil {
				t.Fatalf("ContinueUnsent: %v", err)
			}
			e.waitJob(c.id, store.JobPartial)
			e.waitIdle(c.id)
			readable.Store(true)
			since := int64(0)
			if held {
				since = time.Now().Add(-time.Hour).Unix()
			}
			c.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true,
				SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false), HeldSince: since})
			c.m.fail("mysql.unlockPromote", unlockOwnWords)
			err := e.r.Retry(c.id, JobAck{Confirmed: true, BackupAck: true})
			if err == nil || err.Error() != wantP172 {
				t.Fatalf("Retry = %v\nwant %q", err, wantP172)
			}
			if strings.Contains(err.Error(), "Buka kunci promote") {
				t.Fatalf("the answer names a button the master would refuse: %q", err)
			}
			e.waitIdle(c.id)
			j, _ := e.waitJob(c.id, store.JobFailed)
			if j.Error != wantP172 {
				t.Fatalf("job error = %q, want P172", j.Error)
			}
			// promoteUndo runs after startMu is released, on this goroutine.
			if !strings.Contains(e.jobLog(c.id), wantP156) {
				t.Fatalf("job log lacks P156:\n%s", e.jobLog(c.id))
			}
			if box := c.decision(); !box.Show || !box.CanContinue() {
				t.Fatalf("box after the evidence = %+v, want shown again", box)
			}
		})
	}
	// Without the box's state (the candidate holds nothing of its own) the
	// answer is T13b as it was.
	t.Run("no box state", func(t *testing.T) {
		c := newContinueRig(t)
		e := c.e
		var readable atomic.Bool
		c.refusedAfterSend(&readable)
		if err := c.cont(1); err != nil {
			t.Fatal(err)
		}
		e.waitJob(c.id, store.JobPartial)
		e.waitIdle(c.id)
		c.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
			SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false)})
		err := e.r.Retry(c.id, JobAck{Confirmed: true, BackupAck: true})
		if pe, ok := errors.AsType[*PromoteSentError](err); !ok || pe.Code != PromoteSentOverPlanned {
			t.Fatalf("Retry = %v, want T13b", err)
		}
	})
}

// TestUnsentBoxHoldsReadsTheBoxState: unsentBoxHolds is true exactly in the
// box state of a job with its record standing, whatever the sent flags say,
// and agrees with the box UnsentDecision shows.
func TestUnsentBoxHoldsReadsTheBoxState(t *testing.T) {
	c := newContinueRig(t)
	for _, sent := range []bool{false, true} {
		c.e.setState(c.id, func(st *jobState) { st.PromoteSent = sent })
		got, err := c.e.r.unsentBoxHolds(c.id)
		if err != nil || !got {
			t.Fatalf("unsentBoxHolds (sent %v) = %v, %v, want true", sent, got, err)
		}
		if box, known := c.e.r.unsentBoxState(c.id); !box || !known {
			t.Fatalf("state noted = %v, %v", box, known)
		}
	}
	c.candidateReads(masterGTID, true, true)
	if got, err := c.e.r.unsentBoxHolds(c.id); err != nil || got {
		t.Fatalf("unsentBoxHolds with nothing of its own = %v, %v, want false", got, err)
	}
	c.candidateReads(ownCandidateGTID, true, true)
	c.e.setState(c.id, func(st *jobState) { st.LockUnlocked = true })
	if got, err := c.e.r.unsentBoxHolds(c.id); err != nil || got {
		t.Fatalf("unsentBoxHolds with the record opened = %v, %v, want false", got, err)
	}
	c.e.setState(c.id, func(st *jobState) { st.LockUnlocked = false })
	c.offline(c.c)
	if got, err := c.e.r.unsentBoxHolds(c.id); err == nil || got {
		t.Fatalf("unsentBoxHolds with the candidate unreadable = %v, %v, want an error", got, err)
	}
	if _, known := c.e.r.unsentBoxState(c.id); known {
		t.Fatal("an unreadable state was noted as known")
	}
}

// TestContinueUnsentRefusedReadableEndsWithP172 (fix round 1, I1): the
// common path. The candidate's agent refuses mysql.promote after "Teruskan
// promote" and stays readable: both flags ON, no promote request. The job
// ends failed at once with P172 (not the agent's words, not T13b), the
// agent's words stay in the job log, P156 follows from the master's refusal
// to unlock, and the box shows again with its "Teruskan promote". When the
// candidate reads without a transaction of its own the box does not apply
// and the job's error stays the failed step's.
func TestContinueUnsentRefusedReadableEndsWithP172(t *testing.T) {
	for _, box := range []bool{true, false} {
		t.Run(fmt.Sprintf("box %v", box), func(t *testing.T) {
			c := newContinueRig(t)
			e := c.e
			var readable atomic.Bool
			readable.Store(true)
			c.refusedAfterSend(&readable)
			// Own transactions when the press is checked; after the refusal
			// the candidate reads as the box wants it.
			c.c.on("mysql.status", func(json.RawMessage) (any, error) {
				gtid := ownCandidateGTID
				if !box && c.c.count("mysql.promote") > 0 {
					gtid = masterGTID
				}
				return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: gtid, ReadOnly: true,
					SuperReadOnly: true, TLSAvailable: true, PromoteRequest: new(false)}, nil
			})
			c.m.fail("mysql.unlockPromote", unlockOwnWords)
			if err := c.cont(1); err != nil {
				t.Fatalf("ContinueUnsent: %v", err)
			}
			j, _ := e.waitJob(c.id, store.JobFailed)
			e.waitIdle(c.id)
			j, _, _ = e.r.d.Store.GetJob(c.id)
			if box {
				if j.Error != wantP172 {
					t.Fatalf("job error = %q\nwant P172 %q", j.Error, wantP172)
				}
				if strings.Contains(j.Error, "Buka kunci promote") {
					t.Fatalf("the error names a button the master would refuse: %q", j.Error)
				}
				if !strings.Contains(e.jobLog(c.id), wantP156) {
					t.Fatalf("job log lacks P156:\n%s", e.jobLog(c.id))
				}
				if !strings.Contains(e.jobLog(c.id), "promote ditolak dan tidak ada yang diubah") {
					t.Fatalf("job log lacks the agent's words:\n%s", e.jobLog(c.id))
				}
				if b := c.decision(); !b.Show || !b.CanContinue() {
					t.Fatalf("box after the refusal = %+v, want shown with Teruskan promote", b)
				}
			} else if j.Error == wantP172 {
				t.Fatalf("P172 without the box state: %q", j.Error)
			}
			if st := e.storedState(c.id); st.PromoteSent || st.ContinueStanding {
				t.Fatalf("state = %+v, want recorded not sent, continue flag gone", st)
			}
		})
	}
}

// jobSnapshot is what a failed press of "Teruskan promote" must leave as it
// found it.
type jobSnapshot struct {
	status, errText, params string
	step                    int
	steps                   []string
}

func (c *continueRig) snapshot() jobSnapshot {
	c.e.t.Helper()
	j, steps, err := c.e.st.GetJob(c.id)
	if err != nil {
		c.e.t.Fatal(err)
	}
	s := jobSnapshot{status: j.Status, errText: j.Error, params: j.ParamsJSON, step: j.CurrentStep}
	for _, st := range steps {
		s.steps = append(s.steps, st.Status+"|"+st.Message)
	}
	return s
}

// TestContinueUnsentFailureLeavesJobAsItWas (fix round 1, M1): when the
// press fails after it stored its state (here: no goroutine can be started
// for the job), the job ends as it was before: status, step, error, params
// (no continue flag, the confirmation age as before) and steps (none marked
// skipped with P261). Both a failed and a canceled job.
func TestContinueUnsentFailureLeavesJobAsItWas(t *testing.T) {
	for _, status := range []string{store.JobFailed, store.JobCanceled} {
		t.Run(status, func(t *testing.T) {
			c := newContinueRig(t)
			if err := c.e.st.ReopenJob(c.id, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := c.e.st.UpdateJob(c.id, status, 2, "Replika mengejar: gagal", time.Now()); err != nil {
				t.Fatal(err)
			}
			before := c.snapshot()
			c.e.r.afterReopen = func(string) {
				c.e.r.mu.Lock()
				c.e.r.closed = true
				c.e.r.mu.Unlock()
			}
			if err := c.cont(1); err == nil {
				t.Fatal("ContinueUnsent succeeded though the job could not be launched")
			}
			c.e.r.mu.Lock()
			c.e.r.closed = false
			c.e.r.mu.Unlock()
			after := c.snapshot()
			if after.status != before.status || after.step != before.step || after.errText != before.errText {
				t.Fatalf("job after = %s step %d %q, before %s step %d %q", after.status, after.step, after.errText,
					before.status, before.step, before.errText)
			}
			if after.params != before.params {
				t.Fatalf("params changed:\nbefore %s\nafter  %s", before.params, after.params)
			}
			if !slices.Equal(after.steps, before.steps) {
				t.Fatalf("steps changed:\nbefore %q\nafter  %q", before.steps, after.steps)
			}
			for _, s := range after.steps {
				if strings.Contains(s, textContinueSkipped) {
					t.Fatalf("a step is left marked skipped: %q", after.steps)
				}
			}
		})
	}
}

// TestRetryAfterContinueAttemptClearsTheFlag (fix round 1, M1): a job that
// an attempt of "Teruskan promote" left with the flag set and nothing sent
// is never run as a continue by Ulangi: the flag is cleared before any
// check, also when Ulangi is refused (here by T12b: the job's lock record
// stands), and nothing is sent to the master or the candidate.
func TestRetryAfterContinueAttemptClearsTheFlag(t *testing.T) {
	c := newContinueRig(t)
	c.e.setState(c.id, func(st *jobState) { st.ContinueStanding = true })
	if err := c.e.st.ReopenJob(c.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.e.st.UpdateJob(c.id, store.JobFailed, 2, "Jadikan master baru: gagal", time.Now()); err != nil {
		t.Fatal(err)
	}
	err := c.e.r.Retry(c.id, JobAck{Confirmed: true, BackupAck: true})
	if !errors.Is(err, ErrPromoteLockStands) {
		t.Fatalf("Retry = %v, want T12b", err)
	}
	if st := c.e.storedState(c.id); st.ContinueStanding {
		t.Fatalf("state after Retry = %+v, want the continue flag cleared", st)
	}
	for _, cmd := range []string{"mysql.lockForPromote", "mysql.promote"} {
		if n := c.m.count(cmd) + c.c.count(cmd); n != 0 {
			t.Fatalf("%s sent %d times by a refused Ulangi", cmd, n)
		}
	}
}
