# Pengukuran untuk rencana 5c (akun per replika, TLS wajib)

Berkas ini hanya mencatat; tidak ada kode produk yang diubah. Setiap jawaban
dijaga oleh sebuah subtes di `TestAccountMeasurements`
(`internal/agent/drivers/mysql/account_measure_test.go`), sehingga MySQL yang
berperilaku lain akan gagal di sana.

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
