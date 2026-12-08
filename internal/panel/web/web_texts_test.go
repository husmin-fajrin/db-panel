package web_test

import (
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/panel/monitor"
	"github.com/husmin-fajrin/db-panel/internal/panel/orchestrator"
	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// The texts of the text pass (plan 5b-3 part B, Task 25b), letter for
// letter.
const (
	textP46             = `Promote ke kandidat %s sudah dikirim dan panel belum tahu hasilnya. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini": panel membaca kandidat lebih dulu.`
	textT14t            = `Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali, buka master di servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati.`
	textP93             = `Kandidat %s sudah menerima tulisan sebagai master baru, tetapi pekerjaan promote-nya belum selesai. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini" untuk menyelesaikannya.`
	textLockLostBothOff = `MySQL replika ini tidak lagi terkunci hanya-baca (super_read_only mati), sehingga aplikasi bisa menulis ke sana dan isinya bisa berbeda dari master.`
	textP48             = `MySQL replika ini terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF): akun dengan hak SUPER bisa menulis ke sana, sehingga isinya bisa berbeda dari master.`
	textP94             = `MySQL replika ini tidak terkunci hanya-baca (read_only OFF, super_read_only ON): aplikasi bisa menulis ke sana, sehingga isinya bisa berbeda dari master.`
	textReasonWritable  = `Bisa ditulis (super_read_only mati); mungkin sudah menjadi master`
	textP50             = `Terakhir melaporkan bisa ditulis dan sekarang tidak menjawab; mungkin sudah menjadi master`
	textP96             = `Bisa ditulis (read_only mati); mungkin sudah menjadi master`
	textP51             = `Kunci hanya-baca (read_only dan super_read_only) di MySQL master ini dilepas bila agent master menerimanya. Bila master dikunci untuk promote, agent menolak dan menyebut jalan keluarnya.`
	textP52             = `Buka kunci master %s? Bila agent menerimanya, aplikasi bisa menulis lagi ke server ini.`
	// textP116 leads T14t for a sent promote that is superseded (final
	// review I3): no Ulangi there.
	textP116 = `Promote ke kandidat %s sudah dikirim, tetapi pekerjaannya tidak bisa diulangi lagi, jadi panel tidak punya tombol untuk membuka kunci master ini.`
)

// inner is the part of s after the first from up to the next to (both
// excluded); "" when from is missing.
func inner(s, from, to string) string {
	return strings.TrimPrefix(between(s, from, to), from)
}

// sentBanner is the text of the master page's banner of a sent promote
// job, before its link.
func sentBanner(t *testing.T, body string) string {
	t.Helper()
	banner := between(body, "data-promote-sent>", "</div></div>")
	text := inner(banner, `<div class="flex-1">`, ` <a class="link mono" href="/jobs/`)
	if text == "" {
		t.Fatalf("no sent promote banner text in:\n%s", banner)
	}
	return text
}

// TestMasterPageSentLockTextP46: the Terkunci master's planned promote
// job whose lock record stands sent mysql.promote: the banner reads P46
// with its tail T14t, before the link to the job. Row added by the text
// pass: a job past the point of no return (the candidate took writes, a
// later step failed) reads P93, without T14t's root command. Row of the
// fix wave (final review I3): a sent job that is superseded hides and
// refuses Ulangi, so P46 gives way to P116 and T14t.
func TestMasterPageSentLockTextP46(t *testing.T) {
	for _, c := range []struct {
		name, params, want string
		superseded         string
	}{
		{"sent", `{"master_server_id":1,"candidate_server_id":2,"lock_tried":true,"promote_sent":true}`,
			fmt.Sprintf(textP46, "db-replika") + " " + fmt.Sprintf(textT14t, "db-master"), ""},
		{"past the point", `{"master_server_id":1,"candidate_server_id":2,"lock_tried":true,"promote_sent":true,"past_point":true}`,
			fmt.Sprintf(textP93, "db-replika"), ""},
		{"sent, superseded", `{"master_server_id":1,"candidate_server_id":2,"lock_tried":true,"promote_sent":true}`,
			fmt.Sprintf(textP116, "db-replika") + " " + fmt.Sprintf(textT14t, "db-master"),
			"kandidat tidak lagi replika topologi ini"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, mon := controlEnv(t)
			const sentJob = "5555555555555555555555555555555c"
			storeJob(t, e.st, sentJob, orchestrator.KindPromotePlanned, 1, c.params, store.JobPartial,
				"Kunci master", "Jadikan master baru")
			f.unlockJob, f.unlockSent = sentJob, true
			if c.superseded != "" {
				f.mu.Lock()
				f.superseded = map[string]string{sentJob: c.superseded}
				f.mu.Unlock()
			}
			mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
			rec := e.do("GET", "/masters/1", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			if got := sentBanner(t, rec.Body.String()); got != template.HTMLEscapeString(c.want) {
				t.Fatalf("banner %q\nwant %q", got, template.HTMLEscapeString(c.want))
			}
		})
	}
}

// TestStatusLockLostVariants: the status card of a replica whose lock is
// lost words the flags it reads: both OFF today's text, read_only ON with
// super_read_only OFF P48, read_only OFF with super_read_only ON P94
// (a row the text pass added: only a MySQL start leaves it).
func TestStatusLockLostVariants(t *testing.T) {
	for _, c := range []struct {
		ro, sro bool
		want    string
	}{
		{false, false, textLockLostBothOff},
		{true, false, textP48},
		{false, true, textP94},
	} {
		e, _, mon := controlEnv(t)
		mon.setView(monitor.View{ServerID: 2, Role: store.RoleReplica,
			Status: monitor.Status{Code: monitor.StatusSynced, LockLost: true, LockLostReadOnly: c.ro},
			Snap:   &proto.HealthSnapshot{MySQLOK: true, ReadOnly: c.ro, SuperReadOnly: c.sro}})
		rec := e.do("GET", "/replicas/2", nil, e.cookie())
		wantCode(t, rec, http.StatusOK)
		got := inner(rec.Body.String(), `<p class="text-sm text-error-text" data-lock-lost>`, "</p>")
		if got != template.HTMLEscapeString(c.want) {
			t.Errorf("read_only %v, super_read_only %v: %q\nwant %q", c.ro, c.sro, got, template.HTMLEscapeString(c.want))
		}
	}
}

// TestPromoteRowWritableReasons: why a writable replica cannot be chosen:
// read now with super_read_only OFF reasonWritable, read read_only OFF
// with super_read_only ON P96 (added by the text pass), not answering with
// a writable last report P50.
func TestPromoteRowWritableReasons(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*orchestrator.Candidate)
		want string
	}{
		{"writable", func(c *orchestrator.Candidate) { c.Writable = true }, textReasonWritable},
		{"read_only off only", func(c *orchestrator.Candidate) { c.Writable, c.WritableReadOnlyOffOnly = true, true }, textP96},
		{"silent", func(c *orchestrator.Candidate) { c.WritableSilent = true }, textP50},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, _ := promoteEnv(t)
			v := plannedView()
			c.set(&v.Candidates[1])
			f.setView(v)
			rec := e.do("GET", "/masters/1/promote", nil, e.cookie())
			wantCode(t, rec, http.StatusOK)
			row := between(rec.Body.String(), `data-candidate-row="3"`, "</tr>")
			if got := inner(row, `<span class="text-warning-text">Tidak: `, "</span>"); got != template.HTMLEscapeString(c.want) {
				t.Fatalf("reason %q\nwant %q", got, template.HTMLEscapeString(c.want))
			}
		})
	}
}

// TestUnlockMasterDialogTexts: "Buka kunci master" says the lock goes
// only when the master's agent takes it (it refuses a lock for promote),
// in its paragraph (P51) and in its confirming dialog (P52).
func TestUnlockMasterDialogTexts(t *testing.T) {
	e, _, mon := controlEnv(t)
	mon.setView(monitor.View{ServerID: 1, Role: store.RoleMaster, Status: monitor.Status{Code: monitor.StatusLocked}})
	rec := e.do("GET", "/masters/1", nil, e.cookie())
	wantCode(t, rec, http.StatusOK)
	modal := between(rec.Body.String(), `<dialog id="modal-unlock"`, "</dialog>")
	if got := inner(modal, "</h2>\n    <p>", "</p>"); got != template.HTMLEscapeString(textP51) {
		t.Errorf("paragraph %q\nwant %q", got, textP51)
	}
	want := template.HTMLEscapeString(fmt.Sprintf(textP52, "db-master"))
	if got := inner(modal, `data-confirm-text="`, `"`); got != want {
		t.Errorf("dialog text %q\nwant %q", got, want)
	}
}
