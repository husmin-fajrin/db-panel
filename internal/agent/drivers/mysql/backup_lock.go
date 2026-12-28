package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A backup lock (LOCK INSTANCE FOR BACKUP) on the server being promoted
// makes STOP REPLICA fail with 3857, at the earliest after the old master
// was claimed. So the promote looks for it before the claim, and mysql.status
// reports it for the panel to look before the old master is locked.

const (
	// textCandidateBackupHeld is P731: the holder's session id and account.
	textCandidateBackupHeld = "kunci backup MySQL di server ini dipegang sambungan id %d (%s), jadi replikasi tidak bisa " +
		"dihentikan dan server ini belum bisa dijadikan master. Promote ditolak sebelum tulis dibuka. Tunggu backup itu " +
		"selesai, atau minta pemiliknya menghentikannya, lalu ulangi promote"
	// textCandidateBackupUnread is P732: why it could not be checked.
	textCandidateBackupUnread = "kunci backup MySQL di server ini tidak bisa diperiksa (%s); promote ditolak sebelum tulis " +
		"dibuka. Perbaiki sebabnya, lalu ulangi promote"
	// textStopBackupClaimed is P733: STOP REPLICA refused after the claim.
	// %s: textStopBackupHolder or "".
	textStopBackupClaimed = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini%s. Tulis di server ini " +
		"belum dibuka, tetapi master lama sudah diklaim dan tetap baca-saja. Tunggu backup itu selesai, atau minta pemiliknya " +
		"menghentikannya, lalu tekan \"Ulangi dari tahap ini\"; atau, sesudah memastikan server ini tidak menjadi master, " +
		"jalankan sudo dbpanel agent unlock-master di master lama"
	// textStopBackup is P734: the same with no claim on the old master.
	textStopBackup = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini%s; tulis belum dibuka. Tunggu " +
		"backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan promote lagi"
	// textStopBackupHead is the cause alone, for a restore that holds the
	// server, where the advice above would be false.
	textStopBackupHead   = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini"
	textStopBackupHolder = ": sambungan id %s (%s)"

	// textStopBackupOwn is P737: the same for a server that holds
	// transactions of its own (openOwnWrites), where the job page offers
	// "Teruskan promote" or "Ulangi dari tahap ini" by its flags, and
	// opening the old master leaves those transactions behind.
	textStopBackupOwn = "STOP REPLICA ditolak karena kunci backup MySQL dipegang di server ini%s; promote belum dituntaskan " +
		"dan master lama tetap terkunci. Server ini memuat transaksi yang tidak ada di master lama. Tunggu backup itu selesai, " +
		"atau minta pemiliknya menghentikannya, lalu tuntaskan promote dari halaman pekerjaan promote itu di panel dengan " +
		"tombol yang tersedia di sana (\"Teruskan promote\" atau \"Ulangi dari tahap ini\"). Membuka master lama, juga dengan " +
		"sudo dbpanel agent unlock-master, meninggalkan transaksi yang hanya ada di server ini."
	// textCandidateBackupUnseen is P736, a job log line: the lock was not
	// checked (%s why) and the promote goes on.
	textCandidateBackupUnseen = "kunci backup MySQL di server ini tidak diperiksa: %s. Promote tetap dilanjutkan; " +
		"pastikan tidak ada backup yang berjalan di sini"

	// The reasons of proto.BackupLock.Unseen.
	textBackupNoPerfSchema = "performance_schema mati di MySQL server ini, jadi server ini tidak mencatat kunci itu"
	textBackupNoInstrument = "instrumen wait/lock/metadata/sql/mdl di performance_schema MySQL server ini mati, jadi server " +
		"ini tidak mencatat kunci itu"
	textBackupNoConsumer = "consumer global_instrumentation di performance_schema MySQL server ini mati, jadi server ini " +
		"tidak mencatat kunci itu"
)

// errStopWhileBackup is ER_RPL_CANT_STOP_REPLICA_WHILE_LOCKED_BACKUP.
const errStopWhileBackup = 3857

const backupLockReadTimeout = 10 * time.Second

// candidateHolderRead is readBackupLock's read of the holder; tests replace it.
var candidateHolderRead = func(ctx context.Context, db *sql.DB) (uint64, string, bool, error) {
	return BackupLockHolder(ctx, db)
}

// readBackupLock is who holds the backup lock on db's server. performance_schema
// that does not record metadata locks answers an empty table, which is no
// proof that nobody holds it: that is Unseen. A read that failed is Unread.
func readBackupLock(ctx context.Context, db *sql.DB) proto.BackupLock {
	ctx, cancel := context.WithTimeout(ctx, backupLockReadTimeout)
	defer cancel()
	unread := func(err error) proto.BackupLock { return proto.BackupLock{Unread: cutText(err.Error(), maxPeerErr)} }
	var on bool
	if err := db.QueryRowContext(ctx, "SELECT @@global.performance_schema").Scan(&on); err != nil {
		return unread(err)
	}
	if !on {
		return proto.BackupLock{Unseen: textBackupNoPerfSchema}
	}
	// A holder seen is a holder, whatever is collected now.
	id, account, held, err := candidateHolderRead(ctx, db)
	if held {
		return proto.BackupLock{Held: true, SessionID: id, Account: account}
	}
	if err != nil {
		return unread(err)
	}
	var enabled string
	if err := db.QueryRowContext(ctx, "SELECT ENABLED FROM performance_schema.setup_instruments "+
		"WHERE NAME = 'wait/lock/metadata/sql/mdl'").Scan(&enabled); err != nil {
		return unread(err)
	}
	if enabled != "YES" {
		return proto.BackupLock{Unseen: textBackupNoInstrument}
	}
	if err := db.QueryRowContext(ctx, "SELECT ENABLED FROM performance_schema.setup_consumers "+
		"WHERE NAME = 'global_instrumentation'").Scan(&enabled); err != nil {
		return unread(err)
	}
	if enabled != "YES" {
		return proto.BackupLock{Unseen: textBackupNoConsumer}
	}
	return proto.BackupLock{}
}

// candidateBackupFree refuses a promote of db's server while the backup lock
// is held on it, or, for a planned promote, its read fails. A server that does
// not record the lock, and a failed read in an emergency, are let through with
// unchecked saying why: the master of an emergency is down and nothing is
// gained by refusing, and STOP REPLICA's 3857 has its own answer.
func candidateBackupFree(ctx context.Context, db *sql.DB, emergency bool) (unchecked string, err error) {
	l := readBackupLock(ctx, db)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case l.Unread != "" && emergency:
		return l.Unread, nil
	case l.Unread != "":
		return "", &commands.ParamError{Msg: fmt.Sprintf(textCandidateBackupUnread, l.Unread)}
	case l.Held:
		account := l.Account
		if account == "" {
			account = unknownAccount
		}
		return "", &commands.ParamError{Msg: fmt.Sprintf(textCandidateBackupHeld, l.SessionID, account)}
	}
	return l.Unseen, nil
}

// stopRefusedByBackup reports whether STOP REPLICA failed with 3857, and
// then what the promote answers instead of MySQL's words (whose "UNLOCK
// INSTANCE" releases nothing from another session): full is text (with the
// exits of the state) naming the holder, head the cause alone.
func stopRefusedByBackup(ctx context.Context, db *sql.DB, err error, text string) (full, head error, ok bool) {
	var me *drv.MySQLError
	if !errors.As(err, &me) || me.Number != errStopWhileBackup {
		return nil, nil, false
	}
	holder := ""
	if l := readBackupLock(context.WithoutCancel(ctx), db); l.Held {
		account := l.Account
		if account == "" {
			account = unknownAccount
		}
		holder = fmt.Sprintf(textStopBackupHolder, strconv.FormatUint(l.SessionID, 10), account)
	}
	return &commands.ParamError{Msg: fmt.Sprintf(text, holder)}, errors.New(textStopBackupHead), true
}
