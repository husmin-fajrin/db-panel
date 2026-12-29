package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	msgNameMismatch = "Nama server tidak cocok"
	// msgDetachOldPage is P569: a detach form of an older panel, whose
	// operator may have chosen to leave replication running.
	msgDetachOldPage = "Halaman ini masih dari versi panel yang lama. Belum ada yang diubah. Muat ulang halaman, lalu tekan Lepas replika lagi."
	msgSnoozeHours   = "Pilih lama Jangan ganggu: 1, 2, 8, atau 24 jam."
	msgWipeList      = "Daftar database tidak sesuai dengan inventaris; segarkan daftar lalu coba lagi"
	msgWipeRefresh   = "Daftar database replika tidak bisa disegarkan, jadi dialog Resync ulang tidak dibuka: "
)

// snoozeHours are the Jangan ganggu choices; 0 cancels one.
var snoozeHours = []int{0, 1, 2, 8, 24}

// serverControls is the Periksa sekarang and Jangan ganggu block of the
// server, master and replica pages.
type serverControls struct {
	ServerID    int64
	ServerName  string
	SnoozeUntil *time.Time // nil when no snooze is active
}

func (a *app) controls(srv store.Server) serverControls {
	c := serverControls{ServerID: srv.ID, ServerName: srv.Name}
	if srv.SnoozeUntil != nil && srv.SnoozeUntil.After(a.Now()) {
		c.SnoozeUntil = srv.SnoozeUntil
	}
	return c
}

// typedName reports whether the confirm_name field is exactly the server's
// name: the dangerous controls run only then.
func typedName(r *http.Request, srv store.Server) bool {
	return r.PostFormValue("confirm_name") == srv.Name
}

// homeURL is the page of srv for its role, where the controls return to.
func homeURL(srv store.Server) string {
	id := strconv.FormatInt(srv.ID, 10)
	switch srv.Role {
	case store.RoleMaster:
		return "/masters/" + id
	case store.RoleReplica:
		return "/replicas/" + id
	}
	return serverURL(srv.ID)
}

func replicaURL(id int64) string { return "/replicas/" + strconv.FormatInt(id, 10) }

// binlogKeep says how long a master keeps its binary logs ("7 hari"), or
// "" when that is unknown.
func binlogKeep(sec int64) string {
	switch {
	case sec <= 0:
		return ""
	case sec < 24*3600:
		return fmt.Sprintf("%d jam", max(1, (sec+1800)/3600))
	}
	return fmt.Sprintf("%d hari", (sec+12*3600)/(24*3600))
}

// msgStopReplicaConfirm is T30 (spec 5.11), the dialog of Stop replika.
const msgStopReplicaConfirm = "Hentikan replikasi di %s? Lag membesar sampai replikasi dijalankan lagi; data yang masuk ke master sesudah ini tidak ada di replika ini."

// stopReplica is Stop replika: a light confirmation (ActStopReplica, spec
// 5.1). A replica stopped unnoticed loses data at the next emergency
// promote. Start replika and Kunci kembali ask for nothing: they are on
// the way out of an outage.
func (a *app) stopReplica(w http.ResponseWriter, r *http.Request) {
	a.replicaControl(w, r, "replica_stop", "dihentikan", ActStopReplica, a.Orchestrator.StopReplica)
}

// startReplica is Start replika. It sends the master's account with the
// command, so that the agent can release a hold it keeps after an unfinished
// promote; when it did, the flash is P140.
func (a *app) startReplica(w http.ResponseWriter, r *http.Request) {
	a.replicaControlNotice(w, r, "replica_start", "", func(ctx context.Context, id int64) (string, error) {
		released, err := a.Orchestrator.StartReplica(ctx, id)
		if released {
			return noticeHoldReleased, err
		}
		return "dijalankan", err
	})
}

func (a *app) relockReplica(w http.ResponseWriter, r *http.Request) {
	a.replicaControl(w, r, "replica_relock", "dikunci", "", a.Orchestrator.Relock)
}

// replicaControl runs do on the replica of {id} and returns to its page
// with notice; a refusal is shown there with 400. A non-empty confirm is
// the light action whose token the post needs, checked first.
func (a *app) replicaControl(w http.ResponseWriter, r *http.Request, action, notice, confirm string,
	do func(ctx context.Context, serverID int64) error) {
	a.replicaControlNotice(w, r, action, confirm, func(ctx context.Context, id int64) (string, error) {
		return notice, do(ctx, id)
	})
}

// replicaControlNotice is replicaControl for a control whose notice depends
// on what the agent answered.
func (a *app) replicaControlNotice(w http.ResponseWriter, r *http.Request, action, confirm string,
	do func(ctx context.Context, serverID int64) (notice string, err error)) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok {
		return
	}
	if confirm != "" && !a.requireConfirmLight(w, r, confirm, auditReplica, srv.ID) {
		return
	}
	notice, err := do(r.Context(), srv.ID)
	a.audit(r, action, auditReplica, srv.ID, nil, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("replica control refused", "action", action, "server", srv.ID, "err", logErr(err))
		a.replicaError(w, r, srv, rep, a.shownError(err))
		return
	}
	a.Logger.Info("replica control", "action", action, "server", srv.ID, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, replicaURL(srv.ID)+"?pesan="+notice, http.StatusSeeOther)
}

// repairReplicaLink starts "Perbaiki sambungan replikasi". It asks for no
// confirmation token: it removes no data, and the dialog is its
// confirmation.
func (a *app) repairReplicaLink(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok {
		return
	}
	id, err := a.Orchestrator.StartRepairLink(r.Context(), srv.ID, auth.UsernameFrom(r.Context()))
	var detail map[string]any
	if err == nil {
		detail = map[string]any{"job_id": id}
	}
	a.audit(r, "repair_link_start", auditReplica, srv.ID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("repair link refused", "server", srv.ID, "err", logErr(err))
		a.replicaError(w, r, srv, rep, a.shownError(err))
		return
	}
	a.Logger.Info("repair link started", "server", srv.ID, "job", id, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}

// prepareResync reads the databases of the replica and of its master again
// (Resync ulang opens its dialog on the fresh lists, spec 5.4 and 5.6) and
// returns to the replica page with the dialog open. A failed read of either
// is shown there and opens nothing.
func (a *app) prepareResync(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok {
		return
	}
	master, err := a.replicaMaster(rep)
	if err != nil {
		a.internalError(w, "get master", err)
		return
	}
	// One action, one audit entry: the replica is read first and the master
	// only when that worked.
	_, err = a.Orchestrator.RefreshInventory(r.Context(), srv.ID)
	if err == nil {
		_, err = a.Orchestrator.RefreshInventory(r.Context(), master.ID)
	}
	a.audit(r, "mysql_refresh", auditReplica, srv.ID, map[string]any{"reason": "resync"}, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("refresh inventories for resync", "server", srv.ID, "master", master.ID, "err", logErr(err))
		a.replicaError(w, r, srv, rep, msgWipeRefresh+a.shownError(err))
		return
	}
	http.Redirect(w, r, replicaURL(srv.ID)+"?buka=resync", http.StatusSeeOther)
}

// wipeGroups splits the replica's databases the way the Resync dialog shows
// them: OnMaster are copied again from the master, NotCopied are on the
// master but not selected, so the job drops them and does not copy them, and
// ReplicaOnly exist only on the replica and are lost for good.
type wipeGroups struct {
	OnMaster    []string
	NotCopied   []string
	ReplicaOnly []string
	// CopyDone: see retryView.CopyDone; the groups then name no copy to come.
	CopyDone bool
}

// groupWipe groups the replica's databases by whether the master has one of
// the same name and, for those, whether the job copies it (selected, empty
// for all). Names are compared exactly (case-sensitive), as everywhere a
// wipe list is checked.
func groupWipe(replica, master []proto.DatabaseInfo, selected []string) wipeGroups {
	onMaster := make(map[string]bool, len(master))
	for _, d := range master {
		onMaster[d.Name] = true
	}
	var g wipeGroups
	for _, d := range replica {
		if onMaster[d.Name] {
			if len(orchestrator.NotCopied([]string{d.Name}, selected)) > 0 {
				g.NotCopied = append(g.NotCopied, d.Name)
			} else {
				g.OnMaster = append(g.OnMaster, d.Name)
			}
		} else {
			g.ReplicaOnly = append(g.ReplicaOnly, d.Name)
		}
	}
	return g
}

// validWipeList reports whether the resync's wipe list and acknowledgements
// fit the stored inventories (the lists its dialog showed, which prepareResync
// had just refreshed): every name of list is a database of the replica, each
// at most once; every name of only is in list; and every name of list that
// the master's inventory lacks (it exists only on the replica) is in only.
// The orchestrator checks the same against a fresh read of the master when
// the job runs.
func (a *app) validWipeList(rep store.Replica, serverID int64, list, only []string) (bool, error) {
	inv, err := a.inventory(serverID)
	if err != nil {
		return false, err
	}
	master, err := a.replicaMaster(rep)
	if err != nil {
		return false, err
	}
	masterInv, err := a.inventory(master.ID)
	if err != nil {
		return false, err
	}
	seen := make(map[string]bool, len(list))
	for _, name := range list {
		known := slices.ContainsFunc(inv.Databases, func(d proto.DatabaseInfo) bool { return d.Name == name })
		if !known || seen[name] {
			return false, nil
		}
		seen[name] = true
	}
	for _, name := range only {
		if !seen[name] {
			return false, nil
		}
	}
	replicaOnly := groupWipe(inv.Databases, masterInv.Databases, nil).ReplicaOnly
	for _, name := range list {
		if slices.Contains(replicaOnly, name) && !slices.Contains(only, name) {
			return false, nil
		}
	}
	return true, nil
}

func (a *app) resyncReplica(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok {
		return
	}
	p := orchestrator.ResyncParams{ServerID: srv.ID, ForceDump: r.PostFormValue("force_dump") != "",
		WipeList: r.PostForm["wipe_list[]"], WipeOnly: r.PostForm["wipe_only[]"]}
	detail := map[string]any{"force_dump": p.ForceDump, "wipe_list": p.WipeList, "wipe_only": p.WipeOnly}
	// The dialog posts one wipe_list[] per database it lists (R-125).
	auditApprovedList(detail, len(p.WipeList), p.WipeList)
	// The precondition gate, before the token.
	topo, err := a.Store.GetTopology(rep.TopologyID)
	if err != nil {
		a.internalError(w, "get topology", err)
		return
	}
	in := orchestrator.GateInput{Action: orchestrator.GateResync, MasterID: topo.MasterServerID, TargetID: srv.ID}
	if g := a.gateCheck(in, nil); g.status != 0 {
		a.audit(r, "replica_resync", auditReplica, srv.ID, detail, g.outcome)
		a.resyncRefused(w, r, srv, rep, g.status, g.flash)
		return
	}
	if !a.requireConfirm(w, r, ActResync, auditReplica, srv.ID) {
		return
	}
	refused := ""
	if !typedName(r, srv) {
		refused = msgNameMismatch
	} else if ok, err := a.validWipeList(rep, srv.ID, p.WipeList, p.WipeOnly); err != nil {
		a.internalError(w, "get inventory", err)
		return
	} else if !ok {
		refused = msgWipeList
	}
	if refused != "" {
		a.audit(r, "replica_resync", auditReplica, srv.ID, detail, refused)
		a.replicaError(w, r, srv, rep, refused)
		return
	}
	id, err := a.Orchestrator.StartResync(r.Context(), p)
	if err == nil {
		detail["job_id"] = id
	}
	a.audit(r, "replica_resync", auditReplica, srv.ID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("resync refused", "server", srv.ID, "err", logErr(err))
		status, flash := a.startRefusal(err, http.StatusBadRequest)
		if _, gate := errors.AsType[*orchestrator.GateError](err); gate {
			a.resyncRefused(w, r, srv, rep, status, flash)
			return
		}
		p := replicaPage{Page: a.page(r), Server: srv, Replica: rep}
		p.Flash, p.FlashJob = flash, refusalJob(err)
		a.renderReplica(w, r, status, p)
		return
	}
	a.Logger.Info("resync started", "server", srv.ID, "job", id, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, jobURL(id), http.StatusSeeOther)
}

// textDetachCandidate is P661: the server's name and the old master's,
// twice.
const textDetachCandidate = "Promote ke %s mungkin sudah terkirim dan belum terbukti selesai, jadi server ini mungkin " +
	"sudah menjadi master yang bisa ditulisi. Lepas replika tidak membuatnya baca-saja, dan bila MySQL-nya tidak " +
	"terjangkau panel tidak bisa memeriksanya. Periksa di server ini sebagai root MySQL: SHOW GLOBAL VARIABLES LIKE " +
	"'%%read_only'; Siapa pun baru boleh membuka kunci master lama %s sesudah Anda memastikan kandidat promote itu " +
	orchestrator.CandidateNotMaster + " Akun replikasinya di master %s dihapus."

func (a *app) detachReplica(w http.ResponseWriter, r *http.Request) {
	srv, rep, ok := a.replicaFromPath(w, r)
	if !ok || !a.requireConfirm(w, r, ActDetach, auditReplica, srv.ID) {
		return
	}
	refused := ""
	switch {
	case !typedName(r, srv):
		refused = msgNameMismatch
	case r.PostForm.Has("mode"):
		refused = msgDetachOldPage
	}
	if refused != "" {
		a.audit(r, "replica_detach", auditReplica, srv.ID, nil, refused)
		a.replicaError(w, r, srv, rep, refused)
		return
	}
	// Read before the detach: a server the agent holds keeps its hold when
	// the row is gone, which the notice says (P238; P244 when its pin reads
	// quarantined).
	hv, _ := a.Orchestrator.HeldView(srv.ID)
	res, err := a.Orchestrator.DetachReplica(r.Context(), srv.ID)
	a.audit(r, "replica_detach", auditReplica, srv.ID, nil, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("detach refused", "server", srv.ID, "err", logErr(err))
		p := replicaPage{Page: a.page(r), Server: srv, Replica: rep}
		p.Flash, p.FlashJob = a.shownError(err), refusalJob(err)
		a.renderReplica(w, r, http.StatusBadRequest, p)
		return
	}
	a.Logger.Info("replica detached", "server", srv.ID, "by", auth.UsernameFrom(r.Context()))
	// The notice says the replication was removed: not of a replica that was
	// sent nothing, whose page shows the orchestrator's words.
	notice := "dilepas-henti"
	if res.Unreachable {
		notice = ""
	}
	switch {
	case hv.Held:
		notice = noticeDetachedHeld
	case hv.Quarantined:
		notice = noticeDetachedHeldQuarantined
	}
	to := serverURL(srv.ID)
	if notice != "" {
		to += "?pesan=" + notice
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// unlockMaster is "Buka kunci master", and with repair=1 "Perbaiki
// pengaturan tersimpan" (K30): the same action, token and typed name; the
// repair only changes the audit detail and the notice (T20b).
func (a *app) unlockMaster(w http.ResponseWriter, r *http.Request) {
	srv, topo, ok := a.masterFromPath(w, r)
	if !ok || !a.requireConfirm(w, r, ActUnlockMaster, auditMaster, srv.ID) {
		return
	}
	repair := r.PostFormValue("repair") == "1"
	var detail map[string]any
	if repair {
		detail = map[string]any{"repair": true}
	}
	var err error
	if !typedName(r, srv) {
		err = errors.New(msgNameMismatch)
	} else {
		err = a.Orchestrator.UnlockMaster(r.Context(), srv.ID)
	}
	a.audit(r, "master_unlock", auditMaster, srv.ID, detail, a.outcomeOf(err))
	if err != nil {
		a.Logger.Warn("master unlock refused", "server", srv.ID, "err", logErr(err))
		p := masterPage{Page: a.page(r), Server: srv, Topology: topo}
		p.Flash = a.shownError(err)
		a.renderMaster(w, r, http.StatusBadRequest, p)
		return
	}
	a.Logger.Info("master unlocked", "server", srv.ID, "repair", repair, "by", auth.UsernameFrom(r.Context()))
	notice := "kunci-dibuka"
	if repair {
		notice = noticeStoredRepaired
	}
	http.Redirect(w, r, "/masters/"+strconv.FormatInt(srv.ID, 10)+"?pesan="+notice, http.StatusSeeOther)
}

// checkServer asks the server's agent for a fresh health report now.
func (a *app) checkServer(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	err := a.Monitor.CheckNow(r.Context(), srv.ID)
	a.audit(r, "server_check", auditServer, srv.ID, nil, a.outcomeOf(err))
	if err != nil {
		a.Logger.Info("check now refused", "server", srv.ID, "err", logErr(err))
		a.controlError(w, r, srv, a.shownError(err))
		return
	}
	http.Redirect(w, r, homeURL(srv)+"?pesan=diperiksa", http.StatusSeeOther)
}

// snoozeServer mutes the server's notifications for the chosen hours; 0
// unmutes them.
func (a *app) snoozeServer(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	hours, err := strconv.Atoi(r.PostFormValue("hours"))
	if err != nil || !slices.Contains(snoozeHours, hours) {
		a.audit(r, "server_snooze", auditServer, srv.ID, nil, msgSnoozeHours)
		a.controlError(w, r, srv, msgSnoozeHours)
		return
	}
	var until *time.Time
	if hours > 0 {
		t := a.Now().Add(time.Duration(hours) * time.Hour)
		until = &t
	}
	err = a.Monitor.Snooze(srv.ID, until)
	a.audit(r, "server_snooze", auditServer, srv.ID, map[string]any{"hours": hours, "until": until}, a.outcomeOf(err))
	if err != nil {
		a.internalError(w, "snooze", err)
		return
	}
	a.Logger.Info("snooze", "server", srv.ID, "hours", hours, "by", auth.UsernameFrom(r.Context()))
	notice := "senyap"
	if until == nil {
		notice = "senyap-batal"
	}
	http.Redirect(w, r, homeURL(srv)+"?pesan="+notice, http.StatusSeeOther)
}

// controlError shows msg with 400 on srv's page for its role (master,
// replica or plain server page).
func (a *app) controlError(w http.ResponseWriter, r *http.Request, srv store.Server, msg string) {
	a.showError(w, r, srv, http.StatusBadRequest, msg)
}

// showError shows msg with status on srv's page for its role.
func (a *app) showError(w http.ResponseWriter, r *http.Request, srv store.Server, status int, msg string) {
	switch srv.Role {
	case store.RoleMaster:
		if topo, err := a.Store.GetTopologyByMaster(srv.ID); err == nil {
			p := masterPage{Page: a.page(r), Server: srv, Topology: topo}
			p.Flash = msg
			a.renderMaster(w, r, status, p)
			return
		}
	case store.RoleReplica:
		if rep, err := a.Store.GetReplicaByServer(srv.ID); err == nil {
			p := replicaPage{Page: a.page(r), Server: srv, Replica: rep}
			p.Flash = msg
			a.renderReplica(w, r, status, p)
			return
		}
	}
	a.renderServer(w, r, srv, serverView{Status: status, Flash: msg})
}

// replicaError shows msg with 400 on the replica's page.
func (a *app) replicaError(w http.ResponseWriter, r *http.Request, srv store.Server, rep store.Replica, msg string) {
	a.replicaErrorStatus(w, r, srv, rep, http.StatusBadRequest, msg)
}

// resyncRefused renders the replica page of a resync the gate refused,
// with the resync dialog open: the precondition list G14 points at is in
// that dialog.
func (a *app) resyncRefused(w http.ResponseWriter, r *http.Request, srv store.Server, rep store.Replica, status int, msg string) {
	p := replicaPage{Page: a.page(r), Server: srv, Replica: rep, OpenResync: true}
	p.Flash = msg
	a.renderReplica(w, r, status, p)
}

// replicaErrorStatus shows msg with status on the replica's page.
func (a *app) replicaErrorStatus(w http.ResponseWriter, r *http.Request, srv store.Server, rep store.Replica, status int, msg string) {
	p := replicaPage{Page: a.page(r), Server: srv, Replica: rep}
	p.Flash = msg
	a.renderReplica(w, r, status, p)
}
