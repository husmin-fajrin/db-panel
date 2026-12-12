package mysql_test

import (
	"errors"
	"fmt"
	"github.com/husmin-fajrin/db-panel/internal/proto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
)

const (
	wantCauseSuperMissing = "persisted_globals_load OFF dan konfigurasi MySQL menyalakan read_only tetapi tidak super_read_only, jadi akun MySQL dengan hak SUPER bisa menulis di server ini sesudah MySQL dinyalakan ulang"
	wantExitSuperMissing  = "Tambahkan super_read_only=ON ke konfigurasi MySQL atau hapus persisted_globals_load=OFF dari konfigurasi MySQL, lalu restart MySQL dan ulangi langkah ini"
)

// TestLoadRuleCauseReadOnlyWithoutSuper (R236 a, P436): persisted_globals_load
// OFF and option files that turn read_only on and not super_read_only: the
// cause names exactly that, with its exit, never "tidak menyalakan read_only".
func TestLoadRuleCauseReadOnlyWithoutSuper(t *testing.T) {
	for _, role := range []string{"unassigned", "replica"} {
		for _, c := range loadCommands {
			t.Run(role+"/"+c.cmd, func(t *testing.T) {
				f := newLdFake(false, false, "", "")
				f.channel = channelFor(c.cmd)
				f.globalsLoad = false
				r := newLdRig(t, role, f)
				r.h.setOptions(t, "read_only=ON")
				roleSentence := wantRoleReplica
				if role == "unassigned" {
					roleSentence = wantRoleUnassigned
					if channelFor(c.cmd) {
						roleSentence = wantRoleFormerReplica
					}
				}
				want := p430(c.cmd, wantCauseSuperMissing, fmt.Sprintf(wantStateRestart, "ON", "ON"), roleSentence+" "+wantExitSuperMissing)
				if got := refusal(t, r.dispatch(c.cmd, c.params)); got != want {
					t.Errorf("got\n%s\nwant\n%s", got, want)
				}
			})
		}
	}
}

// TestLoadRuleCauseOptionFilesUnreadable (R236 b): the option files cannot
// be read (print-defaults fails and the managed file is not readable): the
// refusal is the unread form with the error, not a claim about their content.
func TestLoadRuleCauseOptionFilesUnreadable(t *testing.T) {
	for _, c := range loadCommands {
		t.Run(c.cmd, func(t *testing.T) {
			f := newLdFake(false, false, "", "")
			f.channel = channelFor(c.cmd)
			f.globalsLoad = false
			r := newLdRig(t, "replica", f)
			path := filepath.Join(r.h.dir, mysql.IncludeFile)
			os.Remove(path)
			if err := os.Mkdir(path, 0o755); err != nil { // reading a directory fails
				t.Fatal(err)
			}
			got := refusal(t, r.dispatch(c.cmd, c.params))
			if !strings.Contains(got, "(keadaan baca-saja tidak bisa dibaca: ") || !strings.Contains(got, path) ||
				!strings.HasSuffix(got, wantExitUnread) || strings.Contains(got, "tidak menyalakan read_only") {
				t.Errorf("got\n%s\nwant the unread form naming %s", got, path)
			}
		})
	}
}

// TestLoadRuleHeldStartReplicaReadErrorRefuses (review m-3): a held server
// whose flags cannot be read is not released: the rule refuses with the
// unread form, under promoteMu, and the hold stays.
func TestLoadRuleHeldStartReplicaReadErrorRefuses(t *testing.T) {
	f := newLdFake(true, true, "OFF", "OFF")
	r := newLdRig(t, "replica", f)
	if err := r.d.Pins().WritePromoting(mysql.Promoting{Mode: proto.PromoteEmergency, OldSource: ldSrc, At: holdMarkerAt}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Pins().WriteHold(mysql.Hold{OldSource: ldSrc, At: holdMarkerAt, Cause: mysql.HoldCauseRestore}); err != nil {
		t.Fatal(err)
	}
	f.readErr = errors.New("baca gagal")
	src := proto.PeerCred{Host: "10.0.0.1", Port: 3306, User: "dbpanel_repl", Password: "rahasia"}
	got := refusal(t, r.dispatch("mysql.startReplica", proto.StartReplicaParams{Source: &src}))
	want := p430("mysql.startReplica", fmt.Sprintf(wantCauseUnread, "baca gagal"), fmt.Sprintf(wantStateUnread, "baca gagal"), wantExitUnread)
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if pinFile(t, r.dir, mysql.HoldFile) == "" {
		t.Error("the hold went with a refused read")
	}
	if len(f.persists()) != 0 {
		t.Errorf("statements sent: %q", f.persists())
	}
}

// TestLoadRuleExitsNameNoButton (N-1): the three synchronous commands show
// their refusal where there is no Ulangi button, so no exit of P430 or
// P436 may name one; "ulangi langkah ini" is the wording.
func TestLoadRuleExitsNameNoButton(t *testing.T) {
	for _, exit := range []string{wantExitLock, wantExitNotROUnassigned, wantExitNotROReplica, wantExitUnread, wantExitOther, wantExitSuperMissing} {
		if strings.Contains(exit, "tekan Ulangi") || strings.Contains(exit, "Ulangi dari tahap") {
			t.Errorf("exit names a button: %s", exit)
		}
	}
}

// TestLoadRuleRoleSentenceWithEvidence (R238): on unassigned, with
// evidence of a former replica (here a channel, E3) the role sentence is
// P432's, naming set-role master; without evidence it is P430's.
func TestLoadRuleRoleSentenceWithEvidence(t *testing.T) {
	for _, withChannel := range []bool{true, false} {
		f := newLdFake(false, false, "", "")
		f.channel = withChannel
		f.globalsLoad = false
		r := newLdRig(t, "unassigned", f)
		got := refusal(t, r.dispatch("mysql.configureReplication", loadCommands[0].params))
		want, other := wantRoleUnassigned, wantRoleFormerReplica
		if withChannel {
			want, other = other, want
		}
		if !strings.Contains(got, want) || strings.Contains(got, other) {
			t.Errorf("channel %v: got\n%s\nwant the sentence %q only", withChannel, got, want)
		}
	}
}
