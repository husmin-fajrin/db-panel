package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestQuarantineGrantsReachTheOperator (R355): the grants note of a
// quarantine sent without a job (the retry, the button) opens one alert per
// server, not another on a repeat, and a complete answer or inventory closes
// it.
func TestQuarantineGrantsReachTheOperator(t *testing.T) {
	g := pendingRig(t, nil)
	e := g.e
	e.alerts.st = e.st
	g.h.answer(g.c.id, &masterSnap)
	const note = "Akun MySQL agent di server ini (a@localhost) kurang hak."
	weak := proto.QuarantineResult{Applied: true, StartLocked: true, GrantsNote: note}
	g.m.reply("mysql.quarantine", weak)
	g.m.attach()
	e.r.OnOnline(g.m.id)
	e.waitFor("quarantine delivered", func() bool { return !g.pending() })

	open := func() (int64, string) {
		a, err := e.st.GetOpenAlert(monitor.KindQuarantineGrants, g.m.id)
		if err != nil {
			return 0, ""
		}
		return a.ID, a.Message
	}
	first, msg := open()
	for _, want := range []string{"Pesan dari agent db-master (bukan dari panel): " + note, "Segarkan"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("after the retry send: alert %q lacks %q", msg, want)
		}
	}
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	if again, _ := open(); again != first {
		t.Fatalf("a second alert %d after %d", again, first)
	}
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, StartLocked: true})
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	if id, _ := open(); id != 0 {
		t.Fatal("alert still open after a complete answer")
	}

	g.m.reply("mysql.quarantine", weak)
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	inv := proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3"}, Account: "a@localhost",
		MissingGrants: []string{"GRANT PROCESS ON *.* TO `a`@`localhost`"}}
	g.m.reply("mysql.inventory", inv)
	if _, err := e.r.RefreshInventory(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	if id, _ := open(); id == 0 {
		t.Fatal("alert closed by an inventory that still lacks grants")
	}
	inv.MissingGrants = nil
	g.m.reply("mysql.inventory", inv)
	if _, err := e.r.RefreshInventory(context.Background(), g.m.id); err != nil {
		t.Fatal(err)
	}
	if id, _ := open(); id != 0 {
		t.Fatal("alert still open after a complete inventory")
	}
}
