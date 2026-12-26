package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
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

// replicaLoadRig is a server that was never quarantined (a first install of
// a replica, or an ordinary resync) and the master it loads from; the
// master carries the marker the test asks for.
type replicaLoadRig struct {
	t      *testing.T
	master *testmysql.Instance
	target *testmysql.Instance
	mdb    *sql.DB
	tdb    *sql.DB
	dir    string
	d      *mysql.Driver
	rig    *snapshotRig
	pr     *pinRig
	clone  bool
	admin  string
}

// newReplicaLoadRig: role "" is a first install (no pin yet), "replica" a
// resync of a pinned replica. donor is the marker the master carries:
// "lock" (a lock marker for a third server), "nobody" or "" (none).
func newReplicaLoadRig(t *testing.T, clone bool, admin, role, donor string) *replicaLoadRig {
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
	src := ""
	if role != "" {
		src = "127.0.0.1:" + strconv.Itoa(master.Port)
	}
	dir := pinDir(t, role, src)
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
	switch donor {
	case "lock":
		writeLockMarker(t, d, mdb, donorUUID)
	case "nobody":
		if err := d.RealMarkPromote(context.Background(), mdb, mysql.NobodyMarker); err != nil {
			t.Fatal(err)
		}
	}
	execAll(t, tdb, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	r := &replicaLoadRig{t: t, master: master, target: target, mdb: mdb, tdb: tdb, dir: dir, d: d, rig: rig, clone: clone, admin: admin,
		pr: &pinRig{t: t, reg: rig.reg, d: d}}
	if clone {
		decode[proto.ConfigureResult](t, r.pr.dispatch("mysql.configure", proto.ConfigureParams{Role: "replica"}))
		decode[proto.RestartResult](t, r.pr.dispatch("mysql.restart", nil))
		r.tdb = rootDB(t, target)
		execAll(t, r.tdb, "RESET PERSIST read_only", "RESET PERSIST super_read_only")
	}
	return r
}

// start runs the load job and returns its outcome.
func (r *replicaLoadRig) start() proto.JobDone {
	r.t.Helper()
	cmd, p := "mysql.dumpFrom", dumpParams(r.master)
	if r.clone {
		cmd, p = "mysql.cloneFrom", cloneParams(r.master)
	}
	done := r.rig.run(r.t, cmd, p)
	r.tdb.Close()
	r.tdb = rootDB(r.t, r.target)
	return done
}

// load runs the load job, which must succeed.
func (r *replicaLoadRig) load() proto.SnapshotResult {
	r.t.Helper()
	d := r.start()
	return snapshotResult(r.t, d)
}

func (r *replicaLoadRig) settle() proto.Response {
	return r.pr.dispatch("mysql.configureReplication", sourceParams(r.master))
}

func (r *replicaLoadRig) pending() string { return pinFile(r.t, r.dir, mysql.LoadMarkerPendingFile) }

func (r *replicaLoadRig) wantFlagsOn(when string) {
	r.t.Helper()
	if sro, ro := readOnly(r.t, r.tdb); !sro || !ro {
		r.t.Errorf("%s: super_read_only=%v read_only=%v; want both on", when, sro, ro)
	}
}

// watchWritable samples read_only of inst on connections of its own until
// stop is called, which says whether the server was ever seen writable for
// applications (read_only off).
func watchWritable(inst *testmysql.Instance) (stop func() (sawWritable bool)) {
	var saw atomic.Bool
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-quit:
				return
			case <-time.After(15 * time.Millisecond):
			}
			db, err := sql.Open("mysql", inst.DSN())
			if err != nil {
				continue
			}
			var ro bool
			if err := db.QueryRow("SELECT @@global.read_only").Scan(&ro); err == nil && !ro {
				saw.Store(true)
			}
			db.Close()
		}
	}()
	return func() bool {
		close(quit)
		wg.Wait()
		return saw.Load()
	}
}

// TestReplicaLoadEndsWithNoCopiedLockMarker: a full dump or a clone onto a
// server that was never quarantined (first install, resync) copies the
// donor's dbpanel_cek grants; the job ends with dbp-nobody or no marker, the
// server never writable. A donor with dbp-nobody or none costs one read: no
// write and no lift.
func TestReplicaLoadEndsWithNoCopiedLockMarker(t *testing.T) {
	type kase struct {
		clone bool
		role  string
	}
	name := func(k kase) string {
		n := "full dump"
		if k.clone {
			n = "clone"
		}
		if k.role == "" {
			return n + "/first install"
		}
		return n + "/resync"
	}
	for _, k := range []kase{{false, ""}, {false, "replica"}, {true, ""}, {true, "replica"}} {
		t.Run(name(k)+"/donor lock marker", func(t *testing.T) {
			r := newReplicaLoadRig(t, k.clone, "", k.role, "lock")
			ml := &markLog{}
			ml.install(t, r.d, true, nil)
			stop := watchWritable(r.target)
			r.load()
			if stop() {
				t.Error("the server was writable for applications during the load")
			}
			wantMarker(t, r.tdb, "after the job", int(mysql.MarkerNobody))
			calls := ml.all()
			if len(calls) != 1 || calls[0].name != mysql.NobodyMarker || !calls[0].ro {
				t.Errorf("marker writes = %+v; want exactly one dbp-nobody with read_only on", calls)
			}
			if got := r.pending(); got != "" {
				t.Errorf("record %q left after the job", got)
			}
			r.wantFlagsOn("after the job")
		})
	}
	for _, k := range []kase{{false, "replica"}, {true, ""}} {
		for _, donor := range []string{"nobody", ""} {
			t.Run(name(k)+"/donor "+donor, func(t *testing.T) {
				r := newReplicaLoadRig(t, k.clone, "", k.role, donor)
				ml := &markLog{}
				ml.install(t, r.d, true, nil)
				r.load()
				if n := ml.n(); n != 0 {
					t.Errorf("%d marker writes (so lifts) for a donor that carries %q; want none", n, donor)
				}
				want := mysql.MarkerNobody
				if donor == "" {
					want = mysql.MarkerAbsent
				}
				wantMarker(t, r.tdb, "after the job", int(want))
				if got := r.pending(); got != "" {
					t.Errorf("record %q left after the job", got)
				}
				r.wantFlagsOn("after the job")
			})
		}
	}
}

// TestReplicaLoadMarkerResetFailureFailsJob: a reset that fails fails the job
// with P341 (never a silent pass); the server stays read-only, the record
// stands, and the same job run again resets the marker.
func TestReplicaLoadMarkerResetFailureFailsJob(t *testing.T) {
	r := newReplicaLoadRig(t, false, "", "replica", "lock")
	ml := &markLog{}
	ml.install(t, r.d, false, errors.New("write refused for the test"))
	done := r.start()
	if done.OK {
		t.Fatalf("job = %+v; want it failed", done)
	}
	for _, want := range []string{"tanda kunci promote di MySQL server ini masih tanda kunci atau tidak terbaca",
		"write refused for the test", `"Ulangi dari tahap ini"`} {
		if !strings.Contains(done.Error, want) {
			t.Errorf("job error %q lacks %q", done.Error, want)
		}
	}
	if m, err := mysql.ReadOwnMarker(context.Background(), r.tdb); err != nil || m.Kind != mysql.MarkerLock {
		t.Errorf("marker after the failed job = %+v, %v; want the copy's lock marker", m, err)
	}
	if r.pending() == "" {
		t.Error("no record left for the guard after a failed reset")
	}
	r.wantFlagsOn("after the failed job")
	// The same job again: it copies again and resets.
	ml2 := &markLog{}
	ml2.install(t, r.d, true, nil)
	r.load()
	wantMarker(t, r.tdb, "after the second run", int(mysql.MarkerNobody))
	if r.pending() != "" {
		t.Error("record left after the second run")
	}
	r.wantFlagsOn("after the second run")
}

// TestReplicaLoadRefusedWhenRecordCannotBeWritten: the record is written
// before the load changes anything; one that cannot be written refuses the
// load with P342 and nothing is copied.
func TestReplicaLoadRefusedWhenRecordCannotBeWritten(t *testing.T) {
	r := newReplicaLoadRig(t, false, "", "replica", "lock")
	if err := os.Mkdir(filepath.Join(r.dir, mysql.LoadMarkerPendingFile), 0o755); err != nil {
		t.Fatal(err)
	}
	done := r.start()
	if done.OK || !strings.Contains(done.Error, "tidak ada yang diubah di server ini") ||
		!strings.Contains(done.Error, "pemeriksaan tanda kunci promote") {
		t.Fatalf("job = %+v; want P342", done)
	}
	var n int
	if err := r.tdb.QueryRow("SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = 'toko'").Scan(&n); err != nil || n != 0 {
		t.Errorf("toko copied (%d, %v) although the load was refused", n, err)
	}
}

// TestReplicaLoadDiedBeforeResetIsRepaired: the agent died after the copy and
// before the reset: the record and the copied lock marker stand. The
// replica's regular guard round (after the restart) resets it, through the
// lift gate, with the server read-only throughout; a guard round that finds
// dbp-nobody under a record only reads it. The job run again also repairs.
func TestReplicaLoadDiedBeforeResetIsRepaired(t *testing.T) {
	r := newReplicaLoadRig(t, false, "", "replica", "lock")
	restore := mysql.SetMarkPromote(died)
	done := r.start()
	restore()
	if done.OK {
		t.Fatalf("job = %+v; want it failed (the stand-in for a death)", done)
	}
	gen := r.pending()
	if gen == "" {
		t.Fatal("no record after the failed job")
	}
	if m, err := mysql.ReadOwnMarker(context.Background(), r.tdb); err != nil || m.Kind != mysql.MarkerLock {
		t.Fatalf("marker = %+v, %v; want the copy's lock marker", m, err)
	}
	// A new agent process: new driver, nothing in memory.
	creds := &memCreds{p: proto.ConnectParams{User: "root"}}
	d2 := &mysql.Driver{Host: r.target.HostWith(creds), Creds: creds, PinDir: r.dir, LiftLock: lockPath(t),
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen")}
	d2.Register(commands.NewRegistry())
	ml := &markLog{}
	ml.install(t, d2, true, nil)
	stop := watchWritable(r.target)
	t0 := time.Now()
	if err := d2.GuardTick(context.Background(), t0); err != nil {
		t.Fatal(err)
	}
	if stop() {
		t.Error("the server was writable for applications during the repair")
	}
	wantMarker(t, r.tdb, "after the guard round", int(mysql.MarkerNobody))
	if got := r.pending(); got != "" {
		t.Errorf("record %q left after the repair", got)
	}
	if calls := ml.all(); len(calls) != 1 || !calls[0].ro {
		t.Errorf("marker writes = %+v; want one, with read_only on", calls)
	}
	r.wantFlagsOn("after the repair")
	// A record over dbp-nobody: read, no write, no lift, record removed.
	if _, err := d2.Pins().SetLoadMarkerPending(); err != nil {
		t.Fatal(err)
	}
	lifts := d2.LiftSends()
	if err := d2.GuardTick(context.Background(), t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, l := ml.n(), d2.LiftSends()-lifts; n != 1 || l != 0 {
		t.Errorf("a round over dbp-nobody made %d extra marker writes and %d lifts; want none", n-1, l)
	}
	if got := r.pending(); got != "" {
		t.Errorf("record %q left after a read of dbp-nobody", got)
	}
}

// TestReplicaGuardRepairBacksOff: a repair that fails is asked again after
// one minute, then two, never every round; once the cause is gone the next
// attempt resets and removes the record. With no record a round reads
// nothing.
func TestReplicaGuardRepairBacksOff(t *testing.T) {
	r := newQuarantineRig(t)
	replUser(t, r.inst)
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	if err := r.d.Pins().SetRole("replica"); err != nil {
		t.Fatal(err)
	}
	ml := &markLog{}
	ml.install(t, r.d, false, errors.New("refused for the test"))
	t0 := time.Now()
	tick := func(after time.Duration) {
		t.Helper()
		if err := r.d.GuardTick(context.Background(), t0.Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	tick(0)
	if n := ml.n(); n != 0 {
		t.Fatalf("%d writes with no record", n)
	}
	if _, err := r.d.Pins().SetLoadMarkerPending(); err != nil {
		t.Fatal(err)
	}
	tick(0)
	tick(5 * time.Second)
	tick(30 * time.Second)
	if n := ml.n(); n != 1 {
		t.Errorf("%d attempts inside the back-off, want 1", n)
	}
	tick(61 * time.Second)
	if n := ml.n(); n != 2 {
		t.Errorf("%d attempts after one minute, want 2", n)
	}
	if pinFile(t, r.dir, mysql.LoadMarkerPendingFile) == "" {
		t.Error("the record went although the repair failed")
	}
	restore := mysql.SetMarkPromote(func(ctx context.Context, db *sql.DB, name string) error {
		return r.d.RealMarkPromote(ctx, db, name)
	})
	defer restore()
	tick(61*time.Second + 121*time.Second)
	wantMarker(t, r.db, "after the cause was gone", int(mysql.MarkerNobody))
	if pinFile(t, r.dir, mysql.LoadMarkerPendingFile) != "" {
		t.Error("record left after the repair")
	}
}

// TestLoadMarkerStepPinsUnreadableKeepsRecord: the step after a load reads the
// role with RoleErr; pins that cannot be read are not "not a master": the
// step returns the error, keeps the record and leaves the marker as it was
// (an over-refusal, never a reset of a real lock's marker), and its operator
// text (P368) says that the marker was not examined.
func TestLoadMarkerStepPinsUnreadableKeepsRecord(t *testing.T) {
	r := newQuarantineRig(t)
	replUser(t, r.inst)
	writeLockMarker(t, r.d, r.db, keepCandUUID)
	if _, err := r.d.Pins().SetLoadMarkerPending(); err != nil {
		t.Fatal(err)
	}
	gen, _, _ := r.d.Pins().LoadMarkerPending()
	writeRaw(t, r.dir, mysql.RoleFile, "bukan-peran")
	if _, err := r.d.Pins().RoleErr(); err == nil {
		t.Fatal("the role pin reads")
	}
	err := r.d.CheckLoadMarker(context.Background(), r.db, gen)
	if err == nil {
		t.Fatal("the step answered nil with unreadable pins")
	}
	if pinFile(t, r.dir, mysql.LoadMarkerPendingFile) == "" {
		t.Error("the record went with unreadable pins")
	}
	wantMarker(t, r.db, "marker after the refused step", int(mysql.MarkerLock))
	want := fmt.Sprintf(`Setelah salinan data, agent belum bisa memeriksa tanda kunci promote di MySQL server ini karena pin peran agent tidak bisa dibaca (%s); tanda itu dan catatan pemeriksaannya dibiarkan. Perbaiki sebabnya, lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu. Jangan jadikan server ini master sebelum tanda itu beres`, err)
	if got := mysql.LoadMarkerKept(err); got == nil || got.Error() != want {
		t.Errorf("text = %v; want\n%s", got, want)
	}
	// Other failures keep P341.
	if got := mysql.LoadMarkerKept(errors.New("ditolak")); got == nil || !strings.HasPrefix(got.Error(), "Setelah salinan data, tanda kunci promote di MySQL server ini masih tanda kunci") {
		t.Errorf("other failure text = %v; want P341", got)
	}
}

// TestReplicaLoadAccountsReplaced: a full dump whose accounts replace the
// stored login cannot reset the copied marker at the end of the job (the
// login is refused). The record stands. Once the login works (the operator's
// reconnect), configureReplication, the next step of the install or the
// resync, resets the marker before it answers: it fails with P341 while the
// reset fails, and so does not let the job report success. The guard does the
// same without it.
func TestReplicaLoadAccountsReplaced(t *testing.T) {
	reconnect := func(r *replicaLoadRig) {
		execAll(t, r.tdb, "SET GLOBAL super_read_only = OFF", "CREATE USER adm@localhost IDENTIFIED BY "+sqlLiteral(admPassword),
			"GRANT ALL PRIVILEGES ON *.* TO adm@localhost WITH GRANT OPTION", "SET GLOBAL super_read_only = ON")
	}
	replaced := func(t *testing.T) *replicaLoadRig {
		r := newReplicaLoadRig(t, false, "adm", "replica", "lock")
		if sr := r.load(); !sr.AdminReplaced {
			t.Fatalf("result = %+v; want AdminReplaced", sr)
		}
		if m, err := mysql.ReadOwnMarker(context.Background(), r.tdb); err != nil || m.Kind != mysql.MarkerLock {
			t.Fatalf("marker after the load = %+v, %v; want the copy's lock marker", m, err)
		}
		if r.pending() == "" {
			t.Fatal("no record for the step after the reconnect")
		}
		return r
	}
	t.Run("configureReplication", func(t *testing.T) {
		r := replaced(t)
		if resp := r.settle(); resp.OK {
			t.Errorf("configureReplication with a refused login = %+v; want it refused", resp)
		}
		reconnect(r)
		restore := mysql.SetMarkPromote(func(context.Context, *sql.DB, string) error { return errors.New("write refused for the test") })
		resp := r.settle()
		restore()
		if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "tanda kunci promote di MySQL server ini masih tanda kunci atau tidak terbaca") ||
			!strings.Contains(resp.Error.Message, "write refused for the test") {
			t.Errorf("configureReplication with a failing reset = %+v; want P341", resp)
		}
		if r.pending() == "" {
			t.Error("record gone although the reset failed")
		}
		decode[proto.ReplicaStatus](t, r.settle())
		wantMarker(t, r.tdb, "after configureReplication", int(mysql.MarkerNobody))
		if r.pending() != "" {
			t.Error("record left after the reset")
		}
		r.wantFlagsOn("after configureReplication")
	})
	t.Run("guard", func(t *testing.T) {
		r := replaced(t)
		if err := r.d.GuardTick(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
		wantMarker(t, r.tdb, "guard round with the login refused", int(mysql.MarkerLock))
		if r.pending() == "" {
			t.Error("record gone before the login worked")
		}
		reconnect(r)
		if err := r.d.GuardTick(context.Background(), time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		wantMarker(t, r.tdb, "guard round after the reconnect", int(mysql.MarkerNobody))
		if r.pending() != "" {
			t.Error("record left after the reset")
		}
		r.wantFlagsOn("after the guard")
	})
}

// TestOrphanMarkerRowsReadAsUnreadable: privilege rows of dbpanel_cek for a
// dbp- schema with no mysql.user row (a later CREATE USER would inherit them)
// read as an unreadable marker, never as "no account". A guard that finds
// them removes them through the lift gate (one lift, flags back on), so that
// an account made later starts with no marker; with no account and no such
// rows nothing is read as a marker and nothing lifts.
func TestOrphanMarkerRowsReadAsUnreadable(t *testing.T) {
	orphan := func(t *testing.T, db *sql.DB, schema string) {
		t.Helper()
		ctx := context.Background()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, s := range []string{"SET SESSION sql_log_bin = 0", "SET GLOBAL super_read_only = OFF",
			"INSERT INTO mysql.db (Host, Db, User, Select_priv) VALUES ('%', '" + schema + "', 'dbpanel_cek', 'Y')",
			"FLUSH PRIVILEGES", "SET GLOBAL super_read_only = ON"} {
			if _, err := conn.ExecContext(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	t.Run("no account no rows", func(t *testing.T) {
		r := newQuarantineRig(t)
		if _, err := mysql.ReadOwnMarker(context.Background(), r.db); !mysql.IsNoReplAccount(err) {
			t.Errorf("read = %v; want no account", err)
		}
	})
	t.Run("rows without the account", func(t *testing.T) {
		r := newQuarantineRig(t)
		orphan(t, r.db, "dbp-"+strings.ReplaceAll(donorUUID, "-", "")+"-0123456789abcdef-6553f100")
		_, err := mysql.ReadOwnMarker(context.Background(), r.db)
		if err == nil || mysql.IsNoReplAccount(err) {
			t.Fatalf("read = %v; want an unreadable marker, not no account", err)
		}
		execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		if err := r.d.Pins().SetQuarantinedAt(guardCandidateKey, ""); err != nil {
			t.Fatal(err)
		}
		lifts := r.d.LiftSends()
		r.tick()
		if l := r.d.LiftSends() - lifts; l != 1 {
			t.Errorf("%d lifts to remove the rows; want 1", l)
		}
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE User = 'dbpanel_cek'").Scan(&n); err != nil || n != 0 {
			t.Errorf("%d rows left (%v)", n, err)
		}
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
		}
		if _, err := mysql.ReadOwnMarker(context.Background(), r.db); !mysql.IsNoReplAccount(err) {
			t.Errorf("read after the removal = %v; want no account", err)
		}
		execAll(t, r.db, "SET GLOBAL super_read_only = OFF")
		replUser(t, r.inst)
		execAll(t, r.db, "SET GLOBAL super_read_only = ON")
		wantMarker(t, r.db, "a later account", int(mysql.MarkerAbsent))
		// A round with nothing left reads and lifts nothing.
		lifts = r.d.LiftSends()
		r.tick()
		if l := r.d.LiftSends() - lifts; l != 0 {
			t.Errorf("%d lifts in a normal round", l)
		}
	})
	t.Run("replica with a record", func(t *testing.T) {
		r := newQuarantineRig(t)
		orphan(t, r.db, "dbp-nobody")
		execAll(t, r.db, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
		if err := r.d.Pins().SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.d.Pins().SetLoadMarkerPending(); err != nil {
			t.Fatal(err)
		}
		r.tick()
		var n int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM mysql.db WHERE User = 'dbpanel_cek'").Scan(&n); err != nil || n != 0 {
			t.Errorf("%d rows left (%v)", n, err)
		}
		if got := pinFile(t, r.dir, mysql.LoadMarkerPendingFile); got != "" {
			t.Errorf("record %q left", got)
		}
		if sro, ro := readOnly(t, r.db); !sro || !ro {
			t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
		}
	})
}

// cliSetRoleDuringCopy is what root's set-role away from quarantined does,
// run in the middle of a rebuild copy: the marker step (which cannot lift
// while the job holds the lift, and reads the marker as it was before the
// copy), a record only when none stands, and the role change. It never
// removes a record.
func cliSetRoleDuringCopy(t *testing.T, r *rebuildRig, to string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	p := r.d.Pins()
	if err := mysql.ResetMarkerBeforeRoleChange(ctx, r.target.Host(), p, r.d.LiftLock); err != nil {
		if _, pending, rerr := p.LoadMarkerPending(); !pending || rerr != nil {
			if _, err := p.SetLoadMarkerPending(); err != nil {
				t.Errorf("record: %v", err)
			}
		}
	}
	if err := p.SetRole(to); err != nil {
		t.Errorf("set-role %s: %v", to, err)
	}
}

// TestSetRoleDuringRebuildCopyIsRepaired: root's set-role away from quarantined
// while a rebuild copy runs (the marker is read before the copy, or cannot be
// replaced while the job holds the lift) must not leave the donor's lock
// marker on the server: the record written before the copy stands until a
// reset that happened after it. With the accounts replaced the login works
// again only after the reconnect; the guard (also of a restarted agent) then
// resets the marker, and a guard round in the middle of the copy resets
// nothing and removes nothing.
func TestSetRoleDuringRebuildCopyIsRepaired(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		for _, pre := range []string{"kept lock marker", "nobody"} {
			for _, to := range []string{"replica", "master"} {
				name := "accounts kept"
				admin := ""
				if replaced {
					name, admin = "accounts replaced", "adm"
				}
				t.Run(name+"/pre-copy "+pre+"/to "+to, func(t *testing.T) {
					r := newRebuildRigAs(t, false, admin)
					ctx := context.Background()
					if pre == "nobody" {
						if err := r.d.RealMarkPromote(ctx, r.tdb, mysql.NobodyMarker); err != nil {
							t.Fatal(err)
						}
					}
					ml := &markLog{}
					ml.install(t, r.d, true, nil)
					var midCopy int
					restore := mysql.SetLoadBegan(func() {
						cliSetRoleDuringCopy(t, r, to)
						// A guard round in the middle of the copy (the role is
						// no longer quarantined): it must neither reset nor
						// remove the record.
						midCopy = ml.n()
						if err := r.d.GuardTick(ctx, time.Now()); err != nil {
							t.Errorf("guard in the middle of the copy: %v", err)
						}
						midCopy = ml.n() - midCopy
					})
					r.rig.run(t, "mysql.dumpFrom", dumpParams(r.master))
					restore()
					r.tdb.Close()
					r.tdb = rootDB(t, r.target)
					if midCopy != 0 {
						t.Errorf("%d marker writes by a guard round in the middle of the copy", midCopy)
					}
					if replaced {
						if m, err := mysql.ReadOwnMarker(ctx, r.tdb); err != nil || m.Kind != mysql.MarkerLock {
							t.Fatalf("marker after the copy = %+v, %v; want the donor's lock marker", m, err)
						}
						if pinFile(t, r.dir, mysql.LoadMarkerPendingFile) == "" {
							t.Fatal("no record after a copy whose marker was not seen settled")
						}
						execAll(t, r.tdb, "SET GLOBAL super_read_only = OFF", "CREATE USER adm@localhost IDENTIFIED BY "+sqlLiteral(admPassword),
							"GRANT ALL PRIVILEGES ON *.* TO adm@localhost WITH GRANT OPTION", "SET GLOBAL super_read_only = ON")
						// The agent restarted meanwhile.
						creds := &memCreds{p: proto.ConnectParams{User: "adm", Password: admPassword}}
						d2 := &mysql.Driver{Host: r.target.HostWith(creds), Creds: creds, PinDir: r.dir, LiftLock: lockPath(t),
							SeenPath: filepath.Join(t.TempDir(), "replicas-seen")}
						d2.Register(commands.NewRegistry())
						if err := d2.GuardTick(ctx, time.Now()); err != nil {
							t.Fatal(err)
						}
					} else if err := r.d.GuardTick(ctx, time.Now()); err != nil {
						t.Fatal(err)
					}
					wantMarker(t, r.tdb, "after the guard round that follows the copy", int(mysql.MarkerNobody))
					if got := pinFile(t, r.dir, mysql.LoadMarkerPendingFile); got != "" {
						t.Errorf("record %q left after a reset that followed the copy", got)
					}
					if sro, ro := readOnly(t, r.tdb); !sro || !ro {
						t.Errorf("flags super_read_only=%v read_only=%v", sro, ro)
					}
				})
			}
		}
	}
}
