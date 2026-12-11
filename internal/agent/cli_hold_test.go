package agent

import (
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// stubHold replaces holdSignals with one that reports whether its hold is
// on (started and not yet stopped).
func stubHold(t *testing.T) (held func() bool) {
	t.Helper()
	on := false
	old := holdSignals
	holdSignals = func() (func(), func()) {
		return func() { on = true }, func() { on = false }
	}
	t.Cleanup(func() { holdSignals = old })
	return func() bool { return on }
}

// lazyHost is a Host whose Open gives a pool that never connects until it
// is used; nothing in these tests uses it.
type lazyHost struct{ mysql.Host }

func (lazyHost) Open(context.Context) (*sql.DB, error) {
	return sql.Open("mysql", "root@unix(/nonexistent/mysql.sock)/")
}

// TestCLIDBHoldsSignalsDuringStep (C8-M2): lock-master's and
// unlock-master's MySQL steps (cliDB) run with SIGINT, SIGTERM and SIGHUP
// held, so that a dropped SSH session never ends a lift half done; the hold
// ends with the step.
func TestCLIDBHoldsSignalsDuringStep(t *testing.T) {
	held := stubHold(t)
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return lazyHost{}, nil }
	t.Cleanup(func() { cliMySQLHost = old })
	during := false
	if err := cliDB(t.TempDir(), func(context.Context, *sql.DB) error {
		during = held()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !during || held() {
		t.Errorf("hold during the step %v, after %v; want true, false", during, held())
	}
}

// TestCLIResetMarkerHoldsSignals (C8-out3): set-role's marker reset runs
// with the signals held, and the hold ends with it.
func TestCLIResetMarkerHoldsSignals(t *testing.T) {
	held := stubHold(t)
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return lazyHost{}, nil }
	t.Cleanup(func() { cliMySQLHost = old })
	oldStep := resetMarkerStep
	during := false
	resetMarkerStep = func(context.Context, mysql.Host, *mysql.Pins, string) error {
		during = held()
		return nil
	}
	t.Cleanup(func() { resetMarkerStep = oldStep })
	p, err := mysql.LoadPins(filepath.Join(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cliResetMarker(t.TempDir(), p, io.Discard); !ok {
		t.Fatal("cliResetMarker not ok")
	}
	if !during || held() {
		t.Errorf("hold during the step %v, after %v; want true, false", during, held())
	}
}
