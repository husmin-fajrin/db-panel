package mysql_test

// Measurements of plan 5c, second batch, on a real mysqld: U-4, U-5, U-8,
// U-9, U-10, U-12, U-13 and U-14. One top-level test per row, so that each
// runs alone inside the time limit of one test process. They stay as
// regression guards, like TestAccountMeasurements.
//
// Measured 2026-12-25 on mysqld 8.0.46-0ubuntu0.24.04.5 (servers listen on
// 127.0.0.1 and the machine's own IPv4 address; admin = root over the
// socket):
//
//	U-4  with the IO thread stopped and the SQL thread running (held back by
//	     a table lock, or by SOURCE_DELAY), CHANGE REPLICATION SOURCE TO
//	     user, password, CA and verification without host and port keeps the
//	     relay log: same files, same Relay_Log_File/Pos, same
//	     Retrieved_Gtid_Set, and every row arrives although the source purged
//	     those binary logs. Control: the same CHANGE with both threads
//	     stopped discards the relay log and the replica ends with IO errno
//	     13114.
//	U-5  a Binlog Dump session outlives DROP USER (after 5 s it is there and
//	     still sends new transactions); KILL ends it; the replica's reconnect
//	     gives IO errno 1045 while another account matches its address (the
//	     shared login at any host), else 1130.
//	U-8  under another session's LOCK INSTANCE FOR BACKUP, CREATE USER,
//	     GRANT and DROP USER fail with 1205 after lock_wait_timeout, nothing
//	     stays queued and nothing lands later. A client that only gives up
//	     (closes the connection) leaves its statement queued, and it takes
//	     effect when the lock is released.
//	U-9  ALTER INSTANCE RELOAD TLS, with a new certificate of the same CA or
//	     with an expired one, is accepted and leaves a running verified
//	     replication connected; only a reconnect meets the expired
//	     certificate (IO errno 2026, Connecting).
//	U-10 a temporary account copied to the target by CLONE or by a full dump
//	     is removed there by the replicated DROP USER, whether the source
//	     drops it before or after the target connects.
//	U-12 a CLONE of more than 600 MB had at most 2 donor sessions of its
//	     account with the recipient's defaults, and 17 with
//	     clone_autotune_concurrency=OFF (clone_max_concurrency 16).
//	U-13 the thread of a Binlog Dump blocked on a client that stopped
//	     reading ends within a second of KILL (performance_schema.threads;
//	     the process list drops a killed session before its thread ends).
//	U-14 a full dump with dumpArgs replaces the grant tables as a whole: the
//	     target's own accounts are gone and the shared name has the source's
//	     password, in effect from FLUSH PRIVILEGES (before it the target's
//	     old accounts still log in).

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// am2Until polls ok every 50 ms for at most limit and fails the test with
// its last text.
func am2Until(t *testing.T, what string, limit time.Duration, ok func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		done, state := ok()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v; last: %s", what, limit, state)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// am2Account is 'user'@'host'.
func am2Account(user, host string) string { return "'" + user + "'@'" + host + "'" }

// am2Create makes user@host with password, REQUIRE SSL and the privileges
// (none when grant is ""), and asserts that these are all it holds. A
// dynamic privilege (dynamic true) is listed on a line of its own, after
// USAGE.
func am2Create(t *testing.T, db *sql.DB, user, host, password, grant string) {
	t.Helper()
	acct := am2Account(user, host)
	amExec(t, db, "CREATE USER "+acct+" IDENTIFIED BY '"+password+"' REQUIRE SSL")
	line := func(what string) string { return "GRANT " + what + " ON *.* TO `" + user + "`@`" + host + "`" }
	want := []string{line("USAGE")}
	if grant != "" {
		amExec(t, db, "GRANT "+grant+" ON *.* TO "+acct)
		if grant == "BACKUP_ADMIN" {
			want = append(want, line(grant))
		} else {
			want = []string{line(grant)}
		}
	}
	if got := amStrings(t, db, "SHOW GRANTS FOR "+acct); !slices.Equal(got, want) {
		t.Fatalf("grants of %s = %q, want %q", acct, got, want)
	}
}

// am2Login logs in over TCP and TLS to inst's own address and returns the
// errno (0: logged in).
func am2Login(t *testing.T, inst *testmysql.Instance, user, password string) uint16 {
	t.Helper()
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net = user, password, "tcp"
	cfg.Addr = net.JoinHostPort(testmysql.HostIP(t), strconv.Itoa(inst.Port))
	cfg.TLSConfig = "skip-verify"
	cfg.Timeout = 5 * time.Second
	c, err := gomysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	defer db.Close()
	err = db.Ping()
	if err == nil {
		return 0
	}
	n := mysqlErrNumber(err)
	if n == 0 {
		t.Fatalf("login as %s: %v", user, err)
	}
	return n
}

// am2CA is a throwaway certificate authority; it can issue certificates
// that are already expired, which the panel's CA cannot.
type am2CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
	n    int64
}

func am2NewCA(t *testing.T) *am2CA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "am2-ca"},
		NotBefore: time.Now().Add(-72 * time.Hour), NotAfter: time.Now().Add(72 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &am2CA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), n: 1}
}

// am2File writes b as name in inst's directory, readable by its mysqld.
func am2File(t *testing.T, inst *testmysql.Instance, name string, b []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(inst.Dir, name)
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(inst.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); os.Geteuid() == 0 {
		if err := os.Chown(path, int(st.Uid), int(st.Gid)); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// MySQL's refusal of ALTER INSTANCE RELOAD TLS for certificate files it will
// not load (9.7.4: one that is expired or not yet valid; 8.0.46 loads them).
const am2ErrTLSRefused = 3888

// install gives inst a certificate for its own address, signed by ca and
// valid until notAfter, with ALTER INSTANCE RELOAD TLS, and returns the
// certificate's serial and the statement's warnings.
func (ca *am2CA) install(t *testing.T, inst *testmysql.Instance, db *sql.DB, notAfter time.Time) (serial string, warnings []string) {
	t.Helper()
	serial, warnings, err := ca.load(t, inst, db, notAfter)
	if err != nil {
		t.Fatalf("ALTER INSTANCE RELOAD TLS: %v", err)
	}
	// The probe needs a name the server lets try from this address (1130
	// comes before TLS).
	amUnlogged(t, db, "CREATE USER IF NOT EXISTS am2_probe@'%' IDENTIFIED BY '"+amPassword+"'")
	if got := am2ServedSerial(t, inst); got != serial {
		t.Fatalf("a new connection is served serial %s, want the installed %s", got, serial)
	}
	return serial, warnings
}

// load is install's statements: err is the reload's own.
func (ca *am2CA) load(t *testing.T, inst *testmysql.Instance, db *sql.DB, notAfter time.Time) (serial string, warnings []string, err error) {
	t.Helper()
	ca.n++
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(ca.n), Subject: pkix.Name{CommonName: "am2-server"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: notAfter,
		IPAddresses: []net.IP{net.ParseIP(testmysql.HostIP(t))},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	n := strconv.FormatInt(ca.n, 10)
	caFile := am2File(t, inst, "am2-ca.pem", ca.pem, 0o644)
	certFile := am2File(t, inst, "am2-cert"+n+".pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	keyFile := am2File(t, inst, "am2-key"+n+".pem", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range []string{"SET GLOBAL ssl_ca = '" + caFile + "'", "SET GLOBAL ssl_cert = '" + certFile + "'",
		"SET GLOBAL ssl_key = '" + keyFile + "'"} {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	serial = strconv.FormatInt(ca.n, 16)
	if _, err := c.ExecContext(ctx, "ALTER INSTANCE RELOAD TLS"); err != nil {
		return serial, nil, err
	}
	rows, err := c.QueryContext(ctx, "SHOW WARNINGS")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var level, msg string
		var code int
		if err := rows.Scan(&level, &code, &msg); err != nil {
			t.Fatal(err)
		}
		warnings = append(warnings, fmt.Sprintf("%s %d %s", level, code, msg))
	}
	return serial, warnings, nil
}

// am2ServedSerial is the serial of the certificate a new connection to
// inst's address is shown (not verified: it may be expired).
func am2ServedSerial(t *testing.T, inst *testmysql.Instance) string {
	t.Helper()
	var serial string
	c := gomysql.NewConfig()
	c.User, c.Passwd, c.Net = "am2_probe", "not-an-account", "tcp"
	c.Addr = net.JoinHostPort(testmysql.HostIP(t), strconv.Itoa(inst.Port))
	c.Timeout = 5 * time.Second
	c.TLS = &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		serial = cs.PeerCertificates[0].SerialNumber.Text(16)
		return nil
	}}
	conn, err := gomysql.NewConnector(c)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	if err := db.Ping(); mysqlErrNumber(err) != 1045 {
		t.Fatalf("certificate probe: %s, want the login refused with 1045 after TLS", cmErrno(err))
	}
	return serial
}

// am2Point configures replica toward source with user over TLS (not
// verified unless caFile is set) and starts it.
func am2Point(t *testing.T, replica *sql.DB, source *testmysql.Instance, user, caFile string) {
	t.Helper()
	verify := ""
	if caFile != "" {
		verify = ", SOURCE_SSL_CA='" + caFile + "', SOURCE_SSL_VERIFY_SERVER_CERT=1"
	}
	amExec(t, replica, fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST='%s', SOURCE_PORT=%d, "+
		"SOURCE_USER='%s', SOURCE_PASSWORD='%s', SOURCE_AUTO_POSITION=1, SOURCE_CONNECT_RETRY=1, SOURCE_SSL=1%s",
		testmysql.HostIP(t), source.Port, user, amPassword, verify), "START REPLICA")
}

// am2Streaming waits for replica to have executed source's set with both
// threads running.
func am2Streaming(t *testing.T, source, replica *sql.DB) {
	t.Helper()
	st, ok := amSync(t, source, replica)
	if !ok || st["Replica_IO_Running"] != "Yes" || st["Replica_SQL_Running"] != "Yes" {
		t.Fatalf("replication does not run: caught up=%v IO=%s SQL=%s IO errno %s %s SQL errno %s %s", ok,
			st["Replica_IO_Running"], st["Replica_SQL_Running"], st["Last_IO_Errno"], st["Last_IO_Error"],
			st["Last_SQL_Errno"], st["Last_SQL_Error"])
	}
}

// am2Dumps are the ids of user's Binlog Dump sessions on db.
func am2Dumps(t *testing.T, db *sql.DB, user string) []string {
	t.Helper()
	return amStrings(t, db, "SELECT ID FROM information_schema.PROCESSLIST WHERE USER = '"+user+
		"' AND COMMAND LIKE 'Binlog Dump%' ORDER BY ID")
}

// am2OneDump waits for exactly one Binlog Dump session of user.
func am2OneDump(t *testing.T, db *sql.DB, user string) string {
	t.Helper()
	var id string
	am2Until(t, "one Binlog Dump of "+user, 15*time.Second, func() (bool, string) {
		ids := am2Dumps(t, db, user)
		if len(ids) != 1 {
			return false, fmt.Sprint(ids)
		}
		id = ids[0]
		return true, ""
	})
	return id
}

// am2Thread reports whether the server still has a thread for connection
// id. information_schema.PROCESSLIST drops a killed session once its
// connection is closed, while its thread may still run: "ended" is read
// here.
func am2Thread(t *testing.T, db *sql.DB, id string) bool {
	t.Helper()
	return amString(t, db, "SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_ID = ?", id) != "0"
}

// am2Kill kills connection id, which must be running, and returns how long
// it took to leave the process list and how long until its thread ended.
func am2Kill(t *testing.T, db *sql.DB, id string) (listed, thread time.Duration) {
	t.Helper()
	n := am2Uint(t, id)
	if cmThreadState(t, db, n) == "gone" || !am2Thread(t, db, id) {
		t.Fatalf("connection %s is not there before KILL", id)
	}
	start := time.Now()
	amExec(t, db, "KILL "+id)
	am2Until(t, "the killed thread ends", 100*time.Second, func() (bool, string) {
		state := cmThreadState(t, db, n)
		if state == "gone" && listed == 0 {
			listed = time.Since(start)
		}
		alive := am2Thread(t, db, id)
		if !alive {
			thread = time.Since(start)
		}
		return !alive && listed != 0, state + ", thread " + strconv.FormatBool(alive)
	})
	return listed, thread
}

// am2Txns counts the transactions in a GTID set.
func am2Txns(t *testing.T, set string) int {
	t.Helper()
	n := 0
	for _, part := range strings.Split(strings.ReplaceAll(set, "\n", ""), ",") {
		if part == "" {
			continue
		}
		for _, iv := range strings.Split(part, ":")[1:] {
			a, b, ok := strings.Cut(iv, "-")
			if !ok {
				b = a
			}
			x, err1 := strconv.Atoi(a)
			y, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil {
				t.Fatalf("GTID set %q", set)
			}
			n += y - x + 1
		}
	}
	return n
}

// am2Relay is the replica's relay log at one moment.
type am2Relay struct {
	files     map[string]int64
	file, pos string
	retrieved string
	sql, io   string
}

func am2RelayNow(t *testing.T, inst *testmysql.Instance, db *sql.DB) am2Relay {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(inst.DataDir, "*-relay-bin.[0-9]*"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no relay log files in %s: %v", inst.DataDir, err)
	}
	r := am2Relay{files: map[string]int64{}}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		r.files[filepath.Base(p)] = fi.Size()
	}
	st := amReplStatus(t, db)
	r.file, r.pos, r.retrieved = st["Relay_Log_File"], st["Relay_Log_Pos"], st["Retrieved_Gtid_Set"]
	r.sql, r.io = st["Replica_SQL_Running"], st["Replica_IO_Running"]
	return r
}

// am2Held is a source and a replica of it that has fetched at least
// 100 transactions it has not applied: held by a table lock (release
// unlocks) or by SOURCE_DELAY. Its IO thread is stopped again and the
// source has purged the binary logs that held those transactions.
type am2Held struct {
	mInst, rInst *testmysql.Instance
	m, r         *sql.DB
	ca           *am2CA
	caFile       string
	release      func()
}

func am2HeldReplica(t *testing.T, delay bool) *am2Held {
	t.Helper()
	h := &am2Held{ca: am2NewCA(t)}
	h.mInst, h.m = amStart(t)
	h.rInst, h.r = amStart(t)
	host := testmysql.HostIP(t)
	h.ca.install(t, h.mInst, h.m, time.Now().Add(24*time.Hour))
	h.caFile = am2File(t, h.rInst, "am2-source-ca.pem", h.ca.pem, 0o644)
	am2Create(t, h.m, "am2_old", host, amPassword, "REPLICATION SLAVE")
	am2Create(t, h.m, "am2_new", host, amPassword, "REPLICATION SLAVE")
	amExec(t, h.m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)")
	am2Point(t, h.r, h.mInst, "am2_old", "")
	am2Streaming(t, h.m, h.r)

	ctx := context.Background()
	if delay {
		amExec(t, h.r, "STOP REPLICA SQL_THREAD", "CHANGE REPLICATION SOURCE TO SOURCE_DELAY=3600", "START REPLICA SQL_THREAD")
		h.release = func() {
			amExec(t, h.r, "STOP REPLICA SQL_THREAD", "CHANGE REPLICATION SOURCE TO SOURCE_DELAY=0", "START REPLICA SQL_THREAD")
		}
	} else {
		c, err := h.r.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		if _, err := c.ExecContext(ctx, "LOCK TABLES db.t WRITE"); err != nil {
			t.Fatal(err)
		}
		h.release = func() {
			if _, err := c.ExecContext(ctx, "UNLOCK TABLES"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 1; i <= 150; i++ {
		amExec(t, h.m, "INSERT INTO db.t VALUES ("+strconv.Itoa(i)+")")
	}
	set := amString(t, h.m, "SELECT @@global.gtid_executed")
	am2Until(t, "the replica fetched the source's set", 15*time.Second, func() (bool, string) {
		got := amReplStatus(t, h.r)["Retrieved_Gtid_Set"]
		return amString(t, h.r, "SELECT GTID_SUBSET(?, CONCAT_WS(',', @@global.gtid_executed, ?))", set, got) == "1", got
	})
	amExec(t, h.r, "STOP REPLICA IO_THREAD")
	unapplied := amString(t, h.r, "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)", amReplStatus(t, h.r)["Retrieved_Gtid_Set"])
	if n := am2Txns(t, unapplied); n < 100 {
		t.Fatalf("fetched but unapplied transactions = %d (%s), want at least 100", n, unapplied)
	} else {
		t.Logf("fetched, unapplied transactions: %d", n)
	}

	amExec(t, h.m, "FLUSH BINARY LOGS")
	files := am2BinaryLogs(t, h.m)
	current := files[len(files)-1]
	amExec(t, h.m, "PURGE BINARY LOGS TO '"+current+"'")
	if left := am2BinaryLogs(t, h.m); len(left) != 1 || left[0] != current {
		t.Fatalf("binary logs after purge = %v, want only %s", left, current)
	}
	if amString(t, h.m, "SELECT GTID_SUBSET(?, @@global.gtid_purged)", unapplied) != "1" {
		t.Fatalf("the source has not purged the unapplied transactions %s", unapplied)
	}
	return h
}

// newSource is the CHANGE of U-4: the account and the verification,
// without host and port.
func (h *am2Held) newSource() string {
	return "CHANGE REPLICATION SOURCE TO SOURCE_USER='am2_new', SOURCE_PASSWORD='" + amPassword +
		"', SOURCE_SSL=1, SOURCE_SSL_CA='" + h.caFile + "', SOURCE_SSL_VERIFY_SERVER_CERT=1"
}

// am2BinaryLogs are the names of SHOW BINARY LOGS.
func am2BinaryLogs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SHOW BINARY LOGS")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, size, enc string
		if err := rows.Scan(&name, &size, &enc); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

func TestAccountMeasurements2_U4(t *testing.T) {
	kept := func(t *testing.T, delay bool) {
		h := am2HeldReplica(t, delay)
		before := am2RelayNow(t, h.rInst, h.r)
		if before.sql != "Yes" || before.io != "No" {
			t.Fatalf("before CHANGE: SQL=%s IO=%s, want Yes and No", before.sql, before.io)
		}
		_, err := h.r.Exec(h.newSource())
		t.Logf("CHANGE without host and port, SQL thread running: %s", cmErrno(err))
		if err != nil {
			t.Fatalf("CHANGE refused: %s", cmErrno(err))
		}
		after := am2RelayNow(t, h.rInst, h.r)
		t.Logf("relay before: files %v, at %s:%s, retrieved %s", before.files, before.file, before.pos, before.retrieved)
		t.Logf("relay after:  files %v, at %s:%s, retrieved %s", after.files, after.file, after.pos, after.retrieved)
		if fmt.Sprint(after.files) != fmt.Sprint(before.files) || after.file != before.file || after.pos != before.pos ||
			after.retrieved != before.retrieved || after.sql != "Yes" {
			t.Errorf("the relay log changed at CHANGE: before %+v, after %+v", before, after)
		}
		st := amReplStatus(t, h.r)
		if st["Source_Host"] != testmysql.HostIP(t) || st["Source_Port"] != strconv.Itoa(h.mInst.Port) ||
			st["Source_User"] != "am2_new" || st["Source_SSL_Verify_Server_Cert"] != "Yes" || st["Source_SSL_CA_File"] != h.caFile ||
			st["Auto_Position"] != "1" {
			t.Errorf("source after CHANGE: %v", st)
		}
		amExec(t, h.r, "START REPLICA IO_THREAD")
		am2OneDump(t, h.m, "am2_new")
		started := am2RelayNow(t, h.rInst, h.r)
		t.Logf("relay after START IO_THREAD: files %v, at %s:%s, retrieved %s", started.files, started.file, started.pos, started.retrieved)
		for name, size := range before.files {
			if started.files[name] < size {
				t.Errorf("relay log file %s was removed or cut at START IO_THREAD: %v then %v", name, before.files, started.files)
			}
		}
		amExec(t, h.m, "INSERT INTO db.t VALUES (151)")
		h.release()
		am2Streaming(t, h.m, h.r)
		q := "SELECT CONCAT(COUNT(*), ' ', SUM(id)) FROM db.t"
		if got, want := amString(t, h.r, q), amString(t, h.m, q); got != want || want != "151 11476" {
			t.Errorf("rows on the replica = %s, on the source %s, want 151 11476", got, want)
		}
		t.Logf("final data: replica %s, source %s", amString(t, h.r, q), amString(t, h.m, q))
	}
	t.Run("HeldByATableLock", func(t *testing.T) { kept(t, false) })
	t.Run("HeldBySourceDelay", func(t *testing.T) { kept(t, true) })

	// The control: what the checks above would see if the relay log were
	// discarded. SOURCE_DELAY is used because a stop of the SQL thread
	// does not wait behind it.
	t.Run("ControlBothThreadsStopped", func(t *testing.T) {
		h := am2HeldReplica(t, true)
		before := am2RelayNow(t, h.rInst, h.r)
		amExec(t, h.r, "STOP REPLICA SQL_THREAD")
		amExec(t, h.r, h.newSource())
		after := am2RelayNow(t, h.rInst, h.r)
		t.Logf("both threads stopped: relay before %v %s:%s retrieved %q; after %v %s:%s retrieved %q",
			before.files, before.file, before.pos, before.retrieved, after.files, after.file, after.pos, after.retrieved)
		kept := true
		for name := range before.files {
			if _, ok := after.files[name]; !ok {
				kept = false
			}
		}
		if kept || after.retrieved != "" {
			t.Errorf("CHANGE with both threads stopped kept the relay log: %+v", after)
		}
		amExec(t, h.r, "CHANGE REPLICATION SOURCE TO SOURCE_DELAY=0", "START REPLICA")
		am2Until(t, "IO error after the relay log was discarded", 30*time.Second, func() (bool, string) {
			st := amReplStatus(t, h.r)
			return st["Last_IO_Errno"] == "13114", st["Last_IO_Errno"] + " " + st["Last_IO_Error"]
		})
		t.Logf("IO error: %s", amReplStatus(t, h.r)["Last_IO_Error"])
		if n := amString(t, h.r, "SELECT COUNT(*) FROM db.t"); n != "0" {
			t.Errorf("rows on the control replica = %s, want 0 (the data is lost to it)", n)
		}
	})
}

func TestAccountMeasurements2_U5(t *testing.T) {
	mInst, m := amStart(t)
	_, r := amStart(t)
	host := testmysql.HostIP(t)
	const user = "dbpanel_r12_4fa19c03"
	am2Create(t, m, user, host, amPassword, "REPLICATION SLAVE")
	amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)")
	am2Point(t, r, mInst, user, "")
	am2Streaming(t, m, r)
	id := am2OneDump(t, m, user)

	amExec(t, m, "DROP USER "+am2Account(user, host))
	if amHas(t, m, user) {
		t.Fatal("the account is still there after DROP USER")
	}
	time.Sleep(5 * time.Second)
	ids := am2Dumps(t, m, user)
	t.Logf("5 s after DROP USER: Binlog Dump sessions of the account %v (before: %s)", ids, id)
	if !slices.Equal(ids, []string{id}) {
		t.Fatalf("Binlog Dump 5 s after DROP USER = %v, want the same session %s", ids, id)
	}
	amExec(t, m, "INSERT INTO db.t VALUES (1)")
	am2Streaming(t, m, r)
	if n := amString(t, r, "SELECT COUNT(*) FROM db.t"); n != "1" {
		t.Fatalf("the transaction written after DROP USER did not arrive: %s rows", n)
	}
	t.Log("a transaction written after DROP USER arrived on the replica through the same session")
	if got := am2Dumps(t, m, user); !slices.Equal(got, []string{id}) {
		t.Fatalf("it arrived through another session: %v", got)
	}

	listed, thread := am2Kill(t, m, id)
	t.Logf("KILL %s: left the process list after %v, its thread ended after %v", id, listed, thread)
	if thread > 15*time.Second {
		t.Errorf("the killed thread ended after %v, want within 15 s", thread)
	}
	// The errno depends on what else the source holds. Here the dropped
	// account was the only one the replica's address matched.
	refused := func(what, errno string) {
		t.Helper()
		am2Until(t, what, 30*time.Second, func() (bool, string) {
			st := amReplStatus(t, r)
			return st["Last_IO_Errno"] == errno, st["Last_IO_Errno"] + " " + st["Last_IO_Error"]
		})
		st := amReplStatus(t, r)
		t.Logf("%s: Replica_IO_Running=%s Last_IO_Errno=%s %s", what, st["Replica_IO_Running"], st["Last_IO_Errno"], st["Last_IO_Error"])
		threads := amString(t, m, "SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_USER = ?", user)
		if st["Replica_IO_Running"] != "Connecting" || len(am2Dumps(t, m, user)) != 0 || threads != "0" {
			t.Errorf("%s: IO %s, sessions %v, threads %s; want Connecting and none", what, st["Replica_IO_Running"], am2Dumps(t, m, user), threads)
		}
	}
	refused("reconnect, no account left for the replica's address", "1130")
	// The plan's state: every master holds the shared login at any host.
	am2Create(t, m, "dbpanel_cek", "%", amPassword, "")
	refused("reconnect, another account matches the replica's address", "1045")
}

func TestAccountMeasurements2_U8(t *testing.T) {
	ctx := context.Background()
	_, root := amStart(t)
	host := testmysql.HostIP(t)
	created, old := am2Account("am2_new", host), am2Account("am2_old", host)
	am2Create(t, root, "am2_old", host, amPassword, "")
	stmts := []string{
		"CREATE USER IF NOT EXISTS " + created + " IDENTIFIED BY '" + amPassword + "' REQUIRE SSL",
		"GRANT REPLICATION SLAVE ON *.* TO " + old,
		"DROP USER IF EXISTS " + old,
	}
	state := func() string {
		return fmt.Sprintf("new=%v old=%v old's grants=%q", amHas(t, root, "am2_new"), amHas(t, root, "am2_old"),
			amStrings(t, root, "SELECT Repl_slave_priv FROM mysql.user WHERE user = 'am2_old'"))
	}
	untouched := state()
	// The observer is another connection of the admin account.
	pending := func(id uint64) []string {
		return amStrings(t, root, `SELECT CONCAT(l.OBJECT_TYPE, ' ', l.LOCK_TYPE, ' ', l.LOCK_STATUS) FROM performance_schema.metadata_locks l
			JOIN performance_schema.threads th ON th.THREAD_ID = l.OWNER_THREAD_ID
			WHERE l.LOCK_STATUS = 'PENDING' AND th.PROCESSLIST_ID = `+strconv.FormatUint(id, 10))
	}
	holder, _ := cmPin(t, root)
	lock := func() {
		if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
			t.Fatal(err)
		}
	}
	unlock := func() {
		if _, err := holder.ExecContext(ctx, "UNLOCK INSTANCE"); err != nil {
			t.Fatal(err)
		}
	}
	lock()
	for _, q := range stmts {
		verb := q[:strings.Index(q, "'")]
		c, id := cmPin(t, root)
		if _, err := c.ExecContext(ctx, "SET SESSION lock_wait_timeout=5"); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			_, err := c.ExecContext(ctx, q)
			done <- err
		}()
		am2Until(t, verb+"waits", 4*time.Second, func() (bool, string) { p := pending(id); return len(p) > 0, fmt.Sprint(p) })
		waiting := pending(id)
		var err error
		select {
		case err = <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: not bounded by lock_wait_timeout", verb)
		}
		took := time.Since(start)
		t.Logf("%s: waited on %q; %s after %v", verb, waiting, cmErrno(err), took)
		if mysqlErrNumber(err) != 1205 || took < 4500*time.Millisecond || took > 9*time.Second {
			t.Errorf("%s: %s after %v, want errno 1205 after about 5 s", verb, cmErrno(err), took)
		}
		if p := pending(id); len(p) != 0 {
			t.Errorf("%s: still queued after the error: %q", verb, p)
		}
		if got := cmThreadState(t, root, id); !strings.HasPrefix(got, "Sleep") {
			t.Errorf("%s: the session after the error = %s, want Sleep", verb, got)
		}
	}
	unlock()
	time.Sleep(time.Second)
	if got := state(); got != untouched {
		t.Errorf("after the backup lock was released a timed-out statement had landed: %s, before %s", got, untouched)
	}

	// The client gives up (the driver closes the connection), the server
	// bound being far away.
	for _, q := range stmts {
		verb := q[:strings.Index(q, "'")]
		amExec(t, root, "DROP USER IF EXISTS "+created, "DROP USER IF EXISTS "+old)
		am2Create(t, root, "am2_old", host, amPassword, "")
		before := state()
		lock()
		c, id := cmPin(t, root)
		if _, err := c.ExecContext(ctx, "SET SESSION lock_wait_timeout=120"); err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := c.ExecContext(short, q)
		cancel()
		if err == nil || mysqlErrNumber(err) != 0 || short.Err() == nil {
			t.Fatalf("%s: %s, want the client's own deadline", verb, cmErrno(err))
		}
		time.Sleep(5 * time.Second)
		p, th := pending(id), cmThreadState(t, root, id)
		t.Logf("%s: client gave up; 5 s later pending locks %q, thread %s", verb, p, th)
		if len(p) == 0 || !strings.HasPrefix(th, "Query") {
			t.Errorf("%s: after the client gave up: pending %q, thread %s; want still queued", verb, p, th)
		}
		unlock()
		am2Until(t, "the abandoned thread ends", 15*time.Second, func() (bool, string) {
			s := cmThreadState(t, root, id)
			return s == "gone", s
		})
		after := state()
		t.Logf("%s: after the lock's release: %s (before: %s)", verb, after, before)
		if after == before {
			t.Errorf("%s: the abandoned statement did not take effect", verb)
		}
	}

	// Control: without the backup lock the same three succeed.
	amExec(t, root, "DROP USER IF EXISTS "+created, "DROP USER IF EXISTS "+old)
	am2Create(t, root, "am2_old", host, amPassword, "")
	amExec(t, root, stmts...)
	if !amHas(t, root, "am2_new") || amHas(t, root, "am2_old") {
		t.Errorf("control without the lock: %s", state())
	}
}

func TestAccountMeasurements2_U9(t *testing.T) {
	mInst, m := amStart(t)
	rInst, r := amStart(t)
	host := testmysql.HostIP(t)
	ca := am2NewCA(t)
	first, _ := ca.install(t, mInst, m, time.Now().Add(24*time.Hour))
	caFile := am2File(t, rInst, "am2-source-ca.pem", ca.pem, 0o644)
	am2Create(t, m, "am2_repl", host, amPassword, "REPLICATION SLAVE")
	amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)")
	am2Point(t, r, mInst, "am2_repl", caFile)
	// A channel given no SOURCE_RETRY_COUNT takes the server's default: with
	// 9.7's the IO thread gives up for good after 10 tries. The agent's own
	// statement names 86400 (sourceStatement), and so does this channel from
	// here on.
	retries := "86400"
	if _, series := instanceVersion(t, rInst); series != "8.0" {
		retries = "10"
	}
	if got := amString(t, r, "SELECT CONNECTION_RETRY_COUNT FROM performance_schema.replication_connection_configuration"); got != retries {
		t.Fatalf("default SOURCE_RETRY_COUNT = %s, measured %s", got, retries)
	}
	amExec(t, r, "STOP REPLICA", "CHANGE REPLICATION SOURCE TO SOURCE_RETRY_COUNT=86400", "START REPLICA")
	am2Streaming(t, m, r)
	if st := amReplStatus(t, r); st["Source_SSL_Verify_Server_Cert"] != "Yes" || st["Source_SSL_CA_File"] != caFile {
		t.Fatalf("replication is not verified: %v", st)
	}

	rows := 0
	// flows writes a row and requires it to arrive over the same session.
	flows := func(what, id string) {
		t.Helper()
		rows++
		amExec(t, m, "INSERT INTO db.t VALUES ("+strconv.Itoa(rows)+")")
		am2Streaming(t, m, r)
		st := amReplStatus(t, r)
		n := amString(t, r, "SELECT COUNT(*) FROM db.t")
		ids := am2Dumps(t, m, "am2_repl")
		t.Logf("%s: IO=%s Last_IO_Errno=%s rows=%s Binlog Dump %v (was %s)", what, st["Replica_IO_Running"], st["Last_IO_Errno"], n, ids, id)
		if st["Last_IO_Errno"] != "0" || n != strconv.Itoa(rows) || !slices.Equal(ids, []string{id}) {
			t.Errorf("%s: IO errno %s, rows %s of %d, sessions %v; want 0, all, only %s", what, st["Last_IO_Errno"], n, rows, ids, id)
		}
	}
	id := am2OneDump(t, m, "am2_repl")
	flows("before any reload", id)

	second, warn := ca.install(t, mInst, m, time.Now().Add(24*time.Hour))
	t.Logf("RELOAD TLS with a new certificate (serial %s, was %s): accepted, warnings %q", second, first, warn)
	time.Sleep(5 * time.Second)
	flows("5 s after the reload, new certificate", id)

	// Control: a reconnect with the new certificate works.
	amExec(t, r, "STOP REPLICA IO_THREAD", "START REPLICA IO_THREAD")
	am2Until(t, "a new session after the reconnect", 15*time.Second, func() (bool, string) {
		ids := am2Dumps(t, m, "am2_repl")
		return len(ids) == 1 && ids[0] != id, fmt.Sprint(ids)
	})
	id = am2OneDump(t, m, "am2_repl")
	flows("reconnected, new certificate", id)

	// An expired certificate: 8.0 loads it. 9.7 refuses the reload and goes
	// on serving the previous one, so there it gets to be expired the only
	// way left, by running out while it is served.
	if v, series := instanceVersion(t, mInst); series == "8.0" {
		third, warn := ca.install(t, mInst, m, time.Now().Add(-time.Hour))
		t.Logf("MySQL %s: RELOAD TLS with an expired certificate (serial %s): accepted, warnings %q", v, third, warn)
	} else {
		before := am2ServedSerial(t, mInst)
		third, _, err := ca.load(t, mInst, m, time.Now().Add(-time.Hour))
		t.Logf("MySQL %s: RELOAD TLS with an expired certificate (serial %s): %s", v, third, cmErrno(err))
		if got := am2ServedSerial(t, mInst); mysqlErrNumber(err) != am2ErrTLSRefused || got != before {
			t.Fatalf("expired certificate: reload %v, served serial %s; measured errno %d and still %s", err, got, am2ErrTLSRefused, before)
		}
		flows("after the refused reload", id)
		notAfter := time.Now().Add(20 * time.Second)
		short, warn := ca.install(t, mInst, m, notAfter)
		t.Logf("RELOAD TLS with a short-lived certificate (serial %s): accepted, warnings %q", short, warn)
		time.Sleep(time.Until(notAfter.Add(2 * time.Second)))
		if got := am2ServedSerial(t, mInst); got != short {
			t.Fatalf("served serial %s after expiry, want still %s", got, short)
		}
	}
	time.Sleep(5 * time.Second)
	flows("5 s after the reload, expired certificate", id)

	stopped := time.Now()
	amExec(t, r, "STOP REPLICA IO_THREAD", "START REPLICA IO_THREAD")
	am2Until(t, "the reconnect fails on the expired certificate", 30*time.Second, func() (bool, string) {
		st := amReplStatus(t, r)
		return st["Last_IO_Errno"] != "0", st["Replica_IO_Running"] + " " + st["Last_IO_Errno"]
	})
	time.Sleep(3 * time.Second)
	st := amReplStatus(t, r)
	t.Logf("STOP/START IO_THREAD, expired certificate: IO=%s Last_IO_Errno=%s %s; SQL=%s", st["Replica_IO_Running"],
		st["Last_IO_Errno"], st["Last_IO_Error"], st["Replica_SQL_Running"])
	if st["Replica_IO_Running"] != "Connecting" || st["Last_IO_Errno"] != "2026" || st["Replica_SQL_Running"] != "Yes" ||
		!strings.Contains(st["Last_IO_Error"], "certificate verify failed") {
		t.Errorf("reconnect with an expired certificate: IO %s errno %s %q; want Connecting, 2026, certificate verify failed",
			st["Replica_IO_Running"], st["Last_IO_Errno"], st["Last_IO_Error"])
	}
	// The source's side of the stopped session stays for a while: only it,
	// never a new one.
	left := am2Dumps(t, m, "am2_repl")
	t.Logf("source sessions after the failed reconnect: %v (the stopped one was %s)", left, id)
	if len(left) != 0 && !slices.Equal(left, []string{id}) {
		t.Errorf("sessions on the source = %v, want none or only the stopped %s", left, id)
	}
	am2Until(t, "the stopped session leaves the source", 90*time.Second, func() (bool, string) {
		ids := am2Dumps(t, m, "am2_repl")
		return len(ids) == 0, fmt.Sprint(ids)
	})
	t.Logf("the stopped session left the source %v after STOP REPLICA IO_THREAD", time.Since(stopped).Round(time.Second))

	// Control: it was the certificate. With a valid one the retrying IO
	// thread connects again by itself.
	ca.install(t, mInst, m, time.Now().Add(24*time.Hour))
	am2Until(t, "IO runs again", 30*time.Second, func() (bool, string) {
		st := amReplStatus(t, r)
		return st["Replica_IO_Running"] == "Yes", st["Replica_IO_Running"] + " " + st["Last_IO_Errno"]
	})
	flows("valid certificate again", am2OneDump(t, m, "am2_repl"))
}

func TestAccountMeasurements2_U10(t *testing.T) {
	for _, method := range []string{"clone", "dump"} {
		t.Run(method, func(t *testing.T) {
			mInst, m := amStart(t, cloneArgs...)
			cInst, c := amStart(t, cloneArgs...)
			host := testmysql.HostIP(t)
			am2Create(t, m, "am2_repl", host, amPassword, "REPLICATION SLAVE")
			amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)")
			// "late" is dropped after the target connected, "early" before.
			var temps []string
			for _, when := range []string{"late", "early"} {
				var user string
				if method == "clone" {
					user = "dbpanel_klon_" + map[string]string{"late": "0000000a", "early": "0000000b"}[when]
					am2Create(t, m, user, host, amPassword, "BACKUP_ADMIN")
				} else {
					user = "dbpanel_dump_" + map[string]string{"late": "0000000c", "early": "0000000d"}[when]
					r := dispatch(t, mInst.Host(), "mysql.createDumpUser", proto.DumpUserParams{User: user, Password: amPassword,
						FromHost: host, RequireSSL: true})
					if !r.OK {
						t.Fatalf("createDumpUser: %+v", r.Error)
					}
					grants := amStrings(t, m, "SHOW GRANTS FOR "+am2Account(user, host))
					t.Logf("%s grants: %q", user, grants)
					if len(grants) == 0 || !strings.Contains(strings.Join(grants, ";"), "SELECT") {
						t.Fatalf("grants of %s = %q", user, grants)
					}
				}
				temps = append(temps, user)
			}
			late, early := temps[0], temps[1]
			params := proto.SnapshotParams{Host: host, Port: mInst.Port, User: late, Password: amPassword, SSL: true, EstimateBytes: 1 << 20}
			cmd := "mysql.cloneFrom"
			if method == "dump" {
				cmd = "mysql.dumpFrom"
			}
			res := snapshotResult(t, rootRig(cInst).run(t, cmd, params))
			if res.Method != method {
				t.Fatalf("method = %s, want %s", res.Method, method)
			}
			// CLONE restarted the server: c's pool reconnects.
			if n := amString(t, c, "SELECT COUNT(*) FROM db.t"); n != "1" {
				t.Fatalf("data not copied: %s rows", n)
			}
			for _, u := range temps {
				if !amHas(t, c, u) {
					t.Fatalf("the %s copy did not bring %s to the target", method, u)
				}
				if errno := am2Login(t, cInst, u, amPassword); errno != 0 {
					t.Fatalf("%s does not log in on the target after the copy: errno %d", u, errno)
				}
			}
			t.Logf("after the %s copy the target has %v and both log in there", method, temps)

			amExec(t, m, "DROP USER IF EXISTS "+am2Account(early, host))
			amExec(t, c, "SET GLOBAL super_read_only=ON")
			am2Point(t, c, mInst, "am2_repl", "")
			am2Streaming(t, m, c)
			if amHas(t, c, early) || !amHas(t, c, late) {
				t.Fatalf("after connecting: %s on target=%v, %s on target=%v; want gone, still there",
					early, amHas(t, c, early), late, amHas(t, c, late))
			}
			amExec(t, m, "DROP USER IF EXISTS "+am2Account(late, host))
			am2Streaming(t, m, c)
			amExec(t, m, "INSERT INTO db.t VALUES (2)")
			am2Streaming(t, m, c)
			st := amReplStatus(t, c)
			t.Logf("%s: dropped before connecting (%s) on target=%v; dropped after (%s) on target=%v; SQL=%s errno %s", method,
				early, amHas(t, c, early), late, amHas(t, c, late), st["Replica_SQL_Running"], st["Last_SQL_Errno"])
			for _, u := range temps {
				if amHas(t, c, u) {
					t.Errorf("%s is left on the target", u)
				}
				if errno := am2Login(t, cInst, u, amPassword); errno != 1045 {
					t.Errorf("%s on the target after the drop: errno %d, want 1045", u, errno)
				}
			}
			if errant := amString(t, c, "SELECT GTID_SUBTRACT(@@global.gtid_executed, ?)", amString(t, m, "SELECT @@global.gtid_executed")); errant != "" {
				t.Errorf("errant GTIDs on the target: %s", errant)
			}
		})
	}
}

// U-12, twice: with the recipient's defaults (the product sets none of the
// clone concurrency variables) and with its autotuning off, where it opens
// clone_max_concurrency workers.
func TestAccountMeasurements2_U12(t *testing.T) {
	t.Run("Defaults", func(t *testing.T) { am2DonorSessions(t) })
	t.Run("AutotuneOff", func(t *testing.T) { am2DonorSessions(t, "clone_autotune_concurrency=OFF") })
}

func am2DonorSessions(t *testing.T, recipient ...string) {
	mInst, m := amStart(t, cloneArgs...)
	cInst, c := amStart(t, append(slices.Clone(cloneArgs), recipient...)...)
	host := testmysql.HostIP(t)
	const user = "dbpanel_klon_0000000a"
	am2Create(t, m, user, host, amPassword, "BACKUP_ADMIN")
	amExec(t, m, "CREATE DATABASE big", "CREATE TABLE big.t (id INT AUTO_INCREMENT PRIMARY KEY, b LONGBLOB)")
	amUnlogged(t, m, "INSERT INTO big.t (b) VALUES (REPEAT(RANDOM_BYTES(1024), 8))")
	for range 15 {
		amUnlogged(t, m, "INSERT INTO big.t (b) SELECT b FROM big.t")
	}
	fi, err := os.Stat(filepath.Join(mInst.DataDir, "big", "t.ibd"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() < 200<<20 {
		t.Fatalf("table file = %d bytes, want at least 200 MB", fi.Size())
	}
	settings := amString(t, c, "SELECT CONCAT('clone_autotune_concurrency=', @@global.clone_autotune_concurrency, "+
		"' clone_max_concurrency=', @@global.clone_max_concurrency)")
	total := func() int {
		n, err := strconv.Atoi(amString(t, m, "SELECT COALESCE(SUM(TOTAL_CONNECTIONS), 0) FROM performance_schema.accounts WHERE USER = ?", user))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := total()

	stop, sampled := make(chan struct{}), make(chan struct{})
	highest, samples := 0, 0
	commands := map[string]bool{}
	var sampleErr error
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			rows, err := m.Query("SELECT COMMAND FROM information_schema.PROCESSLIST WHERE USER = ?", user)
			if err != nil {
				sampleErr = err
				return
			}
			n := 0
			for rows.Next() {
				var cmd string
				if err := rows.Scan(&cmd); err != nil {
					sampleErr = err
					break
				}
				commands[cmd] = true
				n++
			}
			rows.Close()
			samples++
			highest = max(highest, n)
		}
	}()
	rig := rootRig(cInst)
	start := time.Now()
	done := rig.run(t, "mysql.cloneFrom", proto.SnapshotParams{Host: host, Port: mInst.Port, User: user, Password: amPassword,
		SSL: true, EstimateBytes: uint64(fi.Size())})
	took := time.Since(start)
	close(stop)
	<-sampled
	res := snapshotResult(t, done)
	if sampleErr != nil {
		t.Fatal(sampleErr)
	}
	if n := amString(t, c, "SELECT COUNT(*) FROM big.t"); n != "32768" {
		t.Fatalf("rows after CLONE = %s, want 32768", n)
	}
	connections := total() - before
	t.Logf("table file %d MB, CLONE %d MB in %v (%s): highest simultaneous donor sessions of the account %d, "+
		"connections it made in all %d, commands seen %v, %d samples", fi.Size()>>20, res.Bytes>>20, took.Round(time.Millisecond),
		settings, highest, connections, commands, samples)
	if highest < 1 || connections < highest || samples < 50 {
		t.Errorf("highest=%d connections=%d samples=%d: the sampler did not see the CLONE", highest, connections, samples)
	}
}

// am2SocketQueue is the send queue, in bytes, of the server side of the TCP
// connection from client (ip:port) to serverPort.
func am2SocketQueue(t *testing.T, serverPort int, client string) int64 {
	t.Helper()
	_, p, err := net.SplitHostPort(client)
	if err != nil {
		t.Fatal(err)
	}
	cport, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", serverPort)) && strings.HasSuffix(f[2], fmt.Sprintf(":%04X", cport)) {
			tx, _, _ := strings.Cut(f[4], ":")
			n, err := strconv.ParseInt(tx, 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("no socket from %s to port %d", client, serverPort)
	return 0
}

func TestAccountMeasurements2_U13(t *testing.T) {
	mInst, m := amStart(t)
	host := testmysql.HostIP(t)
	bin := mysql.FindClientTool(mInst.Layout().MysqldPath, "mysqlbinlog")
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("not measurable here: no mysqlbinlog: %v", err)
	}
	am2Create(t, m, "am2_dump", host, amPassword, "REPLICATION SLAVE")
	amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT AUTO_INCREMENT PRIMARY KEY, b LONGBLOB)")
	first := am2BinaryLogs(t, m)[0]
	t.Logf("net_write_timeout=%s replica_net_timeout=%s", amString(t, m, "SELECT @@global.net_write_timeout"),
		amString(t, m, "SELECT @@global.replica_net_timeout"))

	n := 0
	// client starts a mysqlbinlog that follows the source's log for ever.
	client := func(t *testing.T) (*os.Process, string, string) {
		n++
		cmd := exec.Command(bin, "--no-defaults", "--read-from-remote-source=BINLOG-DUMP-GTIDS", "--stop-never",
			"--connection-server-id="+strconv.Itoa(7000+n), "--ssl-mode=REQUIRED", "--host="+host,
			"--port="+strconv.Itoa(mInst.Port), "--user=am2_dump", first)
		cmd.Env = append(os.Environ(), "MYSQL_PWD="+amPassword)
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cmd.Process.Kill()
			cmd.Wait()
		})
		id := am2OneDump(t, m, "am2_dump")
		addr := amString(t, m, "SELECT HOST FROM information_schema.PROCESSLIST WHERE ID = "+id)
		return cmd.Process, id, addr
	}
	// check kills the dump and requires its thread to end within 10 s.
	check := func(t *testing.T, what, id string) {
		t.Helper()
		listed, thread := am2Kill(t, m, id)
		t.Logf("%s: KILL, left the process list after %v, thread ended after %v", what, listed, thread)
		if thread > 10*time.Second {
			t.Errorf("%s: thread ended %v after KILL, want at most 10 s", what, thread)
		}
	}

	// The instrument: a killed session with a large open transaction leaves
	// the process list long before its thread has rolled back and ended.
	t.Run("ControlThreadOutlivesProcessList", func(t *testing.T) {
		amExec(t, m, "CREATE TABLE db.big (id INT AUTO_INCREMENT PRIMARY KEY, v CHAR(200) NOT NULL)")
		c, n := cmPin(t, m)
		for i, q := range append([]string{"BEGIN", "INSERT INTO db.big (v) VALUES ('x')"},
			slices.Repeat([]string{"INSERT INTO db.big (v) SELECT v FROM db.big"}, 18)...) {
			if _, err := c.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("statement %d: %v", i, err)
			}
		}
		listed, thread := am2Kill(t, m, strconv.FormatUint(n, 10))
		t.Logf("open transaction of 262144 rows: left the process list after %v, thread ended after %v", listed, thread)
		if thread < listed+200*time.Millisecond {
			t.Errorf("thread ended %v after KILL, process list %v: the two views were not told apart", thread, listed)
		}
	})

	t.Run("ControlClientReading", func(t *testing.T) {
		_, id, _ := client(t)
		check(t, "client reading, idle", id)
	})
	t.Run("StoppedClientNothingToSend", func(t *testing.T) {
		p, id, _ := client(t)
		if err := p.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		check(t, "client stopped, nothing to send", id)
	})
	t.Run("StoppedClientSendBlocked", func(t *testing.T) {
		for run := 1; run <= 3; run++ {
			p, id, addr := client(t)
			if err := p.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			for range 32 {
				amExec(t, m, "INSERT INTO db.t (b) VALUES (REPEAT('x', 2*1024*1024))")
			}
			var queued int64
			am2Until(t, "the send blocks", 20*time.Second, func() (bool, string) {
				queued = am2SocketQueue(t, mInst.Port, addr)
				return queued > 64<<10, strconv.FormatInt(queued, 10)
			})
			time.Sleep(3 * time.Second)
			later, state := am2SocketQueue(t, mInst.Port, addr), cmThreadState(t, m, am2Uint(t, id))
			t.Logf("run %d: send queue %d bytes, 3 s later %d; thread %s", run, queued, later, state)
			if later == 0 || !strings.Contains(state, `"Sending to client"`) {
				t.Fatalf("the dump thread is not blocked on the send: queue %d, %s", later, state)
			}
			check(t, "client stopped, send blocked", id)
			p.Kill()
		}
	})
}

// am2Uint is s as a connection id.
func am2Uint(t *testing.T, s string) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// am2Accounts are the accounts of mysql.user that the test is about.
func am2Accounts(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return amStrings(t, db, "SELECT CONCAT(user, '@', host) FROM mysql.user WHERE user LIKE 'am2%' OR user LIKE 'dbpanel%' ORDER BY 1")
}

// am2Rows are the rows of the other grant tables naming the target's own
// accounts.
func am2Rows(t *testing.T, db *sql.DB) string {
	t.Helper()
	return amString(t, db, "SELECT CONCAT('db=', (SELECT COUNT(*) FROM mysql.db WHERE user = 'am2_x'), "+
		"' global_grants=', (SELECT COUNT(*) FROM mysql.global_grants WHERE user = 'am2_x'), "+
		"' tables_priv=', (SELECT COUNT(*) FROM mysql.tables_priv WHERE user = 'am2_x'))")
}

func TestAccountMeasurements2_U14(t *testing.T) {
	ctx := context.Background()
	const masterPw, targetPw = "Am2-master-Pw1", "Am2-target-Pw2"
	mInst, m := amStart(t)
	host := testmysql.HostIP(t)
	am2Create(t, m, "dbpanel_cek", "%", masterPw, "")
	am2Create(t, m, "am2_master", "%", masterPw, "")
	am2Create(t, m, "am2_dumper", host, masterPw, "SELECT, RELOAD, LOCK TABLES, SHOW VIEW, EVENT, TRIGGER")
	amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)", "INSERT INTO db.t VALUES (1)")
	params := proto.SnapshotParams{Host: host, Port: mInst.Port, User: "am2_dumper", Password: masterPw, SSL: true, EstimateBytes: 1 << 20}

	// target is a server with accounts of its own.
	target := func(t *testing.T) (*testmysql.Instance, *sql.DB) {
		inst, db := amStart(t)
		am2Create(t, db, "am2_x", "%", targetPw, "")
		amExec(t, db, "CREATE DATABASE local", "CREATE TABLE local.t (id INT)",
			"GRANT SELECT ON local.* TO 'am2_x'@'%'", "GRANT INSERT ON local.t TO 'am2_x'@'%'",
			"GRANT BACKUP_ADMIN ON *.* TO 'am2_x'@'%'")
		am2Create(t, db, "dbpanel_cek", "%", targetPw, "")
		am2Create(t, db, "dbpanel_r9_00000001", host, targetPw, "REPLICATION SLAVE")
		return inst, db
	}
	type login struct {
		user, password string
		errno          uint16
	}
	verify := func(t *testing.T, what string, inst *testmysql.Instance, want ...login) {
		t.Helper()
		for _, l := range want {
			which := "target's"
			if l.password == masterPw {
				which = "source's"
			}
			got := am2Login(t, inst, l.user, l.password)
			t.Logf("%s: login %s with the %s password: errno %d", what, l.user, which, got)
			if got != l.errno {
				t.Errorf("%s: %s with the %s password: errno %d, want %d", what, l.user, which, got, l.errno)
			}
		}
	}
	targetOnly := []login{{"am2_x", targetPw, 0}, {"dbpanel_cek", targetPw, 0}, {"dbpanel_r9_00000001", targetPw, 0},
		{"dbpanel_cek", masterPw, 1045}, {"am2_master", masterPw, 1045}}
	sourceOnly := []login{{"am2_x", targetPw, 1045}, {"dbpanel_cek", targetPw, 1045}, {"dbpanel_r9_00000001", targetPw, 1045},
		{"dbpanel_cek", masterPw, 0}, {"am2_master", masterPw, 0}}
	wantAccounts := am2Accounts(t, m)
	// The whole of mysql.user, password hashes and TLS requirement included.
	const userTable = "SELECT CONCAT(user, '@', host, ' ', ssl_type, ' ', HEX(authentication_string)) FROM mysql.user ORDER BY 1"
	wantTable := amStrings(t, m, userTable)

	t.Run("BeforeAndAfterFlush", func(t *testing.T) {
		inst, db := target(t)
		verify(t, "before the load", inst, targetOnly...)
		t.Logf("before the load: accounts %v, am2_x rows %s", am2Accounts(t, db), am2Rows(t, db))
		if got := am2Rows(t, db); got != "db=1 global_grants=1 tables_priv=1" {
			t.Fatalf("the target's extra grants are not there: %s", got)
		}

		// The agent's own arguments, without the flush it adds.
		l := inst.Layout()
		dir := t.TempDir()
		write := func(name string, p proto.ConnectParams, socket string, extra string) string {
			content, err := mysql.ClientDefaults(p, socket, l.Port)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte(content+extra), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		params := verified(t, inst.Host(), params).(proto.SnapshotParams)
		src := write("source.cnf", proto.ConnectParams{User: params.User, Password: params.Password, Host: params.Host, Port: params.Port}, "",
			mysql.SourceTLSOptions(params))
		local := write("local.cnf", proto.ConnectParams{User: "root"}, l.Socket, "")
		amExec(t, db, resetStatement(t, db))
		lctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		dumpArgs := mysql.SourceDumpArgs(src, params, "ON")
		if !slices.Contains(dumpArgs, "--all-databases") || slices.ContainsFunc(dumpArgs, func(a string) bool { return strings.Contains(a, "flush-privileges") }) {
			t.Fatalf("dump arguments = %q", dumpArgs)
		}
		dump := exec.CommandContext(lctx, mysql.FindClientTool(l.MysqldPath, "mysqldump"), dumpArgs...)
		var dumpOut, dumpErr strings.Builder
		dump.Stdout, dump.Stderr = &dumpOut, &dumpErr
		if err := dump.Run(); err != nil {
			t.Fatalf("mysqldump: %v\n%s", err, dumpErr.String())
		}
		if strings.Contains(strings.ToUpper(dumpOut.String()), "\nFLUSH PRIVILEGES") {
			t.Fatal("the dump flushes by itself")
		}
		load := exec.CommandContext(lctx, mysql.FindClientTool(l.MysqldPath, "mysql"), mysql.LoadArgs(local)...)
		load.Stdin = strings.NewReader(dumpOut.String())
		if out, err := load.CombinedOutput(); err != nil {
			t.Fatalf("load: %v\n%s", err, out)
		}

		t.Logf("loaded, not flushed: accounts %v, am2_x rows %s", am2Accounts(t, db), am2Rows(t, db))
		if got := am2Accounts(t, db); !slices.Equal(got, wantAccounts) {
			t.Errorf("mysql.user after the load = %v, want the source's %v", got, wantAccounts)
		}
		if got := am2Rows(t, db); got != "db=0 global_grants=0 tables_priv=0" {
			t.Errorf("rows of the target's account after the load: %s", got)
		}
		verify(t, "loaded, before FLUSH PRIVILEGES", inst, targetOnly...)
		amExec(t, db, "FLUSH NO_WRITE_TO_BINLOG PRIVILEGES")
		verify(t, "after FLUSH PRIVILEGES", inst, sourceOnly...)
		if got := amStrings(t, db, userTable); !slices.Equal(got, wantTable) {
			t.Errorf("mysql.user differs from the source's:\n%q\n%q", got, wantTable)
		}
		t.Logf("mysql.user (%d rows, hashes and TLS requirement included) equals the source's", len(wantTable))
		if got := am2Accounts(t, db); !slices.Equal(got, wantAccounts) {
			t.Errorf("mysql.user after the flush = %v, want %v", got, wantAccounts)
		}
	})

	t.Run("ThroughDumpFrom", func(t *testing.T) {
		inst, db := target(t)
		verify(t, "before the load", inst, targetOnly...)
		amExec(t, db, "SET GLOBAL super_read_only=ON")
		res := snapshotResult(t, rootRig(inst).run(t, "mysql.dumpFrom", params))
		got := am2Accounts(t, db)
		t.Logf("mysql.dumpFrom (method %s): accounts %v, am2_x rows %s", res.Method, got, am2Rows(t, db))
		if !slices.Equal(got, wantAccounts) || am2Rows(t, db) != "db=0 global_grants=0 tables_priv=0" {
			t.Errorf("accounts after mysql.dumpFrom = %v (%s), want the source's %v", got, am2Rows(t, db), wantAccounts)
		}
		verify(t, "after mysql.dumpFrom", inst, sourceOnly...)
		if ro, sro := cmFlags(t, db); !ro || !sro {
			t.Errorf("flags after the load: read_only=%v super_read_only=%v", ro, sro)
		}
	})
}
