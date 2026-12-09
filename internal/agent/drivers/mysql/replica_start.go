package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A promote candidate keeps its replication channel from the opening of
// writes until finishPromote removes it, and MySQL starts a configured
// channel every time it starts: a candidate whose MySQL restarts in that
// window (a host reboot, with or without the agent) would apply the old
// master's writes over its own. While a promote record is on file this
// server's MySQL therefore keeps skip_replica_start=ON persisted (SET
// PERSIST_ONLY), so MySQL itself leaves replication stopped when it
// starts; an explicit START REPLICA still runs it. The opening of writes
// is refused without it (P190); the guard puts it on every other record
// holder and removes it (RESET PERSIST) once the record is gone, on a
// pinned master only once MySQL reports no replication channel.
//
// Measured on MySQL 8.0.46 (TestReplicaStartOffRealMysqld): the value is
// stored under both names, skip_replica_start and skip_slave_start, and
// RESET PERSIST IF EXISTS skip_replica_start removes both; SET
// PERSIST_ONLY needs SYSTEM_VARIABLES_ADMIN and PERSIST_RO_VARIABLES_ADMIN
// (SUPER does not stand in, error 3630) and passes under read_only and
// super_read_only.

// ReplicaStartOffFile, in the pin directory (synced on write): this
// agent asked MySQL to persist skip_replica_start=ON.
const ReplicaStartOffFile = "replica-start-off"

// replicaStartOff is that file.
//
//	Preexisting: the value was already persisted ON before the agent
//	asked; the agent then never removes it. A persisted OFF is not ON.
//	RanAt, RanIO, RanSQL: the guard found replication running on a
//	writable holder and stopped it (rule 5). Written once per promote
//	record (a stop older than the record's At is replaced), gone with the
//	file. The resume prints P191 from them (ranThisPromote).
type replicaStartOff struct {
	At          time.Time
	Preexisting bool
	RanAt       time.Time
	RanIO       string
	RanSQL      string
}

type replicaStartOffJSON struct {
	At          string `json:"at"`
	Preexisting bool   `json:"preexisting,omitempty"`
	RanAt       string `json:"ran_at,omitempty"`
	RanIO       string `json:"ran_io,omitempty"`
	RanSQL      string `json:"ran_sql,omitempty"`
}

// writeReplicaStartOffFile writes the file's JSON; tests make it fail.
var writeReplicaStartOffFile = writeJSON

// writeReplicaStartOff writes the file (synced), replacing any.
func (p *Pins) writeReplicaStartOff(v replicaStartOff) error {
	j := replicaStartOffJSON{At: v.At.UTC().Format(time.RFC3339), Preexisting: v.Preexisting,
		RanIO: v.RanIO, RanSQL: v.RanSQL}
	if !v.RanAt.IsZero() {
		j.RanAt = v.RanAt.UTC().Format(time.RFC3339)
	}
	return writeReplicaStartOffFile(p.path(ReplicaStartOffFile), j)
}

// readReplicaStartOff reads the file; ok is false when there is none.
func (p *Pins) readReplicaStartOff() (replicaStartOff, bool, error) {
	var j replicaStartOffJSON
	ok, err := readJSON(p.path(ReplicaStartOffFile), &j)
	if err != nil || !ok {
		return replicaStartOff{}, false, err
	}
	v := replicaStartOff{Preexisting: j.Preexisting, RanIO: j.RanIO, RanSQL: j.RanSQL}
	if v.At, err = time.Parse(time.RFC3339, j.At); err != nil {
		return replicaStartOff{}, false, fmt.Errorf("%s tidak valid: %v", p.path(ReplicaStartOffFile), err)
	}
	if j.RanAt != "" {
		if v.RanAt, err = time.Parse(time.RFC3339, j.RanAt); err != nil {
			return replicaStartOff{}, false, fmt.Errorf("%s tidak valid: %v", p.path(ReplicaStartOffFile), err)
		}
	}
	return v, true, nil
}

// removeReplicaStartOff removes the file; none is not an error.
func (p *Pins) removeReplicaStartOff() error {
	if err := os.Remove(p.path(ReplicaStartOffFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("hapus %s: %w", p.path(ReplicaStartOffFile), err)
	}
	if err := syncDir(p.dir); err != nil {
		return fmt.Errorf("hapus %s: %w", p.path(ReplicaStartOffFile), err)
	}
	return nil
}

// replicaStartOffWanted: a promote record or a hold record is on file,
// or either cannot be read (D3 rule 10: a held server does not run
// replication by itself when MySQL starts, also while the agent is down).
func (p *Pins) replicaStartOffWanted() bool {
	if _, ok, err := p.ReadPromoting(); ok || err != nil {
		return true
	}
	_, ok, err := p.ReadHold()
	return ok || err != nil
}

// replicaStartOffWanted is Pins.replicaStartOffWanted, or a hold this
// agent could not write (pendingHold, hold_release.go).
func (d *Driver) replicaStartOffWanted() bool {
	return d.pendingHold.Load() != nil || d.pins.replicaStartOffWanted()
}

// replicaStartMySQL is what the guard sends to MySQL; tests replace it.
type replicaStartMySQL struct {
	// storedOn reports whether skip_replica_start (or its old name
	// skip_slave_start) is persisted ON.
	storedOn func(ctx context.Context, db *sql.DB) (bool, error)
	// exec sends one statement.
	exec func(ctx context.Context, db *sql.DB, q string) error
	// globalsLoad is @@global.persisted_globals_load.
	globalsLoad func(ctx context.Context, db *sql.DB) (bool, error)
	// status is the replication channel, nil when none is configured.
	status func(ctx context.Context, db *sql.DB) (*proto.ReplicaStatus, error)
	// readOnly is @@global.read_only.
	readOnly func(ctx context.Context, db *sql.DB) (bool, error)
	// flags is @@global.read_only and @@global.super_read_only, read in
	// one statement (the hold the guard finds, hold.go).
	flags func(ctx context.Context, db *sql.DB) (ro, sro bool, err error)
}

const (
	persistSkipStmt = "SET PERSIST_ONLY skip_replica_start = ON"
	resetSkipStmt   = "RESET PERSIST IF EXISTS skip_replica_start"
)

var replicaStartDB = replicaStartMySQL{
	storedOn: func(ctx context.Context, db *sql.DB) (bool, error) {
		var n int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM performance_schema.persisted_variables
			WHERE VARIABLE_NAME IN ('skip_replica_start', 'skip_slave_start') AND UPPER(VARIABLE_VALUE) IN ('ON', '1')`).Scan(&n)
		return n > 0, err
	},
	exec: func(ctx context.Context, db *sql.DB, q string) error {
		_, err := db.ExecContext(ctx, q)
		return err
	},
	globalsLoad: func(ctx context.Context, db *sql.DB) (bool, error) {
		var on bool
		err := db.QueryRowContext(ctx, "SELECT @@global.persisted_globals_load").Scan(&on)
		return on, err
	},
	status: replicaStatus,
	readOnly: func(ctx context.Context, db *sql.DB) (bool, error) {
		var on bool
		err := db.QueryRowContext(ctx, "SELECT @@global.read_only").Scan(&on)
		return on, err
	},
	flags: func(ctx context.Context, db *sql.DB) (ro, sro bool, err error) {
		err = db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
		return ro, sro, err
	},
}

// P190 (not in the design) refuses the opening of writes when the value
// cannot be persisted: the head carries the cause; the whole text adds
// what to do about each cause. The root session is lockedGrantSession's.
const textReplicaStartOffHead = "pengaman agar replikasi server ini tidak berjalan sendiri saat MySQL dinyalakan ulang " +
	"(skip_replica_start) tidak bisa dipasang: %s; tulis belum dibuka"

var textReplicaStartOffTail = ". Jalankan promote lagi. Bila tetap gagal, sebabnya diperbaiki di server ini, bukan dari panel. " +
	"Bila sebabnya hak akses yang kurang (MySQL menjawab \"Access denied\"): akun MySQL yang dipakai agent butuh hak " +
	"SYSTEM_VARIABLES_ADMIN dan PERSIST_RO_VARIABLES_ADMIN; pernyataan GRANT untuk hak yang dilaporkan kurang, dengan nama " +
	"akunnya, ada di halaman server ini di panel (klik Segarkan dulu). Pada server yang terkunci baca-saja, administrator " +
	"MySQL menjalankan GRANT itu di server ini sebagai root MySQL, dalam satu sesi dan tanpa masuk log biner: " +
	lockedGrantSessionText + ". " + lockedGrantHalfway + ". Bila " +
	"sebabnya persisted_globals_load=OFF: hapus pengaturan itu dari konfigurasi MySQL server ini, lalu restart MySQL di " +
	"server ini. Sesudah itu jalankan promote lagi"

// The seven causes of P190's %s. causeFileUnread and causeGlobalsUnread
// (P212, P213) were added in D0c's fix round 1.
const (
	causeFileUnwritten = "berkas pengaman tidak bisa ditulis: %v"
	causeFileUnread    = "berkas pengaman tidak bisa dibaca: %v"
	causeGlobalsUnread = "persisted_globals_load tidak bisa dibaca: %v"
	causeSetRefused    = "SET PERSIST_ONLY skip_replica_start: %v"
	causeUnread        = "nilai tersimpan tidak bisa dibaca: %v"
	causeNotStored     = "skip_replica_start tidak terbaca tersimpan ON sesudah dipasang"
	causeGlobalsOff    = "persisted_globals_load=OFF, jadi MySQL server ini mengabaikan nilai tersimpan saat menyala"
)

// replicaStartOffError is a failed ensureReplicaStartOff: cause is one of
// the seven causes.
type replicaStartOffError struct{ cause string }

func (e *replicaStartOffError) Error() string { return e.cause }

// replicaStartOffRefusal is P190's head and whole text for err.
func replicaStartOffRefusal(err error) (head, full string) {
	head = fmt.Sprintf(textReplicaStartOffHead, err.Error())
	return head, head + textReplicaStartOffTail
}

// ensureReplicaStartOff makes MySQL's next start leave replication
// stopped. It keeps no answer in memory: every call reads what MySQL
// has persisted. Persisted ON with the file there: nothing is sent.
// Persisted ON without the file: the file is written with Preexisting.
// Otherwise: the file, then SET PERSIST_ONLY skip_replica_start = ON,
// then the value read back as persisted ON. Last, in every case,
// persisted_globals_load must read ON. A file that cannot be read is
// not replaced (it may hold Preexisting or the guard's record):
// causeFileUnread; guardReplicaStart logs its repair. An error is a *replicaStartOffError.
// inJob false (the guard): under the mutex it does nothing when a
// promote request is pending or replicaStartOffWanted is false.
func (d *Driver) ensureReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error {
	d.replicaStartMu.Lock()
	defer d.replicaStartMu.Unlock()
	if !inJob && (d.PromoteRequestPending() || !d.replicaStartOffWanted()) {
		return nil
	}
	fail := func(format string, args ...any) error {
		return &replicaStartOffError{cause: fmt.Sprintf(format, args...)}
	}
	on, err := replicaStartDB.storedOn(ctx, db)
	if err != nil {
		return fail(causeUnread, err)
	}
	f, have, err := d.pins.readReplicaStartOff()
	if err != nil {
		return fail(causeFileUnread, err)
	}
	switch {
	case on && have:
	case on:
		if err := d.pins.writeReplicaStartOff(replicaStartOff{At: d.now(), Preexisting: true}); err != nil {
			return fail(causeFileUnwritten, err)
		}
	default:
		// A file kept from earlier keeps its record of the guard's stop;
		// Preexisting no longer holds once the agent persists the value.
		if !have || f.Preexisting {
			f.Preexisting = false
			if !have {
				f.At = d.now()
			}
			if err := d.pins.writeReplicaStartOff(f); err != nil {
				return fail(causeFileUnwritten, err)
			}
		}
		if err := replicaStartDB.exec(ctx, db, persistSkipStmt); err != nil {
			return fail(causeSetRefused, err)
		}
		on, err := replicaStartDB.storedOn(ctx, db)
		if err != nil {
			return fail(causeUnread, err)
		}
		if !on {
			return fail(causeNotStored)
		}
	}
	load, err := replicaStartDB.globalsLoad(ctx, db)
	if err != nil {
		return fail(causeGlobalsUnread, err)
	}
	if !load {
		return fail(causeGlobalsOff)
	}
	return nil
}

// releaseReplicaStartOff undoes it: RESET PERSIST IF EXISTS
// skip_replica_start (not when Preexisting), read back as no longer
// persisted ON under either name, then removes the file. Without the
// file it does nothing. Under the mutex it does nothing while
// replicaStartOffWanted is true; with inJob false (the guard) also while
// a promote request is pending; on a pinned master also while MySQL
// reports a replication channel (rule 4a). A file or pins that cannot be
// read release nothing.
func (d *Driver) releaseReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error {
	d.replicaStartMu.Lock()
	defer d.replicaStartMu.Unlock()
	if d.replicaStartOffWanted() || (!inJob && d.PromoteRequestPending()) {
		return nil
	}
	f, have, err := d.pins.readReplicaStartOff()
	if err != nil || !have {
		return err
	}
	role, err := d.pins.roleErr()
	if err != nil {
		return err
	}
	if role == roleMaster {
		rs, err := replicaStartDB.status(ctx, db)
		if err != nil {
			return fmt.Errorf("baca status replika: %w", err)
		}
		if rs != nil {
			// Root's set-role master on an opened candidate leaves its
			// channel: a MySQL start would run it towards the old master.
			d.warnLimited("skip_replica_start kept on this master: a replication channel is still configured",
				"source_host", rs.SourceHost, "source_port", rs.SourcePort)
			return nil
		}
	}
	if !f.Preexisting {
		if err := replicaStartDB.exec(ctx, db, resetSkipStmt); err != nil {
			return fmt.Errorf("%s: %w", resetSkipStmt, err)
		}
		on, err := replicaStartDB.storedOn(ctx, db)
		if err != nil {
			return fmt.Errorf("baca nilai tersimpan skip_replica_start: %w", err)
		}
		if on {
			return fmt.Errorf("skip_replica_start masih tersimpan ON sesudah %s", resetSkipStmt)
		}
	}
	return d.pins.removeReplicaStartOff()
}

// guardReplicaStart is the guard round's part (rules 4 and 5); the
// caller holds promoteMu. A server with no promote record and no file
// costs two file reads; MySQL is opened only otherwise, and a MySQL that
// does not answer changes nothing.
func (d *Driver) guardReplicaStart(ctx context.Context, h Host) {
	if d.pins == nil || d.PromoteRequestPending() {
		return
	}
	wanted := d.replicaStartOffWanted()
	_, have, ferr := d.pins.readReplicaStartOff()
	if !wanted && !have && ferr == nil {
		return
	}
	db, err := h.Open(ctx)
	if err != nil {
		return
	}
	defer db.Close()
	if ferr != nil {
		// Never replaced blindly: it may hold Preexisting or a recorded
		// stop. Measured on MySQL 8.0 (D0c fix round 1): the RESET is
		// accepted from root on a replica locked read-only; with the file
		// gone and no record the next MySQL start runs replication; with
		// a record ensureReplicaStartOff writes the file and SETs again.
		d.errorLimited(textReplicaStartOffUnreadLog, "file", d.pins.path(ReplicaStartOffFile),
			"promote_record", wanted, "err", ferr)
	} else if wanted {
		if err := d.ensureReplicaStartOff(ctx, db, false); err != nil {
			d.errorLimited("skip_replica_start could not be persisted on a server holding a promote record; retried next round",
				"err", err)
		}
	} else {
		guardRaceHook("before-release")
		if err := d.releaseReplicaStartOff(ctx, db, false); err != nil {
			d.warnLimited("skip_replica_start could not be released; retried next round", "err", err)
		}
	}
	d.guardStopReplication(ctx, db)
}

// textReplicaStartOffUnreadLog is the guard's log line, with the repair,
// for a replica-start-off file that cannot be read.
const textReplicaStartOffUnreadLog = "replica-start-off cannot be read; skip_replica_start is left as it is. " +
	"Repair as root: in MySQL run RESET PERSIST IF EXISTS skip_replica_start, then remove the file; while a promote " +
	"record is on file the agent persists skip_replica_start again at its next round"

// guardStopReplication is rule 5, the second net: a replica or
// unassigned server holding a promote record, writable (read_only OFF),
// with replication running and no promote request was opened by a
// promote and started replication by itself (no lawful command starts it
// there). Replication is stopped and the stop recorded once in
// ReplicaStartOffFile, so that the promote's resume prints P191.
func (d *Driver) guardStopReplication(ctx context.Context, db *sql.DB) {
	if d.PromoteRequestPending() {
		return
	}
	if role, err := d.pins.roleErr(); err != nil || (role != roleReplica && role != roleUnassigned) {
		return
	}
	m, ok, err := d.pins.ReadPromoting()
	if err != nil || !ok {
		return
	}
	ro, err := replicaStartDB.readOnly(ctx, db)
	if err != nil || ro {
		return
	}
	rs, err := replicaStartDB.status(ctx, db)
	if err != nil || rs == nil || (rs.IORunning == "No" && rs.SQLRunning == "No") {
		return
	}
	if err := replicaStartDB.exec(ctx, db, "STOP REPLICA"); err != nil {
		d.errorLimited("replication runs on a writable server holding a promote record; STOP REPLICA failed",
			"io", rs.IORunning, "sql", rs.SQLRunning, "err", err)
		return
	}
	d.errorLimited("replication was running on a writable server holding a promote record (started by a MySQL restart); stopped",
		"io", rs.IORunning, "sql", rs.SQLRunning)
	d.replicaStartMu.Lock()
	defer d.replicaStartMu.Unlock()
	f, have, err := d.pins.readReplicaStartOff()
	if err != nil || !have || ranThisPromote(f, m.At) {
		return
	}
	f.RanAt, f.RanIO, f.RanSQL = d.now(), rs.IORunning, rs.SQLRunning
	if err := d.pins.writeReplicaStartOff(f); err != nil {
		d.errorLimited("the stop of replication could not be recorded; only this log keeps it", "err", err)
	}
}

// ranThisPromote: f records a stop of replication made while the promote
// record written at markerAt was on file. A stop recorded before it (a
// file kept from an earlier record whose release failed) belongs to an
// earlier promote: it is neither printed nor kept in place of a new one.
func ranThisPromote(f replicaStartOff, markerAt time.Time) bool {
	return !f.RanAt.IsZero() && !f.RanAt.Before(markerAt)
}

// errorLimited is warnLimited at the error level.
func (d *Driver) errorLimited(msg string, args ...any) {
	now := time.Now()
	d.warnMu.Lock()
	last, seen := d.warnAt[msg]
	if seen && now.Sub(last) < warnEvery {
		d.warnMu.Unlock()
		return
	}
	if d.warnAt == nil {
		d.warnAt = map[string]time.Time{}
	}
	d.warnAt[msg] = now
	d.warnMu.Unlock()
	if d.Logger != nil {
		d.Logger.Error(msg, args...)
	}
}

// textReplicationRanAgain (P191, not in the design): replication of this
// candidate was found running in the middle of the promote and stopped:
// the IO and SQL states, when (RFC 3339, UTC), the old master.
const textReplicationRanAgain = "replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO: %s, SQL: %s, pada %s), " +
	"biasanya karena MySQL dinyalakan ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan yang masuk ke " +
	"master lama %s sesudah promote ini dimulai. Promote diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta " +
	"administrator MySQL membandingkan isinya dengan master lama itu"

// resumeReplicaStartOff is rule 3, run by the resume after checkResume let
// a writable server through: the value is made sure of without failing
// anything (writes are open; finishing the promote removes the channel),
// and P191 is logged once when the guard recorded a stop of replication
// (its states and time, the earlier) or checkResume stopped it now
// (ranIO, ranSQL not empty). m is the promote record being resumed: a
// stop recorded before m.At is not this promote's (ranThisPromote).
func (d *Driver) resumeReplicaStartOff(ctx context.Context, j *jobs.Job, db *sql.DB, m Promoting, ranIO, ranSQL string) {
	if err := d.ensureReplicaStartOff(ctx, db, true); err != nil {
		d.warn("promote resume: skip_replica_start could not be persisted", "err", err)
	}
	at := time.Time{}
	if ranIO != "" || ranSQL != "" {
		at = d.now()
	}
	if f, ok, err := d.pins.readReplicaStartOff(); err == nil && ok && ranThisPromote(f, m.At) {
		at, ranIO, ranSQL = f.RanAt, f.RanIO, f.RanSQL
	}
	if !at.IsZero() {
		j.Logf("warn", textReplicationRanAgain, ranIO, ranSQL, at.UTC().Format(time.RFC3339), m.OldSource)
	}
}

// releaseAfterPromote is rule 6: the direct release once the promote
// record is gone (finishPromote, or a restore that started replication
// again); an error is only logged, the guard tries again.
func (d *Driver) releaseAfterPromote(ctx context.Context, db *sql.DB) {
	if err := d.releaseReplicaStartOff(ctx, db, true); err != nil {
		d.warn("skip_replica_start not released after the promote record ended; the guard retries", "err", err)
	}
}
