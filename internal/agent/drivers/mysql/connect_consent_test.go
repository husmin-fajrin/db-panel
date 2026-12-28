package mysql

import (
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestConsentMissing: an untested version is stored only with a consent
// that names its release; a tested one, a version the panel cannot use and
// a panel that asks nothing need none.
func TestConsentMissing(t *testing.T) {
	yes, no := true, false
	asks := proto.ConnectParams{ConsentRequired: true}
	accepts := proto.ConnectParams{ConsentRequired: true, AcceptUntested: true, AcceptedVersion: "8.4.3"}
	for _, c := range []struct {
		name    string
		p       proto.ConnectParams
		version string
		tested  *bool
		want    bool
	}{
		{"tested", asks, "8.0.46", &yes, false},
		{"untested", asks, "8.4.3", &no, true},
		{"fork with a tested-looking string", asks, "8.0.36-28", &no, true},
		{"accepted", accepts, "8.4.3-log", &no, false},
		{"accepted another version", accepts, "8.4.4", &no, true},
		{"not asked", proto.ConnectParams{}, "8.4.3", &no, false},
		{"below the lower bound", asks, "8.0.20", &no, false},
	} {
		if got := consentMissing(c.p, proto.MySQLStatus{Version: c.version, VersionTested: c.tested}); got != c.want {
			t.Errorf("%s: consentMissing = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestForkIsToldApart: a fork of a version the panel could use is reported
// as one and needs no consent (the preflight refuses it).
func TestForkIsToldApart(t *testing.T) {
	for _, c := range []struct {
		version, comment string
		want             bool
	}{
		{"8.0.36-28", "Percona Server (GPL), Release 28", true},
		{"8.4.3-3", "Percona Server (GPL)", true},
		{"8.0.46", "MySQL Community Server - GPL", false},
		{"8.4.3", "MySQL Community Server - GPL", false},
		{"10.11.6-MariaDB", "mariadb.org", false}, // unusable: refused as before
	} {
		if got := versionFork(c.version, c.comment); got != c.want {
			t.Errorf("versionFork(%q, %q) = %v, want %v", c.version, c.comment, got, c.want)
		}
	}
	no := false
	st := proto.MySQLStatus{Version: "8.0.36-28", VersionTested: &no, VersionFork: true}
	if consentMissing(proto.ConnectParams{ConsentRequired: true}, st) {
		t.Error("a fork asks for consent")
	}
	// Without the field (an agent that does not know it) a tested series
	// asks nothing.
	if consentMissing(proto.ConnectParams{ConsentRequired: true}, proto.MySQLStatus{Version: "8.0.46"}) {
		t.Error("a tested series without the field asks for consent")
	}
}
