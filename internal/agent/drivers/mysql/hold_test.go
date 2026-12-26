package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// heldWithoutMarker is the hold of TestStoppedNoEarlierMarkerNotTrusted:
// replication stopped before the promote, an emergency promote cancelled
// with the old master unreadable and this server's own uuid in its set;
// the run wrote no promote record (it was cancelled before the marker).
func heldWithoutMarker(t *testing.T) *promoteRig {
	t.Helper()
	r, peer := ownTxRigMarked(t, mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}, false)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"})
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	d := r.run(r.params(proto.PromoteEmergency))
	if d.OK || !strings.Contains(d.Error, "gtid_executed server ini memuat UUID server ini sendiri") {
		t.Fatalf("promote = ok %v, %q; want the hold of an unreadable old master", d.OK, d.Error)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
		t.Fatalf("promote record after the hold: %s; want none", got)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Fatalf("replication after the hold: %s; want stopped", got)
	}
	return r
}

// respText is a response's error message, "" when it has none.
func respText(resp proto.Response) string {
	if resp.Error == nil {
		return ""
	}
	return resp.Error.Message
}

// rebootState logs, on inst's MySQL, what TestRebootStateOfMarkerHolder
// records: both flags, the replication threads, skip_replica_start, and
// where the flags come from (persisted_variables, the option file,
// init_file). It returns both flags and both threads.
func rebootState(t *testing.T, label string, inst *testmysql.Instance) (ro, sro bool, io, sqlRunning string) {
	t.Helper()
	db := rootDB(t, inst)
	var skip, initFile sql.NullString
	if err := db.QueryRow("SELECT @@global.read_only, @@global.super_read_only, @@global.skip_replica_start, @@global.init_file").
		Scan(&ro, &sro, &skip, &initFile); err != nil {
		t.Fatal(err)
	}
	io, sqlRunning, src := threads(t, db)
	rows, err := db.Query(`SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables
		WHERE VARIABLE_NAME IN ('read_only', 'super_read_only', 'skip_replica_start', 'skip_slave_start') ORDER BY VARIABLE_NAME`)
	if err != nil {
		t.Fatal(err)
	}
	var persisted []string
	for rows.Next() {
		var n, v string
		if err := rows.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		persisted = append(persisted, n+"="+v)
	}
	rows.Close()
	cnf, err := os.ReadFile(inst.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	var cnfLines []string
	for _, l := range strings.Split(string(cnf), "\n") {
		if strings.Contains(l, "read_only") || strings.Contains(l, "init_file") || strings.Contains(l, "init-file") ||
			strings.Contains(l, "skip_replica_start") || strings.Contains(l, "skip-replica-start") {
			cnfLines = append(cnfLines, strings.TrimSpace(l))
		}
	}
	t.Logf("%s: read_only=%v super_read_only=%v; Replica_IO_Running=%q Replica_SQL_Running=%q Source_Host=%q; "+
		"@@global.skip_replica_start=%s; persisted_variables %q; option file lines %q; init_file %q",
		label, ro, sro, io, sqlRunning, src, skip.String, persisted, cnfLines, initFile.String)
	return ro, sro, io, sqlRunning
}

// agentAgain is a fresh agent over the rig's pin directory (the earlier
// one stands stopped): Register, then the settling of a write-opening
// connection its promote record names, then one guard round.
func (r *promoteRig) agentAgain() *mysql.Driver {
	r.t.Helper()
	runner := jobs.NewRunner(&jobEvents{done: make(chan proto.JobDone, 4)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := &mysql.Driver{Host: r.replica.Host(), PinDir: r.dir, Jobs: runner}
	d.Register(commands.NewRegistry())
	for end := time.Now().Add(2 * time.Minute); d.PromoteRequestPending(); {
		if time.Now().After(end) {
			r.t.Fatal("the settling of the promote record's connection did not end")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := d.GuardTick(context.Background(), time.Now()); err != nil {
		r.t.Logf("guard round: %v", err)
	}
	return d
}

// TestRebootStateOfMarkerHolder (D3 Step 1 (c)) records, after mysqld
// starts by itself and before an agent touches it, and again after a
// fresh agent's start routine and one guard round, the state of a
// candidate holding a promote record.
func TestRebootStateOfMarkerHolder(t *testing.T) {
	// (i) the record written, the opening not sent (a crash at
	// "before-open"), mysqld restarted.
	t.Run("i", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		stop := crashAt(t, "before-open")
		if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
			t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
		}
		stop()
		rebootState(t, "(i) before the restart", r.replica)
		r.replica.Restart(t)
		time.Sleep(3 * time.Second)
		ro, sro, _, _ := rebootState(t, "(i) after mysqld started, before the agent", r.replica)
		if !ro || !sro {
			t.Errorf("STOP RULE (i): read_only=%v super_read_only=%v; want both ON", ro, sro)
		}
		r.agentAgain()
		rebootState(t, "(i) after the agent's start and one guard round", r.replica)
		t.Logf("(i) files: promoting %q, hold %q", pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile))
		// Rule 4 on a real mysqld (R140 M4): the agent found the locked
		// replica holding a promote record and wrote the hold record.
		if h, ok, err := r.d.Pins().ReadHold(); err != nil || !ok || h.Cause != mysql.HoldCauseFound || h.OldSource != r.source {
			t.Errorf("(i) hold after the agent's start: %+v, %v, %v; want cause found, old master %s", h, ok, err, r.source)
		}
	})

	// (ii) the agent ended between the record's write and STOP REPLICA
	// (step 3 had stopped the receiver); mysqld not stopped.
	t.Run("ii", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		execAll(t, r.rdb, "STOP REPLICA IO_THREAD")
		c, err := r.rdb.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		m := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source, At: time.Now().UTC().Truncate(time.Second)}
		if err := c.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&m.ConnID); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(context.Background(), "SELECT UNIX_TIMESTAMP() - CAST(VARIABLE_VALUE AS SIGNED) "+
			"FROM performance_schema.global_status WHERE VARIABLE_NAME = 'Uptime'").Scan(&m.Boot); err != nil {
			t.Fatal(err)
		}
		if err := r.d.Pins().WritePromoting(m); err != nil {
			t.Fatal(err)
		}
		// The agent process ends: its connection goes with it.
		c.Close()
		execAll(t, rootDB(t, r.replica), fmt.Sprintf("KILL %d", m.ConnID))
		ro, sro, _, _ := rebootState(t, "(ii) after the agent ended, mysqld running", r.replica)
		if !ro || !sro {
			t.Errorf("STOP RULE (ii): read_only=%v super_read_only=%v; want both ON", ro, sro)
		}
		r.agentAgain()
		rebootState(t, "(ii) after the agent's start and one guard round", r.replica)
	})

	// (iii) writes opened (both statements answered OK), cut before RESET
	// REPLICA ALL, mysqld restarted.
	t.Run("iii", func(t *testing.T) {
		r := openedCandidate(t)
		rebootState(t, "(iii) before the restart", r.replica)
		r.replica.Restart(t)
		time.Sleep(3 * time.Second)
		ro, sro, io, s := rebootState(t, "(iii) after mysqld started, before the agent", r.replica)
		if ro && !sro {
			t.Errorf("STOP RULE (iii): half locked (read_only ON, super_read_only OFF)")
		}
		if io != "No" || s != "No" {
			t.Errorf("STOP RULE (iii): IO %q, SQL %q; want both No", io, s)
		}
		r.agentAgain()
		ro2, sro2, io2, s2 := rebootState(t, "(iii) after the agent's start and one guard round", r.replica)
		if ro2 != ro || sro2 != sro || io2 != io || s2 != s {
			t.Errorf("STOP RULE (iii): the agent changed the opened candidate: before %v/%v %s/%s, after %v/%v %s/%s",
				ro, sro, io, s, ro2, sro2, io2, s2)
		}
	})
}

// holdRig is a driver over its own pin directory with MySQL standing in
// as fake (ReplicaStartFake), its log in logs. Files written before
// start() are there when Register runs.
type holdRig struct {
	t    *testing.T
	dir  string
	p    *mysql.Pins // the pin files, read and written beside the driver
	fake *mysql.ReplicaStartFake
	h    lazyHost
	d    *mysql.Driver
	reg  *commands.Registry
	logs *syncBuffer
}

func newHoldRig(t *testing.T, role string) *holdRig {
	t.Helper()
	dir := pinDir(t, role, promotingSource)
	fake := &mysql.ReplicaStartFake{ReadOnly: true, SuperReadOnly: true}
	t.Cleanup(mysql.UseReplicaStartFake(fake))
	return &holdRig{t: t, dir: dir, p: mustPins(t, dir), fake: fake, h: lazyHost{opened: &atomic.Int32{}, data: t.TempDir()}, logs: &syncBuffer{}}
}

// lockedMySQL makes the host answer the agent's own reads of the read-only
// flags as a held replica does: ON/ON, stored ON/ON. The load rule (spec
// 5.2a) reads them before a held mysql.startReplica reaches the proof, so a
// test that wants the proof to answer needs a MySQL that can be read. The
// proof's own reads still go to the ReplicaStartFake.
func (r *holdRig) lockedMySQL() {
	r.t.Helper()
	lh := newLdFake(true, true, "ON", "ON").host(r.t)
	lh.setOptions(r.t)
	r.h.Host, r.h.scripted = lh, true
}

// start runs Register: the hold the agent finds when it starts.
func (r *holdRig) start() {
	r.t.Helper()
	r.d = &mysql.Driver{Host: r.h, PinDir: r.dir, Logger: slog.New(slog.NewTextHandler(r.logs, nil)),
		SeenPath: filepath.Join(r.t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(r.t.TempDir(), "salvage")}
	r.reg = commands.NewRegistry()
	r.d.Register(r.reg)
}

// round is one guard round's hold part.
func (r *holdRig) round() { r.d.GuardHold(context.Background(), r.h) }

var holdMarkerAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func (r *holdRig) marker() mysql.Promoting {
	r.t.Helper()
	m := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt}
	if err := r.p.WritePromoting(m); err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *holdRig) hold() (mysql.Hold, bool) {
	r.t.Helper()
	h, ok, err := r.p.ReadHold()
	if err != nil {
		r.t.Fatal(err)
	}
	return h, ok
}

// files is the promote record's and the hold record's bytes ("" when
// absent).
func (r *holdRig) files() (promoting, hold string) {
	r.t.Helper()
	return pinFile(r.t, r.dir, mysql.PromotingFile), pinFile(r.t, r.dir, mysql.HoldFile)
}

// TestHoldRecordRoundTrip: the hold record is written in the pin
// directory and read back with every field, for each cause; none, a
// broken file and an unknown cause read as such.
func TestHoldRecordRoundTrip(t *testing.T) {
	dir := pinDir(t, "replica", promotingSource)
	p := mustPins(t, dir)
	if _, ok, err := p.ReadHold(); ok || err != nil {
		t.Fatalf("no record: %v, %v", ok, err)
	}
	for _, cause := range []string{mysql.HoldCauseRestore, mysql.HoldCauseCommand, mysql.HoldCauseRelock, mysql.HoldCauseFound} {
		if err := p.ClearHold(); err != nil {
			t.Fatal(err)
		}
		h := mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: cause}
		if err := p.WriteHold(h); err != nil {
			t.Fatal(err)
		}
		got, ok, err := p.ReadHold()
		if err != nil || !ok || got.OldSource != h.OldSource || !got.At.Equal(h.At) || got.Cause != h.Cause {
			t.Errorf("%s: read back %+v, %v, %v; want %+v", cause, got, ok, err, h)
		}
		if fi, err := os.Stat(filepath.Join(dir, mysql.HoldFile)); err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: file %v, %v; want mode 0644", cause, fi, err)
		}
	}
	if err := p.ClearHold(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := p.ReadHold(); ok || err != nil {
		t.Errorf("after ClearHold: %v, %v; want none", ok, err)
	}
	if err := p.ClearHold(); err != nil {
		t.Errorf("ClearHold without a record: %v", err)
	}
	for name, content := range map[string]string{
		"broken":        "{broken",
		"no time":       `{"old_source":"10.0.0.1:3306","cause":"found"}`,
		"unknown cause": `{"old_source":"10.0.0.1:3306","at":"2026-12-01T10:00:00Z","cause":"later"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, mysql.HoldFile), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := p.ReadHold(); err == nil || ok {
			t.Errorf("%s record read as %v, %v; want an error", name, ok, err)
		}
	}
}

// TestWriteHoldKeepsFirstTime: a hold record already on file keeps its
// At when written again; its cause and old master are the new ones.
func TestWriteHoldKeepsFirstTime(t *testing.T) {
	p := mustPins(t, pinDir(t, "replica", promotingSource))
	if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: "10.0.0.2:3306", At: holdMarkerAt.Add(time.Hour), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := p.ReadHold()
	if err != nil || !ok || !got.At.Equal(holdMarkerAt) || got.Cause != mysql.HoldCauseRelock || got.OldSource != "10.0.0.2:3306" {
		t.Errorf("after a rewrite: %+v, %v, %v; want At %v kept, cause relock, old master 10.0.0.2:3306", got, ok, err, holdMarkerAt)
	}
}

// TestHoldFileSynced: WriteHold and WriteFoundHold both write through the
// one write body, the pin files' synced write (writeJSON: a temporary
// file synced, renamed, the directory synced), and leave no temporary
// file.
func TestHoldFileSynced(t *testing.T) {
	dir := pinDir(t, "replica", promotingSource)
	p := mustPins(t, dir)
	var paths []string
	t.Cleanup(mysql.SetHoldWrite(func(path string, v any, write func(string, any) error) error {
		paths = append(paths, path)
		return write(path, v)
	}))
	if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHold(); err != nil {
		t.Fatal(err)
	}
	m := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt}
	if err := p.WritePromoting(m); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.WriteFoundHold(m, holdMarkerAt.Add(time.Minute)); !ok || err != nil {
		t.Fatalf("WriteFoundHold = %v, %v", ok, err)
	}
	want := filepath.Join(dir, mysql.HoldFile)
	if len(paths) != 2 || paths[0] != want || paths[1] != want {
		t.Errorf("writes through the synced write: %q; want two of %s", paths, want)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temporary file left: %s", e.Name())
		}
	}
}

// TestTextOldUnreadEndsWithP139: textOldUnread ends with P139; the three
// other heads of ownWritesHeld keep today's text, textNothingByHand
// included.
func TestTextOldUnreadEndsWithP139(t *testing.T) {
	const key, uuid = "10.0.0.1:3306", "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	done := "Promote dibatalkan; replikasi tidak dijalankan kembali."
	want := "master lama " + key + " tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi " +
		"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, " + uuid + "). " + done +
		" Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel"
	if got := mysql.TextOldUnread(key, uuid, done); got != want {
		t.Errorf("textOldUnread\n got %q\nwant %q", got, want)
	}
	byHand := "Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan; hubungi administrator MySQL " +
		"untuk mencocokkan data kedua server"
	if mysql.TextNothingByHand != byHand {
		t.Errorf("textNothingByHand changed: %q", mysql.TextNothingByHand)
	}
	tail := ": kedua server bisa berisi tulisan yang berbeda. " + done + " " + byHand
	for _, c := range []struct{ name, got, want string }{
		{"own writes", mysql.DivergedText(mysql.OwnWritesHead(key, uuid+":1", false), done),
			"server ini memuat transaksi yang tidak ada di master lama " + key + " (" + uuid + ":1)" + tail},
		{"own set unreadable", mysql.DivergedText(mysql.OwnSetUnreadHead(key, "x"), done),
			"gtid_executed server ini tidak bisa dibaca (x), jadi tidak bisa dipastikan apakah server ini memuat tulisan " +
				"yang tidak ada di master lama " + key + tail},
		{"comparison failed", mysql.DivergedText(mysql.CompareFailedHead(key, "y"), done),
			"gtid_executed master lama " + key + " terbaca, tetapi tidak bisa dibandingkan dengan gtid_executed server ini " +
				"(y), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di master lama itu" + tail},
	} {
		if c.got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, c.got, c.want)
		}
	}
}

// TestFoundHoldWhateverReplicationDoes (rule 4): a replica pin, a
// readable promote record, both flags ON and no promote request: the hold
// record is written with HoldCauseFound and the record's old master, when
// the agent starts and at a guard round, whatever replication does.
func TestFoundHoldWhateverReplicationDoes(t *testing.T) {
	channels := map[string]*proto.ReplicaStatus{
		"running":    {IORunning: "Yes", SQLRunning: "Yes"},
		"connecting": {IORunning: "Connecting", SQLRunning: "Yes"},
		"stopped":    {IORunning: "No", SQLRunning: "No"},
		"no channel": nil,
	}
	for name, ch := range channels {
		for _, when := range []string{"start", "round"} {
			r := newHoldRig(t, "replica")
			r.fake.Channel = ch
			if when == "start" {
				r.marker()
				r.start()
			} else {
				r.start()
				if _, ok := r.hold(); ok {
					t.Fatalf("%s: a hold without a promote record", name)
				}
				r.marker()
				r.round()
			}
			h, ok := r.hold()
			if !ok || h.Cause != mysql.HoldCauseFound || h.OldSource != promotingSource || h.At.IsZero() {
				t.Errorf("%s, %s: hold %+v, %v; want found, %s", name, when, h, ok, promotingSource)
			}
		}
	}
}

// TestFoundHoldNotWhilePromotePending: a promote request read (the
// session's read path) and not answered: no hold, at start or at a round.
func TestFoundHoldNotWhilePromotePending(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	r.marker()
	r.reg.NoteRead("mysql.promote")
	r.round()
	if _, ok := r.hold(); ok {
		t.Error("hold written while a promote request is pending")
	}
	if !r.d.PromoteRequestPending() {
		t.Fatal("the request is not counted")
	}
	r.reg.NoteAnswered("mysql.promote", false)
	r.round()
	if _, ok := r.hold(); !ok {
		t.Error("no hold once the request was answered")
	}
}

// TestFoundHoldNotWhenWritableOrHalfLocked: a server that applications or
// SUPER accounts can write to is not held here.
func TestFoundHoldNotWhenWritableOrHalfLocked(t *testing.T) {
	for _, f := range []struct{ ro, sro bool }{{false, false}, {true, false}, {false, true}} {
		r := newHoldRig(t, "replica")
		r.fake.ReadOnly, r.fake.SuperReadOnly = f.ro, f.sro
		r.marker()
		r.start()
		r.round()
		if _, ok := r.hold(); ok {
			t.Errorf("read_only=%v super_read_only=%v: held", f.ro, f.sro)
		}
	}
}

// TestFoundHoldNotWhenMarkerUnreadable: an unreadable promote record
// writes no hold record (P108 refuses there); the read failure is logged.
func TestFoundHoldNotWhenMarkerUnreadable(t *testing.T) {
	r := newHoldRig(t, "replica")
	if err := os.WriteFile(filepath.Join(r.dir, mysql.PromotingFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.round()
	if got := pinFile(t, r.dir, mysql.HoldFile); got != "" {
		t.Errorf("hold written over an unreadable promote record: %s", got)
	}
	// Rule 4's own line (R140 M4), not the start's settling, which logs
	// the file's path too.
	if !strings.Contains(r.logs.String(), "promote record cannot be read; no hold record is written") {
		t.Errorf("rule 4 does not log the unreadable promote record:\n%s", r.logs.String())
	}
}

// TestFoundHoldRetriedUntilMySQLAnswers: MySQL down, then the flags
// unreadable: nothing written; the next round with MySQL answering holds.
func TestFoundHoldRetriedUntilMySQLAnswers(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.h.down = true
	r.marker()
	r.start()
	r.round()
	if _, ok := r.hold(); ok {
		t.Fatal("held with MySQL down")
	}
	r.h.down = false
	r.d.Host = r.h
	r.fake.FlagsErr = errors.New("flags unreadable (test)")
	r.round()
	if _, ok := r.hold(); ok {
		t.Fatal("held with the flags unread")
	}
	r.fake.FlagsErr = nil
	r.round()
	if _, ok := r.hold(); !ok {
		t.Error("not held once MySQL answered")
	}
}

// TestFoundHoldKeepsExistingRecord: a hold record already on file is not
// replaced (At and Cause stay).
func TestFoundHoldKeepsExistingRecord(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.marker()
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	_, before := r.files()
	r.start()
	r.round()
	if _, after := r.files(); after != before {
		t.Errorf("hold record\n%s\nbefore\n%s", after, before)
	}
}

// TestFoundHoldWriteOnlyOverSameMarker: WriteFoundHold writes nothing,
// without an error, when the promote record on file differs from the one
// seen (another At), is gone, or a hold record is already on file.
func TestFoundHoldWriteOnlyOverSameMarker(t *testing.T) {
	seen := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt}
	for name, setup := range map[string]func(p *mysql.Pins){
		"another At": func(p *mysql.Pins) {
			m := seen
			m.At = seen.At.Add(time.Second)
			if err := p.WritePromoting(m); err != nil {
				t.Fatal(err)
			}
		},
		"another connection": func(p *mysql.Pins) {
			m := seen
			m.ConnID = 7
			if err := p.WritePromoting(m); err != nil {
				t.Fatal(err)
			}
		},
		"same except the mark": func(p *mysql.Pins) {
			m := seen
			m.Opened = true
			if err := p.WritePromoting(m); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(p *mysql.Pins) {},
		"held": func(p *mysql.Pins) {
			if err := p.WritePromoting(seen); err != nil {
				t.Fatal(err)
			}
			if err := p.WriteHold(mysql.Hold{OldSource: "10.0.0.9:3306", At: holdMarkerAt, Cause: mysql.HoldCauseCommand}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		dir := pinDir(t, "replica", promotingSource)
		p := mustPins(t, dir)
		setup(p)
		bp, bh := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile)
		written, err := p.WriteFoundHold(seen, holdMarkerAt.Add(time.Hour))
		if written || err != nil {
			t.Errorf("%s: WriteFoundHold = %v, %v; want false, nil", name, written, err)
		}
		if ap, ah := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile); ap != bp || ah != bh {
			t.Errorf("%s: files changed: promoting %q -> %q, hold %q -> %q", name, bp, ap, bh, ah)
		}
	}
	// The same record: written, with the old master of the record.
	dir := pinDir(t, "replica", promotingSource)
	p := mustPins(t, dir)
	if err := p.WritePromoting(seen); err != nil {
		t.Fatal(err)
	}
	read, _, _ := p.ReadPromoting()
	if written, err := p.WriteFoundHold(read, holdMarkerAt.Add(time.Hour)); !written || err != nil {
		t.Fatalf("same record: WriteFoundHold = %v, %v", written, err)
	}
	if h, ok, err := p.ReadHold(); !ok || err != nil || h.Cause != mysql.HoldCauseFound || h.OldSource != promotingSource ||
		!h.At.Equal(holdMarkerAt.Add(time.Hour)) {
		t.Errorf("hold %+v, %v, %v", h, ok, err)
	}
}

// TestWriteHoldClearsOpenedMark (D13a): every write of the hold record,
// WriteHold and WriteFoundHold, removes the "opened" mark from the promote
// record on file and nothing else of it; without a promote record none is
// made; an unreadable one is left as it is.
func TestWriteHoldClearsOpenedMark(t *testing.T) {
	marked := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt, ConnID: 9, Boot: 77, Opened: true}
	want := marked
	want.Opened = false
	hold := mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseCommand}
	for name, write := range map[string]func(p *mysql.Pins) error{
		"WriteHold": func(p *mysql.Pins) error { return p.WriteHold(hold) },
		"WriteFoundHold": func(p *mysql.Pins) error {
			seen, _, err := p.ReadPromoting()
			if err != nil {
				return err
			}
			written, err := p.WriteFoundHold(seen, holdMarkerAt)
			if err == nil && !written {
				err = errors.New("not written")
			}
			return err
		},
	} {
		dir := pinDir(t, "replica", promotingSource)
		p := mustPins(t, dir)
		if err := p.WritePromoting(marked); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := p.ReadPromoting(); got != marked {
			t.Fatalf("%s: mark did not round-trip: %+v", name, got)
		}
		if err := write(p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, ok, err := p.ReadPromoting(); err != nil || !ok || got != want {
			t.Errorf("%s: promote record after the hold = %+v, %v, %v; want %+v", name, got, ok, err, want)
		}
		if _, ok, err := p.ReadHold(); !ok || err != nil {
			t.Errorf("%s: no hold written: %v, %v", name, ok, err)
		}
	}
	// No promote record: none is made.
	dir := pinDir(t, "replica", promotingSource)
	p := mustPins(t, dir)
	if err := p.WriteHold(hold); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.PromotingFile); got != "" {
		t.Errorf("a promote record made by a hold write: %s", got)
	}
	// Unreadable: left as it is, the hold written.
	dir = pinDir(t, "replica", promotingSource)
	p = mustPins(t, dir)
	if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(hold); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.PromotingFile); got != "{broken" {
		t.Errorf("unreadable promote record rewritten: %q", got)
	}
}

// TestFoundHoldAsksMySQLOnlyWithMarker: without a promote record, and
// with a hold record already on file, the check opens no MySQL connection.
func TestFoundHoldAsksMySQLOnlyWithMarker(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	r.round()
	if n := r.h.opened.Load(); n != 0 {
		t.Errorf("no promote record: MySQL opened %d times", n)
	}
	r.marker()
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	r.round()
	if n := r.h.opened.Load(); n != 0 || len(r.fake.Take()) != 0 {
		t.Errorf("hold record on file: MySQL opened %d times", n)
	}
}

// TestHoldClearedOnMasterPinKeptOnQuarantinedAndUnassigned: at start and
// at a round, a hold record on a master pin is removed; on a quarantined
// or unassigned pin both records stay as they are, and none is written.
func TestHoldClearedOnMasterPinKeptOnQuarantinedAndUnassigned(t *testing.T) {
	for _, role := range []string{"master", "quarantined", "unassigned"} {
		for _, when := range []string{"start", "round"} {
			r := newHoldRig(t, role)
			r.marker()
			if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
				t.Fatal(err)
			}
			bp, bh := r.files()
			if when == "round" {
				r.start()
				// Written again after the start's clean-up: the round's own.
				if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
					t.Fatal(err)
				}
				r.round()
			} else {
				r.start()
			}
			ap, ah := r.files()
			switch {
			case role == "master" && (ah != "" || ap != bp):
				t.Errorf("%s, %s: hold %q, promoting %q; want the hold removed, the promote record kept", role, when, ah, ap)
			case role != "master" && (ah != bh || ap != bp):
				t.Errorf("%s, %s: files changed: hold %q -> %q, promoting %q -> %q", role, when, bh, ah, bp, ap)
			}
		}
		// No hold is written on these pins either.
		r := newHoldRig(t, role)
		r.marker()
		r.start()
		r.round()
		if _, ok := r.hold(); ok {
			t.Errorf("%s: a hold written", role)
		}
	}
}

// TestFoundHoldNotAcrossPromote (R117/R3): a promote request that crosses
// the guard's check, entering through the session's read path.
func TestFoundHoldNotAcrossPromote(t *testing.T) {
	// (a) at "found-read" a mysql.promote is read and ends: its restore
	// removes the promote record and runs replication again.
	t.Run("a", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		stop := crashAt(t, "before-open")
		if d := r.run(r.params(proto.PromotePlanned)); d.OK || !strings.Contains(d.Error, "crash at before-open") {
			t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
		}
		stop()
		// A planned promote whose lock margin is gone: refused at step 4,
		// restored (the record removed, replication started). Its handler
		// takes promoteMu (releaseForPromote), which the round holds, so it
		// is read inside the round and ends after it.
		p := r.params(proto.PromotePlanned)
		none := 0
		p.LockRemainingSec = &none
		raw := mustJSON(t, p)
		ran := false
		answered := make(chan proto.Response, 1)
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage != "found-read" || ran {
				return
			}
			ran = true
			r.reg.NoteRead("mysql.promote")
			go func() {
				resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.promote", Params: raw})
				r.reg.NoteAnswered("mysql.promote", resp.OK)
				answered <- resp
			}()
		}))
		r.d.GuardHold(context.Background(), r.replica.Host())
		if !ran {
			t.Fatal("the guard did not reach found-read")
		}
		if got := pinFile(t, r.dir, mysql.HoldFile); got != "" {
			t.Errorf("hold written in the round a promote request crossed: %s", got)
		}
		select {
		case resp := <-answered:
			if !resp.OK {
				t.Fatalf("the crossing promote was refused: %q", respText(resp))
			}
		case <-time.After(2 * time.Minute):
			t.Fatal("the crossing promote was not answered")
		}
		select {
		case d := <-r.ev.done:
			mysql.SkipIfLegacyRefused(t, d.Error)
			if d.OK || !strings.Contains(d.Error, "tenggat kunci master hampir habis") {
				t.Errorf("the crossing promote = ok %v, %q; want the lock margin refusal", d.OK, d.Error)
			}
		case <-time.After(5 * time.Minute):
			t.Fatal("the crossing promote did not end")
		}
		// The next round, the promote ended: nothing left to hold.
		r.d.GuardHold(context.Background(), r.replica.Host())
		if got := pinFile(t, r.dir, mysql.HoldFile); got != "" {
			t.Errorf("hold written across a promote that ended: %s", got)
		}
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("promote record left by the restore: %s", got)
		}
		waitReplState(t, r.rdb, "receiver ON, applier ON")
	})
	// (b) at "before-hold" a mysql.promote is read and still runs.
	t.Run("b", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.start()
		r.marker() // after the start check, which would hold it
		bp, _ := r.files()
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage == "before-hold" {
				r.reg.NoteRead("mysql.promote")
			}
		}))
		r.round()
		if ap, ah := r.files(); ah != "" || ap != bp {
			t.Errorf("hold %q, promoting %q (before %q); want no hold, the record unchanged", ah, ap, bp)
		}
	})
	// (d) at "before-hold" the running promote marks its record "opened"
	// (no promote request in sight): the record is no longer the one the
	// guard read, so no hold is written and the mark stays.
	t.Run("d", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.start()
		r.marker() // after the start check, which would hold it
		marked := false
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage == "before-hold" && !marked {
				marked = true
				if err := r.p.MarkPromotingOpened(); err != nil {
					t.Error(err)
				}
			}
		}))
		r.round()
		if !marked {
			t.Fatal("the guard did not reach before-hold")
		}
		if m, ok, err := r.p.ReadPromoting(); err != nil || !ok || !m.Opened {
			t.Errorf("promote record = %+v, %v, %v; want the mark kept", m, ok, err)
		}
		if _, ok := r.hold(); ok {
			t.Error("hold written over a record marked since the read")
		}
	})
	// (c) at "before-hold" a mysql.promote is read and already answered
	// (refused at the gate, the record untouched): no hold in this round,
	// one in the next.
	t.Run("c", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.start()
		r.marker() // after the start check, which would hold it
		bp, _ := r.files()
		answered := false
		t.Cleanup(mysql.SetGuardRaceHook(func(stage string) {
			if stage != "before-hold" || answered {
				return
			}
			answered = true
			r.reg.NoteRead("mysql.promote")
			resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.promote", Params: []byte(`{"mode":"x"}`)})
			r.reg.NoteAnswered("mysql.promote", resp.OK)
			if resp.OK {
				t.Error("the crossing promote was not refused")
			}
		}))
		r.round()
		if !answered {
			t.Fatal("the guard did not reach before-hold")
		}
		if ap, ah := r.files(); ah != "" || ap != bp {
			t.Errorf("same round: hold %q, promoting %q (before %q); want no hold", ah, ap, bp)
		}
		r.round()
		if h, ok := r.hold(); !ok || h.Cause != mysql.HoldCauseFound {
			t.Errorf("next round: hold %+v, %v; want found", h, ok)
		}
	})
}

// TestReplicaStartOffWantedForHold (rule 10): a hold record without a
// promote record wants skip_replica_start, as does an unreadable hold
// record; with both gone it is not wanted, and the guard releases it.
func TestReplicaStartOffWantedForHold(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.start()
	if r.p.ReplicaStartOffWanted() {
		t.Fatal("wanted with no record")
	}
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	if !r.p.ReplicaStartOffWanted() {
		t.Error("hold record without a promote record: not wanted")
	}
	r.d.GuardReplicaStart(context.Background(), r.h)
	if !r.fake.IsStored() {
		t.Errorf("hold record: the guard did not persist skip_replica_start: %q", r.fake.Take())
	}
	if err := os.WriteFile(filepath.Join(r.dir, mysql.HoldFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !r.p.ReplicaStartOffWanted() {
		t.Error("unreadable hold record: not wanted")
	}
	if err := r.p.ClearHold(); err != nil {
		t.Fatal(err)
	}
	if r.p.ReplicaStartOffWanted() {
		t.Error("both records gone: still wanted")
	}
	r.d.GuardReplicaStart(context.Background(), r.h)
	if r.fake.IsStored() {
		t.Error("both records gone: the guard did not release skip_replica_start")
	}
}

// TestSetRoleToMasterKeepsReplicaStartOffWhileChannel (R124/F1): root's
// set-role master on a holder of both records with the value persisted
// and a channel configured removes both records; the guard sends no RESET
// PERSIST while the channel stays, and releases once it is gone.
func TestSetRoleToMasterKeepsReplicaStartOffWhileChannel(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.fake.Channel = &proto.ReplicaStatus{IORunning: "No", SQLRunning: "No", SourceHost: "10.0.0.1", SourcePort: 3306}
	r.marker()
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.d.GuardReplicaStart(context.Background(), r.h)
	if !r.fake.IsStored() {
		t.Fatal("value not persisted before set-role")
	}
	r.fake.Take()
	if err := mustPins(t, r.dir).SetRole("master"); err != nil {
		t.Fatal(err)
	}
	if p, h := r.files(); p != "" || h != "" {
		t.Fatalf("after set-role master: promoting %q, hold %q; want both gone", p, h)
	}
	r.round()
	r.d.GuardReplicaStart(context.Background(), r.h)
	if got := r.fake.Take(); slices.Contains(got, resetSkip) || !r.fake.IsStored() {
		t.Errorf("channel still there: MySQL saw %q, stored %v; want no RESET PERSIST", got, r.fake.IsStored())
	}
	if _, ok, _ := r.d.Pins().ReadReplicaStartOff(); !ok {
		t.Error("file removed while the channel stays")
	}
	r.fake.Channel = nil
	r.d.GuardReplicaStart(context.Background(), r.h)
	if got := r.fake.Take(); !slices.Contains(got, resetSkip) || r.fake.IsStored() {
		t.Errorf("channel gone: MySQL saw %q; want RESET PERSIST", got)
	}
	if _, ok, _ := r.d.Pins().ReadReplicaStartOff(); ok {
		t.Error("file left after the release")
	}
}

// TestSetRoleToMasterClearsHoldAndPromoting: root's set-role master (P134k)
// removes both records.
func TestSetRoleToMasterClearsHoldAndPromoting(t *testing.T) {
	r := newHoldRig(t, "replica")
	r.marker()
	if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	if err := mustPins(t, r.dir).SetRole("master"); err != nil {
		t.Fatal(err)
	}
	if p, h := r.files(); p != "" || h != "" {
		t.Errorf("after set-role master: promoting %q, hold %q; want both gone", p, h)
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role %q", got)
	}
}

// TestSetRoleToQuarantinedOrUnassignedKeepsBoth (R115/B2): set-role
// quarantined or unassigned from a replica keeps both records byte for
// byte.
func TestSetRoleToQuarantinedOrUnassignedKeepsBoth(t *testing.T) {
	for _, role := range []string{"quarantined", "unassigned"} {
		r := newHoldRig(t, "replica")
		r.marker()
		if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
			t.Fatal(err)
		}
		bp, bh := r.files()
		if err := mustPins(t, r.dir).SetRole(role); err != nil {
			t.Fatal(err)
		}
		if ap, ah := r.files(); ap != bp || ah != bh || ap == "" || ah == "" {
			t.Errorf("set-role %s: promoting %q -> %q, hold %q -> %q; want both kept", role, bp, ap, bh, ah)
		}
	}
}

// TestSetRoleReplicaToReplicaKeepsHold: set-role replica on a replica
// keeps the hold record (and a promote record) byte for byte.
func TestSetRoleReplicaToReplicaKeepsHold(t *testing.T) {
	for _, withMarker := range []bool{false, true} {
		r := newHoldRig(t, "replica")
		if withMarker {
			r.marker()
		}
		if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
			t.Fatal(err)
		}
		bp, bh := r.files()
		if err := mustPins(t, r.dir).SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		if ap, ah := r.files(); ap != bp || ah != bh {
			t.Errorf("marker %v: promoting %q -> %q, hold %q -> %q; want both kept", withMarker, bp, ap, bh, ah)
		}
	}
}

// TestQuarantineThenReplicaIsHeldAgain (R115/B2): set-role quarantined,
// then set-role replica (P57's undo): both records byte for byte as
// before; without a hold record before, one guard round writes it.
func TestQuarantineThenReplicaIsHeldAgain(t *testing.T) {
	for _, held := range []bool{true, false} {
		r := newHoldRig(t, "replica")
		r.marker()
		if held {
			if err := r.p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
				t.Fatal(err)
			}
		}
		r.start()
		bp, bh := r.files()
		if !held {
			// The start's own check holds it: removed, so that the round
			// after the undo is the one that writes it.
			if err := r.p.ClearHold(); err != nil {
				t.Fatal(err)
			}
			bh = ""
		}
		cli := mustPins(t, r.dir)
		if err := cli.SetRole("quarantined"); err != nil {
			t.Fatal(err)
		}
		r.round()
		if err := cli.SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		if ap, ah := r.files(); ap != bp || ah != bh {
			t.Errorf("held %v: after quarantined then replica: promoting %q -> %q, hold %q -> %q", held, bp, ap, bh, ah)
		}
		r.round()
		if h, ok := r.hold(); !ok {
			t.Errorf("held %v: no hold after one guard round", held)
		} else if !held && h.Cause != mysql.HoldCauseFound {
			t.Errorf("hold %+v; want found", h)
		}
	}
}

// TestSettleRebuiltClearsHold: the end of an approved rebuild of a
// quarantined server removes the hold record with the promote record.
func TestSettleRebuiltClearsHold(t *testing.T) {
	dir := pinDir(t, "quarantined", promotingSource)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	if settled, err := p.SettleRebuilt("10.0.0.1", 3306); !settled || err != nil {
		t.Fatalf("SettleRebuilt = %v, %v", settled, err)
	}
	if pr, h := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("after the settled rebuild: promoting %q, hold %q; want both gone", pr, h)
	}
}

// wantRestoreHold checks the hold record a restore that held wrote: the
// cause, the old master, a time within the run.
func (r *promoteRig) wantRestoreHold(what string, from time.Time) {
	r.t.Helper()
	h, ok, err := r.d.Pins().ReadHold()
	if err != nil || !ok || h.Cause != mysql.HoldCauseRestore || h.OldSource != r.source ||
		h.At.Before(from.Truncate(time.Second)) || h.At.After(time.Now()) {
		r.t.Errorf("%s: hold %+v, %v, %v; want cause restore, old master %s, written during the run", what, h, ok, err, r.source)
	}
}

// emergencyHeld runs an emergency promote on r whose old master answers a
// probe again after the relay-log step (the cancel) and reads as peer
// then: the restore's check decides.
func emergencyHeld(t *testing.T, r *promoteRig, peer *fakePeer, at mysql.PeerState) proto.JobDone {
	t.Helper()
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	peer.set(at)
	probes := 0
	t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		if probes++; probes <= 3 {
			return errors.New("dial tcp: connection refused")
		}
		return nil
	}))
	return r.run(r.params(proto.PromoteEmergency))
}

// TestRestoreHoldWritesRecord (rule 1): every cause of ownWritesHeld's
// hold writes the hold record (HoldCauseRestore, the old master) before
// the job's error returns.
func TestRestoreHoldWritesRecord(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	unread := mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	stoppedRig := func(t *testing.T) (*promoteRig, *fakePeer) {
		r, peer := ownTxRigMarked(t, locked, false)
		execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
		return r, peer
	}
	t.Run("own transactions", func(t *testing.T) {
		r, peer := stoppedRig(t)
		from := time.Now()
		at := locked
		at.GTIDExecuted = gtidExecuted(t, r.mdb)
		d := emergencyHeld(t, r, peer, at)
		if d.OK || !strings.Contains(d.Error, "server ini memuat transaksi yang tidak ada di master lama") {
			t.Fatalf("promote = ok %v, %q; want the own-transactions hold", d.OK, d.Error)
		}
		r.wantRestoreHold("own transactions", from)
	})
	t.Run("comparison failed", func(t *testing.T) {
		r, peer := stoppedRig(t)
		from := time.Now()
		at := locked
		at.GTIDExecuted = "bukan-set-gtid"
		d := emergencyHeld(t, r, peer, at)
		if d.OK || !strings.Contains(d.Error, "tetapi tidak bisa dibandingkan dengan gtid_executed server ini") {
			t.Fatalf("promote = ok %v, %q; want the comparison hold", d.OK, d.Error)
		}
		r.wantRestoreHold("comparison failed", from)
	})
	t.Run("own set unread", func(t *testing.T) {
		r, peer := stoppedRig(t)
		from := time.Now()
		t.Cleanup(mysql.SetOwnSetRead(func(context.Context, *sql.DB) (string, string, error) {
			return "", "", errors.New("invalid connection (test)")
		}))
		d := emergencyHeld(t, r, peer, unread)
		if d.OK || !strings.Contains(d.Error, "gtid_executed server ini tidak bisa dibaca (invalid connection (test))") {
			t.Fatalf("promote = ok %v, %q; want the own-set hold", d.OK, d.Error)
		}
		r.wantRestoreHold("own set unread", from)
	})
	oldUnread := "gtid_executed server ini memuat UUID server ini sendiri"
	t.Run("old master unread, replication stopped", func(t *testing.T) {
		r, peer := stoppedRig(t)
		from := time.Now()
		d := emergencyHeld(t, r, peer, unread)
		if d.OK || !strings.Contains(d.Error, oldUnread) {
			t.Fatalf("promote = ok %v, %q; want textOldUnread", d.OK, d.Error)
		}
		r.wantRestoreHold("replication stopped", from)
		if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
			t.Errorf("promote record %s; want none (the run wrote none)", got)
		}
	})
	t.Run("old master unread, earlier record", func(t *testing.T) {
		r := formerMasterRig(t)
		t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState { return unread }))
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
			At: time.Now().UTC().Truncate(time.Second)}); err != nil {
			t.Fatal(err)
		}
		r.masterDown()
		waitReplState(t, r.rdb, "receiver CONNECTING, applier ON")
		from := time.Now()
		d := emergencyHeld(t, r, &fakePeer{}, unread)
		if d.OK || !strings.Contains(d.Error, oldUnread) {
			t.Fatalf("promote = ok %v, %q; want textOldUnread", d.OK, d.Error)
		}
		r.wantRestoreHold("earlier record", from)
		if got := pinFile(t, r.dir, mysql.PromotingFile); got == "" {
			t.Error("the earlier promote record is gone")
		}
	})
	t.Run("old master unread, opening sent", func(t *testing.T) {
		r := formerMasterRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
			if q == "SET PERSIST read_only = OFF" {
				q = "SET PERSIST read_only = 'tidak'" // an error packet (1231)
			}
			_, err := c.ExecContext(ctx, q)
			return err
		}))
		var mu sync.Mutex
		reads := 0
		t.Cleanup(mysql.SetReadPeer(func(ctx context.Context, c proto.PeerCred, d time.Duration) mysql.PeerState {
			mu.Lock()
			reads++
			n := reads
			mu.Unlock()
			if n <= 2 {
				return mysql.ReadPeer(ctx, c, d)
			}
			return unread
		}))
		p := r.params(proto.PromotePlanned)
		left := 600
		p.LockRemainingSec = &left
		from := time.Now()
		d := r.run(p)
		if d.OK || !strings.Contains(d.Error, oldUnread) {
			t.Fatalf("promote = ok %v, %q; want textOldUnread", d.OK, d.Error)
		}
		r.wantRestoreHold("opening sent", from)
		if got := pinFile(t, r.dir, mysql.PromotingFile); got == "" {
			t.Error("this run's promote record is gone")
		}
	})
}

// TestRestoreStartsReplicationClearsBoth (rule 5): a restore that starts
// replication again removes the hold record and the promote record.
func TestRestoreStartsReplicationClearsBoth(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromotePlanned, OldSource: r.source,
		At: time.Now().UTC().Truncate(time.Second), Nonce: r.nonce}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Fatal(err)
	}
	p := r.params(proto.PromotePlanned)
	none := 0
	p.LockRemainingSec = &none
	d := r.run(p)
	if d.OK || !strings.Contains(d.Error, "tenggat kunci master hampir habis") {
		t.Fatalf("promote = ok %v, %q; want the lock margin refusal", d.OK, d.Error)
	}
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("after the restore: promoting %q, hold %q; want both gone", pr, h)
	}
	waitReplState(t, r.rdb, "receiver ON, applier ON")
}

// TestFinishPromoteClearsHold (rule 5): a promote run to its end removes
// the hold record with the promote record.
func TestFinishPromoteClearsHold(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
		t.Fatal(err)
	}
	r.wantPromoted(promoteResult(t, r.run(r.params(proto.PromotePlanned))), proto.PromotePlanned)
	if pr, h := pinFile(t, r.dir, mysql.PromotingFile), pinFile(t, r.dir, mysql.HoldFile); pr != "" || h != "" {
		t.Errorf("after the promote: promoting %q, hold %q; want both gone", pr, h)
	}
}

// setReadOnlyRig is a writable MySQL whose agent pins it replica of
// promotingSource.
func setReadOnlyRig(t *testing.T) (*pinRig, *testmysql.Instance, string) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "replica", promotingSource)
	return newPinRig(t, inst.Host(), dir), inst, dir
}

// TestRelockOverPromoteRecordHolds (rule 2): mysql.setReadOnly on, on a
// replica pin whose read_only reads OFF and that holds a readable promote
// record, writes the hold record (relock, the record's old master) before
// the lock statements.
func TestRelockOverPromoteRecordHolds(t *testing.T) {
	r, inst, dir := setReadOnlyRig(t)
	if err := mustPins(t, dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource,
		At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	db := rootDB(t, inst)
	lockedAtWrite := -1
	t.Cleanup(mysql.SetHoldWrite(func(path string, v any, write func(string, any) error) error {
		if err := db.QueryRow("SELECT @@global.read_only").Scan(&lockedAtWrite); err != nil {
			t.Error(err)
		}
		return write(path, v)
	}))
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("mysql.setReadOnly on = %q", respText(resp))
	}
	h, ok, err := mustPins(t, dir).ReadHold()
	if err != nil || !ok || h.Cause != mysql.HoldCauseRelock || h.OldSource != promotingSource {
		t.Errorf("hold %+v, %v, %v; want relock, %s", h, ok, err, promotingSource)
	}
	if lockedAtWrite != 0 {
		t.Errorf("read_only when the hold was written = %d; want 0 (before the lock statements)", lockedAtWrite)
	}
	if sro, ro := readOnly(t, db); !sro || !ro {
		t.Errorf("after the command: super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
}

// TestRelockWithoutPromoteRecordDoesNotHold (rule 2): without a promote
// record (the load steps send the same command) no hold record; with an
// unreadable one the command runs as today, without a hold record, and
// the read failure is logged.
func TestRelockWithoutPromoteRecordDoesNotHold(t *testing.T) {
	r, inst, dir := setReadOnlyRig(t)
	logs := &syncBuffer{}
	r.d.Logger = slog.New(slog.NewTextHandler(logs, nil))
	db := rootDB(t, inst)
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("mysql.setReadOnly on = %q", respText(resp))
	}
	if got := pinFile(t, dir, mysql.HoldFile); got != "" {
		t.Errorf("no promote record: hold %s", got)
	}
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("unreadable record: mysql.setReadOnly on = %q", respText(resp))
	}
	if got := pinFile(t, dir, mysql.HoldFile); got != "" {
		t.Errorf("unreadable promote record: hold %s", got)
	}
	if sro, ro := readOnly(t, db); !sro || !ro {
		t.Errorf("unreadable record: super_read_only=%v read_only=%v; want both ON", sro, ro)
	}
	if !strings.Contains(logs.String(), mysql.PromotingFile) {
		t.Errorf("the unreadable promote record is not logged:\n%s", logs.String())
	}
}

// TestRelockOnAlreadyReadOnlyDoesNotHold (rule 2): read_only already ON:
// no hold record, even with a promote record.
func TestRelockOnAlreadyReadOnlyDoesNotHold(t *testing.T) {
	r, inst, dir := setReadOnlyRig(t)
	execAll(t, rootDB(t, inst), "SET GLOBAL read_only = ON")
	if err := mustPins(t, dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource,
		At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("mysql.setReadOnly on = %q", respText(resp))
	}
	if got := pinFile(t, dir, mysql.HoldFile); got != "" {
		t.Errorf("hold %s; want none", got)
	}
}

// TestPromoteRequestsSeenNeverGoesDown: the count goes up at the session's
// read, at the job's start and at the settling at agent start, and never
// down when a unit ends.
func TestPromoteRequestsSeenNeverGoesDown(t *testing.T) {
	inst := newPendingInstance(t)
	r := newPendingRig(t, inst, pinDir(t, "replica", pendingSource))
	if n := r.d.PromoteRequestsSeen(); n != 0 {
		t.Fatalf("at start: %d", n)
	}
	probing, answer := holdProbes(t)
	t.Cleanup(mysql.SetProbeSpacing(10 * time.Millisecond))
	running := r.send("mysql.promote", mustJSON(t, r.params()))
	waitFor(t, probing, "the first probe")
	decode[proto.StartedJob](t, <-running)
	if n := r.d.PromoteRequestsSeen(); n != 2 {
		t.Errorf("read and job started: %d; want 2", n)
	}
	answer <- nil
	r.jobDone()
	if r.d.PromoteRequestPending() {
		t.Fatal("still pending")
	}
	if n := r.d.PromoteRequestsSeen(); n != 2 {
		t.Errorf("after both units ended: %d; want 2", n)
	}
	refused := r.request("mysql.promote", []byte(`{"mode":"x"}`))
	if refused.OK {
		t.Fatal("bad promote = ok")
	}
	if n := r.d.PromoteRequestsSeen(); n != 3 {
		t.Errorf("after a refused request: %d; want 3", n)
	}
	// The settling at agent start counts too.
	dir := pinDir(t, "replica", pendingSource)
	if err := mustPins(t, dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: pendingSource,
		At: time.Now().UTC().Truncate(time.Second), ConnID: 999999}); err != nil {
		t.Fatal(err)
	}
	r2 := newPendingRig(t, inst, dir)
	if n := r2.d.PromoteRequestsSeen(); n != 1 {
		t.Errorf("settling at start: %d; want 1", n)
	}
	for end := time.Now().Add(time.Minute); r2.d.PromoteRequestPending(); {
		if time.Now().After(end) {
			t.Fatal("the settling did not end")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := r2.d.PromoteRequestsSeen(); n != 1 {
		t.Errorf("after the settling: %d; want 1", n)
	}
}

// TestStatusAndSnapshotCarryHeldSince (rule 7): mysql.status and the
// health snapshot carry the hold record's time; none without one; an
// unreadable record leaves the field unset and is logged.
func TestStatusAndSnapshotCarryHeldSince(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "replica", promotingSource)
	r := newPinRig(t, inst.Host(), dir)
	logs := &syncBuffer{}
	r.d.Logger = slog.New(slog.NewTextHandler(logs, nil))
	held := func() (int64, int64) {
		t.Helper()
		st := decode[proto.MySQLStatus](t, r.dispatch("mysql.status", nil))
		return st.HeldSince, r.d.Snapshot(context.Background()).HeldSince
	}
	if s, h := held(); s != 0 || h != 0 {
		t.Errorf("no hold: status %d, snapshot %d; want 0", s, h)
	}
	if err := mustPins(t, dir).WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseFound}); err != nil {
		t.Fatal(err)
	}
	if s, h := held(); s != holdMarkerAt.Unix() || h != holdMarkerAt.Unix() {
		t.Errorf("held: status %d, snapshot %d; want %d", s, h, holdMarkerAt.Unix())
	}
	if err := os.WriteFile(filepath.Join(dir, mysql.HoldFile), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, h := held(); s != 0 || h != 0 {
		t.Errorf("unreadable: status %d, snapshot %d; want 0", s, h)
	}
	if !strings.Contains(logs.String(), mysql.HoldFile) {
		t.Errorf("the unreadable hold record is not logged:\n%s", logs.String())
	}
}

// TestHeldDoesNotReplicateAfterMysqldRestart (D3 Step 1 (b) turned, rule
// 10): the held candidate's hold record is written, one guard round runs,
// the agent stops and mysqld restarts: replication does not run by
// itself.
func TestHeldDoesNotReplicateAfterMysqldRestart(t *testing.T) {
	r := heldWithoutMarker(t)
	if h, ok, err := r.d.Pins().ReadHold(); err != nil || !ok || h.Cause != mysql.HoldCauseRestore {
		t.Fatalf("hold %+v, %v, %v; want the restore's", h, ok, err)
	}
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Logf("persisted skip after one guard round: %q", persistedSkip(t, r.rdb))
	r.replica.Restart(t)
	time.Sleep(5 * time.Second)
	io, s, src := threads(t, r.rdb)
	t.Logf("after the restart: IO %s, SQL %s, Source_Host %q", io, s, src)
	if io != "No" || s != "No" || src == "" {
		t.Errorf("held candidate after a mysqld restart: IO %s, SQL %s, Source_Host %q; want both No, channel kept", io, s, src)
	}
}

// TestRestoreKeepsHoldWrittenDuringRun (review M4): a hold the hold
// command writes after openWrites read its held state is still there when
// restore decides. The old master cannot be read at restore, and the run
// was trusted at its start; restore must read the hold again, leave it,
// and not start replication on a server that holds transactions of its own.
func TestRestoreKeepsHoldWrittenDuringRun(t *testing.T) {
	locked := mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}
	unread := mysql.PeerState{Err: "dial tcp 127.0.0.1:3306: connect: connection refused"}
	r, _ := ownTxRig(t, locked)
	execAll(t, r.rdb, "SET PERSIST super_read_only = ON", "STOP REPLICA")
	healthy := locked
	healthy.GTIDExecuted = gtidExecuted(t, r.rdb)
	var mu sync.Mutex
	reads := 0
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		mu.Lock()
		defer mu.Unlock()
		switch reads++; reads {
		case 1:
			return healthy
		case 2:
			// The hold command crosses the run here.
			if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseCommand}); err != nil {
				t.Error(err)
			}
		}
		return unread
	}))
	p := r.params(proto.PromotePlanned)
	left := 600
	p.LockRemainingSec = &left
	if d := r.run(p); d.OK {
		t.Fatal("promote succeeded; want it cancelled")
	}
	h, ok, err := r.d.Pins().ReadHold()
	if err != nil || !ok {
		t.Errorf("hold after the restore: %+v, %v, %v; want a hold left", h, ok, err)
	}
	time.Sleep(time.Second)
	if got := replState(t, r.rdb); got != "receiver OFF, applier OFF" {
		t.Errorf("replication after the restore: %s; want it left stopped", got)
	}
}

// TestRelockPersistsSkipAtOnce (review M2): "Kunci kembali" over a promote
// record persists skip_replica_start with the hold, so a MySQL restart at
// once leaves the channel stopped; a failed persist answers P287 with the
// server locked and held.
func TestRelockPersistsSkipAtOnce(t *testing.T) {
	r := newPromoteRig(t)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
		At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true}); !resp.OK {
		t.Fatalf("mysql.setReadOnly on = %q", respText(resp))
	}
	if _, ok, err := r.d.Pins().ReadHold(); err != nil || !ok {
		t.Fatalf("hold %v, %v; want written", ok, err)
	}
	holdThenRestartWantsStopped(t, r, "relock")
}

// TestRelockSkipNotStoredWarns (R181, P295): the relock answers OK with the
// warning when skip_replica_start cannot be stored; the hold is on file and
// the server is locked.
func TestRelockSkipNotStoredWarns(t *testing.T) {
	for _, name := range skipFailureNames {
		t.Run(name, func(t *testing.T) {
			r := skipFailureRig(t, name)
			if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: r.source,
				At: time.Now().UTC().Truncate(time.Second)}); err != nil {
				t.Fatal(err)
			}
			execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
			skipFailures(t, r)[name]()
			for press := 1; press <= 2; press++ {
				resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: true})
				if !resp.OK {
					t.Fatalf("press %d: mysql.setReadOnly on = %q; want OK with a warning", press, respText(resp))
				}
				if press == 2 {
					continue // read_only is ON now: nothing held again, plain OK
				}
				var res proto.ReadOnlyResult
				if err := json.Unmarshal(resp.Result, &res); err != nil {
					t.Fatal(err)
				}
				wantSkipWarning(t, name, res.Warning, "server ini sudah dikunci baca-saja dan ditahan: penjaga agent menghentikan replikasinya bila berjalan. ")
			}
			if _, ok, _ := r.d.Pins().ReadHold(); !ok {
				t.Error("no hold record")
			}
			if sro, ro := readOnly(t, r.rdb); !sro || !ro {
				t.Errorf("flags super_read_only=%v read_only=%v; want both ON", sro, ro)
			}
		})
	}
}

// TestHoldRestoreCleanClearsPendingHold (review M1): a restore that proves
// nothing of its own and starts replication again also drops a hold kept
// only in memory; otherwise the guard writes it back and stops the
// replication the job says it started.
func TestHoldRestoreCleanClearsPendingHold(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	r.d.SetPendingHold(mysql.Hold{OldSource: r.source, At: time.Now(), Cause: mysql.HoldCauseRestore})
	p := r.params(proto.PromotePlanned)
	none := 0
	p.LockRemainingSec = &none
	d := r.run(p)
	if d.OK || !strings.Contains(d.Error, "tenggat kunci master hampir habis") {
		t.Fatalf("promote = ok %v, %q; want the lock margin refusal", d.OK, d.Error)
	}
	waitReplState(t, r.rdb, "receiver ON, applier ON")
	if r.d.HeldInMemory() {
		t.Error("the hold kept in memory is still there after the restore started replication")
	}
	if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Logf("guard round: %v", err)
	}
	if h, ok, err := r.d.Pins().ReadHold(); ok || err != nil {
		t.Errorf("hold record after a guard round: %+v, %v, %v; want none", h, ok, err)
	}
	if got := replState(t, r.rdb); got != "receiver ON, applier ON" {
		t.Errorf("replication after a guard round: %s; want it running", got)
	}
}

// TestSettleRebuiltClearsPendingHold (review M1): a rebuilt replica does
// not stay held through a hold kept only in memory.
func TestSettleRebuiltClearsPendingHold(t *testing.T) {
	dir := pinDir(t, "quarantined", strictSource)
	r := newPinRig(t, readOnlyHost(t), dir)
	if !r.d.MarkRebuildLoaded("10.0.0.1", 3306) {
		t.Fatal("no load mark toward the pinned source")
	}
	r.d.SetPendingHold(mysql.Hold{OldSource: strictSource, At: time.Now(), Cause: mysql.HoldCauseRestore})
	if err := r.d.SettleRebuilt("10.0.0.1", 3306); err != nil {
		t.Fatalf("settle = %v", err)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "replica" {
		t.Fatalf("role pin after the settle = %q, want replica", got)
	}
	if r.d.HeldInMemory() {
		t.Error("the hold kept in memory is still there after the rebuilt replica settled")
	}
}

// TestClearHoldAndPromotingSpendsNonceFirst: the record's nonce is moved to
// the used list before the record is deleted; when the list cannot be
// written nothing is deleted and the error comes back; a rerun after a step
// that stopped between the two finishes.
func TestClearHoldAndPromotingSpendsNonceFirst(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "replica", old)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: old, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	// The list cannot be written: a directory sits where it should be.
	listPath := filepath.Join(dir, mysql.UsedNoncesFile)
	if err := os.Mkdir(listPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err == nil {
		t.Fatal("ClearHoldAndPromoting succeeded though the used list cannot be written")
	}
	if pinFile(t, dir, mysql.PromotingFile) == "" {
		t.Error("promote record deleted although the nonce was not spent")
	}
	if _, ok, err := p.ReadPromoting(); err != nil || !ok {
		t.Errorf("record after the failure = %v, %v", ok, err)
	}
	if err := os.Remove(listPath); err != nil {
		t.Fatal(err)
	}
	// Crash between the two steps: the nonce is on the list, the record is
	// still there. Both say "used"; the rerun finishes and does not list it twice.
	writeRaw(t, dir, mysql.UsedNoncesFile, nonceA+"\n")
	if used, err := p.NonceUsed(nonceA); err != nil || !used {
		t.Fatalf("NonceUsed between the steps = %v, %v", used, err)
	}
	if err := p.ClearHoldAndPromoting(); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.UsedNoncesFile); got != nonceA {
		t.Errorf("used list after the rerun = %q; want the nonce once", got)
	}
	if got := pinFile(t, dir, mysql.PromotingFile); got != "" {
		t.Errorf("record after the rerun = %s", got)
	}
	if _, ok, err := p.ReadHold(); err != nil || ok {
		t.Errorf("hold after the rerun = %v, %v", ok, err)
	}

	// A second promote's nonce is appended, the first stays.
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceB}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.UsedNoncesFile); got != nonceA+"\n"+nonceB {
		t.Errorf("used list = %q", got)
	}
	for _, n := range []string{nonceA, nonceB} {
		if used, err := p.NonceUsed(n); err != nil || !used {
			t.Errorf("NonceUsed(%s) = %v, %v", n, used, err)
		}
	}

	// A corrupt list stops the clear too: nothing is deleted.
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: "1111111111111111"}); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, dir, mysql.UsedNoncesFile, "rusak\n")
	if err := p.ClearHoldAndPromoting(); err == nil {
		t.Error("ClearHoldAndPromoting succeeded over a corrupt used list")
	}
	if pinFile(t, dir, mysql.PromotingFile) == "" {
		t.Error("record deleted over a corrupt used list")
	}
	// A record without a nonce clears without touching the list.
	if err := p.WritePromoting(mysql.Promoting{Mode: "emergency", OldSource: old, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err != nil {
		t.Errorf("ClearHoldAndPromoting for a record without a nonce: %v", err)
	}
}

// TestNonceUsedClearBetweenReads (review I-1): a ClearHoldAndPromoting that
// runs between NonceUsed's two reads cannot make the spent nonce read as
// unused.
func TestNonceUsedClearBetweenReads(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "replica", old)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	restore := mysql.SetNonceUsedHook(func() {
		if err := p.ClearHoldAndPromoting(); err != nil {
			t.Error(err)
		}
	})
	defer restore()
	used, err := p.NonceUsed(nonceA)
	if err != nil || !used {
		t.Errorf("NonceUsed with a clear between the reads = %v, %v; want used", used, err)
	}
}

// TestClearHoldAndPromotingListWriteFails (review M-1): the list reads fine
// and its write fails: the error comes back and nothing is deleted.
func TestClearHoldAndPromotingListWriteFails(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "replica", old)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: old, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	restore := mysql.SetUsedNoncesWriteHook(func(string, string) error { return errors.New("disk penuh") })
	err := p.ClearHoldAndPromoting()
	restore()
	if err == nil || !strings.Contains(err.Error(), "disk penuh") {
		t.Fatalf("ClearHoldAndPromoting = %v; want the write error", err)
	}
	if pinFile(t, dir, mysql.PromotingFile) == "" {
		t.Error("record deleted after the list write failed")
	}
	if _, ok, err := p.ReadHold(); err != nil || !ok {
		t.Errorf("hold after the failed write = %v, %v", ok, err)
	}
	if pinFile(t, dir, mysql.UsedNoncesFile) != "" {
		t.Error("list written although its write failed")
	}
}

// TestWritePromotingRefusesBadNonce (review I-2): a nonce ReadPromoting
// would refuse is refused before anything is written.
func TestWritePromotingRefusesBadNonce(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "replica", old)
	p := mustPins(t, dir)
	for _, bad := range []string{"ABCDEF0123456789", "abc", "0123456789abcdef0", "0123456789abcdeg"} {
		if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: bad}); err == nil {
			t.Errorf("WritePromoting accepted nonce %q", bad)
		}
		if pinFile(t, dir, mysql.PromotingFile) != "" {
			t.Fatalf("a record was written for nonce %q", bad)
		}
	}
	good := mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}
	if err := p.WritePromoting(good); err != nil {
		t.Fatal(err)
	}
	good.Nonce = "BAD"
	if err := p.WritePromoting(good); err == nil {
		t.Error("MarkPromotingOpened-style rewrite with a bad nonce accepted")
	}
	if m, ok, err := p.ReadPromoting(); err != nil || !ok || m.Nonce != nonceA {
		t.Errorf("record after the refused write = %+v, %v, %v", m, ok, err)
	}
}

// TestNonceUsedMalformedIsError (review M-2).
func TestNonceUsedMalformedIsError(t *testing.T) {
	p := mustPins(t, pinDir(t, "replica", "10.0.0.1:3306"))
	for _, bad := range []string{"", "xyz", strings.ToUpper(nonceA)} {
		if used, err := p.NonceUsed(bad); err == nil || used {
			t.Errorf("NonceUsed(%q) = %v, %v; want an error", bad, used, err)
		}
	}
}

// TestUsedNoncesEmptyAndBlankLinesAreNotCorrupt: an empty file, a trailing
// newline and a blank last line read as a valid list.
func TestUsedNoncesEmptyAndBlankLinesAreNotCorrupt(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "newline only": "\n", "trailing newline": nonceB + "\n", "blank last line": nonceB + "\n\n"} {
		dir := pinDir(t, "replica", "10.0.0.1:3306")
		p := mustPins(t, dir)
		writeRaw(t, dir, mysql.UsedNoncesFile, content)
		if used, err := p.NonceUsed(nonceA); err != nil || used {
			t.Errorf("%s: NonceUsed(other) = %v, %v", name, used, err)
		}
		if content != "" && content != "\n" {
			if used, err := p.NonceUsed(nonceB); err != nil || !used {
				t.Errorf("%s: NonceUsed(listed) = %v, %v", name, used, err)
			}
		}
	}
}

const p327Want = "daftar nomor kunci promote yang sudah terpakai di server ini (berkas %s) tidak terbaca, " +
	"jadi langkah ini dihentikan dan catatan promote dibiarkan seperti adanya. Yang sudah berjalan tidak dibatalkan. " +
	"Di server ini sebagai root: buka berkas itu, hapus hanya baris yang rusak (baris yang benar berisi tepat 16 huruf " +
	"atau angka: 0-9 dan a-f), jangan hapus berkasnya dan jangan hapus baris yang benar, lalu ulangi langkah yang tadi gagal"

// TestUnreadableUsedNoncesTextP327: with a corrupt list, set-role master
// (P327 verbatim, nothing deleted, repeatable once the line is repaired) and
// clearHeld (P327), and with an unreadable record clearHeld answers P184;
// the record and hold stay.
func TestUnreadableUsedNoncesTextP327(t *testing.T) {
	const old = "10.0.0.1:3306"
	setup := func() (string, *mysql.Pins) {
		dir := pinDir(t, "replica", old)
		p := mustPins(t, dir)
		if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
			t.Fatal(err)
		}
		if err := p.WriteHold(mysql.Hold{OldSource: old, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
			t.Fatal(err)
		}
		writeRaw(t, dir, mysql.UsedNoncesFile, nonceB+"\nrusak\n")
		return dir, p
	}
	t.Run("set-role master", func(t *testing.T) {
		dir, p := setup()
		want := fmt.Sprintf(mysql.TextRoleWrittenClearFailed, fmt.Sprintf(p327Want, filepath.Join(dir, mysql.UsedNoncesFile)))
		if err := p.SetRole("master"); err == nil || err.Error() != want {
			t.Fatalf("SetRole(master) = %v; want P335 then P327", err)
		}
		if pinFile(t, dir, mysql.PromotingFile) == "" {
			t.Error("record deleted")
		}
		writeRaw(t, dir, mysql.UsedNoncesFile, nonceB+"\n")
		if err := p.SetRole("master"); err != nil {
			t.Fatalf("repeat after the repair: %v", err)
		}
		if pinFile(t, dir, mysql.PromotingFile) != "" || !strings.Contains(pinFile(t, dir, mysql.UsedNoncesFile), nonceA) {
			t.Error("repeat did not spend the nonce and clear the record")
		}
	})
	t.Run("clearHeld list", func(t *testing.T) {
		dir, p := setup()
		d := newPinRig(t, nil, dir).d
		_ = p
		want := fmt.Sprintf(p327Want, filepath.Join(dir, mysql.UsedNoncesFile))
		if err := d.ClearHeld("perintah mysql.repoint"); err == nil || err.Error() != want {
			t.Fatalf("clearHeld = %v; want P327", err)
		}
	})
	t.Run("clearHeld record", func(t *testing.T) {
		dir, _ := setup()
		writeRaw(t, dir, mysql.PromotingFile, "{")
		d := newPinRig(t, nil, dir).d
		err := d.ClearHeld("perintah mysql.repoint")
		if err == nil || !strings.Contains(err.Error(), "catatan promote di server ini tidak bisa dibaca (") ||
			!strings.Contains(err.Error(), "jadi perintah mysql.repoint ditolak") || !strings.Contains(err.Error(), "jangan menghapusnya") {
			t.Fatalf("clearHeld = %v; want P184", err)
		}
		if pinFile(t, dir, mysql.PromotingFile) != "{" {
			t.Error("unreadable record was touched")
		}
	})
}

// TestUsedNoncesReadFailuresAreNotP327 (review I-4): a read failure that is
// not a bad line (mode, symlink, directory, size) is an error with its own
// cause and never P327, whose advice is about a bad line; a bad line still
// gives P327 with the real path.
func TestUsedNoncesReadFailuresAreNotP327(t *testing.T) {
	const old = "10.0.0.1:3306"
	classes := map[string]struct {
		setup func(t *testing.T, path string)
		cause string
	}{
		"mode": {func(t *testing.T, path string) {
			writeRaw(t, filepath.Dir(path), filepath.Base(path), nonceB+"\n")
			if err := os.Chmod(path, 0o666); err != nil {
				t.Fatal(err)
			}
		}, "bisa ditulis grup atau pengguna lain"},
		"symlink": {func(t *testing.T, path string) {
			if err := os.Symlink("/etc/hostname", path); err != nil {
				t.Fatal(err)
			}
		}, "harus berkas biasa"},
		"directory": {func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}, "harus berkas biasa"},
		"too large": {func(t *testing.T, path string) {
			writeRaw(t, filepath.Dir(path), filepath.Base(path), strings.Repeat(nonceB+"\n", mysql.MaxUsedNoncesHard/17+10))
		}, "terlalu besar"},
	}
	for name, c := range classes {
		t.Run(name, func(t *testing.T) {
			dir := pinDir(t, "replica", old)
			p := mustPins(t, dir)
			if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
				t.Fatal(err)
			}
			c.setup(t, filepath.Join(dir, mysql.UsedNoncesFile))
			for _, run := range []func() error{
				func() error { _, err := p.NonceUsed(nonceB); return err },
				p.ClearHoldAndPromoting,
				func() error { return p.SetRole("master") },
				func() error { return newPinRig(t, nil, dir).d.ClearHeld("promote") },
			} {
				err := run()
				if err == nil {
					t.Fatal("no error for an unreadable list")
				}
				if strings.Contains(err.Error(), "hapus hanya baris yang rusak") {
					t.Errorf("P327 shown for a read failure: %v", err)
				}
				if !strings.Contains(err.Error(), c.cause) {
					t.Errorf("error %q lacks the cause %q", err, c.cause)
				}
			}
			if pinFile(t, dir, mysql.PromotingFile) == "" {
				t.Error("record deleted")
			}
		})
	}
	t.Run("bad line", func(t *testing.T) {
		dir := pinDir(t, "replica", old)
		p := mustPins(t, dir)
		if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
			t.Fatal(err)
		}
		writeRaw(t, dir, mysql.UsedNoncesFile, "rusak\n")
		want := fmt.Sprintf(mysql.TextRoleWrittenClearFailed, fmt.Sprintf(p327Want, filepath.Join(dir, mysql.UsedNoncesFile)))
		if err := p.SetRole("master"); err == nil || err.Error() != want {
			t.Errorf("SetRole = %v; want P335 then P327", err)
		}
		if _, err := p.NonceUsed(nonceB); err == nil {
			t.Error("bad line read as a list")
		}
	})
}

// TestUsedNoncesCleanupPastSoftCap (AG2-4): a list at the 1 MiB soft cap
// does not stop ClearHoldAndPromoting: it still adds the nonce and deletes
// the record. A list over the 8 MiB hard cap is an error and deletes nothing.
func TestUsedNoncesCleanupPastSoftCap(t *testing.T) {
	const old = "10.0.0.1:3306"
	dir := pinDir(t, "replica", old)
	p := mustPins(t, dir)
	n := mysql.MaxUsedNoncesSize / 17
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(n))
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceA}); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteHold(mysql.Hold{OldSource: old, At: time.Now(), Cause: mysql.HoldCauseRelock}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err != nil {
		t.Fatalf("cleanup at the soft cap: %v", err)
	}
	if used, err := p.NonceUsed(nonceA); err != nil || !used {
		t.Errorf("nonce after cleanup: NonceUsed = %v, %v", used, err)
	}
	if got := pinFile(t, dir, mysql.PromotingFile); got != "" {
		t.Errorf("record left after cleanup: %s", got)
	}
	if _, ok, err := p.ReadHold(); err != nil || ok {
		t.Errorf("hold after cleanup = %v, %v", ok, err)
	}

	// Over the hard cap: an error, the record stays.
	writeRaw(t, dir, mysql.UsedNoncesFile, noncesList(mysql.MaxUsedNoncesHard/17+2))
	if err := p.WritePromoting(mysql.Promoting{Mode: "planned", OldSource: old, At: time.Now(), Nonce: nonceB}); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearHoldAndPromoting(); err == nil {
		t.Fatal("cleanup over the hard cap succeeded")
	}
	if _, ok, err := p.ReadPromoting(); err != nil || !ok {
		t.Errorf("record after a refused cleanup = %v, %v", ok, err)
	}
}
