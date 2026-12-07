// Package grants turns an agent's report of the grants its MySQL admin
// account lacks into GRANT statements the panel builds itself (spec R-192,
// K52), and names the role pins the panel knows. An agent's text is never
// trusted: an operator pastes these statements into a root MySQL session,
// so no byte of an agent's item reaches a statement except as a privilege
// name the panel matched against its own list.
package grants

import "strings"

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
	rest, ok := strings.CutPrefix(item, grantPrefix)
	if !ok {
		return "", false
	}
	tail := onAll + to
	suffix := ""
	switch {
	case strings.HasSuffix(rest, tail+withGO):
		rest, suffix = strings.TrimSuffix(rest, tail+withGO), withGO
	case strings.HasSuffix(rest, tail):
		rest = strings.TrimSuffix(rest, tail)
	default:
		return "", false
	}
	if rest == usage {
		if suffix == "" {
			return "", false // USAGE alone grants nothing
		}
		return grantPrefix + usage + tail + suffix, true
	}
	var privs []string
	for _, p := range strings.Split(rest, ", ") {
		known := knownPrivilege(p)
		if known == "" {
			return "", false
		}
		for _, q := range privs {
			if q == known {
				return "", false
			}
		}
		privs = append(privs, known)
	}
	return grantPrefix + strings.Join(privs, ", ") + tail + suffix, true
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

// Statements is Statement for every item of an agent's MissingGrants:
// the panel's statements, each once, in the agent's order, and whether
// any item was dropped (then T28 is shown once, without the item).
func Statements(items []string, account string) (stmts []string, dropped bool) {
	for _, it := range items {
		s, ok := Statement(it, account)
		if !ok {
			dropped = true
			continue
		}
		dup := false
		for _, have := range stmts {
			dup = dup || have == s
		}
		if !dup {
			stmts = append(stmts, s)
		}
	}
	return stmts, dropped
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
