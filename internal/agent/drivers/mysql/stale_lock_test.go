package mysql_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent"
	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// staleCandidateLock is a planned promotion's lock, as mysql.lockForPromote
// writes it on the old master.
func staleCandidateLock() mysql.PromoteLock {
	return mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}
}

// p174 is unlock-master's question on a server pinned replica,
// quarantined or unassigned holding a candidate's promote lock: the role,
// the candidate, the deadline.
const p174 = "Server ini dipin sebagai %s dan masih menyimpan kunci promote untuk kandidat %s (tenggat %s) dari saat ia " +
	"menjadi master. Perintah ini hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah " +
	"kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan kandidat itu bila kelak dipin master lagi; bila kandidat " +
	"itu sudah menjadi master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja " +
	"untuk membatalkan: "

// p175 is what unlock-master says once that lock is removed.
const p175 = "Kunci promote lama dihapus. MySQL server ini tidak diubah."

// TestSetRoleKeepsCandidateLock (R113, N-2): a role change never touches
// the promote lock file: a candidate's lock, a lock-master lock and a file
// that cannot be read stay byte for byte through replica, quarantined,
// unassigned and back to master.
func TestSetRoleKeepsCandidateLock(t *testing.T) {
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}
	for _, name := range []string{"candidate", "lock-master", "unreadable"} {
		for _, role := range []string{"replica", "quarantined", "unassigned"} {
			dir := pinDir(t, "master", "")
			p := mustPins(t, dir)
			switch name {
			case "candidate":
				if err := p.WriteLock(staleCandidateLock()); err != nil {
					t.Fatal(err)
				}
			case "lock-master":
				if err := p.WriteLock(cli); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := pinFile(t, dir, mysql.LockFile)
			for _, to := range []string{role, "master"} {
				if err := p.SetRole(to); err != nil {
					t.Fatalf("%s lock: set-role %s: %v", name, to, err)
				}
				if got := pinFile(t, dir, mysql.LockFile); got != before || got == "" {
					t.Errorf("%s lock: after set-role %s (via %s) lock file %q; want %q unchanged", name, to, role, got, before)
				}
			}
		}
	}
}

// TestPromoteToMasterClearsCandidateLock (I-1): a candidate's lock left
// on a server from when it was a master is removed when it is promoted,
// before the role is written; a lock-master lock stays.
func TestPromoteToMasterClearsCandidateLock(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.2:3306")
	p := mustPins(t, dir)
	if err := p.WriteLock(staleCandidateLock()); err != nil {
		t.Fatal(err)
	}
	if err := p.PromoteToMaster(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("candidate lock after PromoteToMaster: present %v (%v); want gone", ok, err)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
		t.Errorf("role = %q, want master", role)
	}

	dir = pinDir(t, "replica", "10.0.0.2:3306")
	p = mustPins(t, dir)
	if err := p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := p.PromoteToMaster(); err != nil {
		t.Fatal(err)
	}
	if l, ok, err := p.ReadLock(); !ok || err != nil || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock-master lock after PromoteToMaster = %+v, %v, %v; want kept", l, ok, err)
	}
}

// TestSettleRebuiltClearsCandidateLock (R113): the end of a rebuilt
// quarantine removes a candidate's lock left from when the server was a
// master, before the replica pin is written; a lock-master lock and a
// file that cannot be read stay. When the lock cannot be removed (its
// flock held) the quarantine is not ended.
func TestSettleRebuiltClearsCandidateLock(t *testing.T) {
	const src = "10.0.0.1:3306"
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}
	for _, c := range []struct {
		name     string
		write    func(t *testing.T, dir string, p *mysql.Pins)
		wantGone bool
	}{
		{"candidate", func(t *testing.T, _ string, p *mysql.Pins) {
			if err := p.WriteLock(staleCandidateLock()); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"lock-master", func(t *testing.T, _ string, p *mysql.Pins) {
			if err := p.WriteLock(cli); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"unreadable", func(t *testing.T, dir string, _ *mysql.Pins) {
			if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		dir := pinDir(t, "quarantined", src)
		p := mustPins(t, dir)
		c.write(t, dir, p)
		before := pinFile(t, dir, mysql.LockFile)
		settled, err := p.SettleRebuilt("10.0.0.1", 3306)
		if err != nil || !settled {
			t.Fatalf("%s: SettleRebuilt = %v, %v; want settled", c.name, settled, err)
		}
		if role := pinFile(t, dir, mysql.RoleFile); role != "replica" {
			t.Errorf("%s: role = %q, want replica", c.name, role)
		}
		got := pinFile(t, dir, mysql.LockFile)
		if c.wantGone && got != "" {
			t.Errorf("%s: lock file after the settle = %q, want gone", c.name, got)
		}
		if !c.wantGone && got != before {
			t.Errorf("%s: lock file after the settle = %q, want %q kept", c.name, got, before)
		}
	}

	// The lock cannot be removed: the quarantine stays.
	t.Cleanup(mysql.SetLockFlockWait(50 * time.Millisecond))
	dir := pinDir(t, "quarantined", src)
	p := mustPins(t, dir)
	if err := p.WriteLock(staleCandidateLock()); err != nil {
		t.Fatal(err)
	}
	release, err := mysql.HoldLockFlock(mustPins(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if settled, err := p.SettleRebuilt("10.0.0.1", 3306); err == nil || settled {
		t.Errorf("SettleRebuilt with the lock's flock held = %v, %v; want an error", settled, err)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "quarantined" {
		t.Errorf("role after a settle that could not remove the lock = %q, want quarantined", role)
	}
	if got := pinFile(t, dir, mysql.LockFile); got == "" {
		t.Error("lock gone; want it kept when the flock cannot be had")
	}
}

// TestRequarantineKeepsCandidateLock (R113): mysql.quarantine on a server
// already quarantined reads no new master, so it proves nothing about a
// candidate's lock left from when the server was a master: the lock stays,
// as does a lock-master lock.
func TestRequarantineKeepsCandidateLock(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	for _, l := range []mysql.PromoteLock{staleCandidateLock(), {Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}} {
		if err := r.d.Pins().WriteLock(l); err != nil {
			t.Fatal(err)
		}
		before := pinFile(t, r.dir, mysql.LockFile)
		if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); !res.Already {
			t.Fatalf("second quarantine = %+v, want already", res)
		}
		if got := pinFile(t, r.dir, mysql.LockFile); got != before {
			t.Errorf("%s lock after requarantine = %q, want %q kept", l.Candidate, got, before)
		}
	}
}

// p177 is mysql.configure's refusal to lift read-only for the clone
// plugin under a candidate's promote lock on a server pinned replica,
// quarantined or unassigned (%s, the role).
const p177 = "server ini dipin sebagai %s dan masih menyimpan kunci promote dari saat ia menjadi master; plugin clone " +
	"tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Hapus kunci lama itu di server ini dengan sudo " +
	"dbpanel agent unlock-master (di server yang bukan master perintah itu bertanya dulu, hanya menghapus kunci, dan " +
	"tidak membuka MySQL), lalu ulangi"

// TestQuarantineLockRemovalFailureEndsAtP177 (R113, path (f)): a panel
// quarantine that could not remove the promote lock after it wrote the
// quarantine pin leaves the lock; the panel's retry (requarantine) leaves
// it too; the rebuild's mysql.configure with the clone plugin is refused
// with P177; unlock-master asks P174 and, on "ya", removes only the lock
// file (MySQL stays read-only), after which mysql.configure goes through.
func TestQuarantineLockRemovalFailureEndsAtP177(t *testing.T) {
	r := newQuarantineRig(t)
	cliAgentDir(t, r.dir, r.inst)
	r.promoted()
	l := mysql.PromoteLock{Candidate: guardCandidateKey, Addr: "10.9.9.9", Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	if err := r.d.Pins().WriteLock(l); err != nil {
		t.Fatal(err)
	}
	lockText := pinFile(t, r.dir, mysql.LockFile)
	restore := mysql.SetClearLock(func(*mysql.Pins) error { return errors.New("hapus kunci gagal (test)") })
	if resp := r.quarantine(quarantineParams); resp.OK {
		restore()
		t.Fatalf("quarantine with ClearLock failing = %+v, want an error", resp)
	}
	restore()
	if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
		t.Fatalf("role after the failed quarantine = %q, want quarantined", role)
	}
	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); !res.Already {
		t.Fatalf("retried quarantine = %+v, want already", res)
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != lockText {
		t.Fatalf("lock file after the retried quarantine = %q, want %q kept", got, lockText)
	}

	approveRebuild(t, r.dir, guardCandidateKey)
	clone := proto.ConfigureParams{Role: "replica", EnableClone: true}
	wantRefusalOrError(t, "configure with the clone plugin under the lock", r.dispatch("mysql.configure", clone),
		fmt.Sprintf(p177, "quarantined"))

	var stdout, stderr bytes.Buffer
	seams := agent.CLISeams{LayoutHost: func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil }}
	code := agent.RunCLIWith([]string{"unlock-master", "--dir", r.dir}, strings.NewReader("ya\n"), &stdout, &stderr, seams)
	want := fmt.Sprintf(p174, "quarantined", l.Candidate, l.Deadline.Local().Format(time.RFC3339)) + p175 + "\n"
	// A lock of an older agent is claimed by doubt: P404 in its non-master form
	// comes first (5b-3d, R256).
	if code != 0 || !strings.HasPrefix(stdout.String(), "Kandidat promote dengan server_uuid tidak diketahui mungkin sudah membuka tulis (kunci dipasang agent versi lama).") ||
		!strings.Contains(stdout.String(), "Sesudah ya, perintah ini hanya menghapus berkas kunci; MySQL server ini tidak dibuka dan tidak diubah") ||
		!strings.HasSuffix(stdout.String(), "\n"+want) || stderr.String() != "" {
		t.Fatalf("unlock-master = %d, stdout %q, stderr %q; want 0, P404, P174 then P175", code, stdout.String(), stderr.String())
	}
	if got := pinFile(t, r.dir, mysql.LockFile); got != "" {
		t.Errorf("lock file after unlock-master = %q, want gone", got)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after unlock-master: super_read_only=%v read_only=%v, want both ON", sro, ro)
	}
	if resp := r.dispatch("mysql.configure", clone); !resp.OK {
		t.Errorf("configure after the lock went = %+v, want it done", resp.Error)
	}
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("after configure: super_read_only=%v read_only=%v, want both ON", sro, ro)
	}
}

// wantRefusalOrError fails unless r failed with exactly the message want.
func wantRefusalOrError(t *testing.T, what string, r proto.Response, want string) {
	t.Helper()
	if r.OK || r.Error == nil {
		t.Errorf("%s = %+v, want refused", what, r)
		return
	}
	if r.Error.Message != want {
		t.Errorf("%s:\n got %q\nwant %q", what, r.Error.Message, want)
	}
}

// TestOldMasterRelockedAfterRoleRoundTrip (R113, N-2; paths (a) to (d)):
// a master under a candidate's promote lock whose role root changes to
// quarantined or replica (with, for quarantined, the panel's quarantine
// sent again meanwhile) and back to master still holds the lock: the
// guard locks it again within one round, mysql.setReadOnly{off} is
// refused for the lock, and unlock-master asks C9 for the same candidate.
func TestOldMasterRelockedAfterRoleRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name, via    string
		requarantine bool
	}{
		{"quarantined", "quarantined", false},
		{"replica", "replica", false},
		{"quarantined, then the panel's quarantine", "quarantined", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLockRig(t, guardCandidateKey)
			cliAgentDir(t, r.dir, r.inst)
			l, ok, err := r.d.Pins().ReadLock()
			if err != nil || !ok {
				t.Fatalf("lock = %v, %v", ok, err)
			}
			lockText := pinFile(t, r.dir, mysql.LockFile)
			runAgentCLI(t, r.inst, "set-role", c.via, "--ya", "--dir", r.dir)
			if c.requarantine {
				runAgentCLI(t, r.inst, "set-source", guardCandidateKey, "--dir", r.dir)
				if res := decode[proto.QuarantineResult](t, r.dispatch("mysql.quarantine", quarantineParams)); !res.Already {
					t.Fatalf("panel quarantine = %+v, want already", res)
				}
			}
			runAgentCLI(t, r.inst, "set-role", "master", "--ya", "--dir", r.dir)
			if got := pinFile(t, r.dir, mysql.LockFile); got != lockText {
				t.Fatalf("lock file after the round trip = %q, want %q", got, lockText)
			}
			// Opened by hand meanwhile: the guard's next round locks again.
			execAll(t, r.db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			r.tick(-time.Hour)
			r.wantLocked("after one guard round")
			wantRefused(t, "setReadOnly off", r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}),
				"dikunci untuk promosi", guardCandidateKey)
			var stdout, stderr bytes.Buffer
			code := agent.RunCLIWith([]string{"unlock-master", "--dir", r.dir}, strings.NewReader("tidak\n"), &stdout, &stderr,
				agent.CLISeams{LayoutHost: func(config.Config) (mysql.Host, error) { return r.inst.Host(), nil }})
			c9 := fmt.Sprintf("Server ini dikunci untuk promote kandidat %s (tenggat %s).", l.Candidate, l.Deadline.Local().Format(time.RFC3339))
			if code != 1 || !strings.Contains(stdout.String(), c9) || !strings.HasSuffix(stdout.String(), "Dibatalkan; kunci tidak dibuka.\n") {
				t.Errorf("unlock-master = %d, stdout %q, stderr %q; want C9 for %s, then cancelled", code, stdout.String(), stderr.String(), l.Candidate)
			}
			r.wantLocked("after the cancelled unlock-master")
		})
	}
}
