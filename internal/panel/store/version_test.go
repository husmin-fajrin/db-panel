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
	for _, c := range []struct {
		state, version string
		connected      bool
		want           string
	}{
		{VersionTested, "8.0.46", true, NoticeNone},
		// A tested-looking string the agent calls untested is marked.
		{VersionUntested, "8.0.36-28", true, NoticeUntested},
		{VersionForked, "8.0.36-28", true, NoticeFork},
		// No field: a tested series cannot be told, another one is untested.
		{VersionUnknown, "8.0.46", true, NoticeUnconfirmed},
		{VersionUnknown, "", true, NoticeUnconfirmed},
		{VersionUnknown, "8.4.3", true, NoticeUntested},
		{VersionNotRecorded, "8.4.3", true, NoticeNone},
		{VersionUntested, "8.4.3", false, NoticeNone},
		{VersionUntested, "10.11.6-MariaDB", true, NoticeNone},
	} {
		i := Inventory{Connected: c.connected, Version: c.version, VersionState: c.state}
		if got := i.Notice(); got != c.want {
			t.Errorf("Notice(%q, %q, connected %v) = %q, want %q", c.state, c.version, c.connected, got, c.want)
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
