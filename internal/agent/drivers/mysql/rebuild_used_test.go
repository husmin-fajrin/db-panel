package mysql_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/agent/jobs"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// approvalIDOf is the id the agent gives approval a: its source and when
// it was given, in UTC RFC3339Nano.
func approvalIDOf(a mysql.RebuildApproval) string {
	return a.Source + "|" + a.Approved.UTC().Format(time.RFC3339Nano)
}

// approvalOn is root's approval on file in dir.
func approvalOn(t *testing.T, dir string) mysql.RebuildApproval {
	t.Helper()
	a, ok, err := mustPins(t, dir).ReadRebuildApproval()
	if err != nil || !ok {
		t.Fatalf("approval on file = %v, %v", ok, err)
	}
	return a
}

// usedMark is the used mark's id in dir; "" when there is none.
func usedMark(t *testing.T, dir string) string {
	t.Helper()
	id, ok, err := mustPins(t, dir).ReadRebuildApprovalUsed()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return id
}

// fileThere fails unless dir/name is there (want) or gone.
func fileThere(t *testing.T, dir, name, what string, want bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	switch {
	case want && err != nil:
		t.Errorf("%s: %s = %v, want it there", what, name, err)
	case !want && !errors.Is(err, os.ErrNotExist):
		t.Errorf("%s: %s = %v, want it gone", what, name, err)
	}
}

// approvedWithRequest is a quarantined server's pin directory with root's
// approval, a request and the approval as read back.
func approvedWithRequest(t *testing.T) (string, mysql.RebuildApproval) {
	t.Helper()
	dir := pinDir(t, "quarantined", strictSource)
	approveRebuild(t, dir, strictSource)
	// A request left beside the approval (a refusal while it did not hold).
	if err := os.WriteFile(filepath.Join(dir, mysql.RebuildRequestFile),
		[]byte(`{"code":"123456","source":"`+strictSource+`","created":"2026-01-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, approvalOn(t, dir)
}

// TestUsedMarkWrittenOnceInOwnFile: the first protected command that
// passes strict mode under an approval writes the approval's id to a file
// of its own; root's approval file is not touched; later commands under
// the same approval, and a second mark of the same id, write nothing.
func TestUsedMarkWrittenOnceInOwnFile(t *testing.T) {
	if mysql.RebuildUsedFile != "rebuild-approval-used" {
		t.Fatalf("RebuildUsedFile = %q", mysql.RebuildUsedFile)
	}
	dir := pinDir(t, "quarantined", strictSource)
	r := newPinRig(t, nil, dir)
	approveRebuild(t, dir, strictSource)
	a := approvalOn(t, dir)
	approvalPath := filepath.Join(dir, mysql.RebuildApprovalFile)
	before, err := os.ReadFile(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := usedMark(t, dir); got != "" {
		t.Fatalf("used mark before any command = %q, want none", got)
	}
	// An allowed command marks nothing.
	wantPastPins(t, "status", r.dispatch("mysql.status", nil))
	if got := usedMark(t, dir); got != "" {
		t.Fatalf("used mark after an allowed command = %q, want none", got)
	}
	wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))
	if got := usedMark(t, dir); got != approvalIDOf(a) {
		t.Fatalf("used mark = %q, want %q", got, approvalIDOf(a))
	}
	markPath := filepath.Join(dir, mysql.RebuildUsedFile)
	first, err := os.Stat(markPath)
	if err != nil {
		t.Fatal(err)
	}
	if first.Mode().Perm()&0o022 != 0 {
		t.Errorf("used mark mode %04o, writable by group or others", first.Mode().Perm())
	}
	wantPastPins(t, "startReplica", r.dispatch("mysql.startReplica", nil))
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
		t.Fatal(err)
	}
	again, err := os.Stat(markPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(first, again) || !again.ModTime().Equal(first.ModTime()) {
		t.Error("used mark written again for the same approval")
	}
	after, err := os.ReadFile(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) || !os.SameFile(beforeInfo, afterInfo) {
		t.Errorf("approval file changed:\n got %s\nwant %s", after, before)
	}
	// Root's next approval is marked anew under its own id.
	host, _, err := mysql.ParseSource(strictSource)
	if err != nil {
		t.Fatal(err)
	}
	next := mysql.NewRebuildApproval(strictSource, host, time.Now().Add(time.Second))
	if err := mustPins(t, dir).WriteRebuildApproval(next); err != nil {
		t.Fatal(err)
	}
	wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))
	if got := usedMark(t, dir); got != approvalIDOf(approvalOn(t, dir)) || got == approvalIDOf(a) {
		t.Errorf("used mark after the next approval = %q, want %q", got, approvalIDOf(approvalOn(t, dir)))
	}
}

// TestUsedMarkWriteFailureRefusesCommand: a protected command whose used
// mark cannot be written is refused (not with needs_local_approval) and
// does not run; root's approval file is not touched.
func TestUsedMarkWriteFailureRefusesCommand(t *testing.T) {
	r := newCopyRig(t, nil, func(*jobs.Job) (proto.SnapshotResult, error) {
		return proto.SnapshotResult{Bytes: 10}, nil
	})
	approvalPath := filepath.Join(r.dir, mysql.RebuildApprovalFile)
	before, err := os.ReadFile(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	// A directory where the mark goes: the mark's rename fails.
	if err := os.Mkdir(filepath.Join(r.dir, mysql.RebuildUsedFile), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []pinCase{
		{"mysql.dumpFrom", validSnapshot},
		{"mysql.configureReplication", validSource},
	} {
		resp := r.dispatch(c.cmd, c.params)
		if resp.OK || resp.Error == nil || resp.Error.Code == proto.CodeNeedsLocalApproval {
			t.Fatalf("%s with an unwritable used mark = %+v, want refused", c.cmd, resp)
		}
		want := "perintah " + c.cmd + " ditolak karena persetujuan root tidak bisa dicatat sebagai sudah dipakai"
		tail := ". Perbaiki folder pin agent di server ini (disk atau izin), lalu ulangi dari panel; " +
			"bila panel menampilkan kode persetujuan, jalankan di server ini perintah approve dengan kode itu."
		if !strings.Contains(resp.Error.Message, want) || !strings.HasSuffix(resp.Error.Message, tail) {
			t.Errorf("%s refusal = %q, want it to contain %q and end %q", c.cmd, resp.Error.Message, want, tail)
		}
	}
	select {
	case d := <-r.events.done:
		t.Fatalf("a copy job ran: %+v", d)
	case <-time.After(200 * time.Millisecond):
	}
	after, err := os.ReadFile(approvalPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("approval file changed:\n got %s\nwant %s", after, before)
	}
}

// TestStartDropsUsedApproval: an agent that starts with an approval whose
// id is the used mark removes the approval, its request and the mark;
// the pins stay.
func TestStartDropsUsedApproval(t *testing.T) {
	dir, a := approvedWithRequest(t)
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
		t.Fatal(err)
	}
	r := newPinRig(t, nil, dir)
	for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
		fileThere(t, dir, name, "after the start", false)
	}
	if got := pinFile(t, dir, mysql.RoleFile); got != "quarantined" {
		t.Errorf("role pin = %q, want quarantined", got)
	}
	if got := pinFile(t, dir, mysql.SourceFile); got != strictSource {
		t.Errorf("source pin = %q, want %s", got, strictSource)
	}
	resp := r.dispatch("mysql.configureReplication", validSource)
	if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeNeedsLocalApproval {
		t.Errorf("protected command after the start = %+v, want needs_local_approval", resp)
	}
}

// TestStartKeepsUnusedApproval: an approval no command used yet stays
// across a start, with its request.
func TestStartKeepsUnusedApproval(t *testing.T) {
	dir, a := approvedWithRequest(t)
	r := newPinRig(t, nil, dir)
	fileThere(t, dir, mysql.RebuildApprovalFile, "after the start", true)
	fileThere(t, dir, mysql.RebuildRequestFile, "after the start", true)
	if got := approvalOn(t, dir); !got.Approved.Equal(a.Approved) {
		t.Errorf("approval after the start = %+v, want %+v", got, a)
	}
	wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))
}

// TestStartKeepsApprovalWithOtherID: a used mark that names another
// approval (one root replaced since) is removed alone; the approval on
// file and its request stay.
func TestStartKeepsApprovalWithOtherID(t *testing.T) {
	dir, a := approvedWithRequest(t)
	older := mysql.NewRebuildApproval(strictSource, "10.0.0.1", a.Approved.Add(-time.Hour))
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(older)); err != nil {
		t.Fatal(err)
	}
	r := newPinRig(t, nil, dir)
	fileThere(t, dir, mysql.RebuildApprovalFile, "after the start", true)
	fileThere(t, dir, mysql.RebuildRequestFile, "after the start", true)
	fileThere(t, dir, mysql.RebuildUsedFile, "after the start", false)
	if got := approvalOn(t, dir); !got.Approved.Equal(a.Approved) {
		t.Errorf("approval after the start = %+v, want %+v", got, a)
	}
	wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))
}

// TestEndApprovalNamedOnlySameID: mysql.endRebuildApproval naming an
// approval removes root's approval (with its request and used mark) only
// when it is the one on file; another approval, or none, answers ended
// and removes nothing.
func TestEndApprovalNamedOnlySameID(t *testing.T) {
	dir, a := approvedWithRequest(t)
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
		t.Fatal(err)
	}
	r := newPinRig(t, nil, dir)
	// newPinRig's start dropped the used approval: give a fresh one, used.
	approveRebuild(t, dir, strictSource)
	if err := os.WriteFile(filepath.Join(dir, mysql.RebuildRequestFile),
		[]byte(`{"code":"123456","source":"`+strictSource+`","created":"2026-01-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cur := approvalOn(t, dir)
	wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))

	other := approvalIDOf(mysql.NewRebuildApproval(strictSource, "10.0.0.1", cur.Approved.Add(-time.Minute)))
	for _, id := range []string{other, approvalIDOf(a) + "x", "10.0.0.9:3306|" + cur.Approved.UTC().Format(time.RFC3339Nano)} {
		res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval", proto.EndRebuildApprovalParams{ApprovalID: id}))
		if !res.Ended {
			t.Errorf("end naming %q = %+v, want ended", id, res)
		}
		for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
			fileThere(t, dir, name, "after an end naming another approval", true)
		}
	}
	res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval", proto.EndRebuildApprovalParams{ApprovalID: approvalIDOf(cur)}))
	if !res.Ended {
		t.Errorf("end naming the approval on file = %+v, want ended", res)
	}
	for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
		fileThere(t, dir, name, "after an end naming the approval on file", false)
	}
	// None on file: ended, and nothing written.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	res = decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval", proto.EndRebuildApprovalParams{ApprovalID: approvalIDOf(cur)}))
	if !res.Ended {
		t.Errorf("end with none on file = %+v, want ended", res)
	}
	if after, err := os.ReadDir(dir); err != nil || len(after) != len(entries) {
		t.Errorf("files after an end with none on file: %v (%v), want %v", after, err, entries)
	}
}

// TestEndApprovalWithoutFieldAsToday: mysql.endRebuildApproval without an
// approval id (a 0.2.0 panel) removes whatever approval is on file, with
// its request and used mark.
func TestEndApprovalWithoutFieldAsToday(t *testing.T) {
	for name, params := range map[string]any{
		"no params":      nil,
		"empty object":   map[string]any{},
		"empty id":       proto.EndRebuildApprovalParams{},
		"unknown fields": map[string]any{"approve": true, "hours": 48},
	} {
		t.Run(name, func(t *testing.T) {
			dir := pinDir(t, "quarantined", strictSource)
			r := newPinRig(t, nil, dir)
			approveRebuild(t, dir, strictSource)
			if _, err := mustPins(t, dir).EnsureRebuildRequest(time.Now()); err != nil {
				t.Fatal(err)
			}
			wantPastPins(t, "configureReplication", r.dispatch("mysql.configureReplication", validSource))
			fileThere(t, dir, mysql.RebuildUsedFile, "after a protected command", true)
			res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval", params))
			if !res.Ended {
				t.Errorf("end = %+v, want ended", res)
			}
			for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
				fileThere(t, dir, name, "after the end", false)
			}
		})
	}
}

// TestRebuildApprovalAnswersID: mysql.rebuildApproval names the approval
// that holds; without one it names none.
func TestRebuildApprovalAnswersID(t *testing.T) {
	dir := pinDir(t, "quarantined", strictSource)
	r := newPinRig(t, nil, dir)
	resp := r.dispatch("mysql.rebuildApproval", nil)
	if res := decode[proto.RebuildApprovalResult](t, resp); res.Approved || res.ApprovalID != "" ||
		strings.Contains(string(resp.Result), "approval_id") {
		t.Errorf("without an approval = %+v (%s), want no id", res, resp.Result)
	}
	approveRebuild(t, dir, strictSource)
	a := approvalOn(t, dir)
	res := decode[proto.RebuildApprovalResult](t, r.dispatch("mysql.rebuildApproval", nil))
	if !res.Approved || res.ApprovalID != approvalIDOf(a) {
		t.Errorf("approved = %+v, want approval id %q", res, approvalIDOf(a))
	}
	// The id names the approval as "approve" wrote it, so a named end
	// removes it.
	if end := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval",
		proto.EndRebuildApprovalParams{ApprovalID: res.ApprovalID})); !end.Ended {
		t.Fatalf("end = %+v", end)
	}
	fileThere(t, dir, mysql.RebuildApprovalFile, "after the named end", false)
}

// TestCopyEndingDoesNotDropNewerApproval (M-2, Task 24 regression, with
// the used mark): a copy that started under approval A and ends without
// success after the panel ended A by name and root approved B leaves B,
// and a restart of the agent keeps B, which no command used yet.
func TestCopyEndingDoesNotDropNewerApproval(t *testing.T) {
	for _, cmd := range []string{"mysql.dumpFrom", "mysql.cloneFrom"} {
		t.Run(cmd, func(t *testing.T) {
			r := newCopyRig(t, lockedCopyHost(t), blockingCopy)
			a := approvalOn(t, r.dir)
			id := r.start(cmd)
			if got := usedMark(t, r.dir); got != approvalIDOf(a) {
				t.Fatalf("used mark after the copy started = %q, want %q", got, approvalIDOf(a))
			}
			if res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval",
				proto.EndRebuildApprovalParams{ApprovalID: approvalIDOf(a)})); !res.Ended {
				t.Fatalf("end = %+v", res)
			}
			approvalOnFile(t, r.dir, "after the panel's end", false)
			host, _, err := mysql.ParseSource(strictSource)
			if err != nil {
				t.Fatal(err)
			}
			next := mysql.NewRebuildApproval(strictSource, host, time.Now().Add(time.Second))
			if err := mustPins(t, r.dir).WriteRebuildApproval(next); err != nil {
				t.Fatal(err)
			}
			// A late end naming A leaves B.
			if res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval",
				proto.EndRebuildApprovalParams{ApprovalID: approvalIDOf(a)})); !res.Ended {
				t.Fatalf("late end = %+v", res)
			}
			approvalOnFile(t, r.dir, "after a late end naming the old approval", true)
			if resp := r.dispatch("job.cancel", proto.JobIDParams{JobID: id}); !resp.OK {
				t.Fatalf("job.cancel = %+v", resp.Error)
			}
			if d := r.wait(); d.OK {
				t.Fatalf("copy = %+v, want it canceled", d)
			}
			approvalOnFile(t, r.dir, "after the old copy returned", true)
			// The agent starts again: B was never used, so it stays.
			newPinRig(t, nil, r.dir)
			got := approvalOn(t, r.dir)
			if !got.Approved.Equal(next.Approved) {
				t.Fatalf("approval after the restart = %+v, want the new one", got)
			}
		})
	}
}

// TestCopyJobDoesNotRecheckApprovalMidRun (U7): a copy job checks root's
// approval once, when strict mode lets its command through; an approval
// ended while it runs does not stop it, and it succeeds.
func TestCopyJobDoesNotRecheckApprovalMidRun(t *testing.T) {
	for _, cmd := range []string{"mysql.dumpFrom", "mysql.cloneFrom"} {
		t.Run(cmd, func(t *testing.T) {
			started, proceed := make(chan struct{}), make(chan struct{})
			r := newCopyRig(t, lockedCopyHost(t), func(*jobs.Job) (proto.SnapshotResult, error) {
				close(started)
				<-proceed
				return proto.SnapshotResult{Bytes: 10}, nil
			})
			r.start(cmd)
			<-started
			if res := decode[proto.EndRebuildApprovalResult](t, r.dispatch("mysql.endRebuildApproval", nil)); !res.Ended {
				t.Fatalf("end = %+v", res)
			}
			approvalOnFile(t, r.dir, "ended while the copy runs", false)
			close(proceed)
			if d := r.wait(); !d.OK {
				t.Fatalf("copy after its approval ended = %+v, want it done", d)
			}
		})
	}
}

// TestUsedMarkGoesWithClearRebuild: whatever removes root's approval with
// ClearRebuild (approve batal, set-role, entering quarantine, the settle,
// an end) removes the used mark too.
func TestUsedMarkGoesWithClearRebuild(t *testing.T) {
	for name, clear := range map[string]func(p *mysql.Pins) error{
		"ClearRebuild":         (*mysql.Pins).ClearRebuild,
		"set-role quarantined": func(p *mysql.Pins) error { return p.SetRole("quarantined") },
		"set-role replica":     func(p *mysql.Pins) error { return p.SetRole("replica") },
	} {
		t.Run(name, func(t *testing.T) {
			dir, a := approvedWithRequest(t)
			p := mustPins(t, dir)
			if err := p.MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
				t.Fatal(err)
			}
			if err := clear(p); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
				fileThere(t, dir, f, "after "+name, false)
			}
		})
	}
}

// blockRequestRemoval makes ClearRebuild fail at its first step: the
// request's path is a directory that is not empty. The returned func
// repairs it.
func blockRequestRemoval(t *testing.T, dir string) (repair func()) {
	t.Helper()
	req := filepath.Join(dir, mysql.RebuildRequestFile)
	if err := os.RemoveAll(req); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(req, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.RemoveAll(req); err != nil {
			t.Fatal(err)
		}
	}
}

// chmodFile sets dir/name's mode (0o666 makes it untrusted to read).
func chmodFile(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

// wantStuckRefused fails unless a protected command, and the approval
// read, treat the approval on file as not holding: the command is refused
// with root's approve and a code, the read answers a code and the "file"
// reason (P201 in the agent's words).
func wantStuckRefused(t *testing.T, r *pinRig, what string) {
	t.Helper()
	wantLocalRefusal(t, what, r.dispatch("mysql.configureReplication", validSource), "sudo dbpanel agent approve")
	res := decode[proto.RebuildApprovalResult](t, r.dispatch("mysql.rebuildApproval", nil))
	if res.Approved || res.ApprovalID != "" || res.Code == "" || res.InvalidCode != "file" ||
		!strings.Contains(res.Invalid, "dianggap sudah dipakai") {
		t.Errorf("%s: rebuildApproval = %+v, want not approved, a code and reason file", what, res)
	}
}

// TestStartUnremovedUsedApprovalRefused (I-1): an agent that starts with
// a used approval it cannot remove refuses that approval for the rest of
// the process, although the used mark already holds its id; root's next
// approval passes.
func TestStartUnremovedUsedApprovalRefused(t *testing.T) {
	dir, a := approvedWithRequest(t)
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
		t.Fatal(err)
	}
	repair := blockRequestRemoval(t, dir)
	r := newPinRig(t, nil, dir)
	fileThere(t, dir, mysql.RebuildApprovalFile, "after the failed drop", true)
	if got := usedMark(t, dir); got != approvalIDOf(a) {
		t.Fatalf("used mark after the failed drop = %q, want %q", got, approvalIDOf(a))
	}
	resp := r.dispatch("mysql.configureReplication", validSource)
	if resp.OK || resp.Error == nil || resp.Error.Message == mysql.ErrNoHost.Error() {
		t.Fatalf("protected command under the unremoved used approval = %+v, want refused", resp)
	}
	// Root repairs the pin folder: the approval still does not hold, and
	// the refusal names root's approve with a code.
	repair()
	wantStuckRefused(t, r, "after the repair")
	approveRebuild(t, dir, strictSource)
	b := approvalOn(t, dir)
	wantPastPins(t, "under root's next approval", r.dispatch("mysql.configureReplication", validSource))
	if got := usedMark(t, dir); got != approvalIDOf(b) {
		t.Errorf("used mark = %q, want the next approval's %q", got, approvalIDOf(b))
	}
}

// TestStartUnreadableApprovalWithUsedMarkRefused (I-1): an approval that
// cannot be read at start, beside a used mark, is removed; when it cannot
// be removed either, the approval the mark names is refused for the rest
// of the process once it reads again.
func TestStartUnreadableApprovalWithUsedMarkRefused(t *testing.T) {
	t.Run("removed", func(t *testing.T) {
		dir, a := approvedWithRequest(t)
		if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
			t.Fatal(err)
		}
		chmodFile(t, dir, mysql.RebuildApprovalFile, 0o666)
		newPinRig(t, nil, dir)
		for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
			fileThere(t, dir, name, "after the start", false)
		}
	})
	t.Run("not removed", func(t *testing.T) {
		dir, a := approvedWithRequest(t)
		if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
			t.Fatal(err)
		}
		chmodFile(t, dir, mysql.RebuildApprovalFile, 0o666)
		repair := blockRequestRemoval(t, dir)
		r := newPinRig(t, nil, dir)
		chmodFile(t, dir, mysql.RebuildApprovalFile, 0o644)
		repair()
		if got := approvalOn(t, dir); approvalIDOf(got) != approvalIDOf(a) || usedMark(t, dir) != approvalIDOf(a) {
			t.Fatalf("files after the repair: approval %+v, mark %q", got, usedMark(t, dir))
		}
		wantStuckRefused(t, r, "the used approval read again")
	})
}

// TestStartUnreadableMarkAndApprovalRefused (I-1): when neither the used
// mark nor the approval can be read at start and nothing can be removed,
// every approval given before the start is refused for the rest of the
// process; root's next approval passes.
func TestStartUnreadableMarkAndApprovalRefused(t *testing.T) {
	dir, a := approvedWithRequest(t)
	if err := mustPins(t, dir).MarkRebuildApprovalUsed(approvalIDOf(a)); err != nil {
		t.Fatal(err)
	}
	chmodFile(t, dir, mysql.RebuildUsedFile, 0o666)
	chmodFile(t, dir, mysql.RebuildApprovalFile, 0o666)
	repair := blockRequestRemoval(t, dir)
	r := newPinRig(t, nil, dir)
	chmodFile(t, dir, mysql.RebuildUsedFile, 0o644)
	chmodFile(t, dir, mysql.RebuildApprovalFile, 0o644)
	repair()
	wantStuckRefused(t, r, "the approval read again")
	approveRebuild(t, dir, strictSource)
	wantPastPins(t, "under root's next approval", r.dispatch("mysql.configureReplication", validSource))
}

// TestStartUnreadableMarkClearsApproval (M-3): a used mark that cannot be
// read at start removes the approval, its request and the mark.
func TestStartUnreadableMarkClearsApproval(t *testing.T) {
	dir, a := approvedWithRequest(t)
	if err := mustPins(t, dir).MarkRebuildApprovalUsed("10.0.0.9:3306|" + a.Approved.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	chmodFile(t, dir, mysql.RebuildUsedFile, 0o666)
	newPinRig(t, nil, dir)
	for _, name := range []string{mysql.RebuildApprovalFile, mysql.RebuildRequestFile, mysql.RebuildUsedFile} {
		fileThere(t, dir, name, "after the start", false)
	}
}

// TestUsedMarkReplacesUntrustedMark (M-3): a mark that cannot be trusted
// (writable by others) is written anew, also when it holds the same id.
func TestUsedMarkReplacesUntrustedMark(t *testing.T) {
	for name, old := range map[string]string{"other id": "lain", "same id": "10.0.0.1:3306|x"} {
		t.Run(name, func(t *testing.T) {
			dir := pinDir(t, "quarantined", strictSource)
			path := filepath.Join(dir, mysql.RebuildUsedFile)
			if err := os.WriteFile(path, []byte(old+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			chmodFile(t, dir, mysql.RebuildUsedFile, 0o666)
			if _, _, err := mustPins(t, dir).ReadRebuildApprovalUsed(); err == nil {
				t.Fatal("untrusted mark read without an error")
			}
			if err := mustPins(t, dir).MarkRebuildApprovalUsed("10.0.0.1:3306|x"); err != nil {
				t.Fatal(err)
			}
			if got := usedMark(t, dir); got != "10.0.0.1:3306|x" {
				t.Errorf("mark = %q, want the new id", got)
			}
		})
	}
}

// TestEndApprovalBadParams (M-3): params of mysql.endRebuildApproval that
// do not parse are bad_params, and nothing is removed.
func TestEndApprovalBadParams(t *testing.T) {
	dir, _ := approvedWithRequest(t)
	r := newPinRig(t, nil, dir)
	for _, params := range []any{[]int{}, map[string]any{"approval_id": 5}, "x"} {
		resp := r.dispatch("mysql.endRebuildApproval", params)
		if resp.OK || resp.Error == nil || resp.Error.Code != proto.CodeBadParams {
			t.Errorf("end with %v = %+v, want bad_params", params, resp)
		}
		fileThere(t, dir, mysql.RebuildApprovalFile, "after a refused end", true)
		fileThere(t, dir, mysql.RebuildRequestFile, "after a refused end", true)
	}
}

// TestUsedMarkNotOverwrittenByStalledCommand (M-1): a command that read
// approval A and stalled in the source's lookup, while A was replaced by
// B and B was used, is refused when it resumes; the mark keeps B's id.
func TestUsedMarkNotOverwrittenByStalledCommand(t *testing.T) {
	const source = "db-b:3306"
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(mysql.SetResolver(func(context.Context, string) ([]net.IP, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return []net.IP{net.ParseIP("10.0.0.5")}, nil
	}, nil))
	dir := pinDir(t, "quarantined", source)
	r := newPinRig(t, nil, dir)
	if err := mustPins(t, dir).WriteRebuildApproval(mysql.NewRebuildApproval(source, "10.0.0.5", time.Now())); err != nil {
		t.Fatal(err)
	}
	first := make(chan proto.Response, 1)
	go func() {
		first <- r.reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.startReplica", Params: json.RawMessage("null")})
	}()
	<-entered
	// A ends and root approves B; a command passes under B.
	b := mysql.NewRebuildApproval(source, "10.0.0.5", time.Now().Add(time.Second))
	if err := mustPins(t, dir).WriteRebuildApproval(b); err != nil {
		t.Fatal(err)
	}
	wantPastPins(t, "under B", r.dispatch("mysql.startReplica", nil))
	if got := usedMark(t, dir); got != approvalIDOf(b) {
		t.Fatalf("mark under B = %q, want %q", got, approvalIDOf(b))
	}
	close(release)
	resp := <-first
	if resp.OK || resp.Error == nil || !strings.Contains(resp.Error.Message, "berubah atau berakhir selagi perintah itu diperiksa") {
		t.Errorf("stalled command under A = %+v, want refused", resp)
	}
	if got := usedMark(t, dir); got != approvalIDOf(b) {
		t.Errorf("mark after the stalled command = %q, want B's %q", got, approvalIDOf(b))
	}
}
