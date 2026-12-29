package monitor

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The Indonesian texts of the returned old master, letter for letter.
const (
	wantReturnedStatus    = "Master lama setelah promote melapor sebagai master atau tidak baca-saja penuh; jangan biarkan aplikasi menulis ke sini"
	wantOtherPinStatus    = "Master lama setelah promote; MySQL-nya baca-saja, tetapi peran yang dipin di server itu replica, bukan quarantined"
	wantRebuildStatus     = "Master lama setelah promote; sedang dibangun ulang sebagai replika"
	wantReleasedStatusNew = "Master lama setelah promote, terbuka: root membukanya dengan sengaja dan panel tidak menguncinya; pastikan aplikasi hanya menulis ke satu server"
	wantUnknownStatus     = "Master lama setelah promote; terakhir terbaca terbuka dan keadaannya sekarang belum diketahui"
)

// TestQuarantinedStatusFollowsReport: the status and explanation of a
// quarantined server say what its live report says, and nothing more.
func TestQuarantinedStatusFollowsReport(t *testing.T) {
	locked := quarSnap(&proto.StartLockState{Present: true, Locked: true})
	neutral := DeriveQuarantined(false)
	with := func(f func(s *proto.HealthSnapshot)) proto.HealthSnapshot {
		s := locked
		f(&s)
		return s
	}
	for name, c := range map[string]struct {
		snap     proto.HealthSnapshot
		severity Severity
		detail   string
	}{
		"locked": {locked, neutral.Severity, neutral.Detail},
		// A start lock that cannot be read or placed is no return.
		"no start lock": {with(func(s *proto.HealthSnapshot) { s.StartLock = &proto.StartLockState{Reason: "x"} }),
			neutral.Severity, neutral.Detail},
		"MySQL down, pin quarantined": {with(func(s *proto.HealthSnapshot) { s.MySQLOK = false }), neutral.Severity, neutral.Detail},
		"pins unreadable, read-only": {with(func(s *proto.HealthSnapshot) { s.RolePin, s.PinError = "", "role: rusak" }),
			neutral.Severity, neutral.Detail},
		"pinned master":            {with(func(s *proto.HealthSnapshot) { s.RolePin = "master" }), SevCrit, wantReturnedStatus},
		"pinned master MySQL down": {with(func(s *proto.HealthSnapshot) { s.RolePin, s.MySQLOK = "master", false }), SevCrit, wantReturnedStatus},
		"writable":                 {with(func(s *proto.HealthSnapshot) { s.SuperReadOnly = false }), SevCrit, wantReturnedStatus},
		"released": {with(func(s *proto.HealthSnapshot) {
			s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false
			s.QuarantineRecords, s.RootRelease = "ok", "unknown"
		}), SevCrit, wantReleasedStatusNew},
		"pinned replica, read-only": {with(func(s *proto.HealthSnapshot) { s.RolePin = "replica" }), SevWarn, wantOtherPinStatus},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			mID, _, _ := r.quarantined(c.snap)
			r.m.tick()
			st := r.view(mID).Status
			if st.Code != StatusQuarantined || st.Severity != c.severity || st.Detail != c.detail {
				t.Fatalf("status = %+v, want %q %q", st, c.severity, c.detail)
			}
			e, ok := ExplainStatus(st.Code, false)
			if own, has := ExplainQuarantine(st); has {
				e, ok = own, true
			}
			claims := ok && strings.Contains(e.Text, "Panel mengunci MySQL-nya")
			if want := c.detail == neutral.Detail; claims != want {
				t.Fatalf("explanation %q; says the panel locked it = %v, want %v", e.Text, claims, want)
			}
		})
	}
}

// TestQuarantinedStatusDuringRebuild: a rebuild opens MySQL on purpose
// while it loads; a server pinned master is still a return then.
func TestQuarantinedStatusDuringRebuild(t *testing.T) {
	r := newRig(t)
	mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	if err := r.st.CreateJob(store.Job{ID: "j1", Kind: "create_replica", ServerID: mID, ParamsJSON: "{}", CreatedAt: r.clk.Now()}, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.UpdateJob("j1", store.JobRunning, 0, "", r.clk.Now()); err != nil {
		t.Fatal(err)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = false, false })
	ma.send()
	if st := r.view(mID).Status; st.Severity != SevNeutral || st.Detail != wantRebuildStatus {
		t.Fatalf("loading = %+v", st)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin = "master" })
	ma.send()
	if st := r.view(mID).Status; st.Detail != wantReturnedStatus {
		t.Fatalf("pinned master during a rebuild = %+v", st)
	}
	// A rebuild that waits for an approval loads nothing.
	if err := r.st.UpdateJob("j1", store.JobWaiting, 0, "", r.clk.Now()); err != nil {
		t.Fatal(err)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin = "quarantined" })
	ma.send()
	if st := r.view(mID).Status; st.Detail != wantReturnedStatus {
		t.Fatalf("writable while the rebuild waits = %+v", st)
	}
}

// TestMasterReturnedAlertEnds: master_returned stays while the report shows
// the server open or says nothing, and ends once a live report shows it
// fully read-only (after the message could go out), or its role changes.
func TestMasterReturnedAlertEnds(t *testing.T) {
	r := newRig(t)
	mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false })
	ma.send()
	r.m.OldMasterReturned(mID, "satu")
	r.m.OldMasterReturned(mID, "dua")
	if as := r.alerts(mID, KindMasterReturned); len(as) != 1 || as[0].Message != "dua" {
		t.Fatalf("alerts = %+v, want one with the newest message", as)
	}
	step := func(d time.Duration, what string) {
		t.Helper()
		r.clk.Add(d)
		ma.send()
		r.m.tick()
		if !r.isOpen(mID, KindMasterReturned) {
			t.Fatalf("%s: alert closed", what)
		}
	}
	step(3*time.Minute, "still writable")
	ma.setSnap(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })
	step(3*time.Minute, "read-only but pinned master")
	ma.setSnap(func(s *proto.HealthSnapshot) { s.MySQLOK, s.RolePin = false, "quarantined" })
	step(3*time.Minute, "MySQL down")
	ma.setSnap(func(s *proto.HealthSnapshot) { s.MySQLOK = true })
	ma.send()
	// A locked report that went stale proves nothing.
	ma.detach()
	r.clk.Add(10 * time.Minute)
	r.m.tick()
	if !r.isOpen(mID, KindMasterReturned) {
		t.Fatal("closed on a stale report")
	}
	ma.attach()
	ma.send()
	r.m.tick()
	as := r.alerts(mID, KindMasterReturned)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason != "server itu terbaca baca-saja penuh lagi; tulisan yang sempat masuk tidak ada di master baru" {
		t.Fatalf("after locked = %+v", as)
	}

	// A new one is not closed before anyone could be told.
	r.clk.Add(time.Hour)
	ma.send()
	r.m.OldMasterReturned(mID, "tiga")
	r.clk.Add(30 * time.Second)
	ma.send()
	r.m.tick()
	if !r.isOpen(mID, KindMasterReturned) {
		t.Fatal("closed before the message could be sent")
	}
	if err := r.st.SetServerRole(mID, store.RoleUnassigned); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	if r.isOpen(mID, KindMasterReturned) {
		t.Fatal("alert outlives the quarantine")
	}
}

// TestPendingTextsAllowForRefusal: a quarantine is also pending after the
// agent refused it, so no pending text may say only that the agent is out
// of reach.
func TestPendingTextsAllowForRefusal(t *testing.T) {
	e, _ := ExplainStatus(StatusQuarantined, true)
	for _, s := range []string{DeriveQuarantined(true).Detail, e.Text} {
		if !strings.Contains(s, "belum terjangkau atau menolak karantina") {
			t.Errorf("%q", s)
		}
	}
}

// TestReleaseBeforeThePromoteIsNoRelease (I4): a release recorded before the
// promote, on a server only restored since, is not shown as root's doing.
func TestReleaseBeforeThePromoteIsNoRelease(t *testing.T) {
	for name, c := range map[string]struct {
		age  time.Duration // of the release when reported
		want string
	}{
		"before the promote": {time.Hour, wantReturnedStatus},
		"since the promote":  {0, wantReleasedStatusNew},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
			r.clk.Add(time.Minute)
			ma.setSnap(func(s *proto.HealthSnapshot) {
				s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false
				s.ClockUnixMS = r.clk.Now().UnixMilli()
				s.QuarantineRecords, s.RootRelease, s.RootReleaseAt = "ok", "unknown", r.clk.Now().Add(-c.age).Unix()
			})
			ma.send()
			if st := r.view(mID).Status; st.Detail != c.want {
				t.Fatalf("status = %+v, want %q", st, c.want)
			}
		})
	}
}

// TestReturnedOpenNeverClaimsHeld (I5): while master_returned is open, a
// server without a current report is not said to be held read-only.
func TestReturnedOpenNeverClaimsHeld(t *testing.T) {
	claims := func(t *testing.T, st Status) {
		t.Helper()
		e, ok := ExplainStatus(st.Code, false)
		if own, has := ExplainQuarantine(st); has {
			e, ok = own, true
		}
		if st.Detail == DeriveQuarantined(false).Detail || (ok && strings.Contains(e.Text, "Panel mengunci")) {
			t.Fatalf("claims to be held: %+v, %q", st, e.Text)
		}
		if st.Detail != wantUnknownStatus {
			t.Fatalf("status = %+v, want %q", st, wantUnknownStatus)
		}
	}
	setup := func(t *testing.T) (*rig, int64, *fakeAgent) {
		r := newRig(t)
		mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
		ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false })
		ma.send()
		r.m.OldMasterReturned(mID, "x")
		return r, mID, ma
	}
	t.Run("agent gone", func(t *testing.T) {
		r, mID, ma := setup(t)
		ma.detach()
		r.clk.Add(10 * time.Minute)
		r.m.tick()
		claims(t, r.view(mID).Status)
	})
	t.Run("panel restarted", func(t *testing.T) {
		r, mID, ma := setup(t)
		ma.detach()
		r.m = New(Deps{Store: r.st, Hub: r.hub, Publish: r.publish, Now: r.clk.Now})
		r.m.tick()
		claims(t, r.view(mID).Status)
	})
}

// TestReportOlderThanTheSendIgnored: a report received before the quarantine
// was sent says nothing of the server after it.
func TestReportOlderThanTheSendIgnored(t *testing.T) {
	r := newRig(t)
	mID, pid, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false })
	ma.send()
	if st := r.view(mID).Status; st.Detail != wantReturnedStatus {
		t.Fatalf("writable = %+v", st)
	}
	r.clk.Add(time.Second)
	p, err := r.st.GetPromotion(pid)
	if err != nil {
		t.Fatal(err)
	}
	p.ReplicasJSON = `[{"server_id":` + strconv.FormatInt(mID, 10) + `,"role":"old_master","state":"quarantined","tried_at":"` +
		r.clk.Now().UTC().Format(time.RFC3339Nano) + `"}]`
	if err := r.st.UpdatePromotion(p); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	if st := r.view(mID).Status; st.Detail != DeriveQuarantined(false).Detail {
		t.Fatalf("after the send, the old report = %+v", st)
	}
}

// TestPendingQuarantineRootReleased: a pending quarantine is said to be
// held back only for a readable release made after the promote finished,
// also with the agent away; otherwise the pending texts stay.
func TestPendingQuarantineRootReleased(t *testing.T) {
	for name, c := range map[string]struct {
		age        time.Duration // of the release
		records    string
		unfinished bool
		held       bool
		pin        string // "replica": held and not open
	}{
		"after the promote":  {time.Minute, "ok", false, true, ""},
		"before it finished": {time.Hour, "ok", false, false, ""},
		"promote unfinished": {time.Minute, "ok", true, false, ""},
		"records unreadable": {time.Minute, "unreadable", false, false, ""},
		"held, not open":     {time.Minute, "ok", false, true, "replica"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			mID, pid, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
			p, err := r.st.GetPromotion(pid)
			if err != nil {
				t.Fatal(err)
			}
			finished := r.clk.Now()
			if !c.unfinished {
				p.FinishedAt, p.WritableAt = &finished, &finished
			}
			p.ReplicasJSON = `[{"server_id":` + strconv.FormatInt(mID, 10) + `,"role":"old_master","state":"quarantine_pending"}]`
			if err := r.st.UpdatePromotion(p); err != nil {
				t.Fatal(err)
			}
			r.clk.Add(10 * time.Minute)
			ma.setSnap(func(s *proto.HealthSnapshot) {
				s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false
				if c.pin != "" {
					s.RolePin, s.ReadOnly, s.SuperReadOnly = c.pin, true, true
				}
				s.ClockUnixMS = r.clk.Now().UnixMilli()
				s.QuarantineRecords, s.RootRelease, s.RootReleaseAt = c.records, "unknown", r.clk.Now().Add(-c.age).Unix()
			})
			ma.send()
			r.m.tick()
			check := func() {
				t.Helper()
				st := r.view(mID).Status
				topo, err := r.st.GetTopology(p.TopologyID)
				if err != nil {
					t.Fatal(err)
				}
				r.m.mu.Lock()
				partial := r.m.partialMessage(topo, p)
				r.m.mu.Unlock()
				if c.held && !strings.Contains(partial, "tidak mengirim karantina ke sana; Ulangi pun tidak") {
					t.Fatalf("partial %q does not say Ulangi sends no quarantine", partial)
				}
				if c.pin != "" {
					exp, ok := ExplainQuarantine(st)
					text := st.Detail + " " + exp.Text + " " + partial
					if !ok || st.Severity != SevCrit || strings.Contains(text, "membuka") || strings.Contains(text, "dibuka") ||
						!strings.Contains(exp.Advice, "set-role quarantined") {
						t.Fatalf("status = %+v, explanation %+v, partial %q", st, exp, partial)
					}
				} else if c.held {
					if st.Severity != SevCrit || st.Detail != textPendingReleasedStatus ||
						strings.Contains(partial, "belum terjangkau") || !strings.Contains(partial, "membukanya") {
						t.Fatalf("status = %+v, partial %q", st, partial)
					}
				} else if st.Detail != DeriveQuarantined(true).Detail || !strings.Contains(partial, "belum terjangkau") {
					t.Fatalf("status = %+v, partial %q; want the pending texts", st, partial)
				}
			}
			check()
			ma.detach()
			r.clk.Add(10 * time.Minute)
			r.m.tick()
			if c.held {
				check()
			}
		})
	}
}

// TestHeldFutureReleaseWords (E2b M1): a release dated ahead of the server's
// clock still holds the quarantine, and no text claims it came after the
// promote: its age cannot be told.
func TestHeldFutureReleaseWords(t *testing.T) {
	now := time.Now()
	wrote := now.Add(-time.Hour)
	prom := store.Promotion{WritableAt: &wrote}
	for _, pin := range []string{store.RoleMaster, "replica"} {
		snap := &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, ReadOnly: pin == "replica", SuperReadOnly: pin == "replica",
			QuarantineRecords: proto.QuarantineRecordsOK, RootRelease: "unknown", ClockUnixMS: now.UnixMilli(),
			RootReleaseAt: now.Add(time.Hour).Unix()}
		if !HoldsPending(snap, now, prom) {
			t.Fatalf("%s: a future release no longer holds", pin)
		}
		why := HeldBecause(snap)
		if strings.Contains(why, "sesudah master baru") || !strings.Contains(why, "lebih baru daripada jam server itu") {
			t.Errorf("%s: cause = %q", pin, why)
		}
		exp, ok := ExplainQuarantine(Status{Code: StatusQuarantined, Severity: SevCrit, Detail: pendingHeldDetail(snap)})
		if !ok || strings.Contains(exp.Text, "sesudah master baru") || !strings.Contains(exp.Text, "lebih baru daripada jam server itu") {
			t.Errorf("%s: explanation = %+v, %v", pin, exp, ok)
		}
		snap.RootReleaseAt = now.Add(-time.Minute).Unix()
		if why := HeldBecause(snap); !strings.Contains(why, "sesudah master baru bisa ditulisi") {
			t.Errorf("%s: past release: cause = %q", pin, why)
		}
	}
}
