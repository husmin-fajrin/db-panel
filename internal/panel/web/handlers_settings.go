package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/notify"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// auditSettings is the audit target kind of the settings page's actions;
// their target id is 0.
const auditSettings = "settings"

// auditTelegramBot names a newly saved bot token among the changed keys of
// settings_update, so the entry says that it changed without the value
// (auditSecretChanged in changes; the other keys are recorded with their
// old and new values).
const auditTelegramBot = "telegram_bot"

const (
	msgTelegramUnreadable = "Pengaturan Telegram tersimpan tidak bisa dibaca; simpan ulang token bot dan chat id. " +
		"Lihat log panel untuk detailnya."
	maxBaseURL = 200
	// maxInstansi is the longest nama_instansi, in characters.
	maxInstansi = 60
)

type weekDay struct{ Value, Label string }

// weekDays are the days the weekly summary can go out, as the setting
// stores them ("Mon 07:00") with their names.
var weekDays = []weekDay{
	{"Mon", "Senin"}, {"Tue", "Selasa"}, {"Wed", "Rabu"}, {"Thu", "Kamis"},
	{"Fri", "Jumat"}, {"Sat", "Sabtu"}, {"Sun", "Minggu"},
}

var (
	weeklyTimeRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	// chatIDRe: a numeric chat id (groups and channels are negative) or a
	// public channel's @name.
	chatIDRe = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)
)

// settingsForm is the settings page's form as posted (or as filled from
// the stored settings); validate turns it into settings. The bot token is
// never part of it: its field is always shown empty.
type settingsForm struct {
	ChatID string
	Kinds  map[string]bool // alert kind -> sent to Telegram

	// Seconds, except AlertRepeat (hours) and the percentages.
	CheckEvery, SummaryEvery, Lag, DisconnectAlert, DownAfter, LaggingAlert string
	DiskWarn, DiskCrit, ConnPct, AlertRepeat                                string

	Weekly                bool
	WeeklyDay, WeeklyTime string
	BaseURL               string

	// Days. A post without samples_retention (a page from before it
	// existed) keeps the stored value: keepSamples.
	AlertsRetention, EventsRetention, SamplesRetention string
	keepSamples                                        bool

	// Tampilan: nama_instansi and tema_bawaan. A post without the field
	// (a page from before they existed) keeps the stored value:
	// keepInstansi, keepTema.
	Instansi, TemaBawaan   string
	keepInstansi, keepTema bool
}

// readSettingsForm reads the posted form.
func readSettingsForm(r *http.Request) settingsForm {
	v := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	f := settingsForm{
		ChatID: v("chat_id"), Kinds: make(map[string]bool),
		CheckEvery: v("check_every"), SummaryEvery: v("summary_every"), Lag: v("lag"),
		DisconnectAlert: v("disconnect_alert"), DownAfter: v("down_after"), LaggingAlert: v("lagging_alert"),
		DiskWarn: v("disk_warn"), DiskCrit: v("disk_crit"), ConnPct: v("conn_pct"), AlertRepeat: v("alert_repeat"),
		Weekly: r.PostFormValue("weekly_summary") == "on", WeeklyDay: v("weekly_day"), WeeklyTime: v("weekly_time"),
		BaseURL:         v("base_url"),
		AlertsRetention: v("alerts_retention"), EventsRetention: v("events_retention"),
	}
	_, hasSamples := r.PostForm["samples_retention"]
	f.SamplesRetention, f.keepSamples = v("samples_retention"), !hasSamples
	_, hasInstansi := r.PostForm["nama_instansi"]
	_, hasTema := r.PostForm["tema_bawaan"]
	f.Instansi, f.keepInstansi = v("nama_instansi"), !hasInstansi
	f.TemaBawaan, f.keepTema = v("tema_bawaan"), !hasTema
	posted := r.PostForm["kinds"]
	for _, k := range monitor.AllKinds() {
		f.Kinds[k] = slices.Contains(posted, k)
	}
	return f
}

// formFromSettings fills the form from the stored settings.
func formFromSettings(set monitor.Settings, chatID string, kinds map[string]bool, lk look) settingsForm {
	sec := func(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
	day, at, _ := strings.Cut(set.WeeklySummaryAt, " ")
	f := settingsForm{
		ChatID: chatID, Kinds: make(map[string]bool),
		CheckEvery: sec(set.CheckEvery), SummaryEvery: sec(set.SummaryEvery), Lag: sec(set.Lag),
		DisconnectAlert: sec(set.DisconnectAlert), DownAfter: sec(set.DownAfter), LaggingAlert: sec(set.LaggingAlert),
		DiskWarn: strconv.Itoa(set.DiskWarn), DiskCrit: strconv.Itoa(set.DiskCrit), ConnPct: strconv.Itoa(set.ConnPct),
		AlertRepeat: strconv.FormatInt(int64(set.AlertRepeat/time.Hour), 10),
		Weekly:      set.WeeklySummary, WeeklyDay: day, WeeklyTime: at,
		BaseURL:         set.PanelBaseURL,
		AlertsRetention: strconv.Itoa(set.AlertsRetentionDays), EventsRetention: strconv.Itoa(set.EventsRetentionDays),
		SamplesRetention: strconv.Itoa(set.SamplesRetentionDays),
		Instansi:         lk.Instansi, TemaBawaan: lk.Tema,
	}
	for _, k := range monitor.AllKinds() {
		on, ok := kinds[k]
		f.Kinds[k] = !ok || on // a kind not listed is on
	}
	return f
}

// validate checks every field's range and returns base with the form's
// values, or the first problem in words for the user ("" when none).
func (f settingsForm) validate(base monitor.Settings) (monitor.Settings, string) {
	set := base
	msg := ""
	num := func(raw string, lo, hi int, name, unit string) int {
		v, err := strconv.Atoi(raw)
		if msg == "" && (err != nil || v < lo || v > hi) {
			msg = fmt.Sprintf("%s harus %d sampai %d %s.", name, lo, hi, unit)
		}
		return v
	}
	secs := func(raw string, lo, hi int, name string) time.Duration {
		return time.Duration(num(raw, lo, hi, name, "detik")) * time.Second
	}
	set.CheckEvery = secs(f.CheckEvery, 10, 300, "Interval pemeriksaan")
	set.SummaryEvery = secs(f.SummaryEvery, 10, 3600, "Interval ringkasan")
	if msg == "" && set.SummaryEvery < set.CheckEvery {
		msg = "Interval ringkasan tidak boleh lebih kecil dari interval pemeriksaan."
	}
	// The agent accepts a lag threshold of 10 to 3600 s only.
	set.Lag = secs(f.Lag, 10, 3600, "Ambang ketinggalan")
	set.DisconnectAlert = secs(f.DisconnectAlert, 60, 86400, "Batas terputus")
	set.DownAfter = secs(f.DownAfter, 10, 600, "Batas diduga tumbang")
	set.DiskWarn = num(f.DiskWarn, 50, 98, "Ambang disk peringatan", "persen")
	set.DiskCrit = num(f.DiskCrit, 51, 99, "Ambang disk kritis", "persen")
	if msg == "" && set.DiskWarn >= set.DiskCrit {
		msg = "Ambang disk peringatan harus lebih kecil dari ambang disk kritis."
	}
	set.ConnPct = num(f.ConnPct, 50, 99, "Ambang koneksi", "persen dari max_connections")
	set.AlertRepeat = time.Duration(num(f.AlertRepeat, 1, 168, "Pengulangan peringatan", "jam")) * time.Hour
	set.LaggingAlert = secs(f.LaggingAlert, 60, 86400, "Batas peringatan ketinggalan")
	set.AlertsRetentionDays = num(f.AlertsRetention, monitor.MinRetentionDays, monitor.MaxRetentionDays,
		"Retensi peringatan tertutup", "hari")
	set.EventsRetentionDays = num(f.EventsRetention, monitor.MinRetentionDays, monitor.MaxRetentionDays,
		"Retensi riwayat status", "hari")
	// Its own range, not the 1–3650 above (spec 5.7).
	set.SamplesRetentionDays = num(f.SamplesRetention, monitor.MinSamplesRetentionDays,
		monitor.MaxSamplesRetentionDays, "Retensi sampel lag", "hari")
	switch {
	case msg != "":
	case !slices.ContainsFunc(weekDays, func(d weekDay) bool { return d.Value == f.WeeklyDay }):
		msg = "Hari ringkasan mingguan tidak dikenal."
	case !weeklyTimeRe.MatchString(f.WeeklyTime):
		msg = "Jam ringkasan mingguan harus berbentuk JJ:MM, misalnya 07:00."
	case !validBaseURL(f.BaseURL):
		msg = "Alamat dasar panel harus alamat lengkap yang diawali http:// atau https:// " +
			"(tanpa nama pengguna dan sandi), atau dikosongkan."
	case f.ChatID != "" && !chatIDRe.MatchString(f.ChatID):
		msg = "Chat id harus angka (grup dan kanal diawali tanda minus) atau @nama kanal."
	case utf8.RuneCountInString(f.Instansi) > maxInstansi:
		msg = fmt.Sprintf("Nama instansi paling panjang %d karakter.", maxInstansi)
	case !plainText(f.Instansi):
		msg = "Nama instansi tidak boleh memuat karakter kendali atau karakter tak terlihat."
	case !validTema(f.TemaBawaan):
		msg = "Tema bawaan tidak dikenal."
	}
	if msg != "" {
		return base, msg
	}
	set.WeeklySummary = f.Weekly
	set.WeeklySummaryAt = f.WeeklyDay + " " + f.WeeklyTime
	set.PanelBaseURL = f.BaseURL
	set.StaleAfter = 3 * set.SummaryEvery // as monitor.LoadSettings derives it
	return set, ""
}

// validBaseURL: empty, or an absolute http(s) URL without credentials,
// query or fragment.
func validBaseURL(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > maxBaseURL {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// plainText reports whether s is valid UTF-8 without control characters
// or invisible format characters (Cf: bidi overrides such as U+202E,
// zero-width spaces), which could disguise the name in the sidebar.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// look is the stored Tampilan settings; Tema is temaSistem when unset or
// unknown.
type look struct{ Instansi, Tema string }

// storedLook reads nama_instansi and tema_bawaan.
func (a *app) storedLook() (look, error) {
	kv, err := a.Store.GetSettings(store.SettingNamaInstansi, store.SettingTemaBawaan)
	if err != nil {
		return look{}, err
	}
	lk := look{Instansi: kv[store.SettingNamaInstansi], Tema: kv[store.SettingTemaBawaan]}
	if !validTema(lk.Tema) {
		lk.Tema = temaSistem
	}
	return lk, nil
}

// kindsJSON is the telegram_kinds_json setting: every kind with its switch,
// as a compact object.
func (f settingsForm) kindsJSON() string {
	raw, _ := json.Marshal(f.Kinds) // map keys come out sorted
	return string(raw)
}

type kindOption struct {
	Kind, Label string
	On          bool
}

type settingsPage struct {
	Page
	// Marks are the two marks (B8): panel.key backed up, audit log
	// forwarded.
	Marks      []markRow
	Form       settingsForm
	TokenSaved bool
	PublicURL  string
	Kinds      []kindOption
	Days       []weekDay
	// PlainBaseURL: the address for links starts with http://; the page
	// offers to change it to https://.
	PlainBaseURL bool
	Cert         CertInfo
	ExtraNames   string // https_extra_names, as stored
	// TelegramConfirm is T31, the text of the save button's light
	// confirmation. TelegramChanged: the form's Telegram fields already
	// differ from the stored ones (a form shown again after a refusal),
	// so the dialog opens on every save, not only after a field changes.
	TelegramConfirm string
	TelegramChanged bool
}

func (a *app) renderSettings(w http.ResponseWriter, r *http.Request, status int, f settingsForm, tokenSaved bool, flash string) {
	p := settingsPage{Page: a.page(r), Form: f, TokenSaved: tokenSaved, PublicURL: a.PublicURL(), Days: weekDays,
		PlainBaseURL: plainBaseURL(f.BaseURL), Cert: a.CertInfo()}
	extra, err := a.Store.GetSetting(store.SettingHTTPSExtraNames)
	if err != nil {
		a.Logger.Warn("read extra certificate names", "err", err)
	}
	p.ExtraNames = strings.ReplaceAll(extra, ",", ", ")
	// The page still renders without them.
	if panelKey, auditForward, err := a.storedMarks(); err != nil {
		a.Logger.Warn("read settings marks", "err", err)
	} else {
		p.Marks = []markRow{
			{Label: "panel.key sudah dicadangkan", Action: "panel-key-backed-up", Mark: panelKey},
			{Label: "Log audit diteruskan ke server lain", Action: "audit-forwarded", Mark: auditForward},
		}
	}
	p.TelegramConfirm = msgTelegramConfirm
	if chat, kinds, err := a.storedTelegram(); err != nil {
		a.Logger.Warn("load telegram settings", "err", err)
		p.TelegramChanged = true
	} else {
		base, _ := a.Store.GetSetting(store.SettingPanelBaseURL)
		p.TelegramChanged = telegramChange(f, "", chat, base, kinds)
	}
	p.Flash = flash
	p.Notice = notices[r.URL.Query().Get("pesan")]
	for _, k := range monitor.AllKinds() {
		p.Kinds = append(p.Kinds, kindOption{Kind: k, Label: alertKindLabel(k), On: f.Kinds[k]})
	}
	a.render.renderStatus(w, status, "settings", p)
}

// storedTelegram reads the chat id and the kind switches as stored.
func (a *app) storedTelegram() (chatID string, kinds map[string]bool, err error) {
	kv, err := a.Store.GetSettings(store.SettingTelegramChatID, store.SettingTelegramKinds)
	if err != nil {
		return "", nil, err
	}
	if raw := kv[store.SettingTelegramKinds]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &kinds); err != nil {
			// The form shows every kind on; saving it rewrites the setting.
			a.Logger.Warn("stored telegram kinds unreadable", "err", err)
			kinds = nil
		}
	}
	return kv[store.SettingTelegramChatID], kinds, nil
}

// tokenSaved reports whether a bot token is stored; a stored token that
// cannot be opened is an error worded for the user.
func (a *app) tokenSaved() (bool, string) {
	cfg, err := a.Telegram.LoadConfig()
	if err != nil {
		a.Logger.Warn("load telegram settings", "err", err)
		return false, msgTelegramUnreadable
	}
	return cfg.Token != "", ""
}

// renderStoredSettings shows the settings page filled from the stored
// settings; flash, when set, wins over a problem reading them.
func (a *app) renderStoredSettings(w http.ResponseWriter, r *http.Request, status int, flash string) {
	set, err := a.Settings.Load()
	if err != nil {
		a.internalError(w, "load settings", err)
		return
	}
	chatID, kinds, err := a.storedTelegram()
	if err != nil {
		a.internalError(w, "load telegram settings", err)
		return
	}
	lk, err := a.storedLook()
	if err != nil {
		a.internalError(w, "load look settings", err)
		return
	}
	saved, problem := a.tokenSaved()
	if flash == "" {
		flash = problem
	}
	// An empty base URL stays empty (messages then carry no links); the
	// public URL is only the field's placeholder, so clearing it sticks.
	f := formFromSettings(set, chatID, kinds, lk)
	a.renderSettings(w, r, status, f, saved, flash)
}

func (a *app) showSettings(w http.ResponseWriter, r *http.Request) {
	a.renderStoredSettings(w, r, http.StatusOK, "")
}

// msgTelegramConfirm is T31 (spec 5.11), the dialog of a save that
// changes the Telegram notifications.
const msgTelegramConfirm = "Simpan perubahan pemberitahuan Telegram? Peringatan akan dikirim ke tujuan baru, atau tidak dikirim lagi untuk jenis yang dimatikan."

// msgTokenNotKept is P88 (not in the spec): the refusal of a Telegram
// confirmation for a post that carried a bot token. The page shows the
// other fields as sent but never the token, so the operator must type it
// again; left empty, the next save keeps the stored token (or none).
const msgTokenNotKept = "Konfirmasi tidak berlaku. " + msgTokenDropped

// msgTokenDropped is P119 (not in the spec), P88 after its first
// sentence: it ends any other refusal (400) of a save that carried a bot
// token, a field refused or the token itself (final review web I1).
const msgTokenDropped = "Token bot yang Anda ketik tidak disimpan dan tidak ditampilkan lagi: ketik ulang token itu, " +
	"lalu tekan Simpan pengaturan. Bila kolom token dibiarkan kosong, token bot tidak berubah."

// telegramChange reports whether a save of f with the bot token field
// token changes where alerts go or silences some (spec 5.1): a bot token
// filled in, a chat id other than chat, a base URL of the alert links
// other than base (WB-1: every alert links to it), or a kind on in kinds
// (as stored: a kind not listed is on) turned off. Turning a kind on is
// not one.
func telegramChange(f settingsForm, token, chat, base string, kinds map[string]bool) bool {
	if token != "" || f.ChatID != chat || f.BaseURL != base {
		return true
	}
	for _, k := range monitor.AllKinds() {
		if on, ok := kinds[k]; (!ok || on) && !f.Kinds[k] {
			return true
		}
	}
	return false
}

// saveSettings stores the settings form. A save that changes the
// Telegram notifications (telegramChange) needs a light confirmation
// (ActTelegram, spec 5.1) before any other check (refused, the form as
// sent is shown again); the browser asks for it
// only when a Telegram field changed (data-confirm-when-changed), the
// panel whatever the browser did. Other saves need none.
func (a *app) saveSettings(w http.ResponseWriter, r *http.Request) {
	f := readSettingsForm(r)
	token := strings.TrimSpace(r.PostFormValue("token"))
	prevChat, prevKinds, err := a.storedTelegram()
	if err != nil {
		a.internalError(w, "load telegram settings", err)
		return
	}
	prev, err := a.Settings.Load()
	if err != nil {
		a.internalError(w, "load settings", err)
		return
	}
	prevLook, err := a.storedLook()
	if err != nil {
		a.internalError(w, "load look settings", err)
		return
	}
	if f.keepSamples {
		f.SamplesRetention = strconv.Itoa(prev.SamplesRetentionDays)
	}
	if f.keepInstansi {
		f.Instansi = prevLook.Instansi
	}
	if f.keepTema {
		f.TemaBawaan = prevLook.Tema
	}
	// A refused confirmation shows the form as it was sent, so the
	// operator's edits are not lost; the bot token typed is not in it
	// (settingsForm never holds it), and the template escapes the rest.
	// A post that carried a token says so (P88): the next save without
	// it keeps the stored token and, when the token was the only
	// Telegram change, asks no confirmation.
	if telegramChange(f, token, prevChat, prev.PanelBaseURL, prevKinds) &&
		!a.consumeConfirmOr(w, r, r.PostFormValue("confirm_token"), ActTelegram, auditSettings, 0, true, func() {
			saved, _ := a.tokenSaved()
			msg := msgConfirmInvalid
			if token != "" {
				msg = msgTokenNotKept
			}
			a.renderSettings(w, r, http.StatusForbidden, f, saved, msg)
		}) {
		return
	}
	// A refusal of a post that carried a token says the token was not
	// kept (P119): the page never shows it again, and the next save with
	// the field empty keeps the stored token.
	refuse := func(msg string) {
		a.audit(r, "settings_update", auditSettings, 0, nil, msg)
		saved, _ := a.tokenSaved()
		if token != "" {
			if !strings.HasSuffix(msg, ".") {
				msg += "."
			}
			msg += " " + msgTokenDropped
		}
		a.renderSettings(w, r, http.StatusBadRequest, f, saved, msg)
	}
	set, msg := f.validate(prev)
	if msg != "" {
		refuse(msg)
		return
	}
	if token != "" {
		// First, so a refused token leaves every setting as it was. The
		// error never holds the token.
		if err := a.Telegram.SaveToken(token); err != nil {
			a.Logger.Warn("save telegram token refused", "err", err)
			refuse(err.Error())
			return
		}
	}
	err = a.Settings.Save(set)
	if err == nil {
		err = errors.Join(
			a.Store.SetSetting(store.SettingTelegramChatID, f.ChatID),
			a.Store.SetSetting(store.SettingTelegramKinds, f.kindsJSON()),
			a.Store.SetSetting(store.SettingNamaInstansi, f.Instansi),
			a.Store.SetSetting(store.SettingTemaBawaan, f.TemaBawaan),
		)
	}
	if err != nil {
		a.audit(r, "settings_update", auditSettings, 0, nil, err.Error())
		a.internalError(w, "save settings", err)
		return
	}
	a.Settings.Reconfigure()

	diffs := settingChanges(prev, set)
	if f.ChatID != prevChat {
		diffs = append(diffs, settingChange{store.SettingTelegramChatID, prevChat, f.ChatID})
	}
	if !sameKinds(prevKinds, f.Kinds) {
		diffs = append(diffs, settingChange{store.SettingTelegramKinds, kindsOn(prevKinds, true), kindsOn(f.Kinds, false)})
	}
	if f.Instansi != prevLook.Instansi {
		diffs = append(diffs, settingChange{store.SettingNamaInstansi, prevLook.Instansi, f.Instansi})
	}
	if f.TemaBawaan != prevLook.Tema {
		diffs = append(diffs, settingChange{store.SettingTemaBawaan, prevLook.Tema, f.TemaBawaan})
	}
	changed := make([]string, 0, len(diffs)+1)
	changes := make(map[string]any, len(diffs)+1)
	for _, d := range diffs {
		changed = append(changed, d.key)
		changes[d.key] = auditChange(d.before, d.after)
	}
	if token != "" {
		// A secret: that it changed, never its value, old or new.
		changed = append(changed, auditTelegramBot)
		changes[auditTelegramBot] = auditSecretChanged
	}
	// The old and new value of each changed key (spec 5.1); the new values
	// of the keys that redirect messages or their links stay at the top as
	// before (SEC-47). The token never is recorded.
	detail := map[string]any{"changed": changed, "changes": changes}
	if f.ChatID != prevChat {
		detail[store.SettingTelegramChatID] = f.ChatID
	}
	if prev.PanelBaseURL != set.PanelBaseURL {
		detail[store.SettingPanelBaseURL] = set.PanelBaseURL
	}
	a.audit(r, "settings_update", auditSettings, 0, detail, auditOK)
	a.Logger.Info("settings saved", "changed", changed, "by", auth.UsernameFrom(r.Context()))
	http.Redirect(w, r, "/settings?pesan=pengaturan", http.StatusSeeOther)
}

// sameKinds reports whether the stored kind switches prev (a kind not
// listed is on) equal cur.
func sameKinds(prev, cur map[string]bool) bool {
	for _, k := range monitor.AllKinds() {
		on, ok := prev[k]
		if (!ok || on) != cur[k] {
			return false
		}
	}
	return true
}

// auditSecretChanged is what settings_update records of a secret that
// changed (the bot token): never its value.
const auditSecretChanged = "diubah"

// settingChange is one setting key whose value changed, with the old and
// the new value as the form shows them (seconds, hours, percentages).
type settingChange struct {
	key           string
	before, after any
}

// auditChange is a changed key's entry in settings_update's changes.
func auditChange(before, after any) map[string]any {
	return map[string]any{"old": before, "new": after}
}

// kindsOn lists the kinds switched on in kinds, in monitor.AllKinds'
// order; with unlistedOn a kind not in kinds counts as on (as stored).
// Never nil.
func kindsOn(kinds map[string]bool, unlistedOn bool) []string {
	out := []string{}
	for _, k := range monitor.AllKinds() {
		if on, ok := kinds[k]; on || (!ok && unlistedOn) {
			out = append(out, k)
		}
	}
	return out
}

// settingChanges lists the setting keys whose value differs between prev
// and cur, with both values in the form's units; never nil.
func settingChanges(prev, cur monitor.Settings) []settingChange {
	sec := func(d time.Duration) int64 { return int64(d / time.Second) }
	out := []settingChange{}
	for _, c := range []settingChange{
		{store.SettingMonitorCheckEvery, sec(prev.CheckEvery), sec(cur.CheckEvery)},
		{store.SettingMonitorSummaryEvery, sec(prev.SummaryEvery), sec(cur.SummaryEvery)},
		{store.SettingLagThreshold, sec(prev.Lag), sec(cur.Lag)},
		{store.SettingDisconnectAlert, sec(prev.DisconnectAlert), sec(cur.DisconnectAlert)},
		{store.SettingDownAfter, sec(prev.DownAfter), sec(cur.DownAfter)},
		{store.SettingDiskWarn, prev.DiskWarn, cur.DiskWarn},
		{store.SettingDiskCrit, prev.DiskCrit, cur.DiskCrit},
		{store.SettingConnPct, prev.ConnPct, cur.ConnPct},
		{store.SettingAlertRepeatHours, int64(prev.AlertRepeat / time.Hour), int64(cur.AlertRepeat / time.Hour)},
		{store.SettingLaggingAlert, sec(prev.LaggingAlert), sec(cur.LaggingAlert)},
		{store.SettingWeeklySummary, prev.WeeklySummary, cur.WeeklySummary},
		{store.SettingWeeklySummaryAt, prev.WeeklySummaryAt, cur.WeeklySummaryAt},
		{store.SettingPanelBaseURL, prev.PanelBaseURL, cur.PanelBaseURL},
		{store.SettingAlertsRetentionDays, prev.AlertsRetentionDays, cur.AlertsRetentionDays},
		{store.SettingEventsRetentionDays, prev.EventsRetentionDays, cur.EventsRetentionDays},
		{store.SettingSamplesRetentionDays, prev.SamplesRetentionDays, cur.SamplesRetentionDays},
	} {
		if c.before != c.after {
			out = append(out, c)
		}
	}
	return out
}

// testTelegram sends a test message with the saved settings (at most one
// per 10 s, enforced by the notifier).
func (a *app) testTelegram(w http.ResponseWriter, r *http.Request) {
	err := a.Telegram.SendTest(r.Context())
	a.audit(r, "telegram_test", auditSettings, 0, nil, a.outcomeOf(err))
	if err != nil {
		// The notifier's errors never hold the bot token.
		a.Logger.Warn("telegram test failed", "err", err)
		status := http.StatusBadRequest
		if errors.Is(err, notify.ErrTestTooSoon) {
			status = http.StatusTooManyRequests
		}
		a.renderStoredSettings(w, r, status, "Pesan tes tidak terkirim: "+err.Error())
		return
	}
	http.Redirect(w, r, "/settings?pesan=tes-terkirim", http.StatusSeeOther)
}

// settingsMark is one mark of the settings page (B8): set when an operator
// marked it, by whom and when.
type settingsMark struct {
	Marked bool
	By     string
	At     time.Time // zero when the stored time cannot be read
}

// markRow is one mark's row on the settings page: its label, the form's
// action and the mark as stored.
type markRow struct {
	// Action is the mark's path under /settings/; the template writes the
	// fixed prefix so the form's target is visibly the panel's own.
	Label, Action string
	Mark          settingsMark
}

// markKeys are the two setting keys of a mark: when (RFC 3339, UTC; empty
// when not marked) and by whom.
type markKeys struct{ at, by string }

var (
	panelKeyMarkKeys     = markKeys{store.SettingPanelKeyBackedUpAt, store.SettingPanelKeyBackedUpBy}
	auditForwardMarkKeys = markKeys{store.SettingAuditForwardedAt, store.SettingAuditForwardedBy}
)

// storedMarks reads the two marks.
func (a *app) storedMarks() (panelKey, auditForward settingsMark, err error) {
	kv, err := a.Store.GetSettings(panelKeyMarkKeys.at, panelKeyMarkKeys.by, auditForwardMarkKeys.at, auditForwardMarkKeys.by)
	if err != nil {
		return settingsMark{}, settingsMark{}, err
	}
	read := func(k markKeys) settingsMark {
		raw := kv[k.at]
		if raw == "" {
			return settingsMark{}
		}
		m := settingsMark{Marked: true, By: kv[k.by]}
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			m.At = at
		} else {
			a.Logger.Warn("stored mark time unreadable", "key", k.at, "err", err)
		}
		return m
	}
	return read(panelKeyMarkKeys), read(auditForwardMarkKeys), nil
}

func (a *app) markPanelKeyBackedUp(w http.ResponseWriter, r *http.Request) {
	a.setMark(w, r, "panel_key_marked", panelKeyMarkKeys)
}

func (a *app) markAuditForwarded(w http.ResponseWriter, r *http.Request) {
	a.setMark(w, r, "audit_forward_marked", auditForwardMarkKeys)
}

// msgBadRequest answers a form no page of the panel posts.
const msgBadRequest = "permintaan tidak valid"

// setMark sets (marked=1: the logged-in user, now) or clears (marked=0)
// one mark of the settings page; any other value is refused.
func (a *app) setMark(w http.ResponseWriter, r *http.Request, action string, k markKeys) {
	var marked bool
	switch r.PostFormValue("marked") {
	case "1":
		marked = true
	case "0":
	default:
		a.audit(r, action, auditSettings, 0, nil, msgBadRequest)
		http.Error(w, msgBadRequest, http.StatusBadRequest)
		return
	}
	at, by := "", ""
	if marked {
		at, by = a.Now().UTC().Format(time.RFC3339), auth.UsernameFrom(r.Context())
	}
	// The time says whether it is marked: written last when marking,
	// first when clearing.
	writes := [2][2]string{{k.by, by}, {k.at, at}}
	if !marked {
		writes[0], writes[1] = writes[1], writes[0]
	}
	var err error
	for _, kv := range writes {
		if err = a.Store.SetSetting(kv[0], kv[1]); err != nil {
			break
		}
	}
	a.audit(r, action, auditSettings, 0, map[string]any{"marked": marked}, a.outcomeOf(err))
	if err != nil {
		a.internalError(w, "save settings mark", err)
		return
	}
	notice := "ditandai"
	if !marked {
		notice = "tanda-batal"
	}
	http.Redirect(w, r, "/settings?pesan="+notice, http.StatusSeeOther)
}
