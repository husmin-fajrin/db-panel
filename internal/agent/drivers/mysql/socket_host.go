package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"slices"
	"syscall"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The way into MySQL for root at the terminal while checkListener refuses
// the stored address: the socket of this machine's MySQL. The agent never
// takes it by itself.

// ListenerRefused reports whether err is checkListener's refusal: something
// answers MySQL's stored address that is not known to be MySQL.
func ListenerRefused(err error) bool { return errors.Is(err, errListenerRefused) }

// SocketHost is h with every login made over its layout's socket: as the
// stored account when root is false, else as root with password. Nothing is
// sent before the socket is known to belong to root or MySQL's account
// (SocketOwnerError otherwise). ok is false when h is not a Host this package
// made, or no account is stored.
func SocketHost(h Host, root bool, password string) (sock Host, ok bool, err error) {
	hh, ok := h.(*host)
	if !ok {
		return nil, false, nil
	}
	p := proto.ConnectParams{User: "root", Password: password}
	if !root {
		if hh.creds == nil {
			return nil, false, nil
		}
		stored, have, err := hh.creds.Load()
		if err != nil || !have {
			return nil, false, err
		}
		p = proto.ConnectParams{User: stored.User, Password: stored.Password}
	} else if password == "" {
		p.Password = hh.rootPassword
	}
	c := *hh
	c.socketLogin = &p
	return &c, true, nil
}

// SocketOwnerError is a login not made because the program on the socket
// is not known to be MySQL's: Account holds it, or Err is why it is not
// known.
type SocketOwnerError struct {
	Account string
	Err     error
}

func (e *SocketOwnerError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("pemilik soket tidak bisa dipastikan: %v", e.Err)
	}
	return "soket itu milik akun sistem " + e.Account
}

// openSocket logs in as p over l's socket, whose owner is checked on the very
// connection the login uses.
func openSocket(ctx context.Context, l Layout, p proto.ConnectParams) (*sql.DB, error) {
	cfg := driverConfig(p, l.Socket)
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		uid, err := socketPeer(c)
		if err == nil && (uid == 0 || slices.Contains(mysqlUIDs(l), uid)) {
			return c, nil
		}
		c.Close()
		if err != nil {
			return nil, &SocketOwnerError{Err: err}
		}
		return nil, &SocketOwnerError{Account: accountName(uid)}
	}
	db, err := openConfig(ctx, cfg)
	if err != nil {
		return nil, &LoginError{Err: err}
	}
	return db, nil
}

// socketPeer is the uid that listens on the unix socket c is connected to.
func socketPeer(c net.Conn) (uint32, error) {
	cred, err := peerCredentials(c)
	if err != nil {
		return 0, err
	}
	return cred.Uid, nil
}

// peerPID is the pid that listens on the unix socket c is connected to.
func peerPID(c net.Conn) (int, error) {
	cred, err := peerCredentials(c)
	if err != nil {
		return 0, err
	}
	return int(cred.Pid), nil
}

// peerCredentials is SO_PEERCRED of the unix socket connection c.
func peerCredentials(c net.Conn) (*syscall.Ucred, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil, errors.New("bukan sambungan soket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	return cred, nil
}
