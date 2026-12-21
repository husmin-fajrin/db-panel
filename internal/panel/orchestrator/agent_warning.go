package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
)

// The agent's OK answers of eight commands may carry a warning (P431: the
// agent locked the server read-only itself before the command; P433: MySQL
// came up writable after a restart and was locked again). The five load
// commands are mysql.configureReplication, mysql.startReplica,
// mysql.startUntil and the job results of mysql.dumpFrom and
// mysql.cloneFrom; the release rule adds mysql.resetReplica,
// mysql.releaseRole and mysql.restart. The panel shows the warning where the
// command's flow shows its result, labelled as the agent's words (spec 5.6);
// it sends no command and takes no step for it (R240).

// warningCommands are the commands (named without the "mysql." prefix) whose OK answer is read for a warning
// here; the two snapshot jobs deliver theirs in the job's result
// (jobRun.copySnapshot).
var warningCommands = map[string]bool{
	"configureReplication": true,
	"startReplica":         true,
	"startUntil":           true,
	"resetReplica":         true,
	"releaseRole":          true,
	"restart":              true,
}

// warnTap is the result a call decodes into: it keeps the answer's warning
// and decodes the whole answer into into, when set, as the caller wanted.
// It lets a caller that ignores the answer (nil result) still see the
// warning.
type warnTap struct {
	into    any
	warning string
}

func (t *warnTap) UnmarshalJSON(b []byte) error {
	var w struct {
		Warning string `json:"warning"`
	}
	if json.Unmarshal(b, &w) == nil {
		t.warning = w.Warning
	}
	if t.into == nil {
		return nil
	}
	return json.Unmarshal(b, t.into)
}

// tapResult is result for a call of cmd: itself, or for a command that may
// carry a warning a tap around it.
func tapResult(cmd string, result any) (any, *warnTap) {
	if !warningCommands[strings.TrimPrefix(cmd, "mysql.")] {
		return result, nil
	}
	t := &warnTap{into: result}
	return t, t
}

// callWarn is Hub.Call that also returns the warning of the agent's OK
// answer ("" when there is none, or the call failed).
func (r *Runner) callWarn(ctx context.Context, serverID int64, cmd string, params, result any) (string, error) {
	res, tap := tapResult(cmd, result)
	err := r.d.Hub.Call(ctx, serverID, cmd, params, res)
	if err != nil || tap == nil {
		return "", err
	}
	return tap.warning, nil
}

// logAgentWarning writes an agent's warning to the job log, labelled with
// its server (P431, P433). An empty warning writes nothing.
func (jr *jobRun) logAgentWarning(serverID int64, warning string) {
	if warning == "" {
		return
	}
	jr.logf("warn", "%s", AgentQuoteN(jr.serverName(serverID), warning, maxLogLine))
}

// hubCall is a job's Hub.Call (for the places that do not go through
// callWithin: best-effort and cleanup calls) that writes the agent's
// warning to the job log.
func (jr *jobRun) hubCall(ctx context.Context, serverID int64, cmd string, params, result any) error {
	warning, err := jr.r.callWarn(ctx, serverID, cmd, params, result)
	if err == nil {
		jr.logAgentWarning(serverID, warning)
	}
	return err
}

// controlWarnKeep is how long a control's warning waits for the page it
// returns to.
const controlWarnKeep = 10 * time.Minute

// controlWarning is what a control with no job keeps for its page.
type controlWarning struct {
	texts []string
	at    time.Time
}

// controlWarnings is the warnings of the controls that run no job, by
// server. A server has at most the warnings of its last control; the entry
// goes when its page takes it.
type controlWarnings struct {
	mu sync.Mutex
	by map[int64]controlWarning
}

// noteControlWarning keeps warning, labelled, to show on the page of
// serverID that its control returns to (Start replika, Lepas replika).
func (r *Runner) noteControlWarning(serverID int64, warning string) {
	if warning == "" {
		return
	}
	// Censored like the job log is: quoted literals of MySQL texts go.
	text := redact.Quotes(AgentQuoteN(r.nameOf(serverID), warning, maxLogLine))
	r.log.Warn("agent warned after a control", "server_id", serverID)
	r.keepControlWarning(serverID, text)
}

// notePanelControlWarning keeps a sentence of the panel's own (no agent
// label) for the page of serverID that its control returns to.
func (r *Runner) notePanelControlWarning(serverID int64, text string) {
	r.keepControlWarning(serverID, text)
}

func (r *Runner) keepControlWarning(serverID int64, text string) {
	c := &r.ctlWarn
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[int64]controlWarning{}
	}
	w := c.by[serverID]
	if r.now().Sub(w.at) > controlWarnKeep {
		w = controlWarning{}
	}
	w.texts = append(w.texts, text)
	w.at = r.now()
	c.by[serverID] = w
}

// TakeControlWarning is the warning a control of serverID kept, once: the
// page the control returns to shows it and it is gone. "" when there is
// none or it is older than controlWarnKeep.
func (r *Runner) TakeControlWarning(serverID int64) string {
	c := &r.ctlWarn
	c.mu.Lock()
	defer c.mu.Unlock()
	w, ok := c.by[serverID]
	delete(c.by, serverID)
	if !ok || r.now().Sub(w.at) > controlWarnKeep {
		return ""
	}
	return strings.Join(w.texts, " ")
}

// directCallWarn is directCallInto that keeps the agent's warning for the
// page of the control (noteControlWarning).
func (r *Runner) directCallWarn(ctx context.Context, serverID int64, cmd string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	warning, err := r.callWarn(ctx, serverID, cmd, params, result)
	if err == nil {
		r.noteControlWarning(serverID, warning)
	}
	return err
}
