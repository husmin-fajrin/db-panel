package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The candidate's rules for the old master's promote lock marker (spec 5.2).
// Which rule applies is chosen by this server's state, never by the call
// site and never by anything the panel sends: a live promote record of the
// old master selects the finishing rule (wired in the finishing rule's own
// task), no such record selects the first-opening rule below.

// markerRule is the rule a candidate reads the old master's marker under.
type markerRule int

const (
	// ruleFirstOpening: no live record of this old master. The marker must
	// be a lock for this server whose nonce was never used here.
	ruleFirstOpening markerRule = iota
	// ruleFinishing: this server holds a live record of this old master.
	ruleFinishing
)

// The refusals of the first-opening rule (spec section 9), character for
// character.

// P304: the old master's marker names another server. Arguments: the old master (host:port), the marker as markerDescr gives it.
const textMarkerOther = `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`

// P408: the old master's marker is the 62-character form, written by an agent
// that does not know the lease and the claim. The first opening is refused on
// it (spec 6.2 item 1, 6.6); a live record of the same nonce still finishes
// (finishingVerdict). Task 1's reinstall check (D16) passed, so this is P408,
// not P408b. Argument: the old master.
const textMarkerOldForm = `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`

// legacyFirstOpening (promote_legacy62_off.go, promote_legacy62_on.go) says
// whether the first opening takes a 62-character marker. In every production
// build it is the constant false: an assignment to it does not compile. Only
// under the build tag legacy62test is it a variable, which the candidate tests
// that still run on the fake old masters' 62-character default marker set (see
// export_legacy62_on_test.go); the rule itself is tested without the tag
// (TestCandidateRefuses62FirstOpeningP408).

// P384 (was P305, review W5 m-1): the old master is locked but holds no
// marker. The cause is said as the usual one (an older agent, or a lock set
// before the agent was updated), not the only one: a marker can also be
// absent on a current agent (a replication account made again) or meet the
// first-opening rule because this server's record went away. Argument: the
// old master.
const textMarkerAbsent = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`

// P384, last read (P385, was P383): the same refusal at the last read before writes
// open, where the run goes on to put things back. It prints there when the
// live record that let no marker pass at the first read is gone by the last
// read (root's set-role master removes it), or when a re-keyed record meets no
// marker. Argument: the old master.
const textMarkerAbsentLast = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini dibatalkan. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`

// P306: the marker changed between the first and the last read before writes are opened. Arguments: the old master, the marker first read, the marker last read (markerDescr).
const textMarkerChanged = `tanda kunci promote di master lama %s berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`

// P307, first read: the marker cannot be read. Arguments: the old master, the cause.
const textMarkerUnreadFirst = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu; promote replika lain bisa dijalankan dari halaman masternya`

// P307, last read: the marker cannot be read. Arguments: the old master, the cause.
const textMarkerUnreadLast = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`

// P319: the marker's nonce was already used by this server. Argument: the old master.
const textNonceUsed = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`

// P319, last read (P369, owner ruling): the same refusal at the last read before writes open, where the run goes on to put things back. Argument: the old master.
const textNonceUsedLast = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`

// P321: the old master's MySQL started again after the marker was written, with the start lock. Argument: the old master.
const textBootChanged = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman masternya`

// P321, last read (P370, owner ruling). Argument: the old master.
const textBootChangedLast = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan. Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman masternya`

// P324: the old master is locked for nobody. Argument: the old master.
const textMarkerNobody = `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master`

// P325: the used-nonce list cannot be read. Arguments: the list's file, the cause.
const textUsedListUnread = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

// P325, last read (P371, owner ruling). Arguments: the list's file, the cause.
const textUsedListUnreadLast = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote dibatalkan. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

// The texts of the finishing rule (spec section 9), character for character.

// P308: this server holds transactions of its own, has a live promote record,
// and the old master's marker is not the key of that record. Arguments: the old master, its transactions this server lacks (own), the marker as markerDescr gives it.
const textMasterInFactMarker = `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server`

// P309 is the state P264 gives when the old master's marker is not the key of this server's promote record. Argument: the marker as markerDescr gives it.
const textNotLockedForThis = `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)`

// textMarkerOtherKey (P337, not in the spec) is the refusal of the finishing
// rule, outside the master-in-fact branch and the no-channel opening, when the
// old master's marker is a lock for this server that is not the key of this
// server's promote record and the record was not moved to that lock. That is
// the state of a record without a key (an emergency record, or an older
// agent's: nothing ties it to a lock, so rekeyRecord leaves it), and, only in
// a run whose first read did not pass through the re-key, a record with a key
// that meets another lock at a later read. The way out is the one that exists
// there: when the guard has held this replica (it does so on its next round,
// both flags being ON and the record on file), "Start replika" on this
// replica's page proves nothing of its own is held (the old master is read),
// clears the hold and the record and runs replication again; a planned
// promote run after that starts without a record. The text is conditional on
// the hold because the button is offered only then. It does not say that
// nothing was changed: the same words stand for the first read and the last.
// Argument: the old master.
const textMarkerOtherKey = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote tidak dilanjutkan. Bila server ini ditahan, tekan "Start replika" di halaman replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu jalankan promote terencana lagi`

// textRekeyed (P326, spec 5.2) is the job log line (info) of a record moved to
// the new lock. Argument: the old master.
const textRekeyed = `catatan promote dari master lama %s berasal dari kunci promote sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan promote dilanjutkan sebagai promote baru`

// P446, P447, P448 (not in the spec, R248): P338, P366 and P337 for a -u read
// that saw the lease free. The old master is claimed and the panel can never
// open it, so P422's exit replaces the exit that promises a panel opening or
// a new promote from its page.
const (
	textRekeyRecordWriteFailedFree = `catatan promote server ini tidak bisa dipindahkan ke kunci promote yang baru (%v); catatan itu tetap memuat kunci lama, yang sudah dicatat terpakai, dan promote ditolak. ` + textExitAfterLease
	textRekeyRecordChangedFree     = `catatan promote server ini berubah selagi dipindahkan ke kunci promote yang baru (dihapus atau diganti oleh yang lain), dan kunci lamanya sudah dicatat terpakai; tidak ada yang ditulis ke catatan itu dan promote ditolak. ` + textExitAfterLease
	textMarkerOtherKeyFree         = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote tidak dilanjutkan. ` + textExitAfterLease
)

// textRekeyRecordWriteFailed (P338, not in the spec) refuses a run whose
// re-key put the old key in the used-key list and then could not rewrite the
// record: the record keeps the old key, so the run is finishable as before
// (the same lock again moves it; the finishing rule never reads the list).
// Argument: the cause.
const textRekeyRecordWriteFailed = `catatan promote server ini tidak bisa dipindahkan ke kunci promote yang baru (%v); catatan itu tetap memuat kunci lama, yang sudah dicatat terpakai, dan promote ditolak. Jalankan promote terencana lagi dari halaman masternya; bila server ini ditahan, tekan "Start replika" di halaman replika server ini lebih dulu`

// textRekeyRecordChanged (P366, not in the spec) refuses a run whose re-key
// found the record removed or holding another key after the used-key list took
// the old key: nothing was written to the record. The exits are P338's.
const textRekeyRecordChanged = `catatan promote server ini berubah selagi dipindahkan ke kunci promote yang baru (dihapus atau diganti oleh yang lain), dan kunci lamanya sudah dicatat terpakai; tidak ada yang ditulis ke catatan itu dan promote ditolak. Jalankan promote terencana lagi dari halaman masternya; bila server ini ditahan, tekan "Start replika" di halaman replika server ini lebih dulu`

// textRulesRecordUnread (P336, not in the spec) is the refusal when this
// server's role or promotion record cannot be read, so that it cannot be
// told whether a promote record of the old master is live: the cause. Nothing
// was changed and no button is named; the run can be repeated.
const textRulesRecordUnread = "peran atau catatan promosi server ini tidak bisa dibaca (%v), jadi tidak bisa dipastikan apakah " +
	"server ini menyimpan catatan promote yang masih berjalan dari master lama %s; promote ditolak dan tidak ada yang diubah di " +
	"server ini. Periksa berkas pin di direktori agent di server ini (pemilik, izin, isinya); jangan menghapusnya. Bila tidak " +
	"bisa dipulihkan, hubungi pengembang dbpanel"

// markerRuleFor reads this server's promote record once and picks the rule
// for p.OldSource: ruleFinishing with the record when it is live for that
// old master (Pins.LiveRecord), else ruleFirstOpening. A record, role or
// promotion record that cannot be read is an error, never "no record": the
// record's own file gives P184, the others P336. Nothing is changed.
func (d *Driver) markerRuleFor(p proto.PromoteParams) (markerRule, Promoting, error) {
	rec, live, err := d.pins.LiveRecord(peerKey(p.OldSource))
	if err != nil {
		if _, _, rerr := d.pins.ReadPromoting(); rerr != nil {
			return ruleFirstOpening, Promoting{}, &commands.ParamError{Msg: fmt.Sprintf(textPromotingUnread, rerr, "promote", d.pins.path(PromotingFile))}
		}
		return ruleFirstOpening, Promoting{}, &commands.ParamError{Msg: fmt.Sprintf(textRulesRecordUnread, err, peerKey(p.OldSource))}
	}
	if live {
		return ruleFinishing, rec, nil
	}
	return ruleFirstOpening, Promoting{}, nil
}

// legacyMarkerGloss is the gloss of a lock for this server in the 62-character
// form (P399). Agents of this version write the -u form only, so a 62-character
// marker is an older agent's and "versi lama" is true (R243).
const legacyMarkerGloss = "kunci versi lama untuk server ini"

// markerDescr is a marker as P304, P306, P307, P309 and P324 name it (P399).
// A marker that names no server (dbp-nobody, or none at all) reads "tidak satu
// server pun"; the nonce and the start time never appear. A lock for this
// server reads "kunci untuk server ini" in the -u form and legacyMarkerGloss
// in the 62-character form.
func markerDescr(m promoteMarker, selfUUID string) string {
	switch {
	case m.Kind != markerLock:
		return "tidak satu server pun"
	case m.UUID == markerUUID(selfUUID) && m.Lease:
		return "kunci untuk server ini"
	case m.UUID == markerUUID(selfUUID):
		return legacyMarkerGloss
	}
	return "kunci untuk server lain (server_uuid " + m.UUID + ")"
}

// markerUnread is the P307 refusal for the old master key: why is the cause
// markerReadable (or the read) gave. lastRead picks the form of the last read
// before writes are opened.
func markerUnread(key string, why error, lastRead bool) error {
	text := textMarkerUnreadFirst
	if lastRead {
		text = textMarkerUnreadLast
	}
	return &commands.ParamError{Msg: fmt.Sprintf(text, key, why)}
}

// firstOpeningCheck is nil when st, one marked read of the old master key,
// lets a candidate with server_uuid selfUUID that holds no live record open
// writes, else the refusal. All of: a lock marker for this server (another
// server's lock is P304, dbp-nobody P324, no marker P384 (P385 at the last
// read), an unreadable one
// P307), a nonce this server never used (P319; a used-nonce list that cannot
// be read P325), and, when the old master's init_file names the start lock,
// the start time in the marker the same start of MySQL as the one read now
// (P321). lastRead selects P307's form for the last read before writes open.
func (d *Driver) firstOpeningCheck(st PeerState, selfUUID, key string, lastRead bool) error {
	// The opening paths read a -u marker (the claim rules, promote_claim.go);
	// every reader that is not an opening path keeps markerReadable.
	m, err := st.markerReadableAny()
	if err != nil {
		return markerUnread(key, err, lastRead)
	}
	refuse := func(text string, args ...any) error { return &commands.ParamError{Msg: fmt.Sprintf(text, args...)} }
	// At the last read before writes open the run goes on to put things back
	// (restore), so the refusals end "promote dibatalkan", as P307 does.
	pick := func(first, last string) string {
		if lastRead {
			return last
		}
		return first
	}
	switch m.Kind {
	case markerAbsent:
		return refuse(pick(textMarkerAbsent, textMarkerAbsentLast), key)
	case markerNobody:
		return refuse(textMarkerNobody, key)
	}
	if m.UUID != markerUUID(selfUUID) {
		return refuse(textMarkerOther, key, markerDescr(m, selfUUID))
	}
	// The first opening takes only the -u form (spec 6.2, 6.6): a 62-character
	// marker is an older agent's lock, which cannot promise that no candidate
	// was ever given leave to open.
	if !m.Lease && !legacyFirstOpening {
		return refuse(textMarkerOldForm, key)
	}
	// A -u marker whose lease read free (R246): the old master is claimed,
	// which the panel can never open, so no text here promises a panel
	// opening or a new promote from its page.
	free := leaseReadFree(m, st)
	used, err := d.pins.NonceUsed(m.Nonce)
	if err != nil {
		if free {
			return refuse(textUsedListUnreadAfterLease, d.pins.path(UsedNoncesFile), err)
		}
		return refuse(pick(textUsedListUnread, textUsedListUnreadLast), d.pins.path(UsedNoncesFile), err)
	}
	if used {
		if free {
			return refuse(textNonceUsedAfterLease, key)
		}
		return refuse(pick(textNonceUsed, textNonceUsedLast), key)
	}
	if startLockInitFile(st.InitFile) && !sameBoot(m.Boot, st.BootEpoch) {
		if free {
			return refuse(textBootChangedAfterLease, key)
		}
		return refuse(pick(textBootChanged, textBootChangedLast), key)
	}
	// A new key is about to be used: the used-key list must still have room
	// (AG2-4, before any claim).
	return d.capRefusal(st, lastRead, free)
}

// leaseReadFree: m is a -u marker and st's read saw its lease free
// (IS_FREE_LOCK = 1). Held, NULL, unread and the 62-character form are false.
func leaseReadFree(m promoteMarker, st PeerState) bool {
	return m.Lease && st.LeaseRead && st.LeaseFree
}

// finishingVerdict reads st, one marked read of the old master, under the
// finishing rule (spec 5.2): ok when the marker is a lock marker for selfUUID
// with the key of rec (rec.Nonce, never empty), or no marker at all (an older
// agent on the old master); else m is the marker that was read. err is the
// cause when the marker cannot be read (markerReadable): never "no marker".
// The used-nonce list and init_file are not looked at: rec holds the key
// itself, and the old master under this server may have started with the
// start lock.
func finishingVerdict(st PeerState, selfUUID string, rec Promoting) (ok bool, m promoteMarker, err error) {
	m, err = st.markerReadableAny()
	if err != nil {
		return false, promoteMarker{}, err
	}
	switch {
	case m.Kind == markerAbsent:
		// A re-keyed record needs its lock: no marker is no proof for it.
		return !rec.Rekeyed, m, nil
	case m.Kind == markerLock && m.UUID == markerUUID(selfUUID) && rec.Nonce != "" && m.Nonce == rec.Nonce:
		return !rekeyedBootChanged(rec, st, m), m, nil
	}
	return false, m, nil
}

// rekeyedBootChanged: rec carries the re-key's mark, m is a lock marker, and
// the old master's init_file names the start lock with a start time other than
// the one in the marker: the first-opening rule's P321 condition, which a
// re-keyed record keeps until it passed a last read (spec 5.2, R201).
func rekeyedBootChanged(rec Promoting, st PeerState, m promoteMarker) bool {
	return rec.Rekeyed && m.Kind == markerLock && startLockInitFile(st.InitFile) && !sameBoot(m.Boot, st.BootEpoch)
}

// rekeyedStale is the P321 refusal (P370 at the last read) when finishingVerdict refused a read only
// because of rekeyedBootChanged (the marker is the record's own lock), else
// nil.
func rekeyedStale(rec Promoting, st PeerState, selfUUID, key string, lastRead bool) error {
	m, err := st.markerReadableAny()
	if err != nil || m.Kind != markerLock || m.UUID != markerUUID(selfUUID) || m.Nonce != rec.Nonce || !rekeyedBootChanged(rec, st, m) {
		return nil
	}
	if leaseReadFree(m, st) {
		return &commands.ParamError{Msg: fmt.Sprintf(textBootChangedAfterLease, key)}
	}
	if lastRead {
		return &commands.ParamError{Msg: fmt.Sprintf(textBootChangedLast, key)}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textBootChanged, key)}
}

// finishingCheck is the finishing rule's test of one marked read st (see
// finishingVerdict): ok, or state, P309, the old master's state for P264.
// err is the cause when the marker cannot be read; the caller refuses with
// P307 (markerUnread), never with P308 or P264.
func finishingCheck(st PeerState, selfUUID string, rec Promoting) (ok bool, state string, err error) {
	ok, m, err := finishingVerdict(st, selfUUID, rec)
	if err != nil || ok {
		return ok, "", err
	}
	return false, fmt.Sprintf(textNotLockedForThis, markerDescr(m, selfUUID)), nil
}

// ruleCheck is the refusal, or nil, of the rule markerRuleFor chose for one
// marked read st of the old master key. Under ruleFinishing: P307 for a
// marker that cannot be read, P324 for nobody, P304 for another server's lock,
// P337 for a lock for this server that is not the key of rec; the used list is
// never read. lastRead selects the last-read forms (P307's, and P385 for a
// re-keyed record that meets no marker) for the last read before writes open.
func (d *Driver) ruleCheck(rule markerRule, rec Promoting, st PeerState, selfUUID, key string, lastRead bool) error {
	if rule == ruleFirstOpening {
		return d.firstOpeningCheck(st, selfUUID, key, lastRead)
	}
	ok, m, err := finishingVerdict(st, selfUUID, rec)
	refuse := func(text string, args ...any) error { return &commands.ParamError{Msg: fmt.Sprintf(text, args...)} }
	switch {
	case err != nil:
		return markerUnread(key, err, lastRead)
	case ok:
		return nil
	case rec.Rekeyed && m.Kind == markerAbsent && lastRead:
		return refuse(textMarkerAbsentLast, key)
	case rec.Rekeyed && m.Kind == markerAbsent:
		return refuse(textMarkerAbsent, key)
	case rekeyedStale(rec, st, selfUUID, key, lastRead) != nil:
		return rekeyedStale(rec, st, selfUUID, key, lastRead)
	case m.Kind == markerNobody:
		return refuse(textMarkerNobody, key)
	case m.Kind == markerLock && m.UUID != markerUUID(selfUUID):
		return refuse(textMarkerOther, key, markerDescr(m, selfUUID))
	}
	if leaseReadFree(m, st) {
		return refuse(textMarkerOtherKeyFree, key)
	}
	return refuse(textMarkerOtherKey, key)
}

// ruleRun reads this server's server_uuid and applies ruleCheck to st. It
// returns the marker the read passed on (the lock marker, or the absent one
// under the finishing rule). An unreadable server_uuid refuses; nothing is
// changed.
func (d *Driver) ruleRun(ctx context.Context, db *sql.DB, rule markerRule, rec Promoting, st PeerState, key string, lastRead bool) (*promoteMarker, error) {
	self, err := selfServerUUID(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	if err := d.ruleCheck(rule, rec, st, self, key, lastRead); err != nil {
		return nil, err
	}
	m := st.MarkerA
	return &m, nil
}

// recordNonce is the key the promote record is written with once the rule
// passed: the lock marker of the first opening, the record's own key under the
// finishing rule ("" for a record that has none).
func recordNonce(rule markerRule, rec Promoting, st PeerState) string {
	if rule == ruleFinishing {
		return rec.Nonce
	}
	return st.MarkerA.Nonce
}

// selfServerUUID is this server's server_uuid, read once per run by each of
// the three planned paths that need it.
func selfServerUUID(ctx context.Context, db *sql.DB) (string, error) {
	var uuid string
	if err := db.QueryRowContext(ctx, "SELECT @@global.server_uuid").Scan(&uuid); err != nil {
		return "", fmt.Errorf("baca server_uuid: %w", err)
	}
	return strings.TrimSpace(uuid), nil
}

// rekeyFlags is rekeyRecord's read of this server's flags; tests replace it.
var rekeyFlags = func(ctx context.Context, db *sql.DB) (ro, sro bool, err error) {
	err = db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
	return ro, sro, err
}

// errFlagsMoved is rekeyRecord's answer when its own read finds this server's
// flags not both ON: it moved nothing, and promote classifies the call by
// these flags as step 1 does (resumeOpen). Its text is only for a caller that
// does not handle it.
type errFlagsMoved struct{ ro, sro bool }

func (e *errFlagsMoved) Error() string {
	return "read_only/super_read_only of this server not both ON at the re-key read"
}

// rekeyRecord moves the promote record rec (a live record of the old master
// key with a key n) to the lock the old master carries now, spec 5.2
// "Penggantian nomor": st, one marked read of the old master, names a lock for
// this server with another key n2. It does so only when, on that same read,
// all of: this server's flags are both ON (read again here), it holds no
// transaction the old master lacks (ownWrites against st's set) and lacks
// none of the old master's (behind: then not applicable), and n2 passes every first-opening condition (a never
// used key, the start time when the start lock is in force). The order is
// fixed: n goes into the used-key list, then the record is rewritten with n2
// (one file write, only over the record that still holds n), then P326. A
// state where it does not apply (no key in the record, a marker that is no
// lock for this server, the record's own key) is (false, nil) and nothing is
// touched. With a key in the record, an unreadable old master or marker is
// P307, a used n2 P319 (an unreadable list P325), the start time P321, own
// transactions P308; never P304. Flags not both ON: errFlagsMoved, nothing
// moved. A failure of either write refuses with its error; the old record
// stays (after the list took n, P338). It reads and writes only this server's
// own files and one flag read: nothing on the old master.
func (d *Driver) rekeyRecord(j *jobs.Job, db *sql.DB, st PeerState, selfUUID string, rec Promoting, key string) (rekeyed bool, err error) {
	if rec.Nonce == "" {
		return false, nil
	}
	m, err := st.markerReadableAny()
	if err != nil {
		return false, markerUnread(key, err, false)
	}
	if m.Kind != markerLock || m.UUID != markerUUID(selfUUID) || m.Nonce == rec.Nonce {
		return false, nil
	}
	ctx := j.Context()
	// A candidate that lacks transactions of the old master is not re-keyed
	// (R202): it could not be opened on this read, a held replica's
	// replication stays stopped, and moving the record would only repeat. It
	// is left to the finishing rule (P337), whose way out is Start replika.
	behind, err := peerOwnWrites(ctx, db, st.GTIDExecuted)
	if err != nil {
		return false, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	if behind != "" {
		return false, nil
	}
	ro, sro, err := rekeyFlags(ctx, db)
	if err != nil {
		return false, fmt.Errorf("baca read_only: %w; promote ditolak dan tidak ada yang diubah", err)
	}
	if !NoWrites(ro, sro) {
		return false, &errFlagsMoved{ro: ro, sro: sro}
	}
	own, err := ownWrites(ctx, db, st.GTIDExecuted)
	if err != nil {
		return false, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	if own != "" {
		return false, &commands.ParamError{Msg: fmt.Sprintf(textMasterInFactMarker, key, cutText(own, maxGTIDText), markerDescr(m, selfUUID))}
	}
	if err := d.firstOpeningCheck(st, selfUUID, key, false); err != nil {
		return false, err
	}
	if err := d.pins.addUsedNonce(rec.Nonce); err != nil {
		var unread *errUsedNoncesUnreadable
		if errors.As(err, &unread) {
			return false, usedNoncesText(err)
		}
		return false, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	crashPoint("rekey-after-list")
	if err := d.pins.RekeyPromoting(rec.Nonce, m.Nonce); err != nil {
		if errors.Is(err, errRekeyRecordChanged) {
			if leaseReadFree(m, st) {
				return false, &commands.ParamError{Msg: textRekeyRecordChangedFree}
			}
			return false, &commands.ParamError{Msg: textRekeyRecordChanged}
		}
		if leaseReadFree(m, st) {
			return false, &commands.ParamError{Msg: fmt.Sprintf(textRekeyRecordWriteFailedFree, err)}
		}
		return false, &commands.ParamError{Msg: fmt.Sprintf(textRekeyRecordWriteFailed, err)}
	}
	j.Logf("info", textRekeyed, key)
	return true, nil
}

// rekeyIfStale is the run's first read of the old master under the rule
// markerRuleFor chose: under the finishing rule it tries the re-key (a state
// where it does not apply leaves everything as it was), and when the record
// was moved it picks the rule from the state again, which reads the record
// now on file (key n2 beside the lock for n2: the finishing rule passes it).
// Later reads of the same run never call it: they compare with the marker
// this read passed (P306), under the rule their own state chooses. The caller
// calls it only when this server holds nothing the old master lacks.
func (d *Driver) rekeyIfStale(j *jobs.Job, db *sql.DB, p proto.PromoteParams, st PeerState, rule markerRule, rec Promoting, key string) (markerRule, Promoting, error) {
	if rule != ruleFinishing {
		return rule, rec, nil
	}
	self, err := selfServerUUID(j.Context(), db)
	if err != nil {
		return rule, rec, fmt.Errorf("%w; promote ditolak dan tidak ada yang diubah", err)
	}
	rekeyed, err := d.rekeyRecord(j, db, st, self, rec, key)
	if err != nil || !rekeyed {
		return rule, rec, err
	}
	return d.markerRuleFor(p)
}

// flagsMovedOf reports whether err is rekeyRecord's "flags not both ON"
// answer, with the flags it read.
func flagsMovedOf(err error) (ro, sro, ok bool) {
	var m *errFlagsMoved
	if errors.As(err, &m) {
		return m.ro, m.sro, true
	}
	return false, false, false
}
