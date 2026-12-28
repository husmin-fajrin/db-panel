# Sesi diperbarui saat sandi terbukti; token konfirmasi terikat pada sesi

## Masalah

Dua celah ditemukan saat memetakan permintaan kata sandi:

1. Saat pengguna membuktikan sandi panel lagi (konfirmasi tindakan), token sesi tidak diganti, dan
   saat masuk, sesi lama peramban itu tidak diakhiri. Cookie sesi yang dicuri tetap berlaku dan
   ikut menikmati jendela "baru saja membuktikan sandi" yang dibuka admin.
2. Token konfirmasi per tindakan terikat pada nama pengguna, bukan pada sesi. Token yang
   diterbitkan untuk satu sesi bisa dipakai dari sesi lain milik pengguna yang sama.

## Tujuan

- Setiap kali sandi panel terbukti (masuk atau konfirmasi), sesi itu mendapat token baru dan token
  lamanya langsung tidak berlaku. Saat masuk, sesi sebelumnya dari peramban itu diakhiri.
- Token konfirmasi hanya berlaku di sesi yang menerbitkannya.
- Tidak ada perubahan yang terlihat operator: tidak ada permintaan baru, tab lain di peramban yang
  sama tetap bekerja, aliran pembaruan halaman tersambung lagi sendiri.

## Bukan tujuan

Mengubah tindakan mana yang meminta sandi, lama sesi, atau menambah faktor kedua. Itu keputusan
terpisah.

## Pendekatan

Dipilih: rotasi token sesi di tempat (baris sesi yang sama mendapat token baru; jendela "baru saja
membuktikan sandi" dan data sesi lain ikut pindah), dan kolom baru pada token konfirmasi yang
menyimpan sidik sesi penerbit, diperiksa saat token dipakai. Ditolak: mengakhiri semua sesi
pengguna pada setiap konfirmasi (memutus tab dan perangkat lain tanpa perlu).

Token konfirmasi yang terbit sebelum pembaruan (tanpa sidik sesi) ditolak; pengguna cukup
mengulang konfirmasi.

## Uji

Token sesi lama ditolak sesudah konfirmasi sandi dan sesudah masuk lagi; dua tab dengan cookie
yang sama tetap bekerja sesudah rotasi; aliran pembaruan tersambung lagi; token konfirmasi dari
sesi A ditolak di sesi B milik pengguna yang sama; token tanpa sidik sesi ditolak; permintaan yang
sedang berjalan saat rotasi tidak membuat pengguna keluar.
