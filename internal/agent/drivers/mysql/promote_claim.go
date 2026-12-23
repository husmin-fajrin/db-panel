package mysql

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The candidate's side of a planned promote over a -u marker (spec 6.2):
// before this server opens itself for writes it takes the claim on the old
// master, waits for the old master's lease to be free, reads the old master
// once more on the claim session, writes its promote record, checks twice that
// the claim and the marker are still as read, opens, and only then releases
// the claim. The outcome this prevents is two masters taking writes: a master
// that holds the lease can open itself, so the candidate opens only after it
// read the lease free on the session that holds the claim.
//
// Paths that meet a 62-character marker, no marker, or an emergency request
// pass no claim (a nil *openingClaim) and behave as they always did.

const (
	// claimWaitBudget is how long the candidate waits for the lease to be
	// free (spec 6.2 item 5).
	claimWaitBudget = 20 * time.Second
)

// claimPollEvery is how often the lease is polled (U-D4 fallback 1 s).
var claimPollEvery = 250 * time.Millisecond

// claimBudget is claimWaitBudget; tests shorten it.
var claimBudget = claimWaitBudget

// openClaimFn is openClaim; tests replace it with a scripted old master.
var openClaimFn = openClaim

// The texts of a claim that did not succeed (spec section 9).

// P398: the candidate's refusal. Arguments: the old master (host:port), the
// seconds of the wait, the cause (P398a to P398f). The existing restore
// sentence follows, as for every refusal of this run.
const textClaimFailedFmt = `promote ini dibatalkan sebelum tulis dibuka di server ini: klaim di master lama %s tidak selesai dalam %d detik (%s)`

const (
	// P398a: the lock was opened or replaced while the candidate waited.
	causeLockGone = `kunci promote master itu sudah dibuka atau diganti`
	// P398b: the claim session, or the read on it, failed. Argument: why.
	causeSessionLost = `sambungan ke master lama terputus: %s`
	// P398c: the lease is still held (or could not be read free). Argument:
	// the holder's connection id.
	causeLeaseHeld = `kunci sewa di master lama masih dipegang sambungan id %s (bisa agent master lama, bisa sambungan lain)`
	// P398d: the claim is held by another session. Arguments: the holder's
	// connection id twice (the second in the KILL).
	causeClaimHeld = `tanda klaim di master lama dipegang sambungan id %s; bila itu sambungan kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan, putuskan sambungan itu (KILL %s; sebagai root MySQL di master lama), atau jalankan di master lama sudo dbpanel agent unlock-master`
	// P398e: the claim could not be taken. Argument: why.
	causeClaimNotTaken = `tanda klaim tidak bisa diambil: %s`
	// P398f: the check right before the opening failed.
	causeClaimGone = `klaim terlepas atau tanda kunci berubah tepat sebelum tulis dibuka`
)

// P441 (not in the spec): P398c when the lease was never read held by an
// identifiable session (every poll answered NULL or an error, or the holder
// could not be read), so no id can be named. It is true whether the lease is
// held or only unreadable.
const causeLeaseHeldUnknown = `kunci sewa di master lama tidak terbaca bebas dan pemegangnya tidak terbaca (bisa agent master lama, bisa sambungan lain)`

// P442 (not in the spec): P398d when the holder of the claim could not be
// named (IS_USED_LOCK answered NULL or failed after GET_LOCK found it held),
// so there is no id to put in a KILL. The exit is the one that needs no id.
const causeClaimHeldUnknown = `tanda klaim di master lama dipegang sambungan lain yang idnya tidak terbaca; bila itu sambungan kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan, jalankan di master lama sudo dbpanel agent unlock-master`

// P307's cause when the lease is read held at the last read, after the wait
// said it was free (spec P399, "sebab baru P307").
const causeLeaseHeldAtLastRead = `kunci sewa master lama masih dipegang saat diperiksa terakhir`

// P421: P370 once the lease was read free. It has its own exits and no P422,
// because "Ulangi dari tahap ini" is always refused in that state.
// Argument: the old master.
const textBootChangedAfterLease = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan dan tidak bisa dituntaskan dengan "Ulangi dari tahap ini". Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master lama itu dikarantina: bangun ulang dari halaman servernya, lalu jalankan promote terencana baru. Bila master itu memang masih master: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P422: the exit sentence of every last-read text printed after the lease was
// read free, in place of that text's own exit.
// P445 (not in the spec, R247): the candidate without a channel and without
// transactions of its own lacks some of the old master's, read on the claim
// session after the lease read free. No "wait for the replica to catch up"
// (this server has no channel) and no panel opening.
const textBehindOnlyAfterLease = `server ini belum menerapkan semua transaksi master lama %s (kurang: %s); promote dibatalkan dan tidak ada yang diubah di server ini. ` + textExitAfterLease

const textExitAfterLease = `Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P407: the used-key list is at its limit, checked before any claim while the
// lease is still held. Argument: the list's file.
const textUsedListFull = `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; promote baru ke server ini ditolak dan tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya`

// P407b: the same limit once the lease is free (the old master is claimed).
// Argument: the list's file.
const textUsedListFullClaimed = `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; tulis tidak dibuka di server ini. Master lama sudah diklaim dan tetap terkunci. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`

// P443 (not in the spec): P319's last-read text (P369) after the lease was
// read free: its own exit ("jalankan promote terencana lagi dari halaman
// masternya") is replaced by P422, because the old master is claimed and
// stays locked. Argument: the old master.
const textNonceUsedAfterLease = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. ` + textExitAfterLease

// P444 (not in the spec): P325's last-read text (P371) after the lease was
// read free: its own exit is replaced by P422 for the same reason; the
// warning about the file stays. Arguments: the list's file, the cause.
const textUsedListUnreadAfterLease = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote dibatalkan. Jangan hapus atau ganti berkas itu dengan salinan lama. ` + textExitAfterLease

// textClaimFailed is P398 with its cause.
func textClaimFailed(key string, secs int, cause string) string {
	return fmt.Sprintf(textClaimFailedFmt, key, secs, cause)
}

// claimRefusal is P398 with cause, as the refusal the run returns.
func claimRefusal(key, cause string) error {
	return &commands.ParamError{Msg: textClaimFailed(key, int(claimWaitBudget/time.Second), cause)}
}

// holderID is a connection id for a text, "" when there is none.
func holderID(id uint64) string { return strconv.FormatUint(id, 10) }

// openingClaim is a claim the candidate holds on the old master: the claim
// session, and what the last check before the opening compares with.
type openingClaim struct {
	cs *claimSession
	// nonce and self are the key of the -u marker the candidate read and its
	// own server_uuid (hex): the last check wants exactly that marker.
	nonce, self string
	lease       string
	key         string
	// sent, when set, is called once the check right before the opening
	// statement passed and the statement is about to be sent.
	sent func()

	once sync.Once
}

// release gives the claim up (best effort: ending the session frees it).
// Safe to call twice and on nil.
func (oc *openingClaim) release() {
	if oc == nil {
		return
	}
	oc.once.Do(func() { oc.cs.Close() })
}

// recheck is step 8 of the opening rule: on the claim session, the claim is
// still this session's, the marker is still the -u marker with the nonce read
// at the start, and both flags are ON. Any failure is P398f; a session that
// cannot be read is P398b. It is called at exactly two places: right after the
// promote record was written, and right before the opening statement.
func (oc *openingClaim) recheck(ctx context.Context) error {
	rctx, cancel := context.WithTimeout(ctx, markedReadTimeout)
	defer cancel()
	err := oc.cs.RecheckBeforeOpen(rctx, oc.nonce, oc.self)
	if err == nil {
		return nil
	}
	var read *claimReadError
	switch {
	case errors.As(err, &read):
		return claimRefusal(oc.key, fmt.Sprintf(causeSessionLost, cutText(read.Error(), maxPeerErr)))
	case errors.Is(err, errClaimLost), errors.Is(err, errMarkerChanged), errors.Is(err, errFlagsNotOn):
		return claimRefusal(oc.key, causeClaimGone)
	}
	return claimRefusal(oc.key, fmt.Sprintf(causeSessionLost, cutText(err.Error(), maxPeerErr)))
}

// beforeOpen is the second site of the check: called by sendWriteOpening
// right before the opening statement, it runs the check and tells the caller
// the statement is about to go.
func (oc *openingClaim) beforeOpen(ctx context.Context) error {
	if err := oc.recheck(ctx); err != nil {
		return err
	}
	if oc.sent != nil {
		oc.sent()
	}
	return nil
}

// claimNeeded is true when the marker the pre-claim read passed is a -u
// marker: the paths that meet one take the claim (the opening rule); every
// other marker, and no marker, opens as before.
func claimNeeded(st PeerState) bool {
	return st.MarkerA.Kind == markerLock && st.MarkerA.Lease
}

// claimForOpening is steps 4 to 6 of the opening rule for a candidate whose
// pre-claim read pre passed rule (with rec the live record under the finishing
// rule) on a -u marker. It takes the claim, waits for the lease to be free,
// and reads the old master once more on the claim session (the lease free
// first, then the marker, the flags and the GTID set). It returns the claim
// and that read; the caller checks the GTID set against its own and goes on
// to the record (step 7). Every failure is an error with the claim released:
// P398 with its cause up to the wait, and the texts of the last read after
// it, whose exits no longer promise that the panel opens the old master.
func (d *Driver) claimForOpening(j *jobs.Job, p proto.PromoteParams, pre PeerState, rule markerRule, rec Promoting) (*openingClaim, PeerState, error) {
	ctx := j.Context()
	key := peerKey(p.OldSource)
	m := pre.MarkerA
	lease := leaseLockName(m.Nonce)
	if m.Kind != markerLock || !m.Lease || lease == "" {
		return nil, PeerState{}, claimRefusal(key, fmt.Sprintf(causeSessionLost, "tanda kunci tidak sah"))
	}
	cs, err := openClaimFn(ctx, p.OldSource)
	if err != nil {
		if ctx.Err() != nil {
			return nil, PeerState{}, ctx.Err()
		}
		var held *claimHeldError
		if errors.As(err, &held) {
			if held.Holder == 0 {
				return nil, PeerState{}, claimRefusal(key, causeClaimHeldUnknown)
			}
			id := holderID(held.Holder)
			return nil, PeerState{}, claimRefusal(key, fmt.Sprintf(causeClaimHeld, id, id))
		}
		return nil, PeerState{}, claimRefusal(key, fmt.Sprintf(causeClaimNotTaken, cutText(err.Error(), maxPeerErr)))
	}
	oc := &openingClaim{cs: cs, nonce: m.Nonce, self: m.UUID, lease: lease, key: key}
	fail := func(err error) (*openingClaim, PeerState, error) {
		oc.release()
		return nil, PeerState{}, err
	}

	// 5: wait for the lease. The candidate holds neither promoteMu nor a
	// flock here, and changes nothing on this server meanwhile.
	holder, err := cs.WaitLeaseFree(ctx, lease, claimPollEvery, claimBudget)
	switch {
	case errors.Is(err, errLeaseHeld):
		return fail(claimRefusal(key, leaseHeldCause(holder)))
	case err != nil:
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		return fail(claimRefusal(key, fmt.Sprintf(causeSessionLost, cutText(err.Error(), maxPeerErr))))
	}

	// 6: the last read, on the claim session. The lease was read free; from
	// here on no text promises that the panel opens the old master (R209).
	rctx, cancel := context.WithTimeout(ctx, markedReadTimeout)
	st, err := cs.FinalRead(rctx, signPromoteUnlock, lease)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		return fail(claimRefusal(key, fmt.Sprintf(causeSessionLost, cutText(err.Error(), maxPeerErr))))
	}
	if err := d.afterLeaseFree(oc, st, rule, rec); err != nil {
		return fail(err)
	}
	return oc, st, nil
}

// leaseHeldCause is P398c, or P441 when no holder was ever read.
func leaseHeldCause(holder uint64) string {
	if holder == 0 {
		return causeLeaseHeldUnknown
	}
	return fmt.Sprintf(causeLeaseHeld, holderID(holder))
}

// afterLeaseFree judges the last read st of the claim path (step 6): the lease
// free, the unlock sign free, the marker still the one read at the start, both
// flags ON, and the rule's own conditions once more. Every refusal here is one
// of the claim's or a last-read text with the exit of P422 (or P421).
func (d *Driver) afterLeaseFree(oc *openingClaim, st PeerState, rule markerRule, rec Promoting) error {
	key := oc.key
	m, err := st.markerReadableAny()
	if err != nil {
		return markerUnread(key, err, true)
	}
	// The marker is gone, nobody's, another server's, another key or another
	// form: the lock was opened or replaced. A marker that is absent never
	// prints P385 here: a claim needs a -u marker, and one that is not any
	// longer says the lock is gone. (A marker of another key also reads the
	// lease of the asked-about key as not free, so this comes first.)
	if m.Kind != markerLock || !m.Lease || m.UUID != markerUUID(oc.self) || m.Nonce != oc.nonce {
		return claimRefusal(key, causeLockGone)
	}
	// The lease was read free first, then the marker and the flags: a lease
	// that reads held now was taken again by someone else since the wait.
	if !st.LeaseRead {
		return markerUnread(key, errors.New(causeLeaseHeldUnknown), true)
	}
	if !st.LeaseFree {
		return markerUnread(key, errors.New(causeLeaseHeldAtLastRead), true)
	}
	if st.SignHeld {
		return &commands.ParamError{Msg: fmt.Sprintf(textUnlockSignSeen, key, holderText(st.SignHolder))}
	}
	if !NoWrites(st.ReadOnly, st.SuperReadOnly) {
		return claimRefusal(key, causeLockGone)
	}
	switch rule {
	case ruleFinishing:
		if rec.Nonce != m.Nonce {
			return claimRefusal(key, causeLockGone)
		}
		if rekeyedBootChanged(rec, st, m) {
			return &commands.ParamError{Msg: fmt.Sprintf(textBootChangedAfterLease, key)}
		}
	default:
		used, err := d.pins.NonceUsed(m.Nonce)
		if err != nil {
			return &commands.ParamError{Msg: fmt.Sprintf(textUsedListUnreadAfterLease, d.pins.path(UsedNoncesFile), err)}
		}
		if used {
			return &commands.ParamError{Msg: fmt.Sprintf(textNonceUsedAfterLease, key)}
		}
		if startLockInitFile(st.InitFile) && !sameBoot(m.Boot, st.BootEpoch) {
			return &commands.ParamError{Msg: fmt.Sprintf(textBootChangedAfterLease, key)}
		}
		if err := d.capRefusal(st, true, true); err != nil {
			return err
		}
	}
	return nil
}

// capRefusal is nil unless using one more key would pass the used-key list's
// soft cap: P407 while the lease is not read free (the panel can still open
// the old master), P407b once it is (the old master is claimed). An unreadable
// list is P325 as everywhere (a list that cannot be read is never room).
//
// The unreadable-list text follows the step: afterLease (steps 6 and 7, the
// lease was read free and the old master is claimed) is P444, whose exit is
// P422; lastRead (step 3) is P371; else P325.
func (d *Driver) capRefusal(st PeerState, lastRead, afterLease bool) error {
	atCap, err := d.pins.UsedNoncesAtCap()
	if err != nil {
		text := textUsedListUnread
		switch {
		case afterLease:
			text = textUsedListUnreadAfterLease
		case lastRead:
			text = textUsedListUnreadLast
		}
		return &commands.ParamError{Msg: fmt.Sprintf(text, d.pins.path(UsedNoncesFile), err)}
	}
	if !atCap {
		return nil
	}
	if st.LeaseFree {
		return &commands.ParamError{Msg: fmt.Sprintf(textUsedListFullClaimed, d.pins.path(UsedNoncesFile))}
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textUsedListFull, d.pins.path(UsedNoncesFile))}
}

// claimCapBeforeRecord is step 7's check, right before the promote record is
// written with a new key: the used-key list may have grown since the first
// reads (P407b, the old master is claimed). A record under the finishing rule
// keeps its own key and uses no new one.
func (d *Driver) claimCapBeforeRecord(oc *openingClaim, rule markerRule) error {
	if oc == nil || rule == ruleFinishing {
		return nil
	}
	return d.capRefusal(PeerState{LeaseFree: true}, true, true)
}
