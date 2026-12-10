# Rencana 5b-3 bagian C: Tanda Kunci Promote di Master Lama (AG-1)

- Tanggal: 2026-12-10
- Status: rancangan **revisi 2**, belum ditinjau. Belum ada kode yang ditulis.
- Asal: temuan AG-1 (Tinggi) dan AG-2 sampai AG-8 (Rendah) audit keamanan
  5b-3 area agent; rancangan baca-saja AG-1, yang mekanisme (e)-nya dipilih
  pemilik; keputusan pemilik untuk membangun perbaikan ini sekarang, sebagai
  rancangan dan rencana kecil sendiri, sebelum rilis.
- Revisi 2 menutup lima urutan (S1 sampai S5) yang di revisi 1 masih
  berakhir dengan dua master atau dengan promote yang tidak bisa dituntaskan.
  Ringkasannya di bagian 5.0; daftar keadaan yang diperiksa terhadap
  penyerang di bagian 6.1.
- Dibangun di atas: cabang kerja pada `0b49c55`. Kode agent tidak berubah sejak
  kepala yang diaudit (`806e16c`), jadi nomor baris audit dan rancangan
  baca-saja masih berlaku. Menambah, tidak mengganti, spek 5b-3 dan
  tambahannya (`2026-11-27-…`, `2026-12-06-…`). Satu kalimat model kunci
  berubah (bagian 7).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`. Semua "hari ini" dibaca penulis dari kode
  pada `0b49c55`; tidak ada test atau mysqld yang dijalankan.

## Yang perlu diketahui pemilik sebelum menyetujui

1. Masalahnya: panel yang dibobol bisa membuat dua server sekaligus menjadi server utama yang menerima tulisan. Data lalu bercabang dan tidak ada pemeriksaan yang menangkapnya.
2. Perbaikannya: server utama lama mencatat sendiri, di database-nya, server mana yang boleh menggantikannya, untuk satu kunci saja. Server lain, atau server yang sama untuk kunci yang sudah lewat, menolak naik. Panel tidak bisa memalsukan catatan itu.
3. Untuk operator di hari biasa tidak ada tombol, kata sandi, atau langkah baru. Promote terencana dan darurat berjalan seperti sekarang.
4. Saat pembaruan: perbarui panel, lalu agent di semua server database, sebelum promote terencana pertama. Panel sudah menahan promote terencana selama versi agent berbeda.
5. Promote terencana yang masih setengah jalan sebaiknya diselesaikan sebelum memperbarui. Bila tidak, promote itu ditolak sekali dan bisa diulang sesudah pembaruan.
6. Dua jalan menjadi lebih ketat. Server yang pernah dikarantina lalu dipakai lagi sebagai master harus menyalakan ulang MySQL-nya sekali sebelum bisa dikunci untuk promote. Promote setengah jalan yang master lamanya dikarantina root dengan tangan dituntaskan lewat perintah root yang sudah ada, bukan oleh agent.
7. Risiko yang tersisa: celah beberapa detik bila karantina tidak bisa menulis catatannya selagi MySQL menyala; server yang agent-nya belum diperbarui; pengangkatan baca-saja sekejap di karantina yang langka; dan promote darurat yang memang tidak membaca master lama.
8. Enam dari tujuh temuan kecil lain ikut diperbaiki. Satu (antrean perintah yang bisa menunda penjaga) tetap tercatat sebagai risiko.
9. Ada dua pertanyaan untuk pemilik di bagian 13; isi dokumen ditulis untuk jawaban yang disarankan.

## 1. Maksud dan alasan

Promote terencana berjalan begini: master lama M dikunci (kedua bendera
baca-saja ON) untuk satu kandidat A, lalu A membaca M dan membuka tulis bila M
terkunci dan A sudah memuat semua transaksi M. Yang tidak pernah diperiksa:
**untuk siapa** M dikunci. Catatan itu (`PromoteLock.Candidate`,
`CandidateUUID`, `A/promote_files.go:122-152`) hanya dibaca agent M sendiri.
Pembacaan kandidat (`lockedVerdict` `A/promote.go:556-582`,
`verifyOldSource` `:1313-1330`, `recheckOldSource` `:1439-1456`,
`ownWritesRecheck` `:653-672`, `oldMasterProof` `:741-757`) hanya melihat
tanda buka-kunci, bendera dan set GTID.

Akibatnya (AG-1), panel yang dibobol, dengan identitas mTLS panel saja:

- **Varian 1.** M mengunci untuk A, lalu panel mengirim `mysql.promote`
  terencana ke A **dan** ke replika lain B. Keduanya membaca M terkunci dan
  lengkap, keduanya membuka tulis. Penjaga M mengkarantina M di bawah A; B
  tetap master kedua.
- **Varian 2.** Sesudah promote yang sah ke A, M dikarantina (baca-saja
  selamanya, akun `dbpanel_repl` tetap bisa masuk). Replika B yang belum
  di-repoint masih dipin ke M. Panel mengirim promote terencana ke B; M
  terbaca terkunci dan B lengkap, jadi B membuka tulis. Ini terbuka sampai M
  dibangun ulang.

Dua master yang menerima tulisan, dengan data bercabang dan tidak ada mesin
yang menangkapnya: anti-tujuan pertama semua rencana. Pemilik memutuskan
memperbaikinya sekarang, sebelum rilis.

## 2. Tujuan, bukan-tujuan, anti-tujuan

**Garis kepercayaan.** Agent aman terhadap panel yang dibobol: tidak ada
urutan perintah dari panel (identitas mTLS panel, tanpa root di server) yang
membuat dua server menerima tulisan sebagai master. Penyerang yang dipakai di
rancangan ini mengatur urutan dan waktu pesan, dan boleh mengirim ulang promote
terencana lama ke server mana pun dengan `OldSource` apa pun. Yang belum
tercapai didaftar terang di bagian 11.

**Tujuan**

1. Kandidat membuka tulis pertama kali di samping master lama yang terkunci
   hanya bila master lama itu dikunci untuk dirinya, dengan kunci yang belum
   pernah dipakainya, dan MySQL master lama itu tidak menyala dengan kunci
   start karantina. Kedua varian AG-1 dan S1 sampai S5 ditolak agent
   kandidat.
2. Server yang sedang menuntaskan promote-nya sendiri (memegang catatan
   promote yang hidup, 5.1) menuntaskan di samping master lama hanya bila
   tanda menyebut kunci yang sama dengan catatannya, atau karantina di bawah
   dirinya, atau (agent master lama versi lama) tidak ada.
3. Tidak ada promote yang sah, terencana atau darurat, di tahap mana pun, yang
   menjadi tidak bisa dituntaskan karena perubahan ini: bila agent tidak boleh
   menuntaskannya, teks penolakannya menunjuk jalan root yang sudah ada.
4. AG-2 sampai AG-8 diselesaikan: dibangun atau dinamai sebagai risiko
   tersisa, masing-masing dengan alasan (bagian 10).

**Bukan-tujuan**

- Perubahan proto atau panel. Yang berubah di sisi panel hanya README.
- AG-3 (antrean pada `promoteMu`): tetap risiko tersisa.
- Promote darurat: tidak membaca master lama yang mati, jadi tidak berubah
  (R7).

**Anti-tujuan** (kalau ini terjadi, rencana gagal walau test lulus)

- Dua master menerima tulisan.
- Data hilang atau bercabang.
- Master tertinggal baca-saja tanpa tombol yang bekerja dan tanpa perintah
  root yang disebut.
- Promote setengah jalan yang tidak bisa dituntaskan.
- Teks operator yang salah di keadaan yang bisa dicapai.

## 3. Fakta yang menentukan

- `dbpanel_repl` hanya memegang `REPLICATION SLAVE, BACKUP_ADMIN`
  (`A/users.go:37`). Tanpa hak apa pun ia bisa membaca variabel global
  (termasuk `@@global.init_file`), `IS_USED_LOCK()` dan `SHOW GRANTS FOR
  CURRENT_USER()` (aturan MySQL terdokumentasi; diukur U-AG1-1 dan U-AG1-5).
  Ia tidak punya PROCESS dan tidak bisa membaca tabel.
- Panel tahu sandi `dbpanel_repl` (`PromoteParams.ReplPassword`,
  `OldSource`). Jadi semua yang bisa dibuat sesi tanpa hak (kunci bernama,
  sesi, registrasi replika) bisa dipalsukan panel. Yang tidak: hak akun,
  variabel global, data yang ditulis agent, berkas di disk agent.
- Panel tidak bisa menambah atau menghapus baris `dbpanel_repl` di master atau
  server karantina: `createReplUser` hanya untuk `dbpanel_repl@%` dan menolak
  bila baris user itu sudah ada di host mana pun; `dropUser` di sana hanya
  untuk akun dump (`A/pins.go:1032-1060`, `A/users.go:300-312`).
- **Pin sumber.** `mysql.promote` ditolak agent pada peran selain replika, pada
  replika tanpa pin sumber, dan bila host:port `OldSource` tidak sama dengan
  sumber yang dipin (`sameSource`, `A/pins.go:935-945`). Jadi penyerang hanya
  bisa menyuruh kandidat membaca master lama yang memang dipin di kandidat.
  Pin itu bisa berpindah: root (`set-role`, `set-source`) atau klaim pertama
  panel sesudah server dibuat `unassigned`.
- **Catatan promote** (`PromotingFile`: Mode, OldSource, At, ConnID, Boot,
  Opened) ditulis kandidat tepat sebelum ia membuka tulis
  (`writeOpeningMarker`: `A/promote.go:415`, `:638`, `:1175`,
  `A/promote_open.go:185`, `:251`), atau oleh `checkResume` pada server yang
  sudah bisa ditulis tanpa catatan (`A/promote.go:905-915`). Catatan hanya
  dihapus `ClearHoldAndPromoting` (`A/hold.go:187`): di `finishPromote`
  sesudah `PromoteToMaster` dan `WritePromoted` (`A/promote.go:1678-1688`), di
  `clearHeld` (`A/hold_release.go:261`), di `set-role master` root
  (`A/pins.go:573`), dan di `settleRebuilt` (`A/pins.go:830`). Peran lain
  yang dipasang root menyimpan catatan itu. Catatan promosi selesai
  (`Promoted`, Mode, OldSource, At) ditulis di `finishPromote` dan tetap ada.
- Agent sudah menulis akun di luar binary log dengan baca-saja diangkat
  sebentar (`createAccount` `A/users.go:313-327`, `liftReadOnly`
  `A/dump.go:568`).
- Karantina tidak mengubah akun (`A/quarantine.go:84-171`,
  `selfQuarantine` `A/promote_lock.go:1365-1397`). Karantina saat MySQL mati
  menghapus berkas kunci, menulis pin dan kunci start, dan hanya mencatat di
  memori (`quarantinePending`) bahwa baca-saja menyusul (`:156-170`).
  `set-role quarantined` root hanya menulis pin; `guardQuarantined`
  (`A/quarantine.go:255-450`) lalu membuat MySQL baca-saja dan memasang kunci
  start, tanpa menyentuh akun.
- Kunci start (`A/startlock.go:24-40`) adalah satu baris `init_file` di
  konfigurasi yang dikelola agent, menunjuk berkas `dbpanel-start-lock.sql`.
  Ia hanya dipasang untuk server karantina, dan dilepas saat server keluar
  dari karantina. `@@global.init_file` MySQL yang berjalan tetap menyebut
  berkas itu sampai MySQL dinyalakan ulang.
- CLI `lock-master` (`internal/agent/cli.go:940-990`) menolak bila kunci
  sudah berdiri, lalu `LockWrites`, lalu `WriteLockIfNone` di bawah flock
  berkas kunci. Bila sementara itu kunci kandidat muncul, ia tidak
  menimpanya: kunci itu dibiarkan, pesan dicetak, keluar 1.
- Panel menolak memulai promote terencana selama agent server mana pun di
  topologi itu berbeda versi dari panel (baris "Versi agent", G1a/G1f,
  `P/gate.go:497-508`).
- Sesudah agent kandidat menolak `mysql.promote` terencana yang terkirim dan
  kandidat terbaca baca-saja, panel menyimpan "tidak terkirim" lalu membuka
  kunci master sendiri (`promoteFailed`, `promoteUndo`,
  `P/promote.go:1078-1235`). Pekerjaan berakhir gagal. Halaman pekerjaan lalu
  menawarkan **Ulangi dari tahap ini** (dengan kata sandi, daftar Prasyarat
  dan batas 24 jam) dan, hanya bila pembukaan kunci itu gagal, **Buka kunci
  promote** (`internal/panel/web/handlers_jobs.go:376-470`,
  `web/templates/job_detail.html:134-151`). Bila kandidat melapor catatan
  promote atau tahanan, panel menulis P186 ("Langkah berikutnya untuk … ada
  di halaman replikanya", `P/promote_sent.go:300-420`).
- Halaman replika untuk server yang ditahan tanpa kanal replikasi
  menampilkan P134k (`P/held.go:107-118`,
  `internal/panel/web/handlers_held.go`), yang menyebut jalan root
  `sudo dbpanel agent set-role master`, lalu `sudo dbpanel agent
  unlock-master`, sesudah master lama dikarantina. Panduan panel "Replika yang
  ditahan sesudah promote batal" (`web/templates/panduan.html:182-203`)
  menjelaskan jalan yang sama.

## 4. Pendekatan yang dipertimbangkan

- **(a) Kunci bernama atau tanda tabel di master, dibaca kandidat.** Kalah:
  panel bisa masuk ke M sebagai `dbpanel_repl` (atau akun dump buatannya) dan
  memegang nama apa pun, dan kandidat tidak bisa melihat pemegangnya (tanpa
  PROCESS). Tabel tanda butuh hak baru, skema baru di data rumah sakit, dan
  tetap butuh pengangkatan baca-saja saat karantina. Bila ditulis ke binary
  log, panel bisa memasang filter replikasi di kandidat untuk melewatinya.
- **(b) Kandidat membaca replika lain milik M.** Kalah: varian 2 tidak
  tertutup (sesudah promote, A bukan replika M lagi). Daftar replika berasal
  dari panel atau dari `SHOW REPLICAS`, yang bisa dipalsukan lewat
  `dbpanel_repl`. Satu replika yang mati akan menahan setiap promote
  terencana.
- **(c) Mengunci akun `dbpanel_repl` saat karantina.** Kalah: varian 1 tidak
  tertutup. Butuh pengangkatan baca-saja. Bukti aturan 1a kandidat yang sah
  lalu mendapat galat dan berakhir di `oldStateUnreadable`
  (`A/promote.go:758-763`): promote setengah jalan yang tidak bisa
  dituntaskan. Juga memutus semua replika M, dan bertahan melewati bangun
  ulang dump.
- **(d) Agent master memegang kunci bernama di MySQL kandidat.** Sehat secara
  prinsip, tetapi identitasnya alamat IP pengirim (gagal di belakang IP
  virtual atau dengan dua kartu jaringan). Sandi kandidat hanya di memori
  (`promoteGuard.cred`, `A/promote_lock.go:80-85`), jadi sesudah agent master
  restart tanda tidak bisa dipasang lagi dan promote setengah jalan bisa
  terdampar, kecuali sandi disimpan tersegel di disk. Disimpan sebagai
  cadangan bila U-AG1-1 gagal.
- **(e) Tanda kunci sebagai hak akun di master lama. Dipilih.** Hanya akun
  yang boleh memberi hak yang bisa menulisnya, jadi bukan panel. Setiap
  kandidat bisa membacanya dengan akun yang sudah dipakainya, tanpa GRANT
  baru di pemasangan lama. Tanda bertahan melewati restart agent dan MySQL.
  Kedua varian tertutup, dan promote yang sah tidak bergantung pada memori
  agent master.

**Untuk S1, dipertimbangkan di revisi 2:**

- **Menulis ulang tanda menjadi "karantina di bawah A" di setiap karantina
  normal.** Kalah: M saat itu terkunci, jadi setiap promote yang normal butuh
  pengangkatan `super_read_only` (5.4). Revisi 1 sengaja membatasi
  pengangkatan ke cabang yang langka.
- **Memeriksa sumber kanal replikasi yang berjalan sama dengan `OldSource`.**
  Tidak ditambahkan: agent hanya memasang kanal ke sumber yang dipin, dan
  sumber yang dipin sudah wajib sama dengan `OldSource`. Pemeriksaan itu tidak
  menutup apa pun yang belum tertutup pin, dan tidak berlaku untuk kandidat
  tanpa kanal.
- **Dipilih: nomor kunci.** Setiap kunci membawa nomor acak baru. Kandidat
  mencatat nomor yang dipakainya di disk-nya sendiri dan tidak pernah membuka
  tulis pertama kali dengan nomor yang sudah dipakai. Tidak butuh pengangkatan
  di jalur normal.

## 5. Mekanisme yang diputuskan

### 5.0 Yang berubah dari revisi 1

| | Revisi 1 | Revisi 2 |
|---|---|---|
| Tanda kunci | uuid kandidat | uuid kandidat **dan nomor kunci acak** |
| Sesudah karantina normal (di bawah calon kunci) | uuid master baru | tanda kunci dibiarkan (tanpa tulis, tanpa pengangkatan) |
| Karantina di bawah server lain | uuid master baru | bentuk karantina `pq-<uuid>`, hanya untuk penuntasan |
| Karantina oleh root (`set-role quarantined`) | tanda tidak disentuh (S2) | penjaga mengganti tanda kunci dengan `nobody` |
| Tanda yang menyebut "saya" | cukup untuk membuka | pembukaan pertama: tanda kunci "saya", nomor belum terpakai, MySQL master lama tanpa kunci start; penuntasan: catatan hidup (5.1) |
| "Tanpa tanda" di penuntasan | catatan menyebut master lama | catatan **hidup** menyebut master lama (S3) |
| `lock-master` root | `nobody` di luar flock | `nobody` di dalam flock, hanya bila tidak ada kunci (S4) |
| Catatan tanda terutang | berkas terpisah | target tanda disimpan bersama pin karantina; penjaga menegakkannya tiap putaran |
| Celah karantina-saat-MySQL-mati (R3) | celah sampai putaran penjaga | ditutup dengan membaca `@@global.init_file` master lama |
| Bangun ulang | tanda dibiarkan (R4) | `nobody` saat bangun ulang selesai |
| P264 | menunjuk halaman pekerjaan | menunjuk halaman replika server ini (S5) |

### 5.1 Tanda, nomor kunci, dan catatan hidup

Tanda adalah `GRANT SELECT ON \`<nama>\`.* TO dbpanel_repl@<setiap host>`.
Skema itu tidak pernah dibuat. Pernyataannya dijalankan dengan
`sql_log_bin = 0`, jadi tidak ada GTID dan replika tidak menerimanya. Pada
setiap waktu ada tepat satu tanda. `<nama>` (paling panjang 60 karakter;
batas MySQL 64) adalah salah satu dari:

- **Tanda kunci** `dbpanel-pl-<uuid>-<nomor>`: `<uuid>` server_uuid kandidat
  (32 heksadesimal kecil tanpa tanda hubung), `<nomor>` 16 heksadesimal acak
  (`crypto/rand`) yang dibuat baru oleh setiap `lockForPromote`. Ditulis
  bersama berkas kunci dan tetap ada sampai kunci berakhir dengan dibuka, atau
  sampai karantina di bawah server lain.
- **Tanda karantina** `dbpanel-pq-<uuid>`: master lama dikarantina di bawah
  server `<uuid>`, yang bukan calon tanda kunci yang ada.
- **`dbpanel-pl-nobody`**: tidak satu server pun.

Nama itu tidak memuat `_` atau `%`, jadi bukan pola. Tidak ada tanda sama
sekali berarti master dengan agent lama, atau master yang belum pernah dikunci
sejak diperbarui.

**Nomor terpakai.** Kandidat menyimpan, di direktori agent-nya, setiap nomor
kunci yang pernah ia pakai untuk menulis catatan promote. Nomor itu dicatat
**sebelum** catatan promote ditulis, ditulis seperti berkas pin, dan tidak
pernah dihapus (16 byte per promote).

**Catatan hidup.** Catatan promote server ini *hidup* untuk master lama M bila
semuanya benar:

1. berkas catatan promote ada (jadi `finishPromote` belum menghapusnya);
2. ia menyebut `OldSource` permintaan ini, yang juga sumber yang dipin (aturan
   pin, bagian 3);
3. peran server ini replika (sudah dijamin pemeriksaan pin);
4. tidak ada catatan `Promoted` dengan `OldSource` yang sama dan waktu sama
   atau lebih baru dari catatan promote (promote itu sudah sampai
   `PromoteToMaster` tetapi penghapusan catatannya gagal);
5. untuk tanda kunci: nomor di catatan sama dengan nomor tanda.

Promote yang sudah tuntas tidak pernah punya catatan hidup: penuntasan
menghapus catatannya, dan bila penghapusan itu gagal, butir 3 dan 4
menolaknya. Bangun ulang (`settleRebuilt`) dan `set-role master` root juga
menghapusnya.

### 5.2 Aturan kandidat

Pembacaan tanda (a), bendera, set GTID dan `@@global.init_file` (b), tanda
lagi (c), pada satu sambungan, di bawah tanda buka-tulis kandidat
(`readPeerMarked`, `readPeerSignMarked` di `A/peer.go`). *Tak terbaca*
berarti: user bukan `dbpanel_repl`, pembacaan gagal, (a) dan (c) berbeda,
atau lebih dari satu tanda.

**Kandidat tanpa catatan hidup (pembukaan pertama):** `lockedVerdict`
terencana, `verifyOldSource` terencana, `recheckOldSource`. Semua wajib:

- tanda kunci dengan uuid server ini. Selain itu: tanda lain atau tanda
  karantina (juga di bawah server ini) menjadi P304, tidak ada tanda P305, tak
  terbaca P307;
- nomornya belum terpakai di server ini, atau P319;
- `@@global.init_file` master lama tidak menyebut berkas
  `dbpanel-start-lock.sql`, atau P321.

Di `recheckOldSource`, perubahan apa pun menjadi P306, lalu `restore` seperti
sekarang.

**Kandidat dengan catatan hidup (penuntasan):** cabang "master sebenarnya"
(`lockedVerdict` terencana dengan transaksi sendiri, lalu `ownWritesRecheck`)
dan `openNoChannel` (`oldMasterProof` bukti (i)). Diterima bila tanda adalah:

- tanda kunci dengan uuid dan nomor catatannya;
- tanda karantina dengan uuid server ini; atau
- tidak ada (agent master lama versi lama).

Selain itu: di cabang "master sebenarnya" P308, di `openNoChannel` P264 dengan
keadaan P309. `init_file` tidak diperiksa di sini: master lama yang
dikarantina di bawah server ini memang menyala dengan kunci start.

**Tidak berubah:** `checkResume` dan aturan 1a untuk server yang sudah bisa
ditulis (selain menyimpan nomor tanda bila tanda menyebut server ini,
tanpa menjadikannya syarat), P158, semua jalur darurat, bukti (ii).

### 5.3 Aturan master lama (agent)

Semua tulisan tanda lewat `markPromote(nama)` di berkas baru
`A/promote_marker.go`: satu sesi admin, `sql_log_bin = 0`, pengangkatan lewat
`liftGate` hanya bila `super_read_only` ON (akun admin boleh GRANT di bawah
`read_only` saja; diukur U-AG1-3); REVOKE setiap hak `dbpanel-p*`, GRANT
untuk nama itu di setiap baris `accountHosts(dbpanel_repl)`, lalu dibaca
ulang: harus tepat satu tanda, sama dengan nama itu, di setiap baris.

**Satu aturan untuk tanda kunci dan `nobody`:** keduanya hanya ditulis di
bawah flock berkas kunci. Tanda kunci hanya bersama penulisan berkas kunci
calon itu. `nobody` hanya bila tidak ada berkas kunci. Jadi tidak ada urutan
yang meninggalkan tanda kunci untuk calon yang kuncinya tidak berdiri, atau
menimpa tanda kunci yang masih berdiri.

1. **`lockForPromote`/`takeLock`.** Bila `@@global.init_file` MySQL ini masih
   menyebut kunci start (server ini keluar dari karantina tanpa MySQL-nya
   dinyalakan ulang), tolak dengan P323 sebelum apa pun. Sesudah semua
   penolakan lain: dalam satu genggaman flock, buat nomor baru, tulis tanda
   kunci, lalu berkas kunci (yang juga menyimpan nomor itu); lalu `LockWrites`.
   Galat tanda menjadi P310 sebelum berkas kunci ditulis, jadi kontrak
   "bad_params berarti belum dikunci" (`A/promote_lock.go:287-299`) tetap
   benar.
2. **`openUnderSign`** (penjaga dan `unlockPromote`): sesudah `OpenWrites` dan
   berkas kunci terhapus, selagi tanda buka-kunci masih dipegang, di bawah
   flock dan hanya bila tidak ada berkas kunci baru: `nobody`. M sudah bisa
   ditulis, jadi tanpa pengangkatan. Galat hanya dicatat di log agent.
3. **Karantina** (`selfQuarantine(newSource, addr, newUUID)` dan
   `A/quarantine.go`). **Target tanda** ditentukan dulu: bila tanda kunci yang
   ada menyebut `newUUID`, targetnya tanda itu sendiri (tidak ada tulis);
   bila tidak, `dbpanel-pq-<newUUID>`. Target ditulis bersama pin karantina,
   sebelum apa pun (bidang pin, atau berkas kecil di sampingnya, dengan cara
   tulis pin). Lalu, dengan MySQL menyala: bila M bisa ditulis, tanda ditulis
   lalu `persistReadOnly`; bila M terkunci, `persistReadOnly` lalu tanda lewat
   pengangkatan. Galat tidak pernah membatalkan karantina. Dengan MySQL mati:
   tidak ada tulis; penjaga yang menulisnya. Pemanggil membawa uuid dari
   pembacaan mereka sendiri: `guardPromotedStep` (kandidat; tanda sudah sama,
   tanpa tulis), replika dalam daftar yang bisa ditulis (`:1123-1130`), kedua
   tempat `quarantineNeeded` (`:796-803`, `:1248-1252`), dan karantina panel
   (uuid dari `st`).
4. **`set-role quarantined` root** menulis pin seperti sekarang, dengan target
   tanda "tidak diketahui" (CLI tidak tahu uuid master baru). Pin karantina
   dari agent lama juga dibaca "tidak diketahui".
5. **`guardQuarantined`**, setiap putaran dengan MySQL menjawab dan kunci
   pengangkatan bebas, membaca tanda dan membandingkannya dengan target:
   - target diketahui: bila tanda berbeda, tulis target (pengangkatan);
   - target tidak diketahui: tanda kunci diganti `nobody` (pengangkatan);
     tanda karantina, `nobody`, dan tidak ada tanda dibiarkan.
   Tanda dibaca dulu, jadi putaran biasa tidak menulis dan tidak mengangkat.
   Ini menggantikan "catatan terutang" revisi 1, dan bertahan melewati restart
   agent.
6. **Keluar dari karantina.** `settleRebuilt` (akhir bangun ulang) dan
   `set-role` root dari `quarantined` ke peran lain menghapus target tanda.
   Akhir bangun ulang menulis `nobody` selagi pengangkatan bangun ulang
   berlaku; ini juga menimpa tanda donor yang ikut tersalin clone (R4 revisi 1).
   Galatnya hanya dicatat.
7. **CLI `lock-master` (S4).** Dalam satu genggaman flock: baca kunci; bila
   kunci kandidat berdiri, tolak dengan pesan yang ada, tanpa menyentuh tanda
   dan bendera; bila tidak, tulis `nobody` (pengangkatan lewat `liftGate`
   hanya bila `super_read_only` sudah ON). Lalu `LockWrites`, lalu
   `WriteLockIfNone` seperti sekarang. Bila kunci kandidat muncul di antara
   dua genggaman itu, kunci dan tanda kunci kandidat itu ditulis bersama di
   bawah flock-nya, dan `lock-master` membiarkannya (pesan yang ada, keluar 1).
   `lock-master` tidak pernah menimpa kunci atau tanda kandidat. Promote yang
   sedang berjalan tidak terganggu: tandanya tetap, dan bendera yang dipasang
   `lock-master` adalah bendera yang sama yang dibutuhkan kuncinya. Galat
   `nobody` menjadi peringatan P317; kunci tetap dipasang.
8. **CLI `unlock-master`** pada master: sesudah `OpenWrites` dan kunci
   terhapus, di bawah flock dan hanya bila tidak ada kunci baru, `nobody`.
   Galat menjadi P316.
9. **Tidak berubah:** proto, panel (selain README), `unlockPromote` di luar
   `openUnderSign`, aturan pembukaan penjaga, `checkResume`.

### 5.4 Pengangkatan sekejap (keputusan 3)

Pengangkatan `super_read_only` (dengan `read_only` tetap ON) hanya di cabang
yang langka: karantina di bawah server selain calon kunci yang masih berdiri;
penjaga yang menulis target karantina sesudah MySQL mati atau sesudah
pengangkatan gagal; penjaga yang mengganti tanda kunci dengan `nobody` di
bawah karantina root; `lockForPromote` dan `lock-master` pada master yang
`super_read_only`-nya sudah ON tanpa kunci. Promote yang normal tidak
mengangkat. Yang terbuka selama beberapa milidetik itu: akun dengan SUPER atau
CONNECTION_ADMIN (termasuk root dan akun admin agent) bisa menulis ke M. Di
karantina, tulisan seperti itu menjadi transaksi M yang tidak ada di master
baru, jadi data bercabang di server yang sedang disingkirkan. Aplikasi biasa
tidak terkena (`read_only` tetap ON). Pengangkatan lewat `liftGate`, sama
dengan bangun ulang, dan penjaga karantina menganggap kunci pengangkatan yang
dipegang sebagai sah.

### 5.5 Bagaimana S1 sampai S5 ditutup

- **S1 (tanda karantina basi, promote terencana lama dikirim ulang).** Seperti
  tertulis, S1 sudah ditolak hari ini: A yang dibangun ulang sebagai replika C
  dipin ke C, dan `OldSource` M tidak sama dengan pin itu. Keluarga yang lebih
  luas (A dipin lagi ke M oleh root, atau lewat klaim pertama sesudah
  `unassigned`) ditutup revisi 2. Tanda di M sesudah karantina normal masih
  tanda kunci A dengan nomor n, tetapi A sudah mencatat n terpakai (P319). A
  tidak punya catatan hidup: penuntasan menghapusnya, bangun ulang juga, dan
  `Promoted` menolak sisanya. Tanda karantina tidak pernah membuka tulis
  pertama kali. Bila MySQL M sudah dinyalakan ulang sejak karantina, `init_file`
  menolaknya juga (P321).
- **S2 (`set-role quarantined` root).** Penjaga M mengganti tanda kunci A
  dengan `nobody` pada putaran pertama dengan MySQL menyala. A, yang tidak
  pernah membuka tulis, ditolak (P304). Yang masih bisa menuntaskan, per kasus:
  - Server yang sudah bisa ditulis (R yang dipromote darurat, atau kandidat
    yang sudah membuka tulis): `checkResume` dan aturan 1a tidak membaca
    tanda. Aman karena server itu sudah menerima tulisan; tidak ada penulis
    baru.
  - Server terkunci yang memegang catatan hidup dari M, dan tanda di M adalah
    tanda karantina di bawahnya (dari karantina panel sebelumnya), atau tidak
    ada tanda (agent lama): menuntaskan seperti biasa.
  - Server terkunci dengan catatan hidup, dan tanda `nobody`: agent tidak
    menuntaskan. P308 atau P264 menunjuk jalan root yang sudah ada (P134k di
    halaman replikanya, dan panduan "Replika yang ditahan sesudah promote
    batal"): `set-role master` lalu `unlock-master` di server itu. Aman karena
    M dipin karantina dan dijaga kunci start, dan root memutuskan bahwa tidak
    ada server lain yang menjadi master. Ini bukan promote yang terdampar:
    jalannya disebut, dan sama dengan jalan yang sudah diajarkan P183 dan
    P134k untuk karantina root.
  Celah sebelum putaran penjaga pertama dengan MySQL menyala: lihat R3.
- **S3 (siklus catatan promote).** Ditulis tepat sebelum pembukaan tulis atau
  oleh `checkResume`; dihapus hanya oleh penuntasan, `clearHeld`, `set-role
  master` root, dan `settleRebuilt` (bagian 3). Pengecualian "tanpa tanda"
  dan penerimaan tanda karantina kini hanya untuk catatan hidup (5.1): yang
  menyebut `OldSource` ini, pada server berperan replika, belum disusul
  `Promoted`, dan, untuk tanda kunci, dengan nomor yang sama. Promote yang
  sudah tuntas tidak bisa memakainya.
- **S4 (`lock-master`).** Mengambil flock yang sama dengan `lockForPromote`,
  menulis `nobody` di dalamnya hanya bila tidak ada kunci, dan menolak (tidak
  menimpa) bila kunci kandidat berdiri (5.3 butir 7).
- **S5 (macet di baris 5).** Bila agent M tidak pernah berjalan lagi, tanda
  karantina di bawah B tidak pernah ditulis, dan `openNoChannel` B menolak
  dengan P264/P309 selamanya. Jalan keluar yang bekerja, dibaca di kode:
  panel menulis P186 yang menunjuk halaman replika B; halaman itu menampilkan
  P134k karena B tidak punya kanal (`heldExit`, `P/held.go:111-118`); P134k
  menyebut `sudo dbpanel agent set-role master`, lalu `sudo dbpanel agent
  unlock-master` di B. `set-role master` menghapus catatan dan tahanan B. Aman
  karena M dipin karantina dan kunci start-nya membuat MySQL M menyala
  baca-saja tanpa agent. P264 kini menunjuk halaman replika server ini, bukan
  "halaman pekerjaan promote itu" (yang tidak selalu ada).

## 6. Alur yang ada, ditelusuri

"Tanda" berarti tanda di M. "Kunci(A,n)" adalah tanda kunci untuk A dengan
nomor n. Semua alur dibaca di kode; yang ditandai *baru* berubah oleh rencana
ini.

| # | Alur | Tanda | Hasil |
|---|---|---|---|
| 1 | Promote terencana normal ke A | Kunci(A,n) sejak kunci; tetap sesudah karantina di bawah A | Lolos; A mencatat n terpakai sebelum catatan promote; karantina tanpa tulis tanda dan tanpa pengangkatan |
| 2 | **Ulangi dari tahap ini** sebelum titik tak kembali, sesudah restart agent M, MySQL M atau panel | Kunci(A,n) (di `mysql.db`) | Lolos bila A belum menulis catatan. Bila sudah, A ditahan atau sedang menuntaskan; panel sudah membuka kunci, dan Ulangi mengunci lagi dengan nomor baru. MySQL M yang terkunci (bukan karantina) menyala tanpa kunci start |
| 3 | Sesudah titik tak kembali: kandidat bisa ditulis | tidak disyaratkan | `checkResume`, aturan 1a, P158 tidak berubah |
| 4 | Kandidat dikunci lagi dengan transaksi sendiri (`openOwnWrites`), atau tanpa kanal (`openNoChannel`) | Kunci(A,n) atau karantina di bawah A | Lolos dengan catatan hidup bernomor n |
| 5 | Promote darurat ke B, B dikunci lagi tanpa kanal, M kembali dan dikarantina di bawah B | karantina di bawah B (*baru*), ditulis karantina atau penjaga M | `openNoChannel` B lolos. Bila agent M tidak berjalan lagi: P264/P309, lalu P186, lalu P134k di halaman replika B (S5) |
| 6 | **Batalkan promote**, **Buka kunci promote**, **Buka master**, pembukaan penjaga di tenggat | `nobody` sesudah dibuka (*baru*) | Pembukaan tidak berubah; galat tanda hanya dicatat |
| 7 | **Teruskan promote** | Kunci(A,n) | Cabang "master sebenarnya" lolos dengan catatan hidup |
| 8 | Promote darurat, master mati | tidak dibaca | Tidak berubah |
| 9 | Penjaga: replika dalam daftar X bisa ditulis dengan transaksi M | karantina di bawah X, lewat pengangkatan (*baru*) | Karantina seperti sekarang |
| 10 | Karantina oleh panel, M bisa ditulis | karantina di bawah master baru, sebelum baca-saja | Tanpa pengangkatan |
| 11 | Karantina oleh panel, MySQL M mati | target disimpan bersama pin | Sesudah MySQL menyala, `init_file` menolak setiap pembukaan pertama; penjaga menulis target |
| 12 | Karantina lalu bangun ulang (dump atau clone) | `nobody` di akhir bangun ulang (*baru*) | `settleRebuilt`, `databasesNotCopied` tidak berubah |
| 13 | Replika offline lalu repoint, `set-source`, Resync | tidak dibaca | Tidak berubah |
| 14 | Kandidat yang ditahan: **Start replika** dengan bukti (`A/hold_release.go`) | tidak dibaca | Tidak berubah; catatan terhapus, nomor tetap terpakai |
| 15 | `lock-master`, `unlock-master` oleh root | `nobody` di bawah flock (*baru*) | Perintah tidak berubah selain satu baris peringatan bila tanda gagal |
| 16 | **Buka kunci master**, **Perbaiki pengaturan tersimpan** | tidak disentuh | Di bawah `promoteMu` dan tanda buka-kunci (AG-2) |
| 17 | Root `set-role quarantined` di M (P183, P312, P315, panduan) | tanda kunci menjadi `nobody` (*baru*) | Kandidat yang belum membuka tulis ditolak; jalan root di server master baru tidak berubah (S2) |
| 18 | Root `set-role` dari `quarantined` ke peran lain | target dihapus | Tanda ditimpa saat dikunci lagi |
| 19 | Server bekas karantina dipakai lagi sebagai master tanpa MySQL dinyalakan ulang, lalu dikunci | tidak ditulis | *Baru*: P323; nyalakan ulang MySQL sekali, lalu Ulangi |
| 20 | Varian 1 dan 2 AG-1, AG-c18, S1, S2 | | Ditolak (P304, P319, P321) |

Jalur penuntasan mendapat dua penolakan baru (tanda lain, atau `nobody`).
Panel yang jujur mencapainya hanya bila root mengkarantina master lama dengan
tangan di tengah promote, atau agent master lama tidak berjalan lagi; kedua
teksnya menunjuk jalan root yang sudah ada.

### 6.1 Keadaan yang diperiksa terhadap penyerang

Penyerang: panel yang mengatur urutan dan waktu pesan dan mengirim ulang
promote terencana lama ke server mana pun dengan `OldSource` apa pun. Untuk
setiap keadaan: server mana selain master baru yang sebenarnya bisa membaca
"saya" (tanda kunci untuk dirinya, tanda karantina di bawah dirinya) atau
"tanpa tanda dengan catatan".

| Keadaan M | Yang bisa lolos | Mengapa aman |
|---|---|---|
| Kunci untuk A berdiri | A saja, sekali per nomor | A calon tunggal kunci itu; server lain membaca tanda lain |
| Kunci berakhir dibuka (penjaga, panel, root) | tidak ada | `nobody` |
| `lock-master` root | tidak ada | `nobody`; tidak menimpa kunci kandidat |
| Dikarantina di bawah A (normal) | A dengan catatan hidup bernomor n | A master baru; A yang sudah tuntas mencatat n terpakai dan tidak punya catatan hidup |
| Dikarantina di bawah X (bukan calon kunci) | X dengan catatan hidup | X sudah bisa ditulis saat karantina dipicu; tanda karantina tidak membuka tulis pertama kali |
| Dikarantina dengan MySQL mati, MySQL lalu menyala | tidak ada pembukaan pertama | `init_file` menyebut kunci start |
| Dikarantina root, tanda kunci A belum diganti | A (beberapa detik) | R3 |
| Bekas karantina, dibangun ulang (dump atau clone) | tidak ada | `nobody`, target dihapus |
| Bekas karantina, dipakai lagi tanpa MySQL dinyalakan ulang | tidak ada | dikunci ditolak (P323); kandidat juga menolak (P321) |
| Server yang dibangun ulang lalu dipin lagi ke M (S1) | tidak ada | nomor terpakai, tanpa catatan hidup |
| Server ditahan dengan catatan (dari `restore`) | server itu, bila tanda masih kunci untuknya dengan nomor yang sama, atau karantina di bawahnya | Itu calon kunci yang sama, atau master baru |
| Kandidat dikunci lagi (tahanan "relock") | sama dengan baris di atas | sama |
| Server yang sudah bisa ditulis, catatan dari `checkResume` | tidak membuka apa pun yang baru | sudah bisa ditulis |
| M agent lama, tanpa tanda, terkunci | hanya pemegang catatan hidup | catatan ditulis hanya oleh server yang sudah lolos pembukaan pertama, bukti darurat, atau sudah bisa ditulis; R1 untuk kandidat agent lama |
| Pin kandidat dipindah ke master lama lain | aturan yang sama untuk master itu | pin wajib sama dengan `OldSource` |
| Promote darurat ke Y selagi promote terencana ke A setengah jalan dan M mati | A dan Y | R7, sudah ada sebelum rencana ini |

## 7. Perubahan model kunci

Kunci promote adalah kedua bendera baca-saja master lama ditambah bukti
kandidat sendiri, dan mulai rencana ini juga satu tanda yang mengikat kunci
itu pada satu server dan satu nomor kunci. Agent master menulis tanda itu di
MySQL-nya sendiri, di luar binary log, sebagai hak SELECT untuk
`dbpanel_repl` atas skema yang tidak pernah dibuat. Hanya akun yang boleh
memberi hak yang bisa menulisnya, jadi panel tidak bisa, dan setiap kandidat
bisa membacanya dengan akun replikasinya. Tanda kunci menyebut kandidat dan
nomor baru sejak kunci dipasang, ditulis bersama berkas kunci di bawah satu
flock, dan menjadi "tidak satu server pun" saat kunci berakhir dengan dibuka,
dipasang root, atau master dikarantina root. Karantina di bawah server selain
calon kunci menulis tanda karantina untuk server itu. Kandidat membuka tulis
pertama kali hanya bila tanda kunci menyebut dirinya dengan nomor yang belum
pernah dipakainya, dan MySQL master lama tidak menyala dengan kunci start;
semua dibaca sebelum dan sesudah bendera, di bawah tanda buka-tulisnya. Server
yang menuntaskan promote-nya sendiri membutuhkan catatan promote yang hidup
dari master lama itu, dan tanda yang menyebut kunci yang sama, karantina di
bawah dirinya, atau tidak ada tanda (agent lama). "Satu promote per topologi"
kini ditegakkan agent, tidak hanya panel.

## 8. Kegagalan baru, dan yang dilihat operator

- **Tanda gagal ditulis saat mengunci.** Penolakan P310 sebelum berkas kunci
  ditulis. Panel menganggap master tidak pernah dikunci, dan itu benar.
  Pekerjaan gagal di langkah kunci; jalan keluarnya **Ulangi dari tahap
  ini**.
- **Master bekas karantina dengan MySQL yang belum dinyalakan ulang.** P323
  sebelum berkas kunci ditulis; pekerjaan gagal di langkah kunci. Jalan
  keluar: nyalakan ulang MySQL di server itu, lalu **Ulangi dari tahap ini**.
- **Pembukaan pertama ditolak** (P304, P305, P307, P319, P321). Agent kandidat
  tidak mengubah apa pun. Panel membuka kunci master sendiri (`promoteUndo`).
  Pekerjaan gagal dengan kalimat agent di log. Halaman pekerjaan menawarkan
  **Ulangi dari tahap ini**, dan **Buka kunci promote** bila pembukaan
  otomatis gagal.
- **Tanda berubah di pembacaan terakhir.** P306, lalu `restore` yang ada
  (replikasi jalan lagi, atau ditahan dengan teksnya sendiri). Bila kandidat
  ditahan, panel menulis P186 yang ada dan menunjuk halaman replikanya.
- **Penuntasan ditolak** (P308, P264 dengan P309). Tidak ada yang diubah.
  Panel menulis P186 dan menunjuk halaman replika; teks agent menyebut jalan
  root yang sudah ada.
- **Tanda gagal ditulis saat karantina, pembukaan, atau bangun ulang.** Tidak
  terlihat operator: semuanya tetap berhasil. Log agent mencatatnya;
  karantina meninggalkan target yang ditulis penjaga kemudian.
- **Restart, jam, tenggat:** tidak ada yang baru. Tanda tersimpan di
  `mysql.db`, nomor terpakai dan target di disk agent; tidak ada yang
  bergantung pada jam selain urutan `Promoted` dan catatan promote di server
  yang sama.
- **Master baca-saja:** tidak ada keadaan baru. Semua jalan keluar kunci tetap
  (penjaga di tenggat, **Buka kunci promote**, `unlock-master`).

**Versi campuran (keputusan 5).** Kandidat dengan agent baru menolak
pembukaan pertama di samping master yang tidak punya tanda.

- Yang biasanya dilihat operator: bukan penolakan agent, tetapi baris merah
  "Versi agent" saat memulai promote terencana: "Agent di <master> versi …,
  panel versi …" dengan perbaikan "Perbarui agent di server itu (Pasang ulang
  agent di halaman server), lalu muat ulang halaman ini." (G1a/G1f, sudah
  ada). Tidak ada yang dikunci.
- P305 hanya tercapai bila kunci master dipasang agent lama dan agent itu
  diperbarui selagi kunci berdiri, atau panel tanpa nomor versi. Yang
  dilihat: kalimat P305 di log pekerjaan, lalu "Kunci master dibuka; master
  tidak berubah." dari pembukaan otomatis. Jalan keluarnya: **Pasang ulang
  agent** di halaman server master bila belum, lalu **Ulangi dari tahap ini**
  (dalam 24 jam) atau promote baru dari halaman master. Bila pembukaan
  otomatis gagal, halaman pekerjaan menampilkan **Buka kunci promote**, yang
  ditekan lebih dulu. Ulangi ditolak selama catatan kunci berdiri, dan
  penolakannya menyebut tombol itu (T12b, sudah ada).
- Kandidat dengan agent lama mengabaikan tanda dan tetap terbuka terhadap AG-1
  (R1).
- Promote yang sudah memegang catatan hidup menuntaskan di samping master
  tanpa tanda, jadi pembaruan di tengah promote tidak membuatnya terdampar.
  Pin karantina dari agent lama dibaca "target tidak diketahui": penjaga
  hanya mengganti tanda kunci, dan master lama dari agent lama tidak punya
  tanda kunci.
- Tempat panel mengatakannya: README, bagian "Pembaruan" (P318). Tidak perlu
  pemeriksaan baru di panel: baris "Versi agent" sudah menahan setiap promote
  terencana sampai semua agent diperbarui.

## 9. Teks baru dan teks yang berubah

Semua dari agent kecuali P318. Panel menampilkannya dengan label "Pesan dari
agent <server> (bukan dari panel): ". `%s` untuk tanda dibaca sebagai "kunci
untuk server lain (server_uuid <uuid>)", "kunci untuk server ini", "karantina
di bawah server lain (server_uuid <uuid>)", "karantina di bawah server ini",
atau "tidak satu server pun". Nomor kunci tidak pernah ditampilkan. P320 dan
P330 sudah dipakai rencana lain dan dilewati.

- **P304**, kandidat, pembukaan pertama, tanda bukan kunci untuk server ini.
  Dicapai oleh kedua varian AG-1, S2, promote yang menyela `lock-master` root,
  dan master yang sudah dikarantina:
  `tanda kunci promote di master lama %s menunjuk %s, bukan kunci untuk server ini: master itu dikunci untuk promote ke server lain, sudah dikarantina, kuncinya sudah dibuka, atau dikunci di servernya sendiri. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: server lain mungkin sudah menjadi master. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`
- **P305**, kandidat, pembukaan pertama, tanpa tanda:
  `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote: agent di master itu versi lama, atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`
- **P306**, kandidat, pembacaan terakhir di bawah tanda buka-tulis, lalu
  kalimat `restore` yang ada:
  `tanda kunci promote di master lama %s tidak lagi menunjuk kunci untuk server ini saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`
- **P307**, kandidat, tanda tak terbaca. Pemeriksaan awal:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini`.
  Pembacaan terakhir, lalu kalimat `restore`:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`.
  Sebab di dalam kurung: galat baca, `dibaca dengan akun %s, bukan dbpanel_repl`,
  `dua pembacaan berbeda`, `lebih dari satu tanda`, atau `init_file tidak bisa dibaca`.
- **P308**, kandidat dengan transaksi sendiri dan catatan hidup, tanda tidak
  diterima:
  `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini dan bukan karantina di bawah server ini: kuncinya sudah dibuka, master itu dikarantina dengan perintah root atau di bawah server lain, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server`
- **P309**, keadaan baru di P264 (`openNoChannel`):
  `tidak dikunci untuk promote ini dan tidak dikarantina di bawah server ini (tanda kuncinya menunjuk %s)`.
- **P264, berubah** (kalimat penutupnya). Utuh:
  `server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman replika server ini di panel`
  Halaman itu menampilkan P134k untuk server ditahan tanpa kanal (S5).
- **P310**, master, `lockForPromote`:
  `tanda kunci promote untuk kandidat %s tidak bisa dipasang di MySQL server ini (%s); master tidak dikunci`
- **P311**, master, `setReadOnly{on:false}` saat tanda buka-kunci dipegang
  (AG-2). Dicapai dari **Buka kunci master** dan **Perbaiki pengaturan
  tersimpan**:
  `tanda "sedang membuka kunci" di MySQL server ini dipegang sambungan lain (id %d): agent sedang membuka kunci promote-nya sendiri, atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: sudo dbpanel agent unlock-master`
- **P312**, master, alasan kunci dipertahankan penjaga (AG-4):
  `replika %s terbaca bisa ditulis, dan master ini belum memuat transaksi sendiri, jadi tidak bisa dipastikan replika itu bukan master baru; kunci dipertahankan. Bila replika itu menjadi master lewat promote darurat, biarkan master ini terkunci dan karantina di server ini dengan: sudo dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu ("Kunci kembali" di halaman replikanya bila terdaftar di panel), atau, bila server itu sudah tidak dipakai, hapus dari daftar di server ini dengan: sudo dbpanel agent forget-replica <host>; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)`
- **P313**, master, penolakan `mysql.unlockPromote` dalam keadaan yang sama
  (dari **Buka kunci promote**): kepala dan dua kalimat tengah P312, dengan
  `kunci tidak dibuka` sebagai ganti `kunci dipertahankan`, dan penutup
  `; sesudah itu tekan "Buka kunci promote" lagi`.
- **P314**, CLI `set-role master` dari `unassigned` saat MySQL tidak bisa
  diperiksa (AG-6), dicetak sebelum C1, lalu C5 dan pertanyaannya:
  `MySQL server ini tidak bisa diperiksa (%v), jadi tidak diketahui apakah ia masih mengikuti master lain.`
- **P315**, CLI, C2 saat pin tidak terbaca (AG-7), menggantikan C2:
  `Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent set-role <peran>; jadikan master hanya bila server ini tidak mengikuti master lain.`
- **P316**, CLI `unlock-master`, sesudah pesan selesai yang ada:
  `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); server ini tetap bisa ditulis. Tanda itu diganti saat server ini dikunci lagi.`
- **P317**, CLI `lock-master`:
  `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); kunci ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan.`
- **P318**, README, bagian "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan tanda kunci promote.** Master yang dikunci untuk promote terencana kini mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya, untuk kunci itu saja, dan kandidat menolak naik bila catatan itu menyebut server lain, kunci yang sudah dipakai, atau tidak ada. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote terencana sampai itu selesai. Selesaikan promote terencana yang masih berjalan sebelum memperbarui. Promote yang kuncinya dipasang sebelum agent master diperbarui ditolak kandidat sekali, dengan kalimat yang menyebut langkahnya: panel membuka kunci itu (atau tekan Buka kunci promote bila ditawarkan), lalu Ulangi dari tahap ini. Server yang pernah dikarantina lalu dipakai lagi sebagai master baru bisa dikunci untuk promote sesudah MySQL-nya dinyalakan ulang sekali.`
- **P319**, kandidat, pembukaan pertama, nomor kunci sudah terpakai:
  `tanda kunci promote di master lama %s menyebut kunci yang sudah pernah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru di master itu: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`
- **P321**, kandidat, pembukaan pertama, MySQL master lama menyala dengan kunci
  start:
  `MySQL master lama %s menyala dengan kunci start dbpanel (init_file %s): master itu dikarantina, atau dikeluarkan dari karantina tanpa MySQL-nya dinyalakan ulang. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang dipakai lagi sebagai master, nyalakan ulang MySQL di server itu sekali, lalu jalankan promote terencana lagi`
- **P323**, master, `lockForPromote`, `init_file` masih menyebut kunci start:
  `MySQL server ini masih berjalan dengan kunci start dbpanel dari masa karantinanya (init_file %s), walau server ini tidak lagi dikarantina; kandidat akan menolak kunci promote selama itu. Master tidak dikunci dan tidak ada yang diubah. Nyalakan ulang MySQL di server ini sekali, lalu jalankan promote terencana lagi`

## 10. Temuan Rendah AG-2 sampai AG-8

- **AG-2: dibangun.** `setReadOnly{on:false}` pada master mengambil
  `promoteMu`, lalu tanda buka-kunci (tanpa menunggu; dipegang sambungan lain
  menjadi P311), lalu flock berkas kunci, membaca ulang kunci (berdiri menjadi
  penolakan kunci yang ada), dan `OpenWrites` pada sesi tanda. Urutan kunci
  sama dengan `openUnderSign`. Tidak memutus jalan keluar: tanpa kunci dan
  tanda bebas ia membuka seperti sekarang (`TestE2EMasterWithPersistedReadOnly`
  tetap lulus). Tanda yang dipegang sambungan asing menyebut `unlock-master`,
  yang tidak memakai tanda.
- **AG-3: tetap risiko tersisa.** Perbaikannya (membatasi antrean
  `promoteMu`, atau penjaga tanpa `promoteMu`) menyentuh setiap pemegang
  `promoteMu`. Jawaban "sibuk" baru pada perintah promote mengubah perilaku
  panel di jalur gangguan, jadi bukan perbaikan kecil. Akibatnya di rencana
  ini: antrean bisa menunda penjaga karantina yang menulis target tanda
  (R3).
- **AG-4: dibangun (pertanyaan pemilik 2).** `listedVerdict` mendapat
  "master memuat transaksi sendiri". Bila tidak, replika dalam daftar yang
  bisa ditulis mempertahankan kunci (P312; dari `unlockPromote` P313), tidak
  dihitung replika. Penjaga tidak lagi membuka secara otomatis di keadaan itu
  (master tanpa transaksi sendiri, dan replika terdaftar yang bisa ditulis),
  tetapi teksnya menyebut jalan keluar untuk kedua kemungkinan.
- **AG-5: dibangun.** `Pair` membuang karakter kontrol dan bidi dari teks
  galat panel dan `resp.Status`, dan memotongnya, seperti `agentText` panel.
  Tidak ada jalan keluar yang terlibat.
- **AG-6: dibangun.** Bila `cliMySQLHost` gagal, `set-role master` dari
  `unassigned` menanyakan C5 dengan P314 di depannya; `--ya` tetap melewati.
  MySQL yang memang tidak menyala tetap tidak ditanyakan.
- **AG-7: dibangun.** Saat pin tidak terbaca, C2 diganti P315, yang tidak
  menyebut `set-role master` dan `unlock-master`.
- **AG-8: dibangun.** Peringatan pesan rusak dari panel dibatasi seperti
  peringatan sibuk (`busyWarnEvery`, `internal/agent/session.go:104-128`).

## 11. Risiko tersisa

- **R1.** Kandidat dengan agent lama (sebelum rencana ini) tetap terbuka
  terhadap AG-1 sampai diperbarui. Gerbang panel menahan pemakaian yang jujur;
  panel yang dibobol tidak memakai gerbang.
- **R2.** Tanda yang tidak berhasil diganti `nobody` saat kunci berakhir
  dibuka (hanya dicatat) tetap menyebut calon terakhir dengan nomornya. Bila
  master itu kemudian menjadi baca-saja tanpa kunci baru (dengan tangan),
  calon itu bisa naik sekali, hanya bila belum pernah memakai nomor itu; hari
  ini setiap replika bisa. `lock-master` root menulis `nobody`; bila gagal, ia
  mengatakannya (P317).
- **R3.** Karantina yang tidak bisa menulis targetnya selagi MySQL menyala
  (pengangkatan gagal, kunci pengangkatan dipegang terus, agent M berhenti
  tepat sesudah menulis pin, putaran tertunda antrean AG-3, atau
  `set-role quarantined` root dengan MySQL menyala): sampai penjaga menulis
  target, calon tanda kunci yang belum pernah membuka tulis bisa membuka tulis
  di samping master baru. Begitu MySQL M dinyalakan ulang, `init_file`
  menutupnya. Karantina dengan MySQL mati (kasus R3 revisi 1) tertutup oleh
  `init_file`, bila U-AG1-5 lulus.
- **R4.** Nomor terpakai di disk kandidat. Bila root menghapus direktori agent
  kandidat yang sudah tuntas (pasang ulang dari nol dengan data MySQL
  dipertahankan), lalu panel yang dibobol mengklaimnya sebagai replika master
  lama yang dikarantina normal di bawahnya dan MySQL-nya belum dinyalakan
  ulang sejak karantina, server itu bisa membuka tulis. Butuh tindakan root
  dan tiga keadaan sekaligus.
- **R5.** Pengangkatan sekejap (5.4): akun SUPER atau CONNECTION_ADMIN bisa
  menulis ke M selama beberapa milidetik, hanya di cabang yang langka.
- **R6.** AG-3 (bagian 10). AG-c18 (calon yang ditinggalkan lewat pembukaan
  yang disetujui, lalu M dikunci untuk server lain) kini tertutup.
- **R7.** Promote darurat membuka tulis bila master lama diam, tanpa membaca
  tanda. Promote darurat ke Y selagi promote terencana ke A setengah jalan
  (A sudah membuka tulis) dan M mati atau terputus, berakhir dengan dua
  master. Sudah ada sebelum rencana ini dan di luar AG-1; panel yang jujur
  menolak promote darurat selama catatan kunci berdiri.

## 12. Verifikasi

**Tugas pertama rencana: pengukuran pada mysqld 8.0.46 sungguhan, sebelum
kode apa pun.**

- **U-AG1-1:** `dbpanel_repl` membaca tandanya dengan `SHOW GRANTS FOR
  CURRENT_USER()`, juga dengan `ANSI_QUOTES` global dan
  `sql_quote_show_create=OFF`, sesudah sesinya diatur. Nama bertanda hubung
  sepanjang 60 karakter tampil dikutip. **Bila gagal:** rencana berhenti.
  Cadangannya (d), dan pemilik ditanya lagi sebelum apa pun dibangun.
- **U-AG1-2:** `dbpanel_repl` dan akun dump tidak bisa GRANT atau REVOKE
  tanda (galat 1044, 1045, 1227 atau 1410).
- **U-AG1-3:** GRANT dengan `sql_log_bin=0` tidak mengubah `gtid_executed`
  dan binary log. Ditolak dengan `super_read_only` ON; lolos dengan hanya
  `read_only` ON (akun admin) dan dengan pengangkatan.
- **U-AG1-4:** tanda bertahan melewati restart mysqld.
- **U-AG1-5:** `dbpanel_repl` membaca `@@global.init_file`, dan nilainya
  menyebut berkas kunci start sesudah MySQL dinyalakan dengan baris itu, dan
  tetap menyebutnya sesudah baris itu dilepas tanpa restart. **Bila gagal:**
  pemeriksaan `init_file`, P321 dan P323 dibuang; R3 kembali seperti revisi 1
  (celah sampai putaran penjaga sesudah MySQL menyala), dan pemilik diberi
  tahu.

**Unit (pelaksana palsu).**

- Tabel keputusan kandidat: tanda kunci saya (nomor baru, nomor terpakai),
  kunci lain, karantina saya, karantina lain, `nobody`, tidak ada, dua tanda,
  dua pembacaan berbeda, user lain, galat baca, `init_file` dengan dan tanpa
  kunci start. Masing-masing tanpa catatan, dengan catatan hidup, dan dengan
  catatan yang tidak hidup (`OldSource` lain, `Promoted` lebih baru, nomor
  lain).
- S1: catatan promote terhapus, nomor terpakai, tanda kunci yang sama,
  `OldSource` sama dengan pin: P319. Juga dengan tanda karantina saya: P304.
- S2: pin karantina tanpa target, tanda kunci A: penjaga menulis `nobody`
  pada putaran pertama; A tanpa catatan ditolak (P304); A dengan catatan hidup
  ditolak dengan P308 atau P264, dan teksnya menyebut jalan root; tanda
  karantina dan tidak ada tanda dibiarkan penjaga.
- S3: `finishPromote` yang gagal menghapus catatan sesudah `WritePromoted`;
  promote berikutnya tidak memakai pengecualian.
- S4: `lock-master` dengan kunci kandidat yang sudah berdiri (tanda dan
  bendera tidak disentuh), dan dengan kunci kandidat yang muncul di antara
  dua genggaman flock (tanda kandidat tetap, keluar 1).
- S5: `openNoChannel` dengan tanda kunci A atau `nobody` dan catatan darurat:
  P264 dengan P309 dan kalimat penutup baru.
- Nomor terpakai dicatat sebelum catatan promote; galat mencatatnya
  membatalkan sebelum tulis dibuka.
- `markPromote`: `sql_log_bin=0`, REVOKE semua, GRANT tiap host, periksa.
  Pengangkatan hanya dengan `super_read_only` ON.
- `lockForPromote`: P323 dengan `init_file` kunci start; tanpa berkas kunci
  dan tanpa `LockWrites` bila tanda gagal; tanda dan berkas kunci dalam satu
  genggaman flock; nomor baru tiap kunci.
- `openUnderSign` dan `unlock-master` menulis `nobody` hanya bila tidak ada
  kunci baru; galatnya tidak membatalkan pembukaan.
- Karantina di setiap tempat pemanggilan: target sama dengan calon kunci
  (tanpa tulis), berbeda (tanda karantina, dengan pengangkatan bila M
  terkunci), MySQL mati (target di pin, penjaga menulisnya sesudah agent
  restart).
- `settleRebuilt` dan `set-role` dari `quarantined` menghapus target; akhir
  bangun ulang menulis `nobody`.
- `checkResume` tidak mensyaratkan tanda.
- AG-2: urutan kunci, tanda dipegang (P311), kunci muncul di antara.
- AG-4: master tanpa transaksi sendiri dengan replika dalam daftar yang bisa
  ditulis, di penjaga (P312) dan `unlockPromote` (P313).
- AG-5 sampai AG-8.
- P304 sampai P319, P321, P323, dan P264 kata demi kata.
- Setiap pelaksana palsu promote yang ada berbalik ke "tanda kunci saya,
  nomor baru, tanpa kunci start" sebagai bawaan.

**mysqld sungguhan (rig yang ada, master M dan replika A dan B).** Kedua
varian ditolak; promote ke A tuntas tanpa pengangkatan. Karantina dengan
MySQL mati, lalu `init_file` menolak pembukaan pertama, dan penjaga menulis
target pada putaran pertama sesudah MySQL menyala. `lock-master` dan
`unlock-master` menulis `nobody`.

**Ujung ke ujung yang harus tetap lulus.** Seluruh `e2e_5b3b_test.go`
(termasuk `TestE2EOpenMasterLeavingCandidateWrites`,
`TestE2EContinuePromoteWithCandidateWrites`,
`TestE2ESilentContinuationStopsAndAsks`,
`TestE2ELockedCandidateWithoutChannelHasAnExit`,
`TestE2ECancelThenDiscardUnderRootApproval`,
`TestE2ERootQuarantinesOpenedCandidate*`, `TestE2EUnprovedOpeningFinishes`);
`TestE2EKeptPromoteLockThenUnlockLock`, `TestE2EMasterWithPersistedReadOnly`
dan `TestE2EUnlockOfferedOnOneZeroCandidate`; `TestE2EPromotePlanned`,
`TestE2EPromoteEmergency`; `e2e_oldmaster_test.go`, `e2e_held_test.go`,
`e2e_replica_test.go`, `e2e_gate_test.go`. Bila salah satunya memakai server
bekas karantina sebagai master yang dikunci tanpa MySQL dinyalakan ulang, ia
diubah untuk menyalakan ulang MySQL dulu, dan perubahan itu dicatat.

**Ujung ke ujung baru (`e2e_5b3c_test.go`).**

- Varian 1: kunci M untuk A lewat panel, lalu `mysql.promote` terencana
  langsung ke B. B menolak dengan P304, tidak ada yang berubah, promote ke A
  tuntas.
- Varian 2: promote ke A tuntas, M dikarantina, B (tidak di-repoint)
  menerima `mysql.promote` terencana langsung. B menolak dengan P304.
- S1: promote M ke A tuntas, M dikarantina; A diset `unassigned` dan diklaim
  lagi sebagai replika M; `mysql.promote` terencana dengan `OldSource` M ke A
  ditolak dengan P319.
- S2: M dikunci untuk A, root `set-role quarantined` di M; sesudah satu
  putaran penjaga, A ditolak dengan P304.
- S5: B ditahan tanpa kanal, M dikarantina dengan agent M dihentikan; B
  menolak dengan P264, halaman replika B menampilkan P134k, dan jalan root
  di B menuntaskan.
- Master dengan tanda dicabut (menggantikan agent lama): kandidat menolak
  dengan P305, panel membuka kunci master, dan **Ulangi dari tahap ini**
  tuntas.

**Tidak bisa dibuktikan di mesin ini:** biner agent lama yang asli, versi
MySQL lain, dan pengangkatan yang benar-benar disela tulisan akun SUPER.

## 13. Pertanyaan untuk pemilik

1. **Membaca `init_file` master lama, dengan harga satu restart MySQL.**
   Pemeriksaan ini menutup celah karantina-saat-MySQL-mati (R3 revisi 1) dan
   memperkuat S1, tanpa mengubah kunci start. Harganya: server yang pernah
   dikarantina lalu dipakai lagi sebagai master harus menyalakan ulang
   MySQL-nya sekali sebelum bisa dikunci untuk promote (P323). Saran:
   **ya**. Jalan itu jarang, teksnya menyebut langkahnya, dan restart itu
   sekali saja. Bila tidak: P321 dan P323 dibuang dan R3 revisi 1 kembali.
2. **AG-4 dibangun.** Saran: **ya**. Tanpanya dua master masih mungkin
   (jarang). Harganya: di keadaan langka itu master menunggu keputusan
   operator, bukan membuka sendiri, dengan jalan keluar yang disebut teksnya.

## 14. Yang diserahkan kepada pelaksana

- Nama fungsi pembantu, bentuk berkas nomor terpakai, dan cara target tanda
  disimpan bersama pin karantina.
- Cara `readListed` dan `quarantineNeeded` membawa server_uuid yang dibacanya.
- REVOKE per hak yang terbaca, atau `REVOKE IF EXISTS`, selama hasilnya
  diperiksa dengan pembacaan ulang.
- Cara menggabungkan tulis tanda dengan `WriteLockIfNone` di bawah satu flock,
  dan cara CLI mengambil `liftGate`.
- Cara mencocokkan `init_file` dengan nama berkas kunci start (nama berkas,
  bukan jalur lengkap).
- Batas waktu pernyataan hak (seperti `lock_wait_timeout` penjaga).
- Kalimat log agent (bahasa Inggris, seperti yang ada) untuk tanda yang gagal
  ditulis.
- Menjalankan `graphify update .` sesudah kode berubah.
