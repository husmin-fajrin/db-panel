package panel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// text5b3dP462 is P462 (R278) for the noted server_uuid, as the ruling gives
// it: the refusal every opening path gives once the agent has noted the
// candidate of a leftover -u marker found on a read-only master with no lock
// file, with the marker still standing and after dbp-nobody replaced it.
func text5b3dP462(uuid string) string {
	return fmt.Sprintf("master ini terkunci dengan tanda kunci promote untuk kandidat dengan server_uuid %s, tetapi tanpa berkas kunci di server ini, jadi kandidat itu mungkin sudah membuka tulis; panel tidak boleh membuka master ini. Bila server dengan server_uuid %s bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu", uuid, uuid)
}

// text5b3dP465 is P465 (R280) for what ("promote ke <server>" or
// "lock-master") and the noted server_uuid(s), as the ruling gives it.
func text5b3dP465(what, uuids string) string {
	return fmt.Sprintf("%s ditolak: server ini masih memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis tanpa berkas kunci di server ini, jadi master ini tidak dikunci untuk kandidat lain: dua server bisa menjadi master. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan promote server lain dari master ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu), lalu ulangi langkah ini", what, uuids)
}

// text5b3dP466 is P466 (R280) for the noted server_uuid(s), as the ruling
// gives it: the opening of a server that is not pinned master under a note.
func text5b3dP466(uuids string) string {
	return fmt.Sprintf("server ini memegang catatan bahwa kandidat dengan server_uuid %s mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya menghapus catatan ini), lalu ulangi langkah ini", uuids)
}

// noteOn reads the leftover-candidate note in inst's agent dir: its uuids
// joined with ", ", and whether it stands. An unreadable note stands with
// its UUIDText.
func noteOn(t *testing.T, inst *e2eNode) (string, bool) {
	t.Helper()
	n, stands := mustPins(t, inst.agent.dir).ReadLeftoverNote()
	if n.Err != nil {
		return n.UUIDText(), stands
	}
	return strings.Join(n.UUIDs, ", "), stands
}

// text5b3dP404Head is the head of P404 for the candidate with server_uuid.
func text5b3dP404Head(uuid string) string {
	return "Kandidat promote dengan server_uuid " + uuid + " mungkin sudah membuka tulis ("
}

// leftoverMarkerState builds the state a late LockWrites leaves (spec 13, I2):
// M read-only (1 1) with the -u marker of a lock for A and no lock file. It is
// written by root SQL, with no hook, while M's agent is stopped, and a
// dbpanel_repl session holds the backup lock so that dbp-nobody cannot land
// (S4) until the test releases it. It returns the marker and the holder.
func (e *e2ePromoteTopology) leftoverMarkerState(t *testing.T) (marker string, holder *sql.Conn) {
	t.Helper()
	m, ra := e.master, e.ra
	e.waitReplicasSeen(t)
	ctx := context.Background()
	m.agent.stop(t)
	marker = fmt.Sprintf("dbp-%s-00000000000000e1-%08x-u", uuidOf(t, ra.db), bootOf(t, m.db))
	if len(marker) != 64 {
		t.Fatalf("the test's marker %q has %d characters, want 64", marker, len(marker))
	}
	grantMarker(t, m, marker)
	execSQL(t, m.db, "SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON")
	holder, err := e.replDB(t, m).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	if _, err := holder.ExecContext(ctx, "LOCK INSTANCE FOR BACKUP"); err != nil {
		t.Fatalf("LOCK INSTANCE FOR BACKUP as dbpanel_repl: %v", err)
	}
	m.agent.start(t)
	if _, ok, err := mustPins(t, m.agent.dir).ReadLock(); err != nil || ok {
		t.Fatalf("lock file on M = %v, %v; want none", ok, err)
	}
	waitForWithin(t, 3*time.Minute, "P418 in the status of M", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft != "" })
	return marker, holder
}

// wantLeftoverStays fails unless M still reads 1 1 with the left-over marker
// and nothing takes writes.
func (e *e2ePromoteTopology) wantLeftoverStays(t *testing.T, marker, when string) {
	t.Helper()
	m := e.master
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s %s; want ON, ON", ro, sro, when)
	}
	if got := markerOf(t, m.db); got != marker {
		t.Fatalf("marker on M %s = %q, want the -u marker %q", when, got, marker)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Fatalf("writable servers %s = %q, want none", when, got)
	}
}

// wantNoteOpenRefusals fails unless every way the panel and root can ask M to
// open answers P462 for uuid ("Buka kunci master", mysql.unlockPromote,
// mysql.setReadOnly{off}, unlock-master --ya) and M's flags are read-only.
func (e *e2ePromoteTopology) wantNoteOpenRefusals(t *testing.T, uuid, when string) {
	t.Helper()
	m, ra := e.master, e.ra
	want := text5b3dP462(uuid)
	path := fmt.Sprintf("/masters/%d", m.srv())
	status, body := e.ui.post(path+"/unlock", url.Values{"confirm_name": {m.name},
		"confirm_token": {e.ui.confirmToken(web.ActUnlockMaster, "master", m.srv())}})
	if status != http.StatusBadRequest || !strings.Contains(pageText(body), want) {
		t.Fatalf("Buka kunci master %s = %d, want 400 with P462:\n%s", when, status, pageText(body))
	}
	if refusal := e.callAgent(t, m, "mysql.unlockPromote", proto.UnlockPromoteParams{Candidate: e.peerOf(t, ra)}); !strings.Contains(refusal, want) {
		t.Fatalf("mysql.unlockPromote %s answered %q, want P462", when, refusal)
	}
	if refusal := e.callAgent(t, m, "mysql.setReadOnly", proto.ReadOnlyParams{On: false}); !strings.Contains(refusal, want) {
		t.Fatalf("mysql.setReadOnly{off} %s answered %q, want P462", when, refusal)
	}
	if out := runCLI(t, m, 1, "unlock-master", "--ya"); !strings.Contains(out, want) {
		t.Fatalf("unlock-master --ya %s printed no P462:\n%s", when, out)
	}
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Fatalf("M reads %s, %s %s; want ON, ON", ro, sro, when)
	}
}

// TestE2ELateLockWritesWithLeftoverMarker (spec 13, I2, the panel part; R278):
// M reads 1 1 with a -u marker naming A and no lock file (see
// leftoverMarkerState), a dbpanel_repl session holding the backup lock.
//
// What the operator sees, in sequence. The agent's first guard round finds
// the leftover marker on a read-only M and writes the note naming A before it
// tries dbp-nobody; the try fails on the backup lock, so P418a is in the
// status and the log (the status line P418 the test waits for). From the note
// on, "Buka kunci master", mysql.unlockPromote, mysql.setReadOnly{off} and
// "unlock-master --ya" all answer P462, never P418a: P418a is seen only by a
// request that reaches the agent before its first guard round, which the test
// cannot hit. Once the backup lock is released dbp-nobody lands within 30
// seconds, P418 clears, and P462 goes on answering: also after an agent
// restart. Nothing opens. The only exit is the question of root's
// unlock-master (TestE2ELeftoverMarkerCandidateOpenedMasterStaysLocked).
func TestE2ELateLockWritesWithLeftoverMarker(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	marker, holder := e.leftoverMarkerState(t)
	aUUID := uuidOf(t, ra.db)
	e.wantLeftoverStays(t, marker, "while the marker is left over")
	if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
		t.Fatalf("note on M = %q (stands %v), want A's server_uuid %q", uuid, stands, aUUID)
	}
	e.wantNoteOpenRefusals(t, aUUID, "while the marker is left over")
	e.wantLeftoverStays(t, marker, "after the refusals")

	// The backup lock goes: nobody lands within 30 seconds (plus a round).
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	took := time.Since(released)
	t.Logf("dbp-nobody landed %s after the backup lock was released", took.Round(time.Second))
	if took > 45*time.Second {
		t.Errorf("dbp-nobody landed %s after the backup lock was released, want within 30 s and a round", took.Round(time.Second))
	}
	waitForWithin(t, 30*time.Second, "P418 to clear", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft == "" })
	if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
		t.Errorf("M reads %s, %s after nobody landed; want ON, ON", ro, sro)
	}
	if got := e.writableServers(t); len(got) != 0 {
		t.Errorf("writable servers after nobody landed = %q, want none", got)
	}
	e.wantNoteOpenRefusals(t, aUUID, "after nobody landed")
	// The note survives an agent restart.
	m.agent.stop(t)
	m.agent.start(t)
	e.wantNoteOpenRefusals(t, aUUID, "after an agent restart")
	if got := e.writableServers(t); len(got) != 0 {
		t.Errorf("writable servers at the end = %q, want none", got)
	}
}

// bothWritableSampler samples read_only of M and A every 100 ms from its own
// goroutine and records every sample at which both read OFF.
type bothWritableSampler struct {
	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	samples int
	both    []string
	aOpen   bool
	errs    []string
}

func startBothWritableSampler(m, a *sql.DB) *bothWritableSampler {
	s := &bothWritableSampler{stop: make(chan struct{}), done: make(chan struct{})}
	read := func(db *sql.DB) (string, error) {
		var v string
		err := db.QueryRow(globalVarQuery, "read_only").Scan(&v)
		return v, err
	}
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
			mv, merr := read(m)
			av, aerr := read(a)
			s.mu.Lock()
			if merr != nil || aerr != nil {
				s.errs = append(s.errs, fmt.Sprintf("%v / %v", merr, aerr))
			} else {
				s.samples++
				if av == "OFF" {
					s.aOpen = true
				}
				if mv == "OFF" && av == "OFF" {
					s.both = append(s.both, time.Now().Format(time.RFC3339Nano))
				}
			}
			s.mu.Unlock()
		}
	}()
	return s
}

func (s *bothWritableSampler) finish(t *testing.T) {
	t.Helper()
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Logf("sampled both servers %d times; A was writable at some sample: %v; read errors %d", s.samples, s.aOpen, len(s.errs))
	if len(s.both) > 0 {
		t.Errorf("both M and A were writable at %d samples: %v", len(s.both), s.both)
	}
	if s.samples < 20 {
		t.Errorf("only %d samples taken", s.samples)
	}
}

// TestE2ELeftoverMarkerCandidateOpenedMasterStaysLocked (R278, claim 9): in the
// state of leftoverMarkerState a candidate that a fake panel tells to promote
// with that marker's nonce opens (an honest panel never does this: it always
// sends lockForPromote first). Only A is writable throughout. M stays locked:
// once dbp-nobody has landed, "Buka kunci master", mysql.unlockPromote and
// mysql.setReadOnly{off} answer P462, and root's unlock-master prints P404 with
// A's server_uuid. Both servers' flags are sampled every 100 ms from before the
// promote to the end: at no sample are both writable.
func TestE2ELeftoverMarkerCandidateOpenedMasterStaysLocked(t *testing.T) {
	skipWithoutE2E(t)
	e := startE2EPromoteTopology(t)
	m, ra := e.master, e.ra
	marker, holder := e.leftoverMarkerState(t)
	aUUID := uuidOf(t, ra.db)
	sampler := startBothWritableSampler(m.db, ra.db)
	defer func() {
		select {
		case <-sampler.done:
		default:
			sampler.finish(t)
		}
	}()

	state, errText := e.directPromote(t, ra, m, proto.PromotePlanned)
	t.Logf("the candidate's promote under the left-over marker: %s: %s; A reads %s; writable servers %q",
		state, errText, flagsText(t, ra.db), e.writableServers(t))
	if state != "succeeded" {
		t.Fatalf("the promote of A under a left-over -u marker with no lock file did not open A (%s: %s); the state this test is about no longer arises", state, errText)
	}
	e.wantOneWritable(t, ra.name)
	wantMLocked := func(when string) {
		t.Helper()
		if ro, sro := flagsOf(t, m.db); ro != "ON" || sro != "ON" {
			t.Fatalf("M reads %s, %s %s; want ON, ON", ro, sro, when)
		}
		e.wantOneWritable(t, ra.name)
	}
	wantMLocked("after the candidate opened")
	if got := markerOf(t, m.db); got != marker {
		t.Fatalf("marker on M after the candidate opened = %q, want the -u marker %q", got, marker)
	}
	// The note names A before dbp-nobody can land.
	if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
		t.Fatalf("note on M = %q (stands %v), want A's server_uuid %q", uuid, stands, aUUID)
	}
	e.wantNoteOpenRefusals(t, aUUID, "with the marker still standing")
	wantMLocked("after the refusals")

	// The backup lock goes and dbp-nobody lands: M is a pinned master with no
	// lock file and a marker that names nobody, which "Buka kunci master"
	// would open beside A without the note.
	if _, err := holder.ExecContext(context.Background(), "UNLOCK INSTANCE"); err != nil {
		t.Fatal(err)
	}
	waitForWithin(t, 2*time.Minute, "dbp-nobody on M", func() bool { return markerOf(t, m.db) == "dbp-nobody" })
	waitForWithin(t, 30*time.Second, "P418 to clear", func() bool { return mysqlStatusOf(t, e, m).PromoteMarkerLeft == "" })
	wantMLocked("after dbp-nobody landed")
	e.wantNoteOpenRefusals(t, aUUID, "after dbp-nobody landed")
	wantMLocked("after the refusals past nobody")

	// Root's unlock-master is the exit: it prints P404 with A's server_uuid and
	// asks. Nothing is typed here, so the question is cancelled and M stays
	// locked (answering ya is root's own decision once A is checked).
	out := runCLI(t, m, 1, "unlock-master")
	if !strings.Contains(out, text5b3dP404Head(aUUID)) {
		t.Fatalf("unlock-master printed no P404 with A's server_uuid %s:\n%s", aUUID, out)
	}
	wantMLocked("after unlock-master was cancelled")
	if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
		t.Errorf("note on M after the cancelled unlock-master = %q (stands %v), want it kept", uuid, stands)
	}
	sampler.finish(t)

	// R280: root answers ya once A is checked. The rig first makes A
	// read-only (root SQL), so the test never builds two writable servers;
	// M opens, and the note is gone only then.
	t.Run("ya after A is read-only", func(t *testing.T) {
		execSQL(t, ra.db, "SET GLOBAL read_only = ON", "SET GLOBAL super_read_only = ON")
		if got := e.writableServers(t); len(got) != 0 {
			t.Fatalf("writable servers after A was made read-only = %q, want none", got)
		}
		if uuid, stands := noteOn(t, m); !stands || uuid != aUUID {
			t.Fatalf("note on M before ya = %q (stands %v), want %q", uuid, stands, aUUID)
		}
		both := startBothWritableSampler(m.db, ra.db)
		defer func() {
			select {
			case <-both.done:
			default:
				both.finish(t)
			}
		}()
		out := runCLIAnswering(t, m, 0, "ya\n", "unlock-master")
		t.Logf("unlock-master answered ya:\n%s", strings.TrimSpace(out))
		if !strings.Contains(out, text5b3dP404Head(aUUID)) {
			t.Errorf("unlock-master printed no P404 with A's server_uuid %s", aUUID)
		}
		if want := "agent mencatat bahwa kandidat dengan server_uuid " + aUUID + " mungkin sudah membuka tulis"; !strings.Contains(out, want) {
			t.Errorf("unlock-master asked no P463 naming A")
		}
		if got := e.writableServers(t); !slices.Equal(got, []string{m.name}) {
			t.Fatalf("writable servers after ya = %q, want only %s", got, m.name)
		}
		if uuid, stands := noteOn(t, m); stands {
			t.Errorf("note on M after the opening = %q, want it removed", uuid)
		}
		// The opening takes well under the sampler's 20 samples; it goes on
		// sampling the opened M beside the read-only A for a while.
		time.Sleep(3 * time.Second)
		both.finish(t)
	})
}

// flagsText is "read_only/super_read_only" of db for a log line.
func flagsText(t *testing.T, db *sql.DB) string {
	t.Helper()
	ro, sro := flagsOf(t, db)
	return ro + "/" + sro
}
