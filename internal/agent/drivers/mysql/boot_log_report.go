package mysql

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The report of an error log that cannot be read (R-122): without the log a
// start of MySQL that failed on the start lock cannot be seen, so the
// health report says so instead of saying nothing. The report is a state:
// it stands while the log cannot be read, the panel is told at once when it
// changes, and it goes once the log is read or MySQL answers. It never
// changes a lock, a quarantine or a start.

// textStartLogUnread is P932: the log's path and why it cannot be read.
const textStartLogUnread = "Log error MySQL tidak terbaca: %s (%s). Agent belum berhasil masuk ke MySQL di server ini, " +
	"dan dari log itu tidak bisa dipastikan apakah MySQL gagal menyala. Periksa MySQL dan berkas log itu di server ini."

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

// startLogUnreadNow is the report for the health snapshot, "" when none.
func (d *Driver) startLogUnreadNow() string {
	if s := d.startLogUnread.Load(); s != nil {
		return *s
	}
	return ""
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
