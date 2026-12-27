# Rencana 5c: Satu Akun Replikasi per Replika dan Pemeriksaan Sertifikat MySQL yang Wajib

- Tanggal: 2026-12-24
- Status: rancangan **revisi 2** (catatan pembangun diselesaikan), menunggu jawaban pemilik atas
  tiga pertanyaan di bawah. Belum ada kode yang ditulis.
- Asal: R-038, R-039, R-108, R-111, R-118 dan R-140 di
  `docs/superpowers/security/2026-11-10-inventaris-risiko.md`, dan keputusan pemilik untuk Rencana
  5c (bagian 1.2).
- Dibangun di atas: `4e2e4fe` (rilis 0.2.133). Aturan yang dibawa: spek 5b-3c dan 5b-3d, termasuk
  aturan S (pernyataan ke MySQL lewat `boundedExec` atau `liftedWrite`), aturan muat, urutan kunci,
  dan "tidak terbaca tidak pernah berarti tidak ada".
- Singkatan jalur: `A/` = `internal/agent/drivers/mysql/`, `P/` = `internal/panel/orchestrator/`,
  `W/` = `web/templates/`. Semua "hari ini" dibaca dari kode di `4e2e4fe`. Tidak ada test atau
  mysqld yang dijalankan; yang belum diukur ditandai U-1 sampai U-14 (bagian 3.2).
- Pilihan penyusun ditandai **[pilihan penyusun]** dengan alasannya.

## Keputusan pemilik atas tiga pertanyaan (2026-12-25)

**Pemilik memilih pilihan A untuk T1, T2 dan T3.** Ketiganya mengikat. Pilihan B di bawah ini
disimpan hanya sebagai catatan tentang apa yang ditimbang.

### T1. Satu login bersama tetap ada, tetapi tanpa hak apa pun

Akun replikasi yang bersama hilang. Tetapi server-server itu juga harus saling membaca keadaan saat
promote ("apakah kamu bisa ditulis?"), dan tanda kunci promote ditulis pada satu nama akun. Bila
login untuk membaca ini juga dikunci ke alamat, satu replika yang ganti alamat membuat pemeriksaan
promote gagal, tepat saat darurat.

- **Pilihan A (disarankan):** satu login periksa bersama, `dbpanel_cek`, **tanpa hak apa pun**:
  tidak bisa membaca data, tidak bisa mengikuti replikasi, tidak bisa menyalin. Hanya bisa masuk
  lewat TLS dan melihat keadaan server. Bila sandinya bocor, pencuri bisa masuk tanpa melihat data,
  membuka banyak sambungan, dan mengganggu satu promote terencana dengan menahan tanda klaimnya
  (jalan keluar yang sudah ada: `sudo dbpanel agent unlock-master`).
- **Pilihan B:** login periksa juga satu per server dan terkunci ke alamat. Sandi yang bocor tidak
  berguna dari tempat lain. Harganya: kode kunci promote yang sudah diuji berat harus ditulis ulang,
  dan alamat yang berubah bisa menghalangi promote.

Saran: **A**. Kebocoran data tertutup di kedua pilihan; B menambah risiko dua master atau promote
yang macet untuk keuntungan kecil.

### T2. Pilihan "Lepas, biarkan replikasi berjalan" dihilangkan

Anda memutuskan akun di master dihapus saat replika dilepas. Tanpa akun itu replikasi pasti
berhenti, jadi pilihan "biarkan replikasi berjalan" di layar **Lepas replika** menjadi janji yang
tidak bisa ditepati.

- **Pilihan A (disarankan):** pilihan itu dihapus. **Lepas replika** selalu menghentikan replikasi
  dan menghapus akunnya. Bila server replika mati, pelepasan tetap berhasil.
- **Pilihan B:** pilihan itu dipertahankan dan akunnya tidak dihapus. Server yang tidak lagi
  dikelola panel terus bisa menyalin semua perubahan data.

Saran: **A**. Pilihan B membuka lagi celah utama yang ditutup rencana ini.

### T3. Replika yang diam saat promote dibatalkan

Bila promote terencana batal, master membuka dirinya lagi sesudah memeriksa semua replika yang
pernah tersambung. Replika yang **tidak menjawab** saat kunci dipasang hari ini dilupakan (R-108).
Rencana ini membuat master membaca ulang replika itu sebelum membuka. Pertanyaannya: bagaimana bila
ia masih diam?

- **Pilihan A (disarankan):** master tetap dibuka seperti hari ini, dan layar pekerjaan menyebut
  replika yang diam. Sisa bahayanya: seseorang menjadikan replika itu master **di luar panel**, dan
  replika itu tidak terjangkau dari master pada kedua pembacaan.
- **Pilihan B:** master tetap baca-saja sampai root menjalankan `forget-replica` atau
  `unlock-master`. Tidak ada sisa bahaya itu, tetapi replika yang sudah lama dipensiunkan (daftarnya
  disimpan setahun) akan menahan aplikasi pada hampir setiap promote yang batal.

Saran: **A**. B membuat gangguan pasti untuk mencegah keadaan yang butuh tindakan orang di luar
panel.

## Ringkasan untuk pemilik

**Yang berubah di layar**

1. **Siapkan master**: tidak ada tombol tambahan. Sertifikat dipasang di dalam pekerjaan ini. Bila
   gagal, pekerjaannya gagal dengan sebab dan cara memperbaikinya, tidak lagi "lanjut dengan
   peringatan".
2. **Buat replika** (juga **Resync ulang** dan bangun ulang): ada satu tahap baru, **Buat akun
   replikasi**, yang berjalan sendiri. Tahap ini mencoba masuk ke master **sebelum** data lama di
   server tujuan dihapus. Replikasi hanya berjalan bila sertifikat master terbukti benar.
3. **Wajibkan pemeriksaan sertifikat TLS** hilang dari halaman master, karena selalu berlaku sejak
   awal.
4. **Lepas replika** dan **Hapus**: akun replika itu ikut dihapus di master. Replika yang mati tetap
   bisa dilepas. Bila master sedang mati, panel mencatatnya dan menghapus akun itu begitu master
   tersambung.
5. **Alamat replika berubah**: replikasi berhenti. Halaman replika menyebut sebabnya dan memberi
   satu tombol, **Perbaiki sambungan replikasi**. Data tidak disalin ulang.
6. **Promote**: tidak ada langkah baru. Master baru dibuatkan akun setiap replika sebelum replika
   itu dipindahkan.

**Yang ditolak padahal dulu boleh**

- Replikasi atau salinan data tanpa pemeriksaan sertifikat.
- Memakai master yang punya akun aplikasi bersertifikat klien, selama akun itu belum diubah (dulu
  berjalan tanpa pemeriksaan).
- Lepas replika sambil membiarkan replikasinya berjalan (T2).
- Agent versi lama. Panel menyebut **Pasang ulang agent**.

**Yang masih bisa salah**

- Komputer lain di belakang alamat keluar yang sama (NAT) tampak sebagai satu alamat bagi master,
  jadi pembatasan alamat tidak memisahkan mereka.
- Sertifikat yang habis masa berlakunya menghentikan replikasi saat replika menyambung lagi. Panel
  memperpanjang sendiri 30 hari sebelumnya bila agent tersambung dan memberi peringatan pada 14
  hari.
- Panel yang dibobol tetap bisa membuat akun dan menyalin data. Itu tidak berubah karena panel
  memang bertugas membuat replika.
- Master lama yang belum dibangun ulang masih menyimpan akun replika lain. Bangun ulang atau matikan
  server itu.

**Pilihan penyusun** (alasan lengkap di bagian yang disebut)

| Pilihan | Alasan singkat | Bagian |
|---|---|---|
| Nama akun memuat nomor server dan 8 huruf acak, selalu baru | akun lama tidak pernah diubah | 5.1 |
| Akun replika hanya boleh mengikuti replikasi; penyalinan memakai akun sementara | akun yang bocor tidak bisa menyalin seluruh data sekaligus | 5.2 |
| Alamat ditemukan dan dicoba sendiri sebelum data dihapus | operator tidak mengisi alamat | 5.4 |
| Satu tombol perbaikan, tanpa kata sandi panel | tidak merusak data, dan Anda minta kata sandi tidak ditambah | 5.10 |
| Sambungan replika di master diputus saat akun dihapus | menghapus akun saja tidak mengakhiri sambungan (U-5) | 5.7 |
| Akun yang tidak dikenal hanya dilaporkan, tidak dihapus | bisa jadi panel baru dipulihkan dari cadangan lama | 5.11 |
| Akun `dbpanel_repl` dari versi lama membuat Siapkan master berhenti | akun itu berlaku dari alamat mana pun | 5.5 |

## 1. Maksud dan alasan

### 1.1 Masalah

Semua replika memakai satu akun, `dbpanel_repl@'%'`, dengan hak mengikuti replikasi dan CLONE.
Sandinya tersimpan di setiap replika. Satu replika yang dibobol, atau dilepas lalu diserahkan ke
orang lain, cukup untuk menyalin seluruh data master dari alamat mana pun, selamanya: panel tidak
punya cara menghapus atau menggantinya (R-038).

Pemeriksaan sertifikat adalah langkah terpisah yang bisa terlupa. Tanpa itu, sandi dikirim ke siapa
pun yang menjawab di alamat master atau alamat bekas replika (R-039, R-111), dan salinan bisa
diambil dari server palsu (R-140).

### 1.2 Keputusan pemilik yang mengikat

1. Satu akun per replika, hanya bisa masuk dari alamat IP replika itu.
2. Pemeriksaan sertifikat wajib, dipasang di dalam **Siapkan master** dan **Buat replika**, tanpa
   langkah tambahan; gagal berarti pekerjaan gagal.
3. Semua pemasangan mulai dari nol; tidak ada jalur pindah dari versi lama.
4. Alamat yang berubah diperbaiki dengan satu tombol, dan panel menyebut sebabnya dengan jelas.
5. Akun dihapus di master saat replika dilepas atau dihapus, juga bila replika mati. Tidak ada
   tombol ganti sandi; bangun ulang memberi akun baru.
6. Sesudah promote, master baru mengenal replika lain tanpa langkah operator.

Ukuran keberhasilannya dari pemilik: "Yang penting tidak ada resiko keamanan dan kehilangan data"
dan "Jangan sampai malah membuat user jadi kebingungan dan repot".

## 2. Tujuan, bukan-tujuan, anti-tujuan

**Tujuan**

- G1. Sandi yang diambil dari satu replika tidak berguna dari alamat lain dan tidak berguna lagi
  sesudah replika itu dilepas.
- G2. Tidak ada sandi, data, atau binlog yang mengalir ke server MySQL yang sertifikatnya belum
  terbukti.
- G3. Setiap replika yang dikelola selalu punya akun di master saat ini, atau satu tombol yang
  membuatnya.
- G4. Setiap akun yang tidak dipakai lagi terhapus, atau tampil di layar sebagai belum terhapus.
- G5. Operator tidak mendapat langkah baru di hari biasa.

**Bukan-tujuan**

- N1. Menahan panel yang dibobol dari membuat akun atau replika baru.
- N2. Autentikasi replika dengan sertifikat klien (pendekatan C, bagian 4.1).
- N3. Mengubah akun aplikasi, akun CDC, atau akun buatan operator.
- N4. Memindahkan pemasangan lama. Kecocokan lama yang tidak menghalangi dibiarkan.
- N5. MySQL selain 8.0.46.

**Anti-tujuan** (tidak boleh terjadi karena rencana ini)

- X1. Dua master yang menerima tulisan, atau tulisan di master yang terkunci atau dikarantina.
- X2. Data replika dihapus lalu ternyata replika tidak bisa masuk ke master.
- X3. Kembali diam-diam ke sambungan tanpa pemeriksaan.
- X4. Akun pada server yang dikarantina dihapus dengan mengangkat `super_read_only`.
- X5. Replika atau master yang macet tanpa tombol atau perintah yang nyata.
- X6. Panel menyuruh agent melupakan replika. `forget-replica` tetap milik root.

## 3. Fakta yang menentukan

### 3.1 Yang sudah dibaca dari kode

| No | Fakta | Tempat | Akibat bagi rancangan |
|---|---|---|---|
| F1 | Hak akun replikasi: `REPLICATION SLAVE, BACKUP_ADMIN` di `'%'`. | `A/users.go:36`, `:248` | dipisah menjadi tiga akun (5.2) |
| F2 | Agent di master yang dipin hanya mau `dbpanel_repl@'%'` dan akun dump; akun yang ada tidak pernah diubah (SEC-42). | `A/pins.go:1180-1247` | aturan "hanya buat dan hapus" dipertahankan |
| F3 | Membaca server lain hanya butuh login: variabel global, `IS_USED_LOCK`, `SHOW GRANTS` milik sendiri. | `A/peer.go:94` | login periksa cukup tanpa hak (T1, U-2) |
| F4 | Tanda kunci promote ditulis pada semua baris `dbpanel_repl` dan hanya sah bila dibaca akun itu. | `A/lifted.go:1311`, `A/peer.go:384-392` | nama login periksa harus sama di semua server |
| F5 | Kandidat memegang tanda klaim lewat login itu di master lama. | `A/promote_lease.go:296` | sama |
| F6 | `mysql.repoint` memakai satu akun untuk membaca dan untuk replikasi, dan menolak bila master baru sama dengan sumber yang dipin. | `A/repoint.go` | akunnya dipisah; perbaikan alamat butuh perintah sendiri |
| F7 | `CHANGE REPLICATION SOURCE` buatan agent selalu menulis host dan port, sehingga relay log dibuang. | `A/replication.go:599` | perbaikan tidak menulis host dan port (U-4) |
| F8 | Replika sebagian memakai `REPLICATE_WILD_DO_TABLE = ('db.%')`; tabel `mysql` tidak ikut. | `A/replication.go:565-583` | replika sebagian tidak punya akun dari master (U-1) |
| F9 | Menghapus akun tidak memutus sesinya. | `A/users.go:422` | sesi diputus sesudah `DROP USER` (U-5) |
| F10 | Alamat server di panel hanya ditulis saat agent dipasangkan. | `internal/panel/store/servers.go:197`, `tokens.go:256` | tombol perbaikan juga memperbarui alamat dan sertifikat |
| F11 | Sertifikat memuat alamat server dan alamat sumber; pembacaan antar server memeriksa alamat itu. | `P/tls.go`, `A/peer_identity.go` | alamat baru butuh sertifikat baru |
| F12 | Sertifikat dimuat tanpa menyalakan ulang MySQL; bila gagal, yang lama dikembalikan. | `A/tls.go` `installTLS`, `rollbackTLS` | aman dijalankan di dalam pekerjaan |
| F13 | Agent menolak memasang sertifikat bila ada akun yang memakai sertifikat klien dengan CA lain. | `A/tls.go` `refuseClientCertAccounts` | menjadi kegagalan dengan jalan keluar (P532) |
| F14 | CLONE memeriksa rantai sertifikat, bukan nama host. | `A/clone.go` `cloneCA` | sisa risiko R-218 |
| F15 | Sambungan yang gagal diverifikasi hanya peringatan saat Buat replika. | `P/create_replica.go:1086`, `:1105` | menjadi kegagalan |
| F16 | Replika yang menolak login membuat kunci promote ditolak (P405, P459); yang tidak menjawab dibuang dari daftar. | `A/promote_lock.go:666`, `:834` | dicatat dan dibaca ulang (5.9, T3) |
| F17 | Lepas replika tidak mengirim apa pun ke master; pilihan "hentikan" gagal bila replika mati. | `P/controls.go` `DetachReplica` | ditulis ulang (5.7) |
| F18 | Sesudah promote, master baru dijamin punya akun bersama, dibuat tanpa binlog bila belum ada. | `A/promote.go:2252` | dipertahankan untuk login periksa |
| F19 | `SwapMaster` memindahkan master topologi dalam satu transaksi. | `internal/panel/store/topologies.go` | daftar akun membandingkan dirinya dengan master saat ini (5.3) |
| F20 | Alamat akun dump dipilih panel dari alamat server, IPv4 dulu. | `P/snapshot.go` | diganti alamat hasil uji (5.4), sehingga NAT ikut tertangani |
| F21 | `last_io_errno` sudah ada di laporan kesehatan. | `internal/proto/mysql.go`, `ReplicaStatus` | tombol muncul dari angka, bukan dari kalimat agent |

### 3.2 Yang belum diketahui dan harus diukur

Diukur pada mysqld 8.0.46 sungguhan **sebelum** tugas yang memakainya. Bila jawabannya tidak ada di
kolom terakhir, berhenti dan kembali ke penyusun.

| No | Pertanyaan | Bila ya | Bila tidak |
|---|---|---|---|
| U-1 | Apakah `CREATE USER`, `GRANT`, `DROP USER` dilewati di replika dengan filter `db.%`? | login periksa dibuat lokal, seperti hari ini | semuanya diterapkan: akun ikut terpasang, dan pembuatan lokal tetap aman karena memeriksa dulu. Hanya sebagian yang dilewati (misalnya `GRANT` tidak): berhenti, karena thread SQL bisa mati |
| U-2 | Apakah akun tanpa hak bisa melakukan semua yang dibutuhkan pembaca, tanda kunci dan klaim, dan ditolak saat mencoba dump binlog, mendaftar sebagai replika, dan CLONE? | T1 pilihan A berlaku | berhenti; T1 dibuka lagi dengan pemilik |
| U-3 | Apakah `REPLICATION SLAVE` saja cukup untuk replikasi GTID, dan `BACKUP_ADMIN` saja cukup untuk donor CLONE? | pembagian hak 5.2 berlaku | hak yang kurang ditambah ke akun sementara saja, tidak ke akun replika |
| U-4 | Dengan thread IO berhenti dan thread SQL berjalan, apakah mengganti user, sandi dan pengaturan TLS tanpa host dan port mempertahankan relay log? | perbaikan 5.10 berlaku | perbaikan menunggu relay log habis diterapkan dulu, lalu menghentikan keduanya |
| U-5 | Apakah sesi Binlog Dump tetap hidup sesudah `DROP USER`, berakhir dengan `KILL`, dan sambungan berikutnya ditolak 1045? | urutan 5.7 berlaku | bila sesi berakhir sendiri, `KILL` tetap dikirim dan tidak merugikan |
| U-6 | Apakah akun `@'<IP>'` cocok saat pencarian nama aktif, dan apa isi `USER()` dengan dan tanpa `skip_name_resolve`? | aturan alamat 5.4 berlaku | alamat diambil hanya dari ujung lokal sambungan, lalu uji masuk memutuskan |
| U-7 | Bagaimana alamat IPv6 dan IPv4 dalam bentuk IPv6 dicocokkan? | bentuk kanonik disimpan | hanya IPv4 dan IPv6 murni diterima; bentuk campuran ditulis sebagai IPv4 |
| U-8 | Apakah kunci cadangan (`LOCK INSTANCE FOR BACKUP`) menahan pembuatan dan penghapusan akun, dan `lock_wait_timeout` membatasinya? | P538 berlaku | batas waktu dari sisi agent, dengan sesi yang dimatikan sesuai aturan S |
| U-9 | Apakah replikasi tetap berjalan saat sertifikat master dimuat ulang, dan gagal saat menyambung lagi dengan sertifikat kedaluwarsa? Nomor error apa? | peringatan yang ada cukup | perpanjangan otomatis menghentikan replikasi sebentar; dicatat di README |
| U-10 | Apakah CLONE dan dump semua database membawa akun sementara, dan `DROP USER IF EXISTS` berikutnya sampai lewat replikasi? | tidak ada sisa akun | akun sementara dihapus lagi di replika sebelum disambungkan |
| U-11 | Apakah `CREATE USER IF NOT EXISTS` dan `GRANT` yang diulang lewat replikasi pada akun yang sudah ada tidak menghentikan thread SQL? | bentuk SQL 5.1 berlaku | akun di master baru dibuat tanpa binlog |
| U-12 | Berapa sambungan yang dibuka CLONE pada donor? | dicatat | tidak ada batas sambungan pada akun salin, jadi rancangan tidak berubah |
| U-13 | Apakah `KILL` pada sesi Binlog Dump menunggu lama bila replika terputus diam-diam? | tunggu 10 detik lalu catat utang | sama, dan batasnya dipendekkan |
| U-14 | Apakah muat dump semua database mengganti seluruh `mysql.user` di server tujuan, sehingga akun yang hanya ada di sana hilang dan akun master berlaku sesudah `FLUSH PRIVILEGES`? | dump penuh tidak butuh pembersihan (5.6) | pembersihan yang sama dengan dump sebagian dijalankan sebelum muat, tanpa membuat `dbpanel_cek`, karena dump membawanya |

## 4. Pendekatan yang dipertimbangkan

### 4.1 Mengikat akun ke replika

| | A. Alamat mana pun (`'%'`) | B. Alamat IP replika | C. Sertifikat replika |
|---|---|---|---|
| Sandi curian dari tempat lain | berguna | ditolak master | ditolak master |
| Alamat replika berubah | tetap jalan | berhenti sampai satu tombol ditekan | tetap jalan |
| Di belakang NAT | jalan | jalan, tetapi alamatnya dipakai bersama | jalan dan terpisah |
| Yang harus benar | tidak ada | alamat | kunci klien di setiap replika, perpanjangan, dan akun klien lain di master |
| Kerusakan bila salah | akses terlalu luas | replikasi berhenti dan terlihat | replikasi berhenti saat sertifikat klien habis |

Pemilik memilih **B**: jauh lebih sempit dari A, dan kesalahannya terlihat dan diperbaiki satu
tombol. C paling kuat, tetapi menambah kunci dan masa berlaku yang harus dijaga di setiap replika,
dan rusaknya lebih sulit dijelaskan kepada operator.

### 4.2 Pemeriksaan sertifikat yang wajib

| | Langkah terpisah yang dipaksakan | Dipasang di dalam pekerjaan |
|---|---|---|
| Langkah operator | satu tombol lagi, dan panel menolak sampai ditekan | tidak ada |
| Jendela tanpa pemeriksaan | antara dua langkah | tidak ada |
| Kegagalan | tombol lain gagal kemudian | terlihat di pekerjaan yang sama, dengan **Ulangi** |

Pemilik memilih **dipasang di dalam pekerjaan**.

## 5. Rancangan

### 5.1 Nama, alamat dan bentuk akun

- Nama akun replika: `dbpanel_r<nomor server>_<8 heksa acak>`, misalnya `dbpanel_r12_4fa19c03`.
  Paling panjang 28 huruf; batas MySQL 32. Bentuk yang diterima agent:
  `^dbpanel_r[1-9][0-9]{0,9}_[0-9a-f]{8}$`.
- **Selalu akun baru [pilihan penyusun].** Buat replika, Resync ulang, bangun ulang dan perbaikan
  membuat nama dan sandi baru. Alasannya: agent di master tidak pernah mengubah akun yang ada (F2),
  dan akun lama dan baru bisa hidup bersama sampai yang baru terbukti jalan.
- Bagian host: satu alamat IP literal. Agent menolak nama, `%`, `_`, netmask, loopback, alamat nol
  dan alamat multicast.
- SQL di master, lewat `boundedExec`, sesudah agent membaca bahwa akun itu belum ada:

  ```sql
  CREATE USER IF NOT EXISTS 'dbpanel_r12_4fa19c03'@'10.0.0.5'
    IDENTIFIED WITH caching_sha2_password BY '<sandi>' REQUIRE SSL;
  GRANT REPLICATION SLAVE ON *.* TO 'dbpanel_r12_4fa19c03'@'10.0.0.5';
  ```

  `IF NOT EXISTS` dipakai karena pernyataan ini ikut ke replika. Replika penuh yang sudah punya akun
  itu tidak boleh berhenti dengan error "akun sudah ada" (U-11), misalnya sesudah replika sebagian
  menjadi master.
- Bila akun dengan nama itu sudah ada, agent membandingkan host, hak dan `REQUIRE SSL`. Sama: "sudah
  ada", tidak ada yang diubah. Selain itu, termasuk akun tanpa hak karena terputus sebelum `GRANT`:
  ditolak dengan P537, dan panel menandai akun itu `hapus` lalu memakai nama baru.
- **`GRANT` tidak pernah dikirim sendirian [pilihan penyusun].** `GRANT` yang ikut ke replika tanpa
  akun itu menghentikan thread SQL-nya. Dengan aturan ini setiap `GRANT` di binlog selalu didahului
  `CREATE USER IF NOT EXISTS` untuk nama yang sama, dan penghapusan selalu `IF EXISTS`.
- Sandi: 24 huruf acak dari pembuat sandi yang ada (`P/prepare_master.go:22`), di bawah batas 32
  huruf untuk sandi sumber replikasi.

### 5.2 Hak: tiga akun, masing-masing sekecil mungkin

| Akun | Tempat | Hak | Umur |
|---|---|---|---|
| `dbpanel_r<id>_<hex>@'<IP>'` | master; replika penuh lewat replikasi | `REPLICATION SLAVE` | selama replika dikelola |
| `dbpanel_dump_<hex>@'<IP>'` | master | seperti hari ini | satu dump |
| `dbpanel_klon_<hex>@'<IP>'` (baru) | master | `BACKUP_ADMIN` | satu CLONE |
| `dbpanel_cek@'%'` (menggantikan `dbpanel_repl`) | semua server topologi | tidak ada | selama topologi ada |

- **`BACKUP_ADMIN` keluar dari akun replika [pilihan penyusun].** Hak itu hanya dibutuhkan saat
  CLONE. Tanpa hak itu, sandi yang diambil dari replika tidak bisa menyalin seluruh data; ia hanya
  bisa mengikuti binlog yang masih disimpan master, dan hanya dari alamat replika itu.
- Akun salin memakai aturan akun dump: `REQUIRE SSL`, sandi habis 1 hari, dihapus sesudah salinan,
  disapu tiap jam bila lebih dari 6 jam dan tidak dipakai. Tidak ada `MAX_USER_CONNECTIONS`, karena
  CLONE membuka banyak sambungan (U-12).
- Login periksa: `REQUIRE SSL`, tanpa `GRANT`. Satu-satunya hak yang pernah menempel padanya adalah
  tanda kunci promote (hak baca pada database yang tidak pernah ada). Nama barunya dipilih supaya
  akun `dbpanel_repl` dari versi lama tidak pernah disangka login tanpa hak **[pilihan penyusun]**.
- Semua tempat yang mengenal nama akun layanan ikut diperbarui: daftar koneksi (`A/connections.go`
  `serviceAccount`), penyensoran (`redact.go`), tanda kunci, teks CLI `unlock-master`, dan `SHOW
  GRANTS` di README.

### 5.3 Catatan panel

Migrasi `0019` menambah satu tabel dan dua kolom:

```sql
CREATE TABLE replica_accounts (
  id            INTEGER PRIMARY KEY,
  topology_id   INTEGER NOT NULL REFERENCES topologies(id) ON DELETE CASCADE,
  server_id     INTEGER NOT NULL,            -- tetap ada sesudah server dihapus
  server_name   TEXT    NOT NULL,
  name          TEXT    NOT NULL UNIQUE,
  host          TEXT    NOT NULL,            -- satu IP literal
  password_enc  BLOB,                        -- NULL sesudah menjadi 'hapus'
  state         TEXT    NOT NULL CHECK (state IN ('membuat','aktif','hapus')),
  ensured_on    INTEGER NOT NULL DEFAULT 0,  -- server master yang memilikinya
  dropped_on    INTEGER NOT NULL DEFAULT 0,  -- server master yang sudah bersih
  last_error    TEXT    NOT NULL DEFAULT '',
  agent_ip      TEXT    NOT NULL DEFAULT '', -- alamat agent menurut panel saat akun dibuat
  created_at    TEXT    NOT NULL,
  changed_at    TEXT    NOT NULL
);
ALTER TABLE servers ADD COLUMN agent_ip TEXT NOT NULL DEFAULT '';      -- alamat agent terakhir
ALTER TABLE servers ADD COLUMN release_debt TEXT NOT NULL DEFAULT '';  -- 5.7: sumber (host:port)
```

- Baris ditulis **sebelum** perintah ke master, jadi tidak ada akun buatan panel yang tidak
  tercatat.
- **Aturan utang [pilihan penyusun]:** baris `aktif` dengan `ensured_on` bukan master saat ini
  berarti akunnya harus dipastikan ada. Baris `hapus` dengan `dropped_on` bukan master saat ini
  berarti akunnya harus dihapus (lagi). Karena dibandingkan dengan master saat ini, promote otomatis
  menghidupkan kedua utang itu tanpa kode khusus, juga bila kandidat tertinggal dan membawa kembali
  akun yang sudah dihapus.
- `servers.agent_ip` ditulis panel setiap kali agent diterima tersambung, dari alamat asal
  sambungannya (`internal/panel/agentapi/ws.go`, yang hari ini hanya masuk log). Nilainya disalin ke
  baris akun saat akun dibuat. Loopback (agent di host panel) disimpan kosong. Keduanya hanya
  dipakai untuk memilih teks P539 atau P540, tidak pernah untuk membuat akun.
- Baris `hapus` disimpan selama topologi ada. Isinya kecil dan tanpa sandi.
- Sandi disegel seperti rahasia lain (`panel.key`), hanya dibuka saat dikirim ke agent. Tidak pernah
  tampil di layar, log pekerjaan, audit, atau URL.
- Kolom sandi topologi yang ada menyimpan sandi login periksa.
- Yang bisa melihat sandi: panel; agent selama perintah; MySQL replika di `mysql.slave_master_info`.
  Replika penuh juga menyimpan **hash** akun replika lain di `mysql.user`; dengan sandi acak 24
  huruf dan ikatan IP, hash itu tidak berguna.

### 5.4 Menemukan alamat dan mencoba masuk

Perintah baru di replika, `mysql.testSourceLogin`, membuka sambungan ke master dengan login periksa
dan sertifikat yang diverifikasi. CA dikirim bersama perintah, sehingga bisa jalan sebelum MySQL
dipasang di server tujuan. Namanya sengaja bukan `mysql.probeSource`: perintah itu sudah ada, hanya
memeriksa sumber yang dipin tanpa login, dan boleh jalan di server yang dikarantina
(`A/promote.go:189`, `A/strict.go:47`). Perintah itu tidak berubah. Jawaban:

1. alamat lokal yang dipakai agent untuk sambungan itu;
2. host dari `USER()`, yaitu alamat replika menurut master;
3. `server_uuid` master, yang harus sama dengan catatan panel.

Aturan alamat **[pilihan penyusun]**: bila `USER()` memberi IP literal, itu yang dipakai (menangani
NAT). Bila memberi nama, alamat lokal yang dipakai. Bila keduanya tidak memberi IP yang sah, P536.

Sesudah akun dibuat, perintah yang sama dipanggil dengan akun baru itu (**uji masuk**). Hanya uji
masuk yang berhasil membuat pekerjaan berlanjut. Jadi tebakan alamat yang salah tidak pernah lolos,
dan tidak pernah ada data yang dihapus sebelum akun terbukti bisa masuk.

Alamat hasil uji juga dipakai untuk akun dump dan akun CLONE.

### 5.5 Siapkan master

Tahapnya tetap lima, urutannya berubah:

1. **Periksa master.** Tambahan: bila ada akun `dbpanel_repl`, berhenti dengan P550. Bila ada akun
   bersertifikat klien (F13), berhenti dengan P532 sebelum apa pun diubah.
2. **Terapkan pengaturan.** Seperti sekarang, tanpa membuat akun.
3. **Pasang sertifikat MySQL.** Tidak bisa dilewati. Agent memasang, memuat, dan melihat sendiri
   sertifikat itu disajikan. Gagal: P530.
4. **Mulai ulang MySQL.** Seperti sekarang.
5. **Verifikasi.** Sertifikat dibaca sekali lagi sesudah MySQL menyala, lalu `dbpanel_cek` dibuat.
   Akun dibuat paling akhir supaya tidak ada login baru di master yang sertifikatnya belum terbukti.

Terputus di tengah: **Ulangi** aman di setiap tahap. Sertifikat yang sama diterbitkan ulang, dan
login periksa yang sudah ada tidak diubah. Bila login periksa ada tetapi sandinya bukan milik
topologi ini, pekerjaan berhenti dan menyebut `DROP USER` seperti hari ini, dengan nama baru.

### 5.6 Buat replika, Resync ulang, bangun ulang master lama

Tahap: Periksa master, Periksa server tujuan, **Buat akun replikasi** (baru), Pasang MySQL, Siapkan
replika, Salin data, Pasang sertifikat MySQL, Sambungkan replikasi, Verifikasi.

1. **Periksa master**: harus punya sertifikat panel yang memuat alamat untuk replika. Bila belum:
   P559. Tidak ada lagi cabang tanpa pemeriksaan (`P/create_replica.go:417`,
   `P/change_databases.go`).
2. **Buat akun replikasi**: temukan alamat, tulis baris `membuat`, buat akun di master, uji masuk.
   Persetujuan penghapusan data dan tahap yang menghapus data datang sesudahnya.
3. **Siapkan replika** dan **Salin data**: CLONE memakai akun salin, dump memakai akun dump.
   Keduanya selalu memeriksa sertifikat.
4. **Akun di server tujuan [pilihan penyusun].** Tergantung cara menyalin:

   | Cara | Pembersihan | `dbpanel_cek` dan akun replika lain sesudahnya |
   |---|---|---|
   | CLONE | tidak ada; semua akun diganti | datang dari master |
   | dump semua database | **tidak ada**, sebelum maupun sesudah muat; skema `mysql` ikut dimuat (`A/dump.go:434-436`) dan mengganti semua akun (U-14) | datang dari master |
   | dump sebagian, salinan pertama | **sebelum** muat: `DROP USER IF EXISTS` untuk `dbpanel_r…`, `dbpanel_klon_…` dan `dbpanel_cek`, lalu `dbpanel_cek` langsung dibuat lagi dengan sandi topologi | `dbpanel_cek` dibuat lokal; akun replika lain tidak ada |
   | **Tambah database** | tidak ada; replika sudah berjalan | tidak berubah |

   Pembersihan berjalan di jendela tulis yang memang dibuka untuk memuat data, sesudah binary log
   direset, dengan `sql_log_bin=0` dan aturan S. Tidak pernah sesudah muat, karena akan menghapus
   akun yang baru datang dari master. Akun yang dibuat di master sesudah titik salinan tiba lewat
   replikasi, dan akun replika ini sendiri dibuat sebelum salinan (langkah 2), jadi salinan selalu
   memuatnya. Karena `dbpanel_cek` dibuat di jendela yang sama, penulisan tanda di akhir bangun
   ulang tetap menemukan akunnya.
5. **Pasang sertifikat MySQL** di replika: tidak bisa dilewati. Gagal: P531.
6. **Sambungkan replikasi**: panel memastikan lagi akun ada di master, lalu
   `mysql.configureReplication` dengan akun replika dan `verify`. Sebelum itu, untuk **setiap** cara
   menyalin, `mysql.ensureCheckAccount` memastikan `dbpanel_cek` ada di replika dan mencoba masuk
   dengannya; yang tidak ada dibuat lokal (`sql_log_bin=0`, lewat gerbang angkat yang ada). Gagal:
   P560, dan replika tidak dinyatakan siap. Jadi tidak ada replika siap yang membuat kunci promote
   ditolak karena login ini (F16). Baris menjadi `aktif` sebelum perintah dikirim.
7. **Verifikasi**: panel menunggu paling lama 1 menit sampai thread IO tersambung dengan pemeriksaan
   sertifikat. Bila tidak, replikasi dihentikan dan pekerjaan gagal dengan P533. Sesudah terbukti,
   akun lain milik server itu ditandai `hapus` dan dihapus di master.

Pekerjaan yang gagal atau dibatalkan sebelum tahap 6 menandai akun barunya `hapus`. **Ulangi**, dari
tahap mana pun, membuat akun baru bila perlu karena setiap tahap yang memakai akun memastikannya
dulu.

Pada Resync ulang akun lama tetap ada sampai yang baru terbukti, sehingga kegagalan sebelum data
dihapus membiarkan replika lama terus berjalan.

Bangun ulang master lama memakai urutan yang sama. Uji masuk dijalankan sesudah persetujuan root
lokal, karena `mysql.testSourceLogin` di server yang dikarantina termasuk perintah yang dilindungi
persetujuan itu.

### 5.7 Lepas replika dan Hapus

Urutan **Lepas replika** (dengan T2 pilihan A):

1. Penolakan yang ada tetap berlaku (master lama yang belum dibangun ulang, pekerjaan berjalan,
   kandidat promote yang belum selesai).
2. Replika terjangkau: hentikan replikasi, hapus pengaturannya, lepas peran. Error di sini
   membatalkan pelepasan, seperti hari ini. Replika **tidak terjangkau**: langkah ini dilewati dan
   menjadi **utang pelepasan** (di bawah), dengan P547.
3. Satu transaksi di panel: baris replika dihapus, akunnya menjadi `hapus`, dan utang pelepasan
   ditulis bila ada.
4. Di master: `DROP USER IF EXISTS`, lalu putuskan semua sesi akun itu, lalu baca lagi sampai nol
   (paling lama 10 detik). Master mati, atau waktunya habis: `dropped_on` tetap kosong, P545 tampil,
   dan panel mencoba lagi saat agent master tersambung dan pada pemeriksaan harian.

Hapus dulu baru putuskan **[pilihan penyusun]**: bila dibalik, replika tersambung lagi di antara
keduanya.

Kegagalan langkah 2 dibedakan. Agent tidak tersambung, atau agent menjawab bahwa MySQL-nya mati:
langkah dilewati. MySQL hidup tetapi menolak menghentikan replikasi: pelepasan batal dengan teks
error itu, dan bisa diulang. Tanpa pembedaan ini, replika yang MySQL-nya rusak tidak akan pernah
bisa dilepas. Replika yang hidup tetapi jaringannya putus tetap berhenti mengikuti master karena
sesinya diputus dan akunnya hilang. Datanya tetap baca-saja.

**Utang pelepasan [pilihan penyusun].** Replika yang dilepas saat tidak terjangkau masih dipin
`replica` dan masih punya pengaturan replikasi. Tanpa penyelesaian, server itu buntu saat dipakai
lagi.

- `servers.release_debt` menyimpan sumber lama. Panel membayarnya saat agent tersambung, pada
  laporan pertama yang menunjukkan MySQL hidup, dan pada pemeriksaan harian: `mysql.stopReplica`,
  `mysql.resetReplica`, `mysql.releaseRole`. Urutan ini sama dengan pelepasan biasa.
- Panel mengirimnya **hanya** bila agent melaporkan pin `replica`, sumber yang dipin sama dengan
  yang dicatat, dan MySQL-nya mengikuti sumber itu atau tidak mengikuti siapa pun. Pada keadaan
  terakhir (terputus sesudah reset, atau MySQL dipasang ulang) hanya `mysql.releaseRole` yang
  dikirim. Bila tidak (root sudah memberi peran lain, atau server mengikuti sumber lain), tidak ada
  yang dikirim; utang ditutup dan dicatat di audit. Jadi utang lama tidak pernah menyentuh master.
- Server tetap baca-saja: perintah pelepasan memastikannya dulu, dan bekas replika hanya bisa dibuka
  root (`A/release_rule.go`).
- Selama utang ada, halaman server menampilkan P561. **Buat replika** dan **Siapkan master** di
  server itu mencoba membayarnya dulu; gagal: P562.

Login periksa **tidak** dihapus dari replika yang dilepas. Agent master masih membaca server itu
saat promote sampai root menjalankan `forget-replica`, dan login yang ditolak akan menolak kunci
promote (F16). Login itu tidak punya hak.

**Hapus** server tetap mewajibkan pelepasan dulu. Karena pelepasan kini jalan untuk server mati,
tidak ada lagi replika mati yang tidak bisa dihapus. Server yang dihapus tidak bisa tersambung ke
panel lagi, jadi utang pelepasannya ikut hilang dan server itu tetap baca-saja, dipin `replica`.
Konfirmasinya menyebut jalan keluar root (P563). Master topologi tidak tersentuh, dan salinan itu
tidak pernah menjadi bisa ditulis tanpa perintah root. Bila yang dihapus adalah **master**, panel
menghapus akun replika di sana dulu bila tersambung; bila tidak, layar konfirmasi menyebut
perintahnya (P548).

### 5.8 Promote dan pengarahan ulang

**Aturan tunggal:** sebelum replika mana pun diarahkan ke sebuah master, panel memastikan akun
replika itu ada di master tersebut dan uji masuk berhasil. Aturan ini berlaku untuk Buat replika,
promote, **Arahkan sekarang**, pengarahan otomatis saat agent tersambung, dan perbaikan.

1. **Sebelum master baru dibuka**: tidak ada pekerjaan akun baru. Kandidat memakai `dbpanel_cek`
   untuk membaca master lama, tanda kunci dan klaim. `ensureReplUser` tetap, untuk `dbpanel_cek`
   saja. Kegagalan akun replika tidak pernah bisa menahan pembukaan master baru.
2. **Sesudah `SwapMaster`**, untuk setiap replika yang tersisa:
   a. pastikan akunnya di master baru, dengan nama dan sandi yang sama;
   b. uji masuk dari replika itu;
   c. `mysql.repoint` dengan login periksa untuk membaca dan akun replika untuk replikasi;
   d. tunggu sambungan terverifikasi.

   Kegagalan satu replika tidak menghentikan yang lain. Replika itu tetap "perlu diarahkan" dengan
   P552 dan tombol **Arahkan sekarang**.
3. **Akun kandidat** sendiri menjadi `hapus` dan dihapus di master baru.
4. **Master lama** tidak punya akun di master baru sampai dibangun ulang.
5. Semua baris `hapus` topologi dihapus sekali lagi di master baru, karena kandidat yang tertinggal
   bisa belum menerima penghapusan itu.

Kasus menurut jenis kandidat:

| Kandidat | Akun replika lain di kandidat | Yang terjadi |
|---|---|---|
| penuh, sejajar (dibuat dengan CLONE maupun dump) | sudah ada: ikut salinan, atau tiba lewat replikasi | langkah 2a menjawab "sudah ada" |
| penuh, tertinggal (darurat) | bisa kurang, atau masih ada yang sudah dihapus | dibuat, dan yang lama dihapus |
| sebagian | tidak ada | dibuat semuanya |

**Pengarahan ulang memperbaiki alamat sendiri.** Langkah 2a selalu didahului pencarian alamat (5.4)
dari replika ke master baru. Bila alamatnya berbeda dari catatan, panel membuat akun baru di alamat
itu dan memperbarui sertifikat replika, seperti 5.10. Tanpa ini, replika yang alamatnya berubah
sebelum promote akan buntu: akunnya terikat alamat lama, dan tombol 5.10 menolak replika yang masih
menunjuk master lama. Replika yang tidak bisa dihubungi menunggu sampai agentnya tersambung; akunnya
dibuat saat itu.

**Master lama yang dikarantina** masih menyimpan akun replika lain. Panel tidak menghapusnya (X4).
Akun itu terikat IP dan sandinya sama dengan yang dipakai di master baru, jadi replika yang
memegangnya bisa membaca binlog master lama sampai server itu dibangun ulang (R-219).

**Promote darurat** dengan master lama yang hidup lagi tidak berubah: karantina tetap membaca master
baru lewat `dbpanel_cek`.

### 5.9 Penjaga kunci promote: replika yang tidak menjawab

Hari ini host tercatat yang tidak menjawab saat kunci dipasang dibuang. Yang baru:

1. Jawaban `mysql.lockForPromote` dan berkas kunci mendapat daftar `unanswered` (host dan port,
   beserta alamat yang dicoba, dengan batas jumlah yang sama dengan daftar baca). Panel menulisnya
   di log (P553). Kunci tetap dipasang: tidak ada penolakan baru untuk promote yang jujur.
2. Setiap jalan yang membuka master dan hari ini membaca daftar `Readable` (`guardExpired`,
   `unlockPromote`, dan perintah root) juga membaca ulang daftar `unanswered` di alamat tercatat,
   dengan login periksa dan sertifikat terverifikasi.
3. Hasilnya: **bisa ditulis**, **punya transaksi sendiri**, **menolak login** atau **sertifikat
   salah** berarti kunci dipertahankan (P554), dengan jalan keluar yang ada. **Baca-saja** berarti
   tidak menghalangi. **Masih diam** mengikuti jawaban T3; dengan pilihan A master dibuka dan
   sebabnya dicatat.
4. Port yang menolak sambungan pada host yang menjawab di port lain tidak dianggap diam, supaya
   perkalian host dan port tidak mengisi daftar dengan pasangan yang tidak pernah ada.

Pasangan yang dibatasi jumlahnya tidak boleh dipotong diam-diam: bila melewati batas, kunci ditolak
dengan teks batas yang sudah ada.

### 5.10 Tombol "Perbaiki sambungan replikasi"

**Kapan tampil:** replika siap, `last_io_errno` = 1045 dan thread IO tidak tersambung; replika
melaporkan pemeriksaan sertifikat mati; atau panel tidak punya baris akun `aktif` untuk replika itu
(`panel.db` dipulihkan dari cadangan, 5.11), juga bila replikasinya sedang berjalan. Tidak tampil
untuk replika yang dihentikan operator tanpa salah satu sebab itu, yang ditahan sesudah promote,
atau server yang dikarantina.

P539 dipakai hanya bila `agent_ip` pada baris akun sama dengan `host` akun itu, dan
`servers.agent_ip` sekarang berbeda serta tidak kosong. Alamat baru di teksnya adalah
`servers.agent_ip`; alamat akun tetap dicari dengan uji 5.4. Selain itu P540, yang tidak mengaku
tahu sebabnya. Replika yang masih menunjuk master lama tidak mendapat tombol ini; tombolnya
**Arahkan sekarang** (5.8).

**Kenapa satu tombol:** 1045 bisa berarti alamat berubah, akun terhapus, atau sandi berbeda.
Operator tidak perlu tahu yang mana. Memasang akun baru dengan alamat hasil uji memperbaiki
ketiganya **[pilihan penyusun]**.

**Konfirmasi:** dialog biasa tanpa kata sandi panel **[pilihan penyusun]**. Tombol ini tidak
menghapus data, hanya bekerja pada replika yang sudah dikelola, dan pemilik meminta permintaan sandi
tidak ditambah. Alamat lama dan baru masuk log audit.

**Tahapnya:**

1. **Periksa sambungan**: temukan alamat (5.4). Master tidak menjawab: P535 atau P543, tidak ada
   yang berubah.
2. **Pasang sertifikat MySQL** di replika bila alamatnya berubah. Alamat server di panel diganti
   hanya bila isinya sama dengan alamat akun lama. Bila berupa nama DNS atau berbeda (misalnya NAT),
   alamat itu tidak diubah dan P557 tampil.
3. **Buat akun replikasi** baru di master, lalu uji masuk.
4. **Ganti akun di replika** dengan `mysql.setReplicationAccount`:

   ```sql
   STOP REPLICA IO_THREAD;
   CHANGE REPLICATION SOURCE TO SOURCE_USER = '…', SOURCE_PASSWORD = '…',
     SOURCE_SSL = 1, SOURCE_SSL_CA = '…', SOURCE_SSL_VERIFY_SERVER_CERT = 1;
   START REPLICA IO_THREAD;
   ```

   Tanpa host dan port, sehingga relay log yang belum diterapkan tidak hilang (U-4). Perintah ini
   melewati aturan muat, menolak bila tidak ada pengaturan replikasi (P558), dan menolak bila sumber
   yang dipin bukan master topologi.
5. **Verifikasi**: tunggu sambungan terverifikasi, lalu hapus akun lama.

Bila binlog yang dibutuhkan sudah dihapus master selama replika terputus, sambungan berhasil tetapi
replikasi berhenti dengan error 1236. Pesan yang ada sudah menunjuk **Resync ulang**.

### 5.11 Keadaan setengah jadi

| Terputus sesudah | Yang ada | Yang menyelesaikan |
|---|---|---|
| baris `membuat` ditulis | tidak ada akun di master | **Ulangi**, atau `hapus` lalu `DROP … IF EXISTS` |
| `CREATE USER` | akun tanpa hak, sandi tercatat | P537: akun itu dihapus dan nama baru dibuat |
| `GRANT`, sebelum uji masuk | akun lengkap terikat IP | sama |
| uji masuk gagal | akun lengkap, tidak dipakai | dihapus saat pekerjaan gagal |
| akun diganti di replika, sebelum verifikasi | dua akun sah, replika memakai salah satu | **Ulangi**; keduanya baru dirapikan sesudah terbukti |
| baris `hapus` ditulis, master mati | akun masih sah di master | utang, dibayar saat master tersambung; P546 tampil |
| `DROP USER`, sebelum sesi diputus | sesi lama masih mengalir | `dropped_on` belum ditulis, jadi langkahnya diulang; `DROP` dan pemutusan aman diulang |
| Lepas replika yang tidak terjangkau | server dipin `replica`, pengaturan masih ada, baca-saja | utang pelepasan, dibayar saat tersambung; P561 tampil |
| `SwapMaster`, sebelum akun dibuat | replika menunjuk master lama | "perlu diarahkan", dijalankan panel sendiri saat tersambung |
| panel mati di mana pun | tabel lebih dulu dari MySQL | pekerjaan **Ulangi**, dan utang dibaca saat panel menyala |
| `panel.db` dipulihkan dari cadangan lama | akun di master yang tidak dikenal panel | tidak dihapus; P549 menyebutnya |

Akun yang tidak dikenal tidak pernah dihapus sendiri: bisa jadi itu akun yang sedang dipakai
replika, dan tabel panel yang tertinggal. Tombol 5.10 pada replika itu memasang akun baru yang
tercatat, sesudah itu akun lama terlihat tanpa sesi dan P549 memberi perintah `DROP USER`-nya.

Panel membaca daftar akun master (`mysql.replicaAccounts`) saat agent master tersambung, sekali
sehari, dan sesudah pekerjaan yang mengubah akun. Tidak ada field baru di `HealthSnapshot`.

### 5.12 Apa yang ditolak sekarang, dan jalan keluarnya

| Keadaan | Teks | Jalan keluar |
|---|---|---|
| Sertifikat master atau replika gagal dipasang | P530, P531 | perbaiki sebab yang disebut, **Ulangi** |
| Akun aplikasi memakai sertifikat klien | P532 | ubah akun itu, atau pakai server lain, **Ulangi** |
| Master tanpa sertifikat panel atau alamatnya belum dimuat | P559, atau teks alamat yang ada | **Pasang sertifikat MySQL** di halaman server master |
| Sambungan tidak terbukti | P533 | samakan jam, perbarui sertifikat master, **Ulangi** |
| Replika tidak bisa masuk dengan akun baru | P534 | perbaiki jaringan atau NAT, **Ulangi**; data belum disentuh |
| Agent lama | P556 | **Pasang ulang agent** |
| Kunci cadangan menahan pembuatan akun | P538 | tunggu cadangan selesai, **Ulangi** |
| `dbpanel_repl` tersisa | P550 | jalankan perintah yang disebut, **Ulangi** |

## 6. Perintah, field, dan versi campuran

### 6.1 Perintah dan field

| Perintah | Tempat | Isi |
|---|---|---|
| `mysql.ensureCheckAccount` (menggantikan `mysql.createReplUser`) | master, replika, dikarantina dengan persetujuan | `password`; nama, host dan hak ditetapkan agent -> `created`, `login_ok` |
| `mysql.ensureReplicaAccount` (baru) | hanya peran master | `name`, `host`, `password` -> `created` |
| `mysql.dropReplicaAccount` (baru) | hanya peran master | `name` -> `killed`, `remaining` |
| `mysql.replicaAccounts` (baru, hanya membaca) | master | -> daftar `name`, `host`, `sessions`, `shape_ok` |
| `mysql.testSourceLogin` (baru) | semua; dikarantina dengan persetujuan | `source`, `ca_pem`, `test_user`, `test_password` -> `local_addr`, `seen_host`, `server_uuid`, `test_ok`, `test_errno` |
| `mysql.setReplicationAccount` (baru) | hanya peran replika, dengan pengaturan replikasi | `user`, `password`, `ssl_ca` -> `ReplicaStatus` |
| `mysql.dumpFrom` | server tujuan | + `check_password`, wajib untuk salinan pertama sebagian |
| `mysql.createDumpUser` | master | + `purpose` (`""` atau `"clone"`) |
| `mysql.repoint` | replika | + `repl_user`, `repl_password`; `new_master` hanya untuk membaca |
| `mysql.promote` | kandidat | `repl_user` wajib `dbpanel_cek` |
| `mysql.lockForPromote` dan berkas kunci | master | + `unanswered` |

Field baru opsional (`omitempty`). Perintah baru masuk tabel peran, tabel mode ketat
(`A/strict.go`), dan daftar `TestChannelCommandsListedOrNeedChannel`.

Agent menolak sendiri, apa pun yang diminta panel: `mysql.configureReplication`, `mysql.repoint`,
`mysql.dumpFrom`, `mysql.cloneFrom` dan setiap pembacaan server lain tanpa pemeriksaan sertifikat
(P529). Pengecualian satu-satunya adalah probe jabat tangan tanpa login yang hanya memeriksa "ada
MySQL yang menjawab".

### 6.2 Versi campuran: selalu gagal tertutup

| Panel | Agent | Hasil |
|---|---|---|
| baru | lama | perintah baru tidak dikenal -> P556; baris **Versi agent** sudah merah |
| lama | baru | `mysql.createReplUser` tidak dikenal; `mysql.promote` dengan `dbpanel_repl` ditolak; replikasi tanpa verifikasi ditolak |
| baru | master baru, replika lama | gagal di **Buat akun replikasi**, sebelum data dihapus |
| baru | satu replika tersisa lama saat promote | tidak ada akun yang rusak; replika itu "perlu diarahkan" sampai agentnya diperbarui |

Tidak ada jalan mundur ke akun bersama atau sambungan tanpa pemeriksaan.

### 6.3 Yang dihapus

- Pekerjaan `tighten_tls` beserta tahap, rute, konfirmasi, audit, peringatan dan kotaknya:
  `P/runner.go`, `P/tls.go:470-790`, `internal/panel/web/handlers_jobs.go`, `handlers_audit.go`,
  `handlers_confirm.go`, `handlers_mysql.go`, `router.go:286`, `internal/panel/monitor/alerts.go`,
  `W/master_detail.html:55-68`.
- `revertUnverified` dan `installCertOrSkip`.
- Nama aksi audit lama tetap punya label, supaya riwayat audit terbaca.
- Bagian yang dipakai ulang untuk 5.10: urutan hentikan, percayai CA, atur, mulai, tunggu
  terverifikasi.

## 7. Audit

Setiap entri menyebut pelaku (pengguna atau pekerjaan), server, topologi, nama akun dan IP. Sandi
dan hash tidak pernah ditulis.

| Kejadian | Isi tambahan |
|---|---|
| akun replika dibuat | replika, master, sebab (buat, resync, bangun ulang, promote, perbaikan) |
| akun replika dihapus | jumlah sesi yang diputus |
| penghapusan akun tertunda / terbayar | sebab tertunda |
| utang pelepasan dicatat, dibayar, atau ditutup tanpa dikirim | sumber lama, sebab |
| perbaikan sambungan dimulai, berhasil, gagal | alamat lama dan baru |
| alamat server diubah oleh perbaikan | alamat lama dan baru |
| akun `dbpanel_r…` tidak dikenal terlihat | nama, host, jumlah sesi; sekali per akun |
| sertifikat dipasang, diperpanjang, gagal | entri yang ada |

Uji masuk yang gagal masuk log pekerjaan, bukan audit.

## 8. Teks

Id baru P529 sampai P563. `%s` diisi panel atau agent. Teks agent tampil dengan label "Pesan dari
agent" yang ada.

### 8.1 Teks baru

- **P529**, agent, perintah tanpa pemeriksaan sertifikat:
  `perintah %s ditolak: sertifikat MySQL server sumber wajib diperiksa, dan permintaan ini tidak memintanya; tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini, lalu ulangi`
- **P530**, panel, Siapkan master:
  `Sertifikat MySQL tidak bisa dipasang di master %s, jadi master belum siap dipakai untuk replikasi. Sebab: %s. Data dan sertifikat lama tidak berubah. Perbaiki sebabnya, lalu tekan Ulangi.`
  Bila pengembalian sertifikat lama juga gagal, kalimat ketiga diganti:
  `Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu.`
- **P531**, panel, replika:
  `Sertifikat MySQL tidak bisa dipasang di replika %s. Replikasi belum disambungkan. Sebab: %s. Perbaiki sebabnya, lalu tekan Ulangi; data yang sudah tersalin tidak disalin ulang.`
- **P532**, panel, akun bersertifikat klien, sesudah teks agent:
  `Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut. Ubah dulu akun itu supaya tidak memakai sertifikat klien (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya siap, lalu tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien, server ini tidak bisa dipakai sebagai master atau replika di panel.`
- **P533**, panel:
  `Replikasi di %s dihentikan: sambungan ke master %s belum terbukti memakai sertifikat yang benar dalam 1 menit. Pesan MySQL: %s. Pastikan jam kedua server benar, lalu buka halaman server %s dan jalankan Pasang sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi.`
- **P534**, panel, uji masuk gagal:
  `Replika %s belum bisa masuk ke master %s dengan akun barunya. Master melihat replika ini dari alamat %s, sedangkan replika menyambung dari alamat %s. Belum ada data yang dihapus. Bila ada NAT atau proxy di antara keduanya, pastikan replika selalu keluar dari satu alamat yang tetap, lalu tekan Ulangi.`
- **P535**, panel:
  `Server %s tidak bisa menghubungi MySQL master %s di %s. Sebab: %s. Belum ada yang diubah. Periksa jaringan dan firewall ke alamat itu, lalu tekan Ulangi.`
- **P536**, panel:
  `Alamat IP replika %s menurut master tidak bisa dipastikan (master melihat: %s; replika menyambung dari: %s). Belum ada yang diubah. Pastikan replika menyambung ke master lewat alamat IP yang tetap dan bukan lewat 127.0.0.1, lalu tekan Ulangi.`
- **P537**, agent:
  `akun %s sudah ada di master dengan alamat, hak, atau aturan TLS yang berbeda; agent tidak mengubah akun yang sudah ada dan tidak ada yang diubah`
  Panel tidak menampilkan ini sebagai jalan buntu: ia memakai nama baru satu kali, lalu mencatatnya
  di log pekerjaan.
- **P538**, panel:
  `Akun replikasi belum bisa dibuat di master %s: MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan. Belum ada data yang dihapus. Tunggu cadangan selesai, lalu tekan Ulangi.`
- **P539**, panel, banner replika, alamat terbaca berubah:
  `Replikasi berhenti karena alamat %s berubah dari %s ke %s. Master hanya menerima replika ini dari alamat lamanya. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.`
- **P540**, panel, 1045 tanpa alamat baru yang diketahui:
  `Replikasi berhenti karena master %s menolak akun replika ini. Penyebab yang paling umum adalah alamat IP replika berubah. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.`
- **P541**, panel, dialog:
  `Panel akan membuat akun replikasi baru untuk %s di master %s, memasangnya di replika, lalu menghapus akun lamanya. Data tidak dihapus dan aplikasi di master tidak terganggu.`
  Tombol: `Ya, perbaiki`. Bila akun lamanya tidak tercatat di panel, "lalu menghapus akun lamanya"
  diganti "akun lamanya tetap ada di master dan disebut di halaman master".
- **P542**, panel, selesai:
  `Sambungan replikasi %s sudah diperbaiki. Replika mengejar perubahan yang tertinggal.`
- **P543**, panel:
  `Sambungan replikasi %s belum bisa diperbaiki karena agent master %s tidak tersambung ke panel. Belum ada yang diubah. Nyalakan kembali agent atau server master, lalu tekan Perbaiki sambungan replikasi lagi. Bila master itu tidak bisa dipulihkan, gunakan Promote.`
- **P544**, panel, dialog Lepas replika, menggantikan dua pilihan:
  `Replikasi di %s dihentikan, dan akun replikasinya di master %s dihapus. MySQL di server ini tetap baca-saja dan datanya tidak dihapus. Untuk mengikuti master lagi, server ini harus dibuat ulang dengan Buat replika.`
- **P545**, panel, sesudah pelepasan:
  `Replika %s sudah dilepas, tetapi akunnya di master %s belum terhapus. Panel menghapusnya sendiri begitu agent master tersambung.`
- **P546**, panel, halaman master:
  `Akun replika yang sudah dilepas masih ada di master ini: %s. Panel terus mencoba menghapusnya. Sebab terakhir: %s.`
- **P547**, panel, sesudah melepas replika yang tidak terjangkau. Bila akun di master sudah
  terhapus:
  `MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master sudah dihapus, sehingga server itu tidak bisa mengikuti master lagi. Panel menyelesaikan sisanya begitu server itu tersambung.`
  Bila master juga tidak terjangkau (menggantikan P545):
  `MySQL di server %s tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master %s juga belum terhapus, jadi server itu masih bisa mengikuti master bila keduanya menyala lagi. Panel menghapus akun itu begitu agent master tersambung, dan menyelesaikan sisanya begitu server itu tersambung.`
- **P548**, panel, konfirmasi hapus master yang tidak tersambung:
  `Akun replikasi buatan panel di server ini tidak bisa dihapus karena agentnya tidak tersambung. Bila MySQL di server ini masih akan dipakai, jalankan sebagai root MySQL: %s`
- **P549**, panel, halaman master:
  `Ada akun replikasi yang tidak dikenal panel di master ini: %s (%s sambungan aktif). Bila panel baru dipulihkan dari cadangan, buka halaman replika itu dan tekan Perbaiki sambungan replikasi. Bila tidak ada server yang memakainya, hapus sebagai root MySQL di master: DROP USER %s;`
  Supaya jalan keluarnya nyata, tombol 5.10 juga tampil pada replika siap yang akunnya tidak
  tercatat.
- **P550**, panel:
  `Di server %s masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa menyalin data dari alamat mana pun, jadi Siapkan master berhenti sebelum mengubah apa pun. Bila tidak ada server lain yang memakainya, jalankan sebagai root MySQL di server itu: %s Lalu tekan Ulangi.`
- **P551**, panel, baris prasyarat **Pemeriksaan sertifikat TLS**, perbaikan untuk replika: `Buka
  halaman replika %s dan tekan Perbaiki sambungan replikasi.` Untuk master:
  `Pasang sertifikat MySQL di halaman server master, lalu muat ulang halaman ini.`
- **P552**, panel, tahap pengarahan ulang:
  `Replika %s belum mengikuti master baru %s: akun replikasinya belum bisa dipakai (%s). Master baru sudah berjalan. Buka halaman replika itu dan tekan Arahkan sekarang.`
- **P553**, panel, log kunci promote:
  `Replika yang tidak menjawab saat master dikunci: %s. Bila promote ini batal, master membacanya sekali lagi sebelum dibuka untuk ditulis.`
- **P554**, agent, kunci dipertahankan:
  `master tetap terkunci: server %s tidak menjawab saat kunci dipasang dan sekarang %s. Pastikan server itu tidak menerima tulisan aplikasi. Bila server itu bukan lagi replika master ini, jalankan di master ini: sudo dbpanel agent forget-replica %s. Bila Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent unlock-master`
  Isian kedua: `bisa ditulis`, `punya transaksi sendiri`, `menolak login pemeriksaan`, atau `memakai
  sertifikat yang tidak dikenal`.
- **P555**, panel, log perbaikan bila alamat berubah:
  `Alamat lama %s masih ada di daftar replika agent master. Ini tidak mengganggu selama alamat itu tidak dipakai server MySQL lain. Bila nanti dipakai server lain dan promote ditolak karena alamat itu, jalankan di master: sudo dbpanel agent forget-replica %s`
- **P556**, panel:
  `Agent di %s versi lama dan belum mengenal akun per replika. Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi.`
- **P557**, panel, log perbaikan:
  `Alamat %s yang tercatat di panel untuk server %s tidak diubah karena berupa nama atau berbeda dari alamat yang dilihat master. Pastikan alamat itu masih menuju server ini; bila tidak, klik Pasang ulang agent supaya panel membaca alamatnya lagi, lalu jalankan Pasang sertifikat MySQL di halaman server itu.`
- **P558**, agent:
  `tidak ada pengaturan replikasi di server ini, jadi akunnya tidak bisa diganti; tidak ada yang diubah. Dari panel, jalankan Resync ulang`
- **P559**, panel:
  `Master %s belum punya sertifikat MySQL dari panel, jadi replika tidak bisa dibuat. Belum ada data yang diubah. Buka halaman server %s, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi.`
- **P560**, panel, Sambungkan replikasi:
  `Login pemeriksaan di replika %s belum bisa dipakai (%s), jadi replikasi belum disambungkan: tanpa login itu promote berikutnya akan ditolak. Tekan Ulangi. Bila tetap gagal, jalankan Buat replika dari awal untuk server ini.`
- **P561**, panel, halaman server dengan utang pelepasan:
  `Server ini sudah dilepas sebagai replika, tetapi pengaturan replikasi di dalamnya belum dihapus karena MySQL-nya tidak terjangkau. Panel menyelesaikannya sendiri begitu agent dan MySQL di server ini menyala. Server ini tetap baca-saja.`
- **P562**, panel, Buat replika atau Siapkan master di server itu:
  `Server %s belum selesai dilepas dari peran replikanya (%s). Belum ada yang diubah. Pastikan agent dan MySQL di server itu menyala, lalu ulangi langkah ini. Bila MySQL lama di server itu sudah tidak ada, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu ulangi.`
- **P563**, panel, konfirmasi Hapus server dengan utang pelepasan:
  `Server ini tidak terjangkau, jadi peran replika dan pengaturan replikasi di dalamnya tidak bisa dihapus oleh panel. Bila server ini menyala lagi, MySQL-nya tetap baca-saja. Untuk memakainya lagi di panel, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu tambahkan servernya lagi. Untuk memakainya sebagai server mandiri, jalankan dulu sebagai root MySQL di server itu: STOP REPLICA; RESET REPLICA ALL; lalu ikuti Panduan "Memakai bekas replika sebagai server mandiri".`

### 8.2 Teks dan dokumen yang berubah atau hilang

| Tempat | Perubahan |
|---|---|
| README "Siapkan master" (550) | sertifikat wajib; akun `dbpanel_cek`; P550 dan P532 |
| README "Buat replika" (588) | tahap **Buat akun replikasi**; paragraf "Bila master belum punya sertifikat" dihapus |
| README "Sertifikat MySQL" (647) | butir **Wajibkan pemeriksaan** dihapus; akibat sertifikat kedaluwarsa; akun sertifikat klien kini menghentikan pekerjaan |
| README "Akun yang dibuat panel di master" (721) | tabel 5.2, menggantikan `dbpanel_repl` |
| README "Kontrol replika" (1928) | Lepas replika satu pilihan; **Perbaiki sambungan replikasi** |
| README bagian `forget-replica` (sekitar 7810) | kalimat sandi yang dikirim ke siapa pun dihapus; tambah P555 |
| README pemasangan ulang agent (sekitar 8450-8500) | "melewati tahap sertifikat" dan langkah 4 diganti |
| README "Keamanan" (8591) | `SHOW GRANTS` memakai `dbpanel_cek`; butir topologi tanpa verifikasi dihapus; butir replika yang dilewati mengikuti 5.9 |
| README dan `W/panduan.html` "Pemeriksaan sertifikat TLS" | P551 |
| Panduan, bagian baru "Alamat replika berubah" | gejala, tombol, dan apa yang terjadi |
| README dan Panduan "Memakai bekas replika sebagai server mandiri" (8191) | syarat pilihan Lepas disesuaikan dengan T2; tambah langkah hapus pengaturan replikasi untuk server yang dihapus saat mati (P563) |
| `W/master_detail.html:55-68` | kotak dihapus; P546 dan P549 ditambah |
| `W/replica_detail.html` dialog Lepas | P544 menggantikan dua pilihan dan "Akun replikasi di master tidak disentuh." |
| `P/controls.go` teks `dbpanel_repl` (P490 dan dua peringatan) | nama login periksa; cabang "tetap tersambung" dihapus |
| `P/gate.go` perbaikan baris TLS | P551 |
| `A/pins.go` P101 | menyebut `dbpanel_cek`, `dbpanel_r…`, akun dump dan akun salin |
| CLI `unlock-master` | nama akun di P413 dan P457 |

`guide_readme_test.go` tetap menjaga README, Panduan dan teks kode sama.

## 9. Tinjauan keamanan

**A01, kontrol akses.** Membuat dan menghapus akun hanya bisa lewat panel (sesi masuk, CSRF, peran
yang ada) ke agent yang berperan master. Agent membatasi sendiri: nama harus cocok pola, host satu
IP, hak ditetapkan agent, akun yang ada tidak diubah, dan hanya nama `dbpanel_r…` yang bisa dihapus.
Panel yang dibobol tidak bisa menghapus akun aplikasi; ia bisa menghentikan replikasi dengan
menghapus akun replika, seperti hari ini dengan perintah hentikan. Di server yang dikarantina semua
perintah akun ditolak atau butuh persetujuan root.

**A02, kegagalan kriptografi.** Semua akun `REQUIRE SSL`. Tidak ada login ke server yang
sertifikatnya belum diperiksa. Sandi acak 24 huruf, disegel di panel. Pengecualian yang tersisa:
CLONE memeriksa rantai, bukan nama (R-218).

**A04, rancangan yang tidak aman.** Urutan "buktikan dulu, baru hapus data", tabel lebih dulu dari
MySQL, dan utang yang dihitung dari master saat ini membuat keadaan setengah jadi bisa diselesaikan.
Tidak ada cabang yang melonggarkan pemeriksaan.

**A05, salah konfigurasi.** Tidak ada pilihan yang bisa terlupa: sambungan aman adalah satu-satunya
bentuk. `dbpanel_repl` yang tersisa menghentikan Siapkan master.

**A07, kegagalan autentikasi.** Kredensial tidak dipakai bersama, terikat alamat, dan dicabut saat
replika dilepas, termasuk sesi yang sedang berjalan. Login periksa bersama tidak punya hak (T1).

**A09, pencatatan.** Bagian 7. Penghapusan yang tertunda dan akun yang tidak dikenal tampil di
layar, tidak hanya di log.

**Sebelum dan sesudah**

| Penyerang memegang | Sebelum | Sesudah |
|---|---|---|
| sandi dari satu replika, di komputer lain | menyalin seluruh master | ditolak |
| root di satu replika | menyalin seluruh master; mengikuti binlog selamanya | mengikuti binlog dari replika itu saja, sampai dilepas; data replika itu sendiri tentu terbaca |
| replika yang sudah dilepas | sama seperti sebelum dilepas | tidak ada akses ke master |
| alamat bekas replika | menerima sandi pada promote berikutnya | sambungan putus di pemeriksaan sertifikat |
| DNS nama master | bisa menyamar sebagai master | ditolak tanpa kunci sertifikat |
| sandi `dbpanel_cek` | tidak ada akun seperti ini | bisa masuk tanpa hak; mengganggu promote |
| panel | membuat replika di mana pun | sama |

## 10. Nasib setiap baris risiko

| Baris | Hasil | Alasan |
|---|---|---|
| R-038 | **tertutup** | akun per replika, terikat IP, dicabut saat dilepas. Yang bersama tidak punya hak (T1) |
| R-039 | **tertutup** | tidak ada topologi tanpa pemeriksaan; agent menolaknya sendiri |
| R-108 | **sebagian** | kasus "akun tidak ada" dan "sertifikat salah" tertutup. Yang diam pada kedua pembacaan tetap ada (T3 pilihan A) |
| R-111 | **tertutup** | sandi hanya dikirim sesudah sertifikat cocok, dan sandi itu tidak memberi hak |
| R-118 | **sebagian** | mengisi daftar kini butuh akun replika dan alamatnya, bukan sandi bersama. Replika yang dibobol masih bisa; tampilan di laporan kesehatan ada di 5e |
| R-140 | **tertutup** untuk dump dan replikasi, **sebagian** untuk CLONE | CLONE tidak memeriksa nama host (R-218) |
| R-025 | **tertutup** | jalan kembali ke sambungan tanpa pemeriksaan dihapus |
| R-018 | **sebagian** | server sumber harus punya sertifikat CA panel; panel yang dibobol memegang CA itu |
| R-110 | **sebagian** | pencuri sandi bersama tidak bisa lagi mendaftar sebagai replika; panel yang dibobol masih bisa membuat akun sendiri |
| R-098 | **tidak** | sengaja: replika yang terbaca lalu diam tetap menahan kunci |
| R-033, R-202 | sisa "akun lain" **tertutup** | semua server yang dikelola punya login periksa |

## 11. Risiko tersisa dan jalan keluarnya

- **R-217. Alamat yang dilaporkan replika.** Agent replika yang dibobol bisa menyebut alamat palsu
  saat perbaikan, sehingga akunnya terikat ke alamat lain. Yang diperoleh tidak lebih dari yang
  sudah dipegangnya. Jalan keluar: audit menyebut alamat lama dan baru; **Lepas replika**
  mencabutnya.
- **R-218. CLONE memeriksa CA, bukan nama.** Server lain yang dikelola panel yang sama dan dibobol
  bisa menyamar sebagai donor bila jaringan atau DNS juga dikuasai. Jalan keluar: **Paksa dump**,
  yang memeriksa nama.
- **R-219. Master lama yang dikarantina menyimpan akun.** Jalan keluar: **Bangun ulang sebagai
  replika**, atau matikan servernya.
- **R-220. NAT.** Semua komputer di belakang alamat yang sama lolos ikatan IP; sandinya tetap
  dibutuhkan. Jalan keluar: beri replika alamat sendiri.
- **R-221. Alamat DHCP.** Setiap perubahan menghentikan replikasi sampai tombol ditekan, dan binlog
  master bisa habis selama itu. Jalan keluar: alamat tetap; bila terlambat, **Resync ulang**.
- **R-222. Sertifikat kedaluwarsa atau jam salah** menghentikan replikasi pada sambungan berikutnya.
  Jalan keluar: peringatan 14 hari yang ada, **Pasang sertifikat MySQL**, perbaiki jam.
- **R-223. Sandi `dbpanel_cek` bocor.** Pemegangnya bisa menghabiskan sambungan atau menahan tanda
  klaim. Jalan keluar: `unlock-master`, putuskan sesinya, batasi port MySQL di firewall. Bila
  operator memakai `mandatory_roles`, haknya ikut menempel pada login ini; README menyebutnya.
- **R-224. Panel yang dibobol** tetap bisa membuat akun, menyalin data, dan menerbitkan sertifikat.
  Tidak berubah dan bukan tujuan rencana ini.
- **Batas.** CLONE tidak menerima alamat IPv6 (sudah ada; memakai dump). Satu replika satu alamat:
  replika yang keluar bergantian lewat dua alamat akan terputus. Akun CDC milik operator tidak
  tersentuh dan tidak ikut terlindungi. Cadangan `panel.key`, `panel.db` dan CA MySQL makin penting:
  tanpa CA, sertifikat baru tidak dipercaya replika.

## 12. Verifikasi

- **Agent, mysqld sungguhan:** U-1 sampai U-14; bentuk akun dan penolakannya; terputus di antara
  `CREATE` dan `GRANT` menghasilkan nama baru, tanpa `GRANT` sendirian di binlog; hapus saat Binlog
  Dump berjalan; perbaikan dengan relay log yang belum diterapkan; `dbpanel_cek` ditolak saat
  mencoba data, binlog dan CLONE.
- **Penjaga promote:** semua test 5b-3c dan 5b-3d hijau dengan nama login baru tanpa mengubah maksud
  test; `unanswered` untuk kelima hasil di 5.9.
- **Panel, unit:** utang sesudah `SwapMaster`; terputus di setiap baris 5.11; setiap jalan ke
  `configureReplication` atau `repoint` memastikan akun dulu; Lepas dengan replika mati, master
  mati, dan keduanya mati; utang pelepasan dibayar, dan ditutup tanpa dikirim bila pin bukan
  `replica` atau sumbernya lain.
- **Versi campuran:** kedua arah di 6.2; tidak ada data yang hilang.
- **E2E:** Siapkan master, tiga replika (CLONE, dump penuh, dump sebagian), promote terencana ke
  yang penuh tanpa penolakan login, promote darurat ke yang tertinggal, bangun ulang master lama,
  ganti alamat replika lalu tekan tombol, lepas replika mati.
- **Penjaga sumber kode:** test yang gagal bila ada `Verify: false` pada jalur kerja, `REQUIRE NONE`
  untuk akun panel, atau sandi di log dan audit.
- **Teks:** `guide_readme_test.go`, dan setiap tombol yang disebut teks 8.1 dibuktikan ada pada
  keadaan itu.

## 13. Pembagian tugas (garis besar)

1. Pengukuran U-1 sampai U-14 (berhenti bila di luar tabel).
2. Agent: `dbpanel_cek` pada pembaca, tanda, klaim dan CLI; akun replika, akun salin, probe, tabel
   peran dan mode ketat; penolakan sambungan tanpa pemeriksaan.
3. Panel: migrasi 0019, tabel akun, utang.
4. Sertifikat wajib di Siapkan master; hapus `tighten_tls`.
5. Buat replika, Resync ulang, bangun ulang, tambah database.
6. Lepas, Hapus, dan layar utang.
7. Promote, pengarahan ulang, tombol perbaikan dan alamat server.
8. Penjaga kunci: `unanswered`.
9. README, Panduan, audit, inventaris risiko, E2E.

Tugas 2 sampai 7 masuk rilis yang sama: di antaranya topologi tidak lengkap.

## 14. Diserahkan kepada pelaksana, dan ditunda

**Pelaksana memutuskan sendiri:** nama fungsi, tata letak berkas dan pemecahan `P/tls.go`; batas
waktu yang tidak ditulis di sini; komponen banner untuk P546 dan P549; bentuk `unanswered` di berkas
kunci, asal berkas lama tetap terbaca.

**Kembali ke penyusun bila** hasil ukur di luar tabel 3.2, sebuah teks menyebut tombol yang tidak
ada pada keadaan itu, atau ada jalan yang butuh mengangkat `super_read_only` di master terkunci atau
dikarantina.

**Ditunda:** pemeriksaan checksum dan R-130 (5d); R-112, R-115, field kesehatan R-118 dan R-119
(5e); autentikasi dengan sertifikat klien; CLONE dengan pemeriksaan nama, karena MySQL tidak
menyediakannya.

## 15. Review Focus

Lima keadaan yang paling mungkin menggigit operator sungguhan:

1. **Replika di belakang NAT atau dengan dua alamat.** Master melihat alamat lain dari yang dikira
   replika. Uji masuk harus gagal **sebelum** data dihapus, dan P534 harus menyebut kedua alamat.
2. **Alamat replika berubah, lalu promote dijalankan sebelum tombol ditekan.** Alamat server dan
   sertifikatnya masih lama. Replika tidak boleh menjadi kandidat yang tampak sehat, dan sesudah
   promote tombolnya masih harus ada: **Arahkan sekarang** membuat akun di alamat baru pada master
   **baru**.
3. **Promote darurat ke replika sebagian atau yang tertinggal.** Akun replika lain belum ada, atau
   akun yang sudah dihapus hidup lagi. Setiap replika harus tersambung tanpa langkah operator, dan
   `CREATE USER` yang ikut ke replika lain tidak boleh menghentikan replikasinya (U-11).
4. **Lepas replika mati saat master juga mati.** Pelepasan berhasil, akun tercatat sebagai utang,
   dan benar-benar terhapus beserta sesinya saat master, atau master penggantinya, tersambung.
   Server yang dilepas selesai dilepas saat hidup lagi, dan tidak pernah menjadi bisa ditulis.
5. **Alamat lama dipakai server MySQL lain.** Host itu masih di daftar replika master selama
   setahun, menolak login, dan membuat promote ditolak. Teksnya harus sampai ke perintah
   `forget-replica` dengan alamat yang tepat.

## 16. Catatan pelaksanaan

Bagian ini mencatat hal yang diputuskan saat pelaksanaan dan berbeda dari, atau menambah, isi di
atas. Bila bagian ini bertentangan dengan bagian lain, bagian ini yang berlaku.

**Putusan yang mengubah perilaku**

- Promote terencana menolak kandidat yang sedang ditolak login (1045) sebelum master dikunci (P568).
  Galat 1130 diperlakukan sama dengan 1045 di semua tempat.
- `mysql.testSourceLogin` mewajibkan sertifikat server sah untuk host sumber itu sendiri, bukan
  hanya rantainya.
- Agent mendapat kunci baru `channelMu` untuk perubahan kanal replikasi, di urutan sesudah
  `promoteMu` dan sebelum `replUserMu`.
- "Perbaiki sambungan replikasi": penerima dijalankan bila sebelumnya berjalan atau bila penerap
  berjalan; replika yang dihentikan operator dijalankan dulu penerapnya sebelum akun diganti. Akun
  tidak diganti selama ada transaksi relay yang belum diterapkan (P584).
- Dengan `performance_schema` mati, penghapusan dan daftar akun memakai daftar proses saja.
- Akun salinan sementara punya teks sendiri (P580).
- Utang penghapusan akun mencatat sumber yang benar-benar diikuti server itu; penghapusan dicatat
  lunas hanya setelah batas waktu permintaan agent lewat sejak pembuatan terakhir yang jawabannya
  tidak diterima.
- "Siapkan master" menandai master belum siap sampai berhasil; "Buat replika" tidak mulai pada
  master yang loginnya belum dipastikan.
- Pekerjaan salin tidak bisa membuat akun di master yang terkunci atau dikarantina; pekerjaan
  berhenti sebelum apa pun di target berubah, dengan jalan keluar yang nyata.
- Pengarahan ulang ditolak selama promote terakhir belum selesai dan master topologi masih master
  lama promote itu.
- Sesudah promote yang dikirim lalu kandidatnya dilepas: halaman pekerjaan hanya menyebut langkah
  yang bekerja; promote baru ditolak selama kandidat lama belum dipastikan (P686, P687). Centang
  konfirmasi manual **tidak dibuat** (keputusan pemilik). Kandidat lama yang mati selamanya atau
  dihapus dari panel membuat topologi itu tidak bisa dipromote lagi; jalan keluarnya bongkar dan
  salin ulang, tertulis di README dan Panduan sebagai batas yang diketahui.
- Kandidat lama yang kini master topologi lain di panel yang sama diperlakukan sebagai sistem
  terpisah.
- Migrasi untuk pemasangan lama tidak dibuat: semua pemasangan mulai dari nol (keputusan pemilik).
- Login pemeriksaan `dbpanel_cek`: bila login lokalnya ditangkap baris akun lain (misalnya akun
  anonim), agent memeriksa hash tersimpan baris `'%'` (P707 sampai P714).
- Replika merah yang servernya dikarantina mendapat kalimat jalan keluar sendiri (P551d, P716).
  Pekerjaan lama jenis "wajibkan TLS" tampil tetapi tidak bisa diulang (P715).
- 5.9, replika yang tidak menjawab: nama yang tetap tidak ditemukan saat dibaca ulang dianggap
  **masih diam** (master dibuka). Pembacaan yang tidak dilakukan karena sebab lokal (penolakan
  P529, berkas CA tidak terbaca, waktu habis sebelum menghubungi) mempertahankan kunci. Server
  baca-saja dengan himpunan GTID kosong tidak menghalangi. Semua server penghalang disebut, yang
  bisa ditulis paling depan, paling banyak lima lainnya, sisanya dihitung dan lengkap di log agent
  (P717, P720 sampai P724). Kalimat "kunci terbuka sendiri" (termasuk P312) kini menyebut syarat
  ini.

**Teks baru di luar daftar bagian 12:** P575 sampai P724 dan P551d (P718 dan P719 tidak dipakai).
Isi tepatnya ada di kode; README memuat yang dilihat operator.

**Belum dibuktikan dengan server sungguhan:** galat 1130 pada replika; "Buka kunci promote" ke
kandidat lama yang dilepas; P667 dengan relay log yang belum diterapkan; P553 pada promote
terencana yang dibatalkan; restart alamat-ikat di dalam "Siapkan master" di luar satu uji; MySQL
selain 8.0.

**Cacat lama yang ditemukan, belum diperbaiki:** kunci backup di server **kandidat** tidak diperiksa
sebelum master dikunci untuk promote terencana (hanya master yang diperiksa). Promote lalu gagal
sesudah master dikunci dan master tetap terkunci sampai backup selesai dan pekerjaan diulang, atau
root menjalankan `unlock-master`. Sudah ada sejak sebelum rencana ini.
