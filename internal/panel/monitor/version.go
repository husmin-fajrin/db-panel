package monitor

import (
	"fmt"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
)

// The texts of the untested MySQL version notice (they live here because
// the orchestrator and the web pages both read them).
const (
	// TextVersionUntested is P740: server, version, the tested versions.
	TextVersionUntested = "MySQL di %s versi %s belum diuji dengan panel. Yang sudah diuji: MySQL %s dari Oracle " +
		"(turunan seperti Percona belum diuji). Artinya panel belum pernah dicoba dengan versi itu, jadi bisa ada " +
		"langkah yang tidak berjalan semestinya. Anda yang memutuskan lanjut atau tidak."
	// TextVersionAccept is P741: the statement the operator ticks.
	TextVersionAccept = "Saya mengerti MySQL versi %s belum diuji, dan tetap ingin menghubungkannya."
	// TextVersionAgentOld is P742: why an older agent's server is marked.
	TextVersionAgentOld = "Agent di %s belum diperbarui ke versi panel, jadi panel belum bisa memastikan versi MySQL-nya " +
		"sudah diuji. Untuk memastikannya, perbarui agent lebih dulu (Pasang ulang agent di halaman server)."
	// TextVersionNotSaved is P743: the refusal of a connect without consent.
	TextVersionNotSaved = "Panel belum menerima akun ini. Di formulir Hubungkan MySQL, centang pernyataan tentang versi " +
		"yang belum diuji, isi lagi kata sandi MySQL (bila akun itu memakainya), lalu klik Hubungkan MySQL."
	// TextVersionMark is P744: the mark on the server page and list.
	TextVersionMark = "versi belum diuji"
	// TextVersionChanged is P745, the version_untested alert: server,
	// version, the tested versions.
	TextVersionChanged = "MySQL di %s sekarang versi %s, yang belum diuji dengan panel (yang sudah diuji: MySQL %s dari " +
		"Oracle). Tidak ada pekerjaan yang ditolak karena ini. Anda yang memutuskan lanjut atau tidak."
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

// VersionWarning is P740 about server's MySQL at version.
func VersionWarning(server, version string) string {
	return fmt.Sprintf(TextVersionUntested, server, ShownVersion(version), mysqlversion.TestedText())
}

// ShownVersion is version as a sentence names it.
func ShownVersion(version string) string {
	if version == "" {
		return "(tidak terbaca)"
	}
	return version
}
