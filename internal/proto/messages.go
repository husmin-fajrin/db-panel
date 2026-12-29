// Package proto defines the messages exchanged between the panel and an agent
// over the WebSocket connection, plus the host description an agent reports.
package proto

import "encoding/json"

// Envelope kinds.
const (
	KindRequest  = "request"
	KindResponse = "response"
	KindEvent    = "event"
)

// Error codes carried in Error.Code.
const (
	CodeUnknownCommand = "unknown_command"
	CodeBadParams      = "bad_params"
	CodeInternal       = "internal"
	CodeOffline        = "offline"
	CodeTimeout        = "timeout"
	// CodeNeedsLocalApproval: the agent refuses until root acts on the server
	// itself; the message says what to run there.
	CodeNeedsLocalApproval = "needs_local_approval"
)

// MaxMessageBytes is the panel's read limit for one WebSocket message
// from an agent (SEC-34): a larger one drops the connection. An agent
// refuses a command answer whose message would be larger (Ruling R95).
const MaxMessageBytes = 1 << 20

// Request asks the peer to run a command.
type Request struct {
	ID     string          `json:"id"`
	Cmd    string          `json:"cmd"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Error describes why a request failed.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Unchanged says that the refused command changed nothing on the server,
	// and that the agent found nothing there the panel has to hear about. A
	// message is cut and censored on its way to a job, so the absence of
	// words in it proves neither. Set for mysql.tlsInstall.
	Unchanged bool `json:"unchanged,omitempty"`
	// AccountNote is set when the command failed for the agent's MySQL
	// account: what it lacks or why it cannot log in, and the remedy. Also
	// at the end of Message.
	AccountNote string `json:"account_note,omitempty"`
}

// Error returns the user-facing message, so a *Error can be returned and
// matched (errors.As) as a Go error.
func (e *Error) Error() string { return e.Message }

// Is reports whether target is a *Error with the same Code, so errors.Is
// matches agent errors by code whatever their message, e.g.
// errors.Is(err, ErrOffline).
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && e != nil && t != nil && e.Code == t.Code
}

// ErrOffline is the error for a command or event that cannot reach the
// other side: no live connection, or the connection dropped mid-call. Match
// it with errors.Is.
var ErrOffline = &Error{Code: CodeOffline, Message: "koneksi agent terputus"}

// Response answers the Request with the same ID.
type Response struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Event is an unsolicited notification, optionally tied to a job.
type Event struct {
	Type    string          `json:"type"`
	JobID   string          `json:"job_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Envelope is the single frame type on the wire. Exactly the field matching
// Kind is expected to be set.
type Envelope struct {
	Kind     string    `json:"kind"`
	Request  *Request  `json:"request,omitempty"`
	Response *Response `json:"response,omitempty"`
	Event    *Event    `json:"event,omitempty"`
}
