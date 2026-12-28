package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// replacedFor is how long a token that Rotate replaced is still recognised
// as such (Replaced): long enough for the requests a browser sent before it
// had the new cookie, which are told to send themselves again.
const replacedFor = 10 * time.Second

type session struct {
	// id names the session for as long as it lives, whatever its token. It
	// is random and never leaves the panel.
	id       string
	username string
	created  time.Time
	expires  time.Time
	// verified is when the session last proved the user's password: its
	// login, then every confirmation with the right password. It opens the
	// password window (WindowOpen).
	verified time.Time
}

// Session is what a request's token names.
type Session struct {
	Username string
	// ID stays the same when the token is renewed; a login starts a new one.
	ID string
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
	// replaced holds, by hash, the tokens Rotate replaced and until when
	// they are recognised. Such a token names no session.
	replaced map[[sha256.Size]byte]time.Time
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
	s := &Sessions{m: make(map[string]session), ttl: ttl, now: now,
		replaced: make(map[[sha256.Size]byte]time.Time)}
	for _, o := range opts {
		o(s)
	}
	return s
}

// randomHex is 32 random bytes, hex encoded.
func randomHex() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("auth: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// Create starts a session for username and returns its token (32 random bytes,
// hex encoded). The login proved the password, so the session's password
// window opens now.
func (s *Sessions) Create(username string) string {
	token, id := randomHex(), randomHex()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	now := s.now()
	s.m[token] = session{id: id, username: username, created: now, expires: now.Add(s.ttl), verified: now}
	return token
}

// Rotate records that the session of token proved the user's password now:
// the session gets a new token, returned, and its password window opens
// again. The old token names nothing from this moment on. Everything else
// stays: the user, the ID and the creation time (so the absolute lifetime
// and a password reset still end it). ok is false, and nothing changes, when
// token names no live session.
func (s *Sessions) Rotate(token string) (string, bool) {
	fresh := randomHex()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	sess, ok := s.live(token)
	if !ok {
		return "", false
	}
	now := s.now()
	sess.verified = now
	sess.expires = now.Add(s.ttl)
	delete(s.m, token)
	s.m[fresh] = sess
	s.replaced[sha256.Sum256([]byte(token))] = now.Add(replacedFor)
	return fresh, true
}

// Replaced reports whether Rotate replaced token less than replacedFor ago.
// That is all it says: the token authenticates nothing.
func (s *Sessions) Replaced(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.replaced[sha256.Sum256([]byte(token))]
	return ok && s.now().Before(until)
}

// live is the session of token while it is neither expired nor invalidated.
// Caller must hold s.mu.
func (s *Sessions) live(token string) (session, bool) {
	sess, ok := s.m[token]
	if !ok || s.expired(sess, s.now()) || (s.valid != nil && !s.valid(sess.created)) {
		return session{}, false
	}
	return sess, true
}

// Get returns the user for token and extends the session to now+ttl (never
// past its absolute lifetime). Unknown, expired and invalidated tokens
// return ok=false; expired and invalidated ones are removed.
func (s *Sessions) Get(token string) (string, bool) {
	sess, ok := s.Use(token)
	return sess.Username, ok
}

// Use is Get with the session's ID.
func (s *Sessions) Use(token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.live(token)
	if !ok {
		delete(s.m, token)
		return Session{}, false
	}
	sess.expires = s.now().Add(s.ttl)
	s.m[token] = sess
	return Session{Username: sess.username, ID: sess.id}, true
}

// Peek is Get without the extension: the user for token while its session
// is live. It removes nothing and changes nothing.
func (s *Sessions) Peek(token string) (string, bool) {
	sess, ok := s.Look(token)
	return sess.Username, ok
}

// Look is Peek with the session's ID.
func (s *Sessions) Look(token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.live(token)
	if !ok {
		return Session{}, false
	}
	return Session{Username: sess.username, ID: sess.id}, true
}

// Alive reports whether token names a live session without extending it.
// It changes nothing (an ended session is left for Get or the sweep to
// remove) and costs a map lookup under the store's lock, so an open event
// stream may ask at every ping.
func (s *Sessions) Alive(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.live(token)
	return ok
}

// WindowOpen reports whether the session of token proved the password
// less than window ago (0 <= now-verified < window, so a clock set back
// closes it). An unknown, expired or invalidated session has no window.
// It changes nothing: neither the window nor the session's expiry.
func (s *Sessions) WindowOpen(token string, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.live(token)
	if !ok {
		return false
	}
	since := s.now().Sub(sess.verified)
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

// sweep removes expired sessions and replaced tokens. Caller must hold s.mu.
func (s *Sessions) sweep() {
	now := s.now()
	for k, v := range s.m {
		if s.expired(v, now) {
			delete(s.m, k)
		}
	}
	for k, until := range s.replaced {
		if !now.Before(until) {
			delete(s.replaced, k)
		}
	}
}
