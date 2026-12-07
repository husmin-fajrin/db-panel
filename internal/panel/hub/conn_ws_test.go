package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// startFakeAgent serves a WebSocket endpoint that plays the agent: serve runs
// with the accepted connection and the handler returns when serve does. It
// returns a WSConn dialled to that endpoint, closed at test cleanup.
func startFakeAgent(t *testing.T, onEvent func(proto.Event), serve func(ctx context.Context, ws *websocket.Conn)) *WSConn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer ws.CloseNow()
		serve(r.Context(), ws)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c := NewWSConn(ws, onEvent)
	t.Cleanup(func() { c.Close() })
	return c
}

// readRequest reads one envelope from the panel and returns its request.
func readRequest(ctx context.Context, ws *websocket.Conn) (*proto.Request, error) {
	_, data, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	env, err := proto.Decode(data)
	if err != nil {
		return nil, err
	}
	if env.Kind != proto.KindRequest {
		return nil, errors.New("not a request: " + env.Kind)
	}
	return env.Request, nil
}

func writeEnvelope(ctx context.Context, ws *websocket.Conn, env proto.Envelope) error {
	data, err := proto.Encode(env)
	if err != nil {
		return err
	}
	return ws.Write(ctx, websocket.MessageText, data)
}

// drain reads until the connection fails, never replying.
func drain(ctx context.Context, ws *websocket.Conn, got chan<- string) {
	for {
		req, err := readRequest(ctx, ws)
		if err != nil {
			return
		}
		if got != nil {
			got <- req.ID
		}
	}
}

func TestWSConnCallRoundTrip(t *testing.T) {
	c := startFakeAgent(t, nil, func(ctx context.Context, ws *websocket.Conn) {
		for {
			req, err := readRequest(ctx, ws)
			if err != nil {
				return
			}
			var resp proto.Response
			if req.Cmd == "fail" {
				resp = proto.ErrorResponse(req.ID, proto.CodeBadParams, "parameter salah")
			} else {
				resp, err = proto.NewResponse(req.ID, map[string]any{"cmd": req.Cmd, "id": req.ID, "params": req.Params})
				if err != nil {
					t.Errorf("NewResponse: %v", err)
					return
				}
			}
			if err := writeEnvelope(ctx, ws, proto.Envelope{Kind: proto.KindResponse, Response: &resp}); err != nil {
				return
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var out struct {
		Cmd    string          `json:"cmd"`
		ID     string          `json:"id"`
		Params json.RawMessage `json:"params"`
	}
	if err := c.Call(ctx, "probe", map[string]int{"n": 1}, &out); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if out.Cmd != "probe" || string(out.Params) != `{"n":1}` {
		t.Errorf("result = %+v", out)
	}
	if len(out.ID) != 32 {
		t.Errorf("request ID %q: want 32 hex chars", out.ID)
	}

	err := c.Call(ctx, "fail", nil, nil)
	var pe *proto.Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v (%T), want *proto.Error", err, err)
	}
	if pe.Code != proto.CodeBadParams || pe.Message != "parameter salah" {
		t.Errorf("error = %+v", pe)
	}
}

func TestWSConnEventDelivered(t *testing.T) {
	events := make(chan proto.Event, 1)
	startFakeAgent(t, func(ev proto.Event) { events <- ev }, func(ctx context.Context, ws *websocket.Conn) {
		ev := proto.Event{Type: "job.progress", JobID: "j1", Payload: json.RawMessage(`{"pct":50}`)}
		if err := writeEnvelope(ctx, ws, proto.Envelope{Kind: proto.KindEvent, Event: &ev}); err != nil {
			t.Errorf("write event: %v", err)
			return
		}
		drain(ctx, ws, nil)
	})

	select {
	case ev := <-events:
		if ev.Type != "job.progress" || ev.JobID != "j1" || string(ev.Payload) != `{"pct":50}` {
			t.Errorf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event not delivered")
	}
}

func TestWSConnCallTimeout(t *testing.T) {
	c := startFakeAgent(t, nil, func(ctx context.Context, ws *websocket.Conn) {
		drain(ctx, ws, nil)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.Call(ctx, "probe", nil, nil)
	var pe *proto.Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v (%T), want *proto.Error", err, err)
	}
	if pe.Code != proto.CodeTimeout || pe.Message != "batas waktu perintah habis" {
		t.Errorf("error = %+v", pe)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Call took %v", d)
	}

	c.mu.Lock()
	n := len(c.pending)
	c.mu.Unlock()
	if n != 0 {
		t.Errorf("pending calls left after timeout: %d", n)
	}
}

func TestWSConnCloseFailsPending(t *testing.T) {
	got := make(chan string, 1)
	c := startFakeAgent(t, nil, func(ctx context.Context, ws *websocket.Conn) {
		drain(ctx, ws, got)
	})

	errc := make(chan error, 1)
	go func() { errc <- c.Call(context.Background(), "probe", nil, nil) }()

	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("agent never received the request")
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}

	select {
	case err := <-errc:
		var pe *proto.Error
		if !errors.As(err, &pe) {
			t.Fatalf("err = %v (%T), want *proto.Error", err, err)
		}
		if pe.Code != proto.CodeOffline || pe.Message != "koneksi agent terputus" {
			t.Errorf("error = %+v", pe)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending Call not failed by Close")
	}

	select {
	case <-c.Wait():
	case <-time.After(5 * time.Second):
		t.Fatal("Wait() not closed after Close")
	}

	err := c.Call(context.Background(), "probe", nil, nil)
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.CodeOffline {
		t.Errorf("Call after Close: err = %v, want CodeOffline", err)
	}
	if !errors.Is(err, ErrOffline) {
		t.Errorf("Call after Close: errors.Is(%v, ErrOffline) = false", err)
	}
}

func TestWSConnAgentDisconnect(t *testing.T) {
	c := startFakeAgent(t, nil, func(ctx context.Context, ws *websocket.Conn) {
		if _, err := readRequest(ctx, ws); err != nil {
			return
		}
		ws.Close(websocket.StatusGoingAway, "")
	})

	err := c.Call(context.Background(), "probe", nil, nil)
	var pe *proto.Error
	if !errors.As(err, &pe) || pe.Code != proto.CodeOffline {
		t.Errorf("err = %v, want CodeOffline", err)
	}
	select {
	case <-c.Wait():
	case <-time.After(5 * time.Second):
		t.Fatal("Wait() not closed after agent disconnect")
	}
}

func TestWSConnCancelledCallKeepsConn(t *testing.T) {
	c := startFakeAgent(t, nil, func(ctx context.Context, ws *websocket.Conn) {
		for {
			req, err := readRequest(ctx, ws)
			if err != nil {
				return
			}
			resp, err := proto.NewResponse(req.ID, req.Cmd)
			if err != nil {
				t.Errorf("NewResponse: %v", err)
				return
			}
			if err := writeEnvelope(ctx, ws, proto.Envelope{Kind: proto.KindResponse, Response: &resp}); err != nil {
				return
			}
		}
	})

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for range 10 {
		err := c.Call(cancelled, "probe", nil, nil)
		var pe *proto.Error
		if !errors.As(err, &pe) || pe.Code != proto.CodeTimeout {
			t.Fatalf("cancelled Call: err = %v, want CodeTimeout", err)
		}
	}

	ctx, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	var out string
	if err := c.Call(ctx, "probe", nil, &out); err != nil {
		t.Fatalf("Call after cancelled calls: %v", err)
	}
	if out != "probe" {
		t.Errorf("result = %q", out)
	}
	select {
	case <-c.Wait():
		t.Fatal("connection closed by a cancelled Call")
	default:
	}
}

// sizedEvent encodes an event envelope of exactly size bytes (its payload
// is a JSON string padded to fit).
func sizedEvent(t *testing.T, size int) []byte {
	t.Helper()
	enc := func(pad int) []byte {
		ev := proto.Event{Type: "job.log", JobID: "j1", Payload: json.RawMessage(`"` + strings.Repeat("x", pad) + `"`)}
		b, err := proto.Encode(proto.Envelope{Kind: proto.KindEvent, Event: &ev})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := enc(size - len(enc(0)))
	if len(b) != size {
		t.Fatalf("event is %d bytes, want %d", len(b), size)
	}
	return b
}

// TestReadLimitOneMiB (SEC-34): a message of 1 MiB from an agent is read,
// one byte more drops the connection.
func TestReadLimitOneMiB(t *testing.T) {
	if readLimit != 1<<20 {
		t.Fatalf("readLimit = %d, want 1 MiB", readLimit)
	}
	if proto.MaxMessageBytes != readLimit {
		t.Fatalf("proto.MaxMessageBytes = %d, want the read limit %d", proto.MaxMessageBytes, readLimit)
	}
	events := make(chan proto.Event, 2)
	fits, over := sizedEvent(t, 1<<20), sizedEvent(t, 1<<20+1)
	c := startFakeAgent(t, func(ev proto.Event) { events <- ev }, func(ctx context.Context, ws *websocket.Conn) {
		for _, b := range [][]byte{fits, over} {
			if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
				return
			}
		}
		drain(ctx, ws, nil)
	})

	select {
	case ev := <-events:
		if len(ev.Payload) < 1<<19 {
			t.Errorf("1 MiB event payload = %d bytes", len(ev.Payload))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("1 MiB event not delivered")
	}
	select {
	case <-c.Wait():
	case <-time.After(5 * time.Second):
		t.Fatal("connection kept after a message over 1 MiB")
	}
	select {
	case <-events:
		t.Fatal("message over 1 MiB delivered")
	default:
	}
}

// healthEnvelope encodes a monitor.snapshot event whose payload is a
// HealthEvent with a GTID set padded to payloadSize bytes.
func healthEnvelope(t *testing.T, payloadSize int) []byte {
	t.Helper()
	enc := func(pad int) []byte {
		he := proto.HealthEvent{Seq: 1, Snapshot: proto.HealthSnapshot{MySQLOK: true,
			GTIDExecuted: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-" + strings.Repeat("9", pad)}}
		b, err := json.Marshal(he)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	p := enc(payloadSize - len(enc(0)))
	if len(p) != payloadSize {
		t.Fatalf("payload is %d bytes, want %d", len(p), payloadSize)
	}
	b, err := proto.Encode(proto.Envelope{Kind: proto.KindEvent, Event: &proto.Event{Type: proto.EventHealth, Payload: p}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// standInEnvelope encodes an agent's stand-in for a report of size bytes.
func standInEnvelope(t *testing.T, size int64) []byte {
	t.Helper()
	p, _ := json.Marshal(proto.ReportTooLargeEvent{Bytes: size})
	b, err := proto.Encode(proto.Envelope{Kind: proto.KindEvent, Event: &proto.Event{Type: proto.EventReportTooLarge, Payload: p}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// agentOverWS attaches a fake agent that sends msgs, 50 ms apart, to a
// real Hub over a real WSConn, wired as agentapi does it; closeErr gets
// the error that ends the agent's read once the messages are sent.
func agentOverWS(t *testing.T, msgs ...[]byte) (h *Hub, l *fakeListener, c *WSConn, closeErr chan error) {
	t.Helper()
	l = &fakeListener{}
	h = New(l)
	closeErr = make(chan error, 1)
	c = startFakeAgent(t, func(ev proto.Event) { h.OnEvent(7, ev) }, func(ctx context.Context, ws *websocket.Conn) {
		for _, b := range msgs {
			if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
				closeErr <- err
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		_, _, err := ws.Read(ctx)
		closeErr <- err
	})
	h.Attach(7, c)
	go func() { <-c.Wait(); h.Detach(7, c) }()
	return h, l, c, closeErr
}

// standIns are the stand-ins the listener got for server 7.
func (l *fakeListener) standIns(t *testing.T) []proto.ReportTooLargeEvent {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []proto.ReportTooLargeEvent
	for i, ev := range l.events {
		if l.eventIDs[i] != 7 || ev.Type != proto.EventReportTooLarge {
			continue
		}
		var p proto.ReportTooLargeEvent
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func waitEvents(t *testing.T, l *fakeListener, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.mu.Lock()
		got := len(l.events)
		l.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("listener got %d events, want %d", got, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestOversizedStandInKeepsConnection (Ruling R92): an agent's stand-in
// reaches the listener and the connection stays up.
func TestOversizedStandInKeepsConnection(t *testing.T) {
	h, l, c, _ := agentOverWS(t, standInEnvelope(t, 1272319))
	waitEvents(t, l, 1)
	if got := l.standIns(t); len(got) != 1 || got[0].Bytes != 1272319 {
		t.Fatalf("stand-ins = %+v", got)
	}
	select {
	case <-c.Wait():
		t.Fatal("connection closed after a stand-in")
	case <-time.After(200 * time.Millisecond):
	}
	if !h.IsOnline(7) || h.Dropped(7) != 0 {
		t.Fatalf("online %v, dropped %d; want online, none dropped", h.IsOnline(7), h.Dropped(7))
	}
}

// TestOversizedReportFromOldAgentBecomesStandIn (Ruling R92): a report
// over 64 KiB from an agent that sends no stand-in keeps the connection;
// it is dropped unread and counted, and the listener gets a stand-in with
// its size instead.
func TestOversizedReportFromOldAgentBecomesStandIn(t *testing.T) {
	size := 100 << 10
	h, l, c, _ := agentOverWS(t, healthEnvelope(t, size))
	waitEvents(t, l, 1)
	if got := l.standIns(t); len(got) != 1 || got[0].Bytes != int64(size) || got[0].Backlog {
		t.Fatalf("stand-ins = %+v, want one of %d bytes", got, size)
	}
	if n := l.eventCount(7, proto.EventHealth); n != 0 {
		t.Fatalf("oversized report passed: %d", n)
	}
	select {
	case <-c.Wait():
		t.Fatal("connection closed after a report over 64 KiB")
	case <-time.After(200 * time.Millisecond):
	}
	if !h.IsOnline(7) || h.Dropped(7) != 1 {
		t.Fatalf("online %v, dropped %d; want online, 1 dropped", h.IsOnline(7), h.Dropped(7))
	}
}

// TestOversizedReportOverReadLimitDropsConnection (SEC-34, kept by Ruling
// R92): a report over the 1 MiB read limit from an agent without the
// stand-in still drops the connection (message too big), and the server
// goes offline. This is the panel's defence against a hostile agent.
func TestOversizedReportOverReadLimitDropsConnection(t *testing.T) {
	h, l, c, closeErr := agentOverWS(t, healthEnvelope(t, 1272319))
	select {
	case <-c.Wait():
	case <-time.After(5 * time.Second):
		t.Fatal("connection kept after a report over 1 MiB")
	}
	select {
	case err := <-closeErr:
		if websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
			t.Fatalf("agent read error %v, want close status message too big", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent saw no close")
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.IsOnline(7) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if on, off := l.counts(); h.IsOnline(7) || on != 1 || off != 1 {
		t.Fatalf("online %v, OnOnline %d, OnOffline %d; want offline once", h.IsOnline(7), on, off)
	}
	if len(l.standIns(t)) != 0 || l.eventCount(7, proto.EventHealth) != 0 {
		t.Fatal("report over 1 MiB delivered")
	}
}

// TestOversizedStandInsShareReportRateLimit (Ruling R92): stand-ins, from
// the agent or for an oversized report, take from the health report
// bucket like reports; without a token the hub's own stand-in is not
// counted a second time.
func TestOversizedStandInsShareReportRateLimit(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)}
	l := &fakeListener{}
	h := New(l, WithNow(clk.Now))
	h.Attach(7, newFakeConn(0))
	stand, _ := json.Marshal(proto.ReportTooLargeEvent{Bytes: 1 << 20})
	for range reportBurst {
		h.OnEvent(7, proto.Event{Type: proto.EventReportTooLarge, Payload: stand})
	}
	if n := len(l.standIns(t)); n != reportBurst || h.Dropped(7) != 0 {
		t.Fatalf("passed %d, dropped %d; want %d, 0", n, h.Dropped(7), reportBurst)
	}
	h.OnEvent(7, proto.Event{Type: proto.EventReportTooLarge, Payload: stand})
	if n := len(l.standIns(t)); n != reportBurst || h.Dropped(7) != 1 {
		t.Fatalf("over the limit: passed %d, dropped %d; want %d, 1", n, h.Dropped(7), reportBurst)
	}
	big := json.RawMessage(`"` + strings.Repeat("a", proto.MaxHealthPayload) + `"`)
	h.OnEvent(7, proto.Event{Type: proto.EventHealth, Payload: big})
	if n := len(l.standIns(t)); n != reportBurst || h.Dropped(7) != 2 {
		t.Fatalf("oversized without a token: passed %d, dropped %d; want %d, 2", n, h.Dropped(7), reportBurst)
	}
	clk.Add(reportRefill)
	h.OnEvent(7, proto.Event{Type: proto.EventHealth, Payload: big})
	if got := l.standIns(t); len(got) != reportBurst+1 || got[reportBurst].Bytes != int64(len(big)) || h.Dropped(7) != 3 {
		t.Fatalf("oversized with a token: passed %d, dropped %d; want %d, 3", len(got), h.Dropped(7), reportBurst+1)
	}
}
