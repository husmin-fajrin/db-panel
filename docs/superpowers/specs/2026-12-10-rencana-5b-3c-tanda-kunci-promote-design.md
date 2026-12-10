# Rencana 5b-3 bagian C: Tanda Kunci Promote di Master Lama (AG-1)

- Tanggal: 2026-12-10
- Status: rancangan **revisi 4**, belum ditinjau. Belum ada kode yang ditulis.
- Asal: temuan AG-1 (Tinggi) dan AG-2 sampai AG-8 (Rendah) audit keamanan
  5b-3 area agent; rancangan baca-saja AG-1, yang mekanisme (e)-nya dipilih
  pemilik; keputusan pemilik untuk membangun perbaikan ini sekarang, sebelum
  rilis.
- Revisi 2 menutup lima urutan (S1 sampai S5) yang di revisi 1 masih berakhir
  dengan dua master atau promote terdampar. Revisi 3 menyederhanakan aturannya
  (tanpa bentuk tanda karantina), memilih aturan menurut keadaan server,
  bukan tempat pemanggilan, menolak setiap pembacaan yang gagal, dan mengganti
  syarat restart MySQL dengan pembacaan waktu nyala MySQL (bagian 5.0).
  Revisi 4 menambah penggantian nomor untuk kandidat yang terbukti belum
  pernah membuka tulis (5.2), dan membuat karantina dari panel
  mempertahankan tanda kunci dengan syarat yang sama dengan penjaga (5.3).
- Dibangun di atas: cabang kerja pada kepala `e9f2ab4`. Kode agent tidak
  berubah sejak kepala yang diaudit (`806e16c`), jadi nomor baris audit dan
  rancangan baca-saja masih berlaku. Menambah, tidak mengganti, spek 5b-3 dan
  tambahannya (`2026-11-27-…`, `2026-12-06-…`). Satu kalimat model kunci
  berubah (bagian 7).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`. Semua "hari ini" dibaca penulis dari kode;
  tidak ada test atau mysqld yang dijalankan.

## Yang perlu diketahui pemilik sebelum menyetujui

1. Masalahnya: panel yang dibobol bisa membuat dua server sekaligus menjadi server utama yang menerima tulisan. Data lalu bercabang dan tidak ada pemeriksaan yang menangkapnya.
2. Perbaikannya: server utama lama mencatat sendiri, di database-nya, server mana yang boleh menggantikannya, untuk satu kunci saja. Server lain, atau server yang sama untuk kunci yang sudah lewat, menolak naik. Panel tidak bisa memalsukan catatan itu.
3. Untuk operator di hari biasa tidak ada tombol, kata sandi, restart, atau langkah baru. Promote terencana dan darurat berjalan seperti sekarang.
4. Saat pembaruan: perbarui panel, lalu agent di semua server database, sebelum promote terencana pertama. Panel sudah menahan promote terencana selama versi agent berbeda.
5. Promote terencana yang masih setengah jalan sebaiknya diselesaikan sebelum memperbarui. Bila tidak, promote itu ditolak sekali dan bisa diulang sesudah pembaruan.
6. Dua jenis promote setengah jalan tidak lagi dituntaskan agent, tetapi lewat perintah root yang sudah tertulis di halaman replika: promote darurat yang lalu dikunci lagi, dan promote terencana yang server barunya dikunci lagi sesudah server lamanya dikarantina dengan tangan, selagi database-nya mati, atau tanpa server baru terbaca bisa ditulis. Promote terencana yang biasa, juga bila server barunya dikunci lagi, tetap dituntaskan agent. Keduanya sudah jarang hari ini: butuh pembatalan atau kunci ulang di tengah promote.
7. Risiko yang tersisa: beberapa detik bila karantina tidak bisa menulis catatannya; server yang agent-nya belum diperbarui; direktori agent yang dipulihkan dari cadangan lama; pengangkatan baca-saja sekejap di karantina yang langka; dan promote darurat yang memang tidak membaca server lama.
8. Pekerjaan dibagi dua rencana: bagian 1 tanda kunci (AG-1), bagian 2 enam temuan kecil lain. Satu temuan kecil (antrean perintah yang bisa menunda penjaga) tetap tercatat sebagai risiko.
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
  lengkap, keduanya membuka tulis.
- **Varian 2.** Sesudah promote yang sah ke A, M dikarantina (baca-saja
  selamanya, akun `dbpanel_repl` tetap bisa masuk). Replika B yang belum
  di-repoint masih dipin ke M. Panel mengirim promote terencana ke B; B
  membuka tulis. Ini terbuka sampai M dibangun ulang.

Dua master yang menerima tulisan, dengan data bercabang dan tidak ada mesin
yang menangkapnya: anti-tujuan pertama semua rencana.

## 2. Tujuan, bukan-tujuan, anti-tujuan

**Garis kepercayaan.** Agent aman terhadap panel yang dibobol: tidak ada
urutan perintah dari panel (identitas mTLS panel, tanpa root di server) yang
membuat dua server menerima tulisan sebagai master. Penyerang yang dipakai:
panel yang mengatur urutan dan waktu pesan, dan boleh mengirim ulang promote
terencana lama ke server mana pun dengan `OldSource` apa pun. Yang belum
tercapai didaftar terang di bagian 11.

**Tujuan**

1. Kandidat membuka tulis pertama kali di samping master lama yang terkunci
   hanya bila master lama itu dikunci untuk dirinya, dengan kunci yang belum
   pernah dipakainya, dan kunci itu ditulis sesudah MySQL master lama terakhir
   menyala dengan kunci start karantina.
2. Server yang sedang menuntaskan promote-nya sendiri (memegang catatan hidup,
   5.1) menuntaskan hanya bila tanda menyebut kunci yang sama dengan
   catatannya, atau (agent master lama versi lama) tidak ada tanda.
3. Tidak ada promote yang sah, di tahap mana pun, yang menjadi tidak bisa
   dituntaskan: bila agent tidak boleh menuntaskannya, teks penolakannya
   menunjuk jalan root yang sudah ada dan benar untuk keadaan itu.
4. Setiap pembacaan yang gagal atau rusak menolak, dengan teks yang menyebut
   jalan keluarnya. Tidak ada yang gagal dibaca sebagai "tidak ada".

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
  (`A/users.go:37`). Tanpa hak apa pun ia bisa membaca variabel global,
  variabel status global, `UNIX_TIMESTAMP()`, `IS_USED_LOCK()` dan `SHOW
  GRANTS FOR CURRENT_USER()` (aturan MySQL terdokumentasi; diukur U-AG1-1 dan
  U-AG1-5). Ia tidak punya PROCESS dan tidak bisa membaca tabel.
- Panel tahu sandi `dbpanel_repl`. Jadi semua yang bisa dibuat sesi tanpa hak
  (kunci bernama, sesi, registrasi replika) bisa dipalsukan panel. Yang
  tidak: hak akun, variabel global, data yang ditulis agent, berkas di disk
  agent.
- Panel tidak bisa menambah atau menghapus baris `dbpanel_repl` di master atau
  server karantina (`A/pins.go:1032-1060`, `A/users.go:300-312`).
- **Pin sumber.** `mysql.promote` ditolak agent pada peran selain replika, pada
  replika tanpa pin sumber, dan bila host:port `OldSource` tidak sama dengan
  sumber yang dipin (`sameSource`, `A/pins.go:935-945`). Pin itu bisa
  berpindah lewat root (`set-role`, `set-source`) atau klaim pertama panel
  sesudah server dibuat `unassigned`.
- **Catatan promote** (`PromotingFile`) ditulis kandidat sebelum ia membuka
  tulis (`writeOpeningMarker`: `A/promote.go:415`, `:638`, `:1175`,
  `A/promote_open.go:185`, `:251`), atau oleh `checkResume` pada server yang
  sudah bisa ditulis tanpa catatan (`A/promote.go:905-915`). Ia hanya dihapus
  `ClearHoldAndPromoting` (`A/hold.go:187`): di `finishPromote` sesudah
  `PromoteToMaster` dan `WritePromoted` (`A/promote.go:1678-1688`), di
  `clearHeld` (`A/hold_release.go:261`), di `set-role master` root
  (`A/pins.go:567-573`), dan di `settleRebuilt` (`A/pins.go:830`). Catatan
  promosi selesai (`Promoted`) ditulis di `finishPromote` dan tetap ada.
- Karantina tidak mengubah akun (`A/quarantine.go:84-171`,
  `selfQuarantine` `A/promote_lock.go:1365-1397`). Karantina saat MySQL mati
  menulis pin dan kunci start dan hanya mencatat di memori bahwa baca-saja
  menyusul. `set-role quarantined` root hanya menulis pin; `guardQuarantined`
  (`A/quarantine.go:255-450`) lalu membuat MySQL baca-saja dan memasang kunci
  start.
- **Kunci start** (`A/startlock.go:24-40`) adalah satu baris `init_file` di
  konfigurasi yang dikelola agent, menunjuk `dbpanel-start-lock.sql`. Ia
  dipasang saat karantina, tetap dibawa replika yang dibangun ulang dari
  karantina, dan dilepas `releaseForPromote` saat server itu dipromote
  (`A/startlock_guard.go:526-560`, `A/promote.go:130-137`). Pelepasan itu
  mengubah berkas konfigurasi saja: `@@global.init_file` MySQL yang berjalan
  tetap menyebut berkas itu sampai MySQL dinyalakan ulang. Tidak ada variabel
  yang bisa diubah agent saat berjalan yang menggantikannya; yang bisa dibaca
  kandidat adalah kapan MySQL itu menyala.
- CLI `lock-master` (`internal/agent/cli.go:940-990`) menolak bila kunci
  sudah berdiri, lalu `LockWrites`, lalu `WriteLockIfNone` di bawah flock
  berkas kunci; kunci kandidat yang muncul di antaranya tidak ditimpa.
- Panel menahan promote terencana selama agent server mana pun di topologi itu
  berbeda versi dari panel (baris "Versi agent", `P/gate.go:497-508`).
- Sesudah agent kandidat menolak `mysql.promote` terencana dan kandidat
  terbaca baca-saja, panel membuka kunci master sendiri (`promoteFailed`,
  `promoteUndo`, `P/promote.go:1078-1235`). Halaman pekerjaan lalu
  menawarkan **Ulangi dari tahap ini** dan, hanya bila pembukaan kunci itu
  gagal, **Buka kunci promote**. Bila kandidat melapor catatan promote atau
  tahanan, panel menulis P186 ("Langkah berikutnya untuk … ada di halaman
  replikanya").
- **Halaman replika.** Untuk server yang ditahan tanpa kanal replikasi
  halaman itu menampilkan P134k (`heldExit`, `P/held.go:107-118`; teks di
  `internal/panel/web/handlers_held.go:36-57`, dibaca di kepala ini). P134k
  menyebut "Resync ulang" selagi master menyala, Promote darurat bila master
  mati, dan sebagai jalan terakhir: administrator MySQL menjalankan lebih
  dulu `sudo dbpanel agent set-role quarantined` di master lama, lalu di
  server itu `sudo dbpanel agent set-role master` dan `sudo dbpanel agent
  unlock-master`. Panduan panel "Replika yang ditahan sesudah promote batal"
  (`web/templates/panduan.html:182-203`) menulis jalan root yang sama.
  Replika yang master topologinya berganti lewat promote di panel ada di
  keadaan "Perlu diarahkan ulang" dengan tombol **Arahkan sekarang**
  (`pendingRepoint`, `P/promote.go:1734-1756`,
  `web/templates/replica_detail.html:18`).

## 4. Pendekatan yang dipertimbangkan

- **(a) Kunci bernama atau tanda tabel di master.** Kalah: panel bisa
  memegang nama apa pun lewat `dbpanel_repl`, kandidat tidak bisa melihat
  pemegangnya; tabel butuh hak dan skema baru.
- **(b) Kandidat membaca replika lain milik M.** Kalah: varian 2 tidak
  tertutup, dan daftar replika bisa dipalsukan.
- **(c) Mengunci akun `dbpanel_repl` saat karantina.** Kalah: varian 1 tidak
  tertutup, dan bukti aturan 1a kandidat yang sah berakhir di
  `oldStateUnreadable`: promote terdampar.
- **(d) Agent master memegang kunci bernama di MySQL kandidat.** Identitasnya
  alamat IP, dan sandi kandidat hanya di memori. Cadangan bila U-AG1-1 gagal.
- **(e) Tanda kunci sebagai hak akun di master lama. Dipilih.** Hanya akun
  yang boleh memberi hak yang bisa menulisnya, setiap kandidat bisa
  membacanya dengan akun yang sudah dipakainya, dan tanda bertahan melewati
  restart.

Di dalam (e):

- **Nomor kunci, bukan tulis ulang tanda di setiap karantina.** Menulis ulang
  tanda saat karantina normal butuh pengangkatan `super_read_only` di setiap
  promote. Nomor kunci acak yang dicatat kandidat tidak butuh.
- **Tanpa bentuk "dikarantina di bawah X"** (revisi 2). Bentuk itu hanya
  menolong promote darurat yang dikunci lagi untuk tuntas sendiri; harganya
  uuid master baru yang harus dibawa setiap karantina. Jalan root di halaman
  replika sudah ada untuk keadaan itu.
- **Waktu nyala MySQL, bukan restart.** Revisi 2 menolak mengunci master yang
  `init_file`-nya masih menyebut kunci start, sampai MySQL dinyalakan ulang.
  Itu restart master produksi sebelum promote dari server yang pernah
  dibangun ulang atau dikarantina. Revisi 3 menulis waktu nyala MySQL master
  ke dalam tanda; kandidat menerima tanda di samping `init_file` kunci start
  hanya bila tanda ditulis sejak nyala itu. Sama kuatnya, tanpa restart.
- **Memeriksa sumber kanal yang berjalan sama dengan `OldSource`.** Tidak
  ditambahkan: agent hanya memasang kanal ke sumber yang dipin.

## 5. Mekanisme yang diputuskan

### 5.0 Yang berubah dari revisi 2

- Bentuk tanda karantina `pq-<uuid>` dan penerimaan "dikarantina di bawah
  saya" dibuang, bersama uuid master baru yang dibawa karantina. Karantina
  apa pun selain yang membaca calon kuncinya sendiri bisa ditulis (penjaga,
  atau karantina panel dengan syarat yang sama sejak revisi 4) menjadikan
  tanda `nobody`.
- Aturan dipilih menurut keadaan: catatan hidup memilih aturan penuntasan di
  setiap jalur, juga `verifyOldSource` dan `recheckOldSource`.
- Nomor kunci terpakai tersimpan di catatan promote itu sendiri, dan baru
  dipindah ke daftar nomor terpakai sebelum catatan dihapus.
- Tanda membawa waktu nyala MySQL master. Pemeriksaan `init_file` tidak lagi
  menuntut restart, dan P323 dibuang.
- Setiap pembacaan yang gagal menolak (P307, P325); target karantina yang
  tidak terbaca berarti `nobody`.
- Teks baru untuk kandidat yang belum membuka tulis saat M dikarantina root
  (P324). P264 menyebut jalan root langsung.

### 5.1 Tanda, nomor kunci, dan catatan hidup

Tanda adalah `GRANT SELECT ON \`<nama>\`.* TO dbpanel_repl@<setiap host>`.
Skema itu tidak pernah dibuat. Pernyataannya dijalankan dengan
`sql_log_bin = 0`. Pada setiap waktu ada tepat satu tanda. `<nama>` adalah:

- **Tanda kunci** `dbp-<uuid>-<nomor>-<nyala>` (62 karakter; batas MySQL 64):
  `<uuid>` server_uuid kandidat (32 heksadesimal kecil), `<nomor>` 16
  heksadesimal acak (`crypto/rand`) yang dibuat baru oleh setiap
  `lockForPromote`, `<nyala>` 8 heksadesimal: detik Unix saat MySQL master
  menyala, dihitung di MySQL itu sendiri sebagai `UNIX_TIMESTAMP()` dikurangi
  status `Uptime`, pada sambungan yang menulis tanda.
- **`dbp-nobody`**: tidak satu server pun.

Tidak ada tanda sama sekali berarti master dengan agent lama, atau master yang
belum pernah dikunci sejak diperbarui. Nama yang diawali `dbp-` tetapi tidak
cocok dengan salah satu bentuk itu adalah *tak terbaca*.

**Catatan promote membawa nomor.** Catatan promote baru mendapat bidang
nomor kunci (kosong untuk promote darurat dan untuk catatan dari agent
lama). `checkResume` mengisinya dengan nomor tanda bila tanda saat itu
menyebut server ini, tanpa menjadikannya syarat.

**Nomor terpakai.** Sebuah nomor terpakai di server ini bila ia ada di
catatan promote yang ada, atau di daftar nomor terpakai (berkas di direktori
agent, ditulis seperti berkas pin, tidak pernah dipangkas).
`ClearHoldAndPromoting` menambahkan nomor catatan ke daftar itu **sebelum**
menghapus catatan; bila penambahan gagal, catatan tidak dihapus dan
pemanggilnya mendapat galat seperti hari ini. Jadi menulis catatan adalah
satu-satunya tindakan yang memakai nomor, dalam satu tulisan berkas. Berkas
daftar yang tidak ada berarti kosong (pemasangan baru atau pembaruan); berkas
yang ada tetapi tidak terbaca atau rusak menolak (P325).

**Catatan hidup** untuk master lama M: berkas catatan promote ada; ia
menyebut `OldSource` permintaan ini (yang juga sumber yang dipin); peran
server ini replika; dan tidak ada catatan `Promoted` dengan `OldSource` yang
sama dan waktu sama atau lebih baru. Catatan yang tidak terbaca menolak
seperti hari ini. Promote yang sudah tuntas tidak pernah punya catatan hidup.

### 5.2 Aturan kandidat, dipilih menurut keadaan

Pembacaan pada satu sambungan, di bawah tanda buka-tulis kandidat
(`readPeerMarked`, `readPeerSignMarked` di `A/peer.go`): tanda (a); lalu
bendera, set GTID, `@@global.init_file`, `UNIX_TIMESTAMP()` dan `Uptime` (b);
lalu tanda lagi (c). *Tak terbaca*: user bukan `dbpanel_repl`, salah satu
pembacaan gagal, (a) dan (c) berbeda, lebih dari satu tanda, atau nama
`dbp-` yang rusak.

**Pemilih.** Sebelum keputusan apa pun, di setiap jalur (`lockedVerdict`,
`verifyOldSource`, `recheckOldSource`, `ownWritesRecheck`, `oldMasterProof`
dalam `openNoChannel`), agent membaca catatan promote-nya sekali per jalan:

- **Ada catatan hidup dari M: aturan penuntasan.** Diterima bila tanda
  adalah tanda kunci dengan uuid server ini dan nomor catatan, atau tidak ada
  tanda. Nomor terpakai dan `init_file` tidak diperiksa (nomor itu dipakai
  oleh catatan ini sendiri, dan master yang dikarantina di bawah server ini
  memang menyala dengan kunci start). Selain itu: cabang "master
  sebenarnya" P308, `openNoChannel` P264 dengan P309, jalur lain P304 atau
  P324 seperti di bawah.
  *Klarifikasi 2026-12-10:* tanda yang tak terbaca di aturan penuntasan
  ditolak dengan P307, di semua jalur, seperti di aturan pembukaan pertama;
  tidak pernah dibaca "tidak ada", dan tidak pernah P308 atau P264.
- **Tidak ada catatan hidup: aturan pembukaan pertama.** Wajib semuanya:
  - tanda kunci dengan uuid server ini. Tanda kunci untuk server lain menjadi
    P304, `nobody` P324, tidak ada tanda P305, tak terbaca P307;
  - nomornya belum terpakai, atau P319 (daftar tak terbaca: P325);
  - bila `init_file` master menyebut `dbpanel-start-lock.sql`: `<nyala>` di
    tanda sama dengan waktu nyala MySQL master yang terbaca sekarang
    (selisih paling banyak 2 detik), atau P321.

Di `recheckOldSource`, perubahan apa pun antara pembacaan awal dan akhir
menjadi P306, lalu `restore` seperti sekarang.

**Penggantian nomor (revisi 4).** Keadaan: ada catatan hidup dari M dengan
nomor n, dan tanda adalah tanda kunci untuk server ini dengan nomor lain n2.
Artinya kunci lama sudah dibuka dan M dikunci lagi untuk server ini. Agent
mengganti nomor catatan dengan n2, lalu jalan itu berlanjut dengan aturan
pembukaan pertama, **hanya bila semuanya terbukti** pada pembacaan yang sama:

- n2 lolos semua syarat pembukaan pertama (belum terpakai, waktu nyala);
- server ini baca-saja (kedua bendera ON) dan tidak memuat transaksi sendiri
  terhadap M: set GTID server ini adalah bagian dari set GTID M yang baru
  dibaca (`ownWrites` kosong). Bila M tidak bisa dibaca, tidak ada
  penggantian.

Urutannya: n masuk daftar nomor terpakai, lalu catatan ditulis ulang dengan
n2 (satu tulisan berkas), lalu log P326. Bila salah satu tulisan gagal,
promote ditolak dengan galatnya dan catatan lama tetap. Server yang pernah
membuka tulis tetapi tidak memuat transaksi sendiri boleh lewat jalan ini:
isinya sama dengan replika yang belum pernah membuka tulis, dan n2 adalah
kunci baru untuk server ini juga. Server yang memuat transaksi sendiri tidak
pernah lewat: ia tetap di aturan penuntasan dan mendapat P308.
*Klarifikasi 2026-12-10:* bila penggantian tidak bisa berjalan karena sebab
lain, penolakannya memakai teks yang sudah diberikan aturan pembukaan pertama
untuk sebab yang sama (set GTID atau tanda master lama tak terbaca: P307;
nomor terpakai: P319; waktu nyala: P321). P304 tidak pernah tampil di sana,
dan tidak ada id teks baru. Syarat bendera sudah dipastikan langkah 1
`mysql.promote` (`resumeOpen`). Bila pembacaan penggantian sendiri menemukan
bendera server ini tidak keduanya ON, penggantian tidak melakukan apa pun
(nomor tidak dipindah, catatan tidak disentuh), dan panggilan itu dipilah
menurut keadaan yang terbaca, persis seperti langkah 1: `read_only` ON dengan
`super_read_only` OFF ditolak dengan `textPromoteAppsLocked`; bisa ditulis
lewat jalur `checkResume` / aturan 1a dengan teksnya sendiri. Penyerang
tidak mendapat apa pun: n2 hanya ada bila agent M mengunci untuk server ini,
dan hasilnya sama dengan pembukaan pertama tanpa catatan.

Kapan ini terjadi, dibaca di kode: `openWrites` gagal sesudah catatan
ditulis (`A/promote.go:1175-1192`), dan `restore` (`:1084-1140`) tidak bisa
membuktikan server ini tanpa transaksi sendiri (M tidak terbaca), jadi server
ini ditahan dengan catatannya. Bila terbukti, `restore` menghapus catatan
(`clearHeld`) dan menjalankan replikasi lagi, dan tidak ada yang perlu
diganti. Panel lalu membaca kandidat baca-saja dengan pekerjaan berakhir
(`sentOver`), menulis P186, dan membuka kunci M lewat `promoteUndo`
(`P/promote.go:1116-1151`, `P/promote_sent.go:710-735`): tanda menjadi
`nobody`. **Ulangi dari tahap ini** memasang kunci baru dengan n2. Panel
menolak replika yang ditahan sebagai kandidat promote baru (P135,
`P/promote_view.go:360`), tetapi tanpa penggantian nomor, Ulangi yang
sampai ke agent atau agent yang menemukan catatan sesudah mati di titik
`before-open` (tahanan "found") akan terus ditolak.

**Kapan catatan ditulis.** Di semua jalur pembukaan terencana, catatan
(dengan nomornya) ditulis **sesudah** pembacaan terakhir di bawah tanda
buka-tulis lolos, tepat sebelum pernyataan pembukaan. Pelaksana memindahkan
`writeOpeningMarker` ke titik itu bila hari ini ia lebih awal. Jadi promote
yang dibatalkan (`restore`) sebelum pembukaan tidak memakai kuncinya.

**Urutan yang harus lolos (keputusan D2).** Dua bentuk, dibaca di kode:

- Kunci M masih berdiri (agent kandidat mati di antara catatan dan
  pembukaan, atau teks "jalankan promote lagi" dari `openNoChannel` dan
  `openOwnWrites`, `A/promote.go:419-421`, `:642-644`; panel tidak membuka
  kunci selama pekerjaan "sebagian"). Jalan berikutnya: pemilih menemukan
  catatan hidup, `lockedVerdict` dan `verifyOldSource` memakai aturan
  penuntasan, tanda kunci(A,n) diterima, P319 tidak tampil.
- Kunci M sudah dibuka panel dan dipasang lagi dengan n2: penggantian nomor
  di atas.

`openOwnWrites` menulis ulang catatan yang ada (`:632-638`); ia
mempertahankan nomor catatan lama.

**Tidak berubah:** `checkResume` dan aturan 1a untuk server yang sudah bisa
ditulis, P158, semua jalur darurat, bukti (ii).

### 5.3 Aturan master lama

Semua tulisan tanda lewat `markPromote(nama)` di berkas baru
`A/promote_marker.go`: satu sesi admin dengan `lock_wait_timeout` dan batas
waktu pernyataan seperti penjaga, `sql_log_bin = 0`, pengangkatan hanya lewat
`liftGate` dan hanya bila `super_read_only` ON; GRANT untuk nama itu di
setiap baris `accountHosts(dbpanel_repl)`, lalu REVOKE setiap hak `dbp-*` lain
yang terbaca di baris itu, lalu dibaca ulang: tepat satu tanda, sama dengan
nama itu, di setiap baris. Klarifikasi 2026-12-10: GRANT dulu, REVOKE
sesudahnya, agar kegagalan di antaranya meninggalkan dua tanda (tak terbaca,
ditolak), bukan nol tanda (terbaca "tidak ada").

**Satu aturan:** tanda kunci dan `nobody` hanya ditulis di bawah flock berkas
kunci. Tanda kunci hanya bersama berkas kunci calon itu; `nobody` hanya bila
tidak ada berkas kunci. Karantina menghapus berkas kunci dan menulis
`nobody`, tidak pernah tanda kunci.

1. **`lockForPromote`/`takeLock`.** Sesudah semua penolakan lain, dalam satu
   genggaman flock: nomor baru, baca waktu nyala, tulis tanda kunci, lalu
   berkas kunci (yang menyimpan nomor itu); lalu `LockWrites`. Galat tanda
   menjadi P310 sebelum berkas kunci ditulis, jadi "bad_params berarti belum
   dikunci" (`A/promote_lock.go:287-299`) tetap benar.
2. **`openUnderSign`** (penjaga dan `unlockPromote`): sesudah `OpenWrites`
   dan berkas kunci terhapus, di bawah flock dan hanya bila tidak ada berkas
   kunci baru: `nobody`, tanpa pengangkatan. Galat hanya dicatat.
3. **Karantina.** Satu bit disimpan bersama pin karantina, ditulis dalam
   langkah yang sama: "tanda kunci dipertahankan untuk kandidat". Bit itu
   ditulis hanya bila agent M sendiri, dengan MySQL M menyala, membaca calon
   kunci yang masih berdiri bisa ditulis, di alamat yang dicatat kunci, dengan
   server_uuid sama dengan `CandidateUUID` kunci. Dua tempat memenuhinya:
   `guardPromotedStep`, dan `mysql.quarantine` dari panel bila `lockedFor`
   benar (kunci untuk master baru itu, `A/quarantine.go:97-110`) dan
   pembacaan master baru oleh karantina itu sendiri di alamat kunci memenuhi
   syarat tadi. Tanda tidak disentuh, tanpa pengangkatan. Panel tidak bisa
   memalsukannya: yang dipercaya hanya pembacaan agent M atas calon itu, dan
   calon yang bisa ditulis sudah master baru. Dibaca di kode, langkah karantina
   panel berjalan tepat sesudah langkah promote (`P/promote.go:98`, `:848-870`,
   `:1355`), jadi pada promote yang biasa ia hampir selalu mendahului penjaga;
   tanpa tempat kedua ini, setiap kunci ulang kandidat yang biasa berakhir di
   jalan root. Setiap karantina lain (replika dalam daftar yang bisa ditulis,
   kedua tempat `quarantineNeeded`, karantina panel tanpa syarat itu,
   karantina dengan MySQL mati,
   `set-role quarantined` root, pin karantina dari agent lama) tidak menulis
   bit itu. Dengan MySQL menyala dan M bisa ditulis, `nobody` ditulis lalu
   `persistReadOnly`; bila M terkunci, `persistReadOnly` lalu `nobody` lewat
   pengangkatan. Galat tidak pernah membatalkan karantina.
4. **`guardQuarantined`**, setiap putaran dengan MySQL menjawab dan kunci
   pengangkatan bebas: bila bit tidak ada, tak terbaca, atau pin dari agent
   lama, dan tanda adalah tanda kunci atau tak terbaca, tulis `nobody`
   (pengangkatan). `nobody` dan tidak ada tanda dibiarkan. Tanda dibaca dulu,
   jadi putaran biasa tidak menulis. Tidak ada uuid yang disimpan.
5. **Keluar dari karantina.** `settleRebuilt` dan `set-role` root dari
   `quarantined` menghapus bit. Akhir bangun ulang menulis `nobody` selagi
   pengangkatan bangun ulang berlaku; ini juga menimpa tanda donor yang
   tersalin clone. Galatnya hanya dicatat.
6. **CLI `lock-master`.** Dalam satu genggaman flock: baca kunci; bila kunci
   kandidat berdiri, tolak dengan pesan yang ada tanpa menyentuh tanda dan
   bendera; bila tidak, `nobody` (pengangkatan lewat `liftGate` hanya bila
   `super_read_only` sudah ON). Lalu `LockWrites` dan `WriteLockIfNone`
   seperti sekarang; kunci kandidat yang muncul di antaranya dibiarkan bersama
   tandanya. Galat `nobody` menjadi peringatan P317; kunci tetap dipasang.
7. **CLI `unlock-master`** pada master: sesudah `OpenWrites` dan kunci
   terhapus, di bawah flock dan hanya bila tidak ada kunci baru, `nobody`.
   Galat menjadi P316.
8. **Tidak berubah:** proto, panel (selain README), aturan pembukaan penjaga,
   `checkResume`, kunci start dan `releaseForPromote`.

### 5.4 Pengangkatan sekejap (keputusan 3)

Pengangkatan `super_read_only` (dengan `read_only` tetap ON) hanya di cabang
yang langka: karantina selain langkah calon kunci selagi M terkunci; penjaga
karantina yang menulis `nobody` sesudah MySQL mati atau sesudah tulis gagal;
`lockForPromote` dan `lock-master` pada master yang `super_read_only`-nya
sudah ON tanpa kunci. Promote yang normal tidak mengangkat. Yang terbuka
selama beberapa milidetik: akun dengan SUPER atau CONNECTION_ADMIN bisa
menulis ke M. Aplikasi biasa tidak terkena.

### 5.5 Bagaimana S1 sampai S5 ditutup

- **S1.** Seperti tertulis sudah ditolak hari ini oleh pin sumber. A yang
  dipin lagi ke M (root, atau klaim pertama sesudah `unassigned`) tidak punya
  catatan hidup, dan nomor tanda kunci di M sudah terpakai di A (P319).
- **S2.** `set-role quarantined` root tidak menulis bit; penjaga M menulis
  `nobody` pada putaran pertama dengan MySQL menyala. A yang belum membuka
  tulis mendapat P324 (keputusan D4).
- **S3.** Catatan ditulis tepat sebelum pembukaan atau oleh `checkResume`, dan
  hanya dihapus empat pemanggil `ClearHoldAndPromoting`. Penuntasan hanya
  untuk catatan hidup (5.1).
- **S4.** `lock-master` mengambil flock yang sama, menulis `nobody` hanya
  tanpa kunci, dan tidak pernah menimpa kunci atau tanda kandidat.
- **S5.** Penuntasan B ditolak (P264/P309), panel menulis P186 ke halaman
  replika B, dan halaman itu menampilkan P134k dengan jalan root.

### 5.6 Klarifikasi 2026-12-10: catatan atau daftar tak terbaca saat catatan promote dihapus

`ClearHoldAndPromoting` membaca catatan promote dan memindah nomornya ke
daftar nomor terpakai sebelum menghapus apa pun. Catatan yang tak terbaca
menyembunyikan nomor yang mungkin belum terpakai, dan server yang dibangun
ulang tetap memakai server_uuid-nya; jadi tidak ada yang dihapus diam-diam.
Di `clearHeld` berlaku P184 (catatan tak terbaca) dan P327 (daftar tak
terbaca), seperti yang sudah dibangun. Empat keadaan lain:

1. **Daftar tak terbaca di `finishPromote`** (server sudah master yang bisa
   ditulis). Jalur "sudah dipromosikan" (`promotedSince`) mencoba lagi
   menghapus catatan setiap kali catatan masih ada. Dengan itu kalimat P327
   "ulangi langkah yang tadi gagal" benar: promote yang diulang sampai ke
   penghapusan itu lagi.
2. **Catatan tak terbaca di `finishPromote`**, juga di jalur "sudah
   dipromosikan". Agent membaca tanda master lama `OldSource` permintaan
   itu dengan pembacaan bertanda (5.2). Tanda kunci untuk server ini: nomornya
   masuk daftar terpakai, lalu catatan dan tahanan dihapus. `dbp-nobody`,
   tidak ada tanda, atau tanda kunci untuk server lain: catatan dan tahanan
   dihapus (nomor lama server ini tidak ada di sana, dan master hanya pernah
   menulis nomor baru). Master lama tak terbaca: tidak ada yang dihapus,
   P328.
3. **Catatan tak terbaca di `set-role master` root** (pin sudah master):
   tidak ada yang dihapus, P329.
4. **Catatan tak terbaca di `settleRebuilt`** (data sudah diganti, pin masih
   karantina): tidak ada yang dihapus dan pin tetap karantina, P334.

Jawaban "sudah dipromosikan" mengikat `OldSource` permintaan hanya ke catatan
promosi (promoted), bukan ke catatan promote di disk. Maka di jalur itu catatan
yang tidak terbaca hanya dibersihkan lewat tanda master lama bila terbukti
milik promosi itu: berkas catatan tidak lebih baru dari catatan promosi
(catatan sebuah promosi ditulis sebelum catatan promosinya), dan catatan tahan
yang terbaca menyebut master lama yang sama. Bila pasangan itu tidak terbukti
atau tidak bisa diperiksa, tanda tidak dibaca dan tidak ada yang dihapus: P329.
Catatan yang terbaca dan menyebut master lama lain dibiarkan beserta catatan
tahan; jawaban "sudah dipromosikan" tetap diberikan. Di `finishPromote` ikatan
itu tetap pada `p.OldSource` (satu pekerjaan agent pada satu waktu).
`set-role master` yang gagal sesudah peran ditulis (daftar nomor tak terbaca)
menulis lebih dulu bahwa perannya sudah master (P335).

Di keadaan 2 (master lama tidak akan menyala lagi), 3 dan 4, jalan keluarnya
tindakan root yang dipercaya: berkas catatan dipindah ke luar direktori
agent, lalu langkah itu diulang. Nomor yang tersembunyi di berkas itu lalu
tidak tercatat; itu bagian dari R4.

- **P328**: `promote ke server ini sudah tuntas dan server ini sudah master yang bisa ditulis, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"`
- **P329**: `Peran server ini sudah master, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), jadi catatan itu dan catatan tahan dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu jalankan lagi: sudo dbpanel agent set-role master`
- **P334**: `Data server ini sudah disalin ulang, tetapi catatan promote lama di server ini (berkas %s) tidak bisa dibaca (%v), jadi server ini tetap dipin karantina dan catatan itu dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu, atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai ("Bangun ulang sebagai replika" atau "Resync ulang")`

P330 sampai P333 sudah dipakai kode panel lain dan dilewati.

## 6. Alur yang ada, ditelusuri

"Kunci(A,n)" adalah tanda kunci untuk A dengan nomor n. Yang ditandai *baru*
berubah oleh rencana ini.

| # | Alur | Tanda di M | Hasil |
|---|---|---|---|
| 1 | Promote terencana normal ke A | Kunci(A,n); tetap sesudah karantina oleh panel atau penjaga, karena agent M membaca A bisa ditulis | Lolos; catatan bernomor n ditulis tepat sebelum pembukaan; karantina tanpa tulis tanda |
| 2 | **Ulangi dari tahap ini** sebelum titik tak kembali, sesudah restart agent M, MySQL M atau panel | Kunci(A,n) | Lolos bila A belum menulis catatan. Bila sudah, A punya catatan hidup: aturan penuntasan. MySQL M yang terkunci tanpa kunci start: `init_file` tidak berperan |
| 3 | Pembukaan gagal sesudah catatan ditulis, lalu promote dijalankan lagi | Kunci(A,n) | Lolos dengan aturan penuntasan; tidak ada P319 |
| 4 | Sesudah titik tak kembali: kandidat bisa ditulis | tidak disyaratkan | `checkResume`, aturan 1a tidak berubah |
| 5 | Kandidat terencana dikunci lagi, dengan transaksi sendiri (**Teruskan promote**) atau tanpa kanal, M dikarantina panel atau penjaganya selagi A terbaca bisa ditulis | Kunci(A,n) | Lolos dengan catatan hidup |
| 6 | Sama, tetapi M dikarantina root, selagi MySQL M mati, atau tanpa A terbaca bisa ditulis (karantina tertunda dikirim sesudah A dikunci lagi) | `nobody` (*baru*) | **Jalan root**: P308 atau P264, lalu halaman replika (P134k) |
| 7 | Promote darurat ke B, B dikunci lagi tanpa kanal, M kembali | `nobody` atau tanda lama (*baru*) | **Jalan root**: P264/P309, P186, P134k. Tetap otomatis bila M tidak punya tanda (agent lama) |
| 8 | **Batalkan promote**, **Buka kunci promote**, **Buka master**, pembukaan penjaga di tenggat | `nobody` (*baru*) | Pembukaan tidak berubah |
| 9 | Promote darurat, master mati | tidak dibaca | Tidak berubah |
| 10 | Penjaga: replika dalam daftar X bisa ditulis dengan transaksi M | `nobody` lewat pengangkatan (*baru*) | Karantina seperti sekarang |
| 11 | Karantina dengan MySQL M mati | `nobody` ditulis penjaga sesudah MySQL menyala | Sebelum itu, kandidat menolak karena waktu nyala berbeda (P321) |
| 12 | Karantina lalu bangun ulang (dump atau clone) | `nobody` di akhir bangun ulang (*baru*) | `settleRebuilt` tidak berubah selain bit |
| 13 | Server bekas bangun ulang dipromote (kunci start dilepas tanpa restart), lalu dikunci untuk promote berikutnya | Kunci(D,n,nyala sekarang) | Lolos tanpa restart (*baru*) |
| 14 | Replika offline lalu repoint, **Arahkan sekarang**, `set-source`, Resync | tidak dibaca | Tidak berubah |
| 15 | Kandidat yang ditahan: **Start replika** dengan bukti | tidak dibaca | Catatan terhapus, nomornya masuk daftar terpakai |
| 16 | `lock-master`, `unlock-master` oleh root | `nobody` di bawah flock (*baru*) | Satu baris peringatan bila tanda gagal |
| 17 | **Buka kunci master**, **Perbaiki pengaturan tersimpan** | tidak disentuh | AG-2 (bagian 2 rencana) |
| 18 | Root `set-role quarantined` di M saat kunci untuk A berdiri, A belum membuka tulis | `nobody` (*baru*) | A ditolak dengan P324, tetap replika M; jalan keluarnya disebut P324 |
| 19 | Varian 1 dan 2 AG-1, AG-c18, S1 | | Ditolak (P304, P319, P321, P324) |
| 20 | `openWrites` gagal sesudah catatan, `restore` menahan (M tak terbaca), panel membuka kunci, **Ulangi dari tahap ini** mengunci lagi | Kunci(A,n2) | *Baru*: penggantian nomor bila A baca-saja tanpa transaksi sendiri (P326); bila tidak, P308. Jalan biasa tetap **Start replika** dulu (P135) |

**Alur jujur yang kini berakhir di jalan root (keputusan D1).** Baris 6 dan 7.
Keduanya promote setengah jalan yang servernya sudah membuka tulis lalu
dikunci lagi, dan master lamanya dikarantina tanpa agent M membaca server
itu bisa ditulis (root, MySQL M mati, karantina tertunda). Promote terencana
yang biasa tidak termasuk: karantina panel dan penjaga sama-sama membaca
kandidat yang sudah bisa ditulis. Jalan keluar masing-masing benar dan bernama:

- P264 (tanpa kanal) menyebut perintahnya langsung, dan halaman replika
  server itu menampilkan P134k dengan perintah yang sama (`heldExit` memilih
  P134k untuk server ditahan tanpa kanal). `set-role master` menghapus catatan
  dan tahanan (`A/pins.go:567-573`); `unlock-master` membuka tulis. Master
  lama sudah dipin karantina, jadi langkah pertama P134k (karantina dulu)
  sudah terpenuhi.
- P308 (dengan kanal dan transaksi sendiri) menunjuk panduan "Replika yang
  ditahan sesudah promote batal", yang menulis jalan root yang sama.
- Aman karena master lama dipin karantina dan dijaga kunci start, dan root
  memutuskan bahwa tidak ada server lain yang menjadi master.

### 6.1 Keadaan yang diperiksa terhadap penyerang

Untuk setiap keadaan M: server mana selain master baru yang sebenarnya bisa
lolos.

| Keadaan M | Yang bisa lolos | Mengapa aman |
|---|---|---|
| Kunci untuk A berdiri | A saja, sekali per nomor | calon tunggal kunci itu |
| Kunci berakhir dibuka (penjaga, panel, root) | tidak ada | `nobody` |
| `lock-master` root | tidak ada | `nobody`; tidak menimpa kunci kandidat |
| Dikarantina panel atau penjaga selagi A terbaca bisa ditulis (normal) | A dengan catatan hidup bernomor n | A master baru; A yang sudah tuntas tidak punya catatan hidup dan n terpakai |
| Dikarantina dengan cara lain | tidak ada, sesudah penjaga menulis `nobody` | R3 untuk detik sebelumnya |
| Dikarantina dengan MySQL mati, MySQL lalu menyala | tidak ada pembukaan pertama | waktu nyala di tanda berbeda (P321) |
| Bekas karantina, dibangun ulang | tidak ada | `nobody` |
| Bekas karantina dipromote lalu dikunci lagi tanpa restart | calon kunci baru saja | tanda ditulis sesudah nyala MySQL itu |
| Server yang dibangun ulang lalu dipin lagi ke M (S1) | tidak ada | nomor terpakai, tanpa catatan hidup |
| Server ditahan atau dikunci lagi dengan catatan | server itu, bila tanda masih kunci untuknya dengan nomor yang sama | calon kunci yang sama |
| Server yang sudah bisa ditulis, catatan dari `checkResume` | tidak membuka apa pun yang baru | sudah bisa ditulis |
| M agent lama, tanpa tanda | pemegang catatan hidup saja | catatan hanya ditulis sesudah lolos pembukaan pertama, bukti darurat, atau oleh server yang sudah bisa ditulis; R1 |
| Daftar nomor terpakai atau tanda tidak terbaca | tidak ada | menolak (P325, P307) |
| Direktori agent kandidat dipulihkan dari cadangan lama | lihat R4 | |
| Promote darurat ke Y selagi A setengah jalan dan M mati | A dan Y | R7, sudah ada sebelum rencana ini |

## 7. Perubahan model kunci

Kunci promote adalah kedua bendera baca-saja master lama ditambah bukti
kandidat sendiri, dan mulai rencana ini juga satu tanda yang mengikat kunci
itu pada satu server, satu nomor kunci, dan satu masa nyala MySQL master.
Agent master menulis tanda itu di MySQL-nya sendiri, di luar binary log,
sebagai hak SELECT untuk `dbpanel_repl` atas skema yang tidak pernah dibuat,
bersama berkas kuncinya di bawah satu flock. Tanda menjadi "tidak satu server
pun" saat kunci berakhir dengan dibuka, dipasang root, atau master
dikarantina oleh apa pun selain penjaga yang melihat calon kuncinya sendiri
bisa ditulis. Kandidat tanpa catatan promote yang hidup membuka tulis hanya
bila tanda kunci menyebut dirinya, dengan nomor yang belum pernah dipakainya,
dan, bila master menyala dengan kunci start, ditulis sejak nyala itu. Kandidat
dengan catatan hidup menuntaskan hanya bila tanda menyebut kunci yang sama
dengan catatannya, atau tidak ada tanda (agent lama). "Satu promote per
topologi" kini ditegakkan agent, tidak hanya panel.

## 8. Kegagalan baru, dan yang dilihat operator

- **Tanda gagal ditulis saat mengunci.** P310 sebelum berkas kunci ditulis;
  pekerjaan gagal di langkah kunci; jalan keluarnya **Ulangi dari tahap ini**.
- **Pembukaan pertama ditolak** (P304, P305, P307, P319, P321, P324, P325).
  Agent kandidat tidak mengubah apa pun. Panel membuka kunci master sendiri.
  Halaman pekerjaan menawarkan **Ulangi dari tahap ini**, dan **Buka kunci
  promote** bila pembukaan otomatis gagal.
- **Tanda berubah di pembacaan terakhir.** P306, lalu `restore` yang ada.
- **Penuntasan ditolak** (P308, P264 dengan P309). Tidak ada yang diubah;
  panel menulis P186 dan menunjuk halaman replika; teks agent menyebut jalan
  root.
- **Tanda gagal ditulis saat karantina, pembukaan, atau bangun ulang.** Tidak
  terlihat operator; log agent mencatatnya; penjaga karantina mencoba lagi
  tiap putaran.
- **Jam master melompat** (NTP) di antara kunci dan pembukaan, pada master
  dengan kunci start: waktu nyala terbaca berbeda, P321. Panel membuka kunci,
  dan **Ulangi dari tahap ini** mengunci lagi dengan waktu nyala baru.
- **Master baca-saja:** tidak ada keadaan baru.

**Versi campuran (keputusan 5).** Kandidat dengan agent baru menolak
pembukaan pertama di samping master tanpa tanda. Biasanya operator hanya
melihat baris merah "Versi agent" saat memulai promote terencana (G1a/G1f,
sudah ada); tidak ada yang dikunci. P305 hanya tercapai bila kunci dipasang
agent lama yang lalu diperbarui selagi kunci berdiri; jalan keluarnya
**Pasang ulang agent**, lalu **Buka kunci promote** bila ditawarkan, lalu
**Ulangi dari tahap ini**. Promote yang sudah memegang catatan hidup
menuntaskan di samping master tanpa tanda. Pin karantina dari agent lama
tidak punya bit, jadi penjaga hanya mengganti tanda kunci (yang tidak dimiliki
master agent lama). Catatan promote dari agent lama tidak punya nomor:
aturan penuntasan menerimanya hanya tanpa tanda. Kandidat dengan agent lama
tetap terbuka terhadap AG-1 (R1). README "Pembaruan" mengatakannya (P318).

## 9. Teks baru dan teks yang berubah

Semua dari agent kecuali P318. Panel menampilkannya dengan label "Pesan dari
agent <server> (bukan dari panel): ". `%s` untuk tanda dibaca "kunci untuk
server lain (server_uuid <uuid>)", "kunci untuk server ini", atau "tidak
satu server pun". Nomor kunci dan waktu nyala tidak pernah ditampilkan. P320,
P322, P323 dan P330 sampai P333 tidak dipakai rencana ini.

- **P304**, kandidat, tanda kunci untuk server lain:
  `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada di halaman pekerjaan promote ini di panel`
- **P305**, kandidat, pembukaan pertama, tanpa tanda:
  `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote: agent di master itu versi lama, atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi`
- **P306**, kandidat, pembacaan terakhir, lalu kalimat `restore` yang ada:
  `tanda kunci promote di master lama %s berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan`
- **P307**, kandidat, tanda tak terbaca. Pemeriksaan awal:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu; promote replika lain bisa dijalankan dari halaman masternya`.
  Pembacaan terakhir, lalu kalimat `restore`:
  `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan`.
  Sebab di dalam kurung: galat baca, `dibaca dengan akun %s, bukan dbpanel_repl`,
  `dua pembacaan berbeda`, `lebih dari satu tanda`, `tanda rusak`, atau
  `waktu nyala MySQL tidak bisa dibaca`.
- **P308**, kandidat dengan transaksi sendiri dan catatan hidup, tanda tidak
  diterima:
  `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server`
- **P309**, keadaan di P264:
  `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)`.
- **P264, berubah** (penutupnya). Utuh:
  `server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi sudah menulis ke sini) dan master lama itu sudah dikarantina: administrator MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master, di server ini; jangan pakai "Resync ulang", yang menyalin ulang server ini dari master yang dicatat panel dan membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master baru, ikuti jalan keluar di halaman replika server ini di panel ("Resync ulang" selagi master itu menyala)`
  Kedua cabang sama dengan P134k: "Resync ulang" P134k adalah jalan untuk
  server yang bukan master baru, dan "jalan terakhir" P134k adalah jalan untuk
  server yang menjadi master baru.
- **P310**, master, `lockForPromote`:
  `tanda kunci promote untuk kandidat %s tidak bisa dipasang di MySQL server ini (%s); master tidak dikunci`
- **P316**, CLI `unlock-master`, sesudah pesan selesai yang ada:
  `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); server ini tetap bisa ditulis. Tanda itu diganti saat server ini dikunci lagi.`
- **P317**, CLI `lock-master`:
  `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); kunci ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan.`
- **P318**, README, bagian "Pembaruan", paragraf baru:
  `**Sesudah memperbarui ke versi dengan tanda kunci promote.** Master yang dikunci untuk promote terencana kini mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya, untuk kunci itu saja, dan kandidat menolak naik bila catatan itu menyebut server lain, kunci yang sudah dipakai, atau tidak ada. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote terencana sampai itu selesai. Selesaikan promote terencana yang masih berjalan sebelum memperbarui. Promote yang kuncinya dipasang sebelum agent master diperbarui ditolak kandidat sekali, dengan kalimat yang menyebut langkahnya: panel membuka kunci itu (atau tekan Buka kunci promote bila ditawarkan), lalu Ulangi dari tahap ini.`
- **P319**, kandidat tanpa catatan hidup, nomor kunci terpakai:
  `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya`
- **P321**, kandidat tanpa catatan hidup, master menyala dengan kunci start dan
  tanda ditulis sebelum nyala itu:
  `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu "Ulangi dari tahap ini" memasang kunci baru`
- **P324** (keputusan D4), kandidat tanpa catatan hidup, tanda `nobody`.
  Dicapai terutama sesudah root mengkarantina master lama di tengah promote
  terencana (P183, P312, panduan):
  `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master`
- **P325** (keputusan D3), kandidat, daftar nomor terpakai tidak terbaca:
  `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini`

- **P326** (revisi 4), kandidat, log pekerjaan (info), penggantian nomor:
  `catatan promote dari master lama %s berasal dari kunci promote sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan promote dilanjutkan sebagai promote baru`

P311 sampai P315 (bagian 2 rencana) tetap seperti revisi 2, di bagian 10.

## 10. Temuan Rendah AG-2 sampai AG-8 (bagian 2 rencana)

- **AG-2: dibangun.** `setReadOnly{on:false}` pada master mengambil
  `promoteMu`, lalu tanda buka-kunci (tanpa menunggu; dipegang sambungan lain
  menjadi **P311**: `tanda "sedang membuka kunci" di MySQL server ini dipegang sambungan lain (id %d): agent sedang membuka kunci promote-nya sendiri, atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: sudo dbpanel agent unlock-master`),
  lalu flock berkas kunci, membaca ulang kunci, dan `OpenWrites` pada sesi
  tanda. Tanpa kunci dan tanda bebas ia membuka seperti sekarang
  (`TestE2EMasterWithPersistedReadOnly` tetap lulus).
- **AG-3: tetap risiko tersisa.** Perbaikannya menyentuh setiap pemegang
  `promoteMu` dan mengubah perilaku panel di jalur gangguan. Akibatnya di
  rencana ini: antrean bisa menunda penjaga karantina (R3).
- **AG-4: dibangun (pertanyaan pemilik 2).** `listedVerdict` mendapat
  "master memuat transaksi sendiri". Bila tidak, replika dalam daftar yang
  bisa ditulis mempertahankan kunci, dengan **P312**:
  `replika %s terbaca bisa ditulis, dan master ini belum memuat transaksi sendiri, jadi tidak bisa dipastikan replika itu bukan master baru; kunci dipertahankan. Bila replika itu menjadi master lewat promote darurat, biarkan master ini terkunci dan karantina di server ini dengan: sudo dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu ("Kunci kembali" di halaman replikanya bila terdaftar di panel), atau, bila server itu sudah tidak dipakai, hapus dari daftar di server ini dengan: sudo dbpanel agent forget-replica <host>; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)`.
  Dari `unlockPromote` (**Buka kunci promote**) **P313**: kepala dan dua
  kalimat tengah P312, dengan `kunci tidak dibuka` sebagai ganti `kunci
  dipertahankan`, dan penutup `; sesudah itu tekan "Buka kunci promote" lagi`.
- **AG-5: dibangun.** `Pair` membuang karakter kontrol dan bidi dari teks
  galat panel dan `resp.Status`, dan memotongnya, seperti `agentText` panel.
- **AG-6: dibangun.** Bila `cliMySQLHost` gagal, `set-role master` dari
  `unassigned` menanyakan C5 dengan **P314** di depannya:
  `MySQL server ini tidak bisa diperiksa (%v), jadi tidak diketahui apakah ia masih mengikuti master lain.`
  `--ya` tetap melewati.
- **AG-7: dibangun.** Saat pin tidak terbaca, C2 diganti **P315**:
  `Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent set-role <peran>; jadikan master hanya bila server ini tidak mengikuti master lain.`
- **AG-8: dibangun.** Peringatan pesan rusak dari panel dibatasi seperti
  peringatan sibuk (`busyWarnEvery`, `internal/agent/session.go:104-128`).

## 11. Risiko tersisa

- **R1.** Kandidat dengan agent lama tetap terbuka terhadap AG-1 sampai
  diperbarui. Gerbang panel menahan pemakaian yang jujur.
- **R2.** Tanda yang tidak berhasil diganti `nobody` saat kunci berakhir dibuka
  tetap menyebut calon terakhir dengan nomornya. Bila master itu kemudian
  dibuat baca-saja dengan tangan, calon itu bisa naik sekali, hanya bila belum
  pernah memakai nomor itu.
- **R3.** Karantina tanpa agent M membaca calon kunci bisa ditulis, selagi MySQL M
  menyala dan tanpa restart sesudahnya, yang tidak bisa menulis `nobody`
  (pengangkatan gagal, agent M berhenti tepat sesudah menulis pin, putaran
  tertunda antrean AG-3, atau `set-role quarantined` root selagi MySQL
  menyala). Yang dibutuhkan penyerang: panel yang dibobol, kunci untuk A yang
  masih berdiri dengan A belum pernah membuka tulis, server lain sudah menjadi
  master, dan mengirim promote terencana ke A dalam detik-detik sebelum
  penjaga M menulis `nobody`.
- **R4.** Nomor terpakai ada di disk kandidat. Ini juga mencakup berkas catatan promote rusak yang dipindah root di keadaan 2 sampai 4 bagian 5.6. Bila direktori agent kandidat
  dihapus atau dipulihkan dari cadangan yang lebih tua dari promote-nya
  (pin lama, nomor itu belum tercatat), dan server itu replika yang dipin
  ke master lama yang dikarantina penjaganya di bawahnya, panel yang dibobol
  bisa membuatnya membuka tulis. Yang menghentikannya: M yang sudah dibangun
  ulang (`nobody`), M yang MySQL-nya sudah menyala ulang sejak karantina
  (P321), atau pin sumber yang menunjuk master lain. Yang tersisa butuh
  tindakan root pada disk agent dan M yang belum dibangun ulang atau
  dinyalakan ulang.
- **R5.** Pengangkatan sekejap (5.4), hanya di cabang yang langka.
- **R6.** AG-3 (bagian 10). AG-c18 kini tertutup.
- **R7.** Promote darurat membuka tulis bila master lama diam, tanpa membaca
  tanda. Promote darurat ke Y selagi promote terencana ke A setengah jalan dan
  M mati atau terputus berakhir dengan dua master. Sudah ada sebelum rencana
  ini dan di luar AG-1.

## 12. Verifikasi

Verifikasi bagian 1 (tanda kunci) berdiri sendiri; bagian 2 (AG-2 sampai
AG-8) punya daftarnya sendiri di akhir.

**Tugas pertama bagian 1: pengukuran pada mysqld 8.0.46 sungguhan, sebelum
kode apa pun.**

- **U-AG1-1:** `dbpanel_repl` membaca tandanya dengan `SHOW GRANTS FOR
  CURRENT_USER()`, juga dengan `ANSI_QUOTES` global dan
  `sql_quote_show_create=OFF`. Nama bertanda hubung 62 karakter tampil
  dikutip. **Bila gagal:** rencana berhenti; cadangannya (d), dan pemilik
  ditanya lagi.
- **U-AG1-2:** `dbpanel_repl` dan akun dump tidak bisa GRANT atau REVOKE
  tanda.
- **U-AG1-3:** GRANT dengan `sql_log_bin=0` tidak mengubah `gtid_executed`
  dan binary log. Ditolak dengan `super_read_only` ON; lolos dengan hanya
  `read_only` ON (akun admin) dan dengan pengangkatan.
- **U-AG1-4:** tanda bertahan melewati restart mysqld.
- **U-AG1-5:** `dbpanel_repl` membaca `@@global.init_file`, `Uptime` dan
  `UNIX_TIMESTAMP()`; `init_file` menyebut berkas kunci start sesudah MySQL
  menyala dengan baris itu, dan tetap sesudah baris itu dilepas tanpa
  restart; waktu nyala yang dihitung stabil dalam 2 detik selama MySQL
  menyala dan berubah sesudah restart. **Bila gagal:** pemeriksaan waktu
  nyala dan P321 dibuang, tanda tanpa `<nyala>`, R3 juga mencakup karantina
  dengan MySQL mati, dan pemilik diberi tahu.

**Unit bagian 1 (pelaksana palsu).**

- Pemilih menurut keadaan: setiap jalur (`lockedVerdict`, `verifyOldSource`,
  `recheckOldSource`, `ownWritesRecheck`, `openNoChannel`) dengan dan tanpa
  catatan hidup, untuk setiap tanda: kunci saya (nomor baru, terpakai, sama
  dengan catatan), kunci lain, `nobody`, tidak ada, dua tanda, tanda rusak,
  dua pembacaan berbeda, user lain, galat baca; `init_file` dengan dan tanpa
  kunci start; waktu nyala sama dan berbeda. Catatan tidak hidup:
  `OldSource` lain, `Promoted` lebih baru, peran bukan replika.
- Urutan D2: catatan ditulis, pembukaan gagal, promote dijalankan lagi: lolos
  di `lockedVerdict` dan `verifyOldSource`, P319 tidak muncul.
- `restore` sebelum pembukaan: tidak ada catatan, nomor tidak terpakai,
  Ulangi dengan kunci yang sama lolos.
- `ClearHoldAndPromoting` dari keempat pemanggilnya: nomor masuk daftar
  sebelum catatan terhapus; gagal menambah berarti catatan tetap.
- Daftar nomor terpakai: tidak ada (kosong), rusak (P325), tak terbaca (P325).
- S1: catatan promote terhapus, nomor terpakai, tanda kunci yang sama,
  `OldSource` sama dengan pin: P319.
- S2: pin karantina tanpa bit, tanda kunci A: penjaga menulis `nobody` pada
  putaran pertama; A tanpa catatan ditolak dengan P324.
- S4: `lock-master` dengan kunci kandidat yang sudah berdiri (tanda dan
  bendera tidak disentuh), dan dengan kunci kandidat yang muncul di antara
  dua genggaman flock (tanda kandidat tetap, keluar 1).
- S5: `openNoChannel` dengan tanda `nobody` dan catatan darurat: P264 utuh
  dengan P309.
- `markPromote`: `sql_log_bin=0`, GRANT tiap host, REVOKE tanda lain, periksa;
  pengangkatan hanya lewat `liftGate` dan hanya dengan `super_read_only` ON;
  pernyataan dengan batas waktu.
- `lockForPromote`: tanda dan berkas kunci dalam satu genggaman flock; tanpa
  berkas kunci dan tanpa `LockWrites` bila tanda gagal; nomor dan waktu nyala
  baru tiap kunci.
- `openUnderSign`, `unlock-master`, `lock-master`: `nobody` hanya tanpa kunci,
  di bawah flock.
- Karantina di setiap tempat pemanggilan: bit hanya dari `guardPromotedStep`;
  yang lain `nobody`; penjaga mengganti tanda kunci dan tanda rusak dengan
  `nobody` bila bit tidak ada atau tak terbaca, juga sesudah agent restart.
- `settleRebuilt` dan `set-role` dari `quarantined` menghapus bit; akhir
  bangun ulang menulis `nobody`.
- Penggantian nomor: lolos untuk catatan n, tanda kunci(saya,n2), baca-saja,
  tanpa transaksi sendiri (n masuk daftar sebelum catatan ditulis ulang, P326
  di log); tidak lolos dengan transaksi sendiri (P308), dengan bendera tidak
  ON, dengan M tak terbaca, dengan n2 terpakai (P319), dengan waktu nyala
  berbeda (P321); tulisan daftar atau catatan gagal: catatan lama tetap.
  Penyerang yang mengirim ulang promote lama dengan kunci lama tidak
  mendapat penggantian (tanda tidak menyebut nomor baru).
- Karantina panel: bit ditulis hanya dengan `lockedFor`, MySQL menyala, dan
  calon terbaca bisa ditulis di alamat kunci dengan uuid kunci; panel yang
  menyebut calon yang masih baca-saja, uuid lain, atau alamat lain mendapat
  `nobody`.
- P264, P304 sampai P310, P316 sampai P319, P321, P324 sampai P326 kata demi kata.
- Setiap pelaksana palsu promote yang ada berbalik ke "tanda kunci saya,
  nomor baru, tanpa kunci start" sebagai bawaan.

**mysqld sungguhan bagian 1 (rig yang ada, M, A, B).** Kedua varian ditolak;
promote ke A tuntas tanpa pengangkatan. Karantina dengan MySQL mati, lalu
P321 sebelum penjaga menulis `nobody`. Server bekas bangun ulang dipromote
lalu dikunci lagi tanpa restart: lolos. `lock-master` dan `unlock-master`
menulis `nobody`.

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
`e2e_replica_test.go`, `e2e_gate_test.go`. Test yang hari ini menuntaskan
lewat agent di baris 6 atau 7 bagian 6 diubah untuk menempuh jalan root yang
disebut teksnya, dan perubahan itu dicatat di laporan pelaksana.

**Ujung ke ujung baru bagian 1 (`e2e_5b3c_test.go`).** Varian 1 dan 2 (P304,
P324); S1 (P319); S2 (P324, lalu **Arahkan sekarang** sesudah promote darurat
lewat panel); S5 (P264, P134k, jalan root tuntas); master dengan tanda
dicabut (P305, lalu **Ulangi dari tahap ini** tuntas); urutan D2 (pembukaan
gagal sesudah catatan, promote dijalankan lagi, tuntas); baris 20 bagian 6
(Ulangi sesudah panel membuka kunci, tuntas lewat penggantian nomor); promote
biasa dengan karantina panel lebih dulu, lalu A dikunci lagi dan **Teruskan
promote** tuntas lewat agent.

**Bagian 2.** Unit: AG-2 urutan kunci, tanda dipegang (P311), kunci muncul di
antara; AG-4 di penjaga (P312) dan `unlockPromote` (P313); AG-5 sampai AG-8;
P311 sampai P315 kata demi kata. Ujung ke ujung: `TestE2EMasterWithPersistedReadOnly`
dan `e2e_oldmaster_test.go` tetap lulus.

**Tidak bisa dibuktikan di mesin ini:** biner agent lama yang asli, versi
MySQL lain, lompatan jam sungguhan, dan pengangkatan yang benar-benar disela
tulisan akun SUPER.

## 13. Pertanyaan untuk pemilik

**Jawaban pemilik (2026-12-10): "ya" untuk kedua pertanyaan.** Pemeriksaan
waktu nyala dibangun (dengan syarat U-AG1-5 lulus), dan AG-4 dibangun.

1. **Memakai waktu nyala MySQL master untuk menutup celah karantina saat
   MySQL mati.** Ini menggantikan usulan revisi 2 yang menuntut restart MySQL
   master sebelum promote dari server yang pernah dikarantina atau dibangun
   ulang. Tidak ada restart; harganya hanya penolakan sekali bila jam master
   melompat di tengah promote dari server seperti itu, yang selesai dengan
   **Ulangi dari tahap ini**. Saran: **ya**, bila U-AG1-5 lulus. Bila tidak
   dibangun: R3 juga mencakup master yang dikarantina selagi MySQL-nya mati;
   penyerang lalu butuh panel yang dibobol, kunci untuk A yang masih berdiri
   saat master mati, promote darurat ke server lain, dan pesan promote ke A
   dalam detik sesudah MySQL master menyala lagi (atau kapan saja, bila agent
   master tidak berjalan lagi).
2. **AG-4 dibangun.** Saran: **ya**. Tanpanya dua master masih mungkin
   (jarang). Harganya: di keadaan langka itu master menunggu keputusan
   operator, bukan membuka sendiri, dengan jalan keluar yang disebut teksnya.

## 14. Kesalahan pembangunan yang paling mungkin

1. **Aturan dipilih menurut tempat pemanggilan, bukan keadaan.** Misalnya
   `verifyOldSource` selalu memakai aturan pembukaan pertama, sehingga promote
   yang pembukaannya gagal sesudah catatan ditulis mendapat P319 saat
   dijalankan lagi. Tertangkap oleh: test urutan D2 (unit dan ujung ke
   ujung), dan tabel pemilih per jalur.
2. **Yang tak terbaca diperlakukan sebagai "tidak ada".** Daftar nomor
   terpakai yang rusak dibaca kosong, hasil `SHOW GRANTS` yang tidak cocok
   dengan bentuk tanda dibaca "tanpa tanda" (lalu diterima di penuntasan),
   atau bit karantina yang tak terbaca dibaca "dipertahankan". Tertangkap
   oleh: test daftar rusak (P325), tanda rusak (P307, termasuk di aturan
   penuntasan), dan bit rusak (penjaga menulis `nobody`).
3. **Urutan dan atomisitas.** Nomor disimpan sebagai tulisan terpisah sebelum
   catatan (kunci terbakar bila agent mati di antaranya), catatan ditulis
   sebelum pembacaan terakhir (kunci terbakar oleh `restore`), catatan dihapus
   sebelum nomornya masuk daftar, GRANT di luar flock berkas kunci atau tanpa
   batas waktu (menggantung di bawah flock), atau pengangkatan di luar
   `liftGate`. Tertangkap oleh: test kematian agent di setiap titik antara
   pembacaan terakhir dan pembukaan, test `restore` sebelum pembukaan, test
   `ClearHoldAndPromoting` gagal, test `lock-master` yang menyela dengan flock,
   test pernyataan yang menggantung (batas waktu habis menjadi P310, flock
   dilepas), dan test penjaga karantina yang memegang kunci pengangkatan.

## 15. Pembagian rencana dan yang diserahkan kepada pelaksana

- **Bagian 1** (rencana pertama): tanda, nomor, waktu nyala, aturan kandidat
  menurut keadaan, aturan master lama, karantina dan penjaganya, CLI
  `lock-master`/`unlock-master`, P264, P304 sampai P310, P316 sampai P319,
  P321, P324 sampai P326, README P318. Verifikasinya berdiri sendiri (bagian 12).
- **Bagian 2** (rencana kedua, sesudah bagian 1): AG-2, AG-4 sampai AG-8,
  P311 sampai P315.
- Diserahkan: nama fungsi pembantu; bentuk berkas daftar nomor dan bit
  karantina; cara memindahkan `writeOpeningMarker` sesudah pembacaan
  terakhir di setiap jalur; REVOKE per hak yang terbaca atau `REVOKE IF
  EXISTS`, selama hasilnya diperiksa dengan pembacaan ulang; cara CLI
  mengambil `liftGate`; cara mencocokkan `init_file` dengan nama berkas kunci
  start (nama berkas, bukan jalur lengkap); kalimat log agent (bahasa
  Inggris).
- Menjalankan `graphify update .` sesudah kode berubah.
