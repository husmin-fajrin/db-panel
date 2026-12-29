package monitor

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/husmin-fajrin/db-panel/internal/panel/store"
	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// A master whose data is replaced by an older copy keeps its address and
// certificate, and its replicas may go on without any error (R-135). The
// panel keeps each master's server_uuid and the highest number of that uuid
// (store.MasterData) and notices when a live report contradicts them. It
// only tells: nothing is refused or changed on any server. A rollback is
// seen only when a report arrives before the master has written as many
// transactions as it lost.

// KindMasterDataChanged: a master reported another server_uuid than the
// recorded one, or a lower number of the same one; critical, and latched
// until the master is recorded again (Siapkan master, or a promote).
const KindMasterDataChanged = "master_data_changed"

// masterDataSettle: after a job recorded a master's data, reports taken
// less than this later are not judged. One read before the job's own
// reading may still be on its way, and would look like a lower number.
const masterDataSettle = 30 * time.Second

// MasterSeed is the record of a master a job has just read (uuid and
// gtid_executed, at readAt), for Siapkan master and promote. An empty set is
// a master that has written nothing. It is nil when the two cannot be
// read: the master's next live report is then the baseline.
func MasterSeed(uuid, gtidExecuted string, readAt time.Time) *store.MasterData {
	u, ok := ServerUUIDForm(uuid)
	if !ok {
		return nil
	}
	var txn uint64
	if gtidExecuted != "" {
		if txn, ok = OwnHighest(gtidExecuted, u); !ok {
			return nil
		}
	}
	return &store.MasterData{ServerUUID: u, Txn: txn, RecordedAt: readAt, After: readAt.Add(masterDataSettle)}
}

// OwnHighest is the highest transaction number of uuid's untagged GTIDs in
// set; 0 when the set has none. Tagged intervals ("uuid:tag:1-5") are
// another numbering and are not counted. ok is false for an empty set, one
// longer than a health report may be, or anything it cannot read.
func OwnHighest(set, uuid string) (highest uint64, ok bool) {
	if len(set) > proto.MaxHealthPayload {
		return 0, false
	}
	set = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, set)
	if set == "" {
		return 0, false
	}
	for item := range strings.SplitSeq(set, ",") {
		source, rest, found := strings.Cut(item, ":")
		u, form := ServerUUIDForm(source)
		if !found || !form {
			return 0, false
		}
		own, tagged := strings.EqualFold(u, uuid), false
		for p := range strings.SplitSeq(rest, ":") {
			if p == "" {
				return 0, false
			}
			if c := p[0]; c < '0' || c > '9' {
				if !isTag(p) {
					return 0, false
				}
				tagged = true
				continue
			}
			loText, hiText, isRange := strings.Cut(p, "-")
			if !isRange {
				hiText = loText
			}
			lo, err1 := strconv.ParseUint(loText, 10, 64)
			hi, err2 := strconv.ParseUint(hiText, 10, 64)
			if err1 != nil || err2 != nil || lo == 0 || hi < lo || hi > math.MaxInt64 {
				return 0, false
			}
			if own && !tagged {
				highest = max(highest, hi)
			}
		}
	}
	return highest, true
}

// isTag: p has the form of a GTID tag (a letter or "_", then letters,
// digits and "_", 32 at most).
func isTag(p string) bool {
	if len(p) > 32 {
		return false
	}
	for i, r := range p {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// judgeMasterData compares a live report of id, taken at at, with what is
// recorded of it. Only the topology's current master is judged, and only by
// a report that says both its uuid and its set: anything else raises no
// alarm and changes no record. The caller holds mu.
func (m *Monitor) judgeMasterData(id int64, snap *proto.HealthSnapshot, at, now time.Time) {
	s := m.state(id)
	if s.role != store.RoleMaster || !snap.MySQLOK || snap.ProcessCheck == proto.ProcessDifferent ||
		now.Sub(at) > m.settings.StaleAfter {
		return
	}
	uuid, ok := ServerUUIDForm(snap.ServerUUID)
	if !ok {
		return
	}
	txn, ok := OwnHighest(snap.GTIDExecuted, uuid)
	if !ok {
		return
	}
	d, err := m.st.GetMasterData(id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		err = m.st.BaselineMasterData(store.MasterData{TopologyID: s.topoID, ServerID: id, ServerUUID: uuid,
			Txn: txn, RecordedAt: at})
	case err != nil:
	case d.Alarm != "" || at.Before(d.After):
	case uuid != d.ServerUUID:
		err = m.st.LatchMasterData(d.TopologyID, id, store.MasterDataIdentity, uuid, txn, at)
	case txn < d.Txn:
		err = m.st.LatchMasterData(d.TopologyID, id, store.MasterDataBack, uuid, txn, at)
	case txn > d.Txn:
		err = m.st.RaiseMasterData(d.TopologyID, id, txn, at)
	}
	if err != nil {
		m.log.Warn("master data not judged", "server_id", id, "err", err)
	}
}

// textDataIdentity is P971: the alert's message after another server_uuid;
// the times are of the first such report and of the record.
const textDataIdentity = "Panel melihat (%s) MySQL di master ini melapor dengan identitas (server_uuid) yang lain " +
	"daripada yang dicatat panel pada %s. Ini terjadi bila folder datanya diganti atau dibuat ulang, jadi replika " +
	"mungkin mengikuti data yang tidak lagi dimiliki master ini. Berkas identitas (auto.cnf) yang terhapus saja " +
	"tidak menghilangkan data, jadi peringatan ini bukan bukti bahwa ada data yang hilang. "

// textDataBack is P972: the alert's message after a lower number.
const textDataBack = "Nomor transaksi tertinggi milik master ini turun: panel mencatat %d pada %s, lalu master " +
	"melaporkan %d pada %s. Biasanya ini berarti datanya dikembalikan ke keadaan yang lebih lama; riwayat " +
	"transaksi MySQL yang direset, atau transaksi terakhir yang hilang saat server mati mendadak, juga bisa " +
	"menghasilkan ini. Angka yang naik lagi sesudahnya tidak mengembalikan transaksi yang hilang. "

// textDataRepair is P973, what P971 and P972 end with.
const textDataRepair = "Periksa setiap replika master ini: replika yang tetap jalan bisa menyimpan data yang " +
	"berbeda tanpa error apa pun, jadi replikasi yang berjalan bukan bukti datanya sama. Perbaikan yang aman untuk " +
	"tiap replika adalah Resync ulang di halaman replikanya. Resync ulang membuang data replika itu, termasuk " +
	"transaksi yang hanya ada di sana; bila transaksi itu masih diperlukan, selamatkan dulu. Sesudah semua replika " +
	"selesai, jalankan Siapkan master lagi (tombol Siapkan sebagai master di halaman server master ini; bila tidak " +
	"langsung terlihat, ada di Tindakan lanjutan) untuk menutup peringatan ini. Bila Resync ulang ditolak karena " +
	"master belum siap, jalankan Siapkan master lebih dulu; peringatan ini lalu tertutup, tetapi replikanya tetap " +
	"harus di-Resync ulang."

// textDataRecorded is P974, the close reason after Siapkan master.
const textDataRecorded = "Siapkan master sudah dijalankan lagi dan panel mencatat ulang data master ini; itu " +
	"tidak membuktikan data replikanya sudah sama"

// textDataNotMaster is P975, the close reason after a promote.
const textDataNotMaster = "server ini bukan master lagi di panel"

// masterDataMessage words the latched alarm of d.
func masterDataMessage(d store.MasterData) string {
	const layout = "02-01 15:04"
	seen, recorded := d.AlarmAt.Local().Format(layout), d.RecordedAt.Local().Format(layout)
	if d.Alarm == store.MasterDataIdentity {
		return fmt.Sprintf(textDataIdentity, seen, recorded) + textDataRepair
	}
	return fmt.Sprintf(textDataBack, d.Txn, recorded, d.AlarmTxn, seen) + textDataRepair
}
