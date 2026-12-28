package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	wantCandBackupHeld = "Ada backup yang memegang kunci backup MySQL di cand, replika yang akan menjadi master (sambungan " +
		"id 77, xtrabackup@localhost). Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi. " +
		"Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan promote lagi."
	wantCandBackupUnreadHead = "Pemeriksaan kunci backup MySQL di cand, replika yang akan menjadi master, gagal: "
	wantCandBackupUnreadTail = ". Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi. " +
		"Perbaiki sebabnya, lalu jalankan promote lagi."
	wantCandBackupOld = "Agent di cand versi lama dan tidak melaporkan kunci backup, jadi kunci backup MySQL di server itu " +
		"tidak diperiksa sebelum promote. Pastikan tidak ada backup yang berjalan di sana. Agar diperiksa otomatis, klik " +
		"Pasang ulang agent di halaman server itu dan jalankan perintahnya."
)

// candidateBackup makes the candidate's mysql.status report l.
func (g *promoteRig) candidateBackup(l *proto.BackupLock) {
	g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
		SuperReadOnly: true, ReadOnly: true, TLSAvailable: true, BackupLock: l,
		Replica: &proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes", SSLVerifyServerCert: true}})
}

func (g *promoteRig) startBackupPromote(t *testing.T, emergency bool) string {
	t.Helper()
	p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id}
	if emergency {
		g.offline(g.m)
		for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
			fa.reply("mysql.probeSource", proto.ProbeSourceResult{Reachable: false, Err: "connection refused", Host: "10.0.0.1", Port: 3306})
		}
		p.OldMasterDeadAck = true
	}
	id, err := g.e.r.StartPromote(context.Background(), p)
	if err != nil {
		t.Fatalf("StartPromote: %v", err)
	}
	return id
}

// TestPromoteCandidateBackupLock: a candidate that holds the backup lock
// stops the promote before the master is asked to lock and before anything is
// sent to the candidate, in both modes; one that cannot be checked stops a
// planned promote only.
func TestPromoteCandidateBackupLock(t *testing.T) {
	held := &proto.BackupLock{Held: true, SessionID: 77, Account: "xtrabackup@localhost"}
	for _, emergency := range []bool{false, true} {
		for _, c := range []struct {
			name string
			set  func(g *promoteRig)
			want func(t *testing.T, got string)
		}{
			{"held", func(g *promoteRig) { g.candidateBackup(held) }, func(t *testing.T, got string) {
				if got != wantCandBackupHeld {
					t.Errorf("job error = %q\nwant %q", got, wantCandBackupHeld)
				}
			}},
			{"unread", func(g *promoteRig) { g.candidateBackup(&proto.BackupLock{Unread: "performance_schema mati"}) },
				wantUnreadBackup("performance_schema mati")},
			// The status read fails only once the job runs: the start
			// reads the candidate too.
			{"status fails", func(g *promoteRig) {
				read := g.c.handlerFor("mysql.status")
				g.c.on("mysql.status", func(p json.RawMessage) (any, error) {
					if _, ok, _ := g.e.st.ActiveJobForTopology(g.topo.ID); ok {
						return nil, errors.New("MySQL tidak menjawab")
					}
					return read(p)
				})
			}, wantUnreadBackup("MySQL tidak menjawab")},
		} {
			name := "planned " + c.name
			if emergency {
				name = "emergency " + c.name
			}
			if emergency && c.name != "held" {
				continue
			}
			t.Run(name, func(t *testing.T) {
				g := newPromoteRig(t)
				c.set(g)
				id := g.startBackupPromote(t, emergency)
				j, _ := g.e.waitJob(id, store.JobFailed)
				c.want(t, j.Error)
				if n := g.m.count("mysql.lockForPromote"); n != 0 {
					t.Errorf("the master was asked to lock %d times", n)
				}
				if n := g.c.count("mysql.promote"); n != 0 {
					t.Errorf("mysql.promote sent %d times", n)
				}
				if n := g.m.count("mysql.unlockPromote"); n != 0 {
					t.Errorf("mysql.unlockPromote sent %d times with nothing locked", n)
				}
			})
		}
	}
}

// TestPromoteCandidateBackupLockEmergencyReadFails: an emergency promote goes
// on with a warning when the lock cannot be read.
func TestPromoteCandidateBackupLockEmergencyReadFails(t *testing.T) {
	for _, c := range []struct {
		name, why string
		set       func(g *promoteRig)
	}{
		{"unread", "performance_schema tidak menjawab", func(g *promoteRig) {
			g.candidateBackup(&proto.BackupLock{Unread: "performance_schema tidak menjawab"})
		}},
		// Only the check's own read fails.
		{"status fails", "MySQL tidak menjawab", func(g *promoteRig) {
			read := g.c.handlerFor("mysql.status")
			var failed atomic.Bool
			g.c.on("mysql.status", func(p json.RawMessage) (any, error) {
				if _, ok, _ := g.e.st.ActiveJobForTopology(g.topo.ID); ok && failed.CompareAndSwap(false, true) {
					return nil, errors.New("MySQL tidak menjawab")
				}
				return read(p)
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			c.set(g)
			id := g.startBackupPromote(t, true)
			g.e.waitJob(id, store.JobSucceeded)
			var said int
			for _, line := range strings.Split(g.e.jobLog(id), "\n") {
				if strings.HasPrefix(line, wantCandBackupUnseenHead) && strings.HasSuffix(line, wantCandBackupUnseenTail) &&
					strings.Contains(line, c.why) {
					said++
				}
			}
			if said != 1 {
				t.Errorf("warned %d times:\n%s", said, g.e.jobLog(id))
			}
		})
	}
}

func wantUnreadBackup(why string) func(t *testing.T, got string) {
	return func(t *testing.T, got string) {
		if !strings.HasPrefix(got, wantCandBackupUnreadHead) || !strings.HasSuffix(got, wantCandBackupUnreadTail) ||
			!strings.Contains(got, why) || !strings.Contains(got, "Pesan dari agent") {
			t.Errorf("job error = %q", got)
		}
	}
}

const (
	wantCandBackupUnseenHead = "Kunci backup MySQL di cand, replika yang akan menjadi master, tidak bisa diperiksa: "
	wantCandBackupUnseenTail = ". Promote tetap dilanjutkan. Pastikan tidak ada backup yang berjalan di sana."
)

// TestPromoteCandidateBackupLockUnseen: a candidate that does not record
// the lock is promoted, planned and emergency, with a warning.
func TestPromoteCandidateBackupLockUnseen(t *testing.T) {
	for _, emergency := range []bool{false, true} {
		g := newPromoteRig(t)
		g.candidateBackup(&proto.BackupLock{Unseen: "performance_schema mati"})
		id := g.startBackupPromote(t, emergency)
		g.e.waitJob(id, store.JobSucceeded)
		var said int
		for _, line := range strings.Split(g.e.jobLog(id), "\n") {
			if strings.HasPrefix(line, wantCandBackupUnseenHead) && strings.HasSuffix(line, wantCandBackupUnseenTail) &&
				strings.Contains(line, "performance_schema mati") && strings.Contains(line, "Pesan dari agent") {
				said++
			}
		}
		if said != 1 {
			t.Errorf("emergency %v: warned %d times:\n%s", emergency, said, g.e.jobLog(id))
		}
	}
}

// TestPromoteCandidateBackupLockOldAgent: an agent that does not report the
// backup lock does not fail the promote; the job log says it was not checked.
func TestPromoteCandidateBackupLockOldAgent(t *testing.T) {
	for _, emergency := range []bool{false, true} {
		g := newPromoteRig(t)
		id := g.startBackupPromote(t, emergency)
		g.e.waitJob(id, store.JobSucceeded)
		if log := g.e.jobLog(id); strings.Count(log, wantCandBackupOld) != 1 {
			t.Errorf("emergency %v: the job log does not say %q once:\n%s", emergency, wantCandBackupOld, log)
		}
	}
	g := newPromoteRig(t)
	g.candidateBackup(&proto.BackupLock{})
	id := g.startBackupPromote(t, false)
	g.e.waitJob(id, store.JobSucceeded)
	if log := g.e.jobLog(id); strings.Contains(log, "kunci backup") {
		t.Errorf("a checked candidate with no lock is mentioned:\n%s", log)
	}
}
