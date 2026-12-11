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
	// The marker reads as a lock marker, which is written over.
	oldRead := readOwnMarkerFn
	readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) {
		return promoteMarker{Kind: markerLock}, nil
	}
	t.Cleanup(func() { readOwnMarkerFn = oldRead })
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

// TestCLIMarkerStepsReadFirst (C8-M1): lock-master's and unlock-master's
// marker steps read the marker first: dbp-nobody and a server with no
// dbpanel_repl account cost no write and no lift; a lock marker, an absent
// one, one that cannot be read, and privilege rows left without an account
// (removed by markNobodyCLI) go to the write.
func TestCLIMarkerStepsReadFirst(t *testing.T) {
	cases := []struct {
		name  string
		read  func() (promoteMarker, error)
		write bool
	}{
		{"dbp-nobody", func() (promoteMarker, error) { return promoteMarker{Kind: markerNobody}, nil }, false},
		{"no account", func() (promoteMarker, error) { return promoteMarker{}, errNoReplAccount{} }, false},
		{"lock marker", func() (promoteMarker, error) { return promoteMarker{Kind: markerLock}, nil }, true},
		// An account with no dbp- grant is not dbp-nobody: the finishing
		// rule lets a live record that is not re-keyed pass beside it.
		{"absent", func() (promoteMarker, error) { return promoteMarker{Kind: markerAbsent}, nil }, true},
		{"orphan rows", func() (promoteMarker, error) { return promoteMarker{}, &errOrphanMarker{rows: 1} }, true},
		{"unreadable", func() (promoteMarker, error) { return promoteMarker{}, errors.New("tidak terbaca") }, true},
	}
	steps := map[string]func(p *Pins) error{
		"LockMasterMarker": func(p *Pins) error {
			_, _, readErr, err := LockMasterMarker(context.Background(), (*sql.DB)(nil), p, filepath.Join(t.TempDir(), "lift.lock"))
			return errors.Join(readErr, err)
		},
		"UnlockMasterMarker": func(p *Pins) error {
			return UnlockMasterMarker(context.Background(), (*sql.DB)(nil), p, filepath.Join(t.TempDir(), "lift.lock"))
		},
	}
	for name, run := range steps {
		for _, c := range cases {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				p := mustPins(t)
				reads, writes := 0, 0
				oldRead := readOwnMarkerFn
				readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) {
					reads++
					if !flockHeld(t, p) {
						t.Error("marker read outside the flock")
					}
					return c.read()
				}
				t.Cleanup(func() { readOwnMarkerFn = oldRead })
				old := markPromoteFn
				markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
					writes++
					return nil
				}
				t.Cleanup(func() { markPromoteFn = old })
				if err := run(p); err != nil || reads != 1 || (writes == 1) != c.write || writes > 1 {
					t.Errorf("err=%v reads=%d writes=%d; want no error, one read, write=%v", err, reads, writes, c.write)
				}
			})
		}
	}
}

// TestLockMasterAbsentMarkerRefusesFinishing (review I1): the old master's
// marker is absent and a candidate holds a live promote record for it that
// is not re-keyed. Before lock-master the finishing rule lets that record
// pass; after lock-master's marker step the marker is dbp-nobody, and the
// rule refuses: a promote sent again cannot finish beside the lock.
func TestLockMasterAbsentMarkerRefusesFinishing(t *testing.T) {
	const self = "0123456789abcdef0123456789abcdef"
	rec := Promoting{Nonce: "0123456789abcdef"}
	peer := func(m promoteMarker) PeerState {
		return PeerState{Reachable: true, MarkerUser: replUserName + "@%", MarkerA: m, MarkerC: m}
	}
	marker := promoteMarker{Kind: markerAbsent}
	if ok, _, err := finishingVerdict(peer(marker), self, rec); err != nil || !ok {
		t.Fatalf("before lock-master: ok=%v err=%v; the case needs a rule that passes", ok, err)
	}
	oldRead := readOwnMarkerFn
	readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) { return marker, nil }
	t.Cleanup(func() { readOwnMarkerFn = oldRead })
	old := markPromoteFn
	markPromoteFn = func(_ context.Context, _ *sql.DB, _ *liftGate, name string, _ func(string, string, ...any), _ bool) error {
		m, err := parseMarkerName(name)
		if err != nil {
			t.Fatalf("marker written %q: %v", name, err)
		}
		marker = m
		return nil
	}
	t.Cleanup(func() { markPromoteFn = old })
	p := mustPins(t)
	if _, stands, readErr, err := LockMasterMarker(context.Background(), (*sql.DB)(nil), p, filepath.Join(t.TempDir(), "lift.lock")); stands || readErr != nil || err != nil {
		t.Fatalf("LockMasterMarker: stands=%v readErr=%v err=%v", stands, readErr, err)
	}
	if marker.Kind != markerNobody {
		t.Errorf("marker after lock-master = %+v; want dbp-nobody", marker)
	}
	if ok, _, err := finishingVerdict(peer(marker), self, rec); err != nil || ok {
		t.Errorf("after lock-master: finishing rule ok=%v err=%v; want refused", ok, err)
	}
}

// lazyOpenHost is a Host whose Open returns a pool that never connects (the
// marker seams answer in its place).
type lazyOpenHost struct{ Host }

func (lazyOpenHost) Open(context.Context) (*sql.DB, error) {
	return sql.Open("mysql", "nobody@tcp(127.0.0.1:1)/")
}

// TestResetMarkerBeforeRoleChangeReadsFirst: root's set-role away from
// quarantined reads the marker first; dbp-nobody and a server with no
// dbpanel_repl account cost no write; a lock marker, an absent one (review
// W5 I-1) and one that cannot be read are written over with dbp-nobody under
// the flock.
func TestResetMarkerBeforeRoleChangeReadsFirst(t *testing.T) {
	for _, c := range []struct {
		name  string
		read  func() (promoteMarker, error)
		write bool
	}{
		{"dbp-nobody", func() (promoteMarker, error) { return promoteMarker{Kind: markerNobody}, nil }, false},
		{"no account", func() (promoteMarker, error) { return promoteMarker{}, errNoReplAccount{} }, false},
		{"lock marker", func() (promoteMarker, error) { return promoteMarker{Kind: markerLock}, nil }, true},
		{"absent", func() (promoteMarker, error) { return promoteMarker{Kind: markerAbsent}, nil }, true},
		{"unreadable", func() (promoteMarker, error) { return promoteMarker{}, errors.New("tidak terbaca") }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := mustPins(t)
			reads, writes := 0, 0
			oldRead := readOwnMarkerFn
			readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) {
				reads++
				return c.read()
			}
			t.Cleanup(func() { readOwnMarkerFn = oldRead })
			old := markPromoteFn
			markPromoteFn = func(_ context.Context, _ *sql.DB, _ *liftGate, name string, _ func(string, string, ...any), _ bool) error {
				writes++
				if name != nobodyMarkerName {
					t.Errorf("marker written %q; want dbp-nobody", name)
				}
				if !flockHeld(t, p) {
					t.Error("marker written outside the flock")
				}
				return nil
			}
			t.Cleanup(func() { markPromoteFn = old })
			err := ResetMarkerBeforeRoleChange(context.Background(), lazyOpenHost{}, p, filepath.Join(t.TempDir(), "lift.lock"))
			if err != nil || reads != 1 || (writes == 1) != c.write || writes > 1 {
				t.Errorf("err=%v reads=%d writes=%d; want no error, one read, write=%v", err, reads, writes, c.write)
			}
		})
	}
}

// TestSetRoleAbsentMarkerRefusesFinishing (review W5 I-1): the quarantined
// old master's marker is absent and a candidate holds a live promote record
// for it that is not re-keyed. Before root's set-role away from quarantined
// the finishing rule lets that record pass; after its marker step the marker
// is dbp-nobody and the rule refuses: a promote sent again cannot finish
// beside the old master that root has just made master again.
func TestSetRoleAbsentMarkerRefusesFinishing(t *testing.T) {
	const self = "0123456789abcdef0123456789abcdef"
	rec := Promoting{Nonce: "0123456789abcdef"}
	peer := func(m promoteMarker) PeerState {
		return PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, MarkerUser: replUserName + "@%", MarkerA: m, MarkerC: m}
	}
	marker := promoteMarker{Kind: markerAbsent}
	if ok, _, err := finishingVerdict(peer(marker), self, rec); err != nil || !ok {
		t.Fatalf("before set-role: ok=%v err=%v; the case needs a rule that passes", ok, err)
	}
	oldRead := readOwnMarkerFn
	readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) { return marker, nil }
	t.Cleanup(func() { readOwnMarkerFn = oldRead })
	old := markPromoteFn
	markPromoteFn = func(_ context.Context, _ *sql.DB, _ *liftGate, name string, _ func(string, string, ...any), _ bool) error {
		m, err := parseMarkerName(name)
		if err != nil {
			t.Fatalf("marker written %q: %v", name, err)
		}
		marker = m
		return nil
	}
	t.Cleanup(func() { markPromoteFn = old })
	p := mustPins(t)
	if err := ResetMarkerBeforeRoleChange(context.Background(), lazyOpenHost{}, p, filepath.Join(t.TempDir(), "lift.lock")); err != nil {
		t.Fatalf("ResetMarkerBeforeRoleChange: %v", err)
	}
	if marker.Kind != markerNobody {
		t.Errorf("marker after set-role = %+v; want dbp-nobody", marker)
	}
	if ok, _, err := finishingVerdict(peer(marker), self, rec); err != nil || ok {
		t.Errorf("after set-role: finishing rule ok=%v err=%v; want refused", ok, err)
	}
}

// TestLoadMarkerRetryOnMasterWritesOverAbsent (review W5 I-1, W6 rr1-1): the
// agent's guard repeats the marker step (checkLoadMarker) for the record that
// stands. A set-role record (root's set-role away from quarantined could not
// replace the marker) gets what set-role itself does: dbp-nobody over an
// absent marker, whatever the role. A load's record keeps the after-load
// rule (task C7b): an absent marker is left alone, except on a master with no
// lock file. The record is removed either way.
func TestLoadMarkerRetryOnMasterWritesOverAbsent(t *testing.T) {
	for _, c := range []struct {
		role  string
		set   bool // a set-role record, else a load's
		write bool
	}{
		{"master", false, true}, {"master", true, true},
		{"replica", false, false}, {"replica", true, true},
		{"unassigned", false, false}, {"unassigned", true, true},
	} {
		kind := "load record"
		if c.set {
			kind = "set-role record"
		}
		t.Run(c.role+"/"+kind, func(t *testing.T) {
			p := mustPins(t)
			if err := p.SetRole(c.role); err != nil {
				t.Fatal(err)
			}
			setRecord := p.SetLoadMarkerPending
			if c.set {
				setRecord = p.SetRoleMarkerPending
			}
			gen, err := setRecord()
			if err != nil {
				t.Fatal(err)
			}
			if IsRoleMarkerRecord(gen) != c.set {
				t.Fatalf("record %q: set-role record %v, want %v", gen, !c.set, c.set)
			}
			oldRead := readOwnMarkerFn
			readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) { return promoteMarker{Kind: markerAbsent}, nil }
			t.Cleanup(func() { readOwnMarkerFn = oldRead })
			writes := 0
			old := markPromoteFn
			markPromoteFn = func(_ context.Context, _ *sql.DB, _ *liftGate, name string, _ func(string, string, ...any), _ bool) error {
				writes++
				if name != nobodyMarkerName {
					t.Errorf("marker written %q; want dbp-nobody", name)
				}
				return nil
			}
			t.Cleanup(func() { markPromoteFn = old })
			d := &Driver{pins: p, LiftLock: filepath.Join(t.TempDir(), "lift.lock")}
			db, _ := lazyOpenHost{}.Open(context.Background())
			defer db.Close()
			if err := d.checkLoadMarker(context.Background(), db, gen); err != nil {
				t.Fatalf("checkLoadMarker: %v", err)
			}
			if (writes == 1) != c.write || writes > 1 {
				t.Errorf("writes=%d; want write=%v", writes, c.write)
			}
			if _, pending, _ := p.LoadMarkerPending(); pending {
				t.Error("record left after the step")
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

// TestLoadRecordKeepsRoleKindOverRoleRecord (W6 m-1): a load that begins
// while a set-role record stands (root's set-role could not replace the
// marker) must not turn it into a load record: the set-role retry (dbp-nobody
// over an absent marker, whatever the role) is the stronger one. A load that
// begins with no record, or over a load record, writes a plain load record,
// which keeps the after-load rule (C7b).
func TestLoadRecordKeepsRoleKindOverRoleRecord(t *testing.T) {
	for _, c := range []struct {
		name     string
		before   func(*Pins) (string, error)
		wantRole bool
	}{
		{"no record", func(*Pins) (string, error) { return "", nil }, false},
		{"load record", func(p *Pins) (string, error) { return p.SetLoadMarkerPending() }, false},
		{"set-role record", func(p *Pins) (string, error) { return p.SetRoleMarkerPending() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := mustPins(t)
			if err := p.SetRole("replica"); err != nil {
				t.Fatal(err)
			}
			old, err := c.before(p)
			if err != nil {
				t.Fatal(err)
			}
			d := &Driver{pins: p, LiftLock: filepath.Join(t.TempDir(), "lift.lock")}
			gen, err := d.beginLoad()
			if err != nil {
				t.Fatal(err)
			}
			defer d.endLoad()
			if gen == old {
				t.Fatalf("the load did not write a new generation (%q)", gen)
			}
			if IsRoleMarkerRecord(gen) != c.wantRole {
				t.Fatalf("load generation %q: set-role kind %v, want %v", gen, !c.wantRole, c.wantRole)
			}
			if got, pending, rerr := p.LoadMarkerPending(); !pending || rerr != nil || got != gen {
				t.Fatalf("record %q pending %v err %v; want %q", got, pending, rerr, gen)
			}
			// The rule that follows from the kind: an absent marker on a
			// replica is written over only under a set-role record.
			oldRead := readOwnMarkerFn
			readOwnMarkerFn = func(context.Context, *sql.DB) (promoteMarker, error) { return promoteMarker{Kind: markerAbsent}, nil }
			t.Cleanup(func() { readOwnMarkerFn = oldRead })
			writes := 0
			oldMark := markPromoteFn
			markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
				writes++
				return nil
			}
			t.Cleanup(func() { markPromoteFn = oldMark })
			db, _ := lazyOpenHost{}.Open(context.Background())
			defer db.Close()
			if err := d.checkLoadMarker(context.Background(), db, gen); err != nil {
				t.Fatal(err)
			}
			if (writes == 1) != c.wantRole || writes > 1 {
				t.Errorf("writes=%d over an absent marker; want a write only with a set-role record (%v)", writes, c.wantRole)
			}
		})
	}
}
