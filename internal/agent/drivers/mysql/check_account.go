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
	res.LoginOK, err = checkLoginWorks(ctx, h.Layout(), password)
	if err != nil {
		return proto.EnsureCheckAccountResult{}, err
	}
	return res, nil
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

// checkLoginWorks logs in to this server as the check login, over the
// socket with TLS (the login requires it). A refusal is false; anything
// that keeps the question from being answered is an error.
func checkLoginWorks(ctx context.Context, l Layout, password string) (bool, error) {
	cfg := driverConfig(proto.ConnectParams{User: checkUserName, Password: password}, l.Socket)
	// The listener is this machine's own socket; only the password is
	// being proved.
	cfg.TLS = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	db, err := openConfig(ctx, cfg)
	if err == nil {
		db.Close()
		return true, nil
	}
	if me, ok := errors.AsType[*drv.MySQLError](err); ok {
		switch me.Number {
		case errAccessDenied, errAccessDeniedNoPassword, errAccountLocked, errPasswordExpired, errMustChange:
			return false, nil
		}
	}
	return false, fmt.Errorf("login pemeriksaan %s tidak bisa dicoba: %w", checkUserName, err)
}
