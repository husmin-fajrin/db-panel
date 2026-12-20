package agent

// Operator texts of root's unlock-master on a candidate lock (spec section 9),
// character for character. Generated from the spec text, then kept by hand.
const (
	textP404          = "Kandidat promote dengan server_uuid %s mungkin sudah membuka tulis (%s). Bila server itu sudah bisa ditulis, jangan buka server ini: Anda akan punya dua master yang menerima tulisan. Alamat yang disebut panel (%s) belum tentu benar. Server yang pernah dicatat agent server ini sebagai replikanya: %s. Masuklah sendiri (bukan lewat alamat dari panel) ke setiap server yang mungkin menjadi kandidat dan periksa hostname. Di setiap server dengan server_uuid %s, hentikan dulu agentnya (sudo systemctl stop dbpanel-agent), lalu jalankan: SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan buka server ini bila ada server dengan server_uuid itu yang menjawab 0 di salah satu angka. Satu server yang menjawab 1 1 belum membuktikan apa pun. Server yang tidak bisa Anda masuki: jawab ya hanya bila Anda bisa memastikan (lewat konsol atau penyedia mesinnya) bahwa server itu mati atau agentnya berhenti. Sesudah ya, perintah ini mengganti tanda kunci lebih dulu dan menunggu tanda klaim bebas; bila salah satu tidak bisa, ia berhenti, atau (tanpa --ya) menawarkan jalan terakhir dengan pertanyaannya sendiri."
	textP404Claimed   = "diklaim sambungan %s pada %s"
	textP404ClaimHeld = "klaim dipegang sambungan id %s dari %s"
	textP404LeaseLost = "sesi sewa terputus"
	textP404Restart   = "agent menyala ulang"
	textP404OldAgent  = "kunci dipasang agent versi lama"
	// textP404Unreadable is P404's cause when the lock file cannot be read (R268):
	// the argument is the read's error.
	textP404Unreadable = "berkas kunci promote tidak bisa dibaca (%v), jadi tidak diketahui apakah kunci ini sudah diklaim kandidat"
	// textP461 is P461 (R268): the lock file cannot be read and the marker names
	// no candidate, so no P404 can be written. The argument is the read's error.
	textP461 = "Berkas kunci promote di server ini tidak bisa dibaca (%v), jadi agent tidak tahu kandidat mana yang mungkin sudah membuka tulis. " +
		"Jangan buka server ini bila ada replika lamanya yang sekarang bisa ditulis: Anda akan punya dua master yang menerima tulisan. " +
		"Masuklah sendiri ke setiap replika lama, hentikan agentnya (sudo systemctl stop dbpanel-agent), lalu jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; " +
		"Jangan buka server ini bila salah satunya menjawab 0."
	textP413        = "tanda kunci promote di MySQL server ini tidak bisa diganti (%v), jadi server ini tidak dibuka: kandidat yang membaca tanda lama masih bisa membuka tulis. Perbaiki sebabnya, lalu jalankan perintah ini lagi. Bila sebabnya tidak bisa diperbaiki (misalnya sambungan lain terus memegang kunci backup), jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"
	textP413Backup  = "Yang menahan: kunci backup dipegang sambungan id %s (%s); kunci baca-saja server ini tidak diturunkan. Tunggu sampai sambungan itu selesai (misalnya cadangan) lalu jalankan perintah ini lagi, atau putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini)."
	textP413Timeout = "Sambungan lain sedang memakai tabel akun MySQL; jalankan perintah ini lagi. Bila ini berulang, lihat sambungan yang lama berjalan (SHOW PROCESSLIST; sebagai root MySQL di server ini)."
	textP413Odd     = "Hapus hak itu sebagai root MySQL: REVOKE ALL ON `%s`.* FROM 'dbpanel_repl'@'%%';"
	textP414        = "server ini tidak dibuka: tanda klaim promote di MySQL server ini dipegang sambungan id %s dari %s. Itu bisa kandidat yang sedang membuka tulis. Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal dalam beberapa detik; jalankan perintah ini lagi. Bila tanda tetap dipegang: putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini) hanya bila host %s bukan server dengan server_uuid %s, atau bila agent di server itu sudah dihentikan (sudo systemctl stop dbpanel-agent) atau server itu dipastikan mati; lalu jalankan perintah ini lagi. Bila sambungan itu muncul lagi sesudah diputus, jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir \"buka paksa\" dengan syaratnya"
	textP417        = "JALAN TERAKHIR: buka paksa. Server ini bisa dibuka tanpa mengganti tanda kunci promote dan tanpa menunggu tanda klaim bebas. Yang menahan sekarang: %s. Sebelum mengetik apa pun: 1. Di SETIAP server yang mungkin membawa server_uuid %s, hentikan agentnya (sudo systemctl stop dbpanel-agent), atau pastikan server itu mati. 2. Di setiap server itu yang masih menyala, jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; dan pastikan yang ber-server_uuid %s menjawab 1 1. 3. Baru sesudah itu ketik buka paksa. Bila Anda melewati langkah 1, server kandidat yang masih berjalan bisa membuka tulis bersamaan dengan server ini, dan Anda akan punya dua master yang datanya bercabang. Saat membuka, perintah ini memegang tanda klaim sendiri, dan berhenti bila tanda itu kini dipegang sambungan lain dari yang tertulis di atas. Sesudah dibuka: agent server ini terus mencoba mengganti tanda kunci lama setiap 30 detik sampai berhasil; selama itu server ini tidak bisa dikunci lagi, dan kandidat yang agentnya menyala lagi menolak membuka karena server ini bisa ditulis. Ketik buka paksa untuk melanjutkan, atau tekan Enter untuk berhenti:"
	textP417Claim   = "tanda klaim dipegang sambungan id %s (%s)"
	textP417Nobody  = "tanda kunci tidak bisa diganti (%v); kunci backup dipegang sambungan id %s (%s)"
	textP423        = "kunci promote tidak dibuka: berkas kunci di server ini tidak bisa ditulis (%v), jadi tidak ada yang diubah dan master ini tetap terkunci. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini"
	textP424        = "kunci promote dibuka lalu dipasang lagi: berkas kunci di server ini tidak bisa diubah atau dihapus (%v), jadi pembukaan tidak bisa dicatat dengan aman. Master ini terkunci seperti sebelumnya. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini"
)
