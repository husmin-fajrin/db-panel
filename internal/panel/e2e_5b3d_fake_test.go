package panel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// startFakeCandidate starts a second mysqld F that reports the server_uuid of
// real (its datadir's auto.cnf is written before its first normal start), with
// the replication account of the master copied onto it (SHOW CREATE USER and
// SHOW GRANTS of M, replayed) and both read-only flags ON, so that M's agent
// reads it as it would read real. F has no agent and never replicates: it is
// only a server that answers the master's agent and that the test's sessions
// stand for (a client of M).
func (e *e2ePromoteTopology) startFakeCandidate(t *testing.T, real *e2eNode) *e2eNode {
	t.Helper()
	var u string
	if err := real.db.QueryRow("SELECT @@server_uuid").Scan(&u); err != nil {
		t.Fatal(err)
	}
	inst := testmysql.Start(t, testmysql.Options{ServerUUID: u, BindHostIP: true})
	f := &e2eNode{name: "fake-f", host: testmysql.HostIP(t), inst: inst, db: openInstance(t, inst)}
	if got := uuidOf(t, f.db); got != uuidOf(t, real.db) {
		t.Fatalf("fake candidate server_uuid %s, want that of %s: %s", got, real.name, uuidOf(t, real.db))
	}
	topo, err := e.p.Store.GetTopologyByMaster(e.master.srv())
	if err != nil {
		t.Fatal(err)
	}
	acct := "'" + topo.ReplUser + "'@'%'"
	var create string
	if err := e.master.db.QueryRow("SHOW CREATE USER " + acct).Scan(&create); err != nil {
		t.Fatal(err)
	}
	stmts := []string{create}
	rows, err := e.master.db.Query("SHOW GRANTS FOR " + acct)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			t.Fatal(err)
		}
		stmts = append(stmts, g)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	execSQL(t, f.db, stmts...)
	// The master's agent verifies every server it logs in to. A panel that
	// is hostile holds the CA, so F gets a certificate of its own.
	e.certifyServer(t, f)
	execSQL(t, f.db, "SET GLOBAL super_read_only = ON", "SET GLOBAL read_only = ON")
	return f
}

// certifyServer makes n's MySQL serve a certificate for n's address signed by
// the panel's MySQL CA, without an agent on n.
func (e *e2ePromoteTopology) certifyServer(t *testing.T, n *e2eNode) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: n.name}}, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _, _, err := e.p.MySQLCA.IssueMySQLCert(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}), 999, []string{n.host})
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var datadir string
	if err := n.db.QueryRow("SELECT @@datadir").Scan(&datadir); err != nil {
		t.Fatal(err)
	}
	// mysqld may run as another user than the test: the files go where it
	// reads, owned like its data directory.
	owner, err := os.Stat(datadir)
	if err != nil {
		t.Fatal(err)
	}
	st := owner.Sys().(*syscall.Stat_t)
	paths := map[string][]byte{
		"ssl_ca":   e.p.MySQLCA.CAPEM(),
		"ssl_cert": cert,
		"ssl_key":  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}),
	}
	for name, content := range paths {
		path := filepath.Join(datadir, "e2e-"+name+".pem")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, int(st.Uid), int(st.Gid)); err != nil {
			t.Fatal(err)
		}
		execSQL(t, n.db, "SET GLOBAL "+name+" = '"+path+"'")
	}
	execSQL(t, n.db, "ALTER INSTANCE RELOAD TLS")
}

// wantLeaseOutOfReach is the real-MySQL evidence that the replication account
// can neither give up nor kill the lease session of the lock: RELEASE_LOCK of
// the lease name answers 0 (the lock is held by another session), KILL of its
// connection fails with 1095 (not the owner of the thread), and the lease is
// still held by the same connection afterwards.
func (e *e2ePromoteTopology) wantLeaseOutOfReach(t *testing.T, nonce string) {
	t.Helper()
	m := e.master
	id := leaseHolder(t, m, nonce)
	if id == 0 {
		t.Fatal("the lease is not held after the lock")
	}
	ctx := context.Background()
	conn, err := e.replDB(t, m).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var released sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", "dbp-sewa-"+nonce).Scan(&released); err != nil {
		t.Fatal(err)
	}
	if !released.Valid || released.Int64 != 0 {
		t.Errorf("RELEASE_LOCK(lease) as dbpanel_cek = %+v, want 0 (held by another session)", released)
	}
	for _, q := range []string{fmt.Sprintf("KILL %d", id), fmt.Sprintf("KILL QUERY %d", id), fmt.Sprintf("KILL CONNECTION %d", id)} {
		_, err := conn.ExecContext(ctx, q)
		var me *gomysql.MySQLError
		if !errors.As(err, &me) || me.Number != 1095 {
			t.Errorf("%s as dbpanel_cek = %v, want error 1095 (You are not owner of thread)", q, err)
		}
	}
	if got := leaseHolder(t, m, nonce); got != id {
		t.Errorf("the lease is held by connection %d after the attempts, want %d (still held)", got, id)
	}
	var free int
	if err := m.db.QueryRow("SELECT IS_FREE_LOCK(?)", "dbp-sewa-"+nonce).Scan(&free); err != nil || free != 0 {
		t.Errorf("IS_FREE_LOCK(lease) = %d, %v after the attempts; want 0", free, err)
	}
}

// wantFakeRefused sends mysql.unlockPromote for the fake candidate, as a
// hostile panel does with a server that reads like the candidate, and requires
// P400 for the real candidate's server_uuid; M stays locked.
func (e *e2ePromoteTopology) wantFakeRefused(t *testing.T, f *e2eNode, when string) {
	t.Helper()
	m := e.master
	got := e.callAgent(t, m, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: e.peerOf(t, f)})
	var uuid string
	if err := f.db.QueryRow("SELECT @@server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, text5b3dP400Head+uuid+" (") {
		t.Fatalf("unlockPromote for the fake candidate %s answered %q, want P400 for %s", when, got, uuid)
	}
	for _, v := range []string{"super_read_only", "read_only"} {
		if got := globalVar(t, m.db, v); got != "ON" {
			t.Fatalf("%s on M after the refused unlockPromote %s = %s, want ON", v, when, got)
		}
	}
}

// wantGuardKeepsLocked waits for the end of the lock and a while more: the
// deadline guard of M's agent must not open M.
func (e *e2ePromoteTopology) wantGuardKeepsLocked(t *testing.T, deadline time.Time) {
	t.Helper()
	m := e.master
	if wait := time.Until(deadline) + 20*time.Second; wait > 0 {
		time.Sleep(wait)
	}
	holdFor(t, 10*time.Second, "M stays locked past the lock's end", func() bool {
		return globalVar(t, m.db, "super_read_only") == "ON" && globalVar(t, m.db, "read_only") == "ON"
	})
	if !claimedLockOf(t, m).Claimed {
		t.Error("the lock of M is no longer Claimed after its end")
	}
}

// TestE2EFakeCandidateCannotReopenMaster (spec 6.4, R274): a second mysqld F
// carries the server_uuid of the real candidate B and answers M's agent as B
// would (read-only, replication account). M is locked for F, so its lock names
// B's server_uuid. F is only a client of M: it never replicates beside B.
//
//   - Real B promotes: B claims M, M releases its lease, B opens. Afterwards
//     mysql.unlockPromote for F and the deadline guard are refused (P400): M
//     stays read-only, only B is writable.
//   - F's session holds the claim itself: M's lock turns Claimed, unlockPromote
//     for F and the deadline guard are refused (P400), nothing opens, and the
//     real B cannot promote under that claim.
//   - In both, before any claim: dbpanel_cek cannot RELEASE_LOCK or KILL the
//     lease session (real MySQL), the lease stays held.
func TestE2EFakeCandidateCannotReopenMaster(t *testing.T) {
	skipWithoutE2E(t)
	const lockSec = 60
	t.Run("real candidate promotes first", func(t *testing.T) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		e.waitReplicasSeen(t)
		f := e.startFakeCandidate(t, ra)
		e.lockForPromoteSec(t, f, lockSec)
		l := claimedLockOf(t, m)
		if l.Claimed || l.ClaimRule != 1 {
			t.Fatalf("lock after lockForPromote: %+v, want unclaimed with ClaimRule 1", l)
		}
		e.wantLeaseOutOfReach(t, l.Nonce)

		state, errText := e.directPromoteNoDeadline(t, ra, m)
		if state != "succeeded" {
			t.Fatalf("the real candidate's promote ended %s: %s", state, errText)
		}
		e.wantOneWritable(t, ra.name)
		for _, v := range []string{"super_read_only", "read_only"} {
			if got := globalVar(t, m.db, v); got != "ON" {
				t.Fatalf("%s on M after B took over = %s, want ON", v, got)
			}
		}
		if !claimedLockOf(t, m).Claimed {
			t.Error("the lock of M is not Claimed after B's claim")
		}
		e.wantFakeRefused(t, f, "after B opened")
		e.wantOneWritable(t, ra.name)
		e.wantGuardKeepsLocked(t, l.Deadline)
		e.wantFakeRefused(t, f, "after the lock's end")
		e.wantOneWritable(t, ra.name)
		if ro, sro := flagsOf(t, f.db); ro != "ON" || sro != "ON" {
			t.Errorf("F reads %s, %s at the end; want ON, ON", ro, sro)
		}
	})
	t.Run("F holds the claim itself", func(t *testing.T) {
		e := startE2EPromoteTopology(t)
		m, ra := e.master, e.ra
		e.waitReplicasSeen(t)
		f := e.startFakeCandidate(t, ra)
		e.lockForPromoteSec(t, f, lockSec)
		l := claimedLockOf(t, m)
		e.wantLeaseOutOfReach(t, l.Nonce)

		ctx := context.Background()
		claimer, err := e.replDB(t, m).Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { claimer.Close() })
		var got sql.NullInt64
		if err := claimer.QueryRowContext(ctx, "SELECT GET_LOCK('dbpanel_promote_claim', 0)").Scan(&got); err != nil || !got.Valid || got.Int64 != 1 {
			t.Fatalf("F's session could not take the claim: %+v, %v", got, err)
		}
		var claimerID uint64
		if err := claimer.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&claimerID); err != nil {
			t.Fatal(err)
		}
		waitForWithin(t, 30*time.Second, "the lock of M to be Claimed by F's session", func() bool { return claimedLockOf(t, m).Claimed })
		if holder := claimedLockOf(t, m).ClaimHolder; !strings.HasPrefix(holder, fmt.Sprint(claimerID)+" ") {
			t.Errorf("claim holder on record = %q, want connection %d", holder, claimerID)
		}
		e.wantFakeRefused(t, f, "while F holds the claim")
		if got := e.writableServers(t); len(got) != 0 {
			t.Fatalf("writable servers = %q while F holds the claim, want none", got)
		}
		// The real candidate cannot take the claim away from F.
		if state, errText := e.directPromoteNoDeadline(t, ra, m); state == "succeeded" {
			t.Fatalf("the real candidate promoted while F holds the claim: %s", errText)
		}
		if got := e.writableServers(t); len(got) != 0 {
			t.Fatalf("writable servers = %q after B's refused promote, want none", got)
		}
		e.wantGuardKeepsLocked(t, l.Deadline)
		e.wantFakeRefused(t, f, "after the lock's end with the claim held")
		// F lets the claim go: M still never opens itself.
		if _, err := claimer.ExecContext(ctx, "DO RELEASE_LOCK('dbpanel_promote_claim')"); err != nil {
			t.Fatal(err)
		}
		holdFor(t, 25*time.Second, "M stays locked after F released the claim", func() bool {
			return globalVar(t, m.db, "super_read_only") == "ON" && globalVar(t, m.db, "read_only") == "ON"
		})
		e.wantFakeRefused(t, f, "after F released the claim")
		if got := e.writableServers(t); len(got) != 0 {
			t.Fatalf("writable servers = %q at the end, want none", got)
		}
	})
}
