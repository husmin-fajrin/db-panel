package mysql

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// accountHostRe is the host part of an account the panel creates: "%", an
// IPv4/IPv6 literal, a hostname, or a pattern of those. It admits no quote
// or backslash.
var accountHostRe = regexp.MustCompile(`^[A-Za-z0-9_.:%-]{1,255}$`)

// managedUserPrefix starts the name of every account the agent creates,
// changes or drops: the panel can never reach root or an application's
// account through these commands.
const managedUserPrefix = "dbpanel_"

const (
	// dumpGrants are what mysqldump --single-transaction --set-gtid-purged
	// --triggers --routines --events --no-tablespaces needs: FLUSH_TABLES
	// for its FLUSH TABLES and brief FLUSH TABLES WITH READ LOCK. Only a
	// temporary per-job account holds them (mysql.createDumpUser, dropped
	// with mysql.dropUser, swept hourly by the health monitor).
	dumpGrants = "SELECT, FLUSH_TABLES, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT"
	// dumpGrantsReload is dumpGrants before FLUSH_TABLES existed: RELOAD,
	// which also allows RESET MASTER and every other FLUSH statement.
	dumpGrantsReload = "SELECT, RELOAD, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT"
	// cloneGrants is all a CLONE donor account needs (U-3).
	cloneGrants = "BACKUP_ADMIN"
	// flushTablesMinVersion is the first MySQL release with the
	// FLUSH_TABLES dynamic privilege (added in 8.0.31 with
	// FLUSH_OPTIMIZER_COSTS, FLUSH_STATUS and FLUSH_USER_RESOURCES).
	flushTablesMinVersion = "8.0.31"
)

// dumpGrantsFor is dumpGrants for a server of version (@@version), and
// dumpGrantsReload for one older than flushTablesMinVersion or whose
// version cannot be read.
func dumpGrantsFor(version string) string {
	v, err := ParseVersion(version)
	if err != nil {
		return dumpGrantsReload
	}
	floor, _ := ParseVersion(flushTablesMinVersion)
	if cmp.Or(cmp.Compare(v.Major, floor.Major), cmp.Compare(v.Minor, floor.Minor), cmp.Compare(v.Patch, floor.Patch)) < 0 {
		return dumpGrantsReload
	}
	return dumpGrants
}

func (d *Driver) registerUsers(reg *commands.Registry) {
	reg.Register("mysql.createDumpUser", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.DumpUserParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		a := account{User: strings.TrimSpace(p.User), Host: strings.TrimSpace(p.FromHost), Password: p.Password, RequireSSL: p.RequireSSL,
			ExpireDays: dumpPasswordExpireDays}
		// A CLONE donor opens up to 17 sessions (U-12), so only a dump
		// account is capped.
		what := "dump"
		switch p.Purpose {
		case "":
			a.MaxConns = dumpMaxConnections
		case copyPurposeClone:
			what = "salin"
		default:
			return nil, &commands.ParamError{Msg: fmt.Sprintf("parameter purpose tidak dikenal: %q", p.Purpose)}
		}
		if a.Host == "" {
			return nil, &commands.ParamError{Msg: "host user " + what + " wajib diisi (alamat replika)"}
		}
		if err := a.validate(what); err != nil {
			return nil, err
		}
		if err := d.allow("mysql.createDumpUser", proto.DumpUserParams{User: a.User, FromHost: a.Host, Purpose: p.Purpose}); err != nil {
			return nil, err
		}
		// One rule for both purposes, on every role: the name has the
		// purpose's shape, TLS is required, and the account is for one
		// address.
		if !copyAccountRe(p.Purpose).MatchString(a.User) {
			return nil, &commands.ParamError{Msg: fmt.Sprintf("nama user %s tidak valid: %q", what, a.User)}
		}
		if !a.RequireSSL {
			return nil, &commands.ParamError{Msg: fmt.Sprintf(textCopyAccountNeedsTLS, a.User)}
		}
		var err error
		if a.Host, err = copyAccountIP(a.Host); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		grants, warning := cloneGrants, ""
		if p.Purpose == "" {
			if grants, warning, err = dumpGrantsHere(ctx, h); err != nil {
				return nil, err
			}
		}
		if err := d.createCopyAccount(ctx, h, a, grants, d.pins.RoleIs(roleMaster)); err != nil {
			return nil, err
		}
		d.log("mysql copy user created", "user", a.User, "from_host", a.Host, "purpose", cmp.Or(p.Purpose, "dump"))
		if warning != "" && d.Logger != nil {
			d.Logger.Warn("mysql dump user got RELOAD: the admin account cannot grant FLUSH_TABLES", "user", a.User, "warning", warning)
		}
		return proto.DumpUserResult{Warning: warning}, nil
	})

	reg.Register("mysql.dropUser", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.DropUserParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		user, host := strings.TrimSpace(p.User), strings.TrimSpace(p.FromHost)
		if err := validateAccountName(user, host, "user"); err != nil {
			return nil, err
		}
		if err := d.allow("mysql.dropUser", proto.DropUserParams{User: user, FromHost: host}); err != nil {
			return nil, err
		}
		if !copyAccountName(user) {
			return nil, &commands.ParamError{Msg: fmt.Sprintf("nama user tidak valid: %q", user)}
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if err := d.dropCopyAccount(ctx, h, user, host); err != nil {
			return nil, err
		}
		d.log("mysql user dropped", "user", user, "from_host", host)
		return nil, nil
	})

	// Not in the pins' refusal table: it only ever drops dbpanel_dump_* and
	// dbpanel_klon_* accounts, which a pinned master may drop (refusedByRole).
	reg.Register("mysql.sweepDumpUsers", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.SweepDumpUsersParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if p.OlderThanSec < minSweepAgeSec {
			return nil, &commands.ParamError{Msg: fmt.Sprintf("older_than_sec minimal %d detik", minSweepAgeSec)}
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		return SweepDumpUsers(ctx, h, p.OlderThanSec, d.log)
	})
}

// minSweepAgeSec is the youngest dump account mysql.sweepDumpUsers may be
// asked to drop: one a running job has just created is never swept.
const minSweepAgeSec = 60

// account is an account the agent creates.
type account struct {
	User, Host, Password string
	RequireSSL           bool
	// MaxConns caps the account's sessions (MAX_USER_CONNECTIONS); 0
	// leaves the server's default.
	MaxConns int
	// ExpireDays expires the account's password that many days after it
	// was set (PASSWORD EXPIRE INTERVAL); 0 leaves the server's default.
	ExpireDays int
}

// validateAccountName checks a managed account's name and host; what names
// the account in messages ("replikasi", "dump", "user").
func validateAccountName(user, host, what string) error {
	switch {
	case !userNameRe.MatchString(user):
		return &commands.ParamError{Msg: fmt.Sprintf("nama %s tidak valid: %q", what, user)}
	case !strings.HasPrefix(user, managedUserPrefix) || len(user) == len(managedUserPrefix):
		return &commands.ParamError{Msg: fmt.Sprintf("nama %s harus diawali %s; agent hanya mengelola akun miliknya sendiri", what, managedUserPrefix)}
	case !accountHostRe.MatchString(host):
		return &commands.ParamError{Msg: fmt.Sprintf("host %s tidak valid: %q", what, host)}
	}
	return nil
}

// validate checks a. The password is never part of an error.
func (a account) validate(what string) error {
	if err := validateAccountName(a.User, a.Host, "user "+what); err != nil {
		return err
	}
	switch {
	case a.Password == "":
		return &commands.ParamError{Msg: "password user " + what + " wajib diisi"}
	case strings.ContainsFunc(a.Password, unicode.IsControl):
		return &commands.ParamError{Msg: "password user " + what + " tidak boleh berisi karakter kontrol"}
	}
	return nil
}

// accountExistsOnMaster is the refusal of an account that is already there on a
// pinned server: the panel matches
// its words ("sudah ada di master yang dipin") to tell it from a failure.
// names are the existing rows of the account (user@host).
func accountExistsOnMaster(names []string) error {
	return &pinError{kind: ErrRolePinned, pe: &commands.ParamError{Msg: fmt.Sprintf(
		"akun %s sudah ada di master yang dipin; agent tidak mengubah akun yang sudah ada (sandi dan haknya tetap)",
		strings.Join(names, ", "))}}
}

func accountExists(ctx context.Context, conn *sql.Conn, user, host string) (bool, error) {
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql.user WHERE user = ? AND host = ?", user, host).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// accountHosts lists the hosts of user's rows in mysql.user.
func accountHosts(ctx context.Context, conn *sql.Conn, user string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT host FROM mysql.user WHERE user = ? ORDER BY host", user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, rows.Err()
}

// execer is a *sql.DB or a *sql.Conn.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SweepDumpUsers drops the per-job dump and CLONE accounts (dumpUserPrefix,
// cloneUserPrefix) whose password was set more than olderThanSec seconds
// ago: what a job that died between
// mysql.createDumpUser and mysql.dropUser left behind. No other account is
// read or dropped. logf gets one line per dropped account.
func SweepDumpUsers(ctx context.Context, h Host, olderThanSec int64, logf func(msg string, args ...any)) (proto.SweepDumpUsersResult, error) {
	return sweepDumpUsers(ctx, h, olderThanSec, false, logf)
}

const (
	// sweepLockWait bounds how long the sweep's DROP USER waits for a lock
	// (lock_wait_timeout is a year by default): a global read lock still
	// held must not hold up the sweep, nor the sweep the server.
	sweepLockWait = 5 * time.Second
	// dumpMaxConnections caps the sessions of a dump account: mysqldump
	// needs one.
	dumpMaxConnections = 2
	// dumpPasswordExpireDays expires a dump account's password a day after
	// it is set: a forgotten account is useless by then even before the
	// sweep drops it.
	dumpPasswordExpireDays = 1
)

// sweepDumpUsers is SweepDumpUsers; with skipBusy (the agent's own hourly
// sweep only, never a panel command) a stale account that still has a
// session is left for a later sweep: a long dump (hours, on a large
// database) must never be cut off by its age. A session stuck holding
// FLUSH TABLES WITH READ LOCK is KillDumpLocks' job, not the sweep's.
// Every DROP USER waits at most sweepLockWait for a lock and is never
// abandoned (rule S). Only names of the two exact shapes are dropped. With
// skipBusy nothing is dropped when the admin account cannot see the other
// accounts' sessions.
func sweepDumpUsers(ctx context.Context, h Host, olderThanSec int64, skipBusy bool, logf func(msg string, args ...any)) (proto.SweepDumpUsersResult, error) {
	res := proto.SweepDumpUsersResult{Dropped: []string{}}
	pool, err := openAdmin(ctx, h)
	if err != nil {
		return res, err
	}
	defer pool.Close()
	db, err := pool.Conn(ctx)
	if err != nil {
		return res, err
	}
	defer db.Close()
	// _ is a LIKE wildcard: escaped, so only the literal prefix matches.
	pattern := func(prefix string) string { return strings.ReplaceAll(prefix, "_", "!_") + "%" }
	rows, err := db.QueryContext(ctx, `SELECT user, host FROM mysql.user
		WHERE (user LIKE ? ESCAPE '!' OR user LIKE ? ESCAPE '!') AND password_last_changed < NOW() - INTERVAL ? SECOND
		ORDER BY user, host`, pattern(dumpUserPrefix), pattern(cloneUserPrefix), olderThanSec)
	if err != nil {
		return res, fmt.Errorf("baca user dump: %w", err)
	}
	type acct struct{ user, host string }
	var found []acct
	for rows.Next() {
		var a acct
		if err := rows.Scan(&a.user, &a.host); err != nil {
			rows.Close()
			return res, fmt.Errorf("baca user dump: %w", err)
		}
		found = append(found, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("baca user dump: %w", err)
	}
	if len(found) == 0 {
		return res, nil
	}
	var sessions func(name string) ([]uint64, error)
	if skipBusy {
		if err := requireProcess(ctx, pool); err != nil {
			return res, err
		}
		read, done, err := sessionReader(ctx, h, pool, db)
		if err != nil {
			return res, err
		}
		defer done()
		sessions = read
	}
	admin := dbAdminOrNil(ctx, pool)
	defer admin.Close()
	for _, a := range found {
		// Names the panel could not have created are left alone rather
		// than quoted into SQL.
		kind, busy := "dump", "akun dump masih dipakai, sapuan ditunda"
		if strings.HasPrefix(a.user, cloneUserPrefix) {
			kind, busy = "clone", "akun salin masih dipakai, sapuan ditunda"
		}
		if !copyAccountName(a.user) || validateAccountName(a.user, a.host, "user") != nil {
			logf("mysql "+kind+" user skipped by sweep: unexpected name", "user", a.user, "from_host", a.host)
			continue
		}
		if skipBusy {
			ids, err := sessions(a.user)
			if err != nil {
				return res, err
			}
			if n := len(ids); n > 0 {
				logf(busy, "user", a.user, "from_host", a.host, "sessions", n)
				continue
			}
		}
		// Validated: no quote or backslash.
		name := quoteString(a.user) + "@" + quoteString(a.host)
		if err := boundedExec(ctx, db, admin, "DROP USER IF EXISTS "+name, sweepLockWait, nil); err != nil {
			return res, fmt.Errorf("hapus user %s: %w", name, err)
		}
		logf("mysql stale "+kind+" user dropped", "user", a.user, "from_host", a.host)
		res.Dropped = append(res.Dropped, name)
	}
	return res, nil
}

// dumpGrantsHere is dumpGrantsFor this server's version, except that it
// keeps RELOAD while the admin account cannot pass FLUSH_TABLES on (such an
// account would fail every mysql.createDumpUser). warning then says so and
// names the GRANT that fixes it, for the panel's job log.
func dumpGrantsHere(ctx context.Context, h Host) (grants, warning string, err error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return "", "", err
	}
	defer db.Close()
	var version, account string
	if err := db.QueryRowContext(ctx, "SELECT @@version, CURRENT_USER()").Scan(&version, &account); err != nil {
		return "", "", fmt.Errorf("baca versi MySQL: %w", err)
	}
	grants = dumpGrantsFor(version)
	if grants == dumpGrantsReload {
		return grants, "", nil
	}
	held, err := showGrants(ctx, db)
	if err != nil {
		return "", "", err
	}
	if !grantable(held, "FLUSH_TABLES") {
		return dumpGrantsReload, fmt.Sprintf("akun dump sementara mendapat RELOAD (yang juga membolehkan RESET MASTER), "+
			"bukan FLUSH_TABLES, karena akun admin MySQL %s tidak bisa memberikan FLUSH_TABLES. "+
			"Jalankan di master: GRANT FLUSH_TABLES ON *.* TO %s WITH GRANT OPTION", version, quoteAccount(account)), nil
	}
	return grants, "", nil
}

// grantable reports whether the SHOW GRANTS rows grants hold the global
// privilege priv (or ALL) WITH GRANT OPTION.
func grantable(grants []string, priv string) bool {
	for _, g := range grants {
		m := globalGrant.FindStringSubmatch(strings.TrimSpace(g))
		if m == nil || m[3] == "" {
			continue
		}
		for _, p := range strings.Split(m[1], ",") {
			p = strings.ToUpper(strings.TrimSpace(p))
			if p == priv || p == "ALL" || p == "ALL PRIVILEGES" {
				return true
			}
		}
	}
	return false
}

// SweepDumpUsers is the health monitor's hourly sweep (monitor.DumpSweeper):
// SweepDumpUsers for the per-job dump accounts older than olderThan. It
// does nothing without MySQL or a stored account, and on a server with a
// replication source: the master's own sweep drops them there through
// replication, and a local drop would be an errant transaction.
func (d *Driver) SweepDumpUsers(ctx context.Context, olderThan time.Duration) (int, error) {
	h, err := d.host()
	if errors.Is(err, ErrNoHost) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	db, err := h.Open(ctx)
	if errors.Is(err, ErrNotConnected) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	rs, err := replicaStatus(ctx, db)
	db.Close()
	if err != nil {
		return 0, fmt.Errorf("baca status replika: %w", err)
	}
	if rs != nil {
		return 0, nil
	}
	res, err := sweepDumpUsers(ctx, h, int64(olderThan/time.Second), true, d.log)
	return len(res.Dropped), err
}

// KillDumpLocks is the health monitor's guard against a dump account
// holding the global read lock (FLUSH TABLES WITH READ LOCK), which stops
// every write on the server (monitor.DumpLockGuard, SEC-56): a session of
// a dump account (dumpAccountRe) seen holding it for maxHold or longer,
// across checks, is killed. mysqldump --single-transaction holds it for a
// moment only. It reads performance_schema; without it (or without its
// metadata-lock instrument) nothing is seen and nothing is killed.
func (d *Driver) KillDumpLocks(ctx context.Context, maxHold time.Duration) (int, error) {
	h, err := d.host()
	if errors.Is(err, ErrNoHost) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pool, err := h.Open(ctx)
	if errors.Is(err, ErrNotConnected) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	db, err := pool.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT t.PROCESSLIST_ID, t.PROCESSLIST_USER
		FROM performance_schema.metadata_locks ml
		JOIN performance_schema.threads t ON t.THREAD_ID = ml.OWNER_THREAD_ID
		WHERE ml.OBJECT_TYPE = 'GLOBAL' AND ml.LOCK_TYPE = 'SHARED' AND ml.LOCK_STATUS = 'GRANTED'
			AND t.PROCESSLIST_ID IS NOT NULL AND t.PROCESSLIST_USER LIKE 'dbpanel!_dump!_%' ESCAPE '!'`)
	if err != nil {
		return 0, fmt.Errorf("baca kunci global: %w", err)
	}
	holders := map[uint64]string{}
	for rows.Next() {
		var id uint64
		var user string
		if err := rows.Scan(&id, &user); err != nil {
			rows.Close()
			return 0, fmt.Errorf("baca kunci global: %w", err)
		}
		if dumpAccountRe.MatchString(user) {
			holders[id] = user
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("baca kunci global: %w", err)
	}
	now := time.Now()
	d.lockMu.Lock()
	if d.lockSeen == nil {
		d.lockSeen = map[uint64]time.Time{}
	}
	var due []uint64
	for id := range d.lockSeen {
		if _, ok := holders[id]; !ok {
			delete(d.lockSeen, id)
		}
	}
	for id := range holders {
		first, ok := d.lockSeen[id]
		if !ok {
			first = now
			d.lockSeen[id] = now
		}
		if now.Sub(first) >= maxHold {
			due = append(due, id)
		}
	}
	d.lockMu.Unlock()
	killed := 0
	for _, id := range due {
		if _, err := db.ExecContext(ctx, "KILL "+strconv.FormatUint(id, 10)); err != nil {
			if me, ok := errors.AsType[*drv.MySQLError](err); ok && me.Number == 1094 {
				continue
			}
			return killed, fmt.Errorf("putus sesi %d akun %s: %w", id, holders[id], err)
		}
		killed++
		d.lockMu.Lock()
		delete(d.lockSeen, id)
		d.lockMu.Unlock()
		if d.Logger != nil {
			d.Logger.Warn("mysql dump session holding the global read lock killed", "user", holders[id], "session", id,
				"held_at_least", maxHold)
		}
	}
	return killed, nil
}

// quotePassword is s as a string literal. Without NO_BACKSLASH_ESCAPES a
// backslash starts an escape and is doubled; quotes are always doubled.
// validate has refused control characters.
func quotePassword(s string, noBackslashEscapes bool) string {
	if noBackslashEscapes {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return quoteString(s)
}
