package agent

import (
	"context"
	"database/sql"
	"errors"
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

// TestCLIResetMarkerFailedWritesRoleRecordOverLoadRecord (W6 m-2): set-role's
// own marker step failed. A load's record that already stands is replaced by
// a set-role record, so the agent's retry writes dbp-nobody over an absent
// marker too; a set-role record that stands is kept as it is, and with no
// record one is written.
func TestCLIResetMarkerFailedWritesRoleRecordOverLoadRecord(t *testing.T) {
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return lazyHost{}, nil }
	t.Cleanup(func() { cliMySQLHost = old })
	oldStep := resetMarkerStep
	resetMarkerStep = func(context.Context, mysql.Host, *mysql.Pins, string) error { return errors.New("boom") }
	t.Cleanup(func() { resetMarkerStep = oldStep })
	for _, c := range []struct {
		name  string
		setup func(*mysql.Pins) (string, error)
		same  bool // the record written before must stay
	}{
		{"no record", func(*mysql.Pins) (string, error) { return "", nil }, false},
		{"load record", func(p *mysql.Pins) (string, error) { return p.SetLoadMarkerPending() }, false},
		{"set-role record", func(p *mysql.Pins) (string, error) { return p.SetRoleMarkerPending() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := mysql.LoadPins(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			before, err := c.setup(p)
			if err != nil {
				t.Fatal(err)
			}
			warn, ok := cliResetMarker(t.TempDir(), p, io.Discard)
			if !ok || warn == "" {
				t.Fatalf("ok %v, warn %q; want ok with the P343 warning", ok, warn)
			}
			gen, pending, rerr := p.LoadMarkerPending()
			if !pending || rerr != nil || !mysql.IsRoleMarkerRecord(gen) {
				t.Fatalf("record %q pending %v err %v; want a set-role record", gen, pending, rerr)
			}
			if c.same && gen != before {
				t.Errorf("a set-role record that stood was replaced: %q -> %q", before, gen)
			}
		})
	}
}
