package mysql

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestPendingRefusalNamesExit (E2b M2, M1): P850 names what locks this server
// when that is wanted, and a release dated ahead of the clock is not said to
// have come after the promote. Both fit the 300 characters the panel shows.
func TestPendingRefusalNamesExit(t *testing.T) {
	const exit = "sudo dbpanel agent set-role quarantined, lalu sudo dbpanel agent set-source <host:port master baru>"
	for _, c := range []struct {
		name       string
		at         time.Duration
		want, deny string
	}{
		{"past", -time.Minute, "sesudah promote itu", "lebih baru daripada jam"},
		{"future", time.Hour, "lebih baru daripada jam server ini", "sesudah promote itu"},
	} {
		p, err := LoadPins(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := writePin(p.path(RootReleaseFile), fmt.Sprintf("unknown@%d", time.Now().Add(c.at).Unix())); err != nil {
			t.Fatal(err)
		}
		got := p.allowPendingQuarantine(3600)
		if got == nil {
			t.Fatalf("%s: not refused", c.name)
		}
		msg := got.Error()
		if !strings.Contains(msg, c.want) || strings.Contains(msg, c.deny) || !strings.HasSuffix(msg, exit) {
			t.Errorf("%s: %q", c.name, msg)
		}
		if n := utf8.RuneCountInString(msg); n > 300 {
			t.Errorf("%s: %d characters, the panel cuts at 300", c.name, n)
		}
	}
}
