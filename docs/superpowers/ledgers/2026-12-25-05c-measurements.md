# Pengukuran untuk rencana 5c (akun per replika, TLS wajib)

Berkas ini hanya mencatat; tidak ada kode produk yang diubah. Setiap jawaban
dijaga oleh sebuah subtes di `TestAccountMeasurements`
(`internal/agent/drivers/mysql/account_measure_test.go`), sehingga MySQL yang
berperilaku lain akan gagal di sana. U-4, U-5, U-8, U-9, U-10, U-12, U-13 dan
U-14 dijaga oleh `account_measure2_test.go`, satu tes tingkat atas per baris
(`TestAccountMeasurements2_U4` dan seterusnya).

Dua subtes dilewati (skip, bukan gagal) bila alatnya tidak ada: U-6 "dengan
nama" tanpa `unshare`, dan seluruh U-7 tanpa `gcc`. Di mesin pengukuran
keduanya ada dan subtes itu benar-benar dijalankan untuk jawaban yang dicatat
di sini.

## Lingkungan dan cara

Diukur 2026-12-25 pada **MySQL 8.0.46-0ubuntu0.24.04.5** (`/usr/sbin/mysqld`;
`mysqldump` dan `mysqlbinlog` versi yang sama). Kernel mesin ini **tidak
punya IPv6** (`socket: address family not supported by protocol`).

Server coba dibuat oleh `testmysql` dengan opsi baru `BindHostIP`:
`bind-address=127.0.0.1,192.0.2.2` (192.0.2.2 adalah alamat IPv4 mesin ini
yang bukan loopback), GTID dan binary log menyala. "Admin" di bawah adalah
`root` lewat soket. Sambungan akun yang diuji lewat TCP ke 192.0.2.2 dengan
TLS.

Perintah:

```
flock "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/ -run 'TestAccountMeasurements$' -count=1 -v
--- PASS: TestAccountMeasurements (124.72s)
```

## U-1. Pernyataan akun pada replika berfilter

Server: M (master), F (replika penuh), Pa (replika dengan
`REPLICATE_WILD_DO_TABLE=('db.%')`). Pada M, satu per satu:

```sql
CREATE USER IF NOT EXISTS 'am_c'@'192.0.2.2' IDENTIFIED BY '...';
GRANT REPLICATION SLAVE ON *.* TO 'am_c'@'192.0.2.2';
DROP USER IF EXISTS 'am_c'@'192.0.2.2';
```

Sesudah tiap pernyataan, F dan Pa sama-sama menyusul
(`WAIT_FOR_EXECUTED_GTID_SET`) dengan `Replica_SQL_Running=Yes`,
`Last_SQL_Errno=0`. F menerapkan ketiganya; Pa melewatkan ketiganya (akun
tidak pernah ada di Pa).

Kasus tambahan, semuanya juga dengan SQL thread Pa tetap jalan:

- Pa sudah punya akun itu sendiri (dibuat dengan `sql_log_bin=0`), lalu
  `GRANT` di M: F mendapat haknya, Pa tidak:
  `F ["GRANT REPLICATION SLAVE ON *.* TO `am_k`@`192.0.2.2`"],
  Pa ["GRANT USAGE ON *.* TO `am_k`@`192.0.2.2`"]`.
- Lalu `DROP USER IF EXISTS` di M: akun hilang di F, **tetap ada di Pa**.
- `GRANT` tunggal untuk akun yang ada di M dan F tetapi tidak di Pa: tidak
  diterapkan di Pa, tidak ada error.
- `CREATE USER` dan `GRANT` sesudah `USE db` (database yang direplikasi jadi
  database sesi): tetap dilewatkan Pa.

**Jawaban: semuanya dilewatkan** pada replika berfilter.

**Akibat bagi rencana:** Tugas 7 dan 16 membuat login cek secara lokal pada
replika sebagian. Catatan untuk keduanya: `DROP USER` dari master juga tidak
pernah sampai ke replika sebagian, jadi akun yang sudah ada di sana tinggal
sampai dibuang secara lokal.

## U-2. Akun `REQUIRE SSL` tanpa hak apa pun

```sql
CREATE USER 'dbpanel_repl'@'192.0.2.2' IDENTIFIED BY '...' REQUIRE SSL;
SHOW GRANTS FOR 'dbpanel_repl'@'192.0.2.2';
-- GRANT USAGE ON *.* TO `dbpanel_repl`@`192.0.2.2`
```

Nama `dbpanel_repl` dipakai supaya pembaca tanda di kode produk berjalan
sampai selesai; nama tidak mengubah perilaku MySQL.

Berhasil tanpa error: `SELECT @@global.server_uuid`, `read_only`,
`super_read_only`, `gtid_executed`, `init_file`, `CONNECTION_ID()`,
`CURRENT_USER()`, `IS_USED_LOCK`, `IS_FREE_LOCK`, `GET_LOCK`,
`RELEASE_LOCK`, `UNIX_TIMESTAMP()`, `SHOW GLOBAL STATUS LIKE 'Uptime'`,
`SHOW GRANTS FOR CURRENT_USER()`, `SET SESSION sql_quote_show_create=ON`,
`SET SESSION sql_mode=''`, `SELECT 1`. Fungsi produk `ReadPeer`,
`ReadPeerSign`, pembacaan bertanda, serta sesi klaim (`openClaim`,
`WaitLeaseFree`, `FinalRead`, `RecheckBeforeOpen`, `Close`) berjalan dengan
akun ini dan membaca nilai yang sama dengan admin.

Penolakan:

| Percobaan | Hasil |
|---|---|
| `SELECT * FROM db.t` | errno 1142 `SELECT command denied` |
| `mysqldump --databases db` | gagal: `Got error: 1044: Access denied for user ... to database 'db'` |
| `mysqldump --all-databases` | **tidak ditolak: exit 0 dengan dump kosong** (tanpa `CREATE DATABASE`, `CREATE TABLE`, atau `INSERT`; hanya kepala dump dan `GTID_PURGED`) |
| replika sungguhan memakai akun ini | `Replica_IO_Running=Connecting`, `Last_IO_Errno=13120`: `COM_REGISTER_REPLICA failed: Access denied ... (Errno: 1045)`; tidak ada data yang sampai |
| `mysqlbinlog --read-from-remote-source=BINLOG-DUMP-NON-GTIDS` (`COM_BINLOG_DUMP`, tanpa mendaftar dulu) | gagal: `you need (at least one of) the REPLICATION SLAVE privilege(s)`; perintah yang sama dengan akun ber-`REPLICATION SLAVE` membaca log |
| `mysqlbinlog --read-from-remote-source=BINLOG-DUMP-GTIDS` (`COM_BINLOG_DUMP_GTID`) | sama: ditolak dengan pesan yang sama; kontrol positif juga membaca log |
| `CLONE INSTANCE FROM` | errno 3862 `Clone Donor Error: 1227 : ... BACKUP_ADMIN` |

`SHOW DATABASES` hanya memperlihatkan `information_schema` dan
`performance_schema`. Itu sebabnya `mysqldump --all-databases` tidak punya
apa pun untuk ditolak: ia berhasil tanpa membawa data.

**Jawaban: semua pembacaan yang diperlukan berhasil, dan tidak ada data atau
binary log yang bisa diambil.** Satu pengecualian bentuk: `mysqldump
--all-databases` selesai "sukses" dengan isi kosong.

**Putusan pengendali:** `mysqldump --all-databases` sebagai login cek keluar
dengan kode 0 dan dump kosong; tidak ada skema atau baris yang keluar dari
server (diperiksa tes), jadi ini tidak dihitung sebagai penolakan yang gagal.

**Akibat bagi rencana:** Tugas 16 seperti tertulis, dengan satu tambahan:
pembaca tanda di produk (`markerReadableAny`) menolak akun apa pun yang tidak
bernama `dbpanel_repl`, jadi Tugas 16 harus mengubah pemeriksaan itu untuk
`dbpanel_cek`.

## U-3. Hak minimum

```sql
CREATE USER 'am_repl'@'192.0.2.2' IDENTIFIED BY '...' REQUIRE SSL;
GRANT REPLICATION SLAVE ON *.* TO 'am_repl'@'192.0.2.2';
CREATE USER 'am_clone'@'192.0.2.2' IDENTIFIED BY '...' REQUIRE SSL;
GRANT BACKUP_ADMIN ON *.* TO 'am_clone'@'192.0.2.2';
```

Replikasi dengan `am_repl`, `SOURCE_AUTO_POSITION=1`, `SOURCE_SSL=1`:
`caught up=true IO=Yes SQL=Yes IO errno=0 SQL errno=0 auto position=1`, data
sampai. CLONE dengan donor `am_clone` lewat perintah agent `mysql.cloneFrom`
(SSL): berhasil (`method clone`), data sampai.

**Jawaban: cukup.** `REPLICATION SLAVE` saja cukup untuk replikasi;
`BACKUP_ADMIN` saja cukup untuk donor CLONE.

**Akibat bagi rencana:** Tugas 3 dan 4 seperti tertulis; `cloneGrants` tidak
perlu hak tambahan.

## U-6. Akun ber-IP dan pencarian nama

Akun `'am_ip'@'192.0.2.2'`, klien dari 192.0.2.2. "Dengan nama": mysqld
dijalankan dalam mount namespace sendiri (`unshare -m`) dengan berkas
`/etc/hosts` pengganti yang memberi 192.0.2.2 nama `dbp-measure.test`; berkas
mesin tidak disentuh.

| `skip_name_resolve` | nama balik | login | `USER()` | `CURRENT_USER()` | `PROCESSLIST.HOST` |
|---|---|---|---|---|---|
| ON | tidak | ya | `am_ip@192.0.2.2` | `am_ip@192.0.2.2` | `192.0.2.2:<port>` |
| ON | ada | ya | `am_ip@192.0.2.2` | `am_ip@192.0.2.2` | `192.0.2.2:<port>` |
| OFF | tidak | ya | `am_ip@192.0.2.2` | `am_ip@192.0.2.2` | `192.0.2.2:<port>` |
| OFF | ada | ya | **`am_ip@dbp-measure.test`** | `am_ip@192.0.2.2` | **`dbp-measure.test:<port>`** |

**Jawaban: akun ber-IP cocok di kedua mode, juga saat alamatnya punya
nama.** Tetapi dengan `skip_name_resolve=OFF` dan nama balik, `USER()` dan
`PROCESSLIST.HOST` memberi nama, bukan IP.

**Akibat bagi rencana:** Tugas 5 dan 9 seperti tertulis. Kode di sana tidak
boleh menganggap bagian host dari `USER()` atau `PROCESSLIST.HOST` selalu IP.

## U-7. Bentuk alamat pada akun

`skip_name_resolve=ON`. Kernel mesin ini tanpa IPv6, jadi **alamat klien IPv6
disimulasikan**: sebuah pustaka `LD_PRELOAD` mengganti `getpeername` di
dalam mysqld, sehingga klien yang datang dari 127.0.0.11, .12, .13 terlihat
sebagai `::1`, `2001:db8::a`, dan `::ffff:192.0.2.2`. Pemformatan dan
pencocokan alamat tetap kode MySQL sendiri; pengangkutannya IPv4.

Yang tersimpan di `mysql.user.host` (bentuk tulisan, hanya diubah ke huruf
kecil):

```
@'192.0.2.2'                                 -> "192.0.2.2"
@'::1'                                       -> "::1"
@'0:0:0:0:0:0:0:1'                           -> "0:0:0:0:0:0:0:1"
@'2001:db8::a'                               -> "2001:db8::a"
@'2001:0db8:0000:0000:0000:0000:0000:000a'   -> "2001:0db8:0000:0000:0000:0000:0000:000a"
@'2001:DB8::A'                               -> "2001:db8::a"
@'::ffff:192.0.2.2'                          -> "::ffff:192.0.2.2"
```

Akun yang bisa login per alamat klien:

| klien terlihat sebagai | akun yang cocok |
|---|---|
| `192.0.2.2` (sungguhan) | hanya `@'192.0.2.2'` |
| `::1` (simulasi) | hanya `@'::1'` (bentuk panjang tidak) |
| `2001:db8::a` (simulasi) | `@'2001:db8::a'` dan `@'2001:DB8::A'` (bentuk panjang tidak) |
| `::ffff:192.0.2.2` (simulasi) | hanya `@'192.0.2.2'`; `USER()` = `...@192.0.2.2`; `@'::ffff:192.0.2.2'` tidak cocok |

**Jawaban: satu bentuk kanonik yang cocok**, yaitu bentuk pendek; alamat
IPv4 yang dipetakan ke IPv6 dilihat dan dicocokkan sebagai IPv4.

**Akibat bagi rencana:** Tugas 3 menyimpan `netip.Addr.String()` sesudah
`Unmap()`. Bagian IPv6 belum diuji dengan sambungan IPv6 sungguhan.

## U-11. `CREATE USER IF NOT EXISTS` saat replika sudah punya akunnya

F membuat sendiri akunnya (tanpa binary log), dengan password lain:

```sql
SET SESSION sql_log_bin=0;
CREATE USER 'am_u'@'192.0.2.2' IDENTIFIED BY '<password F>' REQUIRE SSL;
```

lalu di M:

```sql
CREATE USER IF NOT EXISTS 'am_u'@'192.0.2.2' IDENTIFIED BY '<password M>';
GRANT REPLICATION SLAVE ON *.* TO 'am_u'@'192.0.2.2';
```

Diulang sekali lagi saat M juga sudah punya akun itu. Kedua kali: SQL thread F
jalan (`Last_SQL_Errno=0`), password dan `ssl_type` akun F **tidak berubah**,
`GTID_SUBTRACT(gtid F, gtid M)` kosong (tidak ada GTID liar), dan `GRANT` yang
direplikasi **diterapkan** pada akun F. Login ke F dengan password M ditolak
(1045).

**Jawaban: SQL thread tetap jalan.**

**Akibat bagi rencana:** Tugas 12 membuat akun pada master baru dengan binary
log menyala; `EnsureReplicaAccountParams.Local` tidak perlu mengubah cara
Tugas 3 menulis binary log (field tambahan untuk kasus ini tidak dibuat).

# Kelompok kedua: U-4, U-5, U-8, U-9, U-10, U-12, U-13, U-14

Lingkungan sama seperti di atas (MySQL 8.0.46-0ubuntu0.24.04.5, server
mendengar di 127.0.0.1 dan 192.0.2.2). Tiap baris dijalankan sendiri, karena
satu proses tes dibatasi 9 menit:

```
flock -o -w 7000 "$MYSQLD_LOCK" go test ./internal/agent/drivers/mysql/ -run '^TestAccountMeasurements2_U4$' -count=1 -timeout 9m -v
--- PASS: TestAccountMeasurements2_U4 (46.34s)
--- PASS: TestAccountMeasurements2_U5 (15.91s)
--- PASS: TestAccountMeasurements2_U8 (41.75s)
--- PASS: TestAccountMeasurements2_U9 (88.79s)
--- PASS: TestAccountMeasurements2_U10 (44.56s)
--- PASS: TestAccountMeasurements2_U12 (42.96s)
--- PASS: TestAccountMeasurements2_U13 (19.34s)
--- PASS: TestAccountMeasurements2_U14 (15.82s)
```

U-13 dilewati (skip) bila `mysqlbinlog` tidak ada; di mesin pengukuran ada dan
tidak ada subtes yang dilewati.

## U-4. Mengganti akun tanpa host dan port, relay log masih berisi

Master M (sertifikat untuk 192.0.2.2) dan replika R yang mengikuti dengan akun
`am2_old` (TLS tanpa pemeriksaan). SQL thread R ditahan, M menulis 150
transaksi, R mengambil semuanya (150 belum diterapkan), lalu
`STOP REPLICA IO_THREAD`. M menjalankan `FLUSH BINARY LOGS` dan
`PURGE BINARY LOGS`; `gtid_purged` M memuat semua transaksi yang belum
diterapkan itu. Lalu di R, SQL thread tetap jalan:

```sql
CHANGE REPLICATION SOURCE TO SOURCE_USER='am2_new', SOURCE_PASSWORD='...',
  SOURCE_SSL=1, SOURCE_SSL_CA='...', SOURCE_SSL_VERIFY_SERVER_CERT=1;
```

Diukur dua kali, SQL thread ditahan oleh `LOCK TABLES db.t WRITE` dan oleh
`SOURCE_DELAY=3600`. Keduanya sama:

- perintah diterima;
- berkas relay log (nama dan ukuran), `Relay_Log_File`, `Relay_Log_Pos` dan
  `Retrieved_Gtid_Set` tidak berubah; `Source_Host` dan `Source_Port` tetap;
- `START REPLICA IO_THREAD` menyambung sebagai `am2_new`
  (`Source_SSL_Verify_Server_Cert=Yes`), berkas lama tetap ada;
- sesudah SQL thread dilepas, R memuat semua 151 baris, sama dengan M.

Kontrol: dengan **kedua** thread berhenti, `CHANGE` yang sama membuang relay
log (`Retrieved_Gtid_Set` kosong) dan R berakhir dengan errno IO 13114 (1236,
binary log sudah dibuang di sumber), tanpa satu baris pun.

**Jawaban: relay log dipertahankan.** **Akibat bagi rencana:** Tugas 6 varian
A. SQL thread tidak boleh berhenti di antara `STOP REPLICA IO_THREAD` dan
`START REPLICA IO_THREAD`; bila keduanya berhenti, relay log hilang.

## U-5. `DROP USER` saat akunnya sedang mengalirkan binlog

Replika memakai `dbpanel_r12_4fa19c03`@192.0.2.2 (hak persis
`REPLICATION SLAVE`, `REQUIRE SSL`). Di M: `DROP USER`. 5 detik kemudian sesi
`Binlog Dump GTID` yang sama masih ada, dan transaksi yang ditulis sesudah
`DROP USER` sampai di replika lewat sesi itu. `KILL <id>`: sesi hilang dari
`information_schema.PROCESSLIST` sesudah 1,2 ms dan thread-nya berakhir (tidak
ada lagi di `performance_schema.threads`) sesudah 1,8 ms. Sambungan ulang
replika:

| Keadaan M | `Last_IO_Errno` |
|---|---|
| tidak ada akun lain yang cocok dengan 192.0.2.2 | **1130** (`Host ... is not allowed to connect`) |
| ada `dbpanel_cek`@'%' (keadaan menurut rencana) | **1045** |

Satu pengecualian terhadap tabel itu, teramati sekali pada percobaan saat tes
disusun (tidak ada di tes yang disimpan): `dbpanel_cek`@'%' dibuat sebelum
`DROP USER`, lalu dibuang sesudah 1045 muncul; errno **tetap 1045** selama 30
percobaan sambungan ulang, walaupun tidak ada akun lain untuk 192.0.2.2. Jadi
1130 tidak selalu muncul sesudah akun terakhir yang cocok dibuang.

**Jawaban: sesi tetap hidup, berakhir dengan `KILL`, sambungan ulang 1045**
(1130 bila tidak ada akun apa pun yang cocok dengan alamat replika).
**Akibat bagi rencana:** urutan Tugas 3 (buang, lalu kill). Putusan
pengendali: errno 1130 (tidak ada akun di sumber yang cocok dengan alamat
replika) dihitung sama dengan 1045 di Tugas 3, 12, 14 dan 20; produk selalu
punya `dbpanel_cek`@'%', jadi 1045 adalah keadaan biasa.

## U-8. Perubahan akun saat `LOCK INSTANCE FOR BACKUP` dipegang sesi lain

`CREATE USER`, `GRANT` dan `DROP USER` masing-masing menunggu kunci metadata
`BACKUP LOCK` (`INTENTION_EXCLUSIVE`, `PENDING`).

- `lock_wait_timeout=5`: ketiganya gagal dengan **errno 1205 sesudah 5,0
  detik**. Sesudahnya tidak ada kunci tertunda, sesinya `Sleep`, dan tidak ada
  yang diterapkan belakangan saat kunci backup dilepas.
- Klien menyerah sendiri (menutup sambungan sesudah 2 detik) dengan
  `lock_wait_timeout=120`: **pernyataan tetap antre** di server (`Query`,
  `Waiting for backup lock`, sesudah 5 detik) dan **tetap diterapkan** begitu
  kunci dilepas (akun terbuat, hak terpasang, akun terhapus).
- Kontrol tanpa kunci backup: ketiganya berhasil.

**Jawaban: errno 1205 dalam batas.** **Akibat bagi rencana:** Tugas 3 memetakan
1205 ke P565. Batasnya harus `lock_wait_timeout` di server (atau `KILL`);
menutup sambungan saja tidak membatalkan apa pun.

## U-9. `ALTER INSTANCE RELOAD TLS` saat replikasi terverifikasi berjalan

Sertifikat dari CA uji sendiri (CA panel tidak bisa membuat sertifikat
kedaluwarsa), SAN 192.0.2.2; replika dengan
`SOURCE_SSL_VERIFY_SERVER_CERT=1`. Tiap pemasangan diperiksa: sambungan baru
memang mendapat nomor seri yang baru.

| Langkah | IO | errno | sesi Binlog Dump |
|---|---|---|---|
| muat sertifikat baru (CA sama), diterima tanpa peringatan | Yes | 0 | tetap sama, data mengalir |
| `STOP/START REPLICA IO_THREAD` | Yes | 0 | sesi baru |
| muat sertifikat **kedaluwarsa**, diterima tanpa error dan tanpa peringatan | Yes | 0 | tetap sama, data mengalir |
| `STOP/START REPLICA IO_THREAD` | Connecting | **2026** (`SSL connection error: ... certificate verify failed`) | tidak ada sesi baru; SQL thread tetap jalan |
| muat sertifikat yang berlaku lagi | Yes (sendiri) | 0 | sesi baru |

Sesi lama di sumber (yang diputus `STOP REPLICA IO_THREAD` saat sertifikat
sudah kedaluwarsa) baru hilang sendiri sesudah sekitar 1 menit.

Batas pengukuran: sertifikat berasal dari CA uji dan dipasang dengan
`SET GLOBAL ssl_ca/ssl_cert/ssl_key` lalu `ALTER INSTANCE RELOAD TLS`, bukan
lewat `mysql.tlsInstall`.

**Jawaban: tetap jalan, baru gagal saat menyambung ulang.** **Akibat bagi
rencana:** kalimat README Tugas 10 "Replikasi yang sedang berjalan tidak
terputus." Errno untuk tabel keadaan Tugas 14: **2026**, IO `Connecting`.

## U-10. Akun sementara yang ikut tersalin

M punya `dbpanel_klon_...` (`BACKUP_ADMIN`) atau `dbpanel_dump_...` (dibuat
dengan `mysql.createDumpUser`), masing-masing dua akun. Disalin ke target
dengan `mysql.cloneFrom` atau `mysql.dumpFrom` (semua database). Sesudah
salinan, kedua akun ada di target dan bisa login di sana. Satu akun dibuang di
M sebelum target tersambung, satu lagi sesudahnya; target dipasang
`super_read_only` lalu mengikuti M.

**Jawaban: hilang** di target, di keduanya (clone dan dump), untuk kedua
urutan; login 1045, SQL thread jalan, tanpa GTID liar. **Akibat bagi
rencana:** Tugas 4 seperti tertulis; `mysql.dropUser` tidak perlu bekerja pada
target baca-saja. Syaratnya target memang tersambung ke M; target yang
disalin tetapi tidak pernah tersambung tetap memegang akunnya.

## U-12. Jumlah sesi donor selama CLONE

Tabel 524 MB (CLONE 655-664 MB, 6-7 detik), proses dicuplik tiap 5 ms
(lebih dari 1000 cuplikan); puncaknya sama dengan jumlah semua sambungan yang
pernah dibuat akun itu (`performance_schema.accounts`).

| Penerima | `clone_max_concurrency` | puncak sesi donor |
|---|---|---|
| bawaan (`clone_autotune_concurrency=ON`) | 16 | **2** |
| `clone_autotune_concurrency=OFF` | 16 | **17** |

**Jawaban (hanya dicatat): 2 dengan setelan bawaan, 17** bila autotuning
dimatikan. Apakah autotuning menaikkan jumlahnya pada salinan yang jauh lebih
lama tidak diukur.

## U-13. `KILL` pada Binlog Dump yang kliennya berhenti membaca

Klien: `mysqlbinlog --read-from-remote-source=BINLOG-DUMP-GTIDS --stop-never`
milik tes, dihentikan dengan `SIGSTOP` (soket tetap terbuka). M menulis 64 MB
binlog sampai antrean kirim soket penuh (3,8-4,2 MB, tidak bergerak selama 3
detik) dan thread berstatus `Sending to client`.

`information_schema.PROCESSLIST` **menyembunyikan sesi yang di-`KILL` sebelum
thread-nya berakhir** (ia hilang begitu sambungannya ditutup). Kontrol di tes:
sesi dengan transaksi terbuka berisi 262144 baris hilang dari `PROCESSLIST`
sesudah 1,0 ms, tetapi thread-nya baru berakhir sesudah 1,5 detik (rollback).
Karena itu "berakhir" diukur dari `performance_schema.threads` (tidak ada lagi
baris dengan `PROCESSLIST_ID` itu):

| Keadaan klien | hilang dari `PROCESSLIST` | thread berakhir |
|---|---|---|
| membaca, menganggur (kontrol) | 1,3 ms | 1,5 ms |
| dihentikan, tidak ada yang dikirim | 0,8 ms | 1,0 ms |
| dihentikan, pengiriman tertahan, percobaan 1 | 0,7 ms | 0,9 ms |
| percobaan 2 | 0,6 ms | 0,9 ms |
| percobaan 3 | 0,9 ms | 1,2 ms |

`net_write_timeout=60`, jauh lebih lama daripada waktu di tabel, jadi yang
mengakhiri thread memang `KILL`.

Batas pengukuran: satu mesin, klien dihentikan dengan `SIGSTOP`; jaringan yang
membuang paket diam-diam tidak disimulasikan.

**Jawaban: thread berakhir jauh di bawah 10 detik.** **Akibat bagi rencana:**
Tugas 3 `dropWait = 10 * time.Second`. Tugas 3 direncanakan menghitung
`Remaining` dari `PROCESSLIST`, jadi `Remaining=0` di sana berarti "sambungan
sudah putus", bukan "thread sudah berakhir".

## U-14. Dump semua database di atas akun target

Target punya akun sendiri: `am2_x`@'%' (dengan hak database, tabel dan hak
dinamis), `dbpanel_cek`@'%' dengan password lain daripada milik M, dan
`dbpanel_r9_00000001`@192.0.2.2. Dimuat dengan `dumpArgs` agent
(`--all-databases`, tanpa flush) lalu `FLUSH NO_WRITE_TO_BINLOG PRIVILEGES`;
diulang lewat `mysql.dumpFrom` utuh pada target `super_read_only`.

| Saat | `mysql.user` | login akun lama target | login dengan password M |
|---|---|---|---|
| sesudah dimuat, sebelum flush | sudah milik M | **masih bisa** | ditolak (1045) |
| sesudah flush | milik M (sama persis, termasuk hash dan `ssl_type`) | ditolak (1045) | bisa |

Baris `am2_x` di `mysql.db`, `mysql.tables_priv` dan `mysql.global_grants`
juga hilang.

**Jawaban: `mysql.user` diganti seluruhnya.** **Akibat bagi rencana:** Tugas 7
hanya membersihkan salinan sebagian; dump semua database tidak perlu
pembersihan. Perlu diingat: sampai flush, akun lama target masih berlaku.

## U-15. `REQUIRE CIPHER` dan sertifikat klien

Pertanyaan: apakah akun yang hanya `REQUIRE CIPHER` (tanpa X509, ISSUER atau
SUBJECT) terputus bila `ssl_ca` diganti CA panel?

Akun `sandi` dibuat dengan `REQUIRE CIPHER 'TLS_AES_128_GCM_SHA256'`; di
`mysql.user`: `ssl_type='SPECIFIED'`, `x509_issuer=''`, `x509_subject=''`.
Sertifikat klien yang dipakai adalah `client-cert.pem` buatan MySQL sendiri
(ditandatangani `ssl_ca` semula).

| Saat | tanpa sertifikat klien | dengan sertifikat klien CA lama | akun `REQUIRE SSL` |
|---|---|---|---|
| sebelum CA panel dipasang | ditolak (1045) | bisa | bisa |
| sesudah CA panel dipasang | ditolak (1045) | gagal di TLS (`invalid connection`) | bisa |

**Jawaban: ya, terputus.** MySQL 8.0 meminta sertifikat klien juga dari akun
yang hanya `REQUIRE CIPHER`, dan memeriksanya terhadap `ssl_ca`. **Akibat:**
semua akun `ssl_type` `X509` atau `SPECIFIED` tetap didaftar dalam penolakan.
Dijaga oleh `TestRequireCipherAccountsAcrossInstall` (`tls_test.go`).

## Ringkasan

| U | Jawaban | Varian yang diambil tugas berikutnya |
|---|---|---|
| U-1 | `CREATE USER`, `GRANT`, `DROP USER` semuanya dilewatkan replika berfilter | Tugas 7 dan 16 membuat login cek secara lokal pada replika sebagian |
| U-2 | akun `REQUIRE SSL` tanpa hak bisa semua pembacaan yang diperlukan, tanpa data dan binlog (`mysqldump --all-databases` keluar 0 dengan dump kosong) | Tugas 16 seperti tertulis, plus ubah `markerReadableAny` untuk `dbpanel_cek` |
| U-3 | `REPLICATION SLAVE` cukup untuk replikasi, `BACKUP_ADMIN` cukup untuk donor CLONE | Tugas 3 dan 4 seperti tertulis |
| U-4 | relay log dipertahankan | Tugas 6 varian A |
| U-5 | sesi hidup sesudah `DROP USER`, berakhir dengan `KILL`, sambungan ulang 1045 (bisa 1130 bila tak ada akun yang cocok) | Tugas 3: buang, lalu kill; 1130 dihitung sama dengan 1045 di Tugas 3, 12, 14, 20 |
| U-6 | akun ber-IP cocok dengan atau tanpa pencarian nama; `USER()` bisa berisi nama | Tugas 5 dan 9 seperti tertulis |
| U-7 | hanya bentuk kanonik pendek yang cocok (IPv6 disimulasikan) | Tugas 3 menyimpan `netip.Addr.String()` sesudah `Unmap()` |
| U-8 | errno 1205 sesudah `lock_wait_timeout`; klien menyerah saja meninggalkan antrean | Tugas 3: 1205 menjadi P565 |
| U-9 | replikasi jalan terus saat TLS dimuat ulang; gagal saat menyambung ulang (2026) | Tugas 10: "Replikasi yang sedang berjalan tidak terputus."; Tugas 14: errno 2026 |
| U-10 | akun sementara hilang di target lewat replikasi | Tugas 4 seperti tertulis |
| U-11 | `CREATE USER IF NOT EXISTS` tidak menghentikan SQL thread | Tugas 12 tanpa field `Local` |
| U-12 | puncak 2 sesi donor (bawaan), 17 tanpa autotuning | hanya dicatat |
| U-13 | thread Binlog Dump tertahan berakhir dalam kurang dari 1 detik sesudah `KILL` (`performance_schema.threads`); `PROCESSLIST` menyembunyikan sesi lebih awal | Tugas 3 `dropWait = 10 * time.Second`; `Remaining=0` berarti sambungan putus |
| U-14 | `mysql.user` diganti seluruhnya, berlaku sejak flush | Tugas 7 hanya membersihkan salinan sebagian |
| U-15 | akun yang hanya `REQUIRE CIPHER` juga butuh sertifikat klien, jadi terputus oleh CA panel | Tugas 10: tetap didaftar dalam penolakan |
