package mysqlversion_test

import (
	"slices"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
)

func TestSeriesAndTested(t *testing.T) {
	for _, tc := range []struct {
		version, series string
		tested          bool
	}{
		{"8.0.26", "8.0", true},
		{"8.0.36-log", "8.0", true},
		{"8.0.46-0ubuntu0.24.04.4", "8.0", true},
		{"8.4.3", "8.4", false},
		{"9.0.1", "9.0", false},
		{"9.6.0", "9.6", false},
		{"9.7.0", "9.7", true},
		{"9.7.4", "9.7", true},
		{"26.10.0", "26.10", false},
		{"8.0.25", "", false},
		{"5.7.44-log", "", false},
		{"10.11.6-MariaDB-0ubuntu0.24.04.1", "", false},
		{"9.7", "", false},
		{"9.7.x", "", false},
		{"garbage", "", false},
		{"", "", false},
	} {
		if got := mysqlversion.Series(tc.version); got != tc.series {
			t.Errorf("Series(%q) = %q, want %q", tc.version, got, tc.series)
		}
		if got := mysqlversion.IsTested(tc.version); got != tc.tested {
			t.Errorf("IsTested(%q) = %v, want %v", tc.version, got, tc.tested)
		}
	}
	if !slices.Equal(mysqlversion.TestedSeries, []string{"8.0", "9.7"}) {
		t.Errorf("TestedSeries = %q", mysqlversion.TestedSeries)
	}
}

// TestNeedsNotice: the notice is for a version the panel can use and the
// agent does not report as tested, whatever the string looks like.
func TestNeedsNotice(t *testing.T) {
	for _, c := range []struct {
		version string
		tested  bool
		want    bool
	}{
		{"8.0.46", true, false},
		{"8.0.46", false, true}, // a fork, or an agent that does not say
		{"8.4.3", false, true},
		{"", false, true}, // unreadable is never tested
		{"10.11.6-MariaDB", false, false},
		{"8.0.20", false, false}, // below the lower bound: refused elsewhere
		{"5.7.44", false, false},
	} {
		if got := mysqlversion.NeedsNotice(c.version, c.tested); got != c.want {
			t.Errorf("NeedsNotice(%q, %v) = %v, want %v", c.version, c.tested, got, c.want)
		}
	}
	if !mysqlversion.SameRelease("8.4.3", "8.4.3-log") || mysqlversion.SameRelease("8.4.3", "8.4.4") || mysqlversion.SameRelease("9.7.4", "9.1.4") {
		t.Error("SameRelease does not compare the release number")
	}
	if got := mysqlversion.TestedText(); got != "8.0 dan 9.7" {
		t.Errorf("TestedText() = %q", got)
	}
}
