package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteStagedMissingFileIsAnError: a staged file that is gone in the
// first move of a pairing (another process touched the staging) is an error;
// only a move an earlier run began may find one already moved.
func TestWriteStagedMissingFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	oldSet(t, dir)
	old := stageHook
	stageHook = func(point string) error {
		if point == "rename:agent.key" {
			return os.Remove(filepath.Join(dir, stagingDirName, "agent.key"))
		}
		return nil
	}
	t.Cleanup(func() { stageHook = old })
	if err := WriteStaged(dir, newFiles(), newCfg); err == nil {
		t.Fatal("WriteStaged = nil with a staged file gone, want an error")
	}
}
