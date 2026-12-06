# Rencana 5b-3 bagian B: Tambahan Rancangan (lima temuan dari bagian A)

- Tanggal: 2026-12-06
- Status: rancangan, menunggu persetujuan pemilik. Belum ada kode yang diubah.
- Asal: ruling R42 sampai R44, R45 butir 1, R48, R50, R51, R53 sampai R56 dan
  butir Task 22 M-4 di `docs/superpowers/ledgers/2026-11-27-05b3a-ledger.md` dan
  `…-05b3a-deferred-minors.md`.
- Dibangun di atas: cabang bagian A pada `0fa2d3d`. Menambah, tidak mengganti,
  spek `2026-11-27-rencana-5b-3-sisa-audit-5b2-design.md` ("spek 5b-3"); teks
  T13, T14t dan T14u spek itu berubah (butir 2 dan 3).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`. Semua "hari ini" di bawah dibaca penulis dari
  kode pada `0fa2d3d`; tidak ada test yang dijalankan.

Bagian A selesai dan ditinjau. Selama pengerjaannya muncul lima keadaan yang
tidak dicakup spek 5b-3 dan butuh keputusan rancangan sebelum rencana bagian B
ditulis. Dokumen ini memberi satu saran per butir, dengan harga untuk operator
ditulis terang. Ukurannya tetap: tidak boleh ada dua master yang menerima
tulisan, data hilang atau bercabang, master baca-saja tanpa jalan keluar,
promote setengah jalan yang tidak bisa dituntaskan, atau teks yang salah.

## Ringkasan untuk pemilik

1. **Promote yang tidak terlihat master lama.** Bila server kandidat macet beberapa menit tepat sebelum menjadi master, master lama bisa membuka diri lagi lalu kandidat menyusul: dua master.
   Saran: kedua server memasang tanda kecil di MySQL-nya dan saling membacanya sebelum melangkah. Operator tidak mengerjakan apa pun.
2. **Replika yang "ditahan" tanpa jalan keluar.** Sesudah promote batal, agent sengaja tidak menjalankan replikasi dan hanya berkata "hubungi administrator"; padahal, menurut kode, tombol **Start replika** tetap tampil dan menjalankannya tanpa pemeriksaan.
   Saran: tombol itu menjadi jalan keluar resmi dan agent membandingkan dulu isi server dengan master; berbeda berarti **Resync ulang**; master tumbang berarti promote darurat ke server itu diterima. Harga: **Start replika** kadang ditolak, dengan sebabnya.
3. **"Ulangi" sesudah master dibuka dengan tangan.** Satu klik bisa memindahkan master ke server yang tertinggal dan meninggalkan tulisan terbaru.
   Saran: panel berhenti dan bertanya (dua tombol, kata sandi), dan satu perintah root baru di kandidat menggantikan lima langkah tangan di README. Harga: satu keputusan berkata sandi di keadaan langka.
4. **Persetujuan bangun ulang yang tidak berakhir** bila panel atau agent mati di tengah jalan.
   Saran: ditutup dengan dua perubahan kecil. Harga: root menjalankan `approve` sekali lagi sesudah kejadian itu.
5. **Master tetap terkunci karena kandidat memuat transaksi sendiri.** Promote terencana gagal sebelum dikirim; **Buka kunci promote** ditolak, "Ulangi" tidak tersedia, dan hari ini hanya perintah root yang membukanya.
   Saran: tombol bisa dibuat aman. Agent master membuktikan sendiri kandidat terkunci penuh dan tidak sedang dibuka; apakah transaksi itu diperlukan tidak bisa dibuktikan mesin, jadi operator yang memutuskan dengan kata sandi, dan transaksi itu tidak dihapus. Perintah root tetap untuk kandidat yang tidak terbaca. Harga: satu keputusan berkata sandi, dan replika itu harus di-Resync.

Urutan yang disarankan: butir 2, lalu 3 (memakai "tahan" butir 2), lalu 1, lalu 5 (memakai ketiganya), lalu 4. Semuanya hanya bisa diukur di MySQL 8.0.46.

## 1. Promote yang sedang berjalan tidak terlihat penjaga master lama (R45 butir 1)

### Fakta

- Kandidat: sisa waktu kunci diperiksa sekali, pada jamnya sendiri, minimal 2
  menit (`A/promote.go:53`, `:808-814`); lalu master lama dibaca (`:815`),
  catatan promote ditulis (`:602`, `A/promote_open.go:114`), `STOP REPLICA`
  (`:608`), dan `SET PERSIST read_only = OFF` dikirim
  (`A/promote_open.go:141`). Tidak ada pemeriksaan lagi di antara itu.
  Pernyataan yang sudah dikirim bisa baru diterapkan mysqld lama sesudahnya
  (`A/promote_open.go:19-21`).
- Master lama: penjaga jalan tiap 5 detik (`internal/agent/monitor/monitor.go:118`)
  dan diam sampai tenggat (`A/promote_lock.go:785`). Sesudah itu: kandidat tidak
  terbaca → kunci dipertahankan, baca lagi 1 menit kemudian (`:854-856`);
  kandidat terbaca kedua bendera ON → mulai jeda 60 detik (`:874-876`,
  `internal/proto/mysql.go:423`); terbaca begitu lagi sesudah jeda → replika
  dalam daftar dibaca, lalu master dibuka (`:877-929`). Yang dibaca hanya
  bendera dan set GTID (`A/peer.go:100-101`, satu `SELECT`).
- Sisa detik dihitung panel dari tenggat tersimpan dikurangi jam panel
  (`P/promote.go:712-716`); gerbang promote terencana menolak selisih jam di
  atas 30 detik (`P/gate.go:234`, `:452`).
- **Keadaan yang bermasalah.** Kandidat lolos pemeriksaan 2 menit. Agent-nya
  (proses dibekukan, disk tempat catatan ditulis macet) atau pernyataan
  pembukanya di dalam mysqld tertahan lebih dari sekitar 3 menit (2 menit + 60
  detik jeda, kurang selisih jam yang lolos gerbang), sementara MySQL kandidat
  tetap menjawab "baca-saja". Penjaga membaca dua kali, membuka master.
  Hambatan lepas, kandidat terbuka: dua master.

### Pendekatan

- **(a) Margin lebih panjang** (misalnya 10 menit). Murah, tetapi hanya
  memperkecil peluang; hambatan yang lebih lama tetap lolos. Tidak menutup.
- **(b) Pernyataan pembuka yang memeriksa jam sendiri** di dalam MySQL
  kandidat (`SET PERSIST read_only = IF(<belum lewat batas>, OFF, ON)`). Hanya
  kandidat yang berubah, jadi juga melindungi pasangan dengan master 0.2.0.
  Tetapi ia bersandar pada jam dinding kandidat (jam yang dimundurkan membuka
  lagi celahnya), pada urutan kerja dalam mysqld yang tidak didokumentasikan,
  dan belum terukur apakah `SET PERSIST` menerima ekspresi.
- **(c) Tanda niat dua sisi** (usul R45). Tiap sisi memasang *kunci bernama
  MySQL* (`GET_LOCK`): tanda yang dipegang satu sambungan MySQL dan hilang
  sendiri saat sambungan itu berakhir. Kandidat memasang tandanya lalu membaca
  tanda master; penjaga memasang tandanya lalu membaca tanda kandidat. Karena
  keduanya "pasang dulu, baru baca", paling sedikit satu melihat yang lain,
  berapa pun lama hambatan dan apa pun kata jam. Harganya: dua sisi harus versi
  baru; satu kolom lagi di pembacaan antarserver; akun MySQL mana pun bisa
  memegang nama itu (akibatnya menolak, bukan membuka).
- Satu sisi saja dari (c) (kandidat memasang, penjaga membaca) menutup celah
  hambatan tetapi tetap bersandar pada pemeriksaan 2 menit, yaitu pada jam.
  Sisi kedua hanya beberapa puluh baris; diambil.

### Saran

**(c).** Ia satu-satunya yang tidak bersandar pada jam atau pada lama hambatan,
dan operator tidak mengerjakan apa pun. Pemeriksaan 2 menit dan dua pembacaan
tetap berdiri sebagai lapis kedua. (b) tidak dibangun: pasangan versi campuran
memang ditolak panel sebelum promote dimulai (lihat Perilaku).

### Perilaku

Nama tetap: tanda buka-tulis `dbpanel_promote_open` (di kandidat), tanda
buka-kunci `dbpanel_promote_unlock` (di master). Perubahan panel hanya satu
ekor teks (D4).

1. **Kandidat**, di setiap jalur `mysql.promote` yang mengirim pernyataan
   pembuka tulis (`openWrites`, `openOwnWrites`): sambungan pembuka diambil
   lebih dulu; padanya `SELECT GET_LOCK('dbpanel_promote_open', 0)`. Bukan 1 →
   tidak ada yang dibuka, jalur batal yang ada (D1). Selagi tanda dipegang:
   pemeriksaan 2 menit, lalu pembacaan terakhir master lama, yang kini juga
   membaca `IS_USED_LOCK('dbpanel_promote_unlock')`; tidak NULL → batal (D2).
   `openOwnWrites`, yang hari ini tidak membaca ulang master lama, mendapat
   pembacaan itu. Promote darurat: probe terakhir seperti sekarang. Baru sesudah itu catatan
   promote, `STOP REPLICA`, pernyataan pembuka. Tanda dilepas hanya dengan
   menutup sambungan itu: sesudah `read_only` OFF, atau sesudah hasil
   pernyataan diketahui atau dipastikan (`settleOpen`) pada jalur batal.
2. **Pernyataan pembuka hanya dikirim pada sambungan yang memegang tanda**,
   tidak pernah diulang pada sambungan lain (ukur U3).
3. **Master**, pada saat penjaga hendak membuka (dua pembacaan sudah baik) dan
   di `mysql.unlockPromote`: satu sambungan diambil; padanya
   `GET_LOCK('dbpanel_promote_unlock', 0)`; bukan 1 → kunci dipertahankan
   putaran ini. Selagi tanda dipegang: kandidat dibaca (oleh penjaga: sekali
   lagi, sesudah dua pembacaannya) dan harus
   terjangkau, kedua bendera ON, tanpa transaksi sendiri, dan tanda buka-tulis
   NULL; lalu replika dalam daftar (yang tandanya dipegang dihitung "belum
   terbaca"). Kedua pernyataan pembuka master dikirim **pada sambungan itu**;
   berkas kunci dihapus; baru sambungan ditutup.
4. Setiap pembacaan kandidat oleh penjaga yang menemukan tanda buka-tulis:
   kunci dipertahankan, jeda diulang, baca lagi 1 menit kemudian, alasan D3.
5. Angka: `GET_LOCK` tidak pernah menunggu (0 detik). Tanda master dipegang
   paling lama satu putaran (pembacaan 5 detik masing-masing, pembukaan 10
   detik). Tanda kandidat dipegang biasanya di bawah satu detik; bila
   pernyataannya tertahan, selama itu juga, dan memang itu gunanya.
6. Kegagalan:
   - sambungan pemegang tanda kandidat mati sebelum pernyataan dikirim →
     pernyataan gagal sebagai "hasil tidak diketahui" → aturan `settleOpen`
     yang ada → baca-saja → batal;
   - agent kandidat mati: pernyataan yang sudah di mysqld tetap memegang tanda
     sampai selesai; saat menyala, `settleLeftOpenAtStart` seperti sekarang;
   - MySQL kandidat restart: tanda hilang bersama semua pernyataan; yang
     berlaku nilai tersimpan, dan aturan sekarang menanganinya (bisa ditulis →
     karantina; baca-saja → dua pembacaan);
   - agent atau MySQL master mati selagi memegang tanda: tanda hilang,
     pernyataan pembuka gagal (sambungannya mati), kunci tetap; sesudah agent
     restart penjaga tidak punya akun kandidat dan mempertahankan kunci
     (sekarang juga begitu);
   - sambungan asing memegang salah satu nama: promote batal atau kunci
     dipertahankan; teks menyebut id sambungannya; jalan keluar terakhir tetap
     `unlock-master` oleh root (C9).
7. **Versi campuran** (tidak ada yang rusak; tanda yang tidak dibaca siapa pun
   tidak berakibat):

   | Kandidat | Master | Perlindungan |
   |---|---|---|
   | baru | baru | celah tertutup |
   | baru | 0.2.0 | seperti hari ini (2 menit + dua pembacaan) |
   | 0.2.0 | baru | seperti hari ini |

   Panel menolak kandidat yang versi agentnya lain dari panel
   (`P/promote_view.go:301-302`) dan gerbang promote terencana memerahkan
   setiap server yang versinya lain (`P/gate.go:410-421`), jadi pasangan
   campuran tidak dimulai lewat panel.

### Teks baru

- D1, dari agent kandidat, sebab batal di log pekerjaan (tanda buka-tulis
  tidak didapat): `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id %s): perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini`
- D2, dari agent kandidat (tanda buka-kunci terbaca di master lama): `tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id %d): agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini`
- D3, dari agent master, alasan kunci dipertahankan dan penolakan
  `mysql.unlockPromote`: `kandidat %s (dibaca di %s) sedang membuka tulis, atau sambungan lain di MySQL-nya memegang tanda itu (id %d); kunci tidak dibuka`
  (untuk replika dalam daftar: kata "kandidat" diganti "replika").
- D4, ekor panel pada **Buka kunci promote** yang ditolak selagi `mysql.status`
  kandidat berkata "permintaan promote: ada" (menggantikan ekor T11 di keadaan
  itu, supaya `unlock-master` tidak disebut): `Promote masih berjalan di kandidat %s: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi.`

### Verifikasi

- Unit dengan pelaksana palsu: urutan "pasang, baru baca" di kedua sisi;
  pernyataan pembuka pada sambungan pemegang; D1 sampai D3 kata demi kata;
  agent palsu berperilaku 0.2.0 di tiap sisi.
- mysqld sungguhan (dua instance, rig yang ada): sesi samping memegang tanda
  kandidat → penjaga mempertahankan kunci lewat tenggat dan jeda, lalu membuka
  pada putaran sesudah tanda dilepas; sesi samping memegang tanda master →
  promote batal dengan D2 dan replikasi jalan lagi; sesi pemegang di-`KILL`
  sebelum pernyataan pembuka → tidak terbuka; U1 sampai U3.
- Ujung ke ujung: promote terencana yang ada tetap hijau.
- Tidak bisa dibuktikan di mesin ini: `SET PERSIST` yang benar-benar tertahan
  di dalam mysqld (hanya ditiru lewat sambungan uji dan pernyataan `SLEEP`);
  versi MySQL lain; biner agent 0.2.0 yang asli.

### Risiko tersisa

- Pasangan versi campuran: seperti hari ini.
- Promote darurat tidak membaca tanda master (master tidak terjangkau). Bila
  jaringan putus satu arah tepat saat penjaga membuka kunci lama, dua master
  masih mungkin; risiko ini sudah ada pada promote darurat.
- Akun MySQL mana pun yang memegang nama tanda bisa menahan pembukaan kunci
  atau promote (arah aman; jalan keluar root).
- `unlock-master` oleh root tetap melewati semua pemeriksaan.

## 2. Kandidat yang ditahan tanpa jalan keluar (R53 sampai R56)

### Fakta

- Saat promote batal, `restore` tidak menjalankan replikasi lagi bila master
  lama tidak terbaca, UUID server ini sendiri ada di `gtid_executed`, dan salah
  satu berlaku: (a) replikasi sudah berhenti saat promote mulai; (b) ada
  catatan promote dari percobaan sebelumnya; (c) pernyataan pembuka tulis
  sudah dikirim, termasuk yang dijawab galat dengan `read_only` masih ON (R55)
  (`A/promote.go:557-574`, `:635-665`; `A/promote_open.go:143-163`).
- Penahanan itu **tidak dicatat di mana pun**: yang tertinggal hanya replikasi
  yang berhenti dan, kadang, catatan promote. Teksnya berakhir "Jangan jalankan
  replikasi kembali sendiri; hubungi administrator MySQL" (`A/promote.go:677-682`).
- Panel menilainya "Berhenti dengan error" bila kode galat penerima masih ada,
  dan "Dihentikan di luar panel" bila tidak (`internal/panel/monitor/status.go:188-197`);
  keduanya ditolak sebagai kandidat (`P/promote_view.go:309-312`). T13 lalu
  menyuruh "Mulai promote darurat baru" (`P/promote_sent.go:217-218`), yang
  ditolak.
- **Tombol Start replika tampil di keadaan itu** (`internal/panel/web/handlers_mysql.go:1332-1337`:
  tampil bila status berhenti), tanpa kata sandi
  (`internal/panel/web/handlers_controls.go:88-90`),
  dan agent menjalankan `START REPLICA` tanpa melihat catatan promote atau
  membandingkan apa pun (`A/replication.go:127-145`, `:576-590`). Jadi satu
  klik, juga dari sesi curian, melakukan persis yang dilarang teks agent.
- MySQL menjalankan kanal replikasi sendiri saat start (komentar
  `A/promote.go:470-475`; R54), jadi restart MySQL atau reboot juga mengakhiri
  penahanan tanpa bukti.
- `mysql.repoint` sudah membandingkan set GTID replika dengan master baru
  sebelum menjalankan replikasi (`A/repoint.go:19-52`, langkah 3). Catatan
  promote tidak pernah dihapus di luar jalur promote.

### Pendekatan

- **(a) Perintah root** (`dbpanel agent …` di kandidat). Aman, tetapi
  menambah satu perjalanan ke terminal untuk hal yang bisa dibuktikan agent
  sendiri, dan tombol yang tidak aman tetap ada.
- **(b) Tombol baru "Lepas penahanan".** Bukti yang sama dengan (c), tetapi
  satu tombol lagi di samping **Start replika** yang tetap harus ditutup.
- **(c) Penahanan dicatat agent; Start replika menjadi jalan keluarnya.**
  Agent menolak menjalankan replikasi selama catatan itu ada, kecuali ia
  sendiri membuktikan server ini tidak memuat apa pun yang tidak ada di
  master. Tidak ada tombol atau perintah baru.

### Saran

**(c).** Buktinya satu untuk semua keadaan tahan: set GTID server ini seluruhnya
ada di master yang dibaca agent sendiri. Lolos: kembali mereplikasi. Tidak
lolos: bangun ulang. Master tumbang: promote darurat ke server ini aman, karena
menjadi master tidak membuang tulisannya sendiri.

### Perilaku

1. **Catatan tahan.** Saat `restore` menahan, agent menulis berkas (disinkron)
   berisi master lama, waktu dan sebabnya, sebelum mengembalikan teks. Juga
   ditulis oleh pembatalan butir 3. Laporan kesehatan dan `mysql.status`
   membawa field opsional "ditahan sejak".
2. **Selama catatan ada**, agent menolak setiap perintah yang menjalankan
   replikasi, kecuali jalur 3, 4 dan 5. Penjaga, tiap putaran (5 detik):
   replikasi yang berjalan (MySQL restart) dihentikan lagi.
3. **Bukti dan lepas** (`mysql.startReplica` dengan akun master dari panel,
   seperti `mysql.promote` menerima akun master lama; master harus sama dengan
   sumber yang dipin, dibaca di alamat tercatat). Syarat: master terbaca; kedua
   bendera server ini ON; tidak ada permintaan promote tertunda;
   `GTID_SUBTRACT(set server ini, set master)` kosong. Lolos → catatan tahan
   dan catatan promote dihapus, `START REPLICA`. Ada selisih → ditolak (D7).
   Master tidak terbaca → ditolak (D8). Tanpa akun (panel 0.2.0) → ditolak
   (D9). Kanal replikasi sudah tidak ada → ditolak (D26).
4. `mysql.repoint` sesudah replika lain dipromosikan: pemeriksaan yang ada
   itulah buktinya. Tanpa selisih → kedua catatan dihapus, replikasi jalan ke
   master baru; ada selisih → "Perlu dibangun ulang" seperti sekarang.
5. Promote lagi: logika agent tidak berubah. Berhasil → kedua catatan
   dihapus. Batal → `restore` memutuskan seperti sekarang: replikasi dijalankan
   (kedua catatan dihapus) atau ditahan lagi. Salinan penuh yang berhasil
   dimuat (**Resync ulang**) menghapus keduanya.
6. **Panel.** Status baru "Ditahan sesudah promote batal" menggantikan dua
   status di atas selama field itu ada (D5). Promote **darurat** menerima
   kandidat yang ditahan bila semua aturan lain lolos (aturan "paling
   mutakhir" yang ada tetap memilih); promote terencana menolaknya dengan D6.
   Dengan itu T13 benar.
7. Keputusan per keadaan tahan (sebab hanya mengubah penjelasan, bukan aturan):

   | Keadaan | Master terbaca, tanpa selisih | Master terbaca, ada selisih | Master tumbang |
   |---|---|---|---|
   | (a) replikasi sudah berhenti saat mulai | **Start replika** | **Resync ulang** | promote darurat ke server ini; atau sesudah replika lain dipromosikan: butir 4 |
   | (b) catatan promote lama | sama | sama | sama |
   | (c) pembuka tulis terkirim, termasuk jawaban galat (R55) | sama | sama | sama |

8. Versi campuran. Agent baru, panel 0.2.0: penahanan ditegakkan; **Start
   replika** dijawab D9; **Resync ulang** bekerja. Panel baru, agent 0.2.0:
   tidak ada catatan maupun field; semuanya seperti hari ini.

### Teks baru

- D5, status dan kalimat di halaman replika (kalimat "Jalan keluarnya" hanya
  selagi server itu tidak punya pekerjaan berjalan): `Ditahan sesudah promote batal` / `Promote ke server ini dibatalkan pada %s. Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri. Jalan keluarnya: "Start replika" (agent membandingkan dulu isi server ini dengan master dan menolak bila berbeda); bila master tumbang, Promote darurat dari halaman master; atau "Resync ulang" selagi master menyala.`
- D6, alasan di daftar kandidat promote terencana: `Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu`
- D7, dari agent: `server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: "Resync ulang" di halaman replika ini`
- D8, dari agent: `master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau`
- D9, dari agent: `replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan "Resync ulang"`
- D10, kalimat penutup `textOldUnread` (menggantikan "Jangan jalankan replikasi
  kembali sendiri; hubungi administrator MySQL, …"): `Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel`
- D11, flash sesudah bukti lolos: `Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi.`
- D12, baris log pekerjaan yang membetulkan "seperti sebelum promote"
  (`A/promote.go:653-654`): `master lama %s tidak bisa dibaca (%s); server ini tidak bisa ditulis selama promote ini, jadi replikasi dijalankan`
- D26, dari agent (kanal replikasi sudah dihapus promote yang dibatalkan): `server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. Salin ulang server ini dari master: "Resync ulang" di halaman replika ini`

### Verifikasi

- Unit agent: catatan ditulis di tiap keadaan (a), (b), (c); matriks butir 3;
  penjaga menghentikan replikasi yang jalan sendiri; teks kata demi kata.
- mysqld sungguhan: ditahan → restart mysqld → replikasi berhenti lagi dalam
  satu putaran; bukti lolos; satu transaksi sendiri disisipkan → D7; repoint
  pada server yang ditahan.
- Unit panel: status, kelayakan kandidat per mode, akun dikirim.
- Ujung ke ujung: promote darurat batal dengan master tidak terbaca → ditahan
  → promote darurat baru dari halaman master berhasil.
- Lebih dulu, sebagai test regresi: **Start replika** pada kandidat yang
  ditahan hari ini memang menjalankan replikasi (U5).

### Risiko tersisa

- Sesudah MySQL restart, replikasi bisa menerapkan beberapa transaksi master
  sebelum penjaga menghentikannya (paling lama satu putaran). Buktinya tidak
  terpengaruh: transaksi sendiri tetap terlihat di set GTID.
- Tulisan tanpa GTID (sesi berhak tinggi dengan `sql_log_bin=0`) tidak terlihat
  oleh bukti ini, sama seperti oleh pemeriksaan yang ada.
- Server yang ditahan, masternya tidak terbaca, dan tidak hendak dipromosikan:
  menunggu master, atau replika lain dipromosikan.
- Tidak dicakup: promote darurat yang sudah lewat titik tak kembali, lalu
  kandidatnya kembali ke kedua bendera ON (catatan deferred-minors Task 20a).

## 3. "Ulangi" sesudah jalan keluar root, dan kelemahan T14t (R48, R50, R51)

### Fakta

- "Ulangi" pada promote yang perintahnya terkirim membaca kandidat; `read_only`
  OFF → langsung dicatat lewat titik tak kembali dan diteruskan, tanpa kata
  sandi dan tanpa melihat master lama (`P/promote_sent.go:164-168`,
  `:359-370`; sama di `P/promote.go:1002-1005`).
- Langkah berikutnya mengkarantina master lama. Agent master lama hanya
  memeriksa bahwa master baru bisa ditulis dan memuat transaksinya; ia tidak
  memeriksa apakah dirinya sendiri sedang dipakai dan memuat tulisan yang lebih
  baru (`A/quarantine.go:20-34`).
- T14t memberi `unlock-master` dengan syarat "MySQL-nya terbaca baca-saja di
  server kandidat itu sendiri, atau host-nya mati" (`P/promote_sent.go:232-234`).
  README menambalnya dengan lima langkah tangan dan satu paragraf peringatan
  (`README.md:1694-1769`); halaman pekerjaan tidak memperingatkan apa pun.
- Panel sudah menyimpan satu bukti: "kunci promote terbukti sudah tidak ada:
  master melapor bisa ditulis" (`P/promote_lockrecord.go:26-28`).
- **Keadaan yang bermasalah.** Promote terencana terkirim; host kandidat mati
  sesudah `read_only` OFF tersimpan. Penjaga mempertahankan kunci. Root
  menjalankan `unlock-master` ("host-nya mati"); aplikasi menulis ke master
  lagi. Host kandidat menyala, MySQL-nya bisa ditulis. Siapa pun menekan
  "Ulangi": promote diteruskan, master dikarantina, tulisan sejak dibuka
  tertinggal dan aplikasi terhenti.
- Dua kelemahan T14t: satu pembacaan baca-saja tidak membuktikan kandidat
  tidak akan terbuka (pekerjaan promote atau pernyataannya masih bisa
  berjalan); dan "host mati" tidak mencakup host yang mati sesudah terbuka.

### Pendekatan

- **(a) Peringatan saja** di halaman pekerjaan. Murah; tidak menghentikan
  klik, juga klik dari sesi curian.
- **(b) Penjaga di "Ulangi"**: bila master lama terbukti dibuka sesudah
  perintah dikirim dan kandidat juga bisa ditulis, panel tidak memilih sendiri;
  dua tindakan berkata sandi. T14t menunjuk langkah di Panduan.
- **(c) = (b) + perintah root `cancel-promote` di kandidat**, yang membuat
  syarat T14t *benar* alih-alih dinilai orang: memastikan tidak ada pembukaan
  yang berjalan, kedua bendera ON, dan pekerjaan promote yang sedang berjalan
  tidak akan membuka. Menggantikan langkah 1 sampai 3 dan 5 README.
- Penolakan di agent master (`mysql.quarantine`) ditimbang dan dibuang: agent
  tidak bisa membedakan master yang dibuka root dari master lama yang hidup
  lagi sesudah promote darurat, yang justru harus segera dikarantina.

### Saran

**(c).** Bagian (b) yang mencegah data tertinggal; bagian perintah root
mengurangi pekerjaan operator dan menghapus syarat yang tidak bisa dibuktikan.
Untuk host yang benar-benar mati tidak ada perintah yang bisa dijalankan;
penjaga (b) yang menangkapnya saat host itu kembali. Harganya ditulis terang:
bila ternyata kandidatlah master yang benar, menuntaskan promote kini butuh
satu keputusan berkata sandi, bukan satu klik, dan sampai keputusan itu kedua
server tetap bisa ditulis. Ini menyimpang dari aturan spek 5b-3 "sesudah
kandidat bisa ditulis tidak pernah ditahan", hanya di keadaan ini.

### Perilaku

1. **Bukti "master lama dibuka sesudah dikirim"**, disimpan di keadaan
   pekerjaan dan tidak pernah dihapus: untuk promote terencana, laporan
   langsung atau pembacaan langsung master lama dengan `read_only` OFF sesudah
   waktu kirim, atau catatan kunci yang dihapus oleh laporan seperti itu. Untuk
   promote darurat: hanya bila ekor T14u pernah berlaku (master lama kembali
   terkunci) dan kemudian terbaca `read_only` OFF. Promote darurat biasa
   (master lama mati selagi bisa ditulis) tidak pernah mendapat bukti ini dan
   berjalan seperti sekarang.
2. **Di "Ulangi" dan di jalur gagal**, saat kandidat terbaca bisa ditulis:
   panel membaca master lama (10 detik). Tidak ada bukti dan master lama
   baca-saja atau tidak terbaca → seperti sekarang. Ada bukti, atau master lama
   terbaca bisa ditulis pada promote terencana → titik tak kembali **tidak**
   dicatat, tidak ada yang dikirim, pekerjaan tetap "selesai sebagian", jawaban
   D14 dengan dua tindakan.
3. Karantina tertunda untuk promosi yang titik tak kembalinya dicatat lewat
   pembacaan kandidat memakai aturan yang sama pada laporan langsung pertama
   master lama: bisa ditulis dan belum ada pilihan → tidak dikirim, D14.
4. **Tindakan "Batalkan promote"** (kata sandi setiap kali). Panel mengirim
   kunci-lagi ke kandidat; agent, bila ada catatan promote dan `read_only` OFF:
   `STOP REPLICA`, kedua bendera ON tersimpan, catatan tahan (butir 2). Lalu
   pekerjaan dan promosinya digagalkan (D17). Kandidat selanjutnya mengikuti
   butir 2. Bila agent kandidat sudah menuntaskan promote di sisinya (pin
   master, kanal replikasi dihapus), lognya D27 dan jalannya `set-role replica`
   lalu **Resync ulang** (ukur U8).
5. **Tindakan "Teruskan promote"** (kata sandi setiap kali, satu centang):
   pilihan disimpan, titik tak kembali dicatat, promote berjalan seperti
   sekarang. Keduanya diaudit.
6. Kalimat bukti di D14 dihitung dari set GTID kedua server bila keduanya
   terbaca: hanya master lama yang memuat transaksi lebih; hanya kandidat;
   keduanya; atau belum bisa dibandingkan.
7. **`sudo dbpanel agent cancel-promote`** (di kandidat, tanpa pertanyaan,
   tidak mengubah MySQL): mengambil tanda buka-tulis butir 1 dengan sesinya
   sendiri; tidak dapat → D20. Selagi memegangnya: membaca bendera; `1 1` →
   menulis *cap batal* (berkas berisi waktu) lalu mencetak D19; lainnya → D21
   atau D22; MySQL tidak menjawab → D23. Pekerjaan `mysql.promote` yang
   dimulai **sebelum** cap itu membacanya sesudah mengambil tanda dan batal
   (D24); promote yang dimulai sesudahnya adalah keputusan baru lewat panel dan
   tidak terpengaruh.
8. T14t dan T14u diganti D18 dan D18u. Peringatan D13 tampil di halaman
   pekerjaan dan halaman master selama bukti butir 1 ada dan pekerjaannya
   belum lewat titik tak kembali.
9. Versi campuran: butir 1 sampai 6 hanya panel dan bekerja dengan agent
   0.2.0 (kunci-lagi biasa, tanpa catatan tahan). `cancel-promote` butuh agent
   baru di kandidat; pada agent 0.2.0 perintah itu tidak ada dan langkah README
   yang sekarang tetap berlaku (README menyebut keduanya).

### Teks baru

- D13, peringatan: `Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s.`
- D14, jawaban "Ulangi": `Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s (kandidat, dibuka oleh promote ini). Panel tidak memilih sendiri dan tidak mengubah apa pun. %s Pilih salah satu tindakan di bawah.`
  Kalimat bukti: D14a `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak membuang data.` · D14b sama dengan `"Teruskan promote"` · D14c `Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data.` · D14d `Isi kedua server belum bisa dibandingkan.`
- D15, tombol dan dialog: `Batalkan promote: kunci lagi %s` / `Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan; master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.`
- D16, tombol, dialog dan centang: `Teruskan promote ke %s` / `Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / `Saya mengerti aplikasi yang masih menulis ke %s akan terhenti.`
- D17, log sesudah batal: `Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.`
- D27, D17 untuk kandidat yang sudah dipin master: `Promote ini dibatalkan atas pilihan %s: %s dikunci lagi. Master tetap %s. Server %s sudah dipin sebagai master oleh promote itu; untuk memakainya lagi sebagai replika, jalankan di server itu: sudo dbpanel agent set-role replica, lalu tekan "Resync ulang" di halaman replikanya.`
- D18, menggantikan T14t: `Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali, jalan keluarnya dua perintah root, dalam urutan ini. (1) Di server kandidat: sudo dbpanel agent cancel-promote, dan lanjut hanya bila perintah itu berkata aman; bila host kandidat mati sama sekali, lewati langkah ini. (2) Di server master: sudo dbpanel agent unlock-master. Bila host kandidat yang mati kelak menyala lagi: jangan arahkan aplikasi ke sana, dan buka pekerjaan promote ini lebih dulu.`
- D18u, menggantikan T14u: kalimat pertama T14u, lalu `Bila kandidat promote darurat ini tidak akan kembali: jalankan sudo dbpanel agent cancel-promote di server kandidat promote darurat ini dan di server kandidat promote terencana sebelumnya (lewati server yang host-nya mati sama sekali), lanjut hanya bila keduanya berkata aman, lalu di server master lama: sudo dbpanel agent unlock-master. Bila host yang mati kelak menyala lagi: buka pekerjaan promote ini lebih dulu.`
- D19, keluaran CLI: `Server ini baca-saja dan tidak sedang membuka tulis. Pekerjaan promote yang masih berjalan di agent server ini, bila ada, tidak akan membuka tulis. Aman: sekarang jalankan di server master lama: sudo dbpanel agent unlock-master`
- D20: `MySQL server ini sedang menjalankan perintah pembuka tulis dari promote, atau sambungan lain memegang tandanya (id %d). Jangan buka master lama. Jalankan perintah ini lagi sebentar lagi; bila tetap begini, mulai ulang MySQL server ini lalu jalankan perintah ini lagi.`
- D21: `Server ini sudah bisa ditulis (read_only mati): promote sudah membukanya. Jangan buka master lama. Sesudah agent server ini tersambung ke panel, tekan "Ulangi dari tahap ini" pada pekerjaan promote itu.`
- D22: `Server ini terkunci untuk aplikasi saja (read_only aktif, super_read_only mati), jadi belum pasti. Jangan buka master lama. Mulai ulang MySQL server ini lalu jalankan perintah ini lagi.`
- D23: `MySQL server ini tidak menjawab, jadi keadaannya belum diketahui. Jangan buka master lama. Nyalakan MySQL server ini lalu jalankan perintah ini lagi.`
- D24, dari agent, sebab batal: `promote ini dibatalkan dengan perintah root cancel-promote di server ini (%s); tulis tidak dibuka`

### Verifikasi

- Unit panel (agent palsu): matriks butir 2 untuk kedua jenis promote; bukti
  tersimpan lintas restart panel; kedua tindakan menolak tanpa token; promote
  darurat biasa dengan master lama bisa ditulis tetap diteruskan tanpa
  pertanyaan; karantina tertunda (butir 3); D13 sampai D18u.
- Unit agent dan mysqld sungguhan: `cancel-promote` di lima keadaan; pekerjaan
  promote yang ditahan di titik uji, cap ditulis, pekerjaan batal dengan D24;
  kunci-lagi pada kandidat terbuka menulis catatan tahan.
- Ujung ke ujung: promote terencana, mysqld kandidat dimatikan sesudah
  terbuka, `unlock-master` di master, tulis ke master, kandidat dinyalakan,
  "Ulangi" → D14; "Batalkan promote" → master tetap, kandidat ditahan.
- Tidak bisa dibuktikan di sini: host yang sungguh mati; `systemctl`.

### Risiko tersisa

- Saat host kandidat yang sudah terbuka menyala, dua server memang bisa
  ditulis sampai operator memilih; panel menandainya, tetapi aplikasi yang
  diarahkan orang ke server itu tidak dicegah. Keputusan berkata sandi
  memperpanjang keadaan itu selama operator belum memilih.
- Root yang melewati `cancel-promote` padahal host kandidat hidup: seperti
  sekarang, dengan pertanyaan C9.
- Bila panel tidak pernah melihat master lama bisa ditulis sebelum karantina
  dikirim (agent master terputus terus), butir 3 bergantung pada laporan
  pertama saat tersambung.
- Panel yang dibobol tetap bisa mengkarantina master lama begitu kandidat bisa
  ditulis (sudah begitu sekarang).

## 4. Persetujuan bangun ulang yang tidak diakhiri (Task 22 M-4)

### Fakta

- Persetujuan root berlaku 24 jam (`A/rebuild_approval.go:25`). Agent
  mengakhirinya sendiri hanya saat pekerjaan salin berakhir gagal
  (`A/snapshot.go:70-79`, `A/strict.go:235-251`); panel memintanya berakhir
  hanya di jalur gagal dan batal (`P/approval.go:319-350`).
- Saat panel menyala lagi, pekerjaan yang terpotong digagalkan tanpa
  permintaan itu (`P/runner.go:1398-1456`). Bila agent mati di tengah salinan,
  akhiran di agent tidak jalan, dan bila ia masih mati saat panel meminta,
  panel hanya mencatat T21b.
- **Keadaan yang bermasalah.** Sesudah salah satu kejadian itu, "Ulangi" atau
  bangun ulang baru (keduanya berkata sandi), atau panel yang dibobol, bisa
  membuang lagi data master lama itu sampai 24 jam tanpa `approve` baru.
  Sumbernya tetap sumber yang disetujui root.

### Pendekatan

- **(a) Biarkan sebagai risiko tertulis.** Kerugiannya kecil (data yang sama,
  sumber yang sama, kata sandi tetap diminta), dan T21b sudah menyebut
  `approve batal`. Tetapi aturan "satu persetujuan, satu percobaan" (R-203)
  tidak ditepati, dan operator harus ingat menjalankan perintah itu.
- **(b) Tutup di kedua ujung**, tanpa mekanisme baru: agent membuang
  persetujuan yang sudah dipakai saat ia menyala; panel mencatat utang
  "akhiri persetujuan" dan membayarnya.
- **(c) Satu persetujuan untuk satu pekerjaan salin**, ditegakkan agent.
  Paling ketat, tetapi belum diketahui berapa pekerjaan salin dalam satu
  percobaan dan perintah pembersihan mana yang masih harus lolos.

### Saran

**(b).** Kecil, dan harganya untuk operator sama dengan yang sudah disetujui
untuk bangun ulang yang gagal: satu `approve` lagi.

### Perilaku

1. Agent mencatat "dipakai sejak" di berkas persetujuan saat perintah
   terlindung pertama lolos (bila gagal dicatat, perintah itu ditolak). Saat
   agent menyala: persetujuan yang sudah dipakai dihapus bersama permintaannya.
   Dasarnya: pekerjaan agent tidak bertahan melewati restart agent, jadi
   percobaan yang memakainya sudah berakhir.
2. Akhiran pekerjaan salin hanya menghapus persetujuan yang berlaku saat
   pekerjaan itu mulai (menutup M-2: pekerjaan lama tidak menghapus persetujuan
   baru).
3. Panel: saat menggagalkan bangun ulang master lama karena restart, dan
   setiap kali permintaan akhiri tidak dijawab "berakhir", ia menyimpan utang
   di keadaan pekerjaan dan mencatat D25 atau T21b. Utang dibayar pada yang
   pertama terjadi: agent itu tersambung; "Ulangi" pekerjaan itu; bangun ulang
   baru server itu. Selama belum terbayar, dua yang terakhir tidak mengirim
   perintah terlindung. Terbayar → T21 (atau P14 pada pekerjaan yang
   dibatalkan).
4. Versi campuran: agent 0.2.0 tidak mengenal permintaan itu → T21b seperti
   sekarang, utang dihapus. Panel 0.2.0 dengan agent baru: butir 1 dan 2 tetap
   bekerja.

### Teks baru

- D25, log pekerjaan saat panel menyala lagi: `Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri persetujuan root begitu agent itu tersambung.`
- T21, P14 dan T21b dipakai apa adanya.

### Verifikasi

- Unit agent: tanda "dipakai" ditulis sekali; agent menyala dengan persetujuan
  terpakai → berkas hilang; yang belum dipakai tetap; akhiran tidak menghapus
  persetujuan yang lebih baru.
- Unit panel: restart di tengah bangun ulang → utang, dibayar di tiga
  kesempatan; "Ulangi" tidak mengirim perintah terlindung sebelum terbayar.
- Ujung ke ujung: panel dimatikan di tengah salinan → dinyalakan → "Ulangi"
  berhenti di "menunggu persetujuan" dengan kode baru.

### Risiko tersisa

- Persetujuan yang belum pernah dipakai tetap hidup sampai 24 jam (spek 5b-3
  bagian 8).
- Panel yang dibobol tidak ditahan selama percobaan berjalan (sudah tertulis).
- Agent restart di antara dua langkah percobaan yang sehat: satu `approve` lagi.

## 5. Master terkunci karena kandidat memuat transaksi sendiri (R42 sampai R44)

### Fakta

- `mysql.unlockPromote` menolak membuka kunci bila kandidat memuat transaksi
  yang tidak ada di master, **juga saat kandidat terbaca kedua bendera ON**
  (`A/promote_lock.go:604-613`); penjaga mempertahankan kunci dengan alasan
  yang sama (`:838-851`). Teksnya menyuruh ke administrator dan perintah root
  (`A/flags.go:116-132`; R42).
- Promote yang gagal sebelum dikirim, atau terbukti tidak mengubah apa pun,
  meminta kunci dibuka (`P/promote.go:1011-1026`, `:1062-1088`). Ditolak →
  log T17, yang berkata agent master membuka sendiri pada tenggat dan "tekan
  Buka kunci promote untuk mencoba lagi" (`P/promote_unlock.go:92-94`):
  keduanya tidak terjadi di keadaan ini.
- Selama catatan kunci berdiri: "Ulangi" disembunyikan dan ditolak (T12b,
  `P/promote_unlock.go:659-665`, `P/promote.go:1712-1727`), promote terencana
  baru ditolak (T12c, `P/promote_unlock.go:81-82`), dan **Resync ulang**
  kandidat ditolak (T15b, `P/promote_unlock.go:77-79`, `:192-201`). Jadi jalan keluar butir 2 ("ada selisih → Resync ulang") buntu
  selagi master terkunci untuk kandidat itu.
- **Buka kunci promote** tanpa kata sandi (`P/promote_unlock.go:21-23`).
  Kalimat agent dipotong 300 karakter di halaman itu (`P/agenttext.go:58-61`),
  dan ekor panel menyebut `unlock-master` dengan syarat lain, tanpa "transaksi
  itu tidak diperlukan" (`P/promote_unlock.go:47-48`).
- `unlock-master` tidak memeriksa kandidat sama sekali; ia bertanya "ya"
  (`internal/agent/cli.go:979-1011`).
- Jalan tanpa kehilangan sudah ada di agent kandidat: memuat transaksi sendiri,
  sudah memuat semua isi master lama, master lama terkunci → kandidat dibuka
  sebagai master (`A/promote.go:405-411`). Jalan itu tidak tercapai dari
  keadaan ini: "Ulangi" ditolak, dan agent master menolak kunci kedua
  (`A/promote_lock.go:183-188`). Pembaruan kunci untuk kandidat yang sama
  pernah dibangun (`f236a43`) dan dicabut (`0bcc1dd`, R44).
- Asal keadaannya: panel menolak kandidat seperti itu saat promote dimulai,
  dari laporan (`P/promote_view.go:319-320`); jadi transaksinya muncul
  sesudah itu, atau berasal dari pembuka tulis promote yang sama yang lalu
  dibatalkan (butir 2). Yang kedua bisa berupa tulisan aplikasi.

### Pendekatan

- **(a) Perintah root tetap satu-satunya jalan.** Syaratnya dinilai orang,
  perintahnya tidak memeriksa apa pun, dan master rumah sakit baca-saja sampai
  administrator datang.
- **(b) Tombol "Buka master" dengan bukti.** Soal "dua master" dibuktikan
  agent master sendiri; soal "transaksi itu diperlukan atau tidak" diputuskan
  operator dengan kata sandi, dan tidak ada yang dihapus.
- **(c) = (b) + "Teruskan promote"** selagi kandidat memuat semua isi master:
  jalan tanpa kehilangan, lewat pembaruan kunci `f236a43`.

### Saran

**(c); bagian "Teruskan promote" boleh ditunda pemilik.** Tombol bisa aman
karena dua pertanyaannya terpisah. *Dua master*: terbukti oleh mesin, lebih
kuat daripada perintah root yang tidak memeriksa. *Data*: tidak terbukti oleh
mesin mana pun; tetapi membuka master tidak menghapus transaksi kandidat, dan
panel menunjukkan angkanya serta pilihan yang tidak membuang data bila ada.
Buktinya sama dengan butir 2, satu perbandingan set GTID oleh agent sendiri:
selisih kosong → boleh mereplikasi lagi (butir 2); ada selisih → kandidat
ditahan, dan master dibuka hanya untuk set kandidat yang persis disetujui.
Perintah root tetap untuk kandidat yang tidak terbaca: di sana tidak ada yang
bisa dibuktikan.

### Perilaku

1. **Kotak keputusan** di halaman pekerjaan menggantikan T12b dan tombol
   **Buka kunci promote** selagi: promote terencana gagal atau dibatalkan,
   tidak terkirim, catatan kuncinya berdiri, dan pembacaan langsung panel
   menunjukkan kandidat kedua bendera ON dengan transaksi yang tidak ada di
   master. Isinya D28 dengan kalimat bukti dari kedua set GTID. Selagi
   pembacaan itu tidak berhasil, halaman tetap seperti sekarang.
2. **Tindakan "Buka master"** (kata sandi setiap kali, satu centang, diaudit):
   - Panel meminta agent kandidat **menahan**: agent menolak bila ada pekerjaan
     atau permintaan promote yang berjalan, atau benderanya tidak keduanya ON
     (D33); mengambil tanda buka-tulis butir 1; menulis cap batal (butir 3) dan
     catatan tahan (butir 2); `STOP REPLICA`; menjawab set GTID-nya.
   - Panel mengirim `mysql.unlockPromote` dengan field baru: set GTID kandidat
     yang disetujui. Agent master, selagi memegang tanda buka-kunci butir 1:
     kandidat terbaca, kedua bendera ON, tanda buka-tulis NULL, dan set GTID
     kandidat **sama persis** dengan yang disetujui (tidak sama → D32); replika
     terdaftar dibaca seperti sekarang; lalu membuka. Tanpa field itu:
     ditolak seperti sekarang.
   - Agent master menolak → kandidat tetap ditahan dan kotak tetap tampil.
     Membuka → panel mencatat kunci terbuka (D31). Kandidat mengikuti butir 2:
     **Start replika** dijawab D7, jalannya **Resync ulang** (kini tidak lagi
     ditolak T15b), dengan D34 di dialognya.
3. **Tindakan "Teruskan promote"** (kata sandi; hanya ditawarkan selagi
   kandidat memuat semua isi master): "Ulangi" pekerjaan itu dengan catatan
   kunci berdiri. Agent master memperbarui kunci untuk kandidat yang sama
   (`f236a43`: pemeriksaan kunci pertama, tenggat tidak pernah maju, baca-saja
   tidak pernah diangkat). Sesudah itu langkah yang ada; agent kandidat sendiri
   yang memutuskan membuka (Fakta). Ditolak lagi → kotak ini lagi.
4. Penjaga tidak berubah: ia tidak pernah membuka sendiri selagi kandidat
   memuat transaksi sendiri. Teks agent (`textOwnAdmin`) juga tidak berubah,
   karena benar di semua pasangan versi; panel baru yang menambahkan kotaknya.
   T17 di keadaan ini diganti D35. Penolakan **Buka kunci promote** menampilkan
   kalimat agent dengan batas baris log, bukan 300 karakter, supaya syarat
   perintah root tidak terpotong.
5. Versi campuran. Agent master atau kandidat 0.2.0, atau butir 1 belum ada di
   salah satunya: kotak diganti D36 (perbarui agent, atau perintah root dengan
   syaratnya). Panel 0.2.0: tidak pernah mengirim field itu.

### Teks baru

- D28, kotak: `Master %s tetap terkunci: kandidat %s memuat %d transaksi yang tidak ada di master. Panel tidak memilih sendiri dan tidak mengubah apa pun. %s`
  Kalimat bukti: D28a `%s sudah memuat semua isi master: "Teruskan promote" tidak membuang data; "Buka master" meninggalkan transaksi itu di %s.` · D28b `%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.`
- D29, tombol, dialog dan centang: `Buka master %s; tinggalkan transaksi %s` / `Buka master %s lagi? Aplikasi bisa menulis ke sana lagi. %d transaksi yang hanya ada di %s tidak ikut ke master: tetap tersimpan di %s sampai server itu di-Resync. Sesudah master dibuka, promote ke %s tidak bisa lagi dituntaskan, dan replikasinya ditahan.` / `Saya mengerti %d transaksi itu tidak ada di master.`
- D30, tombol dan dialog: `Teruskan promote ke %s` / `Teruskan promote ke %s? %s menjadi master beserta %d transaksinya sendiri; %s menjadi master lama. Tidak ada data yang ditinggalkan.`
- D31, log: `Kunci master %s dibuka atas pilihan %s. %d transaksi yang hanya ada di %s tidak ikut ke master dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya.`
- D32, dari agent master: `isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. Buka pekerjaan promote itu lagi dan periksa angkanya`
- D33, dari agent kandidat: `server ini tidak ditahan: %s. Kunci master tidak dibuka` dengan sebab `pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir` · `server ini tidak terkunci penuh (%s); tekan "Kunci kembali" di halaman replikanya dulu` · D1
- D34, tambahan dialog **Resync ulang** pada server yang ditahan: `Server ini memuat %d transaksi yang tidak ada di master; Resync menghapusnya.` (set tidak terbaca: `Server ini mungkin memuat transaksi yang tidak ada di master; Resync menghapusnya.`)
- D35, log menggantikan T17 di keadaan ini: `Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini.`
- D36, pengganti kotak bila agent salah satu server terlalu lama: `Kandidat %s memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri.`

### Verifikasi

- Lebih dulu, test regresi keadaan hari ini (U9).
- Unit agent master: matriks field × bendera kandidat × tanda × set sama atau
  berbeda; tanpa field tetap ditolak. Unit agent kandidat: menahan di tiap
  sebab D33; menahan dua kali tidak mengubah apa pun.
- mysqld sungguhan: kandidat diberi satu transaksi sendiri, master dikunci →
  "Buka master" membuka; satu transaksi lagi disisipkan di antara persetujuan
  dan perintah → D32, master tetap terkunci.
- Unit panel: kotak hanya di keadaan butir 1; kedua tindakan menolak tanpa
  token; D28a dan D28b; D36 di tiap pasangan versi.
- Ujung ke ujung: promote terencana dihentikan di "Replika mengejar" dengan
  transaksi sendiri di kandidat → kotak → "Buka master" → master bisa ditulis,
  kandidat "Ditahan", **Resync ulang** berjalan. Jalur "Teruskan promote":
  kandidat menjadi master dan transaksinya ada di sana.

### Risiko tersisa

- Operator bisa memilih "Buka master" padahal transaksi kandidat itu tulisan
  aplikasi. Tidak ada yang dihapus sampai **Resync ulang** (D34), tetapi
  mengambilnya sesudah itu pekerjaan administrator.
- Panel yang dibobol bisa mengirim field itu tanpa persetujuan siapa pun:
  master terbuka di samping kandidat yang terbukti terkunci. Tidak ada dua
  master; persetujuannya yang hilang.
- Kandidat tidak terbaca, atau agent 0.2.0: tetap perintah root dengan syarat
  yang dinilai orang (R42 tetap berlaku untuk keadaan itu; penyimpangan spek
  yang masih butuh persetujuan pemilik).
- Bila "Teruskan promote" ditunda: di keadaan D28a pun, jalan tanpa kehilangan
  hanya lewat administrator; D28a lalu berkata begitu.

## Yang diserahkan kepada pelaksana

- Nama berkas, field, kunci JSON dan fungsi; letak konstanta nama tanda; bentuk
  catatan tahan, cap batal dan tanda "dipakai".
- Bentuk "Start replika dengan bukti": parameter opsional pada
  `mysql.startReplica` atau perintah sendiri. Artinya tidak diserahkan (butir
  2, Perilaku 3).
- Daftar lengkap perintah agent yang menjalankan replikasi dan harus tunduk
  pada catatan tahan (yang terlihat: `A/replication.go:568`, `:587`, `:788`;
  `A/repoint.go:198`, `:233`; `A/promote.go:579`).
- Di mana tepatnya D13 dan dua tindakan butir 3 ditampilkan; nama status baru.
- Pembagian task. Butir 2 sebelum butir 3; `cancel-promote` sesudah butir 1;
  butir 5 sesudah butir 1, 2 dan 3.
- Butir 5: bentuk perintah "tahan" di agent kandidat dan nama field di
  `mysql.unlockPromote`; dari mana panel membaca kedua set GTID untuk kotaknya;
  cara membawa kembali `f236a43` (dipetik atau ditulis ulang).
- README dan Panduan: "Ulangi promote" keadaan 2 ditulis ulang di sekitar
  `cancel-promote` (langkah lama tetap untuk agent 0.2.0); bagian "Keamanan"
  mendapat risiko tersisa kelima butir.

## Yang belum diketahui dan harus diukur

Semua pada mysqld 8.0.46 sungguhan, sebelum kode butirnya ditulis.

- **U1.** `GET_LOCK` dan `IS_USED_LOCK` bekerja selagi kedua bendera ON, dan
  akun replikasi yang dipakai membaca server lain boleh memanggil
  `IS_USED_LOCK`. *Berhenti dan lapor bila tidak:* butir 1 tidak bisa dibangun
  seperti ini.
- **U2.** Tanda tidak pernah lepas selagi pernyataan sesinya masih bisa
  berakibat: klien diputus di tengah pernyataan; `KILL QUERY`; `KILL`.
  *Berhenti bila tanda bisa hilang lebih dulu:* protokolnya bukan bukti.
- **U3.** Sesudah sesi pemegang mati, pernyataan berikutnya pada sambungan
  tersemat (`*sql.Conn`) gagal dan tidak pernah terkirim lewat sesi lain.
  *Bila bisa terkirim:* syarat pemegang dimasukkan ke pernyataannya sendiri
  (`… = IF(IS_USED_LOCK(…) = CONNECTION_ID(), OFF, ON)`) sesudah terukur
  diterima `SET PERSIST`; bila itu pun tidak, berhenti dan lapor.
- **U4.** Apakah `SET PERSIST read_only = OFF` yang tertahan di dalam mysqld
  bisa ditiru di test. Bila tidak, laporan butir 1 menyebutnya belum terbukti.
- **U5.** Hari ini: **Start replika** tampil dan berjalan pada kandidat yang
  ditahan; replikasi jalan sendiri sesudah mysqld restart. *Bila salah satu
  tidak terjadi:* Fakta butir 2 salah di titik itu; lapor sebelum membangun.
- **U6.** Kunci-lagi (`mysql.setReadOnly` on) pada kandidat yang terbuka dengan
  catatan promote: diterima agent hari ini, dan "Ulangi" sesudahnya menilai
  "tidak terjadi". *Bila ditolak:* tindakan "Batalkan promote" butuh perintah
  agent sendiri; lapor.
- **U7.** Apakah pekerjaan salin memeriksa lagi persetujuan selagi berjalan.
  *Bila ya:* utang butir 4 dibayar baru sesudah pekerjaan agent itu berakhir.
- **U8.** Kandidat yang agentnya sudah menuntaskan promote (pin master, kanal
  dihapus) lalu dikunci lagi: apakah `set-role replica` disusul **Resync
  ulang** benar-benar mengembalikannya sebagai replika. *Bila tidak ada jalan
  tanpa administrator:* "Batalkan promote" hanya ditawarkan selagi pin kandidat
  masih replika, D14 berkata begitu, dan keadaan sisanya dilaporkan.
- **U9.** Hari ini: promote terencana tidak terkirim dengan kandidat kedua
  bendera ON yang memuat transaksi sendiri → **Buka kunci promote** ditolak,
  "Ulangi" tidak tersedia, **Resync ulang** kandidat ditolak. *Bila salah satu
  tidak terjadi:* Fakta butir 5 salah di titik itu; lapor sebelum membangun.
- **U10.** Apakah "Ulangi" promote terencana yang tidak terkirim menolak
  kandidat "Mempunyai transaksi di luar master" di pemeriksaan ulangnya, dan
  apakah `f236a43` masih bisa dibawa ke kode sekarang dengan testnya hijau.
  *Bila "Ulangi" menolak:* tindakan "Teruskan promote" melewati satu aturan
  itu saja, tertulis. *Bila pembaruan kunci tidak bisa dibawa:* "Teruskan
  promote" ditunda, D28a diubah, dan dilaporkan.
