package mysql_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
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
	must(p.SetRole("unassigned"))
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

	// A released replica of an agent before the mark that names no server.
	must(os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte(`{"at":"2026-12-01T10:00:00Z"}`+"\n"), 0o644))
	if ev := p.EvidenceFiles(); ev.Kind != mysql.EvidenceRecord || ev.Origin != "" {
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
