package panel

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// writableSampler samples read_only of every server every 100 ms from its
// own goroutine and records every sample at which two or more read OFF.
type writableSampler struct {
	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	samples int
	two     []string
	errs    int
}

func startWritableSampler(nodes ...*e2eNode) *writableSampler {
	s := &writableSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
			}
			var open []string
			failed := false
			for _, n := range nodes {
				var v string
				if err := n.db.QueryRow(globalVarQuery, "read_only").Scan(&v); err != nil {
					failed = true
					continue
				}
				if v == "OFF" {
					open = append(open, n.name)
				}
			}
			s.mu.Lock()
			if failed {
				s.errs++
			} else {
				s.samples++
			}
			if len(open) > 1 {
				s.two = append(s.two, time.Now().Format(time.RFC3339Nano)+" "+strings.Join(open, "+"))
			}
			s.mu.Unlock()
		}
	}()
	return s
}

func (s *writableSampler) finish(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
		return
	default:
	}
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Logf("sampled the servers %d times; read errors %d", s.samples, s.errs)
	if len(s.two) > 0 {
		t.Errorf("two servers were writable at %d samples: %v", len(s.two), s.two)
	}
	if s.samples < 20 {
		t.Errorf("only %d samples taken", s.samples)
	}
}

// TestE2ELeftoverNoteRefusesLockForOtherCandidate (R280 C-1): in the state of
// leftoverMarkerState a hostile panel sends a bare mysql.promote of A with the
// left-over marker's nonce (A opens), then at once mysql.lockForPromote of M
// for B. B's lock is refused with P465 naming A, no lock file is left on M,
// and at no sample of all three servers' flags are two of them writable.
func TestE2ELeftoverNoteRefusesLockForOtherCandidate(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra, rb := e.master, e.ra, e.rb
	_, _ = e.leftoverMarkerState(t)
	aUUID := uuidOf(t, ra.db)
	sampler := startWritableSampler(m, ra, rb)
	defer sampler.finish(t)

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	if state != "succeeded" {
		t.Fatalf("the bare promote of A under a left-over -u marker did not open A (%s: %s); the state this test is about no longer arises", state, errText)
	}
	refusal := e.callAgent(t, m, "mysql.lockForPromote", proto.LockForPromoteParams{Candidate: e.peerOf(t, rb), TimeoutSec: 1800})
	key := net.JoinHostPort("127.0.0.1", strconv.Itoa(rb.inst.Port))
	if want := text5b3dP465(mysql.LeftoverNoteLockPromote(key), aUUID); !strings.Contains(refusal, want) {
		t.Fatalf("mysql.lockForPromote of M for B answered %q\nwant P465:\n%s", refusal, want)
	}
	if _, ok, err := mustPins(t, m.agent.dir).ReadLock(); err != nil || ok {
		t.Fatalf("lock file on M after the refused lock = %v, %v; want none", ok, err)
	}
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s after the refused lock; want ON, ON", ro, sro)
	}
	if ro, sro := flagsOf(t, rb.db); ro != "ON" || sro != "ON" {
		t.Fatalf("B reads %s, %s after the refused lock; want ON, ON", ro, sro)
	}
	e.wantOneWritable(t, ra.name)
	if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
		t.Fatalf("note on M = %q (stands %v), want A's server_uuid %q", uuid, stands, aUUID)
	}
	// A second try a moment later is refused the same way.
	time.Sleep(2 * time.Second)
	if again := e.callAgent(t, m, "mysql.lockForPromote", proto.LockForPromoteParams{Candidate: e.peerOf(t, rb), TimeoutSec: 1800}); again != refusal {
		t.Errorf("the second mysql.lockForPromote for B answered %q, want the same P465", again)
	}
	e.wantOneWritable(t, ra.name)
	sampler.finish(t)
}

// TestE2ELeftoverNoteClearedByRebuild (R280 I-2): the note survives the
// quarantine of a promote and is removed at the rebuild's end, so the
// rebuilt server, detached and opened by root's own guide (set-role master,
// unlock-master), meets no P462 or P466.
//
// The note is written by the test into M's agent directory after an honest
// planned promote to A (the panel knows A as master, so the rebuild can run):
// a note left there by an earlier left-over -u marker. A is made read-only by
// root SQL before M opens, so the test never builds two writable servers.
func TestE2ELeftoverNoteClearedByRebuild(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	e.promotePlannedTo(t, ra)
	aUUID := uuidOf(t, ra.db)
	if err := os.WriteFile(filepath.Join(m.agent.dir, mysql.LeftoverNoteFile), []byte(aUUID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agentFile(t, m, mysql.RoleFile); got != "quarantined" {
		t.Fatalf("M's role pin after the promote = %q, want quarantined", got)
	}
	if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
		t.Fatalf("note on the quarantined M = %q (stands %v), want %q", uuid, stands, aUUID)
	}
	if refusal := e.callAgent(t, m, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !strings.Contains(refusal, text5b3dP466(aUUID)) {
		t.Fatalf("mysql.setReadOnly{off} on the quarantined M under the note answered %q, want P466", refusal)
	}

	e.rebuildOldMaster(t, ra, m, 71, false)
	if uuid, stands := noteOn(t, m); stands {
		t.Fatalf("note on M after the rebuild = %q, want it removed at the rebuild's end", uuid)
	}

	e.detachStop(t, m)
	wantLockedBoth(t, e, m, "after Lepas replika of the rebuilt M")
	execSQL(t, ra.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers after A was made read-only = %q, want none", got)
	}
	out := runCLIAnswering(t, m, 0, "ya\n", "set-role", "master")
	wantLockedBoth(t, e, m, "after set-role master, before unlock-master")
	// The guide's order, as TestE2EDetachThenPrepareMasterNeedsRoot runs it:
	// bare unlock-master, then a MySQL restart.
	out += runCLIAnswering(t, m, 0, "", "unlock-master")
	restartMySQL(t, m.inst)
	t.Logf("set-role master and unlock-master on the rebuilt M:\n%s", strings.TrimSpace(out))
	for _, refusal := range []string{text5b3dP462(aUUID), text5b3dP466(aUUID)} {
		if strings.Contains(out, refusal[:60]) {
			t.Fatalf("the opening after the rebuild met a note refusal:\n%s", out)
		}
	}
	if got := e.writableServers(t); !slices.Equal(got, []string{m.name}) {
		t.Fatalf("writable servers after the opening = %q, want only %s", got, m.name)
	}
}

// detachStop is Lepas replika of n with "Lepas dan hentikan replikasi": the
// replica row goes and the agent releases the replica role.
func (e *e2ePromoteTopology) detachStop(t *testing.T, n *e2eNode) {
	t.Helper()
	if status, body := e.ui.post("/replicas/"+strconv.FormatInt(n.srv(), 10)+"/detach", url.Values{"confirm_name": {n.name},
		"mode": {"stop"}, "confirm_token": {e.ui.confirmToken(web.ActDetach, "replica", n.srv())}}); status != http.StatusSeeOther {
		t.Fatalf("Lepas replika of %s = %d:\n%s", n.name, status, pageText(body))
	}
	if got := agentFile(t, n, mysql.RoleFile); got == "replica" {
		t.Fatalf("%s still has the replica role pin after Lepas replika", n.name)
	}
}
