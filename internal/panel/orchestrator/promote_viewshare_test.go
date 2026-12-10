package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// peakCounter counts the calls of one command in flight at one agent and
// the most it saw at once.
type peakCounter struct{ cur, peak, total atomic.Int32 }

func (p *peakCounter) wrap(answer any) handler {
	return func(json.RawMessage) (any, error) {
		p.total.Add(1)
		n := p.cur.Add(1)
		for {
			m := p.peak.Load()
			if n <= m || p.peak.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(120 * time.Millisecond)
		p.cur.Add(-1)
		return answer, nil
	}
}

// N7: the promote screen's views before the password (GET, and a POST
// refused before the token) share their live reads per master: 80 views,
// each dropped by its client 50 ms later, never have more than one
// mysql.probeSource or mysql.status in flight at a replica, nor more than
// one mysql.binlogTail at the master.
func TestPromoteViewHangUpSharesOneSet(t *testing.T) {
	for _, mode := range []string{proto.PromotePlanned, proto.PromoteEmergency} {
		t.Run(mode, func(t *testing.T) {
			g := newPromoteRig(t)
			if mode == proto.PromoteEmergency {
				g = emergencyRigFrom(g)
			}
			g.e.r.viewReuse = 0 // only a view in flight is shared
			counters := map[string]*peakCounter{}
			count := func(fa *fakeAgent, cmd string, answer any) {
				c := &peakCounter{}
				counters[fmt.Sprintf("%s %s", fa.name, cmd)] = c
				fa.mu.Lock()
				fa.abandonOnCancel = true
				fa.mu.Unlock()
				fa.on(cmd, c.wrap(answer))
			}
			for _, fa := range []*fakeAgent{g.c, g.b, g.d} {
				count(fa, "mysql.probeSource", proto.ProbeSourceResult{Reachable: mode == proto.PromotePlanned, Host: "10.0.0.1", Port: 3306})
				count(fa, "mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID,
					SuperReadOnly: true, ReadOnly: true, TLSAvailable: true})
			}
			if mode == proto.PromotePlanned {
				count(g.m, "mysql.binlogTail", proto.BinlogTailResult{GTIDExecuted: masterGTID, File: "binlog.000007", MySQLRunning: true})
			}
			var wg sync.WaitGroup
			for range 80 {
				ctx, cancel := context.WithCancel(context.Background())
				wg.Add(1)
				go func() {
					defer wg.Done()
					g.e.r.PromoteViewShared(ctx, g.m.id)
				}()
				time.Sleep(50 * time.Millisecond)
				cancel()
			}
			wg.Wait()
			time.Sleep(300 * time.Millisecond)
			reached := false
			for name, c := range counters {
				if c.peak.Load() > 1 {
					t.Errorf("%s: calls in flight peaked at %d, want at most 1", name, c.peak.Load())
				}
				reached = reached || c.total.Load() > 0
			}
			if !reached {
				t.Fatal("no view reached an agent")
			}
		})
	}
}

// N7: a view that meets a finished one within viewReuse shows it without
// a call; StartPromote never takes the shared view: it reads fresh, and a
// replica found writable now refuses it although the reused view said
// read-only.
func TestPromoteViewSharedReusedButStartPromoteReadsFresh(t *testing.T) {
	g := emergencyRigFrom(newPromoteRig(t))
	g.e.r.viewReuse = time.Minute
	ctx := context.Background()
	v1, err := g.e.r.PromoteViewShared(ctx, g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	mark := g.b.mark()
	g.b.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Port: 3306, GTIDExecuted: masterGTID}) // writable now
	v2, err := g.e.r.PromoteViewShared(ctx, g.m.id)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(g.b.cmds(mark)); n != 0 {
		t.Fatalf("a reused view sent %d commands to the replica", n)
	}
	if v2.OtherReplicaRefusal() != nil || v1.OtherReplicaRefusal() != nil {
		t.Fatal("the reused view changed")
	}
	_, err = emergencyStart(g)
	var we *PromoteWritableError
	if !errors.As(err, &we) || we.Code != "writable" || we.Name != "rep-b" {
		t.Fatalf("StartPromote = %v, want T24 for rep-b from a fresh read", err)
	}
	if !slices.Contains(g.b.cmds(mark), "mysql.status") {
		t.Fatal("StartPromote did not read the replica")
	}
	noPromotionStarted(t, g)
}
