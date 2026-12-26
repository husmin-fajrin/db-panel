package mysql_test

// Every command that logs in to another server, or hands its account to
// MySQL or a client program, refuses before anything happens unless that
// server's certificate is to be verified (P529). Nothing here goes through
// verified (verified_test.go).

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// p529For is P529 naming cmd.
func p529For(cmd string) string {
	return "perintah " + cmd + " ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini tidak " +
		"memintanya; tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi"
}

// files is the name and content of every file under each of dirs.
func files(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			out[path] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestCommandsRefuseUnverifiedSource(t *testing.T) {
	port, dials := dialCounter(t)
	t.Cleanup(mysql.SetReadPeer(func(context.Context, proto.PeerCred, time.Duration) mysql.PeerState {
		t.Error("another server was read")
		return mysql.PeerState{}
	}))

	// Each row builds its params for one way of not asking for
	// verification; ca is a good CA file of the agent.
	type unverified struct {
		name   string
		verify bool
		path   func(ca string) string
	}
	ways := []unverified{
		{"verify off", false, func(ca string) string { return ca }},
		{"no CA path", true, func(string) string { return "" }},
	}
	rows := []struct {
		name, cmd string
		ways      []unverified
		params    func(verify bool, ca string) any
	}{}
	add := func(name, cmd string, w []unverified, params func(verify bool, ca string) any) {
		rows = append(rows, struct {
			name, cmd string
			ways      []unverified
			params    func(verify bool, ca string) any
		}{name, cmd, w, params})
	}
	cred := func(verify bool, ca string) proto.PeerCred {
		return proto.PeerCred{Host: "127.0.0.1", Port: port, User: "dbpanel_cek", Password: "rahasia", Verify: verify, SSLCA: ca}
	}
	source := func(verify bool, ca string) any {
		return proto.ReplicationSourceParams{Host: "127.0.0.1", Port: port, User: "dbpanel_cek", Password: "rahasia",
			SSL: true, VerifyServerCert: verify, SSLCA: ca}
	}
	snapshot := func(verify bool, ca string) any {
		return proto.SnapshotParams{Host: "127.0.0.1", Port: port, User: "dbpanel_cek", Password: "rahasia",
			SSL: true, VerifyIdentity: verify, SSLCA: ca}
	}
	repoint := func(nm proto.PeerCred, verify bool) any {
		return proto.RepointParams{NewMaster: nm, Verify: verify, ReplUser: repointAccount, ReplPassword: replPassword}
	}
	add("configureReplication", "mysql.configureReplication", ways, source)
	add("repoint, new master", "mysql.repoint", ways, func(v bool, ca string) any { return repoint(cred(v, ca), true) })
	add("repoint, channel", "mysql.repoint", ways[:1], func(_ bool, ca string) any { return repoint(cred(true, ca), false) })
	add("dumpFrom", "mysql.dumpFrom", ways, snapshot)
	add("cloneFrom", "mysql.cloneFrom", ways, snapshot)
	add("lockForPromote", "mysql.lockForPromote", ways, func(v bool, ca string) any {
		return proto.LockForPromoteParams{Candidate: cred(v, ca), TimeoutSec: 600}
	})
	add("unlockPromote", "mysql.unlockPromote", ways, func(v bool, ca string) any {
		return proto.UnlockPromoteParams{Candidate: cred(v, ca)}
	})
	add("promote", "mysql.promote", ways, func(v bool, ca string) any {
		return proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: cred(v, ca), ReplPassword: newReplPassword}
	})
	add("quarantine", "mysql.quarantine", ways, func(v bool, ca string) any {
		return proto.QuarantineParams{NewMaster: cred(v, ca)}
	})
	add("leftover", "mysql.leftover", ways, func(v bool, ca string) any {
		return proto.LeftoverParams{NewMaster: cred(v, ca)}
	})
	add("startReplica", "mysql.startReplica", ways, func(v bool, ca string) any {
		c := cred(v, ca)
		return proto.StartReplicaParams{Source: &c}
	})

	for _, row := range rows {
		for _, w := range row.ways {
			t.Run(row.name+"/"+w.name, func(t *testing.T) {
				f := newLdFake(false, false, "OFF", "OFF")
				f.channel = true
				r := newLdRig(t, "replica", f)
				ca := ldCA(t, r)
				before := files(t, r.dir, r.h.dataDir)
				resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: row.cmd,
					Params: mustJSON(t, row.params(w.verify, w.path(ca)))})
				if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams || resp.Error.Message != p529For(row.cmd) {
					t.Errorf("response = %+v %+v, want bad_params %q", resp, resp.Error, p529For(row.cmd))
				}
				if got := f.logged(); len(got) != 0 {
					t.Errorf("statements sent: %q", got)
				}
				if after := files(t, r.dir, r.h.dataDir); !reflect.DeepEqual(before, after) {
					t.Errorf("files changed:\n%v\n%v", before, after)
				}
			})
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections before the refusals, want none", n)
	}
}

// TestReadPeerNeverSkipsVerification: a peer read that does not ask for
// verification reaches no server.
func TestReadPeerNeverSkipsVerification(t *testing.T) {
	const first = "perintah baca server ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini " +
		"tidak memintanya; tidak ada yang diubah."
	port, dials := dialCounter(t)
	for _, c := range []proto.PeerCred{{}, {Verify: true}, {SSLCA: "/etc/dbpanel/ca.pem"}} {
		c.Host, c.Port, c.User, c.Password = "127.0.0.1", port, "dbpanel_cek", "rahasia"
		for name, st := range map[string]mysql.PeerState{
			"ReadPeer":     mysql.ReadPeer(context.Background(), c, 2*time.Second),
			"ReadPeerSign": mysql.ReadPeerSign(context.Background(), c, 2*time.Second, "tanda"),
		} {
			if st.Reachable || st.Answered || st.Cause != "" || !strings.Contains(st.Err, first) ||
				strings.Contains(st.Err, "Perbarui panel") {
				t.Errorf("%s verify=%v ca=%q: reachable %v, answered %v (%q), err %q", name, c.Verify, c.SSLCA,
					st.Reachable, st.Answered, st.Cause, st.Err)
			}
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections, want none", n)
	}
}

// TestUndialledReadIsNotAnAnswer: the lock's read of a replica it may not
// dial neither lists it nor names it as one that answered and refused.
func TestUndialledReadIsNotAnAnswer(t *testing.T) {
	port, dials := dialCounter(t)
	cand := proto.PeerCred{Host: "10.0.0.2", Port: 3306, User: "dbpanel_cek", Password: "rahasia"}
	list, refused := mysql.ReadRefusedAtLock(context.Background(), cand, "10.0.0.2", 3306, []string{"127.0.0.1"}, []int{port})
	if len(list) != 0 || len(refused) != 0 {
		t.Errorf("list = %v, refused = %+v; want both empty", list, refused)
	}
	time.Sleep(200 * time.Millisecond)
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections, want none", n)
	}
}

// TestHandshakeProbeStillWorks: mysql.probeSource sends no login, so it
// needs no certificate.
func TestHandshakeProbeStillWorks(t *testing.T) {
	src := testmysql.Start(t, testmysql.Options{})
	source := "127.0.0.1:" + strconv.Itoa(src.Port)
	r := newPinRig(t, nil, pinDir(t, "replica", source))
	res := decode[proto.ProbeSourceResult](t, r.dispatch("mysql.probeSource", nil))
	if !res.Reachable || net.JoinHostPort(res.Host, strconv.Itoa(res.Port)) != source {
		t.Errorf("probeSource = %+v (%s)", res, fmt.Sprint(res.Err))
	}
}

// TestQuarantineRefusalKeepsLock: an old master locked for a promote whose
// candidate now takes writes gets a quarantine that does not ask for
// verification: nothing changes, it stays read-only and locked through the
// lock's expiry and a guard round that cannot read the candidate, and a
// verified quarantine still works.
func TestQuarantineRefusalKeepsLock(t *testing.T) {
	r := newLockRig(t, guardCandidateKey)
	if err := r.d.Pins().WriteLock(mysql.PromoteLock{Candidate: guardCandidateKey, Addr: guardCandidate.Host,
		Deadline: r.deadline, Nonce: rigNonce, ClaimRule: 1}); err != nil {
		t.Fatal(err)
	}
	writing := mysql.PeerState{Reachable: true, GTIDExecuted: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:1-4,\n" + r.uuid + ":1-9",
		ServerUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}
	r.peer.set(writing)
	p := proto.QuarantineParams{NewMaster: guardCandidate}
	wantLocked := func(when string) {
		t.Helper()
		var ro, sro bool
		if err := r.db.QueryRow("SELECT @@global.read_only, @@global.super_read_only").Scan(&ro, &sro); err != nil {
			t.Fatal(err)
		}
		if !ro || !sro {
			t.Errorf("%s: read_only %v, super_read_only %v; want both ON", when, ro, sro)
		}
		if _, ok, err := r.d.Pins().ReadLock(); err != nil || !ok {
			t.Errorf("%s: promote lock gone (%v, %v)", when, ok, err)
		}
		if role := r.d.Pins().Role(); role != "master" {
			t.Errorf("%s: role %q, want master", when, role)
		}
	}
	before := files(t, r.dir)
	resp := r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.quarantine", Params: mustJSON(t, p)})
	if resp.OK || resp.Error == nil || resp.Error.Message != p529For("mysql.quarantine") {
		t.Fatalf("unverified quarantine = %+v %+v", resp, resp.Error)
	}
	if after := files(t, r.dir); !reflect.DeepEqual(before, after) {
		t.Errorf("pins changed by the refused quarantine:\n%v\n%v", before, after)
	}
	wantLocked("after the refusal")

	r.peer.set(mysql.PeerState{Err: "tidak terjangkau"})
	if err := r.d.GuardTick(context.Background(), r.deadline.Add(11*time.Minute)); err != nil {
		t.Fatalf("GuardTick: %v", err)
	}
	wantLocked("after the lock's expiry and a guard round")

	r.peer.set(writing)
	res := decode[proto.QuarantineResult](t, r.dispatch("mysql.quarantine", p))
	if !res.Applied {
		t.Errorf("verified quarantine = %+v, want applied", res)
	}
	if role := r.d.Pins().Role(); role != "quarantined" {
		t.Errorf("role = %q, want quarantined", role)
	}
}
