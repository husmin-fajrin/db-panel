package monitor

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// gtidSet is a GTID set of n server UUIDs in MySQL's own format.
func gtidSet(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf("%08x-%04x-11ef-8a3b-%012x:1-%d", 0x3e11fa47+i, i%0xffff, 0x0242ac110000+i, 1000000+i*7919)
	}
	return strings.Join(parts, ",\n")
}

// longGTIDSnap is base() on a replica whose GTID set has n UUIDs, in both
// places a replica reports it.
func longGTIDSnap(n int) proto.HealthSnapshot {
	s := base()
	set := gtidSet(n)
	s.GTIDExecuted = set
	s.Replica.ExecutedGTID = set
	s.Replica.RetrievedGTID = "3e11fa47-0000-11ef-8a3b-0242ac110000:1-500"
	return s
}

// TestOversizedReportNotSent: a report over proto.MaxHealthPayload is not
// sent, in whole or in part; its stand-in is, with its size, and the
// report counts as sent (no backlog). The log line names the size.
func TestOversizedReportNotSent(t *testing.T) {
	snap := longGTIDSnap(2000)
	r := newRig(t, snap)
	if got := r.em.got(); len(got) != 0 {
		t.Fatalf("oversized report sent: %d reports", len(got))
	}
	tl := r.em.gotTooLarge()
	if len(tl) != 1 {
		t.Fatalf("got %d stand-ins, want 1", len(tl))
	}
	want, _ := json.Marshal(proto.HealthEvent{Seq: 1, Snapshot: snap})
	if tl[0].Bytes <= proto.MaxHealthPayload || tl[0].Bytes < int64(len(want)) || tl[0].Backlog {
		t.Fatalf("stand-in = %+v, want the report's size (about %d) and no backlog", tl[0], len(want))
	}
	if r.buffered() != 0 {
		t.Fatalf("oversized report kept in the backlog: %d", r.buffered())
	}
	line := r.logs.line("health report too large")
	if line == "" || !strings.Contains(line, fmt.Sprintf("bytes=%d", tl[0].Bytes)) || !strings.Contains(line, "limit=65536") {
		t.Fatalf("log line = %q, want the size and the limit", line)
	}
	if strings.Contains(r.logs.b.String(), "3e11fa47-") {
		t.Fatal("report content in the log")
	}
}

// TestOversizedReportLoggedOncePerMinute: each oversized report sends a
// stand-in, the log line comes at most once a minute.
func TestOversizedReportLoggedOncePerMinute(t *testing.T) {
	r := newRig(t, longGTIDSnap(2000))
	r.toggle()
	r.tick(15 * time.Second)
	r.toggle()
	r.tick(15 * time.Second)
	if n := len(r.em.gotTooLarge()); n != 3 {
		t.Fatalf("got %d stand-ins, want 3", n)
	}
	if n := r.logs.count("health report too large"); n != 1 {
		t.Fatalf("logged %d times within a minute, want 1", n)
	}
	r.toggle()
	r.tick(31 * time.Second) // a minute after the first line
	if n := r.logs.count("health report too large"); n != 2 {
		t.Fatalf("logged %d times after a minute, want 2", n)
	}
	if n := len(r.em.got()); n != 0 {
		t.Fatalf("%d oversized reports sent", n)
	}
}

// TestOversizedReportBacklogStandIn: an oversized report kept while the
// panel was away goes as a stand-in marked backlog, in its turn.
func TestOversizedReportBacklogStandIn(t *testing.T) {
	r := newRig(t, base())
	r.em.setOnline(false, -1)
	r.src.set(func(s *proto.HealthSnapshot) { *s = longGTIDSnap(2000); s.ReadOnly = false })
	r.tick(15 * time.Second)
	r.src.set(func(s *proto.HealthSnapshot) { *s = base(); s.UptimeSec = 1 })
	r.tick(15 * time.Second)
	if r.buffered() != 2 {
		t.Fatalf("backlog = %d, want 2", r.buffered())
	}
	r.em.setOnline(true, -1)
	r.tick(15 * time.Second)
	tl := r.em.gotTooLarge()
	if len(tl) != 1 || !tl[0].Backlog {
		t.Fatalf("stand-ins = %+v, want one marked backlog", tl)
	}
	got := r.em.got()
	if len(got) != 2 || !got[1].Backlog || got[1].Snapshot.UptimeSec != 1 {
		t.Fatalf("reports = %+v, want the first live one and the small backlog one", got)
	}
}

// TestReportAtLimitSentUnchanged: a report of exactly
// proto.MaxHealthPayload bytes is sent whole, GTID sets as read.
func TestReportAtLimitSentUnchanged(t *testing.T) {
	clock := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC) // startRig's
	snap := longGTIDSnap(10)
	enc := func(s proto.HealthSnapshot) int {
		s.ClockUnixMS = clock.UnixMilli()
		b, err := json.Marshal(proto.HealthEvent{Seq: 1, Snapshot: s})
		if err != nil {
			t.Fatal(err)
		}
		return len(b)
	}
	snap.GTIDExecuted += ",\n" + strings.Repeat("9", proto.MaxHealthPayload-enc(snap)-3)
	if n := enc(snap); n != proto.MaxHealthPayload {
		t.Fatalf("test report is %d bytes, want %d", n, proto.MaxHealthPayload)
	}
	r := newRig(t, snap)
	got := r.wantReports(1)
	if b := r.em.gotBytes(); b[0] != proto.MaxHealthPayload {
		t.Fatalf("report sent with %d bytes, want %d", b[0], proto.MaxHealthPayload)
	}
	s := got[0].Snapshot
	if s.GTIDExecuted != snap.GTIDExecuted || s.Replica.ExecutedGTID != snap.Replica.ExecutedGTID ||
		s.Replica.RetrievedGTID != snap.Replica.RetrievedGTID {
		t.Fatal("GTID sets of the sent report changed")
	}
	if n := len(r.em.gotTooLarge()); n != 0 {
		t.Fatalf("%d stand-ins for a report at the limit", n)
	}

	// One byte more and it is not sent.
	r.src.set(func(s *proto.HealthSnapshot) { s.GTIDExecuted += "9"; s.ReadOnly = false })
	r.tick(15 * time.Second)
	if n := len(r.em.got()); n != 1 {
		t.Fatalf("report over the limit sent: %d reports", n)
	}
	if tl := r.em.gotTooLarge(); len(tl) != 1 || tl[0].Bytes <= proto.MaxHealthPayload {
		t.Fatalf("stand-ins = %+v, want one over the limit", tl)
	}
}

// TestOversizedCommandAnswerRefused: monitor.snapshot and
// monitor.configure answer an oversized report with an error, after its
// stand-in; a small one as before.
func TestOversizedCommandAnswerRefused(t *testing.T) {
	r := newRig(t, longGTIDSnap(2000))
	for _, c := range []struct {
		cmd    string
		params any
	}{
		{"monitor.snapshot", nil},
		{"monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 15, SummaryEverySec: 120}},
	} {
		before := len(r.em.gotTooLarge())
		resp := r.dispatch(c.cmd, c.params)
		if resp.OK || resp.Error == nil || resp.Error.Message != errReportTooLarge.Error() || len(resp.Result) != 0 {
			t.Fatalf("%s answered ok=%v error=%+v result=%d bytes, want errReportTooLarge", c.cmd, resp.OK, resp.Error, len(resp.Result))
		}
		if n := len(r.em.gotTooLarge()); n != before+1 {
			t.Fatalf("%s sent %d stand-ins, want 1", c.cmd, n-before)
		}
	}
	r.src.set(func(s *proto.HealthSnapshot) { *s = base() })
	ev := resultEvent(t, r.dispatch("monitor.snapshot", nil))
	if ev.Snapshot.UptimeSec != 1000 {
		t.Fatalf("small answer = %+v", ev)
	}
}
