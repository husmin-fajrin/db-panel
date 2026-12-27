package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
		"sana memang tidak akan dipakai, karantina di server itu: sudo dbpanel agent set-role quarantined. Jangan hapus " +
		"server %[1]s dari panel selama promote itu belum tuntas: sesudah dihapus, panel tidak bisa menuntaskannya lagi dan " +
		"topologi ini tidak bisa promote lagi. Bila server itu " +
		"tidak akan pernah kembali, topologi ini tidak bisa promote lagi dari panel."
	wantP684 = "Promote sebelumnya di topologi ini sudah dikirim ke kandidat tetapi belum terbukti selesai (pekerjaan %s), " +
		"dan server kandidat itu sudah dihapus dari panel. Server itu mungkin sudah menjadi master yang bisa ditulisi, dan " +
		"panel tidak bisa membacanya lagi. Topologi ini tidak bisa promote lagi dari panel."
	wantP725 = "Sebelum menjalankan atau membongkar apa pun, baca Panduan, paragraf \"Batas yang sudah diketahui\", dan pastikan " +
		"dulu apa yang sedang dilakukan server kandidat itu. Bila server itu bisa ditulisi atau aplikasi menulis ke sana: " +
		"berhenti dan hubungi pengembang dbpanel. Membongkar topologi ini lalu menyalin ulang hanya boleh sesudah " +
		"pemeriksaan di paragraf itu lolos, misalnya karena server itu sudah mati untuk selamanya dan aplikasi tidak pernah " +
		"menulis ke sana."
	wantP726 = "Membongkar topologi lalu menyalin ulang, seperti di Panduan, tidak bisa dilakukan di sini: master topologi ini, " +
		"%s, adalah server tempat panel berjalan, yang tidak bisa dihapus dari panel. Pastikan dulu apa yang sedang " +
		"dilakukan server kandidat itu (Panduan, paragraf \"Batas yang sudah diketahui\"), lalu hubungi pengembang dbpanel."
	wantP685 = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja, tidak " +
		"ada promote yang masih berjalan di sana, dan agent-nya tidak melaporkan server itu ditahan, menyimpan catatan promote, atau dipin " +
		"karantina. Transaksi di server itu tidak dibandingkan. Pekerjaan ini digagalkan. Master yang terdaftar tetap " +
		"%[2]s; promote baru dimulai dari halaman master itu, dengan pemeriksaan yang biasa."
	wantP686 = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja dan tidak " +
		"ada promote yang masih berjalan di sana, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin " +
		"memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di " +
		"%[1]s tidak ikut ke master baru pada promote berikutnya."
	wantP687 = "Kandidat %[1]s sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja dan tidak " +
		"ada promote yang masih berjalan di sana, dan server itu dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan " +
		"ini digagalkan. Master yang terdaftar tetap %[2]s. Tulisan yang hanya ada di %[1]s tidak ikut ke master baru pada " +
		"promote berikutnya."
	wantP700 = "Sekarang server %s terbaca baca-saja."
	wantP701 = "Server %[1]s dulu kandidat promote yang sudah dikirim, lalu dilepas, dan sekarang MySQL-nya terbaca tidak " +
		"baca-saja penuh (read_only dan super_read_only tidak keduanya ON), jadi tulisan bisa masuk ke sana. Promote baru " +
		"ditolak supaya tidak ada dua server yang menerima tulisan. Buat server itu baca-saja di server %[1]s sendiri: " +
		"sudo dbpanel agent set-role quarantined (dalam beberapa detik agent membuatnya baca-saja, dan tulisan ke server " +
		"itu ditolak). Bila server itu sengaja dipakai sebagai server mandiri yang bukan bagian sistem ini lagi, hapus " +
		"server itu dari panel."
	wantP702 = "Server %s terbaca baca-saja saat promote itu ditutup, tetapi sekarang tidak bisa dibaca."
	wantP703 = "Server %s sekarang tercatat di panel sebagai master topologinya sendiri, jadi tulisan di sana tidak " +
		"menghalangi promote di topologi ini."
	wantP704 = "Selesaikan dulu server %[2]s seperti di atas, lalu tekan tombol promote itu lagi. Bila master %[1]s " +
		"masih terkunci dan halaman pekerjaan promote yang menguncinya menawarkan \"Buka master\" atau \"Buka kunci " +
		"promote\", tombol itu membukanya. Bila tombol itu tidak ada: " + wantRootUnlockIf
	wantP688 = "Bila master %s masih terkunci, muat ulang halaman pekerjaan ini: langkah untuk membukanya ada di sana."
	wantP690 = "Promote itu promote terencana: master %s dikunci untuknya, dan selama masih terkunci aplikasi tidak bisa " +
		"menulis. " + wantRootUnlockIf
	wantRootUnlockIf = "Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya " +
		"sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca " +
		"baca-saja di server kandidat itu sendiri, atau host-nya mati."
	wantP691 = "Keadaan promote sebelumnya tidak bisa dibaca dari penyimpanan panel sekarang, jadi belum diketahui apa " +
		"yang bisa dilakukan. Muat ulang halaman ini sebentar lagi; jangan mulai pekerjaan baru atau membuka master " +
		"berdasarkan halaman ini."
	wantP695 = "Kandidat %[1]s sudah dilepas dari topologi ini, dan kunci master %[2]s tidak bisa dibuka dari panel " +
		"sekarang: %[1]s memegang transaksi yang tidak ada di %[2]s, tidak baca-saja, atau salah satu server tidak bisa " +
		"dibaca. " + wantRootUnlockIf + " Transaksi yang hanya ada di %[1]s tidak ikut ke %[2]s."
	wantP696 = "Server %s dulu kandidat promote yang sudah dikirim, lalu dilepas. Tulisan yang dibuat di server itu tetap " +
		"tertinggal di sana dan tidak ada di master baru. Centang persetujuan itu untuk melanjutkan promote."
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
			want := fmt.Sprintf(wantP683, "cand") + " " + wantP725
			if !emergency {
				want += " " + fmt.Sprintf(wantP690, "db-master")
			}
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

// The master on the panel's own host cannot be deleted, so the text does not
// offer to dismantle the topology.
func TestDetachedPromoteMasterIsPanelHost(t *testing.T) {
	g, id := detachedSent(t, true)
	g.e.r.d.LocalServerID = g.m.id
	want := fmt.Sprintf(wantP683, "cand") + " " + fmt.Sprintf(wantP726, "db-master")
	if got := g.e.r.DetachedPromoteText(id); got != want {
		t.Fatalf("DetachedPromoteText = %q\nwant %q", got, want)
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
	want := fmt.Sprintf(wantP684, id) + " " + wantP725 + " " + fmt.Sprintf(wantP690, "db-master")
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
			if !strings.HasPrefix(tc.name, "writable") && err.Error() != fmt.Sprintf(wantP683, "cand")+" "+wantP725 {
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

// ownGTID is masterGTID plus one transaction of the candidate's own.
const ownGTID = masterGTID + ",99999999-0000-0000-0000-000000000009:1"

// settled is a detached, sent promote settled from the candidate reading cs
// with its role pinned pin.
func settled(t *testing.T, emergency bool, cs proto.MySQLStatus, pin string) (*promoteRig, string) {
	t.Helper()
	g, id := detachedSent(t, emergency)
	g.back(cs, pin)
	g.e.r.SettleDetachedPromote(context.Background(), g.m.id)
	if emergency {
		g.h.set(g.m.id, monitor.View{Status: monitor.Status{Code: monitor.StatusAgentOffline}, ReceivedAt: time.Now(),
			Snap: &proto.HealthSnapshot{MySQLOK: true, GTIDExecuted: masterGTID}})
	}
	if got := g.promotion().Status; got != promotionFailed {
		t.Fatalf("promotion = %s, want settled", got)
	}
	return g, id
}

// After a planned settle a candidate holding transactions of its own gets no
// decision box: every button of it would be refused. The job page's read
// names root's command instead.
func TestSettledDetachedShowsNoDecisionBox(t *testing.T) {
	for _, pin := range []string{store.RoleQuarantined, store.RoleUnassigned} {
		t.Run(pin, func(t *testing.T) {
			cs := lockedRO()
			cs.GTIDExecuted = ownGTID
			g, id := settled(t, false, cs, pin)
			box, err := g.e.r.UnsentDecision(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(wantP695, "cand", "db-master"); box.Show || box.RootOnly != want {
				t.Fatalf("box = %+v\nwant root only %q", box, want)
			}
			// No refusal may point at "Buka kunci promote".
			if _, known := g.e.r.UnsentBoxState(id); known {
				t.Fatal("box state noted as known")
			}
		})
	}
	t.Run("master unreadable", func(t *testing.T) {
		g, id := settled(t, false, lockedRO(), store.RoleReplica)
		g.offline(g.m)
		box, err := g.e.r.UnsentDecision(context.Background(), id)
		if err != nil || box.RootOnly != fmt.Sprintf(wantP695, "cand", "db-master") {
			t.Fatalf("box = %+v, %v", box, err)
		}
	})
}

// "Buka kunci promote" of the settled job works with the candidate detached.
func TestSettledDetachedUnlockWorks(t *testing.T) {
	for _, pin := range []string{store.RoleReplica, store.RoleUnassigned} {
		t.Run(pin, func(t *testing.T) {
			g, id := settled(t, false, lockedRO(), pin)
			e := g.e
			box, err := e.r.UnsentDecision(context.Background(), id)
			if err != nil || box.Show || box.RootOnly != "" || !e.r.UnlockLockOffered(id) {
				t.Fatalf("box = %+v, %v: want the unlock button alone", box, err)
			}
			mark := g.m.mark()
			out, err := e.r.UnlockPromoteLock(context.Background(), id)
			if err != nil || out != UnlockOpened {
				t.Fatalf("UnlockPromoteLock = %v, %v", out, err)
			}
			if !slices.Contains(g.m.cmds(mark), "mysql.unlockPromote") {
				t.Fatal("the master was not asked to unlock")
			}
			var p proto.UnlockPromoteParams
			g.m.params("mysql.unlockPromote", &p)
			if p.Candidate.Host != "10.0.0.2" || p.Candidate.User != g.topo.ReplUser || p.Candidate.Password == "" ||
				!p.Candidate.Verify {
				t.Fatalf("candidate credential = %s@%s verify=%v", p.Candidate.User, p.Candidate.Host, p.Candidate.Verify)
			}
			if st := e.storedState(id); !st.LockUnlocked {
				t.Fatal("unlock not recorded")
			}
			_, err = e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id})
			if _, locked := errors.AsType[*LockStandsError](err); locked {
				t.Fatalf("StartPromote after the unlock = %v", err)
			}
		})
	}
}

// A candidate settled as held or quarantined is named on the promote view,
// and a new promote needs the consent tick unless its status proves it holds
// nothing of its own.
func TestNewPromoteAfterHeldSettleNeedsConsent(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		set  func(g *promoteRig, cs proto.MySQLStatus)
		need bool
	}{
		{"nothing of its own", func(g *promoteRig, cs proto.MySQLStatus) {}, false},
		{"record, not opened, nothing of its own", func(g *promoteRig, cs proto.MySQLStatus) {
			cs.PromoteOldSource, cs.OpenProved = "10.0.0.1:3306", &no
			g.c.reply("mysql.status", cs)
		}, false},
		{"open proved", func(g *promoteRig, cs proto.MySQLStatus) {
			cs.PromoteOldSource, cs.OpenProved = "10.0.0.1:3306", &yes
			g.c.reply("mysql.status", cs)
		}, true},
		{"record without proof field", func(g *promoteRig, cs proto.MySQLStatus) {
			cs.PromoteOldSource = "10.0.0.1:3306"
			g.c.reply("mysql.status", cs)
		}, true},
		{"own transactions", func(g *promoteRig, cs proto.MySQLStatus) {
			cs.GTIDExecuted = ownGTID
			g.c.reply("mysql.status", cs)
		}, true},
		{"empty set", func(g *promoteRig, cs proto.MySQLStatus) {
			cs.GTIDExecuted = ""
			g.c.reply("mysql.status", cs)
		}, true},
		{"status fails", func(g *promoteRig, _ proto.MySQLStatus) { g.c.fail("mysql.status", "MySQL tidak menjawab") }, true},
		{"offline", func(g *promoteRig, _ proto.MySQLStatus) { g.offline(g.c) }, true},
		{"master never reported", func(g *promoteRig, _ proto.MySQLStatus) { g.offline(g.m) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := lockedRO()
			cs.HeldSince = 1796000000
			g, id := settled(t, true, cs, store.RoleReplica)
			tc.set(g, cs)
			v, err := g.e.r.PromoteView(context.Background(), g.m.id)
			if err != nil {
				t.Fatal(err)
			}
			unread := tc.name == "status fails" || tc.name == "offline"
			notice := fmt.Sprintf(wantP686, "cand", "db-master") + " " + fmt.Sprintf(wantP700, "cand")
			want := fmt.Sprintf(wantP696, "cand")
			if unread {
				notice = fmt.Sprintf(wantP686, "cand", "db-master") + " " + fmt.Sprintf(wantP702, "cand")
				want = fmt.Sprintf(wantP702, "cand") + " " + want
			}
			if v.Former == nil || v.Former.JobID != id || v.Former.Text != notice || v.Former.Refusal != "" ||
				v.Former.NeedsAck != tc.need {
				t.Fatalf("former = %+v, want needs ack %v", v.Former, tc.need)
			}
			p := g.emergencyToB()
			if tc.need {
				if _, err := g.e.r.StartPromote(context.Background(), p); err == nil || err.Error() != want {
					t.Fatalf("StartPromote without the tick = %v\nwant %s", err, want)
				}
				p.AcceptFormer = true
			}
			nid, err := g.e.r.StartPromote(context.Background(), p)
			if err != nil {
				t.Fatalf("StartPromote: %v", err)
			}
			g.e.waitIdle(nid)
		})
	}
}

// A new promote that failed before sending does not drop the notice.
func TestHeldSettleNoticeSurvivesFailedPromote(t *testing.T) {
	cs := lockedRO()
	cs.HeldSince, cs.GTIDExecuted = 1796000000, ownGTID
	g, id := settled(t, true, cs, store.RoleQuarantined)
	if _, err := g.e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromoteEmergency,
		OldMasterServerID: g.m.id, NewMasterServerID: g.b.id, StartedAt: time.Now(), Status: promotionFailed}); err != nil {
		t.Fatal(err)
	}
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil || v.Former == nil || v.Former.JobID != id || !v.Former.NeedsAck {
		t.Fatalf("former = %+v, %v", v.Former, err)
	}
	// Ulangi of a promote of its own is never held back by it.
	if f, err := g.e.r.formerCandidate(g.topo); err != nil || f == nil {
		t.Fatalf("formerCandidate = %+v, %v", f, err)
	}
}

func TestNoFormerNoticeAfterPlainSettle(t *testing.T) {
	g, _ := settled(t, true, lockedRO(), store.RoleReplica)
	v, err := g.e.r.PromoteView(context.Background(), g.m.id)
	if err != nil || v.Former != nil {
		t.Fatalf("former = %+v, %v", v.Former, err)
	}
}

func TestDetachedUnprovenForDeleteDialog(t *testing.T) {
	g, _ := detachedSent(t, true)
	if !g.e.r.DetachedUnproven(g.c.id) || g.e.r.DetachedUnproven(g.b.id) {
		t.Fatal("want the detached candidate alone")
	}
	g.back(lockedRO(), store.RoleReplica)
	g.e.r.SettleDetachedPromote(context.Background(), g.m.id)
	if g.e.r.DetachedUnproven(g.c.id) {
		t.Fatal("still unproven after the settle")
	}
}

// A store that cannot be read never brings the old text back.
func TestDetachedPromoteTextStoreError(t *testing.T) {
	g, id := detachedSent(t, true)
	g.e.st.Close()
	if got := g.e.r.DetachedPromoteText(id); got != wantP691 {
		t.Fatalf("DetachedPromoteText = %q", got)
	}
}

// A former candidate read writable now refuses the new promote, tick or not;
// read_only alone is writable too. Deleting it from the panel ends the
// notice and the tick.
func TestWritableFormerCandidateRefusesPromote(t *testing.T) {
	for _, superOnly := range []bool{false, true} {
		t.Run(fmt.Sprint("read_only kept=", superOnly), func(t *testing.T) {
			cs := lockedRO()
			cs.HeldSince = 1796000000
			g, _ := settled(t, true, cs, store.RoleReplica)
			cs.ReadOnly, cs.SuperReadOnly = superOnly, false
			g.c.reply("mysql.status", cs)
			v, err := g.e.r.PromoteView(context.Background(), g.m.id)
			want := fmt.Sprintf(wantP701, "cand")
			if err != nil || v.Former == nil || v.Former.Refusal != want || v.Former.NeedsAck ||
				v.Former.Text != fmt.Sprintf(wantP686, "cand", "db-master") {
				t.Fatalf("former = %+v, %v", v.Former, err)
			}
			for _, ticked := range []bool{false, true} {
				p := g.emergencyToB()
				p.AcceptFormer = ticked
				if _, err := g.e.r.StartPromote(context.Background(), p); err == nil || err.Error() != want {
					t.Fatalf("StartPromote ticked=%v = %v\nwant %s", ticked, err, want)
				}
			}
			if err := g.e.st.DeleteServer(g.c.id); err != nil {
				t.Fatal(err)
			}
			v, err = g.e.r.PromoteView(context.Background(), g.m.id)
			if err != nil || v.Former != nil {
				t.Fatalf("after the delete former = %+v, %v", v.Former, err)
			}
			nid, err := g.e.r.StartPromote(context.Background(), g.emergencyToB())
			if err != nil {
				t.Fatalf("StartPromote after the delete: %v", err)
			}
			g.e.waitIdle(nid)
		})
	}
}

// formerHeld plants a promote to a detached server "old", settled as held,
// and returns that server's agent, read-only with nothing of its own.
func (g *promoteRig) formerHeld(t *testing.T) *fakeAgent {
	t.Helper()
	e := g.e
	x := e.agent("old", "10.0.0.9")
	x.reply("mysql.status", lockedRO())
	const id = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"
	promID, err := e.st.AddPromotion(store.Promotion{TopologyID: g.topo.ID, Mode: proto.PromoteEmergency,
		OldMasterServerID: g.m.id, NewMasterServerID: x.id, StartedAt: time.Now(), Status: promotionFailed, JobID: id})
	if err != nil {
		t.Fatal(err)
	}
	e.storeOldJob(id, KindPromoteEmergency, g.m.id, g.topo.ID, plannedSteps(), jobState{MasterServerID: g.m.id,
		CandidateServerID: x.id, PromotionID: promID, DetachedSettled: detachedHeld, DetachedCandidate: "old"},
		0, store.JobFailed)
	return x
}

func writable() proto.MySQLStatus {
	cs := lockedRO()
	cs.ReadOnly, cs.SuperReadOnly = false, false
	return cs
}

// The writable refusal in planned mode names what reopens the old master.
var wantWritablePlanned = fmt.Sprintf(wantP701, "old") + " " + fmt.Sprintf(wantP704, "db-master", "old")

func TestWritableFormerCandidateRefusesRetry(t *testing.T) {
	for _, isWritable := range []bool{true, false} {
		t.Run(fmt.Sprint("writable=", isWritable), func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			x := g.formerHeld(t)
			id := g.failedAtCatchUp(t)
			if isWritable {
				x.reply("mysql.status", writable())
			}
			g.c.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
				Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
			confirmed := e.storedState(id).ConfirmedAt
			marks := markAll(e)
			err := e.r.Retry(id, JobAck{Confirmed: true, BackupAck: true})
			if isWritable {
				if err == nil || err.Error() != wantWritablePlanned {
					t.Fatalf("Retry = %v\nwant %s", err, wantWritablePlanned)
				}
				wantRetryStays(t, e, id, marks, confirmed)
				return
			}
			if err != nil {
				t.Fatalf("Retry: %v", err)
			}
			e.waitJob(id, store.JobSucceeded)
			e.waitIdle(id)
		})
	}
}

func TestWritableFormerCandidateRefusesContinue(t *testing.T) {
	for _, isWritable := range []bool{true, false} {
		t.Run(fmt.Sprint("writable=", isWritable), func(t *testing.T) {
			c := newContinueRig(t)
			x := c.formerHeld(t)
			c.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
				return proto.PromoteResult{GTIDExecuted: ownCandidateGTID, ServerUUID: targetUUID, Mode: proto.PromotePlanned}, nil
			})
			if isWritable {
				x.reply("mysql.status", writable())
			}
			err := c.cont(1)
			if !isWritable {
				if err != nil {
					t.Fatalf("ContinueUnsent: %v", err)
				}
				c.e.waitJob(c.id, store.JobSucceeded)
				c.e.waitIdle(c.id)
				return
			}
			if err == nil || err.Error() != wantWritablePlanned {
				t.Fatalf("ContinueUnsent = %v\nwant %s", err, wantWritablePlanned)
			}
			if c.c.count("mysql.promote") != 0 {
				t.Fatal("mysql.promote was sent")
			}
			// The step the text names reopens the locked master.
			c.holdAnswers(ownCandidateGTID)
			c.m.reply("mysql.unlockPromote", nil) // it accepts the held set
			c.jobForBox = c.id
			if box := c.decision(); !box.Show {
				t.Fatalf("box = %+v, want offered", box)
			}
			out, err := c.e.r.OpenMaster(context.Background(), c.id, "admin", 1)
			if err != nil || out != UnlockOpened || c.m.count("mysql.unlockPromote") != 1 {
				t.Fatalf("OpenMaster = %v, %v", out, err)
			}
		})
	}
}

// A former candidate that is now the recorded master of another topology is
// that topology's master: no refusal and no tick.
func TestFormerCandidateNowAnotherMaster(t *testing.T) {
	for _, emergency := range []bool{true, false} {
		t.Run(fmt.Sprintf("emergency=%v", emergency), func(t *testing.T) {
			cs := lockedRO()
			cs.HeldSince = 1796000000
			g, id := settled(t, emergency, cs, store.RoleReplica)
			e := g.e
			if !emergency {
				if out, err := e.r.UnlockPromoteLock(context.Background(), id); err != nil || out != UnlockOpened {
					t.Fatalf("UnlockPromoteLock = %v, %v", out, err)
				}
				g.h.set(g.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
			}
			enc, err := e.box.Seal([]byte(replPW))
			if err != nil {
				t.Fatal(err)
			}
			other, err := e.st.CreateTopology(g.c.id, "dbpanel_cek", enc, "10.0.0.2", 3306)
			if err != nil {
				t.Fatal(err)
			}
			rep := e.agent("rep-other", "10.0.0.8")
			if _, err := e.st.AddReplica(other.ID, rep.id, nil); err != nil {
				t.Fatal(err)
			}
			g.back(writable(), store.RoleMaster)
			v, err := e.r.PromoteView(context.Background(), g.m.id)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(wantP686, "cand", "db-master") + " " + fmt.Sprintf(wantP703, "cand")
			if v.Former == nil || v.Former.Text != want || v.Former.Refusal != "" || v.Former.NeedsAck {
				t.Fatalf("former = %+v", v.Former)
			}
			p := PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.b.id, Mode: proto.PromotePlanned,
				AcceptUnreachable: []int64{g.d.id}}
			if emergency {
				p = g.emergencyToB()
			} else {
				g.b.reply("mysql.waitSynced", proto.WaitSyncedResult{Synced: true, Executed: masterGTID,
					Status: proto.ReplicaStatus{IORunning: "Yes", SQLRunning: "Yes"}})
				g.b.statusUUID = targetUUID
				g.b.reply("mysql.ensureCheckAccount", proto.EnsureCheckAccountResult{Created: true, LoginOK: true})
				g.b.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
					return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromotePlanned}, nil
				})
				g.b.reply("mysql.inventory", proto.ConnectResult{Status: proto.MySQLStatus{Version: "8.4.3", Series: "8.4"},
					Databases: masterDBs})
			}
			nid, err := e.r.StartPromote(context.Background(), p)
			if err != nil {
				t.Fatalf("StartPromote: %v", err)
			}
			e.waitIdle(nid)
		})
	}
}
