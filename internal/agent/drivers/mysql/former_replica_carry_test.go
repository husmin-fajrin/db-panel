package mysql_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

// The candidate named when root removed a claimed lock (P392d) survives a
// later record without one, whose source and time are new.
func TestFormerReplicaKeepsClaimedCandidate(t *testing.T) {
	p, dir := frPins(t, "unassigned", "")
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	last := ""
	for _, fr := range []mysql.FormerReplica{
		{At: at, CandidateUUID: frCandUID},
		{Source: "10.0.0.2:3306", At: at.Add(time.Hour)},
		{At: at.Add(2 * time.Hour)},
	} {
		if err := p.WriteFormerReplica(fr); err != nil {
			t.Fatal(err)
		}
		if fr.Source != "" {
			last = fr.Source // a record without a source keeps the one on file
		}
		got, ok, err := p.ReadFormerReplica()
		if err != nil || !ok || got.CandidateUUID != frCandUID || got.Source != last || !got.At.Equal(fr.At) {
			t.Errorf("after %+v: record %+v, %v, %v; want it with uuid %s", fr, got, ok, err, frCandUID)
		}
	}
	// A claimed lock of another candidate names that one.
	const other = "6f1e4b1a-0000-11ee-8000-000000000009"
	if err := p.WriteFormerReplica(mysql.FormerReplica{At: at, CandidateUUID: other}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := p.ReadFormerReplica(); got.CandidateUUID != other {
		t.Errorf("record = %+v, want uuid %s", got, other)
	}
	// An old record that cannot be read is not replaced.
	path := filepath.Join(dir, mysql.FormerReplicaFile)
	if err := os.WriteFile(path, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteFormerReplica(mysql.FormerReplica{At: at}); err == nil {
		t.Error("an unreadable record was replaced")
	}
	if data, _ := os.ReadFile(path); string(data) != "{rusak" {
		t.Errorf("record = %q, want it untouched", data)
	}
}

// The panel's own replacements of the source pin (repoint, quarantine) keep
// the one replaced on record, and go on beside a record that is unreadable.
func TestReplacedSourceGoesOnRecord(t *testing.T) {
	const a, b, c = "10.0.0.2:3306", "10.0.0.3:3306", "10.0.0.4:3306"
	p, dir := frPins(t, "replica", a)
	if err := p.SetSource("10.0.0.3", 3306); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQuarantined(c); err != nil {
		t.Fatal(err)
	}
	fr, ok, err := p.ReadFormerReplica()
	if err != nil || !ok || strings.Join(fr.Older, " ") != a+" "+b {
		t.Errorf("record = %+v, %v, %v; want older %s and %s", fr, ok, err, a, b)
	}
	// 30 more: bounded, and the ones dropped are not taken for none.
	for i := range 30 {
		if err := p.SetSource("10.0.1.1", 4000+i); err != nil {
			t.Fatal(err)
		}
	}
	if fr, _, err := p.ReadFormerReplica(); err != nil || len(fr.Older) != 20 || !fr.SourceUnknown {
		t.Errorf("after 30 more: %d older, unknown %v, %v", len(fr.Older), fr.SourceUnknown, err)
	}
	path := filepath.Join(dir, mysql.FormerReplicaFile)
	if err := os.WriteFile(path, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQuarantined(a); err != nil {
		t.Errorf("quarantine beside an unreadable record: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "{rusak" {
		t.Errorf("record = %q, want it untouched", data)
	}
}

// TestPanelKeepsClaimedCandidateReal: releaseRole and resetReplica keep the
// claimed candidate's uuid, and refuse with P419 on a record they cannot
// read.
func TestPanelKeepsClaimedCandidateReal(t *testing.T) {
	r := newRealLd(t, "replica", "10.0.0.2:3306", testmysql.Options{})
	p := r.d.Pins()
	if err := p.WriteFormerReplica(mysql.FormerReplica{At: time.Now(), CandidateUUID: frCandUID}); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.db, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='10.0.0.2', SOURCE_PORT=3306, SOURCE_USER='x'")
	// A record that cannot be read: refused, nothing reset.
	path := filepath.Join(r.dir, mysql.FormerReplicaFile)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resp := r.dispatch("mysql.resetReplica", nil); resp.OK || !strings.HasPrefix(resp.Error.Message, "catatan bekas replika tidak bisa ditulis") {
		t.Errorf("resetReplica beside an unreadable record = %+v, want P419", resp)
	}
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"mysql.resetReplica", "mysql.releaseRole"} {
		if resp := r.dispatch(cmd, nil); !resp.OK {
			t.Fatalf("%s = %+v", cmd, resp.Error)
		}
		if fr, ok, err := p.ReadFormerReplica(); err != nil || !ok || fr.CandidateUUID != frCandUID {
			t.Errorf("record after %s = %+v, %v, %v; want uuid %s", cmd, fr, ok, err, frCandUID)
		}
	}
	if ev := mysql.ReadEvidence(t.Context(), r.db, p); ev.CandidateUUID != frCandUID || ev.Source != "10.0.0.2:3306" {
		t.Errorf("evidence = %+v", ev)
	}
}

// frClaimedThenFollowed is an old master whose lock candidate C had claimed,
// then rebuilt as a replica of C, pointed at the next master D and detached:
// the record still names C, and D is the server it followed last. With
// keepPin false the source pin is gone (root's set-role unassigned), so only
// the record knows D.
func frClaimedThenFollowed(t *testing.T, keepPin bool) *mysql.Pins {
	t.Helper()
	const c, d = "10.0.0.3", "10.0.0.4"
	p, _ := frPins(t, "unassigned", "")
	steps := []func() error{
		func() error {
			return p.WriteFormerReplica(mysql.FormerReplica{At: frWhen, CandidateUUID: frCandUID})
		},
		func() error { return p.SetRole("replica") },
		func() error { return p.SetSource(c, 3306) },
		func() error { return p.SetSource(d, 3306) },
		// What mysql.releaseRole does.
		func() error { return p.WriteFormerReplica(mysql.FormerReplica{Source: d + ":3306", At: frWhen}) },
		p.Release,
	}
	if !keepPin {
		steps = append(steps, func() error { return p.SetRole("unassigned") })
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return p
}

// A claimed candidate that outlived a rebuild does not hide the master this
// server followed last: the refusal names both.
func TestClaimedEvidenceNamesLastSource(t *testing.T) {
	for _, keepPin := range []bool{true, false} {
		ev := mysql.ReadFileEvidence(frClaimedThenFollowed(t, keepPin))
		if ev.Kind != mysql.EvidenceClaimedLock || ev.CandidateUUID != frCandUID || ev.Source != "10.0.0.4:3306" {
			t.Errorf("pin kept %v: evidence = %+v, want the claimed candidate and source 10.0.0.4:3306", keepPin, ev)
		}
		text, kind := mysql.OpenNeedsRoot(ev)
		if kind != "claimed" || !strings.Contains(text, frCandUID) || !strings.Contains(text, "10.0.0.4:3306") {
			t.Errorf("pin kept %v: kind %q, refusal does not name both servers: %q", keepPin, kind, text)
		}
	}
	// The pin is newer than the record's source.
	p := frClaimedThenFollowed(t, true)
	if err := p.SetSource("10.0.0.5", 3306); err != nil {
		t.Fatal(err)
	}
	if ev := mysql.ReadFileEvidence(p); ev.Source != "10.0.0.5:3306" {
		t.Errorf("source = %q, want the pin's", ev.Source)
	}
}
