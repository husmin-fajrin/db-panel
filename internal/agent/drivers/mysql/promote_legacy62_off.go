//go:build !legacy62test

package mysql

// legacyFirstOpening is false in every build without the tag legacy62test: the
// first opening of a candidate never takes the 62-character marker (P408). It
// is a constant, so that nothing can assign it.
const legacyFirstOpening = false
