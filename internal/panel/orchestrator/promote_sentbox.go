package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The box of a promote that was sent, is not finished, and whose candidate
// reads writable (design item 3, Perilaku 4, 7 and 10; task D16b). The
// decision is decideSent's (promote_sentdecide.go); this file reads the two
// servers, builds its input without guessing, and turns its answer into
// the texts and the actions the job page draws. The box sends nothing:
// "Ulangi" and "Teruskan promote" are the only senders, and each makes its
// own fresh reads.

// Texts of the box. One constant per id, the id in its comment.
const (
	// P143 (design D14): box title, the master, the candidate.
	textSentAsk = "Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s " +
		"(kandidat, dibuka oleh promote ini)."
	// P143t (D14t): the master, the candidate, the candidate's agent (the candidate).
	textSentNoOp = "Dua server sekarang bisa ditulis: %s (master) dan %s (kandidat promote ini). Agent %s tidak bisa " +
		"membuktikan bahwa promote ini yang membuka server itu, jadi promote ini tidak bisa diteruskan."
	// P143u (D14u): the candidate, the master.
	textSentBoxUnreadable = "Kandidat %s bisa ditulis. Master %s tidak bisa dibaca sekarang; terakhir terbaca, ia bisa " +
		"ditulis lagi sesudah promote ini dikirim."
	// P143k (D14k): the candidate, the master, the count.
	textSentHold = "Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi memuat %d " +
		"transaksi yang tidak ada di kandidat."
	// P197 (not in the design): P143k without a count; the candidate, the master.
	textSentHoldUnknown = "Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi isinya " +
		"belum bisa dibandingkan dengan kandidat: master itu mungkin memuat transaksi yang tidak ada di kandidat."

	// P143a (D14a): the master.
	textSentOnlyMaster = `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak ` +
		"meninggalkan data."
	// P143b (D14b): the candidate.
	textSentOnlyCand = `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Teruskan promote" tidak ` +
		"meninggalkan data."
	// P143c (D14c).
	textSentBoth = "Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan " +
		"sebagian data."
	// P143d (D14d).
	textSentNoCompare = "Isi kedua server belum bisa dibandingkan."
	// P143e (D14e): the candidate, its count, the master, the master.
	textSentCandHolds = `%s memuat %d transaksi yang tidak ada di %s: "Batalkan promote" meninggalkannya di server itu ` +
		"sampai di-Resync. Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih: promote ini " +
		"bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu " +
		`"Ulangi dari tahap ini".`
	// P195 (not in the design): identical sets.
	textSentSame = "Saat dibaca tadi, kedua server memuat transaksi yang sama: tidak ada transaksi yang hanya ada di " +
		"salah satunya. Keduanya masih bisa ditulis, jadi tulisan yang masuk sesudah pembacaan itu hanya ada di " +
		"server yang menerimanya."

	// P143q (D14q): the master.
	textSentNoCancelHold = `"Batalkan promote" tidak ditawarkan: master %s tidak bisa ditulis aplikasi. Membatalkan ` +
		"berarti tidak ada server yang bisa ditulis aplikasi."
	// P143m (D14m): the master, the candidate.
	textSentNoCancelUnreadable = `"Batalkan promote" tidak ditawarkan selagi master %s tidak bisa dibaca: bila master ` +
		"itu mati, sesudahnya tidak ada server yang menerima tulisan. Untuk membatalkan, buat master itu terbaca " +
		"lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka halaman ini lagi; selama itu %s tetap " +
		"menerima tulisan."
	// P143w (D14w), the promote lock standing: the master.
	textSentNoCancelLock = `"Batalkan promote" belum ditawarkan: agent master %s melaporkan kunci promote masih ` +
		"berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi."
	// P143w, the field not reported: the master.
	textSentNoCancelLockUnknown = `"Batalkan promote" belum ditawarkan: agent master %s tidak melaporkan keadaan kunci ` +
		"promotenya. Bila agent itu versi lama, perbarui; bila berkas kuncinya tidak terbaca, hubungi administrator " +
		"MySQL. Lalu buka halaman ini lagi."
	// P143p (D14p): the candidate.
	textSentNoCancelPinMaster = `"Batalkan promote" tidak ditawarkan: %s sudah menyelesaikan promote di sisinya.`
	// P143v (D14v): the candidate.
	textSentNoCancelOldAgent = `"Batalkan promote" tidak ditawarkan: agent %s versi lama. Perbarui agent itu, lalu buka ` +
		"halaman ini lagi."
	// P196 (not in the design), quarantine form: the candidate, the candidate.
	textSentPinQuarantine = `Tidak ada tindakan yang ditawarkan di sini: %s dipin karantina di servernya, dan ` +
		"agent-nya menolak perintah promote maupun perintah tahan pada server karantina. Agent itu mengunci %s " +
		`baca-saja dalam beberapa detik; sesudah itu tekan "Ulangi dari tahap ini" dan ikuti jawabannya. Untuk ` +
		"membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu buka halaman ini lagi. " +
		"Bila kalimat ini tetap tampil, hubungi administrator MySQL."
	// P196, other pin: the candidate, the word of its pin.
	textSentPinOther = "Tidak ada tindakan yang ditawarkan di sini: pin peran %s terbaca %s, bukan replika, dan " +
		"agent-nya menolak perintah promote maupun perintah tahan pada server yang tidak berpin replika. Untuk " +
		"memilih di halaman ini: jalankan di server itu sudo dbpanel agent set-role replica, lalu buka halaman ini " +
		"lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL."
	// The two words P196 puts in its second form.
	wordPinUnassigned = "tanpa peran (unassigned)"
	wordPinUnreadable = "tidak terbaca"

	// The two closing sentences of every box (design item 3): the second
	// only where an action is offered.
	textSentClosing = "Panel tidak memilih sendiri dan tidak mengubah apa pun."
	textSentChoose  = "Pilih tindakan di bawah."

	// P145 (D16), the button: the candidate.
	textSentContinueButton = "Teruskan promote ke %s"
	// P145, the dialog: the candidate, the master, the master.
	textSentContinueConfirm = `Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ` +
		`ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	// P145, the tick: the master.
	textSentContinueTick = "Saya mengerti aplikasi yang masih menulis ke %s akan terhenti."
	// P145 in P143u, the dialog: the candidate, the master, the master.
	textSentContinueConfirmUnreadable = `Teruskan promote ke %s? %s dikarantina begitu agent-nya tersambung lagi, dan ` +
		`sampai saat itu masih bisa menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di ` +
		`master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	// P145 in P143k, the dialog: the candidate, the count, the master.
	textSentContinueConfirmHold = `Teruskan promote ke %s? %d transaksi yang hanya ada di %s tidak ada di master baru; ` +
		`sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	// P145 in P143k, the tick: the count.
	textSentContinueTickHold = "Saya mengerti %d transaksi itu tidak ada di master baru."
	// P198 (not in the design), the dialog for P197: the candidate, the master, the master.
	textSentContinueConfirmUnknown = `Teruskan promote ke %s? Isi %s belum bisa dibandingkan dengan kandidat: transaksi ` +
		`yang hanya ada di %s, bila ada, tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".`
	// P198, the tick: the master.
	textSentContinueTickUnknown = "Saya mengerti transaksi yang hanya ada di %s tidak ada di master baru."
	// P144 (design D15), the button of "Batalkan promote": the candidate.
	textSentCancelButton = "Batalkan promote: kunci lagi %s"
	// P144, the dialog: the candidate, the candidate, the master, the candidate.
	textSentCancelConfirm = "Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan. " +
		"Master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync."

	// P181 (not in the design; ruling R114 item 6): the old master, the
	// candidate, the old master three times (its agent last).
	textSentNotice = `Master lama %s hidup lagi dan bisa ditulis. "Ulangi dari tahap ini" menuntaskan promote ke %s, ` +
		"lalu mengkarantina %s: tulisan yang masuk ke %s sejak ia hidup lagi tidak ada di master baru, dan " +
		`sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent %s menolak karantina itu, pekerjaan ini ` +
		`berhenti "selesai sebagian" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel ` +
		`mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari tahap ini".`

	// P159 (D38): the candidate, the agent's sentence (labelled), then one tail.
	textSentRefused = "Kandidat %s bisa ditulis, tetapi promote ini tidak diteruskan: %s. Tidak ada yang diubah."
	// P159, tail one: the old master cannot be read.
	textSentTailUnreadable = `Master %s tidak bisa dibaca panel sekarang (agent-nya tidak tersambung, atau MySQL-nya ` +
		`tidak menjawab). Sesudah master itu terbaca lagi, tekan "Ulangi dari tahap ini" lagi.`
	// P159, tail two: the candidate's agent is old.
	textSentTailOldAgent = `Agent %s versi lama. Perbarui agent itu, lalu tekan "Ulangi dari tahap ini" lagi.`
	// P159, tail three: the old master is locked for applications only; the
	// exit is P143e's (lock-master on it, then Ulangi). The master twice.
	textSentTailAppsOnly = "Master %s terkunci untuk aplikasi saja (read_only aktif, super_read_only mati). Hubungi " +
		"administrator MySQL dan bacakan kalimat di atas: promote ini bisa dituntaskan sesudah master %s dikunci di " +
		`servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini".`
	// P159, tail four.
	textSentTailAgain = `Tekan "Ulangi dari tahap ini" lagi sebentar lagi; bila tetap ditolak, bacakan kalimat agent di ` +
		"atas kepada administrator MySQL."

	// P199 (not in the design), decideSent returned Invalid: the master.
	textSentInvalid = `Panel tidak bisa menentukan keadaan master %s dari pembacaannya sendiri, jadi promote ini tidak ` +
		`diteruskan: tidak ada yang dikirim dan tidak ada yang diubah. Tekan "Ulangi dari tahap ini" lagi. Bila ` +
		"kalimat ini tetap tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini."

	// P278 (not in the plan's list; task D16b): "Ulangi" met a box: nothing
	// was sent.
	textSentAsked = `Promote ini tidak dikirim lagi: panel tidak memilih sendiri. Kotak di halaman pekerjaan ini ` +
		"menjelaskan keadaan dan tindakan yang tersedia. Tidak ada yang dikirim dan tidak ada yang diubah."
	// P279 (task D16b): "Teruskan promote" met another state than its box.
	textSentBoxChanged = "Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak " +
		"diteruskan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."

	// P291 (not in the design; review P2): the old master is pinned
	// quarantined with a source that is not the candidate, and the store holds
	// no newer promotion. The old master, the pin as read (pinUnset or
	// `terbaca "<host:port>"`), the candidate, the candidate's address as the
	// panel stores it, the old master, the address.
	textSentPinUnmatched = "Master lama %s dipin karantina di servernya, tetapi sumber pinnya %s, bukan %s (%s, alamat kandidat " +
		"seperti yang dikenal panel); panel tidak menemukan promote yang lebih baru di topologi ini. Karena itu tidak " +
		`ada tindakan yang ditawarkan di sini dan "Ulangi dari tahap ini" belum bisa menuntaskan promote ini. Bila sumber ` +
		"itu sebenarnya kandidat yang ditulis lain, atau belum diisi: jalankan di server %s sudo dbpanel agent set-source " +
		`%s, lalu tekan "Ulangi dari tahap ini". Bila server lain sudah menjadi master di luar panel, hubungi ` +
		"administrator MySQL."
	// pinUnset, pinRead and pinNotHostPort are the three forms of the pin in
	// P291. pinNotHostPort is P301 (not in the design; PC-1/WB-2): the pin
	// the agent reported is not a host:port, so none of its words is shown.
	pinUnset       = "tidak diisi"
	pinRead        = "terbaca %s"
	pinNotHostPort = "terbaca tetapi bukan alamat host:port yang sah (nilainya tidak ditampilkan)"

	// textTopologyNewer is the reason of the "digantikan" refusal of a
	// promotion whose topology has a newer one; row 1 of the table answers
	// with the same refusal.
	textTopologyNewer = "topologi ini sudah punya promote yang lebih baru"
)

// Box ids of SentBoxView.Box.
const (
	sentBoxIDAsk     = "P143"
	sentBoxIDNoOp    = "P143t"
	sentBoxIDUnrd    = "P143u"
	sentBoxIDHold    = "P143k"
	sentBoxIDHoldUnk = "P197"
	sentBoxIDUnmatch = "P291"
)

// NoConsent is the count a caller passes to ContinueSentConsent when its
// box shows none.
const NoConsent = -2

// sentBoxReuse is how long a page view reuses the result of the last
// SentBox read of a job; the actions never use it.
const sentBoxReuse = 5 * time.Second

// SentBoxView is what the job page draws for a sent, unfinished promote
// whose candidate reads writable: the notice P181, or the box.
type SentBoxView struct {
	JobID string
	// Notice is P181; "" when decideSent sets none.
	Notice string
	// Show: a box is drawn. Box is its id (P143, P143t, P143u, P143k or
	// P197); Text is the whole of it (title, evidence sentence, the
	// sentence that takes the place of a withheld action, the closing
	// sentences).
	Show bool
	Box  string
	Text string
	// Continue and Cancel are the actions offered.
	Continue, Cancel bool
	// "Teruskan promote": the button, the dialog and the tick (P145, P198).
	ContinueButton, ContinueConfirm, ContinueTick string
	// CancelButton and CancelConfirm are the label and the dialog of
	// "Batalkan promote" (P144) when it is offered.
	CancelButton, CancelConfirm string
	// OnlyMasterHas is the count the dialog shows (-1: not comparable); the
	// page posts it back.
	OnlyMasterHas int
	Master        string
	Candidate     string
}

// sentFacts is the input of decideSent as read, with what the texts name.
type sentFacts struct {
	in         sentIn
	dec        sentDecision
	masterID   int64
	candID     int64
	masterName string
	candName   string
	candPort   int
	// oldPin is the quarantine source the old master's live report gave and
	// candAddr the candidate's address as the panel stores it (P291).
	oldPin   string
	candAddr string
}

func (f sentFacts) box() string {
	if f.dec.Box == boxHold && f.in.OnlyMasterHas < 0 {
		return sentBoxIDHoldUnk
	}
	switch f.dec.Box {
	case boxAsk:
		return sentBoxIDAsk
	case boxNoOp:
		return sentBoxIDNoOp
	case boxUnrd:
		return sentBoxIDUnrd
	case boxHold:
		return sentBoxIDHold
	}
	return ""
}

// readOldMaster reads the old master's mysql.status within sentReadBound.
func (r *Runner) readOldMaster(ctx context.Context, master int64) (proto.MySQLStatus, error) {
	var ms proto.MySQLStatus
	mctx, cancel := context.WithTimeout(ctx, r.sentReadBound)
	defer cancel()
	err := r.d.Hub.Call(mctx, master, "mysql.status", nil, &ms)
	return ms, err
}

// readCandidate reads the candidate's mysql.status within sentReadBound.
func (r *Runner) readCandidate(ctx context.Context, cand int64) (proto.MySQLStatus, error) {
	var cs proto.MySQLStatus
	cctx, cancel := context.WithTimeout(ctx, r.sentReadBound)
	defer cancel()
	err := r.d.Hub.Call(cctx, cand, "mysql.status", nil, &cs)
	return cs, err
}

// sentMaster is the old master of j (state st).
func sentMaster(j store.Job, st jobState) int64 {
	if st.MasterServerID != 0 {
		return st.MasterServerID
	}
	return j.ServerID
}

// pinWordKnown reports whether the panel knows word as a role pin.
func pinWordKnown(word string) bool {
	switch word {
	case store.RoleMaster, store.RoleReplica, store.RoleQuarantined, store.RoleUnassigned:
		return true
	}
	return false
}

// candidatePinWord is the word decideSent gets for the candidate's pin,
// from the live report of its agent only: a known word as it says it; ""
// (the pin cannot be used) for a pin error or a word the panel does not
// know; and with no word at all (no live report, or a live report that
// keeps no pin) "replica", the agent then decides.
func (r *Runner) candidatePinWord(cand int64) string {
	v, live := r.liveView(cand)
	if !live || v.Snap == nil {
		return store.RoleReplica
	}
	sn := v.Snap
	switch {
	case sn.PinError != "":
		return ""
	case sn.RolePin == "":
		return store.RoleReplica
	case pinWordKnown(sn.RolePin):
		return sn.RolePin
	}
	return ""
}

// oldMasterRow classifies the old master from its live report (the pin:
// quarantined, and for which server) and from its mysql.status ms (err:
// not read): the rows of the table in their order, the first that
// matches. omUnset is never returned. A quarantine for another source is
// row 1 ("digantikan") only when the store holds a newer promotion
// (superseded); otherwise it is omQuarantinedUnmatched. The source is
// compared with the candidate's address normalised as the panel does for a
// dump account (dumpAccountHost), and a candidate port of 0 counts as 3306.
func (r *Runner) oldMasterRow(ctx context.Context, master int64, candHost string, candPort int, superseded bool,
	ms proto.MySQLStatus, err error) (oldMasterRead, string) {
	quarantined, forCand, pin := false, false, ""
	if v, live := r.liveView(master); live && v.Snap != nil && v.Snap.PinError == "" && v.Snap.RolePin == store.RoleQuarantined {
		quarantined = true
		pin = v.Snap.SourcePin
		forCand = r.sourceIsCandidate(ctx, pin, candHost, candPort)
	}
	switch {
	case quarantined && !forCand && superseded:
		return omQuarantinedElsewhere, pin
	case quarantined && !forCand:
		return omQuarantinedUnmatched, pin
	case err != nil:
		return omUnreadable, pin
	case quarantined:
		return omQuarantinedForCandidate, pin
	case noWrites(ms.ReadOnly, ms.SuperReadOnly):
		return omBothOn, pin
	case appsWrite(ms.ReadOnly):
		return omWritable, pin
	}
	return omAppsOnly, pin
}

// sourceIsCandidate reports whether source (host:port, a quarantine pin) is
// the candidate at candHost:candPort: the same host written alike, or the
// pin's host an IP literal equal to the address candHost resolves to; the
// same port, 0 counting as 3306. A source that is not host:port is not.
// Only the panel's own stored address (candHost) is ever resolved: a name
// the agent chose is compared as written and never looked up (PC-1).
func (r *Runner) sourceIsCandidate(ctx context.Context, source, candHost string, candPort int) bool {
	if !HostPortPin(source) {
		return false
	}
	host, port, _ := net.SplitHostPort(source)
	if candPort == 0 {
		candPort = 3306
	}
	if n, perr := strconv.Atoi(port); perr != nil || n != candPort {
		return false
	}
	if strings.EqualFold(host, candHost) {
		return true
	}
	pip := net.ParseIP(host)
	if pip == nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	b, err := dumpAccountHost(rctx, candHost)
	return err == nil && b == pip.String()
}

// sentInputs builds sentIn from the reads: cs the candidate's status (read
// just now, writable), ms and merr the old master's. Nothing is guessed:
// what a read does not say is the value the table treats with care.
func (r *Runner) sentInputs(j store.Job, st jobState, cs, ms proto.MySQLStatus, merr error) sentFacts {
	f := sentFacts{masterID: sentMaster(j, st), candID: st.CandidateServerID}
	f.masterName, f.candName = r.nameOf(f.masterID), r.nameOf(f.candID)
	f.candPort = cs.Port
	if f.candPort == 0 {
		f.candPort = 3306
	}
	candHost := ""
	candOld := cs.PromoteRequest == nil // an agent before the field: 0.2.0
	if srv, err := r.d.Store.GetServer(f.candID); err == nil {
		candHost = r.sourceHost(srv)
		candOld = candOld || r.agentOutdated(srv)
	}
	pin := r.candidatePinWord(f.candID)
	superseded := false
	supersededBy := r.supersededBy
	if r.supersededFn != nil {
		supersededBy = r.supersededFn
	}
	reason, serr := supersededBy(j)
	if serr == nil && reason != "" {
		superseded = true
	}
	octx, ocancel := context.WithTimeout(r.base, 5*time.Second)
	oldRow, oldPin := r.oldMasterRow(octx, f.masterID, candHost, f.candPort, superseded, ms, merr)
	ocancel()
	if serr != nil && oldRow == omQuarantinedUnmatched {
		// P291 says no newer promotion was found; the store did not answer,
		// so the panel cannot say that. The decision is Invalid (P199).
		r.log.Warn("sent promote: cannot tell whether a newer promotion exists", "job", j.ID, "err", serr)
		oldRow = omUnset
	}
	f.oldPin, f.candAddr = oldPin, net.JoinHostPort(candHost, fmt.Sprint(f.candPort))
	in := sentIn{
		Planned:      j.Kind == KindPromotePlanned,
		OldMaster:    oldRow,
		Evidence:     st.OldMasterOpenedAt != nil,
		CandidatePin: pin,
		CandidateOld: candOld,
		Proved:       (cs.OpenProved != nil && *cs.OpenProved) || pin == store.RoleMaster || candOld,
	}
	if merr == nil {
		in.LockStanding = ms.PromoteLockStanding
	}
	in.OnlyMasterHas, in.OnlyCandHas = -1, -1
	if merr == nil {
		cset, ok1 := parseGTIDSet(cs.GTIDExecuted)
		mset, ok2 := parseGTIDSet(ms.GTIDExecuted)
		if ok1 && ok2 {
			in.OnlyMasterHas, in.OnlyCandHas = mset.minusCount(cset, ""), cset.minusCount(mset, "")
		}
	}
	f.in = in
	f.dec = decideSent(in)
	if r.sentDecide != nil {
		f.dec = r.sentDecide(in)
	}
	return f
}

// sentJobState is the stored job of jobID when it is a sent, unfinished
// promote (failed or partial, mysql.promote sent, not past the point of no
// return); false otherwise. It only reads the store.
func (r *Runner) sentJobState(jobID string) (store.Job, jobState, bool) {
	j, _, err := r.d.Store.GetJob(jobID)
	if err != nil || !isPromote(j.Kind) || (j.Status != store.JobFailed && j.Status != store.JobPartial) {
		return j, jobState{}, false
	}
	st, ok := sentNotPast(j)
	return j, st, ok
}

// readSentFacts reads the candidate and the old master of the sent
// promote of jobID live (each within sentReadBound, at the same time) and
// returns decideSent's input and answer; ok is false when the job is not
// a sent, unfinished promote or the candidate does not read writable;
// readErr is the failed read of the candidate (nothing is known then).
func (r *Runner) readSentFacts(ctx context.Context, jobID string) (f sentFacts, ok bool, readErr error) {
	j, st, sent := r.sentJobState(jobID)
	if !sent {
		return f, false, nil
	}
	type candRead struct {
		cs  proto.MySQLStatus
		err error
	}
	ch := make(chan candRead, 1)
	go func() {
		cs, err := r.readCandidate(ctx, st.CandidateServerID)
		ch <- candRead{cs, err}
	}()
	ms, merr := r.readOldMaster(ctx, sentMaster(j, st))
	c := <-ch
	if c.err != nil {
		return f, false, c.err
	}
	if !appsWrite(c.cs.ReadOnly) {
		return f, false, nil
	}
	return r.sentInputs(j, st, c.cs, ms, merr), true, nil
}

// invalidSent logs a panel fault (Invalid) at the Error level with the
// values read, and returns the answer P199.
func (r *Runner) invalidSent(jobID string, f sentFacts) error {
	r.log.Error("sent promote: the old master's reading is none of the six rows", "job", jobID,
		"old_master_read", int(f.in.OldMaster), "evidence", f.in.Evidence, "planned", f.in.Planned)
	return &PromoteSentError{Code: PromoteSentInvalid, Master: f.masterName}
}

// unmatchedText is P291 with the pin as read.
func (f sentFacts) unmatchedText() string {
	pin := pinUnset
	switch {
	case f.oldPin == "":
	case HostPortPin(f.oldPin):
		pin = fmt.Sprintf(pinRead, f.oldPin)
	default:
		pin = pinNotHostPort
	}
	return fmt.Sprintf(textSentPinUnmatched, f.masterName, pin, f.candName, f.candAddr, f.masterName, f.candAddr)
}

// view turns a decision into what the page draws.
func (f sentFacts) view(jobID string) SentBoxView {
	v := SentBoxView{JobID: jobID, Master: f.masterName, Candidate: f.candName, OnlyMasterHas: f.in.OnlyMasterHas}
	d := f.dec
	if d.Notice {
		v.Notice = fmt.Sprintf(textSentNotice, f.masterName, f.candName, f.masterName, f.masterName, f.masterName)
	}
	if d.Unmatched {
		v.Show, v.Box = true, sentBoxIDUnmatch
		v.Text = f.unmatchedText()
		return v
	}
	if d.Box == "" {
		return v
	}
	v.Show, v.Box = true, f.box()
	v.Continue, v.Cancel = d.Continue, d.Cancel
	var parts []string
	switch v.Box {
	case sentBoxIDAsk:
		parts = append(parts, fmt.Sprintf(textSentAsk, f.masterName, f.candName))
	case sentBoxIDNoOp:
		parts = append(parts, fmt.Sprintf(textSentNoOp, f.masterName, f.candName, f.candName))
	case sentBoxIDUnrd:
		parts = append(parts, fmt.Sprintf(textSentBoxUnreadable, f.candName, f.masterName))
	case sentBoxIDHold:
		parts = append(parts, fmt.Sprintf(textSentHold, f.candName, f.masterName, f.in.OnlyMasterHas))
	case sentBoxIDHoldUnk:
		parts = append(parts, fmt.Sprintf(textSentHoldUnknown, f.candName, f.masterName))
	}
	if s := f.evidenceText(); s != "" {
		parts = append(parts, s)
	}
	if s := f.noCancelText(); s != "" {
		parts = append(parts, s)
	}
	parts = append(parts, textSentClosing)
	if d.Continue || d.Cancel {
		parts = append(parts, textSentChoose)
	}
	v.Text = strings.Join(parts, " ")
	if d.Continue {
		v.ContinueButton = fmt.Sprintf(textSentContinueButton, f.candName)
		switch v.Box {
		case sentBoxIDUnrd:
			v.ContinueConfirm = fmt.Sprintf(textSentContinueConfirmUnreadable, f.candName, f.masterName, f.masterName)
			v.ContinueTick = fmt.Sprintf(textSentContinueTick, f.masterName)
		case sentBoxIDHold:
			v.ContinueConfirm = fmt.Sprintf(textSentContinueConfirmHold, f.candName, f.in.OnlyMasterHas, f.masterName)
			v.ContinueTick = fmt.Sprintf(textSentContinueTickHold, f.in.OnlyMasterHas)
		case sentBoxIDHoldUnk:
			v.ContinueConfirm = fmt.Sprintf(textSentContinueConfirmUnknown, f.candName, f.masterName, f.masterName)
			v.ContinueTick = fmt.Sprintf(textSentContinueTickUnknown, f.masterName)
		default:
			v.ContinueConfirm = fmt.Sprintf(textSentContinueConfirm, f.candName, f.masterName, f.masterName)
			v.ContinueTick = fmt.Sprintf(textSentContinueTick, f.masterName)
		}
	}
	if d.Cancel {
		v.CancelButton = fmt.Sprintf(textSentCancelButton, f.candName)
		v.CancelConfirm = fmt.Sprintf(textSentCancelConfirm, f.candName, f.candName, f.masterName, f.candName)
	}
	return v
}

// evidenceText is the evidence sentence of the decision, "" for none.
func (f sentFacts) evidenceText() string {
	switch f.dec.Evidence {
	case "P143a":
		return fmt.Sprintf(textSentOnlyMaster, f.masterName)
	case "P143b":
		return fmt.Sprintf(textSentOnlyCand, f.candName)
	case "P143c":
		return textSentBoth
	case "P143d":
		return textSentNoCompare
	case "P143e":
		return fmt.Sprintf(textSentCandHolds, f.candName, f.in.OnlyCandHas, f.masterName, f.masterName)
	case "P195":
		return textSentSame
	}
	return ""
}

// noCancelText is the sentence that takes the place of a withheld action,
// "" for none.
func (f sentFacts) noCancelText() string {
	switch f.dec.NoCancel {
	case "P196":
		switch f.in.CandidatePin {
		case store.RoleQuarantined:
			return fmt.Sprintf(textSentPinQuarantine, f.candName, f.candName)
		case store.RoleUnassigned:
			return fmt.Sprintf(textSentPinOther, f.candName, wordPinUnassigned)
		}
		return fmt.Sprintf(textSentPinOther, f.candName, wordPinUnreadable)
	case "P143p":
		return fmt.Sprintf(textSentNoCancelPinMaster, f.candName)
	case "P143v":
		return fmt.Sprintf(textSentNoCancelOldAgent, f.candName)
	case "P143w":
		if f.in.LockStanding != nil && *f.in.LockStanding {
			return fmt.Sprintf(textSentNoCancelLock, f.masterName)
		}
		return fmt.Sprintf(textSentNoCancelLockUnknown, f.masterName)
	case "P143q":
		return fmt.Sprintf(textSentNoCancelHold, f.masterName)
	case "P143m":
		return fmt.Sprintf(textSentNoCancelUnreadable, f.masterName, f.candName)
	}
	return ""
}

// sentCall is one SentBox read of a job, running or done.
type sentCall struct {
	done chan struct{}
	at   time.Time // when it ended; read after done is closed
	view SentBoxView
	err  error
}

// SentBox reads the candidate and the old master live (each within
// sentReadBound) for a sent, unfinished promote job whose candidate reads
// writable, builds sentIn and returns decideSent's decision with the texts
// to render. It reads nothing for any other job, writes no job state, runs
// at most one read per job at a time (concurrent views share it) and
// reuses its result for sentBoxReuse; the actions ("Ulangi", "Teruskan
// promote") make their own reads. An Invalid decision is an error holding
// P199.
func (r *Runner) SentBox(ctx context.Context, jobID string) (SentBoxView, error) {
	empty := SentBoxView{JobID: jobID}
	if _, _, ok := r.sentJobState(jobID); !ok {
		return empty, nil
	}
	r.sentMu.Lock()
	c := r.sentCalls[jobID]
	running := false
	if c != nil {
		select {
		case <-c.done:
		default:
			running = true
		}
	}
	if c == nil || (!running && r.now().Sub(c.at) >= r.sentReuse) {
		c = &sentCall{done: make(chan struct{})}
		if r.sentCalls == nil {
			r.sentCalls = make(map[string]*sentCall)
		}
		r.sentCalls[jobID] = c
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			delete(r.sentCalls, jobID)
			r.sentMu.Unlock()
			return empty, errors.New("panel sedang berhenti")
		}
		r.wg.Add(1)
		r.mu.Unlock()
		go func() {
			defer r.wg.Done()
			rctx, cancel := context.WithTimeout(r.base, r.sentReadBound+time.Second)
			defer cancel()
			v, failed, err := r.readSentBox(rctx, jobID)
			r.sentMu.Lock()
			c.view, c.err, c.at = v, err, r.now()
			if failed && r.sentCalls[jobID] == c {
				delete(r.sentCalls, jobID) // the next view reads again
			}
			r.sentMu.Unlock()
			close(c.done)
		}()
	}
	r.sentMu.Unlock()
	// A viewer waits for the shared read at most as long as its reads are
	// bound (and the second it is given to end), then answers without it.
	wait := time.NewTimer(r.sentReadBound + time.Second)
	defer wait.Stop()
	select {
	case <-c.done:
		r.sentMu.Lock()
		defer r.sentMu.Unlock()
		return c.view, c.err
	case <-wait.C:
		return empty, context.DeadlineExceeded
	case <-ctx.Done():
		return empty, ctx.Err()
	}
}

// readSentBox is one read of SentBox.
// failed is true when the candidate could not be read: the view is empty
// and not worth keeping for the reuse window (M3).
func (r *Runner) readSentBox(ctx context.Context, jobID string) (v SentBoxView, failed bool, err error) {
	f, ok, readErr := r.readSentFacts(ctx, jobID)
	if !ok {
		return SentBoxView{JobID: jobID}, readErr != nil, nil
	}
	if f.dec.Invalid {
		return SentBoxView{JobID: jobID}, false, r.invalidSent(jobID, f)
	}
	return f.view(jobID), false, nil
}

// sentChoice is the "Teruskan promote" of the operator that Retry carries
// out: the box the page showed and the count its dialog showed.
type sentChoice struct {
	box       string
	consented int
}

// ContinueSent is "Teruskan promote" of P143, P143k and P143u, for the box
// as the page shows it now (it takes no count: ContinueSentConsent compares
// what the dialog showed). The caller checked the password, the token and
// the tick.
func (r *Runner) ContinueSent(ctx context.Context, jobID, actor string) error {
	return r.ContinueSentConsent(ctx, jobID, actor, NoConsent, "")
}

// ContinueSentConsent is ContinueSent with what the dialog showed: box is
// the id of the box (SentBoxView.Box; "" for any) and consented the count
// (SentBoxView.OnlyMasterHas; NoConsent for none). It runs Retry's own
// checks and its own fresh reads: the job must still be a sent, unfinished
// promote whose candidate reads writable, and decideSent must still offer
// "Teruskan promote" in that box with that count, else P279 and nothing
// changes. The choice is stored (ContinueChosen) and mysql.promote is sent
// without asking again; the agents decide.
func (r *Runner) ContinueSentConsent(_ context.Context, jobID, actor string, consented int, box string) error {
	r.log.Info("continue sent promote asked", "job", jobID, "by", actor)
	return r.retry(jobID, JobAck{}, &sentChoice{box: box, consented: consented})
}

// applySentDecision applies decideSent's answer, read before startMu for
// j, to the Retry of a sent promote whose candidate reads writable (the
// verdict sentWritable); callers hold startMu. A nil return lets the send
// go on. Invalid is P199, Superseded the existing refusal, a box P278 (or,
// for a "Teruskan promote" that does not match it, P279); nothing is
// stored then. The chosen send stores ContinueChosen.
func (r *Runner) applySentDecision(j store.Job, st jobState, f sentFacts, ch *sentChoice) (store.Job, error) {
	d := f.dec
	switch {
	case d.Invalid:
		return j, r.invalidSent(j.ID, f)
	case d.Superseded:
		return j, SupersededRefusal(textTopologyNewer)
	case d.Unmatched:
		return j, &PromoteSentError{Code: PromoteSentPinUnmatched, Master: f.masterName, Candidate: f.candName,
			Text: f.unmatchedText()}
	case ch != nil:
		if !d.Continue || (ch.box != "" && ch.box != f.box()) ||
			(ch.consented != NoConsent && ch.consented != f.in.OnlyMasterHas) {
			return j, &PromoteSentError{Code: PromoteSentBoxChanged, Master: f.masterName}
		}
		st.ContinueChosen = true
		// Another choice replaces an unanswered "Batalkan promote" (D17).
		st.CancelChosen, st.CancelBy = false, ""
		b, err := json.Marshal(st)
		if err != nil {
			return j, err
		}
		if err := r.d.Store.SetJobParams(j.ID, string(b)); err != nil {
			return j, err
		}
		j.ParamsJSON = string(b)
		return j, nil
	case d.Box != "":
		return j, &PromoteSentError{Code: PromoteSentAsked, Candidate: f.candName, Master: f.masterName}
	}
	// No box: the send goes on, and an unanswered "Batalkan promote" of
	// the box that stood before is no longer a choice (D17).
	j, _, err := r.clearCancelChosen(j, st)
	return j, err
}

// refusedText is P159: the candidate reads writable and the agent refused
// the promote (err), with the one tail the panel's own read picks (the first
// that matches: the old master unreadable, the candidate's agent old, the
// old master locked for applications only, otherwise).
func (r *Runner) refusedText(ctx context.Context, j store.Job, st jobState, err error, cs proto.MySQLStatus) string {
	cand := st.CandidateServerID
	master := sentMaster(j, st)
	ms, merr := r.readOldMaster(ctx, master)
	candOld := cs.PromoteRequest == nil
	reason := r.agentErrText(err)
	if old, ok := errors.AsType[oldPromoteAgent](err); ok {
		reason, candOld = old.refusal(), true
	}
	if srv, serr := r.d.Store.GetServer(cand); serr == nil {
		candOld = candOld || r.agentOutdated(srv)
	}
	var tail string
	switch {
	case merr != nil:
		tail = fmt.Sprintf(textSentTailUnreadable, r.nameOf(master))
	case candOld:
		tail = fmt.Sprintf(textSentTailOldAgent, r.nameOf(cand))
	case ms.ReadOnly && !ms.SuperReadOnly:
		tail = fmt.Sprintf(textSentTailAppsOnly, r.nameOf(master), r.nameOf(master))
	default:
		tail = textSentTailAgain
	}
	return fmt.Sprintf(textSentRefused, r.nameOf(cand), reason) + " " + tail
}

// agentRefused reports whether err is an agent's answer to the
// mysql.promote start, a refusal (including an agent too old to know the
// command), as opposed to no answer.
func agentRefused(err error) bool {
	if err == nil {
		return false
	}
	if hub.SentByAgent(err) {
		return true
	}
	if _, ok := errors.AsType[agentTextError](err); ok {
		return true // the agent's job ended with its words
	}
	var old oldPromoteAgent
	return errors.As(err, &old)
}
