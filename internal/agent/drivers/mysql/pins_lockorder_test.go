package mysql

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Ruling R285 m-e: PromoteToMaster and settleRebuilt take the lock file's
// flock before Pins.mu (the BINDING LOCK ORDER). While either waits for a
// flock that another holder has, Pins.mu stays free: a holder of the flock
// that then needs Pins.mu (the guard's armed round, refuseArmedOpen, the
// lease guard) never waits on them.

// holdFlock takes the pins directory's lock file flock on a descriptor of
// its own until release is called.
func holdFlock(t *testing.T, dir string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, LockFlockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// wantPinsMuFreeWhileFlockWaited runs call while another descriptor holds the
// flock, checks for a while that Pins.mu can be taken and that call is still
// waiting, then releases the flock and returns call's error.
func wantPinsMuFreeWhileFlockWaited(t *testing.T, p *Pins, call func() error) error {
	t.Helper()
	release := holdFlock(t, p.dir)
	done := make(chan error, 1)
	go func() { done <- call() }()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			release()
			t.Fatalf("returned while the flock was held elsewhere: %v", err)
		default:
		}
		if !p.mu.TryLock() {
			t.Error("Pins.mu is held while the flock is waited for")
			break
		}
		p.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	release()
	select {
	case err := <-done:
		return err
	case <-time.After(lockFlockWait + 5*time.Second):
		t.Fatal("did not finish after the flock was released")
		return nil
	}
}

func writeTestPin(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

const orderNonce = "0123456789abcdef"

func TestPromoteToMasterFlockBeforePinsMu(t *testing.T) {
	dir := t.TempDir()
	writeTestPin(t, dir, RoleFile, roleReplica)
	writeTestPin(t, dir, SourceFile, "10.0.0.1:3306")
	writeTestPin(t, dir, ArmedMarkerFile, orderNonce+" aaaaaaaabbbbccccddddeeeeeeeeeeee 1700000000")
	p, err := LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WriteLock(PromoteLock{Candidate: "10.0.0.2:3306", Nonce: orderNonce, Deadline: time.Unix(1700000600, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := wantPinsMuFreeWhileFlockWaited(t, p, p.PromoteToMaster); err != nil {
		t.Fatalf("PromoteToMaster: %v", err)
	}
	if role, err := p.roleErr(); err != nil || role != roleMaster {
		t.Errorf("role = %q (%v), want master", role, err)
	}
	if _, ok, _ := p.ReadLock(); ok {
		t.Error("the candidate's lock file stands")
	}
	if a := p.ReadArmed(); a.Err != nil || len(a.Entries) != 0 {
		t.Errorf("armed = %+v, want its entry removed with the lock (A7)", a)
	}
}

func TestSettleRebuiltFlockBeforePinsMu(t *testing.T) {
	dir := t.TempDir()
	writeTestPin(t, dir, RoleFile, roleQuarantined)
	writeTestPin(t, dir, SourceFile, "10.0.0.1:3306")
	writeTestPin(t, dir, ArmedMarkerFile, orderNonce+" aaaaaaaabbbbccccddddeeeeeeeeeeee 1700000000")
	p, err := LoadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	var settled bool
	if err := wantPinsMuFreeWhileFlockWaited(t, p, func() error {
		var err error
		settled, err = p.settleRebuilt("10.0.0.1", 3306)
		return err
	}); err != nil {
		t.Fatalf("settleRebuilt: %v", err)
	}
	if !settled {
		t.Fatal("not settled")
	}
	if role, err := p.roleErr(); err != nil || role != roleReplica {
		t.Errorf("role = %q (%v), want replica", role, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, ArmedMarkerFile)); !os.IsNotExist(err) {
		t.Errorf("armed record stands (%v), want it removed (A6)", err)
	}
}
