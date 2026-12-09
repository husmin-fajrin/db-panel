package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Task D13b: rule 1a, a writable server whose promote record does not
// prove the opening, and P158.

// p158 is P158 word for word: the old master, the cause (what the record
// lacks) and the old master's state.
const p158 = "server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s), " +
	"dan master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. " +
	"Langkah berikutnya ada di halaman pekerjaan promote itu di panel"

// p264 is P158's text for a locked server with no replication channel that
// holds a promote record of the old master: the old master, its state.
const p264 = "server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan " +
	"catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; " +
	"promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel"

const (
	causeNoRecord = "tidak ada catatan promote"
	causeOld      = "catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam"

	stateWritable      = "terbaca bisa ditulis"
	stateAppsOnly      = "terkunci untuk aplikasi saja"
	stateOpeningNow    = "sedang membuka kuncinya sendiri"
	stateUnreadable    = "menjawab tetapi tidak bisa dibaca (%s)"
	stateConnected     = "tidak menjawab dari server ini, tetapi penerima replika server ini masih tersambung ke sana"
	stateSilentPlanned = "tidak menjawab dari server ini"
	stateNoChannel     = "tidak menjawab dari server ini, dan server ini tidak punya kanal replikasi maupun catatan promote dari master itu"
)

// unprovedRig is a promote rig whose candidate is writable (both flags
// OFF, replication still configured and running) and, when withRecord,
// holds a promote record of the old master that carries no "opened" mark
// and is two hours old on the agent's clock.
type unprovedRig struct {
	*promoteRig
	at time.Time
}

const unprovedAge = 2 * time.Hour

func newUnprovedRig(t *testing.T, mode string, withRecord bool) *unprovedRig {
	t.Helper()
	r := &unprovedRig{promoteRig: newPromoteRig(t), at: time.Now().UTC().Truncate(time.Second)}
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	execAll(t, r.rdb, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF")
	if withRecord {
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: mode, OldSource: r.source, At: r.at}); err != nil {
			t.Fatal(err)
		}
	}
	r.d.Now = func() time.Time { return r.at.Add(unprovedAge) }
	return r
}

func (r *unprovedRig) causeOld() string { return fmt.Sprintf(causeOld, r.at.Format(time.RFC3339)) }

// removeChannel drops the candidate's replication configuration, as
// finishPromote's RESET REPLICA ALL does.
func (r *unprovedRig) removeChannel() {
	r.t.Helper()
	execAll(r.t, r.rdb, "STOP REPLICA", "RESET REPLICA ALL")
}

// wantFinished checks the job finished the promote on the writable
// candidate: promoted, both records gone.
func (r *unprovedRig) wantFinished(d proto.JobDone, mode string) proto.PromoteResult {
	r.t.Helper()
	res := promoteResult(r.t, d)
	r.wantPromoted(res, mode)
	if got := pinFile(r.t, r.dir, mysql.HoldFile); got != "" {
		r.t.Errorf("hold record left: %s", got)
	}
	return res
}

// wantRefused checks the job was refused with want word for word and the
// record on file is byte for byte as it was.
func (r *unprovedRig) wantRefusedKept(d proto.JobDone, want, before string) {
	r.t.Helper()
	if d.OK || d.Error != want {
		r.t.Errorf("promote = ok %v, %q\nwant %q", d.OK, d.Error, want)
	}
	if got := pinFile(r.t, r.dir, mysql.PromotingFile); got != before {
		r.t.Errorf("record %q -> %q; want it kept", before, got)
	}
	if got := pinFile(r.t, r.dir, mysql.RoleFile); got != "replica" {
		r.t.Errorf("role pin %q", got)
	}
}

// masterAgent is a driver for the old master beside its MySQL: the
// commands root and the panel run on the old master (mysql.quarantine).
func (r *unprovedRig) masterAgent() (*pinRig, string) {
	r.t.Helper()
	dir := pinDir(r.t, "master", "")
	m := newPinRig(r.t, r.master.Host(), dir)
	if err := mysql.RecordReplicasSeen(m.d.SeenPath, []string{"127.0.0.1"}, time.Now()); err != nil {
		r.t.Fatal(err)
	}
	return m, dir
}

func (r *unprovedRig) quarantineMaster(m *pinRig) proto.Response {
	r.t.Helper()
	return m.dispatch("mysql.quarantine", proto.QuarantineParams{NewMaster: proto.PeerCred{
		Host: "127.0.0.1", Port: r.replica.Port, User: "dbpanel_repl", Password: replPassword}})
}

// TestResumeUnprovedMeasurements (U13): a writable candidate whose
// promote record is two hours old without the mark, against the old
// master in each of the states an operator can leave it in. The
// expectation is rule 1a's: finishes in a, b, c, e, f and h; P158 in d
// and g. Every outcome is logged, so that a run against code without
// rule 1a gives the cause of each refusal.
func TestResumeUnprovedMeasurements(t *testing.T) {
	outcome := func(t *testing.T, tag string, d proto.JobDone) {
		t.Helper()
		t.Logf("U13 (%s): ok=%v error=%q", tag, d.OK, d.Error)
	}
	t.Run("a: old master locked by the promote lock", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromotePlanned, true)
		if _, err := mysql.LockWrites(context.Background(), r.mdb); err != nil {
			t.Fatal(err)
		}
		d := r.run(r.params(proto.PromotePlanned))
		outcome(t, "a", d)
		r.wantFinished(d, proto.PromotePlanned)
	})
	t.Run("b: old master quarantined itself", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromotePlanned, true)
		m, _ := r.masterAgent()
		if resp := r.quarantineMaster(m); !resp.OK {
			t.Fatalf("mysql.quarantine = %+v", resp.Error)
		}
		if sro, ro := readOnly(t, r.mdb); !sro || !ro {
			t.Fatalf("quarantined master: super_read_only=%v read_only=%v", sro, ro)
		}
		d := r.run(r.params(proto.PromotePlanned))
		outcome(t, "b", d)
		r.wantFinished(d, proto.PromotePlanned)
	})
	t.Run("c: old master down, receiver not connected", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromoteEmergency, true)
		r.masterDown()
		d := r.run(r.params(proto.PromoteEmergency))
		outcome(t, "c", d)
		r.wantFinished(d, proto.PromoteEmergency)
	})
	t.Run("d: old master alive but silent, receiver connected", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromoteEmergency, true)
		t.Cleanup(mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error { return fmt.Errorf("tidak menjawab (test)") }))
		t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
			return mysql.PeerState{Err: "tidak menjawab (test)"}
		}))
		before := pinFile(t, r.dir, mysql.PromotingFile)
		d := r.run(r.params(proto.PromoteEmergency))
		outcome(t, "d", d)
		r.wantRefusedKept(d, fmt.Sprintf(p158, r.source, r.causeOld(), stateConnected), before)
	})
	t.Run("e: old master locked, candidate's channel removed", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromotePlanned, true)
		if _, err := mysql.LockWrites(context.Background(), r.mdb); err != nil {
			t.Fatal(err)
		}
		r.removeChannel()
		d := r.run(r.params(proto.PromotePlanned))
		outcome(t, "e", d)
		r.wantFinished(d, proto.PromotePlanned)
	})
	t.Run("f: old master down, channel removed, record on file", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromoteEmergency, true)
		r.masterDown()
		r.removeChannel()
		d := r.run(r.params(proto.PromoteEmergency))
		outcome(t, "f", d)
		r.wantFinished(d, proto.PromoteEmergency)
	})
	t.Run("g: old master down, channel removed, no record", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromoteEmergency, false)
		r.masterDown()
		r.removeChannel()
		d := r.run(r.params(proto.PromoteEmergency))
		outcome(t, "g", d)
		r.wantRefusedKept(d, fmt.Sprintf(p158, r.source, causeNoRecord, stateNoChannel), "")
	})
	t.Run("h: old master opened, locked again by lock-master, quarantined by the panel", func(t *testing.T) {
		r := newUnprovedRig(t, proto.PromotePlanned, true)
		m, mdir := r.masterAgent()
		// The old master was unlocked by hand and took a write, then root
		// ran lock-master (both flags ON, lock file "cli").
		execAll(t, r.rdb, "STOP REPLICA")
		execAll(t, r.mdb, "INSERT INTO toko.t VALUES (7001)")
		if _, err := mysql.LockWrites(context.Background(), r.mdb); err != nil {
			t.Fatal(err)
		}
		if _, written, err := m.d.Pins().WriteLockIfNone(mysql.PromoteLock{Candidate: mysql.CLILockCandidate,
			Deadline: time.Now().Add(24 * time.Hour)}); err != nil || !written {
			t.Fatalf("lock-master lock: written %v, %v", written, err)
		}
		resp := r.quarantineMaster(m)
		t.Logf("U13 (h): mysql.quarantine on the master with a \"cli\" lock: ok=%v error=%+v lock file after: %q role: %q",
			resp.OK, resp.Error, pinFile(t, mdir, mysql.LockFile), pinFile(t, mdir, mysql.RoleFile))
		if !resp.OK {
			t.Fatalf("mysql.quarantine refused the master locked by lock-master: %+v", resp.Error)
		}
		d := r.run(r.params(proto.PromotePlanned))
		outcome(t, "h", d)
		r.wantFinished(d, proto.PromotePlanned)
	})
}

// oldMaster stands in for the old master's state as the candidate's agent
// reads it. Reads, signs and probes are answered by the stand-in; probes
// counts the probes sent.
type oldMaster struct {
	name   string
	state  string // the state P158 names
	read   mysql.PeerState
	sign   *mysql.PeerState
	probes error // what a probe answers
}

var (
	oldWritable   = oldMaster{name: "writable", state: stateWritable, read: mysql.PeerState{Reachable: true}}
	oldAppsOnly   = oldMaster{name: "apps only", state: stateAppsOnly, read: mysql.PeerState{Reachable: true, ReadOnly: true}}
	oldLocked     = oldMaster{name: "locked", read: mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true}}
	oldSignHeld   = oldMaster{name: "unlock sign held", state: stateOpeningNow, sign: &mysql.PeerState{Reachable: true, ReadOnly: true, SuperReadOnly: true, SignHeld: true, SignHolder: 77}}
	oldUnreadable = oldMaster{name: "answers, unreadable", state: fmt.Sprintf(stateUnreadable, "login ditolak (test)"),
		read: mysql.PeerState{Err: "login ditolak (test)"}}
	oldSilent = oldMaster{name: "silent", read: mysql.PeerState{Err: "tidak menjawab (test)"}, probes: fmt.Errorf("tidak menjawab (test)")}
)

// stand makes the candidate's agent read o and returns the count of probes
// it sends. The stand-in is gone when the test ends or restore is called.
func (o oldMaster) stand(t *testing.T) (probes *atomic.Int32, restore func()) {
	t.Helper()
	probes = new(atomic.Int32)
	var undo []func()
	undo = append(undo, mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState { return o.read }))
	if o.sign != nil {
		sign := *o.sign
		undo = append(undo, mysql.SetReadPeerSign(func(context.Context, proto.PeerCred, time.Duration, string) mysql.PeerState { return sign }))
	}
	undo = append(undo, mysql.SetProbePeer(func(context.Context, string, int, time.Duration) error {
		probes.Add(1)
		return o.probes
	}))
	restore = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		undo = nil
	}
	t.Cleanup(restore)
	return probes, restore
}

func stateOf(o oldMaster, connected bool) string {
	if o.name == "silent" && connected {
		return stateConnected
	}
	return o.state
}

// TestResumeUnprovedMatrix: a writable server whose record does not prove
// (unmarked over an hour old, or no record of that old master), against
// the old master's state, the channel and the mode. Rule 1a goes on when
// the old master reads both flags ON (i), or the whole emergency check
// passes (ii: three probes unanswered and the receiver not connected; with
// no channel, when a record of that old master is on file); everything
// else is P158 word for word with the cause and the state, and the record
// is kept byte for byte.
func TestResumeUnprovedMatrix(t *testing.T) {
	t.Run("refusals with a channel", func(t *testing.T) {
		for _, withRecord := range []bool{true, false} {
			r := newUnprovedRig(t, proto.PromotePlanned, withRecord)
			cause, before := causeNoRecord, pinFile(t, r.dir, mysql.PromotingFile)
			if withRecord {
				cause = r.causeOld()
			}
			for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
				for _, o := range []oldMaster{oldWritable, oldAppsOnly, oldSignHeld, oldUnreadable, oldSilent} {
					_, restore := o.stand(t)
					d := r.run(r.params(mode))
					restore()
					r.wantRefusedKept(d, fmt.Sprintf(p158, r.source, cause, stateOf(o, true)), before)
					if sro, ro := readOnly(t, r.rdb); sro || ro {
						t.Errorf("%s: flags changed: super_read_only=%v read_only=%v", o.name, sro, ro)
					}
					if applierOn(t, r.rdb) != 1 {
						t.Errorf("%s (%s): replication was stopped by a refusal", o.name, mode)
					}
				}
			}
		}
	})
	t.Run("refusals without a channel", func(t *testing.T) {
		for _, withRecord := range []bool{true, false} {
			r := newUnprovedRig(t, proto.PromoteEmergency, withRecord)
			r.removeChannel()
			cause, before := causeNoRecord, pinFile(t, r.dir, mysql.PromotingFile)
			kinds := []oldMaster{oldWritable, oldAppsOnly, oldSignHeld, oldUnreadable}
			if withRecord {
				cause = r.causeOld()
			} else {
				// Silent, no channel and no record: nothing proves it.
				kinds = append(kinds, oldSilent)
			}
			for _, o := range kinds {
				_, restore := o.stand(t)
				d := r.run(r.params(proto.PromoteEmergency))
				restore()
				want := o.state
				if o.name == "silent" {
					want = stateNoChannel
				}
				r.wantRefusedKept(d, fmt.Sprintf(p158, r.source, cause, want), before)
			}
		}
	})
	// Proceeds. Each finishes the promote: promoted, both records gone,
	// and the record marked before replication was stopped.
	finish := func(t *testing.T, mode string, withRecord bool, o oldMaster, stopReceiver bool, wantProbes int32) {
		t.Helper()
		r := newUnprovedRig(t, mode, withRecord)
		if stopReceiver {
			execAll(t, r.rdb, "STOP REPLICA")
		}
		probes, _ := o.stand(t)
		markedWhileRunning := false
		t.Cleanup(mysql.SetWritePromotingFile(func(path string, v any) error {
			if isMarkWrite(t, v) && !markedWhileRunning {
				markedWhileRunning = stopReceiver || applierOn(t, r.rdb) == 1
			}
			return mysql.WriteJSON(path, v)
		}))
		res := r.wantFinished(r.run(r.params(mode)), mode)
		if !res.Resumed {
			t.Errorf("result %+v; want resumed", res)
		}
		if !markedWhileRunning {
			t.Error("the mark was not written before the closing steps")
		}
		if got := probes.Load(); got != wantProbes {
			t.Errorf("%d probes of the old master, want %d", got, wantProbes)
		}
	}
	t.Run("(i) locked, record, planned", func(t *testing.T) { finish(t, proto.PromotePlanned, true, oldLocked, false, 0) })
	t.Run("(i) locked, no record, planned", func(t *testing.T) { finish(t, proto.PromotePlanned, false, oldLocked, false, 0) })
	t.Run("(ii) silent, receiver stopped, no record, emergency", func(t *testing.T) {
		finish(t, proto.PromoteEmergency, false, oldSilent, true, 3)
	})
	t.Run("(ii) silent, receiver stopped, record, planned", func(t *testing.T) {
		finish(t, proto.PromotePlanned, true, oldSilent, true, 3)
	})
}

// TestResumeUnprovedUsesSameEmergencyCheck: the emergency check of the
// verified path (verifyOldSource) and rule 1a (ii) are one: both call
// probeOldSource and receiverConnected (no second copy of the loop), send
// the same three probes and log the same lines.
func TestResumeUnprovedUsesSameEmergencyCheck(t *testing.T) {
	src, err := os.ReadFile("promote.go")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "promote.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]map[string]bool{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		set := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				switch f := c.Fun.(type) {
				case *ast.Ident:
					set[f.Name] = true
				case *ast.SelectorExpr:
					set[f.Sel.Name] = true
				}
			}
			if id, ok := n.(*ast.Ident); ok && id.Name == "emergencyProbes" {
				set["uses emergencyProbes"] = true
			}
			return true
		})
		calls[fn.Name.Name] = set
	}
	for _, fn := range []string{"verifyOldSource", "oldMasterProof"} {
		for _, callee := range []string{"probeOldSource", "receiverConnected"} {
			if !calls[fn][callee] {
				t.Errorf("%s does not call %s", fn, callee)
			}
		}
		if calls[fn]["probePeer"] || calls[fn]["uses emergencyProbes"] {
			t.Errorf("%s has a copy of the probe loop", fn)
		}
	}
	if !calls["resumeUnproved"]["oldMasterProof"] || !calls["openNoChannel"]["oldMasterProof"] {
		t.Error("rule 1a and the no-channel opening do not both go through oldMasterProof")
	}

	// The same probes, from the verified path and from rule 1a.
	count := func(p *atomic.Int32) func(context.Context, string, int, time.Duration) error {
		return func(ctx context.Context, h string, port int, d time.Duration) error {
			p.Add(1)
			return mysql.ProbePeer(ctx, h, port, d)
		}
	}
	probeLines := func(r *promoteRig) (n int) {
		for _, l := range r.ev.logs {
			if strings.Contains(l, "tidak menjawab (percobaan ") && strings.Contains(l, " dari 3)") {
				n++
			}
		}
		return n
	}
	var verified, unproved atomic.Int32
	var verifiedLines, unprovedLines int
	{
		r := newPromoteRig(t)
		t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
		restore := mysql.SetProbePeer(count(&verified))
		r.masterDown()
		d := r.run(r.params(proto.PromoteEmergency))
		restore()
		promoteResult(t, d)
		verifiedLines = probeLines(r)
	}
	{
		r := newUnprovedRig(t, proto.PromoteEmergency, false)
		restore := mysql.SetProbePeer(count(&unproved))
		r.masterDown()
		d := r.run(r.params(proto.PromoteEmergency))
		restore()
		r.wantFinished(d, proto.PromoteEmergency)
		unprovedLines = probeLines(r.promoteRig)
	}
	// The verified path probes once more after its relay log step ("the
	// old master came back"), which is no part of the emergency check.
	if verified.Load() != 4 || unproved.Load() != 3 || verifiedLines != 3 || unprovedLines != 3 {
		t.Errorf("probes: verified path %d (%d of the emergency check logged), rule 1a %d (%d logged); want 4 (3 and the recheck) and 3 (3)",
			verified.Load(), verifiedLines, unproved.Load(), unprovedLines)
	}
}

// openStatements records the write-opening statements of a promote, with
// whether each was sent on the session that holds the candidate's intent
// sign and whether the record carried the mark at the time.
type openStatement struct {
	q             string
	underSign     bool
	markedAlready bool
}

func recordOpenStatements(t *testing.T, r *unprovedRig) *[]openStatement {
	t.Helper()
	var got []openStatement
	t.Cleanup(mysql.SetOpenExec(func(ctx context.Context, c *sql.Conn, q string) error {
		var id, holder uint64
		_ = c.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id)
		var h sql.NullInt64
		_ = c.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?)", mysql.SignPromoteOpen).Scan(&h)
		holder = uint64(h.Int64)
		got = append(got, openStatement{q: q, underSign: id != 0 && id == holder, markedAlready: recordOpened(t, r.dir)})
		_, err := c.ExecContext(ctx, q)
		return err
	}))
	return &got
}

// makeMix leaves the rig's candidate with read_only OFF and super_read_only
// ON, as a MySQL restart between the two write-opening statements does
// (readonly_rule_test.go): only the first statement stored, then a restart.
// Replication is stopped.
func makeMix(t *testing.T, r *unprovedRig) {
	t.Helper()
	writeOF(t, r.replica)
	execAll(t, r.rdb, "STOP REPLICA", "RESET PERSIST IF EXISTS super_read_only", "RESET PERSIST IF EXISTS read_only", "SET PERSIST read_only = OFF")
	r.rdb.Close()
	if s := restarted(t, r.replica); s.running() != (runFlags{SRO: true}) {
		t.Fatalf("after the restart: %s, want running OFF/ON", s)
	}
	r.rdb = rootDB(t, r.replica)
}

// TestResumeUnprovedNeverOpensReadOnly: rule 1a sends no read_only
// statement: on a server with both flags OFF it sends none, and with
// super_read_only still ON only the second.
func TestResumeUnprovedNeverOpensReadOnly(t *testing.T) {
	for _, mix := range []bool{false, true} {
		r := newUnprovedRig(t, proto.PromotePlanned, true)
		if mix {
			makeMix(t, r)
		}
		got := recordOpenStatements(t, r)
		oldLocked.stand(t)
		r.wantFinished(r.run(r.params(proto.PromotePlanned)), proto.PromotePlanned)
		for _, st := range *got {
			if st.q != superOffStmt {
				t.Errorf("mix %v: statement %q sent", mix, st.q)
			}
		}
		if want := map[bool]int{false: 0, true: 1}[mix]; len(*got) != want {
			t.Errorf("mix %v: %d opening statements %v, want %d", mix, len(*got), *got, want)
		}
	}
}

// TestResumeUnprovedSendsSecondStatementUnderSign: on read_only OFF with
// super_read_only ON, the second write-opening statement is sent as the
// continuation of today, on the session that holds the candidate's intent
// sign, with the mark already on the record.
func TestResumeUnprovedSendsSecondStatementUnderSign(t *testing.T) {
	r := newUnprovedRig(t, proto.PromotePlanned, false)
	makeMix(t, r)
	got := recordOpenStatements(t, r)
	oldLocked.stand(t)
	r.wantFinished(r.run(r.params(proto.PromotePlanned)), proto.PromotePlanned)
	if len(*got) != 1 || (*got)[0].q != superOffStmt {
		t.Fatalf("opening statements %+v; want the second one only", *got)
	}
	if st := (*got)[0]; !st.underSign || !st.markedAlready {
		t.Errorf("second statement: under the sign %v, record marked before it %v; want both", st.underSign, st.markedAlready)
	}
}

// TestResumeUnprovedRelayFailureSkipsRestore: the relay log that is left
// cannot be applied (the applier hits this server's own rows). Nothing is
// restored: replication is not started again, the set not applied is
// logged on the job and reported in the result, and the promote ends:
// promoted, this server's own rows kept.
func TestResumeUnprovedRelayFailureSkipsRestore(t *testing.T) {
	r := newUnprovedRig(t, proto.PromotePlanned, true)
	t.Cleanup(mysql.SetRelayWait(5, time.Second))
	t.Cleanup(mysql.SetRelayLogEvery(200 * time.Millisecond))
	enableGeneralLog(t, r.rdb)
	r.receivedNotApplied(2)
	execAll(t, r.rdb, "INSERT INTO toko.t VALUES (1), (2)")
	if _, err := mysql.LockWrites(context.Background(), r.mdb); err != nil {
		t.Fatal(err)
	}
	before := pinFile(t, r.dir, mysql.PromotingFile)
	res := promoteResult(t, r.run(r.params(proto.PromotePlanned)))
	if res.Applied != 0 || res.Unapplied == "" || !res.Resumed {
		t.Errorf("result %+v; want nothing applied, the set not applied reported, resumed", res)
	}
	if !r.ev.logged("transaksi yang belum diterapkan diabaikan") || !r.ev.logged(res.Unapplied) {
		t.Errorf("the set not applied is not logged on the job: %q", r.ev.logs)
	}
	if r.ev.logged("replikasi dijalankan kembali") || r.ev.logged("promote dibatalkan") {
		t.Errorf("the job restored: %q", r.ev.logs)
	}
	for _, st := range loggedStatements(t, r.rdb) {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(st.Text)), "START REPLICA") && !strings.Contains(strings.ToUpper(st.Text), "SQL_THREAD") {
			t.Errorf("statement %q was sent", st.Text)
		}
	}
	if got := pinFile(t, r.dir, mysql.RoleFile); got != "master" {
		t.Errorf("role pin %q, want master", got)
	}
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" || before == "" {
		t.Errorf("record %q (before %q); want it gone after the promote", got, before)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id IN (1, 2)"); n != 2 {
		t.Errorf("own rows left: %d, want 2", n)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 0 {
		t.Errorf("%d replication channels left", n)
	}
}

// TestResumeUnprovedNoChannelWithMarkerSkipsRelay: a writable server with
// no channel and a record of the old master (any age) has no relay log:
// nothing is applied, and the proof is rule 1a's (ii) with the three
// probes.
func TestResumeUnprovedNoChannelWithMarkerSkipsRelay(t *testing.T) {
	r := newUnprovedRig(t, proto.PromoteEmergency, true)
	r.removeChannel()
	probes, _ := oldSilent.stand(t)
	res := r.wantFinished(r.run(r.params(proto.PromoteEmergency)), proto.PromoteEmergency)
	if res.Applied != 0 || res.Unapplied != "" {
		t.Errorf("result %+v; want nothing applied", res)
	}
	if r.ev.logged("menerapkan") || r.ev.logged("relay log diterapkan") {
		t.Errorf("a relay log step ran: %q", r.ev.logs)
	}
	if probes.Load() != 3 {
		t.Errorf("%d probes, want 3", probes.Load())
	}
}

// TestP178Gone: neither P178 nor the refusal that named mysql.setReadOnly
// on is left in checkResume: P158 replaced both.
func TestP178Gone(t *testing.T) {
	src, err := os.ReadFile("promote.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"textPromotingExpired", "sudah kedaluwarsa", "tanpa catatan promote dari", "(mysql.setReadOnly on) lalu ulangi promote"} {
		if strings.Contains(string(src), bad) {
			t.Errorf("promote.go still holds %q", bad)
		}
	}
}
