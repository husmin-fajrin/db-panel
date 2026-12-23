package monitor

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestRedactSnapshotCensorsOpenNeedsRoot: the evidence text of a former
// replica carries a MySQL error text for kind unreadable; a quoted literal in
// it is censored like the other MySQL texts before it is stored or shown.
func TestRedactSnapshotCensorsOpenNeedsRoot(t *testing.T) {
	text := "tidak bisa dibaca: Access denied for user 'dbpanel'@'localhost' (password 'rahasia-123')"
	snap := redactSnapshot(proto.HealthSnapshot{OpenNeedsRoot: &text, OpenNeedsRootKind: "unreadable"})
	if snap.OpenNeedsRoot == nil || strings.Contains(*snap.OpenNeedsRoot, "rahasia-123") {
		t.Errorf("OpenNeedsRoot = %v, want the quoted literal censored", snap.OpenNeedsRoot)
	}
	if text != "tidak bisa dibaca: Access denied for user 'dbpanel'@'localhost' (password 'rahasia-123')" {
		t.Error("the caller's string changed")
	}
	if got := redactSnapshot(proto.HealthSnapshot{}); got.OpenNeedsRoot != nil {
		t.Error("nil became non-nil")
	}
}

const (
	evHeadUnreadable = "agent tidak bisa memastikan server ini bukan bekas replika ("
	evTailUnreadable = "), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. " +
		"Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	evHeadRecord = "server ini bekas replika ("
	evTailRecord = "): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. " +
		"Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	evChannel = "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
)

// TestRedactSnapshotKeepsExitOfOpenNeedsRoot (N1): only the cause is
// censored; the fixed words around it, the exit sentence above all, stay
// whole, whatever quotes the cause holds, for every kind.
func TestRedactSnapshotKeepsExitOfOpenNeedsRoot(t *testing.T) {
	type tc struct {
		name, head, tail, cause, kind string
		gone                          string
	}
	cases := []tc{
		{"stray quote", evHeadUnreadable, evTailUnreadable, "Error 1045: Access denied for 'rahasia-1", "unreadable", "rahasia-1"},
		{"cut inside a literal", evHeadUnreadable, evTailUnreadable, "Duplicate entry 'rahasia-2 panjang…", "unreadable", "rahasia-2"},
		{"balanced secret", evHeadUnreadable, evTailUnreadable, "Duplicate entry 'rahasia-3' for key 'PRIMARY'", "unreadable", "rahasia-3"},
		{"stray double quote", evHeadUnreadable, evTailUnreadable, `bad "rahasia-4`, "unreadable", "rahasia-4"},
		{"record with a stray quote", evHeadRecord, evTailRecord, "dilepas dari replika 'rahasia-5", "replica", "rahasia-5"},
		{"record normal", evHeadRecord, evTailRecord, "dilepas dari replika 127.0.0.1:3306 pada 2026-12-12T21:00:00Z", "replica", ""},
		{"claimed", "server ini bekas master ", "; Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel", "x", "claimed", ""},
		{"channel", evChannel, "", "", "channel", ""},
	}
	for _, c := range cases {
		text := c.head + c.cause + c.tail
		if c.name == "channel" {
			text = evChannel
		}
		got := redactSnapshot(proto.HealthSnapshot{OpenNeedsRoot: &text, OpenNeedsRootKind: c.kind}).OpenNeedsRoot
		if got == nil {
			t.Fatalf("%s: nil", c.name)
		}
		if !strings.HasSuffix(*got, "sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel") {
			t.Errorf("%s: the exit is not whole:\n%s", c.name, *got)
		}
		if c.name != "claimed" && c.name != "channel" && (!strings.HasPrefix(*got, c.head) || !strings.Contains(*got, c.tail)) {
			t.Errorf("%s: the fixed words around the cause changed:\n%s", c.name, *got)
		}
		if c.gone != "" && strings.Contains(*got, c.gone) {
			t.Errorf("%s: the value stays:\n%s", c.name, *got)
		}
		if c.gone == "" && c.name == "record normal" && *got != text {
			t.Errorf("%s: a normal cause changed:\n%s", c.name, *got)
		}
	}
}

// TestRedactSnapshotCensorsAfterForgedEnding (S2-5): the fixed words after the
// cause are accepted only as the exact end of the text. An early copy of them
// followed by quoted row data is censored as a whole.
func TestRedactSnapshotCensorsAfterForgedEnding(t *testing.T) {
	for _, form := range evidenceForms {
		for name, text := range map[string]string{
			"start of the ending, then a value":  form.head + "x" + form.tail[:40] + " 'rahasia-6'",
			"whole ending, then a value":         form.head + "x" + form.tail + " 'rahasia-6'",
			"value between two whole endings":    form.head + "x" + form.tail + " 'rahasia-6' " + form.tail,
			"value with a stray quote after one": form.head + "x" + form.tail + " 'rahasia-6",
		} {
			got := censorEvidence(text)
			if strings.Contains(got, "rahasia-6") {
				t.Errorf("%s: the value stays:\n%s", name, got)
			}
		}
	}
}

// TestEvidenceFormsAreTheAgents: the fixed words the panel keeps are the ones
// the agent writes; a reworded refusal must be changed in both places.
func TestEvidenceFormsAreTheAgents(t *testing.T) {
	src, err := os.ReadFile("../../agent/drivers/mysql/former_replica_rules.go")
	if err != nil {
		t.Fatal(err)
	}
	joined := regexp.MustCompile(`" \+\n\s*"`).ReplaceAllString(string(src), "")
	for _, f := range evidenceForms {
		if !strings.Contains(joined, f.head+"%s"+f.tail+`"`) && !strings.Contains(joined, f.head+"%v"+f.tail+`"`) {
			t.Errorf("the agent has no refusal of the form %q ... %q", f.head, f.tail)
		}
	}
}
