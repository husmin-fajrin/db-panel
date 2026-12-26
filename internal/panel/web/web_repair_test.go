package web_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

const repairAction = `action="/replicas/2/repair-link"`

// The button and its dialog show only while the repair is offered; the POST
// needs no confirmation token and no password.
func TestRepairButtonNoPassword(t *testing.T) {
	e, f, mon := controlEnv(t)
	c := e.cookie()
	mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica, Status: monitor.Status{Code: monitor.StatusStopped},
		ReceivedAt: time.Now(), Snap: &proto.HealthSnapshot{MySQLOK: true,
			Replica: &proto.ReplicaStatus{IORunning: "Connecting", SQLRunning: "Yes", LastIOErrno: 1045}}})

	// Not offered: no button, no banner, and the advice still leads
	// somewhere.
	rec := e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, repairAction, "data-repair-link", "modal-repair")
	wantBody(t, rec, "Buka halaman master")

	f.repair = map[int64]orchestrator.RepairOffer{2: {State: orchestrator.RepairOffered, Text: "banner perbaikan",
		OldAccountKnown: true}}
	rec = e.do("GET", "/replicas/2", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, repairAction, "banner perbaikan", `data-open-modal="modal-repair">Perbaiki sambungan replikasi<`,
		"Panel akan membuat akun replikasi baru untuk db-replika di master db-master, memasangnya di replika, "+
			"lalu menghapus akun lamanya. Data tidak dihapus dan aplikasi di master tidak terganggu.",
		"Ya, perbaiki")
	wantNoBody(t, rec, "Buka halaman master")
	body := rec.Body.String()
	dialog := between(body, `id="modal-repair"`, "</dialog>")
	for _, no := range []string{`type="password"`, "data-confirm", "confirm_token", "<input"} {
		if strings.Contains(dialog, no) {
			t.Errorf("repair dialog has %q: %s", no, dialog)
		}
	}

	// The replica uses an account the panel does not record: the dialog says
	// which one is dropped.
	f.repair = map[int64]orchestrator.RepairOffer{2: {State: orchestrator.RepairOffered, OldAccountKnown: true,
		UnknownInUse: true}}
	wantBody(t, e.do("GET", "/replicas/2", nil, c), "lalu menghapus akun lama yang tercatat di panel; akun yang tidak "+
		"tercatat tetap ada di master dan disebut di halaman master.")

	rec = e.do("POST", "/replicas/2/repair-link", noForm, c)
	wantCode(t, rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); loc != "/jobs/"+f.nextID {
		t.Errorf("Location = %q", loc)
	}
	calls := f.callList()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "repair 2 ") || calls[0] == "repair 2 " {
		t.Errorf("calls = %q", calls)
	}
}

func TestRepairAudit(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	wantCode(t, e.do("POST", "/replicas/2/repair-link", noForm, c), http.StatusSeeOther)
	f.err = errors.New("tidak tersedia sekarang")
	rec := e.do("POST", "/replicas/2/repair-link", noForm, c)
	wantBody(t, rec, "tidak tersedia sekarang")
	entries, err := e.st.ListAudit(0, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	for _, a := range entries {
		if a.Action != "repair_link_start" || a.TargetID != 2 {
			t.Errorf("entry = %+v", a)
		}
	}
	for _, action := range []string{"repair_link_done", "repair_link_failed"} {
		if _, err := e.st.AddAudit(store.AuditEntry{TS: time.Now(), Username: "admin", TargetKind: "replica", TargetID: 2, Action: action,
			Outcome: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	rec = e.do("GET", "/audit", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Perbaiki sambungan replikasi", "Perbaikan sambungan replikasi selesai",
		"Perbaikan sambungan replikasi gagal")
}
