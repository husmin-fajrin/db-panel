package monitor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// panicSource is a Source whose parts panic while armed, as the MySQL
// driver does on an answer it does not expect.
type panicSource struct {
	*countingSource
	snapshot, kill, guard atomic.Bool
}

const panicSecret = "Sandi-Rahasia-123"

func (s *panicSource) Snapshot(ctx context.Context) proto.HealthSnapshot {
	if s.snapshot.Load() {
		panic("snapshot " + panicSecret)
	}
	return s.countingSource.Snapshot(ctx)
}

func (s *panicSource) KillDumpLocks(ctx context.Context, d time.Duration) (int, error) {
	if s.kill.Load() {
		panic("kill " + panicSecret)
	}
	return s.countingSource.KillDumpLocks(ctx, d)
}

func (s *panicSource) GuardTick(ctx context.Context, now time.Time) error {
	if s.guard.Load() {
		var v any = "guard " + panicSecret
		_ = v.(int)
	}
	return s.countingSource.GuardTick(ctx, now)
}

// A panic in one part of a guard round, or in a check, ends neither the
// loop nor the round's other parts; it is logged without the panic's text,
// and the next round runs.
func TestPanicDoesNotEndTheLoops(t *testing.T) {
	src := &panicSource{countingSource: &countingSource{fakeSource: &fakeSource{snap: base()}}}
	r := startRig(t, src.fakeSource, src, nil)

	src.kill.Store(true)
	_, t0, c0 := src.counts()
	r.gtick(5 * time.Second)
	if _, tk, c := src.counts(); tk != t0+1 || c != c0+1 {
		t.Errorf("after a panic of the dump guard: %d promote guards, %d records, want one more each", tk-t0, c-c0)
	}
	src.kill.Store(false)
	src.guard.Store(true)
	_, t0, c0 = src.counts()
	r.gtick(5 * time.Second)
	if _, tk, c := src.counts(); tk != t0 || c != c0+1 {
		t.Errorf("after a panic of the promote guard: %d records more, want 1", c-c0)
	}
	src.guard.Store(false)
	r.gtick(5 * time.Second)
	if _, tk, _ := src.counts(); tk != t0+1 {
		t.Errorf("the round after the panic did not run the promote guard")
	}

	src.snapshot.Store(true)
	r.tick(15 * time.Second)
	src.snapshot.Store(false)
	before := src.calls
	r.tick(15 * time.Second)
	if src.calls <= before {
		t.Error("no check after a panic in one")
	}
	if n := r.logs.count("panic"); n != 3 {
		t.Errorf("%d panic lines logged, want 3", n)
	}
	if r.logs.count(panicSecret) != 0 {
		t.Error("the log holds the panic's own text")
	}
	if r.logs.count("guard_panic_test.go") == 0 {
		t.Error("the log does not say where it happened")
	}
}
