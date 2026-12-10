package mysql

import (
	"context"
	"database/sql"
	"sync"

	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// AgentGrants is the agent's required list for an admin account on a
// server running version (requiredGrants over staticGrants and
// dynamicGrants): the static and the dynamic privileges.
func AgentGrants(version string) (static, dynamic []string) {
	s := requiredGrants(grantSet{static: staticGrants, dynamic: dynamicGrants}, version)
	return s.static, s.dynamic
}

// ReplicaStartOff is replicaStartOff.
type ReplicaStartOff = replicaStartOff

// ReadReplicaStartOff is readReplicaStartOff.
func (p *Pins) ReadReplicaStartOff() (ReplicaStartOff, bool, error) { return p.readReplicaStartOff() }

// WriteReplicaStartOff is writeReplicaStartOff.
func (p *Pins) WriteReplicaStartOff(v ReplicaStartOff) error { return p.writeReplicaStartOff(v) }

// EnsureReplicaStartOff is ensureReplicaStartOff.
func (d *Driver) EnsureReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error {
	return d.ensureReplicaStartOff(ctx, db, inJob)
}

// ReleaseReplicaStartOff is releaseReplicaStartOff.
func (d *Driver) ReleaseReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error {
	return d.releaseReplicaStartOff(ctx, db, inJob)
}

// GuardReplicaStart is guardReplicaStart under promoteMu, as GuardTick
// calls it.
func (d *Driver) GuardReplicaStart(ctx context.Context, h Host) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.guardReplicaStart(ctx, h)
}

// HoldPromoteRequest counts one promote request as read until release.
func (d *Driver) HoldPromoteRequest() (release func()) {
	d.promoteReqAdd()
	return d.promoteDone
}

// GuardHold is guardHold under promoteMu, as GuardTick calls it.
func (d *Driver) GuardHold(ctx context.Context, h Host) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.guardHold(ctx, h)
}

// PromoteRequestsSeen is promoteRequestsSeen.
func (d *Driver) PromoteRequestsSeen() uint64 { return d.promoteRequestsSeen() }

// StartPromoteJob is startPromoteJob.
func (d *Driver) StartPromoteJob(fn func() (any, error)) (string, error) {
	return d.startPromoteJob(func(*jobs.Job) (any, error) { return fn() })
}

// SetHoldWrite makes every write of the hold record go through f, which
// is handed the real write.
func SetHoldWrite(f func(path string, v any, write func(string, any) error) error) (restore func()) {
	old := writeHoldFile
	writeHoldFile = func(path string, v any) error { return f(path, v, old) }
	return func() { writeHoldFile = old }
}

// SetOwnSetRead replaces ownWritesHeld's read of this server's
// gtid_executed and server_uuid.
func SetOwnSetRead(f func(ctx context.Context, db *sql.DB) (set, uuid string, err error)) (restore func()) {
	old := ownSetRead
	ownSetRead = f
	return func() { ownSetRead = old }
}

// TextOldUnread is textOldUnread.
var TextOldUnread = textOldUnread

// TextNothingByHand ends three of ownWritesHeld's refusal heads.
const TextNothingByHand = textNothingByHand

// ReplicaStartOffWanted is replicaStartOffWanted.
func (p *Pins) ReplicaStartOffWanted() bool { return p.replicaStartOffWanted() }

// ReplicaStartFake stands for MySQL in the guard's statements
// (replicaStartDB): Stored is skip_replica_start persisted ON. Every
// statement and read is recorded in Log, in order: "stored?",
// "globals_load?", "status?", "read_only?" and the statements sent.
type ReplicaStartFake struct {
	mu         sync.Mutex
	Stored     bool
	LoadOff    bool
	SetIgnored bool // SET PERSIST_ONLY answers OK and stores nothing
	SetErr     error
	ResetErr   error
	StoredErr  error
	LoadErr    error // persisted_globals_load cannot be read
	StatusErr  error
	StopErr    error
	Channel    *proto.ReplicaStatus
	ReadOnly   bool
	// SuperReadOnly and FlagsErr answer the read of both flags ("flags?").
	SuperReadOnly bool
	FlagsErr      error
	Log           []string
	// OnExec, when set, runs before each statement is applied.
	OnExec func(q string)
}

func (f *ReplicaStartFake) add(s string) {
	f.mu.Lock()
	f.Log = append(f.Log, s)
	f.mu.Unlock()
}

// Take returns the log since the last Take.
func (f *ReplicaStartFake) Take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.Log
	f.Log = nil
	return out
}

// IsStored reports Stored under the fake's lock.
func (f *ReplicaStartFake) IsStored() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Stored
}

// UseReplicaStartFake makes the guard's statements go to f.
func UseReplicaStartFake(f *ReplicaStartFake) (restore func()) {
	old := replicaStartDB
	replicaStartDB = replicaStartMySQL{
		storedOn: func(context.Context, *sql.DB) (bool, error) {
			f.add("stored?")
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.Stored, f.StoredErr
		},
		exec: func(_ context.Context, _ *sql.DB, q string) error {
			if f.OnExec != nil {
				f.OnExec(q)
			}
			f.add(q)
			f.mu.Lock()
			defer f.mu.Unlock()
			switch q {
			case persistSkipStmt:
				if f.SetErr != nil {
					return f.SetErr
				}
				if !f.SetIgnored {
					f.Stored = true
				}
			case resetSkipStmt:
				if f.ResetErr != nil {
					return f.ResetErr
				}
				f.Stored = false
			case "STOP REPLICA":
				if f.StopErr != nil {
					return f.StopErr
				}
				if f.Channel != nil {
					c := *f.Channel
					c.IORunning, c.SQLRunning = "No", "No"
					f.Channel = &c
				}
			}
			return nil
		},
		globalsLoad: func(context.Context, *sql.DB) (bool, error) {
			f.add("globals_load?")
			f.mu.Lock()
			defer f.mu.Unlock()
			return !f.LoadOff, f.LoadErr
		},
		status: func(context.Context, *sql.DB) (*proto.ReplicaStatus, error) {
			f.add("status?")
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.StatusErr != nil {
				return nil, f.StatusErr
			}
			if f.Channel == nil {
				return nil, nil
			}
			c := *f.Channel
			return &c, nil
		},
		readOnly: func(context.Context, *sql.DB) (bool, error) {
			f.add("read_only?")
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.ReadOnly, nil
		},
		flags: func(context.Context, *sql.DB) (bool, bool, error) {
			f.add("flags?")
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.ReadOnly, f.SuperReadOnly, f.FlagsErr
		},
	}
	return func() { replicaStartDB = old }
}

// WrapReplicaStartExec runs f before each of the guard's statements on a
// real MySQL; a non-nil answer is returned instead of sending it.
func WrapReplicaStartExec(f func(q string) error) (restore func()) {
	old := replicaStartDB
	next := old
	next.exec = func(ctx context.Context, db *sql.DB, q string) error {
		if err := f(q); err != nil {
			return err
		}
		return old.exec(ctx, db, q)
	}
	replicaStartDB = next
	return func() { replicaStartDB = old }
}

// FailReplicaStartOffWrite makes every write of the replica-start-off
// file fail with err, the reads untouched.
func FailReplicaStartOffWrite(err error) (restore func()) {
	old := writeReplicaStartOffFile
	writeReplicaStartOffFile = func(string, any) error { return err }
	return func() { writeReplicaStartOffFile = old }
}

// ReplicaStartOffPath is the file's path in the pin directory.
func (p *Pins) ReplicaStartOffPath() string { return p.path(ReplicaStartOffFile) }

// GuardHeld is guardHeld under promoteMu, as GuardTick calls it.
func (d *Driver) GuardHeld(ctx context.Context, h Host) {
	d.promoteMu.Lock()
	defer d.promoteMu.Unlock()
	d.guardHeld(ctx, h)
}

// SetHoldReleaseHook replaces releaseHold's hook ("proved").
func SetHoldReleaseHook(f func(stage string)) (restore func()) {
	old := holdReleaseHook
	holdReleaseHook = f
	return func() { holdReleaseHook = old }
}

// HeldInMemory reports whether a hold this agent could not write is kept
// in memory (pendingHold).
func (d *Driver) HeldInMemory() bool { return d.pendingHold.Load() != nil }

// HeldRefusal is heldRefusal.
func (d *Driver) HeldRefusal(cmd string) error { return d.heldRefusal(cmd) }

// SetStartReplicaHook sets startReplicaHook.
func SetStartReplicaHook(f func(stage string)) (restore func()) {
	old := startReplicaHook
	startReplicaHook = f
	return func() { startReplicaHook = old }
}

// HoldUnrecorded is holdUnrecorded, MySQL reached through replicaStartDB
// (a ReplicaStartFake).
func (d *Driver) HoldUnrecorded(ctx context.Context, h Hold, werr error, held string) string {
	return d.holdUnrecorded(ctx, nil, h, werr, held)
}

// SetPendingHold keeps h in memory as a hold this agent could not write.
func (d *Driver) SetPendingHold(h Hold) { d.pendingHold.Store(&pendingHold{h: h}) }
