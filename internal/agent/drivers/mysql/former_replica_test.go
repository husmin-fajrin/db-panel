package mysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	frSelf    = "11111111-1111-1111-1111-111111111111"
	frOther   = "22222222-2222-2222-2222-222222222222"
	frCandUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func frRecordExists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, mysql.FormerReplicaFile))
	return err == nil
}

func frRead(t *testing.T, dir string) (mysql.FormerReplica, bool) {
	t.Helper()
	fr, ok, err := mustPins(t, dir).ReadFormerReplica()
	if err != nil {
		t.Fatal(err)
	}
	return fr, ok
}

// frWriteSeam wraps the record's writer: it runs look first (the state at
// the moment of the write), counts the writes, and writes for real unless
// fail is set.
type frWriteSeam struct {
	mu    sync.Mutex
	n     int
	fail  error
	look  func()
	files []string
}

func (s *frWriteSeam) install(t *testing.T) {
	restore := mysql.SetWriteFormerReplicaFile(func(path string, v any) error {
		s.mu.Lock()
		s.n++
		s.mu.Unlock()
		if s.look != nil {
			s.look()
		}
		if s.fail != nil {
			return s.fail
		}
		return mysql.WriteJSON(path, v)
	})
	t.Cleanup(restore)
}

func (s *frWriteSeam) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func TestFormerReplicaWrittenBeforeRelease(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	const src = "10.0.0.1:3306"
	dir := pinDir(t, "replica", src)
	r := newPinRig(t, inst.Host(), dir)

	// Refused when the record cannot be written: nothing changed.
	cause := errors.New("disk penuh")
	seam := &frWriteSeam{fail: cause}
	seam.install(t)
	wantRefusalText(t, "releaseRole with E2 unwritable", r.dispatch("mysql.releaseRole", nil),
		fmt.Sprintf(mysql.TextFormerReplicaNotWritten, cause))
	if role := pinFile(t, dir, mysql.RoleFile); role != "replica" {
		t.Fatalf("role after a refused release = %q, want replica", role)
	}
	if frRecordExists(dir) || seam.count() != 1 {
		t.Fatalf("record exists = %v, writes = %d; want no record after one failed write", frRecordExists(dir), seam.count())
	}

	// Written before the role changes.
	var roleAtWrite string
	seam.fail = nil
	seam.look = func() { roleAtWrite = pinFile(t, dir, mysql.RoleFile) }
	if resp := r.dispatch("mysql.releaseRole", nil); !resp.OK {
		t.Fatalf("releaseRole = %+v", resp.Error)
	}
	if roleAtWrite != "replica" {
		t.Errorf("role when the record was written = %q, want replica (before the release)", roleAtWrite)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "unassigned" {
		t.Errorf("role after release = %q", role)
	}
	fr, ok := frRead(t, dir)
	if !ok || fr.Source != src || fr.At.IsZero() || fr.CandidateUUID != "" {
		t.Errorf("record = %+v, %v; want source %q and a time", fr, ok, src)
	}
	// Released again (unassigned): no new write.
	n := seam.count()
	if resp := r.dispatch("mysql.releaseRole", nil); !resp.OK {
		t.Fatalf("second releaseRole = %+v", resp.Error)
	}
	if seam.count() != n {
		t.Errorf("a release on an unassigned server wrote the record again")
	}
}

func TestFormerReplicaWrittenBeforeResetWhenChannel(t *testing.T) {
	master, replica := sourceWithReplica(t)
	rdb := rootDB(t, replica)
	channels := func() int {
		var n int
		if err := rdb.QueryRow("SELECT COUNT(*) FROM performance_schema.replication_connection_configuration").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	src := fmt.Sprintf("127.0.0.1:%d", master.Port)

	// replica role with a channel: written before the reset, while the
	// channel is still there.
	dir := pinDir(t, "replica", src)
	r := newPinRig(t, replica.Host(), dir)
	var channelAtWrite = -1
	seam := &frWriteSeam{look: func() { channelAtWrite = channels() }}
	seam.install(t)
	if resp := r.dispatch("mysql.resetReplica", nil); !resp.OK {
		t.Fatalf("resetReplica = %+v", resp.Error)
	}
	if seam.count() != 1 || channelAtWrite != 1 {
		t.Fatalf("writes = %d, channels at the write = %d; want 1 write while the channel stands", seam.count(), channelAtWrite)
	}
	if channels() != 0 {
		t.Errorf("channel left after the reset")
	}
	if fr, ok := frRead(t, dir); !ok || fr.Source != src {
		t.Errorf("record = %+v, %v; want source %q", fr, ok, src)
	}

	// No channel: no write.
	if resp := r.dispatch("mysql.resetReplica", nil); !resp.OK {
		t.Fatalf("second resetReplica = %+v", resp.Error)
	}
	if seam.count() != 1 {
		t.Errorf("a reset without a channel wrote the record (%d writes)", seam.count())
	}

	// Unassigned with a channel, and the write fails: refused, the reset
	// is not run.
	follow(t, master, replica)
	udir := pinDir(t, "", "")
	ur := newPinRig(t, replica.Host(), udir)
	cause := errors.New("sistem berkas hanya-baca")
	seam.look, seam.fail = nil, cause
	wantRefusalText(t, "resetReplica with E2 unwritable", ur.dispatch("mysql.resetReplica", nil),
		fmt.Sprintf(mysql.TextFormerReplicaNotWritten, cause))
	if channels() != 1 {
		t.Errorf("the reset ran although the record was refused")
	}
	if frRecordExists(udir) {
		t.Errorf("record exists after a failed write")
	}
	seam.fail = nil
	if resp := ur.dispatch("mysql.resetReplica", nil); !resp.OK {
		t.Fatalf("resetReplica on unassigned = %+v", resp.Error)
	}
	if fr, ok := frRead(t, udir); !ok || fr.Source == "" {
		t.Errorf("record on unassigned = %+v, %v; want the channel's source", fr, ok)
	}

	// Master role: the command is refused by the role and writes nothing.
	n := seam.count()
	follow(t, master, replica)
	mdir := pinDir(t, "master", "")
	wantRefused(t, "resetReplica on a master", newPinRig(t, replica.Host(), mdir).dispatch("mysql.resetReplica", nil), "master")
	if seam.count() != n || frRecordExists(mdir) {
		t.Errorf("a refused reset on a master wrote the record")
	}
}

func TestFormerReplicaRemovedOnlyByMasterPaths(t *testing.T) {
	keep := func(t *testing.T, what string, dir string, act func(p *mysql.Pins) error) {
		t.Helper()
		p := mustPins(t, dir)
		if err := p.WriteFormerReplica(mysql.FormerReplica{Source: "10.0.0.1:3306", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := act(p); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !frRecordExists(dir) {
			t.Errorf("%s removed the former-replica record", what)
		}
	}
	for _, role := range []string{"replica", "unassigned", "quarantined"} {
		dir := pinDir(t, "", "")
		keep(t, "SetRole("+role+")", dir, func(p *mysql.Pins) error { return p.SetRole(role) })
	}
	{
		dir := pinDir(t, "quarantined", "10.0.0.9:3306")
		keep(t, "settleRebuilt", dir, func(p *mysql.Pins) error {
			ok, err := p.SettleRebuilt("10.0.0.9", 3306)
			if err == nil && !ok {
				return errors.New("not settled")
			}
			return err
		})
	}
	{
		dir := pinDir(t, "", "")
		keep(t, "a load claiming the source", dir, func(p *mysql.Pins) error { return p.ClaimSource("10.0.0.9", 3306) })
	}

	// PromoteToMaster removes it.
	{
		dir := pinDir(t, "replica", "10.0.0.1:3306")
		p := mustPins(t, dir)
		if err := p.WriteFormerReplica(mysql.FormerReplica{At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := p.PromoteToMaster(); err != nil {
			t.Fatal(err)
		}
		if frRecordExists(dir) {
			t.Errorf("PromoteToMaster left the record")
		}
		if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
			t.Errorf("role = %q", role)
		}
	}

	// SetRole(master) removes it after the role is written.
	{
		dir := pinDir(t, "unassigned", "10.0.0.1:3306")
		p := mustPins(t, dir)
		if err := p.WriteFormerReplica(mysql.FormerReplica{At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := p.SetRole("master"); err != nil {
			t.Fatal(err)
		}
		if frRecordExists(dir) || pinFile(t, dir, mysql.RoleFile) != "master" {
			t.Errorf("after set-role master: record exists = %v, role = %q", frRecordExists(dir), pinFile(t, dir, mysql.RoleFile))
		}
	}

	// A removal that fails: the role is written, RoleWrittenError (P335).
	{
		dir := pinDir(t, "unassigned", "")
		// A non-empty directory in the record's place cannot be removed.
		path := filepath.Join(dir, mysql.FormerReplicaFile)
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := mustPins(t, dir).SetRole("master")
		var rw *mysql.RoleWrittenError
		if !errors.As(err, &rw) {
			t.Fatalf("SetRole(master) error = %v (%T), want *RoleWrittenError", err, err)
		}
		want := strings.SplitN(fmt.Sprintf(mysql.TextRoleWrittenClearFailed, "%"), "%", 2)[0]
		if !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), path) {
			t.Errorf("error = %q; want P335's text with the cause naming %s", err, path)
		}
		if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
			t.Errorf("role = %q, want master (written before the removal)", role)
		}
	}
}

// frFake is a MySQL that answers the evidence statements and logs them.
type frFake struct {
	mu       sync.Mutex
	log      []string
	channel  bool
	chanErr  error
	readOnly string // "1" or "0"
	gtid     string
	uuid     string
	gtidErr  error
	onQuery  func(q string)
}

func (f *frFake) stmts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *frFake) db(t *testing.T) *sql.DB {
	db := sql.OpenDB(frConnector{f})
	t.Cleanup(func() { db.Close() })
	return db
}

type frConnector struct{ f *frFake }

func (c frConnector) Connect(context.Context) (driver.Conn, error) { return &frConn{c.f}, nil }
func (c frConnector) Driver() driver.Driver                        { return nil }

type frConn struct{ f *frFake }

func (c *frConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c *frConn) Close() error                        { return nil }
func (c *frConn) Begin() (driver.Tx, error)           { return nil, errors.New("tx unsupported") }

type frRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *frRows) Columns() []string { return r.cols }
func (r *frRows) Close() error      { return nil }
func (r *frRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

func (c *frConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	f.mu.Lock()
	f.log = append(f.log, q)
	hook := f.onQuery
	f.mu.Unlock()
	if hook != nil {
		hook(q)
	}
	one := func(v driver.Value) driver.Rows { return &frRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}} }
	switch q {
	case "SHOW REPLICA STATUS":
		if f.chanErr != nil {
			return nil, f.chanErr
		}
		if f.channel {
			return &frRows{cols: []string{"Replica_IO_State", "Source_Host", "Source_Port"}, rows: [][]driver.Value{{"", "10.0.0.1", int64(3306)}}}, nil
		}
		return &frRows{cols: []string{"Replica_IO_State", "Source_Host", "Source_Port"}}, nil
	case "SELECT @@global.read_only":
		return one(f.readOnly), nil
	case "SELECT @@global.gtid_executed":
		if f.gtidErr != nil {
			return nil, f.gtidErr
		}
		return one(f.gtid), nil
	case "SELECT @@global.server_uuid":
		return one(f.uuid), nil
	}
	return nil, fmt.Errorf("unexpected statement %q", q)
}

func frPins(t *testing.T, role, source string) (*mysql.Pins, string) {
	dir := pinDir(t, role, source)
	return mustPins(t, dir), dir
}

func TestEvidenceOrderMySQLThenFiles(t *testing.T) {
	p, dir := frPins(t, "", "")
	if err := p.WriteFormerReplica(mysql.FormerReplica{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f := &frFake{readOnly: "0", uuid: frSelf}
	// Remove the record when the last MySQL read happens: if the files were
	// read before it, the evidence would be the record.
	f.onQuery = func(q string) {
		if q == "SELECT @@global.server_uuid" {
			if err := os.Remove(filepath.Join(dir, mysql.FormerReplicaFile)); err != nil {
				t.Error(err)
			}
		}
	}
	ev := mysql.ReadEvidence(context.Background(), f.db(t), p)
	if ev.Has() {
		t.Errorf("evidence = %+v; the files were read before the last MySQL read", ev)
	}
	want := []string{"SHOW REPLICA STATUS", "SELECT @@global.read_only", "SELECT @@global.gtid_executed", "SELECT @@global.server_uuid"}
	if got := f.stmts(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("statements = %q, want %q", got, want)
	}

	// A channel ends the reading at once.
	f2 := &frFake{channel: true}
	if ev := mysql.ReadEvidence(context.Background(), f2.db(t), p); ev.Kind != mysql.EvidenceChannel || len(f2.stmts()) != 1 {
		t.Errorf("evidence = %+v after %q", ev, f2.stmts())
	}
}

func TestEvidenceUnreadableCounts(t *testing.T) {
	ctx := context.Background()
	f := func() *frFake { return &frFake{readOnly: "1", uuid: frSelf} }

	// An untrusted pin (group-writable source).
	p, dir := frPins(t, "", "10.0.0.1:3306")
	if err := os.Chmod(filepath.Join(dir, mysql.SourceFile), 0o666); err != nil {
		t.Fatal(err)
	}
	if ev := mysql.ReadEvidence(ctx, f().db(t), p); ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("untrusted pin: %+v", ev)
	}

	// A corrupt record.
	p, dir = frPins(t, "", "")
	if err := os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte("{not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ev := mysql.ReadEvidence(ctx, f().db(t), p); ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("corrupt record: %+v", ev)
	}

	// SHOW REPLICA STATUS fails.
	p, _ = frPins(t, "", "")
	bad := f()
	bad.chanErr = errors.New("connection lost")
	if ev := mysql.ReadEvidence(ctx, bad.db(t), p); ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("status error: %+v", ev)
	}

	// A gtid_executed that cannot be parsed, and one that cannot be read.
	garbage := f()
	garbage.gtid = "not-a-gtid-set"
	if ev := mysql.ReadEvidence(ctx, garbage.db(t), p); ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("garbage gtid_executed: %+v", ev)
	}
	failing := f()
	failing.gtidErr = errors.New("boom")
	if ev := mysql.ReadEvidence(ctx, failing.db(t), p); ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("gtid_executed read error: %+v", ev)
	}
}

func TestEvidenceE4OnlyWhenReadOnly(t *testing.T) {
	p, _ := frPins(t, "", "")
	foreign := frOther + ":1-5"
	off := &frFake{readOnly: "0", gtid: foreign, uuid: frSelf}
	if ev := mysql.ReadEvidence(context.Background(), off.db(t), p); ev.Has() {
		t.Errorf("read_only OFF: %+v, want none", ev)
	}
	on := &frFake{readOnly: "1", gtid: foreign, uuid: frSelf}
	if ev := mysql.ReadEvidence(context.Background(), on.db(t), p); ev.Kind != mysql.EvidenceForeignGTID {
		t.Errorf("read_only ON: %+v, want EvidenceForeignGTID", ev)
	}
	own := &frFake{readOnly: "1", gtid: frSelf + ":1-5", uuid: frSelf}
	if ev := mysql.ReadEvidence(context.Background(), own.db(t), p); ev.Has() {
		t.Errorf("own GTIDs only: %+v, want none", ev)
	}
}

func TestForeignGTID(t *testing.T) {
	for _, tc := range []struct {
		name, set, self string
		want, wantErr   bool
	}{
		{name: "own only", set: frSelf + ":1-3:5:7-8", self: frSelf},
		{name: "other", set: frOther + ":1-3", self: frSelf, want: true},
		{name: "own and other", set: frSelf + ":1-3,\n" + frOther + ":4", self: frSelf, want: true},
		{name: "upper case set", set: strings.ToUpper(frOther) + ":1", self: frSelf, want: true},
		{name: "upper case own", set: strings.ToUpper(frSelf) + ":1-9", self: frSelf},
		{name: "upper case self", set: frSelf + ":1-9", self: strings.ToUpper(frSelf)},
		{name: "multi line own", set: frSelf + ":1-3,\n" + frSelf + ":9", self: frSelf},
		{name: "multi line sorted as MySQL prints", set: frSelf + ":1-3:5:7-8,\n" + frOther + ":1", self: frSelf, want: true},
		{name: "empty", set: "", self: frSelf},
		{name: "empty with no self", set: "", self: ""},
		{name: "garbage", set: "garbage", self: frSelf, wantErr: true},
		{name: "bad interval", set: frOther + ":x-y", self: frSelf, wantErr: true},
		{name: "bad self", set: frOther + ":1", self: "nope", wantErr: true},
	} {
		got, err := mysql.ForeignGTID(tc.set, tc.self)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s: foreignGTID = %v, %v; want %v, error %v", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestEvidencePrecedence(t *testing.T) {
	ctx := context.Background()

	// E3 with E1 present: the channel.
	p, _ := frPins(t, "replica", "10.0.0.1:3306")
	f := &frFake{channel: true}
	if ev := mysql.ReadEvidence(ctx, f.db(t), p); ev.Kind != mysql.EvidenceChannel {
		t.Errorf("E3 with E1: %+v", ev)
	}

	// E2 with a candidate uuid and E1: the claimed lock.
	if err := p.WriteFormerReplica(mysql.FormerReplica{Source: "10.0.0.2:3306", At: time.Now(), CandidateUUID: frCandUID}); err != nil {
		t.Fatal(err)
	}
	quiet := func() *frFake { return &frFake{readOnly: "1", gtid: frOther + ":1", uuid: frSelf} }
	ev := mysql.ReadEvidence(ctx, quiet().db(t), p)
	if ev.Kind != mysql.EvidenceClaimedLock || ev.CandidateUUID != frCandUID || ev.Source != "10.0.0.2:3306" || ev.At.IsZero() {
		t.Errorf("E2 with candidate and E1: %+v", ev)
	}

	// E1 over E2 without a candidate, E2 over E4.
	p2, _ := frPins(t, "replica", "10.0.0.1:3306")
	if err := p2.WriteFormerReplica(mysql.FormerReplica{Source: "10.0.0.2:3306", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if ev := mysql.ReadEvidence(ctx, quiet().db(t), p2); ev.Kind != mysql.EvidenceSourcePin || ev.Source != "10.0.0.1:3306" {
		t.Errorf("E1 with E2: %+v", ev)
	}
	p3, _ := frPins(t, "", "")
	if err := p3.WriteFormerReplica(mysql.FormerReplica{Source: "10.0.0.2:3306", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if ev := mysql.ReadEvidence(ctx, quiet().db(t), p3); ev.Kind != mysql.EvidenceRecord || ev.Source != "10.0.0.2:3306" {
		t.Errorf("E2 with E4: %+v", ev)
	}
	if got := p3.EvidenceFiles(); got.Kind != mysql.EvidenceRecord {
		t.Errorf("EvidenceFiles = %+v", got)
	}
}

func TestEvidenceFromSnapshotMatchesRead(t *testing.T) {
	ctx := context.Background()
	type fixture struct {
		name      string
		role, src string
		record    *mysql.FormerReplica
		channel   bool
		readOnly  bool
		gtid      string
		uuid      string
	}
	rec := &mysql.FormerReplica{Source: "10.0.0.2:3306", At: time.Unix(1_700_000_000, 0).UTC()}
	claimed := &mysql.FormerReplica{At: time.Unix(1_700_000_000, 0).UTC(), CandidateUUID: frCandUID}
	for _, fx := range []fixture{
		{name: "nothing", uuid: frSelf},
		{name: "channel", channel: true, uuid: frSelf},
		{name: "channel and pin", channel: true, src: "10.0.0.1:3306", uuid: frSelf},
		{name: "source pin", src: "10.0.0.1:3306", uuid: frSelf},
		{name: "record", record: rec, uuid: frSelf},
		{name: "claimed lock and pin", record: claimed, src: "10.0.0.1:3306", uuid: frSelf},
		{name: "foreign read-only", readOnly: true, gtid: frOther + ":1-4", uuid: frSelf},
		{name: "foreign writable", gtid: frOther + ":1-4", uuid: frSelf},
		{name: "own read-only", readOnly: true, gtid: frSelf + ":1-4", uuid: frSelf},
		{name: "garbage read-only", readOnly: true, gtid: "garbage", uuid: frSelf},
		{name: "garbage writable", gtid: "garbage", uuid: frSelf},
	} {
		p, _ := frPins(t, fx.role, fx.src)
		if fx.record != nil {
			if err := p.WriteFormerReplica(*fx.record); err != nil {
				t.Fatal(err)
			}
		}
		ro := "0"
		if fx.readOnly {
			ro = "1"
		}
		fake := &frFake{channel: fx.channel, readOnly: ro, gtid: fx.gtid, uuid: fx.uuid}
		viaRead := mysql.ReadEvidence(ctx, fake.db(t), p)
		snap := proto.HealthSnapshot{MySQLOK: true, ReadOnly: fx.readOnly, GTIDExecuted: fx.gtid, ServerUUID: fx.uuid}
		if fx.channel {
			snap.Replica = &proto.ReplicaStatus{}
		}
		var viaSnap mysql.ReplicaEvidence
		p.WithLock(func() { viaSnap = mysql.EvidenceFromSnapshotLocked(snap, p) })
		if viaRead.Kind != viaSnap.Kind || viaRead.Source != viaSnap.Source || !viaRead.At.Equal(viaSnap.At) ||
			viaRead.CandidateUUID != viaSnap.CandidateUUID || (viaRead.Err == nil) != (viaSnap.Err == nil) {
			t.Errorf("%s: readEvidence = %+v, evidenceFromSnapshot = %+v", fx.name, viaRead, viaSnap)
		}
		// evidenceFromMySQL alone gives the MySQL kinds the reader gives
		// when no file outranks them.
		in := mysql.MySQLEvidenceInput{HasChannel: fx.channel, ReadOnly: fx.readOnly, GTIDExecuted: fx.gtid, ServerUUID: fx.uuid}
		direct, _ := mysql.EvidenceFromMySQL(in)
		if (fx.src == "" && fx.record == nil) && direct.Kind != viaRead.Kind {
			t.Errorf("%s: evidenceFromMySQL = %+v, readEvidence = %+v", fx.name, direct, viaRead)
		}
	}
}

// TestEvidenceFromSnapshotLockedUnderMu: Bootstrap holds mu from its top to
// the pin's write, so the evidence is read under that hold: the call does
// not lock again, and a source pin claimed meanwhile (dumpFrom) waits for
// the hold to end instead of slipping in between the read and the write.
func TestEvidenceFromSnapshotLockedUnderMu(t *testing.T) {
	p, _ := frPins(t, "", "")
	snap := proto.HealthSnapshot{MySQLOK: true, ServerUUID: frSelf}
	var ev mysql.ReplicaEvidence
	claimed := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.WithLock(func() {
			go func() { claimed <- p.ClaimSource("10.0.0.9", 3306) }()
			ev = mysql.EvidenceFromSnapshotLocked(snap, p)
			select {
			case <-claimed:
				t.Error("a source claim got in while mu was held")
			case <-time.After(200 * time.Millisecond):
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("evidenceFromSnapshotLocked deadlocks under mu")
	}
	if ev.Has() {
		t.Errorf("evidence = %+v, want none before the claim", ev)
	}
	if err := <-claimed; err != nil {
		t.Fatal(err)
	}
	if got := p.EvidenceFiles(); got.Kind != mysql.EvidenceSourcePin {
		t.Errorf("after the claim: %+v", got)
	}
}

// TestEvidenceFromSnapshotMySQLDown: a snapshot with MySQL not answering is
// unreadable evidence, never none.
func TestEvidenceFromSnapshotMySQLDown(t *testing.T) {
	p, _ := frPins(t, "", "")
	var ev mysql.ReplicaEvidence
	p.WithLock(func() {
		ev = mysql.EvidenceFromSnapshotLocked(proto.HealthSnapshot{MySQLOK: false, MySQLError: "down"}, p)
	})
	if ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
		t.Errorf("evidence = %+v", ev)
	}
}
