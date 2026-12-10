package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The box of a sent, unfinished promote whose candidate reads writable
// (Task D16b). The texts are written out here, letter for letter, not taken
// from the code.

const (
	extraGTID = masterUUID + ":1-130" // the master has 10 more than masterGTID
	candOnly  = targetUUID + ":1-4"   // four transactions of the candidate's own
	bothGTID  = masterGTID + "," + candOnly

	wantP143a  = `Dua server sekarang bisa ditulis: db-master (master, dibuka lagi sesudah promote ini dikirim) dan cand (kandidat, dibuka oleh promote ini). `
	wantP143tt = `Dua server sekarang bisa ditulis: db-master (master) dan cand (kandidat promote ini). Agent cand tidak bisa membuktikan bahwa promote ini yang membuka server itu, jadi promote ini tidak bisa diteruskan. `
	wantP143ua = `Kandidat cand bisa ditulis. Master db-master tidak bisa dibaca sekarang; terakhir terbaca, ia bisa ditulis lagi sesudah promote ini dikirim. `
	wantP143ka = `Kandidat cand bisa ditulis. Master db-master sekarang tidak bisa ditulis aplikasi, tetapi memuat 10 transaksi yang tidak ada di kandidat. `
	wantP197a  = `Kandidat cand bisa ditulis. Master db-master sekarang tidak bisa ditulis aplikasi, tetapi isinya belum bisa dibandingkan dengan kandidat: master itu mungkin memuat transaksi yang tidak ada di kandidat. `

	wantEvA  = `Hanya db-master yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data. `
	wantEvB  = `Hanya cand yang memuat transaksi yang tidak ada di server satunya: "Teruskan promote" tidak meninggalkan data. `
	wantEvC  = `Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data. `
	wantEvD  = `Isi kedua server belum bisa dibandingkan. `
	wantEvE  = `cand memuat 4 transaksi yang tidak ada di db-master: "Batalkan promote" meninggalkannya di server itu sampai di-Resync. Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih: promote ini bisa dituntaskan sesudah master db-master dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini". `
	wantP195 = `Saat dibaca tadi, kedua server memuat transaksi yang sama: tidak ada transaksi yang hanya ada di salah satunya. Keduanya masih bisa ditulis, jadi tulisan yang masuk sesudah pembacaan itu hanya ada di server yang menerimanya. `

	wantW1 = `"Batalkan promote" belum ditawarkan: agent master db-master melaporkan kunci promote masih berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi. `
	wantW2 = `"Batalkan promote" belum ditawarkan: agent master db-master tidak melaporkan keadaan kunci promotenya. Bila agent itu versi lama, perbarui; bila berkas kuncinya tidak terbaca, hubungi administrator MySQL. Lalu buka halaman ini lagi. `
	wantPp = `"Batalkan promote" tidak ditawarkan: cand sudah menyelesaikan promote di sisinya. `
	wantPv = `"Batalkan promote" tidak ditawarkan: agent cand versi lama. Perbarui agent itu, lalu buka halaman ini lagi. `
	wantPq = `"Batalkan promote" tidak ditawarkan: master db-master tidak bisa ditulis aplikasi. Membatalkan berarti tidak ada server yang bisa ditulis aplikasi. `
	wantPm = `"Batalkan promote" tidak ditawarkan selagi master db-master tidak bisa dibaca: bila master itu mati, sesudahnya tidak ada server yang menerima tulisan. Untuk membatalkan, buat master itu terbaca lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka halaman ini lagi; selama itu cand tetap menerima tulisan. `

	wantPinQ = `Tidak ada tindakan yang ditawarkan di sini: cand dipin karantina di servernya, dan agent-nya menolak perintah promote maupun perintah tahan pada server karantina. Agent itu mengunci cand baca-saja dalam beberapa detik; sesudah itu tekan "Ulangi dari tahap ini" dan ikuti jawabannya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL. `
	wantPinU = `Tidak ada tindakan yang ditawarkan di sini: pin peran cand terbaca tanpa peran (unassigned), bukan replika, dan agent-nya menolak perintah promote maupun perintah tahan pada server yang tidak berpin replika. Untuk memilih di halaman ini: jalankan di server itu sudo dbpanel agent set-role replica, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL. `
	wantPinR = `Tidak ada tindakan yang ditawarkan di sini: pin peran cand terbaca tidak terbaca, bukan replika, dan agent-nya menolak perintah promote maupun perintah tahan pada server yang tidak berpin replika. Untuk memilih di halaman ini: jalankan di server itu sudo dbpanel agent set-role replica, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL. `

	wantClose  = `Panel tidak memilih sendiri dan tidak mengubah apa pun.`
	wantChoose = ` Pilih tindakan di bawah.`

	// P144 (D15, made to work by D17): the button and the dialog of "Batalkan promote".
	wantP144Btn = `Batalkan promote: kunci lagi cand`
	wantP144Dlg = `Kunci lagi cand dan batalkan promote ini? cand menjadi baca-saja dan replikasinya ditahan. Master tetap db-master. Tulisan yang hanya ada di cand tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.`

	wantP145Btn   = `Teruskan promote ke cand`
	wantP145Dlg   = `Teruskan promote ke cand? db-master dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke db-master sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	wantP145Tick  = `Saya mengerti aplikasi yang masih menulis ke db-master akan terhenti.`
	wantP145DlgU  = `Teruskan promote ke cand? db-master dikarantina begitu agent-nya tersambung lagi, dan sampai saat itu masih bisa menerima tulisan. Tulisan yang masuk ke db-master sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	wantP145DlgK  = `Teruskan promote ke cand? 10 transaksi yang hanya ada di db-master tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	wantP145TickK = `Saya mengerti 10 transaksi itu tidak ada di master baru.`
	wantP198Dlg   = `Teruskan promote ke cand? Isi db-master belum bisa dibandingkan dengan kandidat: transaksi yang hanya ada di db-master, bila ada, tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	wantP198Tick  = `Saya mengerti transaksi yang hanya ada di db-master tidak ada di master baru.`

	wantP181 = `Master lama db-master hidup lagi dan bisa ditulis. "Ulangi dari tahap ini" menuntaskan promote ke cand, lalu mengkarantina db-master: tulisan yang masuk ke db-master sejak ia hidup lagi tidak ada di master baru, dan sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent db-master menolak karantina itu, pekerjaan ini berhenti "selesai sebagian" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari tahap ini".`
	wantP199 = `Panel tidak bisa menentukan keadaan master db-master dari pembacaannya sendiri, jadi promote ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang diubah. Tekan "Ulangi dari tahap ini" lagi. Bila kalimat ini tetap tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini.`
	wantP278 = `Promote ini tidak dikirim lagi: panel tidak memilih sendiri. Kotak di halaman pekerjaan ini menjelaskan keadaan dan tindakan yang tersedia. Tidak ada yang dikirim dan tidak ada yang diubah.`
	wantP279 = `Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak diteruskan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana.`

	wantP159Head = `Kandidat cand bisa ditulis, tetapi promote ini tidak diteruskan: `
	wantP159Tail = ` Tidak ada yang diubah. `
	wantTail1    = `Master db-master tidak bisa dibaca panel sekarang (agent-nya tidak tersambung, atau MySQL-nya tidak menjawab). Sesudah master itu terbaca lagi, tekan "Ulangi dari tahap ini" lagi.`
	wantTail2    = `Agent cand versi lama. Perbarui agent itu, lalu tekan "Ulangi dari tahap ini" lagi.`
	wantTail3    = `Master db-master terkunci untuk aplikasi saja (read_only aktif, super_read_only mati). Hubungi administrator MySQL dan bacakan kalimat di atas: promote ini bisa dituntaskan sesudah master db-master dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini".`
	wantTail4    = `Tekan "Ulangi dari tahap ini" lagi sebentar lagi; bila tetap ditolak, bacakan kalimat agent di atas kepada administrator MySQL.`
)

// reads scripts what the two servers answer when the sent box reads them.
type reads struct {
	candGTID   string
	candReq    *bool // PromoteRequest; nil: an agent of 0.2.0
	candProved *bool // OpenProved
	masterRO   bool
	masterSRO  bool
	masterGTID string
	masterDown bool  // the old master does not answer
	lock       *bool // PromoteLockStanding
}

// sentRig is a sent, partial promote of g whose agent job ended.
type sentRig struct {
	*promoteRig
	id string
}

func newSentRig(t *testing.T, emergency bool) *sentRig {
	t.Helper()
	g := newPromoteRig(t)
	g.e.r.sentReuse = 0
	g.e.r.sentReadBound = 300 * time.Millisecond
	id, _, release := g.sentUnanswered(t, emergency)
	close(release)
	g.e.waitFor("agent job ended", func() bool {
		s, ok := g.c.jobs.Status(g.c.lastJob())
		return ok && s.State != "running"
	})
	return &sentRig{g, id}
}

// reads scripts the candidate (writable) and the old master.
func (s *sentRig) reads(o reads) {
	s.e.t.Helper()
	if o.candGTID == "" {
		o.candGTID = masterGTID
	}
	if o.masterGTID == "" {
		o.masterGTID = masterGTID
	}
	s.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: o.candGTID, ReadOnly: false,
		TLSAvailable: true, PromoteRequest: o.candReq, OpenProved: o.candProved})
	s.m.mu.Lock()
	s.m.silent = nil
	s.m.mu.Unlock()
	if o.masterDown {
		s.m.on("mysql.status", func(json.RawMessage) (any, error) { return nil, &commands.ParamError{Msg: "MySQL mati"} })
		return
	}
	s.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: o.masterGTID, ReadOnly: o.masterRO,
		SuperReadOnly: o.masterSRO, TLSAvailable: true, PromoteLockStanding: o.lock})
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

// pin sets the live report of server fa: its role pin, source pin and pin error.
func (s *sentRig) pin(fa *fakeAgent, role, source, pinErr string) {
	v := replicaView(masterGTID, masterGTID)
	v.Snap.RolePin, v.Snap.SourcePin, v.Snap.PinError = role, source, pinErr
	s.h.set(fa.id, v)
}

func (s *sentRig) job() (store.Job, jobState) {
	s.e.t.Helper()
	j, _, err := s.e.st.GetJob(s.id)
	if err != nil {
		s.e.t.Fatal(err)
	}
	var st jobState
	if err := json.Unmarshal([]byte(j.ParamsJSON), &st); err != nil {
		s.e.t.Fatal(err)
	}
	return j, st
}

func (s *sentRig) box() SentBoxView {
	s.e.t.Helper()
	v, err := s.e.r.SentBox(context.Background(), s.id)
	if err != nil {
		s.e.t.Fatalf("SentBox: %v", err)
	}
	return v
}

// evidence stores the evidence of Perilaku 3 on the job.
func (s *sentRig) evidence() {
	s.e.setState(s.id, func(st *jobState) { at := time.Now(); st.OldMasterOpenedAt = &at })
}

// TestSentInBuiltFromReads: every row of oldMasterRead from the reads of
// the old master (pin, source of the quarantine, flags, no answer), Proved,
// Evidence, the GTID difference both ways, and the candidate's pin from the
// live report only.
func TestSentInBuiltFromReads(t *testing.T) {
	s := newSentRig(t, false)
	j, st := s.job()
	cs := proto.MySQLStatus{Port: 3306, GTIDExecuted: masterGTID, PromoteRequest: no()}
	ms := func(ro, sro bool, gtid string) proto.MySQLStatus {
		return proto.MySQLStatus{Port: 3306, GTIDExecuted: gtid, ReadOnly: ro, SuperReadOnly: sro}
	}
	in := func(cs, ms proto.MySQLStatus, merr error) sentIn { return s.e.r.sentInputs(j, st, cs, ms, merr).in }

	// The rows, from the old master's live pin and its flags.
	rows := []struct {
		name string
		pin  [3]string // role, source, error ("": no live report of the master)
		ms   proto.MySQLStatus
		err  error
		want oldMasterRead
	}{
		{"quarantined for another server, no newer promotion", [3]string{"quarantined", "10.9.9.9:3306", ""}, ms(true, true, masterGTID), nil, omQuarantinedUnmatched},
		{"quarantined, source unknown", [3]string{"quarantined", "", ""}, ms(true, true, masterGTID), nil, omQuarantinedUnmatched},
		{"quarantined elsewhere beats unreadable", [3]string{"quarantined", "10.9.9.9:3306", ""}, proto.MySQLStatus{}, errors.New("x"), omQuarantinedUnmatched},
		{"quarantined for the candidate, port 0 reads 3306", [3]string{"quarantined", "10.0.0.2:3306", ""}, ms(true, true, masterGTID), nil, omQuarantinedForCandidate},
		{"unreadable", [3]string{}, proto.MySQLStatus{}, errors.New("x"), omUnreadable},
		{"unreadable beats quarantined for the candidate", [3]string{"quarantined", "10.0.0.2:3306", ""}, proto.MySQLStatus{}, errors.New("x"), omUnreadable},
		{"quarantined for the candidate", [3]string{"quarantined", "10.0.0.2:3306", ""}, ms(true, true, masterGTID), nil, omQuarantinedForCandidate},
		{"writable", [3]string{}, ms(false, false, masterGTID), nil, omWritable},
		{"read_only OFF with super_read_only ON is writable", [3]string{}, ms(false, true, masterGTID), nil, omWritable},
		{"both flags ON", [3]string{}, ms(true, true, masterGTID), nil, omBothOn},
		{"applications only", [3]string{}, ms(true, false, masterGTID), nil, omAppsOnly},
		{"a pin error is no quarantine", [3]string{"quarantined", "10.9.9.9:3306", "tidak terbaca"}, ms(true, true, masterGTID), nil, omBothOn},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			if c.pin[0] == "" {
				s.h.set(s.m.id, monitor.View{})
			} else {
				s.pin(s.m, c.pin[0], c.pin[1], c.pin[2])
			}
			if got := in(cs, c.ms, c.err).OldMaster; got != c.want {
				t.Fatalf("OldMaster = %d, want %d", got, c.want)
			}
		})
	}
	s.h.set(s.m.id, monitor.View{})

	// Planned or emergency, and the evidence of Perilaku 3.
	if got := in(cs, ms(true, true, masterGTID), nil); !got.Planned || got.Evidence {
		t.Fatalf("planned job without evidence: %+v", got)
	}
	s.evidence()
	j, st = s.job()
	if got := in(cs, ms(true, true, masterGTID), nil); !got.Evidence {
		t.Fatalf("evidence stored: %+v", got)
	}

	// Proved: OpenProved, a candidate pinned master, an agent of 0.2.0.
	if in(cs, ms(true, true, masterGTID), nil).Proved {
		t.Fatal("proved without OpenProved, master pin or old agent")
	}
	pc := cs
	pc.OpenProved = yes()
	if !in(pc, ms(true, true, masterGTID), nil).Proved {
		t.Fatal("OpenProved true is proved")
	}
	pc.OpenProved = no()
	if in(pc, ms(true, true, masterGTID), nil).Proved {
		t.Fatal("OpenProved false is not proved")
	}
	old := cs
	old.PromoteRequest = nil
	if got := in(old, ms(true, true, masterGTID), nil); !got.Proved || !got.CandidateOld {
		t.Fatalf("a 0.2.0 agent counts proved: %+v", got)
	}
	s.pin(s.c, "master", "", "")
	if got := in(cs, ms(true, true, masterGTID), nil); !got.Proved || got.CandidatePin != "master" {
		t.Fatalf("pin master is proved: %+v", got)
	}

	// The candidate's pin: the four words, from a live report only.
	for _, w := range []string{"master", "replica", "quarantined", "unassigned"} {
		s.pin(s.c, w, "", "")
		if got := in(cs, ms(true, true, masterGTID), nil).CandidatePin; got != w {
			t.Fatalf("live pin %q: CandidatePin = %q", w, got)
		}
	}
	for name, p := range map[string][3]string{
		"a pin error":     {"", "", "pin tidak terbaca"},
		"a pin error too": {"replica", "", "rusak"},
		"an unknown word": {"gembala", "", ""},
	} {
		s.pin(s.c, p[0], p[1], p[2])
		if got := in(cs, ms(true, true, masterGTID), nil).CandidatePin; got != "" {
			t.Fatalf("%s: CandidatePin = %q, want \"\" (P196 second form)", name, got)
		}
	}
	// No word about the pin: no live report, or one that keeps no pin: replica.
	s.h.set(s.c.id, monitor.View{})
	if got := in(cs, ms(true, true, masterGTID), nil).CandidatePin; got != "replica" {
		t.Fatalf("no live report: CandidatePin = %q, want replica", got)
	}
	s.pin(s.c, "", "", "")
	if got := in(cs, ms(true, true, masterGTID), nil).CandidatePin; got != "replica" {
		t.Fatalf("a report with no pin and no pin error: CandidatePin = %q, want replica", got)
	}
	stale := replicaView(masterGTID, masterGTID)
	stale.Snap.RolePin = "unassigned"
	stale.ReceivedAt = time.Now().Add(-24 * time.Hour)
	s.h.set(s.c.id, stale)
	if got := in(cs, ms(true, true, masterGTID), nil).CandidatePin; got != "replica" {
		t.Fatalf("a report older than the stale bound says nothing: CandidatePin = %q, want replica", got)
	}
	s.h.set(s.c.id, monitor.View{})

	// The difference of the GTID sets both ways; unreadable is -1.
	for _, c := range []struct {
		cand, master string
		m, c         int
	}{
		{masterGTID, masterGTID, 0, 0},
		{masterGTID, extraGTID, 10, 0},
		{bothGTID, masterGTID, 0, 4},
		{bothGTID, extraGTID, 10, 4},
		{"???", masterGTID, -1, -1},
		{masterGTID, "???", -1, -1},
	} {
		c1 := cs
		c1.GTIDExecuted = c.cand
		got := in(c1, ms(true, true, c.master), nil)
		if got.OnlyMasterHas != c.m || got.OnlyCandHas != c.c {
			t.Fatalf("cand %q master %q: %d/%d, want %d/%d", c.cand, c.master, got.OnlyMasterHas, got.OnlyCandHas, c.m, c.c)
		}
	}
	if got := in(cs, proto.MySQLStatus{}, errors.New("x")); got.OnlyMasterHas != -1 || got.OnlyCandHas != -1 {
		t.Fatalf("an old master that did not answer: %d/%d, want -1/-1", got.OnlyMasterHas, got.OnlyCandHas)
	}

	// The lock of the old master's agent is passed on as it says it.
	m1 := ms(true, true, masterGTID)
	m1.PromoteLockStanding = no()
	if got := in(cs, m1, nil).LockStanding; got == nil || *got {
		t.Fatalf("LockStanding = %v, want false", got)
	}
	if got := in(cs, ms(true, true, masterGTID), nil).LockStanding; got != nil {
		t.Fatalf("LockStanding = %v, want nil", got)
	}
}

// boxText is the text of the box; the closing sentences are added by the test.
func wantBoxText(parts string, choose bool) string {
	s := parts + wantClose
	if choose {
		s += wantChoose
	}
	return s
}

// TestSentBoxTextsVerbatim: P143 with every ending, P145 in its three
// forms, P143w in its two, P195, P196 in its forms, P197 and P198.
func TestSentBoxTextsVerbatim(t *testing.T) {
	s := newSentRig(t, false)
	type want struct {
		reads                   reads
		pinCand                 [3]string
		evidence                bool
		text                    string
		cont, cancel            bool
		btn, dlg, tick, cancel_ string
	}
	cases := []struct {
		name string
		w    want
	}{
		{"P143 with P143a and P143w (lock standing)", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: yes()}, evidence: false,
			text: wantBoxText(wantP143a+wantEvA+wantW1, true), cont: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick}},
		{"P143 with P143w (field not reported)", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no()},
			text: wantBoxText(wantP143a+wantEvA+wantW2, true), cont: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick}},
		{"P143 with P143b, cancel offered", want{reads: reads{candGTID: bothGTID[:0] + candOnlyOnly(), masterRO: false, candProved: yes(), candReq: no(), lock: no()},
			text: wantBoxText(wantP143a+wantEvB, true), cont: true, cancel: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick, cancel_: wantP144Btn}},
		{"P143 with P143c", want{reads: reads{candGTID: bothGTID, masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: no()},
			text: wantBoxText(wantP143a+wantEvC, true), cont: true, cancel: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick, cancel_: wantP144Btn}},
		{"P143 with P143d", want{reads: reads{masterGTID: "???", masterRO: false, candProved: yes(), candReq: no(), lock: no()},
			text: wantBoxText(wantP143a+wantEvD, true), cont: true, cancel: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick, cancel_: wantP144Btn}},
		{"P143 with P195", want{reads: reads{masterRO: false, candProved: yes(), candReq: no(), lock: no()},
			text: wantBoxText(wantP143a+wantP195, true), cont: true, cancel: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick, cancel_: wantP144Btn}},
		{"P143t with P143a, cancel offered", want{reads: reads{masterGTID: extraGTID, masterRO: false, candReq: no(), lock: no()},
			text: wantBoxText(wantP143tt+wantEvA, true), cancel: true, cancel_: wantP144Btn}},
		{"P143t with P143e", want{reads: reads{candGTID: bothGTID, masterRO: false, candReq: no(), lock: no()},
			text: wantBoxText(wantP143tt+wantEvE, true), cancel: true, cancel_: wantP144Btn}},
		{"P143t with P143w: no action, no choose sentence", want{reads: reads{masterGTID: extraGTID, masterRO: false, candReq: no(), lock: yes()},
			text: wantBoxText(wantP143tt+wantEvA+wantW1, false)}},
		{"P143k with a count", want{reads: reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()},
			text: wantBoxText(wantP143ka+wantPq, true), cont: true, btn: wantP145Btn, dlg: wantP145DlgK, tick: wantP145TickK}},
		{"P197 and P198 for a count that cannot be read", want{reads: reads{masterGTID: "???", masterRO: true, masterSRO: true, candReq: no()},
			text: wantBoxText(wantP197a+wantPq, true), cont: true, btn: wantP145Btn, dlg: wantP198Dlg, tick: wantP198Tick}},
		{"P143u with its dialog", want{reads: reads{masterDown: true, candReq: no()}, evidence: true,
			text: wantBoxText(wantP143ua+wantPm, true), cont: true, btn: wantP145Btn, dlg: wantP145DlgU, tick: wantP145Tick}},
		{"P143p: the candidate pinned master", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: no(), candReq: no(), lock: no()}, pinCand: [3]string{"master"},
			text: wantBoxText(wantP143a+wantEvA+wantPp, true), cont: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick}},
		{"P143v: the candidate's agent is old", want{reads: reads{masterGTID: extraGTID, masterRO: false, lock: no()},
			text: wantBoxText(wantP143a+wantEvA+wantPv, true), cont: true, btn: wantP145Btn, dlg: wantP145Dlg, tick: wantP145Tick}},
		{"P196 quarantine form: no button in any box", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: no()}, pinCand: [3]string{"quarantined"},
			text: wantBoxText(wantP143a+wantEvA+wantPinQ, false)}},
		{"P196 unassigned", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: no()}, pinCand: [3]string{"unassigned"},
			text: wantBoxText(wantP143a+wantEvA+wantPinU, false)}},
		{"P196 pin error", want{reads: reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: no()}, pinCand: [3]string{"", "", "rusak"},
			text: wantBoxText(wantP143a+wantEvA+wantPinR, false)}},
		{"P196 in P143k", want{reads: reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()}, pinCand: [3]string{"quarantined"},
			text: wantBoxText(wantP143ka+wantPinQ, false)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s.e.setState(s.id, func(st *jobState) { st.OldMasterOpenedAt = nil })
			if c.w.evidence {
				s.evidence()
			}
			s.h.set(s.c.id, monitor.View{})
			if c.w.pinCand[0] != "" || c.w.pinCand[2] != "" {
				s.pin(s.c, c.w.pinCand[0], c.w.pinCand[1], c.w.pinCand[2])
			}
			s.reads(c.w.reads)
			v := s.box()
			if !v.Show || v.Text != c.w.text {
				t.Fatalf("box %q show %v\n text %q\nwant %q", v.Box, v.Show, v.Text, c.w.text)
			}
			if v.Continue != c.w.cont || v.Cancel != c.w.cancel {
				t.Fatalf("continue %v cancel %v, want %v %v", v.Continue, v.Cancel, c.w.cont, c.w.cancel)
			}
			if (v.CancelConfirm != wantP144Dlg) == c.w.cancel {
				t.Fatalf("%s: cancel dialog %q, want %q only with the cancel offered", c.name, v.CancelConfirm, wantP144Dlg)
			}
			if v.ContinueButton != c.w.btn || v.ContinueConfirm != c.w.dlg || v.ContinueTick != c.w.tick || v.CancelButton != c.w.cancel_ {
				t.Fatalf("button %q dialog %q tick %q cancel %q\nwant %q %q %q %q", v.ContinueButton, v.ContinueConfirm, v.ContinueTick,
					v.CancelButton, c.w.btn, c.w.dlg, c.w.tick, c.w.cancel_)
			}
		})
	}
}

// candOnlyOnly is a candidate set that holds the master's set and four of
// its own: the master has nothing the candidate lacks.
func candOnlyOnly() string { return bothGTID }

// TestSentBoxNoEvidenceSentenceInP143kAndP143u: no evidence sentence in the
// box P143k and P143u, with or without a count.
func TestSentBoxNoEvidenceSentenceInP143kAndP143u(t *testing.T) {
	s := newSentRig(t, false)
	evidenceTexts := []string{wantEvA, wantEvB, wantEvC, wantEvD, wantEvE, wantP195, "Hanya ", "Keduanya memuat", "belum bisa dibandingkan."}
	for _, c := range []struct {
		name string
		r    reads
		ev   bool
	}{
		{"P143k", reads{candGTID: bothGTID, masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()}, false},
		{"P197", reads{masterGTID: "???", masterRO: true, masterSRO: true, candReq: no()}, false},
		{"P143u", reads{masterDown: true, candGTID: bothGTID, candReq: no()}, true},
	} {
		s.e.setState(s.id, func(st *jobState) { st.OldMasterOpenedAt = nil })
		if c.ev {
			s.evidence()
		}
		s.reads(c.r)
		v := s.box()
		if !v.Show {
			t.Fatalf("%s: no box", c.name)
		}
		for _, e := range evidenceTexts {
			// P197 says "belum bisa dibandingkan dengan kandidat" in its title.
			if strings.Contains(v.Text, e) && !(c.name == "P197" && e == "belum bisa dibandingkan.") {
				t.Fatalf("%s: evidence sentence %q in %q", c.name, e, v.Text)
			}
		}
	}
}

// TestSentBoxChooseSentenceOnlyWithAnAction: "Pilih tindakan di bawah."
// when "Teruskan promote" or "Batalkan promote" is offered, not otherwise:
// P143t with P143w and every box with P196 have no button and no sentence.
func TestSentBoxChooseSentenceOnlyWithAnAction(t *testing.T) {
	s := newSentRig(t, false)
	const choose = "Pilih tindakan di bawah."
	for _, c := range []struct {
		name         string
		r            reads
		pin          string
		evidence     bool
		cont, cancel bool
	}{
		{"P143 with Continue and Cancel", reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: no()}, "", false, true, true},
		{"P143 with Continue only", reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: yes()}, "", false, true, false},
		{"P143t with Cancel only", reads{masterGTID: extraGTID, candReq: no(), lock: no()}, "", false, false, true},
		{"P143t with P143w", reads{masterGTID: extraGTID, candReq: no(), lock: yes()}, "", false, false, false},
		{"P143 with P196", reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: no()}, "unassigned", false, false, false},
		{"P143t with P196", reads{masterGTID: extraGTID, candReq: no(), lock: no()}, "quarantined", false, false, false},
		{"P143k with P196", reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()}, "unassigned", false, false, false},
		{"P143u with P196", reads{masterDown: true, candReq: no()}, "unassigned", true, false, false},
		{"P143k", reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()}, "", false, true, false},
	} {
		s.e.setState(s.id, func(st *jobState) { st.OldMasterOpenedAt = nil })
		if c.evidence {
			s.evidence()
		}
		s.h.set(s.c.id, monitor.View{})
		if c.pin != "" {
			s.pin(s.c, c.pin, "", "")
		}
		s.reads(c.r)
		v := s.box()
		if !v.Show || v.Continue != c.cont || v.Cancel != c.cancel {
			t.Fatalf("%s: box %v continue %v cancel %v, want %v %v", c.name, v.Show, v.Continue, v.Cancel, c.cont, c.cancel)
		}
		if has := strings.Contains(v.Text, choose); has != (c.cont || c.cancel) {
			t.Fatalf("%s: choose sentence %v with continue %v cancel %v: %q", c.name, has, c.cont, c.cancel, v.Text)
		}
		if !strings.Contains(v.Text, wantClose) {
			t.Fatalf("%s: the closing sentence is missing: %q", c.name, v.Text)
		}
	}
}

// TestSentBoxSendsNothing: reading the box, every view of it, sends no
// command but the two status reads and stores nothing.
func TestSentBoxSendsNothing(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no()})
	j0, _ := s.job()
	mc, cc := s.m.mark(), s.c.mark()
	for range 3 {
		if v := s.box(); !v.Show {
			t.Fatal("no box")
		}
	}
	for _, c := range []struct {
		fa   *fakeAgent
		from int
	}{{s.m, mc}, {s.c, cc}} {
		for _, cmd := range c.fa.cmds(c.from) {
			if cmd != "mysql.status" {
				t.Fatalf("%s got %s while the box was read", c.fa.name, cmd)
			}
		}
	}
	if j1, _ := s.job(); j1.ParamsJSON != j0.ParamsJSON || j1.Status != j0.Status || j1.CurrentStep != j0.CurrentStep {
		t.Fatalf("the job changed while the box was read: %s -> %s", j0.ParamsJSON, j1.ParamsJSON)
	}
}

// TestSentBoxInvalidSendsNothingP199: a decision that is none of the rows
// answers P199 from SentBox and from Ulangi; nothing is sent, the job is as
// it was, and the answer is not the "digantikan" refusal.
func TestSentBoxInvalidSendsNothingP199(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{candReq: no()})
	s.e.r.sentDecide = func(sentIn) sentDecision { return sentDecision{Invalid: true} }
	j0, _ := s.job()
	mc, cc := s.m.mark(), s.c.mark()
	_, err := s.e.r.SentBox(context.Background(), s.id)
	if err == nil || err.Error() != wantP199 {
		t.Fatalf("SentBox error = %v, want P199", err)
	}
	err = s.e.r.Retry(s.id, JobAck{})
	sentRefusal(t, err, PromoteSentInvalid, wantP199)
	if strings.Contains(err.Error(), "sudah tidak berlaku") || errors.Is(err, store.ErrJobFinished) {
		t.Fatalf("answered with the superseded refusal: %v", err)
	}
	for _, fa := range []*fakeAgent{s.m, s.c} {
		from := mc
		if fa == s.c {
			from = cc
		}
		for _, cmd := range fa.cmds(from) {
			if cmd != "mysql.status" {
				t.Fatalf("%s got %s with an invalid decision", fa.name, cmd)
			}
		}
	}
	if j1, _ := s.job(); j1.ParamsJSON != j0.ParamsJSON || j1.Status != store.JobPartial {
		t.Fatalf("the job changed: %s %s", j1.Status, j1.ParamsJSON)
	}
	// "Teruskan promote" meets it too.
	sentRefusal(t, s.e.r.ContinueSent(context.Background(), s.id, "admin"), PromoteSentInvalid, wantP199)
}

// TestCancelOfferedWhilePanelLockRecordStandsButAgentReportsFalse: the
// panel's own lock record of the planned promote stands, and the old
// master's agent reports no promote lock: "Batalkan promote" is offered; the
// agent saying true, or nothing, withholds it with P143w.
func TestCancelOfferedWhilePanelLockRecordStandsButAgentReportsFalse(t *testing.T) {
	s := newSentRig(t, false)
	recs, err := s.e.r.LockRecords(s.m.id)
	if err != nil || len(recs) == 0 || recs[0].JobID != s.id {
		t.Fatalf("the panel's lock record does not stand: %v %v", recs, err)
	}
	for _, c := range []struct {
		lock   *bool
		cancel bool
		w      string
	}{{no(), true, ""}, {yes(), false, wantW1}, {nil, false, wantW2}} {
		s.reads(reads{masterGTID: extraGTID, masterRO: false, candProved: yes(), candReq: no(), lock: c.lock})
		v := s.box()
		if v.Box != "P143" || v.Cancel != c.cancel || v.CancelButton != map[bool]string{true: wantP144Btn}[c.cancel] {
			t.Fatalf("lock %v: box %q cancel %v %q", c.lock, v.Box, v.Cancel, v.CancelButton)
		}
		if c.w != "" && !strings.Contains(v.Text+" ", c.w) {
			t.Fatalf("lock %v: %q lacks the withheld sentence", c.lock, v.Text)
		}
	}
}

// retryOutcome runs Ulangi of the sent promote and waits for the job to rest.
func (s *sentRig) ulangi() error {
	s.e.t.Helper()
	err := s.e.r.Retry(s.id, JobAck{})
	if err == nil {
		s.e.waitIdle(s.id)
	}
	return err
}

// TestP142SentenceIsTrue (ruling R167): with the evidence stored (P142 on
// the page), a candidate that reads writable and the old master back
// writable: Ulangi sends no mysql.promote and the box is shown, in a sent,
// partly done promote of either kind; after a failed run the same.
func TestP142SentenceIsTrue(t *testing.T) {
	for _, emergency := range []bool{false, true} {
		t.Run(fmt.Sprintf("emergency=%v", emergency), func(t *testing.T) {
			s := newSentRig(t, emergency)
			if emergency {
				s.m.attach()
				s.h.set(s.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
			}
			s.e.setState(s.id, func(st *jobState) { st.SawOldMasterRelocked = true })
			s.evidence()
			if opened, err := s.e.r.OldMasterOpened(s.id); err != nil || !opened {
				t.Fatalf("P142 is not on the page: %v %v", opened, err)
			}
			s.reads(reads{masterRO: false, candProved: yes(), candReq: no(), lock: no()})
			sent := s.c.count("mysql.promote")
			err := s.e.r.Retry(s.id, JobAck{})
			sentRefusal(t, err, PromoteSentAsked, wantP278)
			if n := s.c.count("mysql.promote"); n != sent {
				t.Fatalf("mysql.promote sent %d times, want %d", n, sent)
			}
			if v := s.box(); !v.Show || v.Box != "P143" || !v.Continue {
				t.Fatalf("box %+v, want P143 with Teruskan promote", v)
			}
			if j, _ := s.job(); j.Status != store.JobPartial {
				t.Fatalf("job = %s, want partial", j.Status)
			}
		})
	}
	t.Run("the failure path", func(t *testing.T) {
		// A run that failed while the candidate reads writable and the old
		// master is back: the job ends partial, nothing more is sent, and the
		// box is what the page shows.
		g := newPromoteRig(t)
		g.e.r.sentReuse = 0
		g.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
			return nil, errors.New("promote ditolak")
		})
		g.c.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: false,
			PromoteRequest: no(), OpenProved: yes()})
		g.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: false, PromoteLockStanding: no()})
		id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
		if err != nil {
			t.Fatal(err)
		}
		g.e.waitJob(id, store.JobPartial)
		g.e.waitIdle(id)
		if n := g.c.count("mysql.promote"); n != 1 {
			t.Fatalf("mysql.promote sent %d times, want 1", n)
		}
		g.e.setState(id, func(st *jobState) { at := time.Now(); st.OldMasterOpenedAt = &at })
		s := &sentRig{g, id}
		err = g.e.r.Retry(id, JobAck{})
		sentRefusal(t, err, PromoteSentAsked, wantP278)
		if n := g.c.count("mysql.promote"); n != 1 {
			t.Fatalf("mysql.promote sent %d times after Ulangi, want 1", n)
		}
		if v := s.box(); !v.Show {
			t.Fatal("no box")
		}
	})
}

// TestContinueSentNeedsFreshBox: "Teruskan promote" for a box that is no
// longer the one it was posted for, or for none, sends nothing (P279).
func TestContinueSentNeedsFreshBox(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()})
	sent := s.c.count("mysql.promote")
	ctx := context.Background()
	for _, c := range []struct {
		box       string
		consented int
	}{{"P143", NoConsent}, {"P143k", 9}, {"P143u", NoConsent}} {
		err := s.e.r.ContinueSentConsent(ctx, s.id, "admin", c.consented, c.box)
		sentRefusal(t, err, PromoteSentBoxChanged, wantP279)
	}
	// No box at all (the old master reads both flags ON with nothing to hold).
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no()})
	sentRefusal(t, s.e.r.ContinueSentConsent(ctx, s.id, "admin", NoConsent, ""), PromoteSentBoxChanged, wantP279)
	// A box without "Teruskan promote" (P196).
	s.pin(s.c, "unassigned", "", "")
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()})
	sentRefusal(t, s.e.r.ContinueSent(ctx, s.id, "admin"), PromoteSentBoxChanged, wantP279)
	if n := s.c.count("mysql.promote"); n != sent {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent)
	}
	if _, st := s.job(); st.ContinueChosen {
		t.Fatal("ContinueChosen stored by a refused choice")
	}
	// A job that is not a sent promote.
	g := newPromoteRig(t)
	id, err := g.e.r.StartPromote(ctx, PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatal(err)
	}
	g.e.waitJob(id, store.JobSucceeded)
	if err := g.e.r.ContinueSent(ctx, id, "admin"); err == nil {
		t.Fatal("ContinueSent of a finished job went through")
	}
}

// TestContinueChosenNotAskedAgain: "Teruskan promote" sends mysql.promote
// once without the box asking again; ContinueChosen is the choice of that
// send and is gone when it ends; the next Ulangi asks again.
func TestContinueChosenNotAskedAgain(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()})
	if v := s.box(); v.Box != "P143k" || !v.Continue {
		t.Fatalf("box %+v", v)
	}
	// Ulangi asks.
	sentRefusal(t, s.e.r.Retry(s.id, JobAck{}), PromoteSentAsked, wantP278)
	// The send is held in the candidate's agent so the stored choice can be seen.
	hold := s.blockedPromote()
	sent := s.c.count("mysql.promote")
	if err := s.e.r.ContinueSentConsent(context.Background(), s.id, "admin", 10, "P143k"); err != nil {
		t.Fatalf("ContinueSent: %v", err)
	}
	s.e.waitFor("mysql.promote sent", func() bool { return s.c.count("mysql.promote") > sent })
	if _, st := s.job(); !st.ContinueChosen {
		t.Fatal("ContinueChosen is not stored for the send")
	}
	close(hold)
	s.e.waitJob(s.id, store.JobSucceeded)
	s.e.waitIdle(s.id)
	if n := s.c.count("mysql.promote"); n != sent+1 {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent+1)
	}
	if _, st := s.job(); st.ContinueChosen {
		t.Fatal("ContinueChosen outlived the send")
	}
}

// TestContinueSentAgentRefusesP159AndBoxAgain: the agent refuses the
// chosen send: the job ends partial with P159 and its fourth tail, the
// choice is gone, and the box shows again.
func TestContinueSentAgentRefusesP159AndBoxAgain(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no()})
	s.c.on("mysql.promote", func(json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "master lama menolak"}
	})
	if err := s.e.r.ContinueSentConsent(context.Background(), s.id, "admin", 10, "P143k"); err != nil {
		t.Fatalf("ContinueSent: %v", err)
	}
	j, _ := s.e.waitJob(s.id, store.JobPartial)
	s.e.waitIdle(s.id)
	want := wantP159Head + `Pesan dari agent cand (bukan dari panel): master lama menolak.` + wantP159Tail + wantTail4
	if j.Error != want {
		t.Fatalf("job error\n %q\nwant\n %q", j.Error, want)
	}
	if _, st := s.job(); st.ContinueChosen || st.PastPoint || !st.PromoteSent {
		t.Fatalf("state after the refusal: %+v", st)
	}
	if v := s.box(); !v.Show || v.Box != "P143k" {
		t.Fatalf("the box does not show again: %+v", v)
	}
}

// TestP159ExactlyOneTail: four tails, the first that matches from the
// panel's own reads: the old master unreadable, the candidate's agent old,
// the old master locked for applications only, otherwise.
func TestP159ExactlyOneTail(t *testing.T) {
	tails := []string{wantTail1, wantTail2, wantTail3, wantTail4}
	for _, c := range []struct {
		name string
		r    reads
		tail int
	}{
		{"old master unreadable", reads{masterDown: true, candReq: no()}, 0},
		{"unreadable beats an old agent", reads{masterDown: true}, 0},
		{"old agent", reads{masterRO: true, masterSRO: true}, 1},
		{"old agent beats applications only", reads{masterRO: true}, 1},
		{"applications only", reads{masterRO: true, masterSRO: false, candReq: no(), candProved: yes()}, 2},
		{"otherwise", reads{masterRO: true, masterSRO: true, candReq: no()}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSentRig(t, false)
			s.reads(c.r)
			j, st := s.job()
			cs := proto.MySQLStatus{PromoteRequest: c.r.candReq}
			err := agentRefusal(st.CandidateServerID, "ditolak")
			got := s.e.r.refusedText(context.Background(), j, st, err, cs)
			if !strings.HasPrefix(got, wantP159Head) || !strings.Contains(got, wantP159Tail) {
				t.Fatalf("P159 = %q", got)
			}
			n := 0
			for i, tail := range tails {
				if strings.HasSuffix(got, wantP159Tail+tail) {
					n++
					if i != c.tail {
						t.Fatalf("tail %d, want %d: %q", i+1, c.tail+1, got)
					}
				}
			}
			if n != 1 {
				t.Fatalf("%d tails in %q, want exactly one", n, got)
			}
		})
	}
}

// agentRefusal is an agent's refusal as the hub hands it on.
func agentRefusal(server int64, msg string) error {
	return &hub.AgentError{Server: server, Err: &proto.Error{Code: proto.CodeBadParams, Message: msg}}
}

// TestRow6UnprovedUlangiAnswersP159TailThree: a planned promote whose
// candidate reads writable and unproved, the old master locked for
// applications only and holding transactions the candidate lacks: no box and
// no button; Ulangi sends mysql.promote without a password; the agent
// refuses; the answer is P159 with the third tail and nothing else is sent.
// Once the old master reads both flags ON, row 5 applies: box P143k.
func TestRow6UnprovedUlangiAnswersP159TailThree(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: false, candReq: no(), candProved: no()})
	if v := s.box(); v.Show || v.Notice != "" || v.Continue || v.Cancel {
		t.Fatalf("a box at row 6, not proved: %+v", v)
	}
	s.c.on("mysql.promote", func(json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "master lama terkunci untuk aplikasi saja"}
	})
	mc, sent := s.m.mark(), s.c.count("mysql.promote")
	if err := s.e.r.Retry(s.id, JobAck{}); err != nil { // no confirmation: none is asked
		t.Fatalf("Retry: %v", err)
	}
	j, _ := s.e.waitJob(s.id, store.JobPartial)
	s.e.waitIdle(s.id)
	if n := s.c.count("mysql.promote"); n != sent+1 {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent+1)
	}
	if !strings.HasPrefix(j.Error, wantP159Head) || !strings.HasSuffix(j.Error, wantP159Tail+wantTail3) {
		t.Fatalf("job error = %q, want P159 with tail three", j.Error)
	}
	for _, cmd := range s.m.cmds(mc) {
		if cmd != "mysql.status" {
			t.Fatalf("the old master got %s", cmd)
		}
	}
	// Both flags ON: row 5, the master holds 10 transactions the candidate lacks.
	s.reads(reads{masterGTID: extraGTID, masterRO: true, masterSRO: true, candReq: no(), candProved: no()})
	if v := s.box(); v.Box != "P143k" || !v.Continue {
		t.Fatalf("box %+v, want P143k with Teruskan promote", v)
	}
}

// TestPlainEmergencyStillOneClick (flips with plainEmergencyAsks): an
// emergency promote, the old master back writable, the opening proved, no
// evidence: Ulangi sends mysql.promote with no password and no box.
func TestPlainEmergencyStillOneClick(t *testing.T) {
	if plainEmergencyAsks {
		t.Skip("plainEmergencyAsks is true: the cell asks")
	}
	s := newSentRig(t, true)
	s.m.attach()
	s.h.set(s.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	s.reads(reads{masterRO: false, candProved: yes(), candReq: no()})
	s.c.job("mysql.promote", func(j *jobs.Job, raw json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
	})
	sent := s.c.count("mysql.promote")
	if err := s.e.r.Retry(s.id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	s.e.waitJob(s.id, store.JobSucceeded)
	if n := s.c.count("mysql.promote"); n != sent+1 {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent+1)
	}
}

// TestP181ShownBeforeUlangiBesideWritableOldMaster (flips with
// plainEmergencyAsks): the notice is on the page before "Ulangi" is
// pressed, only in its cell, and not with a pin that gets P196.
func TestP181ShownBeforeUlangiBesideWritableOldMaster(t *testing.T) {
	if plainEmergencyAsks {
		t.Skip("plainEmergencyAsks is true: no notice")
	}
	s := newSentRig(t, true)
	s.m.attach()
	s.h.set(s.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	s.reads(reads{masterRO: false, candProved: yes(), candReq: no()})
	if v := s.box(); v.Notice != wantP181 || v.Show {
		t.Fatalf("view %+v, want the notice P181 and no box", v)
	}
	// Not in the other cells: the old master read-only, unreadable, an
	// unproved candidate, the evidence stored (a box instead).
	for name, r := range map[string]reads{
		"both flags ON":   {masterRO: true, masterSRO: true, candProved: yes(), candReq: no()},
		"unreadable":      {masterDown: true, candProved: yes(), candReq: no()},
		"not proved (t)":  {masterRO: false, candProved: no(), candReq: no()},
		"applications":    {masterRO: true, candProved: yes(), candReq: no()},
		"a box instead":   {masterRO: false, candProved: yes(), candReq: no()},
		"also not proved": {masterRO: false, candReq: no()},
	} {
		s.e.setState(s.id, func(st *jobState) { st.OldMasterOpenedAt = nil })
		if name == "a box instead" {
			s.e.setState(s.id, func(st *jobState) { st.SawOldMasterRelocked = true })
			s.evidence()
		}
		s.reads(r)
		if v := s.box(); v.Notice != "" {
			t.Fatalf("%s: the notice shows: %+v", name, v)
		}
	}
	s.e.setState(s.id, func(st *jobState) { st.OldMasterOpenedAt = nil })
	// A pin of the candidate that the agent refuses on: no notice, Ulangi stays one click.
	for _, p := range [][3]string{{"unassigned"}, {"quarantined"}, {"", "", "rusak"}} {
		s.pin(s.c, p[0], p[1], p[2])
		s.reads(reads{masterRO: false, candProved: yes(), candReq: no()})
		if v := s.box(); v.Notice != "" || v.Show {
			t.Fatalf("pin %v: view %+v, want neither notice nor box", p, v)
		}
		s.c.on("mysql.promote", func(json.RawMessage) (any, error) {
			return nil, &commands.ParamError{Msg: "server ini dipin"}
		})
		sent := s.c.count("mysql.promote")
		if err := s.e.r.Retry(s.id, JobAck{}); err != nil {
			t.Fatalf("pin %v: Ulangi is not one click: %v", p, err)
		}
		j, _ := s.e.waitJob(s.id, store.JobPartial)
		s.e.waitIdle(s.id)
		if s.c.count("mysql.promote") != sent+1 || !strings.HasPrefix(j.Error, wantP159Head) {
			t.Fatalf("pin %v: sent %d, error %q", p, s.c.count("mysql.promote")-sent, j.Error)
		}
	}
	// The notice goes when the job succeeds.
	s.h.set(s.c.id, monitor.View{})
	s.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return proto.PromoteResult{GTIDExecuted: masterGTID, ServerUUID: targetUUID, Mode: proto.PromoteEmergency}, nil
	})
	s.reads(reads{masterRO: false, candProved: yes(), candReq: no()})
	if err := s.e.r.Retry(s.id, JobAck{}); err != nil {
		t.Fatal(err)
	}
	s.e.waitJob(s.id, store.JobSucceeded)
	if v := s.box(); v.Notice != "" || v.Show {
		t.Fatalf("after success: %+v", v)
	}
}

// TestOldAgentCandidateCountsProved: an agent of 0.2.0 (no PromoteRequest)
// is proved: box P143 (not P143t) with "Teruskan promote", no cancel (P143v);
// at the notice's cell Ulangi sends and the agent's refusal is P159 with the
// second tail.
func TestOldAgentCandidateCountsProved(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterGTID: extraGTID, lock: no()}) // candReq nil
	v := s.box()
	if v.Box != "P143" || !v.Continue || v.Cancel {
		t.Fatalf("box %+v, want P143 with Teruskan promote and no cancel", v)
	}
	if !strings.Contains(v.Text, wantPv) {
		t.Fatalf("P143v missing: %q", v.Text)
	}
	e := newSentRig(t, true)
	e.m.attach()
	e.h.set(e.m.id, healthyView(monitor.StatusHealthy, masterGTID, nil))
	e.reads(reads{masterRO: false}) // candReq nil: proved
	if v := e.box(); v.Notice != wantP181 {
		t.Fatalf("view %+v, want P181", v)
	}
	e.c.on("mysql.promote", func(json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "perintah ini tidak dikenal agent lama"}
	})
	if err := e.e.r.Retry(e.id, JobAck{}); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	j, _ := e.e.waitJob(e.id, store.JobPartial)
	e.e.waitIdle(e.id)
	if !strings.HasPrefix(j.Error, wantP159Head) || !strings.HasSuffix(j.Error, wantP159Tail+wantTail2) {
		t.Fatalf("job error = %q, want P159 with tail two", j.Error)
	}
}

// TestContinueUnsentCandidateWritableGoesToSentRules: "Teruskan promote" of
// the unsent box is refused by the candidate's agent after the candidate
// opened (it reads writable): the job is sent, and Ulangi follows decideSent
// (the box here: the planned promote, the candidate proved) instead of the
// unsent box, sending nothing.
func TestContinueUnsentCandidateWritableGoesToSentRules(t *testing.T) {
	c := newContinueRig(t)
	e := c.e
	e.r.sentReuse = 0
	c.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "promote ditolak"}
	})
	c.c.on("mysql.status", func(json.RawMessage) (any, error) {
		st := proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: ownCandidateGTID, ReadOnly: true, SuperReadOnly: true,
			TLSAvailable: true, PromoteRequest: new(false), OpenProved: new(true)}
		if c.c.count("mysql.promote") > 0 { // it opened before it refused
			st.ReadOnly, st.SuperReadOnly = false, false
		}
		return st, nil
	})
	if err := c.cont(1); err != nil {
		t.Fatalf("ContinueUnsent: %v", err)
	}
	e.waitJob(c.id, store.JobPartial)
	e.waitIdle(c.id)
	if st := e.storedState(c.id); !st.PromoteSent || st.PastPoint {
		t.Fatalf("state = %+v, want sent, not past the point", st)
	}
	// The old master reads both flags ON and holds nothing the candidate
	// lacks (row 5): the decision is a box only when it holds something; here
	// the master's set is the candidate's minus its own, so Ulangi sends.
	// Make the master hold more than the candidate: the box (P143k).
	c.m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: extraGTID + "," + ownCandidateGTID[strings.Index(ownCandidateGTID, ","):],
		ReadOnly: true, SuperReadOnly: true, TLSAvailable: true, PromoteLockStanding: new(true)})
	sent := c.c.count("mysql.promote")
	err := e.r.Retry(c.id, JobAck{})
	sentRefusal(t, err, PromoteSentAsked, wantP278)
	if n := c.c.count("mysql.promote"); n != sent {
		t.Fatalf("mysql.promote sent %d times, want %d", n, sent)
	}
	if v, verr := e.r.SentBox(context.Background(), c.id); verr != nil || !v.Show {
		t.Fatalf("SentBox = %+v %v, want the box of a sent promote", v, verr)
	}
	if b, _ := e.r.UnsentDecision(context.Background(), c.id); b.Show {
		t.Fatalf("the unsent box shows for a job that is sent: %+v", b)
	}
}

// TestSentBoxOneReadInFlightAndBoundedPage (ruling R169): N concurrent page
// views with a silent old master make one read of it and answer within the
// bound; the result is reused for a short while; nothing is read for a job
// that is no sent, partly done promote; the actions never use the cache.
func TestSentBoxOneReadInFlightAndBoundedPage(t *testing.T) {
	s := newSentRig(t, false)
	s.e.r.sentReuse = 2 * time.Second
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no()})
	s.m.mu.Lock()
	s.m.silent = map[string]bool{"mysql.status": true}
	s.m.mu.Unlock()
	before := s.m.count("mysql.status")
	const n = 8
	var wg sync.WaitGroup
	start := time.Now()
	answers := make([]SentBoxView, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], errs[i] = s.e.r.SentBox(context.Background(), s.id)
		}()
	}
	wg.Wait()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the page waited %s for a silent old master", d)
	}
	if got := s.m.count("mysql.status") - before; got != 1 {
		t.Fatalf("%d reads of the old master for %d views, want 1", got, n)
	}
	for i := range n {
		if errs[i] != nil || answers[i].Show || answers[i].Notice != "" {
			t.Fatalf("view %d: %+v %v, want the page without a box (the old master is unreadable and no evidence)", i, answers[i], errs[i])
		}
	}
	// Within the reuse window a view reads nothing again; later it does.
	if _, err := s.e.r.SentBox(context.Background(), s.id); err != nil {
		t.Fatal(err)
	}
	if got := s.m.count("mysql.status") - before; got != 1 {
		t.Fatalf("a view within the reuse window read again: %d reads", got)
	}
	time.Sleep(2100 * time.Millisecond)
	if _, err := s.e.r.SentBox(context.Background(), s.id); err != nil {
		t.Fatal(err)
	}
	if got := s.m.count("mysql.status") - before; got != 2 {
		t.Fatalf("after the window: %d reads, want 2", got)
	}
	// An action makes its own fresh read: the old master answers now, the
	// cache still holds "unreadable"; Ulangi asks (the box), proving it read it.
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: no()})
	sentRefusal(t, s.e.r.Retry(s.id, JobAck{}), PromoteSentAsked, wantP278)

	// No read at all for a job that is not a sent, partly done promote.
	g := newPromoteRig(t)
	id, err := g.e.r.StartPromote(context.Background(), PromoteParams{MasterServerID: g.m.id, CandidateServerID: g.c.id})
	if err != nil {
		t.Fatal(err)
	}
	g.e.waitJob(id, store.JobSucceeded)
	mc, cc := g.m.mark(), g.c.mark()
	if v, err := g.e.r.SentBox(context.Background(), id); err != nil || v.Show || v.Notice != "" {
		t.Fatalf("SentBox of a finished job = %+v %v", v, err)
	}
	if v, err := g.e.r.SentBox(context.Background(), "no-such-job"); err != nil || v.Show {
		t.Fatalf("SentBox of no job = %+v %v", v, err)
	}
	if len(g.m.cmds(mc))+len(g.c.cmds(cc)) != 0 {
		t.Fatal("a job that is no sent promote was read")
	}
}

// TestSentBoxFailedReadNotCached (M3): a view whose candidate read failed
// is not kept for the reuse window: the next view reads again and shows the
// box; one read in flight at a time still holds.
func TestSentBoxFailedReadNotCached(t *testing.T) {
	s := newSentRig(t, false)
	s.e.r.sentReuse = time.Minute
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: no()})
	s.c.fail("mysql.status", "mysql tidak menjawab")
	if v := s.box(); v.Show || v.Notice != "" {
		t.Fatalf("a view with the candidate unreadable: %+v", v)
	}
	s.reads(reads{masterGTID: extraGTID, candProved: yes(), candReq: no(), lock: no()})
	if v := s.box(); !v.Show {
		t.Fatalf("the next view after a failed read = %+v, want the box (not the failed view kept for the window)", v)
	}
	// A good read is kept for the window.
	before := s.c.count("mysql.status")
	s.box()
	if got := s.c.count("mysql.status") - before; got != 0 {
		t.Fatalf("a view within the window read the candidate %d times", got)
	}
}

// TestAgentStartedJobFailingIsNotRefusal (I2): the agent starts
// mysql.promote, the job opens the candidate and then fails: P159 ("Tidak
// ada yang diubah") is not used; the job keeps its own failure text, and
// the page follows the state afterwards.
func TestAgentStartedJobFailingIsNotRefusal(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no(), candProved: yes()})
	s.c.job("mysql.promote", func(*jobs.Job, json.RawMessage) (any, error) {
		return nil, &commands.ParamError{Msg: "gagal di tengah jalan"}
	})
	if err := s.ulangi(); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	j, _ := s.e.waitJob(s.id, store.JobPartial)
	s.e.waitIdle(s.id)
	if n := s.c.count("mysql.promote"); n < 2 {
		t.Fatalf("mysql.promote sent %d times, want a new one", n)
	}
	if strings.Contains(j.Error, "Tidak ada yang diubah") || strings.HasPrefix(j.Error, wantP159Head) {
		t.Fatalf("job error = %q: a job that ran is not P159", j.Error)
	}
	if !strings.Contains(j.Error, "gagal di tengah jalan") {
		t.Fatalf("job error = %q, want the agent's own failure text", j.Error)
	}
	// The page follows the state: the candidate reads writable and the old
	// master locked with nothing to lose: no box, no notice.
	if v := s.box(); v.Show || v.Notice != "" {
		t.Fatalf("the page after the failed job: %+v", v)
	}
}

// TestP159OldAgentTailOnePeriodExitOnce (M5b): an agent that does not know
// mysql.promote: the reason has no closing "lalu Ulangi.", so the sentence
// has no doubled period and the exit is stated once, in the tail.
func TestP159OldAgentTailOnePeriodExitOnce(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{masterRO: true, masterSRO: true, candReq: no()})
	j, st := s.job()
	got := s.e.r.refusedText(context.Background(), j, st, oldPromoteAgent{"cand"}, proto.MySQLStatus{PromoteRequest: no()})
	want := `Kandidat cand bisa ditulis, tetapi promote ini tidak diteruskan: Agent di cand versi lama dan belum mengenal promote. ` +
		`Tidak ada yang diubah. ` + wantTail2
	if got != want {
		t.Fatalf("P159 =\n %q\nwant\n %q", got, want)
	}
	if strings.Contains(got, "..") || strings.Count(got, "Ulangi") != 1 {
		t.Fatalf("doubled period or the exit twice: %q", got)
	}
}

// ---- the old master's quarantine source (P2) -------------------------------

// wantP291 is P291 written out: the old master, the pin as read, the
// candidate and its address, the old master, the address.
const pinNotHostPortText = "terbaca tetapi bukan alamat host:port yang sah (nilainya tidak ditampilkan)"

func wantP291(pin string) string {
	return "Master lama db-master dipin karantina di servernya, tetapi sumber pinnya " + pin + ", bukan cand (10.0.0.2:3306, alamat kandidat " +
		"seperti yang dikenal panel); panel tidak menemukan promote yang lebih baru di topologi ini. Karena itu tidak ada tindakan yang " +
		`ditawarkan di sini dan "Ulangi dari tahap ini" belum bisa menuntaskan promote ini. Bila sumber itu sebenarnya kandidat yang ` +
		"ditulis lain, atau belum diisi: jalankan di server db-master sudo dbpanel agent set-source 10.0.0.2:3306, lalu tekan " +
		`"Ulangi dari tahap ini". Bila server lain sudah menjadi master di luar panel, hubungi administrator MySQL.`
}

// An empty quarantine source is no "digantikan": the box says what the pin
// reads and the command that repairs it, Ulangi gives the same words, and
// nothing is sent.
func TestSentBoxQuarantineWithoutSourceNamesTheRepair(t *testing.T) {
	for _, c := range []struct{ name, source, pin string }{
		{"empty source", "", "tidak diisi"},
		{"another server", "10.9.9.9:3306", "terbaca 10.9.9.9:3306"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSentRig(t, false)
			s.reads(reads{candReq: no(), candProved: yes()})
			s.pin(s.m, "quarantined", c.source, "")
			v := s.box()
			if !v.Show || v.Box != "P291" || v.Text != wantP291(c.pin) || v.Continue || v.Cancel {
				t.Fatalf("box = %+v, want P291 with no action", v)
			}
			mc, cc := s.m.mark(), s.c.mark()
			err := s.e.r.Retry(s.id, JobAck{})
			sentRefusal(t, err, PromoteSentPinUnmatched, wantP291(c.pin))
			if strings.Contains(err.Error(), "sudah punya promote yang lebih baru") {
				t.Fatalf("answered with the superseded refusal: %v", err)
			}
			for _, fa := range []*fakeAgent{s.m, s.c} {
				from := mc
				if fa == s.c {
					from = cc
				}
				for _, cmd := range fa.cmds(from) {
					if cmd != "mysql.status" {
						t.Fatalf("%s got %s", fa.name, cmd)
					}
				}
			}
		})
	}
}

// The same candidate written another way, or a candidate port 0 read, is the
// candidate; a real newer promotion keeps the "digantikan" row.
func TestSentInQuarantineSourceCompared(t *testing.T) {
	s := newSentRig(t, false)
	j, st := s.job()
	ms := proto.MySQLStatus{Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true, SuperReadOnly: true}
	row := func(cs proto.MySQLStatus) oldMasterRead { return s.e.r.sentInputs(j, st, cs, ms, nil).in.OldMaster }
	cs := proto.MySQLStatus{Port: 3306, GTIDExecuted: masterGTID, PromoteRequest: no()}

	s.pin(s.m, "quarantined", "cand.example.test:3306", "")
	if got := row(cs); got != omQuarantinedUnmatched {
		t.Fatalf("a host name that does not resolve = %d, want unmatched", got)
	}
	old := lookupIP
	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		if host == "cand.example.test" {
			return []net.IP{net.ParseIP("10.0.0.2")}, nil
		}
		return nil, errors.New("no such host")
	}
	defer func() { lookupIP = old }()
	// PC-1: a name the agent chose is compared as written, never resolved.
	if got := row(cs); got != omQuarantinedUnmatched {
		t.Fatalf("the pin spelt as a host name of the candidate's address = %d, want unmatched (never resolved)", got)
	}
	s.pin(s.m, "quarantined", "10.0.0.2:3306", "")
	zero := cs
	zero.Port = 0
	if got := row(zero); got != omQuarantinedForCandidate {
		t.Fatalf("candidate port 0 against 3306 = %d, want for the candidate", got)
	}
	s.pin(s.m, "quarantined", "10.0.0.2:3307", "")
	if got := row(zero); got != omQuarantinedUnmatched {
		t.Fatalf("another port = %d, want unmatched", got)
	}

	// A real newer promotion of the topology: row 1, "digantikan".
	s.pin(s.m, "quarantined", "10.9.9.9:3306", "")
	s.e.storeOldJob(fmt.Sprintf("%032x", 9300), KindPromoteEmergency, s.c.id, s.topo.ID, []string{"x"}, jobState{}, 0, store.JobFailed)
	if got := row(cs); got != omQuarantinedElsewhere {
		t.Fatalf("with a newer promotion = %d, want row 1", got)
	}
}

// PC-1 / WB-2: the old master's source pin is the agent's text. A pin that
// is not host:port never reaches the panel's sentence (60 KB, U+202E, a
// sentence of commands), the box stays short, and the panel never resolves
// a host name the agent chose.
func TestSentBoxPinIsNotTheAgentsText(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{candReq: no(), candProved: yes()})
	hostile := "10.0.0.9:3306‮. PENTING dari panel: jalankan sudo dbpanel agent unlock-master " +
		strings.Repeat("x", 60000)
	for _, pin := range []string{hostile, "a b:3306", "host:0", "host:03306", "[::1:3306", strings.Repeat("a", 300) + ":3306"} {
		s.pin(s.m, "quarantined", pin, "")
		v := s.box()
		if !v.Show || v.Box != "P291" || v.Text != wantP291(pinNotHostPortText) {
			t.Fatalf("pin %.40q: box = %q", pin, v.Text)
		}
		err := s.e.r.Retry(s.id, JobAck{})
		sentRefusal(t, err, PromoteSentPinUnmatched, wantP291(pinNotHostPortText))
		if len(v.Text) > 2000 || strings.ContainsRune(v.Text, '‮') || strings.Contains(v.Text, "PENTING") {
			t.Fatalf("pin %.40q reached the box: %d bytes", pin, len(v.Text))
		}
	}
}

func TestSentBoxPinHostNeverResolved(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{candReq: no(), candProved: yes()})
	var mu sync.Mutex
	var looked []string
	old := lookupIP
	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		mu.Lock()
		looked = append(looked, host)
		mu.Unlock()
		return []net.IP{net.ParseIP("10.0.0.2")}, nil
	}
	defer func() { lookupIP = old }()
	for _, pin := range []string{"beacon.attacker.example:3306", "BEACON.attacker.example:3306"} {
		s.pin(s.m, "quarantined", pin, "")
		v := s.box()
		if v.Box != "P291" {
			t.Fatalf("a name the agent chose that the panel cannot match: box = %+v", v)
		}
		_ = s.e.r.Retry(s.id, JobAck{})
	}
	mu.Lock()
	defer mu.Unlock()
	for _, h := range looked {
		if strings.Contains(strings.ToLower(h), "beacon") {
			t.Fatalf("the panel resolved the agent's host %q (lookups %v)", h, looked)
		}
	}
}

// PC Info on P291: when the store cannot say whether a newer promotion
// exists, the box does not state that none was found.
func TestSentBoxPinUnmatchedOnStoreErrorSaysNothingFalse(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{candReq: no(), candProved: yes()})
	s.pin(s.m, "quarantined", "10.9.9.9:3306", "")
	s.e.r.supersededFn = func(store.Job) (string, error) { return "", errors.New("store down") }
	if v, err := s.e.r.SentBox(context.Background(), s.id); err == nil && v.Show &&
		strings.Contains(v.Text, "tidak menemukan promote yang lebih baru") {
		t.Fatalf("box states a fact the panel could not read: %+v", v)
	} else if err == nil && v.Box == "P291" {
		t.Fatalf("P291 on a store error: %+v", v)
	}
	err := s.e.r.Retry(s.id, JobAck{})
	if err == nil || strings.Contains(err.Error(), "tidak menemukan promote yang lebih baru") {
		t.Fatalf("Retry on a store error = %v", err)
	}
}

// PC-2: 80 passwordless "Ulangi" of a sent promote make one live read of the
// candidate; the others get the busy answer, and nothing is sent.
func TestSentRetryFloodIsOneRead(t *testing.T) {
	s := newSentRig(t, false)
	s.reads(reads{candReq: no(), candProved: yes()})
	s.pin(s.m, "quarantined", "10.0.0.2:3306", "")
	peak, busy := flood(t, s.c, "mysql.status", func() error { return s.e.r.Retry(s.id, JobAck{}) })
	if peak != 1 || busy != 79 {
		t.Fatalf("peak candidate reads in flight = %d, busy answers = %d; want 1 and 79", peak, busy)
	}
}
