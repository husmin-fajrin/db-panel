package mysql_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The note of a leftover -u marker found on a read-only master (ruling R278):
// the guard records the candidate's server_uuid before dbp-nobody can land,
// and while it stands every opening path refuses with P462.

// wantP462 is P462 as the ruling gives it; both %s are the noted server_uuid.
const wantP462 = "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid %s, tetapi tanpa berkas kunci di server ini, jadi kandidat itu mungkin sudah membuka tulis; panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"

func p462(uuid string) string { return fmt.Sprintf(wantP462, uuid, uuid) }

func TestP462IsVerbatim(t *testing.T) {
	if got := mysql.LeftoverNoteText(mysql.LeftoverNote{UUIDs: []string{leftoverUUID}}); got != p462(leftoverUUID) {
		t.Errorf("P462 = %q", got)
	}
}

// noteOf is the noted server_uuids joined ("" when the note cannot be read
// whole) and whether a note stands.
func noteOf(t *testing.T, r *lgRig) (string, bool) {
	t.Helper()
	p, _ := mysql.LoadPins(r.dir)
	n, stands := p.ReadLeftoverNote()
	if n.Err != nil {
		return "", stands
	}
	return strings.Join(n.UUIDs, ", "), stands
}

func TestNoteWrittenWhenReadOnlyNotWhenWritable(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		ro, sro  bool
		wantNote bool
	}{
		{"read-only 1 1", true, true, true},
		{"read_only only", true, false, true},
		{"super_read_only only", false, true, true},
		{"writable", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLGRig(t, nil)
			r.f.ro, r.f.sro = tc.ro, tc.sro
			s := newLeftSeam(t, leftoverU())
			armLeftover(t, r.dir)
			if err := r.d.GuardTick(ctx, lgNow); err != nil {
				t.Fatal(err)
			}
			if s.kind() != int(mysql.MarkerNobody) {
				t.Fatalf("marker kind %d, want nobody written", s.kind())
			}
			uuid, stands := noteOf(t, r)
			if stands != tc.wantNote || (tc.wantNote && uuid != leftoverUUID) {
				t.Errorf("note = %q, stands %v; want stands %v naming %s", uuid, stands, tc.wantNote, leftoverUUID)
			}
		})
	}
}

// The note is durable before dbp-nobody is sent: at the moment of the write
// it is already on disk, and a note that cannot be written stops nobody.
func TestNoteDurableBeforeNobody(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, leftoverU())
	var seen string
	var stood bool
	restore := mysql.SetMarkPromoteOpt(func(_ context.Context, _ *sql.DB, name string, _ bool) error {
		if name == mysql.NobodyMarker {
			seen, stood = noteOf(t, r)
		}
		return nil
	})
	defer restore()
	if err := r.d.GuardTick(ctx, lgNow); err != nil {
		t.Fatal(err)
	}
	if !stood || seen != leftoverUUID {
		t.Errorf("at the write of dbp-nobody the note was %q (stands %v), want %s", seen, stood, leftoverUUID)
	}
}

func TestNoteNotWrittenNobodyNotSent(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	// A directory where the note goes: it cannot be written.
	if err := os.Mkdir(filepath.Join(r.dir, mysql.LeftoverNoteFile), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = r.d.GuardTick(ctx, lgNow)
	if got := s.writes(); len(got) != 0 {
		t.Errorf("dbp-nobody was sent although the note could not be written: %q", got)
	}
	if _, stands := noteOf(t, r); !stands {
		t.Error("an unwritable note must still read as present")
	}
}

func TestNoteSurvivesRestartAndNobody(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, leftoverU())
	_ = r.d.GuardTick(ctx, lgNow)
	// A new agent process on the same directory.
	p, _ := mysql.LoadPins(r.dir)
	if n, stands := p.ReadLeftoverNote(); !stands || len(n.UUIDs) != 1 || n.UUIDs[0] != leftoverUUID {
		t.Errorf("after a restart the note = %+v, stands %v", n, stands)
	}
	// Later rounds with the marker gone leave it alone.
	_ = r.d.GuardTick(ctx, lgNow.Add(time.Hour))
	if _, stands := noteOf(t, r); !stands {
		t.Error("the guard removed the note")
	}
}

func TestUnreadableNoteCountsAsPresent(t *testing.T) {
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	for name, mk := range map[string]func(path string){
		"garbage":     func(p string) { os.WriteFile(p, []byte("not a uuid\n"), 0o644) },
		"group write": func(p string) { os.WriteFile(p, []byte(leftoverUUID+"\n"), 0o666); os.Chmod(p, 0o666) },
		"directory":   func(p string) { os.Mkdir(p, 0o755) },
	} {
		path := filepath.Join(r.dir, mysql.LeftoverNoteFile)
		os.RemoveAll(path)
		mk(path)
		uuid, stands := noteOf(t, r)
		if !stands || uuid != "" {
			t.Errorf("%s: note = %q, stands %v; want present and unreadable", name, uuid, stands)
		}
		err := r.d.OpenMasterWrites(context.Background(), r.h)
		if err == nil || !strings.HasPrefix(err.Error(), "master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid ") {
			t.Errorf("%s: OpenMasterWrites = %v, want P462", name, err)
		}
	}
}

// Every opening path refuses with P462, with the marker still standing and
// after dbp-nobody has landed.
func TestOpenPathsRefuseP462(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	s := newLeftSeam(t, leftoverU())
	s.fail = -1 // nobody never lands: the marker still stands
	c := proto.PeerCred{Host: "10.0.0.7", Port: 3306}
	paths := []struct {
		name string
		run  func() error
	}{
		{"openMasterWrites", func() error { return r.d.OpenMasterWrites(ctx, r.h) }},
		{"unlockPromote", func() error { return r.d.UnlockPromote(ctx, r.h, c) }},
		{"refuseLeftoverOpen", func() error { return r.d.RefuseLeftoverOpen(ctx, r.h) }},
		{"setReadOnly{off}", func() error {
			resp := dispatchOn(t, r.reg, "mysql.setReadOnly", proto.ReadOnlyParams{On: false})
			if resp.OK {
				return nil
			}
			return fmt.Errorf("%s", resp.Error.Message)
		}},
		{"lockForPromote (P465)", func() error {
			resp := dispatchOn(t, r.reg, "mysql.lockForPromote", proto.LockForPromoteParams{Candidate: proto.PeerCred{Host: "10.0.0.7", Port: 3306, User: "dbpanel_repl", Password: "x"}, TimeoutSec: 60})
			if resp.OK {
				return nil
			}
			return fmt.Errorf("%s", resp.Error.Message)
		}},
	}
	_ = r.d.GuardTick(ctx, lgNow) // the note is written, nobody fails
	for _, when := range []string{"marker standing", "after nobody"} {
		for _, tc := range paths {
			want := p462(leftoverUUID)
			if strings.HasPrefix(tc.name, "lockForPromote") {
				want = p465("promote ke 10.0.0.7:3306", leftoverUUID)
			}
			if err := tc.run(); err == nil || err.Error() != want {
				t.Errorf("%s, %s = %v, want %q", tc.name, when, err, want)
			}
		}
		s.mu.Lock()
		s.fail = 0
		s.mu.Unlock()
		_ = r.d.GuardTick(ctx, lgNow.Add(time.Hour))
		if s.kind() != int(mysql.MarkerNobody) {
			t.Fatalf("nobody did not land")
		}
	}
	wantNoFlagWrite(t, r.f)
}

// The only exit is the root command: it clears the note, and nothing else
// does; a failed opening keeps it (the command's own tests in the agent
// package cover the order).
func TestClearLeftoverNote(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, leftoverU())
	_ = r.d.GuardTick(ctx, lgNow)
	p, _ := mysql.LoadPins(r.dir)
	shown, _ := p.ReadLeftoverNote()
	if err := p.ClearLeftoverNote(shown); err != nil {
		t.Fatal(err)
	}
	if _, stands := p.ReadLeftoverNote(); stands {
		t.Error("the note stands after ClearLeftoverNote")
	}
	if err := p.ClearLeftoverNote(shown); err != nil {
		t.Errorf("clearing no note = %v", err)
	}
}

// Honest states carry no note: a writable master, or a marker that is not -u.
func TestNoNoteWithoutLeftover(t *testing.T) {
	ctx := context.Background()
	r := newLGRig(t, nil)
	r.f.ro, r.f.sro = true, true
	newLeftSeam(t, mysql.PromoteMarker{Kind: mysql.MarkerNobody})
	_ = r.d.GuardTick(ctx, lgNow)
	if _, stands := noteOf(t, r); stands {
		t.Error("a note was written for a marker that is not left over")
	}
	if err := r.d.OpenMasterWrites(ctx, r.h); err != nil && strings.Contains(err.Error(), "server_uuid") {
		t.Errorf("OpenMasterWrites refused with P462 without a note: %v", err)
	}
}
