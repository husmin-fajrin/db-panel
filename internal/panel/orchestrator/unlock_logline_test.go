package orchestrator

import (
	"strings"
	"testing"
)

// TestUnlockRefusalLineKeepsRootCommand (Task 23 N1): a long agent
// refusal ending in "." or " " is cut so that the job log line still ends
// with the whole of T11's end, root command included, within maxLogLine.
func TestUnlockRefusalLineKeepsRootCommand(t *testing.T) {
	for _, tail := range []string{".", " ", ". . . .", strings.Repeat(". ", 60)} {
		e := &UnlockLockError{Code: UnlockRefused, Master: "db-master",
			AgentText: "Pesan dari agent db-master (bukan dari panel): " + strings.Repeat("x", 1200) + tail}
		line := unlockRefusalLine(e)
		if len(line) > maxLogLine {
			t.Errorf("tail %q: line is %d bytes, over %d", tail, len(line), maxLogLine)
		}
		if !strings.HasSuffix(line, "x…. "+textUnlockNoResync) {
			t.Errorf("tail %q: line does not end with the cut words and T11's end: …%s", tail, line[max(len(line)-200, 0):])
		}
	}
}
