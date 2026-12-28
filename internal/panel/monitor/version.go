package monitor

import (
	"fmt"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// The texts of the untested MySQL version notice (they live here because
// the orchestrator and the web pages both read them).
const (
	// TextVersionUntested is P740: server, version, the tested versions.
	TextVersionUntested = "MySQL di %s versi %s belum diuji dengan panel. Yang sudah diuji: MySQL %s dari Oracle. " +
		"Artinya panel belum pernah dicoba dengan versi itu, jadi bisa ada langkah yang tidak berjalan semestinya. " +
		"Anda yang memutuskan lanjut atau tidak."
	// TextVersionAccept is P741: the statement the operator ticks.
	TextVersionAccept = "Saya mengerti MySQL versi %s belum diuji, dan tetap ingin menghubungkannya."
	// TextVersionUnconfirmed is P742: server, version. The agent does not say.
	TextVersionUnconfirmed = "Agent di %s belum diperbarui, jadi panel belum bisa memastikan apakah MySQL versi %s " +
		"di sana sudah diuji. Untuk memastikannya, perbarui agent di server itu (Pasang ulang agent di halaman server)."
	// TextVersionNotSaved is P743: the refusal of a connect without consent.
	TextVersionNotSaved = "Panel belum menerima akun ini. Di formulir Hubungkan MySQL, centang pernyataan tentang versi " +
		"yang belum diuji, isi lagi kata sandi MySQL (bila akun itu memakainya), lalu klik Hubungkan MySQL."
	// TextVersionMark is P744: the mark on the server page and list.
	TextVersionMark = "versi belum diuji"
	// TextVersionChanged is P745, the version_untested alert: server,
	// version, the tested versions.
	TextVersionChanged = "MySQL di %s sekarang versi %s, yang belum diuji dengan panel (yang sudah diuji: MySQL %s dari " +
		"Oracle). Panel tidak menolak pekerjaan hanya karena versinya belum diuji, tetapi replikasi antarseri yang " +
		"berbeda ditolak. Anda yang memutuskan lanjut atau tidak."
	// textVersionForkRefused is what the preflight refuses on a fork.
	textVersionForkRefused = "Panel ini dibuat untuk MySQL dari Oracle: di server itu Siapkan sebagai master, " +
		"Buat replika ke server itu, Resync ulang, dan Bangun ulang akan ditolak."
	// TextVersionFork is P750: server, version.
	TextVersionFork = "MySQL di %s versi %s bukan MySQL dari Oracle (turunan seperti Percona). " + textVersionForkRefused
	// TextVersionChangedFork is P751, the version_untested alert of a fork:
	// server, version.
	TextVersionChangedFork = "MySQL di %s sekarang versi %s, bukan MySQL dari Oracle (turunan seperti Percona). " +
		textVersionForkRefused
	// TextVersionMarkUnconfirmed is P752: the mark when the agent cannot say.
	TextVersionMarkUnconfirmed = "versi belum bisa dipastikan"
)

// KindVersionUntested: a connected server's MySQL changed from a tested
// version to an untested one.
const KindVersionUntested = "version_untested"

// maxShownVersion bounds a version string a server reports, in bytes.
const maxShownVersion = 64

// BoundedVersion is a version string a server reported, as the panel keeps
// and shows it: one line without control characters, at most
// maxShownVersion bytes.
func BoundedVersion(s string) string {
	s = AgentText(s, maxShownVersion)
	if len(s) <= maxShownVersion {
		return s
	}
	cut := maxShownVersion
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// VersionWarning is what is said about server's MySQL at version, for a
// notice of store.Inventory.Notice.
func VersionWarning(server, version, notice string) string {
	switch notice {
	case store.NoticeFork:
		return fmt.Sprintf(TextVersionFork, server, ShownVersion(version))
	case store.NoticeUnconfirmed:
		return fmt.Sprintf(TextVersionUnconfirmed, server, ShownVersion(version))
	}
	return fmt.Sprintf(TextVersionUntested, server, ShownVersion(version), mysqlversion.TestedText())
}

// VersionMark is the mark of a notice on the server page and list.
func VersionMark(notice string) string {
	switch notice {
	case store.NoticeNone:
		return ""
	case store.NoticeUnconfirmed:
		return TextVersionMarkUnconfirmed
	}
	return TextVersionMark
}

// ShownVersion is version as a sentence names it.
func ShownVersion(version string) string {
	if version == "" {
		return "(tidak terbaca)"
	}
	return version
}
