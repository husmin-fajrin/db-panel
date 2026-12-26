package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// keepCandUUID is the server_uuid the quarantine tests' fake new master
// reports (quarantineRig.promoted).
const keepCandUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

// markCall is one marker write the driver asked for: its name and the two
// flags as the old master read them at that moment.
type markCall struct {
	name    string
	sro, ro bool
}

// markLog records the marker writes of a test (the seam of promote_lock.go).
type markLog struct {
	mu    sync.Mutex
	calls []markCall
}

func (m *markLog) all() []markCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]markCall(nil), m.calls...)
}

func (m *markLog) n() int { return len(m.all()) }

// install replaces the marker writer: it records the call and the flags at
// that moment, then fails with fail when that is set, else runs the real
// writer (through d's lift gate) when real, else does nothing.
func (m *markLog) install(t *testing.T, d *mysql.Driver, real bool, fail error) {
	t.Helper()
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		c := markCall{name: name}
		if err := db.QueryRowContext(ctx, "SELECT @@global.super_read_only, @@global.read_only").Scan(&c.sro, &c.ro); err != nil {
			t.Errorf("flags at the marker write: %v", err)
		}
		m.mu.Lock()
		m.calls = append(m.calls, c)
		m.mu.Unlock()
		if fail != nil {
			return fail
		}
		if real {
			return d.RealMarkPromote(ctx, db, name)
		}
		return nil
	}))
}

// bitFile is the keep bit's file in a pin directory ("" when none).
func bitFile(t *testing.T, dir string) string {
	t.Helper()
	return pinFile(t, dir, mysql.QuarantineKeepMarkerFile)
}

func wantMarker(t *testing.T, db *sql.DB, what string, kind int) {
	t.Helper()
	mk, err := mysql.ReadOwnMarker(context.Background(), db)
	if err != nil || int(mk.Kind) != kind {
		t.Errorf("%s: marker = %+v, %v; want kind %d", what, mk, err, kind)
	}
}

// writeLockMarker puts a real lock marker for uuid (dashes allowed) on db
// through r's driver.
func writeLockMarker(t *testing.T, d *mysql.Driver, db *sql.DB, uuid string) {
	t.Helper()
	name := mysql.LockMarkerName(strings.ReplaceAll(uuid, "-", ""), "0123456789abcdef", 1_800_000_000)
	if err := d.RealMarkPromote(context.Background(), db, name); err != nil {
		t.Fatalf("write lock marker: %v", err)
	}
	wantMarker(t, db, "lock marker written", int(mysql.MarkerLock))
}

// quarantineLock writes a promote lock for the quarantine tests' new master
// with candidate server_uuid uuid ("" for an older agent's lock).
func quarantineLock(t *testing.T, r *quarantineRig, uuid string) {
	t.Helper()
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: time.Now().Add(time.Hour), CandidateUUID: uuid}); err != nil {
		t.Fatal(err)
	}
}

// TestPanelQuarantineKeepsMarkerOnlyOnOwnRead: mysql.quarantine under a lock
// for the new master keeps the marker (the bit, no write, no lift) only when
// its own read of the new master at the lock's address shows it writable with
// the lock's server_uuid. Every other state writes dbp-nobody, a writable
// master first (no lift), then makes it read-only; a read-only new master or
// one the lock does not name quarantines nothing here.
func TestPanelQuarantineKeepsMarkerOnlyOnOwnRead(t *testing.T) {
	cases := []struct {
		name     string
		lockUUID string // "": no lock at all (a seen replica), "-": a lock without a uuid
		peerUUID string
		readOnly bool
		down     bool
		other    bool // the lock is for another candidate
		keep     bool
		refused  bool
	}{
		{name: "own read matches the lock", lockUUID: keepCandUUID, peerUUID: keepCandUUID, keep: true},
		{name: "other server_uuid", lockUUID: "11111111-2222-3333-4444-555555555555", peerUUID: keepCandUUID},
		{name: "older agent lock without uuid", lockUUID: "-", peerUUID: keepCandUUID},
		{name: "no lock", peerUUID: keepCandUUID},
		{name: "lock for another candidate", lockUUID: keepCandUUID, peerUUID: keepCandUUID, other: true},
		{name: "candidate read-only", lockUUID: keepCandUUID, peerUUID: keepCandUUID, readOnly: true, refused: true},
		{name: "MySQL down", lockUUID: keepCandUUID, peerUUID: keepCandUUID, down: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newQuarantineRig(t)
			replUser(t, r.inst)
			r.seenHosts("10.9.9.9")
			ml := &markLog{}
			ml.install(t, r.d, true, nil)
			switch {
			case c.other:
				if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: "10.9.9.8:3306", Deadline: time.Now().Add(time.Hour), CandidateUUID: c.lockUUID}); err != nil {
					t.Fatal(err)
				}
			case c.lockUUID == "-":
				quarantineLock(t, r, "")
			case c.lockUUID != "":
				quarantineLock(t, r, c.lockUUID)
			}
			r.promoted()
			if c.readOnly {
				r.peer.set(mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-9", ServerUUID: c.peerUUID})
			} else {
				st := mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + r.uuid + ":1-9", ServerUUID: c.peerUUID}
				r.peer.set(st)
			}
			if c.down {
				r.inst.Stop(t)
			}
			resp := r.quarantine(quarantineParams)
			if c.refused {
				wantRefused(t, c.name, resp, "read-only")
				wantMaster(t, r.dir, c.name)
				if ml.n() != 0 || bitFile(t, r.dir) != "" {
					t.Errorf("%s: refused quarantine wrote markers %v or a bit %q", c.name, ml.all(), bitFile(t, r.dir))
				}
				return
			}
			if !resp.OK {
				t.Fatalf("%s: quarantine = %+v", c.name, resp.Error)
			}
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
				t.Fatalf("%s: role = %q", c.name, role)
			}
			if c.keep {
				if bitFile(t, r.dir) == "" || ml.n() != 0 {
					t.Errorf("%s: bit %q, marker writes %v; want the bit and no write", c.name, bitFile(t, r.dir), ml.all())
				}
				wantQuarantined(t, r.db, r.dir, guardCandidateKey)
				// Later guard rounds leave the kept marker alone.
				r.tick()
				r.tick()
				if ml.n() != 0 {
					t.Errorf("%s: guard wrote %v over a kept marker", c.name, ml.all())
				}
				return
			}
			if bitFile(t, r.dir) != "" {
				t.Errorf("%s: bit %q written", c.name, bitFile(t, r.dir))
			}
			if c.down {
				if ml.n() != 0 {
					t.Errorf("%s: marker writes %v while MySQL was down", c.name, ml.all())
				}
				return
			}
			calls := ml.all()
			if len(calls) != 1 || calls[0].name != mysql.NobodyMarker {
				t.Fatalf("%s: marker writes = %+v; want one dbp-nobody", c.name, calls)
			}
			// A writable master is marked before it is made read-only: no
			// lift is needed.
			if calls[0].sro || calls[0].ro {
				t.Errorf("%s: flags at the write super_read_only=%v read_only=%v; want a writable master marked first", c.name, calls[0].sro, calls[0].ro)
			}
			wantMarker(t, r.db, c.name, int(mysql.MarkerNobody))
			wantQuarantined(t, r.db, r.dir, guardCandidateKey)
		})
	}
}

// TestPanelQuarantineReadsAtLockAddress: the lock's recorded address differs
// from the candidate's name. The keep decision rests on the read at that
// address only: the right server_uuid there keeps the marker even when the
// name answers with another uuid; another uuid there writes dbp-nobody even
// when the name answers with the right one; a read-only server there
// quarantines nothing, whatever answers at the name.
func TestPanelQuarantineReadsAtLockAddress(t *testing.T) {
	const lockedAt = "10.9.9.7:3306"
	const otherUUID = "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name     string
		atLock   string // server_uuid read at the lock's address
		atName   string // server_uuid read at the candidate's name
		readOnly bool   // the read at the lock's address
		keep     bool
		refused  bool
	}{
		{name: "right uuid at the lock address", atLock: keepCandUUID, atName: otherUUID, keep: true},
		{name: "other uuid at the lock address", atLock: otherUUID, atName: keepCandUUID},
		{name: "read-only at the lock address", atLock: keepCandUUID, atName: keepCandUUID, readOnly: true, refused: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newQuarantineRig(t)
			replUser(t, r.inst)
			r.seenHosts("10.9.9.9")
			ml := &markLog{}
			ml.install(t, r.d, true, nil)
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Addr: "10.9.9.7", Deadline: time.Now().Add(time.Hour), CandidateUUID: keepCandUUID}); err != nil {
				t.Fatal(err)
			}
			writable := func(uuid string) mysql.PeerState {
				return mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + r.uuid + ":1-9", ServerUUID: uuid}
			}
			r.peer.set(writable(c.atName))
			at := writable(c.atLock)
			if c.readOnly {
				at = mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: r.uuid + ":1-9", ServerUUID: c.atLock}
			}
			r.peer.setAt(lockedAt, at)
			resp := r.quarantine(quarantineParams)
			if c.refused {
				wantRefused(t, c.name, resp, "read-only")
				wantMaster(t, r.dir, c.name)
				if ml.n() != 0 || bitFile(t, r.dir) != "" {
					t.Errorf("%s: refused quarantine wrote markers %v or a bit %q", c.name, ml.all(), bitFile(t, r.dir))
				}
				return
			}
			if !resp.OK {
				t.Fatalf("%s: quarantine = %+v", c.name, resp.Error)
			}
			if c.keep {
				if bitFile(t, r.dir) == "" || ml.n() != 0 {
					t.Errorf("%s: bit %q, marker writes %v; want the bit and no write", c.name, bitFile(t, r.dir), ml.all())
				}
				return
			}
			if bitFile(t, r.dir) != "" {
				t.Errorf("%s: bit %q written", c.name, bitFile(t, r.dir))
			}
			if calls := ml.all(); len(calls) != 1 || calls[0].name != mysql.NobodyMarker {
				t.Errorf("%s: marker writes = %+v; want one dbp-nobody", c.name, calls)
			}
		})
	}
}

// TestPanelQuarantineMySQLDownWritesNobodyOnStart: a quarantine written
// while MySQL was down keeps no marker; the guard writes dbp-nobody once
// MySQL answers.
func TestPanelQuarantineMySQLDownWritesNobodyOnStart(t *testing.T) {
	r := newQuarantineRig(t)
	replUser(t, r.inst)
	r.seenHosts("10.9.9.9")
	quarantineLock(t, r, keepCandUUID)
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	r.promoted()
	r.inst.Stop(t)
	decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if bitFile(t, r.dir) != "" {
		t.Errorf("bit %q written by a quarantine with MySQL down", bitFile(t, r.dir))
	}
	r.inst.Restart(t)
	r.tick()
	wantMarker(t, rootDB(t, r.inst), "after the first guard round", int(mysql.MarkerNobody))
}

// byHand runs the statement q(host) for the replication account's host row,
// outside the binary log, with super_read_only lifted around it.
func byHand(t *testing.T, db *sql.DB, q func(host string) string) {
	t.Helper()
	ctx := context.Background()
	var host string
	if err := db.QueryRow("SELECT Host FROM mysql.user WHERE User = 'dbpanel_cek'").Scan(&host); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, s := range []string{"SET SESSION sql_log_bin = 0", "SET GLOBAL super_read_only = OFF", q(host), "SET GLOBAL super_read_only = ON"} {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// quarantinedWithLockMarker is a quarantined server (role pin, both flags
// persisted ON) whose marker is a lock marker, with the marker writes
// recorded and really made.
func quarantinedWithLockMarker(t *testing.T) (*quarantineRig, *markLog) {
	t.Helper()
	r := newQuarantineRig(t)
	replUser(t, r.inst)
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	if err := r.d.Pins().SetQuarantinedAt(guardCandidateKey, ""); err != nil {
		t.Fatal(err)
	}
	ml := &markLog{}
	ml.install(t, r.d, true, nil)
	return r, ml
}

// TestGuardQuarantinedUnreadableBitWritesNobody: a keep bit that is missing,
// unreadable (a mode that others can write, a directory, text that is not
// the bit) or an unreadable marker leads to dbp-nobody through the lift
// gate, never to "keep"; the server stays read-only for every account.
func TestGuardQuarantinedUnreadableBitWritesNobody(t *testing.T) {
	r, ml := quarantinedWithLockMarker(t)
	bit := filepath.Join(r.dir, mysql.QuarantineKeepMarkerFile)
	reset := func() {
		t.Helper()
		os.RemoveAll(bit)
		writeLockMarker(t, r.d, r.db, keepCandUUID)
	}
	cases := []struct {
		name  string
		setup func()
	}{
		{"bit missing", func() {}},
		{"bit writable by others", func() {
			if err := os.WriteFile(bit, []byte("1\n"), 0o666); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(bit, 0o666); err != nil {
				t.Fatal(err)
			}
		}},
		{"bit is a directory", func() {
			if err := os.Mkdir(bit, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"bit holds other text", func() {
			if err := os.WriteFile(bit, []byte("maybe\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"marker unreadable, bit missing", func() {
			// Two markers read as unreadable.
			byHand(t, r.db, func(host string) string {
				return "GRANT SELECT ON `dbp-second`.* TO 'dbpanel_cek'@" + sqlLiteral(host)
			})
			if _, err := mysql.ReadOwnMarker(context.Background(), r.db); err == nil {
				t.Fatal("two markers read as readable")
			}
		}},
	}
	for _, c := range cases {
		reset()
		c.setup()
		before := ml.n()
		r.tick()
		calls := ml.all()[before:]
		if len(calls) != 1 || calls[0].name != mysql.NobodyMarker {
			t.Errorf("%s: marker writes = %+v; want one dbp-nobody", c.name, calls)
			continue
		}
		// Written through the lift: super_read_only was ON at the call and is
		// ON again after it; read_only never left ON.
		if !calls[0].sro || !calls[0].ro {
			t.Errorf("%s: flags at the write = %+v; want a read-only server", c.name, calls[0])
		}
		wantMarker(t, r.db, c.name, int(mysql.MarkerNobody))
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("%s: after the write super_read_only=%v read_only=%v", c.name, sro, ro)
		}
	}
}

// TestOldQuarantinePinReadsNoKeep: a quarantine pin written by an older agent
// (no keep bit, a quarantine id) reads as "no keep": the lock marker on it
// is reset to dbp-nobody by the guard.
func TestOldQuarantinePinReadsNoKeep(t *testing.T) {
	dir := pinDir(t, "quarantined", guardCandidateKey)
	if err := os.WriteFile(filepath.Join(dir, mysql.QuarantineIDFile), []byte("0123456789abcdef0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := newPinRig(t, nil, dir).d.Pins()
	if keep, err := p.QuarantineKeepsMarker(); keep || err != nil {
		t.Errorf("an older agent's quarantine pin reads keep=%v err=%v; want false, nil", keep, err)
	}
	// A bit file under a role that is not quarantined is never a keep.
	dir2 := pinDir(t, "master", "")
	if err := os.WriteFile(filepath.Join(dir2, mysql.QuarantineKeepMarkerFile), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if keep, err := newPinRig(t, nil, dir2).d.Pins().QuarantineKeepsMarker(); keep || err != nil {
		t.Errorf("a bit under role master reads keep=%v err=%v; want false, nil", keep, err)
	}

	r, ml := quarantinedWithLockMarker(t)
	if keep, err := r.d.Pins().QuarantineKeepsMarker(); keep || err != nil {
		t.Fatalf("pin without bit reads keep=%v err=%v", keep, err)
	}
	r.tick()
	if calls := ml.all(); len(calls) != 1 || calls[0].name != mysql.NobodyMarker {
		t.Errorf("marker writes = %+v; want one dbp-nobody", calls)
	}
	wantMarker(t, r.db, "after the guard round", int(mysql.MarkerNobody))
}

// TestGuardQuarantinedNormalRoundNoWrite: a round on a quarantined server
// whose marker is dbp-nobody or absent, or whose bit says keep, neither
// writes nor lifts.
func TestGuardQuarantinedNormalRoundNoWrite(t *testing.T) {
	r, ml := quarantinedWithLockMarker(t)
	ctx := context.Background()
	if err := r.d.RealMarkPromote(ctx, r.db, mysql.NobodyMarker); err != nil {
		t.Fatal(err)
	}
	ml.mu.Lock()
	ml.calls = nil
	ml.mu.Unlock()
	for range 3 {
		r.tick()
	}
	if ml.n() != 0 {
		t.Errorf("rounds over dbp-nobody wrote %+v", ml.all())
	}
	// Absent: no dbp- grant at all.
	byHand(t, r.db, func(host string) string {
		return "REVOKE ALL PRIVILEGES ON `dbp-nobody`.* FROM 'dbpanel_cek'@" + sqlLiteral(host)
	})
	wantMarker(t, r.db, "revoked by hand", int(mysql.MarkerAbsent))
	for range 3 {
		r.tick()
	}
	if ml.n() != 0 {
		t.Errorf("rounds over an absent marker wrote %+v", ml.all())
	}
	// Keep: a lock marker stands and the bit says why.
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	if err := r.d.Pins().SetQuarantineKeepsMarker(); err != nil {
		t.Fatal(err)
	}
	if keep, err := r.d.Pins().QuarantineKeepsMarker(); !keep || err != nil {
		t.Fatalf("keep = %v, %v after the bit was written", keep, err)
	}
	for range 3 {
		r.tick()
	}
	if ml.n() != 0 {
		t.Errorf("rounds over a kept marker wrote %+v", ml.all())
	}
	wantMarker(t, r.db, "kept", int(mysql.MarkerLock))
}

// TestLeaveQuarantineClearsBit: root's set-role (to anything, quarantined
// again included), the end of a rebuild (settleRebuilt) and PromoteToMaster
// remove the bit; entering quarantine from another role never inherits one.
func TestLeaveQuarantineClearsBit(t *testing.T) {
	setup := func(t *testing.T) (*mysql.Pins, string) {
		t.Helper()
		dir := pinDir(t, "quarantined", "127.0.0.1:3306")
		p := newPinRig(t, nil, dir).d.Pins()
		if err := p.SetQuarantineKeepsMarker(); err != nil {
			t.Fatal(err)
		}
		if bitFile(t, dir) == "" {
			t.Fatal("bit not written")
		}
		return p, dir
	}
	for _, role := range []string{"master", "replica", "unassigned", "quarantined"} {
		t.Run("set-role "+role, func(t *testing.T) {
			p, dir := setup(t)
			if err := p.SetRole(role); err != nil {
				t.Fatal(err)
			}
			if got := bitFile(t, dir); got != "" {
				t.Errorf("bit %q left after set-role %s", got, role)
			}
			if keep, err := p.QuarantineKeepsMarker(); keep || err != nil {
				t.Errorf("keep = %v, %v after set-role %s", keep, err, role)
			}
		})
	}
	t.Run("settleRebuilt", func(t *testing.T) {
		p, dir := setup(t)
		settled, err := p.SettleRebuilt("127.0.0.1", 3306)
		if err != nil || !settled {
			t.Fatalf("SettleRebuilt = %v, %v", settled, err)
		}
		if got := bitFile(t, dir); got != "" {
			t.Errorf("bit %q left after the rebuild ended the quarantine", got)
		}
	})
	t.Run("PromoteToMaster", func(t *testing.T) {
		p, dir := setup(t)
		if err := p.PromoteToMaster(); err != nil {
			t.Fatal(err)
		}
		if got := bitFile(t, dir); got != "" {
			t.Errorf("bit %q left after PromoteToMaster", got)
		}
	})
	t.Run("a stale bit is never inherited", func(t *testing.T) {
		dir := pinDir(t, "master", "")
		if err := os.WriteFile(filepath.Join(dir, mysql.QuarantineKeepMarkerFile), []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := newPinRig(t, nil, dir).d.Pins()
		if err := p.SetQuarantinedAt("127.0.0.1:3306", ""); err != nil {
			t.Fatal(err)
		}
		if keep, err := p.QuarantineKeepsMarker(); keep || err != nil || bitFile(t, dir) != "" {
			t.Errorf("a quarantine entered from master inherited keep=%v err=%v file=%q", keep, err, bitFile(t, dir))
		}
	})
	t.Run("a quarantine that goes on keeps it", func(t *testing.T) {
		p, dir := setup(t)
		if err := p.SetQuarantinedAt("127.0.0.1:3306", ""); err != nil {
			t.Fatal(err)
		}
		if bitFile(t, dir) == "" {
			t.Error("bit removed by a quarantine that goes on under the same source")
		}
	})
	t.Run("not written outside quarantine", func(t *testing.T) {
		dir := pinDir(t, "master", "")
		p := newPinRig(t, nil, dir).d.Pins()
		if err := p.SetQuarantineKeepsMarker(); err == nil || bitFile(t, dir) != "" {
			t.Errorf("SetQuarantineKeepsMarker under role master = %v, file %q; want an error and no file", err, bitFile(t, dir))
		}
	})
}

// TestQuarantineMarkerErrorNeverFails: a marker error (the write fails, or
// the agent dies after the lift) never fails the quarantine and never leaves
// the master writable; the next guard round tries again, and puts
// super_read_only back when it was left OFF.
func TestQuarantineMarkerErrorNeverFails(t *testing.T) {
	r := newQuarantineRig(t)
	replUser(t, r.inst)
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	r.seenHosts("10.9.9.9")
	r.promoted()
	var logs syncBuffer
	r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	ml := &markLog{}
	ml.install(t, r.d, false, errors.New("marker refused"))
	res := decode[proto.QuarantineResult](t, r.quarantine(quarantineParams))
	if !res.Applied {
		t.Errorf("result = %+v; want applied", res)
	}
	wantQuarantined(t, r.db, r.dir, guardCandidateKey)
	if ml.n() != 1 || !strings.Contains(logs.String(), "marker refused") {
		t.Errorf("marker writes %v, log %q; want one attempt, logged", ml.all(), logs.String())
	}
	base := time.Now()
	tickAt := func(after time.Duration) {
		t.Helper()
		if err := r.d.GuardTick(context.Background(), base.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	// The guard tries again: the marker is still a lock marker.
	tickAt(0)
	if ml.n() < 2 {
		t.Errorf("guard round did not try the marker again: %v", ml.all())
	}

	// The agent dies after the lift: super_read_only OFF, read_only ON.
	t.Cleanup(mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		if _, err := db.ExecContext(ctx, "SET GLOBAL super_read_only = OFF"); err != nil {
			return err
		}
		return errors.New("agent died")
	}))
	tickAt(2 * time.Minute)
	if _, ro := readOnly(t, r.db); !ro {
		t.Error("read_only is OFF after a lift that was never put back")
	}
	t.Cleanup(mysql.SetMarkPromote(func(context.Context, *sql.DB, string) error { return nil }))
	tickAt(2*time.Minute + 5*time.Second)
	if sro, ro := readOnly(t, r.db); !sro || !ro {
		t.Errorf("guard left super_read_only=%v read_only=%v after a lift that was never put back", sro, ro)
	}
}

// TestGuardPromotedStepKeepsMarker: the guard that finds the lock's candidate
// writable with the lock's server_uuid quarantines this server with the bit
// and leaves the marker alone (no write, no lift); a lock that records no
// server_uuid (an older agent's) writes dbp-nobody, after the pin, through
// the lift gate, with this server read-only for every account.
func TestGuardPromotedStepKeepsMarker(t *testing.T) {
	for _, withUUID := range []bool{true, false} {
		name := "lock with uuid"
		if !withUUID {
			name = "lock without uuid"
		}
		t.Run(name, func(t *testing.T) {
			r := newLockRig(t, guardCandidateKey)
			replUserOnRig(t, r)
			lockUUID := ""
			if withUUID {
				lockUUID = keepCandUUID
			}
			writeLockMarker(t, r.d, r.db, keepCandUUID)
			if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: r.deadline, CandidateUUID: lockUUID}); err != nil {
				t.Fatal(err)
			}
			r.d.ArmGuard(guardCandidate)
			ml := &markLog{}
			ml.install(t, r.d, true, nil)
			r.peer.set(mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-9,\n" + r.uuid + ":1-3", ServerUUID: keepCandUUID})
			r.tick(0)
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
				t.Fatalf("role = %q; want quarantined", role)
			}
			if sro, ro := readOnly(t, r.db); !sro || !ro {
				t.Errorf("quarantined: super_read_only=%v read_only=%v", sro, ro)
			}
			if withUUID {
				if bitFile(t, r.dir) == "" || ml.n() != 0 {
					t.Errorf("bit %q, marker writes %v; want the bit and no write", bitFile(t, r.dir), ml.all())
				}
				wantMarker(t, r.db, "kept", int(mysql.MarkerLock))
				r.tick(time.Minute)
				r.tick(2 * time.Minute)
				if ml.n() != 0 {
					t.Errorf("guard wrote %v over a kept marker", ml.all())
				}
				return
			}
			if bitFile(t, r.dir) != "" {
				t.Errorf("bit %q written for a lock without a server_uuid", bitFile(t, r.dir))
			}
			calls := ml.all()
			if len(calls) != 1 || calls[0].name != mysql.NobodyMarker || !calls[0].sro || !calls[0].ro {
				t.Errorf("marker writes = %+v; want one dbp-nobody on a read-only server", calls)
			}
			wantMarker(t, r.db, "reset", int(mysql.MarkerNobody))
		})
	}
}

// TestQuarantineOtherCallersWriteNobody: the quarantines that read no
// candidate writable under the lock (a listed replica found writable by the
// guard, by the guard's read under the sign, and by mysql.unlockPromote; root's
// set-role quarantined) write no bit and reset the marker to dbp-nobody, a
// locked master through the lift gate with both flags ON again afterwards.
func TestQuarantineOtherCallersWriteNobody(t *testing.T) {
	const listed = "10.9.8.8:3306"
	listedState := mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4", ServerUUID: "bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee"}
	setup := func(t *testing.T) (*lockRig, *markLog) {
		r := newLockRig(t, guardCandidateKey)
		replUserOnRig(t, r)
		writeLockMarker(t, r.d, r.db, keepCandUUID)
		// The lock of this version (ClaimRule 1 and the rig's lease), not an
		// older agent's, which the opening paths refuse on their own (P401).
		if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Deadline: r.deadline,
			CandidateUUID: keepCandUUID, Readable: []string{listed}, Nonce: rigNonce, ClaimRule: 1}); err != nil {
			t.Fatal(err)
		}
		r.d.ArmGuard(guardCandidate)
		ml := &markLog{}
		ml.install(t, r.d, true, nil)
		return r, ml
	}
	wantReset := func(t *testing.T, r *lockRig, ml *markLog, src string) {
		t.Helper()
		calls := ml.all()
		if len(calls) != 1 || calls[0].name != mysql.NobodyMarker || !calls[0].sro || !calls[0].ro {
			t.Errorf("marker writes = %+v; want one dbp-nobody on a locked server", calls)
		}
		if role, s := pinFile(t, r.dir, mysql.RoleFile), pinFile(t, r.dir, mysql.SourceFile); role != "quarantined" || s != src {
			t.Errorf("pins = %q, %q; want quarantined, %s", role, s, src)
		}
		if bitFile(t, r.dir) != "" {
			t.Errorf("bit %q written", bitFile(t, r.dir))
		}
		wantMarker(t, r.db, "reset", int(mysql.MarkerNobody))
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("after the write super_read_only=%v read_only=%v", sro, ro)
		}
	}
	candRO := mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, GTIDExecuted: "", ServerUUID: keepCandUUID}

	t.Run("listed replica writable at the guard's read", func(t *testing.T) {
		r, ml := setup(t)
		candRO.GTIDExecuted = r.uuid + ":1-3"
		listedState.GTIDExecuted += ",\n" + r.uuid + ":1-3"
		r.peer.set(candRO)
		r.peer.setAt(listed, listedState)
		r.tick(0)
		r.tick(time.Minute)
		wantReset(t, r, ml, listed)
	})
	t.Run("listed replica writable under the sign", func(t *testing.T) {
		r, ml := setup(t)
		candRO.GTIDExecuted = r.uuid + ":1-3"
		ro := listedState
		ro.SuperReadOnly, ro.ReadOnly = true, true
		ro.GTIDExecuted = r.uuid + ":1-3"
		writable := listedState
		writable.GTIDExecuted += ",\n" + r.uuid + ":1-3"
		var mu sync.Mutex
		reads := 0
		t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, d time.Duration) mysql.PeerState {
			if strings.HasPrefix(c.Host, "10.9.8.8") {
				mu.Lock()
				defer mu.Unlock()
				reads++
				if reads == 1 {
					return ro
				}
				return writable
			}
			return r.peer.read(ctx, c, d)
		}))
		r.peer.set(candRO)
		r.tick(0)
		r.tick(time.Minute)
		wantReset(t, r, ml, listed)
	})
	t.Run("unlockPromote finds a listed replica writable", func(t *testing.T) {
		r, ml := setup(t)
		candRO.GTIDExecuted = r.uuid + ":1-3"
		listedState.GTIDExecuted = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + r.uuid + ":1-3"
		r.peer.set(candRO)
		r.peer.setAt(listed, listedState)
		resp := r.dispatch("mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: guardCandidate})
		wantRefused(t, "unlockPromote", resp, "dikarantina")
		wantReset(t, r, ml, listed)
	})
	t.Run("root set-role quarantined", func(t *testing.T) {
		r, ml := setup(t)
		if err := r.d.Pins().SetQuarantinedAt(guardCandidateKey, ""); err != nil {
			t.Fatal(err)
		}
		if err := r.d.Pins().SetRole("quarantined"); err != nil {
			t.Fatal(err)
		}
		r.tick(0)
		calls := ml.all()
		if len(calls) != 1 || calls[0].name != mysql.NobodyMarker || !calls[0].sro || !calls[0].ro {
			t.Errorf("marker writes = %+v; want one dbp-nobody on a locked server", calls)
		}
		wantMarker(t, r.db, "root quarantine", int(mysql.MarkerNobody))
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("after the write super_read_only=%v read_only=%v", sro, ro)
		}
		if bitFile(t, r.dir) != "" {
			t.Errorf("bit %q written by root's set-role", bitFile(t, r.dir))
		}
	})
}

// TestRebuildEndWritesNobody: a rebuild's load from the pinned source ends
// with dbp-nobody on the rebuilt server, written while the rebuild's lift
// holds (the copy may have brought the source's marker); the server is
// read-only for every account afterwards and the keep bit goes when the
// load starts.
func TestRebuildEndWritesNobody(t *testing.T) {
	master := testmysql.Start(t, testmysql.Options{})
	target := testmysql.Start(t, testmysql.Options{})
	mdb := rootDB(t, master)
	dumpUser(t, mdb)
	execAll(t, mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)", "INSERT INTO toko.t VALUES (1), (2)")
	replUser(t, target)
	tdb := rootDB(t, target)

	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	dir := pinDir(t, "quarantined", src)
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	jev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(jev, slog.New(slog.DiscardHandler))
	rig := &snapshotRig{reg: commands.NewRegistry(), runner: runner, events: jev, host: target.Host()}
	d := &mysql.Driver{Host: target.HostWith(creds), Creds: creds, Jobs: runner, PinDir: dir}
	d.Register(rig.reg)
	approveRebuild(t, dir, src)
	// The copy's marker: a lock marker, with the keep bit that kept it.
	writeLockMarker(t, d, tdb, keepCandUUID)
	if err := d.Pins().SetQuarantineKeepsMarker(); err != nil {
		t.Fatal(err)
	}
	execAll(t, tdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")

	done := rig.run(t, "mysql.dumpFrom", dumpParams(master, "toko"))
	if !done.OK {
		t.Fatalf("dumpFrom = %s", done.Error)
	}
	wantMarker(t, tdb, "after the rebuild's load", int(mysql.MarkerNobody))
	if sro, ro := readOnly(t, tdb); !sro || !ro {
		t.Errorf("after the load super_read_only=%v read_only=%v", sro, ro)
	}
	if got := bitFile(t, dir); got != "" {
		t.Errorf("bit %q after the load: the copy replaced what it vouched for", got)
	}
	decode[proto.ReplicaStatus](t, (&pinRig{t: t, reg: rig.reg, d: d}).dispatch("mysql.configureReplication", sourceParams(master)))
	if role := pinFile(t, dir, mysql.RoleFile); role != "replica" {
		t.Errorf("role after configureReplication = %q", role)
	}
	if got := bitFile(t, dir); got != "" {
		t.Errorf("bit %q left after the quarantine ended", got)
	}
}

// TestMarkerQuarantineMySQLDownReal: a lock for A stands, M's MySQL is down
// and M is quarantined under X; MySQL starts again with the start lock. A's
// first opening is refused for the start time (P321) before the guard's
// first round; after the round the marker is dbp-nobody and A is refused
// for that (P324).
func TestMarkerQuarantineMySQLDownReal(t *testing.T) {
	m := newLockedMaster(t)
	m.lock(t)
	candUUID := ""
	withDB(t, m.cand, func(db *sql.DB) {
		if err := db.QueryRow("SELECT @@global.server_uuid").Scan(&candUUID); err != nil {
			t.Fatal(err)
		}
	})
	mdb := rootDB(t, m.master)
	wantMarker(t, mdb, "after the lock", int(mysql.MarkerLock))
	key := peerKeyOf(m.cred)
	if err := mysql.RecordReplicasSeen(m.r.d.SeenPath, []string{"127.0.0.1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.master.Stop(t)
	// Longer than the rounding of the start time (two seconds).
	time.Sleep(3 * time.Second)
	resp := m.r.dispatch("mysql.quarantine", proto.QuarantineParams{NewMaster: m.cred})
	if !resp.OK {
		t.Fatalf("quarantine with MySQL down = %+v", resp.Error)
	}
	if role := pinFile(t, m.dir, mysql.RoleFile); role != "quarantined" {
		t.Fatalf("role = %q", role)
	}
	if bitFile(t, m.dir) != "" {
		t.Errorf("bit %q written by a quarantine with MySQL down", bitFile(t, m.dir))
	}
	m.master.Restart(t)

	// The candidate's own check, on its own pins, reads M as the panel's
	// promote would.
	cand := newPinRig(t, nil, pinDir(t, "replica", key)).d
	oldMaster := vc(t, m.master.Host(), proto.PeerCred{Host: "127.0.0.1", Port: m.master.Port, User: "dbpanel_cek", Password: replPassword})
	check := func() error {
		st := mysql.ReadPeerMarked(context.Background(), oldMaster, 20*time.Second, "")
		if !st.Reachable {
			t.Fatalf("old master not readable: %s", st.Err)
		}
		return cand.FirstOpeningCheck(st, candUUID, key, false)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), "menyala ulang dengan kunci start karantina") {
		t.Errorf("first opening before the guard's round = %v; want P321", err)
	}
	if err := m.r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	wantMarker(t, rootDB(t, m.master), "after the guard's first round", int(mysql.MarkerNobody))
	if err := check(); err == nil || !strings.Contains(err.Error(), "tidak dikunci untuk server ini") {
		t.Errorf("first opening after the guard's round = %v; want P324", err)
	}
	if sro, ro := readOnly(t, rootDB(t, m.master)); !sro || !ro {
		t.Errorf("after the round super_read_only=%v read_only=%v", sro, ro)
	}
}

// rebuildRig is a quarantined server (keep bit, lock marker of its own) and
// its pinned source, a master that carries a lock marker for someone else,
// the rebuild approved; load runs the job (mysql.dumpFrom or
// mysql.cloneFrom, every database) and returns its result.
type rebuildRig struct {
	t      *testing.T
	master *testmysql.Instance
	target *testmysql.Instance
	tdb    *sql.DB
	dir    string
	d      *mysql.Driver
	rig    *snapshotRig
	pr     *pinRig
	clone  bool
}

const donorUUID = "99999999-8888-7777-6666-555555555555"

func newRebuildRig(t *testing.T, clone bool) *rebuildRig {
	t.Helper()
	return newRebuildRigAs(t, clone, "")
}

const admPassword = "adm-secret-1"

// newRebuildRigAs is newRebuildRig whose driver logs in as the local account
// admin (created on the target only, so that a full copy replaces it); ""
// is root.
func newRebuildRigAs(t *testing.T, clone bool, admin string) *rebuildRig {
	t.Helper()
	var opts testmysql.Options
	if clone {
		opts.ExtraArgs = cloneArgs
	}
	master := testmysql.Start(t, opts)
	target := testmysql.Start(t, opts)
	mdb := rootDB(t, master)
	if clone {
		fillMaster(t, mdb)
	} else {
		dumpUser(t, mdb)
		execAll(t, mdb, "CREATE DATABASE toko", "CREATE TABLE toko.t (id INT PRIMARY KEY)", "INSERT INTO toko.t VALUES (1), (2)")
	}
	replUser(t, master)
	replUser(t, target)
	tdb := rootDB(t, target)
	src := "127.0.0.1:" + strconv.Itoa(master.Port)
	dir := pinDir(t, "quarantined", src)
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	if admin != "" {
		creds.p = proto.ConnectParams{User: admin, Password: admPassword}
		execAll(t, tdb, "CREATE USER "+admin+"@localhost IDENTIFIED BY "+sqlLiteral(admPassword),
			"GRANT ALL PRIVILEGES ON *.* TO "+admin+"@localhost WITH GRANT OPTION")
	}
	jev := &jobEvents{done: make(chan proto.JobDone, 4)}
	runner := jobs.NewRunner(jev, slog.New(slog.DiscardHandler))
	rig := &snapshotRig{reg: commands.NewRegistry(), runner: runner, events: jev, host: target.Host()}
	d := &mysql.Driver{Host: target.HostWith(creds), Creds: creds, Jobs: runner, PinDir: dir, LiftLock: lockPath(t),
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen")}
	d.Register(rig.reg)
	approveRebuild(t, dir, src)
	// The donor carries a lock marker for a third server; this server's own
	// marker is a lock marker kept by its quarantine.
	writeLockMarker(t, d, mdb, donorUUID)
	writeLockMarker(t, d, tdb, keepCandUUID)
	if err := d.Pins().SetQuarantineKeepsMarker(); err != nil {
		t.Fatal(err)
	}
	execAll(t, tdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	r := &rebuildRig{t: t, master: master, target: target, tdb: tdb, dir: dir, d: d, rig: rig, clone: clone,
		pr: &pinRig{t: t, reg: rig.reg, d: d}}
	if clone {
		decode[proto.ConfigureResult](t, r.pr.dispatch("mysql.configure", proto.ConfigureParams{Role: "replica"}))
		decode[proto.RestartResult](t, r.pr.dispatch("mysql.restart", nil))
		r.tdb = rootDB(t, target)
		execAll(t, r.tdb, "RESET PERSIST read_only", "RESET PERSIST super_read_only")
	}
	return r
}

// load runs the rebuild's job; the marker writer is replaced by write for its
// duration when write is not nil.
func (r *rebuildRig) load(write func(ctx context.Context, db *sql.DB, name string) error) {
	r.t.Helper()
	if write != nil {
		restore := mysql.SetMarkPromote(write)
		defer restore()
	}
	cmd, p := "mysql.dumpFrom", dumpParams(r.master)
	if r.clone {
		cmd, p = "mysql.cloneFrom", cloneParams(r.master)
	}
	snapshotResult(r.t, r.rig.run(r.t, cmd, p))
	r.tdb.Close()
	r.tdb = rootDB(r.t, r.target)
}

func (r *rebuildRig) settle() proto.Response {
	return r.pr.dispatch("mysql.configureReplication", sourceParams(r.master))
}

var errAgentDied = errors.New("agent died")

func died(context.Context, *sql.DB, string) error { return errAgentDied }

// TestRebuildEndsWithNoCopiedLockMarker: after a full-dump or a clone
// rebuild of a quarantined server that kept a lock marker (bit set) from a
// donor that carries another lock marker, the server ends with dbp-nobody
// and no bit, the quarantine ends only then, and the role is replica; when
// the end-of-load write never happened (the agent died, the write failed)
// the guard, and in any case settleRebuilt, replace the copy before the
// role changes.
func TestRebuildEndsWithNoCopiedLockMarker(t *testing.T) {
	for _, clone := range []bool{false, true} {
		name := "full dump"
		if clone {
			name = "clone"
		}
		t.Run(name+"/normal", func(t *testing.T) {
			r := newRebuildRig(t, clone)
			r.load(nil)
			if got := bitFile(t, r.dir); got != "" {
				t.Errorf("bit %q after the load", got)
			}
			wantMarker(t, r.tdb, "after the load", int(mysql.MarkerNobody))
			decode[proto.ReplicaStatus](t, r.settle())
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "replica" {
				t.Errorf("role = %q", role)
			}
			wantMarker(t, r.tdb, "after the settle", int(mysql.MarkerNobody))
			if sro, ro := readOnly(t, r.tdb); !sro || !ro {
				t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
			}
		})
		t.Run(name+"/the end write never happened, settle resets", func(t *testing.T) {
			r := newRebuildRig(t, clone)
			r.load(died)
			if m, err := mysql.ReadOwnMarker(context.Background(), r.tdb); err != nil || m.Kind != mysql.MarkerLock {
				t.Fatalf("marker after the load = %+v, %v; want the copy's lock marker", m, err)
			}
			if got := bitFile(t, r.dir); got != "" {
				t.Errorf("bit %q after the load", got)
			}
			decode[proto.ReplicaStatus](t, r.settle())
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "replica" {
				t.Errorf("role = %q", role)
			}
			wantMarker(t, r.tdb, "after the settle", int(mysql.MarkerNobody))
			if sro, ro := readOnly(t, r.tdb); !sro || !ro {
				t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
			}
		})
		if clone {
			continue
		}
		t.Run(name+"/accounts replaced", func(t *testing.T) {
			r := newRebuildRigAs(t, false, "adm")
			res := r.rig.run(t, "mysql.dumpFrom", dumpParams(r.master))
			if sr := snapshotResult(t, res); !sr.AdminReplaced {
				t.Fatalf("result = %+v; want AdminReplaced", sr)
			}
			r.tdb.Close()
			r.tdb = rootDB(t, r.target)
			if m, err := mysql.ReadOwnMarker(context.Background(), r.tdb); err != nil || m.Kind != mysql.MarkerLock {
				t.Fatalf("marker after the load = %+v, %v; want the copy's lock marker", m, err)
			}
			if got := bitFile(t, r.dir); got != "" {
				t.Errorf("bit %q after the load", got)
			}
			// The stored login is refused: the quarantine cannot end.
			if resp := r.settle(); resp.OK {
				t.Errorf("settle with a refused login = %+v; want it refused", resp)
			}
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
				t.Errorf("role = %q; want quarantined", role)
			}
			// "Hubungkan MySQL": the account works again; the guard resets
			// the copy, and the settle ends the quarantine.
			execAll(t, r.tdb, "SET GLOBAL super_read_only = OFF", "CREATE USER adm@localhost IDENTIFIED BY "+sqlLiteral(admPassword),
				"GRANT ALL PRIVILEGES ON *.* TO adm@localhost WITH GRANT OPTION", "SET GLOBAL super_read_only = ON")
			if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			wantMarker(t, r.tdb, "after the guard round", int(mysql.MarkerNobody))
			decode[proto.ReplicaStatus](t, r.settle())
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "replica" {
				t.Errorf("role = %q", role)
			}
		})
		t.Run(name+"/the end write never happened, guard then settle", func(t *testing.T) {
			r := newRebuildRig(t, clone)
			r.load(died)
			// The marker cannot be reset: the quarantine is kept (P339).
			restore := mysql.SetMarkPromote(died)
			resp := r.settle()
			restore()
			if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "tanda kunci promote di MySQL server ini masih tanda kunci") ||
				!strings.Contains(resp.Error.Message, "agent died") {
				t.Errorf("settle with a failing write = %+v; want P339", resp)
			}
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "quarantined" {
				t.Errorf("role = %q; want quarantined", role)
			}
			if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			wantMarker(t, r.tdb, "after the guard round", int(mysql.MarkerNobody))
			decode[proto.ReplicaStatus](t, r.settle())
			if role := pinFile(t, r.dir, mysql.RoleFile); role != "replica" {
				t.Errorf("role = %q", role)
			}
		})
	}
}

// TestGuardMarkerNeverLiftsWithoutAWrite: a quarantine guard that finds the
// marker unreadable because dbpanel_cek does not exist, or because of a
// dbp- grant it cannot revoke, lifts super_read_only never; the failed
// write is asked again after one minute, then two, then four; once the cause
// is fixed the next attempt resets the marker.
func TestGuardMarkerNeverLiftsWithoutAWrite(t *testing.T) {
	t.Run("no replication account", func(t *testing.T) {
		r := newQuarantineRig(t)
		execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		if err := r.d.Pins().SetQuarantinedAt(guardCandidateKey, ""); err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		for i := range 6 {
			if err := r.d.GuardTick(context.Background(), t0.Add(time.Duration(i)*5*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		if n := r.d.LiftSends(); n != 0 {
			t.Errorf("%d lifts of super_read_only with no replication account", n)
		}
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
		}
		// The account appears with a lock marker: the next round resets it.
		execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
		replUser(t, r.inst)
		writeLockMarker(t, r.d, r.db, keepCandUUID)
		execAll(t, r.db, "SET GLOBAL super_read_only = ON")
		if err := r.d.GuardTick(context.Background(), t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		wantMarker(t, r.db, "after the account appeared", int(mysql.MarkerNobody))
	})
	t.Run("grant that cannot be revoked", func(t *testing.T) {
		r := newQuarantineRig(t)
		replUser(t, r.inst)
		writeLockMarker(t, r.d, r.db, keepCandUUID)
		addHandGrant(t, r.db)
		execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		if err := r.d.Pins().SetQuarantinedAt(guardCandidateKey, ""); err != nil {
			t.Fatal(err)
		}
		ml := &markLog{}
		ml.install(t, r.d, true, nil)
		t0 := time.Now()
		tick := func(after time.Duration) {
			t.Helper()
			if err := r.d.GuardTick(context.Background(), t0.Add(after)); err != nil {
				t.Fatal(err)
			}
		}
		attempts := func(want int, when string) {
			t.Helper()
			if n := ml.n(); n != want {
				t.Errorf("%s: %d write attempts, want %d", when, n, want)
			}
		}
		tick(0)
		attempts(1, "first round")
		tick(5 * time.Second)
		tick(30 * time.Second)
		attempts(1, "inside the one minute back-off")
		tick(61 * time.Second)
		attempts(2, "after one minute")
		tick(100 * time.Second)
		attempts(2, "inside the two minute back-off")
		tick(61*time.Second + 121*time.Second)
		attempts(3, "after two more minutes")
		if n := r.d.LiftSends(); n != 0 {
			t.Errorf("%d lifts of super_read_only although the write could not succeed", n)
		}
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
		}
		// The cause is fixed: the attempt after the back-off resets the marker.
		byHand(t, r.db, func(host string) string {
			return "REVOKE SELECT ON `dbp-hand`.t FROM 'dbpanel_cek'@" + sqlLiteral(host)
		})
		tick(61*time.Second + 121*time.Second + 241*time.Second)
		attempts(4, "after the cause was fixed")
		wantMarker(t, r.db, "after the fix", int(mysql.MarkerNobody))
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
		}
	})
}
