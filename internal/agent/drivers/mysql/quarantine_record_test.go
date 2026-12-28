package mysql_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// wantRecords checks what p reports of its quarantine records.
func wantRecords(t *testing.T, p *mysql.Pins, when, state, known, released string) {
	t.Helper()
	s, k, r, _ := p.QuarantineRecords()
	if s != state || k != known || r != released {
		t.Errorf("%s: records = %q, %q, %q; want %q, %q, %q", when, s, k, r, state, known, released)
	}
}

// TestRootReleaseRecordedByEverySetRole: every role root sets other than
// quarantined is recorded as a release, bound to the promotion the agent
// knew, or to "unknown"; the knowledge of the promotion stays, and
// set-role quarantined takes the release back.
func TestRootReleaseRecordedByEverySetRole(t *testing.T) {
	for _, role := range []string{"master", "replica", "unassigned"} {
		t.Run(role, func(t *testing.T) {
			p, err := mysql.LoadPins(pinDir(t, "quarantined", "10.0.0.2:3306"))
			if err != nil {
				t.Fatal(err)
			}
			wantRecords(t, p, "fresh", proto.QuarantineRecordsOK, "", "")
			if err := p.SetRole(role); err != nil {
				t.Fatal(err)
			}
			wantRecords(t, p, "released with no promotion known", proto.QuarantineRecordsOK, "", "unknown")
			if err := p.RecordQuarantine("7-1000"); err != nil {
				t.Fatal(err)
			}
			wantRecords(t, p, "quarantine taken", proto.QuarantineRecordsOK, "7-1000", "")
			if err := p.SetRole(role); err != nil {
				t.Fatal(err)
			}
			wantRecords(t, p, "released", proto.QuarantineRecordsOK, "7-1000", "7-1000")
			if err := p.SetRole("quarantined"); err != nil {
				t.Fatal(err)
			}
			wantRecords(t, p, "set-role quarantined", proto.QuarantineRecordsOK, "7-1000", "")
		})
	}
}

// TestQuarantineRecordsUnreadableIsNotAbsent: a record that cannot be
// trusted or understood is "unreadable", never "no record".
func TestQuarantineRecordsUnreadableIsNotAbsent(t *testing.T) {
	for _, name := range []string{mysql.QuarantinePromotionFile, mysql.RootReleaseFile} {
		for what, content := range map[string]struct {
			text string
			mode os.FileMode
		}{"writable by all": {"7-1000\n", 0o666}, "garbage": {"a b\n", 0o644}, "empty": {"", 0o644}} {
			t.Run(name+" "+what, func(t *testing.T) {
				dir := pinDir(t, "master", "")
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(content.text), content.mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, content.mode); err != nil {
					t.Fatal(err)
				}
				p, err := mysql.LoadPins(dir)
				if err != nil {
					t.Fatal(err)
				}
				wantRecords(t, p, what, proto.QuarantineRecordsUnreadable, "", "")
			})
		}
	}
}

// TestQuarantineCommandRecordsAndRefusesAutomatic: mysql.quarantine records
// the promotion it was sent for and says so; the one the panel sends by
// itself is refused while a release stands on record, while the agent knows
// that promotion, or on a server not pinned master, and changes nothing; on
// a server with neither record it is taken. The panel's button (not
// automatic) is taken also over a release.
func TestQuarantineCommandRecordsAndRefusesAutomatic(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	auto := quarantineParams
	auto.PromotionID, auto.Automatic = "7-1000", true

	// Root opened it (release on record, no promotion known).
	if err := r.d.Pins().SetRole("master"); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, "automatic over a release", r.quarantine(auto), "karantina otomatis ditolak", "root membuka")
	wantMaster(t, r.dir, "automatic over a release")

	// The agent knows the promotion.
	if err := r.d.Pins().RecordQuarantine("7-1000"); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, "automatic for a known promotion", r.quarantine(auto), "karantina otomatis ditolak", "masih mengenal")
	wantMaster(t, r.dir, "automatic for a known promotion")
	if sro, ro := readOnly(t, r.db); sro || ro {
		t.Fatalf("a refused quarantine left flags %v %v", sro, ro)
	}

	// Another promotion's knowledge only: taken, and recorded.
	auto.PromotionID = "8-2000"
	res := decode[proto.QuarantineResult](t, r.quarantine(auto))
	if !res.Applied || !res.Recorded {
		t.Fatalf("automatic quarantine = %+v, want applied and recorded", res)
	}
	wantQuarantined(t, r.db, r.dir, guardCandidateKey)
	wantRecords(t, r.d.Pins(), "after the quarantine", proto.QuarantineRecordsOK, "8-2000", "")

	again := auto
	again.PromotionID = "9-3000"
	wantRefused(t, "automatic on a quarantined server", r.quarantine(again), "karantina otomatis ditolak", "bukan master")

	// A release from before the promotion does not count; one from since it
	// does, and so does one naming it.
	for _, c := range []struct {
		name, release string
		age           time.Duration
		taken         bool
	}{
		{"before the promotion", "unknown", time.Hour, true},
		{"since the promotion", "unknown", time.Second, false},
		{"naming the promotion", "20-1", time.Hour, false},
	} {
		if err := r.d.Pins().SetRole("master"); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(r.dir, mysql.QuarantinePromotionFile)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		writeRelease(t, r.dir, c.release, time.Now().Add(-c.age))
		p := quarantineParams
		p.PromotionID, p.Automatic, p.PromotedAgoSec = "20-1", true, 600
		resp := r.quarantine(p)
		if c.taken != resp.OK {
			t.Fatalf("release %s: %+v, want taken %v", c.name, resp, c.taken)
		}
	}
	if err := r.d.Pins().RecordQuarantine("8-2000"); err != nil {
		t.Fatal(err)
	}

	// A send of a pending quarantine (HoldReleaseSec) is refused over a
	// release made within that time, which stays on record; an older one
	// does not count.
	if err := r.d.Pins().SetRole("master"); err != nil {
		t.Fatal(err)
	}
	held := quarantineParams
	held.PromotionID, held.HoldReleaseSec = "8-2000", 600
	wantRefused(t, "pending send over a release", r.quarantine(held), "bukan atas tombol operator")
	wantRecords(t, r.d.Pins(), "after the refused send", proto.QuarantineRecordsOK, "8-2000", "8-2000")
	writeRelease(t, r.dir, "8-2000", time.Now().Add(-time.Hour))
	if resp := r.quarantine(held); !resp.OK {
		t.Fatalf("pending send over an older release = %+v", resp)
	}

	// Root releases it; the button quarantines it again and takes the
	// release back.
	if err := r.d.Pins().SetRole("master"); err != nil {
		t.Fatal(err)
	}
	wantRecords(t, r.d.Pins(), "released", proto.QuarantineRecordsOK, "8-2000", "8-2000")
	button := quarantineParams
	button.PromotionID = "8-2000"
	res = decode[proto.QuarantineResult](t, r.quarantine(button))
	if !res.Applied || !res.Recorded {
		t.Fatalf("quarantine from the button = %+v", res)
	}
	wantRecords(t, r.d.Pins(), "after the button", proto.QuarantineRecordsOK, "8-2000", "")
	// Again on the quarantined server: still recorded.
	res = decode[proto.QuarantineResult](t, r.quarantine(button))
	if !res.Already || !res.Recorded {
		t.Fatalf("quarantine again = %+v, want already and recorded", res)
	}

	// MySQL down: the pins and the record.
	if err := r.d.Pins().SetRole("master"); err != nil {
		t.Fatal(err)
	}
	r.inst.Stop(t)
	auto.PromotionID = "9-3000"
	if err := os.Remove(filepath.Join(r.dir, mysql.RootReleaseFile)); err != nil {
		t.Fatal(err)
	}
	res = decode[proto.QuarantineResult](t, r.quarantine(auto))
	if res.Applied || !res.Recorded {
		t.Fatalf("quarantine with MySQL down = %+v, want recorded, not applied", res)
	}
	wantRecords(t, r.d.Pins(), "MySQL down", proto.QuarantineRecordsOK, "9-3000", "")
}

// writeRelease puts a release record of id made at at.
func writeRelease(t *testing.T, dir, id string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, mysql.RootReleaseFile), fmt.Appendf(nil, "%s@%d\n", id, at.Unix()), 0o600); err != nil {
		t.Fatal(err)
	}
}
