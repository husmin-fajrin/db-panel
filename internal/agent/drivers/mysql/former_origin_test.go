package mysql_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
)

const (
	foB    = "10.0.0.4:3306"
	foExit = "Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"

	foOldMaster = "server ini bekas master; sesudah itu server " + foB + " menjadi master. " +
		"Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain, jadi panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; " +
		"tidak ada yang diubah. Jangan membuang data salah satunya, dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa. " + foExit
	foUnclear = "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber " + foB + ") tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. " + foExit
)

// The panel's refusal says what the server was, and its kind is not
// "replica" (whose sentence the panel may build itself) for an old master.
func TestRefusalSaysWhatTheServerWas(t *testing.T) {
	refusal := func(name string, p *mysql.Pins, want, kind string) {
		t.Helper()
		ev := p.EvidenceFiles()
		ref := mysql.EvidenceRefusal(ev)
		if ref == nil {
			t.Fatalf("%s: no refusal", name)
		}
		if !strings.HasPrefix(ref.Error(), want) || strings.Contains(ref.Error(), "salinan master lain") != (kind == "replica") {
			t.Errorf("%s:\n%q\nwant\n%q", name, ref.Error(), want)
		}
		if text, k := mysql.OpenNeedsRoot(ev); k != kind || !strings.HasPrefix(text, want) || !strings.HasSuffix(text, foExit) {
			t.Errorf("%s: OpenNeedsRoot = %q, %q", name, k, text)
		}
	}
	must := func(errs ...error) {
		t.Helper()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	p, _ := frPins(t, "master", "")
	must(p.SetQuarantined(foB), p.SetRole("unassigned"))
	refusal("old master", p, foOldMaster, "old_master")

	// Root pins the source again: a pin beside the record changes nothing.
	must(p.SetSourceCLI("10.0.0.4", 3306))
	refusal("old master, pinned again", p, foOldMaster, "old_master")

	p, _ = frPins(t, "replica", foB)
	must(p.NoteFollows(), p.SetRole("unassigned"))
	refusal("replica", p, "server ini bekas replika (dilepas dari replika "+foB+" pada ", "replica")

	// Rebuilt: replication toward the new master was configured.
	p, dir := frPins(t, "master", "")
	must(p.SetQuarantined(foB), p.SetRole("replica"), p.NoteFollows(), p.SetRole("unassigned"))
	refusal("rebuilt", p, "server ini bekas replika (dilepas dari replika "+foB+" pada ", "replica")

	// The mark survives the panel's release and a later quarantine by root.
	p, dir = frPins(t, "master", "")
	must(p.SetQuarantined(foB), p.SetRole("quarantined"), p.SetRole("replica"),
		p.WriteFormerReplica(mysql.FormerReplica{Source: foB, At: frWhen, Origin: mysql.OriginReplica}), p.SetRole("unassigned"))
	refusal("old master released as a replica", p, foOldMaster, "old_master")

	p, dir = frPins(t, "", "")
	must(os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte(`{"source":"`+foB+`","at":"2026-12-01T10:00:00Z"}`+"\n"), 0o644))
	refusal("old record", p, foUnclear, "unclear")

	// A record of an agent before the mark that names no server: a release
	// after root's set-role replica wrote it too, so it cannot tell.
	must(os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte(`{"at":"2026-12-01T10:00:00Z"}`+"\n"), 0o644))
	if ev := p.EvidenceFiles(); ev.Kind != mysql.EvidenceRecord || ev.Origin != mysql.OriginUnclear {
		t.Errorf("record without any server: %+v", ev)
	}
	// Claimed: the source is named, never as this server's master.
	p, _ = frPins(t, "master", "")
	must(p.WriteFormerReplica(mysql.FormerReplica{At: frWhen, CandidateUUID: frCandUID}), p.SetQuarantined(foB), p.SetRole("unassigned"))
	if text, kind := mysql.OpenNeedsRoot(p.EvidenceFiles()); kind != "claimed" || !strings.Contains(text, "juga tercatat dengan sumber "+foB) ||
		strings.Contains(text, "replika") {
		t.Errorf("claimed: %q, %q", kind, text)
	}
}

// notCopy: there is evidence, it is refused as before, and neither the
// refusal nor what the panel is told says that the data is a copy.
func notCopy(t *testing.T, name string, ev mysql.ReplicaEvidence) {
	t.Helper()
	ref := mysql.EvidenceRefusal(ev)
	if ref == nil {
		t.Fatalf("%s: no refusal", name)
	}
	text, kind := mysql.OpenNeedsRoot(ev)
	if kind != "unclear" || strings.Contains(ref.Error(), "salinan master lain") || strings.Contains(text, "salinan master lain") {
		t.Errorf("%s: kind %q:\n%q", name, kind, ref.Error())
	}
}

// isCopy: a proved former replica keeps the sentence.
func isCopy(t *testing.T, name string, ev mysql.ReplicaEvidence) {
	t.Helper()
	ref := mysql.EvidenceRefusal(ev)
	if ref == nil {
		t.Fatalf("%s: no refusal", name)
	}
	if _, kind := mysql.OpenNeedsRoot(ev); kind != "replica" || !strings.Contains(ref.Error(), "datanya salinan master lain") {
		t.Errorf("%s: kind %q:\n%q", name, kind, ref.Error())
	}
}

func frOK(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func frRawRecord(t *testing.T, dir, body string) {
	t.Helper()
	frOK(t, os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte(body+"\n"), 0o644))
}

// Nothing but proof that this server followed another one makes its data a
// copy: not a replica role pin, not a source pin, not a release.
func TestNoProofNoCopy(t *testing.T) {
	const unmarked = `{"source":"` + foB + `","at":"2026-12-01T10:00:00Z"}`

	// (a) An older agent: quarantine, then root's set-role replica: a replica
	// pin and a source pin, no record.
	p, _ := frPins(t, "replica", foB)
	notCopy(t, "(a) pins only", p.EvidenceFiles())
	frOK(t, p.SetRole("unassigned"))
	notCopy(t, "(a) after set-role unassigned", p.EvidenceFiles())

	// (b) An older agent's set-role unassigned removed the pins: only the
	// foreign GTIDs of a read-only MySQL are left.
	ev, err := mysql.EvidenceFromMySQL(mysql.MySQLEvidenceInput{ReadOnly: true, ServerUUID: frSelf, GTIDExecuted: frOther + ":1-5"})
	frOK(t, err)
	notCopy(t, "(b) foreign GTIDs only", ev)
	if ref := mysql.EvidenceRefusal(ev); ref != nil && !strings.HasSuffix(ref.Error(), foExit) {
		t.Errorf("(b) exit: %q", ref.Error())
	}

	// (c) An unmarked record beside a replica pin.
	p, dir := frPins(t, "replica", foB)
	frRawRecord(t, dir, unmarked)
	notCopy(t, "(c) unmarked beside a replica pin", p.EvidenceFiles())

	// An unmarked record that names no server: a release after set-role
	// replica wrote that shape too.
	p, dir = frPins(t, "", "")
	frRawRecord(t, dir, `{"at":"2026-12-01T10:00:00Z"}`)
	notCopy(t, "unmarked, no server", p.EvidenceFiles())

	// A release of a replica nobody saw following, with and without a source
	// pin: the evidence stays, without the claim.
	for _, src := range []string{foB, ""} {
		p, _ = frPins(t, "replica", src)
		d := &mysql.Driver{}
		d.SetPins(p)
		frOK(t, d.ReleaseRecord(src, false))
		frOK(t, p.SetRole("unassigned"))
		notCopy(t, "released unproven, source "+src, p.EvidenceFiles())
	}

	// A channel on a server that is not pinned replica proves nothing.
	p, _ = frPins(t, "quarantined", foB)
	d := &mysql.Driver{}
	d.SetPins(p)
	frOK(t, d.ReleaseRecord(foB, true))
	notCopy(t, "reset on a quarantined server", p.EvidenceFiles())
}

// A proved former replica keeps "datanya salinan master lain": replication
// configured, or a channel seen on a server pinned replica.
func TestProvedReplicaStillCopy(t *testing.T) {
	const unmarked = `{"source":"` + foB + `","at":"2026-12-01T10:00:00Z"}`
	d := func(p *mysql.Pins) *mysql.Driver {
		d := &mysql.Driver{}
		d.SetPins(p)
		return d
	}
	for name, prove := range map[string]func(p *mysql.Pins) error{
		"configured":      func(p *mysql.Pins) error { return p.NoteFollows() },
		"channel seen":    func(p *mysql.Pins) error { return p.NoteChannelObserved() },
		"reset a channel": func(p *mysql.Pins) error { return d(p).ReleaseRecord(foB, true) },
	} {
		p, _ := frPins(t, "replica", foB)
		frOK(t, prove(p))
		isCopy(t, name+", pinned", p.EvidenceFiles())
		// The release without a channel and root's unassigned keep the proof.
		frOK(t, d(p).ReleaseRecord(foB, false), p.SetRole("unassigned"))
		isCopy(t, name+", released", p.EvidenceFiles())
	}

	// A real replica of an older agent, released by it: seen following again.
	p, dir := frPins(t, "replica", foB)
	frRawRecord(t, dir, unmarked)
	frOK(t, p.NoteChannelObserved())
	isCopy(t, "unmarked record, channel seen", p.EvidenceFiles())

	// What this version recorded as doubtful is not undone by a channel.
	p, _ = frPins(t, "master", "")
	frOK(t, p.SetQuarantined(foB), p.SetRole("replica"), p.NoteChannelObserved(), d(p).ReleaseRecord(foB, true))
	if ev := p.EvidenceFiles(); ev.Origin != mysql.OriginOldMaster {
		t.Errorf("old master after a channel: %+v", ev)
	}
	p, _ = frPins(t, "quarantined", foB)
	frOK(t, p.SetRole("replica"), p.NoteChannelObserved())
	notCopy(t, "root pinned a quarantined server replica", p.EvidenceFiles())

	// No proof is written where it would be new evidence or off a replica.
	for _, c := range [][2]string{{"replica", ""}, {"master", ""}, {"quarantined", foB}, {"unassigned", foB}} {
		p, dir = frPins(t, c[0], c[1])
		frOK(t, p.NoteChannelObserved())
		if frRecordExists(dir) {
			t.Errorf("%v: a record was written", c)
		}
	}
}

// The health report is where the agent sees a channel: on a server pinned
// replica it records the proof, so a replica of an older agent keeps its
// sentence.
func TestSnapshotRecordsProofOfFollowing(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	snapshot := func(dir string) {
		t.Helper()
		d, _ := healthDriver(inst)
		d.PinDir = dir
		d.Register(commands.NewRegistry())
		if s := d.Snapshot(context.Background()); !s.MySQLOK {
			t.Fatalf("snapshot: %s", s.MySQLError)
		}
	}
	dir := pinDir(t, "replica", foB)
	snapshot(dir)
	if frRecordExists(dir) {
		t.Fatal("a record was written without a channel")
	}
	execAll(t, root, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='10.0.0.4', SOURCE_PORT=3306, SOURCE_USER='dbpanel_repl'")
	for _, role := range []string{"quarantined", "replica"} {
		dir = pinDir(t, role, foB)
		snapshot(dir)
		fr, ok := frRead(t, dir)
		if proved := role == "replica"; ok != proved || proved && (fr.Origin != mysql.OriginReplica || fr.Source != foB) {
			t.Errorf("%s: record = %+v, %v", role, fr, ok)
		}
	}
}

// Writing the proof never removes evidence: a record that names no server and
// was evidence before (an unmarked one) stays, so the refusal that stood
// before root's set-role unassigned stands after it.
func TestProofKeepsServerlessEvidence(t *testing.T) {
	for name, prove := range map[string]func(p *mysql.Pins) error{
		"channel seen": func(p *mysql.Pins) error { return p.NoteChannelObserved() },
		"configured":   func(p *mysql.Pins) error { return p.NoteFollows() },
	} {
		p, dir := frPins(t, "replica", "")
		frRawRecord(t, dir, `{"at":"2026-12-01T10:00:00Z"}`)
		if mysql.EvidenceRefusal(p.EvidenceFiles()) == nil {
			t.Fatalf("%s: no refusal before the proof", name)
		}
		frOK(t, prove(p), p.SetRole("unassigned"))
		if ev := p.EvidenceFiles(); ev.Kind != mysql.EvidenceRecord || mysql.EvidenceRefusal(ev) == nil {
			t.Errorf("%s: the refusal is gone: %+v (record on file: %v)", name, ev, frRecordExists(dir))
		}
	}
}

// A replica mark left on a server that was a master proves nothing about what
// it holds now. The README's by-hand end of a quarantine (write role master,
// remove the source pin) keeps the record, and whatever root's set-role does
// next must not call that server's data a copy. It stays refused.
func TestMarkLeftOnAMasterIsNoProof(t *testing.T) {
	for name, record := range map[string]string{
		"with a source":  `{"source":"` + foB + `","at":"2026-12-01T10:00:00Z","origin":"replica"}`,
		"naming nothing": `{"at":"2026-12-01T10:00:00Z","origin":"replica"}`,
	} {
		for _, roles := range [][]string{{"unassigned"}, {"replica", "unassigned"}, {"quarantined", "unassigned"}} {
			_, dir := frPins(t, "quarantined", foB)
			frRawRecord(t, dir, record)
			frOK(t, os.WriteFile(filepath.Join(dir, mysql.RoleFile), []byte("master\n"), 0o644),
				os.Remove(filepath.Join(dir, mysql.SourceFile)))
			p := mustPins(t, dir)
			for _, role := range roles {
				frOK(t, p.SetRole(role))
			}
			notCopy(t, fmt.Sprintf("%s, set-role %v", name, roles), p.EvidenceFiles())
		}
	}
}

// Root's set-role on a server pinned master or quarantined notes that the new
// replica pin proves nothing. The note must not weaken what is on file: an
// unmarked record is evidence even when it names no server, and stays so. A
// server with no record, or with a mere note, gains no refusal.
func TestSetRoleReplicaKeepsServerlessEvidence(t *testing.T) {
	const at = `"at":"2026-12-01T10:00:00Z"`
	for _, was := range []string{"master", "quarantined"} {
		for name, c := range map[string]struct {
			record   string // "" for none
			evidence bool
		}{
			"unmarked record": {`{` + at + `}`, true},
			"a mere note":     {`{` + at + `,"origin":"unclear"}`, false},
			"no record":       {"", false},
		} {
			p, dir := frPins(t, was, "")
			if c.record != "" {
				frRawRecord(t, dir, c.record)
			}
			if got := mysql.EvidenceRefusal(p.EvidenceFiles()) != nil; got != c.evidence {
				t.Fatalf("%s, %s: refused before = %v", was, name, got)
			}
			frOK(t, p.SetRole("replica"), p.SetRole("unassigned"))
			ev := p.EvidenceFiles()
			if got := mysql.EvidenceRefusal(ev) != nil; got != c.evidence {
				t.Errorf("%s, %s: refused after = %v: %+v", was, name, got, ev)
			}
			if c.evidence {
				notCopy(t, was+", "+name, ev)
			}
		}
	}
}
