package web_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestServerPageShowsPutBackPending: the agent's PutBackPending (P425,
// P425a) and LiftEscalated (P427) are on the server page as its words.
func TestServerPageShowsPutBackPending(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := promotedEnv(t, func(d *web.Deps) { d.Monitor = mon })
	c := e.cookie()
	view := func(pending, escalated string) {
		mon.setView(monitor.View{ServerID: 1, Role: store.RoleQuarantined, ReceivedAt: time.Now(),
			Status: monitor.DeriveQuarantined(false),
			Snap:   &proto.HealthSnapshot{MySQLOK: true, PutBackPending: pending, LiftEscalated: escalated}})
	}

	p425a := "super_read_only di server ini belum kembali ON setelah tulis terangkat; penahan: sambungan id 12 (app@10.0.0.5), UPDATE, menunggu kunci backup."
	p427 := "Sambungan id 9 (backup@10.0.0.7) yang memegang kunci backup MySQL dihentikan <b>paksa</b>."
	view(p425a, p427)
	rec := e.do("GET", "/servers/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-lift-line", "Pesan dari agent ", " (bukan dari panel): ",
		"penahan: sambungan id 12 (app@10.0.0.5), UPDATE, menunggu kunci backup.",
		"memegang kunci backup MySQL dihentikan &lt;b&gt;paksa&lt;/b&gt;.")
	wantNoBody(t, rec, "<b>paksa</b>")

	view("", "")
	rec = e.do("GET", "/servers/1", nil, c)
	wantNoBody(t, rec, "data-lift-line")
}
