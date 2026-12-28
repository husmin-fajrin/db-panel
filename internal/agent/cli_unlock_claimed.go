package agent

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Root's unlock-master on a candidate's promote lock, in any role (spec 6.4,
// "CLI unlock-master dengan kunci kandidat", items 1 to 6). The CLI is another
// process and holds no lease session, so it judges the lease from outside
// (mysql.ReadClaimState) and takes the lock file's flock itself.
//
//  1. The unlock sign (R213), then the flock, then the state is read. A
//     claimed lock gets Claimed in its file, the flock is let go, P404 is
//     printed and the question asked: never a question under the flock.
//  2. After "ya": the sign, the flock again and held to the end of item 5, the
//     lock read again (changed: the existing text, exit 1).
//  3. dbp-nobody first (P413 on failure, P426 where the put-back did not land).
//  4. The claim must be free within 30 s (P414).
//  5. The opening order of spec 6.4 on a master, or the lock file removed on
//     another role (a claimed lock first writes E2: P392d, P419).
//  6. Without --ya, a failure of 3 or 4 is followed by P417 and the last
//     resort, typed "buka paksa": the flock again, the lock read again, the
//     claim fence (the claim free is taken on the opening connection, held
//     by the same connection P417 showed is accepted, any other stops), then
//     item 5 without nobody.
//
// The MySQL side is behind unlockSession so that the order can be shown
// without a server (cli_unlock_claimed_test.go); realUnlockSession is the
// one on a real pool.

const forceOpenAnswer = "buka paksa"

// unlockSessionFor bounds one phase of the command that talks to MySQL: the
// claim wait alone takes up to 30 s.
var unlockSessionFor = 5 * time.Minute

// unlockClaimWait is how long item 4 waits for the claim.
var unlockClaimWait = 30 * time.Second

// crashCode is what the command returns when a test's crash hook stopped it
// at a point of the opening order (what a killed process would leave behind).
const crashCode = 137

// unlockStepHook runs at the points of the opening order ("after-nobody",
// "after-claim", "after-openedat", "after-openwrites", "after-opendone",
// "after-remove"); true makes the command stop there as a crash would.
// Nothing sets it in the agent.
var unlockStepHook = func(point string) bool { return false }

// SetUnlockCrashHook sets unlockStepHook and returns what undoes it. It is for
// tests of other packages that cut root's unlock-master at a point of the
// opening order and then run the agent's guard.
func SetUnlockCrashHook(f func(point string) bool) (restore func()) {
	old := unlockStepHook
	unlockStepHook = f
	return func() { unlockStepHook = old }
}

// holderInfo is one MySQL session named in a text.
type holderInfo struct {
	ID      uint64
	Account string
}

// newHolder is a holder whose account, a name from MySQL, is as root's
// terminal may show it.
func newHolder(id uint64, account string) holderInfo {
	return holderInfo{ID: id, Account: printable(account)}
}

// nobodyFailure is why dbp-nobody could not be written (item 3).
type nobodyFailure struct {
	Cause error
	// PutBack is P426's text when the put-back did not land.
	PutBack string
	// Timeout is a lock wait timeout (1205).
	Timeout bool
	// Backup is the backup lock's holder when one is in view.
	Backup *holderInfo
	// OddSchema is the schema of a dbp- grant the marker step cannot revoke
	// (database level); OddObject is the object when it is not that.
	OddSchema, OddObject string
	// OddUnnamed: the object's name is not plain; no statement is printed.
	OddUnnamed bool
}

// markerState is what the CLI read of the marker of a master with no lock
// file.
type markerState struct {
	Leftover bool   // a -u marker stands
	UUID     string // its candidate's server_uuid
	Err      error  // the marker could not be read
}

// plainGrantObject is a schema or table as SHOW GRANTS quotes it, with no
// quote inside a name: what a REVOKE printed for root may name.
var plainGrantObject = regexp.MustCompile("^`([^`]+)`\\.(?:\\*|`[^`]+`)$")

// setOdd records the object of a dbp- grant that cannot be taken away
// automatically: a schema, a table, or an object no statement is printed for
// (its name is not plain, so a pasted line might not be what it looks like).
func (nf *nobodyFailure) setOdd(obj string) {
	m := plainGrantObject.FindStringSubmatch(obj)
	switch {
	case m == nil || printable(obj) != obj:
		nf.OddUnnamed = true
	case strings.HasSuffix(obj, ".*"):
		nf.OddSchema = m[1]
	default:
		nf.OddObject = obj
	}
}

// unlockClaim is the claim held by the CLI's opening connection.
type unlockClaim interface{ Release() }

// unlockSession is what the flow needs of MySQL.
type unlockSession interface {
	// ClaimState reads l's state from outside (doubt means claimed).
	ClaimState(ctx context.Context, l mysql.PromoteLock) (mysql.ClaimState, error)
	// NobodyFirst writes dbp-nobody (the backup lock read first); nil is
	// written, or no account to hold one.
	NobodyFirst(ctx context.Context) *nobodyFailure
	// NobodyWritten reads the marker again: dbp-nobody, or no account.
	NobodyWritten(ctx context.Context) (bool, error)
	ClaimHolder(ctx context.Context) (h holderInfo, held bool, err error)
	BackupHolder(ctx context.Context) (h holderInfo, held bool, err error)
	// WaitClaimFree waits for the claim; not free names who still holds it.
	WaitClaimFree(ctx context.Context, wait time.Duration) (h holderInfo, free bool, err error)
	// TakeClaim is GET_LOCK(claim, 0) on the opening connection.
	TakeClaim(ctx context.Context) (c unlockClaim, taken bool, err error)
	// OpenWrites opens on the opening connection (the claim's, when held).
	OpenWrites(ctx context.Context, c unlockClaim) error
	LockWrites(ctx context.Context) error
	Flags(ctx context.Context) (ro, sro bool, err error)
	Marker(ctx context.Context) markerState
	// RecordForced keeps the armed entries of the -u markers that stand after
	// an opening without dbp-nobody (mysql.RecordForcedOpening).
	RecordForced(ctx context.Context, shown mysql.LeftoverNote, l mysql.PromoteLock) error
	// MarkerStep is the marker step after an opening (unlockMarkerStep).
	MarkerStep(ctx context.Context) error
	// Pool is the pool the conversion of the armed record after "ya" reads
	// the marker, the flags and MySQL's start time on (ruling R292).
	Pool() *sql.DB
	Close()
}

// openUnlockSession opens the MySQL of the agent in p's directory; sign, when
// held, is the opening connection. Tests replace it.
var openUnlockSession = func(p *mysql.Pins, sign *mysql.CLIUnlockSign) (unlockSession, error) {
	h, err := cliMySQLHost(p.Dir())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
	defer cancel()
	db, err := h.Open(ctx)
	if err != nil {
		return nil, err
	}
	return newRealUnlockSession(db, p, sign), nil
}

// ---- the real session ----

type realUnlockSession struct {
	db   *sql.DB
	p    *mysql.Pins
	sign *mysql.CLIUnlockSign
}

func newRealUnlockSession(db *sql.DB, p *mysql.Pins, sign *mysql.CLIUnlockSign) *realUnlockSession {
	return &realUnlockSession{db: db, p: p, sign: sign}
}

func (s *realUnlockSession) ClaimState(ctx context.Context, l mysql.PromoteLock) (mysql.ClaimState, error) {
	return mysql.ReadClaimState(ctx, s.db, s.p, l)
}

func (s *realUnlockSession) NobodyFirst(ctx context.Context) *nobodyFailure {
	err := mysql.NobodyFirstCLI(ctx, s.db, s.p, cliLiftLock)
	if err == nil {
		return nil
	}
	nf := &nobodyFailure{Cause: err}
	if text, ok := mysql.IsPutBackPending(err); ok {
		nf.PutBack = text
	}
	if id, acct, ok := mysql.BackupHeldBy(err); ok {
		h := newHolder(id, acct)
		nf.Backup = &h
		nf.Cause = errors.New("kunci backup MySQL sedang dipegang")
	}
	nf.Timeout = mysql.IsLockWaitTimeout(err)
	if obj, ok := mysql.OddGrantObject(err); ok {
		nf.setOdd(obj)
	}
	// A holder in view after the failure belongs in the text (P413).
	if nf.Backup == nil && nf.PutBack == "" {
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if id, acct, ok, _ := mysql.BackupLockHolder(bctx, s.db); ok {
			if acct == "" {
				acct = "tidak terbaca"
			}
			h := newHolder(id, acct)
			nf.Backup = &h
		}
		cancel()
	}
	return nf
}

func (s *realUnlockSession) NobodyWritten(ctx context.Context) (bool, error) {
	return mysql.NobodyIsWritten(ctx, s.db)
}

func (s *realUnlockSession) ClaimHolder(ctx context.Context) (holderInfo, bool, error) {
	id, acct, held, err := mysql.ClaimHolderCLI(ctx, s.db)
	return newHolder(id, acct), held, err
}

func (s *realUnlockSession) BackupHolder(ctx context.Context) (holderInfo, bool, error) {
	id, acct, ok, err := mysql.BackupLockHolder(ctx, s.db)
	if ok && acct == "" {
		acct = "tidak terbaca"
	}
	return newHolder(id, acct), ok, err
}

func (s *realUnlockSession) WaitClaimFree(ctx context.Context, wait time.Duration) (holderInfo, bool, error) {
	id, acct, free, err := mysql.WaitClaimFree(ctx, s.db, wait)
	return newHolder(id, acct), free, err
}

// realClaim is the claim of the real session; own is the connection it was
// taken on when the session opened it for the purpose.
type realClaim struct {
	c   *mysql.CLIClaim
	own *sql.Conn
}

func (c *realClaim) Release() {
	c.c.Release()
	if c.own != nil {
		c.own.Close()
		c.own = nil
	}
}

func (s *realUnlockSession) TakeClaim(ctx context.Context) (unlockClaim, bool, error) {
	var own *sql.Conn
	var conn *sql.Conn
	if s.sign != nil {
		conn = s.sign.Conn()
	} else {
		var err error
		if own, err = s.db.Conn(ctx); err != nil {
			return nil, false, fmt.Errorf("buka sambungan MySQL: %w", err)
		}
		conn = own
	}
	c, err := mysql.TakeClaimCLI(ctx, conn)
	if err != nil {
		if own != nil {
			own.Close()
		}
		if errors.Is(err, mysql.ErrClaimHeld) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &realClaim{c: c, own: own}, true, nil
}

func (s *realUnlockSession) OpenWrites(ctx context.Context, c unlockClaim) error {
	if s.sign != nil {
		return s.sign.OpenWrites(ctx)
	}
	if rc, ok := c.(*realClaim); ok && rc != nil {
		return rc.c.OpenWrites(ctx, s.db)
	}
	return mysql.CLIOpenWrites(ctx, s.db)
}

func (s *realUnlockSession) LockWrites(ctx context.Context) error {
	_, err := mysql.CLILockWrites(ctx, s.db)
	return err
}

func (s *realUnlockSession) Flags(ctx context.Context) (ro, sro bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
	return ro, sro, err
}

func (s *realUnlockSession) Marker(ctx context.Context) markerState {
	m, err := mysql.ReadMarkerCLI(ctx, s.db)
	if err != nil {
		return markerState{Err: err}
	}
	return markerState{Leftover: m.Leftover, UUID: m.UUID}
}

func (s *realUnlockSession) RecordForced(ctx context.Context, shown mysql.LeftoverNote, l mysql.PromoteLock) error {
	return mysql.RecordForcedOpening(ctx, s.p, s.db, shown, l)
}

func (s *realUnlockSession) MarkerStep(ctx context.Context) error {
	return unlockMarkerStep(ctx, s.db, s.p, cliLiftLock)
}

func (s *realUnlockSession) Pool() *sql.DB { return s.db }

func (s *realUnlockSession) Close() { s.db.Close() }

// ---- texts that are not in the spec ----

const (
	// textP452 is P452 (not in the spec): the claim is not free and its
	// holder could not be read (%v is why), the case P414 cannot name.
	textP452 = "server ini tidak dibuka: tanda klaim promote di MySQL server ini tidak bisa dipastikan bebas (%v). " +
		"Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal dalam beberapa detik; jalankan perintah ini lagi. " +
		"Bila ini bertahan, jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"
	// textP452Forced is P452 where dbp-nobody was not written (the last
	// resort's claim fence): no word of a marker that was replaced.
	textP452Forced = "server ini tidak dibuka: tanda klaim promote di MySQL server ini tidak bisa dipastikan bebas atau milik sambungan yang tertulis di atas (%v). " +
		"Jalankan perintah ini lagi tanpa --ya, sesudah memastikan langkah 1 sampai 3 dari teks JALAN TERAKHIR di atas"
	// textP453Sentence is the sentence of P414 that says the marker was
	// replaced; P453 (not in the spec) is P414 without it, for the claim
	// fence of the last resort when dbp-nobody was not written.
	textP453Sentence = "Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal dalam beberapa detik; jalankan perintah ini lagi. "
	// textP454 is P454 (not in the spec): the question of a master with no
	// lock file whose MySQL still holds a lock marker of the -u form.
	textP454 = "Server ini tidak punya berkas kunci promote, tetapi MySQL-nya masih memuat tanda kunci promote lama. Perintah ini mengganti tanda itu lebih dulu, " +
		"lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau replika mana pun; bila salah satunya sudah menjadi master, " +
		"Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// textP463 is P463 (not in the ruling R278): the question of a master with
	// no candidate's lock file while the agent's note of a candidate that may
	// have opened stands, or its armed entry (the marker may still be -u or
	// already replaced; a lock-master lock may stand). %s is that candidate's
	// server_uuid.
	textP463 = "Agent server ini mencatat bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis. Perintah ini mengganti tanda kunci promote di MySQL-nya bila masih ada, " +
		"lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau replika mana pun; bila server itu sudah menjadi master, " +
		"Anda akan punya dua master yang bisa ditulis. Bila perintah ini berhenti sesudah ya sebelum selesai, catatan itu bisa tetap ada; " +
		"selama catatan itu ada, agent (bila berjalan) mengunci MySQL server ini baca-saja, juga bila sekarang bisa ditulis, dan jalan keluarnya menjalankan perintah ini lagi. " +
		"Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
	// textP464 is P464 (not in the ruling R278): the server was opened but
	// the note could not be removed; %v is why.
	textP464 = "MySQL server ini sudah bisa ditulis, tetapi catatan kandidat promote di server ini tidak bisa dihapus (%v). " +
		"Selama catatan itu ada, agent server ini (bila berjalan) mengunci MySQL server ini baca-saja lagi dalam sekitar 30 detik, " +
		"server ini tidak bisa dibuka dari panel, dan promote terencana dan lock-master ditolak. " +
		"Perbaiki sebabnya lalu jalankan perintah ini lagi."
	// textP479 is P479 (not in the spec; ruling R292, review I-1): P464 where
	// no note stands, so what could not be removed is the armed entries root
	// was shown (a young entry exempt after ya on a writable master, then an
	// agent directory that cannot be written); %v is why.
	textP479 = "MySQL server ini sudah bisa ditulis, tetapi tanda kandidat promote di daftar tanda kunci promote server ini tidak bisa dihapus (%v). " +
		"Perbaiki sebabnya lalu jalankan perintah ini lagi. " +
		"Bila MySQL server ini dikunci lagi atau menyala ulang selama tanda itu ada, agent menganggap kandidat itu mungkin sudah membuka tulis: " +
		"ia menjaga MySQL server ini baca-saja, dan server ini tidak bisa dibuka dari panel."
	// textP482 is P482 (not in the spec): unlock-master ended after "ya" while
	// the note stands (its conversion of the armed record may just have written
	// it), so Rule K keeps the server read-only, also one that is writable now.
	// %s is the noted server_uuid(s).
	textP482 = "Di server ini tersimpan catatan bahwa kandidat promote dengan server_uuid %s mungkin sudah membuka tulis. " +
		"Selama catatan itu ada, agent server ini (bila berjalan) menjaga MySQL server ini baca-saja: bila sekarang bisa ditulis, agent menguncinya dalam sekitar 30 detik; panel tidak bisa membukanya. " +
		"Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. " +
		"Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan lagi di server ini: sudo dbpanel agent unlock-master"
	// textP455 is P455 (not in the spec): printed after a forced opening
	// whose dbp-nobody was not written.
	textP455 = "Perhatian: server ini dibuka dengan buka paksa tanpa mengganti tanda kunci promote. Bila tanda kunci lama masih ada di MySQL-nya, " +
		"agent server ini (bila berjalan) mencoba menggantinya setiap 30 detik dan mencatat peringatan \"tanda kunci promote lama masih ada di MySQL server ini\" di log dan status; " +
		"selama itu server ini tidak bisa dikunci lagi. " +
		"Bila MySQL server ini menyala ulang sebelum tanda itu diganti, agent bisa menguncinya baca-saja lagi; bila itu terjadi, jalankan perintah ini lagi."
	// textP480 is P480 (not in the spec): a forced opening whose armed entries
	// could not be written again, so the guard may take the -u marker for one
	// beside a MySQL started since; the agent directory, why.
	textP480 = "MySQL server ini sudah bisa ditulis, tetapi pembukaan paksa ini tidak bisa dicatat di daftar tanda kunci promote di direktori agent %s (%v), " +
		"jadi agent bisa mengunci server ini baca-saja lagi dalam sekitar 30 detik. " +
		"Perbaiki sebabnya, lalu jalankan lagi di server ini: sudo dbpanel agent unlock-master"
	// textP481 is P481 (not in the spec): the flock of the promote lock file
	// could not be taken (held too long, or its file cannot be opened); why,
	// the agent directory.
	textP481 = "berkas kunci promote di server ini tidak bisa diambil untuk dipakai (%v), jadi perintah ini berhenti tanpa membuka MySQL server ini dan tanpa menghapus berkas kunci. " +
		"Agent mungkin sedang memakainya: tunggu dua menit, lalu jalankan lagi di server ini: sudo dbpanel agent unlock-master. " +
		"Bila pesan ini tetap muncul, periksa sistem berkas direktori agent %s (terpasang hanya-baca atau disk penuh), perbaiki, lalu jalankan perintah itu lagi"
	// textP460 is P460 (spec ruling R267): OpenDone and the removal of the
	// lock file both failed after the opening and MySQL could not be locked
	// again either (the first %v the file's error, the second the lock's).
	textP460 = "kunci promote dibuka, tetapi berkas kunci di server ini tidak bisa diubah atau dihapus (%v) dan master ini tidak bisa dikunci lagi (%v): " +
		"master ini sekarang bisa ditulis, dan pembukaan ini tidak tercatat. Selama agent di server ini berjalan, ia mengunci master ini lagi dalam beberapa detik. " +
		"Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini. " +
		"Bila master ini masih bisa ditulis sesudah satu menit, kunci sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"
	// textP457 is P457 (not in the spec): P413's last sentence for a dbp-
	// grant that is not on the whole schema; the object is as the grant has it.
	textP458 = "MySQL server ini tidak bisa dihubungi (%v), jadi tanda kunci promote di sana tidak bisa dibaca dan tidak ada yang dibuka. Nyalakan atau perbaiki MySQL, lalu jalankan lagi: sudo dbpanel agent unlock-master"
	// textP493 is P493 (not in the spec): the same where the object's name is
	// not a plain one, so no statement is printed.
	textP493 = "Hak itu memakai nama yang tidak biasa, jadi perintah pencabutannya tidak ditulis di sini: jangan menyalin nama itu dari pesan ini. " +
		"Lihat hak itu sebagai root MySQL dengan SHOW GRANTS FOR 'dbpanel_cek'@'%'; lalu cabut sendiri hak yang memuat dbp- dengan REVOKE. " +
		"Bila ragu, hubungi administrator MySQL."
	textP457 = "Hapus hak itu sebagai root MySQL: REVOKE ALL ON %s FROM 'dbpanel_cek'@'%%';"
	// the fragments of P417's first %s that are not in the spec's two forms:
	// the claim could not be read, the put-back did not land.
	textP417ClaimUnread = "tanda klaim tidak bisa dibaca (%v)"
	textP417PutBack     = "kunci baca-saja penuh belum terpasang lagi sesudah 60 detik"
	// textNoteKeptRelocked is why the note was kept when the flags read ON
	// again inside the opening's flock (P464's %v).
	textNoteKeptRelocked = "MySQL terbaca baca-saja lagi sebelum catatan dihapus (read_only %s, super_read_only %s)"
	// textArmedKeptRelocked is P479's cause (not in the spec) for flags read
	// read-only again where no note stands: the armed entries were kept.
	textArmedKeptRelocked = "MySQL terbaca baca-saja lagi sebelum tanda itu dihapus (read_only %s, super_read_only %s)"
	// textNoUUID stands where a text names the candidate's server_uuid and
	// none is known.
	textNoUUID = "tidak diketahui"
)

// ---- the command ----

// unlockCandidateLock is unlock-master on a server that holds the candidate's
// lock l, whatever its role.
//
// The note of a candidate that may have opened (R280) beside the lock: P404
// names the noted candidate(s) too, before the lock's own question. On a
// master the question is required (--ya is refused with P462) and the note
// goes once the opening succeeded. Another role holding the note never comes
// here (unlockNoteNonMaster, R282 I-2).
func unlockCandidateLock(p *mysql.Pins, role string, l mysql.PromoteLock, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) int {
	u := &unlockRun{p: p, dir: p.Dir(), role: role, yes: yes, rd: rd, stdout: stdout, stderr: stderr, l: l}
	if n, noted := p.ReadLeftoverNoteArmed(); noted {
		if role == "master" && yes {
			fmt.Fprintln(stderr, noteYaRefusal(n, true))
			return 1
		}
		u.besideNote, u.noteShown = true, n
		u.note = role == "master"
	}
	return u.run()
}

// unlockRun is one run of the command.
type unlockRun struct {
	p              *mysql.Pins
	dir, role      string
	yes            bool
	rd             *bufio.Reader
	stdout, stderr io.Writer
	l              mysql.PromoteLock

	// noFile: a master with no lock file and a marker the command replaces
	// first (a -u marker, or one that cannot be read).
	noFile bool
	// claimShown: P417 was printed for a claim that is not free, so a lock not
	// claimed at the question may read claimed at the last resort.
	claimShown bool
	// kind, with noFile: "" no lock file, "unreadable" a lock file that cannot
	// be read (P82/P83), "cli" a lock-master lock; lerr is the read's error.
	kind   string
	lerr   error
	marker markerState // noFile: the marker as root was shown it, or as strict left it
	cs     mysql.ClaimState
	uuid   string
	panel  string
	seen   string

	// note: the agent's note of a candidate that may have opened stands (R278);
	// it is asked about and removed once the opening succeeded (only what
	// noteShown held, R280).
	note      bool
	noteShown mysql.LeftoverNote
	// leftUUID, with noFile: the server_uuid (32 hex) of the -u marker root was
	// shown; a note of it that the agent writes later goes with the opening.
	leftUUID string
	// unrecorded: a forced opening whose armed entries could not be written
	// (P480).
	unrecorded bool
	// noteSaid: P464 or P480 was printed, which name what P482 does.
	noteSaid bool
	// besideNote: a lock file stands beside the note; P404 for the noted
	// candidate(s) is printed before the lock's own (R280).
	besideNote bool
}

func (u *unlockRun) master() bool { return u.role == "master" || u.kind == "cli" }

// uuidText is the candidate's server_uuid for a text: with no lock file of a
// candidate, the noted server_uuid(s) when the note stands.
func (u *unlockRun) uuidText() string {
	if u.note && u.noFile {
		// The -u marker's server_uuid too: the note may not hold it, or not be
		// readable.
		return u.shownNote().UUIDText()
	}
	if u.uuid == "" {
		return textNoUUID
	}
	return u.uuid
}

// shownNote is what root was shown of the candidates that may have opened:
// noteShown, and the server_uuid of a -u marker with no lock file.
func (u *unlockRun) shownNote() mysql.LeftoverNote {
	n := u.noteShown
	if u.leftUUID != "" && !slices.Contains(n.UUIDs, u.leftUUID) {
		n.UUIDs = append(slices.Clone(n.UUIDs), u.leftUUID)
	}
	return n
}

func (u *unlockRun) run() int {
	if !u.noFile {
		u.uuid, u.panel = u.l.CandidateUUID, u.l.Candidate
		code, ok := u.readState()
		if !ok {
			return code
		}
	}
	return u.ask()
}

// sameLock is whether cur is still the lock l.
func sameLock(cur, l mysql.PromoteLock) bool {
	return cur.Candidate == l.Candidate && cur.Deadline.Equal(l.Deadline) && cur.Nonce == l.Nonce
}

// readState is item 1: under the flock, the lock read again and the state
// read; the flock is let go before anything is printed. Nothing is written
// before the question (ruling R292): Claimed is written after "ya", by enter,
// when the state read again there is still claimed.
func (u *unlockRun) readState() (code int, ok bool) {
	hold, unhold := holdSignals()
	hold()
	defer unhold()
	unlock, err := u.p.LockFlockCLI()
	if err != nil {
		fmt.Fprintf(u.stderr, textP481+"\n", err, u.dir)
		return 1, false
	}
	defer unlock()
	cur, found, err := u.p.ReadLock()
	if err != nil || !found || !sameLock(cur, u.l) {
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return 1, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
	defer cancel()
	sess, err := openUnlockSession(u.p, nil)
	if err != nil {
		slog.Warn("unlock-master: MySQL not reached to read the claim state; read as claimed", "err", err)
		u.cs = mysql.DoubtClaimState(cur)
	} else {
		defer sess.Close()
		cs, serr := sess.ClaimState(ctx, cur)
		if serr != nil {
			slog.Warn("unlock-master: claim state read as claimed", "err", serr)
		}
		u.cs = cs
	}
	u.setSeen()
	return 0, true
}

// setSeen is the text of the hosts this agent recorded.
func (u *unlockRun) setSeen() {
	hosts, err := mysql.SeenHosts(cliSeenPath)
	switch {
	case err != nil:
		u.seen = fmt.Sprintf("tidak bisa dibaca (%v)", err)
	case len(hosts) == 0:
		u.seen = "tidak ada"
	default:
		u.seen = strings.Join(hosts, ", ")
	}
}

// printP404 prints P404 for the state read: with the question on stdout, or
// on stderr with --ya.
func (u *unlockRun) printP404() {
	if !u.cs.Claimed {
		return
	}
	panel := u.panel
	if u.noFile {
		panel = "tidak ada (berkas kunci tidak ada)"
		switch u.kind {
		case "unreadable":
			panel = "tidak ada (berkas kunci tidak bisa dibaca)"
		case "cli":
			panel = "tidak ada"
		}
	}
	fmt.Fprintf(u.p404Writer(), p404Text(u.master())+"\n", u.uuidText(), u.cs.Cause, panel, u.seen, u.uuidText())
}

// p404Writer is where P404 goes: stdout with the question, stderr with --ya.
func (u *unlockRun) p404Writer() io.Writer {
	if u.yes {
		return u.stderr
	}
	return u.stdout
}

// printNoteP404 is P404 for the noted candidate(s) beside a lock file (R280):
// their lease session is gone, and the panel names none of them.
func (u *unlockRun) printNoteP404() {
	if u.seen == "" {
		u.setSeen()
	}
	nt := u.noteShown.UUIDText()
	fmt.Fprintf(u.p404Writer(), p404Text(u.master())+"\n", nt, causeLeaseLostText, "tidak ada", u.seen, nt)
}

// textP404NonMaster is the last sentence of P404 on a role that is not master
// (R256), in place of the master's.
const textP404NonMaster = "Sesudah ya, perintah ini hanya menghapus berkas kunci; MySQL server ini tidak dibuka dan tidak diubah, termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap menuntut tanda itu diganti lebih dulu. " + textStartAgain

// textStartAgain ends P404 on a role that is not master, P467 and P473: P404
// told root to stop the agents of the servers it checks.
const textStartAgain = "Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."

// p404Text is P404's format for the role.
func p404Text(master bool) string {
	if master {
		return textP404
	}
	i := strings.Index(textP404, "Sesudah ya, perintah ini mengganti")
	return textP404[:i] + textP404NonMaster
}

// ask prints P404, asks the question that exists for the role (C9 on a
// master, P174 elsewhere; --ya says what it bypasses), checks that nothing
// changed while root read it and runs the opening.
func (u *unlockRun) ask() int {
	if u.besideNote {
		u.printNoteP404()
	}
	u.printP404()
	deadline := u.l.Deadline.Local().Format(time.RFC3339)
	switch {
	case u.kind == "cli" && u.note:
		// A lock-master lock beside the note: asked as with no lock file.
		fmt.Fprintf(u.stdout, textP463, u.uuidText())
	case u.kind != "":
		// P82 is asked by the caller; a lock-master lock has no question
	case u.noFile && u.yes:
		// no question: P418a was said before, or the marker is unreadable
	case u.noFile && u.note:
		fmt.Fprintf(u.stdout, textP463, u.uuidText())
	case u.noFile && u.marker.Err != nil:
		// no question: the marker is replaced first, and failing that P417
	case u.noFile:
		fmt.Fprint(u.stdout, textP454)
	case u.yes && u.master():
		// What this bypasses (SA-11) is said once it has been bypassed: see
		// openMaster.
	case u.yes:
		// P176 is said once the lock is gone.
	case u.master():
		u.printLockReplicas()
		fmt.Fprintf(u.stdout, unlockMasterAsk, u.l.Candidate, deadline)
	default:
		fmt.Fprintf(u.stdout, unlockStaleLockAsk, u.role, u.l.Candidate, deadline)
	}
	if !u.yes && (u.note || !(u.noFile && u.marker.Err != nil)) {
		line, _ := u.rd.ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(u.stdout, unlockMasterCancelled)
			return 1
		}
	}
	// The panel may have removed, replaced or re-armed the lock, or changed
	// the role, while root read the question: nothing opens on what was shown
	// unless it is still what is on disk (checked again under the flock).
	if now, err := u.p.RoleErr(); err != nil || now != u.role {
		fmt.Fprintln(u.stderr, setRoleChanged)
		return 1
	}
	if !u.noFile {
		if now, ok, err := u.p.ReadLock(); err != nil || !ok || !sameLock(now, u.l) {
			fmt.Fprintln(u.stderr, unlockMasterLockChanged)
			return 1
		}
	}
	if !u.master() {
		// R256: nothing is sent to MySQL on another role.
		return u.removeNonMaster()
	}
	code, fail := u.strict()
	if fail == nil {
		u.sayNoteLeft(code)
		return code
	}
	u.say(fail)
	u.sayNoteLeft(1)
	if u.yes {
		return 1
	}
	return u.offerForce(fail)
}

// printLockReplicas is P727: the replicas the lock records, so root can
// check them before answering. Nothing is printed for a lock that records
// none.
func (u *unlockRun) printLockReplicas() {
	replicas := slices.Clone(u.l.Readable)
	for _, p := range u.l.Unanswered {
		replicas = append(replicas, p.Key+unlockMasterSilent)
	}
	if len(replicas) > 0 {
		fmt.Fprintf(u.stdout, unlockMasterReplicas+"\n", mysql.ListLockHosts(replicas))
	}
}

// ---- entering a phase: sign, flock, re-read, session ----

// openCtx is a phase that holds the sign (on a master), the flock and a MySQL
// session.
type openCtx struct {
	sign       *mysql.CLIUnlockSign
	signHolder string
	unlock     func()
	sess       unlockSession
	ctx        context.Context
	cur        mysql.PromoteLock
	cs         mysql.ClaimState
	cancel     context.CancelFunc
	unhold     func()
}

// releaseFlock lets the flock go (once).
func (o *openCtx) releaseFlock() {
	if o.unlock != nil {
		o.unlock()
		o.unlock = nil
	}
}

func (o *openCtx) release() {
	if o.sess != nil {
		o.sess.Close()
	}
	o.releaseFlock()
	o.sign.Close()
	o.cancel()
	o.unhold()
}

// enter is the start of items 2 and 6: the unlock sign (R213, on a master;
// P386 or P387 when another session holds it), the flock, the role and the
// lock read again (changed: the existing text), the session, the state read
// again (a lock that became claimed was not shown to root with P404), and
// then, under that flock, the armed record converted into the note (ruling
// R292: after "ya", before dbp-nobody; on a master on the session's pool, so
// that the young-entry exemption applies). A nil result carries the exit
// code.
func (u *unlockRun) enter() (*openCtx, int) {
	o, code := u.enterState()
	if o == nil {
		return nil, code
	}
	var db *sql.DB
	if o.sess != nil {
		db = o.sess.Pool()
	}
	if !unlockConvertAfterYa(o.ctx, u.p, db, u.role, u.stderr) {
		o.release()
		return nil, 1
	}
	return o, 0
}

// enterState is enter up to the state read again, under the sign and the
// flock.
func (u *unlockRun) enterState() (*openCtx, int) {
	o := &openCtx{}
	hold, unhold := holdSignals()
	hold()
	o.unhold = unhold
	o.ctx, o.cancel = context.WithTimeout(context.Background(), unlockSessionFor)
	fail := func(code int) (*openCtx, int) {
		o.release0()
		return nil, code
	}
	if u.master() {
		sign, holder, ok := cliUnlockSign(u.dir, u.yes, u.rd, u.stdout, u.stderr)
		if !ok {
			return fail(1)
		}
		o.sign, o.signHolder = sign, holder
	}
	unlock, err := u.p.LockFlockCLI()
	if err != nil {
		fmt.Fprintf(u.stderr, textP481+"\n", err, u.dir)
		return fail(1)
	}
	o.unlock = unlock
	if now, err := u.p.RoleErr(); err != nil || now != u.role {
		fmt.Fprintln(u.stderr, setRoleChanged)
		return fail(1)
	}
	cur, found, err := u.p.ReadLock()
	switch {
	case u.kind == "unreadable" && err == nil:
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return fail(1)
	case u.kind == "cli" && (err != nil || !found || cur.Candidate != mysql.CLILockCandidate || !cur.Deadline.Equal(u.l.Deadline)):
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return fail(1)
	case u.kind == "" && u.noFile && (err != nil || found):
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return fail(1)
	case !u.noFile && (err != nil || !found || !sameLock(cur, u.l)):
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return fail(1)
	}
	o.cur = cur
	if !u.master() {
		// Another role (R256): the state is read again with reads only; MySQL
		// not reached reads as claimed (doubt), and nothing else is sent.
		cs := mysql.DoubtClaimState(cur)
		if sess, serr := openUnlockSession(u.p, nil); serr == nil {
			var rerr error
			cs, rerr = sess.ClaimState(o.ctx, cur)
			if rerr != nil {
				slog.Warn("unlock-master: claim state read as claimed", "err", rerr)
			}
			sess.Close()
		}
		if cs.Claimed != u.cs.Claimed {
			fmt.Fprintln(u.stderr, unlockMasterLockChanged)
			return fail(1)
		}
		if cs.Claimed {
			if err := u.p.MarkClaimedCLI(cur, cs); err != nil {
				slog.Warn("unlock-master: Claimed not written", "err", err)
			}
		}
		o.cs = cs
		return o, 0
	}
	sess, err := openUnlockSession(u.p, o.sign)
	if err != nil {
		fmt.Fprintf(u.stderr, "gagal membuka kunci MySQL: %v\n", err)
		return fail(1)
	}
	o.sess = sess
	if u.noFile {
		if ms := sess.Marker(o.ctx); ms.Leftover != u.marker.Leftover || (ms.Err != nil) != (u.marker.Err != nil) ||
			(ms.Leftover && ms.UUID != u.marker.UUID) {
			fmt.Fprintln(u.stderr, unlockMasterLockChanged)
			return fail(1)
		}
		return o, 0
	}
	cs, serr := sess.ClaimState(o.ctx, cur)
	if serr != nil {
		slog.Warn("unlock-master: claim state read as claimed", "err", serr)
	}
	// A lock whose claim P417 has just shown reads claimed now; the claim
	// fence of the last resort checks the holder.
	if cs.Claimed != u.cs.Claimed && !(cs.Claimed && u.claimShown) {
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return fail(1)
	}
	if cs.Claimed {
		if err := u.p.MarkClaimedCLI(cur, cs); err != nil {
			slog.Warn("unlock-master: Claimed not written", "err", err)
		}
	}
	o.cs = cs
	return o, 0
}

// release0 is release for an enter that did not get as far.
func (o *openCtx) release0() {
	if o.sess != nil {
		o.sess.Close()
	}
	o.releaseFlock()
	o.sign.Close()
	o.cancel()
	o.unhold()
}

// ---- items 3 to 5 ----

// strictFail is why item 3 or 4 did not go through.
type strictFail struct {
	nobody *nobodyFailure // item 3
	// item 4: the claim is not free
	holder   holderInfo
	holderOK bool // holder was read
	claimErr error
}

// strict is items 2 to 5 under one hold of the flock: nobody, the claim, the
// opening. A failure of 3 or 4 comes back as fail, with nothing opened.
func (u *unlockRun) strict() (code int, fail *strictFail) {
	o, code := u.enter()
	if o == nil {
		return code, nil
	}
	defer o.release()
	nf := o.sess.NobodyFirst(o.ctx)
	if nf != nil && nf.PutBack == "" {
		// S2: once the statement is stopped the text follows the marker as it
		// reads then: a nobody that landed is not a failure. A put-back that
		// is still pending is never one that landed: it is P426 whatever the
		// marker reads (the marker is written before the put-back).
		if ok, err := o.sess.NobodyWritten(o.ctx); err == nil && ok {
			slog.Info("unlock-master: dbp-nobody landed although the write reported an error", "err", nf.Cause)
			nf = nil
		}
	}
	if nf != nil {
		// What the write did change (a marker replaced on some host rows, or
		// one that can be read now) is this command's own: the last resort
		// compares with it, not with the marker before.
		if ms := o.sess.Marker(o.ctx); ms.Err == nil {
			u.marker = ms
		}
		return 1, &strictFail{nobody: nf}
	}
	// The marker is dbp-nobody by this command's own write: that is no change
	// for the last resort to refuse on, a -u marker written since still is.
	u.marker = markerState{}
	if unlockStepHook("after-nobody") {
		return crashCode, nil
	}
	h, free, err := o.sess.WaitClaimFree(o.ctx, unlockClaimWait)
	if !free {
		return 1, &strictFail{holder: h, holderOK: h.ID != 0, claimErr: err}
	}
	if unlockStepHook("after-claim") {
		return crashCode, nil
	}
	return u.finish(o, nil, true), nil
}

// finish is item 5.
func (u *unlockRun) finish(o *openCtx, claim unlockClaim, nobodyWritten bool) int {
	return u.openMaster(o, claim, nobodyWritten)
}

// removeNonMaster is item 5 on another role (R256): the flock again, the state
// read again, E2 when the lock is claimed or in doubt, the lock file removed.
// Nothing is sent to MySQL that changes it, and MySQL may be down.
func (u *unlockRun) removeNonMaster() int {
	o, code := u.enter()
	if o == nil {
		return code
	}
	defer o.release()
	code, unsynced := u.removeOnly(o)
	if unsynced != nil {
		fmt.Fprintf(u.stderr, unlockRemovedUnsynced+"\n", unsynced)
		return 1
	}
	return code
}

// removeOnly is item 5 on another role: the lock file is removed under the
// flock; a claimed lock first writes E2 (P392d), and a write that fails keeps
// the file (P419).
func (u *unlockRun) removeOnly(o *openCtx) (code int, unsynced error) {
	if o.cs.Claimed {
		if err := u.p.WriteFormerReplica(mysql.FormerReplica{At: time.Now(), CandidateUUID: u.l.CandidateUUID}); err != nil {
			fmt.Fprintln(u.stderr, mysql.FormerReplicaNotWrittenText(err))
			return 1, unsynced
		}
	}
	removed, err := u.p.RemoveLockFileCLI(o.cur)
	if errors.Is(err, mysql.ErrUnsynced) {
		removed, unsynced, err = true, err, nil
	}
	if err != nil {
		fmt.Fprintf(u.stderr, unlockStaleLockFailed+"\n", err)
		return 1, unsynced
	}
	if !removed {
		fmt.Fprintln(u.stderr, unlockMasterLockChanged)
		return 1, unsynced
	}
	// A8: the entry of the lock removed here goes with it.
	if err := u.p.DisarmCLI(o.cur.Nonce); errors.Is(err, mysql.ErrUnsynced) {
		unsynced = errors.Join(unsynced, err)
	} else if err != nil {
		slog.Warn("unlock-master: the armed entry of the removed lock not removed", "nonce", o.cur.Nonce, "err", err)
	}
	if unlockStepHook("after-remove") {
		return crashCode, unsynced
	}
	if u.yes {
		fmt.Fprintf(u.stderr, unlockStaleLockYa+"\n", u.l.Candidate, u.l.Deadline.Local().Format(time.RFC3339), u.role)
	}
	fmt.Fprintln(u.stdout, unlockStaleLockDone)
	return 0, unsynced
}

// openMaster is item 5 on a master, in the order of spec 6.4: OpenedAt, the
// claim held when the last resort took it, OpenWrites, OpenDone, the lock
// file removed whatever OpenDone did. A lock with no nonce (an older agent's)
// has nothing to key OpenedAt and OpenDone on and goes without them.
func (u *unlockRun) openMaster(o *openCtx, claim unlockClaim, nobodyWritten bool) (code int) {
	// A removal that is done but not synced does not stop the steps after it
	// (the file is gone, and a rerun would not know them): it is said at the
	// end.
	var unsynced error
	gone := func(err error) error {
		if errors.Is(err, mysql.ErrUnsynced) {
			unsynced = errors.Join(unsynced, err)
			return nil
		}
		return err
	}
	// again is gone for the removals that follow one already reported; alone,
	// theirs keeps its own text (P464, P479).
	again := func(err error) error {
		if unsynced != nil {
			return gone(err)
		}
		return err
	}
	defer func() {
		if unsynced != nil && code != crashCode {
			fmt.Fprintf(u.stderr, unlockRemovedUnsynced+"\n", unsynced)
			code = 1
		}
	}()
	release := func() {
		if claim != nil {
			claim.Release()
			claim = nil
		}
	}
	defer release()
	mark := !u.noFile && u.l.Nonce != ""
	if mark {
		if err := u.p.SetOpenedAtCLI(o.cur, time.Now()); err != nil {
			fmt.Fprintf(u.stderr, textP423+"\n", err)
			return 1
		}
		if unlockStepHook("after-openedat") {
			return crashCode
		}
	}
	bypass := u.bypassText()
	noteRootRelease(u.p, u.stderr)
	openErr := o.sess.OpenWrites(o.ctx, claim)
	release()
	if openErr != nil {
		// S2: the text follows the flags as they read now. An OpenWrites that
		// in fact opened follows the OpenDone rule.
		if ro, sro, ferr := o.sess.Flags(o.ctx); ferr == nil && !ro && !sro {
			slog.Info("unlock-master: OpenWrites reported an error but MySQL is open", "err", openErr)
			openErr = nil
		}
	}
	if openErr != nil {
		if mark {
			if err := u.p.ClearOpenedAtCLI(o.cur); err != nil {
				slog.Warn("unlock-master: OpenedAt not cleared", "err", err)
			}
		}
		fmt.Fprintf(u.stderr, "gagal membuka kunci MySQL: %v\n", openErr)
		return 1
	}
	if unlockStepHook("after-openwrites") {
		return crashCode
	}
	if bypass != "" {
		fmt.Fprintln(u.stderr, bypass)
	}
	unlockAfterOpen()
	// A put-back an earlier lift left recorded is not due on a server opened
	// here: the next agent start would lock it again.
	mysql.ClearPutBackRecord(cliLiftLock)
	shown := u.shownNote()
	// Without dbp-nobody the -u marker stands on a master now open: its armed
	// entry is written again as of now, before OpenDone and before the note
	// and the lock file go, or the guard would take the marker for one beside
	// a MySQL started since and lock the server again (Rule A-boot).
	// (No guard looks for a -u on another role, and there an entry would
	// become the note.)
	forced := !nobodyWritten && u.role == "master"
	var forcedErr error
	if forced {
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(o.ctx), cliDBTimeout)
		forcedErr = o.sess.RecordForced(fctx, shown, o.cur)
		fcancel()
		u.unrecorded = forcedErr != nil
	}
	var doneErr error
	if mark {
		doneErr = u.p.SetOpenDoneCLI(o.cur, time.Now())
	}
	if unlockStepHook("after-opendone") {
		return crashCode
	}
	if !u.noFile {
		_, rmErr := u.p.RemoveLockFileCLI(o.cur)
		if rmErr = gone(rmErr); rmErr != nil {
			if doneErr != nil {
				// Nothing records that this path opened M and nothing can be
				// relocked from a file: this path locks it again itself.
				if lerr := o.sess.LockWrites(o.ctx); lerr != nil {
					fmt.Fprintf(u.stderr, textP460+"\n", errors.Join(doneErr, rmErr), lerr)
					return 1
				}
				fmt.Fprintf(u.stderr, textP424+"\n", errors.Join(doneErr, rmErr))
				return 1
			}
			fmt.Fprintf(u.stderr, "MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %v\n", rmErr)
			return 1
		}
		if unlockStepHook("after-remove") {
			return crashCode
		}
	}
	// The note goes inside this hold of the flock, which covered OpenWrites
	// (ruling R284 section 4: Rule K reads the note under the flock it
	// tried, so it never relocks a server opened here), and only once the
	// flags read open: a failed opening keeps it. With it go the armed
	// entries root was shown (A8). The entry of the lock removed here goes
	// when dbp-nobody was written (A8). Without it the entries were settled
	// above (RecordForced), and the note stays when that failed.
	lockNonce := ""
	if nobodyWritten && !u.noFile {
		lockNonce = o.cur.Nonce
	}
	var noteErr error
	// noteLeft: a note stands after the removals (read under this hold);
	// without one, what root is told stayed is the armed entries (P479).
	noteLeft := true
	// removalTried: noteErr is a removal's own, not a flags read before it.
	removalTried := false
	if (u.note || u.leftUUID != "") && forcedErr == nil {
		hctx, hcancel := context.WithTimeout(context.WithoutCancel(o.ctx), cliDBTimeout)
		hro, hsro, herr := o.sess.Flags(hctx)
		hcancel()
		switch {
		case herr != nil:
			noteErr = herr
		case hro || hsro:
			noteErr = fmt.Errorf(textNoteKeptRelocked, onOff(hro), onOff(hsro))
		default:
			removalTried = true
			noteErr = again(u.p.ClearLeftoverNote(shown))
			if !forced {
				if err := again(u.p.ClearArmedShown(shown, lockNonce)); err != nil {
					noteErr = errors.Join(noteErr, err)
				}
			}
			lockNonce = ""
		}
		if noteErr != nil {
			_, noteLeft = u.p.ReadLeftoverNote()
			if !noteLeft && (hro || hsro) && herr == nil {
				noteErr = fmt.Errorf(textArmedKeptRelocked, onOff(hro), onOff(hsro))
			}
		}
	}
	if lockNonce != "" {
		if err := gone(u.p.DisarmCLI(lockNonce)); err != nil {
			slog.Warn("unlock-master: the armed entry of the removed lock not removed", "nonce", lockNonce, "err", err)
		}
	}
	if noteErr != nil && !removalTried && !noteLeft && (forced || !u.armedShownStands(shown)) {
		// Nothing was removed because the flags did not read open, and nothing
		// root was shown stands (a forced opening keeps the entries of the -u
		// markers on purpose, RecordForced): there is nothing to report, and
		// the flags read below say how the server is.
		noteErr = nil
	}
	o.releaseFlock()
	if unlockStepHook("after-flock") {
		return crashCode
	}
	if u.kind != "" {
		// The lock file as today: removed after the opening, outside the flock.
		if err := gone(u.p.ClearLock()); err != nil {
			fmt.Fprintf(u.stderr, "MySQL sudah bisa ditulis, tetapi kunci promosi gagal dihapus: %v\n", err)
			return 1
		}
	}
	// The marker step only after the flock is let go (it takes it itself),
	// and the flags last, so that what is said about them is the final state.
	var markErr error
	if nobodyWritten {
		markErr = o.sess.MarkerStep(o.ctx)
	}
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(o.ctx), cliDBTimeout)
	defer fcancel()
	ro, sro, ferr := o.sess.Flags(fctx)
	if u.kind == "unreadable" && u.yes {
		// P83 says MySQL was opened: printed only once it was.
		fmt.Fprintf(u.stderr, unlockMasterUnreadableYa+"\n", u.lerr)
	}
	if u.role != "master" {
		// An unassigned server held by lock-master: its flags are not read.
		if u.yes && o.signHolder != "" {
			fmt.Fprintf(u.stderr, unlockMasterSignBypassed+"\n", o.signHolder)
		}
		fmt.Fprintln(u.stdout, unlockMasterDone)
		if markErr != nil {
			fmt.Fprintf(u.stderr, unlockMasterMarkerWarn+"\n", cliLiftCause(markErr))
		}
		return 0
	}
	if u.yes && o.signHolder != "" {
		fmt.Fprintf(u.stderr, unlockMasterSignBypassed+"\n", o.signHolder)
	}
	switch {
	case ferr != nil:
		fmt.Fprintf(u.stderr, unlockMasterFlagsUnread+"\n", ferr)
		return 1
	case ro || sro:
		fmt.Fprintf(u.stderr, unlockMasterRelocked+"\n", onOff(ro), onOff(sro))
		return 1
	}
	// The note went inside the flock above, after the opening succeeded and
	// the flags read open (R278); what kept it is said now.
	if forcedErr != nil {
		slog.Error("unlock-master: forced opening not recorded in the armed entries", "err", forcedErr)
		fmt.Fprintf(u.stderr, textP480+"\n", u.dir, forcedErr)
		u.noteSaid = true
		return 1
	}
	if noteErr != nil {
		if noteLeft {
			fmt.Fprintf(u.stderr, textP464+"\n", noteErr)
			u.noteSaid = true
		} else {
			fmt.Fprintf(u.stderr, textP479+"\n", noteErr)
		}
		return 1
	}
	fmt.Fprintln(u.stdout, unlockMasterDone)
	if markErr != nil {
		fmt.Fprintf(u.stderr, unlockMasterMarkerWarn+"\n", cliLiftCause(markErr))
	}
	return 0
}

// armedShownStands is whether the armed record still holds an entry root was
// shown; one that cannot be read may.
func (u *unlockRun) armedShownStands(shown mysql.LeftoverNote) bool {
	a := u.p.ReadArmed()
	return a.Err != nil || slices.ContainsFunc(a.Entries, func(e mysql.ArmedEntry) bool { return slices.Contains(shown.UUIDs, e.UUID) })
}

// ---- the texts of a failure ----

// say prints the text of a failed item 3 or 4 on stderr and logs it (S6).
func (u *unlockRun) say(f *strictFail) {
	text := u.failText(f)
	slog.Error("unlock-master: the server was not opened", "text", text)
	fmt.Fprintln(u.stderr, text)
}

// failText is P426, P413 or P414 (P452 where the claim's holder is unknown).
func (u *unlockRun) failText(f *strictFail) string {
	if nf := f.nobody; nf != nil {
		return textNobodyFailure(nf)
	}
	return u.claimText(f.holder, f.holderOK, f.claimErr, true)
}

// textNobodyFailure is P426 (the put-back did not land) or P413 with its
// forms.
func textNobodyFailure(nf *nobodyFailure) string {
	if nf.PutBack != "" {
		return nf.PutBack
	}
	text := fmt.Sprintf(textP413, printable(fmt.Sprint(nf.Cause)))
	if nf.Timeout && nf.Backup == nil {
		text = strings.Replace(text, "Perbaiki sebabnya, lalu jalankan perintah ini lagi.", textP413Timeout, 1)
	}
	if nf.Backup != nil {
		id := fmt.Sprint(nf.Backup.ID)
		text += " " + fmt.Sprintf(textP413Backup, id, nf.Backup.Account, id)
	}
	switch {
	case nf.OddSchema != "":
		text += " " + fmt.Sprintf(textP413Odd, nf.OddSchema)
	case nf.OddObject != "":
		text += " " + fmt.Sprintf(textP457, nf.OddObject)
	case nf.OddUnnamed:
		text += " " + textP493
	}
	return text
}

// claimText is P414 for the holder h of the claim (host and uuid named),
// P452 when it is not known. nobodyWritten says whether the marker was
// replaced: P414 says so, and without it the sentence goes (P453).
func (u *unlockRun) claimText(h holderInfo, known bool, err error, nobodyWritten bool) string {
	if !known {
		if nobodyWritten {
			return fmt.Sprintf(textP452, err)
		}
		return fmt.Sprintf(textP452Forced, err)
	}
	id := fmt.Sprint(h.ID)
	host := h.Account
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	format := textP414
	if !nobodyWritten {
		format = strings.Replace(format, textP453Sentence, "", 1)
	}
	return fmt.Sprintf(format, id, h.Account, id, host, u.uuidText())
}

// ---- item 6: the last resort ----

// shownClaim is the holder of the claim as P417 showed it.
type shownClaim struct {
	h    holderInfo
	held bool
}

// offerForce prints P417 and, only on the exact answer, runs the last resort.
func (u *unlockRun) offerForce(f *strictFail) int {
	shown, lines := u.describeHolders(f)
	fmt.Fprintf(u.stdout, textP417, lines, u.uuidText(), u.uuidText())
	line, _ := u.rd.ReadString('\n')
	if strings.TrimRight(line, "\r\n") != forceOpenAnswer {
		fmt.Fprintln(u.stdout)
		fmt.Fprintln(u.stdout, unlockMasterCancelled)
		return 1
	}
	u.claimShown = f.nobody == nil || shown.held
	code := u.forced(shown, f.nobody == nil)
	u.sayNoteLeft(code)
	return code
}

// sayNoteLeft is P482 where the command ended after "ya" and a note stands
// now, whatever text ended it: root answered a question that did not say so,
// or P417 is asked next. P464 and P480 say it themselves (noteSaid).
func (u *unlockRun) sayNoteLeft(code int) {
	if code == crashCode || u.noteSaid {
		return
	}
	if n, stands := u.p.ReadLeftoverNote(); stands {
		fmt.Fprintf(u.stderr, textP482+"\n", n.UUIDText())
	}
}

// describeHolders reads, outside any flock, who holds the claim and (when
// dbp-nobody failed) the backup lock, for P417's first %s.
func (u *unlockRun) describeHolders(f *strictFail) (shownClaim, string) {
	var shown shownClaim
	var parts []string
	ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
	defer cancel()
	sess, err := openUnlockSession(u.p, nil)
	var claimErr error
	var backup *holderInfo
	if err != nil {
		claimErr = err
	} else {
		defer sess.Close()
		h, held, cerr := sess.ClaimHolder(ctx)
		switch {
		case cerr != nil:
			claimErr = cerr
		case held:
			shown = shownClaim{h, true}
		}
		if f.nobody != nil && f.nobody.PutBack == "" {
			if b, ok, _ := sess.BackupHolder(ctx); ok {
				backup = &b
			}
		}
	}
	if f.nobody != nil && f.nobody.Backup != nil {
		backup = f.nobody.Backup
	}
	if claimErr != nil {
		parts = append(parts, fmt.Sprintf(textP417ClaimUnread, claimErr))
	} else if shown.held {
		parts = append(parts, fmt.Sprintf(textP417Claim, fmt.Sprint(shown.h.ID), shown.h.Account))
	}
	if nf := f.nobody; nf != nil {
		cause := printable(fmt.Sprint(nf.Cause))
		if nf.PutBack != "" {
			cause = textP417PutBack
		}
		part := fmt.Sprintf("tanda kunci tidak bisa diganti (%v)", cause)
		if backup != nil {
			part += fmt.Sprintf("; kunci backup dipegang sambungan id %s (%s)", fmt.Sprint(backup.ID), backup.Account)
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		parts = append(parts, "tidak ada yang terbaca")
	}
	return shown, strings.Join(parts, "\n")
}

// forced is item 6 after the typed answer: the flock again, the lock read
// again, the claim fence, then item 5 without nobody.
func (u *unlockRun) forced(shown shownClaim, nobodyWritten bool) int {
	o, code := u.enter()
	if o == nil {
		return code
	}
	defer o.release()
	claim, taken, err := o.sess.TakeClaim(o.ctx)
	if err == nil && !taken {
		// Held by someone: it must be the connection P417 showed, no other.
		h, held, herr := o.sess.ClaimHolder(o.ctx)
		switch {
		case herr != nil:
			err = herr
		case !held:
			// Let go between the two statements: one more try, never a wait.
			if claim, taken, err = o.sess.TakeClaim(o.ctx); err == nil && !taken {
				err = errors.New("tanda klaim berpindah tangan selama diperiksa")
			}
		case !shown.held || h != shown.h:
			text := u.claimText(h, true, nil, nobodyWritten)
			slog.Error("unlock-master: the last resort stopped at the claim fence", "text", text)
			fmt.Fprintln(u.stderr, text)
			return 1
		}
	}
	if err != nil {
		text := u.claimText(holderInfo{}, false, err, nobodyWritten)
		slog.Error("unlock-master: the last resort stopped at the claim fence", "text", text)
		fmt.Fprintln(u.stderr, text)
		return 1
	}
	slog.Warn("unlock-master: buka paksa", "candidate_uuid", u.uuid, "claim_holder", shown.h.Account, "claim_held", shown.held, "nobody_written", nobodyWritten)
	code = u.finish(o, claim, nobodyWritten)
	if claim != nil {
		claim.Release()
	}
	if code == 0 || u.unrecorded {
		holder := "tidak ada"
		if shown.held {
			holder = fmt.Sprintf("%d (%s)", shown.h.ID, shown.h.Account)
		}
		if err := u.p.AppendPromoteForced(time.Now(), holder, nobodyWritten); err != nil {
			slog.Warn("unlock-master: promote-forced not written", "err", err)
		}
		if u.master() && !nobodyWritten && code == 0 {
			fmt.Fprintln(u.stderr, textP455)
		}
	}
	return code
}

// unlockNoLockFile is unlockMarkerGuard for a master with no lock file.
func unlockNoLockFile(p *mysql.Pins, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) (code int, handled bool) {
	return unlockMarkerGuard(p, "master", "", mysql.PromoteLock{}, nil, yes, rd, stdout, stderr)
}

// unlockMarkerGuard is the check before every opening that has no candidate
// lock to take its order from (R257, R258): the marker is read first. Absent,
// dbp-nobody or the 62-character form: handled false, the old flow runs as it
// did (the only extra statements are this read's). A -u marker or one that
// cannot be read: the strict order (dbp-nobody, claim, opening) with its
// P413/P417 and last resort; MySQL not reached: P458, nothing opens.
//
// kind is "" (no lock file: a leftover -u marker is refused with --ya, P418a,
// and otherwise asked P454), "unreadable" (the lock file cannot be read: P82
// is asked as before, after P404 when the marker names a candidate) or "cli"
// (a lock-master lock: no question, as before, and no P404 since root is not
// asked anything it would answer).
func unlockMarkerGuard(p *mysql.Pins, role, kind string, l mysql.PromoteLock, lerr error, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) (code int, handled bool) {
	sess, err := openUnlockSession(p, nil)
	if err != nil {
		// Evidence that cannot be read counts as present (R257): nothing opens
		// on the old open-first flow.
		fmt.Fprintf(stderr, textP458+"\n", err)
		return 1, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), cliDBTimeout)
	ms := sess.Marker(ctx)
	cancel()
	sess.Close()
	// The agent's note of a candidate that may have opened (R278, R280):
	// stands when it exists or cannot be read, and then names the server(s)
	// to check (or why it cannot be read).
	note, noted := p.ReadLeftoverNoteArmed()
	if kind == "unreadable" {
		// A lock file that cannot be read may hold a claimed lock: P404 with
		// the doubt as its cause, the candidate's server_uuid from the marker
		// (the -u or the 62-character form) and those of the note; where
		// neither names one, P461. P82 is asked after it (R268).
		shown := ms
		if noted {
			// Every server_uuid there is to check: the marker's and the note's.
			n := note
			if u := strings.ToLower(strings.ReplaceAll(ms.UUID, "-", "")); u != "" && !slices.Contains(n.UUIDs, u) {
				n.UUIDs = append(slices.Clone(n.UUIDs), u)
			}
			shown.UUID, shown.Err = n.UUIDText(), nil
		}
		printUnreadableLock(p, role, shown, lerr, yes, stdout, stderr)
	}
	if !ms.Leftover && ms.Err == nil && !noted {
		return 0, false
	}
	if noted && yes {
		// --ya follows the leftover-marker path (P418a): it refuses, and
		// nothing opens, whatever the lock file (R280 M-2). The question is
		// the exit.
		fmt.Fprintln(stderr, noteYaRefusal(note, true))
		return 1, true
	}
	if kind == "" && ms.Leftover && yes {
		fmt.Fprintln(stderr, mysql.LeftoverRefusesOpenText())
		return 1, true
	}
	u := &unlockRun{p: p, dir: p.Dir(), role: role, yes: yes, rd: rd, stdout: stdout, stderr: stderr,
		noFile: true, kind: kind, lerr: lerr, l: l, marker: ms, uuid: ms.UUID,
		note: noted, noteShown: note}
	if ms.Leftover {
		u.leftUUID = strings.ToLower(strings.ReplaceAll(ms.UUID, "-", ""))
	}
	// A leftover -u marker with no lock file, or the note of one: the
	// candidate's lease session is gone, which is what P404 says. With a lock
	// file that cannot be read it is not known (the agent may still hold the
	// lease): printUnreadableLock said so before, with the cause of R268.
	if ((ms.Leftover || u.note) && kind == "") || (u.note && kind == "cli") {
		u.cs = mysql.ClaimState{Claimed: true, Cause: causeLeaseLostText}
		u.setSeen()
	}
	if kind == "" || (kind == "cli" && u.note) {
		return u.ask(), true
	}
	if kind == "unreadable" && !yes {
		fmt.Fprintf(stdout, unlockMasterUnreadableAsk, lerr)
		line, _ := rd.ReadString('\n')
		if strings.TrimSpace(line) != "ya" {
			fmt.Fprintln(stdout, unlockMasterCancelled)
			return 1, true
		}
		if now, err := p.RoleErr(); err != nil || now != role {
			fmt.Fprintln(stderr, setRoleChanged)
			return 1, true
		}
		if _, _, err := p.ReadLock(); err == nil {
			fmt.Fprintln(stderr, unlockMasterLockChanged)
			return 1, true
		}
	}
	code, fail := u.strict()
	if fail == nil {
		u.sayNoteLeft(code)
		return code, true
	}
	u.say(fail)
	u.sayNoteLeft(1)
	if u.yes {
		return 1, true
	}
	return u.offerForce(fail), true
}

// printUnreadableLock prints, for a lock file that cannot be read (lerr), P404
// with the cause of R268 when the marker names a candidate (ms.UUID: the -u or
// the 62-character form), else P461: on stdout with the question, on stderr with
// --ya. A marker that cannot be read, or none, names no candidate.
func printUnreadableLock(p *mysql.Pins, role string, ms markerState, lerr error, yes bool, stdout, stderr io.Writer) {
	w := stdout
	if yes {
		w = stderr
	}
	if ms.Err != nil || ms.UUID == "" {
		fmt.Fprintf(w, textP461+"\n", lerr)
		return
	}
	u := &unlockRun{p: p, dir: p.Dir(), role: role, yes: yes, stdout: stdout, stderr: stderr,
		noFile: true, kind: "unreadable", lerr: lerr, uuid: ms.UUID,
		cs: mysql.ClaimState{Claimed: true, Cause: fmt.Sprintf(textP404Unreadable, lerr)}}
	u.setSeen()
	u.printP404()
}

// causeLeaseLostText is P404's cause for a leftover marker: the candidate's
// lease session is gone.
const causeLeaseLostText = "sesi sewa terputus"

// bypassText is what --ya on a master bypasses (SA-11): the guard's reads of
// the candidate and of the replicas the lock lists. It is said only once the
// opening has been done.
func (u *unlockRun) bypassText() string {
	if !u.yes || u.noFile {
		return ""
	}
	t := fmt.Sprintf("Perhatian: kunci promosi untuk kandidat %s (tenggat %s) dibuka tanpa memeriksa kandidat itu", u.l.Candidate, u.l.Deadline.Local().Format(time.RFC3339))
	replicas := slices.Clone(u.l.Readable)
	for _, p := range u.l.Unanswered {
		replicas = append(replicas, p.Key)
	}
	if len(replicas) > 0 {
		t += " atau replika " + strings.Join(replicas, ", ")
	}
	return t + "; bila salah satunya sudah menjadi master, kini ada dua master yang bisa ditulis."
}
