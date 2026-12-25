package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p182 is the refusal of a command that would discard or overwrite this
// server's data while it holds an unfinished promote's record and no hold
// record: the old master, the record's time, the command.
const p182 = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah " +
	"menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada " +
	"di halaman pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau digantikan, di halaman replika ini. " +
	"Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu belum berakhir di panel: " +
	"sesudahnya promote itu tidak bisa dituntaskan"

// p265 is P182 for a server pinned unassigned: no replica page exists
// there, so the job page is the only exit it names.
const p265 = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah " +
	"menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada " +
	"di halaman pekerjaan promote itu di panel. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini " +
	"selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan"

// p182For is the refusal text of a role: P265 for unassigned, else P182.
func p182For(role string) string {
	if role == "unassigned" {
		return p265
	}
	return p182
}

// TestPromotingRefusalTextsBothPins: P182 for the replica pin and P265 for
// the unassigned pin, word for word; the replica pin's text is as D13a
// left it and the unassigned one has no clause about a replica page.
func TestPromotingRefusalTextsBothPins(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for role, want := range map[string]string{
		"replica": "server ini menyimpan catatan promote yang belum selesai (master lama 10.0.0.1:3306, sejak 2026-12-01T10:00:00Z): server ini mungkin sudah " +
			"menerima tulis sebagai master baru, jadi perintah mysql.dropDatabases ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada " +
			"di halaman pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau digantikan, di halaman replika ini. " +
			"Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu belum berakhir di panel: " +
			"sesudahnya promote itu tidak bisa dituntaskan",
		"unassigned": "server ini menyimpan catatan promote yang belum selesai (master lama 10.0.0.1:3306, sejak 2026-12-01T10:00:00Z): server ini mungkin sudah " +
			"menerima tulis sebagai master baru, jadi perintah mysql.dropDatabases ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada " +
			"di halaman pekerjaan promote itu di panel. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini " +
			"selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan",
	} {
		p := mustPins(t, pinDir(t, role, promotingSource))
		if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		err := p.Allow("mysql.dropDatabases", promotingGuarded()["mysql.dropDatabases"])
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %q", role, err, want)
		}
		if strings.Contains(want, "halaman replika") != (role == "replica") {
			t.Errorf("%s: the replica page clause is wrong in %q", role, want)
		}
	}
}

// p184 is that refusal when the promote record cannot be read: the cause,
// what is refused ("perintah <name>", or "promote"), the file.
const p184Format = "catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis sebagai master " +
	"baru dari promote yang belum selesai, jadi %s ditolak supaya tulisan itu tidak hilang. Selama berkas %s tidak terbaca, " +
	"promote itu tidak bisa dituntaskan dan pemuatan tidak dijalankan. Periksa berkas itu di server ini (pemilik, izin, " +
	"isinya); jangan menghapusnya. Bila tidak bisa dipulihkan, hubungi pengembang dbpanel"

func p184(err error, what, dir string) string {
	return fmt.Sprintf(p184Format, err, what, filepath.Join(dir, mysql.PromotingFile))
}

const promotingSource = "10.0.0.1:3306"

// promotingGuarded is every command refused while the marker stands, with
// parameters that pass every other rule on a replica of promotingSource.
func promotingGuarded() map[string]any {
	return map[string]any{
		"mysql.dropDatabases":        proto.DropDatabasesParams{Databases: []string{"app"}},
		"mysql.dumpFrom":             proto.SnapshotParams{Host: "10.0.0.1", Port: 3306},
		"mysql.cloneFrom":            proto.SnapshotParams{Host: "10.0.0.1", Port: 3306},
		"mysql.configureReplication": proto.ReplicationSourceParams{Host: "10.0.0.1", Port: 3306},
		"mysql.resetReplica":         nil,
		"mysql.startReplica":         nil,
		"mysql.startUntil":           proto.StartUntilParams{GTIDSet: "u:1", TimeoutSec: 10},
		"mysql.setReplicationFilter": proto.ReplicationFilterParams{Databases: []string{"app"}},
	}
}

// TestPromotingMarkerRefusesWipes (A3): a replica (or an unassigned
// server) holding a promoting marker refuses every command that drops,
// overwrites or re-points its data (P107; an unreadable marker P108);
// without a marker each passes the pins as before; a quarantined server
// is left to root's approval (strict mode), the one deliberate discard.
func TestPromotingMarkerRefusesWipes(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, role := range []string{"replica", "unassigned"} {
		dir := pinDir(t, role, promotingSource)
		p := mustPins(t, dir)
		for cmd, params := range promotingGuarded() {
			if err := p.Allow(cmd, params); err != nil {
				t.Errorf("%s without a marker: %s refused: %v", role, cmd, err)
			}
		}
		if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		for cmd, params := range promotingGuarded() {
			err := p.Allow(cmd, params)
			if _, ok := err.(*commands.ParamError); !ok {
				t.Errorf("%s with a marker: %s = %v; want a refusal", role, cmd, err)
				continue
			}
			if want := fmt.Sprintf(p182For(role), promotingSource, "2026-12-01T10:00:00Z", cmd); err.Error() != want {
				t.Errorf("%s: %s\n got %q\nwant %q", role, cmd, err, want)
			}
		}
		// Unreadable: refused, never read as none.
		if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, rerr := p.ReadPromoting()
		if rerr == nil {
			t.Fatal("broken marker read without an error")
		}
		for cmd, params := range promotingGuarded() {
			err := p.Allow(cmd, params)
			if want := p184(rerr, "perintah "+cmd, dir); err == nil || err.Error() != want {
				t.Errorf("%s unreadable marker: %s\n got %v\nwant %q", role, cmd, err, want)
			}
		}
		// Commands outside the set are not concerned.
		if err := p.Allow("mysql.stopReplica", nil); err != nil {
			t.Errorf("%s: mysql.stopReplica refused under the marker: %v", role, err)
		}
		if err := p.Allow("mysql.promote", proto.PromoteParams{OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306}, Mode: proto.PromoteEmergency}); role == "replica" && err != nil {
			t.Errorf("replica: mysql.promote (its own retry) refused under the marker: %v", err)
		}
	}
	// A quarantined server: the approved rebuild passes the pins.
	dir := pinDir(t, "quarantined", promotingSource)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"mysql.dropDatabases", "mysql.dumpFrom", "mysql.cloneFrom", "mysql.configureReplication"} {
		if err := p.Allow(cmd, promotingGuarded()[cmd]); err != nil {
			t.Errorf("quarantined with a marker: %s refused by the pins: %v", cmd, err)
		}
	}
}

// TestSettleRebuiltClearsPromotingMarker (A3): the end of an approved
// rebuild of a quarantined server (its data replaced from its source)
// removes the promoting marker, so the rebuilt replica is not refused.
func TestSettleRebuiltClearsPromotingMarker(t *testing.T) {
	dir := pinDir(t, "quarantined", promotingSource)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	settled, err := p.SettleRebuilt("10.0.0.1", 3306)
	if err != nil || !settled {
		t.Fatalf("SettleRebuilt = %v, %v", settled, err)
	}
	if _, ok, err := p.ReadPromoting(); ok || err != nil {
		t.Errorf("marker after the settled rebuild: %v, %v; want none", ok, err)
	}
	if err := p.Allow("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"app"}}); err != nil {
		t.Errorf("rebuilt replica: dropDatabases refused: %v", err)
	}
}

// TestPromotingMarkerKeepsCandidateData (A3, R111): an emergency
// promote's candidate past its write-opening, still pinned replica of
// the old master with the promoting marker on file, holds writes of its
// own; a resync aimed at it (mysql.dropDatabases, mysql.cloneFrom from
// the old master) is refused and its data stays.
func TestPromotingMarkerKeepsCandidateData(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	// Writes opened by the promote, and taken as the new master.
	execAll(t, db, "SET PERSIST super_read_only = OFF", "SET PERSIST read_only = OFF",
		"CREATE DATABASE app", "CREATE TABLE app.t (id INT PRIMARY KEY)", "INSERT INTO app.t VALUES (1), (2), (3)")
	dir := pinDir(t, "replica", promotingSource)
	r := newPinRig(t, inst.Host(), dir)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource,
		At: time.Now().UTC().Truncate(time.Second)}); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, "dropDatabases on the candidate", r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"app"}}),
		"catatan promote yang belum selesai", "mysql.dropDatabases ditolak")
	wantRefused(t, "cloneFrom on the candidate", r.dispatch("mysql.cloneFrom",
		proto.SnapshotParams{Host: "10.0.0.1", Port: 3306, User: "u", Password: "p"}),
		"catatan promote yang belum selesai", "mysql.cloneFrom ditolak")
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM app.t").Scan(&n); err != nil || n != 3 {
		t.Errorf("candidate's rows after the refused resync = %d, %v; want 3", n, err)
	}
}

// noMySQLHost is a host whose MySQL must not be reached: Open counts the
// attempt and fails. Any other method panics (nil embedded Host).
type noMySQLHost struct {
	mysql.Host
	opened *atomic.Int32
}

func (h noMySQLHost) Open(context.Context) (*sql.DB, error) {
	h.opened.Add(1)
	return nil, errors.New("no MySQL in this test")
}

// TestPromotingGuardRefusesSetReplicationFilter (N-1): STOP REPLICA,
// the filter and START REPLICA on a server holding a promoting marker
// would apply the old master's writes on top of its own. A replica or
// an unassigned server refuses it (P107; an unreadable marker P108)
// before any MySQL statement; a quarantined server is left to strict
// mode (root's approval).
func TestPromotingGuardRefusesSetReplicationFilter(t *testing.T) {
	const cmd = "mysql.setReplicationFilter"
	params := proto.ReplicationFilterParams{Databases: []string{"app"}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, role := range []string{"replica", "unassigned"} {
		dir := pinDir(t, role, promotingSource)
		if err := mustPins(t, dir).Allow(cmd, params); err != nil {
			t.Errorf("%s without a marker: %s refused by the pins: %v", role, cmd, err)
		}
		var opened atomic.Int32
		r := newPinRig(t, noMySQLHost{opened: &opened}, dir)
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		wantRefusalText(t, role+" with a marker", r.dispatch(cmd, params),
			fmt.Sprintf(p182For(role), promotingSource, "2026-12-01T10:00:00Z", cmd))
		if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, rerr := r.d.Pins().ReadPromoting()
		if rerr == nil {
			t.Fatal("broken marker read without an error")
		}
		wantRefusalText(t, role+" with an unreadable marker", r.dispatch(cmd, params), p184(rerr, "perintah "+cmd, dir))
		if n := opened.Load(); n != 0 {
			t.Errorf("%s: MySQL opened %d times; want no statement sent", role, n)
		}
	}

	// A quarantined server: the pins let it through, strict mode asks for
	// root's approval, and nothing reaches MySQL.
	dir := pinDir(t, "quarantined", promotingSource)
	if err := mustPins(t, dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
		t.Fatal(err)
	}
	if err := mustPins(t, dir).Allow(cmd, params); err != nil {
		t.Errorf("quarantined with a marker: %s refused by the pins: %v", cmd, err)
	}
	var opened atomic.Int32
	r := newPinRig(t, noMySQLHost{opened: &opened}, dir)
	resp := r.dispatch(cmd, params)
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeNeedsLocalApproval ||
		!strings.Contains(resp.Error.Message, "sudo dbpanel agent approve") {
		t.Errorf("quarantined with a marker: %s = %+v; want strict mode's needs_local_approval", cmd, resp)
	}
	if n := opened.Load(); n != 0 {
		t.Errorf("quarantined: MySQL opened %d times; want none", n)
	}
}

// replicationStarters is every registered command whose handler can run
// START REPLICA in any form, from Step 1 of N-1: each is refused under a
// promoting marker (promotingGuarded) or exempt for the reason given.
var replicationStarters = []string{
	"mysql.promote",
	"mysql.repoint",
	"mysql.setReplicationAccount",
	"mysql.setReplicationFilter",
	"mysql.startReplica",
	"mysql.startUntil",
}

// replicationStarterExempt are the starters left out of
// promotingGuarded, and why.
var replicationStarterExempt = map[string]string{
	// The promotion's own retry: it continues (or undoes, after proving
	// nothing own) the promotion the marker belongs to.
	"mysql.promote": "the promotion's own continuation",
	// Refused while the pinned source answers writable; on its own
	// transaction it only moves the source pin.
	"mysql.repoint": "refused while the pinned source is writable",
}

// TestEveryReplicationStarterIsGuardedOrExempt (N-1): the package's
// source is scanned for the registered commands whose handler reaches a
// START REPLICA statement (directly or through a function of this
// package). That set is replicationStarters, and each is guarded under
// a promoting marker or exempt with a reason: a new command that starts
// replication fails here until it is classified.
func TestEveryReplicationStarterIsGuardedOrExempt(t *testing.T) {
	found := startersInSource(t)
	want := slices.Clone(replicationStarters)
	sort.Strings(want)
	if !slices.Equal(found, want) {
		t.Errorf("registered commands reaching START REPLICA = %v; want %v (classify the new one)", found, want)
	}
	for _, cmd := range found {
		guarded := mysql.PromotingGuarded(cmd)
		_, exempt := replicationStarterExempt[cmd]
		switch {
		case guarded && exempt:
			t.Errorf("%s is both guarded and exempt", cmd)
		case !guarded && !exempt:
			t.Errorf("%s starts replication but is neither in promotingGuarded nor exempt", cmd)
		}
	}
}

// startersInSource returns, sorted, the commands registered in this
// package (reg.Register("mysql.x", handler)) whose handler reaches a
// string literal holding START REPLICA. Functions are matched by name
// (methods by their own name), which can only add commands.
func startersInSource(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	type fn struct {
		starts bool
		calls  []string
	}
	funcs := map[string][]*fn{}
	scan := func(n ast.Node) *fn {
		f := &fn{}
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if s, err := strconv.Unquote(n.Value); err == nil && strings.Contains(s, "START REPLICA") {
						f.starts = true
					}
				}
			case *ast.CallExpr:
				switch c := n.Fun.(type) {
				case *ast.Ident:
					f.calls = append(f.calls, c.Name)
				case *ast.SelectorExpr:
					f.calls = append(f.calls, c.Sel.Name)
				}
			case *ast.Ident:
				// A function passed as a value (a callback).
				f.calls = append(f.calls, n.Name)
			}
			return true
		})
		return f
	}
	handlers := map[string]*fn{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], scan(fd.Body))
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Register" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			cmd, err := strconv.Unquote(lit.Value)
			if err != nil || !strings.HasPrefix(cmd, "mysql.") {
				return true
			}
			handlers[cmd] = scan(call.Args[1])
			return true
		})
	}
	if len(handlers) == 0 {
		t.Fatal("no registered command found in the package source")
	}
	// Breadth-first over the names each function calls or passes on.
	reaches := func(h *fn) bool {
		seen := map[string]bool{}
		queue := []*fn{h}
		for len(queue) > 0 {
			f := queue[0]
			queue = queue[1:]
			if f.starts {
				return true
			}
			for _, c := range f.calls {
				if !seen[c] {
					seen[c] = true
					queue = append(queue, funcs[c]...)
				}
			}
		}
		return false
	}
	var out []string
	for cmd, h := range handlers {
		if reaches(h) {
			out = append(out, cmd)
		}
	}
	sort.Strings(out)
	return out
}

// TestMarkerHolderFilterStartsNoReplication (N-1): an emergency
// promote's candidate opened writes and stopped before RESET REPLICA ALL
// (its channel stays, its promoting marker too); the old master comes
// back and takes a new transaction. mysql.setReplicationFilter on the
// candidate is refused (P107): its gtid_executed stays as it was and its
// receiver does not run, so the old master's write is not applied on
// top of the candidate's own.
func TestMarkerHolderFilterStartsNoReplication(t *testing.T) {
	r := newPromoteRig(t)
	t.Cleanup(mysql.SetProbeSpacing(50 * time.Millisecond))
	r.masterDown()
	stop := crashAt(t, "after-open")
	if d := r.run(r.params(proto.PromoteEmergency)); d.OK || !strings.Contains(d.Error, "crash at after-open") {
		t.Fatalf("crashed promote = ok %v, %q", d.OK, d.Error)
	}
	stop()
	if sro, ro := readOnly(t, r.rdb); sro || ro {
		t.Fatalf("candidate after opening writes: super_read_only=%v read_only=%v", sro, ro)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_configuration"); n != 1 {
		t.Fatalf("%d replication channels on the candidate; want its channel (no RESET REPLICA ALL yet)", n)
	}
	m, ok, err := r.d.Pins().ReadPromoting()
	if err != nil || !ok {
		t.Fatalf("promoting marker = %v, %v; want one", ok, err)
	}
	// The candidate's own write as the new master.
	execAll(t, r.rdb, "INSERT INTO toko.t VALUES (100)")

	// The old master comes back and takes a write.
	r.master.Restart(t)
	execAll(t, r.mdb, "INSERT INTO toko.t VALUES (1)")
	before := gtidExecuted(t, r.rdb)

	wantRefusalText(t, "setReplicationFilter on the candidate",
		r.dispatch("mysql.setReplicationFilter", proto.ReplicationFilterParams{Databases: []string{"toko"}}),
		fmt.Sprintf(p182, r.source, m.At.UTC().Format(time.RFC3339), "mysql.setReplicationFilter"))

	// Long enough for a started receiver to fetch and apply the write.
	time.Sleep(3 * time.Second)
	if after := gtidExecuted(t, r.rdb); after != before {
		t.Errorf("candidate gtid_executed %q -> %q; want unchanged", before, after)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM performance_schema.replication_connection_status WHERE SERVICE_STATE <> 'OFF'"); n != 0 {
		t.Errorf("candidate's receiver is running (%d)", n)
	}
	if n := count(t, r.rdb, "SELECT COUNT(*) FROM toko.t WHERE id = 1"); n != 0 {
		t.Errorf("the old master's write reached the candidate")
	}
}

// TestRestartRefusedWhilePromoteRecord (D0c rule 1): mysql.restart on a
// replica or unassigned server holding a promoting marker is refused
// (P107 naming mysql.restart; an unreadable marker P108) before the
// MySQL service is reached: a MySQL that starts again runs the channel
// still configured and applies the old master's writes over the
// candidate's own. A quarantined server is left to strict mode; without
// a marker every pin behaves as before.
func TestRestartRefusedWhilePromoteRecord(t *testing.T) {
	const cmd = "mysql.restart"
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, role := range []string{"replica", "unassigned"} {
		dir := pinDir(t, role, promotingSource)
		r := newPinRig(t, nil, dir)
		wantPastPins(t, role+" without a marker", r.dispatch(cmd, nil))
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		// The refusal is answered before the driver asks for its host: a
		// driver without one would answer ErrNoHost past the pins.
		wantRefusalText(t, role+" with a marker", r.dispatch(cmd, nil),
			fmt.Sprintf(p182For(role), promotingSource, "2026-12-01T10:00:00Z", cmd))
		if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, rerr := r.d.Pins().ReadPromoting()
		if rerr == nil {
			t.Fatal("broken marker read without an error")
		}
		wantRefusalText(t, role+" with an unreadable marker", r.dispatch(cmd, nil), p184(rerr, "perintah "+cmd, dir))
	}

	// A quarantined server reaches strict mode's gate, marker or not.
	for _, marker := range []bool{false, true} {
		dir := pinDir(t, "quarantined", promotingSource)
		if marker {
			if err := mustPins(t, dir).WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
				t.Fatal(err)
			}
		}
		wantLocalRefusal(t, fmt.Sprintf("quarantined (marker %v)", marker), newPinRig(t, nil, dir).dispatch(cmd, nil),
			cmd+" butuh persetujuan root di server ini", "sudo dbpanel agent approve ")
	}

	// A pinned master without a marker: today's grant rule.
	r := newPinRig(t, nil, pinDir(t, "master", ""))
	wantRefused(t, "master without a grant", r.dispatch(cmd, nil), "tidak ada pengaturan yang menunggu restart")
	r.d.Pins().GrantRestart(true)
	wantPastPins(t, "master with a grant", r.dispatch(cmd, nil))
	wantRefused(t, "master, grant used", r.dispatch(cmd, nil), "tidak ada pengaturan yang menunggu restart")
}

// TestRestartOnMasterNotRefusedByPromoteRecord (D0c rule 1, R124/B1): a
// pinned master that still carries a promoting marker (set-role master
// on a holder, or ClearPromoting failing after finishPromote pinned it)
// is not refused by it: neither exit of P107 exists there. The restart
// grant decides, and is used once; without one the answer is today's.
func TestRestartOnMasterNotRefusedByPromoteRecord(t *testing.T) {
	const cmd = "mysql.restart"
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, readable := range []bool{true, false} {
		dir := pinDir(t, "master", "")
		r := newPinRig(t, nil, dir)
		if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		if !readable {
			if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		what := fmt.Sprintf("master (marker readable %v)", readable)
		wantRefusalText(t, what+" without a grant", r.dispatch(cmd, nil), "server ini dipin sebagai master; perintah "+
			"mysql.restart ditolak karena tidak ada pengaturan yang menunggu restart. Bila MySQL memang perlu dimulai "+
			"ulang, lakukan langsung di server ini.")
		r.d.Pins().GrantRestart(true)
		wantPastPins(t, what+" with a grant", r.dispatch(cmd, nil))
		wantRefused(t, what+", grant used", r.dispatch(cmd, nil), "tidak ada pengaturan yang menunggu restart")
	}
}

// TestReleaseRoleRefusedWhilePromoteRecord (R115/B1): mysql.releaseRole on
// a replica pin holding a promote record is refused before anything is
// changed, in two states without a channel: writable (after RESET REPLICA
// ALL in finishPromote, before PromoteToMaster) and held (both flags ON,
// a hold record). A readable record answers P107 with the command's name
// when writable, P183 (the hold's old master and time, D4) when held; an
// unreadable one P108. The pin stays replica, both records stay byte
// for byte, and mysql.dropDatabases is still refused afterwards.
func TestReleaseRoleRefusedWhilePromoteRecord(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	for _, state := range []string{"writable", "held"} {
		for _, readable := range []bool{true, false} {
			dir := pinDir(t, "replica", promotingSource)
			p := mustPins(t, dir)
			heldAt := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
			if state == "held" {
				execAll(t, db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
				if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: heldAt, Cause: mysql.HoldCauseFound}); err != nil {
					t.Fatal(err)
				}
			} else {
				execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
			}
			at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			if readable {
				if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, _, rerr := p.ReadPromoting()
			want := func(cmd string) string {
				if readable && state == "held" {
					return fmt.Sprintf(p183, promotingSource, heldAt.Format(time.RFC3339), cmd)
				}
				if readable {
					return fmt.Sprintf(p182, promotingSource, "2026-12-01T10:00:00Z", cmd)
				}
				return p184(rerr, "perintah "+cmd, dir)
			}
			bp, bh := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile)
			r := newPinRig(t, inst.Host(), dir)
			what := fmt.Sprintf("%s, readable %v", state, readable)
			resp := r.dispatch("mysql.releaseRole", nil)
			if resp.OK || resp.Error == nil || resp.Error.Message != want("mysql.releaseRole") {
				t.Errorf("%s: mysql.releaseRole = %+v\nwant %q", what, resp, want("mysql.releaseRole"))
			}
			if got := pinFile(t, dir, mysql.RoleFile); got != "replica" {
				t.Errorf("%s: role pin %q; want replica", what, got)
			}
			if ap, ah := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile); ap != bp || ah != bh {
				t.Errorf("%s: promoting %q -> %q, hold %q -> %q; want both kept", what, bp, ap, bh, ah)
			}
			resp = r.dispatch("mysql.dropDatabases", proto.DropDatabasesParams{Databases: []string{"app"}})
			if resp.OK || resp.Error == nil || resp.Error.Message != want("mysql.dropDatabases") {
				t.Errorf("%s: mysql.dropDatabases afterwards = %+v; want refused", what, resp)
			}
		}
	}
}

// TestReleaseRoleOnHeldWithoutPromoteRecordKeepsHold (R115/B1):
// mysql.releaseRole on a held server without a promote record runs as
// today and keeps the hold record (R116).
func TestReleaseRoleOnHeldWithoutPromoteRecordKeepsHold(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	execAll(t, rootDB(t, inst), "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	dir := pinDir(t, "replica", promotingSource)
	if err := mustPins(t, dir).WriteHold(mysql.Hold{OldSource: promotingSource, At: time.Now(), Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	before := pinFile(t, dir, mysql.HoldFile)
	r := newPinRig(t, inst.Host(), dir)
	if resp := r.dispatch("mysql.releaseRole", nil); !resp.OK {
		t.Fatalf("mysql.releaseRole = %+v", resp)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "unassigned" {
		t.Errorf("role pin %q; want unassigned", got)
	}
	if got := pinFile(t, dir, mysql.HoldFile); got != before || got == "" {
		t.Errorf("hold %q, before %q; want kept", got, before)
	}
}

// TestPromotingRefusalTexts (D13a, P182 and P184): every command of
// promotingGuarded, and mysql.restart, on a replica or an unassigned
// server holding a readable promote record and no hold record, is
// refused with P182; with an unreadable record with P184; both word for
// word. Neither names set-role quarantined as an exit (P182 warns
// against it); with a hold record the refusal is P183, not P182; a
// quarantined server is left to strict mode.
func TestPromotingRefusalTexts(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	params := promotingGuarded()
	params["mysql.releaseRole"] = nil
	for cmd := range params {
		if !mysql.PromotingGuarded(cmd) {
			t.Fatalf("%s is not in promotingGuarded", cmd)
		}
	}
	if !mysql.PromotingGuarded("mysql.restart") {
		t.Fatal("mysql.restart is not in promotingGuarded")
	}
	noExit := func(what, text string) {
		t.Helper()
		for _, bad := range []string{"jalankan di server ini: sudo dbpanel agent set-role", "agent approve", "Ulangi dari tahap ini", "set-source"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s: %q names the exit %q", what, text, bad)
			}
		}
	}
	for _, role := range []string{"replica", "unassigned"} {
		dir := pinDir(t, role, promotingSource)
		p := mustPins(t, dir)
		if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
			t.Fatal(err)
		}
		for cmd, pr := range params {
			err := p.Allow(cmd, pr)
			if err == nil || err.Error() != fmt.Sprintf(p182For(role), promotingSource, "2026-12-01T10:00:00Z", cmd) {
				t.Errorf("%s: %s = %v\nwant P182", role, cmd, err)
				continue
			}
			noExit(role+" "+cmd, err.Error())
		}
		if err := p.AllowRestart(); err == nil || err.Error() != fmt.Sprintf(p182For(role), promotingSource, "2026-12-01T10:00:00Z", "mysql.restart") {
			t.Errorf("%s: mysql.restart = %v\nwant P182", role, err)
		}
		// A hold record on file: P183 (D4), not P182.
		heldAt := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
		if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: heldAt, Cause: mysql.HoldCauseFound}); err != nil {
			t.Fatal(err)
		}
		if err := p.Allow("mysql.dropDatabases", params["mysql.dropDatabases"]); err == nil ||
			err.Error() != fmt.Sprintf(p183, promotingSource, heldAt.Format(time.RFC3339), "mysql.dropDatabases") {
			t.Errorf("%s with a hold: %v; want P183", role, err)
		}
		if err := p.ClearHold(); err != nil {
			t.Fatal(err)
		}
		// Unreadable: P184, the file named.
		if err := os.WriteFile(filepath.Join(dir, mysql.PromotingFile), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, rerr := p.ReadPromoting()
		if rerr == nil {
			t.Fatal("broken record read without an error")
		}
		for cmd, pr := range params {
			err := p.Allow(cmd, pr)
			if err == nil || err.Error() != p184(rerr, "perintah "+cmd, dir) {
				t.Errorf("%s unreadable: %s = %v\nwant P184", role, cmd, err)
				continue
			}
			noExit(role+" unreadable "+cmd, err.Error())
		}
	}
	// Quarantined: not refused by the record.
	dir := pinDir(t, "quarantined", promotingSource)
	p := mustPins(t, dir)
	if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: at}); err != nil {
		t.Fatal(err)
	}
	if err := p.Allow("mysql.dropDatabases", params["mysql.dropDatabases"]); err != nil {
		t.Errorf("quarantined: %v", err)
	}
}

// TestQuarantineThenReplicaKeepsGuard (R115/B2): a candidate holding a
// promote record and a hold record, both flags ON, that is set to
// quarantined and back to replica (the cancelled instruction of P57)
// keeps both records byte for byte, and the guard goes on: a start with
// the master's account goes to the hold's proof, the loads and the filter
// and mysql.releaseRole are answered P183, and mysql.promote on its
// read-only server takes the verified path, never checkResume. Without a
// hold record the guard writes one at its next round (found) and removes
// the "opened" mark; the round after changes nothing.
func TestQuarantineThenReplicaKeepsGuard(t *testing.T) {
	t.Run("with a hold", func(t *testing.T) {
		dir := pinDir(t, "replica", promotingSource)
		p := mustPins(t, dir)
		if err := p.WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt}); err != nil {
			t.Fatal(err)
		}
		if err := p.WriteHold(mysql.Hold{OldSource: promotingSource, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
			t.Fatal(err)
		}
		bp, bh := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile)
		if err := p.SetRole("quarantined"); err != nil {
			t.Fatal(err)
		}
		if err := p.SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		if ap, ah := pinFile(t, dir, mysql.PromotingFile), pinFile(t, dir, mysql.HoldFile); ap != bp || ah != bh {
			t.Errorf("records changed: promoting %q -> %q, hold %q -> %q", bp, ap, bh, ah)
		}
		if err := p.Allow("mysql.startReplica", nil); err != nil {
			t.Errorf("mysql.startReplica with both records: %v; want it to reach the hold's proof", err)
		}
		params := promotingGuarded()
		params["mysql.releaseRole"] = nil
		for _, cmd := range []string{"mysql.dropDatabases", "mysql.cloneFrom", "mysql.setReplicationFilter", "mysql.releaseRole"} {
			err := p.Allow(cmd, params[cmd])
			if want := fmt.Sprintf(p183, promotingSource, holdMarkerAt.Format(time.RFC3339), cmd); err == nil || err.Error() != want {
				t.Errorf("%s = %v\nwant %q", cmd, err, want)
			}
		}
		if got := mysql.ResumeOpen(true, true); got != mysql.OpenVerify {
			t.Errorf("both flags ON: step %d, want the verified path", got)
		}
	})
	t.Run("without a hold", func(t *testing.T) {
		r := newHoldRig(t, "replica")
		r.start()
		m := mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: promotingSource, At: holdMarkerAt, Opened: true}
		if err := r.p.WritePromoting(m); err != nil {
			t.Fatal(err)
		}
		if err := r.p.SetRole("quarantined"); err != nil {
			t.Fatal(err)
		}
		if err := r.p.SetRole("replica"); err != nil {
			t.Fatal(err)
		}
		r.round()
		h, ok := r.hold()
		if !ok || h.Cause != mysql.HoldCauseFound {
			t.Fatalf("hold after the round = %+v, %v; want a found hold", h, ok)
		}
		got, _, err := r.p.ReadPromoting()
		if err != nil || got.Opened || got.OldSource != promotingSource || !got.At.Equal(holdMarkerAt) {
			t.Errorf("promote record after the hold = %+v, %v; want the same without the mark", got, err)
		}
		bp, bh := r.files()
		r.round()
		if ap, ah := r.files(); ap != bp || ah != bh {
			t.Errorf("the second round changed the records")
		}
	})
}
