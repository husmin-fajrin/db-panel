package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task C4b: clearing a promote record that cannot be read, or whose nonce
// cannot be listed.

// The texts, copied here so a change of wording in the code fails a test.
const (
	wantP328 = `promote ke server ini sudah tuntas dan server ini sudah master yang bisa ditulis, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"`
	// P365 is P328 without the claim that the server can be written.
	wantP365 = `promote ke server ini sudah tuntas dan server ini sudah master, tetapi sekarang belum terbukti bisa ditulis (read_only atau super_read_only menyala, atau tidak terbaca). Catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"`
	wantP329 = `Peran server ini sudah master, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), jadi catatan itu dan catatan tahan dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu jalankan lagi: sudo dbpanel agent set-role master`
	wantP334 = `Data server ini sudah disalin ulang, tetapi catatan promote lama di server ini (berkas %s) tidak bisa dibaca (%v), jadi server ini tetap dipin karantina dan catatan itu dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu, atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai ("Bangun ulang sebagai replika" atau "Resync ulang")`
)

const garbageRecord = "{ini bukan catatan"

// markedAs is a readable marked read of an old master that carries m.
func markedAs(m mysql.PromoteMarker) mysql.PeerState {
	return mysql.PeerState{Reachable: true, MarkerUser: "dbpanel_repl@%", MarkerA: m, MarkerC: m}
}

func lockFor(uuid, nonce string) mysql.PromoteMarker {
	return mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: strings.ReplaceAll(uuid, "-", ""), Nonce: nonce, Boot: 1}
}

// markedReads fakes the marked read of the old master, counts it and keeps
// the credentials it was asked with.
type markedReads struct {
	mu    sync.Mutex
	state mysql.PeerState
	calls int
	cred  proto.PeerCred
}

func (m *markedReads) set(st mysql.PeerState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = st
}

func (m *markedReads) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// fakeMarked fakes the marked read that clearAfterPromote makes of the old
// master: only while r's promote record cannot be read (the state that read
// is for). Every other marked read of the run, the planned run's own reads of
// the old master, is the one in force before (the rig's default marker).
func fakeMarked(t *testing.T, r *promoteRig, st mysql.PeerState) *markedReads {
	t.Helper()
	m := &markedReads{state: st}
	passOn := mysql.CurrentReadPeerMarked()
	t.Cleanup(mysql.SetReadPeerMarked(func(ctx context.Context, c proto.PeerCred, d time.Duration, sign string) mysql.PeerState {
		if _, _, err := r.d.Pins().ReadPromoting(); err == nil {
			return passOn(ctx, c, d, sign)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.calls++
		m.cred = c
		return m.state
	}))
	return m
}

// lockedRig is a promote rig whose old master is locked, as a planned
// promote needs it.
func lockedRig(t *testing.T) *promoteRig {
	t.Helper()
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	return r
}

// leaveUnreadable makes the promote record unreadable (garbage) and writes a
// hold record, right before finishPromote.
func (r *promoteRig) leaveUnreadable(t *testing.T) {
	t.Helper()
	t.Cleanup(mysql.SetPromoteStageHook(func(stage string) {
		if stage != "before-finish" {
			return
		}
		r.unreadable(t)
	}))
}

// unreadable puts a hold record and an unreadable promote record on file.
func (r *promoteRig) unreadable(t *testing.T) {
	t.Helper()
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Error(err)
	}
	writeRaw(t, r.dir, mysql.PromotingFile, garbageRecord)
}

// unreadableOld is unreadable with the record written an hour ago: it pairs
// with a promoted record made now.
func (r *promoteRig) unreadableOld(t *testing.T) {
	t.Helper()
	r.unreadable(t)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.dir, mysql.PromotingFile), old, old); err != nil {
		t.Fatal(err)
	}
}

// again is p marked as the repeat of the same promotion (the panel's
// "Ulangi dari tahap ini").
func (r *promoteRig) again() proto.PromoteParams {
	p := r.params(proto.PromotePlanned)
	p.NotBefore = time.Now().Add(-time.Hour)
	return p
}

func (r *promoteRig) wantP328(t *testing.T, errText, reason string) {
	t.Helper()
	path := filepath.Join(r.dir, mysql.PromotingFile)
	cause := ""
	if _, _, err := r.d.Pins().ReadPromoting(); err != nil {
		cause = stripPath(err.Error(), path)
	}
	want := fmt.Sprintf(wantP328, path, cause, r.source, reason)
	if errText != want {
		t.Errorf("error =\n%q\nwant\n%q", errText, want)
	}
}

func (r *promoteRig) wantFilesUnchanged(t *testing.T) {
	t.Helper()
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != garbageRecord {
		t.Errorf("promote record = %q; want it left as it was", got)
	}
	if got := pinFile(t, r.dir, mysql.HoldFile); got == "" {
		t.Error("hold record removed")
	}
}

func (r *promoteRig) wantCleared(t *testing.T) {
	t.Helper()
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("promote record %q, hold %q; want both gone", pr, h)
	}
}

// TestFinishPromoteListUnreadableP327ThenRepeatClears: a used-nonce list that
// cannot be read ends the promote with P327 and removes nothing; with the
// list repaired the repeated promote answers from the record and clears.
func TestFinishPromoteListUnreadableP327ThenRepeatClears(t *testing.T) {
	r := lockedRig(t)
	t.Cleanup(mysql.SetPromoteStageHook(func(stage string) {
		if stage != "before-finish" {
			return
		}
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
			At: time.Now().UTC().Truncate(time.Second), Nonce: nonceA}); err != nil {
			t.Error(err)
		}
		if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
			t.Error(err)
		}
		writeRaw(t, r.dir, mysql.UsedNoncesFile, "rusak\n")
	}))
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK || !strings.Contains(d.Error, "daftar nomor kunci promote yang sudah terpakai di server ini (berkas "+
		filepath.Join(r.dir, mysql.UsedNoncesFile)+") tidak terbaca") {
		t.Fatalf("promote = ok %v, %q; want P327", d.OK, d.Error)
	}
	if _, ok, err := r.d.Pins().ReadPromoting(); err != nil || !ok {
		t.Errorf("record after P327 = %v, %v; want it kept", ok, err)
	}
	if pinFile(t, r.dir, mysql.HoldFile) == "" {
		t.Error("hold removed with the list unreadable")
	}
	if err := os.Remove(filepath.Join(r.dir, mysql.UsedNoncesFile)); err != nil {
		t.Fatal(err)
	}
	res := promoteResult(t, r.run(r.again()))
	if !res.Resumed {
		t.Errorf("repeat = %+v; want the answer from the record", res)
	}
	r.wantCleared(t)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != nonceA {
		t.Errorf("used list = %q; want the record's nonce", got)
	}
}

// TestFinishPromoteRecordUnreadableSpendsMarkerNonce: the old master's marker
// names this server with a nonce: the nonce is listed, then both records go.
func TestFinishPromoteRecordUnreadableSpendsMarkerNonce(t *testing.T) {
	r := lockedRig(t)
	r.leaveUnreadable(t)
	fm := fakeMarked(t, r, markedAs(lockFor(r.replicaServerID, nonceA)))
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	r.wantPromoted(res, proto.PromotePlanned)
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != nonceA {
		t.Errorf("used list = %q; want the marker's nonce", got)
	}
	r.wantCleared(t)
	if fm.count() != 1 || fm.cred.Host != "127.0.0.1" || fm.cred.Port != r.master.Port {
		t.Errorf("marked read: %d calls, %+v; want one, of the old master", fm.count(), fm.cred)
	}
}

// TestFinishPromoteRecordUnreadableNobodyClears: dbp-nobody, an absent
// marker, or a lock marker of another server remove both records and spend
// nothing, in finishPromote and in the "already promoted" answer.
func TestFinishPromoteRecordUnreadableNobodyClears(t *testing.T) {
	r := lockedRig(t)
	r.leaveUnreadable(t)
	fm := fakeMarked(t, r, markedAs(mysql.PromoteMarker{Kind: mysql.MarkerNobody}))
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	r.wantCleared(t)
	for name, m := range map[string]mysql.PromoteMarker{
		"absent":       {Kind: mysql.MarkerAbsent},
		"other server": lockFor("00000000-1111-2222-3333-444444444444", nonceA),
		"nobody again": {Kind: mysql.MarkerNobody},
	} {
		fm.set(markedAs(m))
		r.unreadableOld(t)
		if res := promoteResult(t, r.run(r.again())); !res.Resumed {
			t.Errorf("%s: repeat = %+v", name, res)
		}
		r.wantCleared(t)
	}
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != "" {
		t.Errorf("used list = %q; want nothing spent", got)
	}
}

// TestFinishPromoteRecordUnreadableOldMasterUnreadableP328: an old master
// that cannot be reached, or whose marker cannot be trusted, is never "no
// marker": nothing is removed and the answer is P328.
func TestFinishPromoteRecordUnreadableOldMasterUnreadableP328(t *testing.T) {
	r := lockedRig(t)
	r.leaveUnreadable(t)
	const down = "127.0.0.1:1: connection refused"
	fm := fakeMarked(t, r, mysql.PeerState{Err: down})
	d := r.run(r.params(proto.PromotePlanned))
	if d.OK {
		t.Fatal("promote succeeded with the old master unreachable and the record unreadable")
	}
	r.wantP328(t, d.Error, down)
	r.wantFilesUnchanged(t)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.dir, mysql.PromotingFile), old, old); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		st     mysql.PeerState
		reason string
	}{
		"marker unreadable": {mysql.PeerState{Reachable: true, MarkerErr: fmt.Errorf("tanda rusak")}, "tanda rusak"},
		"wrong account": {mysql.PeerState{Reachable: true, MarkerUser: "root@localhost"},
			"dibaca dengan akun root@localhost, bukan dbpanel_repl"},
		"readings differ": {mysql.PeerState{Reachable: true, MarkerUser: "dbpanel_repl@%", MarkerA: lockFor(r.replicaServerID, nonceA)},
			"dua pembacaan berbeda"},
	} {
		fm.set(c.st)
		d := r.run(r.again())
		if d.OK {
			t.Fatalf("%s: the repeat succeeded", name)
		}
		r.wantP328(t, d.Error, c.reason)
		r.wantFilesUnchanged(t)
	}
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != "" {
		t.Errorf("used list = %q; want nothing spent", got)
	}
}

// TestAlreadyPromotedRetriesClear: a promote whose records were left (the
// end between the pin and the clear) is cleared by its repeat, which still
// answers "sudah dipromosikan" and repeats nothing else.
func TestAlreadyPromotedRetriesClear(t *testing.T) {
	r := lockedRig(t)
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	pr, _, _ := r.d.Pins().ReadPromoted()
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
		At: pr.At.UTC().Truncate(time.Second), Nonce: nonceB}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Fatal(err)
	}
	if res := promoteResult(t, r.run(r.again())); !res.Resumed {
		t.Errorf("repeat = %+v; want the answer from the record", res)
	}
	r.wantCleared(t)
	// The promote above spent the key of its own lock when it finished.
	if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != r.nonce+"\n"+nonceB {
		t.Errorf("used list = %q; want the first promote's key and the record's nonce", got)
	}
}

// TestAlreadyPromotedP328SaysWritableOnlyWhenBothFlagsOff: on the "already
// promoted" answer P328 claims "bisa ditulis" only for a server whose two
// read-only flags are OFF; any other flags get P365.
func TestAlreadyPromotedP328SaysWritableOnlyWhenBothFlagsOff(t *testing.T) {
	r := lockedRig(t)
	r.leaveUnreadable(t)
	const down = "127.0.0.1:1: connection refused"
	fm := fakeMarked(t, r, markedAs(mysql.PromoteMarker{Kind: mysql.MarkerNobody}))
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	fm.set(mysql.PeerState{Err: down})
	for name, c := range map[string]struct {
		set      string
		notWrite bool
	}{
		"both off":         {"SET GLOBAL read_only = OFF, super_read_only = OFF", false},
		"read_only on":     {"SET GLOBAL read_only = ON, super_read_only = OFF", true},
		"both on":          {"SET GLOBAL super_read_only = ON", true},
		"both off, second": {"SET GLOBAL read_only = OFF, super_read_only = OFF", false},
	} {
		execAll(t, r.rdb, c.set)
		r.unreadableOld(t)
		d := r.run(r.again())
		if d.OK {
			t.Fatalf("%s: the repeat succeeded", name)
		}
		path := filepath.Join(r.dir, mysql.PromotingFile)
		_, _, rerr := r.d.Pins().ReadPromoting()
		format := wantP328
		if c.notWrite {
			format = wantP365
		}
		want := fmt.Sprintf(format, path, stripPath(rerr.Error(), path), r.source, down)
		if d.Error != want {
			t.Errorf("%s: error =\n%q\nwant\n%q", name, d.Error, want)
		}
	}
}

// p382 is P382 (replaces P364): the job log line of an "already promoted"
// answer that leaves a newer promote record of the same old master, with
// the exit root has on this master. Argument: the old master.
const p382 = "catatan promote di server ini untuk master lama %s lebih baru daripada promote yang dijawab; catatan itu " +
	"dan catatan tahan dibiarkan. Server ini sudah dipin master: bila tidak ada promote ke server ini yang masih " +
	"berjalan, hapus keduanya sebagai root di server ini dengan: sudo dbpanel agent set-role master"

// TestAlreadyPromotedKeepsNewerRecordOfSameOldMaster: a readable record of the
// same old master that is newer than the Promoted record is another
// promotion's; an old NotBefore re-send answers "sudah dipromosikan" and
// removes neither the record nor the hold.
func TestAlreadyPromotedKeepsNewerRecordOfSameOldMaster(t *testing.T) {
	r := lockedRig(t)
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	pr, ok, err := r.d.Pins().ReadPromoted()
	if err != nil || !ok {
		t.Fatalf("ReadPromoted = %v, %v", ok, err)
	}
	newer := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: pr.At.Add(time.Minute).UTC().Truncate(time.Second), Nonce: nonceB}
	if err := r.d.Pins().WritePromoting(newer); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Fatal(err)
	}
	if res := promoteResult(t, r.run(r.again())); !res.Resumed {
		t.Errorf("repeat = %+v; want the answer from the record", res)
	}
	got, ok, err := r.d.Pins().ReadPromoting()
	if err != nil || !ok || got.Nonce != nonceB || !got.At.Equal(newer.At) {
		t.Errorf("promote record = %+v, %v, %v; want the newer record kept", got, ok, err)
	}
	if _, held, _ := r.d.Pins().ReadHold(); !held {
		t.Error("hold record removed")
	}
	// P382 names the exit, and the exit works: this server is pinned master
	// (promotedSince needs it), and set-role master removes both records.
	if want := fmt.Sprintf(p382, r.source); !r.ev.logged(want) {
		t.Errorf("job log lacks %q: %q", want, r.ev.logs)
	}
	if err := r.d.Pins().SetRole("master"); err != nil {
		t.Fatalf("set-role master: %v", err)
	}
	if _, ok, err := r.d.Pins().ReadPromoting(); ok || err != nil {
		t.Errorf("promote record after set-role master: %v, %v; want gone", ok, err)
	}
	if _, held, err := r.d.Pins().ReadHold(); held || err != nil {
		t.Errorf("hold record after set-role master: %v, %v; want gone", held, err)
	}
	// A record not newer than the promotion is still cleared.
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: pr.At.UTC().Truncate(time.Second), Nonce: nonceB}); err != nil {
		t.Fatal(err)
	}
	if res := promoteResult(t, r.run(r.again())); !res.Resumed {
		t.Errorf("second repeat = %+v", res)
	}
	r.wantCleared(t)
}

// unreadableRecordDir is a pin directory with a promote record that cannot be
// read, a hold record and a used-nonce list.
func unreadableRecordDir(t *testing.T, role, source string) string {
	t.Helper()
	dir := pinDir(t, role, source)
	writeRaw(t, dir, mysql.PromotingFile, garbageRecord)
	writeRaw(t, dir, mysql.UsedNoncesFile, nonceB+"\n")
	if err := mustPins(t, dir).WriteHold(mysql.Hold{OldSource: source, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func wantRecordKept(t *testing.T, dir string) {
	t.Helper()
	if got := pinFile(t, dir, mysql.PromotingFile); got != garbageRecord {
		t.Errorf("promote record = %q; want it left as it was", got)
	}
	if got := pinFile(t, dir, mysql.HoldFile); got == "" {
		t.Error("hold record removed")
	}
	if got := pinFile(t, dir, mysql.UsedNoncesFile); got != nonceB {
		t.Errorf("used list = %q; want it unchanged", got)
	}
}

func causeOf(t *testing.T, dir string) string {
	t.Helper()
	_, _, err := mustPins(t, dir).ReadPromoting()
	if err == nil {
		t.Fatal("the promote record reads")
	}
	return stripPath(err.Error(), filepath.Join(dir, mysql.PromotingFile))
}

// stripPath is s without a leading path: the texts name the file once.
func stripPath(s, path string) string {
	if rest, ok := strings.CutPrefix(s, path); ok {
		return strings.TrimLeft(rest, " :")
	}
	return s
}

// TestSetRoleMasterRecordUnreadableP329: set-role master writes the role,
// removes nothing of an unreadable record and says P329; once root moved
// the file away, the same command finishes.
func TestSetRoleMasterRecordUnreadableP329(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := unreadableRecordDir(t, "replica", old)
	p := mustPins(t, dir)
	err := p.SetRole("master")
	want := fmt.Sprintf(wantP329, filepath.Join(dir, mysql.PromotingFile), causeOf(t, dir))
	if err == nil || err.Error() != want {
		t.Fatalf("SetRole(master) = %v; want\n%s", err, want)
	}
	var kept *mysql.PromoteRecordKeptError
	if !errors.As(err, &kept) {
		t.Errorf("error %T; want *PromoteRecordKeptError", err)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "master" {
		t.Errorf("role = %q; want master (already written)", got)
	}
	wantRecordKept(t, dir)
	// The same command again, the file still there: the same answer.
	if err := p.SetRole("master"); err == nil || err.Error() != want {
		t.Errorf("second SetRole(master) = %v", err)
	}
	if err := os.Remove(filepath.Join(dir, mysql.PromotingFile)); err != nil {
		t.Fatal(err)
	}
	if err := mustPins(t, dir).SetRole("master"); err != nil {
		t.Fatalf("SetRole(master) after the file was moved: %v", err)
	}
	if got := pinFile(t, dir, mysql.HoldFile); got != "" {
		t.Errorf("hold after the repeat = %q; want gone", got)
	}
}

// TestSetRoleMasterRemoveFailsNamesRerun: set-role master wrote the role and
// a record could not be removed (here the hold record is a non-empty
// directory); the text says so and ends with the command to run again, which
// finishes once the cause is gone. A used-nonce list that cannot be read keeps
// its own text (P327) without this ending.
func TestSetRoleMasterRemoveFailsNamesRerun(t *testing.T) {
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: "10.0.0.1:3306", At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	holdDir := filepath.Join(dir, mysql.HoldFile)
	if err := os.MkdirAll(filepath.Join(holdDir, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := p.SetRole("master")
	var written *mysql.RoleWrittenError
	if !errors.As(err, &written) {
		t.Fatalf("SetRole(master) = %v; want *RoleWrittenError", err)
	}
	cause := fmt.Sprintf("hapus %s: ", holdDir)
	got := err.Error()
	if !strings.HasPrefix(got, "Peran server ini sudah master, tetapi menghapus catatan promote dan catatan tahan belum selesai: "+cause) ||
		!strings.HasSuffix(got, "\nSetelah penyebabnya diperbaiki, jalankan lagi: sudo dbpanel agent set-role master") {
		t.Errorf("text = %q; want P335 with the cause and the rerun", got)
	}
	if err := os.RemoveAll(holdDir); err != nil {
		t.Fatal(err)
	}
	if err := mustPins(t, dir).SetRole("master"); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if _, ok, err := mustPins(t, dir).ReadPromoting(); err != nil || ok {
		t.Errorf("promote record after the rerun: %v, %v; want gone", ok, err)
	}
}

// TestSettleRebuiltRecordUnreadableP334: a rebuilt quarantined server whose
// promote record cannot be read stays quarantined with both records and says
// P334; after the file is moved the same settle ends the quarantine.
func TestSettleRebuiltRecordUnreadableP334(t *testing.T) {
	dir := unreadableRecordDir(t, "quarantined", strictSource)
	r := newPinRig(t, readOnlyHost(t), dir)
	if !r.d.MarkRebuildLoaded("10.0.0.1", 3306) {
		t.Fatal("no load mark toward the pinned source")
	}
	err := r.d.SettleRebuilt("10.0.0.1", 3306)
	want := fmt.Sprintf(wantP334, filepath.Join(dir, mysql.PromotingFile), causeOf(t, dir))
	if err == nil || err.Error() != want {
		t.Fatalf("settle = %v; want\n%s", err, want)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "quarantined" {
		t.Errorf("role = %q; want quarantined", got)
	}
	wantRecordKept(t, dir)
	if err := os.Remove(filepath.Join(dir, mysql.PromotingFile)); err != nil {
		t.Fatal(err)
	}
	if err := r.d.SettleRebuilt("10.0.0.1", 3306); err != nil {
		t.Fatalf("settle after the file was moved: %v", err)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "replica" {
		t.Errorf("role after the repeat = %q; want replica", got)
	}
}

// TestNoSilentDropOfUnreadableRecord: nothing but clearAfterPromote (after
// its read of the old master's marker) removes a promote record that cannot
// be read: the ordinary clear refuses and leaves everything, and the one
// function that removes without reading has one caller.
func TestNoSilentDropOfUnreadableRecord(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := unreadableRecordDir(t, "replica", old)
	if err := mustPins(t, dir).ClearHoldAndPromoting(); err == nil {
		t.Error("ClearHoldAndPromoting succeeded over an unreadable record")
	}
	wantRecordKept(t, dir)
	callers := map[string]int{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if strings.Contains(line, "clearHoldAndPromotingUnread(") && !strings.Contains(line, "func ") {
				callers[f]++
			}
			if strings.Contains(line, ".clearPromoting()") {
				callers["clearPromoting:"+f]++
			}
		}
	}
	want := map[string]int{"promote.go": 1, "clearPromoting:hold.go": 2, "clearPromoting:promote_files.go": 1}
	for k, n := range want {
		if callers[k] != n {
			t.Errorf("callers %s = %d; want %d (all: %v)", k, callers[k], n, callers)
		}
	}
	if len(callers) != len(want) {
		t.Errorf("callers = %v; want only %v", callers, want)
	}
}

// promotedFromM1 is a rig promoted from its old master (M1) whose promoted
// record is on file; later records name another old master (M2).
const otherOld = "10.9.9.9:3306"

func promotedFromM1(t *testing.T) (*promoteRig, *markedReads) {
	t.Helper()
	r := lockedRig(t)
	fm := fakeMarked(t, r, markedAs(mysql.PromoteMarker{Kind: mysql.MarkerAbsent}))
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	return r, fm
}

// TestAlreadyPromotedUnpairedRecordNotCleared (review I-1): a record that
// does not belong to the promotion the promoted record describes (a later
// promote from M2, found unreadable) is neither read through M1's marker nor
// removed: P329, nothing spent. A readable record of M2 is left too.
func TestAlreadyPromotedUnpairedRecordNotCleared(t *testing.T) {
	r, fm := promotedFromM1(t)
	path := filepath.Join(r.dir, mysql.PromotingFile)
	later := time.Now().Add(time.Hour)
	for name, setup := range map[string]func(){
		"written after the promoted record": func() {
			writeRaw(t, r.dir, mysql.PromotingFile, garbageRecord)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
			if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
				t.Fatal(err)
			}
		},
		"hold names another old master": func() {
			writeRaw(t, r.dir, mysql.PromotingFile, garbageRecord)
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: otherOld, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
				t.Fatal(err)
			}
		},
		"hold unreadable": func() {
			writeRaw(t, r.dir, mysql.PromotingFile, garbageRecord)
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			writeRaw(t, r.dir, mysql.HoldFile, "{rusak")
		},
	} {
		setup()
		hold := pinFile(t, r.dir, mysql.HoldFile)
		before := fm.count()
		d := r.run(r.again())
		if d.OK {
			t.Fatalf("%s: the repeat succeeded", name)
		}
		_, _, rerr := r.d.Pins().ReadPromoting()
		want := fmt.Sprintf(wantP329, path, stripPath(rerr.Error(), path))
		if d.Error != want {
			t.Errorf("%s: error =\n%q\nwant\n%q", name, d.Error, want)
		}
		if fm.count() != before {
			t.Errorf("%s: the old master's marker was read for a record that is not its own", name)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != garbageRecord {
			t.Errorf("%s: record = %q; want it left", name, got)
		}
		if got := pinFile(t, r.dir, mysql.HoldFile); got != hold || got == "" {
			t.Errorf("%s: hold changed: %q", name, got)
		}
		// Only the key the promote from M1 spent itself is on the list.
		if got := pinFile(t, r.dir, mysql.UsedNoncesFile); got != r.nonce {
			t.Errorf("%s: used list = %q; want nothing spent beyond the promote's own key", name, got)
		}
	}
	// A readable record of another old master: the answer is given, the
	// record and the hold stay, no marker is read.
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: otherOld,
		At: time.Now().UTC().Truncate(time.Second), Nonce: nonceB}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: otherOld, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Fatal(err)
	}
	before := fm.count()
	if res := promoteResult(t, r.run(r.again())); !res.Resumed {
		t.Errorf("repeat = %+v", res)
	}
	if m, ok, err := r.d.Pins().ReadPromoting(); err != nil || !ok || m.OldSource != otherOld || m.Nonce != nonceB {
		t.Errorf("record after the repeat = %+v, %v, %v; want M2's left", m, ok, err)
	}
	if h, ok, err := r.d.Pins().ReadHold(); err != nil || !ok || h.OldSource != otherOld {
		t.Errorf("hold after the repeat = %+v, %v, %v; want it left", h, ok, err)
	}
	if fm.count() != before || pinFile(t, r.dir, mysql.UsedNoncesFile) != r.nonce {
		t.Error("a marker was read or a nonce spent for a record of another old master")
	}
}

// TestClearHoldAndPromotingUnreadSpendFails (review m-3): when the marker's
// nonce cannot be listed nothing is removed; a record that turned readable
// under the lock is cleared the ordinary way, its own nonce listed too.
func TestClearHoldAndPromotingUnreadSpendFails(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "master", old)
	p := mustPins(t, dir)
	writeRaw(t, dir, mysql.PromotingFile, garbageRecord)
	if err := p.WriteHold(mysql.Hold{OldSource: old, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, mysql.UsedNoncesFile)
	if err := os.Mkdir(list, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromotingUnread(nonceA); err == nil {
		t.Fatal("cleared although the nonce could not be listed")
	}
	if got := pinFile(t, dir, mysql.PromotingFile); got != garbageRecord {
		t.Errorf("record = %q; want it left", got)
	}
	if pinFile(t, dir, mysql.HoldFile) == "" {
		t.Error("hold removed although the nonce was not spent")
	}
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}

	// The record turns readable while the nonce is being listed.
	restore := mysql.SetUsedNoncesWriteHook(func(path, value string) error {
		rec := fmt.Sprintf(`{"mode":"planned","old_source":%q,"at":"2026-12-10T10:00:00Z","nonce":%q}`, old, nonceB)
		if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte(rec), 0o644); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(value+"\n"), 0o644)
	})
	defer restore()
	if err := p.ClearHoldAndPromotingUnread(nonceA); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.UsedNoncesFile); got != nonceA+"\n"+nonceB {
		t.Errorf("used list = %q; want the marker's nonce and the record's", got)
	}
	if pr, h := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("record %q, hold %q; want both gone", pr, h)
	}
}
