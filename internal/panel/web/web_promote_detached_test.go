package web_test

import (
	"html/template"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/panel/web"
)

const (
	detachedJob  = "77777777777777777777777777777777"
	detachedText = "Promote sebelumnya ke server db-replika sudah dikirim, <teks P683>."
)

// detachedEnv plants a partial promotion whose job the orchestrator words as
// left by a detached candidate.
func detachedEnv(t *testing.T) (*env, *fakeOrch) {
	t.Helper()
	e, f, _ := promoteEnv(t)
	f.setView(plannedView())
	topo, err := e.st.GetTopologyByMaster(1)
	if err != nil {
		t.Fatal(err)
	}
	storeJob(t, e.st, detachedJob, orchestrator.KindPromotePlanned, 1,
		`{"master_server_id":1,"candidate_server_id":2,"promotion_id":1,"promote_sent":true}`,
		store.JobPartial, "Jadikan master baru")
	if _, err := e.st.AddPromotion(store.Promotion{TopologyID: topo.ID, Mode: "planned", OldMasterServerID: 1,
		NewMasterServerID: 2, StartedAt: time.Now(), Status: "partial", JobID: detachedJob}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.unprovenText = map[string]string{detachedJob: detachedText}
	f.superseded = map[string]string{detachedJob: "kandidat tidak lagi replika topologi ini"}
	f.mu.Unlock()
	return e, f
}

func TestPromoteScreenDetachedCandidate(t *testing.T) {
	e, f := detachedEnv(t)
	rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-promote-blocked", template.HTMLEscapeString(detachedText), `href="/jobs/`+detachedJob+`"`)
	wantNoBody(t, rec, "tekan Ulangi", `data-confirm-action="promote"`)
	// Opening the page lets the candidate's proof settle the promote first.
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.settled) == 0 || f.settled[0] != 1 {
		t.Fatalf("SettleDetachedPromote calls = %v, want master 1", f.settled)
	}
}

func TestJobPageDetachedCandidate(t *testing.T) {
	e, _ := detachedEnv(t)
	rec := e.do("GET", "/jobs/"+detachedJob, nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(detachedText))
	wantNoBody(t, rec, "Mulai pekerjaan baru", ">Ulangi dari tahap ini<")
}

// The page's lock refusal of a sent job names no "Buka kunci promote".
func TestPromoteScreenSentLockRefusal(t *testing.T) {
	const job = "88888888888888888888888888888888"
	for _, superseded := range []bool{false, true} {
		e, f, _ := promoteEnv(t)
		f.setView(plannedView())
		until := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)
		f.setLockRecords(orchestrator.LockRecord{JobID: job, MasterID: 1, CandidateID: 2, Sent: true, Until: until})
		if superseded {
			f.mu.Lock()
			f.superseded = map[string]string{job: "kandidat tidak lagi replika topologi ini"}
			f.mu.Unlock()
		}
		rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		want := (&orchestrator.LockStandsError{Code: "planned", Master: "db-master", JobID: job, Sent: true,
			Superseded: superseded, Until: until}).Error()
		wantBody(t, rec, "data-promote-blocked", template.HTMLEscapeString(want))
		wantNoBody(t, rec, "Buka kunci promote")
	}
}

const formerText = "Kandidat db-replika dilepas dan mungkin memuat tulisan sendiri <P686>."

// formerView is a planned view naming a settled, held former candidate.
func formerView(branched, needs bool) orchestrator.PromoteView {
	v := plannedView()
	v.Branched = branched
	v.Former = &orchestrator.FormerCandidate{Name: "db-lepas", JobID: detachedJob, Text: formerText, NeedsAck: needs,
		Ack: "Tulisan di db-lepas tertinggal <P696>.", AckLabel: "Saya setuju tertinggal <P697>.",
		BothLabel: "Saya setuju keduanya <P698>."}
	return v
}

func TestPromoteScreenFormerCandidate(t *testing.T) {
	esc := template.HTMLEscapeString
	for _, tc := range []struct {
		name            string
		branched, needs bool
		want, not       []string
	}{
		{"needs tick", false, true,
			[]string{"data-former", esc(formerText), `href="/jobs/` + detachedJob + `"`, `name="accept_branched" value="former"`,
				esc("Saya setuju tertinggal <P697>.")}, []string{`value="both"`}},
		{"holds nothing", false, false, []string{"data-former", esc(formerText)}, []string{`name="accept_branched"`}},
		{"branched too", true, true, []string{"data-former", `name="accept_branched" value="both"`,
			esc("Saya setuju keduanya <P698>.")}, []string{`value="former"`, `value="1"`}},
		{"branched alone", true, false, []string{"data-former", `name="accept_branched" value="1"`},
			[]string{`value="former"`, `value="both"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, _ := promoteEnv(t)
			f.setView(formerView(tc.branched, tc.needs))
			rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			wantBody(t, rec, tc.want...)
			wantNoBody(t, rec, tc.not...)
		})
	}
}

// The former candidate's tick is its own answer: it is not the branched
// replicas' acceptance, and the branched tick alone is not it.
func TestPromotePostFormerTick(t *testing.T) {
	for _, tc := range []struct {
		name, value     string
		branched        bool
		ok              bool
		branch, formerT bool
	}{
		{"no tick", "", false, false, false, false},
		{"branched value alone", "1", false, false, false, false},
		{"former", "former", false, true, false, true},
		{"both", "both", true, true, true, true},
		{"former while branched", "former", true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, _ := promoteEnv(t)
			f.setView(formerView(tc.branched, true))
			form := promoteForm("2", "planned", "accept_unreachable", "4", "confirm_replica_name", "db-replika")
			if tc.value != "" {
				form.Set("accept_branched", tc.value)
			}
			rec := e.do("POST", "/masters/1/promote", withToken(t, e, form, web.ActPromote, "master", 1), e.cookie())
			got := f.promoteList()
			if !tc.ok {
				wantCode(t, rec, http.StatusBadRequest)
				if tc.value != "former" {
					wantBody(t, rec, template.HTMLEscapeString("Tulisan di db-lepas tertinggal <P696>."))
				}
				if len(got) != 0 {
					t.Fatalf("promote started: %+v", got)
				}
				return
			}
			wantCode(t, rec, http.StatusSeeOther)
			if len(got) != 1 || got[0].AcceptFormer != tc.formerT || got[0].AcceptBranched != tc.branch {
				t.Fatalf("StartPromote got %+v", got)
			}
		})
	}
}

func TestJobPageSettledDetachedRootOnly(t *testing.T) {
	e, f := detachedEnv(t)
	const root = "Kunci tidak bisa dibuka dari panel: sudo dbpanel agent unlock-master <P695>."
	f.mu.Lock()
	f.unprovenText = nil
	f.unlockOffered = map[string]bool{detachedJob: true}
	f.unsentBox = map[string]orchestrator.UnsentBox{detachedJob: {JobID: detachedJob, RootOnly: root}}
	f.mu.Unlock()
	rec := e.do("GET", "/jobs/"+detachedJob, nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(root))
	wantNoBody(t, rec, "Buka kunci promote", "Teruskan promote", "Buka master")
}

func TestDeleteDialogDetachedCandidate(t *testing.T) {
	const want = "Jangan hapus server ini dari panel selagi promote ke server ini belum terbukti selesai: sesudah dihapus, " +
		"panel tidak akan pernah bisa menuntaskannya dan topologi itu tidak bisa promote lagi."
	e, f := detachedEnv(t)
	rec := e.do("GET", "/servers/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantNoBody(t, rec, template.HTMLEscapeString(want))
	f.mu.Lock()
	f.unprovenServer = 2
	f.mu.Unlock()
	rec = e.do("GET", "/servers/2", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, template.HTMLEscapeString(want))
}

// A refused post never comes back with a wider consent ticked than the one
// posted: the old "1" leaves "both" empty.
func TestPromoteRefusedConsentNotPreticked(t *testing.T) {
	for _, tc := range []struct {
		value   string
		checked bool
	}{{"1", false}, {"former", false}, {"both", true}} {
		t.Run(tc.value, func(t *testing.T) {
			e, f, _ := promoteEnv(t)
			f.setView(formerView(true, true))
			// No typed replica name: every post is refused.
			form := promoteForm("2", "planned", "accept_unreachable", "4", "accept_branched", tc.value)
			rec := e.do("POST", "/masters/1/promote", withToken(t, e, form, web.ActPromote, "master", 1), e.cookie())
			wantCode(t, rec, http.StatusBadRequest)
			if tc.checked {
				wantBody(t, rec, `value="both" checked>`)
			} else {
				wantBody(t, rec, `value="both">`)
			}
		})
	}
}

// A former candidate that answers writable blocks the screen and the post,
// ticked or not.
func TestPromoteFormerWritable(t *testing.T) {
	const refusal = "Server db-lepas sekarang tidak baca-saja <P701>."
	e, f, _ := promoteEnv(t)
	v := formerView(false, false)
	v.Former.Refusal = refusal
	f.setView(v)
	rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	wantBody(t, rec, "data-promote-blocked", template.HTMLEscapeString(refusal), "data-former")
	wantNoBody(t, rec, `name="accept_branched"`, `data-confirm-action="promote"`)
	form := promoteForm("2", "planned", "accept_unreachable", "4", "accept_branched", "former")
	rec = e.do("POST", "/masters/1/promote", withToken(t, e, form, web.ActPromote, "master", 1), e.cookie())
	wantCode(t, rec, http.StatusBadRequest)
	wantBody(t, rec, template.HTMLEscapeString(refusal))
	if got := f.promoteList(); len(got) != 0 {
		t.Fatalf("promote started: %+v", got)
	}
}

// The consent about a former candidate's writes is in the start's audit.
func TestPromoteFormerTickAudited(t *testing.T) {
	for value, want := range map[string]bool{"former": true, "": false} {
		e, f, _ := promoteEnv(t)
		f.setView(formerView(false, value != ""))
		form := promoteForm("2", "planned", "accept_unreachable", "4", "accept_branched", value)
		rec := e.do("POST", "/masters/1/promote", withToken(t, e, form, web.ActPromote, "master", 1), e.cookie())
		wantCode(t, rec, http.StatusSeeOther)
		entries, err := e.st.ListAudit(0, time.Time{}, 1)
		if err != nil || len(entries) != 1 || entries[0].Action != "promote" {
			t.Fatalf("audit = %+v, %v", entries, err)
		}
		if got := strings.Contains(entries[0].DetailJSON, `"accept_former":true`); got != want {
			t.Errorf("%q: detail = %s", value, entries[0].DetailJSON)
		}
		const label = "terima tulisan tertinggal di kandidat lama: ya"
		if got := strings.Contains(web.AuditDetailSummary("promote", entries[0].DetailJSON), label); got != want {
			t.Errorf("%q: summary = %q", value, web.AuditDetailSummary("promote", entries[0].DetailJSON))
		}
	}
}
