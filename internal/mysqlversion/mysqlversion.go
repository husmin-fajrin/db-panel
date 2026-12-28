// Package mysqlversion reads MySQL version strings for both the agent and
// the panel: which release series a server belongs to and whether that
// series is one dbpanel is tested with.
package mysqlversion

import (
	"slices"
	"strconv"
	"strings"
)

// TestedSeries are the release series dbpanel is tested with (8.0.46 and
// 9.7.4). Every other version is untested.
var TestedSeries = []string{"8.0", "9.7"}

// Parse splits @@version, e.g. "8.0.46-0ubuntu0.24.04.4". ok is false for
// MariaDB, for anything below 8.0.26 and for a string that does not parse.
func Parse(version string) (major, minor, patch int, ok bool) {
	if strings.Contains(strings.ToLower(version), "mariadb") {
		return 0, 0, 0, false
	}
	num, _, _ := strings.Cut(version, "-")
	parts := strings.Split(num, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	var n [3]int
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return 0, 0, 0, false
		}
		n[i] = x
	}
	if n[0] < 8 || n[0] == 8 && n[1] == 0 && n[2] < 26 {
		return 0, 0, 0, false
	}
	return n[0], n[1], n[2], true
}

// Series is the release line "<major>.<minor>" of version, "" when Parse
// refuses it. Replication and CLONE are offered only within one series.
func Series(version string) string {
	major, minor, _, ok := Parse(version)
	if !ok {
		return ""
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor)
}

// IsTested reports whether version belongs to a tested series; a version
// that does not parse is not tested.
func IsTested(version string) bool { return slices.Contains(TestedSeries, Series(version)) }

// NeedsNotice reports whether the operator has to be told that a server's
// version is untested: tested is what the server's agent reported (false
// when it reported nothing). A version that Parse refuses (MariaDB, below
// 8.0.26) is not "untested": the panel cannot use it and says so where it
// refuses it. An unreadable version is never tested.
func NeedsNotice(version string, tested bool) bool {
	if tested {
		return false
	}
	if version == "" {
		return true
	}
	_, _, _, ok := Parse(version)
	return ok
}

// ConsentNeeded reports whether connecting a server needs the operator's
// consent to its version. tested is the agent's answer, nil when it gave
// none: then only a series that is not tested is known to be untested. A
// fork needs none: the panel refuses to replicate it, so there is nothing
// to decide.
func ConsentNeeded(version string, tested *bool, fork bool) bool {
	if fork || !NeedsNotice(version, tested != nil && *tested) {
		return false
	}
	return tested != nil || version != "" && !IsTested(version)
}

// SameRelease reports whether two version strings name the same release
// number; what follows a "-" is the packaging.
func SameRelease(a, b string) bool {
	a, _, _ = strings.Cut(a, "-")
	b, _, _ = strings.Cut(b, "-")
	return a == b
}

// TestedText names the tested series in a sentence: "8.0 dan 9.7".
func TestedText() string { return strings.Join(TestedSeries, " dan ") }
