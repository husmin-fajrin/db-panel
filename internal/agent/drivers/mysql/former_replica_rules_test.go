package mysql_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of spec section 9 (P392, P392d, P392e, P393), typed here on
// their own so that the code's copies are checked against them.
const (
	wantP392Head = "server ini bekas replika ("
	wantP392Tail = "): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; " +
		"tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server " +
		"yang sama-sama ditulis menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di " +
		"server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	wantP392dHead = "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid "
	wantP392dMid  = " lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master; panel tidak boleh menjadikan server " +
		"ini master atau membukanya untuk ditulis; tidak ada yang diubah. Jangan jadikan server ini master bila server " +
		"dengan server_uuid "
	wantP392dTail = " bisa ditulis: Anda akan punya dua master. Bila server ini memang akan menjadi master lagi, jalankan " +
		"di server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini " +
		"dari panel"
	wantP497Tail = "; panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan jadikan server ini master bila salah satu dari kedua server itu bisa ditulis: Anda akan punya dua master. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master " +
		"(perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini dari panel"
	wantP392eHead = "agent tidak bisa memastikan server ini bukan bekas replika ("
	wantP392eTail = "), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. Bila server ini memang akan menjadi master dan " +
		"tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel " +
		"agent set-role master, lalu ulangi langkah ini dari panel"
	wantP393 = "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya " +
		"untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi " +
		"dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu " +
		"jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
)

func wantP392(cause string) string { return wantP392Head + cause + wantP392Tail }
func wantP392d(uuid string) string {
	return wantP392dHead + uuid + wantP392dMid + uuid + wantP392dTail
}
func wantP392e(err error) string { return wantP392eHead + err.Error() + wantP392eTail }

// wantP515 is P515, a source pin (or a record) that proves no following;
// wantP523 is foreign GTIDs alone (E4).
func wantP515(src string) string {
	return "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber " + src + ") tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain. " +
		"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. " + foExit
}

const wantP523 = "agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, " +
	"tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. " +
	"Panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. " +
	"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + foExit

var frWhen = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const (
	frSrc      = "10.0.0.1:3306"
	frWhenText = "2026-12-01T10:00:00Z"
)

// TestEvidenceRefusalTexts: every kind of evidence has its text of spec
// section 9, character for character; no evidence has none.
func TestEvidenceRefusalTexts(t *testing.T) {
	boom := errors.New("baca status replika: boom")
	for _, c := range []struct {
		name  string
		ev    mysql.ReplicaEvidence
		want  string
		cause string
		kind  string
	}{
		{"E1", mysql.ReplicaEvidence{Kind: mysql.EvidenceSourcePin, Source: frSrc}, wantP392("sumber yang dipin " + frSrc),
			"sumber yang dipin " + frSrc, "replica"},
		{"E2", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, Source: frSrc, At: frWhen},
			wantP392("dilepas dari replika " + frSrc + " pada " + frWhenText), "dilepas dari replika " + frSrc + " pada " + frWhenText, "replica"},
		{"E2 without a source", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, At: frWhen},
			wantP392("dilepas dari replika pada " + frWhenText), "dilepas dari replika pada " + frWhenText, "replica"},
		{"E4", mysql.ReplicaEvidence{Kind: mysql.EvidenceForeignGTID}, wantP523,
			"MySQL baca-saja dan memuat transaksi dari server lain", "replica"},
		{"P392d", mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID}, wantP392d(frCandUID),
			"kunci promote yang diklaim kandidat dengan server_uuid " + frCandUID + " dilepas root", "claimed"},
		{"P497", mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID, Source: frSrc},
			wantP392dHead + frCandUID + " lalu dilepas root, dan juga tercatat sebagai replika " + frSrc + wantP497Tail,
			"kunci promote yang diklaim kandidat dengan server_uuid " + frCandUID + " dilepas root", "claimed"},
		{"P392e", mysql.ReplicaEvidence{Kind: mysql.EvidenceUnreadable, Err: boom}, wantP392e(boom), boom.Error(), "unreadable"},
		{"E3", mysql.ReplicaEvidence{Kind: mysql.EvidenceChannel}, wantP393, "", "channel"},
	} {
		got := mysql.EvidenceRefusal(c.ev)
		if got == nil {
			t.Errorf("%s: no refusal", c.name)
			continue
		}
		if got.Error() != c.want {
			t.Errorf("%s:\n%q\nwant\n%q", c.name, got.Error(), c.want)
		}
		if cause := mysql.EvidenceCause(c.ev); cause != c.cause {
			t.Errorf("%s cause = %q, want %q", c.name, cause, c.cause)
		}
		if kind := mysql.EvidenceKindName(c.ev.Kind); kind != c.kind {
			t.Errorf("%s kind = %q, want %q", c.name, kind, c.kind)
		}
	}
	if got := mysql.EvidenceRefusal(mysql.ReplicaEvidence{}); got != nil {
		t.Errorf("no evidence: refusal %q", got)
	}
	if got := mysql.EvidenceKindName(mysql.EvidenceNone); got != "" {
		t.Errorf("kind of no evidence = %q", got)
	}
}

// TestCutUTF8: the cut is on a character boundary, never beyond n bytes.
func TestCutUTF8(t *testing.T) {
	if got := mysql.CutUTF8("pendek", 300); got != "pendek" {
		t.Errorf("short text = %q", got)
	}
	s := strings.Repeat("a", 298) + "éé" // 'é' is two bytes: 298+2 = 300, then 302
	if got := mysql.CutUTF8(s, 300); got != strings.Repeat("a", 298)+"é" || len(got) != 300 {
		t.Errorf("cut at a boundary = %d bytes %q", len(got), got[len(got)-4:])
	}
	s = strings.Repeat("a", 299) + "é"
	if got := mysql.CutUTF8(s, 300); got != strings.Repeat("a", 299) || !utf8.ValidString(got) {
		t.Errorf("cut inside a character = %d bytes", len(got))
	}
}

// frCountHost counts the writes of the managed config.
type frCountHost struct {
	mysql.Host
	writes atomic.Int32
}

func (h *frCountHost) WriteConfig(content string) (string, error) {
	h.writes.Add(1)
	return h.Host.WriteConfig(content)
}

// frEvidenceCase puts one kind of evidence on a server (pin files in dir,
// MySQL state through root) and says the refusal that kind gets.
type frEvidenceCase struct {
	name  string
	setup func(t *testing.T, dir string, root *sql.DB)
	// want is the refusal text; it may read the pins (an unreadable pin's
	// error is the evidence's own).
	want func(t *testing.T, dir string) string
	kind string // OpenNeedsRootKind
	// clean undoes the MySQL state.
	clean []string
}

func frWriteRecord(t *testing.T, dir string, fr mysql.FormerReplica) {
	t.Helper()
	if err := mustPins(t, dir).WriteFormerReplica(fr); err != nil {
		t.Fatal(err)
	}
}

// frEvidenceCases are the kinds of evidence on an unassigned server, in the
// order that leaves MySQL clean for the next (E4 last: it keeps read_only).
func frEvidenceCases() []frEvidenceCase {
	return []frEvidenceCase{
		{name: "E1 source pin", kind: "unclear",
			setup: func(t *testing.T, dir string, _ *sql.DB) {
				if err := os.WriteFile(filepath.Join(dir, mysql.SourceFile), []byte(frSrc+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: func(*testing.T, string) string { return wantP515(frSrc) }},
		{name: "E2 record", kind: "replica",
			setup: func(t *testing.T, dir string, _ *sql.DB) {
				frWriteRecord(t, dir, mysql.FormerReplica{Source: frSrc, At: frWhen, Origin: mysql.OriginReplica})
			},
			want: func(*testing.T, string) string {
				return wantP392("dilepas dari replika " + frSrc + " pada " + frWhenText)
			}},
		{name: "P392d claimed lock", kind: "claimed",
			setup: func(t *testing.T, dir string, _ *sql.DB) {
				frWriteRecord(t, dir, mysql.FormerReplica{Source: "", At: frWhen, CandidateUUID: frCandUID})
			},
			want: func(*testing.T, string) string { return wantP392d(frCandUID) }},
		{name: "P392e unreadable record", kind: "unreadable",
			setup: func(t *testing.T, dir string, _ *sql.DB) {
				if err := os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte("{not json\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: func(t *testing.T, dir string) string {
				ev := mysql.ReadEvidence(context.Background(), frRootQuerier, mustPins(t, dir))
				if ev.Kind != mysql.EvidenceUnreadable || ev.Err == nil {
					t.Fatalf("evidence of the corrupt record = %+v", ev)
				}
				return wantP392e(ev.Err)
			}},
		{name: "E3 channel", kind: "channel",
			setup: func(t *testing.T, dir string, root *sql.DB) {
				execAll(t, root, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='127.0.0.1', SOURCE_PORT=1, SOURCE_USER='x', SOURCE_PASSWORD='x'")
			},
			want:  func(*testing.T, string) string { return wantP393 },
			clean: []string{"RESET REPLICA ALL"}},
		{name: "E4 foreign GTID while read-only", kind: "unclear",
			setup: func(t *testing.T, dir string, root *sql.DB) {
				c, err := root.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				for _, q := range []string{"SET GTID_NEXT='" + frOther + ":1'", "BEGIN", "COMMIT", "SET GTID_NEXT='AUTOMATIC'",
					"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"} {
					if _, err := c.ExecContext(context.Background(), q); err != nil {
						t.Fatalf("%s: %v", q, err)
					}
				}
			},
			want: func(*testing.T, string) string { return wantP523 }},
	}
}

// frRootQuerier is set by tests that need the evidence reader on the
// instance in use (see frEvidenceCase.want).
var frRootQuerier *sql.DB

func frRun(t *testing.T, clean []string, root *sql.DB) {
	t.Helper()
	execAll(t, root, clean...)
}

// TestConfigureMasterRefusedWithEvidence: on an unassigned server every
// kind of evidence refuses configure{master} with its own text before any
// config is written; configure{replica} still passes.
func TestConfigureMasterRefusedWithEvidence(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	frRootQuerier = root
	t.Cleanup(func() { frRootQuerier = nil })
	replicaChecked := false
	for _, c := range frEvidenceCases() {
		dir := pinDir(t, "", "")
		c.setup(t, dir, root)
		h := &frCountHost{Host: inst.Host()}
		r := newPinRig(t, h, dir)
		resp := r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"})
		wantRefusalText(t, c.name+": configure master", resp, c.want(t, dir))
		if n := h.writes.Load(); n != 0 {
			t.Errorf("%s: the config was written %d times by a refused configure", c.name, n)
		}
		if role := pinFile(t, dir, mysql.RoleFile); role != "" {
			t.Errorf("%s: role pin after the refusal = %q", c.name, role)
		}
		if !replicaChecked && c.name == "E1 source pin" {
			replicaChecked = true
			decode[proto.ConfigureResult](t, r.dispatch("mysql.configure", proto.ConfigureParams{Role: "replica"}))
			if role := pinFile(t, dir, mysql.RoleFile); role != "replica" {
				t.Errorf("configure replica with E1: role pin = %q, want replica", role)
			}
		}
		if len(c.clean) > 0 {
			frRun(t, c.clean, root)
		}
	}
	if !replicaChecked {
		t.Fatal("configure{replica} was not tried")
	}
}

// TestConfigureMasterWithoutEvidenceNeedsNoRoot (usability bound): a fresh
// install that never was a replica is made master by the panel alone, read-only
// or not, and a server that was promoted keeps being configured as master.
func TestConfigureMasterWithoutEvidenceNeedsNoRoot(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)

	// Read-only with an empty GTID set (E4 needs a foreign transaction).
	execAll(t, root, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	dir := pinDir(t, "", "")
	r := newPinRig(t, inst.Host(), dir)
	decode[proto.ConfigureResult](t, r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"}))
	if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
		t.Fatalf("fresh install: role pin = %q, want master", role)
	}
	// Opening a pinned master is as before.
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off on a fresh master = %+v", resp.Error)
	}

	// A fresh install, unassigned, opens writes without root.
	execAll(t, root, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	dir2 := pinDir(t, "", "")
	r2 := newPinRig(t, inst.Host(), dir2)
	if resp := r2.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off on a fresh unassigned server = %+v", resp.Error)
	}
	if ro := variable(t, root, "read_only"); ro != "OFF" {
		t.Errorf("read_only = %s after the opening", ro)
	}
}

// TestPromotedCandidateNeedsNoRoot (usability bound): a replica that a
// planned or emergency promote made master (PromoteToMaster ends both) has
// a source pin and a record behind it, and the panel still configures and
// opens it with no root step: the checks are of unassigned servers.
func TestPromotedCandidateNeedsNoRoot(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	dir := pinDir(t, "replica", frSrc)
	frWriteRecord(t, dir, mysql.FormerReplica{Source: frSrc, At: frWhen, Origin: mysql.OriginReplica})
	if err := mustPins(t, dir).PromoteToMaster(); err != nil {
		t.Fatal(err)
	}
	r := newPinRig(t, inst.Host(), dir)
	decode[proto.ConfigureResult](t, r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"}))
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off on a promoted candidate = %+v", resp.Error)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
		t.Errorf("role = %q", role)
	}
}

// roFake is a MySQL for the opening of writes: it answers the evidence
// statements and counts, per connection, every statement it is sent.
type roFake struct {
	mu      sync.Mutex
	nextID  int
	log     []roStmt
	channel bool
}

type roStmt struct {
	conn int
	q    string
}

func (f *roFake) stmts() []roStmt {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]roStmt(nil), f.log...)
}

type roHost struct {
	mysql.Host
	db *sql.DB
}

func (h roHost) Open(context.Context) (*sql.DB, error) { return h.db, nil }

func (f *roFake) host(t *testing.T) roHost {
	db := sql.OpenDB(roConnector{f})
	t.Cleanup(func() { db.Close() })
	return roHost{db: db}
}

type roConnector struct{ f *roFake }

func (c roConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.nextID++
	return &roConn{f: c.f, id: c.f.nextID}, nil
}
func (c roConnector) Driver() driver.Driver { return nil }

type roConn struct {
	f  *roFake
	id int
}

func (c *roConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c *roConn) Close() error                        { return nil }

// ResetSession ends the connection after each use of the pool, so a query
// that the code sends on the pool never shares a connection with the next.
func (c *roConn) ResetSession(context.Context) error { return driver.ErrBadConn }
func (c *roConn) Begin() (driver.Tx, error)          { return nil, errors.New("tx unsupported") }

func (c *roConn) note(q string) {
	c.f.mu.Lock()
	c.f.log = append(c.f.log, roStmt{c.id, q})
	c.f.mu.Unlock()
}

func (c *roConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.note(q)
	return driver.RowsAffected(0), nil
}

func (c *roConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.note(q)
	one := func(v driver.Value) driver.Rows { return &frRows{cols: []string{"v"}, rows: [][]driver.Value{{v}}} }
	switch q {
	case mysql.OwnIDQuery:
		// The lifted write's session id and server run (63ec3f2).
		return &frRows{cols: []string{"id", "uuid", "boot"}, rows: [][]driver.Value{{int64(c.id), "fake-uuid", int64(1000)}}}, nil
	case "SHOW REPLICA STATUS":
		if c.f.channel {
			return &frRows{cols: []string{"Replica_IO_State", "Source_Host", "Source_Port"}, rows: [][]driver.Value{{"", "10.0.0.1", int64(3306)}}}, nil
		}
		return &frRows{cols: []string{"Replica_IO_State", "Source_Host", "Source_Port"}}, nil
	case "SELECT @@global.read_only":
		return one(int64(1)), nil
	case "SELECT @@global.gtid_executed":
		return one(""), nil
	case "SELECT @@global.server_uuid":
		return one(frSelf), nil
	}
	return one(int64(0)), nil // the count of binlog dump threads
}

// TestSetReadOnlyOffRefusedWithEvidenceSameConn: setReadOnly{off} on an
// unassigned server reads the evidence on the one connection that then runs
// OpenWrites, and the refusal comes before any statement that changes
// anything; without evidence it opens as before.
func TestSetReadOnlyOffRefusedWithEvidenceSameConn(t *testing.T) {
	isOpen := func(q string) bool { return strings.HasPrefix(q, "SET PERSIST") }

	// E3 refuses, with nothing sent that changes a flag.
	f := &roFake{channel: true}
	r := newPinRig(t, f.host(t), pinDir(t, "", ""))
	wantRefusalText(t, "setReadOnly off with a channel", r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}), wantP393)
	for _, s := range f.stmts() {
		if isOpen(s.q) {
			t.Errorf("a refused opening sent %q", s.q)
		}
	}

	// E1 refuses; the evidence statements ran on one connection.
	f = &roFake{}
	r = newPinRig(t, f.host(t), pinDir(t, "", frSrc))
	wantRefusalText(t, "setReadOnly off with a source pin", r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}),
		wantP515(frSrc))
	evConn, countConn := 0, 0
	for _, s := range f.stmts() {
		if strings.Contains(s.q, "information_schema.processlist") {
			countConn = s.conn // refuseOnSource, on the pool
		}
		if isOpen(s.q) {
			t.Errorf("a refused opening sent %q", s.q)
		}
		if strings.HasPrefix(s.q, "SHOW REPLICA STATUS") || strings.HasPrefix(s.q, "SELECT @@global.") {
			if evConn == 0 {
				evConn = s.conn
			}
			if s.conn != evConn {
				t.Errorf("evidence statement %q ran on connection %d, the first on %d", s.q, s.conn, evConn)
			}
		}
	}
	if evConn == 0 {
		t.Error("no evidence was read")
	}
	if evConn == countConn {
		t.Errorf("the evidence was read on the pool's connection %d, not on the one taken for OpenWrites", evConn)
	}

	// No evidence: it opens, and the evidence was read on the connection
	// that sent OpenWrites, before it.
	f = &roFake{}
	r = newPinRig(t, f.host(t), pinDir(t, "", ""))
	if resp := r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !resp.OK {
		t.Fatalf("setReadOnly off without evidence = %+v", resp.Error)
	}
	status, open, last := 0, 0, 0
	for i, s := range f.stmts() {
		switch {
		case s.q == "SHOW REPLICA STATUS":
			status = s.conn
			last = i
		case strings.HasPrefix(s.q, "SET PERSIST super_read_only = OFF"):
			open = s.conn
			if i < last {
				t.Errorf("OpenWrites at statement %d before the evidence at %d", i, last)
			}
		}
	}
	if status == 0 || open == 0 || status != open {
		t.Errorf("evidence read on connection %d, OpenWrites sent on %d; want the same", status, open)
	}
}

// TestClaimRoleRereadsFilesUnderMu: the claim that pins the role re-reads
// E1 and E2 under the lock of the pins, so a record written after the
// handler's check (a concurrent releaseRole or resetReplica) still refuses.
func TestClaimRoleRereadsFilesUnderMu(t *testing.T) {
	// The claim itself.
	dir := pinDir(t, "", "")
	p := mustPins(t, dir)
	if err := p.ClaimRole("master"); err != nil {
		t.Fatalf("claimRole master without evidence = %v", err)
	}
	if role := pinFile(t, dir, mysql.RoleFile); role != "master" {
		t.Fatalf("role = %q", role)
	}
	for _, c := range []struct {
		name  string
		setup func(dir string)
		want  string
	}{
		{"E2", func(dir string) {
			frWriteRecord(t, dir, mysql.FormerReplica{Source: frSrc, At: frWhen, Origin: mysql.OriginReplica})
		},
			wantP392("dilepas dari replika " + frSrc + " pada " + frWhenText)},
		{"E1", func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, mysql.SourceFile), []byte(frSrc+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, wantP515(frSrc)},
	} {
		dir := pinDir(t, "", "")
		p := mustPins(t, dir)
		_ = p.Role() // loaded before the evidence appears, as in the handler
		c.setup(dir)
		err := p.ClaimRole("master")
		var pe *commands.ParamError
		if !errors.As(err, &pe) || pe.Msg != c.want {
			t.Errorf("%s: claimRole master = %v, want the refusal %q", c.name, err, c.want)
		}
		if role := pinFile(t, dir, mysql.RoleFile); role != "" {
			t.Errorf("%s: a role pin was written: %q", c.name, role)
		}
		// replica is still claimed.
		if err := p.ClaimRole("replica"); err != nil {
			t.Errorf("%s: claimRole replica = %v", c.name, err)
		}
	}
}

// frLogs is a logger that keeps its lines.
func frLogs() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug})), &b
}

// TestBootstrapNoMasterPinWithEvidence: a master hint pins nothing on a
// server with evidence of a former replica (the snapshot's own fields and
// the files), and says why once; without evidence it pins as before.
func TestBootstrapNoMasterPinWithEvidence(t *testing.T) {
	masterSnap := proto.HealthSnapshot{MySQLOK: true, LogBin: true, ReadOnly: true, ServerUUID: frSelf, GTIDExecuted: frSelf + ":1-3"}
	foreign := masterSnap
	foreign.GTIDExecuted = frOther + ":1-5"
	writable := foreign
	writable.ReadOnly = false
	down := masterSnap
	down.MySQLOK = false

	for _, c := range []struct {
		name  string
		snap  proto.HealthSnapshot
		setup func(dir string)
		want  string // role pin
		cause string // in the log line
	}{
		{"no evidence", masterSnap, func(string) {}, "master", ""},
		{"foreign GTID, read-only (E4)", foreign, func(string) {}, "", "MySQL baca-saja dan memuat transaksi dari server lain"},
		{"foreign GTID, writable", writable, func(string) {}, "master", ""},
		{"replication channel (E3)", func() proto.HealthSnapshot {
			c := masterSnap
			c.Replica = &proto.ReplicaStatus{SourceHost: "10.0.0.1"}
			return c
		}(), func(string) {}, "", "channel"},
		{"source pin (E1)", masterSnap, func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, mysql.SourceFile), []byte(frSrc+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "", "cause=" + frSrc},
		{"record (E2)", masterSnap, func(dir string) {
			frWriteRecord(t, dir, mysql.FormerReplica{Source: frSrc, At: frWhen, Origin: mysql.OriginReplica})
		}, "", "dilepas dari replika " + frSrc},
		{"unreadable record", masterSnap, func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte("{not json\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "", mysql.FormerReplicaFile},
	} {
		dir := pinDir(t, "", "")
		c.setup(dir)
		p := mustPins(t, dir)
		lg, buf := frLogs()
		p.SetLogger(lg)
		for i := 0; i < 2; i++ { // the monitor reads again every round
			if err := p.Bootstrap("master", c.snap); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		if got := pinFile(t, dir, mysql.RoleFile); got != c.want {
			t.Errorf("%s: role pin = %q, want %q", c.name, got, c.want)
		}
		lines := 0
		for _, ln := range strings.Split(buf.String(), "\n") {
			if strings.Contains(ln, "not pinned master") {
				lines++
				if c.cause != "" && !strings.Contains(ln, c.cause) {
					t.Errorf("%s: log line %q does not name the cause %q", c.name, ln, c.cause)
				}
			}
		}
		wantLines := 0
		if c.cause != "" {
			wantLines = 1
		}
		if lines != wantLines {
			t.Errorf("%s: %d log lines about the refusal, want %d:\n%s", c.name, lines, wantLines, buf.String())
		}
	}

	// A MySQL that did not answer is not read as a server without evidence;
	// Bootstrap pins nothing then, as before.
	dir := pinDir(t, "", "")
	p := mustPins(t, dir)
	if err := p.Bootstrap("master", down); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "" {
		t.Errorf("MySQL down: role pin = %q", got)
	}

	// The replica hint is not touched by the rule.
	dir = pinDir(t, "", frSrc)
	p = mustPins(t, dir)
	replica := proto.HealthSnapshot{MySQLOK: true, LogBin: true, Replica: &proto.ReplicaStatus{SourceHost: "10.0.0.1"}}
	if err := p.Bootstrap("replica", replica); err != nil {
		t.Fatal(err)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "replica" {
		t.Errorf("replica hint with a source pin: role pin = %q, want replica", got)
	}
}

// TestStatusOpenNeedsRoot: mysql.status always says whether the server
// needs root before it may be opened (spec 5.5): "" and no kind without
// evidence, else the refusal text the agent would print, cut to 650 bytes,
// with its kind.
func TestStatusOpenNeedsRoot(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	frRootQuerier = root
	t.Cleanup(func() { frRootQuerier = nil })

	read := func(dir string) (proto.MySQLStatus, string) {
		t.Helper()
		r := newPinRig(t, inst.Host(), dir)
		resp := r.dispatch("mysql.status", nil)
		if !resp.OK {
			t.Fatalf("mysql.status = %+v", resp.Error)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(resp.Result, &raw); err != nil {
			t.Fatal(err)
		}
		var st proto.MySQLStatus
		if err := json.Unmarshal(resp.Result, &st); err != nil {
			t.Fatal(err)
		}
		return st, string(raw["open_needs_root"])
	}

	// No evidence: "" is sent, never nil.
	st, rawField := read(pinDir(t, "", ""))
	if st.OpenNeedsRoot == nil || *st.OpenNeedsRoot != "" || st.OpenNeedsRootKind != "" || rawField != `""` {
		t.Errorf("without evidence: open_needs_root = %v (raw %s), kind %q; want \"\" and no kind", st.OpenNeedsRoot, rawField, st.OpenNeedsRootKind)
	}

	for _, c := range frEvidenceCases() {
		dir := pinDir(t, "", "")
		c.setup(t, dir, root)
		st, _ := read(dir)
		want := c.want(t, dir) // short causes: not cut (TestOpenNeedsRootKeepsTheExit has the cut)
		if st.OpenNeedsRoot == nil || *st.OpenNeedsRoot != want || !utf8.ValidString(*st.OpenNeedsRoot) || len(*st.OpenNeedsRoot) > 650 {
			t.Errorf("%s: open_needs_root = %v\nwant %q", c.name, st.OpenNeedsRoot, want)
		}
		if st.OpenNeedsRootKind != c.kind {
			t.Errorf("%s: kind = %q, want %q", c.name, st.OpenNeedsRootKind, c.kind)
		}
		if len(c.clean) > 0 {
			frRun(t, c.clean, root)
		}
	}

	// Only an unassigned server counts: a replica has its source pin and
	// is no case for the gate.
	st, _ = read(pinDir(t, "replica", frSrc))
	if st.OpenNeedsRoot == nil || *st.OpenNeedsRoot != "" || st.OpenNeedsRootKind != "" {
		t.Errorf("a replica: open_needs_root = %v, kind %q; want \"\"", st.OpenNeedsRoot, st.OpenNeedsRootKind)
	}
}

// P429 of spec section 9 (revision 16), typed here on its own.
const (
	wantP429Head   = "MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin karena "
	wantP429Mid    = "; MySQL di server ini "
	wantP429Exit   = "Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	wantP429Exit3d = "Jangan jadikan server ini master bila server dengan server_uuid " + frCandUID + " bisa ditulis. " +
		"Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel"
	wantP429Exit3e = "Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. " + wantP429Exit
	wantNone       = "tidak ada"
)

// openFromHost fails every Open from the nth on.
type openFromHost struct {
	mysql.Host
	n     int
	calls atomic.Int32
}

func (h *openFromHost) Open(ctx context.Context) (*sql.DB, error) {
	if int(h.calls.Add(1)) >= h.n {
		return nil, errors.New("dial unix: connection refused")
	}
	return h.Host.Open(ctx)
}

// TestClaimRoleRaceAnswersP429: evidence that appears after the handler's
// check, while the config is being written, makes claimRole refuse. The
// answer is P429 in the form of the evidence's kind, with the read-only
// state read then (stored values only while persisted_globals_load is ON,
// in the order they were stored), never P392's "tidak ada yang diubah", and
// no role pin.
func TestClaimRoleRaceAnswersP429(t *testing.T) {
	race := func(h mysql.Host, write func(dir string)) (proto.Response, string) {
		dir := pinDir(t, "", "")
		r := newPinRig(t, h, dir)
		restore := mysql.SetWriteConfigHook(func(string) error {
			write(dir)
			return nil
		})
		defer restore()
		resp := r.dispatch("mysql.configure", proto.ConfigureParams{Role: "master"})
		return resp, pinFile(t, dir, mysql.RoleFile)
	}
	record := func(dir string) {
		frWriteRecord(t, dir, mysql.FormerReplica{Source: frSrc, At: frWhen, Origin: mysql.OriginReplica})
	}
	cause := "dilepas dari replika " + frSrc + " pada " + frWhenText
	replica1 := "server ini ternyata bekas replika (" + cause + ")"
	none := wantNone
	sources := func(sr, ssr, cr, csr string) string {
		return "baca-saja sekarang, tetapi akan bisa ditulis sesudah MySQL dinyalakan ulang (nilai tersimpan read_only=" + sr +
			", super_read_only=" + ssr + "; konfigurasi MySQL read_only=" + cr + ", super_read_only=" + csr + ")"
	}

	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	for _, c := range []struct {
		name  string
		setup []string
		state string
	}{
		{"writable", []string{"SET GLOBAL super_read_only = OFF", "SET GLOBAL read_only = OFF"},
			"bisa ditulis sekarang (read_only=OFF, super_read_only=OFF)"},
		{"read-only now, writable after a restart", []string{"SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON"},
			sources(none, none, none, none)},
		{"read-only also after a restart", []string{"SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON"},
			"baca-saja, juga sesudah MySQL dinyalakan ulang"},
		// Stored read_only=OFF over super_read_only=ON: stored super first,
		// MySQL starts OFF/OFF; stored read_only first, ON/ON.
		{"stored super first", []string{"SET PERSIST_ONLY super_read_only = ON", "SET PERSIST_ONLY read_only = OFF"},
			sources("OFF", "ON", none, none)},
		{"stored read_only first", []string{"SET PERSIST_ONLY read_only = OFF", "SET PERSIST_ONLY super_read_only = ON"},
			"baca-saja, juga sesudah MySQL dinyalakan ulang"},
	} {
		execAll(t, root, c.setup...)
		resp, role := race(inst.Host(), record)
		wantRefusalText(t, c.name, resp, wantP429Head+replica1+wantP429Mid+c.state+". "+wantP429Exit)
		if role != "" {
			t.Errorf("%s: role pin = %q", c.name, role)
		}
	}

	// persisted_globals_load OFF: stored values are not read at start.
	off := testmysql.Start(t, testmysql.Options{ExtraArgs: []string{"--persisted-globals-load=OFF"}})
	execAll(t, rootDB(t, off), "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	resp, role := race(off.Host(), record)
	wantRefusalText(t, "persisted_globals_load OFF", resp, wantP429Head+replica1+wantP429Mid+
		"baca-saja sekarang, tetapi akan bisa ditulis sesudah MySQL dinyalakan ulang (persisted_globals_load OFF; konfigurasi MySQL read_only=tidak ada, super_read_only=tidak ada). "+wantP429Exit)
	if role != "" {
		t.Errorf("persisted_globals_load OFF: role pin = %q", role)
	}

	// The other kinds of evidence read again, each with its own form.
	state := "baca-saja, juga sesudah MySQL dinyalakan ulang"
	execAll(t, root, "SET PERSIST read_only = ON", "SET PERSIST super_read_only = ON")
	resp, role = race(inst.Host(), func(dir string) {
		frWriteRecord(t, dir, mysql.FormerReplica{At: frWhen, CandidateUUID: frCandUID})
	})
	wantRefusalText(t, "claimed", resp, wantP429Head+"server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid "+frCandUID+
		" lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master"+wantP429Mid+state+". "+wantP429Exit3d)
	if role != "" {
		t.Errorf("claimed: role pin = %q", role)
	}
	third := "Jangan membuang data server ini, dan jangan memakainya untuk aplikasi, sebelum data kedua server diperiksa. " + wantP429Exit
	resp, _ = race(inst.Host(), func(dir string) {
		frWriteRecord(t, dir, mysql.FormerReplica{At: frWhen, Source: frSrc, Origin: mysql.OriginOldMaster, ReplacedBy: frSrc})
	})
	wantRefusalText(t, "old master", resp, wantP429Head+"server ini ternyata bekas master; sesudah itu server "+frSrc+
		" menjadi master, dan keduanya mungkin masing-masing memuat data yang tidak ada di yang lain"+wantP429Mid+state+". "+third)
	resp, _ = race(inst.Host(), func(dir string) { frWriteRecord(t, dir, mysql.FormerReplica{At: frWhen, Source: frSrc}) })
	wantRefusalText(t, "unmarked record", resp, wantP429Head+"agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber "+
		frSrc+") tidak menyebutnya"+wantP429Mid+state+". "+third)
	resp, role = race(inst.Host(), func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, mysql.FormerReplicaFile), []byte("{not json\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if resp.OK || resp.Error == nil || !strings.HasPrefix(resp.Error.Message, wantP429Head+"agent tidak bisa memastikan server ini bukan bekas replika (") ||
		!strings.HasSuffix(resp.Error.Message, ")"+wantP429Mid+state+". "+wantP429Exit3e) || role != "" {
		t.Errorf("unreadable: %+v, role %q", resp, role)
	}

	// The state cannot be read: the third open fails.
	resp, role = race(&openFromHost{Host: inst.Host(), n: 3}, record)
	if resp.OK || resp.Error == nil || !strings.HasPrefix(resp.Error.Message, wantP429Head+replica1+wantP429Mid+"tidak bisa dipastikan (") ||
		!strings.HasSuffix(resp.Error.Message, "connection refused). "+wantP429Exit) || role != "" {
		t.Errorf("unreadable state: %+v, role %q", resp, role)
	}
}

// TestOpenNeedsRootKeepsTheExit (R222, R226): OpenNeedsRoot is at most 650 bytes
// of valid UTF-8, and only the cause is cut (marked with an ellipsis): every
// form, with the longest cause, keeps its whole exit sentence, P393's SQL
// included.
func TestOpenNeedsRootKeepsTheExit(t *testing.T) {
	long := strings.Repeat("é", 700)
	longSrc := strings.Repeat("h", 500) + ":3306"
	for _, c := range []struct {
		name  string
		ev    mysql.ReplicaEvidence
		exits []string
		cut   bool
	}{
		{"E1", mysql.ReplicaEvidence{Kind: mysql.EvidenceSourcePin, Source: longSrc}, []string{wantP392Tail}, true},
		{"E2", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, Source: longSrc, At: frWhen}, []string{wantP392Tail}, true},
		{"E4", mysql.ReplicaEvidence{Kind: mysql.EvidenceForeignGTID, Origin: mysql.OriginUnclear}, []string{foExit}, false},
		{"P514", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, Source: frSrc, Origin: mysql.OriginOldMaster, ReplacedBy: longSrc}, []string{foExit}, true},
		{"P514 short", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, Source: frSrc, Origin: mysql.OriginOldMaster, ReplacedBy: frSrc}, []string{foExit}, false},
		{"P515", mysql.ReplicaEvidence{Kind: mysql.EvidenceSourcePin, Source: longSrc, Origin: mysql.OriginUnclear}, []string{foExit}, true},
		{"P515 short", mysql.ReplicaEvidence{Kind: mysql.EvidenceRecord, Source: "server-pengganti.rs.example:3306", Origin: mysql.OriginUnclear}, []string{foExit}, false},
		{"P392d", mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID}, []string{wantP392dTail}, false},
		{"P497", mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID, Source: longSrc}, []string{wantP497Tail}, true},
		{"P497 short", mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID, Source: frSrc}, []string{wantP497Tail}, false},
		{"P392e", mysql.ReplicaEvidence{Kind: mysql.EvidenceUnreadable, Err: errors.New(long)}, []string{wantP392eTail}, true},
		{"E3", mysql.ReplicaEvidence{Kind: mysql.EvidenceChannel}, []string{wantP393}, false},
	} {
		text, kind := mysql.OpenNeedsRoot(c.ev)
		if len(text) > 650 || !utf8.ValidString(text) || kind != mysql.EvidenceKindOf(c.ev) {
			t.Errorf("%s: %d bytes, valid %v, kind %q", c.name, len(text), utf8.ValidString(text), kind)
		}
		for _, e := range c.exits {
			if !strings.HasSuffix(text, e) {
				t.Errorf("%s: the text does not end with its exit sentence %q:\n%q", c.name, e, text)
			}
		}
		if c.cut && !strings.Contains(text, "…") {
			t.Errorf("%s: a cut cause is not marked with an ellipsis: %q", c.name, text)
		}
		if !c.cut && strings.Contains(text, "…") {
			t.Errorf("%s: a short text was cut: %q", c.name, text)
		}
	}
	if text, kind := mysql.OpenNeedsRoot(mysql.ReplicaEvidence{}); text != "" || kind != "" {
		t.Errorf("no evidence: %q, %q", text, kind)
	}
}

// TestSnapshotOpenNeedsRoot (plan 5b-3d Task 5): the periodic report carries
// the evidence mysql.status does (the panel's gate reads it without a
// call): "" without evidence, the same text and kind for each evidence kind,
// "" on a replica, and nothing (nil) while MySQL does not answer.
func TestSnapshotOpenNeedsRoot(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	root := rootDB(t, inst)
	frRootQuerier = root
	t.Cleanup(func() { frRootQuerier = nil })

	read := func(dir string) proto.HealthSnapshot {
		t.Helper()
		d, _ := healthDriver(inst)
		d.PinDir = dir
		d.Register(commands.NewRegistry())
		s := d.Snapshot(context.Background())
		if !s.MySQLOK {
			t.Fatalf("snapshot: MySQLOK false (%s)", s.MySQLError)
		}
		return s
	}

	s := read(pinDir(t, "", ""))
	if s.OpenNeedsRoot == nil || *s.OpenNeedsRoot != "" || s.OpenNeedsRootKind != "" {
		t.Errorf("without evidence: open_needs_root = %v, kind %q; want \"\"", s.OpenNeedsRoot, s.OpenNeedsRootKind)
	}
	for _, c := range frEvidenceCases() {
		dir := pinDir(t, "", "")
		c.setup(t, dir, root)
		s := read(dir)
		want := c.want(t, dir)
		if s.OpenNeedsRoot == nil || *s.OpenNeedsRoot != want || s.OpenNeedsRootKind != c.kind {
			t.Errorf("%s: report says %v kind %q\nwant %q kind %q", c.name, s.OpenNeedsRoot, s.OpenNeedsRootKind, want, c.kind)
		}
		if len(c.clean) > 0 {
			frRun(t, c.clean, root)
		}
	}
	s = read(pinDir(t, "replica", frSrc))
	if s.OpenNeedsRoot == nil || *s.OpenNeedsRoot != "" || s.OpenNeedsRootKind != "" {
		t.Errorf("a replica: open_needs_root = %v, kind %q; want \"\"", s.OpenNeedsRoot, s.OpenNeedsRootKind)
	}

	// MySQL not answering: nothing to say, which the panel reads as an agent
	// that cannot tell (its gate then judges by the source pin alone).
	d := &mysql.Driver{PinDir: pinDir(t, "", ""), Sys: probe.RealSystem()}
	d.Register(commands.NewRegistry())
	if s := d.Snapshot(context.Background()); s.MySQLOK || s.OpenNeedsRoot != nil {
		t.Errorf("without MySQL: MySQLOK=%v open_needs_root=%v, want false and nil", s.MySQLOK, s.OpenNeedsRoot)
	}
}
