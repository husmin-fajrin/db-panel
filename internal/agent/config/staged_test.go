package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/trustfile"
)

var errCrash = errors.New("simulated crash")

func oldSet(t *testing.T, dir string) {
	t.Helper()
	for name, data := range map[string]string{"agent.key": "old-key", "agent.crt": "old-crt", "ca.crt": "old-ca"} {
		if err := WriteFile(dir, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Save(dir, Config{PanelAddr: "old:1", ServerID: 1}); err != nil {
		t.Fatal(err)
	}
}

func newFiles() map[string][]byte {
	return map[string][]byte{"agent.key": []byte("new-key"), "agent.crt": []byte("new-crt"), "ca.crt": []byte("new-ca")}
}

var newCfg = Config{PanelAddr: "new:2", ServerID: 2}

// setOf reads the four pairing files of dir.
func setOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, n := range []string{"agent.key", "agent.crt", "ca.crt", FileName} {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		got[n] = string(b)
	}
	return got
}

// generation says which generation the set belongs to: "old", "new", or
// "mixed".
func generation(t *testing.T, dir string) string {
	t.Helper()
	s := setOf(t, dir)
	switch {
	case s["agent.key"] == "old-key" && s["agent.crt"] == "old-crt" && s["ca.crt"] == "old-ca" && strings.Contains(s[FileName], "old:1"):
		return "old"
	case s["agent.key"] == "new-key" && s["agent.crt"] == "new-crt" && s["ca.crt"] == "new-ca" && strings.Contains(s[FileName], "new:2"):
		return "new"
	}
	return "mixed"
}

func TestWriteStagedCrashAtEveryPoint(t *testing.T) {
	// First a run that never fails records every crash point.
	var points []string
	stageHook = func(p string) error { points = append(points, p); return nil }
	defer func() { stageHook = nil }()
	dir := t.TempDir()
	oldSet(t, dir)
	if err := WriteStaged(dir, newFiles(), newCfg); err != nil {
		t.Fatal(err)
	}
	if g := generation(t, dir); g != "new" {
		t.Fatalf("clean run left %s", g)
	}
	if _, err := os.Lstat(filepath.Join(dir, stagingDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging left after a clean run: %v", err)
	}
	want := []string{"write:agent.crt", "sync:agent.crt", "write:agent.key", "sync:agent.key", "write:ca.crt", "sync:ca.crt", "write:agent.yaml", "sync:agent.yaml", "done", "rename:agent.crt", "rename:agent.key", "rename:ca.crt", "rename:agent.yaml", "syncdir"}
	for _, w := range want {
		found := false
		for _, p := range points {
			found = found || p == w
		}
		if !found {
			t.Errorf("crash point %q never reached; got %v", w, points)
		}
	}
	if points[len(points)-1] != "syncdir" {
		t.Errorf("last point %q, want syncdir", points[len(points)-1])
	}

	// agent.yaml is renamed last.
	for i, p := range points {
		if strings.HasPrefix(p, "rename:") && p != "rename:agent.yaml" && i > indexOf(points, "rename:agent.yaml") {
			t.Errorf("%s after agent.yaml", p)
		}
	}

	for k, p := range points {
		t.Run(fmt.Sprintf("%02d-%s", k, p), func(t *testing.T) {
			dir := t.TempDir()
			oldSet(t, dir)
			n := 0
			stageHook = func(string) error {
				if n == k {
					n++
					return errCrash
				}
				n++
				return nil
			}
			err := WriteStaged(dir, newFiles(), newCfg)
			stageHook = nil
			if !errors.Is(err, errCrash) {
				t.Fatalf("WriteStaged = %v, want the crash", err)
			}
			if _, err := SettleStaged(dir); err != nil {
				t.Fatalf("SettleStaged: %v", err)
			}
			g := generation(t, dir)
			if g == "mixed" {
				t.Fatalf("mixed set after crash at %s: %v", p, setOf(t, dir))
			}
			// Before DONE the old set survives; from the DONE write on,
			// the new set is finished.
			wantGen := "old"
			if k > indexOf(points, "done") {
				wantGen = "new"
			}
			if g != wantGen {
				t.Errorf("crash at %s: settled to %s, want %s", p, g, wantGen)
			}
			if _, err := os.Lstat(filepath.Join(dir, stagingDirName)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("staging still there after settle: %v", err)
			}
		})
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

// stage builds a complete, trusted staging directory by hand.
func stage(t *testing.T, dir string) string {
	t.Helper()
	sd := filepath.Join(dir, stagingDirName)
	if err := os.Mkdir(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	for n, d := range map[string]string{"agent.key": "new-key", "agent.crt": "new-crt", "ca.crt": "new-ca", FileName: "panel_addr: new:2\nserver_id: 2\n", stagingDoneName: ""} {
		if err := os.WriteFile(filepath.Join(sd, n), []byte(d), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return sd
}

func TestSettleStagedFinishesTrustedStaging(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	stage(t, dir)
	settled, err := SettleStaged(dir)
	if err != nil || !settled {
		t.Fatalf("SettleStaged = %v, %v", settled, err)
	}
	if g := generation(t, dir); g != "new" {
		t.Fatalf("generation %s", g)
	}
}

func TestSettleStagedNothingToDo(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	settled, err := SettleStaged(dir)
	if err != nil || settled {
		t.Fatalf("SettleStaged = %v, %v", settled, err)
	}
	if g := generation(t, dir); g != "old" {
		t.Fatal(g)
	}
	// A directory that does not exist yet is not an error either.
	if settled, err := SettleStaged(filepath.Join(dir, "nope")); err != nil || settled {
		t.Fatalf("missing dir: %v, %v", settled, err)
	}
}

func TestSettleStagedUntrustedDiscarded(t *testing.T) {
	cases := map[string]func(t *testing.T, sd string){
		"symlink": func(t *testing.T, sd string) {
			target := filepath.Join(filepath.Dir(sd), "elsewhere")
			if err := os.WriteFile(target, []byte("evil"), 0o600); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(sd, "ca.crt")
			os.Remove(p)
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		},
		"mode 0666": func(t *testing.T, sd string) {
			if err := os.Chmod(filepath.Join(sd, "agent.key"), 0o666); err != nil {
				t.Fatal(err)
			}
		},
		"non-root owner": func(t *testing.T, sd string) {
			old := trustfile.OwnerUID
			trustfile.OwnerUID = func(fi os.FileInfo) (int, bool) {
				if fi.Name() == "agent.crt" {
					return os.Geteuid() + 4242, true
				}
				return old(fi)
			}
			t.Cleanup(func() { trustfile.OwnerUID = old })
		},
		"staging dir group writable": func(t *testing.T, sd string) {
			if err := os.Chmod(sd, 0o770); err != nil {
				t.Fatal(err)
			}
		},
		"staging dir other writable": func(t *testing.T, sd string) {
			if err := os.Chmod(sd, 0o707); err != nil {
				t.Fatal(err)
			}
		},
		"staging dir foreign owner": func(t *testing.T, sd string) {
			old := trustfile.OwnerUID
			trustfile.OwnerUID = func(fi os.FileInfo) (int, bool) {
				if fi.Name() == stagingDirName {
					return os.Geteuid() + 4242, true
				}
				return old(fi)
			}
			t.Cleanup(func() { trustfile.OwnerUID = old })
		},
		"unknown entry": func(t *testing.T, sd string) {
			if err := os.WriteFile(filepath.Join(sd, "leftover-candidate"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"subdirectory": func(t *testing.T, sd string) {
			if err := os.Mkdir(filepath.Join(sd, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"DONE is a symlink": func(t *testing.T, sd string) {
			p := filepath.Join(sd, stagingDoneName)
			os.Remove(p)
			if err := os.Symlink("agent.key", p); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			oldSet(t, dir)
			sd := stage(t, dir)
			mutate(t, sd)
			settled, err := SettleStaged(dir)
			if err != nil || settled {
				t.Fatalf("SettleStaged = %v, %v; want discarded", settled, err)
			}
			if g := generation(t, dir); g != "old" {
				t.Fatalf("old files not kept: %s", g)
			}
			if _, err := os.Lstat(sd); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging kept: %v", err)
			}
		})
	}
}

func TestSettleStagedStagingIsSymlinkDiscarded(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, stagingDirName)); err != nil {
		t.Fatal(err)
	}
	if settled, err := SettleStaged(dir); err != nil || settled {
		t.Fatalf("%v %v", settled, err)
	}
	if _, err := os.Stat(filepath.Join(real, "keep")); err != nil {
		t.Fatalf("the symlink's target was touched: %v", err)
	}
	if g := generation(t, dir); g != "old" {
		t.Fatal(g)
	}
}

func TestSettleStagedWithoutDoneDiscarded(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	sd := stage(t, dir)
	if err := os.Remove(filepath.Join(sd, stagingDoneName)); err != nil {
		t.Fatal(err)
	}
	settled, err := SettleStaged(dir)
	if err != nil || settled {
		t.Fatalf("SettleStaged = %v, %v", settled, err)
	}
	if g := generation(t, dir); g != "old" {
		t.Fatalf("old files not kept: %s", g)
	}
	if _, err := os.Lstat(sd); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging kept: %v", err)
	}
}

// TestStagingNeverTouchesSafetyFiles: the pin directory is the config
// directory, and holds durable safety files next to the pairing files.
// Neither a settle nor a discarded staging moves, rewrites or removes them.
func TestStagingNeverTouchesSafetyFiles(t *testing.T) {
	safety := map[string]string{
		"leftover-candidate":   "candidate",
		"promote-marker-armed": "armed",
		"promote.lock":         "lock",
		"role":                 "replica",
	}
	setup := func(t *testing.T) string {
		dir := t.TempDir()
		oldSet(t, dir)
		for n, d := range safety {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(d), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	check := func(t *testing.T, dir string) {
		t.Helper()
		for n, d := range safety {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil || string(b) != d {
				t.Errorf("%s: %q, %v", n, b, err)
			}
		}
	}
	t.Run("settle", func(t *testing.T) {
		dir := setup(t)
		stage(t, dir)
		if settled, err := SettleStaged(dir); err != nil || !settled {
			t.Fatalf("%v %v", settled, err)
		}
		check(t, dir)
	})
	t.Run("discarded", func(t *testing.T) {
		dir := setup(t)
		sd := stage(t, dir)
		os.Remove(filepath.Join(sd, stagingDoneName))
		if settled, err := SettleStaged(dir); err != nil || settled {
			t.Fatalf("%v %v", settled, err)
		}
		check(t, dir)
	})
	t.Run("staging holds a safety file name", func(t *testing.T) {
		dir := setup(t)
		sd := stage(t, dir)
		if err := os.WriteFile(filepath.Join(sd, "promote-marker-armed"), []byte("evil"), 0o600); err != nil {
			t.Fatal(err)
		}
		if settled, err := SettleStaged(dir); err != nil || settled {
			t.Fatalf("%v %v", settled, err)
		}
		check(t, dir)
	})
	t.Run("write", func(t *testing.T) {
		dir := setup(t)
		if err := WriteStaged(dir, newFiles(), newCfg); err != nil {
			t.Fatal(err)
		}
		check(t, dir)
	})
}

func TestWriteStagedFileModes(t *testing.T) {
	dir := t.TempDir()
	if err := WriteStaged(dir, newFiles(), newCfg); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"agent.key", "agent.crt", "ca.crt", FileName} {
		fi, err := os.Stat(filepath.Join(dir, n))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", n, fi, err)
		}
	}
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}
}

func TestWriteStagedRejectsBadNames(t *testing.T) {
	for _, n := range []string{"../x", "a/b", "", "agent.yaml", "other.txt", stagingDoneName} {
		err := WriteStaged(t.TempDir(), map[string][]byte{n: []byte("x")}, newCfg)
		if err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
}

// TestWriteStagedSettlesCommittedStagingFirst: pairing A crashes inside its
// renames (after DONE); pairing B then fails before its own DONE. The set
// ends whole, as A's, never mixed.
func TestWriteStagedSettlesCommittedStagingFirst(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	stageHook = func(p string) error {
		if p == "rename:ca.crt" {
			return errCrash
		}
		return nil
	}
	defer func() { stageHook = nil }()
	if err := WriteStaged(dir, newFiles(), newCfg); !errors.Is(err, errCrash) {
		t.Fatalf("A: %v", err)
	}
	stageHook = func(p string) error {
		if p == "write:agent.crt" {
			return errCrash
		}
		return nil
	}
	other := map[string][]byte{"agent.key": []byte("b-key"), "agent.crt": []byte("b-crt"), "ca.crt": []byte("b-ca")}
	if err := WriteStaged(dir, other, Config{PanelAddr: "b:3", ServerID: 3}); !errors.Is(err, errCrash) {
		t.Fatalf("B: %v", err)
	}
	stageHook = nil
	if _, err := SettleStaged(dir); err != nil {
		t.Fatal(err)
	}
	if g := generation(t, dir); g != "new" {
		t.Fatalf("generation %s: %v", g, setOf(t, dir))
	}
}

// TestWriteStagedSettleErrorWritesNothing: when the earlier staging cannot be
// settled, WriteStaged fails with that error and writes nothing.
func TestWriteStagedSettleErrorWritesNothing(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	sd := stage(t, dir)
	os.WriteFile(filepath.Join(sd, "junk"), []byte("x"), 0o600) // forces a discard
	stageHook = func(p string) error {
		if strings.HasPrefix(p, "discard:") {
			return errCrash
		}
		return nil
	}
	defer func() { stageHook = nil }()
	if err := WriteStaged(dir, newFiles(), newCfg); !errors.Is(err, errCrash) {
		t.Fatalf("WriteStaged = %v", err)
	}
	if g := generation(t, dir); g != "old" {
		t.Fatal(g)
	}
}

// TestSettleStagedDiscardCrashNeverLeavesDoneWithSubset: a crash at any point
// inside a discard leaves either the whole staging or no DONE.
func TestSettleStagedDiscardCrashNeverLeavesDoneWithSubset(t *testing.T) {
	for _, point := range []string{"discard:done", "discard:rest"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			oldSet(t, dir)
			sd := stage(t, dir)
			if err := os.Chmod(filepath.Join(sd, "ca.crt"), 0o666); err != nil {
				t.Fatal(err)
			}
			doneAtRest := ""
			stageHook = func(p string) error {
				if p == "discard:rest" {
					// DONE must be gone before anything else is removed.
					if _, err := os.Lstat(filepath.Join(sd, stagingDoneName)); err == nil {
						doneAtRest = "DONE still present"
					} else if es, _ := os.ReadDir(sd); len(es) != 4 {
						doneAtRest = fmt.Sprintf("%d entries left, want the 4 files", len(es))
					}
				}
				if p == point {
					return errCrash
				}
				return nil
			}
			_, err := SettleStaged(dir)
			stageHook = nil
			if point == "discard:rest" && doneAtRest != "" {
				t.Errorf("at discard:rest: %s", doneAtRest)
			}
			if !errors.Is(err, errCrash) {
				t.Fatalf("SettleStaged = %v", err)
			}
			es, _ := os.ReadDir(sd)
			hasDone := false
			for _, e := range es {
				hasDone = hasDone || e.Name() == stagingDoneName
			}
			if hasDone && len(es) != 5 {
				t.Fatalf("DONE with a subset of %d entries", len(es))
			}
			if g := generation(t, dir); g != "old" {
				t.Fatal(g)
			}
			if settled, err := SettleStaged(dir); err != nil || settled {
				t.Fatalf("second settle %v %v", settled, err)
			}
			if g := generation(t, dir); g != "old" {
				t.Fatal(g)
			}
		})
	}
}
