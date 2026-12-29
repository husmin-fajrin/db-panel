package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// bootLogHost is a Host without MySQL: --print-defaults names logFile as
// the error log, and Open fails.
type bootLogHost struct {
	Host
	dir, data, logFile string
	// logArg, when set, replaces the --log-error argument ("-" for none).
	logArg   string
	printErr error
}

func (h *bootLogHost) Layout() Layout {
	return Layout{IncludeDir: h.dir, DataDir: h.data, MysqldPath: "mysqld"}
}

func (h *bootLogHost) Open(context.Context) (*sql.DB, error) {
	return nil, errors.New("MySQL uji tidak tersambung")
}

func (h *bootLogHost) ExecEnv(ctx context.Context, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	return h.ExecEnvAs(ctx, nil, env, stdin, stdout, name, args...)
}

func (h *bootLogHost) ExecEnvAs(_ context.Context, _ *syscall.Credential, _ []string, _ io.Reader, stdout io.Writer, name string, _ ...string) error {
	if h.printErr != nil {
		return h.printErr
	}
	arg := "--log-error=" + h.logFile
	switch h.logArg {
	case "":
	case "-":
		arg = ""
	default:
		arg = h.logArg
	}
	_, err := io.WriteString(stdout, name+" would have been started with the following arguments:\n--user=root "+arg+"\n")
	return err
}

// bootLogRig is a quarantined server's directories: the lock file, the
// state directory and the place of the error log (root's own, so the agent
// reads the log itself).
type bootLogRig struct {
	host          *bootLogHost
	lock, seen    string
	pins          string
	events        []proto.Event
	lockWrittenAt time.Time
}

func newBootLogRig(t *testing.T) *bootLogRig {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: the log's directory must be root's")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &bootLogRig{host: &bootLogHost{dir: dir, data: t.TempDir(), logFile: filepath.Join(dir, "error.log")},
		seen: filepath.Join(t.TempDir(), "replicas-seen"), pins: t.TempDir(),
		lockWrittenAt: time.Date(2026, 11, 11, 3, 0, 0, 0, time.UTC)}
	var err error
	if r.lock, err = StartLockPath(r.host.Layout()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.lock, []byte(startLockContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(r.lock, r.lockWrittenAt, r.lockWrittenAt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.pins, RoleFile), []byte("quarantined\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

// agent is a driver as after an agent start: nothing in memory.
func (r *bootLogRig) agent() *Driver {
	d := &Driver{PinDir: r.pins, SeenPath: r.seen, Host: r.host}
	d.Events = bootEvents{r}
	d.pins, _ = LoadPins(r.pins)
	return d
}

type bootEvents struct{ r *bootLogRig }

func (e bootEvents) Emit(ev proto.Event) error { e.r.events = append(e.r.events, ev); return nil }

func (r *bootLogRig) watch(d *Driver, now time.Time) {
	d.watchBootFailure(context.Background(), r.host, now)
	d.FlushEvents()
}

// failedAt appends the line mysqld logs when it cannot open the lock file.
func (r *bootLogRig) failedAt(t *testing.T, path, ts string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(ts + " 0 [ERROR] [Server] " + bootstrapFailed + r.lock + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (r *bootLogRig) failures(t *testing.T) []time.Time {
	t.Helper()
	var out []time.Time
	for _, e := range r.events {
		if e.Type != proto.EventQuarantineStartFailed {
			continue
		}
		var p proto.QuarantineStartFailedEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.At)
	}
	return out
}

// TestUnreadableErrorLogIsReported (R-122): an error log that cannot be
// read is in the health report, with its path and the reason, for as long
// as it cannot be read, and no line of it is sent.
func TestUnreadableErrorLogIsReported(t *testing.T) {
	r := newBootLogRig(t)
	d := r.agent()
	now := time.Now()
	log := r.host.logFile
	report := func() string {
		now = now.Add(5 * time.Second)
		r.watch(d, now)
		return d.Snapshot(context.Background()).StartLogUnread
	}
	wantReport := func(reason string) {
		t.Helper()
		got := report()
		if !strings.Contains(got, "tidak terbaca") || !strings.Contains(got, log) || !strings.Contains(got, reason) {
			t.Errorf("StartLogUnread = %q, want the path %s and %q", got, log, reason)
		}
		if strings.Contains(got, bootstrapFailed) {
			t.Errorf("StartLogUnread = %q carries log content", got)
		}
		if again := report(); again != got {
			t.Errorf("the next round's report = %q, want the same %q", again, got)
		}
	}

	wantReport("berkasnya tidak ada")

	target := filepath.Join(r.host.dir, "real.log")
	r.failedAt(t, target, "2026-11-11T03:18:19.000000Z")
	if err := os.Symlink(target, log); err != nil {
		t.Fatal(err)
	}
	wantReport("symlink")
	if got := r.failures(t); len(got) != 0 {
		t.Errorf("failures read through the symlink: %v", got)
	}

	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o755); err != nil {
		t.Fatal(err)
	}
	wantReport("bukan berkas biasa")

	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	r.failedAt(t, log, "2026-11-11T02:00:00.000000Z") // older than the lock file
	if got := report(); got != "" {
		t.Errorf("StartLogUnread = %q after the log became readable", got)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	wantReport("berkasnya tidak ada")

	// MySQL answers again: the log is not watched and nothing is reported.
	d.qUp = true
	d.promoteMu.Lock()
	d.guardStartLock(context.Background(), r.host, now)
	d.promoteMu.Unlock()
	if got := d.Snapshot(context.Background()).StartLogUnread; got != "" {
		t.Errorf("StartLogUnread = %q while MySQL answers", got)
	}
}

// TestUnreadableErrorLogReportIsBounded: a long or hostile log path is cut
// and carries no control characters.
func TestUnreadableErrorLogReportIsBounded(t *testing.T) {
	r := newBootLogRig(t)
	r.host.logFile = filepath.Join(r.host.dir, "a\x1b\u202eb"+strings.Repeat("x", 5000))
	d := r.agent()
	r.watch(d, time.Now())
	got := d.Snapshot(context.Background()).StartLogUnread
	if got == "" || len(got) > 1200 || strings.ContainsAny(got, "\x1b\u202e\n") {
		t.Errorf("StartLogUnread (%d bytes) = %q", len(got), got)
	}
}

// TestBootFailureNotReportedAgainAfterRestart (R-123): the failure an agent
// reported is not reported again by the next agent; a newer one is, and so
// is one whose record cannot be read or could not be written.
func TestBootFailureNotReportedAgainAfterRestart(t *testing.T) {
	r := newBootLogRig(t)
	now := time.Now()
	record := filepath.Join(filepath.Dir(r.seen), "boot-failure")
	restarted := func() []time.Time {
		t.Helper()
		r.events = nil
		d := r.agent()
		r.watch(d, now)
		r.watch(d, now.Add(5*time.Second))
		return r.failures(t)
	}
	wantOne := func(what string, at time.Time) {
		t.Helper()
		if got := restarted(); len(got) != 1 || !got[0].Equal(at) {
			t.Errorf("%s: failures = %v, want one at %s", what, got, at)
		}
	}
	first := time.Date(2026, 11, 11, 3, 18, 19, 26539000, time.UTC)
	r.failedAt(t, r.host.logFile, "2026-11-11T03:18:19.026539Z")
	wantOne("first agent", first)
	if fi, err := os.Stat(record); err != nil || fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("record of the reported failure: %v, %v", fi, err)
	}
	if got := restarted(); len(got) != 0 {
		t.Errorf("after a restart the same failure was reported again: %v", got)
	}

	newer := time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)
	r.failedAt(t, r.host.logFile, "2026-11-11T04:00:00.000000Z")
	wantOne("a newer failure", newer)

	if err := os.WriteFile(record, []byte("{rusak"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantOne("corrupt record", newer)

	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record, 0o755); err != nil { // cannot be read or written
		t.Fatal(err)
	}
	wantOne("record cannot be written", newer)
	wantOne("after that", newer)
}

// TestBootFailureNotRememberedBeforeItsStartResult: a failure whose start
// result is not on disk is reported again by the next agent.
func TestBootFailureNotRememberedBeforeItsStartResult(t *testing.T) {
	r := newBootLogRig(t)
	r.failedAt(t, r.host.logFile, "2026-11-11T03:18:19.026539Z")
	result := filepath.Join(filepath.Dir(r.seen), "start-result")
	if err := os.Mkdir(result, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r.events = nil
		r.watch(r.agent(), time.Now())
		if got := r.failures(t); len(got) != 1 {
			t.Errorf("agent %d: failures = %v, want one", i+1, got)
		}
	}
}

// report runs one guard look at the log with a fresh agent and returns the
// health report's two fields.
func (r *bootLogRig) report() (string, bool) {
	d := r.agent()
	r.watch(d, time.Now())
	s := d.Snapshot(context.Background())
	return s.StartLogUnread, s.StartLogChecked
}

// TestLaterFailureReportedThoughClockSetBack: a failure that comes later in
// the log than the reported one is new whatever its time says.
func TestLaterFailureReportedThoughClockSetBack(t *testing.T) {
	r := newBootLogRig(t)
	now := time.Now()
	d := r.agent()
	check := func(what string, d *Driver, want ...time.Time) {
		t.Helper()
		r.events = nil
		now = now.Add(5 * time.Second)
		r.watch(d, now)
		if got := r.failures(t); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("%s: failures = %v, want %v", what, got, want)
		}
	}
	at := func(h, m int) time.Time { return time.Date(2026, 11, 11, h, m, 0, 0, time.UTC) }
	r.failedAt(t, r.host.logFile, "2026-11-11T12:00:00Z")
	check("first", d, at(12, 0))
	r.failedAt(t, r.host.logFile, "2026-11-11T09:05:00Z")
	check("set back, same run", d, at(9, 5))
	check("again", d)
	r.failedAt(t, r.host.logFile, "2026-11-11T09:10:00Z")
	check("set back, after a restart", r.agent(), at(9, 10))
	check("after another restart", r.agent())
	// Behind the lock file's own time, after a line newer than it.
	r.failedAt(t, r.host.logFile, "2026-11-11T02:00:00Z")
	check("before the lock file's time", r.agent(), at(2, 0))
	// The log rotated: only the new file's line is left.
	if err := os.Remove(r.host.logFile); err != nil {
		t.Fatal(err)
	}
	r.failedAt(t, r.host.logFile, "2026-11-11T04:00:00Z")
	check("after a rotation", r.agent(), at(4, 0))
}

// TestLogReportFollowsTheLogWithoutLockFile: the report is about the log,
// with the start lock file there or not.
func TestLogReportFollowsTheLogWithoutLockFile(t *testing.T) {
	r := newBootLogRig(t)
	d := r.agent()
	r.watch(d, time.Now())
	if got := d.Snapshot(context.Background()).StartLogUnread; got == "" {
		t.Fatal("no report for a missing log")
	}
	if err := os.Remove(r.lock); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.report(); got == "" {
		t.Error("no report for a missing log without the lock file")
	}
	r.failedAt(t, r.host.logFile, "2026-11-11T02:00:00Z")
	r.watch(d, time.Now())
	if got := d.Snapshot(context.Background()).StartLogUnread; got != "" {
		t.Errorf("StartLogUnread = %q after the log became readable", got)
	}
}

// TestLogWithoutFileNameIsReported: without a log_error that names a file a
// failed start cannot be watched, and the report says so; a log file, as
// stock Ubuntu names one, gives no report.
func TestLogWithoutFileNameIsReported(t *testing.T) {
	r := newBootLogRig(t)
	for _, arg := range []string{"-", "--log-error", "--log_error=", "--skip-log-error"} {
		r.host.logArg = arg
		got, checked := r.report()
		if !strings.Contains(got, "tidak menyebut nama berkas log error") || !checked {
			t.Errorf("%q: StartLogUnread = %q, checked %v", arg, got, checked)
		}
	}
	r.host.logArg = ""
	r.failedAt(t, r.host.logFile, "2026-11-11T02:00:00Z")
	if got, checked := r.report(); got != "" || !checked {
		t.Errorf("a readable log file: StartLogUnread = %q, checked %v", got, checked)
	}
	// Not judged yet: nothing is known.
	if s := r.agent().Snapshot(context.Background()); s.StartLogChecked {
		t.Error("StartLogChecked before the guard looked")
	}
}

// TestLogNameWithoutSuffixGetsErr: mysqld adds .err to a log_error name
// without a suffix ("stderr" included), measured on 8.0.46.
func TestLogNameWithoutSuffixGetsErr(t *testing.T) {
	r := newBootLogRig(t)
	r.host.logArg = "--log-error=stderr"
	r.failedAt(t, filepath.Join(r.host.data, "stderr.err"), "2026-11-11T05:00:00Z")
	if got, _ := r.report(); got != "" || len(r.failures(t)) != 1 {
		t.Errorf("StartLogUnread = %q, failures %v, want the failure of stderr.err", got, r.failures(t))
	}
}

// TestLogLocationUnknownIsReported: options that cannot be read, and a
// relative log_error without a known datadir.
func TestLogLocationUnknownIsReported(t *testing.T) {
	r := newBootLogRig(t)
	r.host.printErr = errors.New("opsi uji gagal")
	if got, _ := r.report(); !strings.Contains(got, "lokasinya tidak diketahui") || !strings.Contains(got, "opsi uji gagal") {
		t.Errorf("options unreadable: StartLogUnread = %q", got)
	}
	r.host.printErr, r.host.data, r.host.logArg = nil, "", "--log-error=mysql.log"
	if got, _ := r.report(); !strings.Contains(got, "mysql.log") || !strings.Contains(got, "datadir MySQL tidak diketahui") {
		t.Errorf("datadir unknown: StartLogUnread = %q", got)
	}
}

// tailHost runs tail for real, as the account asked for.
type tailHost struct{ *bootLogHost }

func (h tailHost) ExecEnvAs(ctx context.Context, cred *syscall.Credential, env []string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	if name != "tail" {
		return h.bootLogHost.ExecEnvAs(ctx, cred, env, stdin, stdout, name, args...)
	}
	return (&host{}).ExecEnvAs(ctx, cred, env, stdin, stdout, name, args...)
}

// TestUnreadableErrorLogByServiceAccount: a log directory the service
// account owns (stock Ubuntu) is read by tail as that account.
func TestUnreadableErrorLogByServiceAccount(t *testing.T) {
	r := newBootLogRig(t)
	logDir, err := os.MkdirTemp("", "bootlog")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(logDir) })
	if err := os.Chmod(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(logDir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	r.host.logFile = filepath.Join(logDir, "error.log")
	d := r.agent()
	report := func() string {
		d.watchBootFailure(context.Background(), tailHost{r.host}, time.Now())
		d.FlushEvents()
		s, _ := d.startLogUnreadNow()
		return s
	}
	if got := report(); !strings.Contains(got, "berkasnya tidak ada") {
		t.Errorf("missing: %q", got)
	}
	r.failedAt(t, r.host.logFile, "2026-11-11T05:00:00Z")
	if err := os.Chmod(r.host.logFile, 0o600); err != nil { // root's, not the account's
		t.Fatal(err)
	}
	if got := report(); !strings.Contains(got, r.host.logFile) || !strings.Contains(got, "Permission denied") {
		t.Errorf("not readable by the account: %q", got)
	}
	if err := os.Chmod(r.host.logFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := report(); got != "" || len(r.failures(t)) != 1 {
		t.Errorf("readable: %q, failures %v", got, r.failures(t))
	}
}
