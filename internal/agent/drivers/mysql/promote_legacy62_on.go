//go:build legacy62test

package mysql

// legacyFirstOpening lets the first opening take a 62-character marker. It is a
// variable only under the build tag legacy62test, which is for the tests of the
// candidate rigs that still run on the 62-character default marker; no
// production build has this file.
var legacyFirstOpening = false
