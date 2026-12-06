# Rencana 5b-3 bagian B: Tambahan Rancangan (lima temuan dari bagian A)

- Tanggal: 2026-12-06
- Status: rancangan **revisi 1**, sesudah dua tinjauan (tinjauan rancangan dan
  pertanyaan pelaksana); menunggu persetujuan pemilik. Belum ada kode butir-butir
  ini yang ditulis. Jawaban atas tiap temuan ada di bagian terakhir.
- Asal: ruling R42 sampai R44, R45 butir 1, R48, R50, R51, R53 sampai R56 dan
  butir Task 22 M-4 di `docs/superpowers/ledgers/2026-11-27-05b3a-ledger.md` dan
  `…-05b3a-deferred-minors.md`.
- Dibangun di atas: cabang bagian A pada `0fa2d3d`. Menambah, tidak mengganti,
  spek `2026-11-27-rencana-5b-3-sisa-audit-5b2-design.md` ("spek 5b-3"); teks
  T13, T14t dan T14u spek itu berubah (butir 2 dan 3), dan satu aturan bagian
  A berubah: kapan titik tak kembali dicatat (butir 3, Perilaku 2).
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`. Semua "hari ini" di bawah dibaca penulis dari
  kode pada `0fa2d3d` (untuk revisi 1: pohon kerja pada `7011542`); tidak ada
  test yang dijalankan.

Bagian A selesai dan ditinjau. Selama pengerjaannya muncul lima keadaan yang
tidak dicakup spek 5b-3 dan butuh keputusan rancangan sebelum rencana bagian B
ditulis. Dokumen ini memberi satu saran per butir, dengan harga untuk operator
ditulis terang. Ukurannya tetap: tidak boleh ada dua master yang menerima
tulisan, data hilang atau bercabang, master baca-saja tanpa jalan keluar,
promote setengah jalan yang tidak bisa dituntaskan, atau teks yang salah.

## Ringkasan untuk pemilik

Lima keadaan langka di sekitar promote dan bangun ulang masih bisa berakhir buruk atau buntu. Dokumen ini menutup kelimanya. Tiga hal butuh keputusan pemilik; isi dokumen ditulis untuk jawaban yang disarankan.

**Tiga pertanyaan untuk pemilik**

1. **Calon master sudah terbuka untuk ditulis, tetapi tidak terbukti promote dari panel yang membukanya.** Contoh: servernya mati tepat saat dibuka dan baru hidup lebih dari satu jam kemudian. Pengguna melihat kotak pilihan di halaman pekerjaan.
   - A: hanya ada tombol "Batalkan promote". Server itu dikunci lagi, master tetap yang lama, tidak ada data yang dihapus. Harganya: bila server itu ternyata sudah dipakai sebagai master, ia terkunci beberapa menit sampai promote diulang dengan pemeriksaan penuh; yang sudah ditulis ke sana tetap tersimpan di sana.
   - B: ada juga tombol "Teruskan promote" dengan kata sandi. Risikonya: server yang terbuka karena sebab lain menjadi master tanpa diperiksa, dan data terbaru di master lama tertinggal.
   - Saran: **A**, karena A tidak pernah menghapus data dan selalu ada langkah berikutnya.
2. **Master mati, dan satu-satunya server yang tersisa adalah replika yang ditahan dan memuat transaksi sendiri.** Aturan sekarang menolak promote darurat ke server seperti itu, jadi pengguna tidak punya tombol apa pun.
   - A: promote darurat ke server itu diizinkan bila tidak ada replika lain yang layak. Sebelum menekan, pengguna melihat sejak kapan server itu tertinggal dan berapa transaksi sendirinya. Risikonya: isinya tidak sama persis dengan master yang mati.
   - B: tetap ditolak. Layar berkata tidak ada tombol dan menyebut perintah untuk administrator di server itu. Harganya: tidak ada database sampai administrator datang.
   - Saran: **A**, karena server itu satu-satunya salinan yang masih ada; menolaknya tidak menyelamatkan data apa pun.
3. **Butir 5: tombol "Teruskan promote" dibangun atau tidak.** Tombol itu menjadikan kandidat master beserta transaksinya sendiri, selagi kandidat memuat semua isi master.
   - A: dibangun. Sesudah tinjauan caranya menjadi kecil, dan ini satu-satunya pilihan di kotak itu yang tidak meninggalkan data.
   - B: tidak dibangun. Hanya ada "Buka master"; bila transaksi kandidat diperlukan, pengguna harus memanggil administrator.
   - Saran: **A**, karena tanpa tombol itu jalan yang tidak kehilangan data hanya bisa ditempuh administrator.

**Lima butir, satu kalimat masing-masing**

1. Promote yang tidak terlihat master lama: kedua server memasang tanda kecil dan saling membacanya sebelum melangkah. Pengguna tidak mengerjakan apa pun.
2. Replika yang "ditahan" tanpa jalan keluar: tombol Start replika menjadi jalan keluarnya, dan isi server dibandingkan dulu dengan master; berbeda berarti Resync ulang. Harganya: Start replika kadang ditolak, dengan sebabnya.
3. "Ulangi" sesudah master dibuka dengan tangan: panel berhenti dan bertanya, dengan kata sandi; satu perintah baru untuk administrator menggantikan lima langkah tangan.
4. Persetujuan bangun ulang yang tidak berakhir: ditutup. Harganya: satu persetujuan lagi di server itu sesudah kejadiannya.
5. Master tetap terkunci karena kandidat memuat transaksi sendiri: kotak pilihan dengan kata sandi menggantikan perintah administrator, dan tidak ada data yang dihapus. Harganya: satu keputusan, dan replika itu harus di-Resync.

Urutan pengerjaan yang disarankan: butir 2, 1, 3, 5, 4. Semuanya hanya bisa diukur di MySQL 8.0.46.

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
   cap batal (butir 3); pemeriksaan 2 menit (hanya `openWrites`:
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

Pertanyaan pemilik 2 dijawab A di bawah. *Bila dijawab B:* pengecualian di
Perilaku 6 tidak dibangun; baris tabel "ada transaksi sendiri, tidak ada
replika lain" dan D5c berkata tidak ada tombol dan menyebut perintah root yang
sama dengan D5k.

### Perilaku

1. **Catatan tahan** (berkas disinkron: master lama, waktu, sebab). Ditulis:
   - saat `restore` menahan, sebelum teksnya dikembalikan;
   - oleh *perintah tahan* (butir 3 dan 5);
   - oleh `mysql.setReadOnly` on pada server berpin replika yang `read_only`-nya
     OFF **dan** punya catatan promote. Tanpa catatan promote tidak: langkah
     muat data memakai perintah yang sama (Fakta);
   - saat agent menyala dan menemukan: pin replika, catatan promote, replikasi
     berhenti, kedua bendera ON. Ini menangkap server yang ditahan agent bagian
     A sebelum pembaruan, dan agent yang mati di antara menahan dan mencatat.

   Setiap penulisan catatan tahan menghapus tanda "terbuka" di catatan promote
   (butir 3). Laporan kesehatan dan `mysql.status` membawa field opsional
   "ditahan sejak".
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
   Promote **darurat** menerimanya bila semua aturan lain lolos, dengan satu
   pengecualian baru: kandidat yang ditahan boleh memuat transaksi di luar
   master **bila tidak ada replika lain yang layak**. Aturan "paling mutakhir"
   tidak disentuh, karena pengecualian hanya berlaku saat kandidat itu
   sendirian. Dialog promote darurat untuk kandidat yang ditahan menampilkan
   D42.
7. Jalan keluar per keadaan (sebab (a), (b), (c) hanya mengubah penjelasan):

   | Keadaan server yang ditahan | Jalan keluar | Kalimat D5 |
   |---|---|---|
   | master terbaca, tanpa selisih | **Start replika** | D5a |
   | master terbaca, ada selisih, master tidak terkunci untuk server ini | **Resync ulang** (dialognya D34) | D5a |
   | master terkunci oleh promote ke server ini | pekerjaan promote itu: **Buka kunci promote**, atau kotak butir 5 | D5b |
   | master tumbang, tanpa transaksi sendiri | promote darurat ke server ini, atau ke replika lain (server ini lalu mengikuti master baru lewat Perilaku 4) | D5c |
   | master tumbang, ada transaksi sendiri, ada replika lain yang layak | promote darurat ke replika lain; server ini lalu "Perlu dibangun ulang" | D5c |
   | master tumbang, ada transaksi sendiri, tidak ada replika lain yang layak | promote darurat ke server ini (pengecualian butir 6) | D5c |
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
- D40, dari agent: `server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan "Kunci kembali" di halaman replika ini dulu, lalu "Start replika" lagi`
- D41, dari agent: `promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan promote itu berakhir, lalu tekan lagi`
- D42, tambahan dialog promote darurat untuk kandidat yang ditahan: `Server ini ditahan sejak %s dan tidak menerima data dari master sejak itu: semua tulisan ke master sesudahnya tidak ikut.` dan, bila ada: `Server ini memuat %d transaksi yang tidak ada di master; transaksi itu menjadi bagian master baru.`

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
  pengecualian (sendirian: layak; ada replika lain yang layak: tidak); akun
  dikirim; D5a sampai D5k di tiap baris tabel; D42.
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
  0.2.0 sebelum pembaruan tidak bisa dikembalikan; kandidat promote yang belum
  tuntas tetap ditahan lewat perintah tahan (butir 3).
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
- **Titik tak kembali itu dicatat sebelum agent kandidat menerima kelanjutannya.**
  Agent melanjutkan di server yang sudah bisa ditulis hanya dengan catatan
  promote berumur di bawah satu jam, menurut jamnya sendiri; yang lebih tua
  ditolak **dan dihapus** (`A/promote.go:57`, `:489-496`). Catatan itu ditulis
  saat tulis dibuka (`A/promote_open.go:114`, `:168`). Sesudah dihapus,
  percobaan berikutnya ditolak "tanpa catatan promote" (`A/promote.go:482-486`).
  Jadi kandidat yang hidup lagi sesudah lebih dari satu jam sudah hari ini
  berakhir di promote yang tidak bisa dituntaskan.
- Langkah berikutnya mengkarantina master lama. Agent master lama hanya
  memeriksa bahwa master baru bisa ditulis dan memuat transaksinya; ia tidak
  memeriksa apakah dirinya sendiri sedang dipakai dan memuat tulisan yang lebih
  baru (`A/quarantine.go:20-34`). Bila agent master lama offline, karantina
  ditunda dan pekerjaan terus sampai master berpindah dan replika lain
  mengikutinya (`P/promote.go:777-781`, `:814-821`).
- Agent menolak mengunci lagi server yang dipin master (`A/pins.go:927`).
- Permintaan promote yang dibaca agent terlambat tetap lolos pemeriksaan 2
  menit: akhir kunci dihitung dari saat permintaan *diterima*
  (`A/promote.go:137`, `:180-184`).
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
  yang berjalan, kedua bendera ON, dan permintaan promote yang sudah dibuat
  tidak akan membuka. Menggantikan langkah 1 sampai 3 dan 5 README.
- Cap batal berupa waktu ("pekerjaan yang mulai sebelum cap") dibuang: ia
  membandingkan dua jam dinding, dan permintaan yang dibaca terlambat lolos.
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
kandidat bisa ditulis tidak pernah ditahan", hanya di keadaan ini. Perilaku 2
mengubah satu aturan bagian A di semua promote: kapan titik tak kembali
dicatat.

Pertanyaan pemilik 1 dijawab A di bawah. *Bila dijawab B:* "Teruskan promote"
juga ditawarkan saat agent berkata "tidak bisa dilanjutkan" tetapi catatan
promote dari master lama itu ada; dialognya mendapat satu kalimat ("agent
tidak bisa membuktikan promote ini yang membuka server itu") dan permintaannya
membawa field yang membuat agent menerima catatan itu tanpa batas umur. Tanpa
catatan sama sekali tetap ditolak.

### Perilaku

1. **Catatan promote yang membuktikan pembukaan.** Agent menandai catatan
   promote "terbuka" begitu ia sendiri melihat `read_only` OFF sebagai hasil
   pernyataannya: dijawab OK, dijawab galat tetapi terbaca terbuka, atau
   dipastikan `settleOpen` dalam pekerjaan yang sama. Catatan bertanda itu
   boleh dilanjutkan **tanpa batas umur**; tidak ada jam yang dibandingkan.
   Catatan tanpa tanda memakai batas satu jam seperti sekarang. Penolakan
   **tidak lagi menghapus catatan** (teksnya D37). `mysql.status` melaporkan
   master lama di catatan itu dan "bisa dilanjutkan: ya atau tidak" menurut
   aturan agent sendiri; "ya" juga bila server sudah dipin master oleh promote
   dari master lama itu.
2. **Titik tak kembali** dicatat panel hanya dari hasil pekerjaan
   `mysql.promote` yang berhasil (`P/promote.go:731`), tidak lagi dari
   pembacaan bendera (dua tempat di Fakta). Jawaban "pekerjaan dimulai" belum
   cukup: agent memeriksa catatannya di dalam pekerjaan itu. Selama belum
   dicatat, pekerjaan tetap "selesai sebagian", kunci master tetap tidak dibuka
   dari panel, dan setiap "Ulangi" membaca kandidat lagi.
3. **Bukti "master lama dibuka sesudah dikirim"**, disimpan di keadaan
   pekerjaan: untuk promote terencana, laporan langsung atau pembacaan langsung
   master lama dengan `read_only` OFF sesudah waktu kirim, atau catatan kunci
   yang dihapus oleh laporan seperti itu. Untuk promote darurat: hanya bila
   ekor T14u pernah berlaku (master lama kembali terkunci) dan kemudian terbaca
   `read_only` OFF. Bukti itu milik satu pengiriman: dihapus saat pekerjaan
   dicatat "tidak terkirim". Promote darurat biasa (master lama mati selagi
   bisa ditulis) tidak pernah mendapat bukti ini dan berjalan seperti sekarang.
4. **Di "Ulangi" dan di jalur gagal**, saat kandidat terbaca bisa ditulis,
   panel membaca master lama (10 detik):

   | Master lama | Bukti | Hasil |
   |---|---|---|
   | terbaca bisa ditulis | terencana: ada atau tidak; darurat: ada | kotak, judul D14 |
   | tidak terbaca | ada | kotak, judul D14u |
   | kedua bendera ON, memuat transaksi yang tidak ada di kandidat | ada | kotak, judul D14k |
   | lainnya | | tanpa kotak |

   Tanpa kotak: agent berkata "bisa dilanjutkan" (atau agent 0.2.0, yang tidak
   melaporkannya) → `mysql.promote` dikirim seperti sekarang; agent berkata
   "tidak" → tidak ada yang dikirim, jawaban D38 dengan satu tindakan "Batalkan
   promote". Kotak tidak mengirim apa pun dan pekerjaan tetap "selesai
   sebagian".

   | Tindakan di kotak | Ditawarkan bila | Bila tidak: kalimat |
   |---|---|---|
   | "Teruskan promote" | agent berkata "bisa dilanjutkan", atau agent 0.2.0 | D14n |
   | "Batalkan promote" | pin kandidat masih replika dan agent kandidat versi panel | D14p (pin master) · D14v (agent lama) |

   Selalu ada satu tindakan atau satu langkah yang disebut: kandidat berpin
   master selalu "bisa dilanjutkan".
5. **Karantina tertunda** sesudah master berpindah dikirim seperti sekarang,
   tanpa pertanyaan: tidak ada lagi yang bisa dipilih di panel, dan menunggu
   berarti dua server tetap bisa ditulis. Bila laporan langsung pertama master
   lama menunjukkan ia bisa ditulis, log pekerjaan mendapat D39.
6. **Perintah tahan** (satu perintah agent, untuk butir ini dan butir 5; juga
   yang dikirim panel untuk tombol **Kunci kembali** pada kandidat promote yang
   belum tuntas, yang kini meminta kata sandi). Agent: menolak selagi ada
   permintaan promote di agent itu, atau pin bukan replika (D33); mengambil
   tanda buka-tulis butir 1 (tidak dapat → D1); mengganti cap batal bila id
   yang dibawa permintaan sama dengan cap sekarang (Perilaku 9); bila belum
   kedua bendera ON: `STOP REPLICA`, kedua bendera ON tersimpan; menulis
   catatan tahan (butir 2); melepas tanda; menjawab bendera, set GTID dan cap
   barunya.
7. **Tindakan "Batalkan promote"** (kata sandi setiap kali, diaudit): panel
   mengirim perintah tahan. Baru sesudah agent menjawab "terkunci" panel
   menggagalkan pekerjaan dan promosinya, mencatatnya "tidak terkirim"
   (supaya jalur buka kunci yang ada berlaku), menghapus bukti, dan mencatat
   D17.
   Ditolak agent → tidak ada yang berubah, kotak tetap. Kandidat lalu mengikuti
   butir 2; master yang masih terkunci oleh promote itu dibuka lewat jalur yang
   ada (**Buka kunci promote**, atau kotak butir 5).
8. **Tindakan "Teruskan promote"** (kata sandi setiap kali, satu centang,
   diaudit): pilihan disimpan dan tidak ditanyakan lagi; `mysql.promote`
   dikirim; titik tak kembali menurut Perilaku 2. Agent menolak → kotak tampil
   lagi dengan tindakan yang masih mungkin.
9. **Cap batal adalah id acak, bukan waktu.** Agent menyimpannya di berkas dan
   melaporkannya di `mysql.status`. Panel membacanya langsung saat pekerjaan
   promote dibuat (tidak terbaca → promote tidak dimulai), menyimpannya di
   pekerjaan itu, dan mengirimnya dengan setiap `mysql.promote` dan perintah
   tahan pekerjaan itu. Agent, sesudah mengambil tanda buka-tulis dan sebelum
   menulis catatan promote: id permintaan tidak sama dengan cap sekarang →
   batal (D24). Permintaan tanpa field dihitung "belum pernah ada cap".
   - Akibatnya: permintaan mana pun yang dibuat sebelum cap diganti ditolak,
     kapan pun agent membacanya, dan "Ulangi" pekerjaan lama juga. Pekerjaan
     itu lalu terbukti "tidak terjadi" dan masternya dibuka lewat pemeriksaan
     agent master.
   - Promote baru membawa cap baru: keputusan baru berkata sandi. Yang
     terencana harus mengunci master lagi, dan agent master menolak selagi
     kunci lama berdiri (`A/promote_lock.go:183-188`).
   - Perintah tahan mengganti cap hanya bila id yang dibawanya sama dengan cap
     sekarang; pekerjaan itu lalu memakai cap baru dari jawabannya. Bila root
     sudah mengganti cap lebih dulu, pekerjaan itu tidak mendapat cap baru dan
     setiap `mysql.promote`-nya ditolak D24.
10. **`sudo dbpanel agent cancel-promote`** (di kandidat):
    - ada catatan promote yang menyebut sambungan → sambungan itu dipastikan
      berakhir dulu (`settleOpen`); belum → D20. Catatan tanpa id sambungan
      (ditulis agent 0.2.0, `A/promote_open.go:359-360`) → D20 sampai MySQL
      server ini dimulai ulang sekali sesudah perintah ini pertama melihatnya;
    - mengambil tanda buka-tulis butir 1 dengan sesinya sendiri; tidak dapat →
      D20;
    - selagi memegangnya membaca bendera. `1 1` → mengganti cap, mencetak D19.
      `1 0` → bertanya D22; atas "ya" menyimpan `super_read_only` ON lalu
      seperti `1 1`. `read_only` OFF → D21. MySQL tidak menjawab → D23.
11. T14t dan T14u diganti D18 dan D18u bila versi agent kandidat yang terakhir
    dilaporkan sama dengan panel; lebih lama atau tidak diketahui → D18v.
    Peringatan D13 tampil di halaman pekerjaan dan halaman master selama bukti
    Perilaku 3 ada dan pekerjaannya "selesai sebagian".
12. Versi campuran, agent kandidat 0.2.0: tidak melaporkan "bisa dilanjutkan"
    (panel mengirim dan agent memutuskan, seperti sekarang, tetapi titik tak
    kembali tidak lagi dicatat lebih dulu, jadi penolakan agent tidak
    mengunci pekerjaan); "Batalkan promote" tidak ditawarkan (D14v), tombol
    **Kunci kembali** tetap bekerja dengan perintah lama, tanpa catatan tahan;
    field cap diabaikan
    agent itu dan perintah `cancel-promote` tidak ada (D18v).

### Teks baru

- D13, peringatan: `Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s.`
- D14, judul kotak (tabel Perilaku 4), selalu diikuti kalimat bukti dan `Panel tidak memilih sendiri dan tidak mengubah apa pun. Pilih tindakan di bawah.`
  - D14: `Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s (kandidat, dibuka oleh promote ini).`
  - D14u: `Kandidat %s bisa ditulis. Master %s tidak bisa dibaca sekarang; terakhir terbaca, ia bisa ditulis lagi sesudah promote ini dikirim.`
  - D14k: `Kandidat %s bisa ditulis. Master %s sekarang terkunci, tetapi sempat dibuka sesudah promote ini dikirim dan memuat transaksi yang tidak ada di kandidat.`
  - Kalimat bukti: D14a `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data.` · D14b sama dengan `"Teruskan promote"` · D14c `Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data.` · D14d `Isi kedua server belum bisa dibandingkan.`
  - D14n: `"Teruskan promote" tidak ditawarkan: agent %s tidak bisa membuktikan bahwa promote ini yang membuka server itu.`
  - D14p: `"Batalkan promote" tidak ditawarkan: %s sudah menyelesaikan promote di sisinya. Untuk membatalkannya, jalankan di server itu: sudo dbpanel agent set-role replica, lalu buka halaman ini lagi.`
  - D14v: `"Batalkan promote" tidak ditawarkan: agent %s versi lama. Perbarui agent itu, lalu buka halaman ini lagi.`
- D15, tombol dan dialog: `Batalkan promote: kunci lagi %s` / `Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan; master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.`
- D16, tombol, dialog dan centang: `Teruskan promote ke %s` / `Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / `Saya mengerti aplikasi yang masih menulis ke %s akan terhenti.`
- D17, log sesudah batal: `Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.` Bila catatan kunci pekerjaan itu masih berdiri, ditambah: `Master %s masih terkunci oleh promote ini; bukalah dari halaman pekerjaan ini.`
- D27: dicabut. "Batalkan promote" tidak ditawarkan untuk kandidat berpin master (D14p).
- D18, menggantikan T14t: `Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali, jalan keluarnya dua perintah root, dalam urutan ini. (1) Di server kandidat: sudo dbpanel agent cancel-promote, dan lanjut hanya bila perintah itu berkata server itu aman; bila host kandidat mati sama sekali, lewati langkah ini. (2) Di server master: sudo dbpanel agent unlock-master. Bila host kandidat yang mati kelak menyala lagi: jangan arahkan aplikasi ke sana, dan buka pekerjaan promote ini lebih dulu.`
- D18u, menggantikan T14u: kalimat pertama T14u, lalu `Bila kandidat promote darurat ini tidak akan kembali: jalankan sudo dbpanel agent cancel-promote di server kandidat promote darurat ini dan di server kandidat promote terencana sebelumnya (lewati server yang host-nya mati sama sekali), lanjut hanya bila keduanya berkata server itu aman, lalu di server master lama: sudo dbpanel agent unlock-master. Bila host yang mati kelak menyala lagi: buka pekerjaan promote ini lebih dulu.`
- D18v (dan D18u dengan cara yang sama), bila agent kandidat versi lama atau tidak diketahui: `Master %s tetap baca-saja selama itu. Bila kandidat tidak akan kembali: ikuti langkah di Panduan, bagian "Ulangi promote", keadaan 2 (agent kandidat versi lama tidak mengenal perintah cancel-promote). Bila host kandidat yang mati kelak menyala lagi: jangan arahkan aplikasi ke sana, dan buka pekerjaan promote ini lebih dulu.`
- D19, keluaran CLI: `Server ini aman: baca-saja, tidak sedang membuka tulis, dan perintah promote yang dibuat sebelum saat ini tidak akan membukanya. Bila panel menyebut server lain juga, jalankan perintah ini di sana dulu. Sesudah itu: bila agent server ini tersambung ke panel, tekan "Ulangi dari tahap ini" pada pekerjaan promote itu dan ikuti petunjuknya; bila tidak, jalankan di server master lama: sudo dbpanel agent unlock-master. Jangan mulai promote baru ke server ini sebelum master lama dibuka.`
- D20: `MySQL server ini sedang menjalankan perintah pembuka tulis dari promote, atau sambungan lain memegang tandanya (id %d). Jangan buka master lama. Jalankan perintah ini lagi sebentar lagi; bila tetap begini, mulai ulang MySQL server ini lalu jalankan perintah ini lagi.`
- D21: `Server ini sudah bisa ditulis (read_only mati). Jangan buka master lama. Sesudah agent server ini tersambung ke panel, tekan "Ulangi dari tahap ini" pada pekerjaan promote itu.`
- D22, pertanyaan: `Server ini terkunci untuk aplikasi saja (read_only aktif, super_read_only mati), jadi belum pasti. Bila server ini sedang memuat data (Resync ulang, Buat replika), jawab tidak dan tunggu sampai selesai. Ketik ya untuk mengunci penuh server ini sekarang: ` · jawaban lain: `Dibatalkan. Jangan buka master lama.`
- D23: `MySQL server ini tidak menjawab, jadi keadaannya belum diketahui. Jangan buka master lama. Nyalakan MySQL server ini lalu jalankan perintah ini lagi. Bila MySQL ini tidak bisa dinyalakan: nonaktifkan layanan MySQL-nya supaya tidak menyala sendiri, lalu perlakukan server ini sebagai host yang mati seperti petunjuk di panel.`
- D24, dari agent, sebab batal: `permintaan promote ini dibuat sebelum promote dibatalkan di server ini (perintah root cancel-promote, atau "Batalkan promote" di panel); tulis tidak dibuka`
- D37, dari agent, menggantikan dua penolakan `checkResume` yang menyebut nama perintah: `server ini bisa ditulis (read_only=OFF), tetapi agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s); promote tidak dilanjutkan dan tidak ada yang diubah. Bila tidak ada aplikasi yang menulis ke server ini, kunci lagi dengan tombol "Kunci kembali" di halaman replikanya, lalu ulangi promote` dengan sebab `tidak ada catatan promote` · `catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam`
- D38, jawaban "Ulangi" tanpa kotak: `Kandidat %s bisa ditulis, tetapi agent-nya tidak bisa membuktikan bahwa promote ini yang membukanya, jadi panel tidak meneruskan promote ke sana. Tidak ada yang diubah. Tindakan yang tersedia: "Batalkan promote" (server itu dikunci lagi dan ditahan; tidak ada data yang dihapus).`
- D39, log: `Master lama %s terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini tidak ada di master %s; ambil lewat kotak "Master lama" di halaman server itu.`

### Verifikasi

- Unit panel (agent palsu): dua tabel Perilaku 4 untuk kedua jenis promote dan
  untuk agent 0.2.0; titik tak kembali hanya dari hasil pekerjaan, juga saat
  agent menolak sesudah menjawab "pekerjaan dimulai"; bukti tersimpan lintas
  restart panel dan hilang saat "tidak terkirim"; kedua tindakan menolak tanpa
  token; "Batalkan" tidak menggagalkan pekerjaan bila agent menolak; promote
  darurat biasa dengan master lama bisa ditulis tetap diteruskan tanpa
  pertanyaan; karantina tertunda dikirim tanpa pertanyaan dengan D39; cap
  dibaca saat pekerjaan dibuat dan dikirim; D13 sampai D39.
- Unit agent: catatan bertanda "terbuka" dilanjutkan pada umur berapa pun;
  tanpa tanda ditolak sesudah satu jam **tanpa dihapus**; penulisan catatan
  tahan menghapus tanda; permintaan dengan cap lama ditolak D24 kapan pun
  dibaca; perintah tahan di tiap penolakan; aturan cap Perilaku 9.
- mysqld sungguhan: `cancel-promote` di tiap keadaan Perilaku 10; pekerjaan
  promote yang ditahan di titik uji sebelum mengambil tanda, `cancel-promote`
  dijalankan, pekerjaan batal dengan D24 (tanpa memakai jam).
- Ujung ke ujung: promote terencana, mysqld kandidat dimatikan sesudah
  terbuka, `unlock-master` di master, tulis ke master, kandidat dinyalakan,
  "Ulangi" → D14; "Batalkan promote" → master tetap, kandidat ditahan. Sama,
  dengan jam agent kandidat dimajukan dua jam sebelum dinyalakan: "Teruskan
  promote" menuntaskan promote.
- Tidak bisa dibuktikan di sini: host yang sungguh mati; `systemctl`.

### Risiko tersisa

- Saat host kandidat yang sudah terbuka menyala, dua server memang bisa
  ditulis sampai operator memilih; panel menandainya, tetapi aplikasi yang
  diarahkan orang ke server itu tidak dicegah. Keputusan berkata sandi
  memperpanjang keadaan itu selama operator belum memilih.
- Sesudah `cancel-promote` berkata aman, keputusan promote **baru** berkata
  sandi masih bisa membuka kandidat itu (D19 melarangnya). Promote terencana
  baru tertahan kunci lama; promote darurat baru hanya bila master tidak
  terjangkau dari kandidat.
- Root yang melewati `cancel-promote` padahal host kandidat hidup: seperti
  sekarang, dengan pertanyaan C9.
- Catatan bertanda "terbuka" berlaku tanpa batas umur: server yang dibuka
  promote, dikunci dengan tangan di luar panel, lalu dibuka lagi dengan
  tangan, masih bisa dilanjutkan promote yang sama.
- Bila panel tidak pernah melihat master lama bisa ditulis sebelum karantina
  dikirim (agent master terputus terus), tulisan di sana baru terlihat lewat
  D39.
- Panel yang dibobol tetap bisa mengkarantina master lama begitu kandidat bisa
  ditulis (sudah begitu sekarang).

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
   - Panel mengirim *perintah tahan* (butir 3, Perilaku 6) ke agent kandidat.
     Ditolak (D33, D1) → tidak ada yang berubah.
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
   memuat semua isi master dan cap batal kandidat masih cap pekerjaan ini):
   panel mengirim `mysql.promote` pekerjaan itu dengan kunci yang berdiri,
   tanpa langkah "Kunci master" dan "Replika mengejar". Untuk tindakan ini
   saja panel melewati dua aturannya: "memuat transaksi di luar master" dan
   "ditahan atau berhenti". Agent kandidat sendiri yang membuktikan (Fakta):
   memuat semua isi master, master terkunci; lalu tanda butir 1 dan pembacaan
   ulang master sebelum membuka. Sisa waktu kunci tidak berperan: penjaga
   master tidak pernah membuka di samping kandidat seperti itu. Berhasil →
   langkah promote yang ada (karantina dan seterusnya). Ditolak agent →
   pekerjaan dicatat "tidak terkirim" lagi dan kotak tampil lagi.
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
  Kalimat bukti: D28a `%s sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di %s.` · D28b `%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.` · D28n, sesudah D28a bila cap kandidat bukan lagi cap pekerjaan ini: `"Teruskan promote" tidak ditawarkan: promote ke %s sudah dibatalkan di server itu.`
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
  tiap sebab D33; menahan dua kali tidak mengubah apa pun.
- mysqld sungguhan: kandidat diberi satu transaksi sendiri, master dikunci →
  "Buka master" membuka; satu transaksi lagi disisipkan di antara persetujuan
  dan perintah → D32, master tetap terkunci, lalu **"Teruskan promote" pada
  kandidat yang sudah ditahan itu menuntaskan promote**; sama sesudah tenggat
  kunci lewat.
- Unit panel: kotak hanya di keadaan Perilaku 1; kedua tindakan menolak tanpa
  token; "Teruskan promote" tidak mengirim kunci atau menunggu replika, dan
  hanya melewati dua aturan yang disebut; D28a, D28b, D28n, D44, D45; D36 di
  tiap pasangan versi.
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
  catatan tahan, cap batal, tanda "terbuka" dan tanda "dipakai".
- Bentuk "Start replika dengan bukti": parameter opsional pada
  `mysql.startReplica` atau perintah sendiri. Artinya tidak diserahkan (butir
  2, Perilaku 3).
- Daftar lengkap perintah agent yang menjalankan replikasi dan harus tunduk
  pada catatan tahan (yang terlihat: `A/replication.go:568`, `:587`, `:788`;
  `A/repoint.go:198`, `:233`; `A/promote.go:579`).
- Bentuk perintah tahan dan nama field di `mysql.unlockPromote`; dari mana
  panel membaca kedua set GTID untuk kotak butir 3 dan 5; field
  `mysql.status` yang baru (ditahan sejak, cap batal, master lama di catatan
  promote, bisa dilanjutkan) dan di mana waktu persetujuan dibaca panel.
- Di mana tepatnya D13 dan kotak butir 3 dan 5 ditampilkan; nama status baru.
- Pembagian task, dalam urutan butir 2, 1, 3, 5, 4. Perintah tahan dan
  `cancel-promote` memakai tanda butir 1.
- README dan Panduan: "Ulangi promote" keadaan 2 ditulis ulang di sekitar
  `cancel-promote` (langkah lama tetap, untuk agent 0.2.0, dan D18v menunjuk
  ke sana); bagian "Keamanan" mendapat risiko tersisa kelima butir.
- Minor tinjauan yang tidak ditulis ke rancangan (lihat "Tanggapan").

## Yang belum diketahui dan harus diukur

Semua pada mysqld 8.0.46 sungguhan, sebelum kode butirnya ditulis.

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
- **U6.** Dicabut di revisi 1: "Batalkan promote" memakai perintah tahan
  sendiri, bukan `mysql.setReadOnly`.
- **U7.** Apakah pekerjaan salin memeriksa lagi persetujuan selagi berjalan.
  *Bila ya:* utang butir 4 dibayar baru sesudah pekerjaan agent itu berakhir.
- **U8.** `set-role replica` pada kandidat yang dipin master dan bisa ditulis:
  diterima, dan sesudahnya "Batalkan promote" lalu **Resync ulang**
  mengembalikannya sebagai replika. *Bila tidak:* D14p menyebut hanya
  "hubungi administrator MySQL", dan keadaan itu dilaporkan.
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

## Tanggapan atas tinjauan

Tinjauan rancangan (C1, C2, I1 sampai I10, tujuh minor) dan lima pertanyaan
pelaksana, satu baris masing-masing. Setiap temuan diperiksa penulis di kode.

- **C1** diterima: cap batal menjadi id acak yang dibawa permintaan (butir 3,
  Perilaku 9 dan 10; D19, D24). Ditambah satu aturan yang tidak ada di usul
  peninjau: perintah tahan hanya mengganti cap yang masih cap pekerjaannya,
  supaya tindakan panel sesudah `cancel-promote` tidak menghidupkan lagi
  pekerjaan yang dibatalkan root.
- **C2** diterima, dengan cara lain di dua tempat. (1) "Sesudah agent menjawab
  dengan id pekerjaan" belum bukti: agent memeriksa catatannya *di dalam*
  pekerjaan itu (`A/promote.go:259-265`); titik tak kembali kini dicatat dari
  *hasil* pekerjaan (Perilaku 2). (2) Diterima: penolakan tidak menghapus
  catatan. Ditambah tanda "terbuka" tanpa batas umur (Perilaku 1), supaya
  kandidat yang kembali sesudah berjam-jam tetap bisa dituntaskan tanpa
  membandingkan jam. (3) menjadi pertanyaan pemilik 1.
- **I1** diterima: tanda dibaca dengan pernyataan sendiri sebelum bendera;
  sambungan pemegang khusus (butir 1, Perilaku 1 sampai 3; U1, U3, U4).
- **I2** diterima: penjaga tidak menghentikan replikasi selagi ada permintaan
  promote (butir 2, Perilaku 2; U11).
- **I3** diterima: pertanyaan pemilik 2; D5 dipecah per keadaan, D42, status
  tetap memicu peringatan, saksi penerima ditulis di Risiko (butir 2).
- **I4** sebagian. (b) diterima: aturan saat agent menyala (butir 2, Perilaku
  1). (c) lihat I10. (a) **ditolak dalam bentuk usulnya**: "kunci-lagi selalu
  menahan" akan menahan setiap replika yang baru dimuat, karena langkah muat
  data memakai perintah yang sama (`P/create_replica.go:694`, `:814`, `:895`).
  Gantinya: catatan promote tidak lagi dihapus (C2), kunci-lagi menahan bila
  catatan itu ada, dan panel mengirim perintah tahan untuk kandidat promote
  yang belum tuntas.
- **I5** butir pertama diterima: "Batalkan promote" hanya selagi pin kandidat
  replika, pekerjaan digagalkan sesudah agent menjawab terkunci (D14p; D27
  dicabut). Butir kedua **ditolak dalam bentuk usulnya**: sesudah master
  berpindah panel tidak bertanya sama sekali, karena tidak ada yang bisa
  dipilih dan menunggu berarti dua server tetap bisa ditulis; karantina
  dikirim seperti sekarang dengan D39 (Perilaku 5).
- **I6** diterima dengan satu perbedaan: bila master lama terbaca terkunci
  tetapi memuat transaksi yang tidak ada di kandidat, kotak tetap tampil
  dengan judul yang benar (D14k); meneruskan diam-diam akan meninggalkan
  transaksi itu. Selebihnya seperti usul (D14u, bukti milik satu pengiriman,
  D13 hanya selagi "selesai sebagian").
- **I7** diterima: D19, D21, D22 (kini pertanyaan yang mengunci penuh), D23,
  catatan promote dipastikan dulu (Perilaku 10).
- **I8** diterima: pembaruan kunci dibuang; "Teruskan promote" mengirim
  `mysql.promote` dengan kunci yang berdiri (butir 5, Perilaku 3; U10).
- **I9** diterima: D5b, D7, D40, D41, D45.
- **I10** diterima: D18v, D14v; "Batalkan promote" hanya dengan agent kandidat
  versi panel.
- Minor yang diambil: `server_uuid` kandidat di kunci (butir 1, Perilaku 3);
  jalan keluar D4; **Kunci kembali** pada kandidat promote meminta kata sandi
  (butir 3, Perilaku 6); tanda "dipakai" di berkas sendiri, permintaan akhiri
  menyebut persetujuannya, D43 (butir 4); ekor D44 dan risiko "melewati
  perintah tahan" (butir 5); `mysql.startReplica` di bawah kunci penjaga
  (butir 2, Perilaku 3); baris tabel ancaman (butir 1, Risiko).
- Minor yang diserahkan kepada pelaksana: agent mengakhiri pemegang tanda
  buka-tulis yang bukan akunnya sendiri. Tidak ditulis karena menambah
  mekanisme untuk risiko yang arahnya aman dan sudah tertulis.
- Pertanyaan pelaksana: (1) tiga pertanyaan pemilik di Ringkasan; R42 dan
  penyimpangan butir 3 tetap menunggu pemilik. (2) = I3. (3) permintaan akhiri
  menyebut persetujuannya (butir 4, Perilaku 3). (4) perintah tahan menolak
  selagi promote berjalan (butir 3, Perilaku 6). (5) agent 0.2.0 tidak pernah
  menahan (dibaca di `8caee75`); server yang ditahan agent bagian A ditangkap
  saat agent baru menyala (butir 2, Perilaku 1).
