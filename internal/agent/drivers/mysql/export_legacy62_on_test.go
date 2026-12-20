//go:build legacy62test

package mysql

import "testing"

// With the tag legacy62test the switch is a variable the legacy rigs set.

const legacy62Tagged = true

// Legacy62Enabled says whether the build has the tag legacy62test.
func Legacy62Enabled() bool { return legacy62Tagged }

func setLegacyFirstOpening(on bool) (old bool) {
	old = legacyFirstOpening
	legacyFirstOpening = on
	return old
}

// defaultMarkerServed is unused with the tag (the legacy first opening is on).
type noFlag struct{}

func (noFlag) Store(bool) {}
func (noFlag) Load() bool { return false }

var defaultMarkerServed noFlag

// NeedLegacy62 is satisfied: the tag is set.
func NeedLegacy62(t testing.TB) { t.Helper() }

// SkipIfLegacyRefused never skips with the tag.
func SkipIfLegacyRefused(testing.TB, string) {}
