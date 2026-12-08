package mysql_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p107 is the refusal of a command that would discard or overwrite this
// server's data while it holds an unfinished promote's marker: the old
// master, the marker's time, the command.
const p107 = "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah " +
	"menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " + promotingExits

// p108 is that refusal when the marker cannot be read: the cause, the
// command.
const p108 = "catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis sebagai master " +
	"baru dari promote yang belum selesai, jadi perintah %s ditolak supaya tulisan itu tidak hilang. " + promotingExits

const promotingExits = "Untuk menyelesaikan promote itu, ikuti petunjuk pada pekerjaan promote tersebut di halaman Pekerjaan " +
	"(\"Ulangi dari tahap ini\"). Bila tulisan di server ini memang hendak dibuang dan server ini dimuat ulang dari " +
	"sumbernya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan dari panel dan " +
	"setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel"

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
			if want := fmt.Sprintf(p107, promotingSource, "2026-12-01T10:00:00Z", cmd); err.Error() != want {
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
			if want := fmt.Sprintf(p108, rerr, cmd); err == nil || err.Error() != want {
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
