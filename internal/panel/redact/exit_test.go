package redact

import (
	"strings"
	"testing"
)

const exitCmd = "sudo dbpanel agent set-role master"

// TestQuotesKeepsExitSentence: a stray quote, or a cut inside a quoted
// literal, in the part of an agent's text before its exit sentence does not
// swallow the exit sentence (the root command), and a quoted value before it
// is still censored.
func TestQuotesKeepsExitSentence(t *testing.T) {
	exit := "Bila server ini memang akan menjadi master, jalankan di server ini: " + exitCmd + ", lalu ulangi langkah ini dari panel"
	for _, c := range []struct {
		name, head string
		gone       string
	}{
		{"stray quote", "agent tidak bisa memastikan (gagal di 'rahasia-1), jadi panel tidak boleh. ", "rahasia-1"},
		{"cut inside a literal", "agent tidak bisa memastikan (Duplicate entry 'rahasia-2…), jadi panel tidak boleh. ", "rahasia-2"},
		{"balanced secret", "agent tidak bisa memastikan (Duplicate entry 'rahasia-3' for key), jadi panel tidak boleh. ", "rahasia-3"},
		{"stray double quote", "agent tidak bisa memastikan (\"rahasia-4), jadi panel tidak boleh. ", "rahasia-4"},
	} {
		got := Quotes(c.head + exit)
		if !strings.HasSuffix(got, exit) {
			t.Errorf("%s: the exit sentence is not whole:\n%s", c.name, got)
		}
		if strings.Contains(got, c.gone) {
			t.Errorf("%s: the value stays:\n%s", c.name, got)
		}
		if again := Quotes(got); again != got {
			t.Errorf("%s: not a fixed point:\n%s\n%s", c.name, got, again)
		}
	}
	if got := Quotes("tanpa kutip"); got != "tanpa kutip" {
		t.Errorf("plain text changed: %q", got)
	}
}

// TestP416aSectionNameKept (ruling R264): the fixed last sentence of P416a
// keeps the quoted README section name; nothing else that is quoted becomes
// visible, and a look-alike with another quoted string is censored.
func TestP416aSectionNameKept(t *testing.T) {
	const p416a = `Pesan dari agent db1 (bukan dari panel): master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: tanda klaim promote di MySQL server ini dipegang sambungan id 37 (root@localhost), padahal belum ada promote yang berjalan. Putuskan sambungan itu (KILL 37; sebagai root MySQL di server ini), lalu tekan Promote lagi. Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"`
	if got := Quotes(p416a); got != p416a {
		t.Errorf("P416a changed:\n%s", got)
	}
	if got := Quotes(Quotes(p416a)); got != p416a {
		t.Errorf("not a fixed point:\n%s", got)
	}
	// A value an agent fills in before the sentence stays censored, also a
	// quote left open there.
	withValue := strings.Replace(p416a, "(root@localhost)", `('Budi' "Rahasia`, 1)
	got := Quotes(withValue)
	if strings.Contains(got, "Budi") || strings.Contains(got, "Rahasia") {
		t.Errorf("a value before the sentence is visible: %s", got)
	}
	if !strings.HasSuffix(got, exitReadme) {
		t.Errorf("the sentence is not whole after a censored value: %s", got)
	}
	// Look-alikes: another quoted string, or text after the sentence.
	for _, s := range []string{
		strings.Replace(p416a, "Memperbaiki baris merah", "Data Pasien Budi", 1),
		p416a + ` "Data Pasien Budi"`,
		strings.Replace(p416a, "lihat README", "lihat berkas", 1) + `, 'Budi'`,
	} {
		got := Quotes(s)
		if strings.Contains(got, "Budi") || strings.Contains(got, "Memperbaiki baris merah") {
			t.Errorf("look-alike shows quoted text: %s", got)
		}
	}
	// A line break anywhere: no exception, the text is censored exactly as
	// it was before it (the sentence is censored with the rest).
	lead := "Pesan dari agent db1 (bukan dari panel): "
	for _, pre := range []string{
		"id 37 (\"SECRET1\nSECRET2), padahal. ",
		lead + "id 37 (\"SECRET1\nSECRET2), padahal. ",
		"id 37 (\"SECRET\\\nSECRET2), padahal. ",
	} {
		in := pre + exitReadme
		got := Quotes(in)
		if want := quotes(in); got != want {
			t.Errorf("multi-line text differs from the plain redaction:\n%q\nwant\n%q", got, want)
		}
		if strings.Contains(got, "SECRET") {
			t.Errorf("a value shows: %q", got)
		}
	}
	// Glued: a prefix literal ending right before "Bila ", no space.
	glued := `id 37 ('Budi')` + exitReadme
	if got := Quotes(glued); strings.Contains(got, "Budi") || !strings.HasSuffix(got, exitReadme) {
		t.Errorf("glued case: %q", got)
	}
}
