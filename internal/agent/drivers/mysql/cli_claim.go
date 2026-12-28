package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"
)

// Root's unlock-master on a candidate's promote lock (spec 6.4, "CLI
// unlock-master dengan kunci kandidat"): what the CLI reads and writes
// beyond the opening primitives of promote_opening.go. The CLI is another
// process: it holds no lease session, so it judges the lease from outside,
// and it takes the lock file's flock itself (LockFlockCLI). Every function
// here that touches the lock file says whether its caller holds that flock.

// ClaimState is what unlock-master reads about a candidate's lock before it
// asks root: whether the candidate may have opened (the lock is "claimed")
// and what to print about it (P404).
type ClaimState struct {
	Claimed bool
	// Cause is P404's second %s.
	Cause string
	// CandidateUUID is the candidate's server_uuid from the lock file.
	CandidateUUID string
	// PanelAddr is the lock's candidate address, which the panel chose and
	// which is printed as "belum tentu benar".
	PanelAddr string
	// SeenHosts are the replicas this agent recorded (the caller fills them
	// from the replicas-seen file); empty prints "tidak ada".
	SeenHosts []string
	// HolderID and HolderAccount are the claim's holder when it is held.
	HolderID      uint64
	HolderAccount string

	// kind is what MarkClaimedCLI writes as the claim's cause.
	kind claimKind
}

type claimKind int

const (
	claimKindNone claimKind = iota
	claimKindOnRecord
	claimKindHeld
	claimKindLeaseLost
	claimKindRestart
	claimKindOldAgent
)

// P404's second %s, in its five forms (spec section 9).
const (
	causeClaimedFmt   = "diklaim sambungan %s pada %s"
	causeClaimHeldFmt = "klaim dipegang sambungan id %s dari %s"
	causeLeaseLost    = "sesi sewa terputus"
	causeRestart      = "agent menyala ulang"
	causeOldAgent     = "kunci dipasang agent versi lama"
	// unknownAccount stands where a holder's account could not be read.
	unknownAccount = "tidak terbaca"
)

// leaseStartMargin is how far MySQL's start time now may differ from the
// lease's LeaseStart before the CLI reads the lease as lost: three clock
// reads and rounding, with room.
const leaseStartMargin = 5 * time.Second

// ReadClaimState reads whether l is claimed, as the CLI can tell from
// outside (spec 6.4 CLI 1): ClaimRule 0 (an older agent's lock), Claimed,
// the claim held, IS_USED_LOCK(lease) other than LeaseConn, or MySQL's start
// time (now minus Uptime) more than leaseStartMargin from LeaseStart. A read
// that gives NULL or an error is "claimed" too (doubt means claimed, Mn-b),
// and then err says what could not be read; Claimed is true whenever err is
// not nil. A lock with OpenDone is an opening this path finished: it is never
// claimed. The caller holds LockFlockCLI. SeenHosts is left to the caller.
func ReadClaimState(ctx context.Context, db *sql.DB, p *Pins, l PromoteLock) (ClaimState, error) {
	cs := ClaimState{CandidateUUID: l.CandidateUUID, PanelAddr: l.Candidate}
	if cs.PanelAddr == "" {
		cs.PanelAddr = l.Addr
	}
	if !l.OpenDone.IsZero() {
		return cs, nil
	}
	switch {
	case l.ClaimRule != 1:
		cs.Claimed, cs.Cause, cs.kind = true, causeOldAgent, claimKindOldAgent
		return cs, nil
	case l.Claimed:
		cs.Claimed, cs.Cause, cs.kind = true, onRecordCause(l), claimKindOnRecord
		return cs, nil
	}
	doubt := func(err error) (ClaimState, error) {
		cs.Claimed, cs.Cause, cs.kind = true, causeLeaseLost, claimKindLeaseLost
		return cs, err
	}
	if db == nil {
		return doubt(errors.New("MySQL tidak terjangkau"))
	}
	// The claim first: held means the candidate may be opening this moment.
	id, held, err := lockHolder(ctx, db, claimLockName)
	if err != nil {
		return doubt(fmt.Errorf("baca tanda klaim: %w", err))
	}
	if held {
		cs.HolderID = id
		acct, aerr := holderAccount(ctx, db, id)
		if aerr != nil {
			acct = unknownAccount
		}
		cs.HolderAccount = acct
		cs.Claimed, cs.kind = true, claimKindHeld
		cs.Cause = fmt.Sprintf(causeClaimHeldFmt, strconv.FormatUint(id, 10), acct)
		return cs, nil
	}
	lease := leaseLockName(l.Nonce)
	if lease == "" {
		return doubt(errors.New("nomor kunci sewa tidak sah"))
	}
	holder, leaseHeld, err := lockHolder(ctx, db, lease)
	if err != nil {
		return doubt(fmt.Errorf("baca kunci sewa: %w", err))
	}
	if !leaseHeld || holder != l.LeaseConn {
		cs.Claimed, cs.Cause, cs.kind = true, causeLeaseLost, claimKindLeaseLost
		return cs, nil
	}
	boot, err := readBootEpoch(ctx, db)
	if err != nil {
		return doubt(err)
	}
	if l.LeaseStart.IsZero() {
		return doubt(errors.New("waktu mulai kunci sewa tidak tercatat"))
	}
	if d := time.Unix(boot, 0).Sub(l.LeaseStart); d > leaseStartMargin || d < -leaseStartMargin {
		cs.Claimed, cs.Cause, cs.kind = true, causeRestart, claimKindRestart
		return cs, nil
	}
	return cs, nil
}

// onRecordCause is P404's second %s for a lock that is Claimed in its file.
func onRecordCause(l PromoteLock) string {
	switch l.ClaimCause {
	case claimCauseClaimed:
		holder := l.ClaimHolder
		if holder == "" {
			holder = "yang tidak dikenal"
		}
		return fmt.Sprintf(causeClaimedFmt, holder, claimedAtText(l))
	case claimCauseRestart:
		return causeRestart
	}
	return causeLeaseLost
}

// DoubtClaimState is the state of l when MySQL could not be reached to read
// it: claimed (doubt means claimed).
func DoubtClaimState(l PromoteLock) ClaimState {
	cs, _ := ReadClaimState(context.Background(), nil, nil, l)
	return cs
}

// MarkClaimedCLI writes Claimed to l's lock file, with the cause cs read,
// when cs says claimed and the file is a lock under the claim rule that is
// not Claimed and not opened: the same field the lease guard writes. An older
// agent's lock (ClaimRule 0) has no field to write and is left as it is. The
// caller holds LockFlockCLI.
func (p *Pins) MarkClaimedCLI(l PromoteLock, cs ClaimState) error {
	if !cs.Claimed || l.ClaimRule != 1 || l.Claimed || !l.OpenDone.IsZero() {
		return nil
	}
	cause, holder := claimCauseLeaseLost, ""
	switch cs.kind {
	case claimKindHeld:
		cause, holder = claimCauseClaimed, strconv.FormatUint(cs.HolderID, 10)+" "+cs.HolderAccount
	case claimKindRestart:
		cause = claimCauseRestart
	}
	_, err := p.markClaimedLocked(l.Nonce, cause, holder, time.Now())
	return err
}

// cliClaimPollEvery is how often WaitClaimFree looks at the claim.
var cliClaimPollEvery = 250 * time.Millisecond

// WaitClaimFree waits up to wait for the claim to be free (IS_FREE_LOCK = 1;
// NULL or an error is "not free"). A candidate in the middle of its opening
// reads dbp-nobody and lets go within seconds. When it is still not free,
// holderID and account name the holder (0 and "" when that could not be read,
// err then says why when the claim itself could not be read). The caller
// holds LockFlockCLI.
func WaitClaimFree(ctx context.Context, db *sql.DB, wait time.Duration) (holderID uint64, account string, free bool, err error) {
	deadline := time.Now().Add(wait)
	for {
		var ferr error
		free, ferr = lockFree(ctx, db, claimLockName)
		if ferr == nil && free {
			return 0, "", true, nil
		}
		err = ferr
		left := time.Until(deadline)
		if left <= 0 || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(min(cliClaimPollEvery, left)):
		case <-ctx.Done():
		}
	}
	id, held, herr := lockHolder(ctx, db, claimLockName)
	switch {
	case herr != nil:
		if err == nil {
			err = herr
		}
	case held:
		acct, aerr := holderAccount(ctx, db, id)
		if aerr != nil {
			acct = unknownAccount
		}
		return id, acct, false, nil
	default:
		// Not held now: it was let go between the two reads.
		if f, ferr := lockFree(ctx, db, claimLockName); ferr == nil && f {
			return 0, "", true, nil
		}
	}
	if err == nil {
		err = errors.New("tanda klaim tidak bebas, pemegangnya tidak terbaca")
	}
	return 0, "", false, err
}

// ClaimHolderCLI is who holds the claim now: held false when nobody does.
func ClaimHolderCLI(ctx context.Context, db *sql.DB) (id uint64, account string, held bool, err error) {
	id, held, err = lockHolder(ctx, db, claimLockName)
	if err != nil || !held {
		return 0, "", false, err
	}
	account, aerr := holderAccount(ctx, db, id)
	if aerr != nil {
		account = unknownAccount
	}
	return id, account, true, nil
}

// ErrClaimHeld is TakeClaimCLI's answer when another session holds the claim.
var ErrClaimHeld = errors.New("tanda klaim promote dipegang sambungan lain")

// CLIClaim is the claim (dbpanel_promote_claim) held by the CLI's opening
// connection during a forced opening (spec 6.4 CLI 6, the claim fence).
type CLIClaim struct{ conn *sql.Conn }

// TakeClaimCLI is GET_LOCK(claim, 0) on c, the connection that will open
// writes. It never waits: another holder is ErrClaimHeld (the check and the
// taking are one atomic step at MySQL), any other failure its own error.
func TakeClaimCLI(ctx context.Context, c *sql.Conn) (*CLIClaim, error) {
	taken, err := takeLock(ctx, c, claimLockName)
	if err != nil {
		return nil, err
	}
	if !taken {
		return nil, ErrClaimHeld
	}
	return &CLIClaim{conn: c}, nil
}

// OpenWrites is OpenWrites on the connection that holds the claim, with a
// second session of db to end it if its client gives up.
func (c *CLIClaim) OpenWrites(ctx context.Context, db *sql.DB) error {
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	return OpenWrites(ctx, c.conn, admin, waitOpenWrites)
}

// Release lets the claim go; the connection stays its owner's.
func (c *CLIClaim) Release() {
	if c != nil {
		releaseLock(c.conn, claimLockName)
	}
}

// Conn is the connection that holds the sign of unlock-master, which is the
// opening connection when the sign is held.
func (c *CLIUnlockSign) Conn() *sql.Conn { return c.s.Conn() }

// PromoteForcedFile is the record of forced openings (spec 6.4 CLI 6): written
// by the CLI, never read for a decision and never removed by the agent.
const PromoteForcedFile = "promote-forced"

// maxPromoteForcedLines bounds the record: older lines go first.
const maxPromoteForcedLines = 200

// AppendPromoteForced adds one line to the promote-forced record: the time,
// the claim's holder as P417 showed it and whether dbp-nobody was written. The
// record is only for people: a file that cannot be read is replaced.
func (p *Pins) AppendPromoteForced(at time.Time, holder string, nobodyWritten bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := p.path(PromoteForcedFile)
	old, ok, err := readTrustedFile(path, maxRecordSize)
	var lines []string
	if err == nil && ok {
		lines = strings.Split(strings.TrimRight(old, "\n"), "\n")
	}
	nobody := "tidak"
	if nobodyWritten {
		nobody = "ya"
	}
	holder = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, holder)
	lines = append(lines, fmt.Sprintf("%s pemegang=%s nobody=%s", at.UTC().Format(time.RFC3339), cutText(holder, 200), nobody))
	if len(lines) > maxPromoteForcedLines {
		lines = lines[len(lines)-maxPromoteForcedLines:]
	}
	return writePin(path, strings.Join(lines, "\n"))
}

// Dir is the directory the pins live in.
func (p *Pins) Dir() string { return p.dir }

// RemoveLockFileCLI removes the lock file when it is still the lock l named
// (same candidate, deadline and nonce), reporting whether it went. The caller
// holds LockFlockCLI; unlike ClearCandidateLockOf it does not take the flock.
func (p *Pins) RemoveLockFileCLI(l PromoteLock) (removed bool, err error) {
	cur, ok, err := p.ReadLock()
	if err != nil || !ok || cur.Candidate != l.Candidate || !cur.Deadline.Equal(l.Deadline) || cur.Nonce != l.Nonce {
		return false, err
	}
	if err := p.removeLockFile(); err != nil {
		return false, err
	}
	return true, nil
}

// SeenHosts is the hosts of the replicas-seen file at path, sorted.
func SeenHosts(path string) ([]string, error) {
	seen, err := readSeen(path)
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// ---- the marker, for the CLI ----

// MarkerInfo is what the CLI reads of this server's promote lock marker.
type MarkerInfo struct {
	// Leftover is a -u marker (the lease form), whose lock file the caller
	// knows is not there. UUID is the candidate's server_uuid from its name,
	// with hyphens, as the lock file keeps it; it is set for the 62-character
	// lock marker too, which is no leftover.
	Leftover bool
	UUID     string
}

// ReadMarkerCLI reads the marker. A server with no dbpanel_cek account has
// none (the zero MarkerInfo and no error); a marker that cannot be read is
// err, never "none".
func ReadMarkerCLI(ctx context.Context, db *sql.DB) (MarkerInfo, error) {
	m, err := readOwnMarkerFn(ctx, db)
	if _, none := err.(errNoReplAccount); none {
		return MarkerInfo{}, nil
	}
	if err != nil {
		return MarkerInfo{}, err
	}
	if m.Kind != markerLock {
		return MarkerInfo{}, nil
	}
	u := m.UUID
	if len(u) == 32 {
		u = u[:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:]
	}
	// The 62-character form names its candidate too, but is no leftover: the
	// old flow handles it (UUID is for P404 over a lock file that cannot be read).
	return MarkerInfo{Leftover: m.Lease, UUID: u}, nil
}

// NobodyIsWritten reads the marker again after a write that failed: true when
// it is dbp-nobody, or the server has no account to hold one (S2: the text
// follows the state that is there).
func NobodyIsWritten(ctx context.Context, db *sql.DB) (bool, error) {
	m, err := readOwnMarkerFn(ctx, db)
	if _, none := err.(errNoReplAccount); none {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return m.Kind == markerNobody, nil
}

// NobodyFirstCLI is root's step 3 (spec 6.4 CLI 3): a visible backup lock
// means no lift at all and an error naming the holder (S4; the flags stay as
// they are), else WriteNobodyFirst. The caller holds LockFlockCLI.
func NobodyFirstCLI(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error {
	if id, acct, ok, _ := backupHolderRead(ctx, db); ok {
		if acct == "" {
			acct = unknownAccount
		}
		return &backupHeldError{ID: id, Account: acct}
	}
	return WriteNobodyFirst(ctx, db, pins, liftLock)
}

// BackupHeldBy reports whether err is S4's refusal and who holds the backup
// lock.
func BackupHeldBy(err error) (id uint64, account string, ok bool) {
	var be *backupHeldError
	if errors.As(err, &be) {
		return be.ID, be.Account, true
	}
	return 0, "", false
}

// IsLockWaitTimeout reports whether err is MySQL's 1205 (lock wait timeout).
func IsLockWaitTimeout(err error) bool {
	var me *drv.MySQLError
	return errors.As(err, &me) && me.Number == 1205
}

// oddGrantError is a marker write that stopped at a dbp- grant it cannot
// revoke itself; its text is the one writeMarker always gave.
type oddGrantError struct {
	host, line string
}

func (e *oddGrantError) Error() string {
	return fmt.Sprintf("hak %s@%s yang memuat dbp- tidak bisa dicabut otomatis: %q", checkUserName, e.host, e.line)
}

// OddGrantObject reports whether err is that stop, and the object the grant
// is on, as the GRANT line wrote it (what a REVOKE names).
func OddGrantObject(err error) (object string, ok bool) {
	var oe *oddGrantError
	if !errors.As(err, &oe) {
		return "", false
	}
	_, rest, found := strings.Cut(oe.line, " ON ")
	if !found {
		return "", false
	}
	obj, _, _ := strings.Cut(rest, " TO ")
	return strings.TrimSpace(obj), obj != ""
}

// LeftoverRefusesOpenText is P418a for the CLI: it knows no cause the agent
// met (the agent's own tries are in its log), so the cause reads "belum
// diganti".
func LeftoverRefusesOpenText() string { return textLeftoverRefusesOpen(nil) }

// FormerReplicaNotWrittenText is P419.
func FormerReplicaNotWrittenText(err error) string {
	return fmt.Sprintf(textFormerReplicaNotWritten, err)
}

// ---- seams for tests of other packages ----

// lockWriteHook and lockRemoveHook are the seams of the lock file's disk
// failures (a full disk, a read-only file system): tests of other packages
// set them through SetLockFileHooks; nothing sets them in the agent.
var (
	lockWriteHook  = func(openedAt, openDone bool) error { return nil }
	lockRemoveHook = func() error { return nil }
)

// SetLockFileHooks makes the next writes of the lock file fail where write
// returns an error (it is told whether the file written carries OpenedAt and
// OpenDone) and its removal fail where remove does; a nil hook leaves that
// side as it is. It returns what undoes it. For tests.
func SetLockFileHooks(write func(openedAt, openDone bool) error, remove func() error) (restore func()) {
	oldW, oldR := lockWriteHook, lockRemoveHook
	if write != nil {
		lockWriteHook = write
	}
	if remove != nil {
		lockRemoveHook = remove
	}
	return func() { lockWriteHook, lockRemoveHook = oldW, oldR }
}

// SetDirSyncHook makes the sync of a directory after a rename or removal
// fail where fail returns an error. It returns what undoes it. For tests.
func SetDirSyncHook(fail func(dir string) error) (restore func()) {
	old := syncDirFn
	syncDirFn = func(dir string) error {
		if err := fail(dir); err != nil {
			return err
		}
		return old(dir)
	}
	return func() { syncDirFn = old }
}
