package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// Task C6c: a candidate that never opened writes holds a record of an earlier
// lock (key n) and the old master is locked again for it with a new key n2:
// the record moves to the new lock, or the run is refused with the text the
// first-opening rule gives for the same cause.

// P326 (job log, info). Argument: the old master.
const wantRekeyed = `catatan promote dari master lama %s berasal dari kunci promote sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan promote dilanjutkan sebagai promote baru`

// P338 (not in the spec): the used-key list took the old key, the record could not be rewritten. Argument: the cause.
const wantRekeyRecordWriteFailed = `catatan promote server ini tidak bisa dipindahkan ke kunci promote yang baru (%v); catatan itu tetap memuat kunci lama, yang sudah dicatat terpakai, dan promote ditolak. Jalankan promote terencana lagi dari halaman masternya; bila server ini ditahan, tekan "Start replika" di halaman replika server ini lebih dulu`

// P366 (not in the spec): the record was removed or re-keyed by someone else between the list write and the re-key.
const wantRekeyRecordChanged = `catatan promote server ini berubah selagi dipindahkan ke kunci promote yang baru (dihapus atau diganti oleh yang lain), dan kunci lamanya sudah dicatat terpakai; tidak ada yang ditulis ke catatan itu dan promote ditolak. Jalankan promote terencana lagi dari halaman masternya; bila server ini ditahan, tekan "Start replika" di halaman replika server ini lebih dulu`

const (
	rekeyOldNonce = "00000000000000a1" // n: the key of the earlier lock, in the record
	rekeyNewNonce = "00000000000000b2" // n2: the key of the lock the old master carries now
)

// rekeyEnv calls rekeyRecord directly, inside a job, on a real replica that
// is read-only, caught up, and holds a live record with key n.
type rekeyEnv struct {
	t *testing.T
	r *promoteRig
}

func newRekeyEnv(t *testing.T) *rekeyEnv {
	t.Helper()
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	return &rekeyEnv{t: t, r: r}
}

// state is a marked read of the old master naming marker m.
func (e *rekeyEnv) state(m mysql.PromoteMarker) mysql.PeerState {
	st := markedState(m)
	st.GTIDExecuted = gtidExecuted(e.t, e.r.mdb)
	return st
}

func (e *rekeyEnv) newLock() mysql.PromoteMarker { return lockForMe(e.r, rekeyNewNonce) }

func (e *rekeyEnv) rec() mysql.Promoting { return e.r.record(e.t) }

// call runs rekeyRecord in a job and returns its answer and the job's log.
func (e *rekeyEnv) call(st mysql.PeerState, rec mysql.Promoting) (rekeyed bool, err error, logs *jobEvents) {
	e.t.Helper()
	ev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, serr := runner.Start("rekey-test", func(j *jobs.Job) (any, error) {
		rekeyed, err = e.r.d.RekeyRecord(j, e.r.rdb, st, e.r.replicaServerID, rec, e.r.source)
		return nil, nil
	}); serr != nil {
		e.t.Fatal(serr)
	}
	select {
	case <-ev.done:
	case <-time.After(time.Minute):
		e.t.Fatal("job did not finish")
	}
	if err != nil {
		mysql.SkipIfLegacyRefused(e.t, err.Error())
	}
	return rekeyed, err, ev
}

// refuses checks one call is refused with want, nothing moved: the record and
// the used-key list are as they were, nothing logged.
func (e *rekeyEnv) refuses(st mysql.PeerState, want string) {
	e.t.Helper()
	record, list := pinFile(e.t, e.r.dir, mysql.PromotingFile), pinFile(e.t, e.r.dir, mysql.UsedNoncesFile)
	rekeyed, err, ev := e.call(st, e.rec())
	if rekeyed || err == nil || err.Error() != want {
		e.t.Fatalf("rekeyRecord = %v, %v\nwant the refusal %q", rekeyed, err, want)
	}
	if got := pinFile(e.t, e.r.dir, mysql.PromotingFile); got != record {
		e.t.Errorf("promote record %q, before %q", got, record)
	}
	if got := pinFile(e.t, e.r.dir, mysql.UsedNoncesFile); got != list {
		e.t.Errorf("used-key list %q, before %q", got, list)
	}
	if ev.logged("dipindah ke kunci promote yang baru") {
		e.t.Error("P326 logged for a refused re-key")
	}
	if strings.Contains(err.Error(), "bukan server ini") || strings.Contains(err.Error(), "dikunci untuk promote ke server lain") {
		e.t.Errorf("P304 appeared: %q", err)
	}
}

// rekeyCell is one refusal of the re-key: the state it sets up (on the
// environment, whose record holds key n) and the old master's read.
type rekeyCell struct {
	name  string
	setup func(e *rekeyEnv) (st mysql.PeerState, want string)
}

var rekeyCells = []rekeyCell{
	{"old master unreadable", func(e *rekeyEnv) (mysql.PeerState, string) {
		const cause = "10.0.0.1:3306: connection refused"
		return mysql.PeerState{Err: cause}, fmt.Sprintf(wantMarkerUnreadFirst, e.r.source, cause)
	}},
	{"marker unreadable", func(e *rekeyEnv) (mysql.PeerState, string) {
		st := e.state(e.newLock())
		st.MarkerErr = errors.New("SHOW GRANTS: ditolak")
		return st, fmt.Sprintf(wantMarkerUnreadFirst, e.r.source, "SHOW GRANTS: ditolak")
	}},
	{"new key already used", func(e *rekeyEnv) (mysql.PeerState, string) {
		writeRaw(e.t, e.r.dir, mysql.UsedNoncesFile, rekeyNewNonce+"\n")
		return e.state(e.newLock()), fmt.Sprintf(wantNonceUsed, e.r.source)
	}},
	{"used-key list unreadable", func(e *rekeyEnv) (mysql.PeerState, string) {
		writeRaw(e.t, e.r.dir, mysql.UsedNoncesFile, "bukan-nomor\n")
		_, err := e.r.d.Pins().NonceUsed(rekeyNewNonce)
		return e.state(e.newLock()), fmt.Sprintf(wantUsedListUnread, filepath.Join(e.r.dir, mysql.UsedNoncesFile), err)
	}},
	{"start time changed", func(e *rekeyEnv) (mysql.PeerState, string) {
		st := e.state(e.newLock())
		st.InitFile, st.BootEpoch = ruleStartLock, ruleBootAt+3600
		return st, fmt.Sprintf(wantBootChanged, e.r.source)
	}},
}

// rekeyOwnCell holds the transaction of the candidate's own; it changes the
// replica, so it runs last on its environment.
func rekeyOwnCell(e *rekeyEnv) (mysql.PeerState, string) {
	execAll(e.t, e.r.rdb, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF", "INSERT INTO toko.t VALUES (700)",
		"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	st := e.state(e.newLock())
	return st, fmt.Sprintf(wantMasterInFactMarker, e.r.source, ownOf(e.t, e.r), descrSelf)
}

func runRekeyCell(t *testing.T, name string) {
	t.Helper()
	for _, c := range rekeyCells {
		if c.name == name {
			e := newRekeyEnv(t)
			st, want := c.setup(e)
			e.refuses(st, want)
			return
		}
	}
	t.Fatalf("no cell %q", name)
}

// TestRekeyRefusedOldMasterUnreadable: an old master that cannot be read gives
// no re-key; P307, never P304.
func TestRekeyRefusedOldMasterUnreadable(t *testing.T) { runRekeyCell(t, "old master unreadable") }

// TestRekeyRefusedMarkerUnreadable: a marker that cannot be read gives P307.
func TestRekeyRefusedMarkerUnreadable(t *testing.T) { runRekeyCell(t, "marker unreadable") }

// TestRekeyRefusedUsedN2: a new key this server used before is P319.
func TestRekeyRefusedUsedN2(t *testing.T) { runRekeyCell(t, "new key already used") }

// TestRekeyRefusedStartTime: the old master started again with the start lock
// after the marker was written is P321.
func TestRekeyRefusedStartTime(t *testing.T) { runRekeyCell(t, "start time changed") }

// TestRekeyNeverShowsP304: every refusal cell of the re-key, on one rig, never
// reads as P304 (refuses checks it) and never moves anything.
func TestRekeyNeverShowsP304(t *testing.T) {
	e := newRekeyEnv(t)
	for _, c := range rekeyCells {
		t.Run(c.name, func(t *testing.T) {
			e.t = t
			e.r.t = t
			// Every cell starts from the same state: key n in the record, no list.
			writeRaw(t, e.r.dir, mysql.UsedNoncesFile, "")
			st, want := c.setup(e)
			e.refuses(st, want)
		})
	}
	t.Run("own transactions", func(t *testing.T) {
		e.t, e.r.t = t, t
		writeRaw(t, e.r.dir, mysql.UsedNoncesFile, "")
		st, want := rekeyOwnCell(e)
		e.refuses(st, want)
	})
}

// TestRekeyNotApplicableStates: the re-key is for a record with a key and a
// lock for this server with another key, nothing else. In every other state it
// answers "not applicable" and touches nothing: the rule of the state decides.
func TestRekeyNotApplicableStates(t *testing.T) {
	e := newRekeyEnv(t)
	noKey := e.rec()
	noKey.Nonce = ""
	for _, c := range []struct {
		name string
		st   mysql.PeerState
		rec  mysql.Promoting
	}{
		{"record without a key, lock for me", e.state(e.newLock()), noKey},
		{"the record's own key", e.state(lockForMe(e.r, rekeyOldNonce)), e.rec()},
		{"nobody", e.state(nobodyMarker()), e.rec()},
		{"no marker", e.state(mysql.PromoteMarker{}), e.rec()},
		{"lock for another server", e.state(lockForOther()), e.rec()},
	} {
		t.Run(c.name, func(t *testing.T) {
			record, list := pinFile(t, e.r.dir, mysql.PromotingFile), pinFile(t, e.r.dir, mysql.UsedNoncesFile)
			rekeyed, err, ev := e.call(c.st, c.rec)
			if rekeyed || err != nil {
				t.Fatalf("rekeyRecord = %v, %v; want not applicable", rekeyed, err)
			}
			if got := pinFile(t, e.r.dir, mysql.PromotingFile); got != record {
				t.Errorf("promote record %q, before %q", got, record)
			}
			if got := pinFile(t, e.r.dir, mysql.UsedNoncesFile); got != list {
				t.Errorf("used-key list %q, before %q", got, list)
			}
			if ev.logged("dipindah ke kunci promote yang baru") {
				t.Error("P326 logged")
			}
		})
	}
}

// TestRekeyFlagsNotBothOnDoesNothing: the re-key's own read of the flags finds
// them not both ON: it moves nothing and says which flags it saw.
func TestRekeyFlagsNotBothOnDoesNothing(t *testing.T) {
	e := newRekeyEnv(t)
	for _, c := range []struct {
		name    string
		ro, sro bool
	}{{"apps only", true, false}, {"writable", false, false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(mysql.SetRekeyFlags(func(context.Context, *sql.DB) (bool, bool, error) { return c.ro, c.sro, nil }))
			record, list := pinFile(t, e.r.dir, mysql.PromotingFile), pinFile(t, e.r.dir, mysql.UsedNoncesFile)
			rekeyed, err, _ := e.call(e.state(e.newLock()), e.rec())
			if ro, sro, ok := mysql.RekeyFlagsMoved(err); rekeyed || !ok || ro != c.ro || sro != c.sro {
				t.Fatalf("rekeyRecord = %v, %v; want the flags answer %v/%v", rekeyed, err, c.ro, c.sro)
			}
			if pinFile(t, e.r.dir, mysql.PromotingFile) != record || pinFile(t, e.r.dir, mysql.UsedNoncesFile) != list {
				t.Error("the record or the list moved")
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		t.Cleanup(mysql.SetRekeyFlags(func(context.Context, *sql.DB) (bool, bool, error) { return false, false, errors.New("koneksi putus") }))
		record := pinFile(t, e.r.dir, mysql.PromotingFile)
		rekeyed, err, _ := e.call(e.state(e.newLock()), e.rec())
		if _, _, moved := mysql.RekeyFlagsMoved(err); rekeyed || err == nil || moved || !strings.Contains(err.Error(), "koneksi putus") {
			t.Fatalf("rekeyRecord = %v, %v; want the read error, never a flags answer", rekeyed, err)
		}
		if pinFile(t, e.r.dir, mysql.PromotingFile) != record {
			t.Error("the record moved")
		}
	})
}

// usedList is the used-key list as the lines it holds.
func usedList(t *testing.T, r *promoteRig) []string {
	t.Helper()
	return strings.Fields(pinFile(t, r.dir, mysql.UsedNoncesFile))
}

// TestRekeyNeverOpenedCandidate: the record of key n, the old master locked
// again for this server with key n2: n goes into the used-key list before the
// record is rewritten, P326 is logged, and the run finishes as a new promote.
func TestRekeyNeverOpenedCandidate(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	everyRead(t, lockForMe(r, rekeyNewNonce))
	var atWrite struct {
		seen   bool
		list   []string
		record string
	}
	t.Cleanup(mysql.SetWritePromotingFile(func(path string, v any) error {
		if !atWrite.seen {
			atWrite.seen, atWrite.list, atWrite.record = true, usedList(t, r), pinFile(t, r.dir, mysql.PromotingFile)
		}
		return mysql.WriteJSON(path, v)
	}))
	d := r.run(r.params(proto.PromotePlanned))
	r.wantPromoted(promoteResult(t, d), proto.PromotePlanned)
	if !atWrite.seen || len(atWrite.list) != 1 || atWrite.list[0] != rekeyOldNonce || !strings.Contains(atWrite.record, rekeyOldNonce) {
		t.Errorf("at the first record write: list %v, record %s; want n in the list and the record still n", atWrite.list, atWrite.record)
	}
	if !r.ev.loggedLine(fmt.Sprintf(wantRekeyed, r.source)) {
		t.Errorf("P326 not logged: %q", r.ev.logs)
	}
	got := usedList(t, r)
	if len(got) != 2 || got[0] != rekeyOldNonce || got[1] != rekeyNewNonce {
		t.Errorf("used-key list %v; want n then n2 (n2 spent when the promote ends)", got)
	}
}

// TestRekeyRefusedWithOwnWrites: a server with transactions of its own never
// passes the re-key: P308, the record and the list as they were.
func TestRekeyRefusedWithOwnWrites(t *testing.T) {
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	r.liveRecord(t, rekeyOldNonce)
	everyRead(t, lockForMe(r, rekeyNewNonce))
	record, list := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.UsedNoncesFile)
	d := r.runExpired()
	want := fmt.Sprintf(wantMasterInFactMarker, r.source, ownOf(t, r), descrSelf)
	if d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	if pinFile(t, r.dir, mysql.PromotingFile) != record || pinFile(t, r.dir, mysql.UsedNoncesFile) != list {
		t.Error("the record or the list moved")
	}
	if r.ev.logged("dipindah ke kunci promote yang baru") {
		t.Error("P326 logged")
	}
}

// TestRekeyFlagsAppsOnlyLockedRefuses: the re-key's own read finds read_only
// ON with super_read_only OFF: nothing moves and the call is refused as step 1
// refuses that state.
func TestRekeyFlagsAppsOnlyLockedRefuses(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	everyRead(t, lockForMe(r, rekeyNewNonce))
	t.Cleanup(mysql.SetRekeyFlags(func(context.Context, *sql.DB) (bool, bool, error) { return true, false, nil }))
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	list := pinFile(t, r.dir, mysql.UsedNoncesFile)
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK || d.Error != mysql.TextPromoteAppsLocked {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, mysql.TextPromoteAppsLocked)
	}
	wantUntouched(t, r, flags, record, repl)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != list {
		t.Errorf("used-key list %q, before %q", got, list)
	}
}

// TestRekeyFlagsWritableTakesResumePath: the re-key's own read finds the
// server writable: nothing moves and the call goes the way step 1 sends a
// writable server, to checkResume and rule 1a with its own text (the record
// is older than an hour and unmarked, so the proof is the old master's, which
// reads writable on the second read).
func TestRekeyFlagsWritableTakesResumePath(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
		At: time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second), Nonce: rekeyOldNonce}); err != nil {
		t.Fatal(err)
	}
	overlayMarked(t, func(_ string, n int, st *mysql.PeerState) {
		markerIs(lockForMe(r, rekeyNewNonce))(st)
		if n > 1 && st.Reachable {
			st.ReadOnly, st.SuperReadOnly = false, false
		}
	})
	t.Cleanup(mysql.SetRekeyFlags(func(context.Context, *sql.DB) (bool, bool, error) { return false, false, nil }))
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	list := pinFile(t, r.dir, mysql.UsedNoncesFile)
	d := r.run(r.params(proto.PromotePlanned))
	for _, part := range []string{"server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari " + r.source,
		"master lama itu terbaca bisa ditulis; promote tidak dilanjutkan dan tidak ada yang diubah"} {
		if d.OK || !strings.Contains(d.Error, part) {
			t.Fatalf("promote = ok %v, %q\nwant it to hold %q (rule 1a's own text)", d.OK, d.Error, part)
		}
	}
	if strings.Contains(d.Error, mysql.TextPromoteAppsLocked) || strings.Contains(d.Error, "bukan kunci yang dipakai catatan") {
		t.Errorf("another path's text: %q", d.Error)
	}
	wantUntouched(t, r, flags, record, repl)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != list {
		t.Errorf("used-key list %q, before %q", got, list)
	}
}

// TestRekeyWriteFailureKeepsRecord: either write failing refuses with its
// error and the old record stays. A list that cannot take n changes nothing; a
// record that cannot be rewritten leaves n in the list and the record at n, and
// the same run repeated finishes.
func TestRekeyWriteFailureKeepsRecord(t *testing.T) {
	t.Run("list write fails", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.liveRecord(t, rekeyOldNonce)
		everyRead(t, lockForMe(r, rekeyNewNonce))
		restore := mysql.SetUsedNoncesWriteHook(func(string, string) error { return errors.New("disk penuh") })
		t.Cleanup(restore)
		record, flags, repl := pinFile(t, r.dir, mysql.PromotingFile), readFlags(t, r.replica), replState(t, r.rdb)
		d := r.run(r.params(proto.PromotePlanned))
		if d.OK || !strings.Contains(d.Error, "disk penuh") || !strings.HasSuffix(d.Error, "; promote ditolak dan tidak ada yang diubah") {
			t.Fatalf("promote = ok %v, %q; want the list's error", d.OK, d.Error)
		}
		wantUntouched(t, r, flags, record, repl)
		if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != "" {
			t.Errorf("used-key list %q; want none", got)
		}
		restore()
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	})
	t.Run("record write fails", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.liveRecord(t, rekeyOldNonce)
		everyRead(t, lockForMe(r, rekeyNewNonce))
		restore := mysql.SetWritePromotingFile(func(string, any) error { return errors.New("disk penuh") })
		t.Cleanup(restore)
		record, flags, repl := pinFile(t, r.dir, mysql.PromotingFile), readFlags(t, r.replica), replState(t, r.rdb)
		d := r.run(r.params(proto.PromotePlanned))
		if want := fmt.Sprintf(wantRekeyRecordWriteFailed, errors.New("disk penuh")); d.OK || !strings.Contains(d.Error, want) {
			t.Fatalf("promote = ok %v, %q\nwant it to hold %q", d.OK, d.Error, want)
		}
		wantUntouched(t, r, flags, record, repl)
		if got := usedList(t, r); len(got) != 1 || got[0] != rekeyOldNonce {
			t.Errorf("used-key list %v; want n only", got)
		}
		restore()
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	})
}

// TestRekeyRecordChangedMeanwhile: the record is removed, or given another key,
// between the list write and RekeyPromoting: P366 (not P338, which says the
// record still holds the old key), and nothing is written to the record.
func TestRekeyRecordChangedMeanwhile(t *testing.T) {
	const otherNonce = "00000000000000e5"
	for _, c := range []struct {
		name   string
		change func(t *testing.T, r *promoteRig)
	}{
		{"record removed", func(t *testing.T, r *promoteRig) {
			if err := os.Remove(filepath.Join(r.dir, mysql.PromotingFile)); err != nil {
				t.Error(err)
			}
		}},
		{"record given another key", func(t *testing.T, r *promoteRig) {
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: time.Now().UTC().Truncate(time.Second), Nonce: otherNonce}); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			r.liveRecord(t, rekeyOldNonce)
			everyRead(t, lockForMe(r, rekeyNewNonce))
			restore := mysql.SetPromoteCrash(func(s string) {
				if s == "rekey-after-list" {
					c.change(t, r)
				}
			})
			t.Cleanup(restore)
			d := r.run(r.params(proto.PromotePlanned))
			if d.OK || d.Error != wantRekeyRecordChanged {
				t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, wantRekeyRecordChanged)
			}
			if got, ok, _ := r.d.Pins().ReadPromoting(); ok && got.Nonce != otherNonce {
				t.Errorf("record = %+v; want it untouched by the re-key", got)
			}
		})
	}
}

// TestRekeyCrashBetweenWrites: the agent dies after n went into the used-key
// list and before the record was rewritten. The state is the one a failed
// record write leaves: the record still holds n, n is in the list, nothing
// else changed. The same lock, run again, moves the record (the list already
// holds n) and finishes. A lock set for another candidate, or opened, gives
// the refusal it gave before the re-key existed; n in the list is no obstacle
// because the finishing rule never reads the list. A third lock moves the
// record again.
func TestRekeyCrashBetweenWrites(t *testing.T) {
	const thirdNonce = "00000000000000c3"
	crashed := func(t *testing.T) (r *promoteRig, set func(mysql.PromoteMarker)) {
		r = newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		r.liveRecord(t, rekeyOldNonce)
		var marker atomic.Value
		marker.Store(lockForMe(r, rekeyNewNonce))
		overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) { markerIs(marker.Load().(mysql.PromoteMarker))(st) })
		flags, repl := readFlags(t, r.replica), replState(t, r.rdb)
		stop := crashAt(t, "rekey-after-list")
		d := r.run(r.params(proto.PromotePlanned))
		stop()
		if d.OK || !strings.Contains(d.Error, "crash at rekey-after-list") {
			t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
		}
		if got := r.record(t).Nonce; got != rekeyOldNonce {
			t.Fatalf("record key after the crash = %q; want n", got)
		}
		if got := usedList(t, r); len(got) != 1 || got[0] != rekeyOldNonce {
			t.Fatalf("used-key list after the crash %v; want n", got)
		}
		if readFlags(t, r.replica) != flags || replStateAfterStart(t, r.rdb, repl) != repl {
			t.Error("the crash left the flags or replication changed")
		}
		return r, func(m mysql.PromoteMarker) { marker.Store(m) }
	}
	t.Run("the same lock again finishes", func(t *testing.T) {
		r, _ := crashed(t)
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
		if !r.ev.loggedLine(fmt.Sprintf(wantRekeyed, r.source)) {
			t.Errorf("P326 not logged on the rerun: %q", r.ev.logs)
		}
		if got := usedList(t, r); len(got) != 2 || got[0] != rekeyOldNonce || got[1] != rekeyNewNonce {
			t.Errorf("used-key list %v; want n then n2", got)
		}
	})
	t.Run("a third lock moves the record again", func(t *testing.T) {
		r, set := crashed(t)
		set(lockForMe(r, thirdNonce))
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
		if got := usedList(t, r); len(got) != 2 || got[0] != rekeyOldNonce || got[1] != thirdNonce {
			t.Errorf("used-key list %v; want n then the third key", got)
		}
	})
	for _, c := range []struct {
		name   string
		marker func(r *promoteRig) mysql.PromoteMarker
		want   func(r *promoteRig) string
	}{
		{"the lock opened meanwhile: P324", func(*promoteRig) mysql.PromoteMarker { return nobodyMarker() },
			func(r *promoteRig) string { return fmt.Sprintf(wantMarkerNobody, r.source) }},
		{"locked for another candidate: P304", func(*promoteRig) mysql.PromoteMarker { return lockForOther() },
			func(r *promoteRig) string { return fmt.Sprintf(wantMarkerOther, r.source, descrOther) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, set := crashed(t)
			set(c.marker(r))
			flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
			d := r.run(r.params(proto.PromotePlanned))
			if d.OK || d.Error != c.want(r) {
				t.Fatalf("rerun = ok %v, %q\nwant %q", d.OK, d.Error, c.want(r))
			}
			wantUntouched(t, r, flags, record, repl)
			if got := usedList(t, r); len(got) != 1 || got[0] != rekeyOldNonce {
				t.Errorf("used-key list %v; want n only", got)
			}
		})
	}
}

// TestReplayOldLockNoRekey: the old master still carries the lock of the record
// (key n): the finishing rule takes it as before, nothing is moved, whether or
// not n is in the used-key list already (a crash between the re-key's writes
// leaves it there).
func TestReplayOldLockNoRekey(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprintf("n in the list: %v", listed), func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			r.liveRecord(t, rekeyOldNonce)
			if listed {
				writeRaw(t, r.dir, mysql.UsedNoncesFile, rekeyOldNonce+"\n")
			}
			everyRead(t, lockForMe(r, rekeyOldNonce))
			r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
			if r.ev.logged("dipindah ke kunci promote yang baru") {
				t.Error("P326 logged for a lock that names the record's own key")
			}
			if got := usedList(t, r); len(got) != 1 || got[0] != rekeyOldNonce {
				t.Errorf("used-key list %v; want n only", got)
			}
		})
	}
}

// TestMarkerOtherKeyRecordWithoutKey (R200): a live record without a key (an
// emergency record, or an older agent's) beside a lock for this server is not
// moved: P337, whose way out is real. The refusal changes nothing; the guard
// holds the replica; "Start replika" (mysql.startReplica with the master's
// account) clears the record; the planned promote run again opens writes.
func TestMarkerOtherKeyRecordWithoutKey(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, "")
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	d := r.run(r.params(proto.PromotePlanned))
	if want := fmt.Sprintf(wantMarkerOtherKey, r.source); d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	wantUntouched(t, r, flags, record, repl)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != "" {
		t.Errorf("used-key list %q; want none", got)
	}
	// What the guard writes on its next round: both flags ON and a promote
	// record on a replica pin.
	if written, err := r.d.Pins().WriteFoundHold(r.record(t), time.Now()); err != nil || !written {
		t.Fatalf("hold = %v, %v", written, err)
	}
	src := &proto.PeerCred{Host: "127.0.0.1", Port: r.master.Port, User: "dbpanel_cek", Password: replPassword}
	rs := decode[proto.ReplicaStatus](t, r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: src}))
	if !rs.HoldReleased {
		t.Fatalf("Start replika did not release the hold: %+v", rs)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Errorf("promote record left after Start replika: %s", got)
	}
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
}

// lockWithStartLock makes every read of the old master show the start lock in
// force and a MySQL start time that is not the marker's.
func startedAgain(st *mysql.PeerState) {
	st.InitFile, st.BootEpoch = ruleStartLock, ruleBootAt+3600
}

// TestRekeyBehindNotRekeyed (R202): a candidate that lacks a transaction of
// the old master is not re-keyed: nothing moves, no P326, and the run is
// refused with P337, whose way out (Start replika, then promote again) is the
// right one for a held replica that can never catch up by waiting.
func TestRekeyBehindNotRekeyed(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.rdb, "STOP REPLICA")
	execAll(t, r.mdb, "INSERT INTO toko.t VALUES (801)", "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	everyRead(t, lockForMe(r, rekeyNewNonce))
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	d := r.run(r.params(proto.PromotePlanned))
	if want := fmt.Sprintf(wantMarkerOtherKey, r.source); d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	wantUntouched(t, r, flags, record, repl)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != "" {
		t.Errorf("used-key list %q; want none", got)
	}
	if r.ev.logged("dipindah ke kunci promote yang baru") {
		t.Error("P326 logged")
	}
}

// TestRekeyLastReadStartTime (R201 a): the old master's MySQL starts again with
// the start lock between the first read and the last read of a re-keyed run:
// the last read refuses with P321's last-read form (P370), nothing is opened,
// and the replica is as restore leaves it.
func TestRekeyLastReadStartTime(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		markerIs(lockForMe(r, rekeyNewNonce))(st)
		if sign != "" {
			startedAgain(st)
		}
	})
	d := r.run(r.params(proto.PromotePlanned))
	r.wantFailed(d, "")
	if want := fmt.Sprintf(wantBootChangedLast, r.source); d.Error != want {
		t.Fatalf("promote error %q\nwant P370 %q", d.Error, want)
	}
	if got := r.ev.logged("dipindah ke kunci promote yang baru"); !got {
		t.Error("the re-key did not happen before the last read")
	}
	if readFlags(t, r.replica).running() != (runFlags{RO: true, SRO: true}) {
		t.Errorf("writes opened: %s", readFlags(t, r.replica))
	}
}

// TestRekeyedRecordKeepsStrictRuleInLaterRuns (R201 b): the record the re-key
// wrote carries a mark until the opening record replaces it; a later run with
// the same lock applies the start-time condition (P321); the same record
// without the mark does not (the finishing rule); and the honest run with the
// mark finishes.
func TestRekeyedRecordKeepsStrictRuleInLaterRuns(t *testing.T) {
	setup := func(t *testing.T, marked bool, again bool) *promoteRig {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
			At: time.Now().UTC().Truncate(time.Second), Nonce: rekeyNewNonce, Rekeyed: marked}); err != nil {
			t.Fatal(err)
		}
		writeRaw(t, r.dir, mysql.UsedNoncesFile, rekeyOldNonce+"\n")
		overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) {
			markerIs(lockForMe(r, rekeyNewNonce))(st)
			if again {
				startedAgain(st)
			}
		})
		return r
	}
	t.Run("marked, started again: P321", func(t *testing.T) {
		r := setup(t, true, true)
		flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
		d := r.run(r.params(proto.PromotePlanned))
		if want := fmt.Sprintf(wantBootChanged, r.source); d.OK || d.Error != want {
			t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
		}
		wantUntouched(t, r, flags, record, repl)
	})
	t.Run("marked, nothing changed: finishes", func(t *testing.T) {
		r := setup(t, true, false)
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	})
	t.Run("without the mark, started again: the finishing rule", func(t *testing.T) {
		r := setup(t, false, true)
		r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	})
}

// TestRekeyedRecordBootChangedAtLastReadP370: the re-keyed record passes the
// first read (nothing changed), and the old master started again with the
// start lock before the last read: the last read refuses with P321's
// last-read form (P370), which ends "promote dibatalkan".
func TestRekeyedRecordBootChangedAtLastReadP370(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
		At: time.Now().UTC().Truncate(time.Second), Nonce: rekeyNewNonce, Rekeyed: true}); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, r.dir, mysql.UsedNoncesFile, rekeyOldNonce+"\n")
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		markerIs(lockForMe(r, rekeyNewNonce))(st)
		if sign != "" {
			startedAgain(st)
		}
	})
	flags, repl := readFlags(t, r.replica), replState(t, r.rdb)
	d := r.run(r.params(proto.PromotePlanned))
	if want := fmt.Sprintf(wantBootChangedLast, r.source); d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	// A refusal at the last read puts back what the run did, the record
	// included (as the other last-read refusals).
	wantUntouched(t, r, flags, "", repl)
}

// TestRekeyMarkClearedByOpeningRecord: the re-key marks the record; the record
// written right before the opening statement does not carry the mark, so a run
// after a crash there is under the finishing rule again: no P319 for the
// record's own key n2, and no P321 because of the mark.
func TestRekeyMarkClearedByOpeningRecord(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	var marker atomic.Value
	marker.Store(lockForMe(r, rekeyNewNonce))
	var again atomic.Bool
	overlayMarked(t, func(_ string, _ int, st *mysql.PeerState) {
		markerIs(marker.Load().(mysql.PromoteMarker))(st)
		if again.Load() {
			startedAgain(st)
		}
	})
	var atFirstWrite string
	restoreW := mysql.SetWritePromotingFile(func(path string, v any) error {
		if atFirstWrite == "" {
			atFirstWrite = pinFile(t, r.dir, mysql.PromotingFile)
		}
		return mysql.WriteJSON(path, v)
	})
	stop := crashAt(t, "before-open")
	if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	restoreW()
	if !strings.Contains(atFirstWrite, `"nonce":"`+rekeyOldNonce) {
		t.Errorf("record before the opening write: %s; want the old key (the re-key wrote it first)", atFirstWrite)
	}
	rec := r.record(t)
	if rec.Rekeyed || rec.Nonce != rekeyNewNonce {
		t.Errorf("record after the opening write = %+v; want key n2 and no mark", rec)
	}
	again.Store(true)
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	if r.ev.logged("kunci yang sudah dipakai") {
		t.Error("P319 on the rerun")
	}
}

// TestRekeyMarkSetByRekey: the record the re-key leaves carries the mark.
func TestRekeyMarkSetByRekey(t *testing.T) {
	e := newRekeyEnv(t)
	rekeyed, err, _ := e.call(e.state(e.newLock()), e.rec())
	if !rekeyed || err != nil {
		t.Fatalf("rekeyRecord = %v, %v", rekeyed, err)
	}
	if rec := e.rec(); !rec.Rekeyed || rec.Nonce != rekeyNewNonce {
		t.Errorf("record = %+v; want key n2 and the mark", rec)
	}
}

// TestRekeyMarkMalformedIsNeverNotSet: a mark that is not a boolean makes the
// record unreadable, so the run is refused, never run as if the mark were
// absent.
func TestRekeyMarkMalformedIsNeverNotSet(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	writeRaw(t, r.dir, mysql.PromotingFile, fmt.Sprintf(`{"mode":"planned","old_source":%q,"at":"2026-12-11T00:00:00Z","nonce":%q,"rekeyed":"ya"}`,
		r.source, rekeyNewNonce))
	if _, _, err := r.d.Pins().ReadPromoting(); err == nil {
		t.Fatal("a malformed mark reads as a record")
	}
	flags, record, repl := readFlags(t, r.replica), pinFile(t, r.dir, mysql.PromotingFile), replState(t, r.rdb)
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK || !strings.Contains(d.Error, "catatan promote di server ini tidak bisa dibaca") {
		t.Fatalf("promote = ok %v, %q; want the unreadable-record refusal", d.OK, d.Error)
	}
	wantUntouched(t, r, flags, record, repl)
}
