package auth

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

type session struct {
	username string
	created  time.Time
	expires  time.Time
	// verified is when the session last proved the user's password: its
	// login, then every confirmation with the right password. It opens the
	// password window (WindowOpen).
	verified time.Time
}

// Sessions is an in-memory session store with sliding expiry, an optional
// absolute lifetime and an optional validity check. It is safe for
// concurrent use.
type Sessions struct {
	mu     sync.Mutex
	m      map[string]session
	ttl    time.Duration
	maxAge time.Duration // 0 means no absolute lifetime
	valid  func(created time.Time) bool
	now    func() time.Time
}

// SessionOption configures NewSessions.
type SessionOption func(*Sessions)

// WithMaxAge ends every session d after it was created, however active it
// is (absolute lifetime, in addition to the sliding ttl).
func WithMaxAge(d time.Duration) SessionOption {
	return func(s *Sessions) { s.maxAge = d }
}

// WithValidator makes Get reject (and delete) sessions for which valid
// returns false, e.g. sessions created before the last password reset.
// valid runs on every Get with the session's creation time and must be
// cheap; it is called with the store's lock held.
func WithValidator(valid func(created time.Time) bool) SessionOption {
	return func(s *Sessions) { s.valid = valid }
}

// NewSessions returns a store whose sessions live ttl past their last use.
func NewSessions(ttl time.Duration, now func() time.Time, opts ...SessionOption) *Sessions {
	s := &Sessions{m: make(map[string]session), ttl: ttl, now: now}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Create starts a session for username and returns its token (32 random bytes,
// hex encoded). The login proved the password, so the session's password
// window opens now.
func (s *Sessions) Create(username string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("auth: crypto/rand failed: " + err.Error())
	}
	token := hex.EncodeToString(b)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	now := s.now()
	s.m[token] = session{username: username, created: now, expires: now.Add(s.ttl), verified: now}
	return token
}

// Get returns the user for token and extends the session to now+ttl (never
// past its absolute lifetime). Unknown, expired and invalidated tokens
// return ok=false; expired and invalidated ones are removed.
func (s *Sessions) Get(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[token]
	if !ok {
		return "", false
	}
	now := s.now()
	if s.expired(sess, now) || (s.valid != nil && !s.valid(sess.created)) {
		delete(s.m, token)
		return "", false
	}
	sess.expires = now.Add(s.ttl)
	s.m[token] = sess
	return sess.username, true
}

// Peek is Get without the extension: the user for token while its session
// is live. It removes nothing and changes nothing.
func (s *Sessions) Peek(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[token]
	if !ok || s.expired(sess, s.now()) || (s.valid != nil && !s.valid(sess.created)) {
		return "", false
	}
	return sess.username, true
}

// Alive reports whether token names a live session without extending it.
// It changes nothing (an ended session is left for Get or the sweep to
// remove) and costs a map lookup under the store's lock, so an open event
// stream may ask at every ping.
func (s *Sessions) Alive(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[token]
	if !ok {
		return false
	}
	return !s.expired(sess, s.now()) && (s.valid == nil || s.valid(sess.created))
}

// MarkVerified records that the session of token proved the user's
// password now, opening its password window again. An unknown token is
// ignored.
func (s *Sessions) MarkVerified(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.m[token]; ok {
		sess.verified = s.now()
		s.m[token] = sess
	}
}

// WindowOpen reports whether the session of token proved the password
// less than window ago (0 <= now-verified < window, so a clock set back
// closes it). An unknown, expired or invalidated session has no window.
// It changes nothing: neither the window nor the session's expiry.
func (s *Sessions) WindowOpen(token string, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.m[token]
	if !ok {
		return false
	}
	now := s.now()
	if s.expired(sess, now) || (s.valid != nil && !s.valid(sess.created)) {
		return false
	}
	since := now.Sub(sess.verified)
	return since >= 0 && since < window
}

// Delete ends the session for token.
func (s *Sessions) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, token)
}

func (s *Sessions) expired(sess session, now time.Time) bool {
	if !now.Before(sess.expires) {
		return true
	}
	return s.maxAge > 0 && !now.Before(sess.created.Add(s.maxAge))
}

// sweep removes expired sessions. Caller must hold s.mu.
func (s *Sessions) sweep() {
	now := s.now()
	for k, v := range s.m {
		if s.expired(v, now) {
			delete(s.m, k)
		}
	}
}
