package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestLoadRuleP431BothForms: what the agent changed is told in the OK
// answer, character for character: the first form with the flags as they
// were (and "; juga sesudah ..." only when the stored values changed
// too), the second when only the stored values changed; nothing when the
// server was locked already.
func TestLoadRuleP431BothForms(t *testing.T) {
	const cmd = "mysql.configureReplication"
	cases := []struct {
		name        string
		ro, sro     bool
		stRO, stSRO string
		want        string
	}{
		{"OFF/OFF stored OFF", false, false, "OFF", "OFF", wantP431(cmd, "OFF", "OFF", true)},
		{"ON/OFF nothing stored", true, false, "", "", wantP431(cmd, "ON", "OFF", true)},
		{"ON/OFF stored ON/ON", true, false, "ON", "ON", wantP431(cmd, "ON", "OFF", false)},
		{"ON/ON stored OFF", true, true, "OFF", "OFF", fmt.Sprintf(wantP431Stored, cmd)},
		{"ON/ON stored ON", true, true, "ON", "ON", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newLdFake(c.ro, c.sro, c.stRO, c.stSRO)
			r := newLdRig(t, "unassigned", f)
			rs := decode[proto.ReplicaStatus](t, r.dispatch(cmd, loadCommands[0].params))
			if rs.Warning != c.want {
				t.Errorf("warning = %q, want\n%q", rs.Warning, c.want)
			}
		})
	}
}

// TestBootsLocked: the after-restart reading needs both flags ON.
func TestBootsLocked(t *testing.T) {
	for _, c := range []struct {
		name    string
		load    bool
		ro, sro string
		files   [][2]string
		want    bool
	}{
		{"stored ON/ON", true, "ON", "ON", nil, true},
		{"stored OFF/OFF over a file's ON", true, "OFF", "OFF", [][2]string{{"ON", "ON"}}, false},
		{"stored sro ON alone locks both", true, "", "ON", nil, true},
		{"stored ro ON alone is not enough", true, "ON", "", nil, false},
		{"stored ro ON over a file's sro ON", true, "ON", "", [][2]string{{"", "ON"}}, true},
		{"stored ro OFF beside sro ON: order unknown", true, "OFF", "ON", nil, false},
		{"globals load OFF ignores stored", false, "ON", "ON", [][2]string{{"", ""}}, false},
		{"globals load OFF, file sro ON", false, "OFF", "OFF", [][2]string{{"", "ON"}}, true},
		{"one of two readings not locked", false, "", "", [][2]string{{"", "ON"}, {"ON", ""}}, false},
		{"nothing at all", true, "", "", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := mysql.BootsLocked(c.load, c.ro, c.sro, c.files); got != c.want {
				t.Errorf("BootsLocked = %v, want %v", got, c.want)
			}
		})
	}
}

// openUnassigned is mysql.setReadOnly off, as the panel's open sends it.
func (r *ldRig) openUnassigned() proto.Response {
	return r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false})
}

// TestMuatBukaMuOrders: a load and an opener on one server never
// interleave. Load first: the opener waits until the source is pinned and
// then meets the evidence (it is refused, and opens nothing). Opener
// first: the load waits until the opening is finished and then locks the
// server again.
func TestMuatBukaMuOrders(t *testing.T) {
	t.Run("load first", func(t *testing.T) {
		f := newLdFake(false, false, "OFF", "OFF")
		r := newLdRig(t, "unassigned", f)
		var once sync.Once
		var opener proto.Response
		done := make(chan struct{})
		restore := mysql.SetLoadHook(func(stage string) {
			if stage != "locked" {
				return
			}
			once.Do(func() {
				go func() { opener = r.openUnassigned(); close(done) }()
				select {
				case <-done:
					t.Error("the opener ran between the lock and the claim")
				case <-time.After(300 * time.Millisecond):
				}
				if f.count("SET PERSIST super_read_only = OFF") != 0 {
					t.Error("the opener sent OpenWrites between the lock and the claim")
				}
			})
		})
		defer restore()
		if resp := r.dispatch("mysql.configureReplication", loadCommands[0].params); !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the opener never finished")
		}
		if opener.OK {
			t.Errorf("the opener was let through after the load claimed its source")
		}
		if f.count("SET PERSIST super_read_only = OFF") != 0 {
			t.Error("the opener opened a server that a load had claimed")
		}
		if ro, sro, _, _ := f.flags(); !ro || !sro {
			t.Errorf("flags = %v/%v, want ON/ON", ro, sro)
		}
	})
	t.Run("opener first", func(t *testing.T) {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "unassigned", f)
		var once sync.Once
		var load proto.Response
		done := make(chan struct{})
		f.onExec = func(q string) {
			if q != "SET PERSIST super_read_only = OFF" {
				return
			}
			once.Do(func() {
				go func() { load = r.dispatch("mysql.configureReplication", loadCommands[0].params); close(done) }()
				select {
				case <-done:
					t.Error("the load ran inside the opener")
				case <-time.After(300 * time.Millisecond):
				}
			})
		}
		if resp := r.openUnassigned(); !resp.OK {
			t.Fatalf("open = %+v", resp.Error)
		}
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the load never finished")
		}
		if !load.OK {
			t.Fatalf("load = %+v", load.Error)
		}
		rs := decode[proto.ReplicaStatus](t, load)
		if rs.Warning == "" {
			t.Error("a load after an open locked the server without saying so (P431)")
		}
		if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
			t.Errorf("flags after the load = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
		}
	})
	t.Run("waiting honours the context", func(t *testing.T) {
		f := newLdFake(false, false, "OFF", "OFF")
		r := newLdRig(t, "unassigned", f)
		release := make(chan struct{})
		var once sync.Once
		started := make(chan struct{})
		restore := mysql.SetLoadHook(func(stage string) {
			once.Do(func() { close(started); <-release })
		})
		defer restore()
		go r.dispatch("mysql.configureReplication", loadCommands[0].params)
		<-started
		ctxResp := make(chan proto.Response, 1)
		go func() {
			ctx, cancel := ctxTimeout(200 * time.Millisecond)
			defer cancel()
			ctxResp <- r.reg.Dispatch(ctx, proto.Request{ID: "2", Cmd: "mysql.setReadOnly", Params: mustJSON(t, proto.ReadOnlyParams{On: false})})
		}()
		select {
		case resp := <-ctxResp:
			if resp.OK {
				t.Error("an opener that waited past its context succeeded")
			}
		case <-time.After(5 * time.Second):
			t.Error("an opener did not give up when its context ended")
		}
		close(release)
		if n := f.count("SET PERSIST super_read_only = OFF"); n != 0 {
			t.Errorf("the opener that gave up sent %d open statements", n)
		}
	})
}

// TestMuatBukaMuNotInSharedConfigureReplication: the shared
// ConfigureReplication (repoint calls it under promoteMu) and repoint
// itself never take muatBukaMu or run the load rule.
func TestMuatBukaMuNotInSharedConfigureReplication(t *testing.T) {
	fset := token.NewFileSet()
	for file, fn := range map[string]string{"replication.go": "ConfigureReplication", "repoint.go": "repoint"} {
		af, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range af.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name.Name != fn {
				continue
			}
			found = true
			ast.Inspect(fd, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "muatBukaMu" || id.Name == "lockLoadOpen" || id.Name == "lockBeforeLoad") {
					t.Errorf("%s uses %s", fn, id.Name)
				}
				return true
			})
		}
		if !found {
			t.Errorf("%s not found in %s", fn, file)
		}
	}
	// And on a replica with a channel, repoint is not refused by the rule.
	f := newLdFake(true, true, "ON", "ON")
	f.channel = true
	r := newLdRig(t, "replica", f)
	resp := r.dispatch("mysql.repoint", proto.RepointParams{NewMaster: proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: "rahasia"},
		ReplUser: "dbpanel_r12_4fa19c03", ReplPassword: "rahasia"})
	if !resp.OK && resp.Error != nil && strings.Contains(resp.Error.Message, "tidak bisa dipastikan baca-saja") {
		t.Errorf("repoint got P430: %s", resp.Error.Message)
	}
}

// TestLoadRuleAgentRestartBeforeClaim: the agent dies between the lock
// and the source claim. The server stays locked, no source is pinned and
// no channel exists; the next agent finds it locked, sends nothing and
// loads.
func TestLoadRuleAgentRestartBeforeClaim(t *testing.T) {
	f := newLdFake(false, false, "OFF", "OFF")
	r := newLdRig(t, "unassigned", f)
	restore := mysql.SetLoadHook(func(stage string) { panic("agent died") })
	func() {
		defer func() { _ = recover() }()
		defer restore()
		r.dispatch("mysql.configureReplication", loadCommands[0].params)
	}()
	restore()
	if got := pinFile(t, r.dir, mysql.SourceFile); got != "" {
		t.Errorf("source pin after the death = %q, want none", got)
	}
	if f.count("CHANGE REPLICATION SOURCE") != 0 {
		t.Error("a channel was configured before the claim")
	}
	if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
		t.Errorf("flags after the death = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
	}
	// The next agent run, on the same files.
	reg2 := commands.NewRegistry()
	d2 := &mysql.Driver{Host: r.h, PinDir: r.dir, LiftLock: r.lift, Jobs: r.d.Jobs}
	d2.Register(reg2)
	before := len(f.persists())
	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()
	resp := reg2.Dispatch(ctx, proto.Request{ID: "1", Cmd: "mysql.configureReplication", Params: mustJSON(t, verified(t, r.h, loadCommands[0].params))})
	if !resp.OK {
		t.Fatalf("configureReplication after the restart = %+v", resp.Error)
	}
	if len(f.persists()) != before {
		t.Errorf("the next agent sent lock statements to a locked server: %q", f.persists()[before:])
	}
	if got := pinFile(t, r.dir, mysql.SourceFile); got != ldSrc {
		t.Errorf("source pin = %q, want %q", got, ldSrc)
	}
}

func ctxTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// TestLockWarningSurvivesLaterFailure: a command that locked this server
// (P431) and failed after that says both; the warning's place in the result
// is gone with the result.
func TestLockWarningSurvivesLaterFailure(t *testing.T) {
	t.Run("configureReplication", func(t *testing.T) {
		f := newLdFake(false, false, "OFF", "OFF")
		// The filter statement comes after the lock and the source.
		var filter string
		probe := newLdFake(false, false, "OFF", "OFF")
		if resp := newLdRig(t, "unassigned", probe).dispatch("mysql.configureReplication", loadCommands[0].params); !resp.OK {
			t.Fatalf("configureReplication = %+v", resp.Error)
		}
		for _, q := range probe.logged() {
			if strings.HasPrefix(q, "CHANGE REPLICATION FILTER") {
				filter = q
			}
		}
		if filter == "" {
			t.Fatalf("no filter statement in %q", probe.logged())
		}
		f.failStmt[filter] = errors.New("ditolak server")
		r := newLdRig(t, "unassigned", f)
		resp := r.dispatch("mysql.configureReplication", loadCommands[0].params)
		want := wantP431("mysql.configureReplication", "OFF", "OFF", true)
		if resp.OK || !strings.Contains(resp.Error.Message, "ditolak server") || !strings.HasSuffix(resp.Error.Message, ". "+want) {
			t.Errorf("answer = %+v; want the failure, then %q", resp.Error, want)
		}
	})
	t.Run("restart, a managed option not in effect", func(t *testing.T) {
		f := newLdFake(false, false, "OFF", "OFF")
		r := newLdRig(t, "replica", f)
		r.h.setOptions(t, "read_only = OFF")
		r.h.onRestart = func() {}
		resp := r.dispatch("mysql.restart", nil)
		if resp.OK || !strings.Contains(resp.Error.Message, "pengaturan dbpanel belum berlaku") ||
			!strings.Contains(resp.Error.Message, "server ini dikunci baca-saja penuh sebelum mysql.restart") {
			t.Errorf("answer = %+v; want the failure and P431", resp.Error)
		}
	})
}
