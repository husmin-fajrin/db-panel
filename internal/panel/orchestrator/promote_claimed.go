package orchestrator

import (
	"context"
	"fmt"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The promote lock a candidate claimed (spec 6.2 "Panel di atas kunci yang
// diklaim", 8): the old master's agent reports PromoteLockClaimed in its
// mysql.status once the lock file under the claim rule says the master no
// longer holds its lease (a candidate claimed it, the lease session was
// lost, or the agent restarted). Such a lock cannot be lifted from the
// panel, and the panel never locks over it: Ulangi finishes the promote
// without a relock, a catch-up or a lock deadline. An agent that does not
// report the field (an older one, or one without the claim rule) reads as
// "not claimed", exactly as before.

// claimReadBound bounds the fresh mysql.status read of a server's claim
// state made for a page.
const claimReadBound = 5 * time.Second

// maxClaimWhy bounds the agent's PromoteLockClaimedWhy as P420 shows it.
const maxClaimWhy = 200

// ClaimState is what a fresh mysql.status of a server says about its
// promote lock.
type ClaimState struct {
	// Known is false when the status could not be read: an unreadable state
	// is never "not claimed".
	Known bool
	// Claimed is PromoteLockClaimed true; nil (not reported) is false.
	Claimed bool
	// Why is PromoteLockClaimedWhy, the second %s of P400, bounded to one line.
	Why string
	// MarkerLeft is the agent's PromoteMarkerLeft (P418 or P418a), as it
	// sent it; "" when none.
	MarkerLeft string
	// MarkerRefusesOpen: a marker stands while the server reads read-only,
	// the state the agent words as P418a: every path that opens it refuses.
	// Decided from the flags of the same status, never from the words.
	MarkerRefusesOpen bool
}

// claimOf reads the claim fields of a status.
func claimOf(ms proto.MySQLStatus) ClaimState {
	cs := ClaimState{Known: true, MarkerLeft: ms.PromoteMarkerLeft,
		MarkerRefusesOpen: ms.PromoteMarkerLeft != "" && (ms.ReadOnly || ms.SuperReadOnly)}
	if ms.PromoteLockClaimed != nil && *ms.PromoteLockClaimed {
		cs.Claimed = true
		cs.Why = agentPart(ms.PromoteLockClaimedWhy, maxClaimWhy)
	}
	return cs
}

// claimRead is one page read of a server's claim state in flight; state is
// set before done is closed.
type claimRead struct {
	done  chan struct{}
	state ClaimState
}

// OldMasterClaim is readClaim for a page. Pages need no password, so one
// server gets one such read at a time (S2-3): a call that meets one in flight
// waits for its answer instead of making another. The read does not end with
// the request that started it, so a page that is closed neither ends the
// others' read nor lets a new one start beside the agent's handler; each
// caller waits only as long as its own context lasts.
func (r *Runner) OldMasterClaim(ctx context.Context, serverID int64) ClaimState {
	r.flightMu.Lock()
	cr := r.claimReads[serverID]
	if cr == nil {
		cr = &claimRead{done: make(chan struct{})}
		if r.claimReads == nil {
			r.claimReads = map[int64]*claimRead{}
		}
		r.claimReads[serverID] = cr
		go func() {
			state := r.readClaim(context.WithoutCancel(ctx), serverID)
			r.flightMu.Lock()
			cr.state = state
			delete(r.claimReads, serverID)
			r.flightMu.Unlock()
			close(cr.done)
		}()
	}
	r.flightMu.Unlock()
	select {
	case <-cr.done:
		return cr.state
	case <-ctx.Done():
		return ClaimState{}
	}
}

// readClaim reads serverID's claim state live (mysql.status, bounded);
// Known is false when it cannot be read. It writes nothing. A decision about
// the lock uses it, never a page's shared answer.
func (r *Runner) readClaim(ctx context.Context, serverID int64) ClaimState {
	cctx, cancel := context.WithTimeout(ctx, claimReadBound)
	defer cancel()
	var ms proto.MySQLStatus
	if err := r.d.Hub.Call(cctx, serverID, "mysql.status", nil, &ms); err != nil {
		return ClaimState{}
	}
	return claimOf(ms)
}

// oldMasterClaimed reads the old master's claim state afresh: claimed is
// PromoteLockClaimed true; a field that is not there reads (false, true);
// a read that failed reads (false, false), with the failure in
// jr.claimErr, which the caller returns as its step's error.
func (jr *jobRun) oldMasterClaimed(ctx context.Context) (claimed, known bool) {
	var ms proto.MySQLStatus
	if err := jr.call(ctx, jr.master(), "mysql.status", nil, &ms); err != nil {
		jr.claimErr = err
		return false, false
	}
	jr.claimErr = nil
	return ms.PromoteLockClaimed != nil && *ms.PromoteLockClaimed, true
}

// What the job log says for the two steps that send nothing over a claimed
// lock, which the page shows only as "dilewati".
const (
	textSkipLockClaimed = "Langkah Kunci master dilewati: kunci sewa promote di master sudah dilepas, jadi panel tidak mengunci " +
		"master lagi dan master tetap terkunci."
	textSkipCatchUpClaimed = "Langkah Replika mengejar dilewati: kunci sewa promote di master sudah dilepas, jadi kandidat sendiri " +
		"yang memeriksa isi master sebelum membuka tulis."
)

// lockMayBeClaimed reports whether the promote lock of masterID may be
// claimed, from the Monitor's view only (no agent call): its live report says
// so, or there is no live report with MySQL up that says otherwise. A text may
// name "Buka kunci promote" only while this is false.
func (r *Runner) lockMayBeClaimed(masterID int64) bool {
	v, live := r.liveView(masterID)
	return !live || v.Snap == nil || !v.Snap.MySQLOK || v.Snap.PromoteLockClaimed
}

// textClaimedBox is P403, the box on the promote job page and the master
// page while the old master reports its lock claimed and the job offers
// Ulangi. On the job's own page it names the button; elsewhere it names the
// job, whose page may offer "Teruskan promote" instead.
func textClaimedBox(master string, onJob bool) string {
	finish := `buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana`
	if onJob {
		finish = `tekan "Ulangi dari tahap ini" di halaman pekerjaan ini`
	}
	return fmt.Sprintf(`Master lama %s tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas `+
		`(diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka `+
		`kunci itu lagi. Untuk menuntaskan promote: %s; bila kandidat `+
		`menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent unlock-master; `+
		`perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel `+
		`untuk pemeriksaan itu.`, master, finish)
}

// textClaimedRootOnly is P485, P403 where no "Ulangi dari tahap ini" is
// offered: the job was canceled or superseded, there is no job, or the
// candidate's own transactions make the panel refuse Ulangi.
const textClaimedRootOnly = `Master %s tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas ` +
	`(diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka ` +
	`kunci itu lagi. Untuk membuka master ini: di server master itu jalankan sudo dbpanel agent unlock-master; ` +
	`perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel ` +
	`untuk pemeriksaan itu.`

// The decision box while the lock is claimed: "Buka master" would be refused,
// so only "Teruskan promote" is offered. P485 follows each of them.
const (
	// textBoxClaimedContinue is P487: the candidate, the count of its own
	// transactions.
	textBoxClaimedContinue = `Kandidat %s memuat %d transaksi yang tidak ada di master dan sudah memuat semua isi master: ` +
		`"Teruskan promote" menuntaskan promote ini tanpa meninggalkan data.`
	// textBoxClaimedBehind is P488: the candidate, the count.
	textBoxClaimedBehind = `Kandidat %s memuat %d transaksi yang tidak ada di master, dan master memuat transaksi yang belum ` +
		`ada di kandidat, jadi panel tidak bisa menuntaskan promote ini. Membuka master meninggalkan transaksi kandidat itu: ` +
		`hubungi administrator MySQL sebelum memilih.`
	// textBoxClaimedOldAgent is P489: the candidate, the count, the server
	// whose agent is too old.
	textBoxClaimedOldAgent = `Kandidat %s memuat %d transaksi yang tidak ada di master, dan agent %s terlalu lama untuk ` +
		`"Teruskan promote". Perbarui agent itu lalu buka pekerjaan ini lagi.`
)

// ClaimedText is the box's sentence while the lock is claimed (P487 to P489).
func (b UnsentBox) ClaimedText() string {
	switch {
	case !b.CandidateHasAll:
		return fmt.Sprintf(textBoxClaimedBehind, b.Candidate, b.OwnCount)
	case b.OldAgent != "":
		return fmt.Sprintf(textBoxClaimedOldAgent, b.Candidate, b.OwnCount, b.OldAgent)
	}
	return fmt.Sprintf(textBoxClaimedContinue, b.Candidate, b.OwnCount)
}

// textLockKeptClaimed is P420 (monitor.TextLockKeptClaimed), the "master
// terkunci" warning on the old master's page while its lock is claimed.
func textLockKeptClaimed(master, why string) string { return monitor.TextLockKeptClaimed(master, why) }

// ClaimedBoxText is P403 for the promote job's page.
func ClaimedBoxText(master string) string { return textClaimedBox(master, true) }

// ClaimedBoxMasterText is P403 for the master page.
func ClaimedBoxMasterText(master string) string { return textClaimedBox(master, false) }

// ClaimedRootOnlyText is P485 for the pages.
func ClaimedRootOnlyText(master string) string { return fmt.Sprintf(textClaimedRootOnly, master) }

// LockKeptRootOnlyText is P486 for the pages.
func LockKeptRootOnlyText(master, why string) string {
	return monitor.TextLockKeptRootOnly(master, why)
}

// LockKeptClaimedText is P420 for the pages.
func LockKeptClaimedText(master, why string) string { return textLockKeptClaimed(master, why) }

// lockClaimed reports whether j is a planned promote job not sent whose lock
// record stands and whose old master reads the lock claimed (a live read, so
// call it outside startMu). Anything else, a state that cannot be read
// included, is false: the lock record then refuses Ulangi as before (T12b).
func (r *Runner) lockClaimed(ctx context.Context, j store.Job, records func(int64) ([]LockRecord, error)) bool {
	master, stands, err := r.plannedLockStands(j, records)
	if err != nil || !stands {
		return false
	}
	cs := r.readClaim(ctx, master)
	return cs.Known && cs.Claimed
}
