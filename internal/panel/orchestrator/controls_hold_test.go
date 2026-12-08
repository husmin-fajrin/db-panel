package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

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
