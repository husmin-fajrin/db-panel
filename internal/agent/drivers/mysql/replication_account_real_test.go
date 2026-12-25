package mysql_test

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestSetReplicationAccountKeepsRelayLog (U-4, variant A): a replica whose
// applier is held back with 150 fetched transactions, whose source has purged
// the binary logs that held them, gets its own account. The relay log stays,
// the receiver connects as the new account over verified TLS, and every row
// arrives. With the applier stopped the command changes nothing.
func TestSetReplicationAccountKeepsRelayLog(t *testing.T) {
	ca := am2NewCA(t)
	mInst, m := amStart(t)
	rInst, r := amStart(t)
	host := testmysql.HostIP(t)
	ca.install(t, mInst, m, time.Now().Add(24*time.Hour))
	const user = "dbpanel_r12_4fa19c03"
	am2Create(t, m, "am2_old", host, amPassword, "REPLICATION SLAVE")
	am2Create(t, m, user, host, amPassword, "REPLICATION SLAVE")
	amExec(t, m, "CREATE DATABASE db", "CREATE TABLE db.t (id INT PRIMARY KEY)")
	am2Point(t, r, mInst, "am2_old", "")
	am2Streaming(t, m, r)
	amExec(t, r, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	amExec(t, r, "STOP REPLICA SQL_THREAD", "CHANGE REPLICATION SOURCE TO SOURCE_DELAY=3600", "START REPLICA SQL_THREAD")

	for i := 1; i <= 150; i++ {
		amExec(t, m, "INSERT INTO db.t VALUES ("+strconv.Itoa(i)+")")
	}
	set := amString(t, m, "SELECT @@global.gtid_executed")
	am2Until(t, "the replica fetched the source's set", 15*time.Second, func() (bool, string) {
		got := amReplStatus(t, r)["Retrieved_Gtid_Set"]
		return amString(t, r, "SELECT GTID_SUBSET(?, CONCAT_WS(',', @@global.gtid_executed, ?))", set, got) == "1", got
	})
	unapplied := amString(t, r, "SELECT GTID_SUBTRACT(?, @@global.gtid_executed)", amReplStatus(t, r)["Retrieved_Gtid_Set"])
	if n := am2Txns(t, unapplied); n < 100 {
		t.Fatalf("fetched but unapplied transactions = %d (%s), want at least 100", n, unapplied)
	}
	amExec(t, m, "FLUSH BINARY LOGS")
	files := am2BinaryLogs(t, m)
	amExec(t, m, "PURGE BINARY LOGS TO '"+files[len(files)-1]+"'")
	if amString(t, m, "SELECT GTID_SUBSET(?, @@global.gtid_purged)", unapplied) != "1" {
		t.Fatalf("the source has not purged the unapplied transactions %s", unapplied)
	}

	rig := newPinRig(t, rInst.Host(), pinDir(t, "replica", net.JoinHostPort(host, strconv.Itoa(mInst.Port))))
	decode[proto.TLSTrustResult](t, rig.dispatch("mysql.tlsTrust", proto.TLSTrustParams{CAPEM: string(ca.pem)}))
	p := proto.SetReplicationAccountParams{User: user, Password: amPassword,
		SSLCA: filepath.Join(mysql.TLSDir(rInst.Host().Layout()), "mysql-ca.crt")}
	before := am2RelayNow(t, rInst, r)

	// The applier stopped: CHANGE would discard the relay log, which is the
	// only copy left of these transactions.
	amExec(t, r, "STOP REPLICA SQL_THREAD")
	wantRefused(t, "with the applier stopped", rig.dispatch("mysql.setReplicationAccount", p), "relay log")
	st := amReplStatus(t, r)
	if got := am2RelayNow(t, rInst, r); got.retrieved != before.retrieved || st["Source_User"] != "am2_old" || got.io != "Yes" || got.sql != "No" {
		t.Fatalf("after the refusal: %+v, user %s; before %+v", got, st["Source_User"], before)
	}
	amExec(t, r, "START REPLICA SQL_THREAD")

	rs := decode[proto.ReplicaStatus](t, rig.dispatch("mysql.setReplicationAccount", p))
	if !rs.SSLVerifyServerCert || rs.SQLRunning != "Yes" || rs.IORunning == "No" {
		t.Errorf("answer = %+v", rs)
	}
	am2OneDump(t, m, user)
	after := am2RelayNow(t, rInst, r)
	if after.retrieved != before.retrieved || after.sql != "Yes" {
		t.Errorf("the fetched set changed: before %+v, after %+v", before, after)
	}
	for name, size := range before.files {
		if after.files[name] < size {
			t.Errorf("relay log file %s was removed or cut: %v then %v", name, before.files, after.files)
		}
	}
	st = amReplStatus(t, r)
	if st["Source_User"] != user || st["Source_SSL_Verify_Server_Cert"] != "Yes" || st["Source_SSL_CA_File"] != p.SSLCA ||
		st["Source_Host"] != host || st["Source_Port"] != strconv.Itoa(mInst.Port) || st["SQL_Delay"] != "3600" || st["Auto_Position"] != "1" {
		t.Errorf("channel after the change: %v", st)
	}

	amExec(t, m, "INSERT INTO db.t VALUES (151)")
	amExec(t, r, "STOP REPLICA SQL_THREAD", "CHANGE REPLICATION SOURCE TO SOURCE_DELAY=0", "START REPLICA SQL_THREAD")
	am2Streaming(t, m, r)
	q := "SELECT CONCAT(COUNT(*), ' ', SUM(id)) FROM db.t"
	if got, want := amString(t, r, q), amString(t, m, q); got != want || want != "151 11476" {
		t.Errorf("rows on the replica = %s, on the source %s, want 151 11476", got, want)
	}
	if sro, ro := readOnly(t, r); !sro || !ro {
		t.Errorf("replica: super_read_only=%v read_only=%v", sro, ro)
	}
}

// TestRepointUsesReplicaAccount: with an account of the replica's own, the
// peers are still read with the login and only the channel connects as it.
func TestRepointUsesReplicaAccount(t *testing.T) {
	const user, password = "dbpanel_r12_4fa19c03", "sandi-replika-4fa19c03"
	r := newRepointRig(t, nil)
	execAll(t, r.adb, "CREATE USER '"+user+"'@'127.0.0.1' IDENTIFIED BY '"+password+"' REQUIRE SSL",
		"GRANT REPLICATION SLAVE ON *.* TO '"+user+"'@'127.0.0.1'")
	synced(t, r.a, r.b)
	synced(t, r.a, r.c)
	r.lockA()
	r.promoteB()

	p := r.params()
	p.ReplUser, p.ReplPassword = "dbpanel_repl", password
	wantRefused(t, "the shared account as the replica's", r.dispatch("mysql.repoint", p), "akun dbpanel_repl bukan akun replikasi per replika")
	r.wantUntouched("refused account")

	p.ReplUser = user
	res := decode[proto.RepointResult](t, r.dispatch("mysql.repoint", p))
	if !res.IORunning || res.NeedsRebuild || res.IOError != "" {
		t.Fatalf("repoint = %+v", res)
	}
	if got := r.channelSource(); got != r.bKey() {
		t.Errorf("channel points at %s, want %s", got, r.bKey())
	}
	if got := amReplStatus(t, r.cdb)["Source_User"]; got != user {
		t.Errorf("Source_User = %s, want %s", got, user)
	}
	am2OneDump(t, r.bdb, user)
	execAll(t, r.bdb, "INSERT INTO toko.t VALUES (3)")
	synced(t, r.b, r.c)
}
