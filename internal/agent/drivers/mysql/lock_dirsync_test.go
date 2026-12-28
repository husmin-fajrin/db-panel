package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// failDirSync makes every directory fsync fail until restore is called.
func failDirSync(t *testing.T) (restore func()) {
	t.Helper()
	restore = mysql.SetSyncDirErr(func(string) error { return errors.New("sync gagal (test)") })
	t.Cleanup(restore)
	return restore
}

// TestLockRemovalNeedsDirSync (R-112): a removal whose directory cannot be
// synced is reported as failed, also when tried again, since a power loss
// could bring the file back.
func TestLockRemovalNeedsDirSync(t *testing.T) {
	deadline := time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: deadline}
	cand := mysql.PromoteLock{Candidate: "srv-2", Deadline: deadline}
	for _, c := range []struct {
		name   string
		lock   mysql.PromoteLock
		remove func(p *mysql.Pins) (removed bool, err error)
	}{
		{"ClearLock", cand, func(p *mysql.Pins) (bool, error) { err := p.ClearLock(); return err == nil, err }},
		{"ClearCandidateLock", cand, func(p *mysql.Pins) (bool, error) { return p.ClearCandidateLock() }},
		{"ClearCandidateLockOf", cand, func(p *mysql.Pins) (bool, error) { return p.ClearCandidateLockOf(cand) }},
		{"ClearCLILockOf", cli, func(p *mysql.Pins) (bool, error) { return p.ClearCLILockOf(cli) }},
		{"RemoveLockFileCLI", cand, func(p *mysql.Pins) (bool, error) { return p.RemoveLockFileCLI(cand) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := mustPins(t, pinDir(t, "master", ""))
			if err := p.WriteLock(c.lock); err != nil {
				t.Fatal(err)
			}
			restore := failDirSync(t)
			if removed, err := c.remove(p); err == nil || removed {
				t.Fatalf("remove with the directory sync failing = %v, %v; want not removed", removed, err)
			}
			restore()
			if err := p.ClearLock(); err != nil {
				t.Fatalf("ClearLock once the disk syncs again: %v", err)
			}
			if _, ok, err := p.ReadLock(); ok || err != nil {
				t.Errorf("ReadLock = %v, %v; want no lock", ok, err)
			}
		})
	}
}

// TestMarkerRemovalNeedsDirSync (R-112): the same for the approval files.
func TestMarkerRemovalNeedsDirSync(t *testing.T) {
	dir := pinDir(t, "quarantined", "")
	p := mustPins(t, dir)
	for name, remove := range map[string]func() error{
		mysql.RebuildApprovalFile: p.RemoveRebuildApproval,
		mysql.RebuildRequestFile:  p.RemoveRebuildRequest,
		mysql.HoldFile:            p.ClearHold,
		mysql.PromotingFile:       p.ClearPromoting,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		restore := failDirSync(t)
		if err := remove(); err == nil {
			t.Errorf("%s removed with the directory sync failing: no error", name)
		}
		if err := remove(); err == nil {
			t.Errorf("%s: second try claims removed while the directory still cannot be synced", name)
		}
		restore()
		if err := remove(); err != nil {
			t.Errorf("%s once the disk syncs again: %v", name, err)
		}
	}
}

// TestStartLockNeedsDirSync (R-112): a start lock whose directory entries
// cannot be synced is not reported as holding; the file and the line stay
// (they protect a restart without a power loss) and the guard reports it
// held once the sync works.
func TestStartLockNeedsDirSync(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	ctx := context.Background()
	r := newGuardRig(t, inst, pinDir(t, "quarantined", ""))

	restore := failDirSync(t)
	st := r.d.LockStart(ctx, h)
	if st.Locked || !strings.Contains(st.Reason, "belum tersimpan ke disk") {
		t.Fatalf("lockStart with the directory sync failing = %+v; want not locked", st)
	}
	if line, file := r.lineAndFile(); !line || !file {
		t.Fatalf("line=%v file=%v; want both kept", line, file)
	}
	now := time.Now().Add(2 * time.Minute)
	r.tickAt(now)
	if got := r.d.StartLock(); got == nil || got.Locked {
		t.Fatalf("StartLock() after a tick, sync still failing = %+v; want not locked", got)
	}
	restore()
	r.tickAt(now.Add(2 * time.Minute))
	if got := r.d.StartLock(); got == nil || !got.Locked {
		t.Fatalf("StartLock() once the disk syncs again = %+v; want locked", got)
	}
}

// TestStartLockReleaseNeedsDirSync (R-112): a release whose directory
// cannot be synced is an error, never leaves the line without its file, and
// succeeds once tried again.
func TestStartLockReleaseNeedsDirSync(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	ctx := context.Background()
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatal(err)
	}
	r := newGuardRig(t, inst, pinDir(t, "master", ""))

	restore := failDirSync(t)
	for range 2 {
		if _, err := mysql.ReleaseStartLock(ctx, h); err == nil {
			t.Fatal("release with the directory sync failing succeeded")
		}
		if line, file := r.lineAndFile(); line && !file {
			t.Fatal("line without its file")
		}
	}
	restore()
	if _, err := mysql.ReleaseStartLock(ctx, h); err != nil {
		t.Fatal(err)
	}
	if line, file := r.lineAndFile(); line || file {
		t.Errorf("line=%v file=%v; want neither", line, file)
	}
}

// TestStartLockReleaseReportsLockFileDir (R-112): only the lock file's own
// directory cannot be synced, after the line is gone: the release says the
// file is not removed.
func TestStartLockReleaseReportsLockFileDir(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	h := inst.Host()
	ctx := context.Background()
	if err := mysql.WriteStartLock(ctx, h); err != nil {
		t.Fatal(err)
	}
	path, err := mysql.StartLockPath(inst.Layout())
	if err != nil {
		t.Fatal(err)
	}
	// The line may name a lock file in another directory (an older layout).
	other := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.Rename(path, other); err != nil {
		t.Fatal(err)
	}
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inst.ConfigFile, []byte(strings.ReplaceAll(string(cnf), path, other)), 0o644); err != nil {
		t.Fatal(err)
	}
	restore := mysql.SetSyncDirErr(func(dir string) error {
		if dir == filepath.Dir(other) {
			return errors.New("sync gagal (test)")
		}
		return nil
	})
	t.Cleanup(restore)
	_, err = mysql.ReleaseStartLock(ctx, h)
	var fe *mysql.StartLockFileError
	if !errors.As(err, &fe) || fe.Path != other {
		t.Fatalf("release = %v; want StartLockFileError for %s", err, other)
	}
}

// TestNewLockUnsyncedAgreesWithDisk (R-112): a new promote lock whose
// directory cannot be synced is taken away again, so "not locked" is true;
// when it cannot be removed, it stays whole and the error says so.
func TestNewLockUnsyncedAgreesWithDisk(t *testing.T) {
	l := mysql.PromoteLock{Candidate: "srv-2", Deadline: time.Date(2026, 11, 6, 11, 0, 0, 0, time.UTC)}
	for _, removable := range []bool{true, false} {
		t.Run(fmt.Sprintf("removable=%v", removable), func(t *testing.T) {
			p := mustPins(t, pinDir(t, "master", ""))
			if !removable {
				t.Cleanup(mysql.SetLockFileHooks(nil, func() error { return errors.New("hapus gagal (test)") }))
			}
			undone := false
			_, written, err := p.WriteLockIfNoneMarked(l, func(*mysql.PromoteLock) (func(), error) {
				failDirSync(t)
				return func() { undone = true }, nil
			})
			var stands *mysql.LockStandsUnsyncedError
			_, ok, rerr := p.ReadLock()
			if err == nil || written || rerr != nil {
				t.Fatalf("write = %v, %v (read %v)", written, err, rerr)
			}
			if ok == removable || undone != removable || errors.As(err, &stands) == removable {
				t.Errorf("lock stands=%v undone=%v error=%v", ok, undone, err)
			}
		})
	}
}

// TestLockForPromoteUnsyncedLeavesMasterWritable (R-112): the answer "master
// tidak dikunci" stays true after the guard's rounds.
func TestLockForPromoteUnsyncedLeavesMasterWritable(t *testing.T) {
	m := newLockedMaster(t)
	mdb := rootDB(t, m.master)
	var restore func()
	t.Cleanup(mysql.SetAfterLockMarker(func() { restore = failDirSync(t) }))
	resp := m.r.dispatch("mysql.lockForPromote", proto.LockForPromoteParams{Candidate: m.cred, TimeoutSec: 600})
	if restore == nil {
		t.Fatalf("the lock file was never written: %+v", resp)
	}
	restore()
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "master tidak dikunci") {
		t.Fatalf("lock = %+v", resp)
	}
	for i := range 2 {
		if err := m.r.d.GuardTick(context.Background(), time.Now().Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := m.r.d.Pins().ReadLock(); ok || err != nil {
		t.Errorf("lock file: %v, %v; want none", ok, err)
	}
	if sro, ro := readOnly(t, mdb); sro || ro {
		t.Errorf("flags: super_read_only=%v read_only=%v; want both OFF", sro, ro)
	}
}

// TestPromoteToMasterFinishesPastUnsyncedRemoval (R-112): the old lock is
// gone but not yet durably: its armed entry still goes and the server is
// pinned master; the error comes at the end.
func TestPromoteToMasterFinishesPastUnsyncedRemoval(t *testing.T) {
	dir := pinDir(t, "replica", "10.0.0.1:3306")
	p := mustPins(t, dir)
	const nonce = "0123456789abcdef"
	l := mysql.PromoteLock{Candidate: "10.0.0.2:3306", Deadline: time.Now().Add(time.Hour), Nonce: nonce}
	if err := p.WriteLock(l); err != nil {
		t.Fatal(err)
	}
	if err := p.ArmEntry(mysql.ArmedEntry{Nonce: nonce, UUID: "aaaaaaaabbbbccccddddeeeeeeeeeeee", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	failed := false
	t.Cleanup(mysql.SetSyncDirErr(func(string) error {
		if _, err := os.Lstat(filepath.Join(dir, mysql.LockFile)); errors.Is(err, os.ErrNotExist) && !failed {
			failed = true
			return errors.New("sync gagal (test)")
		}
		return nil
	}))
	err := p.PromoteToMaster()
	if !errors.Is(err, mysql.ErrUnsynced) {
		t.Fatalf("PromoteToMaster = %v; want the sync failure", err)
	}
	if a := p.ReadArmed(); len(a.Entries) != 0 {
		t.Errorf("armed entries = %+v; want none", a.Entries)
	}
	if !p.RoleIs("master") {
		t.Errorf("role = %q, want master", p.Role())
	}
	if _, err := os.Lstat(filepath.Join(dir, mysql.SourceFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("source pin: %v; want removed", err)
	}
}

// TestUnlockLockMasterUnsyncedRemoval (R-112): unlock-master opens a
// lock-master lock, finishes, and says the removal is not surely on disk.
func TestUnlockLockMasterUnsyncedRemoval(t *testing.T) {
	m := newLockedMaster(t)
	p := m.r.d.Pins()
	if err := p.WriteLock(mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(p.Dir(), mysql.LockFile)
	t.Cleanup(mysql.SetSyncDirErr(func(string) error {
		if _, err := os.Lstat(lock); errors.Is(err, os.ErrNotExist) {
			return errors.New("sync gagal (test)")
		}
		return nil
	}))
	code, out, errOut := runUnlockCLI(t, p.Dir(), m.master.Host(), "ya\n")
	if code != 1 || !strings.Contains(errOut, "belum tentu tersimpan ke disk") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and P768", code, out, errOut)
	}
	if _, ok, err := p.ReadLock(); ok || err != nil {
		t.Errorf("lock file: %v, %v; want none", ok, err)
	}
	if sro, ro := readOnly(t, rootDB(t, m.master)); sro || ro {
		t.Errorf("flags: super_read_only=%v read_only=%v; want both OFF", sro, ro)
	}
}
