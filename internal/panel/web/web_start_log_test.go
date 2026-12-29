package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestServerPageShowsUnreadableStartLog (R-122): the server page of a
// server whose live report says the MySQL error log cannot be read shows
// the agent's words, escaped and labelled; otherwise it shows nothing.
func TestServerPageShowsUnreadableStartLog(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := controlEnv(t, func(d *web.Deps) { d.Monitor = mon })
	c := e.cookie()
	view := func(report string, at time.Time) {
		mon.setView(monitor.View{ServerID: 1, Role: store.RoleQuarantined, ReceivedAt: at,
			Status: monitor.Status{Code: monitor.StatusHealthy},
			Snap:   &proto.HealthSnapshot{RolePin: "quarantined", StartLogUnread: report}})
	}
	get := func() *httptest.ResponseRecorder {
		rec := e.do("GET", "/servers/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec
	}
	long := "Log error MySQL tidak terbaca: /var/log/<x>" + strings.Repeat("y", 700) + " AKHIR"
	view(long, time.Now())
	wantBody(t, get(), "data-start-log-unread", "Log error MySQL tidak terbaca: /var/log/&lt;x&gt;", "AKHIR", "Pesan dari agent")
	view("", time.Now())
	wantNoBody(t, get(), "data-start-log-unread")
	view("Log error MySQL tidak terbaca", time.Now().Add(-time.Hour))
	wantNoBody(t, get(), "data-start-log-unread")
}
