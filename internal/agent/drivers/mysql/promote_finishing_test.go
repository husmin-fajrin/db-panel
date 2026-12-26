package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task C6b: the finishing rule, the record's key, P264 and P308.

// P308: Arguments: the old master, the transactions this server holds that it lacks, the marker.
const wantMasterInFactMarker = `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server`

// P309 (state inside P264). Argument: the marker.
const wantNotLockedForThis = `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)`

// P264, whole. Arguments: the old master, its state.
const wantLockedNoChannel = `server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi sudah menulis ke sini) dan master lama itu sudah dikarantina: administrator MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master, di server ini; jangan pakai "Resync ulang", yang menyalin ulang server ini dari master yang dicatat panel dan membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master baru, ikuti jalan keluar di halaman replika server ini di panel ("Resync ulang" selagi master itu menyala)`

// P337 (not in the spec). Argument: the old master.
const wantMarkerOtherKey = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote tidak dilanjutkan. Bila server ini ditahan, tekan "Start replika" di halaman replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu jalankan promote terencana lagi`

const (
	// descrSelf is the gloss of the 62-character marker lockForMe makes: an
	// older agent's (R243).
	descrSelf   = "kunci versi lama untuk server ini"
	descrNobody = "tidak satu server pun"
	descrOther  = "kunci untuk server lain (server_uuid " + ruleOtherUUID + ")"

	finOtherNonce = "00000000000000e5"
)

// overlayMarked lays f over every marked read of the old master: the flags,
// reachability and sign are those of the read in force (the real master, or a
// fake of the test); f says what the marker reads. n counts the reads, sign
// is "" for the first read and the unlock sign for the last.
func overlayMarked(t *testing.T, f func(sign string, n int, st *mysql.PeerState)) *atomic.Int32 {
	t.Helper()
	base := mysql.CurrentReadPeerMarked()
	var n atomic.Int32
	t.Cleanup(mysql.SetReadPeerMarked(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
		st := base(ctx, c, d, sign)
		f(sign, int(n.Add(1)), &st)
		return st
	}))
	return &n
}

// markerIs makes a reachable read name marker m on both readings.
func markerIs(m mysql.PromoteMarker) func(*mysql.PeerState) {
	return func(st *mysql.PeerState) {
		if !st.Reachable {
			return
		}
		st.MarkerUser, st.MarkerErr = "dbpanel_cek@%", nil
		st.MarkerA, st.MarkerC = m, m
	}
}

// everyRead is overlayMarked with the same marker on every read.
func everyRead(t *testing.T, m mysql.PromoteMarker) *atomic.Int32 {
	t.Helper()
	set := markerIs(m)
	return overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { set(st) })
}

// The marker forms a test needs, for the rig's candidate.
func lockForMe(r *promoteRig, nonce string) mysql.PromoteMarker {
	return ruleLock(markerUUIDOf(r), nonce, ruleBootAt)
}

func lockForOther() mysql.PromoteMarker { return ruleLock(ruleOtherUUID, finOtherNonce, ruleBootAt) }

func nobodyMarker() mysql.PromoteMarker { return mysql.PromoteMarker{Kind: mysql.MarkerNobody} }

// liveRecord writes the promote record of an earlier, unfinished planned run
// against r's old master, with key nonce ("" for a record that has none).
func (r *promoteRig) liveRecord(t *testing.T, nonce string) {
	t.Helper()
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
		At: time.Now().UTC().Truncate(time.Second), Nonce: nonce}); err != nil {
		t.Fatal(err)
	}
}

// record is the promote record on file, which must exist.
func (r *promoteRig) record(t *testing.T) mysql.Promoting {
	t.Helper()
	m, ok, err := r.d.Pins().ReadPromoting()
	if err != nil || !ok {
		t.Fatalf("promote record = %+v, %v, %v; want one", m, ok, err)
	}
	return m
}

// wantUntouched checks a refusal left the candidate as the test found it: the
// flags, the promote record byte for byte, replication as it was.
func wantUntouched(t *testing.T, r *promoteRig, flags flagState, record, repl string) {
	t.Helper()
	if got := readFlags(t, r.replica); got != flags {
		t.Errorf("flags %s, before %s", got, flags)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != record {
		t.Errorf("promote record %q, before %q", got, record)
	}
	if got := replStateAfterStart(t, r.rdb, repl); got != repl {
		t.Errorf("replication %s, before %s", got, repl)
	}
}

// ownOf is what the rig's candidate holds that its master lacks, as the
// agent words it.
func ownOf(t *testing.T, r *promoteRig) string {
	t.Helper()
	var own string
	if err := r.rdb.QueryRow("SELECT GTID_SUBTRACT(@@global.gtid_executed, ?)", gtidExecuted(t, r.mdb)).Scan(&own); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(own, "\n", "")
}

// finKeepOpening makes the first write-opening statement an error packet that
// leaves the server read-only, as the keep text of the master-in-fact and the
// channel-less openings answers it.
func finKeepOpening(t *testing.T) (restore func()) {
	t.Helper()
	restore = mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		if q == setReadOnlyOff {
			q = "SET PERSIST read_only = 'tidak'" // an error packet (1231)
		}
		_, err := c.ExecContext(ctx, q)
		return err
	})
	t.Cleanup(restore)
	return restore
}

// noChannelRig is a candidate that opened writes, lost its channel to
// finishPromote's RESET REPLICA ALL, wrote a row of its own and was locked
// again: both flags ON, no channel, the promote record of an opened planned
// run (key r.nonce, live), the old master locked.
func noChannelRig(t *testing.T) *promoteRig {
	t.Helper()
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	stop := crashAt(t, "after-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at after-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	execAll(t, r.rdb, "STOP REPLICA", "RESET REPLICA ALL", "INSERT INTO toko.t VALUES (5001)",
		"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	if got := r.record(t).Nonce; got != r.nonce {
		t.Fatalf("the crashed run's record carries key %q; want the lock marker's %q", got, r.nonce)
	}
	return r
}

// TestFinishingCheckTable: the finishing rule's test of one read of the old
// master's marker: a lock for this server with the record's key, or no marker
// at all; everything else is the state P264 names (P309); a marker that cannot
// be read is an error, never "no marker". The used-nonce list is not an
// input.
func TestFinishingCheckTable(t *testing.T) {
	const key = "00000000000000a1"
	rec := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, At: time.Now(), Nonce: key}
	noKey := rec
	noKey.Nonce = ""
	wrongUser := markedState(mysql.PromoteMarker{})
	wrongUser.MarkerUser = "root@localhost"
	unreadable := markedState(mysql.PromoteMarker{})
	unreadable.MarkerErr = errors.New("SHOW GRANTS: ditolak")
	differ := markedState(ruleLock(ruleSelfUUID, key, ruleBootAt))
	differ.MarkerC = ruleLock(ruleSelfUUID, "00000000000000b2", ruleBootAt)
	for _, c := range []struct {
		name  string
		st    mysql.PeerState
		rec   mysql.Promoting
		ok    bool
		state string
		err   string
	}{
		{"lock for me with the record's key", markedState(ruleLock(ruleSelfUUID, key, ruleBootAt)), rec, true, "", ""},
		{"lock for me, start time changed", func() mysql.PeerState {
			st := markedState(ruleLock(ruleSelfUUID, key, ruleBootAt))
			st.InitFile, st.BootEpoch = ruleStartLock, ruleBootAt+3600
			return st
		}(), rec, true, "", ""},
		{"no marker (an older agent)", markedState(mysql.PromoteMarker{}), rec, true, "", ""},
		{"no marker, record without a key", markedState(mysql.PromoteMarker{}), noKey, true, "", ""},
		{"nobody", markedState(nobodyMarker()), rec, false, fmt.Sprintf(wantNotLockedForThis, descrNobody), ""},
		{"lock for another server", markedState(ruleLock(ruleOtherUUID, key, ruleBootAt)), rec, false,
			fmt.Sprintf(wantNotLockedForThis, descrOther), ""},
		{"lock for me, another key", markedState(ruleLock(ruleSelfUUID, "00000000000000b2", ruleBootAt)), rec, false,
			fmt.Sprintf(wantNotLockedForThis, descrSelf), ""},
		{"lock for me, record without a key", markedState(ruleLock(ruleSelfUUID, key, ruleBootAt)), noKey, false,
			fmt.Sprintf(wantNotLockedForThis, descrSelf), ""},
		{"marker cannot be read", unreadable, rec, false, "", "SHOW GRANTS: ditolak"},
		{"read with another account", wrongUser, rec, false, "", "dibaca dengan akun root@localhost, bukan dbpanel_cek"},
		{"two readings differ", differ, rec, false, "", "dua pembacaan berbeda"},
		{"old master not reached", mysql.PeerState{Err: "10.0.0.1:3306: connection refused"}, rec, false, "", "10.0.0.1:3306: connection refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ok, state, err := mysql.FinishingCheck(c.st, ruleSelfUUID, c.rec)
			if c.err != "" {
				if err == nil || err.Error() != c.err || ok || state != "" {
					t.Fatalf("FinishingCheck = %v, %q, %v; want the error %q", ok, state, err, c.err)
				}
				return
			}
			if err != nil || ok != c.ok || state != c.state {
				t.Fatalf("FinishingCheck = %v, %q, %v; want %v, %q", ok, state, err, c.ok, c.state)
			}
		})
	}
}

// TestFinishingRuleOldRecordOnlyWithoutMarker (H1): a candidate that holds a
// live promote record of the old master, died after writing it, and is run
// again with the old master locked and caught up, opens writes only when the
// old master's marker is the key of that record, or when it has no marker at
// all (an older agent). A lock for another server, nobody, and a record with
// no key beside a lock for this server are refused with the exact text,
// nothing changed. A lock for this server with another key moves the record
// (C6c, promote_rekey_test.go) and the promote finishes.
func TestFinishingRuleOldRecordOnlyWithoutMarker(t *testing.T) {
	absent := mysql.PromoteMarker{}
	for _, c := range []struct {
		name     string
		recNonce func(r *promoteRig) string
		marker   func(r *promoteRig) mysql.PromoteMarker
		want     func(r *promoteRig) string // "" finishes the promote
	}{
		{"lock for me with the record's key", func(r *promoteRig) string { return r.nonce },
			func(r *promoteRig) mysql.PromoteMarker { return lockForMe(r, r.nonce) }, nil},
		{"no marker", func(r *promoteRig) string { return r.nonce },
			func(*promoteRig) mysql.PromoteMarker { return absent }, nil},
		{"no marker, record without a key", func(*promoteRig) string { return "" },
			func(*promoteRig) mysql.PromoteMarker { return absent }, nil},
		{"locked for another candidate", func(r *promoteRig) string { return r.nonce },
			func(*promoteRig) mysql.PromoteMarker { return lockForOther() },
			func(r *promoteRig) string { return fmt.Sprintf(wantMarkerOther, r.source, descrOther) }},
		{"quarantined, locked for nobody", func(r *promoteRig) string { return r.nonce },
			func(*promoteRig) mysql.PromoteMarker { return nobodyMarker() },
			func(r *promoteRig) string { return fmt.Sprintf(wantMarkerNobody, r.source) }},
		// C6c: a record with a key beside a lock for this server with another
		// key, a server that never opened writes and holds nothing of its own:
		// the record moves to the new lock and the promote finishes (before
		// C6c this cell was refused with P337).
		{"locked again for me with a new key", func(r *promoteRig) string { return r.nonce },
			func(r *promoteRig) mysql.PromoteMarker { return lockForMe(r, finOtherNonce) }, nil},
		{"record without a key beside a lock for me", func(*promoteRig) string { return "" },
			func(r *promoteRig) mysql.PromoteMarker { return lockForMe(r, r.nonce) },
			func(r *promoteRig) string { return fmt.Sprintf(wantMarkerOtherKey, r.source) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			r.liveRecord(t, c.recNonce(r))
			everyRead(t, c.marker(r))
			flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			d := r.run(r.params(proto.PromotePlanned))
			if c.want == nil {
				r.wantPromoted(promoteResult(t, d), proto.PromotePlanned)
				return
			}
			if d.OK || d.Error != c.want(r) {
				t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, c.want(r))
			}
			r.wantFailed(d, "")
			wantUntouched(t, r, flags, record, repl)
		})
	}
	// The same refusal at the last read, under the candidate's sign: a marker
	// that was the record's key at the first read and is not at the last is
	// P306 and the existing restore, never a pass.
	t.Run("changed between the reads", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.liveRecord(t, r.nonce)
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			if sign == "" {
				markerIs(lockForMe(r, r.nonce))(st)
				return
			}
			markerIs(nobodyMarker())(st)
		})
		d := r.run(r.params(proto.PromotePlanned))
		r.wantFailed(d, fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrNobody))
		if d.Error != fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrNobody) {
			t.Errorf("error = %q", d.Error)
		}
	})
}

// TestMarkerRuleByStateEveryPath: on each of the five paths that read the old
// master's marker (lockedVerdict, verifyOldSource, recheckOldSource,
// ownWritesRecheck, oldMasterProof in openNoChannel) the rule follows this
// server's state. With no live record the first-opening rule reads the
// used-nonce list: here it cannot be read, P325. With a live record the
// finishing rule never reads it: the same unreadable list is no obstacle, and
// the run gets to the opening (a crash stands for it, or an opening statement
// that fails with the keep text).
func TestMarkerRuleByStateEveryPath(t *testing.T) {
	garbage := func(t *testing.T, r *promoteRig) { writeRaw(t, r.dir, mysql.UsedNoncesFile, "bukan-nomor\n") }
	// p325 is P325 in the form of the read: the first-read form for the
	// paths that refuse before anything is done, the last-read form (P371,
	// "promote dibatalkan") for recheckOldSource and ownWritesRecheck, the
	// last read before writes open.
	p325 := func(r *promoteRig, lastRead bool) string {
		path := filepath.Join(r.dir, mysql.UsedNoncesFile)
		_, err := r.d.Pins().NonceUsed("00000000000000a1")
		if lastRead {
			return fmt.Sprintf(wantUsedListUnreadLast, path, err)
		}
		return fmt.Sprintf(wantUsedListUnread, path, err)
	}
	verified := func(t *testing.T, stub bool, atLast bool) (*promoteRig, func() proto.JobDone) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		if stub {
			t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) { return false, nil }))
		}
		if atLast {
			overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
				if sign != "" {
					garbage(t, r)
				}
			})
		} else {
			garbage(t, r)
		}
		return r, func() proto.JobDone { return r.run(r.params(proto.PromotePlanned)) }
	}
	crashed := func(d proto.JobDone) bool { return !d.OK && strings.Contains(d.Error, "crash at before-open") }
	keptOpen := func(d proto.JobDone) bool { return !d.OK && strings.Contains(d.Error, "tulis belum terbuka") }

	for _, c := range []struct {
		name  string
		stub  bool
		atLas bool
	}{
		{"lockedVerdict", false, false},
		{"verifyOldSource", true, false},
		{"recheckOldSource", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, run := verified(t, c.stub, c.atLas)
			record := pinFile(t, r.dir, mysql.PromotingFile)
			flags, repl := readFlags(t, r.replica), replState(t, r.rdb)
			if d := run(); d.OK || !strings.Contains(d.Error, p325(r, c.atLas)) {
				t.Fatalf("no live record: ok %v, %q\nwant %q", d.OK, d.Error, p325(r, c.atLas))
			}
			if !c.atLas {
				wantUntouched(t, r, flags, record, repl)
			}
			r.liveRecord(t, r.nonce)
			stop := crashAt(t, "before-open")
			defer stop()
			if d := run(); !crashed(d) {
				t.Fatalf("live record: ok %v, %q; want the run to reach the opening", d.OK, d.Error)
			}
		})
	}

	t.Run("ownWritesRecheck", func(t *testing.T) {
		r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
		t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) { return true, nil }))
		garbage(t, r)
		finKeepOpening(t)
		if d := r.runExpired(); d.OK || !strings.Contains(d.Error, p325(r, true)) {
			t.Fatalf("no live record: ok %v, %q\nwant %q", d.OK, d.Error, p325(r, true))
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("record written by a refused run: %s", got)
		}
		r.liveRecord(t, r.nonce)
		if d := r.runExpired(); !keptOpen(d) {
			t.Fatalf("live record: ok %v, %q; want the run to reach the opening", d.OK, d.Error)
		}
	})

	t.Run("oldMasterProof in openNoChannel", func(t *testing.T) {
		r := noChannelRig(t)
		// Not live any more: this promote was recorded as done. The lock the
		// old master carries now is another one, never used here.
		rec := r.record(t)
		if err := r.d.Pins().WritePromoted(mysql.Promoted{At: rec.At, Mode: proto.PromotePlanned, OldSource: r.source}); err != nil {
			t.Fatal(err)
		}
		var marker atomic.Value
		marker.Store(lockForMe(r, finOtherNonce))
		overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { markerIs(marker.Load().(mysql.PromoteMarker))(st) })
		garbage(t, r)
		if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, p325(r, false)) {
			t.Fatalf("no live record: ok %v, %q\nwant %q", d.OK, d.Error, p325(r, false))
		}
		// Live again: the promoted record is older than the promote record,
		// and the lock is the record's key.
		if err := r.d.Pins().WritePromoted(mysql.Promoted{At: rec.At.Add(-time.Hour), Mode: proto.PromotePlanned, OldSource: r.source}); err != nil {
			t.Fatal(err)
		}
		marker.Store(lockForMe(r, r.nonce))
		finKeepOpening(t)
		if d := r.run(r.params(proto.PromotePlanned)); !keptOpen(d) {
			t.Fatalf("live record: ok %v, %q; want the run to reach the opening", d.OK, d.Error)
		}
	})
}

// TestRecordWrittenAfterLastRecheck: the promote record, with the key of the
// lock marker the last read passed, is written after that read and right before
// the opening; a run cancelled by its last read (a marker that changed) leaves
// no record and the lock's key unused, so the same lock can still be used.
func TestRecordWrittenAfterLastRecheck(t *testing.T) {
	const fresh = "00000000000000c3"
	t.Run("a refused last read leaves no record and the key unused", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		recordAtLast := ""
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			if sign == "" {
				markerIs(lockForMe(r, fresh))(st)
				return
			}
			recordAtLast = pinFile(t, r.dir, mysql.PromotingFile)
			markerIs(nobodyMarker())(st)
		})
		r.wantFailed(r.run(r.params(proto.PromotePlanned)), fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrNobody))
		if recordAtLast != "" {
			t.Errorf("a promote record existed at the last read: %s", recordAtLast)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("promote record left after the restore: %s", got)
		}
		if used, err := r.d.Pins().NonceUsed(fresh); err != nil || used {
			t.Errorf("NonceUsed(%s) = %v, %v; want unused", fresh, used, err)
		}
	})
	t.Run("the record carries the key of the lock the last read passed", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		recordAtLast := "none"
		everyRead(t, lockForMe(r, fresh))
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			if sign != "" {
				recordAtLast = pinFile(t, r.dir, mysql.PromotingFile)
			}
			markerIs(lockForMe(r, fresh))(st)
		})
		crashAt(t, "before-open")
		if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
			t.Fatalf("promote = ok %v, %q; want the crash before the opening", d.OK, d.Error)
		}
		if recordAtLast != "" {
			t.Errorf("a promote record existed at the last read: %q", recordAtLast)
		}
		if got := r.record(t).Nonce; got != fresh {
			t.Errorf("record key = %q; want the lock's %q", got, fresh)
		}
	})
	t.Run("an emergency record carries no key", func(t *testing.T) {
		r := newPromoteRig(t)
		t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
		r.masterDown()
		crashAt(t, "before-open")
		if d := r.run(r.params(proto.PromoteEmergency)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
			t.Fatalf("promote = ok %v, %q; want the crash before the opening", d.OK, d.Error)
		}
		if got := r.record(t).Nonce; got != "" {
			t.Errorf("emergency record key = %q; want none", got)
		}
	})
}

// TestAgentDeathBetweenRecordAndOpening: the agent died after the record was
// written and before the opening statement (crash point before-open). The
// record holds the lock's key; run again, the finishing rule takes the same
// lock for the record's own key, P319 never appears, and the key is spent when
// the promote ends.
func TestAgentDeathBetweenRecordAndOpening(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	stop := crashAt(t, "before-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	if got := r.record(t).Nonce; got != r.nonce {
		t.Fatalf("record key after the crash = %q; want the lock's %q", got, r.nonce)
	}
	d := r.run(r.params(proto.PromotePlanned))
	if !d.OK {
		t.Fatalf("rerun = %q; want it finished", d.Error)
	}
	if strings.Contains(d.Error, "kunci yang sudah dipakai") || r.ev.logged("kunci yang sudah dipakai") {
		t.Error("P319 appeared on the rerun")
	}
	r.wantPromoted(promoteResult(t, d), proto.PromotePlanned)
	if !strings.Contains(pinFile(t, r.dir, mysql.UsedNoncesFile), r.nonce) {
		t.Errorf("the lock's key was not spent when the promote ended: %q", pinFile(t, r.dir, mysql.UsedNoncesFile))
	}
}

// TestRerunAfterFailedOpeningNeverShowsP319: a master in fact whose opening
// statement fails with the keep text keeps its record, which carries the lock's
// key; run again with the old master locked for the same key, lockedVerdict
// takes the finishing rule: no P319 for a key the record itself holds, and the
// promote finishes.
func TestRerunAfterFailedOpeningNeverShowsP319(t *testing.T) {
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	restore := finKeepOpening(t)
	d := r.runExpired()
	if d.OK || !strings.Contains(d.Error, "tulis belum terbuka, tidak ada yang dikembalikan") {
		t.Fatalf("promote = ok %v, %q; want the keep text", d.OK, d.Error)
	}
	if got := r.record(t).Nonce; got != r.nonce {
		t.Fatalf("record key = %q; want the lock's %q", got, r.nonce)
	}
	restore()
	d = r.runExpired()
	if !d.OK {
		t.Fatalf("rerun = %q; want it finished", d.Error)
	}
	if strings.Contains(d.Error, "kunci yang sudah dipakai") || r.ev.logged("kunci yang sudah dipakai") {
		t.Error("P319 appeared on the rerun")
	}
	if res := promoteResult(t, d); !res.Resumed {
		t.Errorf("result = %+v; want resumed as the master in fact", res)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("promote record left: %s", got)
	}
}

// unreadableCauses are the causes markerReadable gives a marker read that
// cannot be trusted, as a state and the text P307 shows for it.
var unreadableCauses = []struct {
	name  string
	apply func(st *mysql.PeerState)
	why   string
}{
	{"SHOW GRANTS fails", func(st *mysql.PeerState) {
		markerIs(mysql.PromoteMarker{})(st)
		st.MarkerErr = errors.New("SHOW GRANTS: ditolak")
	}, "SHOW GRANTS: ditolak"},
	{"read with another account", func(st *mysql.PeerState) {
		markerIs(mysql.PromoteMarker{})(st)
		st.MarkerUser = "root@localhost"
	}, "dibaca dengan akun root@localhost, bukan dbpanel_cek"},
	{"two readings differ", func(st *mysql.PeerState) {
		markerIs(ruleLock(ruleSelfUUID, "00000000000000a1", ruleBootAt))(st)
		st.MarkerC = ruleLock(ruleSelfUUID, "00000000000000b2", ruleBootAt)
	}, "dua pembacaan berbeda"},
}

// finCause is the unreadable-marker cause now in force on a path's reads.
type finCause struct{ apply func(*mysql.PeerState) }

// TestFinishingRuleUnreadableRefuses: under the finishing rule a marker that
// cannot be read refuses with P307 on every one of the five paths, for each
// of its causes: never P308 or P264, never read as "no marker".
func TestFinishingRuleUnreadableRefuses(t *testing.T) {
	// install lays the cause now in force over the reads of one path: those
	// that ask for the sign (onSign) or those that do not.
	install := func(t *testing.T, r *promoteRig, onSign bool) *atomic.Pointer[finCause] {
		var c atomic.Pointer[finCause]
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			markerIs(lockForMe(r, r.nonce))(st)
			if (sign != "") == onSign {
				if now := c.Load(); now != nil {
					now.apply(st)
				}
			}
		})
		return &c
	}
	// check runs each cause through run and wants P307 in its first or last
	// form, with verify (made by snap before the run) finding nothing changed.
	check := func(t *testing.T, r *promoteRig, c *atomic.Pointer[finCause], run func() proto.JobDone, last bool, before func(), snap func() func()) {
		for _, cause := range unreadableCauses {
			c.Store(&finCause{apply: cause.apply})
			if before != nil {
				before()
			}
			var verify func()
			if snap != nil {
				verify = snap()
			}
			want := fmt.Sprintf(wantMarkerUnreadFirst, r.source, cause.why)
			if last {
				want = fmt.Sprintf(wantMarkerUnreadLast, r.source, cause.why)
			}
			d := run()
			if d.OK || d.Error != want {
				t.Errorf("%s: promote = ok %v, %q\nwant %q", cause.name, d.OK, d.Error, want)
			}
			if verify != nil {
				verify()
			}
		}
	}
	plan := func(r *promoteRig) func() proto.JobDone {
		return func() proto.JobDone { return r.run(r.params(proto.PromotePlanned)) }
	}
	untouched := func(t *testing.T, r *promoteRig) func() func() {
		return func() func() {
			flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			return func() { wantUntouched(t, r, flags, record, repl) }
		}
	}

	t.Run("lockedVerdict", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.liveRecord(t, r.nonce)
		check(t, r, install(t, r, false), plan(r), false, nil, untouched(t, r))
	})
	t.Run("verifyOldSource", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) { return false, nil }))
		r.liveRecord(t, r.nonce)
		check(t, r, install(t, r, false), plan(r), false, nil, untouched(t, r))
	})
	t.Run("recheckOldSource", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		// The restore that follows clears the record: it is written again.
		check(t, r, install(t, r, true), plan(r), true, func() { r.liveRecord(t, r.nonce) }, nil)
		if sro, ro := readOnly(t, r.rdb); !sro || !ro {
			t.Errorf("flags after the last read refused: super_read_only=%v read_only=%v", sro, ro)
		}
	})
	t.Run("lockedVerdict, master in fact", func(t *testing.T) {
		r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, true)
		check(t, r, install(t, r, false), r.runExpired, false, nil, untouched(t, r))
	})
	t.Run("ownWritesRecheck", func(t *testing.T) {
		r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, true)
		t.Cleanup(mysql.SetLockedVerdict(func(*mysql.Driver, *jobs.Job, *sql.DB, proto.PromoteParams, bool) (bool, error) { return true, nil }))
		check(t, r, install(t, r, true), r.runExpired, true, nil, untouched(t, r))
	})
	t.Run("oldMasterProof in openNoChannel", func(t *testing.T) {
		r := noChannelRig(t)
		// This path has one read, under the sign, and the first form.
		check(t, r, install(t, r, true), plan(r), false, nil, func() func() {
			record, hold := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile)
			return func() { wantLockedUnchanged(t, r, record, hold) }
		})
	})
}

// TestOpenNoChannelNobodyP264: a locked server with no channel and a live
// promote record, whose old master answers locked but not with the record's
// key, is refused with P264 whole, its state P309 naming what the marker
// points to; nothing is changed. An old master with no marker at all (an older
// agent) is no obstacle.
func TestOpenNoChannelNobodyP264(t *testing.T) {
	r := noChannelRig(t)
	var marker atomic.Value
	overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { markerIs(marker.Load().(mysql.PromoteMarker))(st) })
	for _, c := range []struct {
		name   string
		marker mysql.PromoteMarker
		descr  string
	}{
		{"nobody", nobodyMarker(), descrNobody},
		{"another server", lockForOther(), descrOther},
		{"this server, another key", lockForMe(r, finOtherNonce), descrSelf},
	} {
		marker.Store(c.marker)
		record, hold := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile)
		d := r.run(r.params(proto.PromotePlanned))
		if want := fmt.Sprintf(wantLockedNoChannel, r.source, fmt.Sprintf(wantNotLockedForThis, c.descr)); d.OK || d.Error != want {
			t.Errorf("%s: promote = ok %v, %q\nwant %q", c.name, d.OK, d.Error, want)
		}
		wantLockedUnchanged(t, r, record, hold)
	}
	marker.Store(mysql.PromoteMarker{})
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if !res.Resumed {
		t.Errorf("result = %+v; want resumed", res)
	}
	wantFinishedLocked(t, r)
}

// TestOwnWritesNobodyP308: a candidate that holds transactions of its own,
// with a live promote record, is the master in fact only while the old master's
// marker is the record's key (or there is none): otherwise it is refused with
// P308 naming what the marker points to, nothing changed.
func TestOwnWritesNobodyP308(t *testing.T) {
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	r.liveRecord(t, r.nonce)
	var marker atomic.Value
	overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { markerIs(marker.Load().(mysql.PromoteMarker))(st) })
	own := ownOf(t, r)
	for _, c := range []struct {
		name   string
		marker mysql.PromoteMarker
		descr  string
	}{
		{"nobody", nobodyMarker(), descrNobody},
		{"another server", lockForOther(), descrOther},
		{"this server, another key", lockForMe(r, finOtherNonce), descrSelf},
	} {
		marker.Store(c.marker)
		flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
		d := r.runExpired()
		if want := fmt.Sprintf(wantMasterInFactMarker, r.source, own, c.descr); d.OK || d.Error != want {
			t.Errorf("%s: promote = ok %v, %q\nwant %q", c.name, d.OK, d.Error, want)
		}
		wantUntouched(t, r, flags, record, repl)
	}
	// An older agent's old master has no marker: the master in fact finishes.
	marker.Store(mysql.PromoteMarker{})
	if d := r.runExpired(); !d.OK {
		t.Fatalf("no marker: promote = %q; want it finished", d.Error)
	}
	wantFlags(t, r.replica, "after the promote", runFlags{})
}

// TestOwnWritesRecheckMarkerChangeP306 (H3): the master in fact reads the old
// master's marker once more at its last read, under the candidate's sign, and
// compares it with the first. A marker that changed between the reads is P306
// (the old master was unlocked and locked for another server, or quarantined);
// one that cannot be read is P307, last form; a key spent between the reads is
// P319. Nothing is changed: both flags, replication and the record as they
// were, no record written. The same under the finishing rule.
func TestOwnWritesRecheckMarkerChangeP306(t *testing.T) {
	const fresh = "00000000000000c3"
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	var last atomic.Value
	var firstKey atomic.Value
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		if sign == "" {
			markerIs(lockForMe(r, firstKey.Load().(string)))(st)
			return
		}
		last.Load().(func(*mysql.PeerState))(st)
	})
	firstKey.Store(fresh)
	for _, c := range []struct {
		name string
		last func(st *mysql.PeerState)
		want string
	}{
		{"nobody", markerIs(nobodyMarker()), fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrNobody)},
		{"another server", markerIs(lockForOther()), fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrOther)},
		{"a new lock for this server", markerIs(lockForMe(r, finOtherNonce)), fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrSelf)},
		{"cannot be read", func(st *mysql.PeerState) {
			markerIs(lockForMe(r, fresh))(st)
			st.MarkerErr = errors.New("SHOW GRANTS: ditolak")
		},
			fmt.Sprintf(wantMarkerUnreadLast, r.source, "SHOW GRANTS: ditolak")},
		{"the same lock, its key spent in between", func(st *mysql.PeerState) {
			markerIs(lockForMe(r, fresh))(st)
			writeRaw(t, r.dir, mysql.UsedNoncesFile, fresh+"\n")
		}, fmt.Sprintf(wantNonceUsedLast, r.source)},
	} {
		last.Store(c.last)
		flags, repl := readFlags(t, r.replica), replState(t, r.rdb)
		d := r.runExpired()
		if d.OK || d.Error != c.want {
			t.Errorf("%s: promote = ok %v, %q\nwant %q", c.name, d.OK, d.Error, c.want)
		}
		wantUntouched(t, r, flags, "", repl)
		if err := os.Remove(filepath.Join(r.dir, mysql.UsedNoncesFile)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	// Under the finishing rule: a live record, the first read its key, the last
	// read nobody.
	r.liveRecord(t, r.nonce)
	firstKey.Store(r.nonce)
	last.Store(markerIs(nobodyMarker()))
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	if d, want := r.runExpired(), fmt.Sprintf(wantMarkerChanged, r.source, descrSelf, descrNobody); d.OK || d.Error != want {
		t.Errorf("finishing rule: promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	wantUntouched(t, r, flags, record, repl)
}

// TestOpenNoChannelNonLiveRecordFirstOpening (H4): a locked server with no
// channel whose promote record is not live (the promotion was recorded as done
// since) is no finishing: the old master's marker must pass the first-opening
// rule, so a lock for another server, nobody, no marker, and a key the record
// already holds are each refused with the first-opening rule's text, nothing
// changed. A lock for this server with a key never used opens writes, the
// record carrying that key.
func TestOpenNoChannelNonLiveRecordFirstOpening(t *testing.T) {
	const fresh = "00000000000000c3"
	r := noChannelRig(t)
	rec := r.record(t)
	if err := r.d.Pins().WritePromoted(mysql.Promoted{At: rec.At, Mode: proto.PromotePlanned, OldSource: r.source}); err != nil {
		t.Fatal(err)
	}
	if rule, _, err := r.d.MarkerRuleFor(r.params(proto.PromotePlanned)); err != nil || rule != mysql.RuleFirstOpening {
		t.Fatalf("rule = %v, %v; want the first-opening rule for a record that is not live", rule, err)
	}
	var marker atomic.Value
	overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { markerIs(marker.Load().(mysql.PromoteMarker))(st) })
	for _, c := range []struct {
		name   string
		marker mysql.PromoteMarker
		want   string
	}{
		{"another server", lockForOther(), fmt.Sprintf(wantMarkerOther, r.source, descrOther)},
		{"nobody", nobodyMarker(), fmt.Sprintf(wantMarkerNobody, r.source)},
		{"no marker", mysql.PromoteMarker{}, fmt.Sprintf(wantMarkerAbsent, r.source)},
		{"the key the record holds", lockForMe(r, rec.Nonce), fmt.Sprintf(wantNonceUsed, r.source)},
	} {
		marker.Store(c.marker)
		record, hold := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile)
		d := r.run(r.params(proto.PromotePlanned))
		if d.OK || d.Error != c.want {
			t.Errorf("%s: promote = ok %v, %q\nwant %q", c.name, d.OK, d.Error, c.want)
		}
		wantLockedUnchanged(t, r, record, hold)
	}
	marker.Store(lockForMe(r, fresh))
	restore := finKeepOpening(t)
	// The record written now is newer than the promotion (second resolution).
	r.d.Now = func() time.Time { return rec.At.Add(10 * time.Second) }
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "tulis belum terbuka") {
		t.Fatalf("a lock for this server, never used: promote = ok %v, %q; want the run to reach the opening", d.OK, d.Error)
	}
	if got := r.record(t).Nonce; got != fresh {
		t.Errorf("record key = %q; want the lock's %q", got, fresh)
	}
	restore()
	// The record is live again (newer than the promotion), under its own key.
	if d := r.run(r.params(proto.PromotePlanned)); !d.OK {
		t.Fatalf("rerun = %q; want it finished", d.Error)
	}
	wantFinishedLocked(t, r)
}

// TestCheckResumeStoresNonceNotRequired: a promote that rule 1a lets through
// on a writable server (its record does not prove the opening) writes the key
// of the old master's lock into the record when the marker is a lock for this
// server, and never needs it: a marker for another server, nobody, none, or
// one that cannot be read leaves the key out and the promote goes on. A key the
// record has is kept, and an emergency request stores it too (spec 5.1: the
// key is stored whatever the mode, when the marker names this server).
func TestCheckResumeStoresNonceNotRequired(t *testing.T) {
	const (
		fresh = "00000000000000c3"
		held  = "00000000000000d4"
	)
	r := newUnprovedRig(t, proto.PromotePlanned, false)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	var marker atomic.Value
	var broken atomic.Bool
	overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) {
		markerIs(marker.Load().(mysql.PromoteMarker))(st)
		if broken.Load() {
			st.MarkerErr = errors.New("SHOW GRANTS: ditolak")
		}
	})
	crashAt(t, "before-finish")
	oldRecord := func(nonce string) {
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: r.at, Nonce: nonce}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		mode   string
		record func()
		marker func() mysql.PromoteMarker
		broken bool
		want   string
	}{
		{"no record, a lock for this server", proto.PromotePlanned, func() {}, func() mysql.PromoteMarker { return lockForMe(r.promoteRig, fresh) }, false, fresh},
		{"a record without a key, a lock for this server", proto.PromotePlanned, func() { oldRecord("") },
			func() mysql.PromoteMarker { return lockForMe(r.promoteRig, fresh) }, false, fresh},
		{"a record with a key keeps it", proto.PromotePlanned, func() { oldRecord(held) },
			func() mysql.PromoteMarker { return lockForMe(r.promoteRig, fresh) }, false, held},
		{"a lock for another server", proto.PromotePlanned, func() {}, lockForOther, false, ""},
		{"nobody", proto.PromotePlanned, func() {}, nobodyMarker, false, ""},
		{"no marker", proto.PromotePlanned, func() {}, func() mysql.PromoteMarker { return mysql.PromoteMarker{} }, false, ""},
		{"a marker that cannot be read", proto.PromotePlanned, func() {}, func() mysql.PromoteMarker { return lockForMe(r.promoteRig, fresh) }, true, ""},
		{"an emergency request", proto.PromoteEmergency, func() {}, func() mysql.PromoteMarker { return lockForMe(r.promoteRig, fresh) }, false, fresh},
	} {
		if err := os.Remove(filepath.Join(r.dir, mysql.PromotingFile)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		c.record()
		marker.Store(c.marker())
		broken.Store(c.broken)
		d := r.run(r.params(c.mode))
		if d.OK || !strings.Contains(d.Error, "crash at before-finish") {
			t.Errorf("%s: promote = ok %v, %q; want it to go on to the end (the crash before finishing)", c.name, d.OK, d.Error)
			continue
		}
		if got := r.record(t).Nonce; got != c.want {
			t.Errorf("%s: record key = %q; want %q", c.name, got, c.want)
		}
	}
}
