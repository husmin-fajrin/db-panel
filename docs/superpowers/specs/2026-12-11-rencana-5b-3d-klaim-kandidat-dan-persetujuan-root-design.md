# Rencana 5b-3 bagian D: Klaim Kandidat di Master Lama dan Langkah Root untuk Bekas Replika (AG2-1, AG2-2)

- Tanggal: 2026-12-11
- Status: rancangan **revisi 2**, sesudah pemeriksaan keamanan dan
  pembangun (3 Kritis, 6 Penting; peta perubahan di bagian 18). Belum ada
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
4. Perbaikannya: kandidat meninggalkan "tanda klaim" di master lama sesaat sebelum membuka tulis, dan baru membuka tulis sesudah agent master lama mencatat klaim itu di disknya. Sesudah itu master lama tidak pernah membuka dirinya sendiri lagi, dan promote itu tetap bisa dituntaskan kapan pun, juga sesudah tenggat kunci. Pemeriksaannya di master lama sendiri, jadi memalsukan kandidat tidak lagi membuat master lama membuka sendiri. Pembatalan sesudah klaim tetap keputusan root, dan teksnya menyuruh root memeriksa server asli kandidat menurut server_uuid-nya, bukan alamat dari panel. Ini juga menutup celah sisa perintah root `unlock-master` (A1).
5. Untuk operator di hari biasa: promote terencana, promote darurat, **Teruskan promote**, bangun ulang, dan **Buat replika** berjalan seperti sekarang. Tidak ada langkah root baru di promote.
6. Harganya, seperti yang sudah disetujui: (a) menjadikan bekas replika master butuh satu perintah root di server itu; (b) bila promote terencana batal **sesudah** kandidat mengklaim, master lama tetap terkunci. Panel lalu menulis dengan jelas dua jalan keluarnya: **Ulangi dari tahap ini** untuk menuntaskan promote itu, atau `sudo dbpanel agent unlock-master` di master lama untuk membatalkannya. Batal sebelum klaim, yang jauh lebih sering, tetap dibuka panel sendiri seperti sekarang.
7. Satu harga baru: di setiap promote terencana, agent master lama mengangkat `super_read_only` sebentar untuk mencatat klaim (`read_only` tetap ON). Biasanya beberapa milidetik; paling lama 5 detik, karena dibatasi waktu. Bila batas itu habis, klaim dicoba lagi nanti dan promote ditolak dengan rapi, tanpa ada server yang dibuka. Di sela itu hanya akun berhak SUPER (termasuk aplikasi yang masuk sebagai root MySQL) dan event milik akun seperti itu yang bisa menulis. Tulisan itu tidak hilang: kandidat memeriksa ulang sesudahnya dan menolak naik bila tertinggal. Pengecualiannya: tulisan yang sengaja dikirim tanpa binary log, yang memang tidak pernah sampai ke replika mana pun (pertanyaan 2).
8. Empat temuan kecil ikut dibangun: daftar kunci terpakai yang penuh tidak lagi memblokir pembersihan (AG2-4), berkas pemasangan agent ditulis utuh atau tidak sama sekali (AG2-6), token pemasangan baru habis sesudah sertifikat jadi dengan catatan audit untuk setiap kegagalan (PC2-1), dan replika yang menolak login membuat master **tidak dikunci** untuk promote (AG2-5). Yang terakhir ini tidak meninggalkan master terkunci (pertanyaan 3).
9. Yang tetap tidak bisa dipertahankan, dan dicatat: jaringan yang dibobol, bersama panel yang dibobol, yang memutus master lama dari replika atau menyamar sebagai master lama di depan kandidat (berlaku untuk promote darurat dan terencana, sudah ada sebelum rencana ini; pertanyaan 1); panel yang dibobol yang juga root di server database; agent yang belum diperbarui.
10. Ada tiga pertanyaan untuk pemilik di bagian 17. Isi dokumen ditulis untuk jawaban yang disarankan.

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
  oleh perbaikan ini. Jaringan yang sama, bersama panel yang memilih
  `Verify:false` atau memegang CA MySQL, juga bisa menyamar sebagai M di
  depan B dalam promote **terencana**: tanda `-k`, bendera, dan set GTID
  palsu, lalu B membuka tulis tanpa klaim apa pun di M asli. Ini sudah ada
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
   `-k`. Bentuk 62 karakter: **P408** (bagian 6.6). Batas daftar nomor
   terpakai (AG2-4) diperiksa di sini juga: penuh berarti P407, sebelum klaim
   apa pun (I2).
2. Tanda buka-tulis di server ini diambil (tidak berubah).
3. **Pemeriksaan sebelum klaim**: satu pembacaan bertanda penuh dengan semua
   syarat pembukaan pertama, bendera, set GTID, batas daftar nomor, dan sisa
   waktu kunci (bila tanda masih `-u`), seperti pembacaan terakhir hari ini.
   Gagal: tolak dan `restore` seperti hari ini, tanpa klaim. Ini membuat
   hampir semua kegagalan terjadi sebelum klaim, saat panel masih bisa
   membuka M sendiri.
4. **Klaim**: `GET_LOCK('dbpanel_promote_claim', 0)` pada sesi tersendiri ke
   master lama. Dipegang sesi lain: tidak apa-apa (lihat butir 5). Galat
   sambungan atau SQL: tolak dan `restore` (P398 dengan sebabnya).
5. **Menunggu tanda diterima**: baca tanda dan bendera master lama setiap
   250 ms, paling lama 20 detik, sampai tanda adalah `-k` untuk server ini
   dengan nomor yang sama dan kedua bendera ON. Siapa pun pemegang klaim
   tidak penting: tanda `-k` hanya ditulis agent master lama sesudah
   menyimpan klaim di disk. Habis waktu, tanda berganti nomor atau menjadi
   `nobody`, atau sesi klaim putus sebelum `-k` terbaca: tolak dan
   `restore` (**P398**). Sesi klaim yang putus sesudah `-k` terbaca tidak
   menghentikan apa pun. Tidak ada pengambilan ulang di jalan yang sama;
   **Ulangi dari tahap ini** mengambilnya lagi, dan sesi klaim baru membuat
   pengawas di M mencoba `-k` saat itu juga (6.3).
6. **Pembacaan terakhir** (tidak berubah selain bentuk dan sisa waktu):
   tanda harus `-k` untuk server ini dengan nomor pembacaan awal. Selebihnya
   seperti 5b-3c (P306 bila berubah, tanda buka-kunci, bendera, set GTID).
   **Sisa waktu kunci tidak diperiksa di atas `-k` untuk server ini** (C2):
   batas 2 menit (`promoteLockMargin`) ada karena M bisa membuka dirinya
   sendiri di tenggat, dan M yang sudah menulis `-k` menyimpan `Claimed`
   dan tidak pernah membuka sendiri. Pemeriksaan sisa waktu tetap berlaku
   selama tanda `-u` (butir 3).
7. Catatan promote ditulis (batas daftar nomor diperiksa lagi sebagai
   pengaman; penuh di sini hanya bisa karena balapan dan memakai bentuk
   P407b, yang menyebut jalan pembatalan P400), pernyataan pembuka, lalu
   sesi klaim dilepas (setelah tanda buka-tulis, seperti `signConn.Close`).
   Keamanan tidak bergantung pada klaim dipegang sesudah butir 5.

**Panel di atas kunci yang diklaim (C2).** Selama `PromoteLockClaimed`
benar, panel tidak pernah memasang kunci baru (`relock`) untuk pekerjaan itu
(`lockForPromote` akan ditolak karena kunci berdiri) dan mengirim
`mysql.promote` tanpa `LockRemainingSec` dan tanpa `LockDeadline`. Tanpa
tenggat, `promoteLockBy` bernilai nil dan pemeriksaan sisa waktu dilewati,
seperti hari ini. Itu aman di aturan baru karena kandidat hanya membuka di
atas `-k`, dan `-k` berarti M sudah `Claimed`. Sisa waktu kini hanya
pemeriksaan kelancaran sebelum klaim (butir 3: jangan mengklaim kunci yang
sebentar lagi dibuka M sendiri), bukan syarat keamanan. Akibatnya **Ulangi
dari tahap ini** dan **Teruskan promote** menuntaskan promote yang diklaim
kapan pun, juga lewat tenggat kunci 30 menit.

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
- **Pengawas klaim** (goroutine agent). **Syarat jalan (C1):** berkas kunci
  kandidat dengan `ClaimRule` berdiri, dan tanda di MySQL belum `-k` untuk
  nomor berkas itu, **apa pun nilai `Claimed`**. Ia dibangunkan saat itu
  juga oleh `lockForPromote`, oleh setiap jalan yang menulis `Claimed`
  (jalan pembukaan 6.4, CLI), dan saat agent menyala bila syaratnya
  terpenuhi. Setiap 250 ms, pada sesi admin:
  `SELECT IS_USED_LOCK('dbpanel_promote_claim')`.
  - Tidak `Claimed` dan klaim bebas: tidak ada apa-apa.
  - Klaim dipegang, atau `Claimed` sudah ada: **coba** ambil flock tanpa
    menunggu (sibuk: putaran berikutnya). Di bawah flock: baca ulang berkas
    kunci (kunci kandidat dengan nomor yang sama seperti saat putaran ini
    dimulai; lain: berhenti, keputusan perancang untuk pertanyaan pembangun
    7). Bila belum `Claimed`: tulis `Claimed`, `ClaimedAt`, `ClaimHolder`.
    Lalu **coba** ambil `liftGate` tanpa menunggu dan tulis tanda `-k` lewat
    `markPromote`, lalu lepas. `Claimed` selalu disimpan sebelum `-k`
    ditulis, tidak pernah sebaliknya.
  - Gagal menulis berkas: tidak ada tanda, putaran berikutnya. Gagal menulis
    tanda, batas waktu habis, atau `liftGate` sibuk: berkas sudah `Claimed`,
    percobaan berikutnya menurut jadwal di bawah.
  - Galat membaca dicatat lewat `warnLimited` (sekali per menit), putaran
    berikutnya (M9).
  - Pengawas berhenti hanya bila tanda terbaca `-k` untuk nomor itu, atau
    berkas kunci kandidat hilang atau berganti.
- **Jadwal percobaan `-k` (I1).** Lima percobaan pertama langsung, lalu
  paling sering satu kali per 30 detik. Pengawas tidak pernah berhenti
  mencoba selama syaratnya terpenuhi. Sesi klaim baru (id pemegang
  berubah, misalnya karena **Ulangi**) dan bangun dari jalan yang menulis
  `Claimed` mencoba saat itu juga. Jadi `-k` yang gagal ditulis karena
  restart agent, GRANT gagal, atau `Claimed` yang ditulis jalan lain, selalu
  ditulis kemudian, dan **Ulangi** bisa menuntaskan.
- **Batas pengangkatan (I1).** `markPromote` di pengawas berjalan dengan:
  `lock_wait_timeout = 2` dan `SET SESSION` batas pernyataan yang sama pada
  sambungan yang mengangkat **dan** yang mengembalikan; seluruh pengangkatan
  (angkat, GRANT, REVOKE, baca ulang, kembalikan) dalam satu konteks 5
  detik. Habis waktu: pernyataan dibatalkan, `super_read_only` dikembalikan
  ON lewat sambungan baru dengan batas yang sama, percobaan dihitung gagal.
  Bila pengembalian itu pun gagal: penjaga `ensureLocked` memasang lagi pada
  putarannya (hari ini sudah begitu), dan kandidat tidak pernah membuka
  karena menuntut kedua bendera ON. Panjang pengangkatan yang sebenarnya:
  milidetik bila tidak ada yang menghalangi; sampai 5 detik bila transaksi
  akun SUPER terbuka, event berjalan, atau seseorang memegang
  `LOCK INSTANCE FOR BACKUP` (BACKUP_ADMIN, yang dimiliki `dbpanel_repl`)
  (diukur U-D9, U-D10). Dengan jadwal di atas, `super_read_only` OFF paling
  lama 5 detik per 30 detik selama penghalang itu bertahan.
- **Penjaga dan pengangkatan pengawas (M8).** Selama pengawas di proses yang
  sama memegang `liftGate`, `ensureLocked` penjaga tidak memasang ulang dan
  tidak mencatat "locking again"; ia memeriksa lagi pada putaran
  berikutnya.
- **`liftGate` coba-ambil (M7).** Hari ini `begin` menunggu `g.mu` dan
  flock sampai 10 detik. Pelaksana menambah varian coba-ambil
  (`g.mu.TryLock` lalu flock tanpa menunggu) yang dipakai pengawas saja.
- **Mengapa pengangkatan ini aman bagi data.** Ia terjadi sesudah klaim dan
  sebelum pembacaan terakhir kandidat (6.2 butir 5 menuntut kedua bendera
  ON lagi). Tulisan akun SUPER dan event di sela itu masuk set GTID M saat
  commit (U-D12), dan kandidat, yang penerimanya sudah dihentikan, menolak
  di pembacaan terakhir karena tertinggal. Akibat terburuknya: promote batal
  sesudah klaim, dengan jalan keluar yang bekerja: `restore` menjalankan
  replikasi kandidat lagi, kandidat menyusul tulisan itu, dan **Ulangi dari
  tahap ini** menuntaskan (M tetap terkunci, jadi tidak ada tulisan baru
  yang biasa). Pengecualian:
  tulisan dengan `sql_log_bin = 0` oleh akun seperti itu tidak masuk set
  GTID dan tidak terlihat; tulisan seperti itu hari ini pun tidak pernah
  sampai ke replika mana pun, dan tinggal di M yang lalu dikarantina (R-D5).
  Ini memperluas R5 5b-3c dari "cabang langka" ke "setiap promote
  terencana": **pertanyaan 2**.
- **Dipertimbangkan, tidak dipakai: tanda diterima tanpa pengangkatan lewat
  variabel global angka** (`SET PERSIST`, butuh SYSTEM_VARIABLES_ADMIN yang
  tidak dimiliki `dbpanel_repl`). Setiap variabel angka yang bisa dibaca
  semua akun mengubah perilaku MySQL; tidak ada yang netral. Bila pemilik
  menolak pertanyaan 2, pengukuran U-D13 mencari variabel seperti itu
  sebelum rancangan diubah.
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

Aturan baru untuk 1, 2 dan 4, **di bawah tanda buka-kunci dan di dalam
genggaman flock yang sama yang menjalankan `OpenWrites`** (di agent:
`openAndRemove`, `A/promote_unlock_sign.go`, bukan di `openUnderSign`
sebelum pembacaan calon; jawaban pertanyaan pembangun 2), dengan urutan:

- (a) Berkas kunci kandidat tanpa `ClaimRule`: tolak (P401).
- (b) `Claimed`: tolak (P400).
- (c) `IS_USED_LOCK('dbpanel_promote_claim')` pada sesi tanda: dipegang:
  tulis `Claimed` (pemegang dicatat), bangunkan pengawas (yang lalu menulis
  `-k`), tolak (P402). Galat membaca: tolak (P402, bentuk "tidak bisa
  dibaca").
- (d) Bebas dan tidak `Claimed`: lanjut seperti hari ini (pembacaan calon,
  replika dalam daftar, tanda buka-tulis kandidat, AG-4).

Penjaga yang ditolak (a) sampai (c) tetap menjalankan cabang karantinanya:
bila calon kunci terbaca bisa ditulis, M dikarantina dan tanda `-k`
dipertahankan dengan bit 5b-3c, seperti hari ini. Karantina adalah arah yang
aman, jadi membaca calon palsu di sini hanya bisa membuat M baca-saja.

Untuk 3: tidak berubah (berkas kunci ada berarti ditolak). Untuk 5:
`setReadOnly{off}` ditolak di peran apa pun selama berkas kunci kandidat
berdiri (P400, P401 atau P402 menurut keadaannya; jalan keluarnya
`unlock-master`, dengan aturan CLI di bawah).

**CLI `unlock-master` dengan kunci kandidat, di peran apa pun (I4)**: tanda
buka-kunci (R213, P386 bila dipegang), lalu flock, lalu (a) sampai (c) di
atas. Bila salah satu berlaku: CLI menulis `Claimed` bila belum, melepas
flock, mencetak **P404** di depan pertanyaan yang ada untuk peran itu (C9 di
master, P174/P177 di peran lain), dan bertanya. Sesudah "ya", flock diambil
lagi dan keadaan dibaca ulang; bila berubah (kunci hilang, kunci lain),
perintah berhenti dengan teks yang ada dan keluar 1. Tidak ada pertanyaan
yang ditunggu sambil memegang flock.

Sesudah "ya" pada kunci yang diklaim, urutannya (M5): tanda ditulis
`nobody` **lebih dulu** (lewat `liftGate`, karena M masih terkunci), baru
`OpenWrites` (di master) atau hapus berkas kunci (di peran lain). Gagal
menulis `nobody`: CLI tidak membuka, mencetak P316 bentuk baru (**P413**)
yang menyebut sebabnya, dan keluar 1; root mengulang sesudah sebabnya
diperbaiki. Dengan begitu `-k` tidak pernah tertinggal di server yang sudah
dibuka. Di peran selain master, menghapus kunci yang diklaim juga menulis E2
(`former-replica`, sebab "diklaim kandidat dengan server_uuid %s"), jadi
membukanya lewat panel sesudah itu butuh `set-role master` (I4).

**Apa yang diperiksa root sebelum menjawab "ya" (C3).** Alamat kandidat di
berkas kunci dipilih panel dan bisa palsu (AG2-2). Yang dipegang M sendiri
dan tidak bisa dipalsukan panel adalah `CandidateUUID` di berkas kunci
(server_uuid yang tertulis di tanda `-k`; panel tidak bisa menulis tanda).
P404 karena itu:

- menyebut server_uuid kandidat dari tanda dan berkas kunci, bukan alamat
  sebagai sesuatu yang dipercaya;
- mencetak daftar host yang pernah dicatat agent M sebagai replikanya
  (`seenHosts`, `ReadableAt`), ditandai "dicatat agent server ini";
  alamat kandidat dari panel dicetak terpisah sebagai "alamat yang
  disebut panel, belum tentu benar";
- menyuruh root masuk sendiri ke **setiap** server yang mungkin kandidat
  (bukan lewat alamat dari panel), mencocokkan `hostname`, lalu menjalankan
  `SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only;`.
  Jangan buka bila **ada** server dengan server_uuid itu yang bisa ditulis
  (`0` di salah satu angka). Satu server yang menjawab `1 1` tidak
  membuktikan apa pun: server palsu bisa menyalin server_uuid.

Ini tetap keputusan root; yang tidak bisa dijamin: server dengan server_uuid
itu yang tidak pernah dicatat agent M dan tidak dikenal root (R-D8).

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
(tidak pernah menunggu). Kunci berkas di M diambil dalam urutan flock lalu
`liftGate` di semua jalan yang disebut tabel ini. Satu jalan 5b-3c memakai
urutan terbalik: akhir bangun ulang menulis `nobody` selagi pengangkatan
bangun ulang dipegang (M11). Di sana tidak ada kunci kandidat (server
dikarantina dan berkas kunci sudah dihapus), jadi pengawas tidak berjalan,
dan pengawas hanya mencoba-ambil. Pelaksana memastikan jalan itu tidak
pernah bertemu jalan pembukaan yang menunggu flock; bila bertemu, ia
mengikuti urutan flock lalu `liftGate`. `promoteMu` (dalam proses) selalu
sebelum keduanya. Pengawas tidak memegang apa pun saat mencoba flock dan
tidak menunggu. Agent M hanya membaca kunci bernama kandidat dan klaim, tidak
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
| baru | sebelum 5b-3c (tidak membaca tanda) | Kandidat tidak mengklaim dan membuka seperti hari ini; M tidak melihat klaim dan boleh membuka sendiri (AG2-2 terbuka untuk pasangan ini; R-D3) | Sama (M1) |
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
`-k`; pengawas menulis `-k` begitu `Claimed` tersimpan, bagian 6.3). Jalan
keluar yang tersisa: **Ulangi dari tahap ini** untuk menuntaskan, atau
`sudo dbpanel agent unlock-master` di M, yang menampilkan pemegang dan
server_uuid kandidat (P404) dan bertanya. Di luar kunci kandidat, klaim
tidak dibaca siapa pun.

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

Jalan keluar P405, yang semuanya bekerja seperti diketik: menyamakan sandi
akun replikasi di server itu lalu menekan **Promote** lagi; atau
`sudo dbpanel agent forget-replica <host>` di master bila server itu tidak
lagi dipakai, lalu **Promote** lagi. Master tetap bisa ditulis sepanjang
waktu.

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
| Klaim dipegang, belum dicatat | `-u` | belum `Claimed` | Tidak: jalan pembukaan mencatat `Claimed`, membangunkan pengawas, dan menolak (P402) | Ulangi, atau `unlock-master` (P404) |
| `Claimed` tersimpan, `-k` belum tertulis (restart, tulis gagal, pengangkatan habis waktu) | `-u` | `Claimed` | Tidak (P402). Pengawas mencoba lagi: 5 kali segera, lalu tiap 30 detik, juga saat agent mulai (6.3) | **Ulangi dari tahap ini** begitu `-k` tertulis; atau `unlock-master` (P404) |
| Diklaim | `-k` | `Claimed` | Tidak (P400), juga sesudah batas waktu kunci lewat (6.2) | **Ulangi dari tahap ini**, atau `unlock-master` (P404) |
| Diklaim, kandidat sudah bisa ditulis | `-k` | `Claimed` | Tidak; dikarantina panel atau penjaga, tanda dipertahankan | Seperti promote normal |
| Kunci dari agent lama, berdiri sesudah pembaruan | 62 karakter | tanpa `ClaimRule` | Tidak (P401); karantina bila calon bisa ditulis | `unlock-master` (P404) |
| Replika dalam daftar menjawab tetapi menolak login saat mengunci | tidak ada | tidak ada | Master tidak dikunci (P405) | Samakan sandi lalu Promote lagi, atau forget-replica |
| Tanda klaim dipegang orang lain (6.7) | `-k` | `Claimed` | Tidak | Ulangi, atau `unlock-master` (pemegang dan server_uuid ditampilkan) |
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
| Promote batal sesudah klaim | Halaman pekerjaan dan halaman master lama menampilkan kotak P403: master lama tetap terkunci dan aman; **Ulangi dari tahap ini** menuntaskan promote, juga sesudah batas 30 menit kunci lewat (6.2), dan juga bila tanda diterima belum tertulis saat batal (pengawas menulisnya, 6.3); untuk membatalkan, satu perintah root di master lama (`unlock-master`, bertanya dulu, P404, dengan pemeriksaan server_uuid kandidat). **Buka kunci promote** tidak ditawarkan selama keadaan ini. |
| Promote ditolak karena replika dalam daftar menolak login (AG2-5) | P405 sebelum master dikunci; master tetap bisa ditulis. Samakan sandi lalu **Promote** lagi, atau `forget-replica`. |
| Promote darurat | Tidak berubah. |
| **Teruskan promote** | Tidak berubah. Kandidat tanpa catatan mengklaim lagi; M yang sudah `Claimed` langsung menerima. Kandidat dengan catatan menuntaskan di atas `-k` walau batas waktu kunci lewat. |
| Master lama dibangun ulang kemudian | Tidak berubah: bangun ulang menghapus berkas kunci beserta klaimnya dan menulis `nobody`. |
| Bekas replika dijadikan master | Baris merah "Bekas replika" (P395/P396) menyebut `set-role master`; sesudahnya **Siapkan master** jalan. |

Panel mengetahui keadaan "diklaim" dari bidang status baru
`PromoteLockClaimed` (bool, nil dari agent lama), di samping
`PromoteLockStanding` yang ada, dan dari teks penolakan agent. Kotak P403
menggantikan tombol **Buka kunci promote** di halaman pekerjaan promote dan
di halaman master, dan peringatan "master terkunci" panel menyebut
`unlock-master`, bukan tombol. Selama `PromoteLockClaimed`, panel tidak
mengirim `LockRemainingSec`/`LockDeadline` dan tidak memasang kunci ulang
(6.2), jadi **Ulangi** tidak ditolak oleh batas waktu kunci (C2).

Keputusan perancang (pertanyaan pembangun 10): bila agent menolak dengan
P392 atau P393, panel menampilkan teks agent apa adanya dengan label agent.
Baris gerbang P395 di **Siapkan master** hanya memakai pin sumber dari
`Report` (agent lama pun mengirimnya), jadi P395 hanya tampil bila ada pin
sumber; P392e tidak pernah dirangkum panel menjadi P395.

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
  Untuk sebab P392d kalimat pertama berbunyi `server ini bekas master yang kuncinya diklaim kandidat promote (%s): kandidat itu mungkin sudah menjadi master, jadi …` dan sisanya sama.
- **P392e**, agent, sama tetapi bukti tidak bisa dibaca (I5):
  `agent tidak bisa memastikan server ini bukan bekas replika (%v), jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila ini hanya gangguan sesaat, ulangi langkah ini dari panel. Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
- **P393**, agent, sama dengan E3:
  `replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel`
  Panel menambah satu kalimat bila server itu masih tercatat di panel sebagai
  replika (M3): `Atau dari panel: Lepas replika, pilih "Lepas dan hentikan replikasi", lalu jalankan perintah root di atas.`
  Tambahan ini hanya dibangun bila test D16 menunjukkan **Lepas replika**
  tuntas pada agent `unassigned` (pertanyaan pembangun 8); bila tidak, panel
  tidak menambahkannya.
- **P394**, CLI `set-role master` dengan bukti, menggantikan C5 (`%s` sebab
  seperti P392):
  `Server ini bekas replika (%s): datanya salinan master lain. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.`
  Untuk sebab P392d kalimat pertama P392d dipakai. Untuk bukti tak terbaca,
  kalimat pertama P392e dipakai. P394 tidak menyebut nama master lama bila
  tidak ada pin sumber.
- **P411**, CLI `set-role master`, dicetak di depan P394 bila pin sumber
  menjawab salam MySQL (M12):
  `Perhatian: master lama %s masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya.`
- **P412**, CLI `set-role master`, ditambahkan ke P394 dengan E3 (M4):
  `Replikasi masih berjalan di server ini. Sesudah perintah ini panel boleh membuka server ini untuk ditulis walau replikasi masih berjalan; tulisan dari aplikasi dan dari master lama lalu bercampur. Hentikan dulu replikasinya (STOP REPLICA; RESET REPLICA ALL; sebagai root MySQL) kecuali Anda tahu mengapa tidak.`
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
  `promote ini dibatalkan sebelum tulis dibuka di server ini: tanda klaim di master lama %s tidak diterima dalam %d detik (%s)`
  Kalimat utama tidak menyebut siapa yang gagal (M2): sebab di dalam kurung
  bisa datang dari jaringan, dari master lama, atau dari pihak lain.
- **P399**, glos `%s` tanda untuk P304, P307, P309, P324: `kunci untuk
  server ini yang belum diklaim`, `kunci untuk server ini yang sudah
  diklaim`, `kunci versi lama untuk server ini`. Sebab baru P307 di dalam
  kurung: `tanda kunci belum diklaim saat diperiksa terakhir`.
- **P400**, agent master, pembukaan ditolak karena diklaim (penjaga, log dan
  peringatan; `unlockPromote`; `setReadOnly{off}` di bawah kunci):
  `kandidat promote dengan server_uuid %s sudah mengklaim kunci master ini (%s), jadi server itu mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote itu; ini juga berlaku sesudah batas waktu kunci lewat. Untuk membatalkan promote: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
  Kalimat "Ulangi" benar di setiap keadaan P400: tanda `-k` sudah tertulis,
  atau pengawas sedang menulisnya (6.3), dan kandidat menuntaskan di atas
  `-k` tanpa batas waktu (6.2).
- **P401**, agent master, kunci dari agent lama (I3):
  `kunci promote untuk %s dipasang agent versi lama, jadi master ini tidak bisa memastikan kandidat itu belum diberi izin membuka tulis. Master ini tetap terkunci dan tidak membuka dirinya sendiri. Untuk keluar: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu`
  P401 tidak menyebut "Ulangi": promote baru di atas kunci ini ditolak
  (P408). Promote yang sudah membuka tulis di kandidat (punya catatan)
  dituntaskan seperti hari ini; halaman pekerjaannya menawarkan **Ulangi**
  sendiri, tanpa P401.
- **P402**, agent master, klaim dipegang saat diperiksa, atau `Claimed`
  tanpa `-k` (pengawas masih menulis):
  `tanda klaim promote di MySQL server ini dipegang sambungan id %s (%s), atau sudah dicatat: kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. Master ini tetap terkunci dan tidak membuka dirinya sendiri lagi.` + kalimat jalan keluar P400 mulai "Untuk menuntaskan …". Bentuk tak terbaca:
  `tanda klaim promote di MySQL server ini tidak bisa dibaca (%s); master ini tetap terkunci dan dicoba lagi. Bila ini berulang:` + kalimat pembatalan P400.
- **P403**, panel, kotak di halaman pekerjaan promote dan halaman master
  lama selama `PromoteLockClaimed`:
  `Master lama %s tetap terkunci dan aman (tidak bisa ditulis). Kandidat promote sudah mengklaim kuncinya, jadi panel tidak bisa membuka kunci itu lagi. Untuk menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan ini. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.`
  P403 tidak lagi menyuruh memeriksa "halaman replika %s" (C3): halaman itu
  menunjuk alamat pilihan panel.
- **P404**, CLI `unlock-master`, di peran apa pun, bila kunci diklaim, klaim
  dipegang, `Claimed` tanpa `-k`, atau kunci dari agent lama; dicetak
  sebelum pertanyaan yang ada (C9, P174 atau P177) (C3, I4):
  `Kandidat promote dengan server_uuid %s sudah mengklaim kunci server ini (%s), jadi server itu mungkin sudah membuka tulis. Bila server itu sudah bisa ditulis, jangan buka server ini: Anda akan punya dua master yang menerima tulisan. Alamat yang disebut panel (%s) belum tentu benar. Server yang pernah dicatat agent server ini sebagai replikanya: %s. Masuklah sendiri (bukan lewat alamat dari panel) ke setiap server yang mungkin menjadi kandidat, periksa hostname, lalu jalankan: SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan buka server ini bila ada server dengan server_uuid %s yang menjawab 0 di salah satu angka. Satu server yang menjawab 1 1 belum membuktikan apa pun.`
  `%s` kedua: `klaim tercatat %s`, `klaim dipegang sambungan id %s dari %s`,
  atau `kunci dipasang agent versi lama`. Untuk kunci dari agent lama,
  server_uuid diambil dari `CandidateUUID` berkas kunci 5b-3c. Daftar server
  kosong: `tidak ada`.
- **P405**, agent, `lockForPromote` menolak sebelum mengunci (AG2-5, M10):
  `replika %s menjawab di port MySQL tetapi menolak dibaca (%s), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote; master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Bila server itu masih dipakai: samakan sandi akun replikasi dbpanel_repl di server itu dengan sandi di master ini, lalu tekan Promote lagi. Bila server itu tidak lagi dipakai: jalankan di server ini sudo dbpanel agent forget-replica %s, lalu tekan Promote lagi`
  `%s` terakhir adalah host replika yang sama, persis seperti tersimpan di
  daftar agent, sehingga perintahnya bisa diketik apa adanya.
- **P406**: tidak dipakai lagi (revisi 2); nomor dibiarkan kosong.
- **P407**, kandidat, daftar nomor terpakai di batasnya, diperiksa sebelum
  klaim (AG2-4, I2):
  `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; promote baru ke server ini ditolak dan tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya`
  Teks ini hanya tercetak sebelum klaim, saat M belum diklaim dan panel
  membuka M sendiri, jadi jalan keluarnya bekerja.
- **P407b**, kandidat, pengaman cadangan di langkah 7 (catatan promote
  ditulis sesudah klaim):
  `daftar kunci promote yang sudah dipakai server ini (%s) sudah mencapai batasnya; tulis tidak dibuka di server ini. Master lama sudah diklaim dan tetap terkunci. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu`
- **P413**, CLI `unlock-master`, menulis `nobody` gagal sebelum membuka
  kunci yang diklaim (M5):
  `tanda kunci promote di MySQL server ini tidak bisa diganti (%v), jadi server ini tidak dibuka: kandidat yang membaca tanda lama masih bisa membuka tulis. Perbaiki sebabnya, lalu jalankan perintah ini lagi`
- **P408**, kandidat, pembukaan pertama di atas bentuk 62 karakter:
  `master lama %s memakai tanda kunci promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci, jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan promote terencana lagi`
- **P409**, README "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan klaim kandidat.** Kandidat promote terencana kini meninggalkan tanda klaim di master lama sesaat sebelum membuka tulis, dan agent master lama mencatatnya di disk; sesudah itu master lama tidak membuka kuncinya sendiri lagi. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote sampai itu selesai. Selesaikan promote yang masih berjalan sebelum memperbarui: kunci yang dipasang agent lama tidak dibuka sendiri oleh agent baru (jalan keluarnya sudo dbpanel agent unlock-master di master itu). Bekas replika kini hanya dijadikan master sesudah sudo dbpanel agent set-role master di server itu.`
- **P410**, panel, baris audit kegagalan pemasangan sesudah token terbukti
  sah (PC2-1): `pemasangan agent gagal di tahap %s: %s`.

P408 bersandar pada **Pasang ulang agent** yang memperbarui berkas program
agent. Itu belum diperiksa; test D16 membuktikannya. Bila ternyata tidak,
P408 menyebut langkah pembaruan yang ada di README "Pembaruan" sebagai ganti
tombol itu.

README "Memperbaiki baris merah" dan Panduan mendapat P392 sampai P413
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
  menyebut pemegang dan jalan keluarnya; klaim yang dipegang mendapat P402
  dan P404 dengan cara yang sama.
- **AG2-12 (log perintah sah tanpa batas laju): di luar.** Info, tidak
  menyentuh anti-tujuan; journald membatasi laju dan ukuran sendiri. Dicatat
  tetap terbuka.

## 11. Risiko tersisa dan batas yang tidak bisa dipertahankan

- **R-D1. Jaringan yang dibobol** (5.7). Memutus master lama dari replika,
  lalu promote darurat, menghasilkan dua master. Juga di promote terencana
  (M6, sudah ada sejak 5b-3c): jaringan atau DNS yang dikuasai, ditambah
  `Verify:false` pilihan panel, bisa menyamar sebagai M kepada kandidat
  (tanda `-k`, bendera, set GTID palsu), dan kandidat membuka sementara M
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
- **R-D4. Penolakan layanan oleh pemegang sandi `dbpanel_repl`** (6.7).
  Tidak ada risiko data; jalan keluarnya disebut.
- **R-D5. Pengangkatan untuk tanda diterima** (6.3). Biasanya beberapa
  milidetik; paling lama 5 detik per percobaan, dan paling sering satu
  percobaan per 30 detik sesudah lima yang pertama, selama ada penghalang
  (transaksi akun SUPER, event, `LOCK INSTANCE FOR BACKUP`). Dalam jendela
  itu akun SUPER atau CONNECTION_ADMIN dan event dengan definer seperti itu
  bisa menulis ke M. Tulisan yang masuk set GTID tidak hilang: kandidat
  menolak dan menyusul (6.3). Tulisan dengan `sql_log_bin = 0` oleh akun
  seperti itu tidak terlihat dan tinggal di M; itu sama dengan hari ini
  (tulisan seperti itu tidak pernah sampai ke replika). Pertanyaan 2.
- **R-D6. Direktori agent yang dipulihkan dari cadangan lama** (R4 5b-3c),
  kini juga: catatan E2 dan catatan klaim yang hilang. Butuh root di disk.
- **R-D7. E4 tidak dihitung untuk server yang bisa ditulis.** Server seperti
  itu sudah menerima tulisan; menjadikannya master tidak membuka penulis
  baru.
- **R-D8. Pemeriksaan root sebelum membatalkan promote yang diklaim**
  (6.4, C3). P404 menyebut server_uuid kandidat dari tanda `-k` dan host
  yang pernah dicatat agent M. Server dengan server_uuid itu yang tidak
  pernah dicatat agent M dan tidak dikenal root tidak akan diperiksa. Agent
  tidak bisa menutup ini: ia tidak tahu semua server di jaringan. P404
  menyuruh root memeriksa setiap server yang mungkin, dan keputusan membuka
  tetap di tangan root.
- R1, R2, R5 sampai R7 5b-3c tetap. R3 (karantina tanpa `nobody`) kini
  tidak memberi apa pun kepada kandidat yang belum membuka tulis: ia butuh
  `-k`, yang tidak ditulis di master yang dikarantina.

## 12. Pengukuran pada mysqld 8.0.46 sungguhan, sebelum kode

Setiap butir menyebut apa yang bergantung padanya dan apa yang dilakukan
bila hasilnya lain (I6). "Tidak diandalkan" berarti keselamatan tidak
bergantung pada hasilnya; pengukuran hanya memastikan teks dan test benar.

- **U-D1.** `dbpanel_repl` (hanya `REPLICATION SLAVE, BACKUP_ADMIN`) bisa
  `GET_LOCK('dbpanel_promote_claim', 0)` di master dengan `read_only` dan
  `super_read_only` ON; akun admin melihatnya dengan `IS_USED_LOCK` dan
  membaca `USER`/`HOST` pemegangnya di `information_schema.PROCESSLIST`;
  `dbpanel_repl` tidak bisa melihat pemegang milik sesi lain.
  **Bila gagal:** rencana B berhenti dan pemilik ditanya lagi.
- **U-D2 (A6).** Kunci bernama berakhir saat sesi ditutup, saat klien hilang
  tanpa menutup (berapa lama sampai MySQL melepasnya), saat `KILL`, dan saat
  mysqld restart; sesi baru dengan akun yang sama tidak mewarisinya.
  Keselamatan hanya bergantung pada bagian terakhir: kandidat membuka hanya
  di atas `-k`, bukan di atas kunci bernama. **Bila kunci bertahan lama
  sesudah klien hilang:** M mencatat `Claimed` dan tidak membuka sendiri
  (gagal aman); jalan keluarnya tetap **Ulangi** atau `unlock-master`, dan
  test e2e mencatat lamanya. **Bila sesi baru mewarisi kunci:** rencana B
  berhenti dan pemilik ditanya lagi.
- **U-D3 (A5).** Nama 64 karakter `dbp-…-u` dan `dbp-…-k` diterima `GRANT
  SELECT ON \`nama\`.*`, tampil terkutip di `SHOW GRANTS FOR
  CURRENT_USER()` dengan mode kutip yang dipaksa 5b-3c, dan bertahan
  melewati restart. 64 tepat batas MySQL: `dbp-`(4) + 32 + 1 + 16 + 1 + 8 +
  2. Pengurai 5b-3c (`lockMarkerRe` di kepala `356006c`) menolak keduanya
  (test unit). **Bila 64 ditolak atau terpotong:** bentuk `-u`/`-k` memakai
  6 digit waktu nyala sebagai ganti 8 (62 karakter, dibedakan dari bentuk
  lama oleh akhiran `-u`/`-k`); waktu nyala hanya pemeriksaan kewajaran,
  bukan bagian dari aturan keselamatan.
- **U-D4 (A11).** Lama pengangkatan untuk menulis `-k` di bawah beban
  ringan dan berat, dan bahwa `IS_USED_LOCK` setiap 250 ms tidak terasa di
  `Threads_running`. Batasnya tidak bergantung pada hasil ini (5 detik,
  6.3). **Bila biasanya lebih dari 1 detik:** teks pemilik butir 7 dan R-D5
  diperbarui dengan angka yang terukur, dan pertanyaan 2 diajukan lagi
  dengan angka itu. **Bila 250 ms terasa:** jeda menjadi 1 detik; kandidat
  menunggu 20 detik, jadi masih cukup.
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
- **U-D9 (A1).** Apakah `LOCK INSTANCE FOR BACKUP` yang dipegang sesi lain
  menahan GRANT/REVOKE, dan apakah ia juga menahan `SET GLOBAL
  super_read_only = ON`. Batas 5 detik di 6.3 berlaku apa pun hasilnya.
  **Bila ia menahan GRANT:** sebelum mengangkat, pengawas membaca
  `performance_schema.metadata_locks` (`OBJECT_TYPE = 'BACKUP LOCK'`) dan
  melewati putaran itu tanpa mengangkat bila kunci itu dipegang; jendela
  tulis tidak dibuka sia-sia. **Bila ia juga menahan pengembalian ON:**
  pengawas tidak pernah mengangkat selama kunci itu dipegang (aturan di
  atas menjadi wajib, bukan pilihan), dan kandidat batal dengan P398 sampai
  kunci itu dilepas.
- **U-D10 (A2, A3).** `SET GLOBAL super_read_only = ON` menunggu transaksi
  yang sedang commit; sesudah ON, transaksi yang menulis tidak bisa commit
  (termasuk yang dimulai dalam jendela), juga bila kliennya membatalkan
  pernyataan pengembalian. Event dengan definer SUPER berjalan di jendela.
  Ini **diandalkan** (sama dengan 5b-3c untuk `LockWrites`). **Bila sebuah
  commit bisa lewat sesudah ON:** pengangkatan pengawas tidak dipakai,
  rencana B berhenti, dan pemilik ditanya lagi (alternatif U-D13).
- **U-D11 (A9).** `RESET REPLICA ALL` seperti dikirim agent menghapus baris
  kanal (`SHOW REPLICA STATUS` kosong). **Tidak diandalkan:** E2 ditulis
  sebelum `resetReplica`; bila baris masih ada, E3 tetap "ada" dan agent
  hanya lebih ketat.
- **U-D12 (A4).** `gtid_executed` diperbarui saat commit dan langsung
  terlihat oleh sesi lain, sehingga pembacaan terakhir kandidat sesudah
  kedua bendera ON melihat setiap tulisan dari jendela. **Diandalkan.**
  **Bila tidak:** pembacaan terakhir membaca set GTID dua kali dengan jeda
  1 detik dan menuntut keduanya sama; bila itu pun tidak cukup, rencana B
  berhenti dan pemilik ditanya lagi.
- **U-D13.** Hanya bila pemilik menjawab "tidak" untuk pertanyaan 2: cari
  variabel yang bisa ditulis admin dan dibaca `dbpanel_repl` tanpa
  mengangkat `super_read_only` dan tanpa mengubah perilaku MySQL.
  **Bila tidak ada:** pemilik memilih antara pengangkatan dan tidak menutup
  AG2-2.
- **A8 (banjir sambungan).** `max_connections` atau `max_user_connections`
  yang dipenuhi pemegang sandi `dbpanel_repl` membuat sesi klaim kandidat
  gagal dibuka. **Tidak diandalkan:** kandidat batal sebelum klaim, M belum
  diklaim, panel membuka M (gagal aman, R-D4).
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
- AG2-5: replika menjawab lalu menolak login: `lockForPromote` menolak
  dengan P405 sebelum `LockWrites` (tidak ada berkas kunci, tidak ada tanda,
  `read_only` tidak berubah); tidak terjangkau: dibuang seperti hari ini.
- AG2-4: di atas batas, kandidat menolak di langkah 1 dan 3 (P407) sebelum
  klaim; daftar yang tumbuh di antara langkah 3 dan 7: P407b; pembersihan
  tetap menambah.
- C1: `Claimed` ditulis oleh jalan pembukaan (bukan pengawas), lalu `-k`
  muncul tanpa bantuan; agent dimatikan di antara `Claimed` dan `-k`, lalu
  menyala: pengawas menulis `-k`; GRANT gagal lima kali: percobaan ke enam
  sesudah 30 detik (jam palsu); sesi klaim baru mencoba saat itu juga.
- Batas pengangkatan: GRANT yang menggantung (pelaksana palsu) dibatalkan
  dalam 5 detik, `super_read_only` dikembalikan ON lewat sambungan baru;
  pengembalian yang gagal diperbaiki `ensureLocked`; `ensureLocked` tidak
  memasang ulang selama pengawas memegang `liftGate` (M8); `liftGate`
  coba-ambil tidak pernah menunggu (M7).
- C2: panel tidak mengirim `LockRemainingSec`/`LockDeadline` dan tidak
  memasang kunci ulang selama `PromoteLockClaimed`; kandidat dengan `-k`
  menuntaskan dengan `lockBy` nil; kandidat dengan `-u` dan `lockBy` di
  bawah batas menolak sebelum klaim.
- C3: P404 menyebut server_uuid dari `-k`/`CandidateUUID`, bukan host
  pilihan panel; daftar host dicatat agent tercetak terpisah dari alamat
  panel. P403 tidak menyebut halaman replika.
- I4: `unlock-master` di peran `unassigned`, `replica`, `quarantined` dengan
  kunci diklaim mencetak P404, dan sesudah "ya" menulis E2 sebab P392d; lalu
  `setReadOnly{off}` dari panel ditolak P392.
- M5: sesudah "ya", `nobody` ditulis sebelum `OpenWrites`/hapus berkas;
  `nobody` gagal: P413, tidak dibuka, keluar 1, `-k` tetap dan berkas
  `Claimed` tetap.
- AG2-6: kematian di setiap titik pemasangan, lalu agent menyala: pasangan
  lama utuh atau baru utuh. PC2-1: setiap kegagalan sesudah token sah
  meninggalkan token belum terpakai (sebelum transaksi) atau baris audit.
- Setiap teks P392 sampai P413 (tanpa P406) kata demi kata, termasuk P392d,
  P392e, P407b, dan P411 hanya bila salam dijawab; setiap teks pembacaan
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
- `TestE2EListedReplicaAuthRefusedNoLock` (AG2-5): replika dalam daftar
  dengan sandi berbeda: promote ditolak P405, M tetap bisa ditulis dan tidak
  punya berkas kunci; `forget-replica` dengan host dari teks, lalu promote
  tuntas.
- `TestE2EClaimedWithoutAckFinishes` (C1): agent M dihentikan tepat sesudah
  `Claimed` ditulis dan sebelum `-k`; kandidat batal P398; agent M menyala,
  `-k` tertulis; **Ulangi** tuntas; hanya B bisa ditulis.
- `TestE2EClaimedPastDeadlineFinishes` (C2): batas waktu kunci dipendekkan,
  kegagalan disuntik sesudah `-k`, batas lewat, **Ulangi** tuntas.
- `TestE2ELiftBlockedByBackupLock` (I1, U-D9): sesi `dbpanel_repl`
  memegang `LOCK INSTANCE FOR BACKUP` selama klaim; `super_read_only` tidak
  pernah OFF lebih dari 5 detik; kandidat batal P398; sesudah kunci backup
  dilepas, **Ulangi** tuntas; hanya satu server bisa ditulis di setiap
  titik.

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

1. D1 Pengukuran U-D1 sampai U-D12 (U-D13 hanya bila pemilik menjawab
   "tidak" untuk pertanyaan 2); setiap hasil yang lain dari dugaan memakai
   baris "Bila" di bagian 12 sebelum D2 dimulai.
2. D2 Bukti bekas replika dan catatan E2 (agent).
3. D3 Aturan bekas replika di `configure`, `setReadOnly`, `claimRole`,
   `Bootstrap`; P392 (a sampai d), P392e, P393.
4. D4 `set-role master` dengan bukti: P394, P411 (salam ke pin sumber),
   P412, hapus E2.
5. D5 Panel bagian A: `OpenNeedsRoot`, baris "Bekas replika" P395/P396,
   P397a.
6. D6 Bentuk tanda `-u`/`-k`, pengurai, glos P399, aturan sesudah-muat.
7. D7 Berkas kunci: `ClaimRule`, `Claimed`; `lockForPromote` menulis `-u`.
8. D8 Pengawas klaim dan tanda `-k` (agent master): syarat jalan C1,
   jadwal percobaan, batas pengangkatan 5 detik, `liftGate` coba-ambil,
   penjaga yang tidak memasang ulang selama pengangkatan pengawas.
9. D9 Jalan pembukaan di master: pemeriksaan (a) sampai (d) di dalam
   `openAndRemove`; P400 sampai P402; `setReadOnly{off}` di bawah kunci di
   semua peran.
10. D10 Kandidat: pemeriksaan sebelum klaim, klaim, menunggu, pembacaan
    terakhir `-k`, penuntasan di atas `-k` tanpa batas waktu (C2); batas
    P407 sebelum klaim; P398, P407b, P408.
11. D11 CLI `unlock-master` dengan klaim di semua peran: P404 dengan
    server_uuid dan host tercatat, `nobody` lebih dulu (P413), E2 di peran
    bukan master.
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
5. **Pemeriksaan klaim diletakkan di `openUnderSign` sebelum pembacaan
   replika**, bukan di dalam `openAndRemove` di bawah flock yang sama
   dengan `OpenWrites`. Klaim yang datang di antara keduanya lolos.
   Tertangkap oleh: `TestE2EUnlockMasterRaceWithCandidate` dengan kait di
   antara pembacaan replika dan `OpenWrites`.
6. **Pengawas berhenti saat `Claimed` sudah ada** (syarat jalan revisi 1).
   Tertangkap oleh: test C1 dan `TestE2EClaimedWithoutAckFinishes`.
7. **Berkas kunci dihapus atau `OpenWrites` dijalankan sebelum `nobody`**
   di CLI. Tertangkap oleh: test urutan M5.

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

Masing-masing cukup dijawab "ya" atau "tidak". Isi dokumen ditulis untuk
jawaban yang disarankan.

1. **Promote darurat tetap tanpa langkah root, dan penyamaran master lama
   lewat jaringan yang dibobol dicatat sebagai batas (R-D1)?** Jaringan
   yang dibobol, bersama panel yang dibobol, bisa memutus master lama dari
   replikanya (promote darurat) atau menyamar sebagai master lama di depan
   kandidat (promote terencana; sudah begitu sebelum rencana ini). Keduanya
   bisa menghasilkan dua master. Menutupnya butuh master yang mengunci
   dirinya sendiri saat jaringan terganggu (tulisan aplikasi berhenti) atau
   langkah root di setiap promote. Saran: **ya**.
2. **Pengangkatan `super_read_only` di setiap promote terencana
   diterima?** Biasanya beberapa milidetik. Bila ada yang menghalangi
   (transaksi akun SUPER, event, atau kunci backup), paling lama 5 detik
   per percobaan, satu percobaan per 30 detik, sampai klaim tercatat. Hanya
   akun SUPER dan event miliknya yang bisa menulis di sela itu; kandidat
   menolak naik bila tertinggal, jadi tidak ada data yang hilang, kecuali
   tulisan yang sengaja dikirim tanpa binary log (hari ini pun tidak pernah
   sampai ke replika). Tanpanya AG2-2 tidak tertutup. Saran: **ya**.
3. **Promote ditolak di depan bila replika dalam daftar menjawab tetapi
   menolak login (AG2-5)?** Master tidak dikunci dan tetap bisa ditulis;
   operator menyamakan sandi atau menghapus replika itu dari daftar, lalu
   menekan Promote lagi. Harganya: promote lebih sering ditolak selagi ada
   replika yang salah atur. Saran: **ya**.

## 18. Perubahan setelah pemeriksaan

| Id | Ditutup di | Inti perubahan |
|---|---|---|
| C1 | 6.3, 7, 13 | Pengawas berjalan selama tanda belum `-k`, apa pun nilai `Claimed`; dibangunkan setiap penulis `Claimed` dan saat agent menyala; mencoba tanpa henti (5 segera, lalu tiap 30 detik). **Ulangi** selalu bisa menuntaskan. |
| C2 | 6.2, 8, 9 (P400), 13 | Selama diklaim panel tidak memasang kunci ulang dan tidak mengirim batas waktu; batas 2 menit hanya diperiksa sebelum klaim; penuntasan di atas `-k` tanpa batas waktu. |
| C3 | 6.4, 9 (P403, P404), 11 (R-D8) | Pemeriksaan root bersandar pada server_uuid kandidat dari tanda `-k` dan host yang dicatat agent M, bukan alamat panel; root memeriksa setiap server yang mungkin. Sisa R-D8 dinyatakan. |
| I1 | 6.3, 11 (R-D5), 12 (U-D9, U-D10), 17 (Q2) | Panjang sebenarnya dinyatakan (milidetik sampai 5 detik); dibatasi `lock_wait_timeout` dan konteks 5 detik; habis waktu: kembalikan ON, kandidat batal rapi (P398). |
| I2 | 6.2, 9 (P407, P407b), 10 | Batas daftar diperiksa sebelum klaim; pengaman di langkah 7 menyebut `unlock-master`. |
| I3 | 9 (P401) | P401 hanya menyebut `unlock-master` dengan pemeriksaan server_uuid. |
| I4 | 6.4, 9 (P392d, P404), 13 | `unlock-master` di semua peran mencetak P404; menghapus kunci yang diklaim di peran bukan master menulis E2. |
| I5 | 5.1, 9 (P392e) | Bukti tak terbaca punya kalimat sendiri yang benar. |
| I6 | 12 | Setiap U-D punya baris "Bila"; U-D9 sampai U-D13, A8, A10 ditambahkan, masing-masing diandalkan dengan cadangan atau dinyatakan tidak diandalkan. |

Temuan kecil: M1 (6.6), M2 (P398), M3 (P393), M4 (5.3, P412), M5 (6.4,
P413), M6 (5.7, R-D1, Q1), M7 dan M8 dan M9 (6.3), M10 (6.8, P405, Q3), M11
(6.5), M12 (5.3, P411), M13 (10).

## 19. Jawaban pertanyaan pembangun

1. Pengawas berjalan saat `Claimed` tanpa `-k`? **Ya** (6.3, C1).
2. Letak pemeriksaan (a) sampai (c)? **Di dalam `openAndRemove`**, di bawah
   flock yang sama dengan `OpenWrites` (6.4).
3. Letak batas P407? **Sebelum klaim**, langkah 1 dan 3; langkah 7 sebagai
   cadangan P407b (10).
4. **Ulangi** sesudah batas waktu saat diklaim? Panel tidak mengirim batas
   waktu, `lockBy` nil, kandidat menuntaskan di atas `-k` (6.2, C2).
5. `liftGate` coba-ambil? `g.mu.TryLock` lalu flock tanpa menunggu, khusus
   pengawas (6.3, M7).
6. `ensureLocked` selama pengangkatan pengawas? Tidak memasang ulang;
   memeriksa lagi di putaran berikutnya (6.3, M8).
7. "Kunci kandidat yang sama" di pembacaan ulang pengawas? Keputusan
   perancang: nomor yang sama seperti saat putaran dimulai (6.3).
8. Jalan panel untuk `resetReplica` di `unassigned`? Belum dipastikan dari
   kode; keputusan perancang: kalimat panel tambahan P393 hanya dibangun
   bila test D16 membuktikan **Lepas replika** tuntas pada agent
   `unassigned`; teks agent P393 menyebut jalan SQL yang selalu bekerja.
9. `unlock-master` di peran bukan master mencetak P404? **Ya** (6.4, I4).
10. Teks panel untuk P392e dibanding E1/E2/E4? Keputusan perancang: teks
    agent ditampilkan apa adanya; P395 hanya dari pin sumber (8).
11. Direktori sementara AG2-6 dan token ganda PC2-1? Aturan kepercayaan
    sama dengan berkas pin; pemakaian token dengan pemeriksaan jumlah baris
    dan audit P410 (10).
12 sampai 14. Pertanyaan pemilik 2, 1, dan 3 di bagian 17.

## 20. Ditunda

Tidak ada temuan Kritis, Penting, atau kecil (M1 sampai M13) yang ditunda;
semuanya ditutup di bagian yang disebut di 18. Yang tetap di luar rencana
ini:

- AG2-12 (log perintah sah tanpa batas laju): di luar, seperti bagian 10.
- U-D13: hanya dikerjakan bila pemilik menjawab "tidak" untuk
  pertanyaan 2.
- Batas yang tidak bisa dipertahankan: R-D1, R-D2, R-D3, R-D8 (bagian 11).

Id teks yang dipakai rencana ini: P392 sampai P413 (P406 dikosongkan).
**Id teks bebas berikutnya: P414.**
