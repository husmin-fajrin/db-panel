package web_test

import (
	"html/template"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
)

// TestTightenRouteGone: certificate verification is no separate step any
// more: no route, and the master page offers nothing for it.
func TestTightenRouteGone(t *testing.T) {
	e, f, _ := newMySQLEnv(t)
	c := e.cookie()
	master := e.pairedOnline(t, "db-master")
	topo := e.makeMaster(t, master, shopDatabases...)
	replica := e.pairedOnline(t, "db-replika")
	if _, err := e.st.AddReplica(topo.ID, replica.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReplicaState(replica.ID, store.ReplicaReady, ""); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", "/masters/1", nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "Sambungan replikasi belum diverifikasi")
	wantNoBody(t, rec, "data-tighten", "tighten", "Wajibkan pemeriksaan")
	rec = e.do("POST", "/masters/1/tighten-tls", url.Values{}, c)
	wantCode(t, rec, http.StatusNotFound)
	wantCalls(t, f)
}

// TestOldTightenJobLabels: the job and audit rows an older panel wrote keep
// their labels, and a failed one shows the refusal instead of Ulangi.
func TestOldTightenJobLabels(t *testing.T) {
	e, f, _ := controlEnv(t)
	c := e.cookie()
	const label = "Wajibkan pemeriksaan sertifikat TLS"
	const done, failed = "5555555555555555555555555555555a", "5555555555555555555555555555555b"
	storeJob(t, e.st, done, "tighten_tls", 1, `{}`, store.JobSucceeded, "Pasang sertifikat di master")
	rec := e.do("GET", "/jobs/"+done, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, label)
	wantNoBody(t, rec, "Ulangi dari tahap ini")

	storeJob(t, e.st, failed, "tighten_tls", 1, `{}`, store.JobFailed, "Pasang sertifikat di master")
	const refusal = `Pekerjaan jenis ini sudah tidak ada di panel ini, jadi tidak bisa diulang.`
	f.retryRefused = map[string]string{failed: refusal}
	rec = e.do("GET", "/jobs/"+failed, nil, c)
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, label, template.HTMLEscapeString(refusal))
	wantNoBody(t, rec, "/jobs/"+failed+"/retry")
	wantBody(t, e.do("GET", "/jobs", nil, c), label)

	if _, err := e.st.AddAudit(store.AuditEntry{TS: time.Now(), Username: "admin", Action: "tighten_tls", TargetKind: "master", TargetID: 1,
		Outcome: "ok"}); err != nil {
		t.Fatal(err)
	}
	wantBody(t, e.do("GET", "/audit", nil, c), label)
}

// TestGateTLSExitsAreOnThePages: each way out the certificate row names for
// a replica is on the page it names, in the state it is named for (the
// states themselves: orchestrator's TestGateTLSNamesAnExitThatExists).
func TestGateTLSExitsAreOnThePages(t *testing.T) {
	const repair = `data-open-modal="modal-repair">Perbaiki sambungan replikasi<`
	const resync = `action="/replicas/2/resync/prepare"`
	for _, c := range []struct {
		name  string
		setup func(e *env, f *fakeOrch)
		path  string
		want  string
	}{
		{"offered", func(_ *env, f *fakeOrch) {
			f.repair = map[int64]orchestrator.RepairOffer{2: {State: orchestrator.RepairOffered}}
		}, "/replicas/2", repair},
		{"held", func(_ *env, f *fakeOrch) {
			f.held = map[int64]orchestrator.HeldView{2: {Held: true, Since: time.Now(), RowState: store.ReplicaReady,
				Exit: orchestrator.HeldExitStart}}
		}, "/replicas/2", "data-held>"},
		{"another source", func(*env, *fakeOrch) {}, "/replicas/2", resync},
		{"unfinished job", func(e *env, _ *fakeOrch) {
			storeJob(t, e.st, "6666666666666666666666666666666a", orchestrator.KindResyncReplica, 2, `{}`,
				store.JobRunning, "Tahap")
		}, "/jobs", "/jobs/6666666666666666666666666666666a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, _ := controlEnv(t)
			c.setup(e, f)
			rec := e.do("GET", c.path, nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			wantBody(t, rec, c.want)
		})
	}
}
