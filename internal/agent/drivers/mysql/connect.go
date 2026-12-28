package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	drv "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Privileges the admin account needs to set up replication, as reported by
// SHOW GRANTS. The panel creates the replication and dump users, so the
// account must hold every privilege it hands out (REPLICATION SLAVE,
// BACKUP_ADMIN, FLUSH_TABLES) with the right to grant it.
// CONNECTION_ADMIN is what ALTER INSTANCE RELOAD TLS (mysql.tlsInstall)
// needs.
var (
	staticGrants = []string{
		"CREATE USER", "RELOAD", "PROCESS", "SELECT", "LOCK TABLES", "SHOW VIEW", "TRIGGER", "EVENT",
		"REPLICATION CLIENT", "REPLICATION SLAVE",
	}
	dynamicGrants = []string{
		"SYSTEM_VARIABLES_ADMIN", "REPLICATION_SLAVE_ADMIN", "BACKUP_ADMIN", "CLONE_ADMIN", "PERSIST_RO_VARIABLES_ADMIN",
		"CONNECTION_ADMIN",
	}
	// superCovers are the dynamic privileges SUPER implies; SUPER does not
	// stand in for the others (BACKUP_ADMIN, CLONE_ADMIN, PERSIST_RO_...,
	// CONNECTION_ADMIN, which ALTER INSTANCE RELOAD TLS checks by name).
	// Nor for SYSTEM_VARIABLES_ADMIN: MySQL 8.0.46 refuses SET PERSIST_ONLY
	// (skip_replica_start, before a promote opens writes) to an account
	// holding SUPER without it (error 3630), though SET PERSIST passes.
	superCovers = map[string]bool{"REPLICATION_SLAVE_ADMIN": true}
	// grantableDynamic are the dynamic privileges handed to the replication
	// user (BACKUP_ADMIN) and the dump users (FLUSH_TABLES).
	grantableDynamic = map[string]bool{"BACKUP_ADMIN": true, "FLUSH_TABLES": true}
)

const grantOption = "GRANT OPTION"

// replicaDataGrants are the static privileges a replica needs on top of a
// master's to load a dump (and replay what replication applies).
var replicaDataGrants = []string{
	"DROP", "CREATE", "INSERT", "UPDATE", "DELETE", "ALTER", "INDEX", "CREATE VIEW", "CREATE ROUTINE",
	"ALTER ROUTINE", "REFERENCES", "TRIGGER", "EVENT", "CREATE TEMPORARY TABLES",
}

// grantSet is a set of required global privileges. GRANT OPTION is always
// required too (on the static privileges and on grantableDynamic).
type grantSet struct{ static, dynamic []string }

// requiredGrants is s for a server running version: from the release that
// has FLUSH_TABLES (flushTablesMinVersion) the admin account also needs it,
// grantable, as the dump accounts get it (dumpGrantsFor).
func requiredGrants(s grantSet, version string) grantSet {
	if dumpGrantsFor(version) != dumpGrants {
		return s
	}
	return grantSet{static: s.static, dynamic: append(append([]string{}, s.dynamic...), "FLUSH_TABLES")}
}

var (
	masterGrants  = grantSet{static: staticGrants, dynamic: dynamicGrants}
	replicaGrants = grantSet{static: union(staticGrants, replicaDataGrants), dynamic: dynamicGrants}
)

func (s grantSet) list() []string {
	out := append([]string{}, s.static...)
	out = append(out, s.dynamic...)
	return append(out, grantOption)
}

// union is a followed by the elements of b not in a.
func union(a, b []string) []string {
	out := append([]string{}, a...)
	in := map[string]bool{}
	for _, s := range a {
		in[s] = true
	}
	for _, s := range b {
		if !in[s] {
			in[s] = true
			out = append(out, s)
		}
	}
	return out
}

// RequiredGrants lists the global privileges checked by mysql.connect and
// by the master preflight: the static ones, the dynamic ones, and GRANT
// OPTION (on the static privileges and on BACKUP_ADMIN: MySQL 8 keeps it
// per privilege line). From 8.0.31 FLUSH_TABLES, with GRANT OPTION, is
// required too (requiredGrants). ALL PRIVILEGES ON *.* WITH GRANT OPTION
// covers everything.
func RequiredGrants() []string { return masterGrants.list() }

// RequiredReplicaGrants lists the global privileges the replica preflight
// checks: RequiredGrants plus the data privileges a dump load needs.
func RequiredReplicaGrants() []string { return replicaGrants.list() }

func (d *Driver) registerConnect(reg *commands.Registry) {
	reg.Register("mysql.connect", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.ConnectParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := normalizeParams(&p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		if d.Creds == nil {
			return nil, errors.New("agent tidak punya tempat menyimpan kredensial MySQL")
		}

		// Only a MySQL on this machine: the guard and every later command
		// act through the stored account. The login goes to the address
		// the check accepted; the account is stored as given.
		dial, err := localMySQL(ctx, p.Host)
		if err != nil {
			return nil, &commands.ParamError{Msg: err.Error()}
		}

		// Try the new account without touching the stored one.
		dp := p
		dp.Host = dial
		db, err := openWith(ctx, h.Layout(), dp)
		if err != nil {
			return nil, &commands.ParamError{Msg: loginFailure(err)}
		}
		defer db.Close()
		res, err := inventory(ctx, db)
		if err != nil {
			return nil, err
		}
		// A quarantined server (or one whose pins cannot be read) keeps
		// its stored account unless the new one can do what the guard and
		// the rebuild need: an account without SYSTEM_VARIABLES_ADMIN could
		// not put read-only back.
		if d.pins != nil {
			if role, err := d.pins.roleErr(); err != nil || role == roleQuarantined {
				weak := res.MissingGrants
				if len(weak) == 0 {
					if weak, err = directMissing(ctx, db, res.Account, masterGrants, res.Status.Version); err != nil {
						return nil, err
					}
				}
				if len(weak) > 0 {
					return nil, &commands.ParamError{Msg: fmt.Sprintf(connectWeakQuarantinedText, res.Account)}
				}
			}
		}
		// Without the operator's consent to an untested version the account
		// is not stored; the panel asks for it and connects again.
		if consentMissing(p, res.Status) {
			res.NotSaved = true
			return res, nil
		}
		// The consent is the panel's question, not part of the account.
		p.ConsentRequired, p.AcceptUntested, p.AcceptedVersion = false, false, ""
		if err := d.Creds.Save(p); err != nil {
			return nil, fmt.Errorf("simpan kredensial MySQL: %w", err)
		}
		if d.Logger != nil {
			d.Logger.Info("mysql connected", "account", res.Account, "version", res.Status.Version,
				"databases", len(res.Databases), "missing_grants", len(res.MissingGrants))
		}
		return res, nil
	})

	reg.Register("mysql.inventory", func(ctx context.Context, _ json.RawMessage) (any, error) {
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// Open falls back to root over the socket without a stored account;
		// inventory is only for a connected server.
		if d.Creds != nil {
			if _, ok, err := d.Creds.Load(); err != nil {
				return nil, fmt.Errorf("baca kredensial MySQL: %w", err)
			} else if ok {
				db, err := h.Open(ctx)
				var le *LoginError
				if errors.As(err, &le) {
					return nil, &commands.ParamError{Msg: loginFailure(le.Err)}
				}
				if err != nil {
					return nil, err
				}
				defer db.Close()
				return inventory(ctx, db)
			}
		}
		return nil, &commands.ParamError{Msg: "MySQL belum dihubungkan"}
	})
}

// connectWeakQuarantinedText is T15: on a quarantined server mysql.connect
// does not store an account that lacks privileges; the account is not the
// agent's, so the advice is reset-admin (grant-admin works on the stored
// one).
const connectWeakQuarantinedText = "server ini dikarantina (quarantined): akun %s belum punya semua hak yang " +
	"dibutuhkan, jadi tidak disimpan. Jalankan di server ini: sudo dbpanel agent reset-admin (membuat akun " +
	"dbpanel_admin dan menyimpannya sebagai akun agent), lalu klik Segarkan di halaman server ini. Hubungkan MySQL " +
	"tidak perlu diulang."

// ErrUnsupportedAccount is MissingAdminGrants' answer for an account whose
// name the listing proof does not handle (proofAccount): no GRANT makes
// its listing provably complete.
var ErrUnsupportedAccount = errors.New("account name not supported by the listing proof")

// MissingAdminGrants is what account (CURRENT_USER() of the agent's stored
// account, user@host) lacks on a quarantined server, as GRANT statements
// read on c (a session that may read every account's grants): the replica
// privileges a rebuild checks (requiredGrants(replicaGrants) for the
// server's version) and, when its listing of databases cannot be proved
// complete (listingProof, partial_revokes), SHOW DATABASES on *.*. The
// account's grants are read by name, so privileges it holds only through a
// role count as missing, as they do for the proof. An account name the
// proof does not handle is ErrUnsupportedAccount.
func MissingAdminGrants(ctx context.Context, c *sql.Conn, account string) ([]string, error) {
	user, host, ok := proofAccount(account)
	if !ok {
		return nil, ErrUnsupportedAccount
	}
	var version string
	if err := c.QueryRowContext(ctx, "SELECT @@version").Scan(&version); err != nil {
		return nil, fmt.Errorf("baca versi MySQL: %w", err)
	}
	grants, err := accountGrants(ctx, c, user, host)
	if err != nil {
		return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	out := missingGrantsRevoked(grants, account, requiredGrants(replicaGrants, version))
	show, err := listingProvable(ctx, c, grants, user, host)
	if err != nil {
		return nil, err
	}
	if !show {
		out = append(out, "GRANT SHOW DATABASES ON *.* TO "+quoteAccount(account))
	}
	return out, nil
}

// StoredAccountName logs in once with the admin account h stores and reads
// CURRENT_USER(): the account as MySQL knows it (user@host, the host as the
// account was created, not the address stored). Without a stored account
// it is ErrNotConnected; a refused login is an error LoginRefused
// recognises. h must be a Host this package made (NewRealHost, NewHost).
func StoredAccountName(ctx context.Context, h Host) (string, error) {
	hh, ok := h.(*host)
	if !ok || hh.creds == nil {
		return "", ErrNotConnected
	}
	p, stored, err := hh.creds.Load()
	if err != nil {
		return "", fmt.Errorf("baca kredensial MySQL: %w", err)
	}
	if !stored {
		return "", ErrNotConnected
	}
	return LoginAs(ctx, h, p)
}

// LoginAs logs in once to h's MySQL as p, as the agent logs in with a
// stored account (OpenDB, without its fallback to root), and reads
// CURRENT_USER(). A login that fails is a *LoginError (LoginRefused
// recognises a refusal). The password stays in memory.
func LoginAs(ctx context.Context, h Host, p proto.ConnectParams) (string, error) {
	var err error
	if p.Host, err = localMySQL(ctx, p.Host); err != nil {
		return "", err
	}
	db, err := openWith(ctx, h.Layout(), p)
	if err != nil {
		return "", &LoginError{Err: err}
	}
	defer db.Close()
	var account string
	if err := db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&account); err != nil {
		return "", fmt.Errorf("baca akun MySQL: %w", err)
	}
	return account, nil
}

// localLookupTimeout bounds the name lookup of a host given to
// mysql.connect or loaded with the stored account.
const localLookupTimeout = 5 * time.Second

// interfaceAddrs are this machine's interface addresses; tests replace it.
var interfaceAddrs = net.InterfaceAddrs

// errNotLocal refuses a MySQL that is not on this machine.
type errNotLocal struct{ host string }

func (e *errNotLocal) Error() string {
	return fmt.Sprintf("MySQL yang disambungkan harus berada di server ini (soket, 127.0.0.1, atau alamat server ini "+
		"sendiri); %s bukan alamat server ini.", e.host)
}

// errLookupLocal refuses a MySQL host name that cannot be resolved (or
// resolves to no address): it may be local, but that cannot be checked.
type errLookupLocal struct {
	host string
	err  error
}

func (e *errLookupLocal) Error() string {
	return fmt.Sprintf("alamat MySQL %s tidak bisa dicari (DNS): %v. MySQL yang disambungkan harus berada di server ini "+
		"(soket, 127.0.0.1, atau alamat server ini sendiri).", e.host, e.err)
}

// localMySQL accepts host only for a MySQL on this machine: no host or
// localhost (the socket, or 127.0.0.1 with a port: DSN), a loopback
// address, an address of one of this machine's interfaces, or a name every
// address of which is one of those. Anything else is errNotLocal; a name
// that does not resolve, or resolves to no address, is errLookupLocal.
//
// dial is what to connect to: host itself, except that a name becomes one
// of the addresses its one lookup answered (the first IPv4 address, else
// the first), so the connection goes where the check looked (a second
// lookup at dial time could answer otherwise).
func localMySQL(ctx context.Context, host string) (dial string, err error) {
	if host == "" {
		return "", nil
	}
	if strings.EqualFold(host, "localhost") {
		// DSN and the client's option file treat only this spelling as
		// local; another would be dialled by name.
		return "localhost", nil
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		lctx, cancel := context.WithTimeout(ctx, localLookupTimeout)
		var err error
		ips, err = lookupIP(lctx, host)
		cancel()
		if err != nil {
			return "", &errLookupLocal{host: host, err: err}
		}
		if len(ips) == 0 {
			return "", &errLookupLocal{host: host, err: errors.New("tidak ada alamat")}
		}
	}
	addrs, err := interfaceAddrs()
	if err != nil {
		return "", &errNotLocal{host: host}
	}
	for _, ip := range ips {
		if ip.IsLoopback() {
			continue
		}
		if !slices.ContainsFunc(addrs, func(a net.Addr) bool {
			n, ok := a.(*net.IPNet)
			return ok && n.IP.Equal(ip)
		}) {
			return "", &errNotLocal{host: host}
		}
	}
	// MySQL often listens on IPv4 only (bind-address=127.0.0.1): every
	// address is local, so the first IPv4 one is dialled when there is one.
	for _, ip := range ips {
		if ip.To4() != nil {
			return ip.String(), nil
		}
	}
	return ips[0].String(), nil
}

// normalizeParams validates p and fills the default host.
func normalizeParams(p *proto.ConnectParams) error {
	p.User, p.Host = strings.TrimSpace(p.User), strings.TrimSpace(p.Host)
	if p.User == "" {
		return &commands.ParamError{Msg: "user MySQL wajib diisi"}
	}
	if p.Port < 0 || p.Port > 65535 {
		return &commands.ParamError{Msg: "port MySQL harus antara 0 dan 65535"}
	}
	if p.Host == "" {
		p.Host = "localhost"
	}
	// An address or host name only: no space, quote, slash or @, so the
	// value cannot carry DSN options.
	if !sourceHostRe.MatchString(p.Host) || (strings.Contains(p.Host, ":") && net.ParseIP(p.Host) == nil) {
		return &commands.ParamError{Msg: fmt.Sprintf("host MySQL tidak valid: %q", p.Host)}
	}
	return nil
}

// loginFailure words a failed login for the user: the server's error number
// and message when it answered, the connection error otherwise.
func loginFailure(err error) string {
	var me *drv.MySQLError
	if errors.As(err, &me) {
		return fmt.Sprintf("login MySQL gagal: %d %s", me.Number, me.Message)
	}
	if le, ok := errors.AsType[*listenerError](err); ok {
		return le.Error() // its exit stands first, and nothing logged in
	}
	return "login MySQL gagal: " + err.Error()
}

// isPrivilegeError reports whether err is the server refusing an operation
// for lack of privileges.
func isPrivilegeError(err error) bool {
	var me *drv.MySQLError
	if !errors.As(err, &me) {
		return false
	}
	switch me.Number {
	case 1044, 1045, 1142, 1143, 1227: // db denied, access denied, table/column denied, need privilege
		return true
	}
	return false
}

// inventory reads everything ConnectResult holds through db.
func inventory(ctx context.Context, db *sql.DB) (proto.ConnectResult, error) {
	var res proto.ConnectResult
	var err error
	// An account that lacks privileges still connects, so the panel can show
	// what is missing; Status then returns what it read before the refusal.
	if res.Status, err = Status(ctx, db); err != nil && !isPrivilegeError(err) {
		return res, err
	}
	if res.Databases, err = listDatabases(ctx, db); err != nil {
		return res, err
	}
	if err := db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&res.Account); err != nil {
		return res, fmt.Errorf("baca akun MySQL: %w", err)
	}
	grants, err := showGrants(ctx, db)
	if err != nil {
		return res, err
	}
	res.MissingGrants = missingGrants(grants, res.Account, requiredGrants(masterGrants, res.Status.Version))
	return res, nil
}

// listDatabases returns the user databases with their size, number of base
// tables and storage engines, sorted by name. A database without tables is
// listed with zeroes.
func listDatabases(ctx context.Context, db *sql.DB) ([]proto.DatabaseInfo, error) {
	// A dedicated connection so the statistics cache can be bypassed: since
	// 8.0 information_schema serves cached sizes for a day.
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("daftar database: %w", err)
	}
	defer conn.Close()
	_, _ = conn.ExecContext(ctx, "SET SESSION information_schema_stats_expiry = 0") // absent before 8.0

	rows, err := conn.QueryContext(ctx, `SELECT s.schema_name, COALESCE(SUM(t.data_length + t.index_length), 0),
			COUNT(t.table_name), COALESCE(GROUP_CONCAT(DISTINCT t.engine ORDER BY t.engine), '')
		FROM information_schema.schemata s
		LEFT JOIN information_schema.tables t
			ON t.table_schema = s.schema_name AND t.table_type = 'BASE TABLE'
		WHERE s.schema_name NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema')
		GROUP BY s.schema_name
		ORDER BY s.schema_name`)
	if err != nil {
		return nil, fmt.Errorf("daftar database: %w", err)
	}
	defer rows.Close()
	out := []proto.DatabaseInfo{}
	for rows.Next() {
		var d proto.DatabaseInfo
		var engines string
		if err := rows.Scan(&d.Name, &d.Bytes, &d.Tables, &engines); err != nil {
			return nil, fmt.Errorf("daftar database: %w", err)
		}
		if engines != "" {
			d.Engines = strings.Split(engines, ",")
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("daftar database: %w", err)
	}
	return out, nil
}

func showGrants(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SHOW GRANTS FOR CURRENT_USER()")
	if err != nil {
		return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("baca hak akses MySQL: %w", err)
	}
	return out, nil
}

// grantPrivileges is the privilege list of a SHOW GRANTS row: privilege
// tokens only (upper case, digits, _, spaces, commas), as MySQL prints
// them. It holds no quote, backtick or parenthesis, so it can never run
// into an account, role or column name that contains " ON *.* TO ".
const grantPrivileges = `([A-Z0-9_ ,]+)`

// globalGrant matches a GRANT statement on all databases, e.g.
// "GRANT SELECT, RELOAD ON *.* TO `u`@`h` WITH GRANT OPTION": the
// privileges (1), the account (2) and WITH GRANT OPTION (3). Role grants
// and grants on one database, table or column do not match.
var globalGrant = regexp.MustCompile(`^GRANT ` + grantPrivileges + ` ON \*\.\* TO (.+?)( WITH GRANT OPTION)?$`)

// revokedPrivileges matches a partial revoke row of SHOW GRANTS
// ("REVOKE SELECT ON `db`.* FROM `u`@`h`"): its privileges.
var revokedPrivileges = regexp.MustCompile(`^REVOKE ` + grantPrivileges + ` ON `)

// isDynamic reports whether a privilege is a dynamic one (SYSTEM_VARIABLES_ADMIN);
// static privileges have no underscore (SELECT, LOCK TABLES, SUPER, USAGE).
func isDynamic(priv string) bool { return strings.Contains(priv, "_") }

// missingGrants returns the GRANT statements that would give account what
// req requires and the statements in grants (SHOW GRANTS rows) lack.
// WITH GRANT OPTION belongs to its statement: the static privileges share
// one flag, every dynamic privilege has its own. A partial revoke does not
// count here: these statements refuse connect, preflight, a load and
// Siapkan master, and a revoke on a schema of its own must not (R354).
func missingGrants(grants []string, account string, req grantSet) []string {
	return missingAfter(grants, account, req, false)
}

// missingGrantsRevoked is missingGrants that also counts a partly revoked
// privilege as missing: grant-admin's reading.
func missingGrantsRevoked(grants []string, account string, req grantSet) []string {
	return missingAfter(grants, account, req, true)
}

func missingAfter(grants []string, account string, req grantSet, countRevokes bool) []string {
	held := map[string]bool{}      // privilege -> held
	grantable := map[string]bool{} // privilege -> held WITH GRANT OPTION
	staticGO, all, allGO := false, false, false
	revoked := map[string]bool{} // privilege -> partly revoked on some database
	for _, g := range grants {
		if m := revokedPrivileges.FindStringSubmatch(strings.TrimSpace(g)); m != nil && countRevokes {
			for _, priv := range strings.Split(m[1], ",") {
				revoked[strings.TrimSpace(priv)] = true
			}
			continue
		}
		m := globalGrant.FindStringSubmatch(strings.TrimSpace(g))
		if m == nil {
			continue
		}
		withGO := m[3] != ""
		for _, priv := range strings.Split(m[1], ",") {
			priv = strings.ToUpper(strings.TrimSpace(priv))
			if priv == "ALL" || priv == "ALL PRIVILEGES" {
				all, allGO = true, allGO || withGO
			}
			held[priv] = true
			if withGO {
				grantable[priv] = true
				if !isDynamic(priv) {
					staticGO = true
				}
			}
		}
	}
	// A partial revoke takes the privilege away; GRANT on *.* lifts it.
	has := func(p string) bool { return (all || held[p]) && !revoked[p] }

	var static, dynamic []string
	for _, p := range req.static {
		if !has(p) {
			static = append(static, p)
		}
	}
	for _, p := range req.dynamic {
		switch {
		case !has(p) && !(superCovers[p] && held["SUPER"]):
			dynamic = append(dynamic, p)
		case grantableDynamic[p] && !allGO && !grantable[p]:
			dynamic = append(dynamic, p) // held, but cannot pass it on
		}
	}

	to := " ON *.* TO " + quoteAccount(account)
	var out []string
	if len(static) > 0 {
		out = append(out, "GRANT "+strings.Join(static, ", ")+to)
	}
	if len(dynamic) > 0 {
		stmt := "GRANT " + strings.Join(dynamic, ", ") + to
		if slices.ContainsFunc(dynamic, func(p string) bool { return grantableDynamic[p] }) {
			stmt += " WITH GRANT OPTION" // applies to every privilege in the statement
		}
		out = append(out, stmt)
	}
	if !staticGO {
		out = append(out, "GRANT USAGE"+to+" WITH GRANT OPTION")
	}
	return out
}

// quoteAccount turns CURRENT_USER()'s user@host into 'user'@'host'.
func quoteAccount(account string) string {
	user, host := account, ""
	if i := strings.LastIndex(account, "@"); i >= 0 {
		user, host = account[:i], account[i+1:]
	}
	return quoteString(user) + "@" + quoteString(host)
}

func quoteString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
}

// consentMissing reports whether p asks for consent to an untested version
// and st's server needs one p does not give.
func consentMissing(p proto.ConnectParams, st proto.MySQLStatus) bool {
	if !p.ConsentRequired || !mysqlversion.ConsentNeeded(st.Version, st.VersionTested, st.VersionFork) {
		return false
	}
	return !p.AcceptUntested || !mysqlversion.SameRelease(p.AcceptedVersion, st.Version)
}
