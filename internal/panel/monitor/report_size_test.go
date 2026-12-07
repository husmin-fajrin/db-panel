package monitor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// wsAgent plays an agent over a real WebSocket to the rig's hub, through
// a real hub.WSConn wired as agentapi does it. It answers
// monitor.configure and monitor.snapshot with its snapshot and sends the
// messages handed to send.
type wsAgent struct {
	t    *testing.T
	conn *hub.WSConn

	mu   sync.Mutex
	seq  uint64
	snap proto.HealthSnapshot
	out  chan []byte
}

func (r *rig) wsAgent(id int64, snap proto.HealthSnapshot) *wsAgent {
	t := r.t
	t.Helper()
	a := &wsAgent{t: t, snap: snap, out: make(chan []byte, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer ws.CloseNow()
		ws.SetReadLimit(1 << 20)
		ctx := req.Context()
		var wmu sync.Mutex
		write := func(b []byte) error {
			wmu.Lock()
			defer wmu.Unlock()
			return ws.Write(ctx, websocket.MessageText, b)
		}
		go func() {
			for {
				select {
				case b := <-a.out:
					if write(b) != nil {
						return
					}
				case <-ctx.Done():
					return
				}
			}
		}()
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			env, err := proto.Decode(data)
			if err != nil || env.Kind != proto.KindRequest {
				continue
			}
			result, _ := json.Marshal(a.report())
			b, _ := proto.Encode(proto.Envelope{Kind: proto.KindResponse,
				Response: &proto.Response{ID: env.Request.ID, OK: true, Result: result}})
			if write(b) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	a.conn = hub.NewWSConn(ws, func(ev proto.Event) { r.hub.OnEvent(id, ev) })
	t.Cleanup(func() { a.conn.Close() })
	r.hub.Attach(id, a.conn)
	go func() { <-a.conn.Wait(); r.hub.Detach(id, a.conn) }()
	r.settle() // the monitor.configure answer: the first report
	return a
}

func (a *wsAgent) report() proto.HealthEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	return proto.HealthEvent{Seq: a.seq, Snapshot: a.snap}
}

func (a *wsAgent) event(typ string, payload []byte) {
	b, err := proto.Encode(proto.Envelope{Kind: proto.KindEvent, Event: &proto.Event{Type: typ, Payload: payload}})
	if err != nil {
		a.t.Fatal(err)
	}
	a.out <- b
}

// standIn sends a stand-in for a report of size bytes.
func (a *wsAgent) standIn(size int64) {
	p, _ := json.Marshal(proto.ReportTooLargeEvent{Bytes: size})
	a.event(proto.EventReportTooLarge, p)
}

// sendReport sends the agent's next report as an event; pad, when not
// zero, pads its GTID set to that many bytes of JSON (an agent without
// the stand-in sends it whole).
func (a *wsAgent) sendReport(pad int) {
	he := a.report()
	b, _ := json.Marshal(he)
	if pad > 0 {
		he.Snapshot.GTIDExecuted += strings.Repeat("9", pad-len(b))
		b, _ = json.Marshal(he)
	}
	a.event(proto.EventHealth, b)
}

// waitAlerts waits until server id's alerts of report_too_large match
// open (one open) or not, and returns every one of them (any state).
func (r *rig) waitTooLarge(id int64, open bool) []store.Alert {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := r.st.GetOpenAlert(KindReportTooLarge, id)
		if (err == nil) == open {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("report_too_large open = %v, want %v (err %v)", !open, open, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	all, err := r.st.ListAlerts(time.Time{}, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []store.Alert
	for _, a := range all {
		if a.Kind == KindReportTooLarge && a.ServerID == id {
			out = append(out, a)
		}
	}
	return out
}

// checkKept: the stored report and the view are as they were.
func (r *rig) checkKept(id int64, h store.Health, v View) {
	r.t.Helper()
	got, err := r.st.GetHealth(id)
	if err != nil {
		r.t.Fatal(err)
	}
	if got.SnapshotJSON != h.SnapshotJSON || !got.ReceivedAt.Equal(h.ReceivedAt) || got.Status != h.Status ||
		!got.StatusSince.Equal(h.StatusSince) || got.LockOK != h.LockOK || got.AgentVersion != h.AgentVersion {
		r.t.Fatalf("stored report changed:\n%+v\nwant\n%+v", got, h)
	}
	nv := r.view(id)
	if nv.Snap != v.Snap || !nv.ReceivedAt.Equal(v.ReceivedAt) {
		r.t.Fatal("report in the view replaced")
	}
}

// oversizedRun drives one agent through: first report, two over-limit
// signals (send), then a normal report.
func oversizedRun(t *testing.T, send func(a *wsAgent)) {
	r := newRig(t)
	_, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	a := r.wsAgent(rID, replicaSnap(srcUUID+":1-100"))
	h, err := r.st.GetHealth(rID)
	if err != nil {
		t.Fatalf("first report not stored: %v", err)
	}
	v := r.view(rID)

	send(a)
	alerts := r.waitTooLarge(rID, true)
	if len(alerts) != 1 || alerts[0].Message != reportTooLargeMessage || alerts[0].TopologyID != topo.ID {
		t.Fatalf("alerts = %+v, want one with P75", alerts)
	}
	r.checkKept(rID, h, v)
	send(a)
	time.Sleep(200 * time.Millisecond) // let it arrive
	if alerts := r.waitTooLarge(rID, true); len(alerts) != 1 {
		t.Fatalf("second signal: %d alerts, want the same one", len(alerts))
	}
	r.checkKept(rID, h, v)
	if !r.hub.IsOnline(rID) {
		t.Fatal("agent offline after an oversized report")
	}
	select {
	case <-a.conn.Wait():
		t.Fatal("connection closed")
	default:
	}

	a.sendReport(0)
	alerts = r.waitTooLarge(rID, false)
	if len(alerts) != 1 || alerts[0].ClosedAt == nil {
		t.Fatalf("alerts = %+v, want the one closed", alerts)
	}
	if nv := r.view(rID); nv.Snap == v.Snap {
		t.Fatal("normal report not taken")
	}
}

// TestOversizedStandInKeepsLastReport (Ruling R92): the agent's stand-in
// keeps the connection, leaves the stored report byte for byte, opens
// report_too_large once, and the next report closes it.
func TestOversizedStandInKeepsLastReport(t *testing.T) {
	oversizedRun(t, func(a *wsAgent) { a.standIn(1272319) })
}

// TestOversizedReportFromOldAgentKeepsLastReport (Ruling R92): a report
// over 64 KiB from an agent without the stand-in does the same.
func TestOversizedReportFromOldAgentKeepsLastReport(t *testing.T) {
	oversizedRun(t, func(a *wsAgent) { a.sendReport(100 << 10) })
}

// TestOversizedAlertNotOpenedOrClosedByRestart: report_too_large follows
// what the panel heard since it started: a periodic report taken closes
// it (a command answer does not, Ruling R95), and with nothing heard yet
// an open one stays open.
func TestOversizedAlertNotOpenedOrClosedByRestart(t *testing.T) {
	r := newRig(t)
	id, topo := r.master("db-master")
	if _, err := r.st.OpenAlert(store.Alert{Kind: KindReportTooLarge, ServerID: id, TopologyID: topo.ID,
		OpenedAt: r.clk.Now(), Message: reportTooLargeMessage}); err != nil {
		t.Fatal(err)
	}
	r.m.Evaluate(r.clk.Now())
	if _, err := r.st.GetOpenAlert(KindReportTooLarge, id); err != nil {
		t.Fatalf("open alert closed with nothing heard: %v", err)
	}
	a := r.agent(id, true, masterSnap(srcUUID+":1-100")).attach()
	if _, err := r.st.GetOpenAlert(KindReportTooLarge, id); err != nil {
		t.Fatalf("alert closed by the monitor.configure answer: %v", err)
	}
	a.send()
	if _, err := r.st.GetOpenAlert(KindReportTooLarge, id); err == nil {
		t.Fatal("alert kept open after a periodic report was taken")
	}
}

func (a *wsAgent) setSnap(f func(s *proto.HealthSnapshot)) {
	a.mu.Lock()
	f(&a.snap)
	a.mu.Unlock()
}

// TestCommandAnswerKeepsTooLargeAlert (Ruling R95): a command answer the
// panel takes (here Periksa sekarang) refreshes the stored report as
// before, but report_too_large is about the periodic reports: it stays
// open until a periodic report is taken.
func TestCommandAnswerKeepsTooLargeAlert(t *testing.T) {
	r := newRig(t)
	_, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	a := r.wsAgent(rID, replicaSnap(srcUUID+":1-100"))
	h, err := r.st.GetHealth(rID)
	if err != nil {
		t.Fatal(err)
	}
	a.standIn(100 << 10)
	r.waitTooLarge(rID, true)

	a.setSnap(func(s *proto.HealthSnapshot) { s.UptimeSec = 2000 })
	if err := r.m.CheckNow(context.Background(), rID); err != nil {
		t.Fatalf("CheckNow: %v", err)
	}
	got, err := r.st.GetHealth(rID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SnapshotJSON == h.SnapshotJSON || !strings.Contains(got.SnapshotJSON, `"uptime_sec":2000`) {
		t.Fatalf("answer not stored: %s", got.SnapshotJSON)
	}
	if v := r.view(rID); v.Snap == nil || v.Snap.UptimeSec != 2000 {
		t.Fatal("answer not in the view")
	}
	if alerts := r.waitTooLarge(rID, true); len(alerts) != 1 || alerts[0].ClosedAt != nil {
		t.Fatalf("alerts = %+v, want the one still open after a command answer", alerts)
	}
	r.m.Evaluate(r.clk.Now())
	if _, err := r.st.GetOpenAlert(KindReportTooLarge, rID); err != nil {
		t.Fatalf("alert closed by evaluate after a command answer: %v", err)
	}

	a.sendReport(0)
	if alerts := r.waitTooLarge(rID, false); len(alerts) != 1 || alerts[0].ClosedAt == nil {
		t.Fatalf("alerts = %+v, want it closed by the periodic report", alerts)
	}
}
