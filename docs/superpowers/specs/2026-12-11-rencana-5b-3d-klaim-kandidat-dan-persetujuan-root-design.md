# Rencana 5b-3 bagian D: Klaim Kandidat di Master Lama dan Langkah Root untuk Bekas Replika (AG2-1, AG2-2)

- Tanggal: 2026-12-11
- Status: rancangan **revisi 16** (pertanyaan pemilik dijawab, pertanyaan
  penyusun rencana diselesaikan), sesudah pemeriksaan keamanan dan
  pembangun dan pemeriksaan ulang (peta perubahan di bagian 18). Belum ada
  kode yang ditulis.
- Asal: temuan Tinggi AG2-1 dan AG2-2 audit keamanan 2026-12-11 (area agent),
  verifikasi independennya, penilaian A1 di audit yang sama, temuan Rendah
  AG2-4, AG2-5, AG2-6 dan PC2-1, dan R-190/SEC-286 (bentuk operator jujur
  AG2-1). Pemilik memutuskan keduanya diperbaiki sebelum tanda rilis, dengan
  arah perbaikan dan harganya seperti di bagian "Yang perlu diketahui
  pemilik".
- Dibangun di atas: kepala `356006c`. Menambah, tidak mengganti, spek 5b-3c
  (`2026-12-10-rencana-5b-3c-tanda-kunci-promote-design.md`) dan aturan
  R191 sampai R214 di bukunya. Satu kalimat model kunci berubah (bagian 6.9).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`, `W/` = `web/templates/`. Semua "hari ini"
  dibaca penulis dari kode di `356006c`; tidak ada test atau mysqld yang
  dijalankan.

## Yang perlu diketahui pemilik sebelum menyetujui

1. Masalah pertama (AG2-1): panel yang dibobol bisa melepas replika, lalu menjadikannya master yang bisa ditulis, di samping master lama yang masih dipakai. Operator jujur bisa sampai ke keadaan yang sama lewat **Lepas replika** lalu **Siapkan master** dan **Buka kunci master**.
2. Perbaikannya: agent mengenali sendiri server bekas replika, dari catatan di disknya dan dari MySQL-nya. Server seperti itu hanya bisa dijadikan master sesudah satu perintah root yang sudah ada di server itu: `sudo dbpanel agent set-role master`. Tidak ada kode, kata sandi, atau perintah baru. Panel juga berhenti menawarkan **Siapkan master** di server itu sebelum perintah itu dijalankan, dan menyebut perintahnya.
3. Masalah kedua (AG2-2): saat promote terencana, master lama memastikan kandidat belum membuka tulis dengan membaca kandidat lewat alamat dan sandi dari panel. Panel yang dibobol, dengan satu komputer lain di jaringan database, bisa memalsukan kandidat itu, lalu master lama membuka dirinya lagi padahal kandidat asli sudah master.
4. Perbaikannya: selama terkunci, agent master lama memegang "kunci sewa" rahasia di MySQL-nya, dan hanya boleh membuka dirinya sendiri lewat sambungan yang memegang kunci itu tanpa putus. Kandidat meninggalkan "tanda klaim" di master lama, menunggu master lama melepas kunci sewanya, dan baru membuka tulis sesudah melihat kunci itu bebas. Pemalsu tidak bisa membuat kunci itu tampak bebas. Sesudah dilepas, master lama tidak pernah membuka dirinya sendiri lagi, dan promote itu bisa dituntaskan kapan pun, juga sesudah tenggat kunci, selama kandidat menerimanya. Pemeriksaannya di master lama sendiri, jadi memalsukan kandidat tidak lagi membuat master lama membuka sendiri. Pembatalan sesudah klaim tetap keputusan root. Perintahnya mengganti tanda kunci dulu dan menolak membuka selama kandidat masih memegang tanda klaim, dan teksnya menyuruh root menghentikan agent di server asli kandidat (menurut server_uuid-nya, bukan alamat dari panel) lalu memeriksanya. Ini juga menutup celah sisa perintah root `unlock-master` (A1).
5. Untuk operator di hari biasa: promote terencana, promote darurat, **Teruskan promote**, bangun ulang, dan **Buat replika** berjalan seperti sekarang. Tidak ada langkah root baru di promote.
6. Harganya, seperti yang sudah disetujui: (a) menjadikan bekas replika master butuh satu perintah root di server itu; (b) bila promote terencana batal **sesudah** kandidat mengklaim, master lama tetap terkunci. Panel lalu menulis dengan jelas dua jalan keluarnya: **Ulangi dari tahap ini** untuk menuntaskan promote itu, atau `sudo dbpanel agent unlock-master` di master lama untuk membatalkannya. Batal sebelum klaim, yang jauh lebih sering, tetap dibuka panel sendiri seperti sekarang, kecuali agent atau MySQL master lama menyala ulang selama kunci (pertanyaan 2). Bila orang lain dengan login MySQL di master lama sengaja menahan master itu terkunci, jalan keluarnya selalu ada: `unlock-master` tanpa `--ya` dengan jalan terakhir "buka paksa" (pertanyaan 4).
7. Revisi 3 menghapus harga "pengangkatan `super_read_only`" dari revisi sebelumnya: master lama yang terkunci tidak pernah dibuka sesaat pun selama promote terencana. Harga penggantinya: bila agent atau MySQL master lama menyala ulang selama kunci promote (paling lama 30 menit), master lama tidak lagi membuka dirinya sendiri; ia tetap baca-saja sampai operator menekan **Ulangi dari tahap ini** atau root menjalankan `unlock-master` (pertanyaan 2).
8. Empat temuan kecil ikut dibangun: daftar kunci terpakai yang penuh tidak lagi memblokir pembersihan (AG2-4), berkas pemasangan agent ditulis utuh atau tidak sama sekali (AG2-6), token pemasangan baru habis sesudah sertifikat jadi dengan catatan audit untuk setiap kegagalan (PC2-1), dan replika yang menolak login membuat master **tidak dikunci** untuk promote (AG2-5). Yang terakhir ini tidak meninggalkan master terkunci (pertanyaan 3).
9. Yang tetap tidak bisa dipertahankan, dan dicatat: jaringan yang dibobol, bersama panel yang dibobol, yang memutus master lama dari replika atau menyamar sebagai master lama di depan kandidat (berlaku untuk promote darurat dan terencana, sudah ada sebelum rencana ini; pertanyaan 1); panel yang dibobol yang juga root di server database; agent yang belum diperbarui.
10. Empat pertanyaan pemilik di bagian 17 sudah dijawab "ya" (2026-12-12).
11. Selama sebuah sesi memegang kunci backup MySQL di master (misalnya cadangan malam yang sedang menyalin), tanda kunci promote tidak bisa ditulis. Promote terencana ke master itu lalu ditolak dengan teks yang menyebut sesi cadangannya; tunggu cadangan selesai lalu tekan Promote lagi. Ini sama seperti hari ini. Yang baru: agent tidak pernah lagi menurunkan kunci baca-saja master yang terkunci selagi kunci backup terlihat, dan tidak pernah meninggalkan pernyataan yang masih mengantre di MySQL sesudah melaporkan gagal (6.10, diukur U-D9).

## 1. Maksud dan alasan

**AG2-1.** Di replika B yang dipin (`replica`, dengan pin sumber M), panel
mengirim `mysql.stopReplica` (tanpa penjaga apa pun), `mysql.resetReplica`
(peran replika tidak menolak apa pun; hanya `refuseOnSource`),
`mysql.releaseRole` (B menjadi `unassigned`, pin sumber tetap), boleh juga
`mysql.configure{role:master}` (klaim `unassigned` ke master), lalu
`mysql.setReadOnly{on:false}`. Tidak ada pemeriksaan pin, tanda, atau
langkah root yang menghentikannya (`A/pins.go` `refusedByRole`,
`roleRefuses[unassigned]` kosong; `A/configure.go` `setReadOnlyWith`;
`A/strict.go` `strictGate` hanya bekerja di peran `quarantined`). Operator
jujur sampai ke tempat yang sama lewat **Lepas replika** (pilihan **Lepas
dan hentikan replikasi**) lalu **Siapkan master**; panduan "Memakai bekas
replika sebagai server mandiri" bahkan menulis SQL pembukanya.

**AG2-2.** `lockForPromote` di M mencatat kandidat dari alamat yang dipilih
panel (`candidateConnected` menerima utas Binlog Dump apa pun dari host itu,
`readPeer` memakai sandi dari panel). Penjaga di tenggat dan
`unlockPromote` membuka M sesudah membaca "kandidat" di alamat itu: baca-saja,
tanpa transaksi sendiri, tanda buka-tulis bebas. Komputer F milik penyerang
yang menjawab dengan server_uuid B memenuhi semuanya, sementara B asli,
yang dipin ke M, membaca tanda kunci untuk dirinya dan membuka tulis. Dua
master menerima tulisan. Prasyaratnya: panel yang dibobol, satu komputer
yang bisa bertukar sambungan dengan port MySQL M, dan sandi `dbpanel_repl`
yang memang disimpan panel. Tidak butuh root di server database.

**A1.** CLI `unlock-master` tidak bisa membaca tanda buka-tulis kandidat
(tidak punya sandinya), jadi ada jendela milidetik antara pembacaan terakhir
kandidat dan pembukaannya. Pertanyaan P386 membiarkan root menjawab "ya"
tanpa batas waktu selagi tanda buka-kunci dipegang.

Kedua temuan Tinggi berakhir di anti-tujuan pertama semua rencana: dua
master menerima tulisan, dan data bercabang.

## 2. Tujuan, bukan-tujuan, anti-tujuan

**Garis kepercayaan.** Agent aman terhadap panel yang dibobol dan jaringan
yang dibobol: tidak ada urutan perintah dari panel (identitas mTLS panel,
sandi yang disimpan panel, komputer lain di jaringan database, tanpa root di
server database) yang membuat dua server berperan master atau bekas replika
menerima tulisan atas data yang sama. Batas yang tidak tercapai ditulis
terang di bagian 11.

**Tujuan**

1. Server yang bukti di disk atau di MySQL-nya menunjukkan bekas replika
   tidak pernah dipin master dan tidak pernah dibuka tulisnya oleh perintah
   panel. Satu-satunya jalan: `sudo dbpanel agent set-role master` di server
   itu (bagian 5).
2. Kandidat promote terencana membuka tulis pertama kali hanya sesudah agent
   master lama menyimpan di disknya bahwa kandidat mengklaim kunci itu, dan
   master lama yang sudah menyimpan klaim tidak pernah membuka dirinya
   sendiri (bagian 6).
3. Setiap jalan yang membuat `read_only` OFF di master lama yang memegang
   kunci kandidat memeriksa klaim di MySQL dan disk master lama itu sendiri,
   di bawah tanda buka-kunci dan flock berkas kunci (bagian 6.4).
4. Setiap keadaan baru punya jalan keluar yang bekerja dan disebut teksnya;
   tidak ada promote yang sah yang menjadi tidak bisa dituntaskan.
5. Alur harian tidak berubah dan promote tidak mendapat langkah root.

**Bukan-tujuan**

- Mengubah promote darurat (bagian 5.7 dan 11).
- AG-3 (antrean `promoteMu`): tetap risiko R6 5b-3c.
- AG2-12 (log perintah yang sah tanpa batas laju): Info, di luar (bagian 10).

**Anti-tujuan** (kalau ini terjadi, rencana gagal walau test lulus)

- Dua master menerima tulisan.
- Data hilang atau bercabang.
- Master tertinggal baca-saja tanpa tombol yang bekerja dan tanpa perintah
  root yang disebut.
- Promote setengah jalan yang tidak bisa dituntaskan.
- Teks operator yang salah di keadaan yang bisa dicapai, atau yang menyebut
  jalan keluar yang tidak ada atau tidak bekerja seperti diketik.
- Operator yang bingung: langkah baru yang tidak disebut di layar tempat ia
  dibutuhkan.

## 3. Fakta yang menentukan

- `dbpanel_repl` hanya memegang `REPLICATION SLAVE, BACKUP_ADMIN`. Tanpa hak
  apa pun sebuah sesi bisa `GET_LOCK` dan `IS_USED_LOCK` (aturan MySQL;
  diukur U-D1). Ia tidak punya PROCESS, jadi tidak bisa melihat siapa
  pemegang sebuah kunci bernama. Akun admin agent bisa
  (`information_schema.PROCESSLIST`).
- Panel tahu sandi `dbpanel_repl`. Apa pun yang bisa dibuat sesi tanpa hak
  (kunci bernama, sesi, utas dump) bisa dibuat panel. Yang tidak: hak akun
  (tanda 5b-3c), berkas di disk agent, dan tulisan di MySQL dengan
  `super_read_only` ON.
- Tanda 5b-3c ditulis sebagai `GRANT`; ditolak saat `super_read_only` ON,
  jadi menulisnya di master yang sudah terkunci butuh pengangkatan lewat
  `liftGate` (U-AG1-3 5b-3c). Kunci bernama (`GET_LOCK`, `RELEASE_LOCK`,
  `IS_FREE_LOCK`) bukan tulisan dan bekerja dengan `super_read_only` ON
  (diukur U-D1).
- Sesi tanpa CONNECTION_ADMIN atau SUPER tidak bisa `KILL` sesi akun lain
  dan tidak bisa melepas kunci bernama milik sesi lain; kunci bernama hanya
  lepas bila pemegangnya melepas atau sesinya berakhir (diukur U-D2).
  Sesi yang kliennya lenyap tanpa menutup sambungan (mesin mati mendadak,
  jaringan putus) baru berakhir sesudah **berjam-jam** (keepalive TCP
  host 2 jam, `wait_timeout` 8 jam; tidak bisa diukur di mesin uji). Yang
  pasti melepasnya hanya `KILL` atau MySQL yang menyala ulang.
- `LOCK INSTANCE FOR BACKUP` (hak BACKUP_ADMIN, dimiliki `dbpanel_repl` dan
  setiap alat cadangan) tidak menahan `SET GLOBAL super_read_only` ON atau
  OFF dan tidak menahan `OpenWrites`, tetapi menahan setiap GRANT dan
  REVOKE, jadi setiap penulisan tanda (diukur U-D9). Pernyataan yang
  ditinggalkan kliennya (konteks habis, proses berhenti) **tetap
  mengantre di server** dan bisa terlaksana sesudah jalannya melaporkan
  gagal; pernyataan yang datang sesudahnya, termasuk pemasangan kembali
  `super_read_only`, mengantre di belakangnya (U-D9, U-D10). Aturannya di
  6.10.
- Panel tidak punya perintah yang menghapus pin sumber. `Pins.Release`
  menyimpannya; `claimSource` tidak pernah mengganti pin yang ada; hanya
  root (`set-role`, `set-source`) yang menghapus (`A/pins.go` `removePins`,
  `SetRole`, `SetSource`).
- Pin master datang dari empat tempat saja: `claimRole` sesudah
  `mysql.configure` di `unassigned`, `Bootstrap` dari petunjuk
  `monitor.configure` (sekali, tanpa berkas peran), `PromoteToMaster`, dan
  root `set-role master`.
- Satu-satunya perintah agent yang menghapus riwayat GTID adalah muat data
  `mysql.dumpFrom` (`resetBinaryLogs`, `A/dump.go`). `dumpFrom` dan
  `cloneFrom` mengklaim pin sumber bila belum ada, dan di server yang sudah
  dipin hanya diizinkan dari sumber yang dipin.
- Master yang sudah dikonfigurasi tidak bisa di-restart dari panel:
  `AllowRestart` hanya sekali sesudah `mysql.configure` yang butuh restart,
  dan `restartReasons` untuk master hanya `log_bin` OFF atau bind ke
  localhost.
- Promote darurat menganggap master lama mati bila tiga salam TCP tanpa
  login, 10 detik terpisah, ke pin sumber tidak dijawab, kanal penerima
  kandidat tidak tersambung, dan satu salam lagi sebelum pembukaan tidak
  dijawab. Paket galat MySQL ("Too many connections") dihitung menjawab
  (`A/peer.go` `probeGreeting`).
- `set-role master` dari `unassigned` hari ini bertanya C5 hanya bila MySQL
  masih mengikuti atau kedua bendera tersimpan ON (`setRoleQuestion`), dan
  selalu menjalankan langkah tanda (AW1).

## 4. Pendekatan yang dipertimbangkan

**Bagian A (AG2-1)**

- **(a) Persetujuan root berkode (`approve <kode>`) seperti bangun ulang
  karantina.** Kalah: butuh berkas permintaan dan persetujuan baru, kotak
  kode di panel, dan operator membaca kode dari panel lalu mengetiknya. Satu
  perintah yang sudah ada sama kuatnya, karena keputusannya memang "server
  ini boleh menjadi master", dan itu persis arti `set-role master`.
- **(b) `releaseRole` dari replika butuh root.** Kalah: pemilik meminta
  **Lepas replika** tetap bisa dari panel, dan server yang dilepas agent
  lama tidak tertangkap.
- **(c) Bukti hanya dari set GTID asing.** Kalah: salah tangkap di master
  produksi dengan riwayat migrasi, dan tidak menangkap server tanpa GTID.
- **(d) Bukti berlapis dari disk dan MySQL, langkah root `set-role master`.
  Dipilih** (bagian 5).

**Bagian B (AG2-2)**

- **(a) Menolak kandidat di alamat panel, atau yang tidak pernah dilihat
  agent.** Kalah: panel memilih komputer lain miliknya.
- **(b) Klaim di M tanpa tanda diterima.** Kandidat memegang kunci bernama di
  M dan M memeriksanya di setiap jalan pembukaan. Kalah: kunci bernama
  berakhir bersama sesinya (restart M, jaringan putus, kandidat selesai). M
  yang memeriksa sesudah itu tidak melihat apa pun, lalu membuka diri di
  samping kandidat yang sudah membuka tulis.
- **(c) Klaim diambil sebelum M dikunci, disimpan bersama kunci.** Tidak
  butuh pengangkatan. Kalah: setiap promote yang gagal, juga di pemeriksaan
  awal yang sering, meninggalkan M terkunci sampai root datang.
- **(d) Tanda diterima berupa kunci bernama yang *dipegang* agent M, atau
  KILL sesi kandidat.** Kalah: siapa pun dengan sandi `dbpanel_repl` bisa
  memegang nama itu, jadi "dipegang" bisa dipalsukan, dan kandidat tidak
  bisa melihat pemegangnya.
- **(e) Tanda diterima lewat variabel global M.** `SET GLOBAL` lolos di
  bawah `super_read_only`, tetapi tidak ada variabel teks yang aman dipakai
  (`init_connect`, `init_replica` dijalankan MySQL). Kalah.
- **(f) Klaim oleh kandidat, lalu M menyimpan klaim di disk dan menandai
  tanda kunci "diklaim" lewat GRANT dengan pengangkatan `super_read_only`.**
  Dipilih di revisi 1 dan 2, **ditinggalkan di revisi 3** (N2): jendela
  pengangkatan tidak bisa dibatasi dengan jujur (transaksi akun SUPER yang
  terbuka menahan pengembalian, kunci backup bisa diambil sesudah
  pemeriksaan, sesi klaim baru memaksa percobaan baru).
- **(g) Kunci sewa: kebalikan dari (d). Dipilih** (bagian 6). Agent M
  memegang kunci bernama rahasia selama kunci kandidat berdiri; M hanya
  boleh membuka dirinya sendiri lewat sesi yang memegang kunci itu tanpa
  putus. Kandidat membuka tulis hanya bila kunci itu **bebas**. Pemalsu
  hanya bisa membuatnya tampak *dipegang* (kandidat menolak: gagal aman),
  tidak pernah *bebas*, karena `dbpanel_repl` tidak bisa melepas atau
  memutus sesi orang lain. Tidak ada tulisan di M sesudah dikunci, jadi
  tidak ada pengangkatan.

## 5. Bagian A: bekas replika (AG2-1, R-190)

### 5.1 Bukti bekas replika

Agent menghitung **bukti** pada server berperan `unassigned`. Bukti ada bila
salah satu benar:

- **E1. Pin sumber ada.** Server yang dilepas agent versi ini atau
  sebelumnya (sejak pin sumber disimpan), dan setiap server yang pernah
  dimuati lewat `dumpFrom`/`cloneFrom` atau disambungkan lewat
  `configureReplication`.
- **E2. Catatan bekas replika ada.** Berkas baru `former-replica` di
  direktori pin, aturan kepercayaan dan penulisan sama dengan berkas pin
  (milik root, tidak bisa ditulis grup atau lainnya, temp, fsync, rename,
  fsync direktori). Isinya: sumber yang terbaca saat ditulis (boleh kosong)
  dan waktu. Ditulis **sebelum** tindakannya oleh:
  - `mysql.releaseRole` pada peran `replica`;
  - `mysql.resetReplica` pada peran selain master, bila kanal replikasi ada
    saat dibaca.
  Gagal menulis berarti perintah itu ditolak dan tidak ada yang diubah
  (**P419**). Dihapus hanya oleh root `set-role master` dan oleh
  `PromoteToMaster`. Tidak oleh `set-role` ke peran lain, tidak oleh
  perintah panel apa pun.
- **E3. Kanal replikasi ada sekarang** (`SHOW REPLICA STATUS` berbaris).
- **E4. MySQL baca-saja dan set GTID asing.** `read_only` ON, dan
  `gtid_executed` memuat server_uuid selain milik server ini. Hanya dihitung
  selagi baca-saja: master produksi yang punya riwayat migrasi biasanya bisa
  ditulis dan tidak tertangkap. Server yang sudah bisa ditulis memang tidak
  perlu dibuka lagi, karena itu ia **tidak boleh diisi data server lain**:
  aturan muat di 5.2a (R223) menutup urutan "buka dulu, isi kemudian".

Bukti yang tidak bisa dibaca (pin tak terbaca, berkas E2 rusak, baca status
replika atau GTID gagal) dihitung **ada**, dengan teksnya sendiri (P392e):
agent tidak menyebut server itu bekas replika, hanya bahwa ia tidak bisa
memastikan sebaliknya.

**E3 sesudah `RESET REPLICA`.** Agent hanya mengirim `RESET REPLICA ALL`
(`ResetReplica`), yang menghapus baris kanal. Bila U-D11 menunjukkan baris
masih ada sesudahnya, E3 tetap "ada", jadi tidak ada bukti yang hilang. Urutan baca: MySQL dulu (E3, lalu
bendera dan GTID untuk E4), lalu berkas (E1, E2). Dengan urutan itu,
`resetReplica` yang berjalan bersamaan selalu terlihat: bila kanal sudah
hilang saat dibaca, E2 sudah ditulis sebelumnya.

### 5.2 Aturan

Pada peran `unassigned`, dengan bukti:

1. `mysql.configure{role:master}` ditolak sebelum konfigurasi ditulis
   (P392, atau P393 untuk E3). Klaim `replica` tetap boleh.
2. `mysql.setReadOnly{on:false}` ditolak (P392 atau P393).
3. `Bootstrap` tidak memin master; server tetap `unassigned` dan agent
   mencatat sebabnya di log.

Pada semua peran: `mysql.setReadOnly{on:false}` ditolak selama berkas kunci
kandidat berdiri (hari ini hanya di peran master; bagian 6.4 butir 6).

Pemeriksaan bukti dijalankan di handler, sesudah `Allow`, lalu E1 dan E2
dibaca ulang di bawah `Pins.mu` di `claimRole(master)` sebelum pin ditulis.
`setReadOnly` membaca bukti pada sambungan yang sama yang lalu menjalankan
`OpenWrites`.

Peran lain tidak berubah: replika dan karantina sudah menolak keduanya
(`replicaLike`), dan master memang boleh dibuka (kecuali di bawah kunci).
Aturan muat 5.2a berlaku di replika dan karantina juga.
`releaseRole` tidak butuh root; ia menulis E2, dan lebih dulu mengunci
nilai tersimpan bila perlu (5.2b).

### 5.2a Aturan muat: server dikunci sendiri sebelum diisi data server lain (R223)

**Urutan yang ditutup.** Panel yang dibobol:
1. mengirim `setReadOnly{off}` ke server **baru** F yang `unassigned`. F
   belum punya bukti, jadi terbuka;
2. lalu `configureReplication` ke M, atau `dumpFrom`/`cloneFrom` dari M;
3. lalu `stopReplica` dan `resetReplica`.

F kini bisa ditulis dan memegang data M. E1 dan E2 baru ada sesudahnya,
dan tidak ada lagi yang perlu membuka F. Varian yang sama lewat peran
replika:
1. `setReadOnly{off}` ke F yang masih `unassigned`;
2. `configure{replica}` (memin peran replika; blok konfigurasinya baru
   berlaku sesudah restart, jadi F tetap bisa ditulis);
3. `dumpFrom` dari M.

**Aturan (revisi 14, pemeriksaan ulang 9).** Di peran mana pun selain
master (`unassigned`, `replica` termasuk yang ditahan, `quarantined`),
sebelum `mysql.configureReplication`, `mysql.dumpFrom`, `mysql.cloneFrom`,
`mysql.startReplica` atau `mysql.startUntil`, agent **mengunci server itu
sendiri**:
1. Bila MySQL belum baca-saja untuk setiap akun, sekarang atau sesudah
   menyala ulang, agent mengirim `LockWrites` (`SET PERSIST` keduanya ON)
   lewat `boundedExec` aturan S (6.10; 10 detik, dipastikan berhenti,
   dibaca ulang).
   - "Sekarang": `NoWrites(@@GLOBAL.read_only, @@GLOBAL.super_read_only)`.
     `read_only` ON dengan `super_read_only` OFF dihitung belum terkunci,
     karena akun SUPER menulis.
   - "Sesudah menyala ulang": aturan `restart_readonly.go` yang ada,
     `persisted_variables` bila `persisted_globals_load` ON, selain itu
     blok konfigurasi (`optionFileFlags`).
2. Agent membaca ulang kedua bendera dan nilai yang tersimpan.
3. Perintah itu **ditolak dengan P430 hanya bila** langkah 1 gagal, atau
   langkah 2 tidak menunjukkan ON/ON sekarang dan sesudah menyala ulang.
   Sebelum itu tidak ada pernyataan, berkas, atau klaim lain yang diubah.
4. Bila langkah 1 mengubah sesuatu, jawaban OK perintah itu membawa
   peringatan **P431**, yang ditulis panel ke log pekerjaan seperti
   peringatan `relockTarget` (P295).

Mengunci server yang bukan master selalu aman: tidak ada peran selain
master yang boleh menerima tulisan aplikasi. Itu juga yang dilakukan panel
yang jujur sebelum setiap muat (`relockTarget`). Di master kelima perintah
itu sudah ditolak peran (A1), dan aturan ini tidak mengubahnya.

**Tanpa pengecualian (n-1 pemeriksaan ulang 10).** `mysql.startReplica`
di server yang ditahan, di bawah catatan promote yang terbaca, dijalankan
`releaseHold` (5b-3b). `releaseHold` sendiri menolak kecuali bendera ON/ON
sekarang (P161), jadi langkah 1 di server itu hanya bisa mengubah nilai
yang tersimpan. Itu menutup replika yang dilepas dari tahanan lalu menyala
bisa ditulis. Lima perintah lain di bawah catatan promote sudah ditolak
`promotingRefusal` sebelum aturan ini.

**Urutan dan kunci (m-2).** Kunci baru di dalam proses agent, `muatBukaMu`
(nama usulan), diambil di **kelima handler**, bukan di fungsi bersama
`ConfigureReplication`, yang juga dipanggil `repoint` di bawah
`promoteMu`. Ia dipegang:
- oleh kelima perintah, dari langkah 1 sampai klaim E1 (pin sumber)
  selesai. Untuk `startReplica` dan `startUntil`, yang tidak mengklaim,
  sampai pernyataannya terkirim;
- oleh `setReadOnly{off}` dan `configure{master}`, dari pembacaan ulang
  peran dan bukti sampai `OpenWrites` atau `claimRole` selesai.

Urutan kunci (diubah oleh putusan R235 sesudah tinjauan Task 3d, karena
kode yang sudah ada mengambil `promoteMu` di dalam jalur yang memegang
`muatBukaMu`: `releaseHold`, `settleLoadedMarker`, `configureMayLift`,
`openUnderSign`): `muatBukaMu` → `promoteMu` → kunci pengangkatan →
`Pins.mu`. `muatBukaMu` tidak pernah diambil sambil memegang `promoteMu`,
kunci pengangkatan atau `Pins.mu`.
Akibatnya:
- bila pembukaan lebih dulu, perintah muat mengunci server lagi dan lanjut
  pada server baca-saja;
- bila perintah muat lebih dulu, E1 sudah diklaim (atau peran sudah
  replika) dan server sudah terkunci, jadi pembukaan menolak (P392, atau
  penolakan peran `replicaLike`).

`dumpFrom` dan `cloneFrom` sudah mengklaim E1 hari ini (5.4). Task 3d
memastikan `configureReplication` mengklaimnya sebelum pernyataan pertama.
Perintah root di server itu (CLI) tidak ikut: root dipercaya.

**Pengangkatan lain yang sedang terbuka (m-4).** Bila kunci pengangkatan
dipegang pekerjaan lain (misalnya `dropDatabases`), langkah 1 tidak
mengunci di bawahnya. Perintah ditolak P430 bentuk "pekerjaan lain".
Panel menjalankan pekerjaan satu per satu per server, jadi ini tidak
terjadi pada alur yang jujur hari ini. Pengangkatan milik `dumpFrom` sendiri
dimulai sesudah aturan ini, seperti hari ini.

**Perintah lain yang menyentuh kanal (m-1).** `mysql.repoint` dan
`mysql.setReplicationFilter` (juga `resetReplica`) tidak masuk daftar.
Mereka butuh kanal yang sudah ada. Kanal tidak pernah ada di server yang
dibuka panel: kanal yang ada adalah bukti E3, dan dengan E3 pembukaan
ditolak. Kanal yang dibuat sesudahnya hanya lewat `configureReplication`,
yang kini mengunci dulu. Test tabel menegaskan bahwa setiap perintah yang
mengirim `CHANGE REPLICATION SOURCE` atau `START REPLICA` ada di daftar,
atau menolak bila kanal tidak ada.

**Tulisan yang sempat dibuat di server baru selagi terbuka** ditimpa atau
dibuang oleh muat, sama seperti hari ini: `dumpFrom` membuang database
yang diakui di dialog, `cloneFrom` mengganti seluruh data, dan
`configureReplication` di atas GTID sendiri berakhir sebagai galat
replikasi seperti hari ini.

**Yang terdampak dan yang tidak.**

| Alur atau keadaan | Hasil |
|---|---|
| Urutan bermusuhan di atas (buka, lalu muat) | Server dikunci sendiri sebelum muat dan memegang E1; pembukaan berikutnya ditolak bagian A. Tidak ada server yang bisa ditulis dengan data M |
| Varian `configure{replica}` tanpa restart, lalu `dumpFrom` | Dikunci sendiri di langkah 1 (bendera OFF sekarang, nilai tersimpan OFF) |
| `configure{master}` di server baru, lalu muat, lalu restart | Dikunci sendiri; nilai tersimpan ON, jadi menyala baca-saja |
| Muat dulu, lalu membuat server bisa ditulis | `setReadOnly{off}` dan `configure{master}` ditolak bukti (E1, E3) atau peran; restart memakai nilai ON yang tersimpan; hanya root yang bisa |
| **Buat replika** yang jujur | Tidak berubah: `relockTarget` sudah mengunci; langkah 1 tidak mengirim apa pun |
| Resync, ganti database, ganti TLS, ganti filter, **Mulai replikasi**, bangun ulang karantina | Tidak ada penolakan baru. Replika dalam keadaan "hanya aplikasi" (`read_only` ON, `super_read_only` OFF, termasuk yang ditinggalkan pemasangan kembali yang gagal) dan karantina yang disimpan OFF saat MySQL mati (m-5) **dikunci penuh** oleh langkah 1, dengan P431 di log. Akun SUPER tidak lagi bisa menulis di replika itu: memang keadaan replika yang benar |
| Kandidat promote terencana dan darurat (`startUntil` saat mengejar) | Sudah baca-saja; langkah 1 tidak mengirim apa pun. `mysql.promote` tidak masuk daftar. Sesudah dipromosikan ia master |
| Server ditahan dengan catatan promote (`startReplica` → `releaseHold`) | `releaseHold` sudah menuntut ON/ON sekarang (P161); langkah 1 hanya mengunci nilai tersimpan bila perlu (P431 bentuk kedua) |
| Master | Tidak berubah (kelima perintah sudah ditolak peran) |
| **Lepas replika**, salvage | Tidak mengirim kelima perintah ini. `resetReplica`, `releaseRole` dan `restart` diatur 5.2b |
| `persisted_globals_load` OFF dan blok konfigurasi tanpa `read_only` | P430: agent tidak bisa membuat server menyala baca-saja tanpa mengubah konfigurasi. Jalan keluarnya **Buat replika** (menulis blok replika) atau menyalakan `persisted_globals_load` |
| Bendera atau nilai tersimpan tidak terbaca | P430, dengan berkas atau galat yang disebut |

**Keadaan yang tetap ditolak, dan mengapa.** Ada empat, dan semuanya
keadaan yang tidak bisa diperbaiki agent sendiri dengan aman:
1. `LockWrites` gagal, misalnya tertahan pernyataan lain sampai batas S1;
2. server tetap tidak menyala baca-saja walau `LockWrites` berhasil
   (`persisted_globals_load` OFF dan bloknya tanpa `read_only`);
3. pembacaan tidak bisa dipastikan;
4. pengangkatan pekerjaan lain sedang terbuka.

### 5.2b Bekas replika tetap baca-saja sesudah MySQL menyala ulang (R225)

**Urutan yang ditutup.** Panel yang dibobol mengirim ke replika R yang
baca-saja **hanya lewat `SET GLOBAL`** (replika buatan tangan, atau dikunci
root dengan `SET GLOBAL`):
1. `stopReplica`, lalu `resetReplica` (E2 ditulis);
2. `releaseRole` (R kini `unassigned`);
3. `mysql.restart`, yang boleh di `unassigned`.

MySQL menyala dengan apa yang ditulis berkas konfigurasinya: bisa ditulis,
dengan data M. Tidak ada perintah pembuka yang bisa ditolak bagian A.

**Fakta di kode (dibaca untuk R225).**
- `releaseRole` menolak bila ada kanal atau replika yang membaca
  (`refuseReplicating`), menulis E2 bila perannya replika, lalu melepas
  pin. `resetReplica` menulis E2 bila ada kanal di peran bukan master, lalu
  mengirim `STOP REPLICA`, `RESET REPLICA ALL` dan filter kosong.
  **Keduanya tidak menyentuh blok konfigurasi maupun nilai tersimpan.**
- Blok yang dikelola hanya ditulis `configure` (`renderConfig`). Blok
  replika berisi `read_only=ON` dan `super_read_only=ON`. Blok master dan
  blok tanpa peran tidak menyebut keduanya.
- Replika buatan panel memegang ON di blok dan di nilai tersimpan
  (`relockTarget` → `setReadOnly{on}` → `SET PERSIST`). Pada replika itu
  urutan di atas tetap menyala baca-saja. Hanya replika yang dikunci lewat
  `SET GLOBAL` saja yang menyala bisa ditulis.
- Test tabel Task 3 memakai replika seperti itu. Tetapi urutannya mengirim
  `setReadOnly{on}` (menyimpan ON) sebelum `restart`, jadi alasan
  melewatkan pemeriksaan sesudah restart tidak berasal dari pengamatan.
  Lewatan itu dihapus (13).
- `Restart` hanya menyalakan ulang layanan, menunggu siap, dan
  membandingkan pengaturan blok. Ia tidak membaca `read_only`.
- `Bootstrap` hanya memin peran dari petunjuk panel dan tidak menyentuh
  bendera.
- Penjaga berkala (`GuardTick`, setiap 5 detik) hanya mengunci ulang dua
  macam server: yang dikarantina (`guardQuarantined`) dan master di bawah
  kunci promote (`ensureLocked`). Replika atau server `unassigned` yang
  bisa ditulis tidak dikunci ulang siapa pun. Panel hanya melaporkannya
  (T24, tombol **Kunci kembali**).

**Aturan.** Server yang dimaksud adalah server dengan peran `replica` atau
`quarantined`, atau `unassigned` dengan bukti 5.1. E3 dihitung, dan bukti
yang tidak terbaca juga dihitung. Sebelum `mysql.resetReplica`,
`mysql.releaseRole` dan `mysql.restart` di server itu:
1. Agent menjalankan langkah 1 dan 2 aturan muat 5.2a, di bawah
   `muatBukaMu` dengan urutan kunci 5.2a. Bila MySQL belum ON/ON, ia
   mengirim `LockWrites` lewat `boundedExec`, lalu membaca ulang.
   - Untuk `resetReplica` dan `releaseRole`, yang dihitung adalah keadaan
     sekarang dan sesudah menyala ulang.
   - Untuk `restart`, hanya keadaan sesudah menyala ulang yang dihitung,
     karena MySQL akan dimatikan. Karena itu **Buat replika** yang jujur
     (`configure{replica}` → `restart`, blok sudah ON) tidak mengirim apa
     pun.
2. Bila langkah 1 tidak bisa membuat server itu baca-saja, perintah
   **ditolak dengan P432**, dengan empat sebab yang sama dengan P430. Itu
   terjadi sebelum E2 ditulis, sebelum pernyataan replikasi, sebelum pin
   dilepas, dan sebelum MySQL dimatikan.
3. Bila langkah 1 mengunci, jawaban OK membawa P431, yang ditulis panel ke
   log pekerjaan.
4. Sesudah MySQL siap, `mysql.restart` membaca kedua bendera. Bila tidak
   ON/ON (ada pengaturan yang menimpa nilai tersimpan, misalnya
   `read_only=OFF` di baris perintah mysqld), agent saat itu juga mengirim
   `LockWrites` lewat `boundedExec`, lalu menjawab dengan **P433**:
   - OK dengan peringatan bila penguncian berhasil;
   - galat bila gagal.

   P433 menyebut berapa lama MySQL bisa ditulis antara siap dan dikunci.

`resetReplica` dan `restart` di `unassigned` tanpa bukti tidak berubah.
Server seperti itu tidak memegang data server lain yang dikenal agent.
`muatBukaMu` dipegang sampai E2 dan pin selesai ditulis; untuk `restart`,
sampai langkah 4 selesai.

**Mengapa cukup tanpa penjaga berkala.** Sesudah perintah-perintah ini,
nilai tersimpan ON. Setiap jalan lain ke server yang bisa ditulis
memakainya:

| Jalan | Hasil |
|---|---|
| `mysql.restart` dari panel | Dikunci dulu (langkah 1), lalu diperiksa sesudah menyala (langkah 4, P433) |
| MySQL mati sendiri, pemulihan crash, reboot, restart oleh systemd atau root | Menyala dengan nilai tersimpan ON. Nilai itu ditulis saat `resetReplica` atau `releaseRole`, atau saat muat (5.2a) |
| Restart agent | Tidak mengubah bendera MySQL |
| `configure{…}` menulis ulang blok | `configure{master}` ditolak bukti (5.2). `configure{replica}` menulis blok replika yang ON. Nilai tersimpan mengalahkan blok (`restartReadOnly`) |
| Nilai `SET PERSIST` OFF yang tertinggal, misalnya dari masa server itu master | Dihitung langkah 1 (nilai tersimpan menang atas blok), jadi ditimpa ON |
| `RESET PERSIST` dari panel | Hanya untuk `skip_replica_start`; `read_only` tidak tersentuh |
| `persisted_globals_load` OFF dan blok tanpa `read_only` | P432; tidak ada yang dijalankan |
| Keluar dari karantina | Hanya lewat root (`set-role`) atau akhir bangun ulang. Selama karantina, penjaga mengunci di setiap putaran |
| Akhir bangun ulang | Server menjadi replika buatan panel: blok dan nilai tersimpan ON |
| **Lepas replika** (stop, reset, lepas) | Replika buatan panel: tidak ada yang dikirim. Replika buatan tangan: dikunci, dengan P431 di log |
| Batal **Buat replika** (reset, lepas) | Target yang sudah dikunci `relockTarget`: tidak ada yang dikirim. Target yang dibatalkan sebelum itu: dikunci, dengan P431 di log. Target itu kini memegang E2, jadi pembukaannya memang ditolak |
| Hapus server (`releaseRole`, upaya terbaik) | Dikunci dulu bila perlu. Bila P432, panel hanya mencatatnya; server tetap dipin replika (R-D12) |
| `mysql.install` memasang ulang, atau datadir diganti | Data M hilang bersama `mysqld-auto.cnf`; E1 dan E2 tetap di direktori pin. Muat berikutnya mengunci dulu (5.2a). Datadir M yang dipulihkan root dengan tangan: urusan root (R-D2) |
| Replika buatan tangan yang belum disentuh panel, lalu MySQL mati sendiri | **R-D12**: menyala dengan konfigurasinya sendiri, seperti hari ini. Kanal (E3) tetap ada, jadi panel tidak bisa membukanya. Perintah panel pertama dari reset, lepas, restart atau muat menguncinya |

`stopReplica` tidak ikut daftar. Ia tidak mengubah cara MySQL menyala, dan
kanal (E3) tetap ada. Menolaknya akan menutup penghentian darurat
replikasi.

**Alur jujur.** Tidak ada alur panel yang melepas replika menjadi server
mandiri yang bisa ditulis. `DetachReplica` membiarkan `super_read_only`
menyala. Jalan ke server mandiri adalah dua perintah root, `set-role
master` lalu `unlock-master` (5.6, P397b), dan itu sudah aturan bagian A.
Jalan itu tidak berubah. Yang berubah hanya replika yang ON-nya ada di
`SET GLOBAL` saja: kini nilai itu disimpan, dengan P431 di log.

### 5.3 Langkah root

`sudo dbpanel agent set-role master` di server itu. Perubahan:

- Bila bukti ada, `set-role master` **selalu bertanya**, dengan **P394** di
  tempat C5 (juga bila MySQL tidak lagi mengikuti apa pun). `--ya` melewati
  seperti hari ini.
- `SetRole(master)` sudah menghapus pin sumber; kini juga menghapus E2
  (setelah peran ditulis, seperti catatan promote). Gagal menghapus E2:
  peran sudah master, teks P335 yang ada ("peran sudah master") dengan
  sebabnya.
- Langkah tanda (AW1) dan pertanyaan lain tidak berubah.
- Sebelum bertanya, CLI mengirim satu salam TCP tanpa login ke pin sumber
  yang tercatat (`probeGreeting`, batas 5 detik). Bila dijawab, P394 diawali
  **P411**: master lama itu masih menyala. Tanpa pin sumber (hanya E2 atau
  E4), P394 memakai bentuk tanpa nama master (keputusan perancang, M12).
- Dengan E3 (kanal masih ada), P394 ditambah kalimat **P412** bahwa
  replikasi masih berjalan dan panel akan bisa membukanya sesudah perintah
  ini. `set-role master` tidak menolak: jalan root P264/P134k memakai
  perintah yang sama dan tidak boleh tertutup (keputusan perancang, M4).

Sesudah itu, perintah panel yang tadi ditolak lolos: `configure{master}`
pada server yang dipin master adalah klaim yang sama (no-op), dan
`setReadOnly{off}` pada master lolos bila tidak ada kunci promote.

### 5.4 Perintah panel yang bisa menghapus bukti

| Perintah panel | Bukti yang dihapusnya | Yang tersisa |
|---|---|---|
| `mysql.stopReplica` | tidak ada | E3 |
| `mysql.resetReplica` | E3 | E2 ditulis sebelum reset; nilai tersimpan dikunci ON lebih dulu (5.2b) |
| `mysql.releaseRole` | peran replika | E1 (pin sumber tetap), E2; nilai tersimpan dikunci ON lebih dulu (5.2b) |
| `mysql.restart` | tidak | dikunci ON lebih dulu bila server menyala bisa ditulis; diperiksa sesudah menyala (5.2b) |
| `mysql.dropDatabases` | tidak menyentuh GTID | semua |
| `mysql.dumpFrom` | E3 dan E4 (RESET BINARY LOGS AND GTIDS) | E1 diklaim muat itu; E2 |
| `mysql.cloneFrom` | E4 diganti milik donor; kanal (diukur U-D8) | E1 diklaim muat itu; E2 |
| `mysql.configureReplication` | tidak (menambah E3) | E1 diklaim |
| `mysql.install` | data MySQL bila memasang ulang | E1, E2 di direktori pin |
| `monitor.configure` (Bootstrap) | memin peran | aturan 5.2 butir 3 |
| `mysql.configure{replica}` | tidak | server menjadi replika; tidak bisa dibuka |
| `mysql.promote`, `RESET REPLICA ALL` di dalamnya | E3 | hanya di peran replika dengan tanda master lama; berakhir `PromoteToMaster` yang sah |

Tidak ada perintah panel yang menghapus E1 atau E2. Server baru yang kosong
tanpa riwayat (tanpa pin, tanpa kanal, GTID kosong atau milik sendiri) tidak
punya bukti dan memang boleh disiapkan sebagai master tanpa root.

Kasus yang diminta, satu per satu:

- **Replika sebelum versi ini** (dilepas agent lama): E1 (pin sumber
  disimpan sejak SEC-43), atau E4 bila pin itu tidak ada dan server masih
  baca-saja.
- **Server yang dibangun ulang**: peran replika, tidak berubah.
- **Server yang dipulihkan dari cadangan**: biasanya bisa ditulis, jadi E4
  tidak berlaku dan tidak ada langkah root. Bila baca-saja dengan GTID asing:
  E4, satu `set-role master`.
- **Server baru kosong**: tidak ada bukti.
- **Replika buatan tangan sebelum agent dipasang** (tanpa pin): E3 selama
  kanal ada; `resetReplica` lewat panel menulis E2; E4 bila baca-saja.
- **RESET MASTER oleh perintah panel**: hanya lewat `dumpFrom`, yang
  mengklaim E1.

### 5.5 Panel

- Agent melaporkan bukti dalam dua bidang baru di status MySQL:
  `OpenNeedsRoot` (`*string`; nil dari agent lama; string kosong bila
  tidak ada bukti; selain itu teks agent yang akan dicetak, P392 bentuk
  apa pun, P392e atau P393) dan `OpenNeedsRootKind`
  (`replica` untuk E1/E2 bekas replika dan E4, `channel` untuk E3,
  `claimed` untuk P392d, `unreadable` untuk P392e).
- **Aturan potong (R222, I3 tinjauan Task 3).** Setiap teks itu lebih
  panjang dari 300 byte: P392 dan P392e 438, P393 419, P392d 612.
  Kalimat jalan keluar ada di ekornya, jadi pemotongan dari belakang selalu
  membuangnya. Karena itu agent tidak memotong teks utuh. Ia memotong
  **hanya bagian sebab** (`%s` yang berasal dari keadaan: host, galat,
  waktu) pada batas UTF-8 dan menandainya dengan `…`, sampai seluruh teks
  muat dalam **650 byte** (R226). P392d, yang 612 byte tanpa bagian sebab
  yang bisa dipotong, muat utuh. Kalimat jalan keluar (`sudo dbpanel agent set-role
  master …`, SQL P393) **tidak pernah dipotong**. Test: setiap bentuk
  dengan sebab sepanjang mungkin tetap berisi kalimat jalan keluarnya utuh,
  termasuk SQL P393.
- **Siapkan master** mendapat baris gerbang baru **"Bekas replika"**,
  **merah untuk jenis apa pun** selama `OpenNeedsRoot` tidak kosong (satu
  aturan, berlaku juga di bagian 8):
  - jenis `replica` dengan pin sumber yang dilaporkan: **P395** dengan sebab
    dari agent, ditambah **P396** bila pin sumber menunjuk server yang di
    panel tercatat master dan tersambung;
  - jenis `replica` tanpa pin sumber, dan jenis `channel`, `claimed`,
    `unreadable`: teks agent dari `OpenNeedsRoot` apa adanya, dengan label
    agent, tanpa kata-kata P395;
  - agent lama (`OpenNeedsRoot` nil): P395 hanya bila `Report` membawa pin
    sumber; tanpa pin, tidak ada baris. Di agent lama itu AG2-1 tetap
    terbuka sampai diperbarui (R-D3).
- Pilihan **Lepas dan hentikan replikasi** di halaman replika (`W/replica_detail.html`)
  mengganti kalimatnya dengan **P397a**.
- Panduan "Memakai bekas replika sebagai server mandiri" (`W/panduan.html`,
  README) mengganti SQL pembuka dengan dua perintah agent (**P397b**).
- **Lepas replika** sendiri tidak berubah.

### 5.6 Alur operator yang terdampak

| Alur | Langkah sesudah rencana ini |
|---|---|
| Bekas replika menjadi master topologi baru | **Lepas replika** (Lepas dan hentikan) → di server itu `sudo dbpanel agent set-role master`, baca P394, ketik `ya` → **Siapkan master** → **Buka kunci master**. Satu langkah root lebih banyak dari hari ini. |
| Bekas replika sebagai server mandiri di luar panel | `sudo dbpanel agent set-role master` lalu `sudo dbpanel agent unlock-master`. Sama banyaknya dengan SQL di panduan hari ini. |
| Promote terencana, promote darurat, **Teruskan promote** | Tidak berubah. Kandidat adalah replika; bagian A tidak menyentuh peran replika. |
| Bangun ulang, **Buat replika** di server yang dilepas, ke sumber yang sama | Tidak berubah. Ke sumber lain: `set-source` root seperti hari ini. |
| Siapkan master pertama kali di server baru | Tidak berubah (tidak ada bukti). |
| Siapkan master di database produksi yang sudah ada dan bisa ditulis | Tidak berubah (E4 hanya untuk baca-saja). |

### 5.7 Promote darurat yang dipaksakan

Pertanyaan pemeriksa: bisakah panel yang dibobol me-restart atau mengunci M
agar promote darurat B terlihat sah?

- **Panel saja: tidak.** Ia bisa menghentikan penerima B
  (`mysql.stopReplica`), tetapi harus membuat port MySQL M diam selama lebih
  dari 20 detik plus satu salam lagi. `mysql.restart` di master yang sudah
  dikonfigurasi ditolak (`AllowRestart`); `mysql.quarantine` membuat M
  baca-saja tetapi tetap menjawab, dan promote darurat menolak master yang
  menjawab, terkunci atau tidak; membanjiri sambungan dengan `dbpanel_repl`
  menghasilkan paket galat, yang dihitung menjawab; jalan OOM lewat berkas
  CA (AG2-3) ditutup AW1. Pelaksana memastikan ini dengan test yang
  mengirim setiap perintah terdaftar ke master yang dipin dan memeriksa
  bahwa tidak ada yang menghentikan mysqld (bagian 13).
- **Panel bersama jaringan yang dibobol: ya.** Jaringan yang memutus B dari M
  (atau DNS nama sumber) membuat salam gagal, dan promote darurat membuka B
  selagi M masih melayani aplikasi di sisi lain. Ini sifat promote darurat
  (R7 5b-3c), sudah ada sebelum rencana ini, dan tidak dibuat atau diperlebar
  oleh perbaikan ini. Jaringan yang sama, bersama panel yang memilih
  `Verify:false` atau memegang CA MySQL, juga bisa menyamar sebagai M di
  depan B dalam promote **terencana**: tanda kunci, kunci sewa yang bebas,
  bendera, dan set GTID palsu, lalu B membuka tulis tanpa klaim apa pun di
  M asli. Ini sudah ada
  di 5b-3c (tanda kunci juga dibaca lewat sambungan itu), tidak diperlebar
  rencana ini, dan hasilnya sama dengan memutus jaringan lalu promote
  darurat. Kandidat tidak punya apa pun yang tidak bisa dipalsukan panel
  untuk mengenali M asli.
- **Di luar rencana ini**, karena menutupnya butuh salah satu: pagar di M
  (M mengunci diri sendiri bila tidak melihat replika atau panel), yang
  mematikan tulisan rumah sakit pada setiap gangguan jaringan; atau langkah
  root di promote darurat, yang dilarang pemilik untuk promote. Keduanya
  keputusan pemilik: **pertanyaan 1**. Dicatat sebagai R-D1.

## 6. Bagian B: klaim kandidat (AG2-2, A1, AG2-5)

### 6.1 Nama dan bentuk

Revisi 3 mengganti tanda diterima yang ditulis lewat pengangkatan
`super_read_only` dengan **kunci sewa** (N2). Selama master lama terkunci, tidak ada lagi
tulisan di MySQL-nya selain `nobody` oleh root (6.4); `nobody` sesudah M
membuka dirinya sendiri ditulis saat M sudah bisa ditulis.

- **Kunci sewa**: kunci bernama `dbp-sewa-<nomor>` (nomor = `Nonce` kunci,
  16 heksa; 25 karakter) di MySQL **master lama**, dipegang agent M pada
  satu sambungan admin tersendiri (**sesi sewa**). Diambil di
  `lockForPromote` **sebelum** tanda kunci ditulis dan sebelum `LockWrites`,
  jadi tidak ada yang tahu namanya sebelum M memegangnya. Sesi sewa memakai
  `SET SESSION wait_timeout = 31536000` dan di-ping setiap 10 detik.
- **Aturan sewa**: M hanya boleh membuka dirinya sendiri (penjaga di
  tenggat, **Buka kunci promote**, pembatalan panel) lewat sesi sewa yang
  dipegangnya **tanpa putus** sejak `lockForPromote`. Sekali sesi itu
  putus atau sewa dilepas, sewa untuk kunci itu tidak pernah diambil lagi.
- **Tanda klaim**: kunci bernama `dbpanel_promote_claim` di MySQL master
  lama, diambil kandidat dengan `GET_LOCK('dbpanel_promote_claim', 0)` lewat
  sambungan ke `OldSource` dengan akun `dbpanel_repl`, dan **dipegang sampai
  pernyataan pembuka di kandidat selesai** (pagar N1, 6.2 butir 8).
- **Tanda kunci 5b-3c berubah bentuk** (64 karakter, batas MySQL):
  `dbp-<uuid>-<nomor>-<nyala>-u`, artinya "aturan sewa berlaku". Itu
  satu-satunya bentuk baru; pengurai menolak akhiran lain. `dbp-nobody`
  tidak berubah. Agent versi ini tidak lagi
  menulis bentuk 62 karakter. Agent 5b-3c membaca `-u` sebagai tanda rusak
  (tak terbaca, P307), sehingga kandidat lama tidak pernah naik di samping
  master baru (6.6). Nama tetap diawali `dbp-`, jadi pemindaian
  `LIKE 'dbp-%'`, aturan sesudah-muat C7b, dan penjaga karantina
  mencakupnya tanpa perubahan selain pengurai.
- **Catatan di berkas kunci promote** (`promote-lock`), bidang baru:
  - `ClaimRule` = 1, ditulis oleh setiap `lockForPromote` versi ini. Berkas
    kunci kandidat tanpa bidang ini (agent lama) diperlakukan sebagai
    **diklaim** untuk pembukaan (gagal aman).
  - `LeaseConn` (id sambungan sesi sewa) dan `LeaseStart` (waktu mulai
    MySQL saat sewa diambil, `NOW() - Uptime`); hanya untuk teks dan CLI,
    tidak pernah untuk keputusan agent (6.4, "Sewa hilang").
  - `OpenedAt` (waktu), ditulis setiap jalan pembukaan di bawah flock
    **sebelum** `OpenWrites`, dan `OpenDone` (waktu), ditulis **sesudah**
    `OpenWrites` berhasil (6.4, "Urutan pembukaan"). Hanya `OpenDone`
    yang mengubah perilaku penjaga.
  - `Claimed` (bool, artinya "sewa tidak lagi dipegang"), `ClaimedAt`,
    `ClaimCause` (`diklaim`, `sesi sewa putus`, `agent menyala ulang`),
    `ClaimHolder` (id sambungan dan `user@host` pemegang klaim, dibaca
    dengan akun admin; hanya untuk teks).
  Ditulis atomik lewat penulis berkas kunci yang ada, di bawah flock
  `LockFlockFile`. Keselamatan tidak bergantung pada `Claimed`: aturan sewa
  sudah melarang M membuka sendiri begitu sesi sewa hilang. `Claimed` ada
  agar teks, panel, dan agent sesudah menyala ulang tahu keadaannya.

### 6.2 Kandidat

Di setiap jalur pembukaan terencana yang memakai aturan pembukaan pertama
(termasuk sesudah penggantian nomor), dan di penuntasan di atas `-u`,
urutannya:

1. Pembacaan awal seperti 5b-3c (pemilih, aturan, nomor terpakai, waktu
   nyala). Tanda kunci untuk server ini diterima dalam bentuk `-u`. Bentuk
   62 karakter: **P408** (6.6). Batas daftar nomor terpakai (AG2-4)
   diperiksa di sini, sebelum klaim (I2). Penuh: bila kunci sewa M masih
   dipegang, **P407**; bila sudah bebas (M sudah diklaim sebelumnya,
   misalnya pada **Ulangi** sesudah P407b), **P407b**, yang menyebut
   `unlock-master` (N4).
2. Tanda buka-tulis di server ini diambil (tidak berubah).
3. **Pemeriksaan sebelum klaim**: satu pembacaan bertanda penuh dengan semua
   syarat pembukaan pertama, bendera, set GTID, batas daftar nomor, dan sisa
   waktu kunci (hanya bila kunci sewa masih dipegang), seperti pembacaan
   terakhir hari ini. Gagal: tolak dan `restore` seperti hari ini, tanpa
   klaim. Hampir semua kegagalan terjadi di sini, saat M masih memegang
   sewa dan panel masih bisa membuka M sendiri.
4. **Klaim**: `GET_LOCK('dbpanel_promote_claim', 0)` pada sesi tersendiri ke
   master lama (**sesi klaim**). Dipegang sesi lain, atau galat: tolak dan
   `restore` (**P398** dengan sebabnya).
5. **Menunggu sewa dilepas**: pada sesi klaim, `IS_FREE_LOCK('dbp-sewa-<nomor>')`
   setiap 250 ms, paling lama 20 detik; NULL atau galat dihitung "tidak
   bebas" (m2). Habis waktu, tanda berganti nomor atau menjadi `nobody`,
   atau sesi klaim putus: tolak dan `restore` (**P398**). Saat habis waktu
   kandidat membaca `IS_USED_LOCK` nama sewa untuk teksnya (I1): kandidat
   tidak bisa tahu apakah pemegangnya agent M atau sambungan lain.
6. **Pembacaan terakhir** (tidak berubah selain bentuk): sewa **bebas**,
   lalu tanda `-u` untuk server ini dengan nomor pembacaan awal, kedua
   bendera ON, tanda buka-kunci M bebas, set GTID (P306 bila berubah).
   Urutannya penting: sewa dibaca bebas **sebelum** tanda dan bendera.
   **Sisa waktu kunci tidak diperiksa bila sewa bebas** (C2): batas 2 menit
   ada karena M bisa membuka dirinya sendiri di tenggat, dan M tanpa sewa
   tidak pernah membuka sendiri.
7. Catatan promote ditulis (batas daftar nomor diperiksa lagi sebagai
   pengaman; penuh di sini hanya bisa karena balapan: **P407b**).
8. **Pemeriksaan ulang tepat sebelum membuka tulis** (pagar N1), pada sesi
   klaim: `IS_USED_LOCK('dbpanel_promote_claim') = CONNECTION_ID()`, tanda
   masih `-u` dengan nomor itu (bukan `nobody`), kedua bendera ON. Gagal
   satu: tulis tidak dibuka, `restore`, **P398** (sebab `klaim terlepas
   sebelum tulis dibuka` atau `tanda kunci berubah`). Lolos: pernyataan
   yang membuat server ini bisa ditulis, **lalu** sesi klaim dilepas.
   Pemeriksaan ulang ini juga dijalankan sesudah setiap jeda yang bisa lama
   di antara butir 6 dan pembukaan (tulis catatan, fsync).

**Aturan pembukaan kandidat** (satu-satunya rumusan; bagian lain merujuk
ke sini). Kandidat membuat dirinya bisa ditulis hanya bila, berurutan:

1. ia sendiri memegang tanda klaim di M pada sesi klaim;
2. pada sesi itu ia membaca kunci sewa `dbp-sewa-<nomor>` **bebas**;
3. sesudahnya ia membaca tanda kunci `-u` untuk server_uuid-nya dengan
   nomor pembacaan awal, kedua bendera M ON, tanda buka-kunci M bebas, dan
   set GTID M tidak berubah (P306);
4. tepat sebelum pernyataan pembuka, pada sesi klaim yang sama: klaim masih
   miliknya, tanda masih `-u` dengan nomor itu, kedua bendera ON;
5. klaim dilepas hanya sesudah pernyataan pembuka selesai.

NULL atau galat di bacaan mana pun berarti "tidak". Tidak ada bentuk tanda
lain yang membuka. Penuntasan (catatan hidup bernomor n) memakai aturan
yang sama dengan n; selain itu hanya bentuk 62 karakter dengan n (promote
yang dimulai sebelum pembaruan) atau tidak ada tanda (agent lama, R1).

**Mengapa M tidak pernah membuka di samping kandidat.** Kandidat membuka
hanya sesudah membaca sewa bebas. Sewa bebas berarti sesi sewa M sudah
melepasnya atau sudah putus; sejak saat itu M tidak bisa membuka sendiri
(aturan sewa), karena M hanya membuka lewat sesi sewa itu dan pernyataan
pada sesi yang sudah putus gagal. Bila M membuka sendiri lebih dulu, ia
memegang sewa selama `OpenWrites` dan `nobody`, lalu baru melepasnya;
kandidat yang lalu membaca sewa bebas membaca bendera OFF atau `nobody`
di butir 6 dan batal. Pemalsu dengan sandi `dbpanel_repl` hanya bisa
membuat sewa tampak dipegang (kandidat batal), tidak bisa membuatnya bebas.

**Panel di atas kunci yang diklaim (C2).** Selama `PromoteLockClaimed`
benar, panel tidak pernah memasang kunci baru (`relock`) untuk pekerjaan itu
dan mengirim `mysql.promote` tanpa `LockRemainingSec` dan tanpa
`LockDeadline`. Tanpa tenggat, `promoteLockBy` bernilai nil dan pemeriksaan
sisa waktu dilewati, seperti hari ini. Aman karena kandidat yang membaca
sewa bebas tidak membutuhkan batas itu. Akibatnya **Ulangi dari tahap ini**
dan **Teruskan promote** menuntaskan promote yang diklaim kapan pun, juga
lewat tenggat kunci 30 menit, **selama kandidat menerimanya** (ia tetap
bisa menolak, misalnya P407b atau set GTID; teksnya lalu menyebut
`unlock-master`).

**Aturan penuntasan**: lihat "Aturan pembukaan kandidat" di atas.
`nobody` tetap ditolak seperti 5b-3c. Glos P399 tetap untuk tanda kunci
lain.

**Penggantian nomor (5b-3c revisi 4)**: pemicu tidak berubah (`-u` dengan
n2). Sesudah itu jalan berlanjut dengan urutan di atas untuk n2.

### 6.3 Master lama: kunci sewa dan penjaga sewa

- **`lockForPromote`/`takeLock`**, di bawah flock, sebelum apa pun diubah:
  - tanda klaim harus bebas: `IS_FREE_LOCK('dbpanel_promote_claim') = 1`
    (NULL atau galat dihitung "tidak bebas"). Dipegang: **P416**, master
    tidak dikunci dan tetap bisa ditulis (C1 pemeriksaan ulang 2: pemegang
    klaim yang menunggu promote tidak lagi bisa memicu M terkunci);
  - `@@GLOBAL.persisted_globals_load` harus ON, supaya M yang menyala ulang
    kembali baca-saja. OFF: **P416** dengan sebab itu (m3, U-D15);
  - tanda `-u` yang tertinggal tanpa berkas kunci (6.4, "tanda tertinggal")
    diganti seperti 5b-3c; gagal: P416, tidak ada yang dikunci.
  Lalu nomor dibuat, sesi sewa dibuka dan `GET_LOCK('dbp-sewa-<nomor>', 0)`
  diambil (gagal: **P415**), lalu tanda `-u` ditulis, `LockWrites`, dan
  berkas kunci dengan `ClaimRule` dan `LeaseConn`, seperti 5b-3c (satu
  genggaman flock, tanpa pengangkatan). Gagal sesudah sewa diambil (tanda
  atau `LockWrites` gagal): kunci dibuka seperti kegagalan 5b-3c hari ini,
  berkas kunci dihapus atau tidak pernah ditulis, **baru** sesi sewa
  ditutup (m6). Klaim yang diambil sesudah pemeriksaan pertama tetap
  mungkin; akibatnya M terkunci dan diklaim, dengan jalan keluar 6.4.
- **Penjaga sewa** (goroutine agent; tidak menulis apa pun ke MySQL). Setiap
  250 ms, pada sesi admin biasa: `SELECT IS_USED_LOCK('dbpanel_promote_claim')`.
  - Klaim bebas: tidak ada apa-apa.
  - Klaim dipegang: **coba** ambil flock tanpa menunggu (sibuk: putaran
    berikutnya). Di bawah flock: baca ulang berkas kunci (nomor yang sama
    seperti saat putaran dimulai; lain: berhenti). Tulis `Claimed`,
    `ClaimedAt`, `ClaimCause = diklaim`, `ClaimHolder`, lalu
    `RELEASE_LOCK` pada sesi sewa dan tutup sesi itu.
  - Ping sesi sewa gagal: sewa dianggap hilang; `Claimed` dengan
    `ClaimCause = sesi sewa putus` ditulis begitu flock didapat.
  - Agent menyala dengan berkas kunci ber-`ClaimRule` yang belum `Claimed`:
    sesi sewa yang lama sudah tidak ada, jadi `Claimed` ditulis dengan
    `ClaimCause = agent menyala ulang`. Sewa tidak pernah diambil ulang.
  - Galat membaca dicatat lewat `warnLimited` (sekali per menit).
- **Tidak ada pengangkatan `super_read_only` di promote terencana.** Pengawas
  revisi 2, jadwal percobaan, `liftGate` coba-ambil, dan pengecualian
  penjaga untuk pengangkatan pengawas dihapus (N2).
- **Pemasangan ulang penjaga dibatasi (N2).** `ensureLocked` menjalankan
  `LockWrites` dengan `SET SESSION lock_wait_timeout = 2`; habis waktu
  dicoba lagi di putaran berikutnya, tidak menunggu tanpa batas sambil
  memegang `promoteMu`. Ini hanya berlaku setelah pengangkatan root (CLI)
  atau setelah crash, karena promote terencana tidak lagi mengangkat.
  Pernyataannya mengikuti aturan S (6.10): `KILL QUERY` lalu dipastikan
  berhenti sebelum flock dilepas, jadi kunci yang terlambat tidak pernah
  mendarat sesudah `unlock-master` membuka M.
- **Harga yang jujur.** Agent M atau MySQL M yang menyala ulang selama kunci
  kandidat berdiri menghilangkan sewa, jadi M tidak lagi membuka dirinya
  sendiri untuk kunci itu, juga bila promote gagal sebelum klaim. Jalan
  keluarnya **Ulangi dari tahap ini** (kandidat menuntaskan) atau
  `unlock-master`. Kunci promote berumur paling lama 30 menit dan agent
  tidak di-restart dari panel di master, jadi ini jarang (pertanyaan 2).
- **Catatan klaim hanya hilang bersama berkas kunci**, dan berkas kunci
  kandidat yang `Claimed` hanya dihapus oleh: karantina (M baca-saja
  selamanya), `settleRebuilt` (data diganti), dan root `unlock-master`
  sesudah P404. `unlockPromote`, penjaga, dan `lockForPromote` baru tidak
  pernah menghapusnya.

### 6.4 Setiap jalan pembukaan di master lama

Dibaca dari kode, jalan yang bisa membuat `read_only` OFF di server yang
memegang kunci kandidat:

1. Penjaga di tenggat (`guardExpired` → `openUnderSign`).
2. `mysql.unlockPromote` (**Buka kunci promote**, `promoteUndo` sesudah
   promote gagal, **Batalkan promote**) → `openUnderSign`.
3. `mysql.setReadOnly{on:false}` di master → `Allow` menolak selama berkas
   kunci ada; `openMasterWrites` membaca ulang di bawah flock.
4. CLI `unlock-master`.
5. `mysql.setReadOnly{on:false}` di `unassigned` sesudah root `set-role
   unassigned` dari master yang berkunci (hari ini tidak memeriksa kunci).
6. Bukan pembukaan, tetapi diperiksa: pengangkatan plugin clone
   (`configureMayLift`, menolak di bawah kunci), karantina (menutup),
   `settleRebuilt` (data diganti).

Aturan baru untuk 1 dan 2, **di bawah tanda buka-kunci dan di dalam
genggaman flock yang sama yang menjalankan `OpenWrites`** (di agent:
`openAndRemove`, `A/promote_unlock_sign.go`, bukan di `openUnderSign`
sebelum pembacaan calon; jawaban pertanyaan pembangun 2), dengan urutan:

- (a) Berkas kunci kandidat tanpa `ClaimRule`: tolak (P401).
- (b) `Claimed`, atau sesi sewa tidak hidup di proses ini: tulis `Claimed`
  bila belum, tolak (P400).
- (c) `IS_USED_LOCK('dbpanel_promote_claim')` dipegang: tulis `Claimed`
  (pemegang dicatat), lepas sewa, tolak (P402). Galat membaca: tolak (P402,
  bentuk "tidak bisa dibaca"); sewa tetap dipegang.
- (d) Selain itu: lanjut seperti hari ini (pembacaan calon, replika dalam
  daftar, tanda buka-tulis kandidat, AG-4), dan **`OpenWrites` dijalankan
  pada sesi sewa**, didahului pada sesi itu oleh
  `SELECT IS_USED_LOCK('dbp-sewa-<nomor>') = CONNECTION_ID()` yang harus 1
  (U-D14). Bila sesi itu sudah putus, pernyataan gagal dan tidak
  ada yang dibuka (kembali ke (b) di percobaan berikutnya). Urutan
  selengkapnya di "Urutan pembukaan" di bawah.

**Urutan pembukaan** (satu-satunya; berlaku untuk jalan 1, 2 dan CLI
`unlock-master`, semuanya di bawah flock yang sama):

1. `OpenedAt` ditulis ke berkas kunci (atomik, fsync). Artinya hanya
   "pembukaan dimulai"; tidak membuktikan apa pun.
2. `OpenWrites`: di agent pada sesi sewa (pemeriksaan U-D14 dulu); di CLI
   pada sambungannya sendiri, sesudah `nobody` lebih dulu dan pagar klaim.
3. **`OpenDone`** ditulis ke berkas kunci (atomik, fsync), hanya sesudah
   `OpenWrites` berhasil. Inilah satu-satunya bukti bahwa jalan ini yang
   membuka M (I1 pemeriksaan ulang 4).
4. `nobody` (agent: tanpa pengangkatan, karena M sudah bisa ditulis; CLI:
   sudah ditulis di butir 3 CLI, atau gagal dan diulang agent).
5. Berkas kunci dihapus, **apa pun hasil butir 4**.
6. Agent: sewa dilepas **hanya bila `nobody` sudah tertulis**; bila belum,
   sewa tetap dipegang dan aturan "tanda tertinggal" berlaku (agent
   mengulang `nobody` tiap 30 detik, lalu melepas sewa).

Pekerjaan panel baru dilaporkan berhasil sesudah butir 5.

**Bila berkas kunci tidak bisa ditulis** (disk penuh, sistem berkas
baca-saja; Mn-a pemeriksaan ulang 5):

- `OpenedAt` gagal: pembukaan berhenti **sebelum** `OpenWrites`; tidak ada
  yang berubah, M tetap terkunci, teks **P423**, keluar 1 (CLI) atau
  pekerjaan gagal (panel). Jalan keluarnya: kosongkan disk, lalu ulangi
  perintah atau tombol yang sama.
- `OpenDone` gagal sesudah `OpenWrites` berhasil (agent atau CLI masih
  hidup): jalan berlanjut ke butir 4 (`nobody`) dan butir 5 (hapus berkas;
  menghapus berkas tetap bisa di disk penuh). Tanpa berkas, tidak ada yang
  bisa dipasang ulang, dan pembukaan selesai seperti biasa.
- `OpenDone` **dan** penghapusan berkas sama-sama gagal: jalan itu sendiri
  mengunci M lagi (`LockWrites`, arah yang aman), tidak melaporkan
  berhasil, dan mencetak **P424**. Sewa yang masih dipegang agent tetap
  dipegang, jadi keadaannya kembali seperti sebelum pembukaan. Jalan
  keluarnya: kosongkan disk, lalu ulangi.

**Yang dilakukan penjaga dan `ensureLocked` dengan berkas yang masih
berdiri:**

- **`OpenDone` ada:** pembukaan ini terjadi. Tidak pernah memasang ulang,
  apa pun nilai `read_only` (juga bila seseorang menyalakannya lagi dengan
  tangan); agent hanya menuntaskan butir 4 sampai 6, tanpa `OpenWrites`
  baru.
- **`OpenDone` tidak ada** (dengan atau tanpa `OpenedAt`): dianggap tidak
  dibuka oleh jalan ini. `OpenedAt` dihapus, lalu perilaku 5b-3c hari ini:
  `read_only` OFF dipasang ulang, dan cabang karantina tetap berjalan bila
  calon kunci terbaca bisa ditulis. Ini arah yang aman, juga bila M dibuka
  di luar agent (root atau akun SUPER dengan SQL) sesudah kandidat membuka.
- `Claimed` ditulis hanya bila sewa benar-benar hilang. **Sewa hilang**
  dinilai agent dari sesi sewanya yang hidup, tidak pernah dari id yang
  tersimpan (Mn-b pemeriksaan ulang 5): sewa dipegang hanya bila agent ini
  punya sesi sewa yang dipin dan masih hidup, dan pada sesi itu
  `IS_USED_LOCK('dbp-sewa-<nomor>') = CONNECTION_ID()`. NULL, galat, sesi
  yang tidak ada (agent baru menyala), atau ping yang gagal berarti
  "hilang". MySQL memakai ulang id sambungan sesudah menyala ulang, jadi
  `LeaseConn` di berkas tidak pernah dipakai untuk keputusan ini. Bila agent masih memegang
  sewa (misalnya CLI yang mati di tengah), kunci kembali ke keadaan "belum
  diklaim" dengan teks 5b-3c yang ada, dan tombol panel tetap bekerja
  (Mn1).

Yang ditinggalkan crash atau gangguan di setiap titik:

| Titik | Keadaan | Sesudahnya | Dua master? |
|---|---|---|---|
| Agent mati sebelum 1 | M terkunci, sewa hilang | `Claimed` (agent menyala ulang), P400; Ulangi atau `unlock-master` | Tidak: M tetap terkunci |
| Agent mati antara 1 dan 2 | M terkunci, `OpenedAt`, sewa hilang | `OpenedAt` dihapus, `Claimed`, P400 | Tidak: M tetap terkunci; kandidat boleh membuka |
| Sesi sewa diputus antara 1 dan 2, agent hidup (Mn5) | M terkunci, `OpenedAt` | `OpenWrites` gagal (U-D14); `OpenedAt` dihapus, `Claimed` (sesi sewa putus), P400 | Tidak: sama |
| Di tengah 2 (`super_read_only` OFF, `read_only` ON) | M setengah terbuka, tanpa `OpenDone` | Dikunci lagi; `Claimed` bila sewa hilang, P400 | Tidak: kandidat menuntut kedua bendera ON |
| Agent mati antara 2 berhasil dan 3 | M bisa ditulis, `OpenedAt` tanpa `OpenDone`, sewa hilang | Dibaca "tidak dibuka": M dikunci lagi, `Claimed`, P400; pekerjaan panel tidak pernah melaporkan berhasil. Jalan keluar: `unlock-master` (atau Ulangi, yang menolak dengan P306 bila M sempat ditulis) | Tidak: selama jendela itu bendera OFF dan kandidat menolak |
| Antara 3 dan 5 | M bisa ditulis, `OpenDone`, tanda `-u` atau `nobody` | Tidak dikunci ulang; `nobody` diulang bila perlu, berkas dihapus | Tidak: bendera M OFF |
| Antara 5 dan 6 | M bisa ditulis, tanpa berkas, tanda `-u` mungkin tertinggal | Aturan "tanda tertinggal" (P418) | Tidak: sama |
| CLI mati antara 1 dan 2 (Mn5) | M terkunci, `OpenedAt`, `nobody` sudah tertulis, sewa mungkin masih dipegang agent | `OpenedAt` dihapus; sewa dipegang: kunci belum diklaim seperti sebelumnya; sewa hilang: `Claimed`, P400. `unlock-master` bisa dijalankan lagi | Tidak: tanda `nobody` membuat kandidat menolak |
| CLI mati antara 2 berhasil dan 3 | M bisa ditulis, `OpenedAt` tanpa `OpenDone`, `nobody` sudah tertulis | Dikunci lagi (arah aman); `unlock-master` dijalankan lagi | Tidak: sama |
| CLI mati antara 3 dan 5 | M bisa ditulis, `OpenDone` | Agent menuntaskan butir 4 sampai 6 | Tidak |

Tidak ada M yang dikunci ulang sesudah pekerjaannya dilaporkan berhasil:
laporan berhasil datang sesudah butir 5, dan berkas ber-`OpenDone` tidak
pernah dipasang ulang (Mn2). M yang dikunci ulang di baris "antara 2 dan 3"
tidak pernah dilaporkan terbuka, dan teksnya (P400, atau teks 5b-3c bila
sewa masih dipegang) benar.

Penjaga yang ditolak (a) sampai (c) tetap menjalankan cabang karantinanya:
bila calon kunci terbaca bisa ditulis, M dikarantina, seperti hari ini.
Karantina adalah arah yang aman.

Untuk 3: tidak berubah (berkas kunci ada berarti ditolak). Untuk 5:
`setReadOnly{off}` ditolak di peran apa pun selama berkas kunci kandidat
berdiri (P400, P401 atau P402 menurut keadaannya; jalan keluarnya
`unlock-master`).

**CLI `unlock-master` dengan kunci kandidat, di peran apa pun (I4, N1).**
CLI adalah proses lain dan tidak memegang sesi sewa, jadi ia tidak pernah
bergantung padanya.

1. Tanda buka-kunci (R213, P386 bila dipegang), lalu flock, lalu keadaan
   dibaca: diklaim bila (a), `Claimed`, klaim dipegang, atau sewa tidak
   terbukti masih dipegang agent. CLI tidak punya sesi sewa, jadi ia
   menilai dari luar: sewa dianggap hilang bila
   `IS_USED_LOCK('dbp-sewa-<nomor>')` bukan `LeaseConn`, **atau** waktu
   mulai MySQL sekarang (`NOW() - Uptime`) berbeda dari `LeaseStart` lebih
   dari beberapa detik (id sambungan dipakai ulang sesudah MySQL menyala
   ulang), atau bacaannya NULL atau galat. Ragu berarti "diklaim", jadi
   P404 dicetak. Bila diklaim: CLI
   menulis `Claimed` bila belum, melepas flock, mencetak **P404** di depan
   pertanyaan yang ada untuk peran itu (C9 di master, P174/P177 di peran
   lain), dan bertanya. Bila tidak: pertanyaan yang ada seperti hari ini.
   Tidak ada pertanyaan yang ditunggu sambil memegang flock.
2. Sesudah "ya", flock diambil lagi dan keadaan dibaca ulang; bila berubah
   (kunci hilang, kunci lain), perintah berhenti dengan teks yang ada dan
   keluar 1.
3. **`nobody` lebih dulu** (lewat `liftGate` yang ada, karena M masih
   terkunci). Tidak ada akun `dbpanel_repl` di M (`errNoReplAccount`):
   dianggap selesai, karena tanda tidak mungkin ada (m2). Sebelum
   mengangkat, CLI membaca `performance_schema.metadata_locks`: kunci
   backup dipegang berarti tidak mengangkat sama sekali dan langsung
   **P413** dengan pemegangnya (6.10 S4); bendera tetap `1 1`. Pernyataan
   mengikuti aturan S (6.10). Gagal lain: **P413**, lalu ke butir 6.
   Pemasangan kembali `super_read_only` yang tetap gagal sesudah 60 detik:
   **P426** menggantikan P413 (6.10 S5), lalu ke butir 6 seperti P413.
4. **Klaim harus bebas**: `IS_FREE_LOCK('dbpanel_promote_claim') = 1` (NULL
   atau galat dihitung "tidak bebas", m2). Dipegang: CLI menunggu sampai 30
   detik (kandidat yang sedang di tengah jalan membaca `nobody` dan
   melepas klaim dalam beberapa detik). Masih dipegang: **P414**, lalu ke
   butir 6.
5. `OpenWrites` (di master) atau hapus berkas kunci (di peran lain). Di
   peran selain master, menghapus kunci yang diklaim juga menulis E2
   (`former-replica`, sebab P392d), jadi membukanya lewat panel sesudah itu
   butuh `set-role master` (I4). Di master, butir ini mengikuti "Urutan
   pembukaan" di atas (`OpenedAt` dulu, berkas dihapus sesudah
   `OpenWrites`). Agent M melihat berkas kunci hilang dan menutup sesi
   sewanya bila masih ada, kecuali tanda masih `-u` (aturan "tanda
   tertinggal").
6. **Jalan terakhir: buka paksa** (C1 pemeriksaan ulang 2). Hanya bila
   butir 3 atau 4 gagal. Dengan `--ya`, CLI tidak menawarkannya: ia keluar
   1 dengan P413 atau P414, yang menyebut bahwa jalan terakhir ada bila
   perintah dijalankan tanpa `--ya`. Tanpa `--ya`, CLI mencetak **P417** dan
   meminta root mengetik persis `buka paksa`; tidak ada flag yang
   melewatinya (keputusan perancang: jalan ini hanya untuk manusia di
   depan terminal). P417 menyebut:
   - apa yang harus sudah dipastikan root: setiap server dengan server_uuid
     kandidat **mati, atau agentnya sudah dihentikan**, dan tidak bisa
     ditulis (`1 1`) bila masih menyala;
   - siapa yang menahan: pemegang tanda klaim (id sambungan, `user@host`
     dari PROCESSLIST M sendiri) dan, bila `nobody` gagal, sebabnya serta
     pemegang kunci backup bila ada (dari `performance_schema`);
   - apa yang terjadi sesudahnya (di bawah).
   Sesudah `buka paksa`: flock diambil lagi dan keadaan dibaca ulang
   (berubah: berhenti, keluar 1). Lalu **pagar klaim** (I1 pemeriksaan
   ulang 3), tanpa pernah menunggu:
   - klaim bebas: CLI sendiri mengambil `GET_LOCK('dbpanel_promote_claim', 0)`
     pada sambungannya dan memegangnya sampai `OpenWrites` selesai; gagal
     mengambil (ada yang lebih cepat): berhenti dengan P414, keluar 1;
   - klaim dipegang: harus sambungan yang **sama** (id dan `user@host`)
     dengan yang ditampilkan P417; lain: berhenti dengan P414, keluar 1.
   Lalu butir 5 tanpa menuntut `nobody`, dan sesudah `OpenWrites` klaim
   dilepas. Kejadian ini dicatat di log agent dan di berkas
   `promote-forced` (waktu, pemegang, apakah `nobody` tertulis). Berkas itu
   hanya catatan: tidak pernah dibaca untuk keputusan dan tidak pernah
   dihapus agent; bila kelak dibaca, ia memakai aturan kepercayaan berkas
   pin (Mn3).

   Mengapa pagar ini tidak meninggalkan celah: `GET_LOCK` dengan batas 0
   adalah satu langkah atomik di MySQL, dan pemeriksaan serta pengambilan
   terjadi di bawah flock tepat sebelum `OpenWrites`. Begitu CLI memegang
   klaim, kandidat mana pun gagal di butir 4 (tidak bisa mengklaim), dan
   kandidat yang sudah di butir 5 sampai 8 gagal di pemeriksaan "klaim
   milik sendiri" butir 8. Kandidat yang dimulai **Ulangi** selama root
   membaca dan mengetik juga tertahan: bila ia mengambil klaim lebih dulu,
   pemegangnya berbeda dari yang ditampilkan P417 dan CLI berhenti. Yang
   tersisa hanya pemegang yang sudah ditampilkan P417 dan tidak dihentikan
   root (R-D10).

**Tanda tertinggal sesudah buka paksa atau `nobody` yang gagal (m4).**
Bila M terbuka sementara tanda masih `-u`, agent M menulis `nobody` lagi
setiap 30 detik (tanpa pengangkatan, karena M bisa ditulis) sampai
berhasil, dan mencatat peringatan **P418** di log dan status (panel
menampilkannya di halaman server). Setiap percobaan mengikuti aturan S
(6.10): di bawah kunci backup ia gagal dalam sekitar 10 detik dan tidak
meninggalkan pernyataan yang mengantre. Tanda `-u` yang mendarat
terlambat di M yang bisa ditulis (hanya mungkin bila 6.10 S3 berlaku)
masuk aturan ini juga.

**Tanda `-u` tanpa berkas kunci, apa pun benderanya (I2 pemeriksaan
ulang 6).** Aturan yang sama berlaku untuk M yang **baca-saja** bila tanda
`-u` berdiri dan tidak ada berkas kunci bernomor itu. Ini hanya bisa
terjadi lewat pernyataan `LockWrites` yang terlambat dari `lockForPromote`
yang gagal (6.10 S3). Keadaan itu tampak seperti kunci yang diterima
kandidat bernomor itu. Agent menulis `nobody` setiap 30 detik (dengan
pengangkatan dan S4, karena M baca-saja). Selama tanda itu berdiri, setiap
jalan pembukaan menolak dengan **P418a**: panel, `unlockPromote`, CLI
`unlock-master` dengan `--ya`, dan saran S3. Jalan keluarnya hanya
`unlock-master` tanpa `--ya`: `nobody` lebih dulu, lalu P413 dan P417 bila
gagal, dengan syarat P417. Pembacaan agent memakai tanda dan berkas
kunci, bukan bendera. Pendeteksinya membaca tanda dan berkas kunci di
bawah flock berkas kunci (Mn-e pemeriksaan ulang 7), seperti penjaga tanda
tertinggal (Task 10, F11): `lockForPromote` menulis `-u` sebelum berkas
kunci dan memegang flock sepanjang itu, jadi kunci yang sedang dipasang
tidak pernah terbaca sebagai tanda tertinggal. Karantina tetap tidak
diperiksa.

Selama tanda masih `-u`: sewa tetap
dipegang sampai `nobody` tertulis ("Urutan pembukaan" butir 5), walau
berkas kunci sudah dihapus; setiap jalan lain yang membuat M baca-saja
(`lockForPromote`, `mysql.setReadOnly{on:true}`, CLI `lock-master`)
serta yang menjadikannya replika (`mysql.configure{role:replica}`, masuk
bangun ulang) menulis `nobody` atau tanda barunya dulu, dan menolak bila itu
gagal (P416 untuk `lockForPromote`, P418 untuk yang lain; Mn5). Karantina
tidak diperiksa: ia membuat M baca-saja selamanya. SQL tangan oleh root
tidak bisa diperiksa agent; di sana pemeriksaan set GTID kandidat (P306)
menjadi pagar cadangan: M yang sudah menerima tulisan sesudah dibuka
membuat kandidat menolak. Mengapa kandidat tidak bisa
membuka kemudian: aturan pembukaan pertama dan penuntasan menuntut kedua
bendera M ON. Selama tanda tertinggal, M tidak pernah dikunci lagi oleh
jalan dbpanel kecuali dikarantina. Bila tetap terkunci lewat pernyataan
yang terlambat (6.10 S3), tanda itu dibersihkan dulu dan tidak ada jalan
yang membukanya sebelum itu (P418a). Kandidat yang agentnya dihentikan juga tidak punya pembukaan yang
sedang berjalan; sesudah menyala, ia hanya membuka lewat aturan penuntasan,
yang membaca M lagi (bendera OFF: menolak).

**Mengapa buka paksa tidak menjadi jalan baru ke dua master.** Agent
kandidat memegang tanda klaim pada sambungan miliknya sendiri. Bila agent
di setiap server dengan server_uuid kandidat sudah berhenti, sambungannya
tertutup, jadi sambungan yang masih memegang klaim bukan agent kandidat
yang berjalan, dan pagar klaim di atas menahan kandidat yang datang
kemudian. Sisa **R-D10**: pemegang klaim yang ditampilkan P417 adalah
agent kandidat yang masih berjalan (root tidak menghentikannya), yang lolos
butir 8 sebelum M terbuka, karena `nobody` gagal dan bendera M masih ON.
Butuh root yang melanggar langkah P417 yang diketiknya sendiri.

**Mengapa pembatalan root tidak bisa berbalapan dengan kandidat (N1).**
Kandidat memegang klaim sejak butir 4 sampai pernyataan pembukanya selesai,
dan tepat sebelum membuka ia membaca ulang klaim dan tanda pada sesi klaim
(butir 8). CLI menulis `nobody` dulu, lalu menuntut klaim bebas.

- Kandidat masih memegang klaim saat CLI memeriksa: CLI menunggu; kandidat
  yang sampai di butir 8 membaca `nobody` dan batal. Masih dipegang: P414
  dan jalan terakhir (butir 6), yang hanya aman bila kandidat sudah
  dihentikan.
- Kandidat mengambil klaim sesudah CLI memeriksa: pembacaannya terjadi
  sesudah `nobody`, jadi ia batal.
- Kandidat sudah membuka (klaim sudah dilepas sesudah pembukaan): CLI
  lolos, tetapi server itu sudah bisa ditulis. Ini yang ditangkap
  pemeriksaan root di P404 (server dengan server_uuid itu yang bisa ditulis).
- Kandidat berhenti lama (VM dijeda, agent macet) sambil memegang klaim:
  sesi klaim tetap hidup di M, CLI menolak (P414). P414 dan P417 melarang
  memutus sesi itu atau membuka paksa kecuali agent di server pemegang
  sudah dihentikan atau server itu mati. Mencocokkan alamat di PROCESSLIST
  dengan server bergantung pada root mengenali host di balik alamat itu
  (NAT atau proxy bisa menyesatkan); karena itu P417 menyuruh menghentikan
  agent di **setiap** server dengan server_uuid kandidat, bukan hanya di
  host yang tampak sebagai pemegang (m1).
- **Sisa yang sempit (R-D9):** kandidat dibekukan tepat di antara
  pernyataan terakhirnya ke M di butir 8 dan pernyataan pembuka di dirinya
  sendiri (beberapa mikrodetik kode), **dan** sesi klaimnya di M berakhir
  selama beku (MySQL M menyala ulang, yang menutupnya seketika; jaringan
  putus lalu MySQL M menutupnya, baru sesudah berjam-jam, U-D2; atau root memutusnya atau memakai buka paksa melanggar P414/P417),
  **dan** root lalu menjawab "ya" tanpa bisa memeriksa server itu. Setelah
  dicairkan, kandidat membuka tanpa membaca M lagi. Tidak bisa ditutup
  tanpa pagar di dua server sekaligus.

**Kandidat yang mati atau tidak terjangkau.** Agent yang mati tidak punya
pembukaan yang sedang berjalan: pembukaan hanya berjalan di dalam pekerjaan
`mysql.promote`, dan sesudah menyala ulang agent baru membuka lagi hanya atas
perintah panel, lewat aturan penuntasan yang membaca M lagi (dan menolak
`nobody` atau bendera OFF). Jadi untuk server yang mati (mesin mati, MySQL
dan agent berhenti), memutus sesi klaimnya lalu menjawab "ya" aman. Untuk
server yang **hidup tetapi tidak terjangkau**, root tidak boleh memutus
klaimnya atau menjawab "ya" sebelum memastikan, lewat konsol atau penyedia
mesinnya, bahwa agent di sana berhenti atau mesinnya mati; P404 dan P414
menyebut ini. Bila tidak bisa memastikan, M tetap terkunci (aman) sampai
bisa.

Sesi klaim kandidat yang mesinnya mati mendadak atau jaringannya putus
**tetap ada di M berjam-jam** (U-D2: tidak bisa diukur; keepalive dan
`wait_timeout` berjam-jam). Selama itu:
- `lockForPromote` menolak (P416a);
- `unlock-master` menolak (P414);
- **Ulangi** dari kandidat lain gagal mengklaim (P398).

Rancangan tidak pernah menunggu sesi itu hilang sendiri. Jalan keluarnya
yang disebut P414 dan P416a: sesudah memastikan server itu mati atau
agentnya berhenti, root memutus sesinya (`KILL <id>` sebagai root MySQL di
M). Bila sesi itu terus muncul, pakai buka paksa (P417). Sesi sewa tidak
terkena: agent M tersambung ke MySQL di mesinnya sendiri, jadi sesi sewa
berakhir bersama proses agent (sambungannya ditutup kernel) atau bersama
MySQL. Agent M yang macet tetapi masih hidup memegang sewa. Arahnya aman:
kandidat batal sesudah 20 detik (P398), lalu **Ulangi** atau
`unlock-master`.

**Apa yang diperiksa root sebelum menjawab "ya" (C3).** Alamat kandidat di
berkas kunci dipilih panel dan bisa palsu (AG2-2). Yang menentukan adalah
`CandidateUUID`: hanya server dengan server_uuid itu yang lolos aturan
pembukaan pertama untuk kunci ini. P404 karena itu:

- menyebut server_uuid kandidat dari berkas kunci, bukan alamat sebagai
  sesuatu yang dipercaya;
- mencetak daftar host yang pernah dicatat agent M sebagai replikanya
  (`seenHosts`, `ReadableAt`), ditandai "dicatat agent server ini";
  alamat kandidat dari panel dicetak terpisah sebagai "alamat yang
  disebut panel, belum tentu benar";
- menyuruh root masuk sendiri ke **setiap** server yang mungkin kandidat
  (bukan lewat alamat dari panel), mencocokkan `hostname`, menghentikan
  agent di server dengan server_uuid itu (`sudo systemctl stop
  dbpanel-agent`), lalu menjalankan
  `SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only;`.
  Jangan buka bila **ada** server dengan server_uuid itu yang bisa ditulis
  (`0` di salah satu angka). Satu server yang menjawab `1 1` tidak
  membuktikan apa pun: server palsu bisa menyalin server_uuid.

Ini tetap keputusan root; yang tidak bisa dijamin: server dengan server_uuid
itu yang tidak pernah dicatat agent M dan tidak dikenal root (R-D8).

**A1 tertutup untuk kunci yang tidak diklaim.** Selama M memegang sewa,
tidak ada kandidat yang lewat butir 6, jadi CLI yang membuka M tidak
berbalapan dengan siapa pun; `nobody` lebih dulu dan pemeriksaan klaim
bebas menutup jendela milidetik A1 juga bila sesi sewa putus tepat saat itu.
Untuk kunci yang diklaim, keputusan pindah ke root dengan pagar di atas dan
sisa R-D9. P386 tetap untuk tanda buka-kunci yang dipegang sambungan lain.

### 6.5 Urutan kunci dan tanda

| Pelaku | Urutan |
|---|---|
| Agent M, jalan pembukaan | `promoteMu` → tanda buka-kunci (`GET_LOCK` 0) → flock → klaim dibaca → `OpenWrites` pada sesi sewa → `nobody` tanpa pengangkatan → lepas sewa |
| Agent M, penjaga sewa | flock (coba) → tulis `Claimed` → lepas sewa |
| Agent M, `lockForPromote` | `promoteMu` → flock → sewa (`GET_LOCK` 0) → tanda `-u` → `LockWrites`; `liftGate` hanya di cabang 5b-3c yang langka |
| CLI `unlock-master` | tanda buka-kunci (`GET_LOCK` 0) → flock → `liftGate` (`nobody`) → klaim dibaca → `OpenWrites` |
| CLI `lock-master` | flock → `liftGate` (tidak berubah) |
| Agent kandidat | tanda buka-tulis di kandidat (`GET_LOCK` 0) → klaim di M (`GET_LOCK` 0) → baca M → buka di kandidat → lepas klaim |

**Tidak ada kebuntuan.** Setiap kunci bernama MySQL diambil dengan batas 0
(tidak pernah menunggu). Kunci berkas di M diambil dalam urutan flock lalu
`liftGate` di semua jalan yang disebut tabel ini. Satu jalan 5b-3c memakai
urutan terbalik: akhir bangun ulang menulis `nobody` selagi pengangkatan
bangun ulang dipegang (M11). Di sana tidak ada kunci kandidat (server
dikarantina dan berkas kunci sudah dihapus), jadi penjaga sewa tidak
berjalan. Pelaksana memastikan jalan itu tidak pernah bertemu jalan
pembukaan yang menunggu flock; bila bertemu, ia mengikuti urutan flock lalu
`liftGate`. `promoteMu` (dalam proses) selalu sebelum keduanya. Penjaga sewa
tidak memegang apa pun saat mencoba flock dan tidak menunggu. Satu-satunya
penantian baru adalah 20 detik kandidat menunggu sewa dilepas, dan itu
polling dengan batas; habis waktunya berarti batal.

**Urutan yang saling menyela** (kandidat B, master M):

- M membuka lebih dulu (sewa dipegang, klaim bebas): `OpenWrites` pada sesi
  sewa, `nobody`, sewa dilepas, berkas kunci hilang. B yang lalu membaca
  sewa bebas membaca bendera OFF atau `nobody` dan batal.
- B mengklaim lebih dulu: penjaga sewa atau jalan pembukaan menulis
  `Claimed` dan melepas sewa; M tidak pernah membuka sendiri.
- MySQL M atau agent M menyala ulang di tengah: sesi sewa hilang, M tidak
  membuka sendiri lagi (`Claimed`, sebab `sesi sewa putus` atau `agent
  menyala ulang`). B boleh lanjut bila semua bacaannya lolos; bila B sudah
  batal, **Ulangi** atau `unlock-master`.
- Root membatalkan saat B di tengah: lihat "Mengapa pembatalan root tidak
  bisa berbalapan" di atas.

### 6.6 Versi campuran

| Master lama | Kandidat | Yang terjadi | Dibanding hari ini |
|---|---|---|---|
| baru | baru | Bagian 6.2 sampai 6.4 | |
| baru | 5b-3c | Kandidat membaca `-u` sebagai tanda rusak: P307, tidak ada yang dibuka | Lebih ketat (hari ini kandidat itu membuka) |
| baru | sebelum 5b-3c (tidak membaca tanda) | Kandidat tidak mengklaim dan membuka seperti hari ini; M tidak melihat klaim dan boleh membuka sendiri (AG2-2 terbuka untuk pasangan ini; R-D3) | Sama (M1) |
| 5b-3c | baru | Bentuk 62 karakter: pembukaan pertama ditolak (**P408**); penuntasan dengan catatan bernomor sama diterima | Lebih ketat |
| sebelum 5b-3c (tanpa tanda) | baru | P384 seperti hari ini | Sama |
| 5b-3c | 5b-3c | Tidak berubah (AG2-2 terbuka; R-D3) | Sama |
| baru, kunci dipasang agent lama sebelum diperbarui | apa pun | Berkas tanpa `ClaimRule`: M tidak membuka sendiri (P401); karantina tetap bila calon bisa ditulis | Lebih ketat; jalan keluarnya `unlock-master` |

Panel tetap menahan promote terencana selama versi agent berbeda (baris
"Versi agent"), jadi operator jujur tidak sampai ke baris 2 sampai 4.

### 6.7 Penolakan layanan lewat tanda klaim

Siapa pun dengan login MySQL di M (sandi `dbpanel_repl`, akun aplikasi)
bisa memegang `dbpanel_promote_claim`, dan pemegang `dbpanel_repl` bisa
memegang `LOCK INSTANCE FOR BACKUP` (BACKUP_ADMIN), lalu menyambung lagi
setiap kali diputus.

- Memegang klaim **sebelum** promote: `lockForPromote` menolak (P416); M
  tidak dikunci.
- Memegang klaim **sesudah** M dikunci: M menyimpan `Claimed`, melepas
  sewa, dan tidak membuka sendiri. Kandidat yang sah tidak bisa mengklaim
  (P398). Pemalsu juga bisa mengambil nama sewa sesudah M melepasnya
  (P398 dengan sebab "kunci sewa … masih dipegang sambungan id %s").
- Memegang kunci backup: setiap tanda (GRANT) di M gagal (U-D9).
  `lockForPromote` menolak sebelum mengunci (P416c dengan pemegangnya; M
  tidak dikunci). `nobody` di `unlock-master` tidak mengangkat dan gagal
  seketika (P413 dengan pemegangnya). `nobody` sesudah pembukaan dicoba
  lagi setiap 30 detik (P418). Alat cadangan sungguhan memegang kunci yang
  sama selama menyalin, jadi promote terencana ditolak selama cadangan
  berjalan; itu sama seperti hari ini.

Gagal aman: tidak ada yang terbuka. `super_read_only` M yang terkunci
tidak pernah diturunkan selagi kunci backup terlihat, dan tidak ada
pernyataan yang mendarat sesudah kegagalannya dilaporkan (6.10). Jalan keluar yang selalu bekerja:
`sudo dbpanel agent unlock-master` di M **tanpa `--ya`**, yang sesudah P413
atau P414 menawarkan jalan terakhir **buka paksa** (6.4 butir 6, P417).
Jalan itu tidak bergantung pada pemegang mana pun, jadi menyambung ulang
tidak menghalanginya. Memutus pemegang (`KILL <id>` sebagai root MySQL di
M) tetap disebut P414 sebagai jalan pertama yang lebih ringan. Di luar
kunci kandidat dan `lockForPromote`, klaim tidak dibaca siapa pun.

### 6.8 AG2-5: replika yang menolak login saat kunci dipasang

Diputuskan (revisi 2, M10; pertanyaan pemilik 3): **ditolak saat
mengunci, sebelum master dikunci.** Hari ini `readReachableAt` membuang dari
daftar `Readable` setiap replika yang tidak terbaca, termasuk yang menjawab
sebagai MySQL lalu menolak login atau pembacaan. Revisi 1 memasukkannya ke
daftar dan menahan kunci sesudahnya; pemeriksaan menunjukkan itu membuat
master terkunci dengan jalan keluar yang berat. Kini:

- Tidak menjawab salam MySQL (tidak terjangkau): dibuang seperti hari ini.
  Pembukaan nanti memeriksanya lagi seperti hari ini.
- Menjawab (salam atau paket galat MySQL, `ServerAnswered`) tetapi login,
  TLS, atau pembacaan gagal: `lockForPromote` **menolak sebelum
  `LockWrites`** dengan **P405**. Master tidak pernah dikunci, tidak ada
  berkas kunci, tidak ada tanda. Panel menampilkan P405 sebagai alasan
  promote gagal; tidak ada yang perlu dibuka.
- Bila replika berubah menjadi "menjawab tetapi menolak" sesudah kunci
  dipasang, perilaku hari ini berlaku (pembukaan membacanya ulang; aturan
  5b-3c tidak berubah). **P406** tidak dipakai lagi (nomornya dibiarkan
  kosong agar urutan tetap).

Jalan keluar P405: memperbaiki login `dbpanel_repl` ke server itu (sandi
atau TLS) lalu menekan **Promote** lagi; atau, yang selalu bekerja seperti
diketik, `sudo dbpanel agent forget-replica <host persis seperti di teks>`
di master bila server itu tidak lagi dipakai, lalu **Promote** lagi. Master tetap bisa ditulis sepanjang
waktu.

### 6.9 Aturan 5b-3c yang berubah dan yang tetap

**Berubah**

- 5.1 bentuk tanda kunci: `-u`; bentuk 62 karakter hanya dibaca.
- 5.2 aturan pembukaan pertama dan aturan penuntasan: diganti "Aturan
  pembukaan kandidat" (6.2); bentuk lama pada pembukaan pertama: P408.
- 5.3 butir 1: kunci sewa, tanda `-u`, `ClaimRule`, `LeaseConn`. Butir 2
  dan 7: pemeriksaan (a) sampai (d), `OpenWrites` pada sesi sewa. Butir
  baru: penjaga sewa.
- 5.4: tidak berubah; promote terencana tidak mengangkat `super_read_only`.
- Teks pembacaan terakhir (R209) yang tercetak sesudah kandidat membaca
  sewa bebas (6.2 butir 6 dan sesudahnya) tidak boleh menjanjikan bahwa
  panel membuka kunci master: saat itu M sudah diklaim. Teks seperti itu
  memakai kalimat jalan keluar **P422** sebagai ganti kalimat jalan
  keluarnya sendiri. Yang diketahui: P370 (`textBootChangedLast`) menjadi
  **P421**, dengan kalimat jalan keluarnya sendiri (Ulangi tidak bisa
  menuntaskannya). P385 (`textMarkerAbsentLast`) tidak bisa tercetak sesudah klaim
  (klaim butuh tanda `-u`, P385 berarti tidak ada tanda), jadi tidak
  berubah. Pelaksana memeriksa teks pembacaan terakhir lainnya dan
  memasang P422 bila ada yang menjanjikan pembukaan oleh panel. Teks yang
  tercetak sebelum sewa terbaca bebas (butir 4 dan 5, P398) tidak berubah:
  saat itu M bisa masih memegang sewa.
- Kalimat model kunci (5b-3c bagian 7), tambahan: "Kandidat membuka tulis
  pertama kali hanya sesudah membaca kunci sewa master lama bebas; master
  lama hanya membuka dirinya sendiri lewat sesi yang memegang sewa itu
  tanpa putus, jadi sesudah sewa bebas ia tidak pernah membuka dirinya
  sendiri lagi."

**Tetap**

- Urutan `promoteMu` → tanda buka-kunci → flock di agent dan CLI (R213), dan
  P386/P387 untuk tanda buka-kunci yang dipegang.
- Nomor kunci, daftar nomor terpakai (selain batas, bagian 10), waktu nyala
  dan kunci start, penggantian nomor, catatan hidup, `checkResume`, aturan
  1a, bit karantina, `guardQuarantined`, aturan sesudah-muat (C7b), langkah
  tanda di setiap `set-role master`, AG-4 (P312, P313).
- Promote darurat dan semua jalurnya.

### 6.10 Pernyataan yang tertahan kunci MySQL (aturan S, U-D9)

**Yang diukur (U-D9, U-D10, mysqld 8.0.46).** Dengan
`LOCK INSTANCE FOR BACKUP` dipegang sesi lain dan tidak ada pernyataan
lain yang mengantre:
- pengangkatan (OFF) dan pemasangan kembali (ON) `super_read_only` selesai
  seketika;
- `OpenWrites` selesai dalam 4 ms;
- penulisan tanda lewat `markPromote` yang ada gagal sesudah 10,006 detik
  dengan errno 1205 (sesinya memakai `lock_wait_timeout = 10`); bendera
  `1 1`, tidak ada tanda, tidak ada yang tertinggal.

Bahayanya: GRANT yang ditinggalkan kliennya (konteks dibatalkan) tetap
"Waiting for backup lock" di server. Pemasangan kembali yang datang
sesudahnya gagal dengan 1205 sesudah `lock_wait_timeout`-nya sendiri, jadi
bendera tinggal `read_only` ON dan `super_read_only` OFF. Begitu kunci
backup dilepas, GRANT itu **mendarat**, sesudah jalannya melaporkan gagal.
`KILL QUERY` dari sesi admin mengakhiri pernyataan yang menunggu dengan
errno 1317, dan sesinya tetap bisa dipakai. `performance_schema` menyala
dan instrumen `wait/lock/metadata/sql/mdl` aktif secara bawaan;
`metadata_locks` menunjukkan `BACKUP LOCK`/`SHARED`/`GRANTED` beserta sesi
pemegangnya.

**Diukur pada kode hari ini dengan pernyataan kedua yang mengantre (U-D9f,
U-D9g).** `markPromote("dbp-nobody")` lewat `liftGate`, kunci backup
dipegang `dbpanel_repl`:
- (f) sesi aplikasi ber-SUPER mengirim `CREATE DATABASE` 2 detik setelah
  pengangkatan;
- (g) GRANT yang dikirim saat kedua bendera **ON**, lalu ditinggalkan
  kliennya, sudah mengantre.

Keduanya hasilnya sama: jalannya makan sekitar 40 detik (GRANT 1205 pada
10 detik, lalu pemasangan kembali menyerah pada `restoreTimeout` 30 detik).
Ia kembali dengan `read_only` ON dan `super_read_only` OFF, dan pemasangan
kembali masih mengantre ("Waiting for global read lock"). Sesudah
`UNLOCK INSTANCE` bendera menjadi ON/ON. Tetapi lebih dulu:
- (f) **DDL aplikasi itu berjalan di master yang terkunci** (database
  dibuat);
- (g) **tanda `dbp-nobody` dari GRANT yang ditinggalkan mendarat** sesudah
  jalannya melapor gagal.

**Tidak terbukti**: bahwa hanya pernyataan yang masuk selama jendela yang
bisa mengantre. GRANT di (g) dikirim saat kedua bendera ON, tetap
mengantre, dan tandanya mendarat kemudian. Rancangan karena itu
menganggap **setiap pernyataan akun berhak bisa mengantre di belakang
kunci backup, apa pun benderanya**, sampai U-D17 (c) menunjukkan lain.

Kegagalan pemasangan kembali juga tidak pernah sampai ke pemanggil.
Ini **cacat produk yang sudah dipastikan**: `h, err := g.begin(...)`
membayangi hasil bernama `err` di `markPromoteOpt` (`A/promote_marker.go`
`:354`/`:360`) dan di `clearOrphanMarkerRows` (`:479`/`:485`). Bila
tandanya tertulis, pemanggil menerima nil padahal `super_read_only` OFF.
Di jalan CLI root, galatnya bahkan tidak dicatat (S6).

**Aturan S.** Berlaku di agent dan CLI, di jalan 5b-3c dan 5b-3d, untuk
setiap pernyataan yang bisa mengantre kunci metadata MySQL: GRANT dan
REVOKE tanda, `LockWrites`, pemasangan kembali `super_read_only`, dan
`OpenWrites`.

**Satu jalan untuk pembangun (pemeriksaan ulang 7).** Aturan S dibangun
sebagai dua pembantu saja. Setiap jalan memakainya; tidak ada jalan yang
mengirim pernyataan ini sendiri. Namanya usulan.

- `boundedExec(conn, admin, q, wait)` untuk setiap pernyataan di atas, juga
  yang tanpa pengangkatan (`LockWrites`, `OpenWrites`, GRANT di M yang
  bisa ditulis):
  1. `SET SESSION lock_wait_timeout = wait` (S1);
  2. pernyataan dikirim dengan konteks lebih panjang dari `wait` + 5
     detik;
  3. bila klien menyerah: `KILL QUERY` lalu dipastikan berhenti lewat
     sesi `admin` yang sudah terbuka (S2);
  4. bendera dan tanda dibaca ulang, dan hasilnya mengikuti keadaan
     sebenarnya (S2, S6).
- `liftedWrite(kind, stmts)` untuk setiap pengangkatan `super_read_only`
  (tanda, muat, clone, database yang dihapus, akun lokal), dengan urutan
  tetap:
  1. sesi admin dibuka; kunci pengangkatan dipegang;
  2. kedua bendera dibaca. Bukan ON/ON: tidak ada pemasangan kembali, dan
     langkah 6 sampai 7 dilewati (seperti hari ini);
  3. untuk tanda: kunci backup terlihat berarti tidak mengangkat; ditolak
     dengan pemegangnya (S4);
  4. pengangkatan dikirim lewat `boundedExec` (2 detik);
  5. pernyataan pekerjaan itu dikirim lewat `boundedExec` (tanda: 2
     detik);
  6. **pemasangan kembali lebih dulu, lalu penunggu di depannya
     diputus** (S5), dibatasi 5 detik;
  7. bendera diverifikasi. Belum `1 1`: P425, atau P425a ditambah eskalasi (P427)
     di server yang kandidatnya sudah master (S5). Kunci pengangkatan tetap
     dipegang, dan langkah 6 sampai 7 diulang;
  8. galat digabung ke hasil (S6).

Satu test per pembantu, dengan sambungan palsu, mencakup setiap cabang.
Test mysqld sungguhan U-D9h mencakup urutannya. Pasal S1 sampai S6 di
bawah merinci langkah-langkahnya.

- **S1. Batas di server.** Sesinya memasang `SET SESSION
  lock_wait_timeout` sebelum pernyataan:
  - GRANT dan REVOKE tanda: 10 detik (sudah ada di `markPromote`);
  - pemasangan kembali pada `liftHold.conn`: 5 detik per putaran (S5).
    **Belum ada hari ini**: sekarang hanya dibatasi `restoreTimeout` 30 detik di sisi
    klien;
  - pemasangan kembali di cabang gagal `liftGate.begin`: 5 detik, dengan
    urutan S5 (juga belum ada);
  - `LockWrites` di `ensureLocked`: 2 detik (6.3; **belum ada hari ini**:
    kolam sambungannya memakai bawaan satu tahun);
  - `LockWrites` di setiap jalan lain: `lockForPromote` (10 detik; **belum
    ada hari ini**, kolam bawaan satu tahun sambil memegang `promoteMu` dan
    flock), `mysql.setReadOnly{on}`, `mysql.configure{role:replica}`, CLI
    `lock-master` dan buka paksa yang gagal (P424): 10 detik;
    `holdCandidate` tetap 20 detik (5b-3c);
  - pengangkatan itu sendiri (`SET GLOBAL super_read_only = OFF`): 10
    detik, 2 detik untuk pengangkatan karantina dan akhir bangun ulang. Ia
    tidak mengambil kunci baca global dan diukur seketika di belakang
    kunci backup (U-D9a); di belakang pernyataan yang mengantre belum
    diukur (U-D17), jadi ia diperlakukan seperti yang lain;
  - GRANT dan REVOKE tanda **di bawah pengangkatan apa pun**: 2 detik,
    bukan 10. Jendela pengangkatan dibuat sependek mungkin (I1 pemeriksaan
    ulang 6, U-D9f): selama jendela itu akun ber-SUPER bisa menulis. Di M
    yang bisa ditulis (tanpa pengangkatan) tetap 10 detik;
  - `OpenWrites`: 10 detik.

  Batas konteks klien selalu lebih panjang dari `lock_wait_timeout`
  ditambah 5 detik, supaya server yang mengakhiri pernyataan lebih dulu.
- **S2. Tidak pernah ditinggalkan.** Bila klien tetap menyerah lebih dulu
  (konteks habis, agent berhenti, CLI disela), jalannya tidak langsung
  menutup sambungan. Sebelum melaporkan gagal dan sebelum melepas flock
  atau kunci pengangkatan:
  1. ia mengirim `KILL QUERY <id>` lewat sesi admin lain (id dibaca dengan
     `CONNECTION_ID()` sebelum pernyataan). Sesi admin itu dibuka **sebelum**
     pernyataan dan dibiarkan terbuka sampai jalannya selesai (agent: satu
     sesi admin tetap milik penjaga; CLI: sesi kedua yang dibuka bersama
     sesi kerjanya), karena satu slot cadangan CONNECTION_ADMIN di atas
     `max_connections` bisa sudah terpakai saat dibutuhkan;
  2. ia memastikan lewat `information_schema.PROCESSLIST` bahwa utas itu
     hilang atau `Sleep`. Langkah 1 dan 2 diulang setiap detik, paling
     lama 15 detik;
  3. bila masih belum pasti, ia mengirim `KILL <id>` dan memastikan utas
     itu hilang.

  Sesudah utas dipastikan berhenti, jalannya **membaca ulang** bendera
  dan tanda, dan teks yang dicetak mengikuti keadaan sebenarnya: pernyataan
  yang ternyata selesai tepat sebelum `KILL` dihitung berhasil (misalnya
  `nobody` tertulis: bukan P413), dan `OpenWrites` yang ternyata membuka
  mengikuti aturan `OpenDone` (6.4). Pola ini sama dengan jendela CLI
  `run-sql` 5b-3c. Jadi tanda tidak pernah mendarat sesudah kegagalannya
  dilaporkan, kunci yang terlambat tidak pernah mendarat sesudah flock
  dilepas, dan teks tidak pernah menyebut keadaan yang tidak ada.
- **S3. Bila tetap tidak bisa dipastikan** (sesi admin yang disiapkan
  pun putus): kegagalan dilaporkan seperti biasa, ditambah satu baris
  log. Pernyataan itu tetap berakhir di server pada `lock_wait_timeout`-nya
  sendiri (S1), jadi ia hanya bisa mendarat bila penahannya selesai dalam
  jendela itu (2 sampai 10 detik). Akibat yang mungkin, per pernyataan:
  - `nobody` yang terlambat: arah aman (kandidat menolak; dua tanda
    terbaca rusak dan ditolak);
  - `-u` yang terlambat: hanya di jalan `lockForPromote` yang sudah
    menolak, jadi M bisa ditulis; kandidat menolak karena bendera OFF, dan
    aturan tanda tertinggal (6.4, m4) menulis `nobody`;
  - REVOKE: hanya dikirim sesudah GRANT-nya berhasil, jadi yang terlambat
    hanya menuntaskan penggantian;
  - `LockWrites` atau pemasangan kembali yang terlambat: M menjadi
    baca-saja. **Tidak dibuka lagi begitu saja.** Bila tanda di M masih
    `-u` tanpa berkas kunci yang memakai nomor itu, keadaannya sama dengan
    kunci yang diterima kandidat bernomor itu (tanda cocok, kedua bendera
    ON, sewa bebas). Karena itu aturan tanda tertinggal (6.4) menulis
    `nobody` dulu, dan setiap jalan pembukaan menolak dengan **P418a**
    sampai itu tertulis. Tanpa tanda `-u` (tanda `nobody` atau tidak ada
    tanda), kandidat mana pun menolak, dan membukanya lagi lewat jalan
    biasa aman.
- **S4. Tidak mengangkat bila tanda pasti gagal.** Sebelum pengangkatan
  untuk tanda (`nobody` CLI, `nobody` karantina, penggantian tanda,
  akhir bangun ulang), jalannya membaca `performance_schema.metadata_locks`
  (`OBJECT_TYPE = 'BACKUP LOCK'`, `LOCK_STATUS = 'GRANTED'`) dan
  `threads.PROCESSLIST_ID`. Kunci backup terlihat: tidak mengangkat, gagal
  dengan pemegangnya:
  - CLI: P413 dengan akhiran pemegang;
  - `lockForPromote`: P416c;
  - karantina: hanya dicatat; penjaga mencoba lagi seperti hari ini.

  Ini aturan 5b-3c yang sama ("yang sudah terlihat akan membuat tulisan
  gagal diperiksa sebelum mengangkat"). Bila `performance_schema` tidak
  bisa dibaca, jalannya lanjut dengan S1 dan S2 saja: jalan keluar tidak
  boleh bergantung padanya.
- **S5. Pemasangan kembali lebih dulu, lalu penunggu di depannya diputus;
  dibatasi, terlihat, dan dieskalasi di karantina.** Pernyataan yang
  mengantre di belakang kunci backup bisa berjalan di master yang terkunci
  lewat jendela pengangkatan (U-D9f) atau mendarat kemudian (U-D9g). Ia
  juga menahan pemasangan kembali, karena memegang `GLOBAL` IX sambil
  menunggu. UD9g menunjukkan bahwa pernyataan akun berhak bisa mengantre
  walau kedua bendera ON. Apakah akun tanpa SUPER, termasuk `dbpanel_repl`,
  juga bisa (U-D17 b dan c) belum diukur. Aturan ini **tidak bertumpu
  padanya**: ia dianggap bisa, juga oleh pemegang kunci backup yang
  mengirim penunggu terus-menerus.

  Urutan, di setiap pengangkatan yang harus dipasang kembali:
  1. **Pemasangan kembali dikirim lebih dulu**: `SET GLOBAL
     super_read_only = ON` pada sambungannya sendiri, `lock_wait_timeout =
     5`, tanpa ditunggu. Permintaan `GLOBAL` S yang menunggu membuat
     permintaan IX yang datang sesudahnya mengantre **di belakangnya**
     (aturan antrean MDL yang sama dengan FTWRL; diukur di U-D9h (v)),
     jadi penunggu baru tidak bisa menyalip.
  2. Selama pemasangan kembali belum kembali, setiap 100 ms, lewat sesi
     admin S2: `KILL QUERY` untuk setiap sesi **penulis** yang memegang
     `GLOBAL` IX atau `COMMIT`, **berjalan maupun menunggu**
     (`LOCK_STATUS` `GRANTED` atau `PENDING`; I-2 pemeriksaan ulang 8).
     Daftarnya dari `performance_schema.metadata_locks` digabung dengan
     `threads`. Di server yang kedua benderanya ON sebelum diangkat, setiap
     pemegang IX seperti itu adalah tulisan yang masuk lewat jendela
     pengangkatan. Contohnya `UPDATE` atau `ALTER TABLE` borongan akun root
     yang mulai di jendela itu dan masih berjalan. **Daftar pengecualian,
     persis** (tidak ada yang lain yang dikecualikan):
     - sambungan agent atau CLI sendiri: sewa, tanda buka-kunci, klaim,
       penjaga, sesi admin, sesi pernyataan pengangkatan itu, dan
       pemasangan kembali;
     - utas `TYPE = 'BACKGROUND'`;
     - utas kanal replikasi (applier, worker, receiver);
     - sesi yang memegang kunci backup (`GRANTED`), beserta pernyataan
       berikutnya di sesi itu. Sesi ini hanya diputus lewat eskalasi di
       bawah, dan hanya bila yang menahan adalah kunci backup.

     Pernyataan root (misalnya FTWRL, `SET GLOBAL`, atau `UPDATE` borongan)
     **ikut diputus**; root mendapat galat 1317.
  3. Pemasangan kembali kembali (berhasil, atau 1205 sesudah 5 detik).
     Pemegang IX yang datang sesudah langkah 1 menunggu di belakang
     pemasangan kembali, jadi yang diputus terbatas pada yang sudah ada
     sebelumnya. Pernyataan yang sedang berjalan baru melepas IX sesudah
     pembatalannya (rollback) selesai. Untuk pernyataan yang sudah menulis
     banyak baris itu bisa makan waktu; selama itu P425/P425a menyebutnya
     "sedang dibatalkan".
  4. Bendera dibaca ulang. `1 1`: selesai.

  **Ditetapkan Task 9 terhadap gerbang mysqld sungguhan.** Definisi
  kumpulan yang diputus (langkah 2) adalah aturan di atas ditambah test
  gerbang U-D9h (12). Bila satu kasus gerbang tidak bisa lulus dengan
  aturan ini, pembangun **berhenti dan melapor** kepada pengendali. Ia
  tidak melonggarkan atau memperluas daftar pengecualian sendiri.

  Akibat bagi yang diputus:
  - pernyataan yang menunggu kunci backup atau `GLOBAL` belum berjalan;
    akibatnya hanya galat 1317 bagi kliennya;
  - pernyataan yang sedang berjalan dibatalkan: InnoDB mengembalikan
    barisnya, setelah waktu pembatalannya;
  - yang menunggu `COMMIT` sudah menulis barisnya. Transaksi InnoDB
    dibatalkan, tetapi baris tabel non-transaksional (MyISAM) **tetap
    tertulis**; baris itu masuk jendela pengangkatan (R-D11, Mn-b).

  **Belum `1 1` sesudah 5 detik.** Sebabnya bisa penahan yang
  dikecualikan (misalnya applier yang menunggu kunci backup di akhir
  bangun ulang), pernyataan yang masih dibatalkan, atau sesi admin yang
  putus:
  - Status dan log memuat **P425** saat itu juga, atau **P425a** di
    server yang dikarantina. Keduanya **menyebut penahannya** dari
    PROCESSLIST server itu sendiri: id sambungan, `user@host`, jenis
    pernyataan (kata pertamanya saja, misalnya `UPDATE` atau `ALTER`,
    bukan teks lengkapnya), dan keadaannya. Tidak ada keadaan ON/OFF yang
    tidak terlihat.
  - **Server yang kandidatnya sudah master** (karantina, akhir bangun
    ulang), **dan** salah satu penahan yang tersisa sedang menunggu
    `BACKUP LOCK`. Hanya dalam keadaan itu agent mengeskalasi: ia memutus
    sambungan pemegang kunci backup (`KILL <id>`, sambungannya, bukan
    pernyataannya), mencatat **P427**, lalu mengulang langkah 1 sampai 4
    seketika. Penahan yang tidak menunggu kunci backup (pernyataan yang
    sedang dibatalkan) tidak pernah membuat cadangan diputus. Tanpa kunci backup, penunggu
    yang dikecualikan selesai dan pemasangan kembali tidak tertahan
    (U-D9a). Eskalasi diulang setiap putaran selama syaratnya masih ada,
    juga bila pemegang kunci backup mengambilnya lagi. Operator melihat
    P427: cadangan yang sedang berjalan harus dianggap tidak sah dan
    diulang.
  - **Server lain** (master yang dikunci untuk promote, `unlock-master`,
    muat di replika): tidak ada eskalasi, karena kandidat menolak bendera
    ON/OFF dan tulisan yang sempat masuk ditolak P306. Langkah 1 sampai 4
    diulang setiap 5 detik (setiap putaran dibatasi) sampai `1 1`, dengan
    P425 terlihat.
  - Penjaga kunci promote (`ensureLocked`) dan penjaga karantina juga
    memasang ulang di setiap putarannya. Pernyataannya sama, dan
    sambungan agent tidak saling memutus (langkah 2).
  - **CLI**: setiap putaran dibatasi 5 detik, paling lama 60 detik
    (eskalasi seperti agent bila servernya dikarantina), lalu **P426** dan
    keluar 1. Di `unlock-master` butir 3 berkas kunci masih ada, jadi
    penjaga agent meneruskannya. Tanpa `--ya`, P426 diikuti P417 seperti
    P413. Di jalan CLI lain tanpa penjaga, P426 menyebut pernyataan SQL
    yang dijalankan root.

  **Agent menyala ulang di tengah putaran (Mn-3 pemeriksaan ulang 8).**
  Sebelum langkah 1 pertama, `liftedWrite` menulis catatan "pemasangan
  kembali tertunda" (waktu, jenis pengangkatan) ke berkas kunci
  pengangkatan. Catatan itu dihapus sesudah `1 1`. Agent yang menyala
  dengan catatan itu menjalankan langkah 1 sampai 4 dan aturan "belum
  `1 1`" di atas sebelum pekerjaan lain mengangkat, dengan P425 bila
  perlu. Ini juga mencakup jalan tanpa penjaga: muat, clone, database yang
  dihapus, akun lokal, dan akhir bangun ulang di replika.

  **Perintah agent yang tertahan di putaran (Mn-4).** Pekerjaan panel (muat,
  clone, tanda) tidak menunggu sampai panel kehabisan waktu. Sesudah
  putaran pertama yang gagal, perintah itu dijawab gagal dengan **P425**
  atau **P425a** sebagai teksnya. Agent meneruskan putaran di latar,
  sambil memegang kunci pengangkatan.

  **Akhir bangun ulang selagi kunci backup terlihat (Mn-2).** `nobody` di
  server yang dibangun ulang menunggu (S4), dan dicoba lagi setiap 30
  detik, paling lama 10 menit. Selama itu pekerjaan bangun ulang belum
  dilaporkan selesai. Bila waktunya habis, pekerjaan gagal dengan
  **P428**. **Ulangi dari tahap ini** menuntaskannya sesudah kunci backup
  dilepas.

  **Karantina dan akhir bangun ulang, sebisa mungkin tanpa pengangkatan.**
  Selagi kunci backup terlihat, `nobody` di server itu **menunggu** (S4;
  penjaga mencoba lagi). Ia tidak dilewati: tanpa `nobody`, tanda `-u` dan
  kedua bendera ON di server itu tampak seperti kunci yang bisa diterima
  server lain yang diberi nomor yang sama oleh panel yang dibobol, dan itu
  tidak dicoba ditutup dengan cara lain. Menunggu lebih aman daripada
  mengangkat. Eskalasi di atas hanya untuk kunci backup yang diambil di
  sela S4 dan GRANT.

- **S6. Kegagalan pemasangan kembali sampai ke pemanggil.** Galat
  pemasangan kembali (dan galat `KILL` atau pembacaan ulang S2) digabung
  ke hasil jalannya, bukan hanya dicatat. Cacat produk hari ini: `err` yang
  dibayangi di `markPromoteOpt` (`h, err := g.begin(...)` di dalam
  `if sro {`), sehingga `errors.Join` yang ditunda tidak pernah mengubah
  hasil. Perbaikannya: tidak membuat variabel baru di cabang itu, dan
  memeriksa `end()` lewat hasil bernama. Pemanggil memilih teksnya dari
  bendera yang dibaca ulang (S2): P425, P425a, P426, atau teks
  kegagalannya sendiri bila bendera `1 1`.

  Dua tempat cacat yang sama: `markPromoteOpt` (`:354`/`:360`) dan
  `clearOrphanMarkerRows` (`:479`/`:485`). Jalan CLI root juga mencatat
  galat itu.

  Test:
  - `TestMarkPromotePutBackErrorReturned` dan
    `TestClearOrphanMarkerRowsPutBackErrorReturned`: sambungan palsu yang
    pemasangan kembalinya gagal sesudah tandanya tertulis; hasilnya bukan
    nil dan memuat galat itu;
  - `TestUnlockMasterPutBackFailsP426`: CLI `unlock-master` mencetak P426,
    bukan P413 dan bukan berhasil, dan mencatatnya.

**Klaim keamanan yang diperiksa terhadap tanda terlambat dan
`super_read_only` yang tertinggal OFF:**

1. Kandidat 5b-3c dan 5b-3d membuka hanya bila tanda cocok **dan** kedua
   bendera M ON. Bendera ON/OFF membuat kandidat menolak, jadi kandidat
   baru tidak bisa membuka. Tetap. Ini tidak berlaku di karantina, yang
   kandidatnya sudah master (butir 8).
2. Tanda tidak pernah kosong (GRANT sebelum REVOKE, 5b-3c). REVOKE yang
   terlambat hanya sesudah GRANT-nya berhasil. Tetap.
3. "Kegagalan yang dilaporkan tidak mengubah apa pun" (P413 "tidak
   dibuka", P416 "tidak dikunci", P423). Benar dengan S2 dan S4. Di tempat
   kalimat itu bisa salah (S5), teksnya P426, P425 atau P425a.
4. `-u` hanya ada selama kunci yang sah atau sebagai tanda tertinggal
   yang dibersihkan (6.4, m4): S2 menutup `-u` yang terlambat; m4 menjadi
   cadangan untuk S3.
5. M membuka sendiri hanya lewat sesi sewa (6.3, 6.4): kunci bernama tidak
   tertahan kunci backup (U-D1), jadi tidak terpengaruh.
6. Buka paksa selalu bekerja: `OpenWrites` di bawah kunci backup selesai
   dalam 4 ms (U-D9) dan tidak butuh tanda. Tetap.
7. Pemasangan ulang yang terlambat tidak membatalkan `unlock-master`: S2
   memastikan pernyataan penjaga berhenti sebelum flock dilepas, dan
   `unlock-master` menghapus berkas kunci di bawah flock yang sama. Tetap.
8. Karantina 5b-3c ("baca-saja untuk setiap akun"). Di sini kandidat
   **sudah** bisa ditulis, jadi setiap detik `super_read_only` OFF adalah
   dua master bagi akun berhak SUPER atau CONNECTION_ADMIN (sering akun
   aplikasi yang tersambung sebagai root). Ditutup dengan mekanisme:
   - tidak ada pengangkatan selagi kunci backup terlihat (S4);
   - pengangkatan dan GRANT dibatasi 2 detik (S1);
   - pemasangan kembali dikirim lebih dulu, lalu penunggu di depannya
     diputus (S5), jadi pernyataan yang mengantre, kapan pun dikirim,
     tidak berjalan sesudahnya;
   - belum `1 1` sesudah 5 detik: P425a dan eskalasi ke pemegang kunci
     backup (P427).

   Jendela yang tersisa adalah jendela pengangkatan 5b-3c itu sendiri:
   biasanya beberapa milidetik. Bila kunci backup diambil di sela S4 dan
   GRANT, sekitar 2 + 5 + 5 detik sampai eskalasi selesai. Bila sebuah
   pernyataan penulis mulai di jendela itu, jendela berlangsung sampai
   pembatalannya selesai (R-D11), dan selama itu P425a menyebut
   pernyataannya.
   Hari ini jendela itu sekitar 40 detik atau lebih, dengan DDL yang
   berjalan sesudahnya. Sisa: **R-D11**.
9. Tanda `-u` di M yang baca-saja tanpa berkas kunci (pernyataan
   `LockWrites` yang terlambat dari `lockForPromote` yang gagal, S3)
   dibersihkan apa pun benderanya, dan tidak ada jalan yang membuka M
   selama tanda itu berdiri (6.4, P418a). Tidak ada kunci yang diterima
   kandidat tanpa berkas kunci dan sewa yang sah di baliknya.

## 7. Tabel keadaan

**Master lama M**

| Keadaan | Sewa | Berkas kunci | Membuka sendiri? | Jalan keluar operator |
|---|---|---|---|---|
| Terkunci, belum diklaim | dipegang | `ClaimRule`, tidak `Claimed` | Ya, seperti hari ini, lewat sesi sewa (penjaga, Buka kunci promote, panel sesudah gagal) | Seperti hari ini |
| Klaim dipegang | dilepas penjaga sewa | `Claimed` (diklaim) | Tidak (P402, lalu P400) | Ulangi, atau `unlock-master` (P404) |
| Diklaim, kandidat batal | bebas | `Claimed` | Tidak (P400), juga sesudah batas waktu kunci lewat | **Ulangi dari tahap ini** bila kandidat menerimanya; selain itu `unlock-master` (P404) |
| Agent atau MySQL M menyala ulang selama kunci | hilang | `Claimed` (sesi sewa putus / agent menyala ulang) | Tidak (P400) | Ulangi, atau `unlock-master` (P404) |
| Diklaim, kandidat sudah bisa ditulis | bebas | `Claimed` | Tidak; dikarantina panel atau penjaga | Seperti promote normal |
| Kunci dari agent lama, berdiri sesudah pembaruan | tidak ada | tanpa `ClaimRule` | Tidak (P401); karantina bila calon bisa ditulis | `unlock-master` (P404) |
| Tanda klaim dipegang sebelum promote | tidak ada | tidak ada | Master tidak dikunci (P416) | Hentikan pemegangnya, lalu Promote lagi |
| Replika dalam daftar menjawab tetapi menolak login saat mengunci | tidak ada | tidak ada | Master tidak dikunci (P405) | Perbaiki login lalu Promote lagi, atau forget-replica |
| Tanda klaim dipegang orang lain (6.7) | bebas | `Claimed` | Tidak | `unlock-master`: memutus pemegang menurut P414, atau tanpa `--ya` jalan terakhir buka paksa (P417) |
| Dikarantina, dibangun ulang | tidak ada | dihapus | Tidak berlaku | Seperti hari ini |

**Kandidat B**

| Keadaan | Hasil |
|---|---|
| Pembacaan awal dengan `-u` untuk saya | Lanjut |
| Pemeriksaan sebelum klaim gagal | Tolak, `restore`; M masih memegang sewa, panel membuka M |
| Batas daftar nomor penuh | P407 bila sewa M dipegang; P407b bila sudah bebas |
| Klaim dipegang orang lain | P398, `restore` |
| Klaim diambil, menunggu sewa bebas ≤ 20 detik | Tidak ada yang diubah di B selain penerima yang sudah dihentikan |
| Sewa bebas, pembacaan terakhir lolos, pemeriksaan ulang lolos | Buka tulis, lalu lepas klaim |
| Habis waktu, `nobody`, nomor berganti, sesi klaim putus, pemeriksaan ulang gagal | P398, `restore` |
| Pembacaan terakhir gagal sesudah sewa bebas | Teks R209, `restore`; M tetap terkunci |
| Bentuk 62 karakter, pembukaan pertama | P408 |

**Bekas replika (bagian A)**

| Keadaan | `configure{master}`, `setReadOnly{off}`, Bootstrap master | Jalan keluar |
|---|---|---|
| `unassigned`, tanpa bukti | Lolos | |
| `unassigned`, E1/E2/E4 | Ditolak (P392) | `set-role master` |
| `unassigned`, E3 | Ditolak (P393) | Hentikan dan hapus replikasi, lalu `set-role master` |
| Bukti tak terbaca | Ditolak (P392 dengan sebabnya) | `set-role master` |
| Sesudah root `set-role master` | Lolos | |

## 8. Pengalaman operator

| Kasus | Yang dilihat dan dilakukan operator |
|---|---|
| Promote terencana normal | Tidak ada yang baru. Promote bisa lebih lama sekitar setengah detik. Tidak ada pengangkatan `super_read_only`. |
| Promote gagal sebelum klaim | Seperti hari ini: panel membuka kunci master lama sendiri; **Ulangi dari tahap ini**. Kecuali agent atau MySQL master lama menyala ulang selama kunci: master lama lalu tetap terkunci dengan kotak P403 (6.3). |
| Promote batal sesudah klaim | Halaman pekerjaan dan halaman master lama menampilkan kotak P403: master lama tetap terkunci dan aman; **Ulangi dari tahap ini** menuntaskan promote bila kandidat menerimanya, juga sesudah batas 30 menit kunci lewat (6.2); untuk membatalkan, satu perintah root di master lama (`unlock-master`, bertanya dulu, P404, dengan pemeriksaan server_uuid kandidat). **Buka kunci promote** tidak ditawarkan selama keadaan ini. |
| Promote ditolak karena replika dalam daftar menolak login (AG2-5) | P405 sebelum master dikunci; master tetap bisa ditulis. Perbaiki login lalu **Promote** lagi, atau `forget-replica`. |
| Promote darurat | Tidak berubah. |
| **Teruskan promote** | Tidak berubah. Kandidat tanpa catatan mengklaim lagi; sewa M yang sudah dilepas tetap bebas. Kandidat dengan catatan menuntaskan lewat klaim dan sewa bebas walau batas waktu kunci lewat. |
| Master lama dibangun ulang kemudian | Tidak berubah: bangun ulang menghapus berkas kunci beserta klaimnya dan menulis `nobody`. |
| Bekas replika dijadikan master | Baris merah "Bekas replika" (P395/P396, atau teks agent untuk jenis lain; 5.5) menyebut jalan keluarnya; sesudah `set-role master`, **Siapkan master** jalan. |

Panel mengetahui keadaan "diklaim" dari bidang status baru
`PromoteLockClaimed` (bool, nil dari agent lama), di samping
`PromoteLockStanding` yang ada, dan dari teks penolakan agent. Kotak P403
menggantikan tombol **Buka kunci promote** di halaman pekerjaan promote dan
di halaman master, dan peringatan "master terkunci" panel memakai
**P420**, yang menyebut `unlock-master`, bukan tombol. Selama `PromoteLockClaimed`, panel tidak
mengirim `LockRemainingSec`/`LockDeadline` dan tidak memasang kunci ulang
(6.2), jadi **Ulangi** tidak ditolak oleh batas waktu kunci (C2).

Baris gerbang "Bekas replika" mengikuti satu aturan di 5.5: merah untuk
jenis bukti apa pun; kata-kata P395 hanya untuk jenis `replica` dengan pin
sumber (atau agent lama dengan pin sumber); jenis lain menampilkan teks
agent apa adanya dengan label agent. P392e tidak pernah dirangkum menjadi
P395. Penolakan agent saat perintah dikirim juga ditampilkan apa adanya.

## 9. Teks baru dan teks yang berubah

Semua dari agent kecuali yang ditandai panel atau README. Teks agent
ditampilkan panel dengan label "Pesan dari agent <server> (bukan dari
panel): ". Nomor kunci tidak pernah ditampilkan. Id baru mulai dari P392
(P388 sampai P391 dipakai AW1).

- **P392**, agent, `configure{master}` atau `setReadOnly{off}` di
  `unassigned` dengan bukti E1, E2 atau E4. `%s` sebab (P392a sampai
  P392d: `sumber yang dipin %s`, `dilepas dari replika %s pada %s`,
  `MySQL baca-saja dan memuat transaksi dari server lain`,
  `kunci promote yang diklaim kandidat dengan server_uuid %s dilepas root`):
  `server ini bekas replika (%s): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
  Untuk sebab P392d teksnya sendiri (N3), karena di sini server ini adalah
  master lama dan bahayanya ada di kandidat:
  `server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %s lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master; panel tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. Jangan jadikan server ini master bila server dengan server_uuid %s bisa ditulis: Anda akan punya dua master. Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi langkah ini dari panel`
- **P392e**, agent, sama tetapi bukti tidak bisa dibaca (I5):
  `agent tidak bisa memastikan server ini bukan bekas replika (%v), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
- **P393**, agent, sama dengan E3:
  `replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
  Panel menambah satu kalimat bila server itu masih tercatat di panel sebagai
  replika (M3): `Atau dari panel: Lepas replika, pilih "Lepas dan hentikan replikasi", lalu jalankan perintah root di atas.`
  Tambahan ini hanya dibangun bila test D16 menunjukkan **Lepas replika**
  tuntas pada agent `unassigned` (pertanyaan pembangun 8); bila tidak, panel
  tidak menambahkannya.
- **P429**, agent, `configure{master}` yang konfigurasinya sudah ditulis,
  lalu `claimRole(master)` menolak karena bukti muncul di tengah jalan
  (I1 tinjauan Task 3). Teksnya tidak mengatakan "tidak ada yang diubah":
  `MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin karena %s; MySQL di server ini %s. %s`
  `%s` pertama dan ketiga menurut jenis bukti yang dibaca ulang
  `claimRole` (N3 tinjauan ulang Task 3; hanya E1, E2 dan berkasnya yang
  dibaca di sana):
  - `replica` (sebab P392a, P392b): `server ini ternyata bekas replika (%s)` /
    `Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`;
  - `claimed` (sebab P392d): `server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid %s lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master` /
    `Jangan jadikan server ini master bila server dengan server_uuid %s bisa ditulis. Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`;
  - `unreadable`: `agent tidak bisa memastikan server ini bukan bekas replika (%v)` /
    `Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`.

  `%s` kedua dibaca agent saat itu (I-2 pemeriksaan ulang 9): `bisa ditulis
  sekarang (read_only=%s, super_read_only=%s)`, `baca-saja sekarang, tetapi
  akan bisa ditulis sesudah MySQL dinyalakan ulang (%s)`, `baca-saja,
  juga sesudah MySQL dinyalakan ulang`, atau `tidak bisa dipastikan
  (%v)`.

  `(%s)` bentuk kedua menyebut sumber yang dibaca aturan "sesudah menyala
  ulang" 5.2a, dengan `tidak ada` untuk nilai yang tidak diatur (R225; isi
  pelaksana Task 3 dipakai dan dilengkapi):
  - `persisted_globals_load` ON:
    `nilai tersimpan read_only=%s, super_read_only=%s; konfigurasi MySQL read_only=%s, super_read_only=%s`.
    Bagian konfigurasi ikut disebut karena nilai yang tidak tersimpan
    diambil dari sana;
  - `persisted_globals_load` OFF:
    `persisted_globals_load OFF; konfigurasi MySQL read_only=%s, super_read_only=%s`.

  Nilai konfigurasi diambil dari `optionFileFlags`. Bila ada lebih dari
  satu pembacaan (root, akun layanan), yang disebut adalah pembacaan yang
  membuat server bisa ditulis.
- **P430**, agent, aturan muat (5.2a, R223), hanya bila agent tidak bisa
  mengunci server itu sendiri; `%s` pertama nama perintah:
  `perintah %s ditolak: server ini tidak bisa dipastikan baca-saja sebelum data dari server lain dimuat atau direplikasi ke sini (%s). Data tidak dimuat. %s %s`
  `%s` kedua adalah sebabnya. `%s` ketiga adalah **keadaan yang dibaca ulang
  agent** (I-A pemeriksaan ulang 10), bukan "tidak ada yang diubah":
  - `MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s), tetapi akan bisa ditulis sesudah dinyalakan ulang.`;
  - `MySQL di server ini kini baca-saja (read_only=%s, super_read_only=%s).`;
  - `MySQL di server ini tetap bisa ditulis (read_only=%s, super_read_only=%s).`;
  - `Keadaan baca-saja MySQL di server ini tidak bisa dibaca (%v).`

  Bila langkah 1 tidak mengirim apa pun, tidak ada yang berubah, dan
  keadaannya dibaca seperti biasa.

  `%s` keempat menurut sebab dan peran:
  - di `replica` dan `quarantined`, kalimat keadaan yang menyebut baca-saja
    diikuti `Baca-saja adalah keadaan yang benar untuk peran server ini.`;
  - di `unassigned`, kalimat keadaan yang menyebut baca-saja diikuti
    `Bila server ini memang melayani aplikasi dan bukan tujuan muat, buka lagi dari panel.`
    Pembukaan masih boleh di sana, karena E1 belum diklaim.

  Lalu jalan keluar sebabnya (m-3), dengan sebab yang dipasangkan:
  - **penguncian gagal**: `penguncian gagal: %v` /
    `Ulangi langkah ini dari panel. Bila ini berulang, kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;`.
    `LockWrites` mengirim `super_read_only` lebih dulu, jadi server bisa
    sudah terkunci walau langkah ini gagal; kalimat keadaan menyebutnya.
  - **tidak menyala baca-saja** (n-2 pemeriksaan ulang 10):
    `persisted_globals_load OFF dan konfigurasi MySQL tidak menyalakan read_only, jadi server ini akan bisa ditulis sesudah MySQL dinyalakan ulang`.
    Jalan keluarnya menurut peran:
    - `unassigned`: `Jalankan Buat replika ke server ini dari panel (langkah itu menulis konfigurasi replika), atau hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL; lalu ulangi langkah ini`;
    - `replica` dan `quarantined`: `Hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL, lalu ulangi langkah ini`.
  - **tidak terbaca**: `keadaan baca-saja tidak bisa dibaca: %v` /
    `Perbaiki berkas atau sebab yang disebut, lalu ulangi langkah ini`.
  - **pengangkatan lain terbuka** (n-4):
    `pekerjaan atau perintah lain sedang membuka kunci baca-saja server ini` /
    `Tunggu sampai pekerjaan atau perintah itu selesai, lalu ulangi langkah ini`.
- **P431**, agent, peringatan pada jawaban OK kelima perintah itu bila
  agent mengunci server lebih dulu (5.2a langkah 4). Dua bentuk (n-3
  pemeriksaan ulang 10):
  - bendera sekarang diubah:
    `server ini dikunci baca-saja penuh sebelum %s (sebelumnya read_only=%s, super_read_only=%s; %s). Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini, seperti seharusnya di replika`.
    `%s` terakhir: `juga sesudah MySQL dinyalakan ulang` bila nilai yang
    tersimpan ikut diubah, selain itu kosong beserta titik koma di
    depannya;
  - hanya nilai tersimpan yang diubah (bendera sudah ON/ON):
    `nilai baca-saja yang tersimpan di server ini dikunci ON sebelum %s, jadi server ini juga baca-saja sesudah MySQL dinyalakan ulang`.

  P431 juga dipakai `resetReplica`, `releaseRole` dan `restart` (5.2b),
  dengan nama perintah itu di `%s`.
- **P432**, agent, 5.2b: `mysql.resetReplica`, `mysql.releaseRole` atau
  `mysql.restart` tidak bisa didahului penguncian:
  `perintah %s ditolak: server ini %s, dan agent tidak bisa memastikan MySQL di server ini tetap baca-saja sesudah dinyalakan ulang (%s). %s %s %s`
  - `%s` kedua menurut peran dan bukti: `berperan replika`, `dikarantina`,
    `bekas replika`, atau `mungkin bekas replika (buktinya tidak bisa dibaca)`.
  - `%s` ketiga adalah sebabnya, dengan empat sebab P430 yang sama.
  - `%s` keempat adalah yang tidak dijalankan: `MySQL tidak dinyalakan ulang.`,
    `Pengaturan replikasi tidak dihapus.`, atau `Peran replika tidak dilepas.`
  - `%s` kelima adalah kalimat keadaan P430 yang dibaca ulang.
  - `%s` keenam adalah kalimat peran, lalu jalan keluar sebab P430. Di
    `replica` dan `quarantined` kalimat perannya sama dengan P430. Di
    `unassigned` kalimat perannya:
    `Baca-saja adalah keadaan yang benar untuk bekas replika; bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master.`
    Kalimat P430 "buka lagi dari panel" tidak dipakai, karena pembukaan
    ditolak bukti.
- **P433**, agent, `mysql.restart` yang menemukan MySQL bisa ditulis
  sesudah menyala walau sudah dikunci lebih dulu (5.2b langkah 4):
  `MySQL di server ini menyala bisa ditulis (read_only=%s, super_read_only=%s) walau nilai baca-saja sudah disimpan, jadi ada pengaturan MySQL yang menimpanya (misalnya read_only=OFF di baris perintah mysqld atau di berkas konfigurasi yang dibaca sesudahnya). %s`
  `%s` terakhir:
  - berhasil (OK dengan peringatan): `Agent menguncinya lagi %d ms sesudah MySQL siap. Hapus pengaturan itu agar server ini menyala baca-saja.`;
  - gagal (galat): `Penguncian ulang gagal: %v. Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON; lalu hapus pengaturan itu.`
- **P394**, CLI `set-role master` dengan bukti, menggantikan C5 (`%s` sebab
  seperti P392):
  `Server ini bekas replika (%s): datanya salinan master lain. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.`
  Untuk bukti tak terbaca, kalimat pertama P392e dipakai. P394 tidak
  menyebut nama master lama bila tidak ada pin sumber. Untuk sebab P392d,
  P394 diganti bentuknya sendiri (N3):
  `Kunci promote server ini pernah diklaim kandidat dengan server_uuid %s, lalu dilepas root; kandidat itu mungkin sudah menjadi master. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server dengan server_uuid %s bisa ditulis, Anda akan punya dua master dan datanya bercabang tanpa bisa disatukan lagi. Sebelum itu, masuklah sendiri ke setiap server yang mungkin menjadi kandidat, hentikan agent di sana (sudo systemctl stop dbpanel-agent), lalu jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan lanjutkan bila ada server dengan server_uuid %s yang menjawab 0 di salah satu angka, atau yang tidak bisa Anda periksa dan tidak bisa Anda pastikan mati.`
- **P411**, CLI `set-role master`, dicetak di depan P394 bila pin sumber
  menjawab salam MySQL (M12):
  `Perhatian: master lama %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya.`
- **P412**, CLI `set-role master`, ditambahkan ke P394 dengan E3 (M4):
  `Replikasi masih dikonfigurasi di server ini. Sesudah perintah ini panel boleh membuka server ini untuk ditulis walau replikasi masih dikonfigurasi; tulisan dari aplikasi dan dari master lama lalu bercampur. Hentikan dulu replikasinya (STOP REPLICA; RESET REPLICA ALL; sebagai root MySQL) kecuali Anda tahu mengapa tidak.`
- **P395**, panel, baris gerbang "Bekas replika" di **Siapkan master**:
  `Server ini bekas replika (%s). Datanya salinan master lain, jadi agent tidak menjadikannya master tanpa persetujuan root di server itu. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master. Bila memang akan menjadi master: jalankan di server itu sudo dbpanel agent set-role master, lalu mulai lagi Siapkan master.`
- **P396**, panel, tambahan P395 bila sumber itu master yang tersambung di
  panel:
  `Master lama %s masih tercatat di panel sebagai master yang tersambung. Selama master itu dipakai aplikasi, menjadikan server ini master membuat dua server menerima tulisan.`
- **P397a**, panel, pilihan **Lepas dan hentikan replikasi**, kalimat baru:
  `Replikasi dihentikan dan pengaturannya dihapus. MySQL di server ini tetap terkunci baca-saja. Menjadikannya master, atau membukanya untuk ditulis, butuh satu perintah root di server itu; caranya, dan kapan aman, ada di Panduan: "Memakai bekas replika sebagai server mandiri".`
- **P397b**, Panduan dan README, "Memakai bekas replika sebagai server
  mandiri": langkah SQL diganti dua perintah, dengan syarat yang ada
  (master lama tidak lagi dipakai aplikasi, periksa `hostname`):
  `sudo dbpanel agent set-role master` (baca kalimat P394, ketik `ya`), lalu
  `sudo dbpanel agent unlock-master`. SQL `SET PERSIST` tinggal untuk agent
  0.2.0 atau lebih lama.
- **P398**, kandidat, klaim tidak berhasil (lalu kalimat `restore` yang
  ada). `%d` detik; sebab P398a sampai P398f: `kunci promote master itu
  sudah dibuka atau diganti`, `sambungan ke master lama terputus: %s`,
  `kunci sewa di master lama masih dipegang sambungan id %s (bisa agent
  master lama, bisa sambungan lain)`, `tanda klaim di master lama dipegang
  sambungan id %s; bila itu sambungan kandidat lama yang servernya sudah
  dipastikan mati atau agentnya dihentikan, putuskan sambungan itu (KILL %s;
  sebagai root MySQL di master lama), atau jalankan di master lama sudo
  dbpanel agent unlock-master` (P398d, Mn5 pemeriksaan ulang 6; id dari
  `IS_USED_LOCK`, U-D1), `tanda klaim tidak bisa diambil: %s`, `klaim terlepas
  atau tanda kunci berubah tepat sebelum tulis dibuka`:
  `promote ini dibatalkan sebelum tulis dibuka di server ini: klaim di master lama %s tidak selesai dalam %d detik (%s)`
  Kalimat utama tidak menyebut siapa yang gagal (M2): sebab di dalam kurung
  bisa datang dari jaringan, dari master lama, atau dari pihak lain.
- **P399**, glos `%s` tanda untuk P304, P307, P309, P324: `kunci untuk
  server ini`, `kunci versi lama untuk server ini`. Sebab baru P307 di dalam
  kurung: `kunci sewa master lama masih dipegang saat diperiksa terakhir`.
- **P400**, agent master, pembukaan ditolak karena diklaim (penjaga, log dan
  peringatan; `unlockPromote`; `setReadOnly{off}` di bawah kunci):
  `master ini tidak lagi memegang kunci sewa promote untuk kandidat dengan server_uuid %s (%s), jadi kandidat itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote itu; ini juga berlaku sesudah batas waktu kunci lewat, selama kandidat menerimanya. Bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
  `%s` kedua: `diklaim sambungan %s pada %s`, `sesi sewa terputus pada %s`,
  atau `agent menyala ulang pada %s`. Kalimat "Ulangi" bersyarat (N4):
  kandidat bisa menolak, dan teks penolakannya (P407b, R209) menyebut
  `unlock-master`.
- **P401**, agent master, kunci dari agent lama (I3):
  `kunci promote untuk %s dipasang agent versi lama, jadi master ini tidak bisa memastikan kandidat itu belum diberi izin membuka tulis. Master ini tetap terkunci dan tidak membuka dirinya sendiri. Untuk keluar: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
  P401 tidak menyebut "Ulangi": promote baru di atas kunci ini ditolak
  (P408). Promote yang sudah membuka tulis di kandidat (punya catatan)
  dituntaskan seperti hari ini; halaman pekerjaannya menawarkan **Ulangi**
  sendiri, tanpa P401.
- **P402**, agent master, klaim dipegang saat diperiksa:
  `tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s): kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. Master ini melepas kunci sewanya, tetap terkunci, dan tidak membuka dirinya sendiri lagi.` + kalimat jalan keluar P400 mulai "Untuk menuntaskan …". Bentuk tak terbaca:
  `tanda klaim promote di MySQL server ini tidak bisa dibaca (%s); master ini tetap terkunci dan tidak dibuka kali ini. Bila ini berulang:` + kalimat pembatalan P400 mulai "jalankan di server ini …". Bila sebabnya akun `dbpanel_repl` tidak ada di server ini (m5), kalimat itu ditambah: `akun replikasi dbpanel_repl tidak ada di server ini, jadi tidak ada kandidat yang bisa mengklaim`.
- **P403**, panel, kotak di halaman pekerjaan promote dan halaman master
  lama selama `PromoteLockClaimed`:
  `Master lama %s tetap terkunci dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas (diklaim, sambungan pemegangnya terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka kunci itu lagi. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan ini; bila kandidat menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.`
  P403 tidak lagi menyuruh memeriksa "halaman replika %s" (C3): halaman itu
  menunjuk alamat pilihan panel.
- **P404**, CLI `unlock-master`, di peran apa pun, bila kunci diklaim (sewa
  tidak dipegang `LeaseConn`, `Claimed`, klaim dipegang) atau kunci dari
  agent lama; dicetak sebelum pertanyaan yang ada (C9, P174 atau P177) (C3,
  I4, N1):
  `Kandidat promote dengan server_uuid %s mungkin sudah membuka tulis (%s). Bila server itu sudah bisa ditulis, jangan buka server ini: Anda akan punya dua master yang menerima tulisan. Alamat yang disebut panel (%s) belum tentu benar. Server yang pernah dicatat agent server ini sebagai replikanya: %s. Masuklah sendiri (bukan lewat alamat dari panel) ke setiap server yang mungkin menjadi kandidat dan periksa hostname. Di setiap server dengan server_uuid %s, hentikan dulu agentnya (sudo systemctl stop dbpanel-agent), lalu jalankan: SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan buka server ini bila ada server dengan server_uuid itu yang menjawab 0 di salah satu angka. Satu server yang menjawab 1 1 belum membuktikan apa pun. Server yang tidak bisa Anda masuki: jawab ya hanya bila Anda bisa memastikan (lewat konsol atau penyedia mesinnya) bahwa server itu mati atau agentnya berhenti. Sesudah ya, perintah ini mengganti tanda kunci lebih dulu dan menunggu tanda klaim bebas; bila salah satu tidak bisa, ia berhenti, atau (tanpa --ya) menawarkan jalan terakhir dengan pertanyaannya sendiri.`
  `%s` kedua: `diklaim sambungan %s pada %s`, `klaim dipegang sambungan id
  %s dari %s`, `sesi sewa terputus`, `agent menyala ulang`, atau `kunci
  dipasang agent versi lama`. Untuk kunci dari agent lama,
  server_uuid diambil dari `CandidateUUID` berkas kunci 5b-3c. Daftar server
  kosong: `tidak ada`.
- **P405**, agent, `lockForPromote` menolak sebelum mengunci (AG2-5, M10):
  `replika %s menjawab di port MySQL tetapi menolak dibaca (%s), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote; master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Bila server itu masih dipakai dan Anda tahu mengapa login dbpanel_repl ke sana ditolak (sandi atau TLS), perbaiki, lalu tekan Promote lagi. Bila server itu tidak lagi dipakai: jalankan di server ini sudo dbpanel agent forget-replica %s, lalu tekan Promote lagi`
  `%s` terakhir adalah host replika yang sama, persis seperti tersimpan di
  daftar agent, sehingga perintahnya bisa diketik apa adanya.
- **P406**: tidak dipakai lagi (revisi 2); nomor dibiarkan kosong.
- **P407**, kandidat, daftar nomor terpakai di batasnya, diperiksa sebelum
  klaim (AG2-4, I2):
  `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; promote baru ke server ini ditolak dan tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya`
  Teks ini hanya tercetak sebelum klaim dan hanya selama kunci sewa M masih
  dipegang (6.2 butir 1), saat panel masih membuka M sendiri, jadi jalan
  keluarnya bekerja. Bila sewa sudah bebas, P407b yang tercetak (N4).
- **P407b**, kandidat, batas penuh sesudah sewa M bebas: di butir 1 pada
  **Ulangi**, atau pengaman cadangan di butir 7:
  `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; tulis tidak dibuka di server ini. Master lama sudah diklaim dan tetap terkunci. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`
- **P413**, CLI `unlock-master`, menulis `nobody` gagal sebelum membuka
  kunci kandidat (M5, m2):
  `tanda kunci promote di MySQL server ini tidak bisa diganti (%v), jadi server ini tidak dibuka: kandidat yang membaca tanda lama masih bisa membuka tulis. Perbaiki sebabnya, lalu jalankan perintah ini lagi. Bila sebabnya tidak bisa diperbaiki (misalnya sambungan lain terus memegang kunci backup), jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir "buka paksa" dengan syaratnya`
  Ditambah, bila `performance_schema` menunjukkan kunci backup (6.10 S4):
  `Yang menahan: kunci backup dipegang sambungan id %s (%s); kunci baca-saja server ini tidak diturunkan. Tunggu sampai sambungan itu selesai (misalnya cadangan) lalu jalankan perintah ini lagi, atau putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini).`, ditambahkan di akhir teks.
  Bila sebabnya batas waktu (1205) dan tidak ada pemegang kunci backup yang
  terlihat (Mn-c pemeriksaan ulang 7), kalimat "Perbaiki sebabnya, lalu
  jalankan perintah ini lagi." diganti `Sambungan lain sedang memakai tabel akun MySQL; jalankan perintah ini lagi. Bila ini berulang, lihat sambungan yang lama berjalan (SHOW PROCESSLIST; sebagai root MySQL di server ini).`
  Tanpa `--ya`, P413 langsung diikuti P417.
  Ditambah, bila sebabnya hak `dbp-` yang aneh pada `dbpanel_repl`: `Hapus hak itu sebagai root MySQL: REVOKE ALL ON \`%s\`.* FROM 'dbpanel_repl'@'%%';`. Akun `dbpanel_repl` yang tidak ada bukan kegagalan (6.4 butir 3).
- **P414**, CLI `unlock-master`, tanda klaim dipegang sesudah `nobody`
  ditulis (N1):
  `server ini tidak dibuka: tanda klaim promote di MySQL server ini dipegang sambungan id %s dari %s. Itu bisa kandidat yang sedang membuka tulis. Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal dalam beberapa detik; jalankan perintah ini lagi. Bila tanda tetap dipegang: putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini) hanya bila host %s bukan server dengan server_uuid %s, atau bila agent di server itu sudah dihentikan (sudo systemctl stop dbpanel-agent) atau server itu dipastikan mati; lalu jalankan perintah ini lagi. Bila sambungan itu muncul lagi sesudah diputus, jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir "buka paksa" dengan syaratnya`
  Tanpa `--ya`, P414 langsung diikuti P417.
- **P415**, agent, `lockForPromote` tidak bisa mengambil kunci sewa:
  `kunci sewa promote tidak bisa diambil di MySQL server ini (%s); master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Tekan Promote lagi`
- **P416**, agent, `lockForPromote` menolak sebelum mengunci (C1 pemeriksaan
  ulang 2, m3). Sebab dan jalan keluarnya, P416a sampai P416c:
  - `tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s), padahal belum ada promote yang berjalan. Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet. Putuskan sambungan itu (KILL %s; sebagai root MySQL di server ini), lalu tekan Promote lagi. Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"`
  README "Memperbaiki baris merah" menyebut jalan yang bertahan (Mn1): blokir
  host itu di firewall server ini, atau ganti sandi `dbpanel_repl` (bisa,
  karena M tidak terkunci) lalu arahkan ulang setiap replika dengan sandi
  baru.
  - `persisted_globals_load di MySQL server ini OFF, jadi kunci baca-saja tidak bertahan bila MySQL menyala ulang. Nyalakan lagi (hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL), lalu tekan Promote lagi`
  - `tanda kunci promote di MySQL server ini tidak bisa ditulis (%v)%s. Perbaiki sebabnya, lalu tekan Promote lagi`
    (tanpa kata "lama", Mn7 pemeriksaan ulang 6: tanda yang tertahan bisa
    tanda `-u` baru, bukan hanya pengganti tanda lama.)
    `%s` kedua: `; kunci backup dipegang sambungan id %s (%s)` bila
    `performance_schema` menunjukkannya (Mn4), selain itu kosong.
  Semua diawali `master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: `.
- **P417**, CLI `unlock-master`, jalan terakhir, hanya tanpa `--ya`, ketik
  `buka paksa` (C1 pemeriksaan ulang 2):
  `JALAN TERAKHIR: buka paksa. Server ini bisa dibuka tanpa mengganti tanda kunci promote dan tanpa menunggu tanda klaim bebas. Yang menahan sekarang: %s. Sebelum mengetik apa pun: 1. Di SETIAP server yang mungkin membawa server_uuid %s, hentikan agentnya (sudo systemctl stop dbpanel-agent), atau pastikan server itu mati. 2. Di setiap server itu yang masih menyala, jalankan SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; dan pastikan yang ber-server_uuid %s menjawab 1 1. 3. Baru sesudah itu ketik buka paksa. Bila Anda melewati langkah 1, server kandidat yang masih berjalan bisa membuka tulis bersamaan dengan server ini, dan Anda akan punya dua master yang datanya bercabang. Saat membuka, perintah ini memegang tanda klaim sendiri, dan berhenti bila tanda itu kini dipegang sambungan lain dari yang tertulis di atas. Sesudah dibuka: agent server ini terus mencoba mengganti tanda kunci lama setiap 30 detik sampai berhasil; selama itu server ini tidak bisa dikunci lagi, dan kandidat yang agentnya menyala lagi menolak membuka karena server ini bisa ditulis. Ketik buka paksa untuk melanjutkan, atau tekan Enter untuk berhenti:`
  `%s` pertama memuat satu atau dua baris: `tanda klaim dipegang sambungan
  id %s (%s)` dan/atau `tanda kunci tidak bisa diganti (%v); kunci backup
  dipegang sambungan id %s (%s)` bila ada.
- **P418**, agent, tanda `-u` tertinggal sesudah M terbuka (m4):
  `tanda kunci promote lama masih ada di MySQL server ini (%v); agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent)`
- Di keadaan "tanda `-u` tanpa berkas kunci" (6.4), P404 dan P417
  mengambil server_uuid kandidat dari nama tanda (`dbp-<uuid>-…-u`), bukan
  dari berkas kunci yang tidak ada (Mn-d pemeriksaan ulang 7). Bagian
  "alamat dari panel" diganti `tidak ada (berkas kunci tidak ada)`.
- **P418a**, agent dan CLI, setiap jalan pembukaan (panel
  `setReadOnly{off}`, `unlockPromote`, CLI `unlock-master` dengan `--ya`)
  di M yang baca-saja dengan tanda `-u` tanpa berkas kunci bernomor itu
  (6.4, I2 pemeriksaan ulang 6):
  `server ini tidak dibuka: tanda kunci promote lama masih ada di MySQL server ini (%v), dan selama tanda itu ada, kandidat promote lama bisa menerima server ini sebagai master yang terkunci. Agent mencoba menggantinya setiap 30 detik. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_repl (lihat log agent), atau jalankan di server ini sudo dbpanel agent unlock-master tanpa --ya: ia menawarkan jalan terakhir "buka paksa" dengan syaratnya`
- **P423**, agent dan CLI, `OpenedAt` tidak bisa ditulis (6.4):
  `kunci promote tidak dibuka: berkas kunci di server ini tidak bisa ditulis (%v), jadi tidak ada yang diubah dan master ini tetap terkunci. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini`
- **P424**, agent dan CLI, `OpenDone` dan penghapusan berkas kunci sama-sama
  gagal sesudah `OpenWrites` (6.4):
  `kunci promote dibuka lalu dipasang lagi: berkas kunci di server ini tidak bisa diubah atau dihapus (%v), jadi pembukaan tidak bisa dicatat dengan aman. Master ini terkunci seperti sebelumnya. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini`
- **P425**, agent (log, status, halaman server), pemasangan kembali
  `super_read_only` sesudah pengangkatan masih gagal (6.10 S5):
  `kunci baca-saja penuh di MySQL server ini belum terpasang lagi: read_only ON tetapi super_read_only OFF, jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis. Yang menahan: %s. %s Untuk mempercepat: hentikan pekerjaan yang disebut, atau putuskan sambungannya (KILL <id>; sebagai root MySQL di server ini)`
  `%s` pertama: satu bagian per penahan, `sambungan id %s (%s), %s, %s`.
  Isinya `user@host`, jenis pernyataan (kata pertama), dan keadaannya:
  `berjalan`, `menunggu kunci backup`, `sedang dibatalkan`, atau `memegang
  kunci backup`. Bila tidak terbaca: `tidak terbaca (%v)`.

  `%s` kedua (Mn-6 pemeriksaan ulang 8) menurut penahannya:
  - penahan yang diputus agent: `Agent memutus penahan itu dan memasangnya lagi.`;
  - penahan yang dikecualikan (replikasi, utas latar) atau sedang
    dibatalkan: `Agent menunggu penahan itu selesai dan memasangnya lagi.`;
  - sesi admin putus: `Agent tidak bisa memutus penahan itu sekarang dan terus mencoba.` P425 tampil begitu
  bendera belum `1 1` sesudah satu putaran S5 (5 detik).
- **P425a**, bentuk P425 di server yang dikarantina (I1 pemeriksaan
  ulang 6); kedua `%s` seperti P425:
  `PERINGATAN: server ini dikarantina karena server lain sudah menjadi master, tetapi kunci baca-saja penuhnya belum terpasang lagi: read_only ON dan super_read_only OFF. Akun MySQL dengan hak SUPER atau CONNECTION_ADMIN (termasuk aplikasi yang tersambung sebagai root) masih bisa menulis di sini, dan tulisan itu bercabang dari master baru dan tidak bisa disatukan lagi. Yang menahan: %s. %s Sekarang juga: hentikan aplikasi yang masih tersambung ke server ini, atau jalankan sebagai root MySQL di server ini SET GLOBAL super_read_only = ON; begitu penahan itu selesai`
- **P426**, CLI, sama sesudah 60 detik (6.10 S5); keluar 1:
  `kunci baca-saja penuh di MySQL server ini belum terpasang lagi sesudah 60 detik: read_only ON tetapi super_read_only OFF, jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis, dan server ini tidak dibuka untuk akun lain. Yang menahan: %s. %s`
  `%s` pertama seperti P425. `%s` kedua selalu memuat kalimat SQL
  (Mn4 pemeriksaan ulang 6): `Putuskan sambungan yang disebut (KILL <id>; sebagai root MySQL di server ini), lalu jalankan SET GLOBAL super_read_only = ON;` Bila berkas kunci promote masih ada, didahului `Bila agent server ini berjalan, ia juga memasangnya lagi sendiri. ` Di `unlock-master` tanpa
  `--ya`, P426 diikuti P417.
- **P427**, agent (log, status, halaman server), eskalasi di server yang
  kandidatnya sudah master (6.10 S5):
  `agent memutus sambungan id %s (%s) yang memegang kunci backup MySQL di server ini (biasanya alat cadangan atau clone, bisa juga sesi lain), karena %s, dan kunci baca-saja penuhnya tertahan selama kunci itu dipegang. Bila sambungan itu menjalankan cadangan, anggap cadangan itu tidak sah walau alatnya melapor berhasil, dan ulangi. Agar ini tidak terulang, jangan menjalankan cadangan di server ini selagi ia dikarantina atau dibangun ulang`
  `%s` ketiga (Mn-1 pemeriksaan ulang 8):
  - di karantina: `server ini dikarantina sementara server lain sudah master (akun dengan hak SUPER bisa menulis di sini dan tulisannya bercabang)`;
  - di akhir bangun ulang: `server ini sedang dibangun ulang sebagai replika (akun dengan hak SUPER bisa menulis di sini dan membuatnya berbeda dari masternya)`.
- **P428**, agent, akhir bangun ulang: `nobody` tidak bisa ditulis
  selama 10 menit karena kunci backup terlihat (6.10 S5, Mn-2):
  `bangun ulang belum selesai: tanda kunci promote di server ini belum bisa diganti karena sambungan id %s (%s) memegang kunci backup MySQL selama 10 menit. Data sudah tersalin; server ini tetap baca-saja. Tunggu sampai sambungan itu selesai (misalnya cadangan) atau putuskan (KILL %s; sebagai root MySQL di server ini), lalu tekan "Ulangi dari tahap ini"`
- **P419**, agent, catatan bekas replika (E2) tidak bisa ditulis, sehingga
  `releaseRole` atau `resetReplica` ditolak (5.1):
  `catatan bekas replika tidak bisa ditulis di server ini (%v), jadi perintah ini ditolak dan tidak ada yang diubah: replikasi dan peran server ini tetap seperti sebelumnya. Perbaiki sebabnya (lihat log agent), lalu ulangi langkah ini dari panel`
- **P420**, panel, peringatan "master terkunci" di halaman master lama
  selama `PromoteLockClaimed`, menggantikan pesan kunci-dipertahankan dan
  T16 untuk keadaan itu:
  `Master %s tetap dikunci dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas (%s), jadi kandidat promote mungkin sudah membuka tulis dan master ini tidak lagi membuka dirinya sendiri. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di pekerjaan promote itu; bila kandidat menolak, pakai jalan pembatalan. Untuk membatalkan promote: di master ini jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu. Jangan Resync kandidat selama master masih terkunci.`
  `%s` kedua seperti `%s` kedua P400.
- **P421**, kandidat, P370 sesudah sewa terbaca bebas:
  `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan dan tidak bisa dituntaskan dengan "Ulangi dari tahap ini". Jangan buka kunci master lama itu dengan tangan karena pembatalan ini. Bila master lama itu dikarantina: bangun ulang dari halaman servernya, lalu jalankan promote terencana baru. Bila master itu memang masih master: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`
  P421 tidak memakai P422, karena **Ulangi** selalu ditolak di keadaan ini
  (Mn4).
- **P422**, kandidat, kalimat jalan keluar untuk teks pembacaan terakhir
  sesudah sewa terbaca bebas (6.9):
  `Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" bila kandidat menerimanya. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`
- **P408**, kandidat, pembukaan pertama di atas bentuk 62 karakter:
  `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`
  Bentuk cadangan **P408b**, bila test D16 menunjukkan **Pasang ulang
  agent** tidak memperbarui berkas program agent: sama, dengan `(Pasang
  ulang agent di halaman servernya)` diganti `(langkah di README bagian
  Pembaruan)`.
- **P409**, README "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan klaim kandidat.** Kandidat promote terencana kini meninggalkan tanda klaim di master lama sesaat sebelum membuka tulis, dan agent master lama mencatatnya di disk; sesudah itu master lama tidak membuka kuncinya sendiri lagi. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote sampai itu selesai. Selesaikan promote yang masih berjalan sebelum memperbarui: kunci yang dipasang agent lama tidak dibuka sendiri oleh agent baru (jalan keluarnya sudo dbpanel agent unlock-master di master itu). Bekas replika kini hanya dijadikan master sesudah sudo dbpanel agent set-role master di server itu.`
- **P410**, panel, baris audit kegagalan pemasangan sesudah token terbukti
  sah (PC2-1): `pemasangan agent gagal di tahap %s: %s`.

P408 bersandar pada **Pasang ulang agent** yang memperbarui berkas program
agent. Itu belum diperiksa; test D16 membuktikannya. Bila ternyata tidak,
P408b dipakai sebagai ganti P408.

README "Memperbaiki baris merah" dan Panduan mendapat P392 sampai P433
(tanpa P406) dengan jalan keluarnya, seperti C10.

## 10. Bagian C: temuan kecil

- **AG2-4 (daftar nomor terpakai bisa dipenuhi): masuk.** Batas 1 MiB tetap
  untuk **memakai** nomor baru (menulis catatan promote baru, penggantian
  nomor). Batas itu diperiksa **sebelum klaim** (6.2 langkah 1 dan 3, di
  samping pemeriksaan nomor terpakai yang sudah ada): di atas batas, P407,
  saat M belum diklaim. Pemeriksaan di langkah 7 tetap sebagai pengaman
  cadangan (P407b, menyebut `unlock-master`), untuk daftar yang tumbuh di
  antara langkah 3 dan 7 (I2). `ClearHoldAndPromoting` selalu boleh
  menambah sampai batas keras 8 MiB, jadi pembersihan tidak pernah terblokir
  oleh penyerang. Daftar tetap tidak dipangkas (pertahanan ulang-kirim
  5b-3c).
- **AG2-6 (berkas pemasangan tidak atomik): masuk.** Kunci, sertifikat, CA
  dan `agent.yaml` ditulis ke direktori sementara di direktori konfigurasi,
  di-fsync, lalu tanda selesai ditulis; baru sesudah itu dipindah ke
  tempatnya dengan `agent.yaml` terakhir. Saat menyala, agent yang menemukan
  direktori sementara bertanda selesai menuntaskan pemindahan; tanpa tanda,
  ia membuangnya. Pemasangan yang gagal di tengah tidak meninggalkan kunci
  dan sertifikat yang tidak cocok. Sebelum menuntaskan pemindahan, agent
  memeriksa direktori sementara dan setiap berkasnya dengan aturan
  kepercayaan yang sama dengan berkas pin (milik root, mode tidak bisa
  ditulis grup atau orang lain, bukan tautan simbolik, berkas biasa); gagal
  satu: direktori itu dibuang dan agent memakai berkas lama (M13).
- **PC2-1 (token habis sebelum sertifikat terbit): masuk.** Panel memeriksa
  token tanpa memakainya, menerbitkan sertifikat, lalu memakai token dan
  menandai server terpasang dalam satu transaksi penyimpanan. Setiap
  kegagalan sesudah token terbukti sah menulis baris audit `agent_pair`
  dengan P410. Sertifikat yang terbit untuk permintaan yang lalu gagal tidak
  berguna (WS memeriksa `CertSerial` dari penandaan). Dua pemasangan
  bersamaan dengan satu token: pemakaian token adalah `UPDATE … WHERE` token
  belum terpakai, dan transaksi memeriksa jumlah baris yang berubah; yang
  kedua mendapat 0 baris, transaksinya dibatalkan, sertifikatnya tidak
  pernah tercatat, dan baris audit P410 ditulis (M13).
- **AG2-9 (panel memegang tanda buka-kunci): sudah tertutup**, P386/P387
  menyebut pemegang dan jalan keluarnya; klaim yang dipegang mendapat P402,
  P404 dan P414 dengan cara yang sama.
- **AG2-12 (log perintah sah tanpa batas laju): di luar.** Info, tidak
  menyentuh anti-tujuan; journald membatasi laju dan ukuran sendiri. Dicatat
  tetap terbuka.

## 11. Risiko tersisa dan batas yang tidak bisa dipertahankan

- **R-D1. Jaringan yang dibobol** (5.7). Memutus master lama dari replika,
  lalu promote darurat, menghasilkan dua master. Juga di promote terencana
  (M6, sudah ada sejak 5b-3c): jaringan atau DNS yang dikuasai, ditambah
  `Verify:false` pilihan panel, bisa menyamar sebagai M kepada kandidat
  (tanda kunci, sewa bebas, bendera, set GTID palsu), dan kandidat membuka sementara M
  asli tetap bisa ditulis. Klaim tidak menutup ini karena klaim pun dikirim
  ke M palsu. Menutupnya butuh pagar di master, verifikasi TLS yang tidak
  bisa dimatikan panel, atau langkah root. Pertanyaan 1.
- **R-D2. Panel yang dibobol yang juga root di server database.** Root bisa
  menjalankan `set-role master`, `unlock-master --ya`, atau SQL apa pun.
  Tidak ada yang bisa dipertahankan agent.
- **R-D3. Agent yang belum diperbarui.** Bekas replika dengan agent lama
  tetap terbuka terhadap AG2-1; pasangan master dan kandidat 5b-3c tetap
  terbuka terhadap AG2-2. Gerbang "Versi agent" menahan promote terencana
  yang jujur; bagian A tidak punya gerbang di agent lama selain baris
  P395 yang memakai pin sumber.
- **R-D4. Penolakan layanan oleh pemegang login MySQL di M** (6.7).
  Tidak ada risiko data. Master lama yang sudah dikunci tetap baca-saja
  sampai root menjalankan `unlock-master` (memutus pemegang, atau jalan
  terakhir buka paksa tanpa `--ya`). Pemegang yang menunggu sebelum promote
  hanya membuat promote ditolak (P416).
- **R-D5. Sewa hilang karena restart** (6.3). Agent atau MySQL master lama
  yang menyala ulang selama kunci promote membuat master lama tidak lagi
  membuka dirinya sendiri, juga bila promote gagal sebelum klaim. Akibat
  terburuk: master lama tetap baca-saja (aplikasi tidak bisa menulis)
  sampai operator menekan **Ulangi** atau root menjalankan
  `unlock-master`. Tidak ada risiko data. Begitu sewa lepas, tenggat
  penjaga 5b-3c juga tidak lagi membuka M; panel yang dibobol yang
  mengklaim lewat F kini membuat M baca-saja sampai root menjalankan
  `unlock-master` (m8). Pertanyaan 2. (Pengangkatan
  `super_read_only` revisi 2 dihapus; tidak ada lagi jendela tulis.)
- **R-D6. Direktori agent yang dipulihkan dari cadangan lama** (R4 5b-3c),
  kini juga: catatan E2 dan catatan klaim yang hilang. Butuh root di disk.
- **R-D7. E4 tidak dihitung untuk server yang bisa ditulis.** Server seperti
  itu sudah menerima tulisan; menjadikannya master tidak membuka penulis
  baru.
- **R-D8. Pemeriksaan root sebelum membatalkan promote yang diklaim**
  (6.4, C3). P404 menyebut server_uuid kandidat dari berkas kunci dan host
  yang pernah dicatat agent M. Server dengan server_uuid itu yang tidak
  pernah dicatat agent M dan tidak dikenal root tidak akan diperiksa. Agent
  tidak bisa menutup ini: ia tidak tahu semua server di jaringan. P404
  menyuruh root memeriksa setiap server yang mungkin, dan keputusan membuka
  tetap di tangan root.
- **R-D9. Kandidat yang dibekukan tepat sebelum membuka** (6.4, N1).
  Kandidat yang lolos pemeriksaan ulang lalu dibekukan dalam beberapa
  mikrodetik kode sebelum pernyataan pembukanya, yang sesi klaimnya di M
  lalu berakhir (MySQL M menyala ulang; jaringan putus dan MySQL M
  menutupnya, baru sesudah berjam-jam, U-D2; atau root
  memutusnya melanggar P414), dan
  root yang lalu menjawab "ya" tanpa bisa menghentikan agent di server itu
  atau memastikan server itu mati: setelah dicairkan, kandidat membuka di
  samping M. Menutupnya butuh pagar yang mencakup dua server sekaligus.
  P404 dan P414 menyuruh root menghentikan agent kandidat atau memastikan
  server itu mati sebelum lanjut, jadi sisa ini butuh root yang tidak bisa
  memeriksa server itu dan tetap menjawab "ya".
- **R-D10. Buka paksa tanpa menghentikan kandidat** (6.4 butir 6, P417).
  CLI memegang tanda klaim sendiri sepanjang pembukaan, atau menuntut
  pemegang yang sama dengan yang ditampilkan P417, jadi kandidat yang
  dimulai sesudah P417 (misalnya lewat **Ulangi**) tidak bisa membuka. Yang
  tersisa: pemegang yang ditampilkan P417 adalah agent kandidat yang masih
  berjalan, yang tidak dihentikan root, dan yang lolos pemeriksaan ulangnya
  sebelum M terbuka; kandidat itu dan M lalu sama-sama bisa ditulis. Butuh root yang melanggar kalimat yang
  diketiknya sendiri; tidak bisa dilewati dengan `--ya` atau skrip. Ini
  harga jalan keluar yang selalu bekerja (pertanyaan 4).
- **R-D11. Jendela pengangkatan untuk tanda** (6.10 S1, S4, S5;
  U-D9f). Selama `super_read_only` diangkat untuk menulis tanda (5b-3c),
  sesi akun dengan hak SUPER atau CONNECTION_ADMIN (sering aplikasi yang
  tersambung sebagai root) bisa menulis di M:
  - DML langsung berjalan (tidak tertahan kunci backup);
  - DDL langsung berjalan bila tidak ada kunci backup. Bila ada, ia
    mengantre lalu diputus (S5) dan tidak pernah berjalan;
  - baris tabel non-transaksional (MyISAM) dari pernyataan yang diputus
    saat menunggu `COMMIT` tetap tertulis.

  Panjang jendelanya:
  - biasanya beberapa milidetik (satu GRANT dan satu pemasangan kembali);
  - bila kunci backup diambil tepat di sela pemeriksaan S4 dan GRANT:
    paling lama sekitar 2 detik (GRANT) ditambah 5 detik (pemasangan
    kembali dan pemutusan);
  - lebih lama bila sebuah pernyataan penulis yang mulai di jendela itu
    sedang dibatalkan sesudah diputus. Jendela lalu berlangsung selama
    pembatalannya (I-2 pemeriksaan ulang 8): untuk `UPDATE` atau
    `ALTER TABLE` borongan bisa beberapa menit, sebanding dengan yang
    sudah ditulisnya;
  - lebih lama juga bila ada penahan yang dikecualikan (applier), atau
    sesi admin putus.

  Setiap keadaan yang lebih lama selalu terlihat, dengan penahannya
  disebut (P425, P425a, P426). Bila penahannya menunggu kunci backup di
  server yang kandidatnya sudah master, agent memutus pemegang kunci
  backup (P427, sekitar 5 detik lagi).

  Akibatnya:
  - di master yang dikunci untuk promote atau dibuka lewat `unlock-master`,
    kandidat menolak bendera ON/OFF, dan tulisan yang sempat masuk ditolak
    pemeriksaan set GTID kandidat (P306);
  - di server yang dikarantina atau di akhir bangun ulang, kandidatnya
    sudah master, jadi tulisan seperti itu **bercabang**. Biasanya
    jendela itu beberapa milidetik. Batas atasnya bukan angka tetap:
    sekitar 12 detik bila tidak ada pernyataan yang sedang dibatalkan, dan
    selama pembatalan bila ada. P425a menyebut pernyataannya dan menyuruh
    menghentikan aplikasi.

  Ini jendela 5b-3c yang sudah ada (pengangkatan untuk tanda). Hari ini ia
  sekitar 40 detik atau lebih, dengan DDL yang berjalan sesudahnya
  (U-D9f, U-D9g). Menutupnya sama sekali berarti tidak menulis `nobody`
  di karantina, dan itu membuka jalan lain (6.10 S5, akhir). Tidak ada
  kalimat di sini yang bergantung pada U-D17 (b, c).
- **R-D12. Replika baca-saja lewat `SET GLOBAL` saja yang belum disentuh
  panel** (5.2b). Replika buatan tangan yang tidak menyimpan `read_only`,
  bila MySQL-nya mati sendiri atau dinyalakan ulang di luar panel,
  menyala bisa ditulis menurut konfigurasinya sendiri, seperti hari ini.
  Kanalnya (E3) tetap ada, jadi panel tidak bisa membukanya. Perintah panel
  pertama yang berupa reset, lepas, restart atau muat menyimpan ON. Hal
  yang sama berlaku untuk server yang `releaseRole`-nya ditolak P432 saat
  **Hapus server**: panel menghapus catatannya, dan server tetap dipin
  replika dengan bendera yang ada. Menutupnya butuh penjaga yang mengunci
  replika yang tidak pernah dikunci panel. Penjaga itu sengaja tidak
  dibuat, karena ia akan mengubah server yang hanya diawasi.
- R1, R2, R5 sampai R7 5b-3c tetap. R5 5b-3c (pengangkatan di cabang
  langka) tidak diperlebar. R3 (karantina tanpa `nobody`) tidak berubah:
  karantina berarti M baca-saja selamanya.

## 12. Pengukuran pada mysqld 8.0.46 sungguhan, sebelum kode

Setiap butir menyebut apa yang bergantung padanya dan apa yang dilakukan
bila hasilnya lain (I6). "Tidak diandalkan" berarti keselamatan tidak
bergantung pada hasilnya; pengukuran hanya memastikan teks dan test benar.

- **U-D1.** `dbpanel_repl` (hanya `REPLICATION SLAVE, BACKUP_ADMIN`) bisa
  `GET_LOCK('dbpanel_promote_claim', 0)` di master dengan `read_only` dan
  `super_read_only` ON; akun admin bisa `GET_LOCK` kunci sewa dalam keadaan
  yang sama; `dbpanel_repl` membaca `IS_FREE_LOCK` dan `IS_USED_LOCK` untuk
  kunci yang dipegang sesi akun lain dengan benar (0 dan id sambungan);
  akun admin membaca `USER`/`HOST` pemegang di
  `information_schema.PROCESSLIST`. **Diandalkan. Bila gagal:** rencana B
  berhenti dan pemilik ditanya lagi.
- **U-D2 (A6).** Kunci bernama hanya lepas oleh `RELEASE_LOCK` pemegangnya
  atau saat sesinya berakhir (ditutup, klien hilang, `KILL`, mysqld
  restart); `dbpanel_repl` tidak bisa melepas kunci sesi lain (`RELEASE_LOCK`
  mengembalikan 0) dan tidak bisa `KILL` sesi akun lain; sesi baru tidak
  mewarisi kunci. **Diandalkan** (inilah alasan pemalsu tidak bisa membuat
  sewa bebas). **Bila gagal:** rencana B berhenti dan pemilik ditanya lagi.
  Sesi yang kliennya lenyap tanpa menutup: **tidak bisa diukur** di mesin
  uji (tidak ada cara membuang paket). Soket server memasang keepalive;
  keepalive TCP host 2 jam, `wait_timeout` 28800 detik. Rancangan
  menganggapnya **berjam-jam** dan hanya mengandalkan `KILL` atau MySQL
  yang menyala ulang (R-D9; 6.4 "Kandidat yang mati").
- **U-D3 (A5).** Nama 64 karakter `dbp-…-u` diterima `GRANT
  SELECT ON \`nama\`.*`, tampil terkutip di `SHOW GRANTS FOR
  CURRENT_USER()` dengan mode kutip yang dipaksa 5b-3c, dan bertahan
  melewati restart. 64 tepat batas MySQL: `dbp-`(4) + 32 + 1 + 16 + 1 + 8 +
  2. Pengurai 5b-3c (`lockMarkerRe` di kepala `356006c`) menolaknya
  (test unit). **Bila 64 ditolak atau terpotong:** bentuk `-u` memakai
  6 digit waktu nyala sebagai ganti 8 (62 karakter, dibedakan dari bentuk
  lama oleh akhiran `-u`); waktu nyala hanya pemeriksaan kewajaran, bukan
  bagian dari aturan keselamatan.
- **U-D4 (A11).** `IS_USED_LOCK` setiap 250 ms di M dan `IS_FREE_LOCK`
  setiap 250 ms dari kandidat tidak terasa di `Threads_running`. **Tidak
  diandalkan. Bila terasa:** jeda menjadi 1 detik; kandidat menunggu 20
  detik, jadi masih cukup. (Lama pengangkatan tidak diukur lagi: tidak ada
  pengangkatan di promote terencana.)
- **U-D5 (A12).** Galat login yang dihitung "menjawab" untuk AG2-5: 1045,
  1044, 2061 dan kegagalan TLS sesudah salam; galat yang tidak (sambungan
  ditolak, waktu habis, bukan MySQL). **Bila sebuah galat tidak bisa
  digolongkan:** dihitung "menjawab", jadi kunci ditolak (P405) dan master
  tetap bisa ditulis; lebih banyak promote ditolak, tidak ada risiko data.
- **U-D6.** Replika yang dibuat panel: apakah `read_only` tersimpan (SET
  PERSIST) atau hanya di blok konfigurasi. **Tidak diandalkan:** aturan 5.2
  menolak `configure{master}` apa pun hasilnya; hasilnya hanya menentukan
  test e2e mana yang memeriksa restart.
- **U-D7.** Bentuk `gtid_executed` (banyak baris, uuid huruf besar atau
  kecil, rentang) dibandingkan dengan `server_uuid` untuk E4. **Bila ada
  bentuk yang tidak bisa diurai:** bukti dihitung tak terbaca (P392e), jadi
  gagal ke arah menolak.
- **U-D8.** Sesudah `CLONE` ke server yang punya kanal, apakah kanal
  replikasi penerima masih ada (E3). **Tidak diandalkan:** server yang
  di-clone panel adalah replika dengan pin sumber (E1), dan E2 ditulis saat
  dilepas; E3 hanya bukti tambahan.
- **U-D9 (A1). Diukur (6.10).** Promote terencana tidak mengangkat. Untuk
  `nobody` lebih dulu di CLI `unlock-master` dan setiap tanda lain:
  - `LOCK INSTANCE FOR BACKUP` tidak menahan `super_read_only` OFF atau ON
    dan tidak menahan `OpenWrites` (4 ms);
  - ia menahan GRANT. `markPromote` gagal sesudah 10,006 detik (1205) dan
    meninggalkan `1 1` tanpa tanda;
  - GRANT yang ditinggalkan kliennya tetap mengantre, menahan pemasangan
    kembali (bendera tinggal ON/OFF), dan mendarat sesudah kunci backup
    dilepas;
  - `performance_schema.metadata_locks` menunjukkan pemegang kunci backup.

  Pengukuran pertama yang gagal memakai GRANT tanpa `lock_wait_timeout`
  yang ditinggalkan klien, bukan jalan produk. **Diandalkan sebagai jalan
  keluar (m7), dengan aturan S (6.10):** P413 tercetak seketika bila kunci
  backup terlihat (S4), atau paling lama sekitar 10 detik bila tidak.
  Bendera tetap `1 1`. Lalu, tanpa `--ya`, jalan terakhir P417. Batasnya
  `lock_wait_timeout` sesi, bukan `liftLockWait`: yang itu hanya membatasi
  flock. Test `TestE2EForcedUnlockAgainstReconnectingHolder` dan
  `TestE2EAbandonedMarkerNeverLands` membuktikannya.

  Dengan pernyataan kedua yang mengantre (U-D9f DDL aplikasi di dalam
  jendela, U-D9g GRANT yang ditinggalkan), kode hari ini **gagal**: sekitar
  40 detik, bendera ON/OFF, DDL berjalan dan tanda mendarat kemudian.
  **Syarat mulai (R219):** tugas yang bergantung pada U-D9 (Task 10, 11,
  13, 14, 15) baru dimulai sesudah **U-D9h** lulus pada jalan yang sudah
  diperbaiki (Task 9). U-D9h mengulang f dan g dengan kunci backup
  dipegang, dan menuntut:
  - jalannya kembali dalam 12 detik (4 detik di jalan karantina) dengan
    kedua bendera ON;
  - galat pemasangan kembali, bila ada, sampai ke pemanggil (S6);
  - DDL aplikasi tidak pernah berjalan (kliennya mendapat 1317);
  - sesudah `UNLOCK INSTANCE` dan jeda 3 detik, tidak ada tanda baru dan
    tidak ada database baru;
  - pemegang kunci backup tidak diputus, kecuali pada eskalasi
    karantina.

  Juga harus lulus sebelum Task 10 (pemeriksaan ulang 7):
  - **(i) penunggu yang terus diganti**: satu loop mengirim DDL setiap 10
    ms dari akun tanpa SUPER, dan dari `dbpanel_repl` bila bisa. Jalannya
    tetap kembali dalam batas dengan `1 1`, atau menampilkan P425/P425a
    dalam 5 detik, dan di karantina mencapai `1 1` lewat eskalasi (P427);
    varian: pemegang kunci backup mengambilnya lagi segera sesudah
    diputus, dan eskalasi diulang sampai `1 1`;
  - **(ii) applier** yang menunggu kunci backup di pengangkatan akhir
    bangun ulang tidak diputus; replikasi tetap berjalan;
  - **(iii) `LockWrites` `lockForPromote`** di belakang pernyataan yang
    mengantre: kembali dalam 10 detik, dipastikan berhenti, tidak mendarat
    kemudian;
  - **(iv) U-D17 (b, c)** diukur dan dicatat (tidak diandalkan: tidak ada
    aturan yang bergantung padanya);
  - **(v) urutan pemasangan-kembali-lebih-dulu**: permintaan IX yang
    datang sesudah pemasangan kembali yang menunggu mengantre di
    belakangnya;
  - **(vi) penulis yang berjalan lama** (I-2): sesi root memulai `UPDATE`
    borongan di jendela pengangkatan, tanpa kunci backup. Ia diputus,
    `1 1` tercapai segera sesudah pembatalannya, dan P425/P425a menyebut
    id, `user@host`, `UPDATE` dan "sedang dibatalkan" selama itu. Pemegang
    kunci backup (bila ada di varian) tidak diputus;
  - **(vii) agent menyala ulang** di tengah putaran pemasangan kembali di
    jalan replika (muat atau akhir bangun ulang): sesudah menyala, catatan
    "pemasangan kembali tertunda" dibaca, P425 tampil, dan `1 1`
    tercapai tanpa pengangkatan baru.

  Subtest `UD9f_RealPathWithQueuedAppDDL` dan
  `UD9g_RealPathWithAbandonedGrant` hari ini sengaja menegaskan perilaku
  yang salah. Task 9, yang membangun aturan S, **membaliknya** ke perilaku
  yang sudah diperbaiki (dalam batas, ON/ON, galat sampai ke pemanggil,
  tidak ada yang mendarat kemudian). Keduanya menjadi U-D9h.
- **U-D17 (Mn1, Mn3 pemeriksaan ulang 6).** Dua hal:
  - (a) `SET GLOBAL super_read_only = OFF` di belakang GRANT yang
    mengantre di belakang kunci backup: apakah ia menunggu;
  - (b) sebagai `dbpanel_repl` di M dengan kedua bendera ON dan kunci
    backup dipegang sesi lain, setiap pernyataan yang bisa dikirimnya
    (`SET PASSWORD`, `ALTER USER` atas akunnya sendiri, `GET_LOCK`, dan
    yang lain): apakah ada yang menunggu, bukan langsung ditolak
    `read_only`;
  - (c) sebagai akun berhak (root), dengan kedua bendera ON dan kunci
    backup dipegang: apakah DDL dan GRANT mengantre (U-D9g menunjukkan
    GRANT mengantre), dan apa yang terjadi saat kunci backup dilepas
    sementara bendera tetap ON (ditolak 1290 atau berjalan).

  **Tidak diandalkan:** S1 dan S2 sudah membatasi (a), dan S5 memutus
  setiap penunggu di depan pemasangan kembali, termasuk milik
  `dbpanel_repl`. Hasilnya hanya mengubah kalimat R-D11. Sampai (c)
  diukur, rancangan menganggap pernyataan akun berhak bisa mengantre apa
  pun benderanya.
- **U-D15 (m3).** `persisted_globals_load` ON dan `mysqld-auto.cnf` bisa
  ditulis, sehingga M yang dikunci `LockWrites` (`SET PERSIST`) kembali
  baca-saja sesudah MySQL menyala ulang. **Diandalkan. Bila OFF:**
  `lockForPromote` menolak (P416b).
- **U-D16 (m2).** `IS_FREE_LOCK`/`IS_USED_LOCK` mengembalikan NULL pada
  galat. **Tidak diandalkan:** NULL dan galat dihitung "tidak bebas" dan
  "bukan milik sendiri" di setiap pemeriksaan (6.2 butir 5, 6, 8; 6.3; 6.4
  butir 4; U-D14); test unit memeriksanya.
- **U-D10 (A2, A3).** `SET GLOBAL super_read_only = ON` dengan transaksi
  akun SUPER yang terbuka (belum commit) di sesi lain dan
  `lock_wait_timeout = 2`: apakah gagal dalam sekitar 2 detik, dan apakah
  sesudah ON transaksi itu tidak bisa commit. Dipakai oleh pemasangan ulang
  penjaga yang dibatasi (N2) dan `LockWrites` 5b-3c. **Diukur:** dengan
  transaksi terbuka ia tidak menunggu sama sekali (0 detik; commit
  sesudahnya gagal 1290); di belakang kunci backup saja: 0 detik; di
  belakang GRANT yang mengantre: gagal 1205 tepat pada `lock_wait_timeout`
  (2,001 detik), dan `super_read_only` tetap OFF; dengan batas bawaan,
  `KILL QUERY` dari sesi admin mengakhirinya (1317) dan sesinya tetap
  bisa dipakai. Inilah dasar aturan S (6.10): `lock_wait_timeout` di setiap
  sesi, `KILL QUERY` yang dipastikan bila klien menyerah.
- **U-D11 (A9).** `RESET REPLICA ALL` seperti dikirim agent menghapus baris
  kanal (`SHOW REPLICA STATUS` kosong). **Tidak diandalkan:** E2 ditulis
  sebelum `resetReplica`; bila baris masih ada, E3 tetap "ada" dan agent
  hanya lebih ketat.
- **U-D12 (A4).** Tidak berlaku lagi: tanpa pengangkatan, M tidak
  menerima tulisan sesudah `LockWrites`, sama dengan 5b-3c.
- **U-D13.** Dihapus: kunci sewa adalah tanda diterima tanpa pengangkatan
  yang dicari butir ini.
- **U-D14.** Sesi sewa adalah satu `*sql.Conn` yang dipin; pernyataan pada
  sambungan yang sudah putus gagal dan tidak tersambung ulang diam-diam
  (`go-sql-driver/mysql` tidak menyambung ulang; `database/sql` tidak
  mencoba ulang pada `Conn` yang dipin). **Diandalkan**, dan sebagai sabuk
  tambahan, `OpenWrites` di 6.4 (d) didahului pada sesi yang sama dengan
  `SELECT IS_USED_LOCK('dbp-sewa-<nomor>') = CONNECTION_ID()`, yang harus
  1. **Bila driver menyambung ulang:** pemeriksaan itu menangkapnya (sesi
  baru tidak memegang sewa) dan pembukaan ditolak (P400).
- **A8 (banjir sambungan).** `max_connections` atau `max_user_connections`
  yang dipenuhi pemegang sandi `dbpanel_repl` membuat sesi klaim kandidat
  gagal dibuka. **Tidak diandalkan:** kandidat batal sebelum klaim, M masih
  memegang sewa, panel membuka M (gagal aman, R-D4).
- **A10 (`mysql.install` dijalankan ulang).** Apakah memasang ulang MySQL
  menyimpan `mysql.slave_master_info` (E3) dan data. **Tidak diandalkan:**
  E1 dan E2 ada di `/etc/dbpanel`, di luar MySQL; bila datanya hilang,
  server hanya lebih ketat (butuh `set-role master`).

## 13. Verifikasi

**Unit (pelaksana palsu).**

- Bukti E1 sampai E4 dan tak terbaca, di `configure{master}`,
  `setReadOnly{off}`, `claimRole`, `Bootstrap`; urutan baca MySQL lalu
  berkas; `resetReplica` yang berjalan bersamaan.
- E2: ditulis sebelum `releaseRole` dan `resetReplica` (gagal menulis
  menolak); tidak dihapus oleh `set-role` selain master, `settleRebuilt`,
  muat data; dihapus `set-role master` dan `PromoteToMaster`.
- `set-role master` dengan bukti selalu bertanya P394; `--ya` melewati.
- Tabel 5.4: setiap perintah terdaftar dikirim ke `unassigned` bekas
  replika, lalu `configure{master}` dan `setReadOnly{off}`: tetap ditolak.
  Test ini gagal bila perintah baru didaftarkan tanpa baris di tabel.
- Klaim di kandidat: pemeriksaan sebelum klaim, klaim dipegang orang lain
  (P398), menunggu sewa bebas, habis waktu (P398), `nobody` di tengah,
  nomor berganti, sesi klaim putus; pembacaan terakhir membaca sewa bebas
  **sebelum** tanda dan bendera; pemeriksaan ulang di butir 8 (klaim milik
  sendiri, tanda, bendera) gagal di setiap syaratnya; klaim dilepas hanya
  sesudah pernyataan pembuka; penuntasan lewat klaim, bentuk lama, tanpa
  tanda; penggantian nomor berlanjut dengan klaim.
- Sewa: diambil sebelum tanda `-u` ditulis dan sebelum `LockWrites`; gagal:
  P415, tidak ada yang dikunci; penjaga sewa melihat klaim, menulis
  `Claimed` lalu melepas sewa; flock sibuk dilewati tanpa menunggu; ping
  gagal menulis `Claimed` (sesi sewa putus); agent menyala dengan berkas
  ber-`ClaimRule`: `Claimed` (agent menyala ulang) dan sewa tidak diambil
  lagi; tidak ada pernyataan tulis ke MySQL dari penjaga sewa.
- Jalan pembukaan 1, 2, 4, 5 di 6.4 dengan (a) sampai (d); `OpenWrites`
  hanya pada sesi sewa, didahului pemeriksaan `IS_USED_LOCK = CONNECTION_ID()`;
  sesi sewa yang diputus (palsu) membuat pembukaan gagal tanpa membuka;
  driver palsu yang menyambung ulang tertangkap (U-D14); penjaga tetap
  mengkarantina bila calon bisa ditulis.
- CLI `unlock-master`: P404 di setiap bentuk sebabnya; pertanyaan tanpa
  flock; keadaan berubah sesudah "ya"; urutan `nobody` → klaim bebas →
  `OpenWrites`; klaim dipegang: P414, tidak dibuka, keluar 1;
  `errNoReplAccount` dianggap `nobody` selesai (m2).
- Pemasangan ulang penjaga: `LockWrites` dengan `lock_wait_timeout = 2`
  yang habis waktu tidak menahan `promoteMu` lebih dari sekitar 2 detik
  dan dicoba lagi di putaran berikutnya (N2).
- Aturan S (6.10), dengan sambungan palsu: setiap GRANT, REVOKE,
  `LockWrites`, pemasangan kembali dan `OpenWrites` didahului `SET SESSION
  lock_wait_timeout` (termasuk `liftHold.conn` dan cabang gagal
  `liftGate.begin`); konteks yang habis di tengah pernyataan mengirim
  `KILL QUERY` lewat sesi lain dan tidak melapor atau melepas flock
  sebelum PROCESSLIST menunjukkan utas itu berhenti; `KILL` bila 15 detik
  lewat; S3 dicatat. S4: baris `BACKUP LOCK` yang dipegang berarti tidak
  ada `SET GLOBAL super_read_only = OFF` yang terkirim; `performance_schema`
  tak terbaca berarti lanjut. S5: pemasangan kembali dikirim lebih dulu,
  lalu `KILL QUERY` setiap 100 ms untuk penunggu yang memegang IX, kecuali
  sambungan agent, utas latar dan replikasi, dan sesi pemegang kunci
  backup; belum `1 1` dalam 5 detik: P425/P425a seketika, eskalasi P427
  hanya di karantina dan akhir bangun ulang; pengangkatan yang tidak
  dipasang kembali tidak memutus apa pun; satu test per pembantu
  (`boundedExec`, `liftedWrite`) mencakup setiap cabang; kunci
  pengangkatan tetap dipegang selama belum `1 1`; CLI mencetak P426 sesudah 60 detik, selalu
  dengan kalimat SQL. P413 tanpa pemegang kunci backup dan dengan 1205
  memakai kalimat "coba lagi" (Mn-c). Sesudah S2 memastikan utas berhenti, teks dipilih
  dari bendera dan tanda yang dibaca ulang (`nobody` yang ternyata
  tertulis: bukan P413). S1: GRANT dan pengangkatan karantina 2 detik;
  `LockWrites` `lockForPromote` 10 detik.
- Tanda `-u` tanpa berkas kunci di M baca-saja (I2 pemeriksaan ulang 6):
  agent menulis `nobody` dengan S4; panel `setReadOnly{off}`,
  `unlockPromote` dan `unlock-master --ya` menolak dengan P418a; tanpa
  `--ya` jalannya `nobody` lebih dulu lalu P413 dan P417.
- AG2-5: replika menjawab lalu menolak login: `lockForPromote` menolak
  dengan P405 sebelum `LockWrites` (tidak ada berkas kunci, tidak ada tanda,
  `read_only` tidak berubah); tidak terjangkau: dibuang seperti hari ini.
- AG2-4: di atas batas, kandidat menolak di langkah 1 dan 3 sebelum klaim:
  P407 bila sewa M dipegang, P407b bila sudah bebas (N4); daftar yang tumbuh
  di antara langkah 3 dan 7: P407b; pembersihan tetap menambah.
- C2: panel tidak mengirim `LockRemainingSec`/`LockDeadline` dan tidak
  memasang kunci ulang selama `PromoteLockClaimed`; kandidat yang membaca
  sewa bebas menuntaskan dengan `lockBy` nil; kandidat dengan sewa
  dipegang dan `lockBy` di bawah batas menolak sebelum klaim.
- C3: P404 menyebut server_uuid dari `CandidateUUID`, bukan host
  pilihan panel; daftar host dicatat agent tercetak terpisah dari alamat
  panel. P403 tidak menyebut halaman replika.
- I4: `unlock-master` di peran `unassigned`, `replica`, `quarantined` dengan
  kunci diklaim mencetak P404, dan sesudah "ya" menulis E2 sebab P392d. Di
  `unassigned`, `setReadOnly{off}` dari panel lalu ditolak dengan P392d. Di
  `replica` dan `quarantined`, E2 tertulis dan `setReadOnly{off}` ditolak
  oleh penolakan peran yang ada (`replicaLike`), yang menjawab lebih dulu.
- M5: sesudah "ya", `nobody` ditulis sebelum `OpenWrites`/hapus berkas;
  `nobody` gagal: P413, tidak dibuka, keluar 1, tanda `-u` dan berkas
  `Claimed` tetap.
- N3: P392d dan P394 bentuk P392d menyebut server_uuid kandidat, bukan
  "master lama".
- AG2-6: kematian di setiap titik pemasangan, lalu agent menyala: pasangan
  lama utuh atau baru utuh. PC2-1: setiap kegagalan sesudah token sah
  meninggalkan token belum terpakai (sebelum transaksi) atau baris audit.
- Setiap teks P392 sampai P433 (tanpa P406), termasuk P408b, kata demi kata, termasuk P392d,
  P392e, P407b, dan P411 hanya bila salam dijawab; setiap teks pembacaan
  terakhir tidak menjanjikan pembukaan oleh panel.
- Setiap perintah terdaftar ke master yang dipin dan dikonfigurasi: tidak
  ada yang menghentikan mysqld (5.7).

- Aturan muat (5.2a, R223), dengan sambungan palsu: kelima perintah di
  `unassigned`, `replica`, `quarantined` dengan bendera OFF/OFF, ON/OFF,
  dan ON/ON dengan nilai tersimpan OFF: `LockWrites` terkirim lewat
  `boundedExec`, lalu perintah lanjut dengan P431. ON/ON yang menyala
  ON/ON: tidak ada `LockWrites`, tidak ada P431. P430 untuk keempat
  sebabnya, masing-masing dengan kalimat keadaan yang dibaca ulang
  (termasuk "kini baca-saja" sesudah `LockWrites` yang berhasil sebagian
  atau seluruhnya), kalimat peran, dan jalan keluarnya sendiri, tanpa
  pernyataan atau klaim lain; P431 dua bentuk. `startReplica` ke `releaseHold` di bawah
  catatan promote: hanya nilai tersimpan yang dikunci, bila perlu. Balapan `setReadOnly{off}` dengan
  `dumpFrom` lewat kait di dalam `muatBukaMu`: tidak pernah berakhir
  dengan server bisa ditulis yang memegang E1. `configureReplication`
  mengklaim E1 sebelum pernyataan pertama. Tabel perintah (m-1): setiap
  perintah yang mengirim `CHANGE REPLICATION SOURCE` atau `START REPLICA`
  ada di daftar, atau menolak tanpa kanal.
- Aturan 5.2b, dengan sambungan palsu: `resetReplica` dan `releaseRole` di
  `replica` dan di `unassigned` dengan bukti, dan `restart` di `replica`,
  `quarantined` dan `unassigned` dengan bukti. Nilai tersimpan OFF atau
  tidak ada, dengan blok tanpa `read_only`: `LockWrites` terkirim lebih
  dulu, lalu P431. P432 untuk keempat sebabnya, tanpa E2, tanpa pernyataan
  replikasi, tanpa pelepasan pin, dan tanpa restart. `restart` dengan blok
  replika ON dan bendera OFF sekarang: tidak ada `LockWrites`. `unassigned`
  tanpa bukti: tidak ada yang dikirim. Sesudah menyala dengan bendera OFF:
  `LockWrites`, lalu P433 dalam dua bentuknya.
- `TestPanelCommandTableKeepsEvidence` (mysqld sungguhan): lewatan
  pemeriksaan baca-saja sesudah `restart` dihapus. Sesudah `restart`,
  kedua bendera ON. Varian baru tanpa `setReadOnly{on}`, dengan replika
  yang dikunci lewat `SET GLOBAL` saja (urutan R225): sesudah `releaseRole`
  nilai tersimpan ON (P431), dan sesudah `restart` server baca-saja.
- P429: `claimRole` ditolak sesudah blok ditulis: teksnya P429, bukan
  "tidak ada yang diubah". Ketiga jenis bukti (`replica`, `claimed`,
  `unreadable`) memakai kalimatnya sendiri. Bentuk kedua `(%s)` menyebut
  nilai tersimpan dan konfigurasi dengan `tidak ada`, dan bentuk
  `persisted_globals_load OFF`.

**Ujung ke ujung baru (`e2e_5b3d_test.go`), per anti-tujuan "dua master".**

- `TestE2EHostileReleaseThenOpenRefused`: urutan AG2-1 penuh (stop, reset,
  release, configure master, setReadOnly off) ke replika B: ditolak P392;
  hanya M yang bisa ditulis. Varian: lewat `monitor.configure` petunjuk
  master; lewat `dropDatabases` + `dumpFrom` sumber yang dipin; replika
  buatan tangan tanpa pin (E3, lalu E2 sesudah reset); E4 saja (pin dihapus
  root `set-role unassigned`).
- `TestE2EHostileReleaseThenRestartReadOnly` (R225): replika B buatan
  tangan yang dikunci lewat `SET GLOBAL` saja: `stopReplica`,
  `resetReplica`, `releaseRole`, `mysql.restart` dari panel, lalu MySQL
  dimatikan paksa dan dinyalakan di luar panel. Setiap kali B menyala
  ON/ON, dan pembukaan dari panel ditolak P392. **Lepas replika** pada
  replika buatan panel: tanpa P431.
- `TestE2EDetachThenPrepareMasterNeedsRoot`: operator jujur: **Lepas
  replika**, baris merah P395/P396, `set-role master` (P394, "ya"),
  **Siapkan master**, **Buka kunci master** tuntas.
- `TestE2EFakeCandidateCannotReopenMaster`: AG2-2 dengan mysqld kedua yang
  memakai server_uuid B (salinan `auto.cnf`) di port lain sebagai F, dump
  dari M sebagai `dbpanel_repl`: `lockForPromote` untuk F, promote ke B asli:
  B mengklaim, M melepas sewa, B membuka. Lalu `unlockPromote` dan tenggat
  penjaga: ditolak P400; M tetap baca-saja. Hanya B yang bisa ditulis.
  Varian: F memegang klaim sendiri (6.7); sesi `dbpanel_repl` mencoba
  `RELEASE_LOCK` dan `KILL` pada sesi sewa: gagal, sewa tetap dipegang.
- `TestE2EAbortAfterClaimHasExits`: kegagalan disuntik sesudah sewa bebas: panel
  menampilkan P403 tanpa **Buka kunci promote**; **Ulangi dari tahap ini**
  tuntas; varian kedua: `unlock-master` mencetak P404, "ya", M bisa ditulis,
  B replika.
- `TestE2EMasterRestartDuringLock`: restart MySQL M (dan, varian, agent M)
  selama kunci, sebelum klaim: sewa hilang, `Claimed` (sebab tercatat),
  penjaga dan **Buka kunci promote** tidak membuka (P400); **Ulangi** tuntas;
  varian: `unlock-master` dengan "ya" membuka M dan B tetap replika.
- `TestE2EMasterRestartAfterClaim`: restart MySQL M sesudah sewa bebas:
  `Claimed` bertahan, penjaga tidak membuka; B tuntas; M dikarantina.
- `TestE2EUnlockMasterRaceWithCandidate` (A1, N1): kait di kandidat di
  antara pembacaan terakhir dan pemeriksaan ulang butir 8, lalu
  `unlock-master` dengan "ya": CLI menolak P414 selama kandidat memegang
  klaim; kandidat dilepas dari kait, membaca `nobody`, batal; CLI dijalankan
  lagi dan membuka M. Varian: kait di antara butir 6 dan penulisan catatan.
  Tidak pernah keduanya bisa ditulis.
- `TestE2EOpenThenLoadLocksFirst` (R223): agent F baru tanpa peran:
  `setReadOnly{off}` (terbuka), lalu `dumpFrom` dari M: F dikunci ON/ON
  (juga sesudah restart) sebelum muat, P431 di log, E1 diklaim; lalu
  `setReadOnly{off}` dan `configure{master}` dari panel ditolak (P392);
  sesudah `stopReplica` dan `resetReplica` F tetap baca-saja. Varian
  `configureReplication`, `cloneFrom`, `configure{replica}` tanpa restart,
  dan `configure{master}` di F baru: hasil yang sama. Varian
  `persisted_globals_load` OFF dengan blok tanpa `read_only`: P430, tidak
  ada yang dimuat.
- `TestE2EAppsOnlyReplicaRoutineWork` (I-1 pemeriksaan ulang 9): replika
  dengan `super_read_only` OFF (dibuat lewat SQL root): resync, ganti TLS,
  ganti filter dan **Mulai replikasi** tuntas tanpa P430, dengan P431 di
  log sekali, dan replika menjadi ON/ON.
- `TestE2ECreateReplicaUnaffected` (R223): **Buat replika** yang jujur ke
  server baru dan ke server yang dilepas (**Lepas replika**), lewat dump
  dan lewat clone: tuntas tanpa P430, P431, P432 dan P433 (langkah
  `restart` tidak mengirim `LockWrites`).
- `TestE2EMixedOldMarkerRefused`: tanda 62 karakter di M: P408; kandidat
  5b-3c disimulasikan dengan pengurai lama: menolak `-u`.
- `TestE2EListedReplicaAuthRefusedNoLock` (AG2-5): replika dalam daftar
  dengan sandi berbeda: promote ditolak P405, M tetap bisa ditulis dan tidak
  punya berkas kunci; `forget-replica` dengan host dari teks, lalu promote
  tuntas.
- `TestE2EClaimedPastDeadlineFinishes` (C2): batas waktu kunci dipendekkan,
  kegagalan disuntik sesudah sewa bebas, batas lewat, **Ulangi** tuntas.
- `TestE2ENoLiftDuringPlannedPromote` (N2): selama promote terencana penuh,
  dengan transaksi akun SUPER terbuka dan sesi `dbpanel_repl` yang
  mengambil `LOCK INSTANCE FOR BACKUP` **sesudah** `LockWrites`,
  `super_read_only` M tidak pernah OFF sampai M dikarantina atau dibuka;
  promote tuntas. `nobody` karantina tidak mengangkat selama kunci backup
  dipegang (S4) dan tertulis sesudah dilepas.
- `TestE2EPromoteRefusedDuringBackupLock` (6.7, 6.10): kunci backup
  dipegang sebelum promote: promote ditolak P416c yang menyebut sesi
  pemegangnya, M tetap bisa ditulis, tidak ada berkas kunci, tidak ada
  sewa, tidak ada tanda yang mendarat sesudah kunci backup dilepas.
- `TestE2EAbandonedMarkerNeverLands` (6.10 S2): kunci backup dipegang,
  pemeriksaan S4 dilewati lewat kait, konteks `nobody` CLI dibatalkan di
  tengah GRANT: CLI baru melapor sesudah PROCESSLIST tidak lagi
  menunjukkan GRANT itu; sesudah `UNLOCK INSTANCE` dan jeda, tidak ada
  tanda baru, dan bendera `1 1`.
- `TestE2EPutBackBehindQueuedStatement` (6.10 S5, R-D11): kait di sela S4
  dan GRANT mengambil kunci backup; sesi root mengantrekan GRANT lain dan
  sesi aplikasi ber-SUPER mengirim `CREATE DATABASE` di dalam jendela;
  sebelum pemasangan kembali keduanya diputus (galat 1317 di kliennya),
  pemegang kunci backup tidak diputus, bendera `1 1` tanpa P425; sesudah
  `UNLOCK INSTANCE` tidak ada database atau tanda baru (U-D9h). Varian dengan sesi admin agent diputus
  lewat kait: status P425 dan CLI P426 (60 detik dipendekkan), kandidat
  yang menyala dengan **Ulangi** menolak (bendera ON/OFF); sesudah sesi
  admin kembali, bendera `1 1` dan P425 hilang.
- Subtest ukur `UD9f_RealPathWithQueuedAppDDL` dan
  `UD9g_RealPathWithAbandonedGrant` (`A/claim_measure_test.go`) dibalik
  oleh Task 9 dari "menegaskan perilaku hari ini" ke syarat U-D9h (12, R219).
  GRANT di UD9g dikirim saat kedua bendera ON.
- `TestE2EQuarantineLiftBounded` (I1 pemeriksaan ulang 6): M dikarantina,
  kandidat sudah master; kait mengambil kunci backup di sela S4 dan GRANT
  dan sesi root mengantrekan DDL: `super_read_only` M OFF paling lama
  sekitar 2 detik ditambah satu putaran pemutusan; sesi aplikasi ber-SUPER
  yang menulis terus mendapat galat sesudah itu; dengan sesi admin
  diputus lewat kait, status memuat P425a.
- `TestE2ELateLockWritesWithLeftoverMarker` (I2 pemeriksaan ulang 6):
  `lockForPromote` dengan kunci backup dan penunggu di depan `LockWrites`,
  sesi admin diputus lewat kait (S3): P416; sesudah penahan selesai dan
  `LockWrites` mendarat (M `1 1`, tanda `-u`, tidak ada berkas kunci):
  panel **Buka kunci master** dan `unlock-master --ya` menolak dengan
  P418a; agent menulis `nobody` dalam 30 detik; kandidat yang disuruh panel
  palsu membuka dengan nomor itu menolak sepanjang test.
- `TestE2EUlangiAfterCapFull` (N4): P407b, lalu **Ulangi** mencetak P407b
  lagi (bukan P407), lalu `unlock-master` membuka M.
- `TestE2ELockRefusedWhileClaimHeld` (C1 pemeriksaan ulang 2, m9): sesi
  `dbpanel_repl` memegang klaim sebelum promote: promote ditolak P416a, M
  tetap bisa ditulis, tidak ada berkas kunci, tidak ada sewa.
- `TestE2EForcedUnlockAgainstReconnectingHolder` (C1, m7): sesudah M
  diklaim, skrip pemegang klaim yang menyambung ulang dalam milidetik dan
  sesi kedua yang memegang `LOCK INSTANCE FOR BACKUP`; kandidat
  dihentikan. `unlock-master --ya` keluar 1 dengan P413 (seketika, dengan
  pemegang kunci backup, tanpa mengangkat; bendera `1 1` sepanjang) dan
  menyebut jalan terakhir; `unlock-master` tanpa `--ya` mencetak P413 lalu P417, menolak
  jawaban selain `buka paksa`, lalu membuka M. Sesudah kunci backup
  dilepas, agent M menulis `nobody` dalam 30 detik (P418 hilang). Selama
  P418, `lock-master` dan penguncian dari panel ditolak. Kandidat yang
  agentnya dinyalakan lagi dengan **Ulangi** menolak (bendera M OFF).
  Varian (I1 pemeriksaan ulang 3): klaim bebas dan `nobody` tertahan;
  selagi CLI menunggu `buka paksa`, **Ulangi** dijalankan untuk kandidat
  yang masih berjalan: bila kandidat mengklaim lebih dulu, CLI berhenti
  dengan P414; bila CLI lebih dulu, kandidat gagal di butir 4. Tidak pernah
  keduanya bisa ditulis.
- `TestE2ELeaseNameHeldByOther` (I1, m9): sesudah M melepas sewa, sesi
  lain mengambil nama sewa; kandidat batal P398 dengan sebab "masih
  dipegang sambungan id …" yang menyebut id sesi itu.
- `TestE2EOpenKeepsLeaseUntilNobody` (m4): `nobody` sesudah `OpenWrites`
  milik agent gagal (kunci backup); sewa tetap dipegang sampai `nobody`
  tertulis; kandidat yang menunggu tidak pernah membaca sewa bebas selagi
  tanda masih `-u`.
- `TestE2ELockFailureReleasesLease` (m6): `LockWrites` gagal sesudah sewa
  diambil: tidak ada berkas kunci, sewa dilepas, M bisa ditulis.

**Yang harus tetap lulus.** Seluruh `e2e_5b3c_test.go`, `e2e_5b3b_test.go`,
`TestE2EPromotePlanned`, `TestE2EPromoteEmergency`, `e2e_oldmaster_test.go`,
`e2e_held_test.go`, `e2e_replica_test.go`, `e2e_gate_test.go`,
`TestE2EMasterWithPersistedReadOnly`. Test yang hari ini menyiapkan master
dari bekas replika tanpa root diubah untuk menjalankan `set-role master`
dulu, dicatat di laporan pelaksana.

**Tidak bisa dibuktikan di mesin ini:** biner agent lama yang asli,
jaringan yang benar-benar diputus atau disadap, versi MySQL lain, VM yang
dijeda tepat di antara pemeriksaan ulang kandidat dan pernyataan
pembukanya (R-D9; test memakai kait sebagai gantinya).

## 14. Pembagian tugas (garis besar)

1. D1 Pengukuran U-D1 sampai U-D11 dan U-D14 sampai U-D16; U-D12 dan
   U-D13 dicatat "tidak berlaku". Yang diandalkan untuk bagian B: U-D1,
   U-D2, U-D14, U-D15, U-D9 (dengan aturan S, 6.10) dan U-D10.
   Setiap hasil yang lain dari dugaan memakai baris "Bila" di bagian 12
   sebelum D2 dimulai.
2. D2 Bukti bekas replika dan catatan E2 (agent).
3. D3 Aturan bekas replika di `configure`, `setReadOnly`, `claimRole`,
   `Bootstrap`; P392 (a sampai d), P392e, P393.
4. D4 `set-role master` dengan bukti: P394, P411 (salam ke pin sumber),
   P412, hapus E2.
5. D5 Panel bagian A: `OpenNeedsRoot`, baris "Bekas replika" P395/P396,
   P397a.
6. D6 Bentuk tanda `-u`, pengurai, glos P399, aturan sesudah-muat.
7. D7 Berkas kunci: `ClaimRule`, `LeaseConn`, `Claimed`, `ClaimCause`;
   `lockForPromote` memeriksa klaim bebas dan `persisted_globals_load`
   (P416), mengambil sewa lalu menulis `-u` (P415); gagal sesudah sewa
   melepasnya (m6).
8. D8 Sesi sewa dan penjaga sewa (agent master); pemasangan ulang penjaga
   dengan `lock_wait_timeout = 2`.
9. D9 Jalan pembukaan di master: pemeriksaan (a) sampai (d) di dalam
   `openAndRemove`, `OpenWrites` pada sesi sewa; P400 sampai P402;
   `setReadOnly{off}` di bawah kunci di semua peran.
10. D10 Kandidat: pemeriksaan sebelum klaim, klaim, menunggu sewa bebas,
    pembacaan terakhir, pemeriksaan ulang butir 8, klaim dipegang sampai
    pembukaan selesai; penuntasan tanpa batas waktu (C2); batas P407/P407b
    sebelum klaim (N4); P398, P408.
11. D11 CLI `unlock-master` dengan kunci kandidat di semua peran: P404
    dengan server_uuid dan host tercatat, `nobody` lebih dulu (P413), klaim
    harus bebas (P414), jalan terakhir buka paksa (P417, tanpa `--ya`,
    berkas `promote-forced`), E2 di peran bukan master; tanda tertinggal:
    `nobody` diulang setiap 30 detik, P418, penolakan mengunci.
12. D12 AG2-5: penolakan di `lockForPromote` sebelum `LockWrites` (P405).
13. D13 Panel bagian B: `PromoteLockClaimed`, kotak P403, tombol dan
    peringatan; tanpa kunci ulang dan tanpa batas waktu kunci selama
    diklaim (C2); kalimat P393 tambahan bila D16 membuktikan jalannya.
14. D14 AG2-4 (P407 sebelum klaim), AG2-6 dengan aturan kepercayaan
    direktori sementara.
15. D15 PC2-1 (P410), pemakaian token dengan pemeriksaan jumlah baris.
16. D16 Ujung ke ujung bagian 13, ditambah dua pemeriksaan jalan keluar:
    **Lepas replika** tuntas pada agent `unassigned` (untuk P393), dan
    **Pasang ulang agent** memperbarui berkas program agent (untuk P408).
17. D17 README dan Panduan: P397b, P409, "Memperbaiki baris merah".

## 15. Kesalahan pembangunan yang paling mungkin

1. **Penjaga sewa atau jalan pembukaan menunggu kunci.** Misalnya penjaga
   sewa mengambil `promoteMu` atau flock dengan menunggu, sehingga sewa
   dilepas terlambat di bawah antrean AG-3 dan setiap promote batal sesudah
   klaim.
   Tertangkap oleh: test flock sibuk, dan test promote dengan `promoteMu`
   dipegang.
2. **Kandidat membaca tanda dan bendera sebelum sewa bebas**, atau menerima
   sewa yang dipegang. Tertangkap oleh: test urutan pembacaan terakhir dan
   `TestE2EFakeCandidateCannotReopenMaster`.
3. **Bukti yang tak terbaca dibaca "tidak ada"**, atau E2 dihapus oleh
   jalan selain dua yang disebut. Tertangkap oleh: test bukti tak terbaca
   dan tabel 5.4.
4. **Teks yang menjanjikan tombol yang tidak bekerja** sesudah klaim
   (misalnya "panel membuka kunci" di teks pembacaan terakhir, atau **Buka
   kunci promote** yang masih ditawarkan). Tertangkap oleh:
   `TestE2EAbortAfterClaimHasExits` dan test kata demi kata.
5. **Pemeriksaan klaim diletakkan di `openUnderSign` sebelum pembacaan
   replika**, bukan di dalam `openAndRemove` di bawah flock yang sama
   dengan `OpenWrites`. Tertangkap oleh: test jalan pembukaan dengan klaim
   diambil di antara pembacaan replika dan `OpenWrites`.
6. **`OpenWrites` dijalankan pada sambungan kolam, bukan sesi sewa**, atau
   sewa diambil ulang sesudah putus. Satu kesalahan ini membuka kembali
   AG2-2. Tertangkap oleh: test sesi sewa yang diputus dan
   `TestE2EMasterRestartDuringLock`.
7. **Kandidat melepas klaim sebelum pernyataan pembuka**, atau tidak
   memeriksa ulang di butir 8. Tertangkap oleh:
   `TestE2EUnlockMasterRaceWithCandidate`.
8. **Berkas kunci dihapus atau `OpenWrites` dijalankan sebelum `nobody`**
   di CLI, atau CLI membuka tanpa klaim bebas. Tertangkap oleh: test urutan
   CLI.
9. **Pernyataan ditinggalkan di server** (6.10): sambungan ditutup saat
   konteks habis, tanpa `lock_wait_timeout` dan tanpa `KILL QUERY` yang
   dipastikan, sehingga tanda mendarat sesudah kegagalan dilaporkan atau
   `super_read_only` tertinggal OFF. Tertangkap oleh: test aturan S dan
   `TestE2EAbandonedMarkerNeverLands`.

## 16. Yang diserahkan kepada pelaksana

- Nama fungsi pembantu, nama bidang proto (`OpenNeedsRoot`,
  `PromoteLockClaimed` adalah usulan), bentuk berkas `former-replica` dan
  bidang klaim di berkas kunci, selama aturan baca-tak-terbaca 5b-3c
  dipakai.
- Letak pemeriksaan sebelum klaim dan klaim di setiap jalur pembukaan
  pertama (`recheckOldSource`, `ownWritesRecheck`, `oldMasterProof` di
  `openNoChannel`, dan yang lain yang ditemukan), selama urutan 6.2 berlaku
  di semuanya.
- Interval penjaga sewa (paling lama 250 ms) dan batas tunggu kandidat (20
  detik), boleh disesuaikan dengan hasil U-D4. Sisa kunci 2 menit hanya
  diperiksa sebelum klaim, selama sewa masih dipegang (m4).
- Letak baris gerbang "Bekas replika" dan kotak P403 di templat, mengikuti
  sistem desain rencana 6.
- Kalimat log agent (bahasa Inggris).
- Menjalankan `graphify update .` sesudah kode berubah.

## 17. Pertanyaan untuk pemilik

**Diputuskan pemilik 2026-12-12: keempatnya "ya".** Isi dokumen ditulis
untuk jawaban itu. Pertanyaan dan akibat terburuknya disimpan di bawah
sebagai catatan keputusan.

1. **Penyamaran master lama lewat jaringan yang dibobol dicatat sebagai
   batas, dan promote darurat tetap tanpa langkah root (R-D1)?** Akibat
   terburuk: jaringan yang dibobol bersama panel yang dibobol menghasilkan
   dua master yang sama-sama ditulis. Ini sudah ada sebelum rencana ini.
   Menutupnya butuh master yang mengunci dirinya sendiri saat jaringan
   terganggu (tulisan aplikasi berhenti) atau langkah root di setiap
   promote. Saran: ya. **Keputusan: ya.**
2. **Bila agent atau MySQL master lama menyala ulang, atau sambungan kunci
   sewanya terputus, selama kunci promote, master lama tetap terkunci
   sampai operator menekan "Ulangi" atau root menjalankan
   `unlock-master`?** Akibat terburuk: aplikasi tidak bisa
   menulis ke master lama sampai salah satu itu dilakukan; tidak ada data
   yang hilang. Ini menggantikan pengangkatan `super_read_only` revisi 2,
   yang tidak bisa dibatasi dengan jujur. Saran: ya. **Keputusan: ya.**
3. **Promote ditolak di depan bila replika dalam daftar menjawab tetapi
   menolak login (AG2-5)?** Akibat terburuk: promote lebih sering ditolak
   selagi ada replika yang salah atur; master tetap bisa ditulis. Saran:
   ya. **Keputusan: ya.**
4. **`unlock-master` punya jalan terakhir "buka paksa" (hanya tanpa
   `--ya`, root harus mengetik `buka paksa`) untuk master lama yang ditahan
   terkunci oleh orang lain?** Tanpanya, siapa pun yang tahu sandi
   `dbpanel_repl` bisa membuat master lama baca-saja tanpa jalan keluar.
   Akibat terburuk dengan jalan ini: root yang mengetik `buka paksa` tanpa
   menghentikan agent di server kandidat bisa membuat dua master (R-D10).
   Saran: ya. **Keputusan: ya.**

## 18. Perubahan setelah pemeriksaan

| Id | Ditutup di | Inti perubahan |
|---|---|---|
| C1 | 6.3 | Tidak ada lagi tanda diterima yang harus ditulis ulang: M melepas sewa (tanpa tulisan MySQL), dan sewa yang hilang karena restart juga berarti "diklaim". **Ulangi** tidak menunggu apa pun dari M. |
| C2 | 6.2, 8, 9 (P400) | Selama diklaim panel tidak memasang kunci ulang dan tidak mengirim batas waktu; batas 2 menit hanya diperiksa selama sewa dipegang. |
| C3 | 6.4, 9 (P403, P404), 11 (R-D8) | Pemeriksaan root bersandar pada server_uuid kandidat dan host yang dicatat agent M; root menghentikan agent di server itu lalu memeriksanya. |
| I1 | 6.3 | Ditutup dengan menghapus pengangkatan (lihat N2). |
| I2 | 6.2, 9 (P407, P407b), 10 | Batas daftar diperiksa sebelum klaim. |
| I3 | 9 (P401) | P401 hanya menyebut `unlock-master`. |
| I4 | 6.4, 9 (P392d, P404), 13 | `unlock-master` di semua peran mencetak P404 dan menulis E2. |
| I5 | 5.1, 9 (P392e) | Kalimat sendiri yang benar. |
| I6 | 12 | Setiap U-D punya baris "Bila"; U-D14 ditambah. |
| N1 | 6.2 butir 8, 6.4 (CLI), 9 (P404, P414), 11 (R-D9), 13 | Kandidat memegang klaim sampai pernyataan pembukanya selesai dan memeriksa ulang klaim dan tanda tepat sebelum membuka. CLI menulis `nobody` dulu, lalu menuntut klaim bebas (P414). Kandidat mati atau tak terjangkau dijelaskan; sisa sempit R-D9 dinyatakan. |
| N2 | 4 (g), 6.1, 6.3, 11 (R-D5), 12, 17 (Q2) | Pengangkatan dihapus. Kunci sewa: M membuka sendiri hanya lewat sesi yang memegang sewa tanpa putus; kandidat membuka hanya bila sewa bebas. Pemasangan ulang penjaga dibatasi `lock_wait_timeout = 2`. Pertanyaan 2 menyebut harga baru dengan akibat terburuknya. |
| N3 | 9 (P392d, P394) | Teks P392d dan P394 bentuk P392d menyebut server dengan server_uuid kandidat dan pemeriksaannya. |
| C1 (pemeriksaan ulang 2) | 6.3 (`lockForPromote`), 6.4 butir 6 dan "tanda tertinggal", 6.7, 9 (P413, P414, P416 sampai P418), 11 (R-D4, R-D10), 13, 17 (Q4) | `lockForPromote` menolak selama klaim dipegang (M tetap bisa ditulis). `unlock-master` tanpa `--ya` punya jalan terakhir buka paksa dengan pertanyaan sendiri (ketik `buka paksa`), yang menyebut syarat, pemegang, dan akibatnya; sesudahnya agent mengulang `nobody` dan M tidak bisa dikunci lagi sampai tertulis. Sisa R-D10. |
| I1 (pemeriksaan ulang 3) | 6.4 butir 6 (pagar klaim), 9 (P417), 11 (R-D10), 13 | Sesudah `buka paksa`, di bawah flock dan tanpa menunggu, CLI mengambil tanda klaim sendiri dan memegangnya sampai `OpenWrites` selesai, atau menuntut pemegang yang sama dengan yang ditampilkan P417; lain: P414, keluar 1. Kandidat dari Ulangi selama jeda tidak bisa membuka. R-D10 dipersempit. |
| I1 (pemeriksaan ulang 2) | 6.2 butir 5, 9 (P398) | Sebab P398 menyebut id pemegang nama sewa, tanpa menyebutnya agent M. |
| N4 | 6.2 butir 1, 9 (P400, P403, P407, P407b) | Batas penuh sesudah sewa bebas memakai P407b (`unlock-master`); "Ulangi" di P400/P403 bersyarat "selama kandidat menerimanya". |

**Pertanyaan penyusun rencana (2026-12-12)**, satu jawaban di setiap bagian:

| No | Pertanyaan | Jawaban dan tempatnya |
|---|---|---|
| 1 | Tanda `-k` | Tidak ada; satu-satunya bentuk baru `-u`, pengurai menolak akhiran lain (6.1). Aturan pembukaan kandidat dirumuskan sekali (6.2) dan dirujuk dari 6.9. |
| 2 | Daftar pengukuran | U-D1 sampai U-D11 dan U-D14 sampai U-D16 diukur; U-D12, U-D13 tidak berlaku; U-D15 diandalkan (12, 14 butir 1). |
| 3 | Urutan sesudah M membuka diri bila `nobody` gagal | "Urutan pembukaan" di 6.4: `OpenedAt` → `OpenWrites` → `OpenDone` → `nobody` → hapus berkas (selalu) → lepas sewa hanya sesudah `nobody`. Penjaga tidak mengunci ulang berkas ber-`OpenDone` (pemeriksaan ulang 4 I1). Tabel crash di 6.4. **Perilaku keselamatan berubah.** |
| 4 | Test I4 | P392d di `unassigned`; di `replica`/`quarantined` E2 tertulis dan penolakan peran menjawab (13). |
| 5 | Baris "Bekas replika" | Satu aturan di 5.5, dirujuk 8: `OpenNeedsRoot` + `OpenNeedsRootKind`; merah untuk jenis apa pun; P395 hanya jenis `replica` dengan pin. |
| 6 | Teks pembacaan terakhir sesudah klaim | P421 (pengganti P370), kalimat P422; P385 tidak tercapai sesudah klaim (6.9). |
| 7 | Peringatan "master terkunci" saat diklaim | P420 (8, 9). |
| 8 | Teks gagal menulis E2 | P419 (5.1). |
| 9 | Cadangan P408 | P408b (9). |

**Pemeriksaan ulang 4:**

| Id | Ditutup di | Inti perubahan |
|---|---|---|
| I1 | 6.1, 6.4 "Urutan pembukaan" | Bidang kedua `OpenDone`, ditulis hanya sesudah `OpenWrites` berhasil; penjaga hanya melewati pemasangan ulang bila `OpenDone` ada. `OpenedAt` tanpa `OpenDone` dibaca "tidak dibuka": dipasang ulang dan cabang karantina tetap berjalan. Tabel titik crash diperbarui. **Perilaku keselamatan berubah.** |
| Mn1 | 6.4 | `Claimed` hanya bila sewa benar-benar hilang. |
| Mn2 | 6.4 | Laporan berhasil sesudah butir 5; berkas ber-`OpenDone` tidak pernah dipasang ulang. |
| Mn3 | P420 | Tidak menyebut alamat kandidat dari panel; kalimat C3 ditambahkan. |
| Mn4 | P421, 6.9 | Kalimat jalan keluar sendiri: bangun ulang atau `unlock-master`; "jangan buka dengan tangan" dipertahankan. |
| Mn5 | 6.4 tabel | Baris sesi sewa diputus dengan agent hidup, dan baris jalan CLI. |

**Pemeriksaan ulang 5:**

| Id | Ditutup di | Inti perubahan |
|---|---|---|
| Mn-a | 6.4 "Bila berkas kunci tidak bisa ditulis", P423, P424 | `OpenedAt` gagal: berhenti sebelum `OpenWrites`. `OpenDone` gagal: lanjut menghapus berkas; bila itu pun gagal, jalan itu mengunci lagi sendiri. |
| Mn-b | 6.1, 6.4 | Agent menilai sewa dari sesi hidupnya sendiri; CLI memakai `LeaseConn` bersama `LeaseStart`, dan ragu berarti "diklaim". |

**Pengukuran U-D9 (ulang) dan U-D2 (revisi 9):**

| Id | Ditutup di | Inti perubahan | Tugas rencana (penomoran baru) |
|---|---|---|---|
| U9-1 | 3, 6.10 S1, 6.3, 13 | `lock_wait_timeout` sesi pada setiap GRANT, REVOKE, `LockWrites`, pemasangan kembali dan `OpenWrites`; yang belum ada: `liftHold.conn`, cabang gagal `liftGate.begin`, `ensureLocked`. | Task 9 (`ensureLocked`, `liftGate`, `markPromote`: penguatan 5b-3c yang hidup, pohon hanya lebih kuat) |
| U9-2 | 6.10 S2, S3, 15 butir 9 | Tidak pernah meninggalkan pernyataan: `KILL QUERY` lewat sesi admin, dipastikan lewat PROCESSLIST sebelum melapor atau melepas flock; `KILL` sesudah 15 detik. | Task 9 (pembantu bersama); Task 11 untuk jalan CLI |
| U9-3 | 6.10 S4, 6.4 CLI butir 3, 6.7, P413, P416c | Tidak mengangkat untuk tanda selagi kunci backup terlihat (`BackupLockHolder`); `performance_schema` tak terbaca berarti lanjut. | Task 10 (pemilik `BackupLockHolder`), Task 11 (P413), Task 14 (P416c) |
| U9-4 | 6.10 S5, P425, P426, R-D11 | Pemasangan kembali yang gagal: agent mengulang setiap 5 detik sambil memegang kunci pengangkatan (P425 di status); CLI P426 sesudah 60 detik; penjaga ikut memasang ulang. | Task 10 (agent, P425 di status), Task 11 (P426), Task 13 (P425 di halaman server), Task 18 (README, Panduan) |
| U9-5 | 6.4 m4, 6.10 S3 | `-u` yang terlambat di M yang bisa ditulis masuk aturan tanda tertinggal. | Task 10 |
| U9-6 | 12 (U-D9, U-D10), 13 | Hasil ukur dicatat; test ujung ke ujung baru dan yang diperbaiki (`TestE2ENoLiftDuringPlannedPromote` mengambil kunci backup sesudah `LockWrites`). | Task 15 (ujung ke ujung) |
| U2-1 | 3, 6.4 "Kandidat yang mati", 11 (R-D9), 12 (U-D2) | Klien yang lenyap: berjam-jam; hanya `KILL` atau restart. Sesi klaim kandidat yang mati menahan P416a, P414, P398 sampai root memutusnya; sesi sewa tidak terkena. | Task 11 dan Task 14 (teks yang ada; tidak ada teks baru), Task 18 |
| Pemilik | Yang perlu diketahui pemilik, butir 11 | Promote ditolak selama cadangan memegang kunci backup (sama seperti hari ini); tidak ada keputusan baru. | Task 18 |

**Pemeriksaan ulang 6 (revisi 10):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| I1 | 6.10 S1, S5, klaim 8; 11 (R-D11); 9 (P425, P425a) | Pengangkatan karantina dan akhir bangun ulang: GRANT dan pengangkatan dibatasi 2 detik; pemasangan kembali yang gagal langsung memutus penunggu `PENDING` lalu dikirim lagi; R-D11 menyebut jendela yang sungguh tersisa; P425a untuk server yang dikarantina. | Task 9 (batas, pembantu pemutusan), Task 10 (P425/P425a di status), Task 13 (halaman server), Task 15 (ujung ke ujung) |
| I2 | 6.10 S1, S3, klaim 9; 6.4 "Tanda `-u` tanpa berkas kunci"; 9 (P418a) | `LockWrites` di `lockForPromote` dan semua jalan lain di bawah S1/S2; tanda `-u` tanpa berkas kunci dibersihkan apa pun benderanya; pembukaan ditolak P418a selama berdiri; S3 tidak lagi menyarankan membuka. | Task 9 (S1/S2 pada `LockWrites`), Task 10 (aturan tanda, P418a agent), Task 11 (P418a CLI), Task 13 (P418a panel), Task 14 (`lockForPromote`) |
| Mn1, Mn3 | 6.10 S1; 12 (U-D17) | Pengangkatan OFF masuk S1/S2; U-D17 mengukur OFF di belakang antrean dan pernyataan `dbpanel_repl`; tidak diandalkan. | Task 1 (putaran ukur tambahan) |
| Mn2 | 6.10 S2 | Sesudah dipastikan berhenti, bendera dan tanda dibaca ulang; teks mengikuti keadaan sebenarnya. | Task 9, Task 11 |
| Mn4 | 9 (P426) | Kalimat SQL selalu ada; kalimat agent bersyarat. | Task 11 |
| Mn5 | 9 (P398d) | Menyebut id pemegang dan jalan keluarnya. | Task 8 |
| Mn6 | 6.10 S2, S3 | Sesi admin untuk pemutusan dibuka sebelum pernyataan dan dibiarkan terbuka. | Task 9, Task 11 |
| Mn7 | 9 (P416c) | Kata "lama" dihapus. | Task 14 |
| U-D9f, U-D9g | 6.10 (diukur, S1, S5, S6, klaim 8); 11 (R-D11); 12 (U-D9, syarat mulai R219) | DDL yang masuk selama jendela pengangkatan berjalan kemudian, dan tanda yang ditinggalkan mendarat. Sekarang: GRANT di bawah pengangkatan 2 detik; penunggu `PENDING` diputus **sebelum** pemasangan kembali; R-D11 menyebut apa yang bisa ditulis lewat jendela dan berapa lama. | Task 9 (S1, S5, pemutusan) |
| S6 | 6.10 S6 | Cacat yang dipastikan: `err` dibayangi di `markPromoteOpt` (`:354`/`:360`) dan `clearOrphanMarkerRows` (`:479`/`:485`); galat pemasangan kembali hilang. Diperbaiki di kedua tempat, dengan `TestMarkPromotePutBackErrorReturned`, `TestClearOrphanMarkerRowsPutBackErrorReturned`, `TestUnlockMasterPutBackFailsP426`. | Task 9 (dua tempat), Task 11 (P426 di CLI) |
| Koreksi ukur | 6.10, S5, 11 (R-D11), 12 (U-D17 c) | "Hanya pernyataan selama jendela yang mengantre" tidak terbukti (GRANT U-D9g dikirim saat ON/ON). Aturan tidak bertumpu padanya: S5 memutus penunggu kapan pun masuk; U-D17 (c) mengukurnya. | Task 9 (S5), Task 1 (U-D17) |
| UD9f/UD9g | 12 (U-D9h), 13 | Subtest karakterisasi dibalik ke perilaku yang sudah diperbaiki. | Task 9 |

**Pemeriksaan ulang 7 (revisi 11):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| I-1 | 6.10 S5, klaim 8; 11 (R-D11); 9 (P425, P425a, P427) | Pemasangan kembali dikirim lebih dulu, lalu penunggu di depannya diputus; dibatasi 5 detik; P425/P425a seketika bila belum `1 1`; di karantina dan akhir bangun ulang, agent memutus pemegang kunci backup (P427). Karantina menunggu (tidak mengangkat) selagi kunci backup terlihat. Premis "butuh SUPER" dihapus; tidak ada aturan yang bergantung pada U-D17 (b, c). | Task 9 (`liftedWrite`, S5), Task 10 (P425/P425a/P427 di status), Task 13 (halaman server), Task 18 (Panduan: cadangan di server karantina) |
| Gerbang | 12 (U-D9h i–v) | Empat kasus dari laporan, ditambah urutan pemasangan-kembali-lebih-dulu, menjadi syarat mulai Task 10, 11, 13 sampai 15. | Task 9 (langkah mysqld), Task 1 (U-D17) |
| Satu jalan | 6.10 "Satu jalan untuk pembangun" | Aturan S dibangun sebagai dua pembantu (`boundedExec`, `liftedWrite`); setiap jalan memakainya; satu test per pembantu. | Task 9 |
| Mn-a | 6.10 S5 langkah 2 | Sambungan agent, utas latar dan replikasi, dan sesi pemegang kunci backup tidak diputus; kalimat "hanya galat 1317" dan "cadangan tetap berjalan" dibetulkan. | Task 9 |
| Mn-b | 6.10 S5, R-D11 | Baris MyISAM dari penunggu `COMMIT` tetap tertulis; dihitung di R-D11. | Task 9 |
| Mn-c | 9 (P413) | 1205 tanpa pemegang kunci backup: "coba lagi", bukan "perbaiki sebabnya". | Task 11 |
| Mn-d | 9 | P404 dan P417 mengambil server_uuid dari nama tanda bila berkas kunci tidak ada. | Task 11 |
| Mn-e | 6.4 | Pendeteksi tanda `-u` tanpa berkas kunci membaca di bawah flock. | Task 10 |
| Mn-f | 6.10 klaim 8 | Butir ganda dibuang. | (spek) |
| Mn-g | 12 (U-D9h) | Lihat "Gerbang". | Task 9 |

**Tinjauan Task 3 (revisi 13, R222, R223):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| O1 (R223) | 5.1 E4, 5.2a, 9 (P430), 13 | Di peran selain master, lima perintah muat dan replikasi ditolak bila MySQL tidak baca-saja untuk setiap akun, sekarang atau sesudah menyala ulang; `muatBukaMu` menyusun urutannya dengan pembukaan; `configureReplication` mengklaim E1 dulu. | **Task 3d** (baru, sebelum Task 4) |
| I1 | 9 (P429), 13 | `claimRole` yang ditolak sesudah blok ditulis memakai P429. | Task 3d |
| I3 (R222) | 5.5 | Hanya bagian sebab yang dipotong, sampai 600 byte; kalimat jalan keluar tidak pernah. | Task 3d (agent), Task 5 (panel menampilkan apa adanya) |

**Pemeriksaan ulang 9 (revisi 14):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| I-1 | 5.2a, 9 (P430, P431), 13 | Agent mengunci server bukan-master sendiri (`LockWrites` lewat `boundedExec`) sebelum kelima perintah; P430 hanya bila itu gagal atau server tetap tidak menyala baca-saja. Tidak ada penolakan baru untuk alur jujur; replika "hanya aplikasi" dikunci penuh dengan P431. Pengecualian `releaseHold`. Tabel terdampak ditulis ulang. | Task 3d (agent), Task 5 (P431 di log pekerjaan lewat jalur P295 yang ada) |
| I-2 | 9 (P429) | Keadaan baca-saja dibaca agent dan disebut apa adanya. | Task 3d |
| m-1 | 5.2a | Ketergantungan `repoint`/`setReplicationFilter` pada E3 dinyatakan; test tabel perintah. | Task 3d |
| m-2 | 5.2a | `muatBukaMu` di kelima handler; urutan kunci terhadap `promoteMu`, kunci pengangkatan, `Pins.mu`. | Task 3d |
| m-3 | 9 (P430) | Jalan keluar menurut sebabnya; berkas tak terbaca: perbaiki berkasnya. | Task 3d |
| m-4 | 5.2a | Pengangkatan pekerjaan lain yang terbuka: P430 bentuk "pekerjaan lain". | Task 3d |
| m-5 | 5.2a tabel | Karantina yang disimpan OFF saat MySQL mati kini dikunci sendiri; bangun ulang tidak ditolak. | Task 3d |

**R225 dan R226, tinjauan ulang Task 3 (revisi 16):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| R225 | 5.2, 5.2a tabel, 5.2b (baru), 5.4, 9 (P431, P432, P433), 11 (R-D12), 13, 20 | Fakta kode: `releaseRole` dan `resetReplica` tidak menyentuh blok maupun nilai tersimpan; hanya replika yang ON-nya lewat `SET GLOBAL` saja yang menyala bisa ditulis; tidak ada penjaga untuk replika atau `unassigned` yang bisa ditulis. `resetReplica`, `releaseRole` dan `restart` di server bukan master dengan peran replika, karantina, atau bukti menyimpan ON/ON lebih dulu lewat `boundedExec`, atau ditolak P432. `restart` memeriksa sesudah menyala (P433). Setiap jalan lain ditabelkan; tanpa penjaga berkala. Alur jujur tidak berubah. | Task 3d |
| R226 | 5.5 | Batas `OpenNeedsRoot` 650 byte; P392d (612 byte) muat utuh. | Task 3d |
| N3 | 9 (P429) | P429 menyebut keadaan menurut jenis bukti (`replica`, `claimed`, `unreadable`). | Task 3d |
| P429 `(%s)` | 9 (P429) | Bentuk kedua menyebut nilai tersimpan dan konfigurasi, dengan `tidak ada`; bentuk `persisted_globals_load OFF`. | Task 3d |
| Test tabel | 13 | Lewatan sesudah `restart` dihapus; varian `SET GLOBAL` saja. | Task 3d |

**Pemeriksaan ulang 10 (revisi 15):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| I-A | 9 (P430), 13 | "Tidak ada yang diubah" diganti keadaan yang dibaca ulang ("kini baca-saja", "tetap bisa ditulis"); kalimat peran: baca-saja benar untuk replika dan karantina; di `unassigned` boleh dibuka lagi dari panel. | Task 3d |
| n-1 | 5.2a | Pengecualian `releaseHold` dihapus; alasannya keliru. Langkah 1 di server ditahan hanya mengunci nilai tersimpan. | Task 3d |
| n-2 | 9 (P430) | Jalan keluar "tidak menyala baca-saja" menurut peran; "tidak menyalakan read_only". | Task 3d |
| n-3 | 9 (P431) | Bentuk kedua untuk nilai tersimpan saja. | Task 3d |
| n-4 | 9 (P430) | "pekerjaan atau perintah lain". | Task 3d |
| n-5 | 5.2a | Judul 5.3 ganda dibuang. | (spek) |

**Pemeriksaan ulang 8 (revisi 12):**

| Id | Ditutup di | Inti perubahan | Tugas rencana |
|---|---|---|---|
| I-2 | 6.10 S5 langkah 2 dan 3, eskalasi, klaim 8; 11 (R-D11); 9 (P425, P425a); 12 (U-D9h vi) | Setiap penulis yang memegang `GLOBAL` IX, berjalan maupun menunggu, diputus kecuali daftar pengecualian yang persis. Pemegang kunci backup hanya diputus bila yang menahan menunggu kunci backup. P425/P425a menyebut penahan (id, `user@host`, jenis, keadaan). R-D11 tidak lagi berbatas 12 detik: jendela bisa berlangsung selama pembatalan pernyataan besar, dan selalu terlihat. Kumpulan yang diputus ditetapkan Task 9 terhadap gerbang; pembangun berhenti dan melapor bila gerbang tak bisa lulus. | Task 9 (S5, gerbang), Task 10 (teks di status), Task 13 (halaman server) |
| Mn-1 | 9 (P427) | Pemegang belum tentu cadangan; "anggap tidak sah walau alatnya melapor berhasil"; bentuk akhir bangun ulang menyebut replika yang berbeda dari masternya. | Task 10 |
| Mn-2 | 6.10 S5, 9 (P428) | Akhir bangun ulang menunggu kunci backup paling lama 10 menit, lalu gagal P428; **Ulangi** menuntaskan. | Task 10 (agent), Task 13 (halaman pekerjaan) |
| Mn-3 | 6.10 S5, 12 (U-D9h vii) | Catatan "pemasangan kembali tertunda" di berkas kunci pengangkatan, diselesaikan saat agent menyala. | Task 9 |
| Mn-4 | 6.10 S5 | Perintah agent dijawab gagal dengan P425/P425a sesudah putaran pertama; putaran berlanjut di latar. | Task 9 |
| Mn-5 | 12 (U-D9h i varian, vi, vii) | Pemegang yang mengambil lagi, penulis yang berjalan lama, dan agent yang menyala ulang masuk gerbang. | Task 9 |
| Mn-6 | 9 (P425) | Kalimat tindakan agent menurut jenis penahan. | Task 10 |
| R219 | 12 (U-D9h) | Task 10, 11, 13, 14, 15 baru dimulai sesudah U-D9h lulus pada jalan yang sudah diperbaiki: 12 detik (4 di karantina), ON/ON, tidak ada DDL yang berjalan, tidak ada tanda yang mendarat. | Task 9 (langkah mysqld sungguhan), dinilai pengendali sebelum Task 10 |

Aturan berhenti U-D9 di rencana diganti syarat mulai R219 (12, U-D9h): jalan
hari ini lulus hanya bila tidak ada pernyataan lain yang mengantre (U-D9b),
dan gagal bila ada (U-D9f, U-D9g).

Temuan kecil revisi 2: M1 (6.6), M2 (P398), M3 (P393), M4 (5.3, P412), M5
(6.4, P413), M6 (5.7, R-D1, Q1), M7 sampai M9 (tidak berlaku lagi:
pengawas dan pengangkatannya dihapus), M10 (6.8, P405, Q3), M11 (6.5), M12
(5.3, P411), M13 (10). Pemeriksaan ulang: m1 (P412 "masih dikonfigurasi"),
m2 (6.4 CLI butir 3, P413), m3 (P405, 6.8), m4 (16), m5 (P402), m6 (tidak
perlu perubahan: kedua cadangan teks benar). Pemeriksaan ulang 2: m1
(R-D9, 6.4), m2 (U-D16, NULL dihitung tidak bebas), m3 (U-D15, P416b), m4
(6.4 "tanda tertinggal", sewa ditahan sampai `nobody`), m5 (P403, Q2), m6
(6.3), m7 (U-D9), m8 (R-D5), m9 (13). Pemeriksaan ulang 3: Mn1 (P416a,
README), Mn2 (P417 bertangga, dengan server_uuid), Mn3 (`promote-forced`
hanya catatan), Mn4 (P416c), Mn5 (6.4 "tanda tertinggal"), Mn6 (R-D10).

## 19. Jawaban pertanyaan pembangun

1. Pengawas saat `Claimed` tanpa tanda diterima? Tidak berlaku lagi: tidak
   ada tanda diterima dan tidak ada pengawas (6.3).
2. Letak pemeriksaan (a) sampai (d)? **Di dalam `openAndRemove`**, di bawah
   flock yang sama dengan `OpenWrites` (6.4).
3. Letak batas P407? **Sebelum klaim**, langkah 1 dan 3; P407b bila sewa
   sudah bebas atau di langkah 7 (6.2).
4. **Ulangi** sesudah batas waktu saat diklaim? Panel tidak mengirim batas
   waktu, `lockBy` nil, kandidat yang membaca sewa bebas menuntaskan (6.2).
5. dan 6. `liftGate` coba-ambil dan `ensureLocked` selama pengangkatan
   pengawas: tidak berlaku lagi. `ensureLocked` kini dibatasi
   `lock_wait_timeout = 2` (6.3).
7. Nomor kunci yang dibaca ulang penjaga sewa: keputusan perancang, nomor
   yang sama seperti saat putaran dimulai (6.3).
8. Jalan panel untuk `resetReplica` di `unassigned`: keputusan perancang,
   kalimat panel tambahan P393 hanya dibangun bila test D16 membuktikannya.
9. `unlock-master` di peran bukan master mencetak P404? **Ya** (6.4).
10. Teks panel untuk P392e: teks agent apa adanya; P395 hanya dari pin
    sumber (8).
11. AG2-6 dan PC2-1: aturan kepercayaan berkas pin; pemakaian token dengan
    pemeriksaan jumlah baris dan audit P410 (10).
12 sampai 14. Pertanyaan pemilik di bagian 17 (pertanyaan 4 ditambahkan
    untuk jalan terakhir buka paksa).

## 20. Ditunda

Tidak ada temuan Kritis, Penting, atau kecil yang ditunda. Yang tetap di
luar rencana ini:

- AG2-12 (log perintah sah tanpa batas laju): di luar, seperti bagian 10.
- Batas yang tidak bisa dipertahankan: R-D1, R-D2, R-D3, R-D8, R-D9,
  R-D10, R-D11, R-D12 (bagian 11).

Id teks yang dipakai rencana ini: P392 sampai P433 (P406 dikosongkan;
bentuk P392a sampai P392e, P398a sampai P398f, P407b, P408b, P418a, P425a, P416a sampai
P416c). **Id teks bebas berikutnya: P434.**

## 21. Catatan pelaksanaan

Ditambahkan 2026-12-23. Bagian 1 sampai 20 tidak ditulis ulang. Bila berbeda, keputusan di bawah dan kode yang berlaku.

### 21.1 Keputusan selama pembangunan

| No | Keputusan | Alasan |
|---|---|---|
| R241 | Sesudah "Lepas replika" yang biasa, baris gerbang menampilkan teks agent; P395/P396 hanya bila pin sumber masih dilaporkan. | 5.5 adalah aturannya; 5.6/8/13 yang tidak konsisten. |
| R246 | Teks dari pembacaan `-u` yang melihat sewa bebas memakai P421 (bukan P370) dan jalan keluar P422, bukan jalan yang menjanjikan pembukaan panel. | Setiap cara sewa berakhir bebas meninggalkan M dalam keadaan diklaim, yang tidak bisa dibuka panel. |
| R253 | Tidak ada pengangkatan oleh penjaga di peran bukan master; teksnya (P451) tanpa janji coba ulang otomatis. | Pengangkatan di replika menambah risiko yang tidak diminta spesifikasi. |
| R256 | Tulis `nobody` dulu, tunggu klaim, dan "buka paksa" hanya di peran master. Di peran lain `unlock-master` hanya menghapus berkas kunci dan tidak mengirim apa pun ke MySQL. | Pengangkatan di non-master tidak melindungi apa pun dan menambah risiko. |
| R260 | Replika yang menolak login tetapi masih mengambil binlog memakai P459, bukan P405. Sisa: MySQL lain di port tercatat menolak promote. | Replika yang masih tersambung tidak boleh diperlakukan seperti yang terputus. |
| R266 | Sewa bebas dan pernyataan pembuka belum pernah dikirim: catatan promote dibersihkan tetapi nonce tidak dibuang, sehingga Ulangi bisa menuntaskan. | Ulangi harus bisa menuntaskan; pembukaan tetap menuntut seluruh aturan kandidat. |
| R267 | Bila OpenDone gagal ditulis, berkas tidak bisa dihapus, dan kunci ulang gagal, teksnya P460. | Operator harus tahu master bisa ditulis dan pembukaan tidak tercatat. |
| R268 | Berkas kunci tidak terbaca: P404 dengan sebab itu lalu P82; tanpa server_uuid di tanda, P461. | Kalimatnya harus benar dan tetap menyuruh memeriksa kandidat. |
| R269 | Saklar "pembukaan pertama cara lama" menjadi konstanta `false` di biner produksi; bisa diubah hanya dengan tag test `legacy62test`. | Variabel yang bisa diubah di produk root tidak dapat diterima. |
| R272 | Karantina sesudah promote terencana mempertahankan tanda (bit simpan, tanpa `nobody`, tanpa pengangkatan). Spec 13 yang salah. | Produknya benar. |
| R273 | Tidak ada setter baru yang diekspor di kode agent root; beberapa skenario diuji di tingkat driver dengan mysqld sungguhan. | Kait test tidak boleh memperluas permukaan produk. |
| R275 | Wajib diuji: teks penolakan lock-master dan kunci panel selama P418. Sambung ulang pemegang klaim diuji di tingkat CLI. | Kasus lain sudah tercakup test lain. |
| R276 | Replika selektif yang dibuat panel mendapat akun `dbpanel_repl` (saat dibuat, sebelum mengunci untuk promote, dan saat dilepas). | Tanpa itu setiap promote terencana ditolak di alur jujur. |
| R277 | Berkas kunci dipertahankan bila hasil LockWrites tidak diketahui; LockWrites yang mendarat terlambat bukan sumber "-u tanpa berkas kunci". | Produknya benar; spec 6.4, 6.10, klaim 9, 13 perlu dibaca dengan ini. |
| R278 | Penjaga yang menemukan `-u` tanpa berkas kunci di master baca-saja mencatat server_uuid kandidat (`leftover-candidate`) sebelum menulis `nobody`; semua jalan pembukaan menolak (P462), satu-satunya jalan keluar `unlock-master`. | Dua penulis bisa dicapai lewat panel yang dibobol atau SQL root. |
| R279 | Lepas replika membuat akun replikasi di kedua mode selagi server masih dipin replika; kegagalan pengangkatan menggagalkan pelepasan, kegagalan akun biasa menjadi peringatan. | Kegagalan tersembunyi muncul kemudian sebagai penolakan yang tidak jelas. |
| R280 | Di bawah catatan, setiap kunci baru ditolak (P465); catatan adalah daftar yang hanya bertambah; dihapus hanya oleh akhir bangun ulang atau `unlock-master` root. | Menutup lubang: kunci baru berdiri di samping catatan. |
| R281 | Lepas replika: MySQL mati tidak menghalangi pelepasan; peringatan mode berhenti menyebut alamat replika, mode tetap menyebut jalan keluar P459. | Peringatan harus benar dan bisa dikerjakan. |
| R282 | Tanda tak terbaca tidak pernah dianggap tidak ada; restart sebelum catatan ada ikut ditangani; non-master punya jalan keluar `unlock-master` (P467 sampai P470). | "Tak terbaca tidak pernah berarti tidak ada"; jalan keluar yang disebut harus ada. |
| R283 | Aturan sesudah restart dirancang ulang secara struktural oleh perancang terpisah. | Lubang yang sama terbuka lagi dalam tiga putaran. |
| R284 | Gagal tertutup untuk setiap perintah yang bisa membuat MySQL menyala bisa ditulis; berkas tahan lama `promote-marker-armed` ditulis sebelum GRANT `-u`; aturan A-boot. | Bukti harus ada sebelum tanda dipasang. Biaya yang diterima: gangguan ganda bisa menyisakan kunci sampai `unlock-master`. |
| R285 | Perbaikan putaran 4: kunci A-boot saat konversi, penghapusan entri di master yang bisa ditulis dan tidak direstart, flock sebelum Pins.mu. | Kemungkinan jendela dua master pada keadaan gangguan, teks salah, urutan kunci. |
| R286 | Entri yang masih muda (di bawah 60 detik) dikecualikan dari konversi di semua jalan; gagal tertutup bila keadaan tak terbaca. | Menghilangkan teks salah dan penguncian yang tidak perlu. |
| R287 | Putaran perbaikan R278 dihentikan pada putaran 5; dua sisa teks diparkir untuk gelombang akhir. | Batas putaran; yang tersisa teks salah pada keadaan sangat jarang. |
| R288 | Entri bersenjata dihapus bila semua pernyataan tanda dijawab galat oleh server dan tidak ada yang berhasil (A9). Disempurnakan kemudian: tanpa GRANT terkirim juga bukti; 1317 dan 1053 bukan bukti. | Alur jujur tidak boleh butuh root. |
| R289 | P472 menyebut `reset-admin` hanya di server yang dikarantina; peran lain disuruh "Hubungkan ulang" / "Hubungkan MySQL". | Jalan keluar yang disebut harus bekerja. |
| R290 | Id rencana dihapus dari teks operator; teks daftar penuh atau tak bisa ditulis menyebut jalan keluar; panduan disusun ulang satu judul per pesan. | Panel tidak boleh membingungkan operator. |
| R291 | Pemindahan rig test lama ke tanda `-u` digabung ke gelombang akhir; sampai itu gerbang berjalan di kedua mode tag. | Perubahan hanya test, tidak mengubah perilaku. |
| R292 | `unlock-master` tidak menulis apa pun sebelum pertanyaannya; konversi sesudah "ya". | Pertanyaan yang dijawab tidak tidak boleh mengunci master produksi. |
| R293 | Halaman panduan dikecualikan dari larangan "RESET REPLICA ALL", dengan syarat didahului "STOP REPLICA" dan jumlahnya dipatok. | Tiga tempat itu jalan keluar root yang dirancang dan bersyarat. |
| R294 | Tidak ada gerbang titik periksa per task; satu gerbang penuh bersama tinjauan akhir dan satu sesudah perbaikan. | Gelombang perbaikan mengubah kode lagi. |
| R295 | Gelombang perbaikan dikerjakan berurutan per sisi (akhirnya empat bagian: perilaku agent, teks agent, panel, keamanan). | Daftar temuan terlalu besar untuk satu pekerja. |
| R296 | Teks baru atau yang dibetulkan ditulis pelaksana perbaikan dengan aturan kebenaran, id mulai P480, menunggu persetujuan kata dari pemilik. | Penulisan butuh kode di tangan. |
| R297 | Sisa gerbang pada `80b9c00` tidak dijalankan; gerbang penuh berjalan sekali di head hasil perbaikan. | Perbaikan mengubah agent, driver, dan panel. |
| R298 | MySQL yang menyala ulang di luar panel sesudah pembukaan paksa boleh dikunci lagi; P417/P455 menyebut jalan keluarnya. | Aturan boot tidak bisa membedakannya dari promote setengah jalan; mengunci adalah arah aman. |
| R299 | Pemasangan kembali dengan `read_only` OFF selagi kunci, catatan, atau entri berdiri tidak mengirim apa pun dan menyimpan rekamannya. | Mengunci di sana membatalkan R298/pembukaan paksa dan berbalapan dengan pembukaan. |
| R300 | Regresi yang mencapai dua master tidak diparkir; diperbaiki satu pekerja dan diperiksa pada diff itu saja. | Risiko dua master yang diketahui tidak boleh dikirim. |
| R301 | Peringatan master mati yang tertekan dan nama master yang hilang diperbaiki di putaran kedua; sesudahnya temuan bukan regresi diparkir. | Keduanya menyangkut hasil yang tidak boleh terjadi. |
| R302 | Teks "salinan master lain" untuk master lama tanpa penanda diparkir sebagai batas yang diketahui. | Bukan regresi; penolakan tetap berlaku; tidak ada jalan ke dua master. |
| R303 | Temuan tinjauan atas perbaikan R302 (teks panel untuk laporan tanpa keterangan bukti; pencatatan bukti yang bisa menghapus catatan; tanda `replica` yang tertinggal di master) diperbaiki sekaligus; temuan kecil ditunda. | Kata peran "bekas replika" tanpa bukti masih ada, tanpa klaim "salinan". |
| R304 | Satu keadaan lagi tempat catatan bukti berubah menjadi catatan biasa diperbaiki segera. | Satu putaran kecil tambahan. |
| R302 (lanjutan) | Atas keputusan pemilik, R302 diperbaiki sebelum tanda rilis; lihat 21.4. | Uji lengkap diulang. |

### 21.2 Teks yang berbeda dari spesifikasi

Teks yang dikirim berbeda kata-katanya dari spesifikasi untuk **P404, P414, P417, P461, P394d, dan P397a**. **Kode adalah acuannya**; bagian 9 masih mengutip kata-kata lama. Perubahan kata ini menunggu persetujuan pemilik.

### 21.3 Id teks sesudah spesifikasi

Bagian 20 berhenti di P433. P418a sudah dikenal di spesifikasi. Teks sesudah itu, dikelompokkan (kata-katanya ada di kode):

| Id | Untuk apa |
|---|---|
| P434 | Penulisan tanda dilewati karena kunci backup dipegang. |
| P435, P436, P437 | Aturan muat dan restart bekas replika: pin sumber gagal, berkas opsi hanya `read_only`, flag tak terbaca sesudah restart. |
| P438, P439 | Sebab pada pertanyaan `set-role master` (kanal replikasi ada, MySQL tak terbuka). |
| P441 sampai P448 | Klaim kandidat dan bentuk teks saat sewa sudah bebas (P440 dihapus). |
| P449 sampai P451 | Penjaga atas tanda yang tertinggal, di master dan bukan master. |
| P452 sampai P458 | Perintah root `unlock-master`. |
| P459 | Replika menolak login tetapi masih tersambung. |
| P460, P461 | Pembukaan yang tidak tercatat; berkas kunci tak terbaca. |
| P462 sampai P477 | Catatan dan entri kandidat yang mungkin sudah membuka tulis, sesudah restart, dan `unlock-master` atasnya. |
| P478, P479 | server_uuid kandidat cacat; entri tidak bisa dihapus. |
| P480, P481 | Pembukaan paksa yang tidak tercatat; berkas kunci tidak bisa diambil. |
| P482 | Catatan masih berdiri saat perintah berakhir. |
| P483 sampai P490 | Panel: tindakan atas kunci yang diklaim dan Lepas replika. |
| P491 sampai P495 | Port atau soket MySQL dijawab program lain; nama hak yang tidak biasa. |
| P496 sampai P508 | Master yang terakhir diikuti disebut; keadaan "Agent tidak masuk ke MySQL"; `unlock-master` lewat soket. |
| P509 sampai P513 | Port bergantian menolak dan diam; sumber yang dipin tidak bisa dicatat. |
| P514 sampai P522 | Membedakan bekas master dari bekas replika. |

Ada juga beberapa kalimat baru tanpa nomor (misalnya peringatan Lepas replika dan dialog kata sandi).

### 21.4 R302: sudah diperbaiki

Dulu master lama tanpa penanda (dikarantina atau dilepas oleh versi lama, atau diubah dengan perintah CLI root) bisa disebut "bekas replika … datanya salinan master lain" walaupun ia memegang data sendiri. Ini diperbaiki di cabang yang sama (`ca83579..d163146`, ruling R303 dan R304) atas keputusan pemilik, sebelum tanda rilis:

- Data disebut "salinan" hanya bila terbukti server itu pernah mengikuti server lain: replikasi dipasang oleh agent, atau saluran replikasi terlihat oleh agent pada server yang dipin replika. Catatan bekas replika hanya diberi tanda `replica` atas bukti itu; selain itu tandanya `unclear`.
- Tanpa bukti, teksnya mengatakan tidak bisa dipastikan dan melarang membuang data sebelum dibandingkan. Teks baru: P523, P524, P525, P527, P528 (P526 sempat ada lalu diganti P528). Nomor teks bebas berikutnya P529.
- Laporan agent tanpa keterangan bukti (agent versi lama, atau MySQL di server itu tidak menjawab) mendapat satu teks netral, P528.
- Mencatat bukti tidak pernah menghapus catatan yang sudah menjadi bukti, dan `set-role` pada server yang perannya master menurunkan tanda `replica` menjadi `unclear`.
- Yang ditolak, yang diizinkan, langkah panel, dan urutan kunci tidak berubah.

Sisa kecil yang ditunda: kata peran "bekas replika" tanpa bukti di beberapa teks (tanpa kata "salinan"); replika asli yang tidak pernah terlihat oleh agent versi ini mendapat teks "tidak bisa dipastikan"; saluran buatan tangan pada master lama yang dipin replika dihitung sebagai bukti.
