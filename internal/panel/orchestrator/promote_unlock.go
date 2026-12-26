package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// "Buka kunci promote" (spec 5.2): the operator's own action that asks the
// master's agent to lift the promote lock a failed or canceled planned
// promotion left behind, with the candidate's credential (the agent checks
// that the candidate is still a read-only replica, and every replica the
// lock lists). No password and no gate: it only gives writes back to a
// healthy master, the agent checks, and a password here would lengthen a
// write stop the panel made itself. It is never sent for a job whose
// mysql.promote was sent (the candidate may be opening writes), nor for a
// job a newer promotion of its topology superseded (it could open the old
// master beside the new one).

// Texts of the action (spec 5.11; P1 and P2 are not in the spec).
const (
	// textUnlockSent is P1.
	textUnlockSent = `Perintah promote pekerjaan ini sudah dikirim ke kandidat, jadi kunci promote tidak dibuka dari panel. ` +
		`Tekan "Ulangi dari tahap ini" pada pekerjaan ini; panel memeriksa kandidat dulu.`
	textUnlockRunning = "promote masih berjalan; tunggu sampai selesai"
	// textUnlockSuperseded is T11s.
	textUnlockSuperseded = "Kunci promote ini tidak dibuka dari panel: topologi ini sudah promote lagi sejak pekerjaan ini, " +
		"atau server itu bukan lagi masternya. Server itu ditangani sebagai master lama di halamannya."
	// textUnlockNewerOpen is T11t; %s is the newer promotion's job.
	textUnlockNewerOpen = "Kunci promote ini tidak dibuka dari panel selagi promote yang lebih baru di topologi ini belum " +
		"tuntas. Selesaikan dulu pekerjaan promote %s."
	// textUnlockOpened is T10.
	textUnlockOpened = "Kunci promote di master %s dibuka; aplikasi bisa menulis lagi."
	// textUnlockNotLocked is T10b.
	textUnlockNotLocked = `Master %s tidak sedang dikunci untuk promote; tidak ada yang dibuka. Bila master masih berstatus ` +
		`"Terkunci", sebabnya lain: tekan "Buka kunci master".`
	// textUnlockNoResync is the end of T11 and T11b, from "Jangan Resync
	// kandidat" on.
	textUnlockNoResync = "Jangan Resync kandidat selama master masih terkunci. Bila Anda yakin kandidat tidak dipromosikan " +
		"dan tidak ada replika lain yang sudah menjadi master, buka di server master: sudo dbpanel agent unlock-master"
	// textUnlockOffline is T11b without its end.
	textUnlockOffline = "Agent master %s tidak tersambung, jadi panel tidak bisa membuka kuncinya. Sambungkan agent itu lalu " +
		"tekan lagi. "
	// textUnlockRefused starts T11, T11c and T11d; the agent's words follow.
	textUnlockRefused = "Agent master %s tidak membuka kunci. %s. "
	// textUnlockCandidateWritable is the end of T11c.
	textUnlockCandidateWritable = "Kandidat %s terbaca bisa ditulis dan mungkin sudah menjadi master: jangan buka master ini. " +
		"Periksa kandidat itu dulu. Bila ia memang bukan master, kunci lagi di halaman replikanya, lalu tekan tombol ini lagi."
	// textUnlockPromoteRunning is P133, the end of T11 when the candidate
	// still holds its promote request; %s is the candidate.
	textUnlockPromoteRunning = "Promote masih berjalan di kandidat %s: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, " +
		"lalu tekan tombol ini lagi. Bila sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu tekan lagi."
	// textUnlockQuarantined is the end of T11d.
	textUnlockQuarantined = "Server ini sudah dikarantina; tindakannya ada di kotak Master lama di halaman server."
	// textUnlockNoCredential is P2; T11's end follows.
	textUnlockNoCredential = "Panel tidak bisa menyusun kredensial kandidat %s untuk membuka kunci (%s). "
	// textUnlockUnrecorded is P10 (not in the spec): the agent lifted the
	// lock, the panel could not record it.
	textUnlockUnrecorded = "Agent master %s sudah membuka kunci promote, tetapi panel tidak mencatatnya karena pekerjaan atau " +
		"topologi berubah saat perintah berjalan. Master itu sekarang tidak lagi dikunci oleh promote ini. Periksa pekerjaan " +
		"promote yang lebih baru di halaman Pekerjaan sebelum melakukan apa pun pada master ini."
	// textUnlockBusy refuses the unlock while another job is active on
	// the master (not in the spec; ErrBusy's words and textUnlockRunning's
	// "tunggu sampai selesai").
	textUnlockBusy = "master %s masih punya pekerjaan yang belum selesai; tunggu sampai selesai"
	// textUnlockInFlight is P11 (not in the spec).
	textUnlockInFlight = "Kunci promote master %s sedang dibuka dari panel; tunggu sampai selesai (paling lama dua menit untuk " +
		`"Buka kunci promote", empat menit untuk "Buka master"), lalu coba lagi.`
	// textPromoteLockStands is T12b.
	textPromoteLockStands = `Master %s mungkin masih terkunci oleh promote ini. Tekan "Buka kunci promote" dulu; sesudah ` +
		`kuncinya terbuka, "Ulangi dari tahap ini" tersedia lagi.`
	// textLoadLockStands is T15b: the master, the action, the promote job.
	textLoadLockStands = textLoadLockStandsHead + `Tekan "Buka kunci promote" pada pekerjaan promote %s dulu.`
	// textLoadLockStandsHead is T15b up to its last sentence: the master,
	// the action.
	textLoadLockStandsHead = `Master %s mungkin masih terkunci oleh promote terencana sebelumnya. %s tidak dijalankan selama ` +
		`itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa mengkarantina master. `
	// textPlannedLockStands is T12c: the master, the promote job.
	textPlannedLockStands = textPlannedLockStandsHead + `Tekan "Buka kunci promote" pada pekerjaan promote %s dulu, lalu mulai promote ini lagi.`
	// textPlannedLockStandsHead is T12c up to its last sentence: the master.
	textPlannedLockStandsHead = `Master %s masih terkunci, atau kunci promote terencana sebelumnya belum terbukti dibuka. `
	// textLoadLockStandsSent is P112 (not in the spec): T15b for a record
	// whose job sent mysql.promote, which offers "Ulangi dari tahap ini"
	// and no "Buka kunci promote" (final review I2): the master, the
	// action, the promote job.
	textLoadLockStandsSent = `Master %s mungkin masih terkunci oleh promote terencana sebelumnya yang sudah dikirim ke ` +
		`kandidat. %s tidak dijalankan selama itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci ` +
		`master bisa mengkarantina master. Buka pekerjaan promote %s dan tekan "Ulangi dari tahap ini": panel membaca ` +
		`kandidat lebih dulu.`
	// textLoadLockStandsSuperseded is P114 (not in the spec): T15b for a
	// sent record whose job is superseded, so its Ulangi is hidden and
	// refused (final review I3): the master, the job, the action, the
	// action, the record's Until.
	textLoadLockStandsSuperseded = `Master %s mungkin masih terkunci oleh promote terencana sebelumnya (pekerjaan %s) ` +
		`yang sudah dikirim ke kandidat dan tidak bisa diulangi lagi. %s tidak dijalankan selama itu: memuat data ` +
		`membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa mengkarantina master. ` + textRootUnlockIf +
		` %s baru bisa dijalankan sesudah master tidak terkunci lagi dan tenggat kuncinya lewat (%s).`
	// textPlannedLockStandsSent is P113 (not in the spec): T12c for a
	// record whose job sent mysql.promote: the master, the promote job.
	textPlannedLockStandsSent = `Master %s masih terkunci, atau kunci promote terencana sebelumnya belum terbukti ` +
		`dibuka. Buka pekerjaan promote %s dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau ` +
		`digagalkan, lalu periksa lagi halaman master sebelum memulai promote.`
	// textPlannedLockStandsSuperseded is P115 (not in the spec): T12c for
	// a sent record whose job is superseded: the master, the job, the
	// record's Until.
	textPlannedLockStandsSuperseded = `Master %s mungkin masih terkunci oleh promote terencana sebelumnya (pekerjaan %s) ` +
		`yang sudah dikirim ke kandidat dan tidak bisa diulangi lagi. ` + textRootUnlockIf + ` Promote ini baru bisa ` +
		`dimulai sesudah master tidak terkunci lagi dan tenggat kuncinya lewat (%s).`
	// CandidateNotMaster ends every sentence that says what must be known of
	// a promote candidate before root unlocks the old master.
	CandidateNotMaster = `bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat ` +
		`itu sendiri, atau host-nya mati.`
	// textRootUnlockIf names root's command with the condition the panel
	// uses for it (T14t, P47): unlock-master reads no candidate.
	textRootUnlockIf = `Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya ` +
		`sesudah Anda memastikan kandidat promote itu ` + CandidateNotMaster
	// textPlannedMasterLocked is T12d.
	textPlannedMasterLocked = `Master %s masih terkunci. Buka kuncinya dulu dengan "Buka kunci master" di halaman master, ` +
		`lalu mulai promote ini lagi.`
	// textPlannedMasterClaimed is P484 (not in the spec): T12d while the
	// master reports its lock claimed, which "Buka kunci master" cannot open:
	// the master.
	textPlannedMasterClaimed = `Master %s masih terkunci oleh kunci promote yang tidak bisa dibuka dari panel. ` + textRootUnlockIf
	// textEmergencyLockStands is T15, the end of the emergency promotion's
	// refusal while a lock may stand; %s is the planned promote's job. It
	// names no button: which one the job's page offers depends on the job
	// and on whether the lock is claimed.
	textEmergencyLockStands = `Sebelum itu, buka pekerjaan promote terencana %s: tindakan yang tersedia ada di sana. ` +
		`Begitu panel mencatat kunci itu terbuka, promote darurat bisa langsung dijalankan.`
	// textUnlockFailed is T17 (worded P98), the job log line when the
	// panel could not lift the lock (also for a canceled promotion); %v is
	// why. It names what the guard needs, not its whole list: an agent
	// restarted after the lock was set holds no candidate account and
	// keeps the lock past its deadline (guardExpired), and the guard keeps
	// it too for a candidate it cannot judge (unreachable, writes of its
	// own, a GTID set that says nothing). It names no button: the line stays
	// in the log, and the lock may be claimed later, when the page no longer
	// offers "Buka kunci promote".
	textUnlockFailed = `Kunci master tidak bisa dibuka (%v). Pada tenggat kunci agent master membukanya sendiri hanya ` +
		`bila ia bisa memastikan kandidat masih replika tanpa tulisan sendiri dan semua replika terbaca, dan agent ` +
		`master tidak di-restart sebelum tenggat itu; bila tidak, kunci dipertahankan. ` + textActionsOnJobPage
	// textUnlockFailedClaimed is P483 (not in the spec): T17 when the master
	// reports the lock claimed, which neither the panel nor its agent opens
	// any more; %v is why.
	textUnlockFailedClaimed = `Kunci master tidak bisa dibuka (%v). Kunci sewa promote-nya sudah dilepas, jadi master tetap ` +
		`terkunci, juga sesudah tenggat kunci. ` + textActionsOnJobPage
	// textActionsOnJobPage ends T17 and P483.
	textActionsOnJobPage = `Tindakan yang tersedia ada di halaman pekerjaan ini. Jangan Resync kandidat selama master masih terkunci.`
)

// notLockedForPromote is the agent's answer to mysql.unlockPromote when no
// promote lock is set: the one agent sentence the panel reads (spec 5.2).
const notLockedForPromote = "tidak dikunci untuk promosi"

// maxUnlockRefusal bounds the agent's words in T11, T11c and T11d. The
// agent's longest honest refusal (unlockOwnText, a candidate holding
// transactions this master lacks: 456 bytes of its own words, two
// host:port of at most 259 bytes and 200 bytes of transactions) is 1174
// bytes and ends with the root command it names; 300 cut it off.
const maxUnlockRefusal = 1200 // bytes of the agent's unlock refusal shown (was 300)

// unlockRefusalQuote is the agent's refusal words of server as T11 shows
// them: made one line and cleaned as every agent text (monitor.AgentText),
// cut at maxUnlockRefusal bytes on a character boundary, and labelled.
func unlockRefusalQuote(server, words string) string {
	s := monitor.AgentText(words, maxUnlockRefusal)
	if len(s) > maxUnlockRefusal {
		const mark = "…"
		cut := maxUnlockRefusal - len(mark)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + mark
	}
	return fmt.Sprintf(agentLabel, server, s)
}

// unlockCandidateRead bounds the candidate's mysql.status after the
// master's agent refused the unlock.
const unlockCandidateRead = 10 * time.Second

// UnlockOutcome is how "Buka kunci promote" ended when it was not refused.
type UnlockOutcome int

const (
	// UnlockOpened: the master's agent lifted the lock (T10).
	UnlockOpened UnlockOutcome = iota + 1
	// UnlockNotLocked: the master was not locked for a promotion (T10b).
	UnlockNotLocked
)

// Codes of UnlockLockError.
const (
	UnlockSent              = "sent"
	UnlockRunning           = "running"
	UnlockSuperseded        = "superseded"
	UnlockNewerOpen         = "newer_open"
	UnlockAgentOffline      = "agent_offline"
	UnlockCandidateWritable = "candidate_writable"
	UnlockQuarantined       = "quarantined"
	UnlockRefused           = "refused"
	// UnlockPromoteRunning: refused, and the candidate still holds its promote request (P133).
	UnlockPromoteRunning = "promote_running"
	UnlockNoCredential   = "no_credential"
	// UnlockBusy: another job (not a promotion) is active on the master.
	UnlockBusy = "busy"
	// UnlockInFlight: an unlock of the same master is on its way (P11).
	UnlockInFlight = "in_flight"
	// UnlockOpenedUnrecorded: the agent lifted the lock, but the repeated
	// checks refused before the record was stored (P10).
	UnlockOpenedUnrecorded = "opened_unrecorded"
	// The codes of "Buka master" (promote_decide.go).
	UnlockNotBox         = "not_box"         // P254
	UnlockOldAgent       = "old_agent"       // P157
	UnlockHoldRefused    = "hold_refused"    // the candidate's agent refused to hold it (P154, P130)
	UnlockHoldUnanswered = "hold_unanswered" // P252
	UnlockOpenRefused    = "open_refused"    // the master's agent refused: its words, then P165
	UnlockOpenUnanswered = "open_unanswered" // P253
	UnlockCountChanged   = "count_changed"   // P258, P259: the hold answer's count is not the consented one
)

// UnlockLockError is a refusal of "Buka kunci promote"; Code picks the text.
type UnlockLockError struct {
	Code       string // sent | running | superseded | newer_open | agent_offline | candidate_writable | quarantined | refused | no_credential
	Master     string // server names
	Candidate  string
	AgentText  string // labelled and bounded; "" when no agent answered
	NewerJobID string // newer_open: the promote job to finish first
	Cause      string // no_credential: why
	// OwnTxns: refused, and the panel's own reads show the candidate
	// holding transactions the master lacks with both flags ON (P156 in the
	// job log); the agent's words never decide it.
	OwnTxns bool
	// OldAgent: old_agent, the server whose agent is too old.
	OldAgent string
	// OwnCount: old_agent, the candidate's transactions the master lacks;
	// count_changed, the count the held candidate showed (Consented: the one
	// the operator ticked).
	OwnCount, Consented int
	// AfterUnanswered: hold_refused, and a hold of this job was not
	// answered before (P257 follows the agent's words).
	AfterUnanswered bool
}

func (e *UnlockLockError) Error() string {
	refused := func() string {
		words := strings.TrimRight(e.AgentText, ". ")
		return fmt.Sprintf(textUnlockRefused, e.Master, words)
	}
	switch e.Code {
	case UnlockSent:
		return textUnlockSent
	case UnlockRunning:
		return textUnlockRunning
	case UnlockSuperseded:
		return textUnlockSuperseded
	case UnlockNewerOpen:
		return fmt.Sprintf(textUnlockNewerOpen, e.NewerJobID)
	case UnlockAgentOffline:
		return fmt.Sprintf(textUnlockOffline, e.Master) + textUnlockNoResync
	case UnlockCandidateWritable:
		return refused() + fmt.Sprintf(textUnlockCandidateWritable, e.Candidate)
	case UnlockQuarantined:
		return refused() + textUnlockQuarantined
	case UnlockPromoteRunning:
		return refused() + fmt.Sprintf(textUnlockPromoteRunning, e.Candidate)
	case UnlockBusy:
		return fmt.Sprintf(textUnlockBusy, e.Master)
	case UnlockInFlight:
		return fmt.Sprintf(textUnlockInFlight, e.Master)
	case UnlockOpenedUnrecorded:
		return fmt.Sprintf(textUnlockUnrecorded, e.Master)
	case UnlockNoCredential:
		return fmt.Sprintf(textUnlockNoCredential, e.Candidate, e.Cause) + textUnlockNoResync
	case UnlockNotBox:
		return fmt.Sprintf(textBoxGone, e.Master)
	case UnlockOldAgent:
		return fmt.Sprintf(textBoxOldAgent, e.Candidate, e.OldAgent)
	case UnlockHoldRefused:
		if e.AfterUnanswered {
			return strings.TrimRight(e.AgentText, ". ") + ". " + fmt.Sprintf(textHoldRefusedAfter, e.Master)
		}
		return e.AgentText
	case UnlockCountChanged:
		if e.OwnCount == 0 {
			return fmt.Sprintf(textCountGone, e.Candidate, e.Consented, e.Master, e.Candidate)
		}
		return fmt.Sprintf(textCountChanged, e.Candidate, e.OwnCount, e.Consented, e.Master, e.Candidate)
	case UnlockHoldUnanswered:
		return fmt.Sprintf(textHoldUnanswered, e.Candidate, e.Master)
	case UnlockOpenRefused:
		return refused() + fmt.Sprintf(textOpenRefusedTail, e.Master, e.Candidate)
	case UnlockOpenUnanswered:
		return fmt.Sprintf(textOpenUnanswered, e.Master, e.Candidate)
	}
	return refused() + textUnlockNoResync
}

// ErrPromoteLockStands refuses Ulangi of a planned promote job whose
// mysql.promote was not sent while its lock record stands (T12b); every
// *PromoteLockStandsError is it for errors.Is.
var ErrPromoteLockStands error = &PromoteLockStandsError{}

// PromoteLockStandsError is ErrPromoteLockStands naming the master.
type PromoteLockStandsError struct{ Master string }

func (e *PromoteLockStandsError) Error() string { return fmt.Sprintf(textPromoteLockStands, e.Master) }

func (*PromoteLockStandsError) Is(target error) bool {
	_, ok := target.(*PromoteLockStandsError)
	return ok
}

// LockStandsError refuses a load (Code "load", T15b) or a new planned
// promote while a planned promote's lock record may stand (Code
// "planned", T12c), or while the master reads Terkunci without one (Code
// "master_locked", T12d; "master_claimed", P484; no JobID).
type LockStandsError struct {
	Code   string // load | planned | master_locked | master_claimed
	Master string
	What   string // load: "Resync ulang", "Buat replika", "Tambah database", "Lepas database"
	JobID  string // the promote job whose lock record stands; "" for master_locked
	// Sent: that job sent mysql.promote (P112, P113: its Ulangi, not
	// "Buka kunci promote"); Superseded: it is superseded as well (P114,
	// P115: root's command with its condition, and Until).
	Sent, Superseded bool
	Until            time.Time
	// Box: that job, not sent, is in the decision box's state (unsentBoxState):
	// the sentence that sends the operator to "Buka kunci promote" ends
	// with P166 instead.
	Box bool
	// BoxUnknown: that job, not sent, has a state nobody has read or noted
	// (a restart, a failed read), or its master is not known to be unclaimed
	// (lockMayBeClaimed): the sentence ends with P256, which names no button.
	BoxUnknown bool
}

func (e *LockStandsError) Error() string {
	until := e.Until.Local().Format("02-01-2006 15:04:05")
	switch {
	case e.Code == "master_locked":
		return fmt.Sprintf(textPlannedMasterLocked, e.Master)
	case e.Code == "master_claimed":
		return fmt.Sprintf(textPlannedMasterClaimed, e.Master)
	case e.Code == "planned" && e.Superseded:
		return fmt.Sprintf(textPlannedLockStandsSuperseded, e.Master, e.JobID, until)
	case e.Code == "planned" && e.Sent:
		return fmt.Sprintf(textPlannedLockStandsSent, e.Master, e.JobID)
	case e.Code == "planned" && e.BoxUnknown:
		return fmt.Sprintf(textPlannedLockStandsHead+textBoxUnknownPointer, e.Master, e.JobID)
	case e.Code == "planned" && e.Box:
		return fmt.Sprintf(textPlannedLockStandsHead+textBoxPointer, e.Master, e.JobID)
	case e.Code == "planned":
		return fmt.Sprintf(textPlannedLockStands, e.Master, e.JobID)
	case e.Superseded:
		return fmt.Sprintf(textLoadLockStandsSuperseded, e.Master, e.JobID, e.What, e.What, until)
	case e.Sent:
		return fmt.Sprintf(textLoadLockStandsSent, e.Master, e.What, e.JobID)
	}
	if e.BoxUnknown {
		return fmt.Sprintf(textLoadLockStandsHead+textBoxUnknownPointer, e.Master, e.What, e.JobID)
	}
	if e.Box {
		return fmt.Sprintf(textLoadLockStandsHead+textBoxPointer, e.Master, e.What, e.JobID)
	}
	return fmt.Sprintf(textLoadLockStands, e.Master, e.What, e.JobID)
}

// lockStandsError is the *LockStandsError of code for the record rec of
// master: Sent and Superseded as rec's job reads now (supersededBy).
func (r *Runner) lockStandsError(code string, masterID int64, what string, rec LockRecord) (*LockStandsError, error) {
	box, known := r.unsentBoxState(rec.JobID)
	if r.lockMayBeClaimed(masterID) {
		box, known = false, false
	}
	e := &LockStandsError{Code: code, Master: r.nameOf(masterID), What: what, JobID: rec.JobID, Sent: rec.Sent,
		Until: rec.Until, Box: !rec.Sent && box, BoxUnknown: !rec.Sent && !known}
	if rec.Sent {
		j, _, err := r.d.Store.GetJob(rec.JobID)
		if err != nil {
			return nil, err
		}
		reason, err := r.supersededBy(j)
		if err != nil {
			return nil, err
		}
		e.Superseded = reason != ""
	}
	return e, nil
}

// UnlockOutcomeText is the page's notice of out for master: T10 or T10b.
func UnlockOutcomeText(out UnlockOutcome, master string) string {
	if out == UnlockNotLocked {
		return fmt.Sprintf(textUnlockNotLocked, master)
	}
	return fmt.Sprintf(textUnlockOpened, master)
}

// unlockAnswer is how the master's agent answered mysql.unlockPromote.
type unlockAnswer int

const (
	unlockLifted unlockAnswer = iota + 1
	unlockWasNotLocked
)

// promoteUnlockCred is how the master's agent of st (a planned promotion
// of topology topoID) logs in to the candidate to check it before it lifts
// the promote lock: the candidate's stored address, the port the job read
// (3306 when it read none) and the replication account.
func (r *Runner) promoteUnlockCred(ctx context.Context, topoID int64, st jobState) (proto.PeerCred, error) {
	srv, err := r.d.Store.GetServer(st.CandidateServerID)
	if errors.Is(err, store.ErrNotFound) {
		return proto.PeerCred{}, errors.New("server kandidat sudah dihapus dari panel")
	}
	if err != nil {
		return proto.PeerCred{}, err
	}
	topo, err := r.d.Store.GetTopology(topoID)
	if err != nil {
		return proto.PeerCred{}, err
	}
	password, err := r.replPassword(topo)
	if err != nil {
		return proto.PeerCred{}, err
	}
	port := st.CandidatePort
	if port == 0 {
		port = 3306
	}
	return r.peerCred(ctx, st.MasterServerID, st.CandidateServerID, r.sourceHost(srv), port, topo.ReplUser, password)
}

// sendUnlockPromote sends mysql.unlockPromote with cred to the master's
// agent, bounded by unlockTimeout. Its answer "tidak dikunci untuk
// promosi" (notLockedForPromote) is unlockWasNotLocked; any other error is
// returned as it is (hub.SentByAgent tells an agent's refusal from no
// answer).
func (r *Runner) sendUnlockPromote(ctx context.Context, masterID int64, cred proto.PeerCred) (unlockAnswer, error) {
	return r.sendUnlockPromoteSet(ctx, masterID, cred, "")
}

// sendUnlockPromoteSet is sendUnlockPromote with the candidate's set the
// operator approved (proto.UnlockPromoteParams.CandidateGTID; "": not
// sent).
func (r *Runner) sendUnlockPromoteSet(ctx context.Context, masterID int64, cred proto.PeerCred, approved string) (unlockAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, r.unlockTimeout)
	defer cancel()
	err := r.d.Hub.Call(ctx, masterID, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: cred, CandidateGTID: approved}, nil)
	switch {
	case err == nil:
		return unlockLifted, nil
	case hub.SentByAgent(err) && strings.Contains(err.Error(), notLockedForPromote):
		return unlockWasNotLocked, nil
	}
	return 0, err
}

// unlockTarget is the job "Buka kunci promote" acts on, as checked.
type unlockTarget struct {
	job               store.Job
	st                jobState
	master, candidate int64
}

// unlockChecks are rules 1 to 4 of UnlockPromoteLock. Callers hold startMu.
func (r *Runner) unlockChecks(jobID string) (unlockTarget, error) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return unlockTarget{}, err
	}
	if j.Kind != KindPromotePlanned {
		return unlockTarget{}, errors.New("pekerjaan ini bukan promote terencana; kunci promote tidak dibuka dari sini")
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return unlockTarget{}, fmt.Errorf("catatan promote ini tidak terbaca: %w", err)
	}
	t := unlockTarget{job: j, st: st, master: st.MasterServerID, candidate: st.CandidateServerID}
	if t.master == 0 {
		t.master = j.ServerID
	}
	t.st.MasterServerID = t.master
	name := r.nameOf(t.master)
	if st.PromoteSent || st.PastPoint {
		return t, &UnlockLockError{Code: UnlockSent, Master: name}
	}
	switch j.Status {
	case store.JobQueued, store.JobRunning, store.JobWaiting:
		return t, &UnlockLockError{Code: UnlockRunning, Master: name}
	}
	// Another job active on the master: a promote job Retry reopened
	// before its promotion row is running again, or any other job. No
	// unlock goes into a master another job is working on (C-1).
	if other, busy, err := r.d.Store.ActiveJobForServer(t.master); err != nil {
		return t, err
	} else if busy && other.ID != j.ID {
		if isPromote(other.Kind) {
			return t, &UnlockLockError{Code: UnlockNewerOpen, Master: name, NewerJobID: other.ID}
		}
		return t, &UnlockLockError{Code: UnlockBusy, Master: name}
	}
	if err := r.unlockSuperseded(t); err != nil {
		return t, err
	}
	return t, nil
}

// unlockSuperseded is rule 4: a promotion of the topology done after the
// job's, or the job's master no longer its topology's master, supersedes
// it (T11s); a newer one still running or partial keeps the button off
// until it is settled (T11t).
func (r *Runner) unlockSuperseded(t unlockTarget) error {
	name := r.nameOf(t.master)
	superseded := &UnlockLockError{Code: UnlockSuperseded, Master: name}
	topo, err := r.d.Store.GetTopology(t.job.TopologyID)
	if errors.Is(err, store.ErrNotFound) {
		return superseded
	}
	if err != nil {
		return err
	}
	if topo.MasterServerID != t.master {
		return superseded
	}
	proms, err := r.d.Store.ListPromotions(topo.ID)
	if err != nil {
		return err
	}
	var newer *store.Promotion
	for i, p := range proms { // newest first
		if p.ID <= t.st.PromotionID || p.JobID == t.job.ID {
			break
		}
		switch p.Status {
		case promotionDone:
			return superseded
		case promotionRunning, promotionPartial:
			if newer == nil {
				newer = &proms[i]
			}
		}
	}
	if newer != nil {
		return &UnlockLockError{Code: UnlockNewerOpen, Master: name, NewerJobID: newer.JobID}
	}
	return nil
}

// UnlockPromoteLock is "Buka kunci promote" of job jobID (spec 5.2):
//   - rules 1 to 5 (unlockChecks, the agent online) under startMu, nothing
//     sent before them;
//   - the candidate's credential (it may ask the master's agent to store
//     the panel's CA), without startMu;
//   - rules 1 to 4 again under startMu, and the master marked in flight
//     (unlocking): until the mark goes, Retry of a promote job of that
//     master, a promotion start in its topology and a second unlock of it
//     are refused with P11 (C-1), so that no relock of the same candidate
//     can be lifted by this unlock arriving late;
//   - mysql.unlockPromote without startMu, bounded by unlockTimeout;
//   - on the agent's "lifted" or "not locked", rules 1 to 4 once more under
//     startMu before the record (LockUnlocked) is stored; when they refuse
//     now, the record stands and the job log and the refusal say that the
//     agent lifted the lock (P10, opened_unrecorded).
//
// The mark is removed on every return path. A refusal is an
// *UnlockLockError except for rule 1 and a store failure.
func (r *Runner) UnlockPromoteLock(ctx context.Context, jobID string) (UnlockOutcome, error) {
	t, err := r.unlockFirstChecks(jobID, false)
	if err != nil {
		return 0, err
	}
	masterName, candName := r.nameOf(t.master), r.nameOf(t.candidate)
	if !r.d.Hub.IsOnline(t.master) {
		return 0, &UnlockLockError{Code: UnlockAgentOffline, Master: masterName}
	}
	cred, err := r.promoteUnlockCred(ctx, t.job.TopologyID, t.st)
	if err != nil {
		r.log.Warn("unlock promote: candidate credential", "job", jobID, "err", logErr(err))
		return 0, &UnlockLockError{Code: UnlockNoCredential, Master: masterName, Candidate: candName,
			Cause: r.agentErrText(err)}
	}
	if t, err = r.unlockFirstChecks(jobID, true); err != nil {
		return 0, err
	}
	out, sendErr, err := r.unlockMarked(ctx, t, cred)
	if sendErr != nil {
		r.log.Warn("unlock promote refused", "job", jobID, "master", t.master, "err", logErr(sendErr))
		if !hub.SentByAgent(sendErr) {
			// No answer (K12): the panel cannot tell whether the lock is
			// gone; the record stands.
			return 0, &UnlockLockError{Code: UnlockAgentOffline, Master: masterName}
		}
		// The refusal, as the page shows it (T11, T11c, T11d), is the
		// job's log line too, bounded (logUnlockRefusal).
		rerr := r.unlockRefusal(ctx, t, sendErr)
		r.logUnlockRefusal(jobID, rerr)
		return 0, rerr
	}
	if err != nil {
		return 0, err
	}
	r.log.Info("promote lock lifted by the operator", "job", jobID, "master", t.master, "not_locked", out == UnlockNotLocked)
	return out, nil
}

// unlockFirstChecks are rules 1 to 4 under startMu, refusing with P11
// while an unlock of the job's master is in flight; mark also marks it in
// flight.
func (r *Runner) unlockFirstChecks(jobID string, mark bool) (unlockTarget, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	t, err := r.unlockChecks(jobID)
	if err != nil {
		return t, err
	}
	if err := r.refuseUnlockInFlight(t.master); err != nil {
		return t, err
	}
	if mark {
		r.unlocking[t.master] = true
	}
	return t, nil
}

// unlockMarked sends mysql.unlockPromote for t, whose master is marked in
// flight, and on the agent's "lifted" or "not locked" stores the record
// after rules 1 to 4 passed again under startMu; it removes the mark on
// every path. sendErr is the call's failure; err any later refusal.
func (r *Runner) unlockMarked(ctx context.Context, t unlockTarget, cred proto.PeerCred) (out UnlockOutcome, sendErr, err error) {
	defer r.clearUnlocking(t.master)
	return r.unlockSend(ctx, t, cred, "", func(out UnlockOutcome) string { return UnlockOutcomeText(out, r.nameOf(t.master)) })
}

// clearUnlocking removes the in-flight mark of masterID's unlock.
func (r *Runner) clearUnlocking(masterID int64) {
	r.startMu.Lock()
	delete(r.unlocking, masterID)
	r.startMu.Unlock()
}

// unlockSend is the body of unlockMarked: it sends mysql.unlockPromote
// (with the approved set when not ""), and on the agent's "lifted" or
// "not locked" stores the record, with the job log line opened(out), after
// rules 1 to 4 passed again under startMu. The caller removes the mark.
func (r *Runner) unlockSend(ctx context.Context, t unlockTarget, cred proto.PeerCred, approved string,
	opened func(UnlockOutcome) string) (out UnlockOutcome, sendErr, err error) {
	ans, sendErr := r.sendUnlockPromoteSet(ctx, t.master, cred, approved)
	if sendErr != nil {
		return 0, sendErr, nil
	}
	if r.afterUnlockAnswer != nil {
		r.afterUnlockAnswer(t.job.ID)
	}
	out = UnlockOpened
	if ans == unlockWasNotLocked {
		out = UnlockNotLocked
	}
	masterName := r.nameOf(t.master)
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if _, err := r.unlockChecks(t.job.ID); err != nil {
		r.log.Warn("unlock promote: the agent lifted the lock, but the job or topology changed meanwhile; record not stored",
			"job", t.job.ID, "err", logErr(err))
		line := fmt.Sprintf(textUnlockUnrecorded, masterName)
		r.appendJobLog(t.job.ID, "warn", line)
		return 0, nil, &UnlockLockError{Code: UnlockOpenedUnrecorded, Master: masterName}
	}
	if err := r.storeLockOpened(t.job.ID, opened(out)); err != nil {
		return 0, nil, err
	}
	return out, nil, nil
}

// refuseUnlockInFlight is P11 while an unlock of masterID is in flight.
// Callers hold startMu.
func (r *Runner) refuseUnlockInFlight(masterID int64) error {
	if r.unlocking[masterID] {
		return &UnlockLockError{Code: UnlockInFlight, Master: r.nameOf(masterID)}
	}
	return nil
}

// refuseUnlockInFlightNow is refuseUnlockInFlight taking startMu, for a
// caller that asks agents before it takes it (StartPromote).
func (r *Runner) refuseUnlockInFlightNow(masterID int64) error {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	return r.refuseUnlockInFlight(masterID)
}

// refuseRetryWhileUnlocking refuses Ulangi of a promote job whose master
// has an unlock in flight (P11). Callers hold startMu.
func (r *Runner) refuseRetryWhileUnlocking(j store.Job) error {
	if !isPromote(j.Kind) {
		return nil
	}
	master := j.ServerID
	var st jobState
	if json.Unmarshal([]byte(j.ParamsJSON), &st) == nil && st.MasterServerID != 0 {
		master = st.MasterServerID
	}
	return r.refuseUnlockInFlight(master)
}

// unlockRefusal words the master's agent's refusal err of the unlock of
// t: its words labelled and bounded, followed by a tail picked from the
// state the panel reads, never from those words: the master quarantined
// (its role, or the pin its live report shows) T11d; the candidate read
// with anything but both flags ON (!noWrites: some account may write)
// T11c; both ON and its promote request still there P133; otherwise
// (both ON, or not readable) T11.
func (r *Runner) unlockRefusal(ctx context.Context, t unlockTarget, err error) error {
	words, _ := fromAgent(err)
	e := &UnlockLockError{Code: UnlockRefused, Master: r.nameOf(t.master), Candidate: r.nameOf(t.candidate),
		AgentText: unlockRefusalQuote(r.nameOf(t.master), words)}
	if r.masterQuarantined(t.master) {
		e.Code = UnlockQuarantined
		return e
	}
	cctx, cancel := context.WithTimeout(ctx, unlockCandidateRead)
	defer cancel()
	var cs proto.MySQLStatus
	if err := r.d.Hub.Call(cctx, t.candidate, "mysql.status", nil, &cs); err == nil {
		switch {
		case !noWrites(cs.ReadOnly, cs.SuperReadOnly):
			e.Code = UnlockCandidateWritable
		case cs.PromoteRequest != nil && *cs.PromoteRequest:
			e.Code = UnlockPromoteRunning
		default:
			// Both flags ON: does it hold transactions the master lacks?
			// Read by the panel from the two servers, not from the agent's
			// words (P156).
			own, _, ok := r.masterLacks(cctx, t.master, cs.GTIDExecuted)
			e.OwnTxns = ok && own > 0
		}
	}
	return e
}

// masterQuarantined reports whether the panel knows id as quarantined: its
// role, or the role pin of its live report.
func (r *Runner) masterQuarantined(id int64) bool {
	if srv, err := r.d.Store.GetServer(id); err == nil && srv.Role == store.RoleQuarantined {
		return true
	}
	v, live := r.liveView(id)
	return live && v.Snap != nil && v.Snap.RolePin == store.RoleQuarantined
}

// storeLockOpened stores the lock of job id as confirmed open (no
// deadline, not tried, LockUnlocked) and logs line. Callers hold startMu
// and checked that the job is not active.
func (r *Runner) storeLockOpened(id, line string) error {
	j, _, err := r.d.Store.GetJob(id)
	if err != nil {
		return err
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return fmt.Errorf("catatan promote ini tidak terbaca: %w", err)
	}
	st.LockDeadline, st.LockTried, st.LockUnlocked = nil, false, true
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := r.d.Store.SetJobParams(id, string(b)); err != nil {
		return err
	}
	r.appendJobLog(id, "info", line)
	return nil
}

// logUnlockRefusal writes err, a refused "Buka kunci promote" of job id,
// to the job's log (review M5): at most one such line per job per minute
// of the panel's clock (the button needs no password and no token, and a
// loop of clicks would write a line each), the agent's words with their
// quoted literals censored (redact.Quotes, as every agent failure in a
// job log) and cut, on a character boundary, so that the line is at most
// maxLogLine bytes. What is cut is the agent's words only: the panel's
// own end of T11, with the root command, stays whole; the page shows the
// refusal whole each time the button is pressed.
func (r *Runner) logUnlockRefusal(id string, err error) {
	now := r.now()
	minute := now.Truncate(time.Minute)
	r.unlockLogMu.Lock()
	if last, ok := r.unlockLogged[id]; ok && last.Equal(minute) {
		r.unlockLogMu.Unlock()
		return
	}
	if r.unlockLogged == nil {
		r.unlockLogged = make(map[string]time.Time)
	}
	for k, m := range r.unlockLogged {
		if !m.Equal(minute) {
			delete(r.unlockLogged, k)
		}
	}
	r.unlockLogged[id] = minute
	r.unlockLogMu.Unlock()
	r.appendJobLog(id, "warn", unlockRefusalLine(err))
}

// unlockRefusalLine is err as one job log line of at most maxLogLine
// bytes (logUnlockRefusal).
func unlockRefusalLine(err error) string {
	e, ok := errors.AsType[*UnlockLockError](err)
	if !ok {
		return truncate(redact.Quotes(err.Error()), maxLogLine)
	}
	if e.Code == UnlockRefused && e.OwnTxns {
		return fmt.Sprintf(textUndoOwn, e.Candidate)
	}
	c := *e
	// Trimmed as Error trims it, so that the cut below is measured on the
	// words Error shows: a cut text ends in "…", which Error keeps, and
	// the final truncate would otherwise eat T11's end, root command
	// included (Task 23 N1).
	c.AgentText = strings.TrimRight(redact.Quotes(c.AgentText), ". ")
	if over := len(c.Error()) - maxLogLine; over > 0 {
		const mark = "…"
		cut := max(len(c.AgentText)-over-len(mark), 0)
		for cut > 0 && !utf8.RuneStart(c.AgentText[cut]) {
			cut--
		}
		c.AgentText = c.AgentText[:cut] + mark
	}
	return truncate(c.Error(), maxLogLine)
}

// appendJobLog adds line to the log of job id, which no goroutine runs,
// and publishes it.
func (r *Runner) appendJobLog(id, level, line string) {
	now := r.now()
	lid, err := r.d.Store.AppendJobLog(id, level, line, now)
	if err != nil {
		r.log.Warn("job log", "job", id, "err", err)
		return
	}
	r.d.Publish("job_log", map[string]any{"job_id": id, "id": lid, "ts": now, "level": level, "message": line})
}

// UnlockLockOffered reports whether the job page offers "Buka kunci
// promote" for jobID: a planned promote job that failed or was canceled,
// whose mysql.promote was not sent, whose lock record stands (LockRecords)
// and that no newer promotion supersedes (rule 4).
func (r *Runner) UnlockLockOffered(jobID string) bool {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || j.Kind != KindPromotePlanned || (j.Status != store.JobFailed && j.Status != store.JobCanceled) {
		return false
	}
	t, err := r.unlockChecks(jobID)
	if err != nil {
		return false
	}
	recs, err := r.LockRecords(t.master)
	if err != nil {
		r.log.Warn("lock records", "job", jobID, "err", err)
		return false
	}
	return slices.ContainsFunc(recs, func(rec LockRecord) bool { return rec.JobID == jobID })
}

// UnlockLockJob is the planned promote job the master page's button acts
// on, while the master reads "Terkunci": the newest job with a standing
// lock record that is not active; when there is none, the latest planned
// promotion of that master that failed or was canceled, was not sent and
// is not superseded (the panel's record may be wrong; the agent knows).
// sent: that record's job sent mysql.promote, so the page offers no
// button. "" when there is no such job.
func (r *Runner) UnlockLockJob(masterID int64) (jobID string, sent bool, err error) {
	recs, err := r.LockRecords(masterID)
	if err != nil {
		return "", false, err
	}
	for _, rec := range recs {
		j, _, err := r.d.Store.GetJob(rec.JobID)
		if err != nil {
			return "", false, err
		}
		switch j.Status {
		case store.JobQueued, store.JobRunning, store.JobWaiting:
			continue // its own run decides about its lock
		}
		return rec.JobID, rec.Sent, nil
	}
	topo, err := r.d.Store.GetTopologyByMaster(masterID)
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	proms, err := r.d.Store.ListPromotions(topo.ID)
	if err != nil {
		return "", false, err
	}
	for _, p := range proms {
		if p.Status == promotionDone {
			break
		}
		if p.Mode != proto.PromotePlanned || p.OldMasterServerID != masterID || p.JobID == "" {
			continue
		}
		j, _, err := r.d.Store.GetJob(p.JobID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		if j.Status != store.JobFailed && j.Status != store.JobCanceled {
			continue
		}
		if _, err := r.unlockChecks(j.ID); err != nil {
			continue
		}
		return j.ID, false, nil
	}
	return "", false, nil
}

// refusePlannedRetryWhileLockStands refuses Ulangi of j, a planned promote
// job whose mysql.promote was not sent, while its lock record stands
// (T12b), before anything is sent: "Buka kunci promote" lifts the lock
// first. A job that was sent or passed the point of no return is never
// refused for its record. Callers hold startMu (settleLockRecords).
//
// claimed (read before startMu, lockClaimed) lifts it: a lock the old master
// reports claimed cannot be lifted from the panel, and Ulangi finishes it
// without a relock (spec 6.2).
func (r *Runner) refusePlannedRetryWhileLockStands(j store.Job, claimed bool) error {
	master, stands, err := r.plannedLockStands(j, r.settleLockRecords)
	if err != nil || !stands || claimed {
		return err
	}
	return &PromoteLockStandsError{Master: r.nameOf(master)}
}

// plannedLockStands reports whether j is a planned promote job not sent
// whose lock record stands by records (LockRecords or settleLockRecords),
// with its master.
func (r *Runner) plannedLockStands(j store.Job, records func(int64) ([]LockRecord, error)) (int64, bool, error) {
	if j.Kind != KindPromotePlanned {
		return 0, false, nil
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return 0, false, nil // left to the checks that refuse it
	}
	if st.PromoteSent || st.PastPoint {
		return 0, false, nil
	}
	master := st.MasterServerID
	if master == 0 {
		master = j.ServerID
	}
	recs, err := records(master)
	if err != nil {
		return 0, false, err
	}
	return master, slices.ContainsFunc(recs, func(rec LockRecord) bool { return rec.JobID == j.ID }), nil
}
