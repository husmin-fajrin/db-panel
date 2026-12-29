// Package commands holds the fixed set of commands an agent accepts from the
// panel. Each command is a Go handler registered under a name; the agent never
// executes command strings sent over the wire.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Handler runs one command. params is the raw request params (possibly empty).
// A returned *ParamError becomes a bad_params response; any other error
// becomes an internal error. Handlers must honour ctx: it is cancelled when
// the request times out or the agent's connection to the panel ends, and the
// agent does not wait for a handler that keeps running after that.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// ParamError reports invalid command parameters. Msg is shown to the user.
type ParamError struct{ Msg string }

func (e *ParamError) Error() string { return e.Msg }

// LocalActionError refuses a command until root acts on the server itself;
// Dispatch answers it with proto.CodeNeedsLocalApproval and Msg. Checked
// before ParamError.
type LocalActionError struct{ Msg string }

func (e *LocalActionError) Error() string { return e.Msg }

// UnchangedError is a failure after which the command has changed nothing and
// nothing needs telling: Dispatch answers it as Err with proto.Error.Unchanged
// set.
type UnchangedError struct{ Err error }

func (e *UnchangedError) Error() string { return e.Err.Error() }
func (e *UnchangedError) Unwrap() error { return e.Err }

// Gate is asked before the handler of every registered command (after the
// local policy); a non-nil error is the command's answer.
type Gate func(ctx context.Context, cmd string) error

// ErrDenied is the answer to a command the local policy disables.
const ErrDenied = "perintah dinonaktifkan oleh kebijakan lokal server ini"

// Registry maps command names to handlers.
type Registry struct {
	mu       sync.RWMutex
	handlers map[string]Handler
	denied   map[string]bool // disabled by the host's local policy
	gate     Gate            // asked before every handler; nil: none
	logger   *slog.Logger    // one line per command; nil: none
	tracked  map[string]tracker
}

// tracker is what Track was given for one command.
type tracker struct {
	read     func()
	answered func(ok bool)
}

// Track makes NoteRead(cmd) call read and NoteAnswered(cmd, ok) call
// answered(ok), so the command's owner can count the requests for cmd that
// have been read and not yet answered. The agent's session notes every
// request it reads, once each way. Track is called while the commands are
// registered, before any request is read: a request read before it would
// be answered without having been counted. It panics if cmd is tracked
// already.
func (r *Registry) Track(cmd string, read func(), answered func(ok bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.tracked[cmd]; dup {
		panic("commands: duplicate tracking of " + cmd)
	}
	if r.tracked == nil {
		r.tracked = make(map[string]tracker)
	}
	r.tracked[cmd] = tracker{read: read, answered: answered}
}

// NoteRead is called by the session's read loop for every request it
// reads, before it reads the next one and before the request is
// dispatched.
func (r *Registry) NoteRead(cmd string) {
	r.mu.RLock()
	t, ok := r.tracked[cmd]
	r.mu.RUnlock()
	if ok {
		t.read()
	}
}

// NoteAnswered is called once for every request NoteRead was called for,
// by the request's goroutine after Dispatch returned; ok is the answer's
// OK.
func (r *Registry) NoteAnswered(cmd string, ok bool) {
	r.mu.RLock()
	t, found := r.tracked[cmd]
	r.mu.RUnlock()
	if found {
		t.answered(ok)
	}
}

// SetGate makes Dispatch ask g before running a registered command's
// handler, after the local policy; an error from g is answered like a
// handler's and the handler does not run.
func (r *Registry) SetGate(g Gate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gate = g
}

// Deny disables names: Dispatch answers them with ErrDenied without running
// their handler. The host's local policy (agent-policy.yaml) sets it.
func (r *Registry) Deny(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.denied == nil {
		r.denied = make(map[string]bool)
	}
	for _, n := range names {
		r.denied[n] = true
	}
}

// SetLogger makes Dispatch log every command it receives: its name, its
// params with password and token fields replaced by "***", the outcome and
// how long it took.
func (r *Registry) SetLogger(l *slog.Logger) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logger = l
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{handlers: make(map[string]Handler)}
}

// Register adds a handler. It panics if name is already registered.
func (r *Registry) Register(name string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.handlers[name]; dup {
		panic("commands: duplicate registration of " + name)
	}
	r.handlers[name] = h
}

// Names returns the registered command names in sorted order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.handlers))
	for n := range r.handlers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Dispatch runs the handler for req.Cmd synchronously and builds the response.
// Handler panics are recovered and reported as internal errors.
func (r *Registry) Dispatch(ctx context.Context, req proto.Request) (resp proto.Response) {
	r.mu.RLock()
	h, ok := r.handlers[req.Cmd]
	denied := r.denied[req.Cmd]
	gate := r.gate
	logger := r.logger
	r.mu.RUnlock()
	if logger != nil {
		start := time.Now()
		defer func() { logCommand(logger, req, resp, time.Since(start)) }()
	}
	if !ok {
		return proto.ErrorResponse(req.ID, proto.CodeUnknownCommand, "perintah tidak dikenal: "+Cut(req.Cmd))
	}
	if denied {
		return unchanged(proto.ErrorResponse(req.ID, proto.CodeBadParams, ErrDenied))
	}

	defer func() {
		if p := recover(); p != nil {
			resp = proto.ErrorResponse(req.ID, proto.CodeInternal, fmt.Sprintf("panic: %v", p))
		}
	}()
	ctx = context.WithValue(ctx, requestIDKey{}, req.ID)

	if gate != nil {
		if err := gate(ctx, req.Cmd); err != nil {
			return unchanged(errorResponse(req.ID, err))
		}
	}
	result, err := h(ctx, req.Params)
	if err != nil {
		var ue *UnchangedError
		if errors.As(err, &ue) {
			return unchanged(errorResponse(req.ID, err))
		}
		return errorResponse(req.ID, err)
	}
	out, err := proto.NewResponse(req.ID, result)
	if err != nil {
		return proto.ErrorResponse(req.ID, proto.CodeInternal, err.Error())
	}
	return out
}

// requestIDKey carries the ID of the request a handler runs for.
type requestIDKey struct{}

// RequestID is the ID of the request whose handler (or gate) runs with
// ctx, "" outside Dispatch. A handler whose answer may be large measures
// its response message with it (proto.MaxMessageBytes).
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// errorResponse answers a handler's or the gate's error: a LocalActionError
// with needs_local_approval, a ParamError with bad_params, anything else
// as an internal error.
func errorResponse(id string, err error) proto.Response {
	resp := errorKind(id, err)
	// An account failure also carries its report by itself, for the panel.
	var an interface{ AccountNote() string }
	if errors.As(err, &an) {
		resp.Error.AccountNote = an.AccountNote()
	}
	return resp
}

// errorKind is errorResponse's answer by the error's type.
func errorKind(id string, err error) proto.Response {
	var lae *LocalActionError
	if errors.As(err, &lae) {
		return proto.ErrorResponse(id, proto.CodeNeedsLocalApproval, lae.Msg)
	}
	var pe *ParamError
	if errors.As(err, &pe) {
		return proto.ErrorResponse(id, proto.CodeBadParams, pe.Msg)
	}
	return proto.ErrorResponse(id, proto.CodeInternal, err.Error())
}

// unchanged marks resp, a refusal, as of a command that changed nothing.
func unchanged(resp proto.Response) proto.Response {
	if resp.Error != nil {
		resp.Error.Unchanged = true
	}
	return resp
}

// pollCommands are read-only commands the panel polls while it waits;
// they are logged at debug level so the log keeps the commands that act.
var pollCommands = map[string]bool{"job.status": true}

// maxLoggedParams bounds the params text in one log line.
const maxLoggedParams = 1024

// maxWord bounds a command name or a request id in a log line or an answer.
const maxWord = 64

// Cut is s, a word of the panel's (a command name, a request id), no longer
// than maxWord: a request of the message limit's size must not fill the
// journal, which holds root's approval records.
func Cut(s string) string {
	if len(s) <= maxWord {
		return s
	}
	return strings.ToValidUTF8(s[:maxWord], "") + "..."
}

// logCommand writes the line SetLogger promises.
func logCommand(l *slog.Logger, req proto.Request, resp proto.Response, took time.Duration) {
	outcome := "ok"
	if !resp.OK && resp.Error != nil {
		outcome = "error " + resp.Error.Code + ": " + resp.Error.Message
	}
	level := slog.LevelInfo
	if pollCommands[req.Cmd] {
		level = slog.LevelDebug
	}
	l.Log(context.Background(), level, "command", "cmd", Cut(req.Cmd), "params", RedactParams(req.Params),
		"outcome", outcome, "took_ms", took.Milliseconds())
}

// RedactParams renders raw command params for a log: every value whose key
// names a password, secret or token becomes "***", at any depth. Params
// that are not JSON are not shown.
func RedactParams(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "(tidak terbaca)"
	}
	b, err := json.Marshal(redact(v))
	if err != nil {
		return "(tidak terbaca)"
	}
	if len(b) > maxLoggedParams {
		return string(b[:maxLoggedParams]) + "..."
	}
	return string(b)
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "password") || strings.Contains(lk, "secret") || strings.Contains(lk, "token") {
				t[k] = "***"
				continue
			}
			t[k] = redact(x)
		}
	case []any:
		for i, x := range t {
			t[i] = redact(x)
		}
	}
	return v
}
