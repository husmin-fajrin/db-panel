package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The claim gate and the opening order on the old master (spec 6.4), with a
// scripted MySQL (no mysqld): what each opening path sends, and in which order
// it writes the lock file.

// The texts of spec section 9, character for character (the arguments are
// filled in by the tests).
const (
	wantP401Fmt = `kunci promote untuk %s dipasang agent versi lama, jadi master ini tidak bisa memastikan kandidat itu belum diberi izin membuka tulis. Master ini tetap terkunci dan tidak membuka dirinya sendiri. Untuk keluar: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
	wantP400Fmt = `master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid %s (%s), jadi kandidat itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas waktu kunci lewat. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
	// P402, held form: the sentence of P400 from "Untuk menuntaskan ..." follows.
	wantP402HeldFmt = `tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s): kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. Master ini melepas kunci sewanya, tetap terkunci, dan tidak membuka dirinya sendiri lagi. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas waktu kunci lewat. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
	// P402, unreadable form: P400's cancelling sentence follows "Bila ini berulang:".
	wantP402UnreadFmt = `tanda klaim promote di MySQL server ini tidak bisa dibaca (%s); master ini tetap terkunci dan tidak dibuka kali ini. Bila ini berulang: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
	wantP402NoRepl    = `login pemeriksaan dbpanel_cek tidak ada di server ini, jadi tidak ada kandidat yang bisa mengklaim`
	wantP423Head      = `kunci promote tidak dibuka: berkas kunci di server ini tidak bisa ditulis (`
	wantP423Tail      = `), jadi tidak ada yang diubah dan master ini tetap terkunci. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini`
	wantP424Head      = `kunci promote dibuka lalu dipasang lagi: berkas kunci di server ini tidak bisa diubah atau dihapus (`
	wantP424Tail      = `), jadi pembukaan tidak bisa dicatat dengan aman. Master ini terkunci seperti sebelumnya. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini`
	// P408: the candidate's refusal of a 62-character marker on the first opening.
	wantP408Fmt = `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`
)

const (
	ogNonce  = "00112233445566ff"
	ogSource = "10.9.9.9"
)

// ogRig is a pinned master on a scripted MySQL, under a promote lock of this
// version (ClaimRule 1) whose lease session this agent holds; the candidate is
// read through a fake peer.
type ogRig struct {
	*lgRig
	reg   *commands.Registry
	lease *mysql.LeaseSession
	mu    sync.Mutex
	ev    []string
	// cand is what the candidate and every listed replica read as.
	cand mysql.PeerState
	// onCandRead runs when the candidate's read (the one asking for the open
	// sign) is answered, before the answer is returned.
	onCandRead func()
	// nobody is what a write of dbp-nobody answers (nil: written).
	nobody error
}

func newOGRig(t *testing.T) *ogRig { return newOGRigRole(t, "master", "") }

// newOGRigRole is newOGRig with the role pin (and source pin) given.
func newOGRigRole(t *testing.T, role, source string) *ogRig {
	t.Helper()
	dir := pinDir(t, role, source)
	logs := &syncBuf{}
	reg := commands.NewRegistry()
	d := &mysql.Driver{PinDir: dir, SeenPath: filepath.Join(t.TempDir(), "replicas-seen"),
		SalvageDir: filepath.Join(t.TempDir(), "salvage"), Now: func() time.Time { return lgNow },
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	d.Register(reg)
	f := newLGFake()
	h := &lgHost{f: f, data: t.TempDir()}
	d.SetHost(h)
	r := &ogRig{lgRig: &lgRig{t: t, f: f, h: h, d: d, dir: dir, logs: logs}, reg: reg}
	t.Cleanup(d.DropLease)
	f.ro, f.sro = true, true
	f.extra = func(_ int64, q string, args []driver.NamedValue) (driver.Rows, bool) {
		one := func(v driver.Value) (driver.Rows, bool) {
			return &fakeRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}}, true
		}
		switch {
		case q == "SELECT @@global.server_uuid":
			return one(lgUUID)
		case q == "SELECT @@global.gtid_executed":
			return one(lgUUID + ":1-9")
		case q == "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)":
			return one("")
		case strings.HasPrefix(q, "SHOW GRANTS FOR "):
			return &fakeRows{cols: []string{"g"}, rows: [][]driver.Value{{usageLine}}}, true
		case strings.HasPrefix(q, "SELECT host FROM mysql.user"):
			return &fakeRows{cols: []string{"host"}, rows: [][]driver.Value{{"%"}}}, true
		}
		return nil, false
	}
	r.cand = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, ServerUUID: lgUUID, GTIDExecuted: lgUUID + ":1-3"}
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState { return r.cand }))
	t.Cleanup(mysql.SetReadPeerSign(func(context.Context, proto.PeerCred, time.Duration, string) mysql.PeerState {
		st := r.cand
		if r.onCandRead != nil {
			r.onCandRead()
		}
		return st
	}))
	t.Cleanup(mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, noLift bool) error {
		r.event(fmt.Sprintf("marker %s noLift=%v file=%s", name, noLift, r.fileState()))
		return r.nobody
	}))
	return r
}

// lockFor writes the lock file of the rig's candidate with the lease of ogNonce
// held by this agent; mut changes it before it is written.
func (r *ogRig) lockFor(mut func(*mysql.PromoteLock)) mysql.PromoteLock {
	r.t.Helper()
	r.lease = r.takeLease(ogNonce)
	l := lgLock(ogNonce, func(l *mysql.PromoteLock) {
		l.Candidate, l.Addr, l.Deadline = guardCandidateKey, ogSource, lgNow.Add(-time.Hour)
		l.LeaseConn = r.lease.ConnID
		if mut != nil {
			mut(l)
		}
	})
	r.writeLock(l)
	r.d.ArmGuard(guardCandidate)
	return l
}

func (r *ogRig) event(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ev = append(r.ev, s)
}

func (r *ogRig) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ev...)
}

// fileState says what the lock file holds now: "none", or "file", with
// "+OpenedAt", "+OpenDone" and "+Claimed" for the fields it carries.
func (r *ogRig) fileState() string {
	l, ok, err := r.d.Pins().ReadLock()
	switch {
	case err != nil:
		return "unreadable"
	case !ok:
		return "none"
	}
	s := "file"
	if !l.OpenedAt.IsZero() {
		s += "+OpenedAt"
	}
	if !l.OpenDone.IsZero() {
		s += "+OpenDone"
	}
	if l.Claimed {
		s += "+Claimed"
	}
	return s
}

// unlock runs mysql.unlockPromote for the rig's candidate.
func (r *ogRig) unlock() proto.Response {
	r.t.Helper()
	return r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.unlockPromote",
		Params: mustJSON(r.t, verified(r.t, r.h, proto.UnlockPromoteParams{Candidate: guardCandidate}))})
}

// setRO runs mysql.setReadOnly{on: false}.
func (r *ogRig) setRO() proto.Response {
	r.t.Helper()
	return r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.setReadOnly",
		Params: mustJSON(r.t, proto.ReadOnlyParams{On: false})})
}

// opened is the number of statements that open writes, and on which connections.
func (r *ogRig) opened() (n int, conns map[string]bool) {
	conns = map[string]bool{}
	for _, l := range r.f.stmts() {
		c, s, _ := strings.Cut(l, " ")
		if s == "SET PERSIST super_read_only = OFF" || s == "SET PERSIST read_only = OFF" {
			n++
			conns[c] = true
		}
	}
	return n, conns
}

func (r *ogRig) wantNothingOpened(when string) {
	r.t.Helper()
	if n, _ := r.opened(); n != 0 {
		r.t.Errorf("%s: %d opening statements were sent, want none: %q", when, n, r.f.stmts())
	}
}

func (r *ogRig) wantError(resp proto.Response, want string) {
	r.t.Helper()
	if resp.OK {
		r.t.Fatalf("answered OK, want the refusal %q", want)
	}
	if got := errText(resp); got != want {
		r.t.Errorf("error:\n%s\nwant:\n%s", got, want)
	}
}

// errText is the message of a refused answer.
func errText(resp proto.Response) string {
	if resp.Error == nil {
		return ""
	}
	return resp.Error.Message
}

func (r *ogRig) leaseHeld() bool {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	_, held := r.f.holders[mysql.LeaseLockName(ogNonce)]
	return held
}

// at is lgNow as the texts show it.
var ogAt = lgNow.UTC().Format("2006-01-02 15:04:05 UTC")

// ---- candidate side: P408 ----

// TestCandidateRefuses62FirstOpeningP408 replaces Test62CharFirstOpeningUnchanged:
// the first opening takes only a -u marker. A 62-character marker for this
// server is P408, at the first and at the last read; another server's, nobody
// and none keep their own texts; the -u marker passes.
func TestCandidateRefuses62FirstOpeningP408(t *testing.T) {
	d, _ := rulesDriver(t)
	restore := mysql.SetLegacyFirstOpening(false)
	defer restore()
	legacy := ruleLock(ruleSelfUUID, "00000000000000a1", ruleBootAt)
	leaseU := legacy
	leaseU.Lease = true
	want := fmt.Sprintf(wantP408Fmt, ruleOldKey)
	for _, last := range []bool{false, true} {
		err := d.FirstOpeningCheck(markedState(legacy), ruleSelfUUID, ruleOldKey, last)
		if err == nil || err.Error() != want {
			t.Errorf("62 characters, lastRead=%v: %v\nwant %s", last, err, want)
		}
		if err := d.FirstOpeningCheck(markedState(leaseU), ruleSelfUUID, ruleOldKey, last); err != nil {
			t.Errorf("-u marker, lastRead=%v: %v, want it accepted", last, err)
		}
	}
	other := ruleLock(ruleOtherUUID, "00000000000000a2", ruleBootAt)
	if err := d.FirstOpeningCheck(markedState(other), ruleSelfUUID, ruleOldKey, false); err == nil || !strings.Contains(err.Error(), "bukan server ini") {
		t.Errorf("another server's 62-character marker: %v, want P304", err)
	}
	if err := d.FirstOpeningCheck(markedState(mysql.PromoteMarker{Kind: mysql.MarkerNobody}), ruleSelfUUID, ruleOldKey, false); err == nil || !strings.Contains(err.Error(), "tidak satu server pun") {
		t.Errorf("nobody: %v, want P324", err)
	}
	// The rule is the same whatever the nonce: a used one is not read first.
	if err := d.FirstOpeningCheck(markedState(legacy), ruleSelfUUID, ruleOldKey, false); err == nil || err.Error() != want {
		t.Errorf("62 characters again: %v", err)
	}
}

// TestFinishing62WithNonceAccepted: a promote that began before the update has
// a live record of the lock's nonce, and finishes on the 62-character marker
// (spec 6.6).
func TestFinishing62WithNonceAccepted(t *testing.T) {
	d, _ := rulesDriver(t)
	defer mysql.SetLegacyFirstOpening(false)()
	legacy := ruleLock(ruleSelfUUID, "00000000000000a1", ruleBootAt)
	rec := mysql.Promoting{Nonce: legacy.Nonce}
	ok, _, err := mysql.FinishingCheck(markedState(legacy), ruleSelfUUID, rec)
	if err != nil || !ok {
		t.Errorf("finishing on the 62-character marker of the record's nonce = %v, %v; want accepted", ok, err)
	}
	if err := d.RuleCheck(mysql.RuleFinishing, rec, markedState(legacy), ruleSelfUUID, ruleOldKey, false); err != nil {
		t.Errorf("RuleCheck finishing: %v", err)
	}
	// Another nonce is not the record's lock.
	other := rec
	other.Nonce = "00000000000000b2"
	if ok, _, _ := mysql.FinishingCheck(markedState(legacy), ruleSelfUUID, other); ok {
		t.Error("another nonce was accepted")
	}
}

// ---- the claim gate: rules (a) to (c) ----

// TestOpenPathNoClaimRuleP401: a lock of an older agent is never opened by this
// master by itself: P401, nothing opened, the lock and the lease as they were.
func TestOpenPathNoClaimRuleP401(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(func(l *mysql.PromoteLock) { l.ClaimRule = 0 })
	r.wantError(r.unlock(), fmt.Sprintf(wantP401Fmt, guardCandidateKey))
	r.wantNothingOpened("P401")
	if got := r.fileState(); got != "file" {
		t.Errorf("lock file = %s, want it untouched", got)
	}
	if !r.leaseHeld() {
		t.Error("the lease was released")
	}
}

// TestOpenPathClaimedP400: a Claimed lock is refused with P400, each why
// verbatim; a lock that is not Claimed but whose lease is gone is Claimed first.
func TestOpenPathClaimedP400(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*mysql.PromoteLock)
		why  string
	}{
		{"claimed by a connection", func(l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, lgNow, "diklaim", "9 dbpanel_cek@10.9.9.9"
		}, "diklaim sambungan 9 dbpanel_cek@10.9.9.9 pada " + ogAt},
		{"lease session lost", func(l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause = true, lgNow, "sesi sewa putus"
		}, "sesi sewa terputus pada " + ogAt},
		{"agent restarted", func(l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause = true, lgNow, "agent menyala ulang"
		}, "agent menyala ulang pada " + ogAt},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newOGRig(t)
			r.lockFor(c.mut)
			r.wantError(r.unlock(), fmt.Sprintf(wantP400Fmt, lgUUID, c.why))
			r.wantNothingOpened(c.name)
		})
	}
	t.Run("lease session gone, not yet Claimed", func(t *testing.T) {
		r := newOGRig(t)
		r.lockFor(nil)
		r.f.mu.Lock()
		r.f.lost[int64(r.lease.ConnID)] = true
		r.f.mu.Unlock()
		r.wantError(r.unlock(), fmt.Sprintf(wantP400Fmt, lgUUID, "sesi sewa terputus pada "+ogAt))
		r.wantNothingOpened("lease gone")
		l, _ := r.lock()
		wantClaimed(t, l, "sesi sewa putus", "")
	})
	t.Run("this process holds no lease (restart)", func(t *testing.T) {
		r := newOGRig(t)
		r.lockFor(nil)
		r.d.DropLease()
		r.wantError(r.unlock(), fmt.Sprintf(wantP400Fmt, lgUUID, "agent menyala ulang pada "+ogAt))
		r.wantNothingOpened("no lease")
		l, _ := r.lock()
		wantClaimed(t, l, "agent menyala ulang", "")
	})
}

// TestOpenPathClaimHeldP402: the claim is held when the opening is asked:
// Claimed is written with the holder, the lease is released, P402; the master
// stays locked.
func TestOpenPathClaimHeldP402(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	r.f.holdClaim(77, "dbpanel_cek", "10.9.9.9:5555")
	r.wantError(r.unlock(), fmt.Sprintf(wantP402HeldFmt, "77", "dbpanel_cek@10.9.9.9"))
	r.wantNothingOpened("claim held")
	l, _ := r.lock()
	wantClaimed(t, l, "diklaim", "77 dbpanel_cek@10.9.9.9")
	if r.leaseHeld() {
		t.Error("the lease is still held after P402")
	}
}

// TestOpenPathClaimChecksInsideFlock (spec 15, mistake 5): the claim is taken
// after the candidate was read and before OpenWrites; the check inside the
// flock that holds the opening catches it: P402, nothing opened.
func TestOpenPathClaimChecksInsideFlock(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	r.onCandRead = func() { r.f.holdClaim(88, "dbpanel_cek", "10.9.9.9:6000") }
	r.wantError(r.unlock(), fmt.Sprintf(wantP402HeldFmt, "88", "dbpanel_cek@10.9.9.9"))
	r.wantNothingOpened("claim taken between the read and OpenWrites")
	if r.leaseHeld() {
		t.Error("the lease is still held")
	}
}

// TestP402UnreadableNoRepl (m5): the claim cannot be read: P402's unreadable
// form, the lease kept, nothing opened; with no dbpanel_cek account on the
// server the sentence of m5 is added.
func TestP402UnreadableNoRepl(t *testing.T) {
	for _, noRepl := range []bool{false, true} {
		t.Run(fmt.Sprintf("no account=%v", noRepl), func(t *testing.T) {
			r := newOGRig(t)
			r.lockFor(nil)
			r.f.mu.Lock()
			r.f.holderErr = errors.New("IS_USED_LOCK tidak terbaca")
			r.f.mu.Unlock()
			if noRepl {
				base := r.f.extra
				r.f.mu.Lock()
				r.f.extra = func(c int64, q string, a []driver.NamedValue) (driver.Rows, bool) {
					if strings.HasPrefix(q, "SELECT host FROM mysql.user") {
						return &fakeRows{cols: []string{"host"}}, true
					}
					return base(c, q, a)
				}
				r.f.mu.Unlock()
			}
			want := fmt.Sprintf(wantP402UnreadFmt, "IS_USED_LOCK tidak terbaca")
			if noRepl {
				want += "; " + wantP402NoRepl
			}
			r.wantError(r.unlock(), want)
			r.wantNothingOpened("claim unreadable")
			if !r.leaseHeld() {
				t.Error("the lease was released on an unreadable claim")
			}
			if l, _ := r.lock(); l.Claimed {
				t.Error("the lock was marked Claimed on an unreadable claim")
			}
		})
	}
}

// TestSetReadOnlyOffAnyRoleUnderCandidateLock (spec 6.4, paths 3 and 5):
// mysql.setReadOnly{off} with a candidate lock stands is refused on a master
// and on an unassigned server with P401, P400, P402, or the lock refusal; on a
// replica the role refusal answers first. Nothing opens.
func TestSetReadOnlyOffAnyRoleUnderCandidateLock(t *testing.T) {
	type state struct {
		name string
		mut  func(r *ogRig, l *mysql.PromoteLock)
		want func(role string) string // "" = contains check below
	}
	states := []state{
		{"no ClaimRule", func(_ *ogRig, l *mysql.PromoteLock) { l.ClaimRule = 0 }, func(string) string { return fmt.Sprintf(wantP401Fmt, guardCandidateKey) }},
		{"claimed", func(_ *ogRig, l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause = true, lgNow, "sesi sewa putus"
		}, func(string) string { return fmt.Sprintf(wantP400Fmt, lgUUID, "sesi sewa terputus pada "+ogAt) }},
		{"claim held", func(r *ogRig, _ *mysql.PromoteLock) { r.f.holdClaim(66, "dbpanel_cek", "10.9.9.9:7000") },
			func(string) string { return fmt.Sprintf(wantP402HeldFmt, "66", "dbpanel_cek@10.9.9.9") }},
		{"nothing to say", nil, nil},
	}
	for _, role := range []string{"master", "unassigned", "replica"} {
		for _, st := range states {
			t.Run(role+"/"+st.name, func(t *testing.T) {
				// The pin is the role asked for; the lock file stays (path 5:
				// set-role from a locked master).
				src := ""
				if role == "replica" {
					src = "10.8.8.8:3306"
				}
				r := newOGRigRole(t, role, src)
				r.lockFor(func(l *mysql.PromoteLock) {
					if st.mut != nil {
						st.mut(r, l)
					}
				})
				resp := r.setRO()
				r.wantNothingOpened(role + "/" + st.name)
				if resp.OK {
					t.Fatalf("setReadOnly{off} answered OK under a candidate lock")
				}
				if role == "replica" {
					return
				}
				if st.want != nil {
					if got := errText(resp); got != st.want(role) {
						t.Errorf("error:\n%s\nwant:\n%s", got, st.want(role))
					}
					return
				}
				if !strings.Contains(errText(resp), "dikunci untuk promosi") {
					t.Errorf("error = %q, want the lock refusal", errText(resp))
				}
			})
		}
	}
}

// ---- the opening order ----

// wantSteps checks the events hold want, in order (a subsequence).
func wantSteps(t *testing.T, ev []string, want ...string) {
	t.Helper()
	i := 0
	for _, e := range ev {
		if i < len(want) && strings.HasPrefix(e, want[i]) {
			i++
		}
	}
	if i != len(want) {
		t.Errorf("events:\n%s\nwant, in this order: %q (stopped before %q)", strings.Join(ev, "\n"), want, want[i])
	}
}

// TestOpenOrderOpenedAtWritesDoneNobodyFileLease: OpenedAt is fsynced before
// the ownership check and OpenWrites; OpenDone is fsynced after OpenWrites; then
// nobody (no lift); then the lock file goes; then the lease is released; and
// the job's answer comes only after the removal.
func TestOpenOrderOpenedAtWritesDoneNobodyFileLease(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	// The directory is synced after the file was renamed into place: the state
	// read then is the file as written.
	t.Cleanup(mysql.SetSyncHooks(func(string) {}, func(string) { r.event("fsync " + r.fileState()) }))
	r.f.mu.Lock()
	r.f.queryHook = func(c int64, q string) {
		if q == "SELECT IS_USED_LOCK(?) = CONNECTION_ID()" && c == int64(r.lease.ConnID) {
			r.event("ownership " + r.fileState())
		}
	}
	r.f.execHook = func(c int64, q string) error {
		if q == "SET PERSIST super_read_only = OFF" || q == "SET PERSIST read_only = OFF" {
			r.event(fmt.Sprintf("open c%d %s %s", c, q, r.fileState()))
		}
		return nil
	}
	r.f.onRelease = func() { r.event("release " + r.fileState()) }
	r.f.mu.Unlock()
	resp := r.unlock()
	if !resp.OK {
		t.Fatalf("unlockPromote = %+v", resp)
	}
	if got := r.fileState(); got != "none" {
		t.Errorf("lock file after the answer = %s, want it removed before the job reports done", got)
	}
	ev := r.events()
	wantSteps(t, ev,
		"fsync file+OpenedAt",          // OpenedAt, fsynced
		"ownership file+OpenedAt",      // the ownership check, with OpenedAt on disk and no OpenDone
		"open c",                       // super_read_only OFF
		"open c",                       // read_only OFF
		"fsync file+OpenedAt+OpenDone", // OpenDone, fsynced after both
		"marker dbp-nobody noLift=true file=file+OpenedAt+OpenDone",
		"release none") // the lease goes after the file
	for _, e := range ev {
		if strings.HasPrefix(e, "open c") && !strings.HasSuffix(e, " file+OpenedAt") {
			t.Errorf("opening statement with the wrong file state: %s", e)
		}
	}
	if r.leaseHeld() {
		t.Error("the lease is still held after a complete opening")
	}
}

// TestOpenWritesOnlyOnLeaseConn (spec 15, mistake 6): both opening statements
// are sent on the lease session's connection and on no other.
func TestOpenWritesOnlyOnLeaseConn(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	if resp := r.unlock(); !resp.OK {
		t.Fatalf("unlockPromote = %+v", resp)
	}
	n, conns := r.opened()
	want := fmt.Sprintf("c%d", r.lease.ConnID)
	if n != 2 || len(conns) != 1 || !conns[want] {
		t.Errorf("opening statements = %d on %v, want 2 on %s only", n, conns, want)
	}
}

// TestOpenPathReconnectCaught (U-D14): the ownership check reads NULL, an error
// or 0 (a driver that reconnected silently holds nothing): nothing opens,
// OpenedAt is cleared, the lock is Claimed (sesi sewa putus), P400.
func TestOpenPathReconnectCaught(t *testing.T) {
	for _, mode := range []string{"null", "error", "other connection"} {
		t.Run(mode, func(t *testing.T) {
			r := newOGRig(t)
			r.lockFor(nil)
			// The gates before the opening read the lease as held; the first
			// write of the lock file after them is OpenedAt, and the check that
			// follows it is the one that must fail.
			t.Cleanup(mysql.SetSyncHooks(func(string) {
				r.f.mu.Lock()
				defer r.f.mu.Unlock()
				switch mode {
				case "null":
					r.f.ownsNull = true
				case "error":
					r.f.ownsErr = errors.New("sambungan sewa baru, bukan yang lama")
				default:
					r.f.holders[mysql.LeaseLockName(ogNonce)] = 999
				}
			}, func(string) {}))
			r.wantError(r.unlock(), fmt.Sprintf(wantP400Fmt, lgUUID, "sesi sewa terputus pada "+ogAt))
			r.wantNothingOpened(mode)
			l, _ := r.lock()
			if !l.OpenedAt.IsZero() || !l.OpenDone.IsZero() {
				t.Errorf("lock file = OpenedAt %v OpenDone %v, want both clear", l.OpenedAt, l.OpenDone)
			}
			wantClaimed(t, l, "sesi sewa putus", "")
		})
	}
}

// TestOpenWritesFailsNoOpenDone: OpenWrites fails: no OpenDone, OpenedAt
// cleared, the lock file and the lease stand (the guard locks again if need be).
func TestOpenWritesFailsNoOpenDone(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	r.f.mu.Lock()
	r.f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST read_only = OFF" {
			return &drv.MySQLError{Number: 1290, Message: "baca-saja dalam test"}
		}
		return nil
	}
	r.f.mu.Unlock()
	resp := r.unlock()
	if resp.OK {
		t.Fatal("unlockPromote answered OK though OpenWrites failed")
	}
	l, ok := r.lock()
	if !ok || !l.OpenedAt.IsZero() || !l.OpenDone.IsZero() || l.Claimed {
		t.Errorf("lock after a failed OpenWrites = %+v (found %v), want it untouched but for OpenedAt cleared", l, ok)
	}
	if !r.leaseHeld() {
		t.Error("the lease was released after a failed OpenWrites")
	}
	for _, e := range r.events() {
		if strings.HasPrefix(e, "marker") {
			t.Errorf("nobody was written after a failed OpenWrites: %s", e)
		}
	}
}

// TestOpenedAtUnwritableP423: the lock file cannot be written for OpenedAt:
// nothing is sent, M stays locked, P423.
func TestOpenedAtUnwritableP423(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	t.Cleanup(mysql.SetLockFileHooks(func(openedAt, _ bool) error {
		if openedAt {
			return errors.New("disk penuh dalam test")
		}
		return nil
	}, nil))
	resp := r.unlock()
	if got := errText(resp); resp.OK || !strings.HasPrefix(got, wantP423Head) || !strings.HasSuffix(got, wantP423Tail) || !strings.Contains(got, "disk penuh dalam test") {
		t.Errorf("error = %q, want P423 with the cause", got)
	}
	r.wantNothingOpened("OpenedAt unwritable")
	if got := r.fileState(); got != "file" {
		t.Errorf("lock file = %s, want it untouched", got)
	}
	if !r.leaseHeld() {
		t.Error("the lease was released")
	}
}

// TestOpenDoneUnwritableStillFinishes: OpenDone cannot be written but the file
// can be removed: nobody is written, the file goes, the job is done and the
// master is not locked again.
func TestOpenDoneUnwritableStillFinishes(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	t.Cleanup(mysql.SetLockFileHooks(func(_, openDone bool) error {
		if openDone {
			return errors.New("disk penuh dalam test")
		}
		return nil
	}, nil))
	resp := r.unlock()
	if !resp.OK {
		t.Fatalf("unlockPromote = %+v, want done", resp)
	}
	if got := r.fileState(); got != "none" {
		t.Errorf("lock file = %s, want removed", got)
	}
	n, _ := r.opened()
	if n != 2 {
		t.Errorf("%d opening statements, want 2", n)
	}
	for _, l := range r.f.stmts() {
		if strings.Contains(l, "SET PERSIST super_read_only = ON") || strings.Contains(l, "SET PERSIST read_only = ON") {
			t.Errorf("the master was locked again: %q", l)
		}
	}
	wantSteps(t, r.events(), "marker dbp-nobody")
	if r.leaseHeld() {
		t.Error("the lease is still held after the opening finished")
	}
}

// TestOpenDoneAndRemoveFailP424: neither OpenDone nor the removal can be done:
// this path locks M again, reports no success and prints P424; the lease stays
// held.
func TestOpenDoneAndRemoveFailP424(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	t.Cleanup(mysql.SetLockFileHooks(func(_, openDone bool) error {
		if openDone {
			return errors.New("disk penuh dalam test")
		}
		return nil
	}, func() error { return errors.New("sistem berkas baca-saja dalam test") }))
	// The lock statements go on the scripted server; the relock reads its flags.
	resp := r.unlock()
	if got := errText(resp); resp.OK || !strings.HasPrefix(got, wantP424Head) || !strings.HasSuffix(got, wantP424Tail) || !strings.Contains(got, "disk penuh dalam test") {
		t.Errorf("answer = %+v, want P424 with the causes", resp)
	}
	locked := 0
	for _, l := range r.f.stmts() {
		if strings.HasSuffix(l, "SET PERSIST super_read_only = ON") || strings.HasSuffix(l, "SET PERSIST read_only = ON") {
			locked++
		}
	}
	if locked != 2 {
		t.Errorf("%d lock statements after the opening, want 2 (LockWrites by the path itself): %q", locked, r.f.stmts())
	}
	if !r.leaseHeld() {
		t.Error("the lease was released though the opening was taken back")
	}
	if got := r.fileState(); !strings.HasPrefix(got, "file") {
		t.Errorf("lock file = %s, want it standing", got)
	}
}

// TestOpenNobodyFailsFileRemovedLeaseKept: nobody cannot be written after the
// opening: the lock file is removed all the same and the job is done; the
// lease stays held, for the agent to release once nobody is written.
func TestOpenNobodyFailsFileRemovedLeaseKept(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	r.nobody = errors.New("kunci backup dipegang dalam test")
	resp := r.unlock()
	if !resp.OK {
		t.Fatalf("unlockPromote = %+v, want done", resp)
	}
	if got := r.fileState(); got != "none" {
		t.Errorf("lock file = %s, want removed whatever nobody did", got)
	}
	if !r.leaseHeld() {
		t.Error("the lease was released though nobody is not written")
	}
	if n, ok := r.d.LeaseKeptForNobody(); !ok || n != ogNonce {
		t.Errorf("lease kept for nobody = %q, %v; want %s", n, ok, ogNonce)
	}
}

// TestNoOpenBeforeStartSettle (Review Focus 2): a lock file under the claim rule
// that is not Claimed, with its deadline past, meets a driver that was just
// started: the start settle writes Claimed before any guard round, and the
// first GuardTick sends no OpenWrites; P400 is in the log.
func TestNoOpenBeforeStartSettle(t *testing.T) {
	r0 := newLGRig(t, nil)
	r0.writeLock(lgLock(ogNonce, func(l *mysql.PromoteLock) { l.Candidate, l.Addr = guardCandidateKey, ogSource }))
	logs := &syncBuf{}
	d := &mysql.Driver{PinDir: r0.dir, SeenPath: filepath.Join(t.TempDir(), "replicas-seen"),
		SalvageDir: filepath.Join(t.TempDir(), "salvage"), Now: func() time.Time { return lgNow },
		Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	d.Register(commands.NewRegistry()) // the start settle runs here
	f := newLGFake()
	f.ro, f.sro = true, true
	d.SetHost(&lgHost{f: f, data: t.TempDir()})
	t.Cleanup(mysql.SetReadPeerSign(func(context.Context, proto.PeerCred, time.Duration, string) mysql.PeerState {
		return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: lgUUID + ":1-3"}
	}))
	d.ArmGuard(guardCandidate)
	d.ArmGuardUp(true)
	l, ok, err := d.Pins().ReadLock()
	if err != nil || !ok {
		t.Fatalf("ReadLock = %v, %v", ok, err)
	}
	wantClaimed(t, l, "agent menyala ulang", "")
	_ = d.GuardTick(context.Background(), lgNow)
	_ = d.GuardTick(context.Background(), lgNow.Add(2*time.Minute))
	for _, s := range f.stmts() {
		if strings.Contains(s, "SET PERSIST super_read_only = OFF") || strings.Contains(s, "SET PERSIST read_only = OFF") {
			t.Errorf("the guard opened the master: %q", s)
		}
	}
	want := fmt.Sprintf(wantP400Fmt, lgUUID, "agent menyala ulang pada "+ogAt)
	if !strings.Contains(logs.String(), strings.ReplaceAll(want, `"`, `\"`)) {
		t.Errorf("log does not hold P400 for the restart:\n%s", logs.String())
	}
}

// ---- a lock file with OpenDone never meets the gate (fix round 1, I-1) ----

// openDoneLock marks the lock as opened by this path: OpenedAt and OpenDone.
func openDoneLock(l *mysql.PromoteLock) {
	l.OpenedAt, l.OpenDone = lgNow.Add(-time.Minute), lgNow.Add(-time.Minute)
}

// wantAlreadyOpenedFinished checks what the paths do with an OpenDone file: no
// opening statement, no Claimed, no new OpenedAt, nobody written without a lift
// and the file removed.
func (r *ogRig) wantAlreadyOpenedFinished(resp proto.Response, ordinaryOpen bool) {
	r.t.Helper()
	if !resp.OK {
		r.t.Fatalf("answer = %+v, want done: the file says M is opened", resp)
	}
	if ordinaryOpen {
		// setReadOnly{off}: the request goes on to the ordinary opening it
		// asked for (m-2), once, after the file is gone.
		if n, _ := r.opened(); n != 2 {
			r.t.Errorf("%d opening statements, want the ordinary opening's 2: %q", n, r.f.stmts())
		}
	} else {
		r.wantNothingOpened("OpenDone file")
	}
	if got := r.fileState(); got != "none" {
		r.t.Errorf("lock file = %s, want removed", got)
	}
	wantSteps(r.t, r.events(), "marker dbp-nobody noLift=true file=file+OpenedAt+OpenDone")
	for _, e := range r.events() {
		if strings.Contains(e, "Claimed") {
			r.t.Errorf("Claimed was written on an opened master: %s", e)
		}
	}
	if r.leaseHeld() {
		r.t.Error("the lease is still held after the opening was finished")
	}
}

// TestOpenDoneFileNoLeaseNeverMeetsGate: the agent restarted after OpenDone (no
// lease): unlockPromote and setReadOnly{off} finish steps 4 to 6 only. Without
// the fix both answered P400 "tetap terkunci" with the flags OFF and wrote
// Claimed.
func TestOpenDoneFileNoLeaseNeverMeetsGate(t *testing.T) {
	for _, path := range []string{"unlockPromote", "setReadOnly"} {
		t.Run(path, func(t *testing.T) {
			r := newOGRig(t)
			r.lockFor(openDoneLock)
			r.d.DropLease()
			r.f.ro, r.f.sro = false, false
			var resp proto.Response
			if path == "unlockPromote" {
				resp = r.unlock()
			} else {
				resp = r.setRO()
			}
			r.wantAlreadyOpenedFinished(resp, path == "setReadOnly")
		})
	}
}

// TestOpenDoneFileLeaseHeldNoSecondOpening: the lease is held and the removal
// fails: pressing the button again sends no OpenWrites, writes no new OpenedAt
// (P423 would say "nothing changed" of a writable master) and says the file
// could not be removed.
func TestOpenDoneFileLeaseHeldNoSecondOpening(t *testing.T) {
	for _, path := range []string{"unlockPromote", "setReadOnly"} {
		t.Run(path, func(t *testing.T) {
			r := newOGRig(t)
			l := r.lockFor(openDoneLock)
			r.f.ro, r.f.sro = false, false
			// A write of the lock file would fail like a full disk: a new
			// OpenedAt would answer P423.
			t.Cleanup(mysql.SetLockFileHooks(func(openedAt, _ bool) error { return errors.New("disk penuh dalam test") },
				func() error { return errors.New("sistem berkas baca-saja dalam test") }))
			var resp proto.Response
			if path == "unlockPromote" {
				resp = r.unlock()
			} else {
				resp = r.setRO()
			}
			got := errText(resp)
			if resp.OK || !strings.Contains(got, "kunci promosi gagal dihapus") || strings.Contains(got, "tidak ada yang diubah") ||
				strings.Contains(got, "tetap terkunci") {
				t.Errorf("answer = %+v, want the removal failure and no P423/P400", resp)
			}
			r.wantNothingOpened("OpenDone file, lease held")
			cur, ok := r.lock()
			if !ok || !cur.OpenedAt.Equal(l.OpenedAt) || !cur.OpenDone.Equal(l.OpenDone) || cur.Claimed {
				t.Errorf("lock = %+v, want OpenedAt/OpenDone as they were and not Claimed", cur)
			}
		})
	}
}

// TestOpenDoneFileReadOnlyByHandSetReadOnlyOpens (m-2): the agent died after
// OpenDone and root turned read_only ON by hand; one press of "Buka kunci
// master" finishes the file and then opens M as the operator asked, never an
// OK that leaves M read-only.
func TestOpenDoneFileReadOnlyByHandSetReadOnlyOpens(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(openDoneLock)
	r.d.DropLease()
	r.f.ro, r.f.sro = true, true
	resp := r.setRO()
	if !resp.OK {
		t.Fatalf("answer = %+v, want done", resp)
	}
	if got := r.fileState(); got != "none" {
		t.Errorf("lock file = %s, want removed", got)
	}
	if n, _ := r.opened(); n != 2 {
		t.Errorf("%d opening statements, want 2 (both flags) in the same request: %q", n, r.f.stmts())
	}
}

// ---- the deadline guard promises no self-opening it will not do (I-2) ----

// guardKeptReasons ticks the guard of a lock that the gate always refuses
// (mut: Claimed, or no ClaimRule) over several rounds with the candidate read as
// cand and one listed replica read as listed, and returns the reasons of the
// kept events.
func guardKeptReasons(t *testing.T, mut func(*mysql.PromoteLock), cand, listed mysql.PeerState) []string {
	t.Helper()
	r := newOGRig(t)
	ev := &eventLog{}
	r.d.Events = ev
	ev.flush = r.d.FlushEvents
	r.lockFor(func(l *mysql.PromoteLock) {
		l.Readable = []string{"10.9.9.7:3306"}
		mut(l)
	})
	r.cand = cand
	t.Cleanup(mysql.SetReadPeer(func(_ context.Context, c proto.PeerCred, _ time.Duration) mysql.PeerState {
		if c.Host == "10.9.9.7" {
			return listed
		}
		return r.cand
	}))
	for i := range 4 {
		if err := r.d.GuardTick(context.Background(), lgNow.Add(time.Duration(i)*2*time.Minute)); err != nil {
			t.Fatalf("GuardTick: %v", err)
		}
	}
	r.wantNothingOpened("deadline guard")
	var reasons []string
	for _, e := range ev.all() {
		var p proto.LockExpiredEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Action == "kept" {
			reasons = append(reasons, p.Reason)
		}
	}
	return reasons
}

// TestGuardKeptReasonsNeverPromiseSelfOpeningWhenGateRefuses: a promote failed
// after the claim (Claimed), or the lock is of the old agent (no ClaimRule): the
// deadline is past and the candidate or a listed replica is locked for
// applications only. The kept reasons end with P400 / P401, never with
// "membuka kuncinya sendiri".
func TestGuardKeptReasonsNeverPromiseSelfOpeningWhenGateRefuses(t *testing.T) {
	appsLocked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: false, ServerUUID: lgUUID, GTIDExecuted: lgUUID + ":1-9"}
	roOnly := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, ServerUUID: lgUUID, GTIDExecuted: lgUUID + ":1-3"}
	claimed := func(l *mysql.PromoteLock) {
		l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, lgNow, "diklaim", "9 dbpanel_cek@10.9.9.9"
	}
	cases := []struct {
		name         string
		mut          func(*mysql.PromoteLock)
		cand, listed mysql.PeerState
		tail         string
	}{
		{"claimed, candidate locked for apps only", claimed, appsLocked, roOnly,
			fmt.Sprintf(wantP400Fmt, lgUUID, "diklaim sambungan 9 dbpanel_cek@10.9.9.9 pada "+ogAt)},
		{"claimed, listed replica locked for apps only", claimed, roOnly, appsLocked,
			fmt.Sprintf(wantP400Fmt, lgUUID, "diklaim sambungan 9 dbpanel_cek@10.9.9.9 pada "+ogAt)},
		{"old agent lock, candidate locked for apps only", func(l *mysql.PromoteLock) { l.ClaimRule = 0 }, appsLocked, roOnly,
			fmt.Sprintf(wantP401Fmt, guardCandidateKey)},
		{"old agent lock, listed replica locked for apps only", func(l *mysql.PromoteLock) { l.ClaimRule = 0 }, roOnly, appsLocked,
			fmt.Sprintf(wantP401Fmt, guardCandidateKey)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reasons := guardKeptReasons(t, c.mut, c.cand, c.listed)
			if len(reasons) == 0 {
				t.Fatal("no kept event")
			}
			for _, rs := range reasons {
				if strings.Contains(rs, "membuka kuncinya sendiri") || strings.Contains(rs, "sesudah itu master ini") {
					t.Errorf("reason promises a self-opening the gate will refuse:\n%s", rs)
				}
				if !strings.HasSuffix(rs, "; "+c.tail) {
					t.Errorf("reason does not end with the gate's text:\n%s\nwant suffix: %s", rs, c.tail)
				}
			}
		})
	}
}

// TestKeptReasonChangesWhenLockBecomesClaimed (m-1): the candidate reads
// apps-locked past the deadline and the reason carries the self-opening tail;
// the lock then becomes Claimed. The next round, inside the hour of the
// dedupe, sends the new reason with P400 at once.
func TestKeptReasonChangesWhenLockBecomesClaimed(t *testing.T) {
	appsLocked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: false, ServerUUID: lgUUID, GTIDExecuted: lgUUID + ":1-9"}
	r := newOGRig(t)
	ev := &eventLog{}
	r.d.Events = ev
	ev.flush = r.d.FlushEvents
	l := r.lockFor(nil)
	r.cand = appsLocked
	tick := func(i int) {
		t.Helper()
		if err := r.d.GuardTick(context.Background(), lgNow.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("GuardTick: %v", err)
		}
	}
	tick(0)
	tick(1)
	l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, lgNow, "diklaim", "9 dbpanel_cek@10.9.9.9"
	r.writeLock(l)
	tick(2)
	tick(3)
	var reasons []string
	for _, e := range ev.all() {
		var p proto.LockExpiredEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Action == "kept" {
			reasons = append(reasons, p.Reason)
		}
	}
	if len(reasons) != 2 {
		t.Fatalf("%d kept events, want 2 (before and after the claim): %q", len(reasons), reasons)
	}
	if !strings.Contains(reasons[0], "membuka kuncinya sendiri") {
		t.Errorf("first reason lacks the self-opening tail: %s", reasons[0])
	}
	if want := fmt.Sprintf(wantP400Fmt, lgUUID, "diklaim sambungan 9 dbpanel_cek@10.9.9.9 pada "+ogAt); !strings.HasSuffix(reasons[1], "; "+want) {
		t.Errorf("reason after the claim does not end with P400:\n%s", reasons[1])
	}
}

// ---- P460 (R267): the guard locks M again for an OpenedAt file ----

// TestGuardLocksOpenedAtFileWhenFileWritesFail: P460's promise "ia mengunci master
// ini lagi dalam beberapa detik" is true: a file with OpenedAt and no OpenDone,
// M writable, and every write of the lock file failing (full disk): the next
// guard round locks M all the same, with the lease held and with it gone.
func TestGuardLocksOpenedAtFileWhenFileWritesFail(t *testing.T) {
	for _, withLease := range []bool{true, false} {
		name := "lease held"
		if !withLease {
			name = "agent restarted, no lease"
		}
		t.Run(name, func(t *testing.T) {
			r := newOGRig(t)
			r.lockFor(func(l *mysql.PromoteLock) { l.OpenedAt = lgNow.Add(-time.Minute) })
			if !withLease {
				r.d.DropLease()
			}
			r.f.ro, r.f.sro = false, false
			t.Cleanup(mysql.SetLockFileHooks(func(_, _ bool) error { return errors.New("disk penuh dalam test") }, nil))
			// Before the deadline: only the lock itself is put back.
			if err := r.d.GuardTick(context.Background(), lgNow.Add(-2*time.Hour)); err != nil {
				t.Fatalf("GuardTick: %v", err)
			}
			locked := 0
			for _, l := range r.f.stmts() {
				if strings.HasSuffix(l, "SET PERSIST super_read_only = ON") || strings.HasSuffix(l, "SET PERSIST read_only = ON") {
					locked++
				}
			}
			if locked != 2 {
				t.Errorf("%d lock statements, want 2: %q", locked, r.f.stmts())
			}
			r.wantNothingOpened("guard round")
		})
	}
}

// wantP460Head and wantP460Mid are P460 (R267) around its two causes, verbatim.
const (
	wantP460Head = `kunci promote dibuka, tetapi berkas kunci di server ini tidak bisa diubah atau dihapus (`
	wantP460Mid  = `) dan master ini tidak bisa dikunci lagi (`
	wantP460Tail = `): master ini sekarang bisa ditulis, dan pembukaan ini tidak tercatat. Selama agent di server ini berjalan, ia mengunci master ini lagi dalam beberapa detik. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini. Bila master ini masih bisa ditulis sesudah satu menit, kunci sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;`
)

// TestOpenDoneRemoveAndRelockFailP460: OpenDone, the removal and the path's own
// LockWrites all fail: the answer is P460 (M is writable, the guard locks it
// again), never P424 ("terkunci seperti sebelumnya").
func TestOpenDoneRemoveAndRelockFailP460(t *testing.T) {
	r := newOGRig(t)
	r.lockFor(nil)
	t.Cleanup(mysql.SetLockFileHooks(func(_, openDone bool) error {
		if openDone {
			return errors.New("disk penuh dalam test")
		}
		return nil
	}, func() error { return errors.New("sistem berkas baca-saja dalam test") }))
	r.f.mu.Lock()
	r.f.execHook = func(_ int64, q string) error {
		if q == "SET PERSIST super_read_only = ON" || q == "SET PERSIST read_only = ON" {
			return errors.New("MySQL menolak dalam test")
		}
		return nil
	}
	r.f.mu.Unlock()
	resp := r.unlock()
	got := errText(resp)
	if resp.OK || !strings.HasPrefix(got, wantP460Head) || !strings.HasSuffix(got, wantP460Tail) ||
		!strings.Contains(got, wantP460Mid) || !strings.Contains(got, "disk penuh dalam test") ||
		!strings.Contains(got, "MySQL menolak dalam test") {
		t.Errorf("answer = %+v, want P460 with both causes", resp)
	}
	if strings.Contains(got, "terkunci seperti sebelumnya") {
		t.Error("the answer says M is locked")
	}
	if !r.leaseHeld() {
		t.Error("the lease was released")
	}
}
