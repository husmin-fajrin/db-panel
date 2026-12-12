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
)

// The promote lock marker (spec 5.1): the old master records, as a GRANT
// SELECT on a schema that is never created, to which candidate it locked
// itself for. The grant is written outside the binary log, so it never
// reaches a replica, and it is read back by dbpanel_repl's own SHOW
// GRANTS. Three forms:
//
//	absent                          no dbp- grant at all
//	dbp-<uuid>-<nonce>-<boot>       a lock for the candidate with server_uuid
//	                                <uuid> (32 lowercase hex), nonce (16) and
//	                                the MySQL start time (8 hex digits)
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
}

const (
	nobodyMarkerName = "dbp-nobody"
	markerPrefix     = "dbp-"
	// markerBudget bounds one markPromote as a whole.
	markerBudget = time.Minute
)

var lockMarkerRe = regexp.MustCompile(`^dbp-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{8})$`)

// lockMarkerName is the schema name of a lock marker: 62 characters.
func lockMarkerName(uuid, nonce string, boot int64) string {
	return fmt.Sprintf("%s%s-%s-%08x", markerPrefix, uuid, nonce, boot)
}

// newLockNonce is a random nonce: 16 lowercase hex digits.
func newLockNonce() (string, error) {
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
	m := lockMarkerRe.FindStringSubmatch(name)
	if m == nil {
		return promoteMarker{}, fmt.Errorf("tanda kunci promote %q tidak cocok dengan bentuk mana pun", name)
	}
	boot, err := strconv.ParseInt(m[3], 16, 64)
	if err != nil {
		return promoteMarker{}, fmt.Errorf("waktu mulai pada tanda kunci %q: %w", name, err)
	}
	return promoteMarker{Kind: markerLock, UUID: m[1], Nonce: m[2], Boot: boot}, nil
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

func replAccount(host string) string { return quoteString(replUserName) + "@" + quoteString(host) }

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

// hostGrants is the grant lines of dbpanel_repl@host. conn has had
// setReadQuoting.
func hostGrants(ctx context.Context, conn *sql.Conn, host string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SHOW GRANTS FOR "+replAccount(host))
	if err != nil {
		return nil, fmt.Errorf("SHOW GRANTS untuk %s@%s: %w", replUserName, host, err)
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
// dbpanel_repl host row of the server db is connected to: outside the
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

// errNoReplAccount: the server has no dbpanel_repl account. No marker can
// exist there (it is a grant to that account, and the candidate reads it as
// that account), so nothing ever lifts for it and a guard has nothing to
// reset. Its text is the one the marker errors always had.
type errNoReplAccount struct{}

func (errNoReplAccount) Error() string { return fmt.Sprintf("akun %s tidak ada", replUserName) }

// errOrphanMarker: the server has no dbpanel_repl account, but the grant
// tables still hold privilege rows of that name for a dbp- schema (left by a
// hand edit of the grant tables on the donor of a copy). An account created
// later would inherit them, marker included, so they read as an unreadable
// marker, never as "none". markNobodyUnderFlock removes them.
type errOrphanMarker struct{ rows int }

func (e *errOrphanMarker) Error() string {
	return fmt.Sprintf("akun %s tidak ada, tetapi tabel hak MySQL masih memuat %d baris hak %s untuk skema dbp-", replUserName, e.rows, replUserName)
}

// markerPrivTables are the grant tables whose rows can carry a hak on a
// dbp- schema for an account: database, table, column and routine level.
var markerPrivTables = []string{"db", "tables_priv", "columns_priv", "procs_priv"}

// orphanMarkerRows counts the rows of the grant tables for dbpanel_repl on a
// schema whose name starts with dbp-. A table that cannot be read is an error
// (unreadable, never zero).
func orphanMarkerRows(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int, error) {
	total := 0
	for _, t := range markerPrivTables {
		var n int
		if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql."+t+" WHERE User = ? AND Db LIKE 'dbp-%'", replUserName).Scan(&n); err != nil {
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
func markPromoteOpt(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any), noLift bool) (err error) {
	if name != nobodyMarkerName && !lockMarkerRe.MatchString(name) {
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
			return writeMarker(ctx, conn, db, env.admin, name, waitMarkerLifted)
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
		return writeMarker(ctx, conn, db, admin, name, waitMarkerLifted)
	}
	return writeMarker(ctx, conn, db, admin, name, waitMarker)
}

// writeMarker writes the marker name on every dbpanel_repl host row of
// conn's server, each GRANT and REVOKE through boundedExec with wait, and
// reads them back.
func writeMarker(ctx context.Context, conn *sql.Conn, db *sql.DB, admin *adminSession, name string, wait time.Duration) error {
	send := func(q, host, schema string, present bool) error {
		return boundedExec(ctx, conn, admin, q, wait, markerSettle(db, host, schema, present))
	}
	hosts, err := accountHosts(ctx, conn, replUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", replUserName, err)
	}
	if len(hosts) == 0 {
		return errNoReplAccount{}
	}
	// GRANT first, REVOKE after: a failure between the two leaves two
	// markers (unreadable, refused), never none (which reads as absent).
	// GRANT of a name already present changes nothing.
	for _, h := range hosts {
		q := "GRANT SELECT ON " + quoteIdent(name) + ".* TO " + replAccount(h)
		if err := send(q, h, name, true); err != nil {
			return fmt.Errorf("tulis tanda kunci untuk %s@%s: %w", replUserName, h, err)
		}
	}
	for _, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return err
		}
		for _, old := range markerSchemas(lines) {
			if old == name {
				continue
			}
			if strings.HasPrefix(old, oddMarkerPrefix) {
				return fmt.Errorf("hak %s@%s yang memuat dbp- tidak bisa dicabut otomatis: %q", replUserName, h, strings.TrimPrefix(old, oddMarkerPrefix))
			}
			q := "REVOKE ALL PRIVILEGES ON " + quoteIdent(old) + ".* FROM " + replAccount(h)
			if err := send(q, h, old, false); err != nil {
				return fmt.Errorf("cabut tanda kunci lama untuk %s@%s: %w", replUserName, h, err)
			}
		}
	}
	for _, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return err
		}
		names := markerSchemas(lines)
		if len(names) != 1 || names[0] != name {
			return fmt.Errorf("tanda kunci pada %s@%s tidak sama dengan yang ditulis (terbaca %q)", replUserName, h, names)
		}
	}
	return nil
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
	hosts, err := accountHosts(ctx, conn, replUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", replUserName, err)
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
				return fmt.Errorf("hak %s@%s yang memuat dbp- tidak bisa dicabut otomatis: %q", replUserName, h, strings.TrimPrefix(old, oddMarkerPrefix))
			}
		}
	}
	return nil
}

// clearOrphanMarkerRows removes the privilege rows of dbpanel_repl for dbp-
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
	hosts, err := accountHosts(ctx, conn, replUserName)
	if err != nil {
		return fmt.Errorf("baca baris akun %s: %w", replUserName, err)
	}
	if len(hosts) > 0 {
		return fmt.Errorf("akun %s ada; hak yang tersisa bukan hak tanpa akun", replUserName)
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
		return liftedWrite(ctx, g.envFor(ctx, db, logf), liftMarker, func(ctx context.Context, _ *sql.Conn) error {
			return deleteOrphanRows(ctx, conn)
		})
	}
	return deleteOrphanRows(ctx, conn)
}

// deleteOrphanRows removes the orphan marker rows on conn and reads them
// again: a count that is not zero is an error.
func deleteOrphanRows(ctx context.Context, conn *sql.Conn) error {
	for _, t := range markerPrivTables {
		if _, err := conn.ExecContext(ctx, "DELETE FROM mysql."+t+" WHERE User = ? AND Db LIKE 'dbp-%'", replUserName); err != nil {
			return fmt.Errorf("hapus hak %s untuk skema dbp- di mysql.%s: %w", replUserName, t, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "FLUSH PRIVILEGES"); err != nil {
		return fmt.Errorf("FLUSH PRIVILEGES: %w", err)
	}
	if left, err := orphanMarkerRows(ctx, conn); err != nil {
		return err
	} else if left != 0 {
		return fmt.Errorf("masih ada %d baris hak %s untuk skema dbp- sesudah dihapus", left, replUserName)
	}
	return nil
}

// readOwnMarker is the marker on every dbpanel_repl host row of the server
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
	hosts, err := accountHosts(ctx, conn, replUserName)
	if err != nil {
		return promoteMarker{}, fmt.Errorf("baca baris akun %s: %w", replUserName, err)
	}
	if len(hosts) == 0 {
		n, err := orphanMarkerRows(ctx, conn)
		if err != nil {
			return promoteMarker{}, err
		}
		if n > 0 {
			return promoteMarker{}, &errOrphanMarker{rows: n}
		}
		return promoteMarker{}, errNoReplAccount{}
	}
	var first promoteMarker
	for i, h := range hosts {
		lines, err := hostGrants(ctx, conn, h)
		if err != nil {
			return promoteMarker{}, err
		}
		m, err := parseMarkerGrants(lines)
		if err != nil {
			return promoteMarker{}, fmt.Errorf("%s@%s: %w", replUserName, h, err)
		}
		if i == 0 {
			first = m
		} else if m != first {
			return promoteMarker{}, fmt.Errorf("tanda kunci berbeda antara baris akun %s (%s dan %s)", replUserName, hosts[0], h)
		}
	}
	return first, nil
}
