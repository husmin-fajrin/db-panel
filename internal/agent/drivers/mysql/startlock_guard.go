package mysql

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The start lock's guard (spec 5.2): GuardTick runs guardStartLock first,
// for every role. While the role is quarantined the lock is kept (a file
// or line gone missing, or a file whose content changed, is written
// again) and checked, and a MySQL that does not start because it cannot
// open the lock file is reported from its error log. Once the role is
// master the lock is released at once (root decided); on a replica or an
// unassigned server only once MySQL answers with read_only and
// super_read_only PERSISTed ON (or this agent run PERSISTed them and
// they are still on), so the server still starts read-only without it.
// The guard never runs a SET in that branch.

const (
	// startLockRetry is how long after a failed write of the start lock
	// (or of its release) the next is tried, and how often its full check
	// (--print-defaults) runs while nothing changes.
	startLockRetry = time.Minute
	// bootLogTail is how much of the end of the error log is read for a
	// failed start.
	bootLogTail = 64 << 10
)

// Hooks of the start lock's release and of a quarantine; tests replace
// them.
var (
	removeStartLockFile = os.Remove
	// emitStartHook runs as a start report is queued (enqueue); tests see
	// what is on disk at that moment.
	emitStartHook func(d *Driver)
	clearLock     = (*Pins).ClearLock
)

// releaseStartLock removes the start lock: the agent's init_file lines
// first (the config validated by mysqld, put back otherwise), then the
// files they named and the file at StartLockPath. With no line it only
// removes the files. A file is removed only once the managed config, read
// again, no longer names it. All of it is one critical section under
// lockManagedConfig (the agent's guard and the CLI exclude each other).
// found is false when neither an agent init_file line nor a lock file
// existed (nothing to release). Idempotent.
func releaseStartLock(ctx context.Context, h Host) (found bool, err error) {
	l := h.Layout()
	unlock, err := lockManagedConfig(ctx, l)
	if err != nil {
		return false, err
	}
	defer unlock()
	content, _, err := readManagedContent(l)
	if err != nil {
		return false, err
	}
	paths := agentStartLockPaths(content)
	found = len(paths) > 0
	if len(paths) > 0 {
		rest := content
		for _, p := range paths {
			rest = withoutStartLockLine(rest, p)
		}
		if _, err := writeValidConfigLocked(ctx, h, rest); err != nil {
			return found, fmt.Errorf("baris init_file kunci start tidak bisa dihapus: %w", err)
		}
	}
	if p, err := StartLockPath(l); err == nil && !slices.Contains(paths, p) {
		paths = append(paths, p)
	}
	// Read again under the same lock: a writer that does not take it (an
	// older agent while "dbpanel agent set-role" runs) may have written
	// the line again meanwhile.
	if content, _, err = readManagedContent(l); err != nil {
		return found, err
	}
	if again := agentStartLockPaths(content); len(again) > 0 {
		return found, fmt.Errorf("baris init_file kunci start ditulis lagi (%s); berkas kunci tidak dihapus", strings.Join(again, ", "))
	}
	// The config without the line must be on disk before a file goes: a
	// power loss must never bring back a line whose file is gone.
	config, _, err := managedConfigPath(l)
	if err != nil {
		return found, err
	}
	if err := syncDirPresent(filepath.Dir(config)); err != nil {
		return found, fmt.Errorf("baris init_file kunci start: %w: %w", ErrUnsynced, err)
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			continue
		}
		err := removeStartLockFile(p)
		if err == nil {
			found = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return found, &StartLockFileError{Path: p, Err: err}
		}
		// Also for a file already gone: an earlier removal may not have
		// reached the disk.
		if err := syncDirPresent(filepath.Dir(p)); err != nil {
			return found, &StartLockFileError{Path: p, Err: fmt.Errorf("%w: %w", ErrUnsynced, err)}
		}
	}
	return found, nil
}

// StartLockFileError is a release that got as far as the managed config
// (no agent init_file line is left in it) but could not remove the lock
// file at Path: half done.
type StartLockFileError struct {
	Path string
	Err  error
}

func (e *StartLockFileError) Error() string {
	return fmt.Sprintf("berkas kunci start %s tidak bisa dihapus: %v", e.Path, e.Err)
}

func (e *StartLockFileError) Unwrap() error { return e.Err }

// ReleaseStartLock is releaseStartLock, for "dbpanel agent set-role
// master". A *StartLockFileError means the line is gone but the file is
// not.
func ReleaseStartLock(ctx context.Context, h Host) (found bool, err error) {
	return releaseStartLock(ctx, h)
}

// startLockIntact reports whether the managed config holds the agent's
// line for path and the file at path holds startLockContent.
func startLockIntact(l Layout, path string) bool {
	content, _, err := readManagedContent(l)
	if err != nil || !hasStartLockLine(content, path) {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && string(b) == startLockContent
}

// guardStartLock is the start lock's part of GuardTick at now, for any
// role (see above). The caller holds promoteMu.
func (d *Driver) guardStartLock(ctx context.Context, h Host, now time.Time) {
	role := d.pins.Role()
	if role == "" {
		return // the pins cannot be trusted: nothing changes
	}
	// Outside quarantine the state is cleared (a failed removal is retried
	// by the clear itself); only a quarantine's state is ever written again.
	if role != roleQuarantined {
		d.clearStartResult()
		d.startLogUnread.Store(nil)
	} else {
		d.retryStartResult()
	}
	l := h.Layout()
	if role == roleQuarantined {
		d.keepStartLock(ctx, h, now)
		// Whether MySQL answers is what guardQuarantined, run just
		// before, learned from its own login: no greeting probe of our
		// own each round (FR-13 a).
		if !d.qUp {
			d.watchBootFailure(ctx, h, now)
		} else {
			d.bootSince = time.Time{}
			d.setStartLogNone()
		}
		return
	}
	content, _, err := readManagedContent(l)
	if err != nil {
		d.warnStartLock(now, "start lock: managed config unreadable", err)
		return
	}
	if len(agentStartLockPaths(content)) == 0 {
		d.clearStartLockState()
		// A file without its line: a release cut short.
		path, err := StartLockPath(l)
		if err != nil {
			return
		}
		if _, err := os.Lstat(path); err != nil || now.Before(d.startLockNextTry) {
			return
		}
		if _, err := releaseStartLock(ctx, h); err != nil {
			d.startLockNextTry = now.Add(startLockRetry)
			d.warn("start lock file left without its line not removed; tried again in a minute", "file", path, "err", err)
			return
		}
		d.log("start lock file left without its line removed", "file", path)
		return
	}
	if role != roleMaster && !d.readOnlyProvedNow(ctx, h) {
		// The lock goes only while MySQL answers and starts read-only
		// without it.
		d.checkStartLock(ctx, h, now, false)
		return
	}
	if now.Before(d.startLockNextTry) {
		d.checkStartLock(ctx, h, now, false)
		return
	}
	if _, err := releaseStartLock(ctx, h); err != nil {
		d.startLockNextTry = now.Add(startLockRetry)
		d.warn("start lock not released; tried again in a minute", "role", role, "err", err)
		d.checkStartLock(ctx, h, now, true)
		return
	}
	d.startLockNextTry = time.Time{}
	d.log("start lock released", "role", role)
	d.clearStartLockState()
}

// readOnlyProvedNow reports whether MySQL answers and either this agent
// run PERSISTed read_only and super_read_only ON since the quarantine
// (startLockProved) and both are still on (writes opened since, by
// mysql.setReadOnly or a promotion, PERSISTed them off: the proof is
// gone), or performance_schema shows both PERSISTed ON. It only reads.
func (d *Driver) readOnlyProvedNow(ctx context.Context, h Host) bool {
	db, err := h.Open(ctx)
	if err != nil {
		return false
	}
	defer db.Close()
	if d.startLockProved {
		var sro, ro bool
		if err := db.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&sro, &ro); err == nil && NoWrites(ro, sro) {
			return true
		}
	}
	on, err := persistedReadOnlyOn(ctx, db)
	return err == nil && on
}

// persistedReadOnlyOn reports whether performance_schema.persisted_variables
// holds read_only and super_read_only ON: the next start of MySQL is
// read-only whatever init_file it reads.
func persistedReadOnlyOn(ctx context.Context, db *sql.DB) (bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables "+
		"WHERE VARIABLE_NAME IN ('read_only', 'super_read_only')")
	if err != nil {
		return false, fmt.Errorf("baca persisted_variables: %w", err)
	}
	defer rows.Close()
	on := map[string]bool{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return false, err
		}
		on[strings.ToLower(name)] = strings.EqualFold(value, "ON") || value == "1"
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return on["read_only"] && on["super_read_only"], nil
}

// FollowsOrLocked reports whether the MySQL behind db has a replication
// channel configured (a row in SHOW REPLICA STATUS) or holds read_only and
// super_read_only persisted ON: a server that may still follow another
// master. set-role asks before it pins such a server master (R-187). A
// row answers true at once: nothing more is read (not the filters
// replicaStatus reads from performance_schema), so no later failure,
// a timeout or a dropped connection included, can turn a channel already
// seen into "no question".
func FollowsOrLocked(ctx context.Context, db *sql.DB) (bool, error) {
	rows, err := db.QueryContext(ctx, "SHOW REPLICA STATUS")
	if err != nil {
		return false, err
	}
	channel := rows.Next()
	rows.Close()
	if channel {
		return true, nil
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return persistedReadOnlyOn(ctx, db)
}

// keepStartLock writes the start lock again when its line or file is
// missing, or the file's content changed, no sooner than startLockNextTry
// after a failure, and keeps its state for the health reports. The caller
// holds promoteMu.
func (d *Driver) keepStartLock(ctx context.Context, h Host, now time.Time) {
	l := h.Layout()
	path, err := StartLockPath(l)
	if err != nil {
		d.setStartLockState(proto.StartLockState{Reason: err.Error()})
		d.warnStartLock(now, "start lock cannot be placed", err)
		return
	}
	if startLockIntact(l, path) {
		d.checkStartLock(ctx, h, now, false)
		return
	}
	if now.Before(d.startLockNextTry) {
		d.checkStartLock(ctx, h, now, false)
		return
	}
	// A MySQL that failed to start on the missing (or changed) file did
	// so before the file written now: its error log is read from when the
	// managed config was last written instead of from the new file's
	// mtime (FR-4).
	if p, _, err := managedConfigPath(l); err == nil {
		if fi, err := os.Stat(p); err == nil && (d.bootSince.IsZero() || fi.ModTime().Before(d.bootSince)) {
			d.bootSince = fi.ModTime()
		}
	}
	d.lockStart(ctx, h)
	d.startLockCheckedAt = now
	if startLockIntact(l, path) {
		d.startLockNextTry = time.Time{}
		d.log("start lock written again", "file", path)
		return
	}
	d.startLockNextTry = now.Add(startLockRetry)
}

// checkStartLock runs startLockStatus into the state when force, when the
// state is not set, or when the last check is startLockRetry old.
func (d *Driver) checkStartLock(ctx context.Context, h Host, now time.Time, force bool) {
	if !force && d.StartLock() != nil && now.Sub(d.startLockCheckedAt) < startLockRetry && !now.Before(d.startLockCheckedAt) {
		return
	}
	d.setStartLockState(d.durableStartLockStatus(ctx, h))
	d.startLockCheckedAt = now
}

// warnStartLock logs a start lock problem at most once per startLockRetry.
func (d *Driver) warnStartLock(now time.Time, msg string, err error) {
	if !now.Before(d.startLockNextTry) {
		d.startLockNextTry = now.Add(startLockRetry)
		d.warn(msg, "err", err)
	}
}

// watchBootFailure reads the end of MySQL's error log (as the owner of
// its directory, readBootLogTail) while a quarantined server's MySQL does
// not answer, and reports the last line saying mysqld could not open the
// lock file (EventQuarantineStartFailed), when it is not the one last
// reported and stands after a line newer than the lock file, or than
// bootSince when the guard had to write the file again
// (scanBootstrapFailure). A log that no log_error option names, or that
// cannot be found or read, is reported as such (boot_log_report.go),
// whether the lock file is there or not. The caller holds promoteMu.
func (d *Driver) watchBootFailure(ctx context.Context, h Host, now time.Time) {
	l := h.Layout()
	if d.bootLogAt.IsZero() || now.Sub(d.bootLogAt) >= startLockRetry || now.Before(d.bootLogAt) {
		runs, err := readEffectiveOptions(ctx, h)
		if err != nil {
			d.setStartLogUnread("lokasinya tidak diketahui", "opsi MySQL tidak bisa dibaca: "+err.Error())
			return
		}
		// The service account's run, when there is one, is how mysqld
		// starts.
		d.bootLog, d.bootLogAt = runs[len(runs)-1].LogError, now
		d.bootLogNoDir = ""
		// mysqld adds .err to a name without a suffix, "stderr" included.
		if d.bootLog != "" && filepath.Ext(d.bootLog) == "" {
			d.bootLog += ".err"
		}
		if d.bootLog != "" && !filepath.IsAbs(d.bootLog) {
			if l.DataDir == "" {
				d.bootLogNoDir, d.bootLog = d.bootLog, ""
			} else {
				d.bootLog = filepath.Join(l.DataDir, d.bootLog)
			}
		}
	}
	if d.bootLog == "" {
		if d.bootLogNoDir != "" {
			d.setStartLogUnread(d.bootLogNoDir, "datadir MySQL tidak diketahui")
		} else {
			d.setStartLogNotNamed()
		}
		return
	}
	tail, err := readBootLogTail(ctx, h, d.bootLog, func(msg string) { d.warnLimited(msg, "file", d.bootLog) })
	if err != nil {
		d.setStartLogUnread(d.bootLog, bootLogReason(d.bootLog, err))
		if now.Sub(d.bootLogWarnAt) >= startLockRetry || now.Before(d.bootLogWarnAt) {
			d.bootLogWarnAt = now
			d.warn("MySQL error log not read; a failed start is not reported", "file", d.bootLog, "err", err)
		}
		return
	}
	d.setStartLogNone()
	path, err := StartLockPath(l)
	if err != nil {
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	since := fi.ModTime()
	if !d.bootSince.IsZero() && d.bootSince.Before(since) {
		since = d.bootSince
	}
	at, ok := scanBootstrapFailure(tail, path, since)
	if !ok || at.Equal(d.bootFailAt) {
		return
	}
	d.bootFailAt = at
	if d.reportedBootFailure(at) {
		return // reported by an earlier run of this agent
	}
	d.warn("MySQL of the quarantined server failed to start: it could not open the start lock file", "file", path, "at", at)
	kept := d.recordStart(startResult{Result: proto.QuarantineStartFailed, Decided: now, InitFile: path}, false)
	d.enqueue(proto.EventQuarantineStartFailed, proto.QuarantineStartFailedEvent{File: path, At: at, StartID: startID(now)})
	// Remembered only once the start result, which tells the panel after a
	// restart, is on disk.
	if kept {
		d.rememberBootFailure(at)
	}
}

// sendRoundEvents queues what a guard round has for the panel once the
// round's work is done: the quarantine that took effect in the round
// (qNotice). It sends nothing (RunEvents does). The caller holds
// promoteMu.
func (d *Driver) sendRoundEvents() {
	if n := d.qNotice; n != nil {
		d.qNotice = nil
		d.enqueue(proto.EventQuarantined, *n)
	}
}

// oPath is Linux's O_PATH (the same value on amd64 and arm64); package
// syscall does not name it. An O_PATH open resolves the path and gives a
// descriptor without opening the file itself, so no device's open runs.
const oPath = 0x200000

// openLogFile opens for reading the file readTail checked, by the
// /proc/self/fd path of its O_PATH descriptor; tests replace it.
var openLogFile = func(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
}

// readTail is the last n bytes of the regular file at path. The error log
// lives in a directory the mysql user owns and the guard runs as root:
// SA-6, and the path comes from the service account's option files. The
// path is resolved once, with O_PATH|O_NOFOLLOW (a symlink as the last
// part is refused; a device is never opened: arming a watchdog takes an
// open), and only a regular file is then opened for reading, through that
// descriptor (/proc/self/fd), so a directory on the path swapped for a
// symlink afterwards changes nothing. The file opened must be the same
// regular file; any failure, /proc missing included, is unreadable.
func readTail(path string, n int64) ([]byte, error) {
	fd, err := syscall.Open(path, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	pf := os.NewFile(uintptr(fd), path)
	defer pf.Close()
	checked, err := pf.Stat()
	if err != nil {
		return nil, err
	}
	if !checked.Mode().IsRegular() {
		return nil, fmt.Errorf("%s bukan berkas biasa", path)
	}
	f, err := openLogFile("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(checked, fi) {
		return nil, fmt.Errorf("%s bukan berkas biasa", path)
	}
	if off := fi.Size() - n; off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return nil, err
		}
	}
	var b bytes.Buffer
	_, err = io.Copy(&b, io.LimitReader(f, n))
	return b.Bytes(), err
}

// bootstrapFailed is what mysqld logs when it cannot open its init_file.
const bootstrapFailed = "Failed to open the bootstrap file "

// scanBootstrapFailure returns the time of the last line, in the order of
// tail (the end of an error log), that says mysqld failed to open the
// bootstrap file file, counting from the first such line with an RFC 3339
// time after since. Lines follow each other in the order mysqld wrote
// them, so every one after that first line is newer whatever its time
// says: the clock may have been set back.
func scanBootstrapFailure(tail []byte, file string, since time.Time) (time.Time, bool) {
	var last time.Time
	found := false
	for _, ln := range strings.Split(string(tail), "\n") {
		ln = strings.TrimRight(ln, "\r \t")
		i := strings.Index(ln, bootstrapFailed)
		if i < 0 || ln[i+len(bootstrapFailed):] != file {
			continue
		}
		ts, _, _ := strings.Cut(ln, " ")
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil || (!found && !at.After(since)) {
			continue
		}
		last, found = at.UTC(), true
	}
	return last, found
}

// reportQuarantineStart queues EventQuarantineStart for a start of MySQL
// on a quarantined server seen at now: late when a flag was off
// (flagsOff), bypassed when @@init_file (initFile) is not the agent's file
// although that file is older than the running mysqld (uptime seconds,
// give or take mysqlUptimeSlack), else ok.
func (d *Driver) reportQuarantineStart(h Host, now time.Time, flagsOff bool, initFile string, uptime int64) {
	ev := proto.QuarantineStartEvent{Result: proto.QuarantineStartOK, InitFile: initFile, StartID: startID(now)}
	path, err := StartLockPath(h.Layout())
	if err != nil || initFile != path {
		started := now.Add(-time.Duration(uptime+mysqlUptimeSlack) * time.Second)
		if err == nil {
			if fi, serr := os.Stat(path); serr == nil && fi.ModTime().Before(started) {
				ev.Bypassed = true
			}
		}
	}
	switch {
	case flagsOff:
		ev.Result = proto.QuarantineStartLate
	case ev.Bypassed:
		ev.Result = proto.QuarantineStartBypassed
	}
	if ev.Result != proto.QuarantineStartOK {
		d.warn("quarantined server started without the start lock holding", "result", ev.Result, "init_file", initFile)
	}
	d.recordStart(startResult{Result: ev.Result, Decided: now, InitFile: initFile}, ev.Bypassed)
	d.enqueue(proto.EventQuarantineStart, ev)
}

// recordStart keeps the judged start on disk (recordStartResult) before it
// is reported; a failed write is warned and the report is still queued.
// It reports whether the result is on disk.
func (d *Driver) recordStart(r startResult, bypassed bool) bool {
	if err := d.recordStartResult(r, bypassed); err != nil {
		d.warn("start result not kept on disk; the report is still sent", "result", r.Result, "err", err)
		return false
	}
	return true
}

// releaseForPromote releases the start lock a replica still carries
// before it is promoted: read-only is PERSISTed first, always (an earlier
// proof may be stale), so a promote job that fails after the release
// leaves the replica starting read-only without the lock.
func (d *Driver) releaseForPromote(ctx context.Context, h Host) error {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	content, _, err := readManagedContent(h.Layout())
	if err != nil {
		return err
	}
	if len(agentStartLockPaths(content)) == 0 {
		return nil
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return err
	}
	// A put-back of the start lock: the S5 order (spec 6.10), each round
	// bounded at 5 s, the statements confirmed stopped (S2).
	env := d.liftEnv(ctx, d.drvPlace(ctx))
	env.db = db
	err = putBackS5(ctx, env, persistStatements)
	db.Close()
	if err != nil {
		return err
	}
	d.startLockProved = true
	if _, err := releaseStartLock(ctx, h); err != nil {
		return err
	}
	d.log("start lock released for a promotion")
	d.clearStartLockState()
	return nil
}
