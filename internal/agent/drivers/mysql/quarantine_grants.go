package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
)

// grantsCheckWait bounds the grants read of mysql.quarantine, so that it
// never holds the answer back.
var grantsCheckWait = 5 * time.Second

// readStoredMissing is the stored agent account and what it lacks; a test
// hook.
var readStoredMissing = storedMissingGrants

const (
	// textQuarantineWeak is P903: the account, then what is missing.
	textQuarantineWeak = "Akun MySQL agent di server ini (%s) kurang hak yang dipakai penjaga karantina, sehingga " +
		"penjaga bisa gagal menjaga server ini tetap baca-saja (read-only). Karantina tetap dipasang. Jalankan di " +
		"server ini: sudo dbpanel agent grant-admin. Yang kurang: %s"
	// textQuarantineGrantsUnread is P904: the cause.
	textQuarantineGrantsUnread = "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (%v), jadi belum " +
		"diketahui apakah lengkap. Karantina tetap dipasang. Sesudah MySQL server ini bisa dibaca, jalankan di " +
		"server ini: sudo dbpanel agent grant-admin (ia menyebut hak yang kurang, atau bahwa tidak ada); bila " +
		"perintah itu menolak akun yang tersimpan, jalankan sudo dbpanel agent reset-admin"
	// textRefusedWeak is P911, added to a failed quarantine: the account,
	// what is missing, then the remedy.
	textRefusedWeak = "Akun MySQL agent di server ini (%s) kurang hak yang dipakai untuk memasang dan menjaga " +
		"karantina: %s. %s"
	// textRefusedLogin is P912: the refusal, then the remedy.
	textRefusedLogin = "MySQL menolak login akun admin yang tersimpan di agent server ini (%v). %s"
	// textRefusedUnread is P919, after a privilege error: the cause.
	textRefusedUnread = "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (%v), jadi belum diketahui " +
		"apa yang kurang."
	// textRemedyGrantAdmin is P913: a server pinned quarantined with both
	// flags on.
	textRemedyGrantAdmin = "Jalankan di server ini: sudo dbpanel agent grant-admin."
	// textRemedyRootGrant is P914: MySQL takes a GRANT; the statements.
	textRemedyRootGrant = "Sebagai root MySQL di server ini jalankan: SET SESSION sql_log_bin = 0; %s."
	// textRemedyLocked is P915, before P922: both flags on and not pinned
	// quarantined. This is shown only after the new master was read
	// writable, so the lock must stay.
	textRemedyLocked = "Server ini masih terkunci baca-saja penuh. Jangan membuka kuncinya untuk menjalankan GRANT: " +
		"master baru sudah menerima tulisan, jadi akan ada dua master yang bisa ditulis. "
	// textRemedyFullAccount is P922: connecting another account touches
	// neither the lock nor the pins, and no account can be created or
	// granted on a locked server.
	textRemedyFullAccount = "Di halaman server ini pada panel, buka Hubungkan ulang di kartu MySQL, isi akun admin " +
		"MySQL yang sudah punya semua hak, lalu tekan Hubungkan MySQL."
	// textRemedyReset is P916: a refused login, after P917 on a server
	// pinned quarantined.
	textRemedyReset = " Atau jalankan di server ini: sudo dbpanel agent reset-admin (ia menolak bila server ini " +
		"belum terkunci baca-saja; pakai cara di atas)."
	// textRemedyConnect is P917: a refused login. Connecting from the panel
	// works whatever the server's state, which a refused login hides.
	textRemedyConnect = "Di halaman server ini pada panel, buka Hubungkan ulang di kartu MySQL, isi akun admin MySQL " +
		"yang bisa masuk, lalu tekan Hubungkan MySQL."
	// textRemedyAgain is P918, after every remedy.
	textRemedyAgain = " Sesudah itu tekan lagi tombol yang sama di panel, atau jalankan lagi perintah yang sama " +
		"(karantina yang masih tertunda juga dikirim lagi sendiri oleh panel)."
)

// guardGrants are the privileges putting and keeping a quarantine uses: SET
// PERSIST of both flags, ending the writes that hold them up, and finding
// those (PROCESS, and SELECT for performance_schema). All are among the
// panel's master grants.
var guardGrants = grantSet{static: []string{"PROCESS", "SELECT"},
	dynamic: []string{"SYSTEM_VARIABLES_ADMIN", "CONNECTION_ADMIN"}}

// accountFailure is a quarantine that failed for the agent's own MySQL
// account: its login refused, or a statement refused for lack of privilege.
type accountFailure struct {
	error
	refused bool
}

func (e *accountFailure) Unwrap() error { return e.error }

// accountError marks err when MySQL's error number says the account lacks a
// privilege (1227 need privilege, 1142 table, 1044 database).
func accountError(err error) error {
	var me *drv.MySQLError
	if errors.As(err, &me) && (me.Number == 1227 || me.Number == 1142 || me.Number == 1044) {
		return &accountFailure{error: err}
	}
	return err
}

// openForQuarantine is openAdmin that marks a stored login MySQL refuses
// (1045, 1698). No other login error is the account's: a server too busy or
// a network fault passes by itself.
func openForQuarantine(ctx context.Context, h Host) (*sql.DB, error) {
	db, err := h.Open(ctx)
	var le *LoginError
	refused := errors.As(err, &le) && LoginRefused(le.Err)
	db, err = adminOpened(db, err)
	if refused {
		err = &accountFailure{error: err, refused: true}
	}
	return db, err
}

// readGrants is readStoredMissing bounded by grantsCheckWait.
func readGrants(ctx context.Context, h Host) (account string, missing []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, grantsCheckWait)
	defer cancel()
	type answer struct {
		account string
		missing []string
		err     error
	}
	got := make(chan answer, 1)
	read := readStoredMissing
	go func() {
		var a answer
		a.account, a.missing, a.err = read(ctx, h)
		got <- a
	}()
	select {
	case a := <-got:
		return a.account, a.missing, a.err
	case <-ctx.Done():
		return "", nil, errors.New("pemeriksaan tidak selesai pada waktunya")
	}
}

// quarantineGrantsNote is what mysql.quarantine says about the stored agent
// account (R-137): "" when it lacks nothing of guardGrants or none is
// stored. It only reads, never fails the quarantine, and returns within
// grantsCheckWait.
func quarantineGrantsNote(ctx context.Context, h Host) string {
	account, missing, err := readGrants(ctx, h)
	switch {
	case err != nil:
		return fmt.Sprintf(textQuarantineGrantsUnread, err)
	case len(missing) > 0:
		return fmt.Sprintf(textQuarantineWeak, account, missingNames(missing))
	}
	return ""
}

// refusalGrantsNote is the report of a quarantine that failed for the
// account, with the remedy of the account that works on the server as it
// is. No remedy locks the server or touches its pins.
func (d *Driver) refusalGrantsNote(ctx context.Context, h Host, failure *accountFailure) string {
	var account string
	var missing []string
	if !failure.refused {
		var err error
		account, missing, err = readGrants(ctx, h)
		switch {
		case err != nil:
			return fmt.Sprintf(textRefusedUnread, err) + " " + textRemedyFullAccount + textRemedyAgain
		case len(missing) == 0:
			return ""
		}
	}
	pinned := false
	if d.pins != nil {
		role, err := d.pins.roleErr()
		pinned = err == nil && role == roleQuarantined
	}
	if failure.refused {
		remedy := textRemedyConnect
		if pinned {
			remedy += textRemedyReset
		}
		return fmt.Sprintf(textRefusedLogin, failure.error, remedy) + textRemedyAgain
	}
	locked := readsLocked(ctx, h)
	var remedy string
	switch {
	case pinned && locked:
		remedy = textRemedyGrantAdmin
	case locked:
		remedy = textRemedyLocked + textRemedyFullAccount
	default:
		remedy = fmt.Sprintf(textRemedyRootGrant, strings.Join(missing, "; "))
	}
	return fmt.Sprintf(textRefusedWeak, account, missingNames(missing), remedy) + textRemedyAgain
}

// readsLocked reports whether h's MySQL is read to be read-only for every
// account; a read that fails says no.
func readsLocked(ctx context.Context, h Host) bool {
	ctx, cancel := context.WithTimeout(ctx, grantsCheckWait)
	defer cancel()
	db, err := h.Open(ctx)
	if err != nil {
		return false
	}
	defer db.Close()
	var ro, sro bool
	err = db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro)
	return err == nil && NoWrites(ro, sro)
}

// noted is err with note after its message, for the panel: the same kind of
// refusal, and err still in its chain.
func noted(err error, note string) error {
	if note == "" {
		return err
	}
	msg := strings.TrimSuffix(err.Error(), ".") + ". " + note
	var lae *commands.LocalActionError
	if errors.As(err, &lae) {
		return &notedError{msg, note, []error{&commands.LocalActionError{Msg: msg}, err}}
	}
	var pe *commands.ParamError
	if errors.As(err, &pe) {
		return &notedError{msg, note, []error{&commands.ParamError{Msg: msg}, err}}
	}
	return &notedError{msg, note, []error{err}}
}

type notedError struct {
	msg, note string
	chain     []error
}

// AccountNote is the note by itself (proto.Error.AccountNote).
func (e *notedError) AccountNote() string { return e.note }

func (e *notedError) Error() string   { return e.msg }
func (e *notedError) Unwrap() []error { return e.chain }

// missingNames are the privileges of missingGrants' statements, without the
// account.
func missingNames(stmts []string) string {
	var out []string
	for _, s := range stmts {
		privs, _, _ := strings.Cut(strings.TrimPrefix(s, "GRANT "), " ON ")
		out = append(out, privs)
	}
	return strings.Join(out, ", ")
}

// storedMissingGrants logs in with the account h stores, without the
// fallback to root, and returns it with the statements for what it lacks of
// guardGrants, its grants read by name. Without a stored account there is
// nothing to check.
func storedMissingGrants(ctx context.Context, h Host) (string, []string, error) {
	hh, ok := h.(*host)
	if !ok || hh.creds == nil {
		return "", nil, nil
	}
	p, stored, err := hh.creds.Load()
	if err != nil {
		return "", nil, fmt.Errorf("baca kredensial MySQL: %w", err)
	}
	if !stored {
		return "", nil, nil
	}
	if p.Host, err = localMySQL(ctx, p.Host); err != nil {
		return "", nil, err
	}
	db, err := openWith(ctx, h.Layout(), p)
	if err != nil {
		return "", nil, errors.New(loginFailure(err))
	}
	defer db.Close()
	var account string
	if err := db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&account); err != nil {
		return "", nil, fmt.Errorf("baca akun MySQL: %w", err)
	}
	if _, _, ok := proofAccount(account); !ok {
		return "", nil, errors.New("nama akunnya tidak bisa diperiksa")
	}
	missing, err := directMissing(ctx, db, account, guardGrants, "")
	// The GRANT OPTION statement is not for the guard, which grants nothing.
	missing = slices.DeleteFunc(missing, func(s string) bool { return strings.HasPrefix(s, "GRANT USAGE ") })
	return account, missing, err
}

// directMissing is missingGrants on account's grants read by name, so that a
// privilege held only through a role counts as missing: on a quarantined
// server SHOW GRANTS FOR CURRENT_USER() is not enough (R-138). An account
// name the proof does not handle is left to that reading.
func directMissing(ctx context.Context, db *sql.DB, account string, set grantSet, version string) ([]string, error) {
	user, host, ok := proofAccount(account)
	if !ok {
		return nil, nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	defer conn.Close()
	grants, err := accountGrants(ctx, conn, user, host)
	if err != nil {
		return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	if version != "" {
		set = requiredGrants(set, version)
	}
	return missingGrants(grants, account, set), nil
}
