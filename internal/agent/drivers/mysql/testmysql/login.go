package testmysql

import (
	"context"
	"fmt"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// ReplUserParams are the parameters of CreateReplUser.
type ReplUserParams struct {
	User       string
	Password   string
	FromHost   string // "" = "%"
	RequireSSL bool
}

// CreateReplUser makes the login a test rig replicates and reads peers with:
// p.User@p.FromHost with REPLICATION SLAVE and BACKUP_ADMIN, its password
// set again when the account is already there. No product code makes such an
// account: the panel's check login holds no privilege, and each replica has
// an account of its own. A rig uses one login for both.
func CreateReplUser(ctx context.Context, h mysql.Host, p ReplUserParams) error {
	if p.FromHost == "" {
		p.FromHost = "%"
	}
	db, err := h.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql.user WHERE user = ? AND host = ?",
		p.User, p.FromHost).Scan(&n); err != nil {
		return err
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&mode); err != nil {
		return err
	}
	quote := func(s string) string {
		if !strings.Contains(mode, "NO_BACKSLASH_ESCAPES") {
			s = strings.ReplaceAll(s, `\`, `\\`)
		}
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	name := quote(p.User) + "@" + quote(p.FromHost)
	verb, tls := "CREATE USER IF NOT EXISTS ", "NONE"
	if n > 0 {
		verb = "ALTER USER "
	}
	if p.RequireSSL {
		tls = "SSL"
	}
	stmts := []string{verb + name + " IDENTIFIED BY " + quote(p.Password), "ALTER USER " + name + " REQUIRE " + tls}
	if n > 0 {
		stmts = append(stmts, "REVOKE ALL PRIVILEGES, GRANT OPTION FROM "+name)
	}
	stmts = append(stmts, "GRANT REPLICATION SLAVE, BACKUP_ADMIN ON *.* TO "+name)
	for _, q := range stmts {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("create the rig login %s: %w", name, err)
		}
	}
	return nil
}
