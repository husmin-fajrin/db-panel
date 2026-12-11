# Rencana 5b-3 bagian D: Klaim Kandidat di Master Lama dan Langkah Root untuk Bekas Replika (AG2-1, AG2-2)

- Tanggal: 2026-12-11
- Status: rancangan **revisi 1**, belum ditinjau. Belum ada kode yang ditulis.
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
4. Perbaikannya: kandidat meninggalkan "tanda klaim" di master lama sesaat sebelum membuka tulis, dan baru membuka tulis sesudah agent master lama mencatat klaim itu di disknya. Sesudah itu master lama tidak pernah membuka dirinya sendiri lagi. Pemeriksaannya di master lama sendiri, jadi memalsukan kandidat tidak berguna. Ini juga menutup celah sisa perintah root `unlock-master` (A1).
5. Untuk operator di hari biasa: promote terencana, promote darurat, **Teruskan promote**, bangun ulang, dan **Buat replika** berjalan seperti sekarang. Tidak ada langkah root baru di promote.
6. Harganya, seperti yang sudah disetujui: (a) menjadikan bekas replika master butuh satu perintah root di server itu; (b) bila promote terencana batal **sesudah** kandidat mengklaim, master lama tetap terkunci. Panel lalu menulis dengan jelas dua jalan keluarnya: **Ulangi dari tahap ini** untuk menuntaskan promote itu, atau `sudo dbpanel agent unlock-master` di master lama untuk membatalkannya. Batal sebelum klaim, yang jauh lebih sering, tetap dibuka panel sendiri seperti sekarang.
7. Satu harga kecil baru: di setiap promote terencana, agent master lama mengangkat `super_read_only` beberapa milidetik untuk mencatat klaim (`read_only` tetap ON). Tulisan dari akun SUPER di sela itu tidak bisa membuat data hilang: kandidat memeriksa ulang sesudahnya dan menolak naik bila tertinggal (pertanyaan 2).
8. Tiga temuan kecil ikut dibangun: daftar kunci terpakai yang penuh tidak lagi memblokir pembersihan (AG2-4), berkas pemasangan agent ditulis utuh atau tidak sama sekali (AG2-6), dan token pemasangan baru habis sesudah sertifikat jadi, dengan catatan audit untuk setiap kegagalan (PC2-1). Replika yang menolak login saat master dikunci kini menahan kunci (AG2-5).
9. Yang tetap tidak bisa dipertahankan, dan dicatat: jaringan yang dibobol yang memutus master lama dari replika, lalu promote darurat (sifat promote darurat itu sendiri, pertanyaan 1); panel yang dibobol yang juga root di server database; agent yang belum diperbarui.
10. Ada dua pertanyaan untuk pemilik di bagian 17. Isi dokumen ditulis untuk jawaban yang disarankan.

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
  `liftGate` (U-AG1-3 5b-3c).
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
- **(d) Tanda diterima lewat kunci bernama yang dipegang agent M, atau lewat
  KILL sesi kandidat.** Kalah: siapa pun dengan sandi `dbpanel_repl` bisa
  memegang nama itu atau memutus sesi itu, dan kandidat tidak bisa melihat
  pemegangnya.
- **(e) Tanda diterima lewat variabel global M.** `SET GLOBAL` lolos di
  bawah `super_read_only`, tetapi tidak ada variabel teks yang aman dipakai
  (`init_connect`, `init_replica` dijalankan MySQL). Kalah.
- **(f) Klaim oleh kandidat, lalu M menyimpan klaim di disk dan menandai
  tanda kunci "diklaim" lewat GRANT dengan pengangkatan sekejap; kandidat
  membuka tulis hanya di atas tanda yang diklaim. Dipilih** (bagian 6). Satu
  harga: pengangkatan sekejap di setiap promote terencana, yang aman bagi
  data karena terjadi sebelum pembacaan terakhir kandidat (bagian 6.3).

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
  (P392 dengan sebabnya). Dihapus hanya oleh root `set-role master` dan oleh
  `PromoteToMaster`. Tidak oleh `set-role` ke peran lain, tidak oleh
  perintah panel apa pun.
- **E3. Kanal replikasi ada sekarang** (`SHOW REPLICA STATUS` berbaris).
- **E4. MySQL baca-saja dan set GTID asing.** `read_only` ON, dan
  `gtid_executed` memuat server_uuid selain milik server ini. Hanya dihitung
  selagi baca-saja: master produksi yang punya riwayat migrasi biasanya bisa
  ditulis dan tidak tertangkap, dan server yang sudah bisa ditulis tidak
  dibuka oleh perintah apa pun.

Bukti yang tidak bisa dibaca (pin tak terbaca, berkas E2 rusak, baca status
replika atau GTID gagal) dihitung **ada**. Urutan baca: MySQL dulu (E3, lalu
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
`releaseRole` tidak butuh root; ia hanya menulis E2.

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

Sesudah itu, perintah panel yang tadi ditolak lolos: `configure{master}`
pada server yang dipin master adalah klaim yang sama (no-op), dan
`setReadOnly{off}` pada master lolos bila tidak ada kunci promote.

### 5.4 Perintah panel yang bisa menghapus bukti

| Perintah panel | Bukti yang dihapusnya | Yang tersisa |
|---|---|---|
| `mysql.stopReplica` | tidak ada | E3 |
| `mysql.resetReplica` | E3 | E2 ditulis sebelum reset |
| `mysql.releaseRole` | peran replika | E1 (pin sumber tetap), E2 |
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

- Agent melaporkan sebab bukti dalam satu bidang baru di status MySQL
  (`OpenNeedsRoot`, teks pendek, dipotong 300 byte, kosong bila tidak ada
  bukti; agent lama tidak mengirimnya).
- **Siapkan master** mendapat baris gerbang baru **"Bekas replika"**, merah
  selama `OpenNeedsRoot` terisi, dengan **P395**. Bila pin sumber yang
  dilaporkan menunjuk server yang di panel tercatat master dan tersambung,
  baris itu ditambah **P396**. Untuk agent lama tanpa bidang itu, baris
  memakai pin sumber yang sudah dilaporkan (`Report`); di agent lama itu
  AG2-1 tetap terbuka sampai diperbarui (R-D3).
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
  oleh perbaikan ini. Jaringan yang sama juga bisa menyamar sebagai M di
  depan B dengan sertifikat dari CA panel; itu tidak memberi lebih dari
  memutus.
- **Di luar rencana ini**, karena menutupnya butuh salah satu: pagar di M
  (M mengunci diri sendiri bila tidak melihat replika atau panel), yang
  mematikan tulisan rumah sakit pada setiap gangguan jaringan; atau langkah
  root di promote darurat, yang dilarang pemilik untuk promote. Keduanya
  keputusan pemilik: **pertanyaan 1**. Dicatat sebagai R-D1.

## 6. Bagian B: klaim kandidat (AG2-2, A1, AG2-5)

### 6.1 Nama dan bentuk

- **Tanda klaim**: kunci bernama `dbpanel_promote_claim` di MySQL **master
  lama**, diambil kandidat dengan `GET_LOCK('dbpanel_promote_claim', 0)`
  (tidak pernah menunggu) lewat sambungan ke `OldSource` dengan akun dan
  sandi yang dipakainya untuk membaca master lama (`dbpanel_repl`). Nama
  tetap, seperti dua tanda 5b-3c; tidak ada masukan dari luar di SQL-nya.
- **Tanda kunci 5b-3c berubah bentuk** (64 karakter, batas MySQL):
  - belum diklaim: `dbp-<uuid>-<nomor>-<nyala>-u`;
  - sudah diklaim: `dbp-<uuid>-<nomor>-<nyala>-k`.
  `dbp-nobody` tidak berubah. Agent versi ini tidak lagi menulis bentuk
  62 karakter. Agent 5b-3c membaca kedua bentuk baru sebagai tanda rusak
  (tak terbaca, P307), sehingga kandidat lama tidak pernah naik di samping
  master baru (bagian 6.6). Nama tetap diawali `dbp-`, jadi pemindaian
  `LIKE 'dbp-%'`, aturan sesudah-muat C7b, dan penjaga karantina
  mencakupnya tanpa perubahan selain pengurai.
- **Catatan klaim** di berkas kunci promote (`promote-lock`), bidang baru:
  - `ClaimRule` = 1, ditulis oleh setiap `lockForPromote` versi ini.
    Berkas kunci kandidat tanpa bidang ini (agent lama) dibaca
    "klaim tidak diketahui" dan diperlakukan sebagai **diklaim** untuk
    pembukaan (gagal aman).
  - `Claimed` (bool), `ClaimedAt`, `ClaimHolder` (id sambungan dan
    `user@host` pemegang, dibaca dengan akun admin; hanya untuk teks).
  - Nomor yang diklaim adalah `Nonce` berkas kunci itu sendiri.
  Ditulis atomik lewat penulis berkas kunci yang ada, di bawah flock
  `LockFlockFile`.

### 6.2 Kandidat

Di setiap jalur pembukaan terencana yang memakai aturan pembukaan pertama
(termasuk sesudah penggantian nomor), urutannya:

1. Pembacaan awal seperti 5b-3c (pemilih, aturan, nomor terpakai, waktu
   nyala). Tanda kunci untuk server ini diterima dalam bentuk `-u` atau
   `-k`. Bentuk 62 karakter: **P408** (bagian 6.6).
2. Tanda buka-tulis di server ini diambil (tidak berubah).
3. **Pemeriksaan sebelum klaim**: satu pembacaan bertanda penuh dengan semua
   syarat pembukaan pertama, bendera, dan set GTID, seperti pembacaan
   terakhir hari ini. Gagal: tolak dan `restore` seperti hari ini, tanpa
   klaim. Ini membuat hampir semua kegagalan terjadi sebelum klaim, saat
   panel masih bisa membuka M sendiri.
4. **Klaim**: `GET_LOCK('dbpanel_promote_claim', 0)` pada sesi tersendiri ke
   master lama. Dipegang sesi lain: tidak apa-apa (lihat butir 5). Galat
   sambungan atau SQL: tolak dan `restore` (P398 dengan sebabnya).
5. **Menunggu tanda diterima**: baca tanda dan bendera master lama setiap
   250 ms, paling lama 20 detik, sampai tanda adalah `-k` untuk server ini
   dengan nomor yang sama dan kedua bendera ON. Siapa pun pemegang klaim
   tidak penting: tanda `-k` hanya ditulis agent master lama sesudah
   menyimpan klaim di disk. Habis waktu, tanda berganti nomor atau menjadi
   `nobody`, atau sesi klaim putus: tolak dan `restore` (**P398**). Tidak
   ada pengambilan ulang di jalan yang sama; **Ulangi dari tahap ini**
   mengambilnya lagi.
6. **Pembacaan terakhir** (tidak berubah selain bentuk): tanda harus `-k`
   untuk server ini dengan nomor pembacaan awal. Selebihnya seperti 5b-3c
   (P306 bila berubah, tanda buka-kunci, bendera, set GTID, sisa waktu
   kunci).
7. Catatan promote ditulis, pernyataan pembuka, lalu sesi klaim dilepas
   (setelah tanda buka-tulis, seperti `signConn.Close`). Keamanan tidak
   bergantung pada klaim dipegang sesudah butir 5.

**Aturan penuntasan** (catatan hidup bernomor n): diterima `-k` dengan n,
bentuk 62 karakter dengan n (promote yang dimulai sebelum pembaruan), atau
tidak ada tanda (agent lama, R1). `-u` dengan n tidak mungkin di alur jujur
(catatan hanya ditulis sesudah `-k`): diperlakukan seperti tanda kunci untuk
kunci lain (P308, atau P264 dengan P309), dengan glos P399.

**Penggantian nomor (5b-3c revisi 4)**: pemicu tidak berubah (`-u` atau
`-k` dengan n2). Sesudah itu jalan berlanjut dengan urutan di atas untuk n2.

### 6.3 Master lama: pengawas klaim dan tanda diterima

- `lockForPromote`/`takeLock`: seperti 5b-3c, tetapi tanda ditulis dalam
  bentuk `-u` dan berkas kunci membawa `ClaimRule` = 1. Satu genggaman
  flock, sebelum `LockWrites`, tanpa pengangkatan (tidak berubah).
- **Pengawas klaim** (goroutine agent), berjalan selama berkas kunci kandidat
  berdiri dan belum `Claimed`: dimulai oleh `lockForPromote` dan saat agent
  menyala bila berkas itu ada. Setiap 250 ms, pada sesi admin:
  `SELECT IS_USED_LOCK('dbpanel_promote_claim')`.
  - Bebas: tidak ada apa-apa.
  - Dipegang: **coba** ambil flock tanpa menunggu (sibuk: putaran
    berikutnya). Di bawah flock: baca ulang berkas kunci (harus kunci
    kandidat yang sama dan belum `Claimed`), tulis `Claimed`, `ClaimedAt`,
    `ClaimHolder`, lalu **coba** ambil `liftGate` tanpa menunggu dan tulis
    tanda `-k` lewat `markPromote` (pengangkatan `super_read_only` hanya
    selama GRANT, REVOKE dan pembacaan ulang; `read_only` tetap ON), lalu
    lepas. Gagal menulis tanda atau `liftGate` sibuk: berkas sudah
    `Claimed`, putaran berikutnya mencoba tanda lagi; kandidat hanya
    menunggu atau batal. Gagal menulis berkas: tidak ada tanda, putaran
    berikutnya.
  - Galat membaca: dicatat, putaran berikutnya.
- **Mengapa pengangkatan ini aman bagi data.** Ia terjadi sesudah klaim dan
  sebelum pembacaan terakhir kandidat (6.2 butir 5 menuntut kedua bendera
  ON lagi). Tulisan akun SUPER di sela itu masuk set GTID M, dan kandidat,
  yang penerimanya sudah dihentikan, menolak di pembacaan terakhir karena
  tertinggal. Akibat terburuknya: promote batal sesudah klaim (6.8 baris 3).
  Ini memperluas R5 5b-3c dari "cabang langka" ke "setiap promote
  terencana", tanpa risiko data: **pertanyaan 2**.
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

Aturan baru untuk 1, 2 dan 4, **di bawah tanda buka-kunci dan flock**,
sebelum `OpenWrites`, dengan urutan:

- (a) Berkas kunci kandidat tanpa `ClaimRule`: tolak (P401).
- (b) `Claimed`: tolak (P400).
- (c) `IS_USED_LOCK('dbpanel_promote_claim')` pada sesi tanda: dipegang:
  tulis `Claimed` (pemegang dicatat), tolak (P402). Galat membaca: tolak
  (P402, bentuk "tidak bisa dibaca").
- (d) Bebas dan tidak `Claimed`: lanjut seperti hari ini (pembacaan calon,
  replika dalam daftar, tanda buka-tulis kandidat, AG-4).

Penjaga yang ditolak (a) sampai (c) tetap menjalankan cabang karantinanya:
bila calon kunci terbaca bisa ditulis, M dikarantina dan tanda `-k`
dipertahankan dengan bit 5b-3c, seperti hari ini. Karantina adalah arah yang
aman, jadi membaca calon palsu di sini hanya bisa membuat M baca-saja.

Untuk 3: tidak berubah (berkas kunci ada berarti ditolak). Untuk 5:
`setReadOnly{off}` ditolak di peran apa pun selama berkas kunci kandidat
berdiri (P400, P401 atau P402 menurut keadaannya; jalan keluarnya
`unlock-master`, yang di peran bukan master hanya menghapus berkas kunci
sesudah bertanya, seperti P177).

**CLI `unlock-master` pada master dengan kunci kandidat**: tanda buka-kunci
(R213, P386 bila dipegang), lalu flock, lalu (a) sampai (c) di atas. Bila
salah satu berlaku: CLI menulis `Claimed` bila belum, melepas flock, mencetak
**P404** (dengan pemegang klaim bila dikenal) di depan pertanyaan C9 yang ada,
dan bertanya. Sesudah "ya", flock diambil lagi dan keadaan dibaca ulang; bila
berubah (kunci hilang, kunci lain), perintah berhenti dengan teks yang ada dan
keluar 1. Tidak ada pertanyaan yang ditunggu sambil memegang flock.

**A1 tertutup.** Kandidat versi ini membuka tulis pertama kali hanya di atas
tanda `-k`, dan `-k` hanya ditulis sesudah `Claimed` disimpan di bawah flock.
CLI yang memegang flock dan membaca "tidak diklaim, klaim bebas" tahu bahwa
tidak ada kandidat yang lewat pembacaan terakhir; sesudah CLI membuka M,
berkas kunci hilang dan tanda menjadi `nobody`, jadi kandidat yang sedang
menunggu batal (P398). Jendela milidetik A1 tidak ada lagi. P386 tetap untuk
tanda buka-kunci yang dipegang sambungan lain.

### 6.5 Urutan kunci dan tanda

| Pelaku | Urutan |
|---|---|
| Agent M, jalan pembukaan | `promoteMu` → tanda buka-kunci (`GET_LOCK` 0) → flock → klaim dibaca (`IS_USED_LOCK`) → `OpenWrites` → `nobody` tanpa pengangkatan |
| Agent M, pengawas klaim | flock (coba) → `liftGate` (coba) |
| Agent M, `lockForPromote` | `promoteMu` → flock → `liftGate` hanya di cabang 5b-3c yang langka |
| CLI `unlock-master` | tanda buka-kunci (`GET_LOCK` 0) → flock → `liftGate` |
| CLI `lock-master` | flock → `liftGate` (tidak berubah) |
| Agent kandidat | tanda buka-tulis di kandidat (`GET_LOCK` 0) → klaim di M (`GET_LOCK` 0) → baca M |

**Tidak ada kebuntuan.** Setiap kunci bernama MySQL diambil dengan batas 0
(tidak pernah menunggu). Kunci berkas di M selalu diambil dalam urutan
flock lalu `liftGate`, dan `promoteMu` (dalam proses) selalu sebelum
keduanya. Pengawas tidak memegang apa pun saat mencoba flock dan tidak
menunggu. Agent M hanya membaca kunci bernama kandidat dan klaim, tidak
pernah mengambilnya; kandidat hanya membaca tanda buka-kunci M. Satu-satunya
penantian baru adalah 20 detik kandidat menunggu tanda diterima, dan itu
polling dengan batas, bukan menunggu kunci; habis waktunya berarti batal.

**Urutan yang saling menyela** (kandidat B, master M):

- M membuka lebih dulu (tidak diklaim, klaim bebas): berkas kunci hilang,
  `nobody`. Klaim B datang sesudahnya; pengawas tidak menemukan berkas
  kunci. B melihat `nobody` atau bendera OFF dan batal.
- B mengklaim lebih dulu: pengawas atau jalan pembukaan menulis `Claimed`;
  M tidak pernah membuka sendiri.
- M di-restart sebelum tanda diterima: sesi klaim berakhir, B batal (tidak
  ada `-k`). M sesudah restart tidak `Claimed` dan klaim bebas: boleh
  membuka; B tidak terbuka.
- M di-restart atau jaringan putus sesudah tanda diterima: `Claimed` ada di
  disk dan `-k` di hak akun. M tidak membuka sendiri. B boleh lanjut bila
  pembacaan terakhirnya lolos.

### 6.6 Versi campuran

| Master lama | Kandidat | Yang terjadi | Dibanding hari ini |
|---|---|---|---|
| baru | baru | Bagian 6.2 sampai 6.4 | |
| baru | 5b-3c | Kandidat membaca `-u`/`-k` sebagai tanda rusak: P307, tidak ada yang dibuka | Lebih ketat (hari ini kandidat itu membuka) |
| 5b-3c | baru | Bentuk 62 karakter: pembukaan pertama ditolak (**P408**); penuntasan dengan catatan bernomor sama diterima | Lebih ketat |
| sebelum 5b-3c (tanpa tanda) | baru | P384 seperti hari ini | Sama |
| 5b-3c | 5b-3c | Tidak berubah (AG2-2 terbuka; R-D3) | Sama |
| baru, kunci dipasang agent lama sebelum diperbarui | apa pun | Berkas tanpa `ClaimRule`: M tidak membuka sendiri (P401); karantina tetap bila calon bisa ditulis | Lebih ketat; jalan keluarnya `unlock-master` |

Panel tetap menahan promote terencana selama versi agent berbeda (baris
"Versi agent"), jadi operator jujur tidak sampai ke baris 2 sampai 4.

### 6.7 Penolakan layanan lewat tanda klaim

Siapa pun yang tahu sandi `dbpanel_repl` bisa memegang
`dbpanel_promote_claim` di M selama kunci kandidat berdiri. Akibatnya: M
menyimpan `Claimed` dan tidak membuka sendiri. Gagal aman: tidak ada yang
terbuka. Kandidat yang sah tetap bisa menuntaskan promote (ia hanya butuh
`-k`). Jalan keluar yang tersisa: **Ulangi dari tahap ini** untuk
menuntaskan, atau `sudo dbpanel agent unlock-master` di M, yang menampilkan
pemegangnya (P404) dan bertanya. Di luar kunci kandidat, klaim tidak dibaca
siapa pun.

### 6.8 AG2-5: replika yang menolak login saat kunci dipasang

Diputuskan: **dibangun.** Hari ini `readReachableAt` membuang dari daftar
`Readable` setiap replika yang tidak terbaca, termasuk yang menjawab sebagai
MySQL lalu menolak login atau pembacaan. Kini:

- Tidak menjawab salam MySQL (tidak terjangkau): dibuang seperti hari ini.
- Menjawab (salam atau paket galat MySQL, `ServerAnswered`) tetapi login,
  TLS, atau pembacaan gagal: **masuk daftar**, ditandai "ditolak saat
  kunci". Di setiap pembukaan, replika seperti itu menahan kunci (**P405**
  di penjaga, **P406** di `unlockPromote`) sampai terbaca dan lolos, atau
  root melepasnya dari daftar.

Jalan keluarnya, yang semuanya bekerja seperti diketik: `sudo dbpanel agent
forget-replica <host>` bila server itu tidak lagi dipakai; menyamakan sandi
akun replikasi di server itu lalu **Buka kunci promote** lagi;
`sudo dbpanel agent unlock-master` di master (bertanya dulu). Master tidak
pernah tertahan tanpa perintah yang disebut.

### 6.9 Aturan 5b-3c yang berubah dan yang tetap

**Berubah**

- 5.1 bentuk tanda kunci: `-u` dan `-k`; bentuk 62 karakter hanya dibaca.
- 5.2 aturan pembukaan pertama: klaim dan tanda diterima sebelum pembacaan
  terakhir; pembacaan terakhir menuntut `-k`; bentuk lama P408. Aturan
  penuntasan: `-k` atau bentuk lama dengan nomor catatan, atau tidak ada
  tanda; `-u` dengan nomor catatan seperti kunci lain.
- 5.3 butir 1: tanda `-u` dan `ClaimRule`. Butir 2 dan 7: pemeriksaan klaim
  (a) sampai (c). Butir baru: pengawas klaim dan tanda `-k`.
- 5.4: pengangkatan sekejap di setiap promote terencana yang mencapai klaim.
- Teks pembacaan terakhir (R209) tidak boleh menjanjikan bahwa panel membuka
  kunci master: sesudah klaim, panel tidak bisa. Pelaksana memeriksa setiap
  teks yang bisa tercetak sesudah butir 4 di 6.2.
- Kalimat model kunci (5b-3c bagian 7), tambahan: "Kandidat membuka tulis
  pertama kali hanya sesudah agent master lama menyimpan klaimnya di disk
  dan menandai tanda kunci diklaim; master lama yang menyimpan klaim tidak
  pernah membuka dirinya sendiri lagi."

**Tetap**

- Urutan `promoteMu` → tanda buka-kunci → flock di agent dan CLI (R213), dan
  P386/P387 untuk tanda buka-kunci yang dipegang.
- Nomor kunci, daftar nomor terpakai (selain batas, bagian 10), waktu nyala
  dan kunci start, penggantian nomor, catatan hidup, `checkResume`, aturan
  1a, bit karantina, `guardQuarantined`, aturan sesudah-muat (C7b), langkah
  tanda di setiap `set-role master`, AG-4 (P312, P313).
- Promote darurat dan semua jalurnya.

## 7. Tabel keadaan

**Master lama M**

| Keadaan | Tanda | Berkas kunci | Membuka sendiri? | Jalan keluar operator |
|---|---|---|---|---|
| Terkunci, belum diklaim | `-u` | `ClaimRule`, tidak `Claimed` | Ya, seperti hari ini (penjaga, Buka kunci promote, panel sesudah gagal) | Seperti hari ini |
| Klaim dipegang, belum dicatat | `-u` | belum `Claimed` | Tidak: jalan pembukaan mencatat `Claimed` dan menolak (P402) | Ulangi, atau `unlock-master` |
| Diklaim | `-k` | `Claimed` | Tidak (P400) | **Ulangi dari tahap ini**, atau `unlock-master` (P404) |
| Diklaim, kandidat sudah bisa ditulis | `-k` | `Claimed` | Tidak; dikarantina panel atau penjaga, tanda dipertahankan | Seperti promote normal |
| Kunci dari agent lama, berdiri sesudah pembaruan | 62 karakter | tanpa `ClaimRule` | Tidak (P401); karantina bila calon bisa ditulis | `unlock-master` |
| Replika dalam daftar menolak login saat kunci | `-u` | `Readable` memuatnya | Tidak sampai terbaca (P405, P406) | forget-replica, samakan sandi, `unlock-master` |
| Tanda klaim dipegang orang lain (6.7) | `-k` | `Claimed` | Tidak | Ulangi, atau `unlock-master` (pemegang ditampilkan) |
| Dikarantina, dibangun ulang | `nobody` | dihapus | Tidak berlaku | Seperti hari ini |

**Kandidat B**

| Keadaan | Hasil |
|---|---|
| Pembacaan awal dengan `-u`/`-k` untuk saya | Lanjut |
| Pemeriksaan sebelum klaim gagal | Tolak, `restore`; M belum diklaim, panel membuka M |
| Klaim diambil (atau dipegang orang lain), menunggu `-k` ≤ 20 detik | Tidak ada yang diubah di B selain penerima yang sudah dihentikan |
| `-k` dan kedua bendera ON | Pembacaan terakhir, lalu buka tulis |
| Habis waktu, `nobody`, nomor berganti, sesi putus | P398, `restore` |
| Pembacaan terakhir gagal sesudah `-k` | Teks R209, `restore`; M tetap terkunci |
| Bentuk 62 karakter, pembukaan pertama | P408 |
| Catatan hidup, `-u` dengan nomor catatan | P308 atau P264+P309 dengan glos P399 |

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
| Promote terencana normal | Tidak ada yang baru. Promote bisa lebih lama sekitar setengah detik. |
| Promote gagal sebelum klaim | Seperti hari ini: panel membuka kunci master lama sendiri; **Ulangi dari tahap ini**. |
| Promote batal sesudah klaim | Halaman pekerjaan dan halaman master lama menampilkan kotak P403: master lama tetap terkunci dan aman; **Ulangi dari tahap ini** menuntaskan promote; untuk membatalkan, satu perintah root di master lama (`unlock-master`, bertanya dulu, P404). **Buka kunci promote** tidak ditawarkan selama keadaan ini. |
| Promote darurat | Tidak berubah. |
| **Teruskan promote** | Tidak berubah. Kandidat tanpa catatan mengklaim lagi; M yang sudah `Claimed` langsung menerima. |
| Master lama dibangun ulang kemudian | Tidak berubah: bangun ulang menghapus berkas kunci beserta klaimnya dan menulis `nobody`. |
| Bekas replika dijadikan master | Baris merah "Bekas replika" (P395/P396) menyebut `set-role master`; sesudahnya **Siapkan master** jalan. |

Panel mengetahui keadaan "diklaim" dari bidang status baru
`PromoteLockClaimed` (bool, nil dari agent lama), di samping
`PromoteLockStanding` yang ada, dan dari teks penolakan agent. Kotak P403
menggantikan tombol **Buka kunci promote** di halaman pekerjaan promote dan
di halaman master, dan peringatan "master terkunci" panel menyebut
`unlock-master`, bukan tombol.

## 9. Teks baru dan teks yang berubah

Semua dari agent kecuali yang ditandai panel atau README. Teks agent
ditampilkan panel dengan label "Pesan dari agent <server> (bukan dari
panel): ". Nomor kunci tidak pernah ditampilkan. Id baru mulai dari P392
(P388 sampai P391 dipakai AW1).

- **P392**, agent, `configure{master}` atau `setReadOnly{off}` di
  `unassigned` dengan bukti E1, E2, E4 atau tak terbaca. `%s` sebab (P392a
  sampai P392e: `sumber yang dipin %s`, `dilepas dari replika %s pada %s`,
  `MySQL baca-saja dan memuat transaksi dari server lain`,
  `bukti tidak bisa dibaca: %v`):
  `server ini bekas replika (%s): datanya salinan master lain, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
- **P393**, agent, sama dengan E3:
  `replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
- **P394**, CLI `set-role master` dengan bukti, menggantikan C5 (`%s` sebab
  seperti P392):
  `Server ini bekas replika (%s): datanya salinan master lain. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.`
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
- **P398**, kandidat, tanda diterima tidak datang (lalu kalimat `restore`
  yang ada). `%d` detik; sebab P398a sampai P398d: `kunci promote master
  itu sudah dibuka atau diganti`, `sambungan ke master lama terputus: %s`,
  `agent master lama tidak menjawab tanda klaim`, `tanda klaim tidak bisa
  diambil: %s`:
  `master lama %s tidak menandai klaim promote ini dalam %d detik (%s); tulis tidak dibuka di server ini dan promote dibatalkan`
- **P399**, glos `%s` tanda untuk P304, P307, P309, P324: `kunci untuk
  server ini yang belum diklaim`, `kunci untuk server ini yang sudah
  diklaim`, `kunci versi lama untuk server ini`. Sebab baru P307 di dalam
  kurung: `tanda kunci belum diklaim saat diperiksa terakhir`.
- **P400**, agent master, pembukaan ditolak karena diklaim (penjaga, log dan
  peringatan; `unlockPromote`; `setReadOnly{off}` di bawah kunci):
  `kandidat promote %s sudah mengklaim kunci master ini (%s), jadi server itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. Bila halaman pekerjaan promote ke server itu menawarkan "Ulangi dari tahap ini", tekan untuk menuntaskan promote. Untuk membatalkan promote: pastikan dulu server itu tidak bisa ditulis, lalu di server ini jalankan sudo dbpanel agent unlock-master (perintah itu bertanya dulu)`
- **P401**, agent master, kunci dari agent lama:
  `kunci promote untuk %s dipasang agent versi lama, jadi master ini tidak bisa memastikan kandidat itu belum diberi izin membuka tulis. Master ini tetap terkunci dan tidak membuka dirinya sendiri.` + kalimat jalan keluar P400 mulai "Bila halaman pekerjaan …".
- **P402**, agent master, klaim dipegang saat diperiksa, atau tak terbaca:
  `tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s): kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. Master ini tetap terkunci dan tidak membuka dirinya sendiri lagi.` + kalimat jalan keluar P400. Bentuk tak terbaca:
  `tanda klaim promote di MySQL server ini tidak bisa dibaca (%s); master ini tetap terkunci. Bila ini berulang:` + kalimat pembatalan P400.
- **P403**, panel, kotak di halaman pekerjaan promote dan halaman master
  lama selama `PromoteLockClaimed`:
  `Master lama %s tetap terkunci dan aman (tidak bisa ditulis). Kandidat %s sudah mengklaim kuncinya, jadi panel tidak bisa membuka kunci itu lagi. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" bila ditawarkan di halaman pekerjaan ini. Untuk membatalkan promote: periksa dulu di halaman replika %s bahwa server itu masih baca-saja, lalu di master lama jalankan sudo dbpanel agent unlock-master (perintah itu bertanya dulu).`
- **P404**, CLI `unlock-master`, diklaim, kunci dari agent lama, atau klaim
  dipegang; dicetak sebelum pertanyaan C9:
  `Kandidat promote %s sudah mengklaim kunci server ini (%s): server itu mungkin sudah membuka tulis. Bila server itu sudah bisa ditulis atau sudah dipakai aplikasi, jangan buka server ini: Anda akan punya dua master. Periksa dulu di server itu: SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only; jawabannya harus 1 1.`
  `%s` kedua: `klaim tercatat %s`, `klaim dipegang sambungan id %s dari %s`,
  atau `kunci dipasang agent versi lama`.
- **P405**, agent master, penjaga (AG2-5):
  `replika %s menjawab tetapi menolak dibaca saat kunci dipasang (%s), jadi tidak bisa dipastikan replika itu bukan master baru; kunci dipertahankan. Bila server itu tidak lagi dipakai, hapus dari daftar di server ini dengan: sudo dbpanel agent forget-replica <host>; bila sandi akun replikasi di server itu berbeda, samakan, lalu tekan "Buka kunci promote" di panel; atau buka kunci di server ini dengan sudo dbpanel agent unlock-master (perintah itu bertanya dulu)`
- **P406**, `unlockPromote`: P405 dengan `kunci tidak dibuka` sebagai ganti
  `kunci dipertahankan`.
- **P407**, kandidat, daftar nomor terpakai di batasnya (AG2-4):
  `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; promote baru ke server ini ditolak dan tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya`
- **P408**, kandidat, pembukaan pertama di atas bentuk 62 karakter:
  `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`
- **P409**, README "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan klaim kandidat.** Kandidat promote terencana kini meninggalkan tanda klaim di master lama sesaat sebelum membuka tulis, dan agent master lama mencatatnya di disk; sesudah itu master lama tidak membuka kuncinya sendiri lagi. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote sampai itu selesai. Selesaikan promote yang masih berjalan sebelum memperbarui: kunci yang dipasang agent lama tidak dibuka sendiri oleh agent baru (jalan keluarnya sudo dbpanel agent unlock-master di master itu). Bekas replika kini hanya dijadikan master sesudah sudo dbpanel agent set-role master di server itu.`
- **P410**, panel, baris audit kegagalan pemasangan sesudah token terbukti
  sah (PC2-1): `pemasangan agent gagal di tahap %s: %s`.

README "Memperbaiki baris merah" dan Panduan mendapat P392 sampai P408
dengan jalan keluarnya, seperti C10.

## 10. Bagian C: temuan kecil

- **AG2-4 (daftar nomor terpakai bisa dipenuhi): masuk.** Batas 1 MiB tetap
  untuk **memakai** nomor baru (menulis catatan promote baru, penggantian
  nomor): di atas batas, P407. `ClearHoldAndPromoting` selalu boleh
  menambah sampai batas keras 8 MiB, jadi pembersihan tidak pernah terblokir
  oleh penyerang. Daftar tetap tidak dipangkas (pertahanan ulang-kirim
  5b-3c).
- **AG2-6 (berkas pemasangan tidak atomik): masuk.** Kunci, sertifikat, CA
  dan `agent.yaml` ditulis ke direktori sementara di direktori konfigurasi,
  di-fsync, lalu tanda selesai ditulis; baru sesudah itu dipindah ke
  tempatnya dengan `agent.yaml` terakhir. Saat menyala, agent yang menemukan
  direktori sementara bertanda selesai menuntaskan pemindahan; tanpa tanda,
  ia membuangnya. Pemasangan yang gagal di tengah tidak meninggalkan kunci
  dan sertifikat yang tidak cocok.
- **PC2-1 (token habis sebelum sertifikat terbit): masuk.** Panel memeriksa
  token tanpa memakainya, menerbitkan sertifikat, lalu memakai token dan
  menandai server terpasang dalam satu transaksi penyimpanan. Setiap
  kegagalan sesudah token terbukti sah menulis baris audit `agent_pair`
  dengan P410. Sertifikat yang terbit untuk permintaan yang lalu gagal tidak
  berguna (WS memeriksa `CertSerial` dari penandaan).
- **AG2-9 (panel memegang tanda buka-kunci): sudah tertutup**, P386/P387
  menyebut pemegang dan jalan keluarnya; klaim yang dipegang mendapat P402
  dan P404 dengan cara yang sama.
- **AG2-12 (log perintah sah tanpa batas laju): di luar.** Info, tidak
  menyentuh anti-tujuan; journald membatasi laju dan ukuran sendiri. Dicatat
  tetap terbuka.

## 11. Risiko tersisa dan batas yang tidak bisa dipertahankan

- **R-D1. Jaringan yang dibobol dan promote darurat** (5.7). Memutus master
  lama dari replika, lalu promote darurat, menghasilkan dua master. Sifat
  promote darurat; menutupnya butuh pagar di master atau langkah root di
  promote darurat. Pertanyaan 1.
- **R-D2. Panel yang dibobol yang juga root di server database.** Root bisa
  menjalankan `set-role master`, `unlock-master --ya`, atau SQL apa pun.
  Tidak ada yang bisa dipertahankan agent.
- **R-D3. Agent yang belum diperbarui.** Bekas replika dengan agent lama
  tetap terbuka terhadap AG2-1; pasangan master dan kandidat 5b-3c tetap
  terbuka terhadap AG2-2. Gerbang "Versi agent" menahan promote terencana
  yang jujur; bagian A tidak punya gerbang di agent lama selain baris
  P395 yang memakai pin sumber.
- **R-D4. Penolakan layanan oleh pemegang sandi `dbpanel_repl`** (6.7).
  Tidak ada risiko data; jalan keluarnya disebut.
- **R-D5. Pengangkatan sekejap untuk tanda diterima** (6.3). Akun SUPER bisa
  menulis ke M selama beberapa milidetik; data aman karena kandidat
  memeriksa ulang. Pertanyaan 2.
- **R-D6. Direktori agent yang dipulihkan dari cadangan lama** (R4 5b-3c),
  kini juga: catatan E2 dan catatan klaim yang hilang. Butuh root di disk.
- **R-D7. E4 tidak dihitung untuk server yang bisa ditulis.** Server seperti
  itu sudah menerima tulisan; menjadikannya master tidak membuka penulis
  baru.
- R1, R2, R5 sampai R7 5b-3c tetap. R3 (karantina tanpa `nobody`) kini
  tidak memberi apa pun kepada kandidat yang belum membuka tulis: ia butuh
  `-k`, yang tidak ditulis di master yang dikarantina.

## 12. Pengukuran pada mysqld 8.0.46 sungguhan, sebelum kode

- **U-D1.** `dbpanel_repl` (hanya `REPLICATION SLAVE, BACKUP_ADMIN`) bisa
  `GET_LOCK('dbpanel_promote_claim', 0)` di master dengan `read_only` dan
  `super_read_only` ON; akun admin melihatnya dengan `IS_USED_LOCK` dan
  membaca `USER`/`HOST` pemegangnya di `information_schema.PROCESSLIST`;
  `dbpanel_repl` tidak bisa melihat pemegang milik sesi lain.
  **Bila gagal:** rencana B berhenti dan pemilik ditanya lagi.
- **U-D2.** Kunci bernama berakhir saat sesi ditutup, saat klien hilang
  tanpa menutup (berapa lama sampai MySQL melepasnya), saat `KILL`, dan saat
  mysqld restart; sesi baru dengan akun yang sama tidak mewarisinya.
- **U-D3.** Nama 64 karakter `dbp-…-u` dan `dbp-…-k` diterima `GRANT SELECT
  ON \`nama\`.*`, tampil terkutip di `SHOW GRANTS FOR CURRENT_USER()` dengan
  mode kutip yang dipaksa 5b-3c, dan bertahan melewati restart. Pengurai
  5b-3c (`lockMarkerRe` di kepala `356006c`) menolak keduanya (test unit).
- **U-D4.** Lama pengangkatan untuk menulis `-k` (GRANT, REVOKE, baca ulang)
  di bawah beban ringan, dan bahwa `IS_USED_LOCK` setiap 250 ms tidak
  terasa di `Threads_running`.
- **U-D5.** Galat login yang dihitung "menjawab" untuk AG2-5: 1045, 1044,
  2061 dan kegagalan TLS sesudah salam; galat yang tidak (sambungan ditolak,
  waktu habis, bukan MySQL).
- **U-D6.** Replika yang dibuat panel: apakah `read_only` tersimpan (SET
  PERSIST) atau hanya di blok konfigurasi. Menentukan apakah
  `configure{master}` lalu restart membuka bekas replika; aturan 5.2 menolak
  klaim itu apa pun hasilnya.
- **U-D7.** Bentuk `gtid_executed` (banyak baris, uuid huruf besar atau
  kecil) dibandingkan dengan `server_uuid` untuk E4.
- **U-D8.** Sesudah `CLONE` ke server yang punya kanal, apakah kanal
  replikasi penerima masih ada (E3) atau tergantikan.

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
- Klaim di kandidat: pemeriksaan sebelum klaim, klaim dipegang orang lain,
  menunggu `-k`, habis waktu (P398), `nobody` di tengah, nomor berganti,
  sesi putus; pembacaan terakhir menuntut `-k`; penuntasan dengan `-k`,
  bentuk lama, tanpa tanda, `-u` (P308/P264); penggantian nomor berlanjut
  dengan klaim.
- Pengawas: `Claimed` ditulis sebelum `-k`; flock sibuk dan `liftGate` sibuk
  dilewati tanpa menunggu; tulis tanda gagal diulang; tidak berjalan tanpa
  berkas kunci kandidat; menyala ulang dengan berkas yang ada.
- Jalan pembukaan 1, 2, 4, 5 di 6.4 dengan (a) sampai (d); penjaga tetap
  mengkarantina bila calon bisa ditulis.
- CLI `unlock-master`: P404 di tiga bentuk; pertanyaan tanpa flock; keadaan
  berubah sesudah "ya".
- AG2-5: replika menjawab lalu menolak login masuk daftar; tidak terjangkau
  tidak; P405, P406.
- AG2-4: di atas batas, catatan baru ditolak (P407), pembersihan tetap
  menambah.
- AG2-6: kematian di setiap titik pemasangan, lalu agent menyala: pasangan
  lama utuh atau baru utuh. PC2-1: setiap kegagalan sesudah token sah
  meninggalkan token belum terpakai (sebelum transaksi) atau baris audit.
- Setiap teks P392 sampai P410 kata demi kata; setiap teks pembacaan
  terakhir tidak menjanjikan pembukaan oleh panel.
- Setiap perintah terdaftar ke master yang dipin dan dikonfigurasi: tidak
  ada yang menghentikan mysqld (5.7).

**Ujung ke ujung baru (`e2e_5b3d_test.go`), per anti-tujuan "dua master".**

- `TestE2EHostileReleaseThenOpenRefused`: urutan AG2-1 penuh (stop, reset,
  release, configure master, setReadOnly off) ke replika B: ditolak P392;
  hanya M yang bisa ditulis. Varian: lewat `monitor.configure` petunjuk
  master; lewat `dropDatabases` + `dumpFrom` sumber yang dipin; replika
  buatan tangan tanpa pin (E3, lalu E2 sesudah reset); E4 saja (pin dihapus
  root `set-role unassigned`).
- `TestE2EDetachThenPrepareMasterNeedsRoot`: operator jujur: **Lepas
  replika**, baris merah P395/P396, `set-role master` (P394, "ya"),
  **Siapkan master**, **Buka kunci master** tuntas.
- `TestE2EFakeCandidateCannotReopenMaster`: AG2-2 dengan mysqld kedua yang
  memakai server_uuid B (salinan `auto.cnf`) di port lain sebagai F, dump
  dari M sebagai `dbpanel_repl`: `lockForPromote` untuk F, promote ke B asli:
  B mengklaim, M menandai `-k`, B membuka. Lalu `unlockPromote` dan tenggat
  penjaga: ditolak P400; M tetap baca-saja. Hanya B yang bisa ditulis.
  Varian: F memegang klaim sendiri (6.7).
- `TestE2EAbortAfterClaimHasExits`: kegagalan disuntik sesudah `-k`: panel
  menampilkan P403 tanpa **Buka kunci promote**; **Ulangi dari tahap ini**
  tuntas; varian kedua: `unlock-master` mencetak P404, "ya", M bisa ditulis,
  B replika.
- `TestE2EMasterRestartBeforeAck`: restart MySQL M di antara klaim dan
  `-k`: B batal (P398), panel membuka M; hanya M bisa ditulis.
- `TestE2EMasterRestartAfterAck`: restart MySQL M sesudah `-k`: `Claimed`
  bertahan, penjaga tidak membuka; B tuntas; M dikarantina.
- `TestE2EUnlockMasterRaceWithCandidate` (A1): kait di antara pembacaan
  terakhir kandidat dan pembukaan CLI: tidak pernah keduanya bisa ditulis.
- `TestE2EMixedOldMarkerRefused`: tanda 62 karakter di M: P408; kandidat
  5b-3c disimulasikan dengan pengurai lama: menolak `-u`/`-k`.
- `TestE2EListedReplicaAuthRefusedKeepsLock` (AG2-5): P405, lalu
  `forget-replica`, lalu M membuka sendiri.

**Yang harus tetap lulus.** Seluruh `e2e_5b3c_test.go`, `e2e_5b3b_test.go`,
`TestE2EPromotePlanned`, `TestE2EPromoteEmergency`, `e2e_oldmaster_test.go`,
`e2e_held_test.go`, `e2e_replica_test.go`, `e2e_gate_test.go`,
`TestE2EMasterWithPersistedReadOnly`. Test yang hari ini menyiapkan master
dari bekas replika tanpa root diubah untuk menjalankan `set-role master`
dulu, dicatat di laporan pelaksana.

**Tidak bisa dibuktikan di mesin ini:** biner agent lama yang asli,
jaringan yang benar-benar diputus atau disadap, versi MySQL lain, tulisan
akun SUPER tepat di dalam pengangkatan.

## 14. Pembagian tugas (garis besar)

1. D1 Pengukuran U-D1 sampai U-D8.
2. D2 Bukti bekas replika dan catatan E2 (agent).
3. D3 Aturan bekas replika di `configure`, `setReadOnly`, `claimRole`,
   `Bootstrap`; P392, P393.
4. D4 `set-role master` dengan bukti: P394, hapus E2.
5. D5 Panel bagian A: `OpenNeedsRoot`, baris "Bekas replika" P395/P396,
   P397a.
6. D6 Bentuk tanda `-u`/`-k`, pengurai, glos P399, aturan sesudah-muat.
7. D7 Berkas kunci: `ClaimRule`, `Claimed`; `lockForPromote` menulis `-u`.
8. D8 Pengawas klaim dan tanda `-k` (agent master).
9. D9 Jalan pembukaan di master: pemeriksaan (a) sampai (d); P400 sampai
   P402; `setReadOnly{off}` di bawah kunci di semua peran.
10. D10 Kandidat: pemeriksaan sebelum klaim, klaim, menunggu, pembacaan
    terakhir `-k`, penuntasan; P398, P408.
11. D11 CLI `unlock-master` dengan klaim: P404.
12. D12 AG2-5: P405, P406.
13. D13 Panel bagian B: `PromoteLockClaimed`, kotak P403, tombol dan
    peringatan.
14. D14 AG2-4 (P407), AG2-6.
15. D15 PC2-1 (P410).
16. D16 Ujung ke ujung bagian 13.
17. D17 README dan Panduan: P397b, P409, "Memperbaiki baris merah".

## 15. Kesalahan pembangunan yang paling mungkin

1. **Pengawas atau jalan pembukaan menunggu kunci.** Misalnya pengawas
   mengambil `promoteMu` atau flock dengan menunggu, sehingga tanda diterima
   terlambat di bawah antrean AG-3 dan setiap promote batal sesudah klaim.
   Tertangkap oleh: test flock sibuk, dan test promote dengan `promoteMu`
   dipegang.
2. **`-k` ditulis sebelum `Claimed` disimpan**, atau pembacaan terakhir
   menerima `-u`. Satu kesalahan ini membuka kembali AG2-2. Tertangkap oleh:
   test urutan tulis pengawas, dan `TestE2EFakeCandidateCannotReopenMaster`.
3. **Bukti yang tak terbaca dibaca "tidak ada"**, atau E2 dihapus oleh
   jalan selain dua yang disebut. Tertangkap oleh: test bukti tak terbaca
   dan tabel 5.4.
4. **Teks yang menjanjikan tombol yang tidak bekerja** sesudah klaim
   (misalnya "panel membuka kunci" di teks pembacaan terakhir, atau **Buka
   kunci promote** yang masih ditawarkan). Tertangkap oleh:
   `TestE2EAbortAfterClaimHasExits` dan test kata demi kata.

## 16. Yang diserahkan kepada pelaksana

- Nama fungsi pembantu, nama bidang proto (`OpenNeedsRoot`,
  `PromoteLockClaimed` adalah usulan), bentuk berkas `former-replica` dan
  bidang klaim di berkas kunci, selama aturan baca-tak-terbaca 5b-3c
  dipakai.
- Letak pemeriksaan sebelum klaim dan klaim di setiap jalur pembukaan
  pertama (`recheckOldSource`, `ownWritesRecheck`, `oldMasterProof` di
  `openNoChannel`, dan yang lain yang ditemukan), selama urutan 6.2 berlaku
  di semuanya.
- Interval pengawas (paling lama 250 ms) dan batas tunggu kandidat (20
  detik, harus jauh di bawah sisa kunci 2 menit), boleh disesuaikan dengan
  hasil U-D4.
- Letak baris gerbang "Bekas replika" dan kotak P403 di templat, mengikuti
  sistem desain rencana 6.
- Kalimat log agent (bahasa Inggris).
- Menjalankan `graphify update .` sesudah kode berubah.

## 17. Pertanyaan untuk pemilik

1. **Promote darurat tetap tanpa langkah root, dengan risiko R-D1 dicatat
   sebagai batas?** Jaringan yang dibobol yang memutus master lama dari
   replikanya bisa membuat promote darurat terlihat sah selagi master lama
   masih dipakai. Menutupnya butuh master yang mengunci dirinya sendiri pada
   gangguan jaringan (tulisan rumah sakit berhenti) atau langkah root di
   setiap promote darurat. Saran: **ya**.
2. **Pengangkatan `super_read_only` beberapa milidetik di setiap promote
   terencana diterima?** Hanya akun SUPER yang bisa menulis di sela itu,
   dan kandidat menolak naik bila tertinggal, jadi tidak ada data yang
   hilang; akibat terburuknya promote batal dengan jalan keluar yang
   disebut. Tanpanya, setiap promote yang gagal di tahap mana pun
   meninggalkan master lama terkunci sampai root datang. Saran: **ya**.
