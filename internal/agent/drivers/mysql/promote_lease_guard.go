package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The old master's side of the lease (spec 6.3): the lease session this agent
// holds for a candidate's lock, the guard that watches the claim, and the
// reading of "the lease is gone". Nothing here writes to MySQL, takes
// promoteMu, waits for the lock file's flock or takes a lease: a lease is
// taken once, by lockForPromote, and never again.
//
// The lease guard acts only on a lease this process holds, so a server with no
// lease (every server until lockForPromote takes one) costs it nothing.

// The causes written to ClaimCause (spec 6.1); they are texts the operator
// sees only inside P400's second %s, built by claimWhy.
const (
	claimCauseClaimed   = "diklaim"
	claimCauseLeaseLost = "sesi sewa putus"
	claimCauseRestart   = "agent menyala ulang"
)

// leaseGuardEvery is how often the guard looks at the claim (U-D4; the
// fallback is 1 s). Tests replace it.
var leaseGuardEvery = 250 * time.Millisecond

const (
	// leasePingEvery is how often the lease session is pinged, so that it is
	// not ended by idleness and a lost connection is seen.
	leasePingEvery = 10 * time.Second
	// leaseTickBudget bounds every statement of one guard round.
	leaseTickBudget = 5 * time.Second
	// claimTimeLayout is how the texts show a time.
	claimTimeLayout = "2006-01-02 15:04:05 UTC"
)

// leaseTickHook runs inside a guard round once it holds the flock ("flocked");
// tests replace it to change the file at that moment.
var leaseTickHook = func(stage string) {}

// textP400Fmt is P400 (spec 9): the master no longer holds the lease for the
// candidate. The first %s is the candidate's server_uuid, the second the why
// (claimWhy).
const textP400Fmt = "master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid %s (%s), " +
	"jadi kandidat itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. " +
	textP400Exit

// textP400Exit is P400's exit sentences, from "Untuk menuntaskan ...": P402's
// held form ends with all of them, and its unreadable form with the last one
// (textP400Cancel).
//
// The agent does not know the job's state, and a job that was canceled or
// superseded offers no "Ulangi dari tahap ini": the text names the job's page,
// never the button, and the exit when that page offers nothing.
const textP400Exit = "Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas waktu kunci lewat. " +
	"Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: " + textP400Cancel

// textP400Cancel is P400's cancelling sentence, from "jalankan di server ini ...".
const textP400Cancel = "jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu"

func textP400(uuid, why string) string { return fmt.Sprintf(textP400Fmt, uuid, why) }

// claimWhy is P400's second %s for a claimed lock l: how and when the lease
// went.
func claimWhy(l PromoteLock) string {
	at := claimedAtText(l)
	switch l.ClaimCause {
	case claimCauseClaimed:
		holder := l.ClaimHolder
		if holder == "" {
			holder = "yang tidak dikenal"
		}
		return fmt.Sprintf("diklaim sambungan %s pada %s", holder, at)
	case claimCauseLeaseLost:
		return fmt.Sprintf("sesi sewa terputus pada %s", at)
	case claimCauseRestart:
		return fmt.Sprintf("agent menyala ulang pada %s", at)
	}
	return fmt.Sprintf("kunci sewa tidak lagi dipegang pada %s", at)
}

// accountUnread stands for a claim holder's account that could not be read.
const accountUnread = "tidak terbaca"

// claimHolderText is a lock's ClaimHolder: the connection id of the claim's
// holder and its account, the id alone when account is "".
func claimHolderText(id uint64, account string) string {
	s := strconv.FormatUint(id, 10)
	if account != "" {
		s += " " + account
	}
	return s
}

// ClaimWhyForms are claimWhy's texts for every cause, kind of holder and kind
// of time. For the panel's test: the panel shows a claim's reason only in a
// form it knows (its claimWhyRe), so a rewording here must reach it.
func ClaimWhyForms() []string {
	var out []string
	for _, at := range []time.Time{{}, time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)} {
		for _, cause := range []string{"", claimCauseLeaseLost, claimCauseRestart} {
			out = append(out, claimWhy(PromoteLock{ClaimCause: cause, ClaimedAt: at}))
		}
		for _, holder := range []string{"", claimHolderText(41, ""), claimHolderText(41, accountUnread), claimHolderText(41, "dbpanel_repl@10.0.0.7")} {
			out = append(out, claimWhy(PromoteLock{ClaimCause: claimCauseClaimed, ClaimHolder: holder, ClaimedAt: at}))
		}
	}
	return out
}

// textClaimedAtUnknown stands where a text says when a lock was claimed and
// its file does not say.
const textClaimedAtUnknown = "waktu yang tidak tercatat"

// claimedAtText is when l was claimed, for a text.
func claimedAtText(l PromoteLock) string {
	if l.ClaimedAt.IsZero() {
		return textClaimedAtUnknown
	}
	return l.ClaimedAt.UTC().Format(claimTimeLayout)
}

// lockClaimed is the status fields of the lock file: nil, "" when there is no
// lock with ClaimRule (or none that can be read); otherwise whether it is
// Claimed and, when it is, P400's why.
func (d *Driver) lockClaimed() (*bool, string) {
	if d.pins == nil {
		return nil, ""
	}
	l, ok, err := d.pins.ReadLock()
	if err != nil || !ok {
		return nil, ""
	}
	return claimedOf(l)
}

func claimedOf(l PromoteLock) (*bool, string) {
	// A file with OpenDone was opened by this path: M is writable, and "no
	// longer holds the lease" would say it stays locked.
	if l.ClaimRule != 1 || !l.OpenDone.IsZero() {
		return nil, ""
	}
	claimed := l.Claimed
	if !claimed {
		return &claimed, ""
	}
	return &claimed, claimWhy(l)
}

// ---- the lease this process holds ----

// setLease keeps s as the lease of this agent. leaseMu is a leaf: it guards
// the pointer and its small state, never held across SQL or another lock.
func (d *Driver) setLease(s *leaseSession) {
	d.leaseMu.Lock()
	old := d.lease
	d.lease, d.leaseKept, d.leasePingAt, d.leaseLost = s, "", time.Time{}, false
	d.leaseMu.Unlock()
	if old != nil && old != s {
		old.Close()
	}
}

// leaseFor is the lease session for the lock marker nonce, nil when this
// process holds none for it.
func (d *Driver) leaseFor(nonce string) *leaseSession {
	name := leaseLockName(nonce)
	if name == "" {
		return nil
	}
	d.leaseMu.Lock()
	defer d.leaseMu.Unlock()
	if d.lease != nil && d.lease.Name == name {
		return d.lease
	}
	return nil
}

// currentLease is the lease this process holds, whatever its nonce.
func (d *Driver) currentLease() *leaseSession {
	d.leaseMu.Lock()
	defer d.leaseMu.Unlock()
	return d.lease
}

// dropLease releases the lease and forgets it (and that it was kept for
// nobody). The release runs outside leaseMu.
func (d *Driver) dropLease() { d.dropLeaseOf(nil) }

// dropLeaseOf drops s, or the lease held now when s is nil. Another lease
// than s stays.
func (d *Driver) dropLeaseOf(s *leaseSession) {
	d.leaseMu.Lock()
	cur := d.lease
	if cur == nil || (s != nil && cur != s) {
		d.leaseMu.Unlock()
		return
	}
	d.lease, d.leaseKept, d.leaseLost = nil, "", false
	d.leaseMu.Unlock()
	cur.Close()
}

// keepLeaseUntilNobody marks the lease for nonce as one that stays held after
// its lock file is gone, until nobody is written (spec 6.4 step 6).
func (d *Driver) keepLeaseUntilNobody(nonce string) {
	d.leaseMu.Lock()
	defer d.leaseMu.Unlock()
	if d.lease != nil && d.lease.Name == leaseLockName(nonce) {
		d.leaseKept = nonce
	}
}

// leaseKeptForNobody is the nonce of the lease kept for nobody, if any.
func (d *Driver) leaseKeptForNobody() (nonce string, ok bool) {
	d.leaseMu.Lock()
	defer d.leaseMu.Unlock()
	return d.leaseKept, d.leaseKept != "" && d.lease != nil
}

// leaseLostNow reports whether a ping of the held lease failed.
func (d *Driver) leaseLostNow() bool {
	d.leaseMu.Lock()
	defer d.leaseMu.Unlock()
	return d.leaseLost
}

// leaseReallyGone reports whether the lease of l is no longer held, judged
// only from the live lease session of this process (spec 6.4, "Sewa hilang"):
// a session that exists, answers a ping, and on which IS_USED_LOCK(lease) is
// its own CONNECTION_ID() holds it. No session, a failed ping, NULL or an
// error is gone, unless the caller's own context ended (decided false: nothing
// is written on that answer). l.LeaseConn is never read: MySQL reuses
// connection ids after a restart.
func (d *Driver) leaseReallyGone(ctx context.Context, l PromoteLock) (gone, decided bool) {
	s := d.leaseFor(l.Nonce)
	if s == nil || d.leaseLostNow() {
		return true, true
	}
	if ctx.Err() != nil {
		return false, false
	}
	pctx, cancel := context.WithTimeout(ctx, leaseTickBudget)
	defer cancel()
	// A caller whose context ended learns nothing from a failed statement:
	// "not decided", and the next round decides.
	if err := s.Ping(pctx); err != nil {
		return true, ctx.Err() == nil
	}
	own, err := s.Holds(pctx)
	if err != nil {
		return true, ctx.Err() == nil
	}
	return !own, true
}

// ---- the guard ----

// RunLeaseGuard runs leaseTick every leaseGuardEvery until ctx ends (the
// monitor runs it beside RunEvents). A round that fails is logged once a
// minute and the next one runs as usual.
func (d *Driver) RunLeaseGuard(ctx context.Context) {
	defer d.closeLeaseDB()
	for {
		d.guardPart("lease guard", func() {
			if err := d.leaseTick(ctx); err != nil && ctx.Err() == nil {
				d.warnLimited("lease guard round failed", "err", err)
			}
		})
		t := time.NewTimer(leaseGuardEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// leaseTick is one round of the lease guard. It acts only on the lease this
// process holds; it never takes promoteMu, never waits for the flock, never
// writes to MySQL and never takes a lease.
func (d *Driver) leaseTick(ctx context.Context) error {
	if d.pins == nil {
		return nil
	}
	s := d.currentLease()
	if s == nil {
		return nil
	}
	nonce := strings.TrimPrefix(s.Name, leasePrefix)
	tctx, cancel := context.WithTimeout(ctx, leaseTickBudget)
	defer cancel()

	l0, ok0, err := d.pins.ReadLock()
	if err != nil {
		// A lock file that cannot be read changes nothing: the lease stays.
		d.warnLimited("lease guard: promote lock file cannot be read", "err", err)
		return nil
	}
	d.pingLease(ctx, tctx, s)
	if !ok0 || l0.Nonce != nonce {
		d.leaseOrphaned(s, nonce)
		return nil
	}
	if l0.ClaimRule != 1 {
		return nil
	}
	if !l0.OpenDone.IsZero() {
		// Opened by this path: only finishOpening ends this state. Never
		// Claimed, never P400, and the lease goes with nobody, not here.
		return nil
	}
	if l0.Claimed {
		// The claim is on record already: the lease has no reason to stay.
		if kept, ok := d.leaseKeptForNobody(); !ok || kept != nonce {
			d.dropLeaseOf(s)
		}
		return nil
	}
	cause, holder := claimCauseLeaseLost, ""
	if !d.leaseLostNow() {
		db, err := d.leaseReadDB(tctx)
		if err != nil {
			d.warnLimited("lease guard: no session to read the claim", "err", err)
			return nil
		}
		id, held, err := lockHolder(tctx, db, claimLockName)
		if err != nil {
			d.warnLimited("lease guard: claim cannot be read", "err", err)
			return nil
		}
		if !held {
			return nil
		}
		acct, err := holderAccount(tctx, db, id)
		if err != nil {
			acct = ""
		}
		cause, holder = claimCauseClaimed, claimHolderText(id, acct)
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil {
		d.warnLimited("lease guard: lock file flock cannot be tried", "err", err)
		return nil
	}
	if !ok {
		// Another writer holds it (the CLI, an opening path, a re-lock):
		// the next round tries again.
		return nil
	}
	l, changed, release, err := d.markUnderFlock(unlock, nonce, cause, holder)
	if err != nil {
		d.warnLimited("lease guard: Claimed not written", "err", err)
		return nil
	}
	if !release {
		return nil
	}
	if changed {
		d.warn(textP400(l.CandidateUUID, claimWhy(l)))
	}
	// The file is written: only now is the lease released (never one kept
	// until nobody is written).
	if kept, ok := d.leaseKeptForNobody(); !ok || kept != nonce {
		d.dropLeaseOf(s)
	}
	return nil
}

// markUnderFlock is the part of a round that holds the flock (it releases it
// through unlock): the file is read again, and Claimed is written only when it
// is still the lock of nonce, with ClaimRule. release is false when the round
// stops without the file saying the lease may go; changed says this call
// wrote Claimed (l is the file as written).
func (d *Driver) markUnderFlock(unlock func(), nonce, cause, holder string) (l PromoteLock, changed, release bool, err error) {
	defer unlock()
	leaseTickHook("flocked")
	l, ok, err := d.pins.ReadLock()
	if err != nil || !ok || l.Nonce != nonce || l.ClaimRule != 1 || !l.OpenDone.IsZero() {
		return PromoteLock{}, false, false, err
	}
	if l.Claimed {
		return l, false, true, nil
	}
	changed, err = d.pins.markClaimedLocked(nonce, cause, holder, d.now())
	if err != nil || !changed {
		return PromoteLock{}, false, false, err
	}
	l, ok, err = d.pins.ReadLock()
	if err != nil || !ok {
		return PromoteLock{}, true, false, err
	}
	return l, true, true, nil
}

// pingLease pings the lease session when a ping is due; a failure marks the
// lease lost. A round cancelled with the agent marks nothing.
func (d *Driver) pingLease(ctx, tctx context.Context, s *leaseSession) {
	now := d.now()
	d.leaseMu.Lock()
	due := d.lease == s && !d.leaseLost && (d.leasePingAt.IsZero() || now.Sub(d.leasePingAt) >= leasePingEvery)
	d.leaseMu.Unlock()
	if !due {
		return
	}
	err := s.Ping(tctx)
	if err != nil && ctx.Err() != nil {
		return
	}
	d.leaseMu.Lock()
	if d.lease == s {
		d.leasePingAt = now
		if err != nil {
			d.leaseLost = true
		}
	}
	d.leaseMu.Unlock()
}

// leaseOrphaned handles a lease whose lock file is gone or is another lock's:
// it is dropped, for any lock file, unless it is kept for nobody. The file is
// read again under the flock (tried, never waited for): lockForPromote takes
// the lease and writes the file inside one hold of it.
func (d *Driver) leaseOrphaned(s *leaseSession, nonce string) {
	if kept, ok := d.leaseKeptForNobody(); ok && kept == nonce {
		return
	}
	unlock, ok, err := d.pins.tryFlockLock()
	if err != nil {
		d.warnLimited("lease guard: lock file flock cannot be tried", "err", err)
		return
	}
	if !ok {
		return
	}
	l, standing, rerr := d.pins.ReadLock()
	unlock()
	if rerr != nil {
		d.warnLimited("lease guard: promote lock file cannot be read", "err", rerr)
		return
	}
	if standing && l.Nonce == nonce {
		return
	}
	d.dropLeaseOf(s)
}

// leaseReadDB is the guard's own pool for reading the claim, opened once per
// host and kept (the guard reads every 250 ms).
func (d *Driver) leaseReadDB(ctx context.Context) (*sql.DB, error) {
	h, err := d.host()
	if err != nil {
		return nil, err
	}
	d.leaseDBMu.Lock()
	defer d.leaseDBMu.Unlock()
	if d.leaseDB != nil && d.leaseDBHost == h {
		return d.leaseDB, nil
	}
	if d.leaseDB != nil {
		d.leaseDB.Close()
		d.leaseDB, d.leaseDBHost = nil, nil
	}
	db, err := h.Open(ctx)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	d.leaseDB, d.leaseDBHost = db, h
	return db, nil
}

func (d *Driver) closeLeaseDB() {
	d.leaseDBMu.Lock()
	defer d.leaseDBMu.Unlock()
	if d.leaseDB != nil {
		d.leaseDB.Close()
		d.leaseDB, d.leaseDBHost = nil, nil
	}
}

// settleLeaseAtStart is the first thing a started agent does with a standing
// lock file (Register calls it before the monitor starts): this process holds
// no lease, so a lock with ClaimRule that is not Claimed is Claimed now, with
// cause "agent menyala ulang", before any guard round can open on it. An
// OpenedAt without OpenDone is cleared (the opening did not finish). A flock
// that cannot be had leaves the file as it is: the guard's own settling
// (settleOpening) does the same at its first round. A lock file that cannot
// be read is no error here: nothing settles it, and the guard's own rounds
// say so and keep the master locked.
func (d *Driver) settleLeaseAtStart() error {
	if d.pins == nil {
		return nil
	}
	l, ok, err := d.pins.ReadLock()
	if err != nil || !ok {
		return nil
	}
	if !l.OpenDone.IsZero() {
		// Opened by this path: M is writable, the guard finishes the file.
		return nil
	}
	if !(l.ClaimRule == 1 && !l.Claimed) && l.OpenedAt.IsZero() {
		return nil
	}
	unlock, err := d.pins.flockLock()
	if err != nil {
		return err
	}
	defer unlock()
	l, ok, err = d.pins.ReadLock()
	if err != nil || !ok {
		return nil
	}
	d.settleNotOpened(context.Background(), l, true)
	return nil
}
