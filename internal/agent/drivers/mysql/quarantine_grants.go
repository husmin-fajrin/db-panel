package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// grantsCheckWait bounds the grants read of mysql.quarantine, so that it
// never holds the answer back.
var grantsCheckWait = 5 * time.Second

// readStoredMissing is the stored agent account and what it lacks; a test
// hook.
var readStoredMissing = storedMissingGrants

const (
	// textQuarantineWeak is P903: the account, then what is missing.
	textQuarantineWeak = "Akun MySQL agent di server ini (%s) kurang hak, sehingga penjaga karantina bisa gagal " +
		"menjaga server ini tetap baca-saja (read-only) dan pembangunan ulang bisa gagal. Karantina tetap dipasang. " +
		"Jalankan di server ini: sudo dbpanel agent grant-admin. Yang kurang: %s"
	// textQuarantineGrantsUnread is P904: the cause.
	textQuarantineGrantsUnread = "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (%v), jadi belum " +
		"diketahui apakah lengkap. Karantina tetap dipasang. Sesudah MySQL server ini bisa dibaca, jalankan di " +
		"server ini: sudo dbpanel agent grant-admin (ia menyebut hak yang kurang, atau bahwa tidak ada); bila " +
		"perintah itu menolak akun yang tersimpan, jalankan sudo dbpanel agent reset-admin"
)

// quarantineGrantsNote is what mysql.quarantine says about the stored agent
// account (R-137): "" when it lacks nothing or none is stored. It only
// reads, never fails the quarantine, and returns within grantsCheckWait.
func quarantineGrantsNote(ctx context.Context, h Host) string {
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
	var a answer
	select {
	case a = <-got:
	case <-ctx.Done():
		a.err = errors.New("pemeriksaan tidak selesai pada waktunya")
	}
	switch {
	case a.err != nil:
		return fmt.Sprintf(textQuarantineGrantsUnread, a.err)
	case len(a.missing) > 0:
		return fmt.Sprintf(textQuarantineWeak, a.account, missingNames(a.missing))
	}
	return ""
}

// missingNames are the privileges of MissingAdminGrants' statements, without
// the account.
func missingNames(stmts []string) string {
	var out []string
	for _, s := range stmts {
		privs, _, _ := strings.Cut(strings.TrimPrefix(s, "GRANT "), " ON ")
		if privs == "USAGE" {
			privs = "GRANT OPTION"
		}
		out = append(out, privs)
	}
	return strings.Join(out, ", ")
}

// storedMissingGrants logs in with the account h stores, without the
// fallback to root, and returns it with what MissingAdminGrants says it
// lacks. Without a stored account there is nothing to check.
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
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("sambung MySQL: %w", err)
	}
	defer conn.Close()
	var account string
	if err := conn.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&account); err != nil {
		return "", nil, fmt.Errorf("baca akun MySQL: %w", err)
	}
	missing, err := MissingAdminGrants(ctx, conn, account)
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
	return missingGrants(grants, account, requiredGrants(set, version)), nil
}
