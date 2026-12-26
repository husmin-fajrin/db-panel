package mysql

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"
)

// The promote lock marker (spec 5.1): the old master records, as a GRANT
// SELECT on a schema that is never created, to which candidate it locked
// itself for. The grant is written outside the binary log, so it never
// reaches a replica, and it is read back by dbpanel_cek's own SHOW
// GRANTS. Three forms:
//
//	absent                          no dbp- grant at all
//	dbp-<uuid>-<nonce>-<boot>       a lock for the candidate with server_uuid
//	                                <uuid> (32 lowercase hex), nonce (16) and
//	                                the MySQL start time (8 hex digits)
//	dbp-<uuid>-<nonce>-<boot>-u     the same, written by a lease-rule agent
//	                                (64 characters, MySQL's limit): the lease
//	                                rule applies (spec 6.1)
//	dbp-nobody                      locked for nobody

type markerKind int

const (
	markerAbsent markerKind = iota // no dbp- grant at all
	markerLock                     // dbp-<uuid>-<nonce>-<boot>
	markerNobody                   // dbp-nobody
)

// promoteMarker is one parsed marker.
type promoteMarker struct {
	Kind  markerKind
	UUID  string // 32 lowercase hex, markerLock only
	Nonce string // 16 lowercase hex, markerLock only
	Boot  int64  // Unix seconds, markerLock only
	// Lease is the "-u" form: the lease rule applies (spec 6.1). The 62
	// character form is a lock without it.
	Lease bool
}

const (
	nobodyMarkerName = "dbp-nobody"
	markerPrefix     = "dbp-"
	// markerBudget bounds one markPromote as a whole.
	markerBudget = time.Minute
)

// lockMarkerRe is the 62-character form, the only one a 5b-3c agent knows; it
// never matches the -u form.
var lockMarkerRe = regexp.MustCompile(`^dbp-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{8})$`)

// lockMarkerURe is the -u form: lockMarkerRe's shape and the suffix -u,
// nothing else.
var lockMarkerURe = regexp.MustCompile(`^dbp-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{8})-u$`)

// lockMarkerName is the schema name of a lock marker: 62 characters.
func lockMarkerName(uuid, nonce string, boot int64) string {
	return fmt.Sprintf("%s%s-%s-%08x", markerPrefix, uuid, nonce, boot)
}

// lockMarkerNameU is the schema name of a lock marker with the lease rule:
// the 62-character form and -u, 64 characters (U-D3 measured: MySQL takes
// 64, so the start time keeps its 8 digits).
func lockMarkerNameU(uuid, nonce string, boot int64) string {
	return lockMarkerName(uuid, nonce, boot) + "-u"
}

// newLockNonce is a random nonce: 16 lowercase hex digits.
// A var so that a test can take a nonce beforehand.
var newLockNonce = func() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("buat nonce: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// sameBoot reports whether two start times read are the same start of
// mysqld: they differ by the rounding of three clock reads, two seconds at
// most.
func sameBoot(a, b int64) bool {
	d := a - b
	return d >= -2 && d <= 2
}

// markerObjectRe cuts a privilege grant line at its object: what follows
// the first " ON ", past an optional PROCEDURE, FUNCTION or TABLE keyword.
// Only that position is ever tested for dbp-; the account (after TO), a
// role, or a column never is.
var markerObjectRe = regexp.MustCompile(`^GRANT .*? ON (?:(?:PROCEDURE|FUNCTION|TABLE) )?(.*)$`)

// oddMarkerPrefix starts the pseudo name markerSchemas gives a grant whose
// object name starts with dbp- but is not a database-level grant in the
// backtick or double-quote form (a routine or table of a dbp- schema, an
// unquoted form): no form matches it, so the account reads as unreadable,
// never as absent.
const oddMarkerPrefix = "\x00"

// unquoteIdent reads one quoted identifier at the start of s and returns
// its name and the rest of s.
func unquoteIdent(s string) (name, rest string, ok bool) {
	if s == "" || (s[0] != '`' && s[0] != '"') {
		return "", "", false
	}
	q := s[0]
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] != q {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == q {
			b.WriteByte(q)
			i++
			continue
		}
		return b.String(), s[i+1:], true
	}
	return "", "", false
}

// markerSchemas returns the dbp- schemas of the database-level grants in
// lines, unquoted, in order. A grant whose object name starts with dbp- in
// any other shape (table or routine, unquoted) gives oddMarkerPrefix plus
// the line. Grants on other objects are ignored, whatever the account
// host, a role or a column is called.
func markerSchemas(lines []string) []string {
	var out []string
	for _, l := range lines {
		m := markerObjectRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		obj := m[1]
		name, rest, ok := unquoteIdent(obj)
		if !ok {
			if strings.HasPrefix(obj, markerPrefix) {
				out = append(out, oddMarkerPrefix+l)
			}
			continue
		}
		if !strings.HasPrefix(name, markerPrefix) {
			// A table or routine whose own name starts with dbp-.
			if sub, ok := strings.CutPrefix(rest, "."); ok {
				if n2, _, ok := unquoteIdent(sub); (ok && strings.HasPrefix(n2, markerPrefix)) || (!ok && strings.HasPrefix(sub, markerPrefix)) {
					out = append(out, oddMarkerPrefix+l)
				}
			}
			continue
		}
		if rest == ".*" || strings.HasPrefix(rest, ".* TO ") {
			out = append(out, name)
		} else {
			out = append(out, oddMarkerPrefix+l)
		}
	}
	return out
}

// markerGrantNames names the dbp- schema of every grant in lines that
// markerSchemas returns, the odd ones included: a table or routine grant in a
// dbp- schema names that schema. whole is false when some grant's dbp- schema
// cannot be named (an unquoted form), so that nothing can be said about it.
// A grant on a table whose own name starts with dbp- in another schema is
// no marker (a candidate reads markers as schemas) and names nothing.
func markerGrantNames(lines []string) (names []string, whole bool) {
	whole = true
	for _, s := range markerSchemas(lines) {
		line, odd := strings.CutPrefix(s, oddMarkerPrefix)
		if !odd {
			names = append(names, s)
			continue
		}
		m := markerObjectRe.FindStringSubmatch(line)
		if m == nil {
			whole = false
			continue
		}
		name, _, ok := unquoteIdent(m[1])
		switch {
		case !ok:
			whole = false
		case strings.HasPrefix(name, markerPrefix):
			names = append(names, name)
		}
	}
	return names, whole
}

// errMarkerShape is readOwnMarker's error when the dbpanel_cek rows were
// read whole but do not make one marker (ruling R282, N-1): two dbp- grants in
// one row, a dbp- name that matches no form, rows that differ, or privilege
// rows left with no account. names are the dbp- schemas every grant found
// names, in the order read; whole is false when some grant's schema could not
// be named, so that it cannot be said that no -u grant stands. Its text is the
// read's own.
type errMarkerShape struct {
	err   error
	names []string
	whole bool
}

func (e *errMarkerShape) Error() string { return e.err.Error() }
func (e *errMarkerShape) Unwrap() error { return e.err }

// leaseMarkers are the -u lock markers among the names, each once.
func (e *errMarkerShape) leaseMarkers() []promoteMarker {
	var out []promoteMarker
	for _, n := range e.names {
		m, err := parseMarkerName(n)
		if err != nil || m.Kind != markerLock || !m.Lease || slices.Contains(out, m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// parseMarkerGrants reads the marker out of the grant lines of one account
// row. An error means two dbp- grants, or a dbp- name that matches no form:
// never "absent".
func parseMarkerGrants(lines []string) (promoteMarker, error) {
	names := markerSchemas(lines)
	switch len(names) {
	case 0:
		return promoteMarker{}, nil
	case 1:
	default:
		return promoteMarker{}, fmt.Errorf("%d tanda kunci promote di satu akun", len(names))
	}
	return parseMarkerName(names[0])
}

func parseMarkerName(name string) (promoteMarker, error) {
	if name == nobodyMarkerName {
		return promoteMarker{Kind: markerNobody}, nil
	}
	lease := false
	m := lockMarkerRe.FindStringSubmatch(name)
	if m == nil {
		if m = lockMarkerURe.FindStringSubmatch(name); m != nil {
			lease = true
		}
	}
	if m == nil {
		return promoteMarker{}, fmt.Errorf("tanda kunci promote %q tidak cocok dengan bentuk mana pun", name)
	}
	boot, err := strconv.ParseInt(m[3], 16, 64)
	if err != nil {
		return promoteMarker{}, fmt.Errorf("waktu mulai pada tanda kunci %q: %w", name, err)
	}
	return promoteMarker{Kind: markerLock, UUID: m[1], Nonce: m[2], Boot: boot, Lease: lease}, nil
}

// queryRower is the one-method part of *sql.DB and *sql.Conn the readers use.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readBootEpoch is the start time of mysqld: UNIX_TIMESTAMP() minus Uptime,
// both read on q, which must be one connection (a *sql.Conn). Rounding
// makes two reads of one start differ by a second at most.
func readBootEpoch(ctx context.Context, q queryRower) (int64, error) {
	var now int64
	if err := q.QueryRowContext(ctx, "SELECT UNIX_TIMESTAMP()").Scan(&now); err != nil {
		return 0, fmt.Errorf("baca UNIX_TIMESTAMP(): %w", err)
	}
	var name string
	var up int64
	if err := q.QueryRowContext(ctx, "SHOW GLOBAL STATUS LIKE 'Uptime'").Scan(&name, &up); err != nil {
		return 0, fmt.Errorf("baca Uptime: %w", err)
	}
	if up < 0 || now <= 0 {
		return 0, fmt.Errorf("waktu mulai MySQL tidak terbaca (sekarang %d, Uptime %d)", now, up)
	}
	return now - up, nil
}

// discardConn makes the pool close c when it is released: the session
// variables a marker statement sets (sql_log_bin above all) must never go
// back to the pool.
func discardConn(c *sql.Conn) {
	c.Raw(func(any) error { return driver.ErrBadConn })
	c.Close()
}

func quoteIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func replAccount(host string) string { return quoteString(checkUserName) + "@" + quoteString(host) }

// markerReadSets make SHOW GRANTS print backtick quotes whatever the
// server's own settings are (U-AG1-1).
var markerReadSets = []string{"SET SESSION sql_quote_show_create=ON", "SET SESSION sql_mode=''"}

func setReadQuoting(ctx context.Context, conn *sql.Conn) error {
	for _, q := range markerReadSets {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

// hostGrants is the grant lines of dbpanel_cek@host. conn has had
// setReadQuoting.
func hostGrants(ctx context.Context, conn *sql.Conn, host string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SHOW GRANTS FOR "+replAccount(host))
	if err != nil {
		return nil, fmt.Errorf("SHOW GRANTS untuk %s@%s: %w", checkUserName, host, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// markPromote writes name (a lock marker or dbp-nobody) on every
// dbpanel_cek host row of the server db is connected to: outside the
// binary log, on one dedicated connection (discarded afterwards, so no
// session variable returns to the pool), lifting super_read_only (through g,
// never by itself) only when it reads ON. It GRANTs name on each row first,
// then REVOKEs every other dbp- grant it reads there, and reads every row
// back: exactly one marker, equal to name, else an error. A failure at any
// point leaves the old marker, or two markers, or the new one on some rows:
// never no marker where one existed, and readOwnMarker reads each of those
// as an error.
//
// What bounds the statements: lock_wait_timeout (10 s, the guard's) for the
// wait on a lock, and the context (one minute in all). max_execution_time
// is set too but MySQL applies it to SELECT only. A statement the context
// cancels may still commit on the server afterwards, so an error from
// markPromote means "unknown", never "not written"; the caller reads the
// marker again before it trusts any state. The pool must allow two
// connections (this one and the lift's).
func markPromote(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any)) (err error) {
	return markPromoteOpt(ctx, db, g, name, logf, false)
}

// errNoReplAccount: the server has no dbpanel_cek account. No marker can
// exist there (it is a grant to that account, and the candidate reads it as
// that account), so nothing ever lifts for it and a guard has nothing to
// reset. Its text is the one the marker errors always had.
type errNoReplAccount struct{}

func (errNoReplAccount) Error() string { return fmt.Sprintf("akun %s tidak ada", checkUserName) }

// errOrphanMarker: the server has no dbpanel_cek account, but the grant
// tables still hold privilege rows of that name for a dbp- schema (left by a
// hand edit of the grant tables on the donor of a copy). An account created
// later would inherit them, marker included, so they read as an unreadable
// marker, never as "none". markNobodyUnderFlock removes them.
type errOrphanMarker struct{ rows int }

func (e *errOrphanMarker) Error() string {
	return fmt.Sprintf("akun %s tidak ada, tetapi tabel hak MySQL masih memuat %d baris hak %s untuk skema dbp-", checkUserName, e.rows, checkUserName)
}

// markerPrivTables are the grant tables whose rows can carry a hak on a
// dbp- schema for an account: database, table, column and routine level.
var markerPrivTables = []string{"db", "tables_priv", "columns_priv", "procs_priv"}

// orphanMarkerRows counts the rows of the grant tables for dbpanel_cek on a
// schema whose name starts with dbp-. A table that cannot be read is an error
// (unreadable, never zero).
func orphanMarkerRows(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int, error) {
	total := 0
	for _, t := range markerPrivTables {
		var n int
		if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql."+t+" WHERE User = ? AND Db LIKE 'dbp-%'", checkUserName).Scan(&n); err != nil {
			return 0, fmt.Errorf("baca mysql.%s: %w", t, err)
		}
		total += n
	}
	return total, nil
}

// errMarkerNoLift: markPromoteOpt with noLift found super_read_only ON and
// wrote nothing.
var errMarkerNoLift = errors.New("super_read_only menyala dan pengangkatan tidak diizinkan di sini; tanda kunci tidak ditulis")

// markPromoteOpt is markPromote; with noLift it never lifts super_read_only:
// when it reads ON, nothing is written and errMarkerNoLift is returned.
//
// An error that proves no GRANT of name took effect (markerTrace.unwritten)
// is returned as a *markerUnwrittenError around it (ruling R288, A9), except
// errNoReplAccount, which stays itself.
func markPromoteOpt(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any), noLift bool) (err error) {
	tr := &markerTrace{}
	defer func() { err = tr.proven(err) }()
	// The lock side writes the -u form (spec 6.1); the 62-character form is
	// still a name this writer accepts (a test of the mixed-version case, and
	// the shape every marker of an older agent has).
	if name != nobodyMarkerName && !lockMarkerRe.MatchString(name) && !lockMarkerURe.MatchString(name) {
		return fmt.Errorf("nama tanda kunci %q tidak sah", name)
	}
	ctx, cancel := context.WithTimeout(ctx, markerBudget)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	sets := []string{
		"SET SESSION sql_log_bin=0",
		"SET SESSION lock_wait_timeout = " + strconv.Itoa(guardLockWaitTimeout),
		"SET SESSION max_execution_time = " + strconv.Itoa(guardLockWaitTimeout*1000), // SELECT only
	}
	for _, q := range sets {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	if err := setReadQuoting(ctx, conn); err != nil {
		return err
	}
	var sro bool
	if err := conn.QueryRowContext(ctx, "SELECT @@GLOBAL.super_read_only").Scan(&sro); err != nil {
		return fmt.Errorf("baca super_read_only: %w", err)
	}
	if sro && noLift {
		return errMarkerNoLift
	}
	if sro {
		// Everything that can already be seen to make the write fail is
		// checked before super_read_only is lifted: a write that cannot
		// succeed never lifts (spec 5.4: the lift is for the write).
		if err := markerPreflight(ctx, conn); err != nil {
			return err
		}
		// The lift goes through liftedWrite (spec 6.10 steps 1-8): no lift
		// under a visible backup lock (S4), the GRANT and REVOKE bounded at
		// 2 s, the put-back first and the waiters killed (S5), its failure
		// in the result (S6).
		env := g.envFor(ctx, db, logf)
		return liftedWrite(ctx, env, liftMarker, func(ctx context.Context, _ *sql.Conn) error {
			return writeMarker(ctx, conn, db, env.admin, name, waitMarkerLifted, tr)
		})
	}
	// Without a lift (M is writable) the GRANT and the REVOKE can queue
	// behind a MySQL lock: they go through boundedExec (spec 6.10, S1/S2),
	// ended through an admin session opened before the first of them.
	// Under a lift another job holds (a rebuild's load), the bound is the
	// lifted one: 2 s (S1).
	admin := dbAdminOrNil(ctx, db)
	defer admin.Close()
	if g.lifting() {
		return writeMarker(ctx, conn, db, admin, name, waitMarkerLifted, tr)
	}
	return writeMarker(ctx, conn, db, admin, name, waitMarker, tr)
}

// markerTrace records, for one markPromoteOpt call, the GRANTs of the new
// marker's name that writeMarker sent and how the last of them ended (ruling
// R288, A9). writeMarker stops at the first GRANT that fails, so grantErr is
// the only failed one.
type markerTrace struct {
	// grants counts the GRANTs of name that returned (succeeded or failed).
	grants int
	// grantErr is the error of the last of them; nil when it succeeded.
	grantErr error
}

// grantEnded records a GRANT of name that returned err. tr may be nil.
func (tr *markerTrace) grantEnded(err error) {
	if tr == nil {
		return
	}
	tr.grants++
	tr.grantErr = err
}

// unwritten reports whether the write that ended with err is proven to have
// set no grant of its name (ruling R288, A9):
//   - no GRANT of name returned: writeMarker records every one it sends, so
//     none was sent, whatever kind of error ended the write;
//   - or exactly one GRANT of name returned, it failed, and its error is an
//     answer of the server and nothing else: that GRANT was refused by the
//     server and no earlier one (on another row) took effect.
//
// Anything else (a GRANT that succeeded on some row, a statement the client
// gave up on, a lost connection, a cancelled context, an error of any other
// kind) is not proven.
func (tr *markerTrace) unwritten(err error) bool {
	switch {
	case err == nil:
		return false
	case tr.grants == 0:
		return true
	case tr.grants == 1 && tr.grantErr != nil:
		return serverAnswerOnly(tr.grantErr)
	}
	return false
}

// serverAnswerOnly reports whether err is, along its whole chain, an error
// packet of the MySQL server (the driver's *MySQLError, which it builds only
// from such a packet): every error it wraps or joins leads to one, and none
// is a stopped statement (a client that gave up, S2/S3), a context's end, a
// lost connection or an error of any other kind. Anything it cannot classify
// is not an answer. Neither are 1317 (query interrupted) and 1053 (server
// shutting down): they end a statement wherever it is, perhaps after its work.
func serverAnswerOnly(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *drv.MySQLError:
		return e.Number != 1317 && e.Number != 1053
	case *stoppedError:
		return false
	case interface{ Unwrap() []error }:
		errs := e.Unwrap()
		if len(errs) == 0 {
			return false
		}
		for _, x := range errs {
			if !serverAnswerOnly(x) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return serverAnswerOnly(e.Unwrap())
	}
	return false
}

// proven is err, the write's error, as markPromoteOpt returns it. Its callers
// compare errNoReplAccount itself, so that one is not wrapped
// (markerProvenUnwritten knows it).
func (tr *markerTrace) proven(err error) error {
	if _, none := err.(errNoReplAccount); !none && tr.unwritten(err) {
		return &markerUnwrittenError{err: err}
	}
	return err
}

// markerUnwrittenError is the error of a marker write proven to have set no
// grant of its name (markerTrace.unwritten). Its text and its chain are the
// cause's.
type markerUnwrittenError struct{ err error }

func (e *markerUnwrittenError) Error() string { return e.err.Error() }
func (e *markerUnwrittenError) Unwrap() error { return e.err }

// markerProvenUnwritten reports whether err, the error of a markPromoteOpt
// call, proves that call set no grant of its name: also that the server has
// no account to grant it to.
func markerProvenUnwritten(err error) bool {
	if _, none := errors.AsType[errNoReplAccount](err); none {
		return true
	}
	_, ok := errors.AsType[*markerUnwrittenError](err)
	return ok
}

// markerSettle reads, on a session of its own, whether the dbp- grant of
// schema is now on host's row of the replication account (present) or gone:
// what a GRANT or REVOKE that was ended just before it landed left. done is
// true when the grants read as the statement wants.
func markerSettle(db *sql.DB, host, schema string, present bool) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		c, err := db.Conn(ctx)
		if err != nil {
			return false, fmt.Errorf("buka sambungan MySQL: %w", err)
		}
		defer discardConn(c)
		if err := setReadQuoting(ctx, c); err != nil {
			return false, err
		}
		lines, err := hostGrants(ctx, c, host)
		if err != nil {
			return false, err
		}
		return slices.Contains(markerSchemas(lines), schema) == present, nil
	}
}

// markerPreflight reads, without writing, what markPromote needs before it
// may lift: the replication account has a row, and no dbp- grant on it is in
// a form markPromote cannot revoke.
func markerPreflight(ctx context.Context, conn *sql.Conn) error {
	hosts, err := accountHosts(ctx, conn, checkUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", checkUserName, err)
	}
	if len(hosts) == 0 {
		return errNoReplAccount{}
	}
	for _, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return err
		}
		for _, old := range markerSchemas(lines) {
			if strings.HasPrefix(old, oddMarkerPrefix) {
				return fmt.Errorf("hak %s@%s yang memuat dbp- tidak bisa dicabut otomatis: %q", checkUserName, h, strings.TrimPrefix(old, oddMarkerPrefix))
			}
		}
	}
	return nil
}

// clearOrphanMarkerRows removes the privilege rows of dbpanel_cek for dbp-
// schemas that have no account (errOrphanMarker), on one dedicated
// connection outside the binary log, lifting super_read_only (through g,
// read_only stays on) only when it reads ON and only when such rows exist.
// With none it returns errNoReplAccount; with an account present it returns
// an error and removes nothing (the account's marker is markPromote's).
// The rows are read again after the removal: a count that is not zero is an
// error.
func clearOrphanMarkerRows(ctx context.Context, db *sql.DB, g *liftGate, logf func(level, format string, args ...any)) (err error) {
	ctx, cancel := context.WithTimeout(ctx, markerBudget)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	for _, q := range []string{
		"SET SESSION sql_log_bin=0",
		"SET SESSION lock_wait_timeout = " + strconv.Itoa(guardLockWaitTimeout),
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	hosts, err := accountHosts(ctx, conn, checkUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", checkUserName, err)
	}
	if len(hosts) > 0 {
		return fmt.Errorf("akun %s ada; hak yang tersisa bukan hak tanpa akun", checkUserName)
	}
	n, err := orphanMarkerRows(ctx, conn)
	if err != nil {
		return err
	}
	if n == 0 {
		return errNoReplAccount{}
	}
	var sro bool
	if err := conn.QueryRowContext(ctx, "SELECT @@GLOBAL.super_read_only").Scan(&sro); err != nil {
		return fmt.Errorf("baca super_read_only: %w", err)
	}
	if sro {
		// The lift and its put-back through liftedWrite (spec 6.10); its
		// result is the named err (S6).
		env := g.envFor(ctx, db, logf)
		return liftedWriteHold(ctx, env, liftMarker, func(ctx context.Context, h *liftHold) error {
			return deleteOrphanRows(ctx, conn, h.env.admin, waitMarkerLifted)
		})
	}
	return deleteOrphanRows(ctx, conn, nil, waitMarker)
}

// deleteOrphanRows removes the orphan marker rows on conn and reads them
// again: a count that is not zero is an error. Each statement goes through
// boundedExec with wait (under a lift waitMarkerLifted, step 5), admin
// ending one the client gave up on.
func deleteOrphanRows(ctx context.Context, conn *sql.Conn, admin *adminSession, wait time.Duration) error {
	for _, t := range markerPrivTables {
		q := "DELETE FROM mysql." + t + " WHERE User = " + quoteString(checkUserName) + " AND Db LIKE 'dbp-%'"
		if err := boundedExec(ctx, conn, admin, q, wait, nil); err != nil {
			return fmt.Errorf("hapus hak %s untuk skema dbp- di mysql.%s: %w", checkUserName, t, err)
		}
	}
	if err := boundedExec(ctx, conn, admin, "FLUSH PRIVILEGES", wait, nil); err != nil {
		return fmt.Errorf("FLUSH PRIVILEGES: %w", err)
	}
	if left, err := orphanMarkerRows(ctx, conn); err != nil {
		return err
	} else if left != 0 {
		return fmt.Errorf("masih ada %d baris hak %s untuk skema dbp- sesudah dihapus", left, checkUserName)
	}
	return nil
}

// readOwnMarker is the marker on every dbpanel_cek host row of the server
// db is connected to. Rows that differ, an account with no row, or a row
// whose grants do not parse are errors.
func readOwnMarker(ctx context.Context, db *sql.DB) (promoteMarker, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return promoteMarker{}, fmt.Errorf("buka sambungan MySQL: %w", err)
	}
	defer discardConn(conn)
	if err := setReadQuoting(ctx, conn); err != nil {
		return promoteMarker{}, err
	}
	hosts, err := accountHosts(ctx, conn, checkUserName)
	if err != nil {
		return promoteMarker{}, fmt.Errorf("baca baris akun %s: %w", checkUserName, err)
	}
	if len(hosts) == 0 {
		n, err := orphanMarkerRows(ctx, conn)
		if err != nil {
			return promoteMarker{}, err
		}
		if n > 0 {
			oerr := &errOrphanMarker{rows: n}
			names, err := orphanMarkerNames(ctx, conn)
			if err != nil {
				// The rows stand but cannot be named: never a shape.
				return promoteMarker{}, fmt.Errorf("%v; %w", oerr, err)
			}
			return promoteMarker{}, &errMarkerShape{err: oerr, names: names, whole: true}
		}
		return promoteMarker{}, errNoReplAccount{}
	}
	// Every row is read before a shape is judged, so that a shape error
	// names every dbp- grant there is (N-1); a row that cannot be read is
	// a read error, never a shape.
	var first promoteMarker
	var shapeErr error
	var names []string
	whole := true
	for i, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return promoteMarker{}, err
		}
		rowNames, rowWhole := markerGrantNames(lines)
		names, whole = append(names, rowNames...), whole && rowWhole
		m, err := parseMarkerGrants(lines)
		switch {
		case shapeErr != nil:
		case err != nil:
			shapeErr = fmt.Errorf("%s@%s: %w", checkUserName, h, err)
		case i == 0:
			first = m
		case m != first:
			shapeErr = fmt.Errorf("tanda kunci berbeda antara baris akun %s (%s dan %s)", checkUserName, hosts[0], h)
		}
	}
	if shapeErr != nil {
		return promoteMarker{}, &errMarkerShape{err: shapeErr, names: names, whole: whole}
	}
	return first, nil
}

// orphanMarkerNames are the dbp- schema names of the grant-table rows of
// dbpanel_cek (errOrphanMarker), every table read; a table that cannot be
// read is an error.
func orphanMarkerNames(ctx context.Context, conn *sql.Conn) ([]string, error) {
	var out []string
	for _, t := range markerPrivTables {
		rows, err := conn.QueryContext(ctx, "SELECT Db FROM mysql."+t+" WHERE User = ? AND Db LIKE 'dbp-%'", checkUserName)
		if err != nil {
			return nil, fmt.Errorf("baca mysql.%s: %w", t, err)
		}
		for rows.Next() {
			var db string
			if err := rows.Scan(&db); err != nil {
				rows.Close()
				return nil, fmt.Errorf("baca mysql.%s: %w", t, err)
			}
			out = append(out, db)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("baca mysql.%s: %w", t, err)
		}
	}
	return out, nil
}
