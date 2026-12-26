package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// otherReplicaReadTimeout bounds the live read (one mysql.status) of each
// other replica before a promote (spec 5.7, R-198); Runner.otherReadTimeout
// in tests.
const otherReplicaReadTimeout = 10 * time.Second

// Refusals of a promote over another replica of the topology (spec 5.11).
const (
	// textOtherWritable is T24: the replica's name three times.
	textOtherWritable = "Replika %s melaporkan bisa ditulis (super_read_only mati), jadi mungkin sudah menjadi master; " +
		"promote ditolak, juga promote darurat. Bila %s memang bukan master (misalnya dibuka dengan tangan untuk " +
		"perbaikan): kunci lagi di halaman replikanya, atau lepas dengan Lepas replika, lalu buka halaman ini lagi. " +
		"Bila aplikasi sudah menulis ke %s: jangan promote; periksa server itu dulu."
	// textOtherWritableReadOnlyOff is P97: T24 for a replica read
	// read_only OFF with super_read_only ON; the name three times.
	textOtherWritableReadOnlyOff = "Replika %s melaporkan bisa ditulis (read_only mati), jadi mungkin sudah menjadi " +
		"master; promote ditolak, juga promote darurat. Bila %s memang bukan master (misalnya dibuka dengan tangan " +
		"untuk perbaikan): kunci lagi di halaman replikanya, atau lepas dengan Lepas replika, lalu buka halaman ini " +
		"lagi. Bila aplikasi sudah menulis ke %s: jangan promote; periksa server itu dulu."
	// textOtherWritableSilent is T24b: the name twice.
	textOtherWritableSilent = "Replika %s terakhir melaporkan bisa ditulis dan sekarang tidak menjawab, jadi panel tidak " +
		"bisa memastikannya; promote ditolak, juga promote darurat. Bila Anda yakin %s bukan master: lepas dengan " +
		"Lepas replika, lalu buka halaman ini lagi."
	// textOtherOutside is P330: the server's name three times. Its exits
	// are the ones that work with the old master dead: Hapus server (which
	// also asks the agent to release its role pin, DeleteServer), a pin
	// change on that server, or the MySQL administrator for the replicas.
	textOtherOutside = "Server %s terdaftar di panel tetapi bukan master atau replika topologi mana pun, melaporkan dirinya " +
		"master (pin master) dan bisa ditulis, dan memuat transaksi dari master topologi ini, jadi mungkin sudah dijadikan " +
		"master di luar panel; promote darurat ditolak agar tidak ada dua master yang bisa ditulis. Bila %s memang master " +
		"baru yang dipakai aplikasi: jangan promote; memindahkan replika ke server itu dilakukan administrator MySQL, " +
		"panel tidak punya langkah untuk itu. Bila %s bukan master baru dan tidak seharusnya terdaftar: tekan Hapus " +
		"server di halaman server itu (kata sandi dan nama server diminta); server itu keluar dari panel, panel meminta " +
		"agent-nya melepas pin perannya, dan MySQL-nya tidak diubah. Bila Anda root di server itu, ada jalan lain: sudo " +
		"dbpanel agent set-role unassigned, yang hanya melepas pin. Kedua jalan itu tidak mengunci MySQL, jadi server itu " +
		"tetap bisa ditulis, dan server tanpa pin boleh disiapkan ulang oleh panel (sesudah Hapus server: bila didaftarkan " +
		"lagi), termasuk membuang semua datanya; jangan pakai keduanya di master yang dipakai aplikasi. Sesudah Hapus " +
		"server, buka halaman ini lagi; sesudah perintah itu, tunggu laporan berikutnya dari agent-nya, lalu buka halaman " +
		"ini lagi."
	// textOtherUnreadable is T24c.
	textOtherUnreadable = "Replika %s tidak bisa dibaca sekarang, jadi panel tidak bisa memastikan ia masih baca-saja; " +
		"promote terencana ditolak. Sambungkan agent replika itu, atau lepas dengan Lepas replika, lalu buka halaman " +
		"ini lagi."
	// textOtherUnreadNote is T24d, the emergency screen's note: the names.
	textOtherUnreadNote = "Replika berikut tidak bisa dibaca sekarang; panel memakai laporan terakhirnya (baca-saja), " +
		"atau tidak punya laporan sama sekali: %s."
)

// PromoteWritableError is a promote refused over another replica.
type PromoteWritableError struct {
	Code string // writable (T24, P97) | writable_silent (T24b) | outside (P330) | unreadable (T24c)
	Name string
	// ReadOnlyOffOnly: writable, read read_only OFF with super_read_only
	// ON (only a MySQL start leaves it): P97 in place of T24.
	ReadOnlyOffOnly bool
}

func (e *PromoteWritableError) Error() string {
	switch e.Code {
	case "writable":
		if e.ReadOnlyOffOnly {
			return fmt.Sprintf(textOtherWritableReadOnlyOff, e.Name, e.Name, e.Name)
		}
		return fmt.Sprintf(textOtherWritable, e.Name, e.Name, e.Name)
	case "writable_silent":
		return fmt.Sprintf(textOtherWritableSilent, e.Name, e.Name)
	case "outside":
		return fmt.Sprintf(textOtherOutside, e.Name, e.Name, e.Name)
	}
	return fmt.Sprintf(textOtherUnreadable, e.Name)
}

// UnreadNote is T24d for an emergency view naming its Unread replicas; ""
// for a planned view or when every replica was read.
func (v PromoteView) UnreadNote() string {
	if v.Mode != proto.PromoteEmergency || len(v.Unread) == 0 {
		return ""
	}
	return fmt.Sprintf(textOtherUnreadNote, strings.Join(v.Unread, ", "))
}

// replicaRead is how PromoteView learned whether a replica is read-only.
type replicaRead struct {
	// known: it answered (or, planned, its live report said both flags
	// ON); readOnly and superReadOnly are the answer.
	known, readOnly, superReadOnly bool
}

// readReplicas starts the live reads of reps for a promote in mode (spec
// 5.7, R-198), each one mysql.status bounded by otherReadTimeout, all at
// once on wg; the slot of each is filled once wg is done. Planned: every
// replica whose report is not live, is missing, or does not say both
// flags ON is read; one with a live report of both ON is not read again
// (its report stands as the answer). Emergency: every replica whose agent
// is connected is read. Only the answer's typed read_only and
// super_read_only are used.
func (r *Runner) readReplicas(ctx context.Context, wg *sync.WaitGroup, reps []store.Replica, mode string) []replicaRead {
	reads := make([]replicaRead, len(reps))
	for i, rep := range reps {
		if mode == proto.PromotePlanned {
			if rv, live := r.liveView(rep.ServerID); live && reportNoWrites(rv) {
				reads[i] = replicaRead{known: true, readOnly: true, superReadOnly: true}
				continue
			}
		}
		if !r.d.Hub.IsOnline(rep.ServerID) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, r.otherReadTimeout)
			defer cancel()
			var st proto.MySQLStatus
			if err := r.d.Hub.Call(cctx, rep.ServerID, "mysql.status", nil, &st); err != nil {
				r.log.Debug("replica read for promote", "server_id", rep.ServerID, "err", logErr(err))
				return
			}
			reads[i] = replicaRead{known: true, readOnly: st.ReadOnly, superReadOnly: st.SuperReadOnly}
		}()
	}
	return reads
}

// judge is what the read says of a replica whose last report is rv:
// writable when it answered anything but both flags ON (noWrites); when
// it could not be read, writableSilent if its last report may take
// writes, else unread.
func (rd replicaRead) judge(rv monitor.View) (writable, writableSilent, unread bool) {
	switch {
	case rd.known:
		return !noWrites(rd.readOnly, rd.superReadOnly), false, false
	case reportMayWrite(rv):
		return false, true, false
	}
	return false, false, true
}

// reportNoWrites and reportMayWrite: whether the report says both flags
// ON (noWrites) or anything else; neither when it has no answer of MySQL.
// readOnlyOffOnly reports whether rd answered read_only OFF with
// super_read_only ON, which T24's "super_read_only mati" does not word.
func (rd replicaRead) readOnlyOffOnly() bool {
	return rd.known && !rd.readOnly && rd.superReadOnly
}

func reportNoWrites(rv monitor.View) bool {
	return rv.Snap != nil && rv.Snap.MySQLOK && noWrites(rv.Snap.ReadOnly, rv.Snap.SuperReadOnly)
}

func reportMayWrite(rv monitor.View) bool {
	return rv.Snap != nil && rv.Snap.MySQLOK && !noWrites(rv.Snap.ReadOnly, rv.Snap.SuperReadOnly)
}

// OtherReplicaRefusal is the refusal a promote of this view meets over a
// replica of the topology, nil when none: the first one read writable
// (T24, both modes), else the first one not readable whose last report
// says writable (T24b, both modes), else on a planned promote the first
// one not readable (T24c). The consideration screen shows it before
// anything is typed; promoteRefusals refuses with it.
func (v PromoteView) OtherReplicaRefusal() error {
	for _, c := range v.Candidates {
		if c.Writable {
			return &PromoteWritableError{Code: "writable", Name: c.Name, ReadOnlyOffOnly: c.WritableReadOnlyOffOnly}
		}
	}
	for _, c := range v.Candidates {
		if c.WritableSilent {
			return &PromoteWritableError{Code: "writable_silent", Name: c.Name}
		}
	}
	if len(v.Outside) > 0 {
		return &PromoteWritableError{Code: "outside", Name: v.Outside[0]}
	}
	if v.Mode != proto.PromoteEmergency {
		for _, c := range v.Candidates {
			if c.Unread {
				return &PromoteWritableError{Code: "unreadable", Name: c.Name}
			}
		}
	}
	return nil
}

// promoteRefusals is every refusal of StartPromote between the read of
// the topology and the gate, for p against view; callers hold startMu.
// Its order is StartPromote's own as it was: a cutover still pending, an
// unlock of the master on its way (P11; StartPromote also asks before it
// reads the agents), a master whose agent does not log in to its MySQL
// (MasterRefusedError), the mode, the emergency's tick that the master is
// dead (D5), a planned promote's old master not yet settled (T4), the
// candidate a replica of this topology, branched replicas, another
// replica writable or not readable (T24, T24b, T24c), an earlier
// promotion unfinished, the promote lock (an emergency's clock rule, a
// planned promote's lock records or locked master), the candidate's
// eligibility, the master's agent version (SEC-62), a partial candidate,
// unreachable replicas, and another job of the topology or its servers.
// It sends nothing to an agent: it judges the view it is given. own is
// the promotion of the job a Retry runs again (0 for a start): it is not
// "an earlier promotion" (I-1). cand is the chosen candidate's row, mode
// the promotion's.
func (r *Runner) promoteRefusals(p PromoteParams, view PromoteView, topo store.Topology, own int64) (cand Candidate, mode string, err error) {
	if topo.CutoverPending {
		return Candidate{}, "", errCutoverStillPending
	}
	if err := r.refuseUnlockInFlight(topo.MasterServerID); err != nil {
		return Candidate{}, "", err
	}
	if view.MasterRefused {
		return Candidate{}, "", &MasterRefusedError{Master: view.Master.Name}
	}
	mode = view.Mode
	switch p.Mode {
	case "", mode:
	case proto.PromotePlanned:
		return Candidate{}, "", errors.New("promote terencana butuh agent master tersambung dan MySQL master hidup; status master sekarang hanya mengizinkan promote darurat")
	case proto.PromoteEmergency:
		return Candidate{}, "", errors.New("master masih sehat; jalankan promote terencana")
	default:
		return Candidate{}, "", fmt.Errorf("mode promote tidak dikenal: %q", p.Mode)
	}
	// An emergency while the old master still takes writes makes two
	// masters: the user ticks that it is dead or cut off (D5).
	if mode == proto.PromoteEmergency && !p.OldMasterDeadAck {
		return Candidate{}, "", ErrOldMasterAck
	}
	// An emergency is never held back by it: the master is gone.
	if mode == proto.PromotePlanned {
		if err := r.refuseOldMasterPending(topo); err != nil {
			return Candidate{}, "", err
		}
	}
	rep, err := r.d.Store.GetReplicaByServer(p.CandidateServerID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rep.TopologyID != topo.ID) {
		return Candidate{}, "", errors.New("kandidat bukan replika master ini")
	}
	if err != nil {
		return Candidate{}, "", err
	}
	i := slices.IndexFunc(view.Candidates, func(c Candidate) bool { return c.ServerID == p.CandidateServerID })
	if i < 0 {
		return Candidate{}, "", errors.New("kandidat bukan replika master ini")
	}
	cand = view.Candidates[i]
	if view.Branched && !p.AcceptBranched {
		return Candidate{}, "", errors.New("replika bercabang: masing-masing punya transaksi yang tidak dimiliki yang lain, " +
			"sehingga tidak ada replika yang memuat semuanya. Pilih satu dan setujui bahwa replika lain yang bercabang " +
			"dibangun ulang dari master baru")
	}
	// A replica that takes writes may be a master the panel does not
	// know about (an earlier promotion whose outcome was lost): read live
	// by PromoteView, never passed, also not by an emergency (R-198).
	if err := view.OtherReplicaRefusal(); err != nil {
		return Candidate{}, "", err
	}
	if prev, err := r.d.Store.LatestPromotion(topo.ID); err == nil && (own == 0 || prev.ID != own) &&
		(prev.Status == promotionRunning || prev.Status == promotionPartial) {
		// A detached candidate leaves the job without Ulangi.
		if d, ok, err := r.readDetachedPromote(topo); err != nil {
			return Candidate{}, "", err
		} else if ok {
			return Candidate{}, "", errors.New(r.detachedText(d))
		}
		return Candidate{}, "", errors.New("promote sebelumnya di topologi ini belum tuntas; buka pekerjaannya dan tekan Ulangi")
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Candidate{}, "", err
	}
	// A detached former candidate that takes writes refuses every path here
	// (a start, Ulangi of a job not sent, "Teruskan promote"); its own
	// writes stay behind, which only a start asks the tick for. A sent
	// promote finishes without coming here.
	start := own == 0 && p.ContinueJobID == "" && p.ClaimedJobID == ""
	if err := r.refuseFormerWrites(topo, view.Former, start, p.AcceptFormer); err != nil {
		return Candidate{}, "", err
	}
	switch {
	case mode == proto.PromoteEmergency:
		if err := r.refuseWhileLockMayStand(p.MasterServerID, verbEmergency); err != nil {
			return Candidate{}, "", err
		}
	case p.ContinueJobID != "" || p.ClaimedJobID != "":
		// "Teruskan promote", and Ulangi of a job whose lock the old master
		// reports claimed, pass T12b for the record of their own job only:
		// every other record of the master still refuses.
		if err := r.refuseOtherLockRecords(p.MasterServerID, cmp.Or(p.ContinueJobID, p.ClaimedJobID)); err != nil {
			return Candidate{}, "", err
		}
	default:
		if err := r.refusePlannedWhileLockStands(p.MasterServerID); err != nil {
			return Candidate{}, "", err
		}
	}
	// A held server is chosen in an emergency only while no other replica is
	// registered (D6). The view may be older than the dialog the operator
	// confirmed: the rows are read again here, under startMu.
	if mode == proto.PromoteEmergency && cand.Held {
		reps, srvs, oldMasters, err := r.promoteReplicas(topo.ID)
		if err != nil {
			return Candidate{}, "", err
		}
		if others := otherRegisteredReplicas(reps, srvs, oldMasters, cand.ServerID); len(others) > 0 {
			return Candidate{}, "", errors.New(heldOthersReason(others))
		}
	}
	if p.ContinueJobID != "" && mode == proto.PromotePlanned {
		// Every rule but the two "Teruskan promote" passes.
		if cand.ContinueReason != "" {
			return Candidate{}, "", fmt.Errorf("%s tidak bisa dipromosikan: %s", cand.Name, cand.ContinueReason)
		}
	} else if !cand.Eligible && !(p.ClaimedJobID != "" && cand.LinkRefusal() == cand.Reason) {
		// (A claimed lock stands already: a refused account never keeps the
		// promote from being finished.)
		return Candidate{}, "", fmt.Errorf("%s tidak bisa dipromosikan: %s", cand.Name, cand.Reason)
	}
	// SEC-62: on a planned promotion the master's agent takes part too.
	if mode == proto.PromotePlanned && r.agentOutdated(view.Master) {
		return Candidate{}, "", fmt.Errorf("agent master %s: Agent perlu dimutakhirkan", view.Master.Name)
	}
	if cand.Partial && !p.AcceptPartial {
		missing := "sebagian database"
		if len(cand.MissingDatabases) > 0 {
			missing = strings.Join(nameList(cand.MissingDatabases), ", ")
		}
		return Candidate{}, "", fmt.Errorf("%s hanya mereplikasi sebagian database; %s tidak akan ada di master baru. "+
			"Setujui itu dulu untuk melanjutkan", cand.Name, missing)
	}
	var unreachable []string
	for _, c := range view.Candidates {
		if c.ServerID != cand.ServerID && candidateUnreachable(c) && !slices.Contains(p.AcceptUnreachable, c.ServerID) {
			unreachable = append(unreachable, c.Name)
		}
	}
	if len(unreachable) > 0 {
		return Candidate{}, "", fmt.Errorf("replika berikut tidak terjangkau: %s. Setujui bahwa replika itu diarahkan ulang ke master baru "+
			"saat tersambung lagi untuk melanjutkan", strings.Join(unreachable, ", "))
	}
	if _, busy, err := r.d.Store.ActiveJobForTopology(topo.ID); err != nil {
		return Candidate{}, "", err
	} else if busy {
		return Candidate{}, "", fmt.Errorf("topologi ini %w", ErrBusy)
	}
	if err := r.refuseBusy(p.MasterServerID, "master"); err != nil {
		return Candidate{}, "", err
	}
	reps, err := r.d.Store.ListReplicas(topo.ID)
	if err != nil {
		return Candidate{}, "", err
	}
	for _, x := range reps {
		who := "replika "
		if srv, err := r.d.Store.GetServer(x.ServerID); err == nil && srv.Role == store.RoleQuarantined {
			who = "master lama " // an old master's row (its rebuild), no replica (promoteReplicas)
		}
		if err := r.refuseBusy(x.ServerID, who+r.nameOf(x.ServerID)); err != nil {
			return Candidate{}, "", err
		}
	}
	return cand, mode, nil
}

// topologyMasterUUIDs are the server uuids by which a server outside every
// topology is tied to the topology of master masterServerID (N8): the
// master's last well-formed uuid the Monitor kept (monitor.View
// LastServerUUID, which survives reports sent while MySQL did not answer
// and a panel restart, else the uuid of its last report); when the panel
// never had one, the source uuids in the retrieved GTID sets of the
// topology's registered replicas' last reports (the transactions each
// received from its source), each replica's own uuid left out. Only
// well-formed uuids (monitor.ServerUUIDForm) are kept: the reports are
// agent text. Sorted; none when nothing is known.
func (r *Runner) topologyMasterUUIDs(masterServerID int64) []string {
	mv, _ := r.view(masterServerID)
	if u := keptServerUUID(mv); u != "" {
		return []string{u}
	}
	topo, err := r.d.Store.GetTopologyByMaster(masterServerID)
	if err != nil {
		return nil
	}
	reps, _, _, err := r.promoteReplicas(topo.ID)
	if err != nil {
		r.log.Warn("replicas for the outside-master check", "server_id", masterServerID, "err", err)
		return nil
	}
	var out []string
	for _, rep := range reps {
		rv, _ := r.view(rep.ServerID)
		if rv.Snap == nil || rv.Snap.Replica == nil {
			continue
		}
		own, _ := monitor.ServerUUIDForm(rv.LastServerUUID)
		if own == "" {
			own, _ = monitor.ServerUUIDForm(rv.Snap.ServerUUID)
		}
		set, ok := parseGTIDSet(rv.Snap.Replica.RetrievedGTID)
		if !ok {
			continue
		}
		for k, iv := range set {
			u, _, _ := strings.Cut(k, ":")
			if u, ok := monitor.ServerUUIDForm(u); ok && len(iv) > 0 && u != own && !slices.Contains(out, u) {
				out = append(out, u)
			}
		}
	}
	slices.Sort(out)
	return out
}

// keptServerUUID is the server uuid of v's server as the panel knows it:
// the last well-formed one the Monitor kept (it survives reports sent while
// MySQL did not answer, and a panel restart), else the one of its last
// report when well formed; "" when neither.
func keptServerUUID(v monitor.View) string {
	if u, ok := monitor.ServerUUIDForm(v.LastServerUUID); ok {
		return u
	}
	if v.Snap != nil {
		if u, ok := monitor.ServerUUIDForm(v.Snap.ServerUUID); ok {
			return u
		}
	}
	return ""
}

// outsideMasters names the registered servers tied to a topology whose
// master has one of the server uuids masterUUIDs (topologyMasterUUIDs;
// none known: no server can be tied, so none is named). A server counts
// when it is in no topology (neither master nor replica), is not a
// topology's old master and not stored as quarantined, its live report
// says role pin master with MySQL writable, and its executed GTID set
// holds transactions of one of masterUUIDs. A stale or offline report and
// a report with no pin are not seen.
func (r *Runner) outsideMasters(masterUUIDs ...string) ([]string, error) {
	masterUUIDs = slices.DeleteFunc(slices.Clone(masterUUIDs), func(u string) bool { return u == "" })
	if len(masterUUIDs) == 0 {
		return nil, nil
	}
	srvs, err := r.d.Store.ListServers()
	if err != nil {
		return nil, err
	}
	topos, err := r.d.Store.ListTopologies()
	if err != nil {
		return nil, err
	}
	skip := map[int64]bool{}
	for _, t := range topos {
		skip[t.MasterServerID] = true
		skip[t.OldMasterServerID] = true
		reps, err := r.d.Store.ListReplicas(t.ID)
		if err != nil {
			return nil, err
		}
		for _, rep := range reps {
			skip[rep.ServerID] = true
		}
	}
	var out []string
	for _, s := range srvs {
		if skip[s.ID] || s.Role == store.RoleQuarantined {
			continue
		}
		rv, live := r.liveView(s.ID)
		if !live || rv.Snap == nil || rv.Snap.RolePin != "master" || !reportMayWrite(rv) {
			continue
		}
		if slices.ContainsFunc(masterUUIDs, func(u string) bool { return holdsSource(rv.Snap.GTIDExecuted, u) }) {
			out = append(out, s.Name)
		}
	}
	return out, nil
}

// holdsSource reports whether the GTID set executed holds a transaction of
// source uuid (tagged ones included).
func holdsSource(executed, uuid string) bool {
	set, ok := parseGTIDSet(executed)
	if !ok {
		return false
	}
	uuid = strings.ToLower(uuid)
	for k, iv := range set {
		if len(iv) > 0 && (k == uuid || strings.HasPrefix(k, uuid+":")) {
			return true
		}
	}
	return false
}

// MasterRefusedError refuses every promotion while the master's agent does
// not log in to its MySQL (monitor.StatusRefused): the master may be alive,
// so no emergency, and its agent cannot lock it, so no planned promote.
type MasterRefusedError struct{ Master string }

func (e *MasterRefusedError) Error() string { return fmt.Sprintf(textMasterRefused, e.Master) }

// textMasterRefused is P503; %[1]s is the master's name.
const textMasterRefused = "Promote belum bisa dijalankan: agent master %[1]s tidak masuk ke MySQL karena port MySQL yang tersimpan dijawab program " +
	"yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, jadi panel tidak tahu apakah MySQL master itu hidup. " +
	"Di halaman server %[1]s, bagian MySQL, pakai Hubungkan MySQL: kosongkan Host dan Port; bila itu gagal, isi keduanya dengan alamat dan port " +
	"mysqld (bukan port 33060) di sudo ss -ltnp; lalu buka halaman promote lagi. Bila mysqld tidak ada di daftar itu karena MySQL master mati, " +
	"hentikan program yang menjawab portnya; begitu panel membaca MySQL tidak menjawab, halaman promote menawarkan promote darurat. " +
	"Bila program itu terus muncul lagi dan master ini tidak akan dipakai lagi, matikan server %[1]s: sesudah agent-nya offline, promote darurat ditawarkan."
