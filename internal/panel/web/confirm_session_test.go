package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestNoSessionNoConfirmation: without a session in the request there is no
// fingerprint, and no token is issued (the app has no store here: reaching
// it would panic).
func TestNoSessionNoConfirmation(t *testing.T) {
	r := httptest.NewRequest("POST", "/confirm", nil)
	if h := sessionHash(r); h != "" {
		t.Fatalf("sessionHash without a session = %q, want empty", h)
	}
	a := &app{Deps: Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	rec := httptest.NewRecorder()
	a.writeConfirmToken(rec, r, "admin", ActResync, auditReplica, 2, false, map[string]any{})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}
