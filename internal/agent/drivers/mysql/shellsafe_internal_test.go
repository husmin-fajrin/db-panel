package mysql

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestShellSafeNamesAreValidNames (Task 15): every name the refusal texts
// show (shellSafeName) also passes dbNameRe, the name check of the
// agent's drop and preflight commands, so no name is shown with a
// command that would refuse it. Every name of one and two bytes is
// tried, and the length bounds.
func TestShellSafeNamesAreValidNames(t *testing.T) {
	check := func(s string) {
		if shellSafeName(s) && !dbNameRe.MatchString(s) {
			t.Errorf("%q passes shellSafeName but not dbNameRe", s)
		}
	}
	for a := 0; a < 256; a++ {
		check(string([]byte{byte(a)}))
		for b := 0; b < 256; b++ {
			check(string([]byte{byte(a), byte(b)}))
		}
	}
	for _, n := range []int{63, 64, 65} {
		for _, c := range []string{"a", "_", "9", "-"} {
			check("a" + strings.Repeat(c, n-1))
		}
	}
	if !shellSafeName(strings.Repeat("a", 64)) || shellSafeName(strings.Repeat("a", 65)) {
		t.Error("shellSafeName length bounds changed; revisit this test")
	}
}

// TestNotReplacedCapKeepsA3 (Task 15 M3): with long safe names in both
// lists and unsafe ones beside them (non-ASCII among them), the refusal
// stays within its 800 bytes, is valid UTF-8, and still ends each list
// with A3 and its command whole.
func TestNotReplacedCapKeepsA3(t *testing.T) {
	var absent, present []string
	for i := range 12 {
		absent = append(absent, fmt.Sprintf("a%02d", i)+strings.Repeat("x", 61))
		present = append(present, fmt.Sprintf("p%02d", i)+strings.Repeat("y", 61))
	}
	absent = append(absent, "café", "ab‮cd")
	present = append(present, "数据库")
	for _, named := range []bool{false, true} {
		got := (&errNotReplaced{source: "10.0.0.5:3306", absent: absent, present: present, named: named}).Error()
		if len(got) > maxNotReplacedBytes {
			t.Errorf("named %v: %d bytes, want at most %d", named, len(got), maxNotReplacedBytes)
		}
		if !utf8.ValidString(got) {
			t.Errorf("named %v: not valid UTF-8: %q", named, got)
		}
		wantA3 := 2
		if named {
			wantA3 = 1
		}
		if n := strings.Count(got, "database lain dengan nama tidak biasa; lihat dengan: sudo mysql -e 'SHOW DATABASES'"); n != wantA3 {
			t.Errorf("named %v: A3 whole %d times, want %d: %q", named, n, wantA3, got)
		}
		for _, bad := range []string{"café", "‮", "数据库"} {
			if strings.Contains(got, bad) {
				t.Errorf("named %v: unsafe name %q printed", named, bad)
			}
		}
	}
}
