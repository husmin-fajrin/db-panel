# Audit Keamanan dbpanel — Rencana 5b-3d (Klaim Kandidat dan Persetujuan Root)

- Tanggal: 2026-12-23
- Lingkup: Rencana 5b-3d (klaim kandidat pada promote terencana dan persetujuan root sebelum master lama atau bekas replika dibuka), rentang commit `57ccfec..1b98b07` di cabang kerja `claude/install-superpowers-plugin-ev2k9i`.
  - Audit dilakukan pada `80b9c00` (rentang `57ccfec..80b9c00`), oleh dua pihak: **audit keamanan sisi agent** (bobot pada rentang rencana) dan **audit keamanan sisi panel** (seluruh panel pada `80b9c00`, termasuk header).
  - Gelombang perbaikan, perbaikan lanjutan, dan perbaikan test: `80b9c00..1b98b07`. Perbaikan diperiksa lagi pada diff-nya (pemeriksaan ulang sisi agent, panel, dan keamanan, lalu tiga putaran pemeriksaan perbaikan).
- **Kedua audit dikerjakan dengan membaca kode saja.** Tidak ada test, build, browser, mysqld, atau serangan yang dijalankan oleh auditor, jadi temuan mereka tidak direproduksi oleh mereka. Sebagian direproduksi saat diperbaiki; itu disebut di baris masing-masing.
- Kategori: OWASP Top 10 2021: A01 kontrol akses, A02 kriptografi, A03 injeksi, A04 desain tidak aman, A05 salah konfigurasi, A06 komponen rentan, A07 identifikasi dan autentikasi, A08 integritas perangkat lunak dan data, A09 log dan pemantauan, A10 SSRF.
- Nomor temuan melanjutkan folder ini: SEC-295..SEC-320. S1-n adalah nomor asli audit sisi agent, S2-n nomor asli audit sisi panel.

## 1. Ringkasan

| Status | Jumlah | Temuan |
|---|---|---|
| Diperbaiki | 12 | S1-1, S1-2, S1-4, S1-5, S2-1, S2-2, S2-3, S2-4, S2-5, S2-6, S2-8, S2-11 |
| Diperbaiki sebagian, sisanya ditunda | 2 | S1-3, S2-7 |
| Ditunda | 8 | S1-7, S1-9, S1-11, S2-9, S2-10, S2-13, S2-14, S2-15 |
| Diterima sebagai batas yang diketahui | 4 | S1-6, S1-8, S1-10, S2-12 |

Tingkat menurut auditor: tidak ada Kritis; 2 Tinggi (S1-1, S2-1), 2 Sedang (S1-2, S2-2), 14 Rendah, 8 Info. Kedua temuan Tinggi dan kedua temuan Sedang diperbaiki.

## 2. Temuan sisi agent

| Nomor | Asli | Tingkat | OWASP | Apa yang bisa terjadi | Status |
|---|---|---|---|---|---|
| SEC-295 | S1-1 | Tinggi | A04 | Pemegang kata sandi replikasi (ada di setiap replika), atau backup yang lama, bisa membuat master yang baru dibuka paksa oleh root terkunci lagi dalam sekitar 30 detik, berulang-ulang. | **Diperbaiki** `1892e1c` (direproduksi pada mysqld sungguhan sebelum diperbaiki). Sisa sempit: R298, bagian 5. |
| SEC-296 | S1-2 | Sedang | A07, A02 | Akun lokal di server basis data mengambil port MySQL saat MySQL mati, lalu memperoleh kata sandi akun administrator MySQL milik agent. Hanya bila host diketik sebagai alamat TCP di "Hubungkan MySQL". | **Diperbaiki** `0d41299`: agent memeriksa pemilik program di port itu sebelum mengirim apa pun. Teks dan jalan keluarnya sesudah penolakan dibetulkan `c236884`, `c8529d2`. Penjaga yang panik tidak lagi mematikan agent: `da7496e`. Akibat baru untuk perantara (bagian 5). |
| SEC-297 | S1-3 | Rendah | A07 | Program palsu di soket MySQL (soket di direktori yang bisa ditulis siapa saja, MySQL mati) menerima kata sandi root MySQL. | **Diperbaiki sebagian** `36119c8`: root diperingatkan sebelum mengetik kata sandi; `c8529d2`: jalan soket `unlock-master` sesudah penolakan port memeriksa pemilik soket. Sisanya **ditunda**: kata sandi akun yang tersimpan masih dikirim ke soket unix tanpa pemeriksaan (R-209). |
| SEC-298 | S1-4 | Rendah | A03 | Teks dari MySQL (nama akun, nama skema) tampil mentah di terminal root, termasuk dalam perintah `REVOKE` siap salin. | **Diperbaiki** `36119c8`: karakter kendali dibuang; untuk nama yang tidak biasa perintah siap salin tidak ditulis. |
| SEC-299 | S1-5 | Rendah | A09 | Panel yang dibobol mengirim nama perintah sangat panjang sehingga journal cepat berputar dan catatan persetujuan root hilang. | **Diperbaiki** `36119c8`: dipotong 64 byte. |
| SEC-300 | S1-6 | Rendah | A08 | Pemegang akun MySQL agent menanam tanda kunci palsu sehingga master yang sehat dikunci. | **Diterima**: arah gagalnya ke baca-saja dan `unlock-master` mengakhirinya; audit menyatakan tidak perlu perubahan kode. README menyebut dua langkah sesudah mengganti akun yang dicuri. |
| SEC-301 | S1-7 | Rendah | A05 | Unit systemd agent belum memakai `ProtectKernelLogs`, `ProtectClock`, `ProtectHostname`, `UMask=0077`. | **Ditunda**: perlu diuji pada pemasangan systemd sungguhan (R-210). |
| SEC-302 | S1-8 | Info | A02 | Kata sandi replikasi dan clone ada di teks pernyataan selama berjalan; akun MySQL dengan hak `PROCESS` mungkin bisa membacanya. | **Diterima**: MySQL tidak menyediakan bentuk berparameter. Anjuran: jangan beri `PROCESS` ke akun pelaporan. |
| SEC-303 | S1-9 | Info | A08 | Sesudah listrik padam, nama berkas lama bisa muncul lagi (fsync direktori tidak ada di beberapa penulisan). Untuk berkas kunci arahnya aman. | **Ditunda** (R-212). |
| SEC-304 | S1-10 | Info | A05 | Kait test ikut terkompilasi di biner rilis. | **Diterima**: auditor tidak menemukan pesan, flag, berkas, atau variabel lingkungan yang bisa memasangnya. |
| SEC-305 | S1-11 | Info | A06 | Dependensi belum dicocokkan dengan basis data kerentanan. | **Ditunda**: `govulncheck` tidak tersedia (bagian 6). |

## 3. Temuan sisi panel

| Nomor | Asli | Tingkat | OWASP | Apa yang bisa terjadi | Status |
|---|---|---|---|---|---|
| SEC-306 | S2-1 | Tinggi | A01, A04, A07 | Sesi yang sudah login, tanpa kata sandi (layar ditinggal atau cookie dicuri), menyalin seluruh basis data pasien dan kata sandi replikasi ke servernya sendiri lewat "Buat replika". | **Diperbaiki** `57822a7` (disetujui pemilik): "Buat replika" dan "Tambah database" selalu meminta kata sandi. Sisa kecil: dialog "Buat replika" tidak menyebut nama server tujuan. |
| SEC-307 | S2-2 | Sedang | A05, A04 | Siapa pun di jaringan membuka ribuan sambungan ke port agent (8443) sampai panel tidak bisa dipakai. | **Diperbaiki** `b82eacd`: batas sambungan yang belum terbukti. Sisa: R-214. |
| SEC-308 | S2-3 | Rendah | A04 | Membuka banyak halaman sekaligus mengisi semua slot perintah agent. | **Diperbaiki** `f004a6e`. |
| SEC-309 | S2-4 | Rendah | A03, A09 | Agent yang dibobol menaruh perintah palsu di dalam kalimat panel yang menyuruh root, juga lewat Telegram. | **Diperbaiki** `f004a6e`: hanya bentuk alasan yang dikenal yang tampil; selain itu "alasan tidak dikenal". Bentuk-bentuk itu dikunci test `3f28bac`. |
| SEC-310 | S2-5 | Rendah | A09 | Teks kesehatan palsu meloloskan data baris melewati penyensor. | **Diperbaiki** `f004a6e`. |
| SEC-311 | S2-6 | Rendah | A09 | `reset-password` dan `reset-local-agent` tidak meninggalkan baris audit. | **Diperbaiki** `36119c8`. Kedua baris itu tidak disalin ke journal panel. |
| SEC-312 | S2-7 | Rendah | A07 | Sesi hidup 12 jam menganggur, dan sambungan ulang aliran peristiwa memperpanjangnya. | **Diperbaiki sebagian** `36119c8`: aliran peristiwa tidak lagi memperpanjang sesi. **Ditunda**: batas menganggur yang lebih pendek adalah keputusan pemilik (R-211). |
| SEC-313 | S2-8 | Rendah | A01, A07 | Agent dengan sertifikat lama masih bisa menempel dalam jendela sempit saat diganti. | **Diperbaiki** `36119c8`. |
| SEC-314 | S2-9 | Rendah | A07 | Pemegang banyak jaringan IPv6 mengisi tabel pembatas login sehingga browser baru tidak bisa masuk. | **Ditunda**: batas per /48 bisa mengunci satu organisasi penuh. Jaga UI di jaringan admin. Sudah tercatat di R-181 (varian). |
| SEC-315 | S2-10 | Rendah | A01, A09 | Sesi tanpa kata sandi melonggarkan ambang peringatan atau mendiamkan server sehingga pemantauan buta. | **Ditunda**: konfirmasi saat ambang dilonggarkan adalah keputusan pemilik. Sisa R-191. |
| SEC-316 | S2-11 | Rendah | A08 | Tailwind dan daisyUI diunduh saat build tanpa checksum. | **Diperbaiki** `36119c8`: SHA-256 dipatok. Untuk daisyUI, sum-nya berasal dari berkas yang diunduh saat itu (tidak ada daftar resmi yang ditemukan). |
| SEC-317 | S2-12 | Info | A05 | Balasan 400/431 dari server HTTP Go tidak membawa header keamanan. | **Diterima**: teks tetap tanpa data pengguna; audit menyatakan tidak perlu tindakan. |
| SEC-318 | S2-13 | Info | A10, A02 | Klien Telegram mengikuti pengalihan, sehingga token bot bisa ikut terkirim; hanya Telegram yang bisa memicunya. | **Ditunda** (R-212). |
| SEC-319 | S2-14 | Info | A09 | Peringatan kontrol sekali tampil bisa habis oleh tab lain. | **Ditunda** (R-212). |
| SEC-320 | S2-15 | Info | A06 | Dependensi belum dicocokkan dengan basis data kerentanan. | **Ditunda**: `govulncheck` tidak dijalankan (bagian 6). |

Header dan akses (dibaca, bukan diamati di jaringan): audit sisi panel menilai set header UI kuat (CSP tanpa `unsafe-inline`, `unsafe-eval`, atau CDN) dan tidak berubah pada rentang ini; semua rute selain berkas statis, login, logout, dan sertifikat menuntut login; tidak ditemukan pengambilalihan tanpa login, injeksi SQL, XSS, atau CSRF yang bekerja.

## 4. Temuan pemeriksaan ulang yang menyangkut keamanan

Ditemukan sesudah perbaikan, di luar penomoran SEC di atas.

| Temuan | Status |
|---|---|
| server_uuid kandidat yang disimpan menutupi nama master yang terakhir diikuti, sehingga root hanya disuruh memeriksa server yang salah (jalan ke dua master). | Diperbaiki `70cc1a3`; jalan lain yang sama (`set-role unassigned`) diperbaiki `150f5a9`. |
| Penolakan port MySQL terbaca "MySQL mati", jalan keluarnya terpotong, dan `unlock-master` ikut ditolak. | Diperbaiki `c236884`, `c8529d2`. |
| Program yang bergantian menolak dan diam di port menekan semua peringatan master mati. | Diperbaiki `78a31cf`. |
| Master lama yang tidak pernah jadi replika disebut "salinan master lain". | Diperbaiki `d0cd7bb` untuk master yang dikarantina versi ini; sisanya (R302) diperbaiki `ca83579..d163146`, lihat bagian 5. |

## 5. Yang diketahui belum selesai

### Tidak dikerjakan

- **S1-7**: pengerasan systemd unit agent (perlu test pada systemd sungguhan).
- **S2-7, paruh kedua**: batas sesi menganggur yang lebih pendek (keputusan pemilik).
- **S2-9**: pembatas login per /48 untuk IPv6.
- **S2-10**: konfirmasi saat ambang dilonggarkan (keputusan pemilik).

### Batas yang diterima

- **R298.** MySQL yang dinyalakan ulang di luar panel sementara pembukaan paksa masih berlaku (tanda kunci belum bisa diganti) bisa dikunci lagi oleh agent. P417 dan P455 mengatakannya. Jalan keluar: jalankan `sudo dbpanel agent unlock-master` lagi (R-206).
- **R302 (sudah diperbaiki, `ca83579..d163146`).** Dulu teks menyebut master lama tanpa penanda sebagai "bekas replika … datanya salinan master lain". Sekarang agent dan panel menyebut data "salinan" hanya bila terbukti server itu pernah mengikuti server lain (replikasi dipasang oleh agent, atau saluran replikasi terlihat oleh agent pada server yang dipin replika). Tanpa bukti, teksnya mengatakan tidak bisa dipastikan dan melarang membuang data sebelum dibandingkan (P515, P519, P522, P523–P525, P527, P528). Laporan tanpa keterangan bukti (agent versi lama, atau MySQL di server itu tidak menjawab) mendapat satu teks netral. Yang ditolak dan yang diizinkan tidak berubah. Diperiksa dua kali pada diff-nya; pemeriksaan kedua tanpa temuan penting (R-207). Sisa kecil yang dicatat: kata peran "bekas replika" (tanpa kata "salinan") masih dipakai tanpa bukti di beberapa teks; replika asli yang tidak pernah terlihat oleh agent versi ini mendapat teks "tidak bisa dipastikan" (sisi aman); saluran replikasi yang dibuat root dengan tangan pada master lama yang dipin replika dihitung sebagai bukti; tanda "replika" yang tertinggal tetap menyebut "salinan" bila berkas peran tidak terbaca (server tetap ditolak).
- **Pemasangan dengan perantara.** Bila MySQL dicapai lewat port yang tidak dimiliki MySQL (HAProxy, ProxySQL, MySQL Router dengan akun sendiri, atau container dengan port yang diteruskan) dan host tersimpan berupa alamat TCP, agent tidak masuk ke MySQL; tindakan yang mengubah MySQL, termasuk promote, ditolak. Dulu diterima. Jalan keluar: "Hubungkan MySQL" dengan Host dan Port dikosongkan, atau diisi alamat dan port mysqld sendiri (R-208).
- **Server yang tidak bisa dibuka sesudah dua gangguan beruntun.** Pembukaan yang gagal mengganti tanda kunci, lalu MySQL mati sebelum dicoba lagi, meninggalkan master terkunci sampai root menjalankan `unlock-master` (R-216).
- MySQL lain yang tidak terkait, di port replika yang tercatat pada host dalam daftar, membuat promote ditolak; jalan keluarnya `forget-replica-port` (R-215).
- Sisa risiko desain ada di spesifikasi Rencana 5b-3d bagian 11 (R-D1..R-D12) dan tidak diulang di sini.

### Sisa dari pemeriksaan ulang keamanan yang belum diperbaiki

- Pemeriksaan pemilik port mempercayai berkas opsi MySQL walau bisa ditulis siapa saja (R-209).
- Bagian penjaga yang panik di setiap putaran hanya terlihat di log agent, tidak di panel (R-213).
- 64 slot sambungan belum terbukti untuk agent dikenal bisa diisi dari alamat atau /64 yang sama (R-214).

## 6. Belum diverifikasi

- Kerentanan (CVE) pada dependensi, toolchain Go, dan Alpine: `govulncheck` tidak tersedia; tidak ada klaim ke arah mana pun.
- Header dan TLS di jaringan sungguhan dan browser (termasuk proxy di depan panel).
- Paparan jaringan produksi: siapa yang bisa menjangkau port 8443, 8080, dan port MySQL; izin berkas produksi; apakah journal diteruskan ke mesin lain; nilai host MySQL yang tersimpan di server produksi.
- Kasus IPv6 `::1` pada pemeriksaan pemilik port: mesin test tidak punya IPv6; pembacaan `tcp6` hanya diuji pada contoh.
- Hanya MySQL 8.0.46 yang diukur.
- Rilis tidak ditandatangani (R-040, sudah tercatat).

## 7. Bukti test

Gerbang test yang tercatat, menurut tahap dan commit. Sejak `1cb7fd2` hanya berkas test yang berubah (`6232e14`, `3f3b82a`, `1b98b07`), sehingga tahap yang lulus di `1cb7fd2` tidak diulang.

| Tahap | Commit | Hasil |
|---|---|---|
| agent | `1cb7fd2` | PASS |
| driver | `1cb7fd2` | PASS (3 bagian) |
| e2e1 | `1cb7fd2` | PASS |
| e2e2a | `1cb7fd2` | PASS |
| legacy | `1cb7fd2` | FAIL, satu test (balapan di test, diperbaiki `6232e14`) |
| panelrest | `1cb7fd2` | FAIL, `TestE2EBrowserCSPTour` (balapan di test, diperbaiki `1b98b07`) |
| e2e2b | `1cb7fd2` | FAIL, satu test (balapan di test, diperbaiki `3f3b82a`) |
| panelrest | `1b98b07` | PASS |
| e2e2b | `1b98b07` | PASS |
| e2e3 | `1b98b07` | PASS |
| legacy | `1b98b07` | PASS (tiga bagian, 1.427 test) |

Sesudah perbaikan R302 (`ca83579..d163146`, kode agent dan panel berubah) semua tahap diulang. `e1639b0` hanya mengubah satu berkas test driver, sehingga tahap yang lulus di `d163146` tidak diulang.

| Tahap | Commit | Hasil |
|---|---|---|
| agent | `d163146` | PASS |
| driver | `d163146` | PASS (3 bagian) |
| legacy | `d163146` | FAIL, `TestStartStateSurvivesFailedWrite` (andaian waktu di test, diperbaiki `e1639b0`) |
| panelrest | `d163146` | PASS |
| e2e1 | `d163146` | PASS |
| e2e2a | `d163146` | PASS |
| e2e2b | `d163146` | PASS |
| e2e3 | `e1639b0` | PASS |
| legacy | `e1639b0` | PASS (3 bagian) |

## 8. Yang perlu diketahui pemilik

1. Di setiap server, biarkan host MySQL kosong di "Hubungkan MySQL". Bila pernah diketik alamat, sambungkan ulang dengan host kosong dan ganti kata sandi akun itu.
2. Kata sandi replikasi ada di setiap replika. Replika yang dibobol berarti kata sandi itu harus diganti; melepas replika saja tidak cukup.
3. Batasi port 8443 dan port MySQL hanya untuk server yang dikenal, kunci layar yang ditinggal, dan teruskan log ke mesin lain.
4. Aktifkan pemeriksaan sertifikat TLS di semua server.
5. Jam yang salah bisa membuat master terkunci. Pakai sumber waktu tepercaya.
