package mysql_test

import (
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A quarantined server that a lock path finds writable was writable since the
// copy its settle relies on (T7). Every path that locks it, or that would
// lock it, records that; a server read ON/ON records nothing, or an honest
// rebuild would be refused. Scripted MySQL, so the record is read directly;
// that the record makes the settle refuse is TestSettleRefusedAfterWritableSinceLoad.

type wslPath struct {
	name string
	cmd  string
	par  any
	// open sets the flags the path finds when the server is writable.
	open func() *ldFake
	// after is run after dispatch for the path that needs MySQL to come up writable.
	restartWritable bool
}

func wslPaths() []wslPath {
	until := proto.StartUntilParams{GTIDSet: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5", TimeoutSec: 1}
	return []wslPath{
		{name: "startReplica", cmd: "mysql.startReplica", open: func() *ldFake { f := newLdFake(true, false, "OFF", "OFF"); f.channel = true; return f }},
		{name: "startUntil", cmd: "mysql.startUntil", par: until, open: func() *ldFake { f := newLdFake(true, false, "OFF", "OFF"); f.channel = true; return f }},
		{name: "resetReplica", cmd: "mysql.resetReplica", open: func() *ldFake { f := newLdFake(false, false, "OFF", "OFF"); f.channel = true; return f }},
		// writable now, stored ON: restartOnly sends nothing, the restart comes up ON
		{name: "restart, writable now and stored ON", cmd: "mysql.restart", open: func() *ldFake { return newLdFake(false, false, "ON", "ON") }},
		// stored ON, but MySQL comes up writable and the agent locks again (P433)
		{name: "restart, comes up writable", cmd: "mysql.restart", restartWritable: true,
			open: func() *ldFake { return newLdFake(true, true, "ON", "ON") }},
	}
}

func TestQuarantinedWritableIsNotedByEveryLockPath(t *testing.T) {
	for _, p := range wslPaths() {
		t.Run(p.name+"/writable", func(t *testing.T) {
			f := p.open()
			r := newLdRig(t, "quarantined", f)
			if p.restartWritable {
				r.h.onRestart = func() { f.setFlags(false, false) }
			}
			resp := r.dispatch(p.cmd, p.par)
			t.Logf("%s answered ok=%v", p.cmd, resp.OK)
			if !r.d.WritableAfterLoad() {
				t.Errorf("%s: a writable quarantined server was not recorded as writable since the load", p.cmd)
			}
		})
		t.Run(p.name+"/honest", func(t *testing.T) {
			f := newLdFake(true, true, "ON", "ON")
			f.channel = p.cmd != "mysql.restart"
			r := newLdRig(t, "quarantined", f)
			resp := r.dispatch(p.cmd, p.par)
			t.Logf("%s answered ok=%v", p.cmd, resp.OK)
			if r.d.WritableAfterLoad() {
				t.Errorf("%s: a quarantined server read ON/ON was recorded as writable since the load", p.cmd)
			}
		})
	}
}
