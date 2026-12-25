package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// superReadOnly is how an agent passes on MySQL's refusal of a write.
const superReadOnly = "buat akun 'dbpanel_x'@'10.0.0.2': Error 1290 (HY000): The MySQL server is running with the " +
	"--super-read-only option so it cannot execute this statement"

var errSkipGrantTables = &commands.ParamError{Msg: "buat akun: Error 1290 (HY000): The MySQL server is running " +
	"with the --skip-grant-tables option so it cannot execute this statement"}

func wantReadOnlyStep(t *testing.T, got string) {
	t.Helper()
	const want = "Akun untuk replika belum bisa dibuat di master db-master: MySQL di sana sedang hanya-baca (dikunci, " +
		"misalnya oleh promote terencana), jadi menolak perubahan akun. Belum ada data yang diubah. Buat dulu master itu " +
		"bisa ditulis lagi: bila ada promote yang belum selesai, buka halaman pekerjaannya dan ikuti pilihan yang " +
		"ditampilkan di sana; bila tidak ada, tekan tombol Buka kunci master di halaman master db-master. Bila tombol itu " +
		"menolak atau tidak ada, administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, " +
		"hanya sesudah memastikan tidak ada server lain yang sudah atau akan menjadi master: bila ada kandidat promote, " +
		"MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati. Sesudah itu tekan Ulangi; bila " +
		"Ulangi ditolak, mulai lagi pekerjaannya."
	if got != want {
		t.Fatalf("error = %q", got)
	}
}

func wantReadOnlyCause(t *testing.T, got string) {
	t.Helper()
	const want = "Pekerjaan di replica1 berhenti karena akun replikasi atau alamatnya belum bisa dipakai di master " +
		"db-master. Sebab: MySQL di master db-master sedang hanya-baca sehingga akun tidak bisa dibuat di sana; buat dulu " +
		"master itu bisa ditulis lewat halaman master itu atau halaman pekerjaan promote-nya; bila panel menolak, " +
		"administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan tidak " +
		"ada server lain yang sudah atau akan menjadi master (MySQL di kandidat promote terbaca baca-saja di servernya " +
		"sendiri, atau host-nya mati). Perbaiki sebabnya, lalu tekan Ulangi."
	if got != want {
		t.Fatalf("error = %q", got)
	}
}

// A master that refuses writes cannot take an account: each kind of copy job
// ends with that in words, before its target is changed.
func TestCopyJobOnReadOnlyMaster(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		m.fail("mysql.ensureReplicaAccount", superReadOnly)
		wantReadOnlyStep(t, e.failedIn(e.startCreate(m, r), "Buat akun replikasi").Error)
		wantUntouched(t, r)
	})
	t.Run("resync", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.resyncReplica(topo, []proto.DatabaseInfo{{Name: "a"}}, "a")
		m.fail("mysql.ensureReplicaAccount", superReadOnly)
		wantReadOnlyStep(t, e.failedIn(e.startResync(r, "a"), "Buat akun replikasi").Error)
		wantUntouched(t, r)
	})
	t.Run("rebuild", func(t *testing.T) {
		g := rebuildRig(t)
		g.c.fail("mysql.ensureReplicaAccount", superReadOnly)
		g.c.reply("mysql.dropReplicaAccount", proto.DropReplicaAccountResult{})
		id, err := g.startRebuild()
		if err != nil {
			t.Fatal(err)
		}
		j := g.e.failedIn(id, "Buat akun replikasi")
		if !strings.Contains(j.Error, "sedang hanya-baca") || !strings.Contains(j.Error, "Belum ada data yang diubah.") ||
			strings.Contains(j.Error, "1290") {
			t.Fatalf("error = %q", j.Error)
		}
		wantUntouched(t, g.m)
	})
	t.Run("add databases", func(t *testing.T) {
		e := newEnv(t)
		m, topo := e.readyMaster("db-master")
		r := e.followingReplica(topo, "a")
		m.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", ServerID: 1, ServerUUID: masterUUID,
			ReadOnly: true, SuperReadOnly: true})
		id, err := e.r.StartAddDatabases(context.Background(), r.id, []string{"b"})
		if err != nil {
			t.Fatal(err)
		}
		wantReadOnlyStep(t, e.failedIn(id, "Menunggu replika menyusul").Error)
		wantUntouched(t, r)
		if r.count("mysql.setReplicationFilter") != 0 {
			t.Errorf("replica changed: %v", r.cmds(0))
		}
	})
	// The master locked after the account step: the copy's own account is
	// refused, and the text claims nothing about the target.
	t.Run("at the copy", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		m.fail("mysql.createDumpUser", superReadOnly)
		id := e.startCreate(m, r)
		wantReadOnlyCause(t, e.failedIn(id, "Salin data").Error)
		// The account of the cut-off attempt cannot be dropped either.
		m.fail("mysql.dropUser", superReadOnly)
		e.retry(id)
		wantReadOnlyCause(t, e.failedIn(id, "Salin data").Error)
	})
	// Another option under the same error number keeps the agent's words.
	t.Run("another option", func(t *testing.T) {
		e := newEnv(t)
		m, _ := e.readyMaster("db-master")
		r := e.replicaAgent("replica1", "dump")
		m.on("mysql.ensureReplicaAccount", func(json.RawMessage) (any, error) { return nil, errSkipGrantTables })
		j := e.failedIn(e.startCreate(m, r), "Buat akun replikasi")
		if !strings.Contains(j.Error, "skip-grant-tables") || strings.Contains(j.Error, "hanya-baca") {
			t.Fatalf("error = %q", j.Error)
		}
	})
}
