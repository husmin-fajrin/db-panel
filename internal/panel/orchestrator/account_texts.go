package orchestrator

// The operator texts of the per-replica accounts (accounts.go) and of the
// jobs that use them. Each is quoted in README.md and in
// web/templates/panduan.html.
const (
	// textAccountLogin is P534: the replica's name, the master's, the
	// address the master sees and the one the replica connects from.
	textAccountLogin = "Replika %s belum bisa masuk ke master %s dengan akun barunya. Master melihat replika ini dari alamat %s, " +
		"sedangkan replika menyambung dari alamat %s. Belum ada data yang dihapus. Bila ada NAT atau proxy di antara keduanya, " +
		"pastikan replika selalu keluar dari satu alamat yang tetap, lalu tekan Ulangi."
	// textSourceUnreachable is P535: the replica's name, the master's,
	// its host:port and the cause.
	textSourceUnreachable = "Server %s tidak bisa menghubungi MySQL master %s di %s. Sebab: %s. Belum ada yang diubah. " +
		"Periksa jaringan dan firewall ke alamat itu, lalu tekan Ulangi."
	// textNotTheMaster is the cause of P535 when another server answers.
	textNotTheMaster = "server MySQL di alamat itu bukan master ini"
	// textAccountAddressUnsure is P536.
	textAccountAddressUnsure = "Alamat IP replika %s menurut master tidak bisa dipastikan (master melihat: %s; replika menyambung " +
		"dari: %s). Belum ada yang diubah. Pastikan replika menyambung ke master lewat alamat IP yang tetap dan bukan lewat " +
		"127.0.0.1, lalu tekan Ulangi."
	// textAccountHeld is P538.
	textAccountHeld = "Akun replikasi belum bisa dibuat di master %s: MySQL menahan perubahan akun, biasanya karena cadangan " +
		"sedang berjalan. Belum ada data yang dihapus. Tunggu cadangan selesai, lalu tekan Ulangi."
	// textAccountOldAgent is P556.
	textAccountOldAgent = "Agent di %s versi lama dan belum mengenal akun per replika. Belum ada data yang diubah. Klik Pasang " +
		"ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi."
	// textSessionsRemain is why a drop stays owed while the account's
	// connections live on (no id in the design).
	textSessionsRemain = "%d sambungan akun itu belum terputus"

	// textNoMySQLCA is P590 (not in the design): the master's name.
	textNoMySQLCA = "Sertifikat CA MySQL panel tidak bisa dibaca, jadi panel tidak menyambung ke master %s. Belum ada yang " +
		"diubah. Mulai ulang panel: sudo systemctl restart dbpanel-panel; lalu tekan Ulangi."
	// textNoMySQLCAShort is the bare cause of P590.
	textNoMySQLCAShort = "sertifikat CA MySQL panel tidak bisa dibaca"
	// textLoginTestLog is P591, a job log line: the agent's words.
	textLoginTestLog = "Uji masuk dengan akun baru gagal. %s"
	// textAccountRenamed is P592, a job log line: the account's name.
	textAccountRenamed = "Akun %s sudah ada di master dalam bentuk lain; panel memakai nama akun baru."
	// textEnsureFailed is P593, the stored error of an account the debt
	// pass could not put on the master: the cause.
	textEnsureFailed = "Akun belum bisa dipasang di master: "
	// textAccountMarked is P594: the account's name.
	textAccountMarked = "akun %s sudah ditandai untuk dihapus, jadi tidak dipasang"
	// textAccountLoginShort is P595, the bare cause of P534.
	textAccountLoginShort = "master menolak akun baru replika ini (master melihat alamat %s, replika menyambung dari %s)"
	// textAccountAddressShort is P596, the bare cause of P536.
	textAccountAddressShort = "alamat IP replika menurut master tidak bisa dipastikan (master melihat: %s; replika menyambung dari: %s)"
	// textAccountHeldShort is P597, the bare cause of P538.
	textAccountHeldShort = "MySQL di master menahan perubahan akun, biasanya karena cadangan sedang berjalan"
	// textAccountOldAgentShort is P598, the bare cause of P556.
	textAccountOldAgentShort = "agent di %s versi lama dan belum mengenal akun per replika; klik Pasang ulang agent di halaman server itu"
	// textMasterUnknown is P599: the source's host:port, the master's name,
	// the cause and the master's name.
	textMasterUnknown = "Panel belum bisa memastikan bahwa server MySQL di %s adalah master %s, karena server_uuid master itu " +
		"belum diketahui panel. Sebab: %s. Pastikan agent di %s tersambung dan MySQL di sana menjawab, lalu tekan Ulangi."
	// textDropUnsettled is P600, why a drop that was answered stays owed.
	textDropUnsettled = "perintah membuat akun ini belum dijawab agent master dan mungkin masih berjalan; panel mengirim " +
		"penghapusannya lagi sesudah batas waktu perintah itu lewat"
	// textNewNotProven is P601: the account's name, the master's, the
	// replica's and the cause.
	textNewNotProven = "Akun %s sudah dibuat di master %s, tetapi uji masuk dari replika %s tidak selesai. Sebab: %s. Belum " +
		"ada data yang dihapus. Akun itu ditandai untuk dihapus dan panel menghapusnya sendiri. Periksa sebabnya, lalu tekan " +
		"Ulangi."
	// textNotProven is P602, the same for an account that stays.
	textNotProven = "Akun %s ada di master %s, tetapi uji masuk dari replika %s tidak selesai. Sebab: %s. Belum ada data yang " +
		"dihapus. Periksa sebabnya, lalu tekan Ulangi."
	// textOddMasterUUID is P603, a cause of P599.
	textOddMasterUUID = "agent master tidak menyebut server_uuid yang wajar"
	// textNoLoginCause is P604, a cause of P601 and P602: MySQL's error
	// number.
	textNoLoginCause = "agent tidak menyebut sebabnya (kode MySQL %d)"
	// textAccountNotMarked is P605: the account's name.
	textAccountNotMarked = "akun %s tidak ditandai untuk dihapus, jadi tidak dihapus"
	// textMasterQuarantined is P606: the master's name, twice.
	textMasterQuarantined = "server master %s dikarantina, jadi akun di sana tidak disentuh; tindakan untuk server itu ada " +
		"di halaman server %s"
	// textCreateUnknown is P607, the outcome of the audit row of an account
	// that may exist.
	textCreateUnknown = "hasil tidak diketahui: perintah membuat akun ini belum dijawab atau jawabannya gagal dicatat"
	// textCancelWaiting is P608, a job log line: the master's name, the
	// account's and the minutes at most.
	textCancelWaiting = "Pekerjaan dibatalkan, tetapi panel masih menunggu jawaban agent master %s tentang akun %s. " +
		"Tunggu paling lama %d menit."
	// textMasterUnreadable is P609: the master's name.
	textMasterUnreadable = "catatan server master %s tidak bisa dibaca panel, jadi akun di sana tidak disentuh. Bila ini " +
		"tetap muncul, mulai ulang panel: sudo systemctl restart dbpanel-panel"

	// textReplicaCertFailed is P531: the replica's name and the cause.
	// P532 follows it for client-certificate accounts.
	textReplicaCertFailed = "Sertifikat MySQL tidak bisa dipasang di replika %s. Replikasi belum disambungkan. Sebab: %s. " +
		"Perbaiki sebabnya, lalu tekan Ulangi; data yang sudah tersalin tidak disalin ulang."
	// textLinkUnproven is P533: the replica's name, the master's, what the
	// replica reports and the master's name.
	textLinkUnproven = "Replikasi di %s dihentikan: sambungan ke master %s belum terbukti memakai sertifikat yang benar " +
		"dalam 1 menit. Pesan MySQL: %s. Pastikan jam kedua server benar, lalu buka halaman server %s dan jalankan Pasang " +
		"sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi."
	// textReplicaNoMasterCert is P559: the master's name, twice.
	textReplicaNoMasterCert = "Master %s belum punya sertifikat MySQL dari panel, jadi replika tidak bisa dibuat. Belum ada " +
		"data yang diubah. Buka halaman server %s, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi."
	// textAddNoMasterCert is P571: the master's name, the replica's and the
	// master's.
	textAddNoMasterCert = "Master %s belum punya sertifikat MySQL dari panel, jadi database tidak bisa ditambahkan ke " +
		"replika %s. Belum ada data yang diubah. Buka halaman server %s, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi."
	// textAccountAfterChange is P572: the replica's name, the master's and
	// the short cause.
	textAccountAfterChange = "Pekerjaan di %s berhenti karena akun replikasi atau alamatnya belum bisa dipakai di master %s. " +
		"Sebab: %s. Perbaiki sebabnya, lalu tekan Ulangi."
	// textCopyAccountMade is P632, a job log line: "dump" or "salin" (the
	// CLONE's account), the account's name and its host.
	textCopyAccountMade = "Akun %s sementara %s@%s dibuat di master; dihapus lagi setelah salinan selesai."
	// textLinkStillRuns is P633, P533 when replication could not be
	// stopped: the replica's name, the master's, why the stop failed, what
	// the replica reports and the master's name.
	textLinkStillRuns = "Sambungan di %s ke master %s belum terbukti memakai sertifikat yang benar dalam 1 menit, dan " +
		"perintah menghentikan replikasi gagal (%s), jadi replikasi mungkin masih berjalan. Pesan MySQL: %s. Pastikan jam " +
		"kedua server benar, lalu buka halaman server %s dan jalankan Pasang sertifikat MySQL bila masa berlakunya habis " +
		"atau alamatnya salah. Sesudah itu tekan Ulangi."
	// textNoCertCause is P634, the cause of P572 when the certificate record
	// is gone after databases were dropped.
	textNoCertCause = "master belum punya sertifikat MySQL dari panel; jalankan Pasang sertifikat MySQL di halaman server master"
	// textAccountReady is P635, the step message of "Buat akun replikasi":
	// the account's name and host.
	textAccountReady = "akun %s untuk alamat %s siap; uji masuk berhasil"
	// textOldJobCreate is P636, after the step counts of a Buat replika
	// job an older panel stored.
	textOldJobCreate = "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Mulai lagi Buat replika untuk " +
		"server ini di halaman master; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman " +
		"server itu dulu."
	// textOldJobResync is P637, the same for Resync ulang and for a rebuild
	// that had already ended the old master's quarantine.
	textOldJobResync = "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Tekan Resync ulang di halaman " +
		"replika server ini; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman server itu dulu."
	// textOldJobRebuild is P638, the same for a rebuild of an old master
	// that is still quarantined.
	textOldJobRebuild = "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Mulai lagi Bangun ulang " +
		"sebagai replika di halaman server ini; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di " +
		"halaman server itu dulu."
	// textOldJobAdd is P639, the same for Tambah database.
	textOldJobAdd = "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Buka halaman database replika ini " +
		"dan tambahkan lagi database yang belum tercantum."
	// textOldJobRemove is P640, the same for Lepas database.
	textOldJobRemove = "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Buka halaman database replika " +
		"ini dan ulangi Lepas database untuk database yang masih tercantum."
	// textMasterReadOnly is P645: the master's name, twice. MySQL refused
	// to make an account there because it is read-only. It names no button
	// of the promote job's page: which one that page offers depends on the
	// job. Root's command keeps the condition of textRootUnlockIf.
	textMasterReadOnly = "Akun untuk replika belum bisa dibuat di master %s: MySQL di sana sedang hanya-baca (dikunci, " +
		"misalnya oleh promote terencana), jadi menolak perubahan akun. Belum ada data yang diubah. Buat dulu master itu bisa " +
		"ditulis lagi: bila ada promote yang belum selesai, buka halaman pekerjaannya dan ikuti pilihan yang ditampilkan di " +
		"sana; bila tidak ada, tekan tombol Buka kunci master di halaman master %s. Bila tombol itu menolak atau tidak ada, " +
		"administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan " +
		"tidak ada server lain yang sudah atau akan menjadi master: bila ada kandidat promote, MySQL-nya terbaca baca-saja " +
		"di server kandidat itu sendiri, atau host-nya mati. Sesudah itu tekan Ulangi; bila Ulangi ditolak, mulai lagi " +
		"pekerjaannya."
	// textMasterReadOnlyShort is P646, the bare cause of P645: the
	// master's name.
	textMasterReadOnlyShort = "MySQL di master %s sedang hanya-baca sehingga akun tidak bisa dibuat di sana; buat dulu " +
		"master itu bisa ditulis lewat halaman master itu atau halaman pekerjaan promote-nya; bila panel menolak, " +
		"administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan " +
		"tidak ada server lain yang sudah atau akan menjadi master (MySQL di kandidat promote terbaca baca-saja di " +
		"servernya sendiri, atau host-nya mati)"
	// textRepointAccount is P552: the replica's name, the master's and the
	// short cause.
	textRepointAccount = "Replika %s belum mengikuti master baru %s: akun replikasinya belum bisa dipakai (%s). Master " +
		"baru sudah berjalan. Buka halaman replika itu dan tekan Arahkan sekarang."
	// textRepointFailedState is P644: the replica's name and the agent's words.
	textRepointFailedState = "Replika %s tidak bisa diarahkan ulang dan ditandai Gagal. %s"
	// textPeerNoCert is P642 (the server's name, twice): no login is handed out
	// to reach a server whose certificate cannot be checked.
	textPeerNoCert = "Server %s belum punya sertifikat MySQL dari panel, jadi panel tidak memberi login replikasi untuk " +
		"menyambung ke sana tanpa pemeriksaan sertifikat. Buka halaman server %s dan jalankan Pasang sertifikat MySQL."
	// textAddressKept is P557, a log line: the address the panel holds and
	// the server's name.
	textAddressKept = "Alamat %s yang tercatat di panel untuk server %s tidak diubah karena berupa nama atau berbeda dari " +
		"alamat yang dilihat master. Pastikan alamat itu masih menuju server ini; bila tidak, klik Pasang ulang agent " +
		"supaya panel membaca alamatnya lagi, lalu jalankan Pasang sertifikat MySQL di halaman server itu."
	// textRepointOldAgent is P641, the short cause of P552 when the
	// replica's agent does not know a command of the repoint.
	textRepointOldAgent = "agent di replika itu versi lama; klik Pasang ulang agent di halaman server itu"
	// textAddressNotRestored is P643, a log line: the server's name, the
	// new address and why the old one was not put back.
	textAddressNotRestored = "Alamat server %s di panel sudah diganti ke %s, tetapi sertifikat MySQL-nya gagal dipasang dan " +
		"alamat lama tidak bisa dikembalikan (%s). Percobaan berikutnya memasang sertifikatnya lagi."
	// textAccountRefused is P568: MySQL's error number.
	textAccountRefused = "Master menolak akun replikasi replika ini (error %d), jadi ia tidak lagi menerima perubahan. " +
		"Buka halaman replika ini dan tekan Perbaiki sambungan replikasi sebelum promote terencana."
	// textRepointMasterOffline is P647, the short cause of P552 when the new
	// master's agent is not connected: the master's name.
	textRepointMasterOffline = "agent di master %s tidak tersambung; panel mencobanya lagi saat agent itu tersambung"
	// textRepointSuperseding is P648 (the replica's name, the promote job's
	// id, the master's name): "Arahkan sekarang" while that promote may
	// still replace the master the topology names.
	textRepointSuperseding = "Replika %s belum diarahkan: promote %s belum selesai dan master topologi ini masih %s, " +
		"master lama yang sedang digantikannya, jadi tidak ada yang dikirim ke master itu maupun ke replika ini. " +
		"Selesaikan dulu promote itu di halaman pekerjaannya (\"Ulangi dari tahap ini\", lalu ikuti pilihan yang " +
		"ditampilkan halaman itu). Bila sesudahnya replika ini masih perlu diarahkan ulang, tekan \"Arahkan sekarang\" lagi."
	// textRepointPromoteUnread is P649 (the replica's name).
	textRepointPromoteUnread = "Replika %s belum diarahkan: panel tidak bisa membaca catatan promote topologi ini, " +
		"jadi belum pasti master yang tercatat masih boleh diikuti; tidak ada yang dikirim. Tekan \"Arahkan sekarang\" " +
		"lagi; bila tetap begitu, penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel."
	// textRepointHeld is P650 (the replica's name, then the master's): a
	// held replica whose pin is the new master already and whose own report
	// shows no channel to it. It names the replica: it is also a line of the
	// promote job's log, on another server's page. No quotes:
	// replicas.last_error censors what is quoted.
	textRepointHeld = "Server %[1]s ditahan sesudah promote yang dibatalkan dan tidak punya kanal replikasi ke master %[2]s, " +
		"jadi tidak bisa diarahkan ulang. Salin ulang isinya dengan Resync ulang di halaman replika server itu, selagi " +
		"master tersambung. Bila Resync ulang ditolak agent dengan pesan yang menyuruh menjalankan sudo dbpanel agent " +
		"set-role quarantined, jalankan perintah itu di server %[1]s, lalu tekan Resync ulang lagi dan setujui " +
		"di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel."
	// textAttachSuperseding is P651 (the action, the promote job's id, the
	// master's name): Buat replika, Resync ulang, Tambah database or Start
	// replika of a held replica while that promote may still replace the
	// master.
	textAttachSuperseding = "%s tidak dijalankan: promote %s belum selesai dan master topologi ini masih %s, master lama " +
		"yang sedang digantikannya, jadi tidak ada replika yang boleh disambungkan ke master itu. Belum ada yang diubah. " +
		"Selesaikan dulu promote itu di halaman pekerjaannya (\"Ulangi dari tahap ini\", lalu ikuti pilihan yang " +
		"ditampilkan halaman itu), lalu coba lagi."
	// textAttachPromoteUnread is P652 (the action).
	textAttachPromoteUnread = "%s tidak dijalankan: panel tidak bisa membaca catatan promote topologi ini, jadi belum " +
		"pasti master yang tercatat masih boleh diikuti. Belum ada yang diubah. Coba lagi; bila tetap begitu, penyebabnya " +
		"tercatat di log layanan panel dan perlu ditangani administrator panel."

	// The texts of "Perbaiki sambungan replikasi" (repair_link.go).
	// textRepairAddressChanged is P539: the replica's name, the address its
	// account is for and the one its agent connects from now.
	textRepairAddressChanged = "Replikasi berhenti karena alamat %s berubah dari %s ke %s. Master hanya menerima replika " +
		"ini dari alamat lamanya. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang."
	// textRepairRefused is P540: the master's name.
	textRepairRefused = "Replikasi berhenti karena master %s menolak akun replika ini. Penyebab yang paling umum adalah " +
		"alamat IP replika berubah. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang."
	// textRepairDialog is P541: the replica's name, the master's and
	// textRepairDropsOld or textRepairKeepsOld.
	textRepairDialog = "Panel akan membuat akun replikasi baru untuk %s di master %s, memasangnya di replika, %s. " +
		"Data tidak dihapus dan aplikasi di master tidak terganggu."
	textRepairDropsOld = "lalu menghapus akun lamanya"
	textRepairKeepsOld = "akun lamanya tetap ada di master dan disebut di halaman master"
	// textRepairDropsRecorded is P706 (not in the spec): the part of P541
	// while the replica uses an account the panel does not record.
	textRepairDropsRecorded = "lalu menghapus akun lama yang tercatat di panel; akun yang tidak tercatat tetap ada di " +
		"master dan disebut di halaman master"
	// textRepaired is P542: the replica's name.
	textRepaired = "Sambungan replikasi %s sudah diperbaiki. Replika mengejar perubahan yang tertinggal."
	// textRepairMasterOffline is P543: the replica's name and the master's.
	textRepairMasterOffline = "Sambungan replikasi %s belum bisa diperbaiki karena agent master %s tidak tersambung ke " +
		"panel. Belum ada yang diubah. Nyalakan kembali agent atau server master, lalu tekan Perbaiki sambungan " +
		"replikasi lagi. Bila master itu tidak bisa dipulihkan, gunakan Promote."
	// textRepairOldAddress is P555, a job log line: the old address, twice.
	textRepairOldAddress = "Alamat lama %s masih ada di daftar replika agent master. Ini tidak mengganggu selama alamat " +
		"itu tidak dipakai server MySQL lain. Bila nanti dipakai server lain dan promote ditolak karena alamat itu, " +
		"jalankan di master: sudo dbpanel agent forget-replica %s"
	// textRepairSQLStopped is P564: the replica's name.
	textRepairSQLStopped = "Sambungan replikasi %s sudah diperbaiki, tetapi perubahan belum diterapkan karena thread SQL " +
		"berhenti. Lihat sebabnya di halaman replika itu."
	// textRepairUnavailable is P570.
	textRepairUnavailable = "Perbaiki sambungan replikasi tidak tersedia untuk keadaan replika ini sekarang. Belum ada " +
		"yang diubah. Muat ulang halaman replika ini untuk melihat keadaan terbarunya."
	// textRepairCertFailed is P573: the replica's name and the cause. P532
	// follows it for client-certificate accounts.
	textRepairCertFailed = "Sertifikat MySQL tidak bisa dipasang di replika %s, jadi sambungan replikasinya belum " +
		"diperbaiki. Sebab: %s. Data dan akun replikanya tidak diubah. Perbaiki sebabnya, lalu tekan Ulangi."
	// textRepairUnproven is P574: the replica's name, the master's and what
	// the replica reports.
	textRepairUnproven = "Akun baru sudah dipasang di replika %s, tetapi sambungannya ke master %s belum terbukti dalam " +
		"1 menit. Pesan MySQL: %s. Akun lama, bila ada, belum dihapus. Perbaiki sebabnya, lalu tekan Ulangi. Bila " +
		"pesan itu menyebut error 1236, buka halaman replika itu dan jalankan Resync ulang."
	// textRepairApplierError is P669 (not in the spec): the replica's name
	// and the applier's error as the agent reports it.
	textRepairApplierError = "Perbaikan sambungan replikasi %s dihentikan karena thread SQL berhenti karena error: %s. " +
		"Akun replikanya tidak diganti pada percobaan ini, karena mengganti akun sekarang bisa membuang transaksi yang " +
		"belum diterapkan. Buka halaman replika itu dan jalankan Resync ulang."
	// textRepairMasterOfflineShort is P670 (not in the spec), the cause of
	// P572 when an earlier attempt changed something: the master's name.
	textRepairMasterOfflineShort = "agent di master %s tidak tersambung ke panel"
	// textRepairSourceShort is P671 (not in the spec), the cause of P572 when
	// the replica no longer follows the master it did.
	textRepairSourceShort = "replika ini tidak lagi mengikuti master itu, atau sedang ditahan"
	// textRepairSameAddress is P672 (not in the spec), a step message.
	textRepairSameAddress = "alamat replika tidak berubah"
	// textRepairSeen is P673 (not in the spec), a step message: the address.
	textRepairSeen = "master melihat replika ini dari alamat %s"
	// textRepairAddressDone is P674 (not in the spec), a step message: the
	// old address and the new one.
	textRepairAddressDone = "alamat replika berubah dari %s ke %s"
	// textRepairSwapped is P675 (not in the spec), a step message: the
	// account's name.
	textRepairSwapped = "akun %s sudah dipasang di replika"
	// textRepairStarted is P676 (not in the spec), a job log line.
	textRepairStarted = "Replikasi yang dihentikan dijalankan lagi sebelum akunnya diganti, supaya transaksi yang sudah " +
		"diterima tidak terbuang."
	// textRepairStartFailed is P677 (not in the spec), a job log line: the
	// cause.
	textRepairStartFailed = "Menjalankan replikasi belum berhasil: %s"
	// textRepairKeptBoth is P678 (not in the spec), a job log line after a
	// failure once the account change may have been sent: the master's name
	// and the replica's.
	textRepairKeptBoth = "Akun replikasi yang baru tetap ada di master %s dan akun lama, bila ada, belum dihapus, " +
		"karena sambungan replikasi %s belum terbukti."
	// textRepairApplierNotRunning is P681 (not in the spec): the replica's
	// name.
	textRepairApplierNotRunning = "Perbaikan sambungan replikasi %s dihentikan: Start replika sudah dikirim, tetapi " +
		"thread SQL belum berjalan dan MySQL tidak menyebut sebabnya. Akun replikanya tidak diganti pada percobaan ini. " +
		"Buka halaman replika itu untuk melihat keadaannya, lalu tekan Ulangi di pekerjaan perbaikan ini; bila tetap " +
		"begitu, jalankan Resync ulang."
	// textAccountRefusedNoButton is P682 (not in the spec): P568 while the
	// repair is not offered; MySQL's error number.
	textAccountRefusedNoButton = "Master menolak akun replikasi replika ini (error %d), jadi ia tidak lagi menerima " +
		"perubahan. Buka halaman replika ini dan perbaiki sambungan replikasinya sebelum promote terencana."

	// The notes of the master page (MasterAccountNotes).
	// textAccountsStillThere is P546: the account and the last cause.
	textAccountsStillThere = "Akun replika yang sudah dilepas masih ada di master ini: %s. Panel terus mencoba " +
		"menghapusnya. Sebab terakhir: %s."
	// textDropMasterAway is the cause P546 gives for an empty one while the
	// master is away (part of P546, no id of its own).
	textDropMasterAway = "agent master belum tersambung"
	// textDropNoCause is P705 (not in the spec), the same while the master's
	// agent is connected.
	textDropNoCause = "belum ada sebab kegagalan yang tercatat"
	// textUnknownAccounts is P549: the accounts, their sessions, and the
	// accounts again. Its Buat replika sentence is not in the spec: a
	// restored panel may not register the server at all.
	textUnknownAccounts = "Ada akun replikasi yang tidak dikenal panel di master ini: %s (%s sambungan aktif). Bila " +
		"panel baru dipulihkan dari cadangan, buka halaman replika itu dan tekan Perbaiki sambungan replikasi. Bila " +
		"server yang memakainya bukan replika di panel, daftarkan lagi lewat Buat replika di halaman master ini (server " +
		"yang belum ada di panel ditambahkan dulu lewat Tambah server): database di server itu dibuang sesudah Anda " +
		"menyetujuinya, lalu dari master disalin hanya database yang Anda pilih untuk replika itu, jadi disknya harus " +
		"punya ruang kosong untuk salinan baru. Bila " +
		"tidak ada server yang memakainya, hapus sebagai root MySQL di master: DROP USER %s;"
)
