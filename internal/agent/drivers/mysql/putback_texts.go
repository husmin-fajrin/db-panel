package mysql

import (
	"fmt"
	"strconv"
	"strings"
)

// The operator texts of rule S5 (spec 6.10, section 9: P425, P425a, P426,
// P427, P428), copied from the spec character for character.

// textPutBackPendingFmt is P425: the put-back of super_read_only after a lift
// has not landed after one round (5 s). %s: the blockers, the action sentence.
const textPutBackPendingFmt = `kunci baca-saja penuh di MySQL server ini belum terpasang lagi: read_only ON tetapi super_read_only OFF, jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis. Yang menahan: %s. %s Untuk mempercepat: hentikan pekerjaan yang disebut, atau putuskan sambungannya (KILL <id>; sebagai root MySQL di server ini)`

// textPutBackPendingQuarantineFmt is P425a, P425 on a server whose candidate
// is already master (quarantined, rebuilt). Both %s as in P425.
const textPutBackPendingQuarantineFmt = `PERINGATAN: server ini dikarantina karena server lain sudah menjadi master, tetapi kunci baca-saja penuhnya belum terpasang lagi: read_only ON dan super_read_only OFF. Akun MySQL dengan hak SUPER atau CONNECTION_ADMIN (termasuk aplikasi yang tersambung sebagai root) masih bisa menulis di sini, dan tulisan itu bercabang dari master baru dan tidak bisa disatukan lagi. Yang menahan: %s. %s Sekarang juga: hentikan aplikasi yang masih tersambung ke server ini, atau jalankan sebagai root MySQL di server ini SET GLOBAL super_read_only = ON; begitu penahan itu selesai`

// textPutBackCLIFmt is P426, the CLI after cliPutBackFor; exit 1.
const textPutBackCLIFmt = `kunci baca-saja penuh di MySQL server ini belum terpasang lagi sesudah 60 detik: read_only ON tetapi super_read_only OFF, jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis, dan server ini tidak dibuka untuk akun lain. Yang menahan: %s. %s`

// P426's second %s: the SQL sentence always, the agent sentence before it
// only while a promote lock file stands (Mn4).
const (
	textPutBackCLIAgent = `Bila agent server ini berjalan, ia juga memasangnya lagi sendiri. `
	textPutBackCLISQL   = `Putuskan sambungan yang disebut (KILL <id>; sebagai root MySQL di server ini), lalu jalankan SET GLOBAL super_read_only = ON;`
)

// The blocker part of P425 (one per blocker) and its unreadable form.
const (
	textBlockerFmt   = `sambungan id %s (%s), %s, %s`
	textBlockersFail = `tidak terbaca (%v)`
)

// The blocker states of P425.
const (
	stateRunning     = "berjalan"
	stateWaitsBackup = "menunggu kunci backup"
	stateRollingBack = "sedang dibatalkan"
	stateHoldsBackup = "memegang kunci backup"
	// stateIdleTableLock: a session between statements (Sleep) that holds
	// the global intention lock, as LOCK TABLES ... WRITE leaves it.
	stateIdleTableLock = "diam, memegang kunci tabel"
)

// P425's second %s (Mn-6), by blocker.
const (
	actionKilled    = `Agent memutus penahan itu dan memasangnya lagi.`
	actionWaited    = `Agent menunggu penahan itu selesai dan memasangnya lagi.`
	actionAdminLost = `Agent tidak bisa memutus penahan itu sekarang dan terus mencoba.`
)

// textBackupHolderKilledFmt is P427, the escalation on a server whose
// candidate is already master. %s: id, user@host, the place's form.
const textBackupHolderKilledFmt = `agent memutus sambungan id %s (%s) yang memegang kunci backup MySQL di server ini (biasanya alat cadangan atau clone, bisa juga sesi lain), karena %s, dan kunci baca-saja penuhnya tertahan selama kunci itu dipegang. Bila sambungan itu menjalankan cadangan, anggap cadangan itu tidak sah walau alatnya melapor berhasil, dan ulangi. Agar ini tidak terulang, jangan menjalankan cadangan di server ini selagi ia dikarantina atau dibangun ulang`

// P427's third %s (Mn-1).
const (
	textEscalationQuarantine = `server ini dikarantina sementara server lain sudah master (akun dengan hak SUPER bisa menulis di sini dan tulisannya bercabang)`
	textEscalationRebuildEnd = `server ini sedang dibangun ulang sebagai replika (akun dengan hak SUPER bisa menulis di sini dan membuatnya berbeda dari masternya)`
)

// textRebuildBackupLockFmt is P428: dbp-nobody at the end of a rebuild could
// not be written for rebuildNobodyFor because a backup lock was seen.
// %s: id, user@host, id.
const textRebuildBackupLockFmt = `bangun ulang belum selesai: tanda kunci promote di server ini belum bisa diganti karena sambungan id %s (%s) memegang kunci backup MySQL selama 10 menit. Data sudah tersalin; server ini tetap baca-saja. Tunggu sampai sambungan itu selesai (misalnya cadangan) atau putuskan (KILL %s; sebagai root MySQL di server ini), lalu tekan "Ulangi dari tahap ini"`

// textMarkerBackupHeldFmt (P434, not in the spec; its cause sentence is
// the one spec 9 gives P413 for S4) is the cause a marker write gives when
// it is not sent because a backup lock is visible: this write lifted
// nothing and wrote nothing. It names no exit: each caller's own text
// carries the exit that exists where it shows. The second form is for a
// lift already open by other work (super_read_only is off then, though not
// for this write). %s: id, user@host.
const (
	textMarkerBackupHeldFmt       = `tanda kunci promote tidak ditulis: kunci backup dipegang sambungan id %s (%s); kunci baca-saja server ini tidak diturunkan`
	textMarkerBackupHeldLiftedFmt = `tanda kunci promote tidak ditulis: kunci backup dipegang sambungan id %s (%s)`
)

// textNoBlockerSeen (not in the spec; P425's "tidak terbaca (%v)" cause) is a
// round that did not land while no blocker was visible.
const textNoBlockerSeen = `tidak ada sambungan penahan yang terlihat`

// blockersText is P425's first %s.
func blockersText(bs []blocker, readErr error) string {
	if readErr != nil {
		return fmt.Sprintf(textBlockersFail, readErr)
	}
	if len(bs) == 0 {
		return fmt.Sprintf(textBlockersFail, textNoBlockerSeen)
	}
	parts := make([]string, len(bs))
	for i, b := range bs {
		parts[i] = fmt.Sprintf(textBlockerFmt, strconv.FormatUint(b.ID, 10), b.Account, b.Verb, b.State)
	}
	return strings.Join(parts, "; ")
}

// textPutBackPending is P425 for the blockers bs and the action sentence.
func textPutBackPending(bs []blocker, action string) string {
	return fmt.Sprintf(textPutBackPendingFmt, blockersText(bs, nil), action)
}

// textPutBackPendingQuarantine is P425a.
func textPutBackPendingQuarantine(bs []blocker, action string) string {
	return fmt.Sprintf(textPutBackPendingQuarantineFmt, blockersText(bs, nil), action)
}

// putBackAction is P425's second %s (Mn-6): the admin session lost; else a
// blocker the agent kills; else (excluded or rolling back) waited for.
func putBackAction(bs []blocker, adminLost bool) string {
	if adminLost {
		return actionAdminLost
	}
	for _, b := range bs {
		if b.killable && b.State != stateRollingBack {
			return actionKilled
		}
	}
	return actionWaited
}

// textPutBackCLI is P426; lockFileStands adds the agent sentence.
func textPutBackCLI(bs []blocker, lockFileStands bool) string {
	return textPutBackCLIWith(blockersText(bs, nil), lockFileStands)
}

func textPutBackCLIWith(blockers string, lockFileStands bool) string {
	second := textPutBackCLISQL
	if lockFileStands {
		second = textPutBackCLIAgent + second
	}
	return fmt.Sprintf(textPutBackCLIFmt, blockers, second)
}

// textBackupHolderKilled is P427 in the form of place.
func textBackupHolderKilled(id, account string, place liftPlace) string {
	why := textEscalationQuarantine
	if place == placeRebuildEnd {
		why = textEscalationRebuildEnd
	}
	return fmt.Sprintf(textBackupHolderKilledFmt, id, account, why)
}

// textRebuildBackupLock is P428.
func textRebuildBackupLock(id, account string) string {
	return fmt.Sprintf(textRebuildBackupLockFmt, id, account, id)
}
