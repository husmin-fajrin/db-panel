package store

import (
	"testing"
	"time"
)

// TestInventoryVersionState: the state and the alert flag are stored, the
// mark follows the agent's answer and never the version string, and a
// version the panel cannot use is not marked.
func TestInventoryVersionState(t *testing.T) {
	st := openTemp(t)
	srv, err := st.CreateServer("db-1")
	if err != nil {
		t.Fatal(err)
	}
	inv := Inventory{ServerID: srv.ID, Connected: true, Version: "8.0.36-28", Series: "8.0",
		VersionState: VersionUntested, VersionAlert: true, UpdatedAt: time.Now()}
	if err := st.SetInventory(inv); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetInventory(srv.ID)
	if err != nil || got.VersionState != VersionUntested || !got.VersionAlert {
		t.Fatalf("stored state %q alert %v, %v", got.VersionState, got.VersionAlert, err)
	}
	// A tested-looking string the agent calls untested is marked.
	if !got.Untested() {
		t.Error("8.0.36-28 reported untested: not marked")
	}
	for _, c := range []struct {
		state, version string
		connected      bool
		want           bool
	}{
		{VersionTested, "8.0.46", true, false},
		{VersionUnknown, "8.0.46", true, true},
		{VersionNotRecorded, "8.0.46", true, false},
		{VersionNotRecorded, "8.4.3", true, false}, // the panel does not judge a string
		{VersionUntested, "8.4.3", false, false},
		{VersionUntested, "10.11.6-MariaDB", true, false},
	} {
		i := Inventory{Connected: c.connected, Version: c.version, VersionState: c.state}
		if i.Untested() != c.want {
			t.Errorf("Untested(%q, %q, connected %v) = %v, want %v", c.state, c.version, c.connected, !c.want, c.want)
		}
	}
	alerts, err := st.VersionAlerts()
	if err != nil || len(alerts) != 1 || alerts[srv.ID] != (VersionAlert{Server: "db-1", Version: "8.0.36-28"}) {
		t.Errorf("VersionAlerts = %v, %v", alerts, err)
	}
	got.VersionAlert = false
	if err := st.SetInventory(got); err != nil {
		t.Fatal(err)
	}
	if alerts, err := st.VersionAlerts(); err != nil || len(alerts) != 0 {
		t.Errorf("VersionAlerts after clearing = %v, %v", alerts, err)
	}
}
