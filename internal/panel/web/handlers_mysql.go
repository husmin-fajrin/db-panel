package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Orchestrator runs the MySQL operations the UI starts; the panel passes
// its *orchestrator.Runner.
type Orchestrator interface {
	Connect(ctx context.Context, serverID int64, p proto.ConnectParams) (proto.ConnectResult, error)
	RefreshInventory(ctx context.Context, serverID int64) (proto.ConnectResult, error)
	StartPrepareMaster(ctx context.Context, serverID int64) (string, error)
	StartCreateReplica(ctx context.Context, p orchestrator.CreateReplicaParams) (string, error)
	StartAddDatabases(ctx context.Context, replicaServerID int64, databases []string) (string, error)
	StartRemoveDatabases(ctx context.Context, replicaServerID int64, databases []string, dropData bool) (string, error)
	StartResync(ctx context.Context, p orchestrator.ResyncParams) (string, error)
	StartRepairLink(ctx context.Context, replicaServerID int64, user string) (string, error)
	RepairOffer(rep store.Replica) (orchestrator.RepairOffer, error)
	// MasterAccountNotes is what the master page says about the replica
	// accounts on the topology's master; it asks no agent.
	MasterAccountNotes(topologyID int64) (owed, unknown []string)
	// StartMySQLTLS installs a new MySQL certificate on the server.
	StartMySQLTLS(ctx context.Context, serverID int64) (string, error)
	// Direct controls: refused while the server has an unfinished job.
	StopReplica(ctx context.Context, serverID int64) error
	// TakeControlWarning is the warning an agent gave to the last control of
	// serverID that runs no job (Start replika, Lepas replika), labelled as
	// the agent's words, once; "" when there is none.
	TakeControlWarning(serverID int64) string
	// StartReplica reports whether the agent released a hold (P140).
	StartReplica(ctx context.Context, serverID int64) (released bool, err error)
	// HeldView is what the replica page shows of the agent's hold.
	HeldView(serverID int64) (orchestrator.HeldView, error)
	// HeldWithoutRow is whether the server's live report carries a hold and
	// the panel has no replica row for it (P237).
	HeldWithoutRow(serverID int64) (since time.Time, held bool)
	Relock(ctx context.Context, serverID int64) error
	UnlockMaster(ctx context.Context, serverID int64) error
	DetachReplica(ctx context.Context, serverID int64) (orchestrator.DetachResult, error)
	// PromoteCandidateUnproven reports whether the replica may be the
	// writable master of a sent promote that is not proven over.
	PromoteCandidateUnproven(serverID int64) bool
	DeleteServer(ctx context.Context, serverID int64) error
	// DeleteUnquarantined deletes a quarantined old master whose
	// quarantine never arrived (a dead server); guard it with a typed
	// confirmation.
	DeleteUnquarantined(ctx context.Context, serverID int64) error
	// Approve and Retry refuse a job that needs a confirmation
	// (NeedsConfirm: it drops data, or it is a planned promote whose
	// mysql.promote was not sent) without ack.Confirmed: the handler
	// judges its gate, then consumes a job_approve or job_retry token for
	// that job first. DropsData says whether it drops data (the database
	// list of its dialog).
	Approve(jobID string, ack orchestrator.JobAck) error
	Retry(jobID string, ack orchestrator.JobAck) error
	NeedsConfirm(jobID string) (bool, error)
	DropsData(jobID string) (bool, error)
	Cancel(jobID string) error
	// Superseded says why a job may no longer be approved or retried; "".
	Superseded(jobID string) string
	// DetachedPromoteText words a sent, unproven promote whose candidate was
	// detached ("" for any other job); SettleDetachedPromote settles it
	// when the candidate proves it over, and changes nothing otherwise.
	DetachedUnproven(serverID int64) bool
	DetachedPromoteText(jobID string) string
	SettleDetachedPromote(ctx context.Context, masterID int64)
	// RetryRefused says why Ulangi of a job is refused whatever is
	// confirmed (an emergency promote that failed before the master was
	// replaced); "".
	RetryRefused(jobID string) string
	// "Buka kunci promote" (spec 5.2): UnlockPromoteLock asks the master's
	// agent to lift the promote lock of a planned promote job that was
	// not sent (no token, no gate; the orchestrator refuses the rest);
	// UnlockLockOffered says whether the job page offers it; UnlockLockJob
	// is the job the master page's button acts on ("" for none; sent: the
	// job sent mysql.promote, no button).
	UnlockPromoteLock(ctx context.Context, jobID string) (orchestrator.UnlockOutcome, error)
	UnlockLockOffered(jobID string) bool
	// The decision box of a planned promote not sent whose master stays
	// locked beside a candidate with transactions of its own, and "Buka
	// master" (Task D11): UnsentDecision reads both servers live;
	// OpenMaster holds the candidate and opens the master with the set it
	// answers (the handler checked the password, token and tick);
	// UnsentBoxState says, from records, whether the box was shown when last
	// read.
	UnsentDecision(ctx context.Context, jobID string) (orchestrator.UnsentBox, error)
	OpenMaster(ctx context.Context, jobID, actor string, consented int) (orchestrator.UnlockOutcome, error)
	// ContinueUnsent is "Teruskan promote" (Task D12): consented is the
	// count of the candidate's own transactions the dialog showed,
	// backupAck the backup tick the gate's backup row asks for.
	ContinueUnsent(ctx context.Context, jobID, actor string, consented int, backupAck bool) error
	UnsentBoxState(jobID string) (box, known bool)
	// SentBox is the box (or the notice P181) of a sent, unfinished promote
	// whose candidate reads writable (Task D16b): it reads both servers live,
	// at most once at a time per job, and writes nothing. ContinueSentConsent
	// is "Teruskan promote" of that box: box and consented are what the
	// dialog showed; the handler checked the password, the token and the tick.
	SentBox(ctx context.Context, jobID string) (orchestrator.SentBoxView, error)
	ContinueSentConsent(ctx context.Context, jobID, actor string, consented int, box string) error
	// CancelSent is "Batalkan promote" of that box (Task D17): it reads both
	// servers again in the request and holds the candidate; nothing is sent
	// to the old master. The handler checked the password and the token.
	CancelSent(ctx context.Context, jobID, actor string) error
	// OldMasterOpened says whether the panel holds the evidence that the
	// old master of the partial promote job was opened after its
	// mysql.promote was sent (P142).
	OldMasterOpened(jobID string) (bool, error)
	UnlockLockJob(masterID int64) (jobID string, sent bool, err error)
	// OldMasterClaim reads the server's promote lock claim state live (its
	// mysql.status, bounded; spec 6.2): a lock the master reports claimed
	// cannot be lifted from the panel, and the pages show P403 and P420
	// instead of "Buka kunci promote". Known is false when it cannot be read.
	OldMasterClaim(ctx context.Context, serverID int64) orchestrator.ClaimState
	// LockRecords are the standing lock records of the master's planned
	// promotes, newest first; it writes nothing (K10). The promote screen
	// shows T12c from them before anything is typed.
	LockRecords(masterID int64) ([]orchestrator.LockRecord, error)
	// Promotion of a replica to master: the consideration data, the job,
	// "Sudah saya alihkan", and "Arahkan sekarang" for a replica waiting
	// to be pointed at the new master.
	PromoteView(ctx context.Context, masterServerID int64) (orchestrator.PromoteView, error)
	// PromoteViewShared is PromoteView for the views before the password
	// (the page, and a POST refused before its token): its live reads are
	// shared per master and reused for a few seconds (audit N7).
	PromoteViewShared(ctx context.Context, masterServerID int64) (orchestrator.PromoteView, error)
	// PromoteMode is the mode PromoteView would answer, from the panel's
	// own data (no agent call): the promote's POST checks the posted mode
	// with it before its gate and its token.
	PromoteMode(masterServerID int64) string
	StartPromote(ctx context.Context, p orchestrator.PromoteParams) (string, error)
	// ConfirmCutover's warning, when not "", must be shown: the old master
	// is not quarantined yet.
	ConfirmCutover(topologyID int64) (warning string, err error)
	RepointNow(ctx context.Context, replicaServerID int64) error
	// The quarantined old master (spec 5.4): "Periksa data tertinggal"
	// and "Amankan data tertinggal" start short jobs; the salvage files
	// are listed, read a chunk at a time and deleted directly. Connections
	// feeds the cutover screen (spec 5.5).
	StartLeftover(ctx context.Context, serverID int64) (string, error)
	RequarantineOldMaster(ctx context.Context, serverID int64) (proto.QuarantineResult, error)
	AcknowledgeOpen(ctx context.Context, serverID int64) error
	StartSalvage(ctx context.Context, serverID int64) (string, error)
	Connections(ctx context.Context, serverID int64) (proto.ConnectionsResult, error)
	SalvageList(ctx context.Context, serverID int64) ([]proto.SalvageFile, error)
	SalvageRead(ctx context.Context, serverID int64, name string, offset int64) (proto.SalvageReadResult, error)
	SalvageDelete(ctx context.Context, serverID int64, name string) error
	// RebuildApproval asks the server's agent whether root on it approved
	// its rebuild ("Bangun ulang sebagai replika", spec 5.2), and the code
	// to approve while not.
	RebuildApproval(ctx context.Context, serverID int64) (proto.RebuildApprovalResult, error)
	// Gate judges the preconditions of a planned action from the panel's
	// own data (no agent call, nothing written); the Start functions,
	// Retry and Approve judge it again and refuse a red row.
	Gate(in orchestrator.GateInput) (orchestrator.GateResult, error)
}

// Refusals of the precondition gate (plan 5b-2b): G14 names the labels of
// the red rows; G15 asks for the backup tick.
const (
	msgGateRed = "Tindakan ini ditolak karena ada prasyarat yang belum terpenuhi: %s. Cara memperbaikinya ada di " +
		"daftar Prasyarat di halaman ini."
	msgBackupAck = `Centang "Saya sudah memastikan ada cadangan (backup) terbaru" untuk melanjutkan.`
)

// gateRefusal is why a gated action stops before its handler consumes a
// token or starts anything; status 0: it may go on.
type gateRefusal struct {
	status  int
	flash   string // shown on the page
	outcome string // the audit entry's outcome
	// flashJob is the job flash names (Page.FlashJob, K13); "" for none.
	flashJob string
}

// gateCheck judges in (Orchestrator.Gate) for a gated handler, before its
// confirmation token: a red row is 409 with G14, audited with G0 (the red
// rows' labels only), except one the backup tick passes (AckClears, Ruling
// R83); with ack set, a backup row that asks for the tick without it is
// 400 with G15; a gate that cannot judge (an unknown server or topology, a
// store failure) is 400 with its error: the action never goes on
// unjudged.
func (a *app) gateCheck(in orchestrator.GateInput, ack *bool) gateRefusal {
	res, err := a.Orchestrator.Gate(in)
	if err != nil {
		a.Logger.Warn("gate not judged", "action", in.Action, "master", in.MasterID, "target", in.TargetID, "err", logErr(err))
		return gateRefusal{status: http.StatusBadRequest, flash: a.shownError(err), outcome: a.outcomeOf(err)}
	}
	if red := res.Held(); len(red) > 0 {
		err := &orchestrator.GateError{Rows: red}
		status, flash := a.startRefusal(err, http.StatusBadRequest)
		a.Logger.Warn("gate refused", "action", in.Action, "master", in.MasterID, "target", in.TargetID,
			"rows", (orchestrator.GateResult{Rows: red}).RedKeys())
		return gateRefusal{status: status, flash: flash, outcome: a.outcomeOf(err)}
	}
	if ack != nil && res.NeedsBackupAck() && !*ack {
		return gateRefusal{status: http.StatusBadRequest, flash: msgBackupAck, outcome: a.outcomeOf(orchestrator.ErrBackupAck)}
	}
	return gateRefusal{}
}

// startRefusal is how a gated handler shows err of a Start, Retry or
// Approve: a red row (the gate judged again under the start lock) as
// gateCheck shows it, the missing backup tick with G15, the missing
// dead-master tick of an emergency promote with D7, anything else as
// shownError with status def.
func (a *app) startRefusal(err error, def int) (status int, flash string) {
	if ge, ok := errors.AsType[*orchestrator.GateError](err); ok {
		var labels []string
		for _, r := range (orchestrator.GateResult{Rows: ge.Rows}).Red() {
			labels = append(labels, r.Label)
		}
		return http.StatusConflict, fmt.Sprintf(msgGateRed, strings.Join(labels, ", "))
	}
	if errors.Is(err, orchestrator.ErrBackupAck) {
		return http.StatusBadRequest, msgBackupAck
	}
	if errors.Is(err, orchestrator.ErrOldMasterAck) {
		return http.StatusBadRequest, msgOldMasterAck
	}
	return def, a.shownError(err)
}

// refusalMsg is a refusal with msg shown and audited (status 0: 400).
func refusalMsg(msg string) gateRefusal { return gateRefusal{flash: msg, outcome: msg} }

// startRefused is startRefusal as a gateRefusal: its audit outcome is G0
// for a *GateError (a row turned red after the handler's own gate check;
// gateCheck audits it the same), else the text shown.
func (a *app) startRefused(err error, def int) gateRefusal {
	status, flash := a.startRefusal(err, def)
	outcome := flash
	if _, ok := errors.AsType[*orchestrator.GateError](err); ok {
		outcome = a.outcomeOf(err)
	}
	return gateRefusal{status: status, flash: flash, outcome: outcome, flashJob: refusalJob(err)}
}

// refusalJob is the job a refusal names in its text (K13: T11t, T15b),
// shown as a link; "" for none.
func refusalJob(err error) string {
	if e, ok := errors.AsType[*orchestrator.LockStandsError](err); ok {
		return e.JobID
	}
	if e, ok := errors.AsType[*orchestrator.UnlockLockError](err); ok {
		return e.NewerJobID
	}
	// P167: the promote job of the candidate "Kunci kembali" was refused on.
	if e, ok := errors.AsType[*orchestrator.RelockRefusedError](err); ok {
		return e.JobID
	}
	// P173, P185: the promote job of the candidate a load was refused on.
	if e, ok := errors.AsType[*orchestrator.CandidateLoadError](err); ok {
		return e.JobID
	}
	// P61, P86, P87: the unfinished promote job a delete or detach was
	// refused on.
	if e, ok := errors.AsType[*orchestrator.PromoteUnfinishedError](err); ok {
		return e.JobID
	}
	return ""
}

const (
	msgMySQLUserRequired = "Nama pengguna MySQL wajib diisi"
	msgMySQLFieldTooLong = "Nama pengguna, kata sandi, atau host MySQL terlalu panjang"
	msgReplicaNotFound   = "Replika tidak ditemukan"
	msgReplicaTarget     = "Pilih server tujuan replika terlebih dahulu."
	msgReplicaDatabases  = "Pilih minimal satu database untuk direplikasi."
	msgReplicaTargetBad  = "Server tujuan tidak memenuhi syarat"
	msgReplicaConfirm    = "Replika belum dibuat: centang kotak persetujuan bahwa server tujuan dikunci hanya-baca dan database lamanya dibuang."
	msgReplicaAll        = "replika ini mengikuti semua database"
	msgReplicaNotReady   = "Database replika hanya bisa diubah saat replika berstatus Siap atau Perlu perhatian."
	msgNoMasterInventory = "daftar database master belum ada; hubungkan MySQL master dulu"
	msgPickDatabase      = "Pilih minimal satu database."
	msgRemoveAll         = "Lepas semua database tidak didukung; hapus replika ini bila tidak diperlukan lagi."

	msgMySQLHostBad      = "Host MySQL tidak valid: isi alamat IP atau nama host saja (tanpa spasi, garis miring, atau @), atau kosongkan untuk socket lokal."
	msgMySQLPortBad      = "Port MySQL harus angka antara 1 dan 65535, atau dikosongkan."
	msgSourceHostBad     = "Alamat master tidak valid: isi alamat IP atau nama host saja."
	msgSourcePortBad     = "Port MySQL master harus angka antara 1 dan 65535."
	msgTargetUnconnected = "MySQL di server tujuan sudah terpasang tetapi belum dihubungkan. Buka halaman server itu dan jalankan Hubungkan MySQL dulu."

	// msgSourceConfirm is T4 (spec 5.1), the light confirmation of a new
	// address for replicas; the browser fills %s with the address typed
	// (data-confirm-value-from), as text.
	msgSourceConfirm = "Ubah alamat master untuk replika menjadi %s? Replika baru dan Resync ulang akan menyalin dari alamat itu."
	// msgSourceByUser (T5) and msgSourceByJob (T5b): who set the address
	// the "Arahkan agent replika" banner asks replicas to follow, and when.
	msgSourceByUser = "Alamat ini diubah oleh %s pada %s. Pastikan itu memang alamat server %s sebelum menjalankan perintah di bawah."
	msgSourceByJob  = "Alamat ini dipasang panel saat promote (pekerjaan %s) pada %s."

	// msgDetachMasterDown is T26 (spec 5.9, R-190), in the Lepas replika
	// dialog while the master (%s) is "Diduga tumbang": a replica detached
	// and then opened by hand becomes a second master when the old one
	// comes back. A warning only: during an outage detaching must stay
	// possible.
	msgDetachMasterDown = "Master %s sedang diduga tumbang. Bila replika ini harus menggantikannya, jangan lepas: " +
		"jalankan Promote darurat dari halaman master, yang juga mengkarantina master lama. Replika yang dilepas lalu " +
		"dibuka dengan tangan menjadi master kedua saat master lama hidup lagi."

	// msgRestartReadOnly is T20 (spec 5.4 item 4): the agent reports
	// restart_read_only for a master that is not "Terkunci".
	msgRestartReadOnly = `MySQL di master ini akan menjadi baca-saja sesudah restart berikutnya, karena pengaturan baca-saja lama masih tersimpan. ` +
		`Sekarang aplikasi tetap bisa menulis. Tekan "Perbaiki pengaturan tersimpan": tidak ada restart dan tidak ada gangguan.`
	// msgStoredRepaired is T20b, the notice after "Perbaiki pengaturan
	// tersimpan" (%s: the master's name); noticeStoredRepaired names it
	// in ?pesan=.
	msgStoredRepaired    = "Pengaturan tersimpan di master %s sudah dibetulkan; master tetap bisa ditulis sesudah restart."
	noticeStoredRepaired = "tersimpan-dibetulkan"

	maxMySQLUser     = 32 // MySQL's limit for a user name
	maxMySQLPassword = 256
	maxMySQLHost     = 255

	// inventoryCap is the orchestrator's cap on an inventory's databases;
	// a list that long may be cut.
	inventoryCap = 5000
)

// notices are the success messages a redirect names in ?pesan=.
var notices = map[string]string{
	"terhubung":  "MySQL berhasil dihubungkan.",
	"disegarkan": "Data MySQL sudah diperbarui.",
	"sumber": "Alamat MySQL master untuk replika disimpan. Alamat ini diperiksa saat membuat replika berikutnya (replika harus bisa menjangkaunya). " +
		"Replika yang sudah ada perlu diarahkan ke alamat ini di servernya sendiri: lihat perintahnya di bawah.",
	"sumber-sertifikat": "Alamat MySQL master untuk replika disimpan, tetapi sertifikat MySQL master belum memuat alamat ini: " +
		"klik Pasang sertifikat MySQL di halaman server master sebelum membuat replika atau Resync ulang. " +
		"Replika yang sudah ada perlu diarahkan ke alamat ini di servernya sendiri: lihat perintahnya di bawah.",
	"dihentikan": "Replikasi dihentikan. Lag membesar sampai Anda menjalankannya lagi dengan Start replika.",
	"dijalankan": "Replikasi dijalankan lagi. Status terbaru tampil setelah laporan berikutnya dari agent.",
	// P140 (design D11): the agent proved the held server holds nothing of its own.
	noticeHoldReleased: msgHoldReleased,
	"dikunci":          "Replika dikunci hanya-baca lagi.",
	// T27 (spec 5.9, R-190): no SQL here; the guide gives it under its
	// condition.
	noticeDetachedHeld:            msgDetachedHeld,
	noticeDetachedHeldQuarantined: msgDetachedHeldQuarantined,
	"dilepas-henti": "Replika dilepas dan replikasinya dihentikan. MySQL di server ini tetap terkunci hanya-baca. " +
		"Kapan aman membukanya, dan caranya, ada di Panduan: \"Memakai bekas replika sebagai server mandiri\".",
	"kunci-dibuka":       "Kunci hanya-baca master dibuka; aplikasi bisa menulis lagi.",
	noticeRequarantined:  "Karantina sudah terpasang lagi.",                                       // P796
	noticeAcknowledged:   "Peringatan ditutup. Server ini tetap terbuka dan tidak dikunci panel.", // P829
	"diperiksa":          "Server sudah diperiksa; status di bawah memakai laporan terbaru.",
	"senyap":             "Pemberitahuan untuk server ini ditunda (Jangan ganggu).",
	"senyap-batal":       "Jangan ganggu dibatalkan; pemberitahuan untuk server ini aktif lagi.",
	"pengaturan":         "Pengaturan disimpan.",
	"cadangan":           "Pengaturan cadangan disimpan. Keadaan folder tampil setelah laporan berikutnya dari agent.",
	"cadangan-kosong":    "Folder cadangan dikosongkan; panel tidak memeriksa cadangan server ini.",
	"ditandai":           "Tanda disimpan.",
	"tanda-batal":        "Tanda dibatalkan.",
	"tes-terkirim":       "Pesan tes terkirim ke Telegram; periksa chat tujuannya.",
	"sertifikat-sendiri": "Sertifikat yang Anda unggah sekarang dipakai panel.",
	"sertifikat-panel":   "Panel kembali memakai sertifikatnya sendiri.",
	"sertifikat-nama":    "Nama tambahan disimpan; sertifikat panel sudah diperbarui.",
	"dialihkan": "Pengalihan aplikasi dicatat: promote selesai. Master lama sekarang bisa diperiksa, dibangun ulang sebagai " +
		"replika, atau dihapus dari halaman servernya.",
	"diarahkan":      "Replika diarahkan ke master baru. Status terbaru tampil setelah laporan berikutnya dari agent.",
	"berkas-dihapus": "Berkas data tertinggal dihapus dari server.",
	"dihapus": "Server dihapus dari panel. Agent di server itu masih terpasang dan terus mencoba terhubung; " +
		"matikan dengan: sudo systemctl disable --now dbpanel-agent",
}

// connectForm is what the MySQL account form shows again after an error.
// The password is never part of it.
type connectForm struct {
	User, Host string
	Port       string // as typed; "" when not given
	Open       bool   // expand the form (it was just submitted)
	// Ask: the post was refused for lack of consent to an untested
	// version; AskVersion is what the agent answered.
	Ask        bool
	AskVersion string
}

// serverView is what a server page shows besides the server itself.
type serverView struct {
	Status        int
	Flash, Notice string
	FlashJob      string // a job id Flash names (K13)
	Form          connectForm
	// Repair is the re-pairing token the post being answered created; the
	// page shows its command (spec 5.1: only this answer does). nil
	// otherwise.
	Repair *store.PairToken
}

func (a *app) serverDetail(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	a.renderServer(w, r, srv, serverView{Status: http.StatusOK, Notice: notices[r.URL.Query().Get("pesan")]})
}

// inventory returns the server's MySQL inventory; a zero one (Connected
// false) when none is stored yet.
func (a *app) inventory(serverID int64) (store.Inventory, error) {
	inv, err := a.Store.GetInventory(serverID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Inventory{ServerID: serverID}, nil
	}
	return inv, err
}

// connectMySQL is "Hubungkan MySQL": the agent stores the account and
// answers the inventory. On a server whose account is stored already
// (inventory Connected) it replaces the account the agent's guard and
// promote use: a light confirmation (ActConnectMySQL, spec 5.1), before
// any other check. The first connection needs none.
func (a *app) connectMySQL(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	inv, err := a.inventory(srv.ID)
	if err != nil {
		a.internalError(w, "get inventory", err)
		return
	}
	if inv.Connected && !a.requireConfirmLight(w, r, ActConnectMySQL, auditServer, srv.ID) {
		return
	}
	form := connectForm{
		User: strings.TrimSpace(r.PostFormValue("user")),
		Host: strings.TrimSpace(r.PostFormValue("host")),
		Port: strings.TrimSpace(r.PostFormValue("port")),
		Open: true,
	}
	password := r.PostFormValue("password")
	// The password never goes into the audit log.
	detail := map[string]any{"mysql_user": form.User, "host": form.Host}
	port := 0 // none: the socket, or 3306 with a host
	var portErr error
	if form.Port != "" {
		if port, portErr = strconv.Atoi(form.Port); portErr == nil && (port < 1 || port > 65535) {
			portErr = strconv.ErrRange
		}
		if portErr == nil {
			detail["port"] = port
		}
	}
	fail := func(msg string) {
		a.audit(r, "mysql_connect", auditServer, srv.ID, detail, msg)
		a.renderServer(w, r, srv, serverView{Status: http.StatusBadRequest, Flash: msg, Form: form})
	}
	switch {
	case form.User == "":
		fail(msgMySQLUserRequired)
		return
	case len(form.User) > maxMySQLUser || len(password) > maxMySQLPassword || len(form.Host) > maxMySQLHost:
		fail(msgMySQLFieldTooLong)
		return
	case form.Host != "" && !orchestrator.ValidHost(form.Host):
		fail(msgMySQLHostBad)
		return
	case portErr != nil:
		fail(msgMySQLPortBad)
		return
	}
	// The host goes as typed: empty makes the agent use the local socket,
	// which also reaches root@localhost with auth_socket, a non-default
	// port and a server without networking. A port is for an account MySQL
	// does not know at localhost, or a socket the agent cannot reach.
	res, err := a.Orchestrator.Connect(r.Context(), srv.ID, proto.ConnectParams{User: form.User, Password: password,
		Host: form.Host, Port: port, ConsentRequired: true, AcceptUntested: r.PostFormValue("accept_untested") == "1",
		AcceptedVersion: monitor.BoundedVersion(r.PostFormValue("accept_version"))})
	if untested, ok := errors.AsType[*orchestrator.UntestedVersionError](err); ok {
		form.Ask, form.AskVersion = true, untested.Version
		fail(untested.Error())
		return
	}
	if err != nil {
		a.Logger.Warn("mysql connect failed", "server", srv.ID, "err", logErr(err))
		fail(a.shownError(err))
		return
	}
	// The consent to an untested version is part of the record.
	if v := monitor.BoundedVersion(res.Status.Version); mysqlversion.ConsentNeeded(v, res.Status.VersionTested, res.Status.VersionFork) {
		detail["accepted_untested_version"] = monitor.ShownVersion(v)
	}
	a.audit(r, "mysql_connect", auditServer, srv.ID, detail, auditOK)
	a.Logger.Info("mysql connected", "server", srv.ID, "mysql_user", form.User, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, serverURL(srv.ID)+"?pesan=terhubung", http.StatusSeeOther)
}

func (a *app) refreshMySQL(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	_, err := a.Orchestrator.RefreshInventory(r.Context(), srv.ID)
	a.audit(r, "mysql_refresh", auditServer, srv.ID, nil, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("mysql refresh failed", "server", srv.ID, "err", logErr(err))
		a.renderServer(w, r, srv, serverView{Status: http.StatusBadRequest, Flash: a.shownError(err)})
		return
	}
	http.Redirect(w, r, serverURL(srv.ID)+"?pesan=disegarkan", http.StatusSeeOther)
}

// prepareMaster starts the prepare-master job on {id}.
func (a *app) prepareMaster(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	// A quarantined old master is never prepared: the orchestrator
	// refuses it too; refused here before any confirmation is asked.
	if srv.Role == store.RoleQuarantined {
		err := orchestrator.ErrPrepareQuarantined
		a.audit(r, "prepare_master", auditServer, srv.ID, map[string]any{}, a.outcomeOf(err))
		a.renderServer(w, r, srv, serverView{Status: http.StatusBadRequest, Flash: a.shownError(err)})
		return
	}
	// The precondition gate, before any confirmation is asked.
	if g := a.gateCheck(orchestrator.GateInput{Action: orchestrator.GatePrepareMaster, MasterID: srv.ID}, nil); g.status != 0 {
		a.audit(r, "prepare_master", auditServer, srv.ID, map[string]any{}, g.outcome)
		a.renderServer(w, r, srv, serverView{Status: g.status, Flash: g.flash})
		return
	}
	// Preparing a server that already is a master (it has a topology)
	// again needs the password confirmed; the first preparation changes
	// MySQL settings applications may already rely on: a light
	// confirmation (spec 5.1), its token may come through the window.
	_, err := a.Store.GetTopologyByMaster(srv.ID)
	switch {
	case err == nil:
		if !a.requireConfirm(w, r, ActPrepareMasterAgain, auditServer, srv.ID) {
			return
		}
	case errors.Is(err, store.ErrNotFound):
		if !a.requireConfirmLight(w, r, ActPrepareMaster, auditServer, srv.ID) {
			return
		}
	default:
		a.internalError(w, "get topology", err)
		return
	}
	id, err := a.Orchestrator.StartPrepareMaster(r.Context(), srv.ID)
	a.audit(r, "prepare_master", auditServer, srv.ID, map[string]any{"job_id": id}, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("prepare master refused", "server", srv.ID, "err", logErr(err))
		status, flash := a.startRefusal(err, http.StatusBadRequest)
		a.renderServer(w, r, srv, serverView{Status: status, Flash: flash})
		return
	}
	a.Logger.Info("prepare master started", "server", srv.ID, "job", id, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}

// replicaRow is a replica with the name of its server and its monitoring
// status.
type replicaRow struct {
	store.Replica
	ServerName string
	Status     statusView
	// Unverified: a ready replica whose replication does not verify the
	// master's certificate ("Sambungan replikasi belum diverifikasi").
	Unverified bool
}

// installMySQLTLS starts the mysql_tls job on {id} ("Pasang sertifikat
// MySQL"), with the password confirmed.
func (a *app) installMySQLTLS(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok || !a.requireConfirm(w, r, ActMySQLTLS, auditServer, srv.ID) {
		return
	}
	id, err := a.Orchestrator.StartMySQLTLS(r.Context(), srv.ID)
	a.audit(r, "mysql_tls", auditServer, srv.ID, map[string]any{"job_id": id}, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("mysql certificate refused", "server", srv.ID, "err", logErr(err))
		a.renderServer(w, r, srv, serverView{Status: http.StatusBadRequest, Flash: a.shownError(err)})
		return
	}
	a.Logger.Info("mysql certificate job started", "server", srv.ID, "job", id, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}

type masterPage struct {
	Page
	Server    store.Server
	Online    bool
	Topology  store.Topology
	Inventory store.Inventory
	Replicas  []replicaRow
	Jobs      []jobRow
	// OwedAccounts and UnknownAccounts are the replica account notes of
	// the master (Orchestrator.MasterAccountNotes).
	OwedAccounts, UnknownAccounts []string
	// The source address form after a refused post.
	SourceHost string
	SourcePort string
	SourceOpen bool
	// SourceSaved: the address for replicas was just changed.
	SourceSaved bool
	// SetSource lists the replicas whose agents must be pointed at the
	// address for replicas (spec 5.5): every replica right after the
	// address was saved, otherwise those whose last report shows another
	// source.
	SetSource []setSourceRow
	// SourceChange says on that banner who set the address and when (T5
	// or T5b); "" when the topology does not record it.
	SourceChange string
	// SourceConfirm is T4, the text of the address form's save button.
	SourceConfirm string
	// Source is the address for replicas as host:port.
	Source string
	// Locked: the monitor reports it read-only (Buka kunci master is
	// offered).
	Locked bool
	// UnlockLockJob: while Locked, the planned promote job whose
	// "Buka kunci promote" the page offers beside "Buka kunci master"
	// (Orchestrator.UnlockLockJob); "" for none, or when that job sent
	// mysql.promote.
	UnlockLockJob string
	// Claimed: while Locked, the old master reports its promote lock
	// claimed (OldMasterClaim): neither unlock button is offered. ClaimedBox
	// is P403 and ClaimedWarn P420 (the "master terkunci" warning) while the
	// job ClaimedJob offers Ulangi, else P485 and P486; both are empty while
	// a promote runs. ClaimedJob is "" when the panel knows no such job.
	Claimed                             bool
	ClaimedBox, ClaimedWarn, ClaimedJob string
	// MarkerLine is the agent's P418a, with its label, while a leftover
	// lock marker makes every opening path refuse: no "Buka kunci master"
	// is offered then.
	MarkerLine string
	// SentLockJob and SentLockText: while Locked, the planned promote job
	// whose lock record stands and whose mysql.promote was sent (spec 5.2
	// row 5): no "Buka kunci promote", but T14 with its tail T14t and a
	// link to the job.
	SentLockJob  string
	SentLockText string
	// OldMasterOpened is P142 while the orchestrator holds the evidence
	// that this old master was opened after its partial promote was sent;
	// "" otherwise.
	OldMasterOpened string
	// RestartReadOnly is T20 while a live report (liveReport) of a master
	// whose status is "Sehat" carries restart_read_only ("Perbaiki
	// pengaturan tersimpan" is offered): every sentence of T20 holds only
	// then. "" otherwise, and from an agent before that field.
	RestartReadOnly string
	Controls        serverControls
	Status          statusView
	Facts           masterFacts
	Timeline        timelineView
	// Local: the master is the panel's own server. The "Ganti master"
	// card names no promote mode: it sits outside the status block that
	// health_update replaces, so a mode worded there would go stale; the
	// promote page names the mode when it is opened.
	Local bool
	// Tree is the topology card: the master and its replicas with their
	// live status, as on the dashboard (design spec 5.6).
	Tree replicationRow
}

// setSourceRow is a replica whose agent's pinned source must be changed
// on that server (dbpanel agent set-source).
type setSourceRow struct {
	ServerID   int64
	ServerName string
	// Following is the source its last report shows; "" when unknown.
	Following string
}

// masterFromPath loads the server of {id} and its topology. A server that
// is not a master (yet) is redirected to its server page.
func (a *app) masterFromPath(w http.ResponseWriter, r *http.Request) (store.Server, store.Topology, bool) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return store.Server{}, store.Topology{}, false
	}
	topo, err := a.Store.GetTopologyByMaster(srv.ID)
	if errors.Is(err, store.ErrNotFound) {
		http.Redirect(w, r, serverURL(srv.ID), http.StatusSeeOther)
		return store.Server{}, store.Topology{}, false
	}
	if err != nil {
		a.internalError(w, "get topology", err)
		return store.Server{}, store.Topology{}, false
	}
	return srv, topo, true
}

func (a *app) masterDetail(w http.ResponseWriter, r *http.Request) {
	srv, topo, ok := a.masterFromPath(w, r)
	if !ok {
		return
	}
	p := masterPage{Page: a.page(r), Server: srv, Online: a.Hub.IsOnline(srv.ID), Topology: topo}
	p.Notice = notices[r.URL.Query().Get("pesan")]
	if r.URL.Query().Get("pesan") == noticeStoredRepaired {
		p.Notice = fmt.Sprintf(msgStoredRepaired, srv.Name)
	}
	p.SourceSaved = r.URL.Query().Get("pesan") == "sumber" || r.URL.Query().Get("pesan") == "sumber-sertifikat"
	a.renderMaster(w, r, http.StatusOK, p)
}

// setMasterSource changes the address replicas reach the master's MySQL
// at (multi-homed hosts, NAT, VPN). It is checked from each replica when
// the next one is created (its preflight's reachability check).
//
// It needs a light confirmation (ActMasterSource, spec 5.1) before any
// other check, so a session without the password learns nothing from the
// validation answers. The audit entry holds the address before and after;
// the topology records who changed it and when.
func (a *app) setMasterSource(w http.ResponseWriter, r *http.Request) {
	srv, topo, ok := a.masterFromPath(w, r)
	if !ok {
		return
	}
	if !a.requireConfirmLight(w, r, ActMasterSource, auditMaster, srv.ID) {
		return
	}
	host := strings.TrimSpace(r.PostFormValue("source_host"))
	portText := strings.TrimSpace(r.PostFormValue("source_port"))
	p := masterPage{Page: a.page(r), Server: srv, Online: a.Hub.IsOnline(srv.ID), Topology: topo,
		SourceHost: host, SourcePort: portText, SourceOpen: true}
	port, err := strconv.Atoi(portText)
	switch {
	case !orchestrator.ValidHost(host):
		p.Flash = msgSourceHostBad
	case err != nil || port < 1 || port > 65535:
		p.Flash = msgSourcePortBad
	}
	detail := map[string]any{"old_source_host": topo.SourceHost, "old_source_port": topo.SourcePort,
		"source_host": host, "source_port": portText}
	if p.Flash != "" {
		a.audit(r, "master_source", auditMaster, srv.ID, detail, p.Flash)
		a.renderMaster(w, r, http.StatusBadRequest, p)
		return
	}
	err = a.Store.SetTopologySource(topo.ID, host, port, auth.UsernameFrom(r.Context()), a.Now())
	a.audit(r, "master_source", auditMaster, srv.ID, detail, a.outcomeOf(err))
	if err != nil {
		a.internalError(w, "set topology source", err)
		return
	}
	a.Logger.Info("master source address changed", "master", srv.ID, "host", host, "port", port, "by", auth.UsernameFrom(r.Context()))
	notice := "sumber"
	// The master's MySQL certificate does not name the new address: the
	// next replica would refuse it (I8).
	if rec, err := a.Store.GetServerTLS(srv.ID); err == nil && rec.Hosts != nil && !orchestrator.CertNamesHost(rec.Hosts, host) {
		notice = "sumber-sertifikat"
	}
	http.Redirect(w, r, "/masters/"+strconv.FormatInt(srv.ID, 10)+"?pesan="+notice, http.StatusSeeOther)
}

// sourceChangeText is T5 (a user set topo's address) or T5b (a promote
// job did, K25) for master; "" when topo does not record who set it
// (topologies from before that record, or an address the panel took
// itself).
func sourceChangeText(topo store.Topology, master string) string {
	if topo.SourceChangedBy == "" || topo.SourceChangedAt == nil {
		return ""
	}
	at := topo.SourceChangedAt.Local().Format("02-01-2006 15:04")
	if job, ok := strings.CutPrefix(topo.SourceChangedBy, "job:"); ok {
		return fmt.Sprintf(msgSourceByJob, job, at)
	}
	return fmt.Sprintf(msgSourceByUser, topo.SourceChangedBy, at, master)
}

// Texts of the master page for a planned promote job whose lock record
// stands and that sent mysql.promote (no "Buka kunci promote" then).
const (
	// msgSentLock is P46: the candidate; the page reads no candidate, its
	// job's Ulangi does.
	msgSentLock = `Promote ke kandidat %s sudah dikirim dan panel belum tahu hasilnya. Buka pekerjaan promote-nya dan ` +
		`tekan "Ulangi dari tahap ini": panel membaca kandidat lebih dulu.`
	// msgSentLockPastPoint is P93: the job passed the point of no return
	// (the candidate took writes) and a later step failed; Ulangi
	// finishes it. No root command: the candidate is a master.
	msgSentLockPastPoint = `Kandidat %s sudah menerima tulisan sebagai master baru, tetapi pekerjaan promote-nya belum ` +
		`selesai. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini" untuk menyelesaikannya.`
	// msgSentLockSuperseded is P116 (not in the spec): P46 for a job that
	// is superseded, whose Ulangi is hidden and refused (final review
	// I3); T14t follows with root's command and its condition.
	msgSentLockSuperseded = `Promote ke kandidat %s sudah dikirim, tetapi pekerjaannya tidak bisa diulangi lagi, jadi panel ` +
		`tidak punya tombol untuk membuka kunci master ini.`
)

// sentLockText is the master page's text for the planned promote job
// jobID of master, whose mysql.promote was sent: P46 with its tail T14t,
// P93 once the job is past the point of no return, or P116 with T14t
// once the job is superseded (no Ulangi then).
func (a *app) sentLockText(jobID, master string) string {
	cand := "?"
	var past bool
	if job, _, err := a.Store.GetJob(jobID); err == nil {
		p := promoteParamsOf(job)
		cand, past = a.serverName(p.CandidateServerID), p.PastPoint
	}
	if past {
		return fmt.Sprintf(msgSentLockPastPoint, cand)
	}
	if a.Orchestrator.Superseded(jobID) != "" {
		return fmt.Sprintf(msgSentLockSuperseded, cand) + " " + orchestrator.PlannedLockTail(master)
	}
	return fmt.Sprintf(msgSentLock, cand) + " " + orchestrator.PlannedLockTail(master)
}

// msgOldMasterOpened is P142 (design D13): the old master read writable
// after the promote was sent, the promote is partial. Master, candidate,
// candidate.
const msgOldMasterOpened = `Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala ` +
	`dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s.`

// oldMasterOpenedText is P142 for the promote job jobID when the
// orchestrator holds the evidence and the job is partial; "" otherwise (an
// evidence that cannot be read shows nothing).
func (a *app) oldMasterOpenedText(jobID string) string {
	opened, err := a.Orchestrator.OldMasterOpened(jobID)
	if err != nil {
		a.Logger.Warn("old master evidence", "job", jobID, "err", logErr(err))
		return ""
	}
	if !opened {
		return ""
	}
	job, _, err := a.Store.GetJob(jobID)
	if err != nil {
		return ""
	}
	p := promoteParamsOf(job)
	master := job.ServerID
	var st struct {
		MasterServerID int64 `json:"master_server_id"`
	}
	if json.Unmarshal([]byte(job.ParamsJSON), &st) == nil && st.MasterServerID != 0 {
		master = st.MasterServerID
	}
	// R170: once the old master's latest live report reads read_only ON it
	// is locked again, and a continued promote loses nothing; the sentence
	// "does not continue without asking" is then not true of every cell.
	// No live report, a stale one, or a MySQL that did not answer keeps it.
	if v, ok := a.Monitor.View(master); ok && v.Snap != nil && v.Snap.MySQLOK && v.Snap.ReadOnly && a.liveReport(master, v) {
		return ""
	}
	cand := a.serverName(p.CandidateServerID)
	return fmt.Sprintf(msgOldMasterOpened, a.serverName(master), cand, cand)
}

// retryableJob reports whether jobID is a failed or partial job: the one
// whose "Ulangi dari tahap ini" P403 and P420 name.
func (a *app) retryableJob(jobID string) bool {
	if jobID == "" {
		return false
	}
	j, _, err := a.Store.GetJob(jobID)
	return err == nil && (j.Status == store.JobFailed || j.Status == store.JobPartial) && a.Orchestrator.Superseded(jobID) == ""
}

// liveReport reports whether v, the monitor's view of serverID, holds a
// live report (monitor.Live: the agent online now, the report neither
// from its backlog nor restored at the panel's start, and no older than
// StaleAfter). Settings that cannot be read make no report live.
func (a *app) liveReport(serverID int64, v monitor.View) bool {
	set, err := monitor.LoadSettings(a.Store)
	if err != nil {
		a.Logger.Warn("monitor settings", "err", logErr(err))
		return false
	}
	return monitor.Live(v, a.Hub.IsOnline(serverID), a.Now(), set.StaleAfter)
}

// renderMaster fills p's inventory, replicas and jobs and renders it.
func (a *app) renderMaster(w http.ResponseWriter, r *http.Request, status int, p masterPage) {
	srv, topo := p.Server, p.Topology
	p.Online = a.Hub.IsOnline(srv.ID)
	p.Controls = a.controls(srv)
	p.OwedAccounts, p.UnknownAccounts = a.Orchestrator.MasterAccountNotes(topo.ID)
	v, monitored := a.Monitor.View(srv.ID)
	p.Locked = monitored && v.Status.Code == monitor.StatusLocked
	if monitored && v.Status.Code == monitor.StatusHealthy && v.Snap != nil && v.Snap.RestartReadOnly && a.liveReport(srv.ID, v) {
		p.RestartReadOnly = msgRestartReadOnly
	}
	if p.Locked {
		// One live read of the master's claim state (spec 6.2): a lock the
		// master reports claimed cannot be lifted by the panel, a leftover
		// marker refuses every opening path. A state that cannot be read
		// changes nothing on the page.
		claim := a.Orchestrator.OldMasterClaim(r.Context(), srv.ID)
		jobID, sent, err := a.Orchestrator.UnlockLockJob(srv.ID)
		switch {
		case err != nil:
			a.Logger.Warn("promote lock job", "master", srv.ID, "err", logErr(err))
		case claim.Known && claim.Claimed:
			// Neither unlock button works; what to do depends on the job.
			p.Claimed, p.ClaimedJob = true, jobID
			switch {
			case a.promoteActive(srv.ID):
				// Its own run decides about the lock (P179).
			case a.retryableJob(jobID):
				p.ClaimedBox = orchestrator.ClaimedBoxMasterText(srv.Name)
				p.ClaimedWarn = orchestrator.LockKeptClaimedText(srv.Name, claim.Why)
			default:
				p.ClaimedBox = orchestrator.ClaimedRootOnlyText(srv.Name)
				p.ClaimedWarn = orchestrator.LockKeptRootOnlyText(srv.Name, claim.Why)
			}
		case !sent:
			p.UnlockLockJob = jobID
		case jobID != "":
			p.SentLockJob, p.SentLockText = jobID, a.sentLockText(jobID, srv.Name)
		}
		if claim.Known && claim.MarkerRefusesOpen {
			p.MarkerLine = agentLine(srv.Name, claim.MarkerLeft)
			p.UnlockLockJob = ""
		}
	}
	if prom, err := a.Store.PromotionByOldMaster(srv.ID); err == nil && prom.JobID != "" {
		p.OldMasterOpened = a.oldMasterOpenedText(prom.JobID)
	}
	p.Status = newStatusView(srv.ID, srv.Role, v, monitored, a.Now())
	p.Local = a.isLocal(srv)
	var err error
	if p.Inventory, err = a.inventory(srv.ID); err != nil {
		a.internalError(w, "get inventory", err)
		return
	}
	servers, err := a.Store.ListServers()
	if err != nil {
		a.internalError(w, "list servers", err)
		return
	}
	byID := make(map[int64]store.Server, len(servers))
	names := make(map[int64]string, len(servers))
	for _, s := range servers {
		byID[s.ID], names[s.ID] = s, s.Name
	}
	reps, err := a.listedReplicas(topo.ID, byID)
	if err != nil {
		a.internalError(w, "list replicas", err)
		return
	}
	p.Source = net.JoinHostPort(topo.SourceHost, strconv.Itoa(topo.SourcePort))
	p.SourceChange = sourceChangeText(topo, srv.Name)
	p.SourceConfirm = msgSourceConfirm
	for _, rep := range reps {
		row := replicaRow{Replica: rep, ServerName: names[rep.ServerID], Status: a.statusOf(rep.ServerID, store.RoleReplica)}
		row.Unverified = orchestrator.ReplicaUnverified(rep)
		p.Replicas = append(p.Replicas, row)
		following := ""
		if rv, ok := a.Monitor.View(rep.ServerID); ok && rv.Snap != nil && rv.Snap.MySQLOK && rv.Snap.Replica != nil &&
			rv.Snap.Replica.SourceHost != "" {
			following = net.JoinHostPort(rv.Snap.Replica.SourceHost, strconv.Itoa(rv.Snap.Replica.SourcePort))
		}
		if p.SourceSaved || (following != "" && !strings.EqualFold(following, p.Source)) {
			p.SetSource = append(p.SetSource, setSourceRow{ServerID: rep.ServerID, ServerName: names[rep.ServerID], Following: following})
		}
	}
	p.Tree = replicationRow{ID: topo.ID, Master: masterCard{Server: srv, Status: p.Status}}
	for _, row := range p.Replicas {
		p.Tree.Replicas = append(p.Tree.Replicas, replicaCard{Server: store.Server{ID: row.ServerID, Name: row.ServerName}, Status: row.Status})
	}
	p.Facts = newMasterFacts(v, monitored, len(reps))
	p.Facts.Snap = shownSnap(srv.Name, p.Facts.Snap)
	if p.Timeline, err = a.timeline(r, srv.ID); err != nil {
		a.internalError(w, "timeline", err)
		return
	}
	// The master's own jobs and those creating its replicas.
	jobs, err := a.Store.ListJobs(jobsListLimit)
	if err != nil {
		a.internalError(w, "list jobs", err)
		return
	}
	for _, j := range jobs {
		if len(p.Jobs) == jobHistoryLimit {
			break
		}
		if j.ServerID == srv.ID || j.TopologyID == topo.ID {
			p.Jobs = append(p.Jobs, jobRow{Job: j, ServerName: names[j.ServerID]})
		}
	}
	a.render.renderStatus(w, status, "master_detail", p)
}

// targetChoice is a server the new replica can be created on.
type targetChoice struct {
	store.Server
	Retry bool // its earlier replica attempt failed; a new one replaces it
	// NotConnected: its MySQL is installed but not connected; it is shown
	// disabled, with a link to its page (Hubungkan MySQL).
	NotConnected bool
	// Gate is the precondition list of Buat replika to this server; nil
	// when it cannot be chosen.
	Gate *gateView
	// Version is the notice of an untested MySQL version there; nil none.
	Version *versionWarning
}

// databaseChoice is one database checkbox of the replica form.
type databaseChoice struct {
	proto.DatabaseInfo
	Checked bool
}

type replicaNewPage struct {
	Page
	Master    store.Server
	Inventory store.Inventory
	Targets   []targetChoice
	Databases []databaseChoice
	Target    int64
	ForceDump bool
	// Rebuild: the form rebuilds the quarantined old master Rebuild.Server
	// as a replica of master ("Bangun ulang sebagai replika", spec 5.4);
	// it is the only target. RebuildBad: the server asked for is not one.
	Rebuild    *rebuildInfo
	RebuildBad bool
	// Gate is the precondition list of the rebuild (nil for Buat replika,
	// whose lists are its targets').
	Gate *gateView
	// Version is the notice of an untested MySQL version on the master.
	Version *versionWarning
}

// TargetGate is the precondition list of the chosen target of Buat
// replika; nil when none is chosen.
func (p replicaNewPage) TargetGate() *gateView {
	for _, c := range p.Targets {
		if c.ID == p.Target {
			return c.Gate
		}
	}
	return nil
}

// RedNote reports whether a target's gate of Buat replika has a red row
// (D2 is drawn, shown while it is the chosen one).
func (p replicaNewPage) RedNote() bool {
	for _, c := range p.Targets {
		if c.Gate != nil && c.Gate.RedNote() {
			return true
		}
	}
	return false
}

// renderReplicaNew renders the replica form with its precondition lists
// (plan 5b-2b): the rebuild's, its approval row judged from the answer
// the "Persetujuan di server" box already read (no further agent call),
// or one per target of Buat replika.
func (a *app) renderReplicaNew(w http.ResponseWriter, status int, p replicaNewPage) {
	var err error
	if p.Version, err = a.versionWarning(p.Master); err != nil {
		a.internalError(w, "get inventory", err)
		return
	}
	for i := range p.Targets {
		if p.Targets[i].Version, err = a.versionWarning(p.Targets[i].Server); err != nil {
			a.internalError(w, "get inventory", err)
			return
		}
	}
	switch {
	case p.RebuildBad:
	case p.Rebuild != nil:
		in := orchestrator.GateInput{Action: orchestrator.GateRebuildOldMaster, MasterID: p.Master.ID,
			TargetID: p.Rebuild.Server.ID}
		if p.Rebuild.Approval != nil {
			approved := p.Rebuild.ApprovalOK
			in.Approval = &approved
		}
		p.Gate = a.gateFor(in, false)
	default:
		for i := range p.Targets {
			c := &p.Targets[i]
			if c.NotConnected {
				continue
			}
			c.Gate = a.gateFor(orchestrator.GateInput{Action: orchestrator.GateCreateReplica, MasterID: p.Master.ID,
				TargetID: c.ID}, false)
		}
	}
	a.render.renderStatus(w, status, "replica_new", p)
}

// replicaForm builds the replica form for master. checked nil means every
// database is selected. rebuild, when not 0, is the quarantined old
// master the form rebuilds: it is then the only target.
func (a *app) replicaForm(r *http.Request, master store.Server, checked map[string]bool, rebuild int64) (replicaNewPage, error) {
	p := replicaNewPage{Page: a.page(r), Master: master}
	var err error
	if p.Inventory, err = a.inventory(master.ID); err != nil {
		return p, err
	}
	for _, d := range p.Inventory.Databases {
		p.Databases = append(p.Databases, databaseChoice{DatabaseInfo: d, Checked: checked == nil || checked[d.Name]})
	}
	if rebuild != 0 {
		// A target with an unfinished job (its rebuild runs or waits for
		// an approval) is refused as the orchestrator refuses it; its box
		// links that job (spec 5.1).
		if _, busy, err := a.Store.ActiveJobForServer(rebuild); err != nil {
			return p, err
		} else if busy {
			p.RebuildBad = true
			p.Flash = "server tujuan " + orchestrator.ErrBusy.Error() // the orchestrator's refusal (refuseBusy)
			return p, nil
		}
		if topo, err := a.Store.GetTopologyByMaster(master.ID); err == nil {
			if _, busy, err := a.Store.ActiveJobForTopology(topo.ID, orchestrator.KindPromotePlanned,
				orchestrator.KindPromoteEmergency); err != nil {
				return p, err
			} else if busy {
				p.RebuildBad = true
				p.Flash = "server tujuan " + orchestrator.ErrBusy.Error() + " (promote sedang berjalan di topologinya)"
				return p, nil
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return p, err
		}
		if p.Rebuild, err = a.rebuildTarget(r.Context(), master, rebuild, askApproval(r)); err != nil {
			return p, err
		}
		if p.Rebuild == nil {
			p.RebuildBad = true
			p.Flash = msgRebuildTarget
			return p, nil
		}
		s := p.Rebuild.Server
		p.Target = s.ID
		if !s.Paired || !a.Hub.IsOnline(s.ID) {
			return p, nil
		}
		inv, err := a.inventory(s.ID)
		if err != nil {
			return p, err
		}
		p.Targets = []targetChoice{{Server: s, NotConnected: !inv.Connected}}
		return p, nil
	}
	servers, err := a.Store.ListServers()
	if err != nil {
		return p, err
	}
	for _, s := range servers {
		if s.ID == master.ID || !s.Paired || !a.Hub.IsOnline(s.ID) {
			continue
		}
		notConnected := false
		if orchestrator.ProbeSaysMySQLInstalled(s) {
			inv, err := a.inventory(s.ID)
			if err != nil {
				return p, err
			}
			notConnected = !inv.Connected
		}
		switch s.Role {
		case store.RoleUnassigned:
			p.Targets = append(p.Targets, targetChoice{Server: s, NotConnected: notConnected})
		case store.RoleReplica:
			rep, err := a.Store.GetReplicaByServer(s.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return p, err
			}
			if err == nil && rep.State == store.ReplicaFailed {
				// An old master left by a failed rebuild takes only a new
				// rebuild (its own form; the orchestrator refuses it here,
				// G-4).
				awaiting, err := a.oldMasterAwaitingRebuild(s)
				if err != nil {
					return p, err
				}
				if !awaiting {
					p.Targets = append(p.Targets, targetChoice{Server: s, Retry: true, NotConnected: notConnected})
				}
			}
		}
	}
	return p, nil
}

func (a *app) newReplicaForm(w http.ResponseWriter, r *http.Request) {
	master, _, ok := a.masterFromPath(w, r)
	if !ok {
		return
	}
	rebuild, _ := strconv.ParseInt(r.URL.Query().Get("bangun-ulang"), 10, 64)
	p, err := a.replicaForm(r, master, nil, max(rebuild, 0))
	if err != nil {
		a.internalError(w, "replica form", err)
		return
	}
	status := http.StatusOK
	if p.RebuildBad {
		status = http.StatusBadRequest
	}
	a.renderReplicaNew(w, status, p)
}

// createReplica starts "Buat replika", behind a confirmation token; with rebuild=1 it rebuilds the
// quarantined old master posted as target, behind a token of its own and
// its typed name, and never while the cutover is pending.
func (a *app) createReplica(w http.ResponseWriter, r *http.Request) {
	master, _, ok := a.masterFromPath(w, r)
	if !ok {
		return
	}
	target, _ := strconv.ParseInt(r.PostFormValue("target"), 10, 64)
	rebuild := r.PostFormValue("rebuild") == "1"
	acceptConnections := rebuild && r.PostFormValue("accept_connections") == "1"
	backupAck := rebuild && r.PostFormValue("backup_ack") == "1"
	selected := r.PostForm["databases"]
	checked := make(map[string]bool, len(selected))
	for _, d := range selected {
		checked[d] = true
	}
	var rebuildID int64
	if rebuild {
		rebuildID = max(target, 1)
	}
	detail := map[string]any{"master_server_id": master.ID, "databases": selected, "force_dump": r.PostFormValue("force_dump") != "",
		"rebuild_old_master": rebuild}
	if backupAck {
		detail["backup_ack"] = true
	}
	// The precondition gate, before the rebuild's token (a target the form
	// does not name is refused below, as before). Root's approval is not
	// read here: its row stays "not checked yet" and the start reads it.
	if target > 0 {
		in := orchestrator.GateInput{Action: orchestrator.GateCreateReplica, MasterID: master.ID, TargetID: target}
		var ack *bool
		if rebuild {
			in.Action, ack = orchestrator.GateRebuildOldMaster, &backupAck
		}
		if g := a.gateCheck(in, ack); g.status != 0 {
			p, err := a.replicaForm(r, master, checked, rebuildID)
			if err != nil {
				a.internalError(w, "replica form", err)
				return
			}
			p.Target = target
			p.ForceDump = r.PostFormValue("force_dump") != ""
			a.audit(r, "create_replica", auditReplica, target, detail, g.outcome)
			p.Flash = g.flash
			a.renderReplicaNew(w, g.status, p)
			return
		}
	}
	if rebuild && !a.requireConfirm(w, r, ActRebuildOldMaster, auditServer, target) {
		return
	}
	if !rebuild && !a.consumeConfirmOr(w, r, r.PostFormValue("confirm_token"), ActCreateReplica, auditMaster, master.ID, false, func() {
		// The form as it was sent, so nothing has to be chosen again.
		p, err := a.replicaForm(r, master, checked, 0)
		if err != nil {
			a.internalError(w, "replica form", err)
			return
		}
		p.Target, p.ForceDump, p.Flash = target, r.PostFormValue("force_dump") != "", msgConfirmInvalid
		a.renderReplicaNew(w, http.StatusForbidden, p)
	}) {
		return
	}
	p, err := a.replicaForm(r, master, checked, rebuildID)
	if err != nil {
		a.internalError(w, "replica form", err)
		return
	}
	p.Target = target
	p.ForceDump = r.PostFormValue("force_dump") != ""
	// What the form showed and the operator ticked (R-125).
	auditApprovedList(detail, shownCount(r.PostFormValue("shown_databases"), maxShownDatabases), selected)
	detail["confirm_wipe"] = r.PostFormValue("confirm_wipe") != ""
	if rebuild {
		detail["accept_connections"] = acceptConnections
	}
	refuse := func(g gateRefusal) {
		a.audit(r, "create_replica", auditReplica, p.Target, detail, g.outcome)
		p.Flash, p.FlashJob = g.flash, g.flashJob
		a.renderReplicaNew(w, g.status, p)
	}
	failStatus := func(status int, msg string) { refuse(gateRefusal{status: status, flash: msg, outcome: msg}) }
	fail := func(msg string) { failStatus(http.StatusBadRequest, msg) }
	if p.Target <= 0 {
		fail(msgReplicaTarget)
		return
	}
	if rebuild {
		switch {
		case p.Rebuild == nil:
			fail(msgRebuildTarget)
			return
		case p.Rebuild.CutoverPending:
			failStatus(http.StatusConflict, msgRebuildCutover)
			return
		case !typedName(r, p.Rebuild.Server):
			fail(msgNameMismatch)
			return
		// After the token and the name: what the rebuild throws away
		// (the form's list was read again just now).
		case p.Rebuild.AcceptLabel != "" && !acceptConnections:
			fail(msgRebuildAccept)
			return
		}
		// Only an acknowledgement the form asked for reaches the
		// orchestrator; otherwise it reads the connections again itself
		// (ruling 14).
		acceptConnections = acceptConnections && p.Rebuild.AcceptLabel != ""
	}
	// Only a server the form offers (a stale form or a crafted post may
	// name another one).
	i := slices.IndexFunc(p.Targets, func(c targetChoice) bool { return c.ID == p.Target })
	if i < 0 {
		fail(msgReplicaTargetBad)
		return
	}
	if p.Targets[i].NotConnected {
		fail(msgTargetUnconnected)
		return
	}
	// Only databases the master has; the orchestrator and the agent check
	// the names again.
	for _, d := range selected {
		if !slices.ContainsFunc(p.Inventory.Databases, func(m proto.DatabaseInfo) bool { return m.Name == d }) {
			fail("Database " + d + " tidak ada di master")
			return
		}
	}
	// Nothing selected would mean "all databases" to the orchestrator.
	if len(selected) == 0 && len(p.Inventory.Databases) > 0 {
		fail(msgReplicaDatabases)
		return
	}
	if r.PostFormValue("confirm_wipe") == "" {
		fail(msgReplicaConfirm)
		return
	}
	var seen *orchestrator.ApprovalSeen
	if rebuild {
		seen = &orchestrator.ApprovalSeen{}
	}
	id, err := a.Orchestrator.StartCreateReplica(r.Context(), orchestrator.CreateReplicaParams{
		MasterServerID: master.ID, TargetServerID: p.Target,
		Databases: selected, ForceDump: p.ForceDump, ConfirmWipe: true, RebuildOldMaster: rebuild,
		AcceptConnections: acceptConnections, BackupAck: backupAck, Approval: seen,
	})
	if rebuild {
		localApprovalDetail(seen, detail)
	}
	if err != nil {
		a.Logger.Warn("create replica refused", "master", master.ID, "target", p.Target, "err", logErr(err))
		// The box on the page with the refusal is read again, so both say
		// the same moment.
		if errors.Is(err, orchestrator.ErrRebuildNeedsApproval) && p.Rebuild != nil {
			a.rebuildApproval(r.Context(), p.Rebuild)
		}
		refuse(a.startRefused(err, http.StatusBadRequest))
		return
	}
	detail["job_id"] = id
	a.audit(r, "create_replica", auditReplica, p.Target, detail, auditOK)
	a.Logger.Info("create replica started", "master", master.ID, "target", p.Target, "job", id, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}

type replicaPage struct {
	Page
	Server    store.Server
	Online    bool
	Replica   store.Replica
	CanChange bool // its databases can be changed now
	Master    store.Server
	Jobs      []jobRow
	// Health is the monitor's view of the replica; nil before its first
	// report.
	Health   *monitor.View
	Controls serverControls
	// Busy: the server has an unfinished job; the controls wait for it.
	Busy bool
	// The controls that make sense now.
	CanStop, CanStart, CanRelock, CanResync, CanDetach bool
	// StopConfirm is T30, the text of Stop replika's light confirmation.
	StopConfirm string
	// DetachWarning is T26, shown in the Lepas replika dialog while the
	// master is "Diduga tumbang"; "" otherwise. It does not block.
	DetachWarning string
	// DetachCandidate is P661, in that dialog in place of its first
	// paragraph for the unproven candidate of a sent promote; "" otherwise.
	DetachCandidate string
	// Quarantined: the server is an old master whose quarantine has not
	// ended (role quarantined, its rebuild running or failed before its
	// settle): neither Resync ulang nor Lepas replika is offered, T23
	// links the server page, where its actions are (spec 5.1).
	Quarantined bool
	// CanRepoint offers "Arahkan sekarang" (needs_repoint, spec 5.6);
	// RepointInfo is why it just did not repoint (the replica must be
	// rebuilt), shown as information.
	CanRepoint  bool
	RepointInfo string
	// CanRepair offers "Perbaiki sambungan replikasi"; RepairText is its
	// banner (P539 or P540), RepairDialog P541.
	CanRepair    bool
	RepairText   string
	RepairDialog string
	// BinlogKeep is how long the master keeps binary logs ("7 hari"); ""
	// when unknown.
	BinlogKeep string
	// MasterBytes is the size of the master's data the replica follows.
	MasterBytes uint64
	// WipeList is the replica's databases (its inventory), which a resync
	// drops; WipeListRead is false while that inventory was never read.
	WipeList     []string
	WipeListRead bool
	// Wipe is WipeList by whether the master's stored inventory has the
	// database (MasterInventoryRead: that inventory was read).
	Wipe                wipeGroups
	MasterInventoryRead bool
	OpenResync          bool // open the resync dialog on load (after prepareResync)
	// HeldOwn is P155: the sentence of the Resync dialog of a server the
	// agent holds, from the two servers' last reports; "" for a server not held.
	HeldOwn  string
	Status   statusView
	Timeline timelineView
	// ResyncGate is the precondition list of Resync ulang (red rows
	// only); nil when it is not offered.
	ResyncGate *gateView
	// Held is the sentence of the agent's hold (P134, or P188 on a
	// quarantined pin); the zero value shows nothing.
	Held heldBanner
}

// ButtonClass is the extra class of the control an explanation's Primary
// names ("resync", "start", "repair", "master"): btn-primary for the advised one and
// btn-outline for the others; "" while no advice is shown.
func (p replicaPage) ButtonClass(name string) string {
	switch e := p.Status.Explain; {
	case e == nil || e.Primary == "":
		return ""
	case e.Primary == name:
		return "btn-primary"
	}
	return "btn-outline"
}

// replicaFromPath loads the server of {id} and its replica row, answering
// 404 (or 500) and returning false when it cannot.
func (a *app) replicaFromPath(w http.ResponseWriter, r *http.Request) (store.Server, store.Replica, bool) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return store.Server{}, store.Replica{}, false
	}
	rep, err := a.Store.GetReplicaByServer(srv.ID)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, msgReplicaNotFound, http.StatusNotFound)
		return store.Server{}, store.Replica{}, false
	}
	if err != nil {
		a.internalError(w, "get replica", err)
		return store.Server{}, store.Replica{}, false
	}
	return srv, rep, true
}

// replicaMaster is the master server of rep.
func (a *app) replicaMaster(rep store.Replica) (store.Server, error) {
	topo, err := a.Store.GetTopology(rep.TopologyID)
	if err != nil {
		return store.Server{}, err
	}
	return a.Store.GetServer(topo.MasterServerID)
}

func (a *app) replicaDetail(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok {
		return
	}
	p := replicaPage{Page: a.page(r), Server: srv, Replica: rep}
	p.Notice = notices[r.URL.Query().Get("pesan")]
	p.NoticeWarn = a.Orchestrator.TakeControlWarning(srv.ID)
	// After Resync ulang read the replica's databases (prepareResync), the
	// page opens its dialog on them. A GET itself changes nothing.
	p.OpenResync = opensDialog(r, "resync")
	a.renderReplica(w, r, http.StatusOK, p)
}

// shownSnap is snap, a report of the server named server, as a page shows
// it: a copy (the monitor's own is not changed) whose MySQL error messages
// are the agent's words (agentLine). The monitor has censored MySQL's row
// data in them already (redact.Quotes, before it keeps the report); the
// bound comes after the censor. nil stays nil.
func shownSnap(server string, snap *proto.HealthSnapshot) *proto.HealthSnapshot {
	if snap == nil {
		return nil
	}
	s := *snap
	if s.MySQLRefused && s.MySQLError != "" {
		// The agent's refusal ends in its reasons: shown whole.
		s.MySQLError = orchestrator.AgentQuoteN(server, s.MySQLError, maxAgentRefusal)
	} else {
		s.MySQLError = agentLine(server, s.MySQLError)
	}
	if s.Replica != nil {
		r := *s.Replica
		r.LastSQLError = agentLine(server, r.LastSQLError)
		r.LastIOError = agentLine(server, r.LastIOError)
		s.Replica = &r
	}
	return &s
}

// agentLine is text an agent's report holds, as a page shows it: labelled
// as the words of its server, one line and cut at maxAgentWords
// (orchestrator.AgentQuoteN); "" stays "".
func agentLine(server, text string) string {
	if text == "" {
		return ""
	}
	return orchestrator.AgentQuoteN(server, text, maxAgentWords)
}

// renderReplica fills p from p.Server and p.Replica and renders it.
func (a *app) renderReplica(w http.ResponseWriter, r *http.Request, status int, p replicaPage) {
	srv, rep := p.Server, p.Replica
	p.Online = a.Hub.IsOnline(srv.ID)
	p.CanChange = canChangeDatabases(rep)
	p.Controls = a.controls(srv)
	var err error
	if p.Master, err = a.replicaMaster(rep); err != nil {
		a.internalError(w, "get master", err)
		return
	}
	jobs, err := a.Store.ListJobsForServer(srv.ID, jobHistoryLimit)
	if err == nil {
		p.Jobs, err = a.jobRows(jobs)
	}
	if err != nil {
		a.internalError(w, "list jobs", err)
		return
	}
	if _, p.Busy, err = a.Store.ActiveJobForServer(srv.ID); err != nil {
		a.internalError(w, "active job", err)
		return
	}
	v, monitored := a.Monitor.View(srv.ID)
	if monitored {
		shown := v
		shown.Snap = shownSnap(srv.Name, v.Snap)
		p.Health = &shown
	}
	p.Status = newStatusView(srv.ID, srv.Role, v, monitored, a.Now())
	hv, herr := a.Orchestrator.HeldView(srv.ID)
	if herr != nil {
		a.Logger.Warn("read the hold of a replica", "server", srv.ID, "err", logErr(herr))
	}
	if p.Timeline, err = a.timeline(r, srv.ID); err != nil {
		a.internalError(w, "timeline", err)
		return
	}
	mv, masterMonitored := a.Monitor.View(p.Master.ID)
	if masterMonitored && mv.Snap != nil {
		p.BinlogKeep = binlogKeep(mv.Snap.BinlogExpireSec)
	}
	masterInv, err := a.inventory(p.Master.ID)
	if err != nil {
		a.internalError(w, "get inventory", err)
		return
	}
	for _, d := range masterInv.Databases {
		if len(rep.Databases) == 0 || slices.Contains(rep.Databases, d.Name) {
			p.MasterBytes += d.Bytes
		}
	}
	inv, err := a.inventory(srv.ID)
	if err != nil {
		a.internalError(w, "get inventory", err)
		return
	}
	p.WipeListRead = inv.Connected
	for _, d := range inv.Databases {
		p.WipeList = append(p.WipeList, d.Name)
	}
	p.MasterInventoryRead = masterInv.Connected
	p.Wipe = groupWipe(inv.Databases, masterInv.Databases, rep.Databases)

	controllable := !p.Busy && canChangeDatabases(rep) // the orchestrator's rule for stop, start, relock
	stopped := p.Health != nil && (p.Health.Status.Code == monitor.StatusStopped ||
		p.Health.Status.Code == monitor.StatusStoppedOutside || p.Health.Status.Code == monitor.StatusHeld)
	p.CanStop = controllable && !rep.Paused && !stopped
	p.StopConfirm = fmt.Sprintf(msgStopReplicaConfirm, srv.Name)
	p.CanStart = controllable && (rep.Paused || stopped)
	p.CanRelock = controllable && p.Health != nil && p.Health.Status.LockLost
	p.CanResync = !p.Busy && (canChangeDatabases(rep) || rep.State == store.ReplicaFailed ||
		rep.State == store.ReplicaNeedsRebuild)
	p.CanRepoint = !p.Busy && rep.State == store.ReplicaNeedsRepoint
	p.CanDetach = !p.Busy
	// A quarantined old master (its rebuild running or failed before its
	// settle; also once its topology promoted again): the orchestrator
	// refuses Resync ulang (no rebuild: no approval check, no connections
	// acknowledgement) and Lepas replika (the panel would treat it as an
	// unassigned server); its actions are on the server page.
	if srv.Role == store.RoleQuarantined {
		p.Quarantined = true
		p.CanResync, p.CanDetach = false, false
	}
	offer, oerr := a.Orchestrator.RepairOffer(rep)
	if oerr != nil {
		a.Logger.Warn("read whether the replica's link can be repaired", "server", srv.ID, "err", logErr(oerr))
	}
	if oerr == nil && offer.State == orchestrator.RepairOffered {
		p.CanRepair, p.RepairText = true, offer.Text
		p.RepairDialog = orchestrator.RepairDialogText(srv.Name, p.Master.Name, offer.OldAccountKnown, offer.UnknownInUse)
	}
	// The advice must not highlight a button that is not there.
	if e := p.Status.Explain; e != nil && e.Primary == "repair" && !p.CanRepair {
		shown := *e
		shown.Primary = "master"
		p.Status.Explain = &shown
	}
	p.Held = heldBannerOf(hv, heldOffers{Start: p.CanStart, Resync: p.CanResync, Repoint: p.CanRepoint, Detach: p.CanDetach,
		PanelQuarantined: p.Quarantined})
	if p.CanDetach && masterMonitored && mv.Status.Code == monitor.StatusDown {
		p.DetachWarning = fmt.Sprintf(msgDetachMasterDown, p.Master.Name)
	}
	if p.CanDetach && a.Orchestrator.PromoteCandidateUnproven(srv.ID) {
		p.DetachCandidate = fmt.Sprintf(textDetachCandidate, srv.Name, p.Master.Name, p.Master.Name)
	}
	if p.CanResync && hv.Held {
		p.HeldOwn = textResyncHeldMaybe
		if v.Snap != nil && mv.Snap != nil {
			if n, ok := orchestrator.GTIDOwnCount(v.Snap.GTIDExecuted, mv.Snap.GTIDExecuted); ok && n > 0 {
				p.HeldOwn = fmt.Sprintf(textResyncHeldOwn, n)
			}
		}
	}
	if p.CanResync {
		p.ResyncGate = a.gateFor(orchestrator.GateInput{Action: orchestrator.GateResync, MasterID: p.Master.ID,
			TargetID: srv.ID}, true)
	}
	a.render.renderStatus(w, status, "replica_detail", p)
}

// canChangeDatabases reports whether the replica's databases can be
// changed now: it is ready, or its last change failed (attention).
func canChangeDatabases(rep store.Replica) bool {
	return rep.State == store.ReplicaReady || rep.State == store.ReplicaAttention
}

// replicaDatabase is one database on the replica's databases page.
type replicaDatabase struct {
	Name     string
	Bytes    uint64
	OnMaster bool // the master's inventory lists it
	Followed bool
}

type replicaDatabasesPage struct {
	Page
	Server      store.Server
	Master      store.Server
	Replica     store.Replica
	CanChange   bool
	NoInventory bool              // the master's inventory was never read
	Databases   []replicaDatabase // the master's, then followed ones it no longer has
	Unfollowed  []replicaDatabase // can be added
	Followed    []replicaDatabase // can be removed
	// AddGate and DropGate are the precondition lists (red rows only) of
	// Tambah database and of Lepas database with its data dropped; nil
	// when the action is not offered.
	AddGate, DropGate *gateView
}

// renderDatabases renders the databases page with its precondition lists
// (plan 5b-2b).
func (a *app) renderDatabases(w http.ResponseWriter, status int, p replicaDatabasesPage) {
	if p.CanChange && len(p.Unfollowed) > 0 {
		p.AddGate = a.gateFor(orchestrator.GateInput{Action: orchestrator.GateAddDatabases, MasterID: p.Master.ID,
			TargetID: p.Server.ID}, true)
	}
	if p.CanChange && len(p.Followed) > 1 {
		p.DropGate = a.gateFor(orchestrator.GateInput{Action: orchestrator.GateRemoveWithDrop, TargetID: p.Server.ID}, true)
	}
	a.render.renderStatus(w, status, "replica_databases", p)
}

// subsetReplicaFromPath is replicaFromPath for a replica that follows a
// subset of the master's databases; one that follows all of them has no
// databases page (404).
func (a *app) subsetReplicaFromPath(w http.ResponseWriter, r *http.Request) (store.Server, store.Replica, bool) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if ok && len(rep.Databases) == 0 {
		http.Error(w, msgReplicaAll, http.StatusNotFound)
		return store.Server{}, store.Replica{}, false
	}
	return srv, rep, ok
}

func (a *app) replicaDatabasesForm(r *http.Request, srv store.Server, rep store.Replica) (replicaDatabasesPage, error) {
	p := replicaDatabasesPage{Page: a.page(r), Server: srv, Replica: rep, CanChange: canChangeDatabases(rep)}
	var err error
	if p.Master, err = a.replicaMaster(rep); err != nil {
		return p, err
	}
	inv, err := a.Store.GetInventory(p.Master.ID)
	if errors.Is(err, store.ErrNotFound) {
		p.NoInventory, err = true, nil
	}
	if err != nil {
		return p, err
	}
	for _, d := range inv.Databases {
		p.Databases = append(p.Databases, replicaDatabase{Name: d.Name, Bytes: d.Bytes, OnMaster: true,
			Followed: slices.Contains(rep.Databases, d.Name)})
	}
	for _, d := range rep.Databases {
		if !slices.ContainsFunc(inv.Databases, func(m proto.DatabaseInfo) bool { return m.Name == d }) {
			p.Databases = append(p.Databases, replicaDatabase{Name: d, Followed: true})
		}
	}
	for _, d := range p.Databases {
		if d.Followed {
			p.Followed = append(p.Followed, d)
		} else {
			p.Unfollowed = append(p.Unfollowed, d)
		}
	}
	return p, nil
}

func (a *app) replicaDatabases(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.subsetReplicaFromPath(w, r)
	if !ok {
		return
	}
	p, err := a.replicaDatabasesForm(r, srv, rep)
	if err != nil {
		a.internalError(w, "replica databases", err)
		return
	}
	a.renderDatabases(w, http.StatusOK, p)
}

func (a *app) addReplicaDatabases(w http.ResponseWriter, r *http.Request) {
	srv, _, ok := a.subsetReplicaFromPath(w, r)
	if !ok || !a.databasesGate(w, r, "add_databases", false) || !a.requireConfirm(w, r, ActAddDatabases, auditReplica, srv.ID) {
		return
	}
	a.changeReplicaDatabases(w, r, "add_databases", nil, func(p replicaDatabasesPage, selected []string) (string, gateRefusal) {
		if p.NoInventory {
			return "", refusalMsg(msgNoMasterInventory)
		}
		for _, d := range selected {
			i := slices.IndexFunc(p.Databases, func(rd replicaDatabase) bool { return rd.Name == d })
			switch {
			case i < 0 || !p.Databases[i].OnMaster:
				return "", refusalMsg("Database " + d + " tidak ada di master")
			case p.Databases[i].Followed:
				return "", refusalMsg("Database " + d + " sudah diikuti replika ini")
			}
		}
		id, err := a.Orchestrator.StartAddDatabases(r.Context(), p.Server.ID, selected)
		if err != nil {
			return "", a.startRefused(err, http.StatusBadRequest)
		}
		return id, gateRefusal{}
	})
}

// databasesGate judges the gate of Tambah database (add) or of Lepas
// database with its data dropped, before the token; false when it refused
// (the databases page with the refusal, audited as action).
func (a *app) databasesGate(w http.ResponseWriter, r *http.Request, action string, drop bool) bool {
	srv, rep, ok := a.subsetReplicaFromPath(w, r)
	if !ok {
		return false
	}
	in := orchestrator.GateInput{Action: orchestrator.GateRemoveWithDrop, TargetID: srv.ID}
	if !drop {
		topo, err := a.Store.GetTopology(rep.TopologyID)
		if err != nil {
			a.internalError(w, "get topology", err)
			return false
		}
		in = orchestrator.GateInput{Action: orchestrator.GateAddDatabases, MasterID: topo.MasterServerID, TargetID: srv.ID}
	}
	g := a.gateCheck(in, nil)
	if g.status == 0 {
		return true
	}
	detail := map[string]any{"databases": r.PostForm["databases"]}
	if action == "remove_databases" {
		detail["drop_data"] = drop
	}
	a.audit(r, action, auditReplica, srv.ID, detail, g.outcome)
	p, err := a.replicaDatabasesForm(r, srv, rep)
	if err != nil {
		a.internalError(w, "replica databases", err)
		return false
	}
	p.Flash = g.flash
	a.renderDatabases(w, g.status, p)
	return false
}

func (a *app) removeReplicaDatabases(w http.ResponseWriter, r *http.Request) {
	srv, _, ok := a.subsetReplicaFromPath(w, r)
	if !ok {
		return
	}
	dropData := r.PostFormValue("drop_data") != ""
	// Only dropping the data is gated.
	if dropData && !a.databasesGate(w, r, "remove_databases", true) {
		return
	}
	if !a.requireConfirm(w, r, ActRemoveDatabases, auditReplica, srv.ID) {
		return
	}
	a.changeReplicaDatabases(w, r, "remove_databases", map[string]any{"drop_data": dropData}, func(p replicaDatabasesPage, selected []string) (string, gateRefusal) {
		// Dropping the data also needs the replica's name typed (spec 5.6).
		if dropData && !typedName(r, p.Server) {
			return "", refusalMsg(msgNameMismatch)
		}
		for _, d := range selected {
			if !slices.Contains(p.Replica.Databases, d) {
				return "", refusalMsg("Database " + d + " tidak diikuti replika ini")
			}
		}
		if !slices.ContainsFunc(p.Replica.Databases, func(d string) bool { return !slices.Contains(selected, d) }) {
			return "", refusalMsg(msgRemoveAll)
		}
		id, err := a.Orchestrator.StartRemoveDatabases(r.Context(), p.Server.ID, selected, dropData)
		if err != nil {
			return "", a.startRefused(err, http.StatusBadRequest)
		}
		return id, gateRefusal{}
	})
}

// changeReplicaDatabases handles the add and remove posts of the databases
// page: start checks the selection like the orchestrator does and starts
// the job, answering its id or its refusal (status 0: 400; the outcome is
// what the audit records). action is the audit action; detail (may be
// nil) goes into its entry.
func (a *app) changeReplicaDatabases(w http.ResponseWriter, r *http.Request, action string, detail map[string]any,
	start func(p replicaDatabasesPage, selected []string) (jobID string, refusal gateRefusal)) {
	srv, rep, ok := a.subsetReplicaFromPath(w, r)
	if !ok {
		return
	}
	p, err := a.replicaDatabasesForm(r, srv, rep)
	if err != nil {
		a.internalError(w, "replica databases", err)
		return
	}
	selected := r.PostForm["databases"]
	var ref gateRefusal
	id := ""
	switch {
	case !p.CanChange:
		ref = refusalMsg(msgReplicaNotReady)
	case len(selected) == 0:
		ref = refusalMsg(msgPickDatabase)
	default:
		id, ref = start(p, selected)
	}
	msg, status := ref.flash, ref.status
	if status == 0 {
		status = http.StatusBadRequest
	}
	verb := strings.TrimSuffix(action, "_databases") // add or remove
	if detail == nil {
		detail = map[string]any{}
	}
	detail["databases"] = selected
	// The add form lists what the replica does not follow, the remove form
	// what it follows; each posts how many it listed.
	auditApprovedList(detail, shownCount(r.PostFormValue("shown_databases"), maxShownDatabases), selected)
	if id != "" {
		detail["job_id"] = id
	}
	a.audit(r, action, auditReplica, srv.ID, detail, outcomeMsg(ref.outcome))
	if msg != "" {
		a.Logger.Warn("replica databases "+verb+" refused", "server", srv.ID, "err", msg)
		p.Flash, p.FlashJob = msg, ref.flashJob
		a.renderDatabases(w, status, p)
		return
	}
	a.Logger.Info("replica databases "+verb+" started", "server", srv.ID, "databases", selected, "job", id,
		"by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}
