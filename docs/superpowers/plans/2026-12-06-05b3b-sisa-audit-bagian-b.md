# Rencana Implementasi 5b-3b: Sisa Audit 5b-2, Bagian B

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Menutup sisa baris risiko audit 5b-2 yang tidak dikerjakan bagian
A (R-186, R-189, R-192 sampai R-197 sisanya, R-199 sampai R-201, R-204,
R-205), ditambah sisa kecil dari tinjauan bagian A, sehingga bagian A dan B
bisa diaudit sekali dan di-merge bersama: agent tidak bisa dibanjiri
perintah, putaran monitor tidak bisa ditahan dengan konfigurasi ulang,
folder sistem tidak diterima sebagai folder cadangan, baris Prasyarat tidak
menilai laporan basi, header dan batas HTTP panel lengkap, teks dari agent
tidak membawa perintah yang tidak dikenal panel, dan test yang menyalakan
MySQL tidak lagi gagal karena port atau sisa direktori.

**Architecture:** Agent membatasi perintah panel yang berjalan sekaligus di
loop baca sesi (64 slot global, jawaban "sibuk" dengan kode yang sudah ada),
monitor memegang satu tenggat putaran yang hanya bisa maju, dan satu fungsi
membangun lingkungan bersih untuk setiap klien MySQL yang dijalankan agent.
Panel menilai baris Prasyarat dari fungsi "laporan segar" bagian A
(`monitor.Live`), menyusun sendiri pernyataan GRANT dari daftar hak tetap,
dan mengenali laporan cadangan dari konfigurasi folder lama lewat penanda
generasi (field opsional baru di kedua arah). Header, batas sambungan dan
pembatas laju dipasang di router dan listener panel; semuanya diperiksa
test, dan halaman diperiksa di Chromium dengan CSP baru.

**Tech Stack:** Go 1.26, `CGO_ENABLED=0`, tanpa dependensi baru; SQLite
(modernc); html/template + Tailwind v4/daisyUI v5 (`bash
scripts/tailwind.sh`); Alpine build CSP; harness
`internal/agent/drivers/mysql/testmysql` (hanya MySQL 8.0.46); e2e
`internal/panel/e2e_*_test.go`; harness browser Chromium di balik tag
`e2e_browser` (`internal/panel/e2e_browser_test.go`).

**Spec:** `docs/superpowers/specs/2026-11-27-rencana-5b-3-sisa-audit-5b2-design.md`
(disetujui pemilik 2026-11-27). Rencana ini melaksanakan **bagian B** menurut
bagian 6 spek: 5.6 (dengan perbaikan port dan test pemindaian dari 5.10,
port lebih dulu), sisa 5.7 (R-197, R-199), 5.8, sisa 5.9, 5.10, lalu penutup
di 5.13. Yang mengikat: bagian 2, 5.6 sampai 5.10, 5.11 (teks), 5.12
(langkah pembaruan nomor 5 milik bagian B), 5.13 dan bagian 8. Rencana
bagian A (`docs/superpowers/plans/2026-11-27-05b3a-sisa-audit-bagian-a.md`)
dan ledger-nya (`docs/superpowers/ledgers/2026-11-27-05b3a-ledger.md`,
keputusan R6 sampai R56) berlaku; tidak ada task di sini yang menyalahinya.
Kode diperiksa pada cabang `claude/install-superpowers-plugin-ev2k9i`
`0fa2d3d` (`main` = 0.2.0, `8caee75`); nomor baris berasal dari pembacaan
itu, dan pelaksana memeriksa ulang letaknya sebelum mengubah.

## Global Constraints

- Go 1.26, `CGO_ENABLED=0`, tanpa dependensi baru.
- Bahasa: teks untuk operator (UI, keluaran CLI, pesan galat yang tampil ke
  operator, README, Panduan) berbahasa Indonesia; kode, komentar, nama test
  dan pesan commit berbahasa Inggris; log agent dan panel (slog) berbahasa
  Inggris.
- Nama model, id agent, tautan sesi dan path ruang kerja tidak pernah
  ditulis ke kode, komentar, dokumen atau pesan commit.
- **Model kepercayaan, dua baris** (sama dengan bagian A). Panel dan sesi
  admin bisa dibobol atau dicuri: agent root di tiap server adalah penjaga
  terakhir datanya, dan **teks dari agent tidak dipercaya panel** (dibatasi
  dengan `agentText`/`agentErrText`/`maxAgentWords`, diberi label,
  di-escape; panel tidak memilih cabang dari isinya, kecuali kalimat "tidak
  dikunci untuk promosi" yang sudah dibaca `promoteUndo`). Root di server
  basis data, dan admin yang mengetik kata sandi panelnya, dipercaya.
- **Anti-tujuan spek bagian 2** berlaku utuh (master baca-saja tanpa jalan
  keluar yang disebut; gerbang atau kata sandi yang menahan promote setengah
  jalan; kata sandi yang bisa diblokir dari luar; langkah baru di jalur
  gangguan; pasangan 0.2.0 yang berhenti bekerja). Promote darurat tidak
  pernah ditolak baris Prasyarat; sesudah `PastPoint` "Ulangi" tidak diberi
  gerbang atau kata sandi.
- **Kompatibilitas 5.12, dua arah.** Field baru semuanya opsional
  (`omitempty`); agent 0.2.0 tetap bekerja dengan panel baru dan panel 0.2.0
  dengan agent baru. `proto.HealthSnapshot` tetap bisa dibandingkan dengan
  `==` (tidak ada slice atau map langsung di struct itu). Jawaban baru agent
  memakai kode yang sudah ada di `internal/proto/messages.go:15-23`.
- **Teks.** Setiap teks operator baru diberi id: id spek 5.11 (T…, A…, B…)
  dipakai persis, huruf demi huruf, disalin dari spek; teks rencana ini
  diberi id **P33** dan seterusnya dengan tanda "tidak ada di spek" (P5,
  P12, P30, P31 tidak dipakai; P32 adalah id terakhir bagian A). Pelaksana
  yang menambah teks lain memberinya id berikutnya dan menandainya. Setiap
  teks benar di setiap keadaan tempat ia bisa tampil dan hanya menyebut
  jalan keluar yang ada di keadaan itu. Semua teks baru tercantum di "Teks
  baru untuk dibaca pemilik" (Task 26 melengkapinya dari kode).
- **Nilai tetap dari spek** (dipakai persis):
  - agent: **64** slot perintah global; jawaban penuh langsung A2;
  - folder sistem yang ditolak: `/var` dan `/run` sendiri; pohon `/etc`,
    `/usr` (kecuali pohon `/usr/local`), `/bin`, `/sbin`, `/lib`, `/lib32`,
    `/lib64`, `/libx32`, `/boot`, `/var/lib/dpkg`, `/var/lib/rpm`; diterima
    `/usr/local` dan `/var/lib/mysql`;
  - panel: `WriteTimeout` **2 menit** (SSE dikecualikan); sambungan paling
    banyak **64** per alamat dan **512** seluruhnya; `/events` memeriksa sesi
    tiap ping **20 detik** tanpa memperpanjangnya;
  - pembatas per alamat **30 per menit** untuk `/agent/pair`,
    `/agent/install`, `/agent/bin/*`; pembacaan inventaris otomatis untuk
    akun kosong paling banyak **sekali per server per 10 menit**, diaudit;
    peringatan sejenis untuk server yang sama yang dibuka lagi dalam **10
    menit** membuka ulang baris yang sama.
- **Eksplorasi kode (aturan proyek):** jalankan `graphify query
  "<pertanyaan>"` sebelum grep, pencarian atau membaca berkas sumber
  pertama; baca berkas mentah hanya untuk baris yang sudah ditemukan graf
  atau bacaan sebelumnya; `graphify path "<A>" "<B>"` untuk hubungan,
  `graphify explain "<konsep>"` untuk konsep. Sesudah mengubah kode:
  `graphify update .`. Aturan ini juga ditulis di setiap prompt subagent
  yang menjelajah kode.
- **Pelaksana mengerjakan satu task pada satu waktu dalam konteks baru**,
  hanya melihat task-nya dan bagian ini; karena itu setiap task membawa
  nilai, teks dan antarmukanya sendiri. Rujukan ke task lain memakai blok
  Interfaces task itu.
- **Langkah test milik task** dijalankan pelaksana di latar depan dan
  selesai dalam sekitar 10 menit, dengan pola `-run` yang terarah (contoh di
  tiap task). **Pelaksana tidak menjalankan gerbang panjang.** Task yang test
  terarahnya tidak menutup risikonya menyebut jalan terarah tambahan yang ia
  perlukan (misalnya tes browser singkat), dan menjalankannya sendiri.
- **Gerbang panjang hanya di titik periksa, dijalankan pengendali**, satu per
  satu, di antara task:
  - sesudah Task 2: gerbang agent saja, untuk mengukur pemecahan paket;
  - sesudah Task 6, 13, 19, 25b, sesudah task terakhir rancangan tambahan,
    dan sesudah Task 27: gerbang agent
    `go test ./internal/agent/... ./internal/proto/... -race -short -timeout 120m`
    (sekitar 90 menit sebelum Task 2; paket driver sekitar 82 menit di
    antaranya), gerbang panel `go test ./internal/panel/... -race -timeout 60m`
    (sekitar 30 menit, termasuk semua e2e dengan mysqld sungguhan), dan tes
    browser `go test -tags e2e_browser -run 'TestE2EBrowser' -timeout 20m ./internal/panel/`
    (sekitar 1 menit sebelum Task 27 memperluasnya);
  - di dua titik terakhir (sesudah task terakhir rancangan tambahan dan
    sesudah Task 27) juga `make test` (go vet, `go test -timeout 120m ./...`,
    `bash scripts/install_test.sh`; sekitar 85 menit) dan `make test-e2e`
    (sekitar 25 menit).
  Gerbang yang merah di titik periksa dikembalikan ke task yang
  menyebabkannya sebelum task berikutnya dikirim.
- **Satu proses test yang menyalakan mysqld pada satu waktu.** Tidak pernah
  `pkill`/`killall` mysqld. Hanya MySQL 8.0.46. Yang tidak bisa dijalankan
  di mesin pelaksana (`systemctl`, host kedua, MySQL lain) disebut satu per
  satu di laporan task sebagai "tidak dijalankan".
- **Fakta waktu gerbang:** `TestE2ERelockAlert` pernah merah sekali karena
  waktu (Task 19 menutup sebabnya); rig `testmysql` mendapat
  `clearDeadLock` (`testmysql/host.go:174`, commit `509a7ca`);
  `TestRestartReadOnlyMeasured` menambah sekitar 150 detik pada gerbang
  pendek (Task 2 memangkasnya). Test yang merah sekali karena waktu
  dijalankan ulang sekali dan dicatat di laporan task; merah dua kali
  berarti task sendiri (keputusan R14/R28).
- **Langkah "ukur dulu".** Task yang memiliki butir "diukur/diperiksa di
  task" spek dimulai dengan pengukuran itu. **Aturan berhenti:** bila hasil
  ukur menyalahi rancangan spek atau keputusan K rencana ini, pelaksana
  berhenti, tidak mengubah kode produk, dan melaporkan hasilnya kepada
  pengendali, yang membawanya ke pemilik.
- **Perintah di README dan Panduan** dijalankan dulu oleh penulisnya pada
  mysqld coba di direktori sementara; teks yang dikutip disalin dari kode.
- Commit kecil per langkah; tidak ada amend dan tidak ada force-push;
  trailer commit diberikan pengendali. Rencana ini sendiri tidak di-commit
  oleh penulisnya.

## Review Focus

1. **Folder cadangan tersimpan sebelum pembaruan yang kini ditolak, dan
   batas jalurnya** (`/usr/localx`, `/usr/local/../etc`, `/etc/`,
   `/var/lib/dpkg-old`, `/var/lib/mysql`, `/run`, `/run/backup`, symlink ke
   `/etc`). Yang diharapkan: hanya pohon yang disebut spek ditolak, batasnya
   per komponen jalur (bukan awalan string), jalur dibersihkan sebelum
   dinilai, folder tersimpan yang kini ditolak menjadi baris merah T22b dan
   bukan galat diam. Test: Task 4 (`TestValidBackupFolderSystemTrees`),
   Task 5 (`TestValidBackupFolderPanelMatchesAgent`,
   `TestStoredSystemFolderIsRedT22b`).
2. **Pasangan 0.2.0 dengan field baru** (penanda generasi cadangan tidak
   ada; jawaban "sibuk" dari agent baru dibaca panel 0.2.0; panel 0.2.0
   tidak mengirim penanda). Yang diharapkan: perilaku hari ini, tidak ada
   laporan yang dianggap "tidak diketahui" selamanya. Test: Task 3
   (`TestBusyAnswerIsDefiniteRefusalForOldPanel`), Task 17
   (`TestBackupGenAbsentKeepsTodayBehaviour`,
   `TestAgentEchoesEmptyGenFromOldPanel`).
3. **Sambungan putus selagi 64 perintah berjalan.** Yang diharapkan: slot
   kembali saat handler selesai, juga sesudah sesi berakhir; sesi baru tidak
   melihat agent "sibuk" selamanya karena handler yang ditinggal. Test:
   Task 3 (`TestRequestSlotsFreedAfterReconnect`).
4. **Jam host panel melompat** selagi jendela 10 menit berjalan (pembacaan
   inventaris otomatis, peringatan dibuka lagi, batas baris log). Yang
   diharapkan: lompatan mundur tidak membuat jendela abadi, lompatan maju
   tidak membuka banjir. Test: Task 11 (`TestAutoInventoryClockSetBack`),
   Task 12 (`TestAlertReopenWindowClockSetBack`).
5. **Unduhan panjang di bawah `WriteTimeout`** (salvage dump besar,
   `/agent/bin/{arch}` di jalur lambat, SSE). Yang diharapkan: unduhan yang
   masih mengalir tidak diputus 2 menit, halaman biasa tetap dibatasi. Test:
   Task 9 (`TestSalvageDownloadOutlivesWriteTimeout`,
   `TestAgentBinaryOutlivesWriteTimeout`, `TestEventsNotCutByWriteTimeout`).

---

## Keputusan penulis rencana

Spek bagian 6 menyerahkan bentuk (nama, kunci JSON, kolom, migrasi) kepada
rencana. Keputusan bagian A berakhir di K34; yang berikut diputuskan di sini,
masing-masing dengan satu baris alasan.

- **K35. Port dan direktori test lebih dulu (Task 1), lalu pemecahan paket
  driver (Task 2) sebelum 5.6.** Spek bagian 6 menaruh port lebih dulu
  supaya gerbang stabil; pemecahan ikut ke depan karena memendekkan setiap
  gerbang agent sesudahnya.
- **K36. Paket test driver dipecah dengan memindahkan berkas test yang
  hanya memakai API ekspor `mysql` dan `testmysql` ke paket baru
  `internal/agent/drivers/mysql/realtest` (paket `realtest_test`).** `go
  test` menjalankan paket sejajar, jadi gerbang memendek tanpa membuang
  test; berkas yang memakai `export_test.go` tetap di tempatnya.
- **K37. Jawaban "sibuk" memakai `proto.CodeInternal` dengan teks A2.**
  Panel membaca setiap kode selain `timeout`/`offline` sebagai penolakan
  pasti (`orchestrator/promote.go:755-761`, `quarantine_retry.go:146-151`),
  jadi perintah yang ditolak sibuk tidak pernah dianggap "mungkin
  terkirim", juga oleh panel 0.2.0.
- **K38. Slot diambil di loop baca `serve` (`internal/agent/session.go`)
  sebelum `a.reg.NoteRead`, dari semaphore milik `Agent`
  (`internal/agent/runtime.go:32-40`).** Perintah yang ditolak sibuk tidak
  dicatat sebagai `mysql.promote` yang terbaca, karena ia tidak pernah
  berjalan; semaphore milik `Agent`, bukan sesi, supaya handler sesi lama
  tetap memegang slotnya sampai selesai.
- **K39. Putaran monitor memegang satu tenggat absolut; konfigurasi ulang
  hanya boleh memajukannya** (`pause`, `internal/agent/monitor/monitor.go:499-509`).
  Ini satu-satunya bentuk yang membuat "konfigurasi tiap 9 detik" tidak
  menahan putaran.
- **K40. Folder sistem ditolak agent dengan alasan yang sudah ada
  `BackupReasonInvalid`; panel memutuskan T22b dari aturannya sendiri atas
  `srv.BackupDir` tersimpan.** Panel tidak bergantung pada versi agent
  (agent 0.2.0 tetap memindai folder itu, panel tetap merah).
- **K41. Penanda generasi cadangan adalah bilangan per server di kolom baru
  `servers.backup_gen` (migrasi `0017_backup_gen.sql`), naik di setiap
  simpan folder; dikirim sebagai `MonitorConfigureParams.BackupGen` dan
  digemakan agent sebagai `BackupState.Gen`.** Bilangan bertahan melewati
  restart panel dan membedakan dua simpan dalam detik yang sama; string
  kosong (0.2.0 di salah satu sisi) berarti perilaku hari ini.
- **K42. Folder diubah selagi agent master tidak tersambung menanyakan
  centang T8** (bukan G10a tanpa centang). Laporan terakhir master membawa
  generasi lama atau tidak ada; T8 berkata persis itu, dan sisa bawaan
  ledger ("folder diubah saat agent master offline tidak meminta centang")
  tertutup.
- **K43. Baris Prasyarat yang menilai laporan memakai `monitor.Live`
  (`internal/panel/monitor/monitor.go:91-97`) dengan `StaleAfter` dari
  pengaturan.** Laporan tidak langsung: baris jam, disk dan
  performance_schema kuning dengan P33 (T23 diawali label dan nama server,
  karena baris itu bisa menyebut dua server); baris pin master merah T23b.
- **K44. `Sessions` mendapat `Alive(token string) bool` yang tidak
  memperpanjang sesi; `Broker` memanggilnya di setiap ping 20 detik.** `Get`
  yang ada memperpanjang (`internal/panel/auth/session.go:79`), jadi SSE yang
  terbuka akan menjaga sesi hidup selamanya.
- **K45. `WriteTimeout` 2 menit dipasang di `http.Server` UI; handler
  unduhan panjang (SSE, salvage, `/agent/bin/{arch}`, `/agent/install`)
  membuang tenggat tulisnya sendiri dengan `http.ResponseController`.** SSE
  sudah melakukannya (`sse.go:64-101`); dua unduhan lain diukur dulu (Task
  9 langkah 1).
- **K46. Batas sambungan dipasang sebagai pembungkus `net.Listener` UI,
  sebelum TLS: 64 per alamat (IPv6 per /64, seperti bagian A), 512
  seluruhnya; sambungan di atas batas langsung ditutup.** Ia murah dan tidak
  membaca apa pun dari sambungan yang ditolak.
- **K47. Batas laju `/agent/pair`, `/agent/install`, `/agent/bin/*` memakai
  `auth.NewRateLimiter(30, time.Minute, now)` dengan `SetMaxKeys`, dan
  jawaban 429 berteks P39.** Pembatas yang ada sudah teruji untuk jam
  mundur.
- **K48. Peringatan sejenis yang dibuka lagi dalam 10 menit membuka ulang
  baris yang sama lewat metode store baru `ReopenAlert`; notifikasi
  Telegram dijadwalkan lagi seperti peringatan baru.** Baris baru per kedip
  adalah pertumbuhan yang diminta spek dibatasi; operator tetap diberi tahu.
- **K49. Baris log pekerjaan dibatasi 300 per menit per pekerjaan; kelebihan
  dihitung dan satu baris P36 ditulis saat menit itu berakhir. Kejadian
  status sambungan dibatasi 20 per server per 10 menit dengan satu baris
  P37.** Sambungan sendiri tidak pernah ditolak atau ditunda (spek R-194).
- **K50. Batas ukuran laporan agent `maxHealthBytes = 512 << 10`; laporan
  yang lebih besar dikirim tanpa `GTIDExecuted`, dan bila masih lebih besar
  tidak dikirim dan dicatat di log agent.** Panel tidak memakai
  `GTIDExecuted` dari laporan kesehatan (hanya dari jawaban perintah); batas
  dipasang hanya bila Task 13 langkah 1 mengukur bahwa laporan di atas
  `readLimit` 1 MiB panel (`hub/conn_ws.go:15`) membuat server tampak
  offline.
- **K51. Lingkungan bersih dibangun satu fungsi
  `probe.CleanEnv(base []string, set ...string) []string` di
  `internal/agent/probe`; `probe.System` mendapat `OutputClean`.** Satu
  tempat untuk `ExecEnvAs`, dump CLI, `mysqld --validate-config` dan
  `mysqld --verbose --help`; start layanan tetap memakai lingkungan
  pemanggil (spek R-201).
- **K52. Panel menyusun sendiri pernyataan hak yang kurang dari daftar
  tetap `missingGrantPrivileges` yang diuji sama dengan
  `mysql.RequiredReplicaGrants()` ditambah hak admin.** Panel tidak pernah
  menampilkan teks GRANT dari agent (spek R-192).
- **K53. Kartu "Ganti master" membuang kalimat mode bila Task 16 langkah 1
  menemukan ia tidak diperbarui fragmen status.** Membuang lebih kecil dan
  tidak pernah salah; fragmen baru menambah jalur yang perlu diuji di dua
  tab.
- **K54. `job_failed` sebuah promote yang gagal sebelum kirim ditutup saat
  `promoteSupersededBy` (`orchestrator/promote.go:1115`) menyebut promote
  topologi yang sama yang berhasil.** Aturan "digantikan" yang sudah ada
  adalah satu-satunya sumber kebenaran untuk itu.
- **K55. Sisa tinjauan bagian A dikelompokkan menurut kode yang disentuh**
  (Task 20a membaca dan membuka kunci di agent, 20b memasang kunci, 21
  promote agent, 22 restart baca-saja dan `set-role`, 23 promote panel, 24
  bangun ulang, 25 web, 25b putaran teks), sesudah task spek 5.10; sisa yang
  menyentuh berkas task spek dilipat ke task itu. Task 20 dipecah dua supaya
  peninjau bisa menilai jalur membuka dan jalur mengunci sendiri-sendiri.
- **K56. Butir rancangan tambahan tidak direncanakan di sini.** Empat butir
  (penjaga yang tidak melihat promote yang sedang berjalan, R45 butir 1;
  jalan keluar bernama untuk kandidat yang ditahan, R56, termasuk teks T13;
  penjaga atau peringatan "Ulangi" sesudah jalan keluar root dan kelemahan
  T14t; berakhirnya persetujuan bangun ulang saat panel restart atau agent
  jatuh, Task 22 M-4) masuk lewat
  `docs/superpowers/specs/2026-12-06-rencana-5b-3b-tambahan-rancangan-design.md`.
- **K57. Teks yang kurang tepat ditulis ulang di rencana ini (Task 25b),
  tidak dibawa ke pemilik.** Aturan proyek sudah memutuskan isinya (benar di
  setiap keadaan, hanya menyebut jalan keluar yang ada); pemilik membaca
  hasilnya di daftar teks.
- **K58. Hapus server ditolak selagi promote topologinya terkirim atau
  `PastPoint` dan belum tuntas (Task 23, bila pemeriksaan membenarkannya).**
  Promote setengah jalan yang tidak bisa dituntaskan adalah hasil yang tidak
  boleh terjadi; menolak hapus lebih kecil daripada mengubah aturan
  "digantikan".
- **K59. "Ulangi"/"Setujui" bangun ulang meminta centang cadangan hanya
  sebelum langkah pertama yang membuang data di master lama (Task 24).**
  Sesudahnya pertanyaan itu menyesatkan; sebelumnya ia sama dengan saat
  memulai.
- **K60. Gerbang panjang hanya di titik periksa** (sesudah Task 2, 6, 13,
  19, 25b, task terakhir rancangan tambahan, 27). Pelaksana menjalankan test
  terarah saja; gerbang 90 menit per task tidak menambah bukti sebanding.

---

## Struktur berkas

| Task | Isi | Spek | Berkas utama |
|---|---|---|---|
| 1 | Port dan direktori test MySQL; rig | 5.10 (R-204) | `testmysql/instance.go`, `testmysql/host.go`, `monitor/backup_test.go`, `panel/e2e_gate_test.go` |
| 2 | Paket test driver dipecah | 5.10 | `drivers/mysql/*_test.go` → `drivers/mysql/realtest/` |
| 3 | 64 slot perintah agent | 5.6 R-186 | `agent/session.go`, `agent/runtime.go`, `agent/monitor/monitor.go` |
| 4 | Tenggat putaran; folder sistem di agent; test pemindaian | 5.6 R-200, 5.10 | `agent/monitor/monitor.go`, `backup.go`, `changes.go` |
| 5 | Folder sistem di panel (T22, T22b) | 5.6 R-200 | `panel/web/backup_folder.go`, `orchestrator/gate.go` |
| 6 | Lingkungan bersih dan `runLifted` | 5.6 R-201 | `agent/probe`, `drivers/mysql/realhost.go`, `cli_rootsql.go`, `startlock.go`, `restart_readonly.go` |
| 7 | Baris Prasyarat dari laporan segar; urutan Buat replika | 5.7 R-197, R-199 | `orchestrator/gate.go`, `create_replica.go` |
| 8 | Header: CSP, Clear-Site-Data, versi | 5.8 R-189 | `panel/web/router.go`, `layout.html` |
| 9 | Batas server HTTP dan sesi SSE | 5.8 R-189, R-193 | `panel/servers.go`, `panel/web/sse.go`, `auth/session.go` |
| 10 | Spanduk berkas kata sandi awal (T25) | 5.8 | `panel/panel.go`, `web/router.go`, `layout.html` |
| 11 | Batas laju agent HTTP; inventaris otomatis | 5.8 R-194, 5.10 | `panel/servers.go`, `orchestrator/promote.go` |
| 12 | Pertumbuhan: peringatan, log pekerjaan, kejadian sambungan | 5.8 R-194 | `store/alerts.go`, `orchestrator/runner.go`, `monitor/state.go` |
| 13 | Ukuran laporan agent | 5.8 R-194 (SEC-278) | `agent/monitor/monitor.go` |
| 14 | Hak yang kurang dan pin tidak dikenal (T28) | 5.9 R-192 | `panel/web/handlers_servers.go`, `server_detail.html`, `orchestrator/prepare_master.go`, `tls.go`, `monitor/alerts.go` |
| 15 | Nama database tidak biasa di teks agent (A3) | 5.9 R-192 | `drivers/mysql/rebuild_load.go` |
| 16 | T29, kartu Ganti master, tab lama | 5.9 R-196 | `promote.html`, `master_detail.html` |
| 17 | Penanda generasi folder cadangan | 5.10 | `proto/health.go`, `agent/monitor`, `store`, `panel/monitor`, `gate.go` |
| 18 | Sisa 5.10 sisi orchestrator dan web | 5.10 R-205 | `gate.go`, `handlers_jobs.go`, `handlers_controls.go`, `guide_readme_test.go` |
| 19 | Sisa 5.10 sisi monitor panel | 5.10 R-205 | `panel/monitor/*.go` |
| 20a | Sisa: membaca dan membuka kunci di agent | tinjauan A | `drivers/mysql/lift.go`, `promote.go`, `agent/cli.go`, `configure.go` |
| 20b | Sisa: memasang kunci promote di agent | tinjauan A | `drivers/mysql/promote_lock.go` |
| 21 | Sisa: promote dan penjaga di agent | tinjauan A | `drivers/mysql/promote.go`, `promote_lock.go`, `flags.go` |
| 22 | Sisa: restart baca-saja dan `set-role` | tinjauan A | `restart_readonly.go`, `startlock_guard.go`, `cli.go` |
| 23 | Sisa: promote di panel; hapus server selagi promote belum tuntas | tinjauan A | `orchestrator/promote*.go`, `runner.go`, `controls.go` |
| 24 | Sisa: bangun ulang, persetujuan, centang cadangan | tinjauan A | `orchestrator/create_replica.go`, `approval.go`, `runner.go`, `drivers/mysql/snapshot.go` |
| 25 | Sisa: halaman web | tinjauan A | `_confirm.html`, `audit_summary.go`, `handlers_auth.go`, `handlers_confirm.go`, `handlers_servers.go` |
| 25b | Putaran teks | tinjauan A, aturan teks | `promote_sent.go`, `monitor/alerts.go`, `_status.html`, `master_detail.html`, teks agent |
| — | Task dari rancangan tambahan (D1…) | tambahan | — |
| 26 | README dan Panduan, sekali; daftar teks | 5.9, 5.10, 5.12, 5.13 | `README.md`, `web/templates/panduan.html` |
| 27 | Ujung ke ujung dan Chromium (CSP) | 5.8, 5.13 | `internal/panel/e2e_*_test.go`, `scripts/` |

---

### Task 1: Port dan direktori test MySQL; rig

Menutup R-204 (sebagian). Spek 5.10 "Port pembantu test MySQL", "Direktori
test"; tinjauan Task 25 bagian A (empat Minor rig).

**Files:**
- Modify: `internal/agent/drivers/mysql/testmysql/instance.go:74-170` (`Start`), `:255-277` (`makeDir`), `:279-286` (`freePort`); `testmysql/host.go:174` (`clearDeadLock`)
- Modify: `internal/agent/monitor/backup_test.go:62`, `internal/panel/e2e_gate_test.go:301` (awalan direktori)
- Test: `testmysql/instance_test.go`, `testmysql/host_test.go`

**Interfaces:**
- Produces:
  ```go
  // testDirPrefix names every directory a test makes; it does not start
  // with "dbpanel" (spec 5.10), so a host's real dbpanel directories are
  // never matched by the cleanup below.
  const testDirPrefix = "mysqltest-"

  // sweepOldTestDirs removes testDirPrefix directories under base older
  // than maxAge (one day); it runs once per process before the first Start.
  func sweepOldTestDirs(base string, maxAge time.Duration, now time.Time) error

  // reservePort picks a port outside the kernel's ephemeral range
  // (/proc/sys/net/ipv4/ip_local_port_range) and holds an flock'ed file
  // for it under base until release is called.
  func reservePort(base string) (port int, release func(), err error)

  const deadLockWaitMax = 30 * time.Second // clearDeadLock's own bound
  ```

Aturan: `Start` memanggil `reservePort` **sesudah** `--initialize` (hari
ini `freePort` dipanggil di `:120`, sebelum `--initialize` di `:127`);
`release` didaftarkan dengan `t.Cleanup` sebelum mysqld dinyalakan; bila log
galat mysqld memuat `Address already in use` (atau `Do you already have
another mysqld server running on port`), satu percobaan ulang dengan port
lain, lalu gagal. `t.Cleanup` penghapus direktori didaftarkan segera sesudah
direktori dibuat (sebelum langkah apa pun yang bisa kena batas waktu).
Awalan `dbpanel-backup-test-` dan `dbpanel-e2e-backup-` diganti
`mysqltest-backup-` dan `mysqltest-e2e-backup-`; kedua paket juga menyapu
sisa yang lebih tua dari sehari saat test pertama mulai.

- [ ] **Step 1: Test gagal.**
  - `TestPortOutsideEphemeralRange`: dengan `ip_local_port_range` palsu `32768 60999`, 50 kali `reservePort` → semua port di luar rentang itu.
  - `TestPortReservedAcrossInstances`: dua `reservePort` sejajar dari dua proses (`exec` test ini sendiri dengan env pemicu) tidak pernah mendapat port yang sama; sesudah `release`, port bisa dicadangkan lagi.
  - `TestPortRetryOnAddressInUse` (seam log galat): percobaan pertama "Address already in use" → percobaan kedua di port lain; percobaan kedua gagal → galat menyebut kedua port.
  - `TestSweepOldTestDirs`: direktori `mysqltest-*` umur 25 jam terhapus, umur 23 jam dan `dbpanel-*` tidak.
  - `TestClearDeadLockBounded`, `TestClearDeadLockPidReused`, `TestClearDeadLockWaitsForZombie` (empat Minor rig: cabang tunggu, cabang pid dipakai ulang, batas `deadLockWaitMax` selain `ctx`, dan `/proc/<pid>/status` yang tak terbaca dianggap "masih ada" lalu kena batas); `TestRestartRightAfterKill` menegaskan keadaan zombie yang diandalkannya.
- [ ] **Step 2:** `go test ./internal/agent/drivers/mysql/testmysql/ -run 'TestPort|TestSweep|TestClearDeadLock|TestRestartRightAfterKill' -race -count=1 -timeout 10m` → FAIL.
- [ ] **Step 3:** Implementasi.
- [ ] **Step 4:** Perintah langkah 2 → PASS; lalu `go test ./internal/agent/monitor/ -run TestBackup -count=1 -timeout 10m` → PASS.
- [ ] **Step 5: Commit:** `test: reserve the MySQL test helper's port after initialize and sweep old test directories`.

### Task 2: Paket test driver dipecah

Spek 5.10 "Paket test driver dipecah"; tinjauan Task 19 bagian A M4.

**Files:**
- Create: `internal/agent/drivers/mysql/realtest/doc_test.go` (paket `realtest_test`)
- Move: berkas `internal/agent/drivers/mysql/*_test.go` berpaket `mysql_test` yang lolos aturan langkah 1
- Modify: `internal/agent/drivers/mysql/restart_readonly_test.go:159-221` (`measuredCase`, `TestRestartReadOnlyMeasured`)

**Interfaces:**
- Produces: paket test `internal/agent/drivers/mysql/realtest`; tidak ada API produk baru.

- [ ] **Step 1: Ukur dulu.** `go test ./internal/agent/drivers/mysql/ -short -json -count=1 -timeout 120m > <scratch>/driver.json` (dijalankan pengendali; sekitar 82 menit) dan daftar durasi per test dan per berkas. Untuk setiap berkas `package mysql_test`, catat simbol dari `export_test.go`/`seen_cap_export_test.go` yang dipakainya. **Aturan:** pindahkan hanya berkas yang tidak memakai simbol ekspor test, mulai dari yang paling lama, sampai jumlah durasi yang dipindah mendekati setengah; helper bersama yang hanya memakai API ekspor ikut disalin ke `realtest/helpers_test.go`. **Aturan berhenti:** bila berkas yang memakai simbol ekspor test menyumbang lebih dari 70% durasi, berhenti dan laporkan (pemecahan butuh mengekspor API produk).
- [ ] **Step 2:** `TestRestartReadOnlyMeasured` dipangkas ke baris yang berbeda dari aturan awal ditambah baris yang disebut brief bagian A (tabel `measuredCase`); catat jumlah restart sebelum dan sesudah di laporan task.
- [ ] **Step 3:** `go vet ./internal/agent/drivers/mysql/...` dan `go test ./internal/agent/drivers/mysql/... -short -list '.*'` → jumlah test sama dengan sebelum pemindahan (kecuali kasus `TestRestartReadOnlyMeasured` yang dipangkas).
- [ ] **Step 4: Titik periksa gerbang** (pengendali): gerbang agent saja; laporan task mencatat waktu kedua paket.
- [ ] **Step 5: Commit:** `test: split the MySQL driver's real-mysqld tests into their own package`.

### Task 3: 64 slot perintah agent

Menutup R-186 (spek 5.6, paragraf pertama). Bawaan ledger "jawaban sedang
sibuk".

**Files:**
- Modify: `internal/agent/runtime.go:32-53` (`Agent`, `New`), `internal/agent/session.go:52-110` (`serve`)
- Modify: `internal/agent/monitor/monitor.go:222-244` (`Register`, `monitor.configure` menunggu `checkMu`)
- Test: `internal/agent/session_test.go`, `internal/agent/monitor/monitor_test.go`

**Interfaces:**
- Produces:
  ```go
  const maxRequests = 64 // panel requests running at once, all sessions

  // textBusy is A2 (spec 5.11), the answer when every slot is taken.
  const textBusy = "agent sedang sibuk (terlalu banyak perintah berjalan); coba lagi sebentar"

  // Agent gains: slots chan struct{} // cap maxRequests

  // busyResponse answers req at once without running it: proto.CodeInternal
  // (K37), textBusy, and req's params never decoded.
  func busyResponse(req proto.Request) proto.Response
  ```

Aturan (spek 5.6): slot diambil di loop baca **sebelum** `NoteRead` dan
`requests.Go` (K38); bila tidak ada slot, `busyResponse` dikirim dari loop
baca dan request dibuang; slot dilepas saat handler kembali (`defer`), juga
bila sesinya sudah berakhir. Penjaga kunci promote dan kejadian (`Emit`)
tidak memakai slot. `monitor.configure` menunggu `m.checkMu` dengan
menghormati `ctx` (galat `ctx.Err()` bila dibatalkan), bukan `Lock()`
tanpa batas. Tidak ada `MemoryMax`/`OOMScoreAdjust` di unit (B7, Task 26).

- [ ] **Step 1: Test gagal.**
  - `TestRequestSlotsLimit`: 74 request yang handler palsunya menunggu → tepat 64 berjalan, 10 dijawab segera `CodeInternal` dengan teks A2 persis; `NoteRead` tidak dipanggil untuk 10 itu.
  - `TestRequestSlotsFreedAfterHandler`: sesudah 64 handler dilepas, 64 request baru berjalan.
  - `TestRequestSlotsFreedAfterReconnect`: sesi putus dengan 64 handler menggantung; sesi baru → request ditolak sibuk sampai handler lama kembali, lalu berjalan (slot tidak hilang).
  - `TestBusyAnswerIsDefiniteRefusalForOldPanel`: jawaban sibuk diurai `proto.Decode` versi sekarang sebagai galat berkode `internal` (panel 0.2.0 memakai kode yang sama).
  - `TestEventsAndGuardDoNotTakeSlots`: dengan 64 slot terpakai, `Emit` laporan kesehatan tetap terkirim.
  - `TestConfigureWaitHonoursCancel`: `checkMu` dipegang; `monitor.configure` dengan konteks yang dibatalkan kembali dalam 100 ms dengan galat.
- [ ] **Step 2:** `go test ./internal/agent/ ./internal/agent/monitor/ -run 'TestRequestSlots|TestBusyAnswer|TestEventsAndGuard|TestConfigureWait' -race -count=1 -timeout 10m` → FAIL.
- [ ] **Step 3:** Implementasi.
- [ ] **Step 4:** Perintah langkah 2 → PASS.
- [ ] **Step 5: Commit:** `fix(agent): run at most 64 panel requests at once and answer the rest busy`.

### Task 4: Tenggat putaran; folder sistem di agent; test pemindaian

Menutup R-200 sisi agent (spek 5.6), test pemindaian (5.10), dan sisa
5.10 "log folder di agent dipotong sama di dua tempat", "test
`hidden`/`invalid` lewat `monitor.configure`"; tinjauan akhir agent M-2.

**Files:**
- Modify: `internal/agent/monitor/monitor.go:253-303` (`Configure`), `:332-356` (`Run`), `:499-509` (`pause`)
- Modify: `internal/agent/monitor/backup.go:30-75` (`refusedBackupRoots`, `ValidBackupFolder`), dua tempat log folder
- Modify: `internal/agent/monitor/changes.go:30-52`
- Test: `monitor/monitor_test.go`, `monitor/backup_test.go:459` (`TestBackupScanOneAtATime`), `monitor/changes_test.go`

**Interfaces:**
- Produces:
  ```go
  // systemBackupRoots are refused with BackupReasonInvalid (spec R-200):
  // exact means the directory itself only.
  var systemBackupRoots = []struct{ path string; exact bool }{
      {"/var", true}, {"/run", true},
      {"/etc", false}, {"/usr", false}, {"/bin", false}, {"/sbin", false},
      {"/lib", false}, {"/lib32", false}, {"/lib64", false}, {"/libx32", false},
      {"/boot", false}, {"/var/lib/dpkg", false}, {"/var/lib/rpm", false},
  }
  // allowedUnderSystem: trees accepted although under a refused root.
  var allowedUnderSystem = []string{"/usr/local"}

  // logFolder is the refused or scanned folder as both log lines write it:
  // valid UTF-8, cut to maxLogFolder bytes on a rune boundary.
  const maxLogFolder = 256
  func logFolder(p string) string
  ```

Aturan: penilaian per komponen setelah `filepath.Clean` (`/usr/localx`
ditolak sebagai pohon `/usr`; `/usr/local/x` diterima; `/var/lib/mysql`
diterima; `/run/backup` diterima karena `/run` hanya sendiri). Bila folder ada, hasil
`filepath.EvalSymlinks`-nya juga dinilai (symlink ke `/etc` ditolak). `pause`
menghitung tenggat sekali saat putaran dijadwalkan; `reconf` hanya boleh
memajukan tenggat ke `now + CheckEvery` baru bila itu lebih awal (K39).
`changes.go` menambahkan `prev.RestartReadOnly != cur.RestartReadOnly`
sebagai perubahan yang dilaporkan.

- [ ] **Step 1: Test gagal.**
  - `TestConfigureEveryNineSecondsKeepsTicks` (spek): jam palsu, `CheckEvery` 60 s, konfigurasi tiap 9 detik selama 10 menit → 10 putaran terjadi (±1).
  - `TestConfigureShorterIntervalAdvancesDeadline`: `CheckEvery` 600 s → 30 s → putaran berikutnya dalam 30 s.
  - `TestValidBackupFolderSystemTrees`: ditolak `/var`, `/run`, `/etc`, `/etc/`, `/etc/mysql`, `/usr`, `/usr/share`, `/usr/localx`, `/usr/local/../etc`, `/bin`, `/sbin/x`, `/lib`, `/lib32`, `/lib64/x`, `/libx32`, `/boot/grub`, `/var/lib/dpkg`, `/var/lib/dpkg/info`, `/var/lib/rpm`; diterima `/usr/local`, `/usr/local/backup`, `/var/lib/mysql`, `/var/lib/dpkg-old`, `/run/backup`, `/backup`, `/var/backups`; semua yang ditolak beralasan `BackupReasonInvalid`; `TestValidBackupFolderSymlinkToSystem` (`<tmp>/b -> /etc` ditolak).
  - `TestConfigureHiddenAndInvalidFolder`: lewat `monitor.configure` (bukan `Configure` langsung), `/tmp/x` → `hidden`, `/etc` → `invalid`, di laporan berikutnya.
  - `TestFolderLogCutSame`: folder 2000 byte dengan byte tak valid → kedua baris log memuat `logFolder` yang sama, ≤ 256 byte.
  - `TestRestartReadOnlyChangeReported` (M-2).
  - `TestBackupScanOneAtATime` ditulis ulang untuk tenggat K39: pemindai palsu memberi tanda "mulai" sesudah mencatat panggilannya; test menunggu tanda itu, tanpa `sleep`.
- [ ] **Step 2:** `go test ./internal/agent/monitor/ -run 'TestConfigure|TestValidBackupFolder|TestValidBackupFolderSymlink|TestFolderLog|TestRestartReadOnlyChange|TestBackupScanOneAtATime' -race -count=1 -timeout 10m` → FAIL.
- [ ] **Step 3:** Implementasi.
- [ ] **Step 4:** Perintah langkah 2 → PASS. Rendam: `go test ./internal/agent/monitor/ -run '^TestBackupScanOneAtATime$' -race -count=200 -timeout 10m` lalu `go test ./internal/agent/monitor/ -race -count=20 -timeout 10m` (paket utuh; 200 kali paket dijalankan pengendali di luar task bila lebih dari 10 menit). Semua PASS; catat jumlahnya di laporan.
- [ ] **Step 5: Commit:** `fix(agent): keep the monitor's tick deadline across reconfigures and refuse system folders for backups`.

### Task 5: Folder sistem di panel (T22, T22b)

Menutup R-200 sisi panel; sisa 5.10 "kartu dan baris cadangan tidak
mengekstrapolasi umur saat peringatan menganggapnya tidak diketahui".

**Files:**
- Create: `internal/panel/backupdir/backupdir.go`, `backupdir_test.go`
- Modify: `internal/panel/web/backup_folder.go:20-26` (pesan), `:38-44` (daftar akar), `:55-80` (`validBackupFolder`), `:136` (umur di kartu), `:162-213` (`saveServerBackup`)
- Modify: `internal/panel/orchestrator/gate.go:602-630` (`backupRow`)
- Test: `web/backup_folder_test.go`, `orchestrator/gate_test.go`

**Interfaces:**
- Consumes: daftar akar Task 4 (`systemBackupRoots`, `allowedUnderSystem`; nilai disalin, paket berbeda).
- Produces:
  ```go
  // T22, T22b (spec 5.11), word for word.
  const msgSystemFolder = "Folder di bawah direktori sistem (%s) tidak diterima sebagai folder cadangan. Pakai folder lain, misalnya /backup."
  const textG8s = "Folder cadangan %s berada di bawah direktori sistem dan tidak lagi diterima. Pilih folder lain di halaman server."

  // SystemBackupRoot reports the refused system root p lies under ("" if none);
  // one rule for the form and for the gate (orchestrator imports it from
  // internal/panel/backupdir to avoid a web import).
  func SystemBackupRoot(p string) string // in new package internal/panel/backupdir
  ```

Aturan: formulir menolak dengan T22 (`%s` = akar yang ditemukan, mis.
`/etc`); folder tersimpan yang kini ditolak membuat baris cadangan **merah**
T22b (`%s` = folder tersimpan, dibatasi seperti nilai lain di baris itu),
dengan perbaikan `textG8f` yang ada; promote terencana dan bangun ulang
yang meminta centang cadangan tetap memintanya (`NeedsAck` pada
`ackAction`); promote darurat tidak pernah ditolak baris ini. Kartu dan
baris cadangan menampilkan umur dari laporan apa adanya ("belum diketahui"
bila laporannya tidak langsung menurut aturan peringatan), tanpa menambah
waktu sejak laporan.

- [ ] **Step 1: Test gagal.**
  - `TestValidBackupFolderPanelMatchesAgent`: tabel jalur Task 4 → hasil sama (diterima atau ditolak) dengan teks T22 persis.
  - `TestStoredSystemFolderIsRedT22b`: `srv.BackupDir = "/etc/backup"` → baris merah T22b; promote terencana → `NeedsAck`; promote darurat → baris tidak menolak.
  - `TestBackupCardNoExtrapolation`: agent tersambung tapi diam lebih dari `StaleAfter` → kartu dan baris tidak menampilkan umur yang ditambah waktu.
- [ ] **Step 2:** `go test ./internal/panel/web/ ./internal/panel/orchestrator/ ./internal/panel/backupdir/ -run 'TestValidBackupFolder|TestStoredSystemFolder|TestBackupCard' -race -count=1 -timeout 10m` → FAIL.
- [ ] **Step 3:** Implementasi.
- [ ] **Step 4:** Perintah langkah 2 → PASS.
- [ ] **Step 5: Commit:** `fix(panel): refuse system folders as backup folders and mark stored ones red`.

### Task 6: Lingkungan bersih dan `runLifted`

Menutup R-201 (spek 5.6); tinjauan akhir agent M-9 (`--print-defaults` dua
kali semenit).

**Files:**
- Create: `internal/agent/probe/env.go`, `env_test.go`
- Modify: `internal/agent/probe/system.go` (interface `System`, `realSystem`); `internal/agent/drivers/mysql/realhost.go:225` (`--validate-config`), `:260-283` (`ExecEnvAs`); `cli_rootsql.go:172-178` (`dumpCommand`), `:387-458` (`runLifted`); `probe/probe.go:189`, `drivers/mysql/layout.go:83` (`--verbose --help`); `startlock.go:586-591,615,640` (`printDefaultsArgs`); `restart_readonly.go:124,131-162` (TTL)
- Test: `probe/env_test.go`, `drivers/mysql/realhost_test.go`, `cli_rootsql_test.go`, `realtest/` (test mysqld)

**Interfaces:**
- Produces:
  ```go
  // CleanEnv is base without MYSQL_* and LIBMYSQL_* keys, with
  // MYSQL_TEST_LOGIN_FILE=/dev/null, then set (KEY=value pairs, last wins).
  func CleanEnv(base []string, set ...string) []string

  // System gains:
  //   OutputClean(name string, args ...string) ([]byte, error) // CleanEnv(os.Environ())

  const printDefaultsTTL = 10 * time.Minute // M-9: was read twice a minute
  ```

Aturan: `ExecEnvAs` selalu memakai `CleanEnv(os.Environ(), env...)` (semua
pemanggil, termasuk `svcuid.go:108,137`); `dumpCommand` memakai
`CleanEnv`; `--validate-config` dan `--verbose --help` memakai
`OutputClean`; installer dan start layanan (`service.go:45`) tetap memakai
lingkungan pemanggil. `runLifted` mengembalikan baca-saja lewat `defer`
yang juga menangkap `panic` (`recover`), menjalankan langkah 5-6 hari ini
(`putBack`, `finalCheck`), lalu melempar panic-nya lagi.

- [ ] **Step 1: Ukur dulu** (spek "diukur di task"). (a) Di mysqld test: jalankan kedua panggilan `--print-defaults` (`startlock.go:615` sebagai root dengan `HOME=/nonexistent`, `:640` sebagai akun layanan) dengan `MYSQL_HOME=<dir berisi my.cnf>` di lingkungan; catat apakah hasilnya berubah dan apakah `printDefaultsArgs` memakai `--defaults-file` (hari ini hanya bila `len(l.ConfigFiles)==1 && l.ConfigFile != ""`, `:586-591`). (b) Catat apakah layout yang ditemukan agent pernah butuh `MYSQL_HOME` (cari pemakaian di `layout.go`). **Aturan:** bila kedua panggilan memakai `--defaults-file`, keduanya ikut `CleanEnv`; bila salah satunya tanpa `--defaults-file` dan hasilnya bergantung pada `MYSQL_HOME`, panggilan itu **dikecualikan** dari `CleanEnv` dan alasannya ditulis di komentar dan laporan. **Aturan berhenti:** bila pengecualian itu membuat `--print-defaults` akun layanan membaca berkas yang tidak dibaca mysqld saat start, berhenti dan laporkan.
- [ ] **Step 2: Test gagal.**
  - `TestCleanEnv`: `MYSQL_PWD`, `MYSQL_HOST`, `LIBMYSQL_PLUGIN_DIR` hilang; `MYSQL_TEST_LOGIN_FILE=/dev/null`; `set` menimpa; `PATH` tetap.
  - `TestExecEnvAsClean`, `TestDumpCommandClean` (termasuk `LIBMYSQL_*`), `TestValidateConfigClean`, `TestVerboseHelpClean` (seam `System`), `TestServiceStartKeepsEnv`.
  - `TestRunLiftedPanicRestoresBothFlags` (mysqld sungguhan, di `realtest/` bila berkasnya pindah di Task 2): perintah yang panic di tengah → sesudahnya `read_only=ON` dan `super_read_only=ON`, panic diteruskan.
  - `TestPrintDefaultsCachedTenMinutes` (M-9, jam palsu).
- [ ] **Step 3:** `go test ./internal/agent/probe/ ./internal/agent/drivers/mysql/... -run 'TestCleanEnv|Clean$|TestServiceStartKeepsEnv|TestRunLiftedPanic|TestPrintDefaultsCached' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Titik periksa gerbang** (pengendali, lihat Global Constraints).
- [ ] **Step 5: Commit:** `fix(agent): give every MySQL client the agent runs a clean environment and restore read-only after a panic`.

### Task 7: Baris Prasyarat dari laporan segar; urutan Buat replika

Menutup R-197 dan R-199 (spek 5.7).

**Files:**
- Modify: `internal/panel/orchestrator/gate.go:240-252` (`gateRows`), `gateServer` (+`live`), `:363-370` (`unknown`), `:425-439` (`masterPinRow`), `:446-457` (`clockRow`), `:510-531` (`diskRow`), `:581-591` (`perfSchemaRow`)
- Modify: `internal/panel/orchestrator/create_replica.go:201-215`
- Test: `orchestrator/gate_test.go`, `orchestrator/create_replica_test.go`

**Interfaces:**
- Consumes: `monitor.Live(v View, online bool, now time.Time, staleAfter time.Duration) bool`; `r.liveView(serverID) (monitor.View, bool)` (`promote_view.go:471-482`).
- Produces:
  ```go
  // gateServer gains: live bool // monitor.Live of its view (K43)

  // textG10s is P33 (not in the spec): T23 after the row's label and the
  // server's name; the last %s is reportAgeWords.
  const textG10s = "%s di %s belum diketahui: laporan terakhir server ini sudah lama (%s)."
  // textG2s is T23b (spec 5.11), word for word.
  const textG2s = "Pin master belum terbaca dari laporan baru (laporan terakhir %s). Muat ulang halaman ini sebentar lagi."

  // reportAgeWords words an age like web's agoWords: "12 detik lalu",
  // "3 menit lalu", "2 jam lalu", "4 hari lalu".
  func reportAgeWords(d time.Duration) string
  ```

Aturan: jam, disk dan performance_schema: agent tidak tersambung → G10a;
tanpa laporan → G10b; laporan ada tapi tidak langsung → kuning P33 (`%s` =
label, nama server, umur); laporan langsung → penilaian hari ini. Pin
master: laporan tidak langsung → merah T23b tanpa perbaikan; laporan
langsung → hari ini. Laporan yang dipulihkan dari store sesudah restart
panel (`View.Restored`) tidak pernah langsung; bila `Live` sudah
memperlakukannya begitu, test saja yang ditambah. R-199: di
`createReplica`, pemeriksaan `p.RebuildOldMaster` dan peran ("server tujuan
bukan master lama yang dikarantina", `:214-215`) pindah ke atas
`RemoveReplica` (`:201-208`).

- [ ] **Step 1: Test gagal.** `TestGateRowsStaleReport` (tabel: tiga baris × {offline, tanpa laporan, basi, langsung}; teks P33 persis dengan umur "12 menit lalu"); `TestGateMasterPinStaleIsRedT23b`; `TestGateRestoredViewNotLive`; `TestEmergencyPromoteNotRefusedByStaleRows` (anti-tujuan); `TestRebuildOldMasterRoleCheckedBeforeRemove` (server bukan master lama → galat, replika tidak dilepas).
- [ ] **Step 2:** `go test ./internal/panel/orchestrator/ -run 'TestGateRowsStale|TestGateMasterPinStale|TestGateRestored|TestEmergencyPromoteNotRefusedByStale|TestRebuildOldMasterRoleChecked' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix(panel): judge gate rows from live reports only and check the rebuild target before detaching`.

### Task 8: Header: CSP, Clear-Site-Data, versi

R-189 sebagian (spek 5.8); sisa 5.10 `TestPlainHTTPRedirectHeaders`.

**Files:**
- Modify: `internal/panel/web/router.go:311-313` (CSP), `:328-350` (`SecurityHeaders`), handler logout, `:425` (`Page.Version`)
- Modify: `web/templates/layout.html:74` (versi di layout publik)
- Test: `web/headers_test.go` (baru), `internal/panel/tlsui_test.go:938` (`TestPlainHTTPRedirectHeaders`)

**Interfaces:**
- Produces:
  ```go
  const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
      "font-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; " +
      "form-action 'self'; worker-src 'none'; manifest-src 'self'"
  ```

Aturan: `Clear-Site-Data: "cache"` hanya pada jawaban logout. Halaman tanpa
login (layout publik) tidak menampilkan versi panel; footer halaman ber-login
tetap.

- [ ] **Step 1: Test gagal.**
  - `TestCSPCoversEveryResourceType`: mengurai semua templat dan `web/static/*.css` → setiap jenis sumber yang dipakai (`<script src>`, `<link rel=stylesheet>`, `<img>`, `url(` di CSS termasuk font, `fetch`/`EventSource` di JS, `<form action>`, manifest) punya direktif yang mengizinkannya; `default-src 'none'`.
  - `TestClearSiteDataOnlyOnLogout`.
  - `TestPublicPagesHideVersion`: `/login`, halaman galat publik → tidak memuat `dbpanel ` + versi; halaman ber-login → memuatnya.
  - `TestPlainHTTPRedirectHeaders`: nilai tetap (`Location` persis, kode 308 atau yang ada hari ini, header keamanan persis) dan `Server` tidak ada.
- [ ] **Step 2:** `go test ./internal/panel/web/ ./internal/panel/ -run 'TestCSP|TestClearSiteData|TestPublicPagesHideVersion|TestPlainHTTPRedirectHeaders' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Jalankan juga tes browser singkat: `go test -tags e2e_browser -run 'TestE2EBrowserLightConfirm|TestE2EBrowserConfirm' -timeout 20m ./internal/panel/` → PASS (CSP baru bisa mematahkan Alpine).
- [ ] **Step 3: Commit:** `fix(panel): tighten the content security policy and hide the version on public pages`.

### Task 9: Batas server HTTP dan sesi SSE

R-189 dan R-193 sebagian (spek 5.8).

**Files:**
- Modify: `internal/panel/servers.go:20-28` (konstanta), `:119-180` (`serveUI`), `:189+` (`uiHandler`)
- Create: `internal/panel/connlimit.go`, `connlimit_test.go`
- Modify: `internal/panel/web/sse.go:64-101` (`Broker.ServeHTTP`); `internal/panel/auth/session.go` (`Alive`); `internal/panel/web/handlers_oldmaster.go:786` (`salvageDownload`); handler `/agent/bin/{arch}` dan `/agent/install`
- Test: `servers_test.go`, `web/sse_test.go`, `auth/session_test.go`

**Interfaces:**
- Produces:
  ```go
  const (
      writeTimeout     = 2 * time.Minute
      maxConnsPerAddr  = 64
      maxConnsTotal    = 512
  )
  // limitListener closes, right after Accept, a connection over either
  // limit; IPv6 addresses count per /64.
  func limitListener(l net.Listener, perAddr, total int) net.Listener

  // Alive reports whether token names a live session without extending it.
  func (s *Sessions) Alive(token string) bool

  // noWriteDeadline clears w's write deadline for a long download.
  func noWriteDeadline(w http.ResponseWriter)
  ```

Aturan: `WriteTimeout` di server UI (bukan listener agent mTLS); SSE,
salvage, `/agent/bin/{arch}` dan `/agent/install` memanggil
`noWriteDeadline` (K45). Di setiap ping 20 detik `Broker` memanggil
`Alive`; sesi mati → aliran ditutup.

- [ ] **Step 1: Ukur dulu** (spek "diperiksa di task"): baca `salvageDownload` (`handlers_oldmaster.go:786`) dan handler `/agent/bin/{arch}`; catat apakah keduanya sudah membuang tenggat tulis dan berapa besar berkas yang biasanya dikirim. **Aturan berhenti:** bila salah satunya mengalirkan data dari agent tanpa batas waktu sendiri (sehingga membuang tenggat bisa menahan sambungan selamanya), berhenti dan laporkan.
- [ ] **Step 2: Test gagal.** `TestWriteTimeoutSet` (halaman biasa yang ditahan 2 m 5 s diputus; jam nyata dipendekkan lewat seam `writeTimeout`); `TestSalvageDownloadOutlivesWriteTimeout`; `TestAgentBinaryOutlivesWriteTimeout`; `TestEventsNotCutByWriteTimeout`; `TestConnLimitPerAddr` (65 sambungan dari satu alamat → yang ke-65 ditutup; alamat lain tetap); `TestConnLimitTotal`; `TestConnLimitIPv6Per64`; `TestSessionsAliveDoesNotExtend`; `TestEventsClosedWhenSessionEnds` (logout → aliran berakhir pada ping berikutnya).
- [ ] **Step 3:** `go test ./internal/panel/ ./internal/panel/web/ ./internal/panel/auth/ -run 'TestWriteTimeout|Outlives|NotCutByWriteTimeout|TestConnLimit|TestSessionsAlive|TestEventsClosed' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Commit:** `fix(panel): bound writes and connections and end event streams with their session`.

### Task 10: Spanduk berkas kata sandi awal (T25)

R-193 sebagian (spek 5.8).

**Files:**
- Modify: `internal/panel/panel.go:43,457` (`initialPasswordFile`); `internal/panel/web/router.go` (`Page`); `web/templates/layout.html` (footer ber-login: spanduk)
- Test: `web/layout_test.go`

**Interfaces:**
- Produces:
  ```go
  // T25 (spec 5.11), word for word; %s is the file's full path.
  const msgInitialPasswordFile = "Berkas kata sandi awal masih ada di host panel. Sesudah kata sandi itu Anda simpan di tempat aman, hapus berkasnya: sudo rm %s"
  // Page gains: InitialPasswordFile string // the path while the file exists, else ""
  ```

Aturan: diperiksa dengan `os.Stat` per render halaman ber-login (tidak
disimpan di memori, supaya hilang begitu berkasnya dihapus); tidak tampil di
halaman publik.

- [ ] **Step 1:** `TestInitialPasswordBanner` (berkas ada → T25 dengan path persis; dihapus → tidak ada; halaman login → tidak ada). `go test ./internal/panel/web/ -run TestInitialPasswordBanner -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `feat(panel): remind the admin to delete the initial password file`.

### Task 11: Batas laju agent HTTP; inventaris otomatis

R-194 sebagian (spek 5.8); sisa 5.10 "pembacaan inventaris otomatis
diaudit".

**Files:**
- Modify: `internal/panel/servers.go:189-200` (`uiHandler`: `POST /agent/pair`, `GET /agent/install`, `GET /agent/bin/{arch}`)
- Modify: `internal/panel/orchestrator/promote.go:1396-1429` (`OnOnline`, `refreshUnknownAccount`)
- Test: `servers_test.go`, `orchestrator/promote_test.go`

**Interfaces:**
- Consumes: `auth.NewRateLimiter(max int, window time.Duration, now func() time.Time)`, `SetMaxKeys`, `Allow`.
- Produces:
  ```go
  const agentHTTPPerMinute = 30
  // P39 (not in the spec): the 429 body.
  const textAgentHTTPLimited = "Terlalu banyak permintaan dari alamat ini; coba lagi dalam satu menit."

  const autoInventoryEvery = 10 * time.Minute
  // auditInventoryAuto is the audit action of an automatic inventory read
  // (label P38 "Baca inventaris otomatis" in audit_summary.go).
  const auditInventoryAuto = "inventory_auto"
  ```

Aturan: satu pembatas untuk ketiga rute, kunci = alamat (IPv6 per /64),
`SetMaxKeys` 4096. `refreshUnknownAccount` membaca inventaris paling banyak
sekali per server per 10 menit (catatan waktu di memori Runner, dipangkas
saat server dihapus; jam mundur → jendela dihitung ulang dari sekarang) dan
menulis satu baris audit `inventory_auto` (aktor sistem) per pembacaan.

- [ ] **Step 1:** Test gagal: `TestAgentHTTPRateLimit` (31 permintaan/menit dari satu alamat → 429 P39; alamat lain lolos; menit berikutnya lolos); `TestAutoInventoryOncePerTenMinutes`; `TestAutoInventoryAudited`; `TestAutoInventoryClockSetBack`. `go test ./internal/panel/ ./internal/panel/orchestrator/ -run 'TestAgentHTTPRateLimit|TestAutoInventory' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(panel): rate-limit agent pairing and downloads and bound automatic inventory reads`.

### Task 12: Pertumbuhan: peringatan, log pekerjaan, kejadian sambungan

R-194 sebagian (spek 5.8).

**Files:**
- Modify: `internal/panel/store/alerts.go:86` (`OpenAlert`), `:133` (`PreviousAlertClosedAt`); `internal/panel/monitor/alerts.go` (pembuka peringatan); `internal/panel/orchestrator/runner.go:~2178-2188` (`jr.logLine`); `internal/panel/monitor/state.go:625` (`AddStatusEvent`)
- Test: `store/alerts_test.go`, `monitor/alerts_test.go`, `orchestrator/runner_test.go`, `monitor/state_test.go`

**Interfaces:**
- Produces:
  ```go
  const alertReopenWindow = 10 * time.Minute
  // ReopenAlert reopens the server's last closed alert of kind when it
  // closed within window before now; ok false when there is none.
  func (s *Store) ReopenAlert(kind string, serverID, topologyID int64, now time.Time, window time.Duration, msg string) (id int64, ok bool, err error)

  const maxJobLogPerMinute = 300
  // P36 (not in the spec).
  const textJobLogCut = "Log pekerjaan ini dibatasi %d baris per menit; %d baris dilewati."

  const (
      maxStatusEvents       = 20
      statusEventsWindow    = 10 * time.Minute
  )
  // P37 (not in the spec); %s is the time the window ends ("15:04").
  const textStatusEventsCut = "Sambungan agent putus-sambung terlalu sering; perubahan berikutnya sampai pukul %s tidak dicatat satu per satu."
  ```

Aturan: setiap jalur yang membuka peringatan mencoba `ReopenAlert` dulu;
baris yang dibuka ulang dikirim lagi ke Telegram seperti baru (K48). Jam
mundur: `closed_at` di masa depan dianggap di luar jendela. Log pekerjaan:
baris di atas batas dihitung; satu P36 ditulis saat menit berikutnya
dimulai atau pekerjaan berakhir. Kejadian sambungan: yang ke-21 dalam
jendela menulis P37, sisanya dilewati; sambungan tidak pernah ditolak.

- [ ] **Step 1:** Test gagal: `TestAlertReopenedWithinTenMinutes` (tutup lalu buka 9 menit kemudian → id sama, 11 menit → id baru), `TestAlertReopenWindowClockSetBack`, `TestReopenedAlertNotifiedAgain`, `TestJobLogRateLimited` (400 baris dalam satu menit → 300 + satu P36 "100 baris dilewati"), `TestStatusEventsLimited` (50 kedip → 20 + satu P37; sambungan ke-50 tetap diterima hub). `go test ./internal/panel/store/ ./internal/panel/monitor/ ./internal/panel/orchestrator/ -run 'TestAlertReopen|TestReopenedAlert|TestJobLogRateLimited|TestStatusEventsLimited' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(panel): bound alert rows, job log lines and connection events`.

### Task 13: Ukuran laporan agent

R-194 sisa (SEC-278; spek 5.8 "diukur di task").

**Files:**
- Modify: `internal/agent/monitor/monitor.go:602-612` (`emit`)
- Test: `agent/monitor/monitor_test.go`, `internal/panel/hub/conn_ws_test.go`

**Interfaces:**
- Produces:
  ```go
  const maxHealthBytes = 512 << 10
  ```

- [ ] **Step 1: Ukur dulu.** Test sementara `TestMeasureOversizedReport`: panel hub nyata (in-process) dan agent palsu mengirim `EventHealth` 1,2 MiB (GTID set panjang) → catat apakah sambungan ditutup dan server tampak offline; ukur juga ukuran JSON laporan dengan GTID set 2000 UUID. **Aturan:** bila sambungan putus, K50 dipasang; bila tidak, tidak ada perubahan produk dan task hanya menambah test yang mengunci perilaku itu. **Aturan berhenti:** bila laporan tanpa `GTIDExecuted` pun bisa melewati 512 KiB dari isi yang wajar (bukan dari teks yang dibuat-buat), berhenti dan laporkan.
- [ ] **Step 2:** Test gagal (bila K50 dipasang): `TestOversizedReportDropsGTIDSet`, `TestStillOversizedReportNotSent` (log `health report too large` sekali per menit). `go test ./internal/agent/monitor/ ./internal/panel/hub/ -run 'Oversized' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Titik periksa gerbang** (pengendali, lihat Global Constraints).
- [ ] **Step 4: Commit:** `fix(agent): keep health reports under the panel's read limit`.

### Task 14: Hak yang kurang dan pin tidak dikenal (T28)

R-192 sebagian (spek 5.9).

**Files:**
- Create: `internal/panel/grants/grants.go`, `grants_test.go`
- Modify: `web/templates/server_detail.html:258-269`; `internal/panel/web/handlers_servers.go:689-692` (`pinFacts`); `internal/panel/orchestrator/prepare_master.go:59-61`, `tls.go:78-80`; `internal/panel/monitor/alerts.go:556-579`; `orchestrator/gate.go:425-439` (`masterPinRow`)
- Test: `grants/grants_test.go`, `web/web_servers_test.go`, `monitor/alerts_test.go`, `orchestrator/gate_test.go`

**Interfaces:**
- Produces:
  ```go
  // missingGrantPrivileges are the privileges the panel will print a GRANT
  // for (K52); a test keeps it equal to mysql.RequiredReplicaGrants() plus
  // the admin privileges (MissingAdminGrants, connect.go:213), FLUSH_TABLES
  // and SHOW DATABASES.
  var missingGrantPrivileges []string

  // Statement parses one agent MissingGrants item strictly ("GRANT " +
  // privileges from missingGrantPrivileges, comma-separated + " ON *.* TO "
  // + the inventory account) and returns the panel's own statement, quoted
  // by the panel from account; ok false for anything else.
  func Statement(item, account string) (stmt string, ok bool)

  // T28 (spec 5.11), word for word.
  const TextUnknownGrants = "Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini."

  // KnownPin reports whether pin is one the panel knows ("", master,
  // replica, quarantined, unassigned); others are shown as "tidak dikenal"
  // with no agent text.
  func KnownPin(pin string) bool
  ```

Aturan: item yang lolos menampilkan pernyataan panel; item lain tidak
ditampilkan sama sekali, dan bila ada satu atau lebih, satu baris T28 (tanpa
perintah). Sama di tiga tempat (halaman server, galat Siapkan master, galat
TLS). Pin tidak dikenal di peringatan, baris gerbang G2a dan fakta halaman
server menjadi `tidak dikenal` tanpa teks agent.

- [ ] **Step 1:** Test gagal: `TestStatementStrict` (lolos untuk bentuk agent hari ini — salin dari `connect.go:512` `missingGrants`; gagal untuk `\!`, baris baru, tanda bidi `‮`, akun lain, hak di luar daftar, `ON db.*`, titik koma tambahan); `TestMissingGrantPrivilegesMatchAgent`; `TestServerPageUnknownGrantsT28`; `TestPrepareMasterErrorUsesPanelStatement`; `TestUnknownPinShownWithoutAgentText` (alert, gate, halaman server). `go test ./internal/panel/grants/ ./internal/panel/web/ ./internal/panel/monitor/ ./internal/panel/orchestrator/ -run 'TestStatementStrict|TestMissingGrantPrivileges|UnknownGrants|UsesPanelStatement|TestUnknownPin' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(panel): print only the panel's own GRANT statements and hide unknown pins`.

### Task 15: Nama database tidak biasa di teks agent (A3)

R-192 sisa (spek 5.9).

**Files:**
- Modify: `internal/agent/drivers/mysql/rebuild_load.go:250-300` (`notReplacedHead…`, `shortList`, `errNotReplaced.Error`, `maxNamedLeftovers`)
- Test: `drivers/mysql/rebuild_load_internal_test.go`

**Interfaces:**
- Produces:
  ```go
  // shellSafeName: letters, digits, underscore, hyphen (not first), at most 64.
  func shellSafeName(s string) bool
  // A3 (spec 5.11), word for word; appended when names were left out.
  const textOddNames = "… dan %d database lain dengan nama tidak biasa; lihat dengan: sudo mysql -e 'SHOW DATABASES'"
  ```

Aturan: kedua teks "tidak disalin dari sumber" hanya menyebut nama yang
`shellSafeName`; sisanya dihitung dan A3 ditambahkan.

- [ ] **Step 1:** Test gagal: `TestNotReplacedNamesShellSafe` (nama dengan `\!`, baris baru, `'`, tanda bidi, `-x`, 65 huruf → tidak disebut; A3 dengan jumlah persis). `go test ./internal/agent/drivers/mysql/ -run TestNotReplacedNames -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(agent): name only shell-safe databases in rebuild texts`.

### Task 16: T29, kartu Ganti master, tab lama

R-196 sisa (spek 5.9). B5 dikerjakan Task 26.

**Files:**
- Modify: `web/templates/promote.html:145`; `web/templates/master_detail.html:100` (lencana "mode terencana"/"mode darurat"); fragmen status halaman master
- Test: `web/web_promote_test.go`, `web/web_master_test.go`

**Interfaces:**
- Produces: T29 (spek 5.11), persis: `Master ini belum punya replika, jadi tidak ada yang bisa dipromosikan: pulihkan master ini.` (mengganti teks di `promote.html:145`).

- [ ] **Step 1: Periksa dulu** (spek "diperiksa di task"): (a) apakah kartu "Ganti master" diperbarui fragmen status saat kotak darurat muncul; (b) apakah tab lama yang terbuka sebelum master tumbang menerima kotak darurat lewat fragmen. **Aturan:** (a) tidak diperbarui → kalimat/lencana mode dibuang dari kartu (K53); (b) tidak diterima → laporkan (tidak diperbaiki di sini; Task 27 menambah test e2e bila sudah benar). **Aturan berhenti:** bila membuang lencana menghilangkan satu-satunya petunjuk mode di halaman itu, berhenti dan laporkan.
- [ ] **Step 2:** Test gagal: `TestPromoteNoReplicaT29`; `TestMasterCardNoStaleMode`. `go test ./internal/panel/web/ -run 'TestPromoteNoReplicaT29|TestMasterCardNoStaleMode' -race -count=1` → FAIL; implementasi; → PASS. Jalankan juga tes browser singkat: `go test -tags e2e_browser -run 'TestE2EBrowserLightConfirm|TestE2EBrowserConfirm' -timeout 20m ./internal/panel/` → PASS.
- [ ] **Step 3: Commit:** `fix(panel): word the no-replica case and drop the stale mode badge`.

### Task 17: Penanda generasi folder cadangan

Spek 5.10 "Generasi folder cadangan"; bawaan ledger "folder diubah saat agent
master offline tidak meminta centang" (K42).

**Files:**
- Create: `internal/panel/store/migrations/0017_backup_gen.sql`
- Modify: `internal/proto/health.go` (`BackupState`, `MonitorConfigureParams`); `internal/agent/monitor/monitor.go:150-186,253-303` (`backupGen`, `Configure`), `backup.go` (laporan); `internal/panel/store/backup.go:11` (`SetServerBackup`), `servers.go:41-64` (`BackupGen`); `internal/panel/monitor/monitor.go:460` (kirim); `internal/panel/orchestrator/gate.go:602-630` (`backupRow`); kartu cadangan `web/backup_folder.go`
- Test: `proto/health_test.go`, `agent/monitor/backup_test.go`, `store/backup_test.go`, `panel/monitor/monitor_test.go`, `orchestrator/gate_test.go`

**Interfaces:**
- Produces:
  ```go
  // proto.MonitorConfigureParams gains:
  //   BackupGen string `json:"backup_gen,omitempty"`
  // proto.BackupState gains:
  //   Gen string `json:"gen,omitempty"` // the BackupGen of the folder scanned
  // servers gains: backup_gen INTEGER NOT NULL DEFAULT 0
  // store.Server gains: BackupGen int64
  // SetServerBackup increments backup_gen in the same UPDATE.

  // backupReportCurrent: true when gen is "" (0.2.0 on either side) or
  // equals strconv.FormatInt(srv.BackupGen, 10).
  func backupReportCurrent(b *proto.BackupState, srv store.Server) bool
  ```

Aturan: agent menyimpan `BackupGen` bersama folder di `Configure` dan
menggemakan generasi **folder yang dipindai**, bukan yang terakhir diterima.
Panel: laporan dengan generasi lain → "belum diketahui" (T8 dengan
`NeedsAck` pada `ackAction`); agent master tidak tersambung dan generasi
laporan terakhirnya bukan yang sekarang → T8 dengan `NeedsAck` (K42), bukan
G10a. Agent 0.2.0 (Gen kosong) → perilaku hari ini.

- [ ] **Step 1:** Test gagal: `TestBackupGenEchoedFromScannedFolder`; `TestAgentEchoesEmptyGenFromOldPanel`; `TestOldGenReportIsUnknown` (laporan lama mengembalikan keadaan folder sebelumnya → T8, centang diminta); `TestTwoQuickSavesDistinct` (dua simpan dalam satu detik → generasi beda); `TestFolderChangedWhileMasterOfflineAsksTick`; `TestBackupGenAbsentKeepsTodayBehaviour`; `TestHealthSnapshotStillComparable` (`==`). `go test ./internal/proto/ ./internal/agent/monitor/ ./internal/panel/store/ ./internal/panel/monitor/ ./internal/panel/orchestrator/ -run 'BackupGen|OldGen|TwoQuickSaves|FolderChangedWhileMasterOffline|StillComparable' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `feat: tell backup reports from an earlier folder setting apart`.

### Task 18: Sisa 5.10 sisi orchestrator dan web

Spek 5.10 "Sisa lain" (bagian yang menyentuh orchestrator dan web; README
dan panduan di Task 26).

**Files:**
- Modify: `orchestrator/gate.go:221-224,560-566` (`textG10bf`); `web/handlers_jobs.go:158,680` (urutan "digantikan", `/retry/prepare`); `web/handlers_controls.go:400-409` (komentar `resyncRefused` di antara komentar dan fungsi `replicaErrorStatus`); `web/guide_readme_test.go:357`; `internal/panel/redact/redact.go:49` atau `drivers/mysql/lift.go:392` (kutip tunggal)
- Test: `orchestrator/gate_test.go`, `web/web_jobs_test.go`, `web/guide_readme_test.go`, `redact/redact_test.go`

**Interfaces:**
- Produces:
  ```go
  // P41 (not in the spec): textG10bf naming the servers (F2a); the last %s
  // is the names of the connected servers without account, joined ", ".
  const textG10bf = "Klik %s di kartu MySQL halaman server %s, lalu muat ulang halaman ini."
  ```

Aturan: halaman pekerjaan memeriksa `Superseded` sebelum menilai gerbang;
`/retry/prepare` tidak menyegarkan inventaris bila halaman yang memintanya
sudah merah karena laporan basi (cukup render ulang); test panduan mengenali
setiap konstanta teks gerbang (pola diganti dengan pencarian semua `const`
yang dipakai `GateRow.Detail`/`Fix`, bukan `^textG[0-9]+[a-z]*$`); komentar
dipindah ke atas fungsinya.

- [ ] **Step 1: Periksa dulu** (butir menunggu pemeriksaan spek): jalankan `redact.Quotes` atas teks F2 (`kunci baca-saja server ini tidak bisa diperiksa sebelum karantina diakhiri (%v); …`) dan `errLiftLockUnopenable` (`lift.go:392`) dengan sebab yang memuat `'` (mis. `open '/var/lib/dbpanel/x': permission denied`). **Aturan:** bila sensor memotong teks sesudah kutip, perbaiki di sisi yang lebih kecil (agent: kutip sebab dengan `%q`, atau panel: kasus khusus) dan catat pilihannya; bila tidak terpotong, tambah test yang menguncinya.
- [ ] **Step 2:** Test gagal: `TestAccountRowFixNamesServers`; `TestJobPageSupersededBeforeGate`; `TestRetryPrepareNoRefreshOnStaleRed`; `TestGuideCoversAllGateTexts`; `TestAgentCauseWithQuoteSurvivesRedact`. `go test ./internal/panel/... -run 'TestAccountRowFix|TestJobPageSuperseded|TestRetryPrepareNoRefresh|TestGuideCoversAll|TestAgentCauseWithQuote' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix(panel): small gate, job page and guide test fixes`.

### Task 19: Sisa 5.10 sisi monitor panel

Spek 5.10 "Sisa lain" (`configMu`, `ageClamped`, `startPin`, `job_failed`);
bawaan ledger "peringatan master karantina yang terkunci lagi terlambat satu
putaran"; pengamatan gerbang `TestE2ERelockAlert`.

**Files:**
- Modify: `internal/panel/monitor/monitor.go:152,155,478,600-610` (`configMu`, `ageClamped`, `configLock`, `reportAge`); `state.go:65-67`, `start_state.go:300-333` (`startPin`); `alerts.go:855-930` (`JobFailed`, `JobEnded`); orchestrator pemanggil saat promote berhasil
- Test: `monitor/monitor_test.go`, `monitor/alerts_test.go`, `orchestrator/promote_test.go`, `internal/panel/e2e_*_test.go` (`TestE2ERelockAlert`)

**Interfaces:**
- Consumes: `(*Runner).promoteSupersededBy(j store.Job) (string, error)` (`orchestrator/promote.go:1115`).
- Produces:
  ```go
  // Forget drops a deleted server's configMu, ageClamped and startPin entries.
  func (m *Monitor) Forget(serverID int64)
  const maxStartPin = 64 // bytes kept of an agent's start pin (valid UTF-8)
  ```

Aturan: `Forget` dipanggil saat server dihapus; `startPin` dipotong
`maxStartPin` dan hanya untuk server yang ada. Saat promote berhasil, Runner
memanggil `JobEnded` untuk server setiap pekerjaan promote topologi itu yang
gagal sebelum kirim dan yang `promoteSupersededBy` menyebut pekerjaan ini
(K54). Sesudah relock master karantina, panel memanggil `CheckNow` untuk
server itu sehingga peringatan terbuka dalam satu putaran.

- [ ] **Step 1:** Test gagal: `TestForgetDropsServerMaps`; `TestStartPinBounded`; `TestJobFailedClosedBySupersedingPromote`; `TestJobFailedKeptWhenNotSuperseded`; `TestRelockAlertWithinOneInterval`. `go test ./internal/panel/monitor/ ./internal/panel/orchestrator/ -run 'TestForget|TestStartPinBounded|TestJobFailed|TestRelockAlertWithin' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu `go test ./internal/panel/ -run '^TestE2ERelockAlert$' -count=5 -timeout 10m` → PASS lima kali.
- [ ] **Step 2: Titik periksa gerbang** (pengendali, lihat Global Constraints).
- [ ] **Step 3: Commit:** `fix(panel): trim monitor maps, close superseded promote failures, check a relocked master at once`.

### Task 20a: Sisa: membaca dan membuka kunci di agent

Tinjauan akhir agent M-1, M-3, M-6, M-7 (komentar `LockWrites`), M-8; Task
20 M1 (teks `configure.go:230`).

**Files:**
- Modify: `internal/agent/drivers/mysql/lift.go:287-293,451-467`; `promote.go:243-290` (`openSuper`, `openRefuse`); `internal/agent/cli.go:959-1018` (`mainUnlockMaster`), `promote_lock.go:797` (`ensureLocked`); `configure.go:224-237` (`configureMayLift`); `readonly.go:49-55` (komentar `LockWrites`)
- Test: `drivers/mysql/lift_test.go`, `promote_test.go`, `internal/agent/cli_test.go`, `realtest/`

**Interfaces:**
- Consumes: pasangan fungsi kunci/buka bagian A (Task 16 bagian A).
- Produces:
  ```go
  // P42 (not in the spec): configureMayLift when the promote lock file
  // cannot be read; %v is the cause.
  const textConfigureLockUnreadable = "kunci promosi tidak bisa dibaca (%v); plugin clone tidak dipasang dan keadaan baca-saja server ini tidak diubah. Bila tidak ada promote yang sedang berjalan, buka di server ini: sudo dbpanel agent unlock-master"
  ```

Aturan:
- Lift dan penerusan `openSuper` memutuskan dari **kedua** bendera, bukan dari `super_read_only` saja (M-1).
- `unlock-master` dengan berkas kunci tak terbaca bertanya dulu, dengan pola layar tanya `set-role` yang sudah ada di `cli.go` (M-3); `ensureLocked` membaca ulang berkas kunci sebelum membuka, sehingga `unlock-master` yang berpacu dengan penjaga tidak dibatalkan diam-diam (M-6).
- `openRefuse` menjadi penolakan eksplisit, bukan jalan jatuh (M-8).
- `configureMayLift` memakai P42 (Task 20 M1); komentar `LockWrites` dibetulkan (M-7).

- [ ] **Step 1:** Test gagal: `TestLiftDecidesOnBothFlags` (tabel `1 0`, `1 1`, `0 0`); `TestOpenSuperResendBothFlags`; `TestUnlockMasterAsksWhenLockFileUnreadable`; `TestEnsureLockedRereadsLockFile`; `TestOpenRefuseExplicit`; `TestConfigureLockUnreadableTextP42` (teks utuh). `go test ./internal/agent/ ./internal/agent/drivers/mysql/... -run 'TestLiftDecides|TestOpenSuperResend|TestUnlockMasterAsks|TestEnsureLockedRereads|TestOpenRefuse|TestConfigureLockUnreadable' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(agent): read both flags when lifting and ask before opening on an unreadable lock file`.

### Task 20b: Sisa: memasang kunci promote di agent

Task 20 M2 (test `ReadableAt`, pertama); tinjauan akhir agent M-4, M-5;
re-review 4 O6; Task 20a M1 ("master in fact").

**Files:**
- Modify: `internal/agent/drivers/mysql/promote_lock.go:274,280-287` (`takeLock`), jalur pembukaan "master in fact"
- Test: `drivers/mysql/promote_lock_test.go`, `realtest/`

**Interfaces:**
- Consumes: `pins.WriteLockIfNone` (yang ada).

Aturan:
- **Langkah pertama (Task 20 M2):** test bahwa `mysql.lockForPromote` sendiri menulis `ReadableAt` ke berkas kunci (bukan berkas buatan tangan); test ini harus lulus pada kode sekarang dan gagal bila field itu dibuang dari `takeLock`.
- `takeLock` tidak menghapus berkas kunci sesudah pernyataan kunci pertama yang hasilnya tidak diketahui (M-4).
- Kunci pertama ditulis dengan `WriteLockIfNone`, sehingga kunci `lock-master` tidak ditimpa dan celah baca-lalu-tulis tertutup (M-5, O6).
- Pembukaan "master in fact" (Task 20a M1) ditolak bila kunci di berkas bukan milik promote ini (kunci `lock-master`, atau kandidat lain) atau pin server ini `quarantined`.

- [ ] **Step 1:** `TestLockForPromoteWritesReadableAt` → PASS pada kode sekarang; buang field itu sementara dari `takeLock` → FAIL; kembalikan.
- [ ] **Step 2:** Test gagal: `TestTakeLockKeepsFileAfterUnknownStatement`; `TestFirstLockDoesNotReplaceLockMaster`; `TestMasterInFactRefusedForOtherLock`; `TestMasterInFactRefusedWhenQuarantined`. `go test ./internal/agent/drivers/mysql/... -run 'TestLockForPromoteWritesReadableAt|TestTakeLockKeeps|TestFirstLockDoesNot|TestMasterInFact' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix(agent): never replace or drop a promote lock blindly`.

### Task 21: Sisa: promote dan penjaga di agent

Task 20a M5, M-A; Task 20a r4 (sebab dalam kurung sesudah penahanan); re-review
4 O1 dan test penahanan; Task 20 M4 dan `selfQuarantine`; fix-wave re-review
M-1, M-3.

**Files:**
- Modify: `internal/agent/drivers/mysql/promote.go:559` (`trusted`), `:652-656` (baris log), `:775-780` (`oldMasterAlive` di `restore`); `promote_lock.go:629,881` (`selfQuarantine`), penyimpanan alamat per nama; `flags.go` (`lockedVerdict` diurutkan)
- Test: `readonly_rule_test.go:426` (`ownTxRig`), `promote_test.go`, `promote_lock_test.go`

**Interfaces:**
- Produces:
  ```go
  const maxAddrsPerName = 8 // addresses kept per replica name at lock time (Task 20 M4)
  ```

Aturan:
- Set GTID kandidat kosong atau tanpa GTID dianggap **tidak diketahui** (kunci dipertahankan), bukan "tidak ada transaksi sendiri" (M5).
- Pemeriksaan "replikasi tidak dikonfigurasi" berjalan sebelum `lockedVerdict` (M-A).
- Sesudah penahanan pada promote darurat, `restore` tidak menambahkan kalimat `oldMasterAlive` (O1, r4); test penahanan (`TestPromoteRerunFromHoldWithOldMasterUnreadable`) membandingkan teks utuh.
- `selfQuarantine(ctx, writable, l.ReadableAt[writable])` memakai alamat tercatat.
- Baris log `:654` tidak berkata "seperti sebelum promote" bila replikasi berhenti saat mulai; kalimatnya menjadi P43 (tidak ada di spek): `jadi replikasi dijalankan kembali`.
- Test terpisah untuk "replikasi berhenti, tanpa penanda sebelumnya" (RR M-3): `ownTxRig` mendapat pilihan tanpa penanda.

- [ ] **Step 1:** Test gagal: `TestEmptyCandidateSetKeepsLock`; `TestNoChannelCheckedBeforeLockedVerdict`; `TestHoldEmergencyNoOldMasterAliveSentence`; `TestPromoteRerunFromHoldWithOldMasterUnreadable` (teks utuh); `TestSelfQuarantineUsesRecordedAddress`; `TestAddrsPerNameCapped`; `TestRerunLogNotAsBefore`; `TestStoppedNoEarlierMarkerNotTrusted`. `go test ./internal/agent/drivers/mysql/... -run 'TestEmptyCandidateSet|TestNoChannelChecked|TestHoldEmergency|TestPromoteRerunFromHold|TestSelfQuarantineUses|TestAddrsPerName|TestRerunLogNot|TestStoppedNoEarlier' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(agent): keep the lock on unknown candidate sets and word held promotes truly`.

### Task 22: Sisa: restart baca-saja dan `set-role`

Task 19 M1, M3; Task 21 Minor-1 sampai Minor-4, Minor-B, "tidak diverifikasi:
konteks driver".

**Files:**
- Modify: `internal/agent/drivers/mysql/restart_readonly.go` (urutan simpan bendera); `startlock_guard.go` (`FollowsOrLocked`); `cli.go` (`cliMySQLHost`, teks "(nama host tidak diketahui)")
- Test: `restart_readonly_test.go`, `startlock_guard_test.go`, `cli_test.go`

**Interfaces:**
- Produces: id **P40** (tidak ada di spek) untuk teks yang sudah ada `(nama host tidak diketahui)`.

Aturan:
- Peringatan T20 tidak tampil untuk tersimpan `read_only OFF`/`super_read_only ON` bila `super_read_only` tersimpan lebih dulu (perbaikan menghapusnya) (T19 M1); agent juga tidak melaporkan `restart_read_only` untuk kombinasi tersimpan yang menurut "Catatan hasil ukur R-188" rencana bagian A tetap bisa ditulis sesudah restart (T19 M2: mulai dengan `read_only` OFF dan `super_read_only` ON), sehingga T20 tidak pernah berkata "akan menjadi baca-saja" di keadaan itu; **aturan berhenti:** kombinasi yang tidak tercantum di catatan itu tidak diubah dan dilaporkan; subtest pin-karantina mengisolasi pemeriksaan peran (M3).
- **Timbang dulu (Minor-1):** `FollowsOrLocked` dengan `performance_schema` OFF pada server yang punya saluran replikasi. **Aturan:** galat membaca `replication_applier_filters` → bertanya (R46(b)), tidak pernah diam; bila sudah bertanya, cukup test.
- `cliMySQLHost` tidak membuat berkas kunci (`secrets.LoadOrCreate`) sebelum pertanyaan dijawab (Minor-3).

- [ ] **Step 1:** Test gagal: `TestNoFalseT20WhenSuperStoredFirst`; `TestNoT20ForStoredOffOnWritableAfterRestart`; `TestPinnedQuarantinedIsolatesRole`; `TestFollowsOrLockedPerfSchemaOffAsks`; `TestHostNameUnknownP40`; `TestSetRoleNoKeyFileBeforeQuestion`; `TestSetRoleHungMySQLCutAtFiveSeconds` (juga membuktikan driver menghormati konteks saat dial dan handshake; bila tidak, laporkan); `TestSetRolePinsUnreadableDuringQuestion`; `TestSetRoleFiveSecondEdges`. `go test ./internal/agent/drivers/mysql/... -run 'TestNoFalseT20|TestNoT20ForStoredOffOn|TestPinnedQuarantinedIsolates|TestFollowsOrLockedPerfSchema|TestHostNameUnknown|TestSetRole' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 2: Commit:** `fix(agent): small restart read-only and set-role fixes`.

### Task 23: Sisa: promote di panel

Tinjauan akhir panel inti M-1 sampai M-4; fix-wave re-review M-2; Task 20a
M-C; Task 20a r4 potongan 300 karakter; "buka kunci yang ditolak tidak
menulis baris log"; "kasus B1 tanpa test sendiri"; daftar "tidak dinilai"
agent butir `lockForPromote` "sudah dikunci"; fix-wave "menghapus master
lama yang mati membuat promote setengah jalan digantikan" (menyentuh hasil
yang tidak boleh terjadi: promote setengah jalan yang tidak bisa
dituntaskan).

**Files:**
- Modify: `internal/panel/orchestrator/controls.go:175-300` (`DeleteServer`, `DeleteUnquarantined`, `deletableLocked`); `internal/panel/web/handlers_servers.go:996` (`deleteServer`, teks penolakan)
- Modify: `internal/panel/orchestrator/resync.go:78,81`, `create_replica.go:159,162`, `runner.go:1015,1105,1130-1135` (urutan `refuseBusy`, baca ulang pekerjaan); `promote_sent.go:160-199` (status pekerjaan sebelum `mysql.status`; komentar `agentPromoteJobBound`); `promote_lockrecord.go:105-110,156-159`; `promote.go:608` (`lockRefused`), `:1846-1851`; `runner.go:1693,1700-1712` (`textCancelAfterSend`); `promote_unlock.go` (log penolakan, batas teks)
- Test: `orchestrator/promote_test.go`, `promote_sent_test.go`, `promote_unlock_test.go`

**Interfaces:**
- Produces:
  ```go
  // P44 (not in the spec): textCancelAfterSend.
  const textCancelAfterSend = "Pembatalan diminta sesudah panel mencatat perintah promote terkirim; promote tidak dibatalkan dari panel."
  const maxUnlockRefusal = 1200 // bytes of the agent's unlock refusal shown (was 300)

  // ErrPromoteUnfinished refuses deleting a server of a topology whose
  // promote job is sent or past the point of no return and not finished.
  var ErrPromoteUnfinished = errors.New("promote unfinished")
  // P61 (not in the spec): the delete refusal; %s is the job's id.
  const msgDeletePromoteUnfinished = `Server ini belum bisa dihapus: promote di topologinya (pekerjaan %s) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai promote selesai, lalu hapus server ini.`
  ```

Aturan: `refuseBusy` diperiksa sebelum T15b (M-1); `promoteSent` membaca
status pekerjaan agent sebelum `mysql.status` dan tidak pernah menganggap
`succeeded` sebagai selesai tanpa bukti (M-2); catatan kunci memerlukan
`v.ReceivedAt ≥ rec.Until` (M-3); pekerjaan dibaca ulang sesudah settle
(M-4); penolakan agent pada balapan pembatalan ditulis ke log pekerjaan; buka
kunci yang ditolak menulis satu baris log (teks T11 yang ada);
`maxUnlockRefusal` cukup untuk `candidateOwnText` terpanjang sehingga
perintah root terlihat; jawaban `lockForPromote` "sudah dikunci" mencatat
catatan kunci (tombol Buka kunci promote tetap ada).

Aturan hapus server (hanya bila langkah 1 membenarkan masalahnya):
`deletableLocked` menolak `ErrPromoteUnfinished` untuk setiap server
(master, master lama, kandidat, replika) di topologi yang punya pekerjaan
promote berstatus terkirim atau `PastPoint` dan belum selesai (bukan
`succeeded`, bukan digantikan); berlaku juga untuk `DeleteUnquarantined`.
Halaman server menampilkan P61 dengan id pekerjaan itu. Pekerjaan yang
belum terkirim tidak menahan penghapusan (ia tidak setengah jalan).

- [ ] **Step 1: Periksa dulu (hapus server).** Dari kode, tetapkan: (a) apa
  yang terjadi pada "Ulangi dari tahap ini" sebuah pekerjaan promote yang
  terkirim, dan yang sudah `PastPoint`, sesudah baris server master lamanya
  dihapus (`promoteSupersededBy`, `runner.go:1188-1240` `Superseded`,
  `refuseSuperseded`, langkah-langkah sisanya); (b) apa yang dilakukan
  karantina tertunda untuk server itu (`quarantine_retry.go`) sesudah
  barisnya hilang. Tulis temuannya di laporan task. **Aturan:** bila (a)
  menunjukkan Ulangi menjadi "digantikan" atau ditolak, pasang aturan hapus
  di atas; bila tidak, cukup test yang mengunci bahwa Ulangi tetap bisa
  menuntaskan. **Aturan berhenti:** bila promote yang sudah `PastPoint`
  tidak bisa selesai selama master lamanya mati untuk selamanya (ada
  langkah sisa yang butuh master lama), berhenti dan laporkan: itu masalah
  rancangan, bukan teks.
- [ ] **Step 2:** Test gagal: `TestDeleteServerRefusedWhilePromoteUnfinished` (terkirim, dan `PastPoint`; teks P61 utuh; juga `DeleteUnquarantined`); `TestDeleteServerAllowedForUnsentPromote`; `TestRetryFinishesAfterOldMasterDeadForGood` (`PastPoint`, master lama tidak pernah tersambung lagi → Ulangi menuntaskan); `TestRefuseBusyBeforeT15b`; `TestSentReadsJobStatusFirst`; `TestLockRecordNeedsReportAfterUntil`; `TestJobRereadAfterSettle`; `TestCancelRaceRefusalLogged`; `TestCancelAfterSendTextP44`; `TestUnlockRefusalShowsRootCommand` (teks agent terpanjang); `TestRefusedUnlockWritesJobLog`; `TestAlreadyLockedAnswerKeepsUnlockButton`; `TestSentNeverLeftOldAgent` (B1: "terkirim" tersimpan, perintah tidak pernah keluar, agent terlalu lama untuk melaporkan permintaan promote). `go test ./internal/panel/orchestrator/ -run 'TestRefuseBusyBefore|TestSentReads|TestLockRecordNeeds|TestJobReread|TestCancelRace|TestCancelAfterSend|TestUnlockRefusalShows|TestRefusedUnlockWrites|TestAlreadyLockedAnswer|TestSentNeverLeft|TestDeleteServer|TestRetryFinishesAfterOldMasterDead' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix(panel): small promote ordering, record and wording fixes; keep unfinished promotes finishable`.

### Task 24: Sisa: bangun ulang dan persetujuan

Task 22 bagian A M-1, M-2, M-3, M-5, "tidak diverifikasi: dua permintaan
akhir", re-review (tautan bangun ulang hilang sesudah promosi kedua; jawaban
karantina yang hilang; tidak ada test membatalkan saat menunggu
persetujuan); bawaan ledger "Ulangi/Setujui bangun ulang tidak pernah
meminta centang cadangan".

**Files:**
- Modify: `internal/panel/orchestrator/create_replica.go` (bangun ulang = `create_replica` dengan `RebuildOldMaster`; teks galat langkah, batal), `runner.go:654-662` (`JobAck`), `:999` (`Approve`), `:1078` (`Retry`), `approval.go:302-360` (`endApprovalAfter`); `internal/agent/drivers/mysql/snapshot.go` (akhir tertunda), `dropDatabases`; halaman server master karantina (`web/handlers_oldmaster.go`); dialog Ulangi/Setujui halaman pekerjaan (`web/handlers_jobs.go`)
- Test: `orchestrator/rebuild_test.go`, `drivers/mysql/snapshot_test.go`, `web/web_oldmaster_test.go`

**Interfaces:**
- Produces:
  ```go
  // The agent's deferred end removes the approval only when its id is the
  // one this copy started with (M-2).
  func endApprovalIfSame(id string) error

  // rebuildBeforeDestruction reports whether the failed rebuild attempt st
  // has not yet reached its first step that destroys data on the old
  // master (decided in step 1 from what jobState already records).
  func rebuildBeforeDestruction(j store.Job, st jobState) bool

  // P60 (not in the spec): endApprovalAfter when the live report says the
  // quarantine already ended; %s is the old master's name.
  const approvalQuarantineEndedText = `Agent server %s melaporkan karantinanya sudah diakhiri, tetapi jawaban itu tidak sampai ke panel; persetujuan root tidak diakhiri dari sini. Buka halaman server itu sebelum mengulang.`
  ```

Aturan: galat langkah sesudah `needs_local_approval` di tengah pekerjaan
tidak menyebut kode yang sudah dihapus permintaan akhir (teks dari agent
saja, tanpa kode) (M-1); `dropDatabases` mengakhiri persetujuan juga bila
ditolak lebih awal (M-3); permintaan akhir dikirim paling banyak sekali per
percobaan. **Timbang dulu (tautan bangun ulang):** bila tidak ada topologi
yang menyebut master lama, P14/T21 tidak boleh menyebut tombol yang tidak
ada: formulir bangun ulang ditawarkan dari halaman server karantina itu
sendiri. **Aturan berhenti:** bila itu butuh jalur baru di orchestrator
(bukan hanya tautan), laporkan.

Centang cadangan (bawaan ledger): "Ulangi" dan "Setujui" sebuah bangun
ulang meminta centang cadangan yang sama dengan saat memulai
(`JobAck.BackupAck`, baris cadangan gerbang dengan `NeedsAck`) selama
percobaan yang gagal belum mencapai langkah pertamanya yang membuang data di
master lama (`rebuildBeforeDestruction`); sesudah langkah itu tidak meminta
apa pun yang baru (menanyakan cadangan dari data yang sudah hilang akan
menyesatkan).

Jawaban karantina yang hilang (re-review): sebelum menulis T21/P14,
`endApprovalAfter` membaca laporan langsung server itu
(`monitor.Live`); bila pin perannya bukan lagi `quarantined`, ia menulis P60
saja dan tidak mengirim `mysql.endRebuildApproval`.

- [ ] **Step 1: Periksa dulu.** (a) Centang: dari `jobState`
  (`runner.go:1700-1760`: `RebuildCopyState`, `CurrentStep`, penanda langkah
  drop/salin) dan urutan langkah bangun ulang, tetapkan langkah pertama yang
  membuang data di master lama dan apakah keadaan pekerjaan sudah mencatat
  bahwa percobaan mencapainya; tulis bentuk `rebuildBeforeDestruction` di
  laporan. **Aturan berhenti:** bila membedakan "sebelum langkah pembuang
  pertama" butuh field protokol baru (agent harus melaporkannya), berhenti
  dan laporkan. (b) Karantina: pastikan laporan langsung membawa pin peran
  (`Snap.RolePin`) dan bahwa agent yang mengakhiri karantina mengubahnya;
  **aturan berhenti:** bila tidak, laporkan.
- [ ] **Step 2:** Test gagal: `TestRebuildRetryAsksBackupTickBeforeDestruction`; `TestRebuildApproveAsksBackupTickBeforeDestruction`; `TestRebuildRetryNoTickAfterDestruction`; `TestEndApprovalSkippedWhenQuarantineEnded` (P60 utuh, tanpa panggilan agent); `TestStepErrorAfterApprovalNoStaleCode`; `TestDeferredEndChecksApprovalID`; `TestDropRefusedEarlyEndsApproval`; `TestCancelTimeoutBoundsEndRequest`; `TestEndRequestSentOnce`; `TestCancelRebuildAwaitingApproval`; `TestRebuildLinkAfterSecondPromotion`. `go test ./internal/panel/orchestrator/ ./internal/panel/web/ ./internal/agent/drivers/mysql/ -run 'TestStepErrorAfterApproval|TestDeferredEndChecks|TestDropRefusedEarly|TestCancelTimeoutBounds|TestEndRequestSentOnce|TestCancelRebuildAwaiting|TestRebuildLinkAfter|TestRebuildRetry|TestRebuildApprove|TestEndApprovalSkipped' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix: end rebuild approvals once and only their own; ask the backup tick before a rebuild destroys data`.

### Task 25: Sisa: halaman web

Tinjauan akhir panel web M1, M3, M4, M5, M6.

**Files:**
- Modify: `web/templates/_confirm.html:20`; `internal/panel/web/audit_summary.go:~60-100`; `handlers_auth.go:103,135`; `handlers_confirm.go:329`; `handlers_servers.go:46-48` (`repairActiveText`)
- Test: `web/web_confirm_test.go`, `web/audit_summary_test.go`, `web/web_auth_test.go`, `web/web_settings_test.go`, `web/web_servers_test.go`

**Interfaces:**
- Produces:
  ```go
  // P34 (not in the spec): the light dialog's heading while the password
  // window is open (no password field); the heavy one keeps "Konfirmasi dengan kata sandi".
  const textConfirmHeadingWindow = "Konfirmasi tindakan"
  // P35 (not in the spec): audit detail key "window".
  //   {"window", "lewat jendela kata sandi", sumFlag}
  const deviceCookieRenewAfter = 30 * 24 * time.Hour
  ```

Aturan: judul dialog diisi lewat `x-text` dari keadaan jendela (M1); label
audit untuk `repair_token`, `connect_mysql`, `stop_replica`,
`telegram_settings` disalin dari label tombol di halamannya (M3; teksnya
dicantumkan di daftar teks oleh Task 26); cookie perangkat diterbitkan ulang
dengan id sama sesudah 30 hari (M4); simpan Telegram yang ditolak
merender formulir yang dikirim (M5); T3b menampilkan `02-01-2006 15:04`
bila batasnya bukan hari ini, seperti `quarantineAttemptText` (M6).

- [ ] **Step 1:** Test gagal: `TestLightDialogHeadingP34`; `TestAuditLabelsComplete` (setiap aksi dan kunci detail yang ditulis punya label); `TestDeviceCookieRenewedSameID`; `TestRefusedTelegramKeepsEdits`; `TestRepairActiveTextDate`. `go test ./internal/panel/web/ -run 'TestLightDialogHeading|TestAuditLabelsComplete|TestDeviceCookieRenewed|TestRefusedTelegram|TestRepairActiveTextDate' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Jalankan juga tes browser singkat: `go test -tags e2e_browser -run 'TestE2EBrowserLightConfirm|TestE2EBrowserConfirm' -timeout 20m ./internal/panel/` → PASS (judul dialog lewat `x-text`).
- [ ] **Step 2: Commit:** `fix(panel): small confirm dialog, audit, cookie and settings fixes`.

### Task 25b: Putaran teks

Teks yang hanya kurang tepat dari tinjauan bagian A, ditulis ulang supaya
benar di setiap keadaan tempat ia tampil dan hanya menyebut jalan keluar
yang ada di keadaan itu (aturan proyek; bukan keputusan pemilik). Pemilik
membaca hasilnya di "Teks baru untuk dibaca pemilik". Sumber: daftar "teks
yang kurang tepat" bagian A (T24/`reasonWritable`, T14 untuk kandidat
ON/OFF, T14u, `_status.html:34`, peringatan `replica_unlocked`, dialog buka
kunci, T20 OFF/ON), tinjauan akhir agent M-7, panel inti M-5, panel web M2,
re-review 4 O5, bunyi B1, fix-wave (T17; alasan penjaga "atau promote bisa
diulang"). Anak kalimat "atau ulangi promote ke kandidat itu" sudah dibuang
`0ac25cf`.

**Files:**
- Modify: `internal/panel/orchestrator/promote_sent.go:100-200,214-300` (vonis dan teks T14, T14u); `internal/panel/web/handlers_mysql.go:660-680` (`sentLockText`); `internal/panel/monitor/status.go:69-70,177` (`LockLost`), `alerts.go:181-190` (`replica_unlocked`), `:1085-1086` (`masterLockedAdvice`); `internal/panel/web/views_monitor.go:37,81`; `web/templates/_status.html:34`; `internal/panel/web/handlers_promote.go:53-55,549-550` (`reasonWritable`); `web/templates/master_detail.html:228,232`; `internal/panel/orchestrator/promote_unlock.go:90-94` (T17)
- Modify: `internal/agent/drivers/mysql/flags.go:92-104` (`divergedText`), `configure.go:211-214` (`errConfigureLocked`), `pins.go:191-194` (A1), `promote_lock.go:178-184` (`lockForPromote`), `:869-874` (alasan penjaga), `internal/agent/cli.go:365` (C2)
- Test: berkas test di samping tiap berkas di atas

**Interfaces:**
- Produces:
  ```go
  // promote_sent.go: a candidate read read_only ON, super_read_only OFF.
  const sentHalfLocked sentVerdict // new verdict, beside sentUnreadable
  const PromoteSentHalfLocked = "half_locked" // PromoteSentError.Code (P45)
  // monitor.Status gains: LockLostReadOnly bool // LockLost with read_only ON
  // monitor cannot import orchestrator: the Runner installs the check.
  func (m *Monitor) SetPromoteLocked(f func(serverID int64) bool) // true while LockRecords(serverID) is not empty
  ```

Aturan umum. Tiap teks: (1) baca tempat kodenya dan pastikan tabel keadaan
di bawah lengkap; keadaan yang tidak ada di tabel → tambah barisnya dan
tulis variannya dengan id berikutnya, ditandai di laporan; (2) tulis teks
persis seperti di sini; (3) satu test per teks yang membandingkan **string
utuh** di setiap keadaan tabelnya. **Aturan berhenti:** bila sebuah teks
tidak bisa dibuat benar tanpa mengubah perilaku (tombol, perintah, atau
keputusan agent), jangan mengarang perilaku: tinggalkan teks lama,
laporkan keadaan itu.

**TX1. T14 untuk kandidat `1 0`** (`promoteSentVerdict`, `:166-172`; Ulangi
pekerjaan promote terkirim, belum `PastPoint`):

| Bacaan kandidat | Teks (lalu ekor T14t/T14u seperti hari ini) |
|---|---|
| galat / tidak tersambung | T14 tetap |
| `read_only` ON, `super_read_only` OFF | P45 (vonis baru `sentHalfLocked`) |

P45: `Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, tekan "Kunci kembali" di halaman server kandidat, lalu tekan "Ulangi dari tahap ini" lagi.`
Periksa dulu bahwa "Kunci kembali" (`CanRelock`, `handlers_mysql.go:1338`)
tampil di halaman kandidat dalam keadaan ini; bila tidak: berhenti.
Test: `TestSentRetryHalfLockedCandidateP45`, `TestSentRetryUnreadableKeepsT14`.

**TX2. T14 di halaman master** (`sentLockText`, `handlers_mysql.go:670`;
dibuat tanpa membaca kandidat):

| Keadaan | Teks |
|---|---|
| promote terencana terkirim, catatan kunci berdiri (satu-satunya keadaan pemanggil) | P46 + spasi + T14t |

P46: `Promote ke kandidat %s sudah dikirim dan panel belum tahu hasilnya. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini": panel membaca kandidat lebih dulu.`
Test: `TestMasterPageSentLockTextP46`.

**TX3. T14u** (`sentTail`, `:290-293`; promote darurat, master lama
tersambung dan "Terkunci"):

| Keadaan master lama | Ekor |
|---|---|
| panel memegang catatan kunci promote terencana untuk master itu | T14u tetap |
| tanpa catatan kunci, pin perannya bukan `quarantined` | P47 |
| tanpa catatan kunci, pin `quarantined` | tanpa ekor (master lama dikarantina; tidak ada perintah root yang aman) |

P47: `Master lama %s sudah kembali dan masih baca-saja. Bila kandidat promote darurat ini tidak akan kembali, buka master lama itu di servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat promote darurat ini bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di servernya sendiri, atau host-nya mati.`
Bentuk ini mengikuti T14u (satu-satunya bentuk perintah root yang diizinkan
anti-tujuan). Test: `TestSentTailOldMasterVariants` (tiga baris).

**TX4. Kunci replika terlepas di kartu status** (`_status.html:34`):

| `read_only`, `super_read_only` | Teks |
|---|---|
| OFF, OFF | teks hari ini tetap |
| ON, OFF | P48 |

P48: `MySQL replika ini terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF): akun dengan hak SUPER bisa menulis ke sana, sehingga isinya bisa berbeda dari master.`
Test: `TestStatusLockLostVariants`.

**TX5. Peringatan `replica_unlocked`** (`alerts.go:187`): tabel sama dengan
TX4; OFF/OFF teks hari ini; ON/OFF P49. Pesan peringatan yang terbuka
diperbarui (`SetAlertMessage`) bila keadaannya berganti.

P49: `Kunci replika terlepas sebagian (read_only ON, super_read_only OFF); akun dengan hak SUPER bisa menulis langsung ke replika.`
Test: `TestReplicaUnlockedAlertVariants`.

**TX6. Alasan baris kandidat dan T24** (`handlers_promote.go:550`;
`promote_refuse.go:25`):

| Keadaan | Teks |
|---|---|
| terbaca sekarang, bukan kedua bendera ON (`Writable`) | `reasonWritable` tetap (benar: `super_read_only` mati di kedua kombinasi) |
| tidak menjawab, laporan terakhir bisa ditulis (`WritableSilent`) | P50 |
| T24 | tetap (benar di kedua kombinasi) |

P50: `Terakhir melaporkan bisa ditulis dan sekarang tidak menjawab; mungkin sudah menjadi master`
Test: `TestPromoteRowWritableReasons`.

**TX7. Buka kunci master** (`master_detail.html:228` paragraf, `:232`
`data-confirm-text`):

| Keadaan | Hasil |
|---|---|
| dikunci `lock-master` atau sebab lain | agent membuka |
| dikunci untuk promote | agent menolak dan menyebut pekerjaan promote (`f73d3fa`) |

P51 (paragraf): `Kunci hanya-baca (read_only dan super_read_only) di MySQL master ini dilepas bila agent master menerimanya. Bila master dikunci untuk promote, agent menolak dan menyebut jalan keluarnya.`
P52 (dialog): `Buka kunci master %s? Bila agent menerimanya, aplikasi bisa menulis lagi ke server ini.`
Test: `TestUnlockMasterDialogTexts`.

**TX8. Saran peringatan `master_locked`** (`alerts.go:1085`):

| Keadaan | Saran |
|---|---|
| panel memegang catatan kunci promote untuk master ini | P53 |
| tanpa catatan kunci | `masterLockedAdvice` tetap (kunci `lock-master`, atau kunci promote tanpa pekerjaan di panel: perintah root satu-satunya jalan) |

P53: `Master ini dikunci oleh promote: buka pekerjaan promote itu dan tekan "Buka kunci promote"; agent memeriksa kandidat lebih dulu.`
Test: `TestMasterLockedAdviceVariants`.

**TX9. `divergedText`** (`flags.go:92-104`):

| Keadaan | Kepala |
|---|---|
| master lama tidak terbaca | tetap |
| `gtid_executed` server ini sendiri tidak terbaca | P54 |
| keduanya terbaca | tetap |

P54: `gtid_executed server ini tidak bisa dibaca (%s), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di master lama %s`
Periksa dulu bahwa pemanggil tahu sisi mana yang gagal; bila tidak bisa
dibedakan tanpa mengubah alur: berhenti. Test: `TestDivergedTextVariants`.

**TX10. `errConfigureLocked`** (`configure.go:213`):

| Kunci di berkas | Teks |
|---|---|
| kunci promote | tetap |
| kunci `lock-master` | P55 |

P55: `server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Jalankan lagi sesudah kuncinya dibuka di server ini: sudo dbpanel agent unlock-master`
Periksa dulu bahwa `PromoteLock` membedakan kunci `lock-master`; bila
tidak: berhenti. Test: `TestConfigureLockedVariants`.

**TX11. A1** (`pins.go:193`): langkah 1 mendaftar setiap perintah yang
sampai ke A1.

| Perintah | Teks |
|---|---|
| bisa membuang atau menimpa data | A1 tetap |
| lainnya | P56 |

P56: `server ini dipin sebagai master; perintah %s ditolak karena hanya untuk server yang bukan master. Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini.`
Test: `TestMasterRefusalVariants` (satu kasus per perintah).

**TX12. C2** (`cli.go:365`):

| Peran asal | Teks |
|---|---|
| `master` | C2 tetap |
| `replica`, `unassigned` | P57 (`%s` = peran asal) |

P57: `Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role %s.`
Periksa dulu bahwa `set-role` dari `quarantined` ke peran asal melepas kunci
start dan meninggalkan server seperti semula; bila tidak: berhenti. Test:
`TestSetRoleToQuarantinedTexts`.

**TX13. `lockForPromote` dengan berkas kunci tak terbaca** (O5,
`promote_lock.go:184`; benar baik master sudah terkunci maupun belum):

P58: `kunci promosi tidak bisa dibaca, jadi kunci baru tidak dipasang: %v`
Test: `TestLockForPromoteUnreadableP58`.

**TX14. B1** (mengubah teks spek B1; ditempatkan Task 26 di README tiga
tempat dan Panduan): sesuai kode, Prasyarat dan kata sandi diminta lagi
hanya sebelum perintah promote dikirim; Ulangi pekerjaan terkirim membaca
kandidat tanpa gerbang. B1 baru:
`**Ulangi dari tahap ini** pada promote terencana yang gagal sebelum perintah promote dikirim ke kandidat membaca lagi daftar **Prasyarat** dan meminta kata sandi panel setiap kali, seperti saat memulainya; bila master masih terkunci oleh promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari tahap ini** dan **Setujui** pada pekerjaan yang langkah sisanya tidak membuang data (misalnya Buat replika sesudah salinannya jadi, atau promote yang perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu. "Langkah sisanya" berarti langkah yang belum dijalankan pekerjaan itu.`
Test: Task 26 (`guide_readme_test.go`) membandingkan string utuh.

**TX15. Alasan penjaga untuk kandidat `1 0`** (`promote_lock.go:873`):

| Waktu | Ekor |
|---|---|
| sebelum tenggat kunci | tetap (`…, atau promote bisa diulang`) |
| sesudah tenggat | P59 |

P59: `; sesudah itu master ini membuka kuncinya sendiri sekitar dua menit kemudian`
Periksa dulu bahwa Ulangi memang ditolak sesudah tenggat; bila tidak,
tidak ada varian. Periksa juga dari kode penjaga berapa lama sesudah kandidat
terbaca baca-saja kunci dibuka (jumlah pembacaan dan jeda di antaranya) dan
apa syarat lainnya: "sekitar dua menit" hanya dipakai bila itu nilai yang
terbaca dari konstanta penjaga dan tidak ada syarat lain yang bisa menahan
lebih lama; bila ada, kalimatnya menyebut syarat itu dan bukan angka, dan
variannya dicatat di laporan (temuan I-2 tinjauan akhir agent bagian A
adalah kalimat "dua menit" yang salah di tempat lain). Test:
`TestGuardKeptAppsLockedAfterDeadline`.

**TX16. T17** (mengubah teks spek T17, `promote_unlock.go:92`):

| Agent master sejak kunci | Teks |
|---|---|
| tidak di-restart | T17 tetap benar |
| di-restart | T17 menyebut syarat itu |

T17 baru: `Kunci master tidak bisa dibuka (%v). Pada tenggat kunci agent master membukanya sendiri bila kandidat masih replika, semua replika terbaca, dan agent master tidak di-restart sebelum tenggat itu; bila tidak, kunci dipertahankan. Tekan "Buka kunci promote" untuk mencoba lagi. Jangan Resync kandidat selama master masih terkunci.`
Periksa dulu bahwa agent yang di-restart memang tidak membuka sendiri pada
tenggat; bila ia membuka, T17 tetap dan tidak ada perubahan. Test:
`TestUnlockFailedTextT17`.

**T20 untuk tersimpan OFF/ON**: tidak ada teks baru. Agent tidak melaporkan
`restart_read_only` untuk kombinasi tersimpan yang terukur tetap bisa
ditulis sesudah restart (aturan Task 22, T19 M1 dan M2).

- [ ] **Step 1: Periksa dulu** setiap "Periksa dulu" di atas; tulis hasilnya di laporan; terapkan aturan berhenti.
- [ ] **Step 2:** Test gagal (nama di atas). `go test ./internal/panel/... ./internal/agent/... -run 'TestSentRetryHalfLocked|TestSentRetryUnreadableKeeps|TestMasterPageSentLock|TestSentTailOldMaster|TestStatusLockLost|TestReplicaUnlockedAlert|TestPromoteRowWritable|TestUnlockMasterDialog|TestMasterLockedAdvice|TestDivergedText|TestConfigureLocked|TestMasterRefusal|TestSetRoleToQuarantined|TestLockForPromoteUnreadable|TestGuardKeptAppsLocked|TestUnlockFailedText' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Jalankan juga tes browser singkat: `go test -tags e2e_browser -run 'TestE2EBrowserLightConfirm|TestE2EBrowserConfirm' -timeout 20m ./internal/panel/` → PASS (teks dialog TX7).
- [ ] **Step 3: Titik periksa gerbang** (pengendali, lihat Global Constraints).
- [ ] **Step 4: Commit:** `fix: word lock and promote texts truly in every state`.

---

## Task dari rancangan tambahan

Task D1 dan seterusnya disisipkan di sini dari
`docs/superpowers/specs/2026-12-06-rencana-5b-3b-tambahan-rancangan-design.md`
sesudah rancangan itu disetujui pemilik.

---

### Task 26: README dan Panduan, sekali; daftar teks

R-195 sisa, R-196 B5, sisa 5.10 (README "Keamanan", "Pembaruan", panduan 8
dan 3), 5.12 langkah 5, B7.

**Files:**
- Modify: `README.md` (termasuk `:3105`, `:3499`), `web/templates/panduan.html` (termasuk `:50`)
- Modify: rencana ini, bagian "Teks baru untuk dibaca pemilik"
- Test: `internal/panel/web/guide_readme_test.go`

Isi (setiap perintah dijalankan dulu pada mysqld coba; teks dikutip dari kode):
- B5 di README dua tempat dan Panduan: `mysql -e "SELECT EVENT_SCHEMA, EVENT_NAME FROM information_schema.EVENTS WHERE STATUS='ENABLED';"`.
- B7 di bagian unit agent, persis dari spek 5.11.
- R-195 sisa: arti "Setujui" di README tiga tempat dan Panduan; B1 diganti di semua tempatnya (README `:1844`, `:4816`, tempat ketiga yang ditempatkan bagian A, `panduan.html:90`) dengan B1 baru dari Task 25b (TX14), persis; `guide_readme_test.go` membandingkan string utuh.
- 5.12 langkah 5, persis: `Bila baris cadangan sebuah server menjadi merah dengan teks "berada di bawah direktori sistem" (T22b), pilih folder lain di halaman server itu. /usr/local tetap diterima.`
- README "Keamanan": baris Akun panel dan Versi agent; header (CSP, `Clear-Site-Data`), batas sambungan dan laju, `WriteTimeout`; spanduk T25; README menyebut `--http`.
- README "Pembaruan": langkah 1 dan daftar penolakannya lengkap.
- Panduan 8: Segarkan hanya untuk server yang punya tombolnya, lainnya Hubungkan; panduan 3 langkah 3.
- README "Ulangi promote": N-5 (keadaan 2 langkah 1 menunjuk paragraf host yang hidup lagi), N-6 (kandidat `1 0` dijawab T14); Minor-A (master baru yang login root lewat socket ditolak melihat C5; tidak menjanjikan "tidak pernah bertanya").
- Daftar teks: setiap teks operator yang baru, berubah atau hilang antara `0fa2d3d` dan akhir bagian B, dari string literal berkas yang berubah, dengan id.

- [ ] **Step 1:** Tulis; `go test ./internal/panel/web/ -run 'TestGuide|TestReadme' -count=1` → PASS.
- [ ] **Step 2: Commit:** `docs: README and guide for part B`.

### Task 27: Ujung ke ujung dan Chromium (CSP)

Spek 5.8 (tur Chromium), 5.13; Task 19 bagian A "tidak diverifikasi: dialog
Perbaiki di browser"; tinjauan panel web "Kunci kembali ditawarkan pada
kandidat `1 0`".

**Files:**
- Create: `internal/panel/e2e_browser_csp_test.go` (tag `e2e_browser`), `scripts/e2e_browser_csp.js`
- Modify: `internal/panel/e2e_browser_test.go`, `internal/panel/e2e_*_test.go`

**Interfaces:**
- Produces: `TestE2EBrowserCSPTour`, `TestE2EBrowserRepairDialog`, `TestE2EUnlockOfferedOnOneZeroCandidate`, `TestE2EAgentBusy`.

- [ ] **Step 1:** `TestE2EBrowserCSPTour`: mengunjungi setiap halaman (daftar dari router, ber-login dan publik) di Chromium dengan pendengar `securitypolicyviolation` dan `console` error → **0** pelanggaran; membuka setiap dialog konfirmasi sekali. `TestE2EBrowserRepairDialog`: dialog kata sandi berat kedua di satu halaman. `TestE2EUnlockOfferedOnOneZeroCandidate`. `TestE2EAgentBusy` (agent dengan 64 perintah menggantung → aksi panel menampilkan A2 berlabel, tidak "mungkin terkirim").
- [ ] **Step 2:** `go test -tags e2e_browser -run 'TestE2EBrowser' -timeout 20m ./internal/panel/` → PASS; `go test -run 'TestE2EUnlockOfferedOnOneZero|TestE2EAgentBusy' -timeout 10m ./internal/panel/` → PASS.
- [ ] **Step 3: Titik periksa gerbang terakhir** (pengendali): semua gerbang, `make test`, `make test-e2e`.
- [ ] **Step 4: Commit:** `test: browser tour under the new CSP and part B end-to-end checks`.

---

## Sesudah task terakhir

1. **Tinjauan seluruh cabang bagian B** atas rentang `0fa2d3d..HEAD`,
   dengan tiga peninjau seperti bagian A (keputusan R52): agent dan proto;
   inti panel (orchestrator, monitor, store); web panel, auth, templat dan
   dokumen. Satu gelombang perbaikan, lalu satu pemeriksaan ulang terbatas
   pada diff perbaikan itu.
2. **Audit keamanan sekali atas bagian A dan B**, menurut rencana bagian A
   "Sesudah Task 24" butir 3: tiga pemeriksa bersamaan, hanya membaca
   (`graphify query` lebih dulu): agent; panel; web menurut OWASP Top 10
   dengan bukti berkas dan baris dan tabel rute; header keamanan diperiksa
   dengan test. Yang wajib dijawab, selain daftar bagian A: apakah slot 64
   bisa dihabiskan panel untuk menahan penjaga atau laporan; apakah folder
   cadangan bisa menunjuk berkas sistem lewat symlink; apakah `WriteTimeout`
   yang dibuang membuka sambungan abadi; apakah ada teks agent yang masih
   tampil tanpa label; apakah kredensial replikasi pernah dikirim ke sebuah
   alamat sebelum TLS diperiksa terhadap nama yang tercatat; sisa bernama
   "alasan penjaga yang dipertahankan tidak tampil di panel" (arah aman:
   kunci tetap; pemberitahuan panel sendiri menuju "Buka kunci promote",
   yang penolakannya membawa alasan benar satu langkah kemudian; menampilkan
   alasan penjaga butuh kejadian baru); setiap keputusan K35-K60; butir "tidak dinilai"
   tinjauan akhir agent (panel yang dibobol mengunci lalu membuka;
   `setReadOnly` di luar `promoteMu`; replika terdaftar yang bisa ditulis
   tanpa uuid master; `lock-master` pada replika; jalan ulang darurat
   "replikasi tidak dikonfigurasi"; `settleOpenOnce` membunuh akunnya
   sendiri; `configure` memegang `promoteMu`; "Kunci kembali" di setiap
   keadaan); promote darurat sesudah titik tak kembali dengan dua kesalahan
   (Task 20a, "WEIGH FIRST" kedua) dicatat sebagai risiko bernama.
   **Keluaran:** dokumen di `docs/superpowers/security/`, temuan mulai
   **SEC-295**; inventaris
   (`docs/superpowers/security/2026-11-10-inventaris-risiko.md`): R-181
   sampai R-205 yang tertutup pindah ke "Sudah ditangani" dengan commit-nya,
   risiko baru mulai **R-206**. Temuan Kritis dan Tinggi diperbaiki dalam
   satu gelombang dan diperiksa ulang terbatas pada diff; Sedang ke bawah ke
   pemilik dengan saran; temuan yang hanya bisa ditutup dengan mengubah
   keputusan spek: berhenti dan tanyakan pemilik.
3. **Laporan untuk pemilik** (singkat, Indonesia): yang tertutup (R dan
   SEC), hasil tinjauan dan audit, setiap K yang menyimpang dari bunyi spek,
   setiap teks "tidak ada di spek", hasil ukur dan pemeriksaan (Task 2, 6, 9, 13, 16, 18,
   22, 23, 24, 25b), yang "tidak dijalankan", daftar "Dibawa ke pemilik" di bawah.
4. **Merge hanya atas persetujuan pemilik.** Bagian A dan B di-merge ke
   `main` bersama, sekali, sesudah audit.
5. **Nomor versi** saat merge adalah keputusan pemilik; rencana ini tidak
   memilihnya.

---

## Teks baru untuk dibaca pemilik

Teks spek dipakai persis (disalin dari spek 5.11); P… adalah teks rencana
ini, "tidak ada di spek". Task 26 melengkapi daftar ini dari kode:
setiap teks operator yang baru, berubah, atau hilang antara `0fa2d3d` dan
ujung bagian B, diambil dari string literal berkas yang
berubah dan dari template. Teks disalin dari kode; `%s`, `%v` dan `%d`
adalah nilai yang diisi saat teks ditampilkan, dan `%%` tampil sebagai `%`.
Id yang tidak dipakai: P77, P79, P84, P85. P59 tidak dipakai lagi
(diganti P102). P88 adalah id ledger untuk teks yang komentar kodenya
masih menyebut P82 (lihat P88).

**Panel**
- T22 (tolakan formulir folder cadangan, Task 5): `Folder di bawah direktori sistem (%s) tidak diterima sebagai folder cadangan. Pakai folder lain, misalnya /backup.`
- T22b (baris Prasyarat **Cadangan (backup)** dan kartu cadangan, Task 5): `Folder cadangan %s berada di bawah direktori sistem dan tidak lagi diterima. Pilih folder lain di halaman server.`
- T23 (Task 7): di kode hanya muncul di dalam P33; tidak ada baris yang menampilkan T23 sendiri. Teks spek: `belum diketahui: laporan terakhir server ini sudah lama (%s)`
- P33, tidak ada di spek (baris Prasyarat Jam, Ruang disk, performance_schema saat laporan terakhir sudah lama, Task 7): `%s di %s belum diketahui: laporan terakhir server ini sudah lama (%s).`
- T23b (baris Prasyarat pin master, Task 7): `Pin master belum terbaca dari laporan baru (laporan terakhir %s). Muat ulang halaman ini sebentar lagi.`
- T25 (spanduk di setiap halaman sesudah masuk, Task 10): `Berkas kata sandi awal masih ada di host panel. Sesudah kata sandi itu Anda simpan di tempat aman, hapus berkasnya: sudo rm %s`
- T28 (hak yang kurang yang tidak bisa dibaca panel, Task 14): `Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini.`
- T29 (halaman promote darurat tanpa replika, Task 16): `Master ini belum punya replika, jadi tidak ada yang bisa dipromosikan: pulihkan master ini.`
- P34, tidak ada di spek (judul dialog tindakan ringan selama tidak meminta kata sandi, Task 25): `Konfirmasi tindakan`
- P35, tidak ada di spek (label rincian audit, Task 25): `lewat jendela kata sandi`. Label aksi konfirmasi di ringkasan audit, disalin dari tombolnya: `Pasang ulang agent`, `Hubungkan MySQL`, `Stop replika`, `Simpan pengaturan`.
- P36, tidak ada di spek (log pekerjaan, Task 12): `Log pekerjaan ini dibatasi %d baris per menit; %d baris dilewati.`
- P37, tidak ada di spek (kejadian status server, Task 12): `Sambungan agent putus-sambung terlalu sering; perubahan berikutnya sampai pukul %s tidak dicatat satu per satu.`
- P38, tidak ada di spek (label aksi audit, Task 11): `Baca inventaris otomatis`
- P39, tidak ada di spek (jawaban 429 rute agent, Task 11): `Terlalu banyak permintaan dari alamat ini; coba lagi dalam satu menit.`
- P41, tidak ada di spek (perbaikan baris Prasyarat **Akun panel**, Task 18; menggantikan `Klik %s di kartu MySQL halaman server itu, lalu muat ulang halaman ini.`): `Klik %s di kartu MySQL halaman server %s, lalu muat ulang halaman ini.`
- P44, tidak ada di spek (log pekerjaan promote saat Batalkan datang sesudah perintah terkirim, Task 23; menggantikan `pembatalan datang sesudah perintah promote dikirim ke kandidat; promote tidak dibatalkan`): `Pembatalan diminta sesudah panel mencatat perintah promote terkirim; promote tidak dibatalkan dari panel.`
- P45, tidak ada di spek (Ulangi promote terkirim, kandidat terbaca `read_only ON, super_read_only OFF`, Task 25b; diikuti T14t/T14u): `Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, tekan "Kunci kembali" di halaman server kandidat, lalu tekan "Ulangi dari tahap ini" lagi.`
- P46, tidak ada di spek (halaman master, kepala tolakan buka kunci selagi promote terkirim, Task 25b; diikuti T14t): `Promote ke kandidat %s sudah dikirim dan panel belum tahu hasilnya. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini": panel membaca kandidat lebih dulu.`
- P47, tidak ada di spek (ekor T14u tanpa catatan kunci terencana, Task 25b): `Master lama %s sudah kembali dan masih baca-saja. Bila kandidat promote darurat ini tidak akan kembali, buka master lama itu di servernya: sudo dbpanel agent unlock-master. Jalankan itu hanya sesudah Anda memastikan kandidat promote darurat ini bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di servernya sendiri, atau host-nya mati.`
- P48, tidak ada di spek (kartu status replika, `read_only ON, super_read_only OFF`, Task 25b): `MySQL replika ini terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF): akun dengan hak SUPER bisa menulis ke sana, sehingga isinya bisa berbeda dari master.`
- P49, tidak ada di spek (peringatan `replica_unlocked`, `read_only ON, super_read_only OFF`, Task 25b): `Kunci replika terlepas sebagian (read_only ON, super_read_only OFF); akun dengan hak SUPER bisa menulis langsung ke replika.`
- P50, tidak ada di spek (alasan baris kandidat di halaman promote yang terakhir bisa ditulis dan kini tidak menjawab, Task 25b): `Terakhir melaporkan bisa ditulis dan sekarang tidak menjawab; mungkin sudah menjadi master`
- P51, tidak ada di spek (paragraf **Buka kunci master** di halaman master, Task 25b; menggantikan `Kunci hanya-baca (read_only dan super_read_only) di MySQL master ini dilepas, sehingga aplikasi bisa menulis lagi.`): `Kunci hanya-baca (read_only dan super_read_only) di MySQL master ini dilepas bila agent master menerimanya. Bila master dikunci untuk promote, agent menolak dan menyebut jalan keluarnya.`
- P52, tidak ada di spek (dialog **Ya, buka kunci**, Task 25b; menggantikan `Buka kunci master %s: aplikasi bisa menulis lagi ke server ini.`): `Buka kunci master %s? Bila agent menerimanya, aplikasi bisa menulis lagi ke server ini.`
- P53, tidak ada di spek (saran peringatan `master_locked` bila ada catatan kunci promote, Task 25b): `Master ini dikunci oleh promote: buka pekerjaan promote itu dan tekan "Buka kunci promote"; agent memeriksa kandidat lebih dulu.`
- P60, tidak ada di spek (log pekerjaan bangun ulang, Task 24): `Agent server %s melaporkan karantinanya sudah diakhiri, tetapi jawaban itu tidak sampai ke panel; persetujuan root tidak diakhiri dari sini. Buka halaman server itu sebelum mengulang.`
  - Untuk pemilik: P60 menyebut satu sebab ("jawaban itu tidak sampai ke panel"). Sebab itu tidak benar bila karantina diakhiri root dengan `set-role` di server itu; mohon nilai apakah kata-katanya perlu diubah.
- P61, tidak ada di spek (tolakan **Hapus server** selagi promote di topologinya terkirim dan belum tuntas, Task 23): `Server ini belum bisa dihapus: promote di topologinya (pekerjaan %s) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai promote selesai, lalu hapus server ini.`
- P66, tidak ada di spek (tolakan nama pengguna `agent` saat membuat pengguna panel, Task 11): `Nama pengguna itu dipakai sistem; pilih nama lain.`
- P67, tidak ada di spek (kartu cadangan halaman server selagi laporan agent tidak baru, Task 5): `Keadaan folder belum diketahui: belum ada laporan baru dari agent.`
- P69, tidak ada di spek (tolakan pekerjaan bila tidak satu pun hak yang kurang bisa dibaca panel, Task 14): `akun MySQL admin kurang hak. Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini.`
- P70, tidak ada di spek (tolakan yang sama bila sebagian bisa dibaca; `%s` pertama adalah P69, kedua daftar GRANT, Task 14): `%s Sebelum itu, jalankan GRANT berikut di server ini: %s`
- P71, tidak ada di spek (spanduk halaman server bila tidak satu pun hak bisa dibaca, Task 14): `Akun admin MySQL ini kurang hak. Agent melaporkan hak yang kurang dalam bentuk yang tidak dikenal panel, jadi perintahnya tidak ditampilkan. Klik Segarkan; bila tetap begini, perbarui agent server ini.`
- P72, tidak ada di spek (halaman server, tolakan pekerjaan, dan log Buat replika, bila nama akun admin MySQL tidak mau dikutip panel, Task 14). Kepala: `Panel tidak menampilkan perintah GRANT karena nama akun admin MySQL %s kosong, terlalu panjang, atau memuat karakter yang tidak biasa.` Lalu salah satu: ` Berikan sendiri hak ON *.* berikut di sesi MySQL sebagai root: %s. Atau klik Hubungkan ulang di halaman %s dan pakai akun yang namanya hanya huruf, angka, garis bawah, titik dan tanda hubung.` atau ` Hak yang kurang tidak bisa dibaca panel: berikan sendiri hak yang diperiksa panel (daftarnya di README, bagian Hubungkan MySQL) di sesi MySQL sebagai root, atau klik Hubungkan ulang di halaman %s dan pakai akun yang namanya hanya huruf, angka, garis bawah, titik dan tanda hubung.` Daftar haknya memakai ` dengan WITH GRANT OPTION` dan `GRANT OPTION untuk hak statis (GRANT USAGE ON *.* … WITH GRANT OPTION)`.
- P73, tidak ada di spek (log Buat replika saat akun dump mendapat RELOAD, Task 14): `Akun dump sementara mendapat RELOAD (yang juga membolehkan RESET MASTER), bukan FLUSH_TABLES, karena akun admin MySQL master tidak bisa memberikan FLUSH_TABLES. Jalankan di master sebagai root: %s`
- P74, tidak ada di spek (log yang sama bila peringatan agent tidak cocok dengan akun master yang tercatat; didahului kalimat pertama P73, Task 14): `Panel tidak bisa mencocokkan peringatan ini dengan akun admin MySQL master yang tercatat, jadi perintahnya tidak ditampilkan. Buka halaman server master dan klik Segarkan; hak yang kurang lalu tampil di sana.`
- P75, tidak ada di spek (pesan peringatan `report_too_large`, Task 13): `Laporan kesehatan berkala dari server ini tidak diterima panel karena terlalu besar (diukur oleh panel atau dilaporkan oleh agent), jadi status server ini di panel tidak diperbarui dengan sendirinya. Status masih bisa diperbarui saat panel meminta laporan, misalnya ketika agent tersambung ke panel atau ketika pemeriksaan diminta dari halaman server ini. Penyebab yang biasa: daftar GTID MySQL di server ini sangat panjang.`
- P78, tidak ada di spek (label rincian di ringkasan audit, Task 25): `host sumber lama`, `port sumber lama`, `alamat agent`, `mengganti agent lama`, `versi agent`, `arsitektur`, `nomor sertifikat agent`, `hanya kosongkan`, `cadangan sudah dipastikan`, `master lama dipastikan mati`, `laporan terakhir master`, `laporan master diterima`, `baris merah dilewati`, `lanjutan promote`, `persetujuan di server`, `umur persetujuan (detik)`, `folder cadangan`, `folder cadangan lama`, `batas umur cadangan`, `batas umur cadangan lama`, `ditandai` (kata yang sudah ada), `ukuran (byte)`, `terkirim (byte)`.
  - Untuk pemilik (Task 25 M2): nilai `baris merah dilewati` adalah kode baris gerbang (kunci baris daftar Prasyarat), bukan kata-kata; mohon nilai apakah kode itu boleh tampil di Audit.
- P80, tidak ada di spek (label jenis peringatan di halaman Peringatan, Task 13): `Laporan kesehatan terlalu besar`
- P81, tidak ada di spek (nama jenis peringatan di pesan Telegram, Task 13): `laporan kesehatan terlalu besar`
- P86, tidak ada di spek (tolakan **Lepas replika** untuk kandidat promote terkirim yang belum tuntas, Task 23): `Replika ini belum bisa dilepas: ia kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan melepasnya sekarang membuat promote itu tidak bisa diselesaikan. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
- P87, tidak ada di spek (tolakan **Hapus server** untuk kandidat yang sama, Task 23): `Server ini belum bisa dihapus: ia kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.`
- P88, tidak ada di spek (peringatan di atas halaman Pengaturan bila simpan Telegram yang membawa token ditolak, Task 25; komentar kode `msgTokenNotKept` masih menyebutnya P82): `Konfirmasi tidak berlaku. Token bot yang Anda ketik tidak disimpan dan tidak ditampilkan lagi: ketik ulang token itu, lalu tekan Simpan pengaturan. Bila kolom token dibiarkan kosong, token bot tidak berubah.`
- P92, tidak ada di spek (log pekerjaan promote terencana yang gagal dengan kandidat setengah terkunci, Task 25b): `Kandidat terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya; kunci master tidak dibuka. Tekan Ulangi untuk melanjutkan promote.`
- P93, tidak ada di spek (halaman master, tolakan buka kunci sesudah kandidat menerima tulisan sebagai master baru, Task 25b): `Kandidat %s sudah menerima tulisan sebagai master baru, tetapi pekerjaan promote-nya belum selesai. Buka pekerjaan promote-nya dan tekan "Ulangi dari tahap ini" untuk menyelesaikannya.`
- P94, tidak ada di spek (kartu status replika, `read_only OFF, super_read_only ON`, Task 25b): `MySQL replika ini tidak terkunci hanya-baca (read_only OFF, super_read_only ON): aplikasi bisa menulis ke sana, sehingga isinya bisa berbeda dari master.`
- P95, tidak ada di spek (peringatan `replica_unlocked`, `read_only OFF, super_read_only ON`, Task 25b): `Kunci replika terlepas (read_only OFF, super_read_only ON); aplikasi bisa menulis langsung ke replika.`
- P96, tidak ada di spek (alasan baris replika di halaman promote yang melaporkan `read_only` mati, Task 25b): `Bisa ditulis (read_only mati); mungkin sudah menjadi master`
- P97, tidak ada di spek (tolakan promote karena replika lain melaporkan `read_only` mati, Task 25b): `Replika %s melaporkan bisa ditulis (read_only mati), jadi mungkin sudah menjadi master; promote ditolak, juga promote darurat. Bila %s memang bukan master (misalnya dibuka dengan tangan untuk perbaikan): kunci lagi di halaman replikanya, atau lepas dengan Lepas replika, lalu buka halaman ini lagi. Bila aplikasi sudah menulis ke %s: jangan promote; periksa server itu dulu.`
- T17, mengubah teks spek T17, bentuk P98 (log pekerjaan bila **Buka kunci promote** gagal, Task 25b, ruling R106; menggantikan `Kunci master tidak bisa dibuka (%v). Pada tenggat kunci agent master membukanya sendiri bila kandidat masih replika dan semua replika terbaca; bila tidak, kunci dipertahankan. Tekan "Buka kunci promote" untuk mencoba lagi. Jangan Resync kandidat selama master masih terkunci.`): `Kunci master tidak bisa dibuka (%v). Pada tenggat kunci agent master membukanya sendiri hanya bila ia bisa memastikan kandidat masih replika tanpa tulisan sendiri dan semua replika terbaca, dan agent master tidak di-restart sebelum tenggat itu; bila tidak, kunci dipertahankan. Tekan "Buka kunci promote" untuk mencoba lagi. Jangan Resync kandidat selama master masih terkunci.`
- P12b, teks lama yang kini juga dipakai di tengah pekerjaan bangun ulang bila kode persetujuan hilang bersama permintaannya (Task 24, M-1): `Server %s dikarantina (quarantined): langkah ini butuh persetujuan di server itu. Buka form Bangun ulang sebagai replika, klik Periksa lagi, jalankan perintah yang ditampilkan di server itu, lalu klik Ulangi.`
- Nilai, bukan teks baru: T3b menampilkan tanggal bila bukan hari ini (Task 25); pin yang tidak dikenal panel tampil `tidak dikenal`, tanpa nilai dari agent (Task 14; menggantikan `tidak dikenal (` diikuti nilai agent).
  - Untuk pemilik (Task 25 M4): T3b dengan tanggal terbaca "sampai pukul 08-12-2026 00:30", sama seperti baris karantina "terakhir dicoba pukul 02-11-2026 10:00"; mohon nilai apakah "pukul" diikuti tanggal bisa diterima.

**Agent**
- A2 (jawaban sibuk, Task 3): `agent sedang sibuk (terlalu banyak perintah berjalan); coba lagi sebentar`
- A3 (daftar database bangun ulang, Task 15): `… dan %d database lain dengan nama tidak biasa; lihat dengan: sudo mysql -e 'SHOW DATABASES'`
- P40, tidak ada di spek (teks yang sudah ada, kini ber-id, Task 22): `(nama host tidak diketahui)`
- P42, tidak ada di spek (tolakan `mysql.configure` di server yang dipin master bila berkas kunci promosi tidak bisa dibaca, Task 20a; di server dengan pin lain teks lama `kunci promosi tidak bisa dibaca (%w); plugin clone tidak dipasang supaya server tetap tidak bisa ditulis` tetap dipakai): `kunci promosi tidak bisa dibaca (%v); plugin clone tidak dipasang dan keadaan baca-saja server ini tidak diubah. Bila tidak ada promote yang sedang berjalan, buka di server ini: sudo dbpanel agent unlock-master`
- P43, tidak ada di spek (ekor log promote darurat bila replikasi tidak berjalan saat promote dimulai, Task 21; bila berjalan, ekor lama `jadi replikasi dijalankan kembali seperti sebelum promote` tetap dipakai): `jadi replikasi dijalankan kembali`
- P54, tidak ada di spek (kepala `divergedText` bila gtid_executed server ini sendiri tidak terbaca, Task 25b; menggantikan `gtid_executed server ini tidak bisa dibaca: ` di dalam kepala lama): `gtid_executed server ini tidak bisa dibaca (%s), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di master lama %s`
- P55, tidak ada di spek (`errConfigureCLILocked`, tolakan `mysql.configure` di server yang dipin `master` atau tanpa peran (`unassigned`) selagi kunci `lock-master` berdiri, Task 25b): `server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Jalankan lagi sesudah kuncinya dibuka di server ini: sudo dbpanel agent unlock-master`
- P56, tidak ada di spek (varian A1 untuk perintah yang tidak membuang data, Task 25b): `server ini dipin sebagai master; perintah %s ditolak karena hanya untuk server yang bukan master. Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini.`
- P57, tidak ada di spek (pertanyaan `set-role quarantined` dari peran `replica`; dari `master` atau `unassigned` tetap C2, Task 25b): `Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role %s.`
- P58, tidak ada di spek (`lockForPromote` bila berkas kunci tidak terbaca, Task 25b; menggantikan `kunci promosi tidak bisa dibaca, master tidak dikunci: %v`): `kunci promosi tidak bisa dibaca, jadi kunci baru tidak dipasang: %v`
- P64, tidak ada di spek (`dbpanel agent pair` saat panel menjawab 429; skrip pemasangan lalu berhenti dengan kode 3, Task 11): `Panel menolak karena terlalu banyak permintaan dari alamat ini. Tunggu satu menit, lalu jalankan lagi perintah ini.`
- P68, tidak ada di spek (daftar database bangun ulang bila semua namanya tidak biasa, Task 15): `%d database dengan nama tidak biasa; lihat dengan: sudo mysql -e 'SHOW DATABASES'`
- P76, tidak ada di spek (jawaban `monitor.configure` dan `monitor.snapshot` bila laporan melebihi batas satu pesan; `%d` adalah 1, Task 13): `laporan kesehatan lebih besar dari batas satu pesan yang bisa diterima panel (%d MiB); laporan tidak dikirim`
- P82, tidak ada di spek (pertanyaan `unlock-master` bila berkas kunci promosi tidak terbaca, Task 20a): `Kunci promosi di server ini tidak bisa dibaca (%v); kunci itu mungkin dipasang untuk promote ke server lain. Perintah ini membuka MySQL server ini untuk ditulis dan menghapus berkas kunci itu tanpa memeriksa kandidat atau replika mana pun; bila salah satunya sudah menjadi master, Anda akan punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: `
- P83, tidak ada di spek (baris `unlock-master --ya` untuk keadaan yang sama, Task 20a): `Perhatian: kunci promosi di server ini tidak bisa dibaca (%v); MySQL dibuka untuk ditulis tanpa memeriksa kandidat atau replika mana pun. Bila salah satunya sudah menjadi master, kini ada dua master yang bisa ditulis.`
- P89, tidak ada di spek (ekor galat `lockForPromote` bila kunci pertama gagal, Task 20b): `%w; master mungkin sudah dikunci, jadi kunci promosi dibiarkan berdiri`
- P90, tidak ada di spek (sebab di log pekerjaan promote darurat bila master lama menjawab lagi sebelum tulis dibuka, Task 21; teks tolakan lengkap `oldMasterAlive` tidak berubah): `master lama %s masih hidup: MySQL-nya menjawab dari replika ini (terkunci atau tidak), jadi ini bukan keadaan darurat`
- P91, tidak ada di spek (alasan penjaga kunci dan tolakan `mysql.unlockPromote` bila gtid_executed kandidat kosong atau tanpa GTID, Task 21). Dengan `%s` terakhir `dipertahankan`: `gtid_executed kandidat %s (dibaca di %s) kosong atau tidak memuat GTID, jadi tidak bisa dipastikan bahwa kandidat itu tidak memuat transaksi yang tidak ada di master ini; kunci master ini dipertahankan. Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk pada pekerjaan itu dulu. Hubungi administrator MySQL. Administrator membuka master ini dengan menjalankan sudo dbpanel agent unlock-master di server master ini, hanya sesudah memastikan kandidat itu tidak memuat transaksi yang tidak ada di master ini dan kandidat itu bukan master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri`. Dengan `tidak dibuka`: kalimat yang sama tanpa kalimat "Bila halaman Pekerjaan …".
- P99, tidak ada di spek (kepala `divergedText` bila gtid_executed master lama terbaca tetapi tidak bisa dibandingkan, Task 25b; menggantikan, untuk keadaan ini, `master lama %s tidak bisa dibaca (%s), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di sana`): `gtid_executed master lama %s terbaca, tetapi tidak bisa dibandingkan dengan gtid_executed server ini (%s), jadi tidak bisa dipastikan apakah server ini memuat tulisan yang tidak ada di master lama itu`
- P100, tidak ada di spek (tolakan `mysql.configure` selagi kunci `lock-master` berdiri di server yang dipin `replica` atau `quarantined`, Task 25b): `server ini dikunci dengan lock-master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Kunci ini tidak bisa dibuka dengan sudo dbpanel agent unlock-master di server ini; hubungi administrator MySQL`
- P101, tidak ada di spek (tolakan perintah akun di server yang dipin master untuk akun yang tidak dibuat atau dihapus agent di sana, Task 25b): `server ini dipin sebagai master; perintah %s ditolak untuk akun ini: di master agent hanya membuat akun replikasi dbpanel_repl@'%' dan akun dump per pekerjaan dari satu alamat IP, dan hanya menghapus akun dump per pekerjaan. Jangan ubah peran server ini kecuali server lain sudah menjadi master dan aplikasi tidak lagi memakai server ini.`
- P102, tidak ada di spek (ekor alasan penjaga kunci untuk kandidat yang terkunci hanya untuk aplikasi, Task 25b; menggantikan `; sesudah itu master ini membuka kuncinya sendiri sekitar dua menit kemudian, atau promote bisa diulang`, dan menggantikan P59 rencana ini yang tidak dipakai): `; sesudah itu master ini membuka kuncinya sendiri bila kandidat itu terbaca terkunci penuh pada dua pemeriksaan berturut-turut, gtid_executed-nya memuat GTID dan tidak memuat transaksi yang tidak ada di master ini, setiap replika yang terbaca saat kunci dipasang terbaca lagi dan terkunci penuh, dan agent master ini tidak dimulai ulang sejak kunci dipasang. Bila halaman Pekerjaan menampilkan promote ke kandidat itu yang masih menunggu jawaban, ikuti petunjuk pada pekerjaan itu dulu`

**README dan Panduan (Task 26)**
- B1, mengubah teks spek B1 (bentuk TX14; README tiga kali, Panduan sekali): `**Ulangi dari tahap ini** pada promote terencana yang gagal sebelum perintah promote dikirim ke kandidat membaca lagi daftar **Prasyarat** dan meminta kata sandi panel setiap kali, seperti saat memulainya; bila master masih terkunci oleh promote itu, tekan **Buka kunci promote** dulu. **Ulangi dari tahap ini** dan **Setujui** pada pekerjaan yang langkah sisanya tidak membuang data (misalnya Buat replika sesudah salinannya jadi, atau promote yang perintahnya sudah dikirim ke kandidat) tidak menilai lagi daftar itu. "Langkah sisanya" berarti langkah yang belum dijalankan pekerjaan itu.`
- B5 (README dua kali, Panduan sekali): `mysql -e "SELECT EVENT_SCHEMA, EVENT_NAME FROM information_schema.EVENTS WHERE STATUS='ENABLED';"`
- B7 (README, Keamanan): `Unit agent tidak memasang MemoryMax. Di server yang MySQL-nya dinyalakan agent sendiri (mysqld_safe atau skrip init), mysqld berada di cgroup unit agent, dan batas itu bisa membuat kernel membunuh MySQL. Agent membatasi jumlah perintah panel yang berjalan sekaligus (64).`
- Langkah pembaruan 5 (5.12; README, "Sesudah memperbarui ke versi Rencana 5b-3 bagian B", langkah 2): `Bila baris cadangan sebuah server menjadi merah dengan teks "berada di bawah direktori sistem" (T22b), pilih folder lain di halaman server itu. /usr/local tetap diterima.`
- P62, tidak ada di spek (README, Menjalankan test, Task 2): `make test       # go vet, semua test (batas waktu 120 menit), dan pemeriksaan skrip instalasi`
- P63, tidak ada di spek (README, baris yang sama, Task 2): `bash scripts/test_driver.sh -short   # hanya paket driver MySQL: tiga proses go test sekaligus, log tiap proses di direktori yang dicetak`
- P65, tidak ada di spek (README dan panduan kesebelas "Pemasangan agent berhenti", Task 11): `Bila perintah pemasangan agent berhenti dengan "error: 429", panel sedang membatasi permintaan dari alamat itu. Tunggu satu menit, lalu jalankan lagi.`

**Tanpa id**
- Dihapus dari halaman master (Task 16, commit `6e77710`): lencana `mode darurat` dan `mode terencana`, dan dua paragraf `Promote darurat: master tidak terjangkau atau MySQL-nya tidak menjawab, jadi replika terpilih dijadikan master dengan transaksi yang sudah diterimanya.` dan `Promote terencana: master hidup, jadi panel mengunci master, menunggu replika terpilih menerapkan semua transaksinya, lalu menjadikannya master baru.`
- Dihapus dari setiap halaman: baris kaki `dbpanel <versi>` (versi panel tetap tampil di kepala halaman).
- Dipakai di tempat baru, kata-katanya tidak berubah: centang `Saya sudah memastikan ada cadangan (backup) terbaru` kini juga di samping **Ulangi dari tahap ini** dan **Setujui** pekerjaan bangun ulang sebelum data master lama mulai dihapus (Task 24); judul `Konfirmasi dengan kata sandi` tetap untuk dialog lain; teks kartu status `MySQL replika ini tidak lagi terkunci hanya-baca (super_read_only mati), sehingga aplikasi bisa menulis ke sana dan isinya bisa berbeda dari master.` kini dipakai hanya bila kedua kunci mati.
- Teks tolakan `oldMasterAlive` tidak berubah; kalimat pertamanya kini juga dipakai sendiri sebagai P90.

---

## Dibawa ke pemilik

R42, R46 dan R47 sudah ada pada pemilik. Butir lainnya diputuskan oleh
aturan proyek dan direncanakan di atas; teks barunya ada di "Teks baru untuk
dibaca pemilik". Butir baru dari pengerjaan bagian B:

- **Promote yang kandidatnya hilang untuk selamanya** (keputusan R99; sisa
  keadaan di laporan Task 23): belum ada tombol di panel untuk
  menuntaskannya. Master dibuka lewat langkah root yang ditulis README;
  promote tetap "selesai sebagian" dan promote baru di topologi itu ditolak.
  README mengatakannya terus terang dan menutup dengan "Hubungi pengembang
  dbpanel": pemilik menentukan siapa yang dihubungi. Jalan keluarnya masuk
  rancangan tambahan.
- **Master lama yang ditinggalkan promosi kedua** (keputusan R101) tidak
  bisa dibangun ulang dari panel; jalan keluar hari ini: hapus dari panel
  lalu tambahkan lagi.
- **`set-role quarantined` dari server tanpa peran**: kalimat pembatalannya
  hanya benar sebagian (server kembali bisa ditulis tetapi tetap dipin
  master). Urutan pembatalan yang benar diukur dulu di gelombang perbaikan
  akhir.

## Tidak dikerjakan

- R45 butir 3 (penjaga tidak membandingkan GTID replika terdaftar):
  diputuskan R45, tidak dibangun.
- Task 20 M3 (penolakan `configure` berpacu dengan `lock-master`): celah
  setiap lift yang sudah ada, hanya akun kelas SUPER.
- MySQL selain 8.0.46 (Task 19 "tidak diverifikasi"; PROCESSLIST 8.4/9.x):
  Global Constraints hanya 8.0.46.
- Task 24 bagian A M-9 (laporan Step 4 hanya agregat): laporan, bukan kode.
- Rig zombie (fix-wave): sudah dikerjakan `509a7ca`.
- Penolakan kunci promote agent (`pins.go`) yang dulu menyebut
  `unlock-master` selagi promote terencana berjalan (Task 19 bagian A, WF):
  sudah dikerjakan `f73d3fa` (penolakan kini menunjuk pekerjaan promote;
  kunci `lock-master` tetap menyebut perintah root).
- Penolakan buka kunci untuk kandidat `1 0` yang diakhiri "… atau ulangi
  promote ke kandidat itu" (Task 24 bagian A, WF): sudah dikerjakan
  `0ac25cf` (anak kalimat dibuang; tidak ada lagi di kode).
- Alasan penjaga yang dipertahankan tidak tampil di panel (Task 20a r4) dan
  galat perbandingan GTID tiap putaran tanpa kejadian tersimpan (Task 20a
  M3): arah aman (kunci tetap); pemberitahuan panel sendiri menuju "Buka
  kunci promote", yang penolakannya membawa alasan benar satu langkah
  kemudian; menampilkan alasan penjaga butuh kejadian baru. Dicatat sebagai
  sisa bernama di daftar wajib audit.
- Promote darurat sesudah titik tak kembali dengan dua kesalahan (WEIGH
  FIRST kedua), dan butir "tidak dinilai" tinjauan akhir agent yang bukan
  bug terbukti: dinilai audit sebagai butir wajib ("Sesudah task terakhir"
  butir 2), bukan task.

---

## Tabel sisa

Setiap butir sisa bagian A dengan tempatnya: Task N, **Tidak** (Tidak
dikerjakan, termasuk yang sudah dikerjakan di cabang), **audit** (daftar wajib
dijawab audit), **Tambahan** (rancangan tambahan, K56).

| Sumber | Butir | Tempat |
|---|---|---|
| deferred-minors Task 20a | M1 (WF) master in fact | Task 20b |
| | M3 galat GTID tiap putaran | Tidak (sisa bernama audit) |
| | M5 set kosong | Task 21 |
| | M-A urutan `lockedVerdict` | Task 21 |
| | M-C komentar basi | Task 23 |
| | WF pengendali 1: gagal sebelum kirim, transaksi sendiri | Tambahan |
| | WF pengendali 2: darurat sesudah titik, dua kesalahan | Tidak (audit) |
| | R42 | sudah di daftar pemilik |
| Teks diketahui | T24, T14 ON/OFF, T14u, `_status.html:34`, `replica_unlocked`, dialog buka | Task 25b (TX1-TX7; T24 tetap) |
| Task 20a r4 | potongan 300 karakter (WF) | Task 23 |
| | alasan penjaga tidak tampil | Tidak (sisa bernama audit) |
| | tanpa perbandingan GTID replika terdaftar | Tidak (R45-3) |
| | sebab dalam kurung sesudah penahanan | Task 21 |
| | hanya administrator sesudah penahanan | Tambahan (R56) |
| | pembaruan yang ditarik (R43) | Tambahan |
| re-review 4 | O1 (WF) | Task 21 |
| | O5 | Task 25b (TX13) |
| | O6 | Task 20b |
| | test penahanan hanya awal teks | Task 21 |
| Task 19 | M1 | Task 22 |
| | M2 teks T20 | Task 22 |
| | M3 | Task 22 |
| | M4 `TestRestartReadOnlyMeasured` | Task 2 |
| | tidak diverifikasi: MySQL lain | Tidak |
| | tidak diverifikasi: dialog Perbaiki di browser | Task 27 |
| | WF penolakan kunci `pins.go` | Tidak (sudah `f73d3fa`) |
| Task 20 | M1 (WF) teks `configure.go:230` | Task 20a (P42) |
| | M2 (WF) test `ReadableAt` | Task 20b (langkah pertama) |
| | M3 balapan `lock-master` | Tidak |
| | M4 alamat per nama; kredensial | Task 21; audit (wajib dijawab) |
| | `selfQuarantine` tanpa alamat | Task 21 |
| | R45 butir 3 | Tidak |
| | R45 butir 1 | Tambahan |
| Task 21 | Minor-1 (WF) | Task 22 |
| | Minor-2, Minor-3, Minor-4, Minor-B, konteks driver | Task 22 |
| | Minor-A README | Task 26 |
| Task 22 | M-1, M-2, M-3, M-5, dua permintaan akhir | Task 24 |
| | M-4 | Tambahan |
| | tautan bangun ulang hilang (WF) | Task 24 |
| | jawaban karantina hilang | Task 24 (P60) |
| | tanpa test batal saat menunggu persetujuan | Task 24 |
| Task 24 | WF "atau ulangi promote ke kandidat itu" | Tidak (sudah `0ac25cf`) |
| | bunyi B1 | Task 25b (TX14); Task 26 |
| Task 24 tinjauan | N-5, N-6 | Task 26 |
| | M-9 | Tidak |
| | WF "Ulangi" sesudah jalan keluar root; kelemahan T14t | Tambahan |
| | `TestE2ERelockAlert` | Task 19 |
| fix-wave / final-fix-rereview | M-1 | Task 21 (P43) |
| | M-2 | Task 23 (P44) |
| | M-3 | Task 21 |
| | T17 tanpa syarat restart agent | Task 25b (TX16) |
| | hapus master lama mati → digantikan | Task 23 (P61) |
| | "atau promote bisa diulang" | Task 25b (TX15) |
| | R56 (dan T13) | Tambahan |
| | kasus B1 tanpa test | Task 23 |
| | rig zombie | Tidak (`509a7ca`) |
| | Minor rig Task 25 (empat) | Task 1 |
| final-review-agent | M-1 | Task 20a |
| | M-2 | Task 4 |
| | M-3, M-6, M-8; M-4, M-5 | Task 20a; Task 20b |
| | M-7 teks; komentar `LockWrites` | Task 25b (TX9-TX12); Task 20a |
| | M-9 | Task 6 |
| | catatan triase: test `ReadableAt` pertama; GTID terakhir/potongan; alamat `selfQuarantine`; darurat dua kesalahan | Task 20b; Task 23; Task 21; Tidak (audit) |
| | tidak dinilai: macet > batas kunci | Tambahan (R45-1) |
| | tidak dinilai: panel dibobol; `setReadOnly`; replika tanpa uuid; `lock-master` di replika; jalan ulang darurat; `settleOpenOnce`; `configure` memegang `promoteMu`; "Kunci kembali" di setiap keadaan | Tidak (audit) |
| | tidak dinilai: PROCESSLIST 8.4/9.x | Tidak |
| | tidak dinilai: kredensial ke setiap alamat | audit (wajib dijawab) |
| | tidak dinilai: `lockForPromote` "sudah dikunci" | Task 23 |
| | tidak dinilai: teks README/panel | Task 25b; Task 26 |
| final-review-panel-core | M-1, M-2, M-3, M-4 | Task 23 |
| | M-5 | Task 25b (TX8) |
| | triase: T14 `1 0` "Kunci lagi" | Task 25b (TX1) |
| | triase: buka kunci ditolak tanpa log | Task 23 |
| | triase: peringatan P9 sesudah jalan keluar root | Tambahan |
| | triase: Task 22 M-1 | Task 24 |
| final-review-panel-web | M1, M3, M4, M5, M6 | Task 25 |
| | M2 | Task 25b (TX2) |
| | triase: "Kunci kembali" pada `1 0` (e2e) | Task 27 |
| | triase: dialog Perbaiki di Chromium | Task 27 |
| Ledger, bawaan | jawaban "sedang sibuk" | Task 3 |
| | Retry/Approve bangun ulang tanpa centang | Task 24 (K59) |
| | peringatan relock terlambat satu putaran | Task 19 |
| | R31 | keputusan yang sudah dibuat (tidak diubah) |
| | folder diubah saat master offline | Task 17 (K42) |
