package agentapi

import (
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/ca"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// ShellQuote exposes shellQuote to the external tests.
var ShellQuote = shellQuote

// SetReadTimeout changes the agent listener's ReadTimeout for listeners
// started afterwards and returns a func restoring it. Not for parallel tests.
func SetReadTimeout(d time.Duration) (restore func()) {
	old := readTimeout
	readTimeout = d
	return func() { readTimeout = old }
}

// SetPeekPairTokenErr makes the pairing handler's token peek fail with
// err (nil restores it) and returns a func restoring it.
func SetPeekPairTokenErr(err error) (restore func()) {
	old := peekPairToken
	peekPairToken = func(*store.Store, string, time.Time) (store.PairToken, error) { return store.PairToken{}, err }
	return func() { peekPairToken = old }
}

// SetIssueAgentCert replaces the pairing handler's certificate signing with
// f and returns a func restoring it. Not for parallel tests.
func SetIssueAgentCert(f func(c *ca.CA, csrPEM []byte, serverID int64) ([]byte, string, error)) (restore func()) {
	old := issueAgentCert
	issueAgentCert = f
	return func() { issueAgentCert = old }
}

// SetPairGetServer replaces the pairing handler's read of the server.
func SetPairGetServer(f func(*store.Store, int64) (store.Server, error)) (restore func()) {
	old := pairGetServer
	pairGetServer = f
	return func() { pairGetServer = old }
}

// SetPairRecord replaces the pairing handler's spend-and-record step.
func SetPairRecord(f func(st *store.Store, token string, now time.Time, serverID int64, serial, address string) (store.PairToken, error)) (restore func()) {
	old := pairRecord
	pairRecord = f
	return func() { pairRecord = old }
}

// RealIssueAgentCert is the signing the handler uses without a seam.
func RealIssueAgentCert(c *ca.CA, csrPEM []byte, serverID int64) ([]byte, string, error) {
	return c.IssueAgentCert(csrPEM, serverID)
}

// SetAgentIPErr makes recording a connected agent's address fail with err
// and returns a func restoring it. Not for parallel tests.
func SetAgentIPErr(err error) (restore func()) {
	old := setAgentIP
	setAgentIP = func(*store.Store, int64, string, string) error { return err }
	return func() { setAgentIP = old }
}

// BeforeSetAgentIP runs f just before the connected agent's address is
// recorded, after its certificate was checked, and returns a func restoring
// the write. Not for parallel tests.
func BeforeSetAgentIP(f func()) (restore func()) {
	old := setAgentIP
	setAgentIP = func(st *store.Store, serverID int64, certSerial, ip string) error {
		f()
		return old(st, serverID, certSerial, ip)
	}
	return func() { setAgentIP = old }
}
