# Rencana 5b-3 bagian C: Tanda Kunci Promote di Master Lama (AG-1)

- Tanggal: 2026-12-10
- Status: rancangan **revisi 1**, belum ditinjau. Belum ada kode yang ditulis.
- Asal: temuan AG-1 (Tinggi) dan AG-2 sampai AG-8 (Rendah) audit keamanan
  5b-3 area agent; rancangan baca-saja AG-1, yang mekanisme (e)-nya dipilih
  pemilik; keputusan pemilik untuk membangun perbaikan ini sekarang, sebagai
  rancangan dan rencana kecil sendiri, sebelum rilis.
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
2. Perbaikannya: server utama lama mencatat sendiri, di database-nya, server mana yang boleh menggantikannya. Server lain menolak naik. Panel tidak bisa memalsukan catatan itu.
3. Untuk operator di hari biasa tidak ada tombol, kata sandi, atau langkah baru. Promote terencana dan darurat berjalan seperti sekarang.
4. Saat pembaruan: perbarui panel, lalu agent di semua server database, sebelum promote terencana pertama. Panel sudah menolak memulai promote terencana selama versi agent berbeda, dan menunjuk tombol "Pasang ulang agent".
5. Promote terencana yang masih setengah jalan sebaiknya diselesaikan sebelum memperbarui. Bila tidak, promote itu ditolak sekali dan bisa diulang sesudah pembaruan; tidak ada yang rusak.
6. Risiko yang tersisa: satu celah sempit sesudah server lama dikarantina selagi database-nya mati (beberapa detik sesudah database-nya menyala lagi); server yang agent-nya belum diperbarui tetap terbuka; dan sekejap (milidetik) saat karantina yang langka, akun database berhak sangat tinggi bisa menulis ke server lama.
7. Enam dari tujuh temuan kecil lain ikut diperbaiki. Satu (antrean perintah yang bisa menunda penjaga) tetap tercatat sebagai risiko.
8. Ada dua pertanyaan untuk pemilik di bagian 13; isi dokumen ditulis untuk jawaban yang disarankan.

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
membuat dua server menerima tulisan sebagai master. Yang belum tercapai
didaftar terang di bagian 11.

**Tujuan**

1. Kandidat membuka tulis di samping master lama yang terkunci hanya bila
   master lama itu dikunci untuk dirinya, atau dikarantina di bawah dirinya.
   Kedua varian AG-1 ditolak agent kandidat.
2. Tidak ada promote yang sah, terencana atau darurat, di tahap mana pun, yang
   menjadi tidak bisa dituntaskan karena perubahan ini.
3. AG-2 sampai AG-8 diselesaikan: dibangun atau dinamai sebagai risiko
   tersisa, masing-masing dengan alasan (bagian 10).

**Bukan-tujuan**

- Perubahan proto atau panel. Yang berubah di sisi panel hanya README.
- Penutup penuh celah karantina-saat-MySQL-mati (bagian 6, R3): diusulkan,
  tidak dibangun.
- AG-3 (antrean pada `promoteMu`): tetap risiko tersisa.
- Membersihkan tanda yang ikut tersalin clone (R4).
- Promote darurat: tidak membaca master lama yang mati, jadi tidak berubah.

**Anti-tujuan** (kalau ini terjadi, rencana gagal walau test lulus)

- Dua master menerima tulisan.
- Data hilang atau bercabang.
- Master tertinggal baca-saja tanpa tombol yang bekerja dan tanpa perintah
  root yang disebut.
- Promote setengah jalan yang tidak bisa dituntaskan.
- Teks operator yang salah di keadaan yang bisa dicapai.

## 3. Fakta yang menentukan

- `dbpanel_repl` hanya memegang `REPLICATION SLAVE, BACKUP_ADMIN`
  (`A/users.go:37`). Tanpa hak apa pun ia bisa membaca variabel global,
  `IS_USED_LOCK()` dan `SHOW GRANTS FOR CURRENT_USER()` (aturan MySQL
  terdokumentasi; diukur U-AG1-1). Ia tidak punya PROCESS dan tidak bisa
  membaca tabel.
- Panel tahu sandi `dbpanel_repl` (`PromoteParams.ReplPassword`,
  `OldSource`). Jadi semua yang bisa dibuat sesi tanpa hak (kunci bernama,
  sesi, registrasi replika) bisa dipalsukan panel. Yang tidak: hak akun,
  variabel global, data yang ditulis agent.
- Panel tidak bisa menambah atau menghapus baris `dbpanel_repl` di master atau
  server karantina: `createReplUser` hanya untuk `dbpanel_repl@%` dan menolak
  bila baris user itu sudah ada di host mana pun; `dropUser` di sana hanya
  untuk akun dump (`A/pins.go:1032-1060`, `A/users.go:300-312`). Akun yang
  dipakai kandidat untuk membaca hak itu tetap.
- Agent sudah menulis akun di luar binary log dengan baca-saja diangkat
  sebentar (`createAccount` `A/users.go:313-327`, `liftReadOnly`
  `A/dump.go:568`).
- Karantina tidak mengubah akun (`A/quarantine.go:84-171`,
  `selfQuarantine` `A/promote_lock.go:1365-1397`). Karantina saat MySQL mati
  menghapus berkas kunci, menulis pin dan kunci start, dan hanya mencatat di
  memori (`quarantinePending`) bahwa baca-saja menyusul (`:156-170`).
- Kunci start (`A/startlock.go:24-29`) membuat MySQL server karantina
  menyala baca-saja sebelum klien mana pun bersalaman. Tidak ada apa pun di
  jalur itu yang dibaca kandidat.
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
  `web/templates/job_detail.html:134-151`).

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

## 5. Mekanisme yang diputuskan

### 5.1 Tanda

Tanda adalah `GRANT SELECT ON \`dbpanel-promote-for-<x>\`.* TO
dbpanel_repl@<setiap host>`. Skema itu tidak pernah dibuat. Pernyataannya
dijalankan dengan `sql_log_bin = 0`, jadi tidak ada GTID dan replika tidak
menerimanya. `<x>` adalah:

- server_uuid kandidat, 32 heksadesimal kecil tanpa tanda hubung: selama
  kunci untuk kandidat itu berdiri;
- server_uuid master baru: sejak M dikarantina di bawahnya;
- `nobody`: sejak kunci berakhir dengan dibuka, atau sejak root memasang
  `lock-master`.

Nama itu tidak memuat `_` atau `%`, jadi bukan pola. Tanda yang tidak ada sama
sekali berarti master dengan agent lama, atau master yang belum pernah dikunci
sejak diperbarui.

**Perbedaan dari rancangan baca-saja.** Sesudah karantina, tanda menyebut
master baru, tidak lagi "quarantined". Alasannya: master baru yang dipromote
darurat, lalu terkunci lagi tanpa kanal replikasi, menuntaskan promote-nya
lewat `openNoChannel` dengan bukti (i) atas master lama
(`A/promote.go:391-423`, `:741-757`). Bila tanda karantina berbunyi "tidak
seorang pun", bukti itu ditolak dan promote setengah jalan itu tidak bisa
dituntaskan. Menyebut master baru aman: server itu sudah bisa ditulis saat
dikarantina di bawahnya (`newMasterRefusal`, `A/quarantine.go:177-188`). Ini
juga menghapus aturan "simpan atau ganti" per tempat pemanggilan.

### 5.2 Per fungsi (agent)

1. **Berkas baru `A/promote_marker.go`.**
   - `markPromoteFor(target)`: satu sesi admin, `sql_log_bin = 0`. Pengangkatan
     lewat `liftGate` hanya bila `super_read_only` ON (akun admin boleh GRANT
     di bawah `read_only` saja; diukur U-AG1-3). Untuk setiap baris
     `accountHosts(dbpanel_repl)`: REVOKE setiap hak `dbpanel-promote-for-*`,
     lalu GRANT untuk target. Sesudahnya dibaca ulang. Harus tepat satu tanda
     yang sama dengan target di setiap baris; bila tidak, galat.
   - `parseMarkers`: hanya membaca bagian `ON \`dbpanel-promote-for-…\`.*`
     dari keluaran `SHOW GRANTS` (sesi diatur `sql_quote_show_create=ON`,
     `sql_mode=''`).
2. **`A/peer.go`.** Pembacaan bertanda (`readPeerMarked`,
   `readPeerSignMarked`): pada satu sambungan, tanda buka-kunci (bila
   diminta), lalu tanda kunci (a), bendera dan set GTID (b), tanda kunci lagi
   (c). `PeerState` mendapat tanda (a) dan (c), user `CURRENT_USER()`, dan
   galat bacanya.
3. **`A/promote.go`, keputusan tanda.** `markerVerdict` memberi: *saya*,
   *lain* (uuid lain atau `nobody`), *tidak ada*, atau *tak terbaca*. Tak
   terbaca berarti salah satu dari: user bukan `dbpanel_repl`, pembacaan
   gagal, (a) dan (c) berbeda, atau lebih dari satu tanda. server_uuid
   kandidat sendiri dibaca sekali per jalan.
   - **Pembukaan pertama** (`lockedVerdict` terencana, `verifyOldSource`
     terencana, `recheckOldSource`): wajib *saya*. *Lain* menjadi P304,
     *tidak ada* menjadi P305, *tak terbaca* menjadi P307. Di
     `recheckOldSource`, di bawah tanda buka-tulis, *lain* atau berubah
     menjadi P306, lalu `restore` seperti sekarang.
   - **Cabang "master sebenarnya"** (`lockedVerdict` terencana dengan
     transaksi sendiri, lalu `ownWritesRecheck`): *lain* menjadi P308.
     *Tidak ada* hanya boleh bila catatan promote server ini menyebut master
     lama itu; tanpa catatan menjadi P305.
   - **`openNoChannel`** (`oldMasterProof` dengan `checkMarker`): *lain*
     menjadi P264 dengan keadaan P309; *tidak ada* boleh (catatan selalu ada
     di jalur ini).
   - **Tidak berubah:** `checkResume` dan aturan 1a untuk server yang sudah
     bisa ditulis, P158, semua jalur darurat.
4. **`A/promote_lock.go`.**
   - `lockForPromote`/`takeLock`: sesudah semua penolakan, tanda untuk
     `cst.ServerUUID` ditulis **dalam satu genggaman flock berkas kunci yang
     sama dengan penulisan berkas kunci, tepat sebelumnya**, lalu
     `LockWrites`. Galat tanda menjadi penolakan P310, sebelum berkas kunci
     ditulis, jadi kontrak "bad_params berarti belum dikunci"
     (`A/promote_lock.go:287-299`) tetap benar. Dengan flock bersama,
     `lock-master` root yang menyela tidak pernah meninggalkan tanda kandidat
     yang ditolak di bawah kunci root.
   - `openUnderSign` (penjaga dan `unlockPromote`): sesudah `OpenWrites` dan
     berkas kunci terhapus, selagi tanda buka-kunci masih dipegang, tanda
     ditulis `nobody`. M sudah bisa ditulis, jadi tanpa pengangkatan. Galatnya
     hanya dicatat di log agent; pembukaan tetap berhasil.
   - `selfQuarantine(newSource, addr, newUUID)`: bila M bisa ditulis, tanda
     untuk `newUUID` ditulis lebih dulu, lalu `persistReadOnly`. Bila M
     terkunci (kunci untuk server lain masih berdiri), tanda ditulis dengan
     pengangkatan sesudah `persistReadOnly`. Galat tidak pernah membatalkan
     karantina: baca-saja didahulukan, dan catatan "tanda terutang" (5.3)
     ditulis. Semua pemanggil membawa uuid dari pembacaan mereka sendiri:
     `guardPromotedStep` (kandidat, tanda sudah sama, tanpa tulis), replika
     dalam daftar yang bisa ditulis (`:1123-1130`), dan kedua tempat
     `quarantineNeeded` (`:796-803`, `:1248-1252`).
5. **`A/quarantine.go`.** MySQL menyala: `selfQuarantine` dengan uuid dari
   `st` (pembacaan master baru oleh karantina itu sendiri). MySQL mati: tidak
   ada tulis; catatan terutang ditulis dengan uuid itu. `requarantine` dengan
   MySQL menyala melunasi catatan terutang bila ada.
6. **`internal/agent/cli.go`.** `lock-master` menulis `nobody` sebelum
   `LockWrites` (M masih bisa ditulis); galat menjadi peringatan P317, kunci
   tetap dipasang. `unlock-master` pada master menulis `nobody` sesudah
   `OpenWrites`; galat menjadi peringatan P316, hasil perintah tidak berubah.
7. **Tidak berubah:** proto, panel (selain README), `unlockPromote` di luar
   `openUnderSign`, aturan pembukaan penjaga, `checkResume`.

### 5.3 Celah sesudah karantina yang tidak bisa menulis tanda (R3 rancangan baca-saja)

Catatan terutang adalah berkas kecil di direktori agent, ditulis seperti
berkas pin. Isinya uuid master baru. Berkas, bukan memori, karena
`quarantinePending` hilang saat agent restart. Penjaga server karantina,
pada setiap putaran dengan MySQL menjawab dan kunci pengangkatan bebas,
menulis tanda itu lewat pengangkatan, memeriksanya, lalu menghapus catatan.

**Yang menghentikan calon kunci di celah itu: tidak ada.** Dibaca dari kode:
sesudah MySQL M menyala lewat kunci start, kedua bendera ON, tanda buka-kunci
bebas, tanda masih menyebut A, dan A lengkap terhadap M (M tidak menerima
tulisan sejak dikunci). Pin sumber A masih M bila A belum di-repoint. Panel
yang dibobol mengirim promote terencana ke A, dan A membuka tulis di samping
master baru X. Celah itu berlangsung dari MySQL M menyala sampai putaran
penjaga pertama yang melunasi tanda: biasanya di bawah 5 detik. Lebih lama
bila agent M tidak berjalan, atau bila putaran tertunda oleh antrean pada
`promoteMu` (AG-3).

**Penutup terkecil yang dibangun:** tanda menjadi `nobody` setiap kali kunci
berakhir dengan dibuka (5.2 butir 4 dan 6). Dengan itu tanda menyebut calon
kunci hanya selagi kunci itu berdiri. Celah tersisa hanya bila **kunci untuk A
masih berdiri** saat M dikarantina di bawah server lain, **dan** MySQL M mati
atau pengangkatannya gagal. Contohnya MySQL M mati di tengah jendela kunci,
promote darurat ke X, lalu karantina dengan MySQL mati. Tanpa penutup ini,
setiap kunci lama, juga dari bulan lalu, meninggalkan calon yang bisa naik.

**Penutup penuh, tidak dibangun (pertanyaan pemilik 1):** baris tanda di
berkas kunci start, sehingga MySQL menulis tanda sebelum klien pertama.
Harganya: berkas kunci start tidak lagi tetap (pemeriksaan
`startLockIntact`, `A/startlock_guard.go:131-139`, ikut berubah), dan
belum terukur apakah GRANT di `init_file` dengan `super_read_only` berjalan,
atau apakah galatnya menahan MySQL menyala.

### 5.4 Pengangkatan sekejap (keputusan 3)

Pengangkatan `super_read_only` (dengan `read_only` tetap ON) dipertahankan di
tiga cabang: karantina di bawah server selain calon kunci yang masih berdiri,
pelunasan tanda terutang, dan `lockForPromote` pada master yang
`super_read_only`-nya ON tanpa kunci. Yang terbuka selama beberapa milidetik
itu: akun dengan SUPER atau CONNECTION_ADMIN (termasuk root dan akun admin
agent) bisa menulis ke M. Di karantina, tulisan seperti itu menjadi transaksi
M yang tidak ada di master baru, jadi data bercabang di server yang sedang
disingkirkan. Aplikasi biasa tidak terkena (`read_only` tetap ON).
Pengangkatan lewat `liftGate`, sama dengan bangun ulang, dan penjaga karantina
menganggap kunci pengangkatan yang dipegang sebagai sah.

## 6. Alur yang ada, ditelusuri

"Tanda" berarti tanda di M. Semua alur dibaca di kode; yang ditandai *baru*
berubah oleh rencana ini.

| # | Alur | Tanda | Hasil |
|---|---|---|---|
| 1 | Promote terencana normal ke A | A sejak kunci | Lolos di ketiga pembacaan; penjaga mengkarantina M di bawah A, tanda tetap A |
| 2 | **Ulangi dari tahap ini** sebelum titik tak kembali, sesudah restart agent M, MySQL M atau panel | A (tersimpan di `mysql.db`) | Lolos seperti sekarang |
| 3 | Sesudah titik tak kembali: kandidat bisa ditulis | tidak dibaca | `checkResume`, aturan 1a, P158 tidak berubah |
| 4 | Kandidat dikunci lagi dengan transaksi sendiri (`openOwnWrites`, `TestE2EContinuePromoteWithCandidateWrites`), atau tanpa kanal (`openNoChannel`, `TestE2ELockedCandidateWithoutChannelHasAnExit`) | A (dikunci untuknya atau dikarantina di bawahnya) | Lolos |
| 5 | Promote darurat ke B, lalu B dikunci lagi tanpa kanal, M kembali dan dikarantina di bawah B | B (*baru*: bukan "quarantined") | `openNoChannel` B lolos; dengan rancangan baca-saja ia terdampar |
| 6 | **Batalkan promote**, **Buka kunci promote**, **Buka master**, pembukaan penjaga di tenggat | `nobody` sesudah dibuka (*baru*) | Pembukaan tidak berubah; galat tanda hanya dicatat |
| 7 | **Teruskan promote** | A | Cabang "master sebenarnya" lolos |
| 8 | Promote darurat, master mati | tidak dibaca | Tidak berubah; master yang menjawab tetap ditolak |
| 9 | Penjaga: replika dalam daftar X bisa ditulis dengan transaksi M | X, lewat pengangkatan (*baru*) | Karantina seperti sekarang |
| 10 | Karantina oleh panel, M bisa ditulis | master baru, sebelum baca-saja | Tanpa pengangkatan |
| 11 | Karantina oleh panel, MySQL M mati | terutang | Bagian 5.3 |
| 12 | Karantina lalu bangun ulang | tetap (dump tidak menyentuh `mysql.db`; clone menyalin milik donor, R4) | `settleRebuilt`, `databasesNotCopied` tidak berubah |
| 13 | Replika offline lalu repoint, `set-source`, Resync | tidak dibaca | Tidak berubah |
| 14 | Kandidat yang ditahan: **Start replika** dengan bukti (`A/hold_release.go`) | tidak dibaca | Tidak berubah |
| 15 | `lock-master`, `unlock-master` oleh root | `nobody` (*baru*) | Perintah tidak berubah selain satu baris peringatan bila tanda gagal |
| 16 | **Buka kunci master**, **Perbaiki pengaturan tersimpan** | tidak disentuh | Di bawah `promoteMu` dan tanda buka-kunci (AG-2) |
| 17 | Varian 1 dan 2 AG-1, dan varian AG-c18 (calon yang ditinggalkan, lalu M dikunci untuk yang lain) | A atau `nobody` | Ditolak (P304) |

Jalur penuntasan mendapat satu penolakan baru (*lain*). Panel yang jujur tidak
mencapainya. Sesudah titik tak kembali panel tidak menawarkan pembukaan
kunci, dan kunci kedua ditolak selagi kunci pertama berdiri. Karantina
menyebut master baru, yaitu justru server yang menuntaskan (baris 5).

## 7. Perubahan model kunci

Kunci promote adalah kedua bendera baca-saja master lama ditambah bukti
kandidat sendiri, dan mulai rencana ini juga satu tanda yang mengikat kunci
itu pada satu server. Agent master menulis tanda itu di MySQL-nya sendiri, di
luar binary log. Bentuknya hak SELECT untuk `dbpanel_repl` atas skema
`dbpanel-promote-for-<server_uuid>` yang tidak pernah dibuat. Hanya akun yang
boleh memberi hak yang bisa menulisnya, jadi panel tidak bisa, dan setiap
kandidat bisa membacanya dengan akun replikasinya. Tanda menyebut kandidat
sejak kunci dipasang (ditulis sebelum bendera), menyebut master baru sejak
master lama dikarantina, dan menyebut tidak satu server pun sejak kunci
berakhir dengan dibuka atau dipasang root. Kandidat membuka tulis di samping
master lama yang terkunci hanya bila tanda menyebut dirinya, dibaca sebelum
dan sesudah bendera di bawah tanda buka-tulisnya. Server yang memegang catatan
promote dari master lama itu boleh menuntaskan di samping master lama tanpa
tanda sama sekali (agent lama), tetapi tidak di samping tanda yang menyebut
server lain. "Satu promote per topologi" kini ditegakkan agent, tidak hanya
panel.

## 8. Kegagalan baru, dan yang dilihat operator

- **Tanda gagal ditulis saat mengunci.** Penolakan P310 sebelum berkas kunci
  ditulis. Panel menganggap master tidak pernah dikunci, dan itu benar.
  Pekerjaan gagal di langkah kunci; jalan keluarnya **Ulangi dari tahap
  ini**.
- **Tanda menyebut server lain, tidak ada, atau tak terbaca, saat pembukaan
  pertama.** Agent kandidat menolak tanpa mengubah apa pun (P304, P305,
  P307). Panel lalu membuka kunci master sendiri (`promoteUndo`). Pekerjaan
  gagal dengan kalimat agent di log. Halaman pekerjaan menawarkan **Ulangi dari
  tahap ini**, dan **Buka kunci promote** bila pembukaan otomatis gagal.
- **Tanda berubah di pembacaan terakhir.** P306, lalu `restore` yang ada
  (replikasi jalan lagi, atau ditahan dengan teksnya sendiri). Bila kandidat
  ditahan, panel menulis P186 yang ada dan menunjuk halaman replikanya.
- **Tanda gagal ditulis saat karantina atau pembukaan.** Tidak terlihat
  operator: karantina dan pembukaan tetap berhasil. Log agent mencatatnya;
  karantina meninggalkan catatan terutang (5.3).
- **Restart, jam, tenggat:** tidak ada yang baru. Tanda tersimpan di
  `mysql.db` dan tidak bergantung pada jam.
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
- Promote yang sudah memegang catatan menuntaskan di samping master tanpa
  tanda, jadi pembaruan di tengah promote tidak membuatnya terdampar.
- Tempat panel mengatakannya: README, bagian "Pembaruan" (P318). Tidak perlu
  pemeriksaan baru di panel: baris "Versi agent" sudah menahan setiap promote
  terencana sampai semua agent diperbarui.

## 9. Teks baru dan teks yang berubah

Semua dari agent kecuali P318. Panel menampilkannya dengan label "Pesan dari
agent <server> (bukan dari panel): ". `%s` untuk tanda dibaca sebagai "server
lain (server_uuid <uuid>)", "tidak satu server pun", atau "server ini".

- **P304**, kandidat, pembukaan pertama, tanda *lain*, pemeriksaan awal.
  Dicapai oleh kedua varian AG-1, oleh promote yang menyela `lock-master`
  root, dan oleh master yang dikarantina di bawah server lain:
  `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain, dikarantina di bawah server lain, atau dikunci di servernya sendiri. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: server lain mungkin sudah menjadi master. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`
- **P305**, kandidat, pembukaan pertama (dan cabang "master sebenarnya" tanpa
  catatan), tanda *tidak ada*:
  `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote: agent di master itu versi lama, atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`
- **P306**, kandidat, pembacaan terakhir di bawah tanda buka-tulis, lalu
  kalimat `restore` yang ada:
  `tanda kunci promote di master lama %s tidak lagi menunjuk server ini saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`
- **P307**, kandidat, tanda tak terbaca. Pemeriksaan awal:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini`.
  Pembacaan terakhir, lalu kalimat `restore`:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`.
  Sebab di dalam kurung: galat baca, `dibaca dengan akun %s, bukan dbpanel_repl`,
  `dua pembacaan berbeda`, atau `lebih dari satu tanda`.
- **P308**, kandidat dengan transaksi sendiri, tanda *lain*:
  `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan master lama itu dikunci atau dikarantina untuk server lain (tanda kuncinya menunjuk %s): kedua server bisa berisi tulisan yang berbeda. Promote ditolak dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan; hubungi administrator MySQL untuk mencocokkan data kedua server`
- **P309**, keadaan baru di P264 (`openNoChannel`):
  `dikunci atau dikarantina untuk server lain (tanda kuncinya menunjuk %s)`.
  P264 utuh menjadi: `server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu dikunci atau dikarantina untuk server lain (tanda kuncinya menunjuk %s); promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel`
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
  `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); selama kunci ini berdiri, server yang terakhir disebut tanda itu masih bisa membuka tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan.`
- **P318**, README, bagian "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan tanda kunci promote.** Master yang dikunci untuk promote terencana kini mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya, dan kandidat menolak naik bila catatan itu menyebut server lain atau tidak ada. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote terencana sampai itu selesai. Selesaikan promote terencana yang masih berjalan sebelum memperbarui. Promote yang kuncinya dipasang sebelum agent master diperbarui ditolak kandidat sekali, dengan kalimat yang menyebut langkahnya: panel membuka kunci itu (atau tekan Buka kunci promote bila ditawarkan), lalu Ulangi dari tahap ini.`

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
  ini: antrean bisa menunda pelunasan tanda terutang (5.3).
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
- **R2.** Tanda yang tidak berhasil dikosongkan saat kunci berakhir (hanya
  dicatat) tetap menyebut calon terakhir. Bila master itu kemudian menjadi
  baca-saja tanpa kunci baru (dengan tangan), satu server itu bisa naik; hari
  ini setiap replika bisa. Master yang belum pernah dikunci sejak diperbarui
  tidak punya tanda, jadi server yang memegang catatan promote lama darinya
  bisa menuntaskan di sampingnya bila master itu dibuat baca-saja dengan
  tangan. `lock-master` root menulis `nobody`; bila gagal, ia mengatakannya
  (P317).
- **R3.** Karantina di bawah server X selagi kunci untuk A masih berdiri,
  dengan MySQL mati atau pengangkatan gagal: dari MySQL menyala sampai putaran
  penjaga pertama yang melunasi, A bisa membuka tulis di samping X (5.3).
  Penutup penuhnya diusulkan, tidak dibangun.
- **R4.** Clone menyalin tanda donor ke target. Akibatnya sama dengan R2:
  hanya satu server yang disebut, bukan setiap replika.
- **R5.** Pengangkatan sekejap (5.4): akun SUPER atau CONNECTION_ADMIN bisa
  menulis ke M selama beberapa milidetik.
- **R6.** AG-3 (bagian 10). AG-c18 (calon yang ditinggalkan lewat pembukaan
  yang disetujui, lalu M dikunci untuk server lain) kini tertutup.

## 12. Verifikasi

**Tugas pertama rencana: pengukuran pada mysqld 8.0.46 sungguhan, sebelum
kode apa pun.**

- **U-AG1-1:** `dbpanel_repl` membaca tandanya dengan `SHOW GRANTS FOR
  CURRENT_USER()`, juga dengan `ANSI_QUOTES` global dan
  `sql_quote_show_create=OFF`, sesudah sesinya diatur. Nama bertanda hubung
  tampil dikutip. **Bila gagal:** rencana berhenti. Cadangannya (d), dan
  pemilik ditanya lagi sebelum apa pun dibangun.
- **U-AG1-2:** `dbpanel_repl` dan akun dump tidak bisa GRANT atau REVOKE
  tanda (galat 1044, 1045, 1227 atau 1410).
- **U-AG1-3:** GRANT dengan `sql_log_bin=0` tidak mengubah `gtid_executed`
  dan binary log. Ditolak dengan `super_read_only` ON; lolos dengan hanya
  `read_only` ON (akun admin) dan dengan pengangkatan.
- **U-AG1-4:** tanda bertahan melewati restart mysqld.

**Unit (pelaksana palsu).**

- Tabel `markerVerdict`: saya, tidak ada, lain, `nobody`, dua tanda, dua
  pembacaan berbeda, user lain, galat baca. Masing-masing untuk pembukaan
  pertama dan penuntasan, dengan dan tanpa catatan.
- Kedua varian AG-1 ditolak di pemeriksaan awal dan di pembacaan terakhir.
- Tanda berubah di antara (a) dan (c): `restore` berjalan.
- `ownWritesRecheck` dan `openNoChannel` dengan *lain*, dan dengan *tidak
  ada* plus catatan. Baris 5 bagian 6.
- `checkResume` tidak membaca tanda.
- Urutan `markPromoteFor`: `sql_log_bin=0`, REVOKE semua, GRANT tiap host,
  periksa. Pengangkatan hanya dengan `super_read_only` ON.
- `lockForPromote` tanpa berkas kunci dan tanpa `LockWrites` bila tanda
  gagal. Tanda dan berkas kunci dalam satu genggaman flock, dengan
  `lock-master` palsu yang menyela.
- `openUnderSign` menulis `nobody` sesudah membuka; galatnya tidak
  membatalkan pembukaan.
- `selfQuarantine` di setiap tempat pemanggilan, dengan M bisa ditulis dan M
  terkunci. Karantina dengan MySQL mati menulis catatan terutang. Penjaga
  melunasinya, juga sesudah agent restart.
- AG-2: urutan kunci, tanda dipegang (P311), kunci muncul di antara.
- AG-4: master tanpa transaksi sendiri dengan replika dalam daftar yang bisa
  ditulis, di penjaga (P312) dan `unlockPromote` (P313).
- AG-5 sampai AG-8.
- P304 sampai P317 kata demi kata.
- Setiap pelaksana palsu promote yang ada berbalik ke "tanda menyebut saya"
  sebagai bawaan.

**mysqld sungguhan (rig yang ada, master M dan replika A dan B).** Kedua
varian ditolak; promote ke A tuntas. Karantina dengan MySQL mati, lalu
pelunasan pada putaran pertama sesudah MySQL menyala. `lock-master` dan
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
`e2e_replica_test.go`, `e2e_gate_test.go`.

**Ujung ke ujung baru (`e2e_5b3c_test.go`).**

- Varian 1: kunci M untuk A lewat panel, lalu `mysql.promote` terencana
  langsung ke B. B menolak dengan P304, tidak ada yang berubah, promote ke A
  tuntas.
- Varian 2: promote ke A tuntas, M dikarantina, B (tidak di-repoint)
  menerima `mysql.promote` terencana langsung. B menolak dengan P304.
- Master dengan tanda dicabut (menggantikan agent lama): kandidat menolak
  dengan P305, panel membuka kunci master, dan **Ulangi dari tahap ini**
  tuntas.

**Tidak bisa dibuktikan di mesin ini:** biner agent lama yang asli, versi
MySQL lain, dan pengangkatan yang benar-benar disela tulisan akun SUPER.

## 13. Pertanyaan untuk pemilik

1. **Penutup penuh R3 sekarang atau nanti.** Saran: **nanti**. Celah sisanya
   butuh tiga hal sekaligus: kunci yang masih berdiri, MySQL mati saat
   karantina, dan panel yang dibobol tepat di detik itu. Penutup penuhnya
   menyentuh kunci start dan belum terukur; bila salah, ia bisa membuat MySQL
   server lama tidak mau menyala.
2. **AG-4 dibangun.** Saran: **ya**. Tanpanya dua master masih mungkin
   (jarang). Harganya: di keadaan langka itu master menunggu keputusan
   operator, bukan membuka sendiri, dengan jalan keluar yang disebut teksnya.

## 14. Yang diserahkan kepada pelaksana

- Nama fungsi pembantu, bentuk berkas catatan terutang, dan cara `readListed`
  dan `quarantineNeeded` membawa server_uuid yang dibacanya.
- REVOKE per hak yang terbaca, atau `REVOKE IF EXISTS`, selama hasilnya
  diperiksa dengan pembacaan ulang.
- Cara menggabungkan tulis tanda dengan `WriteLockIfNone` di bawah satu flock.
- Batas waktu pernyataan hak (seperti `lock_wait_timeout` penjaga).
- Kalimat log agent (bahasa Inggris, seperti yang ada) untuk tanda yang gagal
  dikosongkan atau terutang.
- Menjalankan `graphify update .` sesudah kode berubah.
