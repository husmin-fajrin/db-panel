package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/panel/auth"
	"github.com/husmin-fajrin/db-panel/internal/panel/hub"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/redact"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Audit target kinds: the entity an action concerns. The target id is the
// server's id for all but session (0).
const (
	auditServer  = "server"
	auditMaster  = "master"
	auditReplica = "replica"
	auditJob     = "job"
	auditSession = "session"
)

// auditOK is the outcome of an action that succeeded.
const auditOK = "ok"

// maxAuditOutcome caps an outcome (an error text) in runes.
const maxAuditOutcome = 500

// Bounds of an audit entry's detail (SEC-44): the log is append-only, so
// one entry may never be large. maxAuditDetail holds server_backup's two
// whole folders (spec 5.1: 1024 bytes each, old and new) even when JSON
// writes each of their bytes as a six-byte escape (\u003c), with room
// for settings_update's old and new values.
const (
	maxAuditDetail = 16 << 10 // bytes of detail_json
	maxAuditString = 128      // runes of each string
	maxAuditList   = 64       // items of each list
	auditCutMark   = "…(dipotong)"
)

// auditFullKeys are detail keys whose string value is never cut: where
// alerts and their links go (SEC-47) and the backup folder the gate judges
// (spec 5.1) must be readable whole. Under such a key, the strings of an
// object (settings_update's {"old": …, "new": …}) are kept whole too.
// Their own validation bounds them (a base URL at maxBaseURL, a chat id at
// 32 characters, a folder at maxBackupFolderLen), inside maxAuditDetail.
var auditFullKeys = map[string]bool{store.SettingPanelBaseURL: true, store.SettingTelegramChatID: true,
	auditBackupDir: true, auditOldBackupDir: true}

// Detail keys of server_backup: the folder after and before the save.
const (
	auditBackupDir    = "backup_dir"
	auditOldBackupDir = "old_backup_dir"
)

// auditKeptKeys are detail keys whose string value is kept even when the
// action did not succeed: the handler checked it against a fixed list
// first (the action and target kind of a confirmation).
// salvage_file is a salvage file name the handler checked against the
// agent's strict pattern before auditing it; result is how "Buka kunci
// promote" ended, one of its fixed codes.
var auditKeptKeys = map[string]bool{"action": true, "target_kind": true, auditSalvageFile: true, "result": true}

// auditSalvageFile is the detail key of a salvage file's name
// (salvage_download, salvage_delete).
const auditSalvageFile = "salvage_file"

// unknownUser stands for a login_failed username that names no account: a
// password typed in the username field must not be kept for ever.
const unknownUser = "(tidak dikenal)"

// audit records an action of the logged-in user in the audit log (SEC-17).
// detail is stored as JSON without any field whose name mentions a
// password, token or secret, each string cut to 128 runes (except the
// values of auditFullKeys), each list to 64
// items, and at most maxAuditDetail (16 KiB) in all; outcome is auditOK or the reason it
// failed. The values of an action that did not succeed (input refused, or
// an action that failed) are never stored: only the field names with the
// length of each string and list (SEC-44). A failed write is logged, never
// shown to the user.
func (a *app) audit(r *http.Request, action, targetKind string, targetID int64, detail any, outcome string) {
	a.auditAs(r, auth.UsernameFrom(r.Context()), action, targetKind, targetID, detail, outcome)
}

// auditAs is audit for a request whose user is not (yet, or any longer)
// in its context: login and logout.
func (a *app) auditAs(r *http.Request, username, action, targetKind string, targetID int64, detail any, outcome string) {
	// The hash joins fields with "\n" (SEC-45): no stored field may hold
	// one. An error text can span lines; usernames should not, but are
	// typed.
	outcome, username = oneLine(outcome), oneLine(username)
	if runes := []rune(outcome); len(runes) > maxAuditOutcome {
		outcome = string(runes[:maxAuditOutcome])
	}
	e := store.AuditEntry{
		TS: a.Now(), Username: username, IP: clientIP(r), Action: action,
		TargetKind: targetKind, TargetID: targetID, DetailJSON: scrubDetail(detail, outcome != auditOK), Outcome: outcome,
	}
	rec, err := a.Store.AddAuditRecord(e)
	if err != nil {
		a.Logger.Error("write audit log", "action", action, "target_kind", targetKind, "target_id", targetID, "err", err)
	}
	// The second copy (SEC-45, SEC-77): the stored fields (already
	// scrubbed), the ts text and the row's hash, to journald. The hash of
	// a typed unknown username stays in the database row only (SEC-78):
	// journald is readable by the adm and systemd-journal groups, and an
	// unsalted short hash of a password typed as a username can be
	// confirmed with a dictionary.
	journal := e
	journal.Username = journalUsername(e.Username)
	store.LogAudit(a.Logger, journal, rec, err)
}

// journalUsername is username as the panel's log (journald) may carry
// it: an unknown username (auditUsername) loses its hash (SEC-78).
func journalUsername(username string) string {
	if strings.HasPrefix(username, unknownUser+" ") {
		return unknownUser
	}
	return username
}

// oneLine replaces line breaks with spaces.
func oneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}

// outcomeOf is the audit outcome of err (outcomeText), a failure an agent
// sent labelled with the name of the server that sent it.
func (a *app) outcomeOf(err error) string { return outcomeText(err, a.serverName) }

// outcomeText is auditOK for nil, else the error's text. An agent's answer
// (a *proto.Error in the chain) may quote MySQL's row data: its quoted
// literals are censored (spec 5.12); the panel's own refusals are kept as
// written. A failure the agent sent (hub.SentByAgent: a *hub.AgentError in
// the chain, whatever its code) is, after the censor, labelled as the
// words of its server (named by name), made one line and cut at
// maxAgentWords (orchestrator.AgentQuoteN), so it never reads as the
// panel's. Rows stored before the label existed keep their outcome: the
// audit hash chain covers it.
func outcomeText(err error, name func(serverID int64) string) string {
	if err == nil {
		return auditOK
	}
	if ae, ok := errors.AsType[*hub.AgentError](err); ok {
		return orchestrator.AgentQuoteN(name(ae.Server), redact.Quotes(err.Error()), maxAgentWords)
	}
	if _, ok := errors.AsType[*proto.Error](err); ok {
		return redact.Quotes(err.Error())
	}
	return err.Error()
}

// logErr is err's text for the panel's log (journald), with the quoted
// literals censored (redact.Quotes): an agent's error may quote MySQL's
// row data. "" for nil.
func logErr(err error) string {
	if err == nil {
		return ""
	}
	return redact.Quotes(err.Error())
}

// outcomeMsg is the audit outcome of a refusal message: auditOK when empty.
func outcomeMsg(msg string) string {
	if msg == "" {
		return auditOK
	}
	return msg
}

// scrubDetail encodes detail as JSON without the fields whose name
// contains "password", "token" or "secret" (any case, at any depth), with
// long strings and lists cut; with lengthsOnly each string and list is
// replaced by its length (<name>_len, <name>_count). Larger than
// maxAuditDetail it is only its size. nil (or anything that cannot be
// encoded) is "{}".
func scrubDetail(detail any, lengthsOnly bool) string {
	if detail == nil {
		return "{}"
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return "{}"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep large ids exact
	var v any
	if err := dec.Decode(&v); err != nil {
		return "{}"
	}
	v = scrub(v)
	if lengthsOnly {
		v = lengths(v)
	} else {
		v = limit(v)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	if len(out) > maxAuditDetail {
		out, _ = json.Marshal(map[string]any{"dipotong": true, "panjang": len(out)})
	}
	return string(out)
}

// limit cuts every string to maxAuditString runes and every list to
// maxAuditList items, marking each cut; a string under one of
// auditFullKeys stays whole, and so do the strings of an object under
// one.
func limit(v any) any {
	switch x := v.(type) {
	case string:
		if r := []rune(x); len(r) > maxAuditString {
			return string(r[:maxAuditString]) + auditCutMark
		}
	case map[string]any:
		for k, val := range x {
			if !auditFullKeys[k] {
				x[k] = limit(val)
				continue
			}
			switch y := val.(type) {
			case string:
			case map[string]any:
				for kk, vv := range y {
					if _, ok := vv.(string); !ok {
						y[kk] = limit(vv)
					}
				}
			default:
				x[k] = limit(val)
			}
		}
	case []any:
		if len(x) > maxAuditList {
			rest := len(x) - maxAuditList
			x = append(x[:maxAuditList:maxAuditList], fmt.Sprintf("…(%d lagi)", rest))
		}
		for i := range x {
			x[i] = limit(x[i])
		}
		return x
	}
	return v
}

// lengths replaces, in a refused or failed action's detail, each string
// by its length in runes (<name>_len) and each list by its count
// (<name>_count); numbers, booleans, the strings of auditKeptKeys and
// auditUnknownCount stay.
func lengths(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return lengths(map[string]any{"detail": v})
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		switch x := val.(type) {
		case string:
			if auditKeptKeys[k] || x == auditUnknownCount {
				out[k] = x
				continue
			}
			out[k+"_len"] = utf8.RuneCountInString(x)
		case []any:
			out[k+"_count"] = len(x)
		case map[string]any:
			out[k] = lengths(x)
		default:
			out[k] = x
		}
	}
	return out
}

func scrub(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if secretKey(k) {
				delete(x, k)
				continue
			}
			x[k] = scrub(val)
		}
	case []any:
		for i := range x {
			x[i] = scrub(x[i])
		}
	}
	return v
}

func secretKey(k string) bool {
	k = strings.ToLower(k)
	return strings.Contains(k, "password") || strings.Contains(k, "token") || strings.Contains(k, "secret")
}

// auditUsername is how a login_failed entry names who tried: the username
// when that account exists, else unknownUser and a short SHA-256 of what
// was typed (repeated attempts with one name still group together).
func auditUsername(typed string, exists bool) string {
	if exists {
		return typed
	}
	sum := sha256.Sum256([]byte(typed))
	return unknownUser + " " + hex.EncodeToString(sum[:4])
}
