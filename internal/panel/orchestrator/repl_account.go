package orchestrator

import (
	"context"
	"errors"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// agentCall sends one agent command to serverID and decodes the answer into
// result: a job's jr.call, or the Runner's directCallInto.
type agentCall func(ctx context.Context, serverID int64, cmd string, params, result any) error

// replStatusError is the failure of the first step of ensureReplAccount, the
// status read: nothing was sent that could have lifted read-only. It wraps the
// agent's error as it came.
type replStatusError struct{ err error }

func (e *replStatusError) Error() string { return e.err.Error() }
func (e *replStatusError) Unwrap() error { return e.err }

// accountNotTried reports whether err stopped ensureReplAccount before it
// asked the agent to make the login.
func accountNotTried(err error) bool {
	var se *replStatusError
	return errors.As(err, &se)
}

// ensureReplAccount makes the check login on serverID, a replica the panel
// itself pins (or a promotion candidate that is one), and reports whether
// password logs in to it. A replica that copies only some databases never
// gets the mysql schema, so the login the master's agent uses (it reads every
// listed replica before it locks) is not there unless it is made here. The
// agent makes it on that server only: read-only lifted for the statement, no
// binary log. The password goes to the agent and is never logged or returned.
//
// onStatus, when not nil, gets the server's own status as soon as it is read
// (its port). A failure of the status read is a *replStatusError
// (accountNotTried). The agent never alters an existing login (SEC-42): a
// refusal for rows of the name on a pinned server answers with the zero
// result (nothing made, and the password does not log in).
func ensureReplAccount(ctx context.Context, call agentCall, serverID int64, password string,
	onStatus func(proto.MySQLStatus)) (res proto.EnsureCheckAccountResult, err error) {
	var status proto.MySQLStatus
	if err = call(ctx, serverID, "mysql.status", nil, &status); err != nil {
		return res, &replStatusError{err}
	}
	if onStatus != nil {
		onStatus(status)
	}
	err = call(ctx, serverID, "mysql.ensureCheckAccount", proto.EnsureCheckAccountParams{Password: password}, &res)
	switch {
	case err == nil:
		return res, nil
	case strings.Contains(err.Error(), accountExistsOnPinnedMaster):
		return proto.EnsureCheckAccountResult{}, nil
	}
	return proto.EnsureCheckAccountResult{}, err
}
