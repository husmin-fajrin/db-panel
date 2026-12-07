package store

import (
	"errors"
	"testing"
	"time"
)

func TestOpenAlertRefusesDuplicateOpen(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	b := mustServer(t, s, "b")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, TopologyID: 3, OpenedAt: t0, Message: "server a mati"})
	if err != nil || id == 0 {
		t.Fatalf("OpenAlert: %d, %v", id, err)
	}
	if _, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0.Add(time.Minute)}); !errors.Is(err, ErrAlertOpen) {
		t.Fatalf("duplicate OpenAlert err = %v, want ErrAlertOpen", err)
	}
	// Another kind or another server is independent.
	if _, err := s.OpenAlert(Alert{Kind: "lag", ServerID: a.ID, OpenedAt: t0}); err != nil {
		t.Fatalf("other kind: %v", err)
	}
	if _, err := s.OpenAlert(Alert{Kind: "down", ServerID: b.ID, OpenedAt: t0}); err != nil {
		t.Fatalf("other server: %v", err)
	}

	got, err := s.GetOpenAlert("down", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Kind != "down" || got.ServerID != a.ID || got.TopologyID != 3 || !got.OpenedAt.Equal(t0) ||
		got.ClosedAt != nil || got.LastNotifiedAt != nil || got.NotifyCount != 0 ||
		got.Message != "server a mati" || got.TelegramState != TelegramPending || got.TelegramError != "" {
		t.Fatalf("alert = %+v", got)
	}
	if _, err := s.GetOpenAlert("disk", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetOpenAlert missing: %v", err)
	}
	open, err := s.ListOpenAlerts()
	if err != nil || len(open) != 3 {
		t.Fatalf("ListOpenAlerts = %+v, %v", open, err)
	}
}

func TestCloseAlertThenReopen(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseAlert(id, t0.Add(time.Hour)); err != nil {
		t.Fatalf("CloseAlert: %v", err)
	}
	if err := s.CloseAlert(id, t0.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("closing a closed alert: %v", err)
	}
	if err := s.CloseAlert(999, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("closing a missing alert: %v", err)
	}
	if _, err := s.GetOpenAlert("down", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetOpenAlert after close: %v", err)
	}
	if open, _ := s.ListOpenAlerts(); len(open) != 0 {
		t.Fatalf("open alerts = %+v", open)
	}

	id2, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0.Add(3 * time.Hour)})
	if err != nil || id2 == id {
		t.Fatalf("reopen = %d, %v", id2, err)
	}

	all, err := s.ListAlerts(t0, 10)
	if err != nil || len(all) != 2 || all[0].ID != id2 || all[1].ID != id {
		t.Fatalf("ListAlerts (newest first) = %+v, %v", all, err)
	}
	if all[1].ClosedAt == nil || !all[1].ClosedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("closed_at = %v", all[1].ClosedAt)
	}
	if got, _ := s.ListAlerts(t0.Add(time.Hour), 10); len(got) != 1 || got[0].ID != id2 {
		t.Fatalf("ListAlerts since = %+v", got)
	}
	if got, _ := s.ListAlerts(t0, 1); len(got) != 1 {
		t.Fatalf("ListAlerts limit = %+v", got)
	}
}

func TestSetAlertNotifiedAndMessage(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0, Message: "old"})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetAlertNotified(id, 0, t0.Add(time.Minute), TelegramFailed, "timeout"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetOpenAlert("down", a.ID)
	if got.NotifyCount != 0 || got.TelegramState != TelegramFailed || got.TelegramError != "timeout" ||
		got.LastNotifiedAt == nil || !got.LastNotifiedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("after failed = %+v", got)
	}
	if err := s.SetAlertNotified(id, 0, t0.Add(2*time.Minute), TelegramSent, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertNotified(id, 0, t0.Add(3*time.Minute), TelegramSent, ""); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetOpenAlert("down", a.ID)
	if got.NotifyCount != 2 || got.TelegramState != TelegramSent || got.TelegramError != "" ||
		!got.LastNotifiedAt.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("after sent = %+v", got)
	}
	if err := s.SetAlertMessage(id, "new"); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetOpenAlert("down", a.ID); got.Message != "new" {
		t.Fatalf("message = %q", got.Message)
	}
	if err := s.SetAlertNotified(999, 0, t0, TelegramSent, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetAlertNotified missing: %v", err)
	}
	if err := s.SetAlertMessage(999, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetAlertMessage missing: %v", err)
	}
}

func TestListAlertsToNotifyAndSetTelegramState(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	open := func(kind string, at time.Time) int64 {
		t.Helper()
		id, err := s.OpenAlert(Alert{Kind: kind, ServerID: a.ID, OpenedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	stillOpen := open("down", t0.Add(time.Minute))
	closedPending := open("lag", t0)
	recovered := open("disk", t0.Add(2*time.Minute))
	for _, id := range []int64{closedPending, recovered} {
		if err := s.CloseAlert(id, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetAlertTelegramState(recovered, 0, TelegramRecovered, ""); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListAlertsToNotify()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != closedPending || got[1].ID != stillOpen {
		t.Fatalf("ListAlertsToNotify (oldest first, no recovered_sent) = %+v", got)
	}

	// SetAlertTelegramState touches neither the count nor the time.
	if err := s.SetAlertTelegramState(stillOpen, 0, TelegramSent, "x"); err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetOpenAlert("down", a.ID)
	if g.TelegramState != TelegramSent || g.TelegramError != "x" || g.NotifyCount != 0 || g.LastNotifiedAt != nil {
		t.Fatalf("after SetAlertTelegramState = %+v", g)
	}
	if err := s.SetAlertTelegramState(999, 0, TelegramSent, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetAlertTelegramState missing: %v", err)
	}
}

// TestAlertCloseReasonAndNeighbours: a close reason is kept; the previous
// alert's close time, a later alert and the count opened since a time are
// read per kind and server.
func TestAlertCloseReasonAndNeighbours(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	b := mustServer(t, s, "b")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

	id1, _ := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0})
	if prev, err := s.PreviousAlertClosedAt("down", a.ID, id1); err != nil || prev != nil {
		t.Fatalf("previous of the first = %v, %v", prev, err)
	}
	if err := s.CloseAlertWithReason(id1, t0.Add(time.Minute), "Resync ulang dimulai"); err != nil {
		t.Fatal(err)
	}
	s.OpenAlert(Alert{Kind: "down", ServerID: b.ID, OpenedAt: t0.Add(2 * time.Minute)})
	id2, _ := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0.Add(3 * time.Minute)})
	prev, err := s.PreviousAlertClosedAt("down", a.ID, id2)
	if err != nil || prev == nil || !prev.Equal(t0.Add(time.Minute)) {
		t.Fatalf("previous closed at = %v, %v", prev, err)
	}
	if later, err := s.LaterAlertExists("down", a.ID, id1, t0.Add(time.Hour)); err != nil || !later {
		t.Fatalf("later after the first = %v, %v", later, err)
	}
	if later, _ := s.LaterAlertExists("down", a.ID, id1, t0.Add(3*time.Minute)); later {
		t.Fatal("later after the first, opened before 10:03")
	}
	if later, _ := s.LaterAlertExists("down", a.ID, id2, t0.Add(time.Hour)); later {
		t.Fatal("later after the newest")
	}
	if n, err := s.CountAlertsOpenedSince("down", a.ID, t0.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("count since = %d, %v", n, err)
	}
	all, _ := s.ListAlerts(t0, 10)
	for _, x := range all {
		want := ""
		if x.ID == id1 {
			want = "Resync ulang dimulai"
		}
		if x.CloseReason != want {
			t.Errorf("alert %d close reason = %q, want %q", x.ID, x.CloseReason, want)
		}
	}
}

// TestPruneAlertsClosedBefore: only alerts closed before the cutoff go;
// open alerts stay however old they are.
func TestPruneAlertsClosedBefore(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	now := time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	add := func(kind string, opened time.Time, closed *time.Time) int64 {
		t.Helper()
		id, err := s.OpenAlert(Alert{Kind: kind, ServerID: a.ID, OpenedAt: opened})
		if err != nil {
			t.Fatal(err)
		}
		if closed != nil {
			if err := s.CloseAlert(id, *closed); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	at := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }
	oldClosed := add("down", now.Add(-100*day), at(91*day))
	recentClosed := add("lag", now.Add(-100*day), at(89*day))
	oldOpen := add("disk", now.Add(-400*day), nil)

	n, err := s.PruneAlertsClosedBefore(now.Add(-90 * day))
	if err != nil || n != 1 {
		t.Fatalf("PruneAlertsClosedBefore = %d, %v; want 1", n, err)
	}
	left, err := s.ListAlerts(time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, al := range left {
		ids[al.ID] = true
	}
	if ids[oldClosed] || !ids[recentClosed] || !ids[oldOpen] || len(left) != 2 {
		t.Fatalf("alerts left = %+v; want the recent closed and the old open one", left)
	}
}

// TestAlertReopenedWithinTenMinutes: an alert of the same kind for the
// same server (and topology) that closed less than the window ago is
// reopened in place: same id, open again, the new message, opened at the
// reopen, no close reason, and a clean Telegram record so the notifier
// sends it as a new alert (K48). One that closed longer ago is not.
func TestAlertReopenedWithinTenMinutes(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	const window = 10 * time.Minute

	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, TopologyID: 3, OpenedAt: t0, Message: "mati"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertNotified(id, 0, t0, TelegramSent, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReopenAlert("down", a.ID, 3, t0, window, "mati"); ok || err != nil {
		t.Fatalf("ReopenAlert of an open alert: ok %v, err %v", ok, err)
	}
	closed := t0.Add(time.Hour)
	if err := s.CloseAlertWithReason(id, closed, "replika dilepas dari panel"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertTelegramState(id, 0, TelegramRecovered, ""); err != nil {
		t.Fatal(err)
	}
	reopenAt := closed.Add(9 * time.Minute)
	got, ok, err := s.ReopenAlert("down", a.ID, 3, reopenAt, window, "mati lagi")
	if err != nil || !ok || got != id {
		t.Fatalf("ReopenAlert 9 min after the close = %d, %v, %v; want %d, true", got, ok, err, id)
	}
	al, err := s.GetOpenAlert("down", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if al.ID != id || al.ClosedAt != nil || al.CloseReason != "" || !al.OpenedAt.Equal(reopenAt) ||
		al.Message != "mati lagi" || al.TelegramState != TelegramPending || al.TelegramError != "" ||
		al.LastNotifiedAt != nil || al.NotifyCount != 0 || al.TopologyID != 3 {
		t.Fatalf("reopened alert = %+v", al)
	}
	if open, err := s.ListOpenAlerts(); err != nil || len(open) != 1 || open[0].ID != id {
		t.Fatalf("ListOpenAlerts = %+v, %v", open, err)
	}
	if todo, err := s.ListAlertsToNotify(); err != nil || len(todo) != 1 || todo[0].ID != id {
		t.Fatalf("ListAlertsToNotify = %+v, %v", todo, err)
	}

	// Closed 11 minutes ago: no reopen; a new alert opens.
	closed2 := reopenAt.Add(time.Minute)
	if err := s.CloseAlert(id, closed2); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReopenAlert("down", a.ID, 3, closed2.Add(11*time.Minute), window, "mati"); ok || err != nil {
		t.Fatalf("ReopenAlert 11 min after the close: ok %v, err %v", ok, err)
	}
	id2, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, TopologyID: 3, OpenedAt: closed2.Add(11 * time.Minute)})
	if err != nil || id2 == id {
		t.Fatalf("OpenAlert after the window = %d, %v", id2, err)
	}
	// Only the newest alert of the kind is ever reopened.
	if err := s.CloseAlert(id2, closed2.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.ReopenAlert("down", a.ID, 3, closed2.Add(13*time.Minute), window, "x"); !ok || err != nil || got != id2 {
		t.Fatalf("ReopenAlert = %d, %v, %v; want the newest, %d", got, ok, err, id2)
	}
}

// TestAlertReopenKeyedByKindServerTopology: an alert is reopened only for
// its own kind, server and topology; anything else opens a new alert.
func TestAlertReopenKeyedByKindServerTopology(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	b := mustServer(t, s, "b")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, TopologyID: 3, OpenedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseAlert(id, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(2 * time.Minute)
	for _, tc := range []struct {
		name   string
		kind   string
		server int64
		topo   int64
	}{
		{"another kind", "lag", a.ID, 3},
		{"another server", "down", b.ID, 3},
		{"another topology", "down", a.ID, 4},
	} {
		if got, ok, err := s.ReopenAlert(tc.kind, tc.server, tc.topo, now, 10*time.Minute, "x"); ok || err != nil {
			t.Errorf("%s: ReopenAlert = %d, %v, %v; want no reopen", tc.name, got, ok, err)
		}
	}
	if al, err := s.ListAlerts(time.Time{}, 10); err != nil || len(al) != 1 || al[0].ClosedAt == nil {
		t.Fatalf("alerts = %+v, %v; want the one alert still closed", al, err)
	}
}

// TestAlertReopenWindowClockSetBack: a close stamped after now (the clock
// was set back) is outside the window, as is one far in the past (the
// clock jumped forward); neither reopens, a new alert opens, and the next
// reopen works from the new alert.
func TestAlertReopenWindowClockSetBack(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseAlert(id, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	back := t0.Add(-time.Hour) // clock set back an hour
	if _, ok, err := s.ReopenAlert("down", a.ID, 0, back, 10*time.Minute, "x"); ok || err != nil {
		t.Fatalf("ReopenAlert with the close in the future: ok %v, err %v", ok, err)
	}
	id2, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: back})
	if err != nil || id2 == id {
		t.Fatalf("OpenAlert = %d, %v", id2, err)
	}
	if err := s.CloseAlert(id2, back.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.ReopenAlert("down", a.ID, 0, back.Add(3*time.Minute), 10*time.Minute, "x"); !ok || err != nil || got != id2 {
		t.Fatalf("ReopenAlert after the set-back = %d, %v, %v; want %d", got, ok, err, id2)
	}
	if err := s.CloseAlert(id2, back.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReopenAlert("down", a.ID, 0, back.Add(48*time.Hour), 10*time.Minute, "x"); ok || err != nil {
		t.Fatalf("ReopenAlert after a jump forward: ok %v, err %v", ok, err)
	}
}

// TestAlertReopenKeepsFlapHistory: the notifier's flap control still sees
// a reopened alert as reopened: the close before its reopen
// (PreviousAlertClosedAt) and every open in a span (CountAlertsOpenedSince),
// counted once each.
func TestAlertReopenKeepsFlapHistory(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if prev, err := s.PreviousAlertClosedAt("down", a.ID, id); err != nil || prev != nil {
		t.Fatalf("PreviousAlertClosedAt of a first alert = %v, %v", prev, err)
	}
	at := t0
	for i := range 3 {
		at = at.Add(30 * time.Second)
		if err := s.CloseAlert(id, at); err != nil {
			t.Fatal(err)
		}
		closed := at
		at = at.Add(30 * time.Second)
		if got, ok, err := s.ReopenAlert("down", a.ID, 0, at, 10*time.Minute, "x"); !ok || err != nil || got != id {
			t.Fatalf("reopen %d = %d, %v, %v", i, got, ok, err)
		}
		if prev, err := s.PreviousAlertClosedAt("down", a.ID, id); err != nil || prev == nil || !prev.Equal(closed) {
			t.Fatalf("reopen %d: PreviousAlertClosedAt = %v, %v; want %v", i, prev, err, closed)
		}
	}
	// Opens at t0, +1, +2, +3 min.
	for _, tc := range []struct {
		since time.Time
		want  int
	}{
		{t0, 4},
		{t0.Add(time.Second), 3},
		{t0.Add(3 * time.Minute), 1},
		{t0.Add(4 * time.Minute), 0},
	} {
		if n, err := s.CountAlertsOpenedSince("down", a.ID, tc.since); err != nil || n != tc.want {
			t.Errorf("CountAlertsOpenedSince(%v) = %d, %v; want %d", tc.since.Sub(t0), n, err, tc.want)
		}
	}
	// The history is bounded: opens older than the window are dropped at
	// the next reopen, and the alert's own row still counts once.
	if err := s.CloseAlert(id, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	late := at.Add(9 * time.Minute)
	if _, ok, err := s.ReopenAlert("down", a.ID, 0, late, 10*time.Minute, "x"); !ok || err != nil {
		t.Fatalf("late reopen: %v, %v", ok, err)
	}
	var kept int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM alert_opens WHERE alert_id = ?`, id).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 3 { // +2 min and +3 min (not older than late less 10 min) and late itself
		t.Fatalf("alert_opens rows kept: %d, want 3", kept)
	}
	if n, err := s.CountAlertsOpenedSince("down", a.ID, late); err != nil || n != 1 {
		t.Fatalf("CountAlertsOpenedSince(late) = %d, %v; want 1", n, err)
	}
	// A prune of closed alerts takes the history with it.
	if err := s.CloseAlert(id, late.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneAlertsClosedBefore(late.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM alert_opens`).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("alert_opens rows after the prune: %d, %v", kept, err)
	}
}

// TestAlertWritesTiedToEpisode: the notifier's writes (SetAlertNotified,
// SetAlertTelegramState) apply only to the episode of the alert they read:
// after a reopen, even within the same second (opened_at unchanged), the
// old episode's write changes nothing and reports ErrNotFound; the new
// episode's write applies.
func TestAlertWritesTiedToEpisode(t *testing.T) {
	s := openTemp(t)
	a := mustServer(t, s, "a")
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	id, err := s.OpenAlert(Alert{Kind: "down", ServerID: a.ID, OpenedAt: t0, Message: "lama"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.GetOpenAlert("down", a.ID)
	if err != nil || old.Episode != 0 {
		t.Fatalf("first episode = %+v, %v; want 0", old, err)
	}
	for round := range 3 {
		if err := s.CloseAlert(id, t0); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.ReopenAlert("down", a.ID, 0, t0, 10*time.Minute, "baru"); !ok || err != nil {
			t.Fatalf("round %d: reopen: %v, %v", round, ok, err)
		}
		cur, err := s.GetOpenAlert("down", a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !cur.OpenedAt.Equal(old.OpenedAt) || cur.Episode <= old.Episode {
			t.Fatalf("round %d: episode %d after %d (opened %v, %v)", round, cur.Episode, old.Episode, cur.OpenedAt, old.OpenedAt)
		}
		if err := s.SetAlertNotified(id, old.Episode, t0, TelegramSent, ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("round %d: SetAlertNotified of the old episode: %v, want ErrNotFound", round, err)
		}
		if err := s.SetAlertTelegramState(id, old.Episode, TelegramRecovered, ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("round %d: SetAlertTelegramState of the old episode: %v, want ErrNotFound", round, err)
		}
		if g, _ := s.GetOpenAlert("down", a.ID); g.TelegramState != TelegramPending || g.NotifyCount != 0 || g.LastNotifiedAt != nil {
			t.Fatalf("round %d: the old episode's writes changed the row: %+v", round, g)
		}
		if err := s.SetAlertNotified(id, cur.Episode, t0, TelegramSent, ""); err != nil {
			t.Fatalf("round %d: SetAlertNotified of the episode: %v", round, err)
		}
		if g, _ := s.GetOpenAlert("down", a.ID); g.TelegramState != TelegramSent || g.NotifyCount != 1 {
			t.Fatalf("round %d: after the episode's write: %+v", round, g)
		}
		old = cur
	}
}
