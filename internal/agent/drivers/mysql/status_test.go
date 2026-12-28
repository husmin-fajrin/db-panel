package mysql_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func TestStatusAgainstInstance(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ServerID: 4242})
	ctx := context.Background()

	db, err := inst.Host().Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st, err := mysql.Status(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if version, series := instanceVersion(t, inst); st.Version != version || st.Series != series ||
		!strings.HasPrefix(st.Version, st.Series+".") || !st.Tested() {
		t.Errorf("Version = %q, Series = %q, Tested = %v; want %s (%s), tested", st.Version, st.Series, st.Tested(), version, series)
	}
	if st.ServerID != 4242 {
		t.Errorf("ServerID = %d, want 4242", st.ServerID)
	}
	if !st.LogBin || st.GTIDMode != "ON" || !st.EnforceGTID {
		t.Errorf("LogBin=%v GTIDMode=%q EnforceGTID=%v", st.LogBin, st.GTIDMode, st.EnforceGTID)
	}
	if st.Port != inst.Port || st.Socket != inst.Socket || st.BindAddress != "127.0.0.1" {
		t.Errorf("Port=%d Socket=%q BindAddress=%q", st.Port, st.Socket, st.BindAddress)
	}
	if st.BinlogDumpThreads != 0 || st.Replica != nil {
		t.Errorf("BinlogDumpThreads=%d Replica=%+v", st.BinlogDumpThreads, st.Replica)
	}
	if st.ThreadsRunning < 1 {
		t.Errorf("ThreadsRunning=%d", st.ThreadsRunning)
	}
	// mysqld generates its own certificate (auto_generate_certs).
	if !st.TLSAvailable || st.LowerCaseTableNames != 0 || st.CloneState != "" {
		t.Errorf("TLSAvailable=%v LowerCaseTableNames=%d CloneState=%q", st.TLSAvailable, st.LowerCaseTableNames, st.CloneState)
	}

	// A write shows up in gtid_executed; a second later Uptime has advanced.
	time.Sleep(1100 * time.Millisecond)
	raw, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, "CREATE DATABASE status_probe"); err != nil {
		t.Fatal(err)
	}
	st, err = mysql.Status(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.GTIDExecuted, ":1") {
		t.Errorf("GTIDExecuted = %q, want a transaction", st.GTIDExecuted)
	}
	if st.UptimeSec < 1 {
		t.Errorf("UptimeSec = %d", st.UptimeSec)
	}
}

// openRecordingHost is a Host whose Open (the first step before the
// flags are read) notes that it was called.
type openRecordingHost struct {
	mysql.Host
	onOpen func()
}

func (h openRecordingHost) Open(ctx context.Context) (*sql.DB, error) {
	h.onOpen()
	return h.Host.Open(ctx)
}

// TestStatusReadsLockFileBeforeFlagsWithoutWaiting (U16): while the guard's
// round holds promoteMu and the lock file's flock, mysql.status answers
// within its limit, and the lock file is read before the MySQL flags.
func TestStatusReadsLockFileBeforeFlagsWithoutWaiting(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "master", "")
	if err := mustPins(t, dir).WriteLock(mysql.PromoteLock{Candidate: "10.0.0.2:3306", Deadline: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var events []string
	restore := mysql.SetStatusAfterLockRead(func() { events = append(events, "lock") })
	defer restore()
	r := newPinRig(t, openRecordingHost{Host: inst.Host(), onOpen: func() { events = append(events, "flags") }}, dir)

	releaseMu := r.d.HoldPromoteMu()
	defer releaseMu()
	releaseFlock, err := mysql.HoldLockFlock(mustPins(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFlock()

	type answer struct {
		st   proto.MySQLStatus
		took time.Duration
	}
	done := make(chan answer, 1)
	go func() {
		start := time.Now()
		st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
		done <- answer{st, time.Since(start)}
	}()
	select {
	case a := <-done:
		t.Logf("mysql.status answered in %s with promoteMu and the lock flock held; events %v", a.took, events)
		if a.st.PromoteLockStanding == nil || !*a.st.PromoteLockStanding {
			t.Errorf("promote_lock_standing = %v, want true", a.st.PromoteLockStanding)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mysql.status did not answer in 10s while the guard held promoteMu and the lock flock")
	}
	if len(events) != 2 || events[0] != "lock" || events[1] != "flags" {
		t.Errorf("read order %v, want the lock file before the flags", events)
	}
}

// TestStatusPromoteFieldsMatrix: promote_old_source and open_proved for
// every kind of promote record, on a replica pin and on a master pin with
// a promotion record.
func TestStatusPromoteFieldsMatrix(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	now := time.Now()
	const other = "10.0.0.9:3306"
	yes, no := true, false
	cases := []struct {
		name      string
		role      string
		marker    *mysql.Promoting
		garbage   bool // the record's file cannot be parsed
		promoted  *mysql.Promoted
		wantOld   string
		wantProof *bool
	}{
		{name: "replica, no record", role: "replica"},
		{name: "replica, marked", role: "replica", marker: &mysql.Promoting{OldSource: promotingSource, At: now.Add(-48 * time.Hour), Opened: true},
			wantOld: promotingSource, wantProof: &yes},
		{name: "replica, unmarked and young", role: "replica", marker: &mysql.Promoting{OldSource: promotingSource, At: now.Add(-10 * time.Minute)},
			wantOld: promotingSource, wantProof: &yes},
		{name: "replica, unmarked and old", role: "replica", marker: &mysql.Promoting{OldSource: promotingSource, At: now.Add(-3 * time.Hour)},
			wantOld: promotingSource, wantProof: &no},
		{name: "replica, unreadable", role: "replica", garbage: true},
		{name: "replica, promotion record of the same old master does not count", role: "replica",
			marker:   &mysql.Promoting{OldSource: promotingSource, At: now.Add(-3 * time.Hour)},
			promoted: &mysql.Promoted{At: now, Mode: "emergency", OldSource: promotingSource},
			wantOld:  promotingSource, wantProof: &no},
		{name: "master, no record", role: "master"},
		{name: "master, promotion record only", role: "master", promoted: &mysql.Promoted{At: now, Mode: "emergency", OldSource: promotingSource}},
		{name: "master, unmarked and old, same old master promoted", role: "master",
			marker:   &mysql.Promoting{OldSource: promotingSource, At: now.Add(-3 * time.Hour)},
			promoted: &mysql.Promoted{At: now, Mode: "emergency", OldSource: promotingSource},
			wantOld:  promotingSource, wantProof: &yes},
		{name: "master, unmarked and old, another old master promoted", role: "master",
			marker:   &mysql.Promoting{OldSource: promotingSource, At: now.Add(-3 * time.Hour)},
			promoted: &mysql.Promoted{At: now, Mode: "emergency", OldSource: other},
			wantOld:  promotingSource, wantProof: &no},
		{name: "master, marked", role: "master", marker: &mysql.Promoting{OldSource: promotingSource, At: now, Opened: true},
			wantOld: promotingSource, wantProof: &yes},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := pinDir(t, c.role, "")
			p := mustPins(t, dir)
			if c.marker != nil {
				if err := p.WritePromoting(*c.marker); err != nil {
					t.Fatal(err)
				}
			}
			if c.garbage {
				if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.promoted != nil {
				if err := p.WritePromoted(*c.promoted); err != nil {
					t.Fatal(err)
				}
			}
			r := newPinRig(t, inst.Host(), dir)
			st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
			if st.PromoteOldSource != c.wantOld {
				t.Errorf("promote_old_source = %q, want %q", st.PromoteOldSource, c.wantOld)
			}
			switch {
			case c.wantProof == nil && st.OpenProved != nil:
				t.Errorf("open_proved = %v, want not reported", *st.OpenProved)
			case c.wantProof != nil && (st.OpenProved == nil || *st.OpenProved != *c.wantProof):
				t.Errorf("open_proved = %v, want %v", st.OpenProved, *c.wantProof)
			}
		})
	}
}

// TestStatusLockStanding: promote_lock_standing is false without a lock
// file, true for a candidate's lock and for the local CLI's, and not
// reported when the file cannot be read.
func TestStatusLockStanding(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "master", "")
	p := mustPins(t, dir)
	r := newPinRig(t, inst.Host(), dir)
	standing := func() *bool {
		t.Helper()
		return decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil)).PromoteLockStanding
	}
	if v := standing(); v == nil || *v {
		t.Errorf("no lock file: %v, want false", v)
	}
	for _, cand := range []string{"10.0.0.2:3306", mysql.CLILockCandidate} {
		if err := p.WriteLock(mysql.PromoteLock{Candidate: cand, Deadline: time.Now().Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if v := standing(); v == nil || !*v {
			t.Errorf("lock of %q: %v, want true", cand, v)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, mysql.LockFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v := standing(); v != nil {
		t.Errorf("unreadable lock file: %v, want not reported", *v)
	}
}
