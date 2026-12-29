package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	msgJobNotFound = "Pekerjaan tidak ditemukan"

	jobsListLimit   = 100
	jobHistoryLimit = 10
	// jobLogMaxLines caps the log rendered on a job page; the oldest lines
	// are shown, later ones arrive live.
	jobLogMaxLines = 5000
)

// jobIDPattern is the form of the ids the orchestrator creates (16 random
// bytes in hex).
var jobIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// statusBadges maps job, step and replica states to their Indonesian
// label and badge class (.lencana in app.css; replica "failed" is the
// job's "failed"). web/src/app.css lists the classes in @source inline.
var statusBadges = map[string]struct{ Label, Class string }{
	store.ReplicaCreating:     {"Sedang dibuat", "lencana-primary"},
	store.ReplicaReady:        {"Siap", "lencana-success"},
	store.ReplicaChanging:     {"Sedang diubah", "lencana-primary"},
	store.ReplicaAttention:    {"Perlu perhatian", "lencana-warning"},
	store.JobQueued:           {"Antre", "lencana-neutral"},
	store.StepPending:         {"Antre", "lencana-neutral"},
	store.JobRunning:          {"Berjalan", "lencana-primary"},
	store.JobWaiting:          {"Menunggu persetujuan", "lencana-warning"},
	store.JobSucceeded:        {"Selesai", "lencana-success"},
	store.StepDone:            {"Selesai", "lencana-success"},
	store.JobFailed:           {"Gagal", "lencana-error"},
	store.JobPartial:          {"Selesai sebagian", "lencana-warning"},
	store.ReplicaNeedsRepoint: {"Perlu diarahkan ulang", "lencana-warning"},
	store.ReplicaNeedsRebuild: {"Perlu dibangun ulang", "lencana-error"},
	store.JobCanceled:         {"Dibatalkan", "lencana-neutral"},
	store.StepSkipped:         {"Dilewati", "lencana-neutral"},
}

// statusBadgesJSON is statusBadges for app.js, which updates badges live.
var statusBadgesJSON = func() string {
	b, err := json.Marshal(statusBadges)
	if err != nil {
		panic(err)
	}
	return string(b)
}()

// statusLabel is the Indonesian label of a job, step or replica status; an
// unknown status is shown as is.
func statusLabel(status string) string {
	if b, ok := statusBadges[status]; ok {
		return b.Label
	}
	return status
}

func statusClass(status string) string {
	if b, ok := statusBadges[status]; ok {
		return b.Class
	}
	return "lencana-neutral"
}

// kindLabel names a job kind for the UI.
func kindLabel(kind string) string {
	switch kind {
	case orchestrator.KindPrepareMaster:
		return "Siapkan master"
	case orchestrator.KindCreateReplica:
		return "Buat replika"
	case orchestrator.KindAddDatabases:
		return "Tambah database"
	case orchestrator.KindRemoveDatabases:
		return "Lepas database"
	case orchestrator.KindResyncReplica:
		return "Resync ulang"
	case orchestrator.KindRepairLink:
		return "Perbaiki sambungan replikasi"
	case orchestrator.KindMySQLTLS:
		return "Pasang sertifikat MySQL"
	case orchestrator.KindTightenTLS:
		return "Wajibkan pemeriksaan sertifikat TLS"
	case orchestrator.KindPromotePlanned:
		return "Promote terencana"
	case orchestrator.KindPromoteEmergency:
		return "Promote darurat"
	case orchestrator.KindLeftover:
		return "Periksa data tertinggal"
	case orchestrator.KindSalvage:
		return "Amankan data tertinggal"
	}
	return kind
}

// jobRow is a job with the name of its server.
type jobRow struct {
	store.Job
	ServerName string
}

type jobsPage struct {
	Page
	Jobs []jobRow
}

type jobPage struct {
	Page
	// RebuildURL: under Ulangi dari tahap ini of a failed rebuild of an
	// old master, the form that starts a new one (the retry does not repeat
	// the copy, D-9); "" otherwise.
	RebuildURL string
	Job        store.Job
	Server     store.Server
	Steps      []store.JobStep
	Waiting    *store.JobStep // the step waiting for the user, if any
	Log        []store.JobLogLine
	LastLogID  int64
	LogCut     bool // more than jobLogMaxLines lines
	LogMax     int  // jobLogMaxLines: app.js replays missed lines up to it
	// create_replica, add_databases and remove_databases.
	Master *store.Server
	// create_replica only.
	Databases []string // empty = all
	// add_databases and remove_databases only.
	Changed                         []string // added or removed
	DropData                        bool     // removed ones are dropped on the replica
	CanApprove, CanRetry, CanCancel bool
	// Approval labels the waiting step's buttons; Superseded, when set,
	// says why the job may no longer be approved or retried.
	Approval   approval
	Superseded string
	// Detached replaces the superseded banner for a sent, unproven promote
	// whose candidate was detached: no new job would start either.
	Detached string
	// RetryRefused, when set, says why Ulangi is not offered for the job
	// (an emergency promote that failed before the master was replaced: a
	// new promote is started instead).
	RetryRefused string
	// UnlockLock: "Buka kunci promote" is offered (a planned promote job
	// not sent whose lock record stands, Orchestrator.UnlockLockOffered),
	// under UnlockText (T9).
	UnlockLock bool
	// RootOnly: the panel cannot open the master of a detached candidate;
	// the words name root's command.
	RootOnly   string
	UnlockText string
	// ClaimedBox is P403 while the old master reports its promote lock
	// claimed (spec 6.2) and the page offers "Ulangi dari tahap ini", else
	// P485: it replaces "Buka kunci promote" and "Buka master"; "Teruskan
	// promote" of the decision box stays.
	ClaimedBox string
	// Unsent: the decision box (Task D11) replaces T12b and "Buka kunci
	// promote" while Orchestrator.UnsentDecision shows it; nil otherwise.
	Unsent *unsentView
	// OldMasterOpened is P142 on the page of a partial promote job whose
	// old master was opened after the send (Orchestrator.OldMasterOpened);
	// "" otherwise.
	OldMasterOpened string
	// Sent is the box of a sent, unfinished promote whose candidate reads
	// writable, and the notice P181 (Orchestrator.SentBox, Task D16b); nil
	// otherwise. SentError is P199 when the panel could not decide.
	Sent       *orchestrator.SentBoxView
	SentError  string
	StatusJSON string
	// DropsData: approving or retrying the job drops data, behind a
	// job_approve or job_retry token (spec 5.6). "Ulangi" then goes
	// through /retry/prepare and opens the retry dialog (OpenRetry, after
	// ?buka=ulangi), filled with Retry.
	DropsData bool
	OpenRetry bool
	Retry     *retryView
	// NeedsConfirm: approving or retrying the job needs a token typed for
	// it (Orchestrator.NeedsConfirm), after its gate (Gate).
	NeedsConfirm bool
	// ApprovalShown: orchestrator.ApprovalFingerprint of what this page
	// shows, posted by its approve form.
	ApprovalShown string
	// ApproveLight: Setujui is the master restart (masterRestartApproval)
	// and needs no heavy confirmation: a light confirming button.
	ApproveLight bool
	// PromoteRetry: "Ulangi dari tahap ini" of a planned promote not sent
	// (spec 5.2 row 1): a confirmed button, after the gate's red rows and
	// the backup tick when asked; PromoteRetryText is its dialog's text.
	PromoteRetry     bool
	PromoteRetryText string
	// BackupTick: Setujui and Ulangi of a rebuild whose attempt has not
	// destroyed data on the old master yet (RebuildAsksBackupTick) ask the
	// backup tick of its start while the gate's backup row asks for it.
	BackupTick bool
	// TypeDatabases: the databases an add_databases waiting for
	// WaitAddExisting drops once approved; the approve dialog asks for
	// each name typed (confirm_db[]), which the orchestrator compares.
	TypeDatabases []string
	// WipeNames: the databases a WaitWipe approval drops, whole (the step
	// message is cut at 4 KiB; SP-5).
	WipeNames []string
	// ApproveConns: the approval of the old master's rebuild reads its
	// connections again (SP-1); the acknowledgement it needs, tied to the
	// approve form.
	ApproveConns *retryView
	// Gate: the red rows of the precondition gate a Setujui or Ulangi of a
	// job that needs a confirmation judges (JobGateInput); nil for a job
	// without one.
	// While it is Off, both are disabled (the handler refuses them anyway).
	Gate *gateView
}

// retryView is what the retry dialog of a job that drops data shows: the
// job's wipe list grouped on the master's inventory (as Resync ulang shows
// it), and the acknowledgement of the old master's connections a rebuild
// needs ("" when its list is complete and empty).
type retryView struct {
	Server      store.Server
	Wipe        wipeGroups
	AcceptLabel string
	// Warnings: for a rebuild of an old master that has not settled (the
	// server is still quarantined), the leftover warnings of its rebuild
	// form (leftoverWarnings, R-16); the Setujui dialog shows them too.
	Warnings []string
	// Form is the id of the form the acknowledgement belongs to when it
	// is not inside it ("" for the retry dialog).
	Form string
	// CopyDone: a Retry drops and copies nothing
	// (orchestrator.RetrySkipsCopy).
	CopyDone bool
	// MaybeDropped: an earlier attempt may already have dropped the listed
	// databases (orchestrator.CopyMayHaveDropped).
	MaybeDropped bool
}

// jobParams are the fields of a job's params the job page reads.
type jobParams struct {
	MasterServerID   int64    `json:"master_server_id"`
	Databases        []string `json:"databases"`
	Change           []string `json:"change_databases"`
	DropData         bool     `json:"drop_data"`
	WaitReason       string   `json:"wait_reason"`
	WipeList         []string `json:"wipe_list"`
	RebuildOldMaster bool     `json:"rebuild_old_master"`
	AddExisting      []string `json:"add_existing"`
	WaitList         []string `json:"wait_list"`
	AdminReplaced    bool     `json:"admin_replaced"`
}

// copyDoneReconnectWait: the copy is done and the job waits only for MySQL to
// be connected again, so an approval drops nothing the applications wrote.
func (p jobParams) copyDoneReconnectWait() bool {
	return p.WaitReason == orchestrator.WaitReconnect && p.AdminReplaced
}

// paramsOf reads job's params; unreadable params read as none.
func paramsOf(job store.Job) jobParams {
	var p jobParams
	_ = json.Unmarshal([]byte(job.ParamsJSON), &p)
	return p
}

// approval is what the job page offers for the step that waits.
type approval struct {
	Label  string // the approve button
	Danger bool   // approving destroys or interrupts something: confirm in a dialog first
	Impact string // the dialog's plain-language summary
	// Recheck labels a second button that re-checks the step (Retry)
	// instead of approving it; "" when there is none.
	Recheck string
	// ServerID: the reconnect wait links to this server's page.
	ServerID int64
	// NotCopied: of the databases a WaitWipe approval drops, those the job
	// does not copy again (orchestrator.NotCopied).
	NotCopied []string
}

// approvalFor labels the approval of a job waiting for reason (the
// orchestrator's jobState.WaitReason) on server.
func approvalFor(reason string, server store.Server) approval {
	switch reason {
	case orchestrator.WaitRestart:
		return approval{Label: "Restart MySQL di master sekarang", Danger: true,
			Impact: "MySQL di " + server.Name + " dimulai ulang sekarang. Aplikasi yang memakai database ini terputus " +
				"beberapa detik dan harus tersambung lagi. Lakukan di jam sepi.\n" +
				"Bila Anda lebih suka merestart sendiri nanti, tutup dialog ini, restart MySQL di server itu, lalu klik " +
				"Sudah saya restart — periksa lagi.",
			Recheck: "Sudah saya restart — periksa lagi"}
	case orchestrator.WaitWipe:
		return approval{Label: "Ya, hapus dan salin ulang", Danger: true,
			Impact: "Database yang disebut di atas DIHAPUS dari " + server.Name + " lalu disalin ulang dari master. " +
				"Isi yang hanya ada di server itu hilang dan tidak bisa dikembalikan dari panel."}
	case orchestrator.WaitForeignSource:
		return approval{Label: "Ya, hapus pengaturan replikasi lama", Danger: true,
			Impact: server.Name + " berhenti mengikuti server sumbernya yang sekarang; pengaturan replikasi itu dihapus " +
				"dan diganti replikasi dari master ini."}
	case orchestrator.WaitClone:
		return approval{Label: "Ya, CLONE menghapus semua database", Danger: true,
			Impact: "SEMUA database dan akun MySQL di " + server.Name + " dihapus dan diganti salinan lengkap master. " +
				"Tidak ada yang tersisa dari isi lama server itu."}
	case orchestrator.WaitReconnect:
		return approval{Label: "Sudah saya hubungkan ulang — lanjutkan", ServerID: server.ID}
	case orchestrator.WaitAddExisting:
		// The dialog asks for each database typed (jobPage.TypeDatabases).
		return approval{Label: "Ya, buang dan salin dari master", Danger: true}
	}
	return approval{Label: "Setujui & lanjutkan"}
}

func (a *app) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.Store.ListJobs(jobsListLimit)
	if err != nil {
		a.internalError(w, "list jobs", err)
		return
	}
	rows, err := a.jobRows(jobs)
	if err != nil {
		a.internalError(w, "list servers", err)
		return
	}
	a.render.Render(w, "jobs", jobsPage{Page: a.page(r), Jobs: rows})
}

// jobRows adds the server names to jobs.
func (a *app) jobRows(jobs []store.Job) ([]jobRow, error) {
	names, err := a.serverNames()
	if err != nil {
		return nil, err
	}
	rows := make([]jobRow, 0, len(jobs))
	for _, j := range jobs {
		rows = append(rows, jobRow{Job: j, ServerName: names[j.ServerID]})
	}
	return rows, nil
}

func (a *app) serverNames() (map[int64]string, error) {
	servers, err := a.Store.ListServers()
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(servers))
	for _, s := range servers {
		names[s.ID] = s.Name
	}
	return names, nil
}

func (a *app) jobDetail(w http.ResponseWriter, r *http.Request) {
	a.renderJob(w, r, http.StatusOK, "")
}

// msgUnlockLock is T9, above "Buka kunci promote" on the job page; %s is
// the master.
const msgUnlockLock = "Master %s mungkin masih terkunci oleh promote ini. Tombol di bawah meminta agent master membuka " +
	"kuncinya; agent memeriksa dulu bahwa kandidat masih replika."

// Notices (?pesan=) of the job page after "Buka kunci promote".
const (
	noticeUnlockOpened    = "kunci-promote-dibuka"
	noticeUnlockNotLocked = "kunci-promote-tidak-ada"
)

// renderJob renders the job page for {id} with status and flash.
func (a *app) renderJob(w http.ResponseWriter, r *http.Request, status int, flash string) {
	a.renderJobFlash(w, r, status, flash, "")
}

// renderJobFlash is renderJob with the job flash names (Page.FlashJob).
func (a *app) renderJobFlash(w http.ResponseWriter, r *http.Request, status int, flash, flashJob string) {
	job, steps, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	p := jobPage{Page: a.page(r), Job: job, Steps: steps, StatusJSON: statusBadgesJSON}
	p.Flash, p.FlashJob = flash, flashJob
	params := paramsOf(job)
	if flash == "" && r.Method == http.MethodGet {
		switch r.URL.Query().Get("pesan") {
		case noticeUnlockOpened:
			p.Notice = orchestrator.UnlockOutcomeText(orchestrator.UnlockOpened, a.serverName(params.MasterServerID))
		case noticeUnlockNotLocked:
			p.Notice = orchestrator.UnlockOutcomeText(orchestrator.UnlockNotLocked, a.serverName(params.MasterServerID))
		}
	}
	srv, err := a.Store.GetServer(job.ServerID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.internalError(w, "get server", err)
		return
	}
	p.Server = srv
	for i := range steps {
		if steps[i].Status == store.StepWaiting {
			p.Waiting = &steps[i]
		}
	}
	switch job.Status {
	case store.JobWaiting:
		p.CanApprove, p.CanCancel = true, true
		p.ApprovalShown = orchestrator.ApprovalFingerprint(job, steps)
		p.Approval = approvalFor(params.WaitReason, srv)
		if params.WaitReason == orchestrator.WaitAddExisting {
			p.TypeDatabases = params.AddExisting
		}
		if params.WaitReason == orchestrator.WaitWipe {
			p.WipeNames = params.WaitList
			if skipped := orchestrator.NotCopied(params.WaitList, params.Databases); len(skipped) > 0 {
				// P964: not every dropped database is copied again.
				p.Approval.Label = "Ya, hapus dan salin yang dipilih"
				p.Approval.NotCopied = skipped
				p.Approval.Impact = "Database yang disebut di atas DIHAPUS dari " + srv.Name + ". Yang disalin ulang dari " +
					"master hanya yang dipilih untuk pekerjaan ini. Isi yang hanya ada di server itu hilang dan tidak bisa " +
					"dikembalikan dari panel."
			}
		}
	case store.JobFailed, store.JobPartial:
		p.CanRetry = true
	case store.JobQueued, store.JobRunning:
		p.CanCancel = true
	}
	// A job replaced by a newer one, or whose replica changed since, may not
	// run again (the orchestrator refuses it too).
	if p.CanApprove || p.CanRetry {
		if p.Superseded = a.Orchestrator.Superseded(job.ID); p.Superseded != "" {
			p.CanApprove, p.CanRetry = false, false
			p.Detached = a.Orchestrator.DetachedPromoteText(job.ID)
		}
	}
	if p.CanRetry {
		if p.RetryRefused = a.Orchestrator.RetryRefused(job.ID); p.RetryRefused != "" {
			p.CanRetry = false
		}
	}
	if (job.Kind == orchestrator.KindPromotePlanned || job.Kind == orchestrator.KindPromoteEmergency) && job.Status == store.JobPartial {
		p.OldMasterOpened = a.oldMasterOpenedText(job.ID)
	}
	if (job.Kind == orchestrator.KindPromotePlanned || job.Kind == orchestrator.KindPromoteEmergency) &&
		(job.Status == store.JobPartial || job.Status == store.JobFailed) {
		// Reads the candidate and the old master live (bounded, shared by
		// concurrent views, nothing for any other job); a read that fails
		// leaves the page as it was.
		switch v, err := a.Orchestrator.SentBox(r.Context(), job.ID); {
		case err == nil:
			// The notice and the boxes name "Ulangi" as their exit, and
			// "Teruskan promote" runs through it: with the button hidden
			// (refused, or superseded) the page shows the refusal's words
			// instead of what it does not offer.
			if (v.Show || v.Notice != "") && p.RetryRefused == "" && p.Superseded == "" {
				p.Sent = &v
			}
		case isSentInvalid(err):
			p.SentError = err.Error()
		default:
			a.Logger.Info("sent box not read", "job", job.ID, "err", logErr(err))
		}
	}
	if job.Kind == orchestrator.KindPromotePlanned && params.MasterServerID != 0 && a.claimedJobStands(r.Context(), job, params.MasterServerID) {
		// "Buka kunci promote" and "Buka master" would be refused: neither is
		// offered. Ulangi, or "Teruskan promote" of the decision box, finishes
		// the promote; with neither, only root's command opens the master.
		master := a.serverName(params.MasterServerID)
		p.ClaimedBox = orchestrator.ClaimedRootOnlyText(master)
		if a.Orchestrator.UnlockLockOffered(job.ID) {
			if box, err := a.Orchestrator.UnsentDecision(r.Context(), job.ID); err == nil && box.Show {
				p.Unsent = &unsentView{UnsentBox: box, ServerID: job.ServerID, Claimed: true}
				// Ulangi is refused while the candidate holds transactions of
				// its own.
				p.CanRetry, p.RetryRefused = false, ""
			}
		}
		if p.CanRetry {
			p.ClaimedBox = orchestrator.ClaimedBoxText(master)
		}
	}
	if job.Kind == orchestrator.KindPromotePlanned && p.ClaimedBox == "" && a.Orchestrator.UnlockLockOffered(job.ID) {
		// The box needs both servers read live (10 s each); a failed read
		// leaves the page as it was without it.
		if box, err := a.Orchestrator.UnsentDecision(r.Context(), job.ID); err == nil && box.RootOnly != "" {
			p.RootOnly = box.RootOnly // neither button could work
		} else if err == nil && box.Show {
			p.Unsent = &unsentView{UnsentBox: box, ServerID: job.ServerID}
			p.RetryRefused = "" // T12b names the button the box replaces
		} else {
			p.UnlockLock = true
			p.UnlockText = fmt.Sprintf(msgUnlockLock, a.serverName(params.MasterServerID))
		}
	}
	if p.CanApprove || p.CanRetry {
		drops, err := a.Orchestrator.DropsData(job.ID)
		if err != nil {
			// The orchestrator refuses it unconfirmed anyway: ask for the token.
			a.Logger.Warn("drops data check", "job", job.ID, "err", logErr(err))
		}
		p.DropsData = drops || err != nil
		need, err := a.Orchestrator.NeedsConfirm(job.ID)
		if err != nil {
			a.Logger.Warn("needs confirm check", "job", job.ID, "err", logErr(err))
		}
		p.NeedsConfirm = need || err != nil || p.DropsData
	}
	// "Teruskan promote" is judged by the gate of the promote's start and
	// takes its backup tick, as Ulangi of this job would: the list and the
	// tick are drawn for the box even where T12b hides Ulangi.
	if p.Unsent != nil && p.Unsent.CanContinue() && p.Gate == nil {
		if in, gated := orchestrator.JobGateInput(job); gated {
			p.Gate = a.gateFor(in, true)
		}
	}
	p.ApproveLight = p.CanApprove && !p.NeedsConfirm && masterRestartApproval(job)
	if (p.CanApprove || p.CanRetry) && p.NeedsConfirm {
		// The list G14 points at; the gate asks no agent.
		if in, gated := orchestrator.JobGateInput(job); gated {
			p.Gate = a.gateFor(in, true)
			p.BackupTick = rebuildAsksBackupTick(in, job) && p.Gate != nil && p.Gate.NeedsAck
		}
	}
	if p.CanRetry && p.NeedsConfirm && !p.DropsData && job.Kind == orchestrator.KindPromotePlanned {
		pp := promoteParamsOf(job)
		p.PromoteRetry = true
		p.PromoteRetryText = fmt.Sprintf("Promote %s %s menjadi master baru menggantikan %s.", modeWord(proto.PromotePlanned),
			a.serverName(pp.CandidateServerID), a.serverName(params.MasterServerID))
	}
	if p.CanApprove && p.DropsData && params.RebuildOldMaster && job.Kind == orchestrator.KindCreateReplica {
		p.ApproveConns = &retryView{Server: srv, Form: "form-setujui"}
		if !params.copyDoneReconnectWait() {
			p.ApproveConns.AcceptLabel = acceptLabel(a.connectionsOf(r.Context(), srv))
		}
		if p.ApproveConns.Warnings, err = a.unsettledWarnings(srv); err != nil {
			a.internalError(w, "leftover warnings", err)
			return
		}
	}
	if p.CanRetry && params.RebuildOldMaster && job.Kind == orchestrator.KindCreateReplica {
		if p.RebuildURL, err = a.rebuildURL(srv); err != nil {
			a.internalError(w, "old master check", err)
			return
		}
	}
	if p.CanRetry && p.DropsData && opensDialog(r, "ulangi") {
		p.OpenRetry = true
		v, err := a.retryView(r, srv, job, steps, params)
		if err != nil {
			a.internalError(w, "retry dialog", err)
			return
		}
		p.Retry = v
	}
	switch job.Kind {
	case orchestrator.KindCreateReplica, orchestrator.KindAddDatabases, orchestrator.KindRemoveDatabases,
		orchestrator.KindRepairLink:
		if job.Kind == orchestrator.KindCreateReplica {
			p.Databases = params.Databases
		}
		p.Changed, p.DropData = params.Change, params.DropData
		if m, err := a.Store.GetServer(params.MasterServerID); err == nil {
			p.Master = &m
		}
	}
	for len(p.Log) < jobLogMaxLines {
		lines, err := a.Store.JobLog(job.ID, p.LastLogID, 0)
		if err != nil {
			a.internalError(w, "job log", err)
			return
		}
		if len(lines) == 0 {
			break
		}
		p.Log = append(p.Log, lines...)
		p.LastLogID = lines[len(lines)-1].ID
	}
	p.LogCut = len(p.Log) >= jobLogMaxLines
	p.LogMax = jobLogMaxLines
	a.render.renderStatus(w, status, "job_detail", p)
}

// jobLogLine is a job.log line as GET /jobs/{id}/log answers it, the
// fields of the SSE job_log event.
type jobLogLine struct {
	ID      int64     `json:"id"`
	TS      time.Time `json:"ts"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

// jobLog answers the job's log lines with an id above ?after= as a JSON
// array, oldest first and at most 500: the job page fetches the lines an
// SSE reconnect missed.
func (a *app) jobLog(w http.ResponseWriter, r *http.Request) {
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || after < 0 {
		http.Error(w, "parameter after tidak valid", http.StatusBadRequest)
		return
	}
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	lines, err := a.Store.JobLog(job.ID, after, 500)
	if err != nil {
		a.internalError(w, "job log", err)
		return
	}
	out := make([]jobLogLine, 0, len(lines))
	for _, l := range lines {
		out = append(out, jobLogLine{ID: l.ID, TS: l.TS, Level: l.Level, Message: l.Message})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// jobStateStep is one step as GET /jobs/{id}/state answers it, in the words
// of a job_update event.
type jobStateStep struct {
	Step    int    `json:"step"`
	Status  string `json:"step_status"`
	Message string `json:"message"`
}

// jobState answers the job's status and steps: the job page asks when its
// event stream (re)connects, for the job_update events it missed.
func (a *app) jobState(w http.ResponseWriter, r *http.Request) {
	job, steps, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	out := struct {
		Status string         `json:"status"`
		Steps  []jobStateStep `json:"steps"`
	}{Status: job.Status, Steps: make([]jobStateStep, 0, len(steps))}
	for _, s := range steps {
		out.Steps = append(out.Steps, jobStateStep{Step: s.Idx, Status: s.Status, Message: s.Message})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// jobFromPath loads the job named by {id}, answering 404 (or 500) and
// returning false when it cannot.
func (a *app) jobFromPath(w http.ResponseWriter, r *http.Request) (store.Job, []store.JobStep, bool) {
	id := r.PathValue("id")
	if !jobIDPattern.MatchString(id) {
		http.Error(w, msgJobNotFound, http.StatusNotFound)
		return store.Job{}, nil, false
	}
	job, steps, err := a.Store.GetJob(id)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, msgJobNotFound, http.StatusNotFound)
		return store.Job{}, nil, false
	}
	if err != nil {
		a.internalError(w, "get job", err)
		return store.Job{}, nil, false
	}
	return job, steps, true
}

func (a *app) approveJob(w http.ResponseWriter, r *http.Request) {
	a.confirmedJobAction(w, r, "job_approve", a.Orchestrator.Approve)
}

func (a *app) retryJob(w http.ResponseWriter, r *http.Request) {
	a.confirmedJobAction(w, r, "job_retry", a.Orchestrator.Retry)
}

func (a *app) cancelJob(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	a.jobAction(w, r, job, "job_cancel", nil, a.Orchestrator.Cancel)
}

const msgRetryRefresh = "Daftar database tidak bisa disegarkan, jadi dialog Ulangi tidak dibuka: "

// confirmedJobAction is Setujui (name "job_approve", ActJobApprove) or
// Ulangi ("job_retry", ActJobRetry) of the job of {id}; name is also the
// audit action. A job that drops data (spec 5.6) needs a fresh token for
// name on that job and its server, then, for a retry, the
// acknowledgements of its dialog: every database of the job's wipe list
// that the master lacks ticked in wipe_only[] (only names of that list),
// and accept_connections for a rebuild whose connections remain (the
// orchestrator reads them again); for an approval, the database names
// typed in confirm_db[] (the orchestrator compares them) and, for a
// rebuild, accept_connections as for a retry. A refusal leaves the job as it was: 403
// for the token, 400 for an acknowledgement, on the job page.
//
// The approval of a master restart (masterRestartApproval) that needs no
// confirmation is a light action (spec 5.1): a job_approve token for the
// job, issued with the password or through the window. It is never told
// to the orchestrator as confirmed (JobAck.Confirmed), so a window token
// cannot carry a job that needs a heavy confirmation: such a job takes
// the heavy path above, which refuses a window token, and the
// orchestrator refuses it unconfirmed should it have become one since
// NeedsConfirm was read. Other approvals of jobs that drop no data, and
// every Ulangi that needs no confirmation, stay without a token (K23).
func (a *app) confirmedJobAction(w http.ResponseWriter, r *http.Request, name string, do func(string, orchestrator.JobAck) error) {
	job, steps, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	// An approve form that showed another request than the job waits for is
	// refused before its token is used; Approve checks again under its lock.
	shown := r.PostFormValue("approval")
	if name == ActJobApprove && job.Status == store.JobWaiting && shown != orchestrator.ApprovalFingerprint(job, steps) {
		a.audit(r, name, auditJob, job.ServerID, map[string]any{"job_id": job.ID, "kind": job.Kind},
			a.outcomeOf(orchestrator.ErrApprovalStale))
		a.Logger.Warn("job action refused", "action", name, "job", job.ID, "err", "the approve form is stale")
		a.renderJobFlash(w, r, http.StatusConflict, orchestrator.ErrApprovalStale.Error(), "")
		return
	}
	need, err := a.Orchestrator.NeedsConfirm(job.ID)
	if err != nil {
		a.internalError(w, "needs confirm check", err)
		return
	}
	ack := orchestrator.JobAck{Approval: &orchestrator.ApprovalSeen{}, Shown: shown}
	detail := retryAuditDetail(job, name, need)
	if need {
		// A superseded job may not run again (the orchestrator refuses it
		// first too): refused before its gate, whose rows and fixes speak
		// of what the job would run on, and before its token. The page
		// shows why (its superseded banner, drawn for a job that is
		// waiting, failed or partial: offeredAgain). Any other job goes
		// on to the orchestrator's answer for its state, as before; so
		// does an action without a confirmation (a promote past the point
		// of no return).
		if reason := a.Orchestrator.Superseded(job.ID); reason != "" && offeredAgain(job) {
			err := orchestrator.SupersededRefusal(reason)
			if text := a.Orchestrator.DetachedPromoteText(job.ID); text != "" {
				err = errors.New(text)
			}
			a.audit(r, name, auditJob, job.ServerID, detail, a.outcomeOf(err))
			a.Logger.Warn("job action refused", "action", name, "job", job.ID, "err", logErr(err))
			a.renderJob(w, r, http.StatusConflict, "")
			return
		}
		// An Ulangi the orchestrator refuses whatever is acked
		// (RetryRefused) is refused with its words before the gate and
		// the token too (final review web M5, Task 18 M-A).
		if name == ActJobRetry && offeredAgain(job) {
			if refused := a.Orchestrator.RetryRefused(job.ID); refused != "" {
				a.audit(r, name, auditJob, job.ServerID, detail, refused)
				a.Logger.Warn("job action refused", "action", name, "job", job.ID, "err", refused)
				a.renderJobFlash(w, r, http.StatusConflict, refused, "")
				return
			}
		}
		// The precondition gate of what the job runs on, before the token
		// (a promote past the point of no return, or sent, is never judged
		// again); a planned promote's also asks for the backup tick, and so
		// does a rebuild's before its attempt destroyed data on the old
		// master. The tick goes to the orchestrator only with the token.
		if in, gated := orchestrator.JobGateInput(job); gated {
			var backupAck *bool
			if in.Action == orchestrator.GatePromotePlanned || rebuildAsksBackupTick(in, job) {
				ack.BackupAck = r.PostFormValue("backup_ack") == "1"
				backupAck = &ack.BackupAck
				detail["backup_ack"] = ack.BackupAck
			}
			if g := a.gateCheck(in, backupAck); g.status != 0 {
				a.audit(r, name, auditJob, job.ServerID, detail, g.outcome)
				a.renderJob(w, r, g.status, g.flash)
				return
			}
		}
		if !a.requireConfirm(w, r, jobConfirmAction(name, job.ID), auditJob, job.ServerID) {
			return
		}
		ack.Confirmed = true
		if name == ActJobApprove {
			ack.TypedDatabases = r.PostForm["confirm_db[]"]
			ack.AcceptConnections = paramsOf(job).RebuildOldMaster && r.PostFormValue("accept_connections") == "1"
		}
		if name == ActJobRetry {
			params := paramsOf(job)
			ack.WipeOnly = r.PostForm["wipe_only[]"]
			ack.AcceptConnections = params.RebuildOldMaster && r.PostFormValue("accept_connections") == "1"
			refused, err := a.retryAckRefused(params, ack.WipeOnly)
			if err != nil {
				a.internalError(w, "get inventory", err)
				return
			}
			if refused != "" {
				detail["wipe_only"] = ack.WipeOnly
				a.audit(r, name, auditJob, job.ServerID, detail, refused)
				a.Logger.Warn("job action refused", "action", name, "job", job.ID, "err", refused)
				a.renderJob(w, r, http.StatusBadRequest, refused)
				return
			}
		}
		auditJobAck(detail, job, name, ack)
	} else if name == ActJobApprove && masterRestartApproval(job) {
		// A light action (spec 5.1): its token may come through the
		// password window. ack.Confirmed stays false: the orchestrator,
		// which re-checks under its lock whether the job now needs a
		// confirmation, refuses it should that have changed since.
		if !a.requireConfirmLight(w, r, jobConfirmAction(name, job.ID), auditJob, job.ServerID) {
			return
		}
	}
	a.jobActionDetail(w, r, job, name, ack.Approval, detail, func(id string) error { return do(id, ack) })
}

// rebuildAsksBackupTick reports whether Setujui or Ulangi of job, gated by
// in, asks the backup tick of a rebuild's start
// (orchestrator.RebuildAsksBackupTick), when the gate's backup row asks.
func rebuildAsksBackupTick(in orchestrator.GateInput, job store.Job) bool {
	return in.Action == orchestrator.GateRebuildOldMaster && orchestrator.RebuildAsksBackupTick(job)
}

// masterRestartApproval: Setujui of job is "Restart MySQL di master
// sekarang". A prepare_master job waits only for that restart
// (orchestrator.WaitRestart), so every approval of one is decided as the
// restart, whatever the job's state was read as: a job read a moment
// before it starts waiting cannot be approved without the token.
func masterRestartApproval(job store.Job) bool {
	return job.Kind == orchestrator.KindPrepareMaster
}

// retryAuditDetail is the audit detail of action name (Setujui or Ulangi)
// of job: its id and kind; for Ulangi of a promote, the fields its start
// recorded when it needs a confirmation (a planned promote not sent:
// candidate, mode, the acceptances, backup_ack; spec 5.2), else that it
// continues a promote past the point of no return or sent
// (continuation).
func retryAuditDetail(job store.Job, name string, need bool) map[string]any {
	detail := map[string]any{"job_id": job.ID, "kind": job.Kind}
	switch {
	case name != ActJobRetry:
	case job.Kind == orchestrator.KindPromotePlanned && need:
		pp := promoteParamsOf(job)
		detail["candidate"] = pp.CandidateServerID
		detail["mode"] = proto.PromotePlanned
		detail["accept_partial"] = pp.PartialCandidate
		detail["accept_unreachable"] = pp.AcceptUnreachable
		detail["accept_branched"] = pp.AcceptBranched
		detail["backup_ack"] = false
	case job.Kind == orchestrator.KindPromotePlanned || job.Kind == orchestrator.KindPromoteEmergency:
		detail["continuation"] = true
	}
	return detail
}

// promoteJobParams are the fields of a promote job's params its retry's
// audit and page read.
type promoteJobParams struct {
	CandidateServerID int64   `json:"candidate_server_id"`
	PartialCandidate  bool    `json:"partial_candidate"`
	AcceptUnreachable []int64 `json:"accept_unreachable"`
	AcceptBranched    bool    `json:"accept_branched"`
	PastPoint         bool    `json:"past_point"`
}

// promoteParamsOf reads job's promote params; unreadable params read as
// none.
func promoteParamsOf(job store.Job) promoteJobParams {
	var p promoteJobParams
	_ = json.Unmarshal([]byte(job.ParamsJSON), &p)
	if p.AcceptUnreachable == nil {
		p.AcceptUnreachable = []int64{}
	}
	return p
}

// retryAckRefused checks the wipe_only[] of a retry against the job's wipe
// list and the master's stored inventory (which /retry/prepare refreshed
// for the dialog): each name once and on the list, and every listed name
// the master lacks among them. The orchestrator checks the list against a
// fresh read of the master again before anything is dropped.
func (a *app) retryAckRefused(params jobParams, only []string) (string, error) {
	seen := make(map[string]bool, len(only))
	for _, d := range only {
		if seen[d] || !slices.Contains(params.WipeList, d) {
			return msgWipeList, nil
		}
		seen[d] = true
	}
	if len(params.WipeList) == 0 {
		return "", nil
	}
	g, err := a.retryWipeGroups(params)
	if err != nil {
		return "", err
	}
	for _, d := range g.ReplicaOnly {
		if !seen[d] {
			return msgWipeList, nil
		}
	}
	return "", nil
}

// retryWipeGroups groups the job's wipe list on the master's stored
// inventory, as the Resync dialog groups the replica's databases.
func (a *app) retryWipeGroups(params jobParams) (wipeGroups, error) {
	masterInv, err := a.inventory(params.MasterServerID)
	if err != nil {
		return wipeGroups{}, err
	}
	list := make([]proto.DatabaseInfo, 0, len(params.WipeList))
	for _, d := range params.WipeList {
		list = append(list, proto.DatabaseInfo{Name: d})
	}
	return groupWipe(list, masterInv.Databases, params.Databases), nil
}

// retryView fills the retry dialog of job, on srv with steps and params.
func (a *app) retryView(r *http.Request, srv store.Server, job store.Job, steps []store.JobStep,
	params jobParams) (*retryView, error) {
	v := &retryView{Server: srv, CopyDone: orchestrator.RetrySkipsCopy(job, steps),
		MaybeDropped: orchestrator.CopyMayHaveDropped(job, steps)}
	if len(params.WipeList) > 0 {
		g, err := a.retryWipeGroups(params)
		if err != nil {
			return nil, err
		}
		v.Wipe = g
		v.Wipe.CopyDone = v.CopyDone
	}
	if params.RebuildOldMaster {
		v.AcceptLabel = acceptLabel(a.connectionsOf(r.Context(), srv))
		w, err := a.unsettledWarnings(srv)
		if err != nil {
			return nil, err
		}
		v.Warnings = w
	}
	return v, nil
}

// unsettledWarnings are the leftover warnings of a rebuild of srv while its
// quarantine has not ended (role quarantined): what the rebuild form says
// (leftoverWarnings). None once the settle made it a replica: its data was
// replaced.
func (a *app) unsettledWarnings(srv store.Server) ([]string, error) {
	if srv.Role != store.RoleQuarantined {
		return nil, nil
	}
	return a.leftoverWarnings(srv)
}

// prepareRetry reads the databases of the job's server and of its master
// again when the job drops a list of databases (the retry dialog groups
// them on fresh lists, spec 5.6) and returns to the job page with the
// retry dialog open. A failed read is shown there and opens nothing. While
// a job its page still offers Ulangi for has its gate held by a report
// that is not live (retryHeldByStaleReport) it reads nothing and shows the
// page again with G14.
func (a *app) prepareRetry(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	if params := paramsOf(job); len(params.WipeList) > 0 {
		if held := a.retryHeldByStaleReport(job); len(held) > 0 {
			status, flash := a.startRefusal(&orchestrator.GateError{Rows: held}, http.StatusConflict)
			a.renderJob(w, r, status, flash)
			return
		}
		_, err := a.Orchestrator.RefreshInventory(r.Context(), job.ServerID)
		if err == nil {
			_, err = a.Orchestrator.RefreshInventory(r.Context(), params.MasterServerID)
		}
		a.audit(r, "mysql_refresh", auditJob, job.ServerID, map[string]any{"reason": "retry", "job_id": job.ID}, a.outcomeOf(err))
		if err != nil {
			a.Logger.Warn("refresh inventories for retry", "job", job.ID, "err", logErr(err))
			a.renderJob(w, r, http.StatusBadRequest, msgRetryRefresh+a.shownError(err))
			return
		}
	}
	http.Redirect(w, r, jobURL(job.ID)+"?buka=ulangi", http.StatusSeeOther)
}

// offeredAgain reports whether job's page offers Setujui or Ulangi, before
// the superseded and refused checks: the job waits, failed or is partial.
func offeredAgain(job store.Job) bool {
	switch job.Status {
	case store.JobWaiting, store.JobFailed, store.JobPartial:
		return true
	}
	return false
}

// retryHeldByStaleReport is heldByStaleReport for a job whose page still
// offers Ulangi, and so draws the Prasyarat list G14 points at: failed or
// partial, then not superseded, then not refused (renderJobFlash's order).
// Any other job reads no gate (nil): /retry/prepare goes on as it did
// before the gate was read there.
func (a *app) retryHeldByStaleReport(job store.Job) []orchestrator.GateRow {
	if job.Status != store.JobFailed && job.Status != store.JobPartial {
		return nil
	}
	if a.Orchestrator.Superseded(job.ID) != "" || a.Orchestrator.RetryRefused(job.ID) != "" {
		return nil
	}
	return a.heldByStaleReport(job)
}

// heldByStaleReport is the red rows that hold the gate of job's retry
// when one of them is the master-pin row of a master whose report is not
// live (monitor.Live, the notion the gate judges that row by, K43): no
// inventory read turns it green, so /retry/prepare reads none and shows
// the page again. nil otherwise, and when the gate cannot be read (the
// retry judges it again).
func (a *app) heldByStaleReport(job store.Job) []orchestrator.GateRow {
	in, gated := orchestrator.JobGateInput(job)
	if !gated {
		return nil
	}
	g, err := a.Orchestrator.Gate(in)
	if err != nil {
		return nil
	}
	held := g.Held()
	for _, row := range held {
		if row.Key != gateKeyMasterPin {
			continue
		}
		if v, _ := a.Monitor.View(in.MasterID); !a.liveReport(in.MasterID, v) {
			return held
		}
	}
	return nil
}

// gateKeyMasterPin is the key of the gate's master-pin row (GateRow.Key).
const gateKeyMasterPin = "master_pin"

// jobAction runs do on job and returns to its page; a refusal is shown
// there: 400 for connections the rebuild's retry must acknowledge, 403 for
// a job that needs a confirmation, 409 otherwise (the job is not in a state
// that allows it). name is the audit action; the entry's target is the
// job's server. seen, when set, is where do hands back the approval a
// rebuild's retry or approval decided on (audited).
func (a *app) jobAction(w http.ResponseWriter, r *http.Request, job store.Job, name string, seen *orchestrator.ApprovalSeen,
	do func(jobID string) error) {
	a.jobActionDetail(w, r, job, name, seen, map[string]any{"job_id": job.ID, "kind": job.Kind}, do)
}

// jobActionDetail is jobAction auditing detail (with the approval a
// rebuild decided on added).
func (a *app) jobActionDetail(w http.ResponseWriter, r *http.Request, job store.Job, name string, seen *orchestrator.ApprovalSeen,
	detail map[string]any, do func(jobID string) error) {
	err := do(job.ID)
	if seen != nil && job.Kind == orchestrator.KindCreateReplica && paramsOf(job).RebuildOldMaster {
		localApprovalDetail(seen, detail)
	}
	a.audit(r, name, auditJob, job.ServerID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("job action refused", "action", name, "job", job.ID, "err", logErr(err))
		status := http.StatusConflict
		switch {
		case errors.Is(err, orchestrator.ErrConnectionsRemain), errors.Is(err, orchestrator.ErrAddExistingNames):
			status = http.StatusBadRequest
		case errors.Is(err, orchestrator.ErrJobNeedsConfirm):
			status = http.StatusForbidden
		}
		status, flash := a.startRefusal(err, status)
		a.renderJobFlash(w, r, status, flash, refusalJob(err))
		return
	}
	a.Logger.Info("job action", "action", name, "job", job.ID, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(job.ID), http.StatusSeeOther)
}

// unlockPromoteLock is "Buka kunci promote" of the planned promote job of
// {id} (K11), from its page or the master page: no confirmation token and
// no gate (spec 5.2; the orchestrator and the master's agent check), and
// audited as promote_unlock_lock with its result (opened, not_locked, or
// the refusal's code). The job page follows, with T10 or T10b, or the
// refusal.
func (a *app) unlockPromoteLock(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	out, err := a.Orchestrator.UnlockPromoteLock(r.Context(), job.ID)
	result := "error"
	switch {
	case err == nil && out == orchestrator.UnlockOpened:
		result = "opened"
	case err == nil && out == orchestrator.UnlockNotLocked:
		result = "not_locked"
	default:
		if e, ok := errors.AsType[*orchestrator.UnlockLockError](err); ok {
			result = e.Code
		}
	}
	a.audit(r, "promote_unlock_lock", auditJob, job.ServerID, map[string]any{"job_id": job.ID, "result": result}, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("promote lock unlock refused", "job", job.ID, "result", result, "err", logErr(err))
		a.renderJobFlash(w, r, http.StatusConflict, a.shownError(err), refusalJob(err))
		return
	}
	a.Logger.Info("promote lock unlocked", "job", job.ID, "result", result, "by", auth.UsernameFrom(r.Context()))
	notice := noticeUnlockOpened
	if out == orchestrator.UnlockNotLocked {
		notice = noticeUnlockNotLocked
	}
	http.Redirect(w, r, jobURL(job.ID)+"?pesan="+notice, http.StatusSeeOther)
}

func jobURL(id string) string { return "/jobs/" + id }

// unsentView is the decision box as the job page draws it.
type unsentView struct {
	orchestrator.UnsentBox
	ServerID int64
	// Claimed: the lock is claimed, so "Buka master" is not offered.
	Claimed bool
}

// isSentInvalid reports whether err is P199 (decideSent could not decide).
func isSentInvalid(err error) bool {
	e, ok := errors.AsType[*orchestrator.PromoteSentError](err)
	return ok && e.Code == orchestrator.PromoteSentInvalid
}

// msgContinueSentTick is P280 (Task D16b): "Teruskan promote" of a sent
// promote's box posted without the tick.
const msgContinueSentTick = `Centang kotak persetujuan di bawah tombol "Teruskan promote" untuk melanjutkan.`

// continueSent is "Teruskan promote" of the box of the sent promote job of
// {id}: the tick (P145, P198), the operator's password every time (a heavy
// token, never one from the password window; the action of the box of an
// unsent promote, for the same job), then the orchestrator's own fresh
// reads and checks (ContinueSentConsent), which compare the box and the
// count the dialog showed. Audited as promote_continue_sent with its result
// (started, or the refusal's code). The job page follows: the job running
// on, or the refusal.
func (a *app) continueSent(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	detail := map[string]any{"job_id": job.ID, "candidate": promoteParamsOf(job).CandidateServerID}
	detail["ack_sent"] = r.PostFormValue("ack_sent") == "1"
	box := r.PostFormValue("box")
	auditShownOwnCount(detail, r, box == "P143k" || box == "P197")
	if r.PostFormValue("ack_sent") != "1" {
		detail["result"] = "no_tick"
		a.audit(r, "promote_continue_sent", auditJob, job.ServerID, detail, msgContinueSentTick)
		a.renderJob(w, r, http.StatusBadRequest, msgContinueSentTick)
		return
	}
	if !a.requireConfirm(w, r, jobConfirmAction(ActJobContinue, job.ID), auditJob, job.ServerID) {
		return
	}
	// The box and the count the dialog showed travel with the post; they
	// are compared with the fresh reads (no count posted: none to compare).
	consented := orchestrator.NoConsent
	if v := r.PostFormValue("own_count"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			n = orchestrator.NoConsent - 1 // matches no count
		}
		consented = n
	}
	err := a.Orchestrator.ContinueSentConsent(r.Context(), job.ID, auth.UsernameFrom(r.Context()), consented,
		r.PostFormValue("box"))
	result := "started"
	if err != nil {
		result = "error"
		if e, ok := errors.AsType[*orchestrator.PromoteSentError](err); ok {
			result = e.Code
		}
	}
	detail["result"] = result
	a.audit(r, "promote_continue_sent", auditJob, job.ServerID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("continue sent promote refused", "job", job.ID, "result", result, "err", logErr(err))
		status, flash := a.startRefusal(err, http.StatusConflict)
		a.renderJobFlash(w, r, status, flash, refusalJob(err))
		return
	}
	a.Logger.Info("sent promote continued by choice", "job", job.ID, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(job.ID), http.StatusSeeOther)
}

// cancelSent is "Batalkan promote" of the box of the sent promote job of
// {id}: the operator's password every time (a heavy job_cancel_promote
// token, never one from the password window), then the orchestrator's own
// fresh reads and checks (CancelSent), which hold the candidate and send
// nothing to the old master. Audited as promote_cancel_sent with its result
// (cancelled, or the refusal's code) under the operator's name. The job
// page follows: the failed job with P146, or the refusal.
func (a *app) cancelSent(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	if !a.requireConfirm(w, r, jobConfirmAction(ActJobCancelPromote, job.ID), auditJob, job.ServerID) {
		return
	}
	detail := map[string]any{"job_id": job.ID, "candidate": promoteParamsOf(job).CandidateServerID}
	err := a.Orchestrator.CancelSent(r.Context(), job.ID, auth.UsernameFrom(r.Context()))
	result := "cancelled"
	if err != nil {
		result = "error"
		if e, ok := errors.AsType[*orchestrator.PromoteSentError](err); ok {
			result = e.Code
		} else if e, ok := errors.AsType[*orchestrator.PromoteCancelError](err); ok {
			result = e.Code
		}
	}
	detail["result"] = result
	a.audit(r, "promote_cancel_sent", auditJob, job.ServerID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("cancel sent promote refused", "job", job.ID, "result", result, "err", logErr(err))
		status, flash := a.startRefusal(err, http.StatusConflict)
		a.renderJobFlash(w, r, status, flash, refusalJob(err))
		return
	}
	a.Logger.Info("sent promote cancelled by choice", "job", job.ID, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(job.ID), http.StatusSeeOther)
}

// msgOpenMasterTick: "Buka master" posted without the tick (P255, not in
// the spec).
const msgOpenMasterTick = `Centang kotak persetujuan di bawah tombol "Buka master" untuk melanjutkan.`

// openMaster is "Buka master" of the planned promote job of {id}: the
// operator's password every time (a heavy job_open_master token, never one
// from the password window), the tick of P150, and the orchestrator's own
// checks and the agents' (OpenMaster). Audited as promote_open_master with
// its result (opened, not_locked, or the refusal's code) under the
// operator's name. The job page follows, with T10 or T10b, or the refusal.
func (a *app) openMaster(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	detail := map[string]any{"job_id": job.ID, "candidate": promoteParamsOf(job).CandidateServerID}
	detail["ack_own"] = r.PostFormValue("ack_own") == "1"
	auditShownOwnCount(detail, r, true)
	// The tick before the token, as the emergency promote's: a post
	// without it leaves the token unused.
	if r.PostFormValue("ack_own") != "1" {
		detail["result"] = "no_tick"
		a.audit(r, "promote_open_master", auditJob, job.ServerID, detail, msgOpenMasterTick)
		a.renderJob(w, r, http.StatusBadRequest, msgOpenMasterTick)
		return
	}
	if !a.requireConfirm(w, r, jobConfirmAction(ActJobOpenMaster, job.ID), auditJob, job.ServerID) {
		return
	}
	// The count the operator saw and ticked travels with the post; it is
	// only compared with the live reads (an unreadable one is 0: refused).
	consented, _ := strconv.Atoi(r.PostFormValue("own_count"))
	out, err := a.Orchestrator.OpenMaster(r.Context(), job.ID, auth.UsernameFrom(r.Context()), consented)
	result := "error"
	switch {
	case err == nil && out == orchestrator.UnlockOpened:
		result = "opened"
	case err == nil && out == orchestrator.UnlockNotLocked:
		result = "not_locked"
	default:
		if e, ok := errors.AsType[*orchestrator.UnlockLockError](err); ok {
			result = e.Code
		}
	}
	detail["result"] = result
	a.audit(r, "promote_open_master", auditJob, job.ServerID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("open master refused", "job", job.ID, "result", result, "err", logErr(err))
		a.renderJobFlash(w, r, http.StatusConflict, a.shownError(err), refusalJob(err))
		return
	}
	a.Logger.Info("master opened leaving the candidate's transactions", "job", job.ID, "result", result,
		"by", auth.UsernameFrom(r.Context()))
	notice := noticeUnlockOpened
	if out == orchestrator.UnlockNotLocked {
		notice = noticeUnlockNotLocked
	}
	http.Redirect(w, r, jobURL(job.ID)+"?pesan="+notice, http.StatusSeeOther)
}

// continuePromote is "Teruskan promote" of the planned promote job of
// {id}: the operator's password every time (a heavy job_continue_promote
// token, never one from the password window), the gate and backup tick of
// the promote's start (the job page shows the tick when the gate asks for
// it), and the orchestrator's own guard (ContinueUnsent), which compares
// the count the dialog showed (own_count) with the live reads in the same
// request. Audited as promote_continue with its result (started, or the
// refusal's code) under the operator's name. The job page follows: the job
// running on, or the refusal.
func (a *app) continuePromote(w http.ResponseWriter, r *http.Request) {
	job, _, ok := a.jobFromPath(w, r)
	if !ok {
		return
	}
	detail := map[string]any{"job_id": job.ID, "candidate": promoteParamsOf(job).CandidateServerID}
	backupAck := r.PostFormValue("backup_ack") == "1"
	auditShownOwnCount(detail, r, true)
	if in, gated := orchestrator.JobGateInput(job); gated {
		var ack *bool
		if in.Action == orchestrator.GatePromotePlanned {
			ack = &backupAck
			detail["backup_ack"] = backupAck
			// Only this button's own check, for a promote job recorded but
			// not sent: the job's lock record stands and the decision box of
			// the job is offered (ContinueUnsent checks it again under its
			// lock). It lets the Pin master row read a live quarantined pin
			// as green.
			in.ContinueSent = a.Orchestrator.UnlockLockOffered(job.ID)
		}
		if g := a.gateCheck(in, ack); g.status != 0 {
			detail["result"] = "gate"
			a.audit(r, "promote_continue", auditJob, job.ServerID, detail, g.outcome)
			a.renderJob(w, r, g.status, g.flash)
			return
		}
	}
	if !a.requireConfirm(w, r, jobConfirmAction(ActJobContinue, job.ID), auditJob, job.ServerID) {
		return
	}
	// The count the operator saw travels with the post; it is only compared
	// with the live reads (an unreadable one is 0: refused).
	consented, _ := strconv.Atoi(r.PostFormValue("own_count"))
	err := a.Orchestrator.ContinueUnsent(r.Context(), job.ID, auth.UsernameFrom(r.Context()), consented, backupAck)
	result := "started"
	if err != nil {
		result = "error"
		if e, ok := errors.AsType[*orchestrator.UnlockLockError](err); ok {
			result = e.Code
		}
	}
	detail["result"] = result
	a.audit(r, "promote_continue", auditJob, job.ServerID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("continue promote refused", "job", job.ID, "result", result, "err", logErr(err))
		status, flash := a.startRefusal(err, http.StatusConflict)
		a.renderJobFlash(w, r, status, flash, refusalJob(err))
		return
	}
	a.Logger.Info("planned promote continued with the lock standing", "job", job.ID, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(job.ID), http.StatusSeeOther)
}

// claimedJobStands reports whether the lock record of job, a planned promote
// that ended without succeeding, stands while its old master reports the lock
// claimed (at most one bounded live read, and none for any other job). False
// when either cannot be read, and while another promote works on that lock.
func (a *app) claimedJobStands(ctx context.Context, job store.Job, master int64) bool {
	switch job.Status {
	case store.JobFailed, store.JobPartial, store.JobCanceled:
	default:
		return false
	}
	recs, err := a.Orchestrator.LockRecords(master)
	return err == nil && slices.ContainsFunc(recs, func(rec orchestrator.LockRecord) bool { return rec.JobID == job.ID }) &&
		!a.promoteActive(master) && a.lockClaimed(ctx, master)
}

// promoteActive reports whether a promote job of master is queued, running or
// waiting: its own run decides about the lock, so no page tells the operator
// to run unlock-master meanwhile (P179). A store that cannot be read counts as
// active.
func (a *app) promoteActive(master int64) bool {
	topo, err := a.Store.GetTopologyByMaster(master)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err == nil {
		var active bool
		_, active, err = a.Store.ActiveJobForTopology(topo.ID, orchestrator.KindPromotePlanned, orchestrator.KindPromoteEmergency)
		if err == nil {
			return active
		}
	}
	a.Logger.Warn("active promote check", "master", master, "err", logErr(err))
	return true
}

// lockClaimed reports whether the old master's promote lock is claimed: from
// its live health report when it carries the claim (no read), else from one
// live read of its status. Unreadable is false: the page then stays as it was.
func (a *app) lockClaimed(ctx context.Context, serverID int64) bool {
	if v, ok := a.Monitor.View(serverID); ok && v.Snap != nil && v.Snap.MySQLOK && v.Snap.PromoteLockClaimed && a.liveReport(serverID, v) {
		return true
	}
	cs := a.Orchestrator.OldMasterClaim(ctx, serverID)
	return cs.Known && cs.Claimed
}
