package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// auditApprovedList records in detail the database list a confirmation
// dialog showed and the operator approved (R-125): how many databases it
// showed, how many were approved, and the SHA-256 of the approved names,
// sorted and joined by newlines. The hash covers the whole list: the audit
// itself cuts a list at maxAuditList items.
func auditApprovedList(detail map[string]any, shown int, approved []string) {
	names := slices.Clone(approved)
	slices.Sort(names)
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	detail["shown_databases"] = shown
	detail["approved_count"] = len(names)
	detail["approved_sha256"] = hex.EncodeToString(sum[:])
}

// auditJobAck records in detail what the dialog of Setujui or Ulangi (name)
// of job showed and the operator acknowledged, as ack carries it.
func auditJobAck(detail map[string]any, job store.Job, name string, ack orchestrator.JobAck) {
	params := paramsOf(job)
	if params.RebuildOldMaster {
		detail["accept_connections"] = ack.AcceptConnections
	}
	var list []string
	switch {
	case name == ActJobRetry:
		list = params.WipeList
		if len(list) > 0 {
			detail["wipe_only"] = ack.WipeOnly
		}
	case params.WaitReason == orchestrator.WaitWipe:
		list = params.WaitList
	case params.WaitReason == orchestrator.WaitAddExisting:
		list = params.AddExisting
	}
	if len(list) > 0 {
		auditApprovedList(detail, len(list), list)
	}
}

// auditShownOwnCount records in detail how many transactions only the
// master had, as a promote job's button showed them (own_count, posted with
// its form); nothing when the form carried no number.
func auditShownOwnCount(detail map[string]any, r *http.Request) {
	if n, err := strconv.Atoi(r.PostFormValue("own_count")); err == nil {
		detail["shown_own_count"] = n
	}
}
