package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Texts of Task D10, spelled out (P153 and P154 verbatim from the design).
const (
	textHoldPending = "server ini tidak ditahan: pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi"
	textChanged     = "isi kandidat 10.9.9.9:3306 berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. " +
		"Buka pekerjaan promote itu lagi dan periksa angkanya"
)

func textHoldNotReplica(role string) string {
	return fmt.Sprintf("server ini tidak ditahan: server ini dipin sebagai %s, bukan replika", role)
}

// holdResp dispatches mysql.holdCandidate on the rig's candidate.
func (r *promoteRig) holdResp() proto.Response { return r.dispatch("mysql.holdCandidate", nil) }

func (r *promoteRig) holdRecord() (mysql.Hold, bool) {
	r.t.Helper()
	h, ok, err := r.d.Pins().ReadHold()
	if err != nil {
		r.t.Fatal(err)
	}
	return h, ok
}

// replicaStopped reports whether neither replication thread runs.
func replicaStopped(t *testing.T, db *sql.DB) bool {
	t.Helper()
	row := replicaRow(t, db)
	return row == nil || (row["Replica_IO_Running"] == "No" && row["Replica_SQL_Running"] == "No")
}

// wantNothingSent fails when the general log holds a statement that
// changes the candidate (the sign, the stop, the lock statements).
// The attempt to take the sign (GET_LOCK, which answered 0) is a
// statement too: signTried says it was sent.
func wantNothingSent(t *testing.T, db *sql.DB, when string, signTried bool) {
	t.Helper()
	bads := []string{"STOP REPLICA", "SET PERSIST"}
	if !signTried {
		bads = append(bads, "GET_LOCK('dbpanel_promote_open'")
	}
	for _, st := range loggedStatements(t, db) {
		for _, bad := range bads {
			if strings.Contains(st.Text, bad) {
				t.Errorf("%s: statement %q was sent", when, st.Text)
			}
		}
	}
}

// TestHoldCandidateRefusals: the three refusals leave everything as it
// was: no statement sent, no hold record, the flags and replication
// untouched.
func TestHoldCandidateRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *promoteRig) (want string)
	}{
		{"P154 promote running", func(r *promoteRig) string {
			r.reg.NoteRead("mysql.promote")
			t.Cleanup(func() { r.reg.NoteAnswered("mysql.promote", true) })
			return textHoldPending
		}},
		{"P130 open sign held", func(r *promoteRig) string {
			id := holdSign(t, r.rdb, mysql.SignPromoteOpen)
			return fmt.Sprintf(mysql.TextSignOpenHeld, fmt.Sprint(id))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newPromoteRig(t)
			want := c.setup(r)
			enableGeneralLog(t, r.rdb)
			resp := r.holdResp()
			if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams || resp.Error.Message != want {
				t.Fatalf("hold = %+v, want bad_params %q", resp, want)
			}
			wantNothingSent(t, r.rdb, c.name, strings.HasPrefix(c.name, "P130"))
			if _, ok := r.holdRecord(); ok {
				t.Error("a hold record was written")
			}
			if sro, ro := readOnly(t, r.rdb); !sro || !ro {
				t.Errorf("flags = %v/%v, want ON/ON as before", sro, ro)
			}
			if replicaStopped(t, r.rdb) {
				t.Error("replication was stopped")
			}
		})
	}
}

// TestHoldCandidateOnlyOnReplica: a master and an unassigned server get
// P154 with the second cause, and nothing is sent; a quarantined server is
// refused by the role table.
func TestHoldCandidateOnlyOnReplica(t *testing.T) {
	for _, role := range []string{"master", "unassigned", "quarantined"} {
		t.Run(role, func(t *testing.T) {
			inst := testmysql.Start(t, testmysql.Options{})
			db := rootDB(t, inst)
			enableGeneralLog(t, db)
			pins := ""
			if role == "quarantined" {
				pins = "127.0.0.1:3399"
			}
			r := newPinRig(t, inst.Host(), pinDir(t, role, pins))
			resp := r.dispatch("mysql.holdCandidate", nil)
			if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
				t.Fatalf("hold on %s = %+v, want bad_params", role, resp)
			}
			if role == "quarantined" {
				if !strings.Contains(resp.Error.Message, "perintah mysql.holdCandidate ditolak") {
					t.Errorf("quarantined: %q, want the role table's refusal", resp.Error.Message)
				}
			} else if resp.Error.Message != textHoldNotReplica(role) {
				t.Errorf("%s: %q, want %q", role, resp.Error.Message, textHoldNotReplica(role))
			}
			wantNothingSent(t, db, role, false)
			if _, ok, _ := r.d.Pins().ReadHold(); ok {
				t.Error("a hold record was written")
			}
		})
	}
}

// TestHoldCandidateStopsReplicationAlways: STOP REPLICA is sent even when
// both flags are ON already and replication is stopped; on a server with
// no channel it is no error.
func TestHoldCandidateStopsReplicationAlways(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		r := newPromoteRig(t)
		enableGeneralLog(t, r.rdb)
		if replicaStopped(t, r.rdb) {
			t.Fatal("rig replication is not running")
		}
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		if n := exactStatements(t, r.rdb, "STOP REPLICA"); n != 1 {
			t.Errorf("STOP REPLICA sent %d times, want 1", n)
		}
		if !replicaStopped(t, r.rdb) {
			t.Error("replication still runs")
		}
	})
	t.Run("already stopped", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.rdb, "STOP REPLICA")
		enableGeneralLog(t, r.rdb)
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		if n := exactStatements(t, r.rdb, "STOP REPLICA"); n != 1 {
			t.Errorf("STOP REPLICA sent %d times with replication stopped already, want 1", n)
		}
	})
	t.Run("no channel", func(t *testing.T) {
		inst := testmysql.Start(t, testmysql.Options{})
		db := rootDB(t, inst)
		execAll(t, db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		enableGeneralLog(t, db)
		r := newPinRig(t, inst.Host(), pinDir(t, "replica", "127.0.0.1:3399"))
		resp := r.dispatch("mysql.holdCandidate", nil)
		if !resp.OK {
			t.Fatalf("hold without a channel = %+v", resp.Error)
		}
		if n := exactStatements(t, db, "STOP REPLICA"); n != 1 {
			t.Errorf("STOP REPLICA sent %d times, want 1", n)
		}
		if _, ok, err := r.d.Pins().ReadHold(); err != nil || !ok {
			t.Errorf("hold record = %v, %v; want written", ok, err)
		}
	})
}

// TestHoldCandidateLocksWritable: OFF/OFF and ON/OFF both end ON/ON,
// running and stored.
func TestHoldCandidateLocksWritable(t *testing.T) {
	for _, st := range []struct {
		name  string
		setup []string
	}{
		{"OFF/OFF", []string{"SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF"}},
		{"ON/OFF", []string{"SET PERSIST super_read_only = OFF", "SET PERSIST read_only = ON"}},
	} {
		t.Run(st.name, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.rdb, st.setup...)
			var res proto.HoldCandidateResult
			res = decode[proto.HoldCandidateResult](t, r.holdResp())
			if !res.ReadOnly || !res.SuperReadOnly {
				t.Errorf("answer flags = %v/%v, want ON/ON", res.ReadOnly, res.SuperReadOnly)
			}
			if sro, ro := readOnly(t, r.rdb); !sro || !ro {
				t.Errorf("running flags = %v/%v, want ON/ON", sro, ro)
			}
			if p, q := persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"); p != "ON" || q != "ON" {
				t.Errorf("stored flags = %q/%q, want ON/ON", p, q)
			}
		})
	}
}

// TestHoldCandidateStoresBothFlagsEveryTime: both flags are stored ON
// also when they run ON/ON already: with read_only stored OFF, and on a
// retry after the first try failed on its second statement.
func TestHoldCandidateStoresBothFlagsEveryTime(t *testing.T) {
	stored := func(t *testing.T, r *promoteRig) {
		t.Helper()
		if p, q := persisted(t, r.rdb, "read_only"), persisted(t, r.rdb, "super_read_only"); p != "ON" || q != "ON" {
			t.Errorf("stored flags = %q/%q, want ON/ON", p, q)
		}
	}
	t.Run("running ON/ON, read_only stored OFF", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.rdb, "SET PERSIST read_only = OFF", "SET GLOBAL super_read_only = ON")
		if sro, ro := readOnly(t, r.rdb); !sro || !ro || persisted(t, r.rdb, "read_only") != "OFF" {
			t.Fatalf("setup: running %v/%v, stored read_only %q", sro, ro, persisted(t, r.rdb, "read_only"))
		}
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		stored(t, r)
	})
	t.Run("retry after a failed second statement", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
		restore := mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer { return failOn{e, "SET PERSIST read_only = ON"} })
		if resp := r.holdResp(); resp.OK {
			t.Fatal("first hold did not fail")
		}
		restore()
		if sro, ro := readOnly(t, r.rdb); !sro || !ro || persisted(t, r.rdb, "read_only") != "OFF" {
			t.Fatalf("after the failed try: running %v/%v, stored read_only %q", sro, ro, persisted(t, r.rdb, "read_only"))
		}
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("retry = %+v", resp.Error)
		}
		stored(t, r)
	})
}

// TestHoldCandidateWritesHoldThenReleasesSign: replication is stopped and
// both flags are ON before the hold record is written, and the sign is
// still held while it is written and free once the command returned.
func TestHoldCandidateWritesHoldThenReleasesSign(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	var at struct {
		wrote, signHeld, stopped, locked bool
	}
	t.Cleanup(mysql.SetHoldWrite(func(path string, v any, write func(string, any) error) error {
		at.wrote = true
		at.signHeld = signHolderOf(t, r.rdb, mysql.SignPromoteOpen) != 0
		at.stopped = replicaStopped(t, r.rdb)
		sro, ro := readOnly(t, r.rdb)
		at.locked = sro && ro
		return write(path, v)
	}))
	if resp := r.holdResp(); !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
	if !at.wrote || !at.signHeld || !at.stopped || !at.locked {
		t.Errorf("at the hold write: %+v; want written with the sign held, replication stopped and both flags ON", at)
	}
	if h := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); h != 0 {
		t.Errorf("sign still held by %d after the command", h)
	}
	h, ok := r.holdRecord()
	if !ok || h.Cause != mysql.HoldCauseCommand || h.OldSource != r.source {
		t.Errorf("hold record = %+v, %v; want cause command, old source %s (the pinned source)", h, ok, r.source)
	}
}

// TestHoldCandidateOldSourceFromPromoteRecord: with a promote record on
// file the hold's old source is the record's.
func TestHoldCandidateOldSourceFromPromoteRecord(t *testing.T) {
	r := newPromoteRig(t)
	const old = "10.1.2.3:3306"
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: old, At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if resp := r.holdResp(); !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
	if h, ok := r.holdRecord(); !ok || h.OldSource != old || h.Cause != mysql.HoldCauseCommand {
		t.Errorf("hold record = %+v, %v; want old source %s", h, ok, old)
	}
}

// TestHoldCandidateTwiceChangesNothing: a second call on a held server
// writes nothing (the record keeps its time, cause and old source, also
// when another cause wrote it) and answers the state now.
func TestHoldCandidateTwiceChangesNothing(t *testing.T) {
	r := newPromoteRig(t)
	first := decode[proto.HoldCandidateResult](t, r.holdResp())
	before := pinFile(t, r.dir, mysql.HoldFile)
	r.d.Now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	var writes atomic.Int32
	t.Cleanup(mysql.SetHoldWrite(func(path string, v any, write func(string, any) error) error {
		writes.Add(1)
		return write(path, v)
	}))
	// A transaction on the master does not reach the stopped replica.
	execAll(t, r.mdb, "INSERT INTO toko.t VALUES (1)")
	second := decode[proto.HoldCandidateResult](t, r.holdResp())
	if after := pinFile(t, r.dir, mysql.HoldFile); after != before {
		t.Errorf("hold record changed:\n%s\n->\n%s", before, after)
	}
	if writes.Load() != 0 {
		t.Errorf("hold record written %d times by the second call", writes.Load())
	}
	if second != first {
		t.Errorf("second answer %+v, want %+v", second, first)
	}
	// Another cause's record is left as it is.
	other := mysql.Hold{OldSource: "10.9.8.7:3306", At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Cause: mysql.HoldCauseRestore}
	if err := r.d.Pins().ClearHold(); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(other); err != nil {
		t.Fatal(err)
	}
	third := decode[proto.HoldCandidateResult](t, r.holdResp())
	if h, ok := r.holdRecord(); !ok || h != other {
		t.Errorf("hold record = %+v, %v; want %+v untouched", h, ok, other)
	}
	if third.HeldSince != other.At.Unix() {
		t.Errorf("held_since = %d, want the record's %d", third.HeldSince, other.At.Unix())
	}
}

// TestHoldCandidateAnswerReadAfterStop: the answer's GTID set is read on
// the sign's session after STOP REPLICA and the lock statements, and it
// is the set the server ends with.
func TestHoldCandidateAnswerReadAfterStop(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	for i := 0; i < 20; i++ {
		execAll(t, r.mdb, fmt.Sprintf("INSERT INTO toko.t VALUES (%d)", 100+i))
	}
	enableGeneralLog(t, r.rdb)
	res := decode[proto.HoldCandidateResult](t, r.holdResp())
	sts := loggedStatements(t, r.rdb)
	get := indexOfStatement(sts, func(s string) bool { return strings.Contains(s, "GET_LOCK('dbpanel_promote_open'") })
	if get < 0 {
		t.Fatal("the sign was not taken")
	}
	thread := sts[get].Thread
	idx := func(match func(string) bool) int {
		for i, s := range sts {
			if s.Thread == thread && match(s.Text) {
				return i
			}
		}
		return -1
	}
	stop := idx(func(s string) bool { return s == "STOP REPLICA" })
	super := idx(func(s string) bool { return s == "SET PERSIST super_read_only = ON" })
	ro := idx(func(s string) bool { return s == "SET PERSIST read_only = ON" })
	read := idx(func(s string) bool { return strings.Contains(s, "gtid_executed") })
	if !(get < stop && stop < super && super < ro && ro < read) {
		t.Errorf("order on the sign's session: GET_LOCK %d, STOP REPLICA %d, super %d, read_only %d, answer read %d; want ascending",
			get, stop, super, ro, read)
	}
	if want := gtidExecuted(t, r.rdb); res.GTIDExecuted != want {
		t.Errorf("answer gtid_executed = %q, want %q", res.GTIDExecuted, want)
	}
}

// TestHoldCandidateFailureWritesNoHold: a lock statement or STOP REPLICA
// that fails answers an error, writes no hold record, and starts nothing.
func TestHoldCandidateFailureWritesNoHold(t *testing.T) {
	for _, failing := range []string{"STOP REPLICA", "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"} {
		t.Run(failing, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
				return failOn{e, failing}
			}))
			resp := r.holdResp()
			if resp.OK {
				t.Fatalf("hold with %q failing = ok", failing)
			}
			if _, ok := r.holdRecord(); ok {
				t.Error("a hold record was written")
			}
			if failing != "STOP REPLICA" && !replicaStopped(t, r.rdb) {
				t.Error("replication runs again after the failure")
			}
			if h := signHolderOf(t, r.rdb, mysql.SignPromoteOpen); h != 0 {
				t.Errorf("sign still held by %d", h)
			}
		})
	}
}

// failOn fails the statement q and sends the others.
type failOn struct {
	mysql.Execer
	q string
}

func (f failOn) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if q == f.q {
		return nil, errors.New("statement refused by the test")
	}
	return f.Execer.ExecContext(ctx, q, args...)
}

// ownTransaction gives the candidate rig's replica a transaction of its
// own (its own server_uuid in gtid_executed), and locks it again.
func ownTransaction(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "CREATE DATABASE "+name,
		"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
}

// TestHoldCandidateThenPromote (Task D3, M2): what a later mysql.promote
// does on a server held by this command (a hold record with no promote
// record, replication stopped) when the old master cannot be read. The
// outcome and its evidence are pinned:
//   - a promote that fails after it changed replication does not trust the
//     unreadable old master (the hold on file counts like an earlier
//     promote record in openWrites); what decides is this server's own
//     gtid_executed: with a transaction of its own the hold is kept and
//     replication stays stopped; with none the hold is removed and
//     replication starts again (nothing of its own to protect: the proof
//     is local, not the old master's), except when the failure is the
//     open sign held by another session (re-review N1): then nothing is
//     restored, in either case;
//   - an emergency promote that finishes removes the hold, as every
//     finished promote does (finishPromote).
func TestHoldCandidateThenPromote(t *testing.T) {
	t.Run("fails mid-way, a transaction of its own", func(t *testing.T) {
		r := newPromoteRig(t)
		ownTransaction(t, r.rdb, "ownx")
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		before := pinFile(t, r.dir, mysql.HoldFile)
		r.masterDown()
		holdSign(t, r.rdb, mysql.SignPromoteOpen)
		d := r.run(r.params(proto.PromoteEmergency))
		sro, ro := readOnly(t, r.rdb)
		t.Logf("emergency promote on the held server with an own transaction, old master down, open sign held: ok=%v error=%q", d.OK, d.Error)
		t.Logf("after: hold on file:\n%s\nsuper_read_only=%v read_only=%v replication stopped=%v",
			pinFile(t, r.dir, mysql.HoldFile), sro, ro, replicaStopped(t, r.rdb))
		if d.OK {
			t.Fatal("promote finished with the sign held")
		}
		if got := pinFile(t, r.dir, mysql.HoldFile); got == "" {
			t.Errorf("the hold was removed by a failed promote on a server with a transaction of its own")
		} else if got != before && !strings.Contains(got, `"old_source"`) {
			t.Errorf("hold record = %s", got)
		}
		if !replicaStopped(t, r.rdb) {
			t.Error("replication runs again after the failed promote")
		}
		if !sro || !ro {
			t.Errorf("flags = %v/%v, want ON/ON", sro, ro)
		}
	})
	t.Run("fails on the held sign, nothing of its own", func(t *testing.T) {
		r := newPromoteRig(t)
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		r.masterDown()
		holdSign(t, r.rdb, mysql.SignPromoteOpen)
		d := r.run(r.params(proto.PromoteEmergency))
		_, held := r.holdRecord()
		t.Logf("emergency promote on the held server with nothing of its own, old master down, open sign held: ok=%v error=%q", d.OK, d.Error)
		t.Logf("after: hold on file=%v replication stopped=%v", held, replicaStopped(t, r.rdb))
		if d.OK {
			t.Fatal("promote finished with the sign held")
		}
		// Since re-review N1 a promote that finds the open sign held restores
		// nothing, whatever the server holds: the hold and the stopped
		// replication are the sign holder's to finish.
		if !held || !replicaStopped(t, r.rdb) {
			t.Errorf("hold on file=%v, replication stopped=%v; want the hold kept and replication stopped (sign held: nothing restored)",
				held, replicaStopped(t, r.rdb))
		}
	})
	t.Run("emergency finishes", func(t *testing.T) {
		r := newPromoteRig(t)
		if resp := r.holdResp(); !resp.OK {
			t.Fatalf("hold = %+v", resp.Error)
		}
		r.masterDown()
		d := r.run(r.params(proto.PromoteEmergency))
		_, held := r.holdRecord()
		sro, ro := readOnly(t, r.rdb)
		t.Logf("emergency promote on the held server, old master down: ok=%v error=%q; hold on file=%v, super_read_only=%v read_only=%v",
			d.OK, d.Error, held, sro, ro)
		if !d.OK || held {
			t.Errorf("ok=%v, hold on file=%v; want the promote finished and the hold removed", d.OK, held)
		}
	})
}

// TestOpenMasterLeavingRealMysqld: two real servers. The candidate holds a
// transaction of its own and the master is locked. Without the command the
// master stays locked (unlockOwnText); after mysql.holdCandidate the
// master opens with the set the command answered; one more transaction on
// the candidate in between answers P153 and leaves the master locked,
// also after the lock's deadline.
func TestOpenMasterLeavingRealMysqld(t *testing.T) {
	cinst := testmysql.Start(t, testmysql.Options{})
	replUser(t, cinst)
	cdb := rootDB(t, cinst)
	key := net.JoinHostPort("127.0.0.1", strconv.Itoa(cinst.Port))
	cand := proto.PeerCred{Host: "127.0.0.1", Port: cinst.Port, User: "dbpanel_cek", Password: replPassword}
	r := newLockRig(t, key)
	t.Cleanup(mysql.SetReadPeer(mysql.ReadPeer))
	t.Cleanup(mysql.SetReadPeerSign(mysql.ReadPeerSign))
	execAll(t, cdb, resetStatement(t, cdb))
	r.asReplica(cinst)
	execAll(t, cdb, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	ca := newPinRig(t, cinst.Host(), pinDir(t, "replica", "127.0.0.1:3399"))
	own := func(name string) {
		execAll(t, cdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "CREATE DATABASE "+name,
			"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	}
	lock := func() {
		execAll(t, r.db, "SET PERSIST super_read_only = ON")
		// The lock of this version (ClaimRule 1 and the rig's lease), not an
		// older agent's, which the opening refuses on its own (P401).
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: key, Addr: "127.0.0.1", Deadline: r.deadline,
			Nonce: rigNonce, ClaimRule: 1}); err != nil {
			t.Fatal(err)
		}
		r.takeRigLease()
		r.d.ArmGuard(vc(t, r.d.Host, cand))
	}
	lock()
	own("own1")

	resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand})
	wantRefused(t, "unlock without the command", resp, "memuat transaksi yang tidak ada di master ini")
	r.wantLocked("without the command")

	held := decode[proto.HoldCandidateResult](t, ca.dispatch("mysql.holdCandidate", nil))
	if !held.ReadOnly || !held.SuperReadOnly || !strings.Contains(held.GTIDExecuted, ":1") {
		t.Fatalf("hold answer = %+v", held)
	}
	resp = r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand, CandidateGTID: held.GTIDExecuted})
	if !resp.OK {
		t.Fatalf("unlock with the answered set = %+v", resp.Error)
	}
	wantOpen(t, r, "unlocked with the approved set")
	if _, err := r.db.Exec("INSERT INTO lockrig.t VALUES (100)"); err != nil {
		t.Errorf("the master cannot be written after the unlock: %v", err)
	}

	// Locked again; one more transaction lands on the candidate after the
	// set was approved.
	lock()
	own("own2")
	wantChanged := fmt.Sprintf("isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. "+
		"Buka pekerjaan promote itu lagi dan periksa angkanya", key)
	resp = r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand, CandidateGTID: held.GTIDExecuted})
	wantRefused(t, "unlock with a stale set", resp, wantChanged)
	if resp.Error != nil && resp.Error.Message != wantChanged {
		t.Errorf("message = %q, want %q", resp.Error.Message, wantChanged)
	}
	r.wantLocked("stale set")
	// Past the lock's deadline the guard keeps the lock for a candidate with
	// a transaction of its own, and the stale set still opens nothing.
	r.tick(2 * time.Hour)
	r.wantLocked("guard after the deadline")
	resp = r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cand, CandidateGTID: held.GTIDExecuted})
	wantRefused(t, "unlock with a stale set after the deadline", resp, wantChanged)
	r.wantLocked("stale set after the deadline")
}

// TestHoldCandidateLatePromoteDoesNotOpen: a mysql.promote request read
// before the master was opened, and held at its first job log line until
// after, reads the master under the candidate's sign, finds it writable,
// and opens nothing on the candidate.
func TestHoldCandidateLatePromoteDoesNotOpen(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(fmt.Sprintf("transaction of its own %v", own), func(t *testing.T) { latePromote(t, own) })
	}
}

func latePromote(t *testing.T, own bool) {
	r := signRig(t)
	if own {
		ownTransaction(t, r.rdb, "ownx")
	}
	if resp := r.holdResp(); !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
	ev := newHeldEvents()
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d2 := &mysql.Driver{Host: r.replica.Host(), PinDir: r.dir, Jobs: runner}
	reg := commands.NewRegistry()
	runner.Register(reg)
	d2.Register(reg)
	release := ev.holdLogs()
	reg.NoteRead("mysql.promote")
	resp := reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.promote", Params: mustJSON(t, r.params(proto.PromotePlanned))})
	reg.NoteAnswered("mysql.promote", resp.OK)
	if !resp.OK {
		t.Fatalf("promote request = %+v", resp.Error)
	}
	select {
	case <-ev.held:
	case d := <-ev.done:
		// Without the tag legacy62test the job is refused (P408) on the rig's
		// 62-character marker before its first log line.
		mysql.SkipIfLegacyRefused(t, d.Error)
		t.Fatalf("the promote job ended before its first log line: %q", d.Error)
	case <-time.After(time.Minute):
		t.Fatal("the promote job never reached its first log line")
	}
	if !d2.PromoteRequestPending() {
		t.Fatal("no promote request pending while the job waits")
	}
	// The master is opened (what its agent does for an approved set).
	execAll(t, r.mdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	release()
	var done proto.JobDone
	select {
	case done = <-ev.done:
		mysql.SkipIfLegacyRefused(t, done.Error)
	case <-time.After(5 * time.Minute):
		t.Fatal("the promote job did not end")
	}
	t.Logf("late promote on the held candidate, master opened meanwhile: ok=%v error=%q", done.OK, done.Error)
	if done.OK {
		t.Error("the late promote finished: the candidate opened beside an open master")
	}
	if sro, ro := readOnly(t, r.rdb); !sro || !ro {
		t.Errorf("candidate flags = %v/%v, want ON/ON: it must not open", sro, ro)
	}
	if own {
		// Nothing proves the candidate holds nothing the master lacks: the
		// hold stays and replication stays stopped.
		if _, ok := r.holdRecord(); !ok {
			t.Error("the hold was removed by the late promote on a candidate with a transaction of its own")
		}
		if !replicaStopped(t, r.rdb) {
			t.Error("replication runs again after the late promote")
		}
	} else if !strings.Contains(done.Error, "bisa ditulis lagi sebelum tulis dibuka di sini") {
		t.Errorf("error = %q, want the read of the master under the sign to be what stopped it", done.Error)
	}
}

// TestPromoteContinuesOnHeldCandidatePastDeadline (Task D12, U10 b): a
// candidate held by mysql.holdCandidate (replication stopped, both flags
// ON, hold record), holding one transaction of its own and everything the
// master holds, behind a locked master whose lock deadline has passed. A
// planned mysql.promote started with the standing lock opens it: the
// candidate is the master in fact (the old master refuses every write and
// the candidate holds all of its transactions), whatever the lock's time
// says. The transaction of its own is on the new master.
func TestPromoteContinuesOnHeldCandidatePastDeadline(t *testing.T) {
	r := signRig(t) // the master is locked: super_read_only (so read_only) ON
	ownTransaction(t, r.rdb, "ownx")
	held := decode[proto.HoldCandidateResult](t, r.holdResp())
	if !held.ReadOnly || !held.SuperReadOnly {
		t.Fatalf("hold answer = %+v", held)
	}
	if _, ok := r.holdRecord(); !ok {
		t.Fatal("no hold record after the hold command")
	}
	var own string
	if err := r.rdb.QueryRow("SELECT GTID_SUBTRACT(?, ?)", gtidExecuted(t, r.rdb), gtidExecuted(t, r.mdb)).Scan(&own); err != nil || own == "" {
		t.Fatalf("candidate transactions the master lacks = %q (%v), want some", own, err)
	}
	// The lock deadline has passed: no seconds left, and a deadline an hour ago.
	p := r.params(proto.PromotePlanned)
	none := 0
	past := time.Now().Add(-time.Hour)
	p.LockRemainingSec, p.LockDeadline = &none, &past
	d := r.run(p)
	t.Logf("planned promote on a held candidate with one transaction of its own, master locked, lock deadline passed: ok=%v error=%q", d.OK, d.Error)
	if !d.OK {
		t.Fatalf("promote = %q; want the held candidate opened", d.Error)
	}
	res := promoteResult(t, d)
	t.Logf("result: %+v", res)
	wantFlags(t, r.replica, "after the promote", runFlags{})
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = 'ownx'"); n != 1 {
		t.Errorf("own database count = %d, want 1", n)
	}
	if _, ok := r.holdRecord(); ok {
		t.Error("the hold record is left after the promote finished")
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
}

// TestPromoteContinuesOnUnheldCandidatePastDeadline (fix round 1, U10 b for
// P149a): the candidate is not held (no hold record, replication running),
// both flags ON, with one transaction of its own and everything the master
// holds; the old master is locked and the lock's deadline has passed. A
// planned mysql.promote started with the standing lock opens it, as it does
// for a held candidate: "Teruskan promote" names no exit that fails here.
func TestPromoteContinuesOnUnheldCandidatePastDeadline(t *testing.T) {
	r := signRig(t)
	ownTransaction(t, r.rdb, "ownx")
	if _, ok := r.holdRecord(); ok {
		t.Fatal("a hold record exists before the promote")
	}
	if replicaStopped(t, r.rdb) {
		t.Fatal("replication is stopped before the promote")
	}
	p := r.params(proto.PromotePlanned)
	none := 0
	past := time.Now().Add(-time.Hour)
	p.LockRemainingSec, p.LockDeadline = &none, &past
	d := r.run(p)
	t.Logf("planned promote on an unheld candidate with one transaction of its own, master locked, lock deadline passed: ok=%v error=%q", d.OK, d.Error)
	if !d.OK {
		t.Fatalf("promote = %q; want the candidate opened", d.Error)
	}
	wantFlags(t, r.replica, "after the promote", runFlags{})
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = 'ownx'"); n != 1 {
		t.Errorf("own database count = %d, want 1", n)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin = %q, want master", got)
	}
}

// TestHoldCandidateWaitUnderOtherSessionLock (carried item of Task D12,
// P262): another session of the candidate's MySQL holds LOCK TABLES ...
// WRITE. Before the bound the handler waited for as long as the lock stood
// (measured: still waiting after 130 s, with replication stopped, the sign
// taken and no hold record; a second press answered P130). Now it gives up
// after holdLockWait seconds, answers P262, ends no session, releases the
// sign, writes no hold record, and a press after the lock is gone holds the
// candidate.
func TestHoldCandidateWaitUnderOtherSessionLock(t *testing.T) {
	const wait = 3
	t.Cleanup(mysql.SetHoldLockWait(wait))
	r := signRig(t)
	ownTransaction(t, r.rdb, "ownx")
	ctx := context.Background()
	// The session took its lock while the server was writable.
	execAll(t, r.rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	other, err := r.rdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(ctx, "LOCK TABLES toko.t WRITE"); err != nil {
		t.Fatal(err)
	}
	otherID := measID(t, ctx, other)
	want := fmt.Sprintf("server ini tidak ditahan: sesi lain di MySQL server ini memegang kunci, jadi penguncian server ini "+
		"menunggu %d detik lalu dibatalkan. Replikasi server ini sudah dihentikan. Tunggu sampai sesi itu berakhir "+
		"(misalnya cadangan) lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu", wait)
	for press := 1; press <= 2; press++ {
		start := time.Now()
		resp := r.holdResp()
		took := time.Since(start)
		if resp.OK || resp.Error == nil || resp.Error.Message != want {
			t.Fatalf("press %d = ok %v, %+v; want %q", press, resp.OK, resp.Error, want)
		}
		if took < wait*time.Second || took > (wait+10)*time.Second {
			t.Errorf("press %d waited %s, want about %ds", press, took, wait)
		}
		if _, held := r.holdRecord(); held {
			t.Errorf("press %d: a hold record was written", press)
		}
		if !replicaStopped(t, r.rdb) {
			t.Errorf("press %d: replication still runs", press)
		}
		var used sql.NullInt64
		if err := r.rdb.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_open')").Scan(&used); err != nil || used.Valid {
			t.Errorf("press %d: the sign is taken (%v, %v)", press, used, err)
		}
		// The other session lives and keeps its lock.
		var n int
		if err := other.QueryRowContext(ctx, "SELECT COUNT(*) FROM toko.t").Scan(&n); err != nil {
			t.Fatalf("press %d: the other session (%d) was ended: %v", press, otherID, err)
		}
	}
	// Once the lock is gone, the next press completes the hold.
	if _, err := other.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	resp := r.holdResp()
	if !resp.OK {
		t.Fatalf("press after the lock = %+v", resp.Error)
	}
	res := decode[proto.HoldCandidateResult](t, resp)
	if !res.ReadOnly || !res.SuperReadOnly {
		t.Errorf("hold answer = %+v", res)
	}
	if _, held := r.holdRecord(); !held {
		t.Error("no hold record after the press that completed")
	}
}

// TestHoldCandidateWaitUnderOtherSessionLockInBoxState (fix round 1, I2):
// mysql.holdCandidate in the state the panel sends it in: both flags ON,
// replication running, another session of the candidate's MySQL holds a
// lock, and the master commits a row so that the applier waits in the middle
// of it. Measured on real mysqld 8.0 before the bound (default settings and
// a 20 s lock_wait_timeout): STOP REPLICA is the statement that waits;
// lock_wait_timeout does not end it (no answer in 150 s, replication still
// running, no hold record, the sign taken); KILL QUERY does not end it
// either; a deadline of the client does: the statement then keeps running on
// the server and replication stops by itself when the other session lets go
// (the in-flight row is applied), after which the sign is free. Now the
// command answers P154 with P263 after holdLockWait seconds; a press before
// the lock goes is answered P130; the press after completes the hold.
func TestHoldCandidateWaitUnderOtherSessionLockInBoxState(t *testing.T) {
	const wait = 3
	for _, c := range []struct{ name, stmt string }{
		{"flush tables with read lock", "FLUSH TABLES WITH READ LOCK"},
		{"lock tables read", "LOCK TABLES toko.t READ"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(mysql.SetHoldLockWait(wait))
			r := newPromoteRig(t)
			ctx := context.Background()
			other, err := r.rdb.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if _, err := other.ExecContext(ctx, c.stmt); err != nil {
				t.Fatalf("%s: %v", c.stmt, err)
			}
			execAll(t, r.mdb, "INSERT INTO toko.t VALUES (4242)")
			time.Sleep(2 * time.Second) // the applier reaches its wait
			wantP263 := fmt.Sprintf("server ini tidak ditahan: replikasi server ini belum berhenti: perintah berhentinya "+
				"menunggu sesi lain di MySQL server ini yang memegang kunci (misalnya cadangan), dan sesudah %d detik tidak "+
				"ditunggu lagi. Perintah itu tetap menunggu di server ini dan selesai sendiri begitu sesi itu berakhir; "+
				"sebelum itu, penekanan lagi dijawab bahwa tanda pembuka tulis masih dipegang. Tunggu sampai sesi itu "+
				"berakhir lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu", wait)
			start := time.Now()
			resp := r.holdResp()
			took := time.Since(start)
			if resp.OK || resp.Error == nil || resp.Error.Message != wantP263 {
				t.Fatalf("press 1 = ok %v, %+v; want %q", resp.OK, resp.Error, wantP263)
			}
			if took < wait*time.Second || took > (wait+10)*time.Second {
				t.Errorf("press 1 waited %s, want about %ds", took, wait)
			}
			if _, held := r.holdRecord(); held {
				t.Error("a hold record was written")
			}
			var ro, sro bool
			if err := r.rdb.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil || !ro || !sro {
				t.Errorf("flags after the refusal: read_only %v, super_read_only %v, %v; want ON, ON", ro, sro, err)
			}
			// The abandoned statement still waits on the server and holds the sign.
			var used sql.NullInt64
			if err := r.rdb.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_open')").Scan(&used); err != nil || !used.Valid {
				t.Errorf("the sign is free while the abandoned STOP REPLICA waits (%v, %v)", used, err)
			}
			if replicaStopped(t, r.rdb) {
				t.Error("replication stopped while the other session holds its lock")
			}
			// A press before the lock goes is answered P130.
			resp = r.holdResp()
			if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "dipegang sambungan lain") {
				t.Fatalf("press 2 = ok %v, %+v; want P130", resp.OK, resp.Error)
			}
			// The other session lives and keeps its lock until it lets go.
			var n int
			if c.name == "lock tables read" {
				if err := other.QueryRowContext(ctx, "SELECT COUNT(*) FROM toko.t").Scan(&n); err != nil {
					t.Fatalf("the other session was ended: %v", err)
				}
			}
			if _, err := other.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 30*time.Second, "the abandoned STOP REPLICA to end replication", func() bool { return replicaStopped(t, r.rdb) })
			if err := r.rdb.QueryRow("SELECT COUNT(*) FROM toko.t WHERE id = 4242").Scan(&n); err != nil || n != 1 {
				t.Errorf("the in-flight row after the lock went: count %d, %v", n, err)
			}
			waitUntil(t, 30*time.Second, "the sign to be free", func() bool {
				var u sql.NullInt64
				return r.rdb.QueryRow("SELECT IS_USED_LOCK('dbpanel_promote_open')").Scan(&u) == nil && !u.Valid
			})
			resp = r.holdResp()
			if !resp.OK {
				t.Fatalf("press 3 after the lock = %+v", resp.Error)
			}
			if _, held := r.holdRecord(); !held {
				t.Error("no hold record after the press that completed")
			}
		})
	}
}

// TestHoldCandidateFlushLockWithIdleApplier: the same state without a row
// in flight: the applier is idle, FLUSH TABLES WITH READ LOCK of another
// session stands, both flags ON. The hold is not delayed.
func TestHoldCandidateFlushLockWithIdleApplier(t *testing.T) {
	r := newPromoteRig(t)
	ctx := context.Background()
	other, err := r.rdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(ctx, "FLUSH TABLES WITH READ LOCK"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp := r.holdResp()
	t.Logf("MEASURE idle applier under FTWRL: ok=%v err=%+v took %s", resp.OK, resp.Error, time.Since(start).Round(time.Millisecond))
	if !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
}

// waitUntil polls cond every 200 ms until it holds or d has passed.
func waitUntil(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// holdThenRestartWantsStopped checks, after r.replica restarted at once,
// that skip_replica_start was persisted by the command itself and the
// channel is kept but not running (review M2).
func holdThenRestartWantsStopped(t *testing.T, r *promoteRig, what string) {
	t.Helper()
	if got := strings.Join(persistedSkip(t, r.rdb), " "); !strings.Contains(got, "skip_replica_start=ON") {
		t.Errorf("%s: persisted %q before the restart; want skip_replica_start=ON", what, got)
	}
	r.replica.Restart(t)
	time.Sleep(5 * time.Second)
	io, sqlRun, src := threads(t, r.rdb)
	if io != "No" || sqlRun != "No" || src == "" {
		t.Errorf("%s: after a MySQL restart IO %s, SQL %s, source %q; want both No, channel kept", what, io, sqlRun, src)
	}
}

// TestHoldCandidatePersistsSkipAtOnce (review M2): the hold command
// persists skip_replica_start before it answers, so a MySQL restart before
// the guard's next round does not start the channel it stopped.
func TestHoldCandidatePersistsSkipAtOnce(t *testing.T) {
	r := newPromoteRig(t)
	if resp := r.holdResp(); !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
	holdThenRestartWantsStopped(t, r, "hold")
}

// skipFailures are three causes of a failed store of skip_replica_start:
// access denied, persisted_globals_load=OFF (the store goes through and the
// read-back of the load flag fails) and the replica-start-off file that
// cannot be read.
var skipFailureNames = []string{"access denied", "globals off", "file unreadable"}

func skipFailures(t *testing.T, r *promoteRig) map[string]func() {
	return map[string]func(){
		"access denied": func() {
			t.Cleanup(mysql.WrapReplicaStartExec(func(q string) error {
				if strings.Contains(q, "skip_replica_start") {
					return errors.New("Access denied (test)")
				}
				return nil
			}))
		},
		"globals off": func() {}, // the rig starts with it OFF (skipFailureRig)
		"file unreadable": func() {
			if err := os.MkdirAll(filepath.Join(r.dir, mysql.ReplicaStartOffFile), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
}

// skipFailureRig is the rig for cause name.
func skipFailureRig(t *testing.T, name string) *promoteRig {
	if name == "globals off" {
		return newPromoteRigOpts(t, testmysql.Options{ExtraArgs: []string{"--persisted-globals-load=OFF"}})
	}
	return newPromoteRig(t)
}

// wantSkipWarning checks an OK answer's warning: the first words, the cause
// and the restart clause.
func wantSkipWarning(t *testing.T, what, warning, lead string) {
	t.Helper()
	if !strings.HasPrefix(warning, lead) || !strings.Contains(warning, "(skip_replica_start) tidak bisa disimpan: ") ||
		!strings.HasSuffix(warning, "replikasinya berjalan lagi sampai penjaga agent menghentikannya pada putaran berikutnya") {
		t.Errorf("%s: warning %q; want it to start %q and carry the cause and the restart clause", what, warning, lead)
	}
}

// TestHoldCandidateSkipNotStoredWarns (R181, P294): a failed store of
// skip_replica_start does not fail the command: OK, the hold on file, the
// server locked, replication stopped, and the warning in the answer; a
// second press answers OK again.
func TestHoldCandidateSkipNotStoredWarns(t *testing.T) {
	for _, name := range skipFailureNames {
		t.Run(name, func(t *testing.T) {
			r := skipFailureRig(t, name)
			skipFailures(t, r)[name]()
			for press := 1; press <= 2; press++ {
				resp := r.holdResp()
				if !resp.OK {
					t.Fatalf("press %d: hold = %+v; want OK with a warning", press, resp.Error)
				}
				res := decode[proto.HoldCandidateResult](t, resp)
				wantSkipWarning(t, name, res.Warning, "server ini sudah ditahan: replikasi dihentikan dan kunci baca-saja terpasang. ")
				if !res.ReadOnly || !res.SuperReadOnly {
					t.Errorf("press %d: flags %v/%v in the answer; want ON/ON", press, res.ReadOnly, res.SuperReadOnly)
				}
			}
			if _, ok := r.holdRecord(); !ok {
				t.Error("no hold record")
			}
			if !replicaStopped(t, r.rdb) {
				t.Error("replication runs after the hold")
			}
		})
	}
}

// TestPromoteFailingOnHeldSignLeavesHoldCommandAlone (re-review N1): the
// hold command holds the candidate's open sign (parked just before it
// writes its hold record) when a promote fails at once with P130.
// The promote must not start replication, nor remove the hold or the
// promote record; afterwards the server is held, both flags ON,
// replication not running, and the promote record is on file.
func TestPromoteFailingOnHeldSignLeavesHoldCommandAlone(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	// Parked after the lock statements, before the hold record is written
	// (the sign is held, no record lock is).
	t.Cleanup(mysql.SetFlagExec(func(e mysql.Execer) mysql.Execer {
		return &parkExec{Execer: e, parked: parked, release: release, once: &once}
	}))
	holdDone := make(chan proto.Response, 1)
	// The hold command takes promoteMu, checks that no promote request is
	// pending, takes the sign and parks, all in the window between the
	// promote handler's release of promoteMu and its request registering.
	t.Cleanup(mysql.SetPromoteCrash(func(stage string) {
		if stage != "after-release" {
			return
		}
		go func() { holdDone <- r.holdResp() }()
		select {
		case <-parked:
		case <-time.After(60 * time.Second):
			t.Error("the hold command did not reach its lock statements")
		}
	}))
	p := r.params(proto.PromotePlanned)
	left := 600
	p.LockRemainingSec = &left
	d := r.run(p)
	close(release)
	if resp := <-holdDone; !resp.OK {
		t.Fatalf("hold = %+v", resp.Error)
	}
	if d.OK || !strings.Contains(d.Error, "dipegang sambungan lain") {
		t.Errorf("promote = ok %v, %q; want P130", d.OK, d.Error)
	}
	if _, ok := r.holdRecord(); !ok {
		t.Error("the hold record is gone")
	}
	if sro, ro := readOnly(t, r.rdb); !sro || !ro {
		t.Errorf("flags super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication: %s; want it not running", got)
	}
}

// parkExec parks the caller after the statement that sets read_only ON
// (the second statement of LockWrites) once, until release is closed.
type parkExec struct {
	mysql.Execer
	parked  chan struct{}
	release chan struct{}
	once    *sync.Once
}

func (p *parkExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := p.Execer.ExecContext(ctx, q, args...)
	if err == nil && strings.Contains(q, "read_only = ON") && !strings.Contains(q, "super_read_only") {
		p.once.Do(func() {
			close(p.parked)
			<-p.release
		})
	}
	return res, err
}
