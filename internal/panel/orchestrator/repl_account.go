package orchestrator

import (
	"context"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// agentCall sends one agent command to serverID and decodes the answer into
// result: a job's jr.call, or the Runner's directCallInto.
type agentCall func(ctx context.Context, serverID int64, cmd string, params, result any) error

// ensureReplAccount makes the replication account on serverID, a replica
// the panel itself pins (or a promotion candidate that is one). A replica
// that copies only some databases never gets the mysql schema, so the
// account the master's agent logs in with (it reads every listed replica
// before it locks) is not there unless it is made here. The agent makes it
// on that server only: read-only lifted for the statements, no binary log.
// The password goes to the agent and is never logged or returned.
//
// onStatus, when not nil, gets the server's own status as soon as it is read
// (its port, and whether it offers TLS, which the account then requires).
// existed is true when the account was
// already there: the agent never alters an existing account (SEC-42), and
// the caller uses it as it is.
func ensureReplAccount(ctx context.Context, call agentCall, serverID int64, user, password string, onStatus func(proto.MySQLStatus)) (existed bool, err error) {
	var status proto.MySQLStatus
	if err = call(ctx, serverID, "mysql.status", nil, &status); err != nil {
		return false, err
	}
	if onStatus != nil {
		onStatus(status)
	}
	err = call(ctx, serverID, "mysql.createReplUser",
		proto.ReplUserParams{User: user, Password: password, FromHost: "%", RequireSSL: status.TLSAvailable}, nil)
	if err != nil && strings.Contains(err.Error(), accountExistsOnPinnedMaster) {
		return true, nil
	}
	return false, err
}
