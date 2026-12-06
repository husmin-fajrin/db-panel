package web_test

import (
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// sidebar returns the main navigation block of a page.
func sidebar(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<nav aria-label="Menu utama"`)
	if i < 0 {
		t.Fatalf("page has no <nav aria-label=\"Menu utama\">:\n%s", body)
	}
	j := strings.Index(body[i:], "</nav>")
	if j < 0 {
		t.Fatalf("main navigation is not closed:\n%s", body[i:])
	}
	return body[i : i+j]
}

var menuLinkRe = regexp.MustCompile(`<a [^>]*data-menu="([a-z]+)"[^>]*>`)

// menuLinks maps each menu entry (data-menu) of the navigation to its <a> tag.
func menuLinks(nav string) map[string]string {
	out := map[string]string{}
	for _, m := range menuLinkRe.FindAllStringSubmatch(nav, -1) {
		out[m[1]] = m[0]
	}
	return out
}

func TestLayoutSidebarAndActiveMenu(t *testing.T) {
	e := newEnv(t)
	c := e.cookie()

	rec := e.do("GET", "/", nil, c)
	wantCode(t, rec, http.StatusOK)
	nav := sidebar(t, rec.Body.String())
	if !strings.Contains(nav, ">dbpanel<") {
		t.Errorf("sidebar has no dbpanel logo:\n%s", nav)
	}
	links := menuLinks(nav)
	want := map[string]string{
		"dashboard": `href="/"`, "servers": `href="/servers"`, "replikasi": `href="/replikasi"`, "jobs": `href="/jobs"`,
		"alerts": `href="/alerts"`, "audit": `href="/audit"`, "settings": `href="/settings"`,
		"panduan": `href="/panduan"`,
	}
	if len(links) != len(want) {
		t.Errorf("menu entries = %v, want %d", links, len(want))
	}
	for k, href := range want {
		if !strings.Contains(links[k], href) {
			t.Errorf("menu %s = %q, want %s", k, links[k], href)
		}
	}
	// Panduan is the eighth entry, after Pengaturan.
	if i, j := strings.Index(nav, `data-menu="settings"`), strings.Index(nav, `data-menu="panduan"`); j < i ||
		!strings.Contains(nav[j:], "Panduan</a>") {
		t.Errorf("Panduan is not the entry after Pengaturan:\n%s", nav)
	}
	if !strings.Contains(nav, "data-alert-count") || !strings.Contains(nav, `x-data="alertCount"`) {
		t.Error("Peringatan has no live count badge")
	}

	active := func(path, entry string) {
		t.Helper()
		rec := e.do("GET", path, nil, c)
		wantCode(t, rec, http.StatusOK)
		links := menuLinks(sidebar(t, rec.Body.String()))
		for k, a := range links {
			on := strings.Contains(a, "menu-active")
			if on != (k == entry) {
				t.Errorf("%s: menu %s active = %v: %s", path, k, on, a)
			}
			if on != strings.Contains(a, `aria-current="page"`) {
				t.Errorf("%s: menu %s: menu-active and aria-current disagree: %s", path, k, a)
			}
		}
	}
	active("/", "dashboard")
	active("/servers", "servers")
	active("/jobs", "jobs")
	active("/alerts", "alerts")
	active("/audit", "audit")
	active("/replikasi", "replikasi")
	active("/panduan", "panduan")
	srv, err := e.st.CreateServer("db-a")
	if err != nil {
		t.Fatal(err)
	}
	active("/servers/"+itoa(srv.ID), "servers")

	// The status box: user, Keluar, theme switch, panel version.
	body := rec.Body.String()
	for _, s := range []string{`action="/logout"`, "Keluar (admin)", `x-data="themeToggle"`, "v-test"} {
		if !strings.Contains(body, s) {
			t.Errorf("layout has no %q", s)
		}
	}

	// The organisation name shows only when set.
	if strings.Contains(nav, "data-instansi") {
		t.Errorf("empty nama_instansi still shown:\n%s", nav)
	}
	if err := e.st.SetSetting(store.SettingNamaInstansi, "Dinas Kominfo <Kota>"); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/", nil, c)
	nav = sidebar(t, rec.Body.String())
	if !strings.Contains(nav, "data-instansi") || !strings.Contains(nav, "Dinas Kominfo &lt;Kota&gt;") {
		t.Errorf("nama_instansi not shown (escaped) in the sidebar:\n%s", nav)
	}
	// Phones see it in the opened menu: its box is not hidden below md.
	box := regexp.MustCompile(`<div class="[^"]*">\s*<a href="/" class="logo`).FindString(nav)
	if box == "" || regexp.MustCompile(`["\s]hidden["\s]`).MatchString(box) {
		t.Errorf("nama_instansi box is hidden on phones: %q", box)
	}
}

// TestLayoutAgentStatus: the status box counts every registered server.
// "Semua agent tersambung" only when every one has a paired agent that is
// connected and not judged away by the monitor; otherwise "K dari N
// server tersambung" in the warning tone. An unpaired server (no agent, or
// its token reissued) counts as not connected, never skipped (UX1).
func TestLayoutAgentStatus(t *testing.T) {
	e := newEnv(t)
	a, _ := e.st.CreateServer("db-a")
	b, _ := e.st.CreateServer("db-b")
	e.st.MarkPaired(a.ID, "s1", "10.0.0.1")
	e.st.MarkPaired(b.ID, "s2", "10.0.0.2")
	e.hub.Attach(a.ID, fakeConn{})
	rec := e.do("GET", "/servers", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `<span class="text-warning-text font-semibold">1 dari 2 server tersambung</span>`, "bg-warning")
	wantNoBody(t, rec, "Semua agent tersambung")
	e.hub.Attach(b.ID, fakeConn{})
	rec = e.do("GET", "/servers", nil, e.cookie())
	wantBody(t, rec, "Semua agent tersambung · 2 server · panel <span class=\"mono whitespace-nowrap\">v-test</span>")
	wantNoBody(t, rec, "server tersambung</span>")

	// A third server without an agent: no longer all connected.
	e.st.CreateServer("db-c")
	rec = e.do("GET", "/servers", nil, e.cookie())
	wantBody(t, rec, "2 dari 3 server tersambung")
	wantNoBody(t, rec, "Semua agent tersambung")
}

func TestLayoutMobileMenu(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	btn := regexp.MustCompile(`<button[^>]*aria-controls="menu-utama"[^>]*>`).FindString(body)
	if btn == "" || !strings.Contains(btn, "aria-expanded") {
		t.Errorf("no menu button with aria-controls=menu-utama and aria-expanded: %q", btn)
	}
	if !strings.Contains(body, `x-data="sideMenu"`) {
		t.Error("menu button is not driven by the sideMenu component")
	}
	aside := regexp.MustCompile(`<aside[^>]*>`).FindString(body)
	if !strings.Contains(aside, "hidden md:flex") {
		t.Errorf("sidebar is not hidden below md: %q", aside)
	}
	if !strings.Contains(body, `id="menu-utama"`) {
		t.Error("no element menu-utama for the button to control")
	}
}

func TestThemeScriptAndAttribute(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/static/theme.js", nil, nil)
	wantCode(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("theme.js Content-Type = %q", ct)
	}
	js := rec.Body.String()
	for _, s := range []string{"localStorage", "temaBawaan", "prefers-color-scheme", "dbpanel-gelap", "dbpanel-terang"} {
		if !strings.Contains(js, s) {
			t.Errorf("theme.js does not mention %q", s)
		}
	}

	for _, path := range []string{"/login", "/sertifikat", "/"} {
		var rec = e.do("GET", path, nil, e.cookie())
		if path == "/login" || path == "/sertifikat" {
			rec = e.do("GET", path, nil, nil)
		}
		wantCode(t, rec, http.StatusOK)
		body := rec.Body.String()
		html := regexp.MustCompile(`<html[^>]*>`).FindString(body)
		if strings.Contains(html, "data-theme") {
			t.Errorf("%s: <html> sets a static theme: %s", path, html)
		}
		if !strings.Contains(html, `data-tema-bawaan="sistem"`) {
			t.Errorf("%s: <html> = %s, want data-tema-bawaan=\"sistem\"", path, html)
		}
		head := body[:strings.Index(body, "</head>")]
		tag := regexp.MustCompile(`<script[^>]*src="/static/theme.js"[^>]*>`).FindString(head)
		if tag == "" || strings.Contains(tag, "defer") || strings.Contains(tag, "async") {
			t.Errorf("%s: theme.js is not loaded synchronously in <head>: %q", path, tag)
		}
		if strings.Index(head, "/static/theme.js") > strings.Index(head, "/static/app.css") {
			t.Errorf("%s: theme.js comes after the stylesheet", path)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
			t.Errorf("%s: CSP = %q", path, got)
		}
		// Login and the certificate page have no sidebar.
		if path != "/" && strings.Contains(body, `aria-label="Menu utama"`) {
			t.Errorf("%s shows the sidebar", path)
		}
	}
}

var fontFiles = []string{"bungee-regular", "worksans-400", "worksans-500", "worksans-600", "spacemono-400", "spacemono-700"}

func TestStaticAssetsFonts(t *testing.T) {
	e := newEnv(t)
	total := 0
	for _, f := range fontFiles {
		rec := e.do("GET", "/static/fonts/"+f+".woff2", nil, nil)
		wantCode(t, rec, http.StatusOK)
		if ct := rec.Header().Get("Content-Type"); ct != "font/woff2" {
			t.Errorf("%s: Content-Type = %q, want font/woff2", f, ct)
		}
		b, _ := io.ReadAll(rec.Body)
		if !strings.HasPrefix(string(b), "wOF2") {
			t.Errorf("%s is not a WOFF2 file", f)
		}
		total += len(b)
	}
	if total > 400<<10 {
		t.Errorf("fonts total %d bytes, want <= 400 KB", total)
	}
	rec := e.do("GET", "/static/fonts/LICENSE", nil, nil)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "SIL OPEN FONT LICENSE", "Bungee", "Work Sans", "Space Mono")
}

func TestSettingsTampilan(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/settings", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Tampilan", `name="nama_instansi"`, `maxlength="60"`, `name="tema_bawaan"`,
		`<option value="sistem" selected>`, `<option value="gelap">`, `<option value="terang">`)

	long := strings.Repeat("a", 61)
	rec = e.saveSettings(t, with(validSettings(), "nama_instansi", long), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Nama instansi paling panjang 60 karakter.")
	for _, bad := range []string{"Dinas \u202eatok", "Dinas\u200bKota", "Dinas\x07Kota"} {
		rec = e.saveSettings(t, with(validSettings(), "nama_instansi", bad), c)
		wantCode(t, rec, http.StatusBadRequest)
		wantBody(t, rec, "Nama instansi tidak boleh memuat karakter kendali atau karakter tak terlihat.")
	}
	rec = e.saveSettings(t, with(validSettings(), "tema_bawaan", "ungu"), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Tema bawaan tidak dikenal.")
	if v, _ := e.st.GetSetting(store.SettingTemaBawaan); v != "" {
		t.Errorf("tema_bawaan = %q after refused saves", v)
	}

	// 60 characters (not bytes) is allowed.
	name := strings.Repeat("é", 60)
	rec = e.saveSettings(t, with(validSettings(), "nama_instansi", name, "tema_bawaan", "gelap"), c)
	wantCode(t, rec, http.StatusSeeOther)
	if v, _ := e.st.GetSetting(store.SettingTemaBawaan); v != "gelap" {
		t.Errorf("tema_bawaan = %q, want gelap", v)
	}
	if v, _ := e.st.GetSetting(store.SettingNamaInstansi); v != name {
		t.Errorf("nama_instansi = %q, want %q", v, name)
	}
	rec = e.do("GET", "/settings", nil, c)
	wantBody(t, rec, `data-tema-bawaan="gelap"`, `<option value="gelap" selected>`, `value="`+name+`"`)
	rec = e.do("GET", "/login", nil, nil)
	wantBody(t, rec, `data-tema-bawaan="gelap"`)

	// The audit entry lists both keys as changed.
	var last store.AuditEntry
	for _, a := range auditEntries(t, e.st) {
		if a.Action == "settings_update" && a.Outcome == "ok" && a.ID > last.ID {
			last = a
		}
	}
	for _, k := range []string{store.SettingNamaInstansi, store.SettingTemaBawaan} {
		if !strings.Contains(last.DetailJSON, `"`+k+`"`) {
			t.Errorf("audit detail %s does not list %s", last.DetailJSON, k)
		}
	}

	// A form without the fields (an older page) keeps the stored values.
	rec = e.saveSettings(t, validSettings(), c)
	wantCode(t, rec, http.StatusSeeOther)
	if v, _ := e.st.GetSetting(store.SettingTemaBawaan); v != "gelap" {
		t.Errorf("tema_bawaan = %q after a form without it, want gelap", v)
	}
}

// TestLoginBannerInsideCard (design spec 5.6): the login page shows its
// error once, inside the card, with the banner partial; no sidebar.
func TestLoginBannerInsideCard(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", "/login", map[string][]string{"username": {"admin"}, "password": {"salah"}}, nil)
	body := rec.Body.String()
	if n := strings.Count(body, "Nama pengguna atau kata sandi salah"); n != 1 {
		t.Errorf("login error shown %d times, want once", n)
	}
	card := between(body, `class="card bg-base-100 w-full max-w-sm"`, "</form>")
	if !strings.Contains(card, `class="banner banner-error"`) || !strings.Contains(card, "Nama pengguna atau kata sandi salah") {
		t.Errorf("login error is not a banner inside the card:\n%s", card)
	}
	if strings.Contains(body, "menu-utama") {
		t.Error("login page has the sidebar")
	}
}

// TestLayoutAgentStatusFromMonitor: a monitored server whose agent the
// monitor judges away (presumed down for it, as db-gudang in the review's
// screenshot) is not connected, even with a hub connection (UX1).
func TestLayoutAgentStatusFromMonitor(t *testing.T) {
	e, mon, _ := monitorEnv(t)
	mon.setView(masterView(1, 50))
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, ReceivedAt: monNow,
		Status: monitor.Status{Code: monitor.StatusSynced, Severity: monitor.SevOK}})
	rec := e.do("GET", "/servers", nil, e.cookie())
	wantBody(t, rec, "Semua agent tersambung · 2 server")
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: monNow,
		Status: monitor.Status{Code: monitor.StatusDown, Severity: monitor.SevCrit, Detail: "Diduga tumbang (agent offline)"}})
	rec = e.do("GET", "/servers", nil, e.cookie())
	wantBody(t, rec, "1 dari 2 server tersambung")
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: monNow,
		Status: monitor.Status{Code: monitor.StatusAwaitingReport, Severity: monitor.SevNeutral}})
	rec = e.do("GET", "/servers", nil, e.cookie())
	wantBody(t, rec, "1 dari 2 server tersambung")
}

// TestInitialPasswordBanner: while the initial password file exists, pages
// behind the login show the reminder (T25) with the file's full path; the
// file is checked on every render, so the banner is gone once it is
// deleted; pages without login never show it.
func TestInitialPasswordBanner(t *testing.T) {
	// A path with characters html/template escapes, to see the escaping.
	path := filepath.Join(t.TempDir(), `a&b<c>`, "admin-initial-password")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(d *web.Deps) { d.InitialPasswordFile = path })
	c := e.cookie()
	want := html.EscapeString("Berkas kata sandi awal masih ada di host panel. " +
		"Sesudah kata sandi itu Anda simpan di tempat aman, hapus berkasnya: sudo rm " + path)

	for _, p := range []string{"/", "/servers", "/panduan"} {
		rec := e.do("GET", p, nil, c)
		wantCode(t, rec, http.StatusOK)
		wantBody(t, rec, want)
	}
	// The public pages never show it, with the file still there.
	for _, p := range []string{"/login", "/sertifikat"} {
		rec := e.do("GET", p, nil, nil)
		if strings.Contains(rec.Body.String(), "kata sandi awal") {
			t.Errorf("%s names the initial password file", p)
		}
	}
	// A stat error other than "does not exist" cannot tell that the file
	// is still there: no banner, and the page still renders.
	blocked := newEnv(t, func(d *web.Deps) { d.InitialPasswordFile = path + "/x" })
	rec := blocked.do("GET", "/", nil, blocked.cookie())
	wantCode(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "kata sandi awal") {
		t.Error("banner shown although the file is not there")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rec = e.do("GET", "/", nil, c)
	wantCode(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "kata sandi awal") {
		t.Error("banner still shown after the file was deleted")
	}
}
