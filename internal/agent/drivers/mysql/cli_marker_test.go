package mysql

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// flockHeld reports whether another descriptor of the pins directory's lock
// file flock is held right now.
func flockHeld(t *testing.T, p *Pins) bool {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(p.dir, LockFlockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return false
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal(err)
	}
	return true
}

// TestCLIMarkerStepsUnderFlock: the marker steps of lock-master and
// unlock-master write dbp-nobody inside one hold of the lock file's flock,
// only after reading that no lock stands there; a lock that stands, or a lock
// file that cannot be read, is never written over.
func TestCLIMarkerStepsUnderFlock(t *testing.T) {
	type step struct {
		name string
		run  func(p *Pins) (stands bool, readErr, err error)
	}
	steps := []step{
		{"LockMasterMarker", func(p *Pins) (bool, error, error) {
			_, stands, readErr, err := LockMasterMarker(context.Background(), (*sql.DB)(nil), p, filepath.Join(t.TempDir(), "lift.lock"))
			return stands, readErr, err
		}},
		{"UnlockMasterMarker", func(p *Pins) (bool, error, error) {
			err := UnlockMasterMarker(context.Background(), (*sql.DB)(nil), p, filepath.Join(t.TempDir(), "lift.lock"))
			return false, nil, err
		}},
	}
	for _, s := range steps {
		t.Run(s.name+"/no lock: nobody, inside the flock", func(t *testing.T) {
			p := mustPins(t)
			var names []string
			var held []bool
			old := markPromoteFn
			markPromoteFn = func(_ context.Context, _ *sql.DB, _ *liftGate, name string, _ func(string, string, ...any), noLift bool) error {
				names, held = append(names, name), append(held, flockHeld(t, p))
				if noLift {
					t.Error("the CLI step must be allowed to lift")
				}
				return nil
			}
			t.Cleanup(func() { markPromoteFn = old })
			stands, readErr, err := s.run(p)
			if stands || readErr != nil || err != nil || len(names) != 1 || names[0] != nobodyMarkerName || !held[0] {
				t.Errorf("stands=%v readErr=%v err=%v names=%q flock held during the write=%v; want one dbp-nobody write inside the flock", stands, readErr, err, names, held)
			}
			if flockHeld(t, p) {
				t.Error("flock still held after the step")
			}
		})
		t.Run(s.name+"/write error is returned, not hidden", func(t *testing.T) {
			p := mustPins(t)
			boom := errors.New("boom")
			old := markPromoteFn
			markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
				return boom
			}
			t.Cleanup(func() { markPromoteFn = old })
			if _, readErr, err := s.run(p); readErr != nil || !errors.Is(err, boom) {
				t.Errorf("readErr=%v err=%v; want the write's error", readErr, err)
			}
		})
		t.Run(s.name+"/lock that stands: no write", func(t *testing.T) {
			p := mustPins(t)
			if err := p.WriteLock(PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			old := markPromoteFn
			markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
				calls++
				return nil
			}
			t.Cleanup(func() { markPromoteFn = old })
			stands, readErr, err := s.run(p)
			if calls != 0 || readErr != nil || err != nil || (s.name == "LockMasterMarker" && !stands) {
				t.Errorf("stands=%v readErr=%v err=%v writes=%d; want no write", stands, readErr, err, calls)
			}
		})
		t.Run(s.name+"/lock file unreadable: no write", func(t *testing.T) {
			p := mustPins(t)
			if err := os.WriteFile(filepath.Join(p.dir, LockFile), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			old := markPromoteFn
			markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
				calls++
				return nil
			}
			t.Cleanup(func() { markPromoteFn = old })
			stands, readErr, err := s.run(p)
			if calls != 0 || stands {
				t.Errorf("writes=%d stands=%v; want no write for a lock file that cannot be read", calls, stands)
			}
			if s.name == "LockMasterMarker" && readErr == nil || s.name == "UnlockMasterMarker" && (err == nil || !strings.Contains(err.Error(), "tidak terbaca")) {
				t.Errorf("readErr=%v err=%v; want the unreadable lock file said, not taken for no lock", readErr, err)
			}
		})
	}
}

func mustPins(t *testing.T) *Pins {
	t.Helper()
	p, err := LoadPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestLockMasterWriteLockMarksInTheHoldOfTheLock: root's lock file is
// written in the same hold of the flock that writes dbp-nobody (the marker
// is read there); a lock that stands is kept and its marker is not touched;
// a marker error is returned and the lock file is written all the same.
func TestLockMasterWriteLockMarksInTheHoldOfTheLock(t *testing.T) {
	l := PromoteLock{Candidate: CLILockCandidate, Deadline: time.Now().Add(time.Hour)}
	lift := filepath.Join(t.TempDir(), "lift.lock")
	t.Run("marker error: lock still written, flock held during the write", func(t *testing.T) {
		p := mustPins(t)
		boom := errors.New("boom")
		held := false
		old := markPromoteFn
		markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
			held = flockHeld(t, p)
			return boom
		}
		t.Cleanup(func() { markPromoteFn = old })
		// A marker that cannot be read is written over, as a lock marker is.
		oldRead := readOwnMarkerFn
		readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) {
			return promoteMarker{}, errors.New("tidak terbaca")
		}
		t.Cleanup(func() { readOwnMarkerFn = oldRead })
		cur, written, markErr, err := LockMasterWriteLock(context.Background(), (*sql.DB)(nil), p, lift, l)
		if !written || err != nil || !errors.Is(markErr, boom) || !held || cur.Candidate != CLILockCandidate {
			t.Errorf("written=%v err=%v markErr=%v held=%v", written, err, markErr, held)
		}
		if got, ok, rerr := p.ReadLock(); rerr != nil || !ok || got.Candidate != CLILockCandidate {
			t.Errorf("lock file = %+v, %v, %v", got, ok, rerr)
		}
	})
	t.Run("lock that stands: kept, marker not touched", func(t *testing.T) {
		p := mustPins(t)
		if err := p.WriteLock(PromoteLock{Candidate: "10.0.0.2:3306", Addr: "10.0.0.2", Deadline: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		old := markPromoteFn
		markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
			calls++
			return nil
		}
		t.Cleanup(func() { markPromoteFn = old })
		cur, written, markErr, err := LockMasterWriteLock(context.Background(), (*sql.DB)(nil), p, lift, l)
		if written || calls != 0 || markErr != nil || err != nil || cur.Candidate != "10.0.0.2:3306" {
			t.Errorf("cur=%+v written=%v markErr=%v err=%v writes=%d", cur, written, markErr, err, calls)
		}
	})
}
