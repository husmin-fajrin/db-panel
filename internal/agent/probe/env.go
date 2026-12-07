package probe

import "strings"

// noLoginFile points a MySQL client's login file (.mylogin.cnf) at one
// that reads as empty: 8.0 clients read it even with --no-defaults and
// after --defaults-file, where a host, port or user in it wins.
const noLoginFile = "MYSQL_TEST_LOGIN_FILE=/dev/null"

// CleanEnv is base without MYSQL_* and LIBMYSQL_* keys, with
// MYSQL_TEST_LOGIN_FILE=/dev/null, then set (KEY=value pairs, last wins).
// It is the environment of every MySQL program the agent runs (spec 5.6,
// R-201): a MYSQL_PWD, MYSQL_HOST or MYSQL_HOME of the agent's own, or a
// LIBMYSQL_* plugin setting, never steers them; a value the caller means
// them to have goes in set. A key keeps the place it first had; base is
// not changed.
func CleanEnv(base []string, set ...string) []string {
	out := make([]string, 0, len(base)+len(set)+1)
	at := make(map[string]int, len(base)+len(set)+1)
	add := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := at[k]; ok {
			out[i] = kv
			return
		}
		at[k] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "MYSQL_") || strings.HasPrefix(k, "LIBMYSQL_") {
			continue
		}
		add(kv)
	}
	add(noLoginFile)
	for _, kv := range set {
		add(kv)
	}
	return out
}
