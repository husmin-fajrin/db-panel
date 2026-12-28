# Master lama yang kembali sebagai master: peringatan, tombol, dan karantina ulang bila terbukti aman

## Masalah

Sesudah promote, master lama dikarantina: baca-saja, kunci start, dan catatan agent bahwa server
lain sudah menjadi master. Semua itu tersimpan di mesin master lama. Bila mesin itu dipulihkan dari
snapshot (VM) yang diambil **sebelum** promote, semuanya ikut mundur: MySQL-nya bisa ditulis lagi
dan agent-nya mengira ia master. Panel masih mencatat server itu "dikarantina" dan tidak mengirim
karantina lagi. Hasilnya dua master yang bisa ditulis. Peringatan yang muncul sekarang memberi
saran yang tidak cocok untuk keadaan ini.

## Tujuan

Bila server yang menurut panel dikarantina melapor bahwa ia master atau bisa ditulis, operator
langsung diberi tahu dengan kalimat yang benar dan satu tombol untuk memasang karantina lagi.
Panel bertindak sendiri hanya bila terbukti bahwa root tidak pernah sengaja membuka server itu.

## Mengapa tidak selalu otomatis

Percobaan pertama mengirim ulang karantina secara otomatis pada setiap laporan seperti itu. Tinjauan
menunjukkan bahayanya: root punya jalan resmi untuk membuka kembali master lama (`set-role master`
lalu `unlock-master`), misalnya bila master baru bermasalah. Dari luar, keadaan itu sama dengan
snapshot yang dipulihkan. Karantina otomatis akan mengunci server yang sedang dipakai aplikasi tanpa
ada yang menekan apa pun. Percobaan itu dibatalkan.

## Keputusan

1. **Pemicu**: laporan kesehatan dari server yang perannya di panel "dikarantina" menunjukkan pin
   master, atau MySQL-nya terbaca tidak baca-saja penuh. Kunci start yang tidak terbaca atau tidak
   bisa dipasang **bukan** pemicu; laporan yang tidak terbaca bukan pemicu dan bukan bukti aman.
2. **Selalu**: satu peringatan (halaman dan notifikasi) yang menyebut dua kemungkinan sebabnya
   (dipulihkan dari salinan lama, atau dibuka dengan sengaja oleh root), bahwa tulisan yang masuk ke
   server itu tidak ada di master baru, dan tombol **Pasang karantina lagi** di halaman server.
   Tombol itu mengirim perintah karantina yang sudah ada dengan master baru yang sekarang; agent
   tetap memeriksa sendiri master baru itu. Tombol meminta konfirmasi seperti tindakan sejenis.
3. **Otomatis hanya dengan bukti**: agent melaporkan catatan "dibuka oleh root" yang terikat pada
   promote itu. Panel mengirim karantina sendiri hanya bila agent (versi yang mengenal catatan itu)
   melapor dengan jelas bahwa catatan itu **tidak ada** dan server itu juga tidak mengenal promote
   tersebut sama sekali (tanda keadaan sebelum promote). Bila catatan itu ada, bila agent versi
   lama, atau bila ada yang tidak terbaca: hanya peringatan dan tombol.
4. **Panel tidak melawan root**: selama catatan "dibuka oleh root" ada, panel tidak mengirim
   karantina sendiri, dan peringatannya mengatakan server itu dibuka dengan sengaja serta apa yang
   harus dipastikan (hanya satu server yang ditulis aplikasi).
5. **Catatan karantina tidak diturunkan**: pengiriman ulang yang ditolak tidak mengubah catatan
   panel bahwa karantina pernah terpasang.
6. **Peringatan selesai** bila laporan menunjukkan server itu baca-saja penuh lagi, atau perannya di
   panel berubah (bangun ulang, hapus, promote berikutnya). Tidak boleh ada keadaan di mana
   peringatan tidak bisa selesai.
7. **Pekerjaan lain**: selama promote, resync, bangun ulang, lepas, atau hapus berjalan atau
   menunggu persetujuan pada server itu, panel tidak mengirim sendiri; peringatan tetap muncul.
8. Kalimat lama yang menjadi tidak benar di keadaan ini (halaman server "panel mengunci MySQL ini",
   "agent belum terjangkau" sesudah penolakan) diperbaiki.
9. Tidak ada langkah baru pada alur yang jujur.

## Bukan tujuan

Mencegah pemulihan snapshot; menyelamatkan tulisan yang sempat masuk; server yang tidak pernah
dikarantina panel.

## Uji

Server dikarantina melapor pin master: peringatan dan tombol muncul; tombol memasang karantina lagi.
Agent baru tanpa catatan "dibuka oleh root" dan tidak mengenal promote itu: karantina dikirim
sendiri sekali, dengan jeda bila gagal. Catatan "dibuka oleh root" ada: tidak pernah dikirim sendiri.
Agent lama: tidak pernah dikirim sendiri. Kunci start tidak terbaca: tidak ada peringatan palsu.
Pengiriman ditolak: catatan karantina tidak berubah, halaman tidak mengatakan agent tidak
terjangkau. Bangun ulang menunggu persetujuan: peringatan tetap muncul. Peringatan selesai di tiap
keadaan pada butir 6. Ujung-ke-ujung dengan MySQL sungguhan pada kedua versi: promote, master lama
dikembalikan ke keadaan sebelum promote (berkas agent, kunci start, pengaturan MySQL), lalu kedua
jalur (otomatis dengan bukti; tombol) memasang karantina lagi; dan root membuka dengan
`set-role master` + `unlock-master`: panel tidak menyentuhnya.

## Catatan pelaksanaan

Keputusan 3 (otomatis dengan bukti) **tidak dijalankan**: saklarnya dimatikan. Tiga putaran tinjauan
masing-masing menemukan keadaan di mana bukti itu terpenuhi padahal server dipulihkan dengan
sengaja (master baru mati, atau panel baru melihatnya sesudah master baru hidup lagi), sehingga
panel akan mengunci server yang sedang dipakai. Panel tidak punya cara membedakan keduanya. Untuk
master lama yang kembali, panel hanya memberi peringatan dan tombol.

Yang tetap otomatis adalah karantina yang **belum pernah terkirim** (master lama mati saat promote
darurat): dikirim begitu server tersambung, kecuali agent mencatat pembukaan oleh root sesudah
master baru bisa ditulis. Pembandingnya adalah saat master baru pertama kali bisa ditulis, dicatat
sekali. "Ulangi" pada promote yang belum tuntas mengikuti aturan yang sama.
