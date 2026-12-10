package web_test

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/secrets"
)

const (
	botToken = "123456789:AAH-rahasiaBotTokenXyz_09"
	chatID   = "-1001234567890"
)

// fakeSettings keeps the settings in the store like the panel does and
// records the saves and reconfigures.
type fakeSettings struct {
	st *store.Store

	mu           sync.Mutex
	saved        []monitor.Settings
	reconfigured int
}

func (f *fakeSettings) Load() (monitor.Settings, error) { return monitor.LoadSettings(f.st) }

func (f *fakeSettings) Save(s monitor.Settings) error {
	f.mu.Lock()
	f.saved = append(f.saved, s)
	f.mu.Unlock()
	return monitor.SaveSettings(f.st, s)
}

func (f *fakeSettings) Reconfigure() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reconfigured++
}

func (f *fakeSettings) counts() (saves, reconfigures int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved), f.reconfigured
}

// fakeSender records the Telegram messages instead of sending them.
type fakeSender struct {
	mu   sync.Mutex
	sent []string // "token|chat|text"
}

func (s *fakeSender) Send(_ context.Context, token, chat, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, token+"|"+chat+"|"+text)
	return nil
}

func (s *fakeSender) messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// testTelegram is the panel's Telegram adapter over a real Notifier whose
// sender is fake.
type testTelegram struct {
	st  *store.Store
	box *secrets.Box
	n   *notify.Notifier
}

func (t testTelegram) LoadConfig() (notify.Config, error) { return notify.LoadConfig(t.st, t.box) }
func (t testTelegram) SaveToken(token string) error       { return notify.SaveToken(t.st, t.box, token) }
func (t testTelegram) SendTest(ctx context.Context) error { return t.n.SendTest(ctx) }

type settingsRig struct {
	*env
	set    *fakeSettings
	tg     testTelegram
	sender *fakeSender
}

func settingsEnv(t *testing.T, mods ...func(*web.Deps)) *settingsRig {
	t.Helper()
	box, err := secrets.LoadOrCreate(filepath.Join(t.TempDir(), "panel.key"))
	if err != nil {
		t.Fatal(err)
	}
	rig := &settingsRig{sender: &fakeSender{}}
	rig.env = newEnv(t, func(d *web.Deps) {
		rig.set = &fakeSettings{st: d.Store}
		rig.tg = testTelegram{st: d.Store, box: box,
			n: notify.New(notify.Deps{Store: d.Store, Box: box, Sender: rig.sender})}
		d.Settings = rig.set
		d.Telegram = rig.tg
		for _, m := range mods {
			m(d)
		}
	})
	return rig
}

// validSettings is a form that passes validation, with every field set.
func validSettings() url.Values {
	return url.Values{
		"chat_id":          {chatID},
		"kinds":            {monitor.KindReplicaStopped, monitor.KindMasterDown, monitor.KindJobFailed},
		"check_every":      {"30"},
		"summary_every":    {"300"},
		"lag":              {"90"},
		"disconnect_alert": {"600"},
		"down_after":       {"45"},
		"disk_warn":        {"80"},
		"disk_crit":        {"92"},
		"conn_pct":         {"75"},
		"alert_repeat":     {"12"},
		"lagging_alert":    {"900"},
		"weekly_summary":   {"on"},
		"weekly_day":       {"Fri"},
		"weekly_time":      {"17:30"},
		"base_url":         {"https://panel.example.com"},
		"alerts_retention": {"60"},
		"events_retention": {"120"},
	}
}

func with(v url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, vals := range v {
		out[k] = append([]string(nil), vals...)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func TestSettingsPageShowsDefaults(t *testing.T) {
	e := settingsEnv(t)
	rec := e.do("GET", "/settings", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec,
		`name="token"`, `name="chat_id"`, `action="/settings/telegram-test"`,
		`name="check_every" value="15"`, `name="summary_every" value="120"`, `name="lag" value="60"`,
		`name="disconnect_alert" value="180"`, `name="down_after" value="30"`,
		`name="disk_warn" value="85"`, `name="disk_crit" value="95"`, `name="conn_pct" value="80"`,
		`name="alert_repeat" value="6"`, `name="lagging_alert" value="300"`,
		`name="weekly_time" value="07:00"`, `<option value="Mon" selected>Senin</option>`,
		// No stored base URL: the public URL is only the placeholder, so
		// an empty field saves as empty (no links).
		`name="base_url" value="" placeholder="`+testPublicURL+`"`,
		"Bila dikosongkan, pesan tidak memuat tautan ke panel",
		"Alamat abu-abu di kolom hanya saran (alamat publik panel), bukan nilai yang dipakai",
		"Replika berhenti", "Master diduga tumbang", "Pekerjaan gagal")
	// The page is HTTPS only: no plain-HTTP warning any more.
	wantNoBody(t, rec, "melintas jaringan tanpa enkripsi")
	for _, k := range monitor.AllKinds() {
		wantBody(t, rec, `name="kinds" value="`+k+`" checked`)
	}
	wantNoBody(t, rec, "tersimpan")
}

func TestSettingsSaveSealsTokenAndNeverEchoes(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.saveSettings(t, with(validSettings(), "token", botToken), c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/settings?pesan=pengaturan")
	wantNoBody(t, rec, botToken)

	stored, err := e.st.GetSetting(store.SettingTelegramTokenEnc)
	if err != nil || stored == "" || strings.Contains(stored, botToken) || strings.Contains(stored, "rahasia") {
		t.Fatalf("stored token = %q (%v), want it sealed", stored, err)
	}
	cfg, err := e.tg.LoadConfig()
	if err != nil || cfg.Token != botToken || cfg.ChatID != chatID {
		t.Fatalf("LoadConfig = %+v, %v", cfg, err)
	}

	rec = e.do("GET", "/settings?pesan=pengaturan", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Pengaturan disimpan", "tersimpan", `value="`+chatID+`"`)
	wantNoBody(t, rec, botToken, "rahasiaBot")
	if strings.Contains(between(rec.Body.String(), `name="token"`, ">"), "value=") {
		t.Errorf("token field has a value: %s", between(rec.Body.String(), `name="token"`, ">"))
	}

	// An empty token field keeps the saved token.
	wantCode(t, e.saveSettings(t, validSettings(), c), http.StatusSeeOther)
	if cfg, _ := e.tg.LoadConfig(); cfg.Token != botToken {
		t.Errorf("token after a save without one = %q, want it kept", cfg.Token)
	}

	// A refused form does not echo the posted token either.
	rec = e.saveSettings(t, with(validSettings(), "token", botToken, "check_every", "5"), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantNoBody(t, rec, botToken, "rahasiaBot")

	// A malformed token is refused without saving anything.
	saves, _ := e.set.counts()
	rec = e.saveSettings(t, with(validSettings(), "token", "bukan token", "check_every", "40"), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "token bot tidak valid")
	wantNoBody(t, rec, "bukan token")
	if n, _ := e.set.counts(); n != saves {
		t.Errorf("settings saved despite the refused token")
	}
	if cfg, _ := e.tg.LoadConfig(); cfg.Token != botToken {
		t.Errorf("token after a refused one = %q, want the old one", cfg.Token)
	}
}

func TestSettingsValidatesRanges(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	cases := []struct {
		field, value, msg string
	}{
		{"check_every", "9", "Interval pemeriksaan"},
		{"check_every", "3601", "Interval pemeriksaan"},
		{"check_every", "301", "Interval pemeriksaan harus 10 sampai 300 detik"},
		{"check_every", "abc", "Interval pemeriksaan"},
		{"summary_every", "3601", "Interval ringkasan"},
		{"summary_every", "20", "tidak boleh lebih kecil dari interval pemeriksaan"}, // check is 30
		{"lag", "9", "Ambang ketinggalan"},
		{"lag", "3601", "Ambang ketinggalan"},
		{"disconnect_alert", "59", "Batas terputus"},
		{"disconnect_alert", "86401", "Batas terputus"},
		{"down_after", "9", "Batas diduga tumbang"},
		{"down_after", "601", "Batas diduga tumbang"},
		{"disk_warn", "49", "Ambang disk peringatan"},
		{"disk_warn", "99", "Ambang disk peringatan"},
		{"disk_crit", "50", "Ambang disk kritis"},
		{"disk_crit", "100", "Ambang disk kritis"},
		{"disk_warn", "92", "harus lebih kecil dari ambang disk kritis"}, // crit is 92
		{"conn_pct", "49", "Ambang koneksi"},
		{"conn_pct", "100", "Ambang koneksi"},
		{"alert_repeat", "0", "Pengulangan peringatan"},
		{"alert_repeat", "169", "Pengulangan peringatan"},
		{"lagging_alert", "59", "Batas peringatan ketinggalan"},
		{"lagging_alert", "86401", "Batas peringatan ketinggalan"},
		{"weekly_day", "Senin", "Hari ringkasan mingguan"},
		{"weekly_time", "24:00", "Jam ringkasan mingguan"},
		{"weekly_time", "7:00", "Jam ringkasan mingguan"},
		{"base_url", "ftp://panel.example.com", "Alamat dasar panel"},
		{"base_url", "panel.example.com", "Alamat dasar panel"},
		{"base_url", "http://admin:rahasia@panel.example.com", "Alamat dasar panel"},
		{"chat_id", "chat saya", "Chat id"},
	}
	for _, tc := range cases {
		rec := e.saveSettings(t, with(validSettings(), tc.field, tc.value), c)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s=%q: status %d, want 400", tc.field, tc.value, rec.Code)
			continue
		}
		body := rec.Body.String()
		flash := between(body, `role="alert"`, "</div>")
		if !strings.Contains(flash, tc.msg) {
			t.Errorf("%s=%q: flash %q does not mention %q", tc.field, tc.value, flash, tc.msg)
		}
		// The form comes back with the posted values.
		if tc.field != "weekly_day" && tc.field != "kinds" &&
			!strings.Contains(body, `name="`+tc.field+`" value="`+attrEscape(tc.value)+`"`) {
			t.Errorf("%s=%q: the form does not keep the posted value", tc.field, tc.value)
		}
		if !strings.Contains(body, `name="kinds" value="`+monitor.KindJobFailed+`" checked`) ||
			strings.Contains(body, `name="kinds" value="`+monitor.KindDiskWarn+`" checked`) {
			t.Errorf("%s=%q: the form does not keep the posted kinds", tc.field, tc.value)
		}
	}
	if saves, reconf := e.set.counts(); saves != 0 || reconf != 0 {
		t.Errorf("refused forms saved %d times, reconfigured %d times", saves, reconf)
	}
	if v, _ := e.st.GetSetting(store.SettingTelegramChatID); v != "" {
		t.Errorf("chat id stored from a refused form: %q", v)
	}
	// An empty base URL is allowed (messages then carry no links), and
	// stays empty: clearing a saved address persists.
	wantCode(t, e.saveSettings(t, validSettings(), c), http.StatusSeeOther)
	wantCode(t, e.saveSettings(t, with(validSettings(), "base_url", ""), c), http.StatusSeeOther)
	if got, _ := monitor.LoadSettings(e.st); got.PanelBaseURL != "" {
		t.Errorf("base URL after clearing = %q", got.PanelBaseURL)
	}
	wantBody(t, e.do("GET", "/settings", nil, c), `name="base_url" value=""`)
}

// attrEscape escapes s the way html/template writes it in an attribute.
func attrEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "+", "&#43;").Replace(s)
}

func TestSettingsSaveReconfiguresMonitor(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.saveSettings(t, validSettings(), c)
	wantCode(t, rec, http.StatusSeeOther)
	if saves, reconf := e.set.counts(); saves != 1 || reconf != 1 {
		t.Fatalf("saved %d times, reconfigured %d times; want 1 and 1", saves, reconf)
	}
	got, err := monitor.LoadSettings(e.st)
	if err != nil {
		t.Fatal(err)
	}
	want := monitor.DefaultSettings()
	want.CheckEvery, want.SummaryEvery = 30*time.Second, 300*time.Second
	want.Lag, want.DisconnectAlert, want.DownAfter = 90*time.Second, 10*time.Minute, 45*time.Second
	want.DiskWarn, want.DiskCrit, want.ConnPct = 80, 92, 75
	want.AlertRepeat, want.LaggingAlert = 12*time.Hour, 15*time.Minute
	want.WeeklySummary, want.WeeklySummaryAt = true, "Fri 17:30"
	want.PanelBaseURL = "https://panel.example.com"
	want.AlertsRetentionDays, want.EventsRetentionDays = 60, 120
	want.StaleAfter = 3 * want.SummaryEvery
	if got != want {
		t.Fatalf("settings:\n got %+v\nwant %+v", got, want)
	}
	if v, _ := e.st.GetSetting(store.SettingTelegramChatID); v != chatID {
		t.Errorf("chat id = %q", v)
	}
	kinds, _ := e.st.GetSetting(store.SettingTelegramKinds)
	if !strings.HasPrefix(kinds, `{"agent_offline":false,`) || strings.ContainsAny(kinds, " \n") ||
		!strings.Contains(kinds, `"job_failed":true`) || !strings.Contains(kinds, `"master_down":true`) ||
		!strings.Contains(kinds, `"disk_warn":false`) || strings.Count(kinds, ":") != len(monitor.AllKinds()) {
		t.Errorf("kinds = %s, want a compact object of every kind", kinds)
	}
	cfg, err := e.tg.LoadConfig()
	if err != nil || !cfg.Kinds[monitor.KindReplicaStopped] || cfg.Kinds[monitor.KindAgentOffline] {
		t.Errorf("LoadConfig kinds = %v, %v", cfg.Kinds, err)
	}

	// Weekly summary off; the page shows the saved values back.
	form := validSettings()
	form.Del("weekly_summary")
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)
	if got, _ := monitor.LoadSettings(e.st); got.WeeklySummary {
		t.Error("weekly summary still on")
	}
	rec = e.do("GET", "/settings", nil, c)
	wantBody(t, rec, `name="check_every" value="30"`, `name="lagging_alert" value="900"`,
		`<option value="Fri" selected>Jumat</option>`, `name="weekly_time" value="17:30"`,
		`name="base_url" value="https://panel.example.com"`, `name="kinds" value="job_failed" checked`)
	wantNoBody(t, rec, `name="kinds" value="disk_warn" checked`, `name="weekly_summary" value="on" checked`)

	// Cross-site posts are refused.
	r := httptest.NewRequest("POST", "/settings", strings.NewReader(validSettings().Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://evil.example")
	r.AddCookie(c)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, r)
	wantCode(t, rr, http.StatusForbidden)
	if saves, _ := e.set.counts(); saves != 2 {
		t.Errorf("a cross-site post saved the settings")
	}
}

func TestTelegramTestButton(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()

	// Not set up yet.
	rec := e.do("POST", "/settings/telegram-test", noForm, c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Telegram belum diatur")

	wantCode(t, e.saveSettings(t, with(validSettings(), "token", botToken), c), http.StatusSeeOther)
	rec = e.do("POST", "/settings/telegram-test", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/settings?pesan=tes-terkirim")
	wantBody(t, e.do("GET", "/settings?pesan=tes-terkirim", nil, c), "Pesan tes terkirim")
	msgs := e.sender.messages()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], botToken+"|"+chatID+"|") {
		t.Fatalf("sent = %q, want one test message with the saved token and chat id", msgs)
	}

	// A second test within 10 s is refused.
	rec = e.do("POST", "/settings/telegram-test", noForm, c)
	wantCode(t, rec, http.StatusTooManyRequests)
	wantBody(t, rec, "tunggu 10 detik")
	wantNoBody(t, rec, botToken)
	if n := len(e.sender.messages()); n != 1 {
		t.Errorf("sent %d messages, want 1", n)
	}

	var outcomes []string
	for _, a := range auditEntries(t, e.st) {
		if a.Action == "telegram_test" {
			outcomes = append(outcomes, a.Outcome)
			wantNoSecretInDetail(t, a)
		}
	}
	if len(outcomes) != 3 || outcomes[0] != "Telegram belum diatur" || outcomes[1] != "ok" ||
		!strings.Contains(outcomes[2], "tunggu 10 detik") {
		t.Errorf("telegram_test audit outcomes = %q", outcomes)
	}
}

func TestSettingsUpdateAuditHasNoToken(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	// Only the check interval, the chat id and the token differ from the
	// defaults below; the kinds stay all on.
	form := url.Values{
		"token": {botToken}, "chat_id": {chatID}, "kinds": monitor.AllKinds(),
		"check_every": {"20"}, "summary_every": {"120"}, "lag": {"60"}, "disconnect_alert": {"180"},
		"down_after": {"30"}, "disk_warn": {"85"}, "disk_crit": {"95"}, "conn_pct": {"80"},
		"alert_repeat": {"6"}, "lagging_alert": {"300"}, "weekly_summary": {"on"},
		"weekly_day": {"Mon"}, "weekly_time": {"07:00"}, "base_url": {""},
		"alerts_retention": {"90"}, "events_retention": {"180"},
	}
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)

	var entries []store.AuditEntry
	for _, a := range auditEntries(t, e.st) {
		if a.Action == "settings_update" {
			entries = append(entries, a)
		}
	}
	if len(entries) != 1 {
		t.Fatalf("settings_update entries = %d, want 1", len(entries))
	}
	a := entries[0]
	wantNoSecretInDetail(t, a)
	for _, s := range []string{botToken, "rahasiaBot"} {
		if strings.Contains(a.DetailJSON, s) || strings.Contains(a.Outcome, s) {
			t.Errorf("audit row carries %q: %+v", s, a)
		}
	}
	// The new chat id is recorded with its value (SEC-47): a redirection
	// of the alerts can be reconstructed.
	if !strings.Contains(a.DetailJSON, `"telegram_chat_id":"`+chatID+`"`) {
		t.Errorf("detail %s does not record the new chat id", a.DetailJSON)
	}
	if a.Outcome != "ok" || a.Username != "admin" || a.IP != testRemoteIP {
		t.Errorf("audit row = %+v", a)
	}
	for _, k := range []string{store.SettingMonitorCheckEvery, store.SettingTelegramChatID, "telegram_bot"} {
		if !strings.Contains(a.DetailJSON, `"`+k+`"`) {
			t.Errorf("detail %s does not list changed key %s", a.DetailJSON, k)
		}
	}
	for _, k := range []string{store.SettingMonitorSummaryEvery, store.SettingDiskWarn, store.SettingTelegramKinds,
		store.SettingWeeklySummaryAt, store.SettingPanelBaseURL} {
		if strings.Contains(a.DetailJSON, `"`+k+`"`) {
			t.Errorf("detail %s lists unchanged key %s", a.DetailJSON, k)
		}
	}

	// A new panel base URL is recorded with its value too.
	form.Set("base_url", "https://phish.example.net")
	form.Del("token")
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)
	all := auditEntries(t, e.st)
	last := all[len(all)-1]
	for _, x := range all {
		if x.ID > last.ID {
			last = x
		}
	}
	if last.Action != "settings_update" || !strings.Contains(last.DetailJSON, `"panel_base_url":"https://phish.example.net"`) ||
		strings.Contains(last.DetailJSON, "telegram_chat_id\":") {
		t.Errorf("settings_update after a base URL change = %s", last.DetailJSON)
	}

	// The longest base URL accepted is recorded whole (M3): the tail of
	// a long host is where the links really go.
	const maxBaseURL = 200 // the longest base URL the settings accept
	label := strings.Repeat("a", 40)
	long := "https://panel-rs1.internal.lan." + strings.Repeat(label+".", 3) + strings.Repeat("b", 32) + ".evil.example/"
	if len(long) != maxBaseURL {
		t.Fatalf("test URL is %d bytes, want %d", len(long), maxBaseURL)
	}
	form.Set("base_url", long)
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)
	all = auditEntries(t, e.st)
	last = all[0]
	for _, x := range all {
		if x.ID > last.ID {
			last = x
		}
	}
	if !strings.Contains(last.DetailJSON, `"panel_base_url":"`+long+`"`) || strings.Contains(last.DetailJSON, "dipotong") {
		t.Errorf("settings_update after a %d-byte base URL = %s", len(long), last.DetailJSON)
	}
}

// lastSettingsChanges is the changes of the last settings_update entry,
// each key's value as raw JSON, and the entry.
func lastSettingsChanges(t *testing.T, e *settingsRig) (map[string]json.RawMessage, store.AuditEntry) {
	t.Helper()
	entries := auditEntries(t, e.st)
	for i := len(entries) - 1; i >= 0; i-- {
		if a := entries[i]; a.Action == "settings_update" {
			var d struct {
				Changes map[string]json.RawMessage `json:"changes"`
			}
			if err := json.Unmarshal([]byte(a.DetailJSON), &d); err != nil {
				t.Fatal(err)
			}
			return d.Changes, a
		}
	}
	t.Fatal("no settings_update entry")
	return nil, store.AuditEntry{}
}

// TestSettingsAuditOldAndNew (spec 5.1): settings_update records, beside
// the changed keys, the old and the new value of each, and nothing of
// the keys that did not change.
func TestSettingsAuditOldAndNew(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	wantCode(t, e.saveSettings(t, validSettings(), c), http.StatusSeeOther)
	form := with(validSettings(), "disk_crit", "99", "base_url", "https://panel2.example.com",
		"chat_id", "@kanal_baru", "nama_instansi", "RS Sehat")
	form["kinds"] = []string{monitor.KindReplicaStopped, monitor.KindMasterDown}
	form.Del("weekly_summary")
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)

	changes, a := lastSettingsChanges(t, e)
	want := map[string]string{
		store.SettingDiskCrit:       `{"new":99,"old":92}`,
		store.SettingPanelBaseURL:   `{"new":"https://panel2.example.com","old":"https://panel.example.com"}`,
		store.SettingTelegramChatID: `{"new":"@kanal_baru","old":"` + chatID + `"}`,
		store.SettingTelegramKinds: `{"new":["` + monitor.KindReplicaStopped + `","` + monitor.KindMasterDown + `"],"old":["` +
			monitor.KindReplicaStopped + `","` + monitor.KindMasterDown + `","` + monitor.KindJobFailed + `"]}`,
		store.SettingWeeklySummary: `{"new":false,"old":true}`,
		store.SettingNamaInstansi:  `{"new":"RS Sehat","old":""}`,
	}
	if len(changes) != len(want) {
		t.Errorf("changes = %s, want the keys of %v", a.DetailJSON, want)
	}
	for k, w := range want {
		if got := string(changes[k]); got != w {
			t.Errorf("changes[%s] = %s, want %s", k, got, w)
		}
	}
	for _, k := range []string{store.SettingMonitorCheckEvery, store.SettingDiskWarn, store.SettingWeeklySummaryAt} {
		if strings.Contains(a.DetailJSON, `"`+k+`"`) {
			t.Errorf("detail %s names unchanged key %s", a.DetailJSON, k)
		}
	}
	if !strings.Contains(a.DetailJSON, `"changed":[`) {
		t.Errorf("detail %s lost the changed list", a.DetailJSON)
	}
	// Durations in the form's units: seconds, and hours for the repeat.
	wantCode(t, e.saveSettings(t, with(form, "check_every", "45", "alert_repeat", "24"), c), http.StatusSeeOther)
	changes, _ = lastSettingsChanges(t, e)
	if string(changes[store.SettingMonitorCheckEvery]) != `{"new":45,"old":30}` ||
		string(changes[store.SettingAlertRepeatHours]) != `{"new":24,"old":12}` {
		t.Errorf("changes = %v", changes)
	}
}

// TestSettingsAuditSecretSaysOnlyChanged (spec 5.1): a new bot token is
// recorded as "diubah" only; neither the old nor the new token is ever in
// the audit log.
func TestSettingsAuditSecretSaysOnlyChanged(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	const second = "987654321:AAH-tokenBaruYangLain_12"
	wantCode(t, e.saveSettings(t, with(validSettings(), "token", botToken), c), http.StatusSeeOther)
	wantCode(t, e.saveSettings(t, with(validSettings(), "token", second), c), http.StatusSeeOther)
	changes, a := lastSettingsChanges(t, e)
	if got := string(changes["telegram_bot"]); got != `"diubah"` || len(changes) != 1 {
		t.Errorf("changes = %s, want telegram_bot \"diubah\" alone", a.DetailJSON)
	}
	for _, x := range auditEntries(t, e.st) {
		for _, tok := range []string{botToken, second, "rahasiaBot", "tokenBaru"} {
			if strings.Contains(x.DetailJSON, tok) || strings.Contains(x.Outcome, tok) {
				t.Errorf("audit row %s carries the token %q: %s", x.Action, tok, x.DetailJSON)
			}
		}
	}
}

// TestRetentionSettingsValidation (spec 5.12): the Retensi section shows
// 90 and 180 days by default, takes 1 to 3650 days and stores
// alerts_retention_days and events_retention_days.
func TestRetentionSettingsValidation(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/settings", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Retensi", `name="alerts_retention" value="90"`, `name="events_retention" value="180"`,
		"Log audit dan log pekerjaan tidak pernah dipangkas")

	for _, tc := range []struct{ field, value, msg string }{
		{"alerts_retention", "0", "Retensi peringatan tertutup harus 1 sampai 3650 hari"},
		{"alerts_retention", "3651", "Retensi peringatan tertutup harus 1 sampai 3650 hari"},
		{"alerts_retention", "abc", "Retensi peringatan tertutup harus 1 sampai 3650 hari"},
		{"events_retention", "0", "Retensi riwayat status harus 1 sampai 3650 hari"},
		{"events_retention", "3651", "Retensi riwayat status harus 1 sampai 3650 hari"},
		{"events_retention", "", "Retensi riwayat status harus 1 sampai 3650 hari"},
	} {
		rec := e.saveSettings(t, with(validSettings(), tc.field, tc.value), c)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s=%q: status %d, want 400", tc.field, tc.value, rec.Code)
			continue
		}
		if flash := between(rec.Body.String(), `role="alert"`, "</div>"); !strings.Contains(flash, tc.msg) {
			t.Errorf("%s=%q: flash %q does not mention %q", tc.field, tc.value, flash, tc.msg)
		}
	}
	if saves, _ := e.set.counts(); saves != 0 {
		t.Fatalf("refused forms saved %d times", saves)
	}

	for _, ok := range [][2]string{{"1", "3650"}, {"3650", "1"}} {
		rec := e.saveSettings(t, with(validSettings(), "alerts_retention", ok[0], "events_retention", ok[1]), c)
		wantCode(t, rec, http.StatusSeeOther)
		kv, err := e.st.GetSettings(store.SettingAlertsRetentionDays, store.SettingEventsRetentionDays)
		if err != nil || kv[store.SettingAlertsRetentionDays] != ok[0] || kv[store.SettingEventsRetentionDays] != ok[1] {
			t.Fatalf("stored retention = %v, %v; want %v", kv, err, ok)
		}
	}
	rec = e.do("GET", "/settings", nil, c)
	wantBody(t, rec, `name="alerts_retention" value="3650"`, `name="events_retention" value="1"`)
}

// TestSamplesRetentionValidation (spec 5.7): the lag samples' retention
// is shown in Retensi (7 days by default), takes 1 to 90 days only and
// is stored as samples_retention_days; a page posted without the field
// keeps the stored value.
func TestSamplesRetentionValidation(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.do("GET", "/settings", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, `name="samples_retention" value="7"`)

	for _, v := range []string{"0", "91", "abc", ""} {
		rec := e.saveSettings(t, with(validSettings(), "samples_retention", v), c)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("samples_retention=%q: status %d, want 400", v, rec.Code)
			continue
		}
		const msg = "Retensi sampel lag harus 1 sampai 90 hari"
		if flash := between(rec.Body.String(), `role="alert"`, "</div>"); !strings.Contains(flash, msg) {
			t.Errorf("samples_retention=%q: flash %q does not mention %q", v, flash, msg)
		}
	}
	if saves, _ := e.set.counts(); saves != 0 {
		t.Fatalf("refused forms saved %d times", saves)
	}

	for _, ok := range []string{"1", "90"} {
		rec := e.saveSettings(t, with(validSettings(), "samples_retention", ok), c)
		wantCode(t, rec, http.StatusSeeOther)
		if v, err := e.st.GetSetting(store.SettingSamplesRetentionDays); err != nil || v != ok {
			t.Fatalf("stored samples retention = %q, %v; want %s", v, err, ok)
		}
	}
	// validSettings has no samples_retention: the stored 90 stays.
	wantCode(t, e.saveSettings(t, validSettings(), c), http.StatusSeeOther)
	if v, _ := e.st.GetSetting(store.SettingSamplesRetentionDays); v != "90" {
		t.Fatalf("samples retention after a post without the field = %q, want 90", v)
	}
	wantBody(t, e.do("GET", "/settings", nil, c), `name="samples_retention" value="90"`)
}

// TestSettingsNoOverflowStructure (design spec 5.6, 5.8 #2): every part of
// the settings page is a card; the form's cards lay their fields out in a
// grid of 1 column (2 from md) whose cells may shrink (min-w-0), with
// full-width inputs; no fixed width wider than its container.
func TestSettingsNoOverflowStructure(t *testing.T) {
	e := settingsEnv(t)
	rec := e.do("GET", "/settings", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	body := rec.Body.String()
	content := between(body, "<main", "</main>")
	sections := regexp.MustCompile(`<section[^>]*>`).FindAllString(content, -1)
	if len(sections) < 7 {
		t.Fatalf("settings page has %d sections, want at least 7 (Telegram, Ambang dan interval, Ringkasan mingguan, Alamat dasar panel, Retensi, Tampilan, Sertifikat)", len(sections))
	}
	for _, s := range sections {
		if !regexp.MustCompile(`class="card[ "]`).MatchString(s) {
			t.Errorf("section is not a card: %s", s)
		}
	}
	for _, title := range []string{"Telegram", "Ambang dan interval", "Ringkasan mingguan", "Alamat dasar panel",
		"Retensi", "Tampilan", "Sertifikat keamanan panel"} {
		if !strings.Contains(content, "<h2>"+title+"</h2>") {
			t.Errorf("settings page lacks the card %q", title)
		}
	}
	form := between(content, `<form method="post" action="/settings"`, "</form>")
	for i, part := range strings.Split(form, "<section")[1:] {
		if !strings.Contains(part, "grid-cols-1 md:grid-cols-2") {
			t.Errorf("form card %d has no 1/2-column grid:\n%s", i+1, part)
		}
	}
	for _, fs := range regexp.MustCompile(`<fieldset[^>]*>`).FindAllString(content, -1) {
		if !strings.Contains(fs, "min-w-0") {
			t.Errorf("fieldset may not shrink below its content: %s", fs)
		}
	}
	if m := regexp.MustCompile(`[\s"](?:min-)?w-\[[^\]]*\]`).FindString(content); m != "" {
		t.Errorf("settings page has a fixed width %q", m)
	}
	if strings.Contains(content, "shadow") || strings.Contains(content, `class="input w-auto`) || strings.Contains(content, `class="select w-auto`) {
		t.Error("settings page still has a card shadow or a w-auto field")
	}
}

// TestSettingsFormRejectsCheckEveryAbove300: the check interval is 10-300 s
// (the form says so too); the summary interval keeps 10-3600.
func TestSettingsFormRejectsCheckEveryAbove300(t *testing.T) {
	e := settingsEnv(t)
	c := e.cookie()
	rec := e.saveSettings(t, with(validSettings(), "check_every", "301"), c)
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, "Interval pemeriksaan harus 10 sampai 300 detik")
	page := e.do("GET", "/settings", nil, c)
	wantBody(t, page, `name="check_every" value="15" min="10" max="300"`,
		"10–300. Seberapa sering agent memeriksa MySQL.",
		`name="summary_every" value="120" min="10" max="3600"`)
	form := with(with(validSettings(), "check_every", "300"), "summary_every", "3600")
	wantCode(t, e.saveSettings(t, form, c), http.StatusSeeOther)
}

// The two marks of the settings page (B8): who set each and when is
// stored and shown, marked=0 clears it, anything else is refused; each
// change is audited with the user's name.
func TestSettingsMarks(t *testing.T) {
	at := time.Date(2026, 11, 20, 8, 15, 0, 0, time.UTC)
	rig := settingsEnv(t, func(d *web.Deps) { d.Now = func() time.Time { return at } })
	if err := rig.st.CreateUser("budi", adminHash()); err != nil {
		t.Fatal(err)
	}
	budi := &http.Cookie{Name: auth.SecureCookieName, Value: rig.sessions.Create("budi")}
	shown := "Ditandai oleh budi pada " + at.Local().Format("02-01-2006 15:04") + "."

	rec := rig.do("GET", "/settings", nil, budi)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "<h2>Cadangan (backup) panel dan log audit</h2>", "panel.key sudah dicadangkan", "Log audit diteruskan ke server lain",
		`action="/settings/panel-key-backed-up"`, `action="/settings/audit-forwarded"`)
	if n := strings.Count(rec.Body.String(), ">Tandai sudah<"); n != 2 {
		t.Errorf("%d Tandai sudah buttons, want 2", n)
	}
	wantNoBody(t, rec, "Ditandai oleh", ">Batalkan tanda<")

	marks := []struct {
		path, action, atKey, byKey, label string
	}{
		{"/settings/panel-key-backed-up", "panel_key_marked", store.SettingPanelKeyBackedUpAt,
			store.SettingPanelKeyBackedUpBy, "panel.key sudah dicadangkan"},
		{"/settings/audit-forwarded", "audit_forward_marked", store.SettingAuditForwardedAt,
			store.SettingAuditForwardedBy, "Log audit diteruskan ke server lain"},
	}
	stored := func(m struct{ path, action, atKey, byKey, label string }) (string, string) {
		t.Helper()
		kv, err := rig.st.GetSettings(m.atKey, m.byKey)
		if err != nil {
			t.Fatal(err)
		}
		return kv[m.atKey], kv[m.byKey]
	}
	lastAudit := func() store.AuditEntry {
		entries := auditEntries(t, rig.st)
		return entries[len(entries)-1]
	}
	for i, m := range marks {
		rec := rig.do("POST", m.path, url.Values{"marked": {"1"}}, budi)
		wantCode(t, rec, http.StatusSeeOther)
		wantLocation(t, rec, "/settings?pesan=ditandai")
		if gotAt, gotBy := stored(m); gotAt != "2026-11-20T08:15:00Z" || gotBy != "budi" {
			t.Errorf("%s: stored %q by %q", m.path, gotAt, gotBy)
		}
		a := lastAudit()
		if a.Action != m.action || a.Username != "budi" || a.Outcome != "ok" || a.DetailJSON != `{"marked":true}` {
			t.Errorf("%s: audit %+v", m.path, a)
		}
		body := rig.do("GET", "/settings?pesan=ditandai", nil, rig.cookie()).Body.String()
		if n := strings.Count(body, shown); n != i+1 {
			t.Errorf("after marking %s: %q shown %d times, want %d", m.path, shown, n, i+1)
		}
		if !strings.Contains(body, "Tanda disimpan.") {
			t.Errorf("no notice after marking %s", m.path)
		}
	}
	// Each row with its own mark: Batalkan tanda on both now.
	body := rig.do("GET", "/settings", nil, budi).Body.String()
	if n := strings.Count(body, ">Batalkan tanda<"); n != 2 {
		t.Errorf("%d Batalkan tanda buttons, want 2", n)
	}

	// Anything but 0 or 1 is refused and changes nothing.
	for _, v := range []string{"", "2", "yes", " 1"} {
		rec := rig.do("POST", marks[0].path, url.Values{"marked": {v}}, budi)
		wantCode(t, rec, http.StatusBadRequest)
		if gotAt, gotBy := stored(marks[0]); gotAt == "" || gotBy != "budi" {
			t.Errorf("marked=%q changed the mark: %q by %q", v, gotAt, gotBy)
		}
		if a := lastAudit(); a.Action != marks[0].action || a.Outcome == "ok" {
			t.Errorf("marked=%q: audit %+v", v, a)
		}
	}

	// marked=0 clears both keys of that mark only.
	rec = rig.do("POST", marks[0].path, url.Values{"marked": {"0"}}, rig.cookie())
	wantCode(t, rec, http.StatusSeeOther)
	wantLocation(t, rec, "/settings?pesan=tanda-batal")
	if gotAt, gotBy := stored(marks[0]); gotAt != "" || gotBy != "" {
		t.Errorf("cleared mark stored %q by %q", gotAt, gotBy)
	}
	if gotAt, _ := stored(marks[1]); gotAt == "" {
		t.Error("clearing one mark cleared the other")
	}
	if a := lastAudit(); a.Action != marks[0].action || a.Username != "admin" || a.DetailJSON != `{"marked":false}` {
		t.Errorf("clear: audit %+v", a)
	}
	body = rig.do("GET", "/settings?pesan=tanda-batal", nil, budi).Body.String()
	if n := strings.Count(body, shown); n != 1 {
		t.Errorf("after clearing: %q shown %d times, want 1", shown, n)
	}
	if !strings.Contains(body, "Tanda dibatalkan.") {
		t.Error("no notice after clearing")
	}

	// The audit page names the actions.
	wantBody(t, rig.do("GET", "/audit", nil, budi), "Tanda cadangan panel.key", "Tanda penerusan log audit")
}

// saveSettings posts form to /settings as the session of c, with a
// telegram_settings token (with the password) as the save button's dialog
// adds when a Telegram field changed; a save that changes none leaves it
// unused.
func (e *env) saveSettings(t *testing.T, form url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return e.do("POST", "/settings", withToken(t, e, form, web.ActTelegram, "settings", 0), c)
}

// msgTelegramConfirm is T31 (spec 5.11).
const msgTelegramConfirm = "Simpan perubahan pemberitahuan Telegram? Peringatan akan dikirim ke tujuan baru, atau tidak dikirim lagi untuk jenis yang dimatikan."

// telegramBaseline is settingsEnv on a window clock whose settings were
// saved once as validSettings() with botToken (with the password).
func telegramBaseline(t *testing.T) *settingsRig {
	t.Helper()
	_, s, mod := windowDeps()
	e := settingsEnv(t, mod)
	e.sessions = s
	form := withToken(t, e.env, with(validSettings(), "token", botToken), web.ActTelegram, "settings", 0)
	wantCode(t, e.do("POST", "/settings", form, e.cookie()), http.StatusSeeOther)
	return e
}

// telegramStored is the stored chat id, kind switches and bot token.
func telegramStored(t *testing.T, e *settingsRig) string {
	t.Helper()
	kv, err := e.st.GetSettings(store.SettingTelegramChatID, store.SettingTelegramKinds)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := e.tg.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return kv[store.SettingTelegramChatID] + "|" + kv[store.SettingTelegramKinds] + "|" + cfg.Token
}

// TestTelegramChangeNeedsConfirm (spec 5.1): a save that fills in the bot
// token, changes the chat id or turns a kind that was on off is refused
// with 403 without a telegram_settings token, before anything is checked
// or stored; with a window token it is saved.
func TestTelegramChangeNeedsConfirm(t *testing.T) {
	for _, tc := range []struct {
		name string
		form url.Values
	}{
		{"token", with(validSettings(), "token", "987654321:AAH-tokenBaruYangLain_12")},
		{"chat id", with(validSettings(), "chat_id", "-1009999999999")},
		{"kind off", with(validSettings(), "kinds", monitor.KindMasterDown)},
		// Refused before the range check: the session learns nothing.
		{"chat id and a bad range", with(validSettings(), "chat_id", "@lain", "check_every", "5")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := telegramBaseline(t)
			c := e.cookie()
			before := telegramStored(t, e)
			saves, _ := e.set.counts()
			refusal := msgConfirmInvalid
			if tc.form.Get("token") != "" {
				refusal = msgTokenNotKept
			}
			for _, tok := range []string{"", "salah"} {
				form := with(tc.form)
				if tok != "" {
					form.Set("confirm_token", tok)
				}
				rec := e.do("POST", "/settings", form, c)
				wantCode(t, rec, http.StatusForbidden)
				wantBody(t, rec, refusal)
				wantNoBody(t, rec, "harus 10 sampai")
			}
			if n, _ := e.set.counts(); n != saves || telegramStored(t, e) != before {
				t.Fatalf("saved without a token: saves %d -> %d, telegram %q -> %q", saves, n, before, telegramStored(t, e))
			}
			form := with(tc.form, "confirm_token", windowToken(t, e.env, web.ActTelegram, "settings", 0, c))
			rec := e.do("POST", "/settings", form, c)
			if tc.form.Get("check_every") == "5" {
				wantCode(t, rec, http.StatusBadRequest)
				return
			}
			wantCode(t, rec, http.StatusSeeOther)
			if telegramStored(t, e) == before {
				t.Fatalf("telegram settings unchanged after a confirmed save: %q", before)
			}
		})
	}
}

// TestBaseURLChangeNeedsConfirm (WB-1): the address the alert links point
// to is a Telegram change like the chat id: a save that changes it is
// refused with 403 without a telegram_settings token and stores nothing;
// with a window token it is saved; a save that leaves it unchanged needs
// none, and the page asks the browser to confirm when it changes.
func TestBaseURLChangeNeedsConfirm(t *testing.T) {
	e := telegramBaseline(t)
	c := e.cookie()
	stored := func() string {
		v, _ := e.st.GetSetting(store.SettingPanelBaseURL)
		return v
	}
	before := stored()
	changed := with(validSettings(), "base_url", "https://panel-rs.example.net")
	for _, tok := range []string{"", "salah"} {
		f := with(changed)
		if tok != "" {
			f.Set("confirm_token", tok)
		}
		rec := e.do("POST", "/settings", f, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgConfirmInvalid)
		if got := stored(); got != before {
			t.Fatalf("base URL after a refused save = %q, want %q", got, before)
		}
	}
	wantCode(t, e.do("POST", "/settings", with(validSettings(), "lag", "120"), c), http.StatusSeeOther)
	rec := e.do("GET", "/settings", nil, c)
	wantBody(t, rec, `data-confirm-when-changed="token chat_id kinds base_url"`)
	wantCode(t, e.do("POST", "/settings", with(changed,
		"confirm_token", windowToken(t, e.env, web.ActTelegram, "settings", 0, c)), c), http.StatusSeeOther)
	if got := stored(); got != "https://panel-rs.example.net" {
		t.Fatalf("base URL after a confirmed save = %q", got)
	}
}

// TestOtherSettingsSaveNeedsNoConfirm (spec 5.1): a save that changes only
// a threshold, or only turns a kind on, needs no token; neither does the
// first save of the defaults (no chat id, every kind on).
func TestOtherSettingsSaveNeedsNoConfirm(t *testing.T) {
	fresh := settingsEnv(t)
	defaults := with(validSettings(), "chat_id", "", "base_url", "")
	defaults["kinds"] = monitor.AllKinds()
	wantCode(t, fresh.do("POST", "/settings", defaults, fresh.cookie()), http.StatusSeeOther)

	e := telegramBaseline(t)
	c := e.cookie()
	rec := e.do("POST", "/settings", with(validSettings(), "lag", "120"), c)
	wantCode(t, rec, http.StatusSeeOther)
	if set, _ := e.set.Load(); set.Lag != 120*time.Second {
		t.Fatalf("lag after a save = %s", set.Lag)
	}
	more := with(validSettings())
	more["kinds"] = append(more["kinds"], monitor.KindDiskWarn)
	wantCode(t, e.do("POST", "/settings", more, c), http.StatusSeeOther)
	if !strings.Contains(telegramStored(t, e), `"`+monitor.KindDiskWarn+`":true`) {
		t.Fatalf("telegram after turning a kind on = %q", telegramStored(t, e))
	}
}

// TestRefusedTelegramKeepsEdits: a save refused for its Telegram
// confirmation shows the form as the operator sent it (403 with the
// refusal), not the stored settings, so the edits are not lost; the bot
// token typed is never written back into the page, every value goes
// through the template's escaping, a field the post left out shows its
// stored value, and the save button then opens the dialog on every save.
func TestRefusedTelegramKeepsEdits(t *testing.T) {
	e := telegramBaseline(t)
	c := e.cookie()
	before := telegramStored(t, e)
	stored, err := e.set.Load()
	if err != nil {
		t.Fatal(err)
	}
	newToken := "987654321:AAH-tokenBaruYangLain_12"
	form := with(validSettings(), "chat_id", "-1009999999999", "lag", "120", "token", newToken,
		"nama_instansi", `RS "Uji" <b>`)
	form["kinds"] = []string{monitor.KindReplicaStopped, monitor.KindJobFailed} // master_down off
	for _, tok := range []string{"", "salah"} {
		f := with(form)
		if tok != "" {
			f.Set("confirm_token", tok)
		}
		rec := e.do("POST", "/settings", f, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgTokenNotKept,
			`name="chat_id" value="-1009999999999"`, `name="lag" value="120"`,
			`name="nama_instansi" value="RS &#34;Uji&#34; &lt;b&gt;"`,
			`name="kinds" value="`+monitor.KindJobFailed+`" checked`,
			`name="samples_retention" value="`+strconv.Itoa(stored.SamplesRetentionDays)+`"`)
		wantNoBody(t, rec, `name="kinds" value="`+monitor.KindMasterDown+`" checked`, newToken, "tokenBaru",
			botToken, `RS "Uji" <b>`, "data-confirm-when-changed")
		if strings.Contains(between(rec.Body.String(), `name="token"`, ">"), "value=") {
			t.Errorf("token field has a value: %s", between(rec.Body.String(), `name="token"`, ">"))
		}
	}
	if telegramStored(t, e) != before {
		t.Fatalf("telegram settings changed by a refused save: %q -> %q", before, telegramStored(t, e))
	}
	if set, _ := e.set.Load(); set.Lag != stored.Lag {
		t.Fatalf("lag changed by a refused save: %s -> %s", stored.Lag, set.Lag)
	}
}

// msgTokenNotKept is P88 (not in the spec): the refusal of a Telegram
// confirmation for a post that carried a bot token. The page keeps the
// other edits but never the token, so it says the token was not kept.
const msgTokenNotKept = "Konfirmasi tidak berlaku. " + msgTokenDropped

// msgTokenDropped is P119 (not in the spec), P88 after its first
// sentence: it ends any other refusal of a save that carried a bot token
// (a field refused, or the token itself refused).
const msgTokenDropped = "Token bot yang Anda ketik tidak disimpan dan tidak ditampilkan lagi: ketik ulang token itu, " +
	"lalu tekan Simpan pengaturan. Bila kolom token dibiarkan kosong, token bot tidak berubah."

// TestRefusedFieldSaysTokenDropped (final review web I1): a save that
// passed its Telegram confirmation, carrying a new bot token and a new
// chat id, but refused (400) for another field, says that the token was
// not kept (P119 after the field's message); nothing Telegram is stored,
// the token never shows. The same for a token the store refuses.
func TestRefusedFieldSaysTokenDropped(t *testing.T) {
	e := telegramBaseline(t)
	c := e.cookie()
	before := telegramStored(t, e)
	newToken := "987654321:AAH-tokenBaruYangLain_12"
	for _, tc := range []struct {
		name, token, field, value, msg string
	}{
		{"a field refused", newToken, "check_every", "5", "Interval pemeriksaan harus 10 sampai 300 detik."},
		{"the token refused", "bukan token", "lag", "120",
			"token bot tidak valid: bentuknya angka, titik dua, lalu kode dari BotFather."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := with(validSettings(), "token", tc.token, "chat_id", "-1009999999999", tc.field, tc.value)
			f.Set("confirm_token", windowToken(t, e.env, web.ActTelegram, "settings", 0, c))
			rec := e.do("POST", "/settings", f, c)
			wantCode(t, rec, http.StatusBadRequest)
			wantBody(t, rec, template.HTMLEscapeString(tc.msg+" "+msgTokenDropped))
			wantNoBody(t, rec, newToken, "tokenBaru", botToken, "rahasiaBot", "Konfirmasi tidak berlaku")
			if got := telegramStored(t, e); got != before {
				t.Fatalf("telegram settings changed by a refused save: %q -> %q", before, got)
			}
		})
	}
}

// TestRefusedTokenOnlySaysTokenDropped (R98): a refused save whose only
// Telegram change is a newly typed bot token keeps the other edits, never
// writes the token into the page, and says (P82) that the token was not
// kept, instead of promising a confirmation the next save would not ask
// for. Saving again without the token keeps the old one, as P82 says;
// with the token typed again the save is a Telegram change and needs its
// confirmation.
func TestRefusedTokenOnlySaysTokenDropped(t *testing.T) {
	e := telegramBaseline(t)
	c := e.cookie()
	newToken := "987654321:AAH-tokenBaruYangLain_12"
	form := with(validSettings(), "token", newToken, "lag", "120")
	for _, tok := range []string{"", "salah"} {
		f := with(form)
		if tok != "" {
			f.Set("confirm_token", tok)
		}
		rec := e.do("POST", "/settings", f, c)
		wantCode(t, rec, http.StatusForbidden)
		wantBody(t, rec, msgTokenNotKept, `name="lag" value="120"`,
			// The browser asks again once the token is typed again.
			`data-confirm-when-changed="token chat_id kinds base_url"`)
		wantNoBody(t, rec, newToken, "tokenBaru", botToken, "rahasiaBot", "ulangi konfirmasi")
		if strings.Contains(between(rec.Body.String(), `name="token"`, ">"), "value=") {
			t.Errorf("token field has a value: %s", between(rec.Body.String(), `name="token"`, ">"))
		}
	}

	// Saved again as shown (the token field empty): the old token stays,
	// as P82 said, and the other edits are stored.
	rec := e.do("POST", "/settings", with(validSettings(), "lag", "120"), c)
	wantCode(t, rec, http.StatusSeeOther)
	if cfg, _ := e.tg.LoadConfig(); cfg.Token != botToken {
		t.Fatalf("token after the save without it = %q, want the old one", cfg.Token)
	}
	if set, _ := e.set.Load(); set.Lag != 120*time.Second {
		t.Fatalf("lag after the save = %s, want 120s", set.Lag)
	}

	// The token typed again needs the Telegram confirmation, as any
	// Telegram change does.
	rec = e.do("POST", "/settings", with(validSettings(), "lag", "120", "token", newToken), c)
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgTokenNotKept)
	f := with(validSettings(), "lag", "120", "token", newToken,
		"confirm_token", windowToken(t, e.env, web.ActTelegram, "settings", 0, c))
	wantCode(t, e.do("POST", "/settings", f, c), http.StatusSeeOther)
	if cfg, _ := e.tg.LoadConfig(); cfg.Token != newToken {
		t.Fatalf("token after the confirmed save = %q, want the new one", cfg.Token)
	}
}

// TestRefusedWithoutTokenNoP82: a refused Telegram save that carried no
// bot token keeps the plain refusal; P82 does not appear.
func TestRefusedWithoutTokenNoP82(t *testing.T) {
	e := telegramBaseline(t)
	rec := e.do("POST", "/settings", with(validSettings(), "chat_id", "-1009999999999"), e.cookie())
	wantCode(t, rec, http.StatusForbidden)
	wantBody(t, rec, msgConfirmInvalid, `name="chat_id" value="-1009999999999"`)
	wantNoBody(t, rec, "Token bot yang Anda ketik")
}
