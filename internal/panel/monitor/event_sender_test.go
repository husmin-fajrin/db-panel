package monitor

// R-126: the promote and start lock guards' events are taken only from a
// server whose role in the panel's records can send them.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// guardEvent is one event of the guards and the alert it opens.
type guardEvent struct {
	name string
	ev   func(t *testing.T) proto.Event
	kind string
}

func guardEvents() []guardEvent {
	raw := func(typ, payload string) func(*testing.T) proto.Event {
		return func(*testing.T) proto.Event { return proto.Event{Type: typ, Payload: []byte(payload)} }
	}
	return []guardEvent{
		{"quarantined", raw(proto.EventQuarantined, `{"new_source":"10.0.0.2:3306"}`), KindMasterQuarantined},
		{"lock expired, unlocked", raw(proto.EventLockExpired, `{"action":"unlocked","candidate":"10.0.0.2:3306"}`),
			KindMasterLockExpired},
		{"lock expired, kept", raw(proto.EventLockExpired, `{"action":"kept","candidate":"10.0.0.2:3306"}`),
			KindMasterLockExpired},
		{"lock kept for hosts", raw(proto.EventLockExpired,
			`{"action":"kept","candidate":"10.0.0.2:3306","hosts":["10.0.0.5:3306"]}`), KindMasterLockKept},
		{"lock expired, unreadable", raw(proto.EventLockExpired, "{"), KindMasterLockExpired},
		{"start late", raw(proto.EventQuarantineStart, "{"), KindMasterStartLate},
		{"start failed", raw(proto.EventQuarantineStartFailed, "{"), KindMasterStartBlocked},
	}
}

// Every honest sender loses no alert.
func TestGuardEventsTakenFromHonestSenders(t *testing.T) {
	senders := []struct {
		name  string
		setup func(r *rig) int64
	}{
		// A planned promote: the master is locked, and its guard may act
		// before the panel has swapped the two (a partial promote too).
		{"master being promoted", func(r *rig) int64 {
			mID, topo := r.master("db-master")
			r.replica("db-baru", topo)
			return mID
		}},
		{"old master after the promote", func(r *rig) int64 {
			mID, topo := r.master("db-lama")
			rID := r.replica("db-baru", topo)
			r.promoted(topo, mID, rID, "done", `[{"server_id":`+itoa(mID)+`,"role":"old_master","state":"quarantined"}]`)
			return mID
		}},
		{"old master returning after an emergency promote", func(r *rig) int64 {
			mID, topo := r.master("db-lama")
			rID := r.replica("db-baru", topo)
			r.promoted(topo, mID, rID, "partial",
				`[{"server_id":`+itoa(mID)+`,"role":"old_master","state":"quarantine_pending"}]`)
			return mID
		}},
		{"old master being rebuilt", func(r *rig) int64 {
			mID, topo := r.master("db-lama")
			rID := r.replica("db-baru", topo)
			r.promoted(topo, mID, rID, "done", "")
			if _, err := r.st.AddReplica(topo.ID, mID, nil); err != nil {
				r.t.Fatal(err)
			}
			return mID
		}},
	}
	// The panel has no record of a server deleted and added again: its
	// agent keeps the quarantined pin and its guards go on.
	senders = append(senders, struct {
		name  string
		setup func(r *rig) int64
	}{"unassigned", func(r *rig) int64 { return r.server("db-lepas") }})
	for _, s := range senders {
		for _, g := range guardEvents() {
			t.Run(s.name+"/"+g.name, func(t *testing.T) {
				r := newRig(t)
				id := s.setup(r)
				if !r.m.HandleEvent(id, g.ev(t)) {
					t.Fatal("event not taken")
				}
				if !r.isOpen(id, g.kind) {
					t.Fatalf("%s not open; log:\n%s", g.kind, r.logs.String())
				}
			})
		}
	}
}

func TestGuardEventsDroppedFromWrongRole(t *testing.T) {
	senders := []struct {
		role  string
		setup func(r *rig) int64
	}{
		{store.RoleReplica, func(r *rig) int64 {
			_, topo := r.master("db-master")
			return r.replica("db-replika", topo)
		}},
	}
	for _, s := range senders {
		for _, g := range guardEvents() {
			t.Run(s.role+"/"+g.name, func(t *testing.T) {
				r := newRig(t)
				id := s.setup(r)
				ev := g.ev(t)
				// Taken (never passed on), and nothing opened.
				if !r.m.HandleEvent(id, ev) {
					t.Fatal("event not taken")
				}
				if as := r.alerts(id, g.kind); len(as) != 0 {
					t.Fatalf("alerts = %+v, want none", as)
				}
				log := r.logs.String()
				if !strings.Contains(log, "event dropped") || !strings.Contains(log, "role="+s.role) {
					t.Fatalf("log does not tell the drop:\n%s", log)
				}
				if strings.Contains(log, "10.0.0.2") || strings.Contains(log, "10.0.0.5") {
					t.Fatalf("log carries the agent's text:\n%s", log)
				}
			})
		}
	}
}

// An old master deleted and added again is recorded unassigned: its
// notices open and stay open, and the log says why they were taken.
func TestGuardEventsOfReAddedOldMasterStayOpen(t *testing.T) {
	for _, g := range []guardEvent{guardEvents()[0], guardEvents()[2]} {
		t.Run(g.name, func(t *testing.T) {
			r := newRig(t)
			mID, topo := r.master("db-lama")
			rID := r.replica("db-baru", topo)
			r.promoted(topo, mID, rID, "done", "")
			if err := r.st.DeleteServer(mID); err != nil {
				t.Fatal(err)
			}
			id := r.server("db-lama-lagi")
			r.m.HandleEvent(id, g.ev(t))
			r.clk.Add(time.Minute)
			r.m.tick()
			if !r.isOpen(id, g.kind) {
				t.Fatalf("%s not open; log:\n%s", g.kind, r.logs.String())
			}
			if log := r.logs.String(); !strings.Contains(log, "unassigned server; event taken") {
				t.Fatalf("log does not tell it:\n%s", log)
			}
		})
	}
}

// A wrong-role "unlocked" closes nothing either.
func TestGuardEventFromWrongRoleClosesNothing(t *testing.T) {
	r := newRig(t)
	_, topo := r.master("db-master")
	rID := r.replica("db-replika", topo)
	r.m.raise(rID, KindMasterLockKept, "x")
	r.m.HandleEvent(rID, proto.Event{Type: proto.EventLockExpired,
		Payload: []byte(`{"action":"unlocked","candidate":"10.0.0.2:3306"}`)})
	if !r.isOpen(rID, KindMasterLockKept) {
		t.Fatal("a dropped event closed an alert")
	}
}

// Unreadable is never none: an unread role neither drops the event as if
// the sender were wrong nor passes without a word.
func TestGuardEventWithUnreadRole(t *testing.T) {
	r := newRig(t)
	const unknown = 999
	if !r.m.senderFits(unknown, proto.EventQuarantined) {
		t.Fatal("an unread role dropped the event")
	}
	log := r.logs.String()
	if !strings.Contains(log, "role unread") || strings.Contains(log, "event dropped") {
		t.Fatalf("log:\n%s", log)
	}
	if !errors.Is(func() error { _, err := r.st.GetServer(unknown); return err }(), store.ErrNotFound) {
		t.Fatal("the server exists")
	}
}
