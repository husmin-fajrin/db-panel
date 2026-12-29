package monitor

import (
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestStartLogUnwatchedAlert (R-122): a quarantined server whose agent
// cannot watch the MySQL error log has one alert while that stands, closed
// once the agent says there is nothing to report.
func TestStartLogUnwatchedAlert(t *testing.T) {
	r := newRig(t)
	down := func(report string, checked bool) proto.HealthSnapshot {
		s := quarSnap(&proto.StartLockState{Present: true, Locked: true})
		s.MySQLOK, s.StartLogUnread, s.StartLogChecked = false, report, checked
		return s
	}
	mID, _, ma := r.quarantined(down("Log error MySQL tidak terbaca: /x (izin ditolak).\n", true))
	ma.send()
	ma.send()
	r.m.tick()
	as := r.alerts(mID, KindStartLogUnwatched)
	if len(as) != 1 || as[0].ClosedAt != nil || as[0].Message != "Pesan dari agent: Log error MySQL tidak terbaca: /x (izin ditolak)." {
		t.Fatalf("alerts = %+v, want one open with the agent's words", as)
	}
	set := func(s proto.HealthSnapshot) {
		ma.setSnap(func(p *proto.HealthSnapshot) { *p = s })
		ma.send()
	}
	set(down("lain "+strings.Repeat("y", 900)+" AKHIR", true))
	if as = r.alerts(mID, KindStartLogUnwatched); len(as) != 1 || !strings.HasSuffix(as[0].Message, "AKHIR") {
		t.Fatalf("after a new reason = %+v", as)
	}
	// A restarted agent has not looked yet: that says nothing.
	set(down("", false))
	if !r.isOpen(mID, KindStartLogUnwatched) {
		t.Fatal("closed by a report of an agent that has not looked at the log")
	}
	set(down("", true))
	as = r.alerts(mID, KindStartLogUnwatched)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason != "" {
		t.Fatalf("after the log is readable = %+v, want closed as recovered", as)
	}
	// MySQL answering ends it too.
	set(down("x", true))
	up := down("", false)
	up.MySQLOK = true
	set(up)
	if r.isOpen(mID, KindStartLogUnwatched) {
		t.Fatal("still open while MySQL answers")
	}
	// Leaving quarantine closes it with that reason.
	set(down("x", true))
	if err := r.st.SetServerRole(mID, store.RoleUnassigned); err != nil {
		t.Fatal(err)
	}
	r.m.tick()
	as = r.alerts(mID, KindStartLogUnwatched)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason == "" {
		t.Fatalf("after leaving quarantine = %+v", as)
	}
}
