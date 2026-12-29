package mysql

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/pki"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// MySQL's server certificate from the panel's MySQL CA. mysql.tlsRequest
// makes a key and a CSR, the panel signs it, and mysql.tlsInstall installs
// the certificate and has MySQL load it without a restart. mysql.tlsTrust
// only stores the CA, for a replica that verifies its source.
//
// Everything lives in TLSDir, inside the data directory so that mysqld may
// read it under AppArmor or SELinux: the directory 0700 and the files 0600,
// owned by the data directory's owner (the MySQL service user).

const (
	tlsDirName  = "dbpanel-tls"
	tlsKeyFile  = "server.key"
	tlsCertFile = "server.crt"
	tlsCAFile   = "mysql-ca.crt"
	tlsNew      = ".new"
	tlsPrev     = ".prev"

	// maxPEMLen bounds a certificate taken from the panel.
	maxPEMLen = 64 << 10
	// maxCAPathLen is the longest SOURCE_SSL_CA MySQL accepts.
	maxCAPathLen = 511
	// tlsCheckTimeout bounds the connection that checks a new certificate.
	tlsCheckTimeout = 10 * time.Second
)

// TLSDir is the directory of the MySQL server's panel certificate, key and
// CA: <datadir>/dbpanel-tls.
func TLSDir(l Layout) string { return filepath.Join(l.DataDir, tlsDirName) }

func (d *Driver) registerTLS(reg *commands.Registry) {
	reg.Register("mysql.tlsRequest", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := d.allow("mysql.tlsRequest", nil); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		d.tlsMu.Lock()
		defer d.tlsMu.Unlock()
		res, err := requestTLS(h.Layout())
		if err != nil {
			err, _ = withUnsavedTLS(ctx, h, err)
			return nil, err
		}
		d.log("mysql tls key created", "dir", TLSDir(h.Layout()))
		return res, nil
	})

	reg.Register("mysql.tlsInstall", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.TLSInstallParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.UnchangedError{Err: &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}}
		}
		var in tlsInstall
		var err error
		if p.CheckOnly {
			in.verifyHost, err = validateVerifyHost(p.VerifyHost)
		} else {
			in, err = validateTLSInstall(&p)
		}
		if err != nil {
			return nil, &commands.UnchangedError{Err: err}
		}
		if err := d.allow("mysql.tlsInstall", p); err != nil {
			return nil, &commands.UnchangedError{Err: err}
		}
		h, err := d.host()
		if err != nil {
			return nil, &commands.UnchangedError{Err: err}
		}
		d.tlsMu.Lock()
		defer d.tlsMu.Unlock()
		if p.CheckOnly {
			res, err := checkInstalledTLS(ctx, h, d.Creds, in.verifyHost)
			if err != nil {
				if d.Logger != nil {
					d.Logger.Warn("mysql tls check failed", "verify_host", p.VerifyHost, "err", err)
				}
				return nil, err
			}
			return res, nil
		}
		res, err := installTLS(ctx, h, d.Creds, in)
		if err != nil {
			var moved certMovedError
			restored := !errors.As(err, &moved)
			err, quiet := withUnsavedTLS(ctx, h, err)
			if d.Logger != nil {
				d.Logger.Warn("mysql tls install failed", "verify_host", p.VerifyHost, "err", err)
			}
			if restored && quiet {
				return nil, &commands.UnchangedError{Err: err}
			}
			return nil, err
		}
		d.log("mysql tls installed", "serial", res.Serial, "not_after", res.NotAfter, "verify_host", p.VerifyHost)
		return res, nil
	})

	reg.Register("mysql.tlsTrust", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.TLSTrustParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		ca, err := parseCA(p.CAPEM)
		if err != nil {
			return nil, err
		}
		if err := d.allow("mysql.tlsTrust", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		d.tlsMu.Lock()
		defer d.tlsMu.Unlock()
		path, err := trustTLS(h.Layout(), ca.pem)
		if err != nil {
			return nil, err
		}
		d.log("mysql tls ca stored", "path", path)
		return proto.TLSTrustResult{CAPath: path}, nil
	})
}

// validateVerify checks the CA file of a verified connection to a master
// (every such connection is verified, refuseUnverified): it needs ssl and
// an absolute, clean path MySQL takes (no quote, backslash or control
// character, so it is the same literal in SQL and in an option file).
func validateVerify(ssl bool, ca *string) error {
	bad := func(format string, args ...any) error { return &commands.ParamError{Msg: fmt.Sprintf(format, args...)} }
	switch {
	case !ssl:
		return bad("verifikasi sertifikat master butuh SSL")
	case *ca == "":
		return bad("verifikasi sertifikat master butuh berkas CA (ssl_ca)")
	case !filepath.IsAbs(*ca) || filepath.Clean(*ca) != *ca:
		return bad("berkas CA harus path absolut: %q", *ca)
	case len(*ca) > maxCAPathLen:
		return bad("path berkas CA paling panjang %d karakter", maxCAPathLen)
	case strings.ContainsAny(*ca, `'"\`) || strings.ContainsFunc(*ca, unicode.IsControl):
		return bad("path berkas CA tidak boleh berisi tanda kutip, backslash atau karakter kontrol: %q", *ca)
	}
	return nil
}

// parsedCert is a certificate taken from the panel, with its PEM.
type parsedCert struct {
	cert *x509.Certificate
	pem  []byte
}

// parseCertPEM parses s: exactly one CERTIFICATE block and nothing else.
func parseCertPEM(s, what string) (parsedCert, error) {
	bad := func(format string, args ...any) error {
		return &commands.ParamError{Msg: what + " " + fmt.Sprintf(format, args...)}
	}
	if len(s) > maxPEMLen {
		return parsedCert{}, bad("terlalu besar")
	}
	block, rest := pem.Decode([]byte(s))
	if block == nil || block.Type != "CERTIFICATE" {
		return parsedCert{}, bad("bukan PEM CERTIFICATE")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return parsedCert{}, bad("berisi lebih dari satu blok PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return parsedCert{}, bad("tidak valid: %v", err)
	}
	return parsedCert{cert: cert, pem: pem.EncodeToMemory(block)}, nil
}

// parseCA parses a CA certificate.
func parseCA(s string) (parsedCert, error) {
	ca, err := parseCertPEM(s, "CA MySQL")
	if err != nil {
		return ca, err
	}
	if !ca.cert.IsCA || !ca.cert.BasicConstraintsValid {
		return ca, &commands.ParamError{Msg: "CA MySQL bukan sertifikat CA"}
	}
	return ca, nil
}

// tlsInstall is a validated mysql.tlsInstall.
type tlsInstall struct {
	cert, ca   parsedCert
	verifyHost string
	// onDisk: cert and ca were read from the installed files (check_only),
	// not sent by the panel.
	onDisk bool
}

// The agent's words for a served certificate that is not proven. The panel
// shows them as the cause; each is quoted in README.md and in
// web/templates/panduan.html.
const (
	// textCheckNoDataDir is P617.
	textCheckNoDataDir = "direktori data MySQL tidak diketahui"
	// textCheckOpenDataDir is P618, before the system's error.
	textCheckOpenDataDir = "direktori data MySQL tidak bisa dibuka"
	// textCheckAbsent is P619.
	textCheckAbsent = "berkas sertifikat MySQL panel tidak ada di server ini"
	// textCheckIncomplete is P620, before the system's error.
	textCheckIncomplete = "berkas sertifikat MySQL panel tidak lengkap di server ini"
	// textCheckUnread is P621, before the system's error.
	textCheckUnread = "berkas sertifikat MySQL panel tidak bisa dibaca"
	// textCheckNotDir is P622: the path.
	textCheckNotDir = "%s bukan direktori"
	// textCheckBadCert is P623, before the parser's words.
	textCheckBadCert = "berkas sertifikat MySQL panel di server ini bukan sertifikat yang sah"
	// textCheckKey is P624.
	textCheckKey = "kunci MySQL terpasang tidak cocok dengan sertifikat terpasang"
	// textCheckVars is P625: the directory.
	textCheckVars = "ssl_ca, ssl_cert atau ssl_key MySQL tidak menunjuk ke berkas di %s"
	// textCheckOtherSerial is P626: the serial served and the installed.
	textCheckOtherSerial = "MySQL menyajikan sertifikat bernomor seri %s, bukan %s yang terpasang di server ini"
	// textCheckOtherBytes is P627: the serial served.
	textCheckOtherBytes = "MySQL menyajikan sertifikat bernomor seri %s yang isinya berbeda dari yang terpasang di server ini"
	// textServedNone is P628.
	textServedNone = "MySQL tidak menyajikan sertifikat"
	// textServedFail is P629: the address checked, before the error.
	textServedFail = "sambungan baru dengan verifikasi sertifikat untuk %s gagal"
	// textServedNoTLS is P630.
	textServedNoTLS = "sambungan tidak memakai TLS"
	// textTLSVarsUnread is P631, before MySQL's error.
	textTLSVarsUnread = "baca pengaturan TLS MySQL"
)

// validateTLSInstall checks p: a server certificate the CA signed, the CA,
// and the name to check the served certificate against.
func validateTLSInstall(p *proto.TLSInstallParams) (tlsInstall, error) {
	var in tlsInstall
	var err error
	if in.cert, err = parseCertPEM(p.CertPEM, "sertifikat MySQL"); err != nil {
		return in, err
	}
	if in.ca, err = parseCA(p.CAPEM); err != nil {
		return in, err
	}
	if in.cert.cert.IsCA {
		return in, &commands.ParamError{Msg: "sertifikat MySQL adalah sertifikat CA, bukan sertifikat server"}
	}
	if _, ok := in.cert.cert.PublicKey.(*ecdsa.PublicKey); !ok {
		return in, &commands.ParamError{Msg: "sertifikat MySQL harus berkunci ECDSA"}
	}
	if err := in.cert.cert.CheckSignatureFrom(in.ca.cert); err != nil {
		return in, &commands.ParamError{Msg: "sertifikat MySQL tidak ditandatangani CA yang dikirim: " + err.Error()}
	}
	in.verifyHost, err = validateVerifyHost(p.VerifyHost)
	return in, err
}

// validateVerifyHost is the name a served certificate is checked against.
func validateVerifyHost(host string) (string, error) {
	host = strings.TrimSpace(host)
	if !sourceHostRe.MatchString(host) || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return "", &commands.ParamError{Msg: fmt.Sprintf("host verifikasi tidak valid: %q", host)}
	}
	return host, nil
}

// tlsOwner is the uid and gid of the data directory, which the TLS files
// get: mysqld runs as that user and must read them.
type tlsOwner struct{ uid, gid int }

func ownerOf(fi os.FileInfo, name string) (tlsOwner, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return tlsOwner{}, fmt.Errorf("pemilik %s tidak terbaca", name)
	}
	return tlsOwner{uid: int(st.Uid), gid: int(st.Gid)}, nil
}

// mine reports whether files this process creates already have o.
func (o tlsOwner) mine() bool { return o.uid == os.Geteuid() && o.gid == os.Getegid() }

// tlsFiles is TLSDir, opened once. The data directory belongs to the MySQL
// service user, who could swap dbpanel-tls for a symlink at any moment
// (SEC-58): every operation therefore goes through the directory's own
// descriptor (an *os.Root, which never leaves it, and fchmod/fchown),
// never through a path. path is only for messages and for MySQL.
type tlsFiles struct {
	path  string
	root  *os.Root
	owner tlsOwner
}

// openTLSDir creates TLSDir(l) or makes the existing one a 0700 directory
// owned by the data directory's owner, and opens it. A symlink is refused.
// The caller closes it.
func openTLSDir(l Layout) (*tlsFiles, error) {
	if l.DataDir == "" {
		return nil, errors.New("direktori data MySQL tidak diketahui")
	}
	data, err := os.OpenRoot(l.DataDir)
	if err != nil {
		return nil, fmt.Errorf("buka direktori data MySQL: %w", err)
	}
	defer data.Close()
	fi, err := data.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("baca direktori data MySQL: %w", err)
	}
	owner, err := ownerOf(fi, l.DataDir)
	if err != nil {
		return nil, err
	}
	path := TLSDir(l)
	if err := data.Mkdir(tlsDirName, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("buat %s: %w", path, err)
	}
	if fi, err := data.Lstat(tlsDirName); err != nil {
		return nil, fmt.Errorf("baca %s: %w", path, err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("%s bukan direktori", path)
	}
	root, err := data.OpenRoot(tlsDirName)
	if err != nil {
		return nil, fmt.Errorf("buka %s: %w", path, err)
	}
	d := &tlsFiles{path: path, root: root, owner: owner}
	if err := d.fixDir(); err != nil {
		root.Close()
		return nil, err
	}
	return d, nil
}

// fixDir makes the opened directory 0700 and owned by d.owner, through its
// descriptor.
func (d *tlsFiles) fixDir() error {
	f, err := d.root.Open(".")
	if err != nil {
		return fmt.Errorf("buka %s: %w", d.path, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s bukan direktori", d.path)
	}
	if err := f.Chmod(0o700); err != nil {
		return fmt.Errorf("atur izin %s: %w", d.path, err)
	}
	if !d.owner.mine() {
		if err := f.Chown(d.owner.uid, d.owner.gid); err != nil {
			return fmt.Errorf("atur pemilik %s: %w", d.path, err)
		}
	}
	return nil
}

func (d *tlsFiles) Close() error { return d.root.Close() }

// join is the path of name in the directory, for messages and MySQL.
func (d *tlsFiles) join(name string) string { return filepath.Join(d.path, name) }

// write replaces name with data: a new temporary file (0600, owned by
// d.owner) renamed over it.
func (d *tlsFiles) write(name string, data []byte) error {
	fail := func(err error) error { return fmt.Errorf("tulis %s: %w", d.join(name), err) }
	var rnd [8]byte
	rand.Read(rnd[:]) // never fails (crypto/rand)
	tmp := "." + name + ".tmp-" + hex.EncodeToString(rnd[:])
	f, err := d.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail(err)
	}
	defer d.root.Remove(tmp) // no-op after the rename
	err = f.Chmod(0o600)
	if err == nil && !d.owner.mine() {
		err = f.Chown(d.owner.uid, d.owner.gid)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = d.root.Rename(tmp, name)
	}
	if err != nil {
		return fail(err)
	}
	return nil
}

// requestTLS makes a new ECDSA P-256 key in TLSDir(l)/server.key.new
// (replacing an earlier request's) and returns a CSR for it. The CSR names
// the host only in its subject, which the panel ignores; the key never
// leaves the directory.
func requestTLS(l Layout) (proto.TLSRequestResult, error) {
	var res proto.TLSRequestResult
	d, err := openTLSDir(l)
	if err != nil {
		return res, err
	}
	defer d.Close()
	res.Hostname, _ = os.Hostname()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return res, fmt.Errorf("buat kunci MySQL: %w", err)
	}
	keyPEM, err := pki.EncodeKey(key)
	if err != nil {
		return res, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: res.Hostname},
	}, key)
	if err != nil {
		return res, fmt.Errorf("buat CSR MySQL: %w", err)
	}
	if err := d.write(tlsKeyFile+tlsNew, keyPEM); err != nil {
		return res, err
	}
	res.CSRPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	return res, nil
}

// trustTLS stores caPEM as TLSDir(l)/mysql-ca.crt and returns its path.
// The same CA again changes nothing.
func trustTLS(l Layout, caPEM []byte) (string, error) {
	d, err := openTLSDir(l)
	if err != nil {
		return "", err
	}
	defer d.Close()
	path := d.join(tlsCAFile)
	if old, err := d.root.ReadFile(tlsCAFile); err == nil && bytes.Equal(old, caPEM) {
		return path, nil
	}
	return path, d.write(tlsCAFile, caPEM)
}

// keyMatches reports whether keyPEM (an EC PRIVATE KEY) is the private key
// of cert.
func keyMatches(keyPEM []byte, cert *x509.Certificate) bool {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return false
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return false
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	return ok && pub.Equal(key.Public())
}

// tlsVars are MySQL's ssl_ca, ssl_cert and ssl_key (NULL when unset).
type tlsVars struct{ ca, cert, key sql.NullString }

func readTLSVars(ctx context.Context, db *sql.DB) (tlsVars, error) {
	var v tlsVars
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.ssl_ca, @@GLOBAL.ssl_cert, @@GLOBAL.ssl_key").Scan(&v.ca, &v.cert, &v.key); err != nil {
		return v, fmt.Errorf(textTLSVarsUnread+": %w", err)
	}
	return v, nil
}

// setTLSVars sets v with SET scope (GLOBAL or PERSIST).
func setTLSVars(ctx context.Context, db *sql.DB, scope string, v tlsVars) error {
	q := "SET " + scope + " ssl_ca = ?, " + scope + " ssl_cert = ?, " + scope + " ssl_key = ?"
	if _, err := db.ExecContext(ctx, q, v.ca, v.cert, v.key); err != nil {
		return fmt.Errorf("SET %s ssl_ca/ssl_cert/ssl_key: %w", scope, err)
	}
	return nil
}

// textTLSSettingsNotRestored is P897, the agent's words before an install's
// failure after which the saved certificate settings are not seen to be as
// they were: what could not be shown.
const textTLSSettingsNotRestored = "pengaturan sertifikat yang disimpan MySQL belum terbukti kembali seperti semula (%s), " +
	"jadi MySQL yang dimulai ulang bisa memakai pengaturan sertifikat yang lain, atau menyala tanpa TLS; " +
	"pemasangan yang berhasil membetulkannya (tekan Ulangi)"

// tlsNames are the settings an install sets.
var tlsNames = []string{"ssl_ca", "ssl_cert", "ssl_key"}

// tlsSettings are what a failed install has to leave as it found it.
type tlsSettings struct {
	global tlsVars
	// held are the values MySQL holds to write with its next SET PERSIST
	// (persisted_variables), which a SET PERSIST that could not write its
	// file changes all the same.
	held    map[string]string
	heldErr error
	// stored are those in mysqld-auto.cnf.
	stored    map[string]string
	storedErr error
}

func readTLSSettings(ctx context.Context, db *sql.DB, global tlsVars) tlsSettings {
	s := tlsSettings{global: global}
	s.held, s.heldErr = readHeldTLS(ctx, db)
	s.stored, s.storedErr = readStoredTLS(ctx, db)
	return s
}

// readHeldTLS are the ssl_* rows of persisted_variables. With
// performance_schema off the table is empty whatever MySQL holds.
func readHeldTLS(ctx context.Context, db *sql.DB) (map[string]string, error) {
	var on bool
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.performance_schema").Scan(&on); err != nil {
		return nil, fmt.Errorf("baca performance_schema: %w", err)
	}
	if !on {
		return nil, errors.New("performance_schema mati")
	}
	rows, err := db.QueryContext(ctx, "SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables "+
		"WHERE VARIABLE_NAME IN ('ssl_ca', 'ssl_cert', 'ssl_key')")
	if err != nil {
		return nil, fmt.Errorf("baca persisted_variables: %w", err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, fmt.Errorf("baca persisted_variables: %w", err)
		}
		held[strings.ToLower(name)] = value
	}
	return held, rows.Err()
}

// tlsResetStmts are tlsNames' RESET PERSIST statements, written out so that
// the scan of RESET PERSIST statements reads each variable.
var tlsResetStmts = map[string]string{
	"ssl_ca":   "RESET PERSIST IF EXISTS ssl_ca",
	"ssl_cert": "RESET PERSIST IF EXISTS ssl_cert",
	"ssl_key":  "RESET PERSIST IF EXISTS ssl_key",
}

// restoreTLSSettings takes back what a SET PERSIST of the install left, and
// sets the GLOBAL values of before again. An error says what is not seen to
// be as before. The statements' own errors are not the answer (measured on
// 8.0.46 and 9.7.4): a SET PERSIST that cannot write its file fails and
// still changes what MySQL holds, and a RESET PERSIST then succeeds without
// touching the file. Only what is read afterwards counts.
func restoreTLSSettings(ctx context.Context, db *sql.DB, before tlsSettings) error {
	if before.heldErr != nil {
		return before.heldErr
	}
	now, err := readHeldTLS(ctx, db)
	if err != nil {
		return err
	}
	changed := false
	for _, name := range tlsNames {
		want, had := before.held[name]
		got, has := now[name]
		switch {
		case had == has && want == got:
			continue
		case had:
			db.ExecContext(ctx, "SET PERSIST "+name+" = ?", want)
		default:
			db.ExecContext(ctx, tlsResetStmts[name])
		}
		changed = true
	}
	if changed {
		// SET PERSIST set the GLOBAL value too.
		if err := setTLSVars(ctx, db, "GLOBAL", before.global); err != nil {
			return err
		}
	}
	after := readTLSSettings(ctx, db, before.global)
	switch global, err := readTLSVars(ctx, db); {
	case err != nil:
		return err
	case global != before.global:
		return errors.New("nilai ssl_ca, ssl_cert atau ssl_key yang berlaku berbeda")
	case after.heldErr != nil:
		return after.heldErr
	case !maps.Equal(after.held, before.held):
		return errors.New("nilai yang dipegang MySQL berbeda")
	case before.storedErr != nil:
		return before.storedErr
	case after.storedErr != nil:
		return after.storedErr
	case !maps.Equal(after.stored, before.stored):
		return errors.New("isi mysqld-auto.cnf berbeda")
	}
	return nil
}

// panelPathsHeld says whether MySQL already held or stored one of the panel's
// paths (installed) while another value was in force before the install: a
// failed install under older code leaves that, and putting everything back as
// it was does not mend it.
func panelPathsHeld(before tlsSettings, installed tlsVars) error {
	g := before.global
	for name, v := range map[string][2]sql.NullString{
		"ssl_ca": {g.ca, installed.ca}, "ssl_cert": {g.cert, installed.cert}, "ssl_key": {g.key, installed.key},
	} {
		inForce, panel := v[0], v[1].String
		if (before.held[name] == panel || before.stored[name] == panel) && panel != "" && inForce.String != panel {
			// P950.
			return errors.New("sebelum pemasangan ini pun MySQL sudah menyimpan berkas sertifikat panel yang tidak sedang dipakainya")
		}
	}
	return nil
}

// rotation is the renames of one install, undone in reverse on failure.
type rotation struct {
	d    *tlsFiles
	done []rotated
}

type rotated struct {
	name    string
	hadPrev bool // name existed and was moved to name.prev
}

// swap moves name to name.prev (when it exists) and name.new to name.
func (r *rotation) swap(name string) error {
	root, path := r.d.root, r.d.join(name)
	hadPrev := false
	if _, err := root.Lstat(name); err == nil {
		if err := root.Rename(name, name+tlsPrev); err != nil {
			return fmt.Errorf("simpan %s lama: %w", path, err)
		}
		hadPrev = true
	}
	if err := root.Rename(name+tlsNew, name); err != nil {
		if hadPrev {
			_ = root.Rename(name+tlsPrev, name)
		}
		return fmt.Errorf("pasang %s: %w", path, err)
	}
	r.done = append(r.done, rotated{name: name, hadPrev: hadPrev})
	return nil
}

// undo puts every swapped file back: name returns to name.new, name.prev to
// name. It returns the first error and keeps going.
func (r *rotation) undo() error {
	var first error
	for i := len(r.done) - 1; i >= 0; i-- {
		name := r.done[i].name
		err := r.d.root.Rename(name, name+tlsNew)
		if err == nil && r.done[i].hadPrev {
			err = r.d.root.Rename(name+tlsPrev, name)
		}
		if err != nil && first == nil {
			first = err
		}
	}
	r.done = nil
	return first
}

// errMySQLUnasked marks a failure to ask MySQL itself, as against a failure
// to read what a MySQL that answered keeps on disk.
var errMySQLUnasked = errors.New("MySQL tidak menjawab")

// tlsSaved reports whether a restart of MySQL would load the files of
// TLSDir(l): mysqld-auto.cnf, in the data directory the running server
// names, holds all three settings with those paths. No file is nothing
// saved: a server that never stored a value has none (measured on 8.0.46
// and 9.7.4). Anything else that keeps the file from being read is an
// error: the answer is then unknown, not "not saved".
// performance_schema.persisted_variables is not read: after a SET PERSIST
// that could not write the file it shows the value all the same (measured
// on both).
func tlsSaved(ctx context.Context, db *sql.DB, l Layout) (bool, error) {
	stored, err := readStoredTLS(ctx, db)
	if err != nil {
		return false, err
	}
	want := installedVars(l)
	return stored["ssl_ca"] == want.ca.String && stored["ssl_cert"] == want.cert.String && stored["ssl_key"] == want.key.String, nil
}

// readStoredTLS are the ssl_* settings mysqld-auto.cnf holds, by name.
func readStoredTLS(ctx context.Context, db *sql.DB) (map[string]string, error) {
	var datadir string
	if err := db.QueryRowContext(ctx, "SELECT @@global.datadir").Scan(&datadir); err != nil {
		return nil, fmt.Errorf("%w: baca datadir: %w", errMySQLUnasked, err)
	}
	if datadir == "" {
		return nil, errors.New("datadir MySQL kosong")
	}
	path := filepath.Join(datadir, autoCnfFile)
	b, err := readTail(path, autoCnfMax+1)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return map[string]string{}, nil
	case err != nil:
		return nil, fmt.Errorf("baca %s: %w", path, err)
	case len(b) > autoCnfMax:
		return nil, fmt.Errorf("baca %s: lebih dari %d byte", path, autoCnfMax)
	}
	// Sections of stored variables, by name; "Version" is not one.
	var file map[string]json.RawMessage
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("baca %s: %w", path, err)
	}
	stored := map[string]string{}
	for _, raw := range file {
		var section map[string]json.RawMessage
		if json.Unmarshal(raw, &section) != nil {
			continue
		}
		for _, name := range []string{"ssl_ca", "ssl_cert", "ssl_key"} {
			r, ok := section[name]
			if !ok {
				continue
			}
			var v autoCnfVar
			if err := json.Unmarshal(r, &v); err != nil {
				return nil, fmt.Errorf("baca %s di %s: %w", name, path, err)
			}
			stored[name] = v.Value
		}
	}
	return stored, nil
}

// tlsUnsaved reports whether MySQL behind db is set to the panel's files
// while a restart would load something else. An error is "unknown".
func tlsUnsaved(ctx context.Context, db *sql.DB, l Layout) (bool, error) {
	vars, err := readTLSVars(ctx, db)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errMySQLUnasked, err)
	}
	if vars != installedVars(l) {
		return false, nil
	}
	saved, err := tlsSaved(ctx, db, l)
	return err == nil && !saved, err
}

// withUnsavedTLS puts in front of the failure of a certificate command
// what a restart of MySQL would do, when that is not what the failure says
// by itself: tlsUnsaved holds, whichever attempt left it so, or it could not
// be asked. The panel words the job from it, and nothing else remembers an
// earlier attempt's. The state comes first, as the message may be cut at its
// end. quiet reports that MySQL answered and there is nothing to add.
func withUnsavedTLS(ctx context.Context, h Host, cause error) (_ error, quiet bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tlsCheckTimeout)
	defer cancel()
	unsaved := false
	db, err := openAdmin(ctx, h)
	if err == nil {
		defer db.Close()
		unsaved, err = tlsUnsaved(ctx, db, h.Layout())
	} else {
		err = fmt.Errorf("%w: %w", errMySQLUnasked, err)
	}
	var msg, why string
	switch {
	case errors.Is(err, errMySQLUnasked):
		msg = proto.PhraseMySQLUnasked + ", jadi apakah pengaturan sertifikatnya sudah tersimpan belum diketahui. Sebab: "
		// Not the marker: only what the driver or the login said.
		if said := strings.TrimPrefix(err.Error(), errMySQLUnasked.Error()+": "); !strings.Contains(cause.Error(), said) {
			why = " (pemeriksaan: " + said + ")"
		}
	case err != nil:
		msg = "agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL sudah tersimpan, jadi " +
			proto.PhraseCertSaveUnknown + ". Sebab: "
		if !strings.Contains(cause.Error(), err.Error()) {
			why = " (pemeriksaan: " + err.Error() + ")"
		}
	case unsaved:
		msg = "MySQL sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan, jadi " +
			proto.PhraseNewCertUnsaved + ". Sebab: "
	default:
		return cause, true
	}
	if pe, ok := errors.AsType[*commands.ParamError](cause); ok {
		return &commands.ParamError{Msg: msg + pe.Msg + why}, false
	}
	return fmt.Errorf("%s%w%s", msg, cause, why), false
}

// installedVars are ssl_ca, ssl_cert and ssl_key pointing at the files of
// TLSDir(l).
func installedVars(l Layout) tlsVars {
	at := func(name string) sql.NullString {
		return sql.NullString{String: filepath.Join(TLSDir(l), name), Valid: true}
	}
	return tlsVars{ca: at(tlsCAFile), cert: at(tlsCertFile), key: at(tlsKeyFile)}
}

// checkInstalledTLS is mysql.tlsInstall with check_only: it writes nothing
// and changes no variable. MySQL's ssl_ca, ssl_cert and ssl_key must point at
// the installed files, the installed key must be the installed certificate's,
// and a new connection must be served that certificate, verified against the
// installed CA for verifyHost. Anything else is an error.
func checkInstalledTLS(ctx context.Context, h Host, creds CredentialStore, verifyHost string) (proto.TLSInstallResult, error) {
	var res proto.TLSInstallResult
	l := h.Layout()
	if l.DataDir == "" {
		return res, errors.New(textCheckNoDataDir)
	}
	// Opened without openTLSDir, which creates and repairs the directory.
	data, err := os.OpenRoot(l.DataDir)
	if err != nil {
		return res, fmt.Errorf(textCheckOpenDataDir+": %w", err)
	}
	defer data.Close()
	if fi, err := data.Lstat(tlsDirName); errors.Is(err, os.ErrNotExist) {
		return res, errors.New(textCheckAbsent)
	} else if err != nil {
		return res, fmt.Errorf(textCheckUnread+": %w", err)
	} else if !fi.IsDir() {
		return res, fmt.Errorf(textCheckNotDir, TLSDir(l))
	}
	root, err := data.OpenRoot(tlsDirName)
	if err != nil {
		return res, fmt.Errorf(textCheckUnread+": %w", err)
	}
	defer root.Close()
	var files [3][]byte
	for i, name := range []string{tlsCertFile, tlsCAFile, tlsKeyFile} {
		if files[i], err = root.ReadFile(name); err != nil {
			return res, fmt.Errorf(textCheckIncomplete+": %w", err)
		}
	}
	in := tlsInstall{verifyHost: verifyHost, onDisk: true}
	if in.cert, err = parseCertPEM(string(files[0]), "sertifikat MySQL terpasang"); err != nil {
		return res, fmt.Errorf(textCheckBadCert+": %w", err)
	}
	if in.ca, err = parseCA(string(files[1])); err != nil {
		return res, fmt.Errorf(textCheckBadCert+": %w", err)
	}
	if !keyMatches(files[2], in.cert.cert) {
		return res, errors.New(textCheckKey)
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	vars, err := readTLSVars(ctx, db)
	if err != nil {
		return res, err
	}
	if want := installedVars(l); vars != want {
		return res, fmt.Errorf(textCheckVars, TLSDir(l))
	}
	if res.Serial, err = checkServedCert(ctx, l, creds, in); err != nil {
		return res, err
	}
	res.NotAfter = in.cert.cert.NotAfter
	res.Reloaded = true
	return res, nil
}

// installTLS installs in's certificate for the key mysql.tlsRequest made
// (server.key.new), or for the installed key when there is no new one (the
// CA signed the same key again). The certificate and the CA go to
// server.crt and mysql-ca.crt, the previous files to *.prev; MySQL's
// ssl_ca, ssl_cert and ssl_key are pointed at them and ALTER INSTANCE
// RELOAD TLS loads them. A fresh connection then has to see this
// certificate, verified against the CA for in.verifyHost, before the
// settings are persisted. Any failure after the files moved puts the
// previous files and settings back and reloads them, so MySQL keeps
// serving what it served before; see rollbackTLS for a previous
// certificate MySQL will not load again.
//
// The check connection goes over the socket (TLS works there too, and no
// account's host part or bind_address gets in the way) with the stored
// admin account, or root without a password when none is stored. A login
// the server refuses still proves the certificate: the refusal comes after
// the TLS handshake.
func installTLS(ctx context.Context, h Host, creds CredentialStore, in tlsInstall) (proto.TLSInstallResult, error) {
	var res proto.TLSInstallResult
	l := h.Layout()
	d, err := openTLSDir(l)
	if err != nil {
		return res, err
	}
	defer d.Close()
	keyName := tlsKeyFile + tlsNew
	keyPEM, err := d.root.ReadFile(keyName)
	if errors.Is(err, os.ErrNotExist) {
		keyName = tlsKeyFile
		keyPEM, err = d.root.ReadFile(keyName)
		if errors.Is(err, os.ErrNotExist) {
			return res, &commands.ParamError{Msg: "belum ada kunci MySQL di server ini; jalankan mysql.tlsRequest dulu"}
		}
	}
	if err != nil {
		return res, fmt.Errorf("baca kunci MySQL: %w", err)
	}
	if !keyMatches(keyPEM, in.cert.cert) {
		return res, &commands.ParamError{Msg: "sertifikat MySQL tidak cocok dengan kunci yang dibuat server ini (" + keyName + "); minta sertifikat baru"}
	}

	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	old, err := readTLSVars(ctx, db)
	if err != nil {
		return res, err
	}
	installed := installedVars(l)
	if err := refuseClientCertAccounts(ctx, db, old, installed.ca.String); err != nil {
		return res, err
	}

	if err := d.write(tlsCertFile+tlsNew, in.cert.pem); err != nil {
		return res, err
	}
	if err := d.write(tlsCAFile+tlsNew, in.ca.pem); err != nil {
		d.root.Remove(tlsCertFile + tlsNew)
		return res, err
	}
	// Read before anything changes, for the rollback.
	before := readTLSSettings(ctx, db, old)
	rot := &rotation{d: d}
	names := []string{tlsCertFile, tlsCAFile}
	if keyName != tlsKeyFile {
		names = append(names, tlsKeyFile)
	}

	var served string
	// loaded: the reload of the new certificate may have taken effect. An
	// error MySQL answered the statement with means it did not.
	loaded := false
	err = func() error {
		for _, name := range names {
			if err := rot.swap(name); err != nil {
				return err
			}
		}
		if err := setTLSVars(ctx, db, "GLOBAL", installed); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "ALTER INSTANCE RELOAD TLS"); err != nil {
			var refused *drv.MySQLError
			loaded = !errors.As(err, &refused)
			return fmt.Errorf("MySQL menolak memuat sertifikat baru (ALTER INSTANCE RELOAD TLS): %w", err)
		}
		loaded = true
		serial, err := checkServedCert(ctx, l, creds, in)
		if err != nil {
			return err
		}
		served = serial
		return setTLSVars(ctx, db, "PERSIST", installed)
	}()
	if err != nil {
		return res, rollbackTLS(context.WithoutCancel(ctx), db, l, rot, before, installed, loaded, err)
	}
	// The certificate and CA are in place; nothing is left to undo. The
	// serial reported is the one MySQL was seen serving (SEC-63c), which
	// matchServedCert found equal to the certificate the panel sent.
	res.Serial = served
	res.NotAfter = in.cert.cert.NotAfter
	res.Reloaded = true
	return res, nil
}

// refusedAccountName is user@host as the client-certificate refusal lists
// it. A quote, comma, space, backslash or unprintable character is written
// as its code (\x27, \u202e): the panel's censor would take everything from
// a lone quote on, and the names must stay apart in the list.
func refusedAccountName(user, host string) string {
	var b strings.Builder
	for _, r := range user + "@" + host {
		switch {
		case r != '\'' && r != '"' && r != ',' && r != ' ' && r != '\\' && unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// refuseClientCertAccounts refuses an install that would change MySQL's
// ssl_ca while accounts log in with client certificates (REQUIRE X509,
// ISSUER, SUBJECT or CIPHER: MySQL asks a client certificate of a
// cipher-only account too, U-15): MySQL checks those against ssl_ca, and the panel's CA
// in its place would lock the applications out (I7). An unset ssl_ca, or
// the panel's own from an earlier install, is no change.
func refuseClientCertAccounts(ctx context.Context, db *sql.DB, old tlsVars, newCA string) error {
	if !old.ca.Valid || old.ca.String == "" || old.ca.String == newCA {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT user, host FROM mysql.user WHERE ssl_type IN ('X509', 'SPECIFIED')
		ORDER BY user, host`)
	if err != nil {
		return fmt.Errorf("baca akun bersertifikat klien: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var user, host string
		if err := rows.Scan(&user, &host); err != nil {
			return fmt.Errorf("baca akun bersertifikat klien: %w", err)
		}
		// Unquoted: the panel censors quoted literals, and these names are
		// what the operator has to act on.
		names = append(names, refusedAccountName(user, host))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("baca akun bersertifikat klien: %w", err)
	}
	if len(names) == 0 {
		return nil
	}
	return &commands.ParamError{Msg: fmt.Sprintf("akun %s "+proto.PhraseClientCertAccounts+" dengan ssl_ca "+
		"saat ini (%s); sertifikat MySQL panel mengganti ssl_ca sehingga aplikasi itu tidak bisa masuk lagi. "+
		"Sertifikat MySQL panel tidak dipasang di server ini (lihat README, Sertifikat klien MySQL)",
		strings.Join(names, ", "), old.ca.String)}
}

// errTLSRefused is MySQL's answer to ALTER INSTANCE RELOAD TLS for
// certificate files it will not load: 9.x for an expired or not yet valid
// certificate, which 8.0 loads.
const errTLSRefused = 3888

// certMovedError is a failed install that did not put the previous
// certificate back.
type certMovedError struct{ err error }

func (e certMovedError) Error() string { return e.err.Error() }
func (e certMovedError) Unwrap() error { return e.err }

// rollbackTLS undoes a failed install: the files, the settings, and the
// loaded certificate. cause is the install's error; the result says which
// certificate MySQL is on. When MySQL refuses to load the previous one
// again after the new one (loaded) took its place, undoing the files would
// only make the next restart change the certificate MySQL serves: the new
// one is put back instead (keepNewTLS).
func rollbackTLS(ctx context.Context, db *sql.DB, l Layout, rot *rotation, before tlsSettings, installed tlsVars, loaded bool, cause error) error {
	old := before.global
	defer func() {
		for _, name := range []string{tlsCertFile + tlsNew, tlsCAFile + tlsNew} {
			rot.d.root.Remove(name) // the key stays for another try
		}
	}()
	swapped := make([]string, 0, len(rot.done))
	for _, r := range rot.done {
		swapped = append(swapped, r.name)
	}
	var problems []string
	undone := true
	if err := rot.undo(); err != nil {
		undone = false
		problems = append(problems, "kembalikan berkas: "+err.Error())
	}
	if err := setTLSVars(ctx, db, "GLOBAL", old); err != nil {
		problems = append(problems, err.Error())
	} else if _, err := db.ExecContext(ctx, "ALTER INSTANCE RELOAD TLS"); err != nil {
		var refused *drv.MySQLError
		switch {
		case !loaded:
			// MySQL never let the previous certificate go.
		case undone && errors.As(err, &refused) && refused.Number == errTLSRefused:
			return certMovedError{keepNewTLS(ctx, db, rot, swapped, installed, cause, err)}
		default:
			problems = append(problems, "ALTER INSTANCE RELOAD TLS: "+err.Error())
		}
	}
	// The saved settings, also when something above failed.
	notRestored := restoreTLSSettings(ctx, db, before)
	if notRestored == nil {
		notRestored = panelPathsHeld(before, installed)
	}
	said := func(err error) error {
		if notRestored == nil {
			return err
		}
		// The state first: the message may be cut at its end.
		return certMovedError{fmt.Errorf(textTLSSettingsNotRestored+". %w", notRestored.Error(), err)}
	}
	if len(problems) > 0 {
		return certMovedError{said(fmt.Errorf("pasang sertifikat MySQL gagal: %v; "+proto.PhraseOldCertNotBack+" (%s), periksa TLS MySQL di server ini",
			cause, strings.Join(problems, "; ")))}
	}
	if unsaved, err := tlsUnsaved(ctx, db, l); unsaved || err != nil {
		// What is back may be the certificate an earlier attempt kept:
		// withUnsavedTLS says what is known, and it is not "the old one".
		return said(fmt.Errorf("pasang sertifikat MySQL gagal: %w", cause))
	}
	return said(fmt.Errorf("pasang sertifikat MySQL gagal, sertifikat lama dipakai lagi: %w", cause))
}

// keepNewTLS puts the new certificate's files and settings back, loads them
// and persists them, after MySQL refused (refusal) to load the previous
// ones. What MySQL serves, the files and the persisted settings then agree;
// when they cannot be persisted, withUnsavedTLS says what a restart does.
func keepNewTLS(ctx context.Context, db *sql.DB, rot *rotation, swapped []string, installed tlsVars, cause, refusal error) error {
	fail := func(err error) error {
		return fmt.Errorf("pasang sertifikat MySQL gagal: %v; "+proto.PhraseOldCertNotBack+" (%v; %w), periksa TLS MySQL di server ini",
			cause, refusal, err)
	}
	for _, name := range swapped {
		if err := rot.swap(name); err != nil {
			return fail(err)
		}
	}
	if err := setTLSVars(ctx, db, "GLOBAL", installed); err != nil {
		return fail(err)
	}
	if _, err := db.ExecContext(ctx, "ALTER INSTANCE RELOAD TLS"); err != nil {
		return fail(err)
	}
	// The state comes first: the message may be cut at its end. A persist
	// that failed here is what cause already says, or is added to it.
	unsaved := ""
	if err := setTLSVars(ctx, db, "PERSIST", installed); err != nil {
		unsaved = fmt.Sprintf("; menyimpan pengaturannya: %v", err)
	}
	return fmt.Errorf("pasang sertifikat MySQL gagal; MySQL tidak mau memuat sertifikat lama lagi, jadi "+
		proto.PhraseNewCertKept+" dan berkasnya dibiarkan terpasang. Sebab: %w (memuat sertifikat lama: %v)%s",
		cause, refusal, unsaved)
}

// matchServedCert checks the certificate MySQL served (peer, leaf first)
// against want, the certificate the panel sent (SEC-63c): the same serial
// number, then the same bytes. It returns the served serial as installTLS
// reports it (32 hex digits).
func matchServedCert(peer []*x509.Certificate, want *x509.Certificate) (string, error) {
	return compareServed(peer, want,
		"MySQL menyajikan sertifikat bernomor seri %s, bukan %s yang dikirim panel",
		"MySQL menyajikan sertifikat bernomor seri %s yang isinya berbeda dari yang dikirim panel")
}

// compareServed is matchServedCert with the words for another serial number
// and for the same number with other bytes.
func compareServed(peer []*x509.Certificate, want *x509.Certificate, otherSerial, otherBytes string) (string, error) {
	if len(peer) == 0 {
		return "", errors.New(textServedNone)
	}
	got := peer[0]
	serial := fmt.Sprintf("%032x", got.SerialNumber)
	if got.SerialNumber.Cmp(want.SerialNumber) != 0 {
		return "", fmt.Errorf(otherSerial, serial, fmt.Sprintf("%032x", want.SerialNumber))
	}
	if !got.Equal(want) {
		return "", fmt.Errorf(otherBytes, serial)
	}
	return serial, nil
}

// checkServedCert connects to the server as installTLS describes and
// checks that it serves in's certificate (matchServedCert), valid for
// in.verifyHost under in's CA. It returns the served serial.
func checkServedCert(ctx context.Context, l Layout, creds CredentialStore, in tlsInstall) (string, error) {
	pool := x509.NewCertPool()
	pool.AddCert(in.ca.cert)
	c := drv.NewConfig()
	c.User = "root"
	if creds != nil {
		if p, ok, err := creds.Load(); err == nil && ok {
			c.User, c.Passwd = p.User, p.Password
		}
	}
	if l.Socket != "" {
		c.Net, c.Addr = "unix", l.Socket
	} else {
		port := l.Port
		if port == 0 {
			port = 3306
		}
		c.Net, c.Addr = "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	c.Timeout, c.ReadTimeout, c.WriteTimeout = tlsCheckTimeout, tlsCheckTimeout, tlsCheckTimeout
	tagAgent(c)
	served := ""
	c.TLS = &tls.Config{
		RootCAs:    pool,
		ServerName: in.verifyHost,
		MinVersion: tls.VersionTLS12,
		// Runs after the chain and the name are verified.
		VerifyConnection: func(cs tls.ConnectionState) error {
			match := matchServedCert
			if in.onDisk {
				match = func(peer []*x509.Certificate, want *x509.Certificate) (string, error) {
					return compareServed(peer, want, textCheckOtherSerial, textCheckOtherBytes)
				}
			}
			serial, err := match(cs.PeerCertificates, in.cert.cert)
			if err != nil {
				return err
			}
			served = serial
			return nil
		},
	}
	conn, err := drv.NewConnector(c)
	if err != nil {
		return "", err
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	cctx, cancel := context.WithTimeout(ctx, tlsCheckTimeout)
	defer cancel()
	err = db.PingContext(cctx)
	if served != "" && (err == nil || LoginRefused(err)) {
		return served, nil
	}
	if err == nil {
		err = errors.New(textServedNoTLS)
	}
	return "", fmt.Errorf(textServedFail+": %w", in.verifyHost, err)
}
