package mysql

// The check login, checkUserName@'%' (plan 5c task 16). Every server of a
// topology has it; the agents read each other, the promote marker and the
// claim through it. It requires TLS and holds no privilege (U-2): the only
// grant it ever carries is the marker's, on a database that never exists.
// mysql.ensureCheckAccount takes a password and nothing else, so it can
// reach no other account. An existing login is never altered.

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func (d *Driver) registerCheckAccount(reg *commands.Registry) {
	reg.Register("mysql.ensureCheckAccount", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.EnsureCheckAccountParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := (account{User: checkUserName, Host: "%", Password: p.Password}).validate("pemeriksaan"); err != nil {
			return nil, err
		}
		if err := d.allow("mysql.ensureCheckAccount", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		res, err := d.ensureCheckAccount(ctx, h, p.Password)
		if err != nil {
			return nil, err
		}
		d.log("mysql check login ensured", "user", checkUserName, "created", res.Created, "login_ok", res.LoginOK)
		return res, nil
	})
}

// ensureCheckAccount makes checkUserName@'%' with password when there is
// none, and reports whether password logs in to it. A replica or quarantined
// server makes it on itself only (makeCheckLoginLocal). A pinned server
// with a row of the name at another host only gets no second row and is
// refused. One at a time (replUserMu), from reading the rows to the CREATE.
func (d *Driver) ensureCheckAccount(ctx context.Context, h Host, password string) (res proto.EnsureCheckAccountResult, err error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	res.Created, err = d.createCheckLogin(ctx, db, password)
	if err != nil {
		return proto.EnsureCheckAccountResult{}, err
	}
	// The login is made with caching_sha2_password; an existing one may
	// have the plugin MySQL 9 removed. It is reported, never altered.
	var plugin string
	if err := db.QueryRowContext(ctx, "SELECT plugin FROM mysql.user WHERE User = ? AND Host = '%'", checkUserName).Scan(&plugin); err != nil {
		return proto.EnsureCheckAccountResult{}, fmt.Errorf("baca plugin akun %s: %w", checkUserName, err)
	}
	res.NativePlugin = plugin == nativePlugin
	// Whether the row itself is one the server cannot log in is read, not
	// inferred from a login: another row may be what the socket matches,
	// and the peers log in to this one.
	if res.NativePlugin {
		var active int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.plugins "+
			"WHERE plugin_name = ? AND plugin_status = 'ACTIVE'", nativePlugin).Scan(&active); err != nil {
			return proto.EnsureCheckAccountResult{}, fmt.Errorf("baca plugin %s: %w", nativePlugin, err)
		}
		if active == 0 {
			res.PluginMissing = true
			return res, nil
		}
	}
	res.LoginOK, res.NoTLS, res.PluginRefused, err = checkLoginWorks(ctx, h.Layout(), password)
	if err != nil {
		return proto.EnsureCheckAccountResult{}, err
	}
	if !res.LoginOK && !res.NoTLS {
		if err := judgeCapturedLogin(ctx, db, password, &res); err != nil {
			return proto.EnsureCheckAccountResult{}, err
		}
	}
	return res, nil
}

// judgeCapturedLogin judges a refused login again when another account row
// takes the server's own connections under the check login's name. MySQL
// sorts rows by host first, so an anonymous ”@'localhost' (installs
// upgraded from 5.x have one) or a narrower row of the name is matched
// before checkUserName@'%', and the refusal says nothing about '%', which is
// the row the peers log in to. A login this call just made has the password;
// an existing one is checked against its stored hash. The refusal may be for
// the other row's password (1045) or for its plugin (1524, on 9.x for a row
// upgraded in place). When the hash cannot
// be checked, LoginOK stays false and CapturedBy names the row.
func judgeCapturedLogin(ctx context.Context, db *sql.DB, password string, res *proto.EnsureCheckAccountResult) error {
	var user, host string
	err := db.QueryRowContext(ctx, "SELECT User, Host FROM mysql.user WHERE User IN ('', ?) "+
		"AND Host NOT IN ('%', '') AND 'localhost' LIKE Host ORDER BY User, Host LIMIT 1", checkUserName).Scan(&user, &host)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("baca akun yang menangkap login %s: %w", checkUserName, err)
	}
	captured := quoteString(user) + "@" + quoteString(host)
	if res.Created {
		res.LoginOK, res.CapturedBy, res.PluginRefused = true, captured, false
		return nil
	}
	var plugin, locked, expired string
	var stored []byte
	if err := db.QueryRowContext(ctx, "SELECT plugin, authentication_string, account_locked, password_expired "+
		"FROM mysql.user WHERE User = ? AND Host = '%'", checkUserName).Scan(&plugin, &stored, &locked, &expired); err != nil {
		return fmt.Errorf("baca akun %s: %w", checkUserName, err)
	}
	match, known := storedPasswordMatches(plugin, stored, password)
	// A checked password settles it, whatever the other row was refused for.
	res.PluginRefused = res.PluginRefused && !known
	switch {
	case !known:
		res.CapturedBy = captured
	case match && locked != "Y" && expired != "Y":
		res.LoginOK, res.CapturedBy = true, captured
	}
	// A checked password that does not match is the login's own fault:
	// dropping it is the way out, so the other row is not named.
	return nil
}

// createCheckLogin is ensureCheckAccount's making part: created reports
// whether this call made the login.
func (d *Driver) createCheckLogin(ctx context.Context, db *sql.DB, password string) (created bool, err error) {
	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	hosts, err := checkLoginHosts(ctx, db)
	if err != nil {
		return false, err
	}
	if slices.Contains(hosts, "%") {
		return false, nil
	}
	role := ""
	if d.pins != nil {
		role = d.pins.Role()
	}
	if len(hosts) > 0 && (role == roleMaster || replicaLike(role)) {
		names := make([]string, len(hosts))
		for i, host := range hosts {
			names[i] = quoteString(checkUserName) + "@" + quoteString(host)
		}
		return false, accountExistsOnMaster(names)
	}
	if replicaLike(role) {
		logf := func(level, format string, args ...any) { d.log(fmt.Sprintf(format, args...), "level", level) }
		return true, d.makeCheckLoginLocal(ctx, logf, db, password)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	// The session's settings must not reach another use of the pool.
	defer discardConn(conn)
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	return true, makeCheckLogin(ctx, conn, admin, password)
}

// checkLoginHosts are the hosts of the check login's rows.
func checkLoginHosts(ctx context.Context, db *sql.DB) ([]string, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	hosts, err := accountHosts(ctx, conn, checkUserName)
	if err != nil {
		return nil, fmt.Errorf("baca akun %s: %w", checkUserName, err)
	}
	return hosts, nil
}

// makeCheckLoginLocal makes the check login on a read-only server for
// itself: super_read_only is lifted for the statement and put back, and the
// session does not write the binary log, so the server gets no GTID of its
// own. The caller holds replUserMu.
func (d *Driver) makeCheckLoginLocal(ctx context.Context, logf func(level, format string, args ...any), db *sql.DB,
	password string) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer discardConn(conn)
	// Opened before the statement it may have to end.
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin = 0"); err != nil {
		return fmt.Errorf("SET sql_log_bin: %w", err)
	}
	hold, err := liftReadOnly(ctx, logf, db, nil, d.liftGate(), liftAccount)
	if err != nil {
		return err
	}
	defer func() {
		// A replica left writable is a failure, whatever came before; a
		// put-back still pending answers with its own text (P425, P425a:
		// Mn-4), joined to the account's error (S6).
		rerr := hold.end()
		var pending *putBackPendingError
		switch {
		case rerr == nil:
		case errors.As(rerr, &pending):
			err = errors.Join(err, rerr)
		case err == nil:
			err = fmt.Errorf("login pemeriksaan dibuat, tetapi read_only server ini gagal dipasang kembali (%v); jalankan: SET GLOBAL super_read_only = ON", rerr)
		default:
			err = errors.Join(err, rerr)
		}
	}()
	return makeCheckLogin(ctx, conn, admin, password)
}

// The server errors that say the login as such does not work, beside 1045
// and 1698: a locked account, an expired password.
const (
	errAccountLocked   = 3118
	errPasswordExpired = 1862
	errMustChange      = 1820
)

// errPluginNotLoaded answers a login that matched an account whose plugin the
// server has not got: a mysql_native_password row on MySQL 9, the check
// login's own or another that takes its logins.
const errPluginNotLoaded = 1524

const nativePlugin = "mysql_native_password"

// checkLoginWorks logs in to this server as the check login, over the
// socket with TLS (the login requires it). A refusal is false; a server that
// offers no TLS yet is noTLS (Buat replika makes the login before the
// certificate step turns TLS on); a refusal for a plugin the server has not
// got is pluginRefused; anything else that keeps the question from
// being answered is an error.
func checkLoginWorks(ctx context.Context, l Layout, password string) (ok, noTLS, pluginRefused bool, err error) {
	cfg := driverConfig(proto.ConnectParams{User: checkUserName, Password: password}, l.Socket)
	// The listener is this machine's own socket; only the password is
	// being proved.
	cfg.TLS = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	db, err := openConfig(ctx, cfg)
	if err == nil {
		db.Close()
		return true, false, false, nil
	}
	if errors.Is(err, drv.ErrNoTLS) {
		return false, true, false, nil
	}
	if me, is := errors.AsType[*drv.MySQLError](err); is {
		switch me.Number {
		case errAccessDenied, errAccessDeniedNoPassword, errAccountLocked, errPasswordExpired, errMustChange:
			return false, false, false, nil
		case errPluginNotLoaded:
			return false, false, true, nil
		}
	}
	return false, false, false, fmt.Errorf("login pemeriksaan %s tidak bisa dicoba: %w", checkUserName, err)
}
