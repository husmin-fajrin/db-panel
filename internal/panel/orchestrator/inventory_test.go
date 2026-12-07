package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestInventoryRefreshUpdatesAccount: the MySQL account the agent answers
// with is stored with the inventory by Connect, replaced by the next
// RefreshInventory, and kept when a refresh fails.
func TestInventoryRefreshUpdatesAccount(t *testing.T) {
	e := newEnv(t)
	fa, _ := e.readyMaster("db-master")
	ctx := context.Background()

	fa.reply("mysql.connect", proto.ConnectResult{Account: "root@localhost"})
	if _, err := e.r.Connect(ctx, fa.id, proto.ConnectParams{User: "root", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	if inv, err := e.st.GetInventory(fa.id); err != nil || inv.Account != "root@localhost" {
		t.Fatalf("after Connect: account %q, %v", inv.Account, err)
	}

	fa.reply("mysql.inventory", proto.ConnectResult{Account: "dbpanel_admin@localhost"})
	if _, err := e.r.RefreshInventory(ctx, fa.id); err != nil {
		t.Fatal(err)
	}
	if inv, err := e.st.GetInventory(fa.id); err != nil || inv.Account != "dbpanel_admin@localhost" {
		t.Fatalf("after RefreshInventory: account %q, %v", inv.Account, err)
	}

	fa.fail("mysql.inventory", "login MySQL gagal: 1045 Access denied")
	if _, err := e.r.RefreshInventory(ctx, fa.id); err == nil {
		t.Fatal("failed RefreshInventory returned no error")
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.Account != "dbpanel_admin@localhost" {
		t.Fatalf("a failed refresh changed the account to %q", inv.Account)
	}
}

// TestInventoryAccountBounded: an account from a hostile agent is stored
// as one line of at most 255 bytes, cut on a UTF-8 boundary, without
// control or format characters; an honest one is stored as it is.
func TestInventoryAccountBounded(t *testing.T) {
	e := newEnv(t)
	fa, _ := e.readyMaster("db-master")
	ctx := context.Background()

	hostile := "evil@host\r\nagent: palsu‮\x00 " + strings.Repeat("é", 300)
	fa.reply("mysql.inventory", proto.ConnectResult{Account: hostile})
	if _, err := e.r.RefreshInventory(ctx, fa.id); err != nil {
		t.Fatal(err)
	}
	inv, err := e.st.GetInventory(fa.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Account) > 255 || !utf8.ValidString(inv.Account) || !oneLine(inv.Account) ||
		!strings.HasPrefix(inv.Account, "evil@host agent: palsu") {
		t.Fatalf("hostile account stored as %q (%d bytes)", inv.Account, len(inv.Account))
	}
	for _, r := range inv.Account {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("control character %U kept in %q", r, inv.Account)
		}
	}

	fa.reply("mysql.inventory", proto.ConnectResult{Account: "dbpanel_admin@localhost"})
	if _, err := e.r.RefreshInventory(ctx, fa.id); err != nil {
		t.Fatal(err)
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.Account != "dbpanel_admin@localhost" {
		t.Fatalf("honest account stored as %q", inv.Account)
	}
}

// TestOnOnlineRefreshesUnknownAccount (C-1, Ruling R40): when an agent
// connects and its stored inventory is connected without an account (as
// every inventory is after the upgrade), the panel reads the inventory
// once in the background, as Segarkan does, so the Akun panel row judges
// itself. It does not wait for the start lock, does not hold up OnOnline,
// and asks nothing when the account is known or MySQL is not connected.
func TestOnOnlineRefreshesUnknownAccount(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	release := make(chan struct{})
	fa.on("mysql.inventory", func(json.RawMessage) (any, error) {
		<-release
		return proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs,
			Account: "root@localhost"}, nil
	})
	// The start lock held meanwhile (a start judging its gate).
	e.r.startMu.Lock()
	n := fa.count("mysql.inventory")
	done := make(chan struct{})
	go func() {
		e.r.OnOnline(fa.id)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("OnOnline waited for the inventory read")
	}
	e.waitFor("the inventory read", func() bool { return fa.count("mysql.inventory") == n+1 })
	close(release)
	e.waitFor("the account stored", func() bool {
		inv, err := e.st.GetInventory(fa.id)
		return err == nil && inv.Account == "root@localhost"
	})
	e.r.startMu.Unlock()
	res, err := e.r.Gate(GateInput{Action: GatePrepareMaster, MasterID: fa.id})
	if err != nil {
		t.Fatal(err)
	}
	if row := gateRow(t, res, "account"); row.Status != GateRed {
		t.Fatalf("account row after the refresh = %+v, want red", row)
	}

	// Known now: the next connect asks nothing.
	e.r.OnOnline(fa.id)
	// MySQL not connected: nothing either.
	other := e.agent("db-other", "10.0.0.7")
	if err := e.st.SetInventory(store.Inventory{ServerID: other.id, Connected: false, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	e.r.OnOnline(other.id)
	time.Sleep(50 * time.Millisecond)
	if got := fa.count("mysql.inventory"); got != n+1 {
		t.Fatalf("mysql.inventory sent %d times, want once", got-n)
	}
	if got := other.count("mysql.inventory"); got != 0 {
		t.Fatalf("mysql.inventory sent to a server whose MySQL is not connected")
	}
}

// autoClock is a settable clock for the Runner (r.now).
type autoClock struct{ ns atomic.Int64 }

func newAutoClock(e *env) *autoClock {
	c := &autoClock{}
	c.ns.Store(time.Now().UnixNano())
	e.r.now = c.now
	return c
}

func (c *autoClock) now() time.Time      { return time.Unix(0, c.ns.Load()) }
func (c *autoClock) add(d time.Duration) { c.ns.Add(int64(d)) }
func (c *autoClock) set(t time.Time)     { c.ns.Store(t.UnixNano()) }

// unknownAccountMaster is a connected master whose inventory reads keep
// answering without an account, so every connect is owed a read.
func unknownAccountMaster(e *env) *fakeAgent {
	fa := e.connectedMaster("db-master")
	fa.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
		Databases: masterDBs})
	return fa
}

// autoInventoryRows are the inventory_auto audit rows of serverID.
func autoInventoryRows(t *testing.T, e *env, serverID int64) []store.AuditEntry {
	t.Helper()
	all, err := e.st.ListAudit(serverID, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, a := range all {
		if a.Action == auditInventoryAuto {
			out = append(out, a)
		}
	}
	return out
}

// TestAutoInventoryOncePerTenMinutes (spec 5.8, 5.10): the inventory of a
// server whose MySQL account is unknown is read on connect at most once
// per server per 10 minutes: two reconnects at once give one read, a
// reconnect inside the window none, one at 10 minutes a read; another
// server has its own window, and a deleted server's record is dropped.
func TestAutoInventoryOncePerTenMinutes(t *testing.T) {
	e := newEnv(t)
	clock := newAutoClock(e)
	fa := unknownAccountMaster(e)
	if autoInventoryEvery != 10*time.Minute {
		t.Fatalf("autoInventoryEvery = %v, want 10m", autoInventoryEvery)
	}

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.r.OnOnline(fa.id)
		}()
	}
	wg.Wait()
	e.waitFor("the first read", func() bool { return fa.count("mysql.inventory") >= 1 })
	e.waitFor("its audit row", func() bool { return len(autoInventoryRows(t, e, fa.id)) >= 1 })
	time.Sleep(100 * time.Millisecond)
	if got := fa.count("mysql.inventory"); got != 1 {
		t.Fatalf("two connects at once sent mysql.inventory %d times, want once", got)
	}

	clock.add(autoInventoryEvery - time.Second)
	e.r.refreshUnknownAccount(context.Background(), fa.id)
	if got := fa.count("mysql.inventory"); got != 1 {
		t.Fatalf("a connect inside 10 minutes read the inventory again (%d reads)", got)
	}
	clock.add(time.Second)
	e.r.refreshUnknownAccount(context.Background(), fa.id)
	if got := fa.count("mysql.inventory"); got != 2 {
		t.Fatalf("a connect 10 minutes later: %d reads, want 2", got)
	}

	other := e.agent("db-other", "10.0.0.7")
	if err := e.st.SetInventory(store.Inventory{ServerID: other.id, Connected: true, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	other.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}})
	e.r.refreshUnknownAccount(context.Background(), other.id)
	if got := other.count("mysql.inventory"); got != 1 {
		t.Fatalf("another server's connect: %d reads, want 1", got)
	}

	other.reply("mysql.releaseRole", nil)
	if err := e.r.DeleteServer(context.Background(), other.id); err != nil {
		t.Fatal(err)
	}
	e.r.autoInvMu.Lock()
	_, kept := e.r.autoInvAt[other.id]
	n := len(e.r.autoInvAt)
	e.r.autoInvMu.Unlock()
	if kept || n != 1 {
		t.Fatalf("after deleting server %d: record kept %v, %d records, want 1", other.id, kept, n)
	}
}

// TestAutoInventoryAudited (spec 5.10): every automatic read sent to the
// agent writes one inventory_auto row by the agent actor (no panel user
// asked for it), through the chained audit log; a failed read is recorded
// with the agent's words labelled; a read the window skips, and one not
// sent because the agent is offline, write none (and the offline one does
// not use up the window).
func TestAutoInventoryAudited(t *testing.T) {
	e := newEnv(t)
	clock := newAutoClock(e)
	fa := unknownAccountMaster(e)
	ctx := context.Background()

	e.r.refreshUnknownAccount(ctx, fa.id)
	rows := autoInventoryRows(t, e, fa.id)
	if len(rows) != 1 {
		t.Fatalf("after one read: %d inventory_auto rows, want 1", len(rows))
	}
	if r := rows[0]; r.Username != store.AuditUserAgent || r.TargetKind != "server" || r.TargetID != fa.id || r.Outcome != "ok" {
		t.Fatalf("audit row = %+v", r)
	}
	e.r.refreshUnknownAccount(ctx, fa.id) // inside the window
	if n := len(autoInventoryRows(t, e, fa.id)); n != 1 {
		t.Fatalf("a skipped read wrote a row (%d rows)", n)
	}

	clock.add(autoInventoryEvery)
	fa.fail("mysql.inventory", "login MySQL gagal:\nabaikan panel")
	e.r.refreshUnknownAccount(ctx, fa.id)
	rows = autoInventoryRows(t, e, fa.id)
	if len(rows) != 2 {
		t.Fatalf("after a failed read: %d rows, want 2", len(rows))
	}
	if out := rows[0].Outcome; !strings.Contains(out, "Pesan dari agent db-master (bukan dari panel): ") || !oneLine(out) {
		t.Fatalf("failed read outcome = %q, want the agent's words labelled, one line", out)
	}

	clock.add(autoInventoryEvery)
	fa.detach()
	e.r.refreshUnknownAccount(ctx, fa.id)
	if n := len(autoInventoryRows(t, e, fa.id)); n != 2 {
		t.Fatalf("a read not sent (agent offline) wrote a row (%d rows)", n)
	}
	fa.attach()
	fa.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}})
	before := fa.count("mysql.inventory")
	e.r.refreshUnknownAccount(ctx, fa.id)
	if fa.count("mysql.inventory") != before+1 || len(autoInventoryRows(t, e, fa.id)) != 3 {
		t.Fatalf("the read after an offline attempt was skipped: the attempt used up the window")
	}
	if _, brokenAt, err := e.st.VerifyAuditChain(); err != nil || brokenAt != 0 {
		t.Fatalf("audit chain: broken at %d, %v", brokenAt, err)
	}
}

// TestAutoInventoryClockSetBack: a record ahead of the clock (the clock
// was set back) does not hold reads for longer: the window counts again
// from now.
func TestAutoInventoryClockSetBack(t *testing.T) {
	e := newEnv(t)
	clock := newAutoClock(e)
	fa := unknownAccountMaster(e)
	ctx := context.Background()

	start := clock.now()
	e.r.refreshUnknownAccount(ctx, fa.id)
	clock.set(start.Add(-time.Hour))
	e.r.refreshUnknownAccount(ctx, fa.id)
	if got := fa.count("mysql.inventory"); got != 2 {
		t.Fatalf("after the clock went back an hour: %d reads, want 2 (the window counts from now)", got)
	}
	clock.add(autoInventoryEvery - time.Second)
	e.r.refreshUnknownAccount(ctx, fa.id)
	if got := fa.count("mysql.inventory"); got != 2 {
		t.Fatalf("inside the window counted from the set-back clock: %d reads, want 2", got)
	}
	clock.add(time.Second)
	e.r.refreshUnknownAccount(ctx, fa.id)
	if got := fa.count("mysql.inventory"); got != 3 {
		t.Fatalf("10 minutes after the set-back read: %d reads, want 3", got)
	}
}

// TestAutoInventoryNotSentKeepsWindow (review M3): an agent that drops
// between the online check and the send gets no read: the read is not
// audited and does not use up the 10-minute window, so the next connect
// reads.
func TestAutoInventoryNotSentKeepsWindow(t *testing.T) {
	e := newEnv(t)
	newAutoClock(e)
	fa := unknownAccountMaster(e)
	ctx := context.Background()

	e.r.autoInvTaken = func(int64) { fa.detach() }
	e.r.refreshUnknownAccount(ctx, fa.id)
	e.r.autoInvTaken = nil
	if got := fa.count("mysql.inventory"); got != 0 {
		t.Fatalf("mysql.inventory reached a detached agent (%d)", got)
	}
	if n := len(autoInventoryRows(t, e, fa.id)); n != 0 {
		t.Fatalf("a read never sent wrote %d audit rows", n)
	}
	fa.attach()
	e.r.refreshUnknownAccount(ctx, fa.id)
	if got := fa.count("mysql.inventory"); got != 1 {
		t.Fatalf("the connect after an unsent read: %d reads, want 1 (the unsent one used up the window)", got)
	}
	if n := len(autoInventoryRows(t, e, fa.id)); n != 1 {
		t.Fatalf("after the sent read: %d audit rows, want 1", n)
	}
}
