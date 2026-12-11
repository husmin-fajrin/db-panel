package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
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

// P305: the old master is locked but holds no marker (an older agent, or a lock set before the agent was updated). Argument: the old master.
const textMarkerAbsent = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote: agent di master itu versi lama, atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`

// P306: the marker changed between the first and the last read before writes are opened. Arguments: the old master, the marker first read, the marker last read (markerDescr).
const textMarkerChanged = `tanda kunci promote di master lama %s berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`

// P307, first read: the marker cannot be read. Arguments: the old master, the cause.
const textMarkerUnreadFirst = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu; promote replika lain bisa dijalankan dari halaman masternya`

// P307, last read: the marker cannot be read. Arguments: the old master, the cause.
const textMarkerUnreadLast = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`

// P319: the marker's nonce was already used by this server. Argument: the old master.
const textNonceUsed = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`

// P321: the old master's MySQL started again after the marker was written, with the start lock. Argument: the old master.
const textBootChanged = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu "Ulangi dari tahap ini" memasang kunci baru`

// P324: the old master is locked for nobody. Argument: the old master.
const textMarkerNobody = `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master`

// P325: the used-nonce list cannot be read. Arguments: the list's file, the cause.
const textUsedListUnread = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

// The texts of the finishing rule (spec section 9), character for character.

// P308: this server holds transactions of its own, has a live promote record,
// and the old master's marker is not the key of that record. Arguments: the old master, its transactions this server lacks (own), the marker as markerDescr gives it.
const textMasterInFactMarker = `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server`

// P309 is the state P264 gives when the old master's marker is not the key of this server's promote record. Argument: the marker as markerDescr gives it.
const textNotLockedForThis = `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)`

// textMarkerOtherKey (P337, not in the spec) is the refusal of the finishing
// rule, outside the master-in-fact branch and the no-channel opening, when the
// old master's marker is a lock for this server that is not the key of this
// server's promote record (the lock was opened and set again, or the record
// carries no key). Nothing is said to have been changed: the same words stand
// for the first read and the last. Argument: the old master.
const textMarkerOtherKey = `tanda kunci promote di master lama %s menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan promote server ini; promote tidak dilanjutkan. Hubungi pengembang dbpanel untuk memeriksa catatan promote server ini`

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

// markerDescr is a marker as P304 and P306 name it. A marker that names no
// server (dbp-nobody, or none at all) reads "tidak satu server pun"; the
// nonce and the start time never appear.
func markerDescr(m promoteMarker, selfUUID string) string {
	switch {
	case m.Kind != markerLock:
		return "tidak satu server pun"
	case m.UUID == markerUUID(selfUUID):
		return "kunci untuk server ini"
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
// server's lock is P304, dbp-nobody P324, no marker P305, an unreadable one
// P307), a nonce this server never used (P319; a used-nonce list that cannot
// be read P325), and, when the old master's init_file names the start lock,
// the start time in the marker the same start of MySQL as the one read now
// (P321). lastRead selects P307's form for the last read before writes open.
func (d *Driver) firstOpeningCheck(st PeerState, selfUUID, key string, lastRead bool) error {
	m, err := st.markerReadable()
	if err != nil {
		return markerUnread(key, err, lastRead)
	}
	refuse := func(text string, args ...any) error { return &commands.ParamError{Msg: fmt.Sprintf(text, args...)} }
	switch m.Kind {
	case markerAbsent:
		return refuse(textMarkerAbsent, key)
	case markerNobody:
		return refuse(textMarkerNobody, key)
	}
	if m.UUID != markerUUID(selfUUID) {
		return refuse(textMarkerOther, key, markerDescr(m, selfUUID))
	}
	used, err := d.pins.NonceUsed(m.Nonce)
	if err != nil {
		return refuse(textUsedListUnread, d.pins.path(UsedNoncesFile), err)
	}
	if used {
		return refuse(textNonceUsed, key)
	}
	if startLockInitFile(st.InitFile) && !sameBoot(m.Boot, st.BootEpoch) {
		return refuse(textBootChanged, key)
	}
	return nil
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
	m, err = st.markerReadable()
	if err != nil {
		return false, promoteMarker{}, err
	}
	switch {
	case m.Kind == markerAbsent:
		return true, m, nil
	case m.Kind == markerLock && m.UUID == markerUUID(selfUUID) && rec.Nonce != "" && m.Nonce == rec.Nonce:
		return true, m, nil
	}
	return false, m, nil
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
// never read. lastRead selects P307's form for the last read before writes
// open.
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
	case m.Kind == markerNobody:
		return refuse(textMarkerNobody, key)
	case m.Kind == markerLock && m.UUID != markerUUID(selfUUID):
		return refuse(textMarkerOther, key, markerDescr(m, selfUUID))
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
