package web_test

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of design item 2, verbatim (P134, P134a, b, c, k, P188, P140).
// They are written out here, not taken from the code, so that a changed
// word fails a test.
const (
	wantP134 = "Promote ke server ini dibatalkan pada %s. Sejak itu server ini tidak menerima data dari master. " +
		"Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri."
	wantP134a = `Jalan keluarnya: "Start replika". Agent membandingkan dulu isi server ini dengan master; ` +
		`bila berbeda ia menolak, dan jalannya "Resync ulang".`
	wantP134bBefore = "Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote "
	wantP134c       = `Master tidak tersambung. Bila master hidup lagi: "Start replika". Bila master memang mati: ` +
		`buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. ` +
		`Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak %s tidak ikut.`
	wantP134k = "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: \"Resync ulang\". Bila master " +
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
	wantP188 = `Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. ` +
		`Untuk membuang isinya dan menyalinnya ulang dari master (hanya database yang dipilih untuk replika ini): "Resync ulang" di halaman ini, disetujui di server ini ` +
		`dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak "Resync ulang" karena ` +
		`pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: ` +
		`sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal".`
	wantP140 = "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi."
)

var heldAt = time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

// heldTime is heldAt as the page shows a time (dd-mm-yyyy HH:MM, local).
func heldTime() string { return heldAt.Local().Format("02-01-2006 15:04") }

// heldReplicaView is the monitor's view of replica 2 the way a held replica
// reads: Ditahan sesudah promote batal.
func heldReplicaView() monitor.View {
	return monitor.View{ServerID: 2, Role: store.RoleReplica,
		Status: monitor.Status{Code: monitor.StatusHeld, Severity: monitor.SevCrit, Detail: "ditahan", HeldSince: heldAt},
		Snap:   &proto.HealthSnapshot{MySQLOK: true, RolePin: "replica", HeldSince: heldAt.Unix(), ReadOnly: true, SuperReadOnly: true}}
}

// TestHeldSentences: P134 with each sentence of its way out, word for word,
// the time in the page's time format; the job's sentence links the job.
func TestHeldSentences(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(heldReplicaView())
	lead := fmt.Sprintf(wantP134, heldTime())
	cases := []struct {
		name string
		view orchestrator.HeldView
		want []string
	}{
		{"start", orchestrator.HeldView{Held: true, Since: heldAt, Exit: orchestrator.HeldExitStart},
			[]string{template.HTMLEscapeString(lead + " " + wantP134a)}},
		{"promote job", orchestrator.HeldView{Held: true, Since: heldAt, Exit: orchestrator.HeldExitPromoteJob, JobID: "job-promote-7"},
			[]string{template.HTMLEscapeString(lead + " " + wantP134bBefore),
				`<a class="link" href="/jobs/job-promote-7">job-promote-7</a>.`}},
		{"master down", orchestrator.HeldView{Held: true, Since: heldAt, Exit: orchestrator.HeldExitMasterDown},
			[]string{template.HTMLEscapeString(lead + " " + fmt.Sprintf(wantP134c, heldTime()))}},
		{"no channel", orchestrator.HeldView{Held: true, Since: heldAt, Exit: orchestrator.HeldExitNoChannel},
			[]string{template.HTMLEscapeString(lead + " " + wantP134k)}},
		{"running job: no sentence of a way out", orchestrator.HeldView{Held: true, Since: heldAt, Exit: orchestrator.HeldExitNone},
			[]string{template.HTMLEscapeString(lead) + "</span>"}},
	}
	for _, c2 := range cases {
		t.Run(c2.name, func(t *testing.T) {
			f.held = map[int64]orchestrator.HeldView{2: c2.view}
			rec := e.do("GET", "/replicas/2", nil, c)
			wantCode(t, rec, http.StatusOK)
			wantBody(t, rec, append(c2.want, "data-held")...)
			wantNoBody(t, rec, "data-held-quarantined")
			if c2.view.Exit == orchestrator.HeldExitNone {
				wantNoBody(t, rec, template.HTMLEscapeString(wantP134a), "Jalan keluarnya:")
			}
		})
	}

	// P188 is not P134 and does not name Start replika as a way out.
	if strings.Contains(wantP188, `"Start replika"`) {
		t.Error("P188 names Start replika")
	}
	f.held = map[int64]orchestrator.HeldView{2: {Quarantined: true, Since: heldAt}}
	rec := e.do("GET", "/replicas/2", nil, c)
	wantBody(t, rec, template.HTMLEscapeString(fmt.Sprintf(wantP188, heldTime())), "data-held-quarantined")
}

// TestQuarantinedHeldRowShowsP188NotP134 (R117/R2): the replica row of a
// server whose report carries HeldSince and a quarantined pin shows P188,
// reads as it would without the hold, and carries no P134 sentence.
func TestQuarantinedHeldRowShowsP188NotP134(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica,
		Status: monitor.Status{Code: monitor.StatusStoppedOutside, Severity: monitor.SevCrit, Detail: "Replikasi berhenti tanpa lewat panel"},
		Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined", HeldSince: heldAt.Unix(),
			ReadOnly: true, SuperReadOnly: true}})
	f.held = map[int64]orchestrator.HeldView{2: {Quarantined: true, Since: heldAt}}
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(fmt.Sprintf(wantP188, heldTime())), "Berhenti (di luar panel)")
	wantNoBody(t, rec, "Ditahan sesudah promote batal</", template.HTMLEscapeString("Agent menahan replikasinya"),
		template.HTMLEscapeString(wantP134a), "data-held>")
	// Resync ulang is offered there: it is the way out P188 names.
	wantBody(t, rec, `action="/replicas/2/resync/prepare"`)
}

// TestStartButtonShownOnHeld: a held replica (status Ditahan, not paused)
// offers Start replika, not Stop replika.
func TestStartButtonShownOnHeld(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(heldReplicaView())
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitStart}}
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `action="/replicas/2/start"`, "Start replika", monitor.StatusHeld)
	wantNoBody(t, rec, `action="/replicas/2/stop"`)
}

// TestStartReplicaReleasedFlashP140: the agent's release of the hold is
// the flash P140, any other success the flash it has today.
func TestStartReplicaReleasedFlashP140(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.released = true
	rec := e.do("POST", "/replicas/2/start", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/replicas/2?pesan=tahan-dilepas")
	wantBody(t, e.do("GET", "/replicas/2?pesan=tahan-dilepas", nil, c), wantP140)

	f.released = false
	rec = e.do("POST", "/replicas/2/start", noForm, c)
	wantLocation(t, rec, "/replicas/2?pesan=dijalankan")
	wantBody(t, e.do("GET", "/replicas/2?pesan=dijalankan", nil, c), "Replikasi dijalankan lagi.")
}

// p136Longest is P136 (the agent's answer of the proof) as long as the agent
// builds it: an IPv6 master with a port and the set cut at 200 bytes.
func p136Longest() string {
	master := "[2001:0db8:85a3:08d3:1319:8a2e:0370:7344]:3306"
	set := strings.Repeat("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-120,", 5)[:200]
	return fmt.Sprintf("server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server "+
		"ini tetap ditahan. Isinya harus disalin ulang dari master: \"Resync ulang\" di halaman replika ini. Bila \"Resync "+
		"ulang\" ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu", master, set)
}

// TestStartReplicaRefusalShownWhole: the agent's refusal of Start replika
// (P136 as long as it gets) is shown whole, labelled as the agent's, down to
// the sentence that names the button after it.
func TestStartReplicaRefusalShownWhole(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	text := p136Longest()
	if len(text) > 1024 {
		t.Fatalf("test P136 is %d bytes, longer than the flash's cut", len(text))
	}
	f.err = &hub.AgentError{Server: 2, Err: &proto.Error{Code: proto.CodeBadParams, Message: text}}
	rec := e.do("POST", "/replicas/2/start", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, template.HTMLEscapeString("Pesan dari agent db-replika (bukan dari panel): "+text))
	wantNoBody(t, rec, "(dipotong)")
}

// TestDetachRefusedByAgentOnHeldShownWhole (R117/R1): Lepas replika with
// the stop option on a promote record holder: the agent refuses
// mysql.resetReplica with P183, which the flash shows whole, labelled; the
// replica row stays. Locks today's behaviour; the task does not change
// DetachReplica.
func TestDetachRefusedByAgentOnHeldShownWhole(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(heldReplicaView())
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitStart}}
	const p183 = `server ini menyimpan catatan promote yang belum selesai (master lama 10.0.0.1:3306, sejak 2026-12-03T09:30:00Z) ` +
		`dan penahanan replikasinya: perintah mysql.resetReplica ditolak. Untuk menyelesaikan promote itu, ikuti petunjuk pada ` +
		`pekerjaan promote tersebut di halaman Pekerjaan ("Ulangi dari tahap ini"). Bila tulisan di server ini memang hendak dibuang ` +
		`dan server ini dimuat ulang dari sumbernya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi ` +
		`pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel`
	f.err = fmt.Errorf("hapus pengaturan replikasi: %w", &hub.AgentError{Server: 2, Err: &proto.Error{Code: proto.CodeBadParams, Message: p183}})
	form := withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActDetach, "replica", 2)
	rec := e.do("POST", "/replicas/2/detach", form, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "hapus pengaturan replikasi: ", template.HTMLEscapeString("Pesan dari agent db-replika (bukan dari panel): "+p183))
	if _, err := e.st.GetReplicaByServer(2); err != nil {
		t.Errorf("the replica row is gone after a refused detach: %v", err)
	}
}
