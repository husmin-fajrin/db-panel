package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
)

// openedRig is a fake server, an environment judged on pin files of role,
// and a put-back record in its lift lock file.
type openedRig struct {
	f    *liftFake
	env  liftEnv
	pins *Pins
	dir  string
}

func newOpenedRig(t *testing.T, role string, ro, sro bool) *openedRig {
	t.Helper()
	shortRounds(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "role"), []byte(role+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &openedRig{f: newLiftFake(ro, sro), pins: p, dir: dir}
	r.env, _ = liftEnvFake(t, r.f, placeOrdinary)
	r.env.background = true
	r.env.skipWhenOn = true
	r.env.openedSince = openedJudgeOf(p)
	return r
}

// leaveRecord writes a put-back record as an earlier lift left it.
func (r *openedRig) leaveRecord(t *testing.T) {
	t.Helper()
	g := r.env.gate
	lf, err := g.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	g.lock = lf
	if err := g.setPutBackPending(liftMarker, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (r *openedRig) record(t *testing.T) bool {
	t.Helper()
	rec, err := readPutBackPending(r.env.gate.path)
	if err != nil {
		t.Fatal(err)
	}
	return rec != nil
}

const openedUUID = "3e11fa4771ca11e19e33c80aa9429562"

// TestPutBackRoundOnOpenedServer: read_only OFF means the server was opened
// after the lift. Nothing is sent to it, whatever stands beside it; the
// record goes only when nothing asks for a read-only server.
func TestPutBackRoundOnOpenedServer(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, role string
		ro         bool
		stand      func(t *testing.T, r *openedRig)
		wantSend   bool
		wantRecord bool
	}{
		{name: "opened master", role: "master"},
		{name: "opened unassigned server", role: "unassigned"},
		{name: "master still read-only", role: "master", ro: true, wantSend: true},
		{name: "quarantined", role: "quarantined", wantSend: true},
		{name: "a note stands", role: "master", wantRecord: true, stand: func(t *testing.T, r *openedRig) {
			if err := r.pins.appendLeftoverNote(openedUUID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an armed entry stands", role: "master", wantRecord: true, stand: func(t *testing.T, r *openedRig) {
			if err := r.pins.arm(ArmedEntry{Nonce: "00112233aabbccdd", UUID: openedUUID, At: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a lock file that cannot be read", role: "master", wantRecord: true, stand: func(t *testing.T, r *openedRig) {
			if err := os.Mkdir(filepath.Join(r.dir, LockFile), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOpenedRig(t, tc.role, tc.ro, false)
			if tc.stand != nil {
				tc.stand(t, r)
			}
			r.leaveRecord(t)
			err, continuing := r.env.gate.putBack(ctx, r.env, liftMarker, putBackStatements)
			if err != nil || continuing {
				t.Fatalf("put-back = %v, continuing %v", err, continuing)
			}
			if sent := r.f.count("super_read_only = ON") > 0; sent != tc.wantSend {
				t.Errorf("put-back sent = %v, want %v: %q", sent, tc.wantSend, r.f.stmts())
			}
			if !tc.wantSend && (r.f.ro || r.f.sro || r.f.count("KILL") > 0) {
				t.Errorf("opened server touched: %q", r.f.stmts())
			}
			if got := r.record(t); got != tc.wantRecord {
				t.Errorf("record left = %v, want %v", got, tc.wantRecord)
			}
		})
	}
}

// TestPutBackRoundUnreadable: what cannot be read is never "opened" and
// never "read-only": the round sends nothing, fails, and the record stays.
func TestPutBackRoundUnreadable(t *testing.T) {
	r := newOpenedRig(t, "master", false, false)
	r.env.background = false
	maxPutBackRounds = 2
	r.env.openedSince = func() (bool, bool, error) { return false, false, errors.New("pins unreadable") }
	r.leaveRecord(t)
	if err, _ := r.env.gate.putBack(context.Background(), r.env, liftMarker, putBackStatements); err == nil {
		t.Error("a put-back that could not be judged was reported done")
	}
	if r.f.count("super_read_only = ON") != 0 {
		t.Errorf("sent on an unreadable role: %q", r.f.stmts())
	}
	if !r.record(t) {
		t.Error("record removed on an unreadable role")
	}
}

// TestBackgroundPutBackEndsWhenOpened: a master opened while the background
// rounds go on stays open after the blocker ends; the lift lock is let go
// and the record removed.
func TestBackgroundPutBackEndsWhenOpened(t *testing.T) {
	r := newOpenedRig(t, "master", true, true)
	r.env.openDB = func(context.Context) (*sql.DB, error) { return sql.OpenDB(liftFakeConnector{r.f}), nil }
	err := liftedWrite(context.Background(), r.env, liftMarker, func(context.Context, *sql.Conn) error {
		r.f.add(&fakeSess{id: 811, writer: true, blocks: true, command: "Sleep", user: "root", host: "localhost"})
		return nil
	})
	if _, pending := IsPutBackPending(err); !pending {
		t.Fatalf("err = %v, want P425", err)
	}
	r.f.mu.Lock()
	r.f.ro, r.f.sro = false, false
	r.f.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		release, free, _ := r.env.gate.tryGuard()
		release()
		if free {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rounds go on on an opened server")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.f.mu.Lock()
	delete(r.f.sessions, 811)
	r.f.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	if r.f.ro || r.f.sro {
		t.Error("the opened master was made read-only again")
	}
	if rec, err := readPutBackPending(r.env.gate.path); err != nil || rec != nil {
		t.Errorf("record = %+v, %v, want none", rec, err)
	}
}

// TestOpenWritesEndsQueuedPutBack: an opening ends a put-back that waits on
// the server, by its registered connection id, and opens again when it had
// landed first.
func TestOpenWritesEndsQueuedPutBack(t *testing.T) {
	f := newLiftFake(true, false)
	db := sql.OpenDB(liftFakeConnector{f})
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	f.add(&fakeSess{id: 821, blocks: true, command: "Sleep", user: "root", host: "localhost"})
	sent := make(chan error, 1)
	go func() {
		c, err := db.Conn(ctx)
		if err == nil {
			err = boundedExec(ctx, c, nil, putBackStatements[0], 100*time.Second, nil)
			c.Close()
		}
		sent <- err
	}()
	for end := time.Now().Add(5 * time.Second); f.first(putBackStatements[0]) < 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("put-back not queued")
		}
	}
	if err := CLIOpenWrites(ctx, db); err != nil {
		t.Fatal(err)
	}
	var me *gomysql.MySQLError
	select {
	case err := <-sent:
		if !errors.As(err, &me) || me.Number != 1317 {
			t.Errorf("queued put-back = %v, want 1317", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the queued put-back still waits after the opening")
	}
	if f.ro || f.sro {
		t.Errorf("flags after the opening = %v %v", f.ro, f.sro)
	}
}

// TestClearPutBackRecord: an opening removes the record; a held lift lock is
// left to its holder.
func TestClearPutBackRecord(t *testing.T) {
	r := newOpenedRig(t, "master", false, false)
	r.leaveRecord(t)
	ClearPutBackRecord(r.env.gate.path)
	if !r.record(t) {
		t.Fatal("record removed under another holder's lock")
	}
	r.env.gate.closeLock()
	ClearPutBackRecord(r.env.gate.path)
	if r.record(t) {
		t.Fatal("record left after the opening")
	}
	if _, free, err := r.env.gate.tryGuard(); !free {
		t.Fatal(fmt.Errorf("lift lock kept: %w", err))
	}
}
