package testmysql

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// goneLockPid is a pid no process has (above the kernel's pid_max limit),
// so running reports false for it without a status seam.
const goneLockPid = 1 << 23

// lockedInstance is an instance in a new directory, never started, whose
// mysql.sock.lock holds pid.
func lockedInstance(t *testing.T, pid int) (*Instance, string) {
	t.Helper()
	i := NewStopped(t.TempDir(), 33999, 4242)
	lock := i.Socket + ".lock"
	if err := os.WriteFile(lock, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return i, lock
}

// fakeStatus has readProcStatus answer from status for the rest of t,
// counting the calls.
func fakeStatus(t *testing.T, status func(call int) ([]byte, error)) *atomic.Int64 {
	t.Helper()
	var calls atomic.Int64
	old := readProcStatus
	readProcStatus = func(int) ([]byte, error) { return status(int(calls.Add(1))) }
	t.Cleanup(func() { readProcStatus = old })
	return &calls
}

// shortWait sets clearDeadLock's own bound to d for the rest of t.
func shortWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := deadLockWait
	deadLockWait = d
	t.Cleanup(func() { deadLockWait = old })
}

func lockExists(t *testing.T, lock string) bool {
	t.Helper()
	_, err := os.Stat(lock)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// TestClearDeadLockPidReused: a lock holding the pid of a live program
// that is not this instance's mysqld (a reused pid) is removed and the
// program is not signalled; a lock whose pid is gone is left for mysqld,
// which removes it itself.
func TestClearDeadLockPidReused(t *testing.T) {
	sleep := exec.Command("sleep", "60")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleep.Process.Kill(); sleep.Wait() })
	i, lock := lockedInstance(t, sleep.Process.Pid)
	if err := i.svc.clearDeadLock(context.Background()); err != nil {
		t.Fatalf("clearDeadLock: %v", err)
	}
	if lockExists(t, lock) {
		t.Error("the lock of a reused pid is still there")
	}
	status, err := os.ReadFile("/proc/" + strconv.Itoa(sleep.Process.Pid) + "/status")
	if err != nil || strings.Contains(string(status), "\nState:\tZ") {
		t.Errorf("the program holding the reused pid was disturbed: %v\n%s", err, status)
	}

	i, lock = lockedInstance(t, goneLockPid)
	if err := i.svc.clearDeadLock(context.Background()); err != nil {
		t.Fatalf("clearDeadLock with a gone pid: %v", err)
	}
	if !lockExists(t, lock) {
		t.Error("the lock of a gone pid was removed; mysqld removes it itself")
	}
}

// TestClearDeadLockWaitsForZombie: a zombie whose other threads are
// still exiting is waited for and its lock removed once only the
// zombie's own thread is left; a real single-thread zombie (an unreaped
// child of this test) has its lock removed at once.
func TestClearDeadLockWaitsForZombie(t *testing.T) {
	t.Run("threads exiting", func(t *testing.T) {
		calls := fakeStatus(t, func(call int) ([]byte, error) {
			threads := 4
			if call > 3 {
				threads = 1
			}
			return []byte("Name:\tmysqld\nState:\tZ (zombie)\nTgid:\t1\nThreads:\t" + strconv.Itoa(threads) + "\nSigQ:\t0/1\n"), nil
		})
		i, lock := lockedInstance(t, goneLockPid)
		start := time.Now()
		if err := i.svc.clearDeadLock(context.Background()); err != nil {
			t.Fatalf("clearDeadLock: %v", err)
		}
		if n := calls.Load(); n != 4 {
			t.Errorf("status read %d times, want 4 (three waits, then removed)", n)
		}
		if waited := time.Since(start); waited < 250*time.Millisecond {
			t.Errorf("returned after %v, want a wait while the threads exit", waited)
		}
		if lockExists(t, lock) {
			t.Error("lock still there once the zombie's threads exited")
		}
	})
	t.Run("real zombie", func(t *testing.T) {
		child := exec.Command("true")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		pid := child.Process.Pid
		t.Cleanup(func() { child.Wait() })
		proc := "/proc/" + strconv.Itoa(pid) + "/status"
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			status, err := os.ReadFile(proc)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(status), "\nState:\tZ") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child %d never became a zombie:\n%s", pid, status)
			}
		}
		i, lock := lockedInstance(t, pid)
		if err := i.svc.clearDeadLock(context.Background()); err != nil {
			t.Fatalf("clearDeadLock: %v", err)
		}
		if lockExists(t, lock) {
			t.Error("the lock of a single-thread zombie is still there")
		}
	})
}

// TestClearDeadLockBounded: the wait for a zombie's threads ends at
// deadLockWaitMax even when ctx has no end, and earlier when ctx ends; a
// status that cannot be read, or read but not understood, counts as a
// process still there, so it is waited for up to the same bound and the
// lock is never removed on a guess.
func TestClearDeadLockBounded(t *testing.T) {
	if deadLockWaitMax != 30*time.Second || deadLockWait != deadLockWaitMax {
		t.Fatalf("deadLockWaitMax = %v, deadLockWait = %v, want both 30s", deadLockWaitMax, deadLockWait)
	}
	zombie := []byte("State:\tZ (zombie)\nThreads:\t3\n")
	for _, c := range []struct {
		name   string
		status func(int) ([]byte, error)
		want   string
	}{
		{"zombie threads never exit", func(int) ([]byte, error) { return zombie, nil }, "threads"},
		{"status unreadable", func(int) ([]byte, error) { return nil, os.ErrPermission }, "permission denied"},
		{"status without State", func(int) ([]byte, error) { return []byte("Name:\tmysqld\nThreads:\t1\n"), nil }, "State"},
		{"status without Threads", func(int) ([]byte, error) { return []byte("State:\tZ (zombie)\n"), nil }, "Threads"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeStatus(t, c.status)
			shortWait(t, 300*time.Millisecond)
			i, lock := lockedInstance(t, goneLockPid)
			start := time.Now()
			err := i.svc.clearDeadLock(context.Background())
			took := time.Since(start)
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(goneLockPid)) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("clearDeadLock = %v, want an error naming pid %d and %q", err, goneLockPid, c.want)
			}
			if took < 300*time.Millisecond || took > 5*time.Second {
				t.Errorf("returned after %v, want the 300ms bound", took)
			}
			if !lockExists(t, lock) {
				t.Error("lock removed although the process may still be there")
			}
		})
	}
	t.Run("ctx ends first", func(t *testing.T) {
		fakeStatus(t, func(int) ([]byte, error) { return zombie, nil })
		i, lock := lockedInstance(t, goneLockPid)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := i.svc.clearDeadLock(ctx)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("clearDeadLock = %v, want the context's deadline", err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("returned after %v, want about 200ms", took)
		}
		if !lockExists(t, lock) {
			t.Error("lock removed")
		}
	})
}

// TestClearDeadLockNoPid: no lock (or one naming no pid) is
// left alone without reading any status.
func TestClearDeadLockNoPid(t *testing.T) {
	calls := fakeStatus(t, func(int) ([]byte, error) { return nil, os.ErrPermission })
	i := NewStopped(t.TempDir(), 33999, 4242)
	if err := i.svc.clearDeadLock(context.Background()); err != nil {
		t.Fatalf("no lock: %v", err)
	}
	if err := os.WriteFile(filepath.Join(i.Dir, "mysql.sock.lock"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := i.svc.clearDeadLock(context.Background()); err != nil {
		t.Fatalf("lock without a pid: %v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("status read %d times", calls.Load())
	}
}
