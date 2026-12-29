package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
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
	if strings.Contains(msg, "karantina terakhir GAGAL") {
		t.Fatalf("a good send's alert says the quarantine failed: %q", msg)
	}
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

// TestFailedQuarantineSendRaisesGrantsAlert (R355): a send without a job
// that fails for the agent's account opens the alert with the remedy whole,
// once however often it is retried; another failure opens none; a later good
// send closes it.
func TestFailedQuarantineSendRaisesGrantsAlert(t *testing.T) {
	clk := &retryClock{}
	g := pendingRig(t, clk)
	e := g.e
	e.alerts.st = e.st
	g.h.answer(g.c.id, &masterSnap)
	startRound(e)
	note := "Akun MySQL agent di server ini (dbpanel_admin@localhost) kurang hak. " + strings.Repeat("x", 500) + " AKHIR-CARA."
	g.m.fail("mysql.quarantine", "berkas replika belum terbaca")
	g.m.attach()
	e.r.OnOnline(g.m.id)
	sent := func(n int) {
		t.Helper()
		e.waitFor("refusal recorded", func() bool {
			d, ok := e.r.retryOf(g.m.id)
			return g.m.count("mysql.quarantine") == n && ok && !d.inflight
		})
	}
	sent(1)
	if _, err := e.st.GetOpenAlert(monitor.KindQuarantineGrants, g.m.id); err == nil {
		t.Fatal("alert for a failure that is not the account's")
	}
	g.m.on("mysql.quarantine", func(json.RawMessage) (any, error) {
		return nil, accountFailure{errors.New("Error 1227 (42000): Access denied"), note}
	})
	var first int64
	for n := 2; n <= 4; n++ {
		clk.advance(quarantineRetryMax)
		sent(n)
		a, err := e.st.GetOpenAlert(monitor.KindQuarantineGrants, g.m.id)
		if err != nil || !strings.Contains(a.Message, "AKHIR-CARA.") || !strings.Contains(a.Message, "Segarkan") ||
			!strings.Contains(a.Message, "Kiriman karantina terakhir GAGAL") ||
			!strings.Contains(a.Message, "tidak bisa memastikan master lama ini terkunci") ||
			strings.Contains(a.Message, "BELUM terpasang") {
			t.Fatalf("after send %d: alert %q, %v", n, a.Message, err)
		}
		if first == 0 {
			first = a.ID
		} else if a.ID != first {
			t.Fatalf("a second alert %d after %d", a.ID, first)
		}
	}
	g.m.reply("mysql.quarantine", proto.QuarantineResult{Applied: true, StartLocked: true})
	clk.advance(quarantineRetryMax)
	e.waitFor("quarantine delivered", func() bool { return !g.pending() })
	if _, err := e.st.GetOpenAlert(monitor.KindQuarantineGrants, g.m.id); err == nil {
		t.Fatal("alert still open after a good send")
	}

	// The button, on the delivered quarantine.
	g.m.on("mysql.quarantine", func(json.RawMessage) (any, error) {
		return nil, accountFailure{errors.New("Error 1227 (42000): Access denied"), note}
	})
	if _, err := e.r.RequarantineOldMaster(context.Background(), g.m.id); err == nil {
		t.Fatal("button: want the failure")
	}
	if _, err := e.st.GetOpenAlert(monitor.KindQuarantineGrants, g.m.id); err != nil {
		t.Fatalf("button: no alert: %v", err)
	}
}

// accountFailure is an agent's failure that carries its account note.
type accountFailure struct {
	error
	note string
}

func (f accountFailure) AccountNote() string { return f.note }
