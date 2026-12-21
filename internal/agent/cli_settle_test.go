package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunSettlesStagingBeforeLoadingConfig: a finished staging holding an
// incomplete agent.yaml is moved into place at start, so the load sees it
// and fails on it. Without the settle call the start would report an agent
// that is not paired (exit 2).
func TestRunSettlesStagingBeforeLoadingConfig(t *testing.T) {
	dir := t.TempDir()
	sd := filepath.Join(dir, ".pair-staging")
	if err := os.Mkdir(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	for n, d := range map[string]string{"agent.yaml": "panel_addr: \"\"\nserver_id: 0\n", "DONE": ""} {
		if err := os.WriteFile(filepath.Join(sd, n), []byte(d), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	code := mainRun([]string{"--dir", dir}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "agent.yaml tidak lengkap") {
		t.Fatalf("code %d, stderr %q; want 1 and the incomplete-config text", code, stderr.String())
	}
	if _, err := os.Lstat(sd); !os.IsNotExist(err) {
		t.Errorf("staging left: %v", err)
	}
}
