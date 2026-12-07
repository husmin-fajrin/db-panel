package backupdir

import (
	"testing"

	agentmonitor "github.com/husmin-fajrin/db-panel/internal/agent/monitor"
)

// systemFolderCases is the agent's table of system folders
// (TestValidBackupFolderSystemTrees, spec R-200), with the refused root
// SystemBackupRoot names ("" when the folder is accepted).
var systemFolderCases = []struct{ path, root string }{
	{"/var", "/var"},
	{"/run", "/run"},
	{"/etc", "/etc"},
	{"/etc/", "/etc"},
	{"/etc/mysql", "/etc"},
	{"/usr", "/usr"},
	{"/usr/share", "/usr"},
	{"/usr/localx", "/usr"},
	{"/usr/local/../etc", "/usr"}, // cleaned: /usr/etc
	{"/bin", "/bin"},
	{"/sbin/x", "/sbin"},
	{"/lib", "/lib"},
	{"/lib32", "/lib32"},
	{"/lib64/x", "/lib64"},
	{"/libx32", "/libx32"},
	{"/boot/grub", "/boot"},
	{"/var/lib/dpkg", "/var/lib/dpkg"},
	{"/var/lib/dpkg/info", "/var/lib/dpkg"},
	{"/var/lib/rpm", "/var/lib/rpm"},
	{"/usr/local", ""},
	{"/usr/local/backup", ""},
	{"/var/lib/mysql", ""},
	{"/var/lib/dpkg-old", ""},
	{"/run/backup", ""},
	{"/backup", ""},
	{"/var/backups", ""},
}

// TestValidBackupFolderSystemRoot: the panel's copy of the agent's
// system folder list names the refused root of each folder the agent
// refuses in its table and none for a folder it accepts.
func TestValidBackupFolderSystemRoot(t *testing.T) {
	for _, c := range systemFolderCases {
		if got := SystemBackupRoot(c.path); got != c.root {
			t.Errorf("SystemBackupRoot(%q) = %q, want %q", c.path, got, c.root)
		}
		_, agentOK := agentmonitor.ValidBackupFolder(c.path)
		if agentOK != (c.root == "") {
			t.Errorf("%q: agent ok %v, panel root %q", c.path, agentOK, c.root)
		}
	}
}
