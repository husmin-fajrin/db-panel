package mysql

// The accounts of the first copy of a replica that takes some databases only
// (plan 5c task 7). Such a replica filters the master's account statements
// out (U-1), so what a server carried before stays there and no check login
// arrives: before the load the agent removes the panel's service accounts and
// makes the check login itself. Every other copy changes no account here: a
// copy of everything replaces them (U-14), and adding a database keeps them.
//
// All of it runs inside the load's lift (dumpFrom), on a session that does
// not write the binary log.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// textDumpNeedsCheckPassword is P567.
const textDumpNeedsCheckPassword = "perintah mysql.dumpFrom ditolak: salinan pertama sebagian database butuh sandi " +
	"login pemeriksaan (check_password); tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, " +
	"lalu ulangi"

// serviceLeftover reports whether user is a panel account a partial first
// copy removes: a replica's account, a CLONE account or the check login, by
// its exact name.
func serviceLeftover(user string) bool {
	return replicaAccountRe.MatchString(user) || cloneAccountRe.MatchString(user) || user == replUserName
}

// cleanCopyAccounts drops every row of the panel's service accounts, then
// makes the check login with checkPassword. A list of accounts that cannot be
// read is an error, before anything is dropped. A statement once sent is
// waited for, whatever ctx says: it is bounded on the server (accountWait),
// and ended from a second session of db when the client gives up (S2).
//
// d.replUserMu is not taken: the load's lift is already held, and that lock
// comes before the lift in the order (lockLoadOpen's comment, R235). The one
// thing it would keep out is a mysql.createReplUser sent for this server
// during its own copy job; it sends the same password, and at worst its
// CREATE lands between the DROP and the CREATE here, so that the login is
// without REQUIRE SSL until that command's ALTER.
func cleanCopyAccounts(ctx context.Context, db *sql.DB, checkPassword string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	// The session's settings must not reach another use of the pool.
	defer discardConn(conn)
	// Opened before the statements it may have to end.
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin = 0"); err != nil {
		return fmt.Errorf("SET sql_log_bin: %w", err)
	}
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return err
	}
	leftovers, err := serviceRows(ctx, conn)
	if err != nil {
		return fmt.Errorf("baca daftar akun MySQL: %w", err)
	}
	for _, a := range leftovers {
		if err := ctx.Err(); err != nil {
			return err
		}
		shown := accountNames(a.User, []string{a.Host})
		if err := accountExec(context.WithoutCancel(ctx), conn, admin,
			"DROP USER IF EXISTS "+accountLiteral(a.User, a.Host, noBackslash), shown); err != nil {
			return fmt.Errorf("hapus akun %s: %w", shown, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return makeCheckLogin(ctx, conn, admin, checkPassword)
}

// serviceRows are the rows of mysql.user that serviceLeftover names; the
// names are compared byte for byte here, not by the server's collation.
func serviceRows(ctx context.Context, conn *sql.Conn) ([]account, error) {
	rows, err := conn.QueryContext(ctx, "SELECT User, Host FROM mysql.user")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []account
	for rows.Next() {
		var a account
		if err := rows.Scan(&a.User, &a.Host); err != nil {
			return nil, err
		}
		if serviceLeftover(a.User) {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// makeCheckLogin makes the check login, replUserName@'%', with password: one
// CREATE USER that already requires TLS, then its grants. conn is a session
// with sql_log_bin=0, on a server that takes the statements; admin, another
// session, ends one whose client gave up (nil: its bound on the server only).
func makeCheckLogin(ctx context.Context, conn *sql.Conn, admin *adminSession, password string) error {
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return err
	}
	name := accountLiteral(replUserName, "%", noBackslash)
	shown := accountNames(replUserName, []string{"%"})
	quoted := quotePassword(password, noBackslash)
	sctx := context.WithoutCancel(ctx)
	if err := accountExec(sctx, conn, admin,
		"CREATE USER IF NOT EXISTS "+name+" IDENTIFIED BY "+quoted+" REQUIRE SSL", shown); err != nil {
		// A server error may quote the statement: the password is taken
		// out, and the error is not wrapped.
		msg := strings.ReplaceAll(strings.ReplaceAll(err.Error(), quoted, "'***'"), password, "***")
		return errors.New("buat akun " + shown + ": " + msg)
	}
	if err := accountExec(sctx, conn, admin, "GRANT "+replGrants+" ON *.* TO "+name, shown); err != nil {
		return fmt.Errorf("beri hak akun %s: %w", shown, err)
	}
	return nil
}
