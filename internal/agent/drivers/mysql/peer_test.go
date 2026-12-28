package mysql_test

import (
	"context"
	"database/sql"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// listenOnce serves one connection on 127.0.0.1 with serve and returns
// the port.
func listenOnce(t *testing.T, serve func(net.Conn)) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		serve(c)
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// TestProbePeerReadsGreeting: a MySQL server answers with its greeting;
// a closed port, a server that says nothing and one that speaks another
// protocol do not count as MySQL answering.
func TestProbePeerReadsGreeting(t *testing.T) {
	ctx := context.Background()
	inst := testmysql.Start(t, testmysql.Options{})
	if err := mysql.ProbePeer(ctx, "127.0.0.1", inst.Port, 5*time.Second); err != nil {
		t.Errorf("ProbePeer(mysqld) = %v", err)
	}
	if err := mysql.ProbePeer(ctx, "127.0.0.1", closedPort(t), 5*time.Second); err == nil {
		t.Error("ProbePeer(closed port) = nil")
	}
	silent := listenOnce(t, func(c net.Conn) { time.Sleep(3 * time.Second) })
	start := time.Now()
	if err := mysql.ProbePeer(ctx, "127.0.0.1", silent, time.Second); err == nil {
		t.Error("ProbePeer(silent server) = nil")
	} else if el := time.Since(start); el > 2500*time.Millisecond {
		t.Errorf("ProbePeer(silent server) took %v with a 1 s timeout", el)
	}
	httpish := listenOnce(t, func(c net.Conn) { c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) })
	if err := mysql.ProbePeer(ctx, "127.0.0.1", httpish, 5*time.Second); err == nil {
		t.Error("ProbePeer(HTTP server) = nil")
	}
}

// TestReadPeerReadsGlobals: ReadPeer logs in with the given account (one
// without any privilege) and reads the four globals; a refused login is
// not reachable and its error never holds the password.
func TestReadPeerReadsGlobals(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE USER 'peer'@'%' IDENTIFIED BY "+sqlLiteral(replPassword), "SET GLOBAL super_read_only = ON")
	var uuid, executed string
	if err := db.QueryRow("SELECT @@global.server_uuid, @@global.gtid_executed").Scan(&uuid, &executed); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := vc(t, inst.Host(), proto.PeerCred{Host: "127.0.0.1", Port: inst.Port, User: "peer", Password: replPassword})
	st := mysql.ReadPeer(ctx, c, 5*time.Second)
	if !st.Reachable || !st.SuperReadOnly || !st.ReadOnly || st.ServerUUID != uuid || st.GTIDExecuted != executed || st.Err != "" {
		t.Errorf("ReadPeer = %+v; want reachable, read-only, uuid %s, executed %q", st, uuid, executed)
	}
	execAll(t, db, "SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF")
	if st := mysql.ReadPeer(ctx, c, 5*time.Second); !st.Reachable || st.SuperReadOnly || st.ReadOnly {
		t.Errorf("ReadPeer on a writable server = %+v", st)
	}
	bad := c
	bad.Password = "Wrong'pw-secret"
	st = mysql.ReadPeer(ctx, bad, 5*time.Second)
	if st.Reachable || st.Err == "" {
		t.Errorf("ReadPeer with a wrong password = %+v", st)
	}
	if strings.Contains(st.Err, bad.Password) || strings.Contains(st.Err, "secret") {
		t.Errorf("error shows the password: %s", st.Err)
	}
	gone := c
	gone.Port = closedPort(t)
	if st := mysql.ReadPeer(ctx, gone, 5*time.Second); st.Reachable || st.Err == "" {
		t.Errorf("ReadPeer on a closed port = %+v", st)
	}
	silent := listenOnce(t, func(c net.Conn) { time.Sleep(4 * time.Second) })
	start := time.Now()
	slow := c
	slow.Port = silent
	if st := mysql.ReadPeer(ctx, slow, time.Second); st.Reachable {
		t.Errorf("ReadPeer on a silent server = %+v", st)
	} else if el := time.Since(start); el > 3*time.Second {
		t.Errorf("ReadPeer on a silent server took %v with a 1 s timeout", el)
	}
}

func TestGTIDHasUUID(t *testing.T) {
	const own = "3e11fa47-71ca-11e1-9e33-c80aa9429562"
	for set, want := range map[string]bool{
		"": false,
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-5": false,
		own + ":1-5":                true,
		strings.ToUpper(own) + ":3": true,
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-5,\n" + own + ":1-2:4": true,
		own + ":tag_x:1-4": true,
		own:                false,
		own + "0:1":        false,
	} {
		if got := mysql.GTIDHasUUID(set, own); got != want {
			t.Errorf("GTIDHasUUID(%q) = %v, want %v", set, got, want)
		}
	}
}

// TestReadPeerRequiresTLS (SEC-68): ReadPeer requires TLS: a server that
// offers none (as someone in between stripping it would look) is not read.
func TestReadPeerRequiresTLS(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"tls-version=", "admin-tls-version="}})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE USER 'peer'@'%' IDENTIFIED WITH caching_sha2_password BY "+sqlLiteral(replPassword))
	// The account itself gets in without TLS, so only the TLS requirement
	// can keep ReadPeer out.
	plain, err := sql.Open("mysql", mysql.DSN(proto.ConnectParams{User: "peer", Password: replPassword, Host: "127.0.0.1", Port: inst.Port}, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if err := plain.Ping(); err != nil {
		t.Fatalf("plain login of peer: %v", err)
	}
	// have_ssl is gone in newer releases; this table is in both.
	var ssl string
	if err := db.QueryRow("SELECT value FROM performance_schema.tls_channel_status WHERE channel = 'mysql_main' AND property = 'Enabled'").Scan(&ssl); err != nil {
		t.Fatal(err)
	}
	if ssl != "No" {
		t.Fatalf("server still offers TLS (Enabled=%s)", ssl)
	}
	c := proto.PeerCred{Host: "127.0.0.1", Port: inst.Port, User: "peer", Password: replPassword,
		Verify: true, SSLCA: testmysql.PanelCAFile(t, inst.Layout())}
	st := mysql.ReadPeer(context.Background(), c, 5*time.Second)
	if st.Reachable || !strings.Contains(strings.ToLower(st.Err), "tls") && !strings.Contains(strings.ToLower(st.Err), "ssl") {
		t.Errorf("ReadPeer of a server without TLS = %+v; want unreachable, a TLS error", st)
	}
}

// TestPeerSignReadBeforeFlags: ReadPeerSign reads the sign with a
// statement of its own before the flags. A peer that lets go of its sign
// between the two statements is still seen holding it; with the order
// reversed (the seam's mutation) the same peer reads free, so this test
// fails for a reader that reads the flags first. A replication-only
// account can read the sign (U1).
func TestPeerSignReadBeforeFlags(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	db := rootDB(t, inst)
	execAll(t, db, "CREATE USER 'peer'@'%' IDENTIFIED BY "+sqlLiteral(replPassword), "GRANT REPLICATION SLAVE ON *.* TO 'peer'@'%'",
		"SET GLOBAL super_read_only = ON")
	ctx := context.Background()
	cred := vc(t, inst.Host(), proto.PeerCred{Host: "127.0.0.1", Port: inst.Port, User: "peer", Password: replPassword})
	side, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	holder := func() uint64 {
		var id uint64
		if err := side.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	take := func() uint64 {
		var got int
		if err := side.QueryRowContext(ctx, "SELECT GET_LOCK('"+mysql.SignPromoteUnlock+"', 0)").Scan(&got); err != nil || got != 1 {
			t.Fatalf("GET_LOCK = %d, %v", got, err)
		}
		return holder()
	}
	release := func() {
		if _, err := side.ExecContext(ctx, "DO RELEASE_LOCK('"+mysql.SignPromoteUnlock+"')"); err != nil {
			t.Fatal(err)
		}
	}

	// Free: nothing held, flags read.
	st := mysql.ReadPeerSign(ctx, cred, 5*time.Second, mysql.SignPromoteUnlock)
	if !st.Reachable || st.SignHeld || st.SignHolder != 0 || !st.SuperReadOnly || !st.ReadOnly || st.ServerUUID == "" {
		t.Fatalf("ReadPeerSign on a peer holding nothing = %+v", st)
	}
	// Held: the holder's id.
	id := take()
	st = mysql.ReadPeerSign(ctx, cred, 5*time.Second, mysql.SignPromoteUnlock)
	if !st.Reachable || !st.SignHeld || st.SignHolder != id {
		t.Fatalf("ReadPeerSign on a peer holding the sign = %+v, want holder %d", st, id)
	}
	// ReadPeer does not look at signs.
	if st := mysql.ReadPeer(ctx, cred, 5*time.Second); st.SignHeld || st.SignHolder != 0 {
		t.Errorf("ReadPeer = %+v; it does not read signs", st)
	}
	// Another sign name is another lock.
	if st := mysql.ReadPeerSign(ctx, cred, 5*time.Second, mysql.SignPromoteOpen); st.SignHeld {
		t.Errorf("ReadPeerSign for %s saw %s held", mysql.SignPromoteOpen, mysql.SignPromoteUnlock)
	}
	release()

	// The peer opens and lets go of its sign right after the sign was
	// read: the read still says held.
	take()
	var between int
	restore := mysql.SetPeerReadSeams(false, func() { between++; release() })
	st = mysql.ReadPeerSign(ctx, cred, 5*time.Second, mysql.SignPromoteUnlock)
	restore()
	if between != 1 || !st.Reachable || !st.SignHeld {
		t.Errorf("sign taken and given up between the two statements: ReadPeerSign = %+v (seam ran %d times); want it seen held", st, between)
	}

	// Mutation: with the flags read first, the same peer reads free. If
	// this ever sees the sign held, the seam no longer proves the order.
	take()
	between = 0
	restore = mysql.SetPeerReadSeams(true, func() { between++; release() })
	st = mysql.ReadPeerSign(ctx, cred, 5*time.Second, mysql.SignPromoteUnlock)
	restore()
	if between != 1 || !st.Reachable || st.SignHeld {
		t.Errorf("flags read first: ReadPeerSign = %+v (seam ran %d times); want the sign read free, which is what the real order prevents", st, between)
	}
}
