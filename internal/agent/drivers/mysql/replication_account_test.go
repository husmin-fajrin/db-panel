package mysql_test

// mysql.setReplicationAccount against the scripted MySQL of
// load_rule_test.go: what it refuses, what it sends and in what order.

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The operator texts, typed here on their own so that the code's copies are
// checked against them.
const (
	wantP558 = "tidak ada pengaturan replikasi di server ini, jadi akunnya tidak bisa diganti; tidak ada yang diubah. " +
		"Dari panel, jalankan Resync ulang"
	wantP566 = "replikasi di server ini mengikuti %s, bukan sumber yang dipin (%s); akunnya tidak diganti dan tidak ada " +
		"yang diubah. Dari panel, jalankan Resync ulang"
	wantP583 = "akun %s bukan akun replikasi per replika"
	wantP584 = "thread SQL replikasi di server ini berhenti, sedangkan relay log masih berisi transaksi yang belum " +
		"diterapkan; mengganti akun sekarang akan membuang transaksi itu, jadi akunnya tidak diganti. Dari panel, tekan " +
		"\"Start replika\" supaya transaksi itu diterapkan, lalu ulangi; bila replikasi berhenti karena error, jalankan " +
		"Resync ulang"
	wantP585 = "thread IO replikasi juga gagal dijalankan kembali (START REPLICA IO_THREAD: "
	wantP586 = "akun replikasi sudah diganti, tetapi thread IO replikasi gagal dijalankan kembali (START REPLICA IO_THREAD: "
)

const (
	accountUser     = "dbpanel_r12_4fa19c03"
	accountPassword = "sandi-baru-4fa19c03"
	stopIO          = "STOP REPLICA IO_THREAD"
	startIO         = "START REPLICA IO_THREAD"
)

func accountParams(ca string) proto.SetReplicationAccountParams {
	return proto.SetReplicationAccountParams{User: accountUser, Password: accountPassword, SSLCA: ca}
}

// ldCA gives r's server a CA file in the agent's TLS directory and returns
// its path.
func ldCA(t *testing.T, r *ldRig) string {
	t.Helper()
	r.h.dataDir = t.TempDir()
	dir := mysql.TLSDir(r.h.Layout())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mysql-ca.crt")
	if err := os.WriteFile(path, []byte(selfSignedCAPEM()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// accountRig is a locked replica of the pinned source with a channel and a CA
// file.
func accountRig(t *testing.T, role string) (*ldRig, *ldFake, string) {
	t.Helper()
	f := newLdFake(true, true, "ON", "ON")
	f.channel = true
	r := newLdRig(t, role, f)
	return r, f, ldCA(t, r)
}

func changeStmt(ca string) string {
	return "CHANGE REPLICATION SOURCE TO SOURCE_USER = '" + accountUser + "', SOURCE_PASSWORD = '" + accountPassword +
		"', SOURCE_SSL = 1, SOURCE_SSL_CA = '" + ca + "', SOURCE_SSL_VERIFY_SERVER_CERT = 1"
}

// replicaStatements are the statements of log that stop, change or start
// replication.
func replicaStatements(log []string) []string {
	var out []string
	for _, q := range log {
		for _, p := range []string{"STOP REPLICA", "CHANGE REPLICATION", "START REPLICA", "RESET REPLICA"} {
			if strings.HasPrefix(q, p) {
				out = append(out, q)
			}
		}
	}
	return out
}

func TestSetReplicationAccountRefusals(t *testing.T) {
	refused := func(t *testing.T, r *ldRig, f *ldFake, p proto.SetReplicationAccountParams, want string) {
		t.Helper()
		resp := r.dispatch("mysql.setReplicationAccount", p)
		if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams || !strings.Contains(resp.Error.Message, want) {
			t.Errorf("answer = %+v %s, want refused with %q", resp, respText(resp), want)
		}
		if sent := replicaStatements(f.logged()); len(sent) != 0 {
			t.Errorf("sent %q", sent)
		}
		if strings.Contains(respText(resp), accountPassword) {
			t.Errorf("the refusal shows the password: %s", respText(resp))
		}
	}
	t.Run("NoChannel", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		f.channel = false
		refused(t, r, f, accountParams(ca), wantP558)
	})
	for _, role := range []string{"master", "quarantined", "unassigned"} {
		t.Run("Role_"+role, func(t *testing.T) {
			r, f, ca := accountRig(t, role)
			refused(t, r, f, accountParams(ca), "mysql.setReplicationAccount ditolak")
		})
	}
	t.Run("Held", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: ldSrc, At: time.Now(), Cause: mysql.HoldCauseFound}); err != nil {
			t.Fatal(err)
		}
		refused(t, r, f, accountParams(ca), "replikasi server ini ditahan sesudah promote yang dibatalkan; "+
			"perintah mysql.setReplicationAccount tidak dijalankan")
	})
	t.Run("NoCA", func(t *testing.T) {
		r, f, _ := accountRig(t, "replica")
		refused(t, r, f, accountParams(""), "berkas CA")
		if len(f.logged()) != 0 {
			t.Errorf("statements sent before the CA check: %q", f.logged())
		}
	})
	for _, user := range []string{"dbpanel_repl", "root", "dbpanel_r0_4fa19c03", "dbpanel_r12_4fa19c03x"} {
		t.Run("User_"+user, func(t *testing.T) {
			r, f, ca := accountRig(t, "replica")
			p := accountParams(ca)
			p.User = user
			refused(t, r, f, p, fmt.Sprintf(wantP583, user))
		})
	}
	for name, password := range map[string]string{"Empty": "", "Control": "a\nb", "Long": strings.Repeat("a", 33)} {
		t.Run("Password"+name, func(t *testing.T) {
			r, f, ca := accountRig(t, "replica")
			p := accountParams(ca)
			p.Password = password
			refused(t, r, f, p, "password user replikasi")
		})
	}
	t.Run("OtherSource", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		if err := os.WriteFile(filepath.Join(r.dir, mysql.SourceFile), []byte("10.0.0.9:3306\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		refused(t, r, f, accountParams(ca), fmt.Sprintf(wantP566, "10.0.0.1:3306", "10.0.0.9:3306"))
	})
	t.Run("SQLStoppedWithUnapplied", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		f.sqlRunning, f.retrieved = "No", "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"
		refused(t, r, f, accountParams(ca), wantP584)
	})
}

func TestSetReplicationAccountStatements(t *testing.T) {
	var logs bytes.Buffer
	var bounded []string
	t.Cleanup(mysql.SetBoundedLog(func(msg string, args ...any) { bounded = append(bounded, fmt.Sprint(msg, args)) }))
	for _, c := range []struct {
		name               string
		io, sql, retrieved string
		want               func(ca string) []string
	}{
		{"Running", "Yes", "Yes", "", func(ca string) []string { return []string{stopIO, changeStmt(ca), startIO} }},
		{"Connecting", "Connecting", "Yes", "", func(ca string) []string { return []string{stopIO, changeStmt(ca), startIO} }},
		// A thread that was stopped is not started.
		{"IOStopped", "No", "Yes", "", func(ca string) []string { return []string{stopIO, changeStmt(ca)} }},
		{"BothStoppedNothingFetched", "No", "No", "", func(ca string) []string { return []string{stopIO, changeStmt(ca)} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, f, ca := accountRig(t, "replica")
			r.d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			f.ioRunning, f.sqlRunning, f.retrieved = c.io, c.sql, c.retrieved
			resp := r.dispatch("mysql.setReplicationAccount", accountParams(ca))
			rs := decode[proto.ReplicaStatus](t, resp)
			if rs.SourceHost != "10.0.0.1" || rs.SourcePort != 3306 {
				t.Errorf("status = %+v", rs)
			}
			got := replicaStatements(f.logged())
			if !slices.Equal(got, c.want(ca)) {
				t.Errorf("sent %q, want %q", got, c.want(ca))
			}
			for _, q := range got {
				if strings.Contains(q, "SOURCE_HOST") || strings.Contains(q, "SOURCE_PORT") {
					t.Errorf("%q names the source", q)
				}
			}
			// Each of them with its bound on the server.
			log := f.logged()
			for _, q := range got {
				i := slices.Index(log, q)
				before := log[:i]
				slices.Reverse(before)
				if j := firstOf(before, "SET SESSION lock_wait_timeout"); j < 0 || j > 1 {
					t.Errorf("%q sent without its bound: %q", q, f.logged())
				}
			}
			if strings.Contains(string(resp.Result), accountPassword) {
				t.Errorf("result shows the password: %s", resp.Result)
			}
		})
	}
	if !strings.Contains(logs.String(), accountUser) || strings.Contains(logs.String(), accountPassword) {
		t.Errorf("driver log: %s", logs.String())
	}
	// A CHANGE that gets no answer is logged by the bounded helper, cut
	// before the password.
	t.Run("Unanswered", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		f.hang[changeStmt(ca)] = true
		resp := r.dispatch("mysql.setReplicationAccount", accountParams(ca))
		if resp.OK || strings.Contains(respText(resp), accountPassword) {
			t.Errorf("answer = %s", respText(resp))
		}
		all := strings.Join(bounded, "\n")
		if !strings.Contains(all, "CHANGE REPLICATION SOURCE TO SOURCE_USER") || strings.Contains(all, accountPassword) {
			t.Errorf("bounded log: %s", all)
		}
	})
}

func TestSetReplicationAccountRestartsIOAfterFailure(t *testing.T) {
	// MySQL's error quotes the statement: the password is taken out.
	bad := &gomysql.MySQLError{Number: 1064, Message: "error near '" + accountPassword + "'"}
	run := func(t *testing.T, io string, failStart bool) ([]string, string) {
		t.Helper()
		r, f, ca := accountRig(t, "replica")
		f.ioRunning = io
		f.failStmt[changeStmt(ca)] = bad
		if failStart {
			f.failStmt[startIO] = &gomysql.MySQLError{Number: 1200, Message: "start gagal"}
		}
		resp := r.dispatch("mysql.setReplicationAccount", accountParams(ca))
		if resp.OK {
			t.Fatalf("answer = %+v, want the failure", resp)
		}
		text := respText(resp)
		if !strings.Contains(text, "Error 1064") || strings.Contains(text, accountPassword) {
			t.Errorf("error = %q", text)
		}
		var got []string
		for _, q := range replicaStatements(f.logged()) {
			if strings.HasPrefix(q, "CHANGE") {
				q = "CHANGE"
			}
			got = append(got, q)
		}
		return got, text
	}
	t.Run("IORan", func(t *testing.T) {
		got, text := run(t, "Yes", false)
		if want := []string{stopIO, "CHANGE", startIO}; !slices.Equal(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
		if strings.Contains(text, "START REPLICA") {
			t.Errorf("error = %q", text)
		}
	})
	t.Run("IOStopped", func(t *testing.T) {
		got, _ := run(t, "No", false)
		if want := []string{stopIO, "CHANGE"}; !slices.Equal(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
	})
	t.Run("RestartFails", func(t *testing.T) {
		_, text := run(t, "Yes", true)
		if !strings.Contains(text, wantP585) || !strings.Contains(text, "start gagal") {
			t.Errorf("error = %q", text)
		}
	})
	t.Run("StartFailsAfterChange", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		f.failStmt[startIO] = &gomysql.MySQLError{Number: 1200, Message: "start gagal"}
		text := respText(r.dispatch("mysql.setReplicationAccount", accountParams(ca)))
		if !strings.Contains(text, wantP586) || !strings.Contains(text, "start gagal") {
			t.Errorf("error = %q", text)
		}
	})
	// The applier stops while the receiver is being stopped: CHANGE would
	// discard the relay log, so it is not sent.
	t.Run("ApplierStopsMeanwhile", func(t *testing.T) {
		r, f, ca := accountRig(t, "replica")
		f.retrieved = "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"
		f.onExec = func(q string) {
			if q == stopIO {
				f.mu.Lock()
				f.sqlRunning = "No"
				f.mu.Unlock()
			}
		}
		text := respText(r.dispatch("mysql.setReplicationAccount", accountParams(ca)))
		if !strings.Contains(text, wantP584) {
			t.Errorf("error = %q", text)
		}
		if got, want := replicaStatements(f.logged()), []string{stopIO, startIO}; !slices.Equal(got, want) {
			t.Errorf("sent %q, want %q", got, want)
		}
	})
}

func TestSetReplicationAccountCutFromLog(t *testing.T) {
	got := mysql.LoggedStmt(changeStmt("/x/mysql-ca.crt"))
	if strings.Contains(got, accountPassword) || !strings.HasPrefix(got, "CHANGE REPLICATION SOURCE TO SOURCE_USER = '"+accountUser+"'") {
		t.Errorf("logged = %q", got)
	}
}
