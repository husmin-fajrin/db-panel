package monitor

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestRedactSnapshotCensorsOpenNeedsRoot: the evidence text of a former
// replica carries a MySQL error text for kind unreadable; a quoted literal in
// it is censored like the other MySQL texts before it is stored or shown.
func TestRedactSnapshotCensorsOpenNeedsRoot(t *testing.T) {
	text := "tidak bisa dibaca: Access denied for user 'dbpanel'@'localhost' (password 'rahasia-123')"
	snap := redactSnapshot(proto.HealthSnapshot{OpenNeedsRoot: &text, OpenNeedsRootKind: "unreadable"})
	if snap.OpenNeedsRoot == nil || strings.Contains(*snap.OpenNeedsRoot, "rahasia-123") {
		t.Errorf("OpenNeedsRoot = %v, want the quoted literal censored", snap.OpenNeedsRoot)
	}
	if text != "tidak bisa dibaca: Access denied for user 'dbpanel'@'localhost' (password 'rahasia-123')" {
		t.Error("the caller's string changed")
	}
	if got := redactSnapshot(proto.HealthSnapshot{}); got.OpenNeedsRoot != nil {
		t.Error("nil became non-nil")
	}
}
