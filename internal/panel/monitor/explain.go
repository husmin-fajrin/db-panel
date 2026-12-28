package monitor

// Explanation is the plain-language reading of a replication error.
type Explanation struct {
	Text, Advice string
	// Primary names the button to highlight: "resync" | "start" | "repair"
	// (Perbaiki sambungan replikasi) | "master" (check the replication
	// account on the master's page) | "".
	Primary string
}

const unknownCause = "Penyebab belum dikenali panel."

var (
	expDuplicate = Explanation{
		Text:    "Data ganda: ada baris yang sudah ada di replika. Biasanya karena ada yang menulis langsung ke replika.",
		Advice:  "Resync ulang",
		Primary: "resync",
	}
	expDiskFull = Explanation{
		Text:    "Disk replika penuh.",
		Advice:  "Bereskan disk, lalu Start replika",
		Primary: "start",
	}
	// expRefused: the master refuses the replica's account, most often
	// because the replica's address changed. Its text is P679 and its
	// advice P680.
	expRefused = Explanation{
		Text: "Master menolak akun replikasi replika ini.",
		Advice: "Buka halaman replika itu dan tekan Perbaiki sambungan replikasi; bila tombol itu tidak ada, " +
			"periksa akun replikasi di halaman master",
		Primary: "repair",
	}
	expAccount = Explanation{
		Text:    "Akun replikasi ditolak master, atau server_id/UUID bentrok.",
		Advice:  "Periksa akun replikasi di halaman master",
		Primary: "master",
	}
	expNoMaster = Explanation{
		Text:    "Master tidak bisa dihubungi dari replika.",
		Advice:  "Periksa jaringan/master",
		Primary: "master",
	}
)

// explanations is the single table of known errors; add a row to teach the
// panel a new one.
var explanations = map[int]Explanation{
	1062: expDuplicate,
	1032: {
		Text:    "Baris tidak ditemukan: isi replika sudah berbeda dari master.",
		Advice:  "Resync ulang",
		Primary: "resync",
	},
	1236: {
		Text:    "Binlog master yang dibutuhkan sudah tidak ada: replika terlalu lama putus.",
		Advice:  "Resync ulang",
		Primary: "resync",
	},
	1594: {
		Text:    "Relay log di replika rusak.",
		Advice:  "Start replika; bila gagal lagi, Resync ulang",
		Primary: "start",
	},
	1021: expDiskFull, // disk full
	1114: expDiskFull, // table full
	3:    expDiskFull, // error writing file
	1045: expRefused,  // access denied (IO)
	1130: expRefused,  // host not allowed to connect (IO)
	1593: expAccount,  // fatal replica error, e.g. server_id/UUID clash (IO)
	2003: expNoMaster, // cannot connect (IO)
	2013: expNoMaster, // connection lost (IO)
}

// refusedAdvice is the way out of StatusRefused, in its explanation and its
// alert.
const refusedAdvice = "Di halaman server ini, bagian MySQL, pakai Hubungkan MySQL: kosongkan Host dan Port; bila itu gagal, isi keduanya " +
	"dengan alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp. Bila mysqld tidak ada di daftar itu, mungkin MySQL mati: " +
	"hentikan program yang menjawab port itu, dan ikuti petunjuk status sesudahnya"

// statusExplanations read the statuses a promotion leaves behind (spec
// 5.4, 5.6). Primary "repoint" is "Arahkan sekarang", "rebuild" the old
// master's rebuild.
var statusExplanations = map[string]Explanation{
	StatusRefused: { // P500
		Text: "Mungkin program lain memakai port MySQL yang tersimpan, misalnya perantara seperti ProxySQL atau HAProxy, " +
			"atau program yang mengambil port itu saat MySQL mati.",
		Advice: refusedAdvice,
	},
	StatusQuarantined: {
		Text: "Server ini master lama dari sebuah promote. Panel mengunci MySQL-nya (hanya-baca) agar aplikasi yang " +
			"belum dialihkan tidak menulis ke sana.",
		Advice: `Tekan "Periksa data tertinggal" untuk melihat transaksi yang belum sampai ke master baru, lalu ` +
			`"Bangun ulang sebagai replika" atau hapus server ini dari panel; kedua tombol itu baru aktif setelah ` +
			`"Sudah saya alihkan" di layar pengalihan aplikasi`,
		Primary: "rebuild",
	},
	StatusNeedsRepoint: {
		Text: "Setelah promote, replika ini masih mengikuti master lama. Panel mengarahkannya ke master baru sendiri " +
			"begitu agent-nya tersambung.",
		Advice:  `Tekan "Arahkan sekarang" untuk mengarahkannya ke master baru tanpa menunggu`,
		Primary: "repoint",
	},
	StatusNeedsRebuild: {
		Text: "Replika ini punya transaksi yang tidak ada di master baru, jadi tidak bisa sekadar diarahkan ulang. " +
			"Panel tidak membangunnya ulang sendiri.",
		Advice:  `Tekan "Resync ulang" untuk membangunnya ulang dari master baru`,
		Primary: "resync",
	},
}

// expQuarantinePending reads an old master whose quarantine is not
// delivered yet: nothing protects it, unlike a quarantined one.
var expQuarantinePending = Explanation{
	// P809.
	Text: "Server ini master lama dari sebuah promote, tetapi panel belum bisa mengarantinanya karena agent-nya belum " +
		"terjangkau atau menolak karantina. MySQL-nya belum dikunci: bila hidup, aplikasi yang belum dialihkan bisa " +
		"menulis ke sana.",
	Advice: "Jangan hidupkan MySQL server ini selama agent-nya tidak tersambung, dan pastikan tidak ada aplikasi yang " +
		"menulis ke server ini. Panel mengirim karantina begitu agent tersambung dan mencobanya lagi berkala; bila agent menolak, " +
		"ikuti Pesan dari agent di kotak Master lama. " +
		// P856.
		"Bila kelak master baru rusak dan server ini yang akan dipakai lagi, jalankan dulu di server ini: sudo " +
		"dbpanel agent set-role master; tanpa itu panel menguncinya begitu master baru kembali",
}

// ExplainStatus reads a status code that needs explaining by itself (the
// statuses a promotion leaves); false for any other code.
// quarantinePending (View.QuarantinePending) picks the explanation of an
// old master not yet quarantined.
func ExplainStatus(code string, quarantinePending bool) (Explanation, bool) {
	if code == StatusQuarantined && quarantinePending {
		return expQuarantinePending, true
	}
	e, ok := statusExplanations[code]
	return e, ok
}

// Explain translates the replica's last errors into plain language. The
// SQL thread's errno is looked up first, then the IO thread's.
func Explain(sqlErrno, ioErrno int) Explanation {
	for _, no := range []int{sqlErrno, ioErrno} {
		if e, ok := explanations[no]; ok && no != 0 {
			return e
		}
	}
	return Explanation{Text: unknownCause}
}
