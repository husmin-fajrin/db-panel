package web

import (
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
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
const textHeldExitNoChannel = "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: \"Resync ulang\". Bila master " +
	"memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa " +
	"dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini " +
	"dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent " +
	"unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak " +
	"mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah " +
	"jalan itu jangan jalankan \"Promote darurat\" dari halaman master lama: panel tidak tahu server ini " +
	"sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu " +
	"masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga " +
	"selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini " +
	"perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama " +
	"menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master " +
	"lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, " +
	"atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai " +
	"aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri " +
	"mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda " +
	"siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan " +
	"bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, " +
	"hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila " +
	"perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start " +
	"(dalam beberapa detik), MySQL itu baca-saja begitu hidup."

// P188 (not in the design; R117/R2): the agent reports a hold and a
// quarantined pin; the status is the one the report would have without the
// hold, and no P134 sentence is shown.
const textHeldQuarantined = "Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. " +
	"Untuk membuang isinya dan menyalinnya ulang dari master (hanya database yang dipilih untuk replika ini): \"Resync ulang\" di halaman ini, disetujui di server ini " +
	"dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak \"Resync ulang\" karena " +
	"pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: " +
	"sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali \"Ditahan sesudah promote batal\"."

// P234 (not in the design; review I1): the way out on a row that is failed
// or needs_rebuild, where Start replika is not offered.
const textHeldExitResync = "Jalan keluarnya: \"Resync ulang\", selagi master tersambung. Isi server ini disalin ulang dari master " +
	"(hanya database yang dipilih untuk replika ini), " +
	"lalu agent melepas penahanannya. Bila master memang mati: buka Promote darurat dari halaman master; halaman itu " +
	"menunjukkan server mana yang bisa dipromosikan."

// P235 (not in the design; review I1): the way out on a row that needs
// repointing.
const textHeldExitRepoint = "Master topologi ini sudah berganti. Jalan keluarnya: \"Arahkan sekarang\", selagi master baru " +
	"tersambung. Agent membandingkan dulu isi server ini dengan master baru; bila berbeda, baris ini menjadi " +
	"\"perlu dibangun ulang\" atau \"gagal\" dan jalannya \"Resync ulang\"."

// P241 (R146, measured end to end): needs_repoint on a held server without a
// channel. The agent does not move the source pin by itself, so the exit is
// three steps; %s is the new master's host:port as the agent must be given it.
const textHeldExitRepointNoChannel = "Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. " +
	"Jalan keluarnya tiga langkah: (1) \"Lepas replika\" di halaman ini; (2) di server ini jalankan sudo dbpanel agent " +
	"set-source %s; (3) \"Buat replika\" dari halaman master baru dengan server ini sebagai tujuan; isinya disalin " +
	"ulang dari master baru (hanya database yang dipilih untuk replika ini)."

// P242 (Task D6, carried item 1): follows P241 and P243. The panel cannot read
// whether the agent holds a promote record (the report carries HeldSince only),
// and the agent answers step 1 (with the stop option) and step 3 with its own
// refusal when it does (measured end to end); the refusal names the way out.
const textHeldExitPromoteRecord = "Bila agent menolak langkah 1 atau langkah 3 dengan kalimat yang " +
	"menyebut sudo dbpanel agent set-role quarantined, server ini masih menyimpan catatan promote yang belum selesai. " +
	"Ikuti jalan yang disebut agent itu: jalankan di server ini sudo dbpanel agent set-role quarantined; bila langkah 1 " +
	"yang ditolak, tekan \"Lepas replika\" lagi, jalankan di server ini perintah sudo dbpanel agent approve yang disebut " +
	"penolakannya, tekan \"Lepas replika\" sekali lagi, lalu lanjutkan ke langkah 2 (sudo dbpanel agent set-source) dan " +
	"langkah 3. Bila langkah 3 yang ditolak, ulangi \"Buat replika\" dari halaman master baru. Setujui \"Buat replika\" di " +
	"server ini dengan sudo dbpanel agent approve yang ditampilkan panel."

// P243 (Task D6, carried item 2): P241 when the address the topology holds for
// its master does not pass the shape check of a master's replication address;
// no address is printed as a command.
const textHeldExitRepointNoChannelNoAddr = "Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. " +
	"Jalan keluarnya tiga langkah: (1) \"Lepas replika\" di halaman ini; (2) di server ini jalankan sudo dbpanel agent " +
	"set-source dengan alamat master baru (host:port); alamat yang tersimpan di panel tidak berbentuk alamat yang sah, " +
	"jadi panel tidak menuliskannya di sini: baca alamatnya di halaman master baru dan perbaiki di sana bila salah; " +
	"(3) \"Buat replika\" dari halaman master baru dengan server ini sebagai tujuan; isinya disalin ulang dari master baru (hanya database yang dipilih untuk replika ini)."

// P236 (not in the design; review I1): P188 on a row the page offers no
// Resync ulang.
const textHeldQuarantinedNoResync = "Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. " +
	"Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali " +
	"\"Ditahan sesudah promote batal\" dan halaman ini menunjukkan jalan keluarnya."

// P237 (not in the design; review I3): the server page of a server the agent
// holds that has no replica row.
const textHeldNoRow = "Agent di server ini menahan replikasinya sejak promote yang dibatalkan pada %s, dan server ini tidak " +
	"terdaftar sebagai replika di panel. Untuk memakainya lagi sebagai replika: \"Buat replika\" dari " +
	"halaman master, dengan server ini sebagai tujuan; isinya disalin ulang dari master " +
	"(hanya database yang dipilih untuk replika ini). Bila agent " +
	"menolak karena server ini dipin ke master lain, jalankan dulu di server ini perintah set-source yang " +
	"disebut penolakan itu, lalu ulangi. Bila master mati dan server ini harus menggantikannya: Promote " +
	"darurat tidak bisa memilih server yang tidak terdaftar sebagai replika, jadi hubungi administrator " +
	"MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo " +
	"dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan " +
	"tidak mengarantina master lama. Sesudah jalan itu jangan jalankan \"Promote darurat\" dari halaman " +
	"master lama: panel tidak tahu server ini sudah menjadi master, jadi promote itu bisa menghasilkan " +
	"master kedua yang ikut menerima tulisan. Untuk replika lain milik master lama panel tidak punya " +
	"langkah di keadaan ini: hubungi administrator MySQL. Master lama jangan dipakai lagi sebagai master. " +
	"Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master " +
	"lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru " +
	"sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik " +
	"dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis " +
	"sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana " +
	"(jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan " +
	"dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server " +
	"master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai " +
	"aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa " +
	"menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama " +
	"sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. " +
	"Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang " +
	"kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."

// P238 (not in the design; review I4): the notice of Lepas replika on a
// server the agent holds; its key is ?pesan=dilepas-ditahan.
const (
	noticeDetachedHeld = "dilepas-ditahan"
	msgDetachedHeld    = "Replika dilepas. Agent di server ini masih menahan replikasinya sesudah promote yang dibatalkan; " +
		"melepas replika tidak mengakhiri penahanan itu. Jalan keluarnya ada di halaman server ini."
)

// P244 (Task D6, carried item 3): the notice of Lepas replika on a server whose
// report carries a hold while its pin reads quarantined (the agent does not
// enforce the hold there, so P238 would be false); its key is
// ?pesan=dilepas-karantina. The server page offers nothing for such a server
// (P237 excludes the pin), so the notice names what the page cannot.
const (
	noticeDetachedHeldQuarantined = "dilepas-karantina"
	msgDetachedHeldQuarantined    = "Replika dilepas. Di servernya, server ini masih dipin karantina dan memuat catatan penahanan dari promote " +
		"yang dibatalkan. Untuk memakainya lagi sebagai replika: \"Buat replika\" dari halaman master, dengan server ini " +
		"sebagai tujuan; isinya dibuang lalu disalin ulang dari master " +
		"(hanya database yang dipilih untuk replika ini), dan disetujui di server ini dengan perintah sudo " +
		"dbpanel agent approve yang ditampilkan panel. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica " +
		"di server ini; sesudahnya server ini kembali ditahan dan halaman server ini menunjukkan jalan keluarnya."
)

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

// heldOffers is what the replica page offers on the request that shows the
// banner: a sentence that names a button is shown only when it is offered.
type heldOffers struct {
	Start, Resync, Repoint, Detach bool
	// PanelQuarantined: the panel quarantined the server (an old master);
	// its actions are on the server page and the page says nothing of the
	// pin's hold.
	PanelQuarantined bool
}

// heldSentence is the sentence of the way out for the row state and exit of
// hv (the table of review I1) and the buttons it relies on; "" none. The
// promote job's sentence is not here (it carries a link).
func heldSentence(hv orchestrator.HeldView, since string) (sentence string, needs []string) {
	start, down := hv.Exit == orchestrator.HeldExitStart, hv.Exit == orchestrator.HeldExitMasterDown
	switch hv.RowState {
	case store.ReplicaReady, store.ReplicaAttention, "":
		switch {
		case start:
			return textHeldExitStart, []string{"start"}
		case down:
			return fmt.Sprintf(textHeldExitMasterDown, since), []string{"start"}
		case hv.Exit == orchestrator.HeldExitNoChannel:
			return textHeldExitNoChannel, []string{"resync"}
		}
	case store.ReplicaFailed, store.ReplicaNeedsRebuild:
		switch {
		case start || down:
			return textHeldExitResync, []string{"resync"}
		case hv.Exit == orchestrator.HeldExitNoChannel:
			return textHeldExitNoChannel, []string{"resync"}
		}
	case store.ReplicaNeedsRepoint:
		// A repoint of a server without a channel is refused by the agent
		// (measured); its way out is P241, or P243 when the address is not fit to
		// print, each followed by P242, and nothing when the topology has none.
		if start || down {
			return textHeldExitRepoint, []string{"repoint"}
		}
		if hv.Exit == orchestrator.HeldExitNoChannel {
			switch {
			case hv.MasterAddr != "":
				return fmt.Sprintf(textHeldExitRepointNoChannel, hv.MasterAddr) + " " + textHeldExitPromoteRecord, []string{"detach"}
			case hv.MasterAddrBad:
				return textHeldExitRepointNoChannelNoAddr + " " + textHeldExitPromoteRecord, []string{"detach"}
			}
		}
	}
	return "", nil
}

// heldBannerOf words hv for the page, by the row's state and the buttons the
// page offers.
func heldBannerOf(hv orchestrator.HeldView, o heldOffers) heldBanner {
	since := fmtDateTime(hv.Since)
	switch {
	case hv.Quarantined:
		if o.PanelQuarantined {
			return heldBanner{}
		}
		if o.Resync {
			return heldBanner{Lead: fmt.Sprintf(textHeldQuarantined, since), Quarantined: true}
		}
		return heldBanner{Lead: fmt.Sprintf(textHeldQuarantinedNoResync, since), Quarantined: true}
	case !hv.Held:
		return heldBanner{}
	}
	b := heldBanner{Lead: strings.TrimSpace(fmt.Sprintf(textHeld, since, ""))}
	if hv.Exit == orchestrator.HeldExitPromoteJob {
		b.ExitBefore, b.ExitAfter, _ = strings.Cut(textHeldExitPromoteJob, "%s")
		b.Job = hv.JobID
		return b
	}
	sentence, needs := heldSentence(hv, since)
	for _, n := range needs {
		if (n == "start" && !o.Start) || (n == "resync" && !o.Resync) || (n == "repoint" && !o.Repoint) || (n == "detach" && !o.Detach) {
			return b
		}
	}
	b.Exit = sentence
	return b
}

// P155 (design D34): the line of the Resync dialog of a server the agent holds. The
// number is from the last reports of the server and its master; with the sets
// unread, or none counted, the second form.
const (
	textResyncHeldOwn   = "Server ini memuat %d transaksi yang tidak ada di master; Resync menghapusnya."
	textResyncHeldMaybe = "Server ini mungkin memuat transaksi yang tidak ada di master; Resync menghapusnya."
)
