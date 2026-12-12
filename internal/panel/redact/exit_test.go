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
