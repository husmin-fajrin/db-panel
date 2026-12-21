package mysql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R286 (I-1): an armed entry younger than armedClearAge, with no lock
// file and no -u of its nonce, on a master that reads writable and was not
// started since the arming, is left untouched by every opening path, as the
// lock preflight leaves it: no note, no P471, no P462, no lock statement, and
// the path goes on as it would with no entry at all. Any condition that cannot
// be read, a restart since the arming, or a -u of its nonce keeps it out of
// the exemption.

// youngAt is when the young entry was armed: 10 s before lgNow.
var youngAt = lgNow.Add(-10 * time.Second)

// youngOutcome is what an opening path did: its answer, how many statements
// opened writes and how many locked.
type youngOutcome struct {
	answer       string
	opens, locks int
}

func (o youngOutcome) String() string {
	return fmt.Sprintf("answer=%q opens=%d locks=%d", o.answer, o.opens, o.locks)
}

func outcomeOf(r *ogRig, err error) youngOutcome {
	o := youngOutcome{answer: "ok"}
	if err != nil {
		// The rig's own directory is named in some answers.
		o.answer = strings.ReplaceAll(err.Error(), r.dir, "<dir>")
	}
	o.opens, _ = r.opened()
	o.locks = r.f.sent("SET PERSIST super_read_only = ON") + r.f.sent("SET GLOBAL super_read_only = ON")
	return o
}

// youngPaths are the opening paths of the ruling, each run on an ogRig.
var youngPaths = []struct {
	name string
	// lock: a promote lock of this agent stands (openAndRemove needs one).
	lock bool
	run  func(r *ogRig) error
}{
	{"setReadOnly{off}", false, func(r *ogRig) error {
		resp := r.setRO()
		if resp.OK {
			return nil
		}
		return errors.New(errText(resp))
	}},
	{"openMasterWrites", false, func(r *ogRig) error { return r.d.OpenMasterWrites(context.Background(), r.h) }},
	{"refuseLeftoverOpen", false, func(r *ogRig) error { return r.d.RefuseLeftoverOpen(context.Background(), r.h) }},
	{"openAndRemove (unlockPromote)", true, func(r *ogRig) error {
		resp := r.unlock()
		if resp.OK {
			return nil
		}
		return errors.New(errText(resp))
	}},
}

// youngRig is an ogRig on a master that reads writable and was started 100 s
// before youngAt, with a lock of this agent when lock is set and the young
// entry of leftoverNonce when entry is set. unwritable makes every pin write
// in the agent directory fail (a full disk), the P471 form.
func youngRig(t *testing.T, lock, entry, unwritable bool) *ogRig {
	t.Helper()
	r := newOGRig(t)
	r.f.ro, r.f.sro = false, false
	markerReads(t)
	bootIs(t, youngAt.Unix()-100)
	if lock {
		r.lockFor(nil)
	}
	if entry {
		putArmed(t, r.dir, armLine(leftoverNonce, armUUID, youngAt))
	}
	if unwritable {
		failDirWrites(t, r.dir)
	}
	return r
}

func TestOpenYoungArmedWritableExempt(t *testing.T) {
	for _, p := range youngPaths {
		for _, unwritable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s unwritable=%v", p.name, unwritable), func(t *testing.T) {
				base := youngRig(t, p.lock, false, unwritable)
				want := outcomeOf(base, p.run(base))
				r := youngRig(t, p.lock, true, unwritable)
				got := outcomeOf(r, p.run(r))
				if got != want {
					t.Errorf("with the young entry: %v\nwith no entry:      %v", got, want)
				}
				if strings.Contains(got.answer, "catatannya tidak bisa ditulis") || strings.HasPrefix(got.answer, "master ini terkunci dengan tanda kunci promote") {
					t.Errorf("answer = %q, want neither P471 nor P462", got.answer)
				}
				if got.locks != 0 {
					t.Errorf("%d lock statements were sent, want none", got.locks)
				}
				wantNoteUUIDs(t, r.dir)
				wantArmed(t, r.dir, leftoverNonce)
			})
		}
	}
}

// Every condition of the exemption must be read: a marker, flags or start
// time that cannot be read keeps the entry out of it (R284-0), and the path
// notes the candidate and refuses (P462) as before.
func TestOpenYoungArmedUnreadableNotExempt(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(t *testing.T, r *ogRig)
	}{
		{"marker", func(t *testing.T, r *ogRig) {
			t.Cleanup(mysql.SetReadOwnMarker(func(context.Context, *sql.DB) (mysql.PromoteMarker, error) {
				return mysql.PromoteMarker{}, errors.New("marker read failed")
			}))
		}},
		{"flags", func(t *testing.T, r *ogRig) {
			r.f.mu.Lock()
			r.f.flagsErr = errors.New("flags read failed")
			r.f.mu.Unlock()
		}},
		{"start time", func(t *testing.T, r *ogRig) {
			t.Cleanup(mysql.SetReadBootDB(func(context.Context, *sql.DB) (int64, error) {
				return 0, errors.New("start time read failed")
			}))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := youngRig(t, false, true, false)
			c.set(t, r)
			if err := r.d.OpenMasterWrites(context.Background(), r.h); err == nil || err.Error() != p462(armUUID) {
				t.Errorf("OpenMasterWrites = %v, want P462", err)
			}
			r.wantNothingOpened("openMasterWrites")
			wantNoteUUIDs(t, r.dir, armUUID)
		})
	}
}

// A master started after the arming is not exempt: the candidate is noted,
// the master locked (Rule A-boot) and the opening refused (P462).
func TestOpenYoungArmedRestartedNotExempt(t *testing.T) {
	r := youngRig(t, false, true, false)
	bootIs(t, youngAt.Add(time.Minute).Unix())
	rec := recordLock(t, r.f, r.dir)
	resp := r.setRO()
	r.wantError(resp, p462(armUUID))
	r.wantNothingOpened("setReadOnly")
	if !readOnlyNow(r.f) {
		t.Error("the restarted master is still writable after the refusal")
	}
	if got := rec.got(); got != "lock(note=true)" {
		t.Errorf("order = %q, want the note, then LockWrites", got)
	}
	wantNoteUUIDs(t, r.dir, armUUID)
	wantArmed(t, r.dir)
}
