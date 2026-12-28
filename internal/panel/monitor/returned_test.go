package monitor

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func TestQuarantineReading(t *testing.T) {
	ro := proto.HealthSnapshot{MySQLOK: true, ReadOnly: true, SuperReadOnly: true, RolePin: "quarantined",
		StartLock: &proto.StartLockState{Present: true, Locked: true}}
	with := func(f func(*proto.HealthSnapshot)) *proto.HealthSnapshot {
		s := ro
		f(&s)
		return &s
	}
	for _, c := range []struct {
		name           string
		snap           *proto.HealthSnapshot
		broken, locked bool
	}{
		{"no report", nil, false, false},
		{"locked", &ro, false, true},
		{"old agent without a start lock state", with(func(s *proto.HealthSnapshot) { s.StartLock = nil }), false, true},
		{"agent without pins, read-only", with(func(s *proto.HealthSnapshot) { s.RolePin, s.StartLock = "", nil }), false, true},
		{"pinned master", with(func(s *proto.HealthSnapshot) { s.RolePin = "master" }), true, false},
		{"super_read_only off", with(func(s *proto.HealthSnapshot) { s.SuperReadOnly = false }), true, false},
		{"no start lock line", with(func(s *proto.HealthSnapshot) { s.StartLock = &proto.StartLockState{} }), true, false},
		{"MySQL down", with(func(s *proto.HealthSnapshot) { s.MySQLOK = false }), false, false},
		{"pins unreadable", with(func(s *proto.HealthSnapshot) { s.RolePin, s.PinError = "", "rusak" }), false, false},
		{"pinned unassigned, read-only", with(func(s *proto.HealthSnapshot) { s.RolePin = "unassigned" }), false, false},
	} {
		if b, l := QuarantineReading(c.snap); b != c.broken || l != c.locked {
			t.Errorf("%s: broken %v locked %v, want %v %v", c.name, b, l, c.broken, c.locked)
		}
	}
}

// TestQuarantinedStatusFollowsReport: an old master's status says
// hanya-baca only while its report says so.
func TestQuarantinedStatusFollowsReport(t *testing.T) {
	r := newRig(t)
	mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	ma.send()
	r.m.tick()
	if d := r.view(mID).Status.Detail; d != DeriveQuarantined(false).Detail {
		t.Fatalf("locked: detail = %q", d)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin, s.ReadOnly, s.SuperReadOnly = "master", false, false })
	ma.send()
	r.m.tick()
	if st := r.view(mID).Status; st.Detail != textReturnedStatus || st.Severity != SevCrit || st.Code != StatusQuarantined {
		t.Fatalf("returned: status = %+v", st)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.MySQLOK, s.RolePin = false, "quarantined" })
	ma.send()
	r.m.tick()
	if d := r.view(mID).Status.Detail; d != textReturnedUnknown {
		t.Fatalf("MySQL down: detail = %q", d)
	}
}

// TestOldMasterReturnedAlert: one alert, renewed (notified again) when its
// message changes, kept until the writes were checked on a locked server.
func TestOldMasterReturnedAlert(t *testing.T) {
	r := newRig(t)
	mID, pid, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	ma.send()
	r.m.OldMasterReturned(mID, "belum")
	first := r.openAlert(mID, KindMasterReturned)
	if err := r.st.SetAlertNotified(first.ID, 0, r.clk.Now(), "sent", ""); err != nil {
		t.Fatal(err)
	}
	r.m.OldMasterReturned(mID, "belum")
	if a := r.openAlert(mID, KindMasterReturned); a.ID != first.ID || a.TelegramState != "sent" {
		t.Fatalf("same message renewed the alert: %+v", a)
	}
	r.clk.Add(time.Second)
	r.m.OldMasterReturned(mID, "sudah")
	a := r.openAlert(mID, KindMasterReturned)
	if a.Message != "sudah" || a.CloseReason != "" {
		t.Fatalf("renewed alert = %+v", a)
	}
	if n := len(r.alerts(mID, KindMasterReturned)); n != 1 {
		t.Fatalf("%d master_returned alerts, want one", n)
	}
	pending, err := r.st.ListAlertsToNotify()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pending {
		found = found || p.ID == a.ID
	}
	if !found {
		t.Fatalf("the changed alert is not to be notified again: %+v", pending)
	}
	r.m.tick()
	if !r.isOpen(mID, KindMasterReturned) {
		t.Fatal("closed without a check of the writes")
	}
	p, err := r.st.GetPromotion(pid)
	if err != nil {
		t.Fatal(err)
	}
	r.clk.Add(time.Minute)
	b, _ := json.Marshal(map[string]any{"checked_at": r.clk.Now()})
	p.LeftoverJSON = string(b)
	if err := r.st.UpdatePromotion(p); err != nil {
		t.Fatal(err)
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin = "master" })
	ma.send()
	r.m.tick()
	if !r.isOpen(mID, KindMasterReturned) {
		t.Fatal("closed while the server is not locked")
	}
	ma.setSnap(func(s *proto.HealthSnapshot) { s.RolePin = "quarantined" })
	ma.send()
	r.m.tick()
	if r.isOpen(mID, KindMasterReturned) {
		t.Fatal("open after the check, on a locked server")
	}
}
