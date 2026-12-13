package monitor

import (
	"strings"
	"testing"
	"time"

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
