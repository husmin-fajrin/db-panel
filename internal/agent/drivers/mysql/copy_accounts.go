package mysql

// The temporary accounts of one copy (mysql.createDumpUser, mysql.dropUser
// and the sweeps): dbpanel_dump_<8 hex> and dbpanel_klon_<8 hex>. An
// existing account is never altered, and every statement is bounded on the
// server and never abandoned (rule S).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The operator texts of this file.
const (
	// textCopyAccountNeedsTLS is P579.
	textCopyAccountNeedsTLS = "akun sementara %q ditolak: harus wajib TLS (REQUIRE SSL)"
	// textCopyAccountAddress is P580.
	textCopyAccountAddress = "alamat akun sementara tidak valid: %q; harus satu alamat IP replika, bukan nama atau pola, dan bukan alamat loopback, nol atau multicast"
	// textCopyAccountExists is P581.
	textCopyAccountExists = "akun %s sudah ada; agent tidak mengubah akun yang sudah ada (sandi dan haknya tetap)"
)

// copyAccountName reports whether name has the shape of a temporary account,
// of either purpose.
func copyAccountName(name string) bool {
	return dumpAccountRe.MatchString(name) || cloneAccountRe.MatchString(name)
}

// copyAccountIP is the address a temporary account is made for
// (proto.UsableAccountIP).
func copyAccountIP(host string) (string, error) {
	ip, ok := proto.UsableAccountIP(host)
	if !ok {
		return "", &commands.ParamError{Msg: fmt.Sprintf(textCopyAccountAddress, host)}
	}
	return ip, nil
}

// createCopyAccount makes a, validated, holding grants ON *.*: one CREATE
// USER that already requires TLS and expires the password, then the GRANT.
// A pinned master answers accountExistsOnMaster for an account that is
// already there; elsewhere it is refused too.
func (d *Driver) createCopyAccount(ctx context.Context, h Host, a account, grants string, pinnedMaster bool) error {
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return err
	}
	defer db.Close()
	defer conn.Close()

	// One at a time, from reading the rows to the GRANT.
	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return err
	}
	hosts, err := accountHosts(ctx, conn, a.User)
	if err != nil {
		return fmt.Errorf("baca akun %s: %w", a.User, err)
	}
	if len(hosts) > 0 {
		if pinnedMaster {
			names := make([]string, len(hosts))
			for i, host := range hosts {
				names[i] = quoteString(a.User) + "@" + quoteString(host)
			}
			return accountExistsOnMaster(names)
		}
		return &commands.ParamError{Msg: fmt.Sprintf(textCopyAccountExists, accountNames(a.User, hosts))}
	}

	admin := d.adminOrNil(ctx)
	name := accountLiteral(a.User, a.Host, noBackslash)
	shown := accountNames(a.User, []string{a.Host})
	password := quotePassword(a.Password, noBackslash)
	create := "CREATE USER IF NOT EXISTS " + name + " IDENTIFIED WITH caching_sha2_password BY " + password + " REQUIRE SSL"
	if a.MaxConns > 0 {
		create += fmt.Sprintf(" WITH MAX_USER_CONNECTIONS %d", a.MaxConns)
	}
	create += fmt.Sprintf(" PASSWORD EXPIRE INTERVAL %d DAY", a.ExpireDays)
	if err := accountExec(ctx, conn, admin, create, shown); err != nil {
		if _, ok := errors.AsType[*commands.ParamError](err); ok {
			return err
		}
		// A server error may quote the statement: keep the password out.
		msg := strings.ReplaceAll(strings.ReplaceAll(err.Error(), password, "'***'"), a.Password, "***")
		return fmt.Errorf("buat akun %s: %s", shown, msg)
	}
	if err := accountExec(ctx, conn, admin, "GRANT "+grants+" ON *.* TO "+name, shown); err != nil {
		if _, ok := errors.AsType[*commands.ParamError](err); ok {
			return err
		}
		return fmt.Errorf("beri hak akun %s: %w", shown, err)
	}
	return nil
}

// dropCopyAccount drops user@host, a validated temporary account, if it
// exists.
func (d *Driver) dropCopyAccount(ctx context.Context, h Host, user, host string) error {
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return err
	}
	defer db.Close()
	defer conn.Close()
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return err
	}
	shown := accountNames(user, []string{host})
	err = accountExec(ctx, conn, d.adminOrNil(ctx), "DROP USER IF EXISTS "+accountLiteral(user, host, noBackslash), shown)
	if err != nil {
		if me, ok := errors.AsType[*drv.MySQLError](err); ok {
			return fmt.Errorf("hapus akun %s: %w", shown, me)
		}
		return err
	}
	return nil
}
