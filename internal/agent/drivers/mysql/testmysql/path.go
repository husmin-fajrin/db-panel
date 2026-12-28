package testmysql

import (
	"os"
	"path/filepath"
	"strings"
)

// EnvPath, when set, is a list of directories (as in PATH) holding another
// MySQL build. It is put before PATH when this package loads, so that the rig,
// the code under test and the tests take mysqld, mysql, mysqldump and
// mysqlbinlog from there; a program none of them has is still found on PATH.
// The build finds its own plugins and messages relative to mysqld. It must be
// able to load its libraries by itself (or through LD_LIBRARY_PATH).
const EnvPath = "DBPANEL_TEST_MYSQL_PATH"

func init() {
	extra := os.Getenv(EnvPath)
	if extra == "" {
		return
	}
	// Without a mysqld there, every test would quietly run the host's
	// server and pass for the other build.
	if !hasMysqld(extra) {
		panic("testmysql: " + EnvPath + "=" + extra + " has no executable mysqld")
	}
	if err := os.Setenv("PATH", toolPath(extra, os.Getenv("PATH"))); err != nil {
		panic("testmysql: " + err.Error())
	}
}

// toolPath is path with the directories of extra before it.
func toolPath(extra, path string) string {
	if extra == "" {
		return path
	}
	if path == "" {
		return extra
	}
	return strings.TrimRight(extra, string(os.PathListSeparator)) + string(os.PathListSeparator) + path
}

// hasMysqld reports whether a directory of list holds an executable mysqld.
func hasMysqld(list string) bool {
	for _, dir := range filepath.SplitList(list) {
		if !filepath.IsAbs(dir) {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, "mysqld"))
		if err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return false
}
