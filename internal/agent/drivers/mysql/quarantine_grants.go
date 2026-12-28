package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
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
	// textRefusedUnread is P912: the cause, then the remedy.
	textRefusedUnread = "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (%v). %s"
	// textRemedyGrantAdmin is P913: a server pinned quarantined with both
	// flags on.
	textRemedyGrantAdmin = "Jalankan di server ini: sudo dbpanel agent grant-admin, lalu pasang karantina lagi."
	// textRemedyRootGrant is P914: super_read_only off; the statements.
	textRemedyRootGrant = "Sebagai root MySQL di server ini jalankan: SET SESSION sql_log_bin = 0; %s; lalu pasang " +
		"karantina lagi."
	// textRemedyPinFirst is P915: super_read_only on, not pinned
	// quarantined; the new master's address.
	textRemedyPinFirst = "super_read_only server ini ON, jadi MySQL menolak GRANT, dan grant-admin hanya bekerja di " +
		"server yang dipin dikarantina. Jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu sudo " +
		"dbpanel agent set-source %s, lalu sudo dbpanel agent grant-admin, lalu pasang karantina lagi."
	// textRemedyReset is P916: a refused login, pinned quarantined with
	// both flags on.
	textRemedyReset = "Jalankan di server ini: sudo dbpanel agent reset-admin, lalu pasang karantina lagi."
	// textRemedyLockReset is P917: a refused login otherwise; the steps
	// that pin the server, "" when it is.
	textRemedyLockReset = "Sebagai root MySQL di server ini jalankan SET PERSIST super_read_only = ON; lalu di server " +
		"ini: %ssudo dbpanel agent reset-admin, lalu pasang karantina lagi."
	// textRemedyPinSteps is P918, inside P917: the new master's address.
	textRemedyPinSteps = "sudo dbpanel agent set-role quarantined, lalu sudo dbpanel agent set-source %s, lalu "
	// textRemedyUnknown is P919: the flags cannot be read.
	textRemedyUnknown = "Sesudah MySQL server ini bisa dibaca, pasang karantina lagi; bila haknya masih kurang, " +
		"pesannya menyebut cara memberinya."
)

// guardGrants are the privileges putting and keeping a quarantine uses: SET
// PERSIST of both flags, ending the writes that hold them up, and seeing
// those. All are among the panel's master grants.
var guardGrants = grantSet{static: []string{"PROCESS"}, dynamic: []string{"SYSTEM_VARIABLES_ADMIN", "CONNECTION_ADMIN"}}

// storedRefused is a stored login MySQL refused.
type storedRefused struct{ msg string }

func (e *storedRefused) Error() string { return e.msg }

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

// refusalGrantsNote is the same report for a quarantine that failed, with
// the remedy that works on the server as it is now.
func (d *Driver) refusalGrantsNote(ctx context.Context, h Host, nm proto.PeerCred) string {
	account, missing, err := readGrants(ctx, h)
	if err == nil && len(missing) == 0 {
		return ""
	}
	pinned := false
	if d.pins != nil {
		role, rerr := d.pins.roleErr()
		pinned = rerr == nil && role == roleQuarantined
	}
	var ro, sro, read bool
	fctx, cancel := context.WithTimeout(ctx, grantsCheckWait)
	defer cancel()
	if db, oerr := h.Open(fctx); oerr == nil {
		read = db.QueryRowContext(fctx, "SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro) == nil
		db.Close()
	}
	locked := read && NoWrites(ro, sro)
	addr := net.JoinHostPort(nm.Host, strconv.Itoa(nm.Port))
	var refused *storedRefused
	switch {
	case errors.As(err, &refused):
		remedy := textRemedyReset
		if !pinned || !locked {
			steps := ""
			if !pinned {
				steps = fmt.Sprintf(textRemedyPinSteps, addr)
			}
			remedy = fmt.Sprintf(textRemedyLockReset, steps)
		}
		return fmt.Sprintf(textRefusedUnread, err, remedy)
	case err != nil:
		return fmt.Sprintf(textRefusedUnread, err, textRemedyUnknown)
	}
	var remedy string
	switch {
	case !read:
		remedy = textRemedyUnknown
	case pinned && locked:
		remedy = textRemedyGrantAdmin
	case !sro:
		remedy = fmt.Sprintf(textRemedyRootGrant, strings.Join(missing, "; "))
	default:
		remedy = fmt.Sprintf(textRemedyPinFirst, addr)
	}
	return fmt.Sprintf(textRefusedWeak, account, missingNames(missing), remedy)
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
		return &notedError{msg, []error{&commands.LocalActionError{Msg: msg}, err}}
	}
	var pe *commands.ParamError
	if errors.As(err, &pe) {
		return &notedError{msg, []error{&commands.ParamError{Msg: msg}, err}}
	}
	return &notedError{msg, []error{err}}
}

type notedError struct {
	msg   string
	chain []error
}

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
		if serverRefusedLogin(err) {
			return "", nil, &storedRefused{loginFailure(err)}
		}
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
