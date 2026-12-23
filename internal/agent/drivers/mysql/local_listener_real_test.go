package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// An account stored with 127.0.0.1 keeps working over TCP on a mysqld
// running under its service account, with nothing done by the operator: at
// first use, after a restart (MySQL then asks for the password itself, not
// for a proof of it), after MySQL made itself a new RSA key pair, and for a
// client program. While MySQL is down the error is not a refusal.
func TestStoredTCPAccountKeepsWorking(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, q := range []string{
		"CREATE USER 'adm'@'%' IDENTIFIED WITH caching_sha2_password BY 'Sandi#Panjang 24\"x'",
		"GRANT ALL ON *.* TO 'adm'@'%' WITH GRANT OPTION",
	} {
		if _, err := root.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	p := proto.ConnectParams{User: "adm", Password: `Sandi#Panjang 24"x`, Host: "127.0.0.1", Port: inst.Port}
	h := inst.HostWith(&memCreds{p: p})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	login := func(when string) (key string) {
		t.Helper()
		db, err := h.Open(ctx)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		defer db.Close()
		var name, host string
		if err := db.QueryRow("SHOW STATUS LIKE 'Caching_sha2_password_rsa_public_key'").Scan(&name, &key); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if err := db.QueryRow("SELECT USER()").Scan(&host); err != nil || !strings.HasPrefix(host, "adm@") {
			t.Fatalf("%s: logged in as %q, %v", when, host, err)
		}
		return key
	}
	restart := func(between func()) {
		t.Helper()
		if err := h.Service().Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if between != nil {
			between()
		}
		if err := h.Service().Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.Service().WaitReady(ctx, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	first := login("first use")
	login("again")
	restart(func() {
		db, err := h.Open(ctx)
		if err == nil {
			db.Close()
			t.Fatal("logged in to a stopped server")
		}
		if strings.Contains(err.Error(), "Hubungkan MySQL") {
			t.Errorf("a stopped server reads as a refused listener: %v", err)
		}
	})
	if key := login("after a restart"); key != first {
		t.Errorf("the key changed at a plain restart")
	}
	restart(func() {
		for _, f := range []string{"private_key.pem", "public_key.pem"} {
			if err := os.Remove(filepath.Join(inst.DataDir, f)); err != nil {
				t.Fatal(err)
			}
		}
	})
	if key := login("after new keys"); key == first || key == "" {
		t.Errorf("the key pair was not renewed; the case proves nothing")
	}

	bin, err := exec.LookPath("mysql")
	if err != nil {
		t.Skip("no mysql client")
	}
	for range 2 {
		if _, err := root.Exec("FLUSH PRIVILEGES"); err != nil { // forgets every verified login
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := mysql.RunLocalClient(ctx, h, p, bin, "SELECT REPEAT('x', 300000)", &out); err != nil {
			t.Fatalf("client program: %v", err)
		}
		if n := strings.Count(out.String(), "x"); n != 300000 {
			t.Errorf("client program: %d bytes arrived", n)
		}
	}
}
