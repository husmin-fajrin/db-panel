package web

import (
	"os"
	"strings"
	"testing"
)

// TestDBNameRuleMatchesAgent: the pages mark exactly what the agent's rule
// refuses.
func TestDBNameRuleMatchesAgent(t *testing.T) {
	src, err := os.ReadFile("../../agent/drivers/mysql/preflight.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "dbNameRe   = regexp.MustCompile(`"+agentDBName.String()+"`)") {
		t.Errorf("the agent's dbNameRe is no longer %s", agentDBName)
	}
	for in, want := range map[string]string{
		"gudang_é":   "gudang_é",
		"a\u202eb":   `"a\u202eb" (nama tidak lazim)`,
		"two words":  `"two words" (nama tidak lazim)`,
		"a\u00a0b\n": `"a\u00a0b\n" (nama tidak lazim)`,
	} {
		if got := dbName(in); got != want {
			t.Errorf("dbName(%q) = %s, want %s", in, got, want)
		}
	}
}
