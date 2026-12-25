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
//
// Lock order (ruling R235, binding): muatBukaMu, promoteMu, channelMu
// (Driver.channelMu), replUserMu, the unlock sign or lift lock, the flock,
// Pins.mu. muatBukaMu is never taken while promoteMu is held: lockLoadOpen
// is called only at the top of a command handler (and never from
// ConfigureReplication, repoint or a promote path), and the paths that
// need promoteMu (configureMayLift, openMasterWrites, settleLoadedMarker,
// releaseHold) take it inside the muatBukaMu scope. A new caller of
// lockLoadOpen must hold nothing of the others first.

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
	// Applies: the server is one the release rule (5.2b) covers; only
	// lockBeforeRelease sets it.
	Applies bool
	// Refresh are the armed nonces whose armedAt mysql.restart rewrites
	// after a restart Rule R did not cover (ruling R284 1.5).
	Refresh []string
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
	// globalsLoad is persisted_globals_load; files and filesErr are the
	// option-file readings the decision used.
	globalsLoad bool
	files       []flagValues
	filesErr    error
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
	files, filesErr := d.optionFileFlagsErr(ctx, h, d.now())
	f.globalsLoad, f.files, f.filesErr = load != 0, files, filesErr
	f.boots = bootsLocked(load != 0, persisted, files)
	loose := persisted
	if load != 0 && loose.ReadOnly == "OFF" && loose.SuperReadOnly == "ON" && !loose.superFirst {
		loose.ReadOnly = "ON"
	}
	f.bootsLoose = bootsLocked(load != 0, loose, files)
	return f, nil
}

// loadRefusal is why the rule could not make a server read-only, before a
// command words it: P430 (lockBeforeLoad) and P432 (lockBeforeRelease)
// share the causes, the state sentences and the exits.
type loadRefusal struct {
	cause, state string
	// readOnly: state says the server is read-only now, so a role
	// sentence follows it.
	readOnly bool
	exit     string
	// unread: the cause is textLoadCauseUnread (P472 may replace exit).
	unread bool
}

// lockCore is steps 1 and 2 of the load rule (5.2a) and the second reading
// of step 3, called with muatBukaMu held and the role checked. It sends
// nothing when the server is read-only now and after a restart (restartOnly:
// when it starts read-only, whatever it is now: MySQL is about to be
// stopped); otherwise it locks it (through the bounded LockWrites, never
// under another lift) and judges the result by a second reading. A nil
// refusal means the server is locked as asked; the result says whether the
// agent changed it.
func (d *Driver) lockCore(ctx context.Context, h Host, cmd, role string, restartOnly bool, why string) (loadLockResult, *loadRefusal) {
	var res loadLockResult
	unreadable := func(err error) *loadRefusal {
		return &loadRefusal{cause: fmt.Sprintf(textLoadCauseUnread, err), state: fmt.Sprintf(textLoadStateUnread, err), exit: textLoadExitUnread, unread: true}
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
	// A quarantined server read writable here was writable since the copy
	// its settle relies on: the lock below (or MySQL's restart) does not
	// undo what that let in, so the settle must keep the quarantine (T7).
	// Both flags ON notes nothing.
	if role == roleQuarantined && !before.lockedNow() {
		d.noteWritableAfterLoad()
	}
	if before.boots && (restartOnly || before.lockedNow()) {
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
		return res, &loadRefusal{cause: textLoadCauseOther, state: state, readOnly: ro, exit: textLoadExitOther}
	}
	_, lockErr := d.lockWritesOn(ctx, db, waitLockWrites)
	after, err := d.readLoadFlags(ctx, h, db)
	if err != nil {
		return res, unreadable(err)
	}
	res = loadLockResult{Changed: true, FlagsBefore: [2]bool{before.ro, before.sro}, StoredOnly: before.lockedNow()}
	if lockErr != nil || !after.lockedNow() || !after.boots {
		state, ro := stateOf(after)
		if lockErr == nil && !after.lockedNow() {
			lockErr = errors.New("MySQL tidak menyalakan read_only dan super_read_only")
		}
		switch {
		case lockErr != nil:
			return res, &loadRefusal{cause: fmt.Sprintf(textLoadCauseLock, lockErr), state: state, readOnly: ro, exit: textLoadExitLock}
		case after.filesErr != nil:
			// The option files cannot be read: what a restart does is not
			// known, which is the unread form.
			return res, unreadable(after.filesErr)
		case !after.globalsLoad && readOnlyOnly(after.files):
			return res, &loadRefusal{cause: textLoadCauseSuperMissing, state: state, readOnly: ro, exit: textLoadExitSuperMissing}
		}
		exit := textLoadExitNotROReplica
		if role == roleUnassigned || role == "" {
			exit = textLoadExitNotROUnassigned
		}
		return res, &loadRefusal{cause: textLoadCauseNotRO, state: state, readOnly: ro, exit: exit}
	}
	if res.StoredOnly {
		res.Warning = textLoadStoredLocked(cmd)
	} else {
		// The clause follows the cause (ruling R284 section 5).
		res.Warning = textLoadLocked(cmd, before.ro, before.sro, !before.boots, why)
	}
	loadHook("locked")
	return res, nil
}

// lockBeforeLoad is steps 1 to 4 of the load rule for cmd, called with
// muatBukaMu held and the role checked. It sends nothing when the server
// is read-only now and after a restart; otherwise it locks it and judges
// the result by a second reading. A nil error means the server is locked
// now and after a restart; the result says whether the agent changed it.
// A refusal is P430.
func (d *Driver) lockBeforeLoad(ctx context.Context, h Host, cmd string) (loadLockResult, error) {
	if d.pins == nil {
		return loadLockResult{}, nil
	}
	role := d.pins.Role()
	res, ref := d.lockCore(ctx, h, cmd, role, false, textLoadLockedWhyReplica)
	if ref == nil {
		if res.Changed {
			d.log("mysql server locked read-only before a load", "cmd", cmd, "read_only_before", res.FlagsBefore[0],
				"super_read_only_before", res.FlagsBefore[1], "stored_only", res.StoredOnly)
		}
		return res, nil
	}
	sentence := loadRoleSentence(role, ref.readOnly)
	// An unassigned server with evidence of a former replica cannot be
	// opened from the panel (the open is refused): the sentence that
	// says so would be false (R238).
	if ref.readOnly && (role == roleUnassigned || role == "") && evidenceRefusal(ReadReplicaEvidence(ctx, h, d.pins)) != nil {
		sentence = textLoadRoleFormerReplica
	}
	return res, &commands.ParamError{Msg: textLoadRefused(cmd, ref.cause, ref.state, sentence, ref.exit)}
}

// readOnlyOnly: some option file turns read_only ON and none of the files
// that do turns super_read_only ON (P436's state).
func readOnlyOnly(files []flagValues) bool {
	for _, f := range files {
		if f.ReadOnly == "ON" && f.SuperReadOnly != "ON" {
			return true
		}
	}
	return false
}

func flagInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// textSourcePinFailedBefore is P435, not in the spec (R237): the source pin
// of mysql.configureReplication is written before the channel is
// configured, so its failure says nothing was configured. The first %s is
// textSourcePinLocked when the rule locked the server before the claim
// failed, else empty.
const (
	textSourcePinFailedBefore = "pin sumber gagal ditulis, replikasi tidak dikonfigurasi%s: %w"
	textSourcePinLocked       = "; server ini sudah dikunci baca-saja penuh oleh agent sebelum itu"
)

// P436, not in the spec (R236): persisted_globals_load is OFF and the option
// files turn read_only ON without super_read_only.
const (
	textLoadCauseSuperMissing = "persisted_globals_load OFF dan konfigurasi MySQL menyalakan read_only tetapi tidak super_read_only, jadi akun MySQL dengan hak SUPER bisa menulis di server ini sesudah MySQL dinyalakan ulang"
	textLoadExitSuperMissing  = "Tambahkan super_read_only=ON ke konfigurasi MySQL atau hapus persisted_globals_load=OFF dari konfigurasi MySQL, lalu restart MySQL dan ulangi langkah ini"
)

// The texts of spec section 9, P430 and P431.
const (
	textLoadStateRestart = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s), tetapi akan bisa ditulis sesudah dinyalakan ulang."
	textLoadStateNow     = "MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s)."
	textLoadStateOpen    = "MySQL di server ini tetap bisa ditulis (read_only=%s, super_read_only=%s)."
	textLoadStateUnread  = "Keadaan baca-saja MySQL di server ini tidak bisa dibaca (%v)."

	textLoadRoleReplica       = "Baca-saja adalah keadaan yang benar untuk peran server ini."
	textLoadRoleFormerReplica = "Baca-saja adalah keadaan yang benar untuk bekas replika; bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master."
	textLoadRoleUnassigned    = "Bila server ini memang melayani aplikasi dan bukan tujuan muat, buka lagi dari panel."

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

// The last clause of P431's first form on a replica; the clauses of the
// other causes are in restart_rule.go (ruling R284 section 5).
const textLoadLockedWhyReplica = "seperti seharusnya di replika"

// textLoadLocked is P431's first form with its last clause why.
func textLoadLocked(cmd string, roBefore, sroBefore, storedToo bool, why string) string {
	tail := ""
	if storedToo {
		tail = "; juga sesudah MySQL dinyalakan ulang"
	}
	return fmt.Sprintf("server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s%s). "+
		"Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, %s",
		cmd, flagWord(flagInt(roBefore)), flagWord(flagInt(sroBefore)), tail, why)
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
