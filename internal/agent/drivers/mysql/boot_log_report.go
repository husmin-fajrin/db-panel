package mysql

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The report of an error log that cannot be read (R-122): without the log a
// start of MySQL that failed on the start lock cannot be seen, so the
// health report says so instead of saying nothing. The report is a state:
// it stands while the log cannot be watched, the panel is told at once when
// it changes, and it goes once the log is read or MySQL answers. It never
// changes a lock, a quarantine or a start.

// textStartLogUnread is P932: the log's path and why it cannot be read.
const textStartLogUnread = "Log error MySQL tidak terbaca: %s (%s). Agent belum berhasil masuk ke MySQL di server ini, " +
	"dan dari log itu tidak bisa dipastikan apakah MySQL gagal menyala. Periksa MySQL dan berkas log itu di server ini."

// textStartLogNotNamed is P936: no option the agent reads names a log file.
const textStartLogNotNamed = "Agent tidak bisa memantau kegagalan menyala MySQL di server ini: pengaturan MySQL yang dibaca agent " +
	"tidak menyebut nama berkas log error (log_error), misalnya karena MySQL menulis log ke stderr atau journal. " +
	"Agent belum berhasil masuk ke MySQL di server ini, dan tidak bisa memastikan apakah MySQL gagal menyala. " +
	"Periksa MySQL di server ini."

const (
	maxLogReportPath   = 500
	maxLogReportReason = 300
)

// setStartLogUnread records that the log at path cannot be read because of
// reason.
func (d *Driver) setStartLogUnread(path, reason string) {
	s := fmt.Sprintf(textStartLogUnread, reportText(path, maxLogReportPath), reportText(reason, maxLogReportReason))
	d.startLogUnread.Store(&s)
}

// setStartLogNotNamed records that no log file is named.
func (d *Driver) setStartLogNotNamed() {
	s := textStartLogNotNamed
	d.startLogUnread.Store(&s)
}

// setStartLogNone records that there is nothing to report: the log was
// read, or MySQL answers.
func (d *Driver) setStartLogNone() { d.startLogUnread.Store(new(string)) }

// startLogUnreadNow is the report for the health snapshot ("" when none)
// and whether this agent run has judged the log at all.
func (d *Driver) startLogUnreadNow() (string, bool) {
	if s := d.startLogUnread.Load(); s != nil {
		return *s, true
	}
	return "", false
}

// reportText is s as valid UTF-8 without control and format characters,
// cut to at most max bytes on a rune boundary.
func reportText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= max {
		return s
	}
	n := max - len("…")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// bootLogReason words why reading the log at path failed with err. It looks
// at the path only with Lstat, which neither follows nor opens it.
func bootLogReason(path string, err error) string {
	fi, lerr := os.Lstat(path)
	switch {
	case errors.Is(lerr, os.ErrNotExist):
		return "berkasnya tidak ada"
	case lerr == nil && fi.Mode()&os.ModeSymlink != 0:
		return "berkasnya symlink dan tidak bisa dibaca agent"
	case lerr == nil && !fi.Mode().IsRegular():
		return "bukan berkas biasa"
	case errors.Is(err, os.ErrPermission):
		return "izin ditolak"
	}
	// The path error of an open through /proc/self/fd names a descriptor
	// number that changes from round to round.
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// bootFailureName is the file, beside the start result, that remembers the
// failed start last reported (R-123), so that the next run of the agent
// does not report the same log line again.
const bootFailureName = "boot-failure"

// bootFailureRecord is that file: the time of the log line.
type bootFailureRecord struct {
	At time.Time `json:"at"`
}

func (d *Driver) bootFailurePath() string {
	return filepath.Join(filepath.Dir(d.startResultPath()), bootFailureName)
}

// reportedBootFailure reports whether the failure logged at at is the one
// remembered. A file that cannot be read or is corrupt counts as nothing
// remembered: that errs toward reporting a failure twice, never toward
// silence. Only the very same time matches. at is the time of the last
// matching line in the log (scanBootstrapFailure), so a failure written
// after the remembered one is found even when the clock was set back.
func (d *Driver) reportedBootFailure(at time.Time) bool {
	var r bootFailureRecord
	ok, err := readJSON(d.bootFailurePath(), &r)
	if err != nil {
		d.warn("last reported start failure not read; it may be reported again", "file", d.bootFailurePath(), "err", err)
		return false
	}
	return ok && r.At.Equal(at)
}

// rememberBootFailure keeps at; a failed write is warned only.
func (d *Driver) rememberBootFailure(at time.Time) {
	path := d.bootFailurePath()
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = writeJSON(path, bootFailureRecord{At: at})
	}
	if err != nil {
		d.warn("reported start failure not kept on disk; it may be reported again after a restart", "file", path, "err", err)
	}
}
