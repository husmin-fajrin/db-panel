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
	for _, fr := range []mysql.FormerReplica{
		{At: at, CandidateUUID: frCandUID},
		{Source: "10.0.0.2:3306", At: at.Add(time.Hour)},
		{At: at.Add(2 * time.Hour)},
	} {
		if err := p.WriteFormerReplica(fr); err != nil {
			t.Fatal(err)
		}
		got, ok, err := p.ReadFormerReplica()
		if err != nil || !ok || got.CandidateUUID != frCandUID || got.Source != fr.Source || !got.At.Equal(fr.At) {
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
	if ev := mysql.ReadEvidence(t.Context(), r.db, p); ev.CandidateUUID != frCandUID && ev.Kind != mysql.EvidenceSourcePin {
		t.Errorf("evidence = %+v", ev)
	}
}
