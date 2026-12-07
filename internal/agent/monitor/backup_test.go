package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// scanNow is the fake clock of the folder scans.
var scanNow = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

// mkfile writes size bytes at path (creating its parents) and sets its
// modification time.
func mkfile(t *testing.T, path string, size int, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// scanWithin scans dir at scanNow and fails the test when the scan does
// not return within a minute of real time.
func scanWithin(t *testing.T, dir string) backupResult {
	t.Helper()
	done := make(chan backupResult, 1)
	go func() { done <- scanBackup(dir, func() time.Time { return scanNow }) }()
	select {
	case r := <-done:
		return r
	case <-time.After(time.Minute):
		t.Fatal("scan did not return")
		return backupResult{}
	}
}

// visibleTempDir is a new empty directory that ValidBackupFolder accepts
// (t.TempDir is under /tmp, a hidden tree, on most machines). It skips t
// when no such place is writable, so call it only from the (sub)test that
// needs the place.
func visibleTempDir(t *testing.T) string {
	t.Helper()
	for _, base := range []string{os.TempDir(), "/var/lib", "/srv", "/opt", "/mnt", "/run"} {
		if _, ok := ValidBackupFolder(base); !ok {
			continue
		}
		if err := testmysql.SweepTestDirs(base); err != nil {
			t.Logf("removing old test directories under %s: %v", base, err)
		}
		dir, err := os.MkdirTemp(base, testmysql.BackupTestDirPrefix)
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved == dir {
			return dir
		}
	}
	t.Skip("needs a writable directory outside the hidden trees (/home, /root, /run/user, /tmp, /var/tmp) " +
		"for a symlink target; the temp directory and /var/lib, /srv, /opt, /mnt, /run are not")
	return ""
}

// TestBackupScanFollowsNoSwappedSymlink: a directory listed as one and
// then swapped for a symlink inside the folder, at any component of the
// path, is not listed through the link, so no file below level 3 and no
// directory twice can count. The listing is called directly, as WalkDir
// would after the swap.
func TestBackupScanFollowsNoSwappedSymlink(t *testing.T) {
	dir := t.TempDir()
	mkfile(t, filepath.Join(dir, "a", "b", "old.bak"), 1, scanNow.Add(-time.Hour))
	mkfile(t, filepath.Join(dir, "c", "old.bak"), 1, scanNow.Add(-time.Hour))
	mkfile(t, filepath.Join(dir, "deep", "x", "y", "new.bak"), 2, scanNow)
	mkfile(t, filepath.Join(dir, "deep", "b", "new.bak"), 2, scanNow)
	root, top, res, ok := openBackupRoot(dir, func() time.Time { return scanNow })
	if !ok {
		t.Fatalf("open: %+v", res)
	}
	defer root.Close()
	defer top.Close()
	b := backupFS{root: root, top: top, w: &backupWalk{}}
	if l, err := b.ReadDir("a/b"); err != nil || len(l) != 1 {
		t.Fatalf("ReadDir(a/b) before the swap = %v, %v", l, err)
	}
	swap := func(old, moved, link string) {
		t.Helper()
		if err := os.Rename(filepath.Join(dir, old), filepath.Join(dir, moved)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link, filepath.Join(dir, old)); err != nil {
			t.Fatal(err)
		}
	}
	names := func(l []fs.DirEntry) (n []string) {
		for _, e := range l {
			n = append(n, e.Name())
		}
		return n
	}
	// The last component: a/b -> ../deep/x/y (level-4 files at level 2).
	swap("a/b", "a/b-moved", "../deep/x/y")
	if l, err := b.ReadDir("a/b"); err == nil {
		t.Errorf("ReadDir(a/b) followed a swapped last component: %q", names(l))
	}
	// A component higher up: a -> deep, so a/b is deep/b.
	swap("a", "a-moved", "deep")
	if l, err := b.ReadDir("a/b"); err == nil {
		t.Errorf("ReadDir(a/b) followed a swapped higher component: %q", names(l))
	}
	// A directory moved deeper and linked back to its old place: the same
	// directory, now at level 4.
	if err := os.Rename(filepath.Join(dir, "c"), filepath.Join(dir, "deep", "x", "y", "c")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deep/x/y/c", filepath.Join(dir, "c")); err != nil {
		t.Fatal(err)
	}
	if l, err := b.ReadDir("c"); err == nil {
		t.Errorf("ReadDir(c) followed a directory moved deeper and linked back: %q", names(l))
	}
}

func TestBackupScanFindsNewestWithinThreeLevels(t *testing.T) {
	dir := t.TempDir()
	mkfile(t, filepath.Join(dir, "l1.bak"), 1, scanNow.Add(-4*time.Hour))
	mkfile(t, filepath.Join(dir, "a", "l2.bak"), 2, scanNow.Add(-3*time.Hour))
	mkfile(t, filepath.Join(dir, "a", "b", "l3.bak"), 3, scanNow.Add(-time.Hour))
	mkfile(t, filepath.Join(dir, "a", "b", "c", "l4.bak"), 4, scanNow.Add(-time.Minute))
	got := *scanWithin(t, dir).state(scanNow)
	want := proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 3}
	if got != want {
		t.Fatalf("state = %+v, want %+v (the level-4 file ignored)", got, want)
	}
}

func TestBackupScanSkipsSymlinksAndSpecials(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	// The only regular file is very old: anything followed or opened
	// would be newer and win.
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	mkfile(t, filepath.Join(dir, "real.bak"), 7, old)
	mkfile(t, filepath.Join(outside, "newer.bak"), 99, scanNow.Add(-time.Minute))
	mkfile(t, filepath.Join(outside, "sub", "newer2.bak"), 98, scanNow.Add(-time.Minute))
	for name, target := range map[string]string{
		"link-file":  filepath.Join(outside, "newer.bak"),
		"link-dir":   outside,
		"link-rel":   filepath.Join("..", filepath.Base(outside), "newer.bak"),
		"passwd":     "/etc/passwd",
		"a/link-dir": filepath.Join(outside, "sub"),
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(dir, "fifo"), filepath.Join(dir, "a", "fifo")} {
		if err := syscall.Mkfifo(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := *scanWithin(t, dir).state(scanNow)
	want := proto.BackupState{Status: proto.BackupOK, NewestAgeSec: int64(scanNow.Sub(old) / time.Second), NewestSize: 7}
	if got != want {
		t.Fatalf("state = %+v, want %+v (symlinks and FIFOs skipped)", got, want)
	}
}

func TestBackupScanEmptyFolderIsNone(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := *scanWithin(t, dir).state(scanNow)
	if want := (proto.BackupState{Status: proto.BackupNone}); got != want {
		t.Fatalf("state = %+v, want %+v", got, want)
	}
}

func TestBackupScanZeroByteNewest(t *testing.T) {
	dir := t.TempDir()
	mkfile(t, filepath.Join(dir, "old.bak"), 100, scanNow.Add(-2*time.Hour))
	mkfile(t, filepath.Join(dir, "new.bak"), 0, scanNow.Add(-time.Hour))
	got := *scanWithin(t, dir).state(scanNow)
	if want := (proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600}); got != want {
		t.Fatalf("state = %+v, want %+v (NewestSize 0)", got, want)
	}
}

func TestBackupScanFutureMtimeIsAgeZero(t *testing.T) {
	dir := t.TempDir()
	mkfile(t, filepath.Join(dir, "future.bak"), 5, scanNow.Add(time.Hour))
	got := *scanWithin(t, dir).state(scanNow)
	if want := (proto.BackupState{Status: proto.BackupOK, NewestSize: 5}); got != want {
		t.Fatalf("state = %+v, want %+v (age 0)", got, want)
	}
}

// symlinks makes n dangling symlinks in dir: entries that are no regular
// file, cheap to make.
func symlinks(t *testing.T, dir string, n int) {
	t.Helper()
	for i := range n {
		if err := os.Symlink("nowhere", filepath.Join(dir, fmt.Sprintf("l%05d", i))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackupScanLimits(t *testing.T) {
	t.Run("no regular file", func(t *testing.T) {
		dir := t.TempDir()
		symlinks(t, dir, 10001)
		got := *scanWithin(t, dir).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonLimit, Truncated: true}); got != want {
			t.Fatalf("state = %+v, want %+v", got, want)
		}
	})
	t.Run("regular file first", func(t *testing.T) {
		dir := t.TempDir()
		mkfile(t, filepath.Join(dir, "0000.bak"), 3, scanNow.Add(-time.Hour))
		symlinks(t, dir, 10000)
		got := *scanWithin(t, dir).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 3, Truncated: true}); got != want {
			t.Fatalf("state = %+v, want %+v", got, want)
		}
	})
	t.Run("exactly the limit", func(t *testing.T) {
		dir := t.TempDir()
		mkfile(t, filepath.Join(dir, "0000.bak"), 3, scanNow.Add(-time.Hour))
		symlinks(t, dir, 9999)
		got := *scanWithin(t, dir).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 3}); got != want {
			t.Fatalf("state = %+v, want %+v (10,000 entries are not truncated)", got, want)
		}
	})
}

func TestBackupScanUnreadableReasons(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	mkfile(t, file, 1, scanNow)
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"proc":     "/proc",
		"to-file":  file,
		"to-fifo":  fifo,
		"to-proc1": "/proc/1",
		"to-tmp":   "/tmp", // hidden wherever the test's own temp directory is
		"dangling": filepath.Join(dir, "nowhere"),
	}
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A symlinked folder is scanned where it leads, when that place passes
	// the folder rule: the target must not be under a hidden tree, and
	// the test's temp directory may be one (/tmp here). Only this case
	// needs such a place, so only it may skip.
	t.Run("symlinked folder is scanned", func(t *testing.T) {
		target := visibleTempDir(t)
		mkfile(t, filepath.Join(target, "x.bak"), 9, scanNow.Add(-time.Hour))
		link := filepath.Join(dir, "to-folder")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		got := *scanWithin(t, link).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 3600, NewestSize: 9}); got != want {
			t.Errorf("scan of a symlinked folder = %+v, want its target's %+v", got, want)
		}
	})
	// scanBackup takes the folder as given; these are paths the folder
	// rule lets through but the file system refuses, or that lead where
	// the rule refuses.
	for folder, reason := range map[string]string{
		filepath.Join(dir, "missing"):       proto.BackupReasonMissing,
		file:                                proto.BackupReasonNotDir,
		filepath.Join(file, "x"):            proto.BackupReasonNotDir,
		fifo:                                proto.BackupReasonNotDir,
		filepath.Join(dir, "to-file"):       proto.BackupReasonNotDir,
		filepath.Join(dir, "to-fifo"):       proto.BackupReasonNotDir, // without blocking
		filepath.Join(dir, "proc", "1"):     proto.BackupReasonInvalid,
		filepath.Join(dir, "to-proc1"):      proto.BackupReasonInvalid,
		filepath.Join(dir, "to-tmp"):        proto.BackupReasonHidden,
		filepath.Join(dir, "dangling"):      proto.BackupReasonMissing,
		filepath.Join(dir, "dangling", "x"): proto.BackupReasonMissing,
	} {
		got := *scanWithin(t, folder).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupUnreadable, Reason: reason}); got != want {
			t.Errorf("scan %s = %+v, want %+v", folder, got, want)
		}
	}
	// The folder rule alone, on path strings.
	for folder, reason := range map[string]string{
		"/tmp/x":                            proto.BackupReasonHidden,
		"/tmp":                              proto.BackupReasonHidden,
		"/home/x":                           proto.BackupReasonHidden,
		"/root":                             proto.BackupReasonHidden,
		"/run/user/1000":                    proto.BackupReasonHidden,
		"/var/tmp/b":                        proto.BackupReasonHidden,
		"relatif/x":                         proto.BackupReasonInvalid,
		"":                                  proto.BackupReasonInvalid,
		"/a/../b":                           proto.BackupReasonInvalid,
		"/srv/backup/":                      proto.BackupReasonInvalid,
		"/srv//backup":                      proto.BackupReasonInvalid,
		"/":                                 proto.BackupReasonInvalid,
		"/proc/1":                           proto.BackupReasonInvalid,
		"/proc":                             proto.BackupReasonInvalid,
		"/sys/fs":                           proto.BackupReasonInvalid,
		"/dev/sda":                          proto.BackupReasonInvalid,
		"/srv/back\nup":                     proto.BackupReasonInvalid,
		"/srv/back\x7fup":                   proto.BackupReasonInvalid,
		"/tmp/x\x01":                        proto.BackupReasonInvalid,
		"/" + strings.Repeat("a", 1024):     proto.BackupReasonInvalid,
		"/srv/" + strings.Repeat("a", 1019): "", // 1024 bytes
		"/srv/backup":                       "",
		"/var/backups":                      "",
		"/home2/x":                          "",
		"/run/users":                        "",
		"/tmpx":                             "",
		"/devices":                          "",
	} {
		got, ok := ValidBackupFolder(folder)
		if ok != (reason == "") || got != reason {
			t.Errorf("ValidBackupFolder(%q) = %q, %v; want %q, %v", folder, got, ok, reason, reason == "")
		}
	}
}

// TestBackupReasonMapsErrors: the tests run as root, so a folder root
// cannot read is made up here.
func TestBackupReasonMapsErrors(t *testing.T) {
	for err, want := range map[error]string{
		&fs.PathError{Op: "open", Path: "/srv/b", Err: syscall.EACCES}:  proto.BackupReasonDenied,
		&fs.PathError{Op: "open", Path: "/srv/b", Err: syscall.EPERM}:   proto.BackupReasonDenied,
		&fs.PathError{Op: "lstat", Path: "/srv/b", Err: syscall.ENOENT}: proto.BackupReasonMissing,
		&fs.PathError{Op: "open", Path: "/srv/b", Err: syscall.ENOTDIR}: proto.BackupReasonNotDir,
		&fs.PathError{Op: "readdirent", Path: ".", Err: syscall.EIO}:    proto.BackupReasonError,
		errors.New("something else"):                                    proto.BackupReasonError,
	} {
		if got := backupReason(err); got != want {
			t.Errorf("backupReason(%v) = %q, want %q", err, got, want)
		}
	}
}

// fakeScan stands in for scanBackup: it records the folders it was asked
// for and, while gate is set, waits for it before answering. After it has
// recorded a call it sends on started, so a test can wait for the scan
// goroutine (the monitor starts it without waiting for it to run) before it
// looks at the calls.
type fakeScan struct {
	mu      sync.Mutex
	calls   []string
	gate    chan struct{}
	started chan string
}

func (f *fakeScan) scan(folder string, now func() time.Time) backupResult {
	f.mu.Lock()
	f.calls = append(f.calls, folder)
	gate := f.gate
	f.mu.Unlock()
	f.started <- folder // buffered well past any test's scans
	if gate != nil {
		<-gate
	}
	t := now()
	return backupResult{status: proto.BackupOK, newest: t.Add(-2 * time.Hour), size: 42, at: t}
}

func (f *fakeScan) folders() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// waitStarted waits, with a bound, for the next scan to have recorded its
// call and returns its folder.
func (f *fakeScan) waitStarted(t *testing.T) string {
	t.Helper()
	select {
	case folder := <-f.started:
		return folder
	case <-time.After(5 * time.Second):
		t.Fatal("the fake scanner was never called")
		return ""
	}
}

func (f *fakeScan) setGate(g chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = g
}

// newBackupRig is newRig whose monitor scans with a fakeScan and bounds
// the wait for a scan with timers the test fires; every bound asked for
// arrives on the returned channel.
func newBackupRig(t *testing.T) (*rig, *fakeScan, chan wait) {
	t.Helper()
	r := newRig(t, base())
	fsc := &fakeScan{started: make(chan string, 64)}
	timers := make(chan wait, 64)
	r.m.mu.Lock()
	r.m.scan = fsc.scan
	r.m.scanAfter = func(d time.Duration) <-chan time.Time {
		w := wait{d: d, ch: make(chan time.Time, 1)}
		timers <- w
		return w.ch
	}
	r.m.mu.Unlock()
	return r, fsc, timers
}

// configureBackup sends monitor.configure naming folder (summaries an hour
// apart, so only changes are reported) and returns the answer's backup
// state. The interval stays 15 s, so the loop's pause goes on as it was
// (K39): the folder is scanned at the next round.
func (r *rig) configureBackup(folder string) *proto.BackupState {
	r.t.Helper()
	ev := resultEvent(r.t, r.dispatch("monitor.configure",
		proto.MonitorConfigureParams{CheckEverySec: 15, SummaryEverySec: 3600, BackupFolder: folder}))
	return ev.Snapshot.Backup
}

// lastBackup is the backup state of the last report sent.
func (r *rig) lastBackup() *proto.BackupState {
	r.t.Helper()
	got := r.em.got()
	return got[len(got)-1].Snapshot.Backup
}

func wantBackup(t *testing.T, what string, got *proto.BackupState, want proto.BackupState) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s: backup = %+v, want %+v", what, got, want)
	}
}

func TestBackupScanOneAtATime(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) }) // after the rig has stopped
	r, fsc, timers := newBackupRig(t)
	fsc.setGate(stuck)
	wantBackup(t, "configure", r.configureBackup("/srv/a"), proto.BackupState{Status: proto.BackupPending})

	// One round by hand: the scan starts and hangs; the loop gives up
	// after 10 s of the fake clock.
	r.clock.advance(15 * time.Second)
	r.cur.ch <- r.clock.Now()
	var sw wait
	select {
	case sw = <-timers:
	case <-time.After(5 * time.Second):
		t.Fatal("no scan started")
	}
	if sw.d != 10*time.Second {
		t.Fatalf("loop waits %v for a scan, want 10s", sw.d)
	}
	if got := fsc.waitStarted(t); got != "/srv/a" {
		t.Fatalf("scan started on %q, want /srv/a", got)
	}
	r.clock.advance(10 * time.Second)
	sw.ch <- r.clock.Now()
	r.idle()
	r.tick(15 * time.Second)
	wantBackup(t, "after the bound", r.lastBackup(),
		proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonTimeout, ScanAgoSec: 15})

	// Past five minutes, and after the folder changed, no second scan
	// while the first has not returned.
	for range 24 {
		r.tick(15 * time.Second)
	}
	wantBackup(t, "new folder", r.configureBackup("/srv/b"), proto.BackupState{Status: proto.BackupPending})
	r.tick(15 * time.Second)
	r.tick(15 * time.Second)
	if got := fsc.folders(); len(got) != 1 {
		t.Fatalf("scans = %q, want one while it hangs", got)
	}
	if len(timers) != 0 {
		t.Fatalf("%d more scan bounds asked for, want none", len(timers))
	}
	if len(fsc.started) != 0 {
		t.Fatalf("%d more scans started, want none", len(fsc.started))
	}
	if n := r.logs.count("backup folder scan still running"); n < 1 || n > 8 {
		t.Errorf("still-running warning logged %d times over 7 minutes, want 1..8", n)
	}

	// The hung scan returns: a round after its goroutine has noticed it
	// scans the new folder. A round that starts a scan waits for it (the
	// fake returns at once, after its start signal), so once a round has
	// ended, the signal is there or no scan started in it.
	fsc.setGate(nil)
	stuck <- struct{}{}
	for bound := time.Now().Add(5 * time.Second); len(fsc.started) == 0; {
		if time.Now().After(bound) {
			t.Fatal("no scan started once the hung scan returned")
		}
		r.tick(15 * time.Second)
	}
	if got := fsc.waitStarted(t); got != "/srv/b" {
		t.Fatalf("scan started on %q, want /srv/b once the first returned", got)
	}
	if got := fsc.folders(); len(got) != 2 || got[1] != "/srv/b" {
		t.Fatalf("scans = %q, want /srv/b scanned once the first returned", got)
	}
	r.tick(15 * time.Second)
	wantBackup(t, "new folder scanned", r.lastBackup(),
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})

	// A scan hangs again and the monitor stops while waiting for it: Run
	// returns at once (the rig's cleanup checks it), leaving the one scan.
	fsc.setGate(stuck)
	r.configureBackup("/srv/c")
	for len(timers) > 0 {
		<-timers
	}
	r.clock.advance(15 * time.Second)
	r.cur.ch <- r.clock.Now()
	select {
	case <-timers:
	case <-time.After(5 * time.Second):
		t.Fatal("no scan of /srv/c started")
	}
	if got := fsc.waitStarted(t); got != "/srv/c" {
		t.Fatalf("scan started on %q, want /srv/c", got)
	}
}

func TestBackupScanEveryFiveMinutes(t *testing.T) {
	r, fsc, _ := newBackupRig(t)
	r.configureBackup("/srv/a")
	r.tick(15 * time.Second) // scans
	r.tick(15 * time.Second) // reports the result
	reports := len(r.em.got())
	wantBackup(t, "first scan", r.lastBackup(),
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})
	for range 18 { // up to 4 min 45 s after the scan
		r.tick(15 * time.Second)
	}
	if got := fsc.folders(); len(got) != 1 {
		t.Fatalf("scans = %q within five minutes, want 1", got)
	}
	r.tick(15 * time.Second) // five minutes after the first scan
	if got := fsc.folders(); len(got) != 2 {
		t.Fatalf("scans = %q at five minutes, want 2", got)
	}
	r.tick(15 * time.Second)
	if n := len(r.em.got()); n != reports {
		t.Fatalf("%d reports, want %d: a new age alone is no change", n, reports)
	}
	// The same folder again keeps its result and its schedule.
	wantBackup(t, "same folder", r.configureBackup("/srv/a"),
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})
	r.tick(15 * time.Second)
	if got := fsc.folders(); len(got) != 2 {
		t.Fatalf("scans = %q after the same folder, want 2", got)
	}
}

func TestFolderChangeReportsPendingThenResult(t *testing.T) {
	r, fsc, _ := newBackupRig(t)
	wantBackup(t, "configure a", r.configureBackup("/srv/a"), proto.BackupState{Status: proto.BackupPending})
	r.tick(15 * time.Second)
	n := len(r.em.got())
	r.tick(15 * time.Second)
	r.wantReports(n + 1)
	wantBackup(t, "a scanned", r.lastBackup(),
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})

	wantBackup(t, "configure b", r.configureBackup("/srv/b"), proto.BackupState{Status: proto.BackupPending})
	r.tick(15 * time.Second) // scans b; pending was already answered
	r.wantReports(n + 1)
	r.tick(15 * time.Second)
	r.wantReports(n + 2)
	wantBackup(t, "b scanned", r.lastBackup(),
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})
	if got := fsc.folders(); len(got) != 2 || got[0] != "/srv/a" || got[1] != "/srv/b" {
		t.Fatalf("scans = %q, want /srv/a then /srv/b", got)
	}
}

func TestConfigureKeepsSettingsWithBadFolder(t *testing.T) {
	r, fsc, _ := newBackupRig(t)
	resp := r.dispatch("monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 30, SummaryEverySec: 600, BackupFolder: "/home/x"})
	ev := resultEvent(t, resp)
	wantBackup(t, "configure", ev.Snapshot.Backup, proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonHidden})
	r.tick(15 * time.Second) // the running pause keeps its end (K39)
	if r.cur.d != 30*time.Second {
		t.Fatalf("loop pauses %v, want the 30s asked for", r.cur.d)
	}
	if o := r.m.options(); o.SummaryEvery != 600*time.Second {
		t.Fatalf("options = %+v, want summaries every 600s", o)
	}
	r.tick(30 * time.Second)
	if got := fsc.folders(); len(got) != 0 {
		t.Fatalf("scans = %q, want none of a refused folder", got)
	}
}

// TestConfigureRefusesOverlongFolder (AG-1): a backup_folder over 1024
// bytes is refused before it is stored: the monitor keeps at most 1025
// bytes of it (still over the limit, so reported unreadable like any
// refused folder, never scanned), and the call's other settings apply.
func TestConfigureRefusesOverlongFolder(t *testing.T) {
	r, fsc, _ := newBackupRig(t)
	long := "/srv/" + strings.Repeat("a", 1<<20)
	resp := r.dispatch("monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 30, SummaryEverySec: 600, BackupFolder: long})
	ev := resultEvent(t, resp)
	wantBackup(t, "configure", ev.Snapshot.Backup, proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonInvalid})
	r.tick(15 * time.Second) // the running pause keeps its end (K39)
	if r.cur.d != 30*time.Second {
		t.Fatalf("loop pauses %v, want the 30s asked for", r.cur.d)
	}
	if o := r.m.options(); o.SummaryEvery != 600*time.Second {
		t.Fatalf("options = %+v, want summaries every 600s", o)
	}
	r.m.mu.Lock()
	kept, gen := len(r.m.backupFolder), r.m.backupGen
	r.m.mu.Unlock()
	if kept > maxBackupFolderLen+1 {
		t.Fatalf("monitor keeps %d bytes of the folder, want at most %d", kept, maxBackupFolderLen+1)
	}
	// The same folder again is no change.
	resultEvent(t, r.dispatch("monitor.configure", proto.MonitorConfigureParams{CheckEverySec: 30, SummaryEverySec: 600, BackupFolder: long}))
	r.m.mu.Lock()
	again := r.m.backupGen
	r.m.mu.Unlock()
	if again != gen {
		t.Fatalf("backup generation %d after the same folder, want %d", again, gen)
	}
	r.tick(30 * time.Second)
	r.tick(30 * time.Second)
	if got := fsc.folders(); len(got) != 0 {
		t.Fatalf("scans = %d, want none of a refused folder", len(got))
	}
	// A folder of exactly 1024 bytes is kept whole and scanned.
	limit := "/srv/" + strings.Repeat("a", 1019)
	wantBackup(t, "configure 1024", r.configureBackup(limit), proto.BackupState{Status: proto.BackupPending})
	r.m.mu.Lock()
	kept = len(r.m.backupFolder)
	r.m.mu.Unlock()
	if kept != 1024 {
		t.Fatalf("monitor keeps %d bytes of a 1024-byte folder", kept)
	}
}

// TestValidBackupFolderLengthFirst (AG-1): the length check comes before
// filepath.Clean, so an over-long folder costs no copy of it.
func TestValidBackupFolderLengthFirst(t *testing.T) {
	long := "/" + strings.Repeat("a//", 1<<16)
	if reason, ok := ValidBackupFolder(long); ok || reason != proto.BackupReasonInvalid {
		t.Fatalf("ValidBackupFolder(long) = %q, %v", reason, ok)
	}
	if n := testing.AllocsPerRun(10, func() { ValidBackupFolder(long) }); n != 0 {
		t.Fatalf("ValidBackupFolder of an over-long folder allocates %v times, want 0 (length first)", n)
	}
}

func TestOldParamsWithoutFolderTurnScanOff(t *testing.T) {
	r, _, _ := newBackupRig(t)
	wantBackup(t, "configure", r.configureBackup("/srv/a"), proto.BackupState{Status: proto.BackupPending})
	r.tick(15 * time.Second)
	r.tick(15 * time.Second)
	// An older panel: no backup_folder at all.
	ev := resultEvent(t, r.dispatch("monitor.configure", json.RawMessage(`{"check_every_sec":15,"summary_every_sec":3600}`)))
	if ev.Snapshot.Backup != nil {
		t.Fatalf("backup = %+v after params without a folder, want nil", ev.Snapshot.Backup)
	}
	r.tick(15 * time.Second)
	if b := resultEvent(t, r.dispatch("monitor.snapshot", nil)).Snapshot.Backup; b != nil {
		t.Fatalf("snapshot backup = %+v, want nil", b)
	}
}

// TestValidBackupFolderSystemTrees (R-200): /var and /run themselves and
// the system trees are refused as invalid, judged per path component;
// /usr/local, /var/lib/mysql and the folders next to a refused tree are
// accepted.
func TestValidBackupFolderSystemTrees(t *testing.T) {
	for _, p := range []string{
		"/var", "/run", "/etc", "/etc/", "/etc/mysql", "/usr", "/usr/share", "/usr/localx",
		"/usr/local/../etc", "/bin", "/sbin/x", "/lib", "/lib32", "/lib64/x", "/libx32",
		"/boot/grub", "/var/lib/dpkg", "/var/lib/dpkg/info", "/var/lib/rpm",
	} {
		if reason, ok := ValidBackupFolder(p); ok || reason != proto.BackupReasonInvalid {
			t.Errorf("ValidBackupFolder(%q) = %q, %v; want %q, false", p, reason, ok, proto.BackupReasonInvalid)
		}
	}
	for _, p := range []string{
		"/usr/local", "/usr/local/backup", "/var/lib/mysql", "/var/lib/dpkg-old",
		"/run/backup", "/backup", "/var/backups",
	} {
		if reason, ok := ValidBackupFolder(p); !ok {
			t.Errorf("ValidBackupFolder(%q) = %q, false; want accepted", p, reason)
		}
	}
}

// TestValidBackupFolderSymlinkToSystem (R-200): a folder that is a
// symlink to a refused system tree is refused as invalid where the
// monitor opens it (the scan judges the path the kernel resolved), and so
// is never listed; one to /usr/local is scanned.
func TestValidBackupFolderSymlinkToSystem(t *testing.T) {
	dir := visibleTempDir(t)
	for _, to := range []string{"/etc", "/var", "/usr/share"} {
		link := filepath.Join(dir, "to"+strings.ReplaceAll(to, "/", "-"))
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
		if _, ok := ValidBackupFolder(link); !ok {
			t.Fatalf("the link's own path %q is refused; the test needs one the rule accepts", link)
		}
		got := *scanWithin(t, link).state(scanNow)
		if want := (proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonInvalid}); got != want {
			t.Errorf("scan of %s -> %s = %+v, want %+v", link, to, got, want)
		}
	}
	if fi, err := os.Stat("/usr/local"); err != nil || !fi.IsDir() {
		return // no /usr/local on this machine to scan
	}
	link := filepath.Join(dir, "to-usr-local")
	if err := os.Symlink("/usr/local", link); err != nil {
		t.Fatal(err)
	}
	if got := scanWithin(t, link); got.status == proto.BackupUnreadable {
		t.Errorf("scan of %s -> /usr/local = %+v, want it scanned", link, got)
	}
}

// TestConfigureHiddenAndInvalidFolder: through monitor.configure, a folder
// in a hidden tree is reported unreadable as hidden and a system folder as
// invalid, in the answer and in the next report asked for, and neither is
// scanned.
func TestConfigureHiddenAndInvalidFolder(t *testing.T) {
	r, fsc, _ := newBackupRig(t)
	for folder, reason := range map[string]string{
		"/tmp/x": proto.BackupReasonHidden,
		"/etc":   proto.BackupReasonInvalid,
	} {
		want := proto.BackupState{Status: proto.BackupUnreadable, Reason: reason}
		wantBackup(t, "configure "+folder, r.configureBackup(folder), want)
		r.tick(15 * time.Second)
		ev := resultEvent(t, r.dispatch("monitor.snapshot", nil))
		wantBackup(t, "snapshot after "+folder, ev.Snapshot.Backup, want)
	}
	if got := fsc.folders(); len(got) != 0 {
		t.Fatalf("scans = %q, want none of a refused folder", got)
	}
}

// TestFolderLogCutSame: the folder a refused-folder line and an
// unreadable-folder line carry is cut the same way, by logFolder: valid
// UTF-8, at most maxLogFolder (256) bytes, on a rune boundary. The two
// folders share their first 1000 bytes, an invalid byte among them; the
// first is 2000 bytes (refused for its length), the second 1000 (scanned,
// unreadable).
func TestFolderLogCutSame(t *testing.T) {
	r, _, _ := newBackupRig(t)
	r.m.mu.Lock()
	r.m.scan = func(_ string, now func() time.Time) backupResult {
		return unreadable(proto.BackupReasonMissing, nil, now())
	}
	r.m.mu.Unlock()
	long := "/srv/\xff" + strings.Repeat("é", 997)
	if len(long) != 2000 {
		t.Fatalf("long folder is %d bytes", len(long))
	}
	short := long[:1000]
	want := logFolder(long)
	if logFolder(short) != want {
		t.Fatalf("logFolder differs for the two folders: %q, %q", logFolder(short), want)
	}
	if len(want) > 256 || !utf8.ValidString(want) || !strings.HasPrefix(strings.ToValidUTF8(long, ""), want) || len(want) < 250 {
		t.Fatalf("logFolder = %q (%d bytes), want a valid UTF-8 cut of the folder near 256 bytes", want, len(want))
	}

	// Configure directly: through JSON the invalid byte would already be
	// U+FFFD.
	for _, folder := range []string{long, short} {
		if err := r.m.Configure(proto.MonitorConfigureParams{CheckEverySec: 15, SummaryEverySec: 3600, BackupFolder: folder}); err != nil {
			t.Fatal(err)
		}
		r.tick(15 * time.Second)
	}
	for _, msg := range []string{"backup folder not scanned", "backup folder not readable"} {
		line := r.logs.line(msg)
		if line == "" {
			t.Fatalf("no %q line in the log", msg)
		}
		if !strings.Contains(line, `folder \"`+want+`\"`) {
			t.Errorf("%q line does not carry the cut folder %q: %s", msg, want, line)
		}
	}
}

// configureGen sends monitor.configure naming folder with the panel's
// folder generation gen and returns the answer's backup state.
func (r *rig) configureGen(folder, gen string) *proto.BackupState {
	r.t.Helper()
	ev := resultEvent(r.t, r.dispatch("monitor.configure",
		proto.MonitorConfigureParams{CheckEverySec: 15, SummaryEverySec: 3600, BackupFolder: folder, BackupGen: gen}))
	return ev.Snapshot.Backup
}

// TestBackupGenEchoedFromScannedFolder (spec 5.10): a report carries the
// panel's generation of the folder whose scan it reports. A scan that
// started before a new monitor.configure is never reported under the new
// generation: the new folder is pending, with the new generation, until a
// scan of it ends. The same folder under a new generation keeps its
// result, echoed under the new generation (ruling R100).
func TestBackupGenEchoedFromScannedFolder(t *testing.T) {
	stuck := make(chan struct{})
	r, fsc, _ := newBackupRig(t)
	ok := func(gen string) proto.BackupState {
		return proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15, Gen: gen}
	}
	wantBackup(t, "configure a", r.configureGen("/srv/a", "5"), proto.BackupState{Status: proto.BackupPending, Gen: "5"})
	r.tick(15 * time.Second) // scans a
	r.tick(15 * time.Second)
	wantBackup(t, "a scanned", r.lastBackup(), ok("5"))
	fsc.waitStarted(t) // a's start signal

	// b's scan starts and hangs; c is configured while it runs.
	fsc.setGate(stuck)
	wantBackup(t, "configure b", r.configureGen("/srv/b", "6"), proto.BackupState{Status: proto.BackupPending, Gen: "6"})
	r.clock.advance(15 * time.Second)
	r.cur.ch <- r.clock.Now()
	if got := fsc.waitStarted(t); got != "/srv/b" {
		t.Fatalf("scan started on %q, want /srv/b", got)
	}
	wantBackup(t, "configure c", r.configureGen("/srv/c", "7"), proto.BackupState{Status: proto.BackupPending, Gen: "7"})
	fsc.setGate(nil)
	stuck <- struct{}{} // b's scan returns, after c was configured
	r.idle()
	snap := resultEvent(t, r.dispatch("monitor.snapshot", nil)).Snapshot.Backup
	wantBackup(t, "b's scan ended after c was configured", snap, proto.BackupState{Status: proto.BackupPending, Gen: "7"})

	r.tick(15 * time.Second) // scans c
	r.tick(15 * time.Second)
	wantBackup(t, "c scanned", r.lastBackup(), ok("7"))

	// The same folder under a new generation (A, B, A on the panel, with
	// B's configure lost) keeps its result, now under that generation:
	// the result is about the folder set now. No new scan.
	wantBackup(t, "c again, gen 8", r.configureGen("/srv/c", "8"), ok("8"))
	// The same folder and generation again keeps the result.
	wantBackup(t, "c again, gen 8 again", r.configureGen("/srv/c", "8"), ok("8"))
	r.tick(15 * time.Second)
	if got := fsc.folders(); len(got) != 3 {
		t.Fatalf("scans = %q, want a, b, c (no rescan of the same folder)", got)
	}
}

// TestAgentEchoesEmptyGenFromOldPanel (spec 5.12): a panel before the
// folder generation sends none; the agent reports the folder as before,
// with an empty generation, which the JSON leaves out.
func TestAgentEchoesEmptyGenFromOldPanel(t *testing.T) {
	r, _, _ := newBackupRig(t)
	ev := resultEvent(t, r.dispatch("monitor.configure",
		json.RawMessage(`{"check_every_sec":15,"summary_every_sec":3600,"backup_folder":"/srv/a"}`)))
	wantBackup(t, "configure", ev.Snapshot.Backup, proto.BackupState{Status: proto.BackupPending})
	r.tick(15 * time.Second)
	r.tick(15 * time.Second)
	got := r.lastBackup()
	wantBackup(t, "scanned", got,
		proto.BackupState{Status: proto.BackupOK, NewestAgeSec: 2*3600 + 15, NewestSize: 42, ScanAgoSec: 15})
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"gen"`) {
		t.Fatalf("backup state JSON %s carries gen, want it left out", b)
	}
}

// TestConfigureBoundsBackupGen: a backup_gen over maxBackupGenLen bytes is
// not kept whole: the monitor keeps maxBackupGenLen+1 bytes of it, so the
// echo is bounded and never equals what the panel sent.
func TestConfigureBoundsBackupGen(t *testing.T) {
	r, _, _ := newBackupRig(t)
	long := strings.Repeat("9", 1<<20)
	got := r.configureGen("/srv/a", long)
	if got == nil || got.Status != proto.BackupPending || len(got.Gen) != maxBackupGenLen+1 || got.Gen == long {
		t.Fatalf("configure with a long gen: backup = %+v (gen %d bytes), want pending with %d bytes",
			got, len(got.Gen), maxBackupGenLen+1)
	}
	limit := strings.Repeat("9", maxBackupGenLen)
	if got := r.configureGen("/srv/a", limit); got == nil || got.Gen != limit {
		t.Fatalf("configure with a gen of %d bytes: backup = %+v, want it kept whole", maxBackupGenLen, got)
	}
}

// TestBackupGenSameFolderKeepsHungTimeout (ruling R100, review I-1): a
// scan of a hung mount timed out (unreadable, timeout) and has not
// returned; the same folder configured again, under the same or a new
// generation, keeps that result instead of going pending for as long as
// the mount hangs.
func TestBackupGenSameFolderKeepsHungTimeout(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) }) // after the rig has stopped
	r, fsc, timers := newBackupRig(t)
	fsc.setGate(stuck)
	wantBackup(t, "configure", r.configureGen("/srv/a", "1"), proto.BackupState{Status: proto.BackupPending, Gen: "1"})
	r.clock.advance(15 * time.Second)
	r.cur.ch <- r.clock.Now()
	var sw wait
	select {
	case sw = <-timers:
	case <-time.After(5 * time.Second):
		t.Fatal("no scan started")
	}
	fsc.waitStarted(t)
	r.clock.advance(10 * time.Second)
	sw.ch <- r.clock.Now()
	r.idle()
	timeout := func(gen string) proto.BackupState {
		return proto.BackupState{Status: proto.BackupUnreadable, Reason: proto.BackupReasonTimeout, Gen: gen}
	}
	wantBackup(t, "same folder, same gen", r.configureGen("/srv/a", "1"), timeout("1"))
	wantBackup(t, "same folder, new gen", r.configureGen("/srv/a", "2"), timeout("2"))
	r.tick(15 * time.Second)
	r.tick(15 * time.Second)
	got := resultEvent(t, r.dispatch("monitor.snapshot", nil)).Snapshot.Backup
	if got == nil || got.Status != proto.BackupUnreadable || got.Reason != proto.BackupReasonTimeout || got.Gen != "2" {
		t.Fatalf("while the mount hangs: backup = %+v, want unreadable (timeout) under gen 2", got)
	}
}
