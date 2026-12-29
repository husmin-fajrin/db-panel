# Pengukuran untuk R-135 (MySQL yang benar, data yang sama)

Berkas ini hanya mencatat; tidak ada kode produk yang diubah. Tesnya ada di
`internal/agent/drivers/mysql/` (`r135_process_measure_test.go`: U1 dan U2;
`r135_docker_measure_test.go`: U4; `r135_measure_test.go`: U5 sampai U8).
Hasil di tabel U1 sampai U8 diperiksa oleh tes itu, sehingga MySQL yang
berperilaku lain akan gagal di sana, **kecuali** yang ditandai "diamati, tidak
dijaga uji" (angka waktu dan hitungan U5, nomor pid, teks lengkap pesan error,
dan beberapa rincian yang disebut di tempatnya). Paragraf "Akibat" adalah
kesimpulan untuk rancangan, bukan hasil ukur. Seri selain 8.0 dan 9.7 juga
digagalkan: belum diukur.

"Bagian A" adalah pemeriksaan proses di agent (apakah agent berbicara dengan
MySQL milik server ini). "Bagian C" adalah pemeriksaan data di panel (apakah
data master masih data yang sama).

## Lingkungan dan cara

Diukur 2026-12-29 pada **MySQL 8.0.46-0ubuntu0.24.04.5** (`/usr/sbin/mysqld`)
dan **MySQL 9.7.4** (build lain lewat `DBPANEL_TEST_MYSQL_PATH`). Mesin ini
menjalankan tes sebagai root, tanpa systemd yang berjalan
(`systemctl is-system-running` menjawab `offline`), 4 CPU. Docker 29.9.3 ada
tetapi daemonnya tidak berjalan; tes U4 menjalankan `dockerd` sendiri.

`TestR135Measure_U4` dan `TestR135Measure_U1U2InitScript` **opsional**: hanya
berjalan bila `DBPANEL_TEST_MYSQL_NAMESPACES=1`, selain itu SKIP, sehingga
gerbang tes biasa tidak menjalankan `dockerd` atau skrip init. Keduanya
berjalan di PID, mount (dan untuk U4 network) namespace sendiri; bila alatnya
tidak bisa dijalankan, hasilnya SKIP. `dockerd` memakai berkas konfigurasi dan
direktori milik tes; `/etc/docker`, `/etc/containerd` dan `/run` host ditutup
`tmpfs` di namespace itu.

Satu tes tingkat atas per proses:

```
flock -o -w 7000 "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/ -run '^<tes>$' -count=1 -timeout 9m -v
# 9.7.4: tambahkan DBPANEL_TEST_MYSQL_PATH=<direktori bin MySQL 9.7.4>
# U4 dan U1U2InitScript: tambahkan DBPANEL_TEST_MYSQL_NAMESPACES=1
```

| Tes | 8.0.46 | 9.7.4 |
|---|---|---|
| `TestR135Measure_U1U2` | PASS | PASS |
| `TestR135Measure_U1U2InitScript` | PASS | SKIP (skrip init milik paket 8.0) |
| `TestR135Measure_U4` | PASS | PASS |
| `TestR135Measure_U5` | PASS | PASS |
| `TestR135Measure_U6`, `_U6_DonorHasRecipients` | PASS | PASS |
| `TestR135Measure_U7_ReconnectWhileBehind`, `_StillBehind`, `_Level`, `_Past`, `_NewUUIDAtOnce`, `_NewUUIDAfterWrites` | PASS | PASS |
| `TestR135Measure_U8` | PASS | PASS |

## U1 dan U2. Proses yang menjawab dan direktori kerjanya

Untuk tiap cara menyalakan dibaca: pid dari `SO_PEERCRED` pada soket, pemegang
inode soket TCP yang mendengar dan soket sisi server dari satu sambungan TCP,
isi berkas pid, `readlink /proc/<pid>/cwd`, kesamaan device+inode cwd dengan
direktori data, dan induk prosesnya.

| Cara menyalakan | Build | Hasil yang diamati |
|---|---|---|
| `mysqld --daemonize` | keduanya | satu proses `mysqld`, induknya bukan `mysqld` atau `mysqld_safe` (tidak ada proses pemantau yang tinggal; diamati, tidak dijaga uji: induknya pid 1). Keempat pid sama. cwd = direktori data (inode sama). `RESTART` ditolak, errno 3707 |
| `mysqld` langsung (anak proses tes) | keduanya | sama; induknya proses yang menyalakan |
| `mysqld_safe` | 8.0.46; 9.7.4 dengan **skrip 8.0** `mysqld_safe --ledir` ke binary 9.7.4 (build 9.7.4 di sini tidak punya `mysqld_safe`) | proses yang menjawab adalah `mysqld` dari build yang dimaksud, anak `mysqld_safe`; bukan `mysqld_safe`. Keempat pid sama, cwd = direktori data. Sesudah `RESTART`: pid baru, semua bacaan pindah ke pid baru, induk tetap `mysqld_safe` |
| `/etc/init.d/mysql start` dengan `/etc/mysql` pengganti di mount namespace sendiri | 8.0.46 | `mysqld` anak `mysqld_safe`; keempat pid sama, cwd = direktori data |
| direktori data diberikan sebagai symlink (`--daemonize`) | keduanya | `readlink cwd` memberi **direktori asli**, sedangkan `@@datadir` memberi **jalur symlink** (dengan `/` di akhir). `stat` cwd sama inode dengan `stat` symlink, berbeda dengan `lstat` symlink |

**Akibat bagi Bagian A:** `SO_PEERCRED` menunjuk `mysqld` yang akhir pada semua
cara di atas, bukan induk atau peluncur, dan pemegang soket TCP adalah proses
yang sama. cwd harus dibandingkan dengan device+inode (`stat`, mengikuti
symlink), bukan dengan teks jalur.

## U4. MySQL di dalam kontainer Docker

`dockerd` milik tes di network dan mount namespace sendiri; kontainer
menjalankan `mysqld` mesin ini lewat bind mount (tidak ada image yang diunduh),
pada direktori data instance uji yang dipasang di jalur yang sama.
"Host" di U4 berarti network, mount dan PID namespace tes, tempat `dockerd`
berjalan; bukan mesin di luar namespace itu.
"Direktori layanan" di bawah adalah direktori data MySQL yang dianggap milik
server ini. Hasil sama pada 8.0.46 dan 9.7.4.

| Keadaan | Hasil yang diamati |
|---|---|
| port diterbitkan, userland proxy (bawaan) | soket sisi server dipegang **`docker-proxy`**, uid 0, bukan `mysqld`; cwd-nya bukan direktori data mana pun |
| port diterbitkan, `--userland-proxy=false`, lewat 127.0.0.1 dan 172.17.0.1 | sambungan jadi; di daftar soket host **ada soket yang mendengar pada port itu, dipegang `dockerd`**, tetapi **tidak ada baris sisi server** untuk sambungan itu |
| soket dibagi lewat bind mount, datadir kontainer bukan direktori layanan | `SO_PEERCRED` memberi pid **host** dari `mysqld` di kontainer (induk `containerd-shim`); cwd sama inode dengan datadir kontainer, **berbeda** dengan direktori layanan |
| kontainer memakai direktori layanan itu sendiri | cwd **sama** inode dengan direktori layanan |
| berkas pid yang ditulis `mysqld` di kontainer | berisi `1` (pid di dalam kontainer), bukan pid host |

**Akibat bagi Bagian A:**

- Port `docker-proxy` berpemilik root. Menurut kode `checkListener`, uid root
  diterima, jadi aturan uid yang sekarang tidak menolaknya (dari membaca kode;
  fungsinya tidak dipanggil di tes). Pemeriksaan proses harus menilai pemegang soket yang
  **bukan `mysqld`** sebagai "berbeda". Bila pencarian hanya melihat proses
  bernama `mysqld`, tidak ada yang ketemu, dan bila itu dinilai "tidak tahu"
  (tidak pernah menolak), kasus Docker tidak tertutup.
- Tanpa userland proxy, baris yang dicari pemeriksaan pendengar yang sekarang
  tidak ada, walaupun ada soket yang mendengar. Di sana tidak ada pemegang soket
  sisi server sama sekali, jadi aturan Bagian A juga perlu jawaban untuk
  "tidak ada baris". Fungsi produknya tidak dipanggil di tes ini; yang diamati
  adalah daftar soketnya.
- Lewat soket bersama, pembacaan cwd memberi jawaban yang benar dari host.

## U5. Biaya mencari proses untuk satu login TCP

Cara: buka satu sambungan TCP baru, baca handshake, lalu ukur terpisah (a)
membaca `/proc/net/tcp` dan `tcp6` sampai baris sisi server sambungan itu
(inode), (b) menelusuri `/proc/<pid>/fd` semua proses sampai pemegang pertama,
(c) hanya proses bernama `mysqld`, (d) semua proses tanpa berhenti. 15 kali
masing-masing, tanpa klien lain dan dengan **1200** sambungan klien terbuka
(`max_connections=1500`, sekitar 1220-1230 descriptor di `mysqld`, 2415 baris
di `/proc/net/tcp`, sekitar 90 proses dan 2800 descriptor di mesin; proses tes
memegang sisi klien dari 1200 sambungan itu juga).

Waktu per langkah, median (terbesar). **Angka waktu dan hitungan di atas dan di
bawah ini diamati pada satu kali jalan di mesin ini, tidak dijaga uji**; tes
hanya gagal bila satu langkah lebih dari 1 detik, pemegangnya bukan `mysqld`
itu, atau jumlah sambungannya bukan 1200.

| Langkah | 8.0.46 tanpa klien | 8.0.46, 1200 klien | 9.7.4 tanpa klien | 9.7.4, 1200 klien |
|---|---|---|---|---|
| (a) baca tabel soket | 0,43 ms (0,95) | 1,32 ms (5,54) | 0,36 ms (0,56) | 1,69 ms (3,56) |
| (b) semua proses, pemegang pertama | 0,91 ms (1,47) | 3,24 ms (5,11) | 0,81 ms (1,10) | 3,11 ms (4,94) |
| (c) hanya `mysqld` | 0,43 ms (0,58) | 1,28 ms (1,52) | 0,29 ms (0,59) | 1,05 ms (1,35) |
| (d) semua proses, tanpa berhenti | 0,76 ms (1,31) | 3,22 ms (3,81) | 0,72 ms (1,42) | 3,07 ms (3,99) |

Di semua pengukuran pemegangnya tepat satu, yaitu `mysqld` itu.

**Akibat bagi Bagian A:** pada jalan ini (a)+(b) terburuk sekitar 11 ms pada
1200 klien; tidak ada alasan untuk cache dari angka ini. Mesin dengan jauh lebih
banyak proses atau descriptor tidak diukur.

## U6. CLONE dan `server_uuid`

Penerima yang sudah punya data dan GTID sendiri disalin dengan perintah agent
`mysql.cloneFrom` (SSL). Sama pada 8.0.46 dan 9.7.4:

| Di penerima | Sebelum | Sesudah CLONE |
|---|---|---|
| `auto.cnf` | uuid sendiri | **tidak berubah** |
| `@@server_uuid` | uuid sendiri | **tidak berubah** (bukan uuid donor) |
| `gtid_executed` | `<penerima>:1-2` | `<donor>:1-5`, sama persis dengan donor; `gtid_purged` juga itu; GTID penerima sendiri **hilang** |
| database milik penerima | ada | hilang |
| pid `mysqld` | lama | baru (restart); cwd tetap direktori data |

Satu tulisan sesudahnya: `<donor>:1-5,<penerima>:1`. Di kasus ini donor tidak
punya satu pun transaksi penerima.

Kasus donor yang punya transaksi penerima (`_U6_DonorHasRecipients`): donor
lebih dulu mengikuti penerima sampai `<penerima>:1-4`, berhenti, lalu penerima
menulis satu lagi (`<penerima>:1-5`). Sesudah CLONE dari donor itu, pada kedua
build: uuid penerima tetap; `gtid_executed` sama dengan donor
(`<donor>:1-2,<penerima>:1-4`), jadi angka uuid penerima sendiri **turun dari 5
ke 4**; tulisan berikutnya mendapat nomor `<penerima>:5`, nomor yang sama dengan
transaksi yang hilang.

**Akibat bagi Bagian C:** CLONE tidak mengubah uuid, jadi tidak memicu
peringatan "uuid berubah" yang palsu. Tetapi angka tertinggi uuid penerima
menjadi apa yang dipunyai donor (tidak ada, atau lebih rendah): catatan angka
untuk server yang dibangun ulang harus dibuat baru.

## U7. Data master mundur

Master M dan replika R. Salinan dingin direktori data M (mysqld mati, `cp -a`)
diambil saat angka tertinggi uuid M = 5. M menulis 5 transaksi lagi (`lost`),
R menyusul (angka 10). Lalu direktori data M diganti salinan itu dan M
dinyalakan. Sesudah pemulihan angka tertinggi M = **5** (`<M>:1-5`); R tetap
`<M>:1-10`. M kemudian menulis baris `new`. Sama pada 8.0.46 dan 9.7.4. Di
setiap baris tabel, `gtid_executed` dan isi tabel kedua server diperiksa tes.

| Keadaan | Yang dilaporkan replika | `gtid_executed` M | Data |
|---|---|---|---|
| R tetap jalan, menyambung lagi sebelum M menulis | IO berhenti, `Last_IO_Errno=13114`: `Got fatal error 1236 ... Replica has more GTIDs than the source has, using the source's SERVER_UUID. ...`; SQL tetap jalan | `<M>:1-5` | R punya 5 baris `lost` yang tidak ada di M |
| sesudah itu M menulis 8 (angka 13), R dibiarkan | tetap 13114 yang sama | `<M>:1-13` | tidak berubah |
| lalu `STOP REPLICA; START REPLICA` | **tidak ada error**, IO dan SQL jalan | `<M>:1-13` | R: 5 `lost` ditambah `new` nomor 6-8 saja; 5 baris `new` pertama **tidak pernah sampai** |
| R berhenti selama pemulihan, menyambung saat M baru menulis 2 (angka 7) | 13114 (1236) | `<M>:1-7` | R: `lost`; M: `new` |
| menyambung saat M menulis tepat 5 (angka 10) | **tidak ada error** | `<M>:1-10` | `gtid_executed` R dan M **sama persis**, datanya seluruhnya berbeda (R: 5 `lost`; M: 5 `new`) |
| menyambung saat M sudah menulis 8 (angka 13) | **tidak ada error** | `<M>:1-13` | `gtid_executed` sama persis; R tidak punya 5 baris `new` pertama dan masih punya `lost` |
| lalu M meng-`UPDATE` salah satu baris yang dilewati | SQL berhenti, `Last_SQL_Errno=1032` | `<M>:1-14` (R: `<M>:1-13`) | baru di sini replika melaporkan error |

Uuid baru (`auto.cnf` dihapus sebelum M dinyalakan; uuid baru N):

| Keadaan | Yang dilaporkan replika | `gtid_executed` M | Data |
|---|---|---|---|
| R tetap jalan, menyambung sebelum M menulis, lalu M menulis 8 | **tidak ada error** pada kedua saat | `<M>:1-5`, lalu `<M>:1-5,<N>:1-8` (R: `<M>:1-10`, lalu `<M>:1-10,<N>:1-8`) | R: `lost` dan semua `new`; M tidak punya `lost` |
| R baru menyambung sesudah M menulis 8 | **tidak ada error** | `<M>:1-5,<N>:1-8` (R: `<M>:1-10,<N>:1-8`) | sama |

Pada kedua baris itu `gtid_executed` R dan M **tidak sama**: `<M>:6-10` hanya
ada di R, dan tidak ada yang hanya ada di M.

**Akibat bagi Bagian C:**

- "Angka tertinggi uuid sendiri lebih kecil daripada yang tercatat" benar
  sebagai tanda pemulihan, tetapi hanya **selama M belum menulis sebanyak yang
  hilang**. Sesudah itu angkanya sama atau lebih besar lagi (5, lalu 13). Panel
  hanya bisa melihatnya bila laporan datang dalam jendela itu, dan catatannya
  harus dikunci (latch). Pemulihan yang langsung disusul banyak tulisan tidak
  tertangkap oleh angka ini.
- Uuid baru: replikasi diam, tetapi ada dua tanda di master: `server_uuid`
  berbeda, dan angka tertinggi uuid lama tetap 5 (lebih rendah dari 10) juga
  sesudah 8 tulisan baru, karena tulisan baru memakai uuid baru.
- Error 1236 tidak melekat: begitu M melewati posisi R, `START REPLICA`
  berikutnya berhasil tanpa error dengan data yang berbeda. Teks peringatan
  tidak boleh menyarankan menyalakan replikasi lagi; jalan keluarnya Resync.
- Membandingkan `gtid_executed` replika dengan master:
  - uuid **sama**, master menulis setara atau lebih (Level, Past, dan sesudah
    `START REPLICA` diulang): kedua set **sama persis** walaupun datanya
    berbeda, jadi perbandingan itu tidak memperlihatkan apa pun;
  - uuid sama, master masih tertinggal: R punya transaksi uuid M yang tidak ada
    di M;
  - uuid **baru**: R punya `<M>:6-10` yang tidak ada di M, sehingga
    perbandingan itu memperlihatkannya.

## U8. Direktori data diganti saat sesi terbuka

Sesi yang dipegang dan sebuah pool `database/sql` berisi satu sambungan
menganggur, lewat TCP dan soket, pada MySQL A. A dimatikan, lalu direktori
data lain (B) dinyalakan pada soket dan port yang sama. Sama pada 8.0.46 dan
9.7.4.

| Yang diamati | Hasil |
|---|---|
| sesi yang dipegang, sesudah A mati dan sesudah B menyala | gagal; tidak menjawab dari B (teks yang diamati, tidak dijaga uji: `invalid connection`, `bad connection`, `connection is already closed`) |
| pool yang punya sambungan menganggur ke A | query berikutnya **berhasil tanpa error** dan menjawab dari **B** (sambungan diganti diam-diam) |
| login baru | uuid dan `@@datadir` milik B (akun yang dipakai ada di keduanya) |
| pendengar | pid baru; cwd = direktori data B, bukan A |

**Akibat bagi Bagian A:** pemeriksaan harus dilakukan pada tiap sambungan baru
(di dialer login), bukan sekali saat `mysql.connect` atau sekali per pool.

## Tidak diukur

| Apa | Sebab | Pemeriksaan di sisi operator |
|---|---|---|
| U1/U2 di bawah unit systemd | tidak ada systemd yang berjalan (`offline`) | di server: `pid=$(systemctl show -p MainPID --value mysql)`; `sudo stat -L -c '%d:%i' /proc/$pid/cwd` dibandingkan dengan `stat -L -c '%d:%i'` direktori data |
| U1/U2: skrip init pada 9.7.4; `mysqld_safe` asli milik build 9.7.4; `mysqld_multi`; socket activation | tidak ada di mesin ini | perintah `stat` yang sama pada pid yang menjawab |
| U3 (pembacaan dari dalam unit agent dengan `ProtectHome`, `PrivateTmp`, `NoNewPrivileges`, termasuk datadir di bawah `/home`) | tidak ada systemd, jadi unit agent tidak bisa dijalankan | jalankan kedua pembacaan dari unit agent yang terpasang dan lihat apakah jawabannya "tidak tahu" |
| U4 lainnya: image MySQL resmi, Docker rootless, `--network host`, Podman | tidak diuji; U4 di atas memakai binary mesin ini | `sudo ss -ltnp` pada port MySQL: lihat proses pemegangnya |
| U9 (upgrade di tempat 8.0 ke 8.4 ke 9.7 menjaga uuid dan angka GTID) | tidak ada build MySQL 8.4 di mesin ini | catat `SELECT @@server_uuid, @@gtid_executed` sebelum dan sesudah tiap upgrade |
| CLONE di bawah systemd | tidak ada systemd yang berjalan | `SELECT @@server_uuid, @@gtid_executed` di penerima sebelum dan sesudah salinan |
| U7 dengan snapshot server yang sedang jalan, atau pemulihan dengan alat backup fisik atau logis | di luar yang dijalankan (hanya salinan dingin) | sesudah memulihkan, bandingkan `SELECT @@server_uuid, @@gtid_executed` dengan catatan sebelumnya |
| U7: MySQL replika atau servernya di-restart sesudah 1236 (juga memulai replikasi lagi) | tidak dijalankan; yang dijalankan `STOP REPLICA; START REPLICA` | sesudah restart, `SHOW REPLICA STATUS` dan bandingkan isi tabel dengan master |
| IPv6 | kernel mesin ini tanpa IPv6 | ulangi perintah `stat` di atas untuk `mysqld` yang dijangkau lewat IPv6 (`sudo ss -ltnp`) |

U10 tidak termasuk tugas ini (dijaga oleh tes Bagian B).

## Ringkasan

| U | Jawaban | Memutuskan |
|---|---|---|
| U1 | cwd `mysqld` = direktori data pada `--daemonize`, langsung, `mysqld_safe`, skrip init (8.0); symlink: cwd menunjuk direktori asli | Bagian A: bandingkan device+inode |
| U2 | pid `SO_PEERCRED` = `mysqld` akhir = pemegang soket TCP = isi berkas pid | Bagian A: jalur soket bisa dipakai |
| U4 | port Docker: `docker-proxy` (root), atau tanpa baris sisi server; soket bersama: cwd kontainer terbaca | Bagian A: pemegang bukan `mysqld` = "berbeda"; "tidak ada baris" perlu jawaban sendiri |
| U5 | sekitar 11 ms terburuk pada 1200 klien (diamati, tidak dijaga uji) | Bagian A: tanpa cache |
| U6 | penerima CLONE menyimpan uuid sendiri; `gtid_executed` = milik donor, juga bila itu menurunkan angka uuidnya sendiri | Bagian C: tanpa peringatan uuid palsu; catat ulang angka |
| U7 | 1236 hanya selama replika masih di depan; setara atau terlewati diam; uuid baru diam di kedua saat yang diuji | Bagian C: uuid sama: angka hanya dalam jendela, harus di-latch; uuid baru: uuid, angka uuid lama, dan selisih set GTID |
| U8 | sesi mati; pool berpindah diam-diam ke data baru | Bagian A: periksa tiap sambungan baru |
