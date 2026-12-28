# Daftar perubahan dbpanel

Setiap task yang selesai dan lolos tinjauan mendapat satu nomor versi.
Nomor **bertanda rilis** sudah lolos audit keamanan dan uji akhir, dan hanya
nomor itulah yang boleh dipasang. Nomor lain adalah penanda kemajuan di
cabang kerja: sebagian baru aman setelah task pasangannya selesai.

| Versi | Status |
|---|---|
| 0.2.0 | **rilis** (cabang `main`) |
| 0.2.133 | **rilis** (cabang `main`); memuat semua perubahan 0.2.1 sampai 0.2.133, diaudit dan diuji sebagai satu kesatuan |
| 0.2.1 sampai 0.2.132 | penanda kemajuan; jangan dipasang sendiri-sendiri |
| 0.2.156 | **rilis** (cabang `main`); memuat semua perubahan 0.2.134 sampai 0.2.156 (akun per replika dan pemeriksaan sertifikat wajib), diaudit dan diuji sebagai satu kesatuan. Dipasang dari nol: pemasangan 0.2.133 tidak dipindahkan otomatis |
| 0.2.134 sampai 0.2.155 | penanda kemajuan; jangan dipasang sendiri-sendiri |
| 0.2.157 dan sesudahnya | penanda kemajuan (belum diaudit sebagai satu kesatuan); jangan dipasang |

## 0.2.157 dan sesudahnya (belum dirilis)

| Versi | Tugas | Isi |
|---|---|---|
| 0.2.157 | kunci backup di kandidat | Promote ke replika yang sedang di-backup (ada sesi memegang `LOCK INSTANCE FOR BACKUP`) kini ditolak **sebelum master disentuh**, dengan pesan yang menyebut sebabnya; sebelumnya promote terencana gagal setelah master dikunci dan master tetap baca-saja. Agent di kandidat memeriksa lagi tepat sebelum klaim, sehingga kegagalan di sana membuka master kembali. Bila galat itu tetap muncul sesudah klaim, pesannya menyebut backup sebagai sebab dan jalan keluar yang ada. Server yang tidak mencatat kunci ini, agent versi lama, dan pembacaan yang gagal pada promote darurat hanya menghasilkan peringatan di log pekerjaan; promote terencana dengan pembacaan gagal berhenti dan boleh diulang. |
| 0.2.158 | seri MySQL dan daftar versi yang diuji | Seri MySQL kini dihitung per jalur rilis (8.0, 8.4, 9.7; rilis lain masing-masing seri sendiri), bukan per angka depan: 9.0 dan 9.7 tidak lagi dianggap seseri untuk replikasi dan CLONE. Satu daftar "versi yang diuji" (8.0 dan 9.7) dipakai panel dan agent; agent melaporkan apakah versi servernya termasuk di dalamnya. Rangkaian uji bisa dijalankan terhadap build MySQL lain dan berlaku untuk 8.0.46 maupun 9.7.4. |
| 0.2.159 | pemasangan MySQL 9.7 | Panel memasang MySQL 9.7 (LTS) dari repositori resmi MySQL, bukan dari saluran "innovation" yang kini berisi 26.x. Pemasangan ditolak **sebelum server diubah** bila repositori itu tidak menyediakan paket untuk arsitektur atau rilis sistem operasinya, dan versi paket yang akan dipasang diperiksa dulu agar tidak terpasang seri lain. Belum dibuktikan dengan pemasangan paket sungguhan. |
| 0.2.160 | pemberitahuan versi belum diuji | Server dengan versi MySQL di luar yang diuji (8.0 dan 9.7) **tidak ditolak**: panel menyebut versinya, meminta centang persetujuan saat server disambungkan (dicatat di catatan audit), menandai server itu "versi belum diuji", dan mengulang peringatan di halaman konfirmasi promote dan pembuatan replika. Bila versi berubah menjadi belum diuji sesudah disambungkan, satu peringatan dikirim. Agent yang belum diperbarui ditandai "versi belum bisa dipastikan". Turunan MySQL (misalnya Percona) mendapat kalimat tersendiri dan tetap ditolak untuk menyiapkan master dan membuat replika, seperti sebelumnya. |
| 0.2.161 | dokumen versi yang diuji | README dan Panduan memuat tabel versi yang diuji (MySQL 8.0 dan 9.7 di Ubuntu 24.04), arti "belum diuji" dan apa yang dilihat operator, perlakuan untuk turunan MySQL dan MariaDB, serta batas yang diketahui untuk MySQL 9: akun `mysql_native_password` tidak bisa masuk, seri campuran ditolak, peningkatan data 8.0 ke 9 di tempat belum diuji, pemasangan 9.7 lewat panel belum dibuktikan dengan pemasangan sungguhan, dan turunan MySQL hanya dikenali dari namanya (Percona, MariaDB). |
| 0.2.162 | `drop-database` di MySQL 9.7 | `mysqldump` 9.7 bisa mencadangkan nama database yang memuat tanda kutip atau baris baru (8.0 tidak bisa) dan menuliskannya melewati beberapa baris, sehingga pemeriksaan cadangan menolak cadangan yang sebenarnya lengkap. Pemeriksaan itu kini membaca pernyataan `CREATE DATABASE` lintas baris, tetap huruf demi huruf. Tidak ditemukan jalan yang menghapus database dengan cadangan hilang atau tidak lengkap, di 8.0 maupun 9.7. |
| 0.2.163 | sesi dan token konfirmasi | Keamanan: setiap kali sandi panel terbukti (masuk atau konfirmasi tindakan), token sesi diganti dan token lama langsung tidak berlaku; masuk mengakhiri sesi sebelumnya di peramban itu. Token konfirmasi kini terikat pada sesi yang menerbitkannya. Sebelumnya cookie sesi yang dicuri ikut menikmati izin yang baru dibuka admin. Tidak ada permintaan baru bagi operator; tab lain tetap bekerja, dan halaman pekerjaan membaca ulang status saat alirannya tersambung lagi. |
| 0.2.164 | persetujuan hanya untuk yang ditampilkan | Persetujuan pekerjaan (hapus database, penghapusan untuk CLONE, mulai ulang MySQL, dan lainnya) kini hanya berlaku untuk permintaan yang tampil di halaman operator. Sebelumnya halaman yang basi bisa menyetujui permintaan lain yang sedang ditunggu pekerjaan itu, misalnya daftar hapus yang lebih panjang. Bila permintaan sudah berubah, tidak ada yang disetujui dan halaman menampilkan keadaan terbaru. Persetujuan yang tidak sempat dipakai dicatat sebagai tidak dipakai, bukan "ok". |
| 0.2.165 | daftar database yang terpotong | Daftar database yang terpotong (lebih dari 5.000) tidak lagi diperlakukan sebagai daftar lengkap: pekerjaan memakai daftar utuh dari agent, dan keputusan menghapus tidak pernah bersandar pada daftar yang terpotong. Tidak ada penolakan baru untuk server dengan banyak database. |
| 0.2.166 | berkas kunci tersimpan ke disk | Sesudah berkas kunci ditulis atau dihapus, foldernya ikut disimpan ke disk, supaya kunci tidak hilang atau muncul lagi sesudah listrik padam. Bila penyimpanan gagal, jawaban agent sesuai keadaan di disk (teks baru P757, P767, P768, P769) dan langkah lanjutan tetap dijalankan; menjalankan ulang menyelesaikannya. |
| 0.2.167 | master lama yang kembali sebagai master | Bila server yang dikarantina melapor terbuka lagi (misalnya mesinnya dipulihkan dari snapshot sebelum promote), panel memberi peringatan kritis yang benar dan tombol "Pasang karantina lagi". Panel tidak pernah mengunci sendiri server seperti itu. Bila root memang sengaja membukanya, peringatan bisa ditutup dengan satu konfirmasi dan halaman tetap menampilkan server itu terbuka. Karantina yang masih menunggu (master lama mati saat promote darurat) tetap dikirim begitu server tersambung, kecuali root baru saja membukanya; "Ulangi" mengikuti aturan yang sama. Agent mencatat pembukaan oleh root. README menjelaskan kapan `sudo dbpanel agent set-role master` diperlukan. |
| 0.2.168 | port replika tidak dilupakan sembarangan | `forget-replica-port semua` kini hanya melupakan port yang terbukti tidak dipakai: port replika yang MySQL-nya sekadar mati dipertahankan, supaya replika itu tetap dibaca sebelum master dibuka. Perintahnya mencetak per port apa yang dilakukan dan alasannya; satu port tetap bisa dihapus dengan menyebut nomornya. |
| 0.2.169 | daftar port penuh terlihat sebelum promote | Bila daftar port replika di master penuh, halaman server menampilkannya dan pemeriksaan sebelum promote memberi baris merah berisi urutan perintah yang mengosongkannya. Sebelumnya baru ketahuan saat promote ditolak. |

## 0.2.134 sampai 0.2.156 (akun per replika dan TLS wajib; dirilis sebagai 0.2.156)

| Versi | Tugas | Isi |
|---|---|---|
| 0.2.134 | 5c tugas 1 | Hanya uji: alat uji MySQL dan uji menyeluruh panel kini memakai alamat IP sungguhan (bukan 127.0.0.1); pengukuran di MySQL 8.0.46 untuk akun per replika dan login pemeriksa tanpa hak (U-1, U-2, U-3, U-6, U-7, U-11), hasilnya dicatat di `docs/superpowers/ledgers/2026-12-25-05c-measurements.md`; tidak ada perubahan pada panel atau agent |
| 0.2.135 | 5c tugas 2 | Hanya uji: pengukuran bagian kedua di MySQL 8.0.46 (U-4, U-5, U-8, U-9, U-10, U-12, U-13, U-14): mengganti akun replika tidak membuang data yang sudah diterima; akun yang dihapus baru benar-benar putus setelah sambungannya dimatikan; mengganti sertifikat MySQL tidak memutus replikasi yang berjalan; akun sementara ikut terhapus di server tujuan; hasilnya dicatat di buku ukur yang sama; tidak ada perubahan pada panel atau agent |
| 0.2.136 | 5c tugas 3 | Agent: perintah baru di master untuk membuat, menghapus, dan mendaftar akun replikasi per replika (`dbpanel_r…`, hanya hak replikasi, wajib TLS, hanya dari satu alamat IP); agent tidak mengubah akun yang sudah ada dan hanya bisa menghapus akun bernama `dbpanel_r…`; penghapusan juga memutus sambungan akun itu; perubahan akun yang tertahan cadangan dibatalkan, tidak dibiarkan mengantre; kata sandi tidak ikut tercatat di log. Belum dipakai panel (menyusul di tugas berikutnya) |
| 0.2.137 | 5c tugas 4 | Agent: akun sementara khusus CLONE (`dbpanel_klon_…`, hanya hak BACKUP_ADMIN); akun dump dan akun salin wajib TLS dan hanya dari satu alamat IP (bukan 127.0.0.1); perintah buat dan hapus akun sementara hanya menerima nama berbentuk persis akun dump atau akun salin di semua peran server, dan tidak mengubah akun yang sudah ada; akun dibuat langsung dengan wajib TLS dan perubahan yang tertahan cadangan dibatalkan; pembersihan tiap jam tidak menghapus apa pun bila agent tidak bisa melihat semua sambungan. Panel selalu mengirim dump lewat TLS |
| 0.2.138 | 5c tugas 5 | Agent: perintah baru untuk menguji login ke server sumber dari replika; sambungan selalu memakai TLS dan sertifikatnya harus sah untuk nama server sumber yang diminta (diperiksa terhadap CA dari panel), kalau tidak, tidak ada data login yang dikirim; melaporkan alamat replika seperti yang dilihat server sumber; jawaban server sumber yang tidak wajar ditolak dan kata sandi tidak ikut dikembalikan atau dicatat. Belum dipakai panel |
| 0.2.139 | 5c tugas 6 | Agent: perintah baru untuk mengganti akun replikasi sebuah replika di tempat tanpa membuang data yang sudah diterima tetapi belum diterapkan; ditolak bila penerapan data sedang berhenti dan masih ada data yang belum diterapkan; perintah yang mengubah replikasi di satu server kini dijalankan bergantian, dan data yang terbuang dilaporkan sebagai galat; "Ulangi" menyalakan lagi replikasi yang gagal dinyalakan; perintah arahkan-ulang bisa memakai akun per replika; kata sandi replikasi tidak lagi bisa ikut tercatat di log. Belum dipakai panel |
| 0.2.140 | 5c tugas 7 | Agent: sebelum salinan pertama untuk replika sebagian (dump beberapa database), akun layanan panel yang tersisa di server tujuan (akun per replika, akun salin, login pemeriksa) dihapus dan login pemeriksa dibuat di sana dengan wajib TLS, tanpa menulis ke binlog dan dengan server tetap baca-saja; salinan penuh, CLONE, dan tambah database tidak berubah; penggantian akun replikasi tidak lagi menunggu lama bila perintah replikasi lain sedang berjalan (ditolak dengan pesan untuk mengulang). Panel mengirim sandi login pemeriksa untuk salinan pertama sebagian |
| 0.2.141 | 5c tugas 8 | Panel: tabel akun replikasi per replika (keadaan membuat, aktif, hapus) beserta catatan akun yang masih harus dibuat atau dihapus di master yang sekarang; sandi akun dihapus dari tabel begitu akun ditandai hapus; akun yang baru selesai dibuat setelah penghapusannya tercatat menjadi kewajiban hapus lagi; panel mencatat alamat tempat agent tersambung. Belum dipakai alur panel |
| 0.2.142 | 5c tugas 9 | Panel: layanan akun replika. Satu tempat yang menentukan alamat replika menurut master, membuat akun per replika dan membuktikan loginnya, lalu melunasi akun yang masih harus dibuat atau dihapus di master (saat agent master tersambung dan sekali sehari); akun yang pembuatannya terhenti dibersihkan; penghapusan baru dicatat selesai setelah pasti tidak ada perintah buat yang masih berjalan; catatan audit untuk akun dibuat, dihapus, tertunda, dan lunas; alamat agent hanya disimpan bila sertifikatnya masih yang terdaftar. Belum dipakai alur panel |
| 0.2.143 | 5c tugas 10 | Siapkan master sekarang mewajibkan sertifikat MySQL dari panel: sertifikat dipasang (atau dipastikan sudah terpasang) lalu dibuktikan lewat sambungan TLS sungguhan sebelum master dinyatakan siap; gagal berarti pekerjaan gagal dengan sebab dan jalan keluarnya, tidak dilewati diam-diam. Akun MySQL yang mewajibkan sertifikat klien atau jenis sandi tertentu ditolak sejak pemeriksaan awal karena akan terputus (terukur di MySQL 8.0). Agent versi lama ditolak di langkah pertama dengan petunjuk pasang ulang agent. Panel mengingat bila login pemeriksa belum terbukti dibuat, dan tanda "master siap" dihapus saat persiapan dimulai dari awal sehingga Buat replika tidak bisa dimulai di master yang belum selesai disiapkan. Nama akun yang ganjil tidak lagi memotong pesan. |
| 0.2.144 | 5c tugas 11 | Buat replika, Resync ulang, bangun ulang dan tambah database memakai akun replikasi tersendiri per replika. Langkah baru "Buat akun replikasi" membuat akun itu di master dan membuktikan loginnya dari server tujuan sebelum ada data di server tujuan yang diubah atau dihapus. Penyalinan data dan sambungan replikasi selalu memeriksa sertifikat MySQL; master tanpa sertifikat dari panel ditolak di langkah pertama, dan sertifikat yang gagal dipasang di replika menggagalkan pekerjaan (tidak dilewati). Replikasi dihentikan bila dalam 1 menit sambungan belum terbukti memakai sertifikat yang benar. Pekerjaan replika yang tersimpan dari panel versi lama berhenti dengan pesan yang menyebut jalan keluarnya, dan replikanya tidak lagi macet berstatus sedang disync ulang. |
| 0.2.145 | 5c tugas 12 | Promote dan pengarahan ulang replika memakai akun per replika: sesudah master baru dibuka, setiap replika mendapat akunnya di master baru, loginnya dibuktikan, baru replika diarahkan; satu replika yang gagal tidak menghentikan yang lain, dan master baru tetap berjalan. Tidak ada perintah akun yang dikirim sebelum master baru dibuka atau ke master lama. Alamat replika yang berubah diikuti (alamat tercatat, sertifikat, akun baru). Replika yang masternya menolak akunnya (error 1045/1130) tidak dianggap kandidat sehat untuk promote terencana. Selama promote yang sudah dikirim belum selesai, tidak ada replika yang diarahkan ke master yang sedang digantikan. Pesan membedakan agent master dan agent replika yang terputus; replika yang menunggu diarahkan lagi saat agent master tersambung. Replika yang hanya pinnya berpindah (jawaban agent hilang) sekarang berakhir gagal dengan tombol Resync ulang, termasuk replika yang ditahan. Juga: pekerjaan salin (Buat replika, Resync ulang, bangun ulang, tambah database) berhenti dengan pesan jelas, sebelum ada data yang diubah, bila master sedang menolak tulisan. |
| 0.2.146 | 5c tugas 13 | "Lepas replika" dan "Hapus server" ikut menghapus akun replika itu di master, juga saat replika atau master sedang mati: yang belum bisa dikerjakan dicatat dan diselesaikan panel begitu server tersambung lagi, dengan penyebabnya ditampilkan bila agent menolak. Pilihan "Lepas, biarkan replikasi berjalan" dihapus. Selama promote yang sudah dikirim belum selesai, "Buat replika", "Resync ulang", "Tambah database" dan "Start replika" pada replika yang ditahan ditolak, supaya tidak ada replika yang disambungkan ke master yang sedang digantikan. Kandidat promote yang tidak terjangkau lalu dilepas tidak lagi disebut baca-saja: panel memperingatkan bahwa server itu mungkin sudah menjadi master dan harus diperiksa dulu. |
| 0.2.147 | 5c tugas 14 | Tombol baru "Perbaiki sambungan replikasi" di halaman replika: bila alamat IP replika berubah atau master menolak akun replika, satu tekan membuat akun replikasi baru di master, memasangnya di replika, membuktikan sambungannya, lalu menghapus akun lama. Data tidak disalin ulang dan tidak diminta kata sandi. Akun lama tidak dihapus sebelum sambungan baru terbukti. Halaman replika menjelaskan penyebabnya dan menunjuk tombol itu; Panduan mendapat bagian "Alamat replika berubah". |
| 0.2.148 | 5c perbaikan sesudah tugas 13 | Promote yang sudah dikirim lalu kandidatnya dilepas saat tidak terjangkau: pesan penolakan promote berikutnya kini menyebut keadaan sebenarnya dan hanya jalan keluar yang ada. Bila bekas kandidat itu tersambung lagi dan membuktikan promote-nya sudah berakhir, panel menutup catatan lama sendiri dan promote bisa dipakai lagi. Bila bekas kandidat mungkin menyimpan tulisannya sendiri, promote baru meminta centang persetujuan; bila bekas kandidat sedang bisa ditulis, promote ditolak di semua jalur (mulai baru, Ulangi, Teruskan promote) sampai server itu dibuat baca-saja, kecuali server itu sudah menjadi master topologi lain. Batas yang diketahui: bila bekas kandidat mati selamanya atau dihapus dari panel, topologi itu tidak bisa promote lagi dan harus dibongkar lalu replikanya disalin ulang. |
| 0.2.149 | 5c tugas 15 | Halaman master menampilkan dua peringatan baru: akun replika yang sudah dilepas tetapi belum terhapus di master (panel terus mencoba menghapusnya, sebab terakhir disebut), dan akun replikasi di master yang tidak dikenal panel, dengan jumlah sambungan aktifnya dan langkah yang harus diambil. Panel tidak pernah menghapus akun yang tidak dikenalnya. Daftar yang tidak terbaca tidak pernah dianggap bersih. "Perbaiki sambungan replikasi" juga ditawarkan untuk replika yang akunnya tidak tercatat di panel (misalnya sesudah panel dipulihkan dari cadangan). |
| 0.2.150 | 5c tugas 16 | Akun bersama `dbpanel_repl` diganti login pemeriksaan `dbpanel_cek@'%'` yang tidak punya hak apa pun: perintah agent baru `mysql.ensureCheckAccount` hanya membuat login itu (tanpa `GRANT`, wajib TLS) dan mencoba login-nya; `mysql.createReplUser` dihapus. Login yang tertangkap akun lain di server (mis. akun tanpa nama `''@'localhost'`) dikenali dengan mencocokkan sandi tersimpan, sehingga Siapkan master dan Buat replika tidak berhenti dengan pesan salah. Target tanpa TLS tidak lagi menghentikan Buat replika sebelum langkah sertifikat. Saran ganti sandi akun bersama dibuang dari README dan Panduan. Teks layar menyebut "login pemeriksaan", bukan "akun replikasi". Teks baru P707–P714. |
| 0.2.151 | 5c tugas 17 | Agent menolak setiap perintah yang menyebut server sumber atau server lain tanpa pemeriksaan sertifikat MySQL (tanpa `verify` atau tanpa berkas CA): `mysql.configureReplication`, `repoint`, `dumpFrom`, `cloneFrom`, `lockForPromote`, `unlockPromote`, `promote`, `quarantine`, `leftover`, `startReplica` dengan sumber, dan pembacaan server lain. Penolakan terjadi sebelum ada sambungan, perintah SQL, atau perubahan berkas. Karantina yang ditolak tidak mengubah apa pun dan master lama tetap terkunci. Server yang belum dihubungi tidak pernah dicatat sebagai "sudah menjawab". README dan Panduan menyebut batas perlindungan ini apa adanya. |
| 0.2.152 | 5c tugas 18 | Tombol terpisah "Wajibkan pemeriksaan sertifikat TLS" dibuang; pemeriksaan sertifikat sudah menjadi bagian dari "Siapkan master" dan "Buat replika". Pekerjaan lama jenis itu tetap tampil di riwayat tetapi tidak bisa diulang. Replika yang belum memeriksa sertifikat master ditandai merah di halaman master, dengan satu kalimat jalan keluar yang sesuai keadaannya (termasuk bila ada pekerjaan belum selesai, replika tidak mengikuti master ini, atau servernya sedang dikarantina). |
| 0.2.153 | 5c tugas 19 | Master mencatat replika yang tidak menjawab saat kunci promote dipasang, dan panel menulisnya di log pekerjaan. Bila promote batal, master membaca server-server itu sekali lagi sebelum membuka diri: bila ada yang bisa ditulis, punya transaksi sendiri, menolak login pemeriksaan, atau memakai sertifikat tak dikenal, master tetap terkunci dan semua server penghalang disebut (yang bisa ditulis selalu paling depan; daftar lengkap di log agent). Server yang tetap diam, yang namanya tidak ditemukan, atau yang baca-saja tidak menahan kunci. `forget-replica` menghapus server dari daftar itu. Kalimat "kunci terbuka sendiri" kini menyebut syarat ini. |
| 0.2.154 | 5c tugas 20 | Pembuktian ujung-ke-ujung dengan server MySQL sungguhan untuk akun per replika dan pemeriksaan sertifikat wajib: sembilan uji baru (pembuatan replika lewat tiga cara, sandi curian ditolak dari alamat lain, lepas replika, promote terencana dan darurat, perubahan alamat, kegagalan sertifikat, tombol lama hilang, agent versi lama). Uji ujung-ke-ujung lama disesuaikan dengan aturan baru. Perbaikan tampilan: spanduk kata sandi awal tidak lagi melebarkan halaman di layar sempit. |
| 0.2.155 | 5c tugas 21 | Uji penjaga kode: tidak boleh ada sambungan yang mematikan pemeriksaan sertifikat, tidak boleh ada akun kelolaan tanpa TLS, dan kata sandi tidak boleh masuk log atau catatan audit. README dan Panduan dilengkapi: tabel empat akun yang dibuat panel, batas-batas perlindungan (NAT, DHCP, CLONE, master lama yang dikarantina, cadangan `panel.key`/`panel.db`/CA), batas yang sudah diketahui untuk kandidat lama yang mati (dengan pemeriksaan wajib sebelum langkah pertama), dan bahwa "Perbaiki sambungan replikasi" juga menjalankan replika yang dihentikan. Daftar risiko diperbarui (R-217 sampai R-224). Uji driver dibagi menjadi empat kelompok. |
| 0.2.156 | 5c tinjauan akhir | Perbaikan dari tinjauan akhir dan audit keamanan. "Ulangi" pada pekerjaan salin yang gagal kini memasang akun replikasi baru bila alamat replika berubah, tanpa menyalin ulang, dan tidak pernah menghapus akun yang sedang dipakai. Akun dari pekerjaan yang gagal langsung dijadwalkan dihapus dari master. Layar untuk kandidat lama yang tidak bisa dipastikan kini menunjuk jalan keluar di Panduan. `unlock-master` menyebut server yang tercatat di kunci sebelum meminta konfirmasi. README dan Panduan mengingatkan agar tidak ada backup berjalan di kandidat sebelum promote terencana. |

## 0.2.1 sampai 0.2.133 (dirilis sebagai 0.2.133)

### Bagian A (sisa audit 5b-2)

| Versi | Task | Isi |
|---|---|---|
| 0.2.1 | 1 | Batas percobaan: anggaran konfirmasi per sesi dan cookie perangkat |
| 0.2.2 | 2 | Laporan langsung, catatan kunci, tenggat terpotong |
| 0.2.3 | 3 | Tindakan Buka kunci promote |
| 0.2.4 | 4 | Penolakan selagi catatan kunci berdiri |
| 0.2.5 | 5 | Penolakan bersama dan pembacaan langsung replika lain |
| 0.2.6 | 6 | "Ulangi" promote terencana sebelum kirim, seperti memulainya |
| 0.2.7 | 7 | Agent melaporkan "permintaan promote" di `mysql.status` |
| 0.2.8 | 8 | Terkirim, hasil belum diketahui |
| 0.2.9 | 9 | Jendela kata sandi |
| 0.2.10 | 10 | Pasang ulang agent |
| 0.2.11 | 11 | Alamat master untuk replika |
| 0.2.12 | 12 | Tindakan ringan lain |
| 0.2.13 | 13 | Masukan gerbang dan audit |
| 0.2.14 | 14 | Kunci per server dan karantina tertunda |
| 0.2.15 | 23 | Teks Lepas replika |
| 0.2.16 | 15 | R-188: ukur dulu |
| 0.2.17 | 16 | R-188: satu pasang fungsi kunci dan buka |
| 0.2.18 | 17 | `unlock-master` bertanya |
| 0.2.19 | 20a | Penjaga kunci membaca replika di alamat tercatat (bagian pertama) |
| 0.2.20 | 19 | Field "akan baca-saja sesudah restart" dan Perbaiki pengaturan tersimpan |
| 0.2.21 | 20 | Penjaga kunci membaca replika di alamat tercatat |
| 0.2.22 | 21 | `set-role` bertanya |
| 0.2.23 | 22 | Persetujuan bangun ulang berakhir bersama percobaannya |
| 0.2.24 | 24 | README, Panduan, pembaruan, test ujung ke ujung, catatan ukur, daftar teks |
| 0.2.25 | 18 | Status master membaca kedua bendera |

### Bagian B dan tambahan rancangan

| Versi | Task | Isi |
|---|---|---|
| 0.2.26 | 1 | Port dan direktori test MySQL; rig |
| 0.2.27 | 8 | Header: CSP, Clear-Site-Data, versi |
| 0.2.28 | 10 | Spanduk berkas kata sandi awal (T25) |
| 0.2.29 | 9 | Batas server HTTP dan sesi SSE |
| 0.2.30 | 2 | Paket test driver dipecah |
| 0.2.31 | 11 | Batas laju agent HTTP; inventaris otomatis |
| 0.2.32 | 12 | Pertumbuhan: peringatan, log pekerjaan, kejadian sambungan |
| 0.2.33 | 3 | 64 slot perintah agent |
| 0.2.34 | 4 | Tenggat putaran; folder sistem di agent; test pemindaian |
| 0.2.35 | 7 | Baris Prasyarat dari laporan segar; urutan Buat replika |
| 0.2.36 | 15 | Nama database tidak biasa di teks agent (A3) |
| 0.2.37 | 5 | Folder sistem di panel (T22, T22b) |
| 0.2.38 | 6 | Lingkungan bersih dan `runLifted` |
| 0.2.39 | 14 | Hak yang kurang dan pin tidak dikenal (T28) |
| 0.2.40 | 16 | T29, kartu Ganti master, tab lama |
| 0.2.41 | 18 | Sisa 5.10 sisi orchestrator dan web |
| 0.2.42 | 13 | Ukuran laporan agent |
| 0.2.43 | 25 | Sisa: halaman web |
| 0.2.44 | 19 | Sisa 5.10 sisi monitor panel |
| 0.2.45 | 23 | Sisa: promote di panel |
| 0.2.46 | 17 | Penanda generasi folder cadangan |
| 0.2.47 | 24 | Sisa: bangun ulang dan persetujuan |
| 0.2.48 | 20a | Sisa: membaca dan membuka kunci di agent |
| 0.2.49 | 20b | Sisa: memasang kunci promote di agent |
| 0.2.50 | 21 | Sisa: promote dan penjaga di agent |
| 0.2.51 | 22 | Sisa: restart baca-saja dan `set-role` |
| 0.2.52 | 25b | Putaran teks |
| 0.2.53 | 26 | README dan Panduan, sekali; daftar teks |
| 0.2.54 | 27 | Ujung ke ujung dan Chromium (CSP) |
| 0.2.55 | D0b | Panel: temuan periksa ulang gelombang perbaikan yang berdiri sendiri (N-1, P4, P61, N2) |
| 0.2.56 | D0a-1 | Agent: temuan periksa ulang gelombang perbaikan, bagian 1: `mysql.setReplicationFilter` dan catatan kedaluwarsa (N-1, N-3) |
| 0.2.57 | D1 | Kunci start: direktori dasar mysqld dan `<basedir>/my.cnf` (butir 6, Perilaku 1 dan 2) |
| 0.2.58 | D0a-2 | Agent: kunci promote kandidat tidak lagi hilang oleh perubahan peran; `unlock-master` pada server bukan master (N-2, N-6) |
| 0.2.59 | D2 | Kunci start: "belum terjamin" sesudah start yang melewati kunci (butir 6, Perilaku 4, 5, 8) |
| 0.2.60 | D16a | Panel: `decideSent`, tabel keputusan promote terkirim sebagai fungsi murni (butir 3, Perilaku 4, 6, 10) |
| 0.2.61 | D18 | Agent: persetujuan bangun ulang yang sudah dipakai; permintaan akhiri bernama (butir 4, Perilaku 1, 3) |
| 0.2.62 | D19 | Panel: utang "akhiri persetujuan" (butir 4, Perilaku 3, 4, 5) |
| 0.2.63 | D0c | Agent: pemegang catatan promote tidak menjalankan replikasi sendiri saat MySQL menyala; `mysql.restart` di himpunan catatan promote |
| 0.2.64 | D3 | Agent: catatan tahan (ditulis, dihapus, dilaporkan); `mysql.releaseRole` ditolak selama catatan promote ada (butir 2) |
| 0.2.65 | D4 | Agent: penolakan selama replika ditahan, penjaga, bukti dan lepas (butir 2) |
| 0.2.66 | D5 | Panel: status "Ditahan", kalimat jalan keluar, Start replika dengan akun (butir 2) |
| 0.2.67 | D6 | Panel: promote darurat ke server yang ditahan bila tidak ada replika lain yang terdaftar (butir 2) |
| 0.2.68 | D7 | Agent: tanda niat di kandidat sebelum membuka tulis (butir 1) |
| 0.2.69 | D8 | Agent: tanda niat di master: penjaga dan buka kunci promote (butir 1) |
| 0.2.70 | D9 | Panel: kalimat penutup "Buka kunci promote" selagi promote masih berjalan di kandidat (butir 1) |
| 0.2.71 | D10 | Agent: perintah "tahan" untuk kandidat; buka kunci master di samping kandidat yang isinya sudah disetujui (butir 5) |
| 0.2.72 | D11 | Panel: kotak pilihan dan "Buka master" saat kandidat memuat transaksi yang tidak ada di master (butir 5) |
| 0.2.73 | D12 | Panel: "Teruskan promote" di kotak pilihan; agent: batas waktu tunggu perintah "tahan" (butir 5) |
| 0.2.74 | D13a | Agent: tanda "terbuka" pada catatan promote; promote bertanda bisa dituntaskan kapan pun (butir 3) |
| 0.2.75 | D13b | Agent: promote pada server yang sudah bisa ditulis dituntaskan hanya bila master lama terbukti terkunci atau mati; kandidat terkunci tanpa kanal replikasi bisa dituntaskan (darurat bila master lama tidak menjawab); log menyebut transaksi yang hanya ada di master lama |
| 0.2.76 | D14 | Agent: laporan status menyebut master lama pada catatan promote, apakah pembukaannya terbukti, dan apakah berkas kunci promote masih berdiri |
| 0.2.77 | D15 | Panel: titik tak kembali promote dicatat hanya dari hasil pekerjaan; peringatan bila master lama terbuka lagi sesudah promote dikirim; teks "promote berakhir" yang jujur untuk kandidat yang ditahan atau dikarantina |
| 0.2.78 | D16b | Panel: berhenti dan bertanya sebelum menuntaskan promote di samping master lama yang dipakai lagi; kotak pilihan dengan "Teruskan promote" (kata sandi); pemberitahuan untuk promote darurat |
| 0.2.79 | D17 | Panel: "Batalkan promote" (kunci dan tahan kandidat; master lama tidak disentuh); "Kunci kembali" ditolak pada kandidat promote yang masih bisa ditulis; teks penolakan pemuatan baru; uji ujung-ke-ujung di MySQL sungguhan |
| 0.2.80 | D20 | Dokumen: README dan Panduan untuk semua teks dan batas rancangan tambahan; daftar teks baru untuk dibaca pemilik |
| 0.2.81 | Tinjauan seluruh rancangan tambahan | Perbaikan atas temuan tinjauan: teks untuk kandidat yang ditahan dan server tanpa baris kini menyebut langkah karantina master lama; kotak promote lama dibatasi; penolakan "digantikan" yang keliru diganti kotak dengan perintah perbaikan; promote yang bertabrakan tidak mengubah apa pun dan menyalakan kembali penerima data di replika bersih; peringatan agent tampil di log pekerjaan |
| 0.2.82 | Audit keamanan: panel dan web | Perubahan alamat tautan Telegram butuh konfirmasi; teks dari agent tidak lagi masuk kalimat panel tanpa tanda; tombol dan halaman tanpa kata sandi hanya memicu satu panggilan agent pada satu waktu; promote darurat ditolak bila ada master buatan root yang terkait topologi itu, dan menolak replika bertransaksi sendiri juga saat MySQL master mati; teks kandidat yang ditahan mengarantina master lama lebih dulu; TLS 1.2 hanya sandi AEAD; sesi tidak diperpanjang oleh muat ulang latar belakang |

### Bagian C (tanda kunci promote, temuan tinggi audit)

| Versi | Tugas | Isi |
|---|---|---|
| 0.2.83 | C1 | Pengukuran di MySQL 8.0.46 untuk tanda kunci promote: lima hal yang diandalkan rancangan terbukti benar (tanda terbaca oleh akun replikasi, tidak bisa diubah akun replikasi atau akun dump, tidak masuk binlog, bertahan setelah MySQL dinyalakan ulang, waktu nyala terbaca stabil). Hanya uji, belum ada perubahan perilaku |
| 0.2.84 | C2 | Agent: bagian dasar tanda kunci promote (nama tanda, tulis, baca, waktu nyala MySQL). Tanda baru ditulis dulu baru yang lama dihapus, sehingga gangguan di tengah menyisakan dua tanda (ditolak), tidak pernah nol. Baris izin yang aneh dibaca sebagai "tidak terbaca", bukan "tidak ada". Belum dipakai oleh promote |
| 0.2.85 | C3 | Agent: catatan promote membawa nomor kunci, dan nomor yang sudah terpakai disimpan di server (dicatat dulu, baru catatan promote dihapus). Catatan atau daftar yang tidak terbaca dianggap galat, tidak pernah dianggap kosong. Teks baru P327 untuk daftar yang barisnya rusak |
| 0.2.86 | C4 | Agent: calon master membaca tanda kunci master lama pada satu sambungan yang sama dengan status kunci, daftar transaksi, kunci start dan waktu nyala. Bacaan yang gagal, tidak lengkap atau berbeda antara dua kali baca dianggap "tidak terbaca", tidak pernah "tidak ada tanda". Belum dipakai oleh promote |
| 0.2.87 | C4b | Agent: catatan promote yang tidak terbaca hanya dibersihkan bila nomor kuncinya pasti tidak bisa dipakai ulang (dicek ke tanda kunci master lama) dan terbukti milik promote yang sama; selain itu tidak ada yang dihapus dan teks menyebut langkah root. Teks baru P328, P329, P334, P335; perintah set-role master tidak lagi mencetak "peran belum diubah" saat peran sudah berubah |
| 0.2.88 | C5 | Agent: master lama menulis tanda kunci promote bersamaan dengan kuncinya (satu langkah yang tidak bisa disela), dan mengembalikannya ke "tidak untuk siapa pun" saat tulis dibuka lagi atau saat penguncian gagal di tengah. Teks baru P310 bila tanda tidak bisa dipasang; master tidak dikunci dalam keadaan itu. Calon master belum membaca tanda ini |
| 0.2.89 | C6a | Calon master hanya membuka tulis untuk pertama kali bila tanda kunci master lama menunjuk dirinya dengan nomor kunci yang belum pernah dipakai; tanda yang tidak terbaca selalu berarti ditolak (P304-P307, P319, P321, P324, P325, P336). Belum lengkap tanpa 0.2.90 (aturan penyelesaian). |
| 0.2.90 | C6b | Agent: calon master yang sudah menyimpan catatan promote hanya menuntaskannya bila tanda kunci master lama masih menunjuk kunci yang sama; nomor kunci disimpan di catatan promote tepat sebelum tulis dibuka. Menutup celah dua master saat promote diulang sesudah calon master mati di tengah jalan. Teks P264 diubah; teks baru P308, P309, P337 (sementara). |
| 0.2.91 | C6c | Agent: calon master yang belum pernah membuka tulis, tidak tertinggal, dan tidak memuat transaksi sendiri memindahkan catatan promote lamanya ke kunci promote yang baru (P326); catatan yang dipindah tetap diperiksa seketat pembukaan pertama sampai lolos pembacaan terakhir. Teks P337 kini menyebut jalan keluar yang benar (Start replika, lalu promote lagi); teks baru P338. |
| 0.2.92 | C7 | Agent: master lama yang dikarantina mempertahankan tanda kunci hanya untuk calon yang ia baca sendiri sudah bisa ditulis; selain itu tanda dikembalikan ke "tidak untuk siapa pun". Server karantina yang dibangun ulang tidak bisa keluar dari karantina sambil membawa tanda kunci salinan (teks baru P339, P340). Penulisan tanda yang tidak mungkin berhasil tidak lagi membuka super_read_only, dan percobaan ulang diberi jeda. |
| 0.2.93 | C7b | Agent: server yang dimuat dari salinan (pasang replika, resync, bangun ulang) tidak lagi menyimpan tanda kunci promote milik server sumbernya; tanda salinan dikembalikan ke "tidak untuk siapa pun" sebelum pekerjaan dinyatakan berhasil, juga bila root memakai set-role di tengah penyalinan atau agent mati di tengah jalan. Teks baru P341-P344. |
| 0.2.94 | C8 | Agent (perintah root): lock-master dan unlock-master mengosongkan tanda kunci promote, dan lock-master membaca tanda serta menulis kuncinya dalam satu langkah yang tidak bisa disela, jadi kunci yang dipasang dengan tangan tidak pernah bisa dipakai calon master sebagai kunci promote. Teks baru P316, P317, P345. |
| 0.2.95 | C9 | Tes ujung-ke-ujung tanda kunci promote lewat panel dengan MySQL sungguhan (12 tes; hanya tes, produk tidak berubah) |
| 0.2.96 | C9b | Tombol Teruskan promote kini menuntaskan promote walau master lama sudah dikarantina (sebelumnya ditolak baris Pin master) |
| 0.2.97 | C10 | README: catatan Pembaruan untuk tanda kunci promote dan penjelasan semua pesan baru beserta langkahnya |
| 0.2.98 | C13 | Pemasangan agent: teks dan alamat kiriman panel dibersihkan/ditolak sebelum tampil di terminal root; peringatan pesan rusak dibatasi lajunya |
| 0.2.99 | C14 | Perintah set-role: bertanya dulu bila MySQL atau pin master tidak bisa dibaca, dengan teks yang menyebut akibatnya |
| 0.2.100 | C11 | Membuka tulis master dari panel kini mengambil tanda buka kunci dan kunci berkas lebih dulu; bila sedang dipakai, ditolak dengan teks yang menyebut jalan keluarnya |
| 0.2.101 | C12 | Kunci promote tetap terpasang bila master belum punya transaksi sendiri dan ada replika terdaftar yang bisa ditulis aplikasi; teks menyebut jalan keluarnya |
| 0.2.102 | perbaikan | Karantina tidak diakhiri pada putaran di mana tanda kunci salinan tidak bisa diperiksa; tes karantina yang gagal diperbaiki dan ditambah |
| 0.2.103 | gelombang akhir 2 | Agent (driver MySQL): 12 perbaikan kecil dari tinjauan; pesan penolakan promote di tahap akhir berakhir "promote dibatalkan"; pemegang tanda yang tidak terbaca ditulis "id tidak diketahui" |
| 0.2.104 | gelombang akhir 1 | Agent (perintah root dan pemasangan): unlock-master menghapus kunci lock-master di replika/karantina; pesan pemasangan gagal menyebut jalan keluar yang benar; pesan tidak lagi menyebut tombol atau perintah yang tidak jalan |
| 0.2.105 | gelombang akhir 5 | Agent: keluar dari karantina selalu menulis tanda pengaman (menutup satu jalur dua master); unlock-master mengambil tanda buka kunci dulu dan bertanya bila tanda itu dipegang pihak lain; beberapa pesan dibetulkan |
| 0.2.106 | gelombang akhir 3 | Panel: replika yang penerimanya berhenti tampil "Berhenti (di luar panel)" (bukan "akan menyambung sendiri") dan tidak ditawarkan untuk promote; alarmnya muncul setelah 1 menit dan tidak dipicu oleh promote panel sendiri; lima perbaikan kecil |
| 0.2.107 | gelombang akhir 6 | Agent: percobaan ulang sesudah set-role gagal menulis tanda pengaman kini berlaku di semua peran |
| 0.2.108 | gelombang akhir 4 | README dan halaman Panduan disamakan dengan semua perubahan gelombang akhir (pemasangan, lock-master/unlock-master/set-role, penolakan promote, status dan alarm replika) |
| 0.2.109 | perbaikan audit 2 | Agent: jalur berkas CA dari panel dibatasi, peran dibaca ulang tepat sebelum master dibuka untuk tulis, setiap set-role master menulis tanda pengaman; README menjelaskan apa yang dilewati --ya |
| 0.2.111 | 5b-3d tugas 2 | Agent: server yang pernah menjadi replika kini dicatat (catatan bekas replika) sebelum jejak replikasinya dihapus; belum ada penolakan baru |
| 0.2.110 | 5b-3d tugas 1 | Pengukuran di MySQL 8.0.46 untuk kunci bernama, kunci sewa dan klaim; menemukan kelemahan jalur tanda pengaman saat kunci cadangan dipegang (diperbaiki di tugas berikutnya) |
| 0.2.112 | 5b-3d tugas 3 | Agent: perintah panel yang akan menjadikan bekas replika sebagai master ditolak dan menyebut perintah root sebagai jalan keluarnya; pemasangan baru dan promote tidak perlu langkah root |
| 0.2.128 | 5b-3d tugas 3b | Agent: perintah ke MySQL yang bisa tertahan antrean kini dibatasi waktunya dan dibatalkan dengan bersih; penguncian master lama saat karantina tidak pernah menyerah dan tetap menahan tulisan baru sampai kunci terpasang |
| 0.2.129 | 5b-3d tugas 3c | Agent: setiap pembukaan kunci tulis sementara kini lewat satu jalur berbatas waktu yang memasang kunci kembali lebih dulu, memutus perintah yang menghalangi, dan menampilkan peringatan bila kunci belum terpasang; tidak membuka kunci selama backup berjalan |
| 0.2.130 | 5b-3d tugas 3d | Agent: server yang bukan master kini dikunci baca-saja oleh agent sendiri sebelum dimuat atau disambungkan ke sumber, sehingga urutan buka-lalu-muat tidak lagi menghasilkan salinan master yang bisa ditulis; alur panel yang biasa tidak mendapat langkah atau penolakan baru |
| 0.2.131 | 5b-3d tugas 3e | Agent: bekas replika tetap baca-saja setelah dilepas, di-reset, atau MySQL dinyalakan ulang; agent menyimpan kunci baca-saja lebih dulu atau menolak sebelum ada yang berubah, dan mengunci lagi bila MySQL menyala dalam keadaan bisa ditulis |
| 0.2.113 | 5b-3d tugas 4 | CLI root: set-role master kini menyebut bukti bahwa server pernah menjadi replika (termasuk bila MySQL mati atau tidak terbaca) dan bertanya dulu sebelum menjadikannya master; --ya tetap melewati pertanyaan |
| 0.2.114 | 5b-3d tugas 5 | Panel: baris merah "Bekas replika" di Siapkan master dengan jalan keluarnya; teks baru saat melepas replika; peringatan agent (server dikunci sendiri, MySQL menyala bisa ditulis lalu dikunci lagi) tampil di catatan pekerjaan dan halaman kendali; teks dari agent disensor tanpa menghilangkan kalimat jalan keluar; panduan bekas replika diperbarui |
| 0.2.115 | 5b-3d tugas 6 | Agent: daftar kode sekali-pakai punya dua batas (1 MiB untuk memakai kode baru, 8 MiB untuk membaca dan membersihkan) sehingga pembersihan catatan promote tidak bisa dimacetkan; daftar tidak pernah dipangkas |
| 0.2.116 | 5b-3d tugas 7 | Agent: bahan dasar klaim kandidat dan kunci sewa master lama (bentuk tanda kunci baru, sesi sewa, sesi klaim); belum dipakai, perilaku dan teks tidak berubah |
| 0.2.117 | 8 | Kandidat mengklaim master lama sebelum membuka tulisan: klaim, tunggu kunci sewa bebas, baca terakhir, periksa ulang dua kali, baru buka; pesan setelah kunci sewa bebas tidak lagi menjanjikan pembukaan dari panel |
| 0.2.118 | 9 | Sisi master lama (belum aktif): kolom klaim di berkas kunci, penjaga kunci sewa, dan aturan urutan pembukaan; master yang sudah terbuka tidak pernah dikunci ulang atau dicatat terkunci |
| 0.2.119 | 10 | Tanda kunci promote yang tertinggal tanpa berkas kunci dibersihkan otomatis tiap 30 detik; selama tanda itu ada master tidak dibuka; tanda yang tidak terbaca tidak pernah dianggap tidak ada, dan pesannya menyebut perintah root sebagai jalan keluar |
| 0.2.120 | 11 | Perintah root unlock-master di master: tanda kunci diganti dulu, klaim kandidat harus bebas, baru dibuka; jalan terakhir dengan mengetik buka paksa; di server bukan master hanya berkas kunci yang dihapus dan MySQL tidak disentuh |
| 0.2.121 | 12 | Promote ditolak sejak awal bila replika terdaftar menjawab tetapi menolak login (AG2-5); replika dikenali lewat alamat yang dihubungi, bukan nama; pesan terpisah bila replika itu masih tersambung |
| 0.2.122 | 13 | Panel mengenali kunci promote yang diklaim: Ulangi tanpa mengunci ulang dan tanpa batas waktu, kotak P403 menggantikan tombol Buka kunci promote, peringatan P420, P418/P418a di halaman server; klaim ikut laporan kesehatan; promote yang sudah terkirim tetap bisa diteruskan saat master lama mati; selama promote berjalan saran P179 tetap berlaku. Belum aktif sampai pekerjaan 15. |
| 0.2.123 | 14 | Sebelum mengunci master untuk promote, agent memeriksa lebih dulu dan menolak tanpa mengunci (P416a–c: klaim sedang dipegang, pengaturan tersimpan mati, kunci backup dipegang) lalu mengambil sesi sewa sebelum tanda kunci (P415); gagal sesudahnya menutup sewa paling akhir. Panel menampilkan nama bagian README pada P416a tanpa membuka teks berkutip lain. Dua uji usang disesuaikan. |
| 0.2.124 | 15 | Agent: tanda kunci promote kini berlaku di semua jalur yang membuka master sendiri; master yang kuncinya sudah diklaim kandidat tidak pernah dibuka otomatis, dan pembukaan lewat root tercatat |
| 0.2.125 | 16 | Berkas pemasangan agent (sertifikat, kunci, konfigurasi) ditulis utuh atau tidak sama sekali, sehingga pemasangan yang terputus tidak meninggalkan berkas setengah jadi (AG2-6) |
| 0.2.126 | 17 | Token pemasangan agent baru dianggap terpakai bersama terbitnya sertifikat, dan pemakaiannya masuk catatan audit (PC2-1, P410) |
| 0.2.127 | 18 | README dan Panduan diperbarui untuk klaim kandidat, persetujuan root, dan unlock-master; tes penjaga memastikan teks yang dikutip dokumen sama dengan yang ditampilkan panel |
| 0.2.132 | 5b-3d tinjauan akhir | Perbaikan dari tinjauan akhir dan audit keamanan: sebelum menulis lewat TCP agent memastikan pemilik port MySQL memang MySQL (bila bukan, tidak ada yang dikirim dan panel memberi peringatan); panel meminta kata sandi panel saat membuat replika baru dan menambah database; batas jumlah koneksi di port agent; pembukaan paksa oleh root bertahan; master lama dan bekas replika dibedakan dalam catatan; peringatan master mati tetap keluar walau port master ditempati program lain; unlock-master bisa lewat soket; banyak teks operator dibetulkan |
| 0.2.133 | 5b-3d perbaikan R302 | Agent dan panel: data sebuah server hanya disebut "salinan master lain" bila terbukti server itu pernah mengikuti server lain; tanpa bukti, teksnya mengatakan tidak bisa dipastikan dan melarang membuang data sebelum dibandingkan (master lama tidak lagi keliru disebut salinan); laporan dari agent versi lama atau saat MySQL tidak menjawab mendapat satu teks netral; catatan bukti tidak lagi bisa terhapus atau turun menjadi catatan biasa; yang ditolak dan diizinkan tidak berubah |

## 0.2.0 dan sebelumnya

134 task dalam 11 rencana (fondasi panel dan agent, buat replika, pemantauan,
prasyarat keamanan dan HTTPS, promote, penguatan audit, sistem desain, dua
master dan kehilangan data, mode ketat, satu aturan master lama, gerbang
prasyarat dan panduan). Rinciannya ada di `docs/superpowers/plans/` dan
`docs/superpowers/ledgers/`.
