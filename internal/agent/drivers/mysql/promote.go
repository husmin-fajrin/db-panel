package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// mysql.promote (spec 5.1) makes this replica the master, as an agent
// job. It verifies the old master itself before it opens writes:
//
//  1. Writes already open (read_only off, AppsWrite): resumed at 6 only
//     when the promoting marker of an earlier run from the same old
//     master exists and is recent; replication a MySQL restart started
//     again is stopped first (STOP REPLICA), and a super_read_only still
//     on (a restart between the two statements of 5) is turned off by the
//     second statement of 5 first. Refused otherwise, never rolled back.
//  2. planned: the old master answers, is super_read_only and holds no
//     transaction this server lacks. emergency: three probes of the old
//     master, 10 s apart, all fail and the replica's receiver is not
//     connected; an old master that answers, read-only or not, refuses:
//     a live master is no emergency (a locked one is too: its guard may
//     open it again at the lock's deadline).
//  3. STOP REPLICA IO_THREAD, then apply the relay log (bounded: an
//     incomplete last transaction is given up and reported).
//  4. emergency: one more probe; an old master that answers now restores
//     the replica and refuses as in 2. planned: the lock has at least 2
//     minutes left (the seconds the panel gave, LockRemainingSec, less
//     what passed on this server's clock since the request came) and
//     the old master is still read-only with nothing this server lacks.
//  5. The promoting marker (synced, naming the connection of the next
//     statements), STOP REPLICA, then SET PERSIST read_only/super_read_only
//     OFF on that connection: the point of no return. A statement whose
//     outcome is unknown is settled before anything else (promote_open.go).
//  6. RESET REPLICA ALL, the replication account for its own replicas,
//     pin master, write the promotion record, remove the marker.
//
// A failure from 3 until read_only is off removes the marker and starts
// replication again; one after is only reported, and mysql.promote run
// again resumes at 6.

const (
	// promoteLockMargin is the least time left on the old master's lock
	// for a planned promotion to open writes.
	promoteLockMargin = 2 * time.Minute
	// emergencyProbes is how many probes of the old master must all fail.
	emergencyProbes = 3
	// markerMaxAge is how long a promoting marker allows a resume.
	markerMaxAge = time.Hour
)

// probeSpacing is the pause between two emergency probes; tests shorten
// it.
var probeSpacing = 10 * time.Second

var (
	// relayWaitSec is the WAIT_FOR_EXECUTED_GTID_SET timeout, the bound
	// of step 3; tests shorten it.
	relayWaitSec = 600
	// relayStall is how long gtid_executed must stay unchanged, with
	// the applier idle, before step 3 gives up the rest.
	relayStall = 60 * time.Second
	// relayLogEvery is how often applying the relay log is checked and
	// reported.
	relayLogEvery = 5 * time.Second
)

// textPromotedUnsynced is P769: the promote is finished, but writing the
// master pin or removing the old lock or pins is not surely on disk; %w is
// why, last so that a cut line loses only that. Ulangi is answered from the
// promotion record; once that button is gone, root's set-role master is what
// puts back a replica pin that returned. The only quotes are the button's
// label, which the panel does not censor.
const textPromotedUnsynced = "server ini sudah master dan bisa ditulis, tetapi penulisan pin baru atau penghapusan kunci atau pin lama " +
	"belum tentu tersimpan ke disk. Periksa disk server ini. Bila listrik padam, kunci atau pin lama bisa muncul lagi " +
	"dan server ini bisa menjadi baca-saja. Tekan tombol \"Ulangi dari tahap ini\" untuk menyelesaikan promote; bila kunci lama " +
	"muncul lagi, jalankan sudo dbpanel agent unlock-master di server ini. Bila tombol itu sudah tidak ada, pin replica lama " +
	"muncul lagi, dan sesudahnya tidak ada server lain yang dijadikan master, jalankan sudo dbpanel agent set-role master di " +
	"server ini. Sebab: %w"

// errRelayWaitTimeout is WAIT_FOR_EXECUTED_GTID_SET returning 1.
var errRelayWaitTimeout = errors.New("WAIT_FOR_EXECUTED_GTID_SET habis waktu")

func (d *Driver) registerPromoteJob(reg *commands.Registry) {
	d.trackPromoteRequests(reg)
	reg.Register("mysql.promote", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.PromoteParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validatePromote(&p); err != nil {
			return nil, err
		}
		if d.pins == nil {
			return nil, &commands.ParamError{Msg: "agent ini tidak punya pin peran; promote ditolak"}
		}
		if d.Jobs == nil {
			return nil, errors.New("agent tidak bisa menjalankan pekerjaan latar")
		}
		// The candidate side (ruling R284 3.4): a note, or an armed entry
		// with no lock file, refuses before anything is sent: P466 after a
		// durable note, P471 or P476 otherwise. The marker is not read.
		if err := d.refuseArmedOpen(ctx, nil); err != nil {
			return nil, err
		}
		old := peerKey(p.OldSource)
		// Already promoted by this promotion: answered from its record.
		if pr, ok, err := d.promotedSince(p); err != nil {
			return nil, err
		} else if ok {
			h, err := d.host()
			if err != nil {
				return nil, err
			}
			if err := d.checkCA(p.OldSource.SSLCA); err != nil {
				return nil, err
			}
			id, err := d.startPromoteJob(func(j *jobs.Job) (any, error) {
				res := proto.PromoteResult{GTIDExecuted: pr.GTIDExecuted, Mode: pr.Mode, Resumed: true}
				db, err := openAdmin(j.Context(), h)
				if err != nil {
					return nil, err
				}
				defer db.Close()
				// The flags are read on the same connection: P328 may say
				// "bisa ditulis" only for a server that is (P365 otherwise).
				var readOnly, superReadOnly bool
				if err := db.QueryRowContext(j.Context(), "SELECT @@global.server_uuid, @@global.read_only, @@global.super_read_only").Scan(&res.ServerUUID, &readOnly, &superReadOnly); err != nil {
					return nil, fmt.Errorf("baca server_uuid: %w", err)
				}
				// A promote record left by an end between the pin and the
				// clear (or a list that could not be read) is cleared now,
				// when it belongs to the promotion answered here.
				left, err := d.clearForPromoted(context.WithoutCancel(j.Context()), p, pr, res.ServerUUID, !readOnly && !superReadOnly)
				if err != nil {
					return nil, err
				}
				if left != "" {
					if strings.EqualFold(left, old) {
						j.Logf("warn", textPromoteRecordNewer, old)
					} else {
						j.Logf("warn", "catatan promote di server ini menyebut master lama %s, bukan %s; catatan itu dan catatan tahan dibiarkan",
							left, old)
					}
				}
				j.Logf("info", "server ini sudah dipromosikan dari %s pada %s; tidak ada yang diulang",
					old, pr.At.UTC().Format(time.RFC3339))
				return res, nil
			})
			if err != nil {
				return nil, err
			}
			d.log("mysql promote already done", "job", id, "old_source", old, "at", pr.At)
			return proto.StartedJob{JobID: id}, nil
		}
		if err := d.allow("mysql.promote", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.checkCA(p.OldSource.SSLCA); err != nil {
			return nil, err
		}
		// A replica rebuilt from a quarantine may still carry its start
		// lock: a master must never start read-only through it.
		if err := d.releaseForPromote(ctx, h); err != nil {
			return nil, &commands.ParamError{Msg: "server ini masih membawa kunci start dari karantina dan kunci itu tidak bisa dilepas: " +
				err.Error() + "; promote ditolak"}
		}
		// A test seam: the window between the release (which took promoteMu)
		// and the registration of the request. In a running agent the hold
		// command cannot enter it (the request is counted when it is read,
		// and the command refuses on that count); tests dispatch without
		// that count and stand the command here.
		crashPoint("after-release")
		lockBy := promoteLockBy(p, d.now())
		id, err := d.startPromoteJob(func(j *jobs.Job) (any, error) {
			res, err := d.promote(j, h, p, lockBy)
			if err != nil {
				d.warn("mysql promote failed", "job", j.ID(), "mode", p.Mode, "old_source", old, "err", err)
				return nil, err
			}
			d.log("mysql promoted to master", "job", j.ID(), "mode", p.Mode, "old_source", old,
				"applied", res.Applied, "resumed", res.Resumed, "gtid_executed", res.GTIDExecuted)
			return res, nil
		})
		if err != nil {
			return nil, err
		}
		d.log("mysql promote started", "job", id, "mode", p.Mode, "old_source", old)
		return proto.StartedJob{JobID: id}, nil
	})

	reg.Register("mysql.probeSource", func(ctx context.Context, _ json.RawMessage) (any, error) {
		host, port, dial, ok := "", 0, "", false
		if d.pins != nil {
			var err error
			if host, port, dial, ok, err = d.pins.SourceDial(); err != nil {
				return nil, &commands.ParamError{Msg: fmt.Sprintf("pin sumber tidak bisa dibaca: %v", err)}
			}
		}
		if !ok {
			return nil, &commands.ParamError{Msg: "server ini tidak punya sumber replikasi yang dipin"}
		}
		// The verified address of the pinned name, when one is recorded.
		res := proto.ProbeSourceResult{Host: host, Port: port, Reachable: true}
		if err := probePeer(ctx, dial, port, peerTimeout); err != nil {
			res.Reachable, res.Err = false, err.Error()
		}
		return res, nil
	})
}

// promoteLockBy is when, on this server's clock, the old master's lock
// ends for a promotion requested at recv: recv plus the seconds the panel
// said were left (LockRemainingSec), so clock skew between the servers
// does not eat the margin. LockDeadline, the master's own clock, is only
// used when the panel sent no remaining seconds. nil: no lock (emergency).
func promoteLockBy(p proto.PromoteParams, recv time.Time) *time.Time {
	if p.LockRemainingSec != nil {
		t := recv.Add(time.Duration(*p.LockRemainingSec) * time.Second)
		return &t
	}
	return p.LockDeadline
}

// promotedSince returns this server's promotion record when the server is
// pinned master by a promotion from p.OldSource recorded at or after
// p.NotBefore (never for a zero NotBefore).
func (d *Driver) promotedSince(p proto.PromoteParams) (Promoted, bool, error) {
	if p.NotBefore.IsZero() || d.pins.Role() != roleMaster {
		return Promoted{}, false, nil
	}
	pr, ok, err := d.pins.ReadPromoted()
	if err != nil {
		return pr, false, &commands.ParamError{Msg: fmt.Sprintf("catatan promosi tidak bisa dibaca: %v", err)}
	}
	if !ok || !strings.EqualFold(pr.OldSource, peerKey(p.OldSource)) || pr.At.Before(p.NotBefore) {
		return pr, false, nil
	}
	return pr, true, nil
}

// validatePromote checks p; the passwords never reach an error.
func validatePromote(p *proto.PromoteParams) error {
	if p.Mode != proto.PromotePlanned && p.Mode != proto.PromoteEmergency {
		return &commands.ParamError{Msg: fmt.Sprintf("mode promote harus %s atau %s", proto.PromotePlanned, proto.PromoteEmergency)}
	}
	if err := validatePeer(&p.OldSource, "mysql.promote", "master lama:"); err != nil {
		return err
	}
	if p.ReplUser = strings.TrimSpace(p.ReplUser); p.ReplUser == "" {
		p.ReplUser = checkUserName
	}
	if p.ReplUser != checkUserName {
		return &commands.ParamError{Msg: fmt.Sprintf("login pemeriksaan (repl_user) harus %s", checkUserName)}
	}
	return account{User: checkUserName, Host: "%", Password: p.ReplPassword}.validate("pemeriksaan")
}

// promote runs mysql.promote's steps (see above) in job j; lockBy is
// when the old master's lock ends on this server's clock (promoteLockBy).
func (d *Driver) promote(j *jobs.Job, h Host, p proto.PromoteParams, lockBy *time.Time) (proto.PromoteResult, error) {
	var res proto.PromoteResult
	ctx := j.Context()
	if err := d.waitLeftOpen(j); err != nil {
		return res, err
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()

	var ro, sro bool
	if err := db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
		return res, fmt.Errorf("baca read_only: %w", err)
	}
	mode := p.Mode
	step := resumeOpen(ro, sro)
	var pre *oldRead
	if step == openVerify {
		// A locked server with no replication channel that holds a promote
		// record of this old master: an earlier run of this promotion
		// removed the channel, so it is finished under rule 1a's proof of
		// the old master, never refused for the missing channel.
		done, m, err := d.noChannelWithRecord(ctx, db, p)
		if err != nil {
			return res, err
		}
		if done {
			mode, err = d.openNoChannel(j, h, db, p, m)
			if ro, sro, moved := flagsMovedOf(err); moved {
				// The re-key found the flags not both ON and moved nothing:
				// the call goes the way step 1 sends those flags.
				mode, step = p.Mode, resumeOpen(ro, sro)
			} else if err != nil {
				return res, err
			} else {
				res.Resumed = true
				step = openOwnDone
			}
		}
	}
	if step == openRefuse || step == openVerify {
		// A server with no replication channel is no replica to promote:
		// refused before the old master is read (M-A).
		if err := d.channelBeforeVerdict(ctx, db, p); err != nil {
			return res, err
		}
		// Nothing changed yet: the old master's read and the comparison of
		// transactions decide (lockedVerdict).
		openOwn, read, err := lockedVerdictOf(d, j, db, p, step == openRefuse)
		if ro, sro, moved := flagsMovedOf(err); moved {
			// The re-key found the flags not both ON and moved nothing: the
			// call is classified by those flags as step 1 does (never both ON,
			// so never openVerify). Read-only for applications only is judged
			// by lockedVerdict again, which refuses it before any re-key
			// (own is empty there), so that it cannot answer "moved" a second
			// time; a writable server goes on to the resume below.
			if step = resumeOpen(ro, sro); step == openRefuse {
				openOwn, read, err = lockedVerdictOf(d, j, db, p, true)
			} else {
				openOwn, read, err = false, nil, nil
			}
		}
		if err != nil {
			return res, err
		}
		pre = read
		switch {
		case openOwn:
			if mode, err = d.openOwnWrites(j, h, db, p, peerKey(p.OldSource), read); err != nil {
				return res, err
			}
			res.Resumed = true
			step = openOwnDone
		case step == openRefuse:
			// M-8: on read_only ON with super_read_only OFF only the
			// master in fact goes on; lockedVerdict refuses every other
			// case itself, and an answer that neither opens nor refuses
			// is refused here, never taken on to finishPromote.
			return res, &commands.ParamError{Msg: textPromoteAppsLocked}
		}
	}
	if step == openResume || step == openFinish {
		// Never opens writes itself: an earlier run opened them, after
		// its verification, and left the promoting marker.
		var pass unprovedPass
		m, ranIO, ranSQL, unproved, err := d.checkResume(j, db, p, &pass)
		if err != nil {
			return res, err
		}
		d.resumeReplicaStartOff(ctx, j, db, m, ranIO, ranSQL)
		if unproved {
			// Rule 1a let this through: what the receiver already
			// retrieved is applied first, as the first opening would.
			if res.Applied, res.Unapplied, err = d.applyRelayUnproved(j, db); err != nil {
				return res, err
			}
			d.logOldOnly(j, db, p, pass.oldSet)
		}
		if step == openFinish {
			// read_only OFF with super_read_only ON: the first
			// write-opening statement was applied and a MySQL restart came
			// before the second was stored. Every account writes already;
			// the opening is finished, never rolled back.
			if unproved {
				j.Logf("warn", "server ini sudah bisa ditulis, tetapi super_read_only masih ON; pembukaan tulis diselesaikan "+ // P269
					"karena master lama terbukti (lihat baris di atas)")
			} else {
				j.Logf("warn", "server ini sudah bisa ditulis oleh promote sebelumnya, tetapi super_read_only masih ON "+
					"(MySQL dimulai ulang sebelum pembukaan tulis selesai); pembukaan tulis diselesaikan")
			}
			if err := d.finishWriteOpening(j, h, db, m); err != nil {
				return res, err
			}
		} else if superStoredOn(ctx, db) {
			// Both flags OFF, but super_read_only=OFF is not stored (M-1):
			// the earlier run's second statement failed before MySQL
			// stored it, and no restart came since. Sent again, as for
			// the mix, so that a restart does not make this master
			// read-only.
			if err := d.finishWriteOpening(j, h, db, m); err != nil {
				return res, err
			}
		}
		if unproved {
			j.Logf("warn", "server ini sudah bisa ditulis dan catatan promote tidak membuktikan siapa yang membukanya; "+ // P270
				"promote dilanjutkan karena master lama terbukti (%s)", m.Mode)
		} else {
			j.Logf("warn", "server ini sudah bisa ditulis oleh promote sebelumnya (%s, %s); dilanjutkan tanpa verifikasi ulang",
				m.Mode, m.At.UTC().Format(time.RFC3339))
		}
		res.Resumed, mode = true, m.Mode
	} else if step == openVerify {
		applied, unapplied, err := d.openWrites(j, h, db, p, lockBy, pre)
		if err != nil {
			return res, err
		}
		res.Applied, res.Unapplied = applied, unapplied
	}
	crashPoint("before-finish")
	if err := d.finishPromote(j, h, db, p, mode, &res); err != nil {
		return res, err
	}
	return res, nil
}

// noChannelWithRecord reports whether this server has no replication
// channel and holds a readable promote record of the old master of p (any
// age, marked or not, with or without a hold record): openNoChannel's
// case. A record that cannot be read is no such case (channelBeforeVerdict
// refuses, changing nothing).
func (d *Driver) noChannelWithRecord(ctx context.Context, db *sql.DB, p proto.PromoteParams) (bool, Promoting, error) {
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return false, Promoting{}, err
	}
	if rs != nil {
		return false, Promoting{}, nil
	}
	m, ok, err := d.pins.ReadPromoting()
	if err != nil || !ok || !strings.EqualFold(m.OldSource, peerKey(p.OldSource)) {
		return false, Promoting{}, nil
	}
	return true, m, nil
}

// openNoChannel finishes the opening of a server both of whose flags are ON
// that has no replication channel and holds the promote record rec of the
// old master: the closing step of an earlier run removed the channel and
// failed, and the server was locked again. There is no relay log to apply.
// It is opened only under the proof rule 1a asks of the old master
// (oldMasterProof, read under this server's own intent sign, taken first:
// nothing is changed if another session holds it) and, when the old master
// answers, under the old master's lock marker: the rule this server's state
// chooses (markerRuleFor) applies, so a record that is not live is a first
// opening, which needs a lock for this server never used before, and a live
// record needs a lock with its own key (P264 with P309 when the marker is
// not that key, P307 when it cannot be read). The write-opening statements
// go on the sign's session with the marker written before them, carrying the
// key of the lock that was passed; the mark is put on the record as soon as
// read_only is read OFF (sendWriteOpening). When the proof fails it refuses
// with P264 and changes nothing. Nothing is rolled back: a statement that
// left this server read-only is reported, the record stays and the run can be
// repeated. It returns the mode the promote is recorded with.
func (d *Driver) openNoChannel(j *jobs.Job, h Host, db *sql.DB, p proto.PromoteParams, rec Promoting) (string, error) {
	ctx := context.WithoutCancel(j.Context())
	key := peerKey(p.OldSource)
	// The rule follows this server's state, whatever record the caller read.
	rule, live, err := d.markerRuleFor(p)
	if err != nil {
		return "", err
	}
	s, err := d.openingConn(ctx, h)
	if err != nil {
		return "", fmt.Errorf("%w; tulis belum dibuka, jalankan promote lagi", err)
	}
	defer s.Close()
	var pass unprovedPass
	gate := &markerGate{rule: rule, rec: live}
	ok, state, err := d.oldMasterProof(j, db, p, true, p.Mode == proto.PromoteEmergency, &pass, gate)
	if err != nil {
		return "", err
	}
	// The proof may have moved the record to a new lock: the key written
	// below is the one of the rule and record it ended with.
	rule, live = gate.rule, gate.rec
	if !ok {
		return "", &commands.ParamError{Msg: fmt.Sprintf(textLockedNoChannelUnproved, key, state)}
	}
	// A -u marker: the claim of the opening rule (spec 6.2). The proof's read
	// is the pre-claim check; nothing was changed on this server yet.
	var oc *openingClaim
	oldSet := pass.oldSet
	if claimNeeded(pass.st) {
		var fst PeerState
		if oc, fst, err = d.claimForOpening(j, p, pass.st, rule, live); err != nil {
			return "", err
		}
		defer oc.release()
		// The set check of the opening rule, on the last read of the claim
		// session (R245): the same comparison openOwnWrites makes. The old
		// master holding a transaction this server lacks is no opening, and
		// the text promises no panel opening of a claimed master.
		own, behind, cerr := compareWithOld(ctx, db, fst.GTIDExecuted)
		switch {
		case cerr != nil:
			return "", fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", cerr)
		case behind != "" && own == "":
			return "", &commands.ParamError{Msg: fmt.Sprintf(textBehindOnlyAfterLease, key, cutText(behind, maxGTIDText))}
		case behind != "":
			return "", &commands.ParamError{Msg: textOwnBehind(key, own, behind)}
		}
		oldSet = fst.GTIDExecuted
		if err := d.claimCapBeforeRecord(oc, rule); err != nil {
			return "", err
		}
	}
	// No channel, so no relay log: this server's set is what it is.
	d.logOldOnly(j, db, p, oldSet)
	// No opening statement before MySQL keeps replication stopped across
	// its next start (P190).
	if err := d.ensureReplicaStartOff(ctx, db, true); err != nil {
		_, full := replicaStartOffRefusal(err)
		return "", errors.New(full)
	}
	// The key the record carries: the live record's own, or the lock marker
	// the first opening passed; none when the old master did not answer (the
	// emergency proof reads no marker).
	nonce := live.Nonce
	if rule == ruleFirstOpening {
		nonce = ""
		if pass.marker != nil && pass.marker.Kind == markerLock {
			nonce = pass.marker.Nonce
		}
	}
	m, err := d.writeOpeningMarker(ctx, s, Promoting{Mode: rec.Mode, OldSource: key, At: d.now(), Nonce: nonce})
	if err != nil {
		return "", fmt.Errorf("%w; tulis belum dibuka, jalankan promote lagi", err)
	}
	keep := func(cause error) error {
		return fmt.Errorf("%w; tulis belum terbuka, tidak ada yang dikembalikan: jalankan promote lagi", cause)
	}
	// The check right after the record was written (step 8, first site).
	if oc != nil {
		if err := oc.recheck(ctx); err != nil {
			return "", keep(err)
		}
	}
	return m.Mode, d.sendWriteOpening(j, h, db, s, m, keep, oc)
}

// textNoChannel refuses a promote on a server with no replication channel.
const textNoChannel = "replikasi tidak dikonfigurasi di server ini; tidak ada yang bisa dipromosikan"

// channelBeforeVerdict refuses (textNoChannel) a server that applications
// cannot write to and that has no replication channel, before step 1
// reads the old master (lockedVerdict): such a server gets no text about
// the old master and is never opened as the master in fact. The one
// exception is a server holding the promoting marker of an earlier run of
// this promotion (the same old master): only finishPromote removes the
// channel, after writes were opened, so that run passed the point of no
// return, and lockedVerdict decides as before so that it can be finished.
// A marker that cannot be read is no exception: the refusal changes
// nothing.
func (d *Driver) channelBeforeVerdict(ctx context.Context, db *sql.DB, p proto.PromoteParams) error {
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return err
	}
	if rs != nil {
		return nil
	}
	if m, ok, err := d.pins.ReadPromoting(); err == nil && ok && strings.EqualFold(m.OldSource, peerKey(p.OldSource)) {
		return nil
	}
	return &commands.ParamError{Msg: textNoChannel}
}

// openStep is step 1's decision on this server's flags (resumeOpen).
type openStep int

const (
	openVerify  openStep = iota // read-only for every account: verify the old master, then open
	openResume                  // writes open (both flags off): the second statement again unless stored, then resume at 6
	openFinish                  // read_only OFF, super_read_only ON: the second statement, then resume
	openRefuse                  // read_only ON, super_read_only OFF: lockedVerdict, then refuse or open as master in fact
	openOwnDone                 // (not a resumeOpen answer) opened as master in fact
)

// resumeOpen is step 1's decision on this server's flags. Applications
// can write (AppsWrite): an earlier run's writes are open, so it is
// resumed, never verified again or rolled back; with super_read_only still
// on (a restart between the two write-opening statements) the opening is
// finished first. Only both ON (NoWrites) takes the verified path.
// read_only ON with super_read_only OFF is neither: an earlier run may
// have opened writes (its first statement answered with an error packet
// after the running value changed, then a restart brought read_only
// back), or a load lifted super_read_only; a rollback there could cut off
// a server that took writes, and a resume could open one that never was,
// so the run refuses and touches nothing (textPromoteAppsLocked).
func resumeOpen(ro, sro bool) openStep {
	switch {
	case AppsWrite(ro) && sro:
		return openFinish
	case AppsWrite(ro):
		return openResume
	case !NoWrites(ro, sro):
		return openRefuse
	}
	return openVerify
}

// superStoredOn reports whether super_read_only=OFF is not what MySQL has
// stored (persisted_variables holds ON, or nothing, or cannot be read):
// a resume on both flags OFF then sends the second write-opening statement
// again (one idempotent statement).
func superStoredOn(ctx context.Context, db *sql.DB) bool {
	p, err := readPersistedFlags(ctx, db)
	return err != nil || p.SuperReadOnly != "OFF"
}

// oldRead is the planned run's one read of the old master (st: flags and
// gtid_executed from one statement, ReadPeer) and what it says compared
// with this server: own, what this server holds that the old master
// lacks; behind, what the old master holds that this server lacks.
type oldRead struct {
	st          PeerState
	own, behind string
	// marked: st is a marked read (readPeerMarkedFn) whose marker the rule
	// the run's state chose has passed; verifyOldSource then checks it again
	// and carries it, and ownWritesRecheck compares its own last read with it.
	marked bool
}

// compareWithOld computes own and behind (oldRead) on this server's
// MySQL in one statement: GTID_SUBTRACT both ways.
func compareWithOld(ctx context.Context, db *sql.DB, oldSet string) (own, behind string, err error) {
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(@@global.gtid_executed, ?), GTID_SUBTRACT(?, @@global.gtid_executed)",
		oldSet, oldSet).Scan(&own, &behind); err != nil {
		return "", "", fmt.Errorf("bandingkan set GTID dengan master lama: %w", err)
	}
	return strings.ReplaceAll(own, "\n", ""), strings.ReplaceAll(behind, "\n", ""), nil
}

// lockedVerdictOf is the lockedVerdict promote asks; tests replace it.
var lockedVerdictOf = (*Driver).lockedVerdict

// lockedVerdict is step 1 on a server applications cannot write to
// (appsLocked: read_only ON with super_read_only OFF; else both ON). It
// changes nothing. It returns:
//   - openOwn: this server holds transactions the old master lacks, has
//     every one of the old master's, and the old master refuses every
//     write: it is the master in fact (openOwnWrites);
//   - pre: for a fully locked server, the old master's read the verified
//     path then uses instead of reading again (nil in an emergency, whose
//     verified path probes the old master itself);
//
// or a refusal (ruling R41):
//
//	planned, old master unreadable: verifyOldRefusal
//	planned, old master may write, nothing own: verifyOldRefusal (ON/ON), textPromoteAppsLocked (ON/OFF)
//	planned, old master may write, own: divergedText
//	planned, old master locked, nothing own: the verified path (ON/ON), textPromoteAppsLocked (ON/OFF)
//	planned, old master locked, own and behind: textOwnBehind
//	emergency, ON/OFF: old master unreadable or nothing own: textPromoteAppsLocked; own: divergedText
func (d *Driver) lockedVerdict(j *jobs.Job, db *sql.DB, p proto.PromoteParams, appsLocked bool) (openOwn bool, pre *oldRead, err error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	const done = "Promote ditolak dan tidak ada yang diubah."
	if p.Mode != proto.PromotePlanned {
		if !appsLocked {
			return false, nil, nil
		}
		st := readPeer(ctx, p.OldSource, peerTimeout)
		if !st.Reachable {
			return false, nil, &commands.ParamError{Msg: textPromoteAppsLocked}
		}
		own, _, err := compareWithOld(ctx, db, st.GTIDExecuted)
		switch {
		case err != nil:
			return false, nil, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
		case own == "":
			return false, nil, &commands.ParamError{Msg: textPromoteAppsLocked}
		}
		return false, nil, &commands.ParamError{Msg: divergedText(ownWritesHead(key, own, !NoWrites(st.ReadOnly, st.SuperReadOnly)), done)}
	}
	// The rule is chosen by this server's state, before the old master is
	// read (spec 5.2); either rule reads the marker with the flags.
	rule, rec, err := d.markerRuleFor(p)
	if err != nil {
		return false, nil, err
	}
	st := readPeerMarkedFn(ctx, p.OldSource, markedReadTimeout, "")
	if !st.Reachable {
		return false, nil, verifyOldRefusal(key, st)
	}
	own, behind, err := compareWithOld(ctx, db, st.GTIDExecuted)
	if err != nil {
		return false, nil, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	locked := NoWrites(st.ReadOnly, st.SuperReadOnly)
	switch {
	case !locked && own == "" && appsLocked:
		return false, nil, &commands.ParamError{Msg: textPromoteAppsLocked}
	case !locked && own == "":
		return false, nil, verifyOldRefusal(key, st)
	case !locked:
		return false, nil, &commands.ParamError{Msg: divergedText(ownWritesHead(key, own, true), done)}
	case own == "" && appsLocked:
		return false, nil, &commands.ParamError{Msg: textPromoteAppsLocked}
	case own != "" && behind != "":
		return false, nil, &commands.ParamError{Msg: textOwnBehind(key, own, behind)}
	}
	// The old master is locked: its marker must pass the rule this server's
	// state chose, before anything opens. A server that holds transactions of
	// its own under the finishing rule is refused with P308 when the marker is
	// not its record's key (an unreadable marker is P307, as everywhere).
	read := &oldRead{st: st, own: own, behind: behind, marked: true}
	// A live record with a key beside a lock for this server with another
	// key, on a server that holds nothing of its own: the record moves to the
	// new lock (rekeyRecord), and the rule is then picked from the state
	// again. This is the run's first read; later reads never move a record.
	if own == "" {
		if rule, rec, err = d.rekeyIfStale(j, db, p, st, rule, rec, key); err != nil {
			return false, nil, err
		}
	}
	if own != "" && rule == ruleFinishing {
		self, err := selfServerUUID(ctx, db)
		if err != nil {
			return false, nil, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
		}
		switch ok, m, merr := finishingVerdict(st, self, rec); {
		case merr != nil:
			return false, nil, markerUnread(key, merr, false)
		case !ok && rekeyedStale(rec, st, self, key, false) != nil:
			return false, nil, rekeyedStale(rec, st, self, key, false)
		case !ok:
			return false, nil, &commands.ParamError{Msg: fmt.Sprintf(textMasterInFactMarker, key, cutText(own, maxGTIDText), markerDescr(m, self))}
		}
	} else if _, err := d.ruleRun(ctx, db, rule, rec, st, key, false); err != nil {
		return false, nil, err
	}
	if own == "" {
		return false, read, nil
	}
	j.Logf("warn", "server ini memuat transaksi yang tidak ada di master lama %s (%s), sudah menerapkan semua transaksi "+
		"master lama itu, dan master lama itu terkunci: server ini sudah menjadi master; tulis dibuka dan promote dilanjutkan",
		key, cutText(own, maxGTIDText))
	return true, read, nil
}

// textOwnBehind refuses a server that holds transactions the old master
// key lacks (own) and lacks some of the old master's (behind): it is not
// opened (the old master's transactions would be left behind) and nothing
// is stopped or started. It names no panel button: the run that refused is
// over, the panel then asks the old master to unlock, the old master
// refuses (unlockOwnText), and the panel refuses the retry while that lock
// stands. The old master's lock for a promote to this server is never
// opened by its guard or by mysql.unlockPromote while this server holds
// those transactions, whether or not this server can be read; a lock set
// for another candidate has no such check, so the text speaks of the lock
// for this server only.
func textOwnBehind(key, own, behind string) string {
	return fmt.Sprintf("server ini memuat transaksi yang tidak ada di master lama %s (%s) dan belum menerapkan semua transaksi "+
		"master lama itu (kurang: %s); promote ditolak dan tidak ada yang diubah di server ini. Kunci master lama untuk promote "+
		"ke server ini tidak dibuka dengan sendirinya selama server ini memuat transaksi itu. %s",
		key, cutText(own, maxGTIDText), cutText(behind, maxGTIDText), textNothingByHand)
}

// openOwnWrites opens writes on a server that is the master in fact
// (lockedVerdict, after the caught-up proof). Under the candidate's intent
// sign (taken first: nothing is changed if another session holds it, P130)
// the old master is read once more (ReadPeerSign): its unlock sign held
// (P131), or no longer refusing every write, opens nothing. Then
// replication is stopped, the promoting marker written (the earlier run's
// mode and time when it names the same old master), and the two
// write-opening statements of promote_open.go go on the sign's session.
// Nothing is rolled back: a statement that left this server read-only is
// reported, the marker and stopped replication stay, and the run can be
// repeated. There is no lock-margin check here (R41): the old master is
// already refusing every write, whatever its lock says.
func (d *Driver) openOwnWrites(j *jobs.Job, h Host, db *sql.DB, p proto.PromoteParams, key string, pre *oldRead) (string, error) {
	ctx := context.WithoutCancel(j.Context())
	s, err := d.openingConn(ctx, h)
	if err != nil {
		return "", fmt.Errorf("%w; tulis belum dibuka, jalankan promote lagi", err)
	}
	defer s.Close()
	nonce, last, err := d.ownWritesRecheck(ctx, db, p, key, pre)
	if err != nil {
		return "", err
	}
	// Before the claim: STOP REPLICA below would fail under a backup lock,
	// with the old master claimed already.
	unseen, err := candidateBackupFree(ctx, db, false)
	if err != nil {
		return "", err
	}
	if unseen != "" {
		j.Logf("warn", textCandidateBackupUnseen, unseen)
	}
	// A -u marker: the claim of the opening rule (spec 6.2), whose failures
	// leave this server as it was found: nothing was stopped yet.
	var oc *openingClaim
	if claimNeeded(last.st) {
		var fst PeerState
		if oc, fst, err = d.claimForOpening(j, p, last.st, last.rule, last.rec); err != nil {
			return "", err
		}
		defer oc.release()
		// The old master read once more on the claim session must still be
		// something this server has all of (it holds more than the old
		// master, never less).
		own, behind, cerr := compareWithOld(ctx, db, fst.GTIDExecuted)
		switch {
		case cerr != nil:
			return "", fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", cerr)
		case behind != "":
			return "", &commands.ParamError{Msg: textOwnBehind(key, own, behind)}
		}
		if err := d.claimCapBeforeRecord(oc, last.rule); err != nil {
			return "", err
		}
	}
	if _, err := db.ExecContext(ctx, "STOP REPLICA"); err != nil {
		if full, _, ok := stopRefusedByBackup(ctx, db, err, textStopBackupOwn); ok {
			return "", full
		}
		return "", fmt.Errorf("STOP REPLICA: %w; tulis belum dibuka, jalankan promote lagi", err)
	}
	// No opening statement before MySQL keeps replication stopped across
	// its next start (P190); replication stays stopped and a record kept.
	if err := d.ensureReplicaStartOff(ctx, db, true); err != nil {
		_, full := replicaStartOffRefusal(err)
		return "", errors.New(full)
	}
	// The record carries the key of the lock the last read passed: the
	// marker's under the first-opening rule, the live record's own under the
	// finishing rule (an earlier run's mode and time are kept).
	m := Promoting{Mode: p.Mode, OldSource: key, At: d.now(), Nonce: nonce}
	if old, ok, err := d.pins.ReadPromoting(); err == nil && ok && strings.EqualFold(old.OldSource, key) {
		m.Mode = old.Mode
	}
	m, err = d.writeOpeningMarker(ctx, s, m)
	if err != nil {
		return "", fmt.Errorf("%w; tulis belum dibuka, jalankan promote lagi", err)
	}
	keep := func(cause error) error {
		return fmt.Errorf("%w; tulis belum terbuka, tidak ada yang dikembalikan (replikasi tetap berhenti): jalankan promote lagi", cause)
	}
	// The check right after the record was written (step 8, first site).
	if oc != nil {
		if err := oc.recheck(ctx); err != nil {
			return "", keep(err)
		}
	}
	return m.Mode, d.sendWriteOpening(j, h, db, s, m, keep, oc)
}

// ownWritesRecheck is openOwnWrites' last read of the old master, under
// the candidate's sign: it opens nothing, and changes nothing, unless the
// old master's unlock sign is free, it still refuses every write, and its
// marker, read with the flags, still passes the rule this server's state
// chooses (the marker may have been set for another server since lockedVerdict
// read it: P306, or the rule's own refusal; an unreadable one is P307, last
// form). pre is lockedVerdict's read (nil when a test stood for it): the
// marker it passed is the one this read is compared with. The texts are
// lockedVerdict's for the same states (the old master now readable no more,
// or writable), and P131 for a sign held. It returns the key the promote
// record is written with.
func (d *Driver) ownWritesRecheck(ctx context.Context, db *sql.DB, p proto.PromoteParams, key string, pre *oldRead) (string, *lastRead, error) {
	rule, rec, err := d.markerRuleFor(p)
	if err != nil {
		return "", nil, err
	}
	st := readPeerMarkedFn(ctx, p.OldSource, markedReadTimeout, signPromoteUnlock)
	if st.SignHeld {
		return "", nil, &commands.ParamError{Msg: fmt.Sprintf(textUnlockSignSeen, key, holderText(st.SignHolder))}
	}
	if !st.Reachable {
		return "", nil, verifyOldRefusal(key, st)
	}
	if !NoWrites(st.ReadOnly, st.SuperReadOnly) {
		own, _, err := compareWithOld(ctx, db, st.GTIDExecuted)
		if err != nil {
			return "", nil, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
		}
		if own == "" {
			return "", nil, verifyOldRefusal(key, st)
		}
		return "", nil, &commands.ParamError{Msg: divergedText(ownWritesHead(key, own, true), "Promote ditolak dan tidak ada yang diubah.")}
	}
	var first *promoteMarker
	if pre != nil && pre.marked {
		if m, err := pre.st.markerReadableAny(); err == nil {
			first = &m
		}
	}
	if err := d.recheckMarker(ctx, db, rule, rec, st, key, first); err != nil {
		return "", nil, err
	}
	return recordNonce(rule, rec, st), &lastRead{st: st, rule: rule, rec: rec}, nil
}

// textPromoteAppsLocked refuses a promote run on read_only ON with
// super_read_only OFF. "Kunci kembali" (mysql.setReadOnly on) stores both
// flags ON; the next run then takes the verified path, which reads the old
// master from the start and writes its own marker.
var textPromoteAppsLocked = "server ini " + appsOnlyLocked + ", jadi belum pasti apakah promote sebelumnya sudah membuka tulis; " +
	"promote ditolak dan tidak ada yang diubah (catatan promote, replikasi dan read_only dibiarkan seperti adanya). " +
	`Kunci penuh server ini dulu dengan tombol "Kunci kembali" di halaman replika ini (bila server ini sedang memuat data, ` +
	"tunggu sampai selesai), lalu ulangi promote: master lama diperiksa lagi dari awal"

// textResumeUnproved (P158) refuses a promote on a writable server whose
// promote record does not prove that the promote opened it, when rule 1a's
// proof of the old master fails (resumeUnproved): the old master, why the
// record does not prove (resumeProof.Cause), the old master's state
// (oldState). Nothing is changed and the record stays.
const textResumeUnproved = "server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s), " +
	"dan master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. " +
	"Langkah berikutnya ada di halaman pekerjaan promote itu di panel"

// textLockedNoChannelUnproved (P264, not in the spec) is P158's text for a
// locked server (both flags ON) that has no replication channel but holds
// a promote record of the old master: the same proof of the old master
// fails (openNoChannel), or the old master's lock marker is not this
// promote's key (P309). Nothing is changed and the records stay. Arguments:
// the old master, its state. Its first exit is for a server that became the
// master already; its second for a server that did not.
const textLockedNoChannelUnproved = "server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan " +
	"catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; " +
	"promote tidak dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi sudah menulis ke sini) dan master " +
	"lama itu sudah dikarantina: administrator MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master, lalu " +
	"sudo dbpanel agent unlock-master, di server ini; jangan pakai \"Resync ulang\", yang menyalin ulang server ini dari master yang " +
	"dicatat panel dan membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master baru, ikuti jalan keluar di " +
	"halaman replika server ini di panel (\"Resync ulang\" selagi master itu menyala)"

// The old master's states in P158 and P264 (oldMasterProof, P266 among its states).
const (
	oldStateWritable   = "terbaca bisa ditulis"
	oldStateAppsOnly   = "terkunci untuk aplikasi saja"
	oldStateOpening    = "sedang membuka kuncinya sendiri"
	oldStateUnreadable = "menjawab tetapi tidak bisa dibaca (%s)"
	oldStateConnected  = "tidak menjawab dari server ini, tetapi penerima replika server ini masih tersambung ke sana"
	// oldStateSilent (P266, not in the spec) is the state P264 shows when the
	// old master does not answer and the request is planned: only an
	// emergency request is let through on unanswered probes there.
	oldStateSilent   = "tidak menjawab dari server ini"
	oldStateNoRecord = "tidak menjawab dari server ini, dan server ini tidak punya kanal replikasi maupun catatan promote dari master itu"
)

// oldMasterProof is rule 1a's proof of the old master for a server that is
// already writable, or locked with no channel and a promote record of the
// old master (carried item 1). The old master is read with the request's
// account in the sign order of D7 (readPeerSign: its unlock sign first,
// then its flags). ok is true when
//
//	(i)  it answers, no unlock sign is held, and both flags are ON; or
//	(ii) the emergency check passes (the same probeOldSource and
//	     receiverConnected as verifyOldSource): the probes are not
//	     answered and this server's receiver is not connected. A server
//	     with no channel is not refused for that when haveRecord (a promote
//	     record of that old master is on file, of any age).
//
// Otherwise state is the old master's state for P158 or P264. It changes
// nothing. err is a failure to check (the job is cancelled, this server
// cannot be read).
//
// allowSilent is whether proof (ii) is accepted at all: true for a writable
// server (rule 1a), and for the locked, channel-less opening only when the
// request is an emergency one (R163): a planned request needs the old
// master to answer, so that a live old master cut off from this server
// is never taken for dead.
//
// gate, when set, is the old master's lock marker as a condition of proof (i)
// (the locked, channel-less opening): the rule the candidate's state chose,
// applied to the marker read with the flags (gateCheck). Rule 1a on a
// writable server sets none: the marker is then only read, and handed on in
// pass for checkResume to store the key of the lock (never as a condition).
//
// Job-log lines (not in the spec): P267 proof (i), P268 proof (ii). Under
// proof (i) the old master's executed set goes to pass (logOldOnly).
func (d *Driver) oldMasterProof(j *jobs.Job, db *sql.DB, p proto.PromoteParams, haveRecord, allowSilent bool, pass *unprovedPass, gate *markerGate) (ok bool, state string, err error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	// The old master's marker is read with its flags, on the one connection;
	// it is a condition only when gate says so.
	st := readPeerMarkedFn(ctx, p.OldSource, markedReadTimeout, signPromoteUnlock)
	if st.Reachable || st.SignHeld {
		switch {
		case st.SignHeld:
			return false, oldStateOpening, nil
		case NoWrites(st.ReadOnly, st.SuperReadOnly):
			if gate != nil {
				if ok, state, err := d.gateCheck(j, db, p, gate, st, key); err != nil || !ok {
					return false, state, err
				}
			}
			j.Logf("info", "master lama %s menjawab dan kedua bendera read-only-nya ON: itu yang membuktikan promote ini boleh dilanjutkan", // P267
				key)
			if pass != nil {
				pass.oldSet = st.GTIDExecuted
				pass.st = st
				// The opening that gates on the marker (gate set) reads a -u
				// marker too: it takes the claim. Rule 1a on a writable
				// server keeps refusing it.
				read := st.markerReadable
				if gate != nil {
					read = st.markerReadableAny
				}
				if m, err := read(); err == nil {
					pass.marker = &m
				}
			}
			return true, "", nil
		case AppsWrite(st.ReadOnly):
			return false, oldStateWritable, nil
		}
		return false, oldStateAppsOnly, nil
	}
	answered, err := probeOldSource(j, p.OldSource)
	if err != nil {
		return false, "", err
	}
	if answered {
		return false, fmt.Sprintf(oldStateUnreadable, cutText(st.Err, maxPeerErr)), nil
	}
	if !allowSilent {
		return false, oldStateSilent, nil
	}
	connected, channel, state, err := receiverConnected(ctx, db)
	if err != nil {
		return false, "", err
	}
	switch {
	case !channel && !haveRecord:
		return false, oldStateNoRecord, nil
	case connected:
		return false, oldStateConnected, nil
	}
	how := "server ini tidak punya kanal replikasi"
	if channel {
		how = "thread IO replika tidak tersambung (" + state + ")"
	}
	j.Logf("warn", "master lama %s tidak terjangkau dan %s: itu yang membuktikan promote ini boleh dilanjutkan", // P268
		peerKey(p.OldSource), how)
	return true, "", nil
}

// unprovedPass is what the proof of the old master hands on: its executed set
// as read under proof (i) ("" otherwise), and the lock marker that read found
// when it could be read (nil otherwise).
type unprovedPass struct {
	oldSet string
	marker *promoteMarker
	// st is the marked read proof (i) passed on (the claim path of
	// openNoChannel starts from it); zero when the proof was another one.
	st PeerState
}

// markerGate is the rule oldMasterProof applies to the old master's marker
// under proof (i): the rule this server's state chose, and the live record
// for the finishing rule.
type markerGate struct {
	rule markerRule
	rec  Promoting
}

// gateCheck is proof (i)'s marker condition on st, one marked read of the old
// master key that reads both flags ON. Under the first-opening rule the whole
// rule must pass and its own refusal comes back as err. Under the finishing
// rule a marker that cannot be read is P307 (err), and one that is not the
// record's key is no proof: ok is false and state is P309, for P264.
func (d *Driver) gateCheck(j *jobs.Job, db *sql.DB, p proto.PromoteParams, gate *markerGate, st PeerState, key string) (ok bool, state string, err error) {
	ctx := j.Context()
	// The first read of this run under the finishing rule: a record with a
	// key beside a lock for this server with another key moves to the new
	// lock when this server holds nothing of its own (rekeyRecord); the gate
	// then carries the record and the rule the state gives now. A server that
	// holds transactions of its own is never moved: finishingCheck decides.
	if gate.rule == ruleFinishing && gate.rec.Nonce != "" {
		own, err := ownWrites(ctx, db, st.GTIDExecuted)
		if err != nil {
			return false, "", fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
		}
		if own == "" {
			if gate.rule, gate.rec, err = d.rekeyIfStale(j, db, p, st, gate.rule, gate.rec, key); err != nil {
				return false, "", err
			}
		}
	}
	self, err := selfServerUUID(ctx, db)
	if err != nil {
		return false, "", fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	if gate.rule == ruleFirstOpening {
		if err := d.firstOpeningCheck(st, self, key, false); err != nil {
			return false, "", err
		}
		return true, "", nil
	}
	ok, state, err = finishingCheck(st, self, gate.rec)
	if err != nil {
		return false, "", markerUnread(key, err, false)
	}
	if !ok {
		if err := rekeyedStale(gate.rec, st, self, key, false); err != nil {
			return false, "", err
		}
	}
	return ok, state, nil
}

// logOldOnly tells the job log which transactions the old master holds that
// this server lacks, once this server's own set is final (after the relay
// log was applied or released): they stay only on the old master. Nothing
// is refused. When the comparison cannot be made, or its count cannot be
// read, the line says so (P276) or prints the set without a count (P277).
// Lines (not in the spec): P271 with the count, P276, P277.
func (d *Driver) logOldOnly(j *jobs.Job, db *sql.DB, p proto.PromoteParams, oldSet string) {
	if oldSet == "" {
		return
	}
	key := peerKey(p.OldSource)
	_, behind, err := compareWithOld(context.WithoutCancel(j.Context()), db, oldSet)
	switch {
	case err != nil:
		j.Logf("warn", "himpunan transaksi master lama %s tidak bisa dibandingkan dengan server ini (%v); tidak diketahui apakah ada transaksi "+ // P276
			"yang hanya ada di master lama", key, err)
	case behind == "":
	default:
		n, cerr := gtidCount(behind)
		if cerr != nil {
			j.Logf("warn", "master lama %s memuat transaksi yang tidak ada di server ini (%s); transaksi itu hanya ada di master lama, "+ // P277
				"tidak ikut dipromosikan", key, cutText(behind, maxGTIDText))
			return
		}
		j.Logf("warn", "master lama %s memuat %d transaksi yang tidak ada di server ini (%s); transaksi itu hanya ada di master lama, "+ // P271
			"tidak ikut dipromosikan", key, n, cutText(behind, maxGTIDText))
	}
}

// resumeUnproved is rule 1a: nil when the old master reads both flags ON
// (i) or the whole emergency check passes (ii) (oldMasterProof); else
// P158 with rp's cause and the old master's state. It changes nothing.
func (d *Driver) resumeUnproved(j *jobs.Job, db *sql.DB, p proto.PromoteParams, rp resumeProof, pass *unprovedPass) error {
	ok, state, err := d.oldMasterProof(j, db, p, rp.HasMark, true, pass, nil)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textResumeUnproved, peerKey(p.OldSource), rp.Cause, state)}
}

// resumeProof is checkResume's first half: whether the promote record
// proves that the promotion from key opened this server.
//
// Proved: a record from key with the "opened" mark, at any age, or one
// without it younger than markerMaxAge. Cause says why not (D13b's P158
// speaks of it); it is "" when Proved.
type resumeProof struct {
	Marker  Promoting
	HasMark bool // a record from key is on file (any age)
	Proved  bool
	Cause   string
}

// resumeProof reads the promote record; an error when it cannot be read.
func (d *Driver) resumeProof(key string) (resumeProof, error) {
	m, ok, err := d.pins.ReadPromoting()
	if err != nil {
		return resumeProof{}, err
	}
	return d.proofOf(m, ok, key), nil
}

// proofOf is resumeProof for a record already read (m, ok): mysql.status
// computes its proof from the one read it logs the error of.
func (d *Driver) proofOf(m Promoting, ok bool, key string) resumeProof {
	if !ok || !strings.EqualFold(m.OldSource, key) {
		return resumeProof{Cause: "tidak ada catatan promote"}
	}
	p := resumeProof{Marker: m, HasMark: true}
	// A marked record is resumed at any age. An unmarked one (an older
	// agent's, or a run that never saw writes open) must not let a much
	// later unlock pass for its resume.
	if age := d.now().Sub(m.At); m.Opened || (age <= markerMaxAge && age >= -markerMaxAge) {
		p.Proved = true
		return p
	}
	p.Cause = fmt.Sprintf("catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam", m.At.UTC().Format(time.RFC3339))
	return p
}

// checkResume allows step 1's resume on a writable server. The promote
// record of the same old master proves it (resumeProof: marked, or younger
// than markerMaxAge); when it does not (no record of that old master, or an
// unmarked one over an hour old) rule 1a decides (resumeUnproved): the old
// master's own state, never the record, and a refusal (P158) changes
// nothing and removes no record. A record that proves, or rule 1a's proof,
// is marked before anything else is done. Replication running under it was
// started again by a MySQL restart between opening writes and RESET
// REPLICA ALL (the replica's channel starts with MySQL): it is stopped
// and the promotion resumed, since the old master may already have
// quarantined itself under this server and only finishing it leaves a
// writable master; the IO and SQL states it found are returned then
// (P191), "" otherwise. unproved is true when rule 1a let it through: the
// relay log that is left is then applied (applyRelayUnproved).
func (d *Driver) checkResume(j *jobs.Job, db *sql.DB, p proto.PromoteParams, pass *unprovedPass) (m Promoting, ranIO, ranSQL string, unproved bool, err error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	proof, err := d.resumeProof(key)
	if err != nil {
		return m, "", "", false, &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, err, "promote", d.pins.path(PromotingFile))}
	}
	m = proof.Marker
	if !proof.Proved {
		// Rule 1a. A refusal changes nothing and removes no record (the
		// record is what keeps a load off this server's writes,
		// promotingRefusal).
		if err := d.resumeUnproved(j, db, p, proof, pass); err != nil {
			return m, "", "", false, err
		}
		unproved = true
		// The key of the lock the old master's marker named for this server
		// goes into the record: never a condition (an unreadable or foreign
		// marker, a failed read: no key).
		nonce := d.markerKeyFor(ctx, db, p, pass)
		if proof.HasMark && m.Nonce == "" && nonce != "" {
			m.Nonce = nonce
			if err := d.pins.WritePromoting(m); err != nil {
				j.Logf("warn", "kunci promote tidak bisa ditulis ke catatan promote: %v", err)
				m.Nonce = ""
			}
		}
		if !proof.HasMark {
			// No record of this old master: one is written, marked, so that
			// a run that stops half way is resumed at any age. A record of
			// another old master is replaced by it: the proof above is of
			// this one.
			m = Promoting{Mode: p.Mode, OldSource: key, At: d.now(), Opened: true, Nonce: nonce}
			if err := d.pins.WritePromoting(m); err != nil {
				// P274
				return m, "", "", false, fmt.Errorf("server ini sudah bisa ditulis, tetapi catatan promote tidak bisa ditulis: %w; "+
					"tidak ada yang diubah, jalankan promote lagi", err)
			}
		}
	}
	// A record that proves is marked before anything else is done: a
	// resume that stops half way is then resumed at any age. When the mark
	// cannot be written nothing has been changed and the job fails.
	if !m.Opened {
		if err := d.pins.MarkPromotingOpened(); err != nil {
			return m, "", "", false, fmt.Errorf("server ini sudah bisa ditulis oleh promote sebelumnya, tetapi catatan promote tidak bisa ditandai: %w; "+
				"tidak ada yang diubah, jalankan promote lagi", err)
		}
		m.Opened = true
	}
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return m, "", "", unproved, err
	}
	if rs != nil && (rs.IORunning == "Yes" || rs.IORunning == "Connecting" || rs.SQLRunning == "Yes") {
		if _, err := db.ExecContext(ctx, "STOP REPLICA"); err != nil {
			return m, "", "", unproved, fmt.Errorf("server ini sudah bisa ditulis oleh promote sebelumnya, tetapi replikasinya berjalan lagi "+
				"(IO: %s, SQL: %s) dan gagal dihentikan (STOP REPLICA: %w); jalankan promote lagi", rs.IORunning, rs.SQLRunning, err)
		}
		if d.Logger != nil {
			d.Logger.Warn("promote resume: replication was running again (MySQL restarted); stopped",
				"io", rs.IORunning, "sql", rs.SQLRunning)
		}
		return m, rs.IORunning, rs.SQLRunning, unproved, nil
	}
	return m, "", "", unproved, nil
}

// markerKeyFor is the key of the lock marker the proof read (pass.marker)
// when that marker is a lock for this server, whatever the mode (spec 5.1),
// else "": what checkResume stores in the record. Nothing about it can refuse
// a promote.
func (d *Driver) markerKeyFor(ctx context.Context, db *sql.DB, p proto.PromoteParams, pass *unprovedPass) string {
	if pass == nil || pass.marker == nil || pass.marker.Kind != markerLock {
		return ""
	}
	self, err := selfServerUUID(ctx, db)
	if err != nil || pass.marker.UUID != markerUUID(self) || !validNonce(pass.marker.Nonce) {
		return ""
	}
	return pass.marker.Nonce
}

// promoteCrash, when set, is called at the stages "before-record" (planned
// promote: the last read of the old master and, under a claim, the checks of
// steps 6 and 7 are done, the promote record not yet written),
// "before-open" (marker written, replication stopped), "before-opened-mark"
// (the opening statement was answered, the "opened" mark not yet written), "after-open"
// (writes open) and "before-finish" (writes open, before finishPromote);
// tests make it panic to stand for a crash there.
var promoteCrash func(stage string)

// SetPromoteStageHook sets the function called at the promote stages of
// promoteCrash and returns what undoes it. It is for tests of other
// packages that drive a real agent in process (the panel's end-to-end
// tests); nothing sets it in the agent, so it does nothing in a running
// agent. Set it before the agents start.
func SetPromoteStageHook(f func(stage string)) (restore func()) {
	old := promoteCrash
	promoteCrash = f
	return func() { promoteCrash = old }
}

func crashPoint(stage string) {
	if promoteCrash != nil {
		promoteCrash(stage)
	}
}

// The job log lines of a promote that met the open sign held (%v is P130)
// and restored nothing but, on a clean replica, the receiver it stopped.
// %s is "" or textSignHeldApplier. Each says what was and was not put back.
const (
	// textSignHeldPutBack is P298 (not in the spec): clean replica, the
	// receiver (thread IO) this run stopped is running again.
	textSignHeldPutBack = "promote dibatalkan: %v. Promote ini sempat menghentikan penerimaan relay log (thread IO) dan sudah " +
		"menjalankannya kembali; kunci, catatan dan bendera tidak diubah%s"
	// textSignHeldPutBackFailed is P299 (not in the spec): the same, the
	// start failed (%s the cause). "Start replika" is offered on a
	// stopped replica, "Hentikan" first on one that does not read stopped.
	textSignHeldPutBackFailed = "promote dibatalkan: %v. Promote ini sempat menghentikan penerimaan relay log (thread IO), tetapi " +
		"menjalankannya kembali gagal (%s): replikasi server ini berhenti. Tekan \"Start replika\" di halaman replika ini; bila " +
		"hanya \"Hentikan\" yang tampil, tekan itu dulu%s"
	// textSignHeldLeft is P296 (not in the spec): a hold, a promote record
	// or an unreadable record is on this server; nothing is put back or
	// removed, the hold or record decides what replication does next.
	textSignHeldLeft = "promote dibatalkan: %v. Promote ini tidak menjalankan penerimaan relay log kembali dan tidak mengubah atau " +
		"menghapus catatan apa pun: server ini ditahan, punya catatan promote, atau catatannya tidak bisa dibaca%s"
	// textSignHeldNothingBack is P300 (not in the spec): clean, but there
	// is nothing this run may put back.
	textSignHeldNothingBack = "promote dibatalkan: %v. Promote ini tidak menjalankan penerimaan relay log kembali: tidak ada yang " +
		"dihentikannya yang bisa dikembalikan dengan aman (penerimaan sudah berhenti sebelum promote ini mulai, replikasi " +
		"ikut dihentikan sesi lain, atau bendera baca-saja server ini tidak terbaca ON); tidak ada catatan yang diubah%s"
	// textSignHeldApplier is appended when the relay-log step started the
	// applier and it still runs.
	textSignHeldApplier = ". Thread SQL yang dijalankan promote ini untuk menerapkan sisa relay log masih berjalan"
)

// cancelAfterRelay is what an openWrites run does when the open sign is
// held by another session (the hold command, an earlier run's statement,
// any session using the name), or a backup lock is found after the relay
// log step: it restores nothing (review N1), except
// that on a clean replica it starts again the receiver its own relay-log
// step stopped, and only that: no hold, no promote record on file or
// unreadable, both flags ON now, and the receiver running when the run
// began (rs) and not stopped as a whole by another session. Whatever it did is said in the job log. The server may be
// writable only through an earlier run's opening statement, which writes
// its promote record first, so a clean server is never one.
func (d *Driver) cancelAfterRelay(ctx context.Context, j *jobs.Job, db *sql.DB, rs *proto.ReplicaStatus, cause error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	defer cancel()
	d.warn("promote cancelled after the relay log step", "err", cause)
	applier := ""
	now, nerr := currentStatus(rctx, db)
	if nerr == nil && now != nil && rs.SQLRunning != "Yes" && now.SQLRunning == "Yes" {
		applier = textSignHeldApplier
	}
	// The applier ran when the run began and does not now: another session
	// (the hold command's STOP REPLICA) stopped replication as a whole, and
	// the receiver is not this run's to start.
	otherStopped := nerr != nil || now == nil || (rs.SQLRunning == "Yes" && now.SQLRunning != "Yes")
	heldNow, herr := d.held()
	_, rec, rerr := d.pins.ReadPromoting()
	if heldNow || herr != nil || rec || rerr != nil {
		j.Logf("error", textSignHeldLeft, cause, applier)
		return
	}
	var ro, sro bool
	flagsErr := db.QueryRowContext(rctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
	if rs.IORunning == "No" || otherStopped || flagsErr != nil || !ro || !sro {
		j.Logf("error", textSignHeldNothingBack, cause, applier)
		return
	}
	if _, err := db.ExecContext(rctx, "START REPLICA IO_THREAD"); err != nil {
		j.Logf("error", textSignHeldPutBackFailed, cause, cutText(err.Error(), maxPeerErr), applier)
		d.warn("receiver stopped by the cancelled promote could not be started again", "err", err)
		return
	}
	j.Logf("error", textSignHeldPutBack, cause, applier)
}

// openWrites runs steps 2 to 5 and returns how many relay log
// transactions were applied and the incomplete ones left unapplied.
// Writes are open when it returns nil.
func (d *Driver) openWrites(j *jobs.Job, h Host, db *sql.DB, p proto.PromoteParams, lockBy *time.Time, pre *oldRead) (int, string, error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return 0, "", err
	}
	if rs == nil {
		return 0, "", &commands.ParamError{Msg: textNoChannel}
	}
	planned, firstMarker, err := d.verifyOldSource(j, db, p, pre)
	if err != nil {
		return 0, "", err
	}

	// What restore's fall-back (the old master unreadable) is allowed to
	// trust: step 1 proved this server holds nothing the old master lacks
	// (pre is set only then), or replication was running when this run
	// read it (rs, before this run changed anything) with no promoting
	// marker of an earlier run (a run that may have opened writes leaves
	// one, and a MySQL restart starts replication again under it). Either
	// holds only while this server could not take writes for the whole
	// run: both flags ON at step 1 (openVerify), and nothing in this run
	// opens them before the first write-opening statement is sent. Once
	// one is sent (opening), its outcome may have opened writes for a
	// moment (a MySQL restart while it was in flight can apply it and then
	// lose it), so the fall-back holds again. wroteMarker: this run wrote a
	// promote record, which a hold leaves. A hold record on file (or one
	// that cannot be read, or one this agent could not write) counts like
	// an earlier marker (R140 M2): it is there because own writes could not
	// be ruled out, and running replication on a held server proves nothing
	// (only releaseHold's proof or a repoint's ends a hold).
	_, earlier, merr := d.pins.ReadPromoting()
	heldBefore, _ := d.held()
	running := rs.IORunning == "Yes" || rs.IORunning == "Connecting" || rs.SQLRunning == "Yes"
	trusted := pre != nil || (running && !earlier && !heldBefore && merr == nil)
	opening, wroteMarker := false, false
	// oc is the claim on the old master, set once the run has taken it.
	var oc *openingClaim
	// keepKey: restore leaves the promote record's key unspent.
	keepKey := false

	// From here replication is changed: a failure removes the marker and
	// starts replication again. heldCause is what the job log gives as the
	// cause when the hold keeps replication stopped (the cause itself
	// unless it carries advice the hold makes false).
	restoreAs := func(cause, heldCause error) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		defer cancel()
		// Replication is never started over writes of this server's own.
		// heldBefore was read before this run's own steps: a hold the hold
		// command wrote since (or one that cannot be read) takes the trust
		// away, so the unreadable-old-master fall-back does not remove it.
		heldNow, _ := d.held()
		if held := d.ownWritesHeld(rctx, j, db, p, trusted && !opening && !heldNow, running, wroteMarker); held != "" {
			// The hold record, whichever of the four causes held (rule 1);
			// one that cannot be written is logged, and a promote record
			// left lets the guard write it (guardHold).
			hold := Hold{OldSource: key, At: d.now(), Cause: HoldCauseRestore}
			if err := d.pins.WriteHold(hold); err != nil {
				j.Logf("error", "catatan tahan gagal ditulis: %v", err)
				d.warn("hold record not written after a held restore", "old_source", key, "err", err)
				// Without a promote record nothing else holds this server
				// (R140 M1): the hold is kept in memory, skip_replica_start
				// persisted, and the text says the hold is not on file.
				if _, marked, merr := d.pins.ReadPromoting(); !marked && merr == nil {
					held = d.holdUnrecorded(rctx, db, hold, err, held)
				}
			}
			// The relay-log step may have started the applier (review m1):
			// stopped here, after the hold is recorded (or kept in memory),
			// so that "replikasi tidak dijalankan kembali" is true when the
			// answer comes, and a mysql.startReplica that crossed the hold
			// decision is stopped too (its own re-check sees the hold).
			if _, err := db.ExecContext(rctx, "STOP REPLICA"); err != nil {
				j.Logf("error", "STOP REPLICA gagal: %v", err)
				d.warn("replication not stopped after a held restore; the guard stops it", "err", err)
				held += ". " + fmt.Sprintf(textHeldStopFailed, cutText(err.Error(), maxPeerErr))
			}
			// The cause stays in the job log; the returned text carries no
			// advice that the hold could make false.
			j.Logf("error", "promote dibatalkan: %v", heldCause)
			j.Logf("error", "%s", held)
			return errors.New(held + ". Penyebab pembatalan tercatat di log pekerjaan ini")
		}
		cleared := true
		// clearHeld also drops a hold kept only in memory (review M1): the
		// guard would write it back and stop the replication started below.
		// R266: an attempt that claimed the old master (oc) and sent no
		// opening statement leaves its key unspent, so that Ulangi finishes;
		// an opening statement that was sent, or whose outcome is unknown
		// (opening), spends it as it always did.
		if err := d.clearHeldKey("promote", (oc == nil || opening) && !keepKey); err != nil {
			j.Logf("error", "%v", err)
			cause = fmt.Errorf("%w; catatan promote juga gagal dihapus (%v)", cause, err)
			cleared = false
		}
		if cleared {
			d.releaseAfterPromote(rctx, db)
		}
		if _, err := db.ExecContext(rctx, "START REPLICA"); err != nil {
			j.Logf("error", "START REPLICA gagal: %v", err)
			return fmt.Errorf("%w; replikasi juga gagal dijalankan kembali (START REPLICA: %v)", cause, err)
		}
		j.Logf("info", "promote dibatalkan; replikasi dijalankan kembali")
		return cause
	}
	restore := func(cause error) error { return restoreAs(cause, cause) }
	// A backup lock on this server would fail STOP REPLICA below, after
	// the claim: refused here with nothing changed, and once more before
	// the claim (the relay log step can take minutes).
	// That the lock was not checked is said once.
	said := false
	backupFree := func() error {
		unchecked, err := candidateBackupFree(ctx, db, !planned)
		if unchecked != "" && !said {
			said = true
			j.Logf("warn", textCandidateBackupUnseen, unchecked)
		}
		return err
	}
	if err := backupFree(); err != nil {
		return 0, "", err
	}
	applied, unapplied, err := applyRelayLog(j, db)
	if err != nil {
		return 0, "", restore(err)
	}
	// The candidate's intent sign, before the last read of the old master
	// and held until the opening statements are done (promote_open.go).
	// Held by another session: cancelled (P130); nothing is restored except
	// the receiver of a clean replica (cancelAfterRelay).
	sc, err := d.openingConn(ctx, h)
	if _, held := errors.AsType[signHeldError](err); held {
		d.cancelAfterRelay(ctx, j, db, rs, err)
		return 0, "", err
	}
	if err != nil {
		return 0, "", restore(err)
	}
	defer sc.Close()
	// The key of the lock marker the last read passed goes into the promote
	// record ("" in an emergency, which reads no marker).
	nonce := ""
	if planned {
		var last *lastRead
		if nonce, last, err = d.recheckOldSource(j, db, p, lockBy, firstMarker); err != nil {
			return 0, "", restore(err)
		}
		// Not restore: that clears a promote record and spends its key,
		// and the old master may be claimed by an earlier run.
		if err := backupFree(); err != nil {
			d.cancelAfterRelay(ctx, j, db, rs, err)
			return 0, "", err
		}
		// A -u marker: the candidate claims the old master, waits for its
		// lease, reads it once more on the claim session, and opens only
		// after that (spec 6.2). Any other marker opens as it always did.
		if claimNeeded(last.st) {
			var fst PeerState
			if oc, fst, err = d.claimForOpening(j, p, last.st, last.rule, last.rec); err != nil {
				return 0, "", restore(err)
			}
			defer oc.release()
			if err := caughtUp(ctx, db, key, fst.GTIDExecuted); err != nil {
				return 0, "", restore(err)
			}
			if err := d.claimCapBeforeRecord(oc, last.rule); err != nil {
				return 0, "", restore(err)
			}
		}
	} else {
		// Before the probe: the check may take a while, and the probe
		// is the last thing before the opening.
		if err := backupFree(); err != nil {
			d.cancelAfterRelay(ctx, j, db, rs, err)
			return 0, "", err
		}
		if perr := probePeer(ctx, p.OldSource.Host, p.OldSource.Port, peerTimeout); perr == nil {
			// The old master came back while the relay log was applied:
			// alive, locked or not, so no emergency.
			j.Logf("warn", "master lama %s menjawab lagi sebelum tulis dibuka", key)
			// After a hold, oldMasterAlive's "left as it was" and its
			// advice are false (replication stopped, the marker kept):
			// only what was found is logged (P90).
			return 0, "", restoreAs(oldMasterAlive(key), errors.New(oldMasterAliveHead(key)))
		}
	}
	crashPoint("before-record")
	// The marker names the session the write-opening statements go on, the
	// one that holds the sign (promote_open.go).
	m, err := d.writeOpeningMarker(ctx, sc, Promoting{Mode: p.Mode, OldSource: key, At: d.now(), Nonce: nonce})
	if err != nil {
		return 0, "", restore(err)
	}
	wroteMarker = true
	// The check right after the record was written (step 8, first site).
	if oc != nil {
		if err := oc.recheck(ctx); err != nil {
			return 0, "", restore(err)
		}
	}
	if _, err := db.ExecContext(ctx, "STOP REPLICA"); err != nil {
		text := textStopBackup
		if oc != nil {
			text = textStopBackupClaimed
		}
		if full, head, ok := stopRefusedByBackup(ctx, db, err, text); ok {
			// Nothing opened: a later run must be able to finish.
			keepKey = true
			return 0, "", restoreAs(full, head)
		}
		return 0, "", restore(fmt.Errorf("STOP REPLICA: %w", err))
	}
	// No opening statement before MySQL keeps replication stopped across
	// its next start (P190).
	if err := d.ensureReplicaStartOff(ctx, db, true); err != nil {
		head, full := replicaStartOffRefusal(err)
		return 0, "", restoreAs(errors.New(full), errors.New(head))
	}
	crashPoint("before-open")
	// The point of no return: no rollback once read_only is off. Under a
	// claim it is reached only when the check right before the opening
	// statement has passed (sendWriteOpening calls sent then); a failure of
	// that check opens nothing.
	atOpening := func() {
		j.Logf("info", "membuka tulis di server ini (titik tanpa balik)")
		opening = true
	}
	if oc != nil {
		oc.sent = atOpening
	} else {
		atOpening()
	}
	if err := d.sendWriteOpening(j, h, db, sc, m, restore, oc); err != nil {
		return 0, "", err
	}
	crashPoint("after-open")
	return applied, unapplied, nil
}

// ownWritesHeld is restore's check before it starts replication again:
// "" when this server holds nothing the old master lacks, else the text
// to refuse with (replication not started, marker kept). The old master
// is read once more and, when it answers, decides alone. When it cannot
// be read and trusted is set (openWrites: step 1 proved nothing own, or
// replication was running when the run began with no earlier run's
// marker, and no write-opening statement was sent), neither this run nor
// an earlier one can have created transactions of its own and
// replication is started (wasRunning: it ran when the run began, so this
// is as before; else it was stopped then and the log line says only that
// it is started, P43). Otherwise this server's own
// server_uuid in its gtid_executed may be writes of its own (an earlier
// run stopped replication and may have opened writes), so replication is
// not started (textOldUnread). wroteMarker: this run wrote a promote
// record, which the text then says is left.
func (d *Driver) ownWritesHeld(ctx context.Context, j *jobs.Job, db *sql.DB, p proto.PromoteParams, trusted, wasRunning, wroteMarker bool) string {
	key := peerKey(p.OldSource)
	done := "Promote dibatalkan; replikasi tidak dijalankan kembali."
	if wroteMarker {
		done = "Promote dibatalkan; replikasi tidak dijalankan kembali dan catatan promote dibiarkan."
	}
	st := readPeer(ctx, p.OldSource, peerTimeout)
	if st.Reachable {
		own, err := ownWrites(ctx, db, st.GTIDExecuted)
		if err != nil {
			return divergedText(compareFailedHead(key, err.Error()), done)
		}
		if own != "" {
			return divergedText(ownWritesHead(key, own, !NoWrites(st.ReadOnly, st.SuperReadOnly)), done)
		}
		return ""
	}
	if trusted {
		again := "jadi replikasi dijalankan kembali seperti sebelum promote"
		if !wasRunning {
			again = "jadi replikasi dijalankan kembali" // P43
		}
		j.Logf("info", "master lama %s tidak bisa dibaca (%s); server ini tidak bisa ditulis selama promote ini, %s",
			key, cutText(st.Err, maxPeerErr), again)
		return ""
	}
	set, uuid, err := ownSetRead(ctx, db)
	if err != nil {
		return divergedText(ownSetUnreadHead(key, err.Error()), done)
	}
	if gtidHasUUID(set, uuid) {
		return textOldUnread(key, uuid, done)
	}
	return ""
}

// ownSetRead is ownWritesHeld's read of this server's gtid_executed and
// server_uuid; tests replace it.
var ownSetRead = func(ctx context.Context, db *sql.DB) (set, uuid string, err error) {
	err = db.QueryRowContext(ctx, "SELECT @@global.gtid_executed, @@global.server_uuid").Scan(&set, &uuid)
	return set, uuid, err
}

// textOldUnread is ownWritesHeld's text when the old master key could not
// be read, the run could not rule out writes of this server's own
// (replication was stopped when it began, an earlier run left its marker,
// or a write-opening statement was sent), and this server's gtid_executed holds its own uuid: what
// could not be confirmed and what the agent did (done). It claims no
// difference between the two servers: a former master rebuilt as a
// replica carries its own uuid with nothing the old master lacks. It names
// no panel button, in either mode: the panel offers no working retry of
// the job from this state, and its start checks refuse a candidate whose
// replication reads stopped, which this hold leaves. Its closing sentence
// is P139 (design D10): the hold record restoreAs writes (rule 1) puts the
// way out on the replica's page.
func textOldUnread(key, uuid, done string) string {
	return fmt.Sprintf("master lama %s tidak bisa dibaca, jadi tidak bisa dipastikan bahwa server ini tidak memuat transaksi "+
		"yang tidak ada di master lama itu (gtid_executed server ini memuat UUID server ini sendiri, %s). %s "+textHeldExit,
		key, uuid, done)
}

// textHeldStopFailed (P228, not in the design; review m1) follows a held
// restore's text when its STOP REPLICA failed (the cause).
const textHeldStopFailed = "STOP REPLICA gagal (%s), jadi replikasi yang dijalankan langkah relay log mungkin masih berjalan " +
	"sampai penjaga agent menghentikannya pada putaran berikutnya"

// textHeldExit (P139, design D10) closes textOldUnread.
const textHeldExit = "Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel"

// verifyOldSource is step 2. planned reports whether this is a planned
// promotion, whose old master step 4 reads again; an emergency one
// whose old master answers is refused. first is the marker this planned
// run's rule passed (nil in an emergency): recheckOldSource compares its
// last read with it.
func (d *Driver) verifyOldSource(j *jobs.Job, db *sql.DB, p proto.PromoteParams, pre *oldRead) (planned bool, first *promoteMarker, err error) {
	ctx := j.Context()
	old := p.OldSource
	key := peerKey(old)
	if p.Mode == proto.PromoteEmergency {
		answered, err := probeOldSource(j, old)
		if err != nil {
			return false, nil, err
		}
		if !answered {
			connected, channel, state, err := receiverConnected(ctx, db)
			if err != nil {
				return false, nil, err
			}
			if !channel {
				return false, nil, &commands.ParamError{Msg: textNoChannel}
			}
			if connected {
				return false, nil, &commands.ParamError{Msg: fmt.Sprintf(
					"master lama %s tidak menjawab dari agent, tetapi thread IO replika ini masih tersambung ke master; promote darurat ditolak", key)}
			}
			j.Logf("warn", "master lama %s tidak terjangkau dan thread IO replika tidak tersambung (%s): promote darurat dilanjutkan", key, state)
			return false, nil, nil
		}
		return false, nil, oldMasterAlive(key)
	}
	// The rule is chosen by state again, whatever lockedVerdict chose.
	rule, rec, err := d.markerRuleFor(p)
	if err != nil {
		return true, nil, err
	}
	if pre != nil && pre.marked {
		// Step 1 read the old master and compared the sets
		// (lockedVerdict): not read again here, its marker is checked again.
		if err := verifyOldRefusal(key, pre.st); err != nil {
			return false, nil, err
		}
		if first, err = d.ruleRun(ctx, db, rule, rec, pre.st, key, false); err != nil {
			return false, nil, err
		}
		j.Logf("info", "master lama %s menjawab dan read-only", key)
		if pre.behind != "" {
			return true, first, behindRefusal(key, pre.behind)
		}
		return true, first, nil
	}
	st := readPeerMarkedFn(ctx, old, markedReadTimeout, "")
	if err := verifyOldRefusal(key, st); err != nil {
		return false, nil, err
	}
	if first, err = d.ruleRun(ctx, db, rule, rec, st, key, false); err != nil {
		return false, nil, err
	}
	j.Logf("info", "master lama %s menjawab dan read-only", key)
	return true, first, caughtUp(ctx, db, key, st.GTIDExecuted)
}

// probeOldSource is the emergency check's probes of the old master
// (emergencyProbes times, probeSpacing apart, each logged), extracted
// from verifyOldSource: answered reports whether one was answered.
func probeOldSource(j *jobs.Job, old proto.PeerCred) (answered bool, err error) {
	ctx := j.Context()
	key := peerKey(old)
	for i := range emergencyProbes {
		if i > 0 {
			if err := pause(ctx, probeSpacing); err != nil {
				return false, err
			}
		}
		perr := probePeer(ctx, old.Host, old.Port, peerTimeout)
		if perr == nil {
			return true, nil
		}
		j.Logf("info", "master lama %s tidak menjawab (percobaan %d dari %d): %v", key, i+1, emergencyProbes, perr)
	}
	return false, nil
}

// receiverConnected is the emergency check's read of this server's own
// channel, extracted from verifyOldSource: channel is false when there
// is none; connected is IORunning "Yes"; state is IORunning as read.
func receiverConnected(ctx context.Context, db *sql.DB) (connected, channel bool, state string, err error) {
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return false, false, "", err
	}
	if rs == nil {
		return false, false, "", nil
	}
	return rs.IORunning == "Yes", true, rs.IORunning, nil
}

// verifyOldRefusal is step 2's refusal of a planned promotion on what the
// old master's read st says: unless the old master refuses writes from
// every account (NoWrites), this server must not go on to open writes.
func verifyOldRefusal(key string, st PeerState) error {
	switch {
	case !st.Reachable:
		return &commands.ParamError{Msg: fmt.Sprintf(
			"master lama %s tidak bisa dibaca (%s); promote terencana butuh master yang menjawab dan sudah dikunci. Bila master mati, gunakan promote darurat",
			key, st.Err)}
	case !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return &commands.ParamError{Msg: fmt.Sprintf(
			"master lama %s masih bisa ditulis (%s); kunci master dulu sebelum promote terencana", key, writableFlags(st))}
	}
	return nil
}

// recheckOldRefusal is step 4's refusal on the old master's read st, as
// verifyOldRefusal.
func recheckOldRefusal(key string, st PeerState) error {
	switch {
	case st.SignHeld:
		return &commands.ParamError{Msg: fmt.Sprintf(textUnlockSignSeen, key, holderText(st.SignHolder))}
	case !st.Reachable:
		return &commands.ParamError{Msg: fmt.Sprintf("master lama %s tidak bisa dibaca lagi sebelum tulis dibuka (%s); promote dibatalkan", key, st.Err)}
	case !NoWrites(st.ReadOnly, st.SuperReadOnly):
		return &commands.ParamError{Msg: fmt.Sprintf("master lama %s bisa ditulis lagi sebelum tulis dibuka di sini; promote dibatalkan", key)}
	}
	return nil
}

// oldMasterAlive refuses an emergency promotion whose old master
// answered. A live master is no emergency, locked or not: a promote lock's
// guard opens the master again at its deadline, and a lock-master lock is
// opened by hand, either way beside this server opening writes.
func oldMasterAlive(key string) error {
	return &commands.ParamError{Msg: oldMasterAliveHead(key) + "; promote darurat ditolak dan replika ini dibiarkan seperti " +
		"semula. Gunakan promote terencana; bila master itu terkunci dan harus dipakai lagi, buka kuncinya di server master " +
		"dengan: sudo dbpanel agent unlock-master"}
}

// oldMasterAliveHead (P90, not in the spec, as a job log cause) is what
// oldMasterAlive found, without what it did or advises: the job log's
// cause of a cancel that ownWritesHeld then held.
func oldMasterAliveHead(key string) string {
	return fmt.Sprintf("master lama %s masih hidup: MySQL-nya menjawab dari replika ini (terkunci atau tidak), jadi ini bukan "+
		"keadaan darurat", key)
}

// caughtUp refuses unless this server executed every transaction of
// oldExecuted, the old master's gtid_executed.
func caughtUp(ctx context.Context, db *sql.DB, key, oldExecuted string) error {
	var missing string
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)", oldExecuted).Scan(&missing); err != nil {
		return fmt.Errorf("bandingkan set GTID dengan master lama: %w", err)
	}
	if missing = strings.ReplaceAll(missing, "\n", ""); missing != "" {
		return behindRefusal(key, missing)
	}
	return nil
}

// behindRefusal is caughtUp's refusal: this server lacks missing, of the
// old master key. A held replica's replication stays stopped, so it never
// catches up by waiting: the clause for a held server (the button is offered
// only then, as in P337) is conditional and true in every state.
func behindRefusal(key, missing string) error {
	return &commands.ParamError{Msg: fmt.Sprintf(textBehindRefusal, key, missing)}
}

// textBehindRefusal (P367, changed from the earlier wording, which ended after
// "ulangi promote") is the refusal of a candidate that lacks transactions of
// the old master. Arguments: the old master, the missing set.
const textBehindRefusal = `replika ini belum menerapkan semua transaksi master lama %s (kurang: %s); tunggu replika menyusul lalu ulangi promote. Bila server ini ditahan, tekan "Start replika" di halaman replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu ulangi promote`

// lastRead is what the last read of the old master before writes open (step 3
// of the opening rule) saw and passed: the read, and the rule and live record
// it passed under. The claim path starts from it.
type lastRead struct {
	st   PeerState
	rule markerRule
	rec  Promoting
}

// marginRefusal is the refusal of a lock whose end is too close (lockBy, this
// server's clock), nil when it is not.
func (d *Driver) marginRefusal(p proto.PromoteParams, lockBy *time.Time) error {
	if lockBy == nil || lockBy.Sub(d.now()) >= promoteLockMargin {
		return nil
	}
	if d.Logger != nil {
		d.Logger.Warn("promote refused: lock margin", "lock_deadline", p.LockDeadline, "lock_remaining_sec", p.LockRemainingSec,
			"lock_ends_local", lockBy)
	}
	return &commands.ParamError{Msg: "tenggat kunci master hampir habis; ulangi promote"}
}

// recheckOldSource is step 4: the lock's end (lockBy, this server's
// clock) is not too close and the old master is still read-only with
// nothing this server lacks. The margin is the lock's own and counts only
// while the old master can still open itself: under a -u marker (first is
// one) it is applied when the lease is held at this read, and not when it is
// free (C2: an old master without its lease never opens itself); under any
// other marker it is applied first, as it always was.
func (d *Driver) recheckOldSource(j *jobs.Job, db *sql.DB, p proto.PromoteParams, lockBy *time.Time, first *promoteMarker) (nonce string, last *lastRead, err error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	leaseMarker := first != nil && first.Kind == markerLock && first.Lease
	if !leaseMarker {
		if err := d.marginRefusal(p, lockBy); err != nil {
			return "", nil, err
		}
	}
	// The last read before writes are opened, under the candidate's sign:
	// the sign of the old master's own unlock is read first (ReadPeerSign).
	// The rule is chosen by this server's state, as at the first read.
	rule, rec, err := d.markerRuleFor(p)
	if err != nil {
		return "", nil, err
	}
	st := readPeerMarkedFn(ctx, p.OldSource, markedReadTimeout, signPromoteUnlock)
	if err := recheckOldRefusal(key, st); err != nil {
		return "", nil, err
	}
	if leaseMarker && !st.LeaseFree {
		if err := d.marginRefusal(p, lockBy); err != nil {
			return "", nil, err
		}
	}
	if err := d.recheckMarker(ctx, db, rule, rec, st, key, first); err != nil {
		return "", nil, err
	}
	// The key of the lock this last read passed goes into the promote record.
	return recordNonce(rule, rec, st), &lastRead{st: st, rule: rule, rec: rec}, caughtUp(ctx, db, key, st.GTIDExecuted)
}

// recheckMarker is the last read's marker rule, whichever rule this server's
// state chose: an unreadable marker is P307 (last form); any change from the
// marker the earlier read passed on (first) is P306; then the whole of the
// rule again (the last read decides alone when no earlier marker was kept).
func (d *Driver) recheckMarker(ctx context.Context, db *sql.DB, rule markerRule, rec Promoting, st PeerState, key string, first *promoteMarker) error {
	last, err := st.markerReadableAny()
	if err != nil {
		return markerUnread(key, err, true)
	}
	self, err := selfServerUUID(ctx, db)
	if err != nil {
		return fmt.Errorf("%w; promote dibatalkan", err)
	}
	if first != nil && last != *first {
		return &commands.ParamError{Msg: fmt.Sprintf(textMarkerChanged, key, markerDescr(*first, self), markerDescr(last, self))}
	}
	return d.ruleCheck(rule, rec, st, self, key, true)
}

// relayPending is what of the relay log's retrieved set this server has
// not executed yet, with its transaction count.
func relayPending(ctx context.Context, db *sql.DB, retrieved string) (string, int64, error) {
	var left string
	if err := db.QueryRowContext(ctx, "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)", retrieved).Scan(&left); err != nil {
		return "", 0, fmt.Errorf("bandingkan set GTID relay log: %w", err)
	}
	left = strings.ReplaceAll(left, "\n", "")
	n, err := gtidCount(left)
	return left, n, err
}

// applyRelayUnproved applies the relay log that is left, for a promote that
// rule 1a let through (checkResume), on a server that is writable already:
// what the first opening does (applyRelayLog), with one difference. When the
// applier fails, nothing is restored (replication is never started again
// over this server's own writes): the set not applied is released as
// giveUp does (logged on the job, reported in the result) and the promote
// goes on to its end. A server with no channel has nothing to apply. A
// job that is cancelled stops here, the record already marked.
func (d *Driver) applyRelayUnproved(j *jobs.Job, db *sql.DB) (int, string, error) {
	ctx := j.Context()
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return 0, "", err
	}
	if rs == nil {
		j.Logf("info", "server ini tidak punya kanal replikasi: tidak ada relay log yang diterapkan") // P272
		return 0, "", nil
	}
	_, before, err := relayPending(ctx, db, rs.RetrievedGTID)
	if err != nil {
		return 0, "", err
	}
	applied, unapplied, err := applyRelayLog(j, db)
	if err == nil {
		return applied, unapplied, nil
	}
	if ctx.Err() != nil {
		return 0, "", err
	}
	j.Logf("error", "relay log gagal diterapkan: %v", err) // P273
	left, n, perr := relayPending(context.WithoutCancel(ctx), db, rs.RetrievedGTID)
	if perr != nil {
		return 0, "", fmt.Errorf("%w; sisa relay log tidak bisa dibaca (%v); catatan promote sudah ditandai, jalankan promote lagi", err, perr) // P275
	}
	if n == 0 {
		return int(before), "", nil
	}
	return giveUp(j, before, err.Error(), left, n)
}

// applyRelayLog is step 3: it stops the receiver and waits until this
// server executed every transaction it retrieved, reporting every
// relayLogEvery. It returns how many transactions were applied, and the
// ones it gave up on: at the WAIT_FOR_EXECUTED_GTID_SET timeout, or once
// gtid_executed stood still for relayStall with the whole applier idle
// (an incomplete transaction from a master that died sending it, which
// RESET REPLICA ALL discards). An applier error fails it first.
func applyRelayLog(j *jobs.Job, db *sql.DB) (int, string, error) {
	ctx := j.Context()
	if _, err := db.ExecContext(ctx, "STOP REPLICA IO_THREAD"); err != nil {
		return 0, "", fmt.Errorf("STOP REPLICA IO_THREAD: %w", err)
	}
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return 0, "", err
	}
	if rs == nil {
		return 0, "", errNotReplica
	}
	retrieved := rs.RetrievedGTID
	pending := func() (string, int64, error) { return relayPending(ctx, db, retrieved) }
	_, before, err := pending()
	if err != nil {
		return 0, "", err
	}
	if before == 0 {
		j.Logf("info", "relay log sudah diterapkan seluruhnya")
		return 0, "", nil
	}
	j.Logf("info", "menerapkan %d transaksi relay log yang tersisa", before)
	if rs.SQLRunning != "Yes" {
		if _, err := db.ExecContext(ctx, "START REPLICA SQL_THREAD"); err != nil {
			return 0, "", fmt.Errorf("START REPLICA SQL_THREAD: %w", err)
		}
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, "", err
	}
	defer conn.Close()
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	waited := make(chan error, 1)
	go func() {
		var r sql.NullInt64
		err := conn.QueryRowContext(wctx, "SELECT WAIT_FOR_EXECUTED_GTID_SET(?, ?)", retrieved, relayWaitSec).Scan(&r)
		if err == nil && r.Int64 != 0 {
			err = errRelayWaitTimeout
		}
		waited <- err
	}()
	tick := time.NewTicker(relayLogEvery)
	defer tick.Stop()
	start := time.Now()
	lastExec, lastChange := "", start
	for {
		timedOut := false
		select {
		case <-ctx.Done():
			return 0, "", ctx.Err()
		case err := <-waited:
			waited = nil
			switch {
			case errors.Is(err, errRelayWaitTimeout):
				timedOut = true
			case err != nil && ctx.Err() == nil:
				return 0, "", fmt.Errorf("tunggu relay log diterapkan: %w", err)
			}
		case <-tick.C:
		}
		left, n, err := pending()
		if err != nil {
			return 0, "", err
		}
		if n == 0 {
			j.Logf("info", "relay log diterapkan: %d transaksi", before)
			return int(before), "", nil
		}
		rs, err := currentStatus(ctx, db)
		if err != nil {
			return 0, "", err
		}
		switch {
		case rs == nil:
			return 0, "", errNotReplica
		case rs.LastSQLErrno != 0:
			return 0, "", sqlError(rs)
		case rs.SQLRunning != "Yes":
			return 0, "", errors.New("thread SQL replika berhenti sebelum relay log selesai diterapkan")
		}
		if timedOut || time.Since(start) > time.Duration(relayWaitSec)*time.Second {
			return giveUp(j, before, fmt.Sprintf("batas waktu %d detik habis", relayWaitSec), left, n)
		}
		// Progress is any change of gtid_executed; the rest is given up
		// only once it stood still for relayStall with the coordinator
		// and every worker idle.
		exec, err := executedSet(ctx, db)
		if err != nil {
			return 0, "", err
		}
		if exec != lastExec {
			lastExec, lastChange = exec, time.Now()
		} else if time.Since(lastChange) >= relayStall {
			idle, err := applierIdle(ctx, db)
			if err != nil {
				return 0, "", err
			}
			if idle {
				return giveUp(j, before, "relay log sudah habis dibaca", left, n)
			}
		}
		msg := fmt.Sprintf("menerapkan relay log: %d dari %d transaksi, %d tersisa", before-n, before, n)
		j.Logf("info", "%s", msg)
		j.Progress(percentOf(uint64(before-n), uint64(before)), msg)
	}
}

// giveUp is applyRelayLog's closure as a function: the set that was not
// applied is logged on the job and returned; the promote goes on.
func giveUp(j *jobs.Job, before int64, why, left string, n int64) (int, string, error) {
	j.Logf("warn", "transaksi yang belum diterapkan diabaikan (%s): %s", why, left)
	return int(before - n), left, nil
}

// applierIdle reports whether the applier is idle: the coordinator (or
// the single applier thread) says it has read all the relay log and
// every worker of a multi-threaded applier waits for the coordinator.
func applierIdle(ctx context.Context, db *sql.DB) (bool, error) {
	var coordIdle, busyWorkers int
	err := db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(NAME IN ('thread/sql/replica_sql', 'thread/sql/slave_sql') AND PROCESSLIST_STATE LIKE '%has read all relay log%'), 0),
		COALESCE(SUM(NAME IN ('thread/sql/replica_worker', 'thread/sql/slave_worker')
			AND COALESCE(PROCESSLIST_STATE, '') <> 'Waiting for an event from Coordinator'), 0)
		FROM performance_schema.threads`).Scan(&coordIdle, &busyWorkers)
	if err != nil {
		return false, fmt.Errorf("baca keadaan thread SQL replika: %w", err)
	}
	return coordIdle > 0 && busyWorkers == 0, nil
}

// finishPromote is step 6, run with writes open.
func (d *Driver) finishPromote(j *jobs.Job, h Host, db *sql.DB, p proto.PromoteParams, mode string, res *proto.PromoteResult) error {
	// Past the point of no return: a cancelled job still finishes.
	ctx := context.WithoutCancel(j.Context())
	rs, err := currentStatus(ctx, db)
	if err != nil {
		return err
	}
	if rs != nil {
		for _, q := range []string{"STOP REPLICA", "RESET REPLICA ALL"} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		j.Logf("info", "konfigurasi replikasi dihapus (RESET REPLICA ALL)")
	}
	if _, err := db.ExecContext(ctx, filterStatement(nil, quoteString)); err != nil {
		return fmt.Errorf("hapus filter replikasi: %w", err)
	}
	if err := d.ensureCheckUser(ctx, j, db, p.ReplPassword); err != nil {
		return err
	}
	var set string
	if err := db.QueryRowContext(ctx, "SELECT @@global.gtid_executed, @@global.server_uuid").Scan(&set, &res.ServerUUID); err != nil {
		return fmt.Errorf("baca gtid_executed: %w", err)
	}
	res.GTIDExecuted = strings.ReplaceAll(set, "\n", "")
	// A pin in place but not surely on disk does not stop the promote's end:
	// its records are finished first, then the job says so.
	var unsynced error
	if err := d.pins.PromoteToMaster(); err != nil {
		if !errors.Is(err, ErrUnsynced) || !d.pins.RoleIs(roleMaster) {
			return fmt.Errorf("server ini sudah bisa ditulis, tetapi pin master gagal ditulis: %w", err)
		}
		unsynced = err
	}
	pr := Promoted{At: d.now().UTC(), Mode: mode, OldSource: peerKey(p.OldSource), GTIDExecuted: res.GTIDExecuted}
	res.Mode = mode
	if err := d.pins.WritePromoted(pr); err != nil {
		return fmt.Errorf("server ini sudah dipin master, tetapi catatan promosi gagal ditulis: %w", err)
	}
	if err := d.clearAfterPromote(ctx, p, res.ServerUUID, true); err != nil {
		var text *commands.ParamError
		if errors.As(err, &text) {
			return err
		}
		return fmt.Errorf("server ini sudah master, tetapi catatan promote berjalan gagal dihapus: %w", err)
	}
	// The channel is gone (RESET REPLICA ALL above): the value is released.
	d.releaseAfterPromote(ctx, db)
	if unsynced != nil {
		return fmt.Errorf(textPromotedUnsynced, unsynced)
	}
	j.Logf("info", "server ini sekarang master")
	return nil
}

// markedReadTimeout bounds the marked read of the old master in
// clearAfterPromote: its login plus about ten statements.
const markedReadTimeout = 15 * time.Second

// clearAfterPromote removes the hold record and the promote record of a
// promote that opened writes (finishPromote, and the "already promoted"
// answer). A used-nonce list that cannot be read comes back as P327 and
// nothing is removed. writable is whether this server's flags were read as
// both OFF (finishPromote has just opened them); it only picks the wording of
// P328 (P365 when not).
//
// A promote record that cannot be read hides its nonce, which the old master
// may still hold in its lock marker: the record is cleared only when that
// marker cannot name this server any more. So the old master's marker is
// read (readPeerMarked, through markerReadable): a lock marker for this
// server (selfUUID) has its nonce added to the used-nonce list first, then
// the hold and the record go without reading the record; dbp-nobody, an
// absent marker or a lock marker for another server remove both; a marker
// that cannot be read, or an old master that cannot be reached, is never
// "none": nothing is removed and the answer is P328.
func (d *Driver) clearAfterPromote(ctx context.Context, p proto.PromoteParams, selfUUID string, writable bool) error {
	err := d.pins.ClearHoldAndPromoting()
	var unread *errPromoteRecordUnreadable
	if err == nil || !errors.As(err, &unread) {
		return usedNoncesText(err)
	}
	st := readPeerMarkedFn(ctx, p.OldSource, markedReadTimeout, "")
	m, mErr := st.markerReadable()
	if mErr != nil {
		text := textPromoteRecordUnreadAfterPromote
		if !writable {
			text = textPromoteRecordUnreadAfterPromoteNotWritable
		}
		return &commands.ParamError{Msg: fmt.Sprintf(text,
			d.pins.path(PromotingFile), causeText(unread.cause, d.pins.path(PromotingFile)), peerKey(p.OldSource), mErr)}
	}
	spend := ""
	if m.Kind == markerLock && m.UUID == markerUUID(selfUUID) {
		spend = m.Nonce
	}
	return usedNoncesText(d.pins.clearHoldAndPromotingUnread(spend))
}

// textPromoteRecordNewer (P382, replaces P364) is the job log line when the
// promote record names the old master of the answered promotion but was
// written after it. The answer comes only on a server pinned master
// (promotedSince), where root's set-role master removes both records
// (Pins.SetRole, ClearHoldAndPromoting). Argument: the old master.
const textPromoteRecordNewer = "catatan promote di server ini untuk master lama %s lebih baru daripada promote yang dijawab; catatan itu " +
	"dan catatan tahan dibiarkan. Server ini sudah dipin master: bila tidak ada promote ke server ini yang masih " +
	"berjalan, hapus keduanya sebagai root di server ini dengan: sudo dbpanel agent set-role master"

// clearForPromoted is clearAfterPromote for the "already promoted" answer,
// where p.OldSource is bound only to the promoted record pr, not to the
// promote record on file. A record is cleared only when it belongs to the
// promotion pr describes (the record of a promotion is written before its
// promoted record):
//   - a readable record must name pr's old master and not be newer than pr;
//     one that names another, or was written after pr, is left with the hold,
//     and its old master comes back as left (the promotion answered here is
//     complete either way);
//   - an unreadable record is paired by the file's modification time (not
//     later than pr.At, which is stored in whole seconds) and by the hold
//     record, which when it can be read must name pr's old master. When the
//     pairing does not hold, or cannot be checked, no marker is read and
//     nothing is removed: P329.
func (d *Driver) clearForPromoted(ctx context.Context, p proto.PromoteParams, pr Promoted, selfUUID string, writable bool) (left string, err error) {
	m, ok, rerr := d.pins.ReadPromoting()
	switch {
	case rerr != nil:
		if !d.unreadRecordPairs(pr) {
			return "", &PromoteRecordKeptError{Msg: fmt.Sprintf(textPromoteRecordUnreadSetRole,
				d.pins.path(PromotingFile), causeText(rerr, d.pins.path(PromotingFile)))}
		}
	case ok && (!strings.EqualFold(m.OldSource, pr.OldSource) || m.At.After(pr.At)):
		// Another old master, or the same one but a record written after this
		// promotion: a newer promotion's, which an old NotBefore re-send must
		// not drop (the record is stored in whole seconds, like pr.At).
		return m.OldSource, nil
	}
	return "", d.clearAfterPromote(ctx, p, selfUUID, writable)
}

// unreadRecordPairs reports whether the promote record on file, which cannot
// be read, provably belongs to the promotion pr (see clearForPromoted). Any
// doubt is false.
func (d *Driver) unreadRecordPairs(pr Promoted) bool {
	fi, err := os.Stat(d.pins.path(PromotingFile))
	if err != nil || fi.ModTime().Truncate(time.Second).After(pr.At) {
		return false
	}
	h, held, err := d.pins.ReadHold()
	if err != nil {
		return false
	}
	return !held || strings.EqualFold(h.OldSource, pr.OldSource)
}

// causeText is err's text without a leading path (the texts that name the
// file already say it).
func causeText(err error, path string) string {
	s := err.Error()
	if rest, ok := strings.CutPrefix(s, path); ok {
		if t := strings.TrimLeft(rest, " :"); t != "" {
			return t
		}
	}
	return s
}

// markerUUID is a server_uuid as a marker names it: 32 lower-case hex digits.
func markerUUID(uuid string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(uuid), "-", ""))
}

// ensureCheckUser makes the check login for this server when no row of it
// exists, on this server only (no binary log): a replica made from the old
// master already has it. It holds replUserMu like mysql.ensureCheckAccount,
// so a concurrent one can neither make the login twice nor put
// super_read_only back after the promotion opened writes (its lift's
// restore). Lock order: promoteMu (when the caller holds it), then
// replUserMu; ensureCheckAccount never takes promoteMu.
func (d *Driver) ensureCheckUser(ctx context.Context, j *jobs.Job, db *sql.DB, password string) error {
	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	hosts, err := checkLoginHosts(ctx, db)
	if err != nil {
		return err
	}
	if len(hosts) > 0 {
		j.Logf("info", "login pemeriksaan %s sudah ada", checkUserName)
		return nil
	}
	if err := d.makeCheckLoginLocal(ctx, j.Logf, db, password); err != nil {
		return err
	}
	j.Logf("info", "login pemeriksaan %s@'%%' dibuat", checkUserName)
	return nil
}
