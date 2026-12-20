package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The refusals lockForPromote makes before anything is locked (spec 6.3,
// 6.7, 6.10 S4; texts of spec section 9, P415 and P416a to P416c). Every one
// is bad_params, and every one leaves the master writable with no lock file,
// no lease and no marker change.
const (
	// textLockRefusedHead is the prefix of P416.
	textLockRefusedHead = "master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: "

	// textLockClaimHeldFmt is P416a. %s: id, user@host, id.
	textLockClaimHeldFmt = "tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s), padahal belum ada promote yang berjalan. " +
		"Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet. " +
		"Putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini), lalu tekan Promote lagi. " +
		`Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"`

	// textLockPersistedOff is P416b.
	textLockPersistedOff = "persisted_globals_load di MySQL server ini OFF, jadi kunci baca-saja tidak bertahan bila MySQL menyala ulang. " +
		"Nyalakan lagi (hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL), lalu tekan Promote lagi"

	// textLockMarkerUnwritableFmt is P416c. %v: the cause; %s: "" or
	// textLockBackupSuffixFmt.
	textLockMarkerUnwritableFmt = "tanda kunci promote di MySQL server ini tidak bisa ditulis (%v)%s. Perbaiki sebabnya, lalu tekan Promote lagi"

	// textLockBackupSuffixFmt is P416c's second %s when performance_schema
	// shows a backup lock. %s: id, user@host.
	textLockBackupSuffixFmt = "; kunci backup dipegang sambungan id %s (%s)"

	// textLeaseNotTakenFmt is P415. %s: the cause.
	textLeaseNotTakenFmt = "kunci sewa promote tidak bisa diambil di MySQL server ini (%s); master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Tekan Promote lagi"

	// textLockBackupCause is P416c's cause when the backup lock is seen
	// before any marker is sent (S4): the marker GRANT would wait behind it.
	textLockBackupCause = "kunci backup MySQL sedang dipegang"
)

// textLeaseNotTaken is P415: the lease dbp-sewa-<nonce> could not be taken
// (or its start time not read) before anything was written.
func textLeaseNotTaken(cause string) string {
	return fmt.Sprintf(textLeaseNotTakenFmt, cause)
}

// lockPreflight is what lockForPromote checks inside the lock file's flock,
// before the nonce, the lease, the marker or any lock statement (spec 6.3):
//
//   - the claim name is free (IS_FREE_LOCK = 1; NULL and an error are not
//     free): held is P416a;
//   - persisted_globals_load is ON, so that a restarted MySQL comes back
//     read-only (an unreadable value is refused too): OFF is P416b;
//   - no backup lock is visible (S4): the marker GRANT would wait behind it
//     for its whole bound while writes go on; P416c names the holder. A
//     performance_schema that cannot be read goes on with the bounds only;
//   - a leftover -u marker (no lock file of its nonce) is replaced with
//     dbp-nobody as the other lock paths do (Task 10): a failure is P416c,
//     with the backup lock holder when one is visible.
//
// It writes nothing but that replacement and returns nil when the lock may
// go on. The caller holds the lock file's flock.
func (d *Driver) lockPreflight(ctx context.Context, db *sql.DB) *commands.ParamError {
	refuse := func(msg string) *commands.ParamError {
		return &commands.ParamError{Msg: textLockRefusedHead + msg}
	}
	unwritable := func(cause any, suffix string) *commands.ParamError {
		return refuse(fmt.Sprintf(textLockMarkerUnwritableFmt, cause, suffix))
	}
	backupSuffix := func(c context.Context) string {
		id, account, held, _ := backupHolderRead(c, db)
		if !held {
			return ""
		}
		if account == "" {
			account = unknownAccount
		}
		return fmt.Sprintf(textLockBackupSuffixFmt, strconv.FormatUint(id, 10), account)
	}

	rctx, cancel := context.WithTimeout(ctx, markerStartTimeBudget)
	defer cancel()

	free, err := lockFree(rctx, db, claimLockName)
	if err != nil {
		return unwritable(fmt.Errorf("tanda klaim promote tidak terbaca: %w", err), "")
	}
	if !free {
		id, held, err := lockHolder(rctx, db, claimLockName)
		if err != nil || !held {
			// Not free, and the holder cannot be named: it may have let go
			// in between, or the read failed. Never "free".
			cause := "tanda klaim promote dipegang, pemegangnya tidak terbaca"
			if err != nil {
				cause += ": " + err.Error()
			}
			return unwritable(cause, "")
		}
		account, err := holderAccount(rctx, db, id)
		if err != nil {
			account = unknownAccount
		}
		ids := strconv.FormatUint(id, 10)
		return refuse(fmt.Sprintf(textLockClaimHeldFmt, ids, account, ids))
	}

	var load sql.NullBool
	if err := db.QueryRowContext(rctx, "SELECT @@global.persisted_globals_load").Scan(&load); err != nil {
		return unwritable(fmt.Errorf("persisted_globals_load tidak terbaca: %w", err), "")
	}
	if !load.Valid {
		return unwritable("persisted_globals_load tidak terbaca", "")
	}
	if !load.Bool {
		return refuse(textLockPersistedOff)
	}

	// S4: a backup lock visible is refused before any marker is written.
	if id, account, held, _ := backupHolderRead(rctx, db); held {
		if account == "" {
			account = unknownAccount
		}
		d.warn("promote lock refused: a backup lock is held", "holder", id, "account", account)
		return unwritable(textLockBackupCause, fmt.Sprintf(textLockBackupSuffixFmt, strconv.FormatUint(id, 10), account))
	}

	// A leftover -u marker (spec 6.4): replaced before the new marker, as
	// every other path that makes M read-only does. A marker that cannot be
	// read is left to the marker write that follows, which reads it itself
	// and refuses (P310) when it cannot.
	left, _, err := d.leftoverMarker(rctx, db)
	if err != nil {
		d.warn("promote lock preflight: marker or lock file not read for a leftover -u marker", "err", err)
		return nil
	}
	if left {
		wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), markerBudget+markerStartTimeBudget)
		defer wcancel()
		if err := d.writeNobodyForLeftover(wctx, db); err != nil {
			return unwritable(err, backupSuffix(wctx))
		}
		d.warn("leftover promote lock marker replaced by dbp-nobody before a new lock")
	}
	return nil
}
