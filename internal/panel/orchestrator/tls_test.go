package orchestrator

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func stepNames(steps []store.JobStep) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Name
	}
	return out
}

// installedCert is the certificate the panel sent the agent in its last
// mysql.tlsInstall, checked against the panel's MySQL CA.
func (e *env) installedCert(fa *fakeAgent) (*x509.Certificate, proto.TLSInstallParams) {
	e.t.Helper()
	// The last install, not a check_only that followed it.
	var in proto.TLSInstallParams
	for _, raw := range fa.allParams("mysql.tlsInstall") {
		var p proto.TLSInstallParams
		if json.Unmarshal([]byte(raw), &p) == nil && !p.CheckOnly {
			in = p
		}
	}
	if in.CAPEM != string(e.mysqlCA.CAPEM()) {
		e.t.Fatalf("%s: tlsInstall CA is not the panel's MySQL CA", fa.name)
	}
	cert := parseCertPEM(e.t, in.CertPEM)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(e.mysqlCA.CAPEM())
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		e.t.Fatalf("%s: certificate does not chain to the MySQL CA: %v", fa.name, err)
	}
	return cert, in
}

// wantRecorded checks that server_tls holds cert for fa's server.
func (e *env) wantRecorded(fa *fakeAgent, cert *x509.Certificate) {
	e.t.Helper()
	rec, err := e.st.GetServerTLS(fa.id)
	if err != nil {
		e.t.Fatalf("%s: server_tls: %v", fa.name, err)
	}
	if rec.CertSerial != fmt.Sprintf("%032x", cert.SerialNumber) || !rec.NotAfter.Equal(cert.NotAfter.UTC().Truncate(time.Second)) {
		e.t.Fatalf("%s: server_tls = %+v, want serial %032x not after %s", fa.name, rec, cert.SerialNumber, cert.NotAfter)
	}
}

func ipStrings(ips []net.IP) []string {
	var out []string
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func TestMySQLTLSJobInstallsAndRecords(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	// Replicas reach the master at a name: it goes into the certificate
	// next to the server's address.
	if err := e.st.SetTopologySource(topo.ID, "db.example.test", 3306, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}

	id, err := e.r.StartMySQLTLS(context.Background(), m.id)
	if err != nil {
		t.Fatalf("StartMySQLTLS: %v", err)
	}
	j, steps := e.waitJob(id, store.JobSucceeded)
	if j.Kind != KindMySQLTLS || j.ServerID != m.id {
		t.Fatalf("job = %+v", j)
	}
	if got, want := stepNames(steps), []string{"Minta kunci dan permintaan sertifikat", "Terbitkan sertifikat",
		"Pasang sertifikat di MySQL"}; !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	wantCmds(t, "master", m.cmds(0), []string{"mysql.tlsRequest", "mysql.tlsInstall"})
	cert, in := e.installedCert(m)
	if in.VerifyHost != "10.0.0.1" {
		t.Fatalf("VerifyHost = %q, want the server's address", in.VerifyHost)
	}
	if got := ipStrings(cert.IPAddresses); !slices.Equal(got, []string{"10.0.0.1"}) ||
		!slices.Equal(cert.DNSNames, []string{"db.example.test"}) {
		t.Fatalf("certificate names: IP %v DNS %v", got, cert.DNSNames)
	}
	if cert.Subject.CommonName != fmt.Sprintf("dbpanel-mysql-%d", m.id) {
		t.Fatalf("CN = %q", cert.Subject.CommonName)
	}
	e.wantRecorded(m, cert)

	// A server whose MySQL is not connected is refused.
	bare := e.agent("bare", "10.0.0.9")
	if _, err := e.r.StartMySQLTLS(context.Background(), bare.id); err == nil || !strings.Contains(err.Error(), "belum dihubungkan") {
		t.Fatalf("StartMySQLTLS on an unconnected server: %v", err)
	}
	// A busy server is refused.
	if err := e.st.CreateJob(store.Job{ID: "busy", Kind: KindPrepareMaster, ServerID: m.id, ParamsJSON: "{}",
		CreatedAt: time.Now()}, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.r.StartMySQLTLS(context.Background(), m.id); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartMySQLTLS on a busy server: %v", err)
	}
}

func TestPrepareMasterIncludesTLSStep(t *testing.T) {
	e := newEnv(t)
	fa := e.connectedMaster("db-master")
	scriptPrepare(fa)

	id, err := e.r.StartPrepareMaster(context.Background(), fa.id)
	if err != nil {
		t.Fatalf("StartPrepareMaster: %v", err)
	}
	_, steps := e.waitJob(id, store.JobSucceeded)
	if got, want := stepNames(steps), []string{"Periksa master", "Terapkan pengaturan", "Pasang sertifikat MySQL",
		"Mulai ulang MySQL", "Verifikasi"}; !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	wantCmds(t, "master", fa.cmds(0), []string{"mysql.preflight", "mysql.configure", "mysql.tlsRequest",
		"mysql.tlsInstall", "mysql.status", "mysql.tlsInstall", "mysql.ensureCheckAccount"})
	cert, in := e.installedCert(fa)
	// The address and the topology's source host (the same here) once.
	if got := ipStrings(cert.IPAddresses); in.VerifyHost != "10.0.0.1" || !slices.Equal(got, []string{"10.0.0.1"}) ||
		len(cert.DNSNames) != 0 {
		t.Fatalf("VerifyHost %q, certificate IP %v DNS %v", in.VerifyHost, got, cert.DNSNames)
	}
	e.wantRecorded(fa, cert)
}

func TestCreateReplicaVerifiesWhenMasterHasCert(t *testing.T) {
	for _, tc := range []struct {
		name     string
		method   string
		dbs      []string
		verified bool
	}{
		{"dump with the master's certificate", "dump", []string{"a"}, true},
		{"clone with the master's certificate", "clone", nil, true},
		{"dump without the master's certificate", "dump", []string{"a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			var m *fakeAgent
			if tc.verified {
				m, _ = e.readyMaster("db-master")
			} else {
				m, _ = e.masterWithoutCert("db-master")
			}
			r := e.replicaAgent("replica1", tc.method)
			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: m.id, TargetServerID: r.id, Databases: tc.dbs, ConfirmWipe: true})
			if err != nil {
				t.Fatalf("StartCreateReplica: %v", err)
			}
			if !tc.verified {
				// Without the master's certificate no replica is made at all.
				e.failedIn(id, "Periksa master")
				wantUntouched(t, r)
				return
			}
			_, steps := e.waitJob(id, store.JobSucceeded)
			if got, want := stepNames(steps), []string{"Periksa master", "Periksa server tujuan", stepAccountName, "Pasang MySQL",
				"Siapkan replika", "Salin data", "Pasang sertifikat MySQL", "Sambungkan replikasi", "Verifikasi"}; !slices.Equal(got, want) {
				t.Fatalf("steps = %q, want %q", got, want)
			}
			snapshot := "mysql.dumpFrom"
			if tc.method == "clone" {
				snapshot = "mysql.cloneFrom"
			}
			want := []string{"probe", "mysql.preflight", "mysql.testSourceLogin", "mysql.testSourceLogin", "mysql.configure", "mysql.restart", "mysql.setReadOnly", "mysql.status"}
			if len(tc.dbs) > 0 {
				// A selective replica gets the replication account right after its lock.
				want = append(want, "mysql.ensureCheckAccount", "mysql.status")
			}
			if tc.verified {
				want = append(want, "mysql.tlsTrust")
			}
			want = append(want, snapshot)
			if tc.method == "clone" {
				want = append(want, "mysql.setReadOnly")
			}
			want = append(want, "mysql.tlsRequest", "mysql.tlsInstall", "mysql.status", "mysql.testSourceLogin", "mysql.ensureCheckAccount")
			if tc.verified {
				want = append(want, "mysql.tlsTrust")
			}
			// Start replika carries the master's account (Task D5), which with
			// the master's certificate names the CA stored on the replica.
			want = append(want, "mysql.configureReplication")
			for range 2 {
				if tc.verified {
					want = append(want, "mysql.tlsTrust")
				}
				want = append(want, "mysql.startReplica")
			}
			want = append(want, "mysql.waitSynced")
			wantCmds(t, "replica", r.cmds(0), want)

			// The replica gets its own certificate either way.
			cert, in := e.installedCert(r)
			if in.VerifyHost != "10.0.0.2" || !slices.Equal(ipStrings(cert.IPAddresses), []string{"10.0.0.2"}) {
				t.Fatalf("replica certificate: VerifyHost %q, IPs %v", in.VerifyHost, cert.IPAddresses)
			}
			e.wantRecorded(r, cert)

			var snap proto.SnapshotParams
			r.params(snapshot, &snap)
			var src proto.ReplicationSourceParams
			r.params("mysql.configureReplication", &src)
			ca := ""
			if tc.verified {
				ca = fakeCAPath
			}
			if snap.VerifyIdentity != tc.verified || snap.SSLCA != ca || !snap.SSL {
				t.Fatalf("%s params: verify %v, ssl_ca %q, ssl %v", snapshot, snap.VerifyIdentity, snap.SSLCA, snap.SSL)
			}
			if src.VerifyServerCert != tc.verified || src.SSLCA != ca || !src.SSL || src.Host != "10.0.0.1" {
				t.Fatalf("configureReplication params = %+v", src)
			}
			if rep := e.replica(r.id); rep.TLSVerified != tc.verified {
				t.Fatalf("tls_verified = %v, want %v", rep.TLSVerified, tc.verified)
			}
			const unverified = "Sambungan replikasi belum diverifikasi: master belum punya sertifikat panel"
			if log := e.jobLog(id); strings.Contains(log, unverified) == tc.verified {
				t.Fatalf("job log (verified %v):\n%s", tc.verified, log)
			}
		})
	}
}

func TestDailyRenewalStartsJob(t *testing.T) {
	e := newEnv(t)
	m, _ := e.readyMaster("db-master")
	later := e.connectedMaster("db-later")
	now := time.Now()
	for _, rec := range []store.ServerTLS{
		{ServerID: m.id, CertSerial: "01", NotAfter: now.Add(29 * 24 * time.Hour), InstalledAt: now.AddDate(-2, 0, 0)},
		{ServerID: later.id, CertSerial: "02", NotAfter: now.Add(31 * 24 * time.Hour), InstalledAt: now.AddDate(-2, 0, 0)},
	} {
		if err := e.st.SetServerTLS(rec); err != nil {
			t.Fatal(err)
		}
	}

	ids := e.r.RenewMySQLTLS(context.Background())
	if len(ids) != 1 {
		t.Fatalf("renewal started %d jobs, want 1", len(ids))
	}
	j, _ := e.waitJob(ids[0], store.JobSucceeded)
	if j.Kind != KindMySQLTLS || j.ServerID != m.id {
		t.Fatalf("renewal job = %+v", j)
	}
	cert, _ := e.installedCert(m)
	e.wantRecorded(m, cert)

	// Renewed: the next daily check starts nothing.
	if ids := e.r.RenewMySQLTLS(context.Background()); len(ids) != 0 {
		t.Fatalf("second check started %v", ids)
	}
	jobs, err := e.st.ListJobs(0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, j := range jobs {
		if j.Kind == KindMySQLTLS {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d mysql_tls jobs, want 1", n)
	}
	if later.count("mysql.tlsRequest") != 0 {
		t.Fatal("a certificate valid for 31 more days was renewed")
	}
}

func TestDailyRenewalSkipsOfflineAndBusyServers(t *testing.T) {
	e := newEnv(t)
	off := e.connectedMaster("db-off")
	busy := e.connectedMaster("db-busy")
	soon := time.Now().Add(10 * 24 * time.Hour)
	for _, fa := range []*fakeAgent{off, busy} {
		if err := e.st.SetServerTLS(store.ServerTLS{ServerID: fa.id, CertSerial: "01", NotAfter: soon, InstalledAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	off.detach()
	if err := e.st.CreateJob(store.Job{ID: "busy", Kind: KindPrepareMaster, ServerID: busy.id, ParamsJSON: "{}",
		CreatedAt: time.Now()}, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if ids := e.r.RenewMySQLTLS(context.Background()); len(ids) != 0 {
		t.Fatalf("renewal started %v", ids)
	}
}

func TestAddDatabasesDumpVerifiesMasterCert(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	r := e.followingReplica(topo, "a")
	if err := e.st.SetServerTLS(store.ServerTLS{ServerID: m.id, CertSerial: "01", NotAfter: time.Now().AddDate(2, 0, 0),
		InstalledAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
	if err != nil {
		t.Fatalf("StartAddDatabases: %v", err)
	}
	e.waitJob(id, store.JobSucceeded)
	cmds := r.cmds(0)
	if i := slices.Index(cmds, "mysql.tlsTrust"); i < 0 || cmds[i+1] != "mysql.dumpFrom" {
		t.Fatalf("replica commands = %v, want mysql.tlsTrust right before mysql.dumpFrom", cmds)
	}
	var snap proto.SnapshotParams
	r.params("mysql.dumpFrom", &snap)
	if !snap.SSL || !snap.VerifyIdentity || snap.SSLCA != fakeCAPath {
		t.Fatalf("dumpFrom params = %+v", snap)
	}
}

const msgOldAgent = "versi lama dan belum mengenal sertifikat MySQL. Klik Pasang ulang agent di halaman server itu, " +
	"jalankan perintahnya, lalu Ulangi."

// TestOldAgentTLS: an agent from before the MySQL certificates answers
// unknown_command (I4). A replica's own certificate (its master has none)
// is skipped with a warning; Siapkan master, the mysql_tls job, and a
// replica whose master has a certificate (it must verify it), fail
// with the message saying what to do. Each marks the agent as needing an
// update.
func TestOldAgentTLS(t *testing.T) {
	t.Run("mysql_tls fails clearly", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		m.oldAgent("mysql.tlsRequest")
		id, err := e.r.StartMySQLTLS(context.Background(), m.id)
		if err != nil {
			t.Fatal(err)
		}
		j, _ := e.waitJob(id, store.JobFailed)
		if j.Error != "Agent di db-master "+msgOldAgent {
			t.Fatalf("job error = %q", j.Error)
		}
	})
	for _, verified := range []bool{false, true} {
		t.Run(fmt.Sprintf("replica, master certificate %v", verified), func(t *testing.T) {
			e := newEnv(t)
			var m *fakeAgent
			if verified {
				m, _ = e.readyMaster("db-master")
			} else {
				m, _ = e.masterWithoutCert("db-master")
			}
			r := e.replicaAgent("replica1", "dump")
			r.oldAgent("mysql.tlsRequest", "mysql.tlsInstall", "mysql.tlsTrust")
			id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
				MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}, ConfirmWipe: true})
			if err != nil {
				t.Fatal(err)
			}
			if !verified {
				// Without the master's certificate no replica is made at all.
				j, _ := e.waitJob(id, store.JobFailed)
				if !strings.HasPrefix(j.Error, "Master db-master belum punya sertifikat MySQL dari panel") {
					t.Fatalf("job error = %q", j.Error)
				}
				wantUntouched(t, r)
				return
			}
			j, _ := e.waitJob(id, store.JobFailed)
			if j.Error != "Agent di replica1 "+msgOldAgent {
				t.Fatalf("job error = %q", j.Error)
			}
			if got := e.alerts.needsUpgrade(); !slices.Contains(got, r.id) {
				t.Fatalf("AgentNeedsUpgrade = %v", got)
			}
		})
	}
}

// TestReplicaRefusesMasterAddressOutsideCert: after the master's address
// for replicas changed, its certificate (whose names server_tls records)
// does not hold it; Buat replika refuses at its first step instead of
// failing at the copy (I8). A renewal records the new name and the job
// goes on.
func TestReplicaRefusesMasterAddressOutsideCert(t *testing.T) {
	e := newEnv(t)
	m, topo := e.readyMaster("db-master")
	id, err := e.r.StartMySQLTLS(context.Background(), m.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobSucceeded)
	rec, err := e.st.GetServerTLS(m.id)
	if err != nil || !slices.Equal(rec.Hosts, []string{"10.0.0.1"}) {
		t.Fatalf("server_tls = %+v, %v; want hosts [10.0.0.1]", rec, err)
	}
	if err := e.st.SetTopologySource(topo.ID, "db-baru.example.test", 3306, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	r := e.replicaAgent("replica1", "dump")
	id, err = e.r.StartCreateReplica(context.Background(), CreateReplicaParams{
		MasterServerID: m.id, TargetServerID: r.id, Databases: []string{"a"}, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	j, steps := e.waitJob(id, store.JobFailed)
	if j.CurrentStep != 0 || !strings.Contains(j.Error, "Alamat master berubah ke db-baru.example.test") ||
		!strings.Contains(j.Error, "Pasang sertifikat MySQL") {
		t.Fatalf("job = step %d %q (%v)", j.CurrentStep, j.Error, stepStatuses(steps))
	}
	if !CertNamesHost([]string{"10.0.0.1", "DB.example.test"}, "db.example.TEST") || CertNamesHost([]string{"10.0.0.1"}, "10.0.0.2") ||
		!CertNamesHost([]string{"::1"}, "0:0::1") {
		t.Fatal("CertNamesHost")
	}
}

// TestMySQLTLSRecordsOnlySentSerial (SEC-63c, the panel's side): an
// install whose agent reports another serial than the certificate the
// panel issued fails, and server_tls keeps nothing from it.
func TestMySQLTLSRecordsOnlySentSerial(t *testing.T) {
	e := newEnv(t)
	m, _ := e.masterWithoutCert("db-master")
	m.reply("mysql.tlsInstall", proto.TLSInstallResult{Serial: strings.Repeat("0f", 16), NotAfter: time.Now().AddDate(2, 0, 0),
		Reloaded: true})
	id, err := e.r.StartMySQLTLS(context.Background(), m.id)
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	cert, _ := e.installedCert(m)
	if log := e.jobLog(id); !strings.Contains(log, "nomor seri "+strings.Repeat("0f", 16)) ||
		!strings.Contains(log, fmt.Sprintf("%032x", cert.SerialNumber)) {
		t.Fatalf("job log:\n%s", log)
	}
	if rec, err := e.st.GetServerTLS(m.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("server_tls after a mismatched serial = %+v, %v", rec, err)
	}
}

// TestTLSVerifiedAfterIOThread (SEC-63c): tls_verified is set only once
// the replica's receiver is seen connected (IO Yes) with
// SOURCE_SSL_VERIFY_SERVER_CERT=1, not when the verified source was merely
// configured: on "Perbaiki sambungan replikasi" (which waits for it, and
// fails otherwise), on Buat replika (which stops replication and fails) and on a
// promotion's repoint.
func TestTLSVerifiedAfterIOThread(t *testing.T) {
	t.Run("repair", func(t *testing.T) {
		g := newRepairRig(t)
		g.e.r.verifyIOWait = 300 * time.Millisecond
		g.e.giveCert(g.m.id)
		// Connected, but without SOURCE_SSL_VERIFY_SERVER_CERT=1: not
		// verified.
		link := goodLink()
		link.SSLVerifyServerCert = false
		g.b.on("mysql.setReplicationAccount", func(json.RawMessage) (any, error) {
			g.link.set(func(rs *proto.ReplicaStatus) { *rs = link })
			return link, nil
		})
		id, _ := g.finish(store.JobFailed)
		if g.e.replica(g.b.id).TLSVerified {
			t.Fatal("tls_verified set without SOURCE_SSL_VERIFY_SERVER_CERT=1")
		}
		if log := g.e.jobLog(id); !strings.Contains(log, "SOURCE_SSL_VERIFY_SERVER_CERT=1") {
			t.Fatalf("job log:\n%s", log)
		}

		// The receiver fails the certificate check: no waiting out the
		// minute.
		g.e.r.verifyIOWait = time.Minute
		link = proto.ReplicaStatus{IORunning: "No", SQLRunning: "Yes", SourceHost: "10.0.0.1", SourcePort: 3306,
			SSLVerifyServerCert: true, LastIOErrno: 2026, LastIOError: "SSL connection error: certificate verify failed"}
		began := time.Now()
		if err := g.e.r.Retry(id, JobAck{}); err != nil {
			t.Fatal(err)
		}
		g.e.waitJob(id, store.JobFailed)
		g.e.waitIdle(id)
		if took := time.Since(began); took > 20*time.Second {
			t.Fatalf("a refused certificate was waited on for %s", took)
		}
		if log := g.e.jobLog(id); !strings.Contains(log, "2026") || g.e.replica(g.b.id).TLSVerified {
			t.Fatalf("job log:\n%s", log)
		}
	})
	t.Run("create replica", func(t *testing.T) {
		e := newEnv(t)
		e.r.verifyIOWait = 300 * time.Millisecond
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		r.reply("mysql.startReplica", proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", SSLVerifyServerCert: true})
		id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id,
			Databases: []string{"a"}, ConfirmWipe: true})
		if err != nil {
			t.Fatal(err)
		}
		j := e.failedIn(id, "Verifikasi")
		if e.replica(r.id).TLSVerified {
			t.Fatal("tls_verified set before the receiver connected")
		}
		if !strings.HasPrefix(j.Error, "Replikasi di replica1 dihentikan: ") {
			t.Fatalf("job error = %q", j.Error)
		}
	})
	t.Run("repoint", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		if err := e.st.SetServerTLS(store.ServerTLS{ServerID: m.id, CertSerial: "01", NotAfter: time.Now().AddDate(2, 0, 0),
			InstalledAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		r := e.followingReplica(topo, "a")
		scriptSourceLogin(r, "10.0.0.2", "10.0.0.2", 0)
		e.r.verifyIOWait = 50 * time.Millisecond
		r.reply("mysql.status", proto.MySQLStatus{Replica: &proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes"}})
		for _, c := range []struct {
			res  proto.RepointResult
			want bool
		}{
			{proto.RepointResult{IORunning: true}, false},
			{proto.RepointResult{IORunning: false, SSLVerifyServerCert: true}, false},
			{proto.RepointResult{IORunning: true, SSLVerifyServerCert: true}, true},
		} {
			r.reply("mysql.repoint", c.res)
			e.r.repointReplica(context.Background(), e.r.directCallInto, topo, e.replica(r.id), 0, actor{})
			if got := e.replica(r.id).TLSVerified; got != c.want {
				t.Errorf("repoint answering %+v: tls_verified %v, want %v", c.res, got, c.want)
			}
		}
	})
}

// TestIssuedSerialRequired (fix round 1): an issued certificate that does
// not parse matches no reported serial, not even an empty one.
func TestIssuedSerialRequired(t *testing.T) {
	if err := matchIssuedSerial("not a certificate", ""); err == nil {
		t.Fatal("an unparsable issued certificate matched an empty serial")
	}
}

// TestAwaitVerifiedLinkUsesRunnerClock (C3): the wait for a verified
// receiver ends on the runner's clock, not the wall clock: an hour's
// wait ends at once when the runner's clock moves past it.
func TestAwaitVerifiedLinkUsesRunnerClock(t *testing.T) {
	e := newEnv(t)
	e.r.verifyIOWait = time.Hour
	var mu sync.Mutex
	var skipped time.Duration
	e.r.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return time.Now().Add(skipped)
	}
	m, _ := e.readyMaster("db-master")
	r := e.replicaAgent("replica1", "dump")
	started, polls := false, 0
	r.on("mysql.startReplica", func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		started = true
		return proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", SSLVerifyServerCert: true}, nil
	})
	r.on("mysql.status", func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if !started {
			return proto.MySQLStatus{Version: "8.4.3", Series: "8.4"}, nil
		}
		polls++
		skipped += 20 * time.Minute
		return proto.MySQLStatus{Version: "8.4.3", Series: "8.4", Replica: &proto.ReplicaStatus{IORunning: "Connecting",
			SQLRunning: "Yes", SSLVerifyServerCert: true}}, nil
	})
	id, err := e.r.StartCreateReplica(context.Background(), CreateReplicaParams{MasterServerID: m.id, TargetServerID: r.id,
		Databases: []string{"a"}, ConfirmWipe: true})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(id, store.JobFailed)
	mu.Lock()
	defer mu.Unlock()
	if polls < 3 || polls > 4 {
		t.Fatalf("polled %d times, want 3 (the hour on the runner's clock), at most one more", polls)
	}
}
