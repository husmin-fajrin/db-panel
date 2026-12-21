package mysql_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

// Ruling R284 3.2: root's lock-master applies the conversion to every
// ArmedOpen entry in both of its holds of the flock (the marker step and the
// lock file's write): a written note is P465, a failed write P471, an
// unreadable record P476; a young entry on a writable master not started
// since is left for the guard.

func lockMasterMarker(t *testing.T, r *lgRig) error {
	t.Helper()
	db, err := r.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := mysql.LoadPins(r.dir)
	_, _, _, err = mysql.LockMasterMarker(context.Background(), db, p, filepath.Join(t.TempDir(), "lift.lock"))
	return err
}

func lockMasterWrite(t *testing.T, r *lgRig) (written bool, err error) {
	t.Helper()
	db, err := r.h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, _ := mysql.LoadPins(r.dir)
	_, written, _, err = mysql.LockMasterWriteLock(context.Background(), db, p, filepath.Join(t.TempDir(), "lift.lock"),
		mysql.PromoteLock{Candidate: mysql.CLILockCandidate, Deadline: time.Now().Add(time.Hour)})
	return written, err
}

func TestLockMasterConvertsArmed(t *testing.T) {
	steps := map[string]func(t *testing.T, r *lgRig) error{
		"marker step": lockMasterMarker,
		"lock write": func(t *testing.T, r *lgRig) error {
			written, err := lockMasterWrite(t, r)
			if written {
				t.Error("the lock file was written beside the armed entry")
			}
			return err
		},
	}
	for name, step := range steps {
		t.Run(name+"/noted: P465", func(t *testing.T) {
			r := newLGRig(t, nil)
			markerReads(t)
			armedOld(t, r.dir)
			err := step(t, r)
			if _, ok := errors.AsType[*mysql.LeftoverNoteStands](err); !ok || err.Error() != p465("lock-master", armUUID) {
				t.Errorf("err = %v, want P465", err)
			}
			wantNoteUUIDs(t, r.dir, armUUID)
			wantArmed(t, r.dir)
		})
		t.Run(name+"/note write fails: P471", func(t *testing.T) {
			r := newLGRig(t, nil)
			markerReads(t)
			armedOld(t, r.dir)
			blockNote(t, r.dir)
			err := step(t, r)
			if _, ok := errors.AsType[*mysql.ArmedNoteError](err); !ok {
				t.Fatalf("err = %v, want *ArmedNoteError", err)
			}
			wantP471(t, name, err.Error(), armUUID, r.dir)
			wantArmed(t, r.dir, leftoverNonce)
		})
		t.Run(name+"/unreadable: P476", func(t *testing.T) {
			r := newLGRig(t, nil)
			markerReads(t)
			putArmed(t, r.dir, "bukan baris")
			err := step(t, r)
			if _, ok := errors.AsType[*mysql.ArmedUnreadError](err); !ok {
				t.Fatalf("err = %v, want *ArmedUnreadError", err)
			}
			wantP476(t, name, err.Error(), r.dir)
		})
	}
	t.Run("young entry on a writable master: left for the guard", func(t *testing.T) {
		r := newLGRig(t, nil)
		r.f.ro, r.f.sro = false, false
		markerReads(t)
		at := time.Now().Add(-10 * time.Second)
		putArmed(t, r.dir, armLine(leftoverNonce, armUUID, at))
		bootIs(t, at.Unix()-100)
		if err := lockMasterMarker(t, r); err != nil {
			t.Errorf("marker step = %v, want it to go on", err)
		}
		wantNoteUUIDs(t, r.dir)
		wantArmed(t, r.dir, leftoverNonce)
	})
}
