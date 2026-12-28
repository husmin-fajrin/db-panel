package monitor

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestVersionUntestedAlertOnceThenCleared: a connected server whose version
// changed to an untested one has one alert, naming server and version, and
// it closes when the flag is cleared.
func TestVersionUntestedAlertOnceThenCleared(t *testing.T) {
	r := newRig(t)
	id := r.server("db-1")
	r.agent(id, true, proto.HealthSnapshot{MySQLOK: true}).attach()
	set := func(version string, alert bool) {
		t.Helper()
		if err := r.st.SetInventory(store.Inventory{ServerID: id, Connected: true, Version: version,
			VersionState: store.VersionUntested, VersionAlert: alert, UpdatedAt: r.clk.Now()}); err != nil {
			t.Fatal(err)
		}
		r.m.tick()
		r.m.tick()
	}
	set("8.4.3", false) // connected untested with consent: no alert
	if got := r.alerts(id, KindVersionUntested); len(got) != 0 {
		t.Fatalf("alerts without a change = %v", got)
	}
	set("8.4.3", true)
	got := r.alerts(id, KindVersionUntested)
	if len(got) != 1 || got[0].ClosedAt != nil {
		t.Fatalf("alerts = %+v, want one open", got)
	}
	for _, s := range []string{"db-1", "8.4.3", "8.0 dan 9.7"} {
		if !strings.Contains(got[0].Message, s) {
			t.Errorf("message %q lacks %q", got[0].Message, s)
		}
	}
	set("9.7.4", false)
	got = r.alerts(id, KindVersionUntested)
	if len(got) != 1 || got[0].ClosedAt == nil || got[0].CloseReason != "" {
		t.Fatalf("alerts after the change back = %+v, want one closed as recovered", got)
	}
}

// TestVersionAlertOfAFork: the alert of a fork names what is refused and
// promises nothing.
func TestVersionAlertOfAFork(t *testing.T) {
	r := newRig(t)
	id := r.server("db-1")
	r.agent(id, true, proto.HealthSnapshot{MySQLOK: true}).attach()
	if err := r.st.SetInventory(store.Inventory{ServerID: id, Connected: true, Version: "8.0.46-37",
		VersionState: store.VersionForked, VersionAlert: true, UpdatedAt: r.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	got := r.alerts(id, KindVersionUntested)
	if len(got) != 1 || !strings.Contains(got[0].Message, "bukan MySQL dari Oracle") ||
		!strings.Contains(got[0].Message, "Siapkan sebagai master") || strings.Contains(got[0].Message, "memutuskan") {
		t.Fatalf("alerts = %+v", got)
	}
}

func TestBoundedVersion(t *testing.T) {
	got := BoundedVersion("8.4.3\r\n<b>" + strings.Repeat("é", 100))
	if len(got) > maxShownVersion || strings.ContainsAny(got, "\r\n") || !strings.HasPrefix(got, "8.4.3") {
		t.Errorf("BoundedVersion = %q (%d bytes)", got, len(got))
	}
}
