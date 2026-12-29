# dbpanel

dbpanel adalah panel web untuk mengelola replikasi MySQL antar-server di
jaringan lokal, ditujukan bagi tim IT rumah sakit yang ingin pemasangan
semudah aaPanel: satu perintah untuk panel, satu perintah untuk tiap server
database. Satu binary `dbpanel` menjalankan dua peran: **panel** (UI web
lewat HTTPS, port 8080) dan **agent** (berjalan di tiap server database, terhubung ke
panel lewat mTLS di port 8443). Server database tidak perlu akses internet;
agent diunduh langsung dari panel.

Kebutuhan server: Linux amd64/arm64 dengan `systemd`, `curl` dan `sudo`.

## Pasang panel

Ganti `main` dengan branch/tag rilis yang dipakai.
```sh
curl -fsSL https://raw.githubusercontent.com/husmin-fajrin/db-panel/main/scripts/install.sh | sudo bash
```

Skrip mengunduh `SHA256SUMS` dan binary dari GitHub Releases, memeriksa
binary dengan `SHA256SUMS` (berhenti dengan "Checksum binary panel tidak
cocok" bila berbeda), memasangnya ke `/usr/local/bin/dbpanel`, membuat
pengguna sistem `dbpanel` (tanpa shell login) dan direktori panel
`/etc/dbpanel/panel/` serta `/var/lib/dbpanel/panel/` (0700, milik
`dbpanel`), memasang dan menyalakan service `dbpanel-panel` (berjalan sebagai
`dbpanel`, bukan root) lalu service `dbpanel-agent` untuk host panel sendiri,
dan mencetak alamat panel, pengguna dan sandi awal. Agent host panel adalah
agent biasa yang terpisah dari panel: saat start, panel menulis token
pemasangan untuk servernya sendiri (berlaku 15 menit), skrip menyerahkannya
ke agent, dan agent berpasangan sendiri lewat `https://127.0.0.1:8080`
(lihat "Keamanan" untuk tata letak berkas).
Rilis tertentu: tambahkan `DBPANEL_VERSION=v0.2.0` sebelum `bash`
(`... | sudo DBPANEL_VERSION=v0.2.0 bash`).

**Tanpa internet (offline):** salin binary (dari halaman rilis, atau
`dist/dbpanel` hasil `make build`) dan `scripts/install.sh` ke server, lalu:

```sh
sudo DBPANEL_BIN=/path/ke/dbpanel bash install.sh
```

**Binary agent untuk arsitektur lain:** panel selalu bisa membagikan
binary-nya sendiri ke server dengan arsitektur yang sama. Pemasangan online
juga mengunduh `dbpanel_linux_amd64` dan `dbpanel_linux_arm64` dari rilis
yang sama dan mencocokkannya dengan `SHA256SUMS` rilis itu: binary yang
tidak tercantum di `SHA256SUMS` dibuang dengan peringatan, dan binary yang
tidak cocok membatalkan penyalinan binary agent (lihat "Keamanan rilis"
untuk batas pemeriksaan ini). Dengan begitu server arm64 bisa
dipasangkan ke panel amd64 dan sebaliknya; bila unduhan itu gagal, skrip
hanya memberi peringatan. Untuk pemasangan offline, berikan direktori berisi
`dbpanel_linux_amd64` dan/atau `dbpanel_linux_arm64`. Berkas ini dibuat oleh
`make release` (`make build` hanya membuat `dist/dbpanel`):

```sh
make release   # dist/dbpanel_linux_amd64, dist/dbpanel_linux_arm64, dist/SHA256SUMS
sudo DBPANEL_BIN=dist/dbpanel_linux_amd64 DBPANEL_BIN_DIR=dist bash scripts/install.sh
```

Berkas `dbpanel_linux_amd64`/`dbpanel_linux_arm64` disalin ke
`/var/lib/dbpanel/panel/bin/` (nama lain diabaikan). Skrip aman
dijalankan ulang, juga untuk memperbarui panel (lihat "Pembaruan").

**HTTPS sejak pasang.** Panel langsung memakai HTTPS di port 8080, tanpa
langkah tambahan: ia membuat sertifikat keamanannya sendiri saat start
pertama. Alamat `http://` lama tetap bisa dibuka; browser dialihkan ke
`https://` alamat yang sama.

Saat pertama membuka `https://<ip-panel>:8080`, browser memperingatkan
bahwa sambungan "tidak aman" atau "tidak pribadi", karena sertifikat panel
belum dikenal komputer itu. Terima peringatan itu sekali, buka
`https://<ip-panel>:8080/sertifikat` (tanpa login), unduh sertifikat
keamanan panel, **cocokkan sidik jari SHA-256-nya** dengan yang dicetak
`install.sh` di akhir pemasangan (juga tampil di **Pengaturan >
Sertifikat keamanan panel** setelah login), baru pasang, lalu buka panel
lagi. Halaman itu menjelaskan langkahnya, termasuk cara melihat sidik
jari, untuk Windows, macOS, Firefox, Android, dan iPhone/iPad. Cukup sekali
per komputer atau ponsel; sesudahnya browser membuka panel tanpa
peringatan. Sertifikat itu dipasang sebagai penerbit tepercaya: bila sidik
jarinya berbeda, jangan pasang (ada yang mengganti berkasnya di jaringan).
Halaman `/sertifikat` juga bisa dibuka lewat `http://` untuk browser yang
menolak HTTPS, tetapi isinya (sidik jarinya juga) tidak terlindung di
jaringan; cocokkan selalu dengan keluaran `install.sh` atau Pengaturan.
Untuk banyak komputer lewat Group Policy, salin `web-ca.crt` langsung dari
host panel (SSH atau flashdisk) dan cocokkan sidik jarinya, jangan dari
unduhan browser.

Simpan bookmark panel dengan `https://`. Browser hanya mengingat "selalu
HTTPS" (HSTS) untuk nama DNS, tidak untuk alamat IP: alamat `http://`
dengan IP selalu terbuka tanpa enkripsi dulu sebelum dialihkan, dan orang
lain di jaringan bisa menyela di situ (mis. menampilkan halaman login
palsu). Untuk perlindungan penuh, buka panel lewat nama DNS
(`--public-host panel.rsud.local` atau **Nama dan alamat tambahan**)
dengan `https://`.

## Login pertama

Buka `https://<ip-panel>:8080` dan masuk sebagai `admin` (peringatan
browser? lihat "HTTPS sejak pasang" di atas). Sandi awal
dicetak di akhir instalasi dan tersimpan di
`/etc/dbpanel/panel/admin-initial-password` (hanya bisa dibaca root dan
pengguna `dbpanel`):

```sh
sudo cat /etc/dbpanel/panel/admin-initial-password
```

Hapus berkas itu setelah login pertama (`sudo rm
/etc/dbpanel/panel/admin-initial-password`).

Lupa sandi? Buat sandi baru (dicetak ke layar), sebagai pengguna panel
supaya berkas database tetap miliknya:

```sh
sudo -u dbpanel dbpanel panel reset-password
```

`reset-password` juga mengakhiri semua sesi yang sedang login (dalam
beberapa detik, tanpa restart panel). Sesi berakhir setelah 12 jam tanpa
aktivitas dan paling lama 24 jam setelah login.

Login dari browser yang belum pernah berhasil login dibatasi 5 percobaan
per alamat IP (alamat IPv6 dihitung per /64) dan 20 sandi salah per nama
pengguna dalam 15 menit (sandi salah di konfirmasi kata sandi ikut
dihitung ke batas nama pengguna ini), dan hanya beberapa pemeriksaan
sandi yang berjalan bersamaan (selebihnya "Server sibuk, coba lagi
sebentar"). Login yang berhasil menyimpan cookie perangkat di browser itu
(berlaku 1 tahun). Login dengan cookie itu memakai batasnya sendiri: 5
percobaan per 15 menit untuk browser itu dari satu alamat, 20 sandi salah
per 15 menit untuk browser itu dari semua alamat, dan dua pemeriksaan
sandi miliknya sendiri. Jadi login salah dari luar tidak memblokir login
dari browser yang pernah berhasil login. Batas yang habis ditolak dengan
"Terlalu banyak percobaan, coba lagi dalam 15 menit".

Me-restart panel bukan obat bila login terkunci: hitungannya memang hilang,
tetapi serangan yang masih berlangsung mengunci lagi, dan semua sesi yang
sedang login berakhir. Login sekali dari setiap browser yang akan dipakai
saat gangguan, supaya browser itu punya cookie perangkat. Lihat
"Keamanan".

## Tampilan

Panel punya dua tema: **gelap** (tema utama: latar hampir hitam, aksen neon
hanya pada busur gauge, tombol utama dan titik status) dan **terang**.
Tombol **Ganti tema** di menu samping (kiri; pada layar sempit di balik
tombol **Menu** di atas) berpindah tema dan pilihannya disimpan di peramban
itu saja. Peramban yang belum pernah memilih memakai **Pengaturan >
Tampilan > Tema bawaan**: Ikuti sistem (bawaan: mengikuti mode gelap/terang
sistem operasi), Gelap, atau Terang. Setelah peramban memilih tema lewat
**Ganti tema**, belum ada pilihan untuk kembali ke "ikuti sistem" di
peramban itu (tombolnya hanya berganti antara gelap dan terang); hapus data
situs panel di peramban untuk kembali ke tema bawaan. Di bagian yang sama **Nama instansi**
(paling panjang 60 karakter) tampil di bawah logo di menu samping;
kosongkan untuk menyembunyikannya.

Huruf ikut di dalam binary (subset Latin WOFF2, lisensi SIL OFL 1.1, lihat
`web/static/fonts/LICENSE`): Bungee untuk logo dan judul halaman, Work Sans
untuk teks, Space Mono untuk angka, alamat dan waktu. Panel tidak memuat
apa pun dari internet, jadi tampilannya sama di jaringan tertutup.

Dashboard dibuka dengan empat gauge (replika sinkron, lag tertinggi, disk
master terburuk, peringatan terbuka) dan grafik lag 24 jam per replika;
isinya dijelaskan di [Pemantauan](#pemantauan). Titik grafik berasal dari
sampel lag yang dikirim agent pada setiap pemeriksaan kesehatan (paling
banyak satu per 5 detik per server disimpan) dan disimpan 7 hari, bisa
diubah di **Pengaturan > Retensi**. Semua halaman bisa dipakai di layar
selebar 390 px (telepon) tanpa menggeser halaman ke samping; tabel yang
lebar bergulir di dalam kotaknya sendiri.

Isian tanggal (misalnya **Sejak**
di halaman Audit) memakai pemilih tanggal bawaan peramban, yang mengikuti
bahasa dan wilayah peramban atau sistem operasi: di peramban berbahasa
Inggris (AS) 2 November tampil sebagai 11/02/2026. Atur bahasa peramban
atau sistem operasi ke Indonesia agar urutannya hari/bulan/tahun.

## Tambah server database

1. Di panel buka **Server > Tambah server**, isi nama, simpan.
2. Salin perintah pemasangan yang ditampilkan, misalnya

   ```sh
   f=$(mktemp) && curl -fsSL -k --pinnedpubkey sha256//<pin> --max-redirs 0 -K - <<<'url = "https://192.168.1.10:8080/agent/install?token=..."' -o "$f" && echo "<sha256 skrip>  $f" | sha256sum -c - && sudo bash "$f"
   ```

   Perintah ini terdiri dari tiga langkah:
   1. `curl` mengunduh skrip pemasang lewat HTTPS ke berkas sementara baru dari
      `mktemp` (nama acak, hanya bisa dibaca pemiliknya; nama tetap di
      `/tmp` bisa disiapkan lebih dulu oleh pengguna lain di server itu
      lalu diubah tepat sebelum `sudo`). Server database belum mengenal
      sertifikat panel, jadi `-k` mematikan pemeriksaan penerbitnya;
      sebagai gantinya `--pinnedpubkey` hanya menerima kunci sertifikat
      panel itu sendiri (pin `sha256//...`). Mesin lain di jaringan yang
      menjawab atas nama panel ditolak sebelum token terkirim. `curl` tidak
      mengikuti pengalihan (`--max-redirs 0`), agar token tidak ikut
      terkirim ke host lain;
   2. `sha256sum -c` mencocokkan isi skrip dengan sha256 yang ditampilkan
      panel (dihitung dari skrip yang sama persis yang disajikan untuk token
      itu);
   3. hanya bila cocok, skrip dijalankan dengan `sudo`.

   Pin dan hash saling melengkapi: pin memastikan yang menjawab adalah
   panel, hash memastikan skrip yang dijalankan sebagai root adalah skrip
   yang ditampilkan panel. Skrip yang sudah terverifikasi membawa pin yang
   sama (`WEB_PIN`), yang dipakai untuk mengunduh binary agent dan
   diberikan ke `dbpanel agent pair` lewat variabel lingkungan
   `DBPANEL_WEB_PIN`; skrip itu juga membawa
   sha256 binary agent (unduhan yang tidak cocok ditolak dengan "Checksum
   binary agent tidak cocok; kemungkinan ada yang menyusup di jaringan") dan
   sidik jari CA panel, yang diberikan ke `dbpanel agent pair --ca-sha256`:
   agent menolak jawaban pairing dengan CA lain ("CA panel tidak cocok dengan
   yang diharapkan") dan menghubungi alamat agent dari skrip
   (`--agent-addr`), bukan dari jawaban pairing. Unduhan binary dan
   `dbpanel agent pair` juga tidak mengikuti pengalihan (redirect). Hash di perintah berubah
   bila token, alamat panel, CA, sertifikat panel, atau binary agent di panel berubah; bila
   `sha256sum -c` gagal tanpa alasan jelas, muat ulang halaman server lalu
   salin perintah yang baru.

   Perintah ini butuh shell bash (atau zsh): URL bertoken diberikan ke
   `curl` lewat here-string (`<<<`), bukan sebagai argumen, sehingga token
   tidak terlihat di `ps`. Perintah tetap tercatat di riwayat shell; awali
   dengan spasi bila `HISTCONTROL` berisi `ignorespace`/`ignoreboth`
   (bawaan Ubuntu), atau jalankan `export HISTCONTROL=ignorespace` dulu.
3. Jalankan perintah itu di server database. Binary agent diunduh dari
   panel (tidak perlu internet) dan diperiksa sha256-nya, service
   `dbpanel-agent` dipasang, dan agent dipasangkan dengan token sekali pakai
   serta CA panel yang dipin.
4. Server tampil online di panel beserta info sistem dan MySQL.

Server database harus bisa menjangkau panel di port 8080 (unduhan dan
pairing) dan 8443 (koneksi agent). Bila panel menolak token pairing
(kedaluwarsa, sudah dipakai, atau salah), `dbpanel agent pair` berhenti
dengan "pemasangan gagal: token ditolak oleh panel". Token itu tidak bisa
dipakai lagi: buat token baru dari halaman server (bila server itu sudah
pernah terpasang dan tombol **Buat token baru** tidak ada, klik **Pasang ulang
agent**), lalu jalankan perintah pemasangan yang ditampilkan.

Bila `dbpanel agent pair` berhenti sesudah panel menjawab (jawabannya tidak
bisa dibaca atau tidak lengkap, CA-nya bukan yang diharapkan, sertifikatnya
tidak sah, berkas tidak bisa ditulis di server ini, atau panel menjawab
galat 5xx), tokennya sudah atau mungkin sudah terpakai, jadi jangan ulangi
perintah yang sama. Agent menulis "pemasangan gagal: <sebab>.", lalu satu
kalimat tentang tokennya, lalu jalan keluarnya, dan berhenti dengan kode 4
(skrip pemasang menulis "Pairing gagal; token pairing ini mungkin sudah
terpakai. Ikuti petunjuk di atas." dan juga berhenti dengan kode 4). Kalimat
tentang tokennya ada tiga, menurut keadaannya:

- jawaban datang dari panel yang pinnya diberikan (`--web-pin`, selalu ada di
  perintah dari halaman server): "Panel sudah menerima token pairing ini,
  jadi token itu sudah terpakai dan perintah yang sama akan ditolak. Bila
  server ini sudah pernah terpasang, agent lamanya sudah diputus dari panel
  dan sertifikatnya tidak diterima lagi.";
- tanpa pin, jawaban itu bisa datang dari yang bukan panel Anda: "Bila
  jawaban itu datang dari panel Anda, token pairing ini sudah terpakai dan
  perintah yang sama akan ditolak; bila server ini juga sudah pernah
  terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya tidak
  diterima lagi.";
- panel menjawab galat 5xx (sebab yang ditulis diawali "panel menjawab 5…"):
  "Panel gagal menyelesaikan pairing; token pairing ini mungkin sudah
  terpakai, jadi perintah yang sama bisa ditolak. Agent lama server ini,
  bila ada, tidak diputus oleh pairing ini."

Jalan keluarnya sama untuk ketiganya: "Buka halaman server ini di panel: bila
ada tombol Buat token baru, klik itu; bila tidak, klik Pasang ulang agent.
Lalu jalankan perintah pemasangan yang ditampilkan di server ini."

Bila `dbpanel agent pair` berhenti dengan "alamat agent dari panel tidak
valid; tidak ada yang disimpan di server ini. Token pairing ini sudah
terpakai, jadi perintah yang sama akan ditolak. Bila server ini sudah pernah
terpasang, agent lamanya sudah diputus dari panel dan sertifikatnya tidak
diterima lagi. Buka halaman server ini di panel, klik Pasang ulang agent
(dengan kata sandi panel), lalu jalankan perintah pemasangan yang
ditampilkan di server ini.", ikuti kalimat itu: jangan ulangi perintah yang
sama, karena tokennya sudah terpakai (kodenya juga 4).

Di host panel sendiri, agent berpasangan lewat `local-pair-token` (saat
`dbpanel agent` dimulai tanpa `agent.yaml`, atau lewat `dbpanel agent pair
--token-file`), dan halaman server tidak punya tombol untuk itu: jalan
keluarnya `install.sh`, dan kodenya 1. Sesudah panel menjawab, agent menulis
"pemasangan gagal: <sebab>.", kalimat tentang tokennya seperti di atas,
lalu dua kalimat terakhir ini: "Server ini adalah host panel: jalankan ulang
install.sh di host panel (perintah yang sama dengan bagian Pasang panel di
README). Memulai ulang dbpanel-agent saja tidak cukup: berkas tokennya masih
berisi token yang sudah terpakai." Untuk galat 5xx dua kalimat itu berbunyi
"Server ini adalah host panel: jalankan ulang install.sh di host panel
(perintah yang sama dengan bagian Pasang panel di README). Memulai ulang
dbpanel-agent saja mungkin tidak cukup: berkas tokennya masih berisi token
yang mungkin sudah terpakai." Skrip menghentikan panel, melepas agent lama
(`dbpanel panel reset-local-agent`), menyalakan panel, lalu menyerahkan
token baru ke agent dan menyalakan `dbpanel-agent`. Untuk "alamat agent dari
panel tidak valid" di host panel, dua kalimat terakhirnya yang pertama.

Dua penolakan lain di host panel:

- Panel menolak token dari `local-pair-token` (403) saat `dbpanel agent`
  dimulai: agent menulis "pemasangan gagal: token ditolak oleh panel. Server
  ini adalah host panel: jalankan ulang install.sh di host panel (perintah
  yang sama dengan bagian Pasang panel di README). Memulai ulang
  dbpanel-agent saja tidak cukup: berkas tokennya masih berisi token yang
  ditolak itu."
- Panel menolak token dari `dbpanel agent pair --token-file <berkas>`: agent
  menulis "pemasangan gagal: token ditolak oleh panel. Token di <berkas>
  ditolak panel. Bila panel menolaknya hanya karena perintah ini tidak
  menghubungi panel lewat 127.0.0.1 atau ::1, token itu belum terpakai:
  jalankan lagi perintah ini di host panel dengan --panel yang menunjuk ke
  127.0.0.1 (seperti https://127.0.0.1:8080, alamat yang dipakai agent host
  panel). Selain itu token itu tidak bisa dipakai lagi; token baru untuk agent
  host panel hanya dibuat oleh install.sh, yang memasangkan agent di
  /etc/dbpanel: jalankan ulang install.sh di host panel (perintah yang sama
  dengan bagian Pasang panel di README)."

`dbpanel agent pair --token-file` tidak mengirim token bila agent di
direktorinya sudah dipasangkan (ada `agent.yaml`). Di `/etc/dbpanel`, direktori
yang dipasangkan `install.sh`, agent menulis "agent di /etc/dbpanel sudah
dipasangkan (berkas /etc/dbpanel/agent.yaml ada); token tidak dikirim ke
panel. Untuk memasangkan ulang agent host panel: pindahkan
/etc/dbpanel/agent.yaml ke tempat lain, lalu jalankan ulang install.sh di
host panel (perintah yang sama dengan bagian Pasang panel di README)." Di
direktori lain (`--dir`) ia menulis "agent di <direktori> sudah dipasangkan
(berkas <direktori>/agent.yaml ada); token tidak dikirim ke panel. install.sh
hanya memasangkan agent di /etc/dbpanel. Untuk memasangkan ulang agent di
<direktori> dengan token ini: pindahkan <direktori>/agent.yaml ke tempat
lain, lalu jalankan lagi perintah ini."

Bila `dbpanel agent` (service `dbpanel-agent`) dimulai sebelum agent
dipasangkan, ia tidak berjalan dan berhenti dengan kode 2: "agent belum
dipasangkan. Buka halaman server ini di panel (Tambah server bila belum ada)
dan jalankan perintah pemasangan yang ditampilkan; bila tidak ada perintah,
klik Buat token baru, atau Pasang ulang agent bila server ini pernah
terpasang. Di host panel: jalankan ulang install.sh." Perintah `lock-master`,
`unlock-master` dan `set-role` yang perlu masuk ke MySQL menulis "agent belum
dipasangkan" sebagai sebab galatnya.
Bila perintah pemasangan agent berhenti dengan "error: 429", panel sedang membatasi permintaan dari alamat itu. Tunggu satu menit, lalu jalankan lagi.
Lihat juga panduan "Pemasangan agent berhenti".

**Pasang ulang agent:** bila server database dipasang ulang atau isi
`/etc/dbpanel` di server itu hilang, buka halaman server lalu klik **Pasang
ulang agent**. Dialognya menulis "Pasang ulang agent di <server>? Agent
yang sekarang tetap bekerja sampai agent baru terpasang. Perintah
pemasangannya ditampilkan sekali dan berlaku 15 menit." dan meminta kata
sandi panel (tidak diminta lagi selama 10 menit sesudah kata sandi Anda
terbukti benar; lihat "Keamanan"). Panel membuat token baru dan
menampilkan perintah pemasangan **sekali saja**; salin dan jalankan perintah
itu di server tersebut dalam 15 menit. Sesudah halaman itu ditutup atau
dimuat ulang, halaman server dan daftar server hanya menulis "Token pasang
ulang aktif sampai pukul <jam>. Perintahnya hanya ditampilkan sekali; bila
hilang, buat token baru." Perintah yang hilang dibuat lagi dengan **Buat
token baru**. Server yang belum pernah berpasangan tidak berubah: token
pertamanya berlaku 24 jam, tanpa kata sandi. Agent lama tetap bekerja sampai
agent baru berhasil dipasangkan; saat itu koneksi agent lama langsung
diputus dan sertifikatnya tidak diterima lagi. Ini juga cara mencabut
sertifikat agent yang kuncinya diduga bocor. Server panel sendiri tidak perlu
dipasangi agent dari halaman server: `install.sh` memasang dan
memasangkan agent-nya (service `dbpanel-agent`), dan server itu tidak bisa
dihapus. Bila isi `/etc/dbpanel` di host panel hilang, jalankan ulang
`install.sh`: tanpa `/etc/dbpanel/agent.yaml` skrip melepas agent lama
(`dbpanel panel reset-local-agent`) dan agent host panel berpasangan lagi
sebagai server yang sama (riwayat dan pemantauannya tetap).

**Hapus server:** koneksi agent-nya langsung diputus dan sertifikatnya
ditolak. Service `dbpanel-agent` di server itu tetap terpasang; matikan
dengan `sudo systemctl disable --now dbpanel-agent`.

## Alamat panel untuk agent

Panel menebak IP-nya sendiri (IPv4 non-loopback pertama) untuk perintah
pairing dan alamat yang dihubungi agent. Bila tebakan salah (mis. server
punya beberapa kartu jaringan), jalankan panel dengan `--public-host`:

```sh
sudo systemctl edit dbpanel-panel
# isi:
# [Service]
# ExecStart=
# ExecStart=/usr/local/bin/dbpanel panel --public-host 192.168.1.10
sudo systemctl restart dbpanel-panel
```

Nilai `--public-host` yang pernah diberikan disimpan di database panel dan
tetap dipakai (mengalahkan deteksi otomatis) pada start berikutnya,
walaupun flag tidak diberikan lagi.

Agent menghubungi panel lewat HTTPS. Perintah pemasangan di halaman server
selalu memuat alamat `https://` dan pin kunci sertifikat panel
(`--pinnedpubkey sha256//...`); perintah lama yang masih berisi `http://`
tidak berlaku lagi (tokennya pun sudah kedaluwarsa), jadi salin perintah
baru dari halaman server. Pairing manual:

```sh
sudo DBPANEL_TOKEN=... DBPANEL_WEB_PIN='sha256//...' dbpanel agent pair \
  --panel https://192.168.1.10:8080 --ca-sha256 <sidik jari CA>
```

Pin ada di **Pengaturan > Sertifikat keamanan panel** (juga `WEB_PIN=` di
skrip pemasang). Tanpa pin, `agent pair` menolak panel HTTPS yang
sertifikatnya tidak dikenal mesin itu.

Sertifikat panel memuat alamat panel (`--public-host`), nama host mesin
(bila berupa nama lengkap dengan titik), dan alamat kartu jaringan panel.
Panel dibuka dengan nama atau alamat lain (mis. nama DNS kantor)? Tambahkan
di **Pengaturan > Sertifikat keamanan panel > Lanjutan > Nama dan alamat
tambahan**.

## Replikasi MySQL

Alurnya: **Hubungkan MySQL** di setiap server, **Siapkan sebagai master**
di server sumber, lalu **Buat replika** dari halaman master. Setiap alur
adalah pekerjaan bertahap di **Pekerjaan**; tahap yang butuh persetujuan
menunggu tombol Anda dan menjelaskan akibatnya.

**Teks dari agent.** Galat dan pesan yang ditulis agent di server, bukan
oleh panel, tampil dengan awalan "Pesan dari agent <server> (bukan dari
panel): …", dijadikan satu baris dan dipotong bila panjang. Di log
pekerjaan, baris dari agent diawali `agent: `. Artinya panel hanya
meneruskan kalimat itu: perintah atau saran di dalamnya adalah saran agent
server itu, bukan langkah dari panel. Ikuti hanya bila Anda yakin agent
itu memang agent server Anda (misalnya perintah `sudo dbpanel agent …`
yang dijalankan di server itu sendiri).

### Versi MySQL yang diuji

| Seri | Diuji dengan | Sistem operasi |
|---|---|---|
| 8.0 | 8.0.46 | Ubuntu 24.04 |
| 9.7 | 9.7.4 | Ubuntu 24.04 |

"Belum diuji" berarti panel belum pernah dicoba dengan versi itu: Anda diberi
peringatan (dengan centang persetujuan saat menghubungkan), servernya ditandai,
dan keputusan lanjut atau tidak ada pada Anda. Panel menilai menurut seri, jadi
rilis lain di seri 8.0 (8.0.26 ke atas) dan 9.7 tidak ditandai. Sistem operasi
selain Ubuntu 24.04 belum diuji, dan panel tidak memberi peringatan untuk itu.
Selengkapnya, termasuk Percona, MariaDB, dan batas MySQL 9, ada di panduan
[Versi MySQL yang belum diuji](#versi-mysql-yang-belum-diuji).

Agent yang belum diperbarui tidak bisa mengatakan apakah versinya sudah diuji.
Untuk seri 8.0 dan 9.7 (atau bila versinya tidak terbaca) panel lalu menulis
peringatan di bawah ini; untuk seri lain, misalnya 8.4 atau 9.0, yang tampil
peringatan "belum diuji" dengan centang persetujuan. "Agent di <server> belum
diperbarui, jadi panel belum bisa memastikan apakah MySQL versi <versi> di
sana sudah diuji. Untuk memastikannya, perbarui agent di server itu (Pasang
ulang agent di halaman server)."

### Hubungkan MySQL

Di halaman server, masukkan akun admin MySQL di server itu. Pakai akun
admin khusus untuk panel (misalnya `panel_admin`; jangan diawali
`dbpanel_`, yang dipakai akun buatan panel), bukan `root` atau akun yang
juga dipakai orang atau aplikasi: layar pengalihan aplikasi
(lihat "Pengalihan aplikasi") tidak menampilkan sesi akun yang dipakai
agent bila sesi itu tersambung dari server itu sendiri (socket,
`localhost`, `127.0.0.1`, `::1`), dan sesinya dari host lain hanya
ditandai "akun admin panel". Kosongkan host agar agent memakai socket
lokal (disarankan). Agent hanya mau tersambung ke MySQL di server itu
sendiri: host kosong atau `localhost`, alamat loopback (`127.0.0.1`,
`::1`), alamat salah satu antarmuka jaringan server itu, atau nama yang
semua alamatnya termasuk itu. Host lain ditolak dengan "MySQL yang
disambungkan harus berada di server ini (soket, 127.0.0.1, atau alamat
server ini sendiri); <host> bukan alamat server ini." Akun tersimpan yang
host-nya (sekarang) bukan alamat server ini, atau namanya tidak bisa
dicari, tidak dipakai: setiap akses agent ke MySQL gagal dengan teks itu
atau teks DNS di bawah. Pada master dan replika yang siap dipantau, panel
menampilkan teks itu sebagai keterangan status "Tidak terjangkau", juga
sebagai "Pesan MySQL" di halaman master (di "Detail teknis") atau replika;
pada master lama yang dikarantina panel tidak menampilkannya. Perbaikannya: **Hubungkan MySQL**
lagi dari panel dengan host kosong atau alamat server itu sendiri.

**Port** hanya diperlukan bila akun itu tidak berlaku untuk `localhost`, atau
bila agent tidak bisa menjangkau soketnya (soket di `/tmp`: layanan agent
memakai `/tmp` sendiri), dan MySQL tidak mendengarkan di port 3306. Isi Host
dan Port dengan alamat dan port baris `mysqld` di `sudo ss -ltnp`, bukan port
33060; Host `127.0.0.1` bila alamatnya tertulis `*`, `0.0.0.0` atau `[::]`.
Tanpa port, dipakai 3306.

Bila host akun tersimpan bukan kosong (misalnya `127.0.0.1` atau alamat
server itu sendiri), agent tersambung lewat port. Sebelum mengirim apa pun,
agent memastikan program yang menjawab di port itu milik akun MySQL (atau
root), sebab selama MySQL mati program lain bisa memakai port yang sama dan
meminta kata sandi. Tidak ada yang perlu disiapkan untuk pemeriksaan ini, juga
sesudah MySQL dinyalakan ulang atau diperbarui. Bila agent menolak, lihat
"Port MySQL dijawab program lain" di "Memperbaiki baris merah".

Nama host yang tidak bisa dicari tetap ditolak, dengan "alamat MySQL
<host> tidak bisa dicari (DNS): <sebab>. MySQL yang disambungkan harus
berada di server ini (soket, 127.0.0.1, atau alamat server ini sendiri)."
(sebabnya "tidak ada alamat" bila nama itu tidak punya alamat sama
sekali); periksa DNS server itu. Agent mencari nama itu sekali dan
tersambung ke alamat yang sudah diperiksa. Setelah agent dimutakhirkan,
server yang akun tersimpannya menyebut alamat yang tidak ada di salah satu
antarmuka server itu sendiri (misalnya alamat NAT atau alamat publik)
gagal di setiap akses MySQL dengan teks "… bukan alamat server ini." di
atas, termasuk penjaga karantina, sampai Anda menjalankan **Hubungkan
MySQL** lagi dari panel dengan host lokal; pada server yang dikarantina
akun itu harus punya semua hak yang diperiksa panel (lihat "Peran dan
sumber yang dipin").

Agent menyimpan akun itu tersegel di
`/etc/dbpanel/mysql.cred` di server itu; panel tidak menyimpannya dan
tidak menampilkannya lagi. Bila akun kurang hak, panel menampilkan
perintah `GRANT` yang perlu dijalankan. Panel menyusun perintah itu sendiri,
hanya dari daftar tetap hak yang diperiksanya (di bawah) dan nama akun yang
dilaporkan agent; teks dari agent tidak pernah ditampilkan sebagai perintah. Bila agent
melaporkan hak yang kurang dalam bentuk lain, panel menulis "Agent
melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi
perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui
agent server ini." Bila sebagian hak yang kurang dikenal panel dan sebagian
tidak, penolakan pekerjaan (misalnya Siapkan master) menulis perintah GRANT
yang dikenal lebih dulu, lalu kalimat itu, sekali. Panel juga tidak menyusun perintah untuk akun yang
namanya kosong, terlalu panjang, atau memuat karakter selain huruf, angka,
`_`, `.`, `-` dan `%` (pada host juga `:` dan `/`), misalnya kutip atau
spasi. Untuk akun seperti itu panel menulis "Panel tidak menampilkan perintah
GRANT karena nama akun admin MySQL server ini kosong, terlalu panjang, atau
memuat karakter yang tidak biasa. Berikan sendiri hak ON *.* berikut di sesi
MySQL sebagai root: <hak>. Atau klik Hubungkan ulang di halaman server ini
dan pakai akun yang namanya hanya huruf, angka, garis bawah, titik dan tanda
hubung." Di tempat <hak>, hak yang diminta tanpa grant option ditulis
lebih dulu (misalnya "RELOAD, PROCESS"), lalu hak yang perlu grant option
dengan "dengan WITH GRANT OPTION" (misalnya "BACKUP_ADMIN, FLUSH_TABLES
dengan WITH GRANT OPTION"; di MySQL 8 hak dinamis seperti ini menyimpan
grant option-nya sendiri, jadi tulis `WITH GRANT OPTION` di `GRANT` untuk hak
itu), lalu bila perlu "GRANT OPTION untuk hak statis (GRANT USAGE ON *.* …
WITH GRANT OPTION)" (hak statis berbagi satu grant option). Bila panel tidak
bisa membaca hak yang kurang, kalimat sesudah kalimat pertama menjadi "Hak
yang kurang tidak bisa dibaca panel: berikan sendiri hak yang diperiksa panel
(daftarnya di README, bagian Hubungkan MySQL) di sesi MySQL sebagai root,
atau klik Hubungkan ulang …", yaitu daftar di bawah.

Saat Buat replika memberi akun dump sementara RELOAD karena akun admin master
tidak bisa memberikan FLUSH_TABLES, log pekerjaannya memuat kalimat panel
sendiri, tanpa kata-kata agent: "Akun dump sementara mendapat RELOAD (yang
juga membolehkan RESET MASTER), bukan FLUSH_TABLES, karena akun admin MySQL
master tidak bisa memberikan FLUSH_TABLES.", lalu salah satu dari: "Jalankan
di master sebagai root: GRANT FLUSH_TABLES ON *.* TO '<pengguna>'@'<host>'
WITH GRANT OPTION" (perintah yang disusun panel untuk akun yang tercatat);
kalimat di atas untuk nama akun yang tidak biasa, dengan "master" dan
"halaman server master"; atau "Panel tidak bisa mencocokkan peringatan
agent master tentang akun dump ini dengan akun admin MySQL master yang
tercatat, jadi perintahnya tidak ditampilkan. Buka halaman server master dan
klik Segarkan; hak yang kurang lalu tampil di sana." Peringatan agent dalam bentuk lain tercatat seperti
peringatan agent lain: diberi label "agent:", satu baris, dibatasi, dan nilai
berkutipnya disensor.

Di server yang dikarantina
(master lama), MySQL baca-saja menolak `GRANT` biasa, jadi spanduknya
menulis "Akun admin MySQL ini kurang hak. Jalankan di server ini: sudo
dbpanel agent grant-admin, lalu klik Segarkan." (lihat "Memberi hak SHOW
DATABASES di server yang dikarantina").

Contoh akun khusus (jalankan sebagai `root` di MySQL server itu, sesuaikan
sandinya; hak di bawah adalah daftar yang diperiksa panel):

```sql
CREATE USER 'panel_admin'@'localhost' IDENTIFIED WITH caching_sha2_password BY '<sandi>';
GRANT ALL ON *.* TO 'panel_admin'@'localhost' WITH GRANT OPTION;
```

Hak global (`ON *.*`) yang diperiksa untuk akun admin (`ALL ... WITH GRANT
OPTION` di atas sudah memegang semuanya):

- `CREATE USER, RELOAD, PROCESS, SELECT, LOCK TABLES, SHOW VIEW, TRIGGER,
  EVENT, REPLICATION CLIENT, REPLICATION SLAVE` dengan `WITH GRANT OPTION`;
  server replika juga `DROP, CREATE, INSERT, UPDATE, DELETE, ALTER, INDEX,
  CREATE VIEW, CREATE ROUTINE, ALTER ROUTINE, REFERENCES, CREATE TEMPORARY
  TABLES` (untuk memuat dump).
- `SYSTEM_VARIABLES_ADMIN, REPLICATION_SLAVE_ADMIN, CLONE_ADMIN,
  PERSIST_RO_VARIABLES_ADMIN` dan `CONNECTION_ADMIN` (dipakai `ALTER
  INSTANCE RELOAD TLS` saat panel memasang sertifikat MySQL).
- `BACKUP_ADMIN` dan, di MySQL 8.0.31 ke atas, `FLUSH_TABLES`, keduanya
  `WITH GRANT OPTION`, karena agent memberikannya ke akun yang dibuatnya:
  `BACKUP_ADMIN` ke akun salin sementara (untuk
  CLONE), `FLUSH_TABLES` ke akun dump sementara (lihat "Akun yang dibuat panel di master").

Kata sandi MySQL yang Anda ketik melintas jaringan lewat HTTPS
(terenkripsi).

**Satu server, satu layanan MySQL.** Itu pemasangan yang didukung. Setiap
kali melapor, agent memeriksa proses mana yang menjawab akun tersimpannya:
apakah proses itu bekerja di folder data layanan MySQL server ini, atau
memang proses utama layanan itu menurut systemd. Sebelum menjawab "bukan",
agent membaca ulang berkas pengaturan MySQL layanan (tanpa menulis apa pun).
Bila proses utama layanan menurut systemd tidak bisa dibaca (misalnya server
tanpa systemd) dan masih ada kemungkinan itu MySQL layanan (folder data
disebut di baris perintahnya, atau berkas pid layanan menunjuknya),
jawabannya "belum bisa memeriksa"; begitu juga untuk proses yang dijalankan
oleh proses utama layanan itu. Bila terbukti bukan
(misalnya Port yang diisi milik MySQL kedua, atau port yang diterbitkan
kontainer), panel membuka peringatan **Agent tersambung ke MySQL lain** (di
Telegram: "agent tersambung ke MySQL lain"), yang tidak bisa dibungkam dengan
Jangan ganggu. Panel tidak menolak perintah apa pun karena pemeriksaan ini.
Isi peringatannya: "Agent di server ini tersambung ke MySQL yang bukan MySQL
layanan server ini (folder datanya bukan folder data layanan), jadi kunci dan
pemeriksaan panel di server ini bisa berlaku pada MySQL yang berbeda dari
yang dipakai aplikasi. Panel tidak punya tombol untuk memperbaiki ini.
Langkah pertama dikerjakan di luar panel: pastikan MySQL mana yang sebenarnya
dipakai aplikasi di server ini. Sesudah itu, sesudah mengikuti peringatan
lain di halaman server ini, bila ada, jadikan MySQL itu layanan MySQL server
ini (atau hentikan yang lain lalu nyalakan layanan), dan baru kemudian pakai
Hubungkan MySQL lagi. Yang didukung: satu server, satu layanan MySQL.
Laporan terakhir yang menyatakan ini: <waktu>." Bila yang menjawab bukan
MySQL, kalimat pertamanya berbunyi: "Yang menjawab di alamat MySQL yang
dipakai agent di server ini bukan MySQL (misalnya proxy atau penerus port
milik container), jadi kunci dan pemeriksaan panel di server ini bisa berlaku
pada MySQL yang berbeda dari yang dipakai aplikasi." Peringatan tertutup
begitu laporan berikutnya menyatakan prosesnya sesuai; laporan yang tidak
bisa memeriksa, atau tidak ada, tidak menutupnya. Bila pengaturan datadir
MySQL diubah sesudah agent berjalan, letak MySQL yang diingat agent bisa
sudah usang; jalan keluarnya: mulai ulang agent dbpanel di server itu
(`sudo systemctl restart dbpanel-agent`). Sebab jawaban terakhir
tertulis di log agent (`sudo journalctl -u dbpanel-agent`), satu baris "MySQL
process check changed" setiap kali jawabannya berubah.

Bila agent tidak bisa memeriksa, tidak ada peringatan baru: halaman server
hanya menulis "Agent belum bisa memeriksa proses MySQL mana yang ia sambungi
di server ini (<sebab>). Ini saja bukan tanda kerusakan." Selama peringatan
di atas masih terbuka, baris itu berbunyi: "Agent belum bisa memeriksa ulang
proses MySQL mana yang ia sambungi di server ini (<sebab>). Peringatan Agent
tersambung ke MySQL lain tetap ada: ia hanya tertutup bila pemeriksaan
menjawab bahwa itu MySQL layanan server ini. Agent memeriksa lagi pada setiap
laporan saat MySQL terbaca, jadi sebab di atas harus hilang dulu di server
itu." Sebabnya salah satu: "sambungannya sudah tertutup saat diperiksa",
"proses di ujung sambungan tidak ditemukan", "keterangan proses di server itu
tidak bisa dibaca", "proses itu berakhir saat diperiksa", "folder data MySQL
layanan tidak bisa ditentukan", "nomor proses layanan MySQL tidak bisa
dibaca", "hanya berkas pid layanan yang menunjuk proses itu, sedangkan folder
datanya lain", "opsi saat proses itu dijalankan tidak cukup untuk
memastikannya", "pemeriksaan tidak selesai tepat waktu", "pemeriksaan gagal",
atau "sebab tidak diketahui". Agent versi lama tidak memeriksa, dan panel
tidak menulis apa pun tentangnya.

### Siapkan master

Panel memeriksa server, lalu mengaktifkan binary log, GTID, format binlog
ROW, `server_id` yang unik, dan plugin CLONE, memasang sertifikat MySQL, dan
paling akhir (tahap **Verifikasi**) membuat login pemeriksaan `dbpanel_cek`.
Yang bisa berubah tanpa restart langsung diterapkan. Nama dan masa simpan
binary log yang sudah ada dipertahankan.

Login `dbpanel_cek` tidak punya hak apa pun; akun yang dipakai replikasi dibuat
kemudian, satu per replika (lihat "Akun yang dibuat panel di master"). Bila
master masih punya akun replikasi bersama `dbpanel_repl` dari pemasangan lama,
pekerjaan berhenti di tahap pertama, sebelum mengubah apa pun: "Di server
<server> masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa
menyalin data dari alamat mana pun, jadi Siapkan master berhenti sebelum
mengubah apa pun. Bila tidak ada server lain yang memakainya, jalankan sebagai
root MySQL di server itu: <perintah DROP USER> Lalu tekan Ulangi."

Sertifikat MySQL adalah bagian pekerjaan ini dan tidak pernah dilewati: tanpa
sertifikat yang terbukti disajikan MySQL, pekerjaan gagal, login
pemeriksaan tidak dibuat, dan server belum siap dipakai untuk replikasi. Pekerjaan
Siapkan master dari panel versi lama yang belum selesai dan tidak punya tahap
sertifikat tidak dilanjutkan; mulai lagi Siapkan master.

- **Restart:** bila binary log masih mati atau MySQL hanya mendengar di
  `127.0.0.1`, MySQL harus direstart. Pilih **Restart MySQL di master
  sekarang** (aplikasi terputus beberapa detik; lakukan di jam sepi), atau
  restart sendiri nanti lalu klik **Sudah saya restart — periksa lagi**:
  panel membaca nilai yang berlaku dan tidak merestart lagi.
- **Format binlog:** bila sebelumnya `MIXED`/`STATEMENT`, koneksi aplikasi
  yang sudah terbuka tetap memakai format lama sampai tersambung ulang.
  Restart aplikasi (atau MySQL) di jam sepi sebelum membuat replika.
- **Firewall:** master yang tadinya hanya mendengar di localhost akan
  mendengar di semua alamat (`bind_address=0.0.0.0`). Buka port MySQL
  master hanya untuk IP replika, misalnya:

  ```sh
  sudo ufw allow from 192.168.1.21 to any port 3306 proto tcp
  # atau firewalld:
  sudo firewall-cmd --permanent --add-rich-rule='rule family=ipv4 source address=192.168.1.21 port port=3306 protocol=tcp accept'
  sudo firewall-cmd --reload
  ```
- **Alamat untuk replika:** setiap replika harus bisa menjangkau port
  MySQL master di alamat yang tertera di halaman master. Panel memakai
  alamat tempat agent master terhubung; bila master punya beberapa kartu
  jaringan, di balik NAT, atau dihubungi lewat VPN, ubah lewat **Ubah
  alamat untuk replika**. Alamat itu diperiksa dari server replika saat
  replika berikutnya dibuat.
- **Sertifikat MySQL:** tahap **Pasang sertifikat MySQL** memberi MySQL
  master sertifikat dari panel (lihat "Sertifikat MySQL" di bawah), tanpa
  restart. Sertifikat itu memuat alamat server di panel dan alamat untuk
  replika; bila alamat untuk replika diubah ke nama atau IP lain, klik
  **Pasang sertifikat MySQL** di halaman server master agar alamat baru
  ikut tercantum.

#### Peringatan data master berubah atau mundur

Siapkan master, dan promote yang selesai, mencatat identitas MySQL master
(`server_uuid`) dan nomor transaksi tertinggi milik master itu. Pada topologi
yang sudah ada sebelum catatan ini, laporan pertama dari master menjadi
catatannya. Bila laporan master sesudahnya membawa identitas lain, atau nomor
yang lebih kecil, panel membuka peringatan **Data master berubah atau mundur**
(di Telegram: "data master berubah atau mundur"), peringatan Kritis yang tidak
bisa dibungkam dengan Jangan ganggu. Panel tidak menolak atau mengubah apa pun
di server mana pun. Peringatan itu tetap terbuka juga bila laporan berikutnya
kembali tampak biasa (nomornya naik lagi dengan sendirinya); ia tertutup hanya
bila Siapkan master dijalankan lagi di master itu, atau promote mengganti
masternya.

**Peringatan ini bisa terlewat.** Panel hanya melihat data yang mundur bila
ada laporan yang tiba sebelum master menulis sebanyak transaksi yang hilang.
Jadi tidak adanya peringatan ini tidak membuktikan apa pun. Laporan dalam
setengah menit pertama sesudah Siapkan master atau promote juga tidak dinilai.

Bila identitasnya berubah: "Panel melihat (<waktu>) MySQL di master ini
melapor dengan identitas (server_uuid) yang lain daripada yang dicatat panel
pada <waktu catatan>. Ini terjadi bila folder datanya diganti atau dibuat
ulang, jadi replika mungkin mengikuti data yang tidak lagi dimiliki master
ini. Berkas identitas (auto.cnf) yang terhapus saja tidak menghilangkan data,
jadi peringatan ini bukan bukti bahwa ada data yang hilang."

Bila nomornya turun: "Nomor transaksi tertinggi milik master ini turun: panel
mencatat <nomor lama> pada <waktu catatan>, lalu master melaporkan <nomor
baru> pada <waktu>. Biasanya ini berarti datanya dikembalikan ke keadaan yang
lebih lama; riwayat transaksi MySQL yang direset, atau transaksi terakhir yang
hilang saat server mati mendadak, juga bisa menghasilkan ini. Angka yang naik
lagi sesudahnya tidak mengembalikan transaksi yang hilang."

Keduanya diakhiri dengan: "Periksa setiap replika master ini: replika yang
tetap jalan bisa menyimpan data yang berbeda tanpa error apa pun, jadi
replikasi yang berjalan bukan bukti datanya sama. Perbaikan yang aman untuk
tiap replika adalah Resync ulang di halaman replikanya. Resync ulang membuang
data replika itu, termasuk transaksi yang hanya ada di sana; bila transaksi
itu masih diperlukan, selamatkan dulu. Sesudah semua replika selesai, jalankan
Siapkan master lagi (tombol Siapkan sebagai master di halaman server master
ini; bila tidak langsung terlihat, ada di Tindakan lanjutan) untuk menutup
peringatan ini. Bila Resync ulang ditolak karena master belum siap, jalankan
Siapkan master lebih dulu; peringatan ini lalu tertutup, tetapi replikanya
tetap harus di-Resync ulang."

Saat tertutup, sebabnya "Siapkan master sudah dijalankan lagi dan panel
mencatat ulang data master ini; itu tidak membuktikan data replikanya sudah
sama" atau "server ini bukan master lagi di panel".

### Buat replika

- **Nama database yang tidak lazim:** nama di luar aturan agent (huruf, angka,
  `_`, `$` dan `-`, paling panjang 64 karakter) ditampilkan di daftar dan
  dialog diapit tanda kutip, karakter di luar ASCII ditulis sebagai kode
  (misalnya `\u200b`), dan diberi tanda "(nama tidak lazim)", supaya tidak
  terlihat sama dengan nama lain. Hanya tampilannya; namanya tidak ditolak di
  sini.
- **Kata sandi panel:** tombol **Buat replika** di form dan tombol **Tambah
  database** di halaman database replika meminta kata sandi panel Anda
  setiap kali, sama seperti **Bangun ulang sebagai replika**. Tanpa kata
  sandi yang benar, panel menjawab "Konfirmasi tidak berlaku; ulangi
  konfirmasi." dan tidak ada pekerjaan yang dimulai.
- **Dikunci dulu sebelum diisi:** sebelum memuat data dari server lain ke
  server tujuan atau memulai replikasi di sana, agent mengunci server tujuan
  sendiri lebih dulu, juga bila server itu masih tanpa peran. Server baru yang
  sudah Anda buka untuk ditulis ikut terkunci lagi saat muat dimulai. Bila
  agent tidak bisa memastikan server itu baca-saja, perintahnya ditolak dan
  datanya tidak dimuat (lihat "Memperbaiki baris merah").
- **Server tujuan khusus:** server tujuan dijadikan **hanya-baca penuh**
  (`read_only` + `super_read_only`): tidak ada akun yang bisa menulis,
  termasuk admin; hanya replikasi yang mengubah data. Aplikasi boleh
  membaca dari replika, tidak boleh menulis. Database lama di server
  tujuan dibuang (panel selalu meminta persetujuan dan menyebut namanya).
  Bila server tujuan sudah mereplikasi dari server lain, panel menyebut
  sumber itu dan baru menghapus pengaturannya setelah Anda setujui.
- **Cara menyalin:** semua database ke server kosong memakai CLONE (cepat);
  sebagian database, atau **Paksa dump**, memakai mysqldump. Saat dump
  dimulai, master dikunci sesaat (`FLUSH TABLES WITH READ LOCK`); kueri
  panjang di master membuat kunci itu menunggu dan penulisan aplikasi ikut
  tertahan. Buat replika dan tambah database **di jam sepi**. Selama data
  dimuat, replika sementara bisa ditulis; jangan arahkan aplikasi ke sana.
- **`lower_case_table_names`** master dan replika harus sama. Nilai ini
  hanya bisa diatur saat MySQL pertama kali dipasang; bila berbeda, pasang
  ulang MySQL di server tujuan dengan nilai master, atau pilih server lain.
- **Akun MySQL setelah CLONE:** CLONE (dan dump semua database) menyalin
  juga akun-akun MySQL master ke replika. Akun admin yang tersimpan untuk
  replika (misalnya `dbpanel_admin` buatan panel) tidak berlaku lagi, dan
  pekerjaan menunggu di tahap **Salin data**. Buka halaman server replika,
  klik **Hubungkan MySQL**, masukkan akun admin MySQL milik **master**
  (akun yang sama dengan di Hubungkan MySQL master), lalu kembali ke
  halaman pekerjaan dan klik **Sudah saya hubungkan ulang — lanjutkan**.
  Data tidak disalin ulang. Sejak itu akun-akun di replika sama dengan di
  master.
- **Tahap pekerjaan:** **Periksa master**, **Periksa server tujuan**,
  **Buat akun replikasi**, **Pasang MySQL**, **Siapkan replika**, **Salin
  data**, **Pasang sertifikat MySQL**, **Sambungkan replikasi**,
  **Verifikasi**. **Resync ulang** sama, tanpa **Pasang MySQL**.
- **Pasang MySQL:** bila server tujuan belum punya MySQL, agent memasang seri
  yang sama dengan master (8.0, 8.4, atau 9.7): di Ubuntu/Debian dari paket
  distribusi bila serinya cocok, selain itu dari repositori resmi MySQL
  (`repo.mysql.com`); di keluarga RHEL 8, 9, dan 10 dari repositori resmi
  (seri 8.0 tidak tersedia untuk EL10). Seri lain pasang manual.
  Jalur repositori resmi di Ubuntu/Debian hanya untuk amd64 (repositori itu
  tidak punya paket arm64) dan rilis berikut: Ubuntu focal dan lunar (8.0),
  jammy dan noble (8.0, 8.4, 9.7), oracular (8.0, 8.4), plucky (8.4),
  questing dan resolute (8.4, 9.7); Debian bullseye (8.0, 8.4), bookworm
  (8.0, 8.4, 9.7), trixie (8.4, 9.7). Di luar itu agent menolak sebelum
  mengunduh apa pun: "MySQL tidak dipasang: panel tidak bisa memasang MySQL
  <seri> dari repositori resmi MySQL di server ini (<sebab>). Pasang MySQL
  <seri> secara manual, hubungkan di halaman server (Hubungkan MySQL), lalu
  klik Ulangi". Sebelum memasang paket server, agent memeriksa versi yang akan
  dipasang; bila repositori di server itu menawarkan yang lain: "MySQL tidak
  dipasang: mysql-community-server di repositori server ini <temuan>, bukan
  seri <seri> yang diminta. Di server ini jalankan "<perintah>", lalu klik
  Ulangi. Bila tetap begitu, pasang MySQL <seri> secara manual, hubungkan di
  halaman server (Hubungkan MySQL), lalu klik Ulangi". Agent yang belum
  diperbarui ditolak tombolnya oleh baris "Versi agent"; bila versinya
  berubah sesudah pemeriksaan itu: "Agent di <server> belum diperbarui ke
  versi panel dan belum bisa memasang MySQL 9.7. Perbarui agent di server itu
  (Pasang ulang agent di halaman server), lalu klik Ulangi."
- **Login pemeriksaan:** pada tahap **Sambungkan replikasi**, sesudah salinan
  cara apa pun, panel memastikan `dbpanel_cek` ada di replika dan sandinya bisa
  dipakai. Bila tidak: "Login pemeriksaan di replika <replika> belum bisa
  dipakai (<sebab>), jadi replikasi belum disambungkan: tanpa login itu
  promote berikutnya akan ditolak. Tekan Ulangi. Bila tetap gagal, jalankan
  Buat replika dari awal untuk server ini."
  Sebabnya bisa "MySQL di sana menolak sandinya: login itu sudah ada dengan
  sandi lain, atau terkunci".
- **Buat akun replikasi:** panel membuat akun MySQL khusus replika ini
  (`dbpanel_r<nomor>_<8 heksa>`) untuk alamat yang dilihat master, lalu
  membuktikan dari server tujuan bahwa akun itu bisa masuk, sebelum
  perintah apa pun mengubah server tujuan. Bila master melihat alamat lain
  daripada alamat sambungan replika, pekerjaan berhenti di sini: "Replika
  <replika> belum bisa masuk ke master <master> dengan akun barunya. Master
  melihat replika ini dari alamat <alamat menurut master>, sedangkan replika
  menyambung dari alamat <alamat sambungan>. Belum ada data yang dihapus.
  Bila ada NAT atau proxy di antara keduanya, pastikan replika selalu keluar
  dari satu alamat yang tetap, lalu tekan Ulangi."
- **TLS:** master wajib punya sertifikat MySQL dari panel. Salinan (CLONE
  dan dump, masing-masing dengan akun sementara sendiri) dan replikasi
  selalu terenkripsi dan memeriksa sertifikat master.
- **Sertifikat MySQL dan verifikasi:** setelah data tersalin, tahap
  **Pasang sertifikat MySQL** memberi replika sertifikatnya sendiri dan
  berkas CA MySQL panel (`<datadir>/dbpanel-tls/mysql-ca.crt`). Bila master
  punya sertifikat dari panel (selalu, untuk master yang disiapkan dengan
  versi ini), replika memverifikasinya: replikasi memakai
  `SOURCE_SSL_CA` dan `SOURCE_SSL_VERIFY_SERVER_CERT=1` (sertifikat harus
  diterbitkan CA MySQL panel dan memuat alamat master), dan dump memakai
  `--ssl-mode=VERIFY_IDENTITY`. Jadi penyerang di jaringan tidak bisa
  menyamar sebagai master. **CLONE hanya memeriksa rantai sertifikat**
  (`clone_ssl_ca`: sertifikat donor harus diterbitkan CA MySQL panel),
  tidak memeriksa nama host, karena MySQL tidak menyediakan pemeriksaan
  nama untuk CLONE; sertifikat dari CA itu hanya dimiliki server yang
  dikelola panel.
  Tahap **Verifikasi** menunggu paling lama 1 menit sampai sambungan itu
  terbukti; bila tidak, replikasi dihentikan dan pekerjaan gagal.

### Sertifikat MySQL

Panel punya penerbit sertifikat sendiri untuk MySQL (CA MySQL,
`/etc/dbpanel/panel/mysql-ca.crt` dan `mysql-ca.key`, dibuat saat panel pertama
start, masa 10 tahun), terpisah dari CA agent. Tiap server mendapat
sertifikat sendiri (masa 2 tahun) yang hanya memuat nama yang panel
ketahui sendiri: alamat server di panel dan, untuk master, alamat untuk
replika. Agent membuat kuncinya di server itu
(`<datadir>/dbpanel-tls/server.key`, folder 0700 dan berkas 0600 milik
user `mysql`); kunci tidak pernah meninggalkan server. Agent (root)
membuka folder itu sekali dan menulis, mengganti nama, serta mengatur izin
lewat descriptor-nya, tidak lewat path: tautan yang dipasang pemilik
datadir tidak pernah diikuti. MySQL memuat
sertifikat baru tanpa restart (`ALTER INSTANCE RELOAD TLS`, butuh hak
`CONNECTION_ADMIN`), lalu agent mencoba sambungan baru yang memeriksa
sertifikat itu; bila gagal, berkas lama dikembalikan dan pekerjaan gagal.
Agent melaporkan nomor seri sertifikat yang dilihatnya disajikan MySQL,
dan panel hanya mencatatnya bila sama dengan yang diterbitkannya (bila
tidak, pekerjaan gagal tanpa mencatat apa pun).

- **Siapkan master**, **Buat replika**, dan **Resync ulang** memasang
  sertifikat di server yang disiapkan (tahap **Pasang sertifikat MySQL**).
  Di **Siapkan master** sertifikat itu wajib: gagal memasangnya
  menggagalkan pekerjaan, dan sesudah MySQL menyala panel membacanya sekali
  lagi sebelum membuat login pemeriksaan.
- **Sertifikat kedaluwarsa.** Replikasi yang sedang berjalan tidak terputus.
  Sambungan baru (sesudah replika menyambung ulang) ditolak karena
  pemeriksaan sertifikat gagal (kesalahan MySQL 2026), sampai sertifikatnya
  diperpanjang.
- **Pasang sertifikat MySQL** di halaman server (dengan konfirmasi kata
  sandi) memasang atau memperbarui sertifikat server yang sudah ada.
  Halaman server menampilkan nomor seri dan masa berlakunya.
- **Replika yang belum memverifikasi master** (topologi yang dibuat versi
  lama) tampil di halaman master dengan peringatan **Sambungan replikasi belum
  diverifikasi**. Pemeriksaan sertifikat tidak lagi menjadi langkah
  tersendiri: **Siapkan master** memasang sertifikat master, dan **Buat
  replika**, **Resync ulang**, serta **Perbaiki sambungan replikasi**
  menyambungkan replikasi dengan verifikasi. Untuk replika yang bertanda itu,
  tekan **Perbaiki sambungan replikasi** di halaman replikanya; master harus
  sudah punya sertifikat dari panel (**Pasang sertifikat MySQL** di halaman
  servernya). Replika baru ditandai terverifikasi setelah thread IO-nya
  terlihat tersambung dengan `SOURCE_SSL_VERIFY_SERVER_CERT=1` (panel
  menunggu paling lama 1 menit; bila belum, pekerjaan gagal dan bisa
  di-**Ulangi**). Pengarahan ulang saat promote memakai aturan yang sama.
  Setelah itu tandanya mengikuti laporan kesehatan replika siap yang agent-nya
  sama versinya dengan panel: ditandai saat thread IO tersambung dengan
  verifikasi ke sumber topologi dan master punya sertifikat panel (misalnya
  replika yang dihentikan operator lalu dijalankan lagi), dan dicabut bila
  laporan menunjukkan verifikasi mati.
- **Pekerjaan pemeriksaan sertifikat dari versi panel sebelumnya** (tombol
  tersendiri di halaman master yang sekarang sudah tidak ada) tetap tercantum
  di **Pekerjaan** dan **Audit**. Yang terputus oleh pembaruan panel gagal
  dengan "panel dimulai ulang saat job berjalan"; replikasi yang dihentikannya
  dijalankan lagi bila agent replikanya tersambung, dan bila tidak bisa,
  replika itu tidak lagi ditandai dihentikan oleh panel (pakai **Start
  replika**). Pekerjaan itu tidak bisa diulang:
  "Pekerjaan jenis ini sudah tidak ada di panel ini, jadi tidak bisa diulang.
  Bila halaman master menandai sebuah replika "Sambungan replikasi belum
  diverifikasi", buka halaman replika itu."
- **Perpanjangan otomatis:** panel memeriksa setiap hari (pertama kali 10
  menit setelah start) dan menjalankan **Pasang sertifikat MySQL** sendiri
  untuk sertifikat yang habis dalam 30 hari, bila agent-nya terhubung dan
  server itu tidak sedang menjalankan pekerjaan lain. Bila sertifikat
  tinggal kurang dari 14 hari, peringatan **Sertifikat MySQL hampir
  kedaluwarsa** ("Sertifikat MySQL <nama> kedaluwarsa dalam N hari",
  tingkat peringatan, ikut dikirim ke Telegram) terbuka sampai
  sertifikatnya diperpanjang. Sertifikat keamanan panel (web)
  memperbarui dirinya sendiri; lihat "Keamanan". Sertifikat HTTPS yang
  sedang dipakai panel (biasanya sertifikat sendiri yang diunggah) yang
  tinggal kurang dari 14 hari membuka peringatan **Sertifikat HTTPS panel
  hampir kedaluwarsa** di server host panel.
- **Alamat master berubah.** Sertifikat MySQL master hanya memuat alamat
  saat diterbitkan. Setelah **Ubah alamat untuk replika** ke alamat yang
  belum dimuat, halaman master meminta **Pasang sertifikat MySQL** dulu,
  dan **Buat replika**/**Resync ulang** menolak di tahap pertama
  ("Alamat master berubah ...") sampai sertifikatnya diperbarui.
- **Sertifikat klien MySQL.** Sertifikat panel mengganti `ssl_ca` MySQL.
  Bila ada akun yang masuk dengan sertifikat klien (`REQUIRE X509`,
  `ISSUER`, `SUBJECT` atau `CIPHER`; MySQL meminta sertifikat klien juga
  dari akun yang hanya `REQUIRE CIPHER`) dan `ssl_ca` saat ini berbeda, agent menolak
  memasang sertifikat panel dan menyebut akun-akun itu: aplikasi itu akan
  terkunci bila `ssl_ca` diganti. Di daftar itu, tanda petik, koma, spasi
  dan karakter tak tampak dalam nama akun ditulis sebagai kodenya: `\x27`
  tanda petik tunggal, `\x22` tanda petik ganda, `\x2c` koma, `\x20` spasi,
  `\x5c` garis miring terbalik, dan karakter tak tampak `\x..` atau
  `\u....`. **Siapkan master** berhenti di tahap
  pertama, sebelum apa pun diubah, dengan pesan dari agent yang diikuti
  "Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus
  akun tersebut. Ubah dulu akun itu supaya tidak memakai sertifikat klien
  (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya siap,
  lalu tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien,
  server ini tidak bisa dipakai sebagai master atau replika di panel."

### Akun yang dibuat panel di master

| Akun | Di mana | Hak | Berlaku |
| --- | --- | --- | --- |
| `dbpanel_r<nomor>_<8 heksa>@'<alamat IP replika>'` | master dan replika penuh | `REPLICATION SLAVE` | selama replika dikelola |
| `dbpanel_dump_<8 heksa>@'<alamat IP replika>'` | master | baca data untuk dump | satu dump |
| `dbpanel_klon_<8 heksa>@'<alamat IP replika>'` | master | `BACKUP_ADMIN` | satu CLONE |
| `dbpanel_cek@'%'` | semua server di topologi | tidak ada | selama topologi ada |

- `dbpanel_cek@'%'`: login pemeriksaan. Agent memakainya untuk membaca server
  lain (kandidat, master lama, replika) dan tanda kunci promote. Wajib TLS,
  sandi acak 24 karakter, tanpa hak apa pun: tidak bisa membaca data atau
  binary log dan tidak bisa menjadi donor CLONE. Satu-satunya hak yang pernah
  menempel padanya adalah tanda kunci promote, pada database yang tidak pernah
  ada. Periksa dengan `SHOW GRANTS FOR 'dbpanel_cek'@'%';`.
- `dbpanel_dump_<8 heksa>@'<alamat replika>'`: akun sementara untuk satu
  dump (baca data, kunci singkat), dibuat sesaat sebelum dump dan dihapus
  sesudahnya, juga bila dump gagal atau dibatalkan. Di MySQL 8.0.31 ke atas
  akun ini mendapat `FLUSH_TABLES`, bukan `RELOAD` (lihat "Keamanan"). Bila
  penghapusan gagal, log pekerjaan menyebut perintah `DROP USER` yang perlu
  dijalankan; agent juga menyapu sendiri, tiap jam, akun dump yang berumur
  lebih dari 6 jam dan tidak sedang dipakai. Sandi akun dump kedaluwarsa 1 hari setelah dibuat
  (`PASSWORD EXPIRE INTERVAL 1 DAY`). Akun ini wajib TLS (`REQUIRE SSL`) dan
  hanya untuk satu alamat IP replika yang bukan loopback, jadi master tanpa
  TLS tidak bisa disalin dengan dump.
- `dbpanel_klon_<8 heksa>@'<alamat IP replika>'`: akun sementara untuk satu
  CLONE. Hak hanya `BACKUP_ADMIN` (donor CLONE), tanpa batas jumlah
  sambungan. Aturannya sama dengan akun dump: wajib TLS, satu alamat IP
  bukan loopback, sandi kedaluwarsa 1 hari, dan disapu agent sesudah 6 jam
  bila tertinggal dan tidak sedang dipakai.
- `dbpanel_r<nomor server>_<8 heksa>@'<alamat IP replika>'`: akun replikasi
  milik satu replika. Hak hanya `REPLICATION SLAVE`, wajib TLS
  (`REQUIRE SSL`), plugin `caching_sha2_password`. Agent hanya membuatnya di
  server yang dipin master; replika penuh mendapatnya lewat replikasi. Saat
  akun itu dihapus, agent juga memutus sambungan yang masih memakainya. Agent
  tidak pernah mengubah akun yang sudah ada; penolakannya ada di
  "Memperbaiki baris merah", bagian "Akun replikasi per replika".

Halaman master menyebut dua hal tentang akun `dbpanel_r…`, di atas daftar
**Replika**. Akun replika yang sudah dilepas tetapi belum terhapus di master
itu disebut beserta sebab terakhirnya. Akun yang ada di master tetapi tidak
tercatat di panel disebut beserta jumlah sambungannya; panel tidak pernah
menghapus akun yang tidak dikenalnya, dan mencatatnya di log audit sebagai
"Akun replika tidak dikenal terlihat". Daftar akun master dibaca saat agent
master tersambung, sekali sehari, dan sesudah pekerjaan atau penghapusan akun,
bukan saat halaman dibuka. Bila daftar itu tidak bisa dibaca, catatan terakhir
tetap ditampilkan.

Agent hanya mau membuat, mengubah, atau menghapus akun yang namanya
diawali `dbpanel_`, dan menolak perintah yang menghapus data, menimpa
server, atau mengubah replikasi di server yang sedang dibaca replika lain
(master), apa pun yang diminta panel. Di master yang dipin agent tidak
pernah mengubah akun yang sudah ada (sandi dan haknya tetap). Bila "Siapkan
master" dijalankan ulang untuk topologi baru sementara `dbpanel_cek` dengan sandi lain
masih ada dari persiapan sebelumnya, pekerjaan berhenti dan menyebut perintah
`DROP USER` yang perlu dijalankan di master (hanya bila tidak ada replika
lain yang memakainya), dengan host baris akun yang memang ada (misalnya
`'dbpanel_cek'@'10.0.0.%'`, tidak selalu `'%'`). Dua permintaan pembuatan login itu
yang datang bersamaan dijalankan agent satu per satu, jadi
yang kedua menemukan akun yang baru dibuat dan tidak mengubahnya.

### Kebijakan lokal agent

Operator di server database bisa menonaktifkan perintah tertentu untuk
agent di server itu, misalnya di master produksi. Buat
`/etc/dbpanel/agent-policy.yaml` (milik root, mode 0644 atau 0600, tidak
bisa ditulis grup atau pengguna lain):

```yaml
deny:
  - mysql.dropDatabases
  - mysql.dumpFrom
  - mysql.cloneFrom
  - mysql.resetReplica
  - mysql.configureReplication
```

lalu `sudo systemctl restart dbpanel-agent`. Perintah yang ditolak dijawab
"perintah dinonaktifkan oleh kebijakan lokal server ini". Berkas yang
izinnya longgar membuat agent menolak berjalan (lihat
`journalctl -u dbpanel-agent`). Agent mencatat setiap perintah yang
diterimanya (nama, parameter dengan sandi disamarkan, hasil, durasi) di
journal.

### Peran dan sumber yang dipin

Agent mengingat peran servernya di `/etc/dbpanel/role` (`master`,
`replica`, atau `quarantined`) dan master yang diikuti replika di `/etc/dbpanel/source`
(`host:port`). Berkas peran ditulis saat "Siapkan master" atau "Buat
replika" pertama berhasil; berkas sumber saat replikasi atau salinan data
(dump, CLONE) pertama kali diarahkan ke master. Sesudah itu agent sendiri
menolak perintah panel yang tidak cocok, walau panelnya disusupi: master
menolak hapus database, salin data dari server lain, dijadikan atau
dikonfigurasi sebagai replika, dikunci read-only, membuat akun selain login pemeriksaan
`dbpanel_cek` dan akun dump sementara `dbpanel_dump_<8 heksa>`
dari satu alamat IP, mengubah akun yang sudah ada, mengganti `server_id`,
dan restart MySQL kecuali sekali sesudah pengaturan yang memang menunggu
restart; replika menolak buka kunci, dijadikan master, perintah akun
replikasi per replika (akun itu dibuat di master saja; login pemeriksaan
`dbpanel_cek@'%'` dibuat hanya bila belum ada baris `dbpanel_cek` di host mana
pun), dan master selain sumbernya. Satu
pengecualian, pada salinan pertama sebagian database (`mysql.dumpFrom` dari
sumber yang dipin): agent membuang semua baris `dbpanel_cek` serta akun
`dbpanel_r…` dan `dbpanel_klon_…` di server tujuan, lalu membuat lagi
`dbpanel_cek@'%'` (wajib TLS) dengan sandi yang dikirim panel.

Peran **quarantined** dipakai untuk master lama sesudah promosi replika:
servernya menolak semua yang ditolak replika, ditambah perintah promosi
(`mysql.lockForPromote`, `mysql.promote`, `mysql.repoint`,
`mysql.unlockPromote`) dan pelepasan peran (`mysql.releaseRole`). Ia hanya
bisa dibangun ulang (rebuild: hapus database, dump atau CLONE, dikonfigurasi
sebagai replika, replikasi) dari sumber yang dipin, yaitu master barunya.
Bangun ulang itu juga butuh persetujuan root di server itu (lihat "Mode
ketat" di bawah). Panel tidak bisa melepas server ini seperti replika. Karantina
hanya berakhir lewat bangun ulang yang selesai, atau dengan `set-role` di
server itu sendiri. Bila panel mencoba melepasnya, agent menjawab "server
ini dikarantina (quarantined); perintah mysql.releaseRole ditolak.
Karantina hanya lepas lewat bangun ulang yang selesai, atau dengan perintah
di server ini: sudo dbpanel agent set-role unassigned (atau sudo dbpanel
agent set-role master bila server ini akan menjadi master lagi)". Agent
tidak pernah menurunkan pin `quarantined` (atau pin lain) berdasarkan
keadaan MySQL.

**Mode ketat (strict mode).** Di server yang dikarantina (quarantined),
agent hanya menjalankan perintah panel yang tidak membuang data MySQL.
Tanpa persetujuan, yang tetap jalan:

- membaca keadaan: pemantauan, status MySQL, daftar database, koneksi,
  pemeriksaan awal, binlog, dan status serta log pekerjaan agent;
- penyelamatan: **Periksa data tertinggal** (`mysql.leftover`),
  **Amankan data tertinggal** (`mysql.salvage`), serta daftar, **Unduh**
  dan **Hapus** berkas salvage. **Periksa** dan **Amankan** butuh pin
  sumber di server itu; tanpa pin sumber keduanya ditolak dengan "server
  ini dipin sebagai quarantined tanpa sumber yang dipin; perintah
  mysql.leftover ditolak. Pin master barunya dulu di server ini: sudo
  dbpanel agent set-source <host:port>" (untuk **Amankan**: perintah
  mysql.salvage). Daftar, **Unduh** dan **Hapus** berkas salvage tetap
  jalan;
- menyimpan berkas CA panel (`mysql.tlsTrust`). **Periksa data
  tertinggal** dan **Amankan data tertinggal** memakainya untuk memeriksa
  sertifikat master baru, dan penyelamatan harus bisa jalan tanpa
  persetujuan. Perintah ini hanya menulis berkas CA dan tidak menyentuh
  data;
- yang hanya mengencangkan: membuat MySQL baca-saja (read-only)
  (`mysql.setReadOnly`; membukanya tetap ditolak), menghentikan replikasi
  (`mysql.stopReplica`), dan membatalkan pekerjaan agent (`job.cancel`);
- **Hubungkan MySQL** (`mysql.connect`): hanya menyimpan akun yang terbukti
  bisa masuk ke MySQL di server itu dan punya semua hak yang diperiksa
  panel (lihat "Hubungkan MySQL"). **Periksa data tertinggal** butuh akun
  yang berfungsi, dan penjaga karantina butuh hak itu untuk memasang
  baca-saja lagi. Akun yang kurang hak ditolak dan tidak disimpan; akun
  yang tersimpan tetap dipakai: "server ini dikarantina (quarantined):
  akun <akun> belum punya semua hak yang dibutuhkan, jadi tidak disimpan.
  Jalankan di server ini: sudo dbpanel agent reset-admin (membuat akun
  dbpanel_admin dan menyimpannya sebagai akun agent), lalu klik Segarkan di
  halaman server ini. Hubungkan MySQL tidak perlu diulang." Lihat
  "Memberi hak SHOW DATABASES di server yang dikarantina";
- karantina ulang di bawah sumber yang sama (`mysql.quarantine`),
  pencatatan replika (`mysql.recordReplicas`), pembacaan sumber yang dipin
  (`mysql.probeSource`, `mysql.waitSynced`), dan pertanyaan form bangun
  ulang tentang persetujuan (`mysql.rebuildApproval`).

Yang butuh persetujuan root di server itu: semua langkah bangun ulang (hapus
database, dump, CLONE, konfigurasi dan filter replikasi, start dan reset
replikasi, pengaturan dan restart MySQL), membuat login pemeriksaan
`dbpanel_cek@'%'` (hanya bila belum ada baris `dbpanel_cek` di host mana
pun; perintah akun replikasi per replika ditolak) dan akun dump (agent tidak menolaknya,
tetapi MySQL yang baca-saja menolak membuatnya kecuali selama pemuatan
bangun ulang), menghapus akun dump dan akun salin sementara
(nama berawalan `dbpanel_dump_` atau `dbpanel_klon_`), serta kunci dan sertifikat
MySQL (`mysql.tlsRequest`, `mysql.tlsInstall`). Dua hal tetap ditolak
walau ada persetujuan: menghapus akun selain akun dump dan salin sementara (seperti
di master; misalnya akun replikasi), dan memasang MySQL (`mysql.install`;
master lama sudah punya MySQL). Kecuali lewat bangun ulang dengan salinan
pertama sebagian database: salinan itu membuang `dbpanel_cek`,
`dbpanel_r…` dan `dbpanel_klon_…` di server itu, lalu membuat lagi
`dbpanel_cek@'%'`. Penolakannya "server ini dipin sebagai quarantined; perintah
<perintah> ditolak. Untuk mengubah peran jalankan di server ini: sudo
dbpanel agent set-role <peran>". Tanpa persetujuan yang berlaku, agent menolak dengan
kode `needs_local_approval` dan teks "server ini dikarantina (quarantined)
mengikuti sumber <host:port>; perintah <perintah> butuh persetujuan root di
server ini. Jalankan di server ini: sudo dbpanel agent approve <kode> (kode
berlaku <N> menit lagi)". Bila permintaan persetujuannya sendiri tidak bisa
dibuat, agent menolak dengan "server ini dikarantina (quarantined); perintah
<perintah> butuh persetujuan root di server ini, tetapi permintaan
persetujuan tidak bisa dibuat: <sebab>. Perbaiki folder pin agent di server
ini (disk atau izin), lalu ulangi dari panel." Cara menyetujui ada di
"Persetujuan di server untuk bangun ulang" (bagian "Master lama" di
"Promote"). Perintah promosi
dan pelepasan peran tidak pernah diberi kode: tabel peran menolaknya, apa
pun persetujuannya. Server yang dikarantina tanpa pin sumber menolak
perintah yang butuh persetujuan dengan "server ini dipin sebagai
quarantined tanpa sumber yang dipin; perintah <perintah> ditolak. Pin master
barunya dulu di server ini: sudo dbpanel agent set-source <host:port>".

Bila berkas pin tidak bisa dibaca, di server mana pun, hanya perintah dari
daftar "tetap jalan" di atas yang dijalankan. Perintah lain ditolak dengan
"pin peran/sumber agent tidak bisa dipakai, perintah <perintah> ditolak:
<sebab>". Pertanyaan form bangun ulang (`mysql.rebuildApproval`) juga
dijawab dengan teks itu, bukan "persetujuan tidak diperlukan": server itu
mungkin dikarantina.

Karena memasang sertifikat butuh persetujuan, panel tidak memasang
sertifikat MySQL baru di server yang dikarantina. Perpanjangan sertifikat
harian melewatinya. Memasang sertifikat MySQL di sana, atau
mengulang pekerjaan sertifikatnya, ditolak dengan "Server ini dikarantina
(quarantined); sertifikat MySQL-nya dipasang lagi saat dibangun ulang
sebagai replika." Sertifikat baru dipasang saat server itu dibangun ulang.

Hanya di server `quarantined`, panel bisa melihat transaksi master lama
yang tidak dimiliki master barunya (`mysql.leftover`: jumlah transaksi,
tabel dan jumlah baris, rentang waktu, tanpa isi data) dan mengekstraknya
ke berkas SQL (`mysql.salvage`) di `/var/lib/dbpanel/salvage`
(direktori 0700, berkas 0600, paling besar 2 GiB, dihapus otomatis
setelah 7 hari) untuk diunduh dan dijalankan ulang secara manual. Pada
format binlog STATEMENT atau MIXED, literal string yang memuat baris
berakhiran `/*!*/;` bisa mengacaukan ringkasan `mysql.leftover` (jumlah dan
rentang waktu); logging berbasis baris (ROW), yang diwajibkan panel, tidak
terpengaruh.

Pin **master** tidak bisa diubah dari panel. Peran **replika** bisa
dilepas panel sendiri, setelah replikasinya dihentikan dan direset, lewat
**Lepas replika**, **Hapus server**, atau saat pekerjaan
**Buat replika** dibatalkan. Server itu kembali tanpa peran (`role` berisi
`unassigned`), tetapi **pin sumbernya tetap**: panel masih hanya bisa
mengarahkan replikasi, dump, atau CLONE ke master yang sama. Perintah ke
master lain ditolak dengan pesan "server ini dipin mengikuti sumber
`<host:port>`; … jalankan di server ini: sudo dbpanel agent set-source
<host:port>". Jadi panel yang disusupi tidak bisa memakai pelepasan peran
untuk mengarahkan replika ke master pilihannya; ia masih bisa menimpa data
server yang dilepas dari master yang sama. Peran dan sumber hanya diubah di
server itu sendiri:

```sh
sudo dbpanel agent set-role master       # atau replica, quarantined, atau unassigned (hapus peran dan sumber)
sudo dbpanel agent set-source 10.0.0.5:3306
```

Baris bantuan untuk `set-role`, `unlock-master` dan `approve` (`dbpanel
agent help`):

```text
  dbpanel agent set-role {master|replica|quarantined|unassigned} [--ya] [--dir DIR]
                                                         ubah peran yang dipin; --ya: tanpa pertanyaan
  dbpanel agent unlock-master [--ya] [--dir DIR]         pada master (atau server tanpa peran yang
                                                         dikunci dengan lock-master): buka kunci master
                                                         dan hapus kunci promosi; pada server lain:
                                                         hanya hapus kunci promosi lama atau kunci
                                                         lock-master, sesudah bertanya; --ya: tanpa
                                                         pertanyaan
  dbpanel agent approve <kode> [--dir DIR]               setujui bangun ulang server yang dikarantina;
                                                         kode dari form "Bangun ulang sebagai replika"
  dbpanel agent approve batal [--dir DIR]                hapus persetujuan dan permintaan bangun ulang
```

**`set-role` bertanya dulu bila perubahannya bisa menghentikan master atau
membuka server yang mungkin masih mereplikasi.** Perintah menampilkan satu
baris keadaan, satu kalimat akibat, lalu "Ketik ya untuk melanjutkan, atau
apa saja untuk membatalkan:". Ketik `ya` lalu Enter untuk melanjutkan.
Jawaban lain, atau input kosong, membatalkan: perintah menulis
"Dibatalkan; peran tidak diubah." dan keluar dengan kode 1.

Baris keadaannya: "Server ini: <nama host>. Peran sekarang: <peran>. Peran
baru: <peran>." Nama host diambil dari server itu sendiri (sama dengan
perintah `hostname`); bacalah dulu untuk memastikan Anda di server yang
benar. Kalimat akibatnya menurut perubahan:

- ke `quarantined` (dari `master` atau `unassigned`): "Setelah perintah ini: dalam
  beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan
  memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga
  sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server
  lain menjadi master. Untuk membatalkan: sudo dbpanel agent set-role
  master, lalu sudo dbpanel agent unlock-master." Sesudah `ya`, perintah
  menulis "Peran diperbarui. Dalam beberapa detik agent membuat MySQL
  server ini baca-saja dan memasang kunci start."
- dari `replica` ke `quarantined`: "Setelah perintah ini: dalam beberapa
  detik agent membuat MySQL server ini baca-saja (read-only) dan memasang
  kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah
  MySQL di-restart. Peran karantina biasanya hanya untuk master lama. Untuk
  membatalkan: sudo dbpanel agent set-role replica." Sesudah `ya`,
  perintah menulis kalimat "Peran diperbarui. …" yang sama.
- dari `master` ke `replica`: "Setelah perintah ini: server ini tidak lagi
  dijaga sebagai master. Panel boleh membuang datanya dan menyalin ulang
  dari server lain tanpa persetujuan di server ini."
- dari `master` ke `unassigned`: "Setelah perintah ini: server ini tanpa
  peran. Panel boleh menyiapkannya ulang, termasuk membuang semua datanya,
  tanpa persetujuan di server ini."
- dari `replica` ke `master`: "Setelah perintah ini: server ini dipin
  sebagai master dan panel boleh membukanya untuk ditulis. Perintah ini
  tidak menghentikan replikasi: bila server ini masih mengikuti master
  lain, Anda akan punya dua server yang bisa ditulis."
- dari `unassigned` ke `master`: kalimat yang sama, bila MySQL server itu
  punya kanal replikasi, menyimpan `read_only` dan `super_read_only`
  keduanya ON, atau menjawab dengan galat (misalnya akun yang disimpan
  agent ditolak masuk, atau root lewat socket ditolak masuk di server yang
  agent-nya belum menyimpan akun). Bila MySQL mati, tidak menjawab dalam 5
  detik, atau belum terpasang di server itu, perintah tidak bertanya:
  itu hanya berlaku untuk agent yang sudah dipasangkan, dengan berkas
  `agent.yaml` dan kunci kredensial yang baik. Bila MySQL server itu tidak
  bisa diperiksa sama sekali (agent belum dipasangkan, berkas `agent.yaml`
  rusak, atau kunci kredensial agent hilang padahal akun tersimpan masih
  ada), perintah tidak sampai ke MySQL (juga bila MySQL belum terpasang) dan
  menulis lebih dulu satu baris: "MySQL server ini tidak bisa diperiksa
  (<sebab>), jadi tidak diketahui apakah ia masih mengikuti master lain."
  Untuk agent yang belum dipasangkan <sebab> adalah "agent belum
  dipasangkan". Baris itu disusul
  baris keadaan, kalimat akibat di atas, dan pertanyaannya. Baca
  <sebab>nya. Bila server ini memang baru dan tidak mengikuti master
  lain, ketik `ya`; bila ragu, jawab apa saja untuk membatalkan, perbaiki
  sebabnya (misalnya pasangkan agent dulu), lalu jalankan lagi. `--ya`
  melewati baris dan pertanyaannya. Jadi server baru yang akan dijadikan
  master pun bisa bertanya; bacalah kalimatnya dan ketik `ya` bila memang
  benar.

Perubahan lain (misalnya `unassigned` ke `replica`, atau peran yang sama)
tidak bertanya.

Di server yang dipin `quarantined`, `set-role master`, `replica` dan
`unassigned` bertanya dengan layar lain: perintah menampilkan sumber yang
diikutinya dan apa yang dilepas (kunci start, penjagaan master lama), lalu
pertanyaan yang sama. Bila berkas pin tidak bisa dibaca, server itu mungkin
dikarantina, jadi perintah juga bertanya: baris pertamanya "Pin server ini
tidak bisa dibaca (<sebab>); server ini mungkin dikarantina
(quarantined)." Untuk `set-role quarantined` baris itu disusul kalimat
akibat yang sedikit lain, karena peran server ini sebelumnya tidak
diketahui: "Setelah perintah ini: dalam beberapa detik agent membuat MySQL
server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak
bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya
di master lama, sesudah server lain menjadi master. Untuk membatalkan:
kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent
set-role <peran>; jadikan master hanya bila server ini tidak mengikuti
master lain." Sesudah `ya`, perintah menulis kalimat "Peran diperbarui. …"
yang sama.

**`--ya` melewati pertanyaan di atas, dan pertanyaan itu menjaga agar dua
server tidak sama-sama menjadi master.** Tambahkan `--ya` hanya bila seorang
manusia sudah memeriksa apa yang ditanyakan (misalnya server lain memang
sudah berhenti menjadi master), jangan hanya supaya skrip tidak berhenti.
Tanpa `--ya`, input kosong atau jawaban selain `ya` membatalkan perintah
dan tidak ada yang diubah.

```sh
sudo dbpanel agent set-role unassigned --ya
```

Bila peran berubah selagi pertanyaan ditampilkan, perintah berhenti dengan
"Peran server ini berubah selama Anda membaca; jalankan perintah ini
lagi.".

Setiap `set-role` lebih dulu menghapus permintaan dan persetujuan bangun
ulang (`/etc/dbpanel/rebuild-request` dan `/etc/dbpanel/rebuild-approval`).
`set-role master` juga menghapus pin sumber (`/etc/dbpanel/source` dan
`/etc/dbpanel/source-addr`): master tidak mengikuti server lain.

`set-role` dari `quarantined` ke peran lain (juga dari pin yang tidak
terbaca, yang mungkin menyembunyikan karantina), dan setiap `set-role master`
(dari `replica`, `unassigned` atau `master` juga), lebih dulu mengganti tanda
kunci promote di MySQL dengan `dbp-nobody`, sehingga server itu sesudahnya
selalu bertanda `dbp-nobody` atau tidak punya login pemeriksaan; tanda yang
tidak ada ikut diganti. Bila langkah itu gagal, perannya tetap berubah dan
agent yang sudah dipasangkan mengulangnya sendiri; bila agent belum
dipasangkan tidak ada yang mengulang, dan bila catatan pemeriksaannya tidak
bisa ditulis perannya tidak diubah: lihat "Perintah root yang menyentuh tanda
kunci promote" di bagian "Promote".
Kunci promote yang masih berdiri (atau berkas kuncinya tidak terbaca) di
server yang dipin `replica`, `unassigned` atau `master` membuat `set-role
master` membiarkan tandanya: tanda itu milik kunci, yang ikut kembali bersama
pin master dan dijaga lagi.

`set-role master` juga menghapus catatan promote dan catatan tahan server itu,
juga bila servernya sudah dipin `master`.
Bila penghapusan itu gagal sesudah peran ditulis, perintah menulis "Peran
server ini sudah master, tetapi menghapus catatan promote dan catatan tahan
belum selesai: <sebab>" dan, bila sebabnya tidak menyebut langkah perbaikannya
sendiri, menambah: "Setelah penyebabnya diperbaiki, jalankan lagi: sudo
dbpanel agent set-role master". Menjalankannya lagi mengulang penghapusan itu.

`set-role master` berjalan dalam dua langkah, atau tiga bila server itu
sedang dikarantina (langkah tanda kunci promote di atas didahulukan). Langkah
pertama melepas kunci start (start lock) master lama (lihat "Master lama" di
"Promote"). Langkah kedua baru mengubah peran. Untuk langkah pertama perintah hanya mencari
mysqld dan berkas konfigurasinya; ia tidak memakai kunci rahasia agent
(`secrets.key`) atau akun MySQL yang disimpan agent (`mysql.cred`). Hasil
langkah pertama salah satu dari tiga ini, dan ketiganya lanjut mengubah
peran:

- "Kunci start dilepas: baris init_file dan berkas kuncinya dihapus dari
  konfigurasi MySQL."
- "Kunci start tidak ditemukan; tidak ada yang dilepas."
- "MySQL tidak ditemukan di server ini; tidak ada kunci start yang perlu
  dilepas."

Bila mysqld ada tetapi konfigurasinya tidak bisa dibaca, perintah berhenti
dan peran tidak diubah: "kunci start tidak bisa diperiksa (<sebab>); peran
tidak diubah. Bila agent tidak bisa dijalankan, lepas dengan tangan: lihat
README, bagian "Melepas kunci start dengan tangan"." Bila kunci ada tetapi
gagal dilepas, perintah juga berhenti: "kunci start tidak bisa dilepas
(<sebab>); peran tidak diubah". Bila barisnya sudah terhapus tetapi
berkasnya belum, perintah berhenti dengan "Baris init_file sudah dihapus
dari konfigurasi MySQL, tetapi berkas kunci start tidak bisa dihapus
(<sebab>); peran tidak diubah. Jalankan perintah ini lagi."; jalankan
`set-role master` sekali lagi. Bila kunci sudah dilepas tetapi peran gagal
ditulis, perintah menulis "Kunci start sudah dilepas, tetapi peran belum
diubah. Jalankan perintah ini lagi; sampai itu MySQL tidak dipaksa
baca-saja (read-only) saat menyala." Artinya server itu masih dipin
`quarantined`, tetapi MySQL-nya bisa menyala tanpa kunci start. Agent yang
berjalan menulis kunci itu lagi selama perannya `quarantined`. Jalankan
`set-role master` sekali lagi.

`set-role replica` atau `unassigned` tidak melepas kunci start: agent yang
berjalan melepasnya sendiri setelah MySQL hidup dan `read_only` serta
`super_read_only` tersimpan ON, jadi server itu tetap menyala baca-saja.
Sejak perannya `unassigned`, agent tidak lagi memasang baca-saja:
siapa pun yang mematikannya (juga panel, lewat perintah yang membuka
baca-saja) membuat MySQL-nya bisa ditulis.
`set-role quarantined` membuat agent yang berjalan menulis kunci start
dalam 5 detik.

Kunci start baru dianggap terjamin ("Terkunci") bila direktori berkasnya dan
semua direktori induknya hanya bisa diubah root (milik root, tanpa izin tulis
grup atau lainnya). Paket MySQL di Ubuntu sudah begitu (`/etc/mysql/...`,
`root:root`, 0755). Bila tidak, peringatan kunci start di panel memuat sebab
dari agent berikut; sesudah perintahnya dijalankan, agent memeriksa lagi
sendiri:

- "kunci start tidak terjamin, direktorinya bisa diubah selain root. Di server ini: sudo chown -h root:root '`<direktori>`'; sudo chmod go-w '`<direktori>`' (bila dikarantina, agent tetap menjaganya)"
- Bila namanya terlalu panjang: "kunci start tidak terjamin, direktorinya bisa diubah selain root. Jalankan sudo chown -h root:root dan sudo chmod go-w (bila dikarantina, agent tetap menjaganya) pada: `<direktori>`"
- "kunci start tidak terjamin: pemilik dan izin `<direktori>` tidak bisa diperiksa (`<sebab>`)"

Master bisa dikunci dan dibuka langsung di servernya:

```sh
sudo dbpanel agent lock-master     # SET PERSIST super_read_only=ON lalu read_only=ON, + kunci promosi
sudo dbpanel agent unlock-master   # SET PERSIST super_read_only=OFF lalu read_only=OFF, hapus kunci promosi
```

`lock-master` membuat MySQL read-only, juga sesudah restart, dan menulis
`/etc/dbpanel/promote-lock` tanpa kandidat promosi (`"candidate":"cli"`);
selama berkas itu ada, master yang dipin menolak dibuka kuncinya dari panel,
dan tidak ada proses otomatis yang membukanya. `lock-master` menolak bila
kunci sudah ada. Kalimat berhasilnya menyebut apa yang dilakukan
`unlock-master` di server itu: di server yang dipin `master` atau
`unassigned`, "master dikunci (super_read_only, juga setelah restart); buka
dengan: sudo dbpanel agent unlock-master"; di server yang dipin `replica` atau
`quarantined`, "server ini dikunci (super_read_only, juga setelah restart);
hapus kunci ini dengan: sudo dbpanel agent unlock-master (di server ini
perintah itu hanya menghapus berkas kunci; MySQL tidak dibuka)"; bila pin
peran tidak bisa dibaca, "server ini dikunci (super_read_only, juga setelah
restart), tetapi pin peran server ini tidak bisa dibaca (<sebab>);
unlock-master menolak membuka atau menghapus kunci ini sampai pin itu bisa
dibaca lagi". `unlock-master` aman diulang dan hanya membuka MySQL di server
yang dipin `master` (atau server `unassigned` yang dikunci dengan
`lock-master`): replika dan server `quarantined` tidak pernah dibuat bisa
ditulis olehnya. `unlock-master` menyimpan `super_read_only` dan
`read_only` keduanya OFF dengan `SET PERSIST` (juga `read_only` yang
disimpan karantina), jadi MySQL tetap bisa ditulis sesudah restart; selesai,
perintah menulis "MySQL server ini bisa ditulis lagi, dan tetap begitu
sesudah MySQL di-restart." `unlock-master` dari agent 0.2.0 atau lebih lama
hanya menghapus `super_read_only` yang tersimpan; `read_only` yang tersimpan
tetap menyala lagi saat MySQL restart (lihat "Memakai lagi server yang
dihapus saat masih dikarantina").

**Disk yang gagal menyimpan.** Bila berkas kunci baru tidak bisa dipastikan
tersimpan ke disk, berkas itu dihapus lagi dan master tidak dikunci. Bila
penghapusannya juga gagal, kuncinya tetap berlaku: "kunci promosi berlaku,
tetapi belum tentu tersimpan ke disk dan berkasnya tidak bisa dihapus lagi
(<sebab>): selama berkas itu ada agent menjaga master ini terkunci, dan kunci
itu bisa hilang bila listrik padam. Periksa disk server ini; untuk membuka
jalankan: sudo dbpanel agent unlock-master". Bila `unlock-master` sudah
menghapus berkas kunci tetapi penghapusannya belum tersimpan, ia tetap
menyelesaikan langkah sisanya, lalu menulis "Berkas kunci promosi sudah
dihapus, tetapi penghapusan itu belum tentu tersimpan ke disk (<sebab>): bila
listrik padam, berkas itu bisa muncul lagi dan mengunci server ini lagi.
Periksa disk server ini; bila itu terjadi, jalankan lagi: sudo dbpanel agent
unlock-master". Di akhir promote, bila pin master atau penghapusan kunci atau
pin lama belum tersimpan, pekerjaannya gagal dengan "server ini sudah master dan
bisa ditulis, tetapi penulisan pin baru atau penghapusan kunci atau pin lama
belum tentu tersimpan ke disk. Periksa disk server ini. Bila listrik padam,
kunci atau pin lama bisa muncul lagi dan server ini bisa menjadi baca-saja.
Bila tombol "Ulangi dari tahap ini" ada, tekan untuk menyelesaikan promote. Bila
kunci atau pin lama muncul lagi, ikuti petunjuk di halaman server ini di panel.
Sebab: <sebab>".

Di bawah kunci promote sebuah kandidat (bukan kunci `lock-master`),
`unlock-master` bertanya dulu: "Server ini dikunci untuk promote kandidat
<host:port> (tenggat <waktu>). Perintah ini membuka kunci tanpa memeriksa
kandidat itu atau replika lain; bila salah satunya sudah menjadi master,
Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan,
atau apa saja untuk membatalkan:". Jawaban selain `ya` menulis
"Dibatalkan; kunci tidak dibuka." Bila kunci berubah selagi pertanyaan
ditampilkan, perintah berhenti dengan "Kunci promosi di server ini berubah
selama Anda membaca; jalankan perintah ini lagi." Bila kunci itu mencatat
replika, sebelum pertanyaan itu ditulis: "Replika yang tercatat di kunci ini
dan tidak diperiksa perintah ini: <host:port, ...>. Pastikan dulu tidak satu
pun dari mereka sudah menjadi master." Paling banyak lima disebut, sisanya
dihitung ("dan <jumlah> lainnya"); yang tidak menjawab saat master dikunci
ditandai "(tidak menjawab saat master dikunci)". **`--ya` melewati
pertanyaan itu, pertanyaan "tanda dipegang sambungan lain" di bawah, dan
pertanyaan kunci yang tidak terbaca; ketiganya menjaga agar dua server tidak
sama-sama menerima tulisan.** Jangan menambahkan `--ya` supaya skrip
`unlock-master` tidak berhenti di bawah kunci promote; biarkan skrip itu
berhenti dan selesaikan dengan tangan. Pakai `--ya` hanya bila seorang manusia
sudah memeriksa apa yang ditanyakan. Dengan
`--ya` perintah tidak bertanya, tetapi menulis apa yang dilewatinya
("Perhatian: kunci promosi untuk kandidat … dibuka tanpa memeriksa kandidat
itu …"). Bila berkas kunci promosi tidak bisa dibaca, `unlock-master` juga
bertanya dulu, karena kunci itu mungkin milik promote yang masih berjalan:
"Kunci promosi di server ini tidak bisa dibaca (<sebab>); kunci itu mungkin
dipasang untuk promote ke server lain. Perintah ini membuka MySQL server
ini untuk ditulis dan menghapus berkas kunci itu tanpa memeriksa kandidat
atau replika mana pun; …". Dengan `--ya` perintah menulis "Perhatian:
kunci promosi di server ini tidak bisa dibaca (<sebab>); MySQL dibuka
untuk ditulis …". Catatan promosi terakhir disimpan di
`/etc/dbpanel/promoted`. Kedua berkas ini ditulis dan dibaca seperti
berkas pin.

Sebelum membuka MySQL, `unlock-master` mengambil tanda "sedang membuka kunci"
di MySQL server itu, tanda yang juga dipakai agent untuk pembukaannya sendiri,
dan memegangnya sampai perintah selesai (juga sesudah kunci promosi dihapus). Promote ke server lain
memeriksa tanda ini sebelum membuka tulis di sana, jadi promote yang membaca
sesudah tanda itu diambil menolak. Tanda diambil tanpa menunggu, lalu peran
dan kunci dibaca lagi; bila salah satunya berubah, perintah berhenti dengan
"Peran server ini berubah selama Anda membaca; jalankan perintah ini lagi."
atau "Kunci promosi di server ini berubah selama Anda membaca; jalankan
perintah ini lagi." Bila MySQL tidak bisa dihubungi untuk mengambil tanda,
atau pembukaannya gagal, perintah berhenti dengan "gagal membuka kunci MySQL:
<sebab>" dan berkas kunci tetap; jalankan lagi sesudah sebabnya diperbaiki.
Bila tanda itu dipegang sambungan lain, perintah bertanya (sesudah
pertanyaan lain yang sudah dijawab): "Tanda "sedang membuka kunci" di MySQL
server ini dipegang sambungan lain (id <id sambungan, atau "tidak
diketahui">): agent sedang membuka kunci promote-nya sendiri atau membuka
MySQL atas perintah panel, atau sambungan lain memakai nama itu. Promote ke
server lain memeriksa tanda ini sebelum membuka tulis di sana. Bila perintah
ini membuka MySQL server ini tanpa tanda itu, promote ke server lain yang
sedang berjalan tidak melihatnya dan bisa tetap membuka tulis, sehingga dua
server menerima tulisan. Sebaiknya batalkan dan jalankan perintah ini lagi
sebentar lagi. Ketik ya untuk tetap membuka tanpa tanda itu, atau apa saja
untuk membatalkan:". Jawaban selain `ya` menulis "Dibatalkan; kunci tidak
dibuka." Dengan `--ya` perintah tidak bertanya, membuka MySQL tanpa tanda itu,
lalu menulis "Perhatian: tanda "sedang membuka kunci" di MySQL server ini
dipegang sambungan lain (id <id sambungan, atau "tidak diketahui">); MySQL
dibuka tanpa tanda itu. Promote ke server lain yang sedang berjalan tidak
melihat pembukaan ini; bila server lain itu juga membuka tulis, kini ada dua
server yang bisa ditulis." Tanda ini mempersempit jendela dua master, tetapi
tidak menutupnya: promote ke server lain yang pembacaan terakhirnya selesai
sebelum tanda diambil masih bisa membuka tulis di sana. Karena itu
pastikan dulu tidak ada promote ke server lain yang berjalan sebelum
`unlock-master` dijalankan di master lama.

Sesudah `unlock-master` menghapus kunci pada master, agent membaca lagi
kedua bendera. Bila MySQL ternyata terkunci lagi sementara itu, perintah
berhenti dengan "Kunci promosi sudah dihapus, tetapi MySQL server ini
terkunci lagi sementara itu (read_only=<ON atau OFF>,
super_read_only=<ON atau OFF>); jalankan lagi: sudo dbpanel agent
unlock-master"; bila bendera itu tidak bisa dibaca: "Kunci promosi sudah
dihapus, tetapi MySQL server ini tidak bisa dibaca untuk memastikan ia bisa
ditulis (<sebab>); jalankan lagi: sudo dbpanel agent unlock-master". Dalam
kedua keadaan jalankan perintah itu sekali lagi. `set-role` tidak pernah
menghapus kunci promote: kunci kandidat yang tersisa dari saat server itu
master ikut kembali, dan dijaga lagi, bila server itu dipin `master` lagi.
Pada server yang dipin `replica`, `quarantined` atau `unassigned` yang masih
menyimpan kunci seperti itu, `unlock-master` tidak membuka MySQL dan tidak
mengubahnya: ia hanya menghapus berkas kunci itu, sesudah bertanya: "Server
ini dipin sebagai <peran> dan masih menyimpan kunci promote untuk kandidat
<host:port> (tenggat <waktu>) dari saat ia menjadi master. Perintah ini
hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak
diubah. Sesudah kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan
kandidat itu bila kelak dipin master lagi; bila kandidat itu sudah menjadi
master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk
melanjutkan, atau apa saja untuk membatalkan:". Sesudah `ya` perintah
menulis "Kunci promote lama dihapus. MySQL server ini tidak diubah." Dengan
`--ya` perintah tidak bertanya dan menulis "Perhatian: kunci promote untuk
kandidat <host:port> (tenggat <waktu>) dihapus dari server yang dipin <peran>
tanpa memeriksa kandidat itu; MySQL server ini tidak diubah." Bila berkas
kunci tidak bisa dihapus: "Kunci promote lama gagal dihapus (<sebab>); MySQL
server ini tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master".
Kunci lama itu juga menahan pemasangan plugin clone pada server yang dipin
bukan master: agent menolak perintah konfigurasinya dengan "server ini dipin
sebagai <peran> dan masih menyimpan kunci promote dari saat ia menjadi
master; plugin clone tidak dipasang selama itu supaya server tetap tidak
bisa ditulis. Hapus kunci lama itu di server ini dengan sudo dbpanel agent
unlock-master (di server yang bukan master perintah itu bertanya dulu, hanya
menghapus kunci, dan tidak membuka MySQL), lalu ulangi". Jadi untuk membangun
ulang lewat salinan klon server yang perannya diubah dengan tangan selagi
kunci promote masih berdiri, ada satu langkah root lagi: `unlock-master`
di server itu, lalu ulangi pekerjaannya.

Kunci `lock-master` di server yang dipin `replica` atau `quarantined`
diperlakukan sama: `unlock-master` tidak membuka MySQL dan tidak mengubahnya,
hanya menghapus berkas kunci itu, sesudah bertanya: "Server ini dipin
sebagai <peran> dan dikunci dengan lock-master. Perintah ini hanya menghapus
berkas kunci itu; MySQL server ini tidak dibuka dan tidak diubah, jadi tetap
baca-saja (read-only) bila sekarang begitu. Sesudah kunci ini dihapus, kunci
itu tidak lagi menahan server ini baca-saja bila kelak ia menjadi master
(lewat promote atau sudo dbpanel agent set-role master). Ketik ya untuk
melanjutkan, atau apa saja untuk membatalkan:". Sesudah `ya` perintah menulis
"Kunci lock-master dihapus. MySQL server ini tidak diubah." Dengan `--ya`
perintah tidak bertanya dan menulis "Perhatian: kunci lock-master dihapus dari
server yang dipin <peran> tanpa bertanya; kunci itu tidak lagi menahan server
ini baca-saja (read-only) bila kelak ia menjadi master. MySQL server ini tidak
diubah." Jawaban selain `ya` menulis "Dibatalkan; kunci tidak dibuka."; peran
yang berubah selagi pertanyaan ditampilkan, atau kunci yang berubah,
berhenti dengan kalimat yang sama seperti di atas. Bila berkas kunci tidak
bisa dihapus: "Kunci lock-master gagal dihapus (<sebab>); MySQL server ini
tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master". Di server
yang dipin `replica`, `quarantined` atau `unassigned` yang tidak menyimpan
kunci apa pun, `unlock-master` menulis "server ini dipin sebagai <peran> dan
tidak menyimpan kunci promosi; unlock-master tidak mengubah apa pun di sini"
dan berhenti dengan kode 1. Bila pin peran tidak bisa dibaca, `unlock-master`
menolak lebih dulu dengan "pin peran tidak bisa dibaca (<sebab>);
unlock-master hanya untuk master" (atau, bila pinnya terbaca tetapi berkas
kunci promosi tidak, "server ini dipin sebagai <peran> dan kunci promosi
tidak bisa dibaca (<sebab>); unlock-master hanya untuk master"). Baca
sebab di dalam kurung dan perbaiki berkas itu lebih dulu (jangan
menghapusnya); bila tidak bisa dipulihkan, hubungi administrator MySQL
sebelum server ini dipakai.

Kunci `lock-master` yang masih berdiri juga menahan pemasangan plugin clone,
seperti kunci kandidat di atas. Penolakannya menyebut jalan keluar menurut
peran server: di server yang dipin `master` atau `unassigned`,
"server ini dikunci dengan lock-master; plugin clone tidak dipasang selama
itu supaya server tetap tidak bisa ditulis. Jalankan lagi sesudah kuncinya
dibuka di server ini: sudo dbpanel agent unlock-master"; di server yang dipin
`replica` atau `quarantined`, "server ini dikunci dengan lock-master; plugin
clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Hapus
kunci itu di server ini dengan sudo dbpanel agent unlock-master (di server
yang dipin replika atau dikarantina perintah itu bertanya dulu, hanya
menghapus berkas kunci, dan tidak membuka MySQL), lalu ulangi"; bila pin
peran tidak bisa dibaca, "server ini dikunci dengan lock-master, tetapi pin
peran server ini tidak bisa dibaca (<sebab>); plugin clone tidak dipasang
selama itu supaya server tetap tidak bisa ditulis. sudo dbpanel agent
unlock-master menolak kunci ini sampai pin itu bisa dibaca lagi. Perbaiki
dulu berkas pin itu (untuk isi yang tidak valid, keterangan di dalam kurung
menyebut perintahnya), lalu jalankan sudo dbpanel agent unlock-master di
server ini, dan ulangi".

Panel mengunci master untuk promosi dengan `mysql.lockForPromote`: hanya
pada server yang dipin `master`, hanya bila kandidat saat ini membaca binlog
master (alamat IP kandidat sama dengan host thread `Binlog Dump`), dan
hanya bila belum ada kunci. Kandidat yang tersambung ke master lewat NAT
atau proxy (alamat thread `Binlog Dump` bukan alamat kandidat) tidak bisa
dipakai untuk mengunci. Kunci itu `/etc/dbpanel/promote-lock` berisi
`host:port` kandidat dan tenggat (60 sampai 3600 detik), ditulis lebih
dulu, lalu `SET PERSIST super_read_only=ON` dan `SET PERSIST read_only=ON`
(bila MySQL menolak yang pertama, berkas kunci dihapus lagi). Sebelum menulis kunci, agent harus bisa membaca
kandidat dengan login pemeriksaan yang dikirim panel (bila tidak, master tidak
dikunci dan promote gagal di awal), lalu membaca semua replika yang pernah
tersambung ke master ini (host dari berkas replika di bawah, pada port
kandidat dan setiap port di daftar port replika; paralel, 5 detik per bacaan) dan
menyimpan yang terbaca bersama kunci. Pembacaan itu dibatasi: paling banyak
64 pasangan host × port, selesai dalam 60 detik (jauh di bawah batas tunggu
panel); lebih dari itu, atau daftar port replika yang ditandai penuh (lihat di
bawah), kunci ditolak dengan pesan yang menyebut berkas daftar dan perintah
untuk merapikannya. Replika yang tidak menjawab sama sekali saat
itu (misalnya server yang lama mati) dilewati saat master dikunci, tetapi dicatat
bersama kunci dan dibaca sekali lagi sebelum master dibuka (lihat di bawah).
Server yang bukan MySQL atau memutus sambungan sebelum menyapa, dan nama yang
alamatnya tidak ditemukan, juga dihitung tidak menjawab.
Replika yang menjawab di port MySQL tetapi menolak dibaca (sandi atau TLS
`dbpanel_cek` ditolak) tidak dilewati: kunci ditolak sebelum apa pun
dikunci, master tetap bisa ditulis, dan teksnya menyebut replikanya dan jalan
keluarnya, yaitu memperbaiki login `dbpanel_cek` ke sana atau, bila server
itu tidak lagi dipakai, `sudo dbpanel agent forget-replica <host>`; bila
replika itu masih membaca binary log master, jalan keluarnya lebih panjang
(lihat "Memperbaiki baris merah", "Replika menjawab di port MySQL tetapi
menolak dibaca"). Akun
replikasi kini juga dibuat dan diperiksa di replika sebagian, jadi replika
sebagian ikut terbaca. Selama berkas kunci ada di master, agent
memasang lagi `super_read_only` dan `read_only` (keduanya tersimpan ON) tiap
5 detik bila mati (misalnya sesudah MySQL restart). Pada tenggat agent membaca kandidat
dengan login pemeriksaan yang dikirim panel (hanya disimpan di memori): bila
kandidat bisa ditulis dan `gtid_executed`-nya memuat UUID server ini,
master mengkarantina dirinya (`quarantined`, sumber = kandidat); bila
kandidat masih read-only, agent menunggu 60 detik dan membaca lagi; bila masih
read-only, agent membaca lagi setiap replika yang tersimpan bersama kunci
(dengan akun yang sama): bila salah satunya bisa ditulis dan
`gtid_executed`-nya memuat UUID server ini (replika lain yang dipromosikan
darurat selama kunci berdiri), master mengkarantina dirinya di bawah
replika itu. Bila salah satunya **tidak bisa dibaca**, kunci
**dipertahankan**: master tetap baca-saja, agent membaca lagi tiap menit,
dan panel membuka peringatan Kritis **Kunci promote master dipertahankan**
yang menyebut replika itu. Kunci terbuka sendiri begitu semua replika itu
terbaca dan baca-saja, dan tidak ada server yang tidak menjawab saat kunci
dipasang yang masih menahan kunci (server seperti itu menahan kunci bila sekarang
bisa ditulis, punya transaksi yang tidak ada di master, menolak login
pemeriksaan, memakai sertifikat yang tidak dikenal, atau tidak bisa
diperiksa); replika yang bisa ditulis tetapi tanpa transaksi server
ini tidak menahan kunci hanya bila master ini sudah memuat transaksi sendiri
(`gtid_executed`-nya memuat UUID server ini). Master yang belum memuat
transaksi sendiri tidak bisa memastikan replika yang bisa ditulis itu bukan
master baru, jadi kunci dipertahankan dan agent menulis (diganti nama replika
itu dan hostnya): "replika <host:port> terbaca bisa ditulis, dan master ini
belum memuat transaksi sendiri, jadi tidak bisa dipastikan replika itu bukan
master baru; kunci dipertahankan. Bila replika itu menjadi master lewat promote
darurat, biarkan master ini terkunci dan karantina di server ini dengan: sudo
dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu ("Kunci
kembali" di halaman replikanya bila terdaftar di panel), atau, bila server itu
sudah tidak dipakai, hapus dari daftar di server ini dengan: sudo dbpanel agent
forget-replica <host>; sesudah itu master ini membuka kuncinya sendiri pada
pemeriksaan berikutnya (tiap menit)". Tombol "Buka kunci promote" menolak
dengan kalimat yang sama, "kunci tidak dibuka" sebagai ganti "kunci
dipertahankan" dan penutup: "; sesudah itu tekan "Buka kunci promote" lagi".
Bila replika itu memang sudah tidak dipakai,
jalankan `forget-replica` (di bawah) di server master; untuk membuka kunci
saat itu juga, `unlock-master` (pastikan dulu replika itu tidak sedang
menjadi master di sisi jaringan lain; perintah itu bertanya dulu, lihat di
atas). Jadi master bisa tertahan baca-saja
selama replika yang terbaca saat kunci dipasang tidak terbaca, atau selama server
yang tidak menjawab saat kunci dipasang masih menahan kunci: aplikasi
tidak bisa menulis sampai itu selesai (pilihan ini menukar ketersediaan
dengan menutup jalan dua master). Selain itu (kandidat tidak terjangkau, atau
agent dimulai ulang sehingga akunnya hilang) kunci tetap dan dicoba lagi
tiap menit, sampai `unlock-master`. Kunci yang dipertahankan dilaporkan ke
panel saat pertama kali, langsung lagi setiap kali daftar replika yang tidak
terbaca berubah, dan selain itu paling sering sejam sekali; laporan yang
tidak sampai ke panel dicoba lagi tiap menit. Peringatan **Kunci promote
master dipertahankan** tertutup sendiri bila agent membuka kuncinya ("agent
membuka kunci promote"). Bila laporan terbaru agent tetap menyatakan kunci
dipertahankan tetapi tidak lagi menyebut replika yang tidak terbaca, peringatan
itu ditutup dengan alasan "laporan terbaru agent tidak menyebut replika yang
tidak terbaca", dan pemberitahuan **Batas waktu kunci promote** (master tetap
terkunci; jalan keluarnya "Buka kunci promote" bila perintah promote-nya belum dikirim ke
kandidat, dan bila sudah dikirim tindakan yang tersedia di pekerjaannya,
lihat "Buka kunci promote") menggantikannya
(pemberitahuan itu tertutup sendiri sesudah 24 jam, sedangkan master tetap
terkunci selama kuncinya berdiri); laporan berikutnya yang menyebut replika yang tidak terbaca membuka
peringatan itu lagi. `mysql.unlockPromote`
membatalkan kunci sebelum tenggat hanya bila kandidat terbaca masih
read-only dan setiap replika yang tersimpan bersama kunci terbaca: replika
yang tidak terbaca menahan kunci, dan replika yang sudah menjadi master
yang bisa ditulis dengan transaksi server ini membuat master mengkarantina
dirinya, seperti penjaga. Kunci `lock-master` tidak
pernah disentuh keduanya. Bila pemeriksaan agent jatuh tepat di antara
langkah `unlock-master` (MySQL dibuka, lalu berkas kunci dihapus), MySQL
bisa terkunci lagi; jalankan `unlock-master` sekali lagi.

Pemberitahuan **Batas waktu kunci promote** menyebut sebab dari agent:
"Batas waktu kunci promote di master habis, tetapi master tetap dikunci karena
sebab yang terakhir dilaporkan agent di bawah ini (kandidat promote:
<host:port>); aplikasi belum bisa menulis. Pesan dari agent (laporan terakhir,
diterima panel <tanggal jam>; keadaannya bisa sudah berubah): <sebab>." Agent
tidak selalu segera, atau sama sekali, mengirim sebab yang berubah, jadi sebab
itu bisa sudah lewat. Bila sebabnya tidak
sampai ke panel: "... tetap dikunci karena kandidat <host:port> atau replika
lain belum bisa dipastikan; aplikasi belum bisa menulis." Penjaga juga
menahan kunci karena replika lain di daftarnya, jadi periksa server yang
disebut pesan itu, bukan hanya kandidat.

Kandidat membuka tulis pertama kali hanya sesudah membaca kunci sewa master
lama bebas; master lama hanya membuka dirinya sendiri lewat sesi yang
memegang sewa itu tanpa putus, jadi sesudah sewa bebas ia tidak pernah membuka
dirinya sendiri lagi.

Agent juga mencatat replika yang membaca binlog server ini tiap 5 detik
(loop penjaga, lihat "Kecepatan" di "Pemantauan") di
`/var/lib/dbpanel/replicas-seen`: satu baris per
host, `<host> <waktu RFC3339>`, dengan waktu terbaru; host yang tidak
terlihat lebih dari setahun dibuang. Host diambil dari kolom `HOST` daftar
proses MySQL tanpa port, jadi berupa nama bila `skip_name_resolve` mati.
Port replika (dari `SHOW REPLICAS`) dimasukkan dengan cara yang sama ke daftar port replika di
`/var/lib/dbpanel/replica-ports-seen`, paling banyak 8 port (port dipilih
replika sendiri lewat `report_port`): port berikutnya tidak masuk daftar, berkas
ditandai penuh (baris `penuh <waktu>`), agent menulis peringatan di log, dan
promote terencana ditolak sampai root merapikannya dengan `forget-replica-port`
(di bawah). Berkas daftar replika tidak pernah ditulis lebih besar dari yang
dibaca agent (1 MiB): host tertua dibuang lebih dulu dan dicatat di log.
`mysql.lockForPromote` mencatat
kandidat begitu melihat thread `Binlog Dump`-nya, dan panel meminta master
mencatat replikanya (`mysql.recordReplicas`, tanpa data: agent hanya
melihat koneksinya sendiri dan tidak pernah menerima host replika dari
panel) setelah replika terverifikasi tersambung di akhir **Buat replika**,
**Resync ulang**, **Tambah database**, dan pengarahan ulang. Yang belum
tertutup: master yang mati kurang dari 5 detik setelah replika pertama
tersambung di luar alur panel tidak mencatat replika itu, jadi promote
darurat ke replika itu tidak bisa mengkarantina master lama (agent master
lama menolak karantina di bawah host yang tidak pernah tercatat).

Replika yang sudah tidak dipakai dihapus dari daftar replika itu, dan dari kunci
promosi yang sedang berdiri, di server master:

```sh
sudo dbpanel agent forget-replica 10.0.0.7        # semua port host itu; nama dibandingkan tanpa beda huruf besar-kecil
sudo dbpanel agent forget-replica 10.0.0.7:3306   # sama; port dari peringatan diabaikan
sudo dbpanel agent forget-replica 10.0.0.7 --ya   # tanpa pertanyaan bila replikanya masih tersambung
sudo dbpanel agent forget-replica-port 3307       # hapus satu port dari daftar port replika
sudo dbpanel agent forget-replica-port semua      # hapus port yang terbukti tidak dipakai, dan tanda penuhnya
```

Bila host itu **masih tersambung** ke server ini dan membaca binary log-nya
saat perintah dijalankan, `forget-replica` bertanya dulu. Jawaban selain `ya`
membatalkan dan tidak mengubah apa pun; `--ya` melewati pertanyaan itu. Teksnya:

- Pertanyaan: "`<host>` masih tersambung ke server ini dan membaca binary log-nya sekarang. Bila dilupakan, penjaga kunci promosi tidak lagi menunggunya, dan selama tersambung agent bisa mencatatnya lagi. Bila replikasinya baru saja dihentikan, sambungannya bisa masih terlihat sebentar: batalkan, tunggu satu menit, lalu jalankan perintah ini lagi. Bila replika itu masih mereplikasi padahal tidak dipakai lagi, batalkan, hentikan dulu replikasinya (Lepas replika di panel, atau sebagai root MySQL di replika itu: STOP REPLICA; RESET REPLICA ALL;), tunggu satu menit, lalu jalankan perintah ini lagi. Ketik ya untuk tetap melupakannya, atau apa saja untuk membatalkan:"
- Dibatalkan: "Dibatalkan; daftar replika dan kunci promosi tidak diubah."
- Dengan `--ya`: "Perhatian: `<host>` masih tersambung ke server ini dan membaca binary log-nya; tetap dilupakan karena --ya. Selama tersambung, agent bisa mencatatnya lagi di daftar replika."

Bila ada yang sedang membaca binary log server ini, tidak cocok dengan
`<host>`, dan pencarian nama (DNS) gagal, perintah tidak menganggap `<host>`
sudah tidak tersambung. Ia bertanya seperti di atas, dengan teks: "Tidak bisa
dipastikan apakah `<host>` masih tersambung ke server ini: pencarian nama (DNS)
gagal (`<sebab>`), sedangkan binary log server ini sedang dibaca dari
`<alamat>`. Bila salah satunya `<host>` dan ia dilupakan, penjaga kunci
promosi tidak lagi menunggunya. Pastikan `<host>` tidak menerima tulisan
aplikasi. Ketik ya untuk tetap melupakannya, atau apa saja untuk membatalkan:"
Dengan `--ya`: "Perhatian: tidak bisa dipastikan apakah `<host>` masih
tersambung ke server ini (pencarian nama gagal: `<sebab>`); tetap dilupakan
karena --ya."

Bila MySQL server ini tidak bisa dibaca (misalnya master yang mati), perintah
tidak bertanya: ia mengatakannya lalu tetap diteruskan, jadi jalan keluar ini
selalu ada: "Perhatian: MySQL server ini tidak bisa dibaca (`<sebab>`), jadi tidak diperiksa apakah `<host>` masih tersambung ke server ini. Perintah tetap diteruskan. Pastikan `<host>` tidak menerima tulisan aplikasi."

Panel tidak punya padanannya. `forget-replica` tidak membuka kunci sendiri:
penjaga kunci membaca kandidat lagi pada pemeriksaan berikutnya (paling lama
semenit), lalu sekali lagi 60 detik kemudian, dan membuka master setelah
pembacaan kedua bila kandidat masih baca-saja dan replika lain yang tersimpan
bersama kunci terbaca baca-saja (atau bisa ditulis tanpa transaksi server
ini). Perintah ini menyebut yang dilewatinya: penjaga tidak lagi menunggu
host itu, jadi bila replika itu ternyata sudah menjadi master, master ini
bisa terbuka dan ada dua master.

`forget-replica-port semua` hanya menghapus port yang terbukti tidak dipakai:
agent mencoba menyambung (TCP, membaca salam MySQL, tanpa login) ke setiap port
di daftar pada setiap host di daftar replika. Port dihapus hanya bila setiap
host menolak sambungan ke port itu dan host itu menjawab sebagai MySQL di port
lain yang dicatat. Host yang menolak tanpa menjawab di port mana pun bisa saja
hanya sedang mematikan MySQL-nya, jadi portnya dipertahankan.
Port yang dijawab, atau yang tidak bisa dipastikan (host mati, tidak menjawab
atau tidak terjangkau, nama tidak bisa diterjemahkan, daftar replika kosong
atau tidak terbaca), dipertahankan. Pemeriksaan dibatasi 64 sambungan, 5 detik
per sambungan dan 30 detik seluruhnya; port yang tidak sempat diperiksa
dipertahankan. Tanda daftar port penuh selalu dihapus. Untuk setiap port
perintah mencetak salah satu dari dua baris ini:

- "port <port>: dipertahankan; <alasan>. Bila Anda tahu port itu sudah tidak
  dipakai: sudo dbpanel agent forget-replica-port <port>"
- "port <port>: dihapus; <alasan>"

Alasan yang mungkin:

- "ada yang menjawab di <alamat:port>"
- "semua <jumlah> host di daftar replika menolak sambungan ke port itu, dan masing-masing menjawab sebagai MySQL di port lain yang dicatat"
- "tidak terbukti tidak dipakai: <alamat:port> menolak sambungan, tetapi host itu tidak menjawab sebagai MySQL di port lain yang dicatat, jadi bisa saja MySQL-nya hanya sedang mati"
- "tidak ada host di daftar replika (<berkas>), jadi tidak bisa dibuktikan bahwa port itu tidak dipakai"
- "daftar replika tidak terbaca (<sebab>), jadi tidak bisa dibuktikan bahwa port itu tidak dipakai"
- "host di daftar replika terlalu banyak untuk diperiksa (paling banyak 64 alamat:port sekali jalan)"
- "nama <host> tidak bisa diterjemahkan ke alamat, atau alamatnya terlalu banyak untuk diperiksa semua"
- "tidak bisa dipastikan apakah ada yang mendengarkan di <alamat:port> (<sebab>)"
- "port itu baru saja dicatat lagi oleh agent"

Sesudahnya, sesuai keadaan, perintah menulis "tidak ada port yang dihapus";
"tanda daftar port penuh dihapus. Port yang tadinya tidak muat di daftar tidak
diperiksa perintah ini: replika di port seperti itu baru masuk daftar bila
tersambung ke master ini."; "daftar masih berisi <jumlah> port (paling banyak
8): bila replika di port lain tersambung, daftar akan ditandai penuh lagi."
diikuti urutan di bawah; dan "Port yang dihapus tidak masuk daftar lagi dengan
sendirinya selama replikanya tidak tersambung ke master ini; port replika yang masih tersambung
masuk daftar lagi dalam beberapa detik. Perhatian: port dihapus bila setiap host
menolaknya dan menjawab sebagai MySQL di port lain. Bila sebuah host menjalankan
dua MySQL dan yang di port itu sedang mati, atau firewall menolak hanya port itu,
replika itu tidak dibaca sebelum master dibuka: sambungkan lagi replika seperti
itu sebelum promosi terencana berikutnya."

Tanda penuh sengaja tidak hilang bila satu port dihapus: tanda itu berarti ada
port yang tidak sempat dicatat. `forget-replica-port <port>` saat tanda masih ada
menulis: "tanda daftar port penuh masih ada, jadi promote terencana masih
ditolak. Hapus tanda itu dengan: sudo dbpanel agent forget-replica-port semua".
Penolakan kunci promote, peringatan di halaman server dan baris **Daftar port
replika** menyebut urutan yang sama:

"Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."

**Saat replika dipensiunkan, jalankan `forget-replica` untuk host itu di
server master.** Daftar replika disimpan setahun, dan pada setiap promote
terencana agent master membaca setiap host di daftar replika pada setiap port
di daftar port replika dengan login pemeriksaan. Sandi akun itu hanya dikirim
kepada server yang menunjukkan sertifikat MySQL panel untuk alamat itu:
perangkat lain yang kemudian memakai alamat replika lama tidak menerimanya.

Sesudah **Perbaiki sambungan replikasi** karena alamat replika berubah, log
pekerjaannya menulis "Alamat lama <alamat> masih ada di daftar replika agent
master. Ini tidak mengganggu selama alamat itu tidak dipakai server MySQL lain.
Bila nanti dipakai server lain dan promote ditolak karena alamat itu, jalankan
di master: sudo dbpanel agent forget-replica <alamat>".

Agent membacanya ulang pada perintah berikutnya, tanpa restart. Bila alamat
master untuk replika diubah di halaman master, halaman itu menampilkan
perintah `set-source` untuk tiap replika. Pemasangan
agent tidak membuat berkas pin; server yang baru dipasang belum berperan
apa pun sampai salah satu alur di atas berhasil.

Agent yang dimutakhirkan dari versi lama di server yang sudah
dikonfigurasi menulis **berkas peran saja**, dan hanya dengan petunjuk
peran dari panel: master dipin bila panel mencatatnya sebagai master (sudah
"Siapkan master"), replika bila panel mencatatnya sebagai replika ("Buat
replika"); server lain tetap tanpa pin. Master yang masih punya baris
`SHOW REPLICA STATUS` tidak dipin otomatis; pin dengan `set-role master`.
Pin sumber replika seperti itu baru ditulis pada konfigurasi replikasi,
dump, atau CLONE berikutnya (misalnya **Resync ulang**). Berkas
pin harus milik root dan tidak bisa ditulis grup atau pengguna lain;
selama tidak demikian, perintah yang dijaga ditolak dengan pesan cara
memperbaikinya.

Setiap laporan pemantauan memuat pin itu. Halaman server menampilkannya di
**Detail teknis** ("Peran dipin: master", "Sumber dipin: 10.0.0.1:3306"),
juga alasan bila berkas pin tidak bisa dibaca (nama berkas tanpa
direktorinya). Master topologi yang melaporkan peran dipin selain `master`
(atau berkas pin yang tidak bisa dibaca) tiga laporan berturut-turut
memunculkan peringatan **Master tidak dipin** (tingkat peringatan); di
master seperti itu agent tidak menolak perintah yang bisa merusak
replikasi. Saran: jalankan ulang **Siapkan master** (perbaiki dulu berkas
pinnya bila tidak terbaca). Peringatan tertutup begitu laporan menyebut
pin `master`. Replika dan master lama yang dikarantina tidak pernah
mendapatkannya, begitu pula agent versi lama yang belum melaporkan pin.

### Cadangkan kunci panel

Sandi replikasi disimpan di `panel.db` tersegel dengan
`/etc/dbpanel/panel/panel.key`. **Cadangkan `/etc/dbpanel/panel/panel.key`
bersama `/var/lib/dbpanel/panel/panel.db`** di tempat aman di luar host panel. Tanpa
kunci itu sandi replikasi tidak bisa dibuka lagi: menyiapkan master ulang
membuat sandi baru, dan setiap replika harus dibuat ulang. Simpan kunci
terpisah dari cadangan database biasa; siapa pun yang memegang keduanya
bisa membuka sandi replikasi.

Cadangkan juga isi `/etc/dbpanel/panel/` lainnya (paling tidak
`mysql-ca.crt`/`mysql-ca.key` dan `web-ca.crt`/`web-ca.key`). Tanpa CA
MySQL yang sama, panel membuat CA baru: sertifikat MySQL yang diterbitkan
sesudahnya (juga perpanjangan otomatis) tidak dikenali replika yang sudah
ada, karena mereka memverifikasi master dengan CA lama. Tanpa CA web yang
sama, setiap komputer harus memasang ulang sertifikat keamanan panel.

### Memindahkan panel ke server lain

1. Hentikan panel: `sudo systemctl stop dbpanel-panel`.
2. Salin `/etc/dbpanel/panel` (termasuk `ca.crt`, `ca.key`, `panel.key`,
   `mysql-ca.*` dan `web-ca.*`) dan `/var/lib/dbpanel/panel` ke tempat yang
   sama di server baru. Panel di server baru menerbitkan ulang sertifikat
   HTTPS-nya untuk alamat baru; bila alamat itu di
   luar batas CA web, panel membuat CA web baru dan komputer pengguna perlu
   memasang ulang sertifikat keamanan panel (lihat "Keamanan").
3. Pasang panel di server baru (`install.sh`). Salin dulu ke tata letak
   lama (`/etc/dbpanel/*`, `/var/lib/dbpanel/*`) agar skrip memindahkan
   dan memberikannya ke pengguna `dbpanel`, atau langsung ke subfolder
   `panel/` lalu `sudo chown -R dbpanel: /etc/dbpanel/panel
   /var/lib/dbpanel/panel` sebelum menjalankan skrip. Server baru belum
   punya `/etc/dbpanel/agent.yaml`, jadi skrip melepas agent host panel
   lama dan agent server baru berpasangan sebagai server host panel yang
   sama. Jalankan panel dengan `--public-host <alamat baru>` bila perlu.
4. Di setiap server database, ubah `panel_addr` di
   `/etc/dbpanel/agent.yaml` ke `<alamat baru>:8443`, lalu
   `sudo systemctl restart dbpanel-agent`.
5. Matikan panel lama (`sudo systemctl disable --now dbpanel-panel`) dan
   hapus salinan kuncinya di sana.

## Pemantauan

Begitu sebuah server menjadi master atau replika, agent di server itu
memeriksa MySQL-nya sendiri dan melapor ke panel. **Dashboard** dibuka
dengan satu baris ringkasan (peringatan terbuka dan tindakan yang
menunggu Anda) dan kapan laporan terbaru masuk, lalu empat gauge yang
menjumlahkan semua topologi:

- **Replika sinkron**: berapa replika yang Sinkron dari semuanya.
- **Lag tertinggi**: lag terbesar di antara semua replika, dengan nama
  replikanya dan ambang lag dari Pengaturan (kuning bila mencapai ambang).
- **Disk master terburuk**: persen terpakai disk data master yang paling
  penuh, dengan nama master dan sisa ruangnya (kuning dan merah mengikuti
  batas disk di Pengaturan).
- **Peringatan terbuka**: jumlahnya dan judul peringatan terbaru (merah
  bila ada yang kritis).

Di bawahnya grafik lag 24 jam (titik per 5 menit, satu garis per replika,
garis putus-putus ambang) dan kartu topologi: master lalu setiap replika
satu baris (status berwarna, penanda kunci, tertinggal berapa, kapan
terakhir dicek), dengan tombol **Tambah replika** dan **Ganti master…**.
Bila ada lebih dari satu topologi, grafik dan kartunya dipisah per tab
(nama master); tab yang terakhir dipilih diingat oleh peramban. Paling
bawah tiga peringatan dan tiga pekerjaan terbaru. Baris status berganti
sendiri saat status berubah; angka gauge dan grafik diperbarui saat
halaman dibuka lagi (**Periksa sekarang** memuat ulang dashboard). Server
yang belum menjadi master atau replika tampil **Belum dipantau**.

Status replika, dalam kata sederhana:

| Status | Artinya |
|---|---|
| Sinkron | replikasi berjalan dan mengikuti master |
| Mengejar | dinilai Sinkron (di bawah ambang), tetapi masih ada transaksi master yang belum dijalankan; tampil bersama "tertinggal N transaksi". Peringatan, Telegram, dan ringkasan mingguan tetap menyebutnya Sinkron |
| Ketinggalan | replikasi berjalan tetapi tertinggal dari master (bawaan: 60 detik atau lebih) |
| Terputus | replika tidak tersambung ke master dan penerimanya (thread IO) berstatus Connecting; MySQL mencoba menyambung sendiri (merah setelah 3 menit). Status ini juga tampil sementara dengan keterangan "Penerima replikasi (thread IO) belum berjalan; diperiksa lagi" (kuning, tanpa janji menyambung sendiri) bila penerimanya terbaca berhenti tanpa error: selama satu menit pertama, dan selama langkah "Jadikan master baru" dari promote untuk replika itu |
| Dihentikan | replikasi dihentikan lewat panel (**Stop replika**) |
| Ditahan sesudah promote batal | agent menahan replikasi sesudah promote ke server ini dibatalkan, sampai agent membuktikan server ini tidak memuat transaksi sendiri; halaman replika menyebut jalan keluarnya (panduan "Replika yang ditahan sesudah promote batal") |
| Berhenti (di luar panel) | replikasi berhenti tanpa lewat panel, misalnya ada yang menjalankan `STOP REPLICA`. Juga bila hanya penerimanya (thread IO) yang berhenti tanpa error (keterangannya "Penerima replikasi (thread IO) berhenti tanpa lewat panel"): MySQL tidak menyalakan lagi penerima yang berhenti, jadi ini tidak sembuh sendiri. Statusnya baru begini sesudah satu menit (sebelumnya Terputus, lihat di atas); jalan keluarnya **Start replika** (lihat "Kontrol replika") |
| Berhenti | replikasi berhenti karena error; panel menyebut nomor error, artinya, dan sarannya |
| Tidak terjangkau | MySQL di replika tidak menjawab |
| Agent tidak masuk ke MySQL | port MySQL yang tersimpan dijawab program yang bukan MySQL (misalnya perantara), atau yang pemiliknya tidak bisa dipastikan. MySQL-nya bisa saja hidup; jalan keluarnya di "Port MySQL dijawab program lain" |
| Agent offline | agent tidak terhubung ke panel, atau laporannya terlambat |
| Menunggu laporan pertama | agent baru tersambung lagi setelah offline; laporan lama tidak dinilai sampai laporan baru masuk (paling lama selama batas laporan terlambat, sesudah itu Agent offline lagi); peringatan agent offline baru ditutup oleh laporan itu, dan promote master dalam status ini dianggap darurat |
| Agent perlu dimutakhirkan | agent versi lama yang belum bisa memantau (lihat "Pembaruan") |
| Belum siap | replika sedang dibuat atau disync ulang, atau pembuatannya gagal |

Peringatan mengikuti statusnya. **Replika berhenti** dibuka oleh Berhenti,
Berhenti (di luar panel) dan Ditahan sesudah promote batal; untuk penerima
yang berhenti sendiri tanpa error itu artinya sesudah satu menit, bukan
seketika. **Replika terputus** hanya dibuka untuk penerima yang berstatus
Connecting yang lebih dari 3 menit (bawaan) tidak tersambung; penerima yang berhenti
tidak pernah membukanya, dan peringatan itu yang sudah terbuka ditutup begitu
penerimanya terbaca berhenti (peringatan Replika berhenti menggantikannya).
Selama langkah "Jadikan master baru" dari sebuah promote berjalan (paling
lama sekitar 12 menit sejak langkah itu mulai), penerima replika yang sedang
dipromosikan itu sendiri tidak membuka peringatan, karena promote
menghentikannya sebentar; replika lain tidak diberi kelonggaran itu.

Penanda merah **Kunci terlepas** tampil di samping status apa pun bila
`super_read_only` di replika mati: aplikasi bisa menulis langsung ke
replika dan isinya bisa berbeda dari master.

Status master: **Sehat**, **Terkunci** (`read_only` atau `super_read_only`
menyala; bila hanya `read_only` yang menyala, keterangannya "Master dikunci
(read_only aktif, super_read_only mati): akun aplikasi tanpa hak SUPER tidak
bisa menulis"; tombol **Buka kunci master** ada di halaman master),
**Tidak terjangkau**, **Agent offline**, **Menunggu
laporan pertama** (seperti di replika), dan **Diduga
tumbang** (agent atau MySQL master tidak menjawab lebih dari 30 detik).
Untuk master yang diduga tumbang, halamannya menampilkan kotak "Yang bisa
dilakukan sekarang": periksa listrik, jaringan dan MySQL di server master,
jangan me-restart replika, dan bila master tidak bisa dipulihkan, jalankan
promote darurat dari kartu **Ganti master** (tombol **Promote…**) dengan
panduan "Promote darurat".

**Agent tidak masuk ke MySQL** (juga untuk master) bukan "Diduga tumbang":
port MySQL yang tersimpan dijawab program yang bukan MySQL atau yang
pemiliknya tidak bisa dipastikan, jadi panel tidak tahu apakah MySQL hidup.
Setelah 30 detik tanpa bisa masuk ke MySQL (pada master, lebih cepat bila
**Batas diduga tumbang** diatur lebih kecil) peringatan Kritis dengan nama
yang sama dibuka, juga bila port itu bergantian dijawab program lain dan
tidak menjawab. Peringatan **Master diduga tumbang** yang sudah terbuka
tidak ditutup oleh keadaan ini. Promote, terencana maupun darurat, ditolak
sampai agent masuk ke MySQL, atau sampai panel membaca MySQL tidak menjawab
atau agent offline; promote darurat lalu tetap ditolak agent replika selama
alamat master itu masih dijawab. Langkahnya ada di
"Port MySQL dijawab program lain".

Halaman master dan replika juga menampilkan versi, uptime, koneksi, disk,
RAM, beban, lag, umur binlog, dan garis waktu kejadian 7 hari (bisa diperluas ke
90 hari; riwayat disimpan 180 hari, lihat Retensi di bawah). Pesan error
MySQL selengkapnya (dengan kutipan data disensor, lihat di bawah) hanya ada
di **Detail teknis** halaman replika. **Detail teknis** juga menampilkan
pin peran dan sumber server itu (lihat "Peran dan sumber yang dipin") dan
jumlah laporan yang dibuang (lihat "Batas dari agent").

**Sensor kutipan data.** Pesan error MySQL sering mengutip isi baris
(`Duplicate entry 'Budi' for key 'nama'`). Sebelum disimpan atau
dikirim, panel mengganti setiap nilai berkutip (`'…'` atau `"…"`,
termasuk escape `\'` dan `''`) dengan `'…'`, jadi yang tersimpan adalah
`Duplicate entry '…' for key '…'`. Berlaku untuk error MySQL di laporan
agent (`mysql_error`, `last_io_error`, `last_sql_error`: snapshot,
garis waktu, peringatan, dan Telegram yang dibangun darinya), log dan
pesan pekerjaan (termasuk langkah promote dan arahkan ulang), galat
terakhir replika, rincian server di catatan promosi, serta hasil di
catatan audit bila berasal dari jawaban agent. Teks di luar kutipan tetap
utuh: nomor error, nama tabel, posisi binlog, dan angka panjang lain.
Untuk pesan MySQL yang mencetak nilai tanpa escape (`Duplicate entry`,
`Incorrect … value`, `Error '…' on query`), panel mencari penutup pesan
itu di seluruh pesan, jadi kutip atau baris baru di dalam nilai tidak
memotong sensornya. Pernyataan SQL setelah `Query: '`, teks setelah
`near '` (error sintaks), nilai `Truncated incorrect … value: '`, dan
pesan yang terpotong di tengah nilai disensor sampai akhir pesan. Kutipan
lain yang tidak ditutup menyensor sisa barisnya.

Yang *tidak* disensor: nama akun buatan panel beserta host-nya
(`'dbpanel_cek'@'10.0.0.%'`, `'dbpanel_dump_…'`) dan baris saran panel
yang memuatnya (perintah `DROP USER`/`GRANT` yang perlu dijalankan), karena
itu bukan data aplikasi; data yang ditulis MySQL tanpa tanda kutip; di
pesan yang polanya tidak dikenal panel, potongan nilai yang memuat kutip
diikuti spasi atau tanda baca (sensornya heuristik); dan
teks yang tersimpan sebelum versi ini (tidak diubah di basis data; snapshot
lama disensor saat dibaca ulang, tetapi garis waktu, peringatan, log
pekerjaan, dan catatan audit lama tetap seperti aslinya). Sensor terjadi di
panel: journal agent (`journalctl -u dbpanel-agent`) dan log error MySQL di
server database tetap memuat pesan asli, jadi batasi siapa yang bisa
membacanya di server itu.

**Beban.** Setiap agent hanya membaca MySQL di servernya sendiri: beberapa
kueri ringan (`SHOW GLOBAL STATUS`/`VARIABLES`, `SHOW REPLICA STATUS`) tiap
15 detik lewat satu koneksi yang dipakai ulang, tanpa menyentuh tabel
aplikasi. Panel tidak pernah tersambung ke MySQL; replika tidak menanyai
master. Agent hanya mengirim laporan saat ada yang berubah, dan ringkasan
tiap 2 menit.

Setelah tombol atau pekerjaan panel mengubah replika (Start, Stop, Resync
ulang, Buat replika), panel langsung meminta laporan baru dari agent dan
menilai statusnya lagi hanya dari laporan yang diambil sesudah perubahan
itu, jadi laporan lama tidak memicu peringatan palsu.

**Kecepatan.** Replika yang berhenti (replikasi berhenti seluruhnya, hanya
thread SQL-nya, atau dengan error) terlihat di panel dan dikirim ke Telegram dalam waktu kurang dari 30 detik;
penerima yang berhenti sendiri tanpa error butuh sekitar satu menit lebih
lama sebelum disebut Berhenti (di luar panel); master yang tumbang dalam
sekitar 1 menit. Interval, ambang, dan batas waktu itu bisa diubah di
**Pengaturan > Ambang dan interval** (interval pemeriksaan 10 sampai 300
detik, di panel dan di agent; nilai lebih besar yang tersimpan dari versi
lama dibaca 300, karena panel baru tahu master mati pada pemeriksaan
berikutnya; interval ringkasan dan ambang lag tetap 10 sampai 3600 detik).
Tombol **Periksa sekarang** di halaman server meminta laporan baru
saat itu juga (paling sering sekali per 10 detik).

**Loop penjaga.** Di samping pemeriksaan itu, agent menjalankan loop
penjaga dengan jeda tetap 5 detik setelah tiap putaran selesai (bukan
jadwal tetap, jadi putaran tidak bertumpuk), apa pun interval
pemeriksaannya; panel tidak bisa mengubahnya. Tiap putaran: memutus sesi
akun dump yang memegang kunci baca global terlalu lama (lihat "Keamanan"),
menjaga kunci promosi dan karantina beserta kunci start master lama (lihat
"Promote"), dan mencatat replika yang membaca binlog (lihat "Peran dan
sumber yang dipin"). Galat yang sama dari penjaga kunci promosi atau dari
pencatatan replika ditulis ke log paling sering sekali per menit.

**Batas dari agent.** Panel menerima paling banyak 10 laporan beruntun
dari satu server, lalu satu tiap 2 detik; laporan atau kejadian yang lebih
sering dari batasnya, dan laporan di atas 64 KiB, dibuang tanpa memutus
sambungan, dicatat di log panel, dan jumlahnya tampil di **Detail teknis**
halaman server ("12 laporan atau kejadian dibuang dalam 1 jam terakhir
(agent mengirimnya terlalu sering atau terlalu besar)"). Laporan tertunda yang dikirim agent setelah tersambung lagi
(paling banyak 200) mendapat jatah tersendiri, sekali per 10 menit per
server, jadi agent yang sehat praktis tidak pernah mencapai batas ini;
laporan yang dibuang biasanya berarti agent rusak atau diubah. Satu
pesan dari agent (dan dari panel ke agent) paling besar 1 MiB; pesan yang
lebih besar memutus sambungan, dan agent tersambung lagi sendiri. Pesan
biasa jauh di bawah batas itu; hanya daftar yang sangat besar (sekitar
10.000 database atau tabel di satu server) yang bisa melewatinya.

**Laporan kesehatan terlalu besar.** Laporan kesehatan berkala paling
besar 64 KiB. Agent tidak mengirim laporan yang lebih besar, dan panel
membuang laporan seperti itu tanpa membacanya. Sebagai gantinya panel
membuka peringatan **Laporan kesehatan terlalu besar** (di Telegram:
"laporan kesehatan terlalu besar"): "Laporan kesehatan berkala dari server
ini tidak diterima panel karena terlalu besar (diukur oleh panel atau
dilaporkan oleh agent), jadi status server ini di panel tidak diperbarui
dengan sendirinya. Status masih bisa diperbarui saat panel meminta laporan,
misalnya ketika agent tersambung ke panel atau ketika pemeriksaan diminta
dari halaman server ini. Penyebab yang biasa: daftar GTID MySQL di server
ini sangat panjang." Laporan yang diminta panel boleh sampai 1 MiB. Di atas
itu agent menolak mengirimnya: "laporan kesehatan lebih besar dari batas
satu pesan yang bisa diterima panel (1 MiB); laporan tidak dikirim", dan
status server itu tidak bisa diperbarui dari panel sampai laporannya
mengecil. Peringatan tertutup begitu laporan berkala diterima lagi.

**Retensi.** Sekali sehari panel menghapus peringatan yang sudah ditutup
lebih dari 90 hari dan riwayat status (linimasa) yang lebih tua dari 180
hari. Kedua angka bisa diubah di **Pengaturan > Retensi** (1 sampai 3650
hari). Peringatan yang masih aktif tidak pernah dihapus, dan log audit
serta log pekerjaan tidak pernah dipangkas.

**Sampel lag.** Untuk grafik lag di dashboard, agent mengirim sampel kecil
(lag, status thread IO dan SQL, MySQL terjangkau atau tidak) pada setiap
pemeriksaan, terlepas dari apakah laporan dikirim. Sampel hanya mengisi
grafik: status, peringatan, dan Telegram tetap dinilai dari laporan
kesehatan. Panel menyimpan paling banyak satu sampel per 5 detik per
server; sampel yang lebih sering dibuang dan ikut dihitung di **Detail
teknis**. Saat panel tidak terjangkau sampel tidak disimpan agent, tetapi
laporan tertunda tetap mengisi celahnya. Agent versi lama tidak mengirim
sampel; grafiknya hanya memakai laporan kesehatan sehingga jarang. Sampel
yang lebih tua dari 7 hari dihapus sekali sehari; angkanya bisa diubah di
**Pengaturan > Retensi** (1 sampai 90 hari).

### Cadangan (backup)

Panel bisa memeriksa umur cadangan (backup) database di setiap server.
Panel tidak membuat cadangan. Jadwal dan alat cadangan tetap milik Anda.

Di halaman server ada kartu **Cadangan (backup)** dengan dua isian:

- **Folder cadangan**: folder tempat alat cadangan Anda menulis berkasnya,
  misalnya `/var/backups/mysql`. Kosongkan bila server ini tidak menyimpan
  cadangan.
- **Umur paling lama (jam)**: batas umur berkas terbaru. Bawaan 48 jam,
  boleh 1 sampai 8760.

Tekan **Simpan**. Panel mengirim folder itu ke agent server tersebut.
Mengubah folder tidak meminta kata sandi panel, tetapi tercatat di
**Audit** ("Atur folder cadangan"). Folder yang berbeda dari sebelumnya
membuat keadaan folder belum diketahui sampai agent melaporkan folder baru
itu: baris **Cadangan (backup)** kuning, dan promote terencana serta bangun
ulang meminta centang cadangan. Sampai agent melapor, kartu menulis
"Belum ada laporan dari agent." Agent versi sebelumnya tidak memindai
folder, jadi kartunya tetap menulis kalimat itu sampai agent tersebut
diperbarui. Sesudah itu kartu menulis umur dan ukuran
berkas terbaru, misalnya "Berkas terbaru: 3 jam lalu, 1.2 GB.", atau
masalahnya. Selama agent tidak tersambung, atau tersambung tetapi tidak
melapor lebih lama dari batas basi, kartu menulis "Keadaan folder belum
diketahui: belum ada laporan baru dari agent." Panel tidak menebak umur
berkas dari laporan lama itu.

Yang dilihat agent:

- berkas biasa di folder itu, di subfolder, dan di sub-subfolder (paling
  dalam tiga tingkat);
- dari berkas yang waktu ubahnya (modification time) paling baru: umur dan
  ukurannya. Hanya dua angka itu yang dikirim ke panel.

Agent memindai (scan) folder paling sering sekali tiap 5 menit, satu
pemindaian pada satu waktu, paling banyak 10.000 entri, paling lama 10
detik. Bila folder berisi lebih dari 10.000 entri, agent hanya memeriksa
sebagian, sehingga berkas yang lebih baru bisa terlewat; kartu (dan teks
masalahnya di peringatan dan di baris **Cadangan (backup)**) lalu ditambah
kalimat "Folder ini berisi lebih dari 10.000 berkas, jadi agent hanya
memeriksa sebagian dan berkas yang lebih baru bisa terlewat. Arahkan folder
cadangan ke subfolder yang berisi lebih sedikit berkas." Folder yang baru disimpan dipindai pada pemeriksaan agent berikutnya
(interval pemeriksaan di **Pengaturan > Ambang dan interval**).

Yang tidak dilihat agent:

- isi berkas: agent tidak membuka satu berkas pun di folder itu;
- nama berkas: tidak pernah dikirim ke panel;
- symlink di dalam folder: tidak diikuti. Folder itu sendiri boleh berupa
  symlink: agent memeriksa tempat tujuannya, bila tempat itu lolos aturan
  folder di bawah;
- apakah cadangan itu bisa dipulihkan. Menguji pemulihan tetap tugas Anda.

Folder yang ditolak, dan sebabnya:

- Bukan path absolut, tidak rapi (misalnya memuat `..` atau `//`), lebih
  dari 1024 byte, atau memuat karakter kendali. Tertulis: "Folder cadangan
  harus path absolut tanpa "..", misalnya /var/backups/mysql." Spasi di awal
  dan akhir serta garis miring di akhir dibuang sebelum diperiksa.
- `/home`, `/root`, `/run/user`, `/tmp`, `/var/tmp`, dan semua folder di
  bawahnya. Layanan agent tidak melihat folder itu seperti yang terlihat di
  server (layanannya berjalan dengan ProtectHome dan PrivateTmp). Tertulis:
  "Folder di bawah <folder> tidak terlihat oleh layanan agent; pakai folder
  lain, misalnya /var/backups/mysql."
- `/`, `/proc`, `/sys`, `/dev`, dan semua folder di bawahnya. Di sana tidak
  ada cadangan, dan agent tidak boleh menyentuh berkas khusus. Tertulis:
  "Folder <folder> tidak boleh dipakai sebagai folder cadangan."
- Direktori sistem: `/var` dan `/run` sendiri (folder di bawahnya boleh,
  kecuali yang disebut di sini), serta `/etc`, `/usr` (kecuali `/usr/local`
  dan folder di bawahnya), `/bin`, `/sbin`, `/lib`, `/lib32`, `/lib64`,
  `/libx32`, `/boot`, `/var/lib/dpkg`, `/var/lib/rpm`, dan semua folder di
  bawahnya. Tertulis: "Folder di bawah direktori sistem (<folder>) tidak
  diterima sebagai folder cadangan. Pakai folder lain, misalnya /backup."
  Folder seperti itu yang disimpan sebelum aturan ini tetap tersimpan, dan
  baris **Cadangan (backup)** di daftar **Prasyarat** merah sampai folder
  diganti. Baris merah ini tidak mematikan tombol: promote terencana dan
  bangun ulang meminta centang cadangan, juga **Ulangi** dan **Setujui**
  bangun ulang yang belum mulai membuang data master lama. Sesudah data
  itu mulai dibuang, **Ulangi** dan **Setujui** berjalan tanpa centang.

Panel tidak bisa melihat symlink di server, jadi formulir menerima folder
yang berupa symlink. Agent memeriksa tempat tujuannya dengan aturan yang
sama saat memindai. Bila tujuannya di bawah direktori sistem, atau di
bawah `/proc`, `/sys` atau `/dev`, kartu menulis "Folder cadangan master
<server> tidak bisa dibaca agent: path-nya tidak sah." (di server yang bukan
master: "server <server>"). Pilih folder lain, atau arahkan symlink itu ke
folder yang diterima.

Masalah yang bisa ditulis kartu (di server yang bukan master, kata
"master" diganti "server"):

- "Berkas terbaru di folder cadangan master <server> berumur <umur> (batas
  <jam> jam)."
- "Berkas terbaru di folder cadangan master <server> kosong (0 byte)."
- "Folder cadangan master <server> tidak berisi berkas."
- "Folder cadangan master <server> tidak bisa dibaca agent: <sebab>."
  Sebabnya satu dari: "folder itu tidak ada", "itu bukan folder", "izin
  ditolak", "folder itu tidak terlihat oleh layanan agent", "path-nya tidak
  sah", "pemindaian tidak selesai dalam 10 detik", "lebih dari 10.000 entri
  dan belum ada berkas yang ditemukan", atau "galat lain; lihat log agent".

Bila server itu master dan salah satu masalah di atas terjadi, panel
membuka peringatan **Cadangan master usang** dengan teks yang sama (di
Telegram: "cadangan master usang"). Peringatan ditutup saat berkas terbaru
kembali segar, atau saat folder master dikosongkan. Baris **Cadangan
(backup)** di daftar **Prasyarat** memakai penilaian yang sama (lihat
"Prasyarat" di "Promote").

## Notifikasi Telegram

Panel mengirim peringatan ke grup Telegram lewat bot milik Anda sendiri.

1. Di Telegram, buka chat dengan **@BotFather**, kirim `/newbot`, beri nama
   bot, lalu salin **token bot** yang diberikan (bentuknya
   `123456789:AAH...`). Perlakukan token seperti sandi.
2. Buat grup untuk tim IT (atau pakai yang sudah ada), tambahkan bot itu
   ke grup, lalu kirim pesan `/start` di grup.
3. Cari **chat id** grup: di browser Anda buka
   `https://api.telegram.org/bot<token>/getUpdates` (ganti `<token>`), lalu
   cari `"chat":{"id":-100...`. Id grup diawali tanda minus. Bila hasilnya
   kosong, kirim `/start` lagi di grup lalu muat ulang.
4. Di panel buka **Pengaturan > Telegram**, isi **Token bot** dan **Chat
   id**, lalu klik **Simpan pengaturan**. Token disimpan terenkripsi dengan
   `panel.key`, tidak ditampilkan lagi, dan tidak pernah ditulis ke log.
   Simpan yang mengubah tujuan atau jenis pemberitahuan meminta
   konfirmasi kata sandi panel (lihat "Jendela kata sandi" di
   "Keamanan"). Bila konfirmasi itu tidak berlaku padahal Anda mengetik
   token, panel menulis "Konfirmasi tidak berlaku. Token
   bot yang Anda ketik tidak disimpan dan tidak ditampilkan lagi: ketik
   ulang token itu, lalu tekan Simpan pengaturan. Bila kolom token dibiarkan
   kosong, token bot tidak berubah." Kalimat dua bagian
   yang sama ("Token bot yang Anda ketik tidak disimpan ... token bot tidak
   berubah.") juga mengakhiri penolakan lain atas simpanan yang membawa
   token, misalnya kolom yang salah isi: token tidak ikut tersimpan, jadi
   ketik lagi.
5. Klik **Kirim tes**. Pesan tes harus muncul di grup; bila gagal, panel
   menyebut alasannya.
6. Isi **Alamat dasar panel** (mis. `https://192.168.1.10:8080`) agar pesan
   memuat tautan ke halaman server. Bila kolom ini kosong, pesan tidak
   memuat tautan; alamat abu-abu di kolom hanya saran (alamat publik
   panel) dan tidak dipakai sebelum diketik. Centang hanya jenis peringatan yang
   ingin dikirim; yang tidak dicentang tetap tampil di halaman
   **Peringatan**.

Host panel harus bisa menjangkau `https://api.telegram.org` (port 443).
Bila jaringan memakai proxy, tambahkan `Environment=HTTPS_PROXY=http://proxy:3128`
ke service lewat `sudo systemctl edit dbpanel-panel`, lalu
`sudo systemctl restart dbpanel-panel`.

**Isi pesan.** Hanya nama server, status, nomor error, penjelasan awam,
saran, waktu, dan tautan panel; pesan error MySQL apa adanya tidak pernah
dikirim (bisa memuat isi baris data). Contoh:

```
⛔ Replika RS-2 berhenti
Data ganda (error 1062): ada baris yang sudah ada di replika.
Saran: Resync ulang.
Master: RS-1 · Sejak: 02:14 · https://192.168.1.10:8080/replicas/3
```

Setiap peringatan dikirim sekali saat muncul, diulang tiap 6 jam selama
masih terbuka (**Ulangi pemberitahuan**), dan ditutup dengan pesan "pulih"
beserta lama gangguannya, setelah peringatan itu tertutup paling sedikit 1
menit. Peringatan yang terbuka lagi kurang dari 5 menit setelah tertutup
dianggap **berkedip**: sebagai ganti pesan barunya dikirim satu pesan
"⚠️ RS-2: replika berhenti berkedip N kali dalam 5 menit terakhir",
paling sering sekali per 5 menit, lalu satu "pulih" setelah tenang.
Peringatan yang ditutup karena replikanya mulai **Resync ulang** atau dilepas
dari panel tidak dianggap pulih; pesannya "ℹ️ RS-2: peringatan replika
berhenti ditutup: Resync ulang dimulai". Pengiriman yang gagal dicoba lagi
tiap menit; statusnya (terkirim, gagal dan alasannya, misalnya "Telegram
tidak terjangkau: …" atau "Telegram menolak: …") tampil di halaman
**Peringatan**.

**Data yang keluar ke Telegram** (untuk penilaian perlindungan data
pribadi, mis. UU PDP; server Telegram berada di luar jaringan Anda): nama
server, jenis peringatan dan status, nomor error MySQL dengan penjelasan
awamnya, waktu kejadian, tautan ke panel (alamat IP atau nama internal
panel dan id server), serta di ringkasan mingguan persentase waktu
sinkron, jumlah dan lama gangguan, pemakaian disk, dan jumlah pekerjaan
yang gagal. Data pasien, isi tabel, dan teks error MySQL tidak pernah
dikirim. Pakai grup privat, bukan kanal publik (`@nama`): isi kanal publik
bisa dibaca siapa pun.

**Jangan ganggu.** Saat perawatan terjadwal, pilih lama **Jangan ganggu**
(1, 2, 8, atau 24 jam) di halaman server, master, replika, atau
**Peringatan**; klik **Batalkan** (tampil selama Jangan ganggu aktif) untuk
mengakhirinya lebih awal. Tombol itu membuka dialog konfirmasi (tanpa kata
sandi) yang menyebut jenis peringatan yang tetap dikirim. Selama
itu peringatan server tersebut tetap dicatat dan tampil di panel, tetapi
tidak dikirim ke Telegram, kecuali jenis yang tidak pernah dibungkam
karena bisa berarti kehilangan data atau dua master: master diduga
tumbang, disk kritis, kunci replika terlepas, promote selesai sebagian,
batas waktu kunci promote, master lama dikarantina, master lama terbuka
kembali, master tidak dipin,
kunci promote master dipertahankan, agent tidak masuk ke MySQL, agent
tersambung ke MySQL lain, data master berubah atau mundur, hak akun MySQL master lama, dan empat peringatan kunci start master lama. Jenis itu tetap mengirim pesan pertama dan pesan pulihnya; hanya
pengulangannya yang ditunda. Saat Jangan ganggu berakhir, peringatan yang
masih terbuka dikirim satu kali, dan panel mengirim satu ringkasan: rentang
waktunya, jumlah peringatan yang terbuka antara waktu itu, dan daftarnya
(termasuk yang sudah pulih; paling banyak 30 baris). Awal senyap disimpan di
`panel.db`, jadi ringkasan tetap dikirim bila panel dimulai ulang; ringkasan
yang gagal terkirim dicoba lagi. Selama Telegram belum diatur, ringkasan
Jangan ganggu yang sudah berakhir dibuang, tidak dikirim belakangan.

**Ringkasan mingguan.** Bawaannya setiap Senin 07:00 (waktu panel), satu
pesan: untuk tiap replika persentase waktu Sinkron atau Ketinggalan selama
7 hari terakhir, jumlah dan lama gangguan, pemakaian disk tiap server, dan
jumlah pekerjaan yang gagal. Atur hari dan jamnya, atau matikan, di
**Pengaturan > Ringkasan mingguan**. Bila Telegram baru diatur setelah
jadwalnya lewat, ringkasan minggu itu tetap dikirim.

## Kontrol replika

**Perbaiki sambungan replikasi** memberi replika akun replikasi baru di
masternya tanpa menyalin ulang data. Tombol itu muncul di halaman replika
bila master menolak akunnya (error 1045 atau 1130, biasanya karena alamat IP
replika berubah), bila replikasinya tidak memeriksa sertifikat master, bila
panel tidak punya catatan akun untuk replika itu, bila master memperlihatkan
akun milik replika itu yang tidak tercatat di panel dan sedang tersambung, atau
bila akunnya tidak bisa dipasang di master. Ia tidak meminta kata sandi panel karena tidak membuang
data; lihat Panduan, "Alamat replika berubah". Tombol itu juga menyalakan
kembali replikasi yang sengaja dihentikan dengan **Stop replika**; bila
replikasi itu harus tetap berhenti, tekan **Stop replika** lagi sesudah
pekerjaannya selesai.

Tombol-tombol ini ada di halaman replika (dan master atau server untuk
yang disebut). Setiap tombol membuka dialog yang menjelaskan akibatnya,
hanya tersedia bila server itu tidak sedang menjalankan pekerjaan, dan
dicatat di **Audit**.

Tombol yang merusak atau sulit dibatalkan (Resync ulang, Lepas replika,
Hapus server, Buat replika, Tambah database, Lepas database, Buka kunci
master, Siapkan sebagai master
untuk server yang sudah menjadi master, dan Pasang sertifikat MySQL;
juga unggah sertifikat HTTPS, Kembali ke
sertifikat panel, dan Nama dan alamat tambahan di Pengaturan) meminta kata
sandi panel Anda lagi, dan nama server bila disebut di bawah. Konfirmasi
itu berlaku 2 menit untuk satu tindakan saja; salah kata sandi dicatat di
**Audit** (`confirm_failed`), begitu juga tindakan yang ditolak karena
konfirmasinya tidak berlaku, kedaluwarsa, atau sudah dipakai
(`confirm_rejected`). Hanya sandi salah yang dihitung, per sesi login:
setelah 5 sandi salah dalam semenit, atau 20 dalam 15 menit, panel menolak
konfirmasi sesi itu dengan "Terlalu banyak kata sandi salah di sesi ini;
coba lagi dalam <N> menit, atau keluar lalu login lagi." Sandi yang benar
mengosongkan hitungannya. Login salah dari luar tidak memblokir konfirmasi
sesi yang sudah login. Sandi salah di sini masih dihitung ke batas login
nama pengguna itu untuk browser tanpa cookie perangkat (lihat "Login
pertama").

Tindakan ringan meminta kata sandi panel juga, tetapi tidak lagi selama 10
menit sesudah kata sandi Anda terbukti benar (login atau konfirmasi):
token pasang ulang agent, alamat master untuk replika, persetujuan restart
MySQL master, Siapkan sebagai master pertama, Hubungkan MySQL yang
mengganti akun, **Stop replika**, dan perubahan pemberitahuan Telegram. Di
luar 10 menit itu dialognya meminta kata sandi dengan kalimat "Kata sandi
panel diminta sekali; selama 10 menit sesudahnya tindakan seperti ini
tidak memintanya lagi." Lihat "Keamanan".

- **Stop replika / Start replika:** menghentikan atau menjalankan lagi
  replikasi; statusnya menjadi **Dihentikan** (tanpa peringatan) lalu
  kembali **Sinkron**. Selama berhenti lag membesar; bila lebih lama dari
  masa simpan binlog master (disebut di dialog), replika harus disync
  ulang. **Stop replika** meminta konfirmasi: "Hentikan replikasi di
  <server>? Lag membesar sampai replikasi dijalankan lagi; data yang masuk
  ke master sesudah ini tidak ada di replika ini." dengan kata sandi panel
  bila 10 menit di atas sudah lewat. **Start replika** tidak memintanya. Ia
  juga tampil bila replikasi berhenti di luar panel (**Berhenti (di luar
  panel)**, termasuk penerima yang berhenti sendiri tanpa error, sesudah
  satu menit itu) atau karena error, dan bila replika ditahan; di keadaan
  itu **Stop replika** tidak tampil.
- **Kunci kembali** (saat **Kunci terlepas**): menyalakan lagi
  `super_read_only`. Bila ada yang sempat menulis ke replika, isinya bisa
  berbeda dari master; pertimbangkan **Resync ulang**.
- **Resync ulang:** menyalin ulang data master ke replika ini lalu
  menyambungkan replikasinya lagi, dengan database yang sama seperti
  tercatat. Panel membaca ulang daftar database replika saat dialog dibuka
  dan menyebut persis database yang akan **dibuang**; ketik nama server
  untuk melanjutkan. Database yang hanya ada di replika dicentang satu per
  satu, dan **Ulangi** resync meminta kata sandi lagi (lihat "Pembuangan
  data dengan konfirmasi segar" di "Keamanan"). Pekerjaan berjalan tanpa berhenti, kecuali bila di
  replika ditemukan database di luar daftar itu: pekerjaan lalu menunggu
  persetujuan Anda. CLONE dipakai bila replika mengikuti semua database;
  centang **Paksa dump** untuk memakai mysqldump (juga bila CLONE terus
  gagal). Selama resync MySQL di replika bisa di-restart bila
  pengaturannya perlu diubah. Jalankan di luar jam sibuk. Log pekerjaannya
  menulis "Database replika lama yang akan dibuang sebelum salinan:
  <daftar>." sebelum salinan dimulai, dan "Database replika lama yang
  dibuang sebelum salinan: <daftar>." sesudah database itu benar-benar
  dibuang; baris pertama bukan bukti bahwa datanya sudah hilang. Bila
  salinan gagal sesudah agent mulai bekerja di replika, atau jawaban agent
  atas perintah mulainya hilang di jalan (batas waktu atau sambungan putus sesudah
  dikirim; agent mungkin sudah mulai), log menambah:
  "Salinan gagal sesudah agent mulai bekerja di replika: database replika
  lama yang disebut tadi (<daftar>) mungkin sudah dibuang dari server itu,
  karena pembuangan berjalan sebelum salinan dimulai."
- **Lepas replika:** ketik nama server. Replikasi di server itu dihentikan
  dan pengaturannya dihapus, agent melepas peran `replica`, lalu akun
  replikasinya di master dihapus. MySQL di server itu tetap terkunci
  baca-saja, juga setelah di-restart, dan datanya tidak dihapus. Untuk
  mengikuti master lagi, server itu harus dibuat ulang dengan Buat replika.
  Membukanya untuk ditulis, atau menjadikannya master, hanya bisa dengan
  perintah root di server itu; caranya, dan kapan aman, ada di panduan
  "Memakai bekas replika sebagai server mandiri" (bagian "Panduan" di
  bawah). Dialognya menulis "Replikasi di <replika> dihentikan, dan akun
  replikasinya di master <master> dihapus. MySQL di server ini tetap
  baca-saja dan datanya tidak dihapus. Untuk mengikuti master lagi, server
  ini harus dibuat ulang dengan Buat replika." Halaman yang dibuka sebelum
  panel diperbarui ditolak: "Halaman ini masih dari versi panel yang lama.
  Belum ada yang diubah. Muat ulang halaman, lalu tekan Lepas replika lagi."
  Bila agent menolak salah satu langkah di server itu, pelepasan
  batal dan replika tetap terdaftar. Satu pengecualian: server yang dipin
  karantina tidak pernah melepas perannya, dan pelepasannya tetap selesai
  dengan peran karantina itu dipertahankan.

  Bila MySQL di replika tidak terjangkau (agent tidak tersambung, atau MySQL
  mati), tidak ada yang dikirim ke sana: barisnya tetap dihapus, akunnya di
  master dihapus, dan sisanya dicatat sebagai pelepasan tertunda. Panel
  menyelesaikannya sendiri saat server itu tersambung lagi, sekali sehari,
  atau sebagai langkah pertama Buat replika dan Siapkan master, dan hanya
  bila agent masih melaporkan server itu sebagai replika master tersebut;
  bila peran atau sumbernya sudah lain, catatannya ditutup tanpa mengirim
  apa pun. MySQL yang menyala tetapi menolak akun panel bukan replika mati:
  pelepasan ditolak, jalankan dulu "Hubungkan MySQL". Selama master mati,
  akunnya dihapus panel begitu agent master tersambung, atau di master baru
  bila replika lain dipromosikan lebih dulu.

  Selagi master "Diduga tumbang", dialog **Lepas replika** menampilkan
  peringatan: bila replika ini harus menggantikan master, jangan lepas,
  tetapi jalankan Promote darurat dari halaman master. Peringatan itu tidak
  menghalangi pelepasan.

  Agent menolak melepas peran sebuah server tanpa peran (unassigned) yang
  masih menyimpan catatan promote yang belum selesai; lihat "Replika yang
  ditahan" di bawah.

  Bila replika itu replika sebagian dan login pemeriksaan `dbpanel_cek` tidak
  bisa dibuat di sana, pelepasan biasanya tetap selesai, tetapi panel menulis
  salah satu dari dua teks. Bila kegagalan itu mungkin membiarkan server bisa
  ditulis (atau keadaannya tidak bisa dibaca), pelepasan berhenti dan panel
  menulis "Replika <nama> belum dilepas: login pemeriksaan dbpanel_cek gagal
  dibuat di sana, dan server itu mungkin bisa ditulis sekarang. Pastikan MySQL
  di server itu menjawab, jalankan di sana sebagai root MySQL: SET GLOBAL
  super_read_only = ON; lalu tekan Lepas replika lagi.", diikuti teks dari
  agent. Selain itu: "Login pemeriksaan dbpanel_cek belum
  bisa dipakai di replika ini. Promote terencana berikutnya bisa ditolak sampai root
  menjalankan forget-replica di master (sudo dbpanel agent forget-replica
  <alamat>). Jalankan paling cepat satu menit sesudah pelepasan ini." Teks
  itu ditutup dengan "Bila perintah itu menjawab bahwa alamatnya tidak ada di
  daftar replika, pakai alamat replika ini yang tertulis di pesan penolakan
  promote.": daftar di master memuat alamat yang dilihat MySQL-nya, yang bisa
  berbeda dari alamat di panel (nama, atau alamat lain lewat NAT). Replika
  yang tidak terjangkau tidak diberi login itu sama sekali. Teks "belum bisa
  dipakai" juga muncul bila login itu sudah ada di replika dengan sandi lain.
- **Hapus server** (halaman server): ketik nama server. Panel menolak
  menghapus master yang masih punya replika ("lepas atau hapus semua
  replikanya dulu") dan replika yang belum dilepas. Setelah dihapus,
  matikan agent di server itu dengan
  `sudo systemctl disable --now dbpanel-agent`. Menghapus master lebih dulu
  menghapus akun replikasi buatan panel di sana; bila agentnya tidak
  tersambung, dialog menulis "Akun replikasi buatan panel di server ini tidak
  bisa dihapus karena agentnya tidak tersambung. Bila MySQL di server ini
  masih akan dipakai, jalankan sebagai root MySQL: <perintah DROP USER>".
  Server yang pelepasannya sebagai replika belum selesai menampilkan "Server
  ini sudah dilepas sebagai replika, tetapi pengaturan replikasi di dalamnya
  belum dihapus karena MySQL-nya tidak terjangkau. Panel menyelesaikannya
  sendiri begitu agent dan MySQL di server ini menyala. Server ini tetap
  baca-saja." Menghapusnya tetap boleh, dan dialognya menulis "Server ini
  tidak terjangkau, jadi peran replika dan pengaturan replikasi di dalamnya
  tidak bisa dihapus oleh panel. Bila server ini menyala lagi, MySQL-nya tetap
  baca-saja. Untuk memakainya lagi di panel, jalankan di server itu: sudo
  dbpanel agent set-role unassigned, lalu tambahkan servernya lagi. Untuk
  memakainya sebagai server mandiri, jalankan dulu sebagai root MySQL di
  server itu: STOP REPLICA; RESET REPLICA ALL; lalu ikuti Panduan "Memakai
  bekas replika sebagai server mandiri"."
  Bila server itu sudah tersambung lagi tetapi langkah pelepasannya ditolak
  atau gagal, halamannya menulis "Server ini sudah dilepas sebagai replika,
  tetapi pengaturan replikasi di dalamnya belum selesai dihapus. Percobaan
  terakhir panel gagal: <sebab>. Panel mencobanya lagi secara berkala selama
  agent dan MySQL di server ini menyala. Bila penolakan itu menyebut perintah,
  jalankan perintah itu di server ini. Bila MySQL lama di server ini sudah
  tidak ada, jalankan di server ini: sudo dbpanel agent set-role unassigned."
  dan dialog hapusnya "Panel belum bisa menghapus peran replika dan pengaturan
  replikasi di server ini. Percobaan terakhir gagal: <sebab>. Menghapus server
  ini dari panel meninggalkan apa pun yang masih ada di sana. Untuk memakainya
  lagi di panel, jalankan di server itu: sudo dbpanel agent set-role
  unassigned, lalu tambahkan servernya lagi. Untuk memakainya sebagai server
  mandiri, jalankan dulu sebagai root MySQL di server itu: STOP REPLICA; RESET
  REPLICA ALL; lalu ikuti Panduan "Memakai bekas replika sebagai server
  mandiri"."
  Server yang dilepas selagi tidak terjangkau padahal ia kandidat promote yang
  belum terbukti selesai tidak disebut baca-saja. Halamannya menulis "Server
  ini dilepas sebagai replika ketika MySQL-nya tidak terjangkau dan promote ke
  server ini mungkin sudah terkirim tetapi belum terbukti selesai, jadi server
  ini mungkin sudah menjadi master yang bisa ditulisi. Periksa di server ini
  sebagai root MySQL: SHOW GLOBAL VARIABLES LIKE '%read_only'; Sebelum itu
  jangan buka kunci master lama <master lama>. Buka hanya sesudah Anda
  memastikan kandidat promote itu bukan master dan tidak akan menjadi master:
  MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya
  mati. Bila server ini tersambung dan ternyata
  masih replika, panel menyelesaikan pelepasannya."
  Bila server itu sudah tersambung lagi dan langkah pelepasannya gagal,
  biasanya karena agentnya menyimpan catatan promote, halamannya menulis
  "Server ini dilepas sebagai replika ketika MySQL-nya tidak terjangkau dan
  promote ke server ini mungkin sudah terkirim tetapi belum terbukti selesai,
  jadi server ini mungkin sudah menjadi master yang bisa ditulisi. Periksa di
  server ini sebagai root MySQL: SHOW GLOBAL VARIABLES LIKE '%read_only';
  Sebelum itu jangan buka kunci master lama <master lama>. Buka hanya sesudah
  Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi
  master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau
  host-nya mati. Percobaan terakhir panel gagal: <sebab>. Panel mencobanya lagi
  secara berkala, tetapi penolakan karena promote yang belum selesai tidak
  hilang sendiri. Pekerjaan promote itu tidak bisa diulangi lagi sejak server
  ini dilepas, jadi petunjuk agent soal halaman pekerjaan promote atau halaman
  replika tidak berlaku. Bila tulisan di server ini memang hendak dibuang:
  jalankan di server ini sudo dbpanel agent set-role quarantined, lalu Buat
  replika dari halaman master <master lama> dengan server ini sebagai tujuan,
  dan setujui di server ini dengan sudo dbpanel agent approve yang ditampilkan
  panel. Bila agent menolak karena server ini dipin mengikuti sumber lain,
  jalankan perintah sudo dbpanel agent set-source yang disebut penolakan itu,
  lalu ulangi. Bila server ini yang harus menjadi master: karantina dulu master
  lama <master lama> di servernya dengan sudo dbpanel agent set-role
  quarantined, juga selagi MySQL-nya mati; bila perintah itu tidak bisa
  dijalankan di sana, matikan server itu atau putuskan dari jaringan aplikasi,
  dan jangan nyalakan lagi sebelum siap menjalankannya. Sesudah itu di server
  ini, sebagai root MySQL, periksa dulu SHOW REPLICA STATUS: semua transaksi di
  Retrieved_Gtid_Set harus sudah ada di Executed_Gtid_Set. Bila belum, jalankan
  START REPLICA SQL_THREAD; dan tunggu sampai semuanya ada; bila tidak bisa,
  jangan jalankan RESET REPLICA ALL dan hubungi administrator MySQL. Baru
  sesudah itu STOP REPLICA; RESET REPLICA ALL; lalu jalankan sudo dbpanel agent
  set-role master dan sudo dbpanel agent unlock-master. Lewat jalan itu panel
  tidak tahu server ini sudah menjadi master: jangan jalankan "Promote darurat"
  dari halaman master lama."
  Dialog hapus server seperti itu menulis "Server ini mungkin sudah menjadi
  master yang bisa ditulisi: promote ke server ini mungkin sudah terkirim
  sebelum server ini dilepas. Menghapusnya dari panel tidak membuatnya
  baca-saja. Periksa di server itu sebagai root MySQL: SHOW GLOBAL VARIABLES
  LIKE '%read_only'; Siapa pun baru boleh membuka kunci master lama <master
  lama> sesudah Anda memastikan kandidat promote itu bukan master dan tidak
  akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu
  sendiri, atau host-nya mati. Bila sudah
  dipastikan server itu bukan master, untuk memakainya lagi di panel jalankan
  di server itu: sudo dbpanel agent set-role unassigned, lalu tambahkan
  servernya lagi."
  Bila server itu kemudian melaporkan pin master, tidak ada yang dikirim ke
  sana dan halamannya tetap menulis "Server ini sudah menjadi master: sesudah
  dilepas sebagai replika, agentnya melaporkan pin master. Jangan buka kunci
  master lama <master lama>, dan pastikan aplikasi hanya menulis ke satu
  server."
  Untuk kandidat seperti itu dialog Lepas replika menulis "Promote ke <server>
  mungkin sudah terkirim dan belum terbukti selesai, jadi server ini mungkin
  sudah menjadi master yang bisa ditulisi. Lepas replika tidak membuatnya
  baca-saja, dan bila MySQL-nya tidak terjangkau panel tidak bisa
  memeriksanya. Periksa di server ini sebagai root MySQL: SHOW GLOBAL VARIABLES
  LIKE '%read_only'; Siapa pun baru boleh membuka kunci master lama <master
  lama> sesudah Anda memastikan kandidat promote itu bukan master dan tidak
  akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu
  sendiri, atau host-nya mati. Akun replikasinya
  di master <master lama> dihapus."
- **Buka kunci master** (halaman master, saat **Terkunci**): ketik nama
  server. Pastikan hanya satu server yang menerima tulisan aplikasi.
- **Periksa sekarang** dan **Jangan ganggu**: lihat "Pemantauan" dan
  "Notifikasi Telegram".

#### Replika yang ditahan

Sesudah promote ke sebuah replika dibatalkan atau berakhir tanpa tuntas,
agent di server itu menahan replikasinya sampai ia membuktikan bahwa server
itu tidak memuat transaksi sendiri. Barisnya di panel berstatus **Ditahan
sesudah promote batal**, dan halaman replikanya menulis "Promote ke server
ini dibatalkan pada <waktu>. Sejak itu server ini tidak menerima data dari
master. Agent menahan replikasinya karena belum terbukti server ini tidak
memuat transaksi sendiri." disusul satu jalan keluar yang berlaku di keadaan
itu. Status ini membuka peringatan replikasi berhenti, seperti **Berhenti**
dan **Berhenti (di luar panel)**. Langkah demi langkahnya ada di panduan
"Replika yang ditahan sesudah promote batal" (bagian "Panduan" di bawah);
ini ringkasannya:

- Empat jalan keluar: "Jalan keluarnya: "Start replika". Agent
  membandingkan dulu isi server ini dengan master; bila berbeda ia menolak,
  dan jalannya "Resync ulang"."; "Master masih terkunci oleh promote itu.
  Selesaikan dulu di halaman pekerjaan promote <pekerjaan>."; "Master tidak
  tersambung. Bila master hidup lagi: "Start replika". Bila master memang
  mati: buka Promote darurat dari halaman master; halaman itu menunjukkan
  server mana yang bisa dipromosikan. Bila server ini yang dipromosikan,
  tulisan yang masuk ke master sejak <waktu> tidak ikut."; dan
  "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala:
  "Resync ulang". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa
  dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."
- **Start replika** berbukti: panel mengirim login pemeriksaan (`dbpanel_cek`)
  dan sandinya ke agent,
  dan agent hanya melepas tahanan bila server itu tidak memuat apa pun di
  luar masternya; kedua catatan (promote dan tahan) lalu dihapus dan panel
  menulis "Agent membuktikan server ini tidak memuat transaksi sendiri;
  replikasi dijalankan lagi." Bila tidak terbukti, agent menolak dan server
  tetap ditahan, dengan kalimatnya sendiri (diberi label sebagai teks
  agent): "server ini memuat transaksi yang tidak ada di master <master>
  (<himpunan>); replikasi tidak dijalankan dan server ini tetap ditahan. Isinya
  harus disalin ulang dari master: "Resync ulang" di halaman replika ini.
  Bila "Resync ulang" ditolak karena master masih terkunci oleh promote,
  selesaikan dulu pekerjaan promote itu"; atau "master <master> tidak bisa
  dibaca (<sebab>), jadi belum bisa dibuktikan server ini tidak memuat
  transaksi sendiri; replikasi tidak dijalankan dan server ini tetap
  ditahan. Coba lagi sesudah master itu terjangkau"; atau "set GTID server
  ini atau master <master> kosong atau tidak memuat GTID, jadi belum bisa
  dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak
  dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari
  master: "Resync ulang" di halaman replika ini"; atau, tanpa sumber replikasi
  yang dipin: "server ini ditahan dan tidak punya sumber replikasi yang
  dipin, jadi master untuk pembanding tidak bisa dipastikan; replikasi tidak
  dijalankan dan server ini tetap ditahan. Pin sumbernya dulu di server ini:
  sudo dbpanel agent set-source <host:port>, lalu tekan "Start replika"
  lagi"; atau bila server tidak terkunci penuh: "server ini tidak terkunci
  penuh (<keadaan>); replikasi tidak dijalankan. Tekan "Kunci kembali" di
  halaman replika ini dulu (bila tombol itu menunjuk ke pekerjaan promote,
  selesaikan di sana), lalu "Start replika" lagi"; atau selagi promote
  berjalan: "promote sedang berjalan di server ini; replikasi tidak
  dijalankan. Tunggu sampai pekerjaan promote itu berakhir, lalu tekan
  lagi".
- **Tidak ada jalan dari panel bila kata sandi replikasi yang tersimpan tidak
  bisa dibuka.** Panel lalu tidak mengirim **Start replika** dan menulis
  "Panel tidak bisa menyiapkan akun master yang dipakai agent untuk
  membandingkan server ini dengan master, jadi "Start replika" tidak dikirim
  dan server ini tetap ditahan. Pastikan agent master dan agent server ini
  tersambung, lalu tekan lagi. Bila server master belum punya sertifikat
  MySQL dari panel, jalankan dulu Pasang sertifikat MySQL di halaman server
  master. Bila tetap ditolak, "Resync ulang" juga tidak akan berjalan;
  penyebabnya tercatat di log layanan panel dan perlu ditangani administrator
  panel." Mengatur ulang akun itu dari panel belum dibangun; hanya
  administrator panel yang bisa memperbaikinya.
- **Membuang tulisan server yang ditahan lewat root.** Perintah pemuatan
  (**Resync ulang**, **Buat replika**, **Tambah database**, **Lepas
  database**) ditolak agent pada server yang ditahan supaya tulisannya tidak
  hilang: "server ini ditahan sesudah promote yang tidak tuntas (master lama
  <master>, sejak <waktu>) dan mungkin memuat tulisan sendiri, jadi perintah
  <perintah> ditolak supaya tulisan itu tidak hilang. Bila tulisan itu memang
  hendak dibuang dan server ini dimuat ulang dari masternya, jalankan di
  server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan
  dari panel dan setujui di server ini dengan perintah sudo dbpanel agent
  approve yang ditampilkan panel. Bila panel menolak pemuatan itu karena
  pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu".
  Pertanyaan yang dilihat root di server itu sesudah `set-role quarantined`
  adalah pertanyaan replika ke karantina, bukan pertanyaan server tanpa
  peran; untuk membatalkannya jalankan `sudo dbpanel agent set-role replica`.
  `set-role quarantined` **tidak** menghapus catatan promote maupun catatan
  tahan; keduanya dihapus oleh pemuatan yang selesai. Root yang membatalkan
  dengan `set-role replica` mendapat server yang sama seperti sebelumnya,
  masih ditahan. Selama server dipin karantina begini, halaman replikanya
  menulis "Promote ke server ini dibatalkan pada <waktu>, dan server ini
  sekarang dipin karantina di servernya. …" (kalimat lengkapnya ada di
  panduan), dan barisnya kembali "Ditahan sesudah promote batal" sesudah
  `set-role replica`.
- **Penolakan **Start replika** lain.** Bila panel tidak mengirim akun untuk
  membandingkan: "replikasi server ini ditahan sesudah promote yang
  dibatalkan, dan panel tidak mengirim akun untuk membandingkannya dengan
  master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server
  ini dengan "Resync ulang"". Bila konfigurasi replikasi sudah tidak ada:
  "server ini ditahan dan konfigurasi replikasinya sudah tidak ada;
  replikasi tidak bisa dijalankan. Salin ulang server ini dari master:
  "Resync ulang" di halaman replika ini".
- **Server yang menyimpan catatan promote yang belum selesai** (pemegang
  catatan itu belum tentu ditahan) menolak di agent-nya perintah pemuatan
  (**Resync ulang**, **Buat replika**, **Tambah database**, **Lepas
  database**), perintah yang mengatur atau menjalankan replikasi, **Lepas
  replika**, perubahan filter
  replikasi (**Lepas database** tanpa hapus data), mulai ulang MySQL dari
  panel (pada server berpin replika atau tanpa peran; pada server berpin
  master tidak), dan **Lepas** peran pada server tanpa peran: "server ini menyimpan catatan promote yang
  belum selesai (master lama <host:port>, sejak <waktu>): server ini mungkin
  sudah menerima tulis sebagai master baru, jadi perintah <perintah> ditolak
  supaya tulisan itu tidak hilang. Langkah berikutnya ada di halaman
  pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau
  digantikan, di halaman replika ini. Jangan jalankan sudo dbpanel agent
  set-role quarantined di server ini selama promote itu belum berakhir di
  panel: sesudahnya promote itu tidak bisa dituntaskan". Pada server tanpa
  peran (unassigned) kalimatnya: "server ini menyimpan catatan promote yang
  belum selesai (master lama <host:port>, sejak <waktu>): server ini mungkin
  sudah menerima tulis sebagai master baru, jadi perintah <perintah> ditolak
  supaya tulisan itu tidak hilang. Langkah berikutnya ada di halaman
  pekerjaan promote itu di panel. Jangan jalankan sudo dbpanel agent
  set-role quarantined di server ini selama promote itu belum berakhir di
  panel: sesudahnya promote itu tidak bisa dituntaskan". `releaseRole`
  ("Lepas") juga ditolak pada server tanpa peran yang memegang catatan
  promote. Bila catatan itu tidak bisa dibaca: "catatan promote di server
  ini tidak bisa dibaca (<sebab>): server ini mungkin sudah menerima tulis
  sebagai master baru dari promote yang belum selesai, jadi <perintah>
  ditolak supaya tulisan itu tidak hilang. Selama berkas <berkas> tidak
  terbaca, promote itu tidak bisa dituntaskan dan pemuatan tidak dijalankan.
  Periksa berkas itu di server ini (pemilik, izin, isinya); jangan
  menghapusnya. Bila tidak bisa dipulihkan, hubungi pengembang dbpanel".
- **Replika terkunci yang memegang catatan promote ditahan agent apa pun
  keadaan replikasinya** (kedua bendera ON dan tanpa permintaan promote),
  saat agent menyala dan di tiap putaran penjaga; di putaran itu
  replikasinya juga dihentikan. **Lepas replika** dengan pilihan **Lepas
  dan hentikan replikasi** pada server seperti itu ditolak agent, dan
  perintah lain yang menjalankan replikasi dijawab "replikasi server ini
  ditahan sesudah promote yang dibatalkan; perintah <perintah> tidak
  dijalankan. Jalan keluarnya ada di halaman replika ini di panel". Baris
  replikanya tetap **Ditahan sesudah promote batal**, juga sesudah **Resync
  ulang** yang ditolak. Sesudah **Lepas replika** pada server yang ditahan
  panel menulis "Replika dilepas. Agent di server ini masih menahan
  replikasinya sesudah promote yang dibatalkan; melepas replika tidak
  mengakhiri penahanan itu. Jalan keluarnya ada di halaman server ini."
  (atau, bila servernya dipin karantina: "Replika dilepas. Di servernya,
  server ini masih dipin karantina dan memuat catatan penahanan dari promote
  yang dibatalkan. Untuk memakainya lagi sebagai replika: "Buat replika"
  dari halaman master, dengan server ini sebagai tujuan; isinya dibuang lalu
  disalin ulang dari master (hanya database yang dipilih untuk replika ini), dan disetujui di server ini dengan perintah
  sudo dbpanel agent approve yang ditampilkan panel. Untuk membatalkan
  karantina itu: sudo dbpanel agent set-role replica di server ini;
  sesudahnya server ini kembali ditahan dan halaman server ini menunjukkan
  jalan keluarnya."). Dialog **Resync ulang** server yang ditahan menulis
  "Server ini memuat <angka> transaksi yang tidak ada di master; Resync
  menghapusnya." (atau "Server ini mungkin memuat transaksi yang tidak ada
  di master; Resync menghapusnya." bila angkanya tidak bisa dihitung).
- **Sesudah agent diperbarui.** Tiap replika terkunci yang masih menyimpan
  catatan promote lama dihentikan replikasinya dalam satu putaran penjaga
  dan tampil "Ditahan sesudah promote batal"; jalan keluarnya **Start
  replika** di halaman replikanya, yang melepasnya bila server itu tidak
  memuat apa pun di luar masternya.
- Promote terencana menolak replika yang ditahan sebagai kandidat: "Ditahan
  sesudah promote batal: tekan "Start replika" di halaman replikanya dulu",
  atau bila jalan keluarnya bukan **Start replika**: "Ditahan sesudah promote
  batal: jalan keluarnya ada di halaman replikanya". Bila ada replika lain
  yang terdaftar dan layak, layar promote darurat menulis di baris server itu "Ditahan sesudah
  promote batal, dan replika <server> masih terdaftar di panel dan bisa
  memuat data yang lebih baru. Promosikan replika itu; bila belum bisa,
  alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa
  diperbaiki, lepaskan dulu dari panel dengan "Lepas replika" di halamannya,
  lalu buka halaman ini lagi." Server yang ditahan boleh dipromosikan darurat
  hanya bila tidak ada replika lain yang terdaftar: "Server ini ditahan sejak
  <waktu> dan tidak menerima data dari master sejak itu: semua tulisan ke
  master sesudahnya tidak ikut. Ia boleh dipromosikan karena tidak ada
  replika lain yang terdaftar di panel." dan "Server ini memuat <angka>
  transaksi yang tidak ada di master; transaksi itu menjadi bagian master
  baru."
- Server yang ditahan tetapi tidak terdaftar sebagai replika di panel:
  halaman servernya menulis "Agent di server ini menahan replikasinya sejak
  promote yang dibatalkan pada <waktu>, dan server ini tidak terdaftar
  sebagai replika di panel. Untuk memakainya lagi sebagai replika: "Buat
  replika" dari halaman master, dengan server ini sebagai tujuan; isinya
  disalin ulang dari master (hanya database yang dipilih untuk replika ini). Bila agent menolak karena server ini dipin ke
  master lain, jalankan dulu di server ini perintah set-source yang disebut
  penolakan itu, lalu ulangi. Bila master mati dan server ini harus menggantikannya: Promote darurat tidak bisa memilih server yang tidak terdaftar sebagai replika, jadi hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master, jadi promote itu bisa menghasilkan master kedua yang ikut menerima tulisan. Untuk replika lain milik master lama panel tidak punya langkah di keadaan ini: hubungi administrator MySQL. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."

## Promote

Promote menjadikan salah satu replika master baru. Buka halaman master dan
tekan **Promote…**: panel membuka layar pertimbangan, dan dari situ juga
memilih jenisnya sendiri. Anda tidak memilih jenis promote; layar
menjelaskan kenapa jenis itu yang tersedia.

**Jangan jalankan panel di server master.** Bila server master mati,
panel ikut mati dan promote darurat tidak bisa dilakukan dari panel. Selama
panel berjalan di server master, halaman master dan layar promote
menampilkan peringatan tetap "Panel berjalan di server ini; bila server ini
mati, promote darurat tidak bisa dilakukan dari panel". Panel boleh berjalan
di salah satu replika, dan replika itu boleh dipilih menjadi master baru.

### Promote terencana dan darurat

- **Terencana (master hidup):** master berstatus Sehat atau Terkunci.
  Panel mengunci master (`super_read_only` dan `read_only` dengan `SET
  PERSIST`, bertahan saat MySQL restart), menunggu replika terpilih
  menerapkan semua transaksinya (paling lama 10 menit), menjadikannya
  master baru, lalu mengkarantina master lama. Aplikasi tidak bisa menulis
  sejak master dikunci sampai alamatnya diganti di tiap aplikasi. Bila
  replika gagal menyusul, panel meminta agent master membuka kuncinya lagi
  dan tidak ada yang berubah; bila itu gagal, lihat "Buka kunci promote" di
  bawah.
- **Darurat (master tidak terjangkau):** master Diduga tumbang, Tidak
  terjangkau, atau agent-nya offline. Replika terpilih dijadikan master
  dengan transaksi yang sudah diterimanya: relay log yang sudah sampai
  diterapkan dulu (paling lama 10 menit), jadi tidak dibuang. Agent
  replika memeriksa sendiri bahwa master memang tidak menjawab (tiga kali
  coba dalam sekitar 30 detik, dan sekali lagi tepat sebelum tulis
  dibuka); bila master ternyata menjawab, terkunci atau tidak, promote
  ditolak dan replika dibiarkan seperti semula: master yang hidup bukan
  keadaan darurat. Konfirmasi meminta kata sandi dan nama master lama.

Sesudah promote darurat selagi master lama tidak tersambung, karantinanya
menunggu. Begitu server itu kembali, panel langsung menguncinya; memang
begitu dirancang. Bila kelak master baru rusak dan Anda memutuskan memakai
server lama lagi, jalankan dulu di server lama itu: `sudo dbpanel agent
set-role master`. Tanpa perintah itu, panel menguncinya begitu master baru
kembali.

Promote, terencana maupun darurat, memeriksa dulu apakah ada backup yang
memegang kunci backup MySQL di replika yang akan menjadi master (`LOCK
INSTANCE FOR BACKUP`, misalnya XtraBackup). Bila ada, atau pada promote
terencana pemeriksaannya gagal, promote dibatalkan sebelum master dikunci
(pada promote darurat, pemeriksaan yang gagal hanya memberi peringatan di
log pekerjaan dan promote dilanjutkan); tunggu backup itu selesai, atau
minta pemiliknya menghentikannya, lalu jalankan promote lagi. Bila backup
baru mulai sesudah pemeriksaan itu, agent replika menolak sebelum tulis
dibuka. Hanya bila backup mulai sesudah master lama diklaim, master itu
tetap baca-saja: tunggu backup selesai lalu tekan **Ulangi dari tahap ini**,
atau, sesudah memastikan replika itu tidak menjadi master, root menjalankan
`sudo dbpanel agent unlock-master` di master lama. MySQL replika yang tidak
mencatat kunci itu (performance_schema mati, atau instrumen
wait/lock/metadata/sql/mdl atau consumer global_instrumentation di dalamnya
mati) tidak bisa diperiksa: promote tetap dilanjutkan dengan peringatan di
log pekerjaan, jadi pastikan sendiri tidak ada backup yang berjalan di
replika itu. Bila ternyata ada, agent replika tidak bisa menolaknya sebelum
waktunya: promote gagal di `STOP REPLICA`, pada promote terencana sesudah
master lama diklaim, sehingga master lama tetap baca-saja. Jalan keluarnya:
tunggu backup itu selesai lalu tuntaskan promote dari halaman pekerjaannya
(**Ulangi dari tahap ini**, atau **Teruskan promote** bila itu yang
tersedia), atau, sesudah memastikan replika itu tidak menjadi master, root
menjalankan `sudo dbpanel agent unlock-master` di master lama; bila replika
itu memuat transaksi sendiri, transaksi itu tidak ikut ke master lama. Pada
promote darurat, jalankan promote lagi sesudah backup selesai.

Sebelum promote, panel membaca langsung setiap replika lain di topologi
itu (paling lama 10 detik). Replika lain yang bisa ditulis mungkin sudah
menjadi master, jadi promote ditolak, juga promote darurat: "Replika
<server> melaporkan bisa ditulis (super_read_only mati), jadi mungkin sudah
menjadi master; promote ditolak, juga promote darurat. …" (atau "Replika
<server> terakhir melaporkan bisa ditulis dan sekarang tidak menjawab, …"
bila replika itu tidak menjawab). Kalimatnya menyebut jalan keluarnya:
kunci lagi replika itu di halamannya, atau lepas dengan **Lepas replika**.
**Promote terencana kini juga menolak bila ada replika lain yang tidak bisa
dibaca:** "Replika <server> tidak bisa dibaca sekarang, jadi panel tidak
bisa memastikan ia masih baca-saja; promote terencana ditolak. Sambungkan
agent replika itu, atau lepas dengan Lepas replika, lalu buka halaman ini
lagi." Promote darurat tidak ditolak karena itu; layarnya menyebut replika
yang tidak terbaca ("Replika berikut tidak bisa dibaca sekarang; panel
memakai laporan terakhirnya (baca-saja), atau tidak punya laporan sama
sekali: <server>.").

Promote darurat juga ditolak bila ada server terdaftar yang terikat pada
topologi itu tetapi di luar topologi mana pun: laporan terbarunya (masih hidup,
tidak basi) menyebut pin master, MySQL-nya bisa ditulis, dan kumpulan GTID yang
sudah dijalankannya memuat transaksi dari master topologi itu. Server uuid
master yang dipakai adalah uuid terakhir yang pernah dilaporkan agent master:
panel menyimpannya, juga melewati laporan yang dikirim saat MySQL-nya tidak
menjawab (laporan itu tanpa uuid) dan melewati restart panel. Bila master tidak
pernah melaporkan uuid, panel memakai uuid sumber yang tercatat di kumpulan GTID
yang sudah diterima replika terdaftar topologi itu (laporan terakhir
masing-masing). Uuid yang bentuknya bukan uuid diabaikan.
Contohnya master yang dibuat root dengan tangan: "Server <server> terdaftar di
panel tetapi bukan master atau replika topologi mana pun, melaporkan dirinya
master (pin master) dan bisa ditulis, dan memuat transaksi dari master topologi
ini, … promote darurat ditolak agar tidak ada dua master yang bisa ditulis. …"
Kalimatnya menyebut jalannya: bila server itu memang master baru, jangan promote
dan minta administrator MySQL memindahkan replikanya (panel tidak punya langkah
untuk itu); bila bukan dan tidak seharusnya terdaftar, **Hapus server** di
halaman server itu (server itu keluar dari panel, panel meminta agent-nya
melepas pin perannya, dan MySQL-nya tidak diubah), atau bila Anda root di sana
`sudo dbpanel agent set-role unassigned`, yang melepas pin (sumbernya
dicatat dulu, supaya `set-role master` kelak menyebutnya). Kedua jalan
itu tidak mengunci MySQL: server itu tetap bisa ditulis dan server tanpa pin
boleh disiapkan ulang oleh panel (sesudah Hapus server: bila didaftarkan lagi),
termasuk membuang semua datanya, jadi jangan pakai keduanya di master yang
dipakai aplikasi. Server tanpa transaksi master itu, master topologi lain, master
lama topologi mana pun, server berperan karantina, laporan basi, agent offline,
dan agent yang tidak melaporkan pin tidak menolak. Ulangi dan "Teruskan" dari
promote darurat yang sudah dikirim melewati pemeriksaan yang sama.

Daftar koneksi di layar alih (juga yang dimuat ulang tiap 15 detik) dan daftar
berkas data tertinggal di master lama dibaca satu per server: bila bacaan yang
sama masih berjalan, halaman menulis "Daftar koneksi sedang dibaca oleh permintaan
lain; muat ulang sebentar lagi." (atau "Daftar berkas data tertinggal sedang
dibaca oleh permintaan lain; …") dan tidak memanggil agent lagi. Panggilannya
terlepas dari permintaan: browser yang ditutup tidak melepas kunci selama agent
masih mengerjakannya. Unduhan berkas tidak terpotong oleh tampilan lain karena
membaca dengan kunci tersendiri.

Halaman Promote (dan halaman yang muncul kembali bila formulirnya ditolak
sebelum kata sandi diminta) membaca agent replika dan master satu kali per
master: tampilan yang datang selagi bacaan itu berjalan menunggu hasilnya, dan
tampilan dalam 5 detik sesudahnya memakai hasil yang sama. Bacaan itu terlepas
dari permintaan, dengan batas waktunya sendiri. Tombol Promote sesudah kata sandi
selalu membaca ulang semuanya.

Bila master menjawab dari replika tetapi agent master tidak bisa dipulihkan,
promote darurat tidak bisa dipakai: pulihkan agent master lalu jalankan
promote terencana. Master yang dikunci dengan `sudo dbpanel agent
lock-master` dibuka dengan `sudo dbpanel agent unlock-master` di server
master (lihat "Peran dan sumber yang dipin"). Master yang terkunci oleh
promote terencana yang perintah promote-nya belum dikirim ke kandidat
dibuka dengan **Buka kunci promote** (di bawah). Bila perintah itu sudah
dikirim, atau promote masih berjalan, jalannya lain: lihat "Selama kunci
promote belum terbukti dibuka" di bawah.

#### Buka kunci promote

Bila promote terencana gagal atau dibatalkan sebelum perintah promote
dikirim ke kandidat, dan panel belum bisa memastikan kunci master sudah
dibuka (misalnya agent master atau agent kandidat terputus), halaman
pekerjaan itu menampilkan "Master <server> mungkin masih terkunci oleh
promote ini. Tombol di bawah meminta agent master membuka kuncinya; agent
memeriksa dulu bahwa kandidat masih replika." dengan tombol **Buka kunci
promote**. Tombol yang sama ada di halaman master, di samping **Buka kunci
master**, selama statusnya **Terkunci** dan panel masih mencatat kunci
promote terencana yang perintah promote-nya belum dikirim. Tombol ini tidak meminta kata
sandi dan tidak memeriksa daftar **Prasyarat**: ia hanya mengembalikan
tulisan ke master, dan agent master yang memeriksa. Setiap tekanan
dicatat di **Audit**. Hasilnya:

- "Kunci promote di master <server> dibuka; aplikasi bisa menulis lagi."
- "Master <server> tidak sedang dikunci untuk promote; tidak ada yang
  dibuka. Bila master masih berstatus "Terkunci", sebabnya lain: tekan
  "Buka kunci master"."
- Agent master menolak (kandidat baca-saja tetapi tidak semua replika
  terbaca, kandidat tidak terbaca, dan sebagainya): "Agent master <server>
  tidak membuka kunci. <pesan agent>. Jangan Resync kandidat selama master
  masih terkunci. Bila Anda yakin kandidat tidak dipromosikan dan tidak ada
  replika lain yang sudah menjadi master, buka di server master: sudo
  dbpanel agent unlock-master". Perintah itu bertanya dulu (lihat "Peran
  dan sumber yang dipin"); jalankan hanya bila syarat dalam kalimat itu
  benar.
- Kandidat terbaca bisa ditulis: "… Kandidat <server> terbaca bisa ditulis
  dan mungkin sudah menjadi master: jangan buka master ini. Periksa
  kandidat itu dulu. Bila ia memang bukan master, kunci lagi di halaman
  replikanya, lalu tekan tombol ini lagi."
- Agent master tidak tersambung: "Agent master <server> tidak tersambung,
  jadi panel tidak bisa membuka kuncinya. Sambungkan agent itu lalu tekan
  lagi. …" dengan larangan Resync dan perintah `unlock-master` yang sama.

Tombol ini ditolak bila perintah promote pekerjaan itu sudah dikirim ke
kandidat ("Perintah promote pekerjaan ini sudah dikirim ke kandidat, jadi
kunci promote tidak dibuka dari panel. Tekan "Ulangi dari tahap ini" pada
pekerjaan ini; panel memeriksa kandidat dulu."), dan bila topologi itu
sudah promote lagi sesudahnya ("Kunci promote ini tidak dibuka dari panel:
topologi ini sudah promote lagi sejak pekerjaan ini, atau server itu bukan
lagi masternya. …"; bila promote yang lebih baru belum tuntas: "… Selesaikan
dulu pekerjaan promote <pekerjaan>.").

**Kandidat yang memuat transaksinya sendiri.** Bila promote terencana gagal
atau dibatalkan sebelum perintah promote dikirim, master masih terkunci, dan
kandidat ternyata terkunci penuh sambil memuat transaksi yang tidak ada di
master, master tetap terkunci: membukanya begitu saja bisa membuat dua
server berisi data yang berbeda. **Buka kunci promote** tidak membuka apa
pun dan menjawab "Kunci master tidak dibuka: kandidat <server> memuat
transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah
tenggat kunci. Pilihannya ada di halaman pekerjaan ini." Halaman pekerjaan
lalu menampilkan kotak pilihan yang ditulis dari pembacaan langsung kedua
server: "Master <server> tetap terkunci: kandidat <server> memuat <angka>
transaksi yang tidak ada di master. Panel tidak memilih sendiri dan tidak
mengubah apa pun." disusul salah satu kalimat bukti: "<kandidat> sudah
memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka
master" meninggalkan transaksi itu di <kandidat>." atau "<kandidat> belum
memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka
master" meninggalkan transaksi itu di <kandidat>. Bila transaksi itu mungkin
diperlukan, hubungi administrator MySQL sebelum memilih." Tindakannya:

- **Buka master <master>; tinggalkan transaksi <kandidat>** meminta kata
  sandi panel dan satu centang ("Saya mengerti <angka> transaksi itu tidak
  ada di master."). Dialognya: "Buka master <master> lagi? Aplikasi bisa
  menulis ke sana lagi. <angka> transaksi yang hanya ada di <kandidat> tidak
  ikut ke master: tetap tersimpan di <kandidat> sampai server itu di-Resync.
  Sesudah master dibuka, promote ke <kandidat> tidak bisa lagi dituntaskan,
  dan replikasinya ditahan." Agent kandidat menahan servernya lebih dulu
  (mengunci dan menghentikan replikasi), lalu agent master membuka kunci
  hanya untuk himpunan transaksi yang persis sama dengan yang Anda setujui.
  Log pekerjaan menulis "Kunci master <master> dibuka atas pilihan
  <operator>. <angka> transaksi yang hanya ada di <kandidat> tidak ikut ke
  master dan tetap tersimpan di sana; replikasi <kandidat> ditahan. Langkah
  berikutnya untuk <kandidat> ada di halaman replikanya." Kandidat itu lalu
  berbaris "Ditahan sesudah promote batal" (lihat "Replika yang ditahan").
- **Teruskan promote ke <kandidat>**, hanya bila kandidat sudah memuat semua
  isi master. Panel menilai lagi penolakan awal dan daftar **Prasyarat**, dan
  meminta kata sandi serta centang cadangan bila perlu, seperti saat
  memulai promote terencana. Dialognya: "Teruskan promote ke <kandidat>?
  <kandidat> menjadi master beserta <angka> transaksinya sendiri; <master>
  menjadi master lama. Tidak ada data yang ditinggalkan." Log pekerjaan:
  "Promote diteruskan atas pilihan <operator>: <kandidat> menjadi master
  beserta <angka> transaksinya sendiri, dengan kunci master <master>
  sebagaimana adanya (tanpa mengunci lagi dan tanpa menunggu replika)."
  dan langkah yang tidak perlu ditulis "dilewati: master sudah terkunci dan
  kandidat sudah memuat semua isi master".

Bila centang belum diberi: "Centang kotak persetujuan di bawah tombol "Buka
master" untuk melanjutkan." Bila isi kandidat berubah sesudah kotak dibuka:
"Kandidat <server> sesudah ditahan memuat <angka> transaksi yang tidak ada
di master, bukan <angka> yang Anda setujui. Master <server> tidak dibuka dan
<kandidat> tetap ditahan. Kotak keputusan dengan angka yang baru masih
berlaku: muat ulang halaman pekerjaan ini." (atau "Kandidat <server> sesudah
ditahan tidak lagi memuat transaksi yang tidak ada di master (tadi <angka>
yang Anda setujui). Master <server> tidak dibuka dan <kandidat> tetap
ditahan. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di
sana."); agent kandidat memakai kalimat "isi kandidat <server> berubah sejak
tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka.
Buka pekerjaan promote itu lagi dan periksa angkanya", dan "set GTID
kandidat yang disetujui tidak sah; kunci tidak dibuka". Bila keadaan kotak
sudah berubah: "Keadaan yang ditunjukkan kotak keputusan ini tidak terbaca
atau sudah berubah, jadi master <server> tidak dibuka dan tidak ada yang
berubah. Muat ulang halaman pekerjaan ini." Bila agent kandidat menolak
menahan servernya: "server ini tidak ditahan: <sebab>", misalnya "pekerjaan
promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan
lagi" atau "server ini dipin sebagai <peran>, bukan replika"; master tidak
dibuka. Bila sesi lain memegang kunci di MySQL kandidat: "sesi lain di
MySQL server ini memegang kunci, jadi penguncian server ini menunggu <angka>
detik lalu dibatalkan. Replikasi server ini sudah dihentikan. Tunggu sampai
sesi itu berakhir (misalnya cadangan) lalu tekan lagi, atau minta
administrator MySQL mengakhiri sesi itu"; atau "replikasi server ini belum
berhenti: perintah berhentinya menunggu sesi lain di MySQL server ini yang
memegang kunci (misalnya cadangan), dan sesudah <angka> detik tidak ditunggu
lagi. Perintah itu tetap menunggu di server ini dan selesai sendiri begitu
sesi itu berakhir; sebelum itu, penekanan lagi dijawab bahwa tanda pembuka
tulis masih dipegang. Tunggu sampai sesi itu berakhir lalu tekan lagi, atau
minta administrator MySQL mengakhiri sesi itu". Bila agent master tidak
membuka sesudah kandidat ditahan: "Master <server> tetap terkunci dan
<kandidat> tetap ditahan. Pilihan di halaman ini masih berlaku." Bila agent
kandidat tidak menjawab perintah menahan: "Agent kandidat <server> tidak
memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu
sudah ditahan. Master <server> tidak dibuka. Pilihan di halaman ini masih
berlaku. Tekan "Buka master" lagi; bila berulang, mungkin ada sesi lain di
MySQL kandidat yang memegang kunci tabel (misalnya cadangan): tunggu sampai
sesi itu berakhir. Atau hubungi administrator MySQL: master dibuka di
servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan
transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja
di servernya sendiri." Bila agent master yang tidak menjawab: "Agent master
<server> tidak menjawab, jadi panel tidak tahu apakah master itu sudah
dibuka. <kandidat> tetap ditahan. Sambungkan agent itu bila terputus lalu
tekan "Buka master" lagi di halaman ini; bila master sudah terbuka, tekanan
itu mencatatnya sebagai terbuka dan kotak ini hilang." disusul kalimat
administrator MySQL yang sama. Tekanan yang mengikuti penahanan yang tidak
terjawab mendapat kalimat agent, lalu "Penahanan dari penekanan sebelumnya
tidak dijawab dan mungkin masih berjalan di kandidat. Master <server> tidak
dibuka. Pilihan di halaman ini masih berlaku." dan petunjuk yang sama. Bila agent kandidat atau master
terlalu lama untuk perintah ini: "Kandidat <server> memuat transaksi yang
tidak ada di master, dan agent <server> terlalu lama untuk membuka master
dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi
administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent
unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak
diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri." Bila
keadaan kotak itu tidak terbaca (misalnya sesudah panel dimulai ulang),
halaman master dan kalimat penolakan lain menunjuk ke pekerjaan itu dengan
"Buka pekerjaan promote <pekerjaan>: tindakan yang tersedia ada di sana."

**Selama kunci promote belum terbukti dibuka:**

- **Ulangi dari tahap ini** pada promote itu ditolak: "Master <server>
  mungkin masih terkunci oleh promote ini. Tekan "Buka kunci promote" dulu;
  sesudah kuncinya terbuka, "Ulangi dari tahap ini" tersedia lagi."
- Promote terencana baru dari master itu ditolak: "Master <server> masih
  terkunci, atau kunci promote terencana sebelumnya belum terbukti dibuka.
  Tekan "Buka kunci promote" pada pekerjaan promote <pekerjaan> dulu, lalu
  mulai promote ini lagi." Master yang terbaca **Terkunci** tanpa promote
  seperti itu: "Master <server> masih terkunci. Buka kuncinya dulu dengan
  "Buka kunci master" di halaman master, lalu mulai promote ini lagi." Bila
  kunci sewanya sudah dilepas: "Master <server> masih terkunci oleh kunci
  promote yang tidak bisa dibuka dari panel. Bila master masih terkunci, buka
  di server master: sudo dbpanel agent unlock-master, hanya sesudah Anda
  memastikan kandidat promote itu bukan master dan tidak akan menjadi master:
  MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya
  mati."
- **Resync ulang**, **Buat replika**, **Tambah database**, dan **Lepas
  database** yang menghapus datanya di topologi itu, juga **Ulangi**
  pekerjaan-pekerjaan itu, ditolak: "Master <server> mungkin masih terkunci
  oleh promote terencana sebelumnya. <tindakan> tidak dijalankan selama itu:
  memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci
  master bisa mengkarantina master. Tekan "Buka kunci promote" pada
  pekerjaan promote <pekerjaan> dulu." **Jangan Resync kandidat selama
  master masih terkunci.**
- Kalimat penolakan di atas berakhir lain menurut keadaan pekerjaannya.
  Perintah promote sudah dikirim ke kandidat: tombol **Buka kunci promote**
  ditolak untuk pekerjaan itu, jadi kalimatnya menyuruh **Ulangi dari tahap
  ini**. Untuk promote terencana baru: "Master <server> masih terkunci, atau
  kunci promote terencana sebelumnya belum terbukti dibuka. Buka pekerjaan
  promote <pekerjaan> dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu
  berhasil atau digagalkan, lalu periksa lagi halaman master sebelum memulai
  promote." Untuk **Resync ulang** dan kawan-kawannya: "Master <server>
  mungkin masih terkunci oleh promote terencana sebelumnya yang sudah
  dikirim ke kandidat. <tindakan> tidak dijalankan selama itu: memuat data
  membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa
  mengkarantina master. Buka pekerjaan promote <pekerjaan> dan tekan
  "Ulangi dari tahap ini": panel membaca kandidat lebih dulu."
- Perintah promote sudah dikirim dan pekerjaannya sudah digantikan sehingga
  tidak bisa diulangi lagi: promote terencana baru ditolak dengan "Master
  <server> mungkin masih terkunci oleh promote terencana sebelumnya
  (pekerjaan <pekerjaan>) yang sudah dikirim ke kandidat dan tidak bisa
  diulangi lagi. Bila master masih terkunci, buka di server master: sudo
  dbpanel agent unlock-master, hanya sesudah Anda memastikan kandidat
  promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca
  baca-saja di server kandidat itu sendiri, atau host-nya mati. Promote ini
  baru bisa dimulai sesudah master tidak terkunci lagi dan tenggat kuncinya
  lewat (<waktu>)."; **Resync ulang** dan kawan-kawannya dengan kalimat yang
  sama, berkepala "… tidak dijalankan selama itu: memuat data membuat
  replika bisa ditulis sebentar, dan penjaga kunci master bisa mengkarantina
  master." dan berekor "<tindakan> baru bisa dijalankan sesudah master tidak
  terkunci lagi dan tenggat kuncinya lewat (<waktu>)." Di halaman master
  tidak ada tombol untuk membuka kunci itu: "Promote ke kandidat <server>
  sudah dikirim, tetapi pekerjaannya tidak bisa diulangi lagi, jadi panel
  tidak punya tombol untuk membuka kunci master ini."
- Pekerjaan promote yang belum dikirim sedang menampilkan kotak pilihan
  (kandidat memuat transaksi yang tidak ada di master; lihat "Kandidat
  yang memuat transaksinya sendiri" di atas): kalimat
  penolakan tidak menyuruh menekan **Buka kunci promote**, tetapi berakhir
  "Buka pekerjaan promote <pekerjaan> dan pilih salah satu tindakan di sana
  dulu." Bila keadaan pekerjaan itu belum pernah terbaca atau dicatat
  (misalnya sesudah panel dimulai ulang), bila MySQL master tidak terbaca,
  atau bila kunci sewa master sudah dilepas, akhirnya "Buka pekerjaan promote
  <pekerjaan>: tindakan yang tersedia ada di sana."
- Promote darurat ditolak sampai tenggat kunci itu lewat ditambah tenggang
  60 detik penjaga kunci; pesannya menyebut jam mulai bisanya dan diakhiri
  "Sebelum itu, buka pekerjaan promote terencana <pekerjaan>: tindakan yang
  tersedia ada di sana. Begitu panel mencatat kunci itu terbuka, promote
  darurat bisa langsung dijalankan."

**Memuat data ke kandidat promote yang belum tuntas.** Sesudah perintah
promote dikirim, kandidat mungkin sudah menerima tulisan sendiri sebagai
master baru. Karena itu **Resync ulang**, **Buat replika**, **Tambah
database**, **Lepas database** (juga **Lepas database** tanpa menghapus
datanya, yang menghentikan replikasi dan menulis ulang filter di sana), dan
**Ulangi** pekerjaan-pekerjaan itu ditolak pada kandidat itu, oleh panel dan
oleh agent kandidat sendiri. Selama promote bisa diulangi: "Server ini
kandidat promote (pekerjaan <pekerjaan>) yang sudah dikirim dan belum
tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru.
<tindakan> ditolak agar tulisan itu tidak hilang. Buka pekerjaan itu dan
tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau
digagalkan; bila halaman itu menampilkan pilihan, pilih di sana." Bila
pekerjaan promote itu sudah digantikan dan tidak bisa diulangi lagi:
"Server ini kandidat promote (pekerjaan <pekerjaan>) yang sudah dikirim dan
tidak pernah tuntas, dan mungkin sudah menerima tulisan sendiri sebagai
master baru. <tindakan> ditolak agar tulisan itu tidak hilang. Promote itu
tidak bisa diulangi lagi. Bila tulisan di server itu memang hendak dibuang:
bila ia masih bisa ditulis, tekan "Kunci kembali" di halaman replikanya;
lalu jalankan di server itu sudo dbpanel agent set-role quarantined, ulangi
<tindakan> dari panel, dan setujui di server itu dengan perintah sudo
dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak
karena server itu masih dipin mengikuti master lama, jalankan di server itu
perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan
alamat master sekarang, lalu ulangi." Jalan root itu membuang tulisan
kandidat dengan sengaja; lakukan hanya bila tulisan itu memang tidak
diperlukan. **Kunci kembali** pada kandidat yang masih bisa ditulis
(`read_only` OFF) dari promote yang belum tuntas ditolak: "Server ini
kandidat promote <pekerjaan> yang belum tuntas. Menguncinya dari sini bisa
berarti tidak ada server yang menerima tulisan. Buka pekerjaan promote itu;
langkah berikutnya ada di sana."

Panel juga menganggap kunci terbuka begitu laporan master sesudah tenggat
kunci menunjukkan `read_only` dan `super_read_only` keduanya OFF (penjaga
kunci agent master membukanya sendiri). `sudo dbpanel agent unlock-master`
di server master tidak memberi tahu panel secara langsung; panel melihatnya
dari laporan berikutnya itu.

#### Bila promote gagal

Bagian ini mengumpulkan penolakan dan batas yang dilihat operator ketika
sebuah promote berhenti di tengah. Teks agent muncul di log pekerjaan atau
di kalimat penolakan panel, diberi label sebagai teks agent; panel tidak
memilih jalan dari isinya.

**Tanda "sedang membuka tulis" dan "sedang membuka kunci".** Agent memakai
tanda di MySQL (satu sambungan memegangnya) supaya dua perintah tidak
membuka server yang sama bersamaan. Bila tanda itu dipegang sambungan lain,
agent menolak dan tidak ada yang dibuka. Nomor sambungan (id) yang tidak bisa
dibaca ditulis "tidak diketahui":

- Di kandidat: "tanda "sedang membuka tulis" di MySQL server ini dipegang
  sambungan lain (id <nomor>): perintah pembuka tulis dari promote
  sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu;
  tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini."
  **Jangan mulai ulang MySQL selagi cadangan sedang berjalan di server itu**:
  mulai ulang memutus semua sambungan, juga yang menjalankan cadangan. Tunggu
  cadangan itu selesai, lalu mulai ulang bila tanda itu belum lepas. Bila tanda
  ditemukan dipegang sesudah tulis terbuka: "tanda "sedang membuka tulis" di
  MySQL server ini dipegang sambungan lain (id <nomor>), jadi perintah
  pembuka tulis berikutnya tidak dikirim" dengan kalimat "Bila tanda itu
  tidak kunjung lepas, mulai ulang MySQL di server ini (semua sambungan
  berakhir)"; sesudah mulai ulang, promote bisa dijalankan lagi untuk
  menyelesaikannya.
- Di master lama: "tanda "sedang membuka kunci" di MySQL master lama
  <host:port> sedang dipegang (sambungan id <nomor>): agent master sedang
  membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak
  dibuka di server ini."
- Di master, saat panel meminta membukanya (`mysql.setReadOnly`): "tanda
  "sedang membuka kunci" di MySQL server ini dipegang sambungan lain (id
  <nomor>): agent sedang membuka kunci promote-nya sendiri, atau sambungan
  lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila
  tetap ditolak, jalankan di server ini: sudo dbpanel agent unlock-master".
  `unlock-master` bertanya lebih dulu bila tandanya masih dipegang (lihat
  "Peran dan sumber yang dipin"), jadi jalan keluar itu tetap ada.
- Di agent master, saat membuka kunci: "tanda buka-kunci di MySQL master ini
  dipegang sambungan lain (id <nomor>); kunci tidak dibuka" dan "kunci
  promosi berubah selagi diperiksa; kunci tidak dibuka". Kandidat atau replika
  yang sedang membuka tulis: "kandidat <host:port> (dibaca di <waktu>)
  sedang membuka tulis, atau sambungan lain di MySQL-nya memegang tanda itu
  (id <nomor>); kunci tidak dibuka" (untuk replika: "replika <host:port> …").
  Bila server yang menjawab di alamat kandidat bukan kandidat yang dicatat
  saat kunci dipasang: "server di alamat kandidat ber-server_uuid <uuid>,
  bukan <uuid> yang tercatat saat kunci dipasang", dan alasan kunci
  dipertahankan berawal "kandidat tidak ditemukan di alamatnya: ".
- Panel: **Buka kunci promote** ditolak selagi promote masih berjalan di
  kandidat: "Promote masih berjalan di kandidat <server>: jangan buka master
  ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi. Bila
  sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu
  tekan lagi." (juga di sini: jangan mulai ulang selagi cadangan berjalan di
  server kandidat itu.)

**Pengaman agar replikasi tidak jalan sendiri (`skip_replica_start`).**
Selama sebuah server memegang catatan promote atau catatan tahan, agent
menyimpan `skip_replica_start` di MySQL-nya, jadi replikasinya tidak berjalan
sendiri sesudah MySQL atau host menyala ulang. Agent melepasnya sendiri
sesudah catatan itu hilang (pada server berpin master: sesudah kanal
replikasinya tidak ada). Nilai yang disimpan operator sendiri sebelum agent
memasangnya tidak disentuh; nilai yang disimpan operator sesudahnya ikut
terhapus saat agent melepas. Bila agent tidak bisa memasangnya, promote
berhenti sebelum tulis dibuka dengan "pengaman agar replikasi server ini tidak
berjalan sendiri saat MySQL dinyalakan ulang (skip_replica_start) tidak bisa
dipasang: <sebab>; tulis belum dibuka", disusul langkah menurut sebabnya.
Sebabnya salah satu dari: "berkas pengaman tidak bisa ditulis", "berkas
pengaman tidak bisa dibaca", "persisted_globals_load tidak bisa dibaca",
"SET PERSIST_ONLY skip_replica_start: <galat>", "nilai tersimpan tidak bisa
dibaca", "skip_replica_start tidak terbaca tersimpan ON sesudah dipasang",
atau "persisted_globals_load=OFF, jadi MySQL server ini mengabaikan nilai
tersimpan saat menyala". Bila sebabnya hak akses yang kurang (MySQL menjawab
"Access denied"): akun MySQL yang dipakai agent butuh hak
`SYSTEM_VARIABLES_ADMIN` dan `PERSIST_RO_VARIABLES_ADMIN` (hak `SUPER` saja
tidak cukup, dan kini dilaporkan sebagai hak yang kurang). Pernyataan GRANT
untuk hak yang kurang, dengan nama akunnya, tampil di halaman server itu di
panel (klik **Segarkan** dulu). Pada server yang terkunci baca-saja,
administrator MySQL menjalankan GRANT itu sebagai root MySQL di server itu,
dalam satu sesi dan tanpa masuk log biner (`SET SESSION sql_log_bin = 0`),
dengan resep empat pernyataan yang tertulis di halaman itu: catat dulu dua
nilai yang dijawab `SELECT @@global.read_only, @@global.super_read_only`
(nilai pertama untuk `read_only`, nilai kedua untuk `super_read_only`); bila
satu pernyataan gagal di tengah jalan, tetap jalankan dua pernyataan
terakhir di sesi yang sama; bila sesinya terputus, kembalikan kedua nilai
itu sebagai root di sesi baru: `SET GLOBAL super_read_only = <nilai kedua>;
SET GLOBAL read_only = <nilai pertama>`. Bila yang dicatat 0 lalu 1,
`super_read_only` berakhir 0, dan itu tidak apa-apa: aplikasi tetap bisa
menulis seperti sebelumnya. Pada server yang dipin replika dan tidak
terkunci untuk semua, GRANT itu juga dijalankan di luar log biner, supaya
bukan transaksi milik replika itu sendiri: halaman server di panel dan
pemeriksaan agent memberi resep yang sama, `SET SESSION sql_log_bin = 0` lebih
dulu, lalu pernyataan GRANT, semuanya dalam satu sesi. Bila sebabnya
`persisted_globals_load=OFF`: hapus
pengaturan itu dari konfigurasi MySQL server itu, mulai ulang MySQL di server
itu, lalu jalankan promote lagi.

Bila agent menahan atau mengunci kembali sebuah replika dan hanya pengaman
itu yang tidak bisa disimpan, jawabannya OK dengan peringatan (bukan galat):
langkahnya selesai, dan log pekerjaan menulis "Agent menahan dan mengunci
server itu, tetapi memberi peringatan. Peringatan agent: <kalimat agent,
berlabel>". Itu terjadi pada "Batalkan promote", "Buka master" (promote
terkirim), "Kunci kembali" pada kandidat promote yang belum selesai, dan
langkah mengunci tujuan pada Buat replika dan Resync ulang. Agent yang lebih
lama menjawab galat dalam keadaan yang sama; panel lalu membaca server itu
lagi, dan bila terbaca ditahan dan terkunci, langkah dianggap selesai dengan
kalimat "Agent menjawab dengan galat, tetapi server itu terbaca ditahan dan
terkunci (kedua bendera ON, catatan tahan ada), jadi langkah ini dianggap
selesai. Jawaban agent: <kalimat agent, berlabel>". Pada "Kunci kembali" tanpa
pekerjaan promote yang belum selesai, peringatan itu hanya masuk ke log panel.

Batas baru: promote ditolak sebelum tulis dibuka dengan kalimat di atas pada
server yang akun MySQL agent-nya tidak punya hak `SYSTEM_VARIABLES_ADMIN` dan
`PERSIST_RO_VARIABLES_ADMIN`, atau yang memakai `persisted_globals_load=OFF`.
Yang bisa mengalaminya: MySQL yang sudah ada sebelum dbpanel dan
disambungkan lewat **Hubungkan MySQL** dengan akun buatan tangan yang haknya
tidak lengkap, dan server yang operatornya memasang
`persisted_globals_load=OFF`. **MySQL yang dipasang dbpanel tidak terkena.**
Halaman server menampilkan GRANT yang kurang: lengkapi sebelum promote
dibutuhkan, karena pada promote darurat tidak ada server yang bisa ditulis
sampai hak itu diberi. Tidak ada perintah dbpanel untuk memberi hak itu pada
replika yang terkunci di luar server karantina; yang ada hanya resep di
atas, oleh administrator MySQL. Pada master yang terbaca terkunci waktu
pemeriksaan awal, GRANT itu dijalankan di luar log biner, jadi replika yang
mengambil akun dari master itu tetap belum punya hak itu sampai
administrator memberinya di replika itu sendiri. Pada server karantina
panduannya "akun <akun> belum punya semua hak yang dibutuhkan. Jalankan di
server ini: sudo dbpanel agent grant-admin, lalu tekan "Ulangi dari tahap
ini" pada pekerjaan di panel."

**Bila `skip_replica_start` tertinggal.** Bila nilai itu tertinggal (agent
dicopot selagi nilai itu tersimpan, atau berkas pengamannya di direktori pin,
`replica-start-off`, hilang), replika itu "Berhenti" **sesudah tiap kali
MySQL menyala ulang**, dan **Start replika** menjalankannya lagi tiap kali,
sampai administrator MySQL menjalankan `RESET PERSIST skip_replica_start`
dengan tangan di server itu. Bila berkas pengaman itu ada tetapi tidak bisa
dibaca, agent tidak menggantinya dan tidak mengubah nilai di MySQL; log agent
menyebut perbaikannya, yang dijalankan root: di MySQL jalankan `RESET PERSIST
IF EXISTS skip_replica_start`, lalu hapus berkas itu. Selama server masih
memegang catatan promote, agent memasang nilai itu lagi pada putaran
berikutnya. `mysql.restart` dari panel ditolak pada pemegang catatan promote
kandidat (berkas promoting; bukan "catatan kandidat" di Panduan) berpin replika atau tanpa peran; pada server berpin master tidak ditolak.
Pengaman ini diukur hanya pada MySQL 8.0.46.

**Replikasi yang berjalan sendiri di tengah promote.** Bila agent menemukan
replikasi di server yang sedang dipromosikan berjalan lagi (biasanya karena
MySQL dinyalakan ulang), ia menghentikannya dan log promote menulis
"replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO:
<status>, SQL: <status>, pada <waktu>), biasanya karena MySQL dinyalakan
ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan
yang masuk ke master lama <host:port> sesudah promote ini dimulai. Promote
diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta administrator
MySQL membandingkan isinya dengan master lama itu."

**Menuntaskan promote di server yang sudah bisa ditulis atau terkunci tanpa
kanal.** Promote yang dijalankan lagi di kandidat yang sudah bisa ditulis,
atau terkunci tanpa kanal replikasi tetapi masih menyimpan catatan promote,
hanya diteruskan bila agent membuktikan promote itu boleh dituntaskan:
master lama menjawab dengan kedua bendera ON (log: "master lama <host:port>
menjawab dan kedua bendera read-only-nya ON: itu yang membuktikan promote
ini boleh dilanjutkan"), atau tidak menjawab dan penerima replika tidak
tersambung ("master lama <host:port> tidak terjangkau dan <sebab>: itu yang
membuktikan promote ini boleh dilanjutkan"; pada permintaan terencana,
master lama harus menjawab). Bila tidak terbukti, agent menolak tanpa
mengubah apa pun: "server ini bisa ditulis (read_only=OFF), agent ini tidak
bisa membuktikan bahwa promote dari <master lama> yang membukanya (<sebab>),
dan master lama itu <keadaan>; promote tidak dilanjutkan dan tidak ada yang
diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel";
untuk server terkunci tanpa kanal: "server ini terkunci (read_only=ON,
super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan
promote dari <master lama>; agent ini tidak bisa membuktikan bahwa promote
itu boleh dituntaskan, karena master lama itu <keadaan>; promote tidak
dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi
sudah menulis ke sini) dan master lama itu sudah dikarantina: administrator
MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master,
lalu sudo dbpanel agent unlock-master, di server ini; jangan pakai "Resync
ulang", yang menyalin ulang server ini dari master yang dicatat panel dan
membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master
baru, ikuti jalan keluar di halaman replika server ini di panel ("Resync ulang"
selagi master itu menyala)". <keadaan> adalah salah satu dari "terbaca
bisa ditulis", "terkunci untuk aplikasi saja", "sedang membuka kuncinya
sendiri", "menjawab tetapi tidak bisa dibaca (<sebab>)", "tidak menjawab dari
server ini, tetapi penerima replika server ini masih tersambung ke sana",
"tidak menjawab dari server ini" (pada permintaan terencana), "tidak lagi
dikunci untuk promote ini (tanda kuncinya menunjuk <tanda>)" (master lama
terkunci, tetapi tanda kunci promote-nya bukan kunci promote yang dipegang
catatan server ini: kuncinya sudah dibuka, master itu dikunci untuk server
lain, atau dikunci lagi dengan kunci yang lebih baru; <tanda> adalah "tidak satu server pun", "kunci untuk server ini",
"kunci versi lama untuk server ini" (tanda 62 karakter dari agent yang belum diperbarui)
atau "kunci untuk server lain (server_uuid <kode>)"), atau "tidak menjawab dari
server ini, dan server ini tidak punya kanal replikasi maupun catatan promote
dari master itu". Baris log lain pada jalur ini: "server ini
sudah bisa ditulis, tetapi super_read_only masih ON; pembukaan tulis
diselesaikan karena master lama terbukti (lihat baris di atas)", "server ini
sudah bisa ditulis dan catatan promote tidak membuktikan siapa yang
membukanya; promote dilanjutkan karena master lama terbukti (<mode>)",
"server ini tidak punya kanal replikasi: tidak ada relay log yang
diterapkan", "relay log gagal diterapkan: <galat>", dan, bila catatan promote
tidak bisa ditulis: "server ini sudah bisa ditulis, tetapi catatan promote
tidak bisa ditulis: <galat>; tidak ada yang diubah, jalankan promote lagi".
Bila relay log gagal diterapkan dan sisanya tidak bisa dibaca, promote
berhenti dengan "<galat>; sisa relay log tidak bisa dibaca (<sebab>); catatan
promote sudah ditandai, jalankan promote lagi". Sesudah relay log, log menyebut transaksi yang hanya ada di master lama:
"master lama <host:port> memuat <angka> transaksi yang tidak ada di server
ini (<himpunan>); transaksi itu hanya ada di master lama, tidak ikut
dipromosikan" (atau tanpa angka bila angkanya tidak bisa dibaca; atau
"himpunan transaksi master lama <host:port> tidak bisa dibandingkan dengan
server ini (<galat>); tidak diketahui apakah ada transaksi yang hanya ada di
master lama"). Transaksi itu tidak hilang: ambil lewat kotak **Master lama**
sesudah master lama dikarantina.

**Kandidat terkunci tanpa kanal replikasi yang memegang catatan promote.**
Keadaan ini terjadi bila promote gagal sesudah kanal replikasinya dihapus
dan server itu lalu dikunci lagi. Di panel, **Ulangi dari tahap ini** pada
promote terencana tidak menuntaskannya, di sel mana pun: agent menahan
kandidat itu lebih dulu, jadi pekerjaan itu digagalkan (langkah di bawah).
Yang menuntaskan promote itu hanya promote darurat, selagi master lama mati,
atau jalan root. Aturan agent di baliknya: permintaan promote terencana ke
server seperti itu hanya diterima selagi master lama menjawab dan terkunci;
bila master lama tidak menjawab, agent menolaknya dengan kalimat "server ini
terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi,
tetapi menyimpan catatan promote dari <master lama>; … karena master lama itu
tidak menjawab dari server ini; …". Langkah berikutnya, urut seperti yang
dijalankan tes end-to-end "kandidat terkunci tanpa kanal punya jalan
keluar":

- Master lama hidup dan terkunci: halaman replika kandidat menulis "Ditahan
  sesudah promote batal" dan "Pengaturan replikasi server ini sudah tidak
  ada. Selagi master menyala: "Resync ulang". Bila master memang mati: buka
  Promote darurat dari halaman master; halaman itu menunjukkan server mana
  yang bisa dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai:
  hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."
  Tekan **Ulangi dari tahap ini** pada pekerjaan promote itu: jawabannya
  kalimat "kandidat … ditahan" (lihat "Jawaban "Ulangi" yang menolak karena
  kandidat bukan lagi yang dulu"), pekerjaan itu digagalkan, dan kunci master
  dibuka. Lalu **Resync ulang** di halaman replika kandidat. Agent
  menolaknya dengan kalimat yang menyebut jalan root: jalankan di server
  kandidat `sudo dbpanel agent set-role quarantined` (ketik `ya`), tekan
  **Resync ulang** lagi, setujui di server kandidat dengan `sudo dbpanel
  agent approve <kode>` (kode tampil di halaman pekerjaan), lalu tekan
  **Ulangi dari tahap ini** pada pekerjaan Resync. Hasilnya replika biasa
  dari master, tanpa catatan.
- Master lama mati: **Ulangi dari tahap ini** menjawab kalimat yang sama,
  tetapi kunci master tidak bisa dibuka selagi MySQL-nya mati: halaman
  pekerjaan hanya menawarkan **Buka kunci promote**, dan tombol itu
  ditolak. Jalan yang disebut halaman replika kandidat lebih dulu adalah
  **Promote darurat** dari halaman master. Halaman itu menawarkan kandidat
  ini bila tidak ada replika lain yang terdaftar di panel; bila ada,
  halaman itu menyebut replika itu (kalimat "Ditahan sesudah promote
  batal, dan replika ... masih terdaftar di panel ..."), dan promote
  darurat ke replika lain yang terdaftar ditolak sampai tenggat kunci.
  Selama catatan kunci promote masih berdiri, promote darurat ditolak untuk
  setiap kandidat, kandidat ini juga, sampai tenggat yang disebut
  penolakannya ("... baru bisa dijalankan mulai <waktu> ..."): sekitar 31
  sampai 46 menit (lihat "Tiga puluh menit tanpa promote darurat" di
  bawah). Menunggu itu jalan yang biasa, bukan tanda bahwa Promote darurat
  tidak bisa dipakai: tekan lagi sesudah waktu itu. Setelah itu promote
  darurat ke kandidat ini dituntaskan agent dan dicatat panel: topologinya
  berganti dan master lama dikarantina begitu ia tersambung lagi. Jalan
  root hanya untuk bila agent kandidat atau panelnya sama sekali tidak bisa
  dipakai, bukan untuk menyingkat menunggu; ia adalah jalan terakhir,
  di server kandidat,
  dijalankan administrator MySQL seperti kalimat di halaman replikanya. Urutannya: master
  lama dikarantina lebih dulu, baru kandidat dijadikan master. Bila server master lama masih
  menyala dan bisa dijangkau, jalankan lebih dulu di servernya, segera dan juga selagi MySQL-nya mati,
  `sudo dbpanel agent set-role quarantined` (ketik `ya`). Bila server itu menyala tetapi perintah itu tidak
  bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau
  putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Perintah itu hanya menulis pin; hanya bila sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup. Lalu, di server kandidat: `sudo dbpanel agent
  set-role master` (ketik `ya`), lalu `sudo dbpanel agent unlock-master`
  (ketik `ya`). Sesudahnya kandidat itu satu-satunya server yang menerima
  tulisan, tanpa tahanan dan tanpa catatan promote. Panel lalu tidak tahu server itu master dan tidak punya promosi
  yang bisa dikarantinakan: master lama yang hidup lagi bisa menerima
  tulisan juga, jadi dua master. Jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu kandidat itu sudah menjadi master, jadi promote itu bisa menghasilkan master kedua. Hubungi juga administrator MySQL
  untuk menyamakan topologi di panel dan untuk replika lain milik master lama; halaman replika itu tidak punya
  langkah untuk itu. Hanya lakukan ini bila master lama memang mati dan
  tidak dipakai aplikasi.
- Di sel mana pun tombol di halaman pekerjaan promote itu tidak menuntaskan
  promote itu (**Ulangi dari tahap ini** menggagalkannya). Yang menuntaskan
  adalah **Promote darurat** dari halaman master, selagi master lama mati;
  jalan root di atas adalah jalan terakhir.

**Tiga puluh menit tanpa promote darurat.** Sesudah promote terencana gagal
dan kunci masternya belum terbukti dibuka, promote darurat di topologi itu
ditolak sampai tenggat kunci itu lewat (kunci dipasang untuk 1800 detik, dan penjaga kunci menambah 60 detik).
Dihitung dari saat promote meminta master mengunci, waktunya biasanya sekitar
31 menit; sekitar 36 menit bila jawaban master atas permintaan kunci hilang;
paling lama sekitar 41 menit bila jam master mendahului jam panel; dan
sampai sekitar 46 menit, dihitung dari saat promote dimulai, untuk pekerjaan
promote yang tersimpan tanpa waktu permintaan kunci (pekerjaan dari panel
versi lama; hanya panel yang menyimpan pekerjaan) dan tanpa waktu selesai.
Bila waktu selesainya tersimpan, waktunya sekitar 31 menit dari saat promote
gagal. Kalimat penolakan menulis waktu yang tepat, dan itu yang diikuti.
Kalimat penolakannya: "master <server> mungkin masih terkunci
oleh promote terencana sebelumnya: kuncinya belum terbukti dibuka. Promote
darurat baru bisa dijalankan mulai <dd-mm-yyyy hh:mm:ss, waktu setempat panel>, sesudah
tenggat kunci itu lewat." Kalimat itu berakhir "Sebelum itu, buka pekerjaan
promote terencana <pekerjaan>: tindakan yang tersedia ada di sana. Begitu
panel mencatat kunci itu terbuka, promote darurat bisa langsung dijalankan."
hanya bila MySQL master menjawab dan pekerjaan itu belum digantikan. **Ini batas**: bila MySQL master mati dalam
jendela itu, tidak ada server yang menerima tulisan sampai waktu yang
disebut kalimat itu, dan **Buka kunci promote** tidak bisa membantu karena
agent membukanya lewat MySQL itu. Yang bisa dilakukan operator: menyalakan
lagi MySQL master lalu memakai tindakan yang ditawarkan halaman pekerjaan
promote itu (sesudah MySQL menyala ulang, panel tidak bisa lagi membuka kunci
itu; lihat "Master lama tetap terkunci dan aman"); menunggu waktu yang
disebut; atau, di server kandidat yang memegang catatan promote dan sudah
tidak punya kanal, jalan root di atas.

**Tanda kunci promote.** Master yang dikunci untuk promote terencana
mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya. Sebelum
membuka tulis, kandidat membaca tanda itu di master lama dan menolak bila
tandanya bukan miliknya. Penolakan di bawah muncul di log pekerjaan promote
atau di kalimat penolakan panel (teks agent, diberi label). Semuanya kalimat
agent; "tidak ada yang diubah" berarti server itu tetap seperti sebelum
promote dijalankan.

- Tanda menunjuk server lain: "tanda kunci promote di master lama
  <host:port> menunjuk <tanda>, bukan server ini: master itu dikunci untuk
  promote ke server lain. Promote ditolak dan tidak ada yang diubah di server
  ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini:
  promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada
  di halaman pekerjaan promote ini di panel". Artinya master itu pernah dikunci
  untuk server lain, dan tandanya masih ada. Dua keadaan yang bisa terjadi.
  Promote ke server lain itu mungkin masih berjalan: jangan buka kunci master
  itu; tunggu promote itu selesai atau gagal (lihat halaman pekerjaannya).
  Atau promote ke server lain itu sudah selesai dan master lama itu sudah
  dikarantina, sedangkan server ini masih tersambung ke sana: tidak ada
  promote yang berjalan, dan tandanya tetap ada. Buka halaman replika server
  ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila
  barisnya tidak ada, hubungi administrator MySQL; jangan jadikan server ini
  master.
- Tanda tidak ada: "master lama <host:port> terkunci, tetapi tidak menyimpan
  tanda kunci promote, biasanya karena agent di master itu versi lama atau
  kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server
  ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di
  master lama itu (Pasang ulang agent di halaman servernya); bila halaman
  pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu;
  sesudah itu jalankan promote terencana lagi". Lakukan persis itu. Agent lama
  adalah sebab yang biasa, bukan satu-satunya (tanda juga bisa hilang di agent
  yang sudah baru, misalnya sesudah akun replikasi dibuat ulang); langkahnya
  tetap sama, karena promote terencana yang baru memasang tanda yang baru.
- Tanda tidak bisa dibaca: "tanda kunci promote di master lama <host:port>
  tidak bisa dibaca (<sebab>); promote ditolak dan tidak ada yang diubah di
  server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu;
  promote replika lain bisa dijalankan dari halaman masternya". Bacaan
  terakhir sebelum tulis dibuka memakai kalimat "tanda kunci promote di
  master lama <host:port> tidak bisa dibaca (<sebab>); promote dibatalkan".
  Bila sebabnya menyebut akun selain `dbpanel_cek`, lihat "Akun
  `dbpanel_cek` di master lama" di "Prasyarat".
- Tanda berubah di antara dua bacaan: "tanda kunci promote di master lama
  <host:port> berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca
  <tanda>, lalu <tanda>); promote dibatalkan". Artinya ada yang membuka atau
  mengunci ulang master itu selagi promote berjalan. Periksa halaman master
  itu, lalu jalankan promote terencana lagi bila perlu.
- Kunci sudah dipakai: "tanda kunci promote di master lama <host:port>
  menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu,
  yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang
  diubah di server ini. Promote baru ke server ini membutuhkan kunci baru:
  jalankan promote terencana lagi dari halaman masternya. Bila master lama
  itu sudah dikarantina, server ini tidak dipromote darinya". Kunci lama
  tertinggal di master; kunci baru dipasang oleh promote terencana yang baru.
  Bila master itu masih terkunci, atau panel masih mencatat kunci promote
  yang lama, panel menolak promote terencana yang baru dengan kalimat yang
  menyebut "Buka kunci promote" (pada pekerjaan promote yang mana). Tekan
  tombol itu lebih dulu, lalu mulai promote baru; bila kalimat itu menyebut
  jalan lain (promote lama sudah dikirim ke kandidat), ikuti kalimat itu.
- Master lama menyala ulang: "MySQL master lama <host:port> menyala ulang
  dengan kunci start karantina sesudah kunci promote ini dipasang: master itu
  kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan
  tidak ada yang diubah di server ini. Jangan buka kunci master lama itu
  dengan tangan karena penolakan ini. Bila master itu memang masih master,
  panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan),
  lalu jalankan promote itu lagi: dengan tindakan yang tersedia di halaman
  pekerjaannya atau, bila di sana tidak ada, sebagai promote terencana baru
  dari halaman masternya". Bila halaman master itu
  menunjukkan bahwa ia sudah dikarantina dan server lain sudah menjadi master,
  jangan buka master itu; transaksinya yang tertinggal bisa diambil lewat kotak
  "Master lama" di halaman servernya (lihat "Master lama"). Bila ia
  dikarantina dengan tangan dan tidak ada server lain yang menjadi master,
  hanya administrator MySQL yang bisa memutuskan memakainya lagi: sesudah
  memastikan tidak ada server lain yang bisa ditulis, ia menjalankan di master
  itu sudo dbpanel agent set-role master, lalu sudo dbpanel agent
  unlock-master.
- Bacaan terakhir. Penolakan "tanda tidak ada", "kunci sudah dipakai", "master
  lama menyala ulang" dan "daftar kunci terpakai rusak" di atas bisa juga
  datang pada bacaan terakhir sebelum tulis dibuka, ketika agent sudah
  menghentikan replikasi dan menerapkan sisa relay log. Kalimat "ditolak dan
  tidak ada yang diubah di server ini" diganti "dibatalkan", karena pada saat itu agent mengembalikan keadaan (menjalankan
  replikasi lagi, atau menahan server ini; lihat "Replika yang ditahan
  sesudah promote batal"), dan bila START REPLICA gagal, galat itu ditambahkan:
  "replikasi juga gagal dijalankan kembali (START REPLICA: <sebab>)". Sisa
  kalimat dan langkahnya sama. Bentuknya:
  - tanda tidak ada: "master lama <host:port> terkunci, tetapi tidak
    menyimpan tanda kunci promote, biasanya karena agent di master itu versi
    lama atau kuncinya dipasang sebelum agent itu diperbarui. Promote
    terencana ke server ini dibatalkan. Perbarui agent di master lama itu
    (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini
    lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu
    jalankan promote terencana lagi";
  - kunci sudah dipakai: "tanda kunci promote di master lama <host:port>
    menyebut kunci yang sudah dipakai server ini untuk promote yang lebih
    dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Promote
    baru ke server ini membutuhkan kunci baru: jalankan promote terencana
    lagi dari halaman masternya. Bila master lama itu sudah dikarantina,
    server ini tidak dipromote darinya";
  - master lama menyala ulang: "MySQL master lama <host:port> menyala ulang
    dengan kunci start karantina sesudah kunci promote ini dipasang: master
    itu kemungkinan sudah dikarantina. Promote terencana ke server ini
    dibatalkan. Jangan buka kunci master lama itu dengan tangan karena
    pembatalan ini. Bila master itu memang masih master, panel membuka
    kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu jalankan
    promote itu lagi: dengan tindakan yang tersedia di halaman pekerjaannya
    atau, bila di sana tidak ada, sebagai promote terencana baru dari halaman
    masternya";
  - daftar kunci terpakai rusak: "daftar kunci promote yang sudah dipakai
    server ini (<berkas>) tidak bisa dibaca (<sebab>); tanpa daftar itu agent
    tidak bisa memastikan kunci ini belum pernah dipakai. Promote dibatalkan.
    Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote
    terencana ke replika lain dari halaman masternya, atau minta
    administrator memeriksa disk server ini".
- Master tidak dikunci untuk siapa pun: "master lama <host:port> tidak
  dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu
  server pun): kunci promote-nya sudah dibuka, atau master itu sudah
  dikarantina karena server lain menjadi master. Promote ditolak; server ini
  tidak diubah dan tetap replika master lama itu. Bila master itu masih
  master: jalankan promote terencana lagi dari halaman masternya. Bila server
  lain sudah menjadi master lewat panel: buka halaman replika server ini; bila
  barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain
  dijadikan master dengan perintah root di luar panel: hubungi administrator
  MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan
  server ini master".
- Daftar kunci terpakai rusak: "daftar kunci promote yang sudah dipakai server
  ini (<berkas>) tidak bisa dibaca (<sebab>); tanpa daftar itu agent tidak
  bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak
  ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan
  salinan lama. Jalankan promote terencana ke replika lain dari halaman
  masternya, atau minta administrator memeriksa disk server ini". Berkas itu
  daftar kunci yang sudah dipakai; menggantinya dengan salinan lama membuat
  kunci lama tampak baru.
- Catatan promote dipindah ke kunci baru (bukan penolakan, hanya baris log):
  "catatan promote dari master lama <host:port> berasal dari kunci promote
  sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat
  transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan
  promote dilanjutkan sebagai promote baru". Tidak ada yang perlu dilakukan.
- Server ini sudah memuat transaksi sendiri dan tanda master lama bukan kunci
  promote ini: "server ini memuat transaksi yang tidak ada di master lama
  <host:port> (<transaksi>), dan tanda kunci promote master lama itu menunjuk
  <tanda>, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah
  dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan
  tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di
  kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak
  ada server lain yang menjadi master, server ini dijadikan master dengan jalan
  root di panduan panel "Replika yang ditahan sesudah promote batal"; bila
  tidak, hubungi administrator MySQL untuk mencocokkan data kedua server".
  Server ini sudah menerima tulisan sendiri, jadi jangan di-Resync dan jangan
  dijalankan replikasinya; ikuti panduan itu atau hubungi administrator.
- Tanda kunci master lama menunjuk server ini, tetapi bukan kunci catatan
  promote server ini (catatan itu dari promote darurat atau agent lama, jadi
  tidak ikut dipindah): "tanda kunci promote di master lama <host:port>
  menunjuk kunci untuk server ini, tetapi bukan kunci yang dipakai catatan
  promote server ini, dan catatan itu tidak dipindahkan ke kunci ini; promote
  tidak dilanjutkan. Bila server ini ditahan, tekan "Start replika" di halaman
  replika server ini (bila halaman itu meminta menyelesaikan pekerjaan promote
  lebih dulu, ikuti petunjuknya), lalu jalankan promote terencana lagi".
  "Start replika" hanya ada selagi server ini ditahan (agent menahannya dalam
  satu putaran penjaga); tunggu sebentar bila belum tampil.
- Catatan tidak bisa dipindah: "catatan promote server ini tidak bisa
  dipindahkan ke kunci promote yang baru (<sebab>); catatan itu tetap memuat
  kunci lama, yang sudah dicatat terpakai, dan promote ditolak. Jalankan
  promote terencana lagi dari halaman masternya; bila server ini ditahan,
  tekan "Start replika" di halaman replika server ini lebih dulu". Biasanya
  disk agent bermasalah; perbaiki lebih dulu bila tombol ditolak berulang.
- Catatan berubah selagi dipindah: "catatan promote server ini berubah
  selagi dipindahkan ke kunci promote yang baru (dihapus atau diganti oleh
  yang lain), dan kunci lamanya sudah dicatat terpakai; tidak ada yang
  ditulis ke catatan itu dan promote ditolak. Jalankan promote terencana lagi
  dari halaman masternya; bila server ini ditahan, tekan "Start replika" di
  halaman replika server ini lebih dulu". Langkahnya sama dengan penolakan di
  atasnya.
- Replika belum menyusul master lama: "replika ini belum menerapkan semua
  transaksi master lama <host:port> (kurang: <transaksi>); tunggu replika
  menyusul lalu ulangi promote. Bila server ini ditahan, tekan "Start
  replika" di halaman replika server ini (bila halaman itu meminta
  menyelesaikan pekerjaan promote lebih dulu, ikuti petunjuknya), lalu ulangi
  promote". Replika yang ditahan tidak menyusul dengan menunggu, karena
  replikasinya berhenti; "Start replika" menjalankannya lagi bila agent
  membuktikan tidak ada yang tertinggal (lihat "Replika yang ditahan sesudah
  promote batal").
- Catatan peran atau promosi tidak bisa dibaca: "peran atau catatan promosi
  server ini tidak bisa dibaca (<sebab>), jadi tidak bisa dipastikan apakah
  server ini menyimpan catatan promote yang masih berjalan dari master lama
  <host:port>; promote ditolak dan tidak ada yang diubah di server ini.
  Periksa berkas pin di direktori agent di server ini (pemilik, izin, isinya);
  jangan menghapusnya. Bila tidak bisa dipulihkan, hubungi pengembang dbpanel".
  Berkas pin itu menyimpan peran server; menghapusnya membuat agent lupa
  perannya.

**Tanda kunci promote sesudah server disalin ulang (Bangun ulang, Resync
ulang, Buat replika).** Server yang dimuat dari salinan tidak boleh membawa
tanda kunci promote milik server sumbernya; agent mengembalikannya ke "tidak
untuk siapa pun" (`dbp-nobody`). Bila itu gagal:

- Sesudah salinan dimuat: "Setelah salinan data, tanda kunci promote di MySQL
  server ini masih tanda kunci atau tidak terbaca, dan agent tidak berhasil
  menggantinya dengan dbp-nobody (<sebab>). Perbaiki sebabnya, lalu ulangi
  pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman
  pekerjaan itu. Agent juga mencoba lagi sendiri tiap beberapa menit. Jangan
  jadikan server ini master sebelum tanda itu beres". Pekerjaannya gagal
  walau datanya sudah termuat; jangan pakai server itu sebagai master.
- Sesudah salinan dimuat, bila pin peran agent tidak bisa dibaca: "Setelah
  salinan data, agent belum bisa memeriksa tanda kunci promote di MySQL
  server ini karena pin peran agent tidak bisa dibaca (<sebab>); tanda itu
  dan catatan pemeriksaannya dibiarkan. Perbaiki sebabnya, lalu ulangi
  pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman
  pekerjaan itu. Jangan jadikan server ini master sebelum tanda itu beres".
  Kalimat ini tidak menjanjikan bahwa agent mencoba lagi sendiri: perbaiki
  pinnya, lalu ulangi pekerjaannya.
- Pada penyelesaian bangun ulang: "Data server ini sudah disalin ulang,
  tetapi tanda kunci promote di MySQL server ini masih tanda kunci atau tidak
  terbaca, dan agent tidak berhasil menggantinya dengan dbp-nobody (<sebab>),
  jadi server ini tetap dikarantina. Perbaiki sebabnya, lalu ulangi pekerjaan
  yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu,
  atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai
  ("Bangun ulang sebagai replika" atau "Resync ulang")". Server itu belum
  keluar dari karantina; itu disengaja.
- Sebelum salinan dimuat: "bit tanda kunci promote di server ini tidak bisa
  dihapus sebelum salinan dimuat (<sebab>); tidak ada yang diubah di server
  ini. Perbaiki sebabnya, lalu tekan "Ulangi dari tahap ini"", dan "Catatan
  "pemeriksaan tanda kunci promote setelah salinan" tidak bisa ditulis di
  direktori agent (<sebab>); tidak ada yang diubah di server ini. Perbaiki
  sebabnya, lalu tekan "Ulangi dari tahap ini"". Keduanya berhenti sebelum
  ada yang dimuat, jadi aman diulang. Sebab yang umum: direktori agent penuh
  atau izinnya salah; periksa itu lebih dulu.

**Perintah root yang menyentuh tanda kunci promote.** Teks ini tampil di
terminal server, bukan di panel:

- `sudo dbpanel agent set-role` dari `quarantined` (atau dari pin yang tidak
  terbaca, yang mungkin menyembunyikan karantina) ke peran lain, dan setiap
  `set-role master`, mengganti tanda lebih dulu, baru mengubah peran. Tanda kunci untuk server lain,
  tanda yang tidak terbaca, dan tanda yang tidak ada diganti dengan
  dbp-nobody; sesudahnya tanda itu selalu dbp-nobody, atau server itu tidak
  punya login pemeriksaan (`dbpanel_cek`). Root yang menentukan peran, jadi
  tanda yang tidak bisa diperiksa atau diganti tidak menahan perubahan
  peran; perintah mengubah peran lalu menulis: "Peran sudah diubah, tetapi
  tanda kunci promote di MySQL server ini tidak bisa diperiksa atau diganti
  dengan dbp-nobody (<sebab>). Agent mencoba lagi sendiri tiap beberapa menit
  begitu MySQL bisa dihubungi dengan akun adminnya. Sampai itu beres, anggap
  server ini belum aman dipakai sebagai master". Kalimat itu benar untuk
  semua peran tujuan: agent yang berjalan mengulang langkah itu dan menulis
  dbp-nobody juga di atas tanda yang tidak ada. Jangan buka server itu untuk
  aplikasi sampai agent berhasil mencoba lagi. Bila agent belum dipasangkan
  tidak ada agent yang mencoba lagi, dan perintah menulis: "Peran sudah
  diubah, tetapi tanda kunci promote di MySQL server ini belum diperiksa atau
  diganti dengan dbp-nobody, karena agent belum dipasangkan. Agent
  memeriksanya sendiri sesudah dipasangkan dan berjalan, begitu MySQL bisa
  dihubungi dengan akun adminnya. Untuk memasangkan: buka halaman server ini
  di panel (Tambah server bila belum ada) dan jalankan perintah pemasangan
  yang ditampilkan; bila tidak ada perintah, klik Buat token baru, atau Pasang
  ulang agent bila server ini pernah terpasang. Di host panel: jalankan ulang
  install.sh. Sampai itu beres, anggap server ini belum aman dipakai sebagai
  master".
- Bila catatan pemeriksaan tidak bisa ditulis lebih dulu, peran tidak
  diubah: "Peran tidak diubah: catatan pemeriksaan tanda kunci promote tidak
  bisa ditulis di direktori agent (<sebab>). Perbaiki sebabnya, lalu jalankan
  lagi perintah ini".
- `sudo dbpanel agent lock-master` yang berhasil mengunci mengganti tanda
  dengan dbp-nobody juga bila tanda itu tidak ada (server yang kuncinya
  dipasang agent lama), kecuali server tanpa login pemeriksaan. Bila tanda tidak
  bisa dikosongkan: "Perhatian: tanda kunci promote di MySQL server ini
  tidak bisa dikosongkan (<sebab>); kunci ini tetap dipasang. Selama kunci ini
  berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka
  tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent
  unlock-master bila tidak lagi diperlukan; bila tanda itu saat itu masih
  tidak bisa diganti, perintah itu belum membuka server ini dan menawarkan
  jalan terakhir "buka paksa" dengan syaratnya." Di server yang dipin replika
  atau dikarantina, unlock-master hanya menghapus berkas kunci, jadi kalimat
  terakhirnya diganti: "Perhatian: tanda kunci promote di MySQL server ini
  tidak bisa dikosongkan (<sebab>); kunci ini tetap dipasang. Selama kunci ini
  berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka
  tulis sebagai master baru. Kunci ini bisa dihapus dengan sudo dbpanel agent
  unlock-master bila tidak lagi diperlukan; di server ini perintah itu hanya
  menghapus berkas kunci dan tidak membuka MySQL." Bila berkas pin tidak bisa
  dibaca (unlock-master menolak membuka atau menghapus kunci itu sampai pin
  terbaca), kalimat itu tidak menyebut perintah apa pun: "Perhatian: tanda
  kunci promote di MySQL server ini tidak bisa dikosongkan (<sebab>); kunci
  ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut
  tanda itu mungkin masih bisa membuka tulis sebagai master baru." Masalahnya
  ada di MySQL server itu; perbaiki berkas pin lebih dulu (lihat di atas),
  dan hubungi administrator MySQL sebelum server ini dipakai.
- `sudo dbpanel agent unlock-master` yang berhasil membuka tetapi tidak bisa
  mengosongkan tanda: "Perhatian: tanda kunci promote di MySQL server ini
  tidak bisa dikosongkan (<sebab>); server ini tetap bisa ditulis. Tanda itu
  diganti saat server ini dikunci lagi." Tidak ada yang perlu dilakukan bila
  server ini memang master.
- Di ketiga perintah itu <sebab> bisa berupa "kunci baca-saja server ini
  sedang dibuka pekerjaan atau perintah lain": pekerjaan agent atau perintah
  `dbpanel agent` lain sedang membuka kunci baca-saja server ini, dan
  langkah tanda mengalah. Kalimat itu sendiri tidak menyebut tindakan; ikuti
  kalimat yang menyertainya. Bila agent belum dipasangkan, `lock-master`
  tidak mengubah apa pun dan berhenti dengan "gagal mengunci MySQL: agent
  belum dipasangkan", dan `unlock-master` yang perlu membuka MySQL (di
  master, atau di server tanpa peran yang dikunci dengan lock-master)
  berhenti dengan "gagal membuka kunci MySQL: agent belum dipasangkan"
  sebelum mengubah apa pun; pasangkan agent lebih dulu (lihat "Tambah server
  database"). `unlock-master` yang hanya menghapus berkas kunci di replika,
  server karantina atau tanpa peran tidak membuka MySQL dan tetap berhasil.

#### Ulangi promote

**Ulangi dari tahap ini** pada pekerjaan promote bekerja menurut sejauh mana
pekerjaan itu sampai:

1. **Sebelum perintah promote dikirim** (promote terencana yang gagal pada
   langkah awal): seperti memulainya. Panel menilai lagi penolakan awal
   promote dan daftar **Prasyarat**, meminta centang cadangan bila perlu,
   dan meminta kata sandi panel setiap kali. Bila master masih terkunci
   oleh promote itu, tekan **Buka kunci promote** dulu. Konfirmasi
   terakhir lebih dari 24 jam lalu: "Promote ini terakhir dikonfirmasi
   lebih dari 24 jam lalu, jadi "Ulangi dari tahap ini" tidak tersedia
   lagi. Mulai promote baru dari halaman master." Promote darurat yang
   gagal sebelum dikirim tidak punya **Ulangi**: mulai promote darurat baru.
2. **Sesudah perintah promote dikirim, sebelum master diganti:** tanpa kata
   sandi dan tanpa daftar **Prasyarat**. Panel membaca kandidat dulu:
   - kandidat sudah bisa ditulis: panel melihat dulu keadaan master lama,
     lalu ada lima kemungkinan. (1) Panel **berhenti dan menampilkan kotak
     pilihan** bila master lama masih menyimpan transaksi yang belum dimiliki
     kandidat (promote terencana selalu; promote darurat hanya bila ada bukti
     master lama dibuka lagi), kecuali master lama terkunci untuk aplikasi
     saja dan pembukaan kandidat belum terbukti: itu tidak pernah berkotak,
     "Ulangi" mengirim dan agent menjawab. Kotak juga muncul bila master lama
     tidak terbaca dan ada bukti itu, atau bila master lama terbaca bisa
     ditulis dan promotenya terencana, ada bukti itu, atau pembukaan kandidat
     belum terbukti. (2) Promote darurat tanpa bukti, master lama terbaca bisa
     ditulis dan pembukaan kandidat terbukti: **tidak ada kotak**, hanya
     pemberitahuan, dan **Ulangi dari tahap ini** tetap satu klik (sel itu
     dijelaskan di "Satu sel yang belum dijawab pemilik"; bila pin kandidat
     bukan replika dan bukan master, "Ulangi" dikirim tanpa pemberitahuan dan
     agent yang menjawab). (3) Panel **mengirim tanpa bertanya** bila master
     lama terkunci dan tidak menyimpan transaksi yang belum dimiliki
     kandidat; pada promote darurat tanpa bukti, juga bila master lama
     terkunci dan menyimpan transaksi itu (kotak hanya muncul bila ada bukti
     master lama dibuka lagi); atau bila master lama tidak terbaca dan tidak
     ada bukti. (4) Master lama
     dikarantina untuk server lain: bila topologi itu punya promote yang
     lebih baru, panel menolak dengan "pekerjaan ini sudah tidak berlaku:
     topologi ini sudah punya promote yang lebih baru; mulai pekerjaan baru
     bila perlu"; bila tidak, kotak tanpa tindakan dan jawaban yang sama
     menyebut pin dan perintah perbaikannya; langkahnya ada di keadaan 1 di
     bawah.
     (5) Panel tidak bisa menilai keadaan master lama: "Panel tidak bisa
     menentukan keadaan master <server> dari pembacaannya sendiri, jadi
     promote ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang
     diubah. Tekan "Ulangi dari tahap ini" lagi. Bila kalimat ini tetap
     tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan
     kalimat ini." Kotak yang memuat kalimat "Tidak ada tindakan yang
     ditawarkan di sini" tidak menawarkan tombol; kalimat itu menyebut
     langkah berikutnya. Keenam keadaan master lama dan jawabannya ada di
     "Kandidat bisa ditulis: enam keadaan master lama" di bawah;
   - kandidat masih baca-saja dan pekerjaan promote di agent kandidat
     terbukti sudah berakhir: pekerjaan digagalkan. Promote terencana: "Promote
     ini belum mengganti master: kandidat <server> masih baca-saja.
     Pekerjaan ini digagalkan. Muat ulang halaman pekerjaan ini: langkah
     berikutnya, juga untuk membuka master bila masih terkunci, ada di
     sana." Promote darurat:
     "Promote darurat ini belum membuka master baru: kandidat <server> masih
     baca-saja. Pekerjaan ini digagalkan; tidak ada yang berubah. Mulai
     promote darurat baru dari halaman master.";
   - kandidat tidak terbaca: "Kandidat <server> belum bisa dibaca, jadi
     panel belum tahu apakah ia sudah menerima tulisan. Tidak ada yang
     diubah. Tekan "Ulangi dari tahap ini" lagi sesudah agent kandidat
     tersambung.";
   - kandidat terbaca `read_only` ON dan `super_read_only` OFF: "Kandidat
     <server> terbaca terkunci hanya untuk aplikasi (read_only ON,
     super_read_only OFF), jadi panel belum tahu apakah promote sudah
     membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke
     kandidat itu, tekan "Kunci kembali" di halaman replika kandidat (bila
     tombol itu belum ada, tunggu pekerjaan lain di kandidat itu selesai atau
     laporan berikutnya masuk), lalu tekan "Ulangi dari tahap ini" lagi.";
   - pekerjaan di kandidat masih berjalan atau belum terbukti berakhir:
     "Pekerjaan promote di kandidat <server> masih berjalan, atau belum
     terbukti berakhir. Tidak ada yang diubah. Tunggu sebentar, lalu tekan
     "Ulangi dari tahap ini" lagi. Bila agent kandidat tidak melaporkannya,
     panel menganggapnya berakhir pukul <jam>."

   Pada promote terencana yang masternya masih terkunci, tiga kalimat
   terakhir disusul: "Master <server> tetap baca-saja selama itu. Bila
   kandidat tidak akan kembali, buka master di servernya: sudo dbpanel
   agent unlock-master. Jalankan itu hanya sesudah Anda memastikan
   kandidat bukan master dan tidak akan menjadi master: MySQL-nya terbaca
   baca-saja di server kandidat itu sendiri, atau host-nya mati." Membuka
   master selagi perintah promote mungkin masih berjalan di kandidat bisa
   membuat dua master. Karena itu jalankan jalan keluar ini dengan urutan
   berikut:

   1. Di server kandidat, hentikan agent-nya (bila host kandidat mati,
      lewati ke langkah 4, lalu baca paragraf "Bila langkah 4 dijalankan
      selagi host kandidat mati" di bawah langkah 5). Agent dihentikan
      dulu karena pekerjaan promote yang masih berjalan di sana bisa
      membuka kandidat sesudah pemeriksaan di langkah 3.

      ```sh
      sudo systemctl stop dbpanel-agent
      ```

   2. Masih di server kandidat, mulai ulang MySQL-nya. Perintah yang sudah
      dikirim agent ke MySQL bisa tetap membuka server ini sesudah
      pemeriksaan; restart mengakhirinya, dan yang ditunjukkan MySQL
      sesudah restart itulah keadaan akhirnya.

      ```sh
      sudo systemctl restart mysql
      ```

      atau:

      ```sh
      sudo systemctl restart mysqld
      ```

      Bila restart itu tidak selesai atau MySQL tidak menyala lagi, tunggu.
      Jangan buka master lama selama keadaan MySQL kandidat belum diketahui;
      bila keadaan itu tidak berubah, hubungi administrator MySQL. (MySQL
      yang tetap mati bukan "host kandidat mati" di langkah 1.)
   3. Masih di server kandidat, baca kedua bendera:

      ```sh
      sudo mysql -N -e 'SELECT @@global.read_only, @@global.super_read_only'
      ```

      Jawaban `1 1` (keduanya 1): lanjut ke langkah 4. Jawaban lain: jangan
      buka master lama. Bila `read_only` 0 (kandidat bisa ditulis),
      nyalakan lagi agent kandidat (`sudo systemctl start dbpanel-agent`)
      dan tekan **Ulangi dari tahap ini** pada pekerjaan promote itu:
      kandidat yang bisa ditulis meneruskan promote ("Kandidat sudah
      menerima tulisan: promote dilanjutkan tanpa membuka kunci master.")
      dan menjadi master (bila master lama memuat transaksi yang tidak ada
      di kandidat, panel lebih dulu menampilkan kotak pilihan dengan
      **Teruskan promote**; lihat "Kandidat bisa ditulis: enam keadaan
      master lama"). Bila agent kandidat menolak meneruskannya, atau
      jawabannya `1 0` (`read_only` 1, `super_read_only` 0), nyalakan lagi
      agent kandidat dan hubungi administrator MySQL; master lama tetap
      terkunci.
   4. Baru sesudah itu, di server master lama, jalankan `sudo dbpanel agent
      unlock-master`. Perintah itu bertanya dulu di bawah kunci promote
      (lihat "Peran dan sumber yang dipin").
   5. Sesudahnya nyalakan lagi agent kandidat (`sudo systemctl start
      dbpanel-agent`) dan tekan **Ulangi dari tahap ini** pada pekerjaan
      promote itu: agent yang dinyalakan lagi tidak melanjutkan promote itu,
      panel menggagalkan pekerjaan itu selama kandidat masih baca-saja
      ("Promote ini belum mengganti master: …", di atas), dan promote yang
      dikirim lagi ke kandidat itu ditolak agent-nya selama master itu
      menjawab dan bisa ditulis.

   Bila langkah 4 dijalankan selagi host kandidat mati, lalu host itu
   menyala lagi: sebelum menekan **Ulangi dari tahap ini** dan sebelum
   melakukan apa pun yang lain di server itu, kerjakan langkah 1 sampai 3
   di sana (hentikan agent-nya, mulai ulang MySQL-nya, baca kedua bendera).
   Jawaban `1 1`: lanjut dengan langkah 5 seperti tertulis. Jawaban lain:
   kandidat sudah dibuka (seluruhnya, atau `read_only` 1 dengan
   `super_read_only` 0) sebelum host-nya mati, dan master lama sudah
   menerima tulisan sejak langkah 4. Jangan arahkan aplikasi ke server itu. Nyalakan agent-nya, pastikan agent master lama tersambung ke panel, lalu tekan "Ulangi dari tahap ini": panel tidak meneruskan sendiri dan menampilkan kotak pilihan. "Batalkan promote" mengunci lagi server itu tanpa menghapus data. Bila kotak tidak menawarkan "Batalkan promote", kalimat di kotak itu menyebut sebabnya.

   Bila sesudah promote darurat ke kandidat yang diam master lama dari
   promote terencana sebelumnya kembali dan masih terkunci, kalimatnya
   "Master lama <server> sudah kembali dan masih baca-saja oleh kunci
   promote terencana sebelumnya. …" dengan syarat untuk kedua kandidat.
   Bila master lama itu kembali masih baca-saja tanpa kunci promote
   terencana yang tercatat panel, kalimatnya "Master lama <server> sudah
   kembali dan masih baca-saja. Bila kandidat promote darurat ini tidak
   akan kembali, buka master lama itu di servernya: sudo dbpanel agent
   unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat
   promote darurat ini bukan master dan tidak akan menjadi master: MySQL-nya
   terbaca baca-saja di servernya sendiri, atau host-nya mati."
   Promosi seperti itu tetap "selesai sebagian" dan menahan promote lain di
   topologi itu, juga sesudah root membuka master.
3. **Sesudah master diganti** (titik tak kembali): tanpa kata sandi dan tanpa
   daftar **Prasyarat**; promote diteruskan sampai selesai, kedua jenis.

**Kandidat bisa ditulis: enam keadaan master lama.** Bila **Ulangi dari
tahap ini** membaca kandidat yang sudah bisa ditulis, panel membaca master
lama juga, lalu memilih satu dari enam keadaan di bawah (dibaca dari atas;
yang pertama cocok berlaku). Dua kata dipakai di sana. *Terbukti* berarti
panel tahu bahwa promote inilah yang membuka kandidat: catatan bertanda di
agent kandidat, catatan tanpa tanda yang umurnya di bawah satu jam, kandidat
yang dipin `master`, atau agent kandidat 0.2.0 (yang tidak melapor dan
memutuskan sendiri). *Ada bukti* berarti master lama terbukti dibuka lagi
sesudah perintah promote dikirim; halaman pekerjaan lalu menulis "Master
<server> sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila
kandidat <server> menyala dan ternyata juga bisa ditulis, panel tidak
meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke
<kandidat>."

1. **Master lama dikarantina untuk server lain, dan topologi itu punya
   promote yang lebih baru:** pekerjaan ini sudah digantikan, jadi
   **Ulangi dari tahap ini** ditolak oleh pemeriksaan "digantikan". Kandidat
   yang masih bisa ditulis dikunci dengan **Kunci kembali** di halaman
   replikanya; bila barisnya sudah "Perlu dibangun ulang": **Resync ulang**.
   Bila topologi itu tidak punya promote yang lebih baru (sumber karantina
   master lama kosong, alamat kandidat yang sama ditulis lain, atau server
   lain), pekerjaan ini tidak digantikan: kotak tanpa tindakan menulis
   keadaan pin itu dan perintah `sudo dbpanel agent set-source <host:port>`
   di master lama (kalimat itu ada di paragraf "Bila master lama dipin
   karantina di servernya dengan sumber yang bukan kandidat" di atas), dan
   **Ulangi dari tahap ini** menjawab kalimat yang sama sampai
   pin itu cocok dengan kandidat.
2. **Master lama tidak terbaca** (agent-nya tidak tersambung, atau
   MySQL-nya tidak menjawab). Tanpa bukti: tidak ada kotak, perintah promote
   dikirim dan kandidat menjadi master; master lama dikarantina begitu
   agent-nya tersambung, dan bila ia ternyata hidup dan dipakai, sampai saat
   itu dua server menerima tulisan. Dengan bukti: kotak "Kandidat <server>
   bisa ditulis. Master <server> tidak bisa dibaca sekarang; terakhir
   terbaca, ia bisa ditulis lagi sesudah promote ini dikirim." dengan satu
   tindakan, **Teruskan promote ke <kandidat>**; dialognya menulis
   "Teruskan promote ke <kandidat>? <master> dikarantina begitu agent-nya
   tersambung lagi, dan sampai saat itu masih bisa menerima tulisan. Tulisan
   yang masuk ke <master> sejak dibuka lagi tidak ada di master baru;
   sesudahnya hanya bisa diambil lewat kotak "Master lama"." **Batalkan
   promote** tidak ditawarkan: ""Batalkan promote" tidak ditawarkan selagi
   master <server> tidak bisa dibaca: bila master itu mati, sesudahnya tidak
   ada server yang menerima tulisan. Untuk membatalkan, buat master itu
   terbaca lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka
   halaman ini lagi; selama itu <kandidat> tetap menerima tulisan." Bila
   master lama terbaca lagi sementara itu, keadaan 3 sampai 6 yang berlaku.
3. Tiga keadaan memakai aturan yang sama: **master lama dikarantina untuk
   kandidat ini** (keadaan 3), **kedua benderanya ON** (keadaan 5: terkunci
   oleh kunci promote, atau terkunci tanpa catatan kunci), dan **terkunci
   untuk aplikasi saja** (keadaan 6: `read_only` ON, `super_read_only` OFF).
   Bila master lama memuat transaksi yang
   tidak ada di kandidat (promote terencana selalu; promote darurat hanya
   bila ada bukti; angka yang tidak bisa dibaca dianggap ada): kotak "Kandidat
   <server> bisa ditulis. Master <server> sekarang tidak bisa ditulis
   aplikasi, tetapi memuat <angka> transaksi yang tidak ada di kandidat."
   (atau, bila isinya belum bisa dibandingkan: "Kandidat <server> bisa ditulis.
   Master <server> sekarang tidak bisa ditulis aplikasi, tetapi isinya belum
   bisa dibandingkan dengan kandidat: master itu mungkin memuat transaksi
   yang tidak ada di kandidat."), dengan satu tindakan, **Teruskan promote**;
   ia meminta kata sandi panel dan satu centang ("Saya mengerti <angka>
   transaksi itu tidak ada di master baru." atau, untuk angka yang tidak
   diketahui, "Saya mengerti transaksi yang hanya ada di <master> tidak ada
   di master baru."; dialognya: "Teruskan promote ke <kandidat>? Isi <master>
   belum bisa dibandingkan dengan kandidat: transaksi yang hanya ada di
   <master>, bila ada, tidak ada di master baru; sesudahnya hanya bisa
   diambil lewat kotak "Master lama"." atau, untuk angka yang diketahui,
   "Teruskan promote ke <kandidat>? <angka> transaksi yang hanya ada di
   <master> tidak ada di master baru; sesudahnya hanya bisa diambil lewat
   kotak "Master lama"."). **Batalkan
   promote** tidak ditawarkan: ""Batalkan promote" tidak ditawarkan:
   master <server> tidak bisa ditulis aplikasi. Membatalkan berarti tidak
   ada server yang bisa ditulis aplikasi." Bila master lama tidak memuat
   apa-apa yang tidak ada di kandidat: tidak ada kotak, perintah promote
   dikirim, dan kandidat menjadi master. Keadaan 6 tanpa bukti bahwa promote
   ini yang membuka kandidat tidak pernah berkotak: perintah dikirim, dan
   agent kandidat menolaknya bila ia tidak bisa membuktikan promote itu
   boleh dilanjutkan; jawabannya "Kandidat <server> bisa ditulis, tetapi
   promote ini tidak diteruskan: <kalimat agent>. Tidak ada yang diubah."
   dengan salah satu ekor: "Tekan "Ulangi dari tahap ini" lagi sebentar lagi;
   bila tetap ditolak, bacakan kalimat agent di atas kepada administrator
   MySQL."; "Master <server> terkunci untuk aplikasi saja (read_only aktif,
   super_read_only mati). Hubungi administrator MySQL dan bacakan kalimat di
   atas: promote ini bisa dituntaskan sesudah master <server> dikunci di
   servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap
   ini"."; "Master <server> tidak bisa dibaca panel sekarang (agent-nya tidak
   tersambung, atau MySQL-nya tidak menjawab). Sesudah master itu terbaca
   lagi, tekan "Ulangi dari tahap ini" lagi."; atau, untuk agent versi lama:
   "Agent <server> versi lama. Perbarui agent itu, lalu tekan "Ulangi dari
   tahap ini" lagi."
4. **Master lama bisa ditulis** (`read_only` OFF). Bila pembukaan kandidat
   terbukti dan promote itu terencana, atau darurat dengan bukti: kotak
   "Dua server sekarang bisa ditulis: <master> (master, dibuka lagi sesudah
   promote ini dikirim) dan <kandidat> (kandidat, dibuka oleh promote ini)."
   dengan satu kalimat bukti: "Hanya <server> yang memuat transaksi yang
   tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data."
   (hanya master lama yang memuat selisih), "Hanya <server> yang memuat
   transaksi yang tidak ada di server satunya: "Teruskan promote" tidak
   meninggalkan data." (hanya kandidat), "Keduanya memuat transaksi yang tidak
   ada di server satunya: pilihan mana pun meninggalkan sebagian data.",
   "Isi kedua server belum bisa dibandingkan." atau, bila isinya sama, "Saat
   dibaca tadi, kedua server memuat transaksi yang sama: tidak ada transaksi
   yang hanya ada di salah satunya. Keduanya masih bisa ditulis, jadi tulisan
   yang masuk sesudah pembacaan itu hanya ada di server yang menerimanya."
   Tindakannya dua: **Teruskan promote ke <kandidat>** (dialog: "Teruskan
   promote ke <kandidat>? <master> dikarantina dan berhenti menerima
   tulisan. Tulisan yang masuk ke <master> sejak dibuka lagi tidak ada di
   master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".",
   dengan centang "Saya mengerti aplikasi yang masih menulis ke <master>
   akan terhenti.") dan **Batalkan promote: kunci lagi <kandidat>** (dialog:
   "Kunci lagi <kandidat> dan batalkan promote ini? <kandidat> menjadi
   baca-saja dan replikasinya ditahan. Master tetap <master>. Tulisan yang
   hanya ada di <kandidat> tidak ikut ke master, dan hilang bila server itu
   kemudian di-Resync."). Keduanya meminta kata sandi panel, dicatat di
   **Audit**, dan memakai pembacaan baru. **Batalkan promote** mengunci
   kandidat dan menahannya; ia **tidak pernah membuka master lama** dan
   tidak mengirim apa pun ke master lama. Log pekerjaan menulis "Promote ini dibatalkan atas pilihan
   <operator>: kandidat <server> dikunci lagi dan ditahan. Master tetap
   <master>. Langkah berikutnya untuk <kandidat> ada di halaman
   replikanya." Bila pembukaan tidak terbukti (bukan promote ini yang
   membuka kandidat, atau agent kandidat tidak bisa membuktikannya): kotak
   "Dua server sekarang bisa ditulis: <master> (master) dan <kandidat>
   (kandidat promote ini). Agent <kandidat> tidak bisa membuktikan bahwa
   promote ini yang membuka server itu, jadi promote ini tidak bisa
   diteruskan." dengan kalimat bukti, dan hanya **Batalkan promote**. Bila
   kandidat yang memuat selisih, kalimat buktinya "<kandidat> memuat
   <angka> transaksi yang tidak ada di <master>: "Batalkan promote"
   meninggalkannya di server itu sampai di-Resync. Bila transaksi itu
   diperlukan, hubungi administrator MySQL sebelum memilih: promote ini bisa
   dituntaskan sesudah master <master> dikunci di servernya dengan sudo
   dbpanel agent lock-master, lalu "Ulangi dari tahap ini"."
   Promote darurat tanpa bukti yang pembukaannya terbukti tidak berkotak:
   perintah dikirim seperti biasa, dan halaman pekerjaan menulis lebih dulu
   "Master lama <server> hidup lagi dan bisa ditulis. "Ulangi dari tahap ini"
   menuntaskan promote ke <kandidat>, lalu mengkarantina <master>: tulisan
   yang masuk ke <master> sejak ia hidup lagi tidak ada di master baru, dan
   sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent
   <master> menolak karantina itu, pekerjaan ini berhenti "selesai sebagian"
   dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel
   mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari
   tahap ini"." Itu pemberitahuan, bukan pertanyaan; jadi di sel itu
   promote darurat diteruskan tanpa bertanya. Dengan agent kandidat versi
   lama (0.2.0), "Ulangi" yang disebut kalimat itu bisa ditolak agent-nya;
   jawabannya "Kandidat <server> bisa ditulis, tetapi promote ini tidak
   diteruskan: <kalimat agent>. Tidak ada yang diubah." dengan ekor
   "Agent <server> versi lama. Perbarui agent itu, lalu tekan "Ulangi dari
   tahap ini" lagi."
   Bila **Batalkan promote** tidak ditawarkan, satu kalimat menggantikannya:
   ""Batalkan promote" tidak ditawarkan: <kandidat> sudah menyelesaikan
   promote di sisinya." (kandidat dipin master); ""Batalkan promote" tidak
   ditawarkan: agent <kandidat> versi lama. Perbarui agent itu, lalu buka
   halaman ini lagi."; atau, selagi agent master melaporkan kunci promote
   masih berdiri: ""Batalkan promote" belum ditawarkan: agent master
   <master> melaporkan kunci promote masih berdiri di server itu, dan
   penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman
   ini lagi." (bila agent master tidak melaporkan keadaan kuncinya: ""Batalkan
   promote" belum ditawarkan: agent master <master> tidak melaporkan keadaan
   kunci promotenya. Bila agent itu versi lama, perbarui; bila berkas
   kuncinya tidak terbaca, hubungi administrator MySQL. Lalu buka halaman ini
   lagi."). Sesudah penjaga mengunci master lama, keadaan 5 yang berlaku.
   Keadaan 4 yang membuat kotak dengan kandidat berpin selain replika dan
   master (karantina, tanpa peran), pada agent versi ini, tidak menawarkan
   tindakan apa pun: "Tidak ada tindakan yang ditawarkan di sini: <kandidat>
   dipin karantina di servernya, dan agent-nya menolak perintah promote
   maupun perintah tahan pada server karantina. Agent itu mengunci
   <kandidat> baca-saja dalam beberapa detik; sesudah itu tekan "Ulangi dari
   tahap ini" dan ikuti jawabannya. Untuk membatalkan karantina itu: sudo
   dbpanel agent set-role replica di server itu, lalu buka halaman ini
   lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL." (untuk
   pin lain: "Tidak ada tindakan yang ditawarkan di sini: pin peran
   <kandidat> terbaca <pin>, bukan replika, dan agent-nya menolak perintah
   promote maupun perintah tahan pada server yang tidak berpin replika.
   Untuk memilih di halaman ini: jalankan di server itu sudo dbpanel agent
   set-role replica, lalu buka halaman ini lagi. Bila kalimat ini tetap
   tampil, hubungi administrator MySQL.")
   Bila master lama dipin karantina di servernya dengan sumber yang bukan
   kandidat (sumbernya kosong, atau alamat kandidat yang sama ditulis lain,
   atau server lain) dan panel tidak menemukan promote yang lebih baru di
   topologi itu, kotak tidak menawarkan tindakan dan **Ulangi dari tahap
   ini** menjawab dengan kalimat yang sama, bukan "digantikan": "Master lama
   <master> dipin karantina di servernya, tetapi sumber pinnya <tidak diisi,
   terbaca host:port, atau terbaca tetapi bukan alamat host:port yang sah
   (nilainya tidak ditampilkan)>, bukan <kandidat> (<host:port>, alamat kandidat
   seperti yang dikenal panel); panel tidak menemukan promote yang lebih baru
   di topologi ini. Karena itu tidak ada tindakan yang ditawarkan di sini dan
   "Ulangi dari tahap ini" belum bisa menuntaskan promote ini. Bila sumber
   itu sebenarnya kandidat yang ditulis lain, atau belum diisi: jalankan di
   server <master> sudo dbpanel agent set-source <host:port>, lalu tekan
   "Ulangi dari tahap ini". Bila server lain sudah menjadi master di luar
   panel, hubungi administrator MySQL." Hanya bila topologi itu punya promote
   yang lebih baru, jawabannya tetap "topologi ini sudah punya promote yang
   lebih baru".

Setiap kotak berakhir dengan "Panel tidak memilih sendiri dan tidak mengubah
apa pun." dan, hanya bila ada tindakan, "Pilih tindakan di bawah." Kotak
tidak mengirim apa-apa sendiri; hanya tombolnya yang mengirim, masing-masing
dengan pembacaan baru. Bila keadaan yang ditunjukkan kotak sudah berubah
saat tombol ditekan, panel tidak mengirim apa pun: "Keadaan yang ditunjukkan
kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak
diteruskan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini:
tindakan yang tersedia ada di sana." (**Batalkan promote**: "Keadaan yang ditunjukkan kotak ini tidak terbaca
atau sudah berubah, jadi promote ini tidak dibatalkan dan tidak ada yang
diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di
sana."). Centang yang belum diberi
dijawab "Centang kotak persetujuan di bawah tombol "Teruskan promote" untuk
melanjutkan.". Bila **Ulangi dari tahap ini** ditekan pada pekerjaan yang
kotaknya sedang menawarkan pilihan, panel menjawab "Promote ini tidak
dikirim lagi: panel tidak memilih sendiri. Kotak di halaman pekerjaan ini
menjelaskan keadaan dan tindakan yang tersedia. Tidak ada yang dikirim dan
tidak ada yang diubah." Bila panel tidak bisa menentukan keadaan master
lama dari pembacaannya sendiri (kesalahan di panel): "Panel tidak bisa
menentukan keadaan master <server> dari pembacaannya sendiri, jadi promote
ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang diubah.
Tekan "Ulangi dari tahap ini" lagi. Bila kalimat ini tetap tampil, itu
kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini."

Bila **Batalkan promote** tidak sampai selesai: agent kandidat yang tidak
memberi jawaban yang bisa dipakai menghasilkan "Agent kandidat <server>
tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server
itu sudah dikunci dan ditahan. Promote ini belum dibatalkan dan tidak
diteruskan, dan master <master> tidak disentuh. Bila kandidat itu terbaca
terkunci dan ditahan, tekan "Ulangi dari tahap ini": promote ini lalu
diakhiri sebagai dibatalkan. Bila ia masih bisa ditulis, kotak di halaman
ini tampil lagi dan pilihannya masih berlaku."; agent kandidat versi lama:
"Agent <server> terlalu lama untuk menahan kandidat dari panel, jadi promote
ini tidak dibatalkan dan tidak ada yang diubah. Perbarui agent itu lalu buka
halaman ini lagi."; penolakan agent lain berakhir "Promote ini tidak
dibatalkan dan tidak ada yang diubah. Pilihan di kotak halaman ini masih
berlaku."; dan tekanan berikutnya sesudah yang tidak terjawab: "Penahanan
dari penekanan sebelumnya tidak dijawab dan mungkin masih berjalan di
kandidat. Promote ini tidak dibatalkan dan penekanan ini tidak mengubah apa
pun. Pilihan di kotak halaman ini masih berlaku."

**Jawaban "Ulangi" yang menolak karena kandidat bukan lagi yang dulu.**
Bila sesudah promote dikirim kandidat terbaca baca-saja, dan agent-nya
melaporkan server itu ditahan atau menyimpan catatan promote, jawabannya
"Promote ini tidak dituntaskan: kandidat <server> sekarang baca-saja,
tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan
promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan.
Master yang terdaftar tetap <master>. Langkah berikutnya untuk <kandidat>
ada di halaman replikanya." Bila kandidat dipin karantina: "Promote ini
tidak dituntaskan: kandidat <server> sekarang baca-saja dan dipin karantina
di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini
digagalkan. Master yang terdaftar tetap <master>. Untuk membuang isi
<kandidat> dan menyalinnya ulang dari master: "Resync ulang" di halaman
replikanya, disetujui di server itu dengan perintah sudo dbpanel agent
approve yang ditampilkan panel. Bila agent server itu menolak karena server
itu dipin karantina tanpa sumber, jalankan di server itu perintah sudo
dbpanel agent set-source yang disebut penolakan itu, dengan alamat master
sekarang, lalu ulangi. Untuk membatalkan karantina itu: sudo dbpanel agent
set-role replica di server itu, lalu lihat halaman replikanya." Pada
promote terencana yang kotak pilihannya (kandidat memuat transaksi sendiri)
sedang tampil, jawaban "Ulangi" yang menggagalkan pekerjaan itu menjadi
"Promote ini belum mengganti master: kandidat <server> masih baca-saja.
Pekerjaan ini digagalkan. Master tetap terkunci, juga sesudah tenggat kunci.
Pilihannya ada di halaman pekerjaan ini." Kalimat-kalimat ini hanya menyebut jalan yang ada
di keadaan itu; bila tidak ada tombol, jalannya root atau administrator
MySQL.

**Sesudah host kandidat menyala ulang.** Kandidat yang sudah dibuka promote
kembali bisa ditulis dengan replikasi berhenti (agent memasang pengaman
agar replikasinya tidak jalan sendiri), jadi **Ulangi dari tahap ini**
mengikuti enam keadaan di atas. Kandidat yang kembali dengan kedua bendera
ON dan memegang catatan promote ditahan agent dalam satu putaran penjaga:
**Ulangi** menjawab kalimat "kandidat … ditahan" di atas dan menggagalkan
pekerjaan itu, barisnya "Ditahan sesudah promote batal", dan **Resync ulang**
dijawab agent dengan kalimat yang menyebut `set-role quarantined`. Tulisan
yang sempat diterima kandidat itu tetap di server itu: **Start replika**
tidak melepasnya. Jalan yang tinggal: promote darurat ke server yang ditahan
(hanya bila tidak ada replika lain yang terdaftar), administrator MySQL, atau
membuang tulisannya lewat root (lihat "Replika yang ditahan sesudah promote
batal").

**Master lama yang kembali sesudah promote.** Bila agent master lama
tersambung lagi dan master itu terbaca bisa ditulis, log pekerjaan menulis
"Master lama <server> terbaca bisa ditulis saat agent-nya tersambung lagi;
karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini
tidak ada di master <master baru>; ambil lewat kotak "Master lama" di halaman
server itu."

**Kandidat yang dikunci kembali.** **Kunci kembali** pada kandidat promote
yang belum tuntas dan masih bisa ditulis (`read_only` OFF) ditolak panel:
"Server ini kandidat promote <pekerjaan> yang belum tuntas. Menguncinya dari
sini bisa berarti tidak ada server yang menerima tulisan. Buka pekerjaan
promote itu; langkah berikutnya ada di sana." Kandidat yang terbaca
terkunci hanya untuk aplikasi (`read_only` ON, `super_read_only` OFF) tidak
ditolak.

**Batalkan, Hapus dan Lepas replika selagi promote terkirim belum tuntas.**
**Batalkan** sesudah perintah promote dikirim tidak membatalkan promote;
log pekerjaan menulis "Pembatalan diminta sesudah panel mencatat perintah
promote terkirim; promote tidak dibatalkan dari panel." Selama **Ulangi
dari tahap ini** bisa menuntaskan promote itu, panel menolak:

- **Hapus server** pada master atau master lama topologi itu: "Server ini
  belum bisa dihapus: promote di topologinya (pekerjaan <pekerjaan>) sudah
  dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap
  ini" sampai pekerjaan itu berhasil atau digagalkan."
- **Hapus server** pada kandidatnya: "Server ini belum bisa dihapus: ia
  kandidat promote (pekerjaan <pekerjaan>) yang sudah dikirim dan belum
  tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai
  pekerjaan itu berhasil atau digagalkan."
- **Lepas replika** pada kandidatnya: "Replika ini belum bisa dilepas: ia
  kandidat promote (pekerjaan <pekerjaan>) yang sudah dikirim dan belum
  tuntas, dan melepasnya sekarang membuat promote itu tidak bisa
  diselesaikan. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai
  pekerjaan itu berhasil atau digagalkan."

Bila pekerjaan promote itu berubah selagi panel memeriksanya (misalnya
**Ulangi dari tahap ini** ditekan di tab lain), **Hapus server** dan **Lepas
replika** menjawab "Keadaan pekerjaan ini berubah selagi panel memeriksa
kandidat; muat ulang halaman ini." dan tidak mengubah apa pun; muat ulang
halamannya lalu ulangi.

Panel menolak hanya bila ia bisa membaca kandidat dan melihat bahwa
**Ulangi** bisa menuntaskannya. Dalam dua keadaan berikut panel tidak
menolak **Hapus server** dan **Lepas replika**. Jangan tekan **Lepas
replika** pada kandidat itu, dan jangan hapus server di topologi itu,
selama promote belum tuntas: sesudah kandidat dilepas, **Ulangi** hilang,
dan promote itu baru selesai bila kandidat sendiri membuktikannya (lihat
"Batas yang belum tertutup" di bawah).

- Kandidat terbaca `read_only` ON dengan `super_read_only` OFF. Promote ini
  masih bisa dituntaskan dari panel. Ikuti jawaban **Ulangi** untuk
  keadaan itu di atas: tekan **Kunci kembali** di halaman server kandidat,
  lalu tekan **Ulangi dari tahap ini** lagi.
- Kandidat tidak terbaca. Bila kandidat bisa kembali, tunggu sampai
  agent-nya tersambung, lalu tekan **Ulangi dari tahap ini**.

**Batas yang belum tertutup:** semua pengaman dari pekerjaan ini hanya diukur
pada MySQL 8.0.46. Agent menerima MySQL Oracle 8.0.26 ke atas; pada versi
lain, termasuk 9.7, pengukuran itu belum diulang. Coba dulu
promote pada sepasang server percobaan sebelum mengandalkannya di server
yang dipakai. Promote yang kandidatnya hilang untuk
selamanya tidak bisa dituntaskan dari panel. Bila master masih terkunci,
buka dengan langkah root di keadaan 2 di atas (`unlock-master` sesudah
kandidat dipastikan bukan master). Promote itu tetap "selesai sebagian", dan
setiap promote baru di topologi itu ditolak. Selama kandidat masih terdaftar
sebagai replika, penolakannya berbunyi "promote sebelumnya di topologi ini
belum tuntas; buka pekerjaannya dan tekan Ulangi". Sesudah **Lepas replika**
pada kandidat, **Ulangi** tidak ada lagi dan penolakannya menyebut kandidat
itu, yang mungkin sudah menjadi master (lihat "Promote yang kandidatnya
dilepas: pesan panel"). Panel menuntaskannya sendiri hanya bila agent
kandidat itu tersambung lagi dan membuktikan promote itu sudah selesai di
sana: `read_only` dan `super_read_only` ON, tidak ada permintaan promote yang
masih berjalan (bukti yang sama dengan **Ulangi**), dan laporannya
menunjukkan pin peran yang terbaca dan bukan master. Laporan yang tidak
terbaca atau tidak lengkap tidak menuntaskan apa pun. Penuntasan itu dicatat
di menu Audit dan tidak membuka master yang terkunci. Kandidat yang terbaca
bisa ditulisi atau berperan master tidak pernah dianggap selesai; bila
tulisannya memang tidak akan dipakai, `sudo dbpanel agent set-role
quarantined` di server itu membuatnya baca-saja, lalu panel menuntaskan
promote itu. Tulisan yang hanya ada di kandidat tidak ikut ke master baru.
Sesudah dituntaskan, halaman pekerjaan itu menawarkan
"Buka kunci promote" hanya bila master dan kandidat sama-sama terbaca dan
kandidat baca-saja tanpa transaksi sendiri; selain itu yang tertulis hanya
langkah root. Bila kandidat ditahan atau dikarantina saat dituntaskan, layar
promote menyebutnya, dengan tautan ke pekerjaan itu, sampai ada promote yang
selesai atau server itu menjadi replika lagi; selama server itu belum terbukti
tidak memegang tulisan sendiri (juga bila tidak bisa dibaca), promote baru
meminta centang bahwa tulisan di server itu tetap tertinggal di sana, dan
centang itu tercatat di menu Audit. Bila server itu sekarang terbaca tidak
baca-saja, promote baru ditolak walau dicentang: jalankan `sudo dbpanel agent
set-role quarantined` di server itu, atau, bila server itu sengaja dipakai
sebagai server mandiri di luar sistem ini, hapus dari panel. Penolakan itu
berlaku juga untuk **Ulangi** pekerjaan yang belum mengirim promote dan untuk
"Teruskan promote" pada promote yang belum dikirim. Bila server itu kini
tercatat sebagai master topologi lain,
tidak ada penolakan atau centang untuknya. Server yang
dihapus sesudah promote lamanya dituntaskan tidak disebut lagi. **Jangan
hapus server kandidat itu dari panel** selagi promote belum terbukti selesai.
Bila kandidat tidak akan pernah kembali, atau sudah dihapus dari panel,
topologi itu tidak bisa promote lagi dari panel. Ini batas yang sudah diketahui:
jalan keluarnya, hanya sesudah bekas kandidat itu diperiksa, membongkar topologi
itu lalu menyalin ulang (Panduan, "Memperbaiki baris merah", "Batas yang sudah
diketahui"). Kandidat yang sudah
dikirimi promote lalu tidak pernah
tuntas, dan mungkin sudah menerima tulisan sendiri, tidak bisa dimuati data
dari panel (lihat "Memuat data ke kandidat promote yang belum tuntas"); bila
tulisan itu memang hendak dibuang, jalannya root di server kandidat, seperti
yang ditulis kalimat penolakan itu (`set-role quarantined`, ulangi pemuatan,
`approve`, dan `set-source` bila server itu masih dipin mengikuti master
lama).

**Satu sel yang belum dijawab pemilik.** Promote darurat tanpa bukti bahwa
master lama dibuka lagi, dengan master lama terbaca bisa ditulis dan pembukaan
kandidat terbukti, tidak menampilkan kotak dan tidak menawarkan "Batalkan
promote": panel hanya menulis pemberitahuan (lihat keadaan 4 di "Kandidat
bisa ditulis: enam keadaan master lama"), dan **Ulangi dari tahap ini**
menuntaskan promote ke kandidat, lalu mengkarantina master lama. Bila agent
master lama menolak karantina itu, pekerjaan itu "selesai sebagian" dan
kedua server tetap bisa ditulis sampai karantina itu berhasil. Pemilik belum
memutuskan apakah sel itu seharusnya berkotak seperti promote terencana;
sampai diputuskan, sel itu berjalan seperti ditulis di sini.

**Promote kedua selagi master lama sebelumnya masih dikarantina.** Selama
topologi itu masih punya master lama dari promote sebelumnya yang belum
dibangun ulang atau dihapus, promote terencana ditolak. Layar promote
menulis "master lama <server> dari promote sebelumnya belum dibangun ulang
atau dihapus; selesaikan itu dulu" dan tidak menawarkan kandidat.
Selesaikan dulu master lama itu (**Bangun ulang sebagai replika** atau
**Hapus server**, lihat "Master lama"). Promote darurat tetap bisa
dijalankan; layarnya memperingatkan: "Master lama <server> dari promote
sebelumnya belum dibangun ulang. Sesudah promote ini, server itu tidak bisa
lagi diperiksa atau dibangun ulang dari panel; yang tersisa hanya Hapus
server." Sesudah promote darurat itu, kotak **Master lama** server pertama
hanya berisi kalimat "Topologi ini sudah promote lagi sejak server ini
dikarantina. Data tertinggal dan Bangun ulang tidak tersedia lagi untuk
server ini. Hapus server ini dari panel, lalu pasang lagi sebagai replika
baru bila masih dipakai." dan tombol **Hapus server** (bila topologi itu
sudah dihapus, hanya tombolnya). Panel tidak bisa membangun ulang server
seperti itu: form **Bangun ulang sebagai replika** menolaknya, juga bila
log pekerjaan bangun ulang yang lama masih menyuruh membuka form itu atau
menekan **Ulangi dari tahap ini**. Jalan keluarnya hanya hapus server itu
dari panel, lalu tambahkan lagi sebagai server baru (panduan "Memakai lagi
server yang dihapus saat masih dikarantina"). Di daftar kandidat layar promote,
master lama sebelumnya hanya tampil bila ia punya pekerjaan bangun ulang
(yang berjalan, menunggu, atau gagal): dengan alasan "Master lama yang
dikarantina", dan tidak bisa dipilih. Tanpa bangun ulang ia tidak tampil di
daftar itu; namanya hanya ada di peringatan di atas.

Promote, juga promote darurat, juga ditolak selama topologi itu masih
punya pekerjaan yang belum selesai ("topologi ini masih punya pekerjaan
yang belum selesai"). Itu termasuk **Bangun ulang sebagai replika** master
lama sebelumnya yang sedang berjalan atau menunggu persetujuan. Layar
promote sudah menyebutnya sebelum apa pun diketik: "Topologi ini masih
punya pekerjaan yang belum selesai. Buka pekerjaan itu dan tekan
Batalkan, lalu kembali ke sini." dengan tombol **Buka pekerjaan** (untuk
pekerjaan promote: **Buka pekerjaan promote**). Buka pekerjaan itu dan
tekan **Batalkan** dulu, lalu jalankan promote lagi.

**Batas yang tidak bisa ditutup agent.**

- Jaringan atau DNS yang dikuasai pihak lain bisa menyamar sebagai master
  lama di depan kandidat; kandidat lalu membuka tulis sementara master asli
  tetap bisa ditulis. Memutus master lama dari replika lalu menjalankan
  Promote darurat juga menghasilkan dua master. Tidak ada langkah root yang
  menutupnya; pakai Promote darurat hanya bila master memang mati.
- Selama agent menulis tanda kunci promote, `super_read_only` diangkat
  sesaat. Biasanya beberapa milidetik, paling lama sekitar 12 detik, dan
  lebih lama bila sebuah pernyataan penulis sedang dibatalkan (bisa beberapa
  menit untuk `UPDATE` atau `ALTER TABLE` besar). Akun dengan hak SUPER
  (sering aplikasi yang tersambung sebagai root) bisa menulis di jendela itu.
  Di master yang dikunci untuk promote tulisan itu ditolak pemeriksaan GTID
  kandidat; di server yang dikarantina atau di akhir bangun ulang, tulisan itu
  bercabang. Keadaan yang lebih lama selalu tertulis dengan penahannya;
  hentikan aplikasi bila teksnya menyuruh.
- Replika buatan tangan yang hanya dikunci dengan `SET GLOBAL` dan belum
  pernah disentuh panel menyala bisa ditulis menurut konfigurasinya sendiri
  bila MySQL-nya mati sendiri atau dinyalakan ulang di luar panel. Perintah
  panel pertama (reset, lepas, restart atau muat) menyimpan baca-saja. Hal
  yang sama berlaku untuk server yang dihapus dari panel saat penguncian
  ditolak: ia tetap dipin replika dengan bendera yang ada.
- Bila penggantian tanda kunci promote gagal sesudah master dibuka (tertulis
  "tanda kunci promote lama masih ada di MySQL server ini"), lalu MySQL mati
  sebelum agent berhasil mencoba lagi, master menyala baca-saja dan tetap
  begitu sampai root menjalankan `sudo dbpanel agent unlock-master`.
- Selama sebuah sesi memegang kunci backup MySQL di master (misalnya
  cadangan malam), tanda kunci promote tidak bisa ditulis dan promote
  terencana ke master itu ditolak dengan teks yang menyebut sesi cadangannya.
  Tunggu cadangan selesai, lalu tekan Promote lagi. Di server yang dikarantina
  atau sedang dibangun ulang agent bisa memutus sambungan yang memegang kunci
  backup; cadangan yang sambungannya diputus tidak sah walau alatnya
  melapor berhasil, ulangi. Jangan menjalankan cadangan di server itu selama
  dikarantina atau dibangun ulang.
- Bila server kandidat mati atau jaringannya putus saat membuka tulis,
  sesi klaimnya di master lama bisa tetap tercatat berjam-jam. Teks agent
  menyebut id sambungannya. Sesudah memastikan server kandidat mati atau
  agent-nya dihentikan, putuskan sambungan itu sebagai root MySQL di master
  lama (`KILL <id>;`), lalu jalankan perintahnya lagi.
- Catatan kandidat promote, tanda kunci promote lama atau berkas kunci promote
  yang tersisa di sebuah server dihapus dengan `sudo dbpanel agent
  unlock-master`, juga di server yang bukan master. Di server yang bukan
  master dan memegang catatan kandidat, perintah itu hanya menghapus catatan
  itu dan berkas kunci promote; MySQL server itu tidak dibuka dan tanda kunci
  di MySQL-nya tidak diubah.
- Selama catatan, tanda kunci atau berkas kunci seperti itu masih ada, agent
  tidak membuka server itu dan menolak mengunci untuk promote. Perintah dari
  panel yang menyalakan ulang MySQL server itu, melepas peran replikanya atau
  mereset replikasinya tetap berjalan, tetapi hanya sesudah agent mengunci
  server itu baca-saja; bila agent tidak bisa mengunci, perintah itu ditolak
  dengan teks yang diawali "perintah … ditolak" dan menyebut jalan keluarnya
  (lihat "Memperbaiki baris merah").

### Prasyarat

Sebelum tindakan yang mengubah server dijalankan, panel memeriksa daftar
**Prasyarat** (gerbang prasyarat). Panel menilai daftar itu dari data yang
sudah ia pegang: laporan terakhir agent, catatan di panel, dan pengaturan.
Panel tidak memanggil agent untuk itu. Satu-satunya yang diperiksa langsung
adalah port MySQL master dari host panel (lihat baris **Port MySQL master**).

Daftar lengkap tampil di layar **Promote…**, di form **Buat replika**, dan
di form **Bangun ulang sebagai replika**. Di dialog **Resync ulang**, di
**Tambah database** dan **Lepas database** (dengan **Hapus datanya juga di
replika**), dan di **Siapkan sebagai master**, daftar hanya tampil bila ada
baris yang belum terpenuhi, dan hanya baris itu.

Tiap baris punya satu dari tiga tanda:

- **Terpenuhi** (hijau): tidak ada masalah.
- **Perlu perhatian** (kuning): ada yang perlu Anda lihat, tetapi tindakan
  boleh jalan. Baris yang belum diketahui (agent belum melapor, tidak
  tersambung, atau laporan terakhirnya sudah lama) juga kuning, kecuali
  **Versi agent** dan **Pin master**.
- **Belum terpenuhi** (merah): tindakan terencana ditolak.

Selama ada baris "Belum terpenuhi", tombol tindakannya mati (pada **Lepas
database**, centang **Hapus datanya juga di replika** yang mati), dan di
bawahnya tertulis "Tombol ini mati selama ada prasyarat yang belum
terpenuhi. Perbaiki baris bertanda "Belum terpenuhi", lalu muat ulang
halaman ini." (di bawah centang itu: "Pilihan ini mati …"; tombol **Lepas
database** tetap hidup untuk melepas tanpa hapus data). Kiriman yang tetap
sampai ke panel ditolak dengan "Tindakan ini ditolak karena ada prasyarat
yang belum terpenuhi: <baris>. Cara memperbaikinya ada di daftar Prasyarat
di halaman ini." Panel menilai lagi tepat sebelum pekerjaan dimulai, dan
lagi pada **Ulangi** dan **Setujui** pekerjaan yang membuang data. Tidak ada
tombol untuk melewati gerbang saat tindakan terencana dimulai. **Ulangi dari
tahap ini** pada promote terencana yang gagal sebelum perintah promote
dikirim ke kandidat membaca lagi daftar **Prasyarat** dan meminta kata sandi
panel setiap kali, seperti saat memulainya; bila master masih terkunci oleh
promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari tahap ini**
dan **Setujui** pada pekerjaan yang langkah sisanya tidak membuang data
(misalnya Buat replika sesudah salinannya jadi, atau promote yang
perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu.
"Langkah sisanya" berarti langkah yang belum dijalankan pekerjaan itu. Cara
memperbaiki tiap baris ada di panduan "Memperbaiki baris merah".

Baris yang diperiksa:

| Baris | Merah bila | Dipakai untuk |
|---|---|---|
| Versi agent | agent di salah satu server yang terlibat berbeda versi dari panel, atau versinya belum diketahui | semua tindakan di atas |
| Pin master | agent master tidak melaporkan pin peran `master` (juga bila belum ada laporan, atau laporan terakhirnya bukan laporan baru dari agent yang tersambung); pada **Teruskan promote** (kotak keputusan di halaman pekerjaan) untuk promote terencana yang perintah promote-nya belum terkirim ke kandidat dan kunci promote-nya masih terpasang, pin `quarantined` yang dilaporkan agent yang tersambung tetap hijau | promote, Buat replika, Resync ulang, Tambah database |
| Jam (clock) | jam server berbeda lebih dari 30 detik dari jam host panel | promote |
| Pemeriksaan sertifikat TLS | master belum punya sertifikat MySQL dari panel; pada promote juga bila ada replika yang belum memeriksa sertifikat master | promote, Bangun ulang |
| Ruang disk | disk server mencapai ambang kritis di Pengaturan atau 95%, mana yang lebih rendah | Buat replika, Bangun ulang, Resync ulang, Tambah database |
| Akun panel | agent masuk ke MySQL sebagai `root` | semua tindakan di atas |
| performance_schema | `performance_schema` mati di master | Buat replika, Bangun ulang, Resync ulang, Tambah database |
| Cadangan (backup) | berkas terbaru di folder cadangan master terlalu tua, kosong, tidak ada, atau folder tidak bisa dibaca agent (lihat "Cadangan (backup)" di "Pemantauan") | promote, Bangun ulang |
| Persetujuan di server | root di master lama belum menyetujui bangun ulang | Bangun ulang |
| Port MySQL master | tidak pernah merah; kuning bila port MySQL master bisa dijangkau dari host panel | promote, Bangun ulang |
| Log audit | tidak pernah merah; kuning sampai ditandai di Pengaturan | promote, Bangun ulang |
| Cadangan panel.key | tidak pernah merah; kuning sampai ditandai di Pengaturan | promote, Bangun ulang |
| Daftar port replika | daftar port replika di master penuh (baris hanya tampil saat itu) | promote terencana |

"Promote" di tabel berarti promote terencana dan darurat. **Siapkan
sebagai master** dan **Lepas database** dengan hapus data hanya memeriksa
**Versi agent** dan **Akun panel**.

Bila host panel adalah master itu sendiri, server tujuan tindakan, atau
replika di topologi master itu, panel tidak memeriksa port MySQL master dan
baris **Port MySQL master** selalu bertanda "Terpenuhi".

Baris **Cadangan (backup)** kuning bila folder cadangan master belum diisi:
"Folder cadangan master <server> belum diisi, jadi panel tidak bisa melihat
umur cadangan." Baris itu juga kuning bila folder sudah diisi tetapi
keadaannya belum diketahui panel (folder baru diubah, atau agent master
belum melapor). Pada promote terencana dan bangun ulang, layar lalu meminta
centang "Saya sudah memastikan ada cadangan (backup) terbaru". Tanpa
centang itu, kiriman ditolak dengan "Centang "Saya sudah memastikan ada
cadangan (backup) terbaru" untuk melanjutkan." Di bawah baris itu tertulis
"Panel hanya melihat umur dan ukuran berkas, bukan apakah cadangan itu bisa
dipulihkan."

Tanda **Log audit** dan **Cadangan panel.key** ada di **Pengaturan**, kartu
**Cadangan (backup) panel dan log audit**: tekan **Tandai sudah** sesudah
Anda meneruskan journal host panel ke server lain, atau mencadangkan
`panel.key` (lihat "Cadangkan kunci panel"). Panel tidak memeriksa sendiri
bahwa keduanya benar dilakukan.

**Promote darurat tidak pernah ditolak oleh sebuah baris.** Layarnya
menampilkan daftar yang sama dengan kalimat "Baris yang belum terpenuhi
tidak menghalangi promote darurat.", dan tombolnya tetap hidup. Sebagai
gantinya, promote darurat meminta centang "Saya sudah memastikan master
lama mati atau terputus dari aplikasi". Tanpa centang itu, kiriman ditolak
dengan "Centang "Saya sudah memastikan master lama mati atau terputus dari
aplikasi" untuk melanjutkan promote darurat." Catatan **Audit** promote
darurat menyimpan centang itu, kapan panel terakhir menerima laporan
master, dan baris yang merah saat promote dimulai (nama barisnya saja).
Dua aturan lama tetap berlaku untuk promote darurat: replika yang agent-nya
berbeda versi dari panel tidak bisa dipilih, dan promote ditolak selama
topologi punya pekerjaan yang belum selesai (lihat di atas).

**Akun `dbpanel_cek` di master lama.** Promote terencana memakai tanda yang
ditulis master di login pemeriksaan `dbpanel_cek`, dan kandidat membacanya
dengan masuk ke master lama sebagai `dbpanel_cek` (kata sandinya dikirim
panel). Dua penolakan bersumber dari akun itu. Pertama, master tanpa akun
`dbpanel_cek` tidak bisa dikunci untuk promote terencana: master menolak
dengan "tanda kunci promote untuk kandidat <host:port> tidak bisa dipasang di
MySQL server ini (<sebab>); master tidak dikunci", dan tidak ada yang
dikunci. Kedua, kandidat menolak membaca tanda bila MySQL di master lama
menerima login itu sebagai akun lain (hasil `SELECT CURRENT_USER()` pada login
itu bukan `dbpanel_cek`): kalimatnya "tanda kunci
promote di master lama <host:port> tidak bisa dibaca (dibaca dengan akun
<akun>, bukan dbpanel_cek); promote ditolak dan tidak ada yang diubah di
server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu;
promote replika lain bisa dijalankan dari halaman masternya" (kalimat ini
lengkap di "Tanda kunci promote" di bagian "Bila promote gagal").
Akun yang dipakai replikasi replika itu sendiri tidak ikut menentukan; membuat
ulang replika lewat panel tidak mengubah yang dibaca. Yang mengakhirinya:
administrator MySQL di master lama memperbaiki akun yang menang saat
`dbpanel_cek` masuk, sampai `SELECT CURRENT_USER()` memberi `dbpanel_cek`.

### Layar pertimbangan

Layar promote menampilkan, untuk tiap replika: status, lag, posisi
terhadap master, antrean terapan ("semua diterima, 2 belum diterapkan;
akan diterapkan sebelum promote"), cakupan database, kesegaran laporan,
tanda **Paling mutakhir**, dan alasan bila replika tidak bisa dipilih
(Dihentikan, Berhenti dengan error, Dihentikan di luar panel, Agent offline,
data tidak segar, atau mempunyai transaksi di luar master). "Dihentikan di
luar panel" juga dipakai untuk replika yang penerimanya (thread IO) terbaca
berhenti, sejak laporan pertama, juga selagi barisnya masih tampil Terputus
dalam satu menit pertama itu (**Start replika** di halaman replikanya
jalan keluarnya, sesudah satu menit). Pada promote darurat, replika yang
ditahan dan satu-satunya replika terdaftar tetap bisa ditawarkan (aturan
lainnya tetap berlaku) walau tanda
"dihentikan lewat panel" di barisnya masih menyala; tanda itu ketinggalan,
karena replika yang ditahan tidak bisa dihentikan dari panel. Pilihan bawaan adalah replika lengkap
yang paling mutakhir.

Pada promote darurat posisi dihitung dari laporan terakhir master. Bila
agent master masih tersambung tetapi MySQL-nya mati, panel membaca binlog
terakhir di disk master, jadi angkanya pasti ("ada 3 transaksi yang belum
sampai ke replika mana pun"). Panel juga meminta tiap replika mencoba
menyambung ke master (**Periksa sekarang** mengulangnya). Transaksi yang
belum sampai ke replika terpilih hilang dari master baru; bila master lama
hidup lagi, panel bisa memeriksa dan mengamankannya (lihat di bawah).

Replika yang memuat transaksi yang tidak ada di master tidak bisa dipilih
("Mempunyai transaksi di luar master"). Pada promote darurat panel mengenali
transaksi master dari server uuid master yang terakhir dilaporkan agent-nya;
uuid itu tetap tersimpan walau laporan sesudahnya (saat MySQL master mati) tidak
memuatnya, dan walau panel di-restart. Bila panel tidak punya uuid itu atau
kumpulan transaksi master sama sekali, replika tetap bisa dipilih dan baris serta
konfirmasinya menulis: "Transaksi di luar master: tidak diketahui. Panel tidak punya server uuid atau kumpulan transaksi master, jadi tidak bisa memeriksa apakah replika ini memuat transaksi yang tidak ada di master; bila ada, transaksi itu menjadi bagian master baru."

**Replika sebagian** (yang hanya mengikuti beberapa database) boleh
dipilih. Layar menampilkan kotak merah "Database berikut tidak akan ada di
master baru: …"; data itu tetap utuh di master lama yang dikarantina dan
bisa diamankan dari sana. Centang persetujuannya, dan konfirmasi meminta
nama replika. Replika yang tidak terjangkau tidak menghalangi promote:
centang persetujuannya, dan replika itu ditandai **Perlu diarahkan ulang**
lalu diarahkan ke master baru saat tersambung lagi.

**Jaringan terbelah.** Promote darurat membuktikan bahwa master tidak
terjangkau dari replika, bukan bahwa master mati. Master yang masih hidup
di sisi jaringan lain tetap bisa ditulis aplikasi di sisi itu, dan
karantina tidak bisa sampai ke sana. Panel tidak mengunci master secara
otomatis saat ia tidak melihat panel dan replika (itu akan memadamkan
master yang sehat pada kebetulan yang salah). Layar mengatakannya: "Pastikan
master benar-benar mati atau tidak lagi dipakai aplikasi; bila ia hidup di
jaringan lain, tulisan di sana akan tertinggal". **Periksa data tertinggal**
menemukan tulisan yang masuk di sana.

### Pengalihan aplikasi

Setelah promote selesai, panel membuka layar pengalihan (juga lewat banner
dashboard "Promote menunggu pengalihan aplikasi" dan halaman master baru)
dan mengirim ringkasan ke Telegram dengan alamat master baru. Layar itu
menampilkan alamat master baru (dengan tombol salin) dan alamat lama,
lalu dua tabel yang diperbarui tiap 15 detik: koneksi yang masih ke master
lama dan koneksi yang sudah ke master baru (per host asal, akun, dan
database). Agent membaca semua thread klien dari `performance_schema`
(atau dari `information_schema.PROCESSLIST` bila `performance_schema`
mati), termasuk sesi yang sedang login. Yang tidak ditampilkan hanya:
akun layanan buatan agent (`dbpanel_cek`, akun per replika, akun dump
`dbpanel_dump_<8 heksa>` dan akun salin `dbpanel_klon_<8 heksa>`), replika
yang membaca binlog, thread MySQL
sendiri (`system user`, `event_scheduler`, thread replikasi), dan sesi
agent sendiri: sesi akun admin MySQL agent dari server itu sendiri (socket,
`localhost`, `127.0.0.1`, `::1`) yang membawa atribut koneksi
`program_name=dbpanel-agent`, yang dipasang agent di setiap koneksinya.
Sesi akun admin agent dari server itu tanpa atribut itu (orang yang
login dengan akun yang sama di server itu) dihitung dengan tanda "sesi
akun admin dari server ini". Tanpa `performance_schema` atribut tidak
terbaca, jadi semua sesi lokal akun itu, termasuk milik agent, dihitung
dengan catatan "tidak bisa dibedakan dari agent". Sesi akun admin agent
dari host lain, dan sesi `dbpanel_admin` dari mana pun, ditandai "akun
admin panel". Koneksi X Protocol ditandai "X Protocol" dan thread yang
jenisnya tidak dikenal agent "jenis koneksi tidak dikenal"; keduanya ikut
dihitung. Bila daftar tidak bisa dibaca, atau tidak lengkap (misalnya
`Performance_schema_thread_instances_lost` lebih dari nol, atau agent
versi lama), tabel menulis "tidak bisa dipastikan" beserta alasannya.
Layar menulis "Tidak ada koneksi aplikasi tersisa" hanya bila daftar
master lama lengkap dan kosong. Atribut koneksi bisa dipalsukan klien,
tetapi hanya sesi yang memakai akun admin agent dari server itu sendiri
yang bisa disembunyikan dengan cara itu. Tabel koneksi hanya dibaca untuk master, master
lama, dan replika topologi yang pernah dipromosikan. Pakai akun admin khusus untuk panel
(lihat "Hubungkan MySQL"), bukan `root` atau akun yang juga dipakai orang
atau aplikasi di server itu: sesi orang lain dengan akun itu ditandai,
bukan dipisahkan.
Arahkan semua aplikasi yang menulis ke database ke alamat baru, restart
aplikasinya, lalu tekan **Sudah saya alihkan**. Selama belum ditekan,
Telegram mengingatkan dengan jarak pengulangan peringatan (bawaan 6 jam),
dan master lama tidak bisa dibangun ulang atau dihapus.

Pada promote darurat dengan master lama yang belum terjangkau, karantina
dikirim begitu agent master lama tersambung lagi. Master lama yang hidup
kembali bisa sempat ditulis aplikasi yang belum dialihkan di antara MySQL
hidup dan agent-nya tersambung (biasanya hitungan detik); layar pengalihan
mengingatkannya ("Master lama belum dikarantina karena agent-nya belum
terjangkau atau menolak karantina. Pastikan aplikasi dialihkan, dan jangan
hidupkan MySQL-nya selama agent-nya tidak tersambung."). Transaksi yang
masuk di jendela itu ditemukan oleh **Periksa data tertinggal**.

### Master lama

Master lama dikarantina: agent-nya memasang `super_read_only` dengan
`SET PERSIST`, pin perannya menjadi `quarantined`, dan sumbernya master
baru. Saat agent itu start atau MySQL-nya hidup lagi, agent memasang
`super_read_only` lebih dulu sebelum hal lain.

**Kunci start.** Supaya MySQL master lama juga menyala baca-saja ketika
agent-nya tidak ada (agent mati, atau MySQL-nya mati saat dikarantina dan
dinyalakan orang sebelum agent jalan), karantina menulis kunci start, baik
MySQL-nya hidup maupun mati. Kunci itu dua bagian:

- berkas `dbpanel-start-lock.sql` (milik root, mode 0644) di direktori
  include konfigurasi MySQL bila ada, selain itu di direktori berkas
  konfigurasi utama (setelah symlink diikuti); tidak pernah di dalam
  datadir (CLONE mengganti isinya). Isinya tepat tiga baris:
  `SET GLOBAL super_read_only=ON;`, `SET PERSIST read_only=ON;`,
  `SET PERSIST super_read_only=ON;`;
- satu baris `init_file=<path berkas itu>` di blok konfigurasi yang dikelola
  dbpanel. mysqld menjalankan berkas itu saat menyala, sebelum klien mana
  pun bisa masuk.

Berkas ditulis lebih dulu, baru barisnya; saat dilepas, baris dihapus
lebih dulu, baru berkasnya, jadi agent tidak pernah meninggalkan
konfigurasi yang menyebut berkas yang tidak ada (mysqld menolak menyala
dengan konfigurasi seperti itu). `init_file` milik operator yang dibaca sebelum baris agent
tidak dijalankan selama karantina; halaman master lama menyebutnya. Selama
peran `quarantined`, loop penjaga agent (tiap 5 detik) menulis lagi berkas
atau baris yang hilang atau berubah (bila gagal, dicoba lagi paling sering
semenit sekali), dan semenit sekali (serta segera setelah menulisnya)
memeriksa dengan `mysqld --print-defaults` bahwa `init_file` terakhir yang
dibaca mysqld memang berkas agent dan berkas itu bisa dibaca pengguna MySQL.
mysqld juga membaca `~/.my.cnf` milik akun layanannya (akun dari opsi
`user`; bila tidak ada, `mysql`, karena agent berjalan sebagai root), jadi
pemeriksaan itu dijalankan dua kali: sekali sebagai root dengan
`HOME=/nonexistent` (berkas opsi sistem), lalu sebagai akun layanan itu
sendiri (uid, gid dan grup tambahannya) dengan `HOME` akun tersebut. Root
tidak pernah membuka berkas yang disebut akun itu, dan mysqld yang
berjalan sebagai akun itu melewati tanpa pesan berkas opsi sistem yang
tidak bisa dibacanya; karena itu kunci dianggap terjamin hanya bila kedua
hasil mengatakannya, dan yang pertama tidak terjamin memberi alasannya.
Setiap jalan dibatasi 10 detik dan 256 KiB keluaran. Keluaran yang lebih
besar membuat kunci "belum terjamin" dengan alasan "konfigurasi efektif
MySQL tidak bisa dibaca: keluaran --print-defaults terlalu besar"; id akun
layanan yang tidak bisa dibaca juga, dengan alasan "konfigurasi efektif
MySQL tidak bisa dibaca: id akun layanan MySQL <akun> tidak bisa dibaca:
<sebab>". Laporan ke panel memuat paling banyak
20 `init_file` milik operator dan alasan paling panjang 300 byte. Bila
mysqld hanya membaca satu berkas opsi, agent memeriksanya dengan
`--defaults-file`, sekali sebagai root; di sana `~/.my.cnf` tidak dibaca
dan langkah akun layanan ini dilewati. Nama opsi
dibaca dengan semua awalan yang diterima mysqld (`loose-`, `skip-`,
`disable-`, `enable-`, `maximum-`). `init_file` berawalan yang dibaca
sesudah baris agent membuat kunci "belum terjamin". Awalan `maximum-` pada
`init_file` di mana pun juga membuat kunci "belum terjamin": mysqld menolak
menyala dengan opsi itu. Bila berkas kunci hanya disebut oleh opsi berawalan yang
ditulis orang (misalnya `--loose-init-file`), alasannya berbunyi: "baris
init_file agent tidak dibaca mysqld; --print-defaults hanya memuat <opsi>,
yang ditulis di luar agent". Home akun layanan di atau di bawah `/home`, `/root`
atau `/run/user` yang tidak bisa didaftar agent, atau kosong, membuat kunci
"belum terjamin" juga: `ProtectHome` di unit systemd agent menyembunyikan
direktori itu, jadi `~/.my.cnf` di sana tidak bisa diperiksa. Akun layanan
yang tidak ditemukan, akun tanpa direktori home, atau `~/.my.cnf` yang
menyebut user lain juga membuat kunci "belum terjamin".

Untuk MySQL yang dijalankan systemd, agent juga memeriksa unit yang sudah
dimuat (termasuk drop-in-nya) dengan `systemctl show` dan `systemctl
show-environment`. Kunci tetap terjamin pada unit bawaan paket MySQL. Kunci
menjadi "belum terjamin" bila unit itu menjalankan program selain mysqld
atau tidak punya tepat satu ExecStart; `User=`-nya berbeda dari opsi user;
mysqld diberi --init-file, --defaults-file yang tidak memuat kunci,
--defaults-extra-file, --no-defaults, --defaults-group-suffix atau --user
lain (juga lewat variabel seperti `$MYSQLD_OPTS`); lingkungannya menyetel
MYSQL_HOME, MYSQL_GROUP_SUFFIX atau HOME lain; atau unit memakai
RootDirectory/RootImage. Alasannya berbunyi: "layanan <unit> <temuan>, jadi
belum pasti MySQL membaca kunci start saat menyala. <jalan keluar>".
<temuan> salah satu dari: "memakai User=<user>, bukan <akun>", "memberi
mysqld opsi <opsi>", "menjalankan <program>, bukan mysqld <jalur>", "tidak
punya tepat satu ExecStart", "menyetel <variabel> di lingkungannya",
"memakai <setelan>=<nilai>". <jalan keluar> salah satu dari: "Kembalikan unit
atau drop-in itu (lihat `systemctl cat <unit>`), lalu jalankan `sudo
systemctl daemon-reload`", "Jalankan `sudo systemctl unset-environment
<variabel>`", atau "Hapus setelan <variabel> dari <berkas>". Bila berkas unit
sudah diubah tetapi belum dimuat: "unit <unit> sudah berubah di disk tetapi
belum dimuat systemd, jadi belum pasti MySQL membaca kunci start saat
menyala. Jalankan `sudo systemctl daemon-reload`". Bila unit, variabelnya
atau EnvironmentFile-nya tidak bisa dibaca (termasuk berkas yang tidak ada bagi
agent karena letaknya di `/root`, `/home`, `/run/user`, `/tmp` atau `/var/tmp`,
yang disembunyikan `ProtectHome` dan `PrivateTmp` pada unit agent; sebabnya
ditulis "<berkas> tidak terlihat oleh agent (ProtectHome/PrivateTmp)"): "cara systemd menyalakan <unit>
tidak bisa diperiksa (<sebab>), jadi belum pasti MySQL membaca kunci start
saat menyala; minta administrator server memeriksa `systemctl show <unit>`".
Agent memeriksa lagi semenit sekali.

Yang tetap tidak terlihat oleh agent sebelum MySQL menyala: opsi yang
diberikan skrip init atau mysqld_safe sendiri kepada mysqld, mount unit yang
menutupi berkas konfigurasi (BindPaths dan sejenisnya), dan MySQL yang
dinyalakan dengan tangan di luar layanannya. Bila
start seperti itu melewati kunci, penjaga mengunci lagi dalam sekitar 5
detik selagi agent berjalan dan melaporkannya; selagi agent tidak berjalan
tidak ada jaring. Sejak itu baris Kunci start berkata "belum terjamin"
sampai start berikutnya yang tidak terlihat melewati kunci, jadi satu sebab
membuka dua peringatan: "kunci start tidak dipakai MySQL" dan "belum
terjamin terkunci". Keduanya tertutup oleh start seperti itu.
Alasan untuk start yang melewati kunci berbunyi: "Pada start terakhir yang dilihat agent, MySQL tidak menjalankan berkas kunci start, dan agent tidak menemukan sebabnya. Minta administrator MySQL memeriksa unit <nama> dan drop-in-nya; alasan ini berakhir sesudah start berikutnya yang tidak terlihat melewati kunci, selagi agent berjalan". Unit atau skrip disebut hanya bila namanya salah satu nama tetap yang dikenal agent (skrip init: "skrip <nama>"); selain itu kalimatnya menyebut "perintah yang menjalankan mysqld". Alasan lain yang berasal dari `my.cnf` di direktori dasar MySQL (dibaca mysqld_safe, misalnya saat boot) berakhir dengan: "; pemeriksaan ini ikut membaca '<jalur>', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)"; bila jalurnya tidak muat, <jalur> diganti "my.cnf di direktori dasar MySQL".
Kunci juga baru dianggap terjamin sesudah direktori berkas kunci dan direktori
konfigurasi MySQL tersimpan ke disk. Bila itu gagal, alasannya berbunyi: "kunci start sudah ditulis, tetapi direktorinya tidak bisa disimpan ke disk (<sebab>), jadi kunci itu bisa hilang bila listrik padam". Agent mencoba lagi semenit sekali; periksa disk server itu.
Perubahan keadaan kunci start dilaporkan ke panel saat itu juga, dan laporan
pertama setelah agent menyala sudah memeriksa kunci itu. Direktori yang
namanya memuat `#`, tanda kutip, garis miring terbalik atau karakter kendali
tidak dipakai untuk kunci start (baris opsi MySQL akan terpotong di sana);
baris **Kunci start** lalu menulis alasannya. Halaman server master lama menampilkan baris
**Kunci start**: "Terkunci", atau "belum terjamin" beserta alasannya; yang
kedua membuka peringatan Kritis "master lama belum terjamin terkunci saat
MySQL menyala. Selama agent-nya tidak tersambung, jangan nyalakan MySQL-nya;
bila MySQL-nya sedang menyala, pastikan tidak ada aplikasi yang menulis ke
server itu".

Saat MySQL master lama menyala, putaran penjaga pertama memasang
`read_only` dan `super_read_only` dengan `SET PERSIST` lalu menilai caranya
menyala. Agent menyimpan hasilnya di `/var/lib/dbpanel/start-result`: hasil
terburuk sejak karantina dan start terakhir tiap jenis yang buruk. Urutannya
dari yang terburuk: sempat bisa ditulis (`late`), gagal menyala (`failed`),
menyala tanpa kunci start (`bypassed`), normal (`ok`). Setiap laporan
pemantauan dari server yang dikarantina membawa hasil itu. Jadi hasilnya
tidak hilang bila panel belum tersambung, bila kiriman kejadian dari agent
hilang, atau bila agent dimulai ulang. Bila berkas itu gagal ditulis, agent
mencobanya lagi tiap putaran penjaga. Karantina baru lewat agent menghapus
hasil lama, kecuali pin tidak bisa dibaca. `set-role quarantined` saat agent
mati tidak menghapusnya. Hasil yang tersimpan tetapi tidak terbaca ditimpa
hasil berikutnya, dengan peringatan di log agent.

Panel membuka dan menutup peringatan menyala menurut hasil itu, setiap kali
menerima laporan pemantauan. Hasil menyala yang berubah dihitung sebagai
perubahan: agent mengirim laporan pada pemeriksaan berikutnya (paling lama
satu interval pemeriksaan, bawaan 15 detik; lihat "Kecepatan" di
"Pemantauan"), juga di server yang dikarantina. **Periksa sekarang** di
halaman server meminta laporan saat itu juga. Dari laporan, panel membuka
paling banyak 5 peringatan menyala sejenis per server sekaligus, lalu
satu tiap 10 menit, supaya agent yang laporannya berganti-ganti tidak
membanjiri daftar peringatan; start yang tertahan batas itu dibuka begitu
batasnya mengizinkan bila laporan masih menyebutnya, dan peringatan
pertama sejenis untuk sebuah server selalu terbuka saat itu juga.

Bila salah satu bendera sempat mati (seseorang membukanya, atau kunci
tidak berlaku), panel membuka peringatan Kritis berlabel **Master lama
sempat bisa ditulis**. Pesannya menurut kejadiannya:

- MySQL menyala bisa ditulis: "master lama sempat bisa ditulis saat
  menyala; jalankan Periksa data tertinggal".
- Bendera dimatikan selagi MySQL berjalan: penjaga karantina membaca
  `super_read_only` dan `read_only` di setiap putaran (5 detik) dan
  memasangnya lagi tanpa bertanya, lalu panel menulis "MySQL master lama
  sempat tidak terkunci selagi berjalan; agent sudah menguncinya lagi.
  Tulisan yang masuk selama itu tidak ada di master baru: jalankan Periksa
  data tertinggal". Peringatan itu terbuka pada putaran penjaga sesudahnya
  (sekitar 10 detik sesudah bendera dimatikan).
- Penjaga tidak bisa memeriksa atau memasang lagi bendera selama tiga
  putaran berturut-turut (login atau hak akun MySQL agent ditolak,
  pernyataannya tertahan, atau MySQL tidak menjawab perintahnya): "Agent
  tidak bisa memeriksa atau memasang lagi kunci baca-saja master lama ini
  (login atau hak akun MySQL agent ditolak, atau MySQL tidak menjawab
  perintahnya); master lama mungkin bisa ditulis. Jalankan di server itu:
  sudo dbpanel agent reset-admin. Sesudah itu jalankan Periksa data
  tertinggal". Selama keadaannya berlanjut, laporan itu diulang paling
  sering sekali per 10 menit. Sesudah bangun ulang mengganti akun MySQL
  dan sampai **Hubungkan MySQL** dijalankan lagi, penjaga tidak bisa masuk
  dan tidak melaporkannya (itu jalan biasa bangun ulang).
- Bangun ulang sudah mulai mengganti data server itu: "master lama sempat
  bisa ditulis; bangun ulang sudah mulai mengganti data server ini, jadi
  tulisan itu tidak bisa diperiksa lagi. Bila agent lalu menolak
  mengakhiri karantina, mulai lagi Bangun ulang sebagai replika; atau hapus
  server ini".
- Topologinya sudah promote lagi (lihat "Promote kedua …" di "Promote"):
  "master lama sempat bisa ditulis; topologi ini sudah promote lagi, jadi
  tulisan itu tidak bisa diperiksa lagi dari panel. Hapus server ini".

Peringatan itu tertutup setelah **Periksa data tertinggal** dijalankan
sesudahnya ("Periksa data tertinggal sudah dijalankan"), atau saat server
itu tidak lagi master lama. Ia juga tertutup begitu bangun ulang mulai
mengganti data server itu ("bangun ulang sudah mulai mengganti data server
ini; tulisan itu tidak bisa diperiksa lagi"), atau topologinya promote lagi
("topologi ini sudah promote lagi; tulisan itu tidak bisa diperiksa lagi
dari panel"). Peringatan "Agent tidak bisa memeriksa …" tidak tertutup
oleh kedua hal terakhir itu, karena masalahnya masih ada. Kejadian
berikutnya yang membuat master lama bisa ditulis membuka peringatan baru.
Selama peringatan itu terbuka formulir **Bangun ulang**, dialog **Ulangi
dari tahap ini** dan **Setujui** pada bangun ulangnya, dan dialog **Hapus**
tidak memercayai hasil **Periksa data tertinggal** yang lebih lama:
semuanya memperingatkan bahwa tulisan sejak itu belum diperiksa.

Penjaga yang memasang bendera lagi juga mengunci admin yang sengaja
membukanya dengan tangan: master lama terkunci lagi dalam beberapa detik
dan peringatan Kritis terbuka. Cara yang benar untuk membuka master lama
tetap `set-role` (lihat "Memakai lagi server yang dihapus saat masih
dikarantina"). Pekerjaan agent sendiri (memuat salinan saat bangun ulang)
dan ketiga perintah di server (`drop-database`, `grant-admin`,
`reset-admin`) membuka `super_read_only` dengan sah sambil memegang berkas
kunci `/var/lib/dbpanel/agent/lift.lock`; penjaga tidak mengunci di tengah
pembukaan itu dan tidak melaporkannya. Bila berkas kunci itu tidak bisa
dibuka agent (misalnya disk penuh) dan tidak ada pembukaan oleh agent itu
sendiri yang sedang berjalan, tidak ada pembukaan sah yang terbukti:
penjaga memasang lagi `super_read_only` seperti biasa dan mencatat sebabnya
di log agent. `read_only` tetap menyala selama
pembukaan itu: penjaga memasangnya lagi bila mati, juga di tengah
pembukaan, dan melaporkannya.

Laporan menyala yang tidak bisa dibaca panel diperlakukan sebagai yang
terburuk (sempat bisa ditulis, atau gagal menyala). Bila `@@init_file` bukan
berkas agent padahal berkas itu sudah ada sebelum mysqld menyala (misalnya
`--init-file` di baris perintah layanan, yang mengalahkan baris agent dan
tidak terlihat oleh agent selama MySQL mati), peringatannya "kunci start
tidak dipakai MySQL; periksa opsi layanan".

Yang perlu diketahui:

- **Jangan menghapus berkas atau baris itu.** Bila berkas dihapus saat agent
  berjalan, agent menulisnya lagi dalam beberapa detik. Bila berkas
  dihapus (atau tidak bisa dibaca mysqld) saat agent mati, MySQL menolak
  menyala ("Failed to open the bootstrap file") sampai agent hidup dan
  menulisnya lagi; selama MySQL mati, penjaga membaca berkas log error MySQL (juga
  baris yang lebih tua dari berkas yang baru ditulisnya lagi; log dibaca
  hanya bila berkas biasa, bukan symlink atau FIFO) dan panel membuka
  peringatan Kritis "MySQL master lama gagal menyala karena berkas kunci
  tidak terbaca" dengan langkah perbaikannya. Arah gagal ini
  aman bagi data. Penjaga hanya bisa membaca log bila MySQL menulisnya ke
  berkas. Bila log error itu tidak bisa dibaca (berkasnya tidak ada, symlink
  yang tidak dibaca agent, bukan berkas biasa, atau gagal dibaca), atau
  pengaturan MySQL tidak menyebut nama berkasnya, MySQL yang gagal menyala
  tidak bisa dikenali. Selama agent belum berhasil masuk ke MySQL, panel
  membuka peringatan **Log error MySQL master lama tidak terpantau** (di
  Telegram: "log error MySQL master lama tidak terpantau") dan halaman
  server menampilkan pesan yang sama. Isinya, diawali "Pesan dari agent:",
  salah satu dari: "Log error MySQL tidak terbaca: <berkas> (<sebab>). Agent
  belum berhasil masuk ke MySQL di server ini, dan dari log itu tidak bisa
  dipastikan apakah MySQL gagal menyala. Periksa MySQL dan berkas log itu di
  server ini." atau "Agent tidak bisa memantau kegagalan menyala MySQL di
  server ini: pengaturan MySQL yang dibaca agent tidak menyebut nama berkas
  log error (log_error), misalnya karena MySQL menulis log ke stderr atau
  journal. Agent belum berhasil masuk ke MySQL di server ini, dan tidak bisa
  memastikan apakah MySQL gagal menyala. Periksa MySQL di server ini."
  Laporan itu tidak mengubah kunci atau karantina apa pun. Peringatan
  tertutup begitu log terbaca atau MySQL menjawab, dan snooze mendiamkannya
  seperti peringatan biasa. Bila barisnya dihapus saat agent berjalan, agent
  menulisnya lagi; bila dihapus saat agent mati, MySQL menyala tanpa kunci
  start: ia tetap baca-saja hanya bila `read_only` dan `super_read_only`
  ON sempat tersimpan (`SET PERSIST`) sebelumnya, dan agent melaporkan
  "sempat bisa ditulis" begitu tersambung bila tidak. Untuk melepas kunci
  start saat agent tidak bisa dijalankan, ikuti "Melepas kunci start dengan
  tangan" di bawah.
- **AppArmor dan SELinux.** Kunci start baru diuji pada MySQL 8.0 (8.0.46)
  tanpa AppArmor atau SELinux yang ditegakkan. Bila mysqld dibatasi
  AppArmor, agent hanya menganggap kunci terjamin bila berkasnya di bawah
  `/etc/mysql/` (yang dibaca profil bawaan paket); di bawah SELinux hanya
  bila label berkasnya `mysqld_etc_t`. Selain itu baris **Kunci start**
  menulis "belum terjamin" dengan alasan "mungkin ditolak profil
  AppArmor/SELinux mysqld". Bila profil memang menolak berkasnya, MySQL
  master lama tidak menyala dan panel memperingatkan: data aman, tetapi
  **Periksa data tertinggal** tertunda sampai diperbaiki.
- **Melepas kunci.** Kunci dilepas oleh loop penjaga, bukan sekali jalan:
  begitu peran bukan lagi `quarantined` (misalnya setelah **Bangun ulang
  sebagai replika**) dan MySQL yang hidup terbukti menyimpan kedua bendera
  ON. Sebelum itu kunci tetap, apa pun perannya; jadi `set-role replica`
  saat MySQL mati tidak membuat MySQL menyala bisa ditulis. `set-role
  master` melepasnya saat itu juga (lihat "Peran dan sumber yang dipin").
  Replika yang kunci start-nya masih ada tidak bisa dipilih sebagai
  kandidat promote.
- **Hapus server** tidak melepas karantina dan kunci start master lama,
  baik MySQL-nya hidup maupun mati: selama kunci start terjamin, MySQL-nya
  tetap menyala baca-saja sampai seseorang mengubah perannya di server
  itu. Dialog hapus mengatakannya, dan bila laporan terakhir server itu
  tidak menyebut kunci start "Terkunci", mengatakan bahwa baca-saja tidak
  terjamin (lihat "Memakai lagi server yang dihapus saat masih
  dikarantina" di bawah).

Halaman server master lama memuat kotak **Master lama** dengan:

- **Periksa data tertinggal:** membandingkan GTID master lama dengan master
  baru dan merangkum transaksi yang tidak sampai ke master baru dari binlog
  (jumlah transaksi, tabel dan jumlah baris, rentang waktu; isi baris tidak
  ditampilkan). Hasilnya "Tidak ada data tertinggal" atau, misalnya, "Ada 1
  transaksi yang tidak sampai ke master baru, menyentuh simrs.pasien (1
  baris), antara 09:41:20 dan 09:41:20". Pada promote terencana hasilnya
  selalu kosong. Bila ada transaksi tetapi hasilnya tidak bisa disimpan
  agent di server itu, pemeriksaan gagal dengan "hasil Periksa data
  tertinggal tidak bisa disimpan di server ini (<berkas>: <sebab>), jadi
  Amankan data tertinggal belum bisa dijalankan; perbaiki sebabnya di
  server itu, lalu jalankan Periksa data tertinggal lagi".
- **Amankan data tertinggal** (bila ada): menulis transaksi itu sebagai
  berkas SQL di `/var/lib/dbpanel/salvage` di server master lama, yang bisa
  dijalankan dengan `mysql` dan berisi komentar yang bisa dibaca untuk tiap
  baris. Agent hanya menulis transaksi yang ditemukan **Periksa data
  tertinggal** terakhir di server itu (set GTID-nya disimpan agent di
  `/var/lib/dbpanel/salvage/leftover-gtid`, 0600, dan dibaca lagi setiap
  kali), satu
  salvage sekaligus, dan direktori itu paling banyak 8 GiB (salvage
  ditolak bila sudah penuh, dan dihentikan lalu berkasnya dihapus bila
  akan melewatinya; satu berkas paling besar 2 GiB). Berkas disimpan 7
  hari. Daftar berkas di halaman yang sama punya
  tombol **Unduh** (lewat HTTPS, dialirkan dari agent tanpa disimpan di
  panel) dan **Hapus**; keduanya meminta kata sandi panel untuk berkas itu
  saja, karena berkas itu bisa jadi satu-satunya salinan data tertinggal.
  Bila versi agent server itu berbeda dari panel, daftar tidak dibaca dan
  halaman menulis "Agent perlu dimutakhirkan".
  Hasil **Periksa** itu milik satu karantina: catatannya memuat sumber
  yang dipin dan id karantina (`/etc/dbpanel/quarantine-id`, dibuat
  **Periksa** pertama). Sesudah `set-role` (peran apa pun), sesudah server
  itu dikarantina lagi, atau sesudah agent diperbarui selagi server itu
  dikarantina, **Amankan** menolak dengan "… Jalankan Periksa data
  tertinggal dulu" (penolakan lengkapnya "Periksa data tertinggal
  (mysql.leftover) belum menemukan transaksi di agent ini; salvage hanya
  mengambil transaksi yang ditemukan pemeriksaan terakhir. Jalankan Periksa
  data tertinggal dulu"); jalankan **Periksa data tertinggal** sekali lagi.
- **Bangun ulang sebagai replika:** formulir "Buat replika" dari master
  baru dengan master lama sebagai tujuan. Semua data MySQL di master lama
  dibuang, dan yang disalin dari master baru hanya database yang dipilih untuk
  direplikasi (bila semua dipilih: semuanya); konfirmasi menyebut koneksi aplikasi
  yang masih ada dan data tertinggal yang belum diperiksa atau belum
  diamankan, lalu meminta kata sandi dan nama server. Bangun ulang juga
  butuh persetujuan root di master lama (lihat "Persetujuan di server untuk
  bangun ulang" di bawah); tombolnya baru aktif setelah disetujui. Bila
  daftar koneksi master lama tidak lengkap dan kosong (masih ada koneksi, atau daftarnya
  tidak bisa dipastikan), formulir juga meminta centang "Saya paham N
  koneksi masih ada dan tulisannya hilang" (atau pernyataan bahwa
  koneksinya tidak bisa dipastikan); tanpa centang itu bangun ulang
  ditolak dan tidak ada yang dimulai. Panel membaca ulang daftar koneksi
  saat pekerjaan dimulai dan saat **Ulangi**, dan menolak tanpa centang
  bila koneksi muncul lagi. Bila salinan sudah selesai dan pekerjaan hanya
  menunggu MySQL dihubungkan ulang, persetujuannya tidak meminta centang itu:
  tidak ada lagi data yang dibuang. Setelah bangun ulang, agent melepas kunci
  start (di atas) begitu MySQL-nya terbukti menyimpan baca-saja. Berkas yang sudah
  diamankan tidak ikut dihapus: setelah bangun ulang daftarnya tetap
  tampil di halaman server itu, dengan **Unduh** dan **Hapus**, sampai
  berkasnya habis masa simpan 7 hari. Selama seluruh pemuatan salinan
  (bukan hanya sesaat) agent membuka `super_read_only` master lama agar
  pemuatan bisa menulis; `read_only` tetap menyala, jadi akun aplikasi
  biasa tetap tidak bisa menulis. Akun yang punya `CONNECTION_ADMIN` atau
  `SUPER` (misalnya root MySQL, atau akun admin panel) bisa menulis ke
  server itu selama waktu tersebut, dan tulisannya tidak terdeteksi bila
  masuk ke database yang disalin; karena itu alihkan semua aplikasi dan
  jangan memakai akun-akun itu selama bangun ulang. Penjaga karantina tidak
  mengunci di tengah pemuatan itu. Sesudahnya ia kembali baca-saja dan
  menjadi replika master baru. Pin peran agent baru menjadi `replica` bila
  salinan dari master baru berhasil di agent yang sama, memang mengganti
  semua database di server itu, dan server itu tidak sempat tidak terkunci
  selama atau sesudah salinan (lihat akhir "Persetujuan di server untuk
  bangun ulang"). Selama itu server tetap tampil sebagai master lama yang
  dikarantina, dengan kalimat "Bangun ulang sebagai replika sedang
  berjalan." di kotak ini.
- **Hapus server:** menghapus server dari panel. Panel tidak meminta agent
  melepas pin `quarantined`, jadi server itu tetap dikarantina dan kunci
  start-nya (bila terpasang) tetap ada; MySQL-nya tetap baca-saja selama kunci itu
  terjamin (lihat "Memakai lagi server yang dihapus saat masih
  dikarantina" di bawah). Seperti bangun
  ulang, baru tersedia setelah **Sudah saya alihkan**.

**Prasyarat bangun ulang.** Form **Bangun ulang sebagai replika**
menampilkan daftar **Prasyarat** (lihat "Prasyarat" di "Promote").
Barisnya: Versi agent, Pemeriksaan sertifikat TLS, Ruang disk, Akun panel,
performance_schema, Cadangan (backup), Persetujuan di server, Port MySQL
master, Log audit, dan Cadangan panel.key. Baris **Cadangan (backup)**
menilai folder cadangan master baru, sumber salinannya. Bila folder itu
belum diisi, form meminta centang "Saya sudah memastikan ada cadangan
(backup) terbaru". Baris **Persetujuan di server** kuning ("Persetujuan di
server <server> belum diperiksa.") sampai panel menanyai agent master lama,
merah ("Belum disetujui di server <server>.") bila root belum menyetujui,
dan "Terpenuhi" sesudah root menyetujuinya (lihat di bawah). Selama ada
baris "Belum terpenuhi", tombol **Bangun ulang sebagai replika** mati.
**Setujui** dan **Ulangi** pekerjaan bangun ulang menilai daftar itu lagi.

#### Master lama terbuka kembali

Server yang dikarantina bisa melapor terbuka lagi: mesinnya dipulihkan dari
salinan atau snapshot dari sebelum promote, atau root sengaja membukanya di
server itu. Panel menilainya dari laporan agent: peran yang dipin `master`,
atau MySQL hidup dan tidak baca-saja penuh. Kunci start yang tidak terbaca
atau tidak terjamin bukan tanda itu (peringatannya lain), dan laporan yang
tidak bisa dibaca bukan tanda apa pun.

Panel lalu membuka peringatan Kritis "master lama terbuka kembali", yang
tidak bisa dibungkam dengan Jangan ganggu:

"Server <server>, master lama yang menurut panel sudah dikarantina, sempat
melapor sebagai master atau tidak baca-saja penuh. Sebabnya bisa dua: ia
dipulihkan dari salinan atau snapshot lama, atau sengaja dibuka di server
itu. Tulisan yang masuk ke server itu selama terbuka tidak ada di master
baru: periksa aplikasi mana yang tersambung ke sana."

Sisanya mengikuti keadaan yang dilaporkan:

- Peran `master` atau `quarantined`: "Bila server itu tidak boleh ditulis
  aplikasi, tekan "Pasang karantina lagi" di halaman server itu (tombol itu
  ada selama agent-nya tersambung dan melapor)."
- Agent mencatat root membukanya: "Agent server itu mencatat server ini dibuka
  dengan sengaja oleh root, dengan perintah di sana. Pastikan aplikasi hanya
  menulis ke satu server."
- Agent memastikan server itu kembali tanpa catatan pembukaan: "Agent server
  itu kembali tanpa catatan pembukaan dan tidak mengenal promote itu:
  kemungkinan mesinnya dipulihkan dari salinan atau snapshot dari sebelum
  promote."
- Peran `unassigned` atau `replica`: "Tombol "Pasang karantina lagi" tidak
  bisa dipakai karena peran yang dipin di server itu <peran>. Bila server itu
  harus dikunci, jalankan di server itu: sudo dbpanel agent set-role
  quarantined, lalu sudo dbpanel agent set-source <host:port master baru>."
- Pin tidak terbaca: "Pin peran di server itu tidak bisa dibaca, jadi
  karantina tidak bisa dikirim ke sana. Putuskan aplikasi dari server itu bila
  aplikasi tidak boleh menulis ke sana."
- Selama belum terkunci, selalu: "Panel tidak menguncinya sendiri; Anda yang
  memutuskan."
- Cara membiarkannya terbuka, satu di antara: bila agent mencatat root
  membukanya, "Bila server itu memang sengaja dibuka, jangan kunci; tekan
  "Server ini memang dibuka dengan sengaja" di halaman server itu untuk menutup
  peringatan ini."; bila server itu boleh dihapus (aplikasi sudah dinyatakan
  dialihkan, dan bukan server panel), "Bila justru server itu yang dipakai
  aplikasi, jangan kunci; sesudah aplikasi tidak lagi menulis ke <master baru>,
  hapus server itu dari panel."; selain itu "Bila justru server itu yang dipakai
  aplikasi, jangan kunci; biarkan terbuka. Peringatan ini tetap terbuka selama
  server itu terbuka."

Sesudah laporan terbaca baca-saja penuh lagi, pesannya berakhir "Sekarang
server itu terbaca baca-saja penuh lagi.", ditambah "Jalankan "Periksa data
tertinggal" di halaman server itu." bila pemeriksaan itu masih ditawarkan.
Peringatan itu lalu ditutup dengan keterangan "server itu terbaca baca-saja
penuh lagi; tulisan yang sempat masuk tidak ada di master baru". Ia juga
berakhir bila peran server di panel berubah (dibangun ulang, dihapus, atau
dijadikan master lewat promote berikutnya).

**Kapan panel mengunci sendiri.** Untuk master lama yang karantinanya sudah
tercatat terpasang lalu terbuka lagi: tidak pernah. Panel hanya memperingatkan
dan menawarkan tombol "Pasang karantina lagi"; Anda yang memutuskan. Panel tidak
bisa tahu kapan server itu dibuka atau dipulihkan, hanya kapan ia pertama kali
melihatnya, jadi mengunci sendiri bisa mengunci server yang sedang dipakai
aplikasi.

Karantina yang belum tercatat terpasang (tertunda) lain: panel mengirimnya
setiap kali agent server itu tersambung, dan berkala selama belum berhasil.
Saat tersambung, panel menunggu laporan pertama agent itu paling lama 5 detik;
bila tidak ada laporan atau tidak terbaca, karantina tetap dikirim. Termasuk di
sini server yang sudah menerima karantina tetapi jawabannya hilang, lalu
dipulihkan dari salinan lama. Satu pengecualian: bila laporan terakhir yang
dipegang panel jelas menunjukkan root membuka server itu atau mengubah perannya
sesudah master baru bisa ditulisi, karantina tidak dikirim, dan peringatan serta
tombolnya muncul. Agent juga menolak sendiri kiriman yang tidak atas tombol
operator bila ia mencatat pembukaan seperti itu: "karantina ditolak: root membuka
server ini atau mengubah perannya sesudah promote itu, dan pengiriman ini bukan
atas tombol operator; server tidak diubah. Bila harus dikunci, jalankan di sini:
sudo dbpanel agent set-role quarantined, lalu sudo dbpanel agent set-source
<host:port master baru>". Bila waktu pelepasan yang tercatat lebih baru daripada
jam server itu: "karantina ditolak: waktu pelepasan oleh root yang tercatat lebih
baru daripada jam server ini, jadi umurnya tidak diketahui; server tidak diubah.
Bila harus dikunci, jalankan di sini: sudo dbpanel agent set-role quarantined,
lalu sudo dbpanel agent set-source <host:port master baru>". "Ulangi dari tahap ini" pada
promote yang selesai sebagian mengikuti aturan yang sama: tidak mengirim
karantina ke server yang tertahan (log pekerjaannya: "Karantina tidak dikirim ke
master lama <server>: agent-nya melaporkan root membukanya atau mengubah
perannya sesudah master baru bisa ditulisi. Ulangi tidak menguncinya; pastikan
aplikasi hanya menulis ke satu server."), dan tidak mengirim ulang karantina
yang sudah terpasang. Pembukaan sebelum master baru bisa ditulisi, catatan yang
tidak terbaca atau tanpa waktu, agent versi lama, dan tidak adanya laporan tidak
menahan apa pun.

Bila waktu pelepasan yang tercatat di server itu lebih baru daripada jam
server itu sendiri (jamnya sempat maju), karantina tetap ditahan, tetapi panel
tidak bisa tahu seberapa lama pelepasan itu. Sebabnya lalu tertulis "waktu
pelepasan oleh root (unlock-master atau set-role) yang dicatat agent-nya lebih
baru daripada jam server itu sekarang sehingga umurnya tidak bisa diketahui";
statusnya "Master lama setelah promote yang belum dikarantina; waktu pelepasan
oleh root yang tercatat di sana lebih baru daripada jam server itu, jadi
karantinanya tidak dikirim selama agent melaporkan itu"; penjelasannya "Server
ini master lama dari sebuah promote yang belum dikarantina. Waktu pelepasan
oleh root (unlock-master atau set-role) yang tercatat di server itu lebih baru
daripada jam server itu sekarang, jadi panel tidak bisa tahu seberapa lama
pelepasan itu; selama laporan itu, panel tidak mengirim karantina ke sana."; dan
log pekerjaan **Ulangi**: "Karantina tidak dikirim ke master lama <server>:
<sebab>. Ulangi tidak menguncinya; pastikan aplikasi hanya menulis ke satu
server."

Selain keadaan itu, teks keadaan tertahan menyebut sebabnya menurut laporan terakhir: selama server
itu terbaca terbuka, "agent-nya melaporkan root membuka server itu sesudah
master baru bisa ditulisi"; selain itu (misalnya sesudah `set-role replica` atau
`set-role unassigned` dengan MySQL baca-saja atau mati), "agent-nya mencatat
root mengubah perannya (unlock-master atau set-role) sesudah master baru bisa
ditulisi". Jalan untuk menguncinya juga mengikuti keadaan: tombol "Pasang
karantina lagi" bila tombol itu ada (agent tersambung, pin terbaca, peran bukan
`replica` atau `unassigned`), selain itu "jalankan di server itu: sudo dbpanel
agent set-role quarantined, lalu sudo dbpanel agent set-source <host:port master
baru>".

- Peringatannya: "Server <server>, master lama sebuah promote yang belum
  dikarantina: <sebab>, jadi panel tidak mengirim karantina ke sana selama
  laporan itu.".
- Halaman pengalihan: "Master lama belum dikarantina: agent-nya melaporkan root
  membukanya sesudah master baru bisa ditulisi, jadi panel tidak mengirim
  karantina ke sana. Pastikan aplikasi hanya menulis ke satu server.", atau bila
  tidak terbaca terbuka: "Master lama belum dikarantina: agent-nya mencatat root
  mengubah perannya (unlock-master atau set-role) sesudah master baru bisa
  ditulisi, jadi panel tidak mengirim karantina ke sana. Pastikan aplikasi hanya
  menulis ke satu server; cara menguncinya ada di halaman server itu.".
  Bila waktu pelepasan yang tercatat lebih baru daripada jam server itu:
  "Master lama belum dikarantina: waktu pelepasan oleh root (unlock-master atau
  set-role) yang dicatat agent-nya lebih baru daripada jam server itu sekarang
  sehingga umurnya tidak bisa diketahui, jadi panel tidak mengirim karantina ke
  sana. Pastikan aplikasi hanya menulis ke satu server; cara menguncinya ada di
  halaman server itu.".
- "Sudah saya alihkan" menjawab: "Master lama <server> belum dikarantina:
  <sebab>, jadi panel tidak mengirim karantina ke sana selama laporan itu.
  Pastikan aplikasi hanya menulis ke satu server; bila server itu harus
  dikunci, <jalan>.".
- Peringatan promote yang selesai sebagian: "master lama <server> belum
  dikarantina: <sebab>, jadi panel tidak mengirim karantina ke sana; Ulangi pun
  tidak; pastikan aplikasi hanya menulis ke satu server.".
- Hapus server ditolak dengan: "master lama ini belum dikarantina karena
  <sebab>; bila harus dikunci, <jalan>, atau hapus hanya bila server itu sudah
  mati dan tidak akan dihidupkan lagi (Hapus tanpa karantina)".

Agent mencatat pembukaan oleh root, beserta waktunya, pada `unlock-master` dan
pada `set-role` ke peran selain `quarantined`. Catatan dari sebelum promote
(misalnya ikut masuk ke snapshot) tidak dihitung.

**Server ini memang dibuka dengan sengaja.** Tombol itu ada di kotak Master
lama bila agent mencatat root membukanya dan peringatannya terbuka. Tidak ada
yang dikirim ke server: peringatan ditutup dengan keterangan "diakui: server itu
memang dibuka dengan sengaja", dan halaman server tetap mengatakan "Server ini
terbuka dan tidak dikunci panel: root membukanya dengan sengaja. Tulisan yang
masuk ke sini tidak ada di master baru.". Peringatan muncul lagi bila keadaannya
berubah (dibuka lagi, atau sempat terkunci lalu terbuka). Konfirmasinya: "Tutup
peringatan untuk <server>? Server ini tetap terbuka dan tidak dikunci panel;
pastikan aplikasi hanya menulis ke satu server. Peringatan muncul lagi bila
keadaannya berubah." Sesudahnya halaman berkata "Peringatan ditutup. Server ini
tetap terbuka dan tidak dikunci panel.", atau menolak dengan "Peringatan tidak
ditutup: agent server itu sekarang tidak melaporkan bahwa server ini terbuka
karena dibuka root sesudah promote."

**Pasang karantina lagi.** Tombol itu juga ada untuk karantina tertunda yang
tertahan. Ia meminta konfirmasi dengan kata sandi
panel. MySQL server itu dibuat baca-saja dan kunci startnya dipasang;
agent tetap memeriksa master baru seperti pada karantina pertama. Hasilnya:
"Karantina sudah terpasang lagi.", atau "Karantina sudah terpasang lagi,
tetapi kunci start belum terjamin; lihat peringatan di halaman server ini.",
atau "Karantina sudah dicatat di server itu; MySQL-nya tidak menjawab, jadi
baca-saja berlaku setelah MySQL hidup." (ditambah "Kunci start belum terjamin:
jangan biarkan aplikasi menulis ke server itu saat MySQL hidup."). Tombol
ditolak dengan "Karantina belum dipasang: masih ada pekerjaan yang berjalan di
server ini atau promote di topologinya; tunggu sampai selesai, lalu tekan
lagi." atau "Karantina tidak bisa dipasang lagi: server ini bukan master lama
yang karantinanya pernah terpasang, atau tidak ada master lain di
topologinya.".

**Teks lain di keadaan ini.** Status server: "Master lama setelah promote
melapor sebagai master atau tidak baca-saja penuh; jangan biarkan aplikasi
menulis ke sini", "Master lama setelah promote, terbuka: root
membukanya dengan sengaja dan panel tidak menguncinya; pastikan aplikasi hanya
menulis ke satu server", "Master lama setelah promote yang belum
dikarantina, dibuka root dengan sengaja; karantinanya tidak dikirim selama agent
melaporkan pembukaan itu", "Master lama setelah promote yang belum dikarantina,
perannya diubah root; karantinanya tidak dikirim selama agent melaporkan itu", "Master lama setelah
promote; terakhir terbaca terbuka dan keadaannya sekarang belum diketahui", "Master lama setelah
promote; MySQL-nya baca-saja, tetapi peran yang dipin di server itu <peran>,
bukan quarantined", atau "Master lama setelah promote; sedang dibangun ulang
sebagai replika". Penjelasannya: "Server ini master lama dari sebuah promote,
tetapi sekarang tidak terkunci penuh. Tulisan yang masuk ke sini tidak ada di
master baru." (saran: "Ikuti petunjuk di peringatan "Master lama terbuka
kembali""); "Server ini master lama dari sebuah promote. Peran yang dipin di
servernya bukan quarantined, jadi agent tidak menjaganya tetap terkunci."
(saran: "Bila server ini tidak boleh ditulis lagi, jalankan di server ini: sudo
dbpanel agent set-role quarantined, lalu sudo dbpanel agent set-source dengan
alamat dan port master baru"); atau "Server ini master lama yang sedang
dibangun ulang; MySQL-nya dibuka sementara untuk memuat data.". Untuk yang
dibuka root: "Server ini master lama dari sebuah promote yang dibuka root dengan
sengaja. Panel tidak menguncinya, dan tulisan yang masuk ke sini tidak ada di
master baru." (saran: "Pastikan aplikasi hanya menulis ke satu server"); "Server
ini master lama dari sebuah promote yang belum dikarantina. Agent-nya melaporkan
root membukanya dengan sengaja sesudah master baru bisa ditulisi; selama laporan
itu, panel tidak mengirim karantina ke sana." atau "Server ini master lama dari
sebuah promote yang belum dikarantina. Agent-nya mencatat root mengubah perannya
sesudah master baru bisa ditulisi; selama laporan itu, panel tidak mengirim
karantina ke sana." (saran: "Bila
server ini harus dikunci, jalankan di server ini: sudo dbpanel agent set-role
quarantined, lalu sudo dbpanel agent set-source dengan alamat dan port master
baru"); dan yang belum diketahui: "Server ini master lama dari sebuah promote.
Terakhir terbaca tidak terkunci penuh dan sekarang tidak ada laporan baru, jadi
panel tidak tahu apakah server ini terkunci." (saran: "Periksa server itu dan
agent-nya; jangan anggap server ini terkunci"). Judul kotak Master
lama menjadi "terbuka, tidak dikunci panel" atau "karantina pernah dipasang"
selama server itu terbaca terbuka atau peringatannya terbuka. Di kotak Master
lama, bila root yang membukanya: "Agent mencatat server ini dibuka dengan
sengaja oleh root. Memasang karantina lagi akan menguncinya.". Konfirmasi
tombol: "Pasang karantina lagi di <server>: MySQL-nya dibuat baca-saja dan
dipasang kunci start, sehingga aplikasi tidak bisa lagi menulis ke server ini.
Tekan hanya bila aplikasi memang memakai master baru. Tulisan yang sempat masuk
tidak ikut pindah.". Bila `unlock-master` tidak bisa mencatat
pembukaannya (MySQL tetap dibuka): "Perhatian: pembukaan ini tidak bisa dicatat
di direktori agent (<sebab>), jadi panel mungkin tidak tahu server ini sengaja
dibuka.".

#### Persetujuan di server untuk bangun ulang

Master lama yang dikarantina (quarantined) hanya bisa dibangun ulang
(rebuild) setelah root di server itu menyetujuinya. Bangun ulang membuang semua data MySQL
master lama. Karena itu panel saja tidak bisa memulainya. Root di master
lama harus melihat dari mana data penggantinya diambil, lalu menyetujuinya
di server itu.

1. Di halaman master lama, buka form **Bangun ulang sebagai replika**.
   Kotak **Persetujuan di server** menulis "Belum disetujui. Jalankan
   perintah ini di <server> sebagai root, lalu klik Periksa lagi:", lalu
   perintahnya, misalnya `sudo dbpanel agent approve 042917`, dan "Kode
   berlaku <N> menit lagi.". Tombol **Bangun ulang sebagai replika** belum
   bisa diklik. Form yang dibuka lewat tautan dari situs atau host lain tidak
   bertanya ke agent (pertanyaan itu bisa membuat permintaan baru di
   server); kotaknya hanya menulis "Klik Periksa lagi untuk melihat
   persetujuan di server." dengan tombol **Periksa lagi**.
2. Bila promote tadi promote darurat, jalankan dulu **Periksa data
   tertinggal** (dan **Amankan data tertinggal** bila ada) di halaman
   master lama.
3. Masuk ke master lama dan jalankan perintah dari form itu. Perintah
   selalu mencari alamat nama sumber di DNS saat itu (kecuali sumbernya
   alamat IP). Layar menampilkan nama server ini, perannya, sumber data
   (master baru, `host:port`) dan alamat IP sumber itu, lalu bahwa SEMUA
   data MySQL di server ini dibuang dan diganti, dan baris "Selama
   persetujuan berlaku (24 jam), panel juga boleh mengubah pengaturan
   replikasi, akun replikasi, pengaturan dan sertifikat MySQL di server
   ini, dan memulai ulang MySQL." Pastikan nama dan alamat itu memang
   master baru yang sekarang dipakai aplikasi. Perintah menolak sebelum
   bertanya, tanpa menulis apa pun (kode keluar 1), bila nama sumber
   mengarah ke lebih dari satu alamat ("Nama sumber <host:port> mengarah
   ke lebih dari satu alamat (<alamat>). Persetujuan hanya bisa diberikan
   bila nama itu mengarah ke satu alamat. Tetapkan satu alamat untuk nama
   itu di server ini (misalnya di /etc/hosts), lalu jalankan perintah
   approve ini lagi. Persetujuan tidak ditulis."), atau bila nama itu
   sekarang mengarah ke alamat lain daripada alamat yang dicatat saat
   karantina ("Nama sumber <host:port> sekarang mengarah ke <alamat>, bukan
   ke alamat yang dicatat saat karantina (<alamat tercatat>). Bila alamat
   baru itu memang master baru, jalankan: sudo dbpanel agent set-source
   <host:port>, lalu jalankan perintah approve ini lagi. Persetujuan tidak
   ditulis."). `set-source` dengan `host:port` yang sama menghapus alamat
   tercatat dan kodenya tetap berlaku; dengan `host:port` lain, form
   menampilkan kode baru.
4. Ketik `ya` lalu Enter. Jawaban lain, atau input kosong, membatalkan:
   "Dibatalkan; tidak ada yang disetujui."
5. Perintah menulis "Disetujui sampai <waktu>. Kembali ke panel dan klik
   Periksa lagi. Untuk membatalkan: sudo dbpanel agent approve batal".
   Persetujuan (dan `approve batal`) juga dicatat satu baris di log sistem
   (lihat di bawah).
6. Di form, klik **Periksa lagi**. Kotak itu kini menulis "Sudah disetujui
   di <server> untuk sumber <host:port> (<alamat>); berlaku <H> jam <M>
   menit lagi. Untuk membatalkan, jalankan di server itu: sudo dbpanel
   agent approve batal", dan tombol bangun ulang aktif.

Batas waktunya:

- Kode terdiri dari enam angka dan berlaku 30 menit. Selama berlaku dan
  sumber yang dipin tidak berubah, kodenya tetap sama. Setelah habis, form
  menampilkan kode baru.
- Persetujuan berlaku 24 jam, hanya untuk sumber dan alamat yang
  ditampilkan saat disetujui.
- Persetujuan yang waktunya lebih dari 5 menit di masa depan tidak
  berlaku. Periksa jam server itu.

Berkasnya ada di direktori pin, dalam format JSON, dan dibaca dengan aturan
yang sama dengan berkas pin:

- `/etc/dbpanel/rebuild-request`: permintaan yang ditulis agent, dengan
  `code` (kode), `source` (sumber yang dipin) dan `created` (waktu dibuat).
- `/etc/dbpanel/rebuild-approval`: persetujuan yang ditulis `approve`,
  dengan `source`, `addr` (alamat IP yang ditampilkan), `approved` (waktu
  disetujui) dan `expires` (waktu habis).

Alamat yang disetujui adalah alamat itu sendiri bila sumbernya alamat IP,
atau satu-satunya alamat hasil pencarian DNS nama sumber (yang harus sama
dengan alamat yang diverifikasi saat karantina, bila ada).

Untuk membatalkan persetujuan, jalankan di master lama:

```sh
sudo dbpanel agent approve batal
```

Perintah itu menghapus kedua berkas dan menulis "Persetujuan dan
permintaan bangun ulang di server ini dihapus.". Setiap `set-role` juga
menghapusnya, begitu pula karantina baru dari peran lain dan bangun ulang
yang selesai. Mencabut persetujuan tidak menghentikan pekerjaan bangun
ulang yang sudah berjalan. Untuk menghentikannya, batalkan pekerjaannya di
panel.

**Sesudah bangun ulang gagal atau dibatalkan, persetujuan berakhir.** Panel
meminta agent master lama mengakhiri persetujuan yang dipakai percobaan
itu, jadi percobaan berikutnya butuh persetujuan baru dari root. Log
pekerjaan lalu menulis salah satu dari empat kalimat ini:

- sesudah gagal: "Persetujuan root di server <server> untuk bangun ulang
  ini sudah diakhiri. Untuk mengulang: tekan "Ulangi dari tahap ini", lalu
  jalankan di server itu perintah approve dengan kode yang ditampilkan."
  **Ulangi dari tahap ini** lalu ditolak dan pekerjaan itu tetap gagal;
  halamannya menulis "Bangun ulang <server> butuh persetujuan di server
  itu. Jalankan di server itu sebagai root: sudo dbpanel agent approve
  <kode>, lalu coba lagi." dengan kode baru. Jalankan perintah itu di
  master lama, lalu tekan **Ulangi dari tahap ini** lagi;
- sesudah dibatalkan: "Persetujuan root di server <server> untuk bangun
  ulang ini sudah diakhiri. Untuk mengulang: buka form "Bangun ulang
  sebagai replika" pada master lama itu, klik "Periksa lagi", lalu
  jalankan di server itu perintah approve dengan kode yang ditampilkan.";
- bila agent tidak mengakhirinya (misalnya agent 0.2.0, atau agent tidak
  menjawab): "Persetujuan root di server <server> mungkin masih berlaku
  sampai 24 jam sejak disetujui. Bila bangun ulang tidak dilanjutkan,
  akhiri di server itu: sudo dbpanel agent approve batal";
- bila laporan baru agent master lama menunjukkan karantinanya sudah
  diakhiri (misalnya root menjalankan `set-role` di sana), panel tidak
  meminta apa pun dan menulis "Agent server <server> melaporkan
  karantinanya sudah diakhiri, tetapi jawaban itu tidak sampai ke panel;
  persetujuan root tidak diakhiri dari sini. Buka halaman server itu
  sebelum mengulang." Server itu tidak lagi dikarantina, jadi tidak ada
  persetujuan yang perlu diakhiri. Halaman servernya menunjukkan perannya
  sekarang.

`approve` yang menulis persetujuan dan `approve batal` masing-masing
menulis satu baris ke log sistem (syslog, fasilitas `auth`, tag
`dbpanel-agent`; misalnya `journalctl -t dbpanel-agent`): "rebuild approval
written" atau "rebuild approval cancelled", dengan `source`, `addr`,
`expires`, `request_created` (waktu dalam UTC), dan siapa yang
menjalankannya (`user` dan `sudo_uid` dari `sudo`, serta `uid`). Kodenya
tidak pernah dicatat. Bila log sistem tidak bisa ditulis, perintah menulis
"Peringatan: catatan ke log sistem gagal ditulis (<sebab>)." dan hasilnya
tetap. Agent juga mencatat di journal-nya setiap perintah panel yang lolos
karena persetujuan ("protected command allowed by the local rebuild
approval", dengan nama perintah, sumber dan waktu disetujui).

Persetujuan yang ada tidak berlaku lagi bila sumber yang dipin berubah, bila
nama sumber mengarah ke alamat lain (setiap alamat hasil DNS harus sama
dengan alamat yang disetujui) atau DNS-nya gagal, bila waktunya habis, bila
waktunya tidak masuk akal (lebih dari 5 menit di masa depan, atau masa
berlaku lebih dari 24 jam), bila server itu tidak lagi dikarantina, atau
bila berkasnya tidak bisa dipakai. Form lalu menulis "Persetujuan yang ada
di <server> tidak berlaku lagi: <alasan>." dan menampilkan kode baru.
Alasannya ditulis panel sendiri dari kode yang dikirim agent, bukan dari
kalimat agent: "masa berlakunya sudah habis", "sumber yang dipin di server
itu sudah berubah", "nama sumbernya sekarang mengarah ke alamat lain",
"alamat untuk nama sumbernya tidak ditemukan (DNS)", "waktu persetujuannya
di masa depan; periksa jam server itu", "masa berlakunya tidak wajar",
"server itu tidak lagi dikarantina", "berkas persetujuannya tidak bisa
dipakai", atau, untuk kode yang tidak dikenal panel ini (atau agent yang
belum mengirim kode), "alasannya tidak dikenali panel ini".

Jawaban agent yang tidak masuk akal bagi panel (misalnya kode yang bukan
enam angka, kode pada jawaban yang tidak membutuhkannya, sumber yang bukan
alamat IP atau nama host, atau permintaan yang waktunya sudah habis)
diperlakukan sebagai tidak terbaca: form menulis "Persetujuan di server
tidak bisa diperiksa sekarang; klik Periksa lagi." dan isinya dicatat di
log panel. Bila agent menolak pertanyaan itu dengan kalimatnya sendiri
(misalnya karena pin tidak bisa dibaca), form menulis "Persetujuan di
server tidak bisa diperiksa: agent <server> menolak permintaannya." dan
kalimat agent ditampilkan terpisah, diawali "Pesan dari agent <server>
(bukan dari panel):". Penolakan agent yang ditampilkan dengan kalimatnya
sendiri di form **Buat replika** dan di halaman pekerjaan (**Ulangi**,
**Setujui**, **Batalkan**), serta penolakan `mysql.releaseRole` di galat
pekerjaan, juga diawali label itu, dijadikan satu baris dan dipotong.

Panel memeriksa persetujuan saat bangun ulang dimulai, dan saat pekerjaan
bangun ulang yang gagal atau menunggu dijalankan lagi. Tanpa persetujuan
panel menolak dengan "Bangun ulang <server> butuh persetujuan di server
itu. Jalankan di server itu sebagai root: sudo dbpanel agent approve
<kode>, lalu coba lagi." Bila persetujuan habis di tengah bangun ulang,
langkah berikutnya gagal dengan "Server <server> dikarantina (quarantined):
langkah ini butuh persetujuan di server itu. Buka form Bangun ulang sebagai
replika, klik Periksa lagi, jalankan perintah yang ditampilkan di server
itu, lalu klik Ulangi." Kalimat itu tidak memuat kode, karena kegagalan
itu sendiri mengakhiri permintaan yang memegang kode lama. Setujui lagi
dengan kode baru dari form, lalu tekan **Ulangi dari tahap ini**.
**Ulangi** dan **Setujui** bangun ulang yang belum mulai membuang data
master lama juga meminta centang "Saya sudah memastikan ada cadangan
(backup) terbaru" bila baris **Cadangan (backup)** memintanya, seperti saat
bangun ulang dimulai.
Pekerjaan **Buat replika** (juga bangun ulang) yang parameternya tidak bisa
dibaca panel tidak bisa diulang atau disetujui. Catatan audit bangun ulang dan **Ulangi**
atau **Setujui**-nya menyimpan persetujuan yang dipakai keputusan itu
(`local_approval`, `local_approval_age_sec`). Bila panel tidak sempat membaca
persetujuan dari agent (permintaan ditolak lebih dulu, agent tidak
menjawab, atau jawabannya tidak bisa dipakai), kedua kolom itu tidak ada;
`local_approval: false` berarti agent terbaca dan tidak memegang
persetujuan (belum disetujui, atau agent menjawab persetujuan tidak
diperlukan).

Selama persetujuan berlaku, panel boleh menjalankan langkah bangun ulang
dan perintah lain yang butuh persetujuan (lihat "Mode ketat" di "Peran dan
sumber yang dipin"): itu yang disebut baris "Selama persetujuan berlaku (24
jam), …" di layar `approve`. Memasang MySQL dan menghapus akun selain akun
dump sementara tetap ditolak; satu pengecualian ialah salinan pertama
sebagian database, yang membuang akun `dbpanel_cek`, `dbpanel_r…` dan
`dbpanel_klon_…` di server itu lalu membuat lagi `dbpanel_cek@'%'`.

Karantina berakhir (pin menjadi `replica`) hanya bila salinan itu memang
mengganti data server. Agent memeriksanya di langkah **Sambungkan
replikasi**, tepat sebelum mengakhiri karantina:

- Ada salinan dari sumber yang dipin yang selesai di agent yang sama
  (CLONE, atau dump dari sumber itu). Catatan salinan itu hanya ada di
  memori agent: bila agent dimulai ulang di antara salinan dan langkah
  ini, langkahnya gagal dengan "sumber replikasi sudah diatur, tetapi
  server ini tetap dikarantina: agent tidak punya catatan salinan data dari
  bangun ulang ini (misalnya karena agent dimulai ulang di tengah jalan).
  Mulai lagi Bangun ulang sebagai replika dari panel; tombol "Ulangi dari
  tahap ini" pada pekerjaan ini tidak cukup, karena salinan data harus
  diulang."
- Sesudah dump, setiap database non-sistem di server ini (selain `mysql`,
  `sys`, `information_schema`, `performance_schema`) ada di daftar database
  master baru. Agent membaca daftar itu dua kali, sebelum dan sesudah
  memuat dump, dengan akun dump. Bila daftar pertama tidak terbaca, bangun
  ulang berhenti sebelum mengubah data ("daftar database master baru tidak
  bisa dibaca; data di server ini belum diubah: <sebab>"). Bila daftar
  kedua tidak terbaca, salinan itu tidak dihitung: "salinan selesai
  dimuat, tetapi daftar database master baru tidak bisa dibaca sesudahnya,
  jadi salinan ini tidak dihitung; tekan "Ulangi dari tahap ini"" (bila
  dump itu juga mengganti akun MySQL server ini, teksnya meminta
  **Hubungkan MySQL** dengan akun admin MySQL master dulu).
- Server ini tidak sempat tidak terkunci sejak pemuatan mulai. Selama
  pemuatan, agent membuka hanya `super_read_only`; `read_only` tetap
  menyala, jadi akun aplikasi biasa tidak bisa menulis (hanya akun yang
  punya `CONNECTION_ADMIN` atau `SUPER`, misalnya root MySQL). Bila penjaga
  karantina mendapati bendera mati tanpa pembukaan yang sah, atau tidak
  bisa memeriksanya, selama atau sesudah salinan, atau bila kedua bendera
  tidak menyala saat agent membacanya sendiri tepat sebelum mengakhiri
  karantina, langkahnya gagal dengan "server ini sempat tidak terkunci
  selama atau sesudah salinan data; karantina tidak diakhiri. Mulai lagi
  Bangun ulang sebagai replika dari panel; tombol "Ulangi dari tahap ini"
  tidak cukup, karena salinan data harus diulang." Salinannya harus diulang.
- Kunci baca-saja tidak sedang dibuka salah satu dari tiga perintah di
  server (di bawah). Bila sedang, langkahnya gagal dengan "kunci baca-saja
  server ini sedang dibuka sebuah perintah dbpanel agent yang dijalankan di
  server itu; tunggu sampai perintah itu selesai, lalu tekan "Ulangi dari
  tahap ini"". Bila berkas kuncinya sendiri tidak bisa dibuka agent,
  langkahnya gagal dengan "berkas kunci baca-saja <berkas> di server ini
  tidak bisa dibuka (<sebab>); karantina tidak diakhiri. Perbaiki sebabnya
  di server itu, lalu tekan "Ulangi dari tahap ini"".
- Daftar database server ini terbukti lengkap (di bawah).

Akun yang memuat dump harus bisa menulis selagi `read_only` menyala. Bila
akun MySQL agent tidak punya `CONNECTION_ADMIN` maupun `SUPER`, bangun
ulang berhenti sebelum mengubah apa pun: "akun MySQL <akun> yang dipakai
agent tidak punya hak CONNECTION_ADMIN maupun SUPER, jadi tidak bisa
memuat data selagi server ini baca-saja (read_only); tidak ada yang
diubah. Di server yang dikarantina jalankan: sudo dbpanel agent
grant-admin; di server lain beri hak itu sebagai root MySQL. Sesudah itu
tekan "Ulangi dari tahap ini" pada pekerjaan di panel." Jalankan
`grant-admin` seperti di "Memberi hak SHOW DATABASES di server yang
dikarantina".

Database yang masih ada di server ini tetapi tidak disalin membuat langkah
pengaturan replikasi gagal. Sesudah dump semua database teksnya
memisahkan nama menurut ada tidaknya di master baru (kalimat untuk
kelompok yang kosong tidak ditulis): "server ini masih punya database yang
tidak disalin dari sumber <host:port>; karantina tidak diakhiri. Yang
tidak ada di master baru (<nama>): jalankan di server ini sudo dbpanel
agent drop-database <nama> untuk tiap nama, lalu tekan "Ulangi dari tahap
ini" pada pekerjaan di panel. Yang ada di master baru (<nama>): mulai lagi
Bangun ulang sebagai replika dari panel; panel menghapus dan menyalinnya
ulang." Sesudah dump sebagian database (bangun ulang yang hanya menyalin
database tertentu) agent tidak tahu nama mana yang ada di master baru:
"server ini masih punya database yang tidak disalin dari sumber
<host:port>; karantina tidak diakhiri. Bila database itu tidak ada di
master baru: jalankan di server ini sudo dbpanel agent drop-database <nama>
untuk tiap nama, lalu tekan "Ulangi dari tahap ini" pada pekerjaan di
panel. Bila ada di master baru: mulai lagi Bangun ulang sebagai replika
dari panel; panel menghapus dan menyalinnya ulang. Database itu: <nama>."
Nama database yang tidak aman untuk terminal root (memuat karakter selain
huruf, angka, garis bawah dan tanda hubung, diawali tanda hubung, atau
lebih dari 64 karakter) tidak ditulis; daftarnya diakhiri "… dan
<jumlah> database lain dengan nama tidak biasa; lihat dengan: sudo mysql
-e 'SHOW DATABASES'" (atau, bila tidak ada nama yang aman: "<jumlah>
database dengan nama tidak biasa; lihat dengan: sudo mysql -e 'SHOW
DATABASES'"). Bila root MySQL memakai kata sandi, perintah itu ditolak
("Access denied"); pakai `mysql -u root -p -e 'SHOW DATABASES'`. Pin
tetap `quarantined` dan persetujuan tidak dihapus oleh langkah itu.
Database yang tidak ada di master baru tidak bisa dihapus lewat panel; ikuti
"Database yang tidak ada di master baru" di bawah. Bila daftar database
server itu tidak bisa dibaca saat itu, langkahnya gagal dengan "sumber
replikasi sudah diatur, tetapi daftar database di server ini tidak bisa
dibaca; karantina tidak diakhiri: <sebab>"; tekan **Ulangi dari tahap
ini**.

Begitu agent menjawab langkah pengaturan replikasi tanpa galat, agent sudah
mengakhiri karantina (pinnya `replica`). Saat itu juga panel mencatat server
itu sebagai replika dan berhenti mencatatnya sebagai master lama
topologinya; log pekerjaan menulis "Karantina master lama berakhir: agent
kini menyimpan peran replika." Bila langkah sesudahnya gagal (replikasi
tidak mau jalan, atau verifikasi), server itu replika biasa yang gagal:
**Ulangi dari tahap ini**, **Resync ulang** dan **Lepas replika** berlaku
seperti untuk replika lain, tanpa kotak **Master lama**. Bangun ulang yang
dibatalkan sesudah titik itu dibatalkan seperti **Buat replika** biasa:
server itu menjadi `unassigned` dan agent-nya diminta melepas peran.

Daftar database itu hanya dipercaya bila akun MySQL yang dipakai agent
pasti melihat semua database: akun itu memegang `SHOW DATABASES` langsung
di `ON *.*` (tidak dicabut untuk satu database pun), atau `SELECT`
langsung di `ON *.*` selama `partial_revokes` mati (bawaan MySQL). Hanya
hak yang diberikan langsung ke akun itu yang dihitung; hak lewat role,
termasuk role dari `mandatory_roles`, tidak. Akun yang dibuat agent saat
memasang MySQL, akun dari `reset-admin`, dan contoh `GRANT ALL ON *.*` di
"Hubungkan MySQL" sudah memenuhinya. Bila tidak, dump bangun ulang gagal
sebelum memuat apa pun, atau langkah pengaturan replikasi gagal dengan pin
tetap `quarantined` dan persetujuan tidak dihapus, keduanya dengan
"daftar database di server ini tidak bisa dipastikan lengkap: akun MySQL
<akun> yang dipakai agent tidak punya hak SHOW DATABASES. Jalankan di
server ini: sudo dbpanel agent grant-admin, lalu tekan "Ulangi dari tahap
ini" pada pekerjaan di panel." Bila nama akun itu sendiri memuat karakter
lain, teksnya "daftar database di server ini tidak bisa dipastikan
lengkap: nama akun MySQL yang dipakai agent memuat karakter yang tidak
didukung pemeriksaan ini (yang didukung: huruf, angka, garis bawah, titik,
tanda hubung, dan tanda dolar). Jalankan di server ini: sudo dbpanel agent
reset-admin, lalu tekan "Ulangi dari tahap ini" pada pekerjaan di panel."
Keduanya ada di "Memberi hak SHOW DATABASES di server yang dikarantina" di
bawah. Hak dan akun baru berlaku untuk sambungan baru, dan agent membuka
sambungan baru untuk setiap langkah, jadi agent tidak perlu dimulai ulang.

Bila yang muncul teks "… agent tidak punya catatan salinan data dari
bangun ulang ini …" atau "server ini sempat tidak terkunci selama atau
sesudah salinan data …", **Ulangi dari tahap ini** hanya mengulang langkah
pengaturan replikasi, tanpa menyalin data lagi, jadi gagal lagi dengan teks
yang sama. Mulai bangun ulang baru:

1. Buka halaman server itu. Kotak **Master lama** tetap tampil dan berisi
   tombol **Bangun ulang sebagai replika** (lihat "Setelah bangun ulang
   gagal" di bawah). Tautan yang sama ada di halaman pekerjaan yang gagal,
   di bawah **Ulangi dari tahap ini**.
2. Isi form seperti bangun ulang pertama: koneksi aplikasi, kata sandi dan
   nama server diminta lagi.
3. Bangun ulang yang gagal mengakhiri persetujuan di server itu (lihat
   "Sesudah bangun ulang gagal atau dibatalkan, persetujuan berakhir" di
   atas), jadi kotak **Persetujuan di server** biasanya menampilkan kode
   baru: jalankan `sudo dbpanel agent approve <kode>` di server itu seperti
   di atas, lalu klik **Periksa lagi**. Hanya bila log pekerjaan yang gagal
   menulis "… mungkin masih berlaku sampai 24 jam sejak disetujui …",
   persetujuan lama bisa masih dipakai (kotak itu menulis "Sudah disetujui
   …").

**Selama bangun ulang berjalan atau menunggu persetujuan**, server itu
tetap dikarantina (status "Master lama (dikarantina)"). Kotak **Master lama**
di halaman server hanya menulis "Bangun ulang sebagai replika sedang
berjalan." dengan tautan **Lihat pekerjaan**; yang bisa dilakukan saat itu
(**Setujui**, **Batalkan**) ada di halaman pekerjaan. Dasbor, halaman
replikasi dan halaman master tidak menampilkan server itu sebagai kartu
replika. **Batalkan** mengembalikan server itu ke keadaan "dikarantina"
(tanpa baris replika). Bila agent server itu melaporkan peran lain
padahal panel masih mencatatnya dikarantina (misalnya jawaban agent atas
langkah pengaturan replikasi hilang di jalan), kotak menulis "Agent server
ini melaporkan peran <peran>, bukan karantina. Mulai lagi Bangun ulang
sebagai replika, atau hapus server ini." (tanpa pekerjaan bangun ulang)
atau "Agent server ini melaporkan peran <peran>, bukan karantina. Mulai
lagi Bangun ulang sebagai replika, hapus server ini, atau tekan "Ulangi
dari tahap ini" pada pekerjaan bangun ulangnya." Panel tidak mengubah
peran karena laporan itu; **Ulangi dari tahap ini** mengulang langkah
pengaturan replikasi, agent menjawab tanpa galat lagi, dan panel mencatat
akhir karantinanya.

**Setelah bangun ulang gagal.** Selama agent belum mengakhiri karantina,
server itu tetap master lama yang dikarantina, dengan pekerjaan bangun
ulang yang gagal:

- Kotak **Master lama** tampil dengan **Hapus server**, **Bangun ulang
  sebagai replika**, dan **Periksa data tertinggal** serta **Amankan data
  tertinggal** (keduanya tidak tersedia bila bangun ulang itu sudah mulai
  menyalin data, di bawah).
- Halaman pekerjaan yang gagal menawarkan **Ulangi dari tahap ini** selama
  tidak ada pekerjaan lain yang menggantikannya, dengan "Bila "Ulangi dari
  tahap ini" tidak menolong, mulai lagi Bangun ulang sebagai replika." di
  bawahnya. **Periksa** dan **Amankan data tertinggal** tidak menghapus
  tombol itu.
- Halaman replikanya menulis "Server ini master lama yang dikarantina.
  Tindakannya ada di halaman server." dengan tautan ke halaman server, dan
  tidak menawarkan **Resync ulang** atau **Lepas replika**. Keduanya, dan
  **Buat replika** biasa ke server itu, ditolak dengan "server ini master
  lama yang masih dikarantina; pakai Bangun ulang sebagai replika".
- Penjaga karantina dan peringatan master lama tetap bekerja seperti
  sebelum bangun ulang.

Bila bangun ulang gagal sebelum menyalin data dan ada transaksi yang
mungkin tertinggal (misalnya promote darurat, atau peringatan **Master lama
sempat bisa ditulis**):

1. Di halaman server, tekan **Periksa data tertinggal** (dan **Amankan data
   tertinggal** bila ada transaksi yang perlu disimpan).
2. Buka pekerjaan bangun ulang yang gagal dan tekan **Ulangi dari tahap
   ini**. Dialognya menyebut hasil pemeriksaan tadi, misalnya "Pemeriksaan
   terakhir menemukan 1 transaksi yang tidak sampai ke master baru; data
   itu akan hilang dari server ini. Berkas yang sudah diamankan tidak ikut
   dihapus.", atau bahwa data tertinggal belum diperiksa, atau bahwa server
   itu sempat bisa ditulis sesudah pemeriksaan terakhir. Dalam keadaan yang
   terakhir itu, bila pemeriksaan tadi menemukan transaksi, ditambah
   "Pemeriksaan sebelumnya sudah menemukan <N> transaksi yang tidak sampai ke
   master baru; data itu akan hilang dari server ini. Berkas yang sudah
   diamankan tidak ikut dihapus." (dialog **Hapus server**: "Pemeriksaan
   sebelumnya sudah menemukan <N> transaksi di <server> yang tidak sampai ke
   master baru; setelah server ini dihapus dari panel, data itu tidak bisa
   diamankan lagi lewat panel."). Ketik kata sandi untuk melanjutkan.
3. Bila pekerjaan lalu menunggu persetujuan (misalnya "database berikut di
   master lama ini akan dihapus lalu disalin ulang dari master baru:
   <nama>"), tekan **Setujui**. Bila hanya sebagian database dipilih, pesannya
   berbunyi "database berikut di master lama ini akan dihapus: <nama>.
   Pekerjaan ini hanya menyalin database yang dipilih. Tidak dipilih, jadi
   dihapus dan tidak disalin lagi (salinannya di master tidak disentuh):
   <nama>", dan tombolnya **Ya, hapus dan salin yang dipilih**. Dialognya menampilkan peringatan yang sama.
   Bangun ulang berlanjut sampai selesai.

Data tertinggal sesudah bangun ulang:

- Begitu agent mulai menyalin data (dump: sesudah data lama mulai diganti;
  pada GTID ON binary log-nya juga dikosongkan; CLONE: tepat sebelum CLONE
  dimulai), catatan transaksi lama bisa sudah hilang, dan panel tidak lagi
  memeriksanya. Panel mengetahui salinan sudah mulai dari laporan kemajuan
  pekerjaan salinan di agent, dari hasilnya, atau dari pekerjaan yang sudah
  lewat tahap **Salin data**. Sejak itu **Periksa data tertinggal** dan
  **Amankan data tertinggal** tidak ditawarkan dan ditolak, juga setelah
  pekerjaannya dibatalkan. Kotak menulis "Bangun ulang sebelumnya sudah
  mulai menyalin data ke server ini, jadi data lamanya sudah dihapus atau
  diganti; data tertinggal tidak bisa diperiksa atau diamankan lagi lewat
  panel." dan form bangun ulang menulis "Bangun ulang sebelumnya sudah
  mulai menyalin data ke server ini; transaksi yang tidak sampai ke master
  baru tidak bisa lagi diperiksa atau diamankan lewat panel." Saran di
  kotak status juga menulis kalimat kotak itu. Hasil pemeriksaan yang lebih
  lama tetap tampil.
- Bila perintah salinan sudah dikirim ke agent tetapi panel tidak menerima
  tanda bahwa salinan mulai (misalnya jawabannya hilang, atau pekerjaan
  salinan berhenti tanpa laporan kemajuan), **Periksa** dan **Amankan**
  tetap ditawarkan. Di atasnya, dan di form bangun ulang, tertulis "Bangun
  ulang sebelumnya berhenti di tahap Salin data. Bila penyalinan sempat
  mulai, catatan transaksi lama di server ini sudah dihapus, dan hasil
  "tidak ada data tertinggal" dari pemeriksaan ini belum tentu benar."
- Bangun ulang yang berhenti di tahap **Salin data** sebelum perintah
  salinan dikirim, atau yang perintah salinannya ditolak agent, belum
  mengosongkan binary log server itu: **Periksa** dan **Amankan** tetap
  seperti biasa. Tetapi pada dump, database server ini yang juga ada di
  master baru (daftar yang Anda setujui saat pekerjaan meminta persetujuan
  penghapusan) bisa sudah dihapus sebelum perintah salinan. Isi database
  itu tidak ada lagi di server ini, walau penghapusan itu tidak dicatat di
  binary log, sehingga transaksi tertinggal tetap bisa diperiksa dan
  diamankan. Jangan mengandalkan server ini sebagai salinan cadangan
  database itu.

Agent versi lama belum mengenal persetujuan di server. Panel menolak
membangun ulangnya dengan "Agent perlu dimutakhirkan: agent di <server>
belum mengenal persetujuan di server, jadi bangun ulang ditolak. Klik
Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu coba
lagi." Panel versi lama dengan agent baru menampilkan penolakan agent
sebagai teks; teks itu memuat perintah `sudo dbpanel agent approve <kode>`
lengkap.

**Bila panel atau agent dimulai ulang selagi bangun ulang berjalan.**
Persetujuan yang sudah dipakai tidak berlaku lagi: sesudah panel atau agent
dimulai ulang di tengah bangun ulang, perlu satu `approve` lagi di server
itu dengan kode yang tampil di halaman pekerjaan. Log pekerjaan yang
terputus oleh panel yang dimulai ulang menulis "Panel dimulai ulang selagi
bangun ulang ini berjalan. Panel meminta agent server <server> mengakhiri
persetujuan root begitu agent itu tersambung." Selama akhir persetujuan
percobaan sebelumnya belum bisa dipastikan, **Ulangi dari tahap ini** dan
bangun ulang baru ditolak: "Persetujuan root untuk percobaan sebelumnya
belum bisa diakhiri di <server> (<sebab>), jadi percobaan baru belum
dimulai. Coba lagi sesudah agent itu tersambung." <sebab> salah satu dari
"agent tidak menjawab", "agent tidak mengakhirinya", "panel tidak bisa
membaca atau menyimpan catatannya sendiri", atau "pekerjaan sebelumnya belum
selesai berakhir". Kalimat itu disusul "Persetujuan root di server <server>
mungkin masih berlaku sampai 24 jam sejak disetujui. Bila bangun ulang tidak
dilanjutkan, akhiri di server itu: sudo dbpanel agent approve batal".

Agent menolak perintah di server karantina bila persetujuannya tidak bisa
dipakai dengan aman: "server ini dikarantina (quarantined); perintah
<perintah> ditolak karena persetujuan root tidak bisa dicatat sebagai sudah
dipakai: <sebab>. Perbaiki folder pin agent di server ini (disk atau izin),
lalu ulangi dari panel; bila panel menampilkan kode persetujuan, jalankan di
server ini perintah approve dengan kode itu."; "server ini dikarantina
(quarantined); perintah <perintah> ditolak karena persetujuan root di server
ini berubah atau berakhir selagi perintah itu diperiksa. Ulangi dari panel;
bila panel menampilkan kode persetujuan, jalankan di server ini perintah
approve dengan kode itu."; dan, bila agent tidak bisa menghapus persetujuan
yang sudah dipakai saat dimulai: "persetujuan ini dianggap sudah dipakai
karena agent tidak bisa menghapusnya saat dimulai; root perlu memberi
persetujuan baru di server ini dengan kode yang ditampilkan panel".

#### Database yang tidak ada di master baru

Perintah ini ada sejak versi `0.1.0`; bila agent menjawab perintah tidak dikenal, perbarui agent dulu (Pasang ulang agent di halaman server).

Bagian ini untuk master lama yang bangun ulangnya berhenti karena database
yang tidak ada di master baru. Itu terjadi bila:

- **Periksa server tujuan** gagal di pemeriksaan **Server replika khusus**
  dengan "server ini masih berisi database lain (<nama>); versi ini hanya
  mendukung server replika khusus. Untuk tiap database itu jalankan di
  server ini: sudo dbpanel agent drop-database <nama> (perintah itu membuat
  cadangan dulu), lalu tekan "Ulangi dari tahap ini".", atau
- langkah pengaturan replikasi menolak mengakhiri karantina dengan
  "server ini masih punya database yang tidak disalin dari sumber …" dan
  menyebut nama itu di kelompok "Yang tidak ada di master baru" (atau,
  sesudah dump sebagian, "Bila database itu tidak ada di master baru")
  (lihat di atas).

Penyebabnya: database itu ada di master lama tetapi tidak pernah sampai ke
master baru, atau (pada bangun ulang sebagian) tidak termasuk database
yang disalin. Bangun ulang hanya menghapus database yang juga ada di master
baru, jadi database ini tidak ikut dihapus dan tidak ikut disalin. Isinya
tidak ada di master baru. Simpan dulu, baru hapus: satu perintah di master
lama itu melakukan keduanya.

1. Lihat dulu di master baru bahwa database itu memang tidak ada di sana
   (perintah ini hanya membaca; ganti `<nama>` dengan nama database dari
   teks tadi):

   ```sh
   sudo mysql -e 'SHOW DATABASES LIKE "<nama>"'
   ```

   Bila root MySQL di master baru memakai kata sandi (jawabannya "Access
   denied"), jalankan `sudo mysql -u root -p -e 'SHOW DATABASES LIKE
   "<nama>"'` dan ketik kata sandinya. Jawabannya harus kosong. Bila tampil nama yang persis sama, berhenti:
   database yang ada di master baru dihapus oleh bangun ulang baru, bukan
   dengan perintah ini. Tanda `_` dan `%` di perintah itu cocok dengan huruf
   apa pun, jadi nama lain yang mirip boleh diabaikan.
2. Hentikan aplikasi yang masih memakai database itu di master lama.
3. Di master lama, jalankan:

   ```sh
   sudo dbpanel agent drop-database <nama>
   ```

   Tulis nama di dalam tanda kutip tunggal bila memuat spasi atau tanda
   lain, misalnya `sudo dbpanel agent drop-database 'nama aneh'`. Huruf
   besar-kecil boleh berbeda dari nama di MySQL bila hanya ada satu
   database yang cocok. Saat diminta mengetik nama database, ketik nama
   persis seperti di baris **Database** layar cadangan (ejaan MySQL);
   ejaan lain membatalkan perintah.

Perintah itu hanya bekerja di server yang dikarantina, dan memeriksa dulu,
tanpa mengubah apa pun:

- peran server ini: selain `quarantined` ditolak dengan "perintah ini hanya
  untuk server yang dikarantina (quarantined); peran server ini: <peran>";
- kunci baca-saja tidak sedang dibuka pekerjaan lain: "kunci baca-saja
  server ini sedang dibuka pekerjaan lain (misalnya bangun ulang yang
  sedang menyalin data); coba lagi sesudah pekerjaan itu selesai";
- kunci baca-saja terpasang penuh (`read_only` dan `super_read_only`):
  "kunci baca-saja server ini sedang tidak terpasang penuh; tunggu beberapa
  detik (agent memasangnya lagi) lalu ulangi";
- database itu ada dan bukan skema sistem ("Database <nama> tidak ada di
  server ini; tidak ada yang diubah.", "Database <nama> adalah skema sistem
  MySQL; perintah ini tidak menghapusnya.").

Perintah masuk ke MySQL sebagai root lewat socket. Bila root MySQL memakai
kata sandi, perintah meminta "Kata sandi root MySQL: " (yang diketik tidak
tampil dan tidak disimpan). Bila akun administrator MySQL di server itu
bukan `root`, tambahkan `--pengguna <nama>`; permintaannya lalu "Kata sandi
akun MySQL <nama>: ".

Lalu perintah membuat cadangan database itu dengan `mysqldump` ke berkas
baru `<nama>-<waktu UTC>.sql` di `/var/lib/dbpanel/dibuang/` (folder itu
dibuat dengan mode 0700 bila belum ada; berkasnya 0600, milik root), atau
di folder lain dengan `--ke <folder>`. Bila folder itu bukan milik root
atau bisa ditulis pengguna lain, perintah menulis "Peringatan: folder
<folder> bukan milik root atau bisa ditulis pengguna lain; cadangan di sana
bisa diubah atau dihapus pengguna lain." Cadangan dihitung jadi hanya bila
`mysqldump` selesai tanpa galat dan baris terakhir berkas diawali
`-- Dump completed`; perintah juga memeriksa bahwa berkas memuat database
itu dan semua tabelnya. Contoh layar (berkas dan angka berbeda di server
Anda):

```text
Cadangan database rekam_lama sudah dibuat dan diperiksa:
  Database : rekam_lama
  Tabel    : 2 tabel
  Berkas   : /var/lib/dbpanel/dibuang/rekam_lama-20261118T183345Z.sql
  Ukuran   : 2811 byte
  SHA-256  : 0b076320348924c32f2ea13d71f9fa1e60960854490befcdcd721affd93c3269
Simpan juga salinannya di server lain, misalnya:
  scp /var/lib/dbpanel/dibuang/rekam_lama-20261118T183345Z.sql <pengguna>@<server-lain>:
  lalu di server lain: sha256sum rekam_lama-20261118T183345Z.sql (hasilnya harus sama dengan SHA-256 di atas)

Periksa dulu di master baru (hanya membaca): mysql -e 'SHOW DATABASES LIKE "rekam_lama"'. Jawabannya harus kosong.
Agent tidak bisa memastikan database ini tidak ada di master baru. Bila database ini ada di master baru, menghapusnya di sini merusak replikasi server ini. Ketik nama database itu untuk melanjutkan, atau apa saja untuk membatalkan: rekam_lama
Selesai. Tekan "Ulangi dari tahap ini" pada pekerjaan di panel, atau mulai lagi Bangun ulang sebagai replika.
```

Artinya:

- **Cadangan … sudah dibuat dan diperiksa:** nama database, jumlah tabel,
  letak, ukuran dan sidik SHA-256 cadangan. Cadangan itu tidak pernah
  dihapus otomatis.
- **Simpan juga salinannya di server lain:** contoh menyalin dengan `scp`
  dan memeriksa salinan dengan `sha256sum` (hasilnya harus sama). Pakai
  server atau media milik rumah sakit yang aksesnya dibatasi; berkas itu
  berisi seluruh isi database, termasuk data pasien.
- **Periksa dulu di master baru:** perintah yang sama dengan langkah 1.
  Untuk nama yang memuat karakter selain huruf, angka, garis bawah, titik,
  tanda hubung dan tanda dolar, perintahnya mencari nama dalam bentuk heksa
  (`… WHERE HEX(schema_name) = "<HEX nama>"`), supaya aman ditulis di baris
  perintah.
- **Ketik nama database itu:** nama database harus selalu diketik. Agent
  tidak bisa melihat master baru, jadi tidak tahu apakah database itu ada
  di sana; bila ada, menghapusnya di master lama merusak replikasi server
  ini. Jawaban lain membatalkan: "Dibatalkan; tidak ada yang dihapus.
  Cadangan tadi tetap ada di <berkas>."
- **Selesai.** Database itu sudah dihapus tanpa dicatat di binary log
  (replika ini tidak membawa transaksi yang tidak ada di master baru), dan
  kunci baca-saja sudah terpasang lagi. Penghapusan dicatat satu baris di
  log sistem (`journalctl -t dbpanel-agent`), misalnya `database dropped:
  name="rekam_lama" backup="…" sha256=… size=2811 tables=2 window=closed
  outcome=dropped …`.

Selama perintah menghapus, ia membuka `super_read_only` sebentar (paling
lama 10 menit; `read_only` tetap menyala) dan memeriksa lagi keadaan server
sesudah Anda mengetik nama. Bila peran, kunci atau database itu berubah
selama Anda membaca: "Keadaan server ini berubah selama Anda membaca; tidak
ada yang diubah. Jalankan perintah ini lagi."

Bila sesuatu tidak berjalan biasa:

- **Database masih dipakai.** `DROP DATABASE` menunggu sambungan lain yang
  memakai database itu paling lama 60 detik, lalu berhenti: "Database
  <nama> sedang dipakai sambungan lain, jadi belum dihapus. Kunci baca-saja
  sudah terpasang lagi. Hentikan aplikasi atau sesi yang masih memakai
  database itu, lalu jalankan perintah ini lagi. Cadangan tadi tetap ada di
  <berkas>."
- **Perintah dihentikan** (Ctrl-C, SSH putus): perintah memasang kunci
  lagi dan menulis "Perintah dihentikan (sinyal); kunci baca-saja server ini
  sudah terpasang lagi. Jalankan perintah ini lagi bila pekerjaannya belum
  selesai." Bila penghapusan sudah terkirim ke MySQL, perintah memeriksa
  server dan mengatakan salah satu dari tiga hal: database itu sudah
  dihapus (perintah tidak perlu dijalankan lagi), masih ada (jalankan
  lagi), atau tidak bisa dipastikan. Bila tidak bisa dipastikan, ikuti
  teksnya: lihat `mysql -e 'SHOW PROCESSLIST'` dan `mysql -e 'SHOW
  DATABASES'`, dan jangan jalankan perintah lagi selama masih ada baris
  `DROP DATABASE` di daftar proses. Ctrl-C selagi cadangan dibuat
  menghapus berkas cadangan yang belum selesai, dan tidak ada yang dihapus
  dari MySQL.
- **Cadangan tidak bisa dibuat.** Tidak ada yang dihapus. Sebelum cadangan
  dibuat, folder dan ruang kosongnya diperiksa: "Folder cadangan <folder>
  tidak bisa dipakai (<sebab>); tidak ada yang diubah." dan "Ruang kosong di
  folder <folder> (<n> byte) tidak cukup untuk cadangan database <nama>
  (perkiraan <n> byte); tidak ada yang diubah. Pilih folder lain dengan --ke
  <folder>." Bila cadangan lalu gagal karena sebab yang bisa diperbaiki
  (disk penuh di tengah jalan, berkas cadangan tidak bisa dibuat atau
  disimpan, `mysqldump` tidak bisa dijalankan atau tidak tersambung, berkas
  tidak lulus pemeriksaan), teksnya "Cadangan database <nama> tidak bisa
  dibuat (<sebab>); tidak ada yang dihapus. Perbaiki sebabnya atau pakai
  folder lain dengan --ke <folder>, lalu jalankan perintah ini lagi." Bila `mysqldump` sudah
  tersambung lalu MySQL sendiri menolak membaca database itu (nama yang
  tidak bisa dipakai `mysqldump`, misalnya pada MySQL 8.0 yang memuat tanda
  kutip, atau tabel yang tidak terbaca), teksnya "Cadangan database <nama> tidak bisa
  dibuat (<sebab>); tidak ada yang dihapus. Bila database itu memang tidak
  diperlukan lagi, jalankan: sudo dbpanel agent drop-database <nama>
  --tanpa-cadangan". Bila nama itu memuat karakter yang tidak bisa
  ditampilkan apa adanya (baris baru, karakter kendali), nama yang tampil
  bukan nama database itu, jadi tidak ada perintah yang dicetak: "Cadangan
  database <nama> tidak bisa dibuat (<sebab>); tidak ada yang dihapus. Bila
  database itu memang tidak diperlukan lagi, jalankan lagi perintah yang
  sama dengan tambahan --tanpa-cadangan di akhir." Hanya dalam keadaan itu
  `--tanpa-cadangan` dipakai:
  perintah tetap mencoba membuat cadangan; bila MySQL lagi-lagi menolaknya
  dengan cara itu, ia
  menampilkan cara melihat di master baru dan bertanya "Cadangan database
  <nama> tidak bisa dibuat (<sebab>). Dengan --tanpa-cadangan database itu
  dihapus TANPA cadangan dan tidak bisa dikembalikan. Ketik nama database
  itu untuk melanjutkan, atau apa saja untuk membatalkan: ". Database yang
  dihapus begitu tidak bisa dikembalikan; baris log sistemnya mencatat
  `backup=none`. Untuk kegagalan lain opsi itu tidak mengubah apa pun.
- **Berkas cadangan sudah ada** (misalnya perintah dijalankan dua kali
  dalam detik yang sama): "berkas cadangan <berkas> sudah ada; tidak ada
  yang ditimpa dan tidak ada yang dihapus. Jalankan perintah ini lagi."

Sesudah itu lanjutkan bangun ulangnya di panel:

- Bila tadi **Periksa server tujuan** yang gagal, tekan **Ulangi dari tahap
  ini** pada pekerjaan itu, atau mulai lagi **Bangun ulang sebagai
  replika** dari halaman server itu.
- Bila tadi langkah pengaturan replikasi yang gagal, tekan **Ulangi dari
  tahap ini** pada pekerjaan itu. Bila teks yang sama juga menyebut database
  yang ada di master baru, atau tombolnya sudah tidak ada, mulai lagi
  **Bangun ulang sebagai replika** (lihat langkah memulai bangun ulang baru
  di "Persetujuan di server untuk bangun ulang").

#### Memberi hak SHOW DATABASES di server yang dikarantina

Perintah ini ada sejak versi `0.1.0`; bila agent menjawab perintah tidak dikenal, perbarui agent dulu (Pasang ulang agent di halaman server).

MySQL di server yang dikarantina baca-saja (`super_read_only`), jadi
`GRANT` biasa ditolak dengan ERROR 1290. Dua perintah di server itu
menggantikan langkah SQL dengan tangan:

- `sudo dbpanel agent grant-admin` melengkapi hak akun MySQL yang disimpan
  agent. Pakai bila bangun ulang gagal dengan "daftar database di server
  ini tidak bisa dipastikan lengkap: akun MySQL <akun> yang dipakai agent
  tidak punya hak SHOW DATABASES. …", dengan "akun MySQL <akun> yang
  dipakai agent tidak punya hak CONNECTION_ADMIN maupun SUPER, …", bila
  **Periksa server tujuan** menulis di **Hak akses akun admin** "akun <akun>
  belum punya semua hak yang dibutuhkan. Jalankan di server ini: sudo
  dbpanel agent grant-admin, lalu tekan "Ulangi dari tahap ini" pada
  pekerjaan di panel.", atau bila halaman server menulis "Akun admin MySQL
  ini kurang hak. Jalankan di server ini: sudo dbpanel agent grant-admin,
  lalu klik Segarkan."
- `sudo dbpanel agent reset-admin` membuat atau memperbaiki akun
  `dbpanel_admin@localhost` dan menyimpannya sebagai akun agent. Pakai bila
  nama akun yang disimpan memuat karakter yang tidak didukung (teks
  "… nama akun MySQL yang dipakai agent memuat karakter yang tidak didukung
  pemeriksaan ini …"), bila akun yang disimpan tidak bisa masuk, bila agent
  belum punya akun tersimpan, bila **Hubungkan MySQL** di server ini ditolak
  dengan "server ini dikarantina (quarantined): akun <akun> belum punya
  semua hak yang dibutuhkan, jadi tidak disimpan. …", atau bila peringatan
  **Master lama sempat bisa ditulis** menulis "Agent tidak bisa memeriksa
  atau memasang lagi kunci baca-saja master lama ini …".

Saat mengarantina, agent memeriksa hak akun MySQL yang disimpannya yang
dipakai untuk memasang dan menjaga karantina: `SYSTEM_VARIABLES_ADMIN`,
`CONNECTION_ADMIN`, `PROCESS`, dan `SELECT` (dibaca langsung dari akunnya; hak yang
hanya dipegang lewat role dihitung kurang). Pemeriksaan ini tidak pernah
menolak karantina dan menunda jawabannya paling lama 5 detik; hasilnya hanya
laporan. Laporan itu tampil di log pekerjaan promote dan sesudah tombol
**Pasang karantina lagi**, di bawah label "Pesan dari agent" (sesudah tombol
itu, kalimat panel di depannya adalah "Karantina sudah terpasang lagi.").
Panel juga membuka peringatan **Hak akun MySQL master lama**, satu per server,
termasuk untuk karantina yang dikirim ulang tanpa pekerjaan (agent sempat
terputus). Peringatan itu berisi pesan agent dan kalimat "Sesudah akunnya
dibetulkan, klik Segarkan di kartu MySQL halaman server itu; peringatan ini
tertutup bila panel tidak lagi melihat hak yang kurang." Ia juga tertutup bila
karantina berikutnya dijawab tanpa laporan, atau server itu tidak lagi
dikarantina. Teksnya:

- "Akun MySQL agent di server ini (`<akun>`) kurang hak yang dipakai penjaga karantina, sehingga penjaga bisa gagal menjaga server ini tetap baca-saja (read-only). Karantina tetap dipasang. Jalankan di server ini: sudo dbpanel agent grant-admin. Yang kurang: `<daftar hak>`"
- "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (`<sebab>`), jadi belum diketahui apakah lengkap. Karantina tetap dipasang. Sesudah MySQL server ini bisa dibaca, jalankan di server ini: sudo dbpanel agent grant-admin (ia menyebut hak yang kurang, atau bahwa tidak ada); bila perintah itu menolak akun yang tersimpan, jalankan sudo dbpanel agent reset-admin"

Bila karantinanya **gagal karena akun itu** (MySQL menolak sebuah perintah
karena hak kurang, atau menolak login dengan galat 1045 atau 1698), pesan
galatnya disambung dengan cara membetulkan akunnya. Penolakan demi keamanan
(misalnya server sengaja dibuka root, atau master baru belum dipromosikan) dan
galat lain (MySQL terlalu sibuk, jaringan) tidak diberi cara apa pun. Peringatan
**Hak akun MySQL master lama** juga dibuka oleh kiriman ulang yang gagal seperti
ini, berisi cara itu secara utuh, satu per server. Peringatan dari kiriman
yang gagal diawali "Kiriman karantina terakhir GAGAL. Dari kiriman itu panel
tidak bisa memastikan master lama ini terkunci, jadi anggap ia mungkin masih
bisa ditulis sampai panel melaporkan karantinanya berhasil." Teksnya:

- Hak kurang: "Akun MySQL agent di server ini (`<akun>`) kurang hak yang dipakai untuk memasang dan menjaga karantina: `<daftar hak>`. `<cara>`"
- Login ditolak: "MySQL menolak login akun admin yang tersimpan di agent server ini (`<sebab>`). `<cara>`"
- Perintah ditolak tetapi haknya tidak bisa dibaca: "Hak akses akun MySQL agent di server ini tidak bisa diperiksa (`<sebab>`), jadi belum diketahui apa yang kurang." Disambung: "Di halaman server ini pada panel, buka Hubungkan ulang di kartu MySQL, isi akun admin MySQL yang sudah punya semua hak, lalu tekan Hubungkan MySQL."

Cara untuk hak kurang salah satu dari:

- Server dipin dikarantina dan sudah baca-saja penuh: "Jalankan di server ini: sudo dbpanel agent grant-admin."
- Server belum baca-saja penuh: "Sebagai root MySQL di server ini jalankan: SET SESSION sql_log_bin = 0; `<perintah GRANT>`."
- Server baca-saja penuh tetapi belum dipin dikarantina: "Server ini masih terkunci baca-saja penuh. Jangan membuka kuncinya untuk menjalankan GRANT: master baru sudah menerima tulisan, jadi akan ada dua master yang bisa ditulis. Di halaman server ini pada panel, buka Hubungkan ulang di kartu MySQL, isi akun admin MySQL yang sudah punya semua hak, lalu tekan Hubungkan MySQL." Cara ini tidak menyentuh kunci; kiriman karantina berikutnya memakai akun itu.

Cara untuk login ditolak: "Di halaman server ini pada panel, buka Hubungkan ulang di kartu MySQL, isi akun admin MySQL yang bisa masuk, lalu tekan Hubungkan MySQL." Bila server dipin dikarantina, disambung: "Atau jalankan di server ini: sudo dbpanel agent reset-admin (ia menolak bila server ini belum terkunci baca-saja; pakai cara di atas)."

Sesudah cara itu selalu ada: "Sesudah itu tekan lagi tombol yang sama di panel, atau jalankan lagi perintah yang sama (karantina yang masih tertunda juga dikirim lagi sendiri oleh panel)."

Hak yang dicabut sebagian (`partial_revokes`) hanya dihitung kurang oleh
`grant-admin`; `GRANT` pada `*.*` mengembalikannya. **Hubungkan MySQL**,
pemeriksaan, **Siapkan master**, dan pemasangan sertifikat tidak menolak
karenanya. Di server yang dikarantina, hak yang hanya dipegang lewat role
dihitung kurang.

Keduanya hanya bekerja di server yang dikarantina, dengan pemeriksaan yang
sama dengan `drop-database` (peran, kunci baca-saja yang dibuka pekerjaan
lain, kunci yang tidak terpasang penuh), masuk ke MySQL sebagai root lewat
socket dengan cara yang sama (kata sandi diminta bila perlu; opsi
`--pengguna <nama>` untuk akun administrator selain `root`), menampilkan
apa yang akan dijalankan, meminta `ya`, lalu menjalankannya selagi kunci
baca-saja dibuka sebentar, tanpa mencatatnya di binary log. Jawaban selain
`ya` membatalkan: "Dibatalkan; tidak ada yang diubah." Setiap perubahan
dicatat satu baris di log sistem.

**`grant-admin`.** Contoh layar:

```text
Akun MySQL agent agen@localhost belum punya semua hak yang dibutuhkan. Pernyataan berikut dijalankan di MySQL server ini (tanpa masuk log biner), selagi kunci baca-saja dibuka sebentar:
  GRANT BACKUP_ADMIN ON *.* TO 'agen'@'localhost' WITH GRANT OPTION
  GRANT SHOW DATABASES ON *.* TO 'agen'@'localhost'
Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: ya
Hak akun agen@localhost sudah dilengkapi. Tekan "Ulangi dari tahap ini" pada pekerjaan di panel, atau klik Segarkan di halaman server ini.
```

Hak yang dihitung adalah hak yang diperiksa bangun ulang untuk replika
ditambah `SHOW DATABASES`. Akun dinamai seperti MySQL mengenalnya. Bila
tidak ada yang kurang: "Akun <akun> sudah punya semua hak yang
dibutuhkan." Perintah ini menolak, dan menunjuk `reset-admin`, bila agent
belum punya akun tersimpan ("agent belum punya akun MySQL tersimpan;
jalankan sudo dbpanel agent reset-admin"), bila akun itu tidak bisa masuk
("akun MySQL yang disimpan agent tidak bisa masuk; jalankan sudo dbpanel
agent reset-admin"), atau bila namanya memuat karakter yang tidak
didukung ("nama akun MySQL yang disimpan agent (<akun>) memuat karakter
yang tidak didukung pemeriksaan daftar database, jadi perintah ini tidak
bisa melengkapinya; tidak ada yang diubah. Jalankan sudo dbpanel agent
reset-admin"): tidak ada `GRANT` yang bisa membuat daftar database akun
seperti itu terbukti lengkap.

**`reset-admin`.** Contoh layar:

```text
Akun MySQL agent akan dibuat ulang: dbpanel_admin@localhost, dengan kata sandi acak baru dan semua hak. Pernyataan berikut dijalankan di MySQL server ini (tanpa masuk log biner), selagi kunci baca-saja dibuka sebentar:
  CREATE USER IF NOT EXISTS 'dbpanel_admin'@'localhost' IDENTIFIED WITH caching_sha2_password BY <kata sandi acak>
  ALTER USER 'dbpanel_admin'@'localhost' IDENTIFIED WITH caching_sha2_password BY <kata sandi acak> REQUIRE NONE ACCOUNT UNLOCK
  GRANT ALL PRIVILEGES ON *.* TO 'dbpanel_admin'@'localhost' WITH GRANT OPTION
Sesudah itu perintah ini mencoba masuk ke MySQL dengan akun itu. Hanya bila berhasil, akun itu disimpan sebagai akun agent, menggantikan akun yang disimpan sekarang (akun itu tidak dihapus dari MySQL). Kata sandinya tidak ditampilkan.
Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: ya
Akun dbpanel_admin@localhost dibuat ulang dan disimpan sebagai akun agent. Di panel, klik Segarkan di halaman server ini.
```

Akun `dbpanel_admin@localhost` yang sudah ada juga diperbaiki: akun yang
dikunci, yang diwajibkan TLS, atau yang memakai cara masuk (plugin) lain
bisa masuk lagi sesudahnya. Perintah lalu mencoba masuk dengan akun itu,
dan baru menyimpannya bila berhasil. Bila masuk gagal, akun yang disimpan
agent tidak diganti, dan perintah menulis sebabnya: "Akun
dbpanel_admin@localhost sudah dibuat ulang di MySQL, tetapi tidak bisa
dipakai masuk (<sebab>), jadi tidak disimpan; akun yang disimpan agent
tidak diganti. …". Sesudah selesai, **Hubungkan MySQL** tidak perlu
diulang; klik **Segarkan** di halaman server.

Bila salah satu perintah ini berakhir tidak biasa (Ctrl-C, SSH putus, batas
10 menit), perintah memasang kunci baca-saja lagi lalu memeriksa server dan
mengatakan salah satu dari tiga hal: sudah selesai (perintah tidak perlu
dijalankan lagi), belum (jalankan lagi), atau tidak bisa dipastikan
(dengan cara melihatnya; bila MySQL mungkin masih menjalankan
pernyataannya, teksnya melarang mengulang dulu).

Sesudah itu tekan **Ulangi dari tahap ini** pada pekerjaan di panel, atau
klik **Segarkan** di halaman server.

#### Memakai lagi server yang dihapus saat masih dikarantina

**Hapus server** pada master lama yang dikarantina tidak mengubah apa pun
di server itu. Bila laporan terakhir server itu menyebut kunci start
"Terkunci", dialog hapus menulis: "Server ini tetap dikarantina
(quarantined) setelah dihapus dari panel: MySQL-nya tetap baca-saja
(read-only) dan kunci start (start lock) tetap terpasang. Untuk memakai
server ini lagi, jalankan di server itu: sudo dbpanel agent set-role
unassigned, atau sudo dbpanel agent set-role master bila server ini akan
menjadi master lagi." Selain itu (belum ada laporan, laporan tanpa keadaan
kunci start, atau kunci "belum terjamin") dialog menulis: "Server ini tetap
dikarantina (quarantined) setelah dihapus dari panel, tetapi kunci start
(start lock)-nya tidak terjamin, jadi MySQL-nya belum tentu baca-saja
(read-only) setelah menyala ulang. Untuk memakai server ini lagi, jalankan
di server itu: sudo dbpanel agent set-role unassigned, atau sudo dbpanel
agent set-role master bila server ini akan menjadi master lagi."

Untuk memakainya lagi, pilih salah satu di server itu:

- **Disiapkan ulang lewat panel:** `sudo dbpanel agent set-role
  unassigned`, lalu ketik `ya`. Peran dan pin sumbernya dihapus; alamat sumbernya dicatat dulu, supaya
   `set-role master` kelak menyebutnya. Agent yang berjalan melepas kunci start setelah MySQL menyala dengan baca-saja
  tersimpan. Perintah menulis langkah berikutnya: "Langkah berikutnya: bila
  server ini sudah dihapus dari panel, tambahkan lagi lewat Tambah server,
  lalu jalankan Buat replika, atau (bila server
  ini memang akan menjadi master) sudo dbpanel agent set-role master di
  server ini lalu Siapkan master. Perhatian: server ini
  tidak lagi dikarantina; agent tidak lagi menjaga MySQL-nya tetap
  baca-saja (read-only)." (juga bila berkas pin tidak bisa dibaca). Baca-saja
  yang tersimpan tetap sampai seseorang mematikannya.
- Setiap `set-role` juga menghapus id karantina (`/etc/dbpanel/quarantine-id`),
  jadi hasil **Periksa data tertinggal** sebelumnya tidak berlaku lagi
  untuk **Amankan**.
- **Menjadi master lagi:** `sudo dbpanel agent set-role master`, lalu ketik
  `ya`. Kunci start dilepas saat itu juga dan server dipin sebagai master.
  Bila bangun ulang pernah gagal atau dibatalkan di server ini, data
  MySQL-nya bisa sudah sebagian dihapus atau diganti salinan master baru
  (lihat "Data tertinggal sesudah bangun ulang"). Daftar database saja
  (`mysql -e 'SHOW DATABASES;'`) tidak membuktikan isinya utuh: bila panel
  pernah menulis "Bangun ulang sebelumnya sudah mulai menyalin data ke
  server ini" atau "… berhenti di tahap Salin data …" untuk server ini,
  jangan jadikan server ini master lagi tanpa admin MySQL. Perintah menulis: "Langkah berikutnya: bila MySQL di server ini masih
  baca-saja (read-only) dan server ini memang akan dipakai aplikasi sebagai
  master, pastikan master lain tidak lagi dipakai, lalu buka dengan: sudo
  dbpanel agent unlock-master". `unlock-master` menyimpan `read_only` dan
  `super_read_only` keduanya OFF, juga `read_only` yang disimpan karantina,
  jadi MySQL tetap bisa ditulis sesudah restart. Dengan agent 0.2.0 atau
  lebih lama, `unlock-master` tidak menghapus `read_only` yang disimpan
  karantina; matikan juga dengan `SET PERSIST read_only=OFF;` sebagai root
  MySQL (misalnya lewat `sudo mysql`, atau `mysql -u root -p` bila root
  MySQL memakai kata sandi).

#### Melepas kunci start dengan tangan

Cara ini melepas kunci start (start lock) master lama tanpa agent. Pakai
hanya bila `set-role master` menulis "kunci start tidak bisa diperiksa",
atau agent tidak bisa dijalankan sama sekali. Kerjakan sebagai root: masuk
dulu dengan `sudo -i`; perintah di bawah ditulis untuk shell root itu,
tanpa `sudo`. Kerjakan berurutan, dan jangan melompati langkah.

Perhatian sebelum mulai: dalam keadaan ini tidak ada yang tahu pasti apakah
MySQL memakai kunci start saat menyala. Panel sendiri memperingatkan
"master lama belum terjamin terkunci saat MySQL menyala. Selama agent-nya
tidak tersambung, jangan nyalakan MySQL-nya; bila MySQL-nya sedang menyala,
pastikan tidak ada aplikasi yang menulis ke server itu", dan cara ini justru
bekerja tanpa agent. Jadi MySQL server ini bisa menyala dalam keadaan bisa ditulis. Dua
master yang sama-sama ditulis aplikasi membuat data keduanya berbeda dan
sebagian hilang. Karena itu langkah 2 wajib, sebelum apa pun yang bisa
membuat server ini menerima tulisan.

1. Hentikan agent: `systemctl stop dbpanel-agent`. Selama perannya
   `quarantined`, agent yang berjalan menulis kunci itu lagi dalam beberapa
   detik.
2. Pastikan tidak ada aplikasi yang bisa menulis ke server ini. Tulisan yang
   masuk ke server ini tidak pernah sampai ke master baru. Hentikan semua
   aplikasi yang memakai MySQL ini, termasuk yang berjalan di server ini
   sendiri, atau ubah pengaturannya supaya tidak lagi mengarah ke server
   ini lalu mulai ulang aplikasi itu. Menutup port MySQL (biasanya 3306) di
   firewall hanya tambahan, bukan pengganti: aplikasi di server ini sendiri
   tersambung lewat socket atau `localhost` tanpa melewati firewall, dan
   sambungan yang sudah terbuka biasanya tetap jalan. Bila MySQL sedang
   menyala, periksa sebelum lanjut:

   ```sh
   mysql -e 'SELECT ID, USER, HOST, DB, COMMAND, TIME FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID();'
   ```

   Yang boleh tampil hanya `event_scheduler` (COMMAND `Daemon`), thread
   replikasi (USER `system user`), dan akun yang dipakai agent (agent sudah
   dihentikan di langkah 1, jadi biasanya tidak ada lagi). Baris lain
   berarti masih ada aplikasi atau orang yang tersambung: hentikan dulu,
   lalu periksa lagi. Periksa juga event terjadwal:

   ```sh
   mysql -e "SELECT EVENT_SCHEMA, EVENT_NAME FROM information_schema.EVENTS WHERE STATUS='ENABLED';"
   ```

   Event yang tampil bisa menulis seperti aplikasi begitu MySQL bisa
   ditulis; langkah 5 membuatnya baca-saja. Bila MySQL mati, tidak ada yang
   bisa diperiksa selain aplikasinya sendiri; langkah 4 mematikan event
   terjadwal sebelum MySQL dinyalakan. Biarkan aplikasi tetap terputus
   sampai langkah 9; sambungkan lagi hanya bila server ini dibuka sebagai
   master di sana. Bila Anda berhenti di sini, jalankan lagi agent:
   `systemctl start dbpanel-agent`.
3. Cari baris kunci di konfigurasi MySQL. Perintah pertama menampilkan
   berkas opsi yang dibaca mysqld (agent mengelola berkas pertama yang
   ada, atau `zz-dbpanel.cnf` di direktori `!includedir` terakhirnya);
   yang kedua mencari barisnya di tempat yang biasa:

   ```sh
   mysqld --verbose --help 2>/dev/null | grep -A1 '^Default options are read'
   grep -rn 'dbpanel-start-lock.sql' /etc/my.cnf /etc/my.cnf.d /etc/mysql /usr/etc/my.cnf 2>/dev/null
   ```

   Bila perintah pertama tidak menampilkan apa pun, ganti `mysqld` dengan
   path lengkapnya: `/usr/sbin/mysqld`, `/usr/libexec/mysqld`,
   `/www/server/mysql/bin/mysqld` atau `/usr/local/mysql/bin/mysqld`. Bila
   `grep` tidak menemukan apa pun, jalankan lagi dengan berkas dari
   perintah pertama dan direktori `!includedir`-nya. Berkas itu
   `<direktori include>/zz-dbpanel.cnf` bila konfigurasi MySQL punya
   direktori include; selain itu blok antara `# BEGIN dbpanel` dan
   `# END dbpanel` di berkas konfigurasi utama. Barisnya berbentuk
   `init_file=<…>/dbpanel-start-lock.sql`; path setelah `init_file=` adalah
   berkas kunci. Bila baris `init_file=` itu tidak ditemukan, berhenti di sini
   dan jangan nyalakan MySQL. Jalankan lagi agent
   (`systemctl start dbpanel-agent`) bila bisa. Bila MySQL sudah menyala,
   jalankan juga pemeriksaan langkah 5 sebelum meninggalkan server ini.
4. Bila MySQL mati, jangan langsung menyalakannya. Tambahkan dulu dua baris
   tepat di bawah baris `init_file=` yang ditemukan di langkah 3:
   `super_read_only=ON` dan `event_scheduler=OFF` (event terjadwal tidak
   jalan selama baris kedua ada, kecuali `event_scheduler` pernah disimpan
   `ON` dengan `SET PERSIST`: nilai tersimpan itu yang dipakai). Kedua
   baris itu bukan jaminan: nilai yang pernah disimpan dengan `SET PERSIST` (misalnya `read_only` atau
   `super_read_only` yang disimpan `OFF`) mengalahkannya, dan berkas kunci
   hanya dijalankan bila mysqld memang memakainya. Perlindungan yang pasti
   hanya langkah 2. Lalu nyalakan MySQL (misalnya `systemctl start mysql`,
   atau `systemctl start mysqld`). Bila MySQL menolak menyala karena
   berkas kuncinya hilang atau tidak terbaca ("Failed to open the bootstrap
   file"), tulis lagi berkas itu dengan isi kunci start, milik root, mode
   0644 (ganti `<berkas kunci>` dengan path dari langkah 3), lalu nyalakan
   lagi:

   ```sh
   printf 'SET GLOBAL super_read_only=ON;\nSET PERSIST read_only=ON;\nSET PERSIST super_read_only=ON;\n' > <berkas kunci>
   chown root:root <berkas kunci>
   chmod 0644 <berkas kunci>
   ```

   Bila MySQL tetap tidak mau menyala, berhenti di sini: jangan hapus
   baris `init_file=` atau berkas kunci; perbaiki dulu sebab yang tertulis di
   log error MySQL. Bila Anda menghentikan cara ini di tengah jalan (di
   langkah ini atau sesudahnya, sebelum langkah 6), hapus lagi baris
   `super_read_only=ON` dan `event_scheduler=OFF` yang Anda tambahkan, lalu
   jalankan lagi agent:
   `systemctl start dbpanel-agent`. Bila baris itu tertinggal, MySQL
   menyala baca-saja setiap kali tidak ada nilai lain yang tersimpan dengan
   `SET PERSIST`, juga setelah server ini kelak dibuka sebagai master.
5. Segera setelah MySQL menyala (juga bila MySQL tadi sudah menyala), ulangi
   pemeriksaan sambungan dari langkah 2, lalu masuk sebagai root MySQL
   (`mysql`, atau `mysql -u root -p` bila root MySQL memakai kata sandi) dan
   jalankan:

   ```sql
   SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only;
   SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables
     WHERE VARIABLE_NAME IN ('read_only', 'super_read_only');
   ```

   Lanjutkan hanya bila yang pertama menjawab `1 1` dan yang kedua
   menunjukkan `ON` untuk kedua nama. Bila tidak, simpan keduanya saat itu
   juga, lalu periksa lagi dengan dua perintah di atas:

   ```sql
   SET PERSIST read_only=ON;
   SET PERSIST super_read_only=ON;
   ```

   Bila salah satu angka pada jawaban pertama `0`, MySQL bisa ditulis sejak
   menyala sampai saat itu. Tulisan yang masuk selama itu (bila langkah 2
   tidak memutus semua aplikasi) tidak ada di master baru; tulisan itu hanya
   ada di server ini. Catat hal itu dan beri tahu penanggung jawab aplikasi
   sebelum memakai server ini lagi.
6. Di berkas dari langkah 3, hapus baris `init_file=<…>/dbpanel-start-lock.sql`,
   dan baris `super_read_only=ON` serta `event_scheduler=OFF` bila Anda
   menambahkannya di langkah 4.
7. Baru sesudah itu hapus berkas `dbpanel-start-lock.sql` yang disebut
   baris tadi. Urutan ini wajib: mysqld menolak menyala bila konfigurasinya
   menyebut berkas yang tidak ada.
8. Hapus id karantina, ubah peran, lalu hapus pin sumber serta berkas
   persetujuan (ganti `master` dengan `unassigned` bila server ini akan
   disiapkan ulang lewat panel):

   ```sh
   rm -f /etc/dbpanel/quarantine-id
   echo master > /etc/dbpanel/role
   rm -f /etc/dbpanel/source /etc/dbpanel/source-addr /etc/dbpanel/rebuild-request /etc/dbpanel/rebuild-approval
   ```

   Id karantina (`quarantine-id`) dihapus lebih dulu, seperti agent
   melakukannya: hasil **Periksa data tertinggal** yang tercatat untuk
   karantina ini tidak boleh berlaku untuk karantina berikutnya.

   Berkas peran harus tetap milik root dan tidak bisa ditulis grup atau
   pengguna lain.
9. Karena langkah 5 memastikan `read_only` dan `super_read_only` tersimpan
   ON, MySQL tetap baca-saja, juga setelah menyala ulang (agent memakai
   syarat yang sama, tersimpan ON, sebelum melepas kunci sendiri). Buka
   hanya bila server ini akan menjadi master yang dipakai aplikasi (bukan
   bila Anda memilih `unassigned`), dan seperti kata `set-role master`:
   "bila MySQL di server ini masih baca-saja (read-only) dan server ini
   memang akan dipakai aplikasi sebagai master, pastikan master lain tidak
   lagi dipakai". Baru sesudah itu buka dengan perintah ini, lalu sambungkan
   lagi aplikasinya:

   ```sh
   dbpanel agent unlock-master
   ```

   Perintah itu menulis "MySQL server ini bisa ditulis lagi, dan tetap
   begitu sesudah MySQL di-restart." Dengan agent 0.2.0 atau lebih lama
   (lihat `dbpanel agent version`), atau bila perintah itu gagal, buka
   sebagai root MySQL: `SET PERSIST super_read_only=OFF; SET PERSIST
   read_only=OFF;`

   Bila Anda memilih `unassigned`, biarkan baca-saja dan jangan arahkan
   aplikasi ke server ini; siapkan ulang lewat panel.

Sesudahnya agent boleh dijalankan lagi: `systemctl start dbpanel-agent`.
Dengan peran `master` atau `unassigned`, agent tidak menulis kunci start.

### Replika lain

Replika lain diarahkan ke master baru di akhir promote. Replika yang tidak
terjangkau saat itu berstatus **Perlu diarahkan ulang ke master baru; akan
dilakukan saat tersambung** dan diarahkan otomatis saat agent-nya
tersambung lagi; tombol **Arahkan sekarang** mencobanya saat itu juga.
Setiap replika mendapat akunnya di master baru sebelum diarahkan; bila akun
itu belum bisa dipakai, replika tetap **Perlu diarahkan ulang** dan master
baru tetap berjalan. Bila alamat replika menurut master baru sudah berganti,
panel membuat akun baru untuk alamat itu, mengganti alamat server di panel
dan memasang ulang sertifikat MySQL replika itu.
Replika yang punya transaksi yang tidak ada di master baru berstatus **Perlu
dibangun ulang**: replikasinya tidak diubah, pin sumbernya dipindah ke
master baru, dan **Resync ulang** dari master baru memperbaikinya (tidak
otomatis). Keduanya memunculkan peringatan sampai selesai.

Bila promote darurat gagal sebelum master diganti (replika terpilih belum
bisa ditulis dan tidak ada yang berubah), halaman pekerjaannya tidak
menawarkan **Ulangi dari tahap ini** dan menulis "Promote ini gagal sebelum
master diganti. "Ulangi dari tahap ini" tidak tersedia untuk keadaan ini:
mulai promote baru dari halaman master." Promote baru menilai lagi jenisnya
dan meminta lagi centang dan kata sandi. Bila promote terencana gagal,
**Ulangi dari tahap ini** tetap ada: ia melanjutkan pekerjaan itu tanpa
menilai lagi daftar **Prasyarat** dan tanpa meminta kata sandi lagi.

Bila promote berhenti setelah replika terpilih sudah bisa ditulis, panel
tidak membatalkannya (tidak ada jalan mundur yang aman dari dua master).
Pekerjaan berhenti dengan status selesai sebagian; buka pekerjaannya dan
tekan **Ulangi dari tahap ini**.

## Panduan

Panduan langkah demi langkah untuk keadaan yang jarang terjadi. Isinya sama
di dua tempat: bagian "Panduan" di README, dan halaman **Panduan** di
panel (menu **Panduan**, butuh login).
Kerjakan langkahnya berurutan. Sebelum menjalankan sebuah perintah, baca
dulu syarat yang tertulis tepat di atasnya.

1. Promote darurat
2. Bangun ulang master lama
3. Memindahkan jadwal cadangan sesudah promote
4. Memperpanjang sertifikat
5. Melepas kunci master lama dengan tangan
6. Master terkunci padahal tidak ada promote
7. Memakai lagi server yang dihapus saat masih dikarantina
8. Memperbaiki baris merah
9. Replika yang tersambung di luar alur panel
10. Memakai bekas replika sebagai server mandiri
11. Pemasangan agent berhenti
12. Replika yang ditahan sesudah promote batal
13. Alamat replika berubah
14. Versi MySQL yang belum diuji

### Promote darurat

Kapan dipakai: master tidak terjangkau (status Diduga tumbang, Tidak
terjangkau, atau agent-nya offline) dan aplikasi harus bisa menulis lagi
lewat salah satu replika.

Transaksi yang belum sampai ke replika terpilih akan hilang dari master
baru. Bila master lama hidup kembali, panel bisa memeriksa dan
mengamankannya.

1. Pastikan master lama benar-benar mati atau tidak lagi dipakai aplikasi.
   Promote darurat membuktikan bahwa master tidak terjangkau dari replika,
   bukan bahwa master mati. Bila master hidup di jaringan lain, tulisan di
   sana akan tertinggal.
2. Buka halaman master, lalu tekan **Promote…**.
3. Baca judul kotak mode. Lanjutkan hanya bila tertulis "Mode: Darurat
   (master tidak terjangkau)". Ragu master benar-benar tidak terjangkau?
   Tekan **Periksa sekarang**.
4. Bila layar menulis "Master menjawab dari replika …", jangan jalankan
   promote darurat: agent replika akan menolaknya. Pulihkan agent master
   dengan perintah ini di server master, lalu jalankan promote terencana:

   ```sh
   sudo systemctl restart dbpanel-agent
   ```

5. Di kotak **Pilih replika yang dijadikan master baru**, pilih replikanya.
   Pilihan bawaan adalah replika lengkap yang paling mutakhir (tanda
   **Paling mutakhir**). Bila kolom posisi replika itu menulis "Transaksi di
   luar master: tidak diketahui. Panel tidak punya server uuid atau kumpulan
   transaksi master, jadi tidak bisa memeriksa apakah replika ini memuat
   transaksi yang tidak ada di master; bila ada, transaksi itu menjadi bagian
   master baru.", promote tetap bisa dijalankan; periksa sendiri replika itu
   bila Anda ragu ada tulisan aplikasi langsung ke sana.
6. Baca daftar **Prasyarat** replika itu. Baris yang belum terpenuhi tidak
   menghalangi promote darurat. Catat baris bertanda "Belum terpenuhi", lalu
   perbaiki sesudah promote (panduan "Memperbaiki baris merah").
7. Isi centang yang tampil. Artinya:
   - "Saya setuju … menjadi master baru tanpa database tersebut.": replika
     itu hanya mengikuti sebagian database. Database lainnya tidak ada di
     master baru; datanya tetap utuh di master lama yang dikarantina dan
     bisa diamankan dari sana.
   - "Saya setuju … diarahkan ulang ke master baru saat tersambung lagi.":
     replika lain yang tidak terjangkau ditandai **Perlu diarahkan ulang**
     dan diarahkan ke master baru saat tersambung lagi.
   - "Saya setuju: replika lain yang bercabang dibangun ulang dari master
     baru.": transaksi yang hanya ada di replika lain itu tidak masuk ke
     master baru.
   - "Saya sudah memastikan master lama mati atau terputus dari aplikasi":
     wajib. Centang hanya bila langkah 1 sudah Anda pastikan sendiri.
8. Tekan **Promote**. Ketik kata sandi panel dan nama master lama (dan nama
   replika bila diminta).
9. Tunggu sampai pekerjaan promote selesai. Promote tidak bisa dibatalkan
   setelah dikirim ke kandidat (langkah "Jadikan master baru").
10. Panel membuka layar pengalihan. Arahkan semua aplikasi yang menulis ke
    database ke **Alamat master baru**, restart aplikasinya, lalu tekan
    **Sudah saya alihkan**.
11. Pindahkan jadwal cadangan ke master baru (panduan
    "Memindahkan jadwal cadangan sesudah promote").
12. Jangan nyalakan MySQL master lama sebelum agent-nya tersambung ke panel.
    Sesudah itu ikuti panduan "Bangun ulang master lama".
13. Bila judul kotak di halaman server master lama tetap "Master lama
    (belum dikarantina; …)" padahal agent-nya sudah tersambung, ikuti
    panduan "Replika yang tersambung di luar alur panel".

### Bangun ulang master lama

Kapan dipakai: sesudah promote, untuk menjadikan master lama yang
dikarantina (quarantined) replika master baru. Bangun ulang (rebuild)
membuang semua data MySQL di master lama dan menggantinya dengan salinan
dari master baru.

1. Buka halaman server master lama. Di sana ada kotak **Master lama**.
2. Tekan **Periksa data tertinggal**. Hasilnya "Tidak ada data tertinggal",
   atau jumlah transaksi yang tidak sampai ke master baru.
3. Bila ada data tertinggal, tekan **Amankan data tertinggal**. Agent
   menulis transaksi itu sebagai berkas SQL di master lama.
4. Tekan **Unduh** pada berkas itu dan simpan di tempat yang aman. Di server,
   berkas itu hanya disimpan 7 hari. Panel tidak memasukkan isinya ke master
   baru; isinya dijalankan ulang secara manual.
5. Pastikan semua aplikasi sudah memakai alamat master baru. Bila belum, buka
   layar pengalihan, alihkan aplikasinya, lalu tekan **Sudah saya alihkan**.
   Bangun ulang baru tersedia sesudah itu.
6. Di kotak **Master lama**, tekan **Bangun ulang sebagai replika**.
7. Di form yang terbuka, kotak **Persetujuan di server** menampilkan
   perintah dengan kode enam angka. Kode itu berlaku 30 menit.
8. Masuk ke master lama sebagai root. Jalankan perintah ini hanya sesudah
   langkah 2 sampai 5 selesai: bila disetujui, SEMUA data MySQL di server
   itu dibuang. Ganti `<kode>` dengan kode dari form:

   ```sh
   sudo dbpanel agent approve <kode>
   ```

9. Layar menampilkan nama server ini, sumber data dan alamat IP-nya.
   Pastikan **Sumber data** dan **Alamat IP** itu memang master baru yang
   sekarang dipakai aplikasi. Bila benar, ketik `ya` lalu Enter. Bila tidak,
   tekan Enter saja.
10. Kembali ke form dan klik **Periksa lagi**. Kotak itu kini menulis "Sudah
    disetujui …".
11. Baca daftar **Prasyarat**. Perbaiki baris bertanda "Belum terpenuhi"
    (panduan "Memperbaiki baris merah"), lalu muat ulang halaman.
12. Isi centang yang diminta form (koneksi yang masih ada, cadangan).
13. Tekan **Bangun ulang sebagai replika**. Ketik kata sandi panel dan nama
    server.
14. Selama bangun ulang berjalan, jangan memakai root MySQL atau akun admin
    panel di server itu. Tunggu sampai pekerjaannya selesai.

Bila bangun ulang gagal atau dibatalkan, panel mengakhiri persetujuan itu,
jadi percobaan berikutnya butuh perintah `approve` baru dengan kode yang
ditampilkan (lihat log pekerjaannya). Persetujuan berlaku 24 jam. Untuk
membatalkannya sebelum bangun ulang dimulai, jalankan di master lama:

```sh
sudo dbpanel agent approve batal
```

### Memindahkan jadwal cadangan sesudah promote

Kapan dipakai: sesudah promote. Master baru sekarang satu-satunya sumber
data, jadi cadangan (backup) yang terjadwal harus dibuat di sana, bukan di
master lama.

1. Cari jadwal cadangan database yang dulu berjalan di master lama,
   misalnya tugas terjadwal yang menjalankan alat cadangan Anda. Catat
   perintahnya, jamnya, dan folder tempat cadangan ditulis. Bila master lama
   mati atau tidak bisa dimasuki (misalnya sesudah promote darurat), ambil
   keterangan itu dari catatan Anda atau dari orang yang memasang jadwalnya.
2. Pasang jadwal yang sama di master baru, dengan alat cadangan yang sama.
3. Bila master lama bisa dimasuki, hentikan jadwal itu di sana, supaya
   tidak ada cadangan baru dari data lama. Bila master lama mati, hentikan
   jadwal itu sebelum MySQL-nya dinyalakan lagi. Jangan hapus berkas
   cadangan lama: bangun ulang tidak menyentuhnya.
4. Jalankan cadangan sekali di master baru dan tunggu sampai selesai.
5. Di panel, buka halaman server master baru. Di kartu **Cadangan
   (backup)**, isi **Folder cadangan** dengan folder tempat cadangan
   ditulis, misalnya `/var/backups/mysql`. Folder harus path absolut. Folder
   di bawah `/home`, `/root`, `/run/user`, `/tmp` atau `/var/tmp` ditolak,
   karena tidak terlihat oleh layanan agent. Folder di bawah direktori
   sistem (misalnya `/etc`, atau `/usr` selain `/usr/local`) juga ditolak.
6. Biarkan **Umur paling lama (jam)** 48, atau isi batas lain (1 sampai 8760
   jam) yang sesuai dengan jadwal cadangan. Tekan **Simpan**.
7. Tunggu sampai kartu itu menulis "Berkas terbaru: … lalu, …". Agent
   memeriksa folder itu paling sering sekali tiap 5 menit.
8. Lihat daftar **Prasyarat** di form **Bangun ulang sebagai replika**
   master lama, atau di layar **Promote…** master baru (hanya untuk
   melihat). Baris **Cadangan (backup)** harus bertanda "Terpenuhi".
9. Bila baris itu belum "Terpenuhi", baca keterangannya, lalu ikuti
   sub-bagian **Cadangan (backup)** di panduan "Memperbaiki baris merah".

Panel hanya melihat umur dan ukuran berkas, bukan apakah cadangan itu bisa
dipulihkan.

### Memperpanjang sertifikat

Kapan dipakai: peringatan **Sertifikat MySQL hampir kedaluwarsa** terbuka
("Sertifikat MySQL … kedaluwarsa dalam … hari."). Biasanya panel
memperpanjang sertifikat MySQL sendiri, 30 hari sebelum habis masa
berlakunya; peringatan itu berarti perpanjangan otomatis belum berhasil.

1. Buka halaman server yang disebut peringatan.
2. Pastikan agent server itu tersambung, dan server itu tidak sedang
   menjalankan pekerjaan lain (lihat **Pekerjaan**). Perpanjangan otomatis
   melewati server seperti itu.
3. Di bagian **Sertifikat MySQL**, tekan **Pasang sertifikat MySQL**.
4. Ketik kata sandi panel. MySQL tidak dimulai ulang.
5. Tunggu sampai pekerjaannya selesai. Bila gagal, sertifikat lama
   dikembalikan, kecuali bila MySQL tidak bisa memuatnya lagi (misalnya
   masa berlakunya sudah habis): saat itu MySQL tetap memakai sertifikat
   baru. Baca log pekerjaannya, yang menyebut mana yang dipakai, perbaiki
   sebabnya, lalu tekan **Ulangi**.
6. Periksa tanggal "berlaku sampai" di bagian **Sertifikat MySQL**.
   Peringatan tertutup sendiri setelah sertifikatnya diperpanjang.

Master lama yang dikarantina tidak bisa diberi sertifikat baru: sertifikat
MySQL-nya dipasang lagi saat dibangun ulang sebagai replika. Sertifikat
HTTPS panel lain hal: lihat bagian "Keamanan" di README.

### Melepas kunci master lama dengan tangan

Cara ini melepas kunci start (start lock) master lama tanpa agent. Pakai
hanya bila `set-role master` menulis "kunci start tidak bisa diperiksa",
atau agent tidak bisa dijalankan sama sekali. Kerjakan sebagai root: masuk
dulu dengan `sudo -i`; perintah di bawah ditulis untuk shell root itu,
tanpa `sudo`. Kerjakan berurutan, dan jangan melompati langkah.

Perhatian sebelum mulai: dalam keadaan ini tidak ada yang tahu pasti apakah
MySQL memakai kunci start saat menyala. Panel sendiri memperingatkan
"master lama belum terjamin terkunci saat MySQL menyala. Selama agent-nya
tidak tersambung, jangan nyalakan MySQL-nya; bila MySQL-nya sedang menyala,
pastikan tidak ada aplikasi yang menulis ke server itu", dan cara ini justru
bekerja tanpa agent. Jadi MySQL server ini bisa menyala dalam keadaan bisa ditulis. Dua
master yang sama-sama ditulis aplikasi membuat data keduanya berbeda dan
sebagian hilang. Karena itu langkah 2 wajib, sebelum apa pun yang bisa
membuat server ini menerima tulisan.

1. Hentikan agent:

   ```sh
   systemctl stop dbpanel-agent
   ```

   Selama perannya `quarantined`, agent yang berjalan menulis kunci itu lagi
   dalam beberapa detik.
2. Pastikan tidak ada aplikasi yang bisa menulis ke server ini. Tulisan yang
   masuk ke server ini tidak pernah sampai ke master baru. Hentikan semua
   aplikasi yang memakai MySQL ini, termasuk yang berjalan di server ini
   sendiri, atau ubah pengaturannya supaya tidak lagi mengarah ke server
   ini lalu mulai ulang aplikasi itu. Menutup port MySQL (biasanya 3306) di
   firewall hanya tambahan, bukan pengganti: aplikasi di server ini sendiri
   tersambung lewat socket atau `localhost` tanpa melewati firewall, dan
   sambungan yang sudah terbuka biasanya tetap jalan. Bila MySQL sedang
   menyala, periksa sebelum lanjut:

   ```sh
   mysql -e 'SELECT ID, USER, HOST, DB, COMMAND, TIME FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID();'
   ```

   Yang boleh tampil hanya `event_scheduler` (COMMAND `Daemon`), thread
   replikasi (USER `system user`), dan akun yang dipakai agent (agent sudah
   dihentikan di langkah 1, jadi biasanya tidak ada lagi). Baris lain
   berarti masih ada aplikasi atau orang yang tersambung: hentikan dulu,
   lalu periksa lagi. Periksa juga event terjadwal:

   ```sh
   mysql -e "SELECT EVENT_SCHEMA, EVENT_NAME FROM information_schema.EVENTS WHERE STATUS='ENABLED';"
   ```

   Event yang tampil bisa menulis seperti aplikasi begitu MySQL bisa
   ditulis; langkah 5 membuatnya baca-saja. Bila MySQL mati, tidak ada yang
   bisa diperiksa selain aplikasinya sendiri; langkah 4 mematikan event
   terjadwal sebelum MySQL dinyalakan. Biarkan aplikasi tetap terputus
   sampai langkah 9; sambungkan lagi hanya bila server ini dibuka sebagai
   master di sana. Bila Anda berhenti di sini, jalankan lagi agent:

   ```sh
   systemctl start dbpanel-agent
   ```

3. Cari baris kunci di konfigurasi MySQL. Perintah pertama menampilkan
   berkas opsi yang dibaca mysqld (agent mengelola berkas pertama yang
   ada, atau `zz-dbpanel.cnf` di direktori `!includedir` terakhirnya);
   yang kedua mencari barisnya di tempat yang biasa:

   ```sh
   mysqld --verbose --help 2>/dev/null | grep -A1 '^Default options are read'
   grep -rn 'dbpanel-start-lock.sql' /etc/my.cnf /etc/my.cnf.d /etc/mysql /usr/etc/my.cnf 2>/dev/null
   ```

   Bila perintah pertama tidak menampilkan apa pun, ganti `mysqld` dengan
   path lengkapnya: `/usr/sbin/mysqld`, `/usr/libexec/mysqld`,
   `/www/server/mysql/bin/mysqld` atau `/usr/local/mysql/bin/mysqld`. Bila
   `grep` tidak menemukan apa pun, jalankan lagi dengan berkas dari
   perintah pertama dan direktori `!includedir`-nya. Berkas itu
   `<direktori include>/zz-dbpanel.cnf` bila konfigurasi MySQL punya
   direktori include; selain itu blok antara `# BEGIN dbpanel` dan
   `# END dbpanel` di berkas konfigurasi utama. Barisnya berbentuk
   `init_file=<…>/dbpanel-start-lock.sql`; path setelah `init_file=` adalah
   berkas kunci. Bila baris `init_file=` itu tidak ditemukan, berhenti di sini
   dan jangan nyalakan MySQL. Jalankan lagi agent bila bisa:

   ```sh
   systemctl start dbpanel-agent
   ```

   Bila MySQL sudah menyala, jalankan juga pemeriksaan langkah 5 sebelum
   meninggalkan server ini.
4. Bila MySQL mati, jangan langsung menyalakannya. Tambahkan dulu dua baris
   tepat di bawah baris `init_file=` yang ditemukan di langkah 3:
   `super_read_only=ON` dan `event_scheduler=OFF` (event terjadwal tidak
   jalan selama baris kedua ada, kecuali `event_scheduler` pernah disimpan
   `ON` dengan `SET PERSIST`: nilai tersimpan itu yang dipakai). Kedua
   baris itu bukan jaminan: nilai yang pernah disimpan dengan `SET PERSIST`
   (misalnya `read_only` atau `super_read_only` yang disimpan `OFF`)
   mengalahkannya, dan berkas kunci hanya dijalankan bila mysqld memang
   memakainya. Perlindungan yang pasti hanya langkah 2. Lalu nyalakan
   MySQL, misalnya:

   ```sh
   systemctl start mysql
   ```

   atau:

   ```sh
   systemctl start mysqld
   ```

   Bila MySQL menolak menyala karena berkas kuncinya hilang atau tidak
   terbaca ("Failed to open the bootstrap file"), tulis lagi berkas itu
   dengan isi kunci start, milik root, mode 0644 (ganti `<berkas kunci>`
   dengan path dari langkah 3), lalu nyalakan lagi:

   ```sh
   printf 'SET GLOBAL super_read_only=ON;\nSET PERSIST read_only=ON;\nSET PERSIST super_read_only=ON;\n' > <berkas kunci>
   chown root:root <berkas kunci>
   chmod 0644 <berkas kunci>
   ```

   Bila MySQL tetap tidak mau menyala, berhenti di sini: jangan hapus
   baris `init_file=` atau berkas kunci; perbaiki dulu sebab yang tertulis di
   log error MySQL. Bila Anda menghentikan cara ini di tengah jalan (di
   langkah ini atau sesudahnya, sebelum langkah 6), hapus lagi baris
   `super_read_only=ON` dan `event_scheduler=OFF` yang Anda tambahkan, lalu
   jalankan lagi agent:

   ```sh
   systemctl start dbpanel-agent
   ```

   Bila baris itu tertinggal, MySQL menyala baca-saja setiap kali tidak ada
   nilai lain yang tersimpan dengan `SET PERSIST`, juga setelah server ini
   kelak dibuka sebagai master.
5. Segera setelah MySQL menyala (juga bila MySQL tadi sudah menyala), ulangi
   pemeriksaan sambungan dari langkah 2, lalu masuk sebagai root MySQL
   (`mysql`, atau `mysql -u root -p` bila root MySQL memakai kata sandi) dan
   jalankan:

   ```sql
   SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only;
   SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables
     WHERE VARIABLE_NAME IN ('read_only', 'super_read_only');
   ```

   Lanjutkan hanya bila yang pertama menjawab `1 1` dan yang kedua
   menunjukkan `ON` untuk kedua nama. Bila tidak, simpan keduanya saat itu
   juga, lalu periksa lagi dengan dua perintah di atas:

   ```sql
   SET PERSIST read_only=ON;
   SET PERSIST super_read_only=ON;
   ```

   Bila salah satu angka pada jawaban pertama `0`, MySQL bisa ditulis sejak
   menyala sampai saat itu. Tulisan yang masuk selama itu (bila langkah 2
   tidak memutus semua aplikasi) tidak ada di master baru; tulisan itu hanya
   ada di server ini. Catat hal itu dan beri tahu penanggung jawab aplikasi
   sebelum memakai server ini lagi.
6. Di berkas dari langkah 3, hapus baris `init_file=<…>/dbpanel-start-lock.sql`,
   dan baris `super_read_only=ON` serta `event_scheduler=OFF` bila Anda
   menambahkannya di langkah 4.
7. Baru sesudah itu hapus berkas `dbpanel-start-lock.sql` yang disebut
   baris tadi. Urutan ini wajib: mysqld menolak menyala bila konfigurasinya
   menyebut berkas yang tidak ada.
8. Hapus id karantina, ubah peran, lalu hapus pin sumber serta berkas
   persetujuan (ganti `master` dengan `unassigned` bila server ini akan
   disiapkan ulang lewat panel):

   ```sh
   rm -f /etc/dbpanel/quarantine-id
   echo master > /etc/dbpanel/role
   rm -f /etc/dbpanel/source /etc/dbpanel/source-addr /etc/dbpanel/rebuild-request /etc/dbpanel/rebuild-approval
   ```

   Id karantina (`quarantine-id`) dihapus lebih dulu, seperti agent
   melakukannya: hasil **Periksa data tertinggal** yang tercatat untuk
   karantina ini tidak boleh berlaku untuk karantina berikutnya.

   Berkas peran harus tetap milik root dan tidak bisa ditulis grup atau
   pengguna lain.
9. Karena langkah 5 memastikan `read_only` dan `super_read_only` tersimpan
   ON, MySQL tetap baca-saja, juga setelah menyala ulang (agent memakai
   syarat yang sama, tersimpan ON, sebelum melepas kunci sendiri). Buka
   hanya bila server ini akan menjadi master yang dipakai aplikasi (bukan
   bila Anda memilih `unassigned`), dan seperti kata `set-role master`:
   "bila MySQL di server ini masih baca-saja (read-only) dan server ini
   memang akan dipakai aplikasi sebagai master, pastikan master lain tidak
   lagi dipakai". Baru sesudah itu buka dengan perintah ini, lalu sambungkan
   lagi aplikasinya:

   ```sh
   dbpanel agent unlock-master
   ```

   Perintah itu menulis "MySQL server ini bisa ditulis lagi, dan tetap
   begitu sesudah MySQL di-restart." Dengan agent 0.2.0 atau lebih lama
   (lihat `dbpanel agent version`), atau bila perintah itu gagal, buka
   sebagai root MySQL: `SET PERSIST super_read_only=OFF; SET PERSIST
   read_only=OFF;`

   Bila Anda memilih `unassigned`, biarkan baca-saja dan jangan arahkan
   aplikasi ke server ini; siapkan ulang lewat panel.

Sesudahnya agent boleh dijalankan lagi:

```sh
systemctl start dbpanel-agent
```

Dengan peran `master` atau `unassigned`, agent tidak menulis kunci start.

### Master terkunci padahal tidak ada promote

Kapan dipakai: master yang dipakai aplikasi menjadi baca-saja (read-only),
misalnya berstatus **Terkunci** atau dengan peringatan **Master terkunci**,
padahal tidak ada promote yang berjalan atau baru selesai.

1. Pastikan memang tidak ada promote: di halaman **Pekerjaan** tidak ada
   pekerjaan promote yang berjalan atau baru selesai, dan tidak ada master
   lain yang dipakai aplikasi.
2. Di halaman server master itu, buka **Detail teknis** dan baca baris
   "Peran dipin: …".
3. Bila tertulis `dikarantina`, server itu dikarantina. Karantina hanya
   berakhir lewat bangun ulang yang selesai, atau dengan `set-role` di
   server itu sendiri. Jalankan perintah ini di server itu hanya bila
   master lain tidak lagi dipakai: bila master lain masih dipakai aplikasi,
   Anda akan punya dua master yang bisa ditulis.

   ```sh
   sudo dbpanel agent set-role master
   ```

4. Perintah menampilkan keadaan server itu dan apa yang berubah setelahnya.
   Ketik `ya` lalu Enter. Jawaban lain, atau input kosong, membatalkan.
5. Baca hasil langkah pertamanya: "Kunci start dilepas: …", "Kunci start
   tidak ditemukan; …" atau "MySQL tidak ditemukan di server ini; …". Bila
   perintah menulis "kunci start tidak bisa diperiksa …", ikuti panduan
   "Melepas kunci master lama dengan tangan". Bila perintah menulis "kunci
   start tidak bisa dilepas (…); peran tidak diubah", server itu tetap
   dikarantina dan kuncinya tetap terpasang: perbaiki sebab di dalam kurung
   bila Anda bisa lalu jalankan `set-role master` sekali lagi, atau ikuti
   panduan "Melepas kunci master lama dengan tangan". Bila perintah meminta
   "Jalankan perintah ini lagi", jalankan `set-role master` sekali lagi. Bila perintah menulis "Peran sudah diubah, tetapi tanda kunci promote …", perannya sudah berubah tetapi tanda kunci promote di MySQL belum diganti: kalimat itu menyebut kapan agent memeriksanya lagi, dan sampai itu beres server itu belum aman dipakai sebagai master, jadi jangan jalankan langkah 6 dulu.
6. Bila "Peran dipin" `master` tetapi MySQL masih baca-saja (misalnya
   dikunci dengan `lock-master`, atau sesudah langkah 3 sampai 5), buka
   hanya bila server ini memang dipakai aplikasi sebagai master dan master
   lain tidak lagi dipakai:

   ```sh
   sudo dbpanel agent unlock-master
   ```

   Perintah itu menulis "MySQL server ini bisa ditulis lagi, dan tetap
   begitu sesudah MySQL di-restart." Bila perintah itu malah bertanya
   "Server ini dikunci untuk promote kandidat …", master ini dikunci oleh
   promote terencana dan panduan ini bukan untuknya: tekan Enter saja
   (membatalkan), lalu pakai **Buka kunci promote** (lihat "Promote" di
   README). Bila perintah bertanya "Tanda "sedang membuka kunci" di MySQL server ini dipegang sambungan lain …", ada perintah lain yang sedang membuka kunci server ini: tekan Enter saja (membatalkan) dan jalankan lagi sebentar lagi. Bila tanda itu tetap dipegang sesudah beberapa kali mencoba, ketik ya hanya bila Anda yakin tidak ada promote ke server lain yang berjalan dan master lain tidak dipakai: MySQL dibuka tanpa tanda itu, dan promote ke server lain yang sedang berjalan tidak melihatnya, sehingga dua server bisa menerima tulisan. Dengan agent 0.2.0 atau lebih lama, `unlock-master` tidak
   menghapus `read_only` yang disimpan karantina, jadi MySQL baca-saja lagi
   setelah restart; lihat langkah 4 "Menjadi master lagi" di panduan
   "Memakai lagi server yang dihapus saat masih dikarantina".

Peringatan **Kunci promote master dipertahankan** bukan untuk panduan ini:
kunci itu dipasang promote terencana. Bukanya dengan **Buka kunci promote**
(lihat "Promote" di README), tetapi hanya bila perintah promote-nya belum
dikirim ke kandidat. Bila peringatan di halaman master menulis "Master ini
dikunci oleh promote terencana (pekerjaan <pekerjaan>) yang sudah dikirim ke
kandidat. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini": panel
membaca kandidat lebih dulu. Jalankan sudo dbpanel agent unlock-master di
server master hanya sesudah Anda memastikan kandidat promote itu bukan
master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server
kandidat itu sendiri, atau host-nya mati.", jangan pakai **Buka kunci
promote**: buka pekerjaannya dan tekan **Ulangi dari tahap ini**. Bila
tertulis "Master ini dikunci oleh promote yang sedang berjalan (pekerjaan
<pekerjaan>). Tunggu sampai pekerjaan itu berakhir, dan jangan jalankan sudo
dbpanel agent unlock-master selama itu. Bila sesudah pekerjaan itu berakhir
master masih terkunci, buka pekerjaan itu di panel dan ikuti petunjuknya.",
tunggu. Bila halaman pekerjaan promote
menampilkan kotak pilihan "Master <server> tetap terkunci: kandidat
<server> memuat <angka> transaksi yang tidak ada di master. …", pilih
tindakan di kotak itu; panduan ini bukan untuknya.

### Memakai lagi server yang dihapus saat masih dikarantina

Kapan dipakai: master lama dihapus dari panel selagi masih dikarantina, dan
sekarang akan dipakai lagi.

**Hapus server** pada master lama yang dikarantina tidak mengubah apa pun
di server itu. Bila laporan terakhir server itu menyebut kunci start
"Terkunci", dialog hapus menulis: "Server ini tetap dikarantina
(quarantined) setelah dihapus dari panel: MySQL-nya tetap baca-saja
(read-only) dan kunci start (start lock) tetap terpasang. Untuk memakai
server ini lagi, jalankan di server itu: sudo dbpanel agent set-role
unassigned, atau sudo dbpanel agent set-role master bila server ini akan
menjadi master lagi." Selain itu (belum ada laporan, laporan tanpa keadaan
kunci start, atau kunci "belum terjamin") dialog menulis: "Server ini tetap
dikarantina (quarantined) setelah dihapus dari panel, tetapi kunci start
(start lock)-nya tidak terjamin, jadi MySQL-nya belum tentu baca-saja
(read-only) setelah menyala ulang. Untuk memakai server ini lagi, jalankan
di server itu: sudo dbpanel agent set-role unassigned, atau sudo dbpanel
agent set-role master bila server ini akan menjadi master lagi."

Pilih salah satu, lalu kerjakan di server itu.

**Disiapkan ulang lewat panel:**

1. Jalankan perintah ini, lalu ketik `ya`:

   ```sh
   sudo dbpanel agent set-role unassigned
   ```

   Peran dan pin sumbernya dihapus; alamat sumbernya dicatat dulu, supaya
   `set-role master` kelak menyebutnya. Agent yang berjalan melepas kunci start
   setelah MySQL menyala dengan baca-saja tersimpan. Perintah menulis
   langkah berikutnya: "Langkah berikutnya: bila server ini sudah dihapus
   dari panel, tambahkan lagi lewat Tambah server, lalu jalankan Buat replika, atau (bila server
  ini memang akan menjadi master) sudo dbpanel agent set-role master di
  server ini lalu Siapkan master. Perhatian: server ini tidak lagi dikarantina;
   agent tidak lagi menjaga MySQL-nya tetap baca-saja (read-only)." (juga
   bila berkas pin tidak bisa dibaca). Baca-saja yang tersimpan tetap
   sampai seseorang mematikannya.

**Menjadi master lagi:**

1. Bila bangun ulang pernah gagal atau dibatalkan di server ini, data
   MySQL-nya bisa sudah sebagian dihapus atau diganti salinan master baru
   (lihat "Data tertinggal sesudah bangun ulang" di README). Daftar database
   saja (`mysql -e 'SHOW DATABASES;'`) tidak membuktikan isinya utuh: bila
   panel pernah menulis "Bangun ulang sebelumnya sudah mulai menyalin data
   ke server ini" atau "… berhenti di tahap Salin data …" untuk server ini,
   jangan jadikan server ini master lagi tanpa admin MySQL.
2. Jalankan perintah ini, lalu ketik `ya`. Kunci start dilepas saat itu
   juga dan server dipin sebagai master.

   ```sh
   sudo dbpanel agent set-role master
   ```

3. Perintah menulis: "Langkah berikutnya: bila MySQL di server ini masih
   baca-saja (read-only) dan server ini memang akan dipakai aplikasi sebagai
   master, pastikan master lain tidak lagi dipakai, lalu buka dengan: sudo
   dbpanel agent unlock-master". Jalankan hanya bila MySQL masih baca-saja
   (read-only), server ini memang akan dipakai aplikasi sebagai master, dan
   master lain tidak lagi dipakai:

   ```sh
   sudo dbpanel agent unlock-master
   ```

   Perintah itu menulis "MySQL server ini bisa ditulis lagi, dan tetap
   begitu sesudah MySQL di-restart."
4. Hanya dengan agent 0.2.0 atau lebih lama (lihat `sudo dbpanel agent
   version`), dan hanya bila Anda menjalankan langkah 3: `unlock-master`
   versi itu tidak menghapus `read_only` yang disimpan karantina, jadi
   matikan juga sebagai root MySQL dengan `SET PERSIST read_only=OFF;`

Setiap `set-role` juga menghapus id karantina (`/etc/dbpanel/quarantine-id`),
jadi hasil **Periksa data tertinggal** sebelumnya tidak berlaku lagi untuk
**Amankan**.

### Memperbaiki baris merah

Kapan dipakai: daftar **Prasyarat** di sebuah layar tindakan menampilkan
baris bertanda "Belum terpenuhi" (merah; tombolnya mati, kecuali baris
**Cadangan (backup)** untuk folder di bawah direktori sistem) atau "Perlu
perhatian" (kuning).

1. Cari sub-bagian di bawah yang judulnya sama dengan nama baris itu: [Versi agent](#versi-agent), [Pin master](#pin-master), [Jam (clock)](#jam-clock), [Pemeriksaan sertifikat TLS](#pemeriksaan-sertifikat-tls), [Ruang disk](#ruang-disk), [Akun panel](#akun-panel), [performance_schema](#performance_schema), [Cadangan (backup)](#cadangan-backup), [Persetujuan di server](#persetujuan-di-server), [Port MySQL master](#port-mysql-master), [Log audit](#log-audit), [Cadangan panel.key](#cadangan-panelkey), [Daftar port replika](#daftar-port-replika), [Bekas replika](#bekas-replika).
2. Kerjakan perbaikannya.
3. Muat ulang layar tindakan. Baris itu harus bertanda "Terpenuhi".

Tidak ada tombol untuk melewati baris merah saat tindakan terencana dimulai.
**Ulangi dari tahap ini** pada promote terencana yang gagal sebelum perintah
promote dikirim ke kandidat membaca lagi daftar **Prasyarat** dan meminta
kata sandi panel setiap kali, seperti saat memulainya; bila master masih
terkunci oleh promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari
tahap ini** dan **Setujui** pada pekerjaan yang langkah sisanya tidak
membuang data (misalnya Buat replika sesudah salinannya jadi, atau promote
yang perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu.
"Langkah sisanya" berarti langkah yang belum dijalankan pekerjaan itu.
Promote darurat tidak pernah ditolak oleh sebuah baris.

Baris yang belum diketahui berwarna kuning: "<baris> belum diketahui: agent
<server> sedang tidak tersambung." (perbaikannya: "Pastikan agent di server
itu berjalan dan tersambung ke panel, lalu muat ulang halaman ini."), atau
"<baris> belum diketahui: agent <server> belum melaporkannya." (tunggu
laporan berikutnya, lalu muat ulang; untuk baris **Akun panel**, lihat
sub-bagiannya). Baris **Jam (clock)**, **Ruang disk** dan
**performance_schema** hanya dinilai dari laporan baru agent yang
tersambung; bila laporan terakhirnya sudah lama, tertulis (kuning):
"<baris> di <server> belum diketahui: laporan terakhir server ini sudah lama
(<umur>)." Tunggu laporan berikutnya, lalu muat ulang; bila baris itu tetap
kuning, klik **Periksa sekarang** di halaman server itu, lalu muat ulang.

**Pesan dari agent dan dari terminal root.** Pesan di bawah ini bukan baris **Prasyarat**. Pesan ini
muncul di log pekerjaan, di halaman server, atau di terminal server saat root menjalankan
`sudo dbpanel agent …`. Cari judul yang mirip dengan tulisan di layar (Ctrl+F membantu). Tiap judul
berisi, berurutan: **Yang harus dilakukan**, **Artinya**, dan teks lengkap dari layar yang dilipat
(klik **Teks lengkap di layar**; bagian dalam `<…>` diganti nilai sebenarnya). Perintah
`sudo dbpanel agent …` dan SQL root dijalankan di server yang disebut di langkahnya, bukan di
panel. Di langkah-langkah, **server ini** ialah server yang menampilkan pesan itu (di log pekerjaan: server
yang disebut pada `Pesan dari agent <server>`; di terminal: server tempat Anda menjalankan perintah), dan
**server kandidat** ialah server dengan server_uuid yang disebut pesan. Kata yang belum dikenal ada di
[Istilah](#istilah). Untuk baris **Prasyarat** sendiri, pakai sub-bagian yang judulnya sama dengan
nama baris, sesudah daftar pesan ini (mulai dari [Versi agent](#versi-agent)).

**Daftar pesan**

- [Saat menjadikan server master atau memakai bekas replika](#saat-menjadikan-server-master-atau-memakai-bekas-replika)
  - [Server ini bekas replika](#server-ini-bekas-replika)
  - [Bekas master yang digantikan server lain](#bekas-master-yang-digantikan-server-lain)
  - [Server ini bekas master yang kunci promotenya diklaim kandidat](#server-ini-bekas-master-yang-kunci-promotenya-diklaim-kandidat)
  - [Agent tidak bisa memastikan server ini bukan bekas replika](#agent-tidak-bisa-memastikan-server-ini-bukan-bekas-replika)
  - [Replikasi masih dikonfigurasi di server ini](#replikasi-masih-dikonfigurasi-di-server-ini)
  - [Catatan bekas replika tidak bisa ditulis di server ini](#catatan-bekas-replika-tidak-bisa-ditulis-di-server-ini)
  - [MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin](#mysql-sudah-dikonfigurasi-sebagai-master-tetapi-peran-tidak-dipin)
  - [Pin sumber gagal ditulis, replikasi tidak dikonfigurasi](#pin-sumber-gagal-ditulis-replikasi-tidak-dikonfigurasi)
  - [Perintah ditolak: tidak bisa dipastikan baca-saja sebelum data dimuat](#perintah-ditolak-tidak-bisa-dipastikan-baca-saja-sebelum-data-dimuat)
  - [Server ini dikunci baca-saja penuh sebelum perintah (peringatan)](#server-ini-dikunci-baca-saja-penuh-sebelum-perintah-peringatan)
  - [Perintah ditolak: tidak bisa dipastikan tetap baca-saja sesudah dinyalakan ulang](#perintah-ditolak-tidak-bisa-dipastikan-tetap-baca-saja-sesudah-dinyalakan-ulang)
  - [MySQL di server ini menyala bisa ditulis walau nilai baca-saja sudah disimpan](#mysql-di-server-ini-menyala-bisa-ditulis-walau-nilai-baca-saja-sudah-disimpan)
  - [MySQL sudah dinyalakan ulang, tetapi keadaan baca-sajanya tidak bisa dibaca](#mysql-sudah-dinyalakan-ulang-tetapi-keadaan-baca-sajanya-tidak-bisa-dibaca)
- [Saat promote terencana ditolak atau dibatalkan](#saat-promote-terencana-ditolak-atau-dibatalkan)
  - [Kunci sewa promote tidak bisa diambil di MySQL server ini](#kunci-sewa-promote-tidak-bisa-diambil-di-mysql-server-ini)
  - [Promote ditolak: tanda klaim promote dipegang sambungan id …, padahal belum ada promote](#promote-ditolak-tanda-klaim-promote-dipegang-sambungan-id--padahal-belum-ada-promote)
  - [persisted_globals_load di MySQL server ini OFF](#persisted_globals_load-di-mysql-server-ini-off)
  - [Tanda kunci promote di MySQL server ini tidak bisa ditulis](#tanda-kunci-promote-di-mysql-server-ini-tidak-bisa-ditulis)
  - [Replika menjawab di port MySQL tetapi menolak dibaca](#replika-menjawab-di-port-mysql-tetapi-menolak-dibaca)
  - [Tanda kunci promote untuk kandidat tidak bisa dipasang](#tanda-kunci-promote-untuk-kandidat-tidak-bisa-dipasang)
  - [Promote dibatalkan sebelum tulis dibuka: klaim di master lama tidak selesai](#promote-dibatalkan-sebelum-tulis-dibuka-klaim-di-master-lama-tidak-selesai)
  - [Daftar kunci promote yang sudah dipakai mencapai batasnya](#daftar-kunci-promote-yang-sudah-dipakai-mencapai-batasnya)
  - [Master lama memakai tanda kunci promote versi lama](#master-lama-memakai-tanda-kunci-promote-versi-lama)
  - [Master lama sudah melepas kunci sewanya dan tetap terkunci](#master-lama-sudah-melepas-kunci-sewanya-dan-tetap-terkunci)
- [Master tetap terkunci](#master-tetap-terkunci)
  - [Replika tidak menjawab saat master dikunci](#replika-tidak-menjawab-saat-master-dikunci)
  - [Master ini tidak lagi memegang kunci sewa promote](#master-ini-tidak-lagi-memegang-kunci-sewa-promote)
  - [Kunci promote dipasang agent versi lama](#kunci-promote-dipasang-agent-versi-lama)
  - [Master terkunci: tanda klaim promote dipegang sambungan id …, kandidat sedang membuka tulis](#master-terkunci-tanda-klaim-promote-dipegang-sambungan-id--kandidat-sedang-membuka-tulis)
  - [Master lama tetap terkunci dan aman](#master-lama-tetap-terkunci-dan-aman)
  - [Kunci promote tidak dibuka: berkas kunci tidak bisa ditulis](#kunci-promote-tidak-dibuka-berkas-kunci-tidak-bisa-ditulis)
  - [Catatan kandidat promote yang tertinggal](#catatan-kandidat-promote-yang-tertinggal)
  - [Catatan kandidat promote tidak bisa ditulis di direktori agent](#catatan-kandidat-promote-tidak-bisa-ditulis-di-direktori-agent)
  - [Server ini memegang catatan kandidat; baca-saja tidak bisa dipastikan](#server-ini-memegang-catatan-kandidat-baca-saja-tidak-bisa-dipastikan)
  - [Daftar tanda kunci promote tidak bisa dibaca](#daftar-tanda-kunci-promote-tidak-bisa-dibaca)
  - [Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan …](#jangan-nyalakan-mysql-server-ini-dengan-tangan-sebelum-memastikan-)
  - [Tanda kunci promote lama masih ada di MySQL server ini](#tanda-kunci-promote-lama-masih-ada-di-mysql-server-ini)
- [Kunci baca-saja penuh dan kunci backup](#kunci-baca-saja-penuh-dan-kunci-backup)
  - [Kunci baca-saja penuh di MySQL server ini belum terpasang lagi](#kunci-baca-saja-penuh-di-mysql-server-ini-belum-terpasang-lagi)
  - [PERINGATAN: server dikarantina, kunci baca-saja penuh belum terpasang](#peringatan-server-dikarantina-kunci-baca-saja-penuh-belum-terpasang)
  - [Kunci baca-saja penuh belum terpasang lagi sesudah 60 detik (terminal)](#kunci-baca-saja-penuh-belum-terpasang-lagi-sesudah-60-detik-terminal)
  - [Agent memutus sambungan yang memegang kunci backup MySQL di server ini](#agent-memutus-sambungan-yang-memegang-kunci-backup-mysql-di-server-ini)
  - [Bangun ulang belum selesai: kunci backup dipegang terus](#bangun-ulang-belum-selesai-kunci-backup-dipegang-terus)
  - [Tanda kunci promote tidak ditulis: kunci backup dipegang](#tanda-kunci-promote-tidak-ditulis-kunci-backup-dipegang)
- [Perintah root di terminal server](#perintah-root-di-terminal-server)
  - [Pertanyaan set-role master: Ketik ya untuk melanjutkan](#pertanyaan-set-role-master-ketik-ya-untuk-melanjutkan)
  - [Kandidat promote mungkin sudah membuka tulis (pertanyaan unlock-master)](#kandidat-promote-mungkin-sudah-membuka-tulis-pertanyaan-unlock-master)
  - [Berkas kunci promote di server ini tidak bisa dibaca](#berkas-kunci-promote-di-server-ini-tidak-bisa-dibaca)
  - [Tanda kunci promote tidak bisa diganti, jadi server ini tidak dibuka](#tanda-kunci-promote-tidak-bisa-diganti-jadi-server-ini-tidak-dibuka)
  - [Server ini tidak dibuka: tanda klaim promote dipegang sambungan id …](#server-ini-tidak-dibuka-tanda-klaim-promote-dipegang-sambungan-id-)
  - [JALAN TERAKHIR: buka paksa](#jalan-terakhir-buka-paksa)
  - [Tidak ada berkas kunci promote, tetapi MySQL masih memuat tanda kunci lama](#tidak-ada-berkas-kunci-promote-tetapi-mysql-masih-memuat-tanda-kunci-lama)
  - [Server ini dipin sebagai … dan memegang catatan kandidat](#server-ini-dipin-sebagai--dan-memegang-catatan-kandidat)
- [Langkah yang dipakai berulang](#langkah-yang-dipakai-berulang)
  - [Memeriksa apakah server kandidat bisa ditulis](#memeriksa-apakah-server-kandidat-bisa-ditulis)
  - [Perintah sudo dbpanel agent unlock-master](#perintah-sudo-dbpanel-agent-unlock-master)
  - [Membuat akun admin MySQL untuk panel](#membuat-akun-admin-mysql-untuk-panel)
- [Istilah](#istilah)

##### Saat menjadikan server master atau memakai bekas replika

###### Server ini bekas replika

**Yang harus dilakukan**

1. Bila master lama masih dipakai aplikasi: jangan jadikan server ini master. Dua server yang sama-sama ditulis menyimpan data yang berbeda.
2. Bila server ini memang akan menjadi master (master lama tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri): jalankan di server ini `sudo dbpanel agent set-role master`, lalu ulangi langkah itu dari panel.

**Artinya.** Datanya salinan master lain, jadi agent tidak menjadikannya master dan tidak membukanya untuk ditulis sampai root di server ini setuju. Persetujuannya satu perintah, `set-role master`: ia menyebut akibatnya, lalu bertanya; hanya jawaban `ya` yang melanjutkan, jawaban lain membatalkan.

<details>
<summary>Teks lengkap di layar</summary>

**Server ini bekas replika.** Datanya salinan master lain, jadi agent tidak menjadikannya master dan
tidak membukanya untuk ditulis sampai root di server itu setuju. Persetujuannya satu perintah,
`sudo dbpanel agent set-role master`: ia menyebut akibatnya, lalu bertanya; hanya jawaban `ya` yang
melanjutkan, jawaban lain membatalkan.

Tertulis: "server ini bekas replika (`<sebab>`): datanya salinan master lain, jadi panel tidak boleh
menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila master lama itu
masih dipakai aplikasi, jangan jadikan server ini master: dua server yang sama-sama ditulis
menyimpan data yang berbeda. Bila server ini memang akan menjadi master, jalankan di server ini:
sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel" Sebab di dalam kurung salah
satu dari: "sumber yang dipin `<alamat sumber>`" (server ini dipin mengikuti sumber itu); "dilepas
dari replika `<sumber>` pada `<waktu>`" (panel pernah melepasnya dari replika; bila sumbernya tidak
tercatat, tertulis "dilepas dari replika pada `<waktu>`"). Teks ini, dan sebutan "datanya salinan",
hanya muncul bila terbukti: agent menyiapkan replikasinya, atau melihat replikasi di server ini saat
ia berperan replika. Di teks "konfigurasi master sudah ditulis" di bawah, sebabnya bisa juga: "kunci promote yang diklaim kandidat dengan server_uuid `<server_uuid kandidat>` dilepas
root".

</details>

###### Bekas master yang digantikan server lain

**Yang harus dilakukan**

1. Periksa server yang disebut teks itu: masih dipakai aplikasi atau tidak, dan data mana yang hanya ada di salah satu server. Jangan membuang data server ini sebelum itu selesai.
2. Bila server itu masih dipakai aplikasi: jangan jadikan server ini master. Dua server yang sama-sama ditulis menyimpan data yang berbeda.
3. Bila server ini memang akan menjadi master: jalankan di server ini `sudo dbpanel agent set-role master`, lalu ulangi langkah itu dari panel.

**Artinya.** Server ini dulu master, lalu server lain menjadi master dan server ini dikarantina tanpa pernah dibangun ulang. Datanya miliknya sendiri, bukan salinan: ia mungkin memuat transaksi yang tidak sampai ke server lain itu, dan sebaliknya.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "server ini bekas master; sesudah itu server `<alamat master baru>` menjadi master.
Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain, jadi panel tidak boleh
menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah. Jangan membuang
data salah satunya, dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa.
Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role
master, lalu ulangi langkah ini dari panel"

Bila catatan di server ini ditulis agent versi lama, root sendiri yang mengubah perannya, atau agent
tidak pernah melihat bukti bahwa server ini mengikuti server lain (replikasi disiapkan, atau
terlihat saat server berperan replika), agent tidak tahu apakah server ini bekas replika atau bekas
master. Tertulis: "agent tidak
bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber `<alamat sumber>`)
tidak menyebutnya. Bila bekas master, server ini dan master penggantinya mungkin masing-masing
memuat data yang tidak ada di yang lain. Panel tidak boleh menjadikan server ini master atau
membukanya untuk ditulis; tidak ada yang diubah. Jangan membuang data server ini, dan jangan
membukanya untuk ditulis, sebelum data kedua server diperiksa. Bila server ini memang akan menjadi
master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari
panel" Bila catatan itu tidak memuat alamat, sumbernya tertulis "tidak tercatat". Perlakukan server
ini seperti bekas master sampai Anda tahu pasti.

Bila tidak ada catatan dan tidak ada sumber yang dipin, tetapi MySQL baca-saja dan memuat transaksi
dari server lain, tertulis: "agent tidak bisa memastikan data server ini hanya salinan: MySQL
baca-saja dan memuat transaksi dari server lain, tetapi bekas master pun bisa begitu, dan bekas
master bisa memuat data yang tidak ada di server lain. Panel tidak boleh menjadikan server ini
master atau membukanya untuk ditulis; tidak ada yang diubah. Jangan membuang data server ini, dan
jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. Bila
server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master,
lalu ulangi langkah ini dari panel"

</details>

###### Server ini bekas master yang kunci promotenya diklaim kandidat

**Yang harus dilakukan**

1. Periksa dulu apakah server kandidat (server dengan server_uuid yang disebut) bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)).
2. Bila teksnya juga menyebut sebuah alamat sumber (sumber yang tercatat di server ini): periksa server itu juga.
3. Bila salah satunya bisa ditulis: jangan jadikan server ini master; Anda akan punya dua master.
4. Bila tidak ada yang bisa ditulis dan server ini memang akan menjadi master lagi: jalankan di server ini `sudo dbpanel agent set-role master` (perintah itu menyebut pemeriksaannya), lalu ulangi langkah itu dari panel.

**Artinya.** Server ini dulu master yang kunci promotenya diklaim sebuah kandidat, lalu root melepas kunci itu. Kandidat itu mungkin sudah menjadi master.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid
`<server_uuid kandidat>` lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master; panel
tidak boleh menjadikan server ini master atau membukanya untuk ditulis; tidak ada yang diubah.
Jangan jadikan server ini master bila server dengan server_uuid `<server_uuid kandidat>` bisa
ditulis: Anda akan punya dua master. Bila server ini memang akan menjadi master lagi, jalankan di
server ini: sudo dbpanel agent set-role master (perintah itu menyebut pemeriksaannya), lalu ulangi
langkah ini dari panel" Artinya: server ini dulu master yang kunci promotenya diklaim sebuah
kandidat, lalu root melepas kunci itu. Periksa dulu apakah server dengan server_uuid itu bisa
ditulis; perintah `set-role master` menyebut pemeriksaannya.

Bila server ini juga pernah menjadi replika, tertulis: "server ini bekas master yang kunci
promotenya diklaim kandidat dengan server_uuid `<server_uuid kandidat>` lalu dilepas root, dan juga
tercatat sebagai replika `<alamat sumber>`; panel tidak boleh menjadikan server ini master atau
membukanya untuk ditulis; tidak ada yang diubah. Jangan jadikan server ini master bila salah satu
dari kedua server itu bisa ditulis: Anda akan punya dua master. Bila server ini memang akan menjadi
master lagi, jalankan di server ini: sudo dbpanel agent set-role master (perintah itu menyebut
pemeriksaannya), lalu ulangi langkah ini dari panel" Periksa kedua server itu. Bila yang tercatat hanya sumbernya (server ini tidak terbukti pernah menjadi replikanya, misalnya karena server itu yang menggantikannya sebagai master), bagian tengahnya tertulis "lalu dilepas root, dan juga tercatat dengan sumber `<alamat sumber>`;".

</details>

###### Agent tidak bisa memastikan server ini bukan bekas replika

**Yang harus dilakukan**

1. Bila ini hanya gangguan sesaat: ulangi langkah itu dari panel.
2. Bila server ini memang akan menjadi master dan tidak menerima replikasi dari master lain yang masih dipakai aplikasi: jalankan di server ini `sudo dbpanel agent set-role master`, lalu ulangi langkah itu dari panel.

**Artinya.** Agent tidak bisa membaca buktinya, jadi menolak dan tidak mengubah apa pun.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "agent tidak bisa memastikan server ini bukan bekas replika (`<galat>`), jadi panel tidak
boleh menjadikannya master atau membukanya untuk ditulis; tidak ada yang diubah. Bila ini hanya
gangguan sesaat, ulangi langkah ini dari panel. Bila server ini memang akan menjadi master dan tidak
menerima replikasi dari master lain yang masih dipakai aplikasi, jalankan di server ini: sudo
dbpanel agent set-role master, lalu ulangi langkah ini dari panel" Artinya: agent tidak bisa membaca
buktinya, jadi menolak. Bila agent tidak punya galat untuk disebut, yang tertulis di dalam kurung:
"sebab tidak diketahui".

</details>

###### Replikasi masih dikonfigurasi di server ini

**Yang harus dilakukan**

1. Bila server ini memang akan menjadi master dan master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL di server ini: `STOP REPLICA; RESET REPLICA ALL;`
2. Lalu jalankan di server ini `sudo dbpanel agent set-role master`, lalu ulangi langkah itu dari panel.
3. Syarat langkah 1 berlaku juga di sini. Bila server ini masih tercatat di
   panel sebagai replika, jalan lain dari panel: **Lepas replika**, lalu
   jalankan perintah root dari teks itu.

**Artinya.** Pengaturan replikasi masih ada di server ini, jadi agent tidak menjadikannya master atau membukanya untuk ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "replikasi masih dikonfigurasi di server ini, jadi panel tidak boleh menjadikannya master
atau membukanya untuk ditulis; tidak ada yang diubah. Bila server ini memang akan menjadi master dan
master lamanya tidak lagi dipakai aplikasi: hentikan dan hapus replikasinya sebagai root MySQL (STOP
REPLICA; RESET REPLICA ALL;), lalu jalankan di server ini sudo dbpanel agent set-role master, lalu
ulangi langkah ini dari panel" Bila server itu masih tercatat di panel sebagai replika, panel
menambah: "Atau dari panel: Lepas replika, lalu jalankan
perintah root di atas." Artinya: pengaturan replikasi masih ada di server ini.

</details>

###### Catatan bekas replika tidak bisa ditulis di server ini

**Yang harus dilakukan:** Perbaiki sebab yang disebut (lihat log agent), lalu ulangi langkah itu dari panel.

**Artinya.** Agent tidak bisa menulis catatan bahwa server ini bekas replika, jadi perintah dari panel yang melepas peran replika atau menghapus pengaturan replikasi ditolak. Replikasi dan peran server tetap seperti sebelumnya.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "catatan bekas replika tidak bisa ditulis di server ini (`<galat>`), jadi perintah ini
ditolak dan tidak ada yang diubah: replikasi dan peran server ini tetap seperti sebelumnya. Perbaiki
sebabnya (lihat log agent), lalu ulangi langkah ini dari panel" Artinya: agent tidak bisa menulis
catatan bahwa server ini bekas replika, jadi perintah dari panel yang melepas peran replika atau
menghapus pengaturan replikasi ditolak.

</details>

###### MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin

**Yang harus dilakukan**

1. Kerjakan jalan keluar di akhir teks itu. Untuk bekas replika dan bekas master yang kuncinya diklaim kandidat: periksa dulu seperti di teks itu (untuk bekas master: [Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis); bila server kandidat bisa ditulis, jangan jadikan server ini master), lalu jalankan di server ini `sudo dbpanel agent set-role master` dan ulangi langkah itu dari panel.
2. Bila yang tertulis "agent tidak bisa memastikan server ini bukan bekas replika" dan itu hanya gangguan sesaat: ulangi langkah itu dari panel. Bila server ini memang akan menjadi master: jalankan di server ini `sudo dbpanel agent set-role master`, lalu ulangi langkah itu dari panel.

**Artinya.** Konfigurasi master sudah ditulis, tetapi sesudah itu agent menemukan bukti bekas replika (atau tidak bisa membacanya), jadi peran master tidak dipin. Teks menyebut juga keadaan MySQL saat itu (bisa ditulis atau baca-saja).

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "MySQL sudah dikonfigurasi sebagai master, tetapi peran tidak dipin karena `<sebab>`;
MySQL di server ini `<keadaan MySQL>`. `<jalan keluar>`" Artinya: konfigurasi master sudah ditulis,
tetapi sesudah itu agent menemukan bukti bekas replika (atau tidak bisa membacanya), jadi peran
master tidak dipin. Sebab dan jalan keluar menurut buktinya. Bekas replika: "server ini ternyata
bekas replika (`<sebab>`)" lalu "Bila server ini memang akan menjadi master, jalankan di server ini:
sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel". Bekas master yang kuncinya
diklaim kandidat: "server ini bekas master yang kunci promotenya diklaim kandidat dengan server_uuid
`<server_uuid kandidat>` lalu dilepas root, jadi kandidat itu mungkin sudah menjadi master" lalu
"Jangan jadikan server ini master bila server dengan server_uuid `<server_uuid kandidat>` bisa
ditulis. Bila server ini memang akan menjadi master lagi, jalankan di server ini: sudo dbpanel agent
set-role master, lalu ulangi langkah ini dari panel"; bila server ini juga tercatat sebagai replika,
"Jangan jadikan server ini master bila server dengan server_uuid `<server_uuid kandidat>` atau
`<alamat sumber>` bisa ditulis. Bila server ini memang akan menjadi master lagi, jalankan di server
ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel". Bekas master yang digantikan server lain: "server ini ternyata bekas master; sesudah itu server `<alamat master baru>` menjadi master, dan keduanya mungkin masing-masing memuat data yang tidak ada di yang lain", atau, bila catatannya tidak menyebut yang mana, "agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber `<alamat sumber>`) tidak menyebutnya"; keduanya lalu "Jangan membuang data server ini, dan jangan memakainya untuk aplikasi, sebelum data kedua server diperiksa. Bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent set-role master, lalu ulangi langkah ini dari panel". Bukti tidak terbaca: "agent tidak bisa
memastikan server ini bukan bekas replika (`<galat>`)" lalu "Bila ini hanya gangguan sesaat, ulangi
langkah ini dari panel. Bila server ini memang akan menjadi master, jalankan di server ini: sudo
dbpanel agent set-role master, lalu ulangi langkah ini dari panel". Keadaan MySQL saat itu salah
satu dari: "bisa ditulis sekarang (read_only=`<read_only>`, super_read_only=`<super_read_only>`)";
"baca-saja sekarang, tetapi akan bisa ditulis sesudah MySQL dinyalakan ulang (`<sumber nilai>`)";
"baca-saja, juga sesudah MySQL dinyalakan ulang"; "tidak bisa dipastikan (`<galat>`)". Sumber nilai
pada bentuk kedua: bila nilai tersimpan dipakai, "nilai tersimpan read_only=`<read_only tersimpan>`,
super_read_only=`<super_read_only tersimpan>`; konfigurasi MySQL read_only=`<read_only
konfigurasi>`, super_read_only=`<super_read_only konfigurasi>`"; bila tidak, "persisted_globals_load
OFF; konfigurasi MySQL read_only=`<read_only konfigurasi>`, super_read_only=`<super_read_only
konfigurasi>`". Nilai yang tidak diatur tertulis `tidak ada`.

</details>

###### Pin sumber gagal ditulis, replikasi tidak dikonfigurasi

**Yang harus dilakukan:** Perbaiki sebab yang disebut, lalu ulangi langkah itu dari panel.

**Artinya.** Pin sumber gagal ditulis sebelum replikasi diatur, jadi tidak ada replikasi yang diatur.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "pin sumber gagal ditulis, replikasi tidak dikonfigurasi`<tambahan>`: `<galat>`" Tambahan
itu kosong, atau "; server ini sudah dikunci baca-saja penuh oleh agent sebelum itu". Artinya: pin
sumber gagal ditulis sebelum replikasi diatur, jadi tidak ada replikasi yang diatur. Perbaiki sebab
yang disebut, lalu ulangi langkah itu dari panel.

</details>

###### Perintah ditolak: tidak bisa dipastikan baca-saja sebelum data dimuat

**Yang harus dilakukan**

1. Kerjakan jalan keluar di akhir teks itu, lalu ulangi langkah itu dari panel.
2. Bila sebabnya "penguncian gagal" dan ini berulang: kunci server ini sebagai root MySQL di server ini: `SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;`
3. Bila sebabnya "persisted_globals_load OFF": hapus `persisted_globals_load=OFF` dari konfigurasi MySQL di server ini, restart MySQL, lalu ulangi langkah itu.
4. Bila sebabnya "pekerjaan atau perintah lain sedang membuka kunci baca-saja": tunggu sampai pekerjaan atau perintah itu selesai, lalu ulangi.

**Artinya.** Tidak ada data yang dimuat. Sebelum agent memuat data dari server lain atau memulai replikasi (di server dengan peran apa pun kecuali master), dan sebelum ia mengubah cara MySQL menyala di server yang berperan replika, dikarantina atau bekas replika (juga di master atau server lain yang memegang catatan kandidat, daftar tanda kunci atau berkas kunci promote), ia memastikan MySQL baca-saja penuh sekarang dan sesudah dinyalakan ulang. Agent mengunci sendiri bila perlu; ia menolak hanya bila tidak bisa memastikannya. Panel tidak punya tombol untuk menyalakan ulang MySQL kapan saja: ia menyalakan ulang hanya di Siapkan master (persetujuan **Restart MySQL di master sekarang**) dan, tanpa persetujuan terpisah, di Buat replika, Resync ulang dan Bangun ulang sebagai replika, tepat sesudah konfigurasi diterapkan. Bila datanya disalin dengan CLONE, MySQL di replika itu juga menyala ulang di akhir penyalinan.

<details>
<summary>Teks lengkap di layar</summary>

**Aturan muat dan aturan nyala ulang.** Sebelum agent memuat data dari server lain ke sebuah server
(`mysql.dumpFrom`, `mysql.cloneFrom`), memulai atau mengatur replikasi di sana
(`mysql.configureReplication`, `mysql.startReplica`, `mysql.startUntil`), atau sebelum server yang
berperan replika, dikarantina, atau bekas replika mengubah cara MySQL menyala (`mysql.resetReplica`,
`mysql.releaseRole`, `mysql.restart`), agent memastikan MySQL baca-saja penuh sekarang dan sesudah
dinyalakan ulang. Agent mengunci sendiri bila perlu; ia menolak hanya bila tidak bisa memastikannya.
Panel tidak punya tombol untuk menyalakan ulang MySQL kapan saja; `mysql.restart` hanya dikirim
panel tepat sesudah konfigurasi diterapkan, oleh Siapkan master (persetujuan **Restart MySQL di
master sekarang**) dan, tanpa persetujuan terpisah, oleh Buat replika, Resync ulang dan
Bangun ulang sebagai replika.

Muat atau replikasi ditolak. Tertulis: "perintah `<nama perintah>` ditolak: server ini tidak bisa
dipastikan baca-saja sebelum data dari server lain dimuat atau direplikasi ke sini (`<sebab>`). Data
tidak dimuat. `<keadaan>` `<kalimat peran dan jalan keluar>`" Artinya: tidak ada data yang dimuat.
Sebab di dalam kurung salah satu dari: "penguncian gagal: `<galat>`"; "persisted_globals_load OFF
dan konfigurasi MySQL tidak menyalakan read_only, jadi server ini akan bisa ditulis sesudah MySQL
dinyalakan ulang"; "persisted_globals_load OFF dan konfigurasi MySQL menyalakan read_only tetapi
tidak super_read_only, jadi akun MySQL dengan hak SUPER bisa menulis di server ini sesudah MySQL
dinyalakan ulang"; "keadaan baca-saja tidak bisa dibaca: `<galat>`"; "pekerjaan atau perintah lain
sedang membuka kunci baca-saja server ini". Keadaan, dibaca ulang agent: salah satu dari "MySQL di
server ini kini baca-saja (read_only=`<read_only>`, super_read_only=`<super_read_only>`), tetapi
akan bisa ditulis sesudah dinyalakan ulang."; "MySQL di server ini kini baca-saja
(read_only=`<read_only>`, super_read_only=`<super_read_only>`)."; "MySQL di server ini tetap bisa
ditulis (read_only=`<read_only>`, super_read_only=`<super_read_only>`)."; "Keadaan baca-saja MySQL
di server ini tidak bisa dibaca (`<galat>`).". Bila keadaannya baca-saja, menyusul satu kalimat
peran. Replika atau server karantina: "Baca-saja adalah keadaan yang benar untuk peran server ini.".
Server tanpa peran: "Bila server ini memang melayani aplikasi dan bukan tujuan muat, buka lagi dari
panel.". Server tanpa peran yang bekas replika: "Baca-saja adalah keadaan yang benar untuk bekas
replika; bila server ini memang akan menjadi master, jalankan di server ini: sudo dbpanel agent
set-role master." Jalan keluar menurut sebabnya. Penguncian gagal: "Ulangi langkah ini dari panel.
Bila ini berulang, kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON;
SET PERSIST super_read_only = ON;". Tidak menyala baca-saja, di server tanpa peran: "Jalankan Buat
replika ke server ini dari panel (langkah itu menulis konfigurasi replika), atau hapus
persisted_globals_load=OFF dari konfigurasi MySQL lalu restart MySQL; lalu ulangi langkah ini"; di
replika atau server karantina: "Hapus persisted_globals_load=OFF dari konfigurasi MySQL lalu restart
MySQL, lalu ulangi langkah ini". Hanya `read_only` yang diatur di konfigurasi: "Tambahkan
super_read_only=ON ke konfigurasi MySQL atau hapus persisted_globals_load=OFF dari konfigurasi
MySQL, lalu restart MySQL dan ulangi langkah ini". Tidak terbaca: "Perbaiki berkas atau sebab yang
disebut, lalu ulangi langkah ini". Pekerjaan atau perintah lain sedang membuka kunci: "Tunggu sampai
pekerjaan atau perintah itu selesai, lalu ulangi langkah ini".

</details>

###### Server ini dikunci baca-saja penuh sebelum perintah (peringatan)

**Yang harus dilakukan:** Perintahnya berhasil; peringatan ini sendiri tidak perlu diperbaiki. Bila alasan di ujungnya "karena server ini memegang catatan bahwa kandidat promote mungkin sudah membuka tulis": lihat [Catatan kandidat promote yang tertinggal](#catatan-kandidat-promote-yang-tertinggal). Bila alasannya "karena daftar tanda kunci promote di direktori agent tidak bisa dibaca": lihat [Daftar tanda kunci promote tidak bisa dibaca](#daftar-tanda-kunci-promote-tidak-bisa-dibaca).

**Artinya.** Sebelum menjalankan perintah itu, agent mengunci server baca-saja penuh, juga bagi akun MySQL dengan hak SUPER. Alasannya tertulis di ujung peringatan.

<details>
<summary>Teks lengkap di layar</summary>

Peringatan pada jawaban yang berhasil. Bila agent harus mengunci server lebih dulu, jawaban
perintahnya membawa peringatan: "server ini dikunci baca-saja penuh sebelum `<nama perintah>`
(sebelumnya read_only=`<read_only sebelumnya>`, super_read_only=`<super_read_only sebelumnya><tambahan>`). Akun MySQL dengan hak SUPER tidak lagi bisa menulis di server ini,
`<alasan>`" dengan tambahan "; juga sesudah MySQL dinyalakan ulang" bila nilai yang tersimpan ikut
diubah. Bila hanya nilai tersimpan yang diubah (kedua bendera sudah ON): "nilai baca-saja yang
tersimpan di server ini dikunci ON sebelum `<nama perintah>`, jadi server ini juga baca-saja sesudah
MySQL dinyalakan ulang". Alasan di ujung peringatan pertama: di replika "seperti seharusnya di
replika"; selain itu salah satu dari "karena server ini memegang catatan bahwa kandidat promote
mungkin sudah membuka tulis"; "karena tanda kunci kandidat promote di server ini belum dipastikan
sudah diganti"; "karena daftar tanda kunci promote di direktori agent tidak bisa dibaca"; "karena
server ini sedang dikunci untuk promote"; "karena server ini memegang tanda kunci kandidat promote
tanpa berkas kunci"; "karena tanda kunci promote server ini tidak bisa dibaca". Artinya: perintahnya
berhasil, dan sebelum itu agent mengunci server baca-saja penuh, juga bagi akun dengan hak SUPER.

</details>

###### Perintah ditolak: tidak bisa dipastikan tetap baca-saja sesudah dinyalakan ulang

**Yang harus dilakukan:** Kerjakan jalan keluar yang tertulis di teks itu, lalu ulangi langkah itu dari panel.

**Artinya.** MySQL tidak dinyalakan ulang, replikasi tidak dihapus atau peran replika tidak dilepas (teks menyebut yang mana). Keadaan baca-saja server ini tertulis di teks itu.

<details>
<summary>Teks lengkap di layar</summary>

Nyalakan ulang, lepas peran, atau reset replikasi ditolak. Tertulis: "perintah `<nama perintah>`
ditolak: server ini `<peran server>`, dan agent tidak bisa memastikan MySQL di server ini tetap
baca-saja sesudah dinyalakan ulang (`<sebab>`). `<yang tidak dijalankan>` `<keadaan>`
`<kalimat peran dan jalan keluar>`" Peran server itu salah satu dari "berperan replika";
"dikarantina"; "bekas replika"; "mungkin bekas replika (buktinya tidak bisa dibaca)"; "master yang
memegang catatan bahwa kandidat promote mungkin sudah membuka tulis"; "bekas master yang memegang
catatan bahwa kandidat promote mungkin sudah membuka tulis"; "master yang daftar tanda kunci
promote-nya di direktori agent tidak bisa dibaca"; "bekas master yang daftar tanda kunci promote-nya
di direktori agent tidak bisa dibaca"; "master yang sedang dikunci untuk promote"; "master yang
memegang tanda kunci kandidat promote tanpa berkas kunci"; "master yang tanda kunci kandidat
promote-nya belum dipastikan sudah diganti"; "bekas master yang tanda kunci kandidat promote-nya
belum dipastikan sudah diganti". Yang tidak dijalankan: "MySQL tidak dinyalakan ulang."; "Pengaturan
replikasi tidak dihapus."; "Peran replika tidak dilepas.". Sebab, keadaan, dan jalan keluarnya sama
dengan penolakan muat di atas. Di server tanpa peran yang bekas replika kalimat perannya: "Baca-saja
adalah keadaan yang benar untuk bekas replika; bila server ini memang akan menjadi master, jalankan
di server ini: sudo dbpanel agent set-role master." Artinya: MySQL tidak dinyalakan ulang dan tidak
ada yang diubah; kerjakan jalan keluar yang tertulis, lalu ulangi langkah itu dari panel.

</details>

###### MySQL di server ini menyala bisa ditulis walau nilai baca-saja sudah disimpan

**Yang harus dilakukan**

1. Hapus pengaturan MySQL yang menimpanya (misalnya `read_only=OFF` di baris perintah mysqld atau di berkas konfigurasi yang dibaca sesudahnya), supaya server ini menyala baca-saja.
2. Bila teksnya memuat "Penguncian ulang gagal": kunci server ini lebih dulu sebagai root MySQL di server ini: `SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;` lalu hapus pengaturan itu.

**Artinya.** Nilai baca-saja sudah disimpan, tetapi ada pengaturan MySQL yang menimpanya sesudah MySQL dinyalakan ulang.

<details>
<summary>Teks lengkap di layar</summary>

MySQL menyala bisa ditulis sesudah dinyalakan ulang. Tertulis: "MySQL di server ini menyala bisa
ditulis (read_only=`<read_only>`, super_read_only=`<super_read_only>`) walau nilai baca-saja sudah
disimpan, jadi ada pengaturan MySQL yang menimpanya (misalnya read_only=OFF di baris perintah mysqld
atau di berkas konfigurasi yang dibaca sesudahnya)." lalu salah satu dari: "Penguncian ulang gagal:
`<galat>`. Kunci server ini sebagai root MySQL di server ini: SET PERSIST read_only = ON; SET
PERSIST super_read_only = ON; lalu hapus pengaturan itu." atau "Agent menguncinya lagi `<milidetik>`
ms sesudah MySQL siap. Hapus pengaturan itu agar server ini menyala baca-saja." Artinya: ada
pengaturan MySQL yang menimpa nilai baca-saja yang tersimpan. Hapus pengaturan itu. Bila penguncian
ulang gagal, kunci server itu dulu dengan SQL yang tertulis.

</details>

###### MySQL sudah dinyalakan ulang, tetapi keadaan baca-sajanya tidak bisa dibaca

**Yang harus dilakukan:** Kunci server ini sebagai root MySQL di server ini: `SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;`

**Artinya.** MySQL sudah menyala, tetapi agent tidak bisa membaca apakah server ini baca-saja, jadi tidak bisa memastikannya.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "MySQL sudah dinyalakan ulang, tetapi keadaan baca-saja-nya tidak bisa dibaca (`<galat>`),
jadi agent tidak bisa memastikan server ini baca-saja. Kunci server ini sebagai root MySQL di server
ini: SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;" Artinya: MySQL sudah menyala,
tetapi agent tidak bisa membaca apakah server itu baca-saja. Kunci server itu dengan SQL yang
tertulis, sebagai root MySQL di server itu.

</details>

##### Saat promote terencana ditolak atau dibatalkan

Promote, terencana maupun darurat, memeriksa dulu apakah ada backup yang memegang kunci backup MySQL
di replika yang akan menjadi master (`LOCK INSTANCE FOR BACKUP`, misalnya XtraBackup). Bila ada,
atau pada promote terencana pemeriksaannya gagal, promote dibatalkan sebelum master dikunci (pada
promote darurat, pemeriksaan yang gagal hanya memberi peringatan di log pekerjaan dan promote
dilanjutkan); tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan
promote lagi. Bila backup baru mulai sesudah pemeriksaan itu, agent replika menolak sebelum tulis
dibuka. Hanya bila backup mulai sesudah master lama diklaim, master itu tetap baca-saja: tunggu
backup selesai lalu tekan **Ulangi dari tahap ini**, atau, sesudah memastikan replika itu tidak
menjadi master, root menjalankan `sudo dbpanel agent unlock-master` di master lama. MySQL replika
yang tidak mencatat kunci itu (performance_schema mati, atau instrumen wait/lock/metadata/sql/mdl
atau consumer global_instrumentation di dalamnya mati) tidak bisa diperiksa: promote tetap
dilanjutkan dengan peringatan di log pekerjaan, jadi pastikan sendiri tidak ada backup yang berjalan
di replika itu. Bila ternyata ada, agent replika tidak bisa menolaknya sebelum waktunya: promote
gagal di `STOP REPLICA`, pada promote terencana sesudah master lama diklaim, sehingga master lama
tetap baca-saja. Jalan keluarnya: tunggu backup itu selesai lalu tuntaskan promote dari halaman
pekerjaannya (**Ulangi dari tahap ini**, atau **Teruskan promote** bila itu yang tersedia), atau,
sesudah memastikan replika itu tidak menjadi master, root menjalankan `sudo dbpanel agent
unlock-master` di master lama; bila replika itu memuat transaksi sendiri, transaksi itu tidak ikut
ke master lama. Pada promote darurat, jalankan promote lagi sesudah backup selesai.

<details>
<summary>Teks lengkap di layar</summary>

Teks yang bisa muncul (yang pertama sampai ketiga dari panel, sisanya dari agent replika): "Ada
backup yang memegang kunci backup MySQL di `<server>`, replika yang akan menjadi master (sambungan
id `<id>`, `<akun>`). Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh
replikasi. Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan promote
lagi." "Pemeriksaan kunci backup MySQL di `<server>`, replika yang akan menjadi master, gagal:
`<sebab>`. Promote dibatalkan; pemeriksaan ini tidak mengunci master dan tidak menyentuh replikasi.
Perbaiki sebabnya, lalu jalankan promote lagi." "Agent di `<server>` versi lama dan tidak melaporkan
kunci backup, jadi kunci backup MySQL di server itu tidak diperiksa sebelum promote. Pastikan tidak
ada backup yang berjalan di sana. Agar diperiksa otomatis, klik Pasang ulang agent di halaman server
itu dan jalankan perintahnya." "kunci backup MySQL di server ini dipegang sambungan id `<id>`
(`<akun>`), jadi replikasi tidak bisa dihentikan dan server ini belum bisa dijadikan master. Promote
ditolak sebelum tulis dibuka. Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu
ulangi promote" "kunci backup MySQL di server ini tidak bisa diperiksa (`<sebab>`); promote ditolak
sebelum tulis dibuka. Perbaiki sebabnya, lalu ulangi promote" "STOP REPLICA ditolak karena kunci
backup MySQL dipegang di server ini: sambungan id `<id>` (`<akun>`). Tulis di server ini belum
dibuka, tetapi master lama sudah diklaim dan tetap baca-saja. Tunggu backup itu selesai, atau minta
pemiliknya menghentikannya, lalu tekan "Ulangi dari tahap ini"; atau, sesudah memastikan server ini
tidak menjadi master, jalankan sudo dbpanel agent unlock-master di master lama" "STOP REPLICA
ditolak karena kunci backup MySQL dipegang di server ini: sambungan id `<id>` (`<akun>`); tulis
belum dibuka. Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu jalankan
promote lagi" Dari agent, bila replika itu sudah memuat transaksi sendiri: "STOP REPLICA ditolak
karena kunci backup MySQL dipegang di server ini: sambungan id `<id>` (`<akun>`); promote belum
dituntaskan dan master lama tetap terkunci. Server ini memuat transaksi yang tidak ada di master
lama. Tunggu backup itu selesai, atau minta pemiliknya menghentikannya, lalu tuntaskan promote dari
halaman pekerjaan promote itu di panel dengan tombol yang tersedia di sana ("Teruskan promote" atau
"Ulangi dari tahap ini"). Membuka master lama, juga dengan sudo dbpanel agent unlock-master,
meninggalkan transaksi yang hanya ada di server ini." Peringatan di log pekerjaan bila server tidak
mencatat kunci itu (atau, pada promote darurat, pemeriksaannya gagal), dari panel: "Kunci backup
MySQL di `<server>`, replika yang akan menjadi master, tidak bisa diperiksa: `<sebab>`. Promote
tetap dilanjutkan. Pastikan tidak ada backup yang berjalan di sana." dan dari agent replika: "kunci
backup MySQL di server ini tidak diperiksa: `<sebab>`. Promote tetap dilanjutkan; pastikan tidak ada
backup yang berjalan di sini". Sebabnya: performance_schema mati, atau instrumen
wait/lock/metadata/sql/mdl atau consumer global_instrumentation di dalamnya mati.

</details>

**Promote terencana ditolak sebelum master dikunci.** Pada penolakan di bawah master tetap bisa
ditulis dan tidak ada yang dikunci; tekan **Promote** lagi sesudah penyebabnya diperbaiki.

###### Kunci sewa promote tidak bisa diambil di MySQL server ini

**Yang harus dilakukan:** Perbaiki penyebab yang disebut di teks itu, lalu tekan **Promote** lagi.

**Artinya.** Master tetap bisa ditulis, tidak ada yang dikunci, dan promote dibatalkan.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "kunci sewa promote tidak bisa diambil di MySQL server ini (`<sebab>`); master ini tidak
dikunci dan tetap bisa ditulis, promote dibatalkan. Tekan Promote lagi"

</details>

###### Promote ditolak: tanda klaim promote dipegang sambungan id …, padahal belum ada promote

Dikenali dari "padahal belum ada promote yang berjalan". Master tetap bisa ditulis dan promote dibatalkan.

**Yang harus dilakukan**

1. Putuskan sambungan yang disebut: `KILL <id>;` sebagai root MySQL di server master. Lalu tekan **Promote** lagi.
2. Bila sambungan itu terus muncul lagi: blokir host sambungan itu di firewall
   server master. Itu bisa dikerjakan selagi master tidak terkunci.

**Artinya.** Sebuah sambungan memegang tanda klaim di MySQL master padahal tidak ada promote yang berjalan. Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet. Master tetap bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Semua penolakan berikut diawali "master ini tidak dikunci dan tetap bisa ditulis; promote
dibatalkan:". Sambungan memegang tanda klaim padahal tidak ada promote: "tanda klaim promote di
MySQL server ini dipegang sambungan id `<id>` (`<akun>`), padahal belum ada promote yang berjalan.
Biasanya itu bukan sambungan dbpanel; bisa juga agent kandidat dari promote lama yang macet.
Putuskan sambungan itu (KILL `<id>`; sebagai root MySQL di server ini), lalu tekan Promote lagi.
Bila sambungan itu terus muncul lagi, lihat README "Memperbaiki baris merah"". Putuskan sambungan
yang disebut (`KILL <id>;` sebagai root MySQL di master itu), lalu tekan **Promote** lagi. Bila
sambungan itu terus muncul lagi, blokir host sambungan itu di firewall
server master; itu bisa dikerjakan selagi master tidak terkunci.

</details>

###### persisted_globals_load di MySQL server ini OFF

**Yang harus dilakukan:** Hapus `persisted_globals_load=OFF` dari konfigurasi MySQL di server master, restart MySQL (bukan sewaktu cadangan berjalan di server master), lalu tekan **Promote** lagi.

**Artinya.** Dengan pengaturan itu kunci baca-saja tidak bertahan bila MySQL menyala ulang. Master tetap bisa ditulis dan promote dibatalkan.

<details>
<summary>Teks lengkap di layar</summary>

Pengaturan MySQL tidak menyimpan kunci: "persisted_globals_load di MySQL server ini OFF, jadi kunci
baca-saja tidak bertahan bila MySQL menyala ulang. Nyalakan lagi (hapus persisted_globals_load=OFF
dari konfigurasi MySQL lalu restart MySQL), lalu tekan Promote lagi". Hapus
`persisted_globals_load=OFF` dari konfigurasi MySQL di master itu, restart MySQL (bukan sewaktu
cadangan berjalan di sana), lalu tekan **Promote** lagi.

</details>

###### Tanda kunci promote di MySQL server ini tidak bisa ditulis

**Yang harus dilakukan**

1. Bila teks menyebut kunci backup: tunggu sampai sambungan yang memegangnya selesai (biasanya cadangan), atau putuskan dengan `KILL <id>;` sebagai root MySQL di server master. Cadangan yang diputus tidak sah.
2. Bila tidak: perbaiki sebab yang disebut. Lalu tekan **Promote** lagi.

**Artinya.** Agent tidak bisa menulis tanda kunci promote di MySQL master, jadi master tidak dikunci dan tetap bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Tanda kunci promote tidak bisa ditulis: "tanda kunci promote di MySQL server ini tidak bisa ditulis
(`<sebab>`)`<tambahan>`. Perbaiki sebabnya, lalu tekan Promote lagi". Tambahannya kosong, atau ";
kunci backup dipegang sambungan id `<id>` (`<akun>`)"; sebabnya lalu "kunci backup MySQL sedang
dipegang". Bila ada kunci backup, tunggu sampai sambungan yang memegangnya selesai (biasanya
cadangan), atau putuskan dengan `KILL <id>;` sebagai root MySQL di master itu; cadangan yang diputus
tidak sah. Lalu tekan **Promote** lagi.

</details>

###### Replika menjawab di port MySQL tetapi menolak dibaca

**Yang harus dilakukan**

1. Bila replika itu masih dipakai: perbaiki login `dbpanel_cek` ke sana
   (sandi, atau sertifikat TLS yang berlaku untuk alamatnya), lalu tekan
   **Promote** lagi.
2. Bila replika itu tidak lagi dipakai dan teksnya bukan "masih tersambung ke master ini": jalankan di server master `sudo dbpanel agent forget-replica <host replika>` (host persis seperti yang tertulis di teks), lalu tekan **Promote** lagi.
3. Bila teksnya "masih tersambung ke master ini dan membaca binary log-nya"
   dan replika itu tidak lagi dipakai: `forget-replica` saja tidak menolong.
   Hentikan dulu replikasinya (**Lepas replika** di panel, atau
   `STOP REPLICA; RESET REPLICA ALL;` sebagai root MySQL di replika itu), lalu
   jalankan `forget-replica` di server master, lalu tekan **Promote** lagi.
   Bila replika itu baru dilepas dari panel, tunggu satu menit.

**Artinya.** Agent master tidak bisa memastikan replika itu tidak dibuka saat promote, jadi master tidak dikunci dan promote dibatalkan. Hanya replika yang tidak menjawab sama sekali yang dilewati.

<details>
<summary>Teks lengkap di layar</summary>

Replika yang menjawab tetapi menolak dibaca: "replika `<host replika>` menjawab di port MySQL tetapi
menolak dibaca (`<sebab>`), jadi agent tidak bisa memastikan replika itu tidak dibuka saat promote;
master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. Bila server itu masih dipakai
dan Anda tahu mengapa login dbpanel_cek ke sana ditolak (sandi atau TLS), perbaiki, lalu tekan
Promote lagi. Bila server itu tidak lagi dipakai: jalankan di server ini sudo dbpanel agent
forget-replica `<host replika>`, lalu tekan Promote lagi". Bila replika itu masih tersambung ke
master ini: "replika `<host replika>` masih tersambung ke master ini dan membaca binary log-nya,
tetapi menolak dibaca agent (`<sebab>`), jadi agent tidak bisa memastikan replika itu tidak dibuka
saat promote; master ini tidak dikunci dan tetap bisa ditulis, promote dibatalkan. forget-replica
tidak menolong selama replika itu tersambung, karena agent mencatatnya lagi. Bila server itu masih
dipakai: perbaiki login dbpanel_cek ke sana (sandi, atau sertifikat TLS yang berlaku untuk
alamatnya), lalu tekan Promote lagi. Bila tidak lagi dipakai: hentikan dulu replikasinya (Lepas
replika di panel, atau sebagai root MySQL di server itu: STOP REPLICA; RESET REPLICA ALL;), lalu
jalankan di server ini sudo dbpanel agent forget-replica `<host replika>`, lalu tekan Promote lagi.
Bila replika itu baru dilepas dari panel, tunggu satu menit lalu tekan Promote lagi.". Agent menaruh
host replika persis seperti tersimpan di daftarnya, jadi perintah
`sudo dbpanel agent forget-replica <host>` bisa diketik apa adanya; perintah itu hanya bila server
itu tidak lagi dipakai.

</details>

###### Tanda kunci promote untuk kandidat tidak bisa dipasang

**Yang harus dilakukan**

1. Bila daftar tanda kunci promote tidak bisa ditulis: perbaiki direktori agent (ruang disk, pemilik root, izin tulis), lalu ulangi langkah itu. Bila daftar itu sendiri rusak: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).
2. Bila daftar sudah penuh (100): jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)). Ia mencetak setiap server di daftar itu, lalu bertanya. Periksa semuanya dulu; ketik `ya` hanya bila tidak satu pun bisa ditulis. Sesudah `ya` ia mengosongkan daftar, lalu ulangi langkah itu. Jawaban lain tidak mengubah apa pun: master tetap bisa ditulis dan daftar tidak dikosongkan.
3. Bila teksnya menyebut server_uuid kandidat "bukan 32 angka heksadesimal": `unlock-master` dan perbaikan direktori agent tidak menolong. Promote ke replika lain, atau minta administrator MySQL memeriksa server_uuid di server kandidat (`SELECT @@GLOBAL.server_uuid;`).

**Artinya.** Agent tidak bisa mencatat kandidat di daftar tanda kunci promote, jadi master tidak dikunci dan tetap bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Mengunci master untuk promote ditolak karena tanda kunci kandidat tidak bisa dicatat: "tanda kunci
promote untuk kandidat `<host:port>` tidak bisa dipasang di MySQL server ini (daftar tanda kunci
promote tidak bisa ditulis: `<galat>`. Perbaiki direktori agent: ruang disk, pemilik root, izin
tulis, lalu ulangi langkah ini; bila daftar itu sendiri rusak, jalankan di server ini sudo dbpanel
agent unlock-master, yang menyebut server mana yang harus diperiksa dan bertanya dulu); master tidak
dikunci". Atau: "tanda kunci promote untuk kandidat `<host:port>` tidak bisa dipasang di MySQL
server ini (daftar tanda kunci promote sudah penuh (100); jalankan di server ini sudo dbpanel agent
unlock-master, yang menyebut server mana yang harus diperiksa lalu bertanya dulu, dan hanya sesudah
ya mengosongkan daftar itu (jawaban lain tidak mengubah apa pun); sesudah itu ulangi langkah ini);
master tidak dikunci". Atau: "tanda kunci promote untuk kandidat `<host:port>` tidak bisa dipasang
di MySQL server ini (server_uuid kandidat itu ("`<server_uuid>`" tanpa tanda hubung) bukan 32 angka
heksadesimal huruf kecil, jadi kandidat itu tidak bisa dicatat di daftar tanda kunci promote; pilih
replika lain sebagai master baru, atau periksa server_uuid di MySQL server kandidat itu (SELECT
@@GLOBAL.server_uuid;) dan ulangi langkah ini hanya bila bentuknya sudah benar); master tidak
dikunci". Jalan keluar ada di dalam tiap teks; pada yang terakhir, direktori agent dan `sudo dbpanel
agent unlock-master` tidak menolong. Perintah `sudo dbpanel agent unlock-master` bertanya dulu dan
hanya sesudah ya mengosongkan daftar itu.

</details>

###### Promote dibatalkan sebelum tulis dibuka: klaim di master lama tidak selesai

**Yang harus dilakukan**

1. Putuskan sambungan yang disebut (`KILL <id>;` sebagai root MySQL di master lama) hanya bila sambungan itu kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)).
2. Tanpa id sambungan, atau bila master lama tetap terkunci: jalankan di master lama `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Promote dibatalkan sebelum tulis dibuka di kandidat. Kalimat utamanya tidak menyebut siapa yang gagal; sebabnya tertulis di dalam kurung.

<details>
<summary>Teks lengkap di layar</summary>

**Promote terencana dibatalkan di kandidat: klaim di master lama tidak selesai.** Tertulis di log
pekerjaan: "promote ini dibatalkan sebelum tulis dibuka di server ini: klaim di master lama
`<master lama>` tidak selesai dalam `<detik>` detik (`<sebab>`)" Sebabnya salah satu dari: "kunci
promote master itu sudah dibuka atau diganti"; "sambungan ke master lama terputus: `<galat>`";
"kunci sewa di master lama masih dipegang sambungan id `<id>` (bisa agent master lama, bisa
sambungan lain)"; "kunci sewa di master lama tidak terbaca bebas dan pemegangnya tidak terbaca (bisa
agent master lama, bisa sambungan lain)"; "kunci sewa master lama masih dipegang saat diperiksa
terakhir"; "tanda klaim di master lama dipegang sambungan id `<id>`; bila itu sambungan kandidat
lama yang servernya sudah dipastikan mati atau agentnya dihentikan, putuskan sambungan itu (KILL
`<id>`; sebagai root MySQL di master lama), atau jalankan di master lama sudo dbpanel agent
unlock-master"; "tanda klaim di master lama dipegang sambungan lain yang idnya tidak terbaca; bila
itu sambungan kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan, jalankan
di master lama sudo dbpanel agent unlock-master"; "tanda klaim tidak bisa diambil: `<galat>`";
"klaim terlepas atau tanda kunci berubah tepat sebelum tulis dibuka". Artinya: promote dibatalkan
sebelum tulis dibuka di kandidat. Kalimat utamanya tidak menyebut siapa yang gagal. Putuskan
sambungan yang disebut (`KILL <id>;` sebagai root MySQL di master lama) hanya bila sambungan itu
kandidat lama yang servernya sudah dipastikan mati atau agentnya dihentikan. Tanpa id, atau bila
master lama tetap terkunci, jalankan di master lama `sudo dbpanel agent unlock-master`.

</details>

###### Daftar kunci promote yang sudah dipakai mencapai batasnya

**Yang harus dilakukan**

1. Sebelum klaim: jalankan promote terencana ke replika lain dari halaman masternya.
2. Sesudah klaim (master lama sudah diklaim dan tetap terkunci): untuk membatalkan promote, jalankan di master lama `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Server yang menampilkan pesan ini (calon master baru) tidak bisa memakai kunci promote baru karena daftar kunci yang sudah dipakai penuh. Tulis tidak dibuka di server itu.

<details>
<summary>Teks lengkap di layar</summary>

Daftar kunci promote yang sudah dipakai penuh. Sebelum klaim: "daftar kunci promote yang sudah
dipakai server ini (`<berkas>`) sudah mencapai batasnya; promote baru ke server ini ditolak dan
tidak ada yang diubah. Jalankan promote terencana ke replika lain dari halaman masternya" Sesudah
klaim, saat master lama sudah diklaim: "daftar kunci promote yang sudah dipakai server ini
(`<berkas>`) sudah mencapai batasnya; tulis tidak dibuka di server ini. Master lama sudah diklaim
dan tetap terkunci. Untuk membatalkan promote: jalankan di master lama sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu".

</details>

###### Master lama memakai tanda kunci promote versi lama

**Yang harus dilakukan**

1. Perbarui agent di master lama itu: **Pasang ulang agent** di halaman servernya.
2. Bila sesudah itu master lama tetap terkunci: jalankan di master lama `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).
3. Lalu jalankan promote terencana lagi.

**Artinya.** Agent di master lama belum diperbarui ke versi dengan klaim kandidat. Promote ditolak dan tidak ada yang diubah di server kandidat.

<details>
<summary>Teks lengkap di layar</summary>

Agent master lama belum diperbarui. Tertulis: "master lama `<master lama>` memakai tanda kunci
promote versi lama: agent di master itu belum diperbarui ke versi dengan klaim kandidat. Promote
terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master
lama itu (Pasang ulang agent di halaman servernya). Bila sesudah itu master lama tetap terkunci,
jalankan di master lama sudo dbpanel agent unlock-master (perintah itu bertanya dulu). Lalu jalankan
promote terencana lagi"

</details>

###### Master lama sudah melepas kunci sewanya dan tetap terkunci

**Yang harus dilakukan**

1. Bila teksnya "menyala ulang dengan kunci start karantina": **Ulangi dari tahap ini** tidak bisa menuntaskan promote, dan kunci master lama jangan dibuka dengan tangan karena pembatalan ini. Bila master lama itu dikarantina: bangun ulang dari halaman servernya, lalu jalankan promote terencana baru. Bila master itu memang masih master: jalankan di master lama `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).
2. Bila teksnya bukan itu, untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana.
3. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di master lama `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Master lama sudah diklaim dan tetap terkunci; panel tidak bisa membuka kuncinya. Teks yang berbeda-beda di bawah ini (kekurangan transaksi, daftar kunci tidak terbaca, dan seterusnya) berakhir dengan jalan keluar yang sama.

<details>
<summary>Teks lengkap di layar</summary>

Sesudah kunci sewa master lama terbaca bebas, master lama sudah diklaim dan tetap terkunci; panel
tidak bisa membukanya. Bila MySQL master lama menyala ulang dengan kunci start karantina: "MySQL
master lama `<master lama>` menyala ulang dengan kunci start karantina sesudah kunci promote ini
dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini dibatalkan dan
tidak bisa dituntaskan dengan "Ulangi dari tahap ini". Jangan buka kunci master lama itu dengan
tangan karena pembatalan ini. Bila master lama itu dikarantina: bangun ulang dari halaman servernya,
lalu jalankan promote terencana baru. Bila master itu memang masih master: jalankan di master lama
sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan
bertanya dulu" Teks pembacaan terakhir lain, yang semuanya berakhir dengan kalimat jalan keluar yang
sama, yaitu "Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka
kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia
di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote:
jalankan di master lama sudo dbpanel agent unlock-master; perintah itu menyebut
server mana yang harus diperiksa dan bertanya dulu": "server ini belum menerapkan semua transaksi
master lama `<master lama>` (kurang: `<transaksi yang kurang>`); promote dibatalkan dan tidak ada
yang diubah di server ini. Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak
bisa membuka kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan
yang tersedia di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk
membatalkan promote: jalankan di master lama sudo dbpanel agent unlock-master;
perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu"; "tanda kunci promote di
master lama `<master lama>` menyebut kunci yang sudah dipakai server ini untuk promote yang lebih
dulu, yang sudah selesai atau dibatalkan; promote dibatalkan. Master lama sudah melepas kunci
sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka
pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan,
bila kandidat menolak, atau untuk membatalkan promote: jalankan di master
lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan
bertanya dulu"; "daftar kunci promote yang sudah dipakai server ini (`<berkas>`) tidak bisa dibaca
(`<galat>`); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote
dibatalkan. Jangan hapus atau ganti berkas itu dengan salinan lama. Master lama sudah melepas kunci
sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka
pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan,
bila kandidat menolak, atau untuk membatalkan promote: jalankan di master
lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan
bertanya dulu"; "catatan promote server ini tidak bisa dipindahkan ke kunci promote yang baru
(`<galat>`); catatan itu tetap memuat kunci lama, yang sudah dicatat terpakai, dan promote ditolak.
Master lama sudah melepas kunci sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk
menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di
sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di master
lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana
yang harus diperiksa dan bertanya dulu"; "catatan promote server ini berubah selagi dipindahkan ke
kunci promote yang baru (dihapus atau diganti oleh yang lain), dan kunci lamanya sudah dicatat
terpakai; tidak ada yang ditulis ke catatan itu dan promote ditolak. Master lama sudah melepas kunci
sewanya dan tetap terkunci; panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka
pekerjaan promote itu dan pakai tindakan yang tersedia di sana. Bila di sana tidak ada tindakan,
bila kandidat menolak, atau untuk membatalkan promote: jalankan di master
lama sudo dbpanel agent unlock-master; perintah itu menyebut server mana yang harus diperiksa dan
bertanya dulu"; "tanda kunci promote di master lama `<master lama>` menunjuk kunci untuk server ini,
tetapi bukan kunci yang dipakai catatan promote server ini, dan catatan itu tidak dipindahkan ke
kunci ini; promote tidak dilanjutkan. Master lama sudah melepas kunci sewanya dan tetap terkunci;
panel tidak bisa membuka kuncinya. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai
tindakan yang tersedia di sana. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk
membatalkan promote: jalankan di master lama sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu". Teks
yang menyebut kunci start karantina berkata sebaliknya, dan jalan keluarnya tertulis di dalamnya.

Teks penolakan kandidat yang menyebut tanda kunci di master lama menamai tanda itu salah satu dari
"kunci untuk server ini"; "kunci versi lama untuk server ini"; "kunci untuk server lain
(server_uuid"; atau "tidak satu server pun".

</details>

##### Master tetap terkunci

**Master lama tetap terkunci karena kandidat mungkin sudah membuka tulis.** Master itu aman (tidak
bisa ditulis). Agent membukanya sendiri hanya selama ia masih memegang kunci sewa promote; sesudah
kunci itu terlepas (diklaim, sesi sewa terputus, atau agent atau MySQL menyala ulang) panel tidak
bisa membuka kunci itu lagi. Ada dua jalan: menuntaskan promote dengan tindakan yang tersedia di
halaman pekerjaan promote (pekerjaan yang dibatalkan tidak menawarkannya), atau membatalkannya dengan
`sudo dbpanel agent unlock-master` di master lama, yang menyebut server mana yang harus Anda periksa
sendiri dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.

###### Replika tidak menjawab saat master dikunci

**Yang harus dilakukan**

1. Peringatan di panel tidak menyebut server itu. Untuk melihat server mana
   yang menahan kunci, tekan **Buka kunci promote** (bila tombol itu ada):
   penolakannya menyebutnya. Bila tombol itu tidak ada, baca log agent di
   server master (`journalctl -u dbpanel-agent`).
2. Periksa server yang disebut teksnya: pastikan server itu tidak menerima
   tulisan aplikasi (bukan master baru).
3. Bila server itu bukan lagi replika master ini, jalankan di server master
   ini `sudo dbpanel agent forget-replica <host>`.
4. Bila Anda sudah memastikan tidak ada master lain, jalankan di server master
   ini `sudo dbpanel agent unlock-master` ([perintah
   ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Saat master dikunci untuk promote, sebuah replika tercatat tidak
menjawab. Sebelum membuka dirinya sendiri (juga lewat **Buka kunci promote**),
master membacanya sekali lagi dengan login pemeriksaan. Master tetap terkunci
bila server itu bisa ditulis, punya transaksi yang tidak ada di master,
menolak login, memakai sertifikat yang tidak dikenal, atau tidak bisa
diperiksa. Master dibuka bila server itu terbaca baca-saja tanpa transaksinya
sendiri, atau tetap tidak menjawab. Termasuk tidak menjawab: server di alamat
itu yang bukan MySQL atau memutus sambungan sebelum menyapa, dan nama yang
alamatnya tidak ditemukan. Daftar lengkap server yang menahan kunci ada di log
agent master, pada baris "promote lock kept by replicas that did not answer
when it was set".

<details>
<summary>Teks lengkap di layar</summary>

Di log pekerjaan promote saat master dikunci: "Replika yang tidak menjawab
saat master dikunci: `<daftar host:port>`. Bila promote ini batal, master
membacanya sekali lagi sebelum dibuka untuk ditulis."

Di log agent master (baris "promote lock expired but kept") dan di penolakan
**Buka kunci promote**: "master tetap terkunci: server `<host:port>` tidak
menjawab saat kunci dipasang dan sekarang `<keadaan>`. Pastikan server itu
tidak menerima tulisan aplikasi. Bila server itu bukan lagi replika master
ini, jalankan di master ini: sudo dbpanel agent forget-replica `<host>`. Bila
Anda sudah memastikan tidak ada master lain, jalankan: sudo dbpanel agent
unlock-master"

Bila lebih dari satu server menahan kunci, teks itu menyebut yang keadaannya
paling berat dan diteruskan dengan: ". Server lain yang tidak menjawab saat
kunci dipasang dan juga menahan kunci: `<server (keadaan), ...>`. Pastikan
semuanya tidak menerima tulisan aplikasi sebelum menjalankan unlock-master".
Bila daftar itu dipotong, sesudah daftarnya tertulis "(daftar lengkap ada di
log agent)" atau "(`<jumlah>` server yang tidak disebut bisa ditulis; daftar
lengkap ada di log agent)".

Pada alasan kunci dipertahankan lain (log agent) yang menyebut bahwa master
akan membuka kuncinya sendiri, kalimat itu diteruskan dengan: "; itu pun hanya
bila tidak ada server yang tidak menjawab saat kunci dipasang yang masih
menahan kunci".

`<keadaan>` salah satu dari: "bisa ditulis"; "punya transaksi sendiri"; "menolak login pemeriksaan";
"memakai sertifikat yang tidak dikenal"; atau "tidak bisa diperiksa
(`<sebab>`)". Sebabnya antara lain
"waktu pemeriksaan habis sebelum server itu selesai dibaca", atau galat yang dijawab server itu.

</details>

###### Master ini tidak lagi memegang kunci sewa promote

**Yang harus dilakukan**

1. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas waktu kunci lewat.
2. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Kunci sewa promote sudah terlepas, jadi kandidat mungkin sudah membuka tulis. Master tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka dirinya sendiri.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis di log agent, status, dan halaman server: "master ini tidak lagi memegang kunci sewa
promote untuk kandidat dengan server_uuid `<server_uuid kandidat>` (`<sebab>`), jadi kandidat itu
mungkin sudah membuka tulis. Master ini tetap terkunci (tidak bisa ditulis) dan tidak lagi membuka
dirinya sendiri. Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang
tersedia di sana, juga sesudah batas waktu kunci lewat. Bila di sana tidak ada tindakan, bila
kandidat menolak, atau untuk membatalkan promote: jalankan di server ini sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu"
Sebab di dalam kurung salah satu dari "diklaim sambungan `<id sambungan>` pada `<waktu>`"; "sesi
sewa terputus pada `<waktu>`"; "agent menyala ulang pada `<waktu>`"; "kunci sewa tidak lagi dipegang
pada `<waktu>`". Bila pemegangnya tidak diketahui, id sambungan tertulis "yang tidak dikenal".

</details>

###### Kunci promote dipasang agent versi lama

**Yang harus dilakukan:** Jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Master tidak bisa memastikan kandidat belum diberi izin membuka tulis, jadi tetap terkunci dan tidak membuka dirinya sendiri.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "kunci promote untuk `<kandidat>` dipasang agent versi lama, jadi master ini tidak bisa
memastikan kandidat itu belum diberi izin membuka tulis. Master ini tetap terkunci dan tidak membuka
dirinya sendiri. Untuk keluar: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu
menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu" Artinya: kunci itu dipasang
agent versi lama.

</details>

###### Master terkunci: tanda klaim promote dipegang sambungan id …, kandidat sedang membuka tulis

Dikenali dari "kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu" (bentuk pertama) atau dari "tanda klaim promote di MySQL server ini tidak bisa dibaca" (bentuk kedua). Master terkunci pada keduanya.

**Yang harus dilakukan**

1. Bentuk pertama, untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana.
2. Bentuk pertama, bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan promote: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).
3. Bentuk kedua, bila ini berulang: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Bentuk pertama: kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu; master melepas kunci sewanya, tetap terkunci, dan tidak membuka dirinya sendiri lagi. Bentuk kedua: tanda klaim tidak bisa dibaca; master tetap terkunci dan tidak dibuka kali ini.

<details>
<summary>Teks lengkap di layar</summary>

Tertulis: "tanda klaim promote di MySQL server ini dipegang sambungan id `<id sambungan>`
(`<akun>`): kandidat promote sedang membuka tulis, atau sambungan lain memakai nama itu. Master ini
melepas kunci sewanya, tetap terkunci, dan tidak membuka dirinya sendiri lagi. Untuk menuntaskan
promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di sana, juga sesudah batas
waktu kunci lewat. Bila di sana tidak ada tindakan, bila kandidat menolak, atau untuk membatalkan
promote: jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server
mana yang harus Anda periksa sendiri dan bertanya dulu" Bentuk lain, bila tanda klaim tidak bisa dibaca:
"tanda klaim promote di MySQL server ini tidak bisa dibaca (`<sebab>`); master ini tetap terkunci
dan tidak dibuka kali ini. Bila ini berulang: jalankan di server ini sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus Anda periksa sendiri dan bertanya dulu"
Bila sebabnya login itu tidak ada, ditambah: "login pemeriksaan dbpanel_cek tidak ada di server
ini, jadi tidak ada kandidat yang bisa mengklaim".

</details>

###### Master lama tetap terkunci dan aman

**Yang harus dilakukan**

1. Untuk menuntaskan promote: buka halaman pekerjaan promote dan tekan **Ulangi dari tahap ini** atau **Teruskan promote**, mana yang tampil di sana. Bila keduanya tidak tampil, atau kandidat menolak, pakai jalan pembatalan.
2. Untuk membatalkan promote: di master lama jalankan `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)). Jangan memakai alamat kandidat dari panel untuk pemeriksaan itu.
3. Jangan **Resync** kandidat selama master masih terkunci.

**Artinya.** Kunci sewa promote master lama sudah dilepas, jadi panel tidak bisa membuka kuncinya lagi dan kandidat mungkin sudah membuka tulis. Master aman: tidak bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Kotak di halaman pekerjaan promote tertulis: "Master lama `<master lama>` tetap terkunci dan aman
(tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas (diklaim, sambungan pemegangnya terputus,
atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka kunci itu lagi. Untuk
menuntaskan promote: tekan "Ulangi dari tahap ini" di halaman pekerjaan ini; bila kandidat menolak,
pakai jalan pembatalan. Untuk membatalkan promote: di master lama jalankan sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan
memakai alamat kandidat dari panel untuk pemeriksaan itu." Di halaman master lama, bagian tengahnya
tertulis: "Untuk menuntaskan promote: buka pekerjaan promote itu dan pakai tindakan yang tersedia di
sana; bila kandidat menolak, pakai jalan pembatalan."

Peringatan master terkunci tertulis: "Master `<master>` tetap dikunci dan aplikasi belum bisa
menulis: kunci sewa promote-nya sudah dilepas (`<sebab>`), jadi kandidat promote mungkin sudah
membuka tulis dan master ini tidak lagi membuka dirinya sendiri. Untuk menuntaskan promote: buka
pekerjaan promote itu dan pakai tindakan yang tersedia di sana; bila kandidat menolak, pakai jalan
pembatalan. Untuk membatalkan promote: di master ini jalankan sudo dbpanel agent unlock-master;
perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat
kandidat dari panel untuk pemeriksaan itu. Jangan Resync kandidat selama master masih terkunci."
Sebab di dalam kurung sama dengan sebab di atas.

Bila pekerjaan promote itu dibatalkan, sudah digantikan promote yang lebih baru, atau tidak dikenal
panel, "Ulangi dari tahap ini" tidak ada dan kotaknya tertulis: "Master `<master>` tetap terkunci
dan aman (tidak bisa ditulis). Kunci sewa promote-nya sudah dilepas (diklaim, sambungan pemegangnya
terputus, atau agent atau MySQL di sana menyala ulang), jadi panel tidak bisa membuka kunci itu
lagi. Untuk membuka master ini: di server master itu jalankan sudo dbpanel agent unlock-master;
perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat
kandidat dari panel untuk pemeriksaan itu." Peringatannya tertulis: "Master `<master>` tetap dikunci
dan aplikasi belum bisa menulis: kunci sewa promote-nya sudah dilepas (`<sebab>`), jadi kandidat
promote mungkin sudah membuka tulis dan master ini tidak lagi membuka dirinya sendiri. Untuk membuka
master ini: di server master itu jalankan sudo dbpanel agent unlock-master; perintah itu menyebut
server mana yang harus diperiksa dan bertanya dulu. Jangan memakai alamat kandidat dari panel untuk
pemeriksaan itu. Jangan Resync kandidat selama master masih terkunci."

Bila kandidat memuat transaksinya sendiri, "Ulangi dari tahap ini" tidak tampil dan di atas kotak
itu tertulis salah satu dari: "Kandidat `<kandidat>` memuat `<jumlah>` transaksi yang tidak ada di
master dan sudah memuat semua isi master: "Teruskan promote" menuntaskan promote ini tanpa
meninggalkan data."; "Kandidat `<kandidat>` memuat `<jumlah>` transaksi yang tidak ada di master,
dan master memuat transaksi yang belum ada di kandidat, jadi panel tidak bisa menuntaskan promote
ini. Membuka master meninggalkan transaksi kandidat itu: hubungi administrator MySQL sebelum
memilih."; atau "Kandidat `<kandidat>` memuat `<jumlah>` transaksi yang tidak ada di master, dan
agent `<server>` terlalu lama untuk "Teruskan promote". Perbarui agent itu lalu buka pekerjaan ini
lagi."

Log pekerjaan promote yang gagal atau dibatalkan dalam keadaan ini tertulis: "Kunci master tidak
bisa dibuka (`<sebab>`). Kunci sewa promote-nya sudah dilepas, jadi master tetap terkunci, juga
sesudah tenggat kunci. Tindakan yang tersedia ada di halaman pekerjaan ini. Jangan Resync kandidat
selama master masih terkunci."

Promote terencana baru dari master yang kunci promote-nya tidak lagi punya catatan pekerjaan di
panel ditolak dengan: "Master `<master>` masih terkunci oleh kunci promote yang tidak bisa dibuka
dari panel. Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master,
hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master:
MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati."

</details>

###### Kunci promote tidak dibuka: berkas kunci tidak bisa ditulis

**Yang harus dilakukan**

1. Kosongkan disk atau perbaiki sistem berkas `/etc/dbpanel` di server ini, lalu ulangi langkah itu.
2. Bila teksnya "master ini sekarang bisa ditulis" dan master masih bisa ditulis sesudah satu menit: kunci sebagai root MySQL di server ini: `SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;`

**Artinya.** Berkas kunci tidak bisa ditulis atau diubah, jadi master tidak dibuka dengan aman. Dua teks pertama: master terkunci seperti sebelumnya. Teks ketiga: kunci juga tidak bisa dipasang lagi, jadi master sekarang bisa ditulis; selama agent berjalan ia mengunci lagi dalam beberapa detik.

<details>
<summary>Teks lengkap di layar</summary>

Berkas kunci promote tidak bisa ditulis atau diubah, jadi master tidak dibuka. Sebelum membuka:
"kunci promote tidak dibuka: berkas kunci di server ini tidak bisa ditulis (`<galat>`), jadi tidak
ada yang diubah dan master ini tetap terkunci. Kosongkan disk atau perbaiki sistem berkas
/etc/dbpanel, lalu ulangi langkah ini" Sesudah membuka, berkas tidak bisa diubah atau dihapus, jadi
kunci dipasang lagi: "kunci promote dibuka lalu dipasang lagi: berkas kunci di server ini tidak bisa
diubah atau dihapus (`<galat>`), jadi pembukaan tidak bisa dicatat dengan aman. Master ini terkunci
seperti sebelumnya. Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah
ini" Bila kunci juga tidak bisa dipasang lagi, master sekarang bisa ditulis: "kunci promote dibuka,
tetapi berkas kunci di server ini tidak bisa diubah atau dihapus (`<galat berkas>`) dan master ini
tidak bisa dikunci lagi (`<galat kunci>`): master ini sekarang bisa ditulis, dan pembukaan ini tidak
tercatat. Selama agent di server ini berjalan, ia mengunci master ini lagi dalam beberapa detik.
Kosongkan disk atau perbaiki sistem berkas /etc/dbpanel, lalu ulangi langkah ini. Bila master ini
masih bisa ditulis sesudah satu menit, kunci sebagai root MySQL di server ini: SET PERSIST read_only
= ON; SET PERSIST super_read_only = ON;".

</details>

###### Catatan kandidat promote yang tertinggal

**Yang harus dilakukan**

1. Periksa dulu apakah server kandidat (server dengan server_uuid yang disebut) bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)). Bila bisa, server kandidat itu kini master: jangan buka server ini dan jangan promote server lain dari master ini.
2. Bila Anda sudah memastikan server kandidat tidak bisa ditulis: jalankan `sudo dbpanel agent unlock-master` tanpa `--ya` di server yang menampilkan pesan ini (yang memegang catatan atau tanda), bukan di server kandidat ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)). Dengan `--ya` perintah itu menolak. Jalankan juga bila server ini bukan master.
3. Lalu, bila teksnya meminta "ulangi langkah ini", ulangi langkah yang ditolak.

**Artinya.** Agent mencatat bahwa sebuah kandidat promote mungkin sudah membuka tulis saat server ini masih master. Catatan itu berdiri sampai root menghapusnya. Selama catatan berdiri, agent mengunci server ini baca-saja (juga bila server ini master; ia memeriksanya tiap 30 detik) dan panel tidak membuka server ini; mengunci untuk promote dan `lock-master` ditolak, dan MySQL dinyalakan ulang dari panel hanya sesudah agent mengunci server baca-saja. Bila teksnya "menyimpan tanda", kandidat itu baru tercatat di daftar tanda kunci promote; langkahnya sama.

<details>
<summary>Teks lengkap di layar</summary>

**Catatan kandidat promote yang tertinggal.** Bila agent mencatat bahwa sebuah kandidat promote
mungkin sudah membuka tulis saat server ini masih master, catatan itu berdiri sampai root
menghapusnya. Selama catatan berdiri: panel tidak membuka server itu, mengunci untuk promote dan
`lock-master` ditolak, dan menyalakan ulang MySQL dari panel hanya sesudah agent mengunci server
baca-saja. Jalan keluarnya satu: `sudo dbpanel agent unlock-master` di server itu, juga bila server
itu bukan master; ia menyebut server mana yang harus Anda periksa, bertanya dulu, dan pada server
yang bukan master hanya menghapus catatan.

Tertulis (pembukaan master): "master ini memegang catatan bahwa kandidat dengan server_uuid
`<server_uuid>` mungkin sudah membuka tulis, jadi panel tidak boleh membuka master ini. Bila server
dengan server_uuid `<server_uuid>` bisa ditulis, server itu kini master: jangan buka server ini.
Bila Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent
unlock-master; perintah itu menyebut server mana yang harus diperiksa dan bertanya dulu" Pada server
yang bukan master: "server ini memegang catatan bahwa kandidat dengan server_uuid `<server_uuid>`
mungkin sudah membuka tulis saat server ini masih master, jadi panel tidak boleh membukanya. Bila
server dengan server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila
Anda sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent
unlock-master (perintah itu menyebut server mana yang harus diperiksa, bertanya dulu, dan hanya
menghapus catatan ini), lalu ulangi langkah ini" Mengunci untuk promote atau `lock-master` ditolak:
"`<perintah>` ditolak: server ini masih memegang catatan bahwa kandidat dengan server_uuid
`<server_uuid>` mungkin sudah membuka tulis, jadi master ini tidak dikunci untuk kandidat lain: dua
server bisa menjadi master. Bila server dengan server_uuid itu bisa ditulis, server itu kini master:
jangan promote server lain dari master ini. Bila Anda sudah memastikan server itu tidak bisa
ditulis, jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana
yang harus diperiksa dan bertanya dulu), lalu ulangi langkah ini". Dari `unlock-master --ya`, bila
server_uuid itu baru ada di daftar tanda kunci promote (belum di catatan), di master: "master ini
menyimpan tanda bahwa kandidat dengan server_uuid `<server_uuid>` mungkin sudah membuka tulis, jadi
panel tidak boleh membuka master ini. Bila server dengan server_uuid `<server_uuid>` bisa ditulis,
server itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa
ditulis, jalankan di server ini sudo dbpanel agent unlock-master; perintah itu menyebut server mana
yang harus diperiksa dan bertanya dulu" dan di server yang bukan master: "server ini menyimpan tanda
bahwa kandidat dengan server_uuid `<server_uuid>` mungkin sudah membuka tulis saat server ini masih
master, jadi panel tidak boleh membukanya. Bila server dengan server_uuid itu bisa ditulis, server
itu kini master: jangan buka server ini. Bila Anda sudah memastikan server itu tidak bisa ditulis,
jalankan di server ini sudo dbpanel agent unlock-master (perintah itu menyebut server mana yang
harus diperiksa, bertanya dulu, dan hanya menghapus tanda ini), lalu ulangi langkah ini".

</details>

###### Catatan kandidat promote tidak bisa ditulis di direktori agent

**Yang harus dilakukan**

1. Periksa dulu apakah server kandidat (server dengan server_uuid yang disebut) bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)). Bila bisa, server kandidat itu kini master: jangan buka server ini.
2. Perbaiki direktori agent yang disebut (ruang disk, pemilik root, izin tulis).
3. Bila server kandidat tidak bisa ditulis: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)), juga bila perintah itu yang tadi menampilkan teks ini.

**Artinya.** Agent tahu bahwa kandidat mungkin sudah membuka tulis, tetapi belum bisa mencatatnya. Sampai tertulis, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau `lock-master`, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja. Bila teksnya "perintah ini berhenti sebelum membuka apa pun", `unlock-master` tidak membuka MySQL server ini.

<details>
<summary>Teks lengkap di layar</summary>

Catatan atau daftar tanda kunci tidak bisa ditulis atau dibaca. Tertulis: "server ini menyimpan
tanda bahwa kandidat promote dengan server_uuid `<server_uuid>` mungkin sudah membuka tulis saat
server ini masih master, tetapi catatannya tidak bisa ditulis di direktori agent `<direktori agent>`
(`<galat>`). Sampai catatan itu tertulis, agent tidak membuka server ini, tidak mengunci server ini
untuk promote atau lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya
baca-saja; agent mencoba menulis catatan itu lagi setiap 30 detik. Bila server dengan server_uuid
itu bisa ditulis, server itu kini master: jangan buka server ini. Perbaiki direktori itu (ruang
disk, pemilik root, izin tulis); sesudah catatan tertulis, jalan keluarnya sudo dbpanel agent
unlock-master di server ini (perintah itu menyebut server mana yang harus diperiksa dan bertanya
dulu)."

Di terminal, sesudah `ya` pada `unlock-master` di master: "perintah ini berhenti sebelum membuka apa
pun: catatan kandidat promote dengan server_uuid `<server_uuid>` tidak bisa ditulis (`<galat>`).
Perintah ini tidak mengubah MySQL server ini. Perbaiki direktori agent `<direktori agent>` (ruang
disk, pemilik root, izin tulis), lalu jalankan lagi di server ini: sudo dbpanel agent
unlock-master". Sebabnya bisa juga "daftar tanda kunci promote tidak bisa ditulis: `<galat>`".

</details>

###### Server ini memegang catatan kandidat; baca-saja tidak bisa dipastikan

**Yang harus dilakukan**

1. Periksa dulu apakah server kandidat (server dengan server_uuid yang disebut) bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)). Bila bisa, server kandidat itu kini master: kunci server ini sebagai root MySQL di server ini: `SET PERSIST super_read_only = ON; SET PERSIST read_only = ON;`
2. Bila Anda sudah memastikan server kandidat tidak bisa ditulis: jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Server ini memegang catatan bahwa kandidat mungkin sudah membuka tulis, dan agent belum bisa memastikan MySQL-nya baca-saja; ia mencoba lagi setiap 30 detik.

<details>
<summary>Teks lengkap di layar</summary>

Atau: "server ini memegang catatan bahwa kandidat dengan server_uuid `<server_uuid>` mungkin sudah
membuka tulis, tetapi agent tidak bisa memastikan MySQL server ini baca-saja sekarang dan sesudah
dinyalakan ulang (`<galat>`); agent mencoba lagi setiap 30 detik. Bila server dengan server_uuid itu
bisa ditulis, server itu kini master: kunci server ini sebagai root MySQL di server ini: SET PERSIST
super_read_only = ON; SET PERSIST read_only = ON; Perintah itu mengunci MySQL sekarang; perbaiki
juga sebab di atas, karena tanpa itu MySQL bisa menyala lagi dalam keadaan bisa ditulis. Bila Anda
sudah memastikan server itu tidak bisa ditulis, jalankan di server ini sudo dbpanel agent
unlock-master."

</details>

###### Daftar tanda kunci promote tidak bisa dibaca

**Yang harus dilakukan:** Perbaiki berkas itu (pemilik root, izin baca). Bila tidak bisa: periksa dulu setiap replika dan bekas replika server ini ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)), karena agent tidak tahu kandidatnya, lalu jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Agent tidak tahu apakah ada kandidat promote yang mungkin sudah membuka tulis saat server ini master. Sampai daftar bisa dibaca, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau `lock-master`, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja.

<details>
<summary>Teks lengkap di layar</summary>

Atau: "daftar tanda kunci promote di `<berkas>` tidak bisa dibaca (`<galat>`), jadi agent tidak tahu
apakah ada kandidat promote yang mungkin sudah membuka tulis saat server ini master. Sampai daftar
itu bisa dibaca, agent tidak membuka server ini, tidak mengunci server ini untuk promote atau
lock-master, dan menyalakan ulang MySQL-nya dari panel hanya sesudah menguncinya baca-saja. Perbaiki
berkas itu (pemilik root, izin baca), atau jalankan di server ini sudo dbpanel agent unlock-master
(perintah itu bertanya dulu)." Bila server_uuid tidak bisa dibaca dari daftar, tertulis "tidak
diketahui (daftar tanda kunci promote tidak bisa dibaca: `<galat>`)". Jalan keluarnya ada di dalam
tiap teks.

</details>

###### Soket MySQL dijawab program lain

Muncul di terminal, tepat sebelum perintah `dbpanel agent` meminta kata sandi MySQL.

**Yang harus dilakukan**

1. Jangan ketik kata sandi. Tekan Ctrl+C.
2. Jalankan `sudo ss -xlp` di server ini dan lihat program di soket yang disebut.
3. Bila itu bukan MySQL: hentikan program itu, nyalakan MySQL, lalu jalankan perintah tadi lagi.
4. Bila itu memang MySQL Anda, yang dijalankan dengan akun lain: jalankan perintah tadi lagi dan ketik kata sandinya.

**Artinya.** Kata sandi dikirim apa adanya ke program yang menjawab soket itu. Perintahnya tetap bisa dilanjutkan; ini peringatan, bukan penolakan.

<details>
<summary>Teks lengkap di layar</summary>

Bila pemilik soket terbaca: "Perhatian: soket MySQL `<soket>` dijawab program milik akun sistem
`<akun>`, bukan akun MySQL. Program itu akan menerima kata sandi yang Anda ketik di bawah ini.
Bila Anda tidak mengenal akun itu, tekan Ctrl+C dan lihat program itu dengan sudo ss -xlp."

Bila tidak terbaca: "Perhatian: pemilik program yang menjawab soket MySQL `<soket>` tidak bisa
dipastikan (`<sebab>`). Program itu akan menerima kata sandi yang Anda ketik di bawah ini. Bila
ragu, tekan Ctrl+C dan lihat program itu dengan sudo ss -xlp."

</details>

###### Port MySQL dijawab program lain

Tampil sebagai status "Agent tidak masuk ke MySQL", dan sebagai pesan perintah yang memerlukan MySQL. MySQL server itu bisa saja hidup.

**Yang harus dilakukan**

1. Di server itu jalankan `sudo ss -ltnp` dan cari baris `mysqld`. Abaikan port 33060 (protokol lain). Bila tidak ada baris `mysqld`, jalankan `sudo ss -xlp`: MySQL yang hanya memakai soket tampil di sana.
2. Bila `mysqld` ada: di halaman server itu, kartu MySQL, buka **Hubungkan ulang**, isi akun admin MySQL, kosongkan **Host** dan **Port**, lalu tekan **Hubungkan MySQL**. Agent lalu memakai soket MySQL, dan program perantara di depan MySQL boleh tetap berjalan.
3. Bila langkah 2 gagal karena akun itu tidak berlaku untuk `localhost`, atau karena soket MySQL ada di `/tmp` (layanan agent tidak melihat `/tmp` server): isi **Host** dan **Port** dengan alamat dan port baris `mysqld` tadi. Bila alamatnya tertulis `*`, `0.0.0.0` atau `[::]`, isi Host dengan `127.0.0.1`.
4. Bila langkah 2 gagal dan MySQL tidak punya port sendiri: pindahkan `socket` ke luar `/tmp` di konfigurasi MySQL (misalnya `/run/mysqld/mysqld.sock`), atau pakai akun admin yang berlaku untuk `localhost`. Pada master yang terkunci, jangan nyalakan ulang MySQL sebelum mengikuti peringatan di halaman server itu.
5. Bila `mysqld` tidak ada sama sekali, mungkin MySQL mati: hentikan program yang memakai portnya, lalu nyalakan MySQL sesudah mengikuti peringatan di halaman server itu, bila ada. Tanyakan kepada pemilik akun yang disebut mengapa program itu memakai port MySQL.
6. Bila master terkunci dan harus dibuka sekarang: jalankan di server itu `sudo dbpanel agent unlock-master`. Perintah itu masuk ke MySQL lewat soket bila port yang tersimpan ditolak, dan bila perlu meminta kata sandi root MySQL.

**Artinya.** Akun MySQL agent disimpan dengan alamat (misalnya `127.0.0.1`), bukan host kosong. Program lain bisa memakai port itu selama MySQL mati dan meminta kata sandi admin MySQL, jadi agent memeriksa pemilik port sebelum mengirim apa pun. Panel tidak menganggap MySQL server itu mati, dan tidak menawarkan promote darurat karenanya.

<details>
<summary>Teks lengkap di layar</summary>

Bila pemilik port terbaca: "Pakai Hubungkan MySQL di halaman server ini: kosongkan Host dan Port;
bila itu gagal, isi keduanya dengan alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp. Port
MySQL `<alamat>` dijawab program milik akun sistem `<akun>`, bukan MySQL. Bila mysqld tidak ada di
daftar itu, mungkin MySQL mati: hentikan program itu, lalu nyalakan MySQL sesudah mengikuti
peringatan di halaman server ini, bila ada. Agent tidak mengirim kata sandi akun MySQL ke program
itu."

Bila tidak: "Bila pesan ini tidak hilang sendiri, pakai Hubungkan MySQL di halaman server ini:
kosongkan Host dan Port; bila itu gagal, isi keduanya dengan alamat dan port mysqld (bukan port
33060) di sudo ss -ltnp. Pemilik program yang menjawab port MySQL `<alamat>` tidak bisa dipastikan
(`<sebab>`); ini bisa terjadi sesaat ketika MySQL mati atau menyala ulang. Agent tidak mengirim kata
sandi akun MySQL ke program itu."

Keterangan status: "Agent tidak masuk ke MySQL karena port MySQL yang tersimpan dijawab program yang
bukan MySQL atau yang pemiliknya tidak bisa dipastikan. Panel jadi tidak tahu apakah MySQL server
ini hidup atau mati."

Peringatan yang tertutup karena keadaan ini: "port MySQL sekarang dijawab program yang tidak
dikenali agent sebagai MySQL, jadi keadaan MySQL tidak diketahui". Peringatan **Agent tidak masuk ke
MySQL** yang tertutup tanpa MySQL terbaca: "program di port MySQL itu sudah tidak menjawab; sekarang panel membaca MySQL tidak menjawab".

Bila port itu bergantian dijawab program lain dan tidak menjawab, peringatannya tetap terbuka. Peringatan **Agent tidak masuk ke MySQL** lalu berbunyi: "Agent tidak bisa masuk ke MySQL: port MySQL yang tersimpan tidak menjawab, dan sebelumnya dijawab program yang tidak dikenali agent sebagai MySQL. MySQL server ini mungkin mati." Peringatan **Master diduga tumbang** yang sudah terbuka, selama port itu dijawab program lain: "Master diduga tumbang: agent tidak bisa masuk ke MySQL master ini. Port MySQL-nya sekarang dijawab program yang tidak dikenali agent sebagai MySQL, jadi panel tidak tahu apakah MySQL master ini hidup atau mati." Keterangan status Diduga tumbang: "Diduga tumbang (MySQL tidak menjawab): agent tidak bisa masuk ke MySQL `<lama>`; portnya sempat dijawab program lain, dan sekarang tidak menjawab".

Halaman promote: "Promote belum bisa dijalankan: agent master `<master>` tidak masuk ke MySQL karena
port MySQL yang tersimpan dijawab program yang bukan MySQL atau yang pemiliknya tidak bisa
dipastikan, jadi panel tidak tahu apakah MySQL master itu hidup. Di halaman server `<master>`,
bagian MySQL, pakai Hubungkan MySQL: kosongkan Host dan Port; bila itu gagal, isi keduanya dengan
alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp; lalu buka halaman promote lagi. Bila
mysqld tidak ada di daftar itu karena MySQL master mati, hentikan program yang menjawab portnya;
begitu panel membaca MySQL tidak menjawab, halaman promote menawarkan promote darurat. Bila program itu terus muncul lagi dan master ini tidak akan dipakai lagi, matikan server `<master>`: sesudah agent-nya offline, promote darurat ditawarkan."

`sudo dbpanel agent unlock-master` yang masuk lewat soket: "Port MySQL yang tersimpan dijawab
program yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, jadi perintah ini masuk ke
MySQL lewat soket `<soket>` sebagai `<akun>`. Bila di panel agent server ini tetap tidak masuk ke
MySQL, pakai Hubungkan MySQL di halaman server ini: kosongkan Host dan Port; bila itu gagal, isi
keduanya dengan alamat dan port mysqld (bukan port 33060) di sudo ss -ltnp."

Dengan `--ya`, bila akun agent dan root ditolak: "Server ini belum dibuka: port MySQL yang tersimpan
dijawab program yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, dan MySQL di soket
`<soket>` menolak akun agent dan root tanpa kata sandi (`<galat>`). Jalankan perintah ini tanpa
--ya: sudo dbpanel agent unlock-master, lalu ketik kata sandi root MySQL saat diminta." Bila kata
sandi root salah: "Server ini belum dibuka: port MySQL yang tersimpan dijawab program yang bukan
MySQL atau yang pemiliknya tidak bisa dipastikan, dan MySQL di soket `<soket>` menolak kata sandi
root MySQL itu (`<galat>`). Siapkan kata sandi root MySQL yang benar, lalu jalankan lagi: sudo
dbpanel agent unlock-master"

Bila soket tidak menjawab: "Server ini belum dibuka: port MySQL yang tersimpan dijawab program yang
bukan MySQL atau yang pemiliknya tidak bisa dipastikan, dan MySQL tidak bisa dihubungi lewat soket
`<soket>` (`<galat>`). Pastikan MySQL menyala; bila MySQL tidak mau menyala karena portnya dipakai,
hentikan dulu program yang memakainya (lihat dengan sudo ss -ltnp). Lalu jalankan lagi: sudo dbpanel
agent unlock-master" Bila soket itu milik program lain: "Server ini belum dibuka: port MySQL yang
tersimpan dijawab program yang bukan MySQL atau yang pemiliknya tidak bisa dipastikan, dan soket
`<soket>` tidak bisa dipercaya sebagai soket MySQL (`<sebab>`), jadi tidak ada kata sandi yang
dikirim. Lihat program itu dengan sudo ss -xlp, hentikan, nyalakan MySQL, lalu jalankan lagi: sudo
dbpanel agent unlock-master"

</details>

###### Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan …

**Yang harus dilakukan**

1. Periksa dulu bahwa setiap server kandidat (setiap server dengan server_uuid yang disebut) mati atau tidak bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)).
2. Bila MySQL server ini berjalan tetapi agent tidak bisa masuk: perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau buat agent masuk dengan akun admin MySQL lain ([Membuat akun admin MySQL untuk panel](#membuat-akun-admin-mysql-untuk-panel)); bila teksnya menyebut `reset-admin` (server dikarantina), jalankan sebagai gantinya di server ini `sudo dbpanel agent reset-admin`. Lalu ulangi langkah itu.
3. Bila MySQL server ini mati: nyalakan sesudah pemeriksaan itu, lalu ulangi langkah itu.

**Artinya.** Panel meminta MySQL dinyalakan ulang, tetapi server ini masih memegang catatan, tanda kunci atau berkas kunci promote dan agent tidak bisa mengunci server baca-saja lebih dulu. Tanpa agent, MySQL server ini bisa menyala bisa ditulis di samping server kandidat.

<details>
<summary>Teks lengkap di layar</summary>

Nyalakan ulang MySQL dari panel yang ditolak oleh aturan di atas pada server seperti ini memakai
jalan keluar yang sesuai dengan peran server. Di server yang bukan karantina (master, replika, atau
tanpa peran): "Jangan nyalakan MySQL server ini dengan tangan sebelum memastikan bahwa setiap server
dengan server_uuid `<server_uuid>` mati atau tidak bisa ditulis (SELECT @@GLOBAL.server_uuid,
@@GLOBAL.read_only, @@GLOBAL.super_read_only; di server itu menjawab 1 1): tanpa agent, MySQL server
ini bisa menyala bisa ditulis di samping server itu. Bila MySQL server ini berjalan tetapi agent
tidak bisa masuk, perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau di panel:
buka halaman server ini, buka Hubungkan ulang di kartu MySQL (bila tidak ada tombol itu, formulir
Hubungkan MySQL sudah terbuka), isi Pengguna MySQL dan Kata sandi dengan akun admin MySQL yang bisa
masuk (misalnya panel_admin; cara membuatnya ada di Panduan, bagian Memperbaiki baris merah), lalu
tekan Hubungkan MySQL, lalu ulangi langkah ini. Bila MySQL server ini mati, nyalakan sesudah
pemeriksaan itu, lalu ulangi langkah ini." Di server yang dikarantina (quarantined): "Jangan
nyalakan MySQL server ini dengan tangan sebelum memastikan bahwa setiap server dengan server_uuid
`<server_uuid>` mati atau tidak bisa ditulis (SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only,
@@GLOBAL.super_read_only; di server itu menjawab 1 1): tanpa agent, MySQL server ini bisa menyala
bisa ditulis di samping server itu. Bila MySQL server ini berjalan tetapi agent tidak bisa masuk,
perbaiki sebab yang disebut (misalnya terlalu banyak sambungan), atau jalankan di server ini sudo
dbpanel agent reset-admin, lalu ulangi langkah ini. Bila MySQL server ini mati, nyalakan sesudah
pemeriksaan itu, lalu ulangi langkah ini." Perintah `sudo dbpanel agent reset-admin` hanya bekerja
di server yang dikarantina (quarantined); di server yang berperan master, replika atau tanpa peran
ia menolak dan tidak mengubah apa pun, jadi di sana agent menyebut **Hubungkan MySQL** di panel,
yang menyimpan akun admin MySQL yang bisa masuk pada peran apa pun. Peran dibaca dari berkas peran
agent sendiri, bukan dari MySQL; berkas yang tidak bisa dibaca dihitung bukan karantina. Langkah
membuat akun `panel_admin` ada di "Memperbaiki baris merah", bagian Akun panel.

</details>

###### Tanda kunci promote lama masih ada di MySQL server ini

**Yang harus dilakukan**

1. Bila teksnya memuat "agent mencoba menggantinya setiap 30 detik": tunggu.
   Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak
   `dbpanel_cek` (lihat log agent).
2. Bila teksnya memuat "Ulangi perintah ini untuk mencoba menggantinya lagi"
   (agent tidak mencoba sendiri): ulangi perintah yang ditolak itu. Bila ini
   bertahan, periksa sambungan yang memegang kunci backup atau hak
   `dbpanel_cek` (lihat log agent).
3. Bila teks "server ini tidak dibuka" bertahan: jalankan di server ini `sudo dbpanel agent unlock-master` tanpa `--ya`; ia menawarkan jalan terakhir "buka paksa" dengan syaratnya ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master); [JALAN TERAKHIR](#jalan-terakhir-buka-paksa)).
4. Bila teksnya "belum bisa diperiksa": ulangi perintah itu beberapa saat lagi; bila bertahan, lihat log agent. Hanya bila teksnya "master ini tidak dibuka": boleh juga jalankan di server ini `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).

**Artinya.** Sesudah master dibuka, kadang tanda kunci lama masih ada di MySQL-nya dan belum bisa diganti. Sampai tanda itu diganti, server ini tidak dikunci lagi dan kandidat promote lama masih bisa menerimanya sebagai master yang terkunci.

<details>
<summary>Teks lengkap di layar</summary>

**Tanda kunci promote lama tertinggal.** Sesudah master dibuka, kadang tanda kunci lama masih ada di
MySQL-nya dan belum bisa diganti. Sampai tanda itu diganti, server itu tidak dikunci lagi dan
kandidat promote lama masih bisa menerimanya sebagai master yang terkunci. Tertulis (di log, status
agent, dan halaman server): "tanda kunci promote lama masih ada di MySQL server ini (`<sebab>`);
agent mencoba menggantinya setiap 30 detik. Selama itu server ini tidak dikunci lagi (mengunci dari
panel dan sudo dbpanel agent lock-master ditolak). Bila ini bertahan, periksa sambungan yang
memegang kunci backup atau hak dbpanel_cek (lihat log agent)" Bentuk untuk server yang tidak dicoba
lagi sendiri oleh agent: "tanda kunci promote lama masih ada di MySQL server ini (`<sebab>`), jadi
server ini tidak dikunci atau dijadikan replika. Ulangi perintah ini untuk mencoba menggantinya
lagi. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_cek (lihat
log agent)" Pembukaan ditolak karena tanda lama masih ada: "server ini tidak dibuka: tanda kunci
promote lama masih ada di MySQL server ini (`<sebab>`), dan selama tanda itu ada, kandidat promote
lama bisa menerima server ini sebagai master yang terkunci. Agent mencoba menggantinya setiap 30
detik. Bila ini bertahan, periksa sambungan yang memegang kunci backup atau hak dbpanel_cek (lihat
log agent), atau jalankan di server ini sudo dbpanel agent unlock-master tanpa --ya: ia menawarkan
jalan terakhir "buka paksa" dengan syaratnya". Bila tanda atau berkas kunci belum bisa diperiksa,
mengunci atau menjadikan replika ditolak: "server ini tidak dikunci dan tidak dijadikan replika
karena tanda kunci promote di MySQL-nya atau berkas kunci promote belum bisa diperiksa (`<sebab>`).
Ulangi beberapa saat lagi; bila ini bertahan, lihat log agent" Pembukaan master yang belum bisa
memeriksanya: "master ini tidak dibuka: tanda kunci promote atau berkas kunci promote di server ini
belum bisa diperiksa (`<sebab>`), jadi tidak ada yang dibuka. Ulangi beberapa saat lagi; bila ini
bertahan, lihat log agent atau jalankan di server ini sudo dbpanel agent unlock-master".

</details>

##### Kunci baca-saja penuh dan kunci backup

###### Kunci baca-saja penuh di MySQL server ini belum terpasang lagi

**Yang harus dilakukan:** Hentikan pekerjaan yang disebut sebagai penahan, atau putuskan sambungannya: `KILL <id>;` sebagai root MySQL di server ini. Agent memasang kuncinya begitu penahan lepas.

**Artinya.** Agent menurunkan kunci baca-saja penuh sebentar (misalnya untuk menulis tanda kunci promote, mengkarantina server, atau di akhir bangun ulang) dan sesudah 5 detik belum bisa memasangnya lagi: `read_only` sudah ON tetapi `super_read_only` belum, karena ada sambungan yang menahan penguncian. Selama itu akun dengan hak SUPER (juga aplikasi yang tersambung sebagai root) masih bisa menulis.

<details>
<summary>Teks lengkap di layar</summary>

**Kunci baca-saja penuh belum terpasang lagi.** Bila agent menurunkan kunci baca-saja penuh sebentar
(misalnya untuk menulis tanda kunci promote atau mengkarantina server) dan sesudah 5 detik belum
bisa memasangnya lagi, `read_only` sudah ON tetapi `super_read_only` belum, karena ada sambungan
yang menahan penguncian. Selama itu akun MySQL dengan hak SUPER (juga aplikasi yang tersambung
sebagai root) masih bisa menulis. Tertulis di log agent, status, dan halaman server: "kunci
baca-saja penuh di MySQL server ini belum terpasang lagi: read_only ON tetapi super_read_only OFF,
jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis. Yang menahan:
`<penahan>`. `<tindakan agent>` Untuk mempercepat: hentikan pekerjaan yang disebut, atau putuskan
sambungannya (KILL `<id>`; sebagai root MySQL di server ini)" Setiap penahan tertulis "sambungan id
`<id>` (`<akun>`), `<jenis pernyataan>`, `<keadaan>`" dengan keadaan salah satu dari "berjalan",
"menunggu kunci backup", "sedang dibatalkan", "memegang kunci backup", "diam, memegang kunci tabel".
Bila penahan tidak terbaca: "tidak terbaca (`<sebab>`)", dan bila tidak ada yang terlihat "tidak ada
sambungan penahan yang terlihat". Tindakan agent salah satu dari "Agent memutus penahan itu dan
memasangnya lagi."; "Agent menunggu penahan itu selesai dan memasangnya lagi."; "Agent tidak bisa
memutus penahan itu sekarang dan terus mencoba.". Hentikan pekerjaan penahan atau putuskan
sambungannya dengan `KILL <id>;` sebagai root MySQL di server itu; agent memasang kuncinya begitu
penahan lepas.

</details>

###### PERINGATAN: server dikarantina, kunci baca-saja penuh belum terpasang

**Yang harus dilakukan**

1. Sekarang juga: hentikan aplikasi yang masih tersambung ke server ini.
2. Begitu penahan selesai: jalankan `SET GLOBAL super_read_only = ON;` sebagai root MySQL di server ini.

**Artinya.** Server ini dikarantina karena server lain sudah menjadi master, tetapi akun dengan hak SUPER masih bisa menulis di sini. Tulisan itu bercabang dari master baru dan tidak bisa disatukan lagi.

<details>
<summary>Teks lengkap di layar</summary>

Bentuk di server yang dikarantina: "PERINGATAN: server ini dikarantina karena server lain sudah
menjadi master, tetapi kunci baca-saja penuhnya belum terpasang lagi: read_only ON dan
super_read_only OFF. Akun MySQL dengan hak SUPER atau CONNECTION_ADMIN (termasuk aplikasi yang
tersambung sebagai root) masih bisa menulis di sini, dan tulisan itu bercabang dari master baru dan
tidak bisa disatukan lagi. Yang menahan: `<penahan>`. `<tindakan agent>` Sekarang juga: hentikan
aplikasi yang masih tersambung ke server ini, atau jalankan sebagai root MySQL di server ini SET
GLOBAL super_read_only = ON; begitu penahan itu selesai" Hentikan aplikasi yang masih tersambung ke
server itu, atau jalankan `SET GLOBAL super_read_only = ON;` sebagai root MySQL di server itu begitu
penahan selesai.

Saat Lepas replika pada replika sebagian: "Replika `<nama>` belum dilepas: login pemeriksaan
dbpanel_cek gagal dibuat di sana, dan server itu mungkin bisa ditulis sekarang. Pastikan MySQL di
server itu menjawab, jalankan di sana sebagai root MySQL: SET GLOBAL super_read_only = ON; lalu
tekan Lepas replika lagi." Teks dari agent menyusul di belakangnya.

</details>

###### Kunci baca-saja penuh belum terpasang lagi sesudah 60 detik (terminal)

**Yang harus dilakukan**

1. Putuskan sambungan yang disebut: `KILL <id>;` sebagai root MySQL di server ini, lalu jalankan `SET GLOBAL super_read_only = ON;`
2. Bila berkas kunci promote masih ada dan agent server ini berjalan, agent juga memasangnya lagi sendiri.

**Artinya.** Perintah root yang menurunkan kunci keluar dengan kode 1 sesudah 60 detik; server tidak dibuka untuk akun lain. Tanpa `--ya`, teks ini disusul jalan terakhir.

<details>
<summary>Teks lengkap di layar</summary>

Di terminal, perintah root yang menurunkan kunci keluar dengan kode 1 sesudah 60 detik: "kunci
baca-saja penuh di MySQL server ini belum terpasang lagi sesudah 60 detik: read_only ON tetapi
super_read_only OFF, jadi akun MySQL dengan hak SUPER atau CONNECTION_ADMIN masih bisa menulis, dan
server ini tidak dibuka untuk akun lain. Yang menahan: `<penahan>`. `<kalimat jalan keluar>`"
Kalimat jalan keluar memuat "Putuskan sambungan yang disebut (KILL `<id>`; sebagai root MySQL di
server ini), lalu jalankan SET GLOBAL super_read_only = ON;", dan bila berkas kunci promote masih
ada, didahului "Bila agent server ini berjalan, ia juga memasangnya lagi sendiri.". Tanpa `--ya`,
teks ini disusul jalan terakhir.

</details>

###### Agent memutus sambungan yang memegang kunci backup MySQL di server ini

**Yang harus dilakukan**

1. Bila sambungan itu menjalankan cadangan: anggap cadangan itu tidak sah walau alatnya melapor berhasil, dan ulangi.
2. Jangan menjalankan cadangan di server yang dikarantina atau sedang dibangun ulang.

**Artinya.** Di server yang kandidatnya sudah menjadi master (dikarantina atau dibangun ulang), kunci backup yang dipegang menahan kunci baca-saja penuh, jadi agent memutus pemegangnya.

<details>
<summary>Teks lengkap di layar</summary>

Agent memutus sambungan pemegang kunci backup di server yang kandidatnya sudah menjadi master
(server dikarantina atau dibangun ulang). Tertulis: "agent memutus sambungan id `<id>` (`<akun>`)
yang memegang kunci backup MySQL di server ini (biasanya alat cadangan atau clone, bisa juga sesi
lain), karena `<alasan>`, dan kunci baca-saja penuhnya tertahan selama kunci itu dipegang. Bila
sambungan itu menjalankan cadangan, anggap cadangan itu tidak sah walau alatnya melapor berhasil,
dan ulangi. Agar ini tidak terulang, jangan menjalankan cadangan di server ini selagi ia dikarantina
atau dibangun ulang" Alasannya salah satu dari "server ini dikarantina sementara server lain sudah
master (akun dengan hak SUPER bisa menulis di sini dan tulisannya bercabang)"; "server ini sedang
dibangun ulang sebagai replika (akun dengan hak SUPER bisa menulis di sini dan membuatnya berbeda
dari masternya)". Bila sambungan itu menjalankan cadangan, anggap cadangan itu tidak sah dan ulangi.
Jangan menjalankan cadangan di server yang dikarantina atau sedang dibangun ulang.

</details>

###### Bangun ulang belum selesai: kunci backup dipegang terus

**Yang harus dilakukan**

1. Tunggu sampai sambungan itu selesai (misalnya cadangan), atau putuskan dengan `KILL <id>;` sebagai root MySQL di server ini.
2. Lalu tekan **Ulangi dari tahap ini**.

**Artinya.** Data sudah tersalin; server tetap baca-saja. Sebuah sambungan memegang kunci backup MySQL selama 10 menit.

<details>
<summary>Teks lengkap di layar</summary>

Bangun ulang belum selesai karena kunci backup dipegang terus. Tertulis: "bangun ulang belum
selesai: tanda kunci promote di server ini belum bisa diganti karena sambungan id `<id>` (`<akun>`)
memegang kunci backup MySQL selama 10 menit. Data sudah tersalin; server ini tetap baca-saja. Tunggu
sampai sambungan itu selesai (misalnya cadangan) atau putuskan (KILL `<id>`; sebagai root MySQL di
server ini), lalu tekan "Ulangi dari tahap ini"" Tunggu sambungan itu selesai atau putuskan dengan
`KILL <id>;` sebagai root MySQL di server ini, lalu tekan **Ulangi dari tahap ini**.

</details>

###### Tanda kunci promote tidak ditulis: kunci backup dipegang

**Yang harus dilakukan:** Teks ini tidak menyebut jalan keluar sendiri: ia dipakai sebagai sebab di dalam teks lain. Kerjakan jalan keluar di teks yang memuatnya.

**Artinya.** Sebuah sambungan memegang kunci backup MySQL, jadi tanda kunci promote tidak bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Tanda kunci promote tidak ditulis karena kunci backup dipegang. Tertulis: "tanda kunci promote tidak
ditulis: kunci backup dipegang sambungan id `<id>` (`<akun>`); kunci baca-saja server ini tidak
diturunkan" atau "tanda kunci promote tidak ditulis: kunci backup dipegang sambungan id `<id>`
(`<akun>`)". Teks ini tidak menyebut jalan keluar sendiri; ia dipakai sebagai sebab di dalam teks
lain, dan jalan keluarnya ada di teks itu.

</details>

##### Perintah root di terminal server

###### Pertanyaan set-role master: Ketik ya untuk melanjutkan

**Yang harus dilakukan**

1. Baca teksnya. Jawab `ya` hanya sesudah memeriksa yang diminta teks itu (untuk bekas master yang kuncinya diklaim kandidat: [Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)); jawaban lain membatalkan dan peran tidak diubah.
2. Sesudah `ya`, bila MySQL server ini masih baca-saja dan server ini memang akan dipakai aplikasi sebagai master: pastikan dulu master lain tidak lagi dipakai (untuk bekas master yang kuncinya diklaim kandidat: [Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis) lagi), baru jalankan `sudo dbpanel agent unlock-master` ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)). Perintah itu bisa langsung membuka MySQL tanpa bertanya. Atau ulangi langkah itu dari panel.

**Artinya.** Perintah `sudo dbpanel agent set-role master` menyebut akibatnya sebelum menjadikan server ini master, lalu bertanya. Ia tidak menghentikan replikasi.

<details>
<summary>Teks lengkap di layar</summary>

**Pertanyaan `set-role master` di terminal.** Sebelum bertanya "Ketik ya untuk melanjutkan, atau apa
saja untuk membatalkan:", perintah ini mencetak teks di bawah. Bekas replika: "Server ini bekas
replika (`<sebab>`): datanya salinan master lain. Setelah perintah ini: server ini dipin sebagai
master dan panel boleh membukanya untuk ditulis. Bila master lama itu masih dipakai aplikasi, Anda
akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi.
Lanjutkan hanya bila master lama itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah
sebagai server mandiri. Perintah ini tidak menghentikan replikasi.". Bekas master yang digantikan server lain dan tidak pernah dibangun ulang: "Server ini bekas master; sesudah itu server `<alamat master baru>` menjadi master. Keduanya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data salah satunya, dan jangan membuka server ini untuk ditulis, sebelum data keduanya diperiksa. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server `<alamat master baru>` masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila server `<alamat master baru>` tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.". Bila catatannya tidak menyebut yang mana: "Agent tidak bisa memastikan server ini bekas replika atau bekas master: catatannya (sumber `<alamat sumber>`) tidak menyebutnya. Bila bekas master, server ini dan master penggantinya mungkin masing-masing memuat data yang tidak ada di yang lain: jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum data kedua server diperiksa. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.". Pada kedua teks itu, bila MySQL tidak bisa dibuka atau dibaca, ditambah: "MySQL di server ini tidak bisa diperiksa (`<galat>`).". Bila MySQL tidak bisa dibuka
atau dibaca, teksnya diawali "Agent tidak bisa memastikan server ini bukan bekas replika
(`<sebab>`). Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk
ditulis. Bila master lama itu masih dipakai aplikasi, Anda akan punya dua server yang menerima
tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila master lama itu tidak
lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak
menghentikan replikasi."; bila MySQL tidak bisa dibuka, sebabnya memuat "MySQL tidak bisa dibuka:
`<galat>`". Bila yang ditemukan hanya pengaturan replikasi, sebabnya "replikasi masih dikonfigurasi
di server ini" dan ditambah: "Replikasi masih dikonfigurasi di server ini. Sesudah perintah ini
panel boleh membuka server ini untuk ditulis walau replikasi masih dikonfigurasi; tulisan dari
aplikasi dan dari master lama lalu bercampur. Hentikan dulu replikasinya (STOP REPLICA; RESET
REPLICA ALL; sebagai root MySQL) kecuali Anda tahu mengapa tidak.". Bila pengaturan replikasi masih ada tetapi tidak ada bukti bahwa datanya salinan, pertanyaannya (disusul kalimat tentang replikasi di atas): "Replikasi masih dikonfigurasi di server ini, tetapi agent tidak bisa memastikan datanya hanya salinan: replikasi bisa diatur juga di bekas master, yang bisa memuat data yang tidak ada di server lain. Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.". Bila tidak ada catatan dan tidak ada sumber yang dipin, tetapi MySQL baca-saja dan memuat transaksi dari server lain, pertanyaannya: "Agent tidak bisa memastikan data server ini hanya salinan: MySQL baca-saja dan memuat transaksi dari server lain, tetapi bekas master pun bisa begitu, dan bekas master bisa memuat data yang tidak ada di server lain. Jangan membuang data server ini, dan jangan membukanya untuk ditulis, sebelum datanya dibandingkan dengan data server lain itu. Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila server lain itu masih dipakai aplikasi, Anda akan punya dua server yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi. Lanjutkan hanya bila server lain itu tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri. Perintah ini tidak menghentikan replikasi.". Bila kunci promote server ini
pernah diklaim kandidat lalu dilepas root: "Kunci promote server ini pernah diklaim kandidat dengan
server_uuid `<server_uuid kandidat>`, lalu dilepas root; kandidat itu mungkin sudah menjadi master.
Setelah perintah ini: server ini dipin sebagai master dan panel boleh membukanya untuk ditulis. Bila
server dengan server_uuid `<server_uuid kandidat>` bisa ditulis, Anda akan punya dua master dan
datanya bercabang tanpa bisa disatukan lagi. Sebelum itu, masuklah sendiri ke setiap server yang
mungkin menjadi kandidat, hentikan agent di sana (sudo systemctl stop dbpanel-agent), lalu jalankan
SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan lanjutkan bila ada
server dengan server_uuid `<server_uuid kandidat>` yang menjawab 0 di salah satu angka, atau yang
tidak bisa Anda periksa dan tidak bisa Anda pastikan mati. Sesudah server ini dibuka atau Anda
memutuskan tidak membukanya, nyalakan lagi agent yang Anda hentikan (sudo systemctl start
dbpanel-agent).". Bila server ini juga pernah menjadi replika, ditambah: "Server ini juga tercatat
sebagai replika `<alamat sumber>`. Bila server itu masih dipakai aplikasi, Anda juga akan punya dua
server yang menerima tulisan. Jangan lanjutkan sebelum memastikan `<alamat sumber>` tidak lagi
dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri.". Master lain yang pernah diikuti server ini (sumber yang dipin sebelum `set-role unassigned`, `set-source` atau karantina) disebut dengan kalimat yang sama, dipisah kata "dan". Bila server ini tidak terbukti pernah menjadi replika server itu, kalimatnya: "Server ini juga tercatat dengan sumber `<alamat sumber>`. Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. Jangan lanjutkan sebelum memastikan `<alamat sumber>` tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri." Bila pin sumber yang dilepas tidak terbaca, ditambah: "Server ini juga pernah dipin mengikuti server lain yang alamatnya tidak terbaca. Bila server itu masih dipakai aplikasi, Anda juga akan punya dua server yang menerima tulisan. Jangan lanjutkan sebelum memastikan semua master yang pernah diikuti server ini tidak lagi dipakai aplikasi, atau server ini sengaja dipisah sebagai server mandiri." `set-role unassigned` dan `set-source` mencatat sumber lama sebelum melepasnya; bila tidak bisa, perintah berhenti: "sumber yang dipin sekarang (`<alamat sumber>`) tidak bisa dicatat ke `<berkas>` (`<galat>`), jadi pin server ini tidak diubah. Perbaiki sebabnya, lalu jalankan perintah ini lagi. Bila isi berkas itu rusak: salin dulu alamat dan server_uuid yang masih terbaca di dalamnya (server itu tidak boleh masih dipakai aplikasi bila server ini kelak dijadikan master), jalankan sudo mv `<berkas>` `<berkas>`.rusak, lalu ulangi perintah ini". Bila sumber yang dipin masih menjawab di port MySQL, dicetak lebih dulu:
"Perhatian: master lama `<alamat sumber>` masih menjawab di port MySQL saat ini diperiksa. Pastikan
aplikasi tidak lagi menulis ke sana sebelum menjawab ya.". Bila server itu tidak terbukti pernah menjadi master server ini: "Perhatian: server `<alamat sumber>` masih menjawab di port MySQL saat ini diperiksa. Pastikan aplikasi tidak lagi menulis ke sana sebelum menjawab ya.". Jawab `ya` hanya sesudah memeriksa yang
diminta teks itu. Sesudah `ya`, bila server itu memang akan dipakai aplikasi, buka dengan `sudo
dbpanel agent unlock-master`.

</details>

###### Kandidat promote mungkin sudah membuka tulis (pertanyaan unlock-master)

**Yang harus dilakukan**

1. Periksa dulu ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)).
2. Jawab `ya` hanya bila terbukti aman; jawaban lain membatalkan dan tidak mengubah apa pun.
3. Sesudah `ya`, di master: perintah mengganti tanda kunci lebih dulu dan menunggu tanda klaim bebas; bila salah satu tidak bisa, ia berhenti, atau (tanpa `--ya`) menawarkan jalan terakhir dengan pertanyaannya sendiri. Di server yang bukan master: ia hanya menghapus yang disebut di pertanyaannya (berkas kunci, catatan atau tanda kandidat); MySQL server ini tidak dibuka.

**Artinya.** Bila server kandidat sudah bisa ditulis dan server ini (master) dibuka juga, Anda punya dua master yang menerima tulisan. Di server yang bukan master perintah ini tidak membuka MySQL.

<details>
<summary>Teks lengkap di layar</summary>

Kandidat mungkin sudah membuka tulis. Dicetak sebelum pertanyaan: "Kandidat promote dengan
server_uuid `<server_uuid>` mungkin sudah membuka tulis (`<sebab>`). Bila server itu sudah bisa
ditulis, jangan buka server ini: Anda akan punya dua master yang menerima tulisan. Alamat yang
disebut panel (`<alamat dari panel>`) belum tentu benar. Server yang pernah dicatat agent server ini
sebagai replikanya: `<daftar replika>`. Masuklah sendiri (bukan lewat alamat dari panel) ke setiap
server yang mungkin menjadi kandidat dan periksa hostname. Di setiap server dengan server_uuid
`<server_uuid>`, hentikan dulu agentnya (sudo systemctl stop dbpanel-agent), lalu jalankan: SELECT
@@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan buka server ini bila ada
server dengan server_uuid itu yang menjawab 0 di salah satu angka. Satu server yang menjawab 1 1
belum membuktikan apa pun. Server yang tidak bisa Anda masuki: jawab ya hanya bila Anda bisa
memastikan (lewat konsol atau penyedia mesinnya) bahwa server itu mati atau agentnya berhenti.
Sesudah ya, perintah ini mengganti tanda kunci lebih dulu dan menunggu tanda klaim bebas; bila salah
satu tidak bisa, ia berhenti, atau (tanpa --ya) menawarkan jalan terakhir dengan pertanyaannya
sendiri. Sesudah server ini dibuka atau Anda memutuskan tidak membukanya, nyalakan lagi agent yang
Anda hentikan (sudo systemctl start dbpanel-agent)." Sebab di dalam kurung salah satu dari "diklaim
sambungan `<id sambungan>` pada `<waktu>`"; "klaim dipegang sambungan id `<id sambungan>` dari
`<asal sambungan>`"; "sesi sewa terputus"; "agent menyala ulang"; "kunci dipasang agent versi lama";
"berkas kunci promote tidak bisa dibaca (`<galat>`), jadi tidak diketahui apakah kunci ini sudah
diklaim kandidat". Daftar replika yang kosong tertulis `tidak ada`. Di server yang bukan master,
kalimat terakhir diganti: "Sesudah ya, perintah ini hanya menghapus berkas kunci; MySQL server ini
tidak dibuka dan tidak diubah, termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap
menuntut tanda itu diganti lebih dulu. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda
hentikan (sudo systemctl start dbpanel-agent)." Sesudahnya, di server yang bukan master: "Sesudah
ya, perintah ini hanya menghapus catatan itu; MySQL server ini tidak dibuka dan tidak diubah.
Sesudah catatan dihapus, server ini bisa dibuka dari panel menurut aturan yang biasa. Sesudah
perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)."
Bila catatan kandidat ikut berdiri: "Sesudah ya pada setiap pertanyaan berikut, perintah ini hanya
menghapus catatan itu dan berkas kunci promote; MySQL server ini tidak dibuka dan tidak diubah,
termasuk tanda kunci di dalamnya. Membuka server ini kelak tetap menuntut tanda itu diganti lebih
dulu. Sesudah perintah ini selesai, nyalakan lagi agent yang Anda hentikan (sudo systemctl start
dbpanel-agent).". Bila daftar replika itu tidak bisa dibaca, tertulis `tidak bisa dibaca (<galat>)`.
Bila berkas kunci promote tidak ada atau tidak bisa dibaca, alamat dari panel tertulis `tidak ada
(berkas kunci tidak ada)` atau `tidak ada (berkas kunci tidak bisa dibaca)`.

</details>

###### Berkas kunci promote di server ini tidak bisa dibaca

**Yang harus dilakukan**

1. Masuklah sendiri ke setiap replika lama, hentikan agentnya (`sudo systemctl stop dbpanel-agent`), lalu jalankan `SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only;`
2. Jangan buka server ini bila salah satunya menjawab 0.
3. Perintah `sudo dbpanel agent unlock-master` yang menampilkan teks ini lalu bertanya: ketik `ya` hanya bila tidak ada yang menjawab 0 dan setiap server yang tidak bisa Anda masuki terbukti mati atau agentnya berhenti; jawaban lain membatalkan ([perintah ini](#perintah-sudo-dbpanel-agent-unlock-master)).
4. Sesudah selesai, nyalakan lagi agent di setiap server yang agentnya Anda hentikan: `sudo systemctl start dbpanel-agent`.

**Artinya.** Agent tidak tahu kandidat mana yang mungkin sudah membuka tulis. Bila ada replika lamanya yang sekarang bisa ditulis, Anda akan punya dua master.

<details>
<summary>Teks lengkap di layar</summary>

Berkas kunci promote tidak bisa dibaca dan tanda kunci tidak menyebut kandidat: "Berkas kunci
promote di server ini tidak bisa dibaca (`<galat>`), jadi agent tidak tahu kandidat mana yang
mungkin sudah membuka tulis. Jangan buka server ini bila ada replika lamanya yang sekarang bisa
ditulis: Anda akan punya dua master yang menerima tulisan. Masuklah sendiri ke setiap replika lama,
hentikan agentnya (sudo systemctl stop dbpanel-agent), lalu jalankan SELECT @@GLOBAL.server_uuid,
@@GLOBAL.read_only, @@GLOBAL.super_read_only; Jangan buka server ini bila salah satunya menjawab 0.
Sesudah server ini dibuka atau Anda memutuskan tidak membukanya, nyalakan lagi agent yang Anda
hentikan (sudo systemctl start dbpanel-agent)."

</details>

###### Tanda kunci promote tidak bisa diganti, jadi server ini tidak dibuka

**Yang harus dilakukan**

1. Perbaiki sebab yang disebut, lalu jalankan perintah itu lagi.
2. Bila kunci backup dipegang: tunggu sampai sambungan itu selesai (misalnya cadangan) atau putuskan dengan `KILL <id>;` sebagai root MySQL di server ini.
3. Bila teksnya menyebut batas waktu: jalankan lagi; bila berulang, lihat sambungan yang lama berjalan (`SHOW PROCESSLIST;` sebagai root MySQL di server ini).
4. Bila teksnya menyebut hak yang aneh pada `dbpanel_cek`: hapus hak itu
   sebagai root MySQL dengan perintah
   `REVOKE ALL ON ... FROM 'dbpanel_cek'@'%';` yang tertulis di teks itu;
   salin persis, termasuk tanda kutip terbalik di sekitar nama database atau
   objek, lalu jalankan `unlock-master` lagi.
5. Bila sebabnya tidak bisa diperbaiki: jalankan perintah itu tanpa `--ya`; ia menawarkan jalan terakhir "buka paksa" ([JALAN TERAKHIR](#jalan-terakhir-buka-paksa)).

**Artinya.** Selama tanda kunci lama masih ada, kandidat yang membaca tanda itu masih bisa membuka tulis, jadi server ini tidak dibuka.

<details>
<summary>Teks lengkap di layar</summary>

Tanda kunci promote tidak bisa diganti, jadi server tidak dibuka: "tanda kunci promote di MySQL
server ini tidak bisa diganti (`<galat>`), jadi server ini tidak dibuka: kandidat yang membaca tanda
lama masih bisa membuka tulis. Perbaiki sebabnya, lalu jalankan perintah ini lagi. Bila sebabnya
tidak bisa diperbaiki (misalnya sambungan lain terus memegang kunci backup), jalankan perintah ini
tanpa --ya: ia menawarkan jalan terakhir "buka paksa" dengan syaratnya" Bila kunci backup dipegang,
ditambah: "Yang menahan: kunci backup dipegang sambungan id `<id sambungan>` (`<akun>`); kunci
baca-saja server ini tidak diturunkan. Tunggu sampai sambungan itu selesai (misalnya cadangan) lalu
jalankan perintah ini lagi, atau putuskan sambungan itu (KILL `<id sambungan>`; sebagai root MySQL
di server ini)." Bila sebabnya batas waktu tanpa pemegang kunci backup yang terlihat, kalimat
"Perbaiki sebabnya, lalu jalankan perintah ini lagi." diganti: "Sambungan lain sedang memakai tabel
akun MySQL; jalankan perintah ini lagi. Bila ini berulang, lihat sambungan yang lama berjalan (SHOW
PROCESSLIST; sebagai root MySQL di server ini)." Bila sebabnya hak yang aneh pada `dbpanel_cek` di
sebuah database, ditambah: "Hapus hak itu sebagai root MySQL: REVOKE ALL ON `<database>`.* FROM
'dbpanel_cek'@'%';"; bila hak itu pada objek di dalam database: "Hapus hak itu sebagai root MySQL:
REVOKE ALL ON `<objek>` FROM 'dbpanel_cek'@'%';"; bila nama di hak itu tidak
biasa: "Hak itu memakai nama yang tidak biasa, jadi perintah pencabutannya
tidak ditulis di sini: jangan
menyalin nama itu dari pesan ini. Lihat hak itu sebagai root MySQL dengan SHOW GRANTS FOR
'dbpanel_cek'@'%'; lalu cabut sendiri hak yang memuat dbp- dengan REVOKE. Bila ragu, hubungi
administrator MySQL." Perintah SQL di teks itu dijalankan sebagai root
MySQL di server ini; lalu jalankan `unlock-master` lagi.

</details>

###### Server ini tidak dibuka: tanda klaim promote dipegang sambungan id …

Dikenali dari "server ini tidak dibuka: tanda klaim promote di MySQL server ini dipegang sambungan id" pada perintah `sudo dbpanel agent unlock-master`.

**Yang harus dilakukan**

1. Bila teksnya memuat "Tanda kunci sudah diganti": jalankan perintah itu lagi; kandidat yang masih berjalan batal dalam beberapa detik karena tanda kunci sudah diganti.
2. Bila tanda tetap dipegang: putuskan sambungan itu (`KILL <id>;` sebagai root MySQL di server ini) hanya bila host yang disebut bukan server kandidat (server dengan server_uuid yang disebut), atau bila agent di server kandidat sudah dihentikan (`sudo systemctl stop dbpanel-agent`) atau server kandidat dipastikan mati; lalu jalankan perintah lagi. Sesudah selesai, nyalakan lagi agent yang Anda hentikan: `sudo systemctl start dbpanel-agent`.
3. Bila sambungan itu muncul lagi atau tanda klaim tetap tidak bisa dipastikan bebas: jalankan perintah tanpa `--ya`; ia menawarkan jalan terakhir "buka paksa" ([JALAN TERAKHIR](#jalan-terakhir-buka-paksa)).
4. Bila "MySQL server ini tidak bisa dihubungi": nyalakan atau perbaiki MySQL, lalu jalankan perintah itu lagi.
5. Bila teksnya "tidak bisa dipastikan bebas atau milik sambungan yang tertulis di atas" (sesudah buka paksa): jalankan perintah itu lagi tanpa `--ya`, sesudah memastikan langkah 1 sampai 3 di [JALAN TERAKHIR](#jalan-terakhir-buka-paksa).

**Artinya.** Itu bisa kandidat yang sedang membuka tulis.

<details>
<summary>Teks lengkap di layar</summary>

Tanda klaim dipegang sesudah tanda kunci diganti: "server ini tidak dibuka: tanda klaim promote di
MySQL server ini dipegang sambungan id `<id sambungan>` dari `<asal sambungan>`. Itu bisa kandidat
yang sedang membuka tulis. Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal
dalam beberapa detik; jalankan perintah ini lagi. Bila tanda tetap dipegang: putuskan sambungan itu
(KILL `<id sambungan>`; sebagai root MySQL di server ini) hanya bila host `<host>` bukan server
dengan server_uuid `<server_uuid>`, atau bila agent di server itu sudah dihentikan (sudo systemctl
stop dbpanel-agent) atau server itu dipastikan mati; lalu jalankan perintah ini lagi. Bila sambungan
itu muncul lagi sesudah diputus, jalankan perintah ini tanpa --ya: ia menawarkan jalan terakhir
"buka paksa" dengan syaratnya. Sesudah server ini dibuka atau Anda memutuskan tidak membukanya,
nyalakan lagi agent yang Anda hentikan (sudo systemctl start dbpanel-agent)" Bila tanda klaim tidak
bisa dipastikan bebas: "server ini tidak dibuka: tanda klaim promote di MySQL server ini tidak bisa
dipastikan bebas (`<galat>`). Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan
batal dalam beberapa detik; jalankan perintah ini lagi. Bila ini bertahan, jalankan perintah ini
tanpa --ya: ia menawarkan jalan terakhir "buka paksa" dengan syaratnya" Sesudah buka paksa: "server
ini tidak dibuka: tanda klaim promote di MySQL server ini tidak bisa dipastikan bebas atau milik
sambungan yang tertulis di atas (`<galat>`). Jalankan perintah ini lagi tanpa --ya, sesudah
memastikan langkah 1 sampai 3 dari teks JALAN TERAKHIR di atas" Kalimat tanda kunci diganti di atas,
bila ditampilkan sendiri: "Tanda kunci sudah diganti, jadi kandidat yang masih berjalan akan batal
dalam beberapa detik; jalankan perintah ini lagi." Tanda klaim tidak bisa dibaca: "tanda klaim tidak
bisa dibaca (`<galat>`)". MySQL tidak bisa dihubungi: "MySQL server ini tidak bisa dihubungi
(`<galat>`), jadi tanda kunci promote di sana tidak bisa dibaca dan tidak ada yang dibuka. Nyalakan
atau perbaiki MySQL, lalu jalankan lagi: sudo dbpanel agent unlock-master". Berkas kunci sedang
dipakai atau tidak bisa dibuka: "berkas kunci promote di server ini tidak bisa diambil untuk dipakai
(`<galat>`), jadi perintah ini berhenti tanpa membuka MySQL server ini dan tanpa menghapus berkas
kunci. Agent mungkin sedang memakainya: tunggu dua menit, lalu jalankan lagi di server ini: sudo
dbpanel agent unlock-master. Bila pesan ini tetap muncul, periksa sistem berkas direktori agent
`<direktori agent>` (terpasang hanya-baca atau disk penuh), perbaiki, lalu jalankan perintah itu
lagi".

</details>

###### JALAN TERAKHIR: buka paksa

**Yang harus dilakukan**: Hanya bila tidak ada jalan lain. Sebelum mengetik apa pun:

1. Di SETIAP server kandidat (server yang mungkin membawa server_uuid yang disebut): hentikan agentnya (`sudo systemctl stop dbpanel-agent`), atau pastikan server itu mati.
2. Di setiap server kandidat itu yang masih menyala: jalankan `SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only;` dan pastikan yang ber-server_uuid itu menjawab 1 1.
3. Baru sesudah itu ketik `buka paksa`. Tekan Enter untuk berhenti.
4. Sesudah selesai (dibuka atau tidak), nyalakan lagi agent di setiap server kandidat yang agentnya Anda hentikan: `sudo systemctl start dbpanel-agent`.

**Artinya.** Server dibuka tanpa mengganti tanda kunci promote dan tanpa menunggu tanda klaim bebas. Bila langkah 1 dilewati, kandidat yang masih berjalan bisa membuka tulis bersamaan dengan server ini dan datanya bercabang. Sesudah dibuka, agent terus mencoba mengganti tanda kunci lama setiap 30 detik; selama itu server ini tidak bisa dikunci lagi.

<details>
<summary>Teks lengkap di layar</summary>

Jalan terakhir, hanya tanpa `--ya`; ketik `buka paksa` atau Enter untuk berhenti: "JALAN TERAKHIR:
buka paksa. Server ini bisa dibuka tanpa mengganti tanda kunci promote dan tanpa menunggu tanda
klaim bebas. Yang menahan sekarang: `<yang menahan>`. Sebelum mengetik apa pun: 1. Di SETIAP server
yang mungkin membawa server_uuid `<server_uuid>`, hentikan agentnya (sudo systemctl stop
dbpanel-agent), atau pastikan server itu mati. 2. Di setiap server itu yang masih menyala, jalankan
SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only; dan pastikan yang
ber-server_uuid `<server_uuid>` menjawab 1 1. 3. Baru sesudah itu ketik buka paksa. Bila Anda
melewati langkah 1, server kandidat yang masih berjalan bisa membuka tulis bersamaan dengan server
ini, dan Anda akan punya dua master yang datanya bercabang. Saat membuka, perintah ini memegang
tanda klaim sendiri, dan berhenti bila tanda itu kini dipegang sambungan lain dari yang tertulis di
atas. Sesudah dibuka: agent server ini terus mencoba mengganti tanda kunci lama setiap 30 detik
sampai berhasil; selama itu server ini tidak bisa dikunci lagi, dan kandidat yang agentnya menyala
lagi menolak membuka karena server ini bisa ditulis. Bila MySQL server ini menyala ulang sebelum
tanda itu diganti, agent bisa menguncinya baca-saja lagi; bila itu terjadi, jalankan perintah ini
lagi. Sesudah server ini dibuka atau Anda memutuskan tidak membukanya, nyalakan lagi agent yang Anda
hentikan (sudo systemctl start dbpanel-agent). Ketik buka paksa untuk melanjutkan, atau tekan Enter
untuk berhenti:" Yang menahan, satu atau dua baris: "tanda klaim dipegang sambungan id `<id
sambungan>` (`<akun>`)"; "tanda kunci tidak bisa diganti (`<galat>`); kunci backup dipegang
sambungan id `<id sambungan>` (`<akun>`)"; "kunci baca-saja penuh belum terpasang lagi sesudah 60
detik". Sesudah dibuka dengan jalan ini: "Perhatian: server ini dibuka dengan buka paksa tanpa
mengganti tanda kunci promote. Bila tanda kunci lama masih ada di MySQL-nya, agent server ini (bila
berjalan) mencoba menggantinya setiap 30 detik dan mencatat peringatan "tanda kunci promote lama
masih ada di MySQL server ini" di log dan status; selama itu server ini tidak bisa dikunci lagi.
Bila MySQL server ini menyala ulang sebelum tanda itu diganti, agent bisa menguncinya baca-saja
lagi; bila itu terjadi, jalankan perintah ini lagi." Bila pembukaan itu tidak bisa dicatat: "MySQL
server ini sudah bisa ditulis, tetapi pembukaan paksa ini tidak bisa dicatat di daftar tanda kunci
promote di direktori agent `<direktori agent>` (`<galat>`), jadi agent bisa mengunci server ini
baca-saja lagi dalam sekitar 30 detik. Perbaiki sebabnya, lalu jalankan lagi di server ini: sudo
dbpanel agent unlock-master"

</details>

###### Tidak ada berkas kunci promote, tetapi MySQL masih memuat tanda kunci lama

**Yang harus dilakukan**

1. Periksa dulu ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)); ketik `ya` hanya bila aman, jawaban lain tidak mengubah apa pun.
2. Bila perintah berhenti sesudah `ya`, atau catatan atau tanda kandidat tidak bisa dihapus sesudah server dibuka: perbaiki sebabnya lalu jalankan perintah itu lagi.

**Artinya.** Perintah mengganti tanda kunci promote di MySQL lebih dulu, lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau replika mana pun. Bila perintah berhenti sesudah `ya` sebelum selesai, catatan kandidat bisa tertinggal: selama catatan itu ada, agent mengunci server ini baca-saja dalam sekitar 30 detik, juga bila sekarang bisa ditulis; panel tidak bisa membukanya, dan promote terencana dan `lock-master` ditolak. Bila yang tertinggal hanya tanda kandidat, hal yang sama terjadi begitu MySQL server ini dikunci lagi atau menyala ulang.

<details>
<summary>Teks lengkap di layar</summary>

Server tanpa berkas kunci tetapi MySQL-nya masih memuat tanda kunci lama: "Server ini tidak punya
berkas kunci promote, tetapi MySQL-nya masih memuat tanda kunci promote lama. Perintah ini mengganti
tanda itu lebih dulu, lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau
replika mana pun; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa
ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan:" Bila agent mencatat kandidat
yang mungkin sudah membuka tulis: "Agent server ini mencatat bahwa kandidat dengan server_uuid
`<server_uuid>` mungkin sudah membuka tulis. Perintah ini mengganti tanda kunci promote di MySQL-nya
bila masih ada, lalu membuka MySQL server ini untuk ditulis tanpa memeriksa kandidat atau replika
mana pun; bila server itu sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Bila
perintah ini berhenti sesudah ya sebelum selesai, catatan itu bisa tetap ada; selama catatan itu
ada, agent (bila berjalan) mengunci MySQL server ini baca-saja, juga bila sekarang bisa ditulis, dan
jalan keluarnya menjalankan perintah ini lagi. Ketik ya untuk melanjutkan, atau apa saja untuk
membatalkan:" Sesudah dibuka, catatan tidak bisa dihapus: "MySQL server ini sudah bisa ditulis,
tetapi catatan kandidat promote di server ini tidak bisa dihapus (`<galat>`). Selama catatan itu
ada, agent server ini (bila berjalan) mengunci MySQL server ini baca-saja lagi dalam sekitar 30
detik, server ini tidak bisa dibuka dari panel, dan promote terencana dan lock-master ditolak.
Perbaiki sebabnya lalu jalankan perintah ini lagi." dengan sebab "MySQL terbaca baca-saja lagi
sebelum catatan dihapus (read_only `<read_only>`, super_read_only `<super_read_only>`)". Bila
perintah berhenti sesudah ya dan catatan itu ada: "Di server ini tersimpan catatan bahwa kandidat
promote dengan server_uuid `<server_uuid>` mungkin sudah membuka tulis. Selama catatan itu ada,
agent server ini (bila berjalan) menjaga MySQL server ini baca-saja: bila sekarang bisa ditulis,
agent menguncinya dalam sekitar 30 detik; panel tidak bisa membukanya. Bila server dengan
server_uuid itu bisa ditulis, server itu kini master: jangan buka server ini. Bila Anda sudah
memastikan server itu tidak bisa ditulis, jalankan lagi di server ini: sudo dbpanel agent
unlock-master". Bila tidak ada catatan dan yang tidak bisa dihapus adalah tanda di daftar tanda
kunci promote: "MySQL server ini sudah bisa ditulis, tetapi tanda kandidat promote di daftar tanda
kunci promote server ini tidak bisa dihapus (`<galat>`). Perbaiki sebabnya lalu jalankan perintah
ini lagi. Bila MySQL server ini dikunci lagi atau menyala ulang selama tanda itu ada, agent
menganggap kandidat itu mungkin sudah membuka tulis: ia menjaga MySQL server ini baca-saja, dan
server ini tidak bisa dibuka dari panel." dengan sebab "MySQL terbaca baca-saja lagi sebelum tanda
itu dihapus (read_only `<read_only>`, super_read_only `<super_read_only>`)".

</details>

###### Server ini dipin sebagai … dan memegang catatan kandidat

**Yang harus dilakukan**

1. Periksa dulu apakah server kandidat (server dengan server_uuid yang disebut) bisa ditulis ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)). Bila bisa, jangan jadikan server ini master lagi.
2. Ketik `ya` hanya bila langkah 1 membuktikan server kandidat tidak bisa ditulis; bila bisa ditulis, jawab apa saja selain `ya`: tidak ada yang diubah, dan catatan atau tanda itu tetap mencegah server ini dibuka dari panel.

**Artinya.** Di server yang bukan master dan memegang catatan kandidat (atau "menyimpan tanda"), perintah ini hanya menghapus catatan atau tanda itu (dan berkas kunci promote bila pertanyaannya menyebut itu); MySQL server ini tidak dibuka. Catatan yang sudah dihapus tidak menghalangi membuka server ini dari panel menurut aturan biasa; karena itu hapus hanya bila kandidat terbukti tidak bisa ditulis.

<details>
<summary>Teks lengkap di layar</summary>

Server yang bukan master dengan catatan kandidat: "Server ini dipin sebagai `<peran>` dan memegang
catatan bahwa kandidat dengan server_uuid `<server_uuid>` mungkin sudah membuka tulis saat server
ini masih master. Perintah ini hanya menghapus catatan itu dan tidak membuka MySQL server ini; bila
server dengan server_uuid itu bisa ditulis, server itu kini master: jangan jadikan server ini master
lagi. Ketik ya untuk menghapus catatan, atau apa saja untuk membatalkan:" Peran itu tertulis "dipin
sebagai `<peran>`" atau "tidak dipin ke peran apa pun". Bila berkas kunci promote ikut berdiri:
"Server ini dipin sebagai `<peran>` dan memegang catatan bahwa kandidat dengan server_uuid
`<server_uuid>` mungkin sudah membuka tulis saat server ini masih master. Sesudah ya di sini dan di
pertanyaan berikutnya, perintah ini menghapus catatan itu dan berkas kunci promote server ini; MySQL
server ini tidak dibuka. Bila server dengan server_uuid itu bisa ditulis, server itu kini master:
jangan jadikan server ini master lagi. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan:"
Hasilnya: "Catatan kandidat promote dihapus. MySQL server ini tidak diubah." atau "Catatan kandidat
promote di server ini tidak bisa dihapus (`<galat>`). Perbaiki sebabnya lalu jalankan perintah ini
lagi.". Catatan yang sudah dihapus tidak menghalangi membuka server itu dari panel menurut aturan
biasa. Bila server_uuid itu baru ada di daftar tanda kunci promote (belum di catatan), pertanyaan
dan teks di atas memakai "menyimpan tanda bahwa kandidat" di tempat "memegang catatan bahwa
kandidat", "menghapus tanda itu" di tempat "menghapus catatan itu", "Sesudah tanda itu dihapus" di
tempat "Sesudah catatan dihapus", "Ketik ya untuk menghapus tanda itu," di tempat "Ketik ya untuk
menghapus catatan,", "Tanda kandidat promote" di tempat "Catatan kandidat promote", dan "hanya
menghapus tanda ini" di tempat "hanya menghapus catatan ini".

</details>

##### Langkah yang dipakai berulang

###### Memeriksa apakah server kandidat bisa ditulis

**Yang harus dilakukan**: Kandidat adalah replika yang dipilih menjadi master baru. Sebelum membuka server yang sedang Anda perbaiki, pastikan kandidat itu tidak bisa ditulis:

1. Masuklah sendiri ke setiap server yang mungkin menjadi kandidat, bukan lewat alamat yang disebut panel (alamat itu belum tentu benar), dan periksa hostname.
2. Di setiap server dengan server_uuid yang disebut (bila tidak ada yang disebut: di setiap replika dan bekas replika server yang sedang Anda perbaiki), hentikan dulu agentnya (`sudo systemctl stop dbpanel-agent`), atau pastikan server itu mati.
3. Di MySQL server itu jalankan `SELECT @@GLOBAL.server_uuid, @@GLOBAL.read_only, @@GLOBAL.super_read_only;`
4. Jangan buka server yang sedang Anda perbaiki bila ada server dari langkah 2 yang menjawab 0 di salah satu angka. Satu server yang menjawab 1 1 belum membuktikan apa pun.
5. Server yang tidak bisa Anda masuki: lanjutkan hanya bila Anda bisa memastikan (lewat konsol atau penyedia mesinnya) bahwa server itu mati atau agentnya berhenti.
6. Sesudah selesai (server yang Anda perbaiki sudah dibuka atau tidak jadi dibuka), nyalakan lagi agent di setiap server yang agentnya Anda hentikan: `sudo systemctl start dbpanel-agent`.

**Artinya.** Bila server kandidat ternyata bisa ditulis dan server yang diperbaiki dibuka juga, Anda punya dua master yang menerima tulisan, dan datanya bercabang tanpa bisa disatukan lagi.

###### Perintah sudo dbpanel agent unlock-master

**Peringatan.** Perintah ini tidak selalu bertanya sebelum membuka MySQL, jadi periksa dulu, baru jalankan. Bila ia bertanya, sebelum Anda menjawab `ya` tidak ada yang diubah: jawaban lain membiarkan server itu persis seperti sebelumnya. Sesudah `ya`, bila perintah berhenti sebelum selesai, server itu bisa memegang catatan kandidat; agent lalu mengunci server itu baca-saja, juga master yang sedang dipakai aplikasi, sampai perintah ini dijalankan lagi dan berhasil.

**Yang harus dilakukan**: Jalankan di server yang disebut di langkah yang mengirim Anda ke sini (server yang menampilkan pesan, atau master lama), bukan di panel dan bukan di server kandidat:

1. Periksa dulu ([Memeriksa server kandidat](#memeriksa-apakah-server-kandidat-bisa-ditulis)). Bila ada kandidat yang bisa ditulis, jangan jalankan perintah ini.
2. Jalankan `sudo dbpanel agent unlock-master`. Bila ia bertanya, cocokkan server yang ia sebut dengan yang sudah Anda periksa; yang belum, periksa sekarang selagi pertanyaan menunggu. Ketik `ya` hanya bila semuanya terbukti aman; jawaban lain membatalkan dan tidak mengubah apa pun.
3. Bila ia bertanya tentang tanda "sedang membuka kunci" yang dipegang sambungan lain: tekan Enter (membatalkan) dan jalankan lagi sebentar lagi. Bila terus begitu, lihat [Master terkunci padahal tidak ada promote](#master-terkunci-padahal-tidak-ada-promote) langkah 6.
4. Bila perintah berhenti dengan salah satu teks di daftar ini, perbaiki sebabnya, lalu jalankan lagi.
5. Sesudah selesai, nyalakan lagi agent di setiap server yang agentnya Anda hentikan untuk pemeriksaan: `sudo systemctl start dbpanel-agent`.

**Artinya.** Perintah ini membuka master (menurunkan kunci baca-saja) dan menghapus kunci promote, catatan dan tanda kandidat. Di server yang bukan master dan memegang catatan atau tanda kandidat, ia hanya menghapusnya (dan berkas kunci promote bila pertanyaannya menyebut itu); MySQL server itu tidak dibuka. Ia tidak memberi tahu panel; panel melihatnya dari laporan berikutnya.

<details>
<summary>Teks lengkap di layar</summary>

**Pertanyaan `sudo dbpanel agent unlock-master` di terminal.** Perintah ini membuka master
(menurunkan kunci baca-saja) dan menghapus kunci promote. Bila ia bertanya, sebelum `ya` tidak ada
yang diubah. Ia tidak memberi tahu panel; panel melihatnya dari laporan berikutnya. Bila ia
berhenti, ia mencetak teks di bawah; jalankan lagi sesudah penyebabnya diperbaiki.

</details>

###### Membuat akun admin MySQL untuk panel

**Yang harus dilakukan**: Dipakai bila agent tidak bisa masuk ke MySQL di server itu. Bila server itu dikarantina dan teksnya menyebut `reset-admin`: jalankan di server itu `sudo dbpanel agent reset-admin`, lalu ulangi langkah yang ditolak. Bila tidak:

1. Di panel: buka halaman server itu.
2. Di kartu MySQL buka **Hubungkan ulang** (bila tidak ada tombol itu, formulir **Hubungkan MySQL** sudah terbuka).
3. Isi **Pengguna MySQL** dan **Kata sandi** dengan akun admin MySQL yang bisa masuk (misalnya `panel_admin`; cara membuatnya ada di [Akun panel](#akun-panel)).
4. Tekan **Hubungkan MySQL**, lalu ulangi langkah yang ditolak.

**Artinya.** Hanya di server yang dikarantina ada jalan lain: `sudo dbpanel agent reset-admin`. Perintah itu hanya bekerja di server yang dikarantina (quarantined); di server yang berperan master, replika atau tanpa peran ia menolak dan tidak mengubah apa pun. **Hubungkan MySQL** di panel menyimpan akun admin MySQL yang bisa masuk pada peran apa pun.

##### Istilah

- **server_uuid**: pengenal unik sebuah server MySQL. Lihat dengan `SELECT @@GLOBAL.server_uuid;` di server itu.
- **read_only dan super_read_only**: dua pengaturan MySQL yang menolak tulisan. Dengan `read_only` saja, akun dengan hak SUPER (juga aplikasi yang tersambung sebagai root) masih bisa menulis; dengan `super_read_only` juga, tidak ada akun yang bisa menulis. **Baca-saja penuh** berarti keduanya ON; di pemeriksaan "1 1" artinya keduanya ON.
- **SET PERSIST**: perintah MySQL yang mengubah pengaturan dan menyimpannya supaya tetap berlaku sesudah MySQL dinyalakan ulang (tidak bila `persisted_globals_load` OFF).
- **GTID**: nomor yang diberikan MySQL pada tiap transaksi; dipakai untuk membandingkan isi dua server.
- **Tanda kunci promote (tanda kunci)**: catatan yang dipasang agent di dalam MySQL master saat master dikunci untuk promote; menyebut kandidat mana yang boleh membuka tulis sebagai master baru.
- **Daftar tanda kunci promote**: berkas di direktori agent master yang mencatat tanda kunci yang dipasang untuk kandidat (paling banyak 100). Dari daftar ini agent tahu apakah ada kandidat yang mungkin sudah membuka tulis; pesan menyebut isinya "tanda bahwa kandidat …" (tanda kandidat).
- **Daftar kunci promote yang sudah dipakai**: berkas di direktori agent server kandidat yang mencatat kunci promote yang sudah dipakai. Tanpa daftar itu agent tidak bisa memastikan sebuah kunci belum pernah dipakai; bila penuh, promote baru ke server itu ditolak.
- **Catatan kandidat**: catatan di direktori agent sebuah server bahwa kandidat promote mungkin sudah membuka tulis saat server itu masih master. Catatan berdiri sampai root menghapusnya dengan `sudo dbpanel agent unlock-master`; selama berdiri, panel tidak membuka server itu dan agent mengunci server itu baca-saja, juga bila ia master (agent memeriksanya tiap 30 detik).
- **Kunci sewa**: kunci di MySQL master yang dipegang agent master selama promote berjalan. Selama ia memegangnya, master boleh membuka dirinya sendiri; sesudah terlepas, tidak lagi.
- **Klaim (tanda klaim)**: tanda yang dipegang sambungan kandidat di MySQL master lama sesaat sebelum ia membuka tulis; ia hilang bila sambungan itu putus.
- **Kunci backup**: kunci MySQL yang dipegang alat cadangan atau clone selama menyalin (bisa juga sesi lain).
- **Dipin**: peran atau sumber yang dicatat agent di server itu sendiri, misalnya "dipin sebagai master".
- **Karantina**: keadaan server yang tidak boleh ditulis karena server lain sudah menjadi master; MySQL-nya baca-saja.
- **Kandidat**: replika yang dipilih menjadi master baru saat promote.
- **Server ini dan server kandidat**: di langkah-langkah, "server ini" ialah server yang menampilkan pesan itu (di log pekerjaan: server yang disebut pada `Pesan dari agent <server>`; di terminal: server tempat Anda menjalankan perintah); "server kandidat" ialah server dengan server_uuid yang disebut pesan.
- **Bekas replika**: server yang pernah mengikuti master lain; datanya salinan master itu.
- **Root**: akun administrator di server (perintah `sudo`); "root MySQL" berarti akun `root` di MySQL server itu.

#### Versi agent

Tertulis: "Agent di <server> versi <versi>, panel versi <versi>." atau
"Versi agent di <server> belum diketahui."

Perbaikan: "Perbarui agent di server itu (Pasang ulang agent di halaman
server), lalu muat ulang halaman ini."

#### Pin master

Tertulis: "Agent master <server> tidak melaporkan pin master (yang
dilaporkan: <pin>)." Pin yang tidak dikenal panel tertulis `tidak dikenal`,
tanpa nilai dari agent. Satu pengecualian: pada **Teruskan promote** (kotak
keputusan di halaman pekerjaan) untuk promote terencana yang perintah
promote-nya belum terkirim ke kandidat dan kunci promote-nya masih terpasang,
baris ini hijau bila agent master yang tersambung melaporkan pin
`quarantined` (master lama sudah dikarantina); pada promote yang perintahnya
sudah terkirim, pin `quarantined` tetap merah. Pin lain tetap merah.

Perbaikan: "Jalankan Siapkan master di halaman server itu. Bila baru saja
dijalankan, klik Periksa sekarang di halaman server, lalu muat ulang halaman
ini."

Atau tertulis: "Pin master belum diketahui: agent <server> sedang tidak
tersambung." atau "Pin master belum terbaca dari laporan baru (laporan
terakhir <umur>). Muat ulang halaman ini sebentar lagi." Keduanya merah:
panel membaca pin hanya dari laporan baru agent master yang tersambung, juga
sesudah panel di-restart. Kalimat "sedang tidak tersambung" tampil bila
agent master itu tidak tersambung, juga bila belum pernah mengirim laporan
(agent yang tersambung tetapi belum mengirim laporan menulis "tidak
melaporkan pin master"; perbaikannya "Siapkan master"). Bila agentnya tidak
tersambung atau laporan terakhirnya sudah lama, perbaikannya: "Pastikan agent di server itu berjalan
dan tersambung ke panel, lalu muat ulang halaman ini." Bila baris ini tetap
merah, klik **Periksa sekarang** di halaman server master, lalu muat ulang
halaman ini.

#### Jam (clock)

Tertulis: "Jam server <server> berbeda <selisih> dari jam host panel (batas
30 detik)."

Perbaikan: "Selaraskan jam server itu dan host panel dengan NTP (di server:
timedatectl set-ntp true), klik Periksa sekarang di halaman server, lalu
muat ulang halaman ini."

Perintahnya, sebagai root, di server itu dan di host panel:

```sh
timedatectl set-ntp true
```

#### Pemeriksaan sertifikat TLS

Tertulis: "Master <server> belum punya sertifikat MySQL dari panel."

Perbaikan: "Pasang sertifikat MySQL di halaman server master, lalu muat ulang
halaman ini."

Atau tertulis: "Replika <server> belum memeriksa sertifikat master." Di
belakangnya perbaikan tiap replika itu, sesuai keadaannya:

- "Buka halaman replika <server> dan tekan Perbaiki sambungan replikasi."
- "Pekerjaan di <server> belum selesai. Buka halaman Pekerjaan, selesaikan
  atau tunggu pekerjaan itu, lalu muat ulang halaman ini."
- "Replikasi di <server> sedang ditahan. Buka halaman replika itu dan ikuti
  langkah yang tertulis di sana, lalu muat ulang halaman ini."
- "Replikasi di <server> tidak mengikuti master ini. Buka halaman replika itu
  dan jalankan Resync ulang."
- "Server <server> tercatat sebagai master lama (karantina). Buka halaman
  server itu dan ikuti langkah pada kotak "Master lama" di sana. Setelah itu
  baris ini menunjukkan langkah berikutnya bila masih ada."
- "Server <server> dipin karantina di servernya, sedangkan panel mencatatnya
  sebagai replika. Untuk membatalkan karantina itu: sudo dbpanel agent
  set-role replica di server itu. Sesudahnya muat ulang halaman ini; baris ini
  menunjukkan langkah berikutnya bila masih ada."

#### Ruang disk

Tertulis: "Disk <server> terpakai <angka>% (ambang kritis <angka>%)."

Perbaikan: "Kosongkan ruang di server itu, klik Periksa sekarang di halaman
server, lalu muat ulang halaman ini."

Di belakangnya bisa tertulis: "Ambang kritis diatur <angka>%; gerbang
menilai merah mulai 95%." Kosongkan ruang sampai pemakaian disk di bawah
95%: menaikkan ambang kritis di Pengaturan tidak mengubah baris ini.

#### Akun panel

Tertulis: "Agent di <server> masuk ke MySQL sebagai root."

Perbaikan: "Buat akun MySQL khusus panel lalu hubungkan lagi (Panduan,
"Memperbaiki baris merah"). Bila akunnya sudah diganti di server, klik
Segarkan di kartu MySQL halaman server itu."

Atau tertulis (kuning): "Akun panel belum diketahui: agent <server> belum
melaporkannya."

Perbaikan: "Klik Segarkan di kartu MySQL halaman server <server>, lalu
muat ulang halaman ini." Laporan berkala agent tidak membawa akun itu, jadi
menunggu tidak menolong. Bila baris itu tidak menulis perbaikan, MySQL
server itu belum terhubung ke panel dan kartunya tidak punya tombol
**Segarkan**: isi **Hubungkan MySQL** di kartu MySQL halaman server itu,
lalu muat ulang halaman ini.

Langkah membuat akun khusus panel `panel_admin` (hak yang sama dengan
akun buatan `sudo dbpanel agent reset-admin`). Jangan memakai nama yang
diawali `dbpanel_`: awalan itu dipakai akun buatan panel.

Lihat dulu halaman server itu dan halaman **Replikasi** untuk menentukan di
mana langkahnya dikerjakan:

- Halaman server itu menampilkan kotak **Master lama (dikarantina sejak
  …)**: server itu master lama yang dikarantina. Server seperti ini tidak
  tampil di halaman **Replikasi**. Lihat akhir sub-bagian ini.
- Server itu bertanda **replika**: jangan jalankan pernyataan di bawah di
  replika itu, dan jangan pernah mematikan baca-saja (read-only) di
  replika. Replika yang ditulis langsung menjadi berbeda dari masternya dan
  harus dibangun ulang. Buka halaman replika itu. Bila **Database yang
  diikuti** tertulis "semua", kerjakan langkah 1 sampai 5 di master
  replika itu, lalu langkah 6 untuk replika ini. Bila tertulis daftar
  database (replika sebagian), akun dari master tidak sampai ke replika
  ini: panggil admin MySQL.
- Server itu bertanda **master**, atau tidak tampil di halaman
  **Replikasi** dan bukan master lama yang dikarantina: kerjakan langkah 1
  sampai 5 di server itu, lalu langkah 6 bila server itu master.

1. Masuk ke server itu, lalu masuk ke MySQL sebagai root:

   ```sh
   sudo mysql
   ```

   Bila root MySQL memakai kata sandi:

   ```sh
   mysql -u root -p
   ```

2. Periksa apakah akun itu sudah ada. Pernyataan ini hanya membaca.

   ```sql
   SELECT user, host FROM mysql.user WHERE user = 'panel_admin' AND host = 'localhost';
   ```

   - Tidak ada baris: lanjutkan ke langkah 3.
   - Ada satu baris dan sandinya Anda ketahui: lewati langkah 3 dan 4,
     lanjutkan ke langkah 5 dengan sandi itu.
   - Ada satu baris tetapi sandinya tidak diketahui: langkah 4 mengganti
     sandinya. Setiap server yang memakai akun itu lalu tidak bisa masuk ke
     MySQL sampai **Hubungkan MySQL** dijalankan lagi di sana dengan sandi
     baru: server ini dan, bila server ini master, setiap replikanya yang
     mengikuti semua database.
3. Buat sandi acak yang panjang dengan perintah ini di terminal lain.
   Bagian `-Aa1` di belakangnya membuat sandi itu selalu memuat huruf besar,
   huruf kecil, angka dan tanda baca, yang diwajibkan sebagian MySQL.
   Jangan pakai sandi yang dipakai di tempat lain.

   ```sh
   echo "$(openssl rand -base64 24)-Aa1"
   ```

4. Jalankan tiga pernyataan ini. Ganti kedua `<sandi-acak-panjang>` dengan
   sandi dari langkah 3. Pernyataan ini berlaku untuk akun baru maupun akun
   yang sudah ada; bila akun `panel_admin` sudah ada, sandinya diganti
   dengan sandi baru ini (lihat langkah 2).

   ```sql
   CREATE USER IF NOT EXISTS 'panel_admin'@'localhost' IDENTIFIED BY '<sandi-acak-panjang>';
   ALTER USER 'panel_admin'@'localhost' IDENTIFIED WITH caching_sha2_password BY '<sandi-acak-panjang>' REQUIRE NONE ACCOUNT UNLOCK;
   GRANT ALL PRIVILEGES ON *.* TO 'panel_admin'@'localhost' WITH GRANT OPTION;
   ```

5. Di panel, buka halaman server itu. Di kartu MySQL, buka **Hubungkan
   ulang**. Isi **Pengguna MySQL** dengan `panel_admin` dan **Kata sandi**
   dengan sandinya. Kosongkan **Host (opsional)** dan **Port (opsional)**. Tekan **Hubungkan
   MySQL**.
6. Bila server itu master: kerjakan ini untuk setiap replikanya yang
   mengikuti semua database. Langkah ini tidak merugikan replika yang sudah
   benar, jadi kerjakan di semuanya. Akun dari master sampai ke replika
   lewat replikasi. Di MySQL replika itu (sebagai root), jalankan
   pemeriksaan langkah 2: harus tampil satu baris. Bila belum, lihat
   **Ketertinggalan** di halaman replika itu, tunggu, lalu periksa lagi.
   Sesudah itu kerjakan langkah 5 di halaman server replika itu, dengan
   sandi yang sama.
7. Muat ulang layar tindakan. Baris **Akun panel** harus bertanda
   "Terpenuhi".

Di server yang dikarantina (master lama), MySQL baca-saja menolak
pernyataan di langkah 4. Di sana jalankan perintah ini. Perintah itu
menampilkan apa yang akan dikerjakannya lalu meminta Anda mengetik `ya`.
Sesudah selesai, klik **Segarkan** di halaman server itu:

```sh
sudo dbpanel agent reset-admin
```

**Login pemeriksaan.**
`dbpanel_cek` ada di setiap server topologi, tanpa hak apa pun; replikasi memakai akun per replika.

- "Di server <server> masih ada akun dbpanel_repl dari pemasangan lama. Akun itu bisa menyalin data dari alamat mana pun, jadi Siapkan master berhenti sebelum mengubah apa pun. Bila tidak ada server lain yang memakainya, jalankan sebagai root MySQL di server itu: <perintah DROP USER> Lalu tekan Ulangi.". Akun replikasi bersama dari pemasangan lama.
- "Login pemeriksaan di replika <replika> belum bisa dipakai (<sebab>), jadi replikasi belum disambungkan: tanpa login itu promote berikutnya akan ditolak. Tekan Ulangi. Bila tetap gagal, jalankan Buat replika dari awal untuk server ini.". Sebabnya bisa "MySQL di sana menolak sandinya: login itu sudah ada dengan sandi lain, atau terkunci".
- "login pemeriksaan dbpanel_cek belum bisa dipakai di master ini (<sebab>). Sesudah sebabnya diperbaiki, tekan Ulangi.". Tahap **Verifikasi** pada Siapkan master.
- Sebab lain di dalam dua pesan itu (sebab akun yang menangkap login di sini
  bentuk untuk master; bentuk untuk replika ada di butir berikutnya): "login
  itu baru saja dibuat tetapi ditolak MySQL di sana; periksa log MySQL di
  server itu", "akun <akun> di sana menangkap login dari server itu sendiri,
  jadi sandinya tidak bisa diperiksa; jalankan sebagai root MySQL di server
  itu: DROP USER <akun>;", dan "MySQL di sana belum menawarkan TLS".
- Sebab bila login itu sudah ada dengan plugin yang sudah dihapus (sesudah
  MySQL dinaikkan ke 9 di tempat). Di master: "login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel tidak mengubah akun yang sudah ada; di master ini sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; supaya login itu dibuat lagi dengan caching_sha2_password".
  Di replika: "login itu memakai plugin mysql_native_password, yang tidak ada di MySQL 9, dan panel tidak mengubah akun yang sudah ada; jangan mengubah akun di replika. Di server master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan), lalu jalankan Buat replika dari awal untuk server ini".
- Bila login berplugin itu masih bisa dipakai (MySQL 8.0), pekerjaannya tetap
  jalan dan log Siapkan master atau Buat replika menulis peringatan:
  "Login pemeriksaan dbpanel_cek di <server> memakai plugin mysql_native_password, yang tidak ada di MySQL 9: sesudah MySQL dinaikkan ke 9 login itu tidak bisa dipakai, dan panel tidak mengubah akun yang sudah ada. Sebelum menaikkan, di master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu langsung Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan)."
- Di replika peringatan itu berbunyi:
  "Login pemeriksaan dbpanel_cek di replika <server> memakai plugin mysql_native_password, yang tidak ada di MySQL 9: sesudah MySQL dinaikkan ke 9 login itu tidak bisa dipakai, dan panel tidak mengubah akun yang sudah ada. Sebelum menaikkan, di master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu langsung Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan). Replika yang tersambung menerima perubahan itu lewat replikasi; bila replikasi server ini belum tersambung, jalankan Buat replika dari awal untuk server ini sesudahnya."
- Sebab bila MySQL menolak login itu dengan error 1524 dan sandinya tidak bisa diperiksa (MySQL 9). Di master: "MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun tidak ada di MySQL itu, dan sandi akun 'dbpanel_cek'@'%' tidak bisa diperiksa agent; di master ini sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; supaya login itu dibuat lagi dengan caching_sha2_password".
  Di replika: "MySQL di sana menolak login itu dengan error 1524 karena plugin suatu akun tidak ada di MySQL itu, dan sandi akun 'dbpanel_cek'@'%' tidak bisa diperiksa agent; jangan mengubah akun di replika. Di server master sebagai root MySQL jalankan DROP USER IF EXISTS 'dbpanel_cek'@'%'; lalu Siapkan ulang di halaman server master (tombol Siapkan sebagai master, di Tindakan lanjutan), lalu jalankan Buat replika dari awal untuk server ini".
- Di replika, sebab akun yang menangkap login berbunyi: "akun <akun> di sana
  menangkap login dari server itu sendiri, dan login pemeriksaan yang ada
  tidak bisa diperiksa; jangan mengubah akun di replika, jalankan Buat replika
  dari awal untuk server ini (salinannya membuat login itu lagi). Bila tetap
  sama, login itu berasal dari master: sebagai root MySQL di server master
  jalankan DROP USER 'dbpanel_cek'@'%'; lalu Siapkan master di sana, lalu Buat
  replika dari awal".
- "Login pemeriksaan dbpanel_cek di <server> sudah ada tetapi belum bisa dipakai; agent tidak mengubahnya." dan "Login pemeriksaan dbpanel_cek di <server> baru dibuat tetapi belum bisa dipakai.". Baris di log pekerjaan promote; replika itu tidak ikut disebut sebagai tersedia.

**Akun replikasi per replika.**
Jawaban agent di master tentang akun `dbpanel_r…`. Semuanya tampil sebagai pesan dari agent.

- "akun <akun> sudah ada di master dengan alamat, hak, atau aturan TLS yang
  berbeda; agent tidak mengubah akun yang sudah ada dan tidak ada yang diubah".
  Akun bernama sama sudah ada dalam bentuk lain, misalnya pembuatannya
  terputus sebelum haknya diberikan. Agent membiarkan akun itu; bila
  panel sedang membuat akun baru, akun lama itu ditandai untuk dihapus dan
  panel memakai nama akun baru.
- "MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan;
  akun <akun> belum selesai dibuat atau dihapus". Tunggu cadangan (atau
  sambungan yang memegang kunci) selesai, lalu ulangi.
- "alamat akun replikasi tidak valid: <alamat>; harus satu alamat IP replika,
  bukan nama atau pola, dan bukan alamat loopback, nol atau multicast".
- "nama akun replikasi tidak valid: <nama>; harus berbentuk dbpanel_r<nomor
  server>_<8 heksa>".
- "akun admin MySQL <akun admin> tidak memegang hak PROCESS, jadi agent tidak
  bisa melihat sambungan akun lain; jalankan di server ini sebagai root MySQL:
  GRANT PROCESS ON *.* TO <akun admin>; lalu ulangi". Hanya di MySQL yang
  `performance_schema`-nya mati. Jalankan perintah itu, lalu ulangi.

**Akun replika: pesan panel.**
Pesan panel saat membuat, mencoba atau menghapus akun `dbpanel_r…` milik satu replika.

- "Replika <replika> belum bisa masuk ke master <master> dengan akun barunya. Master melihat replika ini dari alamat <alamat menurut master>, sedangkan replika menyambung dari alamat <alamat sambungan>. Belum ada data yang dihapus. Bila ada NAT atau proxy di antara keduanya, pastikan replika selalu keluar dari satu alamat yang tetap, lalu tekan Ulangi.". Muncul bila master menolak akun dari alamat itu (kesalahan MySQL 1045 atau 1130). Akun yang baru dibuat ditandai untuk dihapus.
- "Server <server> tidak bisa menghubungi MySQL master <master> di <host:port>. Sebab: <sebab>. Belum ada yang diubah. Periksa jaringan dan firewall ke alamat itu, lalu tekan Ulangi.". Muncul bila agent replika sendiri menjawab bahwa ia tidak bisa masuk ke alamat itu, sebelum akun apa pun dibuat. Sebabnya juga bisa "server MySQL di alamat itu bukan master ini" (alamat itu menuju server MySQL lain).
- "Akun <akun> sudah dibuat di master <master>, tetapi uji masuk dari replika <replika> tidak selesai. Sebab: <sebab>. Belum ada data yang dihapus. Akun itu ditandai untuk dihapus dan panel menghapusnya sendiri. Periksa sebabnya, lalu tekan Ulangi.". Muncul bila akun sudah dibuat tetapi uji masuknya tidak berhasil.
- "Akun <akun> ada di master <master>, tetapi uji masuk dari replika <replika> tidak selesai. Sebab: <sebab>. Belum ada data yang dihapus. Periksa sebabnya, lalu tekan Ulangi.". Sama, untuk akun yang sudah dipakai replika; akunnya tidak dihapus.
- "Panel belum bisa memastikan bahwa server MySQL di <host:port> adalah master <master>, karena server_uuid master itu belum diketahui panel. Sebab: <sebab>. Pastikan agent di <master> tersambung dan MySQL di sana menjawab, lalu tekan Ulangi.". Sebabnya pesan dari agent master, atau "agent master tidak menyebut server_uuid yang wajar".
- "Alamat IP replika <replika> menurut master tidak bisa dipastikan (master melihat: <alamat>; replika menyambung dari: <alamat>). Belum ada yang diubah. Pastikan replika menyambung ke master lewat alamat IP yang tetap dan bukan lewat 127.0.0.1, lalu tekan Ulangi.".
- "Akun replikasi belum bisa dibuat di master <master>: MySQL menahan perubahan akun, biasanya karena cadangan sedang berjalan. Belum ada data yang dihapus. Tunggu cadangan selesai, lalu tekan Ulangi.".
- "Agent di <server> versi lama dan belum mengenal akun per replika. Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi.".
- "Sertifikat CA MySQL panel tidak bisa dibaca, jadi panel tidak menyambung ke master <master>. Belum ada yang diubah. Mulai ulang panel: sudo systemctl restart dbpanel-panel; lalu tekan Ulangi.".
- "Uji masuk dengan akun baru gagal. <pesan dari agent>". Baris log pekerjaan: sebab yang dijawab master atau jaringan.
- "Akun <akun> sudah ada di master dalam bentuk lain; panel memakai nama akun baru.". Baris log pekerjaan. Akun lama itu ditandai untuk dihapus.
- "akun <akun> sudah ditandai untuk dihapus, jadi tidak dipasang". Akun itu sedang dalam antrean hapus, misalnya replikanya baru dilepas.
- "Akun belum bisa dipasang di master: <sebab>". Catatan akun di panel saat akun belum bisa dipasang di master; panel mencoba lagi saat agent master tersambung dan sekali sehari.
- "<jumlah> sambungan akun itu belum terputus". Akun sudah dihapus, tetapi masih ada sambungan yang memakainya; panel mencoba lagi.
- "perintah membuat akun ini belum dijawab agent master dan mungkin masih berjalan; panel mengirim penghapusannya lagi sesudah batas waktu perintah itu lewat". Catatan akun dan log audit. Penghapusan baru dicatat selesai sesudah perintah pembuatan yang belum dijawab itu pasti sudah berakhir; tidak ada yang perlu dikerjakan.
- "akun <akun> tidak ditandai untuk dihapus, jadi tidak dihapus". Panel tidak menghapus akun yang belum ditandai untuk dihapus.
- "server master <master> dikarantina, jadi akun di sana tidak disentuh; tindakan untuk server itu ada di halaman server <master>". Akun di server yang dikarantina hanya disentuh lewat bangun ulang yang disetujui di server itu.
- "catatan server master <master> tidak bisa dibaca panel, jadi akun di sana tidak disentuh. Bila ini tetap muncul, mulai ulang panel: sudo systemctl restart dbpanel-panel".
- "Pekerjaan dibatalkan, tetapi panel masih menunggu jawaban agent master <master> tentang akun <akun>. Tunggu paling lama <menit> menit.". Baris log pekerjaan. Perintah membuat akun itu sudah dikirim, jadi panel menunggu jawabannya sebelum pekerjaan berhenti.
- "hasil tidak diketahui: perintah membuat akun ini belum dijawab atau jawabannya gagal dicatat". Hasil di log audit pada baris "Akun replika dibuat". Akunnya mungkin ada di master; panel memperlakukannya seperti ada.
- "agent tidak menyebut sebabnya (kode MySQL <nomor>)". Sebab di dalam pesan uji masuk.
- "Akun replika yang sudah dilepas masih ada di master ini: <akun>. Panel terus mencoba menghapusnya. Sebab terakhir: <sebab>.". Catatan di halaman master. Bila belum ada sebab yang tercatat, sebabnya "agent master belum tersambung" (agent master tidak tersambung) atau "belum ada sebab kegagalan yang tercatat".
- "Ada akun replikasi yang tidak dikenal panel di master ini: <akun> (<jumlah> sambungan aktif). Bila panel baru dipulihkan dari cadangan, buka halaman replika itu dan tekan Perbaiki sambungan replikasi. Bila server yang memakainya bukan replika di panel, daftarkan lagi lewat Buat replika di halaman master ini (server yang belum ada di panel ditambahkan dulu lewat Tambah server): database di server itu dibuang sesudah Anda menyetujuinya, lalu dari master disalin hanya database yang Anda pilih untuk replika itu, jadi disknya harus punya ruang kosong untuk salinan baru. Bila tidak ada server yang memakainya, hapus sebagai root MySQL di master: DROP USER <akun>;". Catatan di halaman master.

Bentuk pendek sebabnya, di dalam pesan lain:

- "sertifikat CA MySQL panel tidak bisa dibaca".
- "master menolak akun baru replika ini (master melihat alamat <alamat>, replika menyambung dari <alamat>)".
- "alamat IP replika menurut master tidak bisa dipastikan (master melihat: <alamat>; replika menyambung dari: <alamat>)".
- "MySQL di master menahan perubahan akun, biasanya karena cadangan sedang berjalan".
- "agent di <server> versi lama dan belum mengenal akun per replika; klik Pasang ulang agent di halaman server itu".

**Akun replika: pekerjaan Buat replika, Resync ulang, Bangun ulang dan Tambah database.**

- "Master <master> belum punya sertifikat MySQL dari panel, jadi replika tidak bisa dibuat. Belum ada data yang diubah. Buka halaman server <master>, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi.".
- "Master <master> belum punya sertifikat MySQL dari panel, jadi database tidak bisa ditambahkan ke replika <replika>. Belum ada data yang diubah. Buka halaman server <master>, jalankan Pasang sertifikat MySQL, lalu tekan Ulangi.".
- "Pekerjaan di <replika> berhenti karena akun replikasi atau alamatnya belum bisa dipakai di master <master>. Sebab: <sebab>. Perbaiki sebabnya, lalu tekan Ulangi.". Muncul sesudah pekerjaan sudah mengubah server replika.
- "master belum punya sertifikat MySQL dari panel; jalankan Pasang sertifikat MySQL di halaman server master". Sebab di dalam pesan di atas.
- "Sertifikat MySQL tidak bisa dipasang di replika <replika>. Replikasi belum disambungkan. Sebab: <sebab>. Perbaiki sebabnya, lalu tekan Ulangi; data yang sudah tersalin tidak disalin ulang.". Untuk akun bersertifikat klien, diikuti kalimat "Panel wajib memasang sertifikat MySQL di server ini, …".
- "Replikasi di <replika> dihentikan: sambungan ke master <master> belum terbukti memakai sertifikat yang benar dalam 1 menit. Pesan MySQL: <pesan>. Pastikan jam kedua server benar, lalu buka halaman server <master> dan jalankan Pasang sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi.".
- "Sambungan di <replika> ke master <master> belum terbukti memakai sertifikat yang benar dalam 1 menit, dan perintah menghentikan replikasi gagal (<sebab>), jadi replikasi mungkin masih berjalan. Pesan MySQL: <pesan>. Pastikan jam kedua server benar, lalu buka halaman server <master> dan jalankan Pasang sertifikat MySQL bila masa berlakunya habis atau alamatnya salah. Sesudah itu tekan Ulangi.".
- "akun <akun> untuk alamat <alamat> siap; uji masuk berhasil". Pesan tahap Buat akun replikasi.
- "Akun <dump atau salin> sementara <akun>@<alamat> dibuat di master; dihapus lagi setelah salinan selesai.". Baris log pekerjaan.
- "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Mulai lagi Buat replika untuk server ini di halaman master; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman server itu dulu.". Pekerjaan lama Buat replika. Didahului "pekerjaan tidak bisa dilanjutkan setelah pembaruan panel: pekerjaan punya <jumlah> tahap, diharapkan <jumlah>.".
- "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Tekan Resync ulang di halaman replika server ini; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman server itu dulu.". Resync ulang, atau Bangun ulang yang sudah mengakhiri karantina.
- "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Mulai lagi Bangun ulang sebagai replika di halaman server ini; bila panel tidak bisa masuk ke MySQL server ini, klik Hubungkan MySQL di halaman server itu dulu.". Bangun ulang yang masternya lama masih dikarantina.
- "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Buka halaman database replika ini dan tambahkan lagi database yang belum tercantum.". Tambah database.
- "Pekerjaan ini dibuat panel versi lama dan tidak bisa dilanjutkan. Buka halaman database replika ini dan ulangi Lepas database untuk database yang masih tercantum.". Lepas database.
- "Akun untuk replika belum bisa dibuat di master <master>: MySQL di sana sedang hanya-baca (dikunci, misalnya oleh promote terencana), jadi menolak perubahan akun. Belum ada data yang diubah. Buat dulu master itu bisa ditulis lagi: bila ada promote yang belum selesai, buka halaman pekerjaannya dan ikuti pilihan yang ditampilkan di sana; bila tidak ada, tekan tombol Buka kunci master di halaman master <master>. Bila tombol itu menolak atau tidak ada, administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan tidak ada server lain yang sudah atau akan menjadi master: bila ada kandidat promote, MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati. Sesudah itu tekan Ulangi; bila Ulangi ditolak, mulai lagi pekerjaannya.". Master menolak perubahan; pekerjaan berhenti sebelum server replika diubah.
- "MySQL di master <master> sedang hanya-baca sehingga akun tidak bisa dibuat di sana; buat dulu master itu bisa ditulis lewat halaman master itu atau halaman pekerjaan promote-nya; bila panel menolak, administrator server membukanya di server master dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan tidak ada server lain yang sudah atau akan menjadi master (MySQL di kandidat promote terbaca baca-saja di servernya sendiri, atau host-nya mati)". Sebab di dalam pesan "Pekerjaan di <replika> berhenti …", bila master dikunci sesudah pekerjaan berjalan.

**Akun replika saat promote dan Arahkan sekarang.** Sesudah master berganti,
panel memastikan akun setiap replika ada di master baru sebelum replika itu
diarahkan ke sana.

- "Replika <replika> belum mengikuti master baru <master>: akun replikasinya belum bisa dipakai (<sebab>). Master baru sudah berjalan. Buka halaman replika itu dan tekan Arahkan sekarang.". Replika berstatus Perlu diarahkan ulang; panel juga mencoba lagi saat agent-nya tersambung.
- "agent di master <master> tidak tersambung; panel mencobanya lagi saat agent itu tersambung". Sebab di dalam pesan di atas.
- "agent di replika itu versi lama; klik Pasang ulang agent di halaman server itu". Sebab di dalam pesan di atas.
- "Replika <replika> tidak bisa diarahkan ulang dan ditandai Gagal. <pesan agent>". Jalan keluarnya Resync ulang di halaman replika itu.
- "Server <replika> ditahan sesudah promote yang dibatalkan dan tidak punya kanal replikasi ke master <master>, jadi tidak bisa diarahkan ulang. Salin ulang isinya dengan Resync ulang di halaman replika server itu, selagi master tersambung. Bila Resync ulang ditolak agent dengan pesan yang menyuruh menjalankan sudo dbpanel agent set-role quarantined, jalankan perintah itu di server <replika>, lalu tekan Resync ulang lagi dan setujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel.". Sebab di dalam pesan di atas, untuk replika yang ditahan; juga tampil di halaman replika itu dan di log pekerjaan promote.
- "Replika <replika> belum diarahkan: promote <pekerjaan> belum selesai dan master topologi ini masih <master>, master lama yang sedang digantikannya, jadi tidak ada yang dikirim ke master itu maupun ke replika ini. Selesaikan dulu promote itu di halaman pekerjaannya ("Ulangi dari tahap ini", lalu ikuti pilihan yang ditampilkan halaman itu). Bila sesudahnya replika ini masih perlu diarahkan ulang, tekan "Arahkan sekarang" lagi.". Jawaban Arahkan sekarang selagi promote belum selesai dan belum mengganti master; percobaan otomatis juga menunggu.
- "Replika <replika> belum diarahkan: panel tidak bisa membaca catatan promote topologi ini, jadi belum pasti master yang tercatat masih boleh diikuti; tidak ada yang dikirim. Tekan "Arahkan sekarang" lagi; bila tetap begitu, penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel.". Jawaban Arahkan sekarang; percobaan otomatis juga menunggu.
- "<tindakan> tidak dijalankan: promote <pekerjaan> belum selesai dan master topologi ini masih <master>, master lama yang sedang digantikannya, jadi tidak ada replika yang boleh disambungkan ke master itu. Belum ada yang diubah. Selesaikan dulu promote itu di halaman pekerjaannya ("Ulangi dari tahap ini", lalu ikuti pilihan yang ditampilkan halaman itu), lalu coba lagi.". Tindakannya Buat replika, Resync ulang, Tambah database (juga Ulangi pekerjaannya), atau Start replika pada replika yang ditahan.
- "<tindakan> tidak dijalankan: panel tidak bisa membaca catatan promote topologi ini, jadi belum pasti master yang tercatat masih boleh diikuti. Belum ada yang diubah. Coba lagi; bila tetap begitu, penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel.". Sama, bila catatan promote tidak terbaca.
- "Replika <replika> sudah dilepas, tetapi akunnya di master <master> belum terhapus. Panel menghapusnya sendiri begitu agent master tersambung.". Jawaban Lepas replika selagi master tidak bisa dihubungi. Tidak ada yang perlu dikerjakan.
- "Replika <replika> sudah dilepas, tetapi akunnya di master <master> belum terhapus: promote topologi ini belum selesai, jadi tidak ada yang dikirim ke master itu. Panel menghapusnya sendiri sesudah promote itu selesai.". Sama, selagi promote topologi itu belum selesai.
- "MySQL di server <server> tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master sudah dihapus, sehingga server itu tidak bisa mengikuti master lagi. Panel menyelesaikan sisanya begitu server itu tersambung.". Lepas replika pada replika yang mati.
- "MySQL di server <server> tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master <master> juga belum terhapus, jadi server itu masih bisa mengikuti master bila keduanya menyala lagi. Panel menghapus akun itu begitu agent master tersambung, dan menyelesaikan sisanya begitu server itu tersambung.". Replika dan master sama-sama tidak bisa dihubungi.
- "MySQL di server <server> tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Akunnya di master <master> juga belum terhapus karena promote topologi ini belum selesai, jadi server itu masih bisa mengikuti master bila keduanya menyala lagi. Panel menghapus akun itu sesudah promote itu selesai, dan menyelesaikan sisanya begitu server itu tersambung.". Replika mati selagi promote topologi itu belum selesai.
- "MySQL di server <server> tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Panel tidak punya catatan akun khusus untuk replika ini, jadi tidak ada akun yang dihapus di master <master>, dan server itu mungkin masih bisa mengikuti master bila keduanya menyala lagi. Panel menyelesaikan sisanya begitu server itu tersambung.". Replika mati yang tidak punya akun sendiri (dibuat panel versi lama).
- "Server <server> belum selesai dilepas dari peran replikanya (<sebab>). Belum ada yang diubah. Pastikan agent dan MySQL di server itu menyala, lalu ulangi langkah ini. Bila MySQL lama di server itu sudah tidak ada, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu ulangi.". Buat replika, Resync ulang, atau Siapkan master pada server yang pelepasannya belum selesai. Sebabnya pesan dari agent, atau "agent tidak tersambung", "laporan dari agent belum diterima", "agent tidak melaporkan peran server", atau "MySQL tidak menjawab".
- "MySQL di server <server> tidak terjangkau, jadi pengaturan replikasi di dalamnya belum dihapus. Promote ke server itu mungkin sudah terkirim dan belum terbukti selesai, jadi server itu mungkin sudah menjadi master yang bisa ditulisi. Periksa di server itu sebagai root MySQL: SHOW GLOBAL VARIABLES LIKE '%read_only'; Sebelum itu jangan buka kunci master lama <master lama>. Buka hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati. Bila server itu tersambung dan ternyata masih replika, panel menyelesaikan pelepasannya. Akun replikasinya di master <master lama> sudah dihapus.". Lepas replika pada kandidat promote yang sudah terkirim, belum terbukti selesai, dan tidak bisa dihubungi.
- "Akun replikasinya di master <master lama> belum terhapus; panel menghapusnya sendiri nanti.". Kalimat penutupnya bila akunnya belum terhapus.
- "Panel tidak punya catatan akun khusus untuk replika ini, jadi tidak ada akun yang dihapus di master <master lama>.". Kalimat penutupnya bila replika itu tidak punya akun sendiri.
- "Server <server> belum selesai dilepas dari peran replikanya (<sebab>). Replikasinya sudah dihentikan, tetapi pelepasannya belum selesai. Pastikan agent dan MySQL di server itu menyala, lalu ulangi langkah ini. Bila MySQL lama di server itu sudah tidak ada, jalankan di server itu: sudo dbpanel agent set-role unassigned, lalu ulangi.". Sama seperti pesan sebelumnya, bila replikasinya sudah sempat dihentikan. Panel juga mencoba lagi sendiri secara berkala.
- "Alamat <alamat> yang tercatat di panel untuk server <server> tidak diubah karena berupa nama atau berbeda dari alamat yang dilihat master. Pastikan alamat itu masih menuju server ini; bila tidak, klik Pasang ulang agent supaya panel membaca alamatnya lagi, lalu jalankan Pasang sertifikat MySQL di halaman server itu.". Baris log pekerjaan, atau pemberitahuan di halaman replika.
- "Alamat server <server> di panel sudah diganti ke <alamat>, tetapi sertifikat MySQL-nya gagal dipasang dan alamat lama tidak bisa dikembalikan (<sebab>). Percobaan berikutnya memasang sertifikatnya lagi.". Baris log pekerjaan, atau pemberitahuan di halaman replika.
- "Server <server> belum punya sertifikat MySQL dari panel, jadi panel tidak memberi login replikasi untuk menyambung ke sana tanpa pemeriksaan sertifikat. Buka halaman server <server> dan jalankan Pasang sertifikat MySQL.". Juga sebab karantina tertunda.
- "Master menolak akun replikasi replika ini (error 1045), jadi ia tidak lagi menerima perubahan. Buka halaman replika ini dan tekan Perbaiki sambungan replikasi sebelum promote terencana.". Di layar promote; angkanya 1045 atau 1130, seperti yang dilaporkan MySQL. Promote terencana menolak replika itu; promote darurat hanya memperingatkan.
- "Master menolak akun replikasi replika ini (error 1045), jadi ia tidak lagi menerima perubahan. Buka halaman replika ini dan perbaiki sambungan replikasinya sebelum promote terencana.". Teks yang sama di layar promote selagi tombol Perbaiki sambungan replikasi tidak ditawarkan untuk replika itu.

**Perbaiki sambungan replikasi: pesan panel.**
Teks halaman replika, dialog, dan pekerjaan **Perbaiki sambungan replikasi**.

- "Replikasi berhenti karena alamat <replika> berubah dari <alamat lama> ke <alamat baru>. Master hanya menerima replika ini dari alamat lamanya. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.". Di halaman replika.
- "Replikasi berhenti karena master <master> menolak akun replika ini. Penyebab yang paling umum adalah alamat IP replika berubah. Tekan Perbaiki sambungan replikasi; data tidak disalin ulang.". Di halaman replika.
- "Panel akan membuat akun replikasi baru untuk <replika> di master <master>, memasangnya di replika, lalu menghapus akun lamanya. Data tidak dihapus dan aplikasi di master tidak terganggu.". Isi dialog; tombolnya **Ya, perbaiki**. Bila panel tidak punya catatan akun lama, "lalu menghapus akun lamanya" diganti "akun lamanya tetap ada di master dan disebut di halaman master". Bila replika itu sedang memakai akun yang tidak tercatat di panel, bagian itu menjadi "lalu menghapus akun lama yang tercatat di panel; akun yang tidak tercatat tetap ada di master dan disebut di halaman master".
- "Sambungan replikasi <replika> sudah diperbaiki. Replika mengejar perubahan yang tertinggal.". Akhir pekerjaan yang berhasil.
- "Sambungan replikasi <replika> sudah diperbaiki, tetapi perubahan belum diterapkan karena thread SQL berhenti. Lihat sebabnya di halaman replika itu.". Akhir pekerjaan bila thread SQL berhenti karena error sesudah akunnya diganti.
- "Sambungan replikasi <replika> belum bisa diperbaiki karena agent master <master> tidak tersambung ke panel. Belum ada yang diubah. Nyalakan kembali agent atau server master, lalu tekan Perbaiki sambungan replikasi lagi. Bila master itu tidak bisa dipulihkan, gunakan Promote.".
- "Alamat lama <alamat lama> masih ada di daftar replika agent master. Ini tidak mengganggu selama alamat itu tidak dipakai server MySQL lain. Bila nanti dipakai server lain dan promote ditolak karena alamat itu, jalankan di master: sudo dbpanel agent forget-replica <alamat lama>". Baris log, bila alamat replika berubah.
- "Perbaiki sambungan replikasi tidak tersedia untuk keadaan replika ini sekarang. Belum ada yang diubah. Muat ulang halaman replika ini untuk melihat keadaan terbarunya.". Keadaan berubah sesudah halaman dibuka.
- "Sertifikat MySQL tidak bisa dipasang di replika <replika>, jadi sambungan replikasinya belum diperbaiki. Sebab: <sebab>. Data dan akun replikanya tidak diubah. Perbaiki sebabnya, lalu tekan Ulangi.". Bila akun aplikasi mewajibkan sertifikat klien, disusul teks tentang akun itu.
- "Akun baru sudah dipasang di replika <replika>, tetapi sambungannya ke master <master> belum terbukti dalam 1 menit. Pesan MySQL: <pesan>. Akun lama, bila ada, belum dihapus. Perbaiki sebabnya, lalu tekan Ulangi. Bila pesan itu menyebut error 1236, buka halaman replika itu dan jalankan Resync ulang.".
- "Perbaikan sambungan replikasi <replika> dihentikan karena thread SQL berhenti karena error: <error>. Akun replikanya tidak diganti pada percobaan ini, karena mengganti akun sekarang bisa membuang transaksi yang belum diterapkan. Buka halaman replika itu dan jalankan Resync ulang.".
- "Perbaikan sambungan replikasi <replika> dihentikan: Start replika sudah dikirim, tetapi thread SQL belum berjalan dan MySQL tidak menyebut sebabnya. Akun replikanya tidak diganti pada percobaan ini. Buka halaman replika itu untuk melihat keadaannya, lalu tekan Ulangi di pekerjaan perbaikan ini; bila tetap begitu, jalankan Resync ulang.". Bila replikasi yang dihentikan tidak mau berjalan.
- "Replikasi yang dihentikan dijalankan lagi sebelum akunnya diganti, supaya transaksi yang sudah diterima tidak terbuang.". Baris log, untuk replika yang dihentikan lewat panel.
- "Akun replikasi yang baru tetap ada di master <master> dan akun lama, bila ada, belum dihapus, karena sambungan replikasi <replika> belum terbukti.". Baris log sesudah kegagalan pada atau sesudah penggantian akun.
- "replika ini tidak lagi mengikuti master itu, atau sedang ditahan". Sebab yang disebut bila keadaan replika berubah di antara dua percobaan.
- "agent di master <master> tidak tersambung ke panel". Sebab yang disebut bila master terputus sesudah pekerjaan sempat mengubah sesuatu.
- "Menjalankan replikasi belum berhasil: <sebab>". Baris log.
- "alamat replika tidak berubah", "master melihat replika ini dari alamat <alamat>", "alamat replika berubah dari <alamat lama> ke <alamat baru>", dan "akun <akun> sudah dipasang di replika". Keterangan tahap pekerjaan.

**Promote yang kandidatnya dilepas: pesan panel.**
Teks untuk promote yang sudah dikirim, belum terbukti selesai, lalu
kandidatnya dilepas dengan Lepas replika. Jangan hapus server kandidat itu
dari panel selagi belum terbukti: sesudah dihapus, atau bila server itu mati
selamanya, topologi ini tidak bisa promote lagi.

- "Promote sebelumnya ke server <kandidat> sudah dikirim tetapi belum terbukti selesai, lalu server <kandidat> dilepas dari topologi ini, sehingga promote itu tidak bisa diulang. Server <kandidat> mungkin sudah menjadi master yang bisa ditulisi. Promote baru di topologi ini ditolak sampai panel membaca dari agent server <kandidat> bahwa promote itu sudah selesai di sana: MySQL-nya baca-saja, tidak ada promote yang masih berjalan, dan perannya bukan master. Nyalakan server <kandidat> beserta MySQL dan agent-nya; panel memeriksanya sendiri saat laporan server itu masuk, juga saat promote baru diminta. Bila server itu terbaca bisa ditulisi atau berperan master, dan tulisan yang hanya ada di sana memang tidak akan dipakai, karantina di server itu: sudo dbpanel agent set-role quarantined. Jangan hapus server <kandidat> dari panel selama promote itu belum tuntas: sesudah dihapus, panel tidak bisa menuntaskannya lagi dan topologi ini tidak bisa promote lagi. Bila server itu tidak akan pernah kembali, topologi ini tidak bisa promote lagi dari panel.". Di layar promote, halaman pekerjaan promote, dan sebagai penolakan promote baru.
- "Promote sebelumnya di topologi ini sudah dikirim ke kandidat tetapi belum terbukti selesai (pekerjaan <pekerjaan>), dan server kandidat itu sudah dihapus dari panel. Server itu mungkin sudah menjadi master yang bisa ditulisi, dan panel tidak bisa membacanya lagi. Topologi ini tidak bisa promote lagi dari panel.". Di tempat yang sama, bila server kandidat sudah dihapus dari panel.
- "Sebelum menjalankan atau membongkar apa pun, baca Panduan, paragraf "Batas yang sudah diketahui", dan pastikan dulu apa yang sedang dilakukan server kandidat itu. Bila server itu bisa ditulisi atau aplikasi menulis ke sana: berhenti dan hubungi pengembang dbpanel. Membongkar topologi ini lalu menyalin ulang hanya boleh sesudah pemeriksaan di paragraf itu lolos, misalnya karena server itu sudah mati untuk selamanya dan aplikasi tidak pernah menulis ke sana.". Ditambahkan di belakang kedua teks di atas.
- "Membongkar topologi lalu menyalin ulang, seperti di Panduan, tidak bisa dilakukan di sini: master topologi ini, <master>, adalah server tempat panel berjalan, yang tidak bisa dihapus dari panel. Pastikan dulu apa yang sedang dilakukan server kandidat itu (Panduan, paragraf "Batas yang sudah diketahui"), lalu hubungi pengembang dbpanel.". Menggantikan kalimat itu bila master topologi adalah server tempat panel berjalan.
- "Promote itu promote terencana: master <master> dikunci untuknya, dan selama masih terkunci aplikasi tidak bisa menulis. Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati.". Ditambahkan di belakang kedua teks di atas untuk promote terencana yang mungkin masih mengunci master.
- "Kandidat <kandidat> sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja, tidak ada promote yang masih berjalan di sana, dan agent-nya tidak melaporkan server itu ditahan, menyimpan catatan promote, atau dipin karantina. Transaksi di server itu tidak dibandingkan. Pekerjaan ini digagalkan. Master yang terdaftar tetap <master>; promote baru dimulai dari halaman master itu, dengan pemeriksaan yang biasa.". Galat pekerjaan sesudah kandidat membuktikan promote itu selesai.
- "Kandidat <kandidat> sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja dan tidak ada promote yang masih berjalan di sana, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap <master>. Tulisan yang hanya ada di <kandidat> tidak ikut ke master baru pada promote berikutnya.". Sama, bila kandidat ditahan atau menyimpan catatan promote. Juga di layar promote, dengan tautan ke pekerjaan itu.
- "Kandidat <kandidat> sudah dilepas dari topologi ini. Saat promote itu ditutup, MySQL-nya terbaca baca-saja dan tidak ada promote yang masih berjalan di sana, dan server itu dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap <master>. Tulisan yang hanya ada di <kandidat> tidak ikut ke master baru pada promote berikutnya.". Sama, bila kandidat dipin karantina.
- "Bila master <master> masih terkunci, muat ulang halaman pekerjaan ini: langkah untuk membukanya ada di sana.". Ditambahkan di belakang galat pekerjaan itu untuk promote terencana yang pernah mengunci master.
- "Kandidat <kandidat> sudah dilepas dari topologi ini, dan kunci master <master> tidak bisa dibuka dari panel sekarang: <kandidat> memegang transaksi yang tidak ada di <master>, tidak baca-saja, atau salah satu server tidak bisa dibaca. Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati. Transaksi yang hanya ada di <kandidat> tidak ikut ke <master>.". Di halaman pekerjaan itu, menggantikan tombol, bila kunci tidak bisa dibuka dari panel. Bila bisa, halaman itu menawarkan "Buka kunci promote".
- "Server <kandidat> dulu kandidat promote yang sudah dikirim, lalu dilepas. Tulisan yang dibuat di server itu tetap tertinggal di sana dan tidak ada di master baru. Centang persetujuan itu untuk melanjutkan promote.". Penolakan promote baru tanpa centang persetujuan, bila server yang dulu ditahan atau dikarantina itu belum terbukti tidak memegang tulisan sendiri.
- "Sekarang server <kandidat> terbaca baca-saja.". Ditambahkan di belakang teks layar promote itu bila server itu baru saja terbaca baca-saja.
- "Server <kandidat> terbaca baca-saja saat promote itu ditutup, tetapi sekarang tidak bisa dibaca.". Ditambahkan di sana, dan di depan penolakan tanpa centang, bila server itu tidak bisa dibaca.
- "Server <kandidat> dulu kandidat promote yang sudah dikirim, lalu dilepas, dan sekarang MySQL-nya terbaca tidak baca-saja penuh (read_only dan super_read_only tidak keduanya ON), jadi tulisan bisa masuk ke sana. Promote baru ditolak supaya tidak ada dua server yang menerima tulisan. Buat server itu baca-saja di server <kandidat> sendiri: sudo dbpanel agent set-role quarantined (dalam beberapa detik agent membuatnya baca-saja, dan tulisan ke server itu ditolak). Bila server itu sengaja dipakai sebagai server mandiri yang bukan bagian sistem ini lagi, hapus server itu dari panel.". Penolakan promote baru, Ulangi pekerjaan yang belum mengirim promote, dan "Teruskan promote" pada promote yang belum dikirim, dengan atau tanpa centang, bila server itu sekarang terbaca bisa ditulisi.
- "Selesaikan dulu server <kandidat> seperti di atas, lalu tekan tombol promote itu lagi. Bila master <master> masih terkunci dan halaman pekerjaan promote yang menguncinya menawarkan "Buka master" atau "Buka kunci promote", tombol itu membukanya. Bila tombol itu tidak ada: Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati.". Ditambahkan di belakangnya untuk promote terencana.
- "Server <kandidat> sekarang tercatat di panel sebagai master topologinya sendiri, jadi tulisan di sana tidak menghalangi promote di topologi ini.". Ditambahkan di belakang teks layar promote bila server itu kini master topologi lain; tidak ada penolakan atau centang untuknya.
- "Saya setuju: tulisan yang dibuat di server <kandidat> tetap tertinggal di sana dan tidak ada di master baru.". Centang persetujuan di layar promote.
- "Saya setuju: replika lain yang bercabang dibangun ulang dari master baru, dan tulisan yang dibuat di server <kandidat> tetap tertinggal di sana dan tidak ada di master baru.". Centang yang sama bila replika lain juga bercabang.
- "Keadaan promote sebelumnya tidak bisa dibaca dari penyimpanan panel sekarang, jadi belum diketahui apa yang bisa dilakukan. Muat ulang halaman ini sebentar lagi; jangan mulai pekerjaan baru atau membuka master berdasarkan halaman ini.". Bila penyimpanan panel tidak bisa dibaca.
- "Jangan hapus server ini dari panel selagi promote ke server ini belum terbukti selesai: sesudah dihapus, panel tidak akan pernah bisa menuntaskannya dan topologi itu tidak bisa promote lagi.". Di dialog hapus server kandidat itu.
- "promote sudah dikirim ke <kandidat> tetapi belum terbukti selesai, dan <kandidat> sudah dilepas dari topologi ini, sehingga mungkin sudah menjadi master yang bisa ditulisi. Buka pekerjaan promote itu di halaman Pekerjaan: di sana tertulis apa yang bisa dilakukan.". Bagian akhir peringatan "Promote ... selesai sebagian".
- "Master <master> mungkin masih dikunci untuk promote terencana itu, jadi aplikasi tidak bisa menulis; cara membukanya tertulis di halaman pekerjaan itu.". Ditambahkan di belakangnya untuk promote terencana yang mungkin masih mengunci master.
- "promote belum terbukti selesai, dan keadaannya tidak bisa dibaca dari penyimpanan panel sekarang. Buka halaman Pekerjaan sebentar lagi; jangan membuka master berdasarkan pesan ini.". Bagian akhir peringatan itu bila penyimpanan panel tidak bisa dibaca.

**Batas yang sudah diketahui.** Bila promote sudah dikirim, lalu kandidatnya
dilepas dengan **Lepas replika** dan server itu mati selamanya atau sudah
dihapus dari panel, topologi itu tidak bisa promote lagi. Ini batas yang
diterima: tidak ada tombol atau perintah yang membukanya.

Bila master topologi itu server tempat panel berjalan, server itu tidak bisa
dihapus dari panel, jadi jalan keluar di bawah tidak bisa dipakai: hubungi
pengembang dbpanel.

**Periksa dulu bekas kandidat itu, sebelum menjalankan atau membongkar apa
pun.** Server yang sudah dihapus dari panel bisa masih menyala, dan promote
bisa sudah selesai di sana: ia mungkin master yang sebenarnya. Tulisan yang
hanya ada di bekas kandidat hilang lewat jalan keluar di bawah.

1. Bila server itu masih menyala, masuk ke MySQL-nya sebagai root dan jalankan
   `SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only;` lalu
   `SHOW PROCESSLIST;`.
2. Bila salah satu nilainya 0, atau aplikasi tersambung ke sana atau pernah
   menulis ke sana sesudah promote: BERHENTI. Jangan jalankan `unlock-master`
   dan jangan bongkar topologi: server itu mungkin memegang data terbaru.
   Panel tidak punya langkah untuk keadaan ini; hubungi pengembang dbpanel.
3. Bila keduanya 1 dan aplikasi tidak memakainya: jalankan di bekas kandidat
   `SELECT @@GLOBAL.gtid_executed;` lalu di master
   `SELECT GTID_SUBSET('<hasil dari kandidat>', @@GLOBAL.gtid_executed);`.
   Bila jawabannya 0, bekas kandidat punya tulisan sendiri: BERHENTI seperti
   di langkah 2.
4. Bila jawabannya 1, jalankan di bekas kandidat
   `sudo dbpanel agent set-role quarantined`, supaya server itu tetap
   baca-saja.
5. Bila server itu tidak bisa diperiksa, teruskan hanya bila ia sudah mati dan
   tidak akan dinyalakan lagi, dan aplikasi tidak pernah menulis ke sana
   sesudah promote. Selain itu BERHENTI dan hubungi pengembang dbpanel.

**Membongkar lalu menyalin ulang**, hanya sesudah pemeriksaan di atas lolos.
**Buat replika** mengganti data di replika dengan data master.

1. Bila MySQL master masih terkunci baca-saja, buka di server master:
   `sudo dbpanel agent unlock-master`.
2. Tekan **Lepas replika** pada setiap replika yang tersisa.
3. Tekan **Hapus server** pada masternya.
4. Tambahkan lagi server itu lewat **Tambah server**.
5. Jalankan **Siapkan sebagai master**.
6. Jalankan **Buat replika** untuk tiap replika (datanya disalin ulang).

**Sertifikat MySQL di Siapkan master.**
Pekerjaan gagal dengan salah satu teks ini bila sertifikat MySQL panel tidak
bisa dipasang atau dibuktikan.

- "Sertifikat MySQL tidak bisa dipasang di master <master>, jadi master belum siap dipakai untuk replikasi. Sebab: <sebab>. Data dan sertifikat lama tidak berubah. Perbaiki sebabnya, lalu tekan Ulangi.". Bila pengembalian sertifikat lama juga gagal, kalimat ketiganya: "Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu.". Bila MySQL tidak bisa memuat sertifikat lama lagi (masa berlakunya sudah habis, misalnya), kalimat ketiganya: "Sertifikat lama tidak bisa dimuat kembali oleh MySQL, jadi MySQL di server itu sekarang memakai sertifikat baru, yang belum tercatat di panel.", dan bila MySQL memakai sertifikat dari panel yang pengaturannya belum tersimpan (juga pada Ulangi yang gagal lagi), kalimat ketiganya: "MySQL di server itu sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan: jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil, karena sertifikat lama (bisa yang sudah habis masa berlakunya) bisa dipakai lagi.". Bila agent tidak bisa memeriksanya, kalimat ketiganya: "Agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL di server itu sudah tersimpan, jadi apa yang terjadi bila MySQL dimulai ulang belum diketahui: jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil.". Bila MySQL tidak menjawab agent, kalimat ketiganya: "Agent tidak berhasil bertanya ke MySQL di server itu, jadi apakah pengaturan sertifikatnya sudah tersimpan belum diketahui. Bila MySQL itu masih berjalan dan tidak macet, jangan mulai ulang sebelum Ulangi berhasil. Bila mati, nyalakan; bila macet, mulai ulang; bila sambungannya penuh, tunggu; bila login admin ditolak, klik Hubungkan MySQL di halaman server itu.". Bila sebelumnya ada pemasangan yang belum dipastikan hasilnya dan kegagalan ini tidak menyebut keadaannya (agent tidak tersambung, misalnya), kalimat ketiganya: "Data tidak diubah, tetapi panel belum tahu keadaan sertifikat di server ini, karena sebuah pemasangan sertifikat di sana belum dipastikan hasilnya; pemasangan yang berhasil akan memastikannya.".
- Bila pesan agent di "Sebab" diawali "pengaturan sertifikat yang disimpan MySQL belum terbukti kembali seperti semula (<yang tidak bisa dibuktikan>), jadi MySQL yang dimulai ulang bisa memakai pengaturan sertifikat yang lain, atau menyala tanpa TLS; pemasangan yang berhasil membetulkannya (tekan Ulangi)", pemasangan itu gagal dan pengaturan sertifikat yang akan dipakai MySQL sesudah dimulai ulang belum pasti: perbaiki sebabnya, lalu tekan Ulangi.
- "Panel wajib memasang sertifikat MySQL di server ini, dan itu akan memutus akun tersebut. Ubah dulu akun itu supaya tidak memakai sertifikat klien (sebagai root MySQL: ALTER USER … REQUIRE SSL;) sesudah aplikasinya siap, lalu tekan Ulangi. Bila akun itu harus tetap memakai sertifikat klien, server ini tidak bisa dipakai sebagai master atau replika di panel.". Didahului pesan dari agent yang menyebut akun-akunnya.
- "Hasil pemasangan sertifikat MySQL di master <master> tidak diketahui, jadi belum pasti sertifikat mana yang dipakai MySQL. Sebab: <sebab>. Perbaiki sebabnya, lalu tekan Ulangi; sertifikatnya dipasang lagi.".
- "Panel sudah memasang sertifikat MySQL di master <master>, tetapi sesudah MySQL menyala sertifikat itu belum terbukti disajikan. Sebab: <sebab>. Login pemeriksaan dbpanel_cek tidak disentuh. Perbaiki sebabnya, lalu tekan Ulangi; bila tetap sama, mulai lagi Siapkan master di halaman server itu supaya sertifikatnya dipasang ulang.". Sebabnya pesan dari agent, atau "MySQL menyajikan sertifikat bernomor seri <nomor>, bukan <nomor> yang dicatat panel saat dipasang".
- "Sertifikat MySQL panel belum tercatat terpasang di master <master>, jadi login pemeriksaan dbpanel_cek tidak dibuat. Mulai lagi Siapkan master di halaman server itu.". Pekerjaan dari panel versi lama yang melewati tahap sertifikat.
- "Sertifikat MySQL tidak bisa dipasang di master <master>. Sebab: <sebab>. Data dan sertifikat lama tidak berubah, dan master tetap dipakai seperti sebelumnya. Perbaiki sebabnya, lalu tekan Ulangi.". Untuk server yang sudah menjadi master siap (Siapkan ulang). Bila pengembalian sertifikat lama juga gagal, kalimat ketiganya: "Sertifikat lama juga tidak berhasil dimuat kembali; periksa TLS MySQL di server itu.". Bila MySQL tidak bisa memuat sertifikat lama lagi (masa berlakunya sudah habis, misalnya), kalimat ketiganya: "Sertifikat lama tidak bisa dimuat kembali oleh MySQL, jadi MySQL di server itu sekarang memakai sertifikat baru, yang belum tercatat di panel.", dan bila MySQL memakai sertifikat dari panel yang pengaturannya belum tersimpan (juga pada Ulangi yang gagal lagi), kalimat ketiganya: "MySQL di server itu sekarang memakai sertifikat dari panel yang pengaturannya belum tersimpan: jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil, karena sertifikat lama (bisa yang sudah habis masa berlakunya) bisa dipakai lagi.". Bila agent tidak bisa memeriksanya, kalimat ketiganya: "Agent tidak bisa memeriksa apakah pengaturan sertifikat MySQL di server itu sudah tersimpan, jadi apa yang terjadi bila MySQL dimulai ulang belum diketahui: jangan mulai ulang MySQL di server itu sebelum Ulangi berhasil.". Bila MySQL tidak menjawab agent, kalimat ketiganya: "Agent tidak berhasil bertanya ke MySQL di server itu, jadi apakah pengaturan sertifikatnya sudah tersimpan belum diketahui. Bila MySQL itu masih berjalan dan tidak macet, jangan mulai ulang sebelum Ulangi berhasil. Bila mati, nyalakan; bila macet, mulai ulang; bila sambungannya penuh, tunggu; bila login admin ditolak, klik Hubungkan MySQL di halaman server itu.". Bila sebelumnya ada pemasangan yang belum dipastikan hasilnya dan kegagalan ini tidak menyebut keadaannya (agent tidak tersambung, misalnya), kalimat ketiganya: "Data tidak diubah, tetapi panel belum tahu keadaan sertifikat di server ini, karena sebuah pemasangan sertifikat di sana belum dipastikan hasilnya; pemasangan yang berhasil akan memastikannya.".
- "Agent di <server> versi lama dan belum bisa memeriksa sertifikat yang disajikan MySQL. Belum ada data yang diubah. Klik Pasang ulang agent di halaman server itu, jalankan perintahnya, lalu tekan Ulangi.".
- "pekerjaan tidak bisa dilanjutkan setelah pembaruan panel: <alasan>. Mulai lagi Siapkan master di halaman server itu.". Pekerjaan Siapkan master yang disimpan panel versi lama; Ulangi akan gagal dengan cara yang sama.

Sebab dari agent saat memeriksa sertifikat yang disajikan (tampil di dalam
teks di atas sebagai pesan dari agent):

- "direktori data MySQL tidak diketahui".
- "direktori data MySQL tidak bisa dibuka: <galat>".
- "berkas sertifikat MySQL panel tidak ada di server ini".
- "berkas sertifikat MySQL panel tidak lengkap di server ini: <galat>".
- "berkas sertifikat MySQL panel tidak bisa dibaca: <galat>".
- "<jalur> bukan direktori".
- "berkas sertifikat MySQL panel di server ini bukan sertifikat yang sah: <galat>".
- "kunci MySQL terpasang tidak cocok dengan sertifikat terpasang".
- "ssl_ca, ssl_cert atau ssl_key MySQL tidak menunjuk ke berkas di <direktori>".
- "MySQL menyajikan sertifikat bernomor seri <nomor>, bukan <nomor> yang terpasang di server ini".
- "MySQL menyajikan sertifikat bernomor seri <nomor> yang isinya berbeda dari yang terpasang di server ini".
- "MySQL tidak menyajikan sertifikat".
- "sambungan baru dengan verifikasi sertifikat untuk <alamat> gagal: <galat>".
- "sambungan tidak memakai TLS".
- "baca pengaturan TLS MySQL: <galat>".

**Mengganti akun di replika.**
Jawaban agent di replika saat akun sambungan replikasinya diganti, tampil sebagai pesan dari agent.

- "tidak ada pengaturan replikasi di server ini, jadi akunnya tidak bisa
  diganti; tidak ada yang diubah. Dari panel, jalankan Resync ulang".
- "replikasi di server ini mengikuti <sumber>, bukan sumber yang dipin (<sumber
  yang dipin>); akunnya tidak diganti dan tidak ada yang diubah. Dari panel,
  jalankan Resync ulang".
- "akun <akun> bukan akun replikasi per replika". Nama akun yang dikirim tidak
  berbentuk dbpanel_r<nomor server>_<8 heksa>; tidak ada yang diubah. Perbarui
  panel ke versi yang sama dengan agent ini, lalu ulangi.
- "thread SQL replikasi di server ini berhenti, sedangkan relay log masih berisi
  transaksi yang belum diterapkan; mengganti akun sekarang akan membuang
  transaksi itu, jadi akunnya tidak diganti. Dari panel, tekan "Start replika"
  supaya transaksi itu diterapkan, lalu ulangi; bila replikasi berhenti karena
  error, jalankan Resync ulang". Transaksi itu mungkin sudah tidak ada lagi di
  binary log master. Tombol Start replika ada di halaman replika ini selama
  replikasinya berhenti atau dihentikan; bila akun lama sudah ditolak, tombol
  itu bisa menampilkan error sambungan, tetapi thread SQL tetap jalan dan
  menerapkan transaksinya, lalu ulangi penggantian akun. Resync ulang menyalin
  ulang data replika dari master.
- "akun replikasi sudah diganti, tetapi thread IO replikasi gagal dijalankan
  kembali (START REPLICA IO_THREAD: <sebab>). Dari panel, tekan "Start
  replika"".
- "thread IO replikasi juga gagal dijalankan kembali (START REPLICA IO_THREAD:
  <sebab>). Dari panel, tekan "Start replika"". Tertulis di belakang sebab
  penggantian akunnya gagal.
- "relay log yang berisi transaksi yang belum diterapkan terbuang saat akun
  replikasi diganti (thread SQL berhenti di tengah perintah). Thread IO
  mengambil transaksi itu lagi sendiri dari master; bila thread SQL masih
  berhenti, tekan "Start replika". Bila master sudah tidak menyimpannya,
  replikasi berhenti dengan error: dari panel jalankan Resync ulang". Bisa juga
  tertulis di belakang sebab penggantian akunnya gagal.
- "akun replikasi per replika dikirim tidak lengkap (nama atau password kosong);
  tidak ada yang diubah. Perbarui panel ke versi yang sama dengan agent ini,
  lalu ulangi". Dari perintah mengarahkan ulang replika; perbarui panel, lalu
  ulangi.
- "perintah mysql.setReplicationAccount ditolak: perintah lain di server ini
  masih mengubah replikasi (misalnya menghentikan replikasi); tidak ada yang
  diubah. Ulangi sesudah perintah itu selesai". Penggantian akun menunggu
  sebentar saja; ulangi sesudah perintah yang lain selesai.

**Akun sementara untuk salinan.**
Jawaban agent di master tentang akun `dbpanel_dump_…` atau `dbpanel_klon_…`,
tampil sebagai pesan dari agent.

- "akun sementara <akun> ditolak: harus wajib TLS (REQUIRE SSL)". Agent tidak
  membuat akun salinan yang boleh login tanpa TLS; tidak ada yang diubah.
- "alamat akun sementara tidak valid: <alamat>; harus satu alamat IP replika,
  bukan nama atau pola, dan bukan alamat loopback, nol atau multicast".
  Periksa alamat server tujuan di panel.
- "akun <akun> sudah ada; agent tidak mengubah akun yang sudah ada (sandi dan
  haknya tetap)". Ulangi: panel membuat akun dengan nama baru.

**Salinan pertama sebagian database.**
Jawaban agent di replika saat menyalin, tampil sebagai pesan dari agent.

- "perintah mysql.dumpFrom ditolak: salinan pertama sebagian database butuh
  sandi login pemeriksaan (check_password); tidak ada yang diubah. Perbarui
  panel ke versi yang sama dengan agent ini, lalu ulangi". Replika sebagian
  tidak menerima akun dari master, jadi sebelum salinan pertamanya agent
  membuang akun `dbpanel_r…` dan `dbpanel_klon_…` yang tertinggal di server itu
  dan membuat ulang `dbpanel_cek` di sana. Perbarui panel, lalu ulangi.

**Sertifikat server sumber.**
Jawaban agent sebelum mengirim akun ke server MySQL lain, tampil sebagai pesan
dari agent. Berlaku untuk setiap permintaan yang membawa akun ke server lain
(salinan, replikasi, pengarahan ulang, kunci, promote, karantina, dan
pemeriksaan transaksi tertinggal): agent menolaknya bila permintaan itu tidak
meminta pemeriksaan sertifikat, juga bila versi panel dan agent berbeda. Yang
tidak ditolak: saluran replikasi yang sudah diatur tanpa verifikasi oleh versi
lama. Saluran itu tetap dijalankan tanpa memeriksa sertifikat master (Start
replika, perubahan filter database, start sampai GTID tertentu, menjalankan lagi
saluran lama sesudah pengarahan ulang atau promote gagal, dan sambungan ulang
MySQL sendiri) sampai panel mengarahkannya ulang dengan verifikasi
(**Perbaiki sambungan replikasi** di halaman replikanya, atau **Resync
ulang**). CLONE hanya memeriksa rantai sertifikat, bukan nama
host.

- "perintah <perintah> ditolak: sertifikat MySQL server sumber wajib diperiksa,
  dan permintaan ini tidak memintanya; tidak ada yang diubah. Perbarui panel ke
  versi yang sama dengan agent ini, lalu ulangi". Perbarui panel, lalu ulangi.
- "server sumber <alamat> menjawab dengan nama host atau server_uuid yang tidak
  wajar; tidak ada yang diubah. Periksa server di alamat itu, lalu ulangi".
  Pastikan alamat itu memang MySQL master Anda.

#### performance_schema

Tertulis: "performance_schema mati di master <server>."

Perbaikan: "Hapus performance_schema=OFF dari konfigurasi MySQL master, lalu
restart MySQL master di jam sepi."

#### Cadangan (backup)

Tertulis (kuning): "Folder cadangan master <server> belum diisi, jadi panel
tidak bisa melihat umur cadangan."

Perbaikan: "Isi folder cadangan di halaman server master, atau pastikan
sendiri ada cadangan terbaru." Caranya ada di panduan
"Memindahkan jadwal cadangan sesudah promote".

Atau tertulis (kuning), tanpa perbaikan: "Keadaan folder cadangan belum
diketahui (folder baru diubah, atau agent master belum melapor). Centang
bila Anda sudah memastikan sendiri cadangan terbaru ada." Tunggu sampai
kartu **Cadangan (backup)** di halaman server master menulis "Berkas
terbaru: … lalu, …", atau isi centang cadangan sesudah Anda memeriksa
sendiri cadangan terbaru di server master.

Tertulis (merah), salah satu dari:

- "Berkas terbaru di folder cadangan master <server> berumur <umur> (batas
  <jam> jam)."
- "Berkas terbaru di folder cadangan master <server> kosong (0 byte)."
- "Folder cadangan master <server> tidak berisi berkas."
- "Folder cadangan master <server> tidak bisa dibaca agent: <sebab>."
- "Folder cadangan <folder> berada di bawah direktori sistem dan tidak lagi
  diterima. Pilih folder lain di halaman server."

Di belakang teks pertama atau kedua bisa tertulis: "Folder ini berisi lebih
dari 10.000 berkas, jadi agent hanya memeriksa sebagian dan berkas yang
lebih baru bisa terlewat. Arahkan folder cadangan ke subfolder yang berisi
lebih sedikit berkas." Bila begitu, kerjakan saran itu dulu: berkas terbaru
mungkin ada tetapi tidak terlihat oleh agent.

Teks terakhir berarti folder itu disimpan sebelum panel menolak folder di
bawah direktori sistem (misalnya `/etc`, atau `/usr` selain `/usr/local`).
Arahkan alat cadangan ke folder lain, misalnya `/backup`, lalu isi folder
itu di kartu **Cadangan (backup)** halaman server master. Baris ini merah
tetapi tidak mematikan tombol: sampai folder diganti, promote terencana dan
bangun ulang meminta centang cadangan, dan berjalan bila Anda sudah
memastikan sendiri cadangan terbaru ada lalu mencentangnya. **Ulangi** dan
**Setujui** bangun ulang juga meminta centang itu selama bangun ulang belum
mulai membuang data master lama; sesudahnya keduanya berjalan tanpa
centang.

Perbaikan: "Jalankan cadangan master, atau betulkan folder cadangan di
halaman server master."

#### Persetujuan di server

Tertulis: "Persetujuan di server <server> belum diperiksa." atau "Belum
disetujui di server <server>."

Perbaikan: "Jalankan perintah di kotak Persetujuan di server pada halaman
ini, lalu klik Periksa lagi." Langkahnya ada di panduan
"Bangun ulang master lama".

#### Port MySQL master

Tertulis (kuning): "Port MySQL master <server> bisa dijangkau dari host
panel; sebaiknya hanya terbuka untuk replika."

Perbaikan: "Batasi port itu di firewall master hanya untuk alamat replika."

Tertulis (kuning), tanpa perbaikan: "Alamat master baru saja diubah; port
diperiksa lagi paling cepat pukul <jam>." Tunggu sampai jam yang tertulis,
lalu buka lagi halaman ini: panel memeriksa satu alamat per master setiap
sepuluh menit.

#### Log audit

Tertulis (kuning): "Log audit belum ditandai diteruskan ke server lain."

Perbaikan: "Teruskan journal host panel ke server lain
(systemd-journal-upload), lalu tandai di Pengaturan."

#### Cadangan panel.key

Tertulis (kuning): "panel.key belum ditandai sudah dicadangkan."

Perbaikan: "Cadangkan panel.key (README, "Cadangkan kunci panel"), lalu
tandai di Pengaturan."

Cadangkan `panel.key`, `panel.db` dan CA MySQL panel (`mysql-ca.crt`,
`mysql-ca.key`) bersama-sama: cadangan yang hanya berisi salah satunya tidak
cukup untuk memulihkan panel.

#### Daftar port replika

Berlaku untuk promote terencana. Baris ini hanya tampil, merah, selama agent
master melaporkan daftar port replikanya penuh (paling banyak 8 port; port
dipilih replika lewat `report_port`). Halaman server master menampilkan
peringatan yang sama. Agent versi lama tidak melaporkannya, jadi di sana baris
ini tidak tampil.

Tertulis (merah): "Daftar port replika di master <server> penuh sejak <waktu> (<jumlah> port), jadi agent menolak mengunci master ini untuk promote terencana."

Perbaikan: "Di server master jalankan sudo dbpanel agent forget-replica-port semua (tanda penuh dihapus, dan hanya port yang terbukti tidak dipakai yang dibuang). Lalu klik Periksa sekarang di halaman server itu dan muat ulang halaman ini. Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."

Di halaman server: "Daftar port replika di server ini penuh sejak <waktu> (<jumlah> port), jadi agent menolak mengunci server ini untuk promote terencana. Jalankan di server ini sudo dbpanel agent forget-replica-port semua, lalu klik Periksa sekarang. Bila daftarnya penuh lagi: pilih port yang boleh dibuang; bila port itu dipakai replika yang masih tersambung, lepas dulu replika itu (Lepas replika di panel; untuk replika di luar panel, hentikan replikasinya di server itu), karena port replika yang tersambung masuk daftar lagi; hapus port itu dengan sudo dbpanel agent forget-replica-port <port>, lalu jalankan lagi sudo dbpanel agent forget-replica-port semua (menghapus satu port saja tidak menghapus tanda penuh)."

#### Bekas replika

Berlaku untuk **Siapkan master**. Baris ini merah selama agent di server itu
melaporkan bukti bahwa server itu mungkin bekas replika atau bekas master; panel tidak menjadikan
server seperti itu master tanpa persetujuan root di server itu.

Tertulis: "Server ini bekas replika (<sebab>). Datanya salinan master lain,
jadi agent tidak menjadikannya master tanpa persetujuan root di server itu.
Bila master lama itu masih dipakai aplikasi, jangan jadikan server ini
master. Bila memang akan menjadi master: jalankan di server itu sudo dbpanel
agent set-role master, lalu mulai lagi Siapkan master." Sebabnya di sini
selalu "sumber yang dipin <alamat master lama>".

Di belakangnya bisa tertulis: "Master lama <server> masih tercatat di panel
sebagai master yang tersambung. Selama master itu dipakai aplikasi,
menjadikan server ini master membuat dua server menerima tulisan."

Bila laporan agent tidak menyebut apakah server itu bekas replika (agent versi lama, atau agent
sedang tidak bisa membaca MySQL di server itu), panel tidak bisa memastikan datanya salinan, apa pun
peran server itu; sumber yang dipin bisa saja master yang menggantikannya. Tertulis: "Server ini
dipin mengikuti <alamat sumber>. Agent di server itu tidak melaporkan apakah datanya hanya salinan
(agent versi lama, atau agent sedang tidak bisa membaca MySQL di server itu), jadi panel tidak bisa
memastikannya: bekas master bisa memuat data yang tidak ada di server lain. Jangan membuang data
server ini. Bila server di <alamat sumber> masih dipakai aplikasi, jangan jadikan server ini master.
Bila server ini memang akan menjadi master: jalankan di server yang akan dijadikan master sudo
dbpanel agent set-role master, lalu mulai lagi Siapkan master."

Di belakangnya bisa tertulis: "Server <server> masih tercatat di panel sebagai master yang
tersambung. Selama server itu dipakai aplikasi, menjadikan server ini master membuat dua server
menerima tulisan."

Perbaikan:

1. Pastikan master lama itu (pada teks terakhir: server di alamat yang
   disebut) tidak lagi dipakai aplikasi mana pun. Bila masih dipakai, berhenti: jangan jadikan server ini master. Dua server yang
   sama-sama ditulis aplikasi menyimpan data yang berbeda, dan panel tidak
   bisa menyatukannya lagi.
2. Bila server ini memang akan menjadi master: masuk ke server itu (cocokkan
   `hostname` dengan **Hostname** di halaman servernya di panel), lalu
   jalankan:

   ```sh
   sudo dbpanel agent set-role master
   ```

   Baca kalimat yang dicetak perintah itu, lalu ketik `ya` bila Anda setuju.
3. Muat ulang halaman, lalu mulai lagi **Siapkan master**.

Bila baris ini tertulis "Pesan dari agent <server> (bukan dari panel): …"
dan bukan kalimat di atas, itu kata agent apa adanya: replikasi masih
dikonfigurasi di server itu, atau agent tidak bisa memastikan server itu
bukan bekas replika, atau kunci promote server itu pernah diklaim kandidat.
Kalimat itu menyebut jalan keluarnya sendiri; ikuti yang tertulis di sana.
Baris ini merah untuk setiap jenis bukti dan baru hilang sesudah
`set-role master` di server itu (atau sesudah agent melaporkan bahwa buktinya
tidak ada).

### Replika yang tersambung di luar alur panel

Kapan dipakai: sesudah promote darurat ke replika yang belum pernah
tercatat di master lama (replika itu tersambung di luar alur panel kurang
dari 5 detik sebelum master mati), sehingga agent master lama menolak
karantina.

Yang terlihat: agent master lama sudah tersambung lagi, tetapi judul kotak
di halaman servernya tetap "Master lama (belum dikarantina; …)". Setiap kali
agent itu tersambung, panel mengirim karantina, dan agent menolaknya karena
master baru "tidak pernah tercatat sebagai replika server ini". Selama itu
MySQL master lama tidak dibuat baca-saja (read-only).

1. Pastikan tidak ada aplikasi yang bisa menulis ke master lama sebelum ia
   dinyalakan atau disambungkan lagi ke jaringan. Semua aplikasi harus sudah
   memakai **Alamat master baru** dari layar pengalihan. Bila MySQL master
   lama mati, biarkan mati sampai langkah 8.
2. Di halaman server master lama, buka **Detail teknis**. Lanjutkan hanya
   bila tertulis "Peran dipin: master".
3. Masuk ke master lama. Pastikan dulu Anda memang di master lama.
   Jalankan perintah ini; jawabannya harus sama dengan **Hostname** di halaman server master lama. Bila berbeda,
   berhenti: Anda berada di server lain.

   ```sh
   hostname
   ```

   Di server yang sama, lihat daftar replika yang pernah tersambung ke
   server itu:

   ```sh
   sudo cat /var/lib/dbpanel/replicas-seen
   ```

   Lanjutkan hanya bila host master baru tidak ada di daftar itu.
4. Di server yang sama (master lama), pin server itu sebagai dikarantina:

   ```sh
   sudo dbpanel agent set-role quarantined
   ```

   Perintah ini bertanya dulu. Baris pertamanya "Server ini: <nama host>.
   Peran sekarang: master. Peran baru: quarantined."; nama host itu harus
   sama dengan jawaban `hostname` di langkah 3. Lalu: "Setelah perintah ini:
   dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only)
   dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga
   sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server
   lain menjadi master. Untuk membatalkan: sudo dbpanel agent set-role
   master, lalu sudo dbpanel agent unlock-master." Bila benar, ketik `ya`
   lalu Enter. Perintah menulis "Peran diperbarui. Dalam beberapa detik
   agent membuat MySQL server ini baca-saja dan memasang kunci start."
   Agent yang berjalan lalu menulis kunci start dan membuat MySQL-nya
   baca-saja bila MySQL menyala. Bila MySQL master lama sedang menyala dan
   bisa ditulis, panel lalu membuka peringatan **Master lama sempat bisa
   ditulis**: itu benar, karena MySQL-nya tadi bisa ditulis. Langkah 9
   (**Periksa data tertinggal**) memeriksa tulisan itu dan menutup
   peringatannya.

5. Pin master baru sebagai sumbernya. Ganti `<host:port>` dengan **Alamat
   master baru** di layar pengalihan, persis seperti tertulis di sana. Bila
   layar itu sudah tidak ada, alamat yang sama tertulis sebagai **Alamat
   untuk replika** di halaman master baru. Alamat yang ditulis lain
   (misalnya alamat IP untuk nama host) membuat agent menolak karantina
   lagi.

   ```sh
   sudo dbpanel agent set-source <host:port>
   ```

6. Mulai ulang agent master lama. Begitu agent tersambung lagi, panel
   mengirim karantina sekali lagi, dan kali ini agent menerimanya.

   ```sh
   sudo systemctl restart dbpanel-agent
   ```

7. Di panel, muat ulang halaman server master lama. Judul kotaknya kini
   "Master lama (dikarantina sejak …)".
8. Bila MySQL master lama mati, baru sekarang boleh dinyalakan: sesudah
   langkah 7, dan sesudah **Detail teknis** di halaman servernya menulis
   "Kunci start: Terkunci".

   Dalam kedua keadaan (MySQL tadi mati atau sudah menyala), periksa di
   master lama bahwa MySQL-nya baca-saja. Jawabannya harus `1 1`: kedua
   angka harus 1.

   ```sh
   mysql -e 'SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only;'
   ```

9. Lanjutkan dengan panduan "Bangun ulang master lama", mulai dari
   **Periksa data tertinggal**: tulisan yang masuk ke master lama sebelum
   langkah 4 ditemukan di sana.

Langkah 6 dan 7 sudah dicocokkan dengan kode panel dan agent, tetapi belum
pernah dijalankan dari awal sampai akhir dengan panel dan dua agent. Bila
yang Anda lihat berbeda dari yang tertulis di sini, berhenti dan panggil
admin MySQL.

Bila salah satu pemeriksaan di atas tidak cocok, atau sebuah langkah gagal:
jangan sambungkan master lama ke aplikasi, dan panggil admin MySQL.

### Memakai bekas replika sebagai server mandiri

Kapan dipakai: sesudah **Lepas replika**, bila server itu akan dipakai
aplikasi sendiri, terpisah dari master lamanya. Replikasinya sudah
dihentikan dan pengaturannya dihapus, tetapi MySQL-nya tetap terkunci
baca-saja (read-only), juga setelah MySQL di-restart. Bila server itu
dihapus dari panel selagi mati, pengaturan replikasinya belum dihapus:
jalankan dulu sebagai root MySQL di server itu `STOP REPLICA; RESET REPLICA
ALL;`.

Kecuali server yang dilepas selagi promote ke server itu belum terbukti
selesai: server itu mungkin sudah menjadi master yang bisa ditulisi, jadi
jangan anggap ia baca-saja. Ikuti teks di halaman servernya.

Buka hanya bila server ini akan dipakai aplikasi sebagai server mandiri dan
master lamanya tidak lagi dipakai aplikasi mana pun. Bila master sedang
tumbang dan replika ini harus menggantikannya, jangan lewat jalan ini: pakai
Promote darurat, yang juga mengkarantina master lama.

Dua server yang sama-sama ditulis aplikasi menyimpan data yang berbeda, dan
panel tidak bisa menyatukannya lagi.

1. Pastikan syarat di atas terpenuhi. Bila halaman master lama menulis
   "Diduga tumbang", berhenti dan ikuti panduan "Promote darurat". Bila
   halaman server itu menulis bahwa pelepasannya belum selesai, tunggu
   sampai tulisan itu hilang.
2. Masuk ke server bekas replika itu. Pastikan dulu Anda memang di server
   itu. Jalankan perintah ini; jawabannya harus sama dengan **Hostname** di
   halaman server itu di panel. Bila berbeda, berhenti: Anda berada di
   server lain.

   ```sh
   hostname
   ```

3. Di server itu, jalankan perintah ini. Agent mencetak satu kalimat
   tentang server ini (bahwa ia bekas replika, dan bahwa dua server yang
   sama-sama ditulis aplikasi menyimpan data yang berbeda); baca kalimat
   itu, lalu ketik `ya` bila diminta. Perintah ini baru mencatat peran
   master; MySQL-nya masih terkunci.

   ```sh
   sudo dbpanel agent set-role master
   ```

4. Lalu buka kuncinya. Perintah ini menjawab bahwa MySQL server ini bisa
   ditulis lagi dan tetap begitu sesudah MySQL di-restart. Di bekas replika
   yang baru diberi peran master perintah ini tidak bertanya apa-apa; bila
   ia bertanya (misalnya karena masih ada kunci promosi lama), baca
   pertanyaannya dulu dan jangan menjawab `ya` bila Anda tidak yakin.

   ```sh
   sudo dbpanel agent unlock-master
   ```

5. Baru sesudah itu arahkan aplikasinya ke server ini.

Agent versi 0.2.0 atau yang lebih lama belum punya langkah `set-role master`
untuk bekas replika. Di server seperti itu, buka kuncinya lewat MySQL
(setelah langkah 1 dan 2 di atas): masuk ke MySQL sebagai root MySQL
(misalnya lewat `sudo mysql`, atau `mysql -u root -p` bila root MySQL
memakai kata sandi), lalu periksa bahwa MySQL-nya masih terkunci. Jawabannya
`1 1`: kedua angka harus 1.

```sql
SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only;
```

Buka kuncinya, di MySQL yang sama:

```sql
SET PERSIST super_read_only=OFF;
SET PERSIST read_only=OFF;
```

`SET PERSIST` (bukan `SET GLOBAL`) membuat perubahan itu bertahan saat MySQL
di-restart: dbpanel mengunci dengan `SET PERSIST` dan baris
`read_only`/`super_read_only` di blok my.cnf-nya, dan nilai yang di-PERSIST
menang atas my.cnf. Periksa lagi dengan perintah `SELECT` tadi; jawabannya
kini harus `0 0`. Baru sesudah itu arahkan aplikasinya ke server ini.

Bila salah satu pemeriksaan di atas tidak cocok, atau sebuah langkah gagal:
jangan arahkan aplikasi ke server ini, dan panggil admin MySQL.

### Pemasangan agent berhenti

Kapan dipakai: perintah pemasangan agent yang disalin dari halaman server berhenti dengan pesan galat di server database.

Bila perintah pemasangan agent berhenti dengan "error: 429", panel sedang membatasi permintaan dari alamat itu. Tunggu satu menit, lalu jalankan lagi.

Bila pairing gagal dengan "pemasangan gagal: token ditolak oleh panel", token itu kedaluwarsa, sudah dipakai atau salah, dan tidak bisa dipakai lagi. Buat token baru dari halaman server (bila server itu sudah pernah terpasang dan tombol Buat token baru tidak ada, klik Pasang ulang agent) lalu jalankan perintah barunya.

Bila pairing berhenti sesudah panel menjawab, atau skrip pemasang menulis "Pairing gagal; token pairing ini mungkin sudah terpakai. Ikuti petunjuk di atas.", tokennya sudah atau mungkin sudah terpakai: jangan ulangi perintah yang sama. Baca baris galat di atasnya dan ikuti jalan keluarnya: "Buka halaman server ini di panel: bila ada tombol Buat token baru, klik itu; bila tidak, klik Pasang ulang agent. Lalu jalankan perintah pemasangan yang ditampilkan di server ini." Di host panel sendiri jalan keluarnya menjalankan ulang install.sh di host panel; memulai ulang dbpanel-agent saja belum tentu cukup.

Bila service dbpanel-agent berhenti dengan "agent belum dipasangkan. Buka halaman server ini di panel (Tambah server bila belum ada) dan jalankan perintah pemasangan yang ditampilkan; bila tidak ada perintah, klik Buat token baru, atau Pasang ulang agent bila server ini pernah terpasang. Di host panel: jalankan ulang install.sh.", agent itu belum dipasangkan: lakukan yang ditulis.

### Replika yang ditahan sesudah promote batal

Kapan dipakai: baris replika berstatus **Ditahan sesudah promote batal**, atau halaman replikanya menulis "Promote ke server ini dibatalkan pada …".

Agent di server itu menahan replikasinya sesudah promote ke server itu dibatalkan, karena belum terbukti server itu tidak memuat transaksi sendiri. Panel tidak pernah memutuskan bahwa tahanan itu selesai: hanya agent yang membuktikannya, saat **Start replika** ditekan. Status ini membuka peringatan replikasi berhenti, seperti **Berhenti** dan **Berhenti (di luar panel)**; **Dihentikan** tidak membukanya.

Halaman replika menulis kalimat ini, lalu satu jalan keluar yang berlaku saat itu:

"Promote ke server ini dibatalkan pada <waktu>. Sejak itu server ini tidak menerima data dari master. Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri."

- Master terbaca dan tidak terkunci untuk server ini: "Jalan keluarnya: "Start replika". Agent membandingkan dulu isi server ini dengan master; bila berbeda ia menolak, dan jalannya "Resync ulang"."
- Ada kunci promote terencana ke server ini: "Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote <nomor pekerjaan>."
- Master tidak tersambung atau laporannya tidak baru: "Master tidak tersambung. Bila master hidup lagi: "Start replika". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak <waktu> tidak ikut."
- Pengaturan replikasi server ini sudah tidak ada: "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: "Resync ulang". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."

Jalan pertama bila master mati adalah Promote darurat dari halaman master: halaman itu menawarkan server yang ditahan ini bila tidak ada replika lain yang terdaftar di panel (bila ada, halaman itu menyebut replika itu), mencatat promosinya, dan mengarantina master lama begitu ia tersambung lagi. Selama catatan kunci promote masih berdiri, promote darurat ditolak untuk setiap kandidat sampai tenggat yang disebut penolakannya (sekitar 31 sampai 46 menit); menunggu itu jalan yang biasa, jadi tekan lagi sesudah waktu itu. Jalan root di bawah hanya untuk master yang memang mati dan tidak lagi dipakai aplikasi, dan hanya bila agent server ini atau panelnya sama sekali tidak bisa dipakai. Urutannya: master lama dikarantina lebih dulu, baru server ini dijadikan master; bila dibalik dan MySQL master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama masih menyala dan bisa dijangkau, jalankan lebih dulu di servernya, segera dan juga selagi MySQL-nya mati, lalu ketik `ya` bila diminta:

```
sudo dbpanel agent set-role quarantined
```

Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Perintah itu hanya menulis pin; hanya bila sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup. Lalu, di server yang ditahan itu, ketik `ya` bila diminta:

```
sudo dbpanel agent set-role master
```

Lalu buka server itu:

```
sudo dbpanel agent unlock-master
```

Sesudah jalan root itu panel tidak tahu server itu sudah menjadi master dan tidak punya promosi yang bisa dikarantinakan; halaman replika itu tidak punya langkah untuk menyamakan topologinya atau untuk replika lain milik master lama, jadi hubungi administrator MySQL untuk itu. Jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server itu sudah menjadi master, jadi promote itu bisa menghasilkan master kedua yang ikut menerima tulisan.

Bila server yang ditahan itu dipin karantina di servernya, halaman tidak menulis kalimat di atas, tetapi: "Promote ke server ini dibatalkan pada <waktu>, dan server ini sekarang dipin karantina di servernya. Untuk membuang isinya dan menyalinnya ulang dari master (hanya database yang dipilih untuk replika ini): "Resync ulang" di halaman ini, disetujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak "Resync ulang" karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal"." Perintah untuk membatalkan karantina itu, di server itu:

```
sudo dbpanel agent set-role replica
```

**Start replika** mengirim login pemeriksaan (`dbpanel_cek`) dan sandinya ke
agent, supaya agent bisa membuktikan isi server ini. Bila agent melepas
tahanan, panel menulis: "Agent membuktikan server ini tidak memuat transaksi
sendiri; replikasi dijalankan lagi." Bila agent menolak, panel menulis pesan
agent itu apa adanya, diberi label sebagai pesan agent, bukan pesan panel.

Promote terencana menolak replika yang ditahan sebagai kandidat dengan alasan: "Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu". Selama server ditahan, jangan pakai **Detail teknis** atau database di server itu untuk menilai apakah datanya utuh: hanya agent yang membuktikannya.

Selain empat kalimat di atas, halaman menulis jalan keluar lain menurut
keadaan barisnya. Bila barisnya **Gagal** atau **Perlu dibangun ulang**:
"Jalan keluarnya: "Resync ulang", selagi master tersambung. Isi server ini
disalin ulang dari master (hanya database yang dipilih untuk replika ini), lalu agent melepas penahanannya. Bila master memang
mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server
mana yang bisa dipromosikan." Bila barisnya **Perlu diarahkan ulang** (master
topologi sudah berganti): "Master topologi ini sudah berganti. Jalan
keluarnya: "Arahkan sekarang", selagi master baru tersambung. Agent
membandingkan dulu isi server ini dengan master baru; bila berbeda, baris ini
menjadi "perlu dibangun ulang" atau "gagal" dan jalannya "Resync ulang"."

Bila server itu tidak punya kanal replikasi dan masternya sudah berganti:
"Master topologi ini sudah berganti dan server ini tidak punya kanal
replikasi. Jalan keluarnya tiga langkah: (1) "Lepas replika" di halaman ini;
(2) di server ini jalankan sudo dbpanel agent set-source <host:port master
baru>; (3) "Buat replika" dari halaman master baru dengan server ini sebagai
tujuan; isinya disalin ulang dari master baru (hanya database yang dipilih untuk replika ini)." Bila alamat master yang
tersimpan di panel tidak berbentuk alamat yang sah, kalimatnya: "Master
topologi ini sudah berganti dan server ini tidak punya kanal replikasi. Jalan
keluarnya tiga langkah: (1) "Lepas replika" di halaman ini; (2) di server ini
jalankan sudo dbpanel agent set-source dengan alamat master baru (host:port);
alamat yang tersimpan di panel tidak berbentuk alamat yang sah, jadi panel
tidak menuliskannya di sini: baca alamatnya di halaman master baru dan
perbaiki di sana bila salah; (3) "Buat replika" dari halaman master baru
dengan server ini sebagai tujuan; isinya disalin ulang dari master baru (hanya database yang dipilih untuk replika ini)."
Kedua bentuk itu disusul kalimat ini, yang hanya berlaku bila agent menolak:
"Bila agent menolak langkah 1 atau langkah 3 dengan kalimat yang menyebut sudo
dbpanel agent set-role quarantined, server ini masih menyimpan catatan promote
yang belum selesai. Ikuti jalan yang disebut agent itu: jalankan di server ini
sudo dbpanel agent set-role quarantined; bila langkah 1 yang ditolak, tekan
"Lepas replika" lagi, jalankan di server ini perintah sudo dbpanel agent
approve yang disebut penolakannya, tekan "Lepas replika" sekali lagi, lalu
lanjutkan ke langkah 2 (sudo dbpanel agent set-source) dan langkah 3. Bila
langkah 3 yang ditolak, ulangi "Buat replika" dari halaman master baru.
Setujui "Buat replika" di server ini dengan sudo dbpanel agent approve yang
ditampilkan panel." Panel tidak bisa membaca apakah agent menyimpan catatan
promote, jadi kalimat itu tampil di tiap keadaan itu.

Bila server yang ditahan dipin karantina di servernya dan halaman tidak menawarkan **Resync ulang**: "Promote ke server ini dibatalkan pada <waktu>, dan server ini sekarang dipin karantina di servernya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal" dan halaman ini menunjukkan jalan keluarnya."

Menjalankan **Start replika** hanya melepas tahanan bila agent membuktikan server itu tidak memuat apa pun di luar masternya; bila terbukti, catatan promote dan catatan tahan dihapus. Bila agent menolak, server tetap ditahan dan **Resync ulang** adalah jalannya. Untuk membuang tulisan server yang ditahan dengan sengaja, agent menolak perintah pemuatan dengan kalimat yang menyebut jalan root: jalankan di server itu sudo dbpanel agent set-role quarantined, ulangi pemuatan dari panel, dan setujui di server itu dengan sudo dbpanel agent approve yang ditampilkan panel. Pertanyaan yang dilihat root adalah pertanyaan replika ke karantina; untuk membatalkannya jalankan sudo dbpanel agent set-role replica. Perintah set-role quarantined tidak menghapus catatan promote maupun catatan tahan; keduanya dihapus oleh pemuatan yang selesai. Baris replikanya tetap "Ditahan sesudah promote batal", juga sesudah Resync ulang yang ditolak.

Replika yang terkunci dan masih menyimpan catatan promote ditahan agent apa
pun keadaan replikasinya, dan Lepas replika pada server seperti itu ditolak
agent. Sesudah agent diperbarui, tiap replika terkunci yang masih menyimpan
catatan promote lama dihentikan replikasinya dalam satu putaran penjaga dan
tampil "Ditahan sesudah promote batal"; jalan keluarnya Start replika di
halaman replikanya, yang melepasnya bila server itu tidak memuat apa pun di
luar masternya.

Bila kata sandi replikasi yang tersimpan di panel tidak bisa dibuka, tidak ada
jalan keluar dari panel: Start replika dijawab "Panel tidak bisa menyiapkan
akun master yang dipakai agent untuk membandingkan server ini dengan master,
jadi "Start replika" tidak dikirim dan server ini tetap ditahan. Pastikan
agent master dan agent server ini tersambung, lalu tekan lagi. Bila server
master belum punya sertifikat MySQL dari panel, jalankan dulu Pasang
sertifikat MySQL di halaman server master. Bila tetap ditolak, "Resync ulang"
juga tidak akan berjalan; penyebabnya tercatat di log layanan panel dan perlu
ditangani administrator panel." Mengatur ulang akun itu dari panel belum
dibangun.

### Alamat replika berubah

Kapan dipakai: replikasi berhenti dengan error 1045 atau 1130, atau halaman
replika menulis bahwa master menolak akun replika ini. Penyebab yang paling
umum adalah alamat IP replika berubah (misalnya DHCP memberi alamat baru):
master hanya menerima akun replika itu dari alamat lamanya.

Buka halaman replika itu, lalu tekan **Perbaiki sambungan replikasi**, lalu
**Ya, perbaiki**. Data tidak disalin ulang, dan aplikasi di master tidak
terganggu.

Yang dikerjakan panel: memeriksa sambungan; bila alamat replika berubah,
mencatat alamat barunya dan memasang sertifikat MySQL baru di replika; membuat
akun replikasi baru di master; memasangnya di replika; lalu membuktikan
sambungannya. Akun lama dihapus hanya sesudah sambungan baru terbukti. Bila
pekerjaan gagal, baca pesannya, perbaiki sebabnya, lalu tekan **Ulangi**.

Pekerjaan itu juga menyalakan kembali replikasi yang sengaja dihentikan dengan
**Stop replika**. Bila replikasi itu harus tetap berhenti, tekan **Stop
replika** lagi sesudah pekerjaannya selesai.

Tombol itu tidak ada selagi replika itu punya pekerjaan yang belum selesai,
ditahan atau dikarantina, perlu diarahkan atau dibangun ulang, atau mengikuti
sumber lain dari master topologinya; juga selagi promote topologi itu belum
selesai. Bila binlog yang dibutuhkan sudah dibuang master (error 1236),
jalannya **Resync ulang**.

### Versi MySQL yang belum diuji

Kapan dipakai: panel menandai sebuah server "versi belum diuji" atau "versi belum bisa dipastikan", atau Anda akan memakai MySQL selain yang ada di tabel "Versi MySQL yang diuji" di README (8.0 dan 9.7).

#### Yang tampil pada versi yang belum diuji

Panel tidak menolak pekerjaan hanya karena versinya belum diuji. Anda yang memutuskan.

- Saat **Hubungkan MySQL**: peringatan "MySQL di <server> versi <versi> belum diuji dengan panel. Yang sudah diuji: MySQL 8.0 dan 9.7 dari Oracle. Artinya panel belum pernah dicoba dengan versi itu, jadi bisa ada langkah yang tidak berjalan semestinya. Anda yang memutuskan lanjut atau tidak." dengan centang wajib "Saya mengerti MySQL versi <versi> belum diuji, dan tetap ingin menghubungkannya." Persetujuan itu masuk catatan audit (siapa, kapan, server, versi) dengan keterangan "versi belum diuji yang disetujui".
- Bila akun dikirim tanpa centang, panel menjawab "Panel belum menerima akun ini. Di formulir Hubungkan MySQL, centang pernyataan tentang versi yang belum diuji, isi lagi kata sandi MySQL (bila akun itu memakainya), lalu klik Hubungkan MySQL." Kata sandi MySQL memang harus diketik lagi.
- Halaman server dan daftar server memberi tanda "versi belum diuji".
- Halaman konfirmasi promote dan form **Buat replika** yang menyangkut server itu mengulang peringatannya, tanpa centang tambahan. Halaman **Bangun ulang** mengulang peringatan untuk master barunya.
- Bila server yang tadinya diuji berubah versi menjadi belum diuji (misalnya MySQL ditingkatkan), tanda muncul dan satu peringatan **Versi MySQL belum diuji** dibuat: "MySQL di <server> sekarang versi <versi>, yang belum diuji dengan panel (yang sudah diuji: MySQL 8.0 dan 9.7 dari Oracle). Panel tidak menolak pekerjaan hanya karena versinya belum diuji, tetapi replikasi antarseri yang berbeda ditolak. Anda yang memutuskan lanjut atau tidak." Telegram dikirim sekali; perubahan versi berikutnya selagi peringatan masih terbuka hanya memperbarui isinya. Peringatan ditutup saat versinya diuji lagi.

#### Versi belum bisa dipastikan

Agent yang belum diperbarui tidak bisa mengatakan apakah versinya sudah diuji. Untuk seri 8.0 dan 9.7 tandanya "versi belum bisa dipastikan", tanpa centang, dan peringatannya meminta Anda memperbarui agent di server itu (**Pasang ulang agent** di halaman server). Sesudah agent diperbarui, panel membaca versinya lagi. Server panel sendiri tidak punya tombol itu; agent-nya diperbarui bersama panel.

Untuk seri lain, agent lama tetap membuat server ditandai "versi belum diuji". Bila panel menjawab bahwa akun belum diterima, agent lama itu bisa saja sudah menyimpan akunnya. Hubungkan lagi dengan centang. Di server yang sudah tersambung, daftar database dan hak akun yang tampil bisa masih yang lama sampai Anda menekan **Segarkan**.

#### Percona, turunan lain, dan MariaDB

- Percona (dikenali dari keterangan versinya) bisa disambungkan tanpa centang, dan ditandai "versi belum diuji": "MySQL di <server> versi <versi> bukan MySQL dari Oracle (turunan seperti Percona). Panel ini dibuat untuk MySQL dari Oracle: di server itu Siapkan sebagai master, Buat replika ke server itu, Resync ulang, dan Bangun ulang akan ditolak." Bila berubah menjadi turunan sesudah diuji, peringatannya: "MySQL di <server> sekarang versi <versi>, bukan MySQL dari Oracle (turunan seperti Percona). Panel ini dibuat untuk MySQL dari Oracle: di server itu Siapkan sebagai master, Buat replika ke server itu, Resync ulang, dan Bangun ulang akan ditolak."
- Percona di luar seri 8.0 dan 9.7 bisa meminta centang versi belum diuji sebelum pertama kali tersambung, karena panel belum tahu itu Percona. Teks turunan baru tampil sesudah tersambung.
- Batas: panel hanya mengenali turunan yang keterangan versinya memuat "percona" atau "mariadb". Produk turunan MySQL lain yang melaporkan versi 8.0.x atau 9.7.x diperlakukan seperti MySQL biasa, tanpa peringatan apa pun. Pastikan sendiri produk apa yang berjalan di server itu.
- MariaDB dan MySQL di bawah 8.0.26 tidak didukung, dan panel tidak memberi tanda "belum diuji" untuk keduanya. MariaDB, dan MySQL sebelum 8.0.22, sudah gagal di **Hubungkan MySQL** dengan galat mentah dari server (misalnya saat membaca gtid_executed atau status replika); akunnya tidak disimpan. MySQL 8.0.22 sampai 8.0.25 bisa tersambung, tetapi Siapkan master dan Buat replika menolaknya dengan "versi MySQL tidak didukung (butuh Oracle MySQL 8.0.26 ke atas)". Apa pun galatnya, artinya sama: panel ini tidak mendukung server tersebut.

#### Batas yang diketahui untuk MySQL 9

- Akun aplikasi yang memakai mysql_native_password tidak bisa masuk di MySQL 9, karena plugin itu sudah dihapus. Ubah akunnya ke caching_sha2_password sebelum pindah. Panel tidak memeriksa akun aplikasi Anda.
- Hal yang sama berlaku untuk akun admin yang Anda berikan di Hubungkan MySQL, dan untuk dbpanel_cek yang dibuat panel versi lama di server yang bawaannya mysql_native_password. Untuk dbpanel_cek, log Siapkan master dan Buat replika menyebut perintah perbaikannya.
- Master dan replika harus seseri. Campuran 8.0 dengan 9.7, atau 9.0 dengan 9.7, ditolak.
- Peningkatan data MySQL 8.0 ke 9 di tempat (in-place) belum diuji.
- Versi 9.7.4 diuji memakai build resmi MySQL dengan sebagian uji otomatis, bukan dengan paket yang dipasang di server.

#### Pasang MySQL 9.7 lewat panel

Pemasangan ini belum pernah dibuktikan dengan memasang paket sungguhan. Yang diperiksa baru daftar isi repositori resmi MySQL. Di Ubuntu 24.04, 9.7 diambil dari repositori itu, yang tidak punya paket arm64. Cara paling aman: pasang MySQL sendiri di server tujuan, lalu hubungkan di halaman servernya (**Hubungkan MySQL**). Bila belum memulai apa pun, sesudah itu buka halaman master, klik **Buat replika**, dan pilih server tersebut. Bila pekerjaan Buat replika sudah gagal di tahap Pasang MySQL, buka pekerjaan itu dan klik **Ulangi dari tahap ini**. Teks lengkap penolakannya ada di README, bagian "Buat replika".

- "MySQL tidak dipasang: panel tidak bisa memasang MySQL ...": repositori resmi tidak melayani arsitektur atau rilis sistem operasi server itu. Pasang MySQL secara manual, hubungkan di halaman server (**Hubungkan MySQL**), lalu klik **Ulangi dari tahap ini** pada pekerjaan yang gagal.
- "MySQL tidak dipasang: mysql-community-server di repositori server ini ...": repositori di server itu menawarkan seri lain. Jalankan perintah yang disebut di teksnya, lalu klik **Ulangi**. Bila tetap begitu, pasang manual seperti di atas. Sesudah penolakan ini repositori MySQL tetap terpasang di server itu, tanpa paket server.
- Bila apt menolak paket mysql-apt-config karena versi yang terpasang lebih baru, perintah sudo apt-get purge mysql-apt-config lalu **Ulangi** diharapkan menyelesaikannya (belum dicoba).
- "... belum bisa memasang MySQL 9.7 ...": agent di server tujuan belum diperbarui. Pilih **Pasang ulang agent** di halaman server, lalu klik **Ulangi**.

## Catatan audit

Menu **Audit** mencatat setiap tindakan yang mengubah sesuatu: login
berhasil dan gagal, logout, perubahan pengaturan, tes Telegram, Siapkan
master, Buat replika, tambah dan lepas database, setujui/ulangi/batalkan
pekerjaan, serta semua tombol di "Kontrol replika". Setiap baris berisi
waktu, pengguna, IP, tindakan, target, dan hasilnya (berhasil, atau alasan
ditolak); sandi dan token tidak pernah dicatat. Untuk pekerjaan yang dimulai
lewat dialog konfirmasi, rinciannya juga memuat apa yang ditampilkan dan
disetujui: "database ditampilkan", "database disetujui", "sidik daftar
disetujui (SHA-256)" (atas nama database yang disetujui, diurutkan, satu
nama per baris), "koneksi tersisa disetujui", "penghapusan data disetujui",
"pernyataan Buka master dicentang", "pernyataan Teruskan promote dicentang",
dan "transaksi hanya di master yang ditampilkan". Jumlah yang ditampilkan
ditulis "tidak diketahui" bila halaman tidak mengetahuinya atau tidak
mengirimnya. Pemasangan agent yang gagal
sesudah tokennya terbukti sah dicatat juga, dengan hasil "pemasangan agent
gagal di tahap <tahap>: <sebab>". Perintah `reset-password` dan
`reset-local-agent` di host panel dicatat dengan pengguna "perintah server"
(tanpa kata sandinya; baris itu tidak disalin ke journal panel). Perubahan pengaturan
dicatat dengan nilai lama dan barunya (untuk token bot hanya "diubah");
chat id, alamat dasar panel dan folder cadangan dicatat utuh, lama dan
baru. Isi rincian tiap baris
dibatasi (16 KiB); untuk tindakan yang ditolak atau gagal hanya nama isian
dan panjang nilainya yang dicatat, dan login gagal dengan nama pengguna
yang tidak ada dicatat sebagai `(tidak dikenal)` dengan hash pendek (hash
itu hanya ada di `panel.db`, tidak di salinan journal, karena nama yang
diketik bisa saja sandi). Saring
menurut server dan tanggal. Bila hasil sebuah tindakan berasal dari pesan
error agent, kutipan data di dalamnya disensor (lihat "Sensor kutipan data"
di "Pemantauan"). Catatan tidak bisa diubah atau dihapus lewat
panel dan tidak dipangkas; ia ikut tersimpan di `panel.db`, jadi ikut
dicadangkan bersamanya. Penjagaannya ada di dalam `panel.db` sendiri, jadi
catatan ini tahan ubah terhadap aplikasi, bukan terhadap root di host panel
(yang bisa mengubah berkasnya).

Setiap baris juga membawa hash SHA-256 atas isinya dan hash baris
sebelumnya (rantai hash). Bagian atas halaman **Audit** menunjukkan "Rantai
utuh sampai #4521" atau "Rantai putus di #3100": baris pertama yang tidak
cocok lagi dengan rantai. Itu bisa baris yang diubah atau disisipkan, atau
baris sesudahnya (bila pengubah ikut menghitung ulang hash baris yang ia
ubah, atau bila sebuah baris di tengah dihapus). Status ini diperiksa paling
sering sekali per menit. Pemeriksaan yang sama dari baris perintah (hanya
membaca `panel.db`; keluar 0 bila utuh, 1 bila putus atau tidak bisa
diperiksa, 2 bila argumennya salah; jalankan sebagai pengguna `dbpanel`,
karena root ditolak):

```sh
sudo -u dbpanel dbpanel panel audit-verify
```

Batas rantai ini perlu dipahami. Hash-nya tidak memakai kunci rahasia: siapa
pun yang bisa menulis `panel.db` bisa menghitung ulang semua hash dari baris
yang ia ubah sampai akhir, dan hasilnya tetap "Rantai utuh". Menghapus
baris-baris *terakhir* juga tidak memutus rantai. Kedua hal itu hanya
ketahuan dengan membandingkan isi `panel.db` dengan salinan kedua: setiap
catatan juga ditulis ke log panel (`journalctl -u dbpanel-panel`, pesan
`audit`, dengan `stored=false` bila basis data menolak catatan itu),
termasuk penolakan pairing agent (`agent_pair`). Salinan itu membawa `ts`
persis seperti tersimpan dan `hash` barisnya: baris di `panel.db` yang
hash-nya tidak sama dengan `hash` terakhir di journal, atau yang hilang
dari ujung rantai, menandakan catatan diubah atau dihapus. Log itu
bisa dibaca anggota grup `adm` dan `systemd-journal` di host panel, lebih
luas daripada `panel.db` (0600), jadi batasi keanggotaan grup itu.

Salinan journal itu juga punya batas: ia ada di host yang sama, jadi root
di host panel bisa mengubah atau menghapusnya juga, dan journald membuang
log lama sesuai batas ukuran dan umurnya (bawaan sistem, sering hanya
beberapa minggu). Bila catatan audit perlu bertahan terhadap root di host
panel, teruskan journal ke server log lain (misalnya lewat rsyslog atau
`systemd-journal-remote`) dan bandingkan dari sana.

Saat panel versi ini pertama kali dijalankan, rantai dihitung sekali untuk
catatan lama (migrasi 0009; 10.000 catatan butuh kurang dari satu detik).

## Pembaruan

Perbarui **panel dulu, lalu agent**. Jalankan ulang `install.sh` di host
panel (perintah yang sama dengan "Pasang panel"). Skrip:

1. memasang binary baru;
2. menghentikan `dbpanel-panel`;
3. membuat pengguna `dbpanel` bila belum ada;
4. bila panel sebelumnya berjalan sebagai root dengan berkas langsung di
   `/etc/dbpanel` dan `/var/lib/dbpanel`, memindahkan `panel.db`, `bin/`,
   `ca.*`, `mysql-ca.*`, `web*`, `panel.key` dan `admin-initial-password`
   ke subfolder `panel/` (isi tidak berubah, jadi sertifikat, pin, dan
   sandi tetap), lalu memberikan subfolder itu ke `dbpanel`; berkas agent
   di `/etc/dbpanel` (akun MySQL tersegel, kebijakan lokal, pin `role` dan
   `source`) tidak disentuh;
5. menulis unit systemd baru; bila `/etc/dbpanel/agent.yaml` belum ada,
   melepas agent server host panel di database (`dbpanel panel
   reset-local-agent`, sebagai `dbpanel`) supaya panel menulis token baru;
   lalu menyalakan panel sebagai `dbpanel`;
6. menunggu (paling lama 60 detik) token yang ditulis panel untuk servernya
   sendiri, menyalinnya (dibaca sebagai `dbpanel`) ke
   `/etc/dbpanel/local-pair-token` (0600 root),
   lalu menyalakan `dbpanel-agent`, yang berpasangan dengan token itu lalu
   berjalan. Agent tertanam versi lama digantikan agent ini; server host
   panel tetap baris yang sama (riwayat dan pemantauannya tetap).

Tiap langkah memeriksa keadaannya dulu, jadi skrip aman dijalankan ulang,
juga bila terputus di tengah jalan. Selama itu panel mati beberapa detik;
agent di server lain tersambung kembali sendiri.

Agent di server database yang terlalu lama untuk pemantauan ditandai **perlu dimutakhirkan** di kolom
**Versi agent** daftar **Server**, dan statusnya **Agent perlu
dimutakhirkan**. Untuk memutakhirkannya:

1. Buka halaman server itu, klik **Pasang ulang agent** (dengan kata sandi
   panel).
2. Jalankan perintah pemasangan yang ditampilkan di server database itu.
   Perintahnya ditampilkan sekali dan berlaku 15 menit; bila hilang, klik
   **Buat token baru** di halaman server itu.
3. Agent baru terhubung dan pemantauan mulai dalam beberapa detik.

**Sebelum memperbarui panel, selesaikan atau batalkan dulu pekerjaan Buat
replika, Resync ulang, Bangun ulang, Tambah database dan Lepas database yang
belum selesai.**

**Setelah memperbarui panel ke versi dengan HTTPS dan sertifikat MySQL,
pasang ulang agent di setiap server database** dengan langkah di atas
(tidak perlu di host panel: `install.sh` sudah memasang agent-nya). Agent
lama tetap terhubung dan dipantau, tetapi tidak mengenal perintah
sertifikat MySQL. Panel lalu menandainya **perlu dimutakhirkan**.
**Buat replika** dan **Resync ulang** dari master yang
belum punya sertifikat dari panel berhenti di tahap **Periksa master**;
jalankan **Pasang sertifikat MySQL** di halaman server master dulu.
**Siapkan master**, **Pasang sertifikat MySQL**,
serta **Buat replika**/**Resync ulang**
dengan agent lama di server itu gagal dengan "Agent di <server> versi
lama dan belum mengenal sertifikat MySQL. Klik Pasang ulang agent di
halaman server itu, jalankan perintahnya, lalu Ulangi." Perintah pemasangan baru memakai HTTPS
berpin; perintah lama berisi `http://` tidak berlaku lagi.

Pemasangan ulang hanya mengganti binary, sertifikat, dan `agent.yaml`.
Akun MySQL tersegel, kebijakan lokal, serta peran dan sumber yang dipin di
`/etc/dbpanel` tetap. Agent lama yang belum punya berkas peran hanya
menulis berkas peran (dengan petunjuk peran dari panel); pin sumber replika
baru ditulis pada konfigurasi replikasi, dump, atau CLONE berikutnya (lihat
"Peran dan sumber yang dipin").

**Sesudah memperbarui ke versi dengan daftar Prasyarat (`0.2.0`).** Versi
ini memeriksa daftar **Prasyarat** sebelum tindakan terencana (lihat
"Prasyarat" di "Promote"). Sampai langkah di bawah selesai, banyak baris
bisa "Belum terpenuhi", dan promote terencana, **Buat replika**, **Resync
ulang**, **Tambah database**, bangun ulang, **Siapkan sebagai master**,
**Lepas database** dengan hapus data, serta **Ulangi** dan **Setujui**
pekerjaan yang membuang data ditolak. Promote darurat
tidak ditolak oleh baris, tetapi replika yang agent-nya belum diperbarui
tidak bisa dipilih sebagai master baru. Kerjakan langkah ini berurutan,
sebelum promote terencana berikutnya:

1. Perbarui agent di setiap server database (langkah **Pasang ulang
   agent** di atas). Selama agent sebuah server berbeda versi dari panel,
   baris **Versi agent** merah untuk setiap tindakan yang melibatkan server
   itu: promote terencana, **Buat replika**, bangun ulang, **Resync ulang**,
   **Tambah database**, **Siapkan sebagai master**, **Lepas database**
   dengan hapus data, serta **Ulangi** dan **Setujui** pekerjaan yang
   membuang data. Replika itu juga tidak bisa dipilih sebagai master baru
   pada promote darurat. Agent itu tetap tersambung dan dipantau. Agent
   lama juga tidak melaporkan jam dan folder cadangan yang dibaca baris
   lain.
2. Di halaman setiap server, klik **Segarkan** di kartu MySQL. Versi panel
   sebelumnya tidak menyimpan akun MySQL yang dipakai agent; **Segarkan**
   membacanya, sehingga baris **Akun panel** bisa dinilai.
3. Bila agent di sebuah server masih masuk ke MySQL sebagai `root`, buat
   akun MySQL khusus panel dan hubungkan lagi (baris **Akun panel**;
   langkahnya di panduan "Memperbaiki baris merah").
4. Di halaman setiap master, pastikan master punya sertifikat MySQL dari
   panel (**Pasang sertifikat MySQL** di halaman servernya bila belum),
   lalu untuk tiap replika yang bertanda **Sambungan replikasi belum
   diverifikasi** tekan **Perbaiki sambungan replikasi** di halaman
   replikanya (baris **Pemeriksaan sertifikat TLS**).
5. Isi **Folder cadangan** di halaman setiap master (lihat "Cadangan
   (backup)" di "Pemantauan"), dan tekan **Tandai sudah** di **Pengaturan**
   untuk `panel.key` dan log audit bila keduanya memang sudah dikerjakan.
6. Buka layar **Promote…** setiap master hanya untuk melihat daftarnya.
   Perbaiki setiap baris "Belum terpenuhi" dengan panduan "Memperbaiki
   baris merah". Baca juga setiap baris "Perlu perhatian".

**Sesudah memperbarui ke versi sesudah `0.2.0` (Rencana 5b-3 bagian A).**
Versi ini mengubah kunci promote, konfirmasi kata sandi, dan cara master
dikunci dan dibuka (`read_only` dan `super_read_only` kini selalu disimpan
berdua). Kerjakan berurutan:

1. Perbarui panel, lalu **segera** agent di setiap server database
   (langkah **Pasang ulang agent** di atas; perintahnya tampil sekali dan
   berlaku 15 menit). Seperti sebelumnya, promote ke kandidat yang versi
   agentnya lain dari panel ditolak, juga promote darurat.
2. Sesudah itu buka halaman setiap master. Bila tampil "MySQL di master ini
   akan menjadi baca-saja sesudah restart berikutnya, karena pengaturan
   baca-saja lama masih tersimpan. Sekarang aplikasi tetap bisa menulis.
   Tekan "Perbaiki pengaturan tersimpan": tidak ada restart dan tidak ada
   gangguan.", tekan **Perbaiki pengaturan tersimpan** (dengan kata sandi
   panel dan nama master). Jangan menunggu: master itu menjadi baca-saja
   pada restart MySQL berikutnya. Sesudahnya halaman menulis "Pengaturan
   tersimpan di master <server> sudah dibetulkan; master tetap bisa ditulis
   sesudah restart." Peringatan itu hanya tampil dari agent versi ini,
   karena itu langkah 1 dulu.
3. Login sekali dari setiap browser yang akan dipakai saat gangguan (lihat
   "Login pertama"): browser itu lalu tidak terkunci oleh login salah dari
   luar.
4. Skrip yang memanggil `set-role` kini berhenti dan bertanya sebelum
   perubahan yang bisa menghentikan master atau membuka server yang mungkin
   masih mengikuti master lain. Jangan menambah `--ya` hanya supaya skrip
   lewat: `--ya` melewati pertanyaan yang menjaga agar dua server tidak
   sama-sama menjadi master. Pakai `--ya` hanya bila seorang manusia sudah
   memeriksa apa yang ditanyakan (lihat "Peran dan sumber yang dipin").
5. Promote terencana kini menolak bila ada replika lain di topologi itu
   yang tidak bisa dibaca: sambungkan agentnya atau lepas replikanya dulu.
6. Skrip yang memanggil `unlock-master` kini berhenti dan bertanya bila
   server dikunci untuk promote, kunci promotenya tidak terbaca, atau tanda
   "sedang membuka kunci" dipegang sambungan lain. Jangan menambah `--ya`
   supaya skrip lewat: `--ya` membuka MySQL tanpa memeriksa kandidat promote
   dan tanpa tanda itu, sehingga dua server bisa menerima tulisan. Biarkan
   skrip berhenti di keadaan itu dan selesaikan dengan tangan; pakai `--ya`
   hanya bila seorang manusia sudah memeriksa apa yang ditanyakan.

Master yang **sudah** di-restart dan kini menolak tulisan aplikasi karena
pengaturan lama tampil **Terkunci** (bila hanya `read_only` yang menyala:
"Master dikunci (read_only aktif, super_read_only mati): akun aplikasi
tanpa hak SUPER tidak bisa menulis"); **Buka kunci master** membukanya,
dengan agent versi mana pun.

Promote yang perintahnya sudah dikirim ke kandidat sebelum pembaruan, dan
kandidatnya ber-agent 0.2.0 yang tidak pernah menjawab, menunggu batas
waktu 14 jam 47 menit 20 detik sejak dikirim, atau sampai agent kandidat
itu diperbarui, sebelum **Ulangi dari tahap ini** bisa memutuskannya
(sampai itu panel menjawab "Pekerjaan promote di kandidat <server> masih
berjalan, atau belum terbukti berakhir. …").

Promote terencana dari versi `0.2.0` yang kuncinya dibuka penjaga agent
sendiri masih tercatat "kunci belum terbukti dibuka" sesudah pembaruan.
Catatan itu hilang begitu laporan pertama master sesudah agentnya
tersambung menunjukkan kedua bendera OFF, biasanya dalam beberapa detik;
sampai itu muat data dan promote terencana baru dari master itu ditolak
(lihat "Buka kunci promote" di "Promote"). Sesi login berakhir saat panel
dimulai ulang untuk pembaruan, seperti setiap restart.

**Sesudah memperbarui ke versi Rencana 5b-3 bagian B.** Kerjakan
berurutan:

1. Perbarui panel, lalu agent di setiap server database (langkah **Pasang
   ulang agent** di atas). Sampai agent sebuah server diperbarui, tindakan
   yang melibatkan server itu ditolak seperti di langkah 1 bagian
   `0.2.0` di atas. Agent `0.2.0` tidak mengirim penanda folder cadangan;
   untuk agent itu baris **Cadangan (backup)** dinilai seperti sebelumnya.
2. Bila baris cadangan sebuah server menjadi merah dengan teks "berada di
   bawah direktori sistem" (T22b), pilih folder lain di halaman server itu.
   /usr/local tetap diterima.
3. Sesudah agent diperbarui, tiap replika terkunci yang masih menyimpan
   catatan promote lama dihentikan replikasinya dalam satu putaran penjaga
   dan tampil "Ditahan sesudah promote batal"; jalan keluarnya **Start
   replika** di halaman replikanya, yang melepasnya bila server itu tidak
   memuat apa pun di luar masternya (lihat "Replika yang ditahan").
4. Akun MySQL buatan tangan yang hanya punya hak `SUPER` kini dilaporkan
   kurang hak `SYSTEM_VARIABLES_ADMIN` dan `PERSIST_RO_VARIABLES_ADMIN`;
   perintah GRANT-nya tampil di halaman server itu (lihat "Bila promote
   gagal"). Lengkapi sebelum promote dibutuhkan.

**Sesudah memperbarui ke versi dengan tanda kunci promote.** Master yang dikunci untuk promote terencana kini mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya, untuk kunci itu saja, dan kandidat menolak naik bila catatan itu menyebut server lain, kunci yang sudah dipakai, atau tidak ada. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote terencana sampai itu selesai. Selesaikan promote terencana yang masih berjalan sebelum memperbarui. Promote yang kuncinya dipasang sebelum agent master diperbarui ditolak kandidat sekali, dengan kalimat yang menyebut langkahnya: panel membuka kunci itu (atau tekan Buka kunci promote bila ditawarkan), lalu Ulangi dari tahap ini.

**Sesudah memperbarui ke versi dengan klaim kandidat.** Kandidat promote terencana kini meninggalkan tanda klaim di master lama sesaat sebelum membuka tulis, dan agent master lama mencatatnya di disk; sesudah itu master lama tidak membuka kuncinya sendiri lagi. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote sampai itu selesai. Selesaikan promote yang masih berjalan sebelum memperbarui: kunci yang dipasang agent lama tidak dibuka sendiri oleh agent baru (jalan keluarnya sudo dbpanel agent unlock-master di master itu). Bekas replika kini hanya dijadikan master sesudah sudo dbpanel agent set-role master di server itu.

**Pairing yang terputus di tengah.** Pairing yang terputus di tengah dituntaskan atau dibuang saat agent dinyalakan berikutnya. Bila agent berhenti dengan "gagal membaca konfigurasi: …" yang menyebut `.pair-staging`, root perlu memeriksa direktori itu di direktori konfigurasi agent.

## Keamanan

- **HTTPS.** UI panel, unduhan agent, dan pairing hanya dilayani lewat
  HTTPS di port 8080 (port bawaan; `dbpanel panel --http <alamat>`, misalnya
  `--http :9443`, memakai alamat lain). Di port yang sama, HTTP biasa hanya melayani halaman
  `/sertifikat` (beserta unduhan `dbpanel-panel.crt` dan gaya halamannya);
  jalur lain dialihkan (301) ke `https://`. Cookie sesi selalu `Secure`,
  dan jawaban HTTPS membawa `Strict-Transport-Security` (1 tahun), jadi
  browser yang pernah membuka panel lewat HTTPS **dengan nama DNS** tidak
  lagi mencoba HTTP. HSTS tidak berlaku untuk alamat IP: `http://` dengan
  IP selalu lewat HTTP biasa dulu sampai dialihkan, dan orang lain di
  jaringan bisa menyela di situ. Simpan bookmark dengan `https://`, dan
  pakai nama DNS bila bisa. Bila browser menolak membuka panel lewat nama
  tanpa pilihan lanjut (HSTS, setelah CA web berganti atau sertifikat
  sendiri kedaluwarsa), buka `http://<IP-panel>:8080/sertifikat` lalu
  pasang ulang sertifikatnya; pemberitahuan di panel juga menyebut alamat
  itu.
  Panel tidak pernah jatuh ke HTTP biasa: bila sertifikat atau kuncinya
  rusak saat start, panel menulis peringatan ke log dan memakai (atau
  membuat ulang) sertifikatnya sendiri.
- **Sertifikat keamanan panel** yang dipasang pengguna (`dbpanel-panel.crt`)
  adalah sertifikat penerbit (CA web, `/etc/dbpanel/panel/web-ca.crt`) yang
  dibatasi (name constraints) pada nama panel **beserta semua subnamanya**,
  IP panel, dan **seluruh subnet** kartu jaringan host panel saat CA dibuat.
  Bila kuncinya bocor (mis. panel disusupi), sertifikat itu bisa dipakai
  menyamar sebagai layanan lain di subnet itu (alamat IP) atau di bawah
  nama-nama itu, di komputer yang memasangnya; tidak untuk situs lain.
  Karena itu **Nama dan alamat tambahan** menolak nama yang terlalu umum:
  nama harus punya minimal tiga bagian (mis. `panel.rsud.go.id`) kecuali
  berakhiran `.local`, `.lan`, `.internal`, `.home` atau `.corp` (cukup dua,
  mis. `rsud.local`), dan tidak boleh langsung di bawah akhiran publik umum
  (mis. `bank.co.id`, `rsud.go.id`). Pakai nama khusus panel, bukan nama
  domain kantor. Sidik jari SHA-256 sertifikat ini tampil di
  **Pengaturan** dan dicetak `install.sh`.
  Sertifikat HTTPS panel (`web.crt`) berlaku 2 tahun dan diterbitkan ulang
  otomatis 30 hari sebelum habis atau saat alamat panel berubah, dengan
  kunci yang sama (pin di perintah pemasangan tetap berlaku), tanpa
  restart. Hanya nama yang dipilih operator (`--public-host`, nama host
  mesin, **Nama dan alamat tambahan**) yang bisa membuat CA web baru: bila
  salah satunya berada di luar batas CA web, panel membuat CA web baru (dua
  CA sebelumnya disimpan sebagai `web-ca.*.old` dan `web-ca.*.old2`) dan
  menampilkan pemberitahuan di setiap halaman sampai ada yang menutupnya:
  komputer yang pernah memasang sertifikat perlu memasang ulang. Kartu
  jaringan yang muncul belakangan (bridge docker, libvirt, VPN) tidak
  pernah membuat CA baru; alamatnya yang di luar batas CA tidak dimuat
  sertifikat (dicatat di log).
- Admin domain Windows bisa menyebarkan `dbpanel-panel.crt` ke semua
  komputer lewat Group Policy (Computer Configuration → Policies → Windows
  Settings → Security Settings → Public Key Policies → Trusted Root
  Certification Authorities).
- **Sertifikat sendiri.** Punya sertifikat dari CA kantor atau publik?
  Unggah sertifikat (PEM, boleh dengan rantainya; sertifikat dan kunci
  bersama paling besar 64 KiB) dan kuncinya di
  **Pengaturan > Sertifikat keamanan panel > Lanjutan** (dengan konfirmasi
  kata sandi). Panel memeriksa
  bahwa kunci cocok, sertifikat belum kedaluwarsa, dan memuat alamat panel,
  lalu langsung memakainya (disimpan 0600 sebagai `web.custom.crt`/`.key`;
  kunci tidak pernah ditampilkan lagi). **Kembali ke sertifikat panel**
  mengembalikan sertifikat buatan panel. Bila sertifikat yang diunggah
  kedaluwarsa atau rusak, panel memakai sertifikatnya sendiri dan
  menampilkan pemberitahuan di setiap halaman sampai admin mengunggah
  sertifikat baru atau memilih Kembali ke sertifikat panel; 14 hari
  sebelumnya peringatan **Sertifikat HTTPS panel hampir kedaluwarsa**
  terbuka. Pin di perintah pemasangan agent
  mengikuti sertifikat yang sedang dipakai.
- Panel hanya menjawab permintaan yang header `Host`-nya alamat panel:
  `--public-host`, `localhost`, alamat loopback, IP salah satu kartu
  jaringan host panel, atau nama yang dimuat sertifikat HTTPS yang sedang
  dipakai (nama host mesin, **Nama dan alamat tambahan**, nama di
  sertifikat sendiri). Nama lain (mis. alias DNS yang belum ditambahkan)
  mendapat HTTP 421; tambahkan di **Pengaturan > Sertifikat keamanan panel
  > Lanjutan > Nama dan alamat tambahan**.
- **Header keamanan.** Setiap jawaban panel membawa Content-Security-Policy
  ketat (hanya skrip, gaya dan gambar dari panel sendiri; tidak ada skrip
  inline, tidak boleh dibingkai situs lain), serta `X-Content-Type-Options`,
  `X-Frame-Options` dan `Referrer-Policy`; halaman panel tidak disimpan di
  cache (`Cache-Control: no-store`). Header `Server` tidak dikirim. Saat
  **Keluar**, panel mengirim `Clear-Site-Data: "cache"`: browser membuang
  salinan halaman yang sudah login, jadi orang berikutnya di komputer yang
  sama tidak bisa membukanya dari cache. Cookie perangkat tetap.
- **Batas sambungan dan waktu.** Panel melayani paling banyak 64 sambungan
  sekaligus dari satu alamat (IPv6: per /64) dan 512 seluruhnya. Sambungan
  dari host panel sendiri (loopback) tidak dihitung dalam 512. Jadi bila
  panel menolak sambungan karena batas itu penuh, masuk lewat terowongan
  SSH ke host panel, misalnya `ssh -L 8080:127.0.0.1:8080 <host-panel>`,
  lalu buka `https://localhost:8080` (browser mungkin memperingatkan bahwa
  nama itu tidak ada di sertifikat panel). Contoh itu untuk port bawaan.
  Bila panel dijalankan dengan `--http :<port>`, pakai `ssh -L
  <port>:127.0.0.1:<port> <host-panel>` dan buka
  `https://localhost:<port>`. Penolakan dicatat di log panel. Satu jawaban paling lama 2 menit ditulis (`WriteTimeout`); halaman yang
  menunggu agent, unduhan agent, dan aliran pembaruan halaman (`/events`)
  mendapat waktu sendiri. Aliran `/events` memeriksa sesi tiap 20 detik
  (tanpa memperpanjang sesi) dan berhenti begitu sesi berakhir. Port agent
  (8443) punya batas sendiri, hanya untuk sambungan yang belum terbukti
  dari agent terpasang: 16 dari satu alamat dan 256 seluruhnya. Alamat yang
  sudah dikenal punya agent mendapat 64 dan tidak dihitung dalam 256, jadi
  sambungan asing yang memenuhi batas itu tidak menghalangi agent dari alamat itu.
  Agent yang sudah tersambung tidak dihitung, berapa pun jumlah servernya.
- **Batas permintaan agent.** `/agent/pair`, `/agent/install` dan
  `/agent/bin/*` menerima paling banyak 30 permintaan per menit dari satu
  alamat, ketiganya dihitung bersama. Kelebihannya dijawab 429 "Terlalu
  banyak permintaan dari alamat ini; coba lagi dalam satu menit." (lihat
  panduan "Pemasangan agent berhenti"). Agent yang tersambung tidak
  memakai jalur ini.
- **Berkas kata sandi awal.** Selama
  `/etc/dbpanel/panel/admin-initial-password` masih ada, setiap halaman
  panel sesudah login menampilkan "Berkas kata sandi awal masih ada di host
  panel. Sesudah kata sandi itu Anda simpan di tempat aman, hapus
  berkasnya: sudo rm /etc/dbpanel/panel/admin-initial-password".
- `--public-host` hanya menerima alamat IPv4/IPv6 atau nama host (huruf,
  angka, titik, strip), karena nilainya masuk ke skrip pemasang agent yang
  berjalan sebagai root.
- Token pemasangan disimpan sebagai hash di `panel.db`. Perintah pemasangan
  server yang belum pernah berpasangan hanya bisa ditampilkan ulang selama
  panel belum dimulai ulang; sesudahnya buat token baru. Perintah pasang
  ulang agent (server yang sudah berpasangan) ditampilkan sekali saja,
  berlaku 15 menit, dan pairing yang berhasil dicatat di **Audit**
  (`agent_pair`). Skrip pemasang memberikan token ke `dbpanel agent pair`
  lewat variabel lingkungan `DBPANEL_TOKEN` (bukan argumen, yang terlihat di
  `ps`). Pairing manual: `sudo DBPANEL_TOKEN=... DBPANEL_WEB_PIN=sha256//...
  dbpanel agent pair --panel https://<ip-panel>:8080 --ca-sha256 <sidik jari
  CA>`, atau `--token-stdin` (lihat "Alamat panel untuk agent").
  Sidik jari CA ada di skrip pemasang (`CA_SHA256=...`), atau hitung di host
  panel dengan `openssl x509 -in /etc/dbpanel/panel/ca.crt -outform DER | sha256sum`.
  `--ca-sha256` wajib; `--insecure-skip-ca-pin` mematikan pemeriksaan itu
  (tidak aman, hanya untuk jaringan yang sepenuhnya tepercaya).
- **Panel bukan root.** Service `dbpanel-panel` berjalan sebagai pengguna
  sistem `dbpanel` (tanpa shell login) dan menolak berjalan sebagai root
  (`dbpanel panel` meminta `--allow-root`, hanya untuk pengujian). Panel
  tidak menjalankan perintah apa pun di host-nya; MySQL host panel diurus
  service `dbpanel-agent` (root) seperti di server lain, berpasangan dengan
  sertifikatnya sendiri.
- **Tata letak berkas di host panel:**
  - `/etc/dbpanel/panel/` (0700 `dbpanel`): `ca.crt`/`ca.key` (CA agent),
    `mysql-ca.*`, `web*` (HTTPS), `panel.key`, `admin-initial-password`,
    dan sementara `local-pair-token` (0600: token server lokal dan pin
    HTTPS, ditulis tiap start selama agent lokal belum berpasangan,
    dihapus begitu berpasangan; panel hanya menerimanya dari alamat
    loopback, dan percobaan dari alamat lain ditolak tanpa memakai token
    itu dan dicatat di log audit sebagai `agent_pair`);
  - `/var/lib/dbpanel/panel/` (0700 `dbpanel`): `panel.db`, `bin/`;
  - `/etc/dbpanel/` (0711 root): berkas agent host panel, sama seperti di
    server lain (`agent.yaml`, `agent.key`, `mysql.cred`, `role`, ...);
    `/var/lib/dbpanel/` 0711 root.
  Panel tidak bisa membaca berkas agent, dan agent tidak memakai berkas
  panel. `install.sh` (root) tidak pernah mengikuti tautan di direktori
  milik `dbpanel`: token dibaca sebagai `dbpanel`, `bin/` dibangun di
  direktori milik root lalu dipasang dengan rename, dan `chown` hanya
  mengenai berkas panel lama milik root yang dipindahkan.
- Hardening systemd: `NoNewPrivileges`, `PrivateTmp`, `ProtectHome`,
  `ProtectKernel*`, dan untuk panel `ProtectSystem=strict` (hanya
  `/var/lib/dbpanel/panel` dan `/etc/dbpanel/panel` yang bisa ditulis,
  tanpa kapabilitas apa pun: port 8080 dan 8443 tidak memerlukannya). Di
  host panel, `dbpanel-agent` dinyalakan setelah panel (drop-in
  `dbpanel-agent.service.d/panel.conf`). Service `dbpanel-agent` berjalan
  sebagai root. Unit agent
  tidak memakai `ProtectSystem`: agent harus menulis `/etc/dbpanel` (akun
  MySQL tersegel), file konfigurasi MySQL di `/etc`, dan memasang paket
  MySQL ke `/usr`. Unit agent memakai `KillMode=process`, supaya mysqld
  yang dinyalakan agent lewat init script atau `mysqld_safe` (misalnya di
  aaPanel) tetap hidup saat agent di-restart atau diperbarui. Catatan:
  karena unit agent memakai `PrivateTmp`, mysqld yang dinyalakan agent
  lewat `mysqld_safe`/init script mewarisi `/tmp` privat agent, sehingga
  socket di `/tmp/mysql.sock` tidak terlihat oleh aplikasi di host. Pada
  server seperti itu, nyalakan MySQL lewat systemd atau aaPanel sendiri
  (agent hanya memberi tahu), atau pindahkan `socket` ke luar `/tmp`
  (misalnya `/run/mysqld/mysqld.sock`).
  Unit agent tidak memasang MemoryMax. Di server yang MySQL-nya dinyalakan
  agent sendiri (mysqld_safe atau skrip init), mysqld berada di cgroup unit
  agent, dan batas itu bisa membuat kernel membunuh MySQL. Agent membatasi
  jumlah perintah panel yang berjalan sekaligus (64).
  Perintah ke-65 langsung ditolak dengan "agent sedang sibuk (terlalu
  banyak perintah berjalan); coba lagi sebentar". Bila jawaban itu tidak
  hilang setelah beberapa menit, mulai ulang agent di server itu (`sudo
  systemctl restart dbpanel-agent`).
- Master di host panel: pin peran dan sumbernya ada di `/etc/dbpanel`
  milik root, di luar jangkauan proses panel (pengguna `dbpanel`), sama
  seperti di server lain. Panel yang disusupi tetap bisa meminta apa pun
  yang diizinkan agent, jadi master produksi tetap lebih baik di server
  terpisah.
- Akun dump sementara (`dbpanel_dump_*`) di MySQL 8.0.31 ke atas mendapat
  `SELECT, FLUSH_TABLES, LOCK TABLES, SHOW VIEW, TRIGGER, EVENT`, tanpa
  `RELOAD`. `FLUSH_TABLES` (hak dinamis sejak 8.0.31) cukup untuk `FLUSH
  TABLES` dan `FLUSH TABLES WITH READ LOCK` singkat yang dijalankan
  `mysqldump --single-transaction --set-gtid-purged`; sudah diuji dengan
  dump nyata di MySQL 8.0.46, dan akun itu ditolak (error 1227) saat
  mencoba mereset binary log (`RESET MASTER`, di 8.2 ke atas `RESET BINARY
  LOGS AND GTIDS`), yang dibuka `RELOAD`. MySQL 8.0.26–8.0.30 tidak punya
  `FLUSH_TABLES`, jadi akun dump di sana tetap memakai `RELOAD`. Akun admin
  yang dipakai agent harus memegang `FLUSH_TABLES ... WITH GRANT OPTION`
  untuk memberikannya (root sudah; pemeriksaan "Hubungkan MySQL" dan
  preflight memintanya); bila belum, akun dump tetap mendapat
  `RELOAD` dan log pekerjaan di panel (juga journal agent) mencatat
  peringatan dengan perintah
  `GRANT FLUSH_TABLES ON *.* TO '<admin>'@'<host>' WITH GRANT OPTION`.
- `FLUSH_TABLES` tetap membolehkan `FLUSH TABLES WITH READ LOCK`, yang
  menghentikan semua penulisan selama dipegang. Panel yang disusupi bisa
  membuat akun dump dan memakainya untuk itu. Pagarnya ada di agent:
  akun dump dibatasi 2 sesi (`MAX_USER_CONNECTIONS 2`) dan sandinya
  kedaluwarsa 1 hari setelah dibuat (`PASSWORD EXPIRE INTERVAL 1 DAY`);
  loop penjaga agent, tiap 5 detik, memutus sesi akun
  `dbpanel_dump_<8 hex>` yang memegang kunci global itu 1 menit atau
  lebih (`mysqldump` hanya memegangnya sesaat; dibaca dari
  `performance_schema.metadata_locks`, jadi tanpa `performance_schema`
  pagar ini tidak bekerja). Agent tidak pernah memutus sesi akun lain.
- Agent menyapu sendiri akun dump yang tertinggal (pekerjaan mati di
  tengah jalan): tiap jam, dari pemantau kesehatan agent, akun
  `dbpanel_dump_*` yang sandinya lebih tua dari 6 jam dan tidak punya
  sesi lagi dihapus (`DROP USER` menunggu kunci paling lama 5 detik) dan
  dicatat di journal. Akun yang masih punya sesi tidak diputus: itu dump
  yang masih berjalan (database besar bisa lebih dari 6 jam), jadi
  sapuannya ditunda ke jam berikutnya ("akun dump masih dipakai, sapuan
  ditunda" di journal). Server yang punya sumber replikasi dilewati
  (hapusan di master ikut tereplikasi). Akun salin `dbpanel_klon_*` disapu
  dengan aturan yang sama ("akun salin masih dipakai, sapuan ditunda").
  Hanya nama yang persis `dbpanel_dump_<8 heksa>` atau
  `dbpanel_klon_<8 heksa>` yang dihapus. Bila akun admin agent tidak memegang
  `PROCESS`, sapuan tiap jam tidak menghapus apa pun dan journal menyebut
  perintah `GRANT` yang perlu dijalankan.
- Repoint replika setelah promosi: agent replika hanya mau pindah ke master
  baru bila sumber yang dipin mati atau read-only, dan master baru memuat
  transaksi sumber itu. Panel yang disusupi bisa membuat sumber read-only
  sendiri (kunci promosi; master hanya terkunci sampai batas waktu kunci)
  lalu menunjuk MySQL milik penyerang yang memalsukan gtid_executed. Yang
  terdampak hanya replika itu (ia bisa diarahkan, lalu dibangun ulang, dari
  server penyerang); master tidak.
- Panel yang disusupi bisa, dengan menyebut replika yang sedang tersambung
  sebagai kandidat, mengunci master dan memicu promote terencana yang
  tidak diinginkan: data utuh, tetapi aplikasi tidak bisa menulis sampai
  dialihkan; semuanya tercatat di audit dan Telegram. Bila kandidat lalu
  dibuat tidak terjangkau, kunci bertahan sampai `sudo dbpanel agent
  unlock-master` dijalankan di server master (membuka otomatis berisiko
  dua master). Begitu pula bila replika yang terbaca saat kunci dipasang
  dibuat tidak terbaca (misalnya MySQL-nya dimatikan): master tetap
  baca-saja sampai replika itu terbaca lagi, `forget-replica`, atau
  `unlock-master`, walau panelnya sudah dicabut. Akibatnya henti tulis,
  bukan kehilangan data; membuka kunci setelah batas waktu akan membuka
  lagi jalan dua master.
- Pin `replica` menerima `mysql.ensureCheckAccount`, jadi panel yang disusupi
  bisa membuat login pemeriksaan di replika (juga replika sebagian) dengan
  sandi pilihannya bila belum ada (pada salinan pertama sebagian database,
  login yang sudah ada dibuang lalu dibuat lagi). Login
  itu tidak punya hak apa pun: tidak bisa membaca data atau binlog, menjadi
  donor CLONE, atau menulis.
- Panel yang disusupi tidak bisa membuang data master lama yang
  dikarantina tanpa persetujuan root di server itu (mode ketat, lihat
  "Peran dan sumber yang dipin"). Selama persetujuan berlaku (24 jam,
  untuk satu sumber), panel itu bisa membangun ulangnya dari sumber
  tersebut, jadi seluruh data MySQL-nya diganti salinan master baru;
  persetujuan itu tidak membolehkannya memasang MySQL atau menghapus akun
  selain akun dump sementara di sana (kecuali salinan pertama sebagian
  database, yang membuang akun `dbpanel_cek`, `dbpanel_r…` dan
  `dbpanel_klon_…` lalu membuat lagi `dbpanel_cek@'%'`), dan karantina baru
  berakhir bila salinan itu mengganti data server (lihat akhir "Persetujuan di server
  untuk bangun ulang"): setiap database di server itu harus ada di daftar
  database master baru yang dibaca sebelum dan sesudah dump, `read_only`
  tetap menyala selama pemuatan (hanya `super_read_only` yang dibuka), dan
  server yang sempat tidak terkunci selama atau sesudah salinan harus
  disalin ulang.
  Amankan data tertinggal (dan unduh berkasnya) sebelum menyetujui bangun
  ulang; berkas salvage yang sudah ditulis tidak ikut terhapus oleh bangun
  ulang. Tanpa persetujuan pun, panel yang disusupi masih bisa menghapus
  berkas salvage di server itu, dan mengganti berkas CA panel di sana
  (`mysql.tlsTrust`), sehingga pemeriksaan sertifikat dari server itu bisa
  rusak atau melemah. Panel sendiri penerbit CA itu, dan data MySQL tidak
  bisa dihapus lewat perintah itu.
- Yang tidak tertutup di master lama: pemegang `SUPER` di server itu yang
  membuka `super_read_only`, mengubah hak akun agent, dan menutupnya lagi
  di antara dua putaran penjaga (di bawah 5 detik), tepat saat karantina
  diakhiri, masih bisa membuat daftar database tampak lengkap; akibatnya
  replika menyimpan database lama, tidak ada data hilang. Bila penjaga
  sempat melihatnya, atau bendera masih mati saat agent membacanya sendiri,
  karantina tidak diakhiri dan peringatan terbuka. Tulisan akun yang punya
  `CONNECTION_ADMIN` atau `SUPER` (misalnya aplikasi yang masuk sebagai root
  MySQL) ke database yang disalin, selama pemuatan, tidak terdeteksi; yang
  menahannya hanya konfirmasi "Sudah saya alihkan". Perintah yang dimatikan
  paksa (`kill -9`) atau server yang kehilangan daya di antara membuka dan
  memasang lagi kunci baca-saja: penjaga mengunci lagi, peringatan Kritis
  terbuka, dan sesudah pemuatan salinan harus diulang. Root di server
  melewati semua ini, termasuk berkas kunci penjaga; itu batas kepercayaan
  yang sama dengan agent sendiri. Kata sandi root MySQL yang diketik di
  ketiga perintah dikirim apa adanya ke apa pun yang mendengarkan di jalur
  socket MySQL; bila yang mendengarkan bukan akun MySQL atau root, perintah
  memperingatkan sebelum kata sandi diketik (lihat "Soket MySQL dijawab
  program lain"). "Melepas kunci start dengan tangan" tetap prosedur dengan
  tangan. Daftar lengkap risiko yang tersisa ada di spesifikasi rencana
  5b-2a, bagian 8.
- Bila kata sandi akun admin MySQL agent dicuri, mengganti kata sandinya
  saja belum cukup: pencuri bisa sudah menulis tanda kunci promote palsu,
  yang membuat agent mengunci master baca-saja dan bertahan sesudah kata
  sandi diganti. Sesudah mengganti kata sandi, lihat di master
  `SHOW GRANTS FOR 'dbpanel_cek'@'%';` dan, bila master terkunci tanpa
  promote yang berjalan, jalankan `sudo dbpanel agent unlock-master`.
- Salvage di master lama hanya mengambil transaksi yang ditemukan
  pemeriksaan data tertinggal terakhir, satu run sekaligus, dengan batas
  8 GiB untuk direktorinya, jadi panel yang disusupi tidak bisa mengambil
  riwayat binlog lain lewat salvage.
- Agent membaca server lain (kandidat, master lama, replika) hanya dengan TLS
  dan sertifikat yang diperiksa terhadap CA MySQL panel.
- Penjaga kunci promosi membaca replika di berkas replika yang pernah
  tersambung, pada port kandidat dan setiap port di daftar port replika.
  Replika yang menjawab tetapi menolak dibaca saat kunci dipasang membuat
  kunci tidak dipasang; replika yang tidak menjawab saat itu dibaca sekali
  lagi sebelum master dibuka (lihat "Replika tidak menjawab saat master
  dikunci"); replika yang terbaca saat itu menahan kunci selama tidak
  terbaca lagi (lihat "Peran dan sumber yang dipin"). Master dibuka bila
  semua replika yang terbaca saat itu terbaca lagi dan tidak ada yang bisa
  ditulis dengan transaksi master itu, dan tidak ada replika yang tadinya
  diam yang menahannya.
- **Kunci start master lama.** Master lama menyala baca-saja lewat
  `init_file` walau agent-nya tidak ada (lihat "Master lama" di
  "Promote"). Batasnya: baru diuji pada MySQL 8.0 tanpa AppArmor/SELinux
  yang ditegakkan; `--init-file` di baris perintah layanan mengalahkannya
  (dilaporkan begitu MySQL menyala); menghapus barisnya saat agent mati
  membuat MySQL menyala tanpa kunci itu; menghapus berkasnya saat agent mati
  membuat MySQL tidak mau menyala sampai agent menulisnya lagi. Pada promote
  darurat ketika agent master lama tidak terjangkau, karantina dan kunci
  start baru dipasang saat agent itu tersambung lagi.
- **`mandatory_roles`.** Role yang disebut di `mandatory_roles` diberikan
  MySQL kepada setiap akun, jadi haknya ikut menempel pada `dbpanel_cek`, yang
  tanpa itu tidak punya hak apa pun. Lihat dengan `SELECT
  @@GLOBAL.mandatory_roles;` sebelum memasang panel.
- **NAT.** Akun replikasi diikat ke alamat IP yang dilihat master. Semua
  komputer yang keluar lewat alamat yang sama lolos ikatan itu; kata sandinya
  tetap dibutuhkan. Jalan keluarnya memberi replika alamat sendiri.
- **Alamat DHCP.** Setiap perubahan alamat replika menghentikan replikasinya
  sampai **Perbaiki sambungan replikasi** ditekan, dan master bisa membuang
  binlog yang dibutuhkan selama itu (lalu harus **Resync ulang**). Beri replika
  alamat tetap.
- **CLONE memeriksa CA, bukan nama.** Saat CLONE, replika memeriksa sertifikat
  donor terhadap CA MySQL panel, tetapi tidak memeriksa nama atau alamatnya:
  server lain yang dikelola panel yang sama dan dibobol bisa menyamar sebagai
  donor bila jaringan atau DNS juga dikuasai. Bila itu tidak bisa diterima,
  centang **Paksa dump**, yang memeriksa nama.
- **Master lama yang dikarantina** masih menyimpan akun replikasi replika
  lain. Bangun ulang sebagai replika, atau matikan servernya.
- **Cadangkan `panel.key`, `panel.db` dan CA MySQL bersama-sama** (`mysql-ca.crt`
  dan `mysql-ca.key`). Tanpa CA yang sama, sertifikat yang diterbitkan sesudah
  pemulihan tidak dipercaya replika yang sudah ada (lihat "Cadangkan kunci
  panel").
- **Daftar koneksi.** Hanya akun layanan buatan agent (`dbpanel_cek`,
  `dbpanel_r<nomor>_<8 heksa>`, `dbpanel_dump_<8 heksa>`,
  `dbpanel_klon_<8 heksa>`) dan sesi agent sendiri dari server itu (akun
  admin agent dengan `program_name=dbpanel-agent`) yang tidak ditampilkan.
  Atribut itu bisa dipalsukan klien, tetapi hanya oleh sesi yang sudah
  memakai akun admin agent dari server itu sendiri. Lihat "Pengalihan
  aplikasi".
- **Pembuangan data dengan konfirmasi segar.** **Ulangi** dan **Setujui**
  pada pekerjaan yang membuang data (Resync ulang; Buat replika yang
  salinannya belum dibuat, dengan CLONE maupun dump, atau dengan database
  yang dibuang; Bangun ulang master lama; Lepas database dengan hapus data;
  Tambah database yang sudah ada di replika) meminta kata sandi panel lagi
  untuk pekerjaan itu saja. **Setujui** dan **Ulangi** Bangun ulang master
  lama membaca lagi koneksinya dan meminta centang `accept_connections`
  bila masih ada koneksi (atau daftarnya tidak bisa dipastikan). Dialog
  **Setujui** untuk database sisa percobaan sebelumnya menyebut setiap
  database yang dihapus. Pekerjaan yang dibuat sebelum promote tidak bisa
  diulang setelah master topologinya berganti. Pekerjaan seperti itu yang konfirmasi terakhirnya lebih dari 24
  jam lalu tidak bisa diulang ("mulai tindakan baru dari halaman
  servernya"), dan **Ulangi** selalu menjalankan pemeriksaan awal lagi
  sebelum membuang apa pun. Dialog **Resync ulang** (dan **Ulangi**-nya
  selama salinan data belum selesai) mengelompokkan database replika menjadi
  "ada di master, disalin ulang" dan "hanya di replika, isinya hilang
  permanen"; sesudah salinan selesai (tinggal menghubungkan ulang MySQL,
  atau pekerjaan gagal di tahap sesudah **Salin data**), **Ulangi** tidak
  membuang atau menyalin apa pun lagi dan menyebut kelompok yang sama "ada di
  master" dan "tidak ada di master, isinya yang lama hilang permanen". Selama
  salinan belum selesai tetapi pekerjaannya sudah sampai tahap **Salin
  data**, dialog itu juga menulis "Percobaan sebelumnya mungkin sudah
  membuang sebagian atau semua database berikut dari <server>, jadi jangan
  mengandalkan isinya masih bisa diambil dari server ini." Bila hanya sebagian
  database disalin, database yang ada di master tetapi tidak dipilih muncul di
  kelompok tersendiri, "ada di master tetapi tidak dipilih, tidak disalin
  lagi: isinya di server ini hilang" (salinannya di master tidak disentuh).
  Tiap database kelompok
  kedua harus dicentang sendiri, dan panel mencocokkannya lagi dengan
  daftar database master yang dibaca langsung tepat sebelum pemeriksaan
  awal (pekerjaan ditolak bila daftar itu tidak bisa dibaca). **Lepas
  database** dengan hapus data juga meminta nama replika diketik.
  **Tambah database** yang sudah ada di replika menunggu dengan teks
  "Database X sudah ada di replika ini. Panel tidak bisa memastikan isinya
  sama dengan master. Isinya di replika akan dibuang permanen, lalu diganti
  salinan dari master."; **Setujui** meminta kata sandi dan nama setiap
  database itu diketik, lalu agent membuangnya tanpa binary log
  (`sql_log_bin=0`, riwayat GTID replika tidak berubah) dan memuat salinan
  master. **Setujui** (jenis apa pun) hanya berlaku untuk permintaan yang
  ditampilkan halaman saat tombolnya ditekan. Bila permintaan pekerjaan itu
  sudah berubah sejak halaman dibuka, atau halaman itu dibuka sebelum panel
  diperbarui, ditolak dengan "Tidak ada yang disetujui: permintaan
  persetujuan pekerjaan ini sudah berubah sejak halaman Anda dibuka, atau
  halaman itu dibuka sebelum panel diperbarui. Halaman yang tampil sekarang
  memuat keadaan terbaru: baca permintaannya, lalu setujui dari halaman ini
  bila sesuai dan tombol Setujui masih ada." Persetujuan yang harus antre di
  belakang tahap yang masih berjalan lalu tidak dipakai tidak dicatat
  berhasil: log pekerjaan memuat "Persetujuan tidak dipakai, jadi tidak ada
  yang dijalankan atas persetujuan itu: " beserta sebabnya, misalnya
  "permintaan persetujuan pekerjaan ini sudah berubah." Pertahanan ini
  melindungi dari salah klik dan konfirmasi basi,
  bukan dari panel yang disusupi: panel seperti itu tetap bisa
  memerintahkan pembuangan.
- Pin sumber menyimpan nama, dan pembangunan ulang menyambung ke nama itu.
  Sertifikat server sumber yang diperiksa agent menjaga identitasnya terhadap
  pemalsuan DNS oleh pihak yang tidak menguasai panel. Panel yang disusupi bisa
  mengalahkannya: panel memegang kunci CA MySQL dan bisa mengganti berkas CA di
  agent.
- **Laporan agent dibatasi.** Agent yang mengirim laporan atau kejadian
  terlalu sering atau terlalu besar hanya kehilangan kirimannya itu
  (sambungan tidak diputus), dan jumlahnya
  tampil di **Detail teknis**; satu pesan paling besar 1 MiB. Kejadian
  kunci start dan kunci promote juga dibatasi (10 beruntun, lalu satu tiap
  5 detik per server); kejadian pertama tiap jenis dalam 10 menit tetap
  diterima, jadi banjir satu jenis tidak menyembunyikan jenis lain. Lihat "Batas
  dari agent" di "Pemantauan".
- **Sensor kutipan data.** Nilai berkutip di pesan error MySQL (isi baris,
  mis. nama atau NIK pasien) disensor panel sebelum disimpan di
  `panel.db` (laporan agent, pesan dan log pekerjaan, galat terakhir
  replika, catatan promosi, hasil audit dari jawaban agent) dan sebelum
  dikirim ke Telegram. Sensornya heuristik: ia mengenali kutipan, bukan
  data. Data yang ditulis MySQL tanpa kutip (mis. teks `SIGNAL` trigger)
  tetap terbaca, dan nilai berkutip di pesan yang polanya tidak dikenal
  panel bisa tersisa sebagian bila nilainya sendiri memuat kutip. Teks
  lama di basis data, journal agent, dan log error MySQL di server
  database tidak disentuh. Lihat "Sensor kutipan data" di "Pemantauan".
- **Rantai hash audit** menangkap catatan yang diubah, disisipkan, atau
  dihapus di tengah oleh orang yang tidak menghitung ulang hash-nya. Ia
  tidak menangkap penulisan ulang seluruh `panel.db` atau penghapusan
  baris terakhir; untuk itu bandingkan dengan salinan di journal panel,
  sebaiknya yang diteruskan ke server lain. Lihat "Catatan audit".
- **Pin dilaporkan.** Setiap laporan pemantauan memuat pin peran dan sumber
  server. Master yang tidak dipin `master` (atau berkas pinnya tidak
  terbaca) tiga laporan berturut-turut memunculkan peringatan **Master
  tidak dipin**: di master seperti itu agent tidak menolak perintah yang
  bisa merusak replikasi. Lihat "Peran dan sumber yang dipin".
- **Penolakan selama kunci promosi.** Setelah promote terencana gagal dan
  panel tidak bisa memastikan kunci master sudah dibuka, panel menolak
  **Resync ulang**, **Buat replika**, **Tambah database**, **Lepas
  database** yang menghapus datanya, **Ulangi** pekerjaan itu, dan promote
  terencana baru di topologi tersebut sampai kunci terbukti dibuka (lewat
  **Buka kunci promote**, atau laporan master sesudah tenggat kunci dengan
  kedua bendera OFF), supaya penjaga kunci tidak mengkarantina master yang
  sehat. Promote darurat ditolak sampai tenggat kunci +60 detik lewat, atau
  sampai **Buka kunci promote** berhasil (lihat "Buka kunci promote" di
  "Promote").
- **Pairing server lokal hanya dari loopback.** Token `local-pair-token`
  hanya diterima dari alamat loopback (`127.0.0.0/8`, `::1`); percobaan dari alamat lain ditolak
  tanpa memakai token dan dicatat di audit (`agent_pair`). Bila panel tidak
  bisa memeriksa token itu, permintaan ditolak (gagal tertutup).
- **Reverse proxy di depan panel tidak didukung.** Pemeriksaan loopback
  pairing lokal, batas login per IP, dan IP di catatan audit memakai
  alamat asal sambungan yang sebenarnya. Di belakang proxy di host panel
  semua permintaan tampak datang dari `127.0.0.1`: token pairing lokal
  diterima dari mana saja, batas login per IP menjadi satu batas untuk
  semua orang, dan catatan audit kehilangan IP aslinya.
- **Nomor seri sertifikat MySQL diperiksa.** Panel hanya mencatat
  sertifikat MySQL yang dipasang bila nomor seri yang disajikan MySQL sama
  dengan yang diterbitkan panel (lihat "Sertifikat MySQL").
- **Tanda "terverifikasi" mengikuti laporan kesehatan.** Tanda bahwa
  replika memverifikasi sertifikat master dicabut begitu laporan replika
  menunjukkan verifikasi mati, misalnya replikasi diubah di luar panel.
  Tanda itu berasal dari laporan agent replika: agent yang disusupi di
  server replika bisa mengaku terverifikasi. Laporan dari agent yang
  versinya berbeda dari panel tidak mengubah tanda itu.
- Sertifikat agent dan sertifikat listener panel berlaku 2 tahun, CA 10
  tahun. Belum ada perpanjangan otomatis (belum dijadwalkan; direncanakan
  setelah Rencana 2); sampai saat itu, pasang ulang agent sebelum
  sertifikatnya habis. Listener panel membuat sertifikat baru setiap kali
  panel dimulai.
- **Folder cadangan.** Agent hanya membaca umur dan ukuran berkas terbaru
  di folder cadangan; ia tidak membuka berkas, tidak mengirim nama berkas,
  dan tidak mengikuti symlink di dalam folder. Risiko yang tersisa: panel
  yang disusupi bisa menunjuk agent ke path lain di luar folder yang
  ditolak (lihat "Cadangan (backup)" di "Pemantauan"), dan dengan begitu
  mengetahui dari kode status dan sebab yang dikirim agent apakah path itu
  ada, apakah itu folder, apakah di dalamnya ada berkas biasa (paling dalam
  tiga tingkat), dan apakah isinya lebih dari 10.000 entri, serta umur dan
  ukuran berkas terbarunya. Hal yang sama bisa dilakukan siapa pun yang bisa
  memasang symlink di path folder cadangan. Mengubah folder tidak meminta
  kata sandi panel: sesi yang sudah masuk, tanpa kata sandi, bisa mengganti
  folder, mengubah batas umur, atau mengosongkan folder, dan dengan itu
  membuat baris **Cadangan (backup)** yang merah menjadi kuning atau hijau
  serta menutup peringatan **Cadangan master usang**. Perubahan itu tercatat
  di **Audit**.
- **Gerbang prasyarat menahan salah langkah, bukan panel yang disusupi.**
  Daftar **Prasyarat** mencegah operator menjalankan tindakan terencana
  pada keadaan yang salah. Panel yang disusupi tetap bisa memerintahkan
  agent langsung, tanpa gerbang. Baris yang dibaca dari laporan atau jawaban
  agent (versi agent, pin master, jam, ruang disk, akun panel,
  performance_schema, cadangan) bisa dibuat hijau oleh agent yang disusupi.
  Dari panel sendiri, tiga cara bisa mengubah warna baris; semuanya
  tercatat di **Audit** dengan nilai lama dan barunya. Ambang disk:
  menaikkan ambang kritis di Pengaturan (tanpa kata sandi) tidak mematikan
  baris **Ruang disk**, karena baris itu merah mulai 95% apa pun ambangnya.
  Folder cadangan: mengganti folder (tanpa kata sandi) membuat baris
  **Cadangan (backup)** kuning dengan centang cadangan, bukan hijau, sampai
  agent master melaporkan folder baru itu. Pelepasan replika: replika yang
  dilepas tidak lagi dihitung baris **Pemeriksaan sertifikat TLS** maupun
  penolakan promote karena replika lain, dan **Lepas replika** meminta kata
  sandi panel setiap kali.
- **Baris yang salah merah menahan pekerjaan terencana.** Bila sebuah baris
  merah padahal keadaannya baik (misalnya laporan yang salah), tindakan
  terencana tetap ditolak sampai baris itu diperbaiki. Tidak ada tombol
  untuk melewatinya saat tindakan itu dimulai. **Ulangi dari tahap ini**
  pada promote terencana yang gagal sebelum perintah promote dikirim ke
  kandidat membaca lagi daftar **Prasyarat** dan meminta kata sandi panel
  setiap kali, seperti saat memulainya; bila master masih terkunci oleh
  promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari tahap ini**
  dan **Setujui** pada pekerjaan yang langkah sisanya tidak membuang data
  (misalnya Buat replika sesudah salinannya jadi, atau promote yang
  perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu.
  "Langkah sisanya" berarti langkah yang belum dijalankan pekerjaan itu.
  Promote darurat tetap bisa dijalankan.
- **Penerusan log audit hanya ditandai dengan tangan.** Panel tidak
  memeriksa apakah journal host panel benar diteruskan ke server lain. Tanda
  di **Pengaturan** hanya menyatakan bahwa seseorang mengaku sudah
  mengerjakannya. Barisnya tidak pernah merah. Hal yang sama berlaku untuk
  tanda cadangan `panel.key`.
- **Batas percobaan login dan konfirmasi.** Buka panel hanya dari jaringan
  admin (firewall atau VPN). Login salah dari luar tidak memblokir
  konfirmasi kata sandi sesi yang sudah login, dan tidak memblokir login
  dari browser yang pernah berhasil login. Browser yang belum pernah login
  bisa terkunci 15 menit selama serangan berlangsung; me-restart panel tidak
  menolong.
- **Jendela kata sandi.** Sesudah kata sandi panel Anda terbukti benar
  (login atau konfirmasi), selama 10 menit tindakan ringan tidak memintanya
  lagi: token pasang ulang agent, alamat master untuk replika, persetujuan
  restart MySQL master, Siapkan sebagai master pertama, Hubungkan MySQL yang
  mengganti akun, Stop replika, dan perubahan pemberitahuan Telegram.
  Tindakan yang menghapus data atau mengganti master, termasuk Buat
  replika, Tambah database, dan Ulangi promote terencana, tetap meminta
  setiap kali: sesi yang ditinggal terbuka tidak cukup untuk memulainya. Jangan tinggalkan browser
  yang sedang login: dalam 10 menit itu orang lain bisa melakukan tindakan
  ringan tadi.
- **Dua aturan yang tetap berlaku pada promote darurat.** Replika yang
  agent-nya berbeda versi dari panel tidak bisa dipilih: agent seperti itu
  bisa gagal di tengah promote. Bila satu-satunya replika ber-agent lama,
  perbarui agent-nya dulu (beberapa menit). Promote darurat juga ditolak
  selama topologi punya pekerjaan yang belum selesai; panel tidak
  membatalkannya sendiri. Buka pekerjaan itu dan tekan **Batalkan**.

**Risiko yang tersisa dari Rencana 5b-3 bagian A.** Jendela 10 menit: siapa
pun yang memegang sesi itu bisa melakukan tindakan ringan di atas, termasuk
membuat token pasang ulang agent dan mengubah alamat master untuk replika;
baris audit `agent_pair` dan `window` mencatatnya. **Jangan ganggu**,
**Batalkan**, **Sudah saya alihkan** dan pengaturan lain tetap tanpa kata
sandi: sesi tanpa kata sandi masih bisa membisukan pemberitahuan sebuah
server sampai 24 jam, dan mengulanginya. Sesi yang dicuri adalah sesi yang
sama: 20 tebakan salah si pencuri menolak konfirmasi admin; jalan keluarnya
keluar lalu login lagi. Serangan dari banyak alamat masih bisa memenuhi
pemeriksaan login dari browser tanpa cookie perangkat; cookie perangkat yang
dicuri memberi paling banyak 20 tebakan per 15 menit. Promote yang
perintahnya terkirim dan kandidatnya tidak pernah kembali tetap "selesai
sebagian" dan menahan promote lain di topologi itu, juga sesudah root
membuka master; jalan keluar master di keadaan itu adalah `unlock-master`
oleh root, dan root yang salah menilai syaratnya mendapat dua master. Selama
kunci promote mungkin berdiri, promote darurat menunggu tenggat kunci
(biasanya sekitar 31 menit sejak kunci diminta, paling lama sekitar 41 menit, dan sampai sekitar 46 untuk pekerjaan simpanan 0.2.0; dihitung dari saat promote gagal lebih pendek, dan kalimat penolakan menulis waktunya) bila agent master tidak
menjawab **Buka kunci promote**. Agent master yang disusupi bisa melaporkan
kunci sudah terbuka. Ukuran `read_only` sesudah restart hanya diuji pada
MySQL 8.0.46; server dengan `persisted_globals_load=OFF` mengabaikan nilai
tersimpan (untuk `skip_replica_start`, lihat "Bila promote gagal"). Nilai OFF yang tersimpan (`SET PERSIST`) mengalahkan
`read_only=ON` yang kelak ditulis orang ke my.cnf. Master yang agent-nya
belum diperbarui tidak menampilkan peringatan baca-saja sesudah restart.
Replika yang tidak tersambung dan laporan terakhirnya baca-saja tidak
menahan promote darurat; bila ia sudah menjadi master sejak laporan itu,
promote darurat tidak melihatnya (layar promote hanya menyebut replika
yang tidak terbaca). Operator yang terbiasa mengetik `ya` tetap bisa
menjalankan `set-role` atau `unlock-master` di terminal yang salah. Server
yang dipin master tetapi masih mereplikasi tetap bisa dibuka dari panel.
Panel yang disusupi tidak ditahan selama bangun ulang yang sudah disetujui
berjalan, dan persetujuan yang belum dipakai tetap berlaku sampai 24 jam
bila panel itu tidak memintanya berakhir. Master lama yang agent-nya
sendiri disusupi tetap bisa mengabaikan karantina. Sesi di dalam jendela 10
menit yang mengubah alamat master membuat karantina tertunda ditolak agent
sampai alamatnya dibetulkan; panel terus mencoba dan menampilkan
penolakannya. Kunci promote yang ditulis agent master versi lama tidak
mencatat alamat replika, jadi agent membaca replika itu lewat nama host-nya
(DNS) selama kunci itu berdiri, juga sesudah tenggatnya selama penjaga
kunci mempertahankannya (misalnya karena sebuah replika tidak terbaca).

### Keamanan rilis

`SHA256SUMS` diunduh dari rilis yang sama dengan binary-nya, jadi
pemeriksaannya hanya menangkap unduhan rusak atau tertukar, bukan rilis
yang dipalsukan (mis. akun GitHub yang dibobol). Rilis belum
ditandatangani; tanda tangan `SHA256SUMS` (minisign/cosign) dengan kunci
publik yang disematkan di `install.sh` belum dikerjakan (Rencana 2 tidak
memuatnya) dan harus ada sebelum fitur pembaruan agent otomatis. Sampai saat itu, pasang dari tag rilis
tertentu (`DBPANEL_VERSION=...`, dan URL `install.sh` dari tag yang sama,
bukan `main`) dan bandingkan `SHA256SUMS` dengan salinan yang didapat
lewat jalur lain bila memungkinkan.

## Build dari sumber

Butuh Go 1.26.10 atau lebih baru (`go.mod`; Go yang lebih tua mengunduh
toolchain itu sendiri). Binary statis (`CGO_ENABLED=0`):

```sh
make build   # -> dist/dbpanel
make test    # go vet, go test, dan pemeriksaan skrip instalasi
```

Untuk dua arsitektur sekaligus (`linux/amd64` dan `linux/arm64`):

```sh
make release VERSION=0.2.0   # -> dist/dbpanel_linux_{amd64,arm64} dan dist/SHA256SUMS
sudo DBPANEL_BIN=dist/dbpanel_linux_amd64 DBPANEL_BIN_DIR=dist bash scripts/install.sh
```

`DBPANEL_BIN_DIR=dist` menyalin kedua binary ke `/var/lib/dbpanel/panel/bin/`
agar panel dapat melayani agent berarsitektur lain tanpa internet.

## Menjalankan test

```sh
make test       # go vet, semua test (batas waktu 120 menit), dan pemeriksaan skrip instalasi
bash scripts/test_driver.sh -short   # hanya paket driver MySQL: empat proses go test sekaligus, log tiap proses di direktori yang dicetak
make test-e2e   # hanya test end-to-end
go test -short ./...   # cepat: tanpa test end-to-end
```

Test driver MySQL dan test end-to-end menjalankan `mysqld` sungguhan
(sekali pakai, di `/var/tmp`, port acak di 127.0.0.1), jadi `mysqld` harus
terpasang di mesin ini, mis. `sudo apt install mysql-server-8.0`. Tanpa
`mysqld` test itu dilewati (skip), bukan gagal. Bila dijalankan sebagai
root, `mysqld` berjalan sebagai user `nobody` (ganti dengan
`DBPANEL_TEST_MYSQL_USER`); direktori dasar bisa diganti dengan
`DBPANEL_TEST_MYSQL_DIR`. `scripts/test_driver.sh` menjalankan empat
proses test sekaligus, dan tiap proses menyalakan `mysqld` sendiri:
selama itu empat `mysqld` test atau lebih bisa berjalan bersamaan, jadi
siapkan memori dan CPU untuk itu.

Test end-to-end (perintah `make test-e2e` atau
`go test -timeout 30m -run TestE2E ./internal/panel/`) menjalankan panel,
agent dan `mysqld` sungguhan, lalu lewat UI:

- `TestE2EHTTPS`: sertifikat HTTPS yang dibuat panel sendiri, halaman
  `/sertifikat` dan unduhannya lewat HTTP biasa, pengalihan 301 ke
  `https://`, cookie sesi `Secure`, lalu perintah pasang agent persis
  seperti yang tampil di halaman server dijalankan dengan `bash` (curl
  berpin, `sha256sum`, skrip pemasang, binary hasil build pohon ini,
  `dbpanel agent pair` dengan pin) sampai agentnya online. Yang butuh root
  diganti tiruan di `PATH` (`sudo` menjalankan skrip dengan jalur
  `/usr/local/bin`, unit systemd, dan direktori agent dipindah ke direktori
  sementara; `systemctl`, `id`, `sleep`); perintah yang sama dengan pin
  lain harus ditolak `curl`;
- `TestE2ECreateReplica`: hubungkan MySQL, siapkan master (dengan
  sertifikat MySQL), buat replika untuk satu database, tambah database
  kedua, dan buat replika kedua dengan CLONE; replikasi kedua replika
  harus memverifikasi sertifikat master. Master juga sempat diberi
  sertifikat dari CA MySQL panel yang hanya memuat nama host lain:
  replikasi harus gagal (error 2026), dan sertifikat yang memuat
  `127.0.0.1` harus bisa tersambung lagi, jadi yang diperiksa memang nama,
  bukan hanya rantai sertifikat;
- `TestE2EMonitoring`: `STOP REPLICA` langsung di MySQL replika harus
  tampil sebagai Berhenti (di luar panel), membuka peringatan, dan
  mengirim satu pesan ke Telegram palsu (server `httptest`, tidak ada
  panggilan ke internet) dalam 30 detik; lalu Start, Stop, kunci yang
  terlepas dan Kunci kembali, dan Resync ulang;
- `TestE2EPinnedRole`: agent master menolak `mysql.dropDatabases` karena
  perannya dipin, dan panel menolak menghapus master yang masih punya
  replika.
- `TestE2EPromotePlanned`: tiga `mysqld` (master dan dua replika), promote
  terencana lewat layar pertimbangan dengan token konfirmasi; master baru
  bisa ditulis, replika lain mengikutinya, master lama `quarantined` dan
  `super_read_only=ON`, halaman master lama menampilkan "Kunci start:
  Terkunci"; layar pengalihan menampilkan koneksi aplikasi uji ke master
  lama dan baru menulis "Tidak ada koneksi aplikasi tersisa" setelah
  koneksi itu ditutup; **Sudah saya alihkan**; **Periksa data tertinggal**
  kosong; dengan koneksi aplikasi dibuka lagi, **Bangun ulang sebagai
  replika** tanpa centang `accept_connections` ditolak dan tidak memulai
  apa pun, dengan centang berhasil, dan kunci start dilepas; pesan
  Telegram memuat alamat master baru;
- `TestE2EPromoteEmergency`: dua transaksi tertahan di relay log replika A,
  `mysqld` master dimatikan paksa (agent-nya tetap hidup): layar
  pertimbangan membaca binlog di disk master (angka pasti) dan antrean
  terapan A; promote darurat (token dan nama master) menerapkan relay log
  dulu; replika B diarahkan ke A; karantina menulis kunci start (berkas dan
  baris `init_file`). Agent master lama dihentikan dan `mysqld`-nya
  dinyalakan: ia menyala baca-saja karena kunci start; orang membukanya
  dengan `SET GLOBAL super_read_only = OFF` dan menulis satu baris, lalu
  agent dinyalakan dengan laporan menyalanya dibuang sebelum sampai ke
  panel: ia memasang baca-saja lagi dan panel membuka tepat satu peringatan
  `master_start_late` dari hasil menyala di laporan pemantauan. **Periksa
  data tertinggal** menemukan 1 transaksi di `a.t` dan menutup peringatan
  itu, yang tidak terbuka lagi pada dua laporan berikutnya; **Amankan**
  menulis berkas yang diunduh lewat HTTPS dengan token dan memuat
  `INSERT`-nya, master lama dibangun ulang sebagai replika setelah root
  menyetujuinya dengan `approve` (konfigurasinya tidak lagi memuat
  `init_file` dan berkas kuncinya hilang), lalu berkas salvage, yang
  bertahan setelah bangun ulang, dihapus dengan token;
- `TestE2ERebuildFailsBeforeCopyThenLeftoverThenRetry`: sesudah promote
  terencana, satu baris ditulis di master lama dengan `super_read_only`
  dibuka dengan tangan; bangun ulangnya gagal di **Periksa master** (agent
  master baru dihentikan), sebelum salinan. Server tetap dikarantina,
  **Periksa data tertinggal** menemukan transaksi itu, dialog **Ulangi dari
  tahap ini** menyebutnya, dan sesudah **Ulangi** pekerjaan menunggu
  persetujuan daftar hapus: selama itu kotak **Master lama** hanya menulis
  "Bangun ulang sebagai replika sedang berjalan." dan server itu tidak
  tampil sebagai kartu replika; **Setujui** diterima, bangun ulang selesai,
  server itu replika dan kotaknya hilang;
- `TestE2ERebuildFailsAfterSettle`: master baru terus menulis pernyataan
  yang hanya bentrok di server yang dibangun ulang; bangun ulang
  mengakhiri karantina di **Sambungkan replikasi** lalu gagal di
  **Verifikasi**: server itu replika gagal biasa (**Resync ulang** dan
  **Ulangi dari tahap ini** tersedia, tanpa kotak **Master lama**);
- `TestE2ERelockAlert`: `SET GLOBAL super_read_only = OFF` di master lama:
  dalam dua putaran penjaga bendera itu menyala lagi dan panel membuka
  peringatan **Master lama sempat bisa ditulis** dengan pesan "MySQL master
  lama sempat tidak terkunci selagi berjalan; …"; **Periksa data
  tertinggal** menutupnya;
- `TestE2EGateRefusesPlannedPromoteThenAllows`: folder cadangan master yang
  tidak ada: agent melaporkannya tidak terbaca, layar promote menampilkan
  baris **Cadangan (backup)** merah dan tombolnya mati, promote terencana
  dengan token sah ditolak (409) tanpa memakai token, dan peringatan
  **Cadangan master usang** terbuka; folder dikosongkan: baris kuning,
  promote tanpa centang cadangan ditolak, dengan centang (token yang sama)
  selesai, dan audit memuat `backup_ack`;
- `TestE2EEmergencyPromoteSkipsRedRows`: baris cadangan merah dan MySQL
  master dimatikan: promote darurat tanpa centang "Saya sudah memastikan
  master lama mati atau terputus dari aplikasi" ditolak, dengan centang
  selesai, dan audit memuat `skipped_red` berisi `backup`;
- `TestE2EBackupFolderReported`: folder cadangan sungguhan di `/var/lib`
  (dihapus saat selesai) berisi satu berkas: halaman master menulis
  "Berkas terbaru: …"; berkas dijadikan 0 byte dan folder disimpan lagi
  (dikosongkan, lalu diisi): halaman menulis "… kosong (0 byte)." dan
  peringatan terbuka. Pemindaian terjadwal tiap 5 menit untuk folder yang
  tidak berubah tidak ditunggu test ini.

Test ini dilewati dengan `-short`.

Pemeriksaan di browser sungguhan (Chromium lewat Playwright) untuk dialog
konfirmasi kata sandi tidak ikut `go test` biasa:

```sh
go test -tags e2e_browser -timeout 10m -run TestE2EBrowserConfirm ./internal/panel/
```

Test itu menyiapkan master dan replika seperti di atas, lalu
`scripts/e2e_browser_confirm.js` login, klik **Resync ulang**, memberi
kata sandi salah (pesan galat tampil, tidak ada yang dikirim), lalu yang
benar: formulir harus terkirim dengan `confirm_token`. Butuh Node.js
dengan paket `playwright` dan Chromium-nya (test dilewati bila tidak ada).

Tur tangkapan layar (alat pengembang, bukan test) memotret setiap halaman
dalam kedua tema dan dua lebar (1440 dan 390 px), termasuk dialog
konfirmasi dan halaman Replikasi dengan dua topologi:

```sh
make screens                         # ke /tmp/dbpanel-layar
make screens SCREENS_DIR=/tmp/layar  # direktori lain
```

`TestE2EScreenshotTour` (tag `e2e_browser`, jalan hanya bila
`DBPANEL_SCREENSHOT_DIR` diisi) menyiapkan master dan dua replika,
menjalankan promote terencana, lalu `scripts/e2e_screenshot_tour.js`
menulis `<nn>-<halaman>-<tema>-<lebar>.png`, misalnya
`02-dashboard-gelap-390.png` (64 berkas). Halaman yang lebih lebar dari
layar dicetak sebagai `OVERFLOW <berkas>` dan membuat test gagal (setelah
semua tangkapan selesai). Kebutuhannya sama dengan
test browser di atas.

## Mengubah tampilan

Template HTML ada di `web/templates/`, CSS sumber di `web/src/app.css`.
Panel memakai Content-Security-Policy ketat: tidak ada skrip inline,
atribut `on...=` atau `style=` di template, dan Alpine.js yang dipakai
adalah build CSP. Atribut Alpine (`x-data`, `x-text`, `@click`, ...) hanya
boleh menyebut komponen, properti atau method yang didaftarkan di
`web/static/app.js`, bukan ekspresi JavaScript.
Aset hasil build ikut di-embed ke binary dan dikomit, jadi build biasa tidak
butuh Node.js maupun internet. Setelah mengubah template atau CSS:

```sh
scripts/tailwind.sh   # kompilasi Tailwind CSS + daisyUI -> web/static/app.css
scripts/vendor.sh     # unduh ulang Alpine.js (build CSP) -> web/static/vendor/ (bila ganti versi)
make build
```
