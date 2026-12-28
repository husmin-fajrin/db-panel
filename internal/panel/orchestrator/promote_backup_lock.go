package orchestrator

import (
	"context"
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A backup lock (LOCK INSTANCE FOR BACKUP) on the candidate makes its STOP
// REPLICA fail, which the agent would meet only after the old master was
// locked. So the panel asks the candidate first.
const (
	// textCandidateBackupHeld is P728: the candidate's name, the holder's
	// session id and account.
	textCandidateBackupHeld = "Ada backup yang memegang kunci backup MySQL di %s, replika yang akan menjadi master " +
		"(sambungan id %d, %s). Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi. " +
		"Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan promote lagi."
	// textCandidateBackupUnread is P729: the candidate's name and why it
	// could not be checked.
	textCandidateBackupUnread = "Pemeriksaan kunci backup MySQL di %s, replika yang akan menjadi master, gagal: %s. " +
		"Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi. Perbaiki sebabnya, " +
		"lalu jalankan promote lagi."
	// textCandidateBackupOld is P730, a job log line: the candidate's agent
	// does not report the lock, so it was not checked.
	textCandidateBackupOld = "Agent di %s versi lama dan tidak melaporkan kunci backup, jadi kunci backup MySQL di " +
		"server itu tidak diperiksa sebelum promote. Pastikan tidak ada backup yang berjalan di sana. Agar diperiksa " +
		"otomatis, klik Pasang ulang agent di halaman server itu dan jalankan perintahnya."
	// textCandidateBackupUnseen is P735, a job log line: the candidate's name
	// and why the lock could not be checked.
	textCandidateBackupUnseen = "Kunci backup MySQL di %s, replika yang akan menjadi master, tidak bisa diperiksa: %s. " +
		"Promote tetap dilanjutkan. Pastikan tidak ada backup yang berjalan di sana."
)

// checkCandidateBackupLock stops the promote when the candidate's backup lock
// is held, or, for a planned promote, its read failed. An agent from before
// the field, a MySQL that does not record the lock, and a failed read in an
// emergency are let through with a warning: it was not checked, which is not
// "no backup".
func (jr *jobRun) checkCandidateBackupLock(ctx context.Context) error {
	name := jr.serverName(jr.candidate())
	// A failed read stops a planned promote only: in an emergency the
	// master is down already and STOP REPLICA's 3857 has its own answer.
	failed := func(why string) error {
		if jr.job.Kind == KindPromoteEmergency {
			jr.logf("warn", textCandidateBackupUnseen, name, why)
			return nil
		}
		return stepError(fmt.Sprintf(textCandidateBackupUnread, name, why))
	}
	var cs proto.MySQLStatus
	if err := jr.call(ctx, jr.candidate(), "mysql.status", nil, &cs); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failed(jr.r.agentErrText(err))
	}
	if jr.st.CandidatePort == 0 {
		jr.setCandidatePort(cs.Port) // candidatePort's read, not made twice
	}
	switch l := cs.BackupLock; {
	case l == nil:
		jr.logf("warn", textCandidateBackupOld, name)
	case l.Unread != "":
		return failed(jr.r.agentWords(jr.candidate(), l.Unread, 300))
	case l.Unseen != "":
		jr.logf("warn", textCandidateBackupUnseen, name, jr.r.agentWords(jr.candidate(), l.Unseen, 300))
	case l.Held:
		account := agentPart(l.Account, 128)
		if account == "" {
			account = "akun tidak terbaca"
		}
		return stepError(fmt.Sprintf(textCandidateBackupHeld, name, l.SessionID, account))
	}
	return nil
}
