package mysql_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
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
