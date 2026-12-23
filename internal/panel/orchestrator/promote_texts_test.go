package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of the text pass (plan 5b-3 part B, Task 25b), letter for
// letter.
const (
	wantP45 = `Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, tekan "Kunci kembali" di halaman replika kandidat (bila tombol itu belum ada, tunggu pekerjaan lain di kandidat itu selesai atau laporan berikutnya masuk), lalu tekan "Ulangi dari tahap ini" lagi.`
	wantP47 = `Master lama %s sudah kembali dan masih baca-saja. Bila kandidat promote darurat ini tidak akan kembali, buka master lama itu di servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat promote darurat ini bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di servernya sendiri, atau host-nya mati.`
	wantP92 = `Kandidat terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya; kunci master tidak dibuka. Tekan Ulangi untuk melanjutkan promote.`
	wantP97 = `Replika %s melaporkan bisa ditulis (read_only mati), jadi mungkin sudah menjadi master; promote ditolak, juga promote darurat. Bila %s memang bukan master (misalnya dibuka dengan tangan untuk perbaikan): kunci lagi di halaman replikanya, atau lepas dengan Lepas replika, lalu buka halaman ini lagi. Bila aplikasi sudah menulis ke %s: jangan promote; periksa server itu dulu.`
	wantT24 = `Replika %s melaporkan bisa ditulis (super_read_only mati), jadi mungkin sudah menjadi master; promote ditolak, juga promote darurat. Bila %s memang bukan master (misalnya dibuka dengan tangan untuk perbaikan): kunci lagi di halaman replikanya, atau lepas dengan Lepas replika, lalu buka halaman ini lagi. Bila aplikasi sudah menulis ke %s: jangan promote; periksa server itu dulu.`
)

// halfLocked scripts fa's mysql.status as read_only ON, super_read_only
// OFF.
func halfLocked(fa *fakeAgent) {
	fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
		SuperReadOnly: false, TLSAvailable: true})
}

// TestSentRetryHalfLockedCandidateP45: Ulangi of a sent promote whose
// candidate reads read_only ON, super_read_only OFF is refused with P45
// (code half_locked) and its tail as T14 has it today: T14t on a planned
// job whose lock record stands, none on an emergency job whose old master
// is away. Nothing changes.
func TestSentRetryHalfLockedCandidateP45(t *testing.T) {
	t.Run("planned", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, false)
		halfLocked(g.c)
		params := e.paramsOf(id)
		sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentHalfLocked,
			fmt.Sprintf(wantP45, "cand")+" "+fmt.Sprintf(wantT14t, "db-master"))
		g.wantUnchanged(t, id, params)
	})
	t.Run("emergency", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, true)
		halfLocked(g.c)
		params := e.paramsOf(id)
		sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentHalfLocked, fmt.Sprintf(wantP45, "cand"))
		g.wantUnchanged(t, id, params)
	})
}

// TestSentRetryUnreadableKeepsT14: a candidate that cannot be read keeps
// T14, with its tail.
func TestSentRetryUnreadableKeepsT14(t *testing.T) {
	t.Run("planned", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, false)
		g.c.fail("mysql.status", "MySQL tidak menjawab")
		sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentUnreadable,
			fmt.Sprintf(wantT14, "cand")+" "+fmt.Sprintf(wantT14t, "db-master"))
	})
	t.Run("emergency", func(t *testing.T) {
		g := newPromoteRig(t)
		e := g.e
		id, _, _ := g.sentUnanswered(t, true)
		g.c.fail("mysql.status", "MySQL tidak menjawab")
		sentRefusal(t, e.r.Retry(id, JobAck{}), PromoteSentUnreadable, fmt.Sprintf(wantT14, "cand"))
	})
}

// TestPromoteFailedHalfLockedLogP92: a promote whose start call nobody
// answered, its candidate read read_only ON, super_read_only OFF, ends
// partial with the job log line P92 (whole line), the master's lock
// kept.
func TestPromoteFailedHalfLockedLogP92(t *testing.T) {
	g := newPromoteRig(t)
	e := g.e
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	g.c.job("mysql.promote", func(j *jobs.Job, _ json.RawMessage) (any, error) {
		halfLocked(g.c)
		select {
		case <-release:
		case <-j.Context().Done():
		}
		return nil, errors.New("promote dihentikan")
	})
	g.c.mu.Lock()
	g.c.dropReply = map[string]bool{"mysql.promote": true}
	g.c.mu.Unlock()
	id, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	e.waitJob(id, store.JobPartial)
	e.waitIdle(id)
	if log := "\n" + e.jobLog(id); !strings.Contains(log, "\n"+wantP92+"\n") {
		t.Fatalf("job log lacks the line P92 %q:\n%s", wantP92, log)
	}
	if n := g.m.count("mysql.unlockPromote"); n != 0 {
		t.Fatalf("mysql.unlockPromote sent %d times", n)
	}
}

// TestSentTailOldMasterVariants: the tail of T14 on an emergency job whose
// old master is back, connected and Terkunci: T14u while the panel holds
// a planned promote's lock record for it, P47 without one, none when its
// role pin is quarantined (no root command is safe there). Rows added by
// the text pass: no tail either when unlock-master would refuse for the
// pin (quarantined with a record, a pin that cannot be read, a replica
// pin); P47 for an agent that reports no pin at all.
func TestSentTailOldMasterVariants(t *testing.T) {
	cases := []struct {
		name   string
		record bool
		pin    string
		pinErr string
		want   string // after T14 and a space; "" no tail
	}{
		{"record", true, "master", "", fmt.Sprintf(wantT14u, "db-master")},
		{"no record", false, "master", "", fmt.Sprintf(wantP47, "db-master")},
		{"no record quarantined", false, store.RoleQuarantined, "", ""},
		{"record quarantined", true, store.RoleQuarantined, "", ""},
		{"no record pin unreadable", false, "", "pin rusak", ""},
		{"no record replica pin", false, "replica", "", ""},
		{"no record no pin reported", false, "", "", fmt.Sprintf(wantP47, "db-master")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			var planned string
			if c.record {
				planned, _ = g.plantStanding(time.Now().Add(-time.Hour))
			}
			emergency, _, _ := g.sentUnanswered(t, true)
			if c.record && !g.hasRecord(planned) {
				t.Fatal("the planned job's record does not stand")
			}
			if !c.record && len(g.lockRecords()) != 0 {
				t.Fatalf("lock records = %+v, want none", g.lockRecords())
			}
			g.c.fail("mysql.status", "MySQL tidak menjawab")
			g.m.attach()
			g.h.mu.Lock()
			delete(g.h.green, g.m.id) // the pin is the case's, not the rig's
			g.h.mu.Unlock()
			v := lockedMaster()
			v.Snap.RolePin, v.Snap.PinError = c.pin, c.pinErr
			g.h.set(g.m.id, v)
			want := fmt.Sprintf(wantT14, "cand")
			if c.want != "" {
				want += " " + c.want
			}
			sentRefusal(t, e.r.Retry(emergency, JobAck{}), PromoteSentUnreadable, want)
		})
	}
}

// TestUnlockFailedTextT17: the failure path that cannot lift the lock
// logs T17 as a whole line, worded P98: the conditions are necessary
// ("hanya bila"), not the guard's full list (it also keeps the lock for a
// candidate whose GTID set it cannot judge), and name the agent restart
// that keeps the lock past its deadline.
func TestUnlockFailedTextT17(t *testing.T) {
	g := newPromoteRig(t)
	id, _ := g.keptLock(t)
	const t17 = `Kunci master tidak bisa dibuka (%s). Pada tenggat kunci agent master membukanya sendiri hanya bila ia bisa memastikan kandidat masih replika tanpa tulisan sendiri dan semua replika terbaca, dan agent master tidak di-restart sebelum tenggat itu; bila tidak, kunci dipertahankan. Tindakan yang tersedia ada di halaman pekerjaan ini. Jangan Resync kandidat selama master masih terkunci.`
	want := fmt.Sprintf(t17, "Pesan dari agent db-master (bukan dari panel): "+keptRefusal)
	if log := "\n" + g.e.jobLog(id); !strings.Contains(log, "\n"+want+"\n") {
		t.Fatalf("job log lacks the line T17 %q:\n%s", want, log)
	}
}

// TestOtherWritableTextVariants: T24 for a replica read with
// super_read_only OFF (either read_only), P97 for one read read_only OFF,
// super_read_only ON (only a MySQL start leaves it).
func TestOtherWritableTextVariants(t *testing.T) {
	for _, c := range []struct {
		name string
		e    PromoteWritableError
		want string
	}{
		{"super_read_only off", PromoteWritableError{Code: "writable", Name: "rep-b"}, fmt.Sprintf(wantT24, "rep-b", "rep-b", "rep-b")},
		{"read_only off only", PromoteWritableError{Code: "writable", Name: "rep-b", ReadOnlyOffOnly: true},
			fmt.Sprintf(wantP97, "rep-b", "rep-b", "rep-b")},
	} {
		if got := c.e.Error(); got != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, got, c.want)
		}
	}
	// The view's refusal carries the flags the replica was read with.
	for _, c := range flagCombos {
		rd := replicaRead{known: true, readOnly: c.readOnly, superReadOnly: c.superReadOnly}
		writable, _, _ := rd.judge(monitor.View{})
		if !writable {
			continue
		}
		v := PromoteView{Candidates: []Candidate{{Name: "rep-b", Writable: true, WritableReadOnlyOffOnly: rd.readOnlyOffOnly()}}}
		want := fmt.Sprintf(wantT24, "rep-b", "rep-b", "rep-b")
		if !c.readOnly && c.superReadOnly {
			want = fmt.Sprintf(wantP97, "rep-b", "rep-b", "rep-b")
		}
		if err := v.OtherReplicaRefusal(); err == nil || err.Error() != want {
			t.Errorf("%s: refusal %v\nwant %q", c.name, err, want)
		}
	}
}

// TestPromoteLockHeldFollowsButton: the check the Monitor's
// master_locked advice asks (P53) is Held only while a lock record of a
// job that offers "Buka kunci promote" stands: not without a record, not
// for a sent job's record, not for a running job's (ActiveJob names it,
// P179); and New installs it
// on a Health that takes it. A sent job's record names that job (P117),
// and whether it is superseded (P118: its candidate detached).
func TestPromoteLockHeldFollowsButton(t *testing.T) {
	t.Run("none", func(t *testing.T) {
		g := newPromoteRig(t)
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{}) {
			t.Fatalf("without a record: %+v", got)
		}
	})
	t.Run("standing", func(t *testing.T) {
		g := newPromoteRig(t)
		id, _ := g.plantStanding(time.Now().Add(-time.Minute))
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{Held: true, Retry: true}) {
			t.Fatalf("standing record: %+v, want held with Ulangi", got)
		}
		// A canceled job's page has no Ulangi (P486 while claimed).
		if err := g.e.st.ReopenJob(id, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := g.e.st.UpdateJob(id, store.JobCanceled, 1, "dibatalkan", time.Now()); err != nil {
			t.Fatal(err)
		}
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{Held: true}) {
			t.Fatalf("canceled job's record: %+v, want held without Ulangi", got)
		}
	})
	t.Run("sent", func(t *testing.T) {
		g := newPromoteRig(t)
		id := g.plantSent()
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{SentJob: id, Retry: true}) {
			t.Fatalf("sent job's record: %+v, want SentJob %s", got, id)
		}
		if err := g.e.st.RemoveReplica(g.c.id); err != nil {
			t.Fatal(err)
		}
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{SentJob: id, Superseded: true}) {
			t.Fatalf("superseded sent job's record: %+v, want SentJob %s superseded", got, id)
		}
	})
	t.Run("running", func(t *testing.T) {
		g := newPromoteRig(t)
		id := g.plantActivePromote(t, store.JobQueued)
		if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{ActiveJob: id}) {
			t.Fatalf("running job's record: %+v, want ActiveJob %s", got, id)
		}
	})
	t.Run("installed", func(t *testing.T) {
		h := &lockHeldHealth{}
		r := New(Deps{Health: h})
		defer r.Close()
		if h.f == nil {
			t.Fatal("New did not install the check")
		}
	})
}

// lockHeldHealth is a Health that takes SetPromoteLocked.
type lockHeldHealth struct {
	fakeHealth
	f func(int64) monitor.PromoteLock
}

func (h *lockHeldHealth) SetPromoteLocked(f func(int64) monitor.PromoteLock) { h.f = f }

// plantActivePromote stores a planned promote job of g in status (queued,
// running or waiting) whose lock record of g's master stands, and returns
// its id.
func (g *promoteRig) plantActivePromote(t *testing.T, status string) string {
	t.Helper()
	e := g.e
	now := time.Now()
	promID, err := e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromotePlanned,
		OldMasterServerID: g.m.id, NewMasterServerID: g.c.id, StartedAt: now, Status: promotionRunning})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("running%025d", promID)
	params := fmt.Sprintf(`{"master_server_id":%d,"candidate_server_id":%d,"promotion_id":%d,"lock_tried":true,`+
		`"lock_tried_at":"%s"}`, g.m.id, g.c.id, promID, now.UTC().Format(time.RFC3339Nano))
	// Created queued: an active job.
	if err := e.st.CreateJob(store.Job{ID: id, Kind: KindPromotePlanned, ServerID: g.m.id, TopologyID: g.topo.ID,
		ParamsJSON: params, CreatedAt: now}, promotePlannedStepNames()); err != nil {
		t.Fatal(err)
	}
	if status != store.JobQueued {
		if err := e.st.UpdateJob(id, status, 0, "", now); err != nil {
			t.Fatal(err)
		}
	}
	p, err := e.st.GetPromotion(promID)
	if err != nil {
		t.Fatal(err)
	}
	p.JobID = id
	if err := e.st.UpdatePromotion(p); err != nil {
		t.Fatal(err)
	}
	if !g.hasRecord(id) {
		t.Fatal("the active job's record does not stand")
	}
	return id
}

// TestPromoteLockReportsActiveJob (D0b, P4): a lock record whose planned
// promote job is queued, running or waiting is no longer skipped:
// PromoteLock names that job (ActiveJob), so master_locked says to wait
// for it (P179) instead of advising unlock-master while it runs.
func TestPromoteLockReportsActiveJob(t *testing.T) {
	for _, status := range []string{store.JobQueued, store.JobRunning, store.JobWaiting} {
		t.Run(status, func(t *testing.T) {
			g := newPromoteRig(t)
			id := g.plantActivePromote(t, status)
			if got := g.e.r.PromoteLock(g.m.id); got != (monitor.PromoteLock{ActiveJob: id}) {
				t.Fatalf("%s job's record: %+v, want ActiveJob %s", status, got, id)
			}
		})
	}
}
