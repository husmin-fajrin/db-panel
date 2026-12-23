package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// ErrNotConnected is returned by Open when no admin account is stored and
// root cannot log in over the socket without a password.
var ErrNotConnected = errors.New("MySQL belum dihubungkan dan root tanpa sandi tidak tersedia")

const maxOpenConns = 4

// agentProgramName is the program_name connection attribute of every
// session the agent opens, so the connection list can tell its own sessions
// from a person using the same account. The mysql, mysqldump and mysqlbinlog
// child processes are not tagged (the 8.0 clients have no attribute
// option): their sessions count as sessions of the admin account. Any
// client can set it: the put-back's kill set never reads it (own sessions
// are known by the registry in own_sessions.go).
const agentProgramName = "dbpanel-agent"

// tagAgent marks the sessions opened with c as the agent's.
func tagAgent(c *drv.Config) { c.ConnectionAttributes = "program_name:" + agentProgramName }

// DSN builds the driver DSN for p; Port 0 with Host "" or "localhost" uses socket.
// A DSN over TCP does not check who listens there: the agent's own logins go
// through localConnector.
func DSN(p proto.ConnectParams, socket string) string { return driverConfig(p, socket).FormatDSN() }

func driverConfig(p proto.ConnectParams, socket string) *drv.Config {
	c := drv.NewConfig()
	c.User, c.Passwd = p.User, p.Password
	switch {
	case overTCP(p):
		host, port := p.Host, p.Port
		if host == "" || host == "localhost" {
			host = "127.0.0.1"
		}
		if port == 0 {
			port = 3306
		}
		c.Net, c.Addr = "tcp", net.JoinHostPort(host, strconv.Itoa(port))
	default:
		c.Net, c.Addr = "unix", socket
	}
	c.ParseTime = true
	c.Timeout = 5 * time.Second
	c.ReadTimeout = 10 * time.Minute
	c.WriteTimeout = 10 * time.Minute
	c.InterpolateParams = false
	tagAgent(c)
	return c
}

// OpenDB connects with the account in creds, or, when none is stored, as
// root over l's socket with rootPassword (usually empty: auth_socket or an
// insecure initialisation). The pool is pinged before it is returned.
func OpenDB(ctx context.Context, creds CredentialStore, l Layout, rootPassword string, logger *slog.Logger) (*sql.DB, error) {
	var p proto.ConnectParams
	stored := false
	if creds != nil {
		var err error
		p, stored, err = creds.Load()
		if err != nil {
			return nil, fmt.Errorf("baca kredensial MySQL: %w", err)
		}
	}
	if !stored {
		p = proto.ConnectParams{User: "root", Password: rootPassword}
	} else {
		// An account stored by an older agent for another machine's
		// MySQL is never used: reconnecting from the panel replaces it.
		// Every connection of the pool goes to the checked address.
		dial, err := localMySQL(ctx, p.Host)
		if err != nil {
			return nil, err
		}
		p.Host = dial
	}
	db, err := openWith(ctx, l, p)
	if err != nil {
		if !stored {
			if logger != nil {
				logger.Warn("mysql root login over socket failed", "socket", l.Socket, "err", err)
			}
			return nil, notConnectedError{err}
		}
		return nil, &LoginError{Err: err}
	}
	return db, nil
}

// LoginError is Open's error when the stored account is refused or cannot
// connect. Err is the driver's error (a *mysql.MySQLError when the server
// answered).
type LoginError struct{ Err error }

func (e *LoginError) Error() string {
	if errors.Is(e.Err, errListenerRefused) {
		return e.Err.Error() // its exit stands first
	}
	return "login MySQL gagal: " + e.Err.Error()
}
func (e *LoginError) Unwrap() error { return e.Err }

// notConnectedError is ErrNotConnected (its text, errors.Is) that keeps the
// root login's own error for errors.As.
type notConnectedError struct{ err error }

func (e notConnectedError) Error() string        { return ErrNotConnected.Error() }
func (e notConnectedError) Is(target error) bool { return target == ErrNotConnected }
func (e notConnectedError) Unwrap() error        { return e.err }

// Server errors that refuse a login: ER_ACCESS_DENIED_ERROR and
// ER_ACCESS_DENIED_NO_PASSWORD_ERROR (auth_socket for another OS user).
const (
	errAccessDenied           = 1045
	errAccessDeniedNoPassword = 1698
)

// ServerAnswered reports whether err holds an error packet from the MySQL
// server (*drv.MySQLError): MySQL accepted the connection and answered,
// refusing the login or a statement. A server that is not running, a
// missing socket or a timeout is not one.
func ServerAnswered(err error) bool {
	var me *drv.MySQLError
	return errors.As(err, &me)
}

// LoginRefused reports whether err is the server refusing a login (1045,
// 1698): the server answered, so it is up, but the account does not work.
func LoginRefused(err error) bool {
	var me *drv.MySQLError
	return errors.As(err, &me) && (me.Number == errAccessDenied || me.Number == errAccessDeniedNoPassword)
}

// openWith connects with p (localConnector) and pings. The error is the
// driver's own, so callers can read its *drv.MySQLError, or the refusal of a
// listener that is not MySQL's (checkListener).
func openWith(ctx context.Context, l Layout, p proto.ConnectParams) (*sql.DB, error) {
	conn, err := localConnector(l, p)
	if err != nil {
		return nil, err
	}
	return openConnector(ctx, conn)
}

// openConfig is openWith for a configuration of the caller's own.
func openConfig(ctx context.Context, cfg *drv.Config) (*sql.DB, error) {
	conn, err := newSafeConnector(cfg)
	if err != nil {
		return nil, err
	}
	return openConnector(ctx, conn)
}

func openConnector(ctx context.Context, conn driver.Connector) (*sql.DB, error) {
	db := sql.OpenDB(conn)
	db.SetMaxOpenConns(maxOpenConns)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
