package auth

import (
	"testing"
	"time"
)

// TestSessionsAliveDoesNotExtend: Alive answers whether a session is live
// without sliding its expiry, so an open event stream that asks every 20 s
// does not keep an unattended session logged in.
func TestSessionsAliveDoesNotExtend(t *testing.T) {
	now := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	invalid := false
	s := NewSessions(10*time.Minute, func() time.Time { return now },
		WithValidator(func(time.Time) bool { return !invalid }))
	tok := s.Create("admin")

	// Asked every 20 s for 9 min 40 s: live all along.
	for range 29 {
		now = now.Add(20 * time.Second)
		if !s.Alive(tok) {
			t.Fatalf("Alive = false at %v, want true (ttl 10 min, never used)", now)
		}
	}
	// 10 min after the login with no Get in between: ended, as if Alive
	// had never been called.
	now = now.Add(20 * time.Second)
	if s.Alive(tok) {
		t.Fatal("Alive = true 10 min after the last use: it extended the session")
	}
	if _, ok := s.Get(tok); ok {
		t.Fatal("Get = ok 10 min after the last use: Alive extended the session")
	}

	// Unknown, deleted and invalidated sessions are not alive.
	if s.Alive("tidak-ada") {
		t.Error("Alive(unknown) = true")
	}
	tok = s.Create("admin")
	s.Delete(tok)
	if s.Alive(tok) {
		t.Error("Alive after Delete = true")
	}
	tok = s.Create("admin")
	invalid = true
	if s.Alive(tok) {
		t.Error("Alive of an invalidated session = true")
	}
}
