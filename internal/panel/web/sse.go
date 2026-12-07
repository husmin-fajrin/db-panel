package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
)

const (
	// sseEndWait bounds the last write of a stream whose session ended.
	sseEndWait      = 5 * time.Second
	ssePingInterval = 20 * time.Second
	sseBuffer       = 16 // events queued per client before new ones are dropped
)

// Broker fans out server-sent events to every connected browser.
type Broker struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
	ping time.Duration // ssePingInterval; tests shorten it
}

// NewBroker returns a broker with no subscribers.
func NewBroker() *Broker {
	return &Broker{subs: make(map[chan []byte]struct{}), ping: ssePingInterval}
}

// Publish sends event with data (marshalled as JSON) to all subscribers.
// It never blocks: a subscriber whose buffer is full misses the event.
func (b *Broker) Publish(event string, data any) {
	payload, err := json.Marshal(data)
	if err != nil {
		slog.Error("sse: marshal event", "event", event, "err", err)
		return
	}
	msg := fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, payload)
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (b *Broker) subscribe() chan []byte {
	ch := make(chan []byte, sseBuffer)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *Broker) unsubscribe(ch chan []byte) {
	b.mu.Lock()
	delete(b.subs, ch)
	b.mu.Unlock()
}

// ServeHTTP streams events until the client goes away. The subscription is
// in place before the response headers are sent, so once a client sees the
// headers it receives every later Publish. Each write may take at most
// defaultWriteTimeout.
func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.stream(w, r, nil, defaultWriteTimeout)
}

// forSessions serves the stream to a browser logged in with s (it goes
// behind auth.RequireLogin) and ends it at the first ping after the
// session that opened it ended: logout, expiry or a password reset. The
// check does not extend the session, so an open page alone does not keep
// it alive. Each write may take at most writeTimeout.
func (b *Broker) forSessions(s *auth.Sessions, writeTimeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := auth.TokenFrom(r.Context())
		b.stream(w, r, func() bool { return s.Alive(tok) }, writeTimeout)
	})
}

// stream is ServeHTTP; alive, when set, is asked at every ping and ends
// the stream once it returns false. Every write moves the write deadline
// to writeTimeout from then (progressWriter): a client that stops reading
// is cut writeTimeout after the write that blocks, so neither the stream
// nor its connection outlives the session for longer.
func (b *Broker) stream(w http.ResponseWriter, r *http.Request, alive func() bool, writeTimeout time.Duration) {
	ch := b.subscribe()
	defer b.unsubscribe(ch)

	rc := http.NewResponseController(w)
	// This stream is meant to stay open. net/http already lifts the
	// server's ReadTimeout once a request's body has been read; clearing
	// the read deadline here keeps the stream independent of that detail.
	_ = rc.SetReadDeadline(time.Time{})
	pw := writeProgress(w, writeTimeout)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store") // it carries job log lines (WB-9)
	h.Set("X-Accel-Buffering", "no")   // stop nginx from buffering the stream
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}

	ping := time.NewTicker(b.ping)
	defer ping.Stop()
	for {
		var msg []byte
		select {
		case <-r.Context().Done():
			return
		case msg = <-ch:
		case <-ping.C:
			if alive != nil && !alive() {
				// net/http still ends the response (the last chunk):
				// a short bound for that write.
				_ = rc.SetWriteDeadline(time.Now().Add(sseEndWait))
				return
			}
			msg = []byte(": ping\n\n")
		}
		if _, err := pw.Write(msg); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}
