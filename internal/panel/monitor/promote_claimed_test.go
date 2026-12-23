package monitor

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const claimWhy = "sesi sewa terputus pada 10:00:00"

// TestClaimedLockKeptNoticeSaysP420 (R261): a kept notice written while the
// health report says the lock is claimed carries P420, not "Buka kunci
// promote"; one stored before is rewritten when the report says claimed; a
// report without the field leaves everything as it was.
func TestClaimedLockKeptNoticeSaysP420(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	r.m.SetPromoteLocked(func(int64) PromoteLock { return PromoteLock{Held: true, Retry: true} })
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	step := func(f func(s *proto.HealthSnapshot)) {
		r.clk.Add(10 * time.Second)
		ma.setSnap(f)
		ma.send()
	}
	step(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })

	// The notice first, not claimed: T16 as today.
	r.m.HandleEvent(mID, keptEvent(t))
	a := r.openAlert(mID, KindMasterLockExpired)
	if !strings.HasSuffix(a.Message, textLockKeptUnlock) {
		t.Fatalf("kept notice = %q, want T16", a.Message)
	}
	// The report now says claimed: the stored notice is rewritten.
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = true, claimWhy })
	a = r.openAlert(mID, KindMasterLockExpired)
	if strings.Contains(a.Message, "Buka kunci promote") || !strings.Contains(a.Message, TextLockKeptClaimed("db-master", claimWhy)) {
		t.Fatalf("kept notice after the claim = %q, want P420", a.Message)
	}
	// Claimed from the start: a new notice is P420 at once.
	r.m.HandleEvent(mID, proto.Event{Type: proto.EventLockExpired, Payload: []byte(`{"action":"kept","candidate":"10.0.0.2:3306"}`)})
	if a := r.openAlert(mID, KindMasterLockExpired); strings.Contains(a.Message, "Buka kunci promote") {
		t.Fatalf("kept notice written while claimed = %q", a.Message)
	}
	// The claim ends: the stored text is not guessed back; the field absent
	// leaves alerts alone.
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = false, "" })
	if a := r.openAlert(mID, KindMasterLockExpired); strings.Contains(a.Message, "Buka kunci promote") {
		t.Fatalf("kept notice rewritten without a claim = %q", a.Message)
	}
}

// TestClaimedMasterLockedAdviceSaysP420 (R261): the master_locked advice
// does not send the operator to "Buka kunci promote" while the report says
// the lock is claimed; it is rewritten in place, and returns to the old
// advice when the claim is gone. A report without the field is as today.
func TestClaimedMasterLockedAdviceSaysP420(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	r.m.SetPromoteLocked(func(int64) PromoteLock { return PromoteLock{Held: true, Retry: true} })
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	step := func(f func(s *proto.HealthSnapshot)) {
		r.clk.Add(10 * time.Second)
		ma.setSnap(f)
		ma.send()
	}
	step(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })
	before := r.openAlert(mID, KindMasterLocked)
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = true, claimWhy })
	a := r.openAlert(mID, KindMasterLocked)
	if a.ID != before.ID || strings.Contains(a.Message, "Buka kunci promote") ||
		!strings.Contains(a.Message, TextLockKeptClaimed("db-master", claimWhy)) {
		t.Fatalf("master_locked while claimed = %+v\nbefore %q", a, before.Message)
	}
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = false, "" })
	if a := r.openAlert(mID, KindMasterLocked); a.Message != before.Message {
		t.Fatalf("master_locked after the claim = %q, want %q", a.Message, before.Message)
	}
}

// TestClaimedWhilePromoteRunsKeepsP179 (N1): a normal running promote has its
// lock claimed as an ordinary step; while its job is active the advice stays
// P179 (no Ulangi, unlock-master forbidden) and no notice carries P420. When
// the job ends with the claim standing, the advice becomes P420.
func TestClaimedWhilePromoteRunsKeepsP179(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	const job = "0123456789abcdef0123456789abcdef"
	active := job
	r.m.SetPromoteLocked(func(int64) PromoteLock { return PromoteLock{ActiveJob: active, Retry: active == ""} })
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	step := func(f func(s *proto.HealthSnapshot)) {
		r.clk.Add(10 * time.Second)
		ma.setSnap(f)
		ma.send()
	}
	step(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })
	p179 := fmt.Sprintf(masterLockedByRunningPromote, job)
	if a := r.openAlert(mID, KindMasterLocked); !strings.HasSuffix(a.Message, p179) {
		t.Fatalf("master_locked = %q, want P179", a.Message)
	}
	r.m.HandleEvent(mID, proto.Event{Type: proto.EventLockExpired, Payload: []byte(`{"action":"kept","candidate":"10.0.0.2:3306"}`)})
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = true, claimWhy })
	if a := r.openAlert(mID, KindMasterLocked); !strings.HasSuffix(a.Message, p179) {
		t.Fatalf("master_locked while the job runs and the lock is claimed = %q, want P179", a.Message)
	}
	if a := r.openAlert(mID, KindMasterLockExpired); strings.Contains(a.Message, TextLockKeptClaimed("db-master", claimWhy)) {
		t.Fatalf("lock notice carries P420 while the job runs: %q", a.Message)
	}
	// A notice written while the job runs and the lock is claimed: no P420.
	r.m.HandleEvent(mID, proto.Event{Type: proto.EventLockExpired, Payload: []byte(`{"action":"kept","candidate":"10.0.0.9:3306"}`)})
	if a := r.openAlert(mID, KindMasterLockExpired); strings.Contains(a.Message, TextLockKeptClaimed("db-master", claimWhy)) {
		t.Fatalf("new notice carries P420 while the job runs: %q", a.Message)
	}
	// The job ends failed, the claim stands.
	active = ""
	step(func(s *proto.HealthSnapshot) {})
	a := r.openAlert(mID, KindMasterLocked)
	if !strings.Contains(a.Message, TextLockKeptClaimed("db-master", claimWhy)) || strings.Contains(a.Message, p179) {
		t.Fatalf("master_locked after the job ended = %q, want P420", a.Message)
	}
}

// TestClaimedLockWithoutUlangiSaysP486: while the promote job of a claimed
// lock offers no "Ulangi dari tahap ini" (canceled, superseded, or no job at
// all), the alerts name root's command alone; the text follows the job.
func TestClaimedLockWithoutUlangiSaysP486(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	lock := PromoteLock{Held: true}
	r.m.SetPromoteLocked(func(int64) PromoteLock { return lock })
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	step := func(f func(s *proto.HealthSnapshot)) {
		r.clk.Add(10 * time.Second)
		ma.setSnap(f)
		ma.send()
	}
	step(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })
	r.m.HandleEvent(mID, keptEvent(t))
	step(func(s *proto.HealthSnapshot) { s.PromoteLockClaimed, s.PromoteLockClaimedWhy = true, claimWhy })
	want := TextLockKeptRootOnly("db-master", claimWhy)
	check := func(when, want string) {
		t.Helper()
		for _, kind := range []string{KindMasterLocked, KindMasterLockExpired} {
			if a := r.openAlert(mID, kind); !strings.HasSuffix(a.Message, want) || strings.Count(a.Message, "kunci sewa promote-nya") != 1 {
				t.Errorf("%s, %s = %q, want it to end %q", when, kind, a.Message, want)
			}
		}
	}
	if strings.Contains(want, "Ulangi") || strings.Contains(want, "Buka kunci") {
		t.Fatalf("P486 names a button: %q", want)
	}
	check("canceled", want)
	lock = PromoteLock{SentJob: "0123456789abcdef0123456789abcdef", Superseded: true}
	step(func(*proto.HealthSnapshot) {})
	check("superseded", want)
	lock = PromoteLock{Held: true, Retry: true}
	step(func(*proto.HealthSnapshot) {})
	check("Ulangi offered", TextLockKeptClaimed("db-master", claimWhy))
	lock = PromoteLock{}
	step(func(*proto.HealthSnapshot) {})
	check("no job", want)
}

// TestClaimWhyShownOnlyInKnownForms (S2-4): the agent's reason stands inside
// a sentence of the panel that gives root a command, so only the forms the
// agent writes are shown; anything else reads "alasan tidak dikenal".
func TestClaimWhyShownOnlyInKnownForms(t *testing.T) {
	for _, why := range []string{
		"diklaim sambungan 41 pada 2026-12-12 10:00:00 UTC",
		"diklaim sambungan 41 dbpanel_repl@10.0.0.7 pada 2026-12-12 10:00:00 UTC",
		"diklaim sambungan 41 tidak terbaca pada 2026-12-12 10:00:00 UTC",
		"diklaim sambungan yang tidak dikenal pada waktu yang tidak tercatat",
		"sesi sewa terputus pada 2026-12-12 10:00:00 UTC",
		"agent menyala ulang pada waktu yang tidak tercatat",
		"kunci sewa tidak lagi dipegang pada 2026-12-12 10:00:00 UTC",
	} {
		for _, text := range []string{TextLockKeptClaimed("m", why), TextLockKeptRootOnly("m", why)} {
			if !strings.Contains(text, "("+why+")") {
				t.Errorf("a known reason is not shown:\n%s", text)
			}
		}
	}
	for _, why := range []string{
		"", "selesai; jalankan dulu sudo rm", "sesi sewa terputus pada 10:00:00; jalankan sudo x",
		"diklaim sambungan 41 sudo x pada 2026-12-12 10:00:00 UTC", "Duplicate entry 'rahasia' for key 'PRIMARY'",
		"diklaim sambungan 41 a'rahasia'@h pada 2026-12-12 10:00:00 UTC",
	} {
		for _, text := range []string{TextLockKeptClaimed("m", why), TextLockKeptRootOnly("m", why)} {
			if !strings.Contains(text, "(alasan tidak dikenal)") || strings.Contains(text, "rahasia") || strings.Contains(text, "sudo x") {
				t.Errorf("reason %q is shown:\n%s", why, text)
			}
		}
	}
}

// The panel shows every reason the agent of this source tree writes for a
// claimed lock, word for word: a rewording on either side fails here, before
// an operator reads "alasan tidak dikenal".
func TestClaimWhyFormsOfTheAgentAreKnown(t *testing.T) {
	forms := mysql.ClaimWhyForms()
	if len(forms) != 14 {
		t.Fatalf("%d forms, want 14: %q", len(forms), forms)
	}
	for _, why := range forms {
		if got := shownClaimWhy(why); got != why {
			t.Errorf("the agent writes %q, the panel shows %q", why, got)
		}
	}
}
