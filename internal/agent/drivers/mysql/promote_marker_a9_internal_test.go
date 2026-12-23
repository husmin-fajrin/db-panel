package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	drv "github.com/go-sql-driver/mysql"
)

// Ruling R288, A9: what counts as an answer of the server, and when a marker
// write is proven to have set no grant of its name.

func TestServerAnswerOnly(t *testing.T) {
	answer := &drv.MySQLError{Number: 1227, Message: "Access denied"}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"an error packet", answer, true},
		{"an error packet wrapped", fmt.Errorf("SET SESSION sql_log_bin=0: %w", answer), true},
		{"two error packets joined", errors.Join(answer, fmt.Errorf("put-back: %w", answer)), true},
		{"an error packet joined with a lost connection", errors.Join(answer, driver.ErrBadConn), false},
		{"an empty join", errors.Join(), false},
		{"a stopped statement whose cause is an error packet", &stoppedError{err: answer}, false},
		{"a stopped statement wrapped", fmt.Errorf("tulis: %w", &stoppedError{err: context.DeadlineExceeded}), false},
		{"a context's end", fmt.Errorf("x: %w", context.Canceled), false},
		{"a lost connection", drv.ErrInvalidConn, false},
		{"bad connection", driver.ErrBadConn, false},
		{"text only", fmt.Errorf("SET SESSION sql_log_bin=0: %v", answer), false},
		{"no account", errNoReplAccount{}, false},
	}
	for _, c := range cases {
		if got := serverAnswerOnly(c.err); got != c.want {
			t.Errorf("%s: serverAnswerOnly = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMarkerTraceUnwritten(t *testing.T) {
	answer := fmt.Errorf("tulis tanda kunci: %w", &drv.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"})
	lost := fmt.Errorf("tulis tanda kunci: %w", driver.ErrBadConn)
	trace := func(ends ...error) *markerTrace {
		tr := &markerTrace{}
		for _, e := range ends {
			tr.grantEnded(e)
		}
		return tr
	}
	cases := []struct {
		name string
		tr   *markerTrace
		err  error
		want bool
	}{
		{"no error", trace(), nil, false},
		{"answered before any GRANT", trace(), answer, true},
		{"lost before any GRANT", trace(), lost, true},
		{"the first GRANT interrupted (1317)", trace(&drv.MySQLError{Number: 1317}), answer, false},
		{"the first GRANT ended by a shutdown (1053)", trace(fmt.Errorf("x: %w", &drv.MySQLError{Number: 1053})), answer, false},
		{"the first GRANT answered", trace(answer), answer, true},
		{"the first GRANT lost", trace(lost), lost, false},
		{"the first GRANT stopped", trace(&stoppedError{err: context.DeadlineExceeded}), answer, false},
		{"the first GRANT succeeded, the second answered", trace(nil, answer), answer, false},
		{"the GRANT succeeded, a later statement answered", trace(nil), answer, false},
	}
	for _, c := range cases {
		if got := c.tr.unwritten(c.err); got != c.want {
			t.Errorf("%s: unwritten = %v, want %v", c.name, got, c.want)
		}
	}
	var nilTrace *markerTrace
	nilTrace.grantEnded(answer) // a nil trace records nothing and does not panic
	if !markerProvenUnwritten(fmt.Errorf("x: %w", &markerUnwrittenError{err: answer})) || markerProvenUnwritten(answer) {
		t.Error("markerProvenUnwritten does not follow the wrapper")
	}
}

// A server with no dbpanel_repl account has no marker: every caller that
// writes dbp-nobody compares the error itself, so it is never wrapped (a
// wrapped one made lock-master warn of a marker that cannot exist, and
// unlock-master refuse); it still proves that no GRANT was sent.
func TestNoReplAccountStaysItself(t *testing.T) {
	err := (&markerTrace{}).proven(errNoReplAccount{})
	if _, ok := err.(errNoReplAccount); !ok {
		t.Errorf("markPromoteOpt returns %T for a server without the account, want errNoReplAccount", err)
	}
	if !markerProvenUnwritten(err) || !markerProvenUnwritten(fmt.Errorf("x: %w", err)) {
		t.Error("no account does not prove that no GRANT was sent")
	}
	if err := writeNobodyFirstWith(t, err); err != nil {
		t.Errorf("writeNobodyFirst on a server without the account = %v, want nil", err)
	}
}

func writeNobodyFirstWith(t *testing.T, err error) error {
	old := markPromoteFn
	t.Cleanup(func() { markPromoteFn = old })
	markPromoteFn = func(context.Context, *sql.DB, *liftGate, string, func(string, string, ...any), bool) error {
		return err
	}
	return writeNobodyFirst(context.Background(), nil, nil, nil, false)
}

// A candidate named in capitals by the lock file is one with the lower-case
// server_uuid of the note and the armed record.
func TestEvidenceUUIDsFoldsCase(t *testing.T) {
	const u = "3e11fa4771ca11e19e33c80aa9429562"
	got := evidenceUUIDs(LeftoverNote{UUIDs: []string{u}}, Armed{}, "3E11FA47-71CA-11E1-9E33-C80AA9429562")
	if len(got) != 1 || got[0] != u {
		t.Errorf("evidenceUUIDs = %q, want %q once", got, u)
	}
}
