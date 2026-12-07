package web

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/backupdir"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// Texts of the backup card (plan 5b-2b, B3-B7), word for word.
const (
	msgBackupFolderInvalid = `Folder cadangan harus path absolut tanpa "..", misalnya /var/backups/mysql.`
	msgBackupFolderHidden  = "Folder di bawah %s tidak terlihat oleh layanan agent; pakai folder lain, misalnya /var/backups/mysql."
	msgBackupFolderRefused = "Folder %s tidak boleh dipakai sebagai folder cadangan."
	msgBackupMaxAge        = "Umur paling lama harus 1 sampai 8760 jam."
	backupNoReport         = "Belum ada laporan dari agent."
	backupNewestFile       = "Berkas terbaru: %s lalu, %s."
	// msgSystemFolder is T22 (spec 5.11), word for word; %s is the refused
	// system root (backupdir.SystemBackupRoot).
	msgSystemFolder = "Folder di bawah direktori sistem (%s) tidak diterima sebagai folder cadangan. Pakai folder lain, misalnya /backup."
	// backupNotLive is P67 (not in the spec): the state line while the
	// server's last report is not live (monitor.Live), which the backup
	// alert does not judge either (spec 5.10).
	backupNotLive = "Keadaan folder belum diketahui: belum ada laporan baru dari agent."
)

// The folder rule, the same as the agent's ValidBackupFolder
// (internal/agent/monitor) except that it also refuses C1 controls and
// invalid UTF-8: TestBackupFolderRulesMatchAgent and
// TestValidBackupFolderPanelMatchesAgent hold the two to the same tables.
const (
	maxBackupFolderLen = 1024
	minBackupMaxAge    = 1
	maxBackupMaxAge    = 8760
)

var (
	// hiddenBackupRoots: the agent's service does not see these trees as
	// the host has them (ProtectHome, PrivateTmp).
	hiddenBackupRoots = []string{"/home", "/root", "/run/user", "/tmp", "/var/tmp"}
	// refusedBackupRoots hold no backups.
	refusedBackupRoots = []string{"/proc", "/sys", "/dev"}
)

// validBackupFolder checks a backup folder as the agent will (it reads p
// only, never the file system) and, when it is refused, says why for the
// operator: B5 for "/" and a folder at or under /proc, /sys or /dev, B4
// for one at or under a tree the agent's service does not see, T22 for
// one under a system folder (backupdir.SystemBackupRoot, R-200), B3 for
// anything else refused (not absolute or not clean, over 1024 bytes, a
// control character, C1 included, or not valid UTF-8: the last two
// stricter than the agent, Ruling R23). The empty folder ("no backup here") is refused like the
// agent refuses it: the form handles it before the rule. The texts never
// hold p. A symlink is not followed: the agent judges where it leads when
// it scans (reason invalid).
func validBackupFolder(p string) (text string, ok bool) {
	if p == "/" {
		return fmt.Sprintf(msgBackupFolderRefused, "/"), false
	}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || len(p) > maxBackupFolderLen {
		return msgBackupFolderInvalid, false
	}
	// Stricter than the agent on purpose (Ruling R23): every Unicode
	// control character (C0, DEL, C1) and any byte that is not UTF-8, so
	// a stored folder can always be shown back unchanged.
	if !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return msgBackupFolderInvalid, false
	}
	under := func(root string) bool { return p == root || strings.HasPrefix(p, root+"/") }
	for _, root := range refusedBackupRoots {
		if under(root) {
			return fmt.Sprintf(msgBackupFolderRefused, root), false
		}
	}
	for _, root := range hiddenBackupRoots {
		if under(root) {
			return fmt.Sprintf(msgBackupFolderHidden, root), false
		}
	}
	if root := backupdir.SystemBackupRoot(p); root != "" {
		return fmt.Sprintf(msgSystemFolder, root), false
	}
	return "", true
}

// trimBackupFolder is the folder as the form stores it (Ruling R20):
// without surrounding white space and trailing slashes ("/" stays "/").
// Nothing else is changed: "/a//b" still meets the rule as typed.
func trimBackupFolder(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > 1 && strings.HasSuffix(s, "/") {
		s = s[:len(s)-1]
	}
	return s
}

// shownBackupFolder is a folder as a page may show it: each control
// character and each byte that is not UTF-8 replaced by U+FFFD, so what
// an operator typed is never echoed with its control bytes.
func shownBackupFolder(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return utf8.RuneError
		}
		return r
	}, s)
}

// backupCard is the server page's backup card (B1-B7): the form's values
// and the folder's state now.
type backupCard struct {
	Dir, MaxAgeHours string
	// State is the state line ("" with no folder set); Problem marks it as
	// a problem (a G8 text).
	State   string
	Problem bool
}

// backupMaxAge is srv's limit as the monitor judges it: the default for a
// row without one.
func backupMaxAge(srv store.Server) int {
	if srv.BackupMaxAgeHours <= 0 {
		return monitor.DefaultBackupMaxAgeHours
	}
	return srv.BackupMaxAgeHours
}

// newBackupCard is srv's backup card from its stored folder and the
// monitor's view v: no state line without a folder; "no report yet"
// until the agent reports the folder (a report under another folder
// generation is about an earlier setting: spec 5.10); P67 while its report is not live
// (the agent away, silent longer than StaleAfter, a report from its
// backlog or restored at the panel's start), whose age the backup alert
// does not judge either, so no age grown by the time since that report
// (spec 5.10); for a live report the newest file's age and size
// when it is fine; else the monitor's words for the problem, with
// "master <name>" on a master and "server <name>" on any other server
// (Ruling R19). A negative age or size from the agent shows as 0. A
// verdict judged from a scan the entry limit cut short is followed by
// monitor.BackupTruncatedText.
func (a *app) newBackupCard(srv store.Server, v monitor.View) backupCard {
	maxAge := backupMaxAge(srv)
	c := backupCard{Dir: shownBackupFolder(srv.BackupDir), MaxAgeHours: strconv.Itoa(maxAge)}
	b := monitor.JudgeBackup(v, srv, a.Now())
	if b.Status != monitor.BackupStatusUnset && v.Snap != nil && !orchestrator.BackupReportCurrent(v.Snap.Backup, srv) {
		b = monitor.BackupVerdict{Status: monitor.BackupStatusUnknown} // an earlier folder setting's (spec 5.10)
	}
	switch {
	case b.Status == monitor.BackupStatusUnset:
	case b.Status == monitor.BackupStatusUnknown:
		c.State = backupNoReport
	case !a.liveReport(srv.ID, v):
		c.State = backupNotLive
	case b.Status == monitor.BackupStatusOK:
		c.State = fmt.Sprintf(backupNewestFile, monitor.BackupAge(max(b.AgeSec, 0)), fmtBytes(uint64(max(b.Size, 0))))
		if b.Truncated {
			c.State += " " + monitor.BackupTruncatedText
		}
	default:
		if srv.Role == store.RoleMaster {
			c.State = monitor.BackupMessage(b, srv.Name, maxAge)
		} else {
			c.State = monitor.BackupMessageAs(b, "server "+srv.Name, maxAge)
		}
		c.Problem = true
	}
	return c
}

// saveServerBackup stores the server's backup folder and its age limit
// (POST /servers/{id}/backup), then has the monitor send it to the agent.
// An empty folder means the server keeps no backup here; the limit is
// checked all the same. A refused form stores nothing and shows the page
// again with the text and the input: a stored folder the rule now refuses
// (T22) is neither cleared nor rewritten, and saving it again is refused.
func (a *app) saveServerBackup(w http.ResponseWriter, r *http.Request) {
	srv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	dir := trimBackupFolder(r.PostFormValue("backup_dir"))
	rawAge := strings.TrimSpace(r.PostFormValue("backup_max_age_hours"))
	msg := ""
	if dir != "" {
		msg, _ = validBackupFolder(dir)
	}
	maxAge, err := strconv.Atoi(rawAge)
	if msg == "" && (err != nil || maxAge < minBackupMaxAge || maxAge > maxBackupMaxAge) {
		msg = msgBackupMaxAge
	}
	if msg != "" {
		a.audit(r, "server_backup", auditServer, srv.ID,
			map[string]any{auditBackupDir: dir, "max_age_hours": rawAge}, msg)
		form := backupCard{Dir: shownBackupFolder(dir), MaxAgeHours: shownBackupFolder(rawAge)}
		a.renderServerWith(w, r, srv, serverView{Status: http.StatusBadRequest, Flash: msg}, &form)
		return
	}
	err = a.Store.SetServerBackup(srv.ID, dir, maxAge)
	// The folder and the limit before and after, whole (spec 5.1): the
	// stored folder passed the rule of its day when it was saved (one
	// under a system folder, stored before T22, passed; it is kept, the
	// gate's backup row red with T22b, until a save replaces it).
	a.audit(r, "server_backup", auditServer, srv.ID, map[string]any{
		auditOldBackupDir: srv.BackupDir, auditBackupDir: dir,
		"old_max_age_hours": srv.BackupMaxAgeHours, "max_age_hours": maxAge,
	}, a.outcomeOf(err))
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, msgServerNotFound, http.StatusNotFound)
		return
	case err != nil:
		a.internalError(w, "save backup folder", err)
		return
	}
	// In the background; an agent offline now gets the folder when it
	// connects again.
	a.Monitor.ConfigureServer(r.Context(), srv.ID)
	a.Logger.Info("backup folder saved", "id", srv.ID, "max_age_hours", maxAge, "by", auth.UsernameFrom(r.Context()))
	notice := "cadangan"
	if dir == "" {
		notice = "cadangan-kosong"
	}
	http.Redirect(w, r, serverURL(srv.ID)+"?pesan="+notice, http.StatusSeeOther)
}
