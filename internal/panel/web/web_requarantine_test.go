package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const requarantineForm = `action="/servers/1/requarantine"`

// returnedEnv is promotedEnv with db-master (1), the old master, reporting
// snap live.
func returnedEnv(t *testing.T, snap proto.HealthSnapshot) (*env, *fakeOrch) {
	t.Helper()
	mon := &fakeMonitor{}
	e, f, _ := promotedEnv(t, func(d *web.Deps) { d.Monitor = mon })
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleQuarantined, ReceivedAt: time.Now(), Snap: &snap,
		Status: monitor.Status{Code: monitor.StatusQuarantined, Severity: monitor.SevCrit}})
	return e, f
}

// TestRequarantineButtonShown: the button is on the server page exactly
// when the report shows the old master open and its pin lets the agent take
// the quarantine.
func TestRequarantineButtonShown(t *testing.T) {
	for name, c := range map[string]struct {
		snap          proto.HealthSnapshot
		button, noted bool
	}{
		"locked":          {proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined", ReadOnly: true, SuperReadOnly: true}, false, false},
		"pinned master":   {proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}, true, false},
		"writable":        {proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined"}, true, false},
		"released":        {proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RootRelease: "unknown"}, true, true},
		"pin unassigned":  {proto.HealthSnapshot{MySQLOK: true, RolePin: "unassigned"}, false, false},
		"pin replica":     {proto.HealthSnapshot{MySQLOK: true, RolePin: "replica"}, false, false},
		"pins unreadable": {proto.HealthSnapshot{MySQLOK: true, PinError: "role: rusak"}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := returnedEnv(t, c.snap)
			rec := e.do("GET", "/servers/1", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			box := oldMasterBoxOf(t, rec.Body.String())
			if got := strings.Contains(box, requarantineForm); got != c.button {
				t.Fatalf("button = %v, want %v:\n%s", got, c.button, box)
			}
			if got := strings.Contains(box, "dibuka dengan sengaja oleh root. Memasang karantina lagi"); got != c.noted {
				t.Fatalf("root note = %v, want %v", got, c.noted)
			}
		})
	}
}

// TestRequarantinePost: the button needs its confirmation token and says
// what the agent answered.
func TestRequarantinePost(t *testing.T) {
	e, f := returnedEnv(t, proto.HealthSnapshot{MySQLOK: true, RolePin: "master"})
	c := e.cookie()
	rec := e.do("POST", "/servers/1/requarantine", url.Values{}, c)
	if rec.Code == http.StatusSeeOther || len(f.requarantined) != 0 {
		t.Fatalf("without a token: %d, %v", rec.Code, f.requarantined)
	}
	for _, tc := range []struct {
		res  proto.QuarantineResult
		err  error
		code int
		want string
	}{
		{proto.QuarantineResult{Applied: true, StartLocked: true}, nil, http.StatusOK, "Karantina sudah terpasang lagi."},
		{proto.QuarantineResult{Applied: true}, nil, http.StatusOK, "kunci start belum terjamin"},
		{proto.QuarantineResult{Applied: true, StartLocked: true, GrantsNote: "agent kurang hak RELOAD"}, nil, http.StatusOK,
			"Karantina sudah terpasang lagi. Pesan dari agent "},
		{proto.QuarantineResult{Applied: true, GrantsNote: "agent kurang hak RELOAD"}, nil, http.StatusOK,
			"agent kurang hak RELOAD"},
		{proto.QuarantineResult{StartLocked: true}, nil, http.StatusOK, "MySQL-nya tidak menjawab"},
		{proto.QuarantineResult{}, orchestrator.ErrRequarantineBusy, http.StatusBadRequest, "masih ada pekerjaan"},
	} {
		f.requarantine = func(context.Context, int64) (proto.QuarantineResult, error) { return tc.res, tc.err }
		form := url.Values{"confirm_token": {confirmToken(t, e, web.ActRequarantine, "server", 1)}}
		rec := e.do("POST", "/servers/1/requarantine", form, c)
		if rec.Code == http.StatusSeeOther {
			rec = e.do("GET", rec.Header().Get("Location"), nil, c)
		}
		wantCode(t, rec, tc.code)
		wantBody(t, rec, tc.want)
	}
	if len(f.requarantined) != 6 {
		t.Fatalf("calls = %v", f.requarantined)
	}
}

// TestAcknowledgeOpenPage (I2, I3): a server root opened says so plainly and
// offers the acknowledgement, a light confirmation, while master_returned is
// open; a release from before the promote offers none.
func TestAcknowledgeOpenPage(t *testing.T) {
	const form = `action="/servers/1/ack-open"`
	const open = "Server ini terbuka dan tidak dikunci panel"
	released := proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RootRelease: "unknown"}
	old := released
	old.ClockUnixMS = time.Now().UnixMilli()
	old.RootReleaseAt = time.Now().Add(-100 * 24 * time.Hour).Unix()
	for name, c := range map[string]struct {
		snap          proto.HealthSnapshot
		alert         bool
		button, noted bool
	}{
		"released, alert":     {released, true, true, true},
		"released, no alert":  {released, false, false, true},
		"not released":        {proto.HealthSnapshot{MySQLOK: true, RolePin: "master"}, true, false, false},
		"released before":     {old, true, false, false},
		"released and locked": {proto.HealthSnapshot{MySQLOK: true, RolePin: "quarantined", ReadOnly: true, SuperReadOnly: true, RootRelease: "unknown"}, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := returnedEnv(t, c.snap)
			if c.alert {
				if _, err := e.st.OpenAlert(store.Alert{Kind: monitor.KindMasterReturned, ServerID: 1,
					OpenedAt: time.Now(), Message: "x"}); err != nil {
					t.Fatal(err)
				}
			}
			rec := e.do("GET", "/servers/1", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			box := oldMasterBoxOf(t, rec.Body.String())
			if got := strings.Contains(box, form); got != c.button {
				t.Fatalf("button = %v, want %v:\n%s", got, c.button, box)
			}
			if got := strings.Contains(box, open); got != c.noted {
				t.Fatalf("says open = %v, want %v:\n%s", got, c.noted, box)
			}
			if (c.noted || c.alert) && strings.Contains(box, "dikarantina sejak") {
				t.Fatalf("an open server is titled as quarantined:\n%s", box)
			}
		})
	}
}

// TestAcknowledgeOpenPost: the confirmation token, the answer and the audit.
func TestAcknowledgeOpenPost(t *testing.T) {
	e, f := returnedEnv(t, proto.HealthSnapshot{MySQLOK: true, RolePin: "master", RootRelease: "unknown"})
	c := e.cookie()
	rec := e.do("POST", "/servers/1/ack-open", url.Values{}, c)
	if rec.Code == http.StatusSeeOther || len(f.acked) != 0 {
		t.Fatalf("without a token: %d, %v", rec.Code, f.acked)
	}
	for _, tc := range []struct {
		err  error
		code int
		want string
	}{
		{nil, http.StatusOK, "Peringatan ditutup."},
		{orchestrator.ErrNotReleased, http.StatusBadRequest, "Peringatan tidak ditutup"},
	} {
		f.ack = func(context.Context, int64) error { return tc.err }
		form := url.Values{"confirm_token": {confirmToken(t, e, web.ActAckOpen, "server", 1)}}
		rec := e.do("POST", "/servers/1/ack-open", form, c)
		if rec.Code == http.StatusSeeOther {
			rec = e.do("GET", rec.Header().Get("Location"), nil, c)
		}
		wantCode(t, rec, tc.code)
		wantBody(t, rec, tc.want)
	}
	if len(f.acked) != 2 {
		t.Fatalf("calls = %v", f.acked)
	}
	rec = e.do("GET", "/audit", nil, c)
	wantBody(t, rec, "Akui server terbuka")
}

// TestHeldPendingQuarantinePage (N1): a pending quarantine held back for a
// release after the promote: the page says so, offers the button and does
// not claim the panel keeps trying.
func TestHeldPendingQuarantinePage(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := promotedEnv(t, func(d *web.Deps) { d.Monitor = mon })
	prom, err := e.st.PromotionByOldMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	finished := time.Now().Add(-time.Hour)
	prom.StartedAt, prom.FinishedAt, prom.WritableAt = finished.Add(-time.Minute), &finished, &finished
	prom.ReplicasJSON = `[{"server_id":1,"role":"old_master","state":"quarantine_pending","tried_at":"` +
		finished.UTC().Format(time.RFC3339) + `"}]`
	if err := e.st.UpdatePromotion(prom); err != nil {
		t.Fatal(err)
	}
	snap := proto.HealthSnapshot{MySQLOK: true, RolePin: "master", QuarantineRecords: "ok", RootRelease: "unknown",
		RootReleaseAt: time.Now().Add(-time.Minute).Unix(), ClockUnixMS: time.Now().UnixMilli()}
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleQuarantined, ReceivedAt: time.Now(), Snap: &snap,
		QuarantinePending: true, Status: monitor.Status{Code: monitor.StatusQuarantined, Severity: monitor.SevCrit}})
	c := e.cookie()
	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	box := oldMasterBoxOf(t, rec.Body.String())
	for _, part := range []string{requarantineForm, "Server ini terbuka dan tidak dikunci panel"} {
		if !strings.Contains(box, part) {
			t.Fatalf("box lacks %q:\n%s", part, box)
		}
	}
	if strings.Contains(box, "mencoba lagi") {
		t.Fatalf("box says the panel keeps trying:\n%s", box)
	}
	rec = e.do("GET", "/masters/"+strconv.FormatInt(prom.NewMasterServerID, 10)+"/cutover", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Master lama belum dikarantina: agent-nya melaporkan root membukanya")

	// Held, but not open: not called open.
	snap.RolePin, snap.ReadOnly, snap.SuperReadOnly = "replica", true, true
	rec = e.do("GET", "/masters/"+strconv.FormatInt(prom.NewMasterServerID, 10)+"/cutover", nil, c)
	wantBody(t, rec, "Master lama belum dikarantina: agent-nya mencatat root mengubah perannya")
	if strings.Contains(rec.Body.String(), "root membukanya") {
		t.Fatal("banner calls a closed server opened")
	}
}

// TestHeldFutureReleasePages (E12 I-1): over a release dated ahead of that
// server's clock, neither the old master's page nor the cutover page says it
// came after the promote, open or not.
func TestHeldFutureReleasePages(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := promotedEnv(t, func(d *web.Deps) { d.Monitor = mon })
	prom, err := e.st.PromotionByOldMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	finished := time.Now().Add(-time.Hour)
	prom.StartedAt, prom.FinishedAt, prom.WritableAt = finished.Add(-time.Minute), &finished, &finished
	prom.ReplicasJSON = `[{"server_id":1,"role":"old_master","state":"quarantine_pending","tried_at":"` +
		finished.UTC().Format(time.RFC3339) + `"}]`
	if err := e.st.UpdatePromotion(prom); err != nil {
		t.Fatal(err)
	}
	snap := proto.HealthSnapshot{MySQLOK: true, RolePin: "master", QuarantineRecords: "ok", RootRelease: "unknown",
		RootReleaseAt: time.Now().Add(time.Hour).Unix(), ClockUnixMS: time.Now().UnixMilli()}
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleQuarantined, ReceivedAt: time.Now(), Snap: &snap,
		QuarantinePending: true, Status: monitor.Status{Code: monitor.StatusQuarantined, Severity: monitor.SevCrit}})
	c := e.cookie()
	cutover := "/masters/" + strconv.FormatInt(prom.NewMasterServerID, 10) + "/cutover"
	for _, open := range []bool{true, false} {
		if !open {
			snap.RolePin, snap.ReadOnly, snap.SuperReadOnly = "replica", true, true
		}
		for _, path := range []string{"/servers/1", cutover} {
			rec := e.do("GET", path, nil, c)
			wantCode(t, rec, http.StatusOK)
			wantNoBody(t, rec, "sesudah master baru bisa ditulisi")
			if path == cutover {
				wantBody(t, rec, "Master lama belum dikarantina: waktu pelepasan oleh root (unlock-master atau set-role) "+
					"yang dicatat agent-nya lebih baru daripada jam server itu sekarang sehingga umurnya tidak bisa diketahui, "+
					"jadi panel tidak mengirim karantina ke sana.")
			}
		}
	}
}
