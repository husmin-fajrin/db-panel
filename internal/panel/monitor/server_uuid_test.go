package monitor

import (
	"log/slog"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestLastServerUUIDKeptAcrossReportsAndRestart (N8): the view keeps the
// last well-formed server uuid the agent reported, through a report sent
// while MySQL did not answer (no uuid), a report with a malformed one, and
// a panel restart.
func TestLastServerUUIDKeptAcrossReportsAndRestart(t *testing.T) {
	r := newRig(t)
	mID, _ := r.master("db-master")
	snap := masterSnap(srcUUID + ":1-100")
	snap.ServerUUID = "3E11FA47-71CA-11E1-9E33-C80AA9429562" // MySQL prints it lower case; any case is the same uuid
	a := r.agent(mID, true, snap).attach()
	a.send()
	if got := r.view(mID).LastServerUUID; got != srcUUID {
		t.Fatalf("after a report with the uuid: %q, want %q", got, srcUUID)
	}
	a.setSnap(func(s *proto.HealthSnapshot) { *s = proto.HealthSnapshot{MySQLOK: false, AgentVersion: "3.0.0"} })
	a.send()
	if v := r.view(mID); v.Snap.ServerUUID != "" || v.LastServerUUID != srcUUID {
		t.Fatalf("after a report without one: snap %q, last %q; want last %q", v.Snap.ServerUUID, v.LastServerUUID, srcUUID)
	}
	for _, bad := range []string{"not-a-uuid", srcUUID + "x", "3e11fa47-71ca-11e1-9e33-c80aa942956g", "3e11fa47:71ca-11e1-9e33-c80aa9429562"} {
		a.setSnap(func(s *proto.HealthSnapshot) { s.MySQLOK, s.ServerUUID = true, bad })
		a.send()
		if got := r.view(mID).LastServerUUID; got != srcUUID {
			t.Fatalf("after a malformed uuid %q: %q, want %q kept", bad, got, srcUUID)
		}
	}
	a.detach()
	r.settle()
	m2 := New(Deps{Store: r.st, Hub: r.hub, Publish: r.publish,
		Logger: slog.New(slog.NewTextHandler(r.logs, nil)), Now: r.clk.Now, TickEvery: 3600e9})
	t.Cleanup(m2.Close)
	if v, ok := m2.View(mID); !ok || v.LastServerUUID != srcUUID {
		t.Fatalf("after a restart: %+v, want last uuid %q", v, srcUUID)
	}
}

func TestServerUUIDForm(t *testing.T) {
	for in, want := range map[string]string{
		srcUUID:                                srcUUID,
		"3E11FA47-71CA-11E1-9E33-C80AA9429562": srcUUID,
		"":                                     "",
		"3e11fa4771ca11e19e33c80aa9429562":     "",
		srcUUID + ":tag":                       "",
		" " + srcUUID:                          "",
		"3e11fa47-71ca-11e1-9e33-c80aa942956z": "",
	} {
		if got, ok := ServerUUIDForm(in); got != want || ok != (want != "") {
			t.Errorf("ServerUUIDForm(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}
