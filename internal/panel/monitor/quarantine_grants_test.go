package monitor

import (
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestQuarantineGrantsAlert (R355): one alert per server; it stays while the
// server is quarantined, or still master in the panel (a planned promote
// quarantines before it records the swap), and ends once it is neither.
func TestQuarantineGrantsAlert(t *testing.T) {
	r := newRig(t)
	mID, _, ma := r.quarantined(quarSnap(&proto.StartLockState{Present: true, Locked: true}))
	ma.send()
	r.m.QuarantineGrants(mID, "satu")
	r.m.QuarantineGrants(mID, "dua")
	if as := r.alerts(mID, KindQuarantineGrants); len(as) != 1 || as[0].Message != "dua" {
		t.Fatalf("alerts = %+v, want one with the newest message", as)
	}
	step := func(role string, open bool) {
		t.Helper()
		if err := r.st.SetServerRole(mID, role); err != nil {
			t.Fatal(err)
		}
		r.clk.Add(3 * time.Minute)
		ma.send()
		r.m.tick()
		if r.isOpen(mID, KindQuarantineGrants) != open {
			t.Fatalf("role %s: open = %v", role, !open)
		}
	}
	step(store.RoleQuarantined, true)
	step(store.RoleUnassigned, false)

	// Still the master of its topology: open.
	old, _ := r.master("db-rencana")
	r.m.QuarantineGrants(old, "lama")
	r.clk.Add(3 * time.Minute)
	r.m.tick()
	if !r.isOpen(old, KindQuarantineGrants) {
		t.Fatal("closed while the server is still the master")
	}

	r.m.QuarantineGrants(mID, "tiga")
	r.m.QuarantineGrants(mID, "")
	if r.isOpen(mID, KindQuarantineGrants) {
		t.Fatal("open after a complete answer")
	}
}
