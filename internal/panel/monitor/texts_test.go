package monitor

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestReplicaUnlockedAlertVariants: replica_unlocked words the flags the
// replica reads, letter for letter: both OFF today's text, read_only ON
// with super_read_only OFF P49, read_only OFF with super_read_only ON
// (only a MySQL start leaves it) P95. The open alert's message follows
// the flags as they change; Status.LockLostReadOnly marks the ON/OFF one.
func TestReplicaUnlockedAlertVariants(t *testing.T) {
	const (
		offOff = "Kunci replika terlepas (super_read_only mati); aplikasi bisa menulis langsung ke replika."
		p49    = "Kunci replika terlepas sebagian (read_only ON, super_read_only OFF); akun dengan hak SUPER bisa menulis langsung ke replika."
		p95    = "Kunci replika terlepas (read_only OFF, super_read_only ON); aplikasi bisa menulis langsung ke replika."
	)
	r := newRig(t)
	mID, topo := r.master("db-master")
	rID := r.replica("db-replica", topo)
	r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach().send()
	ra := r.agent(rID, true, replicaSnap(srcUUID+":1-100")).attach()
	steps := []struct {
		ro, sro  bool
		want     string
		readOnly bool // Status.LockLostReadOnly
	}{
		{false, false, offOff, false},
		{true, false, p49, true},
		{false, true, p95, false},
		{false, false, offOff, false},
	}
	for _, s := range steps {
		r.clk.Add(10 * time.Second)
		ra.setSnap(func(snap *proto.HealthSnapshot) { snap.ReadOnly, snap.SuperReadOnly = s.ro, s.sro })
		ra.send()
		if a := r.openAlert(rID, KindReplicaUnlocked); a.Message != s.want {
			t.Fatalf("read_only %v, super_read_only %v: message %q\nwant %q", s.ro, s.sro, a.Message, s.want)
		}
		v, _ := r.m.View(rID)
		if !v.Status.LockLost || v.Status.LockLostReadOnly != s.readOnly {
			t.Fatalf("read_only %v, super_read_only %v: status %+v", s.ro, s.sro, v.Status)
		}
	}
}

// TestMasterLockedAdviceVariants: master_locked ends with P53 while the
// panel holds a promote's lock record of the master whose job offers
// "Buka kunci promote" (the Runner's check, SetPromoteLocked), and with
// masterLockedAdvice without one (or with no check installed). The open
// alert's message follows the check.
func TestMasterLockedAdviceVariants(t *testing.T) {
	const (
		detail = "Master dikunci (super_read_only aktif); aplikasi tidak bisa menulis. "
		p53    = `Master ini dikunci oleh promote: buka pekerjaan promote itu dan tekan "Buka kunci promote"; agent memeriksa kandidat lebih dulu.`
		advice = "Bila master dikunci untuk promosi dan kandidatnya hilang, atau dikunci dengan lock-master, buka kuncinya dengan menjalankan di server master: sudo dbpanel agent unlock-master"
	)
	r := newRig(t)
	mID, _ := r.master("db-master")
	ma := r.agent(mID, true, masterSnap(srcUUID+":1-100")).attach()
	step := func() {
		r.clk.Add(10 * time.Second)
		ma.setSnap(func(s *proto.HealthSnapshot) { s.ReadOnly, s.SuperReadOnly = true, true })
		ma.send()
	}
	step()
	if a := r.openAlert(mID, KindMasterLocked); a.Message != detail+advice {
		t.Fatalf("no check: %q\nwant %q", a.Message, detail+advice)
	}
	var held atomic.Bool
	var asked atomic.Int64
	r.m.SetPromoteLocked(func(id int64) bool {
		asked.Store(id)
		return held.Load()
	})
	for _, c := range []struct {
		held bool
		want string
	}{{true, detail + p53}, {false, detail + advice}, {true, detail + p53}} {
		held.Store(c.held)
		step()
		if a := r.openAlert(mID, KindMasterLocked); a.Message != c.want {
			t.Fatalf("held %v: %q\nwant %q", c.held, a.Message, c.want)
		}
		if asked.Load() != mID {
			t.Fatalf("check asked for %d, want %d", asked.Load(), mID)
		}
	}
}
