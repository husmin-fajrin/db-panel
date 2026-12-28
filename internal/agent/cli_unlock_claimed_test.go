package agent

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Tests of root's unlock-master on a candidate's promote lock (spec 6.4, CLI
// items 1 to 6). No MySQL runs here: the flow is shown MySQL's answers by a
// fake session (fakeSession), and the reads of the claim state by a fake
// database/sql driver (fakesql_test.go). The tests that start a real mysqld
// are in drivers/mysql/cli_claim_test.go and the existing real-server tests
// of cli_test.go.

const (
	testCandUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testNonce    = "0123456789abcdef"
	testBoot     = int64(1700000000)

	// P419 and P418a, as the spec gives them (the mysql package keeps them
	// unexported).
	wantP419  = "catatan bekas replika tidak bisa ditulis di server ini (%v), jadi perintah ini ditolak dan tidak ada yang diubah: replikasi dan peran server ini tetap seperti sebelumnya. Perbaiki sebabnya (lihat log agent), lalu ulangi langkah ini dari panel"
	wantP418a = "server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (%v), dan selama tanda itu ada, kandidat promote lama bisa menerima server ini sebagai master yang terkunci. Agent mencoba menggantinya setiap 30 detik. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_cek (lihat log agent), atau jalankan di server ini sudo dbpanel agent unlock-master tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"
)

// claimRuleLock is a candidate's lock as lockForPromote writes it under the
// lease and claim rules (spec 6.1).
func claimRuleLock() mysql.PromoteLock {
	return mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		CandidateUUID: testCandUUID, Nonce: testNonce, Boot: testBoot,
		ClaimRule: 1, LeaseConn: 42, LeaseStart: time.Unix(testBoot, 0).UTC()}
}

// fakeSession is MySQL as the flow sees it. Every call is recorded; probe,
// when set, runs at the start of each call.
type fakeSession struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string
	probe func(call string)

	state    mysql.ClaimState // answer of ClaimState (CandidateUUID filled from the lock when empty)
	stateErr error

	nobody      *nobodyFailure // nil: written
	nobodyAfter bool           // what NobodyWritten reads after a failure

	claimHolder holderInfo // who holds the claim now (ClaimHolder, and TakeClaim when held)
	claimHeld   bool
	claimTaken  bool // TakeClaim succeeds (the claim was free)
	claimErr    error
	released    bool

	backup     holderInfo
	backupHeld bool

	waitHolder holderInfo // WaitClaimFree: who still holds it when not free
	waitBusy   bool       // the claim is not free
	waitErr    error
	waitDelay  time.Duration
	waitedFor  time.Duration

	openErr error
	lockErr error
	ro, sro bool   // flags read now (set both false by a successful OpenWrites)
	onOpen  func() // called as OpenWrites is entered
	flagErr error
	opened  bool

	marker markerState
	closed int

	forcedErr   error // RecordForced's answer, and what it was given
	forcedShown mysql.LeftoverNote
	forcedLock  mysql.PromoteLock
	// pool is what Pool answers: the pool the conversion of the armed record
	// reads MySQL on after "ya" (nil: none, as with MySQL not read).
	pool *sql.DB
}

func (f *fakeSession) rec(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	probe := f.probe
	f.mu.Unlock()
	if probe != nil {
		probe(call)
	}
}

func (f *fakeSession) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, call)
}

func (f *fakeSession) index(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Index(f.calls, call)
}

func (f *fakeSession) ClaimState(_ context.Context, l mysql.PromoteLock) (mysql.ClaimState, error) {
	f.rec("ClaimState")
	cs := f.state
	if cs.CandidateUUID == "" {
		cs.CandidateUUID = l.CandidateUUID
	}
	if cs.PanelAddr == "" {
		cs.PanelAddr = l.Candidate
	}
	return cs, f.stateErr
}

func (f *fakeSession) NobodyFirst(context.Context) *nobodyFailure {
	f.rec("NobodyFirst")
	return f.nobody
}

func (f *fakeSession) NobodyWritten(context.Context) (bool, error) {
	f.rec("NobodyWritten")
	return f.nobodyAfter, nil
}

func (f *fakeSession) ClaimHolder(context.Context) (holderInfo, bool, error) {
	f.rec("ClaimHolder")
	return f.claimHolder, f.claimHeld, nil
}

func (f *fakeSession) BackupHolder(context.Context) (holderInfo, bool, error) {
	f.rec("BackupHolder")
	return f.backup, f.backupHeld, nil
}

func (f *fakeSession) WaitClaimFree(_ context.Context, wait time.Duration) (holderInfo, bool, error) {
	f.rec("WaitClaimFree")
	f.waitedFor = wait
	time.Sleep(f.waitDelay)
	if f.waitErr != nil {
		return holderInfo{}, false, f.waitErr
	}
	if f.waitBusy {
		return f.waitHolder, false, nil
	}
	return holderInfo{}, true, nil
}

type fakeClaim struct{ f *fakeSession }

func (c fakeClaim) Release() {
	c.f.rec("ReleaseClaim")
	c.f.released = true
}

func (f *fakeSession) TakeClaim(context.Context) (unlockClaim, bool, error) {
	f.rec("TakeClaim")
	if f.claimErr != nil {
		return nil, false, f.claimErr
	}
	if !f.claimTaken {
		return nil, false, nil
	}
	return fakeClaim{f}, true, nil
}

func (f *fakeSession) OpenWrites(_ context.Context, c unlockClaim) error {
	if f.onOpen != nil {
		f.onOpen()
	}
	if c != nil {
		f.rec("OpenWrites+claim")
	} else {
		f.rec("OpenWrites")
	}
	if f.openErr != nil {
		return f.openErr
	}
	f.opened, f.ro, f.sro = true, false, false
	return nil
}

func (f *fakeSession) LockWrites(context.Context) error {
	f.rec("LockWrites")
	if f.lockErr == nil {
		f.ro, f.sro = true, true
	}
	return f.lockErr
}

func (f *fakeSession) Flags(context.Context) (bool, bool, error) {
	f.rec("Flags")
	return f.ro, f.sro, f.flagErr
}

func (f *fakeSession) Marker(context.Context) markerState {
	f.rec("Marker")
	return f.marker
}

func (f *fakeSession) RecordForced(_ context.Context, shown mysql.LeftoverNote, l mysql.PromoteLock) error {
	f.rec("RecordForced")
	f.forcedShown, f.forcedLock = shown, l
	return f.forcedErr
}

func (f *fakeSession) MarkerStep(context.Context) error {
	f.rec("MarkerStep")
	return nil
}

func (f *fakeSession) Close() { f.closed++ }

func (f *fakeSession) Pool() *sql.DB { return f.pool }

// oldAgentP404 is P404 and its newline as a lock of an older agent (no claim
// rule) shows it to root, with no replica seen; it points the seen file at an
// empty place.
func oldAgentP404(t *testing.T, l mysql.PromoteLock) string {
	t.Helper()
	setVar(t, &cliSeenPath, filepath.Join(t.TempDir(), "replicas-seen"))
	return wantP404Text("tidak diketahui", wantP404OldAgent, l.Candidate, "tidak ada") + "\n"
}

// useFakeSession installs a fake session (unclaimed, flags 1 1) and the seams
// that keep the command off a real server; for tests outside this file.
func useFakeSession(t *testing.T) *fakeSession {
	t.Helper()
	fs := &fakeSession{t: t, ro: true, sro: true}
	setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return fs, nil })
	setVar(t, &takeCLIUnlockSign, func(context.Context, mysql.Host) (*mysql.CLIUnlockSign, string, bool, error) {
		return nil, "", false, nil
	})
	setVar(t, &unlockClaimWait, 40*time.Millisecond)
	setVar(t, &cliSeenPath, filepath.Join(t.TempDir(), "replicas-seen"))
	return fs
}

// unlockRig is an agent directory with a fake MySQL.
type unlockRig struct {
	t    *testing.T
	dir  string
	p    *mysql.Pins
	fs   *fakeSession
	seen string
}

// newUnlockRig pins role (none when "") and writes l (none when it has no
// candidate); the fake session answers "unclaimed, flags 1 1".
func newUnlockRig(t *testing.T, role string, l mysql.PromoteLock) *unlockRig {
	t.Helper()
	dir := t.TempDir()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if role != "" && role != "unassigned" {
		if err := p.SetRole(role); err != nil {
			t.Fatal(err)
		}
	}
	if l.Candidate != "" {
		if err := p.WriteLock(l); err != nil {
			t.Fatal(err)
		}
	}
	fs := &fakeSession{t: t, ro: true, sro: true}
	setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return fs, nil })
	setVar(t, &takeCLIUnlockSign, func(context.Context, mysql.Host) (*mysql.CLIUnlockSign, string, bool, error) {
		return nil, "", false, nil
	})
	setVar(t, &cliMySQLHost, func(string) (mysql.Host, error) { return lazyHost{}, nil })
	setVar(t, &unlockClaimWait, 40*time.Millisecond)
	seen := filepath.Join(t.TempDir(), "replicas-seen")
	setVar(t, &cliSeenPath, seen)
	return &unlockRig{t: t, dir: dir, p: p, fs: fs, seen: seen}
}

func (r *unlockRig) claimed(cause string) {
	r.fs.state = mysql.ClaimState{Claimed: true, Cause: cause}
}

// run is "unlock-master" with args and input; the stdout and stderr it wrote.
func (r *unlockRig) run(input string, args ...string) (int, string, string) {
	r.t.Helper()
	var stdout, stderr bytes.Buffer
	code := mainUnlockMaster(append([]string{"--dir", r.dir}, args...), strings.NewReader(input), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func (r *unlockRig) lock() (mysql.PromoteLock, bool) {
	r.t.Helper()
	l, ok, err := r.p.ReadLock()
	if err != nil {
		r.t.Fatal(err)
	}
	return l, ok
}

func (r *unlockRig) flockFree() bool {
	r.t.Helper()
	f, err := os.OpenFile(filepath.Join(r.dir, mysql.LockFlockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false
		}
		r.t.Fatal(err)
	}
	return true
}

// p404 is P404 for the lock l, cause and seen text.
func wantP404Text(uuid, cause, panel, seen string) string {
	return fmt.Sprintf(wantP404, uuid, cause, panel, seen, uuid)
}

// wantP404NonMasterText is P404 as it reads on a role that is not master
// (R256): its last sentence differs.
func wantP404NonMasterText(uuid, cause, panel, seen string) string {
	t := wantP404Text(uuid, cause, panel, seen)
	i := strings.Index(t, "Sesudah ya, perintah ini mengganti")
	return t[:i] + "Sesudah ya, perintah ini hanya menghapus berkas kunci; MySQL server ini tidak dibuka dan tidak diubah, termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap menuntut tanda itu diganti lebih dulu. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
}

func askC9(l mysql.PromoteLock) string {
	return fmt.Sprintf(unlockC9, l.Candidate, l.Deadline.Local().Format(time.RFC3339))
}

// ---- the state read (fake database/sql) ----

// stateRig is a fake server for ReadClaimState: claimHolder is IS_USED_LOCK of
// the claim, leaseHolder of the lease (0: NULL), up the Uptime read (-1:
// NULL) and now the server clock.
type stateRig struct {
	f                        *fakeSQL
	claimHolder, leaseHolder int64
	up                       int64
	now                      int64
}

func newStateRig(t *testing.T, l mysql.PromoteLock) (*stateRig, *realUnlockSession) {
	t.Helper()
	db, f := newFakeSQL(t)
	sr := &stateRig{f: f, now: testBoot + 3600, up: 3600, leaseHolder: int64(l.LeaseConn)}
	f.on("IS_USED_LOCK", func(args []driver.NamedValue) (fakeRows, error) {
		name, _ := args[0].Value.(string)
		v := sr.leaseHolder
		if name == "dbpanel_promote_claim" {
			v = sr.claimHolder
		}
		if v == 0 {
			return fakeRows{[]string{"v"}, [][]driver.Value{{nil}}}, nil
		}
		return fakeRows{[]string{"v"}, [][]driver.Value{{v}}}, nil
	})
	f.on("information_schema.PROCESSLIST", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"USER", "HOST"}, [][]driver.Value{{"app", "10.0.0.9:51234"}}}, nil
	})
	f.on("UNIX_TIMESTAMP", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"v"}, [][]driver.Value{{sr.now}}}, nil
	})
	f.on("SHOW GLOBAL STATUS LIKE 'Uptime'", func([]driver.NamedValue) (fakeRows, error) {
		if sr.up < 0 {
			return fakeRows{[]string{"Variable_name", "Value"}, [][]driver.Value{{"Uptime", nil}}}, nil
		}
		return fakeRows{[]string{"Variable_name", "Value"}, [][]driver.Value{{"Uptime", sr.up}}}, nil
	})
	p, err := mysql.LoadPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return sr, newRealUnlockSession(db, p, nil)
}

// TestUnlockLeaseStartMismatchClaimed (spec 6.4 CLI 1, Mn-b): the lease is
// judged from outside; MySQL's start time now (NOW() - Uptime) differing from
// LeaseStart by more than five seconds, a lease no longer held by LeaseConn,
// and a read that gives NULL all mean claimed. The same server with a start
// time within the margin and the lease where it was is not.
func TestUnlockLeaseStartMismatchClaimed(t *testing.T) {
	l := claimRuleLock()
	cases := []struct {
		name    string
		mut     func(*stateRig)
		claimed bool
		cause   string
	}{
		{"start time within the margin", func(sr *stateRig) { sr.up = 3600 + 4 }, false, ""},
		{"start time differs", func(sr *stateRig) { sr.up = 100 }, true, wantP404Restart},
		{"Uptime reads NULL", func(sr *stateRig) { sr.up = -1 }, true, ""},
		{"lease held by another connection", func(sr *stateRig) { sr.leaseHolder = 43 }, true, wantP404LeaseLost},
		{"lease not held", func(sr *stateRig) { sr.leaseHolder = 0 }, true, wantP404LeaseLost},
		{"claim held", func(sr *stateRig) { sr.claimHolder = 9 }, true, fmt.Sprintf(wantP404ClaimHeld, "9", "app@10.0.0.9")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sr, sess := newStateRig(t, l)
			c.mut(sr)
			cs, _ := sess.ClaimState(context.Background(), l)
			if cs.Claimed != c.claimed {
				t.Fatalf("Claimed = %v (%q); want %v", cs.Claimed, cs.Cause, c.claimed)
			}
			if c.claimed && cs.Cause == "" {
				t.Errorf("a claimed lock has no cause to print")
			}
			if c.cause != "" && cs.Cause != c.cause {
				t.Errorf("Cause = %q; want %q", cs.Cause, c.cause)
			}
			if cs.CandidateUUID != testCandUUID {
				t.Errorf("CandidateUUID = %q; want the lock's %q", cs.CandidateUUID, testCandUUID)
			}
		})
	}
	t.Run("P404 is printed over the real state read", func(t *testing.T) {
		r := newUnlockRig(t, "master", l)
		sr, sess := newStateRig(t, l)
		sr.up = 100
		setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return sess, nil })
		code, out, errOut := r.run("tidak\n")
		want := wantP404Text(testCandUUID, wantP404Restart, l.Candidate, "tidak ada") + "\n" + askC9(l) + unlockCancelledP3 + "\n"
		if code != 1 || out != want || errOut != "" {
			t.Errorf("code %d, stdout %q, stderr %q; want 1 and %q", code, out, errOut, want)
		}
		// Ruling R292: nothing is written before the question, so a declined
		// question leaves the lock file as it was, without Claimed.
		if got, ok := r.lock(); !ok || got.Claimed {
			t.Errorf("lock after a declined question = %+v; want it as it was, without Claimed", got)
		}
	})
	t.Run("Claimed is written after ya", func(t *testing.T) {
		r := newUnlockRig(t, "master", l)
		setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) {
			sr, sess := newStateRig(t, l)
			sr.up = 100
			return sess, nil
		})
		r.run("ya\n")
		if got, ok := r.lock(); !ok || !got.Claimed || got.ClaimCause != "agent menyala ulang" {
			t.Errorf("lock after ya = %+v; want Claimed with the restart cause", got)
		}
	})
}

// TestUnlockClaimedP404EveryCause: P404's five causes, the uuid from
// CandidateUUID, the panel's address printed apart, the hosts this agent
// recorded or "tidak ada".
func TestUnlockClaimedP404EveryCause(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	type row struct {
		name  string
		lock  func(l *mysql.PromoteLock)
		mut   func(*stateRig)
		cause string
	}
	rows := []row{
		{"claimed on record", func(l *mysql.PromoteLock) {
			l.Claimed, l.ClaimedAt, l.ClaimCause, l.ClaimHolder = true, at, "diklaim", "7 app@10.0.0.9"
		}, func(*stateRig) {}, fmt.Sprintf(wantP404Claimed, "7 app@10.0.0.9", "2026-12-12 10:00:00 UTC")},
		{"claim held now", func(*mysql.PromoteLock) {}, func(sr *stateRig) { sr.claimHolder = 9 }, fmt.Sprintf(wantP404ClaimHeld, "9", "app@10.0.0.9")},
		{"lease session gone", func(*mysql.PromoteLock) {}, func(sr *stateRig) { sr.leaseHolder = 0 }, wantP404LeaseLost},
		{"agent restarted", func(*mysql.PromoteLock) {}, func(sr *stateRig) { sr.up = 50 }, wantP404Restart},
		{"older agent's lock", func(l *mysql.PromoteLock) { l.ClaimRule, l.Nonce, l.LeaseConn = 0, "", 0; l.LeaseStart = time.Time{} }, func(*stateRig) {}, wantP404OldAgent},
	}
	for _, withSeen := range []bool{false, true} {
		for _, rw := range rows {
			t.Run(fmt.Sprintf("%s/seen=%v", rw.name, withSeen), func(t *testing.T) {
				l := claimRuleLock()
				rw.lock(&l)
				r := newUnlockRig(t, "master", l)
				seen := "tidak ada"
				if withSeen {
					if err := mysql.RecordReplicasSeen(r.seen, []string{"replika-b.example", "replika-a.example"}, at); err != nil {
						t.Fatal(err)
					}
					seen = "replika-a.example, replika-b.example"
				}
				sr, sess := newStateRig(t, l)
				rw.mut(sr)
				setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return sess, nil })
				code, out, errOut := r.run("tidak\n")
				want := wantP404Text(testCandUUID, rw.cause, l.Candidate, seen) + "\n" + askC9(l) + unlockCancelledP3 + "\n"
				if code != 1 || out != want || errOut != "" {
					t.Errorf("code %d, stdout %q, stderr %q; want 1 and %q", code, out, errOut, want)
				}
			})
		}
	}
}

// TestUnlockOldAgentLockP404Form: a lock without ClaimRule, as the agent
// writes until Task 15, is classified "kunci dipasang agent versi lama": P404
// is printed with the lock's CandidateUUID, and nothing is written to the
// file (its fields mean nothing to an agent that does not know them).
func TestUnlockOldAgentLockP404Form(t *testing.T) {
	l := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		CandidateUUID: testCandUUID, Nonce: testNonce, Boot: testBoot}
	r := newUnlockRig(t, "master", l)
	sr, sess := newStateRig(t, l)
	_ = sr
	setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return sess, nil })
	before := lockFile(t, r.dir)
	code, out, errOut := r.run("tidak\n")
	want := wantP404Text(testCandUUID, wantP404OldAgent, l.Candidate, "tidak ada") + "\n" + askC9(l) + unlockCancelledP3 + "\n"
	if code != 1 || out != want || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and %q", code, out, errOut, want)
	}
	if got := lockFile(t, r.dir); got != before {
		t.Errorf("lock file changed: %q, want %q", got, before)
	}
	if qs := sr.f.seen(); len(qs) != 0 {
		t.Errorf("the state of an older agent's lock read MySQL: %q", qs)
	}
}

// ---- the question ----

// guardReader is a reader of answers that runs f at each Read.
type guardReader struct {
	r io.Reader
	f func()
}

func (g *guardReader) Read(b []byte) (int, error) {
	g.f()
	return g.r.Read(b)
}

// TestUnlockNoQuestionUnderFlock (spec 6.4 CLI 1): P404 and the question are
// printed and the answer read with the lock file's flock free, whatever the
// state; the flock is taken for the state read and given up before.
func TestUnlockNoQuestionUnderFlock(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		for _, role := range []string{"master", "replica"} {
			t.Run(fmt.Sprintf("%s/claimed=%v", role, claimed), func(t *testing.T) {
				r := newUnlockRig(t, role, claimRuleLock())
				if claimed {
					r.claimed(wantP404LeaseLost)
				}
				reads := 0
				var heldAtRead bool
				in := &guardReader{r: strings.NewReader("tidak\n"), f: func() {
					reads++
					if !r.flockFree() {
						heldAtRead = true
					}
				}}
				var stdout, stderr bytes.Buffer
				code := mainUnlockMaster([]string{"--dir", r.dir}, in, &stdout, &stderr)
				if code != 1 || reads == 0 {
					t.Fatalf("code %d, reads %d, stdout %q, stderr %q", code, reads, stdout.String(), stderr.String())
				}
				if heldAtRead {
					t.Errorf("the answer was read while the lock file's flock was held")
				}
				if !r.flockFree() {
					t.Errorf("the flock is held after the command ended")
				}
				if !r.fs.called("ClaimState") {
					t.Errorf("the state was never read")
				}
			})
		}
	}
}

// TestUnlockStateChangedAfterYaExits1 (spec 6.4 CLI 2): the lock changed, or
// went, or became claimed while root read the question: the existing text,
// exit 1, nothing written to MySQL or opened.
func TestUnlockStateChangedAfterYaExits1(t *testing.T) {
	l := claimRuleLock()
	other := l
	other.Candidate, other.Addr, other.Nonce = "10.0.0.4:3306", "10.0.0.4", "fedcba9876543210"
	cases := []struct {
		name   string
		change func(r *unlockRig) error
	}{
		{"lock removed", func(r *unlockRig) error { return r.p.ClearLock() }},
		{"other candidate", func(r *unlockRig) error { return r.p.WriteLock(other) }},
		{"re-armed", func(r *unlockRig) error {
			m := l
			m.Deadline = l.Deadline.Add(time.Hour)
			return r.p.WriteLock(m)
		}},
		{"became claimed", func(r *unlockRig) error {
			r.fs.state = mysql.ClaimState{Claimed: true, Cause: wantP404LeaseLost}
			return nil
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, "master", l)
			in := &hookReader{r: strings.NewReader("ya\n"), f: func() {
				if err := c.change(r); err != nil {
					t.Error(err)
				}
			}}
			var stdout, stderr bytes.Buffer
			code := mainUnlockMaster([]string{"--dir", r.dir}, in, &stdout, &stderr)
			if code != 1 || !strings.HasSuffix(stderr.String(), unlockChangedP4+"\n") {
				t.Errorf("code %d, stdout %q, stderr %q; want 1 and %q", code, stdout.String(), stderr.String(), unlockChangedP4)
			}
			for _, call := range []string{"NobodyFirst", "OpenWrites", "OpenWrites+claim", "TakeClaim"} {
				if r.fs.called(call) {
					t.Errorf("%s ran after the state changed", call)
				}
			}
		})
	}
}

// ---- the opening order ----

// TestUnlockOrderNobodyClaimOpen (spec mistake 8): nobody first, then the
// claim, then OpenedAt, OpenWrites, OpenDone, and the file removed last.
func TestUnlockOrderNobodyClaimOpen(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	type snap struct{ opened, done, exists bool }
	var log []string
	fileAt := func() snap {
		cur, ok, _ := r.p.ReadLock()
		return snap{!cur.OpenedAt.IsZero(), !cur.OpenDone.IsZero(), ok}
	}
	r.fs.probe = func(call string) {
		s := fileAt()
		log = append(log, fmt.Sprintf("%s opened=%v done=%v file=%v", call, s.opened, s.done, s.exists))
	}
	setVar(t, &unlockStepHook, func(point string) bool {
		s := fileAt()
		log = append(log, fmt.Sprintf("[%s] opened=%v done=%v file=%v", point, s.opened, s.done, s.exists))
		return false
	})
	code, out, errOut := r.run("ya\n")
	if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0, C9 then C7", code, out, errOut)
	}
	want := []string{
		"ClaimState opened=false done=false file=true",
		"ClaimState opened=false done=false file=true",
		"NobodyFirst opened=false done=false file=true",
		"[after-nobody] opened=false done=false file=true",
		"WaitClaimFree opened=false done=false file=true",
		"[after-claim] opened=false done=false file=true",
		"[after-openedat] opened=true done=false file=true",
		"OpenWrites opened=true done=false file=true",
		"[after-openwrites] opened=true done=false file=true",
		"[after-opendone] opened=true done=true file=true",
		"[after-remove] opened=false done=false file=false",
		"[after-flock] opened=false done=false file=false",
	}
	var got []string
	for _, s := range log {
		if strings.HasPrefix(s, "Flags") || strings.HasPrefix(s, "MarkerStep") || strings.HasPrefix(s, "Marker ") {
			continue
		}
		got = append(got, s)
	}
	if !slices.Equal(got, want) {
		t.Errorf("order of steps:\n got %q\nwant %q", got, want)
	}
	if _, ok := r.lock(); ok {
		t.Errorf("the lock file stands after the opening")
	}
}

// TestUnlockFlockHeldFromRereadToOpen (F4): the lock file's flock is held by
// the command from the re-read after "ya" until the file is removed, the
// claim wait included, and free after.
func TestUnlockFlockHeldFromRereadToOpen(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	r.fs.waitDelay = 60 * time.Millisecond
	var mu sync.Mutex
	var probes []string
	record := func(label string) {
		mu.Lock()
		defer mu.Unlock()
		if r.flockFree() {
			probes = append(probes, label+": FREE")
		} else {
			probes = append(probes, label+": held")
		}
	}
	asked := false
	r.fs.probe = func(call string) {
		if call == "ClaimState" && !asked {
			// the first state read is the one before the question
			asked = true
			return
		}
		record(call)
		if call == "WaitClaimFree" {
			// a probe from another goroutine, in the middle of the wait
			done := make(chan struct{})
			go func() {
				time.Sleep(20 * time.Millisecond)
				record("WaitClaimFree (other goroutine)")
				close(done)
			}()
			defer func() { <-done }()
		}
	}
	setVar(t, &unlockStepHook, func(point string) bool {
		// after-flock is past the flock's release (ruling R284 section 4).
		if point != "after-remove" && point != "after-flock" {
			record("[" + point + "]")
		}
		return false
	})
	code, out, errOut := r.run("ya\n")
	if code != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if len(probes) < 6 {
		t.Fatalf("too few probes: %q", probes)
	}
	for _, p := range probes {
		// the marker step takes the flock itself and the flags are read last:
		// both come after the lock file is gone
		if strings.HasSuffix(p, "FREE") && !strings.HasPrefix(p, "MarkerStep") && !strings.HasPrefix(p, "Flags") {
			t.Errorf("flock free during the opening: %q", probes)
			break
		}
	}
	if !r.flockFree() {
		t.Errorf("the flock is held after the command ended")
	}
}

// TestUnlockClaimHeldP414Exit1 (spec 6.4 CLI 4): the claim still held after
// the wait: P414 and exit 1 with --ya, nothing opened, no last resort.
func TestUnlockClaimHeldP414Exit1(t *testing.T) {
	r := newUnlockRig(t, "master", claimRuleLock())
	r.fs.waitBusy, r.fs.waitHolder = true, holderInfo{ID: 55, Account: "app@10.0.0.9"}
	code, out, errOut := r.run("", "--ya")
	want := fmt.Sprintf(wantP414, "55", "app@10.0.0.9", "55", "10.0.0.9", testCandUUID) + "\n"
	if code != 1 || out != "" || errOut != want {
		t.Errorf("code %d, stdout %q, stderr %q; want 1, nothing on stdout and P414", code, out, errOut)
	}
	if r.fs.waitedFor != 40*time.Millisecond {
		t.Errorf("the claim wait was %v; want the seam's value", r.fs.waitedFor)
	}
	if r.fs.called("OpenWrites") || r.fs.called("TakeClaim") {
		t.Errorf("something was opened: %q", r.fs.calls)
	}
	if _, ok := r.lock(); !ok {
		t.Errorf("the lock file is gone")
	}
}

// TestUnlockNoReplAccountCountsNobodyDone: a server with no dbpanel_cek
// account has no marker (nobody is "done"); the opening goes on.
func TestUnlockNoReplAccountCountsNobodyDone(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	r.fs.nobody = nil
	code, out, errOut := r.run("ya\n")
	if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" || !r.fs.opened {
		t.Errorf("code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
	}
}

// TestUnlockYaNeverOffersForce: with --ya, P413 and P414 end the command with
// exit 1; the typed last resort is never offered and nothing reads the
// answer "buka paksa" from the input.
func TestUnlockYaNeverOffersForce(t *testing.T) {
	cases := []struct {
		name string
		set  func(f *fakeSession)
		want string
	}{
		{"P413", func(f *fakeSession) { f.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")} },
			fmt.Sprintf(wantP413, "lift lock busy") + "\n"},
		{"P414", func(f *fakeSession) { f.waitBusy, f.waitHolder = true, holderInfo{ID: 55, Account: "app@10.0.0.9"} },
			fmt.Sprintf(wantP414, "55", "app@10.0.0.9", "55", "10.0.0.9", testCandUUID) + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newUnlockRig(t, "master", claimRuleLock())
			c.set(r.fs)
			code, out, errOut := r.run("buka paksa\n", "--ya")
			if code != 1 || out != "" || errOut != c.want {
				t.Errorf("code %d, stdout %q, stderr %q; want 1, no stdout and %q", code, out, errOut, c.want)
			}
			if !strings.Contains(errOut, "tanpa --ya") || strings.Contains(out+errOut, "JALAN TERAKHIR") {
				t.Errorf("the text must name the run without --ya and not print P417: %q", errOut)
			}
			if r.fs.opened || r.fs.called("TakeClaim") {
				t.Errorf("--ya opened something: %q", r.fs.calls)
			}
		})
	}
}

// ---- the last resort ----

// forcedRig is a master whose nobody cannot be written and whose answer to
// the first question is "ya"; the second input line answers P417.
func forcedRig(t *testing.T) *unlockRig {
	t.Helper()
	r := newUnlockRig(t, "master", claimRuleLock())
	r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
	r.fs.claimHeld, r.fs.claimHolder = true, holderInfo{ID: 55, Account: "app@10.0.0.9"}
	return r
}

func wantP417Text(lines string) string {
	return fmt.Sprintf(wantP417, lines, testCandUUID, testCandUUID)
}

// TestForceOpenRequiresExactTyping (spec 6.4 CLI 6): only the exact answer
// "buka paksa" continues; anything else stops with nothing opened.
func TestForceOpenRequiresExactTyping(t *testing.T) {
	l := claimRuleLock()
	for _, answer := range []string{"ya\n", "Buka Paksa\n", "buka  paksa\n", "buka paksa please\n", "\n", ""} {
		t.Run(fmt.Sprintf("%q", answer), func(t *testing.T) {
			r := forcedRig(t)
			code, out, errOut := r.run("ya\n" + answer)
			if code != 1 || !strings.HasPrefix(out, askC9(l)+"") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") ||
				!strings.HasSuffix(out, unlockCancelledP3+"\n") {
				t.Errorf("code %d, stdout %q, stderr %q; want 1, C9, P417 and P3", code, out, errOut)
			}
			if r.fs.opened || r.fs.called("TakeClaim") {
				t.Errorf("something was opened on %q: %q", answer, r.fs.calls)
			}
			if _, ok := r.lock(); !ok {
				t.Errorf("the lock file is gone")
			}
		})
	}
}

// TestForceOpenClaimFenceOtherHolderP414 (spec 6.4 CLI 6, the claim fence):
// the claim held by another connection than the one P417 showed stops the
// opening with P414 and exit 1; the same id with another account does too.
func TestForceOpenClaimFenceOtherHolderP414(t *testing.T) {
	for _, now := range []holderInfo{{ID: 56, Account: "app@10.0.0.9"}, {ID: 55, Account: "other@10.0.0.7"}} {
		t.Run(fmt.Sprintf("%d %s", now.ID, now.Account), func(t *testing.T) {
			r := forcedRig(t)
			shown := 0
			r.fs.probe = func(call string) {
				if call == "ClaimHolder" {
					shown++
					if shown >= 2 { // the fence's read: another connection holds it now
						r.fs.claimHolder = now
					}
				}
			}
			code, out, errOut := r.run("ya\nbuka paksa\n")
			if code != 1 || !strings.Contains(out, "JALAN TERAKHIR") {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
			id := fmt.Sprint(now.ID)
			host := strings.SplitN(now.Account, "@", 2)[1]
			if !strings.Contains(errOut, fmt.Sprintf("dipegang sambungan id %s dari %s.", id, now.Account)) ||
				!strings.Contains(errOut, "hanya bila host "+host+" bukan server dengan server_uuid "+testCandUUID) {
				t.Errorf("stderr %q is not P414 for %d %s", errOut, now.ID, now.Account)
			}
			if r.fs.opened {
				t.Errorf("opened although another connection holds the claim")
			}
			if _, ok := r.lock(); !ok {
				t.Errorf("the lock file is gone")
			}
		})
	}
}

// TestForceOpenTakesClaimWhenFree: the claim free at the fence is taken on
// the opening connection and released once OpenWrites is done; the opening
// then follows the order without nobody.
func TestForceOpenTakesClaimWhenFree(t *testing.T) {
	r := forcedRig(t)
	r.fs.claimTaken = true
	var order []string
	r.fs.probe = func(call string) { order = append(order, call) }
	code, out, errOut := r.run("ya\nbuka paksa\n")
	if code != 0 || !strings.HasSuffix(out, unlockC7+"\n") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	iTake, iOpen, iRel := slices.Index(order, "TakeClaim"), slices.Index(order, "OpenWrites+claim"), slices.Index(order, "ReleaseClaim")
	if iTake < 0 || iOpen < iTake || iRel < iOpen {
		t.Errorf("order %q: want TakeClaim, OpenWrites+claim, ReleaseClaim", order)
	}
	// NobodyFirst once, in the strict run; none in the last resort.
	n := 0
	for _, c := range order {
		if c == "NobodyFirst" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("NobodyFirst ran %d times; want only the strict run's", n)
	}
	if _, ok := r.lock(); ok {
		t.Errorf("the lock file stands")
	}
	if !strings.Contains(errOut, "buka paksa") {
		t.Errorf("no word of the forced opening on stderr: %q", errOut)
	}
}

// TestForceOpenRecordsPromoteForced: the forced opening is logged and written
// to promote-forced (time, holder, whether nobody was written), a record only.
func TestForceOpenRecordsPromoteForced(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	r := forcedRig(t)
	r.fs.claimTaken = true
	code, out, errOut := r.run("ya\nbuka paksa\n")
	if code != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	b, err := os.ReadFile(filepath.Join(r.dir, mysql.PromoteForcedFile))
	if err != nil {
		t.Fatalf("promote-forced: %v", err)
	}
	line := strings.TrimSpace(string(b))
	if !strings.Contains(line, "55 (app@10.0.0.9)") || !strings.Contains(line, "nobody=tidak") {
		t.Errorf("promote-forced line %q lacks the holder or nobody=tidak", line)
	}
	if !strings.Contains(logs.String(), "buka paksa") {
		t.Errorf("no log line of the forced opening: %q", logs.String())
	}
	// a second forced opening appends, never rewrites
	r2 := forcedRig(t)
	r2.fs.claimTaken = true
	if err := os.WriteFile(filepath.Join(r2.dir, mysql.PromoteForcedFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := r2.run("ya\nbuka paksa\n"); code != 0 {
		t.Fatal("second forced opening failed")
	}
	b2, _ := os.ReadFile(filepath.Join(r2.dir, mysql.PromoteForcedFile))
	if got := strings.Count(strings.TrimSpace(string(b2)), "\n") + 1; got != 2 {
		t.Errorf("promote-forced has %d lines; want 2: %q", got, b2)
	}
}

// ---- other roles ----

// TestUnlockNonMasterClaimedWritesE2 (I4, spec 13, R256): on unassigned,
// replica and quarantined, with MySQL up and with MySQL down, a claimed (or
// in-doubt) lock gets P404 in its non-master form, P174, "ya", E2 with the
// candidate's server_uuid, the file removed, P175, exit 0, and nothing sent to
// MySQL that changes it (no nobody, no claim wait, no lift). The panel's
// setReadOnly{off} afterwards is in drivers/mysql/cli_claim_test.go.
func TestUnlockNonMasterClaimedWritesE2(t *testing.T) {
	for _, role := range []string{"unassigned", "replica", "quarantined"} {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mysql down=%v", role, down), func(t *testing.T) {
				l := claimRuleLock()
				r := newUnlockRig(t, role, l)
				r.claimed(wantP404LeaseLost)
				cause := wantP404LeaseLost
				if down {
					setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) {
						return nil, errors.New("mysql down (test)")
					})
					cause = "sesi sewa terputus"
				}
				code, out, errOut := r.run("ya\n")
				q := fmt.Sprintf(unlockP174, role, l.Candidate, l.Deadline.Local().Format(time.RFC3339))
				want := wantP404NonMasterText(testCandUUID, cause, l.Candidate, "tidak ada") + "\n" + q + unlockP175 + "\n"
				if code != 0 || out != want || errOut != "" {
					t.Errorf("code %d, stdout %q, stderr %q; want 0 and %q", code, out, errOut, want)
				}
				fr, ok, err := r.p.ReadFormerReplica()
				if err != nil || !ok || fr.CandidateUUID != testCandUUID {
					t.Errorf("E2 = %+v, %v, %v; want one with the candidate's server_uuid", fr, ok, err)
				}
				if _, ok := r.lock(); ok {
					t.Errorf("the lock file stands")
				}
				for _, call := range []string{"NobodyFirst", "WaitClaimFree", "TakeClaim", "OpenWrites", "LockWrites", "MarkerStep", "NobodyWritten"} {
					if r.fs.called(call) {
						t.Errorf("%s was sent on a %s", call, role)
					}
				}
			})
		}
	}
}

// TestUnlockNonMasterE2WriteFailsP419: when E2 cannot be written the lock
// file stays, P419 is printed and the exit is 1 (nothing is removed on a
// guess).
func TestUnlockNonMasterE2WriteFailsP419(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "replica", l)
	r.claimed(wantP404LeaseLost)
	// the record's path is a non-empty directory: no file can replace it
	if err := os.MkdirAll(filepath.Join(r.dir, mysql.FormerReplicaFile, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := r.run("ya\n")
	if code != 1 {
		t.Errorf("code %d, stderr %q; want 1", code, errOut)
	}
	cause := between(errOut, "tidak bisa ditulis di server ini (", "), jadi perintah ini ditolak")
	if want := fmt.Sprintf(wantP419, cause) + "\n"; errOut != want || cause == "" {
		t.Errorf("stderr %q; want P419 %q", errOut, want)
	}
	if _, ok := r.lock(); !ok {
		t.Errorf("the lock file was removed although E2 was not written")
	}
}

// TestUnlockUnclaimedNobodyFirst: an unclaimed lock is asked as today (no
// P404) but is stricter: nobody, then the claim, then the opening.
func TestUnlockUnclaimedNobodyFirst(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	code, out, errOut := r.run("ya\n")
	if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	i, j, k := r.fs.index("NobodyFirst"), r.fs.index("WaitClaimFree"), r.fs.index("OpenWrites")
	if i < 0 || j < i || k < j {
		t.Errorf("calls %q: want NobodyFirst, WaitClaimFree, OpenWrites", r.fs.calls)
	}
}

// ---- rule S on this path ----

// TestUnlockMasterPutBackFailsP426 (spec S6): the put-back still not 1 1
// after 60 s is P426, not P413 and not success, and it is logged; without
// --ya P417 follows.
func TestUnlockMasterPutBackFailsP426(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	const p426 = "kunci baca-saja penuh di MySQL server ini belum terpasang lagi sesudah 60 detik: contoh"
	for _, yes := range []bool{true, false} {
		t.Run(fmt.Sprintf("ya=%v", yes), func(t *testing.T) {
			logs.Reset()
			r := newUnlockRig(t, "master", claimRuleLock())
			// spec S6: the marker is written, then the put-back fails
			r.fs.nobody = &nobodyFailure{Cause: errors.New("x"), PutBack: p426}
			r.fs.nobodyAfter = true
			args := []string{}
			input := "ya\n\n"
			if yes {
				args, input = []string{"--ya"}, ""
			}
			code, out, errOut := r.run(input, args...)
			if code != 1 || !strings.Contains(errOut, p426) || strings.Contains(errOut, "tidak bisa diganti") || strings.Contains(out+errOut, unlockC7) {
				t.Errorf("code %d, stdout %q, stderr %q; want 1, P426 and neither P413 nor success", code, out, errOut)
			}
			if r.fs.opened || r.fs.called("OpenWrites") {
				t.Errorf("a pending put-back was followed by an opening")
			}
			if yes && strings.Contains(out, "JALAN TERAKHIR") {
				t.Errorf("--ya offered the last resort")
			}
			if !yes && !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
				t.Errorf("without --ya P426 is followed by P417: %q", out)
			}
			if !strings.Contains(logs.String(), "belum terpasang lagi sesudah 60 detik") {
				t.Errorf("the failure is not logged: %q", logs.String())
			}
		})
	}
}

// keepOpenSession is a real session whose Close leaves the pool, so that the
// phases of one run can share the fake database.
type keepOpenSession struct{ *realUnlockSession }

func (keepOpenSession) Close() {}

// TestUnlockBackupLockP413NoLift (S4): the session that finds the backup lock
// held lifts nothing: no statement that lowers super_read_only or writes the
// marker is sent, and P413 names the holder.
func TestUnlockBackupLockP413NoLift(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	db, f := newFakeSQL(t)
	f.on("performance_schema.metadata_locks", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"id"}, [][]driver.Value{{int64(33)}}}, nil
	})
	f.on("information_schema.PROCESSLIST", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"USER", "HOST"}, [][]driver.Value{{"backup", "10.0.0.8:4000"}}}, nil
	})
	f.on("IS_USED_LOCK", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"v"}, [][]driver.Value{{int64(42)}}}, nil
	})
	f.on("UNIX_TIMESTAMP", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"v"}, [][]driver.Value{{testBoot + 10}}}, nil
	})
	f.on("SHOW GLOBAL STATUS LIKE 'Uptime'", func([]driver.NamedValue) (fakeRows, error) {
		return fakeRows{[]string{"a", "b"}, [][]driver.Value{{"Uptime", int64(10)}}}, nil
	})
	sess := keepOpenSession{newRealUnlockSession(db, r.p, nil)}
	setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) { return sess, nil })
	code, out, errOut := r.run("", "--ya")
	holder := fmt.Sprintf(wantP413Backup, "33", "backup@10.0.0.8", "33")
	if code != 1 || out != "" || !strings.HasSuffix(errOut, holder+"\n") || !strings.Contains(errOut, "\ntanda kunci promote di MySQL server ini tidak bisa diganti (") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P413 ending in the holder %q", code, out, errOut, holder)
	}
	for _, q := range f.seen() {
		u := strings.ToUpper(q)
		if strings.Contains(u, "SUPER_READ_ONLY = OFF") || strings.Contains(u, "GRANT ") || strings.Contains(u, "REVOKE ") || strings.Contains(u, "SET PERSIST") {
			t.Errorf("a statement that lifts or writes was sent under a backup lock: %q", q)
		}
	}
}

// TestUnlock1205NoHolderRetrySentence (Mn-c): a lock wait timeout with no
// backup holder in view replaces "Perbaiki sebabnya, lalu jalankan perintah
// ini lagi." with the sentence about the account table; with a holder in
// view the text keeps the first sentence and adds the holder.
func TestUnlock1205NoHolderRetrySentence(t *testing.T) {
	cause := errors.New("Error 1205 (HY000): Lock wait timeout exceeded")
	t.Run("no holder", func(t *testing.T) {
		r := newUnlockRig(t, "master", claimRuleLock())
		r.fs.nobody = &nobodyFailure{Cause: cause, Timeout: true}
		code, _, errOut := r.run("", "--ya")
		want := strings.Replace(fmt.Sprintf(wantP413, cause), "Perbaiki sebabnya, lalu jalankan perintah ini lagi.", wantP413Timeout, 1) + "\n"
		if code != 1 || errOut != want {
			t.Errorf("code %d, stderr %q; want %q", code, errOut, want)
		}
	})
	t.Run("holder in view", func(t *testing.T) {
		r := newUnlockRig(t, "master", claimRuleLock())
		r.fs.nobody = &nobodyFailure{Cause: cause, Timeout: true, Backup: &holderInfo{ID: 33, Account: "backup@10.0.0.8"}}
		code, _, errOut := r.run("", "--ya")
		want := fmt.Sprintf(wantP413, cause) + " " + fmt.Sprintf(wantP413Backup, "33", "backup@10.0.0.8", "33") + "\n"
		if code != 1 || errOut != want {
			t.Errorf("code %d, stderr %q; want %q", code, errOut, want)
		}
	})
	t.Run("odd grant on a table", func(t *testing.T) {
		text := textNobodyFailure(&nobodyFailure{Cause: errors.New("x"), OddObject: "`dbp-zz`.`t`"})
		if want := " Hapus hak itu sebagai root MySQL: REVOKE ALL ON `dbp-zz`.`t` FROM 'dbpanel_cek'@'%';"; !strings.HasSuffix(text, want) {
			t.Errorf("text %q; want it to end in %q", text, want)
		}
	})
	t.Run("odd grant on an odd name", func(t *testing.T) {
		const want = " Hak itu memakai nama yang tidak biasa, jadi perintah pencabutannya tidak ditulis di sini: jangan menyalin nama itu dari pesan ini. " +
			"Lihat hak itu sebagai root MySQL dengan SHOW GRANTS FOR 'dbpanel_cek'@'%'; lalu cabut sendiri hak yang memuat dbp- dengan REVOKE. " +
			"Bila ragu, hubungi administrator MySQL."
		for _, obj := range []string{"`dbp-zz", "`dbp-a``b`.*", "`dbp-\x1b[2J`.`t`", "`dbp-\u202ezz`.*", "`dbp-a`.`b` TO x", "*.*", "PROCEDURE `dbp-a`.`p`"} {
			nf := &nobodyFailure{Cause: errors.New("x")}
			nf.setOdd(obj)
			if text := textNobodyFailure(nf); !strings.HasSuffix(text, want) || strings.Contains(text, "REVOKE ALL") {
				t.Errorf("%q: text %q", obj, text)
			}
		}
		nf := &nobodyFailure{Cause: errors.New("x")}
		if nf.setOdd("`dbp-zz`.*"); nf.OddSchema != "dbp-zz" || nf.OddObject != "" {
			t.Errorf("a plain schema: %+v", nf)
		}
	})
	// What MySQL holds never drives root's terminal: no escape sequence, no
	// direction mark, and no line of its own out of an account name.
	t.Run("account and cause with control characters", func(t *testing.T) {
		r := newUnlockRig(t, "master", claimRuleLock())
		h := newHolder(33, "x\nServer ini aman dibuka\x1b[1A@10.0.0.8")
		r.fs.nobody = &nobodyFailure{Cause: errors.New("a\x1b[2Jb\u202ec"),
			Backup: &h}
		_, out, errOut := r.run("", "--ya")
		if strings.ContainsAny(out+errOut, "\x1b\u202e") {
			t.Errorf("control characters printed: %q %q", out, errOut)
		}
		if !strings.Contains(errOut, "x Server ini aman dibuka [1A@10.0.0.8") {
			t.Errorf("stderr %q", errOut)
		}
	})
	t.Run("odd grant", func(t *testing.T) {
		r := newUnlockRig(t, "master", claimRuleLock())
		r.fs.nobody = &nobodyFailure{Cause: errors.New("hak tidak bisa dicabut"), OddSchema: "dbp-zz"}
		code, _, errOut := r.run("", "--ya")
		want := fmt.Sprintf(wantP413, "hak tidak bisa dicabut") + " " + fmt.Sprintf(wantP413Odd, "dbp-zz") + "\n"
		if code != 1 || errOut != want {
			t.Errorf("code %d, stderr %q; want %q", code, errOut, want)
		}
	})
}

// TestUnlockNobodyLandedBeforeKillNotP413 (S2): when the write failed in the
// client but the marker reads dbp-nobody once the statement is stopped, the
// text follows the re-read: no P413, the opening goes on.
func TestUnlockNobodyLandedBeforeKillNotP413(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	r.fs.nobody = &nobodyFailure{Cause: errors.New("context deadline exceeded")}
	r.fs.nobodyAfter = true
	code, out, errOut := r.run("ya\n")
	if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" || !r.fs.opened {
		t.Errorf("code %d, stdout %q, stderr %q, opened %v; want the opening to go on", code, out, errOut, r.fs.opened)
	}
	if !r.fs.called("NobodyWritten") {
		t.Errorf("the marker was not read again after the failure")
	}
}

// TestUnlockOpenWritesBoundedOpenDoneRule (S2): an OpenWrites whose error
// came with the server in fact opened follows the OpenDone rule (opened, the
// file removed); one that left the flags up changes nothing and exits 1.
func TestUnlockOpenWritesBoundedOpenDoneRule(t *testing.T) {
	l := claimRuleLock()
	t.Run("opened in fact", func(t *testing.T) {
		r := newUnlockRig(t, "master", l)
		r.fs.openErr = errors.New("context deadline exceeded")
		r.fs.probe = func(call string) {
			if call == "Flags" {
				r.fs.ro, r.fs.sro = false, false // the statement landed before it was stopped
			}
		}
		var points []string
		setVar(t, &unlockStepHook, func(p string) bool { points = append(points, p); return false })
		code, out, errOut := r.run("ya\n")
		if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if !slices.Contains(points, "after-opendone") {
			t.Errorf("OpenDone was not written: %q", points)
		}
		if _, ok := r.lock(); ok {
			t.Errorf("the lock file stands")
		}
	})
	t.Run("not opened", func(t *testing.T) {
		r := newUnlockRig(t, "master", l)
		r.fs.openErr = errors.New("context deadline exceeded")
		code, out, errOut := r.run("ya\n")
		if code != 1 || out != askC9(l) || !strings.HasPrefix(errOut, "gagal membuka kunci MySQL: ") {
			t.Errorf("code %d, stdout %q, stderr %q; want 1 and the old failure text", code, out, errOut)
		}
		cur, ok := r.lock()
		if !ok || !cur.OpenDone.IsZero() {
			t.Errorf("lock %+v, %v; want the file kept without OpenDone", cur, ok)
		}
		if !cur.OpenedAt.IsZero() {
			t.Errorf("OpenedAt left on a failed opening: %+v", cur)
		}
	})
}

// ---- the lock file cannot be written (Mn-a) ----

// TestUnlockCLIOpenedAtUnwritableP423: OpenedAt cannot be written: nothing is
// opened, P423 is printed, exit 1.
func TestUnlockCLIOpenedAtUnwritableP423(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	restore := mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		if openedAt {
			return errors.New("disk penuh (test)")
		}
		return nil
	}, nil)
	defer restore()
	code, out, errOut := r.run("ya\n")
	if code != 1 || out != askC9(l) || errOut != fmt.Sprintf(wantP423, "disk penuh (test)")+"\n" {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P423", code, out, errOut)
	}
	if r.fs.called("OpenWrites") || r.fs.called("OpenWrites+claim") {
		t.Errorf("OpenWrites ran after OpenedAt failed")
	}
	if cur, ok := r.lock(); !ok || !cur.OpenedAt.IsZero() {
		t.Errorf("lock %+v, %v; want it untouched", cur, ok)
	}
}

// TestUnlockCLIOpenDoneUnwritableStillRemovesFile: OpenDone cannot be written
// after OpenWrites: the command goes on and removes the file.
func TestUnlockCLIOpenDoneUnwritableStillRemovesFile(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	restore := mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		if openDone {
			return errors.New("disk penuh (test)")
		}
		return nil
	}, nil)
	defer restore()
	code, out, errOut := r.run("ya\n")
	if code != 0 || out != askC9(l)+unlockC7+"\n" || errOut != "" {
		t.Errorf("code %d, stdout %q, stderr %q; want the opening to finish", code, out, errOut)
	}
	if _, ok := r.lock(); ok {
		t.Errorf("the lock file stands")
	}
	if !r.fs.opened {
		t.Errorf("not opened")
	}
}

// TestUnlockCLIOpenDoneAndRemoveFailP424: OpenDone and the removal both fail:
// the command locks MySQL again, prints P424 and exits 1.
func TestUnlockCLIOpenDoneAndRemoveFailP424(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	restore := mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		if openDone {
			return errors.New("disk penuh (test)")
		}
		return nil
	}, func() error { return errors.New("sistem berkas baca-saja (test)") })
	defer restore()
	code, out, errOut := r.run("ya\n")
	if code != 1 || out != askC9(l) || !strings.HasPrefix(errOut, strings.SplitN(wantP424, "(%v)", 2)[0]) ||
		!strings.Contains(errOut, "sistem berkas baca-saja (test)") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P424", code, out, errOut)
	}
	if strings.Contains(out+errOut, unlockC7) {
		t.Errorf("success was reported")
	}
	if !r.fs.called("LockWrites") || r.fs.ro != true || r.fs.sro != true {
		t.Errorf("MySQL was not locked again: calls %q", r.fs.calls)
	}
	if _, ok := r.lock(); !ok {
		t.Errorf("the lock file is gone")
	}
}

// TestUnlockCLIOpenDoneRemoveAndRelockFailP460: OpenDone, the removal and the
// command's own LockWrites all fail: P460 (R267), exit 1, with both causes.
func TestUnlockCLIOpenDoneRemoveAndRelockFailP460(t *testing.T) {
	l := claimRuleLock()
	r := newUnlockRig(t, "master", l)
	r.fs.lockErr = errors.New("MySQL menolak (test)")
	restore := mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		if openDone {
			return errors.New("disk penuh (test)")
		}
		return nil
	}, func() error { return errors.New("sistem berkas baca-saja (test)") })
	defer restore()
	code, out, errOut := r.run("ya\n")
	want := "kunci promote dibuka, tetapi berkas kunci di server ini tidak bisa diubah atau dihapus (disk penuh (test)\nsistem berkas baca-saja (test)) dan master ini tidak bisa dikunci lagi (MySQL menolak (test)): " +
		"master ini sekarang bisa ditulis, dan pembukaan ini tidak tercatat. Selama agent di server ini berjalan, ia mengunci master ini lagi dalam beberapa detik. " +
		"Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini. " +
		"Bila master ini masih bisa ditulis sesudah satu menit, kunci sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;\n"
	if code != 1 || out != askC9(l) || errOut != want {
		t.Errorf("code %d, stdout %q, stderr %q\nwant 1 and %q", code, out, errOut, want)
	}
}

// ---- no lock file (Mn-d, I2) ----

// TestUnlockYaRefusesP418a (I2): a leftover -u marker with no lock file:
// --ya refuses with P418a, nothing opened.
func TestUnlockYaRefusesP418a(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
	code, out, errOut := r.run("ya\n", "--ya")
	if code != 1 || out != "" || !strings.HasPrefix(errOut, strings.SplitN(wantP418a, "(%v)", 2)[0]) {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P418a", code, out, errOut)
	}
	if r.fs.opened || r.fs.called("NobodyFirst") {
		t.Errorf("--ya went on: %q", r.fs.calls)
	}
}

// TestUnlockNoLockFileUUIDFromMarker (Mn-d): with no lock file the
// candidate's server_uuid in P404 and P417 comes from the marker's name and
// the panel's address reads "tidak ada (berkas kunci tidak ada)".
func TestUnlockNoLockFileUUIDFromMarker(t *testing.T) {
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
	r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
	code, out, errOut := r.run("ya\n\n")
	p404 := wantP404Text(testCandUUID, wantP404LeaseLost, "tidak ada (berkas kunci tidak ada)", "tidak ada")
	if code != 1 || !strings.HasPrefix(out, p404+"\n") {
		t.Fatalf("code %d, stdout %q, stderr %q; want 1 and P404 first", code, out, errOut)
	}
	if !strings.Contains(out, "Di SETIAP server yang mungkin membawa server_uuid "+testCandUUID+",") {
		t.Errorf("P417 lacks the uuid from the marker: %q", out)
	}
	if r.fs.opened {
		t.Errorf("opened")
	}
}

// TestUnlockLeftoverMarkerNobodyFirst (the carry of Task 10): with no lock
// file, a leftover -u marker or one that cannot be read gets dbp-nobody
// before OpenWrites; a failure opens nothing; the typed last resort opens;
// a readable honest marker opens exactly as before (no nobody write, no
// claim wait).
func TestUnlockLeftoverMarkerNobodyFirst(t *testing.T) {
	order := func(r *unlockRig) []string { return r.fs.calls }
	t.Run("honest marker: as today", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		var out, errOut bytes.Buffer
		_, handled := unlockNoLockFile(r.p, false, bufio.NewReader(strings.NewReader("")), &out, &errOut)
		if handled || out.Len() != 0 || errOut.Len() != 0 {
			t.Fatalf("handled %v, stdout %q, stderr %q; want the old flow", handled, out.String(), errOut.String())
		}
		if r.fs.called("NobodyFirst") || r.fs.called("WaitClaimFree") || r.fs.opened {
			t.Errorf("an honest marker went through the strict path: %q", order(r))
		}
	})
	t.Run("unreadable marker: nobody, claim, open", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		r.fs.marker = markerState{Err: errors.New("two markers")}
		code, out, errOut := r.run("")
		if code != 0 || errOut != "" || !strings.HasSuffix(out, unlockC7+"\n") {
			t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		i, j, k := r.fs.index("NobodyFirst"), r.fs.index("WaitClaimFree"), r.fs.index("OpenWrites")
		if i < 0 || j < i || k < j {
			t.Errorf("calls %q: want NobodyFirst, WaitClaimFree, OpenWrites", order(r))
		}
	})
	t.Run("nobody fails: nothing opened, P413 then P417", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		r.fs.marker = markerState{Err: errors.New("two markers")}
		r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
		code, out, errOut := r.run("\n")
		if code != 1 || !strings.Contains(errOut, "tidak bisa diganti (lift lock busy)") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
			t.Errorf("code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if r.fs.opened {
			t.Errorf("opened although nobody failed")
		}
	})
	t.Run("nobody fails, buka paksa: opens without nobody", func(t *testing.T) {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		r.fs.marker = markerState{Err: errors.New("two markers")}
		r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
		r.fs.claimTaken = true
		code, out, errOut := r.run("buka paksa\n")
		if code != 0 || !r.fs.opened || !strings.HasSuffix(out, unlockC7+"\n") {
			t.Errorf("code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
		}
	})
}

// bufioReaderOf is only to keep bufio imported for the signature check below.
var _ = func(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

var _ = unlockCandidateLock

// TestUnlockNoLockFileMySQLUnreachableStops (R257): a master with no lock file
// whose marker cannot be read because MySQL cannot be reached is not opened
// by any flow: exit 1, P458, no last resort, with and without --ya.
func TestUnlockNoLockFileMySQLUnreachableStops(t *testing.T) {
	for _, args := range [][]string{nil, {"--ya"}} {
		r := newUnlockRig(t, "master", mysql.PromoteLock{})
		setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) {
			return nil, errors.New("too many connections (test)")
		})
		opened := false
		setVar(t, &unlockAfterOpen, func() { opened = true })
		code, out, errOut := r.run("ya\nbuka paksa\n", args...)
		want := fmt.Sprintf(textP458+"\n", errors.New("too many connections (test)"))
		if code != 1 || out != "" || errOut != want || opened {
			t.Errorf("%v: code %d, stdout %q, stderr %q, opened %v; want 1 and %q", args, code, out, errOut, opened, want)
		}
	}
}

// ---- R258: unreadable lock file and lock-master lock on a master ----

// markerPathRig is a master (or unassigned) rig holding an unreadable lock
// file ("unreadable") or a lock-master lock ("cli").
func markerPathRig(t *testing.T, role, kind string) *unlockRig {
	t.Helper()
	var r *unlockRig
	switch kind {
	case "unreadable":
		r = newUnlockRig(t, role, mysql.PromoteLock{})
		if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
	default:
		r = newUnlockRig(t, role, mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)})
	}
	return r
}

// TestUnlockOpenFirstPathsStrictOrder (R258): with a -u marker an unreadable
// lock file or a lock-master lock is opened in the strict order: nobody, the
// claim, the opening; the lock file goes after it as before.
func TestUnlockOpenFirstPathsStrictOrder(t *testing.T) {
	for _, c := range []struct{ role, kind string }{{"master", "unreadable"}, {"master", "cli"}, {"unassigned", "cli"}} {
		for _, yes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/ya=%v", c.role, c.kind, yes), func(t *testing.T) {
				r := markerPathRig(t, c.role, c.kind)
				r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
				input, args := "ya\n", []string(nil)
				if yes {
					input, args = "", []string{"--ya"}
				}
				var lerr error
				if c.kind == "unreadable" {
					lerr = r.lockErr(t)
				}
				code, out, errOut := r.run(input, args...)
				if code != 0 {
					t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
				}
				i, j, k := r.fs.index("NobodyFirst"), r.fs.index("WaitClaimFree"), r.fs.index("OpenWrites")
				if i < 0 || j < i || k < j {
					t.Errorf("calls %q: want NobodyFirst, WaitClaimFree, OpenWrites", r.fs.calls)
				}
				if _, err := os.Stat(filepath.Join(r.dir, mysql.LockFile)); err == nil {
					t.Errorf("the lock file stands")
				}
				if c.kind == "unreadable" {
					// P404 first, with the doubt as its cause (R268), then P82.
					w := out
					if yes {
						w = errOut
					}
					cause := fmt.Sprintf(wantP404Unreadable, lerr)
					if !strings.Contains(w, "Kandidat promote dengan server_uuid "+testCandUUID+" mungkin sudah membuka tulis ("+cause+")") {
						t.Errorf("P404 with the unreadable cause is not printed: %q %q", out, errOut)
					}
					if strings.Contains(out+errOut, causeLeaseLostText) {
						t.Errorf("the lease-lost cause was printed over an unreadable lock file: %q %q", out, errOut)
					}
					if !yes && strings.Index(out, "Kandidat promote") > strings.Index(out, "Kunci promosi di server ini tidak bisa dibaca") {
						t.Errorf("P82 comes before P404: %q", out)
					}
					if !yes && !strings.Contains(out, "Kunci promosi di server ini tidak bisa dibaca") {
						t.Errorf("P82 is not asked: %q", out)
					}
				} else if strings.Contains(out+errOut, "Kandidat promote dengan server_uuid") {
					t.Errorf("P404 printed under a lock-master lock: %q %q", out, errOut)
				}
			})
		}
	}
}

// lockErr is why the rig's lock file cannot be read.
func (r *unlockRig) lockErr(t *testing.T) error {
	t.Helper()
	_, _, err := r.p.ReadLock()
	if err == nil {
		t.Fatal("the lock file reads")
	}
	return err
}

// TestUnlockUnreadableLockP404P461 (R268): an unreadable lock file prints P404 with
// the doubt as its cause when the marker names a candidate (the -u form or the
// 62-character form), P461 when it names none (no marker, or one that cannot be
// read), then asks P82 (or goes on with --ya); the 62-character form keeps the
// old flow after that.
func TestUnlockUnreadableLockP404P461(t *testing.T) {
	cases := []struct {
		name   string
		marker markerState
		p404   bool
	}{
		{"-u marker", markerState{Leftover: true, UUID: testCandUUID}, true},
		{"62-character marker", markerState{UUID: testCandUUID}, true},
		{"no marker", markerState{}, false},
		{"marker unreadable", markerState{Err: errors.New("dua tanda")}, false},
	}
	for _, c := range cases {
		for _, yes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ya=%v", c.name, yes), func(t *testing.T) {
				r := markerPathRig(t, "master", "unreadable")
				r.fs.marker = c.marker
				input, args := "tidak\n", []string(nil)
				if yes {
					input, args = "", []string{"--ya"}
				}
				lerr := r.lockErr(t)
				_, out, errOut := r.run(input, args...)
				w := out
				if yes {
					w = errOut
				}
				p404 := "Kandidat promote dengan server_uuid " + testCandUUID + " mungkin sudah membuka tulis (" + fmt.Sprintf(wantP404Unreadable, lerr) + ")"
				p461 := fmt.Sprintf(wantP461, lerr)
				if c.p404 {
					if !strings.Contains(w, p404) || strings.Contains(out+errOut, p461) {
						t.Errorf("want P404 with the unreadable cause and no P461: %q %q", out, errOut)
					}
				} else if !strings.Contains(w, p461) || strings.Contains(out+errOut, "Kandidat promote dengan server_uuid") {
					t.Errorf("want P461 and no P404: %q %q", out, errOut)
				}
				if !yes && !strings.Contains(out, "Kunci promosi di server ini tidak bisa dibaca") {
					t.Errorf("P82 is not asked after it: %q", out)
				}
			})
		}
	}
}

// TestUnlockOpenFirstPathsNobodyFailsOpensNothing (R258): nobody failing is
// P413 (+P417 without --ya), nothing opened and the lock file kept; a claim
// held is P414.
func TestUnlockOpenFirstPathsNobodyFailsOpensNothing(t *testing.T) {
	for _, kind := range []string{"unreadable", "cli"} {
		t.Run(kind+"/nobody fails", func(t *testing.T) {
			r := markerPathRig(t, "master", kind)
			r.fs.marker = markerState{Err: errors.New("two markers")}
			r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
			input := "ya\n\n"
			if kind == "cli" {
				input = "\n"
			}
			code, out, errOut := r.run(input)
			if code != 1 || !strings.Contains(errOut, "tidak bisa diganti (lift lock busy)") || !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") || r.fs.opened {
				t.Errorf("code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
			}
			if _, err := os.Stat(filepath.Join(r.dir, mysql.LockFile)); err != nil {
				t.Errorf("the lock file was removed: %v", err)
			}
			code, out, errOut = r.run("", "--ya")
			if code != 1 || strings.Contains(out, "JALAN TERAKHIR") || r.fs.opened {
				t.Errorf("--ya: code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
			}
		})
		t.Run(kind+"/claim held", func(t *testing.T) {
			r := markerPathRig(t, "master", kind)
			r.fs.marker = markerState{Err: errors.New("two markers")}
			r.fs.waitBusy, r.fs.waitHolder = true, holderInfo{ID: 55, Account: "app@10.0.0.9"}
			code, out, errOut := r.run("ya\n", "--ya")
			if code != 1 || !strings.Contains(errOut, "dipegang sambungan id 55 dari app@10.0.0.9") || r.fs.opened {
				t.Errorf("code %d, stdout %q, stderr %q, opened %v", code, out, errOut, r.fs.opened)
			}
		})
	}
}

// TestUnlockOpenFirstPathsHonestMarkerAsToday (R258): a marker that reads
// absent, nobody or 62 characters leaves the old flow alone: handled false,
// only the marker read is sent.
func TestUnlockOpenFirstPathsHonestMarkerAsToday(t *testing.T) {
	for _, kind := range []string{"unreadable", "cli"} {
		r := markerPathRig(t, "master", kind)
		var out, errOut bytes.Buffer
		l, _, lerr := r.p.ReadLock()
		_, handled := unlockMarkerGuard(r.p, "master", kind, l, lerr, false, bufio.NewReader(strings.NewReader("")), &out, &errOut)
		// An unreadable lock file prints P461 first (R268: the marker names no
		// candidate); the old flow (P82) follows it.
		wantOut := ""
		if kind == "unreadable" {
			wantOut = fmt.Sprintf(wantP461, lerr) + "\n"
		}
		if handled || out.String() != wantOut || errOut.Len() != 0 {
			t.Errorf("%s: handled %v, stdout %q, stderr %q; want stdout %q", kind, handled, out.String(), errOut.String(), wantOut)
		}
		for _, call := range r.fs.calls {
			if call != "Marker" {
				t.Errorf("%s: %s sent on an honest marker", kind, call)
			}
		}
	}
}

// TestUnlockOpenFirstPathsMySQLUnreachableP458 (R258): the marker cannot be
// read because MySQL cannot be reached: P458, nothing opened.
func TestUnlockOpenFirstPathsMySQLUnreachableP458(t *testing.T) {
	for _, c := range []struct{ role, kind string }{{"master", "unreadable"}, {"master", "cli"}, {"unassigned", "cli"}} {
		r := markerPathRig(t, c.role, c.kind)
		setVar(t, &openUnlockSession, func(*mysql.Pins, *mysql.CLIUnlockSign) (unlockSession, error) {
			return nil, errors.New("down (test)")
		})
		code, out, errOut := r.run("ya\n", "--ya")
		if code != 1 || out != "" || errOut != fmt.Sprintf(textP458+"\n", errors.New("down (test)")) {
			t.Errorf("%s/%s: code %d, stdout %q, stderr %q", c.role, c.kind, code, out, errOut)
		}
	}
}

// A forced opening removes the put-back record an earlier lift left in the
// lift lock file: the next agent start would lock the opened master again.
func TestForceOpenClearsPutBackRecord(t *testing.T) {
	r := forcedRig(t)
	lift := filepath.Join(t.TempDir(), "lift.lock")
	if err := os.Chmod(filepath.Dir(lift), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lift, []byte(`{"put_back_pending":{"kind":"marker","at":"2026-12-12T10:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	setVar(t, &cliLiftLock, lift)
	if code, out, errOut := r.run("ya\nbuka paksa\n"); code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if data, err := os.ReadFile(lift); err != nil || len(data) != 0 {
		t.Errorf("lift lock file = %q (%v), want the record removed", data, err)
	}
}

// The last resort works on the run that offers it: dbp-nobody written by this
// very run is no change of the lock, and a lock whose claim P417 showed may
// read claimed by then. A change somebody else made still refuses.
func TestForceOpenAfterOwnNobody(t *testing.T) {
	holder := holderInfo{ID: 55, Account: "dbpanel_cek@10.0.0.9"}
	const other = "11111111-2222-3333-4444-555555555555"
	hold := func(r *unlockRig) {
		r.fs.waitBusy, r.fs.waitHolder = true, holder
		r.fs.claimHeld, r.fs.claimHolder = true, holder
	}
	// nobodyAs: the marker reads m once NobodyFirst ran.
	nobodyAs := func(r *unlockRig, m markerState) {
		r.fs.probe = func(call string) {
			if call == "NobodyFirst" {
				r.fs.marker = m
			}
		}
	}
	for _, c := range []struct {
		name     string
		rig      func(t *testing.T) *unlockRig
		input    string
		wantOpen bool
	}{
		{"-u, no lock file", func(t *testing.T) *unlockRig {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
			nobodyAs(r, markerState{})
			return r
		}, "ya\nbuka paksa\n", true},
		{"unreadable marker, no lock file", func(t *testing.T) *unlockRig {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.marker = markerState{Err: errors.New("two markers")}
			nobodyAs(r, markerState{})
			return r
		}, "buka paksa\n", true},
		{"-u, unreadable lock file", func(t *testing.T) *unlockRig {
			r := markerPathRig(t, "master", "unreadable")
			r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
			nobodyAs(r, markerState{})
			return r
		}, "ya\nbuka paksa\n", true},
		{"unreadable marker readable after a failed write", func(t *testing.T) *unlockRig {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.marker = markerState{Err: errors.New("two markers")}
			r.fs.nobody = &nobodyFailure{Cause: errors.New("lift lock busy")}
			nobodyAs(r, markerState{Leftover: true, UUID: testCandUUID})
			return r
		}, "buka paksa\n", true},
		{"lock file, claimed only after the question", func(t *testing.T) *unlockRig {
			r := newUnlockRig(t, "master", claimRuleLock())
			r.fs.probe = func(call string) {
				if call == "WaitClaimFree" {
					r.fs.state = mysql.ClaimState{Claimed: true, Cause: "klaim dipegang"}
				}
			}
			return r
		}, "ya\nbuka paksa\n", true},
		{"another -u written since", func(t *testing.T) *unlockRig {
			r := newUnlockRig(t, "master", mysql.PromoteLock{})
			r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
			r.fs.probe = func(call string) {
				switch call {
				case "NobodyFirst":
					r.fs.marker = markerState{}
				case "BackupHolder", "ClaimHolder": // while P417 is put together
					r.fs.marker = markerState{Leftover: true, UUID: other}
				}
			}
			return r
		}, "ya\nbuka paksa\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := c.rig(t)
			hold(r)
			r.fs.claimTaken = true
			code, out, errOut := r.run(c.input)
			if !strings.Contains(out, "JALAN TERAKHIR: buka paksa.") {
				t.Fatalf("P417 not offered: %q %q", out, errOut)
			}
			if r.fs.opened != c.wantOpen || (code == 0) != c.wantOpen {
				t.Errorf("code %d, opened %v, want opened %v\n%s", code, r.fs.opened, c.wantOpen, errOut)
			}
			if refused := strings.Contains(errOut, unlockMasterLockChanged); refused == c.wantOpen {
				t.Errorf("refused as changed: %v\n%s", refused, errOut)
			}
		})
	}
	// A -u marker of another candidate between the question and the answer.
	r := newUnlockRig(t, "master", mysql.PromoteLock{})
	r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
	n := 0
	r.fs.probe = func(call string) {
		if call == "Marker" {
			if n++; n == 2 {
				r.fs.marker.UUID = other
			}
		}
	}
	if code, _, errOut := r.run("ya\n"); code != 1 || r.fs.opened || !strings.Contains(errOut, unlockMasterLockChanged) {
		t.Errorf("another candidate's -u: code %d, opened %v, %q; want refused as changed", code, r.fs.opened, errOut)
	}
}

// A flock that cannot be taken is no failed removal: P481 names what to look
// at, with and without a lock file, and nothing is opened.
func TestUnlockFlockNotTakenP481(t *testing.T) {
	for _, l := range []mysql.PromoteLock{claimRuleLock(), {}} {
		r := newUnlockRig(t, "master", l)
		if l.Candidate == "" {
			r.fs.marker = markerState{Leftover: true, UUID: testCandUUID}
		}
		path := filepath.Join(r.dir, mysql.LockFlockFile)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil { // cannot be opened for writing
			t.Fatal(err)
		}
		code, out, errOut := r.run("ya\n")
		if code != 1 || r.fs.opened || r.fs.called("NobodyFirst") ||
			!strings.HasPrefix(errOut, "berkas kunci promote di server ini tidak bisa diambil untuk dipakai (") ||
			!strings.Contains(errOut, "sistem berkas direktori agent "+r.dir) || strings.Contains(errOut, "gagal dihapus") {
			t.Errorf("code %d, opened %v, stdout %q, stderr %q; want P481", code, r.fs.opened, out, errOut)
		}
	}
}
