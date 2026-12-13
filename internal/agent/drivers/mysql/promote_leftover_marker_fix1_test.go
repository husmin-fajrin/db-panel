package mysql_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Fix round 1 of Task 10: I-1 (no flock for an honest marker), I-2 (the
// opening fails closed), I-3 (P451 off master, the cause cleared).

// TestLeftoverGuardHonestMarkerNeverTakesFlock: a guard round on a master
// whose marker is not -u never holds the flock, even while its marker read is
// slow: another taker with a short wait gets it.
func TestLeftoverGuardHonestMarkerNeverTakesFlock(t *testing.T) {
	for name, m := range map[string]mysql.PromoteMarker{
		"nobody": {Kind: mysql.MarkerNobody}, "absent": {},
		"62-character": {Kind: mysql.MarkerLock, UUID: leftoverUUID, Nonce: leftoverNonce, Boot: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLGRig(t, nil)
			t.Cleanup(mysql.SetLockFlockWait(300 * time.Millisecond))
			reached, release := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
				if once.CompareAndSwap(false, true) {
					close(reached)
					<-release
				}
				return m, nil
			}))
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = r.d.GuardTick(context.Background(), lgNow)
			}()
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("the guard never read the marker")
			}
			unlock, err := r.d.Pins().LockFlockCLI()
			if err != nil {
				t.Errorf("the flock was not free during the guard's marker read: %v", err)
			} else {
				unlock()
			}
			close(release)
			<-done
		})
	}
}

// ---- I-2 ----

type failingOpenHost struct {
	*lgHost
	okOpens atomic.Int64 // opens that still work
}

func (h *failingOpenHost) Open(ctx context.Context) (*sql.DB, error) {
	if h.okOpens.Add(-1) < 0 {
		return nil, errors.New("terlalu banyak sambungan")
	}
	return h.lgHost.Open(ctx)
}

func TestOpenFailsClosedWhenUnreadableOnReadOnlyMaster(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		setup func(r *lgRig, s *leftSeam) mysql.Host
		cause string
	}{
		{"pool", func(r *lgRig, s *leftSeam) mysql.Host {
			h := &failingOpenHost{lgHost: r.h}
			return h
		}, "terlalu banyak sambungan"},
		{"marker", func(r *lgRig, s *leftSeam) mysql.Host { s.readErr = errors.New("grants tidak terbaca"); return r.h }, "grants tidak terbaca"},
		{"lock file", func(r *lgRig, s *leftSeam) mysql.Host {
			if err := os.WriteFile(filepath.Join(r.dir, mysql.LockFile), []byte("{rusak"), 0o644); err != nil {
				t.Fatal(err)
			}
			return r.h
		}, ""},
		{"flags", func(r *lgRig, s *leftSeam) mysql.Host { r.f.flagsErr = errors.New("flag tidak terbaca"); return r.h }, "flag tidak terbaca"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = true, true
			s := newLeftSeam(t, leftoverU())
			h := tc.setup(r, s)
			err := r.d.RefuseLeftoverOpen(ctx, h)
			if err == nil || !strings.HasPrefix(err.Error(), "master ini tidak dibuka: tanda kunci promote atau berkas kunci promote di server ini belum bisa diperiksa (") ||
				!strings.Contains(err.Error(), tc.cause) || !strings.HasSuffix(err.Error(), "), jadi tidak ada yang dibuka. Ulangi beberapa saat lagi; bila ini bertahan, lihat log agent atau jalankan di server ini sudo dbpanel agent unlock-master") {
				t.Fatalf("RefuseLeftoverOpen = %v, want P450 with the cause", err)
			}
			if got := mysql.TextOpenUnchecked(errors.New("x")); got != fmt.Sprintf(wantP450, errors.New("x")) {
				t.Errorf("P450 = %q", got)
			}
			wantNoFlagWrite(t, r.f)
		})
	}
	t.Run("opening sends nothing", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = true, true
		s := newLeftSeam(t, leftoverU())
		s.readErr = errors.New("grants tidak terbaca")
		err := r.d.OpenMasterWrites(ctx, r.h)
		if err == nil || !strings.HasPrefix(err.Error(), "master ini tidak dibuka: tanda kunci promote atau berkas") {
			t.Errorf("OpenMasterWrites = %v, want P450", err)
		}
		wantNoFlagWrite(t, r.f)
	})
}

func TestOpenWritableUnreadableAsToday(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	s := newLeftSeam(t, leftoverU())
	s.readErr = errors.New("grants tidak terbaca")
	if err := r.d.RefuseLeftoverOpen(context.Background(), r.h); err != nil {
		t.Errorf("RefuseLeftoverOpen on a writable M with an unreadable marker = %v, want none", err)
	}
}

func TestOpenHonestReadOnlyProceedsAsToday(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	if err := r.d.OpenMasterWrites(context.Background(), r.h); err != nil {
		t.Fatalf("OpenMasterWrites = %v", err)
	}
	var persist int
	for _, l := range r.f.stmts() {
		_, st, _ := strings.Cut(l, " ")
		if strings.HasPrefix(st, "SET PERSIST") {
			persist++
		}
		if strings.Contains(st, "@@global.read_only") {
			t.Errorf("the check read the flags of an honest marker: %q", st)
		}
	}
	if persist == 0 {
		t.Error("the opening sent no SET PERSIST: it did not proceed")
	}
}

// ---- I-3 ----

func TestMasterRefusalIsP418AndStatusClearsWhenMarkerGone(t *testing.T) {
	r := newLGRig(t, nil)
	s := newLeftSeam(t, leftoverU())
	s.fail = -1
	db, err := r.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = r.d.NobodyBeforeLock(context.Background(), db)
	if err == nil || err.Error() != fmt.Sprintf(wantP418, s.failWith) {
		t.Fatalf("NobodyBeforeLock on a master = %v, want P418", err)
	}
	if got, want := r.d.LeftoverStatus(false, false), fmt.Sprintf(wantP418, s.failWith); got != want {
		t.Errorf("status = %q, want P418", got)
	}
	s.mu.Lock()
	s.marker = mysql.PromoteMarker{Kind: mysql.MarkerNobody}
	s.mu.Unlock()
	if err := r.d.NobodyBeforeLock(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if got := r.d.LeftoverStatus(false, false); got != "" {
		t.Errorf("status after the marker became nobody = %q, want none", got)
	}
	// A marker that stands with a lock file of its nonce clears it too.
	r.d.SetMarkerLeft("sisa")
	s.mu.Lock()
	s.marker = leftoverU()
	s.mu.Unlock()
	r.writeLock(lgLock(leftoverNonce, nil))
	if err := r.d.NobodyBeforeLock(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if got := r.d.LeftoverStatus(false, false); got != "" {
		t.Errorf("status with a lock file of the marker's nonce = %q, want none", got)
	}
}

// TestStatusHandlerPromoteMarkerLeft (real mysqld): the status line of
// mysql.status that sets PromoteMarkerLeft.
func TestStatusHandlerPromoteMarkerLeft(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	rig := newPinRig(t, inst.Host(), pinDir(t, "master", ""))
	status := func() proto.MySQLStatus {
		t.Helper()
		resp := rig.dispatch("mysql.status", nil)
		if !resp.OK {
			t.Fatalf("mysql.status = %+v", resp.Error)
		}
		var st proto.MySQLStatus
		if err := json.Unmarshal(resp.Result, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); st.PromoteMarkerLeft != "" {
		t.Fatalf("status before any failure = %q", st.PromoteMarkerLeft)
	}
	rig.d.SetMarkerLeft("sebab")
	if st := status(); st.PromoteMarkerLeft != fmt.Sprintf(wantP418, "sebab") {
		t.Errorf("writable: %q, want P418", st.PromoteMarkerLeft)
	}
	execAll(t, db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	if st := status(); st.PromoteMarkerLeft != fmt.Sprintf(wantP418a, "sebab") {
		t.Errorf("read-only: %q, want P418a", st.PromoteMarkerLeft)
	}
	rig.d.SetMarkerLeft("")
	if st := status(); st.PromoteMarkerLeft != "" {
		t.Errorf("cleared: %q", st.PromoteMarkerLeft)
	}
}

// TestP451OnEveryRoleButMaster: replica, unassigned and quarantined get the
// same P451, with no status line kept.
func TestP451OnEveryRoleButMaster(t *testing.T) {
	for _, role := range []string{"replica", "unassigned", "quarantined"} {
		t.Run(role, func(t *testing.T) {
			r := newLGRig(t, nil)
			switch role {
			case "replica":
				if err := os.WriteFile(filepath.Join(r.dir, mysql.RoleFile), []byte("replica\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "unassigned":
				if err := os.Remove(filepath.Join(r.dir, mysql.RoleFile)); err != nil {
					t.Fatal(err)
				}
			case "quarantined":
				if err := r.d.Pins().SetQuarantinedAt("10.0.0.7:3306", ""); err != nil {
					t.Fatal(err)
				}
			}
			s := newLeftSeam(t, leftoverU())
			s.fail = -1
			db, err := r.h.Open(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			err = r.d.NobodyBeforeLock(context.Background(), db)
			if err == nil || err.Error() != fmt.Sprintf(wantP451, s.failWith) {
				t.Errorf("NobodyBeforeLock = %v, want P451", err)
			}
			if got := r.d.LeftoverStatus(true, true); got != "" {
				t.Errorf("status = %q, want none", got)
			}
		})
	}
}
