# Promote: kunci backup di server kandidat

## Masalah

Sebelum mengunci master untuk promote terencana, panel hanya memeriksa apakah ada backup yang
memegang kunci (`LOCK INSTANCE FOR BACKUP`) di **master**. Bila kunci itu ada di **kandidat**
(alat backup berjalan di replika), promote gagal di `STOP REPLICA` (galat MySQL 3857) **setelah**
master dikunci dan diklaim. Master lalu tetap baca-saja sampai backup selesai dan "Ulangi dari
tahap ini" ditekan, atau root menjalankan `unlock-master`. Aplikasi berhenti menulis selama itu.
Tidak ada dua master dan tidak ada data hilang. Cacat ini sudah ada sejak 0.2.133.

## Tujuan

Promote ke kandidat yang sedang di-backup ditolak **sebelum master disentuh**, dengan pesan yang
menyebut sebabnya dan apa yang harus dilakukan.

## Bukan tujuan

Master tidak dibuka kembali sesudah klaim (itu merusak perlindungan dua master). Backup tidak
dihentikan oleh panel.

## Pendekatan

Dipilih: tiga lapis, dari yang paling awal.

1. **Panel, sebelum mengunci master.** Pekerjaan promote menanyakan agent kandidat apakah ada sesi
   yang memegang kunci backup. Bila ada, pekerjaan berhenti di awal dengan teks baru; master tidak
   dikunci. Bila jawabannya tidak terbaca, itu **bukan** "tidak ada": pekerjaan berhenti dengan
   teks yang mengatakan pemeriksaan gagal dan boleh diulang.
2. **Agent, di kandidat, sebelum klaim.** Jendela antara pemeriksaan panel dan klaim ditutup dengan
   pemeriksaan yang sama di agent kandidat sebelum relay log diterapkan dan sekali lagi tepat
   sebelum klaim. Gagal di sini terjadi sebelum klaim, sehingga jalan batal yang sudah ada membuka
   master kembali. Pemeriksaan kedua tidak boleh menghabiskan kunci sekali-pakai pada kunci yang
   sudah diklaim.
3. **Teks untuk sisa jendela.** Bila 3857 tetap muncul sesudah klaim, pesan panel menyebut backup
   di kandidat sebagai sebab dan jalan keluar yang nyata (tunggu backup selesai lalu "Ulangi dari
   tahap ini", atau `sudo dbpanel agent unlock-master` sesudah memastikan kandidat tidak menjadi
   master). Kalimat MySQL "Try running UNLOCK INSTANCE" tidak ditampilkan sebagai saran.

Promote darurat: pemeriksaan lapis 1 dan 2 berlaku juga (master tidak dikunci di jalur itu, tetapi
promote tetap akan gagal di `STOP REPLICA`); teksnya menyebut bahwa backup di kandidat harus
selesai atau dihentikan oleh pemiliknya.

Ditolak: hanya memperbaiki teks (aplikasi tetap berhenti); membuka master sesudah klaim (bahaya
dua master).

## Teks

Meniru penolakan yang sudah ada untuk master (P416c), menyebut nama server kandidat dan, bila
terbaca, pengguna dan host sesi pemegang kunci. Nomor teks baru mulai P728.

## Uji

Agent dengan MySQL sungguhan: kunci backup dipegang di kandidat → promote terencana ditolak sebelum
klaim, master terbuka kembali lewat jalan batal, kunci sekali-pakai tidak terpakai. Panel: kandidat
melapor ada pemegang kunci → pekerjaan berhenti sebelum `lockForPromote` dikirim; jawaban tidak
terbaca → berhenti dengan teks "pemeriksaan gagal". Ujung-ke-ujung: uji seperti
`TestE2EPromoteRefusedDuringBackupLock` tetapi kuncinya di kandidat; master tidak pernah
baca-saja. README dan Panduan: kalimat peringatan yang ada diganti dengan perilaku baru.

## Catatan pelaksanaan

- Server kandidat yang sama sekali tidak mencatat kunci ini (`performance_schema` mati, atau
  pencatatan kunci metadata mati): pemeriksaan dianggap **tidak bisa dilakukan**, bukan penolakan.
  Promote, terencana maupun darurat, berjalan terus dengan peringatan di log pekerjaan. Di server
  seperti itu cacat lama tetap bisa terjadi; README dan Panduan menyebutnya.
- Pembacaan yang **gagal** (galat, waktu habis): promote terencana berhenti sebelum master
  disentuh dan boleh diulang; promote darurat hanya memperingatkan dan berjalan terus, karena
  menghentikannya bisa berarti tidak ada server yang bisa ditulis.
- Agent versi lama yang belum mengenal pemeriksaan ini: promote berjalan seperti sebelumnya dengan
  peringatan di log pekerjaan.
