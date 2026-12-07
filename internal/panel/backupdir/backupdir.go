// Package backupdir holds the panel's one rule for backup folders under a
// system directory (spec 5.6, R-200), shared by the server page's form
// (internal/panel/web) and the precondition gate's backup row
// (internal/panel/orchestrator), which does not import web.
package backupdir

import (
	"path/filepath"
	"strings"
)

// systemRoots are the refused system folders, the values of the agent's
// systemBackupRoots (internal/agent/monitor): exact means the directory
// itself only. The agent refuses them as BackupReasonInvalid.
var systemRoots = []struct {
	path  string
	exact bool
}{
	{"/var", true}, {"/run", true},
	{"/etc", false}, {"/usr", false}, {"/bin", false}, {"/sbin", false},
	{"/lib", false}, {"/lib32", false}, {"/lib64", false}, {"/libx32", false},
	{"/boot", false}, {"/var/lib/dpkg", false}, {"/var/lib/rpm", false},
}

// allowedUnderSystem are the trees accepted although under a refused
// root: the agent's allowedUnderSystem.
var allowedUnderSystem = []string{"/usr/local"}

// SystemBackupRoot reports the refused system root p lies under ("" if
// none): the root itself for /var and /run, which are refused alone, else
// the deepest refused tree p is at or under (/var/lib/dpkg for
// /var/lib/dpkg/info), never one of allowedUnderSystem's trees. Trees are
// judged per path component (/usr/localx is under /usr, not /usr/local) on
// the cleaned path, from p alone: the folder is on another machine, so a
// symlink is the agent's to judge where it scans.
func SystemBackupRoot(p string) string {
	p = filepath.Clean(p)
	at := func(root string) bool { return p == root || strings.HasPrefix(p, root+"/") }
	for _, a := range allowedUnderSystem {
		if at(a) {
			return ""
		}
	}
	found := ""
	for _, r := range systemRoots {
		if (p == r.path || !r.exact && at(r.path)) && len(r.path) > len(found) {
			found = r.path
		}
	}
	return found
}
