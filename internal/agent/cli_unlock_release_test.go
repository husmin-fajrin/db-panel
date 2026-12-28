package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// TestUnlockMasterRecordsRootRelease: every path of unlock-master that opens
// MySQL has the release on record first; a refused one records nothing.
func TestUnlockMasterRecordsRootRelease(t *testing.T) {
	deadline := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	for name, c := range map[string]struct {
		role   string
		lock   mysql.PromoteLock
		opens  bool
		record string
		// leftover: the marker is a "-u" one, so the path opens through the
		// fake session and the record at the opening can be seen.
		leftover, seen bool
	}{
		"no lock file": {role: "master", opens: true, record: "7-1000"},
		"lock-master":  {role: "master", lock: mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: deadline}, opens: true, record: "7-1000"},
		"lock-master, marker first": {role: "master", lock: mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: deadline}, opens: true,
			record: "7-1000", leftover: true, seen: true},
		"candidate lock": {role: "master", lock: mysql.PromoteLock{Candidate: "10.9.9.9:3306", Addr: "10.9.9.9", Deadline: deadline}, opens: true,
			record: "7-1000", seen: true},
		"quarantined": {role: "quarantined"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnlockRig(t, c.role, c.lock)
			if err := r.p.RecordQuarantine("7-1000"); err != nil {
				t.Fatal(err)
			}
			if c.leftover {
				r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
			}
			// What the record says when MySQL is opened.
			var atOpen []string
			r.fs.onOpen = func() {
				_, _, released, _ := r.p.QuarantineRecords()
				atOpen = append(atOpen, released)
			}
			code, out, errOut := r.run("ya\nya\n")
			_, _, released, _ := r.p.QuarantineRecords()
			if released != c.record {
				t.Errorf("release = %q, want %q (code %d, %q, %q)", released, c.record, code, out, errOut)
			}
			if c.seen && (len(atOpen) != 1 || atOpen[0] != c.record) {
				t.Errorf("release on record at the opening = %q, want %q (code %d, %q)", atOpen, c.record, code, errOut)
			}
			if _, err := os.Stat(filepath.Join(r.dir, mysql.RootReleaseFile)); !c.opens && err == nil {
				t.Error("a refused unlock recorded a release")
			}
		})
	}
}
