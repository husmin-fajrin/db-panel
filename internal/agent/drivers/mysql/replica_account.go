package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The replication account of one replica, on the master:
// dbpanel_r<server>_<8 hex>@'<the replica's address>', TLS required, holding
// REPLICATION SLAVE and nothing else. The agent creates and drops it with the
// binary log on, so full replicas have it too; GRANT is never sent on its
// own, it directly follows CREATE USER IF NOT EXISTS for the same name. An
// existing account is never altered.

// replicaAccountGrants are the privileges of a replica's account.
const replicaAccountGrants = "REPLICATION SLAVE"

// replicaAccountRe is the name of a replica's account: the only names
// mysql.ensureReplicaAccount creates and mysql.dropReplicaAccount drops.
var replicaAccountRe = regexp.MustCompile(`^dbpanel_r[1-9][0-9]{0,9}_[0-9a-f]{8}$`)

// accountWait bounds, on the server, how long an account statement waits for
// a lock (rule S1); a backup lock then answers errno 1205 (U-8).
const accountWait = 10 * time.Second

// dropWait is how long mysql.dropReplicaAccount waits for the account's
// killed sessions to end (U-13), reading them every dropPoll.
const (
	dropWait = 10 * time.Second
	dropPoll = 250 * time.Millisecond
)

// errLockWaitTimeout is MySQL's ER_LOCK_WAIT_TIMEOUT.
const errLockWaitTimeout = 1205

// The operator texts of this file.
const (
	// textAccountDiffers is P537.
	textAccountDiffers = "akun %s " + proto.PhraseAccountDiffers + "; agent tidak mengubah akun yang sudah ada dan tidak ada yang diubah"
	// textAccountBlocked is P565.
	textAccountBlocked = proto.PhraseAccountBlocked + ", biasanya karena cadangan sedang berjalan; akun %s belum selesai dibuat atau dihapus"
	// textAccountAddress is P575.
	textAccountAddress = "alamat akun replikasi tidak valid: %q; harus satu alamat IP replika, bukan nama atau pola, dan bukan alamat loopback, nol atau multicast"
	// textAccountName is P576.
	textAccountName = "nama akun replikasi tidak valid: %q; harus berbentuk dbpanel_r<nomor server>_<8 heksa>"
	// textSessionsHidden is P578.
	textSessionsHidden = "akun admin MySQL %s tidak memegang hak PROCESS, jadi agent tidak bisa melihat sambungan akun lain; " +
		"jalankan di server ini sebagai root MySQL: GRANT PROCESS ON *.* TO %s; lalu ulangi"
)

// ensureAccountHook, when set by a test, runs between the statements of an
// ensure; its error aborts there.
var ensureAccountHook func(stage string) error

// accountIP is the address a replica's account is made for, in the one form
// MySQL matches (proto.UsableAccountIP).
func accountIP(host string) (string, error) {
	ip, ok := proto.UsableAccountIP(host)
	if !ok {
		return "", fmt.Errorf(textAccountAddress, host)
	}
	return ip, nil
}

// replicaAccountName refuses every name that is not a replica's account.
func replicaAccountName(name string) error {
	if !replicaAccountRe.MatchString(name) {
		return &commands.ParamError{Msg: fmt.Sprintf(textAccountName, name)}
	}
	return nil
}

func (d *Driver) registerReplicaAccounts(reg *commands.Registry) {
	reg.Register("mysql.ensureReplicaAccount", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.EnsureReplicaAccountParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := replicaAccountName(p.Name); err != nil {
			return nil, err
		}
		ip, err := accountIP(p.Host)
		if err != nil {
			return nil, &commands.ParamError{Msg: err.Error()}
		}
		p.Host = ip
		// The password is never part of an error.
		switch {
		case p.Password == "":
			return nil, &commands.ParamError{Msg: "password user replikasi wajib diisi"}
		case strings.ContainsFunc(p.Password, unicode.IsControl):
			return nil, &commands.ParamError{Msg: "password user replikasi tidak boleh berisi karakter kontrol"}
		}
		if err := d.allow("mysql.ensureReplicaAccount", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		created, err := d.ensureReplicaAccount(ctx, h, p)
		if err != nil {
			return nil, err
		}
		d.log("mysql replica account ready", "user", p.Name, "from_host", p.Host, "created", created)
		return proto.EnsureReplicaAccountResult{Created: created}, nil
	})

	reg.Register("mysql.dropReplicaAccount", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.DropReplicaAccountParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := replicaAccountName(p.Name); err != nil {
			return nil, err
		}
		if err := d.allow("mysql.dropReplicaAccount", p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		res, err := d.dropReplicaAccount(ctx, h, p.Name)
		if err != nil {
			return nil, err
		}
		d.log("mysql replica account dropped", "user", p.Name, "sessions_killed", res.Killed, "sessions_remaining", res.Remaining)
		return res, nil
	})

	reg.Register("mysql.replicaAccounts", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := d.allow("mysql.replicaAccounts", nil); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		return d.replicaAccounts(ctx, h)
	})
}

// accountSession is one session of the admin account for the account
// commands. Its caller closes both.
func accountSession(ctx context.Context, h Host) (*sql.DB, *sql.Conn, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return nil, nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	// accountShapeOK compares SHOW GRANTS with quoted names.
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_quote_show_create = 1"); err != nil {
		conn.Close()
		db.Close()
		return nil, nil, fmt.Errorf("SET sql_quote_show_create: %w", err)
	}
	return db, conn, nil
}

// accountLiteral is 'name'@'host' for a statement on a session with that
// sql_mode. name is a validated replica account name; host may be any row's.
func accountLiteral(name, host string, noBackslashEscapes bool) string {
	return quoteString(name) + "@" + quotePassword(host, noBackslashEscapes)
}

// accountNames is the accounts as an operator text names them.
func accountNames(name string, hosts []string) string {
	names := make([]string, len(hosts))
	for i, host := range hosts {
		names[i] = quoteString(name) + "@" + quoteString(host)
	}
	return strings.Join(names, ", ")
}

func noBackslashEscapes(ctx context.Context, conn *sql.Conn) (bool, error) {
	var mode string
	if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
		return false, fmt.Errorf("baca sql_mode: %w", err)
	}
	return strings.Contains(mode, "NO_BACKSLASH_ESCAPES"), nil
}

// accountExec sends an account statement with its bound on the server, never
// abandoned (rule S): a client that only gives up leaves it queued, and it
// lands when the lock goes (U-8). A wait that ran out is P565 for account.
func accountExec(ctx context.Context, conn *sql.Conn, admin *adminSession, q, account string) error {
	err := boundedExec(ctx, conn, admin, q, accountWait, nil)
	if me, ok := errors.AsType[*drv.MySQLError](err); ok && me.Number == errLockWaitTimeout {
		return &commands.ParamError{Msg: fmt.Sprintf(textAccountBlocked, account)}
	}
	return err
}

// accountShapeOK reports whether the row name@host is exactly what an ensure
// makes: a usable address in its canonical form, TLS required and no more,
// and replicaAccountGrants alone. An error means it could not be read.
func accountShapeOK(ctx context.Context, conn *sql.Conn, name, host string, noBackslash bool) (bool, error) {
	if ip, ok := proto.UsableAccountIP(host); !ok || ip != host {
		return false, nil
	}
	var sslType string
	if err := conn.QueryRowContext(ctx, "SELECT ssl_type FROM mysql.user WHERE user = ? AND host = ?", name, host).Scan(&sslType); err != nil {
		return false, fmt.Errorf("baca akun %s: %w", name, err)
	}
	rows, err := conn.QueryContext(ctx, "SHOW GRANTS FOR "+accountLiteral(name, host, noBackslash))
	if err != nil {
		return false, fmt.Errorf("baca hak akun %s: %w", name, err)
	}
	defer rows.Close()
	var grants []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return false, fmt.Errorf("baca hak akun %s: %w", name, err)
		}
		// Under ANSI_QUOTES the names are quoted with ", and neither a
		// validated name nor an IP address holds a quote.
		grants = append(grants, strings.ReplaceAll(g, `"`, "`"))
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("baca hak akun %s: %w", name, err)
	}
	want := "GRANT " + replicaAccountGrants + " ON *.* TO `" + name + "`@`" + host + "`"
	// ssl_type ANY is REQUIRE SSL.
	return sslType == "ANY" && slices.Equal(grants, []string{want}), nil
}

// ensureReplicaAccount makes the account of p, validated, and reports
// whether it did: an account of that name in the same shape is left as it is
// (the password is not compared), one in any other shape is refused. One at a
// time (replUserMu), from reading the rows to the GRANT.
func (d *Driver) ensureReplicaAccount(ctx context.Context, h Host, p proto.EnsureReplicaAccountParams) (bool, error) {
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return false, err
	}
	defer db.Close()
	defer conn.Close()

	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return false, err
	}
	hosts, err := accountHosts(ctx, conn, p.Name)
	if err != nil {
		return false, fmt.Errorf("baca akun %s: %w", p.Name, err)
	}
	if len(hosts) > 0 {
		if len(hosts) == 1 && hosts[0] == p.Host {
			ok, err := accountShapeOK(ctx, conn, p.Name, p.Host, noBackslash)
			if err != nil {
				return false, err
			}
			if ok {
				return false, nil
			}
		}
		return false, &commands.ParamError{Msg: fmt.Sprintf(textAccountDiffers, accountNames(p.Name, hosts))}
	}

	admin := d.adminOrNil(ctx)
	name := accountLiteral(p.Name, p.Host, noBackslash)
	shown := accountNames(p.Name, []string{p.Host})
	password := quotePassword(p.Password, noBackslash)
	create := "CREATE USER IF NOT EXISTS " + name + " IDENTIFIED WITH caching_sha2_password BY " + password + " REQUIRE SSL"
	if err := accountExec(ctx, conn, admin, create, shown); err != nil {
		if _, ok := errors.AsType[*commands.ParamError](err); ok {
			return false, err
		}
		// A server error may quote the statement: keep the password out.
		msg := strings.ReplaceAll(strings.ReplaceAll(err.Error(), password, "'***'"), p.Password, "***")
		return false, fmt.Errorf("buat akun %s: %s", shown, msg)
	}
	if ensureAccountHook != nil {
		if err := ensureAccountHook("after-create"); err != nil {
			return false, err
		}
	}
	if err := accountExec(ctx, conn, admin, "GRANT "+replicaAccountGrants+" ON *.* TO "+name, shown); err != nil {
		if _, ok := errors.AsType[*commands.ParamError](err); ok {
			return false, err
		}
		return false, fmt.Errorf("beri hak akun %s: %w", shown, err)
	}
	return true, nil
}

// The sessions of an account name, compared byte for byte as MySQL compares
// account names. The process list hides a killed session before its thread
// ends (U-13), so performance_schema.threads is read with it.
const (
	listedSessions = "SELECT ID FROM information_schema.PROCESSLIST WHERE CAST(USER AS BINARY) = ?"
	threadSessions = "SELECT PROCESSLIST_ID FROM performance_schema.threads " +
		"WHERE CAST(PROCESSLIST_USER AS BINARY) = ? AND PROCESSLIST_ID IS NOT NULL"
)

// sessionReader reads the ids of the sessions logged in as name. A server
// with performance_schema off has no thread table to add: the process list
// is read alone, once the admin account is known to hold PROCESS (without it
// the list shows that account's own sessions only). A session keeps the
// global privileges it logged in with, so the list is then read on a new one,
// opened after that check: conn, or an idle one of db, may predate a GRANT.
// What cannot be read is an error, never "no session". The caller calls done.
func sessionReader(ctx context.Context, h Host, db *sql.DB, conn *sql.Conn) (read func(name string) ([]uint64, error), done func(), err error) {
	var threads bool
	if err := conn.QueryRowContext(ctx, "SELECT @@performance_schema = 1").Scan(&threads); err != nil {
		return nil, nil, fmt.Errorf("baca performance_schema: %w", err)
	}
	list, done := conn, func() {}
	if !threads {
		if err := requireProcess(ctx, db); err != nil {
			return nil, nil, err
		}
		pool, fresh, err := accountSession(ctx, h)
		if err != nil {
			return nil, nil, err
		}
		list, done = fresh, func() { fresh.Close(); pool.Close() }
	}
	return func(name string) ([]uint64, error) {
		query, args := listedSessions, []any{name}
		if threads {
			query, args = listedSessions+" UNION "+threadSessions, []any{name, name}
		}
		rows, err := list.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("baca sesi %s: %w", name, err)
		}
		defer rows.Close()
		var ids []uint64
		for rows.Next() {
			var id uint64
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("baca sesi %s: %w", name, err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("baca sesi %s: %w", name, err)
		}
		return ids, nil
	}, done, nil
}

// requireProcess is nil when the admin account holds PROCESS.
func requireProcess(ctx context.Context, db *sql.DB) error {
	grants, err := showGrants(ctx, db)
	if err != nil {
		return err
	}
	for _, g := range grants {
		m := globalGrant.FindStringSubmatch(strings.TrimSpace(g))
		if m == nil {
			continue
		}
		for _, p := range strings.Split(m[1], ",") {
			if p = strings.ToUpper(strings.TrimSpace(p)); p == "PROCESS" || p == "ALL" || p == "ALL PRIVILEGES" {
				return nil
			}
		}
	}
	var account string
	if err := db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&account); err != nil {
		return fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	return &commands.ParamError{Msg: fmt.Sprintf(textSessionsHidden, quoteAccount(account), quoteAccount(account))}
}

// dropReplicaAccount drops every row of name, a validated replica account
// name, then kills its sessions (a dropped account's Binlog Dump streams on,
// U-5) and waits at most dropWait for them to end. Running it again after
// the account is gone still ends what is left.
func (d *Driver) dropReplicaAccount(ctx context.Context, h Host, name string) (proto.DropReplicaAccountResult, error) {
	var res proto.DropReplicaAccountResult
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	defer conn.Close()

	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return res, err
	}
	hosts, err := accountHosts(ctx, conn, name)
	if err != nil {
		return res, fmt.Errorf("baca akun %s: %w", name, err)
	}
	admin := d.adminOrNil(ctx)
	for _, host := range hosts {
		shown := accountNames(name, []string{host})
		if err := accountExec(ctx, conn, admin, "DROP USER IF EXISTS "+accountLiteral(name, host, noBackslash), shown); err != nil {
			if _, ok := errors.AsType[*commands.ParamError](err); ok {
				return res, err
			}
			return res, fmt.Errorf("hapus akun %s: %w", shown, err)
		}
	}

	sessions, done, err := sessionReader(ctx, h, db, conn)
	if err != nil {
		return res, err
	}
	defer done()
	killed := map[uint64]bool{}
	deadline := time.Now().Add(dropWait)
	for {
		ids, err := sessions(name)
		if err != nil {
			return res, err
		}
		if len(ids) == 0 || !time.Now().Before(deadline) {
			res.Killed, res.Remaining = len(killed), len(ids)
			return res, nil
		}
		for _, id := range ids {
			_, err := conn.ExecContext(ctx, "KILL "+strconv.FormatUint(id, 10))
			if me, ok := errors.AsType[*drv.MySQLError](err); ok && me.Number == errUnknownThread {
				continue
			}
			if err != nil {
				return res, fmt.Errorf("putus sesi %d akun %s: %w", id, name, err)
			}
			killed[id] = true
		}
		select {
		case <-time.After(dropPoll):
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
}

// replicaAccounts lists every row of a replica account, with its sessions
// (counted by name) and whether it is in the shape an ensure makes (never
// with a second row of the name).
func (d *Driver) replicaAccounts(ctx context.Context, h Host) (proto.ReplicaAccountsResult, error) {
	res := proto.ReplicaAccountsResult{Accounts: []proto.ReplicaAccount{}}
	db, conn, err := accountSession(ctx, h)
	if err != nil {
		return res, err
	}
	defer db.Close()
	defer conn.Close()

	d.replUserMu.Lock()
	defer d.replUserMu.Unlock()
	noBackslash, err := noBackslashEscapes(ctx, conn)
	if err != nil {
		return res, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT user, host FROM mysql.user WHERE user LIKE 'dbpanel!_r%' ESCAPE '!' ORDER BY user, host`)
	if err != nil {
		return res, fmt.Errorf("baca akun replikasi: %w", err)
	}
	defer rows.Close()
	perName := map[string]int{}
	for rows.Next() {
		var a proto.ReplicaAccount
		if err := rows.Scan(&a.Name, &a.Host); err != nil {
			return res, fmt.Errorf("baca akun replikasi: %w", err)
		}
		if replicaAccountRe.MatchString(a.Name) {
			res.Accounts = append(res.Accounts, a)
			perName[a.Name]++
		}
	}
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("baca akun replikasi: %w", err)
	}
	rows.Close()
	if len(res.Accounts) == 0 {
		return res, nil
	}
	sessions, done, err := sessionReader(ctx, h, db, conn)
	if err != nil {
		return res, err
	}
	defer done()
	for i := range res.Accounts {
		a := &res.Accounts[i]
		ids, err := sessions(a.Name)
		if err != nil {
			return res, err
		}
		a.Sessions = len(ids)
		shape, err := accountShapeOK(ctx, conn, a.Name, a.Host, noBackslash)
		if err != nil {
			return res, err
		}
		a.ShapeOK = shape && perName[a.Name] == 1
	}
	return res, nil
}
