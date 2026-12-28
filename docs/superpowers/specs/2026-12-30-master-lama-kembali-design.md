# Master lama yang kembali sebagai master: karantina dikirim ulang

## Masalah

Sesudah promote, master lama dikarantina: baca-saja, kunci start, dan catatan agent bahwa server
lain sudah menjadi master. Semua itu tersimpan di mesin master lama. Bila mesin itu dipulihkan dari
snapshot (VM) yang diambil **sebelum** promote, semuanya ikut mundur: MySQL-nya bisa ditulis lagi
dan agent-nya mengira ia master. Panel masih mencatat server itu "dikarantina" dan tidak mengirim
karantina lagi. Hasilnya dua master yang bisa ditulis. Peringatan yang muncul sekarang memberi
saran yang tidak cocok untuk keadaan ini.

## Tujuan

Bila server yang menurut panel dikarantina melapor bahwa ia master atau bisa ditulis, panel
mengirim ulang karantina yang sama dengan segera dan otomatis, tanpa menunggu operator, dan
memberi tahu operator apa yang terjadi dan apa yang harus diperiksa.

## Keputusan

1. Pemicu: laporan kesehatan dari server yang perannya di panel "dikarantina" menunjukkan pin
   master, atau MySQL-nya tidak baca-saja penuh, atau kunci start tidak ada. Laporan yang tidak
   terbaca bukan pemicu dan bukan bukti aman: keadaannya ditampilkan "belum diketahui".
2. Tindakan: panel mengirim perintah karantina yang sudah ada, dengan master baru yang sekarang.
   Agent tetap memeriksa sendiri master baru itu seperti biasa; panel tidak melewati pemeriksaan
   agent. Dikirim ulang dengan jeda bila gagal, tanpa membanjiri.
3. Operator: satu peringatan (halaman dan notifikasi) yang mengatakan server itu kembali sebagai
   master (kemungkinan dipulihkan dari salinan lama), bahwa karantina sudah dipasang lagi atau
   belum berhasil, dan bahwa **tulisan yang sempat masuk ke server itu selama terbuka tidak ada di
   master baru**: periksa aplikasi mana yang tersambung ke sana. Bila karantina belum berhasil,
   peringatan menyebut langkah darurat yang ada (putuskan aplikasi dari server itu; perintah root
   yang sudah ada).
4. Tidak ada langkah baru pada alur yang jujur; tidak ada permintaan sandi.
5. Agent lama tetap didukung: perintah dan laporan yang dipakai sudah ada.

## Bukan tujuan

Mencegah pemulihan snapshot; menyelamatkan tulisan yang sempat masuk (jalan yang ada: unduhan
penyelamatan pada bangun ulang); server yang tidak pernah dikarantina panel.

## Pendekatan yang ditimbang

Dipilih: otomatis. Ditolak: peringatan dengan tombol — selama belum ditekan, dua master tetap
terbuka, dan tindakan ini hanya memasang lagi kunci yang sudah dipilih operator saat promote.

## Uji

Server dikarantina melapor pin master → karantina dikirim sekali, peringatan dibuat; gagal →
diulang dengan jeda, peringatan menyebut belum berhasil; laporan tidak terbaca → tidak dikirim,
tidak disebut aman; server yang bukan dikarantina tidak pernah dikirimi; ujung-ke-ujung dengan
MySQL sungguhan: promote, lalu master lama dikembalikan ke keadaan sebelum promote (berkas agent
dan pengaturan MySQL), panel memasang karantina lagi dan server itu kembali baca-saja.
