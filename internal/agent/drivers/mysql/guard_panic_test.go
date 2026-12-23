package mysql_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// panicRound is one guard round as the monitor runs it: a panic that
// leaves GuardTick is the monitor's to end.
func panicRound(d *mysql.Driver, now time.Time) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	_ = d.GuardTick(context.Background(), now)
	return false
}

// panicHost panics at the first logins, as a driver does on a server's
// answer it does not expect.
type panicHost struct {
	mysql.Host
	left int
}

func (h *panicHost) Open(ctx context.Context) (*sql.DB, error) {
	if h.left > 0 {
		h.left--
		panic("broken server")
	}
	return h.Host.Open(ctx)
}

// A panic while the marker is read (every round) does not keep the round
// from locking a master whose lock file stands.
func TestGuardPanicKeepsStandingLock(t *testing.T) {
	r, _ := forcedRig(t, time.Now().Add(-time.Hour))
	r.f.ro, r.f.sro = false, false
	r.writeLock(lgLock(leftoverNonce, func(l *mysql.PromoteLock) { l.ClaimRule = 0 }))
	t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
		panic("marker of a broken server")
	}))
	for i := range 2 {
		if panicRound(r.d, time.Now().Add(time.Duration(i)*5*time.Second)) {
			t.Errorf("round %d: the panic left GuardTick", i)
		}
		if !readOnlyNow(r.f) {
			t.Fatalf("round %d: the locked master is writable", i)
		}
	}
	if !strings.Contains(r.logs.String(), "panic") {
		t.Error("nothing logged")
	}
	if strings.Contains(r.logs.String(), "marker of a broken server") {
		t.Error("the log holds the panic's own text")
	}
}

// A noted server (catatan kandidat) is locked by a later round when the
// first one panicked, whatever its role.
func TestGuardPanicKeepsNotedServer(t *testing.T) {
	for _, role := range []string{"master", "unassigned"} {
		t.Run(role, func(t *testing.T) {
			r, _ := armedGuardRig(t, role, newLdFake(false, false, "OFF", "OFF"), lgNow.Add(-2*time.Hour).Unix())
			putNoteLd(t, r.dir, armUUID)
			h := &panicHost{Host: r.h, left: 1}
			r.d.SetHost(h)
			for i := range 3 {
				panicRound(r.d, lgNow.Add(time.Duration(i)*30*time.Second))
			}
			if h.left != 0 {
				t.Fatal("no round panicked: the test proves nothing")
			}
			if ro, sro, stRO, stSRO := r.f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
				t.Errorf("flags %v %v, stored %s %s: the noted server is writable", ro, sro, stRO, stSRO)
			}
		})
	}
}
