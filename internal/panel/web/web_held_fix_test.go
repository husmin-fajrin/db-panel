package web_test

import (
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

// Task D5, fix round 1: the held sentences follow the row's state and the
// buttons the page offers (I1), a held server with no row is shown on its
// server page (I3), Lepas replika on a held server has its own notice (I4),
// and a Start replika the panel cannot give an account for is refused by the
// panel (I2). The texts are written out here, word for word.
const (
	wantP234 = `Jalan keluarnya: "Resync ulang", selagi master tersambung. Isi server ini disalin ulang dari master (hanya database yang dipilih untuk replika ini), ` +
		`lalu agent melepas penahanannya. Bila master memang mati: buka Promote darurat dari halaman master; halaman ` +
		`itu menunjukkan server mana yang bisa dipromosikan.`
	wantP235 = `Master topologi ini sudah berganti. Jalan keluarnya: "Arahkan sekarang", selagi master baru tersambung. ` +
		`Agent membandingkan dulu isi server ini dengan master baru; bila berbeda, baris ini menjadi "perlu dibangun ulang" ` +
		`atau "gagal" dan jalannya "Resync ulang".`
	wantP241 = `Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. Jalan keluarnya tiga langkah: ` +
		`(1) "Lepas replika" di halaman ini; (2) di server ini jalankan sudo dbpanel agent set-source %s; (3) "Buat replika" ` +
		`dari halaman master baru dengan server ini sebagai tujuan; isinya disalin ulang dari master baru (hanya database yang dipilih untuk replika ini).`
	// P242 (Task D6, carried item 1): follows P241 and P243 where the server
	// may hold a promote record, which the panel cannot read.
	wantP242 = `Bila agent menolak langkah 1 atau langkah 3 dengan kalimat yang ` +
		`menyebut sudo dbpanel agent set-role quarantined, server ini masih menyimpan catatan promote yang belum selesai. ` +
		`Ikuti jalan yang disebut agent itu: jalankan di server ini sudo dbpanel agent set-role quarantined; bila langkah 1 ` +
		`yang ditolak, tekan "Lepas replika" lagi, jalankan di server ini perintah sudo dbpanel agent approve yang disebut ` +
		`penolakannya, tekan "Lepas replika" sekali lagi, lalu lanjutkan ke langkah 2 (sudo dbpanel agent set-source) dan ` +
		`langkah 3. Bila langkah 3 yang ditolak, ulangi "Buat replika" dari halaman master baru. Setujui "Buat replika" di ` +
		`server ini dengan sudo dbpanel agent approve yang ditampilkan panel.`
	// P243 (Task D6, carried item 2): P241 when the topology's address does
	// not pass the shape check, so no address is printed as a command.
	wantP243 = `Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. Jalan keluarnya tiga langkah: ` +
		`(1) "Lepas replika" di halaman ini; (2) di server ini jalankan sudo dbpanel agent set-source dengan alamat master ` +
		`baru (host:port); alamat yang tersimpan di panel tidak berbentuk alamat yang sah, jadi panel tidak menuliskannya di ` +
		`sini: baca alamatnya di halaman master baru dan perbaiki di sana bila salah; (3) "Buat replika" dari halaman master ` +
		`baru dengan server ini sebagai tujuan; isinya disalin ulang dari master baru (hanya database yang dipilih untuk replika ini).`
	wantP236 = `Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk ` +
		`membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali ` +
		`"Ditahan sesudah promote batal" dan halaman ini menunjukkan jalan keluarnya.`
	wantP237 = `Agent di server ini menahan replikasinya sejak promote yang dibatalkan pada %s, dan server ini tidak ` +
		`terdaftar sebagai replika di panel. Untuk memakainya lagi sebagai replika: "Buat replika" dari ` +
		`halaman master, dengan server ini sebagai tujuan; isinya disalin ulang dari master (hanya database yang dipilih untuk replika ini). Bila agent ` +
		`menolak karena server ini dipin ke master lain, jalankan dulu di server ini perintah set-source yang ` +
		`disebut penolakan itu, lalu ulangi. Bila master mati dan server ini harus menggantikannya: Promote ` +
		`darurat tidak bisa memilih server yang tidak terdaftar sebagai replika, jadi hubungi administrator ` +
		`MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo ` +
		`dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan ` +
		`tidak mengarantina master lama. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman ` +
		`master lama: panel tidak tahu server ini sudah menjadi master, jadi promote itu bisa menghasilkan ` +
		`master kedua yang ikut menerima tulisan. Untuk replika lain milik master lama panel tidak punya ` +
		`langkah di keadaan ini: hubungi administrator MySQL. Master lama jangan dipakai lagi sebagai master. ` +
		`Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master ` +
		`lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru ` +
		`sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik ` +
		`dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis ` +
		`sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana ` +
		`(jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan ` +
		`dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server ` +
		`master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai ` +
		`aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa ` +
		`menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama ` +
		`sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. ` +
		`Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang ` +
		`kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup.`
	wantP238 = `Replika dilepas. Agent di server ini masih menahan replikasinya sesudah promote yang dibatalkan; melepas ` +
		`replika tidak mengakhiri penahanan itu. Jalan keluarnya ada di halaman server ini.`
	wantP239 = `Panel tidak bisa menyiapkan akun master yang dipakai agent untuk membandingkan server ini dengan master, ` +
		`jadi "Start replika" tidak dikirim dan server ini tetap ditahan. Pastikan agent master dan agent server ini ` +
		`tersambung, lalu tekan lagi. Bila server master belum punya sertifikat MySQL dari panel, jalankan dulu Pasang ` +
		`sertifikat MySQL di halaman server master. Bila tetap ditolak, "Resync ulang" juga tidak akan berjalan; penyebabnya tercatat ` +
		`di log layanan panel dan perlu ditangani administrator panel.`
)

// heldMasterAddr is the topology's master address the fake view carries.
const heldMasterAddr = "10.9.9.9:3306"

var heldBannerRe = regexp.MustCompile(`(?s)data-held(?:-quarantined)?>.*?<span>(.*?)</span>`)

// heldBannerText is the sentence of the held banner of body as plain text;
// "" when the page shows none.
func heldBannerText(body string) string {
	m := heldBannerRe.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(m[1], ""))
}

// heldCell is one cell of the table of the review's I1.
type heldCell struct {
	state string
	exit  orchestrator.HeldExit
	want  string   // the way out's sentence ("" none), with %s for the time
	needs []string // the buttons that sentence relies on
}

func heldCells() []heldCell {
	rowStates := map[string][]string{
		"ready+attention": {store.ReplicaReady, store.ReplicaAttention},
		"failed+rebuild":  {store.ReplicaFailed, store.ReplicaNeedsRebuild},
		"repoint":         {store.ReplicaNeedsRepoint},
		"busy":            {store.ReplicaCreating, store.ReplicaResyncing, store.ReplicaChanging},
	}
	const (
		start    = "Start replika"
		resync   = "Resync ulang"
		repoint  = "Arahkan sekarang"
		detach   = "Lepas replika"
		jobSent  = "job"
		noButton = ""
	)
	_ = noButton
	type row struct{ start, job, down, noChan string }
	table := map[string]row{
		"ready+attention": {wantP134a, jobSent, wantP134c, wantP134k},
		"failed+rebuild":  {wantP234, jobSent, wantP234, wantP134k},
		"repoint":         {wantP235, jobSent, wantP235, wantP241},
		"busy":            {"", jobSent, "", ""},
	}
	needs := map[string][]string{wantP134a: {start}, wantP134c: {start}, wantP134k: {resync}, wantP234: {resync},
		wantP235: {repoint}, wantP241: {detach}, jobSent: nil, "": nil}
	var out []heldCell
	for group, states := range rowStates {
		for _, st := range states {
			r := table[group]
			for exit, want := range map[orchestrator.HeldExit]string{
				orchestrator.HeldExitStart: r.start, orchestrator.HeldExitPromoteJob: r.job,
				orchestrator.HeldExitMasterDown: r.down, orchestrator.HeldExitNoChannel: r.noChan, orchestrator.HeldExitNone: "",
			} {
				out = append(out, heldCell{state: st, exit: exit, want: want, needs: needs[want]})
			}
		}
	}
	return out
}

// heldCellPage renders the replica page of a held replica whose row is in
// c.state and whose way out is c.exit.
func heldCellPage(t *testing.T, c heldCell, mutate func(e *env)) (string, string) {
	t.Helper()
	e, f, mon := controlEnv(t)
	if err := e.st.SetReplicaState(2, c.state, ""); err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(e)
	}
	mon.setView(heldReplicaView())
	hv := orchestrator.HeldView{Held: true, Since: heldAt, Exit: c.exit, RowState: c.state, MasterAddr: heldMasterAddr}
	if c.exit == orchestrator.HeldExitPromoteJob {
		hv.JobID = "job-promote-7"
	}
	f.held = map[int64]orchestrator.HeldView{2: hv}
	rec := e.do("GET", "/replicas/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	return rec.Body.String(), heldTime()
}

// TestHeldSentenceByRowState (I1): every cell of the table: the way out's
// sentence follows the row's state and the exit; the three states of a job
// in progress and the busy exit say none.
func TestHeldSentenceByRowState(t *testing.T) {
	lead := fmt.Sprintf(wantP134, heldTime())
	for _, c := range heldCells() {
		t.Run(fmt.Sprintf("%s/exit %d", c.state, c.exit), func(t *testing.T) {
			body, tm := heldCellPage(t, c, nil)
			got := heldBannerText(body)
			var want string
			switch {
			case c.want == "":
				want = lead
			case c.want == "job":
				want = lead + " " + wantP134bBefore + "job-promote-7."
			case c.want == wantP241:
				want = lead + " " + fmt.Sprintf(c.want, heldMasterAddr) + " " + wantP242
			case strings.Contains(c.want, "%s"):
				want = lead + " " + fmt.Sprintf(c.want, tm)
			default:
				want = lead + " " + c.want
			}
			if got != want {
				t.Errorf("banner = %q\nwant     %q", got, want)
			}
		})
	}
}

// TestHeldSentenceNamesOnlyOfferedButtons (I1): the buttons a shown sentence
// relies on are offered by the page of the same request; a panel-quarantined
// row, which gets no Resync ulang, gets no sentence that relies on it.
func TestHeldSentenceNamesOnlyOfferedButtons(t *testing.T) {
	offered := map[string]string{"Start replika": `action="/replicas/2/start"`, "Resync ulang": `action="/replicas/2/resync/prepare"`,
		"Arahkan sekarang": `action="/replicas/2/repoint"`, "Lepas replika": `data-open-modal="modal-detach"`}
	for _, c := range heldCells() {
		t.Run(fmt.Sprintf("%s/exit %d", c.state, c.exit), func(t *testing.T) {
			body, _ := heldCellPage(t, c, nil)
			for _, name := range c.needs {
				if !strings.Contains(body, offered[name]) {
					t.Errorf("the sentence relies on %q, which the page does not offer", name)
				}
			}
			// The shown sentence's own names, read from the page.
			text := heldBannerText(body)
			for _, w := range c.needs {
				if !strings.Contains(text, `"`+w+`"`) {
					t.Errorf("banner does not name %q: %q", w, text)
				}
			}
		})
	}
	quarantinedRow := func(e *env) {
		if err := e.st.SetServerRole(2, store.RoleQuarantined); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := heldCellPage(t, heldCell{state: store.ReplicaReady, exit: orchestrator.HeldExitNoChannel}, quarantinedRow)
	if strings.Contains(body, offered["Resync ulang"]) || strings.Contains(heldBannerText(body), "Resync ulang") {
		t.Errorf("a panel-quarantined row names Resync ulang, which it is not offered:\n%q", heldBannerText(body))
	}
	if got := heldBannerText(body); !strings.HasPrefix(got, fmt.Sprintf(wantP134, heldTime())) {
		t.Errorf("the hold itself is no longer shown: %q", got)
	}
	body, _ = heldCellPage(t, heldCell{state: store.ReplicaReady, exit: orchestrator.HeldExitStart}, quarantinedRow)
	if got := heldBannerText(body); !strings.Contains(got, `"Start replika"`) {
		t.Errorf("Start replika is offered but its sentence is gone: %q", got)
	}
}

// TestQuarantinedHeldWithoutResyncShowsP236: a quarantined pin on a row that
// is not offered Resync ulang gets P236, which names set-role replica only;
// with Resync ulang offered it is P188.
func TestQuarantinedHeldWithoutResyncShowsP236(t *testing.T) {
	for _, state := range []string{store.ReplicaNeedsRepoint, store.ReplicaCreating, store.ReplicaResyncing, store.ReplicaChanging} {
		t.Run(state, func(t *testing.T) {
			e, f, mon := controlEnv(t)
			if err := e.st.SetReplicaState(2, state, ""); err != nil {
				t.Fatal(err)
			}
			mon.setView(heldReplicaView())
			f.held = map[int64]orchestrator.HeldView{2: {Quarantined: true, Since: heldAt, RowState: state}}
			rec := e.do("GET", "/replicas/2", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			body := rec.Body.String()
			if got, want := heldBannerText(body), fmt.Sprintf(wantP236, heldTime()); got != want {
				t.Errorf("banner = %q\nwant     %q", got, want)
			}
			if strings.Contains(heldBannerText(body), "Resync ulang") {
				t.Error("P236 names Resync ulang")
			}
		})
	}
	for _, state := range []string{store.ReplicaReady, store.ReplicaFailed} {
		e, f, mon := controlEnv(t)
		if err := e.st.SetReplicaState(2, state, ""); err != nil {
			t.Fatal(err)
		}
		mon.setView(heldReplicaView())
		f.held = map[int64]orchestrator.HeldView{2: {Quarantined: true, Since: heldAt, RowState: state}}
		rec := e.do("GET", "/replicas/2", nil, e.cookie())
		if got, want := heldBannerText(rec.Body.String()), fmt.Sprintf(wantP188, heldTime()); got != want {
			t.Errorf("state %s: banner = %q, want P188", state, got)
		}
	}
}

// TestPanelQuarantinedRowShowsNoHeldText: a row whose server the panel has
// quarantined (an old master) shows neither P188 nor P236 nor P134: its
// actions are on the server page.
func TestPanelQuarantinedRowShowsNoHeldText(t *testing.T) {
	for _, hv := range []orchestrator.HeldView{
		{Quarantined: true, Since: heldAt, RowState: store.ReplicaReady},
		{Quarantined: true, Since: heldAt, RowState: store.ReplicaNeedsRepoint},
	} {
		e, f, mon := controlEnv(t)
		if err := e.st.SetServerRole(2, store.RoleQuarantined); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SetReplicaState(2, hv.RowState, ""); err != nil {
			t.Fatal(err)
		}
		mon.setView(heldReplicaView())
		f.held = map[int64]orchestrator.HeldView{2: hv}
		rec := e.do("GET", "/replicas/2", nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		wantNoBody(t, rec, "data-held", template.HTMLEscapeString("Promote ke server ini dibatalkan"))
	}
}

// TestStartReplicaHeldWithoutAccountRefusedByPanelP239 (I2): the panel's own
// refusal reaches the flash word for word, not labelled as the agent's.
func TestStartReplicaHeldWithoutAccountRefusedByPanelP239(t *testing.T) {
	e, f, _ := controlEnv(t)
	f.err = orchestrator.ErrHeldNoAccount
	rec := e.do("POST", "/replicas/2/start", noForm, e.cookie())
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, template.HTMLEscapeString(wantP239))
	wantNoBody(t, rec, "Pesan dari agent")
}

// TestServerPageShowsHeldWithoutRowP237 (I3): the server page of a server
// the agent holds that has no replica row says so, with the time; no other
// server page does.
func TestServerPageShowsHeldWithoutRowP237(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	srv := e.pairedOnline(t, "db-lepas")
	path := fmt.Sprintf("/servers/%d", srv.ID)
	rec := e.do("GET", path, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, template.HTMLEscapeString("menahan replikasinya sejak promote"))

	f.heldNoRow = map[int64]time.Time{srv.ID: heldAt}
	rec = e.do("GET", path, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(fmt.Sprintf(wantP237, heldTime())))
	// The page of a server the fake does not report held shows nothing.
	other := e.pairedOnline(t, "db-lain")
	rec = e.do("GET", fmt.Sprintf("/servers/%d", other.ID), nil, c)
	wantNoBody(t, rec, template.HTMLEscapeString("menahan replikasinya sejak promote"))
}

// TestDetachHeldNoticeP238 (I4): Lepas replika on a server the agent holds
// ends in P238; on a server that is not held the notice is the ordinary one.
func TestDetachHeldNoticeP238(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitStart, RowState: store.ReplicaReady}}
	form := withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActDetach, "replica", 2)
	rec := e.do("POST", "/replicas/2/detach", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-ditahan")
	wantBody(t, e.do("GET", "/servers/2?pesan=dilepas-ditahan", nil, c), template.HTMLEscapeString(wantP238))

	e, _, _ = controlEnv(t)
	c = e.cookie()
	form = withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActDetach, "replica", 2)
	rec = e.do("POST", "/replicas/2/detach", form, c)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-henti")
}

// TestHeldRepointNoChannelNeedsAMasterAddress (R146): P241 carries the
// master's address; without one the cell says nothing of a way out.
func TestHeldRepointNoChannelNeedsAMasterAddress(t *testing.T) {
	e, f, mon := controlEnv(t)
	if err := e.st.SetReplicaState(2, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	mon.setView(heldReplicaView())
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitNoChannel,
		RowState: store.ReplicaNeedsRepoint}}
	rec := e.do("GET", "/replicas/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	if got, want := heldBannerText(rec.Body.String()), fmt.Sprintf(wantP134, heldTime()); got != want {
		t.Errorf("banner without an address = %q, want the lead only", got)
	}
}

// TestHeldRepointNoChannelBadAddress (Task D6 carried item 2): a topology
// address that fails the shape check is never printed as a command; the
// sentence is P243 (with P242), and the page offers the same buttons.
func TestHeldRepointNoChannelBadAddress(t *testing.T) {
	e, f, mon := controlEnv(t)
	if err := e.st.SetReplicaState(2, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	mon.setView(heldReplicaView())
	f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: heldAt, Exit: orchestrator.HeldExitNoChannel,
		RowState: store.ReplicaNeedsRepoint, MasterAddrBad: true}}
	rec := e.do("GET", "/replicas/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	want := fmt.Sprintf(wantP134, heldTime()) + " " + wantP243 + " " + wantP242
	if got := heldBannerText(rec.Body.String()); got != want {
		t.Errorf("banner = %q\nwant     %q", got, want)
	}
	wantBody(t, rec, `data-open-modal="modal-detach"`)
}

// TestHeldRepointNoChannelP242InEveryCommandCell (Task D6 carried item 1):
// P242 ends the sentence of both variants of the three-step exit.
func TestHeldRepointNoChannelP242InEveryCommandCell(t *testing.T) {
	e, f, mon := controlEnv(t)
	if err := e.st.SetReplicaState(2, store.ReplicaNeedsRepoint, ""); err != nil {
		t.Fatal(err)
	}
	mon.setView(heldReplicaView())
	for _, hv := range []orchestrator.HeldView{
		{Held: true, Since: heldAt, Exit: orchestrator.HeldExitNoChannel, RowState: store.ReplicaNeedsRepoint, MasterAddr: heldMasterAddr},
		{Held: true, Since: heldAt, Exit: orchestrator.HeldExitNoChannel, RowState: store.ReplicaNeedsRepoint, MasterAddrBad: true},
	} {
		f.held = map[int64]orchestrator.HeldView{2: hv}
		rec := e.do("GET", "/replicas/2", nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		if got := heldBannerText(rec.Body.String()); !strings.HasSuffix(got, " "+wantP242) {
			t.Errorf("banner %q does not end with P242", got)
		}
	}
}

// wantP244 (Task D6, carried item 3): the notice of Lepas replika on a server
// whose pin reads quarantined while its report carries a hold; the server
// page of such a server offers no hold sentence (P237 excludes the pin), so
// the notice says what the way out is.
const wantP244 = `Replika dilepas. Di servernya, server ini masih dipin karantina dan memuat catatan penahanan dari promote ` +
	`yang dibatalkan. Untuk memakainya lagi sebagai replika: "Buat replika" dari halaman master, dengan server ini ` +
	`sebagai tujuan; isinya dibuang lalu disalin ulang dari master (hanya database yang dipilih untuk replika ini), dan disetujui di server ini dengan perintah sudo ` +
	`dbpanel agent approve yang ditampilkan panel. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica ` +
	`di server ini; sesudahnya server ini kembali ditahan dan halaman server ini menunjukkan jalan keluarnya.`

// TestDetachQuarantinedHeldNoticeP244: Lepas replika on a held server whose
// pin is quarantined ends in P244, never in a notice that says MySQL keeps
// following the master.
func TestDetachQuarantinedHeldNoticeP244(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	f.held = map[int64]orchestrator.HeldView{2: {Quarantined: true, Since: heldAt, RowState: store.ReplicaReady}}
	form := withToken(t, e, url.Values{"confirm_name": {"db-replika"}}, web.ActDetach, "replica", 2)
	rec := e.do("POST", "/replicas/2/detach", form, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/servers/2?pesan=dilepas-karantina")
	page := e.do("GET", "/servers/2?pesan=dilepas-karantina", nil, c)
	wantBody(t, page, template.HTMLEscapeString(wantP244))
	wantNoBody(t, page, "terus mengikuti master")
}
