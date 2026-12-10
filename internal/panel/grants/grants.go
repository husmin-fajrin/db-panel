// Package grants turns an agent's report of the grants its MySQL admin
// account lacks into GRANT statements the panel builds itself (spec R-192,
// K52), and names the role pins the panel knows. An agent's text is never
// trusted: an operator pastes these statements into a root MySQL session,
// so no byte of an agent's item reaches a statement except as a privilege
// name the panel matched against its own list.
package grants

import (
	"fmt"
	"slices"
	"strings"
)

// missingGrantPrivileges are the privileges the panel will print a GRANT
// for (K52); a test keeps it equal to mysql.RequiredReplicaGrants() plus
// the admin privileges (MissingAdminGrants), FLUSH_TABLES and SHOW
// DATABASES. "GRANT OPTION" is never printed as a privilege: the agent
// asks for it as "GRANT USAGE ... WITH GRANT OPTION".
var missingGrantPrivileges = []string{
	// The admin account's static privileges (staticGrants).
	"CREATE USER", "RELOAD", "PROCESS", "SELECT", "LOCK TABLES", "SHOW VIEW", "TRIGGER", "EVENT",
	"REPLICATION CLIENT", "REPLICATION SLAVE",
	// A replica's data privileges (replicaDataGrants).
	"DROP", "CREATE", "INSERT", "UPDATE", "DELETE", "ALTER", "INDEX", "CREATE VIEW", "CREATE ROUTINE",
	"ALTER ROUTINE", "REFERENCES", "CREATE TEMPORARY TABLES",
	// The dynamic ones (dynamicGrants), and FLUSH_TABLES from 8.0.31.
	"SYSTEM_VARIABLES_ADMIN", "REPLICATION_SLAVE_ADMIN", "BACKUP_ADMIN", "CLONE_ADMIN", "PERSIST_RO_VARIABLES_ADMIN",
	"CONNECTION_ADMIN", "FLUSH_TABLES",
	"GRANT OPTION",
	// A quarantined server whose listing cannot be proved complete.
	"SHOW DATABASES",
}

// grantOption is the list element printed as "USAGE ... WITH GRANT OPTION".
const grantOption = "GRANT OPTION"

const (
	grantPrefix = "GRANT "
	onAll       = " ON *.* TO "
	withGO      = " WITH GRANT OPTION"
	usage       = "USAGE"
)

// TextUnknownGrants is T28 (spec 5.11), word for word.
const TextUnknownGrants = "Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini."

// Bounds on an account the panel quotes: MySQL 8 user names hold at most
// 32 characters, host names at most 255.
const (
	maxUser = 32
	maxHost = 255
)

// Statement parses one agent MissingGrants item strictly and returns the
// panel's own statement for it; ok false for anything else. The item must
// be, byte for byte, a form the agent prints today: "GRANT " + privileges
// from missingGrantPrivileges (as the agent spells them: upper case,
// separated by ", ", none twice, never "GRANT OPTION") + " ON *.* TO " +
// account quoted as quoteAccount quotes it, optionally followed by
// " WITH GRANT OPTION"; or "GRANT USAGE ON *.* TO " + account +
// " WITH GRANT OPTION". account is the inventory account the panel holds
// for the server (user@host), never one read from the item; an account
// quoteAccount refuses makes every item fail. The statement returned is
// built from the panel's own list entries and its own quoting of account.
func Statement(item, account string) (stmt string, ok bool) {
	to, ok := quoteAccount(account)
	if !ok {
		return "", false
	}
	privs, suffix, ok := parse(item, to)
	if !ok {
		return "", false
	}
	if len(privs) == 1 && privs[0] == grantOption {
		return grantPrefix + usage + onAll + to + suffix, true
	}
	return grantPrefix + strings.Join(privs, ", ") + onAll + to + suffix, true
}

// parse reads item in the grammar of Statement, its account written as
// to: the privileges as the panel's own list entries (GRANT OPTION alone
// for "USAGE ... WITH GRANT OPTION") and the suffix (" WITH GRANT OPTION"
// or ""); ok false for anything else.
func parse(item, to string) (privs []string, suffix string, ok bool) {
	rest, ok := strings.CutPrefix(item, grantPrefix)
	if !ok {
		return nil, "", false
	}
	tail := onAll + to
	switch {
	case strings.HasSuffix(rest, tail+withGO):
		rest, suffix = strings.TrimSuffix(rest, tail+withGO), withGO
	case strings.HasSuffix(rest, tail):
		rest = strings.TrimSuffix(rest, tail)
	default:
		return nil, "", false
	}
	if rest == usage {
		if suffix == "" {
			return nil, "", false // USAGE alone grants nothing
		}
		return []string{grantOption}, suffix, true
	}
	for _, p := range strings.Split(rest, ", ") {
		known := knownPrivilege(p)
		if known == "" || slices.Contains(privs, known) {
			return nil, "", false
		}
		privs = append(privs, known)
	}
	return privs, suffix, true
}

// knownPrivilege is the entry of missingGrantPrivileges equal to p
// (GRANT OPTION excepted); "" when there is none.
func knownPrivilege(p string) string {
	for _, k := range missingGrantPrivileges {
		if k == p && k != grantOption {
			return k
		}
	}
	return ""
}

// Advice is what the panel shows for an agent's MissingGrants (R-192).
type Advice struct {
	// Statements are the panel's own statements (Statement), each once,
	// in the agent's order.
	Statements []string
	// Unknown: an item was dropped, so T28 is shown once. Never set with
	// Unquotable.
	Unknown bool
	// Unquotable: the account (not empty) has a name the panel will not
	// quote, so no statement is built and P72 is shown (rulings R87, R91).
	Unquotable bool
	// With Unquotable, what the strict parse read from the items that name
	// the account as the agent quotes it, each privilege once, by the
	// panel's own list entries; all empty when no item could be read.
	// Privileges are asked for without the grant option, Grantable with it
	// (a privilege asked for both ways is only in Grantable), and
	// StaticGrantOption is "GRANT USAGE ... WITH GRANT OPTION": the grant
	// option MySQL 8 keeps once for all static privileges at *.*, where a
	// dynamic privilege keeps its own.
	Privileges        []string
	Grantable         []string
	StaticGrantOption bool
}

// Advise is the panel's advice for the agent's MissingGrants items of
// the inventory account. An empty account (an agent that reports none)
// is not Unquotable: every item is dropped (T28), and updating the agent
// is the way out.
func Advise(items []string, account string) Advice {
	var a Advice
	if Unquotable(account) {
		a.Unquotable = true
		to := AgentQuote(account)
		for _, it := range items {
			privs, suffix, ok := parse(it, to)
			if !ok {
				continue
			}
			switch {
			case len(privs) == 1 && privs[0] == grantOption:
				a.StaticGrantOption = true
			case suffix != "":
				for _, p := range privs {
					a.Privileges = slices.DeleteFunc(a.Privileges, func(q string) bool { return q == p })
					if !slices.Contains(a.Grantable, p) {
						a.Grantable = append(a.Grantable, p)
					}
				}
			default:
				for _, p := range privs {
					if !slices.Contains(a.Privileges, p) && !slices.Contains(a.Grantable, p) {
						a.Privileges = append(a.Privileges, p)
					}
				}
			}
		}
		return a
	}
	// Each statement once, in the agent's order; a set, not a scan of the
	// list, since the agent controls the list's length (Task 14 M3).
	seen := make(map[string]bool)
	for _, it := range items {
		s, ok := Statement(it, account)
		if !ok {
			a.Unknown = true
			continue
		}
		if !seen[s] {
			seen[s] = true
			a.Statements = append(a.Statements, s)
		}
	}
	return a
}

// Unquotable reports whether account is one the panel has but will not
// quote (P72): not empty, and refused by quoteAccount.
func Unquotable(account string) bool {
	_, ok := quoteAccount(account)
	return !ok && account != ""
}

// FlushTablesStatement is the panel's own statement giving account
// FLUSH_TABLES with the grant option, the one GRANT the agent asks for
// when it had to give a dump account RELOAD (dumpGrantsHere in the
// agent); ok false for an account quoteAccount refuses.
func FlushTablesStatement(account string) (stmt string, ok bool) {
	to, ok := quoteAccount(account)
	if !ok {
		return "", false
	}
	return grantPrefix + "FLUSH_TABLES" + onAll + to + withGO, true
}

// AgentQuote is account quoted as the agent's quoteAccount quotes it
// (internal/agent/drivers/mysql): split at the last "@", each part in
// single quotes with backslashes and quotes doubled. The panel only
// compares agent text with it, never prints it.
func AgentQuote(account string) string {
	user, host := account, ""
	if i := strings.LastIndex(account, "@"); i >= 0 {
		user, host = account[:i], account[i+1:]
	}
	q := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'" }
	return q(user) + "@" + q(host)
}

// TextUnquotableAccount is P72 (not in the spec, rulings R87, R91): why
// the panel prints no GRANT for an account whose name it will not quote
// (empty, too long, or holding unusual characters), the missing
// privileges by the panel's own names with WITH GRANT OPTION where adv
// asks for it (or that they could not be read), and the two ways out.
// who names the server ("server ini", "master"), page the page whose
// Hubungkan ulang button reconnects it ("server ini", "server master").
func TextUnquotableAccount(who, page string, adv Advice) string {
	head := fmt.Sprintf("Panel tidak menampilkan perintah GRANT karena nama akun admin MySQL %s kosong, terlalu panjang, "+
		"atau memuat karakter yang tidak biasa.", who)
	exit := fmt.Sprintf("klik Hubungkan ulang di halaman %s dan pakai akun yang namanya hanya huruf, angka, garis bawah, "+
		"titik dan tanda hubung.", page)
	var groups []string
	if len(adv.Privileges) > 0 {
		groups = append(groups, strings.Join(adv.Privileges, ", "))
	}
	if len(adv.Grantable) > 0 {
		groups = append(groups, strings.Join(adv.Grantable, ", ")+" dengan WITH GRANT OPTION")
	}
	if adv.StaticGrantOption {
		groups = append(groups, "GRANT OPTION untuk hak statis (GRANT USAGE ON *.* … WITH GRANT OPTION)")
	}
	if len(groups) == 0 {
		return head + " Hak yang kurang tidak bisa dibaca panel: berikan sendiri hak yang diperiksa panel (daftarnya di " +
			"README, bagian Hubungkan MySQL) di sesi MySQL sebagai root, atau " + exit
	}
	return head + " Berikan sendiri hak ON *.* berikut di sesi MySQL sebagai root: " + strings.Join(groups, "; ") +
		". Atau " + exit
}

// quoteAccount quotes account (CURRENT_USER()'s user@host) as
// 'user'@'host', but only an account it can quote with nothing to escape:
// exactly one "@", a user of 1 to 32 and a host of 1 to 255 characters,
// each only ASCII letters, digits and "_", ".", "-", "%" (a host also ":"
// and "/", for an IPv6 address or a netmask). A quote, a backtick, a
// backslash, a space or any other character makes ok false.
func quoteAccount(account string) (string, bool) {
	user, host, ok := strings.Cut(account, "@")
	if !ok || !plainName(user, maxUser, "") || !plainName(host, maxHost, ":/") {
		return "", false
	}
	return "'" + user + "'@'" + host + "'", true
}

// plainName reports whether s has 1 to limit bytes, each an ASCII letter,
// digit, "_", ".", "-", "%" or one of extra.
func plainName(s string, limit int, extra string) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("_.-%"+extra, c) >= 0:
		default:
			return false
		}
	}
	return true
}

// KnownPin reports whether pin is a role pin the panel knows ("", master,
// replica, quarantined, unassigned); others are shown as "tidak dikenal"
// with no agent text.
func KnownPin(pin string) bool {
	switch pin {
	case "", "master", "replica", "quarantined", "unassigned":
		return true
	}
	return false
}

// LockedSession is the statements an operator runs, in one root session, on
// a server locked for everyone (read_only and super_read_only both ON),
// the one state where MySQL refuses root's plain GRANT with error 1290: both
// flags shown, out of the binary log, both flags saved, super_read_only
// lifted, stmts, then both put back (super_read_only first). It mirrors the
// agent's lockedGrantSession; a test keeps the two equal.
func LockedSession(stmts []string) []string {
	out := []string{"SELECT @@global.read_only, @@global.super_read_only", "SET SESSION sql_log_bin = 0",
		"SET @dbpanel_ro = @@global.read_only, @dbpanel_sro = @@global.super_read_only",
		"SET GLOBAL super_read_only = OFF"}
	out = append(out, stmts...)
	return append(out, "SET GLOBAL super_read_only = @dbpanel_sro", "SET GLOBAL read_only = @dbpanel_ro")
}

// ReplicaSession is the statements an operator runs, in one root session, on
// a server pinned replica where root's plain GRANT is accepted: the GRANT
// out of the binary log first, so that it is not a transaction of the
// replica's own (a later promote reads that as own writes). It mirrors the
// agent's preflight fix on a pinned replica (P289).
func ReplicaSession(stmts []string) []string {
	return append([]string{"SET SESSION sql_log_bin = 0"}, stmts...)
}

// TextReplicaGrant is said above the replica recipe; it is the sentence the
// agent's preflight check gives for the same recipe (P289), written for the
// panel page.
const TextReplicaGrant = "Jalankan pernyataan berikut di MySQL server ini (sebagai root), semuanya dalam satu sesi " +
	"(SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik replika ini " +
	"sendiri), lalu klik Segarkan:"

// LockedHalfway is what to do when that session stops half-way or drops
// (the agent's lockedGrantHalfway, word for word).
const LockedHalfway = "Catat dulu dua nilai yang dijawab pernyataan pertama (SELECT @@global.read_only, " +
	"@@global.super_read_only): nilai pertama untuk read_only, nilai kedua untuk super_read_only. Bila satu pernyataan " +
	"gagal di tengah jalan, tetap jalankan dua pernyataan terakhir di sesi yang sama. Bila sesinya terputus, kembalikan " +
	"kedua nilai yang dicatat itu sebagai root di sesi baru: SET GLOBAL super_read_only = <nilai kedua>; SET GLOBAL " +
	"read_only = <nilai pertama>. Bila yang dicatat 0 lalu 1, super_read_only berakhir 0, dan itu tidak apa-apa: " +
	"aplikasi tetap bisa menulis seperti sebelumnya"

// TextLockedGrant is said above the locked recipe (P233).
const TextLockedGrant = "Server ini terkunci baca-saja (read_only dan super_read_only ON), jadi GRANT biasa ditolak MySQL (galat 1290). " +
	"Jalankan perintah berikut di MySQL server ini (sebagai root), semuanya dalam satu sesi, lalu klik Segarkan:"
