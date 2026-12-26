package mysql_test

// The agent refuses a connection whose server certificate is not verified.
// The rigs send their requests through verified, so that a test says only
// what it is about; a request that must stay unverified is dispatched
// without it (verify_refusal_test.go).

import (
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// verified is params asking for the server it logs in to to be verified
// against the test processes' panel CA, stored on the agent of h; a test
// server it names serves a certificate of that CA from now on. Params that
// say anything about verification, or name no server, are left as they are.
func verified(t testing.TB, h mysql.Host, params any) any {
	t.Helper()
	// caFor is "" when the layout has nowhere to keep a CA file.
	caFor := func(host string, port int) string {
		if h == nil {
			// The agent refuses for want of a host before it reads the CA.
			return "/etc/dbpanel/test-ca.pem"
		}
		l := h.Layout()
		if inst := testmysql.ByPort(port); inst != nil {
			testmysql.WithPanelCert(t, inst, host)
		}
		return testmysql.PanelCAFile(t, l)
	}
	cred := func(c *proto.PeerCred) bool {
		if c.Verify || c.SSLCA != "" || c.Host == "" {
			return false
		}
		if ca := caFor(c.Host, c.Port); ca != "" {
			c.Verify, c.SSLCA = true, ca
			return true
		}
		return false
	}
	switch p := params.(type) {
	case proto.LockForPromoteParams:
		cred(&p.Candidate)
		return p
	case proto.UnlockPromoteParams:
		cred(&p.Candidate)
		return p
	case proto.PromoteParams:
		cred(&p.OldSource)
		return p
	case proto.QuarantineParams:
		cred(&p.NewMaster)
		return p
	case proto.LeftoverParams:
		cred(&p.NewMaster)
		return p
	case proto.RepointParams:
		if !p.Verify && cred(&p.NewMaster) {
			p.Verify = true
			if p.CAPEM == "" {
				p.CAPEM = string(testmysql.PanelCAPEM(t))
			}
		}
		return p
	case proto.StartReplicaParams:
		if p.Source != nil {
			c := *p.Source
			cred(&c)
			p.Source = &c
		}
		return p
	case proto.SnapshotParams:
		if !p.VerifyIdentity && p.SSLCA == "" && p.Host != "" {
			if ca := caFor(p.Host, p.Port); ca != "" {
				p.SSL, p.VerifyIdentity, p.SSLCA = true, true, ca
			}
		}
		return p
	case proto.ReplicationSourceParams:
		if !p.VerifyServerCert && p.SSLCA == "" && p.Host != "" {
			if ca := caFor(p.Host, p.Port); ca != "" {
				p.SSL, p.VerifyServerCert, p.SSLCA = true, true, ca
			}
		}
		return p
	}
	return params
}

// vc is c asking for verification, for the agent of h, as verified makes
// it: for a test that reads with the account itself.
func vc(t testing.TB, h mysql.Host, c proto.PeerCred) proto.PeerCred {
	t.Helper()
	return verified(t, h, proto.LockForPromoteParams{Candidate: c}).(proto.LockForPromoteParams).Candidate
}
