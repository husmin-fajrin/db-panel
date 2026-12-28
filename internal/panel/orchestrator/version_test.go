package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

func versionAnswer(version string, tested *bool) proto.ConnectResult {
	return proto.ConnectResult{Account: "root@localhost",
		Status: proto.MySQLStatus{Version: version, VersionTested: tested}}
}

// TestConnectUntestedNeedsConsent: without consent for the release the
// agent answers, the panel stores nothing; with it, it stores the version
// as untested. The agent's answer decides, not the version string.
func TestConnectUntestedNeedsConsent(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-1", "10.0.0.5")
	ctx := context.Background()
	p := proto.ConnectParams{User: "adm", Password: "pw", ConsentRequired: true}
	for name, c := range map[string]struct {
		tested   *bool
		accept   bool
		accepted string
		notSaved bool
	}{
		"untested without consent":     {tested: boolPtr(false)},
		"not saved by the agent":       {tested: boolPtr(false), notSaved: true},
		"consent for another version":  {tested: boolPtr(false), accept: true, accepted: "8.4.2"},
		"a version without the accept": {tested: boolPtr(false), accepted: "8.4.3"},
	} {
		res := versionAnswer("8.4.3", c.tested)
		res.NotSaved = c.notSaved
		fa.reply("mysql.connect", res)
		q := p
		q.AcceptUntested, q.AcceptedVersion = c.accept, c.accepted
		_, err := e.r.Connect(ctx, fa.id, q)
		var uv *UntestedVersionError
		if !errors.As(err, &uv) || uv.Version != "8.4.3" {
			t.Errorf("%s: err = %v, want UntestedVersionError for 8.4.3", name, err)
		}
		if inv, err := e.st.GetInventory(fa.id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: inventory stored: %+v, %v", name, inv, err)
		}
	}

	fa.reply("mysql.connect", versionAnswer("8.4.3", boolPtr(false)))
	p.AcceptUntested, p.AcceptedVersion = true, "8.4.3"
	if _, err := e.r.Connect(ctx, fa.id, p); err != nil {
		t.Fatal(err)
	}
	var sent proto.ConnectParams
	fa.params("mysql.connect", &sent)
	if !sent.ConsentRequired || !sent.AcceptUntested || sent.AcceptedVersion != "8.4.3" {
		t.Errorf("sent %+v, want the consent fields", sent)
	}
	inv, err := e.st.GetInventory(fa.id)
	if err != nil || inv.VersionState != store.VersionUntested || !inv.Untested() || inv.VersionAlert {
		t.Fatalf("stored %+v, %v; want untested, no alert", inv, err)
	}
}

// TestConnectTestedAsBefore: a tested version needs nothing.
func TestConnectTestedAsBefore(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-1", "10.0.0.5")
	fa.reply("mysql.connect", versionAnswer("8.0.46", boolPtr(true)))
	if _, err := e.r.Connect(context.Background(), fa.id, proto.ConnectParams{User: "adm", ConsentRequired: true}); err != nil {
		t.Fatal(err)
	}
	if inv, err := e.st.GetInventory(fa.id); err != nil || inv.VersionState != store.VersionTested || inv.Untested() {
		t.Fatalf("stored %+v, %v", inv, err)
	}
}

// TestConnectAgentWithoutTheField: an older agent is one whose answer lacks
// the field, whatever its version. With a tested series the panel cannot
// tell and asks nothing; with another series consent is needed. An agent of
// another version that answers tested is tested.
func TestConnectAgentWithoutTheField(t *testing.T) {
	e := newEnv(t)
	e.r.d.Version = "v2"
	fa := e.agent("db-1", "10.0.0.5")
	if err := e.st.UpdateProbe(fa.id, proto.ProbeResult{MySQL: proto.MySQLInfo{Installed: true, Version: "8.4.3"}},
		"v1", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p := proto.ConnectParams{User: "adm", ConsentRequired: true}
	fa.reply("mysql.connect", versionAnswer("8.0.46", boolPtr(true)))
	if _, err := e.r.Connect(ctx, fa.id, p); err != nil {
		t.Fatalf("a lagging agent that reports tested: %v", err)
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.VersionState != store.VersionTested || inv.Notice() != store.NoticeNone {
		t.Fatalf("stored %+v, want tested", inv)
	}
	fa.reply("mysql.connect", versionAnswer("8.0.46", nil))
	if _, err := e.r.Connect(ctx, fa.id, p); err != nil {
		t.Fatalf("no field, tested series: %v", err)
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.Notice() != store.NoticeUnconfirmed {
		t.Fatalf("stored %+v, want unconfirmed", inv)
	}
	fa.reply("mysql.connect", versionAnswer("8.4.3", nil))
	var uv *UntestedVersionError
	if _, err := e.r.Connect(ctx, fa.id, p); !errors.As(err, &uv) || uv.Version != "8.4.3" {
		t.Fatalf("no field, untested series: err = %v", err)
	}
}

// TestConnectForkNeedsNoConsent: a fork is not something to consent to (the
// preflight refuses it); it is stored as a fork, and a change to it from a
// tested version raises the flag.
func TestConnectForkNeedsNoConsent(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-1", "10.0.0.5")
	ctx := context.Background()
	fa.reply("mysql.inventory", versionAnswer("8.0.42", boolPtr(true)))
	if _, err := e.r.RefreshInventory(ctx, fa.id); err != nil {
		t.Fatal(err)
	}
	fork := versionAnswer("8.0.46-37", boolPtr(false))
	fork.Status.VersionFork = true
	fa.reply("mysql.connect", fork)
	if _, err := e.r.Connect(ctx, fa.id, proto.ConnectParams{User: "adm", ConsentRequired: true}); err != nil {
		t.Fatal(err)
	}
	inv, err := e.st.GetInventory(fa.id)
	if err != nil || inv.VersionState != store.VersionForked || inv.Notice() != store.NoticeFork || !inv.VersionAlert {
		t.Fatalf("stored %+v, %v; want a fork with the flag", inv, err)
	}
}

// TestRefreshRecordsVersionChange: a refresh never refuses; a change from
// tested to untested raises the flag, and tested again clears it.
func TestRefreshRecordsVersionChange(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-1", "10.0.0.5")
	step := func(version string, tested *bool, state string, alert bool) {
		t.Helper()
		fa.reply("mysql.inventory", versionAnswer(version, tested))
		if _, err := e.r.RefreshInventory(context.Background(), fa.id); err != nil {
			t.Fatal(err)
		}
		inv, err := e.st.GetInventory(fa.id)
		if err != nil || inv.VersionState != state || inv.VersionAlert != alert || inv.Version != version {
			t.Fatalf("%s: stored %q %q alert %v, %v; want %q alert %v", version, inv.Version, inv.VersionState,
				inv.VersionAlert, err, state, alert)
		}
	}
	step("8.0.46", boolPtr(true), store.VersionTested, false)
	step("8.4.3", boolPtr(false), store.VersionUntested, true)
	step("8.4.4", boolPtr(false), store.VersionUntested, true)
	step("9.7.4", boolPtr(true), store.VersionTested, false)
	// An agent downgrade with the same version is no change of version.
	step("9.7.4", nil, store.VersionUnknown, false)
}

// TestHealthReportRefreshesVersion: a report naming another version than
// the stored one makes the panel ask the agent once, and take its answer.
func TestHealthReportRefreshesVersion(t *testing.T) {
	e := newEnv(t)
	fa := e.agent("db-1", "10.0.0.5")
	if err := e.st.SetInventory(store.Inventory{ServerID: fa.id, Connected: true, Version: "8.0.46",
		VersionState: store.VersionTested, UpdatedAt: time.Unix(1000, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.3", Series: "8.4", VersionTested: boolPtr(false)})
	e.r.OnHealth(fa.id, proto.HealthSnapshot{MySQLOK: true, Version: "8.0.46"})
	e.r.wg.Wait()
	if n := fa.count("mysql.status"); n != 0 {
		t.Fatalf("same version: %d mysql.status calls", n)
	}
	e.r.OnHealth(fa.id, proto.HealthSnapshot{MySQLOK: true, Version: "8.4.3"})
	e.r.wg.Wait()
	inv, err := e.st.GetInventory(fa.id)
	if err != nil || inv.Version != "8.4.3" || !inv.VersionAlert || !inv.Untested() {
		t.Fatalf("stored %+v, %v", inv, err)
	}
	if !inv.UpdatedAt.Equal(time.Unix(1000, 0).UTC()) {
		t.Errorf("UpdatedAt = %v: the database list was not read again", inv.UpdatedAt)
	}
	// An older agent does not say: asked once per version and agent.
	fa.reply("mysql.status", proto.MySQLStatus{Version: "8.4.4"})
	for range 3 {
		e.r.OnHealth(fa.id, proto.HealthSnapshot{MySQLOK: true, Version: "8.4.4", AgentVersion: "v1"})
		e.r.wg.Wait()
	}
	if n := fa.count("mysql.status"); n != 2 {
		t.Errorf("mysql.status calls = %d, want 2", n)
	}
	if inv, _ := e.st.GetInventory(fa.id); inv.VersionState != store.VersionUnknown || !strings.HasPrefix(inv.Version, "8.4.4") {
		t.Errorf("stored %+v, want unknown", inv)
	}
}
