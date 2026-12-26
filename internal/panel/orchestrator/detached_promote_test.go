package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	wantP683 = "Promote sebelumnya ke server %[1]s sudah dikirim tetapi belum terbukti selesai, lalu server %[1]s dilepas " +
		"dari topologi ini, sehingga promote itu tidak bisa diulang. Server %[1]s mungkin sudah menjadi master yang bisa " +
		"ditulisi. Promote baru di topologi ini ditolak sampai panel membaca dari agent server %[1]s bahwa promote itu sudah " +
		"selesai di sana: MySQL-nya baca-saja, tidak ada promote yang masih berjalan, dan perannya bukan master. Nyalakan " +
		"server %[1]s beserta MySQL dan agent-nya; panel memeriksanya sendiri saat laporan server itu masuk, juga saat " +
		"promote baru diminta. Bila server itu terbaca bisa ditulisi atau berperan master, dan tulisan yang hanya ada di " +
		"sana memang tidak akan dipakai, karantina di server itu: sudo dbpanel agent set-role quarantined. Bila server itu " +
		"tidak akan kembali, panel tidak punya tombol untuk menuntaskan promote itu; hubungi pengembang dbpanel."
	wantP684 = "Promote sebelumnya di topologi ini sudah dikirim ke kandidat tetapi belum terbukti selesai (pekerjaan %s), " +
		"dan server kandidat itu sudah dihapus dari panel. Server itu mungkin sudah menjadi master yang bisa ditulisi, dan " +
		"panel tidak bisa membacanya lagi. Promote baru di topologi ini tetap ditolak; panel tidak punya tombol untuk " +
		"menuntaskan promote seperti itu. Hubungi pengembang dbpanel."
	wantP685 = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan tidak ada promote yang masih " +
		"berjalan di sana, jadi promote itu selesai tanpa mengganti master. Pekerjaan ini digagalkan. Master yang terdaftar " +
		"tetap %[2]s; promote baru dimulai dari halaman master itu, dengan pemeriksaan yang biasa."
	wantP686 = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan tidak ada promote yang masih " +
		"berjalan di sana, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin " +
		"memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di " +
		"%[1]s tidak ikut ke master baru pada promote berikutnya."
	wantP687 = "Kandidat %[1]s sudah dilepas dari topologi ini. MySQL-nya kini baca-saja dan tidak ada promote yang masih " +
		"berjalan di sana, dan server itu dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan " +
		"ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di %[1]s tidak ikut ke master baru pada " +
		"promote berikutnya."
	wantP688 = "Bila master %s masih terkunci, muat ulang halaman pekerjaan ini: langkah untuk membukanya ada di sana."
)

// detachedSent is a rig whose sent promote to cand is unproven and whose
// candidate was then detached while its agent was away.
func detachedSent(t *testing.T, emergency bool) (*promoteRig, string) {
	t.Helper()
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, emergency)
	g.offline(g.c)
	if _, err := g.e.r.DetachReplica(context.Background(), g.c.id); err != nil {
		t.Fatalf("Lepas replika of the candidate: %v", err)
	}
	return g, id
}

// lockedRO is a candidate's mysql.status with both flags ON and no promote
// request pending.
func lockedRO() proto.MySQLStatus {
	no := false
	return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true, SuperReadOnly: true,
		PromoteRequest: &no}
}

// back brings the candidate back with status cs and its role pinned pin.
func (g *promoteRig) back(cs proto.MySQLStatus, pin string) {
	g.c.attach()
	g.c.reply("mysql.status", cs)
	g.h.set(g.c.id, monitor.View{Status: monitor.Status{Code: monitor.StatusHealthy}, ReceivedAt: time.Now(),
		Snap: &proto.HealthSnapshot{MySQLOK: true, ReadOnly: cs.ReadOnly, SuperReadOnly: cs.SuperReadOnly, RolePin: pin}})
}

func (g *promoteRig) wantPartialStands(t *testing.T, id string) {
	t.Helper()
	j, _, err := g.e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if st := g.e.storedState(id); j.Status != store.JobPartial || !st.PromoteSent || g.promotion().Status != promotionPartial {
		t.Fatalf("job %s, sent %v, promotion %s: want the unproven promote left as it was", j.Status, st.PromoteSent,
			g.promotion().Status)
	}
	if n := g.e.audits("promote_settled_detached"); n != 0 {
		t.Fatalf("audit rows = %d, want none", n)
	}
}

func promoteAnswer(*jobs.Job, json.RawMessage) (any, error) {
	return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
}

// emergencyToB makes an emergency promote of rep-b possible in an
// emergency rig.
func (g *promoteRig) emergencyToB() PromoteParams {
	g.b.job("mysql.promote", promoteAnswer)
	g.b.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, Databases: masterDBs})
	return PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id, Mode: proto.PromoteEmergency,
		OldMasterDeadAck: true, AcceptUnreachable: []int64{g.d.id}}
}

func TestPromoteRefusalAfterCandidateDetach(t *testing.T) {
	for _, emergency := range []bool{false, true} {
		t.Run(fmt.Sprintf("emergency=%v", emergency), func(t *testing.T) {
			g, id := detachedSent(t, emergency)
			p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id}
			if emergency {
				p = g.emergencyToB()
			}
			want := fmt.Sprintf(wantP683, "cand")
			if _, err := g.e.r.StartPromote(context.Background(), p); err == nil || err.Error() != want {
				t.Fatalf("StartPromote = %v\nwant %s", err, want)
			}
			if got := g.e.r.DetachedPromoteText(id); got != want {
				t.Fatalf("DetachedPromoteText = %q", got)
			}
			// A stale page's Ulangi names no new job that is refused too.
			if err := g.e.r.Retry(id, JobAck{}); err == nil || err.Error() != want {
				t.Fatalf("Retry = %v", err)
			}
			g.wantPartialStands(t, id)
		})
	}
}

func TestDetachedPromoteTextOnlyInThatState(t *testing.T) {
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, false)
	if got := g.e.r.DetachedPromoteText(id); got != "" {
		t.Fatalf("DetachedPromoteText with the candidate registered = %q", got)
	}
}

func TestDetachedPromoteCandidateDeleted(t *testing.T) {
	g, id := detachedSent(t, false)
	if err := g.e.r.DeleteServer(context.Background(), g.c.id); err != nil {
		t.Fatalf("delete of the detached candidate: %v", err)
	}
	want := fmt.Sprintf(wantP684, id)
	_, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id})
	if err == nil || err.Error() != want {
		t.Fatalf("StartPromote = %v\nwant %s", err, want)
	}
	g.wantPartialStands(t, id)
}

// The candidate's report proves the promote over: settled, one audit row,
// and a new promote passes the partial check.
func TestDetachedPromoteSettlesOnReport(t *testing.T) {
	g, id := detachedSent(t, true)
	e := g.e
	g.back(lockedRO(), store.RoleReplica)
	marks := g.marks()
	e.r.OnHealth(g.c.id, proto.HealthSnapshot{MySQLOK: true, ReadOnly: true, SuperReadOnly: true, RolePin: store.RoleReplica})
	e.waitFor("settled", func() bool { return g.promotion().Status == promotionFailed })
	e.waitFor("audit", func() bool { return e.audits("promote_settled_detached") == 1 })
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(wantP685, "cand", "db-master"); j.Status != store.JobFailed || j.Error != want {
		t.Fatalf("job = %s %q\nwant failed %q", j.Status, j.Error, want)
	}
	if st := e.storedState(id); st.PromoteSent {
		t.Fatalf("job still stored sent")
	}
	for _, fa := range []*fakeAgent{g.m, g.b, g.d} {
		if got := fa.cmds(marks[fa]); len(got) > 0 {
			t.Errorf("%s received %v", fa.name, got)
		}
	}
	nid, err := e.r.StartPromote(context.Background(), g.emergencyToB())
	if err != nil {
		t.Fatalf("new promote after the settle: %v", err)
	}
	e.waitIdle(nid)
}

// A planned promote's master stays locked: the settle sends it nothing, the
// old job offers "Buka kunci promote", and the normal lock check refuses.
func TestDetachedPromoteSettlesPlannedKeepsLockCheck(t *testing.T) {
	g, id := detachedSent(t, false)
	e := g.e
	g.back(lockedRO(), store.RoleReplica)
	mark := g.m.mark()
	_, err := e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id})
	ls, ok := errors.AsType[*LockStandsError](err)
	if !ok || ls.Code != "planned" || ls.Sent || ls.JobID != id {
		t.Fatalf("StartPromote at request time = %v, want the lock refusal of %s, not sent", err, id)
	}
	if got := g.promotion().Status; got != promotionFailed {
		t.Fatalf("promotion = %s, want failed (settled at the request)", got)
	}
	j, _, err := e.st.GetJob(id)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(wantP685, "cand", "db-master") + " " + fmt.Sprintf(wantP688, "db-master"); j.Error != want {
		t.Fatalf("job error = %q\nwant %q", j.Error, want)
	}
	for _, cmd := range g.m.cmds(mark) {
		if cmd == "mysql.unlockPromote" {
			t.Fatal("the settle opened the master")
		}
	}
	if !e.r.UnlockLockOffered(id) {
		t.Fatal(`"Buka kunci promote" is not offered on the settled job`)
	}
	if n := e.audits("promote_settled_detached"); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestDetachedPromoteNotSettled(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name string
		set  func(g *promoteRig)
	}{
		{"agent offline", func(g *promoteRig) {}},
		{"status unreadable", func(g *promoteRig) {
			g.back(lockedRO(), store.RoleReplica)
			g.c.fail("mysql.status", "MySQL tidak menjawab")
		}},
		{"read_only on, super_read_only off", func(g *promoteRig) {
			cs := lockedRO()
			cs.SuperReadOnly = false
			g.back(cs, store.RoleReplica)
		}},
		{"promote request pending", func(g *promoteRig) {
			cs := lockedRO()
			cs.PromoteRequest = &yes
			g.back(cs, store.RoleReplica)
		}},
		{"unanswered send, no promote field, bound not passed", func(g *promoteRig) {
			cs := lockedRO()
			cs.PromoteRequest = nil
			g.back(cs, store.RoleReplica)
		}},
		{"no report", func(g *promoteRig) {
			g.back(lockedRO(), store.RoleReplica)
			g.h.set(g.c.id, monitor.View{})
		}},
		{"stale report", func(g *promoteRig) {
			g.back(lockedRO(), store.RoleReplica)
			g.h.set(g.c.id, monitor.View{ReceivedAt: time.Now().Add(-time.Hour),
				Snap: &proto.HealthSnapshot{MySQLOK: true, RolePin: store.RoleReplica}})
		}},
		{"pin unreadable", func(g *promoteRig) {
			g.back(lockedRO(), store.RoleReplica)
			g.h.set(g.c.id, monitor.View{ReceivedAt: time.Now(),
				Snap: &proto.HealthSnapshot{MySQLOK: true, PinError: "berkas pin rusak"}})
		}},
		{"no pin reported", func(g *promoteRig) { g.back(lockedRO(), "") }},
		{"writable: it became master", func(g *promoteRig) {
			cs := lockedRO()
			cs.ReadOnly, cs.SuperReadOnly = false, false
			g.back(cs, store.RoleReplica)
		}},
		{"pinned master", func(g *promoteRig) { g.back(lockedRO(), store.RoleMaster) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, id := detachedSent(t, true)
			tc.set(g)
			g.e.r.SettleDetachedPromote(context.Background(), g.m.id)
			g.wantPartialStands(t, id)
			_, err := g.e.r.StartPromote(context.Background(), g.emergencyToB())
			if err == nil {
				t.Fatal("new promote started beside an unproven one")
			}
			// Another replica taking writes is refused before this check.
			if !strings.HasPrefix(tc.name, "writable") && err.Error() != fmt.Sprintf(wantP683, "cand") {
				t.Fatalf("StartPromote = %v, want P683", err)
			}
		})
	}
}

// Ulangi's proof says over for a held or quarantined candidate too: settled
// with the words that say it may hold writes of its own.
func TestDetachedPromoteSettlesHeldAndQuarantined(t *testing.T) {
	for _, tc := range []struct {
		name, want, pin string
		held            int64
	}{
		{"held", wantP686, store.RoleReplica, 1796000000},
		{"quarantined", wantP687, store.RoleQuarantined, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, id := detachedSent(t, true)
			cs := lockedRO()
			cs.HeldSince = tc.held
			g.back(cs, tc.pin)
			g.e.r.SettleDetachedPromote(context.Background(), g.m.id)
			j, _, err := g.e.st.GetJob(id)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(tc.want, "cand", "db-master"); j.Status != store.JobFailed || j.Error != want {
				t.Fatalf("job = %s %q\nwant %q", j.Status, j.Error, want)
			}
		})
	}
}
