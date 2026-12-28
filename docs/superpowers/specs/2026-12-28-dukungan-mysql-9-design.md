# Dukungan MySQL 9 dan pemberitahuan versi yang belum diuji

## Maksud

Panel selama ini hanya diuji dengan MySQL 8.0. Pemilik memutuskan: MySQL 9 diuji dan didukung
bersama 8.0; versi lain **tidak ditolak**, panel hanya memberi tahu bahwa versi itu belum diuji
dan pengguna yang memutuskan lanjut atau tidak.

## Hasil penjajakan (MySQL 9.7.4 LTS, build resmi)

527 uji dijalankan: 501 lulus, 17 dilewati, 9 gagal. Kesembilan kegagalan adalah harapan yang
tertulis di uji (versi 8.0, atau plugin `mysql_native_password` yang sudah dihapus), bukan
kegagalan panel. Yang harus dikerjakan ada di penanganan versi, bukan di alur replikasi.

## Keputusan

1. **Versi yang diuji** (satu daftar di kode, dipakai panel, agent, dan dokumen):
   `8.0` (diuji 8.0.46) dan `9.7` (diuji 9.7.4). Semua versi lain adalah "belum diuji".
2. **Seri** untuk aturan "master dan replika harus seseri" dan untuk CLONE: `8.0`, `8.4`, `9.7`
   masing-masing satu seri; setiap rilis lain (9.0 sampai 9.6, 26.x, dan seterusnya) adalah seri
   tersendiri per mayor.minor. Sebelumnya semua 9.x dianggap satu seri; itu salah untuk CLONE.
   Topologi campuran antarseri tetap ditolak seperti sekarang.
3. **Pemberitahuan versi belum diuji**, tanpa penolakan:
   - Saat server disambungkan: peringatan yang menyebut versi terdeteksi dan versi yang sudah
     diuji; penyambungan hanya lanjut bila pengguna mencentang pernyataan setuju. Persetujuan
     dicatat di catatan audit (siapa, kapan, server, versi).
   - Halaman server dan daftar server terus menandai "versi belum diuji".
   - Peringatan yang sama muncul lagi di halaman konfirmasi promote dan pembuatan replika yang
     melibatkan server itu; tidak ada centang tambahan di sana.
   - Bila versi server berubah menjadi versi belum diuji sesudah disambungkan (MySQL
     ditingkatkan), tanda muncul dan satu peringatan dibuat; pekerjaan tidak ditolak.
   - Versi di bawah batas bawah yang sudah ada (8.0.26) tetap ditolak seperti sekarang: itu bukan
     "belum diuji", melainkan tidak punya perintah yang dipakai panel.
4. **Pemasangan MySQL oleh panel** untuk seri 9 memasang rilis LTS 9.7, bukan saluran
   "innovation" (yang kini berisi 26.x). Nama saluran paket harus dibuktikan dari daftar isi
   repositori resmi; bila tidak bisa dibuktikan dari mesin uji, hal itu ditulis sebagai belum
   terbukti di README dan pemasangan seri 9 tetap memeriksa versi hasil pasang seperti sekarang.
5. **Uji**: uji yang mengunci "8." dibuat berlaku untuk kedua build; uji yang memakai
   `mysql_native_password` memakai plugin yang ada di kedua versi. Gerbang rilis menjalankan
   rangkaian uji server-nyata dua kali: sekali dengan 8.0.46, sekali dengan 9.7.4.
6. **Dokumen**: README dan Panduan memuat tabel versi yang diuji (MySQL dan Ubuntu), apa arti
   "belum diuji", dan batas yang diketahui untuk 9 (akun aplikasi `mysql_native_password` tidak
   bisa masuk di MySQL 9; campuran 8.0 dengan 9 ditolak; peningkatan data 8.0 ke 9 di tempat
   belum diuji).

## Bukan tujuan

Dukungan 8.4, 26.x, MariaDB, atau sistem operasi selain Ubuntu. Replikasi antarseri. Mengganti
`FLUSH PRIVILEGES` dan `binlog_format` yang baru berstatus usang (masih bekerja di 9.7).

## Pendekatan yang ditimbang

- Dipilih: satu daftar "versi diuji" + pemberitahuan dengan persetujuan tercatat. Sesuai
  keputusan pemilik; tidak menghalangi pengguna.
- Ditolak: menolak versi belum diuji (pemilik tidak menghendaki); memperingatkan tanpa
  persetujuan tercatat (mudah terlewat, dan tidak ada jejak siapa yang memutuskan).

## Teks

Nomor baru mulai P738. Bahasa Indonesia sederhana; nanti ikut pekerjaan dua bahasa.
