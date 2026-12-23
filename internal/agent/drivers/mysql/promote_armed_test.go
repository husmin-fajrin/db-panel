package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The armed record (ruling R284, Invariant A): writeLockMarker arms the
// candidate before its -u GRANT, and an entry is removed only in the cases A1
// to A8, against the scripted MySQL of the lease guard tests: no mysqld.

const (
	armUUID    = "aaaaaaaabbbbccccddddeeeeeeeeeeee" // lgUUID without dashes
	armBootSec = int64(1700000000)
)

// armedFile is the armed record's path in dir.
func armedFile(dir string) string { return filepath.Join(dir, mysql.ArmedMarkerFile) }

// putArmed writes the armed record raw, one entry per line.
func putArmed(t *testing.T, dir string, lines ...string) {
	t.Helper()
	path := armedFile(dir)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// armLine is one entry of the record.
func armLine(nonce, uuid string, at time.Time) string {
	return fmt.Sprintf("%s %s %d", nonce, uuid, at.Unix())
}

// armedNonces are the nonces the record holds; it fails the test when the
// record cannot be read.
func armedNonces(t *testing.T, dir string) []string {
	t.Helper()
	p, _ := mysql.LoadPins(dir)
	a := p.ReadArmed()
	if a.Err != nil {
		t.Fatalf("armed record unreadable: %v", a.Err)
	}
	var out []string
	for _, e := range a.Entries {
		out = append(out, e.Nonce)
	}
	return out
}

func wantArmed(t *testing.T, dir string, want ...string) {
	t.Helper()
	if got := armedNonces(t, dir); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("armed = %q, want %q", got, want)
	}
}

// armLeftover arms leftoverU()'s nonce in dir, as writeLockMarker did before
// its GRANT (Invariant A), with MySQL not started since: a rig that places
// that -u models a state the invariant allows.
func armLeftover(t *testing.T, dir string) {
	t.Helper()
	putArmed(t, dir, armLine(leftoverNonce, leftoverUUID, time.Unix(armBootSec, 0)))
	bootIs(t, armBootSec)
}

// bootIs answers MySQL's start time on a pool with boot (unix seconds).
func bootIs(t *testing.T, boot int64) {
	t.Helper()
	t.Cleanup(mysql.SetReadBootDB(func(context.Context, *sql.DB) (int64, error) { return boot, nil }))
}

// armRig is r with every read takeLock makes answered: the preflight's, the
// lease's, the start time on the marker's connection and the lock's last
// read; the nonce is leaseNonce.
func armRig(t *testing.T, r *lgRig) {
	t.Helper()
	r.f.extra = func(_ int64, q string, _ []driver.NamedValue) (driver.Rows, bool) {
		one := func(v driver.Value) driver.Rows { return &fakeRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}} }
		switch {
		case q == "SELECT IS_FREE_LOCK(?)", q == "SELECT @@global.persisted_globals_load":
			return one(int64(1)), true
		case q == "SELECT UNIX_TIMESTAMP()":
			return one(armBootSec + 100), true
		case q == "SHOW GLOBAL STATUS LIKE 'Uptime'":
			return &fakeRows{cols: []string{"n", "v"}, rows: [][]driver.Value{{"Uptime", int64(100)}}}, true
		case q == "SELECT @@global.server_uuid, @@global.gtid_executed":
			return &fakeRows{cols: []string{"u", "g"}, rows: [][]driver.Value{{"m-uuid", ""}}}, true
		}
		return nil, false
	}
	t.Cleanup(mysql.SetBackupHolderRead(func(context.Context, mysql.RowQuerier) (uint64, string, bool, error) {
		return 0, "", false, nil
	}))
	t.Cleanup(mysql.SetNewLockNonce(func() (string, error) { return leaseNonce, nil }))
	t.Cleanup(mysql.SetReadLeaseStart(func(context.Context, *sql.Conn) (time.Time, error) { return lgNow.Add(-time.Hour), nil }))
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
}

var armCand = proto.PeerCred{Host: "10.0.0.7", Port: 3306, User: "dbpanel_repl", Password: "x"}

// leaseHeld reports whether the lease of leaseNonce is held on the fake.
func leaseHeld(f *lgFake) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, held := f.holders["dbp-sewa-"+leaseNonce]
	return held
}

// grantSeam records every marker write; onU runs at the -u GRANT and its
// error is the write's answer; nobody fails with nobodyErr.
type grantSeam struct {
	mu        sync.Mutex
	calls     []string
	onU       func(name string) error
	nobodyErr error
}

func newGrantSeam(t *testing.T) *grantSeam {
	t.Helper()
	s := &grantSeam{}
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		s.mu.Lock()
		s.calls = append(s.calls, name)
		onU, nerr := s.onU, s.nobodyErr
		s.mu.Unlock()
		if name == mysql.NobodyMarker {
			return nerr
		}
		if onU != nil {
			return onU(name)
		}
		return nil
	}))
	return s
}

func (s *grantSeam) uGrants() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if strings.HasSuffix(c, "-u") {
			n++
		}
	}
	return n
}

// ---- arming ----

func TestArmedWrittenBeforeLockGrant(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	var atGrant []string
	s.onU = func(string) error {
		atGrant = armedNonces(t, r.dir)
		return nil
	}
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err != nil {
		t.Fatalf("lock = %v", err)
	}
	if s.uGrants() != 1 {
		t.Fatalf("-u grants = %d, want 1", s.uGrants())
	}
	if strings.Join(atGrant, ",") != leaseNonce {
		t.Errorf("armed at the -u GRANT = %q, want %q", atGrant, leaseNonce)
	}
	p, _ := mysql.LoadPins(r.dir)
	a := p.ReadArmed()
	if len(a.Entries) != 1 || a.Entries[0].UUID != armUUID || !a.Entries[0].At.Equal(lgNow) {
		t.Errorf("armed = %+v, want %s %s at %v", a, leaseNonce, armUUID, lgNow)
	}
}

// The exits the two armed causes of P310 name (ruling R290).
const (
	wantArmedUnwritableExit = ". Perbaiki direktori agent: ruang disk, pemilik root, izin tulis, lalu ulangi langkah ini; bila daftar itu sendiri rusak, jalankan di server ini sudo dbpanel agent unlock-master, yang menyebut server mana yang harus diperiksa dan bertanya dulu"
	wantArmedFullExit       = "; jalankan di server ini sudo dbpanel agent unlock-master, yang menyebut server mana yang harus diperiksa lalu bertanya dulu, dan hanya sesudah ya mengosongkan daftar itu (jawaban lain tidak mengubah apa pun); sesudah itu ulangi langkah ini"
)

// wantP310 is P310 with cause.
func wantP310(cause string) string {
	return "tanda kunci promote untuk kandidat " + fix1Key + " tidak bisa dipasang di MySQL server ini (" + cause + "); master tidak dikunci"
}

func TestArmedWriteFailsRefusesLock(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	// The record cannot be written (a full disk, a read-only filesystem):
	// the fsync of its temporary file fails, so it is never renamed into
	// place, while the record itself (absent) still reads.
	diskFull := errors.New("no space left on device")
	tmpPrefix := "." + mysql.ArmedMarkerFile + ".tmp-"
	restoreSync := mysql.SetSyncFileErr(func(path string) error {
		if strings.HasPrefix(filepath.Base(path), tmpPrefix) {
			return diskFull
		}
		return nil
	})
	t.Cleanup(restoreSync)
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	_, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID)
	want := wantP310("daftar tanda kunci promote tidak bisa ditulis: tulis " + armedFile(r.dir) + ": " + diskFull.Error() + wantArmedUnwritableExit)
	if err == nil || err.Error() != want {
		t.Errorf("lock = %v, want %q", err, want)
	}
	if a := r.d.Pins().ReadArmed(); a.Err != nil || len(a.Entries) != 0 {
		t.Errorf("armed record = %+v, want readable and empty", a)
	}
	if s.uGrants() != 0 {
		t.Errorf("-u grants = %d, want none", s.uGrants())
	}
	if _, ok := r.lock(); ok {
		t.Error("a lock file was written")
	}
	if leaseHeld(r.f) {
		t.Error("the lease is still held")
	}
	if r.f.sent("SET PERSIST") != 0 {
		t.Error("a lock statement was sent")
	}
	// The exit the text names, "Perbaiki direktori agent": once the
	// directory can be written the same lock goes through.
	restoreSync()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err != nil {
		t.Errorf("lock after the directory was fixed = %v", err)
	}
}

func TestArmedFullRefusesLock(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	var lines []string
	for i := range 100 {
		lines = append(lines, armLine(fmt.Sprintf("%016x", 0x1000+i), armUUID, lgNow))
	}
	putArmed(t, r.dir, lines...)
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	_, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID)
	if err == nil || err.Error() != wantP310("daftar tanda kunci promote sudah penuh (100)"+wantArmedFullExit) {
		t.Errorf("lock = %v, want P310 with the full cause", err)
	}
	if s.uGrants() != 0 {
		t.Errorf("-u grants = %d, want none", s.uGrants())
	}
	if leaseHeld(r.f) {
		t.Error("the lease is still held")
	}
	if got := len(armedNonces(t, r.dir)); got != 100 {
		t.Errorf("armed entries = %d, want the 100 kept", got)
	}
	// The exit the text names, as it says (ruling R292 point 6): root's
	// unlock-master names the server and asks; another answer changes
	// nothing, and the same lock is refused again.
	armedBefore := fileBytes(t, r.dir, mysql.ArmedMarkerFile)
	code, out, errOut := runUnlockCLI(t, r.dir, r.h, "tidak\n")
	if code != 1 || !strings.Contains(out, strings.ReplaceAll(armUUID, "-", "")) || !strings.Contains(out, "Ketik ya untuk") {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 1 after naming the server_uuid and asking", code, out, errOut)
	}
	if fileBytes(t, r.dir, mysql.ArmedMarkerFile) != armedBefore || fileBytes(t, r.dir, mysql.LeftoverNoteFile) != "absent" {
		t.Fatalf("a declined unlock-master changed the list or wrote the note")
	}
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil || !strings.Contains(err.Error(), "sudah penuh (100)") {
		t.Fatalf("lock after the decline = %v, want refused as full", err)
	}
	// Only after ya does it empty the list (and leave no note); the same
	// lock then goes through.
	code, out, errOut = runUnlockCLI(t, r.dir, r.h, "ya\n")
	if code != 0 {
		t.Fatalf("unlock-master ya = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if got := len(armedNonces(t, r.dir)); got != 0 || fileBytes(t, r.dir, mysql.LeftoverNoteFile) != "absent" {
		t.Fatalf("after ya: armed entries %d, note %q; want none, none", got, fileBytes(t, r.dir, mysql.LeftoverNoteFile))
	}
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err != nil {
		t.Errorf("lock after the list was cleared = %v", err)
	}
}

// TestArmedMalformedCandidateUUIDCause (ruling R292 point 5): a candidate
// whose server_uuid, without dashes, is not 32 lowercase hexadecimal digits
// cannot be armed; P310 then says so in its own cause and names no exit (the
// directory and unlock-master repair nothing here). The lock is refused as
// before: no -u GRANT, no lock file, no armed entry, the lease let go.
func TestArmedMalformedCandidateUUIDCause(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	bad := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeeg" // "g" is no hexadecimal digit
	_, err := r.d.TakeLockForTest(context.Background(), db, armCand, bad)
	want := wantP310(fmt.Sprintf(wantArmedBadUUID, strings.ReplaceAll(bad, "-", "")))
	if err == nil || err.Error() != want {
		t.Errorf("lock = %v, want %q", err, want)
	}
	if s.uGrants() != 0 || r.f.sent("SET PERSIST") != 0 {
		t.Errorf("-u grants %d, lock statements %d; want none", s.uGrants(), r.f.sent("SET PERSIST"))
	}
	if _, ok := r.lock(); ok {
		t.Error("a lock file was written")
	}
	if a := r.d.Pins().ReadArmed(); a.Err != nil || len(a.Entries) != 0 {
		t.Errorf("armed record = %+v, want readable and empty", a)
	}
	if leaseHeld(r.f) {
		t.Error("the lease is still held")
	}
}

// TestArmedUppercaseCandidateUUIDLocks (review m-3 of ruling R292): a
// candidate whose server_uuid MySQL reports in capitals is the same server
// as in lower case (the candidate side compares with markerUUID and
// EqualFold): the lock goes through, and its armed entry and its -u marker
// carry the lower-case form.
func TestArmedUppercaseCandidateUUIDLocks(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	var uName string
	s.onU = func(name string) error {
		uName = name
		return nil
	}
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, strings.ToUpper(lgUUID)); err != nil {
		t.Fatalf("lock = %v, want it taken", err)
	}
	a := r.d.Pins().ReadArmed()
	if len(a.Entries) != 1 || a.Entries[0].UUID != armUUID {
		t.Errorf("armed = %+v, want one entry for %s", a, armUUID)
	}
	if !strings.Contains(uName, armUUID) {
		t.Errorf("-u marker %q, want it to carry %s", uName, armUUID)
	}
}

// wantArmedBadUUID is P478 (not in the spec), P310's cause for a candidate
// server_uuid not in the expected form, with its exit.
const wantArmedBadUUID = "server_uuid kandidat itu (%q tanpa tanda hubung) bukan 32 angka heksadesimal huruf kecil, jadi kandidat itu tidak bisa dicatat di daftar tanda kunci promote; pilih replika lain sebagai master baru, atau periksa server_uuid di MySQL server kandidat itu (SELECT @@GLOBAL.server_uuid;) dan ulangi langkah ini hanya bila bentuknya sudah benar"

// ---- clearing ----

// A1: the agent's opening of lock K removes armed(K) once its nobody is
// confirmed, before the lock file goes; a nobody that failed keeps it.
func TestArmedClearedByOpeningAfterNobody(t *testing.T) {
	for _, nobodyFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("nobody fails=%v", nobodyFails), func(t *testing.T) {
			r := newLGRig(t, nil)
			l := lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.OpenDone = lgNow })
			r.writeLock(l)
			putArmed(t, r.dir, armLine(leaseNonce, armUUID, lgNow), armLine(lgOtherNonce, armUUID, lgNow))
			var armedAtNobody []string
			t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
				armedAtNobody = armedNonces(t, r.dir)
				if nobodyFails {
					return errors.New("backup lock held (test)")
				}
				return nil
			}))
			db, _ := r.h.Open(context.Background())
			defer db.Close()
			removed, _ := r.d.FinishOpeningFlocked(context.Background(), db, l)
			if !removed {
				t.Fatal("lock file not removed")
			}
			if strings.Join(armedAtNobody, ",") != leaseNonce+","+lgOtherNonce {
				t.Errorf("armed when nobody was written = %q", armedAtNobody)
			}
			if nobodyFails {
				wantArmed(t, r.dir, leaseNonce, lgOtherNonce)
				return
			}
			wantArmed(t, r.dir, lgOtherNonce)
		})
	}
}

// A2: writeLockMarker's repair (the -u GRANT failed) and its undo (the lock
// file could not be written) remove armed(N) once nobody is confirmed while
// the lease is held and the GRANT ended for certain.
func TestArmedClearedByRepairConfirmed(t *testing.T) {
	cases := []struct {
		name     string
		grantErr error
		lockFile bool
	}{
		{"grant answered an error", &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}, false},
		{"grant stopped for certain", mysql.NewConfirmedStop(context.DeadlineExceeded), false},
		{"lock file not written", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			armRig(t, r)
			newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
			s := newGrantSeam(t)
			s.onU = func(string) error { return c.grantErr }
			if c.lockFile {
				t.Cleanup(mysql.SetAfterLockMarker(func() {
					if err := os.Mkdir(filepath.Join(r.dir, mysql.LockFile), 0o700); err != nil {
						t.Error(err)
					}
				}))
			}
			db, _ := r.h.Open(context.Background())
			defer db.Close()
			if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil {
				t.Fatal("lock taken")
			}
			wantArmed(t, r.dir)
		})
	}
}

// A2: a -u GRANT whose stop could not be confirmed may land later: armed(N)
// stays, whatever the repair did.
func TestArmedKeptOnUnconfirmedStop(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	s.onU = func(string) error { return mysql.NewUnconfirmedStop(context.DeadlineExceeded) }
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil {
		t.Fatal("lock taken")
	}
	wantArmed(t, r.dir, leaseNonce)
}

// A2: the first lock statement answered an error and the flags read OFF:
// the lock file goes, nobody is written while the lease is held, and
// armed(N) goes with it.
func TestArmedClearedByFirstLockFailed(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	newGrantSeam(t)
	r.f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST super_read_only = ON" {
			return &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		}
		return nil
	}
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil {
		t.Fatal("lock taken")
	}
	if _, ok := r.lock(); ok {
		t.Fatal("lock file kept")
	}
	wantArmed(t, r.dir)
}

// A2 needs lease N still held when nobody is confirmed: a lease that reads
// as lost by then keeps armed(N), although nobody is written.
func TestArmedKeptByFirstLockFailedLeaseLost(t *testing.T) {
	r := newLGRig(t, nil)
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	r.f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST super_read_only = ON" {
			r.f.mu.Lock()
			r.f.ownsNull = true
			r.f.mu.Unlock()
			return &gomysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
		}
		return nil
	}
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil {
		t.Fatal("lock taken")
	}
	if _, ok := r.lock(); ok {
		t.Fatal("lock file kept")
	}
	s.mu.Lock()
	calls := slices.Clone(s.calls)
	s.mu.Unlock()
	if len(calls) == 0 || calls[len(calls)-1] != mysql.NobodyMarker {
		t.Errorf("marker writes = %q, want dbp-nobody last", calls)
	}
	wantArmed(t, r.dir, leaseNonce)
}

// A3: the guard notes the candidate of a leftover -u(K) on a read-only
// master, and armed(K) goes once the note is durable.
func TestArmedClearedAfterNoteDurable(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	putArmed(t, r.dir, armLine(leftoverNonce, leftoverUUID, lgNow.Add(-time.Hour)))
	s := newLeftSeam(t, leftoverU())
	var armedAtNobody []string
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		armedAtNobody = armedNonces(t, r.dir)
		s.mu.Lock()
		s.calls = append(s.calls, name)
		s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
		s.mu.Unlock()
		return nil
	}))
	_ = r.d.GuardTick(context.Background(), lgNow)
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	if len(armedAtNobody) != 0 {
		t.Errorf("armed when nobody was written = %q, want removed once the note stood", armedAtNobody)
	}
	wantArmed(t, r.dir)
}

// The M-4 branch (writable before nobody, read-only after) with a note that
// cannot be written: armed(K) stays on disk, the durable candidate, also for
// a new Driver on the same directory (replaces the in-memory pending note).
func TestArmedKeptWhenNoteWriteFails(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	bootIs(t, armBootSec)
	putArmed(t, r.dir, armLine(leftoverNonce, leftoverUUID, time.Unix(armBootSec, 0)))
	s := newLeftSeam(t, leftoverU())
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		if name == mysql.NobodyMarker {
			s.mu.Lock()
			s.calls = append(s.calls, name)
			s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
			s.mu.Unlock()
			r.f.mu.Lock()
			r.f.ro, r.f.sro = true, true
			r.f.mu.Unlock()
		}
		return nil
	}))
	if err := os.Mkdir(noteFile(r), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := s.writes(); len(got) != 1 {
		t.Fatalf("writes %q, want dbp-nobody once", got)
	}
	wantArmed(t, r.dir, leftoverNonce)
	p2, _ := mysql.LoadPins(r.dir)
	if a := p2.ReadArmed(); len(a.Entries) != 1 || a.Entries[0].UUID != leftoverUUID {
		t.Errorf("a new Driver reads armed = %+v, want the candidate", a)
	}
}

// A6: the end of a rebuild removes every entry, with the note.
func TestArmedClearedBySettleRebuilt(t *testing.T) {
	dir := pinDir(t, "quarantined", "10.0.0.1:3306")
	approveRebuild(t, dir, "10.0.0.1:3306")
	putArmed(t, dir, armLine(leaseNonce, armUUID, lgNow), armLine(lgOtherNonce, noteUUID2, lgNow))
	p := mustPins(t, dir)
	if settled, err := p.SettleRebuilt("10.0.0.1", 3306); err != nil || !settled {
		t.Fatalf("SettleRebuilt = %v, %v", settled, err)
	}
	if _, err := os.Lstat(armedFile(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("armed record after the rebuild: %v, want removed", err)
	}
}

// A7: PromoteToMaster removes the entry of the lock it removes, and no other.
func TestArmedClearedByPromoteToMasterOwnNonceOnly(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	if err := p.WriteLock(lgLock(leaseNonce, nil)); err != nil {
		t.Fatal(err)
	}
	putArmed(t, dir, armLine(leaseNonce, armUUID, lgNow), armLine(lgOtherNonce, noteUUID2, lgNow))
	if err := p.PromoteToMaster(); err != nil {
		t.Fatal(err)
	}
	wantArmed(t, dir, lgOtherNonce)
}

// An armed record that cannot be read counts as present: it is never
// rewritten (no arming, no removal), and the evidence read says so.
func TestArmedUnreadableCountsPresent(t *testing.T) {
	r := newLGRig(t, nil)
	putArmed(t, r.dir, "not an entry")
	before, _ := os.ReadFile(armedFile(r.dir))
	p := r.d.Pins()
	if a, exists, _, _ := p.ReadCandidateEvidence(); !exists || a.Err == nil {
		t.Errorf("evidence = %+v exists %v, want an unreadable record that counts", a, exists)
	}
	if err := p.ArmEntry(mysql.ArmedEntry{Nonce: leaseNonce, UUID: armUUID, At: lgNow}); err == nil {
		t.Error("an entry was armed over a record that cannot be read")
	}
	// An opening's removal (A1) leaves it as it is.
	newGrantSeam(t)
	l := lgLock(leaseNonce, func(l *mysql.PromoteLock) { l.OpenDone = lgNow })
	r.writeLock(l)
	if removed, _ := r.d.FinishOpeningFlocked(context.Background(), nil, l); !removed {
		t.Error("lock file not removed")
	}
	after, _ := os.ReadFile(armedFile(r.dir))
	if string(before) != string(after) {
		t.Errorf("record rewritten: %q -> %q", before, after)
	}
	// And a lock is refused before its marker: P476 (ruling R284 3.2, the
	// lock preflight answers for a record that cannot be read).
	armRig(t, r)
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	s := newGrantSeam(t)
	db, _ := r.h.Open(context.Background())
	defer db.Close()
	ra := r.d.Pins().ReadArmed()
	want := mysql.TextP476(armedFile(r.dir), ra.Err)
	if _, err := r.d.TakeLockForTest(context.Background(), db, armCand, lgUUID); err == nil || err.Error() != want {
		t.Errorf("lock = %v, want P476 %q", err, want)
	}
	if s.uGrants() != 0 {
		t.Error("a -u GRANT was sent")
	}
	if _, ok := r.lock(); ok {
		t.Error("a lock file was written")
	}
	if leaseHeld(r.f) {
		t.Error("the lease is still held")
	}
	after, _ = os.ReadFile(armedFile(r.dir))
	if string(before) != string(after) {
		t.Errorf("record rewritten by the lock: %q -> %q", before, after)
	}
}

// ---- Rule A-boot ----

// A -u(K) with no lock file on a master that reads writable but whose MySQL
// started after armedAt(K) + 5 s: the note, then LockWrites, then nobody.
func TestBootAfterArmedWritableNotesAndLocks(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	armedAt := time.Unix(armBootSec, 0)
	putArmed(t, r.dir, armLine(leftoverNonce, leftoverUUID, armedAt))
	bootIs(t, armBootSec+60)
	t.Cleanup(mysql.SetKillConfirm(10*time.Millisecond, 100*time.Millisecond))
	s := newLeftSeam(t, leftoverU())
	var mu sync.Mutex
	var order []string
	note := func() bool { _, stands := readNote(t, r.dir); return stands }
	r.f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST super_read_only = ON" {
			mu.Lock()
			order = append(order, fmt.Sprintf("lock(note=%v)", note()))
			mu.Unlock()
			r.f.mu.Lock()
			r.f.ro, r.f.sro = true, true
			r.f.mu.Unlock()
		}
		return nil
	}
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		mu.Lock()
		order = append(order, fmt.Sprintf("nobody(note=%v)", note()))
		mu.Unlock()
		s.mu.Lock()
		s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
		s.mu.Unlock()
		return nil
	}))
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := strings.Join(order, " "); got != "lock(note=true) nobody(note=true)" {
		t.Errorf("order = %q, want the note, then LockWrites, then nobody", got)
	}
	wantNoteUUIDs(t, r.dir, leftoverUUID)
	wantArmed(t, r.dir)
}

// The same with MySQL not started since the arming: nobody only, no note, no
// lock, and armed(K) removed (A4).
func TestBootBeforeArmedWritablePlain(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	armedAt := time.Unix(armBootSec, 0)
	putArmed(t, r.dir, armLine(leftoverNonce, leftoverUUID, armedAt))
	bootIs(t, armBootSec+5)
	s := newLeftSeam(t, leftoverU())
	_ = r.d.GuardTick(context.Background(), lgNow)
	if got := s.writes(); len(got) != 1 || got[0] != mysql.NobodyMarker {
		t.Errorf("writes = %q, want dbp-nobody once", got)
	}
	wantNoteUUIDs(t, r.dir)
	wantNoFlagWrite(t, r.f)
	wantArmed(t, r.dir)
}
