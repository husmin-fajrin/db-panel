package mysql

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	// dumpProgressInterval is how often the bytes loaded are reported.
	dumpProgressInterval = time.Second
	// restoreTimeout bounds putting read-only back after the load.
	restoreTimeout = 30 * time.Second
)

// definerErrRe finds, in the mysql client's error, a load refused over a
// DEFINER: 1227 (the admin account may not name another user as definer)
// or 1449 (the definer does not exist).
var definerErrRe = regexp.MustCompile(`ERROR (1227|1449) `)

// errLoadEnded stops mysqldump's output once mysql no longer reads it.
var errLoadEnded = errors.New("mysql load ended")

// DumpFrom copies the master's databases into this server: mysqldump on the
// master, piped straight into mysql here with sql_log_bin=0. The local side
// logs in with the stored admin account (creds), the one Host.Open uses; a
// server without one is refused.
//
// Nothing local changes until both sides are proven to work: both option
// files are written, the local login is tried and a schema-only dry run of
// the same dump is read from the master (login, privileges, database
// names). Then a configured but stopped replica is stopped (a running one
// is refused), read-only is lifted until the load ends, and, in ON mode,
// the binary logs and GTID history are reset so the dump's SET
// @@GLOBAL.GTID_PURGED applies. A dump drops no database: DropExisting is
// refused (validateSnapshot); the panel uses mysql.dropDatabases.
//
// The real run takes a brief FLUSH TABLES WITH READ LOCK on the master
// until its consistent snapshot opens (mysqldump does so to read the GTID
// set); the trial run does not.
//
// The result's GTIDExecuted is the master's GTID set at the dump: in ON
// mode this server's gtid_executed after the load (the purged set); in
// COMMENTED mode (see dumpGTIDMode) the set in the dump's commented header,
// as this server keeps its own history.
//
// Outside a Driver the lift has a gate of its own on DefaultLiftLock.
func DumpFrom(j *jobs.Job, h Host, creds CredentialStore, p proto.SnapshotParams) (proto.SnapshotResult, error) {
	return dumpFrom(j, h, creds, p, nil, newLiftGate(DefaultLiftLock))
}

// dumpFrom is DumpFrom with the rebuild mark of the load (nil: none) and
// the driver's lift gate.
func dumpFrom(j *jobs.Job, h Host, creds CredentialStore, p proto.SnapshotParams, mark *loadMark, g *liftGate) (res proto.SnapshotResult, err error) {
	ctx := j.Context()
	if mark != nil {
		// A rebuild of a quarantined server: its candidate is master (2 s
		// lift, P425a, escalation P427).
		ctx = withLiftPlace(ctx, placeRebuildEnd)
	}
	start := time.Now()
	res = proto.SnapshotResult{Method: methodDump}
	local, err := storedAccount(creds)
	if err != nil {
		return res, err
	}
	l := h.Layout()
	dumpBin, err := findClientTool(l.MysqldPath, "mysqldump")
	if err != nil {
		return res, err
	}
	loadBin, err := findClientTool(l.MysqldPath, "mysql")
	if err != nil {
		return res, err
	}
	db, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()

	rs, err := refuseRunningReplica(ctx, db)
	if err != nil {
		return res, err
	}
	executed, err := localGTIDExecuted(ctx, db)
	if err != nil {
		return res, err
	}
	gtidMode := dumpGTIDMode(executed, rs != nil, p)
	// Resetting the binary logs (ON mode) on a server replicas read from
	// would break them.
	if gtidMode == "ON" {
		if err := refuseOnSource(ctx, db); err != nil {
			return res, err
		}
	}

	srcTLS := sourceTLS(p)
	srcFile, err := writeDefaultsFile(h, proto.ConnectParams{User: p.User, Password: p.Password, Host: p.Host, Port: p.Port}, "", 0, srcTLS)
	if err != nil {
		return res, err
	}
	defer os.Remove(srcFile)
	localFile, err := writeDefaultsFile(h, local, l.Socket, l.Port, clientTLS{})
	if err != nil {
		return res, err
	}
	defer os.Remove(localFile)
	args := dumpArgs(srcFile, p.Databases, gtidMode, srcTLS)
	if err := checkClients(ctx, h, loadBin, localFile, dumpBin, probeArgs(srcFile, p.Databases, srcTLS)); err != nil {
		return res, err
	}

	// A rebuild relies on the listing of databases before its load
	// (listBefore, which proves it again): an account whose listing cannot
	// be proved complete is refused before anything local changes.
	if mark != nil {
		if _, err := completeUserDatabases(ctx, db); err != nil {
			return res, err
		}
	}

	// read_only stays on during the load: an account that cannot write
	// past it is refused before anything local changes.
	if err := refuseWeakLoadAccount(ctx, db); err != nil {
		return res, err
	}

	// A rebuild's full dump records which databases the source has: listed
	// once now and again after the load (spec 5.3). A database here that is
	// on neither listing was not copied from it (loadCopy.notCopied).
	full := mark != nil && len(p.Databases) == 0
	if full {
		names, err := sourceDatabases(ctx, h, loadBin, srcFile, srcTLS)
		if err != nil {
			return res, fmt.Errorf("daftar database master baru tidak bisa dibaca; data di server ini belum diubah: %w", err)
		}
		mark.sourceSeen(names)
	}

	// From here on local data changes.
	if rs != nil {
		if _, err := db.ExecContext(ctx, "STOP REPLICA"); err != nil {
			return res, fmt.Errorf("STOP REPLICA: %w", err)
		}
	}
	hold, err := liftReadOnly(ctx, j.Logf, db, mark, g, liftLoad)
	if err != nil {
		return res, err
	}
	defer func() {
		// The put-back's failure is the job's (S6, Mn-4).
		if eerr := hold.end(); eerr != nil {
			err = errors.Join(err, eerr)
		}
	}()
	if gtidMode == "ON" {
		if err := resetBinaryLogs(ctx, db); err != nil {
			return res, err
		}
	}

	// A rebuild's load records what was here before it: those databases
	// keep every table the dump does not overwrite, so they never count as
	// copied from the source (settleRebuilt).
	if err := mark.listBefore(ctx, db); err != nil {
		return res, err
	}
	loadBegan()
	j.Logf("info", "dumping %s from %s:%d as %s (gtid purged %s)", databaseList(p.Databases), p.Host, p.Port, p.User, gtidMode)
	j.Progress(0, "dump dimulai")
	var dumpGTID string
	var found bool
	trailer := hold.loadTrailer(len(p.Databases) == 0)
	res.Bytes, dumpGTID, found, err = pipeDump(j, h, dumpBin, args, loadBin, loadArgs(localFile), trailer, p.EstimateBytes)
	var waited *trailerPutBackError
	if errors.As(err, &waited) {
		// The stream's own put-back waited its 5 s (S1) and ended before
		// FLUSH PRIVILEGES: the agent puts it back in the S5 rounds (put-back
		// first, the waiters killed, P425/P425a, P427), then flushes.
		j.Logf("warn", "the load stream's put-back of super_read_only did not land within %v (%v); the agent puts it back in the S5 order",
			waitPutBack, waited.err)
		if perr := hold.putBackNow(); perr != nil {
			return res, perr
		}
		if _, ferr := db.ExecContext(ctx, "FLUSH PRIVILEGES"); ferr != nil {
			return res, fmt.Errorf("memuat dump selesai dan read-only terpasang lagi, tetapi FLUSH PRIVILEGES gagal: %w", ferr)
		}
		err = nil
	}
	if err != nil {
		return res, err
	}
	// Every database includes the mysql schema: the master's accounts may
	// have replaced this server's (the dump ends with FLUSH PRIVILEGES).
	replaced := len(p.Databases) == 0 && storedLoginRefused(ctx, h)
	if full {
		if err := listSourceAgain(j, h, loadBin, srcFile, srcTLS, mark); err != nil {
			if !replaced {
				return res, err
			}
			// The load does not count, but it did replace the accounts:
			// the guard's refused logins are expected as after a
			// successful load, and the operator must reconnect first.
			mark.adminReplaced()
			if errors.Is(err, errSecondListFailed) {
				return res, errSecondListFailedReplaced
			}
			return res, err
		}
	}
	if mark != nil && !replaced {
		// The end-of-rebuild marker waits without a lift (spec 6.10:
		// "Menunggu lebih aman daripada mengangkat"): the load's own lift
		// is put back first, in the S5 rounds; the marker lifts for itself
		// only when no backup lock is visible (S4).
		if err := hold.putBackNow(); err != nil {
			return res, err // P425/P425a; the rounds go on (Mn-4)
		}
		rebuildEndBegins()
		if err := markNobodyAtRebuildEnd(ctx, db, g, j.Logf); err != nil {
			return res, err // P428; the deferred end puts read-only back
		}
	} else if mark != nil {
		j.Logf("warn", "promote lock marker not written at the end of the rebuild: the stored login is refused; "+
			"the guard and the end of the quarantine (settleRebuilt) reset it once the account works again")
	}
	if replaced {
		// The master's accounts replaced this server's, and the stored one
		// no longer logs in. Recorded before the deferred hold.end clears
		// the load mark, so that no guard round in between counts the
		// refused logins (registerSnapshotJob records it again). In ON
		// mode the dump's header is the purged set, which is this server's
		// gtid_executed now.
		mark.adminReplaced()
		res.AdminReplaced = true
		if found {
			res.GTIDExecuted = dumpGTID
		}
		res.TookMs = time.Since(start).Milliseconds()
		j.Logf("warn", "dump loaded: %d bytes; the stored admin account is refused now (the master's accounts came with the dump)", res.Bytes)
		return res, nil
	}
	if gtidMode == "COMMENTED" {
		if !found {
			return res, errors.New("dump selesai dimuat, tetapi set GTID master tidak ditemukan di kepala dump")
		}
		res.GTIDExecuted = dumpGTID
	} else if res.GTIDExecuted, err = localGTIDExecuted(ctx, db); err != nil {
		return res, err
	}
	res.TookMs = time.Since(start).Milliseconds()
	j.Logf("info", "dump loaded: %d bytes, gtid %s", res.Bytes, res.GTIDExecuted)
	return res, nil
}

// sourceListTries is how often the source's databases are listed after a
// full dump's load before the copy is given up; sourceListPause is the
// pause between tries.
const (
	sourceListTries = 3
	sourceListPause = time.Second
)

// errSecondListFailed is T11: the source's databases could not be listed
// after the load, so the load does not count.
var errSecondListFailed = errors.New(`salinan selesai dimuat, tetapi daftar database master baru tidak bisa dibaca ` +
	`sesudahnya, jadi salinan ini tidak dihitung; tekan "Ulangi dari tahap ini"`)

// errSecondListFailedReplaced is T11b: T11 after a load that also
// replaced this server's MySQL accounts (the stored one is refused).
var errSecondListFailedReplaced = errors.New(`salinan selesai dimuat, tetapi daftar database master baru tidak bisa ` +
	`dibaca sesudahnya, jadi salinan ini tidak dihitung; salinan itu juga mengganti akun MySQL server ini: jalankan ` +
	`"Hubungkan MySQL" untuk server ini dengan akun admin MySQL master, lalu tekan "Ulangi dari tahap ini"`)

// listSourceAgain lists the source's databases after a full dump's load
// into mark, trying sourceListTries times; errSecondListFailed when every
// try failed.
func listSourceAgain(j *jobs.Job, h Host, loadBin, srcFile string, tls clientTLS, mark *loadMark) error {
	ctx := j.Context()
	for try := 1; ; try++ {
		names, err := sourceDatabases(ctx, h, loadBin, srcFile, tls)
		if err == nil {
			mark.sourceSeen(names)
			return nil
		}
		j.Logf("warn", "listing the source's databases after the load failed (try %d of %d): %v", try, sourceListTries, err)
		if try == sourceListTries {
			return errSecondListFailed
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sourceListPause):
		}
	}
}

// maxSourceListOutput bounds what the source's listing of databases may
// print.
const maxSourceListOutput = 1 << 20

// sourceListQuery lists every database by its name's bytes in hex (plan
// evidence M2): one upper-case hex line each, nothing to unquote.
const sourceListQuery = "SELECT HEX(schema_name) FROM information_schema.schemata"

// sourceDatabases lists the source's non-system databases with the mysql
// client loadBin, logging in with the dump's option file srcFile and TLS
// options tls. The names never pass through a shell.
func sourceDatabases(ctx context.Context, h Host, loadBin, srcFile string, tls clientTLS) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out bytes.Buffer
	lw := &limitWriter{w: &out, max: maxSourceListOutput, stop: cancel}
	args := append(append([]string{"--defaults-file=" + srcFile}, tls.args()...), "-N", "-B", "-e", sourceListQuery)
	err := h.Exec(ctx, nil, lw, loadBin, args...)
	if lw.over {
		return nil, fmt.Errorf("daftar database master lebih dari %d byte", maxSourceListOutput)
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.Lines(out.String()) {
		line = strings.TrimSuffix(line, "\n")
		name, err := hex.DecodeString(line)
		if err != nil || len(name) == 0 {
			return nil, fmt.Errorf("daftar database master berisi baris yang tidak dikenali: %q", line)
		}
		if !systemDatabases[strings.ToLower(string(name))] {
			names = append(names, string(name))
		}
	}
	slices.Sort(names)
	return names, nil
}

// storedLoginRefused reports whether a fresh login with the stored admin
// account is refused (1045, 1698).
func storedLoginRefused(ctx context.Context, h Host) bool {
	db, err := h.Open(ctx)
	if err != nil {
		return LoginRefused(err)
	}
	db.Close()
	return false
}

// checkClients proves both sides before anything local is changed: the
// local mysql logs in with the load's own arguments (so the init command's
// sql_log_bin privilege is checked too), and a trial run of the dump
// (probe, probeArgs) succeeds on the master, which covers its certificate,
// login, privileges and database names.
func checkClients(ctx context.Context, h Host, loadBin, localFile, dumpBin string, probe []string) error {
	if err := h.Exec(ctx, nil, io.Discard, loadBin, append(loadArgs(localFile), "-N", "-e", "SELECT 1")...); err != nil {
		return fmt.Errorf("login MySQL lokal dengan akun tersimpan gagal: %v", err)
	}
	if err := h.Exec(ctx, nil, io.Discard, dumpBin, probe...); err != nil {
		return fmt.Errorf("uji dump dari master gagal (sertifikat, login, hak akses, atau nama database); data di server ini belum diubah: %v", err)
	}
	return nil
}

// probeArgs are the dump's arguments for a schema-only trial run that
// takes no lock on the master: with --set-gtid-purged other than OFF,
// mysqldump runs FLUSH TABLES (binary-logged) and FLUSH TABLES WITH READ
// LOCK even with --no-data.
func probeArgs(defaultsFile string, databases []string, tls clientTLS) []string {
	args := dumpArgs(defaultsFile, databases, "OFF", tls)
	return append([]string{args[0], "--no-data"}, args[1:]...)
}

// dumpGTIDMode is mysqldump's --set-gtid-purged for a load into a server
// whose gtid_executed is executed and which has a replication source
// configured or not.
//
// ON writes SET @@GLOBAL.GTID_PURGED, which needs an empty gtid_executed:
// the caller resets the binary logs first. That is right for a first
// snapshot (whatever the server ran by itself is dropped) and when every
// database is loaded. A replica that already replicates and takes one
// more database must keep its history instead: COMMENTED leaves the dump's
// GTID set as a comment, nothing is reset, and the result's GTIDExecuted is
// the replica's own.
func dumpGTIDMode(executed string, configuredReplica bool, p proto.SnapshotParams) string {
	if executed != "" && configuredReplica && len(p.Databases) > 0 {
		return "COMMENTED"
	}
	return "ON"
}

// dumpArgs are mysqldump's arguments: every database (and the mysql schema,
// as CLONE copies it) when databases is empty, else those databases.
// --defaults-file must come first; it is the only option file read, so no
// ~/.my.cnf can change the account. tls's options follow it (they repeat
// the option file's).
func dumpArgs(defaultsFile string, databases []string, gtidPurged string, tls clientTLS) []string {
	args := append([]string{"--defaults-file=" + defaultsFile}, tls.args()...)
	args = append(args,
		"--single-transaction",
		"--set-gtid-purged="+gtidPurged,
		"--triggers", "--routines", "--events",
		"--skip-lock-tables",
		"--column-statistics=0",
		"--no-tablespaces",
	)
	if len(databases) == 0 {
		// The mysql schema comes along; DumpFrom flushes privileges at the
		// end of the load (flushTrailer).
		return append(args, "--all-databases")
	}
	return append(append(args, "--databases"), databases...)
}

// loadArgs are mysql's arguments: what it loads is not binary-logged here.
// --binary-mode turns off the client's own commands (\! runs a shell, \.
// reads a file, \T writes one) but delimiter and charset: the stream comes
// from another server, and this client runs as root.
func loadArgs(defaultsFile string) []string {
	return []string{"--defaults-file=" + defaultsFile, "--binary-mode", "--init-command=SET sql_log_bin=0"}
}

// findClientTool finds a MySQL client program next to mysqld, else on PATH.
func findClientTool(mysqldPath, name string) (string, error) {
	if mysqldPath != "" {
		p := filepath.Join(filepath.Dir(mysqldPath), name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("%s tidak ditemukan; pasang paket mysql-client", name)
}

// FindClientTool is the MySQL client program name as the agent runs it:
// beside mysqldPath first, else on PATH; name itself when neither has it
// (or it is a path already), so starting it reports what is missing.
func FindClientTool(mysqldPath, name string) string {
	if strings.ContainsRune(name, '/') {
		return name
	}
	if p, err := findClientTool(mysqldPath, name); err == nil {
		return p
	}
	return name
}

// errNotConnected refuses a dump on a server without a stored admin
// account: the local client must log in as the account Host.Open uses.
var errNotConnected = errors.New("akun MySQL belum terhubung; jalankan Hubungkan MySQL dulu")

// storedAccount is the stored admin account the local mysql logs in with,
// its host name (if any) replaced by the address localMySQL checked.
func storedAccount(creds CredentialStore) (proto.ConnectParams, error) {
	if creds == nil {
		return proto.ConnectParams{}, errNotConnected
	}
	p, ok, err := creds.Load()
	if err != nil {
		return p, fmt.Errorf("baca kredensial MySQL: %w", err)
	}
	if !ok {
		return p, errNotConnected
	}
	// The local client connects to the address the check accepted.
	dial, err := localMySQL(context.Background(), p.Host)
	if err != nil {
		return p, err
	}
	p.Host = dial
	return p, nil
}

// clientDefaults renders the [client] option file for p, choosing socket
// or TCP the way DSN does. It is read alone (--defaults-file), so it names
// the server fully: a local account goes over socket, or, when the socket
// is unknown, to 127.0.0.1 on port (3306 when 0). Values are double-quoted
// with \ and " escaped, so the password may hold #, quotes and spaces;
// control characters, which the option-file syntax cannot carry, are
// refused.
func clientDefaults(p proto.ConnectParams, socket string, port int) (string, error) {
	var b strings.Builder
	b.WriteString("[client]\n")
	line := func(name, value string) error {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%s MySQL tidak boleh berisi karakter kontrol", name)
		}
		b.WriteString(name + `="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + "\"\n")
		return nil
	}
	if err := line("user", p.User); err != nil {
		return "", err
	}
	if p.Password != "" {
		if err := line("password", p.Password); err != nil {
			return "", err
		}
	}
	tcp := p.Port > 0 || (p.Host != "" && p.Host != "localhost")
	if !tcp && socket != "" {
		if err := line("socket", socket); err != nil {
			return "", err
		}
		return b.String(), nil
	}
	host := p.Host
	if host == "" || host == "localhost" {
		host = "127.0.0.1"
	}
	if tcp {
		port = p.Port
	}
	if port == 0 {
		port = 3306
	}
	if err := line("host", host); err != nil {
		return "", err
	}
	// Without TLS, caching_sha2_password needs the server's public key.
	b.WriteString("port=" + strconv.Itoa(port) + "\nget-server-public-key\n")
	return b.String(), nil
}

// clientTLS is how a MySQL client program connects: require refuses a
// connection without TLS; verify (VERIFY_IDENTITY) also checks that the
// server's certificate chains to the CA file ca and names the host.
type clientTLS struct {
	require, verify bool
	ca              string
}

// sourceTLS is how the dump connects to p's master. ca is validated
// (validateVerify) and absolute.
func sourceTLS(p proto.SnapshotParams) clientTLS {
	return clientTLS{require: p.SSL || p.VerifyIdentity, verify: p.VerifyIdentity, ca: p.SSLCA}
}

// args are t's command-line options; only verification has any, as the
// option file carries the rest.
func (t clientTLS) args() []string {
	if !t.verify {
		return nil
	}
	return []string{"--ssl-mode=VERIFY_IDENTITY", "--ssl-ca=" + t.ca}
}

// options are t's option-file lines; the CA path is quoted like
// clientDefaults' values (validateVerify admits no quote or backslash).
func (t clientTLS) options() string {
	switch {
	case t.verify:
		return "ssl-mode=VERIFY_IDENTITY\nssl-ca=\"" + t.ca + "\"\n"
	case t.require:
		return "ssl-mode=REQUIRED\n"
	}
	return ""
}

// writeDefaultsFile writes clientDefaults(p, socket, port) and tls's
// options to a new 0600 file and returns its path; the caller removes it.
func writeDefaultsFile(h Host, p proto.ConnectParams, socket string, port int, tls clientTLS) (string, error) {
	content, err := clientDefaults(p, socket, port)
	if err != nil {
		return "", err
	}
	content += tls.options()
	f, err := h.TempFile("dbpanel-*.cnf", 0o600)
	if err != nil {
		return "", fmt.Errorf("buat file kredensial sementara: %w", err)
	}
	_, werr := f.WriteString(content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("tulis file kredensial sementara: %w", werr)
	}
	return f.Name(), nil
}

// loadBegan runs once the lift is held and before the data is copied (dump
// and clone); tests replace it to act in the middle of a copy.
var loadBegan = func() {}

// Seams (tests): rebuildEndBegins runs right before a rebuild's load writes
// its end-of-rebuild marker; trailerBegins right before the trailer goes
// into a complete dump's load stream.
var (
	rebuildEndBegins = func() {}
	trailerBegins    = func() {}
)

// liftReadOnly lifts read-only for one of its users through the driver's
// gate g (lift.go): only super_read_only is turned off, read_only stays on,
// and the hold's end puts back what was on (abandon puts back nothing).
// SET GLOBAL, not PERSIST: a restart restores the configured values
// whatever happens here. logf receives what it did (a job's Logf). A
// non-nil mark (a rebuild load from the pinned source on a quarantined
// server) is set before the lift, so the quarantine guard defers from the
// start, and cleared once the hold has ended.
func liftReadOnly(ctx context.Context, logf func(level, format string, args ...any), db *sql.DB, mark *loadMark, g *liftGate, kind liftKind) (*liftHold, error) {
	mark.set()
	// Before anything local changes: the copy replaces the data and the
	// accounts, marker included, so the keep bit vouches for nothing from
	// here on. A bit that cannot be removed stops the load (nothing was
	// changed); the guard then resets any marker the copy brought, and so
	// does settleRebuilt before the quarantine ends.
	if mark != nil && mark.pins != nil {
		if err := mark.pins.dropQuarantineKeepsMarker(); err != nil {
			mark.clear()
			return nil, fmt.Errorf(textLoadKeepBitKept, err)
		}
	}
	// liftedWrite's steps 1 to 4 (lifted.go); the hold's end is 6 to 8.
	hold, err := g.beginKind(ctx, db, logf, kind)
	if err != nil {
		mark.clear()
		return nil, err
	}
	hold.mark = mark
	return hold, nil
}

// markNobodyAtRebuildEnd writes dbp-nobody at the end of a rebuild's load,
// as a first attempt (what certainly ends with no copied lock marker is
// settleRebuilt's own marker step, and the quarantine guard before it),
// on db: in dumpFrom after the load's own lift was put back (putBackNow);
// in cloneFrom after the restart, before its put-back. The copy may have brought the source's promote lock
// marker, or this server's own lock marker may have been kept by its
// quarantine (spec 5.3 item 5). markPromote lifts for the marker through g
// only when no backup lock is visible (S4), so the wait below happens with
// both flags ON.
//
// While a backup lock is visible it waits (S4, Mn-2): tried again every
// rebuildNobodyEvery, for at most rebuildNobodyFor; then the job fails with
// P428 (the data is copied; "Ulangi dari tahap ini" finishes it). Any other
// failure (the stored login refused after a full copy, no replication
// account) is only logged; the rebuilt server is a replica after
// settleRebuilt and the marker matters only to a later promote of it.
func markNobodyAtRebuildEnd(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any)) error {
	ctx = withLiftPlace(ctx, placeRebuildEnd)
	deadline := time.Now().Add(rebuildNobodyForV)
	for {
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markerBudget)
		err := markNobodyRebuildOnce(mctx, db, g, logf)
		cancel()
		var held *backupHeldError
		if !errors.As(err, &held) {
			if err != nil {
				logf("warn", "promote lock marker dbp-nobody not written at the end of the rebuild: %v", err)
				return nil
			}
			logf("info", "promote lock marker set to dbp-nobody at the end of the rebuild")
			return nil
		}
		id := strconv.FormatUint(held.ID, 10)
		if !time.Now().Before(deadline) {
			logf("error", "promote lock marker dbp-nobody not written at the end of the rebuild: the backup lock stayed held by connection %s (%s)", id, held.Account)
			return errors.New(textRebuildBackupLock(id, held.Account))
		}
		logf("warn", "promote lock marker dbp-nobody waits at the end of the rebuild: connection %s (%s) holds the backup lock; trying again in %v", id, held.Account, rebuildNobodyEveryV)
		if !sleepCtx(ctx, rebuildNobodyEveryV) {
			return fmt.Errorf("%s: %w", textRebuildBackupLock(id, held.Account), ctx.Err())
		}
	}
}

// markNobodyRebuildOnce is one attempt: a visible backup lock is S4's
// refusal whether or not super_read_only is lifted already (the load's lift
// may have it off: the GRANT would still wait behind the lock).
func markNobodyRebuildOnce(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any)) error {
	if id, account, held, _ := BackupLockHolder(ctx, db); held {
		return &backupHeldError{ID: id, Account: account, liftOpen: g != nil && g.lifting()}
	}
	return markPromoteFn(ctx, db, g, nobodyMarkerName, logf, false)
}

// errLoadAccountWeak is T10: a load account with neither CONNECTION_ADMIN
// nor SUPER while read_only is on (X2: it fails mid-load, after the binary
// logs are reset). %s is the account (CURRENT_USER(), quoted).
var errLoadAccountWeak = errors.New("akun MySQL %s yang dipakai agent tidak punya hak CONNECTION_ADMIN maupun SUPER, jadi tidak bisa " +
	"memuat data selagi server ini baca-saja (read_only); tidak ada yang diubah. Di server yang dikarantina jalankan: " +
	"sudo dbpanel agent grant-admin; di server lain beri hak itu sebagai root MySQL. Sesudah itu tekan \"Ulangi dari " +
	"tahap ini\" pada pekerjaan di panel.")

// loadAccountWeakError is errLoadAccountWeak for one account.
type loadAccountWeakError struct{ account string }

func (e *loadAccountWeakError) Error() string {
	return fmt.Sprintf(errLoadAccountWeak.Error(), e.account)
}

func (e *loadAccountWeakError) Is(target error) bool { return target == errLoadAccountWeak }

// refuseWeakLoadAccount refuses, while read_only is on, a load account that
// holds neither CONNECTION_ADMIN nor SUPER on *.*: read_only stays on
// during the load and only those let it write. Either one is enough.
func refuseWeakLoadAccount(ctx context.Context, db *sql.DB) error {
	var ro bool
	var account string
	if err := db.QueryRowContext(ctx, "SELECT @@GLOBAL.read_only, CURRENT_USER()").Scan(&ro, &account); err != nil {
		return fmt.Errorf("baca read_only: %w", err)
	}
	if !ro {
		return nil
	}
	grants, err := showGrants(ctx, db)
	if err != nil {
		return err
	}
	if len(missingGrants(grants, account, grantSet{dynamic: []string{"CONNECTION_ADMIN"}})) == 0 ||
		len(missingGrants(grants, account, grantSet{static: []string{"SUPER"}})) == 0 {
		return nil
	}
	return &loadAccountWeakError{account: quoteAccount(account)}
}

// dropDatabases drops the local copies of databases, without binary
// logging (mysql.dropDatabases). The names are validated.
func dropDatabases(ctx context.Context, db *sql.DB, databases []string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_log_bin = 0"); err != nil {
		return fmt.Errorf("SET sql_log_bin: %w", err)
	}
	for _, name := range databases {
		if _, err := conn.ExecContext(ctx, "DROP DATABASE IF EXISTS `"+name+"`"); err != nil {
			return fmt.Errorf("hapus database %s: %w", name, err)
		}
	}
	return nil
}

// resetBinaryLogs clears the binary logs and GTID history with the
// statement this server's version knows.
func resetBinaryLogs(ctx context.Context, db *sql.DB) error {
	var version string
	if err := db.QueryRowContext(ctx, "SELECT @@version").Scan(&version); err != nil {
		return fmt.Errorf("baca versi MySQL: %w", err)
	}
	d, err := ParseVersion(version)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, d.ResetBinaryLogs()); err != nil {
		return fmt.Errorf("%s: %w", d.ResetBinaryLogs(), err)
	}
	return nil
}

// flushTrailer ends the load of every database: the master's accounts,
// loaded with the mysql schema, take effect now rather than at the next
// restart. It must come last: mysqldump's own --flush-privileges runs right
// after the mysql schema, and from then on the loading account (not among
// the master's) loses its dynamic privileges (SYSTEM_USER, SET_USER_ID), so
// the views, routines and triggers that follow fail on their DEFINER.
const flushTrailer = "\nFLUSH PRIVILEGES;\n"

// loadTrailer is what the agent appends to the load stream: nothing for
// named databases; for every database flushTrailer, preceded, when the
// lift found super_read_only on, by putting it back. That must come before
// FLUSH PRIVILEGES: once the master's accounts are loaded, no session of
// the agent may set it (X7).
//
// The put-back is bounded like every put-back round (S1: lock_wait_timeout
// 5 s) and marked on the client's output before and after it: a stream
// that reached the first mark but not the second ended at the put-back
// (pipeDump's trailerPutBackError), before FLUSH PRIVILEGES, and the
// agent's S5 rounds take over (dumpFrom).
func loadTrailer(full, superWasOn bool) string {
	switch {
	case !full:
		return ""
	case superWasOn:
		// 5 s: waitPutBack, a put-back round's bound (TestLoadTrailer).
		return "\nSELECT '" + trailerBodyDone + "';" + "\nSET SESSION lock_wait_timeout = 5;\nSET GLOBAL super_read_only = ON;" +
			"\nSELECT '" + trailerPutBackDone + "';" + flushTrailer
	}
	return flushTrailer
}

// The trailer's marks on the load client's output.
const (
	trailerBodyDone    = "dbpanel-load-body-done"
	trailerPutBackDone = "dbpanel-load-put-back-done"
)

// trailerPutBackError is a load whose whole dump went in and whose
// trailer's put-back of super_read_only ended without landing.
type trailerPutBackError struct{ err error }

func (e *trailerPutBackError) Error() string {
	return "the load stream's put-back of super_read_only did not land: " + e.err.Error()
}

// pipeDump runs mysqldump into mysql through a pipe, reporting the bytes
// through it against estimate; trailer, when not empty, is fed to mysql
// after a complete dump. It returns that byte count and the GTID set
// in the dump's header (found false when there is none). Cancelling the job
// kills both. The error is the side that failed first: mysql stopping early
// ends mysqldump, which is then not the cause.
func pipeDump(j *jobs.Job, h Host, dumpBin string, dumpArgs []string, loadBin string, loadArgs []string,
	trailer string, estimate uint64) (n uint64, gtid string, found bool, err error) {
	ctx, cancel := context.WithCancel(j.Context())
	defer cancel()
	pr, pw := io.Pipe()
	counter := &countingWriter{w: pw}
	var loadEnded atomic.Bool
	type outcome struct {
		err   error
		first bool
	}
	dumped := make(chan outcome, 1)
	go func() {
		err := h.Exec(ctx, nil, counter, dumpBin, dumpArgs...)
		if err == nil && trailer != "" {
			trailerBegins()
			_, err = io.WriteString(pw, trailer)
		}
		o := outcome{err: err, first: err != nil && !loadEnded.Load()}
		pw.CloseWithError(err) // nil: mysql reads EOF
		dumped <- o
	}()
	stop := reportDumpProgress(j, &counter.n, estimate)
	out := &limitedBuffer{max: 4096}
	loadErr := h.Exec(ctx, pr, out, loadBin, loadArgs...)
	loadEnded.Store(true)
	if loadErr != nil {
		cancel()
	}
	pr.CloseWithError(errLoadEnded)
	d := <-dumped
	stop()

	n = counter.n.Load()
	switch {
	case j.Context().Err() != nil:
		return n, "", false, j.Context().Err()
	case d.first:
		return n, "", false, fmt.Errorf("mysqldump dari master gagal: %v", d.err)
	case loadErr != nil && trailer != "" && strings.Contains(out.String(), trailerBodyDone) &&
		!strings.Contains(out.String(), trailerPutBackDone):
		gtid, found = parseDumpGTID(counter.head)
		return n, gtid, found, &trailerPutBackError{err: loadErr}
	case loadErr != nil:
		return n, "", false, loadFailure(loadErr)
	}
	gtid, found = parseDumpGTID(counter.head)
	return n, gtid, found, nil
}

// limitedBuffer keeps the last max bytes written to it (the trailer's
// marks come last).
type limitedBuffer struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	if len(l.b) > l.max {
		l.b = append(l.b[:0], l.b[len(l.b)-l.max:]...)
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

// loadFailure words a failed load, explaining DEFINER refusals.
func loadFailure(err error) error {
	if definerErrRe.MatchString(err.Error()) {
		return fmt.Errorf("dump berisi view, routine, trigger atau event dengan DEFINER akun lain yang tidak bisa dipasang "+
			"akun admin di server ini; buat akun DEFINER itu di replika bila belum ada, atau beri akun admin hak "+
			"SET_ANY_DEFINER (MySQL 8.2 ke atas) atau SET_USER_ID (MySQL 8.0): %v", err)
	}
	return fmt.Errorf("memuat dump gagal: %v", err)
}

// reportDumpProgress reports n against estimate every dumpProgressInterval
// until the returned function is called.
func reportDumpProgress(j *jobs.Job, n *atomic.Uint64, estimate uint64) (stop func()) {
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(dumpProgressInterval)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				msg := "memuat dump: " + megabytes(n.Load())
				if estimate > 0 {
					msg += " dari perkiraan " + megabytes(estimate)
				}
				j.Progress(percentOf(n.Load(), estimate), msg)
			}
		}
	}()
	return func() { close(quit); wg.Wait() }
}

// dumpHeadSize is how much of the dump is kept to find its GTID header,
// which follows a few lines of session settings.
const dumpHeadSize = 64 << 10

// countingWriter counts the bytes written through it and keeps the first
// dumpHeadSize of them, so a header split across writes is still whole.
type countingWriter struct {
	w    io.Writer
	n    atomic.Uint64
	head []byte
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if room := dumpHeadSize - len(c.head); room > 0 {
		c.head = append(c.head, p[:min(room, len(p))]...)
	}
	n, err := c.w.Write(p)
	c.n.Add(uint64(n))
	return n, err
}

// dumpGTIDRe finds the GTID set mysqldump writes at the start of a dump,
// in either form (8.0.46):
//
//	SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ 'uuid:1-3,\nuuid2:1-5';       (ON)
//	/* SET @@GLOBAL.GTID_PURGED='+uuid:1-3,\nuuid2:1-5';*/              (COMMENTED)
//
// A set spans lines, one per server; tags (8.4) are letters and _.
var dumpGTIDRe = regexp.MustCompile(`SET @@GLOBAL\.GTID_PURGED=(?:/\*!80000 '\+'\*/ )?'\+?([0-9A-Za-z_:,\-\s]*)'`)

// parseDumpGTID returns the GTID set in a dump's head, without line breaks.
func parseDumpGTID(head []byte) (string, bool) {
	m := dumpGTIDRe.FindSubmatch(head)
	if m == nil {
		return "", false
	}
	return strings.Join(strings.Fields(string(m[1])), ""), true
}

// databaseList names databases for a log line.
func databaseList(databases []string) string {
	if len(databases) == 0 {
		return "all databases"
	}
	return strings.Join(databases, ", ")
}
