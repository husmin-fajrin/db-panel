package mysql_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// staleCandidateLock is a planned promotion's lock, as mysql.lockForPromote
// writes it on the old master.
func staleCandidateLock() mysql.PromoteLock {
	return mysql.PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}
}

// TestSetRoleClearsCandidateLock (I-1): set-role replica or quarantined
// removes a candidate's promote lock, which nothing opens on those roles
// and which would lock the server again the day it is promoted; a
// lock-master lock (root's own) and a file that cannot be read stay, and
// master or unassigned keep a candidate's lock (the guard and the unlock
// paths still read it there).
func TestSetRoleClearsCandidateLock(t *testing.T) {
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}
	for _, c := range []struct {
		role     string
		lock     mysql.PromoteLock
		wantGone bool
	}{
		{"replica", staleCandidateLock(), true},
		{"quarantined", staleCandidateLock(), true},
		{"master", staleCandidateLock(), false},
		{"unassigned", staleCandidateLock(), false},
		{"replica", cli, false},
		{"quarantined", cli, false},
	} {
		dir := pinDir(t, "master", "")
		p := mustPins(t, dir)
		if err := p.WriteLock(c.lock); err != nil {
			t.Fatal(err)
		}
		if err := p.SetRole(c.role); err != nil {
			t.Fatalf("set-role %s under %s: %v", c.role, c.lock.Candidate, err)
		}
		_, ok, err := p.ReadLock()
		if err != nil || ok == c.wantGone {
			t.Errorf("set-role %s under a lock of %s: lock left %v (%v); want gone %v", c.role, c.lock.Candidate, ok, err, c.wantGone)
		}
	}
	// An unreadable lock file may be lock-master's: it stays.
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.SetRole("replica"); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.LockFile); got != "{not json" {
		t.Errorf("unreadable lock file after set-role replica = %q; want it kept", got)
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

// p105 is set-role's error when the role is written but a candidate's
// promote lock could not be removed: the role, the cause, the role again.
const p105 = "Peran %s sudah ditulis, tetapi kunci promosi lama di server ini gagal dihapus (%v); jalankan lagi: sudo dbpanel agent set-role %s"

// TestSetRoleLockKeptSaysRoleWritten: when the candidate's lock cannot be
// removed (its flock held), set-role replica has written the role and
// says so (P105), naming set-role again; the lock stays.
func TestSetRoleLockKeptSaysRoleWritten(t *testing.T) {
	t.Cleanup(mysql.SetLockFlockWait(50 * time.Millisecond))
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	if err := p.WriteLock(staleCandidateLock()); err != nil {
		t.Fatal(err)
	}
	release, err := mysql.HoldLockFlock(mustPins(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	err = p.SetRole("replica")
	var kept *mysql.RoleWrittenLockKeptError
	if !errors.As(err, &kept) {
		t.Fatalf("set-role replica with the flock held = %v; want RoleWrittenLockKeptError", err)
	}
	if want := fmt.Sprintf(p105, "replica", kept.Err, "replica"); err.Error() != want {
		t.Errorf("error\n got %q\nwant %q", err, want)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "replica" {
		t.Errorf("role = %q, want replica (written before the lock)", role)
	}
	if _, ok, _ := p.ReadLock(); !ok {
		t.Error("lock gone; want it kept when the flock cannot be had")
	}
}

// TestRequarantineClearsCandidateLock (I-1): a quarantined server holding
// a candidate's lock from when it was a master (set-role quarantined by
// an older agent) loses it at the panel's mysql.quarantine (Already); a
// lock-master lock stays.
func TestRequarantineClearsCandidateLock(t *testing.T) {
	r := newQuarantineRig(t)
	r.seenHosts("10.9.9.9")
	r.promoted()
	decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if err := r.d.Pins().WriteLock(staleCandidateLock()); err != nil {
		t.Fatal(err)
	}
	if res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams)); !res.Already {
		t.Fatalf("second quarantine = %+v, want already", res)
	}
	if _, ok, err := r.d.Pins().ReadLock(); ok || err != nil {
		t.Errorf("candidate lock after requarantine: %v, %v; want gone", ok, err)
	}
	cli := mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)}
	if err := r.d.Pins().WriteLock(cli); err != nil {
		t.Fatal(err)
	}
	decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if l, ok, err := r.d.Pins().ReadLock(); !ok || err != nil || l.Candidate != mysql.CLILockCandidate {
		t.Errorf("lock-master lock after requarantine = %+v, %v, %v; want kept", l, ok, err)
	}
}
