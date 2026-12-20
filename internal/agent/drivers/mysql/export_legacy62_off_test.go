//go:build !legacy62test

package mysql

import (
	"strings"
	"sync/atomic"
	"testing"
)

// Without the tag legacy62test the first opening never takes a 62-character
// marker, and the tests that run on the fake old masters' 62-character default
// marker skip (NeedLegacy62, SkipIfLegacyRefused).

const legacy62Tagged = false

// Legacy62Enabled says whether the build has the tag legacy62test.
func Legacy62Enabled() bool { return legacy62Tagged }

// setLegacyFirstOpening is a no-op: the switch is a constant here.
func setLegacyFirstOpening(bool) (old bool) { return false }

// defaultMarkerServed is set while the fake default marker (SetDefaultMarker)
// stood in for a marker the old master did not have.
var defaultMarkerServed atomic.Bool

// NeedLegacy62 skips a test that runs on the 62-character first opening.
func NeedLegacy62(t testing.TB) {
	t.Helper()
	t.Skip("runs on the 62-character first opening: run with -tags legacy62test")
}

// SkipIfLegacyRefused skips the test when a promote it ran was refused by P408:
// the rig's old master serves the fake default marker (SetDefaultMarker), which
// has the 62-character form, so the rig is a legacy rig. A P408 on a real -u
// marker fails the test.
func SkipIfLegacyRefused(t testing.TB, errText string) {
	t.Helper()
	if defaultMarkerServed.Load() && strings.Contains(errText, "memakai tanda kunci promote versi lama") {
		t.Skip("the rig's fake old master has the 62-character marker: run with -tags legacy62test")
	}
}
