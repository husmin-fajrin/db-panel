package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The rebuild of a quarantined old master needs root's approval on that
// server (spec 5.2): its agent refuses the commands that wipe it until
// root runs "dbpanel agent approve <kode>" there, so the panel alone
// cannot. The panel asks the agent before it starts, retries or approves
// such a job, and words a refusal in the middle of one.

// ErrRebuildNeedsApproval matches the refusal of a rebuild root on the
// server has not approved; its text names the command and the code.
var ErrRebuildNeedsApproval = errors.New("bangun ulang butuh persetujuan di server")

// rebuildApprovalError is the refusal of a rebuild without root's
// approval on its server.
type rebuildApprovalError struct{ msg string }

func (e rebuildApprovalError) Error() string        { return e.msg }
func (e rebuildApprovalError) Is(target error) bool { return target == ErrRebuildNeedsApproval }

// RebuildApproval asks serverID's agent (mysql.rebuildApproval) whether
// its rebuild needs root's approval and whether it has one; while it has
// none the agent keeps a request whose code root approves. An agent
// without the command: AgentNeedsUpgrade and an outdatedAgentError
// (errors.Is ErrAgentOutdated) saying the rebuild is refused. An answer
// that is not RebuildApprovalUsable is errApprovalUnreadable, so no
// caller sees its values.
func (r *Runner) RebuildApproval(ctx context.Context, serverID int64) (proto.RebuildApprovalResult, error) {
	ctx, cancel := context.WithTimeout(ctx, directReadTimeout)
	defer cancel()
	var res proto.RebuildApprovalResult
	err := r.d.Hub.Call(ctx, serverID, "mysql.rebuildApproval", nil, &res)
	if errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}) {
		if r.d.Alerts != nil {
			r.d.Alerts.AgentNeedsUpgrade(serverID)
		}
		return proto.RebuildApprovalResult{}, outdatedAgentError{stepError(fmt.Sprintf("Agent perlu dimutakhirkan: agent di %s "+
			"belum mengenal persetujuan di server, jadi bangun ulang ditolak. Klik Pasang ulang agent di halaman server itu, "+
			"jalankan perintahnya, lalu coba lagi.", r.nameOf(serverID)))}
	}
	if err != nil {
		return proto.RebuildApprovalResult{}, err
	}
	if !RebuildApprovalUsable(res) {
		r.log.Warn("rebuild approval answer not usable", "server_id", serverID, "required", res.Required, "approved", res.Approved,
			"answer", rejectedFields(res))
		return proto.RebuildApprovalResult{}, errApprovalUnreadable
	}
	return res, nil
}

// ApprovalSeen is the agent's answer about root's approval that a
// rebuild's start, retry or approval decided on (for the audit): Read is
// false when no usable answer was read.
type ApprovalSeen struct {
	Read   bool
	Result proto.RebuildApprovalResult
}

// AwaitingRebuild reports whether srv is an old master whose quarantine
// has not ended: its role is quarantined (spec 5.1), whether it has a
// replica row (a rebuild that runs, waits or failed before its agent ended
// the quarantine) or not. Only the settle of a rebuild changes that role.
// The web layer offers the rebuild by it; the orchestrator refuses Resync
// ulang, Lepas replika and a plain Buat replika by it (D-10). st is not
// read: the role alone decides.
func AwaitingRebuild(st *store.Store, srv store.Server) (bool, error) {
	return srv.Role == store.RoleQuarantined, nil
}

// ErrAwaitingRebuild refuses Resync ulang, Lepas replika and a plain Buat
// replika of an old master whose quarantine has not ended
// (AwaitingRebuild): only a rebuild ends it, with the rebuild's checks.
var ErrAwaitingRebuild = errors.New("server ini master lama yang masih dikarantina; pakai Bangun ulang sebagai replika")

// refuseAwaitingRebuild is ErrAwaitingRebuild for serverID while it is an
// old master whose quarantine has not ended; nil otherwise.
func (r *Runner) refuseAwaitingRebuild(serverID int64) error {
	srv, err := r.d.Store.GetServer(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	awaiting, err := AwaitingRebuild(r.d.Store, srv)
	if err != nil {
		return err
	}
	if awaiting {
		return ErrAwaitingRebuild
	}
	return nil
}

// requireRebuildApproval is nil only when serverID's agent needs no
// approval or holds one; without one it is a rebuildApprovalError naming
// the command to run there with the agent's code. The answer it decided
// on goes to seen, when set.
func (r *Runner) requireRebuildApproval(ctx context.Context, serverID int64, seen *ApprovalSeen) error {
	res, err := r.RebuildApproval(ctx, serverID)
	if seen != nil {
		*seen = ApprovalSeen{Read: err == nil, Result: res}
	}
	if errors.Is(err, errApprovalUnreadable) {
		return rebuildApprovalError{fmt.Sprintf("Bangun ulang %s butuh persetujuan di server itu, tetapi kodenya tidak "+
			"bisa dibaca dari agent. Buka form Bangun ulang sebagai replika dan klik Periksa lagi.", r.nameOf(serverID))}
	}
	if err != nil {
		return err
	}
	if !res.Required || res.Approved {
		return nil
	}
	r.log.Info("rebuild refused: no local approval on the server", "server_id", serverID)
	return rebuildApprovalError{fmt.Sprintf("Bangun ulang %s butuh persetujuan di server itu. Jalankan di server itu "+
		"sebagai root: sudo dbpanel agent approve %s, lalu coba lagi.", r.nameOf(serverID), res.Code)}
}

// rebuildApprovalForJob is requireRebuildApproval on the server of a
// create_replica job that rebuilds an old master and is failed, partial
// or waiting (what Retry and Approve run again); nil for any other job,
// an error for a job that cannot be read or a create_replica job whose
// params cannot be read.
// It asks the agent, so callers run it before startMu; the answer it
// decided on goes to seen, when set.
func (r *Runner) rebuildApprovalForJob(jobID string, seen *ApprovalSeen) error {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	if j.Kind != KindCreateReplica {
		return nil
	}
	switch j.Status {
	case store.JobFailed, store.JobPartial, store.JobWaiting:
	default:
		return nil
	}
	// Params that cannot be read may hide a rebuild: refused, not skipped.
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		r.log.Warn("create replica job params not readable", "job", jobID, "err", err)
		return errors.New("parameter pekerjaan ini tidak bisa dibaca, jadi persetujuan bangun ulang di server tidak bisa " +
			"diperiksa; pekerjaan ini tidak bisa diulang atau disetujui")
	}
	if !st.RebuildOldMaster {
		return nil
	}
	// The end an earlier attempt's approval is owed comes first: until
	// it is paid nothing protected is sent (P164).
	ctx, cancel := context.WithTimeout(r.base, callTimeout)
	defer cancel()
	// Every debt of the server, not only this job's: the safety does not
	// rest on the order in which jobs were made.
	if err := r.payDebtsOf(ctx, j.ServerID); err != nil {
		return err
	}
	return r.requireRebuildApproval(ctx, j.ServerID, seen)
}

// localApprovalErr words a needs_local_approval answer from serverID in
// a job: the command to run there with the code its agent gives now, or,
// when the code cannot be read, the way to it through the rebuild form.
// Any other err is returned as it is.
func (r *Runner) localApprovalErr(ctx context.Context, serverID int64, err error) error {
	if !errors.Is(err, &proto.Error{Code: proto.CodeNeedsLocalApproval}) {
		return err
	}
	name := r.nameOf(serverID)
	res, rerr := r.RebuildApproval(ctx, serverID)
	// A code only from a request (RebuildApproval let through only a
	// usable answer: its code is six ASCII digits).
	// The agent refused to give the code (a quarantined server without a
	// source pin refuses it and names set-source): its refusal is shown, as
	// its words, because it is what tells root the next step (P12b names a
	// form that does not take that server).
	if text, ok := fromAgent(rerr); ok {
		r.log.Warn("needs local approval; the approval read was refused", "server_id", serverID, "err", logErr(rerr))
		return stepError(fmt.Sprintf("Server %s dikarantina (quarantined): langkah ini butuh persetujuan di server itu, "+
			"tetapi agent-nya tidak memberi kodenya. %s", name, AgentQuote(name, text)))
	}
	if rerr != nil || !res.Required || res.Approved || !validApprovalCode(res.Code) {
		r.log.Warn("needs local approval; code not readable", "server_id", serverID, "err", logErr(rerr))
		return approvalWithoutCodeErr(name)
	}
	return stepError(fmt.Sprintf("Server %s dikarantina (quarantined): langkah ini butuh persetujuan di server itu. "+
		"Jalankan di server itu sebagai root: sudo dbpanel agent approve %s, lalu klik Ulangi.", name, res.Code))
}

// approvalWithoutCodeErr is P12b: the step needs root's approval on the
// quarantined server name, without a code (none readable, or the failure
// ends the request that holds it: jobRun.callWithin, M-1).
func approvalWithoutCodeErr(name string) error {
	return stepError(fmt.Sprintf("Server %s dikarantina (quarantined): langkah ini butuh persetujuan di server itu. "+
		"Buka form Bangun ulang sebagai replika, klik Periksa lagi, jalankan perintah yang ditampilkan di server itu, "+
		"lalu klik Ulangi.", name))
}

// rejectedFields is an unusable answer's text fields for the panel's log
// (an admin diagnoses a broken agent from it): each quoted and cut.
func rejectedFields(res proto.RebuildApprovalResult) string {
	const n = 100
	return fmt.Sprintf("code=%q source=%q addr=%q remaining_sec=%d invalid_code=%q invalid=%q",
		truncate(res.Code, n), truncate(res.Source, n), truncate(res.Addr, n), res.RemainingSec,
		truncate(res.InvalidCode, n), truncate(res.Invalid, n))
}

// errApprovalUnreadable is an answer to mysql.rebuildApproval the panel
// cannot make sense of (see RebuildApprovalUsable): treated as one that
// could not be read, never shown or acted on.
var errApprovalUnreadable = errors.New("rebuild approval answer not usable")

// RebuildApprovalUsable reports whether an agent's answer can be shown and
// acted on: an approval names a source host:port and an IP address; a
// request names a source host:port and a code of exactly six ASCII
// digits (it goes into a command root runs) and time left. An answer that needs no
// approval, or holds one, carries no code: one that does is not usable
// (P-1), whatever the code; one that needs no approval carries no
// approval data either (N-2).
func RebuildApprovalUsable(res proto.RebuildApprovalResult) bool {
	if !res.Required || res.Approved {
		if res.Code != "" {
			return false
		}
	}
	if !res.Required {
		// Nor any approval data (N-2): an answer must not carry a field
		// its state does not use.
		return !res.Approved && res.Source == "" && res.Addr == "" && res.RemainingSec == 0 && res.AgeSec == 0
	}
	if !validApprovalSource(res.Source) {
		return false
	}
	if res.Approved {
		return net.ParseIP(res.Addr) != nil
	}
	// A request with no time left is not one root can approve: the agent
	// makes a new one on the next read (P-8).
	return validApprovalCode(res.Code) && res.RemainingSec > 0
}

func validApprovalCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// validApprovalSource reports whether source is host:port with a host the
// panel takes for a master's replication address (ValidHost: an IP
// address or a host name, which is also what the agent pins as the
// source, N-1) and a port 1-65535 (P-3): nothing else of the agent's
// reaches a page or a job through it. Brackets enclose an IPv6 or IPv4
// address only.
func validApprovalSource(source string) bool {
	host, port, err := net.SplitHostPort(source)
	if err != nil || !ValidHost(host) {
		return false
	}
	if strings.HasPrefix(source, "[") && net.ParseIP(host) == nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// hostRe is a MySQL host the panel passes on or takes from an agent: an
// IP address or a host name, as the agent checks it too (SEC-33,
// sourceHostRe there).
var hostRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,255}$`)

// ValidHost reports whether h is an address or name hostRe admits; one
// with a colon must be an IPv6 address. It is the one rule for a master's
// replication address set in the panel and for the source host of an
// agent's rebuild approval.
func ValidHost(h string) bool {
	return hostRe.MatchString(h) && (!strings.Contains(h, ":") || net.ParseIP(h) != nil)
}

// invalidReasons word why an approval on file no longer holds, from the
// agent's InvalidCode (P-2); the agent's own sentence is never shown.
var invalidReasons = map[string]string{
	"expired":  "masa berlakunya sudah habis",
	"source":   "sumber yang dipin di server itu sudah berubah",
	"addr":     "nama sumbernya sekarang mengarah ke alamat lain",
	"dns":      "alamat untuk nama sumbernya tidak ditemukan (DNS)",
	"future":   "waktu persetujuannya di masa depan; periksa jam server itu",
	"lifetime": "masa berlakunya tidak wajar",
	"role":     "server itu tidak lagi dikarantina",
	"file":     "berkas persetujuannya tidak bisa dipakai",
}

// InvalidReason words why res's approval on file no longer holds: the
// panel's sentence for its InvalidCode, a fallback for a code this panel
// does not know, "" when the agent names no reason.
func InvalidReason(res proto.RebuildApprovalResult) string {
	if res.Invalid == "" && res.InvalidCode == "" {
		return ""
	}
	if reason, ok := invalidReasons[res.InvalidCode]; ok {
		return reason
	}
	return "alasannya tidak dikenali panel ini"
}

// The job log lines after a failed or canceled rebuild of an old master
// (spec 5.11 T21, T21b): %s is the old master's name.
const (
	approvalEndedText = `Persetujuan root di server %s untuk bangun ulang ini sudah diakhiri. Untuk mengulang: tekan "Ulangi dari tahap ini", lalu jalankan di server itu perintah approve dengan kode yang ditampilkan.`
	// approvalEndedCancelText (P14, not in the spec; ruling R47) is T21 for
	// a canceled job, which has no "Ulangi dari tahap ini": the rebuild
	// form of the old-master box shows the new code.
	approvalEndedCancelText = `Persetujuan root di server %s untuk bangun ulang ini sudah diakhiri. Untuk mengulang: buka form "Bangun ulang sebagai replika" pada master lama itu, klik "Periksa lagi", lalu jalankan di server itu perintah approve dengan kode yang ditampilkan.`
	approvalMayLastText     = `Persetujuan root di server %s mungkin masih berlaku sampai 24 jam sejak disetujui. Bila bangun ulang tidak dilanjutkan, akhiri di server itu: sudo dbpanel agent approve batal`
)

// endOutcome is how an end request to an agent went.
type endOutcome int

const (
	// endFailed: no answer, an error, or an answer that is not "ended".
	endFailed endOutcome = iota
	// endEnded: the agent answered ended.
	endEnded
	// endUnknown: an agent without the command (0.2.0): it ends nothing
	// and owes nothing.
	endUnknown
)

// endRebuildApproval asks serverID's agent to end root's approval of its
// rebuild (mysql.endRebuildApproval, R-203), within cancelTimeout. id is
// the approval the attempt began under (RebuildApprovalResult.ApprovalID):
// the agent ends only that one. An empty id is sent as no field at all, and
// the agent then ends the approval on file whichever it is (a 0.2.0 panel's
// request). An agent without the command (0.2.0) is endUnknown; it does
// not mark the agent as needing an upgrade: that agent ends nothing, and
// T21b says so. No answer or any other error is endFailed, with the error.
func (r *Runner) endRebuildApproval(ctx context.Context, serverID int64, id string) (endOutcome, error) {
	ctx, cancel := context.WithTimeout(ctx, cancelTimeout)
	defer cancel()
	var res proto.EndRebuildApprovalResult
	err := r.d.Hub.Call(ctx, serverID, "mysql.endRebuildApproval", proto.EndRebuildApprovalParams{ApprovalID: id}, &res)
	if errors.Is(err, &proto.Error{Code: proto.CodeUnknownCommand}) {
		r.log.Warn("end rebuild approval", "server_id", serverID, "err", logErr(err))
		return endUnknown, nil
	}
	if err != nil {
		r.log.Warn("end rebuild approval", "server_id", serverID, "err", logErr(err))
		return endFailed, err
	}
	if !res.Ended {
		return endFailed, errEndNotEnded
	}
	return endEnded, nil
}

// errEndNotEnded is an agent's answer to the end request that is not
// "ended".
var errEndNotEnded = errors.New("agent did not answer ended")

// approvalIDOf is the id of the approval an answer shows as holding (from
// which an attempt that uses it names it in its end request): "" for an
// answer that was not read, shows none, or names one that cannot be an id
// (the agent's words are bounded: printable ASCII, at most maxApprovalID bytes).
func approvalIDOf(seen ApprovalSeen) string {
	if !seen.Read || !seen.Result.Required || !seen.Result.Approved {
		return ""
	}
	id := seen.Result.ApprovalID
	if len(id) > maxApprovalID {
		return ""
	}
	// Printable ASCII only (the agent builds it from a host:port and a
	// time): such an id is the same after the JSON round trip, so the agent
	// ends the approval it named, not a different one. Any other id counts
	// as none: the request then carries no field.
	for i := 0; i < len(id); i++ {
		if id[i] < ' ' || id[i] > '~' {
			return ""
		}
	}
	return id
}

// maxApprovalID bounds an approval id taken from an agent (source host:port
// and a time).
const maxApprovalID = 300

// approvalQuarantineEndedText is P60 (the task brief's text): endApprovalAfter
// when the live report says the quarantine already ended; %s is the old
// master's name.
const approvalQuarantineEndedText = `Agent server %s melaporkan karantinanya sudah diakhiri, tetapi jawaban itu tidak sampai ke panel; persetujuan root tidak diakhiri dari sini. Buka halaman server itu sebelum mengulang.`

// endApprovalAfter ends root's approval on the old master of a rebuild
// that failed or was canceled (st is the job's state), after the panel's
// own clean-up and before the job is marked ended, so no Retry or new
// rebuild starts under it; the job log says which (T21, or P14 when
// canceled; T21b). Any other job, and a rebuild whose agent already ended
// the quarantine, is left alone. When the old master's live report
// (monitor.Live) carries a readable role pin that is no longer
// quarantined, the settle's answer was lost: P60 alone, no request. A
// report that is not live, or without a readable pin, proves nothing and
// the request goes. One attempt sends it at most once (endingApproval).
func (jr *jobRun) endApprovalAfter(ctx context.Context, st jobState, canceled bool) {
	if jr.job.Kind != KindCreateReplica || !st.RebuildOldMaster || st.QuarantineEnded {
		return
	}
	if jr.lj != nil && !jr.lj.endingApproval.CompareAndSwap(false, true) {
		jr.r.log.Warn("rebuild approval end already handled for this attempt", "job", jr.job.ID)
		return
	}
	name := jr.serverName(jr.job.ServerID)
	if jr.r.quarantineReportedEnded(jr.job.ServerID) {
		jr.r.log.Warn("rebuild failed after its old master reported the quarantine ended; approval end not sent",
			"job", jr.job.ID, "server_id", jr.job.ServerID)
		jr.logf("warn", approvalQuarantineEndedText, name)
		return
	}
	outcome, _ := jr.r.endRebuildApproval(ctx, jr.job.ServerID, jr.st.ApprovalID)
	if outcome == endEnded {
		text := approvalEndedText
		if canceled {
			text = approvalEndedCancelText
		}
		jr.logf("info", text, name)
	} else {
		jr.logf("warn", approvalMayLastText, name)
	}
	// Only an end that could not be asked or answered is owed: it is paid
	// when the agent connects, on "Ulangi" and on a new rebuild of this
	// server (payApprovalDebt). An agent without the command (0.2.0) is
	// owed nothing.
	jr.st.ApprovalEndDebt = outcome == endFailed
	if err := jr.saveState(); err != nil {
		jr.r.log.Warn("could not store the owed end of a rebuild approval", "job", jr.job.ID,
			"server_id", jr.job.ServerID, "owed", jr.st.ApprovalEndDebt, "err", logErr(err))
		if jr.st.ApprovalEndDebt {
			// Still owed in this process: Ulangi, a new rebuild and a
			// connect pay it.
			jr.r.owedInMemory(jr.job.ID, jr.st.ApprovalID)
		}
	}
}

// quarantineReportedEnded reports whether serverID's live report
// (liveView) holds a readable role pin that is not quarantined: its
// quarantine ended. A report that is not live, one without a role pin, or
// one whose pins could not be read is unknown, never "ended". An agent
// 0.2.0 old master reports no role pin, so this says nothing for it and
// the end request goes as before (final review panelcore M5).
func (r *Runner) quarantineReportedEnded(serverID int64) bool {
	v, live := r.liveView(serverID)
	if !live || v.Snap == nil || v.Snap.PinError != "" || v.Snap.RolePin == "" {
		return false
	}
	return v.Snap.RolePin != store.RoleQuarantined
}

// copyStepIndex is the index of stepCopyName in a create_replica job's
// steps. A job stored by an earlier panel has it one lower and is never run
// again; the copy flags still say what it destroyed.
var copyStepIndex = slices.Index(createReplicaStepNames(), stepCopyName)

// rebuildBeforeDestruction reports whether the failed rebuild attempt st
// has not yet reached its first step that destroys data on the old
// master (decided in step 1 from what jobState already records).
//
// That step is the copy step: mysql.dropDatabases of the confirmed
// leftovers before a dump, else the copy command itself (earlier steps
// read, configure replication settings and restart MySQL, and change no
// data). Destruction is proven only by: a step past the copy, the copy's
// progress or result (CopyBegan, SnapshotGTID, AdminReplaced), a drop
// that answered (WipeDropped), or the settle (QuarantineEnded). Any other
// state, including a copy sent without proof of a change and a drop whose
// answer was lost, counts as before it: asking the tick there is
// truthful (it asks only whether a backup exists), and not asking before
// data goes is the worse error. false for any job that is not a rebuild
// of an old master.
func rebuildBeforeDestruction(j store.Job, st jobState) bool {
	if j.Kind != KindCreateReplica || !st.RebuildOldMaster || st.QuarantineEnded {
		return false
	}
	if j.CurrentStep > copyStepIndex {
		return false
	}
	return !st.CopyBegan && st.SnapshotGTID == "" && !st.AdminReplaced && !st.WipeDropped
}

// RebuildAsksBackupTick reports whether Ulangi or Setujui of j asks the
// backup tick its start asks, when the gate's backup row asks for it: a
// rebuild of an old master whose failed attempt is before its first step
// that destroys data there (rebuildBeforeDestruction). Params that cannot
// be read ask (the orchestrator refuses such a job anyway).
func RebuildAsksBackupTick(j store.Job) bool {
	if j.Kind != KindCreateReplica {
		return false
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return true
	}
	return rebuildBeforeDestruction(j, st)
}

// The words of the debt of an approval's end (not in the spec beyond P147
// and P164).
const (
	// approvalRestartedText is P147 (design D25): a job log line when the
	// panel starts again and fails a rebuild of an old master the restart
	// cut off; %s is the old master's name.
	approvalRestartedText = `Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri persetujuan root begitu agent itu tersambung.`
	// approvalDebtText is P164 (design D43): the refusal of "Ulangi" and of
	// a new rebuild while the end of an earlier attempt's approval is
	// still owed, followed by T21b (approvalMayLastText); %s are the old
	// master's name and why the end failed (P203 to P206).
	approvalDebtText = `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di %s (%s), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung.`
	// approvalDebtNoAnswer is P203 (not in the spec): why the end failed
	// when the agent did not answer (offline, or its time ran out).
	approvalDebtNoAnswer = "agent tidak menjawab"
	// approvalDebtNotEnded is P204 (not in the spec): why the end failed
	// when the agent answered something other than ended.
	approvalDebtNotEnded = "agent tidak mengakhirinya"
	// approvalDebtStore is P205 (not in the spec): why the end failed when
	// the panel could not read or write its own record of it.
	approvalDebtStore = "panel tidak bisa membaca atau menyimpan catatannya sendiri"
	// approvalDebtRunning is P206 (not in the spec): why the end failed
	// when the earlier job that owes it has not finished ending.
	approvalDebtRunning = "pekerjaan sebelumnya belum selesai berakhir"
)

// errDebtJobRunning: the job whose debt was to be paid is running.
var errDebtJobRunning = errors.New("the job that owes the end of its approval is running")

// debtStoreError is a failure of the panel's own store while a debt was
// read, paid or recorded; it never reaches an operator (P205).
type debtStoreError struct{ err error }

func (e debtStoreError) Error() string { return "approval debt store: " + e.err.Error() }
func (e debtStoreError) Unwrap() error { return e.err }

// owedInMemory records that jobID owes the end of approval id although the
// debt could not be stored (a failed write): this process still treats it
// as owed, so "Ulangi", a new rebuild and a connect pay it; it is lost
// only with the process.
func (r *Runner) owedInMemory(jobID, id string) {
	r.memMu.Lock()
	defer r.memMu.Unlock()
	if r.memDebt == nil {
		r.memDebt = make(map[string]string)
	}
	r.memDebt[jobID] = id
}

func (r *Runner) memOwed(jobID string) (id string, ok bool) {
	r.memMu.Lock()
	defer r.memMu.Unlock()
	id, ok = r.memDebt[jobID]
	return id, ok
}

func (r *Runner) memPaid(jobID string) {
	r.memMu.Lock()
	defer r.memMu.Unlock()
	delete(r.memDebt, jobID)
}

// payApprovalDebt sends jobID's server the end request it owes (naming the
// approval the job's attempt began under) and reports whether nothing is
// owed afterwards. It clears the debt on "ended" (logging T21 to the job,
// or P14 when the job was canceled) and on an agent that does not know the
// request (T21b, as the failed end logs it today). A job that owes nothing
// is paid. Otherwise the debt stays and err says why. It sends the request
// for one job at a time, so a connect and a "Ulangi" never send it twice.
func (r *Runner) payApprovalDebt(ctx context.Context, jobID string) (paid bool, err error) {
	r.debtMu.Lock()
	defer r.debtMu.Unlock()
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return false, debtStoreError{err}
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		return false, debtStoreError{err}
	}
	stored := st.ApprovalEndDebt
	if memID, ok := r.memOwed(jobID); ok {
		st.ApprovalEndDebt, st.ApprovalID = true, memID
	}
	if !st.ApprovalEndDebt {
		return true, nil
	}
	if j.Status == store.JobRunning || j.Status == store.JobQueued {
		return false, errDebtJobRunning
	}
	name := r.nameOf(j.ServerID)
	outcome, err := r.endRebuildApproval(ctx, j.ServerID, st.ApprovalID)
	switch outcome {
	case endEnded:
		text := approvalEndedText
		if j.Status == store.JobCanceled {
			text = approvalEndedCancelText
		}
		r.jobLogLine(j.ID, "info", fmt.Sprintf(text, name))
	case endUnknown:
		r.jobLogLine(j.ID, "warn", fmt.Sprintf(approvalMayLastText, name))
	default:
		return false, err
	}
	st.ApprovalEndDebt = false
	if stored {
		b, err := json.Marshal(st)
		if err != nil {
			return false, debtStoreError{err}
		}
		if err := r.d.Store.SetJobParams(j.ID, string(b)); err != nil {
			return false, debtStoreError{err}
		}
	}
	r.memPaid(j.ID)
	return true, nil
}

// jobLogLine appends one panel line to jobID's log, for a job no goroutine
// runs.
func (r *Runner) jobLogLine(jobID, level, msg string) {
	if _, err := r.d.Store.AppendJobLog(jobID, level, redact.Quotes(msg), r.now()); err != nil {
		r.log.Warn("job log", "job", jobID, "err", err)
	}
}

// debtJobs are the create_replica jobs of serverID that owe the end of a
// rebuild approval, newest first.
func (r *Runner) debtJobs(serverID int64) ([]string, error) {
	jobs, err := r.d.Store.ListJobsForServer(serverID, 0)
	if err != nil {
		return nil, debtStoreError{err}
	}
	var ids []string
	for _, j := range jobs {
		if j.Kind != KindCreateReplica {
			continue
		}
		var st jobState
		_, mem := r.memOwed(j.ID)
		if mem || (json.Unmarshal([]byte(j.ParamsJSON), &st) == nil && st.ApprovalEndDebt) {
			ids = append(ids, j.ID)
		}
	}
	return ids, nil
}

// payDebtsOf pays every debt of serverID (payApprovalDebt). It returns nil
// when nothing is owed afterwards, else P164 naming why the end failed,
// followed by T21b: the caller sends no protected command.
func (r *Runner) payDebtsOf(ctx context.Context, serverID int64) error {
	ids, err := r.debtJobs(serverID)
	if err != nil {
		r.log.Warn("rebuild approval debts not read", "server_id", serverID, "err", logErr(err))
		return r.approvalDebtRefusal(serverID, err)
	}
	for _, id := range ids {
		if paid, err := r.payApprovalDebt(ctx, id); !paid {
			r.log.Info("rebuild approval end still owed", "job", id, "server_id", serverID, "err", logErr(err))
			return r.approvalDebtRefusal(serverID, err)
		}
	}
	return nil
}

// approvalDebtRefusal is P164 and T21b for serverID; cause is why the end
// request failed.
func (r *Runner) approvalDebtRefusal(serverID int64, cause error) error {
	why := approvalDebtNotEnded
	switch {
	case errors.Is(cause, errDebtJobRunning):
		why = approvalDebtRunning
	case errors.As(cause, new(debtStoreError)):
		why = approvalDebtStore
	case cause == nil || quarantineNoAnswer(cause):
		why = approvalDebtNoAnswer
	}
	name := r.nameOf(serverID)
	return rebuildApprovalError{fmt.Sprintf(approvalDebtText, name, why) + " " + fmt.Sprintf(approvalMayLastText, name)}
}

// payDebtsOnConnect pays what serverID's agent is owed when it connects;
// a failure stays owed and is tried again by the next connect, "Ulangi" or
// rebuild.
func (r *Runner) payDebtsOnConnect(serverID int64) {
	ids, err := r.debtJobs(serverID)
	if err != nil {
		r.log.Warn("rebuild approval debts not read", "server_id", serverID, "err", logErr(err))
		return
	}
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(r.base, r.onlineSend)
	defer cancel()
	for _, id := range ids {
		if _, err := r.payApprovalDebt(ctx, id); err != nil {
			r.log.Warn("rebuild approval end still owed", "job", id, "server_id", serverID, "err", logErr(err))
		}
	}
}

// oweApprovalEnd records the debt of the end of j's approval when j is a
// running rebuild of an old master (a quarantined server whose quarantine
// has not ended) that the panel's restart cut off: its approval may have
// been used by a copy that went on. Only a job that began (running) owes
// it; a queued one used no approval. It reports whether the debt was
// stored; callers hold startMu.
func (r *Runner) oweApprovalEnd(j store.Job) bool {
	if j.Kind != KindCreateReplica || j.Status != store.JobRunning {
		return false
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || !st.RebuildOldMaster || st.QuarantineEnded {
		return false
	}
	srv, err := r.d.Store.GetServer(j.ServerID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false
	case err != nil:
		// The role cannot be read: the debt is recorded all the same (an
		// agent that is not quarantined answers the end as ended).
		r.log.Warn("server role not readable on resume; the rebuild approval end is owed", "job", j.ID,
			"server_id", j.ServerID, "err", logErr(err))
	case srv.Role != store.RoleQuarantined:
		return false
	}
	st.ApprovalEndDebt = true
	b, err := json.Marshal(st)
	if err == nil {
		err = r.d.Store.SetJobParams(j.ID, string(b))
	}
	if err != nil {
		r.log.Warn("could not store the owed end of a rebuild approval", "job", j.ID, "server_id", j.ServerID,
			"err", logErr(err))
		r.owedInMemory(j.ID, st.ApprovalID)
	}
	return true
}

// storeApprovalID stores id, the approval a rebuild's attempt is about to
// begin under (approvalIDOf), in jobID's state; any other job is left as
// it is. Callers hold startMu and the job is not running.
func (r *Runner) storeApprovalID(jobID, id string) error {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil {
		return err
	}
	var st jobState
	if j.Kind != KindCreateReplica || json.Unmarshal([]byte(j.ParamsJSON), &st) != nil || !st.RebuildOldMaster || st.ApprovalID == id {
		return nil
	}
	st.ApprovalID = id
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return r.d.Store.SetJobParams(jobID, string(b))
}

// HostPortPin reports whether a source pin reads as host:port: it splits
// (net.SplitHostPort), its host passes ValidHost (the agent's rule for a
// source host) and its port is a number 1-65535 written without sign or
// leading zeros. Such a pin may be shown as it is; any other is the
// agent's text and is never put into a panel sentence.
func HostPortPin(pin string) bool {
	host, port, err := net.SplitHostPort(pin)
	if err != nil || !ValidHost(host) {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}
