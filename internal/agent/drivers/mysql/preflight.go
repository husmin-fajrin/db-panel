package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/mysqlversion"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const (
	roleMaster  = "master"
	roleReplica = "replica"

	// reachTimeout bounds the replica's TCP connect to the master.
	reachTimeout = 5 * time.Second
	// maxListed bounds the tables named in the non_innodb detail.
	maxListed = 20
)

var (
	// dbNameRe and userNameRe are the database and user names the panel
	// handles; anything else is refused before it can reach SQL.
	// A database name is 1 to 64 letters, digits, _, $ and -, in any
	// script ("toko-online", "データ"). A hyphen is never first, so a name
	// never reads as a flag in mysqldump's argv. No space, dot, slash,
	// backtick, quote or %: names stay safe inside `backticks`, in file
	// paths and in LIKE patterns (where only _ needs escaping; - is literal).
	dbNameRe   = regexp.MustCompile(`^[\p{L}\p{N}_$][\p{L}\p{N}_$-]{0,63}$`)
	userNameRe = regexp.MustCompile(`^[A-Za-z0-9_$]{1,32}$`)
)

func (d *Driver) registerPreflight(reg *commands.Registry) {
	reg.Register("mysql.preflight", func(ctx context.Context, params json.RawMessage) (any, error) {
		var p proto.PreflightParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &commands.ParamError{Msg: "parameter tidak valid: " + err.Error()}
		}
		if err := validatePreflight(&p); err != nil {
			return nil, err
		}
		h, err := d.host()
		if err != nil {
			return nil, err
		}
		// Pins that cannot be read count as quarantined, as for
		// mysql.connect.
		quarantined := false
		if d.pins != nil {
			role, err := d.pins.roleErr()
			quarantined = err != nil || role == roleQuarantined
		}
		pinnedReplica := false
		if d.pins != nil {
			role, err := d.pins.roleErr()
			pinnedReplica = err == nil && role == roleReplica
		}
		return preflight(ctx, h, p, quarantined, pinnedReplica)
	})
}

// validatePreflight checks p and trims its free-text fields.
func validatePreflight(p *proto.PreflightParams) error {
	p.Role, p.PeerHost, p.PeerVersion = strings.TrimSpace(p.Role), strings.TrimSpace(p.PeerHost), strings.TrimSpace(p.PeerVersion)
	p.PeerServerUUID = strings.TrimSpace(p.PeerServerUUID)
	switch p.Role {
	case roleMaster:
	case roleReplica:
		switch {
		case p.PeerHost == "":
			return &commands.ParamError{Msg: "alamat master wajib diisi"}
		case !sourceHostRe.MatchString(p.PeerHost) || (strings.Contains(p.PeerHost, ":") && net.ParseIP(p.PeerHost) == nil):
			return &commands.ParamError{Msg: fmt.Sprintf("alamat master tidak valid: %q", p.PeerHost)}
		case p.PeerPort < 1 || p.PeerPort > 65535:
			return &commands.ParamError{Msg: "port master harus antara 1 dan 65535"}
		case p.PeerVersion == "":
			return &commands.ParamError{Msg: "versi MySQL master wajib diisi"}
		}
	default:
		return &commands.ParamError{Msg: "peran harus master atau replica"}
	}
	for _, db := range slices.Concat(p.Databases, p.WipeList) {
		if !dbNameRe.MatchString(db) {
			return &commands.ParamError{Msg: fmt.Sprintf("nama database tidak valid: %q", db)}
		}
	}
	if p.ReplUser != "" && !userNameRe.MatchString(p.ReplUser) {
		return &commands.ParamError{Msg: fmt.Sprintf("nama user replikasi tidak valid: %q", p.ReplUser)}
	}
	return nil
}

// Preflight checks whether this server can take p.Role. It logs in with the
// stored admin account (Host.Open) and reads the server's state itself.
// quarantined is whether the server is a quarantined old master: its
// remedies are the dbpanel agent commands run on it (T13, T14), not SQL.
func Preflight(ctx context.Context, h Host, p proto.PreflightParams, quarantined bool) (proto.PreflightResult, error) {
	return preflight(ctx, h, p, quarantined, false)
}

// preflight is Preflight; pinnedReplica is whether this server's role pin is
// replica, whose plain GRANT fix runs out of the binary log (grantsReplicaText).
func preflight(ctx context.Context, h Host, p proto.PreflightParams, quarantined, pinnedReplica bool) (proto.PreflightResult, error) {
	db, err := openAdmin(ctx, h)
	if err != nil {
		return proto.PreflightResult{}, err
	}
	defer db.Close()
	f, err := gatherPreflight(ctx, h, db, p)
	if err != nil {
		return proto.PreflightResult{}, err
	}
	f.Quarantined = quarantined
	// A quarantined server's account must hold its privileges itself (R-138).
	if quarantined && len(f.MissingGrants) == 0 && f.Account != "" {
		required := masterGrants
		if p.Role == roleReplica {
			required = replicaGrants
		}
		if f.MissingGrants, err = directMissing(ctx, db, f.Account, required, f.Status.Version); err != nil {
			return proto.PreflightResult{}, err
		}
	}
	f.PinnedReplica = pinnedReplica
	return evaluatePreflight(p, f), nil
}

// preflightFacts is what preflight reads from the server and the host.
// Gathering stops after an unsupported version (only Status.Version is set)
// or missing grants (Status, Account and MissingGrants are set).
type preflightFacts struct {
	Status         proto.MySQLStatus
	VersionComment string   // @@version_comment, which names forks such as Percona Server
	Account        string   // CURRENT_USER()
	MissingGrants  []string // GRANT statements the account lacks
	// ReadOnly and SuperReadOnly are @@global.read_only and
	// @@global.super_read_only, read when grants are missing: root's
	// plain GRANT is refused (error 1290) only when both are ON (measured,
	// TestGrantsFourFlagStatesRealMysqld). LockErr: they could not be read.
	ReadOnly      bool
	SuperReadOnly bool
	LockErr       error
	// PinnedReplica: the role pin of this server is replica.
	PinnedReplica bool
	Databases     []proto.DatabaseInfo

	// Master.
	SkipNetworking bool
	ClonePlugin    string // PLUGIN_STATUS of the clone plugin; "" when not installed
	ReplUserExists bool
	// LegacyAccounts: proto.PreflightResult.LegacyAccounts.
	LegacyAccounts []string
	// ClientCertRefusal: proto.PreflightResult.ClientCertRefusal.
	ClientCertRefusal string
	NonInnoDB         []string // "schema.table (ENGINE)" in the selected databases, at most maxListed
	NonInnoDBCount    int

	// Replica.
	Unreachable error // TCPReachable's error for the master
	DiskPath    string
	DiskFree    uint64
	DiskErr     error

	// Quarantined: the server is a quarantined old master (the handler
	// reads the role pin).
	Quarantined bool
}

// legacyLoginName is the replication account every replica of an older
// dbpanel shared. It may copy data from any address, and no product code
// makes or uses it: a master preflight only looks for it.
const legacyLoginName = "dbpanel_repl"

// legacyAccounts are the rows of legacyLoginName, ready-quoted.
func legacyAccounts(ctx context.Context, db *sql.DB) ([]string, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	hosts, err := accountHosts(ctx, conn, legacyLoginName)
	if err != nil {
		return nil, fmt.Errorf("cari akun %s dari pemasangan lama: %w", legacyLoginName, err)
	}
	var out []string
	for _, host := range hosts {
		out = append(out, quoteString(legacyLoginName)+"@"+quoteString(host))
	}
	return out, nil
}

func gatherPreflight(ctx context.Context, h Host, db *sql.DB, p proto.PreflightParams) (preflightFacts, error) {
	var f preflightFacts
	// The version alone first: on MariaDB or an old MySQL the queries in
	// Status may fail, and the answer must be the version check.
	if err := db.QueryRowContext(ctx, "SELECT @@version, @@version_comment").Scan(&f.Status.Version, &f.VersionComment); err != nil {
		return f, fmt.Errorf("baca versi MySQL: %w", err)
	}
	if _, err := supportedVersion(f.Status.Version, f.VersionComment); err != nil {
		return f, nil
	}

	// An account without enough privileges reads a partial status; the
	// grants check reports that before any check could trust it.
	version := f.Status.Version
	st, statusErr := Status(ctx, db)
	if statusErr != nil && !isPrivilegeError(statusErr) {
		return f, statusErr
	}
	f.Status = st
	required := masterGrants
	if p.Role == roleReplica {
		required = replicaGrants
	}
	if err := db.QueryRowContext(ctx, "SELECT CURRENT_USER()").Scan(&f.Account); err != nil {
		return f, fmt.Errorf("baca akun MySQL: %w", err)
	}
	grants, err := showGrants(ctx, db)
	if err != nil {
		return f, err
	}
	if f.MissingGrants = missingGrants(grants, f.Account, requiredGrants(required, version)); len(f.MissingGrants) > 0 {
		// The fix the check prints depends on the lock: root's plain
		// GRANT is refused (error 1290) only with both flags ON.
		f.LockErr = db.QueryRowContext(ctx, "SELECT @@global.read_only, @@global.super_read_only").
			Scan(&f.ReadOnly, &f.SuperReadOnly)
		return f, nil
	}
	if statusErr != nil {
		return f, statusErr // refused although the grants look complete (roles, partial revokes)
	}
	if f.Databases, err = listDatabases(ctx, db); err != nil {
		return f, err
	}

	switch p.Role {
	case roleMaster:
		vars, err := nameValues(ctx, db, `SHOW GLOBAL VARIABLES WHERE Variable_name = 'skip_networking'`)
		if err != nil {
			return f, fmt.Errorf("baca variabel MySQL: %w", err)
		}
		f.SkipNetworking = on(vars["skip_networking"])
		err = db.QueryRowContext(ctx, `SELECT PLUGIN_STATUS FROM information_schema.plugins WHERE PLUGIN_NAME = 'clone'`).Scan(&f.ClonePlugin)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return f, fmt.Errorf("baca status plugin clone: %w", err)
		}
		if p.ReplUser != "" {
			var n int
			if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql.user WHERE user = ?", p.ReplUser).Scan(&n); err != nil {
				return f, fmt.Errorf("baca user replikasi: %w", err)
			}
			f.ReplUserExists = n > 0
		}
		if f.ClientCertRefusal, err = clientCertRefusal(ctx, db, h.Layout()); err != nil {
			return f, err
		}
		// After the certificate check: with an unreadable mysql.user, that
		// one's error says what could not be checked.
		if f.LegacyAccounts, err = legacyAccounts(ctx, db); err != nil {
			return f, err
		}
		if f.NonInnoDB, f.NonInnoDBCount, err = nonInnoDBTables(ctx, db, p.Databases); err != nil {
			return f, err
		}
	case roleReplica:
		f.Unreachable = h.TCPReachable(ctx, p.PeerHost, p.PeerPort, reachTimeout)
		if f.DiskPath = f.Status.DataDir; f.DiskPath == "" {
			f.DiskPath = h.Layout().DataDir
		}
		f.DiskFree, _, f.DiskErr = h.DiskFree(f.DiskPath)
	}
	return f, nil
}

// clientCertRefusal is the refusal mysql.tlsInstall would give for the
// server's client-certificate accounts, "" when it would go on.
func clientCertRefusal(ctx context.Context, db *sql.DB, l Layout) (string, error) {
	old, err := readTLSVars(ctx, db)
	if err != nil {
		return "", err
	}
	err = refuseClientCertAccounts(ctx, db, old, installedVars(l).ca.String)
	if pe, ok := errors.AsType[*commands.ParamError](err); ok {
		return pe.Msg, nil
	}
	return "", err
}

// nonInnoDBTables lists base tables not stored in InnoDB in dbs (every user
// database when dbs is empty): the first maxListed and how many there are.
func nonInnoDBTables(ctx context.Context, db *sql.DB, dbs []string) ([]string, int, error) {
	q := `SELECT table_schema, table_name, engine FROM information_schema.tables
		WHERE table_type = 'BASE TABLE' AND engine <> 'InnoDB'
			AND table_schema NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema')`
	var args []any
	if len(dbs) > 0 {
		q += " AND table_schema IN (?" + strings.Repeat(", ?", len(dbs)-1) + ")"
		for _, d := range dbs {
			args = append(args, d)
		}
	}
	rows, err := db.QueryContext(ctx, q+" ORDER BY table_schema, table_name", args...)
	if err != nil {
		return nil, 0, fmt.Errorf("baca engine tabel: %w", err)
	}
	defer rows.Close()
	var out []string
	n := 0
	for rows.Next() {
		var schema, table, engine string
		if err := rows.Scan(&schema, &table, &engine); err != nil {
			return nil, 0, fmt.Errorf("baca engine tabel: %w", err)
		}
		if n++; n <= maxListed {
			out = append(out, fmt.Sprintf("%s.%s (%s)", schema, table, engine))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("baca engine tabel: %w", err)
	}
	return out, n, nil
}

// checkList collects checks in order.
type checkList []proto.Check

func (l *checkList) add(id, status, title, detail string) *proto.Check {
	*l = append(*l, proto.Check{ID: id, Status: status, Title: title, Detail: detail})
	return &(*l)[len(*l)-1]
}

// evaluatePreflight turns facts into checks. An unsupported version stops
// after the version check and missing grants after the grants check: what
// follows would be read from an unsupported server or a partial status.
func evaluatePreflight(p proto.PreflightParams, f preflightFacts) proto.PreflightResult {
	res := proto.PreflightResult{Status: f.Status, ServedCertCheck: true, ClientCertRefusal: f.ClientCertRefusal,
		LegacyAccounts: f.LegacyAccounts}
	var l checkList
	finish := func() proto.PreflightResult {
		res.Checks = []proto.Check(l)
		if res.Checks == nil {
			res.Checks = []proto.Check{}
		}
		res.Worst = worstStatus(res.Checks)
		return res
	}

	local, err := supportedVersion(f.Status.Version, f.VersionComment)
	if err != nil {
		running := f.Status.Version
		if f.VersionComment != "" {
			running += " (" + f.VersionComment + ")"
		}
		l.add("version", proto.CheckFail, "Versi MySQL", fmt.Sprintf("%v; server ini menjalankan %s", ErrUnsupported, running))
		return finish()
	}
	l.add("version", proto.CheckOK, "Versi MySQL", fmt.Sprintf("MySQL %s (seri %s)", f.Status.Version, local.Series))

	var v peerVersions
	if p.Role == roleReplica {
		v = replicaIdentityChecks(&l, p, f, local)
	}

	if len(f.MissingGrants) > 0 && f.Quarantined {
		l.add("grants", proto.CheckFail, "Hak akses akun admin", fmt.Sprintf(grantsQuarantinedText, f.Account))
		return finish()
	}
	if len(f.MissingGrants) > 0 {
		c := l.add("grants", proto.CheckFail, "Hak akses akun admin", "")
		switch {
		case f.LockErr != nil:
			c.Detail = fmt.Sprintf(grantsLockUnreadText, f.Account, f.LockErr)
			c.FixSQL = f.MissingGrants
		case f.ReadOnly && f.SuperReadOnly:
			c.Detail = fmt.Sprintf(grantsLockedText, f.Account)
			c.FixSQL = lockedGrantSession(f.MissingGrants)
		case f.PinnedReplica:
			// Written to the binary log, a GRANT here would be a transaction
			// of this replica's own, which a later promote reads as own
			// writes: the session keeps it out.
			c.Detail = fmt.Sprintf(grantsReplicaText, f.Account)
			c.FixSQL = append([]string{"SET SESSION sql_log_bin = 0"}, f.MissingGrants...)
		default:
			c.Detail = fmt.Sprintf(grantsPlainText, f.Account)
			c.FixSQL = f.MissingGrants
		}
		return finish()
	}
	l.add("grants", proto.CheckOK, "Hak akses akun admin", "hak yang diperiksa lengkap untuk peran "+p.Role)

	switch p.Role {
	case roleMaster:
		masterChecks(&l, &res, p, f)
	case roleReplica:
		cloneOK := replicaChecks(&l, p, f, v)
		// The target is empty or, on a resync, holds only databases the
		// user agreed to drop.
		targetClear := !slices.ContainsFunc(f.Databases, func(d proto.DatabaseInfo) bool { return !wipeListed(p, f, d.Name) })
		switch {
		case v.peerErr != nil || !v.sameSeries || v.self:
			// No copy method for a master this server cannot replicate from.
		case cloneOK && len(p.Databases) == 0 && targetClear:
			res.Method = "clone"
		default:
			res.Method = "dump"
		}
	}
	return finish()
}

// Texts of the checks on a quarantined server: T14 for grants (no GRANT
// statements: they could not run on a read-only server as they stand), T13
// at the end of dedicated.
const (
	// grantsPlainText: the account lacks privileges on a server where
	// root's plain GRANT is accepted (not both read-only flags ON); FixSQL
	// holds the GRANT statements.
	grantsPlainText = "akun %s belum punya semua hak yang dibutuhkan; jalankan perintah GRANT berikut sebagai root lalu periksa ulang"
	// grantsReplicaText (P289, not in the spec): the same as grantsPlainText
	// on a server pinned replica; FixSQL holds SET SESSION sql_log_bin = 0
	// and the GRANT statements, to run in one session.
	grantsReplicaText = "akun %s belum punya semua hak yang dibutuhkan; jalankan pernyataan berikut sebagai root, semuanya dalam " +
		"satu sesi (SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik " +
		"replika ini sendiri), lalu periksa ulang"
	// grantsLockedText (P210, not in the spec): the same on a server
	// locked for everyone (read_only and super_read_only ON), the one
	// state where MySQL refuses root's plain GRANT (error 1290); FixSQL
	// holds lockedGrantSession. From (read_only OFF, super_read_only ON)
	// root's plain GRANT is accepted and applications write: the plain
	// fix (D0c fix round 3, R138).
	grantsLockedText = "akun %s belum punya semua hak yang dibutuhkan. Server ini terkunci baca-saja (read_only dan " +
		"super_read_only ON), jadi GRANT biasa ditolak MySQL (galat 1290): jalankan pernyataan berikut di server ini sebagai " +
		"root MySQL, semuanya dalam satu sesi (SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, dan dua " +
		"pernyataan terakhir mengembalikan kunci seperti semula), lalu periksa ulang. " + lockedGrantHalfway
	// grantsLockUnreadText (P211, not in the spec) is below, built from
	// lockedGrantSessionText.
	grantsQuarantinedText = "akun %s belum punya semua hak yang dibutuhkan. Jalankan di server ini: sudo dbpanel " +
		"agent grant-admin, lalu tekan \"Ulangi dari tahap ini\" pada pekerjaan di panel."
	dedicatedQuarantinedText = "Untuk tiap database itu jalankan di server ini: sudo dbpanel agent drop-database " +
		"<nama> (perintah itu membuat cadangan dulu), lalu tekan \"Ulangi dari tahap ini\"."
)

// supportedVersion is ParseVersion that also refuses forks recognisable only
// by @@version_comment: Percona Server, and MariaDB builds without
// "MariaDB" in @@version.
func supportedVersion(version, comment string) (Dialect, error) {
	if c := strings.ToLower(comment); strings.Contains(c, "percona") || strings.Contains(c, "mariadb") {
		return Dialect{}, ErrUnsupported
	}
	return ParseVersion(version)
}

// versionTested reports whether the server is Oracle MySQL of a tested
// series: a fork that carries such a version number is not.
func versionTested(version, comment string) bool {
	_, err := supportedVersion(version, comment)
	return err == nil && mysqlversion.IsTested(version)
}

// peerVersions is how this server's version and identity compare with the
// master's.
type peerVersions struct {
	local, peer Dialect
	peerErr     error // the master's version does not parse
	sameSeries  bool
	self        bool // the master is this very server
}

// replicaIdentityChecks adds same_series and self_peer. They come before
// grants: @@version and @@server_uuid are readable by any account.
func replicaIdentityChecks(l *checkList, p proto.PreflightParams, f preflightFacts, local Dialect) peerVersions {
	v := peerVersions{local: local}
	v.peer, v.peerErr = ParseVersion(p.PeerVersion)
	v.sameSeries = v.peerErr == nil && local.SameSeries(v.peer)
	const title = "Seri versi sama dengan master"
	switch {
	case p.PeerVersion == "":
		l.add("same_series", proto.CheckFail, title, "versi MySQL master tidak diketahui")
	case v.peerErr != nil:
		l.add("same_series", proto.CheckFail, title, fmt.Sprintf("versi MySQL master %s tidak didukung", p.PeerVersion))
	case !v.sameSeries:
		l.add("same_series", proto.CheckFail, title, fmt.Sprintf(
			"master menjalankan MySQL %s (seri %s), server ini %s (seri %s); keduanya harus satu seri",
			p.PeerVersion, v.peer.Series, f.Status.Version, local.Series))
	default:
		l.add("same_series", proto.CheckOK, title, "seri "+local.Series+" sama dengan master")
	}

	const selfTitle = "Server tujuan bukan master itu sendiri"
	v.self = p.PeerServerUUID != "" && strings.EqualFold(p.PeerServerUUID, f.Status.ServerUUID)
	switch {
	case v.self:
		l.add("self_peer", proto.CheckFail, selfTitle, "server tujuan sama dengan master (server_uuid identik); pilih server lain")
	case p.PeerServerUUID == "":
		l.add("self_peer", proto.CheckWarn, selfTitle, "server_uuid master tidak diketahui; tidak bisa dipastikan server ini bukan master")
	default:
		l.add("self_peer", proto.CheckOK, selfTitle, "server_uuid server ini berbeda dari master")
	}
	return v
}

func masterChecks(l *checkList, res *proto.PreflightResult, p proto.PreflightParams, f preflightFacts) {
	st := f.Status
	if st.ServerID == 0 {
		// Siapkan master sets it (mysql.configure): not a reason to stop.
		c := l.add("server_id", proto.CheckWarn, "server_id", "server_id masih 0; replikasi butuh server_id unik (akan diatur otomatis)")
		c.FixSQL = []string{fmt.Sprintf("SET PERSIST server_id=%d", newServerID())}
	} else {
		l.add("server_id", proto.CheckOK, "server_id", fmt.Sprintf("server_id = %d", st.ServerID))
	}

	if st.LogBin {
		l.add("log_bin", proto.CheckOK, "Binary log", "binary log aktif")
	} else {
		c := l.add("log_bin", proto.CheckNeedsRestart, "Binary log", "binary log mati; perlu diaktifkan di konfigurasi lalu MySQL direstart")
		c.FixConfig = "log-bin=binlog"
	}

	if strings.EqualFold(st.BinlogFormat, "ROW") {
		l.add("binlog_format", proto.CheckOK, "Format binlog", "binlog_format = ROW")
	} else {
		// mysql.configure sets it online; connections already open keep
		// their session's format until they reconnect.
		c := l.add("binlog_format", proto.CheckWarn, "Format binlog", fmt.Sprintf(
			"binlog_format = %s; replikasi butuh ROW (akan diubah otomatis; koneksi aplikasi yang sudah terbuka tetap memakai format lama sampai tersambung ulang)",
			st.BinlogFormat))
		c.FixSQL = []string{"SET PERSIST binlog_format='ROW'"}
	}

	gtidOn := strings.EqualFold(st.GTIDMode, "ON")
	if gtidOn {
		l.add("gtid_mode", proto.CheckOK, "Mode GTID", "gtid_mode = ON")
	} else {
		l.add("gtid_mode", proto.CheckWarn, "Mode GTID", fmt.Sprintf("gtid_mode = %s; akan dinaikkan bertahap tanpa restart", st.GTIDMode))
	}
	if st.EnforceGTID {
		l.add("enforce_gtid_consistency", proto.CheckOK, "Konsistensi GTID", "enforce_gtid_consistency = ON")
	} else {
		l.add("enforce_gtid_consistency", proto.CheckWarn, "Konsistensi GTID", "enforce_gtid_consistency belum ON; akan dinaikkan bertahap tanpa restart")
	}

	switch f.ClonePlugin {
	case "ACTIVE":
		l.add("clone_plugin", proto.CheckOK, "Plugin CLONE", "plugin clone aktif")
	case "":
		l.add("clone_plugin", proto.CheckWarn, "Plugin CLONE", "plugin clone belum terpasang; akan diaktifkan")
	default:
		l.add("clone_plugin", proto.CheckWarn, "Plugin CLONE", fmt.Sprintf("plugin clone berstatus %s; akan diaktifkan", f.ClonePlugin))
	}

	const bindTitle = "Alamat yang didengar MySQL"
	local := isLocalBind(st.BindAddress)
	switch {
	case f.SkipNetworking:
		c := l.add("bind_address", proto.CheckNeedsRestart, bindTitle,
			"MySQL tidak menerima koneksi TCP (skip-networking); perlu diubah di konfigurasi lalu MySQL direstart")
		c.FixConfig = "skip-networking=OFF"
		if local {
			c.FixConfig += "\nbind-address=0.0.0.0"
		}
	case local:
		c := l.add("bind_address", proto.CheckNeedsRestart, bindTitle, fmt.Sprintf(
			"MySQL hanya mendengar di %s sehingga replika tidak bisa terhubung; perlu bind-address=0.0.0.0 lalu MySQL direstart", st.BindAddress))
		c.FixConfig = "bind-address=0.0.0.0"
	default:
		where := st.BindAddress
		if where == "" || where == "*" {
			where = "semua alamat"
		}
		l.add("bind_address", proto.CheckOK, bindTitle, "MySQL mendengar di "+where)
	}

	if p.ReplUser != "" {
		if f.ReplUserExists {
			l.add("repl_user", proto.CheckOK, "Login pemeriksaan", fmt.Sprintf("user %s sudah ada", p.ReplUser))
		} else {
			l.add("repl_user", proto.CheckWarn, "Login pemeriksaan", fmt.Sprintf("user %s belum ada; akan dibuat", p.ReplUser))
		}
	}

	if f.NonInnoDBCount > 0 {
		detail := "tabel non-InnoDB tidak aman untuk CLONE dan GTID, ubah ke InnoDB dulu: " + strings.Join(f.NonInnoDB, ", ")
		if more := f.NonInnoDBCount - len(f.NonInnoDB); more > 0 {
			detail += fmt.Sprintf(" dan %d lainnya", more)
		}
		l.add("non_innodb", proto.CheckFail, "Tabel non-InnoDB", detail)
	} else {
		l.add("non_innodb", proto.CheckOK, "Tabel non-InnoDB", "semua tabel memakai InnoDB")
	}

	var found []string
	if st.BinlogDumpThreads > 0 {
		found = append(found, fmt.Sprintf("%d replika sedang membaca binlog server ini", st.BinlogDumpThreads))
	}
	if st.Replica != nil {
		found = append(found, "server ini adalah replika dari "+net.JoinHostPort(st.Replica.SourceHost, strconv.Itoa(st.Replica.SourcePort)))
	}
	// Raising gtid_mode breaks replication that does not use GTID, in
	// either direction.
	var breaks []string
	if st.BinlogDumpThreads > 0 && !gtidOn {
		breaks = append(breaks, "menaikkan gtid_mode akan memutus replika lama yang belum GTID")
	}
	if st.Replica != nil && !gtidOn {
		breaks = append(breaks, "server ini sudah menjadi replika tanpa GTID; menaikkan gtid_mode akan memutus replikasinya")
	}
	const replTitle = "Replikasi yang sudah ada"
	switch {
	case len(breaks) > 0:
		l.add("existing_replication", proto.CheckFail, replTitle, strings.Join(append(found, breaks...), "; "))
	case len(found) > 0:
		l.add("existing_replication", proto.CheckWarn, replTitle, strings.Join(found, "; ")+"; panel tidak mengelola replikasi ini")
	default:
		l.add("existing_replication", proto.CheckOK, replTitle, "tidak ada replikasi lain")
	}

	sizes := map[string]uint64{}
	for _, d := range f.Databases {
		sizes[d.Name] = d.Bytes
	}
	selected := p.Databases
	if len(selected) == 0 {
		for _, d := range f.Databases {
			selected = append(selected, d.Name)
		}
	}
	var missing []string
	for _, name := range selected {
		size, ok := sizes[name]
		if !ok {
			missing = append(missing, name)
		}
		res.DataBytes += size
	}
	if len(missing) > 0 {
		l.add("data_size", proto.CheckFail, "Ukuran data", "database tidak ditemukan di server ini: "+strings.Join(missing, ", "))
	} else {
		l.add("data_size", proto.CheckOK, "Ukuran data", fmt.Sprintf("%s di %d database", gigabytes(res.DataBytes), len(selected)))
	}
}

// replicaChecks adds the replica role's checks after grants and reports
// whether CLONE is possible as far as versions go.
func replicaChecks(l *checkList, p proto.PreflightParams, f preflightFacts, v peerVersions) (cloneOK bool) {
	addr := net.JoinHostPort(p.PeerHost, strconv.Itoa(p.PeerPort))
	if f.Unreachable != nil {
		l.add("reachable", proto.CheckFail, "Koneksi ke master", fmt.Sprintf(
			"tidak bisa menjangkau %s dari server ini; periksa firewall dan bind-address master", addr))
	} else {
		l.add("reachable", proto.CheckOK, "Koneksi ke master", addr+" bisa dijangkau dari server ini")
	}

	need := p.PeerDataBytes + p.PeerDataBytes/5 // × 1.2 without overflow
	// On a resync the replica's current data is dropped first: it counts
	// as free space.
	avail, have := f.DiskFree, fmt.Sprintf("ruang kosong di %s %s", f.DiskPath, gigabytes(f.DiskFree))
	if p.Resync && p.ReclaimBytes > 0 {
		if avail += p.ReclaimBytes; avail < f.DiskFree {
			avail = math.MaxUint64
		}
		have += fmt.Sprintf(" ditambah data replika lama %s yang akan dibuang", gigabytes(p.ReclaimBytes))
	}
	switch {
	case f.DiskErr != nil:
		l.add("disk", proto.CheckFail, "Ruang disk", fmt.Sprintf("tidak bisa membaca ruang disk %s: %v", f.DiskPath, f.DiskErr))
	case avail < need:
		l.add("disk", proto.CheckFail, "Ruang disk", fmt.Sprintf("%s, butuh %s (1.2 × data master %s)",
			have, gigabytes(need), gigabytes(p.PeerDataBytes)))
	default:
		l.add("disk", proto.CheckOK, "Ruang disk", fmt.Sprintf("%s, butuh %s", have, gigabytes(need)))
	}

	onMaster := map[string]bool{}
	for _, d := range p.PeerDatabases {
		onMaster[d] = true
	}
	var foreign, leftover, wiped []string
	for _, d := range f.Databases {
		switch {
		case wipeListed(p, f, d.Name):
			wiped = append(wiped, d.Name) // already confirmed for this resync
		case onMaster[d.Name]:
			leftover = append(leftover, d.Name)
		default:
			foreign = append(foreign, d.Name)
		}
	}
	if len(foreign) > 0 {
		detail := fmt.Sprintf("server ini masih berisi database lain (%s); versi ini hanya mendukung server replika khusus",
			strings.Join(foreign, ", "))
		if f.Quarantined {
			detail += ". " + dedicatedQuarantinedText
		}
		l.add("dedicated", proto.CheckFail, "Server replika khusus", detail)
	} else {
		l.add("dedicated", proto.CheckOK, "Server replika khusus", "tidak ada database lain di server ini")
	}
	const leftTitle = "Database bernama sama dengan di master"
	wipe := "database bernama sama dengan di master akan dibuang: " + strings.Join(leftover, ", ")
	switch {
	case v.self:
		// These are the master's own databases: never offer to drop them.
		l.add("leftover", proto.CheckFail, leftTitle, "server tujuan sama dengan master; databasenya tidak boleh dibuang")
	case len(leftover) == 0 && len(wiped) > 0:
		l.add("leftover", proto.CheckOK, leftTitle, "database replika lama akan dibuang sesuai konfirmasi: "+strings.Join(wiped, ", "))
	case len(leftover) == 0:
		l.add("leftover", proto.CheckOK, leftTitle, "tidak ada database bernama sama dengan di master")
	case p.ConfirmWipe:
		l.add("leftover", proto.CheckOK, leftTitle, wipe+" (sudah dikonfirmasi)")
	default:
		l.add("leftover", proto.CheckNeedsConfirm, leftTitle, wipe)
	}

	const lctnTitle = "Aturan huruf besar-kecil nama tabel"
	switch peer := p.PeerLowerCaseTableNames; {
	case peer == nil:
	case *peer != f.Status.LowerCaseTableNames:
		l.add("lower_case_table_names", proto.CheckFail, lctnTitle, fmt.Sprintf(
			"master memakai lower_case_table_names=%d, server ini %d; keduanya harus sama. Nilai ini hanya bisa diatur saat "+
				"MySQL pertama kali dipasang (sebelum data dibuat): pasang ulang MySQL di server ini dengan "+
				"lower_case_table_names=%d di konfigurasi, atau pilih server lain",
			*peer, f.Status.LowerCaseTableNames, *peer))
	default:
		l.add("lower_case_table_names", proto.CheckOK, lctnTitle, fmt.Sprintf("lower_case_table_names=%d sama dengan master", *peer))
	}

	if rs := f.Status.Replica; rs != nil {
		// The snapshot step resets it (mysql.resetReplica): the panel names
		// it to the user before going on.
		l.add("existing_replication", proto.CheckWarn, "Replikasi yang sudah ada", fmt.Sprintf(
			"server ini sudah diatur sebagai replika dari %s; pengaturan replikasi itu akan dihapus",
			net.JoinHostPort(rs.SourceHost, strconv.Itoa(rs.SourcePort))))
	}

	if n := f.Status.BinlogDumpThreads; n > 0 {
		l.add("not_master", proto.CheckFail, "Bukan sumber replikasi", fmt.Sprintf(
			"%d replika sedang membaca binlog server ini; server yang menjadi sumber tidak bisa dijadikan replika", n))
	} else {
		l.add("not_master", proto.CheckOK, "Bukan sumber replikasi", "tidak ada replika yang membaca binlog server ini")
	}

	// Before 8.0.37 (on either side) CLONE needs the exact same release.
	const cloneTitle = "Versi untuk CLONE"
	local, peer := v.local, v.peer
	samePatch := local.Major == peer.Major && local.Minor == peer.Minor && local.Patch == peer.Patch
	switch {
	case v.peerErr != nil:
		l.add("clone_patch", proto.CheckWarn, cloneTitle, "versi master tidak bisa dibaca")
	case !v.sameSeries:
		l.add("clone_patch", proto.CheckWarn, cloneTitle, "seri berbeda")
	case (local.CloneNeedsExactPatch() || peer.CloneNeedsExactPatch()) && !samePatch:
		l.add("clone_patch", proto.CheckWarn, cloneTitle, fmt.Sprintf(
			"CLONE di bawah 8.0.37 butuh versi yang persis sama (master %s, server ini %s); data akan disalin dengan dump",
			p.PeerVersion, f.Status.Version))
	default:
		l.add("clone_patch", proto.CheckOK, cloneTitle, "versi master dan server ini bisa memakai CLONE")
		return true
	}
	return false
}

// wipeListed reports whether the target database name is on p.WipeList of
// a resync, compared as this server's lower_case_table_names compares
// names: exactly with 0, without case otherwise.
func wipeListed(p proto.PreflightParams, f preflightFacts, name string) bool {
	if !p.Resync {
		return false
	}
	return slices.ContainsFunc(p.WipeList, func(w string) bool {
		if f.Status.LowerCaseTableNames == 0 {
			return w == name
		}
		return strings.EqualFold(w, name)
	})
}

// isLocalBind reports whether every address in bind_address (comma-separated
// since 8.0.13, each optionally "/namespace") is a loopback address.
func isLocalBind(bind string) bool {
	if strings.TrimSpace(bind) == "" {
		return false
	}
	for _, a := range strings.Split(bind, ",") {
		a, _, _ = strings.Cut(strings.TrimSpace(a), "/")
		if strings.EqualFold(a, "localhost") {
			continue
		}
		if ip := net.ParseIP(a); ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

// newServerID picks a server_id in [2, 4294967295].
func newServerID() uint32 { return rand.Uint32N(math.MaxUint32-1) + 2 }

var severity = map[string]int{
	proto.CheckOK: 0, proto.CheckWarn: 1, proto.CheckNeedsConfirm: 2, proto.CheckNeedsRestart: 3, proto.CheckFail: 4,
}

// worstStatus is the most severe status among checks: fail > needs_restart >
// needs_confirm > warn > ok.
func worstStatus(checks []proto.Check) string {
	worst := proto.CheckOK
	for _, c := range checks {
		if severity[c.Status] > severity[worst] {
			worst = c.Status
		}
	}
	return worst
}

func gigabytes(b uint64) string { return fmt.Sprintf("%.2f GB", float64(b)/(1<<30)) }

// lockedGrantSession is the one root session that runs grants on a server
// that may be locked read-only (R137, R138, R139): both flags shown to
// the operator first, out of the binary log, both flags saved,
// super_read_only lifted, the grants, then both put back,
// super_read_only first, never forced ON. Measured on MySQL 8.0 from all
// four (read_only, super_read_only) states (D0c fix round 3,
// TestGrantsFourFlagStatesRealMysqld): an ordinary account writes
// exactly as before and gtid_executed is unchanged; the flags come back
// exactly except from (OFF,ON), which ends (OFF,OFF) because setting
// read_only OFF turns super_read_only OFF.
func lockedGrantSession(grants []string) []string {
	out := []string{"SELECT @@global.read_only, @@global.super_read_only", "SET SESSION sql_log_bin = 0",
		"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
		"SET GLOBAL super_read_only = OFF"}
	out = append(out, grants...)
	return append(out, "SET GLOBAL super_read_only = @dbpanel_sro", "SET GLOBAL read_only = @dbpanel_ro")
}

// lockedGrantHalfway (R138, N2-2, R139) is what P190, P210 and P211 say
// about a session that stops half-way or drops: note the two values the
// first statement answers; on a drop put them back in a new root session,
// super_read_only first. Measured from all four start states, dropped
// after the OFF and between the two restores
// (TestGrantsDroppedSessionAdviceRealMysqld): applications write exactly
// as before, (ON,ON) is locked again, gtid_executed is unchanged; noted
// (0,1) ends (0,0), as the recipe itself does.
const lockedGrantHalfway = "Catat dulu dua nilai yang dijawab pernyataan pertama (SELECT @@global.read_only, " +
	"@@global.super_read_only): nilai pertama untuk read_only, nilai kedua untuk super_read_only. Bila satu pernyataan " +
	"gagal di tengah jalan, tetap jalankan dua pernyataan terakhir di sesi yang sama. Bila sesinya terputus, kembalikan " +
	"kedua nilai yang dicatat itu sebagai root di sesi baru: SET GLOBAL super_read_only = <nilai kedua>; SET GLOBAL " +
	"read_only = <nilai pertama>. Bila yang dicatat 0 lalu 1, super_read_only berakhir 0, dan itu tidak apa-apa: " +
	"aplikasi tetap bisa menulis seperti sebelumnya"

// LockedGrantSession is lockedGrantSession for the panel's drift test: the
// panel shows the same recipe on a locked server's page and keeps a mirror
// of it (internal/panel/grants), which a test holds equal to this.
func LockedGrantSession(grants []string) []string { return lockedGrantSession(grants) }

// LockedGrantHalfway is lockedGrantHalfway, for the same drift test.
func LockedGrantHalfway() string { return lockedGrantHalfway }

// lockedGrantSessionText is lockedGrantSession written in a text, the
// grants named "pernyataan GRANT itu" (P190, P211).
var lockedGrantSessionText = strings.Join(lockedGrantSession([]string{"pernyataan GRANT itu"}), "; ")

// grantsLockUnreadText (P211, not in the spec): the lock could not be
// read; FixSQL holds the plain GRANT statements.
var grantsLockUnreadText = "akun %s belum punya semua hak yang dibutuhkan; jalankan perintah GRANT berikut sebagai root lalu " +
	"periksa ulang. Kunci baca-saja server ini tidak bisa dibaca (%v): bila MySQL menolak GRANT itu dengan galat 1290 " +
	"(super_read_only), jalankan dalam satu sesi root: " + lockedGrantSessionText + ". " + lockedGrantHalfway

// versionFork reports whether the server is a fork of a release the panel
// could otherwise use.
func versionFork(version, comment string) bool {
	if _, err := ParseVersion(version); err != nil {
		return false
	}
	_, err := supportedVersion(version, comment)
	return err != nil
}
