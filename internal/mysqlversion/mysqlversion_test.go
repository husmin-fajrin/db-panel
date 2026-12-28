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
