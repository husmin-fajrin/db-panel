package orchestrator

// The agent refuses a connection whose server certificate it does not verify
// (P529). Every command a fake agent of this package gets is checked, so the
// whole test run proves that the panel sends only verified credentials: an
// unverified one fails the test that sent it.

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// unverifiedSent says what is unverified in the params of cmd, or "".
func unverifiedSent(cmd string, params any) string {
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Sprintf("params do not marshal: %v", err)
	}
	// check notes one credential: the flag and the CA path it names.
	var bad []string
	check := func(what string, verify bool, ca string) {
		if !verify {
			bad = append(bad, what+" is not to be verified")
		}
		if ca == "" {
			bad = append(bad, what+" has no CA path")
		}
	}
	cred := func(what string, c proto.PeerCred) { check(what, c.Verify, c.SSLCA) }
	read := func(v any) {
		if err := json.Unmarshal(raw, v); err != nil {
			bad = append(bad, fmt.Sprintf("params do not parse: %v", err))
		}
	}
	switch cmd {
	case "mysql.configureReplication":
		var p proto.ReplicationSourceParams
		read(&p)
		check("source", p.VerifyServerCert, p.SSLCA)
	case "mysql.dumpFrom", "mysql.cloneFrom":
		var p proto.SnapshotParams
		read(&p)
		check("source", p.VerifyIdentity, p.SSLCA)
	case "mysql.repoint":
		var p proto.RepointParams
		read(&p)
		cred("new_master", p.NewMaster)
		if !p.Verify {
			bad = append(bad, "the channel is not to be verified")
		}
	case "mysql.lockForPromote":
		var p proto.LockForPromoteParams
		read(&p)
		cred("candidate", p.Candidate)
	case "mysql.unlockPromote":
		var p proto.UnlockPromoteParams
		read(&p)
		cred("candidate", p.Candidate)
	case "mysql.promote":
		var p proto.PromoteParams
		read(&p)
		cred("old_source", p.OldSource)
	case "mysql.quarantine":
		var p proto.QuarantineParams
		read(&p)
		cred("new_master", p.NewMaster)
	case "mysql.leftover":
		var p proto.LeftoverParams
		read(&p)
		cred("new_master", p.NewMaster)
	case "mysql.startReplica":
		var p proto.StartReplicaParams
		read(&p)
		if p.Source != nil {
			cred("source", *p.Source)
		}
	case "mysql.testSourceLogin":
		// Its CA travels in ca_pem.
		var p proto.TestSourceLoginParams
		read(&p)
		if p.CAPEM == "" {
			bad = append(bad, "ca_pem is empty")
		}
	}
	return strings.Join(bad, ", ")
}

// sentByOldTLSRevert reports whether the command being sent is the one
// unverified credential the panel still has: revertUnverified of the job
// "Wajibkan pemeriksaan sertifikat TLS" points a replica back at its master
// without verification, which the agent now refuses. Task 18 of plan 5c
// removes that job; this exemption goes with it.
func sentByOldTLSRevert(cmd string) bool {
	if cmd != "mysql.configureReplication" {
		return false
	}
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, ".revertUnverified") {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestPanelSendsOnlyVerifiedCredentials(t *testing.T) {
	ok := proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "u", Password: "p", Verify: true, SSLCA: "/ca.pem"}
	off, noCA := ok, ok
	off.Verify, noCA.SSLCA = false, ""
	source := func(verify bool, ca string) any {
		return proto.ReplicationSourceParams{SSL: true, VerifyServerCert: verify, SSLCA: ca}
	}
	snapshot := func(verify bool, ca string) any {
		return proto.SnapshotParams{SSL: true, VerifyIdentity: verify, SSLCA: ca}
	}
	cred := map[string]func(c proto.PeerCred) any{
		"mysql.lockForPromote": func(c proto.PeerCred) any { return proto.LockForPromoteParams{Candidate: c} },
		"mysql.unlockPromote":  func(c proto.PeerCred) any { return proto.UnlockPromoteParams{Candidate: c} },
		"mysql.promote":        func(c proto.PeerCred) any { return proto.PromoteParams{OldSource: c} },
		"mysql.quarantine":     func(c proto.PeerCred) any { return proto.QuarantineParams{NewMaster: c} },
		"mysql.leftover":       func(c proto.PeerCred) any { return proto.LeftoverParams{NewMaster: c} },
		"mysql.startReplica":   func(c proto.PeerCred) any { return proto.StartReplicaParams{Source: &c} },
		"mysql.repoint":        func(c proto.PeerCred) any { return proto.RepointParams{NewMaster: c, Verify: true} },
	}
	verified := []struct {
		cmd    string
		params any
	}{
		{"mysql.configureReplication", source(true, "/ca.pem")},
		{"mysql.dumpFrom", snapshot(true, "/ca.pem")},
		{"mysql.cloneFrom", snapshot(true, "/ca.pem")},
		{"mysql.testSourceLogin", proto.TestSourceLoginParams{Source: off, CAPEM: "pem"}},
		{"mysql.startReplica", nil},
	}
	unverified := []struct {
		cmd    string
		params any
	}{
		{"mysql.configureReplication", source(false, "/ca.pem")},
		{"mysql.configureReplication", source(true, "")},
		{"mysql.dumpFrom", snapshot(false, "/ca.pem")},
		{"mysql.cloneFrom", snapshot(true, "")},
		{"mysql.repoint", proto.RepointParams{NewMaster: ok}},
		{"mysql.testSourceLogin", proto.TestSourceLoginParams{Source: ok}},
	}
	for cmd, params := range cred {
		verified = append(verified, struct {
			cmd    string
			params any
		}{cmd, params(ok)})
		for _, c := range []proto.PeerCred{off, noCA} {
			unverified = append(unverified, struct {
				cmd    string
				params any
			}{cmd, params(c)})
		}
	}
	for _, c := range verified {
		if got := unverifiedSent(c.cmd, c.params); got != "" {
			t.Errorf("%s %+v: %s, want it accepted", c.cmd, c.params, got)
		}
	}
	for _, c := range unverified {
		if unverifiedSent(c.cmd, c.params) == "" {
			t.Errorf("%s %+v was accepted", c.cmd, c.params)
		}
	}
}
