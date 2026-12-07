package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// brokenAgent is an agent whose monitor.configure fails; it reports only
// through emit, as its own monitor would.
type brokenAgent struct {
	r    *rig
	id   int64
	conn hub.Conn
	seq  uint64
}

func (r *rig) brokenAgent(id int64) *brokenAgent {
	reg := commands.NewRegistry()
	reg.Register("probe", func(context.Context, json.RawMessage) (any, error) { return proto.ProbeResult{}, nil })
	reg.Register("monitor.configure", func(context.Context, json.RawMessage) (any, error) {
		return nil, errors.New("monitor belum siap")
	})
	a := &brokenAgent{r: r, id: id}
	a.conn = hub.NewLocalConn(reg, func(ev proto.Event) { r.hub.OnEvent(id, ev) })
	return a
}

func (a *brokenAgent) attach() *brokenAgent {
	a.r.hub.Attach(a.id, a.conn)
	a.r.settle()
	return a
}

func (a *brokenAgent) detach() { a.r.hub.Detach(a.id, a.conn) }

// send reports snap, live or from the backlog, taken ago before now.
func (a *brokenAgent) send(snap proto.HealthSnapshot, backlog bool, ago time.Duration) {
	a.seq++
	b, err := json.Marshal(proto.HealthEvent{Seq: a.seq, Backlog: backlog, TakenAgoMS: ago.Milliseconds(), Snapshot: snap})
	if err != nil {
		a.r.t.Fatal(err)
	}
	a.r.hub.OnEvent(a.id, proto.Event{Type: proto.EventHealth, Payload: b})
}

func (r *rig) wantStatus(id int64, code string, sev Severity) View {
	r.t.Helper()
	v := r.view(id)
	if v.Status.Code != code || v.Status.Severity != sev {
		r.t.Fatalf("server %d: status %q (%v) %q; want %q (%v)", id, v.Status.Code, v.Status.Severity, v.Status.Detail, code, sev)
	}
	return v
}

// wantOffline fails unless id's status comes from its agent's absence:
// Agent offline, or a master presumed down because of it.
func (r *rig) wantOffline(id int64) View {
	r.t.Helper()
	v := r.view(id)
	if !offlineStatus(v.Status) {
		r.t.Fatalf("server %d: status %q %q; want Agent offline", id, v.Status.Code, v.Status.Detail)
	}
	return v
}

// TestReconnectShowsWaitingFirstReport: an agent that connects again
// after its server went Agent offline shows "Menunggu laporan pertama" at
// once, even when monitor.configure fails, until a live report arrives;
// a backlog report is no fresh one. Silent for longer than a report may
// be late, it is Agent offline again. A reconnect within the grace keeps
// the status it had.
func TestReconnectShowsWaitingFirstReport(t *testing.T) {
	r := newRig(t)
	mID, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	r.wantStatus(mID, StatusHealthy, SevOK)
	r.wantStatus(rID, StatusSynced, SevOK)

	ma.detach()
	ra.detach()
	r.clk.Add(time.Minute)
	r.m.tick()
	r.wantOffline(mID)
	r.wantStatus(rID, StatusAgentOffline, SevCrit)
	if !r.isOpen(rID, KindAgentOffline) {
		t.Fatal("agent_offline not open")
	}

	// Back, but monitor.configure fails: waiting at once, no tick needed.
	r.clk.Add(time.Second)
	mb := r.brokenAgent(mID).attach()
	rb := r.brokenAgent(rID).attach()
	v := r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	if v.Status.Detail == "" {
		t.Error("waiting status has no detail")
	}
	r.wantStatus(rID, StatusAwaitingReport, SevNeutral)
	if ups := r.healthUpdates(mID); ups[len(ups)-1]["status"] != StatusAwaitingReport || ups[len(ups)-1]["severity"] != "neutral" {
		t.Errorf("last health_update = %v, want the waiting status", ups[len(ups)-1])
	}
	evs := r.events(rID, kindStatus)
	if last := evs[len(evs)-1]; last.FromStatus != StatusAgentOffline || last.ToStatus != StatusAwaitingReport {
		t.Errorf("last status event %s → %s", last.FromStatus, last.ToStatus)
	}
	r.clk.Add(5 * time.Second)
	r.m.tick()
	r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	r.wantStatus(rID, StatusAwaitingReport, SevNeutral)
	if !r.isOpen(rID, KindAgentOffline) {
		t.Error("agent_offline closed before the agent reported")
	}

	// A backlog report is not fresh; the next live one is.
	old := masterSnap(srcUUID + ":1-100")
	mb.send(old, true, 2*time.Minute)
	r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	mb.send(masterSnap(srcUUID+":1-120"), false, 0)
	r.wantStatus(mID, StatusHealthy, SevOK)
	rb.send(replicaSnap(srcUUID+":1-120"), false, 0)
	r.wantStatus(rID, StatusSynced, SevOK)
	if r.isOpen(rID, KindAgentOffline) {
		t.Error("agent_offline still open after a live report")
	}

	// Connected again but silent: waiting for as long as a report may be
	// late, then Agent offline.
	mb.detach()
	r.clk.Add(time.Minute)
	r.m.tick()
	r.wantOffline(mID)
	mb = r.brokenAgent(mID).attach()
	r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	r.clk.Add(r.m.settings.StaleAfter)
	r.m.tick()
	r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	r.clk.Add(time.Second)
	r.m.tick()
	r.wantOffline(mID)
	mb.send(masterSnap(srcUUID+":1-130"), false, 0)
	r.wantStatus(mID, StatusHealthy, SevOK)

	// A reconnect within the grace: the status stays, no waiting.
	n := len(r.events(mID, kindStatus))
	mb.detach()
	r.clk.Add(10 * time.Second)
	r.m.tick()
	r.brokenAgent(mID).attach()
	r.m.tick()
	r.wantStatus(mID, StatusHealthy, SevOK)
	if evs := r.events(mID, kindStatus); len(evs) != n {
		t.Errorf("status events after a quick reconnect: %+v", evs[n:])
	}
}

// TestReconnectWithoutAnyReport: a server never reported on goes Agent
// offline after the grace; once its agent connects it waits for the first
// report, and after as long as a report may be late without one it is
// Agent offline again.
func TestReconnectWithoutAnyReport(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	r.clk.Add(time.Minute)
	r.m.tick()
	r.wantOffline(mID)
	a := r.brokenAgent(mID).attach()
	r.wantStatus(mID, StatusAwaitingReport, SevNeutral)
	r.clk.Add(r.m.settings.StaleAfter + time.Second)
	r.m.tick()
	if v := r.wantStatus(mID, StatusAgentOffline, SevCrit); !strings.Contains(v.Status.Detail, "belum mengirim laporan") {
		t.Errorf("detail %q", v.Status.Detail)
	}
	a.send(masterSnap(srcUUID+":1-5"), false, 0)
	r.wantStatus(mID, StatusHealthy, SevOK)
}

// TestIngestRedactsErrors: MySQL's error texts quote row data; the panel
// keeps them only censored, in the stored snapshot, the view, the
// timeline and the alerts.
func TestIngestRedactsErrors(t *testing.T) {
	r := newRig(t)
	mID, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	r.wantStatus(rID, StatusSynced, SevOK)

	ra.setSnap(func(s *proto.HealthSnapshot) {
		rs := s.Replica
		rs.SQLRunning, rs.LastSQLErrno = "No", 1062
		rs.LastSQLError = "Could not execute Write_rows event on table rs.pasien; Duplicate entry 'Budi' for key 'nama', " +
			"Error_code: 1062; the event's master log binlog.000003, end_log_pos 123456789"
		rs.IORunning, rs.LastIOErrno = "No", 1236
		rs.LastIOError = `Got fatal error 1236 from source: "O\"Brien" 'a''b'`
	})
	ra.send()
	ma.setSnap(func(s *proto.HealthSnapshot) {
		*s = proto.HealthSnapshot{MySQLError: `Error 1062: Duplicate entry 'O\'Budi' for key 'nama'`}
	})
	ma.send()
	if v := r.view(mID); v.Status.Code != StatusUnreachable || v.Status.Detail != "Error 1062: Duplicate entry '…' for key '…'" {
		t.Errorf("master status = %+v, want unreachable with the censored error", v.Status)
	}
	r.clk.Add(time.Minute)
	ma.send()
	ra.send()

	for _, id := range []int64{mID, rID} {
		h, err := r.st.GetHealth(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"Budi", "Brien", "a''b"} {
			if strings.Contains(h.SnapshotJSON, leak) {
				t.Errorf("server %d snapshot_json holds %q: %s", id, leak, h.SnapshotJSON)
			}
		}
		for _, ev := range r.events(id, "") {
			if strings.Contains(ev.Detail, "Budi") {
				t.Errorf("status event holds Budi: %+v", ev)
			}
		}
		v := r.view(id)
		if b, _ := json.Marshal(v); strings.Contains(string(b), "Budi") {
			t.Errorf("view of %d holds Budi: %s", id, b)
		}
	}
	h, _ := r.st.GetHealth(rID)
	for _, kept := range []string{"Duplicate entry '…' for key '…'", "end_log_pos 123456789", "the event's master log"} {
		if !strings.Contains(h.SnapshotJSON, kept) {
			t.Errorf("replica snapshot_json lost %q: %s", kept, h.SnapshotJSON)
		}
	}
	alerts, err := r.st.ListOpenAlerts()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		if strings.Contains(a.Message, "Budi") {
			t.Errorf("alert %s holds Budi: %s", a.Kind, a.Message)
		}
	}
}

// TestResolveQuarantinedWithRow (spec 5.1, "Monitor"): the role is read
// before the replica row, so a quarantined server with a row (a rebuild
// running, or failed before its settle) is judged as an old master: its
// start lock is judged (master_start_unguarded opens from a report without
// one), its status is DeriveQuarantined, and the replica rules close with
// the reason of an old master.
func TestResolveQuarantinedWithRow(t *testing.T) {
	for _, state := range []string{store.ReplicaCreating, store.ReplicaFailed} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t)
			mID, topo := r.master("db-lama")
			rID := r.replica("db-baru", topo)
			r.promoted(topo, mID, rID, "done", "")
			// The rebuild added db-lama's row; its role stays quarantined.
			if _, err := r.st.AddReplica(topo.ID, mID, nil); err != nil {
				t.Fatal(err)
			}
			if state == store.ReplicaFailed {
				if err := r.st.SetReplicaState(mID, store.ReplicaFailed, "gagal"); err != nil {
					t.Fatal(err)
				}
			}
			if srv, err := r.st.GetServer(mID); err != nil || srv.Role != store.RoleQuarantined {
				t.Fatalf("db-lama role = %q (%v), want quarantined", srv.Role, err)
			}
			if _, err := r.st.OpenAlert(store.Alert{Kind: KindReplicaStopped, ServerID: mID, TopologyID: topo.ID,
				OpenedAt: r.clk.Now(), Message: "Replikasi berhenti."}); err != nil {
				t.Fatal(err)
			}
			r.agent(mID, true, quarSnap(nil)).attach()
			r.m.tick()
			v := r.view(mID)
			if v.Role != store.RoleQuarantined || v.Status.Code != StatusQuarantined {
				t.Fatalf("view = role %q status %q, want quarantined and %q", v.Role, v.Status.Code, StatusQuarantined)
			}
			if !r.isOpen(mID, KindMasterStartUnguarded) {
				t.Fatal("master_start_unguarded did not open from a report without a start lock")
			}
			as := r.alerts(mID, KindReplicaStopped)
			if len(as) != 1 || as[0].ClosedAt == nil || !strings.Contains(as[0].CloseReason, "server menjadi master lama") {
				t.Fatalf("replica_stopped = %+v, want closed as an old master", as)
			}
		})
	}
}

// agentEvents are the server's agent connection events, oldest first.
func (r *rig) agentEvents(id int64) []string {
	var out []string
	for _, e := range r.events(id, kindAgent) {
		out = append(out, e.Detail)
	}
	return out
}

// TestStatusEventsLimited: an agent that connects and drops 50 times in a
// few minutes leaves 20 connection events and one P37 naming when the
// window ends; every connection is still taken by the hub, the status
// still follows the connection, and after the window the first change is
// recorded as usual.
func TestStatusEventsLimited(t *testing.T) {
	// A fixed zone ahead of UTC (WIB): P37 shows the window's end in the
	// panel's local time. Set before the rig starts anything; put back
	// after it has stopped.
	local := time.Local
	time.Local = time.FixedZone("WIB", 7*3600)
	t.Cleanup(func() { time.Local = local })
	r := newRig(t)
	id, _ := r.master("db-master")
	a := r.agent(id, true, masterSnap(srcUUID+":1-100"))
	start := r.clk.Now()
	for i := range 50 {
		a.attach()
		if !r.hub.IsOnline(id) {
			t.Fatalf("connection %d not taken by the hub", i+1)
		}
		r.clk.Add(time.Second)
		a.detach()
		r.clk.Add(time.Second)
	}
	a.attach() // the 51st connection
	if !r.hub.IsOnline(id) {
		t.Fatal("the last connection was not taken by the hub")
	}
	got := r.agentEvents(id)
	// The rig starts at 09:00 UTC, 16:00 WIB: the window ends at 16:10.
	if !start.Equal(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("rig clock starts at %v", start)
	}
	want := "Sambungan agent putus-sambung terlalu sering; perubahan berikutnya sampai pukul 16:10 tidak dicatat satu per satu."
	if len(got) != maxStatusEvents+1 || got[maxStatusEvents] != want ||
		got[0] != "Agent terhubung" || got[1] != "Agent terputus" {
		t.Fatalf("agent events (%d) = %q; want %d then %q", len(got), got, maxStatusEvents, want)
	}
	if textStatusEventsCut != "Sambungan agent putus-sambung terlalu sering; perubahan berikutnya sampai pukul %s tidak dicatat satu per satu." {
		t.Fatalf("P37 = %q", textStatusEventsCut)
	}

	// The status is not read from the events: dropped past the grace, the
	// master is judged by its agent's absence though no event says so.
	a.detach()
	r.clk.Add(offlineGrace + time.Second)
	r.m.tick()
	if v := r.view(id); !v.AgentAway() || v.Status.Severity != SevCrit {
		t.Fatalf("status after the last drop = %+v, want the agent's absence", v.Status)
	}
	if n := len(r.agentEvents(id)); n != maxStatusEvents+1 {
		t.Fatalf("agent events = %d, want still %d", n, maxStatusEvents+1)
	}

	// The window over, the next change is recorded as usual.
	r.clk.Set(start.Add(statusEventsWindow))
	a.attach()
	got = r.agentEvents(id)
	if len(got) != maxStatusEvents+2 || got[len(got)-1] != "Agent terhubung" {
		t.Fatalf("agent events after the window = %q", got)
	}
}

// TestStatusEventsLimitedClockSetBack: the clock set back while the
// events are cut starts a new window at once (no lock-up), and a jump
// forward does too.
func TestStatusEventsLimitedClockSetBack(t *testing.T) {
	r := newRig(t)
	id, _ := r.master("db-master")
	a := r.agent(id, true, masterSnap(srcUUID+":1-100"))
	blink := func(n int) {
		for range n {
			a.attach()
			r.clk.Add(time.Second)
			a.detach()
			r.clk.Add(time.Second)
		}
	}
	blink(15) // 30 events: 20, P37, 9 skipped
	if n := len(r.agentEvents(id)); n != maxStatusEvents+1 {
		t.Fatalf("agent events = %d, want %d", n, maxStatusEvents+1)
	}
	r.clk.Add(-time.Hour)
	blink(1)
	// Listed by time: the two new events come first.
	if got := r.agentEvents(id); len(got) != maxStatusEvents+3 || got[0] != "Agent terhubung" || got[1] != "Agent terputus" {
		t.Fatalf("agent events after the clock was set back = %q", got)
	}
	r.clk.Add(48 * time.Hour)
	blink(1)
	if n := len(r.agentEvents(id)); n != maxStatusEvents+5 {
		t.Fatalf("agent events after a jump forward = %d, want %d", n, maxStatusEvents+5)
	}
}
