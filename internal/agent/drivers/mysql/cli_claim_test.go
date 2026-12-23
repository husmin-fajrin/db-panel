package mysql_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Real-mysqld tests of root's unlock-master on a candidate's lock under the
// lease and claim rules (spec 6.4, "CLI unlock-master" and the crash table):
// the CLI is run for real against a real server, with a hook that stops it at
// a point of the opening order as a crash would, and the agent's guard is
// then run on the same pin directory.

const cliClaimNonce = "0123456789abcdef"
const cliClaimCandidateUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

// cliClaimRig is a lock rig whose lock is one the agent writes under the
// lease and claim rules, with its lease session held by the rig's driver.
type cliClaimRig struct {
	*lockRig
	lease    *mysql.LeaseSession
	lockBoot int64
}

func newCLIClaimRig(t *testing.T) *cliClaimRig {
	t.Helper()
	r := newLockRig(t, guardCandidateKey)
	cliAgentDir(t, r.dir, r.inst)
	// newLockRig already holds the lease of its nonce, which is this lock's
	// (cliClaimNonce == rigNonce): that session is the lock's lease. A
	// second GET_LOCK of the same name from another session would fail.
	s := r.d.LeaseFor(cliClaimNonce)
	if s == nil {
		var err error
		if s, err = mysql.OpenLease(context.Background(), r.inst.Host(), cliClaimNonce); err != nil {
			t.Fatal(err)
		}
		r.d.SetLease(s)
		t.Cleanup(r.d.DropLease)
	}
	var up int64
	var name string
	if err := r.db.QueryRow("SHOW GLOBAL STATUS LIKE 'Uptime'").Scan(&name, &up); err != nil {
		t.Fatal(err)
	}
	var now int64
	if err := r.db.QueryRow("SELECT UNIX_TIMESTAMP()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	boot := now - up
	l := mysql.PromoteLock{Candidate: guardCandidateKey, Addr: "10.9.9.9", Deadline: r.deadline, CandidateUUID: cliClaimCandidateUUID,
		Nonce: cliClaimNonce, Boot: boot, ClaimRule: 1, LeaseConn: uint64(s.ConnID), LeaseStart: time.Unix(boot, 0).UTC()}
	if err := r.d.Pins().WriteLock(l); err != nil {
		t.Fatal(err)
	}
	return &cliClaimRig{lockRig: r, lease: s, lockBoot: boot}
}

// unlock runs "unlock-master --ya" against the rig's server.
func (r *cliClaimRig) unlock(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	seams := agent.CLISeams{
		LayoutHost: func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil },
		Syslog:     func(string) error { return nil },
	}
	code := agent.RunCLIWith(append([]string{"unlock-master", "--dir", r.dir}, args...), strings.NewReader(stdin), &stdout, &stderr, seams)
	return code, stdout.String(), stderr.String()
}

func (r *cliClaimRig) flags(t *testing.T) string {
	t.Helper()
	sro, ro := readOnly(t, r.db)
	return fmt.Sprintf("sro=%v ro=%v", sro, ro)
}

func (r *cliClaimRig) lockNow(t *testing.T) (mysql.PromoteLock, bool) {
	t.Helper()
	l, ok, err := r.d.Pins().ReadLock()
	if err != nil {
		t.Fatal(err)
	}
	return l, ok
}

// crashAt stops the CLI at point as a killed process would.
func cliCrashAt(t *testing.T, point string) {
	t.Helper()
	t.Cleanup(agent.SetUnlockCrashHook(func(p string) bool { return p == point }))
}

// TestUnlockMasterOpenedAtBeforeOpenWrites (spec 6.4, opening order): the
// CLI's file writes and its statements, in order: OpenedAt is on disk while
// MySQL is still locked, OpenWrites follows, OpenDone only after it, the
// file is removed last.
func TestUnlockMasterOpenedAtBeforeOpenWrites(t *testing.T) {
	r := newCLIClaimRig(t)
	var mu sync.Mutex
	var log []string
	add := func(e string) {
		mu.Lock()
		log = append(log, e)
		mu.Unlock()
	}
	t.Cleanup(mysql.SetLockFileHooks(func(openedAt, openDone bool) error {
		add(fmt.Sprintf("write openedAt=%v openDone=%v", openedAt, openDone))
		return nil
	}, func() error {
		add("remove")
		return nil
	}))
	t.Cleanup(agent.SetUnlockCrashHook(func(p string) bool {
		// after-flock is past the flock's release (ruling R284 section 4),
		// not a step of the opening's order.
		if p == "after-nobody" || p == "after-claim" || p == "after-flock" {
			return false
		}
		add(fmt.Sprintf("[%s] %s", p, r.flags(t)))
		return false
	}))
	code, out, errOut := r.unlock(t, "", "--ya")
	if code != 0 {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q", code, out, errOut)
	}
	want := []string{
		"write openedAt=true openDone=false",
		"[after-openedat] sro=true ro=true",
		"[after-openwrites] sro=false ro=false",
		"write openedAt=true openDone=true",
		"[after-opendone] sro=false ro=false",
		"remove",
		"[after-remove] sro=false ro=false",
	}
	if strings.Join(log, "\n") != strings.Join(want, "\n") {
		t.Errorf("order of steps:\n got %q\nwant %q", log, want)
	}
	if _, ok := r.lockNow(t); ok {
		t.Errorf("the lock file stands after the opening")
	}
}

// TestUnlockCLICrashAfterOpenedAt (spec 6.4 crash table, "CLI mati antara 1
// dan 2"): MySQL stays locked, OpenedAt stands; the agent's next round clears
// it, and marks Claimed only when its lease is gone; unlock-master runs again.
func TestUnlockCLICrashAfterOpenedAt(t *testing.T) {
	t.Run("lease still held: not claimed", func(t *testing.T) {
		r := newCLIClaimRig(t)
		cliCrashAt(t, "after-openedat")
		if code, out, errOut := r.unlock(t, "", "--ya"); code != 137 {
			t.Fatalf("crashed unlock-master = %d, %q, %q; want 137", code, out, errOut)
		}
		if l, ok := r.lockNow(t); !ok || l.OpenedAt.IsZero() || !l.OpenDone.IsZero() {
			t.Fatalf("lock after the crash = %+v, %v; want OpenedAt without OpenDone", l, ok)
		}
		if f := r.flags(t); f != "sro=true ro=true" {
			t.Fatalf("flags after the crash: %s; want locked", f)
		}
		r.tick(-time.Hour)
		l, ok := r.lockNow(t)
		if !ok || !l.OpenedAt.IsZero() || l.Claimed {
			t.Errorf("lock after the guard round = %+v, %v; want OpenedAt cleared and not claimed", l, ok)
		}
		if f := r.flags(t); f != "sro=true ro=true" {
			t.Errorf("flags after the guard round: %s", f)
		}
		t.Cleanup(agent.SetUnlockCrashHook(func(string) bool { return false }))
		if code, out, errOut := r.unlock(t, "", "--ya"); code != 0 {
			t.Fatalf("unlock-master again = %d, %q, %q", code, out, errOut)
		}
		if f := r.flags(t); f != "sro=false ro=false" {
			t.Errorf("flags after the second run: %s", f)
		}
	})
	t.Run("lease gone: Claimed", func(t *testing.T) {
		r := newCLIClaimRig(t)
		cliCrashAt(t, "after-openedat")
		if code, out, errOut := r.unlock(t, "", "--ya"); code != 137 {
			t.Fatalf("crashed unlock-master = %d, %q, %q; want 137", code, out, errOut)
		}
		r.d.DropLease()
		r.tick(-time.Hour)
		l, ok := r.lockNow(t)
		if !ok || !l.OpenedAt.IsZero() || !l.Claimed {
			t.Fatalf("lock after the guard round = %+v, %v; want OpenedAt cleared and Claimed", l, ok)
		}
		if f := r.flags(t); f != "sro=true ro=true" {
			t.Errorf("flags after the guard round: %s", f)
		}
		t.Cleanup(agent.SetUnlockCrashHook(func(string) bool { return false }))
		code, out, errOut := r.unlock(t, "", "--ya")
		if code != 0 || !strings.Contains(errOut, "Kandidat promote dengan server_uuid "+cliClaimCandidateUUID) {
			t.Fatalf("unlock-master again = %d, %q, %q; want 0 with P404", code, out, errOut)
		}
		if f := r.flags(t); f != "sro=false ro=false" {
			t.Errorf("flags after the second run: %s", f)
		}
	})
}

// TestUnlockCLICrashAfterOpenWritesBeforeDone ("CLI mati antara 2 berhasil
// dan 3"): MySQL is writable with OpenedAt and no OpenDone; the guard reads it
// as not opened and locks it again (the safe direction); unlock-master runs
// again and opens.
func TestUnlockCLICrashAfterOpenWritesBeforeDone(t *testing.T) {
	r := newCLIClaimRig(t)
	cliCrashAt(t, "after-openwrites")
	if code, out, errOut := r.unlock(t, "", "--ya"); code != 137 {
		t.Fatalf("crashed unlock-master = %d, %q, %q; want 137", code, out, errOut)
	}
	if f := r.flags(t); f != "sro=false ro=false" {
		t.Fatalf("flags after the crash: %s; want writable", f)
	}
	if l, ok := r.lockNow(t); !ok || l.OpenedAt.IsZero() || !l.OpenDone.IsZero() {
		t.Fatalf("lock after the crash = %+v, %v; want OpenedAt without OpenDone", l, ok)
	}
	r.tick(-time.Hour)
	if f := r.flags(t); f != "sro=true ro=true" {
		t.Errorf("flags after the guard round: %s; want locked again", f)
	}
	if l, ok := r.lockNow(t); !ok || !l.OpenedAt.IsZero() {
		t.Errorf("lock after the guard round = %+v, %v; want it kept, OpenedAt cleared", l, ok)
	}
	t.Cleanup(agent.SetUnlockCrashHook(func(string) bool { return false }))
	if code, out, errOut := r.unlock(t, "", "--ya"); code != 0 {
		t.Fatalf("unlock-master again = %d, %q, %q", code, out, errOut)
	}
	if f := r.flags(t); f != "sro=false ro=false" {
		t.Errorf("flags after the second run: %s", f)
	}
	if _, ok := r.lockNow(t); ok {
		t.Errorf("the lock file stands after the second run")
	}
}

// TestUnlockCLICrashAfterOpenDone ("CLI mati antara 3 dan 5"): MySQL is
// writable and the file carries OpenDone; the agent finishes steps 4 to 6
// without locking MySQL again.
func TestUnlockCLICrashAfterOpenDone(t *testing.T) {
	r := newCLIClaimRig(t)
	cliCrashAt(t, "after-opendone")
	if code, out, errOut := r.unlock(t, "", "--ya"); code != 137 {
		t.Fatalf("crashed unlock-master = %d, %q, %q; want 137", code, out, errOut)
	}
	if l, ok := r.lockNow(t); !ok || l.OpenDone.IsZero() {
		t.Fatalf("lock after the crash = %+v, %v; want OpenDone", l, ok)
	}
	r.tick(-time.Hour)
	if _, ok := r.lockNow(t); ok {
		t.Errorf("the lock file stands after the guard round; want steps 4 to 6 done")
	}
	if f := r.flags(t); f != "sro=false ro=false" {
		t.Errorf("flags after the guard round: %s; want still writable (no LockWrites)", f)
	}
}

// TestUnlockClaimReleasedLetsCLIContinue (F4): a session takes the claim
// after the CLI's state read, so the CLI waits for it under the flock; the
// lease guard's round meanwhile cannot take the flock and writes nothing (the
// lock stays unclaimed and the lease is not released); the session lets go
// within the 30 s and the CLI opens. Afterwards, with the claim held again on a
// lock that stands, the lease guard marks Claimed on its next round.
func TestUnlockClaimReleasedLetsCLIContinue(t *testing.T) {
	r := newCLIClaimRig(t)
	ctx := context.Background()
	conn, err := r.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	take := func() {
		t.Helper()
		var got int
		if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 0)", mysql.ClaimLockName).Scan(&got); err != nil || got != 1 {
			t.Fatalf("GET_LOCK = %d, %v", got, err)
		}
	}
	waiting := make(chan struct{})
	t.Cleanup(agent.SetUnlockCrashHook(func(p string) bool {
		if p == "after-nobody" {
			// the CLI has read the state and written nobody: now the claim is taken
			take()
			close(waiting)
		}
		return false
	}))
	type result struct {
		code        int
		out, errOut string
	}
	done := make(chan result, 1)
	go func() {
		code, out, errOut := r.unlock(t, "", "--ya")
		done <- result{code, out, errOut}
	}()
	select {
	case <-waiting:
	case <-time.After(30 * time.Second):
		t.Fatal("the CLI did not reach the claim wait")
	}
	select {
	case res := <-done:
		t.Fatalf("unlock-master ended while the claim was held: %+v", res)
	case <-time.After(1500 * time.Millisecond):
	}
	if f := r.flags(t); f != "sro=true ro=true" {
		t.Errorf("flags while the CLI waits: %s", f)
	}
	// The flock is the CLI's while it waits: the lease guard sees the claim
	// held but cannot take the flock, so it writes nothing and keeps the lease.
	if err := r.d.LeaseTick(ctx); err != nil {
		t.Fatal(err)
	}
	if l, ok := r.lockNow(t); !ok || l.Claimed {
		t.Errorf("the lease guard wrote Claimed while the CLI held the flock: %+v, %v", l, ok)
	}
	if r.d.LeaseFor(cliClaimNonce) == nil {
		t.Errorf("the lease was released while the CLI held the flock")
	}
	if _, err := conn.ExecContext(ctx, "DO RELEASE_LOCK(?)", mysql.ClaimLockName); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.code != 0 {
			t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 0", res.code, res.out, res.errOut)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("unlock-master did not continue after the claim was released")
	}
	if f := r.flags(t); f != "sro=false ro=false" {
		t.Errorf("flags after the CLI: %s", f)
	}
	if _, ok := r.lockNow(t); ok {
		t.Errorf("the lock file stands after the opening")
	}
	// A lock that stands again with the claim held again: the lease guard's
	// next round marks it Claimed.
	l := mysql.PromoteLock{Candidate: guardCandidateKey, Addr: "10.9.9.9", Deadline: r.deadline, CandidateUUID: cliClaimCandidateUUID,
		Nonce: cliClaimNonce, Boot: r.lockBoot, ClaimRule: 1, LeaseConn: uint64(r.lease.ConnID), LeaseStart: time.Unix(r.lockBoot, 0).UTC()}
	if err := r.d.Pins().WriteLock(l); err != nil {
		t.Fatal(err)
	}
	take()
	if err := r.d.LeaseTick(ctx); err != nil {
		t.Fatal(err)
	}
	if l, ok := r.lockNow(t); !ok || !l.Claimed {
		t.Errorf("lock after the lease guard's round with the claim held = %+v, %v; want Claimed", l, ok)
	}
}

// TestUnlockNonMasterClaimedWritesE2 (I4, spec 13, R256): on unassigned,
// replica and quarantined, "ya" on a claimed (here: in doubt, MySQL down)
// lock writes E2 with the candidate's server_uuid and removes the file, sends
// nothing to MySQL; then setReadOnly{off} from the panel is refused: on
// unassigned with P392d's own form, on replica and quarantined by the role
// refusal that answers first.
func TestUnlockNonMasterClaimedWritesE2(t *testing.T) {
	for _, role := range []string{"unassigned", "replica", "quarantined"} {
		t.Run(role, func(t *testing.T) {
			f := &roFake{}
			dir := pinDir(t, map[bool]string{true: "", false: role}[role == "unassigned"], "")
			if err := config.Save(dir, config.Config{PanelAddr: "127.0.0.1:1", ServerID: 1, MySQLSocket: "/nonexistent/mysql.sock"}); err != nil {
				t.Fatal(err)
			}
			r := newPinRig(t, f.host(t), dir)
			l := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
				CandidateUUID: frCandUID, Nonce: cliClaimNonce, Boot: 1700000000, ClaimRule: 1, LeaseConn: 42, LeaseStart: time.Unix(1700000000, 0).UTC()}
			if err := mustPins(t, dir).WriteLock(l); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			// MySQL down: the layout cannot give a host.
			seams := agent.CLISeams{
				LayoutHost: func(config.Config) (mysql.Host, error) { return nil, errors.New("mysql down (test)") },
				Syslog:     func(string) error { return nil },
			}
			code := agent.RunCLIWith([]string{"unlock-master", "--dir", dir}, strings.NewReader("ya\n"), &stdout, &stderr, seams)
			if code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "Sesudah ya, perintah ini hanya menghapus berkas kunci; MySQL server ini tidak dibuka dan tidak diubah") ||
				!strings.HasSuffix(stdout.String(), "Kunci promote lama dihapus. MySQL server ini tidak diubah.\n") {
				t.Fatalf("unlock-master = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
			for _, s := range f.stmts() {
				t.Errorf("a statement reached MySQL: %q", s.q)
			}
			fr, ok, err := mustPins(t, dir).ReadFormerReplica()
			if err != nil || !ok || fr.CandidateUUID != frCandUID {
				t.Fatalf("E2 = %+v, %v, %v", fr, ok, err)
			}
			if _, ok, _ := mustPins(t, dir).ReadLock(); ok {
				t.Errorf("the lock file stands")
			}
			resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
			if role == "unassigned" {
				wantRefusalText(t, "setReadOnly off after E2", resp, wantP392d(frCandUID))
			} else {
				wantRefused(t, "setReadOnly off after E2 on "+role, resp)
				if resp.Error != nil && strings.Contains(resp.Error.Message, "bekas master yang kunci promotenya") {
					t.Errorf("the role refusal must answer first, got P392d: %q", resp.Error.Message)
				}
			}
		})
	}
}
