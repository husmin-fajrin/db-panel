package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// sourceLoginTimeout bounds each login of mysql.testSourceLogin.
const sourceLoginTimeout = 10 * time.Second

// textSourceOddAnswer is P582: what the source said about itself is not
// something a MySQL server says. The words themselves are not shown.
const textSourceOddAnswer = "server sumber %s menjawab dengan nama host atau server_uuid yang tidak wajar; tidak ada yang diubah. Periksa server di alamat itu, lalu ulangi"

// maxSeenHostLen bounds the host part of USER().
const maxSeenHostLen = 255

// registerSourceLogin adds mysql.testSourceLogin: a replica's agent logs in
// to the replication source. Every connection is TLS verified against the
// CA in the parameters and the source's host, whatever they say otherwise. It needs no MySQL on
// this server, writes nothing and reads no pins.
func (d *Driver) registerSourceLogin(reg *commands.Registry) {
	reg.Register("mysql.testSourceLogin", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.TestSourceLoginParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if p.CAPEM == "" {
			return nil, &commands.ParamError{Msg: fmt.Sprintf(textSourceVerifyRequired, "mysql.testSourceLogin")}
		}
		// Source.Verify and Source.SSLCA are not read: the CA travels in
		// ca_pem, and the login below always verifies against it.
		p.Source.Verify, p.Source.SSLCA = false, ""
		if err := validatePeerAccount(&p.Source, "sumber"); err != nil {
			return nil, err
		}
		test := proto.PeerCred{Host: p.Source.Host, Port: p.Source.Port, User: p.TestUser, Password: p.TestPassword}
		if p.TestUser != "" {
			if err := validatePeerAccount(&test, "akun uji"); err != nil {
				return nil, err
			}
		}
		ca, err := parseCA(p.CAPEM)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		pool.AddCert(ca.cert)
		res, err := testSourceLogin(ctx, p.Source, test, pool)
		if err != nil {
			return nil, err
		}
		d.log("mysql source login tested", "source", peerKey(p.Source), "local_addr", res.LocalAddr,
			"seen_host", res.SeenHost, "test_ok", res.TestOK, "test_errno", res.TestErrno)
		return res, nil
	})
}

// testSourceLogin logs in as check, then as test when it names a user. The
// first failing is the error; the second failing is part of the result.
func testSourceLogin(ctx context.Context, check, test proto.PeerCred, pool *x509.CertPool) (proto.TestSourceLoginResult, error) {
	var res proto.TestSourceLoginResult
	secrets := []string{check.Password, test.Password}
	// login opens one verified connection and runs read on it. The
	// certificate has to name c.Host itself (Go's standard rule), as the
	// replication channel and the dump require: not peerIdentity, which
	// accepts a certificate of whatever answers at the address.
	login := func(c proto.PeerCred, wire *peerWire, read func(context.Context, *sql.Conn) error) error {
		ctx, cancel := context.WithTimeout(ctx, sourceLoginTimeout)
		defer cancel()
		conn, db, err := openPeerConnSecured(ctx, c, sourceLoginTimeout, wire, func(cfg *drv.Config) error {
			cfg.TLS = &tls.Config{RootCAs: pool, ServerName: c.Host, MinVersion: tls.VersionTLS12}
			return nil
		})
		if err != nil {
			return err
		}
		defer db.Close()
		defer conn.Close()
		if read == nil {
			return nil
		}
		return read(ctx, conn)
	}

	wire := &peerWire{}
	var seen string
	err := login(check, wire, func(ctx context.Context, conn *sql.Conn) error {
		var user string
		if err := conn.QueryRowContext(ctx, "SELECT USER(), @@global.server_uuid").Scan(&user, &res.ServerUUID); err != nil {
			return err
		}
		seen = user[strings.LastIndexByte(user, '@')+1:]
		return nil
	})
	if err != nil {
		return res, &commands.ParamError{Msg: peerKey(check) + ": " + loginCause(check, err, wire, secrets)}
	}
	if len(seen) > maxSeenHostLen || strings.ContainsFunc(seen, unicode.IsControl) || !gtidUUIDRe.MatchString(res.ServerUUID) {
		return res, &commands.ParamError{Msg: fmt.Sprintf(textSourceOddAnswer, peerKey(check))}
	}
	// A source that has just received the passwords could say them back.
	res.SeenHost = withoutSecrets(seen, secrets)
	res.ServerUUID = withoutSecrets(res.ServerUUID, secrets)
	local, ok := netip.AddrFromSlice(wire.localIP())
	if !ok {
		return res, errors.New("alamat lokal sambungan ke sumber tidak terbaca")
	}
	res.LocalAddr = local.Unmap().String()

	if test.User == "" {
		return res, nil
	}
	wire = &peerWire{}
	if err := login(test, wire, nil); err != nil {
		var me *drv.MySQLError
		if errors.As(err, &me) {
			res.TestErrno = int(me.Number)
			res.TestError = cutText(withoutSecrets(me.Error(), secrets), maxPeerErr)
		} else {
			res.TestError = loginCause(test, err, wire, secrets)
		}
		return res, nil
	}
	res.TestOK = true
	return res, nil
}

// loginCause is peerFail's cause of a failed login, for an error without the
// host:port: the error number, a fixed phrase for a certificate or TLS
// failure, else the driver's or the network's own text, cut and without
// secrets.
func loginCause(c proto.PeerCred, err error, wire *peerWire, secrets []string) string {
	var me *drv.MySQLError
	_, tlsFail := isCertError(err)
	if errors.As(err, &me) || tlsFail {
		return peerFail(c, err, wire).Cause
	}
	return cutText(withoutSecrets(err.Error(), secrets), maxPeerCause)
}

// withoutSecrets is s with every secret in it blanked. It runs before the
// text is cut, so no part of one is left at the end.
func withoutSecrets(s string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}
