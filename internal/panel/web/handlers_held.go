package web

import (
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
)

// The replica page of a server the agent holds after a promote that did not
// finish (design item 2): the sentence P134 with the one way out that stands
// now (P134a, b, c, k), or P188 when the agent's pin reads quarantined. The
// agent decides when a hold is over; the page only says what its report
// says and where the way out is.

// P134 (design D5): the hold. The time is the report's HeldSince in the
// page's own time format; the second %s is the sentence of the way out
// (below), empty while the server has a running job.
const textHeld = "Promote ke server ini dibatalkan pada %s. Sejak itu server ini tidak menerima data dari master. " +
	"Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri. %s"

// P134a (design D5a): the master is read and is not locked for this server.
const textHeldExitStart = "Jalan keluarnya: \"Start replika\". Agent membandingkan dulu isi server ini dengan master; " +
	"bila berbeda ia menolak, dan jalannya \"Resync ulang\"."

// P134b (design D5b): a standing lock record of a planned promote to this
// server; the %s is that promote job's id, shown as a link to its page.
const textHeldExitPromoteJob = "Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote %s."

// P134c (design D5c): the master is down, not connected or not fresh; the
// %s is the time the hold began.
const textHeldExitMasterDown = "Master tidak tersambung. Bila master hidup lagi: \"Start replika\". Bila master memang mati: " +
	"buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. " +
	"Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak %s tidak ikut."

// P134k (design D5k): the replication channel is gone.
const textHeldExitNoChannel = "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: \"Resync ulang\". " +
	"Bila master mati, hubungi administrator MySQL: server ini dijadikan master di servernya dengan " +
	"sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master."

// P188 (not in the design; R117/R2): the agent reports a hold and a
// quarantined pin; the status is the one the report would have without the
// hold, and no P134 sentence is shown.
const textHeldQuarantined = "Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. " +
	"Untuk membuang isinya dan menyalinnya ulang dari master: \"Resync ulang\" di halaman ini, disetujui di server ini " +
	"dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak \"Resync ulang\" karena " +
	"pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: " +
	"sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali \"Ditahan sesudah promote batal\"."

// P140 (design D11): the flash when mysql.startReplica answered that the
// agent released the hold; the notice key is ?pesan=tahan-dilepas.
const (
	noticeHoldReleased = "tahan-dilepas"
	msgHoldReleased    = "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi."
)

// heldBanner is what the replica page shows of the hold; the zero value
// shows nothing. Lead is P134 up to its way out (or all of P188), Exit the
// sentence of the way out; for the promote job's sentence the job's id is
// Job, shown as a link, between ExitBefore and ExitAfter.
type heldBanner struct {
	Lead                  string
	Exit                  string
	ExitBefore, ExitAfter string
	Job                   string
	Quarantined           bool
}

// Show reports whether the page shows the banner.
func (b heldBanner) Show() bool { return b.Lead != "" }

// Sentence is the banner's text as plain words (the way out's job id in
// place).
func (b heldBanner) Sentence() string {
	if b.Job != "" {
		return strings.TrimSpace(b.Lead + " " + b.ExitBefore + b.Job + b.ExitAfter)
	}
	return strings.TrimSpace(b.Lead + " " + b.Exit)
}

// heldBannerOf words hv for the page.
func heldBannerOf(hv orchestrator.HeldView) heldBanner {
	since := fmtDateTime(hv.Since)
	switch {
	case hv.Quarantined:
		return heldBanner{Lead: fmt.Sprintf(textHeldQuarantined, since), Quarantined: true}
	case !hv.Held:
		return heldBanner{}
	}
	b := heldBanner{}
	var exit string
	switch hv.Exit {
	case orchestrator.HeldExitStart:
		exit = textHeldExitStart
	case orchestrator.HeldExitMasterDown:
		exit = fmt.Sprintf(textHeldExitMasterDown, since)
	case orchestrator.HeldExitNoChannel:
		exit = textHeldExitNoChannel
	case orchestrator.HeldExitPromoteJob:
		b.ExitBefore, b.ExitAfter, _ = strings.Cut(textHeldExitPromoteJob, "%s")
		b.Job = hv.JobID
	}
	b.Lead = strings.TrimSpace(fmt.Sprintf(textHeld, since, ""))
	b.Exit = exit
	return b
}
