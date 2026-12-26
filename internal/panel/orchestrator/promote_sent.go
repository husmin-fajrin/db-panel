package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A promote whose mysql.promote was sent, outcome unknown (spec 5.2 row 5):
// the panel settles it only from evidence read at the candidate, never
// from a read-only mysql.status alone, and never concludes "nothing
// happened" while the candidate's agent may still open writes.

// agentPromoteJobBound is the sum of the bounds of every step of the
// agent's mysql.promote job, from the request being read to its end; its
// comment lists each part with file and line (internal/agent/...) in
// agent 0.2.0 (main 8caee75): bound B is used only for a job sent to an
// agent from before the "permintaan promote" field (spec 5.2). The
// job's own context has no deadline (jobs/runner.go:179, WithCancel), so
// this sum is its bound. A statement is bounded by the admin connection's
// read timeout (K18); a new connection by its dial timeout plus one
// statement for its handshake.
//
// The parts, as the agent defines them (TestPromoteJobBoundParts in
// internal/agent/drivers/mysql reads the lines between the markers and
// compares each value with the agent's):
//
// bound-parts:
//
//	adminReadTimeout = 10m (drivers/mysql/conn.go:53, DSN ReadTimeout)
//	adminDialTimeout = 5s (drivers/mysql/conn.go:52, DSN Timeout)
//	requestTimeout = 10m (agent/session.go:21, the request's context)
//	emergencyProbes = 3 (drivers/mysql/promote.go:51)
//	probeSpacing = 10s (drivers/mysql/promote.go:58)
//	peerTimeout = 5s (drivers/mysql/peer.go:26)
//	relayWaitSec = 600 (drivers/mysql/promote.go:63)
//	relayLogEvery = 5s (drivers/mysql/promote.go:69)
//	restoreTimeout = 30s (drivers/mysql/dump.go:31)
//	liftLockWait = 10s (drivers/mysql/lift.go:31)
//
// :bound-parts
//
// The steps and what bounds them:
//   - the handler, request read to job start (promote.go:75-168): every
//     ctx-aware part under requestTimeout; the promoteMu wait of
//     releaseForPromote (startlock_guard.go:507) is not ctx-aware, its
//     holders are other requests read before it whose context ends by
//     then, plus their ctx-free tails: 2 × requestTimeout;
//   - openAdmin and the read_only read (promote.go:222,229): 1 dial, 2
//     statements; currentStatus (promote.go:322): 1;
//   - the old master's check (promote.go:387-435): emergency 3 probes 10 s
//     apart, 5 s each (35 s) then 1 statement; planned one 5 s read then 1
//     statement: 35 s + 1 statement;
//   - the relay log (promote.go:492-613): 4 statements, 1 dial and its
//     handshake, and the loop: it ends at the first check past
//     relayWaitSec; the last iteration that passes the check can run 2
//     more statements, the next one 2 before it ends, with two ticks of
//     relayLogEvery: 600 s + 10 s + 1 dial + 9 statements;
//   - the re-check (promote.go:355,465-483): 5 s + 1 statement;
//   - STOP REPLICA and the two SET PERSIST (promote.go:367-378): 3
//     statements, a failure's START REPLICA within restoreTimeout;
//   - finishPromote (promote.go:632-671, users.go:281-366, lift.go): 21
//     statements and 4 dials; the replUserMu wait (a ensureCheckAccount
//     request: requestTimeout + restoreTimeout); the lift gate's mutex
//     (another opener's begin or end: 2 statements + liftLockWait +
//     restoreTimeout), its file lock (liftLockWait), its end
//     (restoreTimeout).
//
// In all: 40 statements × adminReadTimeout (400 min), 6 dials ×
// adminDialTimeout (30 s), 2 × requestTimeout (20 min) for the handler
// and 1 × requestTimeout (10 min) for replUserMu, peers 35 s + 5 s,
// relay 600 s + 2 × 5 s, 4 × restoreTimeout, 2 × liftLockWait:
// 443 min 40 s. The marker file (promote.go:364) and the pin files are
// local writes without a timer.
const agentPromoteJobBound time.Duration = 40*10*time.Minute + 6*5*time.Second +
	2*10*time.Minute + 10*time.Minute +
	(3*5*time.Second + 2*10*time.Second) + 5*time.Second +
	(600*time.Second + 2*5*time.Second) +
	4*30*time.Second + 2*10*time.Second

// promoteUnansweredBound is bound B: max(30 minutes, 2 ×
// agentPromoteJobBound). A start call of mysql.promote nobody answered,
// to an agent that does not say whether it holds a promote request
// (0.2.0), counts as ended only once B passed since it was sent.
const promoteUnansweredBound time.Duration = max(30*time.Minute, 2*agentPromoteJobBound)

// sentStatusRead bounds the candidate's mysql.status (and job.status) a
// verdict reads.
const sentStatusRead = 10 * time.Second

// sentVerdict is what the candidate says about a sent mysql.promote.
type sentVerdict int

const (
	// sentWritable: the candidate opened writes (read_only OFF), past the
	// point of no return.
	sentWritable sentVerdict = iota + 1
	// sentOver: both flags ON, and its agent job is proven ended.
	sentOver
	// sentUnreadable: the candidate could not be read.
	sentUnreadable
	// sentRunning: both flags ON, and its agent job may still run.
	sentRunning
	// sentHalfLocked: the candidate read read_only ON with
	// super_read_only OFF, not the state the evidence was written for
	// (whether the promote opened it is unknown); treated as unreadable,
	// worded P45.
	sentHalfLocked
)

// promoteSentAt is when mysql.promote of j (state st) was last sent:
// PromoteSentAt, or for a job of 0.2.0, which stored none, its last update
// as K17 reads it: FinishedAt, else StartedAt, else CreatedAt.
func promoteSentAt(j store.Job, st jobState) time.Time {
	switch {
	case st.PromoteSentAt != nil:
		return *st.PromoteSentAt
	case j.FinishedAt != nil:
		return *j.FinishedAt
	case j.StartedAt != nil:
		return *j.StartedAt
	}
	return j.CreatedAt
}

// holdsPromoteJob reports whether st holds the id of a mysql.promote
// agent job.
func holdsPromoteJob(st jobState) bool {
	return st.AgentJobID != "" && st.AgentCmd == "mysql.promote"
}

// promoteUnanswered reports whether the last start call of mysql.promote
// of st was not answered with a job id: PromoteUnanswered, or, for a job
// of 0.2.0 (sent without PromoteSentAt), holding no mysql.promote job id.
func promoteUnanswered(st jobState) bool {
	if st.PromoteSentAt == nil {
		return !holdsPromoteJob(st)
	}
	return st.PromoteUnanswered
}

// promoteSentVerdict reads the candidate of j (state st, mysql.promote
// sent, not past the point of no return) and says what its evidence is
// (spec 5.2 row 5); the time is when B passes since the send (T14b).
// mysql.status within sentStatusRead: unreadable; writable when read_only
// is OFF (appsWrite), whatever super_read_only says; half-locked when
// read_only is ON and super_read_only OFF; only both ON (noWrites) reach
// the evidence: PromoteRequest true running (it beats every other evidence),
// false over; without the field (an agent of 0.2.0): a held job id is
// over when job.status says it ended failed or canceled, or the agent no
// longer knows it (CodeBadParams), and writable when it says succeeded
// (the job opened writes; never over, whatever the flags read after it),
// running otherwise; an unanswered start is over only once B passed since
// it was sent (a send time in the future, a clock set back, is not); and a
// start answered whose job id was forgotten (agentJobEnded: the panel saw
// it end) is over.
//
// A held job id's job.status is read before mysql.status, the order the
// agent's own flag follows (final review M-2): a job that opens writes
// and ends between the two reads is read writable, never "ended" with
// both flags read ON before it ended.
func (r *Runner) promoteSentVerdict(ctx context.Context, j store.Job, st jobState) (sentVerdict, time.Time) {
	rd := r.promoteSentRead(ctx, j, st)
	return rd.verdict, rd.over
}

// sentReading is a verdict with what the candidate's agent reported when
// it was read: what failSentOver words the answer of a job proven over
// with (reported).
type sentReading struct {
	verdict  sentVerdict
	over     time.Time
	reported sentReport
	// cand is the candidate's mysql.status as read; candRead is false when
	// the read failed. candWritable: it read read_only OFF just now (the
	// state the sent box (D16b) is about; a verdict writable only by a
	// succeeded agent job is not it).
	cand         proto.MySQLStatus
	candRead     bool
	candWritable bool
}

// sentReport says what the candidate's reading of an over verdict adds:
// nothing (T13, T13b), a promote record or a hold (P186), or a role pin of
// quarantine (P186 in its quarantine form, which wins).
type sentReport int

const (
	reportNothing sentReport = iota
	reportHeld
	reportQuarantined
)

// candidateReport is what the candidate's mysql.status cs (read just now)
// and its live report say about a server that may hold writes of its own:
// a promote record (PromoteOldSource) or a hold (HeldSince) in the first,
// a role pin of quarantine in the Monitor's live report in the second.
func (r *Runner) candidateReport(candidate int64, cs proto.MySQLStatus) sentReport {
	if v, live := r.liveView(candidate); live && v.Snap != nil && v.Snap.RolePin == store.RoleQuarantined {
		return reportQuarantined
	}
	if cs.PromoteOldSource != "" || cs.HeldSince != 0 {
		return reportHeld
	}
	return reportNothing
}

// promoteSentRead is promoteSentVerdict with the candidate's report.
func (r *Runner) promoteSentRead(ctx context.Context, j store.Job, st jobState) sentReading {
	sent := promoteSentAt(j, st)
	over := sent.Add(promoteUnansweredBound)
	var job sentJob
	if holdsPromoteJob(st) && !promoteUnanswered(st) {
		job = r.readSentJob(ctx, st)
	}
	sctx, cancel := context.WithTimeout(ctx, sentStatusRead)
	var cs proto.MySQLStatus
	err := r.d.Hub.Call(sctx, st.CandidateServerID, "mysql.status", nil, &cs)
	cancel()
	// ended is an over verdict, with what the candidate reported.
	ended := func() sentReading {
		return sentReading{verdict: sentOver, over: over, reported: r.candidateReport(st.CandidateServerID, cs),
			cand: cs, candRead: err == nil}
	}
	other := func(v sentVerdict) sentReading {
		return sentReading{verdict: v, over: over, cand: cs, candRead: err == nil,
			candWritable: err == nil && appsWrite(cs.ReadOnly)}
	}
	switch {
	case err != nil:
		return other(sentUnreadable)
	case appsWrite(cs.ReadOnly):
		return other(sentWritable)
	case !noWrites(cs.ReadOnly, cs.SuperReadOnly):
		// read_only ON, super_read_only OFF: not the state the evidence
		// below was written for; never over.
		return other(sentHalfLocked)
	case cs.PromoteRequest != nil:
		if *cs.PromoteRequest {
			return other(sentRunning)
		}
		return ended()
	}
	if promoteUnanswered(st) {
		if d := r.now().Sub(sent); d >= 0 && d >= promoteUnansweredBound {
			return ended()
		}
		return other(sentRunning)
	}
	if !holdsPromoteJob(st) {
		return ended()
	}
	switch job {
	case sentJobEnded:
		return ended()
	case sentJobSucceeded:
		return other(sentWritable)
	}
	return other(sentRunning)
}

// sentJob is what job.status says of a sent promote's agent job.
type sentJob int

const (
	// sentJobRunning: running, or not read (it may still run).
	sentJobRunning sentJob = iota
	// sentJobEnded: failed or canceled, or unknown to the agent
	// (CodeBadParams: it restarted).
	sentJobEnded
	// sentJobSucceeded: it ended having opened writes.
	sentJobSucceeded
)

// readSentJob reads job.status of st's mysql.promote agent job within
// sentStatusRead.
func (r *Runner) readSentJob(ctx context.Context, st jobState) sentJob {
	jctx, cancel := context.WithTimeout(ctx, sentStatusRead)
	defer cancel()
	var s proto.JobStatus
	err := r.d.Hub.Call(jctx, st.AgentServerID, "job.status", proto.JobIDParams{JobID: st.AgentJobID}, &s)
	var pe *proto.Error
	switch {
	case errors.As(err, &pe) && pe.Code == proto.CodeBadParams:
		return sentJobEnded
	case err != nil, s.State == "running":
		return sentJobRunning
	case s.State == "succeeded":
		return sentJobSucceeded
	}
	return sentJobEnded
}

// Codes and tails of PromoteSentError.
const (
	PromoteSentOverEmergency = "over_emergency"
	PromoteSentOverPlanned   = "over_planned"
	// PromoteSentOverPlannedBox is T13b's place when the decision box of
	// the job applies (unsentBoxHolds): P172.
	PromoteSentOverPlannedBox = "over_planned_box"
	// PromoteSentOverHeld and PromoteSentOverQuarantined are P186 (in its
	// quarantine form): the candidate's agent reports a promote record or
	// a hold, or its pin reads quarantine.
	PromoteSentOverHeld        = "over_held"
	PromoteSentOverQuarantined = "over_quarantined"
	PromoteSentUnreadable      = "unreadable"
	PromoteSentRunning         = "running"
	PromoteSentChanged         = "changed"
	PromoteSentHalfLocked      = "half_locked"
	// PromoteSentInvalid is P199 (decideSent returned Invalid), PromoteSentAsked
	// P278 (Ulangi met a box) and PromoteSentBoxChanged P279 ("Teruskan
	// promote" met another state than its box): D16b.
	PromoteSentInvalid = "invalid"
	PromoteSentAsked   = "asked"
	// PromoteSentPinUnmatched is P291: the old master's quarantine source is
	// not the candidate and no newer promotion exists; Text carries it.
	PromoteSentPinUnmatched = "pin_unmatched"
	PromoteSentBoxChanged   = "box_changed"
	// PromoteSentCancelChanged is P281 ("Batalkan promote" met another state
	// than its box) and PromoteSentCancelled P146 (the promote ended as
	// cancelled, answered to the Ulangi that found the candidate held): D17.
	PromoteSentCancelChanged = "cancel_changed"
	PromoteSentCancelled     = "cancelled"

	PromoteSentTailPlannedLocked     = "planned_locked"
	PromoteSentTailOldMasterLocked   = "old_master_locked"
	PromoteSentTailOldMasterUnlocked = "old_master_unrecorded"
)

// Texts of a sent promote's Ulangi (spec 5.11; P6 is not in the spec).
const (
	// textSentOverEmergency is T13.
	textSentOverEmergency = "Promote darurat ini belum membuka master baru: kandidat %s masih baca-saja. Pekerjaan ini " +
		"digagalkan; tidak ada yang berubah. Mulai promote darurat baru dari halaman master."
	// textSentOverPlanned is T13b. It is stored as the job's error, before
	// the lock is asked to open and whatever becomes of it later, so it
	// names no button: the page has the ones that work.
	textSentOverPlanned = `Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Muat ` +
		`ulang halaman pekerjaan ini: langkah berikutnya, juga untuk membuka master bila masih terkunci, ada di sana.`
	// textSentOverPlannedBox is P172 (not in the design; ruling R114 item 3):
	// the answer of a planned promote proven not to have changed the
	// candidate while the decision box applies to it (the master stays
	// locked beside a candidate holding transactions of its own). It names
	// no button: the page of this job shows the box.
	textSentOverPlannedBox = "Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. " +
		"Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
	// textSentOverHeld is P186 (not in the design; the story of a candidate
	// open before the promote ended): the answer of a promote proven not to
	// have run while the candidate's agent reports a promote record or a
	// hold. It names no button the page may not have: the candidate's
	// replica page shows its state.
	textSentOverHeld = "Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja, tetapi agent-nya melaporkan server itu " +
		"ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master " +
		"yang terdaftar tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya."
	// textSentOverQuarantined is P186, quarantine form: the candidate's pin
	// reads quarantine.
	textSentOverQuarantined = `Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja dan dipin karantina di servernya, ` +
		`jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Untuk membuang ` +
		`isi %s dan menyalinnya ulang dari master: "Resync ulang" di halaman replikanya, disetujui di server itu dengan ` +
		`perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu dipin ` +
		`karantina tanpa sumber, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, ` +
		`dengan alamat master sekarang, lalu ulangi. Untuk membatalkan karantina itu: sudo dbpanel agent ` +
		`set-role replica di server itu, lalu lihat halaman replikanya.`
	// textSentUnreadable is T14.
	textSentUnreadable = `Kandidat %s belum bisa dibaca, jadi panel belum tahu apakah ia sudah menerima tulisan. Tidak ada ` +
		`yang diubah. Tekan "Ulangi dari tahap ini" lagi sesudah agent kandidat tersambung.`
	// textSentRunning is T14b: the candidate, when the panel takes the
	// agent job as ended.
	textSentRunning = `Pekerjaan promote di kandidat %s masih berjalan, atau belum terbukti berakhir. Tidak ada yang ` +
		`diubah. Tunggu sebentar, lalu tekan "Ulangi dari tahap ini" lagi. Bila agent kandidat tidak melaporkannya, panel ` +
		`menganggapnya berakhir pukul %s.`
	// textSentTailPlanned is T14t.
	textSentTailPlanned = "Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali, buka master di " +
		"servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat bukan master dan " +
		"tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati."
	// textSentTailOldMaster is T14u.
	textSentTailOldMaster = "Master lama %s sudah kembali dan masih baca-saja oleh kunci promote terencana sebelumnya. " +
		"Bila kandidat promote darurat ini tidak akan kembali, buka master lama itu di servernya: sudo dbpanel agent " +
		"unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat promote darurat ini dan kandidat promote " +
		"terencana sebelumnya bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di servernya " +
		"sendiri, atau host-nya mati."
	// textSentHalfLocked is P45, reworded as P120 (final review web M3,
	// panelcore M6): the candidate read read_only ON, super_read_only OFF.
	// "Kunci kembali" is on its replica page, hidden while another job
	// runs on the candidate or it is flagged "needs upgrade" until its
	// next report.
	textSentHalfLocked = `Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel ` +
		`belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, ` +
		`tekan "Kunci kembali" di halaman replika kandidat (bila tombol itu belum ada, tunggu pekerjaan lain di kandidat ` +
		`itu selesai atau laporan berikutnya masuk), lalu tekan "Ulangi dari tahap ini" lagi.`
	// textSentTailOldMasterUnlocked is P47: T14u for an old master the
	// panel holds no planned promote's lock record of.
	textSentTailOldMasterUnlocked = "Master lama %s sudah kembali dan masih baca-saja. Bila kandidat promote darurat ini " +
		"tidak akan kembali, buka master lama itu di servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya " +
		"sesudah Anda memastikan kandidat promote darurat ini bukan master dan tidak akan menjadi master: MySQL-nya " +
		"terbaca baca-saja di servernya sendiri, atau host-nya mati."
	// textSentChanged is P6.
	textSentChanged = "Keadaan pekerjaan ini berubah selagi panel memeriksa kandidat; muat ulang halaman ini."
)

// PromoteSentError is "Ulangi" of a sent promote that could not continue.
type PromoteSentError struct {
	Code      string    // over_emergency (T13) | over_planned (T13b) | over_planned_box (P172) | over_held (P186) | over_quarantined (P186, quarantine form) | unreadable (T14) | half_locked (P45) | running (T14b) | changed (P6)
	Candidate string    // server names
	Over      time.Time // running: when the panel takes the agent job as ended
	By        string    // cancelled: the operator who chose "Batalkan promote"
	Tail      string    // "" | planned_locked (T14t, Master) | old_master_locked (T14u, Master) | old_master_unrecorded (P47, Master)
	Master    string
	Text      string // pin_unmatched: P291 as the box shows it
}

func (e *PromoteSentError) Error() string {
	var s string
	switch e.Code {
	case PromoteSentPinUnmatched:
		return e.Text
	case PromoteSentOverEmergency:
		return fmt.Sprintf(textSentOverEmergency, e.Candidate)
	case PromoteSentOverPlanned:
		return fmt.Sprintf(textSentOverPlanned, e.Candidate)
	case PromoteSentOverPlannedBox:
		return fmt.Sprintf(textSentOverPlannedBox, e.Candidate)
	case PromoteSentOverHeld:
		return fmt.Sprintf(textSentOverHeld, e.Candidate, e.Master, e.Candidate)
	case PromoteSentOverQuarantined:
		return fmt.Sprintf(textSentOverQuarantined, e.Candidate, e.Master, e.Candidate)
	case PromoteSentChanged:
		return textSentChanged
	case PromoteSentInvalid:
		return fmt.Sprintf(textSentInvalid, e.Master)
	case PromoteSentAsked:
		return textSentAsked
	case PromoteSentBoxChanged:
		return textSentBoxChanged
	case PromoteSentCancelChanged:
		return textCancelChanged
	case PromoteSentCancelled:
		return fmt.Sprintf(textCancelLog, e.By, e.Candidate, e.Master, e.Candidate)
	case PromoteSentRunning:
		s = fmt.Sprintf(textSentRunning, e.Candidate, e.Over.Local().Format("02-01-2006 15:04:05"))
	case PromoteSentHalfLocked:
		s = fmt.Sprintf(textSentHalfLocked, e.Candidate)
	default:
		s = fmt.Sprintf(textSentUnreadable, e.Candidate)
	}
	switch e.Tail {
	case PromoteSentTailPlannedLocked:
		s += " " + fmt.Sprintf(textSentTailPlanned, e.Master)
	case PromoteSentTailOldMasterLocked:
		s += " " + fmt.Sprintf(textSentTailOldMaster, e.Master)
	case PromoteSentTailOldMasterUnlocked:
		s += " " + fmt.Sprintf(textSentTailOldMasterUnlocked, e.Master)
	}
	return s
}

// PlannedLockTail is T14t for master: the tail of the master page's text
// for a sent planned promote whose lock record stands (P46).
func PlannedLockTail(master string) string { return fmt.Sprintf(textSentTailPlanned, master) }

// sentTail is the tail of T14, P45 and T14b for j (K19), computed without
// an agent call: a planned job whose lock record stands T14t; an
// emergency job whose old master is connected and reads Terkunci T14u
// while the panel holds a planned promote's lock record of it, P47
// without one. Neither when unlock-master, the command both name, would
// refuse there for the old master's role pin (it runs only on a server
// pinned master): pinned quarantined, another role, or a pin its agent
// cannot read. An agent that reports no pin at all is taken as pinned
// master, its role in the panel.
func (r *Runner) sentTail(j store.Job, st jobState) (string, error) {
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	switch j.Kind {
	case KindPromotePlanned:
		recs, err := r.LockRecords(master)
		if err != nil {
			return "", err
		}
		for _, rec := range recs {
			if rec.JobID == j.ID {
				return PromoteSentTailPlannedLocked, nil
			}
		}
	case KindPromoteEmergency:
		v, ok := r.view(master)
		if !ok || !r.d.Hub.IsOnline(master) || v.Status.Code != monitor.StatusLocked || !pinnedMasterOrUnreported(v) {
			return "", nil
		}
		recs, err := r.LockRecords(master)
		if err != nil {
			return "", err
		}
		if len(recs) > 0 {
			return PromoteSentTailOldMasterLocked, nil
		}
		return PromoteSentTailOldMasterUnlocked, nil
	}
	return "", nil
}

// pinnedMasterOrUnreported reports whether v's agent reports its role
// pinned master, or reports no pin at all (no pin field, no pin error).
func pinnedMasterOrUnreported(v monitor.View) bool {
	if v.Snap == nil {
		return false
	}
	return v.Snap.RolePin == "master" || (v.Snap.RolePin == "" && v.Snap.PinError == "")
}

// pinnedQuarantined reports whether v's agent reports its role pinned
// quarantined, with no pin error.
func pinnedQuarantined(v monitor.View) bool {
	return v.Snap != nil && v.Snap.PinError == "" && v.Snap.RolePin == pinQuarantined
}

// sentRetry is the verdict a Retry of a sent promote job read before
// startMu: the job as it was read, and ok when one was read.
type sentRetry struct {
	job     store.Job
	verdict sentVerdict
	over    time.Time
	ok      bool
	// box: the verdict is over and the job's decision box applies once it
	// is recorded not sent (unsentBoxHolds, read before startMu).
	box bool
	// reported: the verdict is over and the candidate's agent reported a
	// promote record or a hold, or its role pin read quarantine (P186).
	reported sentReport
	// heldSince: the candidate reported the hold record (HeldSince not
	// zero): the proof "Batalkan promote" waits for after an unanswered
	// hold command (D17).
	heldSince bool
	// facts: the verdict is writable (the candidate read read_only OFF) and
	// the old master was read after it: decideSent's input and answer (D16b).
	facts   sentFacts
	factsOK bool
}

// sentRetryVerdict reads, before startMu, the verdict of a failed or
// partial promote job whose mysql.promote was sent and that is not past
// the point of no return; ok is false for any other job.
//
// At most one such read per job is in flight (PC-2): "Ulangi" needs no
// password, so a second press while the reads run answers errBusy and
// reads nothing.
func (r *Runner) sentRetryVerdict(jobID string) (sentRetry, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || !isPromote(j.Kind) || (j.Status != store.JobFailed && j.Status != store.JobPartial) {
		return sentRetry{}, nil
	}
	st, ok := sentNotPast(j)
	if !ok {
		return sentRetry{}, nil
	}
	release, err := r.flight("retry:" + jobID)
	if err != nil {
		return sentRetry{}, err
	}
	defer release()
	rd := r.promoteSentRead(r.base, j, st)
	v := rd.verdict
	sr := sentRetry{job: j, verdict: v, over: rd.over, ok: true, reported: rd.reported, heldSince: rd.cand.HeldSince != 0}
	if v == sentOver && j.Kind == KindPromotePlanned {
		// An unreadable state is no box: the answer is T13b, as it was.
		sr.box, _ = r.unsentBoxHolds(jobID)
	}
	if v == sentWritable && rd.candWritable {
		// The old master is read live before the send: the table of
		// Perilaku 4 decides whether to send, ask or only tell.
		ms, merr := r.readOldMaster(r.base, sentMaster(j, st))
		sr.facts, sr.factsOK = r.sentInputs(j, st, rd.cand, ms, merr), true
	}
	return sr, nil
}

// sentNotPast is j's state when j's mysql.promote was sent and it is not
// past the point of no return.
func sentNotPast(j store.Job) (jobState, bool) {
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return st, false
	}
	return st, st.PromoteSent && !st.PastPoint
}

// settleSentRetry applies sr, the verdict read for j before startMu, to
// the Retry of j, a promote job whose mysql.promote was sent and that is
// not past the point of no return; callers hold startMu. The job read
// again must be the one the verdict was read for (P6). Writable: the
// point of no return is stored and the Retry goes on (no token, no gate);
// the returned job is the one stored. Over: the job is stored not sent
// first (or nothing changes), then failed with its promotion, and T13 or
// T13b is returned; undo, when set, lifts a planned promotion's lock
// after startMu is released (the master is marked in flight until then).
// Unreadable, half-locked and running refuse with T14, P45 and T14b,
// changing nothing.
func (r *Runner) settleSentRetry(j store.Job, st jobState, sr sentRetry, chosen *sentChoice) (store.Job, func(), error) {
	if !sr.ok || sr.job.ParamsJSON != j.ParamsJSON || sr.job.Status != j.Status || sr.job.CurrentStep != j.CurrentStep {
		return j, nil, &PromoteSentError{Code: PromoteSentChanged}
	}
	cand := r.nameOf(st.CandidateServerID)
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	if chosen != nil && (sr.verdict != sentWritable || !sr.factsOK) {
		// "Teruskan promote" of a box that no longer stands: nothing is
		// sent and nothing changes.
		return j, nil, &PromoteSentError{Code: PromoteSentBoxChanged, Master: r.nameOf(master)}
	}
	switch sr.verdict {
	case sentWritable:
		if sr.factsOK {
			var err error
			if j, err = r.applySentDecision(j, st, sr.facts, chosen); err != nil {
				return j, nil, err
			}
		}
		// Not recorded as the point of no return: that comes from the
		// result of the mysql.promote job this attempt sends, and until
		// then every Ulangi reads the candidate again.
		r.appendJobLog(j.ID, "warn", "Kandidat sudah menerima tulisan: promote dilanjutkan tanpa membuka kunci master.")
		return j, nil, nil
	case sentOver:
		if st.CancelChosen && sr.heldSince {
			// "Batalkan promote" whose hold went unanswered: the candidate
			// now reads locked and holding (D17).
			j, err := r.failSentCancelled(j, st, st.CancelBy)
			if err == nil {
				err = &PromoteSentError{Code: PromoteSentCancelled, Candidate: cand, Master: r.nameOf(master), By: st.CancelBy}
			}
			return j, nil, err
		}
		return r.failSentOver(j, st, cand, master, sr.box, sr.reported)
	}
	tail, err := r.sentTail(j, st)
	if err != nil {
		return j, nil, err
	}
	if j.Kind == KindPromoteEmergency && !st.SawOldMasterRelocked &&
		(tail == PromoteSentTailOldMasterLocked || tail == PromoteSentTailOldMasterUnlocked) {
		// T14u's tail applies: the old master is back and read-only. A
		// later read of it writable is evidence it was opened after the
		// send (an emergency promote's old master was away, so a writable
		// report before this proves nothing). Not stored: no evidence ever
		// arises, the safe side.
		st.SawOldMasterRelocked = true
		if b, err := json.Marshal(st); err != nil {
			r.log.Warn("old master relocked not stored", "job", j.ID, "err", err)
		} else if err := r.d.Store.SetJobParams(j.ID, string(b)); err != nil {
			r.log.Warn("old master relocked not stored", "job", j.ID, "err", err)
		}
	}
	e := &PromoteSentError{Code: PromoteSentUnreadable, Candidate: cand, Tail: tail, Master: r.nameOf(master)}
	switch sr.verdict {
	case sentRunning:
		e.Code, e.Over = PromoteSentRunning, sr.over
	case sentHalfLocked:
		e.Code = PromoteSentHalfLocked
	}
	return j, nil, e
}

// storeSentFailed records j, a sent promote proven to have changed nothing at
// the candidate (or ended by "Batalkan promote"), "not sent" and failed with
// text, and its promotion failed, in one store transaction
// (store.FailSentPromote, through the failSentStore seam), and logs text at
// level. It returns the job and the state as stored. When the transaction
// fails nothing has changed: the job is still partial or failed and stored
// sent (P6 when the job changed meanwhile).
func (r *Runner) storeSentFailed(j store.Job, st jobState, text, level string) (store.Job, jobState, error) {
	st.PromoteSent, st.PromoteUnanswered, st.PromoteSentAt = false, false, nil
	st.ContinueStanding, st.ContinueChosen = false, false
	st.CancelChosen, st.CancelBy = false, ""
	st.OldMasterOpenedAt, st.SawOldMasterRelocked = nil, false
	b, err := json.Marshal(st)
	if err != nil {
		return j, st, err
	}
	fail := r.d.Store.FailSentPromote
	if r.failSentStore != nil {
		fail = r.failSentStore
	}
	if err := fail(j.ID, j.ParamsJSON, string(b), j.CurrentStep, text, st.PromotionID, r.now()); err != nil {
		if errors.Is(err, store.ErrJobChanged) {
			return j, st, &PromoteSentError{Code: PromoteSentChanged}
		}
		return j, st, err
	}
	j.ParamsJSON = string(b)
	r.appendJobLog(j.ID, level, text)
	r.d.Publish("job_update", map[string]any{"id": j.ID, "kind": j.Kind, "server_id": j.ServerID,
		"status": store.JobFailed, "step": j.CurrentStep, "error": text})
	return j, st, nil
}

// failSentOver fails j, whose mysql.promote is proven to have changed
// nothing at the candidate (sentOver). The job's params ("not sent"), its
// status (failed, with T13 or T13b) and its promotion's status (failed)
// are written in one store transaction (store.FailSentPromote, through
// the failSentStore seam): when it fails nothing has changed, the job is
// still partial or failed and stored sent, the master stays locked, and
// the next Ulangi reads the candidate again (P6 when the job changed
// meanwhile). Only after it is the lock of a planned promotion lifted, by
// promoteUndo after startMu, with the master marked in flight meanwhile
// (P11 for its other actions); an unlock that fails leaves the lock
// record standing, and the job's page, which T13b names, offers what
// works then.
func (r *Runner) failSentOver(j store.Job, st jobState, cand string, master int64, box bool, reported sentReport) (store.Job, func(), error) {
	e := &PromoteSentError{Code: PromoteSentOverEmergency, Candidate: cand}
	if j.Kind == KindPromotePlanned {
		e.Code = PromoteSentOverPlanned
	}
	switch {
	case j.Kind == KindPromotePlanned && box:
		// The decision box applies (P172): the candidate holds
		// transactions of its own beside the locked master, whatever its
		// agent reports (a hold that "Buka master" put on it included).
		// T13b names "Buka kunci promote", which the master would refuse.
		e.Code = PromoteSentOverPlannedBox
	case reported == reportQuarantined:
		e.Code, e.Master = PromoteSentOverQuarantined, r.nameOf(master)
	case reported == reportHeld:
		// T13 says nothing changed, which a candidate holding a promote
		// record or a hold of its own may not be.
		e.Code, e.Master = PromoteSentOverHeld, r.nameOf(master)
	}
	j, st, err := r.storeSentFailed(j, st, e.Error(), "warn")
	if err != nil {
		return j, nil, err
	}
	if j.Kind != KindPromotePlanned || !st.LockTried {
		return j, nil, e
	}
	r.unlocking[master] = true
	jr := &jobRun{r: r, job: j, st: st, idx: j.CurrentStep}
	undo := func() {
		defer func() {
			r.startMu.Lock()
			delete(r.unlocking, master)
			r.startMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(r.base, cancelTimeout+r.unlockTimeout)
		defer cancel()
		jr.promoteUndo(ctx)
	}
	return j, undo, e
}
