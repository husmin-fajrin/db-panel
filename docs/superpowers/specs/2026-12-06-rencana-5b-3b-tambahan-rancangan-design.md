# Rencana 5b-3 bagian B: Tambahan Rancangan (lima temuan dari bagian A)

- Tanggal: 2026-12-06
- Status: rancangan **revisi 4, siap diajukan ke pemilik**, sesudah dua
  tinjauan (tinjauan rancangan dan pertanyaan pelaksana) dan tiga periksa
  ulang (N1 sampai N3 atas revisi 1, R1 sampai R3 atas revisi 2, S1 dan S2
  atas revisi 3). Sejak revisi 3 **butir 3 diperkecil**: yang meringankan
  pekerjaan operator ditunda (bagian "Ditunda ke rencana berikutnya"). Belum
  ada kode butir-butir ini yang ditulis. Jawaban atas tiap temuan ada di
  bagian terakhir.
- Asal: ruling R42 sampai R44, R45 butir 1, R48, R50, R51, R53 sampai R56 dan
  butir Task 22 M-4 di `docs/superpowers/ledgers/2026-11-27-05b3a-ledger.md` dan
  `…-05b3a-deferred-minors.md`.
- Dibangun di atas: cabang bagian A pada `0fa2d3d`. Menambah, tidak mengganti,
  spek `2026-11-27-rencana-5b-3-sisa-audit-5b2-design.md` ("spek 5b-3"). Teks
  T13, T14t dan T14u spek itu tidak berubah; satu aturan bagian A berubah:
  kapan titik tak kembali dicatat (butir 3, Perilaku 2).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`. Semua "hari ini" di bawah dibaca penulis dari
  kode pada `0fa2d3d` (untuk revisi 1: pohon kerja pada `7011542`; revisi 2:
  `a2c87d8`; revisi 3: `c6298ad`; revisi 4: `7bef737`; berkas-berkas yang
  dikutip tidak berubah);
  tidak ada test yang dijalankan.

Bagian A selesai dan ditinjau. Selama pengerjaannya muncul lima keadaan yang
tidak dicakup spek 5b-3 dan butuh keputusan rancangan sebelum rencana bagian B
ditulis. Dokumen ini memberi satu saran per butir, dengan harga untuk operator
ditulis terang. Ukurannya tetap: tidak boleh ada dua master yang menerima
tulisan, data hilang atau bercabang, master baca-saja tanpa jalan keluar,
promote setengah jalan yang tidak bisa dituntaskan, atau teks yang salah.

## Ringkasan untuk pemilik

Lima keadaan langka di sekitar promote (mengganti server utama) dan bangun ulang masih bisa berakhir buruk atau buntu. Dokumen ini menutup kelimanya. Tiga hal butuh keputusan pemilik; isi dokumen ditulis untuk jawaban yang disarankan.

Di ringkasan ini "master" berarti server utama yang dipakai aplikasi, "calon master" server yang sedang dijadikan master baru, dan "replika" server salinan.

**Tiga pertanyaan untuk pemilik**

1. **Seberapa besar butir 3 dibangun.** Butir 3 menyangkut promote yang terhenti di tengah, sesudah calon master sudah mulai menerima tulisan.
   - A, bentuk kecil. Panel mengerjakan dua hal. Pertama: promote yang terhenti bisa diselesaikan dari panel, juga bila calon master baru hidup lagi berjam-jam kemudian (hari ini promote seperti itu buntu). Selagi master lama tidak menerima tulisan, tombol "Ulangi" menuntaskannya; bila master lama terbaca dipakai lagi, pengguna menuntaskan atau membatalkannya dengan kata sandi. Kedua: bila panel membaca master lama sudah dipakai lagi, atau pernah melihatnya dibuka lagi, panel berhenti dan bertanya dengan kata sandi (hari ini ia meneruskan diam-diam). Yang tetap seperti hari ini: bila master lama tidak terbaca dan panel tidak pernah melihatnya dibuka, "Ulangi" meneruskan tanpa bertanya. Yang tetap dikerjakan administrator dengan tangan, seperti hari ini: membuka master lama selagi calon master tidak kembali (lima langkah di Panduan); kembali ke master lama yang sudah terkunci atau dikarantina; dan beberapa keadaan langka tanpa tombol, yang didaftar di "Risiko tersisa" butir 3.
   - B, bentuk penuh seperti revisi 2. Lima langkah itu menjadi satu perintah, dan promote bisa dibatalkan dari panel di lebih banyak keadaan. Harganya: lebih banyak mesin baru di bagian produk yang paling berbahaya. Di mesin baru itu tiga putaran tinjauan masing-masing menemukan lubang serius baru; bentuk ini butuh satu revisi dan satu periksa ulang lagi.
   - Saran: **A**, karena A menutup kedua akhir buruk yang menjadi asal butir ini: promote yang buntu, dan promote yang diteruskan diam-diam di samping master lama yang dipakai lagi. Yang tersisa sama dengan hari ini atau dijaga lebih ketat, dan didaftar di "Risiko tersisa" butir 3. Tiga lubang serius yang ditemukan tinjauan di bagian yang dibangun sudah ditutup, masing-masing di putarannya; bagian yang ditunda menghasilkan lubang serius baru di tiap putaran, empat seluruhnya. Keringanan yang ditunda bisa menyusul di rencana berikutnya.
   - Pilihan perancang di dalam A, bukan pertanyaan: bila kedua server sama-sama menerima tulisan dan tidak terbukti promote dari panel yang membuka calon master, hanya "Batalkan promote" yang ditawarkan. Alasannya: tindakan itu tidak menghapus data dan berakhir dengan tepat satu server yang menerima tulisan.
2. **Master mati, dan satu-satunya replika yang terdaftar di panel adalah server yang "ditahan"** (replikasinya dihentikan sesudah promote yang batal, jadi isinya tertinggal dari master). Hari ini panel menolak promote darurat ke server seperti itu, jadi pengguna tidak punya tombol apa pun.
   - A: promote darurat ke server itu diizinkan, hanya bila tidak ada replika lain yang terdaftar di panel. Tidak dihitung: replika yang sudah ditandai "Perlu dibangun ulang", dan master lama yang masih dikarantina. Sebelum menekan, pengguna melihat sejak kapan server itu tertinggal dan, bila ada, berapa transaksi yang hanya ada di sana. Risikonya: isinya tidak sama dengan master yang mati. Harganya: selagi replika lain masih terdaftar tetapi sedang tidak tersambung, tombol itu tidak ada sampai replika itu tersambung lagi atau dilepas dari panel. Ini sengaja: replika itu mungkin memuat data yang lebih baru, dan tidak boleh tertimpa.
   - B: tetap ditolak. Layar menyebut perintah untuk administrator di server itu. Harganya: tidak ada database sampai administrator datang.
   - Saran: **A**, karena server itu satu-satunya salinan yang masih ada; menolaknya tidak menyelamatkan data apa pun.
3. **Butir 5: tombol "Teruskan promote" dibangun atau tidak.** Tombol itu menjadikan calon master sebagai master beserta transaksinya sendiri, selagi ia memuat semua isi master.
   - A: dibangun. Ini satu-satunya pilihan di kotak itu yang tidak meninggalkan data.
   - B: tidak dibangun. Hanya ada "Buka master"; bila transaksi calon master diperlukan, pengguna harus memanggil administrator.
   - Saran: **A**, karena tanpa tombol itu jalan yang tidak kehilangan data hanya bisa ditempuh administrator.

**Lima butir, satu kalimat masing-masing**

1. Promote yang tidak terlihat master lama: kedua server memasang tanda kecil dan saling membacanya sebelum melangkah. Pengguna tidak mengerjakan apa pun.
2. Replika yang "ditahan" tanpa jalan keluar: tombol Start replika menjadi jalan keluarnya, dan isi server dibandingkan dulu dengan master; berbeda berarti Resync ulang. Harganya: Start replika kadang ditolak, dengan sebabnya.
3. Promote yang terhenti sesudah calon master terbuka: bisa diselesaikan dari panel, dan bila panel membaca master lama sudah dipakai lagi ia berhenti dan bertanya dengan kata sandi. Harganya: di keadaan itu menuntaskan menjadi satu keputusan, bukan satu klik; promote hanya bisa dibatalkan dari panel selagi master lama menerima tulisan; dan membuka master lama selagi calon master tidak kembali tetap lima langkah tangan administrator.
4. Persetujuan bangun ulang yang tidak berakhir: ditutup. Harganya: satu persetujuan lagi di server itu sesudah kejadiannya.
5. Master tetap terkunci karena calon master memuat transaksi sendiri: kotak pilihan dengan kata sandi menggantikan perintah administrator, dan tidak ada data yang dihapus. Harganya: satu keputusan, dan replika itu harus di-Resync.

Urutan pengerjaan yang disarankan: butir 2, 1, 5, 3, 4. Semuanya hanya bisa diukur di MySQL 8.0.46.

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
  atas 30 detik (`P/gate.go:234`, `:452`). Kandidat menghitung akhir kunci dari
  saat permintaan *diterima* (`A/promote.go:137`, `:180-184`), jadi permintaan
  yang dibaca agent terlambat tetap lolos pemeriksaan 2 menit.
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
  baru; satu pernyataan lagi di pembacaan antarserver; akun MySQL mana pun bisa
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

0. **Aturan urutan, kedua sisi.** Tanda sisi lain dibaca dengan pernyataannya
   sendiri, **sebelum** bendera, pada sambungan yang sama. Dengan bendera lebih
   dulu, seluruh buka-dan-lepas sisi lain bisa jatuh di antara dua pembacaan
   dan keduanya lolos. Sambungan pemegang tanda adalah sambungan khusus: sesi
   MySQL-nya benar-benar berakhir saat ditutup, tidak kembali ke kumpulan
   sambungan (hari ini `Close` hanya mengembalikannya, `A/promote_open.go:139`;
   ukur U3).
1. **Kandidat**, di setiap jalur `mysql.promote` yang mengirim pernyataan
   pembuka tulis (`openWrites`, `openOwnWrites`): sambungan pembuka diambil
   lebih dulu; padanya `SELECT GET_LOCK('dbpanel_promote_open', 0)`. Bukan 1 →
   tidak ada yang dibuka, jalur batal yang ada (D1). Selagi tanda dipegang:
   pemeriksaan 2 menit (hanya `openWrites`:
   `openOwnWrites` tidak punya pemeriksaan itu dan tidak mendapatkannya, R41);
   lalu pembacaan terakhir master lama: dulu
   `SELECT IS_USED_LOCK('dbpanel_promote_unlock')`, tidak NULL → batal (D2);
   baru bendera dan set GTID. `openOwnWrites`, yang hari ini tidak membaca
   ulang master lama, mendapat pembacaan itu. Promote darurat: probe terakhir
   seperti sekarang. Baru sesudah itu catatan promote, `STOP REPLICA`,
   pernyataan pembuka. Tanda dilepas hanya dengan menutup sambungan itu:
   sesudah `read_only` OFF, atau sesudah hasil pernyataan diketahui atau
   dipastikan (`settleOpen`) pada jalur batal.
2. **Pernyataan pembuka hanya dikirim pada sambungan yang memegang tanda**,
   tidak pernah diulang pada sambungan lain (ukur U3). Sambungan pengganti
   untuk pernyataan kedua sesudah hasil pertama dipastikan
   (`A/promote_open.go:169`) mengambil tanda dulu.
3. **Master**, pada saat penjaga hendak membuka (dua pembacaan sudah baik) dan
   di `mysql.unlockPromote`: satu sambungan diambil; padanya
   `GET_LOCK('dbpanel_promote_unlock', 0)`; bukan 1 → kunci dipertahankan
   putaran ini. Selagi tanda dipegang: kandidat dibaca (oleh penjaga: sekali
   lagi, sesudah dua pembacaannya) dan harus terjangkau, tanda buka-tulis NULL
   (dibaca dulu), kedua bendera ON, dan tanpa transaksi sendiri; lalu replika
   dalam daftar (yang tandanya dipegang dihitung "belum
   terbaca"). Kedua pernyataan pembuka master dikirim **pada sambungan itu**;
   berkas kunci dihapus; baru sambungan ditutup. Kunci mencatat `server_uuid`
   kandidat saat dipasang; pembacaan yang dijawab server ber-uuid lain dihitung
   "tidak terbaca".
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
  itu, supaya `unlock-master` tidak disebut): `Promote masih berjalan di kandidat %s: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi. Bila sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu tekan lagi.`

### Verifikasi

- Unit dengan pelaksana palsu: urutan "pasang, baru baca" di kedua sisi, dan
  "tanda dulu, baru bendera": sisi lain yang membuka dan melepas tandanya di
  antara dua pembacaan harus tetap terlihat;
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
  atau promote, juga promote darurat (arah aman; jalan keluar root). Ini baris
  baru untuk tabel "Yang bisa menahan operator saat gangguan" di spek 5b-3
  bagian 2.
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
- Panel menolak kandidat yang memuat transaksi di luar master di kedua mode;
  di mode darurat hanya transaksi ber-UUID master yang tidak dihitung
  (`P/promote_view.go:319-320`, `:440-449`).
- Pekerjaan promote menjalankan penerap relay log sendiri
  (`A/promote.go:860-863`) tanpa memegang kunci yang dipakai penjaga
  (`promoteMu` tidak diambil di `A/promote.go`), dan gagal bila penerap itu
  berhenti (`:922-923`).
- Tiga langkah muat data mengunci lagi replika dengan `mysql.setReadOnly` on,
  perintah yang sama dengan tombol **Kunci kembali**
  (`P/create_replica.go:694`, `:814`, `:895`; `P/controls.go:60`).
- Agent 0.2.0 tidak pernah menahan: saat batal ia selalu menghapus catatan
  promote dan menjalankan replikasi (dibaca di `8caee75`,
  `A/promote.go:336-349`). Penahanan hanya ada di agent bagian A, yang belum
  dirilis.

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
lolos: bangun ulang. Master tumbang: promote darurat, dan layar berkata terang
bahwa server yang ditahan tidak menerima apa pun sejak ditahan.

Pertanyaan pemilik 2 dijawab A di bawah. *Bila dijawab B:* pelonggaran di
Perilaku 6 tidak dibangun: server yang ditahan tidak pernah menjadi kandidat
promote darurat, seperti replika yang berhenti hari ini; baris tabel "master
tumbang, tidak ada replika lain yang terdaftar" dan D5c berkata tidak ada
tombol dan menyebut perintah root yang sama dengan D5k.

### Perilaku

1. **Catatan tahan** (berkas disinkron: master lama, waktu, sebab). Ditulis:
   - saat `restore` menahan, sebelum teksnya dikembalikan;
   - oleh *perintah tahan* (butir 5, Perilaku 2; dipakai juga butir 3);
   - oleh `mysql.setReadOnly` on pada server berpin replika yang `read_only`-nya
     OFF **dan** punya catatan promote. Tanpa catatan promote tidak: langkah
     muat data memakai perintah yang sama (Fakta);
   - saat agent menyala dan menemukan: pin replika, catatan promote, replikasi
     berhenti, kedua bendera ON. Ini menangkap server yang ditahan agent bagian
     A sebelum pembaruan, dan agent yang mati di antara menahan dan mencatat.

   Setiap penulisan catatan tahan menghapus tanda "terbuka" di catatan promote
   (butir 3). Laporan kesehatan dan `mysql.status` membawa field opsional
   "ditahan sejak". Saat `set-role` oleh root atau pelepasan peran mengubah
   pin server ini dari replika, catatan tahan dan catatan promote dihapus:
   server yang menjadi master lewat jalan root D5k tidak membawa keduanya.
   Promote yang berhasil menghapus keduanya di akhir langkahnya sendiri
   (Perilaku 5); catatan tahan pada server berpin bukan replika juga dihapus
   saat agent menyala.
2. **Selama catatan ada**, agent menolak setiap perintah yang menjalankan
   replikasi, kecuali jalur 3, 4 dan 5. Penjaga, tiap putaran (5 detik),
   menghentikan lagi replikasi yang berjalan (MySQL restart), **kecuali selagi
   ada permintaan promote di agent ini**: promote menjalankan penerap relay log
   sendiri (Fakta).
3. **Bukti dan lepas** (`mysql.startReplica` dengan akun master dari panel,
   seperti `mysql.promote` menerima akun master lama; master harus sama dengan
   sumber yang dipin, dibaca di alamat tercatat; dijalankan di bawah kunci
   penjaga). Syarat dan penolakannya: master terbaca (tidak → D8); kedua
   bendera server ini ON (tidak → D40); tidak ada permintaan promote (ada →
   D41); `GTID_SUBTRACT(set server ini, set master)` kosong (tidak → D7); akun
   dikirim (panel 0.2.0 tidak → D9); kanal replikasi ada (tidak → D26). Lolos →
   catatan tahan dan catatan promote dihapus, `START REPLICA`.
4. `mysql.repoint` sesudah replika lain dipromosikan: pemeriksaan yang ada
   itulah buktinya. Tanpa selisih → kedua catatan dihapus, replikasi jalan ke
   master baru; ada selisih → "Perlu dibangun ulang" seperti sekarang.
5. Promote lagi: logika agent tidak berubah. Berhasil → kedua catatan
   dihapus. Batal → `restore` memutuskan seperti sekarang: replikasi dijalankan
   (kedua catatan dihapus) atau ditahan lagi. Salinan penuh yang berhasil
   dimuat (**Resync ulang**) menghapus keduanya.
6. **Panel.** Status baru "Ditahan sesudah promote batal" menggantikan dua
   status di atas selama field itu ada, dan tetap memicu peringatan "replika
   berhenti" yang ada. Promote terencana menolak kandidat yang ditahan (D6).
   Hari ini replika yang berhenti tidak pernah menjadi kandidat, di mode mana
   pun (`P/promote_view.go:307-312`). Satu pelonggaran baru, dan hanya ini:
   promote **darurat** menerima server yang ditahan **bila tidak ada replika
   lain yang terdaftar di topologi itu**, dengan atau tanpa transaksi
   sendiri. Dua aturan tidak berlaku baginya: "berhenti" (ia memang ditahan)
   dan "memuat transaksi di luar master"; semua aturan lain tetap (agent
   tersambung dan versinya sama, laporan segar, MySQL menjawab).

   Yang dihitung "replika lain": setiap baris replika topologi itu selain
   server ini, apa pun keadaan agent, laporan atau replikasinya, kecuali yang
   isinya memang sudah diputuskan akan diganti: yang berstatus "Perlu dibangun
   ulang" (`internal/panel/store/topologies.go:83`), dan master lama yang
   masih dikarantina, yang juga tidak bisa dilepas
   (`internal/panel/web/handlers_mysql.go:1348-1351`). Ukurannya sengaja bukan
   "layak": replika yang agent-nya sedang terputus atau laporannya basi
   dihitung tidak layak (`P/promote_view.go:299-300`, `:315-316`), padahal
   bisa memuat salinan yang lebih mutakhir daripada server yang ditahan, yang
   tidak menerima apa pun sejak ditahan. Dengan ukuran "layak", server yang
   ditahan bisa dipromosikan di sampingnya dan salinan itu kemudian ditimpa
   bangun ulang, dengan atau tanpa transaksi sendiri di server yang ditahan
   (R3).

   Harganya: selagi replika lain terdaftar tetapi tidak bisa dipakai, server
   yang ditahan tidak punya tombol promote; alasannya D47, yang menyebut dua
   jalan: membuat replika lain itu layak (alasannya ada di barisnya sendiri),
   atau, bila server itu sudah tidak ada atau tidak bisa diperbaiki,
   melepasnya dari panel dengan **Lepas replika** yang ada: tombol itu tampil
   selama server itu tidak punya pekerjaan berjalan, meminta konfirmasi dan
   nama server, dan dalam mode tanpa menghentikan replikasi tidak mengirim apa
   pun ke agent server itu (`internal/panel/web/handlers_mysql.go:1342`,
   `internal/panel/web/handlers_controls.go:275-295`, `P/controls.go:115-146`;
   ukur U14). Aturan "paling mutakhir" tidak disentuh, karena pelonggaran
   hanya berlaku saat kandidat itu satu-satunya baris. Dialog promote darurat
   untuk kandidat yang ditahan menampilkan D42.
7. Jalan keluar per keadaan (sebab (a), (b), (c) hanya mengubah penjelasan):

   | Keadaan server yang ditahan | Jalan keluar | Kalimat D5 |
   |---|---|---|
   | master terbaca, tanpa selisih | **Start replika** | D5a |
   | master terbaca, ada selisih, master tidak terkunci untuk server ini | **Resync ulang** (dialognya D34) | D5a |
   | master terkunci oleh promote ke server ini | pekerjaan promote itu: **Buka kunci promote**, atau kotak butir 5 | D5b |
   | master tumbang, ada replika lain yang terdaftar dan layak | promote darurat ke replika itu; server ini lalu mengikuti master baru lewat Perilaku 4, atau "Perlu dibangun ulang" bila memuat transaksi sendiri | D5c |
   | master tumbang, ada replika lain yang terdaftar tetapi tidak layak | membuat replika itu layak, lalu promote darurat ke sana; atau **Lepas replika** pada server yang sudah tidak ada atau tidak bisa diperbaiki, lalu baris berikut (alasan D47 di daftar kandidat) | D5c |
   | master tumbang, tidak ada replika lain yang terdaftar | promote darurat ke server ini (pelonggaran Perilaku 6) | D5c |
   | kanal replikasi sudah tidak ada | **Resync ulang**; master tumbang: perintah root | D5k |

8. Versi campuran. Agent baru, panel 0.2.0: penahanan ditegakkan; **Start
   replika** dijawab D9; **Resync ulang** bekerja. Panel baru, agent 0.2.0:
   tidak ada catatan maupun field, dan agent itu memang tidak pernah menahan
   (Fakta); semuanya seperti hari ini.

### Teks baru

- D5, status dan kalimat di halaman replika: `Ditahan sesudah promote batal` / `Promote ke server ini dibatalkan pada %s. Sejak itu server ini tidak menerima data dari master. Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri. %s`
  Kalimat jalan keluar, dipilih panel dari keadaan yang dibacanya sendiri
  (tabel Perilaku 7); selagi server itu punya pekerjaan berjalan: tidak ada.
  - D5a: `Jalan keluarnya: "Start replika". Agent membandingkan dulu isi server ini dengan master; bila berbeda ia menolak, dan jalannya "Resync ulang".`
  - D5b: `Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote %s.`
  - D5c: `Master tidak tersambung. Bila master hidup lagi: "Start replika". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak %s tidak ikut.`
  - D5k: `Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: "Resync ulang". Bila master mati, hubungi administrator MySQL: server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master.`
- D6, alasan di daftar kandidat promote terencana: `Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu`
- D7, dari agent: `server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: "Resync ulang" di halaman replika ini. Bila "Resync ulang" ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu`
- D8, dari agent: `master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau`
- D9, dari agent: `replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan "Resync ulang"`
- D10, kalimat penutup `textOldUnread` (menggantikan "Jangan jalankan replikasi
  kembali sendiri; hubungi administrator MySQL, …"): `Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel`
- D11, flash sesudah bukti lolos: `Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi.`
- D12, baris log pekerjaan yang membetulkan "seperti sebelum promote"
  (`A/promote.go:653-654`): `master lama %s tidak bisa dibaca (%s); server ini tidak bisa ditulis selama promote ini, jadi replikasi dijalankan`
- D26, dari agent (kanal replikasi sudah dihapus promote yang dibatalkan): `server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. Salin ulang server ini dari master: "Resync ulang" di halaman replika ini`
- D40, dari agent: `server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan "Kunci kembali" di halaman replika ini dulu (bila tombol itu menunjuk ke pekerjaan promote, selesaikan di sana), lalu "Start replika" lagi`
- D41, dari agent: `promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan promote itu berakhir, lalu tekan lagi`
- D42, tambahan dialog promote darurat untuk kandidat yang ditahan: `Server ini ditahan sejak %s dan tidak menerima data dari master sejak itu: semua tulisan ke master sesudahnya tidak ikut. Ia boleh dipromosikan karena tidak ada replika lain yang terdaftar di panel.` dan, bila ada: `Server ini memuat %d transaksi yang tidak ada di master; transaksi itu menjadi bagian master baru.`
- D47, alasan di daftar kandidat promote darurat untuk server yang ditahan selagi ada replika lain yang terdaftar: `Ditahan sesudah promote batal, dan replika %s masih terdaftar di panel dan bisa memuat data yang lebih baru. Promosikan replika itu; bila belum bisa, alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa diperbaiki, lepaskan dulu dari panel dengan "Lepas replika" di halamannya, lalu buka halaman ini lagi.` (beberapa replika: nama-namanya disebut.)

### Verifikasi

- Unit agent: catatan ditulis di tiap keadaan (a), (b), (c) dan di empat
  tempat Perilaku 1; kunci-lagi tanpa catatan promote tidak menahan; agent
  menyala di atas tanda-tanda agent bagian A → catatan ada; matriks Perilaku 3
  dengan D7, D8, D9, D26, D40, D41 kata demi kata; penjaga menghentikan
  replikasi yang jalan sendiri, dan tidak selagi ada permintaan promote.
- mysqld sungguhan: ditahan → restart mysqld → replikasi berhenti lagi dalam
  satu putaran; bukti lolos; satu transaksi sendiri disisipkan → D7; repoint
  pada server yang ditahan; **promote darurat ke kandidat yang ditahan dengan
  sisa relay log berhasil** (U11).
- Unit panel: status dan peringatannya; kelayakan kandidat per mode, termasuk
  pelonggaran, **dengan dan tanpa transaksi sendiri** (satu-satunya baris
  replika: layak; ada replika lain yang terdaftar, **juga yang agent-nya
  terputus atau laporannya basi**: tidak, dengan D47; replika lain berstatus
  "Perlu dibangun ulang" atau master lama yang dikarantina: tidak dihitung;
  sesudah **Lepas replika** pada replika lain itu: layak); replika berhenti
  yang tidak ditahan tetap bukan kandidat; akun dikirim; D5a sampai D5k di
  tiap baris tabel; D42.
- Unit agent: catatan tahan dan catatan promote hilang saat `set-role` atau
  pelepasan peran mengubah pin dari replika; catatan tahan hilang saat agent
  menyala dengan pin bukan replika.
- Ujung ke ujung: promote darurat batal dengan master tidak terbaca → ditahan
  → promote darurat baru dari halaman master berhasil; **Resync ulang** dan
  **Buat replika** tidak meninggalkan catatan tahan.
- Lebih dulu, sebagai test regresi: **Start replika** pada kandidat yang
  ditahan hari ini memang menjalankan replikasi (U5).

### Risiko tersisa

- Sesudah MySQL restart, replikasi bisa menerapkan beberapa transaksi master
  sebelum penjaga menghentikannya (paling lama satu putaran). Buktinya tidak
  terpengaruh: transaksi sendiri tetap terlihat di set GTID.
- Tulisan tanpa GTID (sesi berhak tinggi dengan `sql_log_bin=0`) tidak terlihat
  oleh bukti ini, sama seperti oleh pemeriksaan yang ada.
- Promote darurat ke server yang ditahan kehilangan semua tulisan sejak ia
  ditahan (D42 berkata begitu). Saksi "penerima replika masih tersambung ke
  master" (`A/promote.go:714-717`) tidak berlaku untuk server itu, karena
  penerimanya memang berhenti: yang tersisa tiga probe agent dan syarat panel.
- Replika yang dibuka dengan tangan tanpa catatan promote, lalu dikunci lagi,
  tidak ditahan (seperti sekarang). Catatan promote yang sudah dihapus agent
  0.2.0 sebelum pembaruan tidak bisa dikembalikan.
- Server yang ditahan, masternya tidak terbaca, dan tidak hendak dipromosikan:
  menunggu master, atau replika lain dipromosikan.
- Server yang ditahan tidak bisa dipromosikan selagi replika lain terdaftar
  tetapi tidak bisa dipakai (D47). Operator yang
  melepas replika yang sebenarnya masih hidup dan lebih mutakhir, lalu
  mempromosikan server yang ditahan, tetap kehilangan isi replika itu saat
  kelak dipasang lagi; itu dua tindakan terkonfirmasi, bukan akibat agent
  yang terputus sebentar.
- Tidak dicakup: promote darurat yang sudah lewat titik tak kembali, lalu
  kandidatnya kembali ke kedua bendera ON (catatan deferred-minors Task 20a).

## 3. Promote yang terhenti sesudah kandidat terbuka, dan "Ulangi" di samping master lama yang dipakai lagi (R48, R50, R51)

Butir ini dibangun dalam **bentuk kecil** (revisi 3): hanya yang menutup akhir
buruk yang ada hari ini. Yang hanya meringankan pekerjaan operator ditunda;
lihat "Ditunda ke rencana berikutnya".

### Fakta

- "Ulangi" pada promote yang perintahnya terkirim membaca kandidat; `read_only`
  OFF → langsung dicatat lewat titik tak kembali dan diteruskan, tanpa kata
  sandi dan tanpa melihat master lama (`P/promote_sent.go:164-168`,
  `:359-370`; sama di `P/promote.go:1002-1005`).
- **Titik tak kembali itu dicatat sebelum agent kandidat menerima kelanjutannya.**
  Agent melanjutkan di server yang sudah bisa ditulis hanya dengan catatan
  promote berumur di bawah satu jam, menurut jamnya sendiri; yang lebih tua
  ditolak **dan dihapus** (`A/promote.go:57`, `:489-496`). Catatan itu ditulis
  saat tulis dibuka (`A/promote_open.go:114`, `:168`). Sesudah dihapus,
  percobaan berikutnya ditolak "tanpa catatan promote" (`A/promote.go:482-486`).
- Langkah berikutnya mengkarantina master lama. Agent master lama hanya
  memeriksa bahwa master baru bisa ditulis dan memuat transaksinya; ia tidak
  memeriksa apakah dirinya sendiri sedang dipakai dan memuat tulisan yang lebih
  baru (`A/quarantine.go:20-34`). Bila agent master lama offline, karantina
  ditunda dan pekerjaan terus sampai master berpindah dan replika lain
  mengikutinya (`P/promote.go:777-781`, `:814-821`).
- **Penjaga master lama mengkarantina servernya sendiri** begitu, sesudah
  tenggat kunci, kandidat terbaca bisa ditulis dan memuat transaksi master:
  baca-saja tersimpan, pin karantina, kunci promote dihapus
  (`A/promote_lock.go:857-865`, `:1006-1037`). Ini otomatis dan tidak bisa
  dibatalkan dari panel; sesudah itu "hanya menuntaskan promote yang
  menyisakan master yang bisa ditulis" (komentar `A/promote.go:470-475`).
  Panel mengetahui karantina itu dari peran tersimpan atau laporan agent
  (`P/promote_unlock.go:528-535`).
- Pemeriksaan master lama pada pembukaan pertama. Terencana: master lama
  menjawab, kedua bendera ON, dan tidak memuat apa pun yang tidak ada di
  kandidat (`A/promote.go:805-819`). Darurat, dua saksi: master lama tidak
  menjawab pada tiga probe **dan** penerima replika server ini tidak
  tersambung ke master; server tanpa kanal replikasi ditolak (`:691-720`).
  Lalu sisa relay log diterapkan (`:829-935`); langkah itu gagal bila kanal
  replikasi sudah tidak ada (`:838-840`), sedangkan langkah penutup
  menerimanya (`:976-984`). Kelanjutan di atas catatan promote yang masih
  berlaku tidak mengulang satu pun dari itu (`:259-279`).
- Agent menolak mengunci lagi server yang dipin master (`A/pins.go:927`).
- Tombol **Kunci kembali** tampil pada replika yang terbaca bisa ditulis
  (`internal/panel/web/handlers_mysql.go:1338`), tanpa kata sandi, dan hanya
  ditolak selagi ada pekerjaan *berjalan* (`P/controls.go:56-61`, `:83-98`;
  `P/runner.go:409-425`). Promote "selesai sebagian" bukan pekerjaan berjalan.
- T14t memberi `unlock-master` dengan syarat "MySQL-nya terbaca baca-saja di
  server kandidat itu sendiri, atau host-nya mati" (`P/promote_sent.go:232-234`).
  README menambahkan lima langkah tangan dan satu paragraf peringatan
  (`README.md:1697-1771`); halaman pekerjaan tidak memperingatkan apa pun.
- Panel sudah menyimpan satu bukti: "kunci promote terbukti sudah tidak ada:
  master melapor bisa ditulis" (`P/promote_lockrecord.go:26-28`).
- **Keadaan yang bermasalah, dua.**
  1. *Promote yang tidak bisa dituntaskan.* Host kandidat mati tepat saat
     dibuka dan hidup lagi lebih dari satu jam kemudian. Agent menolak
     melanjutkan dan menghapus catatannya; penjaga master lama sudah
     mengkarantina servernya. Kandidat menerima tulisan, tetapi promote-nya
     tidak bisa dituntaskan, dan satu klik **Kunci kembali** padanya berakhir
     tanpa server yang menerima tulisan.
  2. *Kelanjutan diam-diam.* Promote terencana terkirim; host kandidat mati
     sesudah `read_only` OFF tersimpan. Root menjalankan `unlock-master`
     ("host-nya mati"); aplikasi menulis ke master lagi. Host kandidat
     menyala. Siapa pun menekan "Ulangi": promote diteruskan, master
     dikarantina, tulisan sejak dibuka tertinggal dan aplikasi terhenti.
- Dua kelemahan T14t **tetap ada** di bentuk kecil ini: satu pembacaan
  baca-saja tidak membuktikan kandidat tidak akan terbuka (dijaga langkah 1
  dan 2 README), dan "host mati" tidak mencakup host yang mati sesudah terbuka
  (akibatnya ditangkap Perilaku 3 dan 4 saat host itu kembali).

### Pendekatan

- **(a) Peringatan saja** di halaman pekerjaan. Murah; tidak menghentikan
  klik, juga klik dari sesi curian, dan tidak menyentuh keadaan 1.
- **(b) Bentuk kecil.** Agent bisa menuntaskan promote pada server yang sudah
  menerima tulisan selagi master lamanya tidak menerima tulisan atau tidak
  menjawab (catatan tidak dihapus, tanda "terbuka", aturan 1a, titik tak
  kembali dari hasil pekerjaan). Panel berhenti dan bertanya dengan
  kata sandi bila master lama terbukti dipakai lagi. Jalan keluar root tetap
  langkah README yang ada.
- **(c) Bentuk penuh revisi 2** = (b) + perintah root `cancel-promote`, cap
  batal, dan "Batalkan promote" yang juga membuka master lama. Tiga putaran
  tinjauan masing-masing menemukan temuan serius baru di tambahan itu (C1; N1
  dan N3; R1). Tiga temuan serius di bagian (b) sendiri (C2, R2, S1) ditutup
  di putarannya.
- Penolakan di agent master (`mysql.quarantine`) ditimbang dan dibuang: agent
  tidak bisa membedakan master yang dibuka root dari master lama yang hidup
  lagi sesudah promote darurat, yang justru harus segera dikarantina.

### Saran

**(b).** Ia menutup kedua keadaan di atas dan tidak menambah perintah, cap
atau langkah buka-kunci di jalur promote. Harganya ditulis terang:

- Menuntaskan promote di samping master lama yang dipakai lagi kini satu
  keputusan berkata sandi, bukan satu klik, dan sampai keputusan itu kedua
  server tetap bisa ditulis. Ini menyimpang dari aturan spek 5b-3 "sesudah
  kandidat bisa ditulis tidak pernah ditahan", hanya di keadaan ini.
- Promote hanya bisa **dibatalkan** dari panel selagi master lama terbaca bisa
  ditulis; selagi master lama terkunci, dikarantina atau tidak terbaca, hanya
  dituntaskan. Mengunci lagi kandidat yang sudah menerima tulisan kini lewat
  "Batalkan promote" berkata sandi, bukan satu klik **Kunci kembali**.
- Selagi kandidat tidak kembali dan master lama terkunci, membuka master lama
  tetap lima langkah tangan administrator (README), dan syarat T14t tetap
  dinilai orang.
- Perilaku 2 mengubah satu aturan bagian A di semua promote: kapan titik tak
  kembali dicatat.

Satu aturan untuk setiap tindakan yang ditawarkan panel di butir ini: **ia
berakhir dengan tepat satu server yang menerima tulisan, menurut apa yang
dibaca panel dan agent saat itu**; tidak ada yang berakhir dengan nol. Satu
batasnya ditulis di selnya sendiri: master lama yang tidak terbaca baru bisa
dikarantina saat agent-nya tersambung (seperti hari ini).

Pertanyaan pemilik 1 dijawab A di bawah. *Bila dijawab B:* butir 3 revisi 2
diambil lagi, dengan R1 dan R2 ditutup, dan diperiksa ulang sebelum rencana
ditulis.

### Perilaku

1. **Catatan promote yang membuktikan pembukaan.** Agent menandai catatan
   promote "terbuka" begitu ia sendiri melihat `read_only` OFF sebagai hasil
   pernyataannya: dijawab OK, dijawab galat tetapi terbaca terbuka, atau
   dipastikan `settleOpen` dalam pekerjaan yang sama. Catatan bertanda itu
   boleh dilanjutkan **tanpa batas umur**; tidak ada jam yang dibandingkan.
   Catatan tanpa tanda **membuktikan** selama umurnya di bawah satu jam,
   seperti sekarang. Penolakan **tidak lagi menghapus catatan** (teksnya D37).
   `mysql.status` melaporkan master lama di catatan itu dan "pembukaan
   terbukti: ya atau tidak" menurut aturan ini; "ya" juga bila server sudah
   dipin master oleh promote dari master lama itu. **Setiap kelanjutan di
   atas catatan yang membuktikan menulis tanda "terbuka" lebih dulu**, sebelum
   langkah penutup; tanda tidak bisa ditulis → langkah penutup tidak dimasuki
   dan pekerjaan gagal tanpa mengubah apa pun. Jadi agent baru yang sudah
   menghapus kanal replikasi selalu meninggalkan catatan bertanda, dan
   kelanjutannya lewat aturan ini, tidak lewat 1a.

   **1a. Catatan yang tidak membuktikan** (tanpa tanda dan lebih dari satu
   jam, atau tidak ada catatan dari master lama itu) **tidak lagi berarti
   ditolak.** Server ini sudah menerima tulisan apa pun jawaban agent, dan
   master lama bisa sudah mengkarantina dirinya sendiri (Fakta); menolak di
   sana meninggalkan promote yang tidak bisa dituntaskan. Agent memeriksa
   master lama sendiri, dengan akun dari permintaan dan urutan tanda butir 1,
   dan melanjutkan bila salah satu berlaku:
   - (i) master lama menjawab dan kedua benderanya ON: ia tidak menerima
     tulisan di samping server ini;
   - (ii) **seluruh pemeriksaan promote darurat yang ada lolos**
     (`A/promote.go:691-720`): master lama tidak menjawab pada tiga probe
     **dan** penerima replika server ini tidak tersambung ke master. Satu
     beda dari pemeriksaan itu: server yang kanal replikasinya sudah tidak
     ada tidak ditolak karena itu **bila catatan promote dari master lama itu
     ada** (umur berapa pun; ditinggalkan agent yang lebih lama); baginya
     hanya tiga probe yang berlaku. Tanpa kanal **dan** tanpa catatan → D37.

   Sebelum melanjutkan, sisa relay log diterapkan dengan aturan dan laporan
   pembukaan pertama (`A/promote.go:829-935`); kanal replikasi sudah tidak
   ada → tidak ada yang diterapkan, langsung ke langkah penutup. **Bila
   langkah relay log itu gagal** (penerap berhenti dengan galat), `restore`
   pembukaan pertama **tidak** dijalankan (`A/promote.go:564-588`): tidak ada
   catatan yang dihapus dan replikasi tidak dijalankan di server yang sudah
   bisa ditulis. Sisanya dilepas seperti `giveUp` hari ini (`:882-885`): set
   GTID yang tidak diterapkan dicatat di log pekerjaan dan dilaporkan di
   hasil promote, lalu promote dituntaskan. Operator melihat promote selesai
   dengan baris peringatan itu; galat penerap tidak membuat "Ulangi"
   berikutnya gagal. Transaksi itu tetap ada di master lama selagi server
   itu ada.

   Selain (i) dan (ii) → ditolak dengan D37, tidak ada yang diubah. Tidak
   ada perintah, field atau catatan baru, dan aturan ini tidak pernah
   membuka `read_only`: ia hanya berlaku pada server yang `read_only`-nya
   sudah OFF. Bila `super_read_only` masih ON, pernyataan pembuka kedua
   dikirim seperti pada kelanjutan hari ini (`A/promote.go:266-275`). Yang
   dijaga agent di sini "tidak ada dua master"; "isi master lama yang tidak
   ada di kandidat" dijaga kotak panel berkata sandi (Perilaku 4).
2. **Titik tak kembali** dicatat panel hanya dari hasil pekerjaan
   `mysql.promote` yang berhasil (`P/promote.go:731`), tidak lagi dari
   pembacaan bendera (dua tempat di Fakta). Jawaban "pekerjaan dimulai" belum
   cukup: agent memeriksa catatannya di dalam pekerjaan itu. Selama belum
   dicatat, pekerjaan tetap "selesai sebagian", kunci master tetap tidak dibuka
   dari panel, dan setiap "Ulangi" membaca kandidat lagi. Baris log "Kandidat
   sudah menerima tulisan: promote dilanjutkan tanpa membuka kunci master."
   (`P/promote_sent.go:369`, dikutip README langkah 3) tetap ditulis saat
   `mysql.promote` dikirim ke kandidat yang terbaca bisa ditulis; ia tidak
   lagi berarti titik tak kembali sudah dicatat.
3. **Bukti "master lama dibuka sesudah dikirim"**, disimpan di keadaan
   pekerjaan: untuk promote terencana, laporan langsung atau pembacaan langsung
   master lama dengan `read_only` OFF sesudah waktu kirim, atau catatan kunci
   yang dihapus oleh laporan seperti itu. Untuk promote darurat: hanya bila
   ekor T14u pernah berlaku (master lama kembali terkunci) dan kemudian terbaca
   `read_only` OFF. Bukti itu milik satu pengiriman: dihapus saat pekerjaan
   dicatat "tidak terkirim". Promote darurat biasa (master lama mati selagi
   bisa ditulis) tidak pernah mendapat bukti ini dan berjalan seperti sekarang.
   Selama bukti ada dan pekerjaannya "selesai sebagian", peringatan D13 tampil
   di halaman pekerjaan dan halaman master.
4. **Di "Ulangi" dan di jalur gagal**, saat kandidat terbaca bisa ditulis,
   panel membaca master lama (10 detik): bendera dan set GTID (satu
   pembacaan), dan pin perannya (dikarantina atau tidak, dan untuk master baru
   yang mana). Bersama laporan "pembukaan terbukti" dari agent kandidat, itulah
   yang menentukan semuanya.

   *Terbukti* = catatan bertanda (umur berapa pun); catatan tanpa tanda di
   bawah satu jam; kandidat berpin master; atau agent kandidat 0.2.0, yang
   tidak melapor (panel mengirim dan agent itu memutuskan, seperti sekarang).
   *Tidak terbukti* = catatan tanpa tanda lebih dari satu jam, atau tidak ada
   catatan. Baris dibaca dari atas; yang pertama cocok berlaku. Tiap sel
   menyebut apa yang dilihat operator, tindakannya, dan akhirnya.

   | Master lama, dibaca panel | Pembukaan terbukti | Pembukaan tidak terbukti |
   |---|---|---|
   | **Dikarantina untuk server lain** | "Ulangi" ditolak pemeriksaan "digantikan" yang ada (`P/promote.go:1110-1115`, `P/runner.go:1116`); tidak diubah. Kandidat pekerjaan ini yang masih bisa ditulis dikunci dengan **Kunci kembali**, yang di sini bekerja seperti hari ini (Perilaku 8); bila barisnya sudah "Perlu dibangun ulang": **Resync ulang**. | Sama. |
   | **Tidak terbaca** (agent master tidak tersambung, atau MySQL-nya tidak menjawab) | Tanpa bukti Perilaku 3: tanpa kotak, `mysql.promote` dikirim seperti sekarang → kandidat menjadi master: satu. Dengan bukti: kotak D14u, hanya "Teruskan promote" → sama. Batasnya: master lama dikarantina baru saat agent-nya tersambung (Perilaku 5); bila ia ternyata hidup dan dipakai, sampai saat itu dua server menerima tulisan, seperti hari ini. | Sama, dan agent kandidat memeriksa master lama sendiri (1a). Agent menolak → D38 berekor "sesudah master itu terbaca lagi, Ulangi"; sesudah terbaca, baris di bawah yang berlaku. |
   | **Dikarantina untuk kandidat ini** | Tanpa kotak: dikirim → kandidat menjadi master: satu. | Sama; agent melanjutkan lewat 1a(i) → satu. Inilah keadaan bermasalah 1. |
   | **Bisa ditulis** (`read_only` OFF) | Promote terencana, atau darurat dengan bukti Perilaku 3: kotak D14. "Teruskan promote" → kandidat menjadi master, master lama dikarantina: satu. "Batalkan promote" → kandidat dikunci dan ditahan, master tetap yang lama: satu. Bila agent master melaporkan kunci promote masih berdiri (Perilaku 6): "Batalkan promote" tidak ditawarkan (D14w); penjaga master itu menguncinya lagi dalam satu putaran, dan sesudah itu baris "Kedua bendera ON" yang berlaku. Promote darurat tanpa bukti itu: tanpa kotak, diteruskan seperti sekarang → satu. | Kotak D14t, kedua jenis promote; tidak ada yang dikirim. Hanya "Batalkan promote" (dengan syarat kunci yang sama) → kandidat dikunci dan ditahan, master tetap yang lama: satu. "Teruskan promote" tidak ada: agent akan menolaknya (1a); jalan tangannya disebut D14e. |
   | **Kedua bendera ON** (terkunci oleh kunci promote, atau terkunci tanpa catatan kunci) | Tanpa kotak: dikirim → kandidat menjadi master: satu. | Sama; 1a(i) → satu. |
   | **Terkunci untuk aplikasi saja** (`read_only` ON, `super_read_only` OFF) | Tanpa kotak: dikirim → kandidat menjadi master, karantina mengunci penuh master lama: satu. | Dikirim; agent menolak (1a(i) butuh kedua bendera ON) → D38 berekor "hubungi administrator MySQL". Tidak ada yang berubah: kandidat tetap satu-satunya server yang menerima tulisan aplikasi. **Tidak ada tombol di sel ini.** |

   Satu sisipan di tiga baris yang master lamanya terbaca `read_only` ON
   (dikarantina untuk kandidat ini, kedua bendera ON, terkunci untuk aplikasi
   saja): bila master lama **memuat transaksi yang tidak ada
   di kandidat** (promote terencana selalu; promote darurat hanya dengan
   bukti Perilaku 3, karena pada promote darurat selisih itu sudah diterima
   saat diputuskan), kotak D14k tampil dulu, dengan hanya "Teruskan promote"
   → kandidat menjadi master, transaksi itu tertinggal di master lama dan
   bisa diambil lewat kotak "Master lama": satu. Pada promote terencana yang
   kuncinya berdiri terus keadaan ini tidak tercapai lewat panel: master
   dikunci sebelum kandidat mengejar (`P/promote.go:641-675`) dan tidak
   menerima tulisan selama kunci berdiri.

   | Tindakan | Ditawarkan | Bila tidak: kalimat |
   |---|---|---|
   | "Teruskan promote" | di kotak D14, D14k dan D14u | di D14t: bagian dari judulnya |
   | "Batalkan promote" | di kotak D14 dan D14t, bila pin kandidat masih replika, agent kandidat versi panel, dan agent master lama melaporkan tidak ada kunci promote (Perilaku 6) | di D14: D14p (pin master) · D14v (agent lama). Di D14 dan D14t: D14w (kunci promote). Di D14k: D14q. Di D14u: D14m |

   Kandidat berpin master dan agent 0.2.0 dihitung terbukti, jadi keduanya
   tidak pernah jatuh ke D14t: di D14t "Batalkan promote" ada begitu syarat
   kunci terpenuhi. Di
   baris tanpa kotak tidak ada yang dipilih: "Ulangi" menuntaskan promote.
   **"Batalkan promote" tidak pernah ditawarkan selagi master lama tidak
   terbaca bisa ditulis**, jadi tindakan itu tidak punya langkah buka-kunci
   dan tidak bisa berpapasan dengan penjaga master lama (R1). Kembali ke
   master lama dari keadaan itu tidak punya tombol; itu pekerjaan
   administrator MySQL (lihat "Ditunda").

   Kotak tidak mengirim apa pun dan pekerjaan tetap "selesai sebagian".
   Setiap kali `mysql.promote` dikirim, agent yang memutuskan (Perilaku 1 dan
   1a); agent menolak → jawaban D38.
5. **Karantina tertunda** sesudah master berpindah dikirim seperti sekarang,
   tanpa pertanyaan: tidak ada lagi yang bisa dipilih di panel, dan menunggu
   berarti dua server tetap bisa ditulis. Bila laporan langsung pertama master
   lama menunjukkan ia bisa ditulis, log pekerjaan mendapat D39.
6. **Tindakan "Batalkan promote"** (kata sandi setiap kali, diaudit; hanya di
   kotak D14 dan D14t):
   - Ditawarkan hanya bila **agent master lama sendiri melaporkan tidak ada
     kunci promote**, dalam pembacaan yang sama yang menunjukkan master itu
     bisa ditulis. Hari ini `mysql.status` dan laporan kesehatan tidak
     membawa keadaan kunci itu (`internal/proto/mysql.go:31-65`,
     `internal/proto/health.go:7-73`); satu field opsional ditambahkan ke
     `mysql.status`: "kunci promote berdiri: ya atau tidak", dari berkas kunci
     agent (`A/promote_files.go:287`), dibaca **sebelum** bendera dalam
     panggilan yang sama, seperti "permintaan promote" hari ini
     (`A/status.go:19-22`). Field tidak ada (agent versi lama, atau berkas
     kunci tidak terbaca) dihitung "berdiri". Ukur U16.
   - Akibatnya: sesudah `unlock-master` oleh root (berkas kunci dihapus)
     pembatalan ditawarkan saat itu juga. Sesudah SQL tangan pada master yang
     berkas kuncinya masih berdiri pembatalan tidak ditawarkan (D14w);
     penjaga master itu menguncinya lagi dalam satu putaran
     (`A/promote_lock.go:782`, `:797-817`), dan keadaan "dua server bisa
     ditulis" itu hilang sendiri. Catatan kunci di panel tidak dipakai untuk
     syarat ini: ia masih berdiri sampai tenggatnya juga sesudah
     `unlock-master`.
   - Dalam permintaan yang sama panel membaca master lama lagi. Tidak lagi
     terbaca bisa ditulis, atau sudah dikarantina → tidak ada yang dikirim;
     halaman tampil lagi menurut tabel.
   - Panel mengirim *perintah tahan* (butir 5, Perilaku 2) ke agent kandidat:
     kandidat dikunci dengan kedua bendera ON tersimpan, replikasinya
     dihentikan, catatan tahan ditulis (butir 2). Ditolak agent (D33, D1) →
     tidak ada yang berubah, kotak tetap.
   - Baru sesudah agent menjawab "terkunci" panel menggagalkan pekerjaan dan
     promosinya, mencatatnya "tidak terkirim", menghapus bukti Perilaku 3,
     dan mencatat D17. Master tetap yang lama; kandidat mengikuti butir 2.
   - Tidak dijawab → panel menyimpan "pembatalan dipilih" dan tidak
     menyimpulkan apa pun: tidak mengirim `mysql.promote` pekerjaan itu dan
     tidak menggagalkannya. Saat kandidat terbaca lagi: kedua bendera ON dan
     ditahan → pembatalan dituntaskan seperti butir di atas; masih bisa
     ditulis → kotak tampil lagi; pilihan lain di kotak itu menggantikan yang
     tersimpan, dan perintah tahan yang diulang tidak mengubah apa pun pada
     server yang sudah ditahan.

   Tindakan ini hanya menyentuh kandidat. Tidak ada langkah di master lama.
7. **Tindakan "Teruskan promote"** (kata sandi setiap kali, satu centang,
   diaudit; di kotak D14, D14k, D14u): pilihan disimpan untuk pengiriman ini
   dan tidak ditanyakan lagi; `mysql.promote` dikirim; titik tak kembali
   menurut Perilaku 2. Agent menolak → D38, dan kotak tampil lagi menurut
   keadaan yang terbaca.
8. **Kunci kembali** pada kandidat promote yang terkirim dan belum tuntas
   **dan terbaca `read_only` OFF** tidak mengirim apa pun, pada agent versi
   apa pun: jawabannya D46, yang menunjuk halaman pekerjaan. Di sana
   pembatalan hanya ada di keadaan yang tidak berakhir tanpa server yang
   menerima tulisan. Selagi kandidat itu terbaca `read_only` ON dengan
   `super_read_only` OFF, atau "Ulangi" pekerjaannya ditolak sebagai
   digantikan, tombol ini bekerja seperti hari ini. Yang pertama adalah jalan
   keluar yang disebut tiga teks agent (`A/promote.go:461-464`,
   `A/promote_lock.go:666-667`, `:872`): sesudah kandidat terkunci penuh,
   penjaga master membuka kuncinya atau **Buka kunci promote** diterima. Yang
   kedua mengunci kandidat nyasar baris pertama tabel Perilaku 4.
9. **Jalan keluar root tidak berubah.** T14t, T14u dan lima langkah README
   tetap kata demi kata. Ketiganya diperiksa terhadap butir 1, 2 dan 5 dan
   tetap benar: `unlock-master` oleh root tetap melewati semua pemeriksaan,
   termasuk tanda butir 1; langkah 2 README (memulai ulang MySQL kandidat)
   mengakhiri setiap pernyataan pembuka beserta tandanya; butir 5 hanya
   menyangkut promote yang tidak terkirim. Sesudah langkah 5 README kandidat
   bisa tampil "Ditahan sesudah promote batal" (butir 2); jalan keluarnya ada
   di halaman replikanya. Dua kalimat README menjadi salah dan diganti:
   - keadaan 2, "kandidat sudah bisa ditulis: promote diteruskan sampai
     selesai" (`README.md:1676`) mendapat pengecualiannya: bila master lama
     terbaca bisa ditulis, atau terbukti dibuka lagi sesudah promote dikirim,
     panel berhenti dan menampilkan kotak pilihan;
   - paragraf "Bila langkah 4 dijalankan selagi host kandidat mati, lalu host
     itu menyala lagi", bagian "Jawaban lain" (`README.md:1765-1771`), yang
     hari ini berkata "Jangan tekan Ulangi … biarkan agent-nya mati, dan
     hubungi administrator MySQL", menjadi: jangan arahkan aplikasi ke server
     itu; nyalakan agent-nya, **pastikan agent master lama tersambung ke
     panel**, lalu tekan "Ulangi dari tahap ini": panel tidak meneruskan
     sendiri dan menampilkan kotak pilihan; "Batalkan promote" mengunci lagi
     server itu tanpa menghapus data.
10. Versi campuran, agent kandidat 0.2.0: tidak melaporkan "pembukaan
    terbukti" dan tidak mengenal Perilaku 1a. Panel mengirim dan agent itu
    memutuskan, seperti sekarang, tetapi titik tak kembali tidak lagi dicatat
    lebih dulu, jadi penolakan agent tidak mengunci pekerjaan; penolakannya
    dijawab D38 berekor "perbarui agent", dan sesudah diperbarui 1a berlaku,
    juga bila agent lama sudah menghapus catatannya. "Batalkan promote" tidak
    ditawarkan (D14v): agent itu tidak mengenal perintah tahan.

### Teks baru

- D13, peringatan: `Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s.`
- Judul kotak (tabel Perilaku 4), selalu diikuti kalimat bukti dan `Panel tidak memilih sendiri dan tidak mengubah apa pun. Pilih tindakan di bawah.`
  - D14: `Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s (kandidat, dibuka oleh promote ini).`
  - D14t: `Dua server sekarang bisa ditulis: %s (master) dan %s (kandidat promote ini). Agent %s tidak bisa membuktikan bahwa promote ini yang membuka server itu, jadi promote ini tidak bisa diteruskan.`
  - D14u: `Kandidat %s bisa ditulis. Master %s tidak bisa dibaca sekarang; terakhir terbaca, ia bisa ditulis lagi sesudah promote ini dikirim.`
  - D14k: `Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi memuat %d transaksi yang tidak ada di kandidat.`
  - Kalimat bukti di D14: D14a `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data.` · D14b sama dengan `"Teruskan promote"` · D14c `Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data.` · D14d `Isi kedua server belum bisa dibandingkan.`
  - Kalimat bukti di D14t: D14a bila hanya master yang memuat selisih; D14d; selain itu D14e `%s memuat %d transaksi yang tidak ada di %s: "Batalkan promote" meninggalkannya di server itu sampai di-Resync. Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih: promote ini bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini".` (jalan itu diukur dulu, U13 (h); bila tidak bekerja, kalimat sesudah titik dua dibuang.)
  - D14q: `"Batalkan promote" tidak ditawarkan: master %s tidak bisa ditulis aplikasi. Membatalkan berarti tidak ada server yang bisa ditulis aplikasi.`
  - D14m: `"Batalkan promote" tidak ditawarkan selagi master %s tidak bisa dibaca: bila master itu mati, sesudahnya tidak ada server yang menerima tulisan. Untuk membatalkan, buat master itu terbaca lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka halaman ini lagi; selama itu %s tetap menerima tulisan.`
  - D14w: `"Batalkan promote" belum ditawarkan: agent master %s melaporkan kunci promote masih berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi.` Bila field itu tidak dilaporkan: `"Batalkan promote" belum ditawarkan: agent master %s tidak melaporkan keadaan kunci promotenya. Bila agent itu versi lama, perbarui; bila berkas kuncinya tidak terbaca, hubungi administrator MySQL. Lalu buka halaman ini lagi.`
  - D14p: `"Batalkan promote" tidak ditawarkan: %s sudah menyelesaikan promote di sisinya.`
  - D14v: `"Batalkan promote" tidak ditawarkan: agent %s versi lama. Perbarui agent itu, lalu buka halaman ini lagi.`
- D15, tombol dan dialog: `Batalkan promote: kunci lagi %s` / `Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan. Master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.`
- D16, tombol, dialog dan centang: `Teruskan promote ke %s` / `Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / `Saya mengerti aplikasi yang masih menulis ke %s akan terhenti.` Di kotak D14u kalimat kedua dialognya: `%s dikarantina begitu agent-nya tersambung lagi, dan sampai saat itu masih bisa menerima tulisan.` Di kotak D14k dialog dan centangnya: `Teruskan promote ke %s? %d transaksi yang hanya ada di %s tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / `Saya mengerti %d transaksi itu tidak ada di master baru.`
- D17, log sesudah batal: `Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.`
- D37, dari agent, menggantikan dua penolakan `checkResume` yang menyebut nama perintah: `server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s), dan master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel` dengan sebab catatan `tidak ada catatan promote` · `catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam`, dan keadaan master lama `terbaca bisa ditulis` · `terkunci untuk aplikasi saja` · `sedang membuka kuncinya sendiri` · `menjawab tetapi tidak bisa dibaca (%s)` · `tidak menjawab dari server ini, tetapi penerima replika server ini masih tersambung ke sana` · `tidak menjawab dari server ini, dan server ini tidak punya kanal replikasi maupun catatan promote dari master itu`
- D38, jawaban "Ulangi" atau "Teruskan promote" bila agent menolak: `Kandidat %s bisa ditulis, tetapi promote ini tidak diteruskan: %s. Tidak ada yang diubah.` dengan kalimat agent sebagai sebab (ditampilkan sebagai teks agent, dengan batas baris log yang ada), diikuti **tepat satu** ekor; yang pertama cocok, dari pembacaan panel sendiri: (master lama tidak terbaca) `Master %s tidak bisa dibaca panel sekarang (agent-nya tidak tersambung, atau MySQL-nya tidak menjawab). Sesudah master itu terbaca lagi, tekan "Ulangi dari tahap ini" lagi.` · (agent kandidat 0.2.0) `Agent %s versi lama. Perbarui agent itu, lalu tekan "Ulangi dari tahap ini" lagi.` · (master lama terkunci untuk aplikasi saja) `Master %s terkunci untuk aplikasi saja (read_only aktif, super_read_only mati). Hubungi administrator MySQL dan bacakan kalimat di atas.` · (selain itu) `Tekan "Ulangi dari tahap ini" lagi sebentar lagi; bila tetap ditolak, bacakan kalimat agent di atas kepada administrator MySQL.`
- D39, log: `Master lama %s terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini tidak ada di master %s; ambil lewat kotak "Master lama" di halaman server itu.`
- D46, jawaban **Kunci kembali** pada kandidat promote yang terkirim dan belum tuntas dan terbaca `read_only` OFF (Perilaku 8): `Server ini kandidat promote %s yang belum tuntas. Menguncinya dari sini bisa berarti tidak ada server yang menerima tulisan. Buka pekerjaan promote itu; langkah berikutnya ada di sana.`

### Verifikasi

- Lebih dulu, test regresi keadaan hari ini (U15).
- Unit panel (agent palsu): **setiap sel tabel Perilaku 4** (enam baris × dua
  kolom) dan sisipan D14k, untuk kedua jenis promote dan untuk agent 0.2.0:
  kotak, tindakan yang ditawarkan, kalimat untuk yang tidak, dan akhirnya.
  "Batalkan promote": tidak pernah ditawarkan selagi master lama tidak terbaca
  bisa ditulis; tidak mengirim apa pun ke master lama; tidak mengirim apa pun
  bila pembacaan ulangnya menemukan master lama tidak lagi bisa ditulis;
  tidak menggagalkan pekerjaan bila agent menolak; tidak menyimpulkan apa pun
  bila tidak dijawab; tidak ditawarkan selagi agent master melaporkan kunci
  promote berdiri atau tidak melaporkan field itu (D14w, dua bentuknya), dan
  ditawarkan selagi catatan kunci panel masih berdiri tetapi agent master
  melaporkan tidak ada kunci.
  **Kunci kembali** pada kandidat promote terkirim: `read_only` OFF → D46;
  `read_only` ON dengan `super_read_only` OFF, atau pekerjaan yang
  digantikan → dikirim seperti hari ini.
  Titik tak kembali hanya dari hasil pekerjaan, juga saat agent menolak
  sesudah menjawab "pekerjaan dimulai". Bukti tersimpan lintas restart panel
  dan hilang saat "tidak terkirim". Kedua tindakan menolak tanpa token.
  Promote darurat biasa dengan master lama bisa ditulis tetap diteruskan
  tanpa pertanyaan; karantina tertunda dikirim dengan D39. D38 dengan tepat
  satu ekor; D13 sampai D46 kata demi kata.
- Unit agent: catatan bertanda "terbuka" dilanjutkan pada umur berapa pun;
  matriks Perilaku 1a (catatan tanpa tanda lebih dari satu jam, dan tanpa
  catatan) × master lama (kedua bendera ON; tidak menjawab tiga kali dengan
  penerima tidak tersambung; **tidak menjawab tiga kali dengan penerima masih
  tersambung**; bisa ditulis; terkunci untuk aplikasi saja; tanda buka-kunci
  dipegang) × kanal replikasi (ada; **sudah tidak ada**) × mode: dilanjutkan
  di dua yang pertama, D37 kata demi kata di sisanya, catatan **tidak
  dihapus**; tanpa kanal dengan catatan: tidak ada penerapan relay log dan
  promote tuntas; tanpa kanal dan tanpa catatan: D37 di cabang (ii); galat
  penerap di 1a: tidak ada `restore`, sisanya dilaporkan, promote tuntas;
  kelanjutan di atas catatan yang membuktikan menulis tanda sebelum langkah
  penutup, dan tidak masuk ke sana bila tanda gagal ditulis; penulisan
  catatan tahan menghapus tanda.
- Ujung ke ujung, keadaan bermasalah 2: promote terencana, mysqld kandidat
  dimatikan sesudah terbuka, `unlock-master` di master, tulis ke master,
  kandidat dinyalakan, "Ulangi" → D14; "Batalkan promote" ditawarkan saat itu
  juga, sebelum tenggat kunci lewat → master tetap, kandidat ditahan, tepat
  satu server bisa ditulis. Sama, dengan master dibuka lewat SQL tangan
  selagi berkas kuncinya berdiri: D14w, lalu master terkunci lagi. Sama, dengan "Teruskan
  promote": promote tuntas.
- Ujung ke ujung, keadaan bermasalah 1: promote terencana; agent kandidat
  dihentikan di titik uji sesudah pernyataan pembuka dan sebelum tanda
  "terbuka"; jam agent itu dimajukan dua jam; kandidat dinyalakan; penjaga
  master lama mengkarantina servernya. "Ulangi" → **tanpa kotak, promote
  tuntas**, tepat satu server bisa ditulis. Sama dengan agent master
  dimatikan sebelum "Ulangi" (U13).
- Tidak bisa dibuktikan di sini: host yang sungguh mati; `systemctl`.

### Risiko tersisa

- Saat host kandidat yang sudah terbuka menyala, dua server memang bisa
  ditulis sampai operator memilih; panel menandainya (D13), tetapi aplikasi
  yang diarahkan orang ke server itu tidak dicegah, dan keputusan berkata
  sandi memperpanjang keadaan itu selama operator belum memilih.
- **Master lama tidak terbaca panel dan tidak ada bukti Perilaku 3**: "Ulangi"
  menuntaskan promote tanpa bertanya, seperti hari ini. Bila master itu
  ternyata hidup dan dipakai (dibuka root selagi agent-nya terputus terus),
  tulisannya tertinggal di sana dan baru terlihat lewat D39. README menyuruh
  memastikan agent master lama tersambung dulu (Perilaku 9). Di baris itu
  "Batalkan promote" juga tidak ada (D14m). Tanda "terbuka" tanpa batas umur
  memperpanjang kelanjutan tanpa pemeriksaan master lama ini melewati satu
  jam; hari ini sesudah satu jam agent menolak dan promote buntu.
- Perilaku 1a menuntaskan promote pada kandidat yang sudah bisa ditulis tanpa
  bukti dari catatan. Di cabang (i) master lamanya terbukti tidak menerima
  tulisan. Di cabang (ii) **tidak diketahui** apakah master lama menerima
  tulisan: yang diketahui hanya bahwa ia tidak menjawab server ini dan
  penerima replika tidak tersambung ke sana, seperti pada promote darurat hari
  ini; pada server tanpa kanal replikasi yang memuat catatan promote dari
  agent lama hanya tiga probe itu (saksi penerima memang sudah tidak berlaku
  hari ini begitu promote menghentikan penerimanya, `A/promote.go:608`,
  `:714`). Harga syarat catatan itu: sisa agent 0.2.0 yang mati di langkah
  penutup, catatannya dihapus "Ulangi" 0.2.0 berikutnya, dan master lamanya
  tidak menjawab, ditolak D37. Jalan keluarnya: master lama dinyalakan dalam
  keadaan terkunci (cabang (i) tidak butuh kanal maupun catatan), atau
  administrator MySQL menjadikan server itu master di servernya dengan
  perintah yang sama dengan D5k. Promote terencana bisa dituntaskan lewat
  cabang (ii) tanpa ada yang memilih "darurat". Server yang dibuka dengan tangan di luar panel bisa ikut
  dituntaskan; ia sudah menerima tulisan sebelum itu. Panel yang dibobol tidak
  mendapat kuasa baru: ia sudah bisa mengirim permintaan promote darurat, dan
  mengkarantina master lama begitu kandidat bisa ditulis.
- Sesudah "Batalkan promote", permintaan promote lama yang baru tiba di agent
  kandidat hanya dihentikan pemeriksaan agent sendiri, seperti hari ini:
  ditolak selagi master lama menjawab; permintaan *darurat* yang terlambat
  bisa membuka kandidat yang ditahan bila master lama sementara itu tidak
  menjawab kandidat (mati, atau jaringan putus satu arah). Penerima replika
  kandidat yang ditahan memang berhenti, jadi saksi kedua lolos sendiri
  (`A/promote.go:714`).
- Membuka master lama selagi kandidat tidak kembali tetap perintah root
  dengan syarat yang dinilai orang (T14t) dan lima langkah tangan.
- Catatan bertanda "terbuka" berlaku tanpa batas umur: server yang dibuka
  promote, dikunci dengan tangan di luar panel, lalu dibuka lagi dengan
  tangan, masih bisa dilanjutkan promote yang sama.
- Satu sel tanpa tombol: master lama terkunci untuk aplikasi saja di samping
  pembukaan yang tidak terbukti (D38 menunjuk administrator MySQL). Keadaan
  itu muncul dari SQL tangan, atau dari kunci atau buka-kunci yang terputus
  di antara dua pernyataannya (`A/readonly.go:32-46`, `A/configure.go:663`,
  `A/quarantine.go:225`). Hari ini seluruh kolom "tidak terbukti" ditolak.
- Jendela satu putaran penjaga (5 detik). Selagi berkas kunci promote
  berdiri, master yang benderanya terbuka dikunci lagi pada putaran
  berikutnya, juga master yang dikarantina (`A/promote_lock.go:757-760`,
  `:782`, `:797-817`). Master seperti itu bisa sesaat terbaca "bisa ditulis":
  sesudah SQL tangan, atau saat `unlock-master` oleh root berpapasan dengan
  penjaga di antara dua langkahnya (`README.md:957-960`). "Batalkan promote"
  yang jatuh di jendela itu akan berakhir tanpa server yang menerima tulisan;
  syarat Perilaku 6 menahannya: selagi berkas kunci berdiri agent master
  melaporkannya, dan pembatalan tidak ditawarkan. Sisanya: putaran penjaga
  yang sudah membaca berkas kunci sebelum root menghapusnya (ditutup di sisi
  penjaga oleh Task 20a rencana bagian B, yang membaca ulang berkas itu
  sebelum mengunci lagi), dan kunci baru yang dipasang sesudah pembacaan itu
  (promote terencana baru, atau `lock-master` oleh root), keduanya tindakan
  sengaja. Bila U16 gagal, syarat itu dicabut dan jendela ini kembali menjadi
  risiko tersisa: sesudah papasan `unlock-master` jalan keluarnya
  `unlock-master` sekali lagi; sesudah master mengkarantina dirinya tidak ada
  tombol.

## 4. Persetujuan bangun ulang yang tidak diakhiri (Task 22 M-4)

### Fakta

- Persetujuan root berlaku 24 jam (`A/rebuild_approval.go:25`) dan mencatat
  waktu disetujuinya (`:40-45`). Agent mengakhirinya sendiri hanya saat
  pekerjaan salin berakhir gagal (`A/snapshot.go:70-79`,
  `A/strict.go:235-251`); panel memintanya berakhir hanya di jalur gagal dan
  batal (`P/approval.go:319-350`). Permintaan itu tanpa parameter dan
  menghapus persetujuan apa pun yang ada (`A/strict.go:209-226`).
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

1. Agent mencatat "dipakai" saat perintah terlindung pertama lolos, di berkas
   **tersendiri** yang memuat waktu persetujuan itu; berkas persetujuan root
   tidak disentuh, karena `approve` bisa sedang menulisnya. Gagal mencatat →
   perintah itu ditolak. Saat agent menyala: persetujuan yang waktunya sama
   dengan tanda "dipakai" dihapus bersama permintaannya. Dasarnya: pekerjaan
   agent tidak bertahan melewati restart agent, jadi percobaan yang memakainya
   sudah berakhir.
2. Akhiran pekerjaan salin hanya menghapus persetujuan yang berlaku saat
   pekerjaan itu mulai (menutup M-2: pekerjaan lama tidak menghapus persetujuan
   baru).
3. **Permintaan akhiri menyebut persetujuannya.** Panel membaca waktu
   persetujuan dari agent saat percobaan mulai memakainya dan menyimpannya di
   pekerjaan. Permintaan akhiri membawa waktu itu; agent hanya menghapus
   persetujuan dengan waktu yang sama, dan menjawab "berakhir" juga bila yang
   ada sekarang persetujuan lain atau tidak ada. Persetujuan baru yang
   diberikan root sesudah T21b jadi tidak ikut terhapus. Permintaan tanpa
   field (panel 0.2.0): seperti sekarang.
4. Panel: saat menggagalkan bangun ulang master lama karena restart, dan
   setiap kali permintaan akhiri tidak dijawab "berakhir", ia menyimpan utang
   di keadaan pekerjaan dan mencatat D25 atau T21b. Utang dibayar pada yang
   pertama terjadi: agent itu tersambung; "Ulangi" pekerjaan itu; bangun ulang
   baru server itu. Selama belum terbayar, dua yang terakhir tidak mengirim
   perintah terlindung dan dijawab D43. Terbayar → T21 (atau P14 pada pekerjaan
   yang dibatalkan).
5. Versi campuran: agent 0.2.0 tidak mengenal permintaan itu → T21b seperti
   sekarang, utang dihapus. Panel 0.2.0 dengan agent baru: butir 1 dan 2 tetap
   bekerja.

### Teks baru

- D25, log pekerjaan saat panel menyala lagi: `Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri persetujuan root begitu agent itu tersambung.`
- D43, jawaban "Ulangi" atau bangun ulang baru selagi utang belum terbayar: `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di %s (%s), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung.` diikuti T21b.
- T21, P14 dan T21b dipakai apa adanya.

### Verifikasi

- Unit agent: tanda "dipakai" ditulis sekali, di berkasnya sendiri; agent
  menyala dengan persetujuan terpakai → hilang; yang belum dipakai, dan yang
  waktunya lain dari tanda, tetap; akhiran dan permintaan akhiri tidak
  menghapus persetujuan yang lebih baru.
- Unit panel: restart di tengah bangun ulang → utang, dibayar di tiga
  kesempatan; "Ulangi" tidak mengirim perintah terlindung sebelum terbayar
  (D43); root memberi `approve` baru sebelum utang dibayar → persetujuan baru
  itu tetap ada sesudahnya.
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
  yang sama, sebelum maupun sesudah tenggat (`:838-851`). Teksnya menyuruh ke
  administrator dan perintah root (`A/flags.go:116-132`; R42).
- Promote yang gagal sebelum dikirim, atau terbukti tidak mengubah apa pun,
  meminta kunci dibuka (`P/promote.go:1011-1026`, `:1062-1088`). Ditolak →
  log T17, yang berkata agent master membuka sendiri pada tenggat dan "tekan
  Buka kunci promote untuk mencoba lagi" (`P/promote_unlock.go:92-94`):
  keduanya tidak terjadi di keadaan ini.
- Selama catatan kunci berdiri: "Ulangi" disembunyikan dan ditolak (T12b,
  `P/promote_unlock.go:659-665`, `P/promote.go:1712-1727`), promote terencana
  baru ditolak (T12c, `P/promote_unlock.go:81-82`), dan **Resync ulang**
  kandidat ditolak (T15b, `P/promote_unlock.go:77-79`, `:192-201`). Jadi
  jalan keluar butir 2 ("ada selisih → Resync ulang") buntu selagi master
  terkunci untuk kandidat itu.
- **Buka kunci promote** tanpa kata sandi (`P/promote_unlock.go:21-23`).
  Kalimat agent dipotong 300 karakter di halaman itu (`P/agenttext.go:58-61`),
  dan ekor panel menyebut `unlock-master` dengan syarat lain, tanpa "transaksi
  itu tidak diperlukan" (`P/promote_unlock.go:47-48`).
- `unlock-master` tidak memeriksa kandidat sama sekali; ia bertanya "ya"
  (`internal/agent/cli.go:979-1011`).
- Jalan tanpa kehilangan sudah ada di agent kandidat: memuat transaksi sendiri,
  sudah memuat semua isi master lama, master lama terkunci → kandidat dibuka
  sebagai master (`A/promote.go:405-411`). Jalur itu tidak memakai sisa waktu
  kunci (`:438-455`; R41) dan tidak butuh replikasi berjalan. Ia tidak tercapai
  dari keadaan ini hanya karena panel menolak "Ulangi".
- Pembaruan kunci untuk kandidat yang sama pernah dibangun (`f236a43`) dan
  dicabut (`0bcc1dd`, R44). Ia menjalankan semua pemeriksaan kunci pertama,
  termasuk "kandidat tersambung sebagai replika" (`A/promote_lock.go:194-201`),
  yang tidak dipenuhi kandidat yang ditahan.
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
  jalan tanpa kehilangan. `mysql.promote` dikirim dengan kunci yang berdiri;
  pembaruan kunci `f236a43` tidak diperlukan dan tidak dibawa kembali.

### Saran

**(c).** Tombol bisa aman karena dua pertanyaannya terpisah. *Dua master*:
terbukti oleh mesin, lebih kuat daripada perintah root yang tidak memeriksa.
*Data*: tidak terbukti oleh mesin mana pun; tetapi membuka master tidak
menghapus transaksi kandidat, dan panel menunjukkan angkanya serta pilihan yang
tidak meninggalkan data bila ada. Buktinya sama dengan butir 2, satu
perbandingan set GTID oleh agent sendiri: selisih kosong → boleh mereplikasi
lagi (butir 2); ada selisih → kandidat ditahan, dan master dibuka hanya untuk
set kandidat yang persis disetujui. Perintah root tetap untuk kandidat yang
tidak terbaca: di sana tidak ada yang bisa dibuktikan.

Pertanyaan pemilik 3 dijawab A di bawah. *Bila dijawab B:* Perilaku 3 tidak
dibangun, dan D28a berakhir "Bila transaksi itu diperlukan, hubungi
administrator MySQL sebelum memilih."

### Perilaku

1. **Kotak keputusan** di halaman pekerjaan menggantikan T12b dan tombol
   **Buka kunci promote** selagi: promote terencana gagal atau dibatalkan,
   tidak terkirim, catatan kuncinya berdiri, dan pembacaan langsung panel
   menunjukkan kandidat kedua bendera ON dengan transaksi yang tidak ada di
   master. Isinya D28 dengan kalimat bukti dari kedua set GTID. Selagi
   pembacaan itu tidak berhasil, halaman tetap seperti sekarang. Di keadaan
   ini T12c dan T15b menunjuk kotak itu, bukan tombol yang digantikannya
   (D45).
2. **Tindakan "Buka master"** (kata sandi setiap kali, satu centang, diaudit):
   - Panel mengirim **perintah tahan** ke agent kandidat (satu perintah agent
     baru; dipakai juga "Batalkan promote" butir 3). Agent: menolak selagi
     ada permintaan promote di agent itu, atau pin bukan replika (D33);
     mengambil tanda buka-tulis butir 1 (tidak dapat → D1); `STOP REPLICA`,
     **selalu**, juga bila kedua bendera sudah ON (replikasi yang masih
     menerapkan sisa akan mengubah set GTID sesudah dijawab, dan pemeriksaan
     "sama persis" di bawah lalu menolak tanpa sebab); bila belum: kedua
     bendera ON tersimpan; menulis catatan tahan (butir 2); melepas tanda;
     menjawab bendera dan set GTID. Ditolak → tidak ada yang berubah. Tidak
     dijawab → master tidak dibuka dan kotak tetap; perintah tahan yang
     diulang tidak mengubah apa pun pada server yang sudah ditahan.
   - Panel mengirim `mysql.unlockPromote` dengan field baru: set GTID kandidat
     dari jawaban perintah tahan. Agent master, selagi memegang tanda
     buka-kunci butir 1: kandidat terbaca, tanda buka-tulis NULL, kedua bendera
     ON, dan set GTID kandidat **sama persis** dengan yang dikirim (tidak sama
     → D32); replika terdaftar dibaca seperti sekarang; lalu membuka. Tanpa
     field itu: ditolak seperti sekarang.
   - Agent master menolak → kandidat tetap ditahan, kotak tetap tampil, ekor
     D44. Membuka → panel mencatat kunci terbuka (D31). Kandidat mengikuti
     butir 2: **Start replika** dijawab D7, jalannya **Resync ulang** (kini
     tidak lagi ditolak T15b), dengan D34 di dialognya.
3. **Tindakan "Teruskan promote"** (kata sandi; ditawarkan selagi kandidat
   memuat semua isi master): panel mengirim `mysql.promote` pekerjaan itu
   dengan kunci yang berdiri, tanpa langkah "Kunci master" dan "Replika
   mengejar". Untuk tindakan ini
   saja panel melewati dua aturannya: "memuat transaksi di luar master" dan
   "ditahan atau berhenti". Agent kandidat sendiri yang membuktikan (Fakta):
   memuat semua isi master, master terkunci; lalu tanda butir 1 dan pembacaan
   ulang master sebelum membuka. Sisa waktu kunci tidak berperan: penjaga
   master tidak pernah membuka di samping kandidat seperti itu. Berhasil →
   langkah promote yang ada (karantina dan seterusnya). Ditolak agent, atau
   tidak dijawab → pekerjaan itu berstatus terkirim, dan dicatat "tidak
   terkirim" lagi **hanya lewat bukti yang ada** (kandidat terbaca kedua
   bendera ON dan tidak ada permintaan promote di agent-nya), tidak dari
   penolakan itu sendiri. Bukti ada → kotak ini tampil lagi; kandidat terbaca
   bisa ditulis → butir 3, Perilaku 4. Permintaan `mysql.promote` lama yang
   baru tiba sesudah "Buka master" diputuskan tanda butir 1: kandidat membaca
   master lama sesudah memasang tandanya, menemukannya tidak terkunci, dan
   tidak membuka.
4. Penjaga tidak berubah. Teks agent (`textOwnAdmin`) juga tidak berubah,
   karena benar di semua pasangan versi; panel baru yang menambahkan kotaknya.
   T17 di keadaan ini diganti D35. Penolakan **Buka kunci promote** menampilkan
   kalimat agent dengan batas baris log, bukan 300 karakter, supaya syarat
   perintah root tidak terpotong.
5. Versi campuran. Agent master atau kandidat 0.2.0, atau butir 1 belum ada di
   salah satunya: kotak diganti D36 (perbarui agent, atau perintah root dengan
   syaratnya). Panel 0.2.0: tidak pernah mengirim field itu.

### Teks baru

- D28, kotak: `Master %s tetap terkunci: kandidat %s memuat %d transaksi yang tidak ada di master. Panel tidak memilih sendiri dan tidak mengubah apa pun. %s`
  Kalimat bukti: D28a `%s sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di %s.` · D28b `%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.`
- D29, tombol, dialog dan centang: `Buka master %s; tinggalkan transaksi %s` / `Buka master %s lagi? Aplikasi bisa menulis ke sana lagi. %d transaksi yang hanya ada di %s tidak ikut ke master: tetap tersimpan di %s sampai server itu di-Resync. Sesudah master dibuka, promote ke %s tidak bisa lagi dituntaskan, dan replikasinya ditahan.` / `Saya mengerti %d transaksi itu tidak ada di master.`
- D30, tombol dan dialog: `Teruskan promote ke %s` / `Teruskan promote ke %s? %s menjadi master beserta %d transaksinya sendiri; %s menjadi master lama. Tidak ada data yang ditinggalkan.`
- D31, log: `Kunci master %s dibuka atas pilihan %s. %d transaksi yang hanya ada di %s tidak ikut ke master dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya.`
- D32, dari agent master: `isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. Buka pekerjaan promote itu lagi dan periksa angkanya`
- D33, dari agent kandidat (perintah tahan, butir 3 dan 5): `server ini tidak ditahan: %s` dengan sebab `pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi` · `server ini dipin sebagai %s, bukan replika`
- D34, tambahan dialog **Resync ulang** pada server yang ditahan: `Server ini memuat %d transaksi yang tidak ada di master; Resync menghapusnya.` (set tidak terbaca: `Server ini mungkin memuat transaksi yang tidak ada di master; Resync menghapusnya.`)
- D35, log menggantikan T17 di keadaan ini: `Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini.`
- D36, pengganti kotak bila agent salah satu server terlalu lama: `Kandidat %s memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri.`
- D44, ekor panel sesudah "Buka master" ditolak agent master: `Master %s tetap terkunci dan %s tetap ditahan. Pilihan di halaman ini masih berlaku.`
- D45, akhir T12c dan T15b di keadaan Perilaku 1 (menggantikan `Tekan "Buka kunci promote" …`): `Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu.`

### Verifikasi

- Lebih dulu, test regresi keadaan hari ini (U9).
- Unit agent master: matriks field × bendera kandidat × tanda × set sama atau
  berbeda; tanpa field tetap ditolak. Unit agent kandidat: perintah tahan di
  tiap sebab D33; `STOP REPLICA` juga saat kedua bendera sudah ON; menahan dua
  kali tidak mengubah apa pun.
- mysqld sungguhan: kandidat diberi satu transaksi sendiri, master dikunci →
  "Buka master" membuka; satu transaksi lagi disisipkan di antara persetujuan
  dan perintah → D32, master tetap terkunci, lalu **"Teruskan promote" pada
  kandidat yang sudah ditahan itu menuntaskan promote**; sama sesudah tenggat
  kunci lewat. Permintaan `mysql.promote` yang ditahan di titik uji dan
  dilepas sesudah "Buka master" → tidak membuka.
- Unit panel: kotak hanya di keadaan Perilaku 1; kedua tindakan menolak tanpa
  token; "Teruskan promote" tidak mengirim kunci atau menunggu replika, dan
  hanya melewati dua aturan yang disebut; penolakan agent atas "Teruskan
  promote" tidak mencatat "tidak terkirim" tanpa bukti; perintah tahan yang
  jawabannya hilang → master tidak dibuka, kotak tetap; D28a, D28b, D44, D45;
  D36 di tiap pasangan versi.
- Ujung ke ujung: promote terencana dihentikan di "Replika mengejar" dengan
  transaksi sendiri di kandidat → kotak → "Buka master" → master bisa ditulis,
  kandidat "Ditahan", **Resync ulang** berjalan. Jalur "Teruskan promote":
  kandidat menjadi master dan transaksinya ada di sana.

### Risiko tersisa

- Operator bisa memilih "Buka master" padahal transaksi kandidat itu tulisan
  aplikasi. Tidak ada yang dihapus sampai **Resync ulang** (D34), tetapi
  mengambilnya sesudah itu pekerjaan administrator.
- Panel yang dibobol bisa mengirim field itu tanpa persetujuan siapa pun, atau
  melewati perintah tahan: master terbuka di samping kandidat yang terbukti
  terkunci, tetapi mungkin tidak ditahan. Tidak ada dua master;
  persetujuannya yang hilang.
- Kandidat tidak terbaca, atau agent 0.2.0: tetap perintah root dengan syarat
  yang dinilai orang (R42 tetap berlaku untuk keadaan itu; penyimpangan spek
  yang masih butuh persetujuan pemilik).

## Yang diserahkan kepada pelaksana

- Nama berkas, field, kunci JSON dan fungsi; letak konstanta nama tanda; bentuk
  catatan tahan, tanda "terbuka" dan tanda "dipakai".
- Bentuk "Start replika dengan bukti": parameter opsional pada
  `mysql.startReplica` atau perintah sendiri. Artinya tidak diserahkan (butir
  2, Perilaku 3).
- Daftar lengkap perintah agent yang menjalankan replikasi dan harus tunduk
  pada catatan tahan (yang terlihat: `A/replication.go:568`, `:587`, `:788`;
  `A/repoint.go:198`, `:233`; `A/promote.go:579`).
- Bentuk perintah tahan dan nama field di `mysql.unlockPromote`; dari mana
  panel membaca kedua set GTID untuk kotak butir 3 dan 5; field
  `mysql.status` yang baru (ditahan sejak, master lama di catatan promote,
  pembukaan terbukti, kunci promote berdiri); pin karantina master lama dibaca dari laporan yang ada
  (`P/promote_unlock.go:528-535`).
- Di mana tepatnya D13 dan kotak butir 3 dan 5 ditampilkan; nama status baru;
  bentuk "pembatalan dipilih" di keadaan pekerjaan (butir 3, Perilaku 6).
- Bagaimana Perilaku 1a memanggil pemeriksaan master lama dan penerapan relay
  log yang ada, termasuk pada server yang kanal replikasinya sudah tidak ada.
- README dan Panduan: dua kalimat "Ulangi promote" keadaan 2 diganti (butir 3,
  Perilaku 9), langkah lainnya tetap; bagian "Keamanan" mendapat risiko
  tersisa kelima butir.
- Minor tinjauan yang tidak ditulis ke rancangan (lihat "Tanggapan").

**Urutan dan ketergantungan.** Pembagian task dalam urutan butir 2, 1, 5, 3,
4. Butir 2, 1 dan 4 berdiri sendiri. Butir 5 memakai butir 2 dan 1: perintah
tahan menulis catatan tahan dan mengambil tanda buka-tulis, dan
`mysql.unlockPromote` memegang tanda buka-kunci; field set GTID di perintah
itu kini hanya milik butir 5. Butir 3: Perilaku 1, 1a dan 2 hanya butuh
urutan pembacaan tanda butir 1; "Batalkan promote" butuh perintah tahan dari
butir 5. Sampai butir 3 ada, rujukan butir 5 ke "butir 3, Perilaku 4" berarti
perilaku hari ini. Tanda butir 1 tidak lagi dipakai perintah root mana pun.

## Yang belum diketahui dan harus diukur

Semua pada mysqld 8.0.46 sungguhan, sebelum kode butirnya ditulis. Nomor U6
dan U8 tidak dipakai lagi (keduanya milik bagian yang dicabut atau ditunda).

- **U1.** `GET_LOCK` dan `IS_USED_LOCK` bekerja selagi kedua bendera ON, dan
  akun replikasi yang dipakai membaca server lain boleh memanggil
  `IS_USED_LOCK` sebagai pernyataan sendiri. *Berhenti dan lapor bila tidak:*
  butir 1 tidak bisa dibangun seperti ini.
- **U2.** Tanda tidak pernah lepas selagi pernyataan sesinya masih bisa
  berakibat: klien diputus di tengah pernyataan; `KILL QUERY`; `KILL`.
  *Berhenti bila tanda bisa hilang lebih dulu:* protokolnya bukan bukti.
- **U3.** Sambungan pemegang tanda. (i) Menutupnya benar-benar mengakhiri sesi
  MySQL-nya (tanda hilang saat itu, tidak tinggal di kumpulan sambungan).
  (ii) Sesudah sesi pemegang mati, juga karena `wait_timeout`, pernyataan
  berikutnya gagal dan tidak pernah terkirim lewat sesi lain. *Bila (i) tidak
  bisa dijamin:* tanda dilepas dengan `RELEASE_LOCK` dan sambungan ditutup
  sesudahnya. *Bila (ii) bisa terkirim:* syarat pemegang dimasukkan ke
  pernyataannya sendiri (`… = IF(IS_USED_LOCK(…) = CONNECTION_ID(), OFF, ON)`)
  sesudah terukur diterima `SET PERSIST`; bila itu pun tidak, berhenti dan
  lapor.
- **U4.** Apakah `SET PERSIST read_only = OFF` yang tertahan di dalam mysqld
  bisa ditiru di test. Yang diketahui bisa menahannya sebelum nilainya
  berubah: mysqld yang dibekukan atau kehabisan CPU, dan pernyataan yang masih
  di antrean sambungan; sesudah nilainya berubah yang tersisa hanya penulisan
  berkas (`A/promote_open.go:127-129`). Bila tidak bisa ditiru, laporan butir
  1 menyebutnya belum terbukti.
- **U5.** Hari ini: **Start replika** tampil dan berjalan pada kandidat yang
  ditahan; replikasi jalan sendiri sesudah mysqld restart. *Bila salah satu
  tidak terjadi:* Fakta butir 2 salah di titik itu; lapor sebelum membangun.
- **U7.** Apakah pekerjaan salin memeriksa lagi persetujuan selagi berjalan.
  *Bila ya:* utang butir 4 dibayar baru sesudah pekerjaan agent itu berakhir.
- **U9.** Hari ini: promote terencana tidak terkirim dengan kandidat kedua
  bendera ON yang memuat transaksi sendiri → **Buka kunci promote** ditolak,
  "Ulangi" tidak tersedia, **Resync ulang** kandidat ditolak. *Bila salah satu
  tidak terjadi:* Fakta butir 5 salah di titik itu; lapor sebelum membangun.
- **U10.** Pemeriksaan panel mana saja yang dilewati pengiriman
  `mysql.promote` pada "Teruskan promote" butir 5 (yang diketahui: transaksi
  di luar master, ditahan atau berhenti, T12b, umur konfirmasi 24 jam), dan
  apakah agent kandidat membuka pada kandidat yang ditahan dengan tenggat
  kunci sudah lewat. *Bila ada pemeriksaan lain yang menolak:* dilaporkan
  sebelum dilewati. *Bila agent menolak:* "Teruskan promote" tidak dibangun,
  D28a seperti jawaban B, dan dilaporkan.
- **U11.** Promote darurat ke kandidat yang ditahan (replikasi berhenti, sisa
  relay log, kedua bendera ON): diterima agent hari ini bila penjaga tidak
  menghentikan penerapnya. *Bila agent menolak karena sebab lain:* jalan
  keluar "master tumbang" butir 2 tidak ada; berhenti dan lapor.
- **U12.** Titik tak kembali dari hasil pekerjaan saja (butir 3, Perilaku 2):
  test bagian A yang bersandar pada pencatatan lebih awal didaftar dulu.
  *Bila ada perilaku bagian A yang butuh pencatatan awal itu:* berhenti dan
  lapor; perubahan ini menyentuh spek 5b-3 bagian 5.2.
- **U13.** Keadaan bermasalah 1 (butir 3, Perilaku 1a dan 4): kandidat bisa
  ditulis dengan catatan tanpa tanda yang lebih dari satu jam, dan master lama
  (a) masih terkunci oleh kunci promote, (b) sudah mengkarantina dirinya, (c)
  dimatikan, dengan penerima replika kandidat tidak tersambung. Di ketiganya
  `mysql.promote` menuntaskan promote, termasuk penerapan relay log pada
  server yang sudah bisa ditulis dan langkah karantina panel pada master yang
  sudah dikarantina. Dua lagi: (d) seperti (c) tetapi penerima replika masih
  tersambung ke master yang hidup → ditolak D37; (e) seperti (a) dengan kanal
  replikasi kandidat sudah dihapus → tuntas tanpa penerapan relay log; (f)
  master lama dimatikan dan kanal sudah dihapus, catatan ada → tuntas; (g)
  seperti (f) tanpa catatan → D37; (h) master lama dibuka root lalu dikunci
  lagi dengan `lock-master`: "Ulangi" (lewat D14k bila ada selisih) → tuntas,
  dan karantina master yang berkunci `lock-master` diterima. *Bila (a), (b),
  (c), (e) atau (f) ditolak karena sebab di luar pemeriksaan catatan:*
  berhenti dan lapor; tabel Perilaku 4 lalu punya sel tanpa jalan. *Bila (h)
  tidak bekerja:* D14e tidak menyebut langkah itu.
- **U14.** **Lepas replika** pada replika yang agent-nya terputus, selagi
  master tumbang, berhasil dalam mode tanpa menghentikan replikasi, dan
  sesudahnya server yang ditahan menjadi satu-satunya baris. *Bila tidak:* D47
  menyebut jalan yang tidak ada; lapor sebelum membangun pelonggaran butir 2.
- **U16.** `mysql.status` bisa melaporkan "kunci promote berdiri" dari berkas
  kunci agent, dibaca sebelum bendera dalam panggilan yang sama, tanpa
  menunggu kunci yang dipegang penjaga selama putarannya. *Bila itu butuh
  lebih dari satu field yang dilaporkan, atau pembacaannya tidak bisa
  mendahului bendera:* berhenti dan lapor; syarat kunci di butir 3, Perilaku
  6, dicabut bersama D14w, dan jendela 5 detik itu ditulis sebagai risiko
  tersisa dengan jalan keluarnya.
- **U15.** Hari ini: **Kunci kembali** tampil dan diterima pada kandidat yang
  bisa ditulis dari promote "selesai sebagian", dan sesudahnya, dengan master
  lama dikarantina, tidak ada server yang menerima tulisan. Juga hari ini:
  pada kandidat promote terkirim yang terbaca `read_only` ON dengan
  `super_read_only` OFF tombol itu diterima, dan sesudahnya master lama
  terbuka (penjaga, atau **Buka kunci promote**). *Bila yang pertama tidak
  terjadi:* Fakta butir 3 salah di titik itu; D46 lalu tidak diperlukan dan
  dilaporkan. *Bila yang kedua tidak terjadi:* tiga teks agent itu menyebut
  jalan yang tidak ada; lapor.

## Ditunda ke rencana berikutnya

Dicabut dari rencana ini di revisi 3: bagian yang meringankan pekerjaan
operator atau menambah bukti mesin, dengan harga mesin baru di jalur promote.
Tiap baris menyebut apa yang tetap dikerjakan dengan tangan, atau bahwa tidak
ada.

- **Perintah root `cancel-promote` di kandidat.** Dengan tangan: lima langkah
  README "Ulangi promote" keadaan 2, termasuk memulai ulang MySQL kandidat;
  syarat T14t tetap dinilai orang.
- **Cap batal dan protokol "cap yang diusulkan".** Tidak ada langkah tangan
  yang menggantikannya: permintaan promote lama yang tiba sesudah pembatalan
  hanya dihentikan pemeriksaan agent sendiri, seperti hari ini. Di jalan root
  agent kandidat dihentikan lebih dulu (langkah 1 README).
- **"Batalkan promote" yang juga membuka master lama** (master lama terkunci
  atau dikarantina). Dengan tangan: dari panel promote di keadaan itu hanya
  bisa dituntaskan; kembali ke master lama pekerjaan administrator MySQL.
- **Pembatalan selagi master lama tidak terbaca panel.** Dengan tangan:
  sambungkan lagi agent master lama, lalu buka pekerjaan itu lagi.
- **Keluarga teks D18** (pengganti T14t dan T14u). Dengan tangan: T14t dan
  T14u seperti hari ini; urutan langkahnya dibaca di Panduan.
- **Membatalkan promote yang sudah selesai di sisi kandidat** (`set-role
  replica`) dan **kata sandi pada "Kunci kembali"** untuk kandidat promote.
  Dengan tangan: administrator MySQL; **Kunci kembali** pada kandidat promote
  yang belum tuntas kini tidak mengirim apa pun (D46).
- Ruling R48, R50 dan R51 juga meminta pekerjaan operator di keadaan ini
  dikurangi. Bagian itu **ditunda, tidak dijawab**.

## Tanggapan atas tinjauan

Setiap temuan diperiksa penulis di kode. Dua putaran pertama diringkas; yang
menyangkut bagian yang ditunda di revisi 3 disebut begitu.

### Putaran pertama: tinjauan rancangan (C1, C2, I1 sampai I10) dan pertanyaan pelaksana

- Diterima seperti usulnya: **I1** (tanda dibaca sebelum bendera, sambungan
  pemegang khusus; butir 1), **I2** (penjaga tidak menghentikan replikasi
  selagi ada permintaan promote; butir 2), **I3** (pertanyaan pemilik 2, D5
  per keadaan, D42), **I8** (pembaruan kunci dibuang; butir 5, Perilaku 3),
  **I9** (D5b, D7, D40, D41, D45), **I10** untuk D14v.
- **C2** diterima dengan cara lain: titik tak kembali dicatat dari *hasil*
  pekerjaan, bukan dari jawaban "dimulai", karena agent memeriksa catatannya
  di dalam pekerjaan itu (`A/promote.go:259-265`; butir 3, Perilaku 2);
  penolakan tidak menghapus catatan; ditambah tanda "terbuka" tanpa batas umur
  (Perilaku 1).
- **I4** (a) ditolak dalam bentuk usulnya: "kunci-lagi selalu menahan" akan
  menahan setiap replika yang baru dimuat (`P/create_replica.go:694`, `:814`,
  `:895`); gantinya kunci-lagi menahan bila catatan promote ada. (b) diterima
  (butir 2, Perilaku 1).
- **I5** butir pertama diterima (D14p; pekerjaan digagalkan sesudah agent
  menjawab terkunci). Butir kedua ditolak dalam bentuk usulnya: sesudah master
  berpindah panel tidak bertanya; karantina dikirim dengan D39 (butir 3,
  Perilaku 5).
- **I6** diterima dengan satu beda: master lama terkunci yang memuat transaksi
  yang tidak ada di kandidat tetap memunculkan kotak (D14k).
- **Ditunda di revisi 3:** C1 (cap batal), I7 (teks `cancel-promote`), I10
  untuk D18v, minor "kata sandi pada Kunci kembali".
- Minor yang diambil: `server_uuid` kandidat di kunci dan jalan keluar D4
  (butir 1); `mysql.startReplica` di bawah kunci penjaga (butir 2); tanda
  "dipakai" di berkas sendiri dan D43 (butir 4); ekor D44 (butir 5).
  Diserahkan kepada pelaksana: agent mengakhiri pemegang tanda buka-tulis yang
  bukan akunnya sendiri.
- Pertanyaan pelaksana: (1) pertanyaan pemilik di Ringkasan; R42 dan
  penyimpangan butir 3 tetap menunggu pemilik. (2) = I3. (3) permintaan akhiri
  menyebut persetujuannya (butir 4, Perilaku 3). (4) perintah tahan menolak
  selagi promote berjalan (butir 5, Perilaku 2). (5) agent 0.2.0 tidak pernah
  menahan (dibaca di `8caee75`).

### Putaran kedua: periksa ulang revisi 1 (N1 sampai N3)

- **N1** diterima (`A/promote_lock.go:857-865`, `:1006-1037`). Ditutup dengan
  aturan agent 1a dan tabel Perilaku 4 butir 3: catatan yang tidak membuktikan
  tidak lagi berarti ditolak; agent memeriksa master lama sendiri. **Berbeda
  dari usul peninjau** (field dari panel yang menggantikan batas umur): field
  itu membuat agent percaya pada kata panel. Bagian kedua penutupnya,
  pembatalan yang juga membuka master lama, ditunda (lihat R1).
- **N2** diterima dengan aturan yang diperketat: yang dihitung setiap replika
  yang terdaftar, apa pun keadaan agent-nya (butir 2, Perilaku 6; D47; U14).
  Diperluas oleh R3.
- **N3**: protokol capnya ditunda. Yang tersisa ada di butir 3, Perilaku 6:
  panel tidak menyimpulkan apa pun sampai kandidat terbaca.
- Minor yang masih berlaku: `STOP REPLICA` selalu pada perintah tahan; D37
  dan D46 menunjuk halaman pekerjaan; "tidak terkirim" di butir 5 hanya lewat
  bukti yang ada; catatan tahan dan catatan promote dihapus saat pin berhenti
  menjadi replika.

### Putaran ketiga: periksa ulang revisi 2 (R1 sampai R3, sepuluh minor)

Ketiganya diterima. Atas penilaian cakupan di periksa ulang itu, butir 3
diperkecil, tidak ditambal (pertanyaan pemilik 1).

- **R1** benar (`A/promote_lock.go:857-865`) dan **hilang bersama
  pemotongan**: "Batalkan promote" hanya ditawarkan selagi master lama terbaca
  bisa ditulis dan tidak punya langkah buka-kunci (butir 3, Perilaku 4 dan
  6), jadi tidak bisa berpapasan dengan penjaga master lama.
- **R2** diterima: 1a(ii) adalah seluruh pemeriksaan promote darurat, dengan
  saksi penerima replika (`A/promote.go:691-720`). Satu beda yang ditulis
  terang: server tanpa kanal replikasi tidak ditolak karena itu.
- **R3** diterima dengan perubahan pertama yang diusulkan: aturan hitung
  berlaku untuk **setiap** kandidat yang ditahan (butir 2, Perilaku 6 dan 7;
  D42, D47). Hari ini replika yang berhenti tidak pernah menjadi kandidat
  (`P/promote_view.go:307-312`); pelonggaran butir 2 tinggal satu: server yang
  ditahan sebagai satu-satunya replika terdaftar.
- Minor yang diambil: Ringkasan ditulis ulang; aturan "tidak berakhir dengan
  nol" kini dengan batasnya (butir 3, Saran); risiko 1a berkata terang bahwa
  di cabang probe tidak diketahui apakah master lama menerima tulisan; judul
  D14t tidak berkata "dibuka oleh promote ini"; D38 punya tepat satu ekor;
  tanpa kanal replikasi tidak ada relay log yang diterapkan (1a); D47 berkata
  "atau tidak bisa diperbaiki" dan pertanyaan pemilik 2 menyebut master lama
  yang dikarantina; **Kunci kembali** dijawab D46 pada agent versi apa pun.
  Dua minor tentang cap batal hilang bersama pemotongan.
- Yang tidak bisa dibuat aman di bentuk kecil ada di Risiko tersisa butir 3:
  kelanjutan tanpa pertanyaan selagi master lama tidak terbaca dan tanpa
  bukti; permintaan promote darurat lama yang tiba sesudah pembatalan; syarat
  T14t yang dinilai orang; sel "terkunci untuk aplikasi saja" tanpa tombol.

### Putaran keempat: pemeriksaan akhir revisi 3 (S1, S2, sebelas minor)

R1 sampai R3 dinyatakan tertutup dan tabel keadaan utuh. Semua yang diminta
diambil; tidak ada putaran tinjauan lagi.

- **S1** diterima dan diperiksa di kode: tombol **Kunci kembali** tampil
  selagi replika tidak terkunci penuh (`internal/panel/monitor/status.go:177`,
  `internal/panel/web/handlers_mysql.go:1338`), dan tiga teks agent
  menyebutnya untuk kandidat yang terkunci untuk aplikasi saja. D46 kini
  hanya untuk kandidat yang terbaca `read_only` OFF dan pekerjaannya tidak
  digantikan (butir 3, Perilaku 8; baris pertama tabel; U15).
- **S2** diterima: empat kalimat pertanyaan pemilik 1, kalimat butir 3 di
  Ringkasan dan Pendekatan (c) ditulis ulang dari usul peninjau.
- **Kalimat 1a tentang langkah relay log yang gagal** ditambahkan: tidak ada
  `restore`, sisanya dilaporkan, promote dituntaskan.
- **Sisa f** diambil dalam bentuk yang lebih ketat (Perilaku 1 dan 1a(ii)),
  dengan harganya di Risiko tersisa. **Sisa e**: uraiannya dibetulkan, dan
  pembatalan bersyarat pada kata agent master lama sendiri bahwa tidak ada
  kunci promote (Perilaku 6, D14w, U16). **Bukan** pada catatan kunci panel,
  seperti usul peninjau: catatan itu masih berdiri sampai tenggatnya sesudah
  `unlock-master`, dan akan menahan pembatalan sampai sekitar 41 menit di
  keadaan yang paling biasa. **Sisa a dan c**: kalimatnya dibetulkan.
- Minor 4, 6, 7, 8, 9, 10 dan 11 diambil. Minor 6 diperiksa di kode
  (`internal/agent/cli.go:883-925`, `A/quarantine.go:97-121`) dan tetap
  diukur dulu (U13 (h)).
- Diserahkan ke rencana: mengukur U13 (f) sampai (h), U16 dan kasus kedua U15
  sebelum kodenya ditulis; apa yang ditampilkan panel sesudah administrator
  menjadikan server master dengan tangan di keadaan harga sisa f (jalan yang
  sama dengan D5k butir 2).
