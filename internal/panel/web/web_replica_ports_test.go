package web_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestServerPageShowsReplicaPortsFull (R-118): the server page of a master
// whose live report says the replica port list is full says so and names the
// command; otherwise (also from an older agent) it says nothing.
func TestServerPageShowsReplicaPortsFull(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := controlEnv(t, func(d *web.Deps) { d.Monitor = mon })
	c := e.cookie()
	view := func(since int64, pin string, at time.Time) {
		mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: at,
			Status: monitor.Status{Code: monitor.StatusHealthy},
			Snap:   &proto.HealthSnapshot{MySQLOK: true, RolePin: pin, ReplicaPortsFullSince: since, ReplicaPorts: 8}})
	}
	get := func() *httptest.ResponseRecorder {
		rec := e.do("GET", "/servers/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec
	}
	view(1800000000, "master", time.Now())
	wantBody(t, get(), "data-replica-ports-full", "Daftar port replika di server ini penuh sejak ", "(8 port)",
		"sudo dbpanel agent forget-replica-port semua",
		"sudo dbpanel agent forget-replica-port &lt;port&gt;, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua")
	view(0, "master", time.Now())
	wantNoBody(t, get(), "data-replica-ports-full")
	view(1800000000, "replica", time.Now())
	wantNoBody(t, get(), "data-replica-ports-full")
	view(1800000000, "master", time.Now().Add(-time.Hour))
	wantNoBody(t, get(), "data-replica-ports-full")
}
