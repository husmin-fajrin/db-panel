package mysql_test

// A backup lock (LOCK INSTANCE FOR BACKUP) on the candidate of a promote:
// STOP REPLICA would fail with 3857, after the old master was claimed.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	wantCandHeld = "kunci backup MySQL di server ini dipegang sambungan id %d (%s), jadi replikasi tidak bisa dihentikan dan " +
		"server ini belum bisa dijadikan master. Promote ditolak sebelum tulis dibuka. Tunggu backup itu selesai, atau minta " +
		"pemiliknya menghentikannya, lalu ulangi promote"
	wantCandUnreadHead = "kunci backup MySQL di server ini tidak bisa diperiksa ("
	wantCandUnreadTail = "); promote ditolak sebelum tulis dibuka. Perbaiki sebabnya, lalu ulangi promote"
	wantCandUnseenHead = "kunci backup MySQL di server ini tidak diperiksa: "
	wantCandUnseenTail = ". Promote tetap dilanjutkan; pastikan tidak ada backup yang berjalan di sini"
	wantStopClaimed    = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini: sambungan id %d (%s). " +
		"Tulis di server ini belum dibuka, tetapi master lama sudah diklaim dan tetap baca-saja. Tunggu backup itu selesai, " +
		"atau minta pemiliknya menghentikannya, lalu tekan \"Ulangi dari tahap ini\"; atau, sesudah memastikan server ini " +
		"tidak menjadi master, jalankan sudo dbpanel agent unlock-master di master lama"
	wantStopUnclaimed = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini: sambungan id %d (%s); tulis " +
		"belum dibuka. Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan promote lagi"
)

// heldBackup is LOCK INSTANCE FOR BACKUP held on a session of its own.
type heldBackup struct {
	t       *testing.T
	conn    *sql.Conn
	id      uint64
	account string
}

func newHeldBackup(t *testing.T, db *sql.DB) *heldBackup {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b := &heldBackup{t: t, conn: conn}
	t.Cleanup(func() { b.exec("UNLOCK INSTANCE"); conn.Close() })
	var user string
	if err := conn.QueryRowContext(context.Background(), "SELECT CONNECTION_ID(), CURRENT_USER()").Scan(&b.id, &user); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT CONCAT(PROCESSLIST_USER, '@', SUBSTRING_INDEX(PROCESSLIST_HOST, ':', 1)) "+
		"FROM performance_schema.threads WHERE PROCESSLIST_ID = ?", b.id).Scan(&b.account); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *heldBackup) exec(q string) {
	if _, err := b.conn.ExecContext(context.Background(), q); err != nil {
		b.t.Error(err)
	}
}

func (b *heldBackup) take()    { b.exec("LOCK INSTANCE FOR BACKUP") }
func (b *heldBackup) release() { b.exec("UNLOCK INSTANCE") }

func (b *heldBackup) want(format string) string { return fmt.Sprintf(format, b.id, b.account) }

func (e *jobEvents) lines() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.logs)
}

// wantCandidateAsFound: nothing opened, both replication threads run.
func wantCandidateAsFound(t *testing.T, r *promoteRig) {
	t.Helper()
	var ro, sro int
	if err := r.rdb.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil || ro != 1 || sro != 1 {
		t.Errorf("candidate read_only=%d super_read_only=%d err=%v, want both ON", ro, sro, err)
	}
	st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
	if st.Replica == nil || st.Replica.IORunning == "No" || st.Replica.SQLRunning != "Yes" {
		t.Errorf("candidate replication = %+v, want both threads running", st.Replica)
	}
}

// TestStatusReportsBackupLock: mysql.status says who holds the backup lock,
// that nobody does, or that it cannot be seen; never nothing.
func TestStatusReportsBackupLock(t *testing.T) {
	r := newPromoteRig(t)
	read := func() proto.BackupLock {
		t.Helper()
		st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
		if st.BackupLock == nil {
			t.Fatal("mysql.status has no backup_lock")
		}
		return *st.BackupLock
	}
	if got := read(); got != (proto.BackupLock{}) {
		t.Errorf("no lock held: %+v", got)
	}
	b := newHeldBackup(t, r.rdb)
	b.take()
	if got, want := read(), (proto.BackupLock{Held: true, SessionID: b.id, Account: b.account}); got != want {
		t.Errorf("lock held: %+v, want %+v", got, want)
	}
	// Whatever performance_schema is told to stop collecting, a lock held
	// is never answered with "none".
	execAll(t, r.rdb, "UPDATE performance_schema.setup_consumers SET ENABLED = 'NO' WHERE NAME = 'global_instrumentation'")
	if got := read(); got.Unseen == "" && !got.Held {
		t.Errorf("consumer off, lock held: %+v, want held or unseen", got)
	}
	b.release()
	b.take()
	if got := read(); got.Unseen == "" || got.Held || got.Unread != "" {
		t.Errorf("consumer off, lock taken then: %+v, want unseen", got)
	}
	b.release()
	execAll(t, r.rdb, "UPDATE performance_schema.setup_consumers SET ENABLED = 'YES' WHERE NAME = 'global_instrumentation'")
	// With the metadata lock instrument off the server keeps no record of
	// the lock: that is "cannot be seen", never "none".
	execAll(t, r.rdb, "UPDATE performance_schema.setup_instruments SET ENABLED = 'NO' WHERE NAME = 'wait/lock/metadata/sql/mdl'")
	b.take()
	if got := read(); got.Unseen == "" || got.Held || got.Unread != "" {
		t.Errorf("instrument off: %+v, want unseen", got)
	}
	// A read that fails is another thing: asked again it may answer.
	t.Cleanup(mysql.SetCandidateHolderRead(failedHolderRead))
	if got := read(); got.Unread == "" || got.Unseen != "" || got.Held {
		t.Errorf("read fails: %+v, want unread", got)
	}
}

// TestPromoteCandidateBackupLockRefusedBeforeClaim: a lock held when the
// promote starts is refused before the relay log step: no claim, no record,
// replication untouched.
func TestPromoteCandidateBackupLockRefusedBeforeClaim(t *testing.T) {
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		t.Run(mode, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			var c *claimPath
			p := proto.PromoteParams{}
			if mode == proto.PromotePlanned {
				c = newClaimPath(t, r, "00000000000000b1")
				p = c.planned()
			} else {
				r.master.Stop(t)
				p = r.params(mode)
			}
			b := newHeldBackup(t, r.rdb)
			b.take()
			d := r.run(p)
			if d.OK || d.Error != b.want(wantCandHeld) {
				t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantCandHeld))
			}
			if c != nil && c.claims.Load() != 0 {
				t.Errorf("%d claims taken", c.claims.Load())
			}
			var io string
			st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
			if st.Replica != nil {
				io = st.Replica.IORunning
			}
			if io == "No" || st.Replica == nil || st.Replica.SQLRunning != "Yes" {
				t.Errorf("replication = %+v, want untouched", st.Replica)
			}
			if _, ok, err := r.d.Pins().ReadPromoting(); ok || err != nil {
				t.Errorf("promote record: ok=%v err=%v", ok, err)
			}
		})
	}
}

// TestPromoteCandidateBackupLockBeforeClaim: a lock taken after the first
// check, during the last read of the old master, is refused before the
// claim; the receiver this run stopped runs again.
func TestPromoteCandidateBackupLockBeforeClaim(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000b2")
	b := newHeldBackup(t, r.rdb)
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		if st.Reachable {
			markerIs(c.marker())(st)
			st.LeaseRead, st.LeaseFree = true, true
			if sign != "" {
				b.take()
			}
		}
	})
	d := r.run(c.planned())
	if d.OK || d.Error != b.want(wantCandHeld) {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantCandHeld))
	}
	if c.claims.Load() != 0 {
		t.Errorf("%d claims taken", c.claims.Load())
	}
	wantCandidateAsFound(t, r)
}

// TestPromoteCandidateBackupLockKeepsRecordKey: the refusal right before the
// claim leaves a live promote record and its one-time key alone (the old
// master may be claimed already: a later run must still finish).
func TestPromoteCandidateBackupLockKeepsRecordKey(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	const nonce = "00000000000000b3"
	r.liveRecord(t, nonce)
	c := newClaimPath(t, r, nonce)
	b := newHeldBackup(t, r.rdb)
	var once bool
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		if st.Reachable {
			markerIs(c.marker())(st)
			st.LeaseRead, st.LeaseFree = true, true
			if sign != "" && !once {
				once = true
				b.take()
			}
		}
	})
	d := r.run(c.planned())
	if d.OK || d.Error != b.want(wantCandHeld) {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantCandHeld))
	}
	if m, ok, err := r.d.Pins().ReadPromoting(); !ok || err != nil || m.Nonce != nonce {
		t.Fatalf("promote record = %+v ok=%v err=%v, want the live one kept", m, ok, err)
	}
	b.release()
	r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
}

func failedHolderRead(context.Context, *sql.DB) (uint64, string, bool, error) {
	return 0, "", false, errors.New("sambungan terputus")
}

// TestPromoteCandidateBackupLockUnread: a read of the lock that fails is
// refused, never taken for "none".
func TestPromoteCandidateBackupLockUnread(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000b4")
	t.Cleanup(mysql.SetCandidateHolderRead(failedHolderRead))
	d := r.run(c.planned())
	if d.OK || !strings.HasPrefix(d.Error, wantCandUnreadHead) || !strings.HasSuffix(d.Error, wantCandUnreadTail) {
		t.Fatalf("promote = ok %v, %q", d.OK, d.Error)
	}
	if c.claims.Load() != 0 {
		t.Errorf("%d claims taken", c.claims.Load())
	}
}

// TestPromoteCandidateBackupLockUnseen: a candidate that does not record
// metadata locks is promoted all the same, planned and emergency, and the
// job log says the lock was not checked.
func TestPromoteCandidateBackupLockUnseen(t *testing.T) {
	for _, off := range []string{"performance_schema", "instrument"} {
		for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
			t.Run(off+" "+mode, func(t *testing.T) {
				var opts testmysql.Options
				if off == "performance_schema" {
					opts.ExtraArgs = []string{"--performance-schema=OFF"}
				}
				r := newPromoteRigOpts(t, opts)
				if off == "instrument" {
					execAll(t, r.rdb, "UPDATE performance_schema.setup_instruments SET ENABLED = 'NO' "+
						"WHERE NAME = 'wait/lock/metadata/sql/mdl'")
				}
				var p proto.PromoteParams
				if mode == proto.PromotePlanned {
					execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
					p = newClaimPath(t, r, "00000000000000b6").planned()
				} else {
					r.master.Stop(t)
					p = r.params(mode)
				}
				r.wantPromoted(promoteResult(t, r.run(p)), mode)
				var said int
				for _, line := range r.ev.lines() {
					if strings.HasPrefix(line, wantCandUnseenHead) && strings.HasSuffix(line, wantCandUnseenTail) {
						said++
					}
				}
				if said != 1 {
					t.Errorf("the job log says the lock was not checked %d times, want once:\n%s", said, strings.Join(r.ev.lines(), "\n"))
				}
			})
		}
	}
}

// TestPromoteBackupLockAfterClaim: a lock taken after the claim makes STOP
// REPLICA fail with 3857: the text names the holder and the two exits, not
// MySQL's UNLOCK INSTANCE advice; the next run finishes once it is released.
func TestPromoteBackupLockAfterClaim(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000b5")
	b := newHeldBackup(t, r.rdb)
	c.onCheck = func(n int, _ *peerFake) {
		if n == 1 {
			b.take()
		}
	}
	d := r.run(c.planned())
	if d.OK || d.Error != b.want(wantStopClaimed) {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantStopClaimed))
	}
	if c.claims.Load() != 1 {
		t.Errorf("%d claims", c.claims.Load())
	}
	wantCandidateAsFound(t, r)
	b.release()
	c.onCheck = nil
	r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
}

// TestPromoteBackupLockAtStopWithoutClaim: the same with no claim on the old
// master (an emergency): no word of a claimed master.
func TestPromoteBackupLockAtStopWithoutClaim(t *testing.T) {
	r := newPromoteRig(t)
	r.master.Stop(t)
	b := newHeldBackup(t, r.rdb)
	t.Cleanup(mysql.SetPromoteCrash(func(stage string) {
		if stage == "before-record" {
			b.take()
		}
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK || d.Error != b.want(wantStopUnclaimed) {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantStopUnclaimed))
	}
}

// TestPromoteOwnWritesBackupLock: the path for a candidate that is the
// master in fact checks before its claim too.
func TestPromoteOwnWritesBackupLock(t *testing.T) {
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, true)
	c := newClaimPath(t, r, r.nonce)
	b := newHeldBackup(t, r.rdb)
	b.take()
	d := r.runExpired()
	if d.OK || d.Error != b.want(wantCandHeld) {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, b.want(wantCandHeld))
	}
	if c.claims.Load() != 0 {
		t.Errorf("%d claims taken", c.claims.Load())
	}
}

// wantStopOwn is P737.
const wantStopOwn = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini: sambungan id %d (%s); promote " +
	"belum dituntaskan dan master lama tetap terkunci. Server ini memuat transaksi yang tidak ada di master lama. Tunggu " +
	"backup itu selesai, atau minta pemiliknya menghentikannya, lalu tuntaskan promote dari halaman pekerjaan promote itu " +
	"di panel dengan tombol yang tersedia di sana (\"Teruskan promote\" atau \"Ulangi dari tahap ini\"). Membuka master " +
	"lama, juga dengan sudo dbpanel agent unlock-master, meninggalkan transaksi yang hanya ada di server ini."

// TestPromoteOwnWritesBackupLockAtStop: a lock the check could not see makes
// STOP REPLICA fail in the path of a candidate that is the master in fact:
// its own text, never P733's exits.
func TestPromoteOwnWritesBackupLockAtStop(t *testing.T) {
	r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, true)
	c := newClaimPath(t, r, r.nonce)
	b := newHeldBackup(t, r.rdb)
	// Not recorded: the check before the claim cannot see it.
	execAll(t, r.rdb, "UPDATE performance_schema.setup_instruments SET ENABLED = 'NO' WHERE NAME = 'wait/lock/metadata/sql/mdl'")
	b.take()
	d := r.runExpired()
	want := fmt.Sprintf(strings.Replace(wantStopOwn, ": sambungan id %d (%s)", "%.0d%.0s", 1), 0, "")
	if d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	if c.claims.Load() != 1 {
		t.Errorf("%d claims", c.claims.Load())
	}
	b.release()
	if d := r.runExpired(); !d.OK {
		t.Fatalf("promote after the backup = %q", d.Error)
	}
}

// TestPromoteEmergencyBackupReadFails: an emergency goes on with a warning
// when the lock cannot be read, and the last check is made before the last
// probe of the old master, not between that probe and the opening.
func TestPromoteEmergencyBackupReadFails(t *testing.T) {
	r := newPromoteRig(t)
	r.master.Stop(t)
	var events []string
	t.Cleanup(mysql.SetCandidateHolderRead(func(ctx context.Context, db *sql.DB) (uint64, string, bool, error) {
		events = append(events, "backup read")
		return failedHolderRead(ctx, db)
	}))
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		events = append(events, "probe")
		return errors.New("connection refused")
	}))
	var before []string
	t.Cleanup(mysql.SetPromoteCrash(func(stage string) {
		if stage == "before-record" {
			before = slices.Clone(events)
		}
	}))
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromoteEmergency))), proto.PromoteEmergency)
	if n := len(before); n < 2 || before[n-1] != "probe" || !slices.Contains(before, "backup read") {
		t.Errorf("before the record: %q, want the last probe after the last backup read", before)
	}
	if n := countEv(events, "backup read"); n != 2 {
		t.Errorf("%d backup reads, want 2: %q", n, events)
	}
	var said int
	for _, line := range r.ev.lines() {
		if strings.HasPrefix(line, wantCandUnseenHead) && strings.Contains(line, "sambungan terputus") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("warned %d times, want once:\n%s", said, strings.Join(r.ev.lines(), "\n"))
	}
}
