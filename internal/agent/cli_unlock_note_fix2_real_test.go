package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/agent/commands"
	"github.com/husmin-fajrin/db-panel/internal/agent/drivers/mysql"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestUnlockNoteNonMasterExitReal (ruling R282, I-2), on a real mysqld: a
// read-only master with a leftover -u marker and no lock file, noted by
// root's lock-master (which then refuses, P465); root's set-role unassigned
// keeps the note (no role change clears it); the panel's opening then
// answers P466; unlock-master (ya) removes only the
// note, MySQL untouched; and the opening then follows the existing rules
// (no note refusal).
func TestUnlockNoteNonMasterExitReal(t *testing.T) {
	const cand = "99999999888877776666555555555555"
	r := newMarkerRig(t, markerRigOpts{marker: rigLeftoverU, role: "master", flagsOn: true})
	// lock-master over the leftover -u marker on the read-only master notes
	// its candidate before dbp-nobody, then refuses (P465): a noted master.
	code, out, errOut := runMain("lock-master", "--dir", r.dir)
	if code != 1 || errOut != fmt.Sprintf(wantP465, "lock-master", cand)+"\n" {
		t.Fatalf("lock-master = %d, %q, %q; want 1 and P465", code, out, errOut)
	}
	r.wantMarker(t, "dbp-nobody")
	code, out, errOut = runSetRole("", "set-role", "unassigned", "--ya", "--dir", r.dir)
	if code != 0 {
		t.Fatalf("set-role unassigned = %d, %q, %q", code, out, errOut)
	}
	if n, stands := r.p.ReadLeftoverNote(); !stands || strings.Join(n.UUIDs, ",") != cand {
		t.Fatalf("note after set-role = %+v (stands %v), want %s", n, stands, cand)
	}

	reg := commands.NewRegistry()
	d := &mysql.Driver{Host: r.inst.Host(), PinDir: r.dir, LiftLock: r.lift,
		SeenPath: filepath.Join(t.TempDir(), "replicas-seen"), SalvageDir: filepath.Join(t.TempDir(), "salvage")}
	d.Register(reg)
	open := func() proto.Response {
		params, err := json.Marshal(proto.ReadOnlyParams{On: false})
		if err != nil {
			t.Fatal(err)
		}
		return reg.Dispatch(context.Background(), proto.Request{ID: "1", Cmd: "mysql.setReadOnly", Params: params})
	}
	if resp := open(); resp.OK || resp.Error == nil || resp.Error.Message != fmt.Sprintf(wantP466, cand) {
		t.Fatalf("opening under the note = %+v, want P466", resp.Error)
	}
	r.wantFlags(t, true, true)

	code, out, errOut = runRoot("ya\n", "unlock-master", "--dir", r.dir)
	if code != 0 || !strings.HasSuffix(out, fmt.Sprintf(wantP468, "unassigned", cand)+wantP469+"\n") || errOut != "" {
		t.Fatalf("unlock-master = %d, %q, %q; want 0, P468 and P469", code, out, errOut)
	}
	if _, stands := r.p.ReadLeftoverNote(); stands {
		t.Error("the note stands after unlock-master")
	}
	r.wantFlags(t, true, true)
	r.wantMarker(t, "dbp-nobody")

	// The opening now follows the rules it had before the note: an
	// unassigned server with no evidence of a former replica is opened.
	if resp := open(); !resp.OK {
		t.Fatalf("opening after unlock-master = %+v, want it opened", resp.Error)
	}
	r.wantFlags(t, false, false)
}
