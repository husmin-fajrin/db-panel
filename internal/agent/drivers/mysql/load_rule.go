package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// The load rule (spec 5.2a, R223). On a server that is not a master, the
// five commands that load it from a source (mysql.configureReplication,
// mysql.startReplica, mysql.startUntil, mysql.dumpFrom, mysql.cloneFrom)
// lock the server read-only themselves before they send anything, instead
// of trusting that it was locked: "open it first, then load it" would end
// with a writable second copy of the master's data. An honest flow finds
// the server locked already and sends nothing.
//
// muatBukaMu (Driver) orders the load rule against the two openers
// (mysql.setReadOnly to off, mysql.configure to master): whichever got it
// first is finished, claim of evidence included, before the other looks.
// Lock order: muatBukaMu, promoteMu, the lift lock, Pins.mu. The spec's
// text names promoteMu first; the code already took promoteMu inside the
// opener's and the dump job's scopes, so the one order that cannot
// deadlock is this one, and the held-server branch of mysql.startReplica
// follows it (report of Task 3d).

// loadHook is called by the load rule at the named stages; tests replace
// it to place an opener or an agent's death at an exact point.
//
//	"locked"  the server is locked (or was), the claim is not made yet
var loadHook = func(stage string) {}

// loadLockResult is what lockBeforeLoad did.
type loadLockResult struct {
	// Changed: the agent sent the lock.
	Changed bool
	// FlagsBefore are read_only and super_read_only as they were.
	FlagsBefore [2]bool
	// StoredOnly: both flags were ON already; only the stored values
	// changed.
	StoredOnly bool
	// Warning is P431, "" when nothing changed.
	Warning string
}

// lockLoadOpen takes muatBukaMu, giving up when ctx ends. The caller
// calls unlock once or more (later calls do nothing).
func (d *Driver) lockLoadOpen(ctx context.Context) (unlock func(), err error) {
	var once sync.Once
	release := func() { once.Do(d.muatBukaMu.Unlock) }
	if d.muatBukaMu.TryLock() {
		return release, nil
	}
	got := make(chan struct{})
	go func() {
		d.muatBukaMu.Lock()
		close(got)
	}()
	select {
	case <-got:
		return release, nil
	case <-ctx.Done():
		go func() {
			<-got
			d.muatBukaMu.Unlock()
		}()
		return nil, ctx.Err()
	}
}

// loadFlags is the read-only state of a server as the load rule judges it.
type loadFlags struct {
	ro, sro bool
	// boots: MySQL starts with both flags ON (bootsLocked).
	boots bool
	// bootsLoose is boots with restartReadOnly's reading of a stored
	// read_only=OFF beside super_read_only=ON whose order is not known
	// (both ON). It only words a refusal; the decision to send the lock
	// never leans on it.
	bootsLoose bool
}

func (f loadFlags) lockedNow() bool { return NoWrites(f.ro, f.sro) }

// bootsLocked reports whether MySQL starts with read_only and
// super_read_only both ON, given the stored values (read when
// persisted_globals_load is ON) over every option file reading
// (optionFileFlags). It is stricter than restartReadOnly, which answers
// true when either flag starts ON: the load rule needs both. A stored
// read_only=OFF after a stored super_read_only=ON starts both OFF, and
// when the order is not known the answer is false (the lock stores both,
// so a wrong "not locked" only costs two statements).
func bootsLocked(globalsLoad bool, persisted flagValues, files []flagValues) bool {
	if len(files) == 0 {
		files = []flagValues{{}}
	}
	for _, of := range files {
		ro, sro := of.ReadOnly, of.SuperReadOnly
		if sro == "ON" {
			ro = "ON"
		}
		if globalsLoad {
			if persisted.SuperReadOnly != "" {
				sro = persisted.SuperReadOnly
				if sro == "ON" {
					ro = "ON"
				}
			}
			if persisted.ReadOnly != "" {
				ro = persisted.ReadOnly
			}
		}
		if ro != "ON" || sro != "ON" {
			return false
		}
	}
	return true
}

// readLoadFlags reads the flags now and after a restart.
func (d *Driver) readLoadFlags(ctx context.Context, h Host, db *sql.DB) (loadFlags, error) {
	var f loadFlags
	var ro, sro int64
	if err := db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return f, err
	}
	f.ro, f.sro = ro != 0, sro != 0
	var load int64
	if err := db.QueryRowContext(ctx, "SELECT @@global.persisted_globals_load").Scan(&load); err != nil {
		return f, err
	}
	var persisted flagValues
	if load != 0 {
		var err error
		if persisted, err = readPersistedFlags(ctx, db); err != nil {
			return f, err
		}
		storedOrder(ctx, db, &persisted)
	}
	files := d.optionFileFlags(ctx, h, d.now())
	f.boots = bootsLocked(load != 0, persisted, files)
	loose := persisted
	if load != 0 && loose.ReadOnly == "OFF" && loose.SuperReadOnly == "ON" && !loose.superFirst {
		loose.ReadOnly = "ON"
	}
	f.bootsLoose = bootsLocked(load != 0, loose, files)
	return f, nil
}

// lockBeforeLoad is steps 1 to 4 of the load rule for cmd, called with
// muatBukaMu held and the role checked. It sends nothing when the server
// is read-only now and after a restart; otherwise it locks it (through
// the bounded LockWrites, never under another lift) and judges the result
// by a second reading. A nil error means the server is locked now and
// after a restart; the result says whether the agent changed it.
func (d *Driver) lockBeforeLoad(ctx context.Context, h Host, cmd string) (loadLockResult, error) {
	var res loadLockResult
	if d.pins == nil {
		return res, nil
	}
	role := d.pins.Role()
	refuse := func(cause, state string, withRole bool, exit string) error {
		return &commands.ParamError{Msg: textLoadRefused(cmd, cause, state, loadRoleSentence(role, withRole), exit)}
	}
	unreadable := func(err error) error {
		return refuse(fmt.Sprintf(textLoadCauseUnread, err), fmt.Sprintf(textLoadStateUnread, err), false, textLoadExitUnread)
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, unreadable(err)
	}
	defer db.Close()

	before, err := d.readLoadFlags(ctx, h, db)
	if err != nil {
		return res, unreadable(err)
	}
	if before.lockedNow() && before.boots {
		loadHook("locked")
		return res, nil
	}
	stateOf := func(f loadFlags) (state string, readOnly bool) {
		switch {
		case !f.lockedNow():
			return fmt.Sprintf(textLoadStateOpen, flagWord(flagInt(f.ro)), flagWord(flagInt(f.sro))), false
		case f.boots || f.bootsLoose:
			return fmt.Sprintf(textLoadStateNow, flagWord(flagInt(f.ro)), flagWord(flagInt(f.sro))), true
		}
		return fmt.Sprintf(textLoadStateRestart, flagWord(flagInt(f.ro)), flagWord(flagInt(f.sro))), true
	}
	// Another lift (a job's, a root command's, the guard's) means the
	// flags are lifted on purpose: lock nothing under it.
	release, free, openErr := d.liftGate().tryGuard()
	if openErr != nil {
		return res, unreadable(openErr)
	}
	defer release()
	if !free {
		state, ro := stateOf(before)
		return res, refuse(textLoadCauseOther, state, ro, textLoadExitOther)
	}
	_, lockErr := d.lockWritesOn(ctx, db, waitLockWrites)
	after, err := d.readLoadFlags(ctx, h, db)
	if err != nil {
		return res, unreadable(err)
	}
	res = loadLockResult{Changed: true, FlagsBefore: [2]bool{before.ro, before.sro}, StoredOnly: before.lockedNow()}
	if lockErr != nil || !after.lockedNow() || !after.boots {
		state, ro := stateOf(after)
		switch {
		case lockErr == nil && !after.lockedNow():
			lockErr = errors.New("MySQL tidak menyalakan read_only dan super_read_only")
			fallthrough
		case lockErr != nil:
			return res, refuse(fmt.Sprintf(textLoadCauseLock, lockErr), state, ro, textLoadExitLock)
		}
		exit := textLoadExitNotROReplica
		if role == roleUnassigned || role == "" {
			exit = textLoadExitNotROUnassigned
		}
		return res, refuse(textLoadCauseNotRO, state, ro, exit)
	}
	if res.StoredOnly {
		res.Warning = textLoadStoredLocked(cmd)
	} else {
		res.Warning = textLoadLocked(cmd, before.ro, before.sro, !before.boots)
	}
	loadHook("locked")
	return res, nil
}

func flagInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// textSourcePinFailedBefore is P434, not in the spec: the source pin of
// mysql.configureReplication is written before the channel is configured,
// so its failure now says nothing was configured.
const textSourcePinFailedBefore = "pin sumber gagal ditulis, replikasi tidak dikonfigurasi: %w"

// The texts of spec section 9, P430 and P431.
const (
	textLoadStateRestart = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s), tetapi akan bisa ditulis sesudah dinyalakan ulang."
	textLoadStateNow     = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s)."
	textLoadStateOpen    = "MySQL di server ini tetap bisa ditulis (read_only=%s, super_read_only=%s)."
	textLoadStateUnread  = "Keadaan baca-saja MySQL di server ini tidak bisa dibaca (%v)."

	textLoadRoleReplica    = "Baca-saja adalah keadaan yang benar untuk peran server ini."
	textLoadRoleUnassigned = "Bila server ini memang melayani aplikasi dan bukan tujuan muat, buka lagi dari panel."

	textLoadCauseLock   = "penguncian gagal: %v"
	textLoadCauseNotRO  = "persisted_globals_load OFF dan konfigurasi MySQL tidak menyalakan read_only, jadi server ini akan bisa ditulis sesudah MySQL dinyalakan ulang"
	textLoadCauseUnread = "keadaan baca-saja tidak bisa dibaca: %v"
	textLoadCauseOther  = "pekerjaan atau perintah lain sedang membuka kunci baca-saja server ini"

	textLoadExitLock            = "Ulangi langkah ini dari panel. Bila ini berulang, kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"
	textLoadExitNotROUnassigned = "Jalankan Buat replika ke server ini dari panel (langkah itu menulis konfigurasi replika), " +
		"atau hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL; lalu ulangi langkah ini"
	textLoadExitNotROReplica = "Hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL, lalu ulangi langkah ini"
	textLoadExitUnread       = "Perbaiki berkas atau sebab yang disebut, lalu ulangi langkah ini"
	textLoadExitOther        = "Tunggu sampai pekerjaan atau perintah itu selesai, lalu ulangi langkah ini"
)

// loadRoleSentence is the sentence on what read-only means for role; ""
// when the state is not read-only (with is false).
func loadRoleSentence(role string, with bool) string {
	switch {
	case !with:
		return ""
	case role == roleReplica || role == roleQuarantined:
		return textLoadRoleReplica
	}
	return textLoadRoleUnassigned
}

// textLoadRefused is P430.
func textLoadRefused(cmd, cause, state, roleSentence, exit string) string {
	rest := exit
	if roleSentence != "" {
		rest = roleSentence + " " + exit
	}
	return fmt.Sprintf("perintah %s ditolak: server ini tidak bisa dipastikan baca-saja sebelum data dari server lain "+
		"dimuat atau direplikasi ke sini (%s). Data tidak dimuat. %s %s", cmd, cause, state, rest)
}

// textLoadLocked is P431's first form.
func textLoadLocked(cmd string, roBefore, sroBefore, storedToo bool) string {
	tail := ""
	if storedToo {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, seperti seharusnya di replika",
		cmd, flagWord(flagInt(roBefore)), flagWord(flagInt(sroBefore)), tail)
}

// textLoadStoredLocked is P431's second form.
func textLoadStoredLocked(cmd string) string {
	return fmt.Sprintf("nilai baca-saja yang tersimpan di server ini dikunci ON sebelum %s, "+
		"jadi server ini juga baca-saja sesudah MySQL dinyalakan ulang", cmd)
}

// lockedNow reports whether both flags read ON now (an error: unknown).
func (d *Driver) lockedNow(ctx context.Context, h Host) (bool, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var ro, sro int64
	if err := db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return false, err
	}
	return NoWrites(ro != 0, sro != 0), nil
}
