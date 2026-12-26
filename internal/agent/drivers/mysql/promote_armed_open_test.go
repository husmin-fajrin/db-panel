package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// Ruling R284 section 3: an armed entry with no lock file of its nonce
// (ArmedOpen) is turned into the note under the flock before any opening, new
// lock or candidate promote; a failed note write is P471 and an unreadable
// record P476.

// P471 and P476 as the ruling gives them, around their causes.
const (
	wantP471Head = "server ini menyimpan tanda bahwa kandidat promote dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, tetapi catatannya tidak bisa ditulis di direktori agent %s ("
	wantP471Tail = "). Sampai catatan itu tertulis, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja; agent mencoba menulis catatan itu lagi setiap 30 detik. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Perbaiki direktori itu (ruang disk, pemilik root, izin tulis); sesudah catatan tertulis, jalan keluarnya sudo dbpanel agent unlock-master di server ini (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu)."
	wantP476Head = "daftar tanda kunci promote di %s tidak bisa dibaca ("
	wantP476Tail = "), jadi agent tidak tahu apakah ada kandidat promote yang mungkin sudah membuka tulis saat server ini master. Sampai daftar itu bisa dibaca, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja. Perbaiki berkas itu (pemilik root, izin baca), atau jalankan di server ini sudo dbpanel agent unlock-master (perintah itu bertanya dulu)."
)

// wantP471 fails the test unless msg is P471 for uuid in dir.
func wantP471(t *testing.T, what, msg, uuid, dir string) {
	t.Helper()
	if head := fmt.Sprintf(wantP471Head, uuid, dir); !strings.HasPrefix(msg, head) || !strings.HasSuffix(msg, wantP471Tail) {
		t.Errorf("%s = %q, want P471 for %s in %s", what, msg, uuid, dir)
	}
}

// wantP476 fails the test unless msg is P476 for the record in dir.
func wantP476(t *testing.T, what, msg, dir string) {
	t.Helper()
	if head := fmt.Sprintf(wantP476Head, armedFile(dir)); !strings.HasPrefix(msg, head) || !strings.HasSuffix(msg, wantP476Tail) {
		t.Errorf("%s = %q, want P476 for %s", what, msg, armedFile(dir))
	}
}

// wantLineIn fails the test unless status holds a line that starts with head
// and ends with tail (other lines may be joined to it).
func wantLineIn(t *testing.T, status, head, tail string) {
	t.Helper()
	i := strings.Index(status, head)
	if i < 0 || !strings.Contains(status[i:], tail) {
		t.Errorf("status = %q, want a line %q...%q", status, head, tail)
	}
}

// armedOld is an entry for armUUID armed an hour before lgNow.
func armedOld(t *testing.T, dir string) {
	t.Helper()
	putArmed(t, dir, armLine(leftoverNonce, armUUID, lgNow.Add(-time.Hour)))
}

// blockNote makes the note unwritable: a directory stands in its place.
func blockNote(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, mysql.LeftoverNoteFile), 0o755); err != nil {
		t.Fatal(err)
	}
}

// markerReads installs a marker read that answers nobody and counts reads.
func markerReads(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
		n.Add(1)
		return mysql.PromoteMarker{Kind: mysql.MarkerNobody}, nil
	}))
	return &n
}

func TestOpenArmedConvertsToNoteP462(t *testing.T) {
	ctx := context.Background()
	t.Run("setReadOnly{off}", func(t *testing.T) {
		r := newOGRig(t)
		markerReads(t)
		armedOld(t, r.dir)
		r.wantError(r.setRO(), p462(armUUID))
		r.wantNothingOpened("setReadOnly")
		wantNoteUUIDs(t, r.dir, armUUID)
		wantArmed(t, r.dir)
	})
	t.Run("openMasterWrites", func(t *testing.T) {
		r := newOGRig(t)
		markerReads(t)
		armedOld(t, r.dir)
		if err := r.d.OpenMasterWrites(ctx, r.h); err == nil || err.Error() != p462(armUUID) {
			t.Errorf("OpenMasterWrites = %v, want P462", err)
		}
		r.wantNothingOpened("openMasterWrites")
		wantNoteUUIDs(t, r.dir, armUUID)
		wantArmed(t, r.dir)
	})
	t.Run("unlockPromote with no lock file", func(t *testing.T) {
		r := newOGRig(t)
		markerReads(t)
		armedOld(t, r.dir)
		resp := r.unlock()
		if resp.OK || resp.Error.Message != p462(armUUID) {
			t.Errorf("unlockPromote = %+v, want P462", resp)
		}
		wantNoteUUIDs(t, r.dir, armUUID)
	})
	t.Run("deadline guard beside another lock", func(t *testing.T) {
		r := newOGRig(t)
		markerReads(t)
		r.lockFor(nil)
		// Another nonce's entry: the lock's own entry does not count.
		putArmed(t, r.dir, armLine(ogNonce, lgUUID32(), lgNow.Add(-time.Hour)), armLine(leftoverNonce, armUUID, lgNow.Add(-time.Hour)))
		if err := r.d.GuardTick(ctx, lgNow); err != nil {
			t.Fatalf("GuardTick: %v", err)
		}
		r.wantNothingOpened("deadline guard")
		if _, ok := r.lock(); !ok {
			t.Error("the deadline guard removed the lock file")
		}
		wantNoteUUIDs(t, r.dir, armUUID)
		wantArmed(t, r.dir, ogNonce)
	})
}

// lgUUID32 is lgUUID without dashes.
func lgUUID32() string { return strings.ReplaceAll(lgUUID, "-", "") }

func TestOpenArmedNoteFailsP471(t *testing.T) {
	r := newOGRig(t)
	markerReads(t)
	armedOld(t, r.dir)
	blockNote(t, r.dir)
	resp := r.setRO()
	if resp.OK {
		t.Fatal("setReadOnly{off} answered OK")
	}
	wantP471(t, "setReadOnly", resp.Error.Message, armUUID, r.dir)
	r.wantNothingOpened("setReadOnly")
	wantArmed(t, r.dir, leftoverNonce)
}

func TestOpenArmedUnreadableP476(t *testing.T) {
	r := newOGRig(t)
	markerReads(t)
	putArmed(t, r.dir, "not a line")
	resp := r.setRO()
	if resp.OK {
		t.Fatal("setReadOnly{off} answered OK")
	}
	wantP476(t, "setReadOnly", resp.Error.Message, r.dir)
	r.wantNothingOpened("setReadOnly")
	if _, err := os.Stat(armedFile(r.dir)); err != nil {
		t.Errorf("the unreadable record was touched: %v", err)
	}
}

// On a server that is not master the marker is not read: P466 after the
// durable note.
func TestOpenArmedNonMasterP466(t *testing.T) {
	for _, role := range []string{"unassigned", "replica"} {
		t.Run(role, func(t *testing.T) {
			src := ""
			if role == "replica" {
				src = ogSource + ":3306"
			}
			r := newOGRigRole(t, role, src)
			reads := markerReads(t)
			armedOld(t, r.dir)
			r.wantError(r.setRO(), p466(armUUID))
			r.wantNothingOpened(role)
			wantNoteUUIDs(t, r.dir, armUUID)
			wantArmed(t, r.dir)
			if n := reads.Load(); n != 0 {
				t.Errorf("the marker was read %d times on a %s", n, role)
			}
		})
	}
}

func TestLockPreflightArmedP465(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	preflightReads(t, r)
	markerReads(t)
	armedOld(t, r.dir)
	db, _ := r.h.Open(ctx)
	defer db.Close()
	if err := r.d.LockPreflight(ctx, db, fix1Key); err == nil || err.Error() != p465("promote ke "+fix1Key, armUUID) {
		t.Errorf("preflight = %v, want P465", err)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
}

func TestLockPreflightArmedNoteFailsP471(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	preflightReads(t, r)
	markerReads(t)
	armedOld(t, r.dir)
	blockNote(t, r.dir)
	db, _ := r.h.Open(ctx)
	defer db.Close()
	err := r.d.LockPreflight(ctx, db, fix1Key)
	if err == nil {
		t.Fatal("preflight passed")
	}
	wantP471(t, "preflight", err.Error(), armUUID, r.dir)
	wantArmed(t, r.dir, leftoverNonce)
}

// A failed lock's young entry on a writable master not started since, with
// no -u of its nonce: left for the guard; the new lock goes on.
func TestLockPreflightYoungArmedWritableProceeds(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = false, false
	preflightReads(t, r)
	markerReads(t)
	at := lgNow.Add(-10 * time.Second)
	putArmed(t, r.dir, armLine(leftoverNonce, armUUID, at))
	bootIs(t, at.Unix()-100)
	db, _ := r.h.Open(ctx)
	defer db.Close()
	if err := r.d.LockPreflight(ctx, db, fix1Key); err != nil {
		t.Errorf("preflight = %v, want it to go on", err)
	}
	wantNoteUUIDs(t, r.dir)
	wantArmed(t, r.dir, leftoverNonce)
}

// candRig is a replica of ogSource with a job runner, for mysql.promote's
// refusals before anything is sent (no MySQL is read).
func candRig(t *testing.T) (*commands.Registry, string) {
	t.Helper()
	dir := pinDir(t, "replica", ogSource+":3306")
	reg := commands.NewRegistry()
	runner := jobs.NewRunner(&jobEvents{done: make(chan proto.JobDone, 4)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// No MySQL: the host only says where the CA file of the request is.
	d := &mysql.Driver{Host: candHost(t, dir), PinDir: dir, Jobs: runner}
	d.Register(reg)
	return reg, dir
}

// candHost is a host with no MySQL behind it, whose data directory (where
// the CA file of a request goes) is dir.
func candHost(t *testing.T, dir string) mysql.Host {
	return lazyHost{opened: &atomic.Int32{}, data: dir}
}

func candPromote(t *testing.T, reg *commands.Registry, dir string) proto.Response {
	t.Helper()
	p := proto.PromoteParams{Mode: "planned", OldSource: proto.PeerCred{Host: ogSource, Port: 3306, User: "dbpanel_cek", Password: "x"},
		ReplPassword: "Baru-repl-pw-1"}
	return reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.promote", Params: mustJSON(t, verified(t, candHost(t, dir), p))})
}

func TestPromoteCandidateUnderNoteP466(t *testing.T) {
	reg, dir := candRig(t)
	putRawNote(t, dir, armUUID+"\n")
	resp := candPromote(t, reg, dir)
	if resp.OK || resp.Error.Message != p466(armUUID) {
		t.Errorf("promote = %+v, want P466", resp)
	}
}

func TestPromoteCandidateArmedP471(t *testing.T) {
	t.Run("note fails: P471", func(t *testing.T) {
		reg, dir := candRig(t)
		armedOld(t, dir)
		blockNote(t, dir)
		resp := candPromote(t, reg, dir)
		if resp.OK {
			t.Fatal("promote answered OK")
		}
		wantP471(t, "promote", resp.Error.Message, armUUID, dir)
		wantArmed(t, dir, leftoverNonce)
	})
	t.Run("noted: P466", func(t *testing.T) {
		reg, dir := candRig(t)
		armedOld(t, dir)
		resp := candPromote(t, reg, dir)
		if resp.OK || resp.Error.Message != p466(armUUID) {
			t.Errorf("promote = %+v, want P466", resp)
		}
		wantNoteUUIDs(t, dir, armUUID)
		wantArmed(t, dir)
	})
	t.Run("unreadable: P476", func(t *testing.T) {
		reg, dir := candRig(t)
		putArmed(t, dir, "not a line")
		resp := candPromote(t, reg, dir)
		if resp.OK {
			t.Fatal("promote answered OK")
		}
		wantP476(t, "promote", resp.Error.Message, dir)
	})
}

// The status says P471 while an entry with no lock file cannot be noted, and
// is computed again each round: once the note is written the line goes.
func TestStatusArmedP471(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	markerReads(t)
	armedOld(t, r.dir)
	blockNote(t, r.dir)
	_ = r.d.GuardTick(context.Background(), lgNow)
	wantLineIn(t, r.d.LeftoverStatus(true, true), fmt.Sprintf(wantP471Head, armUUID, r.dir), wantP471Tail)
	wantArmed(t, r.dir, leftoverNonce)
}

func TestStatusRecomputedEachRound(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	markerReads(t)
	armedOld(t, r.dir)
	blockNote(t, r.dir)
	_ = r.d.GuardTick(context.Background(), lgNow)
	if st := r.d.LeftoverStatus(true, true); !strings.Contains(st, armUUID) {
		t.Fatalf("status = %q, want P471", st)
	}
	if err := os.Remove(filepath.Join(r.dir, mysql.LeftoverNoteFile)); err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(context.Background(), lgNow.Add(mysql.LeftoverMarkerEvery))
	if st := r.d.LeftoverStatus(true, true); strings.Contains(st, "catatannya tidak bisa ditulis") {
		t.Errorf("status = %q still says P471 after the note was written", st)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
	// An unreadable record is said each round while it stays so.
	putArmed(t, r.dir, "not a line")
	_ = r.d.GuardTick(context.Background(), lgNow.Add(2*mysql.LeftoverMarkerEvery))
	wantLineIn(t, r.d.LeftoverStatus(true, true), fmt.Sprintf(wantP476Head, armedFile(r.dir)), wantP476Tail)
}
