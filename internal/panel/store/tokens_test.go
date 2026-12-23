package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// consumePairToken marks token used, as the pairing handler did before the
// token was spent together with the certificate. It is a test fixture only:
// production spends a token through ConsumePairTokenAndMarkPaired.
func consumePairToken(s *Store, token string, now time.Time) (PairToken, error) {
	res, err := s.db.Exec(`UPDATE pair_tokens SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
		formatTime(now), hashToken(token), formatTime(now))
	if err != nil {
		return PairToken{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return PairToken{}, ErrTokenInvalid
	}
	return s.getToken(token)
}

// TestPairTokenSurvivesSignFailure: peeking a token spends nothing, so a
// pairing that fails before the certificate is recorded (a signing error)
// leaves the token usable for a retry.
func TestPairTokenSurvivesSignFailure(t *testing.T) {
	s := openTemp(t)
	srv, _ := s.CreateServer("db1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tok, _ := s.CreatePairToken(srv.ID, now, time.Hour)
	for i := 0; i < 3; i++ {
		if _, err := s.PeekPairToken(tok.Token, now); err != nil {
			t.Fatalf("peek %d: %v", i, err)
		}
	}
	got, err := s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "serial-1", "10.0.0.5")
	if err != nil {
		t.Fatalf("retry after the failed attempts: %v", err)
	}
	if got.ServerID != srv.ID || got.UsedAt == nil {
		t.Fatalf("consumed token = %+v", got)
	}
	after, _ := s.GetServer(srv.ID)
	if !after.Paired || after.CertSerial != "serial-1" || after.Address != "10.0.0.5" {
		t.Fatalf("server after pairing = %+v", after)
	}
}

// TestPairTxRollbackLeavesTokenUnused: when the pairing cannot be recorded
// on the server (a trigger makes the server's UPDATE fail), the token's
// UPDATE in the same transaction is rolled back with it.
func TestPairTxRollbackLeavesTokenUnused(t *testing.T) {
	s := openTemp(t)
	srv, _ := s.CreateServer("db1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tok, _ := s.CreatePairToken(srv.ID, now, time.Hour)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_mark BEFORE UPDATE OF cert_serial ON servers
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}

	if _, err := s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "serial-x", "10.0.0.9"); err == nil ||
		errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("pairing with a failing server update: %v, want a plain error", err)
	}
	pt, err := s.PeekPairToken(tok.Token, now)
	if err != nil || pt.UsedAt != nil {
		t.Fatalf("token after the rolled-back transaction = %+v, %v; want unused", pt, err)
	}
	if after, _ := s.GetServer(srv.ID); after.Paired || after.CertSerial != "" {
		t.Fatalf("server changed by a rolled-back pairing: %+v", after)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_mark`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "serial-x", "10.0.0.9"); err != nil {
		t.Fatalf("retry with the same token: %v", err)
	}
}

// TestPairTokenSpentOnceRecordsOneCertificate: the second spend of a token
// (a lost race) gets ErrTokenUsed and records nothing.
func TestPairTokenSpentOnceRecordsOneCertificate(t *testing.T) {
	s := openTemp(t)
	srv, _ := s.CreateServer("db1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tok, _ := s.CreatePairToken(srv.ID, now, time.Hour)
	if _, err := s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "first", "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	_, err := s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "second", "10.0.0.2")
	if !errors.Is(err, ErrTokenUsed) || !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("second spend: %v, want ErrTokenUsed (an ErrTokenInvalid)", err)
	}
	// The same answer covers a token that expired meanwhile: its text, which
	// the audit log keeps, claims neither cause alone.
	late, _ := s.CreatePairToken(srv.ID, now, time.Minute)
	_, expired := s.ConsumePairTokenAndMarkPaired(late.Token, now.Add(time.Hour), srv.ID, "late", "10.0.0.3")
	if !errors.Is(expired, ErrTokenUsed) || expired.Error() != "token tidak valid atau kedaluwarsa: sudah dipakai atau kedaluwarsa saat pemasangan dicatat" {
		t.Fatalf("spend of an expired token: %v", expired)
	}
	if after, _ := s.GetServer(srv.ID); after.CertSerial != "first" || after.Address != "10.0.0.1" {
		t.Fatalf("server after a lost race = %+v", after)
	}
	// An unknown and an expired token are refused the same way.
	if _, err := s.ConsumePairTokenAndMarkPaired("NOPE0-NOPE0-NOPE0", now, srv.ID, "x", "y"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("unknown token: %v", err)
	}
	tok2, _ := s.CreatePairToken(srv.ID, now, time.Minute)
	if _, err := s.ConsumePairTokenAndMarkPaired(tok2.Token, now.Add(time.Hour), srv.ID, "x", "y"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expired token: %v", err)
	}
}

// TestPairTokenConcurrentSpendOneWins: many spends of one token at once
// record exactly one certificate.
func TestPairTokenConcurrentSpendOneWins(t *testing.T) {
	s := openTemp(t)
	srv, _ := s.CreateServer("db1")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tok, _ := s.CreatePairToken(srv.ID, now, time.Hour)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.ConsumePairTokenAndMarkPaired(tok.Token, now, srv.ID, "serial-"+string(rune('a'+i)), "10.0.0.1")
		}()
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrTokenUsed) {
			t.Errorf("loser error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d spends won, want 1", wins)
	}
}
