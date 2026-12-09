package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task D13a: the "opened" mark on a promote record and the resume proof.

const (
	superOffStmt = "SET PERSIST super_read_only = OFF"
	p178Format   = "catatan promote dari %s sudah kedaluwarsa (%s); promote ditolak, dan catatan itu tetap disimpan. " +
		"Bila tidak ada aplikasi yang menulis ke server ini, kunci kembali replika ini (mysql.setReadOnly on) lalu ulangi promote"
	noRecordFormat = "server ini bisa ditulis (read_only=OFF) tanpa catatan promote dari %s yang sedang berjalan; promote ditolak. " +
		"Bila tidak ada aplikasi yang menulis ke server ini, kunci kembali replika ini (mysql.setReadOnly on) lalu ulangi promote"
)

// recordOpened reports whether the promote record in dir carries the mark.
func recordOpened(t *testing.T, dir string) bool {
	t.Helper()
	return strings.Contains(pinFile(t, dir, mysql.PromotingFile), `"opened":true`)
}

// TestMarkOpenedOnEachOwnOpening: the mark is on the record by the time
// the second write-opening statement is sent, whichever way this agent
// saw read_only OFF as the outcome of the first: answered OK, answered
// with an error packet but read OFF, or an unknown outcome settled as
// applied.
func TestMarkOpenedOnEachOwnOpening(t *testing.T) {
	for _, way := range []string{"answered OK", "error packet, read OFF", "unknown, settled applied"} {
		t.Run(way, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			shortSettle(t)
			var markedAtSecond, sawSecond bool
			t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
				switch q {
				case setReadOnlyOff:
					switch way {
					case "error packet, read OFF":
						if _, err := c.ExecContext(ctx, "SET GLOBAL read_only = OFF"); err != nil {
							return err
						}
						_, err := c.ExecContext(ctx, "SET PERSIST read_only = 'tidak'")
						return err
					case "unknown, settled applied":
						if _, err := c.ExecContext(ctx, q); err != nil {
							return err
						}
						return errors.New("sambungan putus (test)")
					}
				case superOffStmt:
					sawSecond, markedAtSecond = true, recordOpened(t, r.dir)
				}
				_, err := c.ExecContext(ctx, q)
				return err
			}))
			res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
			if way == "error packet, read OFF" {
				// The stand-in persisted nothing (see TestOpenWritesErrorPacketButWritableContinues).
				if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" || res.Mode != proto.PromotePlanned {
					t.Errorf("role pin %q, result %+v; want promoted", got, res)
				}
			} else {
				r.wantPromoted(res, proto.PromotePlanned)
			}
			if !sawSecond {
				t.Fatal("the second write-opening statement was never sent")
			}
			if !markedAtSecond {
				t.Error("the record did not carry the opened mark when the second statement was sent")
			}
		})
	}
}

// TestResumeProofMatrix: what the promote record proves for the old
// master key.
func TestResumeProofMatrix(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rec := func(old string, opened bool) mysql.Promoting {
		return mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: old, At: at, Opened: opened}
	}
	const other = "10.9.9.9:3306"
	cases := []struct {
		name    string
		write   func(r *holdRig)
		now     time.Time
		hasMark bool
		proved  bool
		cause   string
		err     bool
	}{
		{name: "none", write: func(*holdRig) {}, now: at, cause: "tidak ada catatan promote"},
		{name: "another old master", write: func(r *holdRig) { _ = r.p.WritePromoting(rec(other, true)) }, now: at,
			cause: "tidak ada catatan promote"},
		{name: "marked", write: func(r *holdRig) { _ = r.p.WritePromoting(rec(promotingSource, true)) }, now: at.Add(5 * time.Hour),
			hasMark: true, proved: true},
		{name: "unmarked, young", write: func(r *holdRig) { _ = r.p.WritePromoting(rec(promotingSource, false)) }, now: at.Add(59 * time.Minute),
			hasMark: true, proved: true},
		{name: "unmarked, over an hour", write: func(r *holdRig) { _ = r.p.WritePromoting(rec(promotingSource, false)) }, now: at.Add(61 * time.Minute),
			hasMark: true, cause: "catatan promote tertanggal 2026-12-01T10:00:00Z tidak bertanda terbuka dan lebih dari satu jam"},
		{name: "unreadable", write: func(r *holdRig) {
			_ = os.WriteFile(filepath.Join(r.dir, mysql.PromotingFile), []byte("{broken"), 0o600)
		}, now: at, err: true},
	}
	for _, c := range cases {
		r := newHoldRig(t, "replica")
		r.start()
		c.write(r)
		r.d.Now = func() time.Time { return c.now }
		got, err := r.d.ResumeProof(promotingSource)
		if (err != nil) != c.err {
			t.Errorf("%s: error %v, want error %v", c.name, err, c.err)
			continue
		}
		if got.HasMark != c.hasMark || got.Proved != c.proved || got.Cause != c.cause {
			t.Errorf("%s: HasMark %v Proved %v Cause %q; want %v %v %q", c.name, got.HasMark, got.Proved, got.Cause, c.hasMark, c.proved, c.cause)
		}
		if c.hasMark && (got.Marker.OldSource != promotingSource || !got.Marker.At.Equal(at)) {
			t.Errorf("%s: Marker %+v is not the record on file", c.name, got.Marker)
		}
	}
}

// TestResumeMarkedAtAnyAge: a marked record proves at two hours, at three
// days and with the clock set back; an unmarked one does not past an
// hour. A resume of a three-day-old marked record then completes.
func TestResumeMarkedAtAnyAge(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for name, now := range map[string]time.Time{"two hours": at.Add(2 * time.Hour), "three days": at.Add(72 * time.Hour),
		"clock set back": at.Add(-2 * time.Hour)} {
		r := newHoldRig(t, "replica")
		r.start()
		if err := r.p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at, Opened: true}); err != nil {
			t.Fatal(err)
		}
		r.d.Now = func() time.Time { return now }
		if got, err := r.d.ResumeProof(promotingSource); err != nil || !got.Proved {
			t.Errorf("marked, %s: %+v, %v; want proved", name, got, err)
		}
		if err := r.p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		if got, _ := r.d.ResumeProof(promotingSource); got.Proved {
			t.Errorf("unmarked, %s: proved", name)
		}
	}

	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: at, Opened: true}); err != nil {
		t.Fatal(err)
	}
	r.d.Now = func() time.Time { return at.Add(72 * time.Hour) }
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.d.Now = nil
	if !res.Resumed || res.Mode != proto.PromoteEmergency {
		t.Errorf("result = %+v; want resumed as emergency", res)
	}
	// (wantPromoted is not used: the promotion record carries the stand-in clock.)
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("promote record left: %s", got)
	}
}

// applierOn counts the appliers in state ON.
func applierOn(t *testing.T, db *sql.DB) int {
	return count(t, db, "SELECT COUNT(*) FROM performance_schema.replication_applier_status WHERE SERVICE_STATE = 'ON'")
}

// isMarkWrite reports whether v, as the promote record writer gets it,
// carries the opened mark.
func isMarkWrite(t *testing.T, v any) bool {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), `"opened":true`)
}

// TestResumeProvedWritesMarkBeforeClosing: a resume of a record that
// proves, but has no mark yet, writes the mark before the closing steps
// (replication, found running again, is still running when it is
// written), and the promotion then completes.
func TestResumeProvedWritesMarkBeforeClosing(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if applierOn(t, r.rdb) != 1 {
		t.Fatal("replication is not running")
	}
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	wrote, runningThen := false, false
	t.Cleanup(mysql.SetWritePromotingFile(func(path string, v any) error {
		if isMarkWrite(t, v) && !wrote {
			wrote, runningThen = true, applierOn(t, r.rdb) == 1
		}
		return mysql.WriteJSON(path, v)
	}))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !wrote || !runningThen {
		t.Errorf("mark written %v, replication still running at the write %v; want both", wrote, runningThen)
	}
	r.wantPromoted(res, proto.PromotePlanned)
}

// TestResumeMarkWriteFailsEntersNothing: when the mark cannot be
// written, the closing steps are not entered: the job fails, replication
// is still running, the record and the flags are as they were.
func TestResumeMarkWriteFailsEntersNothing(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	at := time.Now().UTC().Truncate(time.Second)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	before := pinFile(t, r.dir, mysql.PromotingFile)
	t.Cleanup(mysql.SetWritePromotingFile(func(path string, v any) error {
		if isMarkWrite(t, v) {
			return errors.New("disk penuh (test)")
		}
		return mysql.WriteJSON(path, v)
	}))
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK || !strings.Contains(d.Error, "disk penuh (test)") {
		t.Fatalf("resume with a failing mark write = ok %v, %q", d.OK, d.Error)
	}
	if applierOn(t, r.rdb) != 1 {
		t.Error("replication was stopped although the mark could not be written")
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != before {
		t.Errorf("record changed: %q -> %q", before, got)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role pin = %q, want replica", got)
	}
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Errorf("flags changed: super_read_only=%v read_only=%v", sro, ro)
	}
}

// TestResumeUnprovedRefusedAsBeforeAndKept: a writable replica whose
// record does not prove (no record, a record of another old master,
// unmarked over an hour old) is refused with the texts of before, P178
// and the one without a record, word for word, and the record is the same
// byte for byte.
func TestResumeUnprovedRefusedAsBeforeAndKept(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	at := time.Now().UTC().Truncate(time.Second)
	check := func(what, want string) {
		t.Helper()
		before := pinFile(t, r.dir, mysql.PromotingFile)
		d := r.run(r.params(proto.PromotePlanned))
		if d.OK || d.Error != want {
			t.Errorf("%s: ok %v, %q\nwant %q", what, d.OK, d.Error, want)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != before {
			t.Errorf("%s: record %q -> %q; want it kept", what, before, got)
		}
		if got := pinFile(t, r.dir, mysql.RoleFile); got != "replica" {
			t.Errorf("%s: role pin %q", what, got)
		}
	}
	check("no record", fmt.Sprintf(noRecordFormat, r.source))
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: "10.9.9.9:3306", At: at}); err != nil {
		t.Fatal(err)
	}
	check("another old master", fmt.Sprintf(noRecordFormat, r.source))
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source, At: at}); err != nil {
		t.Fatal(err)
	}
	r.d.Now = func() time.Time { return at.Add(61 * time.Minute) }
	check("unmarked, over an hour", fmt.Sprintf(p178Format, r.source, at.Format(time.RFC3339)))
	r.d.Now = nil
}

// TestCheckResumeUnreadableMarkerP184: a resume on a writable replica
// whose promote record cannot be read is refused with P184 (what is
// refused: "promote"), the file untouched.
func TestCheckResumeUnreadableMarkerP184(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA", "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if err := os.WriteFile(filepath.Join(r.dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, rerr := r.d.Pins().ReadPromoting()
	if rerr == nil {
		t.Fatal("broken record read without an error")
	}
	d := r.run(r.params(proto.PromotePlanned))
	if want := p184(rerr, "promote", r.dir); d.OK || d.Error != want {
		t.Errorf("resume with an unreadable record: ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "{broken" {
		t.Errorf("record rewritten: %q", got)
	}
}

// TestHeldAfterChannelGoneMeasured (R160): a candidate whose promote
// opened it (the mark is set) and whose finishPromote already ran STOP
// REPLICA and RESET REPLICA ALL and then failed (stood for by the crash
// after the opening, then the two statements by hand), pin still replica,
// promote record on file. A hold is then written by a way an operator can
// reach: mysql.setReadOnly on ("Kunci kembali", relockHold) or
// mysql.holdCandidate; the flags are ON/ON, the hold record is on file and
// the mark is gone. mysql.promote from the same old master is sent again,
// with the old master readable and locked as the first run left it, and
// with the old master down. A control case locks the candidate by hand
// (no hold record, the mark kept).
//
// MEASURED, and kept as it is today: no case finishes. Each is refused with
// textNoChannel (openWrites needs the channel finishPromote removed), the
// record stays, the pin stays replica, both flags stay ON and no channel
// exists, so the promote cannot be finished by running it again. The
// control is refused the same way: the cause is the missing channel, not
// the removed mark. The controller is ruling on this (R160); this test
// asserts what happens today and changes with that ruling.
func TestHeldAfterChannelGoneMeasured(t *testing.T) {
	for _, via := range []string{"setReadOnly on", "holdCandidate", "control: locked by hand"} {
		for _, oldMaster := range []string{"readable and locked", "down"} {
			t.Run(via+", old master "+oldMaster, func(t *testing.T) {
				r := newPromoteRig(t)
				t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
				execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
				stop := crashAt(t, "after-open")
				if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at after-open") {
					t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
				}
				stop()
				if !recordOpened(t, r.dir) {
					t.Fatal("the opened candidate's record has no mark")
				}
				// finishPromote's first statements ran, then it failed.
				execAll(t, r.rdb, "STOP REPLICA", "RESET REPLICA ALL")
				switch via {
				case "setReadOnly on":
					if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
						t.Fatalf("setReadOnly on = %+v", resp.Error)
					}
				case "control: locked by hand":
					execAll(t, r.rdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
				default:
					if resp := r.holdResp(); !resp.OK {
						t.Fatalf("holdCandidate = %+v", resp.Error)
					}
				}
				if sro, ro := readOnly(t, r.rdb); !sro || !ro {
					t.Fatalf("after the hold: super_read_only=%v read_only=%v; want both ON", sro, ro)
				}
				h, ok := r.holdRecord()
				if control := via == "control: locked by hand"; control == ok || recordOpened(t, r.dir) == !control {
					t.Fatalf("hold record %+v, %v, mark %v; want a hold and no mark (control: no hold, the mark kept)", h, ok, recordOpened(t, r.dir))
				}
				before := pinFile(t, r.dir, mysql.PromotingFile)
				mode := proto.PromotePlanned
				if oldMaster == "down" {
					r.masterDown()
					mode = proto.PromoteEmergency
				}
				d := r.run(r.params(mode))
				if d.OK || d.Error != "replikasi tidak dikonfigurasi di server ini; tidak ada yang bisa dipromosikan" {
					t.Errorf("promote again: ok %v, %q; want the no-channel refusal (measured today)", d.OK, d.Error)
				}
				sro, ro := readOnly(t, r.rdb)
				if !sro || !ro || pinFile(t, r.dir, mysql.RoleFile) != "replica" || pinFile(t, r.dir, mysql.PromotingFile) != before ||
					count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration") != 0 {
					t.Errorf("state left: super_read_only=%v read_only=%v role=%q promote record %q (before %q)", sro, ro,
						pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.PromotingFile), before)
				}
			})
		}
	}
}
