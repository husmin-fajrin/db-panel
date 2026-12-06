package testmysql

import (
	"syscall"
	"testing"
	"time"
)

// NewStopped is an instance in dir that was never started, with the
// files, port and server id given; its supervisor is the real one.
func NewStopped(dir string, port int, serverID uint32) *Instance {
	i := &Instance{Dir: dir, Port: port, ServerID: serverID, uid: -1, gid: -1}
	i.ConfigFile = dir + "/my.cnf"
	i.Socket = dir + "/mysql.sock"
	i.PIDFile = dir + "/mysqld.pid"
	i.ErrorLog = dir + "/error.log"
	i.svc = &supervisor{inst: i}
	return i
}

// Teardown is what the end of the test does to i, with the stop bounded
// by timeout instead of stopTimeout.
func (i *Instance) Teardown(t testing.TB, timeout time.Duration) { i.teardown(t, timeout) }

var (
	ReservePort         = reservePort
	SweepOldTestDirs    = sweepOldTestDirs
	StartOnReservedPort = startOnReservedPort
	PortCandidates      = portCandidates
)

// SetChildSubreaper makes this process a child subreaper
// (prctl PR_SET_CHILD_SUBREAPER): orphaned descendants, such as a
// daemonised mysqld, are reparented to it instead of to init.
func SetChildSubreaper() error {
	const prSetChildSubreaper = 36 // linux/prctl.h
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		return errno
	}
	return nil
}

// SetPortRangeFile has reservePort read the ephemeral range from path
// until the returned function is called.
func SetPortRangeFile(path string) (restore func()) {
	old := portRangeFile
	portRangeFile = path
	return func() { portRangeFile = old }
}
