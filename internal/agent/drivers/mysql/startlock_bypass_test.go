package mysql_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p169 is P169 (design D52) with the words for the service.
func p169(service string) string {
	return "Pada start terakhir yang dilihat agent, MySQL tidak menjalankan berkas kunci start, dan agent tidak menemukan sebabnya. Minta administrator MySQL memeriksa " +
		service + "; alasan ini berakhir sesudah start berikutnya yang tidak terlihat melewati kunci, selagi agent berjalan"
}

// seenAsStart is how long a real-mysqld test lets MySQL run before it
// restarts it: the guard tells a restart by Uptime falling short of what
// it predicts, give or take mysqlUptimeSlack (2 s), so a restart within
// about 2 s of the guard's last reading is not seen as a start.
const seenAsStart = 4 * time.Second

// startMysqldWith stops inst and starts its mysqld again with args on the
// command line after its own option file, as a unit or a hand start that
// passes mysqld options of its own would; inst's Restart, Stop and
// teardown find the server by its pid file as usual. It waits seenAsStart
// first. An error carries the end of the error log.
func startMysqldWith(t *testing.T, inst *testmysql.Instance, args ...string) error {
	t.Helper()
	time.Sleep(seenAsStart)
	inst.Stop(t)
	mysqld, err := mysql.FindMysqld(probe.RealSystem())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, mysqld, append([]string{"--defaults-file=" + inst.ConfigFile, "--daemonize"}, args...)...)
	cmd.Dir = inst.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		log, _ := os.ReadFile(inst.ErrorLog)
		if len(log) > 4096 {
			log = log[len(log)-4096:]
		}
		return fmt.Errorf("start mysqld %v: %v\n%s\n%s", args, err, out, log)
	}
	if err := inst.Service().WaitReady(ctx, time.Minute); err != nil {
		return fmt.Errorf("mysqld %v not ready: %v", args, err)
	}
	return nil
}

// restartClean is inst.Restart after seenAsStart.
func restartClean(t *testing.T, inst *testmysql.Instance) {
	t.Helper()
	time.Sleep(seenAsStart)
	inst.Restart(t)
}

// startKind is the entry of kind in the stored start result, as the
// snapshot carries it.
func startKind(d *mysql.Driver, kind string) (proto.StartKindState, bool) {
	sr := d.StartResult(time.Now())
	if sr == nil {
		return proto.StartKindState{}, false
	}
	for _, k := range sr.Kinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return proto.StartKindState{}, false
}

// lockedQuarantine is a real MySQL started with its start lock, read-only
// PERSISTed, and a guard driver on quarantined pins whose first round
// judged that start ok. The lock file is then dated an hour back, so it is
// older than every later start.
func lockedQuarantine(t *testing.T) (*testmysql.Instance, *guardRig, time.Time) {
	t.Helper()
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	if err := mysql.WriteStartLock(context.Background(), inst.Host()); err != nil {
		t.Fatal(err)
	}
	inst.Restart(t)
	r := newGuardRig(t, inst, pinDir(t, "quarantined", guardCandidateKey))
	now := time.Now()
	r.tickAt(now)
	if got := startEvents(t, r.ev); len(got) != 1 || got[0].Result != proto.QuarantineStartOK || got[0].InitFile != r.lock {
		t.Fatalf("start events after the locked start = %+v, want one ok with %s", got, r.lock)
	}
	if st := r.d.StartLock(); st == nil || !st.Locked {
		t.Fatalf("start lock after the locked start = %+v, want locked", st)
	}
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(r.lock, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	return inst, r, now
}

// TestBypassedStartsRecordedAndEnded is U19 (d) as measured on mysqld
// 8.0.46 (ruling R127), on a quarantined server whose start lock is in
// place: --skip-init-file and an empty --init-file= make mysqld abort
// ("Failed to open the bootstrap file 0" / "(null)"), so nothing is
// recorded; --init-file=<another file> starts and is recorded bypassed,
// also when the round finds it writable; --skip-init-file with a file
// named 0 in the datadir starts and runs that file, recorded bypassed; a
// start without such an option ends the record. It fails when a MySQL
// version changes any of these.
func TestBypassedStartsRecordedAndEnded(t *testing.T) {
	inst, r, _ := lockedQuarantine(t)
	db := rootDB(t, inst)
	other := filepath.Join(inst.Dir, "other-init.sql")
	if err := os.WriteFile(other, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var lastID string
	for _, c := range []struct {
		name     string
		arg      string
		zeroFile bool   // a file named 0 in the datadir
		aborts   string // the error log line of a start that aborts
		initFile string // @@init_file of a start that comes up
		writable bool   // the round finds the start writable as well
	}{
		{name: "skip-init-file", arg: "--skip-init-file", aborts: "Failed to open the bootstrap file 0"},
		{name: "empty init file", arg: "--init-file=", aborts: "Failed to open the bootstrap file (null)"},
		{name: "another init file", arg: "--init-file=" + other, initFile: other, writable: true},
		{name: "skip-init-file with a file named 0", arg: "--skip-init-file", zeroFile: true, initFile: "0"},
	} {
		if c.zeroFile {
			if err := os.WriteFile(filepath.Join(inst.DataDir, "0"), []byte("SELECT 1;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		events := len(startEvents(t, r.ev))
		err := startMysqldWith(t, inst, c.arg)
		if c.aborts != "" {
			if err == nil || !strings.Contains(err.Error(), c.aborts) {
				t.Fatalf("%s: start error %v, want mysqld to abort with %q", c.name, err, c.aborts)
			}
			r.tickAt(time.Now())
			k, ok := startKind(r.d, proto.QuarantineStartBypassed)
			f, fok := startKind(r.d, proto.QuarantineStartFailed)
			if n := len(startEvents(t, r.ev)); n != events || (ok && !k.Over) || fok {
				t.Errorf("%s: after a round with MySQL down: %d start events (want %d), bypassed %+v (%v), failed %+v (%v); want nothing recorded",
					c.name, n, events, k, ok, f, fok)
			}
			inst.Restart(t)
			r.tickAt(time.Now())
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var initFile string
		if err := db.QueryRow("SELECT IFNULL(@@global.init_file, '')").Scan(&initFile); err != nil {
			t.Fatalf("%s: read init_file: %v", c.name, err)
		}
		if initFile != c.initFile {
			t.Errorf("%s: @@init_file = %q, want %q", c.name, initFile, c.initFile)
		}
		if c.writable {
			execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
		}
		r.tickAt(time.Now())
		evs := startEvents(t, r.ev)
		if len(evs) != events+1 {
			t.Fatalf("%s: start events %+v, want one more", c.name, evs)
		}
		ev := evs[len(evs)-1]
		want := proto.QuarantineStartBypassed
		if c.writable {
			want = proto.QuarantineStartLate
		}
		k, ok := startKind(r.d, proto.QuarantineStartBypassed)
		if ev.Result != want || !ev.Bypassed || !ok || k.Over || k.StartID != ev.StartID || k.StartID == lastID {
			t.Errorf("%s: event %+v, bypassed entry %+v (present %v); want %s, recorded bypassed, not over", c.name, ev, k, ok, want)
		}
		lastID = k.StartID
	}

	restartClean(t, inst)
	r.tickAt(time.Now())
	evs := startEvents(t, r.ev)
	ev := evs[len(evs)-1]
	k, ok := startKind(r.d, proto.QuarantineStartBypassed)
	if ev.Bypassed || ev.InitFile != r.lock || !ok || !k.Over || k.StartID != lastID {
		t.Errorf("start without the options: event %+v, bypassed entry %+v (present %v); want the lock used and the entry over", ev, k, ok)
	}
}

// TestGuardRechecksInTheRoundThatJudgesAStart: P169 comes in the guard
// round that judges a bypassed start and goes in the round that judges
// the next clean start, without waiting for the minute's check. The
// rounds' clocks stay within that minute.
func TestGuardRechecksInTheRoundThatJudgesAStart(t *testing.T) {
	inst, r, t0 := lockedQuarantine(t)
	other := filepath.Join(inst.Dir, "other-init.sql")
	if err := os.WriteFile(other, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.tickAt(t0.Add(time.Second))
	if st := r.d.StartLock(); st == nil || !st.Locked {
		t.Fatalf("before the bypassed start: %+v, want locked", st)
	}
	if err := startMysqldWith(t, inst, "--init-file="+other); err != nil {
		t.Fatal(err)
	}
	r.tickAt(t0.Add(2 * time.Second))
	if st := r.d.StartLock(); st == nil || st.Locked || st.Reason != p169("perintah yang menjalankan mysqld") {
		t.Fatalf("round that judged the bypassed start: %+v, want P169", st)
	}
	restartClean(t, inst)
	r.tickAt(t0.Add(3 * time.Second))
	if st := r.d.StartLock(); st == nil || !st.Locked || st.Reason != "" {
		t.Fatalf("round that judged the clean start: %+v, want locked", st)
	}
}

// TestBypassReasonAfterAgentDownStartStillStands (Review Focus 5): MySQL
// restarted cleanly while the agent was down is not judged; the first
// report of the new agent still says P169, and its first guard round that
// reaches MySQL judges the running mysqld and ends it.
func TestBypassReasonAfterAgentDownStartStillStands(t *testing.T) {
	inst, r, _ := lockedQuarantine(t)
	other := filepath.Join(inst.Dir, "other-init.sql")
	if err := os.WriteFile(other, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := startMysqldWith(t, inst, "--init-file="+other); err != nil {
		t.Fatal(err)
	}
	r.tickAt(time.Now())
	if st := r.d.StartLock(); st == nil || st.Locked {
		t.Fatalf("after the bypassed start: %+v, want P169", st)
	}
	// The agent stops; MySQL is started again with its lock; a new agent
	// starts, reading the start result from the file.
	inst.Restart(t)
	g := newGuardRig(t, inst, r.dir)
	g.d.StartResultPath = filepath.Join(filepath.Dir(r.d.SeenPath), "start-result")
	if s := g.d.Snapshot(context.Background()); s.StartLock == nil || s.StartLock.Locked || s.StartLock.Reason != p169("perintah yang menjalankan mysqld") {
		t.Fatalf("first report of the new agent: %+v, want P169", s.StartLock)
	}
	g.tickAt(time.Now())
	if st := g.d.StartLock(); st == nil || !st.Locked {
		t.Fatalf("after the new agent's first round: %+v, want locked", st)
	}
	if s := g.d.Snapshot(context.Background()); s.StartLock == nil || !s.StartLock.Locked {
		t.Errorf("report after the first round: %+v, want locked", s.StartLock)
	}
}

// bypassHost is newBaseDirHost (no <basedir>/my.cnf) of kind with the
// service name name.
func bypassHost(t *testing.T, kind, name string) (*baseDirFakeHost, string) {
	t.Helper()
	h, lock := newBaseDirHost(t, kind, t.TempDir(), false)
	l := h.Layout()
	l.ServiceName = name
	h.Host = mysql.NewHost(l, nil, nil, probe.RealSystem(), nil)
	return h, lock
}

// bypassDriver is a driver over h on pins of role (quarantined: under
// guardCandidateKey) whose start result lives at path.
func bypassDriver(t *testing.T, h mysql.Host, role, path string) *mysql.Driver {
	t.Helper()
	d := newPinRig(t, h, pinDir(t, role, guardCandidateKey)).d
	d.StartResultPath = path
	return d
}

// recordStart keeps a start judged at at in d's start result.
func recordStart(t *testing.T, d *mysql.Driver, result string, bypassed bool, at time.Time) {
	t.Helper()
	if err := d.RecordJudgedStart(mysql.StartResultRecord{Result: result, Decided: at}, bypassed); err != nil {
		t.Fatal(err)
	}
}

// threeAnswers are the start lock states of the three callers, each from
// a new driver over h reading the start result at path: the first report
// (before any guard round), the guard's first round, and lockStart.
func threeAnswers(t *testing.T, h mysql.Host, path string) (first, guard, lock proto.StartLockState) {
	t.Helper()
	ctx := context.Background()
	s := bypassDriver(t, h, "quarantined", path).Snapshot(ctx)
	if s.StartLock == nil {
		t.Fatal("first report carries no start lock")
	}
	g := bypassDriver(t, h, "quarantined", path)
	if err := g.GuardTick(ctx, time.Now()); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	gs := g.StartLock()
	if gs == nil {
		t.Fatal("guard keeps no start lock state")
	}
	return *s.StartLock, *gs, bypassDriver(t, h, "quarantined", path).LockStart(ctx, h)
}

func TestBypassReasonStandsUntilLaterStart(t *testing.T) {
	h, _ := bypassHost(t, mysql.ServiceSystemd, "mysql.service")
	path := filepath.Join(t.TempDir(), "start-result")
	d := bypassDriver(t, h, "quarantined", path)
	ctx := context.Background()
	if d.StartBypassed() {
		t.Fatal("bypassed with no start result")
	}
	if st := d.LockStart(ctx, h); !st.Locked || st.Reason != "" {
		t.Fatalf("no start result: %+v, want locked", st)
	}
	t0 := time.Now()
	recordStart(t, d, proto.QuarantineStartBypassed, true, t0)
	want := p169("unit mysql.service dan drop-in-nya")
	if st := d.LockStart(ctx, h); !d.StartBypassed() || st.Locked || st.Reason != want {
		t.Fatalf("after a bypassed start: %+v, want not locked with\n%s", st, want)
	}
	// A failed start does not end it.
	recordStart(t, d, proto.QuarantineStartFailed, false, t0.Add(time.Second))
	if st := d.LockStart(ctx, h); st.Locked || st.Reason != want {
		t.Fatalf("after a failed start: %+v, want P169 still", st)
	}
	recordStart(t, d, proto.QuarantineStartOK, false, t0.Add(2*time.Second))
	if st := d.LockStart(ctx, h); d.StartBypassed() || !st.Locked || st.Reason != "" {
		t.Fatalf("after a later clean start: %+v, want locked", st)
	}
	// The status itself, without a driver.
	if st := mysql.StartLockStatus(ctx, h, true); st.Locked || st.Reason != want {
		t.Errorf("StartLockStatus bypassed: %+v", st)
	}
}

func TestBypassReasonPerServiceKind(t *testing.T) {
	cases := []struct{ kind, name, words string }{
		{mysql.ServiceMysqldSafe, "mysqld_safe", "perintah yang menjalankan mysqld"},
		{mysql.ServiceUnknown, "", "perintah yang menjalankan mysqld"},
		{"test", "", "perintah yang menjalankan mysqld"},
		// A name not on the fixed lists is never shown.
		{mysql.ServiceSystemd, "dbpanel-other.service", "perintah yang menjalankan mysqld"},
		{mysql.ServiceInitScript, "/tmp/mysql", "perintah yang menjalankan mysqld"},
	}
	for _, u := range mysql.SystemdUnits {
		cases = append(cases, struct{ kind, name, words string }{mysql.ServiceSystemd, u, "unit " + u + " dan drop-in-nya"})
	}
	for _, s := range mysql.InitScripts {
		cases = append(cases, struct{ kind, name, words string }{mysql.ServiceInitScript, s, "skrip " + s})
	}
	longest := 0
	for _, c := range cases {
		got := mysql.BypassReason(mysql.Layout{ServiceKind: c.kind, ServiceName: c.name})
		if want := p169(c.words); got != want {
			t.Errorf("%s %q:\n got %s\nwant %s", c.kind, c.name, got, want)
		}
		longest = max(longest, len(got))
	}
	if longest > 296 {
		t.Errorf("longest P169 is %d bytes, want at most 296", longest)
	}
	t.Logf("longest P169: %d bytes", longest)
}

// TestBypassNeverOverridesTodaysReason continues
// TestStartLockNeverLooserThanToday with a stored start that did not use
// the lock: wherever today's check says not locked, the answer is today's,
// reason included.
func TestBypassNeverOverridesTodaysReason(t *testing.T) {
	base := trustedDir(t)
	ctx := context.Background()
	for _, row := range notLockedTodayRows {
		for _, kind := range allServiceKinds {
			for _, cnf := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/cnf=%v", row.name, kind, cnf), func(t *testing.T) {
					h, lock := newBaseDirHost(t, kind, base, cnf)
					if cnf {
						t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
					}
					h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
					hh := row.setup(t, h, lock)
					today := mysql.CheckStartLock(ctx, hh)
					if today.Locked || today.Reason == "" {
						t.Fatalf("row is not a not-locked state today: %+v", today)
					}
					if got := mysql.StartLockStatus(ctx, hh, true); !reflect.DeepEqual(got, today) {
						t.Errorf("with a bypassed start %+v, today %+v", got, today)
					}
				})
			}
		}
	}
	// <basedir>/my.cnf's reason, too, comes before P169.
	h, lock := newBaseDirHost(t, mysql.ServiceInitScript, base, true)
	t.Cleanup(func() { os.Remove(filepath.Join(base, "my.cnf")) })
	h.extra = "--user=nobody --init_file=" + lock + " --init_file=/op/extra.sql"
	want := mysql.StartLockStatus(ctx, h, false)
	if want.Locked || !strings.Contains(want.Reason, "/op/extra.sql") {
		t.Fatalf("basedir judgement: %+v, want not locked", want)
	}
	if got := mysql.StartLockStatus(ctx, h, true); !reflect.DeepEqual(got, want) {
		t.Errorf("basedir judgement with a bypassed start %+v, want %+v", got, want)
	}
}

func TestThreeCallersSameAnswer(t *testing.T) {
	for _, kind := range allServiceKinds {
		t.Run(kind, func(t *testing.T) {
			name := map[string]string{mysql.ServiceSystemd: "mysqld.service", mysql.ServiceInitScript: "/etc/init.d/mysql",
				mysql.ServiceMysqldSafe: "mysqld_safe"}[kind]
			h, _ := bypassHost(t, kind, name)
			path := filepath.Join(t.TempDir(), "start-result")
			d := bypassDriver(t, h, "quarantined", path)
			t0 := time.Now()
			recordStart(t, d, proto.QuarantineStartBypassed, true, t0)
			first, guard, lock := threeAnswers(t, h, path)
			want := mysql.BypassReason(h.Layout())
			if first.Locked || first.Reason != want || !reflect.DeepEqual(first, guard) || !reflect.DeepEqual(first, lock) {
				t.Errorf("bypassed: first report %+v, guard %+v, lockStart %+v; want all P169", first, guard, lock)
			}
			recordStart(t, d, proto.QuarantineStartOK, false, t0.Add(time.Second))
			first, guard, lock = threeAnswers(t, h, path)
			if !first.Locked || !reflect.DeepEqual(first, guard) || !reflect.DeepEqual(first, lock) {
				t.Errorf("ended: first report %+v, guard %+v, lockStart %+v; want all locked", first, guard, lock)
			}
		})
	}
}

// TestFirstSnapshotReadsStartResultFromFile: an agent just started, no
// guard round yet, the start-result file holds a bypassed entry: the first
// report carries P169.
func TestFirstSnapshotReadsStartResultFromFile(t *testing.T) {
	h, _ := bypassHost(t, mysql.ServiceInitScript, "/etc/init.d/mysqld")
	path := filepath.Join(t.TempDir(), "start-result")
	decided := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(path, []byte(`{"result":"bypassed","decided":"`+decided+`","kinds":{"bypassed":{"decided":"`+decided+`"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := bypassDriver(t, h, "quarantined", path).Snapshot(context.Background())
	if want := p169("skrip /etc/init.d/mysqld"); s.StartLock == nil || s.StartLock.Locked || s.StartLock.Reason != want {
		t.Fatalf("first report: %+v, want P169", s.StartLock)
	}
	// Ended by a later start: locked.
	if err := os.WriteFile(path, []byte(`{"result":"bypassed","decided":"`+decided+`","kinds":{"bypassed":{"decided":"`+decided+`","over":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := bypassDriver(t, h, "quarantined", path).Snapshot(context.Background()); s.StartLock == nil || !s.StartLock.Locked {
		t.Fatalf("first report with the entry over: %+v, want locked", s.StartLock)
	}
}

// TestBypassReasonGoneOutsideQuarantine: on a replica still carrying its
// lock line, the guard clears the start result first, so its check never
// says P169.
func TestBypassReasonGoneOutsideQuarantine(t *testing.T) {
	h, _ := bypassHost(t, mysql.ServiceSystemd, "mysql.service")
	path := filepath.Join(t.TempDir(), "start-result")
	recordStart(t, bypassDriver(t, h, "quarantined", path), proto.QuarantineStartBypassed, true, time.Now())
	d := bypassDriver(t, h, "replica", path)
	if err := d.GuardTick(context.Background(), time.Now()); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	if st := d.StartLock(); st == nil || !st.Locked || d.StartBypassed() {
		t.Errorf("replica with its lock line: %+v (bypassed %v), want locked", st, d.StartBypassed())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("start result file outside quarantine: %v, want removed", err)
	}
}

// TestQuarantinedStockInstallLocked: a stock install quarantined, with no
// start judged, is locked with no alert, for each service kind.
func TestQuarantinedStockInstallLocked(t *testing.T) {
	for _, c := range []struct{ kind, name string }{
		{mysql.ServiceSystemd, "mysql.service"}, {mysql.ServiceInitScript, "/etc/init.d/mysql"}, {mysql.ServiceMysqldSafe, "mysqld_safe"},
	} {
		h, _ := bypassHost(t, c.kind, c.name)
		path := filepath.Join(t.TempDir(), "start-result")
		first, guard, lock := threeAnswers(t, h, path)
		if !first.Locked || first.Reason != "" || !reflect.DeepEqual(first, guard) || !reflect.DeepEqual(first, lock) {
			t.Errorf("%s: first report %+v, guard %+v, lockStart %+v; want all locked", c.kind, first, guard, lock)
		}
		if sr := bypassDriver(t, h, "quarantined", path).StartResult(time.Now()); sr != nil {
			t.Errorf("%s: start result %+v, want none (no alert)", c.kind, sr)
		}
	}
}
