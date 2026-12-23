package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"github.com/husmin-fajrin/db-panel/internal/version"
)

const (
	readLimit      = 1 << 20 // SEC-34, as the panel's
	writeTimeout   = 10 * time.Second
	pingInterval   = 15 * time.Second
	pingTimeout    = 10 * time.Second
	requestTimeout = 10 * time.Minute
	// requestDrain bounds how long a closing session waits for running
	// commands (whose ctx is already cancelled) before it returns anyway.
	requestDrain = 2 * time.Second
	// busyWarnEvery bounds the warnings about requests answered busy, and
	// about malformed messages, to one of each per session per interval.
	busyWarnEvery = time.Minute
)

// textBusy is A2 (spec 5.11), the answer when every slot is taken.
const textBusy = "agent sedang sibuk (terlalu banyak perintah berjalan); coba lagi sebentar"

// busyResponse answers req at once without running it: proto.CodeInternal
// (K37), textBusy, and req's params never decoded. The panel reads an
// internal error as a failure of the command, never as its success; for
// most commands that is "not done", and for mysql.lockForPromote it reads
// it as "the lock may stand" (it keeps its lock record), the safe
// direction there.
func busyResponse(req proto.Request) proto.Response {
	return proto.ErrorResponse(req.ID, proto.CodeInternal, textBusy)
}

// session is one live WebSocket to the panel.
type session struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
}

// send writes one envelope. Writes use their own timeout rather than a
// caller's ctx: coder/websocket closes the connection when a write's ctx ends.
func (s *session) send(env proto.Envelope) error {
	data, err := proto.Encode(env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.ws.Write(ctx, websocket.MessageText, data)
}

// serve runs one connection until it drops or ctx is done, and returns the
// read error that ended it. On return the session's own goroutines have
// exited; command goroutines get their ctx cancelled and up to requestDrain
// to finish, so a command that ignores ctx cannot hold up a reconnect or a
// shutdown (its late response is dropped).
func (a *Agent) serve(ctx context.Context, ws *websocket.Conn) error {
	ws.SetReadLimit(readLimit)
	s := &session{ws: ws}

	sctx, cancel := context.WithCancel(ctx)
	var wg, requests sync.WaitGroup
	defer func() {
		cancel()
		ws.CloseNow() // unblocks a ping or write still in flight
		wg.Wait()
		a.drainRequests(&requests)
	}()

	// Reads use a background ctx (a cancelled read ctx drops the connection);
	// a graceful close on shutdown ends the read loop instead.
	wg.Go(func() {
		<-sctx.Done()
		if ctx.Err() != nil {
			ws.Close(websocket.StatusNormalClosure, "agent berhenti")
		}
	})
	wg.Go(func() { a.pingLoop(sctx, ws) })

	payload, _ := json.Marshal(map[string]string{"agent_version": version.Version})
	if err := s.send(proto.Envelope{Kind: proto.KindEvent, Event: &proto.Event{Type: "hello", Payload: payload}}); err != nil {
		return err
	}
	a.setSession(s)
	defer a.setSession(nil)

	var lastBusyWarn, lastMalformedWarn time.Time // read loop only
	for {
		_, data, err := ws.Read(context.Background())
		if err != nil {
			return err
		}
		env, err := proto.Decode(data)
		if err != nil {
			if now := time.Now(); now.Sub(lastMalformedWarn) >= busyWarnEvery {
				lastMalformedWarn = now
				a.logger.Warn("dropping malformed message from panel", "err", err)
			}
			continue
		}
		if env.Kind != proto.KindRequest {
			continue
		}
		req := *env.Request
		// The slot is taken before anything else is done for the request
		// (K38): a request answered busy never ran, so it is not noted as
		// read, not dispatched, not logged as a command and not counted.
		select {
		case a.slots <- struct{}{}:
		default:
			// Written from the read loop, so a flood costs one answer at a
			// time and no goroutine; send's writeTimeout bounds the wait.
			resp := busyResponse(req)
			if err := s.send(proto.Envelope{Kind: proto.KindResponse, Response: &resp}); err != nil {
				a.logger.Warn("cannot send busy answer", "cmd", commands.Cut(req.Cmd), "id", commands.Cut(req.ID), "err", err)
			}
			if now := time.Now(); now.Sub(lastBusyWarn) >= busyWarnEvery {
				lastBusyWarn = now
				a.logger.Warn("request refused: too many commands running", "cmd", commands.Cut(req.Cmd), "id", commands.Cut(req.ID), "max", maxRequests)
			}
			continue
		}
		// Noted here, before the next request is read: a mysql.status
		// read after a mysql.promote, on this session or the next, sees
		// the promote even while its handler has not started (spec 5.2).
		a.reg.NoteRead(req.Cmd)
		requests.Go(func() {
			// The slot is given back once, when the request is finished:
			// its answer written, or the write failed (timed out, or the
			// session ended), or a panic. Holding it through the write
			// bounds the answers waiting to be written by maxRequests too.
			defer func() { <-a.slots }()
			resp := a.run(sctx, req)
			if err := s.send(proto.Envelope{Kind: proto.KindResponse, Response: &resp}); err != nil && sctx.Err() == nil {
				a.logger.Warn("cannot send response", "cmd", commands.Cut(req.Cmd), "id", commands.Cut(req.ID), "err", err)
			}
		})
	}
}

// run dispatches req, whose slot the read loop took.
func (a *Agent) run(sctx context.Context, req proto.Request) proto.Response {
	rctx, rcancel := context.WithTimeout(sctx, requestTimeout)
	defer rcancel()
	resp := a.reg.Dispatch(rctx, req)
	a.reg.NoteAnswered(req.Cmd, resp.OK)
	return resp
}

// closedByPanel reports whether err, which ended a session, is the panel
// closing it on purpose (normal closure, or going away when it restarts)
// rather than a failure worth a warning.
func closedByPanel(err error) bool {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return true
	}
	return false
}

// closeReason returns the reason the panel gave when closing, if any.
func closeReason(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Reason
	}
	return ""
}

// drainRequests waits up to requestDrain for the command goroutines.
func (a *Agent) drainRequests(requests *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		requests.Wait()
		close(done)
	}()
	t := time.NewTimer(requestDrain)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		a.logger.Warn("commands still running after disconnect; not waiting for them")
	}
}

// pingLoop pings the panel every pingInterval; a failed ping closes the
// connection, which ends the read loop.
func (a *Agent) pingLoop(ctx context.Context, ws *websocket.Conn) {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := ws.Ping(pctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				a.logger.Warn("ping to panel failed", "err", err)
				ws.CloseNow()
			}
			return
		}
	}
}
