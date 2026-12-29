package monitor

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestOtherMySQLAlert: the agent's "different" opens one alert that a
// report saying "same" closes; "unknown" and a report without the field
// (an old agent, or MySQL not answering) leave it open with the time it was
// last said.
func TestOtherMySQLAlert(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db1")
	snap := func(check, reason string, mysqlOK bool) proto.HealthSnapshot {
		s := masterSnap(srcUUID + ":1-10")
		s.MySQLOK, s.ProcessCheck, s.ProcessReason, s.RolePin = mysqlOK, check, reason, "master"
		return s
	}
	ma := r.agent(mID, true, snap("", "", true))
	set := func(check, reason string, mysqlOK bool) {
		ma.setSnap(func(p *proto.HealthSnapshot) { *p = snap(check, reason, mysqlOK) })
		ma.send()
		r.m.tick()
	}
	// Never opened by anything but "different".
	set("", "", true)
	set(proto.ProcessUnknown, proto.ProcessReasonNoProcess, true)
	set(proto.ProcessSame, proto.ProcessReasonDataDir, true)
	set("something else", "", true)
	r.noAlerts(mID, KindMySQLOtherInstance)

	seen := r.clk.Now()
	set(proto.ProcessDifferent, proto.ProcessReasonOtherDataDir, true)
	want := fmt.Sprintf(textOtherInstance, seen.Local().Format("02-01 15:04"))
	a := r.openAlert(mID, KindMySQLOtherInstance)
	if a.Message != want {
		t.Fatalf("message = %q, want %q", a.Message, want)
	}
	// Still said later: the same alert, with the later time.
	r.clk.Add(3 * time.Minute)
	seen = r.clk.Now()
	set(proto.ProcessDifferent, proto.ProcessReasonNotMysqld, true)
	want = fmt.Sprintf(textOtherNotMySQL, seen.Local().Format("02-01 15:04"))
	r.wantAlerts(mID, KindMySQLOtherInstance, 1, true)
	if got := r.openAlert(mID, KindMySQLOtherInstance).Message; got != want {
		t.Errorf("not mysqld: message = %q, want %q", got, want)
	}
	// Neither promises that the panel fixes it, and both start outside it.
	for _, text := range []string{textOtherInstance, textOtherNotMySQL} {
		for _, part := range []string{"Panel tidak punya tombol", "di luar panel", "dipakai aplikasi", "baru kemudian",
			"sesudah mengikuti peringatan lain di halaman server ini, bila ada, jadikan"} {
			if !strings.Contains(text, part) {
				t.Errorf("text lacks %q: %s", part, text)
			}
		}
	}
	for _, later := range []struct {
		check, reason string
		mysqlOK       bool
	}{
		{proto.ProcessUnknown, proto.ProcessReasonTimeout, true},
		{"", "", true},  // an old agent
		{"", "", false}, // MySQL does not answer
	} {
		r.clk.Add(3 * time.Minute)
		set(later.check, later.reason, later.mysqlOK)
		r.wantAlerts(mID, KindMySQLOtherInstance, 1, true)
		if got := r.openAlert(mID, KindMySQLOtherInstance).Message; got != want {
			t.Errorf("after %q: message = %q, want the last positive answer %q", later.check, got, want)
		}
	}
	set(proto.ProcessSame, proto.ProcessReasonServicePID, true)
	as := r.alerts(mID, KindMySQLOtherInstance)
	if len(as) != 1 || as[0].ClosedAt == nil || as[0].CloseReason != "" {
		t.Fatalf("after same = %+v, want closed as recovered", as)
	}
}
