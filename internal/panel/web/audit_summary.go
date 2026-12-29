package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// How auditDetailSummary words a detail field's value.
const (
	sumText    = iota // the string or number as it is
	sumID             // a topology id: #3
	sumServer         // a server id: its name when known, else #3
	sumFlag           // a boolean shown only when true: "ya"
	sumList           // a list: a, b
	sumHours          // hours: 24 jam
	sumTime           // an RFC 3339 time: dd-mm-yyyy HH:MM
	sumJob            // a job id, its first 8 characters
	sumKind           // a job kind (kindLabel)
	sumAction         // a confirmation's action
	sumMode           // a promote mode: terencana, darurat
	sumChanges        // settings_update's changes: key old → new, …
	sumHash           // a SHA-256 in hex: whole
)

// auditSummaryRunes caps each value of a detail summary.
const auditSummaryRunes = 60

type auditDetailField struct {
	key, label string
	how        int
}

// auditDetailFields are the detail keys the audit handlers write, in the
// order a summary lists them. target_kind and target_id are left out: the
// Target column shows them.
var auditDetailFields = []auditDetailField{
	{"candidate", "kandidat", sumServer},
	{"candidate_id", "kandidat", sumServer},
	{"mode", "mode", sumMode},
	{"accept_partial", "terima sebagian", sumFlag},
	{"accept_unreachable", "terima replika tak terjangkau", sumFlag},
	{"accept_branched", "terima replika bercabang", sumFlag},
	{"accept_former", "terima tulisan tertinggal di kandidat lama", sumFlag},
	{"action", "aksi", sumAction},
	// P35 (not in the spec): a light action's token issued through the
	// password window.
	{"window", "lewat jendela kata sandi", sumFlag},
	{"name", "nama", sumText},
	{"unquarantined", "lepas karantina", sumFlag},
	{"repair", "pasang ulang", sumFlag},
	{"mysql_user", "pengguna MySQL", sumText},
	{"accepted_untested_version", "versi belum diuji yang disetujui", sumText}, // P747
	{"host", "host", sumText},
	{"port", "port", sumText},
	{"hostname", "nama host", sumText},
	// P410: the pairing failure row (stage, cause) of agent_pair.
	{"stage", "tahap", sumText},
	{"cause", "sebab", sumText},
	{"source_host", "host sumber", sumText},
	{"source_port", "port sumber", sumText},
	// P78 (not in the spec): the labels of the detail keys below that had
	// none (TestAuditLabelsComplete lists every key the code writes).
	{"old_source_host", "host sumber lama", sumText},
	{"old_source_port", "port sumber lama", sumText},
	{"address", "alamat agent", sumText},
	{"old_address", "alamat lama", sumText},
	{"new_address", "alamat baru", sumText},
	{"replaced", "mengganti agent lama", sumFlag},
	{"agent_version", "versi agent", sumText},
	{"arch", "arsitektur", sumText},
	{"cert_serial", "nomor sertifikat agent", sumText},
	{"master_server_id", "master", sumServer},
	{"old_master_server_id", "master lama", sumServer},
	{"topology_id", "topologi", sumID},
	{"databases", "database", sumList},
	{"force_dump", "dump ulang", sumFlag},
	{"rebuild_old_master", "bangun ulang master lama", sumFlag},
	{"drop_data", "hapus data", sumFlag},
	{"wipe_list", "kosongkan", sumList},
	{"wipe_only", "hanya kosongkan", sumList},
	// What a confirmation dialog showed and the operator acknowledged
	// (R-125).
	{"shown_databases", "database ditampilkan", sumText},                       // P924
	{"approved_count", "database disetujui", sumText},                          // P925
	{"approved_sha256", "sidik daftar disetujui (SHA-256)", sumHash},           // P926
	{"accept_connections", "koneksi tersisa disetujui", sumFlag},               // P927
	{"confirm_wipe", "penghapusan data disetujui", sumFlag},                    // P928
	{"ack_own", "pernyataan Buka master dicentang", sumFlag},                   // P929
	{"ack_sent", "pernyataan Teruskan promote dicentang", sumFlag},             // P930
	{"shown_own_count", "transaksi hanya di master yang ditampilkan", sumText}, // P931
	{"backup_ack", "cadangan sudah dipastikan", sumText},
	{"old_master_dead", "master lama dipastikan mati", sumText},
	{"master_last_report", "laporan terakhir master", sumTime},
	{"master_report_received", "laporan master diterima", sumTime},
	{"skipped_red", "baris merah dilewati", sumList},
	{"continuation", "lanjutan promote", sumFlag},
	{"local_approval", "persetujuan di server", sumText},
	{"local_approval_age_sec", "umur persetujuan (detik)", sumText},
	{auditBackupDir, "folder cadangan", sumText},
	{auditOldBackupDir, "folder cadangan lama", sumText},
	{"max_age_hours", "batas umur cadangan", sumHours},
	{"old_max_age_hours", "batas umur cadangan lama", sumHours},
	{"marked", "ditandai", sumText},
	{"hours", "lama", sumHours},
	{"until", "sampai", sumTime},
	{"changed", "diubah", sumList},
	{"changes", "perubahan", sumChanges},
	{store.SettingTelegramChatID, "chat id", sumText},
	{store.SettingPanelBaseURL, "alamat dasar", sumText},
	{"names", "nama sertifikat", sumList},
	{"extra_names", "nama tambahan", sumText},
	{auditSalvageFile, "berkas", sumText},
	{"size", "ukuran (byte)", sumText},
	{"sent", "terkirim (byte)", sumText},
	{"warning", "dengan peringatan", sumFlag},
	{"reason", "alasan", sumText},
	{"job_id", "pekerjaan", sumJob},
	{"kind", "jenis", sumKind},
	{"result", "hasil", sumText},
	// Replica accounts (orchestrator.auditAccount).
	{"replica", "replika", sumText},
	{"master", "master", sumText},
	{"account", "akun", sumText},
	{"source", "sumber yang diikuti", sumText},
	{"sessions", "sambungan aktif", sumText},
	{"sessions_killed", "sambungan diputus", sumText},
	{"delay_reason", "sebab tertunda", sumText},
}

// auditLengthSuffixes are the keys lengths() writes for a refused
// action's strings and lists, and how a summary words their value.
var auditLengthSuffixes = []struct{ suffix, unit string }{{"_len", " karakter"}, {"_count", " item"}}

// auditSkippedKeys are detail keys a summary leaves out.
var auditSkippedKeys = map[string]bool{"target_kind": true, "target_id": true}

// confirmActionLabels name the confirmation actions that are not audit
// actions themselves (the detail of confirm_issued and the like).
var confirmActionLabels = map[string]string{
	ActResync:             "Resync ulang",
	ActDetach:             "Lepas replika",
	ActDeleteServer:       "Hapus server",
	ActUnlockMaster:       "Buka kunci master",
	ActPrepareMasterAgain: "Siapkan ulang sebagai master",
	ActRebuildOldMaster:   "Bangun ulang master lama",
	ActRequarantine:       "Pasang karantina lagi",
	ActAckOpen:            "Akui server terbuka",
	ActCertUpload:         "Pasang sertifikat keamanan panel sendiri",
	ActCertRevert:         "Kembali ke sertifikat panel",
	ActCertNames:          "Ubah nama sertifikat panel",
	// The light actions, as their buttons say (spec 5.1).
	ActRepairToken:  "Pasang ulang agent",
	ActConnectMySQL: "Hubungkan MySQL",
	ActStopReplica:  "Stop replika",
	ActTelegram:     "Simpan pengaturan",
}

// auditDetailSummary words an audit entry's detail_json for people (design
// spec 5.6): "kandidat: #3; terima sebagian: ya". Known keys come in
// auditDetailFields' order with their own wording, a refused action's
// lengths (<key>_len, <key>_count) as "N karakter" and "N item", other keys
// as "key: value" after them. "" for an empty detail; a detail that is not
// a JSON object is shown as it is, cut. action is not needed by the
// wording today; the keys alone decide it.
func auditDetailSummary(action, detailJSON string) string {
	return auditDetailSummaryNamed(detailJSON, nil)
}

// auditDetailSummaryNamed is auditDetailSummary with the servers' names:
// a server id in the detail reads as its name ("kandidat: replika-a"),
// or "#id" when names does not know it.
func auditDetailSummaryNamed(detailJSON string, names map[int64]string) string {
	detailJSON = strings.TrimSpace(detailJSON)
	if detailJSON == "" || detailJSON == "{}" {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(detailJSON)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return cutRunes(detailJSON, auditSummaryRunes)
	}
	var parts []string
	seen := map[string]bool{}
	add := func(label, value string) {
		if value != "" {
			parts = append(parts, label+": "+value)
		}
	}
	for _, f := range auditDetailFields {
		if v, ok := m[f.key]; ok {
			seen[f.key] = true
			add(f.label, summaryValue(v, f.how, names))
		}
		for _, l := range auditLengthSuffixes {
			if v, ok := m[f.key+l.suffix]; ok {
				seen[f.key+l.suffix] = true
				add(f.label, summaryValue(v, sumText, nil)+l.unit)
			}
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] && !auditSkippedKeys[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		add(k, summaryValue(m[k], sumText, nil))
	}
	return strings.Join(parts, "; ")
}

// summaryValue words one value; "" leaves its field out.
func summaryValue(v any, how int, names map[int64]string) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		switch {
		case how == sumFlag && !x:
			return ""
		case x:
			return "ya"
		}
		return "tidak"
	case []any:
		items := make([]string, 0, len(x))
		for _, it := range x {
			if s := summaryValue(it, sumText, nil); s != "" {
				items = append(items, s)
			}
		}
		return cutRunes(strings.Join(items, ", "), auditSummaryRunes)
	case map[string]any:
		if how == sumChanges {
			return changesSummary(x)
		}
		raw, err := json.Marshal(x) // compact JSON, not Go's map[k:v]
		if err != nil {
			return ""
		}
		return cutRunes(string(raw), auditSummaryRunes)
	}
	s := fmt.Sprint(v)
	switch how {
	case sumHash:
		if b, err := hex.DecodeString(s); err == nil && len(b) == sha256.Size {
			return s
		}
	case sumID:
		return "#" + s
	case sumServer:
		if id, err := strconv.ParseInt(s, 10, 64); err == nil {
			if name, ok := names[id]; ok {
				return cutRunes(name, auditSummaryRunes)
			}
		}
		return "#" + s
	case sumHours:
		return s + " jam"
	case sumTime:
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return fmtDateTime(t)
		}
	case sumJob:
		return cutRunes(s, 8)
	case sumKind:
		return kindLabel(s)
	case sumMode:
		switch s {
		case proto.PromotePlanned:
			return "terencana"
		case proto.PromoteEmergency:
			return "darurat"
		}
	case sumAction:
		return confirmActionText(s)
	}
	return cutRunes(s, auditSummaryRunes)
}

// confirmActionText words a confirmation's action: its label, and for an
// action issued for one job or one salvage file (job_retry:<id>,
// salvage_download:<name>) the label with the job's first 8 characters or
// the file's name.
func confirmActionText(s string) string {
	label := func(a string) string {
		if l, ok := confirmActionLabels[a]; ok {
			return l
		}
		return auditActionLabel(a)
	}
	base, rest, ok := strings.Cut(s, ":")
	switch {
	case ok && slices.Contains(jobActions, base):
		return label(base) + " " + cutRunes(rest, 8)
	case ok && slices.Contains(fileActions, base):
		return label(base) + " " + cutRunes(rest, auditSummaryRunes)
	}
	return cutRunes(label(s), auditSummaryRunes)
}

// changesSummary words settings_update's changes: each key, in order,
// with "old → new" ("(kosong)" for an empty value), or the word it holds
// instead (a secret's "diubah"); cut to auditSummaryRunes.
func changesSummary(changes map[string]any) string {
	keys := make([]string, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	word := func(v any) string {
		if s := summaryValue(v, sumText, nil); s != "" {
			return s
		}
		return "(kosong)"
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		c, ok := changes[k].(map[string]any)
		if !ok {
			parts = append(parts, k+" "+word(changes[k]))
			continue
		}
		parts = append(parts, k+" "+word(c["old"])+" → "+word(c["new"]))
	}
	return cutRunes(strings.Join(parts, ", "), auditSummaryRunes)
}

// cutRunes is s cut to n runes, with "…" when cut.
func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
