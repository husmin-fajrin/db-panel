package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/config"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql/testmysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/probe"
)

// The texts as the spec fixes them (section 9), written out here so that a
// change to the code's own constants is caught.
const (
	testP394 = "Server ini bekas replika (%s): datanya salinan master lain. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi."
	// testP394Unreadable is P394 with the first sentence of P392e.
	testP394Unreadable = "Agent tidak bisa memastikan server ini bukan bekas replika (%v). Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi."
	testP496           = "Server ini juga tercatat sebagai replika %[1]s. Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. Jangan lanjutkan sebelum memastikan %[1]s tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri."
	testP394d          = "Kunci promote server ini pernah diklaim kandidat dengan server_uuid %[1]s, lalu dilepas root; kandidat itu mungkin sudah menjadi master. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server dengan server_uuid %[1]s bisa ditulis, Anda akan punya dua master dan datanya bercabang tanpa bisa disatukan lagi. Sebelum itu, masuklah sendiri ke setiap server yang mungkin menjadi kandidat, hentikan agent di sana (sudo systemctl stop dbpanel-agent), lalu jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan lanjutkan bila ada server dengan server_uuid %[1]s yang menjawab 0 di salah satu angka, atau yang tidak bisa Anda periksa dan tidak bisa Anda pastikan mati. Sesudah server ini dibuka atau Anda memutuskan tidak membukanya, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
	testP411           = "Perhatian: master lama %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya."
	testP412           = "Replikasi masih dikonfigurasi di server ini. Sesudah perintah ini panel boleh membuka server ini untuk ditulis walau replikasi masih dikonfigurasi; tulisan dari aplikasi dan dari master lama lalu bercampur. Hentikan dulu replikasinya (STOP REPLICA; RESET REPLICA ALL; sebagai root MySQL) kecuali Anda tahu mengapa tidak."
	// The forms for a record that does not say whether this server was a
	// replica or an old master (P519, P521, P522).
	testP519 = "Agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber %s) tidak menyebutnya. " +
		"Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data server ini, " +
		"dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi."
	testP521 = "Server ini juga tercatat dengan sumber %[1]s. Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. " +
		"Jangan lanjutkan sebelum memastikan %[1]s tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri."
	testP522 = "Perhatian: server %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya."
	testP438 = "replikasi masih dikonfigurasi di server ini"
	// P524 (foreign GTIDs) and P525 (a channel) without proof of a copy.
	testSetRoleTailOther = "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. " +
		"Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. " +
		"Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi."
	testP524 = "Agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, " +
		"tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + testSetRoleTailOther
	testP525 = "Replikasi masih dikonfigurasi di server ini, tetapi agent tidak bisa memastikan datanya hanya salinan: " +
		"replikasi bisa diatur juga di bekas master, yang bisa memuat data yang tidak ada di server lain. " +
		"Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. " + testSetRoleTailOther

	testCandidate = "11111111-2222-3333-4444-555555555555"
)

// realProbeSourceGreeting is the probe the agent runs; every test gets one
// that finds no greeting, so that no test dials a pinned address.
var realProbeSourceGreeting = probeSourceGreeting

func init() {
	probeSourceGreeting = func(context.Context, string, int) error { return errors.New("no greeting (test)") }
}

// stubProbe replaces the greeting probe; calls counts how often it ran.
func stubProbe(t *testing.T, answers bool) *int {
	t.Helper()
	calls := new(int)
	old := probeSourceGreeting
	probeSourceGreeting = func(ctx context.Context, host string, port int) error {
		*calls++
		if answers {
			return nil
		}
		return errors.New("no greeting (test)")
	}
	t.Cleanup(func() { probeSourceGreeting = old })
	return calls
}

// stubNoMysqldInstalled makes set-role see a server with no MySQL installed:
// only the files can hold evidence.
func stubNoMysqldInstalled(t *testing.T) {
	t.Helper()
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return nil, mysql.ErrNoMysqld })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return nil, mysql.ErrNoMysqld }
	t.Cleanup(func() { cliMySQLHost = old })
}

// writeRecord writes the former-replica record (E2) into dir.
func writeRecord(t *testing.T, dir string, fr mysql.FormerReplica) {
	t.Helper()
	p, err := mysql.LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WriteFormerReplica(fr); err != nil {
		t.Fatal(err)
	}
}

// askedScreen is the stdout of a question answered "tidak": C1, the text
// (P411 and P394 and the rest), the question and the refusal.
func askedScreen(t *testing.T, was, text string) string {
	t.Helper()
	return setRoleScreen(t, was, "master", text)
}

var recordAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// proveReplica adds to dir the record of a server that did follow src, as
// configured replication or a seen channel leaves it: only that makes its
// data a copy.
func proveReplica(t *testing.T, dir, src string) string {
	t.Helper()
	writeRecord(t, dir, mysql.FormerReplica{Source: src, At: recordAt, Origin: mysql.OriginReplica})
	return dir
}

// TestSetRoleMasterAsksP394WithEvidence: with evidence of a former replica
// set-role master asks with P394 in place of C5 (also when no MySQL follows
// anything), once for every kind of evidence the files can hold.
func TestSetRoleMasterAsksP394WithEvidence(t *testing.T) {
	stubNoMysqldInstalled(t)
	stubProbe(t, false)
	for _, c := range []struct {
		name  string
		was   string
		setup func(t *testing.T, dir string)
		text  string
	}{
		{"E1 source pin on a replica", "replica", func(t *testing.T, dir string) { proveReplica(t, dir, "10.0.0.1:3306") },
			fmt.Sprintf(testP394, "sumber yang dipin 10.0.0.1:3306")},
		{"E1 source pin on unassigned", "unassigned", func(t *testing.T, dir string) {
			writePinFiles(t, dir, map[string]string{mysql.SourceFile: "10.0.0.1:3306\n"})
			proveReplica(t, dir, "10.0.0.1:3306")
		}, fmt.Sprintf(testP394, "sumber yang dipin 10.0.0.1:3306")},
		{"E2 record on unassigned", "unassigned", func(t *testing.T, dir string) {
			writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt, Origin: mysql.OriginReplica})
		}, fmt.Sprintf(testP394, "dilepas dari replika 10.9.9.9:3306 pada 2026-12-01T10:00:00Z")},
		{"E2 record without the mark on unassigned", "unassigned", func(t *testing.T, dir string) {
			writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt})
		}, fmt.Sprintf(testP519, "10.9.9.9:3306")},
		{"unreadable record", "unassigned", func(t *testing.T, dir string) {
			writePinFiles(t, dir, map[string]string{mysql.FormerReplicaFile: "bukan json\n"})
		}, ""}, // text checked by prefix below
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := roleDir(t, c.was)
			c.setup(t, dir)
			code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
			if c.text != "" {
				if want := askedScreen(t, c.was, c.text); code != 1 || out != want {
					t.Errorf("code %d, stdout %q, stderr %q; want 1 and stdout %q", code, out, errOut, want)
				}
			} else if !strings.Contains(out, "Agent tidak bisa memastikan server ini bukan bekas replika (") ||
				!strings.Contains(out, "). Setelah perintah ini: server ini dipin sebagai master") || !strings.HasSuffix(out, askText+cancelledText+"\n") {
				t.Errorf("code %d, stdout %q; want the unreadable form of P394 and the question", code, out)
			}
			if pinnedRole(t, dir) != c.was {
				t.Errorf("role %q after refusing, want %s", pinnedRole(t, dir), c.was)
			}
			if strings.Contains(out, "masih menjawab") {
				t.Errorf("P411 printed without a greeting: %q", out)
			}
			if strings.Contains(out, "Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Perintah ini tidak menghentikan replikasi: bila") {
				t.Errorf("C5 printed in place of P394: %q", out)
			}
			if code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir); code != 0 || pinnedRole(t, dir) != "master" {
				t.Errorf("ya: code %d, stderr %q, role %q; want 0, master", code, errOut, pinnedRole(t, dir))
			}
		})
	}
}

// TestSetRoleMasterP411OnlyWhenGreeted: P411 is printed before P394 only
// when a source pin exists and the probe of it was answered.
func TestSetRoleMasterP411OnlyWhenGreeted(t *testing.T) {
	stubNoMysqldInstalled(t)
	t.Run("answered", func(t *testing.T) {
		calls := stubProbe(t, true)
		dir := proveReplica(t, roleDir(t, "replica"), "10.0.0.1:3306")
		code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		want := askedScreen(t, "replica", fmt.Sprintf(testP411, "10.0.0.1:3306")+"\n"+fmt.Sprintf(testP394, "sumber yang dipin 10.0.0.1:3306"))
		if code != 1 || out != want || *calls != 1 {
			t.Errorf("code %d, stdout %q, stderr %q, probes %d; want 1, stdout %q, 1 probe", code, out, errOut, *calls, want)
		}
	})
	t.Run("not answered", func(t *testing.T) {
		calls := stubProbe(t, false)
		dir := roleDir(t, "replica")
		_, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if strings.Contains(out, "masih menjawab") || *calls != 1 {
			t.Errorf("stdout %q, probes %d; want no P411 after 1 probe", out, *calls)
		}
	})
	t.Run("no source pin", func(t *testing.T) {
		calls := stubProbe(t, true)
		dir := roleDir(t, "unassigned")
		writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt})
		_, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if strings.Contains(out, "masih menjawab") || *calls != 0 {
			t.Errorf("stdout %q, probes %d; want no P411 and no probe without a source pin", out, *calls)
		}
	})
}

// TestSetRoleMasterP392dForm (N3): a claimed lock released by root asks the
// P392d form, which names the candidate's server_uuid and not "master
// lama"; without a source there is nothing to probe and no P411.
func TestSetRoleMasterP392dForm(t *testing.T) {
	stubNoMysqldInstalled(t)
	calls := stubProbe(t, true)
	dir := roleDir(t, "unassigned")
	writeRecord(t, dir, mysql.FormerReplica{At: recordAt, CandidateUUID: testCandidate})
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	want := askedScreen(t, "unassigned", fmt.Sprintf(testP394d, testCandidate))
	if code != 1 || out != want || *calls != 0 {
		t.Errorf("code %d, stdout %q, stderr %q, probes %d; want 1, stdout %q, no probe", code, out, errOut, *calls, want)
	}
	if strings.Contains(out, "Server ini bekas replika") || strings.Contains(out, "master lama itu") {
		t.Errorf("the P392d form names a former master: %q", out)
	}
}

// TestSetRoleMasterClaimedNamesLastSource: old master M, claimed by C, was
// rebuilt as a replica of C, followed the next master D and was detached. The
// question names C's server_uuid and D, and warns that D still answers. The
// rebuild marked the record; one that an older agent rebuilt has no mark, so
// D is named and probed all the same, but not called its former master.
func TestSetRoleMasterClaimedNamesLastSource(t *testing.T) {
	stubNoMysqldInstalled(t)
	const d = "10.0.0.4:3306"
	for _, c := range []struct {
		name     string
		rebuilt  mysql.RecordOrigin
		greeted  string
		recorded string
	}{
		{"marked by the rebuild", mysql.OriginReplica, testP411, testP496},
		{"no mark", mysql.OriginUnmarked, testP522, testP521},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := stubProbe(t, true)
			dir := roleDir(t, "unassigned")
			writeRecord(t, dir, mysql.FormerReplica{At: recordAt, CandidateUUID: testCandidate, Origin: c.rebuilt})
			writePinFiles(t, dir, map[string]string{mysql.SourceFile: d + "\n"})
			writeRecord(t, dir, mysql.FormerReplica{Source: d, At: recordAt, Origin: mysql.OriginReplica}) // mysql.releaseRole
			code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
			want := askedScreen(t, "unassigned", fmt.Sprintf(c.greeted, d)+"\n"+fmt.Sprintf(testP394d, testCandidate)+" "+fmt.Sprintf(c.recorded, d))
			if code != 1 || out != want || *calls != 1 {
				t.Errorf("code %d, stdout %q, stderr %q, probes %d; want 1, stdout %q, 1 probe", code, out, errOut, *calls, want)
			}
		})
	}
}

// TestSetRoleMasterYaSkips: --ya asks nothing and probes nothing, with
// evidence as without.
func TestSetRoleMasterYaSkips(t *testing.T) {
	stubNoMysqldInstalled(t)
	calls := stubProbe(t, true)
	dir := roleDir(t, "replica")
	code, out, errOut := runSetRole("", "set-role", "master", "--dir", dir, "--ya")
	if code != 0 || pinnedRole(t, dir) != "master" || strings.Contains(out, askText) || strings.Contains(out, "bekas replika") || *calls != 0 {
		t.Errorf("code %d, stdout %q, stderr %q, role %q, probes %d; want 0, master, no question, no probe", code, out, errOut, pinnedRole(t, dir), *calls)
	}
}

// TestSetRoleMasterProbeBounded: a source that accepts the connection and
// never greets holds set-role for at most the 5 s bound.
func TestSetRoleMasterProbeBounded(t *testing.T) {
	stubNoMysqldInstalled(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	old := probeSourceGreeting
	probeSourceGreeting = realProbeSourceGreeting
	t.Cleanup(func() { probeSourceGreeting = old })
	dir := roleDir(t, "replica")
	writePinFiles(t, dir, map[string]string{mysql.SourceFile: ln.Addr().String() + "\n"})
	proveReplica(t, dir, ln.Addr().String())
	start := time.Now()
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("set-role took %v, want at most 6 s", d)
	}
	if code != 1 || strings.Contains(out, "masih menjawab") || !strings.Contains(out, "sumber yang dipin "+ln.Addr().String()) {
		t.Errorf("code %d, stdout %q, stderr %q; want the question without P411", code, out, errOut)
	}
}

// TestSetRoleMasterRemovesFormerReplica: a "ya" pins master and removes the
// record (E2), so the evidence is gone afterwards.
func TestSetRoleMasterRemovesFormerReplica(t *testing.T) {
	stubNoMysqldInstalled(t)
	stubProbe(t, false)
	dir := roleDir(t, "unassigned")
	writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt})
	code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir)
	if _, err := os.Stat(filepath.Join(dir, mysql.FormerReplicaFile)); code != 0 || pinnedRole(t, dir) != "master" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("code %d, stderr %q, role %q, record stat error %v; want 0, master, no record", code, errOut, pinnedRole(t, dir), err)
	}
}

// TestSetRoleMasterFormerReplicaRemoveFailsP335: the record cannot be
// removed (a directory with a file in it stands in its place): the role is
// master, the text is P335 with the cause, exit 1.
func TestSetRoleMasterFormerReplicaRemoveFailsP335(t *testing.T) {
	stubNoMysqldInstalled(t)
	stubProbe(t, false)
	dir := roleDir(t, "unassigned")
	rec := filepath.Join(dir, mysql.FormerReplicaFile)
	if err := os.MkdirAll(filepath.Join(rec, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runSetRole("", "set-role", "master", "--dir", dir, "--ya")
	if code != 1 || pinnedRole(t, dir) != "master" || !strings.HasPrefix(errOut, "Peran server ini sudah master, tetapi") || !strings.Contains(errOut, rec) {
		t.Errorf("code %d, role %q, stderr %q; want 1, master and P335 naming %s", code, pinnedRole(t, dir), errOut, rec)
	}
}

// TestSetRoleMasterEvidenceText: the pieces for E3 (P412 after P394, its
// cause P438), E4 and unreadable evidence.
func TestSetRoleMasterEvidenceText(t *testing.T) {
	e3 := mysql.ReplicaEvidence{Kind: mysql.EvidenceChannel}
	if got, want := setRoleEvidenceText(e3, false), fmt.Sprintf(testP394, testP438)+" "+testP412; got != want {
		t.Errorf("E3 = %q, want %q", got, want)
	}
	e3.Source = "10.0.0.1:3306"
	if got, want := setRoleEvidenceText(e3, true), fmt.Sprintf(testP411, "10.0.0.1:3306")+"\n"+fmt.Sprintf(testP394, testP438)+" "+testP412; got != want {
		t.Errorf("E3 with a greeting = %q, want %q", got, want)
	}
	e3.Origin = mysql.OriginUnclear
	if got, want := setRoleEvidenceText(e3, true), fmt.Sprintf(testP522, "10.0.0.1:3306")+"\n"+testP525+" "+testP412; got != want {
		t.Errorf("E3 without proof = %q, want %q", got, want)
	}
	e4 := mysql.ReplicaEvidence{Kind: mysql.EvidenceForeignGTID, Origin: mysql.OriginUnclear}
	if got := setRoleEvidenceText(e4, false); got != testP524 {
		t.Errorf("E4 = %q, want %q", got, testP524)
	}
	if got := setRoleEvidenceText(mysql.ReplicaEvidence{Kind: mysql.EvidenceNone}, false); got != "" {
		t.Errorf("no evidence = %q, want empty", got)
	}
	un := mysql.ReplicaEvidence{Kind: mysql.EvidenceUnreadable, Err: errors.New("baca read_only: x")}
	if got, want := setRoleEvidenceText(un, false), fmt.Sprintf(testP394Unreadable, "baca read_only: x"); got != want {
		t.Errorf("unreadable = %q, want %q", got, want)
	}
	// A claimed lock without a source names no master: no P411.
	cl := mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: testCandidate}
	if got, want := setRoleEvidenceText(cl, true), fmt.Sprintf(testP394d, testCandidate); got != want {
		t.Errorf("claimed = %q, want %q", got, want)
	}
	cl.Source = "10.9.9.9:3306"
	if got, want := setRoleEvidenceText(cl, false), fmt.Sprintf(testP394d, testCandidate)+" "+fmt.Sprintf(testP496, cl.Source); got != want {
		t.Errorf("claimed with a source = %q, want %q", got, want)
	}
}

// TestSetRoleMasterP412WithChannel (real mysqld): a replication channel that
// still exists adds P412 to P394, also on an unassigned server; "ya" still
// pins master (the command never refuses). Its source pin is greeted.
func TestSetRoleMasterP412WithChannel(t *testing.T) {
	inst := testmysql.Start(t, testmysql.Options{})
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return noMysqldHost(t.TempDir()), nil })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return inst.Host(), nil }
	t.Cleanup(func() { cliMySQLHost = old })
	calls := stubProbe(t, true)
	db, err := sql.Open("mysql", inst.DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CHANGE REPLICATION SOURCE TO SOURCE_HOST='10.0.0.1', SOURCE_PORT=3306, SOURCE_USER='dbpanel_repl'"); err != nil {
		t.Fatal(err)
	}
	dir := roleDir(t, "unassigned")
	writePinFiles(t, dir, map[string]string{mysql.SourceFile: "10.0.0.1:3306\n"})
	code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	want := askedScreen(t, "unassigned", fmt.Sprintf(testP522, "10.0.0.1:3306")+"\n"+testP525+" "+testP412)
	if code != 1 || out != want || *calls != 1 || pinnedRole(t, dir) != "unassigned" {
		t.Errorf("code %d, stdout %q, stderr %q, probes %d; want 1, stdout %q, 1 probe", code, out, errOut, *calls, want)
	}
	copyText := fmt.Sprintf(testP411, "10.0.0.1:3306") + "\n" + fmt.Sprintf(testP394, testP438) + " " + testP412
	for name, proved := range map[string]struct{ was, dir, more string }{
		"a channel on a server pinned replica": {"replica", roleDir(t, "replica"), ""},
		// The record's source is named too (P496), as for any record.
		"the record says it followed": {"unassigned", proveReplica(t, roleDir(t, "unassigned"), "10.0.0.1:3306"),
			" " + fmt.Sprintf(testP496, "10.0.0.1:3306")},
	} {
		writePinFiles(t, proved.dir, map[string]string{mysql.SourceFile: "10.0.0.1:3306\n"})
		_, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", proved.dir)
		if want := askedScreen(t, proved.was, copyText+proved.more); out != want {
			t.Errorf("%s: stdout %q, stderr %q; want %q", name, out, errOut, want)
		}
	}
	if code, _, errOut := runSetRole("ya\n", "set-role", "master", "--dir", dir); code != 0 || pinnedRole(t, dir) != "master" {
		t.Errorf("ya: code %d, stderr %q, role %q; want 0, master", code, errOut, pinnedRole(t, dir))
	}
}

// downMySQLHost is a MySQL that is installed but not running.
func stubMySQLDown(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	cnf := filepath.Join(tmp, "my.cnf")
	h := mysql.NewHost(mysql.Layout{ConfigFile: cnf, ConfigFiles: []string{cnf}, Socket: filepath.Join(tmp, "mysql.sock")}, nil, nil, probe.RealSystem(), nil)
	stubLayoutHost(t, func(config.Config) (mysql.Host, error) { return h, nil })
	old := cliMySQLHost
	cliMySQLHost = func(string) (mysql.Host, error) { return h, nil }
	t.Cleanup(func() { cliMySQLHost = old })
}

// TestSetRoleMasterMySQLDownKeepsFileEvidence (re-review N-1): with MySQL
// down the files are still read. A claimed lock keeps the P392d form; a
// source pin is named (P411 when it greets) with MySQL's cause added; no
// file evidence gives the unreadable form.
func TestSetRoleMasterMySQLDownKeepsFileEvidence(t *testing.T) {
	stubMySQLDown(t)
	const cause = "MySQL tidak bisa dibuka: "
	t.Run("claimed lock", func(t *testing.T) {
		calls := stubProbe(t, true)
		dir := roleDir(t, "unassigned")
		writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt, CandidateUUID: testCandidate, Origin: mysql.OriginReplica})
		code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if want := askedScreen(t, "unassigned", fmt.Sprintf(testP411, "10.9.9.9:3306")+"\n"+fmt.Sprintf(testP394d, testCandidate)+" "+fmt.Sprintf(testP496, "10.9.9.9:3306")); code != 1 || out != want || *calls != 1 {
			t.Errorf("code %d, stdout %q, stderr %q, probes %d; want 1 and the P392d form %q", code, out, errOut, *calls, want)
		}
	})
	t.Run("source pin greeted", func(t *testing.T) {
		stubProbe(t, true)
		dir := proveReplica(t, roleDir(t, "replica"), "10.0.0.1:3306")
		code, out, errOut := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if code != 1 || !strings.Contains(out, fmt.Sprintf(testP411, "10.0.0.1:3306")+"\n") ||
			!strings.Contains(out, "Server ini bekas replika (sumber yang dipin 10.0.0.1:3306; "+cause) || !strings.HasSuffix(out, askText+cancelledText+"\n") {
			t.Errorf("code %d, stdout %q, stderr %q; want P411, the pin named and MySQL's cause", code, out, errOut)
		}
	})
	t.Run("record without a pin names no master", func(t *testing.T) {
		calls := stubProbe(t, true)
		dir := roleDir(t, "unassigned")
		writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt, Origin: mysql.OriginReplica})
		_, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if !strings.Contains(out, "Server ini bekas replika (dilepas dari replika 10.9.9.9:3306 pada 2026-12-01T10:00:00Z; "+cause) || strings.Contains(out, "masih menjawab") || *calls != 0 {
			t.Errorf("stdout %q, probes %d; want the record named with MySQL's cause and no P411", out, *calls)
		}
	})
	t.Run("record without the mark", func(t *testing.T) {
		calls := stubProbe(t, true)
		dir := roleDir(t, "unassigned")
		writeRecord(t, dir, mysql.FormerReplica{Source: "10.9.9.9:3306", At: recordAt})
		code, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if code != 1 || !strings.Contains(out, fmt.Sprintf(testP519, "10.9.9.9:3306")+" MySQL di server ini tidak bisa diperiksa ("+cause) ||
			!strings.HasSuffix(out, askText+cancelledText+"\n") || strings.Contains(out, "masih menjawab") || *calls != 0 {
			t.Errorf("code %d, stdout %q, probes %d; want the source named, MySQL's cause and the question", code, out, *calls)
		}
	})
	t.Run("no files", func(t *testing.T) {
		stubProbe(t, true)
		dir := roleDir(t, "unassigned")
		_, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
		if !strings.Contains(out, "\nAgent tidak bisa memastikan server ini bukan bekas replika ("+cause) {
			t.Errorf("stdout %q; want the unreadable form", out)
		}
	})
}

// setRoleSteps runs the commands one after the other, each answered "ya",
// and answers what the last one, "set-role master" answered "tidak", asks.
func setRoleSteps(t *testing.T, dir string, steps ...[]string) string {
	t.Helper()
	for _, args := range steps {
		if code, out, errOut := runSetRole("ya\n", append(args, "--dir", dir)...); code != 0 {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	_, out, _ := runSetRole("tidak\n", "set-role", "master", "--dir", dir)
	return out
}

// Whatever command root ran in between, the masters this server followed are
// named before it becomes a master: the source pin leaves only after its
// address is on record.
func TestSetRoleMasterNamesEveryDroppedSource(t *testing.T) {
	const d, e, g = "10.0.0.4:3306", "10.0.0.5:3306", "10.0.0.6:3306"
	unassigned := []string{"set-role", "unassigned"}
	for _, tc := range []struct {
		name, role string
		claimed    bool
		steps      [][]string
		want       []string
	}{
		// M, claimed by C, rebuilt as its replica, follows D.
		{"claimed, unassigned", "replica", true, [][]string{unassigned}, []string{testCandidate, d}},
		{"unassigned", "replica", false, [][]string{unassigned}, []string{d}},
		{"quarantined, unassigned", "quarantined", true, [][]string{unassigned}, []string{testCandidate, d}},
		{"set-source", "replica", false, [][]string{{"set-source", e}}, []string{d, e}},
		{"set-source twice, unassigned", "replica", true, [][]string{{"set-source", e}, {"set-source", g}, unassigned},
			[]string{testCandidate, d, e, g}},
		{"unassigned, another source, unassigned", "replica", false,
			[][]string{{"set-source", e}, unassigned, {"set-role", "replica"}, {"set-source", g}}, []string{d, g}},
		{"back to quarantined", "replica", true, [][]string{{"set-source", e}, {"set-role", "quarantined"}},
			[]string{testCandidate, d, e}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubNoMysqldInstalled(t)
			calls := stubProbe(t, true)
			dir := roleDir(t, tc.role)
			if tc.claimed {
				writeRecord(t, dir, mysql.FormerReplica{At: recordAt, CandidateUUID: testCandidate})
			}
			writePinFiles(t, dir, map[string]string{mysql.SourceFile: d + "\n"})
			out := setRoleSteps(t, dir, tc.steps...)
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("set-role master does not name %s: %q", w, out)
				}
			}
			if tc.claimed && strings.HasSuffix(tc.name, "unassigned") && *calls == 0 {
				t.Error("no recorded master was probed (P411)")
			}
		})
	}
}

// A source pin that cannot be read is not no source: the record says that an
// unknown master was followed. A record that cannot be written keeps the pins.
func TestSetRoleUnassignedNeverLosesTheSource(t *testing.T) {
	stubNoMysqldInstalled(t)
	stubProbe(t, false)
	dir := roleDir(t, "replica")
	writePinFiles(t, dir, map[string]string{mysql.SourceFile: "bukan alamat\n"})
	if out := setRoleSteps(t, dir, []string{"set-role", "unassigned"}); !strings.Contains(out, "alamatnya tidak terbaca") {
		t.Errorf("an unreadable source pin left no trace: %q", out)
	}

	dir = roleDir(t, "replica")
	const d = "10.0.0.4:3306"
	writePinFiles(t, dir, map[string]string{mysql.SourceFile: d + "\n", mysql.FormerReplicaFile: "{rusak"})
	for _, args := range [][]string{{"set-role", "unassigned"}, {"set-source", "10.0.0.5:3306"}} {
		code, _, errOut := runSetRole("ya\n", append(args, "--dir", dir)...)
		if code != 1 || !strings.Contains(errOut, d) || !strings.Contains(errOut, "sudo mv ") {
			t.Errorf("%v beside an unreadable record: code %d, stderr %q; want refused with the address and the exit", args, code, errOut)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, mysql.SourceFile)); strings.TrimSpace(string(b)) != d {
			t.Errorf("%v: source pin = %q, want it kept", args, b)
		}
	}
}
