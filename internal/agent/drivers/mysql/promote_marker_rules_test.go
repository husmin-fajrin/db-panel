package mysql_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of the brief, character for character (P304 to P325).
// P304: the old master's marker names another server. Arguments: the old master (host:port), the marker as markerDescr gives it.
const wantMarkerOther = `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`

// P384 (was P305): the old master is locked but holds no marker; the cause is said as the usual one, not the only one. Argument: the old master.
const wantMarkerAbsent = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`

// P385 (was P383): P384 at the last read before writes open.
const wantMarkerAbsentLast = `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote, biasanya karena agent di master itu versi lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini dibatalkan. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`

// P306: the marker changed between the first and the last read before writes are opened. Arguments: the old master, the marker first read, the marker last read (markerDescr).
const wantMarkerChanged = `tanda kunci promote di master lama %s berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`

// P307, first read: the marker cannot be read. Arguments: the old master, the cause.
const wantMarkerUnreadFirst = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu; promote replika lain bisa dijalankan dari halaman masternya`

// P307, last read: the marker cannot be read. Arguments: the old master, the cause.
const wantMarkerUnreadLast = `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`

// P319: the marker's nonce was already used by this server. Argument: the old master.
const wantNonceUsed = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`

// P369 (owner ruling): P319 at the last read before writes open.
const wantNonceUsedLast = `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`

// P321: the old master's MySQL started again after the marker was written, with the start lock. Argument: the old master.
const wantBootChanged = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman masternya`

// P370 (owner ruling): P321 at the last read before writes open.
const wantBootChangedLast = `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan. Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman masternya`

// P324: the old master is locked for nobody. Argument: the old master.
const wantMarkerNobody = `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master`

// P325: the used-nonce list cannot be read. Arguments: the list's file, the cause.
const wantUsedListUnread = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

// P371 (owner ruling): P325 at the last read before writes open.
const wantUsedListUnreadLast = `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote dibatalkan. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

const (
	ruleSelfUUID  = "0123456789abcdef0123456789abcdef"
	ruleOtherUUID = "fedcba9876543210fedcba9876543210"
	ruleOldKey    = "10.0.0.1:3306"
	ruleBootAt    = int64(1_800_000_000)
	ruleStartLock = "/var/lib/dbpanel/" + mysql.StartLockFile
)

// markedState is a peer state read with dbpanel_repl whose two marker
// readings are m.
func markedState(m mysql.PromoteMarker) mysql.PeerState {
	return mysql.PeerState{Reachable: true, SuperReadOnly: true, ReadOnly: true, MarkerUser: "dbpanel_repl@10.1.1.1",
		MarkerA: m, MarkerC: m, BootEpoch: ruleBootAt}
}

func ruleLock(uuid, nonce string, boot int64) mysql.PromoteMarker {
	return mysql.PromoteMarker{Kind: mysql.MarkerLock, UUID: uuid, Nonce: nonce, Boot: boot}
}

func rulesDriver(t *testing.T) (*mysql.Driver, string) {
	t.Helper()
	dir := pinDir(t, "replica", ruleOldKey)
	return newPinRig(t, nil, dir).d, dir
}

// rulesDriverLegacy is rulesDriver for the rule tables that are about the
// nonce, the start time and the other conditions with the 62-character marker
// (ruleLock) as the valid one. They run only under the tag legacy62test; the
// refusal of that form (P408) is tested without it
// (TestCandidateRefuses62FirstOpeningP408).
func rulesDriverLegacy(t *testing.T) (*mysql.Driver, string) {
	t.Helper()
	mysql.NeedLegacy62(t)
	t.Cleanup(mysql.SetLegacyFirstOpening(true))
	return rulesDriver(t)
}

// TestFirstOpeningCheckTable: every marker form against every nonce state,
// start lock and start time gives exactly the brief's text (or none).
func TestFirstOpeningCheckTable(t *testing.T) {
	const (
		fresh = "00000000000000a1"
		spent = "00000000000000b2"
	)
	d, dir := rulesDriverLegacy(t)
	if err := os.WriteFile(filepath.Join(dir, mysql.UsedNoncesFile), []byte(spent+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken, brokenDir := rulesDriverLegacy(t)
	if err := os.WriteFile(filepath.Join(brokenDir, mysql.UsedNoncesFile), []byte("bukan-nomor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, brokenErr := broken.Pins().NonceUsed(fresh)
	if brokenErr == nil {
		t.Fatal("a corrupt used list read as readable")
	}
	brokenPath := filepath.Join(brokenDir, mysql.UsedNoncesFile)

	unreadable := markedState(mysql.PromoteMarker{})
	unreadable.MarkerErr = fmt.Errorf("SHOW GRANTS: ditolak")
	unreached := mysql.PeerState{Err: "10.0.0.1:3306: connection refused"}
	wrongUser := markedState(mysql.PromoteMarker{})
	wrongUser.MarkerUser = "root@localhost"
	differ := markedState(ruleLock(ruleSelfUUID, fresh, ruleBootAt))
	differ.MarkerC = ruleLock(ruleSelfUUID, spent, ruleBootAt)
	withStart := func(m mysql.PromoteMarker, boot int64) mysql.PeerState {
		st := markedState(m)
		st.InitFile, st.BootEpoch = ruleStartLock, boot
		return st
	}
	otherInit := markedState(ruleLock(ruleSelfUUID, fresh, ruleBootAt))
	otherInit.InitFile = "/etc/mysql/other-init.sql"
	otherInit.BootEpoch = ruleBootAt + 3600

	mine := ruleLock(ruleSelfUUID, fresh, ruleBootAt)
	for _, c := range []struct {
		name     string
		d        *mysql.Driver
		st       mysql.PeerState
		lastRead bool
		want     string // "" is nil
	}{
		{"lock for me, fresh, no start lock", d, markedState(mine), false, ""},
		{"lock for me, fresh, last read", d, markedState(mine), true, ""},
		{"lock for me, uuid with dashes in self", d, markedState(mine), false, ""},
		{"lock for another server", d, markedState(ruleLock(ruleOtherUUID, fresh, ruleBootAt)), false,
			fmt.Sprintf(wantMarkerOther, ruleOldKey, "kunci untuk server lain (server_uuid "+ruleOtherUUID+")")},
		{"nobody", d, markedState(mysql.PromoteMarker{Kind: mysql.MarkerNobody}), false, fmt.Sprintf(wantMarkerNobody, ruleOldKey)},
		{"absent", d, markedState(mysql.PromoteMarker{}), false, fmt.Sprintf(wantMarkerAbsent, ruleOldKey)},
		{"absent, last read", d, markedState(mysql.PromoteMarker{}), true, fmt.Sprintf(wantMarkerAbsentLast, ruleOldKey)},
		{"unreadable marker", d, unreadable, false, fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, "SHOW GRANTS: ditolak")},
		{"unreadable marker, last read", d, unreadable, true, fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, "SHOW GRANTS: ditolak")},
		{"old master not reached", d, unreached, false, fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, unreached.Err)},
		{"old master not reached, last read", d, unreached, true, fmt.Sprintf(wantMarkerUnreadLast, ruleOldKey, unreached.Err)},
		{"read with another account", d, wrongUser, false,
			fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, "dibaca dengan akun root@localhost, bukan dbpanel_repl")},
		{"two readings differ", d, differ, false, fmt.Sprintf(wantMarkerUnreadFirst, ruleOldKey, "dua pembacaan berbeda")},
		{"nonce used", d, markedState(ruleLock(ruleSelfUUID, spent, ruleBootAt)), false, fmt.Sprintf(wantNonceUsed, ruleOldKey)},
		{"nonce used, last read", d, markedState(ruleLock(ruleSelfUUID, spent, ruleBootAt)), true, fmt.Sprintf(wantNonceUsedLast, ruleOldKey)},
		{"used list unreadable", broken, markedState(mine), false, fmt.Sprintf(wantUsedListUnread, brokenPath, brokenErr)},
		{"used list unreadable, last read", broken, markedState(mine), true, fmt.Sprintf(wantUsedListUnreadLast, brokenPath, brokenErr)},
		{"another server's marker is P304 before the list is read", broken,
			markedState(ruleLock(ruleOtherUUID, fresh, ruleBootAt)), false,
			fmt.Sprintf(wantMarkerOther, ruleOldKey, "kunci untuk server lain (server_uuid "+ruleOtherUUID+")")},
		{"start lock, same boot", d, withStart(mine, ruleBootAt), false, ""},
		{"start lock, boot 2 s later", d, withStart(mine, ruleBootAt+2), false, ""},
		{"start lock, boot 2 s earlier", d, withStart(mine, ruleBootAt-2), false, ""},
		{"start lock, boot 3 s later", d, withStart(mine, ruleBootAt+3), false, fmt.Sprintf(wantBootChanged, ruleOldKey)},
		{"start lock, boot 3 s earlier", d, withStart(mine, ruleBootAt-3), false, fmt.Sprintf(wantBootChanged, ruleOldKey)},
		{"start lock, boot far later", d, withStart(mine, ruleBootAt+86400), false, fmt.Sprintf(wantBootChanged, ruleOldKey)},
		{"start lock, boot far later, last read", d, withStart(mine, ruleBootAt+86400), true, fmt.Sprintf(wantBootChangedLast, ruleOldKey)},
		{"another init_file ignores the boot", d, otherInit, false, ""},
		{"nonce used and boot changed: the nonce first", d, withStart(ruleLock(ruleSelfUUID, spent, ruleBootAt), ruleBootAt+60), false,
			fmt.Sprintf(wantNonceUsed, ruleOldKey)},
	} {
		t.Run(c.name, func(t *testing.T) {
			self := ruleSelfUUID
			if strings.Contains(c.name, "dashes") {
				self = ruleSelfUUID[:8] + "-" + ruleSelfUUID[8:12] + "-" + ruleSelfUUID[12:16] + "-" + ruleSelfUUID[16:20] + "-" + ruleSelfUUID[20:]
			}
			err := c.d.FirstOpeningCheck(c.st, self, ruleOldKey, c.lastRead)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("FirstOpeningCheck = %v; want nil", err)
			case c.want != "" && (err == nil || err.Error() != c.want):
				t.Fatalf("FirstOpeningCheck = %v\nwant %q", err, c.want)
			}
		})
	}
}

// TestFirstOpeningStartTimeTolerance: a master whose init_file names the start
// lock is the same start of MySQL within two seconds, never three; a master
// without it never has its start time looked at.
func TestFirstOpeningStartTimeTolerance(t *testing.T) {
	d, _ := rulesDriverLegacy(t)
	mine := ruleLock(ruleSelfUUID, "00000000000000c3", ruleBootAt)
	for delta := int64(-5); delta <= 5; delta++ {
		st := markedState(mine)
		st.InitFile, st.BootEpoch = ruleStartLock, ruleBootAt+delta
		err := d.FirstOpeningCheck(st, ruleSelfUUID, ruleOldKey, false)
		if delta >= -2 && delta <= 2 {
			if err != nil {
				t.Errorf("start lock, boot %+d s: %v; want nil", delta, err)
			}
		} else if want := fmt.Sprintf(wantBootChanged, ruleOldKey); err == nil || err.Error() != want {
			t.Errorf("start lock, boot %+d s: %v; want P321", delta, err)
		}
		st.InitFile = ""
		if err := d.FirstOpeningCheck(st, ruleSelfUUID, ruleOldKey, false); err != nil {
			t.Errorf("no start lock, boot %+d s: %v; want nil", delta, err)
		}
	}
}

// TestMarkerRuleForPicksByState: the rule follows whether this server holds
// a live promote record of this old master, nothing else; a record that
// cannot be read is an error, never "none".
func TestMarkerRuleForPicksByState(t *testing.T) {
	p := proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306}}
	at := time.Now().UTC().Truncate(time.Second)
	rec := mysql.Promoting{Mode: "planned", OldSource: ruleOldKey, At: at, Nonce: "00000000000000d4"}
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, d *mysql.Driver, dir string)
		want  mysql.MarkerRule
		err   bool
	}{
		{"no record", func(*testing.T, *mysql.Driver, string) {}, mysql.RuleFirstOpening, false},
		{"live record of this old master", func(t *testing.T, d *mysql.Driver, _ string) {
			if err := d.Pins().WritePromoting(rec); err != nil {
				t.Fatal(err)
			}
		}, mysql.RuleFinishing, false},
		{"live record without a nonce", func(t *testing.T, d *mysql.Driver, _ string) {
			r := rec
			r.Nonce = ""
			if err := d.Pins().WritePromoting(r); err != nil {
				t.Fatal(err)
			}
		}, mysql.RuleFinishing, false},
		{"record of another old master", func(t *testing.T, d *mysql.Driver, _ string) {
			r := rec
			r.OldSource = "10.0.0.9:3306"
			if err := d.Pins().WritePromoting(r); err != nil {
				t.Fatal(err)
			}
		}, mysql.RuleFirstOpening, false},
		{"record already promoted", func(t *testing.T, d *mysql.Driver, _ string) {
			if err := d.Pins().WritePromoting(rec); err != nil {
				t.Fatal(err)
			}
			if err := d.Pins().WritePromoted(mysql.Promoted{At: at, Mode: "planned", OldSource: ruleOldKey}); err != nil {
				t.Fatal(err)
			}
		}, mysql.RuleFirstOpening, false},
		{"record cannot be read", func(t *testing.T, _ *mysql.Driver, dir string) {
			writeRaw(t, dir, mysql.PromotingFile, "{bukan json")
		}, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, dir := rulesDriver(t)
			c.setup(t, d, dir)
			rule, got, err := d.MarkerRuleFor(p)
			if c.err {
				if err == nil {
					t.Fatalf("MarkerRuleFor = %v, no error; want an error", rule)
				}
				return
			}
			if err != nil || rule != c.want {
				t.Fatalf("MarkerRuleFor = %v, %v; want %v", rule, err, c.want)
			}
			if rule == mysql.RuleFinishing && got.Nonce != rec.Nonce && got.Nonce != "" {
				t.Errorf("record = %+v", got)
			}
		})
	}
}

// oldMasterMarkedAs makes the rig's old master read with the marker m on the reads
// that ask for a sign when lastRead is set, and on the others otherwise
// (the real read, with its flags, under a marker the test chose).
func oldMasterMarkedAs(t *testing.T, first, last func() mysql.PromoteMarker) (reads *int) {
	t.Helper()
	n := 0
	t.Cleanup(mysql.SetReadPeerMarked(func(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) mysql.PeerState {
		st := mysql.ReadPeerMarked(ctx, c, timeout, sign)
		n++
		m := first
		if sign != "" {
			m = last
		}
		st.MarkerUser = "dbpanel_repl@%"
		st.MarkerA = m()
		st.MarkerC = st.MarkerA
		st.MarkerErr = nil
		return st
	}))
	return &n
}

// TestVariantsRefusedFirstOpening: AG-1 variant 1 (the old master is locked
// for another candidate) and variant 2 (it was quarantined after a promote to
// another server: locked for nobody) are refused by this candidate with no
// record of its own; variant 0, no marker at all (an older agent), too.
func TestVariantsRefusedFirstOpening(t *testing.T) {
	for _, c := range []struct {
		name string
		m    mysql.PromoteMarker
		want string
	}{
		{"variant 1: locked for another candidate", ruleLock(ruleOtherUUID, "00000000000000e5", 1_800_000_000),
			fmt.Sprintf(wantMarkerOther, "%s", "kunci untuk server lain (server_uuid "+ruleOtherUUID+")")},
		{"variant 2: quarantined, locked for nobody", mysql.PromoteMarker{Kind: mysql.MarkerNobody}, fmt.Sprintf(wantMarkerNobody, "%s")},
		{"older agent: no marker", mysql.PromoteMarker{}, fmt.Sprintf(wantMarkerAbsent, "%s")},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			oldMasterMarkedAs(t, func() mysql.PromoteMarker { return c.m }, func() mysql.PromoteMarker { return c.m })
			r.wantFailed(r.run(r.params(proto.PromotePlanned)), fmt.Sprintf(c.want, r.source))
			if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
				t.Errorf("promoting record written: %s", got)
			}
		})
	}
}

// TestRecheckMarkerChangeP306: the marker read for the last time, under the
// write-open sign, differs from the first one: P306 and the existing restore
// (the replica replicates again, no record, nothing opened). An unreadable
// marker at the last read is P307 (last form); one that still names this
// server passes.
func TestRecheckMarkerChangeP306(t *testing.T) {
	for _, c := range []struct {
		name string
		last func(r *promoteRig) mysql.PromoteMarker
		want func(r *promoteRig) string
	}{
		{"nobody", func(*promoteRig) mysql.PromoteMarker { return mysql.PromoteMarker{Kind: mysql.MarkerNobody} },
			func(r *promoteRig) string {
				return fmt.Sprintf(wantMarkerChanged, r.source, "kunci versi lama untuk server ini", "tidak satu server pun")
			}},
		{"another server", func(*promoteRig) mysql.PromoteMarker { return ruleLock(ruleOtherUUID, "00000000000000f6", ruleBootAt) },
			func(r *promoteRig) string {
				return fmt.Sprintf(wantMarkerChanged, r.source, "kunci versi lama untuk server ini", "kunci untuk server lain (server_uuid "+ruleOtherUUID+")")
			}},
		{"a new lock for this server", func(r *promoteRig) mysql.PromoteMarker {
			return ruleLock(markerUUIDOf(r), "00000000000000a7", ruleBootAt)
		}, func(r *promoteRig) string {
			return fmt.Sprintf(wantMarkerChanged, r.source, "kunci versi lama untuk server ini", "kunci versi lama untuk server ini")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPromoteRig(t)
			execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
			first := ruleLock(markerUUIDOf(r), r.nonce, ruleBootAt)
			reads := oldMasterMarkedAs(t, func() mysql.PromoteMarker { return first }, func() mysql.PromoteMarker { return c.last(r) })
			r.wantFailed(r.run(r.params(proto.PromotePlanned)), c.want(r))
			if *reads < 2 {
				t.Errorf("%d marked reads; want the first and the last", *reads)
			}
			if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
				t.Errorf("promoting record left after the restore: %s", got)
			}
		})
	}
	t.Run("unreadable at the last read", func(t *testing.T) {
		r := newPromoteRig(t)
		execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
		t.Cleanup(mysql.SetReadPeerMarked(func(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) mysql.PeerState {
			st := mysql.ReadPeerMarked(ctx, c, timeout, sign)
			st.MarkerUser = "dbpanel_repl@%"
			st.MarkerA = ruleLock(markerUUIDOf(r), r.nonce, ruleBootAt)
			st.MarkerC = st.MarkerA
			if sign != "" {
				st.MarkerErr = fmt.Errorf("SHOW GRANTS: ditolak")
			}
			return st
		}))
		r.wantFailed(r.run(r.params(proto.PromotePlanned)), fmt.Sprintf(wantMarkerUnreadLast, r.source, "SHOW GRANTS: ditolak"))
	})
}

// markerUUIDOf is the rig candidate's server_uuid as a marker names it.
func markerUUIDOf(r *promoteRig) string { return strings.ReplaceAll(r.replicaServerID, "-", "") }

// TestMarkerRuleForUnreadableIsRefused: a promote record, or the role or
// promotion record that decide whether it is live, that cannot be read is an
// error with its own text, never "no record" (which would pick the
// first-opening rule).
func TestMarkerRuleForUnreadableIsRefused(t *testing.T) {
	p := proto.PromoteParams{Mode: proto.PromotePlanned, OldSource: proto.PeerCred{Host: "10.0.0.1", Port: 3306}}
	rec := mysql.Promoting{Mode: "planned", OldSource: ruleOldKey, At: time.Now().UTC(), Nonce: "00000000000000d4"}
	t.Run("promote record", func(t *testing.T) {
		d, dir := rulesDriver(t)
		writeRaw(t, dir, mysql.PromotingFile, "{bukan json")
		_, _, err := d.MarkerRuleFor(p)
		if err == nil || !strings.Contains(err.Error(), "catatan promote di server ini tidak bisa dibaca") {
			t.Fatalf("MarkerRuleFor = %v; want P184", err)
		}
	})
	t.Run("promoted record", func(t *testing.T) {
		d, dir := rulesDriver(t)
		if err := d.Pins().WritePromoting(rec); err != nil {
			t.Fatal(err)
		}
		writeRaw(t, dir, mysql.PromotedFile, "{bukan json")
		_, _, err := d.MarkerRuleFor(p)
		if err == nil || !strings.Contains(err.Error(), "peran atau catatan promosi server ini tidak bisa dibaca") {
			t.Fatalf("MarkerRuleFor = %v; want P336", err)
		}
	})
}

// TestPlannedPromoteUnreadableRecordRefuses: a planned promote on a server
// whose promote record cannot be read changes nothing (P184).
func TestPlannedPromoteUnreadableRecordRefuses(t *testing.T) {
	r := newPromoteRig(t)
	execAll(t, r.mdb, "SET GLOBAL super_read_only = ON")
	writeRaw(t, r.dir, mysql.PromotingFile, "{bukan json")
	r.wantFailed(r.run(r.params(proto.PromotePlanned)), "catatan promote di server ini tidak bisa dibaca")
	if got := pinFile(t, r.dir, mysql.PromotingFile); got != "{bukan json" {
		t.Errorf("promote record = %q; want it left as it was", got)
	}
}

// TestMasterInFactRefusedWithoutOwnLock (review I1): a candidate that holds
// transactions the old master lacks, with no promote record, is the master in
// fact and a run opens writes; it does so only under a lock marker for this
// server with a nonce never used. Another server's lock, nobody, no marker, a
// used nonce and an unreadable marker each refuse with their exact text, with
// both flags and replication as they were and no promote record written. Both
// flag states that reach the branch are covered.
func TestMasterInFactRefusedWithoutOwnLock(t *testing.T) {
	const spent = "00000000000000b2"
	for _, fully := range []bool{true, false} {
		for _, c := range []struct {
			name string
			m    func(r *promoteRig) mysql.PromoteMarker
			err  error
			want func(r *promoteRig) string
		}{
			{"another server", func(*promoteRig) mysql.PromoteMarker { return ruleLock(ruleOtherUUID, "00000000000000e5", ruleBootAt) }, nil,
				func(r *promoteRig) string {
					return fmt.Sprintf(wantMarkerOther, r.source, "kunci untuk server lain (server_uuid "+ruleOtherUUID+")")
				}},
			{"nobody", func(*promoteRig) mysql.PromoteMarker { return mysql.PromoteMarker{Kind: mysql.MarkerNobody} }, nil,
				func(r *promoteRig) string { return fmt.Sprintf(wantMarkerNobody, r.source) }},
			{"absent", func(*promoteRig) mysql.PromoteMarker { return mysql.PromoteMarker{} }, nil,
				func(r *promoteRig) string { return fmt.Sprintf(wantMarkerAbsent, r.source) }},
			{"used nonce", func(r *promoteRig) mysql.PromoteMarker { return ruleLock(markerUUIDOf(r), spent, ruleBootAt) }, nil,
				func(r *promoteRig) string { return fmt.Sprintf(wantNonceUsed, r.source) }},
			{"unreadable", func(*promoteRig) mysql.PromoteMarker { return mysql.PromoteMarker{} }, fmt.Errorf("SHOW GRANTS: ditolak"),
				func(r *promoteRig) string {
					return fmt.Sprintf(wantMarkerUnreadFirst, r.source, "SHOW GRANTS: ditolak")
				}},
		} {
			name := c.name + "/read_only_only"
			if fully {
				name = c.name + "/on_on"
			}
			t.Run(name, func(t *testing.T) {
				r, peer := ownTxRigMarked(t, mysql.PeerState{}, false)
				if fully {
					execAll(t, r.rdb, "SET PERSIST super_read_only = ON")
				}
				writeRaw(t, r.dir, mysql.UsedNoncesFile, spent+"\n")
				st := markedState(c.m(r))
				st.MarkerUser, st.MarkerErr = "dbpanel_repl@%", c.err
				st.GTIDExecuted = gtidExecuted(t, r.mdb)
				peer.set(st)
				flags, repl := readFlags(t, r.replica), replState(t, r.rdb)
				d := r.runExpired()
				if d.OK || d.Error != c.want(r) {
					t.Fatalf("promote = ok %v, %q\nwant %q", d.OK, d.Error, c.want(r))
				}
				if got := readFlags(t, r.replica); got != flags {
					t.Errorf("flags %s, before %s", got, flags)
				}
				if got := pinFile(t, r.dir, mysql.PromotingFile); got != "" {
					t.Errorf("promote record written: %s", got)
				}
				time.Sleep(time.Second)
				if got := replState(t, r.rdb); got != repl {
					t.Errorf("replication %s, before %s", got, repl)
				}
			})
		}
	}
}

// TestBehindRefusalNamesStartReplika: the refusal of a candidate that lacks
// transactions of the old master tells a held replica the way out (the
// conditional clause of P337), whole string; a replica that is only behind
// still reads "tunggu replika menyusul".
func TestBehindRefusalNamesStartReplika(t *testing.T) {
	err := mysql.BehindRefusal("10.0.0.1:3306", "aaaa:1-5")
	const want = `replika ini belum menerapkan semua transaksi master lama 10.0.0.1:3306 (kurang: aaaa:1-5); tunggu replika menyusul lalu ulangi promote. Bila server ini ditahan, tekan "Start replika" di halaman replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu ulangi promote`
	if err == nil || err.Error() != want {
		t.Errorf("refusal = %v; want\n%s", err, want)
	}
}

// TestRuleCheckRekeyedAbsentForms: under the finishing rule a re-keyed record
// meets no marker: P384 at the first read, its last-read form (P385) at the
// last read; a record that is not re-keyed passes either read.
func TestRuleCheckRekeyedAbsentForms(t *testing.T) {
	d, _ := rulesDriver(t)
	rec := mysql.Promoting{Mode: proto.PromotePlanned, OldSource: ruleOldKey, Nonce: "00000000000000a1", Rekeyed: true}
	st := markedState(mysql.PromoteMarker{})
	for _, c := range []struct {
		name     string
		rekeyed  bool
		lastRead bool
		want     string
	}{
		{"re-keyed, first read", true, false, fmt.Sprintf(wantMarkerAbsent, ruleOldKey)},
		{"re-keyed, last read", true, true, fmt.Sprintf(wantMarkerAbsentLast, ruleOldKey)},
		{"not re-keyed, first read", false, false, ""},
		{"not re-keyed, last read", false, true, ""},
	} {
		r := rec
		r.Rekeyed = c.rekeyed
		err := d.RuleCheck(mysql.RuleFinishing, r, st, ruleSelfUUID, ruleOldKey, c.lastRead)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: ruleCheck = %q\nwant %q", c.name, got, c.want)
		}
	}
}
