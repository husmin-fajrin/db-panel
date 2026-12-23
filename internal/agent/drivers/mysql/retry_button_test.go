package mysql

import (
	"strings"
	"testing"
)

// These texts stand on a server, or in a job's log, whatever became of the
// promote job; a job that was canceled or superseded offers no "Ulangi dari
// tahap ini", so none of them may name that button.
func TestStandingPromoteTextsNameNoRetryButton(t *testing.T) {
	texts := map[string]string{
		"P400": textP400Fmt, "P401": textP401, "P402 held": textP402Held, "P402 unread": textP402Unread, "P422": textExitAfterLease,
		"P321": textBootChanged, "P370": textBootChangedLast, "candidate's lock": lockRefusal(PromoteLock{Candidate: "srv-2"}).Error(),
	}
	for id, text := range texts {
		if strings.Contains(text, "Ulangi dari tahap ini") {
			t.Errorf("%s names a button a canceled job does not offer: %s", id, text)
		}
	}
	for _, id := range []string{"P400", "P402 held", "P422"} {
		if !strings.Contains(texts[id], "Bila di sana tidak ada tindakan, bila kandidat menolak") || !strings.Contains(texts[id], "sudo dbpanel agent unlock-master") {
			t.Errorf("%s lacks the exit for a page without an action: %s", id, texts[id])
		}
	}
}
