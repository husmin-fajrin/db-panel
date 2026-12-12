package mysql_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The release rule (spec 5.2b, R225): on a replica, a quarantined server and
// an unassigned server with evidence of a former replica, resetReplica,
// releaseRole and restart store read-only ON/ON first, or are refused
// (P432) before anything else is sent. The tests run the commands through
// the registry against the scripted MySQL of load_rule_test.go.

// The texts of spec section 9 (P432, P433), typed here on their own.
const (
	wantP432Format = "perintah %s ditolak: server ini %s, dan agent tidak bisa memastikan MySQL di server ini tetap baca-saja sesudah dinyalakan ulang (%s). %s %s %s"

	wantWordsReplica     = "berperan replika"
	wantWordsQuarantined = "dikarantina"
	wantWordsFormer      = "bekas replika"
	wantWordsMaybe       = "mungkin bekas replika (buktinya tidak bisa dibaca)"

	wantNotDoneRestart = "MySQL tidak dinyalakan ulang."
	wantNotDoneReset   = "Pengaturan replikasi tidak dihapus."
	wantNotDoneRelease = "Peran replika tidak dilepas."

	wantP433Head = "MySQL di server ini menyala bisa ditulis (read_only=%s, super_read_only=%s) walau nilai baca-saja sudah disimpan, " +
		"jadi ada pengaturan MySQL yang menimpanya (misalnya read_only=OFF di baris perintah mysqld atau di berkas konfigurasi yang dibaca sesudahnya). "
	wantP433OK   = "Agent menguncinya lagi %d ms sesudah MySQL siap. Hapus pengaturan itu agar server ini menyala baca-saja."
	wantP433Fail = "Penguncian ulang gagal: %v. Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON; lalu hapus pengaturan itu."
)

const restartMarker = "<restart>"

// Service makes ldHost a host that can restart: the restart is logged and
// sets the flags as MySQL would start (onRestart, else from the stored
// values).
func (h *ldHost) Service() mysql.ServiceController { return ldService{h} }

func (h *ldHost) ValidateConfig(context.Context) error { return nil }

type ldService struct{ h *ldHost }

func (s ldService) Start(context.Context) error                    { return nil }
func (s ldService) Stop(context.Context) error                     { return nil }
func (s ldService) IsActive(context.Context) (bool, error)         { return true, nil }
func (s ldService) WaitReady(context.Context, time.Duration) error { return nil }
func (s ldService) Restart(context.Context) error {
	f := s.h.f
	f.mu.Lock()
	f.log = append(f.log, restartMarker)
	f.mu.Unlock()
	if s.h.onRestart != nil {
		s.h.onRestart()
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sro = f.stSRO == "ON"
	f.ro = f.stRO == "ON" || f.sro
	return nil
}

// setFlags sets the fake's flags now.
func (f *ldFake) setFlags(ro, sro bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ro, f.sro = ro, sro
}

// releaseCmds are the three commands of the rule.
var releaseCmds = []string{"mysql.resetReplica", "mysql.releaseRole", "mysql.restart"}

func p432(cmd, words, cause, state, rest string) string {
	return fmt.Sprintf(wantP432Format, cmd, words, cause, notDoneOf(cmd), state, rest)
}

func notDoneOf(cmd string) string {
	switch cmd {
	case "mysql.restart":
		return wantNotDoneRestart
	case "mysql.resetReplica":
		return wantNotDoneReset
	}
	return wantNotDoneRelease
}

// A server the rule covers: its role and the kind of evidence on an
// unassigned one.
type relCase struct {
	name     string
	role     string
	evidence string // unassigned only: "channel", "record", "unreadable"
	words    string
}

var relCases = []relCase{
	{"replica", "replica", "", wantWordsReplica},
	{"quarantined", "quarantined", "", wantWordsQuarantined},
	{"unassigned E3", "unassigned", "channel", wantWordsFormer},
	{"unassigned E2", "unassigned", "record", wantWordsFormer},
	{"unassigned unreadable evidence", "unassigned", "unreadable", wantWordsMaybe},
}

// relRig is a rig for c and cmd over f: the evidence is set up, and a
// channel exists where the command needs one.
func relRig(t *testing.T, c relCase, cmd string, f *ldFake) *ldRig {
	t.Helper()
	switch {
	case c.evidence == "channel":
		f.channel = true
	case c.evidence == "":
		f.channel = cmd == "mysql.resetReplica" // E2 is written from the channel
	}
	r := newLdRig(t, c.role, f)
	switch c.evidence {
	case "record":
		frWriteRecord(t, r.dir, mysql.FormerReplica{Source: ldSrc, At: frWhen})
	case "unreadable":
		if err := os.WriteFile(filepath.Join(r.dir, mysql.FormerReplicaFile), []byte("{not json\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// skipRoleRefused: releaseRole on a quarantined server is refused by the
// role table before the rule (quarantine leaves only by a rebuild).
func skipRoleRefused(c relCase, cmd string) bool {
	return c.role == "quarantined" && cmd == "mysql.releaseRole"
}

// TestReleaseRuleLocksFirst: each command on each covered server, with the
// stored values OFF or absent and a block without read_only: LockWrites
// goes first (through the bounded helper, its lock_wait_timeout before it),
// before E2, any replication statement, the pin's release and the restart;
// the answer carries P431 with the command's name.
func TestReleaseRuleLocksFirst(t *testing.T) {
	type state struct {
		name        string
		ro, sro     bool
		stRO, stSRO string
	}
	states := []state{
		{"OFF/OFF stored OFF", false, false, "OFF", "OFF"},
		{"ON/OFF stored absent, block without read_only", true, false, "", ""},
		{"ON/ON stored OFF", true, true, "OFF", "OFF"},
	}
	for _, c := range relCases {
		for _, cmd := range releaseCmds {
			if skipRoleRefused(c, cmd) {
				continue
			}
			for _, st := range states {
				t.Run(c.name+"/"+cmd+"/"+st.name, func(t *testing.T) {
					f := newLdFake(st.ro, st.sro, st.stRO, st.stSRO)
					r := relRig(t, c, cmd, f)
					resp := r.dispatch(cmd, nil)
					if !resp.OK {
						t.Fatalf("%s = %+v", cmd, resp.Error)
					}
					want := []string{"SET PERSIST super_read_only = ON", "SET PERSIST read_only = ON"}
					if got := f.persists(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
						t.Fatalf("lock statements = %q, want %q", got, want)
					}
					log := f.logged()
					lock := firstOf(log, "SET PERSIST super_read_only = ON")
					if to := firstOf(log, "SET SESSION lock_wait_timeout = 10"); to < 0 || to > lock {
						t.Errorf("the lock statement is not preceded by its lock_wait_timeout: %q", log)
					}
					for _, later := range []string{"STOP REPLICA", "RESET REPLICA", "CHANGE REPLICATION", restartMarker} {
						if i := firstOf(log, later); i >= 0 && i < lock {
							t.Errorf("%q was sent before the lock", later)
						}
					}
					var warning string
					switch cmd {
					case "mysql.restart":
						warning = decode[proto.RestartResult](t, resp).Warning
					default:
						warning = decode[proto.WarningResult](t, resp).Warning
					}
					wantW := wantP431(cmd, onOffText(st.ro), onOffText(st.sro), true)
					if st.ro && st.sro {
						wantW = fmt.Sprintf(wantP431Stored, cmd)
					}
					if warning != wantW {
						t.Errorf("warning:\n%s\nwant\n%s", warning, wantW)
					}
					if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
						t.Errorf("flags = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
					}
				})
			}
		}
	}
}

// TestReleaseRuleLockedSendsNothing: a covered server that is ON/ON and
// stored ON is sent no lock and no P431.
func TestReleaseRuleLockedSendsNothing(t *testing.T) {
	for _, c := range relCases {
		for _, cmd := range releaseCmds {
			if skipRoleRefused(c, cmd) {
				continue
			}
			t.Run(c.name+"/"+cmd, func(t *testing.T) {
				f := newLdFake(true, true, "ON", "ON")
				r := relRig(t, c, cmd, f)
				resp := r.dispatch(cmd, nil)
				if !resp.OK {
					t.Fatalf("%s = %+v", cmd, resp.Error)
				}
				if len(f.persists()) != 0 || f.count("SET SESSION lock_wait_timeout") != 0 {
					t.Errorf("a locked server was sent %q", f.logged())
				}
				if len(resp.Result) != 0 && string(resp.Result) != "null" {
					if cmd == "mysql.restart" {
						if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
							t.Errorf("warning %q", w)
						}
					} else {
						t.Errorf("result = %s, want none", resp.Result)
					}
				}
			})
		}
	}
}

// TestReleaseRuleP432EveryFormStateTrue: the four causes, for each covered
// server and each command: the second %s names the server, the fourth what
// was not done, the fifth is the state as read again, the sixth the role
// sentence (the unassigned one is P432's own, never "buka lagi dari panel")
// and the exit of the cause. Nothing else is sent: no E2, no replication
// statement, no pin released and no restart.
func TestReleaseRuleP432EveryFormStateTrue(t *testing.T) {
	boom := errors.New("kunci gagal")
	roleSentence := func(c relCase) string {
		if c.role == "unassigned" {
			return wantRoleFormerReplica
		}
		return wantRoleReplica
	}
	for _, c := range relCases {
		for _, cmd := range releaseCmds {
			if skipRoleRefused(c, cmd) {
				continue
			}
			t.Run(c.name+"/"+cmd, func(t *testing.T) {
				untouched := func(r *ldRig, f *ldFake, e2, role string) {
					t.Helper()
					assertNothingElse(t, f)
					if got := pinFile(t, r.dir, mysql.FormerReplicaFile); got != e2 {
						t.Errorf("the former-replica record changed:\n%q\nwas\n%q", got, e2)
					}
					if got := pinFile(t, r.dir, mysql.RoleFile); got != role {
						t.Errorf("role pin = %q, was %q", got, role)
					}
				}
				snapshot := func(r *ldRig) (string, string) {
					return pinFile(t, r.dir, mysql.FormerReplicaFile), pinFile(t, r.dir, mysql.RoleFile)
				}

				// 1. the lock fails before anything landed: still writable.
				f := newLdFake(false, false, "OFF", "OFF")
				f.failStmt["SET PERSIST super_read_only = ON"] = boom
				r := relRig(t, c, cmd, f)
				e2, role := snapshot(r)
				got := refusal(t, r.dispatch(cmd, nil))
				head := fmt.Sprintf("perintah %s ditolak: server ini %s, dan agent tidak bisa memastikan MySQL di server ini tetap baca-saja sesudah dinyalakan ulang (penguncian gagal: ", cmd, c.words)
				if !strings.HasPrefix(got, head) || !strings.Contains(got, "kunci gagal") ||
					!strings.HasSuffix(got, "). "+notDoneOf(cmd)+" "+fmt.Sprintf(wantStateOpen, "OFF", "OFF")+" "+wantExitLock) {
					t.Errorf("lock failed, nothing landed:\n%s", got)
				}
				if strings.Contains(got, wantRoleReplica) || strings.Contains(got, wantRoleFormerReplica) || strings.Contains(got, wantRoleUnassigned) {
					t.Errorf("a role sentence about read-only follows a server that still takes writes:\n%s", got)
				}
				untouched(r, f, e2, role)

				// 2. super_read_only landed, read_only did not: locked now.
				f = newLdFake(false, false, "OFF", "OFF")
				f.failStmt["SET PERSIST read_only = ON"] = boom
				r = relRig(t, c, cmd, f)
				e2, role = snapshot(r)
				got = refusal(t, r.dispatch(cmd, nil))
				if !strings.HasPrefix(got, head) ||
					!strings.HasSuffix(got, "). "+notDoneOf(cmd)+" "+fmt.Sprintf(wantStateNow, "ON", "ON")+" "+roleSentence(c)+" "+wantExitLock) {
					t.Errorf("lock failed after super_read_only landed:\n%s", got)
				}
				untouched(r, f, e2, role)

				// 3. persisted_globals_load OFF and a block without
				// read_only: locked now, writable after a restart.
				f = newLdFake(false, false, "", "")
				f.globalsLoad = false
				r = relRig(t, c, cmd, f)
				e2, role = snapshot(r)
				exit := wantExitNotROReplica
				if c.role == "unassigned" {
					exit = wantExitNotROUnassigned
				}
				want := p432(cmd, c.words, wantCauseNotReadOnly, fmt.Sprintf(wantStateRestart, "ON", "ON"), roleSentence(c)+" "+exit)
				if got := refusal(t, r.dispatch(cmd, nil)); got != want {
					t.Errorf("not read-only after a restart:\n%s\nwant\n%s", got, want)
				}
				untouched(r, f, e2, role)

				// 4. the flags cannot be read.
				f = newLdFake(false, false, "OFF", "OFF")
				f.readErr = errors.New("baca gagal")
				r = relRig(t, c, cmd, f)
				e2, role = snapshot(r)
				want = p432(cmd, c.words, fmt.Sprintf(wantCauseUnread, "baca gagal"), fmt.Sprintf(wantStateUnread, "baca gagal"), wantExitUnread)
				if got := refusal(t, r.dispatch(cmd, nil)); got != want {
					t.Errorf("unreadable:\n%s\nwant\n%s", got, want)
				}
				if len(f.persists()) != 0 {
					t.Errorf("flags that cannot be read were locked: %q", f.persists())
				}
				untouched(r, f, e2, role)

				// 5. another lift is open: nothing is locked under it.
				f = newLdFake(false, false, "OFF", "OFF")
				r = relRig(t, c, cmd, f)
				e2, role = snapshot(r)
				holdLiftLock(t, r.lift)
				want = p432(cmd, c.words, wantCauseOther, fmt.Sprintf(wantStateOpen, "OFF", "OFF"), wantExitOther)
				if got := refusal(t, r.dispatch(cmd, nil)); got != want {
					t.Errorf("another lift:\n%s\nwant\n%s", got, want)
				}
				if len(f.persists()) != 0 {
					t.Errorf("a lock was sent under another lift: %q", f.persists())
				}
				untouched(r, f, e2, role)
			})
		}
	}
}

// TestRestartReplicaBlockOnNoLock: only the state after the start counts for
// restart, since MySQL is about to be stopped: a replica whose block (or
// stored values) start it read-only is sent no lock, whatever the flags
// are now. This is the honest "Buat replika" restart.
func TestRestartReplicaBlockOnNoLock(t *testing.T) {
	for _, c := range relCases {
		t.Run(c.name+"/block ON", func(t *testing.T) {
			f := newLdFake(false, false, "", "")
			r := relRig(t, c, "mysql.restart", f)
			r.h.setOptions(t, "read_only=ON", "super_read_only=ON")
			r.h.onRestart = func() { f.setFlags(true, true) }
			resp := r.dispatch("mysql.restart", nil)
			if !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			if len(f.persists()) != 0 || f.count("SET SESSION lock_wait_timeout") != 0 {
				t.Errorf("a replica whose block is ON was sent %q", f.logged())
			}
			if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
				t.Errorf("warning %q", w)
			}
		})
		t.Run(c.name+"/stored ON", func(t *testing.T) {
			f := newLdFake(false, false, "ON", "ON")
			r := relRig(t, c, "mysql.restart", f)
			if resp := r.dispatch("mysql.restart", nil); !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			if len(f.persists()) != 0 {
				t.Errorf("stored ON values were sent %q", f.persists())
			}
		})
	}
}

// TestReleaseRuleUnassignedNoEvidenceUnchanged: an unassigned server with no
// evidence is sent nothing of the rule, by any of the three commands.
func TestReleaseRuleUnassignedNoEvidenceUnchanged(t *testing.T) {
	for _, cmd := range releaseCmds {
		t.Run(cmd, func(t *testing.T) {
			f := newLdFake(false, false, "OFF", "OFF")
			r := newLdRig(t, "unassigned", f)
			resp := r.dispatch(cmd, nil)
			if !resp.OK {
				t.Fatalf("%s = %+v", cmd, resp.Error)
			}
			if len(f.persists()) != 0 || f.count("SET SESSION lock_wait_timeout") != 0 {
				t.Errorf("a server without evidence was sent %q", f.logged())
			}
			if cmd == "mysql.restart" {
				if w := decode[proto.RestartResult](t, resp).Warning; w != "" {
					t.Errorf("warning %q", w)
				}
			}
		})
	}
}

// TestRestartWritableAfterStartP433: an overriding setting leaves the flags
// OFF once MySQL is ready although ON/ON is stored: the agent locks again
// at that moment and answers OK with P433 (the measured milliseconds); when
// the lock fails the answer is an error with P433's second form.
func TestRestartWritableAfterStartP433(t *testing.T) {
	for _, c := range relCases {
		t.Run(c.name+"/relocked", func(t *testing.T) {
			f := newLdFake(true, true, "ON", "ON")
			r := relRig(t, c, "mysql.restart", f)
			r.h.onRestart = func() { f.setFlags(false, false) }
			resp := r.dispatch("mysql.restart", nil)
			if !resp.OK {
				t.Fatalf("restart = %+v", resp.Error)
			}
			log := f.logged()
			if rs, lock := firstOf(log, restartMarker), firstOf(log, "SET PERSIST super_read_only = ON"); rs < 0 || lock < rs {
				t.Errorf("the lock does not follow the restart: %q", log)
			}
			if len(f.persists()) != 2 {
				t.Errorf("lock statements = %q", f.persists())
			}
			w := decode[proto.RestartResult](t, resp).Warning
			re := regexp.MustCompile("^" + regexp.QuoteMeta(fmt.Sprintf(wantP433Head, "OFF", "OFF")) +
				regexp.QuoteMeta(strings.Replace(fmt.Sprintf(wantP433OK, 123456), "123456", "@@", 1)) + "$")
			re = regexp.MustCompile(strings.Replace(re.String(), "@@", `\d+`, 1))
			if !re.MatchString(w) {
				t.Errorf("warning:\n%s", w)
			}
			if ro, sro, _, _ := f.flags(); !ro || !sro {
				t.Errorf("flags after the answer = %v/%v, want ON/ON", ro, sro)
			}
		})
		t.Run(c.name+"/relock fails", func(t *testing.T) {
			boom := errors.New("kunci gagal")
			f := newLdFake(true, true, "ON", "ON")
			r := relRig(t, c, "mysql.restart", f)
			r.h.onRestart = func() {
				f.setFlags(false, false)
				f.mu.Lock()
				f.failStmt["SET PERSIST super_read_only = ON"] = boom
				f.mu.Unlock()
			}
			resp := r.dispatch("mysql.restart", nil)
			got := refusal(t, resp)
			head := fmt.Sprintf(wantP433Head, "OFF", "OFF") + "Penguncian ulang gagal: "
			tail := ". Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON; lalu hapus pengaturan itu."
			if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) || !strings.Contains(got, "kunci gagal") {
				t.Errorf("error:\n%s", got)
			}
			if !strings.HasSuffix(wantP433Fail, tail) {
				t.Error("the test's own tail drifted from the spec text")
			}
		})
	}
	// A master or a server without evidence comes up writable by design.
	t.Run("unassigned without evidence is not checked", func(t *testing.T) {
		f := newLdFake(true, true, "ON", "ON")
		r := newLdRig(t, "unassigned", f)
		r.h.onRestart = func() { f.setFlags(false, false) }
		resp := r.dispatch("mysql.restart", nil)
		if !resp.OK {
			t.Fatalf("restart = %+v", resp.Error)
		}
		if len(f.persists()) != 0 {
			t.Errorf("a server without evidence was locked after its restart: %q", f.persists())
		}
	})
}

// TestRestartUnreadableAfterStart (P437, not in the spec): MySQL is up but
// its flags cannot be read.
func TestRestartUnreadableAfterStart(t *testing.T) {
	f := newLdFake(true, true, "ON", "ON")
	r := newLdRig(t, "replica", f)
	r.h.onRestart = func() {
		f.setFlags(true, true)
		f.mu.Lock()
		f.readErr = errors.New("baca gagal")
		f.mu.Unlock()
	}
	got := refusal(t, r.dispatch("mysql.restart", nil))
	want := "MySQL sudah dinyalakan ulang, tetapi keadaan baca-saja-nya tidak bisa dibaca (baca gagal), jadi agent tidak bisa memastikan server ini baca-saja. " +
		"Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;"
	if got != want {
		t.Errorf("error:\n%s\nwant\n%s", got, want)
	}
}

// TestStopReplicaNotCovered: stopReplica keeps the emergency stop of
// replication: it locks nothing, on any covered server.
func TestStopReplicaNotCovered(t *testing.T) {
	for _, c := range relCases {
		t.Run(c.name, func(t *testing.T) {
			f := newLdFake(false, false, "OFF", "OFF")
			r := relRig(t, c, "mysql.stopReplica", f)
			f.channel = true
			resp := r.dispatch("mysql.stopReplica", nil)
			if !resp.OK {
				t.Fatalf("stopReplica = %+v", resp.Error)
			}
			if len(f.persists()) != 0 || f.count("SET SESSION lock_wait_timeout") != 0 {
				t.Errorf("stopReplica sent %q", f.persists())
			}
			if f.count("STOP REPLICA") == 0 {
				t.Error("stopReplica did not stop replication")
			}
		})
	}
}

// TestReleaseRuleUnderMuatBukaMu: the rule runs inside muatBukaMu, as the
// load rule does. An opener (setReadOnly{off}) that comes in after the lock
// and before the pin is written waits, and then meets the evidence: the
// server never ends writable.
func TestReleaseRuleUnderMuatBukaMu(t *testing.T) {
	for _, cmd := range []string{"mysql.resetReplica", "mysql.releaseRole"} {
		t.Run(cmd, func(t *testing.T) {
			// Unassigned with a channel (E3): the opener passes the role
			// table and waits for muatBukaMu.
			f := newLdFake(false, false, "OFF", "OFF")
			f.channel = true
			r := newLdRig(t, "unassigned", f)
			var once sync.Once
			var opener proto.Response
			done := make(chan struct{})
			restore := mysql.SetLoadHook(func(stage string) {
				if stage != "locked" {
					return
				}
				once.Do(func() {
					go func() { opener = r.dispatch("mysql.setReadOnly", proto.ReadOnlyParams{On: false}); close(done) }()
					select {
					case <-done:
						t.Error("the opener ran between the lock and the end of the command")
					case <-time.After(300 * time.Millisecond):
					}
				})
			})
			defer restore()
			if resp := r.dispatch(cmd, nil); !resp.OK {
				t.Fatalf("%s = %+v", cmd, resp.Error)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the opener never finished")
			}
			if opener.OK {
				t.Error("the opener was let through on a former replica")
			}
			if n := f.count("SET PERSIST super_read_only = OFF") + f.count("SET PERSIST read_only = OFF"); n != 0 {
				t.Errorf("the opener sent %d open statements", n)
			}
			if ro, sro, stRO, stSRO := f.flags(); !ro || !sro || stRO != "ON" || stSRO != "ON" {
				t.Errorf("flags = %v/%v stored %q/%q, want ON/ON stored ON/ON", ro, sro, stRO, stSRO)
			}
		})
	}
}

// TestReleaseHandlersTakeMuatBukaMuFirst (lock order R235): while another
// path holds muatBukaMu the three handlers wait for it before they send any
// statement, and give up with their context; while another path holds
// promoteMu they never wait for it.
func TestReleaseHandlersTakeMuatBukaMuFirst(t *testing.T) {
	for _, cmd := range releaseCmds {
		t.Run(cmd, func(t *testing.T) {
			f := newLdFake(false, false, "OFF", "OFF")
			f.channel = cmd == "mysql.resetReplica"
			r := newLdRig(t, "replica", f)
			unlock, err := r.d.LockLoadOpen(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := ctxTimeout(300 * time.Millisecond)
			resp := r.reg.Dispatch(ctx, proto.Request{ID: "1", Cmd: cmd, Params: mustJSON(t, nil)})
			cancel()
			if resp.OK {
				t.Errorf("%s ran while muatBukaMu was held by another path", cmd)
			}
			if log := f.logged(); len(log) != 0 {
				t.Errorf("%s sent %q before it held muatBukaMu", cmd, log)
			}
			unlock()

			// promoteMu held elsewhere: never waited for.
			un := r.d.LockPromote()
			defer un()
			done := make(chan proto.Response, 1)
			go func() { done <- r.dispatch(cmd, nil) }()
			select {
			case resp := <-done:
				if !resp.OK {
					t.Errorf("%s with promoteMu held elsewhere = %+v", cmd, resp.Error)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s waits for promoteMu: it would deadlock with a load that holds muatBukaMu", cmd)
			}
		})
	}
}

// TestOpenNeedsRoot650KeepsExit (R226): OpenNeedsRoot is at most 650 bytes
// of valid UTF-8; only the cause is cut; every form at its longest cause
// keeps its whole exit sentence, P393's SQL included, and P392d, 612 bytes
// without a cut cause, fits whole.
func TestOpenNeedsRoot650KeepsExit(t *testing.T) {
	long := strings.Repeat("é", 700)
	longSrc := strings.Repeat("h", 500) + ":3306"
	if text, _ := mysql.OpenNeedsRoot(mysql.ReplicaEvidence{Kind: mysql.EvidenceClaimedLock, CandidateUUID: frCandUID}); len(text) > 650 ||
		strings.Contains(text, "…") || !strings.HasSuffix(text, wantP392dTail) {
		t.Errorf("P392d is %d bytes or was cut: %q", len(text), text)
	}
	for name, ev := range map[string]mysql.ReplicaEvidence{
		"E1":    {Kind: mysql.EvidenceSourcePin, Source: longSrc},
		"P392e": {Kind: mysql.EvidenceUnreadable, Err: errors.New(long)},
	} {
		text, _ := mysql.OpenNeedsRoot(ev)
		if len(text) > 650 || len(text) < 600 {
			t.Errorf("%s: %d bytes, want the cause cut to fill up to 650", name, len(text))
		}
	}
}
