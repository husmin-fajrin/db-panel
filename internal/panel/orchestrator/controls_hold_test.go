package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// changeDuringHoldRead makes the candidate's next mysql.status (the hold
// read before startMu) rewrite the promote job's params with change
// first, as a second tab would.
func (g *promoteRig) changeDuringHoldRead(t *testing.T, id string, change func(*jobState)) {
	t.Helper()
	var once sync.Once
	g.c.on("mysql.status", func(json.RawMessage) (any, error) {
		once.Do(func() {
			st := g.e.storedState(id)
			change(&st)
			b, err := json.Marshal(st)
			if err != nil {
				t.Error(err)
				return
			}
			if err := g.e.st.SetJobParams(id, string(b)); err != nil {
				t.Error(err)
			}
		})
		return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
			SuperReadOnly: true, TLSAvailable: true}, nil
	})
}

// TestPromoteHoldChangedJobRefusedWithP6 (final review I1): when the
// promote job changes between the hold read and the check under startMu
// (an Ulangi in another tab rewrote its params, or a load start stored
// LockUnlocked on it), Lepas replika and Hapus server of the candidate
// are refused with P6, not let through.
func TestPromoteHoldChangedJobRefusedWithP6(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(*jobState)
	}{
		{"Ulangi in another tab", func(st *jobState) {
			at := st.PromoteSentAt.Add(time.Second)
			st.PromoteSentAt = &at
		}},
		{"a load start stored LockUnlocked", func(st *jobState) { st.LockUnlocked = !st.LockUnlocked }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newPromoteRig(t)
			e := g.e
			id, _, _ := g.sentUnanswered(t, false)
			g.changeDuringHoldRead(t, id, c.change)
			err := e.r.DetachReplica(ctx, g.c.id, false)
			if !errors.As(err, new(*PromoteSentError)) || err.Error() != wantP6 {
				t.Fatalf("Lepas replika of the candidate = %v, want P6 %q", err, wantP6)
			}
			wantStillReplica(t, e, g.c)
			g.changeDuringHoldRead(t, id, c.change)
			if err := e.r.DeleteServer(ctx, g.c.id); err == nil || err.Error() != wantP6 {
				t.Fatalf("Hapus server of the candidate = %v, want P6", err)
			}
			// Read again unchanged: the promote's own refusal (P86).
			g.c.on("mysql.status", func(json.RawMessage) (any, error) {
				return proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID, ReadOnly: true,
					SuperReadOnly: true, TLSAvailable: true}, nil
			})
			wantCandidateRefused(t, e, "Lepas replika after a reload", e.r.DetachReplica(ctx, g.c.id, false), wantP86(id),
				g.c.id, id)
		})
	}
}

// TestDeleteUnfinishedPromoteTextP180 (D0b, P61 → P180): Hapus server of
// the master or old master of a sent, unfinished promote is refused with
// P180, word for word: it sends the operator to the job's Ulangi and
// promises no delete afterwards (after an Ulangi that proves the promote
// over, the master is still a master and its delete follows its own
// rules).
func TestDeleteUnfinishedPromoteTextP180(t *testing.T) {
	const job = "0123456789abcdef0123456789abcdef"
	const want = `Server ini belum bisa dihapus: promote di topologinya (pekerjaan ` + job + `) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
	err := &PromoteUnfinishedError{JobID: job}
	if err.Error() != want {
		t.Fatalf("P180 = %q\nwant %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "lalu hapus server ini") {
		t.Fatalf("P180 still promises a delete: %q", err.Error())
	}
	if !errors.Is(err, ErrPromoteUnfinished) {
		t.Fatal("P180 is not ErrPromoteUnfinished")
	}
	// Through DeleteServer of the master of a sent, unfinished promote.
	g := newPromoteRig(t)
	id, _, _ := g.sentUnanswered(t, false)
	candStatus(g.c, true, nil)
	wantDeleteP180(t, g.e, "Hapus server of the master", g.e.r.DeleteServer(context.Background(), g.m.id), g.m.id, id)
}

// TestDetachOtherReplicaNotHeldByChangedJob (D0b, N2): the promote job
// changing between the hold read and startMu (another tab) is P6 only for
// its candidate, refused before mysql.stopReplica is sent; another
// replica of the topology, which that promote never holds, is detached.
func TestDetachOtherReplicaNotHeldByChangedJob(t *testing.T) {
	ctx := context.Background()
	g := newPromoteRig(t)
	e := g.e
	id, _, _ := g.sentUnanswered(t, false)
	change := func(st *jobState) {
		at := st.PromoteSentAt.Add(time.Second)
		st.PromoteSentAt = &at
	}

	g.changeDuringHoldRead(t, id, change)
	if err := e.r.DetachReplica(ctx, g.c.id, true); !errors.As(err, new(*PromoteSentError)) || err.Error() != wantP6 {
		t.Fatalf("Lepas replika of the candidate = %v, want P6 %q", err, wantP6)
	}
	wantStillReplica(t, e, g.c)

	for _, cmd := range []string{"mysql.stopReplica", "mysql.resetReplica", "mysql.releaseRole"} {
		g.b.reply(cmd, nil)
	}
	g.changeDuringHoldRead(t, id, change)
	stops := g.b.count("mysql.stopReplica")
	if err := e.r.DetachReplica(ctx, g.b.id, true); err != nil {
		t.Fatalf("Lepas replika of another replica after the job changed: %v", err)
	}
	if _, err := e.st.GetReplicaByServer(g.b.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other replica still registered after its detach: %v", err)
	}
	if n := g.b.count("mysql.stopReplica") - stops; n != 1 {
		t.Fatalf("mysql.stopReplica sent %d times to the detached replica, want 1", n)
	}
}
