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

// TestServerPageShowsUncheckedMySQL: a live report whose process check is
// "unknown" shows one quiet line with the reason in the panel's words;
// "same", "different" (its alert says it) and a report without the field
// (an older agent) show nothing, and nothing ever says it is fine.
func TestServerPageShowsUncheckedMySQL(t *testing.T) {
	mon := &fakeMonitor{}
	e, _, _ := controlEnv(t, func(d *web.Deps) { d.Monitor = mon })
	c := e.cookie()
	view := func(check, reason string, at time.Time) {
		mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, ReceivedAt: at,
			Status: monitor.Status{Code: monitor.StatusHealthy},
			Snap:   &proto.HealthSnapshot{MySQLOK: true, ProcessCheck: check, ProcessReason: reason}})
	}
	get := func() *httptest.ResponseRecorder {
		rec := e.do("GET", "/servers/1", nil, c)
		wantCode(t, rec, http.StatusOK)
		return rec
	}
	for reason, words := range map[string]string{
		proto.ProcessReasonNoConnection: "sambungannya sudah tertutup saat diperiksa",
		proto.ProcessReasonNoProcess:    "proses di ujung sambungan tidak ditemukan",
		proto.ProcessReasonUnreadable:   "keterangan proses di server itu tidak bisa dibaca",
		proto.ProcessReasonGone:         "proses itu berakhir saat diperiksa",
		proto.ProcessReasonNoDataDir:    "folder data MySQL layanan tidak bisa ditentukan",
		proto.ProcessReasonServiceUnset: "nomor proses layanan MySQL tidak bisa dibaca",
		proto.ProcessReasonTimeout:      "pemeriksaan tidak selesai tepat waktu",
		proto.ProcessReasonError:        "pemeriksaan gagal",
		proto.ProcessReasonPIDFileOnly:  "hanya berkas pid layanan yang menunjuk proses itu",
		proto.ProcessReasonStartOptions: "opsi saat proses itu dijalankan",
		"<script>":                      "sebab tidak diketahui",
	} {
		view(proto.ProcessUnknown, reason, time.Now())
		wantBody(t, get(), "data-process-unknown", "Agent belum bisa memeriksa proses MySQL mana", words,
			"Ini saja bukan tanda kerusakan")
		wantNoBody(t, get(), "<script>alert", "&lt;script&gt;")
	}
	for _, check := range []string{proto.ProcessSame, proto.ProcessDifferent, "", "sesuatu"} {
		view(check, "", time.Now())
		wantNoBody(t, get(), "data-process-unknown", "esuai dengan MySQL", "proses MySQL mana")
	}
	// With the alert open, the line says that it stays and what closes it.
	view(proto.ProcessUnknown, proto.ProcessReasonTimeout, time.Now())
	wantNoBody(t, get(), "tetap ada: ia hanya tertutup")
	if _, err := e.st.OpenAlert(store.Alert{Kind: monitor.KindMySQLOtherInstance, ServerID: 1, OpenedAt: time.Now(), Message: "x"}); err != nil {
		t.Fatal(err)
	}
	wantBody(t, get(), "data-process-unknown", "pemeriksaan tidak selesai tepat waktu",
		"tetap ada: ia hanya tertutup bila pemeriksaan menjawab")
	view(proto.ProcessUnknown, proto.ProcessReasonTimeout, time.Now().Add(-time.Hour))
	wantNoBody(t, get(), "data-process-unknown")
}
