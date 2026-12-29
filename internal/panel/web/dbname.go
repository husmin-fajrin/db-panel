package web

import (
	"regexp"
	"strconv"
)

// agentDBName is the agent's own database naming rule (drivers/mysql
// dbNameRe).
var agentDBName = regexp.MustCompile(`^[\p{L}\p{N}_$][\p{L}\p{N}_$-]{0,63}$`)

// maxShownName bounds a name outside that rule; MySQL's own are at most 64
// characters.
const maxShownName = 128

// dbName is a database name as a list or dialog shows it (R-127). A name
// outside the agent's rule is quoted with everything but plain ASCII
// escaped and marked (P944), so it cannot pass for another. Display only:
// a form still sends the name itself.
func dbName(name string) string {
	if agentDBName.MatchString(name) {
		return name
	}
	if r := []rune(name); len(r) > maxShownName {
		name = string(r[:maxShownName]) + "…"
	}
	return strconv.QuoteToASCII(name) + " (nama tidak lazim)"
}

func dbNames(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = dbName(n)
	}
	return out
}
