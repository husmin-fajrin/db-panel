package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/husmin-fajrin/db-panel/internal/agent/trustfile"
	"gopkg.in/yaml.v3"
)

// stagingDirName is the directory inside the config directory where a
// pairing builds its files before any of them replaces a live one.
const stagingDirName = ".pair-staging"

// stagingDoneName is written last into the staging directory, after every
// file there is on disk. A staging directory without it is a half-written
// one and is discarded.
const stagingDoneName = "DONE"

// pairingFiles are the only names staging may hold and move into place
// (besides FileName, which is always moved last). Everything else in the
// config directory, the pins and the durable safety files included, is not
// the staging's to touch.
var pairingFiles = map[string]bool{"agent.key": true, "agent.crt": true, "ca.crt": true}

// stageHook is a test seam: it is called before each step of WriteStaged and
// an error it returns stops the write there, as a crash would.
var stageHook func(point string) error

func hook(point string) error {
	if stageHook != nil {
		return stageHook(point)
	}
	return nil
}

// WriteStaged writes files (name to content, the pairing files other than
// agent.yaml) and cfg as agent.yaml so that dir ends with all of them new or
// all of them old. Each file is written and fsynced into dir/.pair-staging,
// then DONE is written; only then is each file renamed into place, agent.yaml
// last, and dir fsynced. A crash before DONE leaves the old files and a
// staging directory that SettleStaged discards; a crash after DONE leaves
// one that SettleStaged finishes.
func WriteStaged(dir string, files map[string][]byte, cfg Config) error {
	names := make([]string, 0, len(files))
	for n := range files {
		if !pairingFiles[n] {
			return fmt.Errorf("tulis %s: bukan berkas pemasangan", n)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	yb, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encode %s: %w", FileName, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("buat direktori %s: %w", dir, err)
	}
	// An earlier staging is finished or discarded first, never overwritten:
	// a committed one (DONE) must not be lost half-moved.
	if _, err := SettleStaged(dir); err != nil {
		return err
	}
	sd := filepath.Join(dir, stagingDirName)
	if err := os.Mkdir(sd, 0o700); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	all := append(names, FileName)
	content := func(n string) []byte {
		if n == FileName {
			return yb
		}
		return files[n]
	}
	for _, n := range all {
		if err := stageFile(sd, n, content(n)); err != nil {
			return fmt.Errorf("tulis %s: %w", n, err)
		}
	}
	if err := syncDir(sd); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	if err := hook("done"); err != nil {
		return err
	}
	if err := writeSynced(filepath.Join(sd, stagingDoneName), nil); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	if err := syncDir(sd); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	return moveStaged(dir, sd, all, false)
}

func stageFile(sd, name string, data []byte) error {
	if err := hook("write:" + name); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(sd, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := hook("sync:" + name); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// moveStaged renames each of names (agent.yaml last in the list) from sd into
// dir, fsyncs dir and removes sd. resumed is a move an earlier, interrupted run
// began: only then a name already gone from sd was moved by it; in a first
// move a missing file is an error.
func moveStaged(dir, sd string, names []string, resumed bool) error {
	for _, n := range names {
		if err := hook("rename:" + n); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(sd, n), filepath.Join(dir, n)); err != nil {
			if resumed && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("tulis %s: %w", n, err)
		}
	}
	if err := hook("syncdir"); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	if err := removeStaging(sd); err != nil {
		return fmt.Errorf("tulis %s: %w", FileName, err)
	}
	return syncDir(dir)
}

// SettleStaged finishes or discards a staging directory a pairing left in
// dir; the agent calls it at start, before loading the configuration. A
// staging directory with DONE whose every entry is a pairing file passing
// trustfile.Check is finished (settled is true); any other is removed whole
// and the files in dir are kept as they are. It removes only the staging
// directory; nothing else in dir is read, moved or deleted. An error means
// the staging directory could not be read or removed, and the caller must not
// go on with a possibly mixed set.
func SettleStaged(dir string) (settled bool, err error) {
	sd := filepath.Join(dir, stagingDirName)
	fi, err := os.Lstat(sd)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("baca %s: %w", sd, err)
	}
	if err := trustfile.CheckDir(sd, fi); err != nil {
		return false, discard(sd)
	}
	entries, err := os.ReadDir(sd)
	if err != nil {
		return false, fmt.Errorf("baca %s: %w", sd, err)
	}
	var names []string
	done, hasYAML := false, false
	for _, e := range entries {
		n := e.Name()
		efi, err := os.Lstat(filepath.Join(sd, n))
		if err != nil {
			return false, discard(sd)
		}
		if err := trustfile.Check(filepath.Join(sd, n), efi); err != nil {
			return false, discard(sd)
		}
		switch {
		case n == stagingDoneName:
			done = true
		case n == FileName:
			hasYAML = true
			names = append(names, n)
		case pairingFiles[n]:
			names = append(names, n)
		default:
			return false, discard(sd)
		}
	}
	// agent.yaml moves last: without it in staging nothing else may be left.
	if !done || (!hasYAML && len(names) > 0) {
		return false, discard(sd)
	}
	sort.Strings(names)
	if hasYAML { // sorted, then agent.yaml moved to the end
		i := sort.SearchStrings(names, FileName)
		names = append(append(names[:i:i], names[i+1:]...), FileName)
	}
	if err := moveStaged(dir, sd, names, true); err != nil {
		return false, err
	}
	return true, nil
}

// discard removes the staging directory. DONE goes first and the directory
// is fsynced, so a crash part-way can never leave DONE with a subset of the
// files for the next settle to finish.
func discard(sd string) error {
	if err := hook("discard:done"); err != nil {
		return err
	}
	if fi, err := os.Lstat(sd); err == nil && fi.IsDir() {
		if err := os.Remove(filepath.Join(sd, stagingDoneName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("hapus %s: %w", sd, err)
		}
		if err := syncDir(sd); err != nil {
			return fmt.Errorf("hapus %s: %w", sd, err)
		}
	}
	if err := hook("discard:rest"); err != nil {
		return err
	}
	if err := removeStaging(sd); err != nil {
		return err
	}
	return syncDir(filepath.Dir(sd))
}

// removeStaging removes the staging directory (or whatever sits at its
// path), never following a symlink.
func removeStaging(sd string) error {
	if err := os.RemoveAll(sd); err != nil {
		return fmt.Errorf("hapus %s: %w", sd, err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
