package web

import (
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
)

// TestOnlyRedGateKeepsTickRow (final review web M6): a page that lists red
// rows only still lists the backup row whose tick it shows, so the tick
// never stands without the row that explains it; with no other row red
// the list is drawn for it. Without the tick, yellow rows stay out.
func TestOnlyRedGateKeepsTickRow(t *testing.T) {
	disk := orchestrator.GateRow{Key: "disk", Label: "Ruang disk", Status: orchestrator.GateRed, Detail: "penuh"}
	backup := orchestrator.GateRow{Key: "backup", Label: "Cadangan (backup)", Status: orchestrator.GateYellow,
		Detail: "cadangan lama", NeedsAck: true}
	keys := func(v gateView) []string {
		var out []string
		for _, r := range v.Rows {
			out = append(out, r.Key)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		rows  []orchestrator.GateRow
		want  []string
		shown bool
	}{
		{"red and the tick row", []orchestrator.GateRow{disk, backup}, []string{"disk", "backup"}, true},
		{"the tick row alone", []orchestrator.GateRow{backup}, []string{"backup"}, true},
		{"yellow without a tick", []orchestrator.GateRow{disk, {Key: "backup", Status: orchestrator.GateYellow}},
			[]string{"disk"}, true},
	} {
		v := newGateView(orchestrator.GateResult{Rows: c.rows}, false, true)
		if got := keys(v); !equalStrings(got, c.want) || v.Shown() != c.shown {
			t.Errorf("%s: rows %v shown %v, want %v shown %v", c.name, got, v.Shown(), c.want, c.shown)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
