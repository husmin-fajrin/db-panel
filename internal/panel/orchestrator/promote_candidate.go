package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// A load (Resync ulang, Tambah database, Lepas database with its data,
// Buat replika, and their Ulangi) drops, reloads or overwrites data on its
// target server; Lepas database without its data stops replication and
// rewrites the filter there, and is held alike (D0b). On the candidate of a promote whose mysql.promote was
// sent and that is not finished, the candidate may already have opened
// writes and taken writes of its own as the new master; a load from the
// old master would destroy them (T1 of the fix wave, ruling R111). The
// candidate's agent refuses those commands itself while it holds its
// promoting marker; the panel refuses the start first, under startMu, so
// that a promote sent in another tab cannot slip between the check and the
// start.

// ErrCandidateLoad is wrapped by every *CandidateLoadError.
var ErrCandidateLoad = errors.New("load on the candidate of an unfinished promote")

// Texts of *CandidateLoadError (not in the spec). The first %s is the
// promote job's id, the second the load ("Resync ulang", ...).
const (
	// msgCandidateLoad is P173 (it replaced P110): the promote's Ulangi is
	// offered (the job is sent or past the point, failed or partial, not
	// superseded), and its page may show a choice.
	msgCandidateLoad = `Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %s ditolak agar tulisan itu tidak hilang. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan; bila halaman itu menampilkan pilihan, pilih di sana.`
	// msgCandidateLoadSuperseded is P185 (it replaced P111): the promote is
	// superseded, so its Ulangi is hidden and refused. The exits that work
	// there are "Kunci kembali" (a writable candidate) and root's:
	// set-role quarantined, the load again with the approval, and set-source
	// when the candidate still follows the old master.
	msgCandidateLoadSuperseded = `Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan tidak pernah tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %[2]s ditolak agar tulisan itu tidak hilang. Promote itu tidak bisa diulangi lagi. Bila tulisan di server itu memang hendak dibuang: bila ia masih bisa ditulis, tekan "Kunci kembali" di halaman replikanya; lalu jalankan di server itu sudo dbpanel agent set-role quarantined, ulangi %[2]s dari panel, dan setujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu masih dipin mengikuti master lama, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, lalu ulangi.`
)

// CandidateLoadError refuses a load on the candidate of an unfinished,
// sent promote: P110, or P111 when that promote is superseded.
type CandidateLoadError struct {
	JobID      string // the promote job
	What       string // the load
	Superseded bool
}

func (e *CandidateLoadError) Error() string {
	if e.Superseded {
		return fmt.Sprintf(msgCandidateLoadSuperseded, e.JobID, e.What)
	}
	return fmt.Sprintf(msgCandidateLoad, e.JobID, e.What)
}

// Is makes every *CandidateLoadError ErrCandidateLoad.
func (*CandidateLoadError) Is(target error) bool { return target == ErrCandidateLoad }

// refuseCandidateLoad refuses what (a load) on serverID while serverID is
// the candidate of the newest promotion naming it as the new master, and
// that promotion's job was sent (or is past the point of no return) and is
// not finished: not succeeded and not canceled (a promote proven over
// clears its sent mark, so it no longer holds). The promotion is read
// wherever the server is registered now: a candidate detached after the
// send is held as well (P111, its promote superseded). A promote job still
// queued, running or waiting refuses as a busy topology does. Nothing is
// held when there is no such promotion, its job is gone or its params
// cannot be read. Callers hold startMu.
func (r *Runner) refuseCandidateLoad(serverID int64, what string) error {
	prom, err := r.d.Store.PromotionByNewMaster(serverID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && prom.JobID == "") {
		return nil
	}
	if err != nil {
		return err
	}
	j, _, err := r.d.Store.GetJob(prom.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !isPromote(j.Kind) {
		return nil
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil || st.CandidateServerID != serverID ||
		!(st.PromoteSent || st.PastPoint) {
		return nil
	}
	switch j.Status {
	case store.JobSucceeded, store.JobCanceled:
		return nil
	case store.JobQueued, store.JobRunning, store.JobWaiting:
		return fmt.Errorf("server ini %w (promote sedang berjalan di topologinya)", ErrBusy)
	}
	reason, err := r.supersededBy(j)
	if err != nil {
		return err
	}
	// A superseded promote whose candidate the live report reads pinned
	// quarantined (root ran set-role quarantined there) is let through: the
	// agent then asks root's approval for every load, and refuses a source
	// that is not the pinned one with the set-source sentence (D17). The
	// live report only: no agent is asked while startMu is held. No such
	// exception for a promote that is not superseded: its way is "Ulangi".
	if reason != "" && r.candidatePinQuarantined(serverID) {
		return nil
	}
	return &CandidateLoadError{JobID: j.ID, What: what, Superseded: reason != ""}
}

// candidatePinQuarantined reports whether the live report of serverID reads
// its role pin as quarantined (a pin it could read).
func (r *Runner) candidatePinQuarantined(serverID int64) bool {
	v, live := r.liveView(serverID)
	return live && v.Snap != nil && v.Snap.PinError == "" && v.Snap.RolePin == store.RoleQuarantined
}
