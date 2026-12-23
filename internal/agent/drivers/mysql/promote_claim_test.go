package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task 8: the candidate's side of a planned promote over a -u marker (spec
// 6.2): claim, wait for the lease, last read on the claim session, record,
// two checks, opening, release.

// The texts of spec section 9 (revision 12), character for character.

// P398: arguments the old master, the seconds, the cause (P398a to P398f).
const wantClaimFailed = `promote ini dibatalkan sebelum tulis dibuka di server ini: klaim di master lama %s tidak selesai dalam %d detik (%s)`

const (
	wantCauseLockGone     = `kunci promote master itu sudah dibuka atau diganti`
	wantCauseSessionLost  = `sambungan ke master lama terputus: %s`
	wantCauseLeaseHeld    = `kunci sewa di master lama masih dipegang sambungan id %s (bisa agent master lama, bisa sambungan lain)`
	wantCauseClaimHeld    = `tanda klaim di master lama dipegang sambungan id %s; bila itu sambungan kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan, putuskan sambungan itu (KILL %s; sebagai root MySQL di master lama), atau jalankan di master lama sudo dbpanel agent unlock-master`
	wantCauseClaimNotTook = `tanda klaim tidak bisa diambil: %s`
	wantCauseClaimGone    = `klaim terlepas atau tanda kunci berubah tepat sebelum tulis dibuka`
)

// P441 and P442 are not in the spec.
const (
	wantCauseLeaseHeldUnknown = `kunci sewa di master lama tidak terbaca bebas dan pemegangnya tidak terbaca (bisa agent master lama, bisa sambungan lain)`
	wantCauseClaimHeldUnknown = `tanda klaim di master lama dipegang sambungan lain yang idnya tidak terbaca; bila itu sambungan kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan, jalankan di master lama sudo dbpanel agent unlock-master`
)

// P307's cause when the lease reads held at the last read (P399).
const wantCauseLeaseHeldAtLastRead = `kunci sewa master lama masih dipegang saat diperiksa terakhir`

// P421: P370 after the lease was read free.
const wantBootChangedAfterLease = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan dan tidak bisa dituntaskan dengan "Ulangi dari tahap ini". Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master lama itu dikarantina: bangun ulang dari halaman servernya, lalu jalankan promote terencana baru. Bila master itu memang masih master: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P422: the exit sentence of the last-read texts after the lease was read free.
const wantExitAfterLease = `Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P407 and P407b: the used-key list at its limit.
const wantUsedListFull = `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; promote baru ke server ini ditolak dan tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya`

const wantUsedListFullClaimed = `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; tulis tidak dibuka di server ini. Master lama sudah diklaim dan tetap terkunci. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P443 and P444 (not in the spec): P369 and P371 after the lease was read
// free, their own exit replaced by P422.
const wantBehindOnlyAfterLease = `server ini belum menerapkan semua transaksi master lama %s (kurang: %s); promote dibatalkan dan tidak ada yang diubah di server ini. ` + wantExitAfterLease

const wantNonceUsedAfterLease = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. ` + wantExitAfterLease

const wantUsedListUnreadAfterLease = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote dibatalkan. Jangan hapus atau ganti berkas itu dengan salinan lama. ` + wantExitAfterLease

// P131 (design D2): the old master's unlock sign is held.
const wantUnlockSignSeen = `tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id %s): agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini`

const claimNonce = testNonce

// claimU is the -u marker for the unit tests' candidate (ruleSelfUUID).
func claimU(nonce string) mysql.PromoteMarker {
	return mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: nonce, Boot: ruleBootAt, Lease: true}
}

func uName(m mysql.PromoteMarker) string { return mysql.LockMarkerNameU(m.UUID, m.Nonce, m.Boot) }

// seqLog is an ordered log of events from several places.
type seqLog struct {
	mu sync.Mutex
	ev []string
}

func (l *seqLog) add(e string) {
	l.mu.Lock()
	l.ev = append(l.ev, e)
	l.mu.Unlock()
}

func (l *seqLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ev...)
}

// label turns a statement the claim session sent into the event the order
// tests read; "" for the ones they do not care about.
func claimLabel(q string, args []driver.NamedValue) string {
	arg := ""
	if len(args) > 0 {
		arg = fmt.Sprint(args[0].Value)
	}
	switch {
	case q == "SELECT IS_USED_LOCK(?) = CONNECTION_ID()":
		return "claim-owned?"
	case strings.HasPrefix(q, "SELECT IS_FREE_LOCK"):
		return "lease-free?"
	case strings.HasPrefix(q, "SELECT IS_USED_LOCK") && strings.HasPrefix(arg, "dbp-sewa-"):
		return "lease-holder?"
	case strings.HasPrefix(q, "SELECT IS_USED_LOCK"):
		return "sign?"
	case strings.HasPrefix(q, "SHOW GRANTS"):
		return "grants"
	case strings.HasPrefix(q, "SELECT @@global.super_read_only"):
		return "flags"
	case strings.HasPrefix(q, "SELECT RELEASE_LOCK"):
		return "RELEASE_LOCK claim"
	}
	return ""
}

// claimEnv is a candidate Driver (pins only, no MySQL) and a scripted old
// master the claim session talks to.
type claimEnv struct {
	t      *testing.T
	d      *mysql.Driver
	dir    string
	f      *peerFake
	seq    *seqLog
	claims atomic.Int32
	p      proto.PromoteParams
	key    string
}

func newClaimEnv(t *testing.T, m mysql.PromoteMarker) *claimEnv {
	t.Helper()
	d, dir := rulesDriver(t)
	f := newPeerFake([]string{usageLine, lockLine(uName(m))})
	f.ownsOf, f.freeOf = i64(1), i64(1)
	e := &claimEnv{t: t, d: d, dir: dir, f: f, seq: &seqLog{}, key: ruleOldKey}
	e.p = proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_repl"}}
	f.hook = func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
		if l := claimLabel(q, args); l != "" {
			e.seq.add(l)
		}
		return nil, nil, false
	}
	t.Cleanup(mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		e.claims.Add(1)
		e.seq.add("GET_LOCK claim")
		return mysql.NewClaimOn(f.conn(t)), nil
	}))
	t.Cleanup(mysql.SetClaimTiming(time.Millisecond, 150*time.Millisecond))
	return e
}

// job runs fn inside a job of its own.
func (e *claimEnv) job(fn func(j *jobs.Job)) {
	e.t.Helper()
	ev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := runner.Start("claim-test", func(j *jobs.Job) (any, error) { fn(j); return nil, nil }); err != nil {
		e.t.Fatal(err)
	}
	select {
	case <-ev.done:
	case <-time.After(time.Minute):
		e.t.Fatal("job did not finish")
	}
}

// pre is the pre-claim read of the candidate: the -u marker m, the lease held.
func claimPre(m mysql.PromoteMarker) mysql.PeerState {
	st := markedState(m)
	st.LeaseRead, st.LeaseFree, st.LeaseHolder = true, false, 41
	return st
}

// claim runs claimForOpening and returns its answer.
func (e *claimEnv) claim(m mysql.PromoteMarker, rule mysql.MarkerRule, rec mysql.Promoting) (oc *mysql.OpeningClaim, st mysql.PeerState, err error) {
	e.t.Helper()
	e.job(func(j *jobs.Job) { oc, st, err = e.d.ClaimForOpening(j, e.p, claimPre(m), rule, rec) })
	return oc, st, err
}

func (e *claimEnv) wantRefused(err error, cause string) {
	e.t.Helper()
	want := fmt.Sprintf(wantClaimFailed, e.key, 20, cause)
	if err == nil || err.Error() != want {
		e.t.Fatalf("claim = %v\nwant P398 %q", err, want)
	}
}

// wantReleased: the claim was given up (its session sent RELEASE_LOCK).
func (e *claimEnv) wantReleased() {
	e.t.Helper()
	for _, l := range e.seq.all() {
		if l == "RELEASE_LOCK claim" {
			return
		}
	}
	e.t.Errorf("the claim was not released: %q", e.seq.all())
}

// TestClaimHeldByOtherP398: the claim is held by another session: P398 with
// P398d, which names the holder's id twice (the KILL), and nothing else is
// sent; with no id to name, P442.
func TestClaimHeldByOtherP398(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	restore := mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		e.claims.Add(1)
		return nil, &mysql.ClaimHeldError{Holder: 4242}
	})
	_, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, fmt.Sprintf(wantCauseClaimHeld, "4242", "4242"))
	if got := e.f.log(); len(got) != 0 {
		t.Errorf("statements after a claim held by another: %q", got)
	}
	restore()
	restore = mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		return nil, &mysql.ClaimHeldError{}
	})
	defer restore()
	_, _, err = e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, wantCauseClaimHeldUnknown)
	if strings.Contains(err.Error(), "KILL 0") || strings.Contains(err.Error(), "id 0") {
		t.Errorf("an id 0 is named: %v", err)
	}
}

// TestClaimTakeErrorP398e: GET_LOCK failing, or the old master not answering,
// is P398e with the cause.
func TestClaimTakeErrorP398e(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	defer mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		return nil, errors.New("GET_LOCK(dbpanel_promote_claim): Error 1205: lock wait timeout")
	})()
	_, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, fmt.Sprintf(wantCauseClaimNotTook, "GET_LOCK(dbpanel_promote_claim): Error 1205: lock wait timeout"))
}

// TestClaimWaitTimeoutP398c: the lease is held for the whole wait: P398 with
// P398c naming the last holder the polls read (id 77), the claim released, no
// last read. With a holder that could not be read, P441 (never "id 0").
func TestClaimWaitTimeoutP398c(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	e.f.freeOf, e.f.leaseHolder = i64(0), i64(77)
	oc, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, fmt.Sprintf(wantCauseLeaseHeld, "77"))
	if oc != nil {
		t.Error("a claim came back with the refusal")
	}
	if !strings.Contains(err.Error(), "kunci sewa di master lama masih dipegang sambungan id 77 (bisa agent master lama, bisa sambungan lain)") {
		t.Errorf("not the text of the brief: %v", err)
	}
	e.wantReleased()
	for _, l := range e.seq.all() {
		if l == "grants" || l == "flags" {
			t.Errorf("the old master was read after a lease that never freed: %q", e.seq.all())
			break
		}
	}
	// Never read held by anyone: NULL answers all along.
	e2 := newClaimEnv(t, m)
	e2.f.freeOf, e2.f.leaseHolder = nil, nil
	_, _, err = e2.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e2.wantRefused(err, wantCauseLeaseHeldUnknown)
	if strings.Contains(err.Error(), "id 0") {
		t.Errorf("an id 0 is named: %v", err)
	}
}

// TestClaimWaitPollsLeaseOnce... the wait polls IS_FREE_LOCK and goes on as
// soon as it reads 1.
func TestClaimWaitFreesAfterPolls(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	var polls atomic.Int32
	inner := e.f.hook
	e.f.hook = func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
		inner(q, args)
		if strings.HasPrefix(q, "SELECT IS_FREE_LOCK") && polls.Add(1) <= 3 {
			return &fakeRows{cols: []string{"c"}, rows: [][]driver.Value{{int64(0)}}}, nil, true
		}
		return nil, nil, false
	}
	e.f.gtid = ""
	oc, st, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	if err != nil || oc == nil {
		t.Fatalf("claim = %v, %v", oc, err)
	}
	defer oc.Release()
	if !st.LeaseFree || st.MarkerA.Nonce != claimNonce {
		t.Errorf("last read %+v", st)
	}
}

// TestClaimNobodyMidwayP398a: the marker became nobody while the candidate
// waited (the old master opened itself): P398a, never P324 or P385.
func TestClaimNobodyMidwayP398a(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	e.f.grants = [][]string{{usageLine, lockLine(mysql.NobodyMarker)}}
	oc, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, wantCauseLockGone)
	if oc != nil {
		t.Error("a claim came back with the refusal")
	}
	e.wantReleased()
}

// TestClaimNonceChangedP398a: the marker names another key (a new lock) or
// another form, or is gone: P398a.
func TestClaimNonceChangedP398a(t *testing.T) {
	m := claimU(claimNonce)
	for label, lines := range map[string][]string{
		"another key":  {usageLine, lockLine(uName(claimU("0000000000000001")))},
		"another form": {usageLine, lockLine(mysql.LockMarkerName(ruleSelfUUID, claimNonce, ruleBootAt))},
		"another host": {usageLine, lockLine(uName(mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleOtherUUID, Nonce: claimNonce, Boot: ruleBootAt, Lease: true}))},
		"none":         {usageLine},
	} {
		e := newClaimEnv(t, m)
		e.f.grants = [][]string{lines}
		_, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
		t.Run(label, func(t *testing.T) { e.wantRefused(err, wantCauseLockGone) })
		e.wantReleased()
	}
}

// TestClaimSessionDroppedP398b: the session or the old master fails during the
// wait or the last read: P398b with the failure, never a changed marker.
func TestClaimSessionDroppedP398b(t *testing.T) {
	m := claimU(claimNonce)
	for label, failOn := range map[string]string{
		"during the wait":      "SELECT IS_FREE_LOCK",
		"in the last read":     "SELECT @@global.super_read_only",
		"before the last read": "SELECT IS_USED_LOCK",
	} {
		e := newClaimEnv(t, m)
		e.f.failOn = failOn
		oc, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
		if oc != nil || err == nil {
			t.Errorf("%s: claim = %v, %v", label, oc, err)
			continue
		}
		pre := fmt.Sprintf(wantClaimFailed, e.key, 20, fmt.Sprintf(wantCauseSessionLost, ""))
		pre = strings.TrimSuffix(pre, ")")
		if !strings.HasPrefix(err.Error(), pre) || !strings.Contains(err.Error(), "fake: "+failOn) {
			t.Errorf("%s: %v\nwant P398 with the cause P398b", label, err)
		}
		e.wantReleased()
	}
}

// TestRecheckFailsEachCondition: the check right before the opening fails
// on each of its conditions with P398f (a failed read with P398b), and sends
// nothing else.
func TestRecheckFailsEachCondition(t *testing.T) {
	m := claimU(claimNonce)
	self := ruleSelfUUID
	for _, c := range []struct {
		label string
		set   func(f *peerFake)
		want  string
	}{
		{"claim not own", func(f *peerFake) { f.ownsOf = i64(0) }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"claim NULL", func(f *peerFake) { f.ownsOf = nil }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"marker nobody", func(f *peerFake) { f.grants = [][]string{{usageLine, lockLine(mysql.NobodyMarker)}} }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"marker gone", func(f *peerFake) { f.grants = [][]string{{usageLine}} }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"marker no longer parses", func(f *peerFake) { f.grants = [][]string{{usageLine, lockLine("dbp-rusak")}} }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"two markers", func(f *peerFake) {
			f.grants = [][]string{{usageLine, lockLine(uName(m)), lockLine(mysql.NobodyMarker)}}
		}, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"marker of another key", func(f *peerFake) {
			f.grants = [][]string{{usageLine, lockLine(uName(claimU("0000000000000001")))}}
		}, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
		{"a flag OFF", func(f *peerFake) { f.flagsOff = true }, fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone)},
	} {
		f := newPeerFake([]string{usageLine, lockLine(uName(m))})
		f.ownsOf = i64(1)
		c.set(f)
		oc := mysql.NewOpeningClaim(mysql.NewClaimOn(f.conn(t)), ruleOldKey, m)
		if err := oc.Recheck(context.Background()); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v\nwant %q", c.label, err, c.want)
		}
	}
	_ = self
	// A read that fails is not a changed marker: P398b with the failure.
	for label, failOn := range map[string]string{"claim owner read": "SELECT IS_USED_LOCK(?) = CONNECTION_ID()", "flags read": "SELECT @@global.super_read_only"} {
		f := newPeerFake([]string{usageLine, lockLine(uName(m))})
		f.ownsOf = i64(1)
		f.failOn = failOn
		oc := mysql.NewOpeningClaim(mysql.NewClaimOn(f.conn(t)), ruleOldKey, m)
		err := oc.Recheck(context.Background())
		if err == nil || !strings.HasPrefix(err.Error(), strings.TrimSuffix(fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, fmt.Sprintf(wantCauseSessionLost, "")), ")")) ||
			strings.Contains(err.Error(), "berubah") {
			t.Errorf("%s: %v; want P398 with P398b", label, err)
		}
	}
	// All good passes.
	f := newPeerFake([]string{usageLine, lockLine(uName(m))})
	f.ownsOf = i64(1)
	if err := mysql.NewOpeningClaim(mysql.NewClaimOn(f.conn(t)), ruleOldKey, m).Recheck(context.Background()); err != nil {
		t.Errorf("all good: %v", err)
	}
}

// TestFinalReadHolderOfAnotherLease: when the marker's key is not the one the
// last read asked about, no holder is reported for the lease asked about.
func TestFinalReadHolderOfAnotherLease(t *testing.T) {
	asked := mysql.LeaseLockName(claimNonce)
	other := claimU("0000000000000001")
	f := newPeerFake([]string{usageLine, lockLine(uName(other))})
	f.freeOf, f.leaseHolder = i64(0), i64(9)
	st, err := mysql.NewClaimOn(f.conn(t)).FinalRead(context.Background(), "", asked)
	if err != nil {
		t.Fatal(err)
	}
	if st.LeaseFree || st.LeaseHolder != 0 {
		t.Errorf("state %+v: want not free and no holder (the 9 is the other lease's)", st)
	}
}

// TestAfterLeaseFreeTextsNoPanelUnlockPromise (spec 6.9, R209): every text
// that can be returned from the last read on the claim session contains
// neither "panel membuka" nor "Buka kunci promote"; each that names an exit
// names P422's, P421 its own; the texts of the wait are P398 as before.
func TestAfterLeaseFreeTextsNoPanelUnlockPromise(t *testing.T) {
	m := claimU(claimNonce)
	rec := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, At: time.Now().UTC(), Nonce: claimNonce}
	oc := func(e *claimEnv) *mysql.OpeningClaim {
		return mysql.NewOpeningClaim(mysql.NewClaimOn(e.f.conn(t)), ruleOldKey, m)
	}
	st := func(mut func(*mysql.PeerState)) mysql.PeerState {
		s := markedState(m)
		s.LeaseRead, s.LeaseFree = true, true
		s.InitFile, s.BootEpoch = "", ruleBootAt
		if mut != nil {
			mut(&s)
		}
		return s
	}
	type cell struct {
		label string
		rule  mysql.MarkerRule
		setup func(e *claimEnv)
		st    mysql.PeerState
		want  string // "" = any, checked for the phrases
		exit  string // the exit sentence the text must end with, "" = none required
	}
	list := func(e *claimEnv) string { return filepath.Join(e.dir, mysql.UsedNoncesFile) }
	rekeyed := rec
	rekeyed.Rekeyed = true
	cells := []cell{
		{"lease read held at the last read", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.LeaseFree = false }),
			fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, wantCauseLeaseHeldAtLastRead), ""},
		{"lease not read at the last read", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.LeaseRead, s.LeaseFree = false, false }),
			fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, wantCauseLeaseHeldUnknown), ""},
		{"marker unreadable", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.MarkerErr = errors.New("SHOW GRANTS: ditolak") }),
			fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, "SHOW GRANTS: ditolak"), ""},
		{"unlock sign held", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.SignHeld, s.SignHolder = true, 12 }),
			fmt.Sprintf(wantUnlockSignSeen, ruleOldKey, "12"), ""},
		{"marker nobody", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) {
			s.MarkerA, s.MarkerC = mysql.PromoteMarker{Kind: mysql.MarkerNobody}, mysql.PromoteMarker{Kind: mysql.MarkerNobody}
		}),
			fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseLockGone), ""},
		{"marker absent (never P385)", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.MarkerA, s.MarkerC = mysql.PromoteMarker{}, mysql.PromoteMarker{} }),
			fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseLockGone), ""},
		{"a flag OFF", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.ReadOnly = false }),
			fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseLockGone), ""},
		{"start time changed, first opening (P421)", mysql.RuleFirstOpening, nil, st(func(s *mysql.PeerState) { s.InitFile, s.BootEpoch = ruleStartLock, ruleBootAt+3600 }),
			fmt.Sprintf(wantBootChangedAfterLease, ruleOldKey), ""},
		{"start time changed, re-keyed record (P421)", mysql.RuleFinishing, func(e *claimEnv) {
			if err := e.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, At: time.Now().UTC().Truncate(time.Second), Nonce: claimNonce, Rekeyed: true}); err != nil {
				t.Fatal(err)
			}
		}, st(func(s *mysql.PeerState) { s.InitFile, s.BootEpoch = ruleStartLock, ruleBootAt+3600 }),
			fmt.Sprintf(wantBootChangedAfterLease, ruleOldKey), ""},
		{"key used meanwhile (P369 with P422)", mysql.RuleFirstOpening, func(e *claimEnv) {
			writeRaw(t, e.dir, mysql.UsedNoncesFile, claimNonce+"\n")
		}, st(nil), fmt.Sprintf(wantNonceUsedAfterLease, ruleOldKey), wantExitAfterLease},
		{"used list unreadable (P371 with P422)", mysql.RuleFirstOpening, func(e *claimEnv) {
			writeRaw(t, e.dir, mysql.UsedNoncesFile, "bukan-nomor\n")
		}, st(nil), "", wantExitAfterLease},
		{"used list full (P407b)", mysql.RuleFirstOpening, func(e *claimEnv) {
			fillUsedList(t, e.dir)
		}, st(nil), fmt.Sprintf(wantUsedListFullClaimed, "%LIST%"), "unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"},
	}
	for _, c := range cells {
		e := newClaimEnv(t, m)
		if c.setup != nil {
			c.setup(e)
		}
		useRec := rec
		if c.rule == mysql.RuleFinishing {
			useRec = rekeyed // the re-keyed record's mark: the start time is checked again
		}
		err := e.d.AfterLeaseFree(oc(e), c.st, c.rule, useRec)
		if err == nil {
			t.Errorf("%s: passed", c.label)
			continue
		}
		got := err.Error()
		if c.want != "" {
			want := strings.ReplaceAll(c.want, "%LIST%", list(e))
			if got != want {
				t.Errorf("%s:\n got %q\nwant %q", c.label, got, want)
			}
		}
		for _, bad := range []string{"panel membuka", "Buka kunci promote"} {
			if strings.Contains(got, bad) {
				t.Errorf("%s: names %q: %s", c.label, bad, got)
			}
		}
		if c.exit != "" && !strings.HasSuffix(got, c.exit) {
			t.Errorf("%s: does not end with its exit sentence:\n%s", c.label, got)
		}
	}
	// Step 7's cap check on a list that cannot be read is P444, never P325.
	{
		e := newClaimEnv(t, m)
		writeRaw(t, e.dir, mysql.UsedNoncesFile, "bukan-nomor\n")
		_, listErr := e.d.Pins().UsedNoncesAtCap()
		if listErr == nil {
			t.Fatal("a corrupt used list read as readable")
		}
		want := fmt.Sprintf(wantUsedListUnreadAfterLease, list(e), listErr)
		err := e.d.ClaimCapBeforeRecord(oc(e), mysql.RuleFirstOpening)
		if err == nil || err.Error() != want {
			t.Errorf("claimCapBeforeRecord, list unreadable:\n got %v\nwant %q", err, want)
		}
		for _, bad := range []string{"panel membuka", "Buka kunci promote", "dari halaman masternya", "tidak ada yang diubah"} {
			if err != nil && strings.Contains(err.Error(), bad) {
				t.Errorf("claimCapBeforeRecord names %q", bad)
			}
		}
	}
	// A text of P421 has its own exits and never P422's.
	if strings.Contains(fmt.Sprintf(wantBootChangedAfterLease, "x"), "Master lama sudah melepas kunci sewanya") {
		t.Error("P421 carries P422")
	}
	// The wait's texts are the spec's, as they were: nothing of P422 in them.
	for _, cause := range []string{wantCauseLockGone, wantCauseLeaseHeldUnknown, wantCauseClaimGone, wantCauseClaimHeldUnknown} {
		if s := fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, cause); strings.Contains(s, "panel tidak bisa membuka") ||
			strings.Contains(s, "panel membuka") || strings.Contains(s, "Buka kunci promote") {
			t.Errorf("P398 with %q names the panel: %s", cause, s)
		}
	}
}

// TestMarkerAbsentNeverAfterClaim: an old master that drops the marker after
// the claim gives P398a at the last read and P398f at the check before the
// opening, never P385.
func TestMarkerAbsentNeverAfterClaim(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	e.f.grants = [][]string{{usageLine}}
	_, _, err := e.claim(m, mysql.RuleFirstOpening, mysql.Promoting{})
	e.wantRefused(err, wantCauseLockGone)
	if strings.Contains(err.Error(), "tidak menyimpan tanda kunci promote") {
		t.Errorf("P385 printed: %v", err)
	}
	f := newPeerFake([]string{usageLine})
	f.ownsOf = i64(1)
	err = mysql.NewOpeningClaim(mysql.NewClaimOn(f.conn(t)), ruleOldKey, m).Recheck(context.Background())
	if want := fmt.Sprintf(wantClaimFailed, ruleOldKey, 20, wantCauseClaimGone); err == nil || err.Error() != want {
		t.Errorf("recheck = %v, want %q", err, want)
	}
}

// fillUsedList writes a used-key list at the soft cap (1 MiB).
func fillUsedList(t *testing.T, dir string) {
	t.Helper()
	var b strings.Builder
	for i := 0; b.Len() < 1<<20; i++ {
		fmt.Fprintf(&b, "%016x\n", 0x1000+i)
	}
	writeRaw(t, dir, mysql.UsedNoncesFile, b.String())
}

// TestCapFullBeforeClaim (AG2-4, N4): the used-key list at its limit is P407
// while the lease is held (the panel still opens the old master) and P407b
// once it reads free; the checks are before any claim, and the list that grows
// after the pre-claim read is P407b at the last read and before the record.
func TestCapFullBeforeClaim(t *testing.T) {
	m := claimU(claimNonce)
	e := newClaimEnv(t, m)
	fillUsedList(t, e.dir)
	list := filepath.Join(e.dir, mysql.UsedNoncesFile)
	held := markedState(m)
	held.LeaseRead, held.LeaseFree = true, false
	free := held
	free.LeaseFree = true
	for _, last := range []bool{false, true} {
		if err := e.d.FirstOpeningCheck(held, ruleSelfUUID, ruleOldKey, last); err == nil || err.Error() != fmt.Sprintf(wantUsedListFull, list) {
			t.Errorf("lease held, last %v: %v; want P407", last, err)
		}
		if err := e.d.FirstOpeningCheck(free, ruleSelfUUID, ruleOldKey, last); err == nil || err.Error() != fmt.Sprintf(wantUsedListFullClaimed, list) {
			t.Errorf("lease free, last %v: %v; want P407b", last, err)
		}
	}
	if e.claims.Load() != 0 {
		t.Errorf("%d claims taken by checks that run before the claim", e.claims.Load())
	}
	// A list with room passes; the 62-character form is not looked at.
	e2 := newClaimEnv(t, m)
	if err := e2.d.FirstOpeningCheck(held, ruleSelfUUID, ruleOldKey, false); err != nil {
		t.Errorf("list with room: %v", err)
	}
	// Only with the tag legacy62test and its switch on (as the other legacy
	// tests turn it on): without it the first opening refuses the 62-character
	// form (P408) before the list is looked at. With it, the 62-character form
	// is a first opening like the -u form and uses a new key, so a full list is
	// P407 for it too.
	if mysql.Legacy62Enabled() {
		func() {
			defer mysql.SetLegacyFirstOpening(true)()
			old := markedState(mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: claimNonce, Boot: ruleBootAt})
			fillUsedList(t, e2.dir)
			want := fmt.Sprintf(wantUsedListFull, filepath.Join(e2.dir, mysql.UsedNoncesFile))
			if err := e2.d.FirstOpeningCheck(old, ruleSelfUUID, ruleOldKey, false); err == nil || err.Error() != want {
				t.Errorf("62-character marker with a full list: %v; want P407", err)
			}
		}()
	}
	// The list grows between the pre-claim read and the record: P407b before the record is written.
	e3 := newClaimEnv(t, m)
	oc := mysql.NewOpeningClaim(mysql.NewClaimOn(e3.f.conn(t)), ruleOldKey, m)
	if err := e3.d.ClaimCapBeforeRecord(oc, mysql.RuleFirstOpening); err != nil {
		t.Fatalf("room: %v", err)
	}
	fillUsedList(t, e3.dir)
	err := e3.d.ClaimCapBeforeRecord(oc, mysql.RuleFirstOpening)
	if want := fmt.Sprintf(wantUsedListFullClaimed, filepath.Join(e3.dir, mysql.UsedNoncesFile)); err == nil || err.Error() != want {
		t.Errorf("list grown before the record: %v; want P407b", err)
	}
	// The finishing rule keeps its record's key and uses no new one.
	if err := e3.d.ClaimCapBeforeRecord(oc, mysql.RuleFinishing); err != nil {
		t.Errorf("finishing rule: %v", err)
	}
	// And the last read on the claim session (step 6) says it as well.
	e4 := newClaimEnv(t, m)
	fillUsedList(t, e4.dir)
	if _, _, err := e4.claim(m, mysql.RuleFirstOpening, mysql.Promoting{}); err == nil ||
		err.Error() != fmt.Sprintf(wantUsedListFullClaimed, filepath.Join(e4.dir, mysql.UsedNoncesFile)) {
		t.Errorf("list full at the last read: %v; want P407b", err)
	}
	e4.wantReleased()
}

// TestFinishingRuleUViaClaim: under the finishing rule a -u marker with the
// record's key passes (it was refused as an unreadable one until the claim
// rules); every reader outside the opening paths still refuses it.
func TestFinishingRuleUViaClaim(t *testing.T) {
	d, _ := rulesDriverLegacy(t)
	u := claimU(claimNonce)
	st := markedState(u)
	rec := mysql.Promoting{Nonce: claimNonce}
	for _, last := range []bool{false, true} {
		if err := d.RuleCheck(mysql.RuleFinishing, rec, st, ruleSelfUUID, ruleOldKey, last); err != nil {
			t.Errorf("finishing rule, last %v: %v", last, err)
		}
		if err := d.RuleCheck(mysql.RuleFirstOpening, mysql.Promoting{}, st, ruleSelfUUID, ruleOldKey, last); err != nil {
			t.Errorf("first-opening rule, last %v: %v", last, err)
		}
	}
	// A -u marker of another key under the finishing rule is the rule's own refusal, not "broken".
	if err := d.RuleCheck(mysql.RuleFinishing, mysql.Promoting{Nonce: "0000000000000001"}, st, ruleSelfUUID, ruleOldKey, false); err == nil ||
		strings.Contains(err.Error(), "tanda rusak") {
		t.Errorf("another key: %v", err)
	}
	// The readers that are not an opening path refuse the form as before.
	if m, err := st.MarkerReadable(); err == nil || err.Error() != "tanda rusak" {
		t.Errorf("MarkerReadable = %+v, %v; want the broken-marker cause", m, err)
	}
	if m, err := st.MarkerReadableAny(); err != nil || m != u {
		t.Errorf("MarkerReadableAny = %+v, %v; want %+v", m, err, u)
	}
	st.MarkerC = mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: claimNonce, Boot: ruleBootAt}
	if _, err := st.MarkerReadableAny(); err == nil {
		t.Error("MarkerReadableAny accepted readings that differ in the lease form")
	}
	// The 62-character form and no marker are as before.
	old := markedState(mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: ruleSelfUUID, Nonce: claimNonce, Boot: ruleBootAt})
	if err := d.RuleCheck(mysql.RuleFirstOpening, mysql.Promoting{}, old, ruleSelfUUID, ruleOldKey, false); err != nil {
		t.Errorf("62-character marker: %v", err)
	}
	if err := d.RuleCheck(mysql.RuleFirstOpening, mysql.Promoting{}, markedState(mysql.PromoteMarker{}), ruleSelfUUID, ruleOldKey, false); err == nil ||
		err.Error() != fmt.Sprintf(wantMarkerAbsent, ruleOldKey) {
		t.Errorf("no marker: %v", err)
	}
	// Via the claim: the finishing rule with the record's key claims and passes the last read.
	e := newClaimEnv(t, u)
	e.f.gtid = ""
	oc, _, err := e.claim(u, mysql.RuleFinishing, mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, Nonce: claimNonce})
	if err != nil || oc == nil {
		t.Fatalf("claim under the finishing rule = %v, %v", oc, err)
	}
	oc.Release()
}

// ---- the opening paths, on a real candidate (two mysqld each) ----

// claimPath is a promoteRig whose old master reads -u (the pre-claim reads
// are the overlay, the claim session talks to a scripted old master), with
// the events of the run in one ordered log: the claim session's statements,
// the promote record, the candidate's own opening statements, the stage hook.
type claimPath struct {
	t   *testing.T
	r   *promoteRig
	f   *peerFake
	seq *seqLog

	claims atomic.Int32
	// holdPolls: the first n IS_FREE_LOCK statements of the claim session read
	// the lease held.
	holdPolls atomic.Int32
	// preFree: what the pre-claim reads say of the lease.
	preFree atomic.Bool
	nonce   atomic.Value
	checks  atomic.Int32 // claim-owned? statements seen
	// onCheck, when set, is called under the fake's lock at the nth
	// claim-owned? statement (1: right after the record, 2: before opening).
	onCheck func(n int, f *peerFake)
	// blockOpen: an opening statement is not sent (and counted).
	blockOpen atomic.Bool
	opened    atomic.Int32
	// openErr, when set, is what the first opening statement answers.
	openErr error
}

func newClaimPath(t *testing.T, r *promoteRig, nonce string) *claimPath {
	t.Helper()
	c := &claimPath{t: t, r: r, seq: &seqLog{}}
	mysql.NoteClaimPath()
	c.nonce.Store(nonce)
	c.preFree.Store(true)
	f := newPeerFake([]string{usageLine, lockLine(uName(c.marker()))})
	f.ownsOf, f.freeOf = i64(1), i64(1)
	f.gtid = gtidExecuted(t, r.mdb)
	c.f = f
	var polls atomic.Int32
	f.hook = func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
		l := claimLabel(q, args)
		if l != "" {
			c.seq.add(l)
		}
		switch l {
		case "claim-owned?":
			n := int(c.checks.Add(1))
			if c.onCheck != nil {
				c.onCheck(n, f)
			}
		case "lease-free?":
			// Only the waiting polls are held: the last read is a statement
			// that follows a poll that read free.
			if polls.Add(1) <= c.holdPolls.Load() {
				return &fakeRows{cols: []string{"c"}, rows: [][]driver.Value{{int64(0)}}}, nil, true
			}
		}
		return nil, nil, false
	}
	t.Cleanup(mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		c.claims.Add(1)
		c.seq.add("GET_LOCK claim")
		return mysql.NewClaimOn(f.conn(t)), nil
	}))
	t.Cleanup(mysql.SetClaimTiming(2*time.Millisecond, 3*time.Second))
	overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
		if !st.Reachable {
			return
		}
		markerIs(c.marker())(st)
		st.LeaseRead, st.LeaseFree, st.LeaseHolder = true, c.preFree.Load(), 0
		if !st.LeaseFree {
			st.LeaseHolder = 41
		}
		if sign != "" {
			c.seq.add("pre-claim read")
		}
	})
	t.Cleanup(mysql.SetWritePromotingFile(func(path string, v any) error {
		c.seq.add("record")
		return mysql.WriteJSON(path, v)
	}))
	t.Cleanup(mysql.SetPromoteCrash(func(stage string) {
		if stage == "before-open" {
			c.seq.add("before-open")
		}
	}))
	t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, cn *sql.Conn, q string) error {
		c.seq.add("open: " + q)
		if c.blockOpen.Load() {
			c.opened.Add(1)
			return errors.New("opening statement sent")
		}
		if c.openErr != nil && q == setReadOnlyOff {
			return c.openErr
		}
		_, err := cn.ExecContext(ctx, q)
		return err
	}))
	return c
}

func (c *claimPath) marker() mysql.PromoteMarker {
	return mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: markerUUIDOf(c.r), Nonce: c.nonce.Load().(string), Boot: ruleBootAt, Lease: true}
}

// setNonce makes the old master carry another -u lock (for the claim session
// and the pre-claim reads alike).
func (c *claimPath) setNonce(n string) {
	c.nonce.Store(n)
	c.f.mu.Lock()
	c.f.grants = [][]string{{usageLine, lockLine(uName(c.marker()))}}
	c.f.mu.Unlock()
}

func (c *claimPath) planned() proto.PromoteParams { return c.r.params(proto.PromotePlanned) }

// wantOrder checks the events hold want as a subsequence, in order.
func wantOrder(t *testing.T, ev []string, want ...string) {
	t.Helper()
	i := 0
	for _, e := range ev {
		if i < len(want) && e == want[i] {
			i++
		}
	}
	if i != len(want) {
		t.Errorf("events %q\nwant, in this order: %q (stopped at %q)", ev, want, want[i])
	}
}

func index(ev []string, e string, from int) int {
	for i := from; i < len(ev); i++ {
		if ev[i] == e {
			return i
		}
	}
	return -1
}

func countEv(ev []string, e string) (n int) {
	for _, x := range ev {
		if x == e {
			n++
		}
	}
	return n
}

// wantClaimOrder is the order of the opening rule on a successful run
// (spec 6.2, TestClaimStepOrder): pre-claim read, claim, lease polls, the
// last read on the claim session (lease free first, then the sign, the marker
// and the flags), the record, the check, the check again, the opening
// statements, and only then the release.
func wantClaimOrder(t *testing.T, ev []string, stage bool) {
	t.Helper()
	wantOrder(t, ev, "pre-claim read", "GET_LOCK claim", "lease-free?")
	// The last read is the one that starts with IS_FREE_LOCK right before the
	// sign: find it, and read the lease before the marker and the flags in it.
	sign := index(ev, "sign?", 0)
	if sign < 1 || ev[sign-1] != "lease-free?" {
		t.Fatalf("no last read that starts with the lease: %q", ev)
	}
	last := ev[sign-1:]
	wantOrder(t, last, "lease-free?", "sign?", "grants", "lease-free?", "lease-holder?", "flags")
	rec := index(ev, "record", sign)
	if rec < 0 {
		t.Fatalf("no record after the last read: %q", ev)
	}
	if index(ev, "claim-owned?", 0) < rec {
		t.Errorf("a check before the record was written: %q", ev)
	}
	wantOrder(t, ev[rec:], "record", "claim-owned?", "claim-owned?")
	if n := countEv(ev, "claim-owned?"); n != 2 {
		t.Errorf("%d checks of the claim, want exactly 2: %q", n, ev)
	}
	if stage {
		wantOrder(t, ev[rec:], "claim-owned?", "before-open", "claim-owned?")
	}
	wantOrder(t, ev[rec:], "claim-owned?", "claim-owned?", "open: "+setReadOnlyOff, "open: SET PERSIST super_read_only = OFF", "RELEASE_LOCK claim")
	if i := index(ev, "RELEASE_LOCK claim", 0); i < index(ev, "open: SET PERSIST super_read_only = OFF", 0) {
		t.Errorf("the claim was released before the opening statements ended: %q", ev)
	}
}

// TestClaimStepOrder: the order of a planned promote over a -u marker on its
// first-opening path (openWrites), end to end.
func TestClaimStepOrder(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000c1")
	c.holdPolls.Store(2)
	c.preFree.Store(false)
	r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
	wantClaimOrder(t, c.seq.all(), true)
	if n := countEv(c.seq.all(), "GET_LOCK claim"); n != 1 {
		t.Errorf("%d claims taken", n)
	}
	// The poll that read the lease held went on: more than one IS_FREE_LOCK before the last read.
	ev := c.seq.all()
	if n := countEv(ev[:index(ev, "sign?", 0)], "lease-free?"); n < 3 {
		t.Errorf("%d lease polls before the last read, want the 2 held ones and the free one: %q", n, ev)
	}
}

// TestClaimReleasedOnlyAfterOpenStatement: no opening statement has the claim
// released before it, and an opening statement that fails leaves the claim
// released after it as well.
func TestClaimReleasedOnlyAfterOpenStatement(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000c2")
	// The first opening statement answers an error packet and the server stays read-only: restore.
	c.openErr = &mysqldrv.MySQLError{Number: 1231, Message: "Variable can't be set to the value"}
	d := r.run(c.planned())
	r.wantFailed(d, "SET PERSIST read_only = OFF")
	ev := c.seq.all()
	o, rel := index(ev, "open: "+setReadOnlyOff, 0), index(ev, "RELEASE_LOCK claim", 0)
	if o < 0 || rel < o {
		t.Errorf("the claim was released (%d) before the opening statement (%d): %q", rel, o, ev)
	}
}

// TestRecheckFailsEachConditionOnPath: a check that fails (right after the
// record, or right before the opening statement) sends no opening statement,
// runs restore (the candidate is as it was found), and says P398f.
func TestRecheckFailsEachConditionOnPath(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000d0")
	c.blockOpen.Store(true)
	want := func() string { return fmt.Sprintf(wantClaimFailed, r.source, 20, wantCauseClaimGone) }
	for i, cell := range []struct {
		label string
		at    int
		set   func(f *peerFake)
	}{
		{"claim not own, right after the record", 1, func(f *peerFake) { f.ownsOf = i64(0) }},
		{"claim not own, before the opening statement", 2, func(f *peerFake) { f.ownsOf = i64(0) }},
		{"marker nobody, before the opening statement", 2, func(f *peerFake) { f.grants = [][]string{{usageLine, lockLine(mysql.NobodyMarker)}} }},
		{"a flag OFF, before the opening statement", 2, func(f *peerFake) { f.flagsOff = true }},
	} {
		c.setNonce(fmt.Sprintf("00000000000000d%d", i+1))
		c.checks.Store(0)
		c.f.mu.Lock()
		c.f.ownsOf, c.f.flagsOff = i64(1), false
		c.f.mu.Unlock()
		at, set := cell.at, cell.set
		c.onCheck = func(n int, f *peerFake) {
			if n == at {
				set(f)
			}
		}
		d := r.run(c.planned())
		if d.OK || d.Error != want() {
			t.Fatalf("%s: promote = ok %v, %q\nwant %q", cell.label, d.OK, d.Error, want())
		}
		if n := c.opened.Load(); n != 0 {
			t.Fatalf("%s: %d opening statements sent", cell.label, n)
		}
		r.wantFailed(d, wantCauseClaimGone) // flags ON/ON, replication running again, pins as before
		ev := c.seq.all()
		if index(ev, "RELEASE_LOCK claim", 0) < 0 {
			t.Errorf("%s: the claim was not released: %q", cell.label, ev)
		}
	}
}

// TestClaimOrderEveryOpeningPath: openWrites (the verified path), openOwnWrites
// (the master in fact) and openNoChannel (a channel-less server with a record)
// each take the claim on a -u marker, in the same order.
func TestClaimOrderEveryOpeningPath(t *testing.T) {
	t.Run("openWrites", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		c := newClaimPath(t, r, "00000000000000e1")
		r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
		wantClaimOrder(t, c.seq.all(), true)
	})
	t.Run("openOwnWrites", func(t *testing.T) {
		r, _ := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, true)
		c := newClaimPath(t, r, r.nonce)
		d := r.runExpired()
		if !d.OK {
			t.Fatalf("promote = %q", d.Error)
		}
		wantClaimOrder(t, c.seq.all(), false)
		wantFlags(t, r.replica, "after the promote", runFlags{})
	})
	t.Run("openNoChannel", func(t *testing.T) {
		r := noChannelRig(t)
		c := newClaimPath(t, r, r.nonce)
		d := r.run(c.planned())
		if !d.OK {
			t.Fatalf("promote = %q", d.Error)
		}
		wantClaimOrder(t, c.seq.all(), false)
		wantFlags(t, r.replica, "after the promote", runFlags{})
	})
}

// TestRekeyContinuesWithClaim: a record with key n beside a -u lock for this
// server with another key n2 is re-keyed, and the run goes on with the claim
// for n2.
func TestRekeyContinuesWithClaim(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.liveRecord(t, rekeyOldNonce)
	c := newClaimPath(t, r, rekeyNewNonce)
	r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
	if !r.ev.logged("dipindah ke kunci promote yang baru") {
		t.Error("the re-key did not happen (P326)")
	}
	wantClaimOrder(t, c.seq.all(), true)
	if got := c.claims.Load(); got != 1 {
		t.Errorf("%d claims", got)
	}
}

// TestLeaseFreeSkipsMarginCheck (C2): with the lease free the lock's end does
// not matter (it may be nil or past); with the lease held and under two minutes
// left the run is refused before any claim.
func TestLeaseFreeSkipsMarginCheck(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000f1")
	c.preFree.Store(false)
	p := c.planned()
	sec := 30
	p.LockRemainingSec = &sec
	d := r.run(p)
	r.wantFailed(d, "tenggat kunci master hampir habis; ulangi promote")
	if c.claims.Load() != 0 {
		t.Fatalf("%d claims taken before the margin check refused", c.claims.Load())
	}
	// Lease free, the lock's end in the past: passes.
	c.preFree.Store(true)
	none := -600
	p.LockRemainingSec = &none
	r.wantPromoted(promoteResult(t, r.run(p)), proto.PromotePlanned)
	if c.claims.Load() != 1 {
		t.Errorf("%d claims", c.claims.Load())
	}
}

// TestCapFullBeforeClaimOnPath (N4): the list at its limit is P407 with the
// lease held and P407b with it free, both with no claim taken and the
// candidate untouched; a list that fills after the pre-claim read is P407b.
func TestCapFullBeforeClaimOnPath(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000a2")
	list := filepath.Join(r.dir, mysql.UsedNoncesFile)
	// Fills while the claim is taken: after the last pre-claim read.
	restore := mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		c.claims.Add(1)
		fillUsedList(t, r.dir)
		return mysql.NewClaimOn(c.f.conn(t)), nil
	})
	d := r.run(c.planned())
	restore()
	r.wantFailed(d, "")
	if want := fmt.Sprintf(wantUsedListFullClaimed, list); d.Error != want {
		t.Fatalf("list grown after the pre-claim read: %q\nwant P407b %q", d.Error, want)
	}
	// The list is full now: with the lease held, P407; free, P407b; no claim in either.
	c.claims.Store(0)
	t.Cleanup(mysql.SetOpenClaim(func(context.Context, proto.PeerCred) (*mysql.ClaimSession, error) {
		c.claims.Add(1)
		return nil, errors.New("a claim was taken with the list full")
	}))
	c.preFree.Store(false)
	d = r.run(c.planned())
	r.wantFailed(d, "")
	if want := fmt.Sprintf(wantUsedListFull, list); d.Error != want {
		t.Errorf("lease held: %q\nwant P407 %q", d.Error, want)
	}
	c.preFree.Store(true)
	d = r.run(c.planned())
	r.wantFailed(d, "")
	if want := fmt.Sprintf(wantUsedListFullClaimed, list); d.Error != want {
		t.Errorf("lease free: %q\nwant P407b %q", d.Error, want)
	}
	if c.claims.Load() != 0 {
		t.Errorf("%d claims taken", c.claims.Load())
	}
}

// TestBootChangedAfterLeaseFreeP421: the old master's start time changing seen
// on the claim session after the lease read free is P421, verbatim, with no
// P422 after it and nothing opened; the same change seen in the pre-claim
// check is P370 as today.
func TestBootChangedAfterLeaseFreeP421(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	c := newClaimPath(t, r, "00000000000000b3")
	c.blockOpen.Store(true)
	// Seen on the claim session: the old master's start lock is in force and its start differs.
	c.f.mu.Lock()
	c.f.init = ruleStartLock
	c.f.mu.Unlock()
	d := r.run(c.planned())
	if want := fmt.Sprintf(wantBootChangedAfterLease, r.source); d.OK || d.Error != want {
		t.Fatalf("promote = ok %v, %q\nwant P421 %q", d.OK, d.Error, want)
	}
	if strings.Contains(d.Error, "Master lama sudah melepas kunci sewanya") {
		t.Error("P422 follows P421")
	}
	r.wantFailed(d, "")
	if c.opened.Load() != 0 {
		t.Error("an opening statement was sent")
	}
	if index(c.seq.all(), "RELEASE_LOCK claim", 0) < 0 {
		t.Error("the claim was not released")
	}
	// Seen in the pre-claim check with the lease HELD: P370 as today, no claim.
	// With the lease FREE (R246) it is P421, without P422, and no claim.
	for _, free := range []bool{false, true} {
		c2 := newClaimPath(t, r, fmt.Sprintf("00000000000000b%d", 4+btoi(free)))
		c2.preFree.Store(free)
		c2.claims.Store(0)
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			if sign != "" && st.Reachable {
				st.InitFile, st.BootEpoch = ruleStartLock, ruleBootAt+3600
			}
		})
		want := fmt.Sprintf(wantBootChangedLast, r.source)
		if free {
			want = fmt.Sprintf(wantBootChangedAfterLease, r.source)
		}
		d = r.run(c2.planned())
		if d.OK || d.Error != want {
			t.Fatalf("pre-claim, lease free %v: promote = ok %v, %q\nwant %q", free, d.OK, d.Error, want)
		}
		if c2.claims.Load() != 0 {
			t.Errorf("%d claims taken before the pre-claim check passed", c2.claims.Load())
		}
	}
}

// TestClaimAgainstRealOldMaster: the old master is a real mysqld. The test
// plays its agent: a -u marker on dbpanel_repl and the lease lock held on an
// admin session. The candidate takes a real claim, waits, and opens after the
// lease is released; with the lease never released it gives up with P398
// after the budget and stays a replica.
func TestClaimAgainstRealOldMaster(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, nonce string) (*promoteRig, *claimPath, *sql.Conn, string) {
		r := newPromoteRig(t)
		admin, err := r.mdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Close() })
		boot, err := mysql.ReadBootEpoch(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		c := newClaimPath(t, r, nonce)
		m := c.marker()
		m.Boot = boot
		// The scripted pre-claim reads and the real claim session see the same marker.
		overlayMarked(t, func(sign string, _ int, st *mysql.PeerState) {
			if st.Reachable {
				markerIs(m)(st)
				st.LeaseRead, st.LeaseFree = true, false
			}
		})
		// markPromote still validates the 62-character form only (Task 15), so the grant is written directly.
		var host string
		if err := r.mdb.QueryRowContext(ctx, "SELECT Host FROM mysql.user WHERE User = 'dbpanel_repl' LIMIT 1").Scan(&host); err != nil {
			t.Fatalf("find the replication account: %v", err)
		}
		execAll(t, r.mdb, "GRANT SELECT ON `"+uName(m)+"`.* TO `dbpanel_repl`@`"+host+"`")
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		lease := "dbp-sewa-" + nonce
		var got int
		if err := admin.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", lease).Scan(&got); err != nil || got != 1 {
			t.Fatalf("hold the lease: %v %d", err, got)
		}
		t.Cleanup(mysql.SetOpenClaim(mysql.RealOpenClaim))
		return r, c, admin, lease
	}
	t.Run("lease released", func(t *testing.T) {
		r, c, admin, lease := setup(t, "00000000000000aa")
		t.Cleanup(mysql.SetClaimTiming(20*time.Millisecond, 30*time.Second))
		go func() {
			time.Sleep(1500 * time.Millisecond)
			admin.ExecContext(ctx, "DO RELEASE_LOCK(?)", lease)
		}()
		r.wantPromoted(promoteResult(t, r.run(c.planned())), proto.PromotePlanned)
		var free int
		if err := r.mdb.QueryRowContext(ctx, "SELECT IS_FREE_LOCK('dbpanel_promote_claim')").Scan(&free); err != nil || free != 1 {
			t.Errorf("claim after the opening: free=%d err=%v", free, err)
		}
	})
	t.Run("lease never released", func(t *testing.T) {
		r, c, _, _ := setup(t, "00000000000000ab")
		t.Cleanup(mysql.SetClaimTiming(20*time.Millisecond, 2*time.Second))
		d := r.run(c.planned())
		if d.OK || !strings.Contains(d.Error, "klaim di master lama") || !strings.Contains(d.Error, "kunci sewa di master lama masih dipegang sambungan id") {
			t.Fatalf("promote = ok %v, %q", d.OK, d.Error)
		}
		var ro int
		if err := r.rdb.QueryRowContext(ctx, "SELECT @@GLOBAL.super_read_only").Scan(&ro); err != nil || ro != 1 {
			t.Errorf("candidate super_read_only=%d err=%v", ro, err)
		}
		var free int
		r.mdb.QueryRowContext(ctx, "SELECT IS_FREE_LOCK('dbpanel_promote_claim')").Scan(&free)
		if free != 1 {
			t.Error("claim left held")
		}
	})
}

// TestNoChannelFinalReadGTIDBehind (R245, R247): on openNoChannel the old
// master read on the claim session after the lease read free holds a
// transaction this server lacks: no opening statement, no record, the claim
// released. Without transactions of its own the text is P445; with some it is
// textOwnBehind. Neither promises a panel opening.
func TestNoChannelFinalReadGTIDBehind(t *testing.T) {
	const extra = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-3"
	for _, ownCase := range []bool{false, true} {
		name := map[bool]string{false: "no own transactions", true: "own transactions"}[ownCase]
		t.Run(name, func(t *testing.T) {
			r := noChannelRig(t)
			c := newClaimPath(t, r, r.nonce)
			c.blockOpen.Store(true)
			own := ""
			if ownCase {
				// A transaction of this server's own, which the old master's set lacks.
				own = "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee:1-2"
				execAll(t, r.rdb, "SET GLOBAL gtid_purged = '+"+own+"'")
			}
			c.f.mu.Lock()
			c.f.gtid = extra
			if !ownCase {
				c.f.gtid = gtidExecuted(t, r.rdb) + "," + extra
			}
			c.f.mu.Unlock()
			var want string
			if ownCase {
				want = mysql.TextOwnBehind(r.source, gtidExecuted(t, r.rdb), extra)
			} else {
				want = fmt.Sprintf(wantBehindOnlyAfterLease, r.source, extra)
			}
			d := r.run(c.planned())
			if d.OK || d.Error != want {
				t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
			}
			if !ownCase && strings.Contains(d.Error, "memuat transaksi") {
				t.Errorf("says this server holds transactions: %q", d.Error)
			}
			if strings.Contains(d.Error, "halaman masternya") || strings.Contains(d.Error, "panel membuka") {
				t.Errorf("the text promises a panel opening: %q", d.Error)
			}
			if n := c.opened.Load(); n != 0 {
				t.Errorf("%d opening statements sent", n)
			}
			ev := c.seq.all()
			if index(ev, "RELEASE_LOCK claim", 0) < 0 {
				t.Errorf("the claim was not released: %q", ev)
			}
			if index(ev, "record", 0) >= 0 {
				t.Errorf("the record was written before the refusal: %q", ev)
			}
		})
	}
}

// TestLeaseFreeTextsAtSteps1And3 (R246): a -u marker whose lease read free
// never gets a text that promises a panel opening or a new promote from the
// old master's page, at the first read (step 1) or the last read before the
// claim (step 3): P421 replaces P370, P443's form replaces P369, P444 replaces
// P325/P371. With the lease held, not read, or the 62-character form, today's
// texts stay.
func TestLeaseFreeTextsAtSteps1And3(t *testing.T) {
	const spent = "00000000000000b2"
	lease := func(m mysql.PromoteMarker, free, read bool, boot int64, initFile string) mysql.PeerState {
		s := markedState(m)
		s.LeaseRead, s.LeaseFree = read, free
		s.InitFile, s.BootEpoch = initFile, boot
		return s
	}
	u := claimU(spent)
	bootU := claimU("00000000000000a1")
	legacy := ruleLock(ruleSelfUUID, spent, ruleBootAt)
	newDriver := func(content string) (*mysql.Driver, string) {
		d, dir := rulesDriverLegacy(t)
		if content != "" {
			writeRaw(t, dir, mysql.UsedNoncesFile, content)
		}
		return d, filepath.Join(dir, mysql.UsedNoncesFile)
	}
	for _, last := range []bool{false, true} {
		step := map[bool]string{false: "step 1", true: "step 3"}[last]
		d, path := newDriver(spent + "\n")
		dBad, badPath := newDriver("bukan-nomor\n")
		_, badErr := dBad.Pins().NonceUsed(spent)
		type cell struct {
			label string
			d     *mysql.Driver
			st    mysql.PeerState
			want  string
		}
		pickT := func(first, lastT string) string {
			if last {
				return lastT
			}
			return first
		}
		cells := []cell{
			{"nonce used, lease free", d, lease(u, true, true, ruleBootAt, ""), fmt.Sprintf(wantNonceUsedAfterLease, ruleOldKey)},
			{"nonce used, lease held", d, lease(u, false, true, ruleBootAt, ""), fmt.Sprintf(pickT(wantNonceUsed, wantNonceUsedLast), ruleOldKey)},
			{"nonce used, lease not read", d, lease(u, false, false, ruleBootAt, ""), fmt.Sprintf(pickT(wantNonceUsed, wantNonceUsedLast), ruleOldKey)},
			{"nonce used, 62-character", d, lease(legacy, true, true, ruleBootAt, ""), fmt.Sprintf(pickT(wantNonceUsed, wantNonceUsedLast), ruleOldKey)},
			{"start time changed, lease free", d, lease(bootU, true, true, ruleBootAt+3600, ruleStartLock), fmt.Sprintf(wantBootChangedAfterLease, ruleOldKey)},
			{"start time changed, lease held", d, lease(bootU, false, true, ruleBootAt+3600, ruleStartLock), fmt.Sprintf(pickT(wantBootChanged, wantBootChangedLast), ruleOldKey)},
		}
		_ = path
		cells = append(cells,
			cell{"used list unreadable, lease free", dBad, lease(claimU("00000000000000a1"), true, true, ruleBootAt, ""), fmt.Sprintf(wantUsedListUnreadAfterLease, badPath, badErr)},
			cell{"used list unreadable, lease held", dBad, lease(claimU("00000000000000a1"), false, true, ruleBootAt, ""), fmt.Sprintf(pickT(wantUsedListUnread, wantUsedListUnreadLast), badPath, badErr)},
		)
		for _, c := range cells {
			err := c.d.FirstOpeningCheck(c.st, ruleSelfUUID, ruleOldKey, last)
			if err == nil || err.Error() != c.want {
				t.Errorf("%s, %s:\n got %v\nwant %q", step, c.label, err, c.want)
				continue
			}
			if strings.HasSuffix(c.label, "lease free") {
				for _, bad := range []string{"panel membuka", "Buka kunci promote", "dari halaman masternya"} {
					if strings.Contains(err.Error(), bad) {
						t.Errorf("%s, %s: names %q", step, c.label, bad)
					}
				}
			}
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

const (
	wantMarkerOtherKeyFree         = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote tidak dilanjutkan. ` + wantExitAfterLease
	wantRekeyRecordWriteFailedFree = `catatan promote server ini tidak bisa dipindahkan ke kunci promote yang baru (%v); catatan itu tetap memuat kunci lama, yang sudah dicatat terpakai, dan promote ditolak. ` + wantExitAfterLease
	wantRekeyRecordChangedFree     = `catatan promote server ini berubah selagi dipindahkan ke kunci promote yang baru (dihapus atau diganti oleh yang lain), dan kunci lamanya sudah dicatat terpakai; tidak ada yang ditulis ke catatan itu dan promote ditolak. ` + wantExitAfterLease
)

// TestMarkerOtherKeyLeaseFree (R248): P337 of the finishing rule, for a -u
// marker with another key: P448 when its lease read free, today's text when it
// read held, was not read, or the marker is the 62-character form.
func TestMarkerOtherKeyLeaseFree(t *testing.T) {
	rec := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, At: time.Now().UTC(), Nonce: "00000000000000a1"}
	st := func(m mysql.PromoteMarker, free, read bool) mysql.PeerState {
		s := markedState(m)
		s.LeaseRead, s.LeaseFree = read, free
		return s
	}
	d, _ := rulesDriver(t)
	other := claimU("00000000000000a2")
	legacy := ruleLock(ruleSelfUUID, "00000000000000a2", ruleBootAt)
	for _, c := range []struct {
		label string
		st    mysql.PeerState
		want  string
	}{
		{"lease free", st(other, true, true), fmt.Sprintf(wantMarkerOtherKeyFree, ruleOldKey)},
		{"lease held", st(other, false, true), fmt.Sprintf(wantMarkerOtherKey, ruleOldKey)},
		{"lease not read", st(other, false, false), fmt.Sprintf(wantMarkerOtherKey, ruleOldKey)},
		{"62-character", st(legacy, true, true), fmt.Sprintf(wantMarkerOtherKey, ruleOldKey)},
	} {
		err := d.RuleCheck(mysql.RuleFinishing, rec, c.st, ruleSelfUUID, ruleOldKey, false)
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: err %v\nwant %q", c.label, err, c.want)
		}
		if c.label == "lease free" && err != nil && (strings.Contains(err.Error(), "promote terencana lagi") || strings.Contains(err.Error(), "Start replika")) {
			t.Errorf("%s: still names the old exit: %v", c.label, err)
		}
	}
}

// TestRekeyFailureTextsLeaseFree (R248): P338 and P366 of the re-key, for a -u
// read that saw the lease free (P446, P447) and held (today's texts).
func TestRekeyFailureTextsLeaseFree(t *testing.T) {
	for _, free := range []bool{true, false} {
		side := map[bool]string{true: "lease free", false: "lease held"}[free]
		t.Run("write fails, "+side, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			r.liveRecord(t, rekeyOldNonce)
			c := newClaimPath(t, r, rekeyNewNonce)
			c.preFree.Store(free)
			t.Cleanup(mysql.SetWritePromotingFile(func(string, any) error { return errors.New("disk penuh") }))
			want := fmt.Sprintf(wantRekeyRecordWriteFailed, errors.New("disk penuh"))
			if free {
				want = fmt.Sprintf(wantRekeyRecordWriteFailedFree, errors.New("disk penuh"))
			}
			d := r.run(c.planned())
			if d.OK || !strings.Contains(d.Error, want) {
				t.Fatalf("promote = ok %v, %q\nwant it to hold %q", d.OK, d.Error, want)
			}
		})
		t.Run("record changed, "+side, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			r.liveRecord(t, rekeyOldNonce)
			c := newClaimPath(t, r, rekeyNewNonce)
			c.preFree.Store(free)
			t.Cleanup(mysql.SetPromoteCrash(func(s string) {
				if s == "rekey-after-list" {
					os.Remove(filepath.Join(r.dir, mysql.PromotingFile))
				}
			}))
			want := wantRekeyRecordChanged
			if free {
				want = wantRekeyRecordChangedFree
			}
			d := r.run(c.planned())
			if d.OK || d.Error != want {
				t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
			}
		})
	}
}
