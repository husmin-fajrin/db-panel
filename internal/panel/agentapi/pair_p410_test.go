package agentapi_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/agentapi"
	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p410Detail is the detail of a P410 audit row.
type p410Detail struct {
	Stage string `json:"stage"`
	Cause string `json:"cause"`
}

func p410Rows(t *testing.T, st *store.Store, id int64) []store.AuditEntry {
	t.Helper()
	var out []store.AuditEntry
	for _, r := range pairRows(t, st, id) {
		if strings.HasPrefix(r.Outcome, "pemasangan agent gagal di tahap ") {
			out = append(out, r)
		}
	}
	return out
}

// TestPairTokenSurvivesSignFailure: a signing failure after a valid peek
// leaves the token unused (a retry pairs), refuses the caller as today and
// writes one P410 audit row.
func TestPairTokenSurvivesSignFailure(t *testing.T) {
	var deps *agentapi.Deps
	e := newEnv(t, func(d *agentapi.Deps) { deps = d })
	h := agentapi.PairHandler(*deps)
	id, token := e.newToken(t, 0)

	restore := agentapi.SetIssueAgentCert(func(*ca.CA, []byte, int64) ([]byte, string, error) {
		return nil, "", errors.New("signing key unavailable")
	})
	rec := postPair(t, h, proto.PairRequest{Token: token, Hostname: "h", CSRPEM: newCSR(t)}, "192.0.2.20:4000")
	restore()
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "kesalahan internal") ||
		strings.Contains(rec.Body.String(), "signing key") {
		t.Fatalf("failed signing: %d %s", rec.Code, rec.Body)
	}
	if _, err := e.st.PeekPairToken(token, time.Now()); err != nil {
		t.Fatalf("token after a signing failure: %v", err)
	}
	if srv, _ := e.st.GetServer(id); srv.Paired {
		t.Fatal("server paired after a signing failure")
	}
	rows := p410Rows(t, e.st, id)
	if len(rows) != 1 || rows[0].Username != "agent" || rows[0].IP != "192.0.2.20" {
		t.Fatalf("P410 rows = %+v", rows)
	}
	// The retry pairs.
	if rec := postPair(t, h, proto.PairRequest{Token: token, Hostname: "h", CSRPEM: newCSR(t)}, "192.0.2.20:4000"); rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
}

// TestPairAuditP410EachStage: every failure after a valid peek writes one
// agent_pair row whose outcome is P410, with the stage and a cause that
// carries neither the token nor key material; the caller sees what it saw
// before. A refused token (no valid peek) writes no P410 row.
func TestPairAuditP410EachStage(t *testing.T) {
	var deps *agentapi.Deps
	e := newEnv(t, func(d *agentapi.Deps) { deps = d })
	h := agentapi.PairHandler(*deps)

	cases := []struct {
		name      string
		stage     string
		install   func(token string) func()
		wantCode  int
		wantBody  string
		keepToken bool
	}{
		{"sign", "penerbitan sertifikat", func(token string) func() {
			return agentapi.SetIssueAgentCert(func(*ca.CA, []byte, int64) ([]byte, string, error) {
				return nil, "", fmt.Errorf("sign with %s: -----BEGIN EC PRIVATE KEY----- 'secret'", token)
			})
		}, http.StatusInternalServerError, "kesalahan internal", true},
		{"read server", "pembacaan server", func(token string) func() {
			return agentapi.SetPairGetServer(func(*store.Store, int64) (store.Server, error) {
				return store.Server{}, errors.New("database is locked")
			})
		}, http.StatusInternalServerError, "kesalahan internal", true},
		{"read server gone", "pembacaan server", func(token string) func() {
			return agentapi.SetPairGetServer(func(*store.Store, int64) (store.Server, error) {
				return store.Server{}, store.ErrNotFound
			})
		}, http.StatusForbidden, "token ditolak", true},
		{"record", "pencatatan", func(token string) func() {
			return agentapi.SetPairRecord(func(*store.Store, string, time.Time, int64, string, string) (store.PairToken, error) {
				return store.PairToken{}, errors.New("disk I/O error")
			})
		}, http.StatusInternalServerError, "kesalahan internal", true},
		{"record server gone", "pencatatan", func(token string) func() {
			return agentapi.SetPairRecord(func(*store.Store, string, time.Time, int64, string, string) (store.PairToken, error) {
				return store.PairToken{}, store.ErrNotFound
			})
		}, http.StatusForbidden, "token ditolak", true},
		{"record token used", "pencatatan", func(token string) func() {
			return agentapi.SetPairRecord(func(*store.Store, string, time.Time, int64, string, string) (store.PairToken, error) {
				return store.PairToken{}, store.ErrTokenUsed
			})
		}, http.StatusForbidden, "token ditolak", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, token := e.newToken(t, 0)
			restore := c.install(token)
			rec := postPair(t, h, proto.PairRequest{Token: token, Hostname: "h", CSRPEM: newCSR(t)}, "192.0.2.30:4000")
			restore()
			if rec.Code != c.wantCode || !strings.Contains(rec.Body.String(), c.wantBody) {
				t.Fatalf("answer: %d %s, want %d %q", rec.Code, rec.Body, c.wantCode, c.wantBody)
			}
			rows := p410Rows(t, e.st, id)
			if len(rows) != 1 {
				t.Fatalf("%d P410 rows, want 1: %+v", len(rows), pairRows(t, e.st, id))
			}
			var d p410Detail
			if err := jsonUnmarshal(rows[0].DetailJSON, &d); err != nil {
				t.Fatal(err)
			}
			if d.Stage != c.stage || d.Cause == "" {
				t.Fatalf("detail = %s, want stage %q and a cause", rows[0].DetailJSON, c.stage)
			}
			want := "pemasangan agent gagal di tahap " + c.stage + ": " + d.Cause
			if rows[0].Outcome != want {
				t.Fatalf("outcome %q, want %q", rows[0].Outcome, want)
			}
			for _, secret := range []string{token, "PRIVATE KEY", "secret"} {
				if strings.Contains(rows[0].Outcome, secret) || strings.Contains(rows[0].DetailJSON, secret) {
					t.Fatalf("audit row leaks %q: %+v", secret, rows[0])
				}
				if strings.Contains(e.logs.String(), "outcome=\""+secret) {
					t.Fatalf("journald copy leaks %q", secret)
				}
			}
			if _, err := e.st.PeekPairToken(token, time.Now()); (err == nil) != c.keepToken {
				t.Fatalf("token spendable = %v, want %v", err == nil, c.keepToken)
			}
		})
	}

	// A token that fails the peek is not a valid token: no P410 row.
	id, token := e.newToken(t, 0)
	if _, err := e.st.ConsumePairTokenAndMarkPaired(token, time.Now(), id, "s", "a"); err != nil {
		t.Fatal(err)
	}
	before := len(pairRows(t, e.st, id))
	rec := postPair(t, h, proto.PairRequest{Token: token, Hostname: "h", CSRPEM: newCSR(t)}, "192.0.2.30:4000")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "token ditolak") {
		t.Fatalf("used token: %d %s", rec.Code, rec.Body)
	}
	if n := len(pairRows(t, e.st, id)); n != before {
		t.Fatalf("a refused token wrote %d audit rows", n-before)
	}
}

// TestPairConcurrentSameTokenOneWins: two requests with one token both
// peek and sign (the signing step waits until both have signed), then both
// try to spend it. One records its certificate; the other gets the used-token
// refusal, its certificate is never recorded nor returned, and a P410 row is
// written for it.
func TestPairConcurrentSameTokenOneWins(t *testing.T) {
	var deps *agentapi.Deps
	e := newEnv(t, func(d *agentapi.Deps) { deps = d })
	h := agentapi.PairHandler(*deps)
	id, token := e.newToken(t, 0)

	var (
		mu      sync.Mutex
		signed  []string
		arrived = make(chan struct{}, 2)
		release = make(chan struct{})
	)
	restore := agentapi.SetIssueAgentCert(func(c *ca.CA, csr []byte, sid int64) ([]byte, string, error) {
		pem, serial, err := agentapi.RealIssueAgentCert(c, csr, sid)
		mu.Lock()
		signed = append(signed, serial)
		mu.Unlock()
		arrived <- struct{}{}
		<-release // both requests hold a signed certificate before either spends the token
		return pem, serial, err
	})
	defer restore()

	recs := make([]*httpRec, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs[i] = &httpRec{postPair(t, h, proto.PairRequest{Token: token, Hostname: "h", CSRPEM: newCSR(t)}, fmt.Sprintf("192.0.2.4%d:4000", i))}
		}()
	}
	for range recs {
		select {
		case <-arrived:
		case <-time.After(wait):
			t.Fatal("a request never reached the signing step")
		}
	}
	close(release)
	wg.Wait()

	var winner, loser *httpRec
	for _, r := range recs {
		switch r.Code {
		case http.StatusOK:
			winner = r
		case http.StatusForbidden:
			loser = r
		}
	}
	if winner == nil || loser == nil {
		t.Fatalf("answers %d and %d, want one 200 and one 403", recs[0].Code, recs[1].Code)
	}
	if !strings.Contains(loser.Body.String(), "token ditolak") || strings.Contains(loser.Body.String(), "CERTIFICATE") {
		t.Fatalf("loser answer: %s", loser.Body)
	}
	winSerial := respSerial(t, winner.ResponseRecorder)
	if srv, _ := e.st.GetServer(id); !srv.Paired || srv.CertSerial != winSerial {
		t.Fatalf("server = %+v, want the winner's serial %s", srv, winSerial)
	}
	if len(signed) != 2 {
		t.Fatalf("%d certificates signed, want 2", len(signed))
	}
	rows := pairRows(t, e.st, id)
	ok, failed := 0, 0
	for _, r := range rows {
		switch {
		case r.Outcome == "ok":
			ok++
		case strings.HasPrefix(r.Outcome, "pemasangan agent gagal di tahap pencatatan: "):
			failed++
			if strings.Contains(r.DetailJSON, winSerial) {
				t.Errorf("loser's row names the winner's serial: %s", r.DetailJSON)
			}
		}
	}
	if ok != 1 || failed != 1 {
		t.Fatalf("%d ok and %d P410 rows, want 1 and 1: %+v", ok, failed, rows)
	}
	for _, s := range signed {
		if s != winSerial && strings.Contains(fmt.Sprint(rows), s) {
			t.Errorf("the loser's serial %s was recorded", s)
		}
	}
}

// httpRec embeds the recorder so the goroutines can hand it back by pointer.
type httpRec struct{ *httptest.ResponseRecorder }

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }
