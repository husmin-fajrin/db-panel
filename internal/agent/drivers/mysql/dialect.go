package mysql

import (
	"errors"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
)

// ErrUnsupported is returned by ParseVersion for anything but Oracle MySQL
// 8.0.26 or later.
var ErrUnsupported = errors.New("versi MySQL tidak didukung (butuh Oracle MySQL 8.0.26 ke atas)")

// Dialect is a parsed server version and the SQL that differs between series.
type Dialect struct {
	Version             string
	Major, Minor, Patch int
	Series              string // the release line "<major>.<minor>"
}

// ParseVersion parses @@version, e.g. "8.0.46-0ubuntu0.24.04.4".
func ParseVersion(v string) (Dialect, error) {
	major, minor, patch, ok := mysqlversion.Parse(v)
	if !ok {
		return Dialect{}, ErrUnsupported
	}
	return Dialect{Version: v, Major: major, Minor: minor, Patch: patch, Series: mysqlversion.Series(v)}, nil
}

// ResetBinaryLogs is the statement that clears binary logs and GTID history:
// RESET MASTER was replaced in 8.2 and removed in 8.4.
func (d Dialect) ResetBinaryLogs() string {
	if d.Major == 8 && d.Minor < 2 {
		return "RESET MASTER"
	}
	return "RESET BINARY LOGS AND GTIDS"
}

// CloneNeedsExactPatch reports whether CLONE requires donor and recipient to
// run the same patch release: true before 8.0.37, which only requires the
// same series.
func (d Dialect) CloneNeedsExactPatch() bool {
	return d.Major == 8 && d.Minor == 0 && d.Patch < 37
}

// SameSeries reports whether d and o can replicate and clone between each
// other: only within one release line (8.0/8.0, 9.7/9.7; 9.0 and 9.7 differ).
func (d Dialect) SameSeries(o Dialect) bool { return d.Series != "" && d.Series == o.Series }
