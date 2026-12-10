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

Sumber: `docs/superpowers/specs/2026-12-06-rencana-5b-3b-tambahan-rancangan-design.md`
revisi 7, disetujui pemilik untuk dibangun ("Setuju A, A, A, A, kerjakan"):
butir 3 bentuk kecil; promote darurat ke replika yang ditahan hanya bila tidak
ada replika lain yang terdaftar; tombol "Teruskan promote" dibangun; butir 6
bentuk kecil, sisanya di rencana berikutnya. Ditambah, menurut ruling R113,
temuan Kritis dan Penting dari dua laporan periksa ulang gelombang perbaikan
(sisi agent dan sisi panel).

Bagian ini sudah dikoreksi menurut satu pemeriksaan rencana: ruling R114
(tujuh bacaan hati-hati dikukuhkan) dan R115 (temuan B1 sampai B3, F1 sampai
F5 dan delapan catatannya).

Bagian ini ditulis terhadap kode di `b4b2fe2` (gelombang perbaikan sudah
mendarat; teks P103 sampai P122 terpakai). Nomor baris di bawah adalah nomor
baris di commit itu; tiap task memeriksa lagi letaknya di langkah "Periksa
dulu" atau "Timbang dulu".

### Urutan

Dua jalur dibangun berdampingan, **agent** dan **panel**; di dalam satu jalur
task dibangun berurutan menurut tabel di bawah, dan sebuah task baru dimulai
sesudah setiap task yang disebutnya di "Consumes" masuk.

D0a-1, D0a-2 (agent) dan D0b (panel) lebih dulu: ketiganya tidak bergantung
pada rancangan. Lalu D1 dan D2 (butir 6), D3 sampai D6 (butir 2), D7 sampai
D9 (butir 1), D10 sampai D12 (butir 5), D13a sampai D17 (butir 3), D18 dan
D19 (butir 4), D20 (README, terakhir). Urutan butir 6, 2, 1, 5, 3, 4 **tidak
ditukar**: butir 5 memakai catatan tahan butir 2 (D3) dan tanda butir 1 (D7,
D8); "Batalkan promote" butir 3 (D17) memakai perintah tahan butir 5 (D10).
Di dalam butir 3, tanda "terbuka" (D13a) mendahului field `mysql.status`
(D14), dan field itu mendahului task panel yang membacanya (D15, D16b, D17);
D16a murni (tanpa panggilan agent) dan mendahului D16b. **Tidak ada yang
digabung ke cabang utama sebelum D0a-1, D0a-2, D0b, D0c dan D13a sampai D17
selesai** (R113: tidak ada Kritis yang diketahui terbuka).

N-3 dibangun di D0a-1 (penghapusan catatan dicabut, teks sementara P178);
D13b mengganti teksnya dengan P158 karena rancangan butir 3 menulis ulang
seluruh cabang itu. Sesudah D0a-1 dan D0b **dua-duanya** masuk, e2e panel
dijalankan sekali (langkah terakhir kedua task itu): dengan D0a-1 saja,
"Lepas database" tanpa hapus data gagal di langkah filternya dengan P107.

D0c (agent) ditambahkan sesudah temuan pelaksana D0a-1 (MySQL pemegang catatan
promote yang menyala ulang). Ia dibangun sesudah D0a-2 dan **sebelum D3**: D3
memperluas syaratnya ke catatan tahan (aturan 10) dan D3 Step 1 (c) mengukur
keadaan yang dijaminnya.

| Task | Butir | Jalur | Ukuran | Isi |
|---|---|---|---|---|
| D0a-1 | periksa ulang | agent | kecil | N-1 (`mysql.setReplicationFilter` di himpunan catatan promote); N-3 (catatan kedaluwarsa tidak dihapus; P178) |
| D0a-2 | periksa ulang | agent | sedang | N-2 dan N-6 (kunci promote kandidat dan perubahan peran; `unlock-master` pada server bukan master; P174 sampai P177) |
| D0b | periksa ulang | panel | sedang | N-1 ("Lepas database" tanpa hapus data); P4 (`master_locked` selagi promote berjalan; P179); P61 (P180); N2 |
| D0c | temuan pelaksana D0a-1 | agent | sedang | pemegang catatan promote tidak menjalankan replikasi sendiri saat MySQL menyala (`skip_replica_start` tersimpan; P190, P191); `mysql.restart` di himpunan catatan promote, untuk pin replika dan unassigned (dikoreksi R124) |
| D1 | 6 | agent | sedang | U19 (a), (b); `basedir`; penilaian `<basedir>/my.cnf` (P170) |
| D2 | 6 | agent | sedang | U19 (d); alasan sesudah start yang melewati kunci (P169); README, spek |
| D3 | 2 | agent | sedang | U5 dan keadaan sesudah mysqld menyala sendiri; catatan tahan: ditulis, dihapus, dilaporkan; `mysql.releaseRole` ditolak selama catatan promote ada |
| D4 | 2 | agent | sedang | U11; penolakan selama ditahan (P187), penjaga, bukti dan lepas; P183 |
| D5 | 2 | panel | sedang | status "Ditahan", kalimat jalan keluar, Start replika dengan akun; P188 pada pin karantina; semua pengirim `mysql.startReplica` membawa akun |
| D6 | 2 | panel | sedang | U14; pelonggaran promote darurat (P163, P168) |
| D7 | 1 | agent | sedang | U1 sampai U4; tanda di kandidat (P130, P131) |
| D8 | 1 | agent | sedang | tanda di master: penjaga dan `mysql.unlockPromote` (P132) |
| D9 | 1 | panel | kecil | ekor P133 |
| D10 | 5 | agent | sedang | perintah tahan; set GTID di `mysql.unlockPromote` (P153, P154) |
| D11 | 5 | panel | besar | U9; kotak keputusan; "Buka master" |
| D12 | 5 | keduanya (panel; satu test ukur mysqld di paket agent, U10 (b)) | sedang | U10; "Teruskan promote" pada promote tidak terkirim; P172 |
| D13a | 3 | agent | sedang | tanda "terbuka", `resumeProof`, `checkResume` pada catatan yang membuktikan; P107 → P182, P108 → P184 (N-4) |
| D13b | 3 | agent | sedang | U13; ekstraksi pemeriksaan darurat; aturan 1a; P158 (menggantikan P178) |
| D14 | 3 | agent | kecil | U16; tiga field `mysql.status` |
| D15 | 3 | panel | sedang | U12; titik tak kembali dari hasil; bukti "dibuka sesudah dikirim"; P186 (T13 yang benar) |
| D16a | 3 | panel | kecil | `decideSent`: tabel Perilaku 4 sebagai fungsi murni; syarat "Batalkan promote" |
| D16b | 3 | panel | besar | kotak, halaman, "Teruskan promote", P159; pemberitahuan P181 |
| D17 | 3 | keduanya (panel; satu test ukur pin di paket agent) | besar | U15; "Batalkan promote"; "Kunci kembali" (P167); P110 → P173, P111 → P185; ujung ke ujung sambungan |
| D18 | 4 | agent | sedang | U7; tanda "dipakai"; permintaan akhiri bernama |
| D19 | 4 | panel | sedang | utang "akhiri persetujuan" (P147, P164) |
| D20 | semua | keduanya (dokumen) | sedang | README dan Panduan untuk teks gelombang perbaikan dan task D; daftar teks pemilik |

### Penomoran teks

Id teks rancangan berawalan D dan bertabrakan dengan nama task ini; id P di
kode dan rencana sampai P122 (P123 sampai P125 dicadangkan gelombang
perbaikan). Semua id rancangan dinomori ulang dari P130; huruf akhiran
dipertahankan (D5a → P134a, D14t → P143t). Tiap task menyebut kedua id.

| Lama | Baru | Lama | Baru | Lama | Baru | Lama | Baru |
|---|---|---|---|---|---|---|---|
| D1 | P130 | D11 | P140 | D28 (a, b) | P149 | D38 | P159 |
| D2 | P131 | D12 | P141 | D29 | P150 | D39 | P160 |
| D3 | P132 | D13 | P142 | D30 | P151 | D40 | P161 |
| D4 | P133 | D14 (a–e, k, m, p, q, t, u, v, w) | P143 | D31 | P152 | D41 | P162 |
| D5 (a, b, c, k) | P134 | D15 | P144 | D32 | P153 | D42 | P163 |
| D6 | P135 | D16 | P145 | D33 | P154 | D43 | P164 |
| D7 | P136 | D17 | P146 | D34 | P155 | D44 | P165 |
| D8 | P137 | D25 | P147 | D35 | P156 | D45 | P166 |
| D9 | P138 | D26 | P148 | D36 | P157 | D46 | P167 |
| D10 | P139 | | | D37 | P158 | D47 | P168 |
| | | | | D52 | P169 | D53 | P170 |

Bukan dari rancangan (P171 sampai P199): P171 (R114 butir 2), P172 (R114
butir 3), P173 (P110 ditulis ulang), P174 sampai P176 (`unlock-master` pada
server bukan master), P177 (P106 ditulis ulang), P178 (teks sementara catatan
kedaluwarsa), P179 (`master_locked` selagi promote berjalan), P180 (P61
ditulis ulang), P181 (pemberitahuan sebelum "Ulangi"; R114 butir 6), P182 dan
P183 (P107 ditulis ulang, tanpa dan dengan catatan tahan), P184 (P108 ditulis
ulang), P185 (P111 ditulis ulang), P186 (pengganti T13/T13b bila kandidat
sudah disentuh promote; dua bentuk), P187 (penolakan perintah lain pada
server yang ditahan; R115/F1), P188 (halaman replika server yang ditahan
lalu dipin karantina oleh root; R117/R2), P189 (alasan kunci start: `opsi
user yang dibaca akun layanan MySQL berbeda (%s, bukan %s); kunci start
tidak bisa dipastikan`; D1, R121), P190 (pengaman start replikasi tidak
bisa dipasang, tulis tidak dibuka; D0c), P191 (replikasi ditemukan
berjalan lagi di tengah promote; D0c), P192 sampai P194 (teks tambahan
pelaksana D1 dan D0a-2, di luar tabel rencana ini; ada di laporan task
itu, dan D20 memasukkannya ke daftar teks pemilik), P195 sampai P199 (sel tabel promote
terkirim yang tidak dijawab rancangan, D16a dan D16b: P195 kalimat bukti
set yang sama; P196 pin kandidat bukan replika, dua bentuk; P197 dan P198
bentuk "belum bisa dibandingkan" dari P143k dan dialognya; P199 pembacaan
master lama yang tidak dikenal panel), P234 sampai P239 (koreksi tinjauan
D5: kalimat penahanan menurut keadaan baris, P234 dan P235; P236 bentuk
P188 tanpa Resync ulang; P237 penahanan tanpa baris replika di halaman
server; P238 pemberitahuan Lepas replika pada server yang ditahan; P239
penolakan panel bila akun master tidak bisa disusun. P231 sampai P233
dipakai pelaksana D5). Dihapus: P105.

### Bacaan yang dikukuhkan (R114), koreksi pemeriksaan rencana (R115), dan yang masih terbuka

Tujuh bacaan hati-hati draf ini dikukuhkan pengendali (R114); task ditulis
menurutnya dan menyebutnya "R114 butir N".

1. **Catatan promote agent (R111) melawan jalan keluar server yang ditahan.**
   (a) **Start replika** pada server yang ditahan lolos ke bukti-dan-lepas di
   depan penolakan catatan promote, **hanya** untuk `mysql.startReplica` yang
   membawa akun master (D4). (b) Catatan tahan **tidak** melonggarkan
   penolakan pemuatan: tulisan kandidat yang ditahan hanya dibuang lewat root
   di server itu (`set-role quarantined`, lalu **Resync ulang** dari panel
   dengan `approve`). *Harganya untuk operator:* sesudah "Batalkan promote",
   atau promote batal yang menahan kandidat, membuang tulisan kandidat butuh
   root di server itu, dan operator mengetahuinya dari jawaban tombol (P183).
2. **Bukti butir 2 pada set GTID yang tidak berkata apa-apa:** ditolak, server
   tetap ditahan, P171 (D4).
3. **T13b sesudah "Teruskan promote" butir 5 ditolak:** di keadaan kotak
   jawabannya P172 (D12); P172 menang atas P186 selama keadaan kotak berlaku
   (R115/F2, D15).
4. **"Teruskan promote" butir 5 dan jalur "master sesungguhnya":** panel
   mengirim hanya bila, dalam permintaan yang sama, master terbaca langsung
   berpin master, kedua bendera ON, catatan kunci pekerjaan ini berdiri dan
   tidak ada promosi yang lebih baru (D12). Penjagaan panel, bukan agent.
5. **Sel tanpa "Batalkan promote":** dibangun seperti rancangan, dengan
   pemberitahuan P181 (D16a, D16b); lihat "Pertanyaan untuk pemilik" di bawah.
   Pengecualian `refuseCandidateLoad` untuk promote yang **digantikan** dan
   kandidatnya terbaca berpin karantina: dikukuhkan (D17).
6. **Sebelum "Ulangi" menuntaskan promote darurat di samping master lama yang
   hidup lagi dan bisa ditulis:** pemberitahuan P181, bukan pertanyaan (D16b).
7. **N-2:** perubahan peran tidak menghapus kunci promote kandidat;
   penghapusan di `requarantine` dicabut; `unlock-master` pada server bukan
   master bertanya (P174) lalu hanya menghapus berkas kunci (D0a-2).

Koreksi dari pemeriksaan rencana (R115), dengan harganya untuk operator:

- **B1:** `mysql.releaseRole` tidak menghapus catatan apa pun dan **ditolak**
  selama catatan promote ada di berkas (D3). *Harganya* (dibetulkan R117/R1):
  pin replika pemegang catatan promote tidak bisa dilepas dari panel sampai
  catatan itu berakhir (Start replika berbukti, promote tuntas, bangun ulang
  di bawah persetujuan root, atau `set-role master` root). Untuk tombol
  **Lepas replika** itu bukan harga baru: dengan pilihan hentikan replikasi
  ia sudah ditolak agent hari ini di `mysql.resetReplica`, satu langkah
  sebelum `mysql.releaseRole`, dan tanpa pilihan itu panel tidak mengirim
  apa pun. **Hapus server** dan pembatalan **Buat replika** hanya mencatat
  penolakan `mysql.releaseRole` dan melanjutkan seperti hari ini.
- **B2:** `set-role` menghapus kedua catatan hanya bila peran barunya master;
  karantina dan unassigned membiarkannya; `settleRebuilt` menghapusnya (D3).
  Server karantina tidak terkena penolakan catatan tahan (D4). *Harganya:*
  root yang mengkarantina kandidat lalu membatalkannya dengan `set-role
  replica` mendapat server yang ditahan lagi, bukan replika biasa.
- **B3:** replika berpin replika yang memegang catatan promote, kedua
  benderanya ON, tanpa permintaan promote, **ditahan apa pun keadaan
  replikasinya** (D3). *Harganya:* replikasi server itu dihentikan agent dan
  baru berjalan lagi sesudah **Start replika** berbukti di halaman replikanya;
  selama itu ia tertinggal dari master dan peringatan "replika berhenti"
  terbuka.

**Pertanyaan penulis sesudah koreksi R115, sudah dijawab (R116: A dan B dikukuhkan seperti tertulis; teks di C masuk daftar pemilik):**

- **A. Aturan B3 ditulis untuk tiap putaran penjaga, tidak hanya saat agent
  menyala** (D3 aturan 4): lebih ketat daripada kata R115 ("at agent
  start"). *Sebabnya:* sesudah B2, server yang kembali berpin replika lewat
  `set-role replica` (petunjuk batal P57), atau yang terkunci lagi lewat
  jalan selain `mysql.setReadOnly`, memegang catatan promote tanpa catatan
  tahan sampai agent dinyalakan ulang; P182 dan P186 di sana menunjuk ke
  halaman replika yang barisnya replika biasa. Dengan aturan per putaran
  setiap teks itu benar paling lambat satu putaran penjaga kemudian. *Bila
  pengendali memilih "saat menyala saja":* satu syarat di D3 aturan 4
  dicabut, dan P182 serta P186 perlu bentuk kedua untuk "catatan promote,
  terkunci, tidak ditahan".
- **B. `mysql.releaseRole` pada server yang ditahan tanpa catatan promote**
  ditulis menurut kata R115: berjalan seperti hari ini dan **tidak**
  menghapus catatan tahan (rancangan butir 2 Perilaku 1 menghapusnya). D4
  Step 2 (e) menelusuri **Buat replika** ke server unassigned yang masih
  membawa catatan tahan, dengan aturan berhenti. *Pilihan lain:* di sana
  (tanpa catatan promote) pelepasan peran menghapus catatan tahan, seperti
  rancangan.
- **C. Teks pemilik yang berubah atau baru oleh koreksi ini:** P187 (baru,
  F1); P186 (kata "Master yang terdaftar", kepala yang tidak lagi berkata
  "promote ini sudah menyentuhnya", dan bentuk kedua untuk pin karantina);
  P182 (anak kalimat "bila pekerjaan itu sudah berakhir atau digantikan");
  P185 (kalimat `set-source`).

**Pertanyaan untuk pemilik (R114 butir 5):** di sel "promote darurat biasa,
pembukaan terbukti, master lama hidup lagi dan bisa ditulis" panel hanya
menawarkan menuntaskan (dengan P181). Jalan kembali ke master lama lewat root
di kandidat **ada, bekerja dan diuji** (`set-role quarantined` di kandidat,
"Ulangi" → P186, **Resync ulang** dengan `approve`;
`TestE2ERootQuarantinesOpenedCandidate`), tetapi tidak disebut teks mana pun,
P182 memperingatkan terhadapnya, dan ia tidak dijaga terhadap "master lama
ternyata tidak melayani". Pilihannya **menyebutnya atau tidak**, bukan
membangunnya atau tidak:

- *Tetap seperti rancangan, dengan P181* (yang ditulis; berlaku selama pemilik
  belum menjawab).
- *Tambah kotak:* kotak P143 juga untuk promote darurat tanpa bukti di baris
  "master lama bisa ditulis"; "Batalkan promote" lalu jalan (b) yang sama
  dengan promote terencana. Perubahannya satu syarat di `decideSent`
  (konstanta `plainEmergencyAsks` di D16a). *Harganya:* di keadaan itu
  "Ulangi" berhenti dan bertanya dengan kata sandi, dan sampai operator
  memilih kedua server tetap bisa ditulis; rancangan sengaja tidak memilih
  itu (master lama yang hidup lagi sesudah promote darurat "justru harus
  segera dikarantina").

### Butir yang dikirim tinjauan "ke rancangan tambahan"

- **Keadaan sisa Task 23, R1, R1', R2, R3** (promote yang kandidatnya hilang
  selamanya): **baru, tidak dicakup.** Butir 3 bentuk kecil hanya menangani
  kandidat yang kembali. Membuka master lama di sana ditunda rancangan
  ("Batalkan promote yang juga membuka master lama"; T14t dan lima langkah
  README tetap); menutup baris promosi "selesai sebagian" yang tertinggal,
  dan **Lepas replika** kandidat yang memutus jalan itu (R1), tidak ada di
  rancangan. Ke pemilik.
- **Master lama yatim sesudah promosi kedua (R101):** baru, tidak dicakup
  (sudah di "Dibawa ke pemilik" rencana).
- **Pembukaan "master sesungguhnya" (R102):** sebagian dicakup. D7 memberi
  `openOwnWrites` pembacaan ulang master lama dengan urutan tanda, jadi
  papasan dengan penjaga yang sedang membuka tertutup. Membedakan kunci
  `lock-master` atau karantina untuk server lain dari kunci promote ini:
  **baru, tidak dicakup**; lihat R114 butir 4.
- **Pernyataan kunci pertama tanpa jawaban yang baru diterapkan MySQL
  sesudah pembatalan otomatis (ukuran):** baru, tidak dicakup. U4 hanya
  mengukur pernyataan pembuka di kandidat. Rig yang sama dibangun di D7;
  bila pengendali menghendaki, ukuran ini bisa ditambahkan ke D8 sebagai
  langkah ukur saja.
- **Replika dalam daftar tanpa uuid master dibaca "bukan penerus":** baru,
  tidak dicakup. D8 tidak mengubah `listedVerdict`.
- **Apakah panel menolak replikasi dengan `gtid_mode` OFF:** baru, tidak
  dicakup sebagai pemeriksaan panel. Akibatnya untuk bukti butir 2 ditutup
  tertutup di D4 (R114 butir 2).
- **Agent "perlu dimutakhirkan" sebagai kandidat promote terkirim:**
  dicakup D16a, D16b dan D17 (rancangan butir 3, Perilaku 10: dihitung "terbukti",
  ekor P159 "perbarui agent", P143v). D16b memeriksa dulu apakah keadaan itu
  tercapai dan mengujinya.
- **Master lama dikarantina yang masih membawa berkas kunci `lock-master`:**
  baru, tidak dicakup sebagai keadaan. P143e (D14e) **mengantar ke sana**
  (`lock-master` di master lama, lalu "Ulangi"), jadi D13b mengukurnya di
  U13 (h): bila tidak ada jalan yang menghapus berkas itu atau berkas itu
  mengganggu bangun ulang server tersebut, kalimat P143e sesudah titik dua
  dibuang (aturan berhenti rancangan sendiri) dan keadaannya dilaporkan
  untuk pemilik.

- **Dari dua laporan periksa ulang, di luar lingkup mereka dan tidak ada di
  rancangan: baru, tidak dicakup.** (i) `mysql.dropUser` pada replika
  menerima akun apa pun: panel yang dibobol bisa menghapus akun aplikasi
  kandidat yang sedang melayani tulisan. (ii) `mysql.repoint` bisa memindah
  pin sumber pemegang catatan promote selagi master lamanya mati; "Ulangi"
  promote lalu menyebut sumber yang tidak lagi cocok dengan pin. (iii)
  Promote "selesai sebagian" yang kandidatnya dihapus dan dipasangkan lagi
  dengan id baru: promosinya tidak pernah digantikan, "Ulangi"-nya memanggil
  server yang sudah dihapus, dan setiap promote berikutnya di topologi itu
  ditolak "promote sebelumnya belum tuntas" (keluarga yang sama dengan R1).
  (iv) Pekerjaan lama yang titik tak kembalinya dicatat dari pembacaan
  bendera sebelum D15 tidak bisa dibedakan dari yang dicatat dari hasil;
  D15 melaporkan jalur yang bergantung padanya, tanpa migrasi. Ke pemilik.
- **Pekerjaan pengetatan TLS dan Start replika pada kandidat promote
  terkirim** (`mysql.configureReplication`, `mysql.startReplica`): tidak
  ditolak panel, ditolak agent; dicakup sebagai teks (P182 kini benar di
  sana).

### Fakta rancangan yang sudah berubah di kode

- **U5 sudah berubah separuh:** **Start replika** pada kandidat yang ditahan
  dan memegang catatan promote kini ditolak agent (P107), tidak lagi
  menjalankan replikasi. Yang masih seperti Fakta butir 2: penahanan tanpa
  catatan promote (replikasi sudah berhenti saat promote mulai, percobaan
  ini tidak menulis catatan) dan replikasi yang jalan sendiri sesudah mysqld
  restart. D3 mengukur keduanya.
- `settleRebuilt` (`A/pins.go:817`) kini menghapus catatan promote;
  `Pins.SetRole` ke replika atau karantina dan `PromoteToMaster` menghapus
  kunci promote kandidat (`ClearCandidateLock`; D0a-2 mencabut penghapusan di
  `SetRole` dan `requarantine`); pemuatan ke kandidat promote
  terkirim yang belum tuntas ditolak panel (`refuseCandidateLoad`,
  `P/promote_candidate.go:65`, P110, P111); T15b, T12c dan teks halaman
  master punya varian "terkirim" dan "digantikan" (P112 sampai P118); P45
  kini P120.
- Penahanan di `ownWritesHeld` (`A/promote.go:703-747`) kini punya **empat**
  sebab, bukan satu: master lama terbaca dan server ini memuat transaksi
  sendiri; perbandingan gagal (P99); set sendiri tidak terbaca (P54); master
  lama tidak terbaca dengan uuid sendiri di `gtid_executed` (`textOldUnread`).
  Catatan tahan ditulis untuk keempatnya; hanya penutup `textOldUnread` yang
  diganti P139.
- `maxUnlockRefusal` sudah 1200 byte (`P/promote_unlock.go:147`): kalimat
  terakhir butir 5, Perilaku 4, sudah terpenuhi.
- Butir 4, Perilaku 2 sudah dibangun Task 24 (`endApprovalIfSame(cmd, id)`,
  `A/snapshot.go:261`; `approvalID`, `idOfApproval`, `:233-250`). D18 dan
  D19 membangun Perilaku 1, 3, 4, 5 saja.
- T17 kini berbunyi P98 (`textUnlockFailed`); verdict `sentHalfLocked`
  dengan P45 sudah ada (Task 25b).
- Penjaga melewatkan putarannya selagi sebuah perintah memegang `promoteMu`
  (`A/promote_lock.go:813`); `mysql.promote` tetap tidak memegangnya. Pembacaan
  ulang berkas kunci dan penguncian penjaga kini di bawah flock berkas kunci
  (`ensureLocked`, `:899`; `removeLockFile`).
- `mysql.releaseRole` hari ini tidak ada di `promotingGuarded`
  (`A/promoting_guard.go:22-30`), dan `Pins.Release` (`A/pins.go:704-719`)
  tidak menyentuh catatan promote. Rancangan butir 2, Perilaku 1 ("pelepasan
  peran" menghapus kedua catatan) ditulis sebelum catatan promote menjadi
  penjaga (R111): D3 tidak membangunnya; `mysql.releaseRole` **ditolak**
  selama catatan promote ada (R115/B1).
- `Pins.SetRole` hari ini tidak menghapus catatan promote; yang menghapusnya
  `settleRebuilt` (`A/pins.go:831`), `finishPromote` (`A/promote.go:1082`),
  `restoreAs` (`:637`) dan cabang kedaluwarsa `checkResume` (`:553`, dicabut
  D0a-1). Rancangan menghapus kedua catatan pada setiap perubahan peran dari
  replika: D3 menghapusnya **hanya** bila peran barunya master (R115/B2).
- Rancangan menulis catatan tahan saat agent menyala hanya bila replikasi
  berhenti. Tidak ada di repositori yang memasang `skip_replica_start`, jadi
  sesudah mysqld menyala sendiri kanal berjalan atau `Connecting`: D3 menulis
  catatan itu apa pun keadaan replikasinya (R115/B3) dan mengukur keadaan itu
  lebih dulu.
- Pertanyaan `set-role quarantined` pada server berpin replika adalah P57
  (`setRoleReplicaToQuarantined`, `internal/agent/cli.go:367-372`), dengan
  petunjuk batal `set-role replica`; C2 ("Jalankan hanya di master lama …",
  batal `set-role master` lalu `unlock-master`) tinggal untuk master dan
  unassigned.

### Berlaku untuk semua task D

Global Constraints rencana berlaku (Go 1.26, `CGO_ENABLED=0`, tanpa
dependensi baru; field protokol baru opsional dengan `omitempty`;
`proto.HealthSnapshot` tetap bisa dibandingkan dengan `==`; teks agent
dibatasi lewat `agentText`/`agentErrText` di panel). Tambahan:

- `A/` = `internal/agent/drivers/mysql/`, `P/` =
  `internal/panel/orchestrator/`.
- Test yang menjalankan mysqld memakai `testmysql.Start`, dijalankan dengan
  pola `-run`, satu proses pada satu waktu, masing-masing di bawah 9 menit;
  jangan pernah `pkill mysqld`.
- **Aturan berhenti umum:** ukuran yang bertentangan dengan rancangan →
  berhenti, tidak ada kode produk, laporkan ke pengendali dengan keluaran
  ukurnya.
- **Gelombang perbaikan** sudah ada di kode. Tiap ketergantungan padanya
  ditulis di "Periksa dulu": apa yang dicari di kode dan apa yang dilakukan
  bila bentuknya lain. Periksa ulang gelombang itu masih bisa mengubahnya.
- Teks operator disalin persis dari task; satu konstanta per id, dengan id
  di komentarnya (`// P136 (design D7)`).
- Yang ada di "Ditunda ke rencana berikutnya" rancangan tidak dibangun.
- **Gerbang pembukaan D0c dan pelepasan langsungnya (D0c aturan 6)
  dipertahankan** oleh tiap task yang mengubah urutan pembukaan tulis,
  `checkResume`, atau tempat catatan promote dihapus (D3, D7, D8, D10, D13a,
  D13b): tidak ada pernyataan pembuka pertama yang dikirim sebelum
  `ensureReplicaStartOff` berhasil; `releaseReplicaStartOff` tetap dipanggil
  sesudah catatan dihapus di `finishPromote` dan di `restoreAs` (D3 mengganti
  `ClearPromoting` dengan `ClearHoldAndPromoting` di kedua tempat itu); dan
  test D0c tetap hijau.

#### Sambungan butir 3: satu cerita untuk "kandidat sudah terbuka, promote belum tuntas, master lama kembali"

Untuk pelaksana D3, D4, D13a, D13b, D15, D16a, D16b dan D17. Ruling R113
menaruh sambungan ini (S-1 di kedua laporan periksa ulang, N-4, jalan (a) dan
(b)) di task butir 3; R114 dan R115 mengukuhkan bentuknya. Sesudah D17
ceritanya, di kedua sisi:

**(a) Menuntaskan di kandidat.**
- Yang ditekan: "Ulangi dari tahap ini" di pekerjaan promote itu; bila panel
  lalu menampilkan kotak (tabel Perilaku 4), "Teruskan promote" berkata sandi
  dengan satu centang.
- Yang ditampilkan panel **sebelum** itu tentang master lama yang hidup lagi:
  di sel berkotak, judul kotak, kalimat bukti dan dialog P145. Di sel tanpa
  kotak dengan master lama terbaca bisa ditulis (promote darurat biasa):
  pemberitahuan **P181** di halaman pekerjaan (bukan pertanyaan).
- Yang menghentikan master kedua: agent kandidat (catatan bertanda "terbuka",
  atau aturan 1a dengan urutan tanda butir 1; pembukaan tidak terbukti di
  samping master lama yang bisa ditulis → ditolak P158, kotak P143t tanpa
  "Teruskan promote"); lalu langkah karantina master lama. Karantina ditolak
  agent master lama → pekerjaan "selesai sebagian" dengan baris log yang ada
  (`Karantina master lama gagal … Dikirim lagi saat agent tersambung ulang,
  atau tekan Ulangi`, `P/promote.go:813-817`), kedua server bisa ditulis
  sampai karantina itu berhasil; P181 dan dialog P145 mengatakannya lebih
  dulu.

**(b) Tetap di master lama dan membuang tulisan kandidat dengan sengaja.**
- *Mengakhiri promote di panel:* "Batalkan promote" (D17; operator, kata
  sandi, diaudit; hanya di kotak P143 dan P143t, hanya selagi master lama
  terbaca bisa ditulis dan agent-nya melaporkan tidak ada kunci promote).
  Kandidat dikunci dan ditahan (perintah tahan D10); pekerjaan dan promosinya
  digagalkan dan dicatat "tidak terkirim", jadi promote berikutnya tidak
  ditolak selamanya dan `refuseCandidateLoad` berhenti menahan sendiri.
- *Membuang tulisannya* (R114 butir 1 (b)): **root, di server kandidat itu**:
  `sudo dbpanel agent set-role quarantined`, lalu **Resync ulang** dari
  panel, disetujui root di server itu dengan `sudo dbpanel agent approve
  <kode>` yang ditampilkan panel. Pertanyaan yang dilihat root di kandidat
  adalah **P57** (replika ke karantina), bukan C2; petunjuk batalnya
  `set-role replica`. `set-role quarantined` **tidak** menghapus catatan
  promote maupun catatan tahan (R115/B2): server karantina dikecualikan dari
  penolakan catatan promote dan dari penolakan catatan tahan, mode ketat
  menuntut persetujuan root untuk tiap perintah pemuatan, dan `settleRebuilt`
  yang menghapus catatan promote, catatan tahan dan kunci promote lama. Root
  yang membatalkan dengan `set-role replica` mendapat server yang sama
  seperti sebelumnya: kedua catatan masih ada, ditahan, pemuatan dijawab
  P183 lagi. Selama pin itu karantina, halaman replika kandidat tidak
  berkata "Ditahan" dan tidak menyebut **Start replika** sebagai jalan
  keluar (pada pin karantina agent tidak menjalankan bukti dan tidak
  menghapus catatan apa pun, D4): barisnya memuat **P188** (D5), yaitu
  **Resync ulang** dengan `approve` dan batalnya `set-role replica`
  (R117/R2). Tidak ada jalan lain yang lolos: panel menolak pemuatan selama
  promote itu terkirim dan belum berakhir (P173), termasuk "Lepas database"
  tanpa hapus data (D0b); agent menolak `mysql.setReplicationFilter` (D0a-1)
  dan `mysql.releaseRole` (D3) selama catatan promote ada.
- *Catatan promote tanpa catatan tahan tidak bertahan pada server yang
  terkunci* (R115/B3): replika berpin replika dengan catatan promote
  terbaca, kedua bendera ON dan tanpa permintaan promote ditahan agent saat
  menyala dan di tiap putaran penjaga, **apa pun keadaan replikasinya**; di
  putaran itu juga replikasinya dihentikan. Barisnya di panel "Ditahan
  sesudah promote batal" (D5); **Start replika** berbukti melepas server yang
  tidak memuat apa pun di luar masternya (kedua catatan dihapus); selain itu
  P136 → **Resync ulang** → P183 → root.
- *Tidak ada teks yang berkata "tidak ada yang berubah" padahal ada:* jawaban
  "sudah berakhir" (`failSentOver`) memakai **P186**, bukan T13/T13b, bila
  agent kandidat melaporkan catatan promote, penahanan, atau pin karantina
  (D15); selama keadaan kotak promote tidak terkirim berlaku, P172 (D12).
- *Sesudah MySQL kandidat menyala ulang, dengan atau tanpa reboot host*
  (D0c; diukur D0c Step 3 dan D3 Step 1 (c)): server yang memegang catatan
  promote (sejak D3 juga catatan tahan) tidak menjalankan replikasinya
  sendiri saat MySQL menyala, juga selagi agent mati. Agent menyimpan
  `skip_replica_start` di MySQL server itu sebelum pernyataan pembuka
  pertama dikirim (bila tidak bisa, tulis tidak dibuka: P190), penjaga
  memasangnya pada pemegang catatan lain dan melepasnya sesudah catatan
  hilang (pada pin master baru sesudah kanal replikasinya tidak ada);
  `mysql.restart` dari panel ditolak pada pemegang catatan berpin replika
  atau unassigned seperti perintah pemuatan. Kandidat yang sudah terbuka
  karena itu kembali **bisa ditulis dengan replikasi berhenti** dan
  mengikuti tabel Perilaku 4 ("Ulangi", kotak). Kandidat yang terbaca
  **kedua bendera ON** dan memegang catatan promote ditahan dalam satu
  putaran penjaga, "Ulangi" menjawab P186 dan menggagalkan pekerjaan itu,
  barisnya "Ditahan", dan pemuatan dijawab P183. Bila MySQL-nya menyala
  ulang di antara penulisan catatan dan gerbang pembukaan, replikasinya
  berjalan paling lama sampai putaran penjaga berikutnya (penjaga dilewati
  selagi promote itu berjalan); server itu belum dibuka, jadi tidak ada
  tulisan promote ini di sana yang tertimpa. *Yang tersisa:* kandidat yang
  sudah dibuka **sebelum** agent diperbarui dan MySQL-nya menyala ulang
  sebelum putaran penjaga pertama agent baru: replikasinya sempat berjalan,
  penjaga menghentikannya dan mencatatnya di log agent dan di berkas
  pengamannya, "Ulangi" berikutnya mencatat P191 di log pekerjaan (baik ia
  sendiri yang menemukannya berjalan maupun penjaga yang lebih dulu
  menghentikannya), dan yang sudah diterapkan
  tetap di server itu. Tulisan yang diterima kandidat itu sendiri juga
  tetap di server itu: **Start replika** tidak melepasnya (P136; P137
  selagi master tidak terbaca), dan jalan yang tinggal adalah promote
  darurat ke server yang ditahan (D6, hanya bila tidak ada replika lain
  yang terdaftar), administrator MySQL, atau membuangnya lewat root. Panel
  tidak menambah penolakan sendiri di sana: penolakan panel tanpa jalan
  keluar di panel hanya mengulang S-1.
- *Yang tidak diselesaikan bentuk kecil* (R114 butir 5, ke pemilik): sel tanpa
  "Batalkan promote".

**Teks gelombang perbaikan sesudah task D:**

| Lama | Menjadi | Task | Perubahan |
|---|---|---|---|
| P107 (tanpa catatan tahan) | P182 | D13a | kalimat buang dicabut; menunjuk halaman pekerjaan promote, dan halaman replika bila pekerjaan itu sudah berakhir atau digantikan; melarang `set-role quarantined` selama promote belum berakhir di panel |
| P107 (dengan catatan tahan) | P183 | D4 | jalan buang lewat root tetap disebut (di sana ia bekerja) |
| P108 | P184 | D13a | menyebut berkas catatan itu; tidak menjanjikan dua jalan yang tidak bekerja (N-4) |
| P110 | P173 | D17 | menyebut kotak pilihan |
| P111 | P185 | D17 | menyebut jalan root, termasuk `set-source` bila kandidat masih mengikuti master lama; panel meloloskan pemuatan ke kandidat promote **digantikan** yang pinnya terbaca karantina |
| T13, T13b | tetap; P186 di keadaan di atas; P172 di keadaan kotak | D15, D12 | |

### Task D0a-1: Agent: temuan periksa ulang gelombang perbaikan, bagian 1: `mysql.setReplicationFilter` dan catatan kedaluwarsa (N-1, N-3)

Ruling R113. Sumber: laporan periksa ulang gelombang perbaikan, sisi agent (N-1 Kritis,
N-3 Penting). Dibangun di jalur agent sebelum D0a-2, berdampingan dengan D0b (panel);
tidak bergantung pada rancangan tambahan. N-2 dan N-6 di D0a-2; N-4 dan S-1
**bukan** di sini (D13a, D15, D17).

**Files:**
- Modify: `A/promoting_guard.go` (`promotingGuarded` `:22`), `A/promote.go` (`checkResume` `:549-557`)
- Test: `A/promoting_guard_test.go`, `A/promote_test.go`

**Interfaces:**
- Consumes (ada): `Pins.promotingRefusal`, `strictCommands`, `Pins.ReadPromoting`, `Pins.ClearPromoting`, `markerMaxAge`.
- Produces: tidak ada nama baru yang dipakai task lain. Teks kedaluwarsa `checkResume` berisi P178 (D13b menggantinya dengan P158).

#### N-1: `mysql.setReplicationFilter` masuk himpunan catatan promote

Hari ini: `SetReplicationFilter` menjalankan `STOP REPLICA`, filter, lalu `START REPLICA` (`A/replication.go:551-568`), dan perintah itu tidak ada di `promotingGuarded` (`A/promoting_guard.go:22-30`). Pada kandidat yang sudah terbuka dan kanalnya masih terpasang, perintah itu menerapkan tulisan master lama di atas tulisan kandidat sendiri.

Aturan: `"mysql.setReplicationFilter": true` ditambahkan ke `promotingGuarded`. Tidak ada teks baru (P107/P108 dengan nama perintah itu). Server karantina tetap dikecualikan (`strictProtected`, `A/strict.go:78`).

- [ ] **Step 1: Timbang dulu (N-1)**; jawab di laporan, dari kode, sebelum menulis:
  1. Perintah agent mana saja yang bisa menjalankan `START REPLICA` (`grep -n 'START REPLICA' internal/agent`)? Untuk tiap perintah: ada di `promotingGuarded`, atau dikecualikan dengan alasan (`mysql.promote`: kelanjutan promote itu sendiri; `mysql.repoint`: menolak selagi sumber yang dipin menjawab bisa ditulis, dan dengan transaksi sendiri hanya memindah pin). **Berhenti dan lapor** bila ada perintah ketiga di luar himpunan.
  2. Alur panel jujur mana yang mengirim `mysql.setReplicationFilter` ke pemegang catatan promote (yang diketahui: langkah pertama Tambah database, `P/change_databases.go:300`; "Lepas database" tanpa hapus data, `:384-393`; langkah filter Buat replika)? Sesudah perubahan ini masing-masing gagal dengan P107 di langkah itu; D0b menolaknya di awal.
  3. Apakah ada langkah pekerjaan promote sendiri (maju, "Ulangi", batal) yang mengirim perintah ini ke kandidat? Bila ada: **berhenti dan lapor** (penolakan ini akan memutus promote).
- [ ] **Step 2 (N-1):** Test gagal, lalu implementasi:
  - `TestPromotingGuardRefusesSetReplicationFilter`: replika dan unassigned × catatan terbaca (P107 dengan `mysql.setReplicationFilter`) dan tidak terbaca (P108); tidak ada pernyataan MySQL terkirim; server karantina → diteruskan ke gerbang ketat.
  - `TestEveryReplicationStarterIsGuardedOrExempt`: daftar di test = jawaban Step 1 butir 1; tiap nama ada di `promotingGuarded` atau di daftar pengecualian beralasan; perintah terdaftar baru yang handler-nya memuat `START REPLICA` membuat test ini gagal (pindai sumber paket seperti `TestEveryRegisteredCommandClassified`).
  - mysqld sungguhan, `TestMarkerHolderFilterStartsNoReplication` (dua instance, di bawah 9 menit): kandidat dibuka promote darurat yang dihentikan sebelum `RESET REPLICA ALL`; master lama dinyalakan lagi, satu transaksi baru di sana; `mysql.setReplicationFilter` ke kandidat → ditolak; `gtid_executed` kandidat tidak berubah dan penerima replikanya tidak berjalan.
  `go test ./internal/agent/drivers/mysql/ -run 'TestPromotingGuardRefusesSetReplicationFilter|TestEveryReplicationStarterIsGuardedOrExempt' -race -count=1` → FAIL; implementasi; → PASS. Lalu `-run 'TestMarkerHolderFilterStartsNoReplication' -count=1 -timeout 9m`.

#### N-3: catatan promote yang kedaluwarsa tidak lagi dihapus

Hari ini: `checkResume` menolak kelanjutan di atas catatan berumur lebih dari satu jam **dan menghapusnya** (`A/promote.go:549-557`). Sejak gelombang perbaikan catatan itulah yang menjaga tulisan kandidat (`promotingRefusal`); `mysql.promote` apa pun yang dikirim ke server yang bisa ditulis sesudah satu jam menghapusnya, dan `mysql.dropDatabases` berikutnya lolos.

Untuk apa batas umur itu: catatan yang ditinggalkan percobaan yang tidak pernah membuka tulis tidak boleh, jauh kemudian, membuat server yang dibuka dengan cara lain dilanjutkan tanpa pemeriksaan. Tujuan itu dipenuhi **penolakannya**; penghapusan tidak menambah apa pun (percobaan berikutnya ditolak juga, dengan kalimat "tanpa catatan promote"). Jalur terverifikasi sesudah **Kunci kembali** menulis catatan baru sendiri.

Aturan: cabang kedaluwarsa menolak dengan P178 dan **tidak** memanggil `ClearPromoting`. Sesudah task ini catatan promote hanya dihapus oleh: `finishPromote`, `restore` yang membuktikan tidak ada tulisan sendiri, `settleRebuilt`. (D3 dan D4 kelak menambah dua tempat, masing-masing sesudah bukti atau atas keputusan root: bukti **Start replika** atau `mysql.repoint` tanpa selisih pada server yang ditahan, dan `set-role master`.)

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P178 (sementara; D13b menggantinya dengan P158) | `catatan promote dari %s sudah kedaluwarsa (%s); promote ditolak, dan catatan itu tetap disimpan. Bila tidak ada aplikasi yang menulis ke server ini, kunci kembali replika ini (mysql.setReadOnly on) lalu ulangi promote` | `mysql.promote` ke server bisa ditulis, catatan dari master lama itu berumur lebih dari satu jam | **Kunci kembali**, lalu "Ulangi" (seperti teks hari ini) |

- [ ] **Step 3: Timbang dulu (N-3):** (1) Adakah jalur promote yang **bergantung** pada catatan kedaluwarsa itu hilang (`grep -n 'ReadPromoting\|ClearPromoting' A/*.go`)? Yang diharapkan: tidak ada; jalur terverifikasi menimpa catatan (`WritePromoting`). Bila ada: **berhenti dan lapor**. (2) Catatan yang tinggal selamanya pada replika baca-saja yang tidak pernah terbuka: perintah mana yang lalu ditolak P107, dan apa jalan keluarnya hari ini ("Ulangi" pekerjaan promote → jalur terverifikasi → `restore` menghapusnya)? Tulis di laporan. Bila pekerjaan promote itu sudah tidak bisa diulangi: sesudah D3 agent menahan server itu (pin replika, catatan promote, kedua bendera ON) dan jalan keluarnya **Start replika** berbukti di halaman replikanya (D4, D5), yang menghapus kedua catatan bila server itu tidak memuat apa pun di luar masternya; sampai D3 dan D4 masuk keadaan itu seperti hari ini (P107), dan itu dicatat di laporan, bukan dibangun di sini.
- [ ] **Step 4 (N-3):** Test gagal, lalu implementasi: `TestExpiredMarkerRefusedAndKept` (P178 kata demi kata; berkas catatan sama byte demi byte); `TestExpiredMarkerStillGuardsLoads` (sesudah penolakan itu `mysql.dropDatabases`, `mysql.cloneFrom`, `mysql.setReplicationFilter` tetap P107); `TestRelockThenVerifiedPromoteOverwritesOldMarker`.
  `go test ./internal/agent/drivers/mysql/ -run 'TestExpiredMarker|TestRelockThenVerifiedPromoteOverwritesOldMarker' -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 5: Regresi dan commit.** `go test ./internal/agent/... -race -count=1 -timeout 10m` (tanpa test mysqld sungguhan), lalu dua commit: `fix(agent): refuse setReplicationFilter on a server holding a promoting marker`; `fix(agent): an expired promoting marker is refused, not removed`.
- [ ] **Step 6: Ujung ke ujung bersama D0b.** Dengan task ini saja "Lepas database" tanpa hapus data pada kandidat promote terkirim gagal di langkah filternya dengan P107; D0b menolaknya di awal dengan teks panel. **Bila D0b sudah masuk:** jalankan e2e panel sekali, tiap test dengan polanya sendiri (`grep -n 'func TestE2E' internal/panel/*_test.go`; `go test ./internal/panel/ -run '<nama>' -count=1 -timeout 9m`), dan tulis hasilnya di laporan. **Bila belum:** tulis di laporan bahwa e2e bersama belum dijalankan; pelaksana D0b menjalankannya.

### Task D0a-2: Agent: kunci promote kandidat tidak lagi hilang oleh perubahan peran; `unlock-master` pada server bukan master (N-2, N-6)

Ruling R113; bentuknya dikukuhkan R114 butir 7. Sumber: laporan periksa ulang
gelombang perbaikan, sisi agent (N-2 Penting, N-6 Kecil). Dibangun sesudah D0a-1 di
jalur agent; tidak bergantung pada rancangan tambahan. Task ini menambah satu
pertanyaan root (`unlock-master` pada server bukan master) dan ditinjau sendiri.

**Files:**
- Modify: `A/pins.go` (`SetRole` `:519-561`, `RoleWrittenLockKeptError` `:565-575`, `settleRebuilt` `:817`), `A/quarantine.go` (`requarantine` `:206-215`), `A/promote_files.go` (`ClearCandidateLock` `:388`, komentarnya), `A/configure.go` (`configureLockedErr` `:231`, `textConfigureStaleLock` `:249`), `internal/agent/cli.go` (`mainUnlockMaster` `:1013`, `mainSetRole` `:571`)
- Test: `A/pins_test.go`, `A/configure_test.go`, `A/quarantine_test.go` (atau berkas test karantina yang ada), `internal/agent/cli_test.go`

**Interfaces:**
- Consumes (ada): `Pins.ClearCandidateLock`, `Pins.ReadLock`, `Pins.flockLock`, `CLILockCandidate`, `clearLock`.
- Produces: tidak ada nama baru yang dipakai task lain. `RoleWrittenLockKeptError` (P105) **dihapus**. `textConfigureStaleLock` berisi P177.

Hari ini (gelombang perbaikan): `SetRole` ke replika atau karantina menghapus kunci promote kandidat (`A/pins.go:556-561`), `requarantine` juga (`A/quarantine.go:210`). Akibatnya: sesudah root mengubah peran master lama di tengah promote (langkah tangan 4 README: `set-role quarantined`) lalu membatalkannya dengan `set-role master` (petunjuk batal C2), tidak ada kunci lagi: `mysql.setReadOnly{off}` dari panel ("Buka kunci master") dan `unlock-master` membuka master lama itu tanpa pemeriksaan kandidat dan tanpa pertanyaan C9. Sebelum gelombang itu berkas kunci ikut kembali bersama peran, penjaga mengunci lagi, dan hanya `mysql.unlockPromote` (memeriksa kandidat) atau `unlock-master` (C9) yang membuka.

Aturan yang dibangun (tidak ada keputusan yang lebih longgar daripada sebelum gelombang itu):
1. **Perubahan peran tidak menyentuh berkas kunci.** `SetRole` tidak lagi memanggil `ClearCandidateLock`; `RoleWrittenLockKeptError` dan P105 dihapus; `mainSetRole` kembali tanpa cabang itu. `requarantine` tidak lagi menghapusnya: ia tidak membaca master baru (hanya mencocokkan sumber yang dipin), jadi di sana kunci itu **tidak terbukti** usang, dan lewat jalan itu (karantina tangan → karantina ulang dari panel → `set-role master`) kelonggaran N-2 akan kembali. Ini menyimpang dari daftar "perbaikan terkecil" peninjau; alasannya kalimat di atas.
2. **Kunci kandidat dihapus tanpa membuka apa pun hanya di tempat ia terbukti usang:** `PromoteToMaster` (sudah; server ini menjadi master promosinya sendiri: I-1) dan `settleRebuilt` (baru: isi server diganti di bawah persetujuan root; sebelum pin replika ditulis, bersama catatan promote). `selfQuarantine` tetap menghapusnya seperti sebelum gelombang (master baru terbaca bisa ditulis dan memuat transaksi server ini).
3. **Root menghapus kunci usang dengan `unlock-master`, yang selalu bertanya.** Pada server yang dipin replika, karantina atau unassigned yang memegang kunci **kandidat** yang terbaca, `unlock-master` hari ini menolak ("unlock-master hanya untuk master …"). Baru: ia bertanya P174; "ya" → peran dan kunci dibaca ulang seperti cabang C9 (berubah → `setRoleChanged`/`unlockMasterLockChanged`), berkas kunci dihapus di bawah flock, **tidak ada pernyataan MySQL yang dikirim**, keluaran P175. `--ya` melewati pertanyaan dan mencetak P176. Kunci `cli` pada replika atau karantina, berkas kunci tidak terbaca pada server bukan master, dan semua cabang master: **tidak berubah**.
4. **`mysql.configure` di bawah kunci kandidat** (`configureLockedErr`): replika, karantina **dan unassigned** → P177 (menggantikan P106, dan `errConfigureLocked` di unassigned: N-6). Master → `errConfigureLocked` seperti sekarang.

Yang dijawab aturan ini:
- *Bangun ulang master lama yang dikarantina dengan tangan, saat pengangkatan `configure` bertemu kunci yang berdiri* (metode clone): langkah itu ditolak dengan P177; root menjalankan `unlock-master` di server itu (ditanya P174, kunci dihapus, MySQL tetap baca-saja di bawah penjaga karantina); "Ulangi" meneruskan bangun ulang. Tidak buntu, dan master tidak perlu dibuka. Metode dump tidak memasang plugin dan tidak bertemu kunci itu; `settleRebuilt` menghapusnya di akhir.
- *N-2:* sesudah `set-role quarantined` atau `set-role replica` lalu `set-role master`, kunci berdiri: penjaga mengunci lagi, `mysql.setReadOnly{off}` ditolak `Allow`, `unlock-master` bertanya C9. Bila root lebih dulu menghapus kunci itu pada server bukan master, ia sudah ditanya P174, yang menyebut kandidat yang sama dan akibat yang sama.
- *N-6:* di unassigned P177 menyebut jalan yang bekerja di sana.
- *Harganya untuk operator:* satu perintah root lagi (`unlock-master`, satu pertanyaan) pada bangun ulang metode clone atas server yang dikarantina, dijadikan replika atau dilepas perannya **dengan tangan** selagi kunci promote berdiri. Karantina oleh panel (`selfQuarantine`) tidak terkena, **dengan satu pengecualian:** bila penghapusan kunci di dalam `mysql.quarantine` gagal sesudah pin karantina ditulis (`A/promote_lock.go:1187-1190`, `A/quarantine.go:163-166`), hari ini "Ulangi" panel menyembuhkannya di `requarantine` (`A/quarantine.go:206-215`); sesudah task ini tidak, dan bangun ulang metode clone atas server itu bertemu P177 dan satu pertanyaan root (P174). P177 menyebut jalan yang bekerja di sana.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P174 | `Server ini dipin sebagai %s dan masih menyimpan kunci promote untuk kandidat %s (tenggat %s) dari saat ia menjadi master. Perintah ini hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan kandidat itu bila kelak dipin master lagi; bila kandidat itu sudah menjadi master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: ` | `unlock-master` tanpa `--ya`, pin replika, karantina atau unassigned, kunci kandidat terbaca | "ya", atau batal (`unlockMasterCancelled`) |
| P175 | `Kunci promote lama dihapus. MySQL server ini tidak diubah.` | sesudah "ya" atau `--ya` di keadaan P174 | selesai |
| P176 | `Perhatian: kunci promote untuk kandidat %s (tenggat %s) dihapus dari server yang dipin %s tanpa memeriksa kandidat itu; MySQL server ini tidak diubah.` | `unlock-master --ya` di keadaan P174 | tidak ada |
| P177 (menggantikan P106) | `server ini dipin sebagai %s dan masih menyimpan kunci promote dari saat ia menjadi master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Hapus kunci lama itu di server ini dengan sudo dbpanel agent unlock-master (di server yang bukan master perintah itu bertanya dulu, hanya menghapus kunci, dan tidak membuka MySQL), lalu ulangi` | `mysql.configure` dengan plugin clone, kunci kandidat berdiri, pin replika, karantina atau unassigned | `unlock-master` (P174), lalu ulangi pekerjaan panelnya |

- [ ] **Step 1: Timbang dulu**; jawab di laporan sebelum menulis:
  1. Untuk tiap jalur berikut, apa yang terjadi **sebelum** gelombang (`git show 45f5694:internal/agent/drivers/mysql/pins.go`, `…/quarantine.go`, `…/configure.go`, `…:internal/agent/cli.go`) dan apa sesudah task ini; tidak boleh ada baris yang lebih longgar: (a) master terkunci → `set-role quarantined` → `set-role master` → "Buka kunci master" panel; (b) sama dengan `unlock-master`; (c) master terkunci → `set-role replica` → `set-role master`; (d) master terkunci → `set-role quarantined` → `mysql.quarantine` dari panel → `set-role master`; (e) master terkunci → `set-role unassigned` → "Siapkan master" panel; (f) master terkunci → `mysql.quarantine` dari panel yang penghapusan kuncinya gagal sesudah pin karantina ditulis (`clearLock` gagal, `A/promote_lock.go:1187-1190`) → "Ulangi" panel (`requarantine`) → bangun ulang metode clone: sebelum gelombang kunci itu tinggal; sesudah gelombang `requarantine` menghapusnya; sesudah task ini kunci itu tinggal, `mysql.configure` dijawab P177, dan `unlock-master` (P174) menghapusnya. Untuk (f) tulis juga apa yang dilihat operator di tiap langkah.
  2. Siapa saja yang membaca berkas kunci pada server **bukan** master (`grep -n 'ReadLock' internal/agent`)? Adakah pembaca selain `configureMayLift` yang menolak sesuatu di sana tanpa jalan keluar? Bila ada: **berhenti dan lapor**.
  3. Apakah `requarantine` membaca master baru sebelum menghapus kunci? (Yang terbaca di `b4b2fe2`: tidak.) Bila ternyata ya dan membuktikannya dipromosikan, penghapusan di sana boleh tinggal; tulis buktinya.
  4. Urutan di `settleRebuilt`: kunci dan catatan promote dihapus **sebelum** pin replika ditulis; proses yang berakhir di antaranya meninggalkan server karantina tanpa kunci (lebih ketat, bukan lebih longgar).
  5. README, langkah tangan 4 dan petunjuk batal C2 (`set-role master, lalu unlock-master`): masih benar kata demi kata sesudah task ini? (Ya bila C9 kembali ditanyakan; catat untuk D20.)
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestSetRoleKeepsCandidateLock`: ke replika, karantina, unassigned, dan kembali ke master → berkas kunci sama byte demi byte.
  - `TestOldMasterRelockedAfterRoleRoundTrip`: jalur (a) sampai (d) Step 1: sesudah `set-role master` satu putaran penjaga mengunci lagi; `mysql.setReadOnly{off}` ditolak `Allow` karena kunci; `unlock-master` menanyakan C9 dengan kandidat yang sama.
  - `TestRequarantineKeepsCandidateLock`; `TestQuarantineLockRemovalFailureEndsAtP177` (jalur (f) Step 1: kunci tinggal sesudah `mysql.quarantine` yang gagal menghapusnya dan sesudah `requarantine`; `mysql.configure` dengan plugin clone → P177; `unlock-master` → P174, "ya" → berkas hilang; `mysql.configure` lalu diterima).
  - `TestSettleRebuiltClearsCandidateLock` (kunci `cli` dan berkas tidak terbaca tetap); `TestPromoteToMasterClearsCandidateLock` (yang ada tetap hijau).
  - `TestUnlockMasterOnNonMasterRemovesCandidateLockOnly`: replika, karantina, unassigned × ("ya" → berkas hilang, **tidak ada sambungan MySQL dibuka**, P175; jawaban lain → `unlockMasterCancelled`, berkas tetap; peran atau kunci berubah selagi ditanya → ditolak, berkas tetap; `--ya` → P176 lalu P175); P174, P175, P176 kata demi kata.
  - `TestUnlockMasterOnNonMasterOtherLocksAsToday`: kunci `cli` pada replika dan karantina; berkas tidak terbaca; tanpa kunci → penolakan hari ini, kata demi kata.
  - `TestConfigureStaleLockTextP177`: tiga peran; master tetap `errConfigureLocked`.
  - `TestP105Gone`: `mainSetRole` tidak punya cabang "peran ditulis, kunci tertinggal".
  `go test ./internal/agent/... -run 'TestSetRoleKeepsCandidateLock|TestOldMasterRelockedAfterRoleRoundTrip|TestRequarantineKeepsCandidateLock|TestQuarantineLockRemovalFailureEndsAtP177|TestSettleRebuiltClearsCandidateLock|TestPromoteToMasterClearsCandidateLock|TestUnlockMasterOnNonMaster|TestConfigureStaleLockTextP177|TestP105Gone' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Regresi dan commit.** `go test ./internal/agent/... -race -count=1 -timeout 10m` (tanpa test mysqld sungguhan), lalu commit: `fix(agent): a role change keeps a candidate's promote lock; unlock-master removes a stale one after asking`.

Kecil yang ditinggalkan (dari laporan periksa ulang sisi agent): N-5 (master baru dengan berkas kunci tidak terbaca dikunci lagi; jalan keluarnya P82 ada); N-7 (teks gagal `ClearLock` sesudah penjaga tersangkut lebih dari 10 detik); N-8 (`test_driver.sh` tidak menolak `-skip`).

### Task D0b: Panel: temuan periksa ulang gelombang perbaikan yang berdiri sendiri (N-1, P4, P61, N2)

Ruling R113. Sumber: laporan periksa ulang gelombang perbaikan, sisi panel (P4/I1
Penting; P61; N2 Kecil) dan sisi agent (N-1, bagian panelnya). S1 **bukan** di
sini (D15, D17).

**Files:**
- Modify: `P/change_databases.go` (`StartRemoveDatabases` `:129-144`), `P/promote.go` (`refuseRetryWhileLockMayStand` `:278`), `P/promote_lockrecord.go` (`PromoteLock` `:193-219`), `internal/panel/monitor/monitor.go` (`PromoteLock` `:224`), `internal/panel/monitor/alerts.go` (`KindMasterLocked` `:226-241`, teks `:1173-1224`), `P/controls.go` (`refuseCandidateDetach` `:180`, `msgDeletePromoteUnfinished` `:287`)
- Test: `P/promote_candidate_test.go`, `P/change_databases_test.go`, `P/controls_hold_test.go`, `internal/panel/monitor/texts_test.go`, `internal/panel/monitor/alerts_test.go`

**Interfaces:**
- Consumes (ada): `refuseCandidateLoad(serverID, what)`, `lockCandidates`, `supersededBy`, `PromoteUnfinishedError`.
- Produces:
  ```go
  // monitor.PromoteLock gains:
  //   ActiveJob string // the lock record's promote job is queued, running
  //                    // or waiting: its own run decides about the lock (P179)
  ```
  `msgDeletePromoteUnfinished` berisi P180.

Aturan:
- **N-1:** `StartRemoveDatabases` memanggil `refuseCandidateLoad(replicaServerID, "Lepas database")` **selalu**, tidak hanya dengan `dropData`. `refuseWhileLockMayStand` tetap hanya dengan `dropData`. "Ulangi" dan "Setujui" pekerjaan `remove_databases` tanpa hapus data juga lewat `refuseCandidateLoad`.
- **P4:** `PromoteLock` tidak lagi melewati catatan kunci yang pekerjaannya antre, berjalan atau menunggu: ia mengembalikan `ActiveJob`. `master_locked` memakai P179 untuknya. Pesan yang dikirim Telegram saat peringatan dibuka selagi promote berjalan adalah P179, yang juga benar sesudah pekerjaan itu berakhir (kalimat terakhirnya); perubahan pesan kemudian ke P53, P117 atau P118 tetap tidak mengirim ulang, seperti hari ini.
- **P61 → P180:** kalimat "lalu hapus server ini" dicabut.
- **N2:** `refuseCandidateDetach` mengembalikan P6 hanya bila `serverID` adalah kandidat pekerjaan itu; untuk replika lain pekerjaan yang berubah tidak menahan apa pun, dan tidak ada perintah yang sudah terkirim sebelum penolakan.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P179 | `Master ini dikunci oleh promote yang sedang berjalan (pekerjaan %s). Tunggu sampai pekerjaan itu berakhir, dan jangan jalankan sudo dbpanel agent unlock-master selama itu. Bila sesudah pekerjaan itu berakhir master masih terkunci, buka pekerjaan itu di panel dan ikuti petunjuknya.` | `master_locked` pada master yang catatan kuncinya milik pekerjaan promote yang aktif (halaman, daftar peringatan, Telegram) | tunggu; lalu halaman pekerjaan (P53, P117, P118 atau T12b di sana) |
| P180 (menggantikan P61) | `Server ini belum bisa dihapus: promote di topologinya (pekerjaan %s) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan.` | **Hapus server** (dan Hapus tanpa karantina) pada master atau master lama promote terkirim yang belum tuntas | "Ulangi"; sesudahnya tombol hapus mengikuti aturannya sendiri |

- [ ] **Step 1: Timbang dulu**; jawab di laporan sebelum menulis:
  1. (N-1) Langkah mana dari `remove_databases` tanpa hapus data yang sampai ke agent (`mysql.stopReplica`, `mysql.setReplicationFilter`, `mysql.startReplica`, `P/change_databases.go:384-393`)? Lewat mana "Ulangi" dan "Setujui" pekerjaan itu diperiksa (`refuseRetryWhileLockMayStand`, `P/promote.go:278`): apakah jenis pekerjaan ini sudah termasuk, atau hanya dengan hapus data?
  2. (N-1) Tombol lain yang mengirim perintah penjalan replikasi ke kandidat promote terkirim yang belum tuntas: **Start replika** (`P/controls.go:41`), pekerjaan pengetatan TLS (`P/tls.go:640-690`). Keduanya ditolak agent dengan teks yang benar; **tidak** ditambah penolakan panel di sini (D5 dan D13a mengurus teksnya). Catat bila ada yang ketiga.
  3. (P4) Kapan `master_locked` terbuka selagi promote terencana berjalan (langkah "Kunci master" sampai pengiriman), dan apa yang menutupnya saat promote berhasil? Apakah pemberitahu mengirim ulang saat pesan berubah (`internal/panel/notify/notifier.go:370-413`: tidak)? Bila ternyata peringatan itu **tidak pernah** terbuka selama pekerjaan aktif, tulis buktinya dan tetap bangun `ActiveJob` (P179 lalu cabang mati yang aman, dengan test).
  4. (P4) `PromoteLock` dipanggil dengan kunci Monitor dipegang dan hanya membaca store: `ActiveJob` tidak menambah pembacaan view.
  5. (P61) Sesudah "Ulangi" yang berakhir "sudah berakhir", apa jawaban **Hapus server** berikutnya untuk master (aturan lain yang ada)? P180 tidak menjanjikannya.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestRemoveDatabasesWithoutDropRefusedOnCandidate`: P110 dengan "Lepas database" (terkirim; lewat titik; digantikan → P111); tidak ada perintah agent terkirim; "Ulangi" dan "Setujui" pekerjaan lama juga ditolak; pada replika lain di topologi yang sama diterima.
  - Celah uji peninjau: `TestCandidateLoadRefusedWhilePromoteUnfinished` mendapat sub-kasus `PastPoint` dan "Setujui".
  - `TestPromoteLockReportsActiveJob` (antre, berjalan, menunggu); `TestMasterLockedAdviceVariants` mendapat P179 kata demi kata; `TestMasterLockedOpensWithP179DuringRunningPromote`: pesan peringatan saat dibuka (yang diambil pemberitahu) adalah P179, bukan `masterLockedAdvice`; sesudah pekerjaan berakhir "selesai sebagian" dan terkirim → pesan menjadi P117.
  - `TestDeleteUnfinishedPromoteTextP180` (kata demi kata; tidak memuat "lalu hapus server ini").
  - `TestDetachOtherReplicaNotHeldByChangedJob`: pekerjaan promote berubah di antara pembacaan dan `startMu` → replika lain dilepas; kandidat → P6; pada kedua kasus tidak ada `mysql.stopReplica` terkirim sebelum penolakan.
  `go test ./internal/panel/orchestrator/ ./internal/panel/monitor/ -run 'TestRemoveDatabasesWithoutDropRefusedOnCandidate|TestCandidateLoadRefusedWhilePromoteUnfinished|TestPromoteLockReportsActiveJob|TestMasterLockedAdviceVariants|TestMasterLockedOpensWithP179|TestDeleteUnfinishedPromoteTextP180|TestDetachOtherReplicaNotHeldByChangedJob' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Ujung ke ujung bersama D0a-1.** Dengan D0a-1 saja "Lepas database" tanpa hapus data pada kandidat promote terkirim gagal di langkah filternya dengan P107 dari agent; task ini menolaknya di awal dengan teks panel. **Bila D0a-1 sudah masuk:** jalankan e2e panel sekali, tiap test dengan polanya sendiri (`grep -n 'func TestE2E' internal/panel/*_test.go`; `go test ./internal/panel/ -run '<nama>' -count=1 -timeout 9m`), dan tulis hasilnya di laporan. **Bila belum:** tulis di laporan bahwa e2e bersama belum dijalankan; pelaksana D0a-1 menjalankannya.
- [ ] **Step 4: Commit** (tiga): `fix(panel): refuse Lepas database without drop on the candidate of an unfinished promote`; `fix(panel): master_locked names the running promote instead of unlock-master`; `fix(panel): P61 no longer promises a delete; detach of another replica is not held by a changed job`.

Kecil yang ditinggalkan (dari laporan periksa ulang sisi panel): N3 (gerbang dan konfirmasi diminta sebelum penolakan P110/P112), N4 (P116 diikuti T14t tanpa anteseden), N5 (P122 diikuti T28), N6 (P6 di halaman server), dan butir "LEFT" lain di laporan itu. N4 dan N5 masuk daftar teks pemilik di D20.

### Task D0c: Agent: pemegang catatan promote tidak menjalankan replikasi sendiri saat MySQL menyala; `mysql.restart` di himpunan catatan promote

Temuan pelaksana D0a-1, sejenis N-1. Tidak ada di rancangan. Nomor baris di
task ini diukur di `01559e2`; cari namanya, bukan nomornya.

Yang terjadi hari ini, dari kode: promote menulis catatan promote, menghentikan replikasi, membuka tulis (`SET PERSIST read_only = OFF`, `A/promote_open.go:122-123`), dan baru di `finishPromote` menghapus kanal (`RESET REPLICA ALL`, `A/promote.go:1059`). Di antara pembukaan dan penghapusan itu kanal masih ada, dan MySQL menjalankan kanal yang ada tiap kali ia menyala: tidak ada `skip_replica_start` di `internal/` (`grep -rn 'skip_replica_start\|skip_slave_start' internal/`). Kode sudah mengakuinya (`checkResume`, `A/promote.go:536-541` dan `:565-573`: "Replication running under a valid marker was started again by a MySQL restart"): replikasi itu dihentikan dan promote diteruskan, dengan satu baris `Warn` di log agent. Jadi MySQL kandidat yang menyala ulang di jendela itu, karena host reboot atau karena `mysql.restart` dari panel, menerapkan tulisan master lama yang kembali di atas tulisan kandidat sendiri. `mysql.restart` (`A/configure.go:76-92`) tidak lewat `d.allow`: ia hanya memanggil `Pins.AllowRestart` (`A/pins.go:1067`), yang membatasi pin master saja, jadi `promotingRefusal` (dipanggil dari `Pins.Allow`, `:901`) tidak pernah melihatnya.

Dua keputusan (pengendali, sesudah temuan itu; dikoreksi R124 sesudah pemeriksaan task ini):

1. **Jalan panel:** `mysql.restart` masuk `promotingGuarded` dan diperiksa di `AllowRestart` **hanya pada pin replika dan unassigned**: di sana ia ditolak pada pemegang catatan promote, dengan teks yang sama seperti perintah lain di himpunan itu (P107, tidak terbaca P108; sesudah D4 dan D13a: P183, P182, P184). **Pin master tidak ditolak oleh catatan promote** (R124/B1): dua jalan keluar teks itu tidak ada pada master (pekerjaan promotenya sudah berakhir, atau "Ulangi"-nya menjawab "sudah dipromosikan", `A/promote.go:96-121`; `set-role quarantined` membuat master itu baca-saja, dan master tidak punya sumber untuk dimuat ulang). Restart MySQL sebuah master sama dengan reboot-nya, dan itu dijaga keputusan 2 dan aturan 4a. Pin karantina: gerbang ketat, seperti hari ini.
2. **Jalan reboot (tanpa panel, juga selagi agent mati):** selama catatan promote ada di berkas, MySQL server itu menyimpan `skip_replica_start = ON` (`SET PERSIST_ONLY`), jadi MySQL sendiri yang tidak menjalankan kanal saat menyala. Agent memasangnya **sebelum** pernyataan pembuka pertama dikirim (tanpa itu tulis tidak dibuka) dan penjaga memasangnya pada pemegang catatan lain; penjaga melepasnya (`RESET PERSIST`) sesudah catatan itu hilang, dan pada server berpin master baru sesudah MySQL menjawab bahwa tidak ada kanal replikasi (aturan 4a). `START REPLICA` yang eksplisit tetap bekerja selagi nilai itu tersimpan, jadi "Ulangi", `restore` dan bangun ulang tidak berubah.

Yang ditimbang dan tidak dipilih untuk jalan reboot: (b) penjaga menghentikan replikasi yang ditemukannya berjalan: tidak berlaku selagi agent mati, dan yang sudah diterapkan tidak bisa ditarik; dipakai di sini hanya sebagai jaring kedua (aturan 5). (c) membuat kanal tidak bisa tersambung saat pembukaan: mengubah urutan promote di titik tanpa balik, `restore` kehilangan sumbernya, dan penerap relay log tetap menyala sendiri.

**Harganya untuk operator:**

1. Server yang tidak bisa menyimpan nilai itu tidak lagi bisa dipromosikan dari panel: promote ditolak sebelum tulis dibuka dengan P190, sampai sebabnya diperbaiki di server itu. Yang bisa mengalaminya: (a) MySQL yang **sudah ada sebelum dbpanel** dan disambungkan lewat "Hubungkan MySQL" dengan akun buatan tangan yang tidak diberi `SYSTEM_VARIABLES_ADMIN` dan `PERSIST_RO_VARIABLES_ADMIN`. `mysql.connect` menyimpan akun seperti itu walau haknya kurang, kecuali pada server karantina (`A/connect.go:143-153`); halaman server menampilkan GRANT yang kurang (`web/templates/server_detail.html:258-278`), tetapi hanya "Siapkan master" dan pemasangan sertifikat yang ditolak karenanya (`P/prepare_master.go:86`, `P/tls.go:78`). `PERSIST_RO_VARIABLES_ADMIN` sudah ada di daftar wajib agent (`A/connect.go:33`), tetapi sampai task ini tidak ada kode yang memakai `SET PERSIST_ONLY`, jadi replika seperti itu hari ini bisa dipromosikan. (b) Server yang operatornya memasang `persisted_globals_load=OFF` (sudah disebut batas di `README.md:5168`). **MySQL yang dipasang dbpanel tidak terkena:** agent masuk sebagai root lewat socket (`OpenDB`, `A/conn.go:63`) atau sebagai `dbpanel_admin` dengan `GRANT ALL PRIVILEGES` (`A/install.go:595`). Pada promote darurat (master lama mati) ini berarti tidak ada server yang bisa ditulis sampai administrator MySQL menjalankan yang disebut ekor P190 di kandidat; tidak ada perintah dbpanel yang bisa memberi hak itu di sana (`grant-admin` dan `reset-admin` hanya berjalan pada server karantina, `internal/agent/cli_admin.go:166-180`). Keamanan dipilih di atas kemudahan (R122): membuka tulis tanpa pengaman ini meninggalkan jalan ke tulisan master lama yang diterapkan di atas tulisan kandidat.
2. **Resync ulang** dan **Buat replika** ke pemegang catatan promote berpin replika atau unassigned ditolak agent satu langkah lebih awal bila langkah konfigurasinya butuh restart.
3. Sesudah promote yang dibatalkan, bila pelepasan langsung gagal, MySQL yang menyala ulang sebelum putaran penjaga berikutnya meninggalkan replika itu "Berhenti" sampai **Start replika** ditekan. Bila nilai itu tertinggal lebih lama (berkas pengamannya hilang, agent dicopot selagi nilai itu tersimpan, atau `RESET PERSIST` terus gagal), replika itu "Berhenti" **sesudah tiap kali MySQL menyala ulang**, sampai `RESET PERSIST skip_replica_start` dijalankan dengan tangan; **Start replika** menjalankannya lagi tiap kali, dan tidak ada teks panel yang menyebut sebabnya (kalimat README, D20).
4. Selama sebuah server memegang catatan, penjaganya membuka MySQL dan membaca nilai yang tersimpan di tiap putaran. Server tanpa catatan tidak membayar apa pun.

**Files:**
- Create: `A/replica_start.go`, `A/replica_start_test.go`
- Modify: `A/promote.go` (`openWrites` `:592`, di antara `STOP REPLICA` `:677` dan `opening = true` `:683`; `openOwnWrites` `:498`; pemanggil `checkResume` `:542`; `restoreAs` `:630`; `finishPromote` `:1051`), `A/promote_lock.go` (`GuardTick`; `guardRaceHook` `:884`), `A/pins.go` (`AllowRestart` `:1067`), `A/promoting_guard.go` (`promotingGuarded`), `A/driver.go` (`Driver` `:25`: medan `replicaStartMu`)
- Test: `A/replica_start_test.go`, `A/promote_test.go` (atau berkas test promote yang ada), `A/promoting_guard_test.go`, `A/pins_test.go`

**Interfaces:**
- Consumes (ada): `Pins.ReadPromoting`, `Pins.promotingRefusal`, `writeJSON`, `readJSON`, `Driver.PromoteRequestPending`, `promoteMu`, `warnLimited`, `warnEvery`, `currentStatus`, `restoreAs`, `promoteCrash`, `guardRaceHook`.
- Produces:
  ```go
  // ReplicaStartOffFile, in the pin directory (synced on write): this
  // agent asked MySQL to persist skip_replica_start=ON.
  const ReplicaStartOffFile = "replica-start-off"

  // replicaStartOff is that file.
  //   Preexisting: the value was already persisted ON before the agent
  //   asked; the agent then never removes it. A persisted OFF is not ON.
  //   RanAt, RanIO, RanSQL: the guard found replication running on a
  //   writable holder and stopped it (rule 5). Written once, never
  //   overwritten, gone with the file. The resume prints P191 from them.
  type replicaStartOff struct {
      At          time.Time
      Preexisting bool
      RanAt       time.Time
      RanIO       string
      RanSQL      string
  }

  // replicaStartMu (a field of Driver) is held by ensureReplicaStartOff
  // and by releaseReplicaStartOff for the whole of each: the file and the
  // statements. The guard takes it under promoteMu; the Pins locks are
  // taken inside it; it is never taken while a Pins lock is held.
  replicaStartMu sync.Mutex

  // replicaStartOffWanted: a promote record is on file or cannot be read
  // (Task D3 adds: or a hold record).
  func (p *Pins) replicaStartOffWanted() bool

  // ensureReplicaStartOff makes MySQL's next start leave replication
  // stopped. It keeps no answer in memory: every call reads what MySQL
  // has persisted. Persisted ON with the file there: nothing is sent.
  // Persisted ON without the file: the file is written with Preexisting.
  // Otherwise: the file, then SET PERSIST_ONLY skip_replica_start = ON,
  // then the value read back as persisted ON. Last, in every case,
  // persisted_globals_load must read ON.
  // inJob false (the guard): under the mutex it does nothing when a
  // promote request is pending or replicaStartOffWanted is false.
  func (d *Driver) ensureReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error

  // releaseReplicaStartOff undoes it: RESET PERSIST IF EXISTS
  // skip_replica_start (not when Preexisting), then removes the file.
  // Without the file it does nothing. Under the mutex it does nothing
  // while replicaStartOffWanted is true; with inJob false (the guard)
  // also while a promote request is pending; on a pinned master also
  // while MySQL reports a replication channel (rule 4a).
  func (d *Driver) releaseReplicaStartOff(ctx context.Context, db *sql.DB, inJob bool) error

  // guardReplicaStart is the guard round's part (rules 4 and 5); the
  // caller holds promoteMu.
  func (d *Driver) guardReplicaStart(ctx context.Context, h Host)
  ```

Aturan:
1. **`mysql.restart` di `promotingGuarded`, untuk pin replika dan unassigned saja.** Di `AllowRestart`, sesudah `reload`: bila pin replika atau unassigned, `promotingRefusal("mysql.restart")` ditanya dan penolakannya dikembalikan. Pin master berjalan seperti hari ini (cabang izin restart, `restartGranted`), **tanpa** melihat catatan promote. Pin karantina dikecualikan `promotingRefusal` sendiri dan tetap lewat gerbang ketat (`strictProtected`, `A/strict.go:83`). Komentar `promotingGuarded` mengatakan bahwa `mysql.restart` diperiksa di `AllowRestart` dan hanya untuk dua pin itu. Pin master dengan catatan promote bisa dicapai: root menjalankan `set-role master` pada pemegang catatan (hari ini `SetRole` tidak menghapus catatan itu; D3 aturan 5 yang menghapusnya), atau `ClearPromoting` gagal di `finishPromote` sesudah pin master ditulis (`A/promote.go:1077-1087`). Di sana "Siapkan master" dengan "Restart MySQL di master sekarang" (`P/prepare_master.go:291`) tetap bisa merestart, dan izin restart terpakai sekali seperti hari ini. Pengirim `mysql.restart` di panel, diukur di `01559e2`, hanya dua: langkah konfigurasi **Buat replika** dan **Resync ulang** bila `mysql.configure` menjawab `NeedsRestart` (`P/create_replica.go:703`), dan "Siapkan master" itu. Tidak ada tombol restart lain; pekerjaan TLS dan "Perbaiki pengaturan tersimpan" tidak mengirimnya. Yang dilihat operator pada pemegang catatan berpin replika atau unassigned: langkah konfigurasi **Buat replika** atau **Resync ulang** gagal dengan teks agent P107 bernama `mysql.restart`; dua jalan keluarnya (pekerjaan promote; atau `set-role quarantined`, lalu pemuatan dengan `approve`, yang di sana juga menyetujui restart itu) sama dengan yang disebut penolakan pemuatan satu langkah kemudian di pekerjaan itu. "Siapkan master" tidak punya langkah pemuatan: pada pemegang catatan berpin replika ia tidak sampai ke restart (tabel peran menolak `mysql.configure` sebagai master lebih dulu, `A/pins.go:982-987`); pada pin unassigned ia bisa sampai, dan P107 yang sama menjawabnya (kedua jalan keluar itu ada di sana).
2. **Gerbang pembukaan.** `ensureReplicaStartOff(ctx, db, true)` dipanggil sebelum pernyataan pembuka **pertama** dikirim, di kedua jalur: di `openWrites` sesudah `STOP REPLICA` dan sebelum `opening = true`; di `openOwnWrites` sesudah `STOP REPLICA` dan sebelum `writeOpeningConn`. Gagal → tidak ada pernyataan pembuka yang dikirim. Di `openWrites`: `restoreAs(P190 utuh, kepala P190)`, seperti kegagalan lain sebelum pembukaan (replikasi dijalankan lagi dan catatan dihapus bila tidak ada tulisan sendiri; selain itu teks tahan, dengan kepala P190 di log pekerjaan). Di `openOwnWrites`: P190 utuh dikembalikan; replikasi tetap berhenti dan catatan yang ada tetap, seperti kegagalan lain di sana. Dua pemanggilan `writeOpeningConn` di `A/promote_open.go` (`:169`, `:213`) meneruskan pembukaan yang sudah lolos gerbang: tanpa gerbang. Urutan di dalam `ensureReplicaStartOff`, sesudah pembacaan awal nilai tersimpan, tetap: berkas, `SET PERSIST_ONLY`, baca balik, **baru** `persisted_globals_load`; dengan urutan itu restart MySQL yang memperbaiki `persisted_globals_load=OFF` sudah memuat nilai yang tersimpan (Step 3 (e) mengukurnya). "Tersimpan" selalu berarti **tersimpan ON**, dibaca dengan nama yang dicatat Step 3 (a); `OFF` yang tersimpan diperlakukan seperti belum tersimpan (R124/N7). Sebab di `%s` P190, kata demi kata: `berkas pengaman tidak bisa ditulis: <galat>` · `SET PERSIST_ONLY skip_replica_start: <galat MySQL>` · `nilai tersimpan tidak bisa dibaca: <galat MySQL>` · `skip_replica_start tidak terbaca tersimpan ON sesudah dipasang` · `persisted_globals_load=OFF, jadi MySQL server ini mengabaikan nilai tersimpan saat menyala`.
3. **Kelanjutan** (`checkResume` meloloskan server yang sudah bisa ditulis): pemanggilnya memanggil `ensureReplicaStartOff(ctx, db, true)` sekali, **tanpa menggagalkan apa pun** (tulis sudah terbuka; menuntaskan promote yang menghapus kanalnya); galatnya dicatat di log agent. Log pekerjaan mendapat **P191** (tingkat `warn`, sekali per pekerjaan) dan promote diteruskan seperti hari ini, bila salah satu benar (R124/F5): (a) `checkResume` sendiri menemukan replikasi berjalan dan menghentikannya (`:565-573`): keadaan IO dan SQL dari pembacaannya, waktu sekarang; (b) `ReplicaStartOffFile` memuat `RanAt`: penjaga sudah lebih dulu menghentikannya (aturan 5): keadaan dan waktu dari berkas itu. Bila keduanya benar, yang dari berkas dipakai (yang lebih dulu). Tanpa (b) P191 hampir tidak pernah tercetak: penjaga berputar tiap beberapa detik dan menghentikan replikasi sebelum operator menekan "Ulangi", lalu `checkResume` menemukannya sudah berhenti.
4. **Penjaga** (`guardReplicaStart`): di tiap putaran `GuardTick` yang berjalan, untuk pin apa pun (pada pin karantina sesudah `guardQuarantined`; pada pin master juga bila tidak ada kunci), dilewati selagi `PromoteRequestPending()`. Proses agent **tidak menyimpan catatan "sudah dipastikan"** (R124/F2): proses itu hidup berbulan-bulan dan nilai yang dilepas sesudah satu promote harus dipasang lagi untuk catatan berikutnya. Yang pertama cocok: `replicaStartOffWanted()` → buka MySQL, `ensureReplicaStartOff(ctx, db, false)`, yang membaca nilai tersimpan dan mengirim `SET` hanya bila belum tersimpan ON; gagal → `Error` paling banyak sekali per `warnEvery`, dicoba lagi di putaran berikutnya. Tidak `Wanted` dan berkas ada → buka MySQL, `releaseReplicaStartOff(ctx, db, false)`; gagal → dicatat, dicoba lagi. Tidak `Wanted` dan berkas tidak ada → selesai **tanpa membuka MySQL** (keadaan tiap server biasa: dua pembacaan berkas per putaran). MySQL tidak menjawab → tidak ada yang diubah. Dengan itu pemegang catatan promote yang dibuka agent versi lama mendapat pengaman paling lambat satu putaran sesudah agent baru menyala.
   - **Satu kunci (R124/F2).** `ensureReplicaStartOff` dan `releaseReplicaStartOff` memegang `replicaStartMu` selama seluruh kerjanya. Di jalur penjaga (`inJob` false) keduanya membaca lagi, **di dalam kunci itu**, `PromoteRequestPending()` dan `replicaStartOffWanted()`: pelepasan tidak berbuat apa-apa bila salah satunya benar; pemasangan tidak berbuat apa-apa bila ada permintaan promote atau tidak lagi `Wanted`. Tanpa itu pelepasan yang diputuskan penjaga sebelum sebuah permintaan promote datang bisa menghapus nilai yang baru saja dipasang gerbang pekerjaan itu, dan tulis lalu dibuka tanpa pengaman. Membaca ulang `Wanted` saja tidak cukup: di `openOwnWrites` catatan baru ditulis sesudah gerbang; permintaan sudah terhitung sejak dibaca dari sesi (`A/promote_pending.go:24-28`). Di dalam pekerjaan (`inJob` true: aturan 2, 3 dan 6) pemeriksaan permintaan dilewati, karena permintaan pekerjaan itu sendiri sedang berjalan. Titik uji: `guardRaceHook("before-release")`, dipanggil penjaga sesudah ia memutuskan melepas dan sebelum `releaseReplicaStartOff`.
   - **4a. Pin master (R124/F1).** Pada server berpin master `releaseReplicaStartOff` lebih dulu membaca `currentStatus`. Selama MySQL melaporkan kanal replikasi terkonfigurasi: tidak ada `RESET PERSIST`, berkas tetap, `Warn` di log agent paling banyak sekali per `warnEvery`; nilai itu dilepas di putaran sesudah kanalnya tidak ada. MySQL tidak menjawab → tidak ada yang dilepas. Sebabnya: sesudah root menjalankan `set-role master` pada kandidat yang sudah terbuka, kanalnya masih ada (perintah itu tidak menyentuh MySQL; sejak D3 ia menghapus kedua catatan), dan tanpa aturan ini penjaga sendiri yang menghapus nilai itu tepat sesudah root berkata "ini master": MySQL yang menyala ulang lalu menjalankan kanal ke master lama. Pelepasan langsung di `finishPromote` (aturan 6) tidak terhalang: kanalnya sudah dihapus `RESET REPLICA ALL` (`:1059`) sebelum pin master ditulis. Operator tidak perlu berbuat apa-apa selagi nilai itu tertinggal di sebuah master: pada server yang tidak mereplikasi nilai itu tidak mengubah apa pun.
5. **Jaring kedua:** di putaran yang sama, sesudah aturan 4, pada pin replika atau unassigned dengan catatan promote, tanpa permintaan promote, bila `read_only` terbaca OFF **dan** `Replica_IO_Running` atau `Replica_SQL_Running` bukan `No` → `STOP REPLICA`, `Error` di log agent paling banyak sekali per `warnEvery`, **dan dicatat di `ReplicaStartOffFile`** (R124/F5): `RanAt`, `RanIO`, `RanSQL`, di bawah `replicaStartMu`, hanya bila `RanAt` masih kosong. Berkas itu ada sesudah aturan 4, kecuali pemasangan gagal sebelum menulisnya; bila berkas tidak ada atau catatan itu gagal ditulis, yang tinggal hanya log agent. `STOP REPLICA` tidak bergantung pada penulisan itu. Tidak ada jalan sah yang menjalankan replikasi di sana (perintah penjalannya ditolak catatan promote; promote sendiri menghentikannya sebelum membuka). Server yang kedua benderanya ON tidak disentuh aturan ini (D3 aturan 4 dan `guardHeld` D4).
6. **Pelepasan langsung:** sesudah `ClearPromoting` berhasil di `finishPromote` dan di `restoreAs` yang menjalankan replikasi lagi, `releaseReplicaStartOff(ctx, db, true)` dipanggil sekali; galatnya hanya dicatat (penjaga mengulang) dan tidak mengubah hasil promote.
7. Versi campuran: tidak ada field atau perintah protokol baru; panel tidak berubah. Agent 0.2.0 tidak memasang apa pun.
8. Tidak dikerjakan: pemberitahuan di panel, di luar log pekerjaan "Ulangi", bahwa penjaga menghentikan replikasi pada kandidat yang sudah terbuka; pengaman untuk catatan tahan (D3 aturan 10); perubahan urutan promote; penghapusan catatan promote yang tertinggal pada pin master.

**Yang tersisa, dikatakan terus terang:**
- Kandidat yang sudah dibuka sebuah promote **sebelum** agent diperbarui, dan MySQL-nya menyala ulang sebelum putaran penjaga pertama agent baru, sudah menjalankan replikasinya. Aturan 5 menghentikannya dan mencatatnya, dan "Ulangi" berikutnya mencetak P191 (aturan 3), tetapi yang sudah diterapkan tetap di server itu. Hal yang sama berlaku bila nilai yang tersimpan dihapus orang dengan tangan, atau pemasangan oleh penjaga terus gagal.
- P191 tidak tercetak bila penjaga tidak bisa mencatat penghentian itu di berkas pengaman (berkas belum ada karena pemasangan gagal sebelum menulisnya, atau direktori pin tidak bisa ditulis), atau bila promote itu diakhiri root dengan `set-role master` tanpa "Ulangi": catatannya lalu hanya di log agent server itu.
- Sesudah `set-role master` pada kandidat yang kanalnya masih ada, nilai itu **tetap tersimpan** selama MySQL melaporkan kanal itu (aturan 4a), jadi MySQL master baru yang menyala ulang tidak menjalankannya. Perlindungan itu berakhir bila orang menghapus nilai itu dengan tangan.
- Pin master dengan catatan promote yang tertinggal (`ClearPromoting` gagal di `finishPromote`; `set-role master` sebelum D3): `mysql.restart` tidak ditolak karenanya (aturan 1), nilai itu tetap tersimpan, dan penjaga membaca MySQL tiap putaran sampai catatan itu dihapus (D3 aturan 5). Tidak ada data yang hilang karenanya; task ini tidak menghapus catatan itu.
- Semua sifat MySQL di task ini (`SET PERSIST_ONLY` untuk variabel ini, hak yang dibutuhkannya, `GRANT` di bawah `super_read_only`) berasal dari ingatan sampai Step 3 mengukurnya, dan Step 3 hanya mengukur 8.0.46. Agent menerima 8.0.26 ke atas, 8.4 dan 9 (`A/dialect.go:10-12`, `A/install.go:134-135`): pada seri lain penolakan yang tidak terduga berakhir di P190, sisi yang aman, tetapi operator baru mengetahuinya saat promote.

Teks dan keadaan:

| Id | Teks | Keadaan yang mencapainya | Jalan keluar yang disebut |
|---|---|---|---|
| P190 (bukan dari rancangan; ekor ditulis ulang R124/F3) | kepala: `pengaman agar replikasi server ini tidak berjalan sendiri saat MySQL dinyalakan ulang (skip_replica_start) tidak bisa dipasang: %s; tulis belum dibuka` · ekor, hanya di teks utuh: `. Jalankan promote lagi. Bila tetap gagal, sebabnya diperbaiki di server ini, bukan dari panel. Bila sebabnya hak akses yang kurang (MySQL menjawab "Access denied"): akun MySQL yang dipakai agent butuh hak SYSTEM_VARIABLES_ADMIN dan PERSIST_RO_VARIABLES_ADMIN; pernyataan GRANT untuk hak yang dilaporkan kurang, dengan nama akunnya, ada di halaman server ini di panel (klik Segarkan dulu). Pada server yang terkunci baca-saja, administrator MySQL menjalankan GRANT itu di server ini sebagai root MySQL, dalam satu sesi dan tanpa masuk log biner: SET SESSION sql_log_bin = 0; SET GLOBAL super_read_only = OFF; pernyataan GRANT itu; SET GLOBAL super_read_only = ON. Bila sebabnya persisted_globals_load=OFF: hapus pengaturan itu dari konfigurasi MySQL server ini, lalu restart MySQL di server ini. Sesudah itu jalankan promote lagi` | gerbang pembukaan gagal, di `openWrites` atau `openOwnWrites`; belum ada pernyataan pembuka yang dikirim. `%s` = salah satu dari lima sebab aturan 2. Ekornya bersyarat per sebab, jadi benar juga bila sebabnya berkas di direktori pin. Tidak ada perintah dbpanel yang memberi hak itu pada server yang bukan karantina; karena itu ekornya menyebut pernyataan MySQL-nya, yang diukur Step 3 (a5) | promote lagi ("Ulangi dari tahap ini", atau promote baru sesudah `restore`); untuk hak akun: empat pernyataan itu di server ini oleh administrator MySQL, dengan GRANT dari halaman server; untuk `persisted_globals_load`: konfigurasi MySQL dan restart di server ini |
| P191 (bukan dari rancangan; waktu ditambahkan R124/F5) | log pekerjaan: `replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO: %s, SQL: %s, pada %s), biasanya karena MySQL dinyalakan ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan yang masuk ke master lama %s sesudah promote ini dimulai. Promote diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta administrator MySQL membandingkan isinya dengan master lama itu` | "Ulangi" pada kandidat yang sudah bisa ditulis, sekali per pekerjaan, bila (a) `checkResume` sendiri menemukan IO `Yes`/`Connecting` atau SQL `Yes` dan `STOP REPLICA` berhasil, atau (b) penjaga sudah lebih dulu menghentikannya dan mencatatnya di berkas pengaman (aturan 5). Dicetak lagi di tiap "Ulangi" selama berkas itu ada. Waktu: RFC 3339, UTC. **Tidak** dicetak bila penjaga tidak bisa menulis berkas itu, atau bila promote diakhiri tanpa "Ulangi" | tidak ada tombol; administrator MySQL |
| P107, P108 (ada) | dengan nama `mysql.restart` | `mysql.restart` pada server berpin replika atau unassigned dengan catatan promote terbaca / tidak terbaca. Tidak pada pin master (aturan 1) dan tidak pada pin karantina | seperti perintah lain di himpunan itu |

Urutan kerja (R124/N2): aturan 1 tidak butuh ukuran apa pun, jadi dibangun dan di-commit lebih dulu (Step 1 dan 2); jalan panel lalu tertutup apa pun hasil Step 3. Aturan 2 sampai 6 dibangun hanya sesudah Step 3 lolos.

- [ ] **Step 1: Periksa dulu, bagian restart.** (a) `mysql.restart` tidak memanggil `d.allow`; `promotingRefusal` dipanggil dengan `Pins.mu` dipegang (`AllowRestart` memegangnya). (b) `TestEveryReplicationStarterIsGuardedOrExempt` (D0a-1) mencari perintah yang sampai ke literal `START REPLICA`: `mysql.restart` tidak ditemukannya dan test itu tetap hijau tanpa diubah; pastikan. (c) Pengirim `mysql.restart` di panel masih dua (`grep -rn '"mysql.restart"' internal/panel --include=*.go`, tanpa test). **Berhenti dan lapor** bila ada pengirim ketiga yang penolakannya tampil tanpa teks agent. (d) Nama peran unassigned di `A/pins.go` dan cabang `AllowRestart` untuk tiap peran hari ini; tulis di laporan.
- [ ] **Step 2: Aturan 1.** Test gagal, lalu implementasi, lalu commit pertama:
  - `TestRestartRefusedWhilePromoteRecord`: `mysql.restart` pada pin replika dan unassigned × catatan terbaca (P107 dengan `mysql.restart`, kata demi kata) dan tidak terbaca (P108) → ditolak, layanan MySQL tidak disentuh; pin karantina → sampai ke gerbang ketat (`needs_local_approval`); tanpa catatan promote → perilaku `AllowRestart` hari ini untuk tiap pin.
  - `TestRestartOnMasterNotRefusedByPromoteRecord` (R124/B1): pin master × catatan terbaca dan tidak terbaca, izin restart diberikan → restart diizinkan dan izin terpakai sekali (permintaan kedua dijawab teks "tidak ada pengaturan yang menunggu restart" hari ini); tanpa izin → teks itu juga, bukan P107.
  `go test ./internal/agent/drivers/mysql/ -run 'TestRestartRefusedWhilePromoteRecord|TestRestartOnMasterNotRefusedByPromoteRecord|TestEveryReplicationStarterIsGuardedOrExempt' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
  Commit: `fix(agent): refuse mysql.restart on a replica or unassigned server holding a promoting marker`.
- [ ] **Step 3: Ukur dulu, sebelum kode produk aturan 2 sampai 6**, sebagai test mysqld sungguhan yang tinggal (`testmysql.Start`, sepasang master dan replika; agent tidak terlibat): `TestReplicaStartOffRealMysqld`, subtest berurutan, tiap hasil dicatat di log test. `testmysql` masuk sebagai root lewat socket (`A/testmysql/host.go:41-43`), dan root memegang semua hak: karena itu hak akun diukur dengan akun tersendiri di (a1) sampai (a3), yang dibuat di master sebelum diukur (supaya tereplikasi ke replika) dan masuk ke replika lewat `HostWith` dengan penyimpan kredensial test (`A/testmysql/host.go:46`) atau pembantu test baru; bukan kode produk.
  - (a) sebagai root: `SET PERSIST_ONLY skip_replica_start = ON` diterima; nilainya ada di `performance_schema.persisted_variables` (catat nama yang tersimpan: `skip_replica_start` atau `skip_slave_start`); `@@global.skip_replica_start` yang berjalan tidak berubah; kanal yang sedang berjalan tidak berhenti. Catat `@@version` dan `@@global.persisted_globals_load`. Lalu, pada replika yang sama (R124/F4):
    - (a1) akun dengan **tepat** daftar wajib agent untuk versi itu (`requiredGrants` atas `staticGrants` dan `dynamicGrants`, `A/connect.go:28-35`, `:61`; diambil dari kode, tidak diketik ulang): pernyataan itu diterima. Catat `SHOW GRANTS` akun itu.
    - (a2) akun yang sama dengan `SUPER` menggantikan `SYSTEM_VARIABLES_ADMIN`: catat diterima atau ditolak.
    - (a3) akun yang sama tanpa `PERSIST_RO_VARIABLES_ADMIN`: harapan ditolak. Catat nomor dan teks galat MySQL kata demi kata: itu yang tampil di `%s` P190.
    - (a4) `read_only` dan `super_read_only` keduanya ON (keadaan gerbang di `openWrites`, `A/promote.go:677-683`): pernyataan itu diterima, sebagai root dan sebagai akun (a1).
    - (a5) jalan keluar ekor P190, pada replika dengan kedua bendera ON dan replikasi berjalan: sebagai root, `GRANT PERSIST_RO_VARIABLES_ADMIN ON *.* TO <akun (a3)>` biasa: catat diterima atau ditolak, dan galatnya. Lalu dalam satu sesi root: `SET SESSION sql_log_bin = 0`; `SET GLOBAL super_read_only = OFF`; GRANT itu; `SET GLOBAL super_read_only = ON`. Harapan: keempatnya diterima; `@@global.gtid_executed` replika sama sebelum dan sesudahnya; `read_only` dan `super_read_only` ON sesudahnya; replikasi tetap berjalan; `SET PERSIST_ONLY` akun (a3) kini diterima.
  - (b) mysqld dinyalakan ulang → `@@global.skip_replica_start` 1; `Replica_IO_Running` dan `Replica_SQL_Running` `No`; kanal masih terkonfigurasi (`Source_Host` terisi); `START REPLICA` eksplisit menjalankannya.
  - (c) `RESET PERSIST IF EXISTS skip_replica_start` → **tidak ada** `skip_replica_start` maupun `skip_slave_start` yang tertinggal di `persisted_variables`; mysqld dinyalakan ulang → replikasi berjalan sendiri lagi (`Yes` atau `Connecting`).
  - (d) keadaan temuan: replika dibuka seperti promote membukanya (`STOP REPLICA`, lalu kedua pernyataan `A/promote_open.go:122-123`), kanal tidak dihapus, master menerima satu transaksi baru. **Tanpa** nilai tersimpan: mysqld dinyalakan ulang → catat apakah replikasi berjalan sendiri dan transaksi itu sampai. **Dengan** nilai tersimpan sebelum pembukaan: mysqld dinyalakan ulang → bisa ditulis, IO dan SQL `No`, transaksi itu tidak ada di replika.
  - (e) mysqld dijalankan dengan `--persisted-globals-load=OFF` (`Options.ExtraArgs`, `A/testmysql/instance.go:53-57`): catat apakah `SET PERSIST_ONLY skip_replica_start = ON` diterima dan terbaca di `persisted_variables` di sana; mysqld dinyalakan ulang dengan opsi itu → nilai yang tersimpan diabaikan dan replikasi berjalan sendiri (itu sebabnya gerbang memeriksa `persisted_globals_load`); dinyalakan ulang **tanpa** opsi itu → catat apakah nilai yang tadi disimpan termuat dan replikasi tidak berjalan sendiri.
  `go test ./internal/agent/drivers/mysql/ -run 'TestReplicaStartOffRealMysqld' -count=1 -timeout 9m`
  **Berhenti, tidak ada kode produk aturan 2 sampai 6, lapor ke pengendali dengan keluaran ukurnya** bila:
  - (a) ditolak untuk root (laporkan galatnya). Jalan cadangan yang lalu diputuskan pengendali, baris `skip_replica_start` di blok konfigurasi terkelola agent, **belum rancangan**. Bila dipilih, ia harus memenuhi (R124/N1): baris itu dipertahankan di **setiap** penulisan ulang blok terkelola, seperti baris `init_file` kunci start, dengan penghapusnya sendiri (hari ini `writeConfigBlock` hanya mempertahankan baris `init_file` agent, `A/configure.go:405-431`; penulis lain merender blok dari awal, dan `mysql.configure` tidak ditolak pada pemegang catatan, jadi langkah konfigurasi **Buat replika** akan membuang baris itu); tiap penulisan blok menjalankan validasi konfigurasi mysqld (beberapa detik sebelum pembukaan, dan konfigurasi yang gagal validasi karena sebab lain lalu menolak promote); dan nilai tersimpan mengalahkan berkas opsi, jadi `OFF` yang tersimpan harus diperiksa.
  - (a1) ditolak: halaman server akan berkata tidak ada hak yang kurang pada server yang menjawab P190.
  - (a2) ditolak: `superCovers` (`A/connect.go:39`, `:546`) melaporkan akun seperti itu lengkap.
  - (a3) diterima, atau teks galatnya tidak memuat `Access denied`: ekor P190 menyebut hak atau tanda yang salah; teksnya dikoreksi pengendali sebelum dibangun.
  - (a4) ditolak: gerbang tidak bisa bekerja di keadaan `openWrites`.
  - (a5) salah satu dari empat pernyataan ditolak, `gtid_executed` berubah, atau bendera tidak kembali ON: ekor P190 menyebut jalan yang tidak bekerja. (GRANT biasa yang **diterima** di bawah kedua bendera ON bukan alasan berhenti: laporkan, dengan `gtid_executed` sebelum dan sesudahnya.)
  - (b) replikasi tetap berjalan sendiri, atau `START REPLICA` eksplisit gagal.
  - (c) nilai tidak bisa dihapus, salah satu dari dua nama itu tertinggal (pemasangan berikutnya akan membacanya sebagai milik operator dan tidak pernah menghapusnya: replika yang berhenti tiap kali MySQL menyala), atau replikasi tidak berjalan sendiri lagi sesudahnya.
  - (d) tanpa nilai tersimpan replikasi **tidak** berjalan sendiri (temuan tidak terbukti: pengendali memutuskan apakah aturan 2 sampai 6 tetap dibangun; commit Step 2 tetap), atau dengan nilai tersimpan transaksi itu sampai.
  Bukan alasan berhenti, tetapi masuk laporan: hasil (e); dan hasil GRANT biasa di (a5), karena halaman server hari ini menyuruh "Jalankan perintah berikut di MySQL server ini (sebagai root)" juga pada replika yang terkunci (`web/templates/server_detail.html:268`); task ini tidak mengubah halaman itu.
- [ ] **Step 4: Periksa dulu, bagian pengaman.** (a) Semua tempat pernyataan pembuka pertama dikirim: `grep -n 'sendWriteOpening(\|writeOpeningConn(' internal/agent/drivers/mysql/*.go`; pastikan hanya `openWrites` dan `openOwnWrites` yang memulai pembukaan dan dua tempat di `promote_open.go` hanya meneruskannya; bila ada jalur ketiga, ia mendapat gerbang yang sama. (b) `Restart` (`A/configure.go:582`) memeriksa pengaturan blok terkelola sesudah restart (`notInEffect`): blok itu tidak memuat `skip_replica_start`, jadi nilai tersimpan tidak membuat `mysql.restart` gagal; pastikan. (c) `GuardTick`: tempat pemanggilan yang berjalan untuk pin apa pun, termasuk cabang pin master tanpa kunci dan cabang karantina; tulis di laporan. (d) `checkResume` dipanggil di mana dan bagaimana pemanggilnya tahu replikasi tadi dihentikan (nilai kembali tambahan: keadaan IO dan SQL yang ditemukannya). (e) Pekerjaan promote tidak memegang `promoteMu` saat sampai ke gerbang dan ke pelepasan langsung, dan tidak ada pemanggil `ensureReplicaStartOff` atau `releaseReplicaStartOff` yang memegang kunci `Pins`; **berhenti dan lapor** bila tidak begitu (urutan kunci `replicaStartMu` harus ditetapkan ulang).
- [ ] **Step 5:** Test gagal, lalu implementasi (tanpa mysqld, lewat seam yang ada):
  - `TestReplicaStartOffFileRoundTrip` (tersinkron; `Preexisting`; `RanAt`, `RanIO`, `RanSQL` ditulis sekali dan tidak ditimpa).
  - `TestEnsureReplicaStartOff`: urutan berkas, `SET PERSIST_ONLY skip_replica_start = ON`, baca balik, `persisted_globals_load`; `persisted_globals_load` OFF → galat dengan sebab itu, **sesudah** `SET` terkirim; `SET` dijawab galat → galat; kelima sebab aturan 2 kata demi kata; nilai sudah tersimpan **ON** sebelum berkas ada → `Preexisting`, tanpa `SET`; tersimpan **OFF** sebelum berkas ada → bukan `Preexisting`, `SET` terkirim; tersimpan ON dan berkas ada → tanpa `SET`; dipanggil dua kali → hasil sama; `inJob` false dengan permintaan promote, atau tidak `Wanted` → tidak ada pernyataan.
  - `TestReleaseReplicaStartOff`: `RESET PERSIST IF EXISTS skip_replica_start`, lalu berkas dihapus; `Preexisting` → tanpa `RESET`, berkas dihapus; `RESET` gagal → berkas tetap; `Wanted` → tidak berbuat apa-apa (kedua nilai `inJob`); `inJob` true dengan permintaan promote → tetap melepas; tanpa berkas → tidak ada pernyataan.
  - `TestReleaseKeepsValueOnMasterWithChannel` (R124/F1): pin master, tanpa catatan, berkas ada, `currentStatus` melaporkan kanal → tidak ada `RESET`, berkas tetap, satu `Warn` per `warnEvery`; kanal tidak ada → `RESET` dan berkas dihapus; MySQL tidak menjawab → tidak ada yang diubah; pin replika dengan kanal → dilepas seperti biasa.
  - `TestGuardReleaseLostRaceDoesNothing` (R124/F2): tanpa catatan, berkas ada; di `guardRaceHook("before-release")` sebuah permintaan promote terhitung dan gerbangnya memasang nilai → pelepasan penjaga tidak mengirim `RESET` dan berkas tetap; nilai masih tersimpan saat pernyataan pembuka dikirim.
  - `TestGuardEnsuresAgainAfterRelease` (R124/F2), dalam satu proses: catatan → penjaga memasang; catatan hilang → penjaga melepas; catatan baru → penjaga mengirim `SET PERSIST_ONLY` **lagi**.
  - `TestOpeningRefusedWithoutReplicaStartOff`: `openWrites` dengan gerbang gagal → `openReadOnlyStmt` tidak pernah dikirim, galat = P190 utuh kata demi kata, `restore` berjalan; dengan penahanan (`ownWritesHeld`) → teks tahan dikembalikan dan kepala P190 ada di log pekerjaan. `openOwnWrites` → P190 utuh, replikasi tetap berhenti, tidak ada pernyataan pembuka.
  - `TestOpeningOrderReplicaStartOffFirst`: di kedua jalur `SET PERSIST_ONLY skip_replica_start = ON` terkirim sebelum `SET PERSIST read_only = OFF`.
  - `TestResumeEnsuresReplicaStartOffBestEffort`; `TestResumeLogsP191WhenReplicationRanAgain` (P191 kata demi kata di log pekerjaan, dengan waktu sekarang; promote diteruskan; tanpa replikasi berjalan dan tanpa `RanAt` tidak ada P191).
  - `TestResumeLogsP191AfterGuardStopped` (R124/F5): penjaga menghentikan replikasi lebih dulu (aturan 5) → berkas memuat `RanAt` dan kedua keadaan; lalu "Ulangi", `checkResume` menemukan replikasi sudah berhenti → P191 ada di log pekerjaan dengan keadaan dan waktu dari berkas, sekali; "Ulangi" kedua mencetaknya lagi; sesudah promote tuntas berkas hilang.
  - `TestGuardReplicaStart`: (`Wanted`, belum tersimpan) → `SET`; (`Wanted`, tersimpan ON dan berkas ada) → nilai dibaca, tanpa `SET`; (tidak `Wanted`, berkas ada) → `release`; (tidak `Wanted`, tanpa berkas) → MySQL tidak dibuka; permintaan promote ada → tidak ada yang dikirim; MySQL mati → tidak ada yang diubah, dicoba lagi; tiap pin (master tanpa kunci, replika, karantina, unassigned).
  - `TestGuardStopsReplicationOnWritableMarkerHolder`: aturan 5, dengan catatan di berkas (sekali; putaran berikutnya tidak menimpanya; berkas tidak ada atau penulisan gagal → `STOP REPLICA` tetap terkirim); tidak pada pin karantina atau master, tidak selagi permintaan promote ada, tidak bila kedua bendera ON.
  - `TestFinishAndRestoreReleaseReplicaStartOff` (aturan 6; galat pelepasan tidak mengubah hasil; di `finishPromote` pin sudah master dan kanal sudah tidak ada, jadi aturan 4a tidak menghalangi).
  `go test ./internal/agent/drivers/mysql/ -run 'TestRestartRefusedWhilePromoteRecord|TestRestartOnMasterNotRefusedByPromoteRecord|TestReplicaStartOffFile|TestEnsureReplicaStartOff|TestReleaseReplicaStartOff|TestReleaseKeepsValueOnMasterWithChannel|TestGuardReleaseLostRace|TestGuardEnsuresAgainAfterRelease|TestOpeningRefusedWithoutReplicaStartOff|TestOpeningOrderReplicaStartOff|TestResumeEnsuresReplicaStartOff|TestResumeLogsP191|TestGuardReplicaStart|TestGuardStopsReplicationOnWritableMarkerHolder|TestFinishAndRestoreRelease|TestEveryReplicationStarterIsGuardedOrExempt' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 6: mysqld sungguhan, sesudah implementasi** (satu proses pada satu waktu, masing-masing di bawah 9 menit):
  - `TestOpenedCandidateDoesNotReplicateAfterMysqldRestart`: promote sungguhan dipotong di `promoteCrash("after-open")`, agent dihentikan, master lama menerima satu transaksi, mysqld kandidat dinyalakan ulang → bisa ditulis, IO dan SQL `No`, transaksi itu tidak ada di kandidat; agent dinyalakan, `mysql.promote` lagi ("Ulangi") → tuntas; dalam satu putaran penjaga nilai itu hilang dari `persisted_variables` dan berkasnya hilang.
  - `TestPromoteLeavesNoReplicaStartOff`: promote biasa sampai tuntas → nilai dan berkas hilang; promote yang dibatalkan sebelum pembukaan (`restore`) → replika lagi, nilai dan berkas hilang, mysqld dinyalakan ulang → replikasi berjalan sendiri.
  `-run 'TestOpenedCandidateDoesNotReplicateAfterMysqldRestart' -count=1 -timeout 9m`, lalu `-run 'TestPromoteLeavesNoReplicaStartOff' -count=1 -timeout 9m`. Lalu regresi promote yang ada: `-run 'TestPromoteResumes|TestPromoteRerun' -count=1 -timeout 9m`.
- [ ] **Step 7: Commit kedua:** `fix(agent): a server holding a promoting marker does not start replication when MySQL starts`.

### Task D1: Kunci start: direktori dasar mysqld dan `<basedir>/my.cnf` (butir 6, Perilaku 1 dan 2)

Rancangan butir 6, Perilaku 1, 2, 5 (urutan), 7, 8 (M-1); U19 (a), (b).
Hanya agent; protokol dan panel tidak berubah.

**Files:**
- Modify: `A/layout.go` (`Layout`, `parseHelp` `:124-162`), `A/startlock.go` (`readEffectiveOptions` `:628-668`, `printDefaults` `:730`, `startLockStatus` `:925`, `checkStartLock` `:930-980`, `boundStartLock` `:1029`)
- Test: `A/startlock_basedir_test.go` (baru), `A/startlock_test.go`, `A/layout_test.go`

**Interfaces:**
- Consumes (ada): `checkStartLock(ctx, h) proto.StartLockState`; `judgeInitFiles(opts effectiveOpts, path string) (operator []string, reason string)`; `initScriptMySQLHome(kind string) []string`; `serviceHome`, `accountCredential`; `maxStartLockReason`.
- Produces:
  ```go
  // Layout.BaseDir is the basedir row of `mysqld --verbose --help`
  // ("" when the row is missing or empty).
  BaseDir string

  // baseDirOptionFile is <basedir>/my.cnf for the extra judgement: ok only
  // for the initscript kind, a non-empty BaseDir that is not the agent's
  // own MYSQL_HOME, and a file that exists now. accountOnly: the file or a
  // component of its resolved path is not owned by root or is writable by
  // group or others (root then never opens it).
  func baseDirOptionFile(l Layout) (path string, accountOnly, ok bool)

  // judgeBaseDir runs only on a state today's check calls Locked and can
  // only turn it into not locked (reason + baseDirTail).
  func judgeBaseDir(ctx context.Context, h Host, st proto.StartLockState) proto.StartLockState

  // baseDirTail is P170 for path (replaced by the fixed words when it is
  // over 80 bytes, not printable ASCII, or holds a quote).
  func baseDirTail(path string) string

  // reasonWithTail cuts reason, never tail, so that the whole is at most
  // maxStartLockReason bytes, on a rune boundary.
  func reasonWithTail(reason, tail string) string
  ```
  `startLockStatus(ctx, h)` menjadi `boundStartLock(judgeBaseDir(ctx, h, checkStartLock(ctx, h)))`; tanda tangannya belum berubah (D2 mengubahnya).

Aturan:
- `checkStartLock` **tidak disentuh** (Perilaku 1). `judgeBaseDir` hanya jalan bila `st.Locked`; hasilnya "Terkunci" tanpa perubahan, atau `Locked=false` dengan alasan.
- `<basedir>` hanya dari baris `basedir` keluaran `--verbose --help` yang sudah dibaca `DiscoverLayout` (`A/layout.go:92`). Tidak ada proses atau sambungan MySQL yang dibaca. Baris tidak ada atau kosong → `judgeBaseDir` mengembalikan `st` apa adanya.
- Isi penilaian: pasangan jalan `readEffectiveOptions` sekali lagi (root dengan `HOME=/nonexistent`, lalu akun layanan dengan home-nya), argumen `--print-defaults` saja (tanpa `--defaults-file`, apa pun tata letaknya), lingkungan `MYSQL_HOME=<basedir>` **menggantikan** `MYSQL_HOME` agent (tidak dua-duanya). Tiap jalan dinilai `judgeInitFiles`; alasan pertama yang kena dipakai, dengan `reasonWithTail(alasan, baseDirTail(path))`. `OperatorInitFiles` dari jalan ini ikut digabung dengan batas yang ada.
- `accountOnly` → jalan root dilewati, hanya jalan akun layanan. Kepemilikan dan izin diperiksa pada jalur yang sudah diurai (`filepath.EvalSymlinks`), di tiap komponennya sampai `/`.
- Jalan tambahan yang gagal dibaca (galat `--print-defaults`, akun tanpa home) → `Locked=false`, alasan `konfigurasi efektif MySQL tidak bisa dibaca: %v` (teks hari ini) dengan ekor P170. Arah aman; tidak pernah "Terkunci".
- Keberadaan berkas diperiksa tiap kali pemeriksaan jalan, tidak disimpan.
- Tidak dikerjakan (rancangan "Ditunda"): penilaian ini bila lingkungan agent memuat `MYSQL_HOME` yang sama dengan `<basedir>`; dua pembaca lain dari jalan `--print-defaults` (`A/restart_readonly.go`, `A/startlock_guard.go:346`); catatan start.

Teks dan keadaan:

| Id | Teks | Keadaan yang mencapainya | Jalan keluar yang disebut |
|---|---|---|---|
| P170 (D53) | ekor: `; pemeriksaan ini ikut membaca '%s', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)` | jenis `initscript`, pemeriksaan hari ini "Terkunci", `<basedir>/my.cnf` ada dan penilaiannya gagal | tidak menyebut tombol; alasan di depannya alasan hari ini (mis. `opsi … dibaca sesudah baris agent; kunci start tidak terjamin`), yang jalan keluarnya membetulkan berkas itu |

`%s` = jalur `<basedir>/my.cnf`; lebih dari 80 byte, bukan ASCII yang bisa dicetak, atau memuat tanda kutip → diganti kata `my.cnf di direktori dasar MySQL`. Ekor paling panjang 187 byte dan tidak pernah dipotong; alasan di depannya dipotong lebih dulu supaya seluruhnya paling panjang 300 byte.

- [ ] **Step 1: Ukur dulu U19 (a).** Di host build, sebagai root:
  `/usr/sbin/mysqld --no-defaults --verbose --help 2>/dev/null | awk '$1=="basedir"'` → satu baris dengan nilai (di Task 6 terukur `/usr/`). Lalu dengan berkas opsi sementara berisi `[mysqld]` `basedir=/opt/x`: `mysqld --defaults-file=<berkas> --verbose --help | awk '$1=="basedir"'`, dan baca `MYSQL_HOME` yang dipasang `mysqld_safe` untuk start yang sama (`mysqld_safe --defaults-file=<berkas> --help` tidak cukup: baca skripnya, `grep -n MYSQL_HOME $(command -v mysqld_safe)`, dan tulis bagaimana ia menurunkannya). **Lanjut** bila tanpa opsi `basedir` baris itu ada dan sama dengan `MYSQL_HOME` `mysqld_safe`. **Berhenti dan lapor** bila baris itu tidak ada tanpa opsi `basedir`. Bila dengan opsi `basedir` keduanya berbeda: catat di laporan, lanjut (risiko tersisa rancangan sudah menulisnya).
- [ ] **Step 2: Ukur dulu U19 (b)** sebagai test mysqld sungguhan yang tetap tinggal di repositori: `TestBaseDirMyCnfReadByMysqldSafeStart` (lewati bila bukan root atau `mysqld_safe` tidak ada). Susun instance `testmysql` dengan salinan pohon `basedir` palsu (direktori sementara milik root berisi `my.cnf`; `basedir` diarahkan ke sana lewat opsi di berkas utama **hanya bila** Step 1 menunjukkan `mysqld_safe` mengikutinya; bila tidak, pakai `<basedir>` asli host dan pulihkan berkasnya di `t.Cleanup`, dan lewati test bila `<basedir>/my.cnf` sudah ada di host). Tiga pernyataan: (i) `<basedir>/my.cnf` memuat `init_file=<berkas lain>`, start lewat `mysqld_safe` tanpa `MYSQL_HOME` warisan → `SELECT @@init_file` = berkas lain itu, bukan berkas kunci; (ii) dua jalan `--print-defaults` dengan `MYSQL_HOME=<basedir>` mencetak `init_file` dalam urutan yang sama dengan (i); (iii) `<basedir>/my.cnf` ada tanpa `init_file` → `@@init_file` = berkas kunci. **Berhenti dan lapor** bila salah satu tidak terjadi (dasar Perilaku 2 salah, atau berkas tanpa `init_file` membuka peringatan baru).
  `go test ./internal/agent/drivers/mysql/ -run 'TestBaseDirMyCnfReadByMysqldSafeStart' -count=1 -timeout 9m`
- [ ] **Step 3: Periksa dulu.** (a) `checkStartLock`, `readEffectiveOptions` dan `printDefaults` masih berbentuk seperti di "Files"; bila gelombang perbaikan mengubahnya, sesuaikan nama, bukan aturan. (b) Bagaimana `printDefaults` menyusun lingkungan (`HOME=` + `initScriptMySQLHome`): tentukan cara memberi `MYSQL_HOME` pengganti tanpa mengubah pemanggil yang ada. (c) Daftar setiap alasan "belum terjamin" yang bisa dikembalikan `checkStartLock` hari ini (untuk tabel Step 4).
- [ ] **Step 4:** Test gagal, lalu implementasi:
  - `TestStartLockNeverLooserThanToday` (**syarat terima Perilaku 1**): tabel tiap alasan hari ini × empat jenis layanan × dengan dan tanpa `<basedir>/my.cnf` → `Locked` dan `Reason` sama persis dengan `checkStartLock` di setiap baris yang hari ini "belum terjamin".
  - `TestBaseDirJudgedOnlyForInitScript`: `systemd`, `mysqld_safe`, `unknown` → tidak ada jalan tambahan (hitung panggilan `ExecEnv`).
  - `TestBaseDirJudgedOnlyWhenFileExists`; `TestBaseDirSkippedWhenAgentMySQLHomeIsBaseDir`; `TestBaseDirSkippedWithoutBasedirRow`.
  - `TestBaseDirRunReplacesMySQLHome`: lingkungan jalan tambahan memuat tepat satu `MYSQL_HOME`, nilainya `<basedir>`.
  - `TestBaseDirNotRootOwnedAccountRunOnly`; `TestBaseDirSymlinkToForeignDirAccountRunOnly` (symlink ke direktori bukan milik root → hanya jalan akun).
  - `TestBaseDirInitFileAfterAgentLineNotLocked`: alasan hari ini + P170 kata demi kata.
  - `TestBaseDirTailWholeAtLongestReason`: alasan hari ini terpanjang → hasil ≤ 300 byte, ekor utuh, alasan dipotong di batas rune.
  - `TestBaseDirTailPathReplaced`: jalur non-ASCII, berkutip, dan 81 byte → kata pengganti.
  - `TestBaseDirRunErrorNotLocked`.
  - `TestParseHelpBaseDir`.
  `go test ./internal/agent/drivers/mysql/ -run 'TestStartLockNeverLooser|TestBaseDir|TestParseHelpBaseDir' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu regresi: `-run 'TestStartLock|TestPrintDefaults|TestEffectiveInitFile'` → PASS.
- [ ] **Step 5: Commit:** `fix(agent): judge <basedir>/my.cnf in the start-lock check for init-script starts`.

### Task D2: Kunci start: "belum terjamin" sesudah start yang melewati kunci (butir 6, Perilaku 4, 5, 8)

Rancangan butir 6, Perilaku 4, 5, 6, 8; U19 (d); teks README dan spek.

**Files:**
- Modify: `A/startlock.go` (`startLockStatus`, `lockStart` `:1086`), `A/startlock_guard.go` (`checkStartLock` `:321`), `A/quarantine.go` (putaran yang memanggil `reportQuarantineStart`), `A/health.go:59`, `A/start_result.go`; `README.md` (kalimat "Yang tetap tidak terlihat oleh agent: …", di `b4b2fe2` mulai baris 2227); `docs/superpowers/specs/` spek 5b-3 bagian 8 (kalimat sisa R-201)
- Test: `A/startlock_bypass_test.go` (baru), `A/startlock_guard_test.go`, `A/start_result_test.go`; `internal/panel/e2e_oldmaster_test.go`

**Interfaces:**
- Consumes (D1): `judgeBaseDir`, `reasonWithTail`. Consumes (ada): `currentStartState()`, `startResult.Kinds`, `startKindRecord.Over`, `proto.QuarantineStartBypassed`, `Layout.ServiceKind`, `Layout.ServiceName`.
- Produces:
  ```go
  // startBypassed reports whether the stored start result (read from its
  // file on first use) holds a "bypassed" kind record no later start ended.
  func (d *Driver) startBypassed() bool

  // startLockStatus: today's check, then judgeBaseDir, then the bypass
  // rule; each later step runs only on Locked and can only unlock it.
  func startLockStatus(ctx context.Context, h Host, bypassed bool) proto.StartLockState

  // bypassReason is P169 for the layout's service kind.
  func bypassReason(l Layout) string
  ```

Aturan:
- Urutan: pemeriksaan hari ini → `judgeBaseDir` (D1) → aturan ini → "Terkunci". Alasan pertama yang kena dilaporkan.
- Ketiga pemanggil (`lockStart`, `Driver.checkStartLock` penjaga, laporan pertama `health.go`) memanggil `startLockStatus(ctx, h, d.startBypassed())` dan memberi jawaban yang sama; laporan pertama membaca hasil start dari berkasnya (`currentStartState`), bukan dari ingatan penjaga.
- Pada putaran penjaga yang menilai sebuah start (yang memanggil `reportQuarantineStart`/`recordStart`), pemeriksaan dijalankan lagi di putaran itu juga (`checkStartLock(ctx, h, now, true)`), sesudah hasil start disimpan: P169 muncul dan hilang bersama hasil start itu.
- Hasil start yang dihapus (peran bukan karantina; karantina berakhir oleh bangun ulang) → `startBypassed()` false; tidak ada kode baru untuk itu.
- Tidak berubah: cara kunci start ditulis dan dilepas, laporan start, teks peringatan panel, protokol.

Teks dan keadaan:

| Id | Teks | Keadaan yang mencapainya | Jalan keluar yang disebut |
|---|---|---|---|
| P169 (D52) | `Pada start terakhir yang dilihat agent, MySQL tidak menjalankan berkas kunci start, dan agent tidak menemukan sebabnya. Minta administrator MySQL memeriksa %s; alasan ini berakhir sesudah start berikutnya yang tidak terlihat melewati kunci, selagi agent berjalan` | server dikarantina; pemeriksaan hari ini dan D1 "Terkunci"; hasil start tersimpan memuat catatan "kunci start tidak dipakai" yang belum `Over` | administrator MySQL memeriksa unit atau skrip; berakhir sendiri pada start berikutnya yang dinilai penjaga tidak melewati kunci |

`%s` menurut jenis layanan: `unit %s dan drop-in-nya` (systemd; nama unit dari daftar tetap `systemdUnits`) · `skrip %s` (initscript; jalur dari daftar tetap `initScripts`) · `perintah yang menjalankan mysqld` (mysqld_safe dan unknown). Paling panjang 296 byte. Tidak ada nilai dari proses mysqld, baris perintah atau lingkungan di dalamnya.

Bukan teks layar, diterapkan di task ini:
- README, pengganti kalimat "Yang tetap tidak terlihat oleh agent: …": `Yang tetap tidak terlihat oleh agent sebelum MySQL menyala: opsi yang diberikan unit systemd, drop-in-nya atau skrip init sendiri kepada mysqld (--init-file, --defaults-file, MYSQL_HOME di lingkungan unit), User= yang berbeda dari opsi user, dan MySQL yang dinyalakan dengan tangan di luar layanannya. Bila start seperti itu melewati kunci, penjaga mengunci lagi dalam sekitar 5 detik selagi agent berjalan dan melaporkannya; selagi agent tidak berjalan tidak ada jaring. Sejak itu baris Kunci start berkata "belum terjamin" sampai start berikutnya yang tidak terlihat melewati kunci, jadi satu sebab membuka dua peringatan: "kunci start tidak dipakai MySQL" dan "belum terjamin terkunci". Keduanya tertutup oleh start seperti itu.`
- Spek 5b-3 bagian 8, pengganti kalimat sisa R-201: `R-201. Start layanan MySQL oleh agent tetap membawa lingkungan root; membersihkannya bisa mengubah cara mysqld_safe menemukan konfigurasinya, dan itu tidak terukur. Karena itu pada jenis initscript pemeriksaan kunci start dan pembacaan tata letak membawa MYSQL_HOME milik agent (R86). Itu cocok dengan start yang dibuat agent lewat skrip yang meneruskan lingkungannya. Itu tidak cocok dengan start saat boot atau lewat skrip yang membuang lingkungan, yang membaca <basedir>/my.cnf: di sana jawabannya bisa salah ke dua arah. Bila <basedir>/my.cnf ada, pemeriksaan menilai start seperti itu juga (tambahan rancangan butir 6). Bila tidak ada, dan my.cnf di MYSQL_HOME agent memuat baris kunci atau meng-include-nya lagi, pemeriksaan masih bisa menjawab "Terkunci" untuk start saat boot yang tidak membaca berkas itu. Perintah CLI agent membaca MYSQL_HOME dari shell pemanggilnya, jadi berkas konfigurasi yang dilihat CLI bisa berbeda dari yang dilihat agent. Semua ini butuh MYSQL_HOME yang dipasang orang di lingkungan agent atau shell. Jaring kedua tetap putaran penjaga yang membaca @@init_file.`

- [ ] **Step 1: Ukur dulu U19 (d)** sebagai test mysqld sungguhan: `TestBypassedStartsRecordedAndEnded`. Server dikarantina dengan kunci start terpasang; tiga start berturut-turut dengan `--skip-init-file`, `--init-file=<berkas lain>`, `--init-file=` (kosong) di baris perintah; sesudah tiap start satu putaran penjaga → hasil start tersimpan memuat jenis "bypassed" yang belum `Over` (juga bila start itu sekaligus dinilai "sempat bisa ditulis"); lalu start tanpa opsi itu → catatan itu `Over`. **Berhenti dan lapor** bila salah satu dari ketiganya tidak dicatat "tidak dipakai": P169 tidak menangkap yang dijanjikannya dan teks README di atas salah.
  `go test ./internal/agent/drivers/mysql/ -run 'TestBypassedStartsRecordedAndEnded' -count=1 -timeout 9m`
- [ ] **Step 2: Periksa dulu.** (a) Nama kunci jenis "bypassed" di `startResult.Kinds` dan arti `Over` (`A/start_result.go:35-39`, `judgeKinds` `:80-103`). (b) Putaran mana yang memanggil `reportQuarantineStart` (`A/startlock_guard.go:494`) dan apakah hasil start sudah tersimpan saat pemeriksaan paksa dijalankan; bila urutannya terbalik, pemeriksaan paksa dipindah sesudah penyimpanan. (c) Kalimat README dan kalimat R-201 di spek: cari teksnya, bukan nomor barisnya; **berhenti dan lapor** bila kalimat yang diganti tidak ditemukan.
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestBypassReasonStandsUntilLaterStart`: catatan "bypassed" belum `Over` → `Locked=false`, alasan P169 kata demi kata; sesudah `Over` → "Terkunci".
  - `TestBypassReasonPerServiceKind`: tiga bentuk `%s`; panjang ≤ 296 byte dengan nama unit dan jalur skrip terpanjang di daftar tetap.
  - `TestBypassNeverOverridesTodaysReason`: pemeriksaan hari ini "belum terjamin" + catatan "bypassed" → alasan hari ini (lanjutan tabel `TestStartLockNeverLooserThanToday` D1 dengan kolom "dengan hasil start tidak memakai kunci").
  - `TestThreeCallersSameAnswer`: `lockStart`, penjaga, laporan pertama.
  - `TestFirstSnapshotReadsStartResultFromFile`: agent baru menyala, belum ada putaran penjaga, berkas hasil start memuat "bypassed" → laporan pertama membawa P169.
  - `TestGuardRechecksInTheRoundThatJudgesAStart`: P169 muncul di putaran penilaian, dan hilang di putaran yang menilai start berikutnya, tanpa menunggu `startLockRetry`.
  - `TestBypassReasonGoneOutsideQuarantine`.
  - **Review Focus 5:** `TestBypassReasonAfterAgentDownStartStillStands`: MySQL dinyalakan ulang dengan benar selagi agent mati; sampai putaran penjaga pertama yang menjangkau MySQL, laporan pertama masih P169, dan putaran itu menghapusnya (salahnya hanya ke arah "belum terjamin"; kalimat "yang dilihat agent" benar).
  `go test ./internal/agent/drivers/mysql/ -run 'TestBypass|TestThreeCallersSameAnswer|TestFirstSnapshotReadsStartResult|TestGuardRechecksInTheRound' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Regresi dan ujung ke ujung.** `TestQuarantinedStockInstallLocked`: pemasangan uji bawaan dikarantina → "Terkunci", tanpa peringatan, pada jenis `systemd`, `initscript`, `mysqld_safe` (unit, dengan `Host` palsu per jenis). `TestE2EBypassedStartOpensAndClosesBothAlerts` (`internal/panel/`): master lama dikarantina; MySQL-nya dinyalakan dengan `--skip-init-file` → penjaga mengunci lagi, baris **Kunci start** "belum terjamin" dengan P169, peringatan "kunci start tidak dipakai MySQL" dan "belum terjamin terkunci" terbuka; dinyalakan ulang tanpa opsi → "Terkunci", keduanya tertutup.
  `go test ./internal/panel/ -run 'TestE2EBypassedStartOpensAndClosesBothAlerts' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** Ganti kalimat README dan spek dengan teks di atas (kata demi kata).
- [ ] **Step 6: Commit:** `fix(agent): start lock reads "not guaranteed" after a start that bypassed it`.

### Task D3: Catatan tahan di agent (butir 2, Perilaku 1)

Rancangan butir 2, Perilaku 1; U5; teks P139 (D10), P141 (D12). Task ini hanya
menulis, menghapus dan melaporkan catatan; penegakannya di D4. Aturan 4, 5 dan 6
mengikuti R115 (B3, B2, B1) dan lebih ketat daripada rancangan; urutan baca
dan tulis aturan 4 mengikuti R117 (R3). Aturan 10 memperluas pengaman start
D0c ke catatan tahan.

**Files:**
- Create: `A/hold.go`, `A/hold_test.go`
- Modify: `A/promote.go` (`restoreAs` di `openWrites` `:626-647`, `ownWritesHeld` `:703`, `textOldUnread` `:749`, baris log `:653-654` versi rancangan, `finishPromote` `:1048`), `A/configure.go` (`mysql.setReadOnly` `:96`), `A/driver.go` (`Register` `:215`), `A/pins.go` (`SetRole` `:519`, `settleRebuilt` `:817`), `A/promoting_guard.go` (`promotingGuarded` `:22`), `A/promote_lock.go` (`GuardTick` `:802`, `guardRaceHook` `:884`), `A/promote_pending.go` (penghitung permintaan promote), `A/promote_open.go` (`settleLeftOpenAtStart` `:362`), `A/promote_files.go` (`WritePromoting` `:199`, `ClearPromoting` `:219`), `A/replica_start.go` (`replicaStartOffWanted`, D0c), `A/status.go`, `A/health.go`; `internal/proto/mysql.go` (`MySQLStatus`), `internal/proto/health.go` (`HealthSnapshot`)
- Test: `A/hold_test.go`, `A/promote_test.go` (atau berkas test promote yang ada), `A/pins_test.go`, `A/promoting_guard_test.go`

**Interfaces:**
- Consumes (ada): `Pins.ReadPromoting`, `Pins.ClearPromoting`, `writeJSON`, `readJSON`, `Driver.PromoteRequestPending`, `NoWrites`.
- Produces:
  ```go
  // HoldFile is the hold record in the pin directory (synced on write).
  const HoldFile = "promote-hold"

  // Hold: replication on this replica is held after a promote that did
  // not finish. Cause is one of the HoldCause constants.
  type Hold struct {
      OldSource string    // host:port of the master the promote was from
      At        time.Time // when the hold began (kept on a rewrite)
      Cause     string
  }
  const (
      HoldCauseRestore = "restore"     // promote undone, own writes not excluded
      HoldCauseCommand = "command"     // mysql.holdCandidate (Task D10)
      HoldCauseRelock  = "relock"      // mysql.setReadOnly on over a promote record
      HoldCauseFound   = "found"       // the agent found a locked replica holding a promote record
  )
  // WriteHold writes the record; one already on file keeps its At.
  func (p *Pins) WriteHold(h Hold) error
  // WriteFoundHold is rule 4's write. Under recMu (the lock every write
  // and removal of the promote record and of the hold record takes in
  // this process) it reads both records again and writes the hold, with
  // HoldCauseFound and seen.OldSource, only when the promote record on
  // file equals seen and no hold record is on file. written is false,
  // with a nil error, when it wrote nothing.
  func (p *Pins) WriteFoundHold(seen Promoting, at time.Time) (written bool, err error)
  // promoteRequestsSeen counts every unit ever added to promoteReqs and
  // never goes down (promoteReqs itself goes up and down). Rule 4 reads
  // it before the records and requires it unchanged at the write.
  func (d *Driver) promoteRequestsSeen() uint64
  func (p *Pins) ReadHold() (Hold, bool, error)
  func (p *Pins) ClearHold() error
  // ClearHoldAndPromoting removes the hold record, then the promote record.
  func (p *Pins) ClearHoldAndPromoting() error

  // proto: unix seconds, 0 = not held (keeps HealthSnapshot comparable).
  // MySQLStatus:    HeldSince int64 `json:"held_since,omitempty"`
  // HealthSnapshot: HeldSince int64 `json:"held_since,omitempty"`
  ```
  `WriteHold` dan `WriteFoundHold` berbagi **satu** badan tulis, satu-satunya tempat catatan tahan ditulis; D13a menambahkan di badan itu penghapusan tanda "terbuka".

Aturan (keempat tempat tulis, lalu tempat hapus):
1. `restoreAs` saat `ownWritesHeld` menahan, **untuk keempat sebabnya** (lihat "Fakta rancangan yang sudah berubah"), sebelum teksnya dikembalikan: `WriteHold{OldSource: key, Cause: HoldCauseRestore}`. Gagal menulis → teks tahan tetap dikembalikan, kegagalannya dicatat di log pekerjaan (`catatan tahan gagal ditulis: %v`) dan di log agent; bila catatan promote ada, aturan 4 menulisnya di putaran penjaga berikutnya.
2. `mysql.setReadOnly` on pada server berpin replika yang `read_only`-nya terbaca OFF **dan** punya catatan promote yang terbaca: `WriteHold{Cause: HoldCauseRelock, OldSource: catatan itu}` sebelum pernyataan kunci dikirim. Tanpa catatan promote: tidak (langkah muat data memakai perintah yang sama). Catatan promote tidak terbaca → perintah berjalan seperti hari ini, tanpa catatan tahan, dan kegagalan bacanya dicatat.
3. Perintah tahan: di D10 (memakai `WriteHold`).
4. **Ditemukan agent** (R115/B3, R117/R3; lebih ketat daripada rancangan butir 2, Perilaku 1, yang menuntut replikasi berhenti): saat agent menyala (`Register`, sesudah `settleLeftOpenAtStart`), tanpa gagal bila MySQL belum menjawab, **dan di tiap putaran penjaga** untuk pin replika (`GuardTick`, di bawah `promoteMu`; putaran yang dilewati karena sebuah perintah memegang `promoteMu` dicoba lagi di putaran berikutnya): pin replika, catatan promote **terbaca** ada di berkas, kedua bendera ON, tidak ada permintaan promote di agent ini (`PromoteRequestPending`), belum ada catatan tahan → catatan tahan `{OldSource: master lama di catatan itu, Cause: HoldCauseFound}` ditulis lewat `WriteFoundHold`, menurut urutan baca dan tulis di bawah, **apa pun keadaan replikasinya** (berjalan, `Connecting`, berhenti, tanpa kanal). Penjaga D4 lalu menghentikan replikasinya; sampai D4 masuk catatan itu hanya ditulis dan dilaporkan. Catatan promote tidak terbaca → tidak ada catatan tahan yang ditulis (P108 menolak di sana) dan kegagalan bacanya dicatat. Server yang bisa ditulis atau setengah terkunci (`read_only` ON, `super_read_only` OFF) tidak ditahan di sini: kelanjutan promote yang mengurusnya. **Mengapa tiap putaran, bukan hanya saat menyala:** server yang kembali berpin replika lewat `set-role replica` sesudah `set-role quarantined` (petunjuk batal pertanyaan P57), atau yang terkunci lagi lewat jalan selain `mysql.setReadOnly`, tidak boleh memegang catatan promote tanpa catatan tahan sampai agent kebetulan dinyalakan ulang: teks penolakan dan teks "sudah berakhir" panel menunjuk ke halaman replikanya, dan hanya baris "Ditahan" yang punya jalan keluar di sana. Pembersihan, di tempat yang sama: catatan tahan pada server berpin **master** → `ClearHold`; pada pin karantina atau unassigned kedua catatan **dibiarkan**.

   **Urutan baca dan tulis aturan 4** (R117/R3). `mysql.promote` tidak memegang `promoteMu`, jadi tanpa urutan ini sebuah promote bisa menyeberang di antara baca dan tulis penjaga. Urutannya tetap, saat menyala dan di tiap putaran:
   - (1) `PromoteRequestPending()` benar → tidak ada catatan tahan yang ditulis di putaran ini. Selain itu `n := promoteRequestsSeen()`. Penghitung itu naik di **tiap** tempat `promoteReqs` naik (pembaca permintaan di `trackPromoteRequests`, `A/promote_pending.go:33`; `startPromoteJob`, `:46`; `settleLeftOpenAtStart`, `A/promote_open.go:362`; satu fungsi menaikkan keduanya) dan tidak pernah turun. `promoteReqs` sendiri naik dan turun: dua pembacaannya yang sama-sama nol tidak membuktikan tidak ada promote di antaranya.
   - (2) Baca berkas catatan tahan dan berkas catatan promote. Catatan tahan sudah ada, atau catatan promote tidak ada → selesai, **MySQL tidak ditanya** (pemeriksaan ini berjalan di tiap putaran penjaga, 5 detik; pada server tanpa catatan promote biayanya dua pembacaan berkas). Lalu `guardRaceHook("found-read")`.
   - (3) Baru sesudah itu baca kedua bendera dari MySQL. Tidak dijawab, atau tidak kedua-duanya ON → selesai; putaran berikutnya memeriksa lagi.
   - (4) `guardRaceHook("before-hold")`, lalu tulis **hanya bila** `!PromoteRequestPending()` **dan** `promoteRequestsSeen() == n`. Penulisnya `WriteFoundHold(catatan promote yang dibaca di (2), waktu sekarang)`: di bawah `recMu` ia membaca lagi kedua berkas dan menulis hanya bila catatan promote di berkas **sama** field demi field dengan yang dibaca penjaga (`At` dengan `Equal`; sesudah D13a termasuk tanda "terbuka") dan belum ada catatan tahan. Tidak menulis bukan galat: tidak ada yang diubah, dan putaran berikutnya memeriksa lagi.

   `recMu` kunci baru di `Pins`, kunci daun (tidak ada kunci lain yang diambil di bawahnya), dipegang selama tiap tulis dan hapus catatan promote dan catatan tahan di proses agent: `WritePromoting`, `ClearPromoting`, `WriteHold`, `WriteFoundHold`, `ClearHold`, `ClearHoldAndPromoting` (dan `MarkPromotingOpened`, D13a). Yang dicegah: (a) promote yang **berakhir** di antara baca dan tulis (`restore`-nya menghapus catatan dan menjalankan replikasi): tanpa urutan ini replika sehat mendapat catatan tahan dan D4 menghentikan replikasinya tanpa sebab; (b) promote yang **mulai** di antara baca dan tulis: tanpa urutan ini tulisan penjaga menghapus tanda "terbuka" (D13a) milik promote yang sedang berjalan. Yang tersisa, permintaan promote yang dibaca sesudah pemeriksaan (4) dan belum menyentuh catatan, sama dengan urutan sah "ditahan dulu, lalu promote datang" (`mysql.promote` tidak ditolak karena catatan tahan, D4). `set-role` root berjalan di proses lain dan tidak memegang `recMu`: catatan tahan yang tertulis sesaat sesudah `set-role master` dihapus pembersihan di putaran berikutnya.
5. Hapus keduanya (`ClearHoldAndPromoting`): `finishPromote` yang berhasil (di tempat `ClearPromoting` hari ini, `:1082`); `restoreAs` yang menjalankan replikasi lagi (`:637`); `settleRebuilt` (`:831`); `SetRole` **hanya bila peran barunya master** (jalan root kalimat P134k). `SetRole` ke karantina, ke unassigned, dan dari replika ke replika: kedua catatan **tetap** (R115/B2: sesudah `set-role quarantined` lalu `set-role replica` server itu harus sama terjaganya seperti sebelumnya; karantina berakhir dengan catatan terhapus hanya lewat `settleRebuilt`, sesudah isi server diganti di bawah persetujuan root).
6. **`mysql.releaseRole` tidak menghapus catatan apa pun, dan ditolak selama catatan promote ada** (R115/B1; rancangan butir 2, Perilaku 1 menyebut "pelepasan peran", ditulis sebelum catatan promote menjadi penjaga): `"mysql.releaseRole": true` ditambahkan ke `promotingGuarded` (`A/promoting_guard.go:22`), jadi pada pin replika dengan catatan promote terbaca jawabannya P107 dengan nama perintah itu, tidak terbaca → P108 (sesudah D4: P183 bila ditahan; sesudah D13a: P182, P184). Tanpa penolakan itu panel yang dibobol melepas peran kandidat yang sudah terbuka dan kanalnya sudah dihapus (`RESET REPLICA ALL` di `finishPromote`, `A/promote.go:1056-1061`, sebelum `PromoteToMaster` `:1074`), lalu memuat ulang server itu tanpa root. Pada server yang ditahan **tanpa** catatan promote `mysql.releaseRole` berjalan seperti hari ini dan catatan tahan **tetap** (server yang kelak dipin replika lagi tetap ditahan sampai bukti D4 melepasnya). *Harganya untuk operator* (dibetulkan R117/R1; pengirim perintah itu di panel diukur di `b4b2fe2`): pin replika pemegang catatan promote tidak bisa dilepas dari panel sampai catatan itu berakhir (bukti **Start replika**, promote tuntas, bangun ulang di bawah persetujuan root, atau `set-role master` root). Untuk tombol **Lepas replika** itu bukan harga baru: dengan pilihan hentikan replikasi, `DetachReplica` (`P/controls.go:119-133`) mengirim `mysql.stopReplica`, `mysql.resetReplica`, lalu `mysql.releaseRole`, dan agent sudah menolak hari ini di `mysql.resetReplica` (sudah di `promotingGuarded`), jadi `mysql.releaseRole` tidak tercapai; tanpa pilihan itu panel tidak mengirim apa pun. **Hapus server** (`P/controls.go:226`) dan pembatalan **Buat replika** (`P/runner.go:1778`) mengirim `mysql.releaseRole` dan hanya mencatat galatnya: panel melanjutkan seperti hari ini, dan yang berubah hanya pin di agent, yang tetap replika dengan kedua catatannya sebagai ganti menjadi unassigned.
7. `mysql.status` dan laporan kesehatan membawa `HeldSince` (dari `Hold.At`); berkas tidak terbaca → field tidak diisi dan galatnya dicatat (penegakan D4 tetap menolak).
8. P139 menggantikan **hanya** kalimat penutup `textOldUnread` (`Jangan jalankan replikasi kembali sendiri; hubungi administrator MySQL, yang memeriksa hal itu begitu master lama bisa dibaca`). Tiga kepala lain (`divergedText` dengan `textNothingByHand`) tidak diubah: larangan "dengan tangan" di sana tetap benar.
9. P141 menggantikan baris log "seperti sebelum promote" pada jalur `trusted` yang menjalankan replikasi padahal replikasi sudah berhenti saat promote mulai. **Periksa dulu** apakah baris itu masih ada (Task 21 menulis P43 di sana); bila P43 sudah berkata hal yang sama, P141 tidak dipakai dan dilaporkan.
10. **Pengaman start D0c juga untuk catatan tahan.** `replicaStartOffWanted` (D0c) menjadi: catatan promote **atau catatan tahan** ada di berkas, atau salah satunya tidak terbaca. Dengan itu MySQL server yang ditahan tidak menjalankan replikasi sendiri saat menyala, juga selagi agent mati; `guardReplicaStart` (D0c) memasang `skip_replica_start` paling lambat satu putaran sesudah catatan tahan ditulis dan melepasnya sesudah kedua catatan hilang (bukti D4, promote tuntas, `settleRebuilt`). **Sesudah `set-role master` (aturan 5) kedua catatan juga hilang, tetapi nilai itu tidak dilepas begitu saja** (R124/F1): `SetRole` tidak menyentuh MySQL, jadi kanal kandidat yang sudah terbuka masih ada, dan dari empat cara catatan berakhir hanya di sini server itu tetap yang bisa ditulis dan masih punya kanalnya. Pada server berpin master nilai itu dilepas hanya sesudah MySQL menjawab bahwa tidak ada kanal replikasi yang terkonfigurasi (D0c aturan 4a, dibangun D0c); selama kanal itu ada, MySQL master baru yang menyala ulang tidak menjalankannya. Task ini tidak menambah pernyataan MySQL: hanya syarat itu, dan test bahwa aturan 4a tetap berlaku sesudah `SetRole` menghapus catatan.

Teks dan keadaan:

| Id | Teks | Keadaan yang mencapainya | Jalan keluar yang disebut |
|---|---|---|---|
| P139 (D10) | penutup `textOldUnread`: `Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel` | promote batal, master lama tidak terbaca, uuid sendiri di `gtid_executed`, tidak `trusted` | halaman replika (D5: kalimat P134a/b/c/k menurut keadaan) |
| P141 (D12) | log pekerjaan: `master lama %s tidak bisa dibaca (%s); server ini tidak bisa ditulis selama promote ini, jadi replikasi dijalankan` | promote batal, master lama tidak terbaca, `trusted` | tidak ada (replikasi berjalan) |

- [ ] **Step 1: Ukur dulu U5 dan keadaan sesudah mysqld menyala sendiri** (R115/B3), sebagai test regresi mysqld sungguhan yang tinggal:
  - (a) `TestHeldWithoutMarkerStartReplicaRunsToday`: replikasi dihentikan sebelum promote, promote darurat batal dengan master lama tidak terbaca dan uuid sendiri di set, percobaan tidak menulis catatan promote → `mysql.startReplica` hari ini menjalankan replikasi tanpa memeriksa apa pun.
  - (b) `TestHeldReplicationStartsItselfAfterMysqldRestart`: kandidat ditahan (keadaan hari ini: tanpa catatan promote dan tanpa catatan tahan, jadi tanpa pengaman D0c), mysqld dinyalakan ulang → kanal berjalan sendiri. Sesudah Step 3 test ini **dibalik** menjadi `TestHeldDoesNotReplicateAfterMysqldRestart` (aturan 10): catatan tahan ditulis, satu putaran penjaga, agent dihentikan, mysqld dinyalakan ulang → IO dan SQL `No`.
  - (c) `TestRebootStateOfMarkerHolder`, tiga subtest. Tiap subtest mencatat di log test, **sesudah mysqld menyala sendiri dan sebelum agent menyentuhnya** (agent test dihentikan dulu), lalu sekali lagi sesudah rutin menyala agent (`Register`: `settleLeftOpenAtStart`) dan satu putaran penjaga: `@@global.read_only`, `@@global.super_read_only`, `Replica_IO_Running`, `Replica_SQL_Running`, dan dari mana nilai bendera itu datang (`performance_schema.persisted_variables`, berkas konfigurasi, `init_file` kunci start):
    - (i) kandidat pemegang catatan promote yang **belum dibuka** (promote dihentikan sesudah catatan ditulis, sebelum pernyataan pembuka), mysqld dinyalakan ulang. Harapan: kedua bendera ON. Replikasi berjalan sendiri (`Yes` atau `Connecting`), kecuali putaran penjaga D0c sempat memasang `skip_replica_start` sebelum agent dihentikan: catat mana yang terjadi dan nilai `@@global.skip_replica_start`; aturan 4 menahan keduanya.
    - (ii) agent dihentikan di antara penulisan catatan promote dan `STOP REPLICA`, mysqld tidak dimatikan. Harapan: kedua bendera ON; replikasi berjalan.
    - (iii) kandidat yang **sudah dibuka** promote (pernyataan pembuka dijawab OK, `SET PERSIST`, `A/promote_open.go:122-123`; promote dihentikan sebelum `RESET REPLICA ALL`), mysqld dinyalakan ulang. Harapan (D0c): `@@global.skip_replica_start` 1 dan replikasi **tidak** berjalan (`Replica_IO_Running` dan `Replica_SQL_Running` keduanya `No`). **Catat** apakah server itu kembali bisa ditulis, kedua bendera ON, atau setengah terkunci, dan apa yang menentukannya. Dua hasil punya cerita di "Sambungan butir 3": bisa ditulis dengan replikasi berhenti → tabel Perilaku 4 butir 3; kedua bendera ON → ditahan aturan 4.
  **Lanjut** bila (a), (b), (i), (ii) dan (iii) seperti harapan. **Berhenti, tidak ada kode produk, lapor ke pengendali dengan keluaran ukurnya** bila: (a) atau (b) tidak terjadi (Fakta butir 2 salah di titik itu); di (i) atau (ii) bendera tidak terbaca kedua-duanya ON; di (iii) hasilnya setengah terkunci; di (iii) `Replica_IO_Running` atau `Replica_SQL_Running` bukan `No` (pengaman D0c tidak bekerja di keadaan yang dijaminnya: kandidat yang sudah terbuka menerapkan tulisan master lama di atas tulisannya sendiri); atau di (iii) hasilnya berbeda antara "sebelum agent" dan "sesudah agent menyala" tanpa dijelaskan `settleLeftOpenAtStart` atau `guardReplicaStart` (agent sendiri mengubah bendera kandidat yang sudah terbuka). Catat juga, tanpa aturan berhenti, bahwa pada kandidat yang ditahan **dengan** catatan promote `mysql.startReplica` kini dijawab P107.
  `go test ./internal/agent/drivers/mysql/ -run 'TestHeldWithoutMarkerStartReplicaRunsToday|TestHeldReplicationStartsItselfAfterMysqldRestart' -count=1 -timeout 9m`, lalu `-run 'TestRebootStateOfMarkerHolder' -count=1 -timeout 9m`.
  Sesudah D4, test pertama dibalik menjadi test penolakan (D4 Step 3).
- [ ] **Step 2: Periksa dulu.** (a) Keempat cabang `ownWritesHeld` dan satu-satunya pemanggilnya (`restoreAs`); bila ada pemanggil lain, ia juga menulis catatan. (b) Tempat `ClearPromoting` dipanggil (`A/pins.go:831`, `A/promote.go:553`, `:637`, `:1082`): `:553` (`checkResume`, catatan kedaluwarsa) sudah tidak ada sesudah D0a-1. (c) `SetRole` (`A/pins.go:519`): di mana peran baru diketahui; pastikan hari ini ia tidak menyentuh catatan promote. `mysql.releaseRole` (`A/replication.go:175`, `refuseReplicating` `:680`, `Pins.Release` `A/pins.go:704`): urutan `d.allow` terhadap `promotingRefusal`, supaya penolakan catatan promote datang sebelum ada yang diubah; pengirim perintah itu di panel, diukur di `b4b2fe2`: **Lepas replika** dengan pilihan hentikan replikasi (`DetachReplica`, `P/controls.go:131`, sesudah `mysql.stopReplica` dan `mysql.resetReplica`), **Hapus server** (`:226`) dan pembatalan **Buat replika** (`P/runner.go:1778`); ketiganya hanya mencatat galatnya dan melanjutkan. Pastikan itu masih benar dan tulis di laporan apa yang dilihat operator di tiap tempat saat agent menolak (untuk D5 dan D20). (d) `HealthSnapshot` dibandingkan dengan `==` di mana; field `int64` tidak mengubahnya. (e) `GuardTick` untuk pin replika (`A/promote_lock.go:802`): tempat pemeriksaan aturan 4 dipasang, di bawah `promoteMu`, dan bagaimana putaran yang dilewati dicoba lagi. (f) Selagi `mysql.promote` berjalan, `PromoteRequestPending` benar dari sebelum catatan promote ditulis sampai perintah itu selesai, juga di jalur `restore`: bila di dalam satu perintah promote ada jendela "catatan ada, permintaan tidak", **berhenti dan lapor** (aturan 4 akan menahan kandidat di tengah promote). Lalu jendela aturan 4 sendiri (R117/R3): telusuri urutan (1) sampai (4) terhadap sebuah `mysql.promote`, yang tidak memegang `promoteMu`. Tiap tempat `promoteReqs` naik juga menaikkan penghitung; tiap penulis dan penghapus catatan promote dan catatan tahan di proses agent memegang `recMu` (tulis daftarnya di laporan: `grep -rn 'PromotingFile\|HoldFile' internal/agent/drivers/mysql/`); tidak ada yang mengambil kunci lain di bawah `recMu` (`SetRole` dan `settleRebuilt` memanggil penghapus selagi memegang `Pins.mu`: urutannya selalu `Pins.mu` lalu `recMu`). **Berhenti dan lapor** bila ada jalur promote yang membaca catatan lalu bertindak atas isi atau tandanya tanpa membaca lagi, sehingga catatan tahan yang tertulis di antaranya memberi hasil yang berbeda dari urutan "ditahan dulu, lalu promote datang".
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestHoldRecordRoundTrip`; `TestWriteHoldKeepsFirstTime`; `TestHoldFileSynced` (lewat seam tulis yang ada).
  - `TestRestoreHoldWritesRecord`: subtest per sebab (transaksi sendiri; perbandingan gagal; set sendiri tidak terbaca; master tidak terbaca dengan uuid sendiri, masing-masing (a) replikasi sudah berhenti, (b) catatan percobaan sebelumnya, (c) pernyataan pembuka sudah dikirim) → catatan ada dengan `HoldCauseRestore` sebelum galat kembali.
  - `TestRestoreStartsReplicationClearsBoth`.
  - `TestTextOldUnreadEndsWithP139`: teks utuh; tiga kepala lain tidak berubah (dibandingkan dengan teks hari ini).
  - `TestRelockOverPromoteRecordHolds`; `TestRelockWithoutPromoteRecordDoesNotHold`; `TestRelockOnAlreadyReadOnlyDoesNotHold`.
  - `TestFoundHoldWhateverReplicationDoes`: pin replika + catatan promote terbaca + kedua bendera ON + tanpa permintaan promote × replikasi (berjalan; `Connecting`; berhenti; tanpa kanal) → catatan tahan dengan `HoldCauseFound` dan `OldSource` dari catatan promote, saat menyala **dan** di putaran penjaga; `TestFoundHoldNotWhilePromotePending`; `TestFoundHoldNotWhenWritableOrHalfLocked`; `TestFoundHoldNotWhenMarkerUnreadable` (galat dicatat); `TestFoundHoldRetriedUntilMySQLAnswers`; `TestFoundHoldKeepsExistingRecord` (catatan tahan yang ada tidak ditimpa: `At` dan `Cause` tetap); `TestFoundHoldNotAcrossPromote` (R117/R3, dengan `guardRaceHook`; permintaan promote masuk lewat jalur sungguhan yang menaikkan penghitung, bukan dengan menyetel penghitung): (a) di tahap `"found-read"` sebuah `mysql.promote` dibaca dan **berakhir** (`restore`-nya menghapus catatan promote dan menjalankan replikasi) → tidak ada catatan tahan di akhir putaran; (b) di tahap `"before-hold"` sebuah `mysql.promote` dibaca dan masih berjalan → tidak ada catatan tahan, berkas catatan promote sama byte demi byte; (c) di tahap `"before-hold"` sebuah `mysql.promote` dibaca dan **sudah dijawab** (ditolak di gerbang, catatan tidak disentuh) → tidak ada catatan tahan di putaran ini, ada di putaran berikutnya; `TestFoundHoldWriteOnlyOverSameMarker` (`WriteFoundHold`: catatan promote di berkas diganti dengan `At` lain, atau dihapus, atau catatan tahan sudah ada → `written` false tanpa galat, tidak ada berkas yang berubah); `TestFoundHoldAsksMySQLOnlyWithMarker` (tanpa catatan promote, dan dengan catatan tahan yang sudah ada: pemeriksaan aturan 4 tidak membuka koneksi MySQL); `TestPromoteRequestsSeenNeverGoesDown` (naik di ketiga tempat; `promoteDone` tidak menurunkannya); `TestHoldClearedOnMasterPinKeptOnQuarantinedAndUnassigned`.
  - `TestSetRoleToMasterClearsHoldAndPromoting`; `TestSetRoleToQuarantinedOrUnassignedKeepsBoth` (dari replika; kedua berkas sama byte demi byte); `TestSetRoleReplicaToReplicaKeepsHold`; `TestQuarantineThenReplicaIsHeldAgain` (`set-role quarantined` lalu `set-role replica`: kedua berkas sama byte demi byte; bila sebelumnya tidak ada catatan tahan, satu putaran penjaga menulisnya); `TestSettleRebuiltClearsHold`; `TestFinishPromoteClearsHold`.
  - **R115/B1:** `TestReleaseRoleRefusedWhilePromoteRecord`: dua keadaan, (1) bisa ditulis, pin replika, catatan promote, tanpa kanal (sesudah `RESET REPLICA ALL` di `finishPromote`, sebelum `PromoteToMaster`); (2) ditahan, kedua bendera ON, tanpa kanal; masing-masing × catatan terbaca (P107 dengan `mysql.releaseRole`) dan tidak terbaca (P108) → ditolak, pin tetap replika, berkas catatan promote dan catatan tahan sama byte demi byte, `mysql.dropDatabases` sesudahnya tetap ditolak. `TestReleaseRoleOnHeldWithoutPromoteRecordKeepsHold`. `TestEveryReplicationStarterIsGuardedOrExempt` (D0a-1) tetap hijau dengan `mysql.releaseRole` di himpunan.
  - `TestStatusAndSnapshotCarryHeldSince`; `TestSnapshotStillComparable`.
  - Aturan 10: `TestReplicaStartOffWantedForHold` (catatan tahan tanpa catatan promote → `Wanted`; keduanya hilang → tidak; catatan tahan tidak terbaca → `Wanted`). `TestSetRoleToMasterKeepsReplicaStartOffWhileChannel` (R124/F1): pemegang catatan promote dan catatan tahan, berkas pengaman ada, kanal terkonfigurasi; `SetRole` ke master → kedua catatan hilang; satu putaran penjaga → tidak ada `RESET PERSIST`, berkas pengaman tetap; kanal dihapus, satu putaran lagi → `RESET PERSIST` dan berkas hilang. mysqld sungguhan, dijalankan sendiri: `TestHeldDoesNotReplicateAfterMysqldRestart` (Step 1 (b) yang dibalik), `-run 'TestHeldDoesNotReplicateAfterMysqldRestart' -count=1 -timeout 9m`.
  `go test ./internal/agent/drivers/mysql/ ./internal/proto/ -run 'TestHold|TestWriteHold|TestRestoreHold|TestRestoreStartsReplication|TestTextOldUnread|TestRelock(Over|Without|OnAlready)|TestFoundHold|TestPromoteRequestsSeen|TestReplicaStartOffWantedForHold|TestHoldClearedOnMasterPin|TestSetRole(ToMaster|ToQuarantinedOrUnassigned|ReplicaToReplica)|TestQuarantineThenReplicaIsHeldAgain|TestReleaseRole(Refused|OnHeld)|TestSettleRebuiltClearsHold|TestFinishPromoteClearsHold|TestStatusAndSnapshotCarryHeldSince|TestSnapshotStillComparable' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Commit:** (dua) `fix(agent): refuse releaseRole on a server holding a promoting marker`; `feat(agent): record the hold of a replica after a promote that did not finish`.

### Task D4: Penegakan catatan tahan; bukti dan lepas (butir 2, Perilaku 2 sampai 5)

Rancangan butir 2, Perilaku 2, 3, 4, 5, 8; U11; teks P136 (D7), P137 (D8),
P138 (D9), P148 (D26), P161 (D40), P162 (D41); P171 (R114 butir 2); P183
(R114 butir 1 (b)); P187 (R115/F1). Jalan (b) di "Sambungan butir 3"
("Berlaku untuk semua task D") adalah cerita yang ditegakkan task ini.

**Files:**
- Create: `A/hold_release.go`, `A/hold_release_test.go`
- Modify: `A/pins.go` (`Allow` `:883`, `sourceOf`), `A/promoting_guard.go`, `A/replication.go` (`mysql.startReplica` `:127`, `mysql.startUntil`, `mysql.setReplicationFilter`, `mysql.configureReplication`), `A/repoint.go` (`:198`, `:233`), `A/promote_lock.go` (`GuardTick` `:802`), `internal/proto/mysql.go`
- Test: `A/hold_release_test.go`, `A/promoting_guard_test.go`, `A/repoint_test.go`

**Interfaces:**
- Consumes (D3): `Pins.ReadHold`, `Pins.ClearHoldAndPromoting`, `Hold`. Consumes (ada): `readPeer`, `dialAt`, `Pins.SourceDial`, `ownWrites(ctx, db, set)`, `candidateSetUnknown`, `Driver.PromoteRequestPending`, `currentStatus`, `promoteMu`, `Pins.promotingRefusal`.
- Produces:
  ```go
  // proto: the parameter of mysql.startReplica (absent from a 0.2.0 panel).
  type StartReplicaParams struct {
      // Source is the master's account for the hold's proof; nil when the
      // panel sends none.
      Source *PeerCred `json:"source,omitempty"`
  }
  // proto.ReplicaStatus gains, in mysql.startReplica's answer only:
  //   HoldReleased bool `json:"hold_released,omitempty"`

  // heldRefusal refuses cmd on a server pinned replica or unassigned with a
  // hold record (readable or not); nil when there is none, and always nil on
  // a server pinned master or quarantined. cmd is a command that starts
  // replication: P138 for mysql.startReplica without Source, P187 for the rest.
  func (d *Driver) heldRefusal(cmd string) error

  // releaseHold proves this server holds nothing its pinned master lacks
  // and starts replication again; the caller holds promoteMu.
  func (d *Driver) releaseHold(ctx context.Context, h Host, src proto.PeerCred) (*proto.ReplicaStatus, error)

  // guardHeld stops replication found running on a held server pinned
  // replica; nothing on any other pin, and nothing
  // while a promote request is pending. The caller holds promoteMu.
  func (d *Driver) guardHeld(ctx context.Context, h Host)
  ```

Aturan:
- **Selama catatan tahan ada** (atau berkasnya tidak terbaca) pada server berpin replika atau unassigned, agent menolak setiap perintah yang menjalankan replikasi, kecuali: `mysql.startReplica` dengan `Source` (bukti), `mysql.repoint`, `mysql.promote`. Daftar perintahnya ditetapkan di Step 2 dari kode (yang terlihat: `mysql.startReplica`, `mysql.startUntil`, `mysql.setReplicationFilter` (`STOP … START`), `mysql.configureReplication` bila ia memulai kanal). Teks penolakannya: `mysql.startReplica` tanpa `Source` → P138 (baris 1 bukti); **perintah lain** → P187 dengan nama perintahnya (R115/F1: di sana "perbarui panel" tidak benar). Pada server yang ditahan **dan** memegang catatan promote, penolakan catatan promote (P183) datang lebih dulu; P187 hanya terlihat pada server yang ditahan tanpa catatan promote. Pada server berpin **karantina** atau **master** `heldRefusal` dan `guardHeld` tidak berbuat apa-apa (R115/B2): `set-role quarantined` tidak menghapus catatan tahan (D3), dan di sana mode ketat dan `guardQuarantined` yang berlaku. Pada server berpin karantina `mysql.startReplica`, dengan atau tanpa `Source`, **tidak pernah** masuk ke `releaseHold` dan tidak menghapus catatan apa pun (R117/R2): ia sampai ke gerbang ketat (`strictProtected`, `A/strict.go:79`), dan sesudah disetujui root berjalan seperti hari ini, dengan jawaban tanpa `HoldReleased`. Di sana hanya `settleRebuilt` yang menghapus kedua catatan.
- **Urutan terhadap P107** (R114 butir 1 (a)): di `Pins.Allow`, `mysql.startReplica` pada server yang punya catatan tahan **terbaca** dan catatan promote terbaca tidak dijawab P107; ia diteruskan ke bukti. Catatan promote **tidak terbaca** → P108 seperti hari ini. Semua perintah lain di `promotingGuarded` (termasuk `mysql.setReplicationFilter`, D0a-1, dan `mysql.releaseRole`, D3) tetap ditolak pada server yang ditahan dan memegang catatan promote: **catatan tahan tidak melonggarkan penolakan pemuatan** (R114 butir 1 (b)); teksnya di sana P183, yang menyebut jalan root. Server yang ditahan **tanpa** catatan promote tidak terkena `promotingGuarded`: **Resync ulang** dari panel berjalan, dan salinan penuh yang berhasil menghapus catatan tahan lewat bukti di **Start replika** penutupnya (D5 mengirim akun di langkah itu).
- **Bukti** (`releaseHold`), di bawah `promoteMu`; yang pertama cocok menolak:

  | Urutan | Syarat | Tidak → |
  |---|---|---|
  | 1 | `Source` dikirim | P138 |
  | 2 | tidak ada permintaan promote di agent ini | P162 |
  | 3 | kanal replikasi ada (`currentStatus` tidak nil) | P148 |
  | 4 | kedua bendera server ini ON | P161 (`%s` = `writableFlags`-nya sendiri: `read_only=…, super_read_only=…`) |
  | 5 | master terbaca: `Source` harus sumber yang dipin (`sourceOf` → penolakan pin sumber yang ada), dibaca di alamat tercatat (`SourceDial`, `dialAt`) | P137 |
  | 6 | set server ini dan set master memuat GTID (`candidateSetUnknown` salah untuk keduanya) | P171 |
  | 7 | `GTID_SUBTRACT(set server ini, set master)` kosong | P136 |

  Lolos → `ClearHoldAndPromoting`, lalu `START REPLICA` dan `awaitStarted` seperti `StartReplica`; jawaban membawa `HoldReleased: true`. `START REPLICA` gagal sesudah catatan dihapus → galat seperti hari ini; server tidak ditahan lagi (buktinya sudah lolos).
- **Penjaga:** di `GuardTick` untuk pin replika, sesudah `guardStartLock` dan sesudah pemeriksaan "ditemukan agent" D3 (yang bisa menulis catatan tahan di putaran yang sama): catatan tahan ada dan `!PromoteRequestPending()` → bila IO atau SQL berjalan, `STOP REPLICA`; dicatat `Warn` paling banyak sekali per `warnEvery`. Selagi ada permintaan promote: tidak disentuh (promote menjalankan penerap relay log sendiri).
- **`mysql.repoint`** yang lolos pemeriksaan selisihnya sendiri (langkah 3, `A/repoint.go:19-52`) dan menjalankan replikasi ke master baru → `ClearHoldAndPromoting` sebelum `START REPLICA` (`:233`). Ada selisih → seperti sekarang ("Perlu dibangun ulang"), kedua catatan tetap. Jalur gagal yang menjalankan lagi kanal lama (`:198`) pada server yang ditahan: **tidak** menjalankannya; catatan tetap.
- **`mysql.promote`**: logika tidak berubah; berhasil dan `restore` sudah di D3.
- Versi campuran: panel 0.2.0 tidak mengirim `Source` → P138. Agent 0.2.0 tidak mengenal apa pun dari ini.
- Tidak dikerjakan: tombol atau perintah root baru untuk melepas penahanan.

Teks dan keadaan (semua dari agent; server tetap ditahan):

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P136 (D7) | `server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: "Resync ulang" di halaman replika ini. Bila "Resync ulang" ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu` | baris 7 | **Resync ulang** (dengan catatan promote: lalu P183); pekerjaan promote bila master terkunci |
| P137 (D8) | `master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau` | baris 5 | tekan lagi sesudah master terjangkau |
| P138 (D9) | `replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan "Resync ulang"` | baris 1: `mysql.startReplica` tanpa `Source` (panel 0.2.0, atau akun tidak bisa disusun panel) | perbarui panel; **Resync ulang** |
| P187 (bukan dari rancangan; R115/F1) | `replikasi server ini ditahan sesudah promote yang dibatalkan; perintah %s tidak dijalankan. Jalan keluarnya ada di halaman replika ini di panel` | `heldRefusal` untuk perintah penjalan replikasi selain `mysql.startReplica` (`mysql.startUntil`, `mysql.setReplicationFilter`, `mysql.configureReplication` yang memulai kanal), pada server yang ditahan **tanpa** catatan promote, pin replika atau unassigned | halaman replika (D5: baris "Ditahan" dengan kalimat P134a/b/c/k: **Start replika** berbukti, **Resync ulang**) |
| P148 (D26) | `server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. Salin ulang server ini dari master: "Resync ulang" di halaman replika ini` | baris 3 | **Resync ulang** |
| P161 (D40) | `server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan "Kunci kembali" di halaman replika ini dulu (bila tombol itu menunjuk ke pekerjaan promote, selesaikan di sana), lalu "Start replika" lagi` | baris 4 | **Kunci kembali** (D17: P167 menunjuk pekerjaan promote), lalu **Start replika** |
| P162 (D41) | `promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan promote itu berakhir, lalu tekan lagi` | baris 2 | tunggu, tekan lagi |
| P183 (menggantikan P107 pada server yang ditahan; R114 butir 1 (b)) | `server ini ditahan sesudah promote yang tidak tuntas (master lama %s, sejak %s) dan mungkin memuat tulisan sendiri, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Bila tulisan itu memang hendak dibuang dan server ini dimuat ulang dari masternya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak pemuatan itu karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu` | perintah `promotingGuarded` selain **Start replika** berbukti (pemuatan, `mysql.setReplicationFilter`, `mysql.releaseRole`), pada server bukan karantina dengan catatan tahan dan catatan promote terbaca | root: `set-role quarantined` (pertanyaan P57; batalnya `set-role replica` mengembalikan keadaan ini), lalu pemuatan dari panel dengan `approve` |
| P171 (bukan dari rancangan; R114 butir 2) | `set GTID server ini atau master %s kosong atau tidak memuat GTID, jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: "Resync ulang" di halaman replika ini` | baris 6 | **Resync ulang** |

`%s` kedua P136 = selisihnya, dipotong `maxGTIDText` seperti teks sejenis; `%s` kedua P137 = `PeerState.Err` (sudah dibatasi).

- [ ] **Step 1: Ukur dulu U11** sebagai test mysqld sungguhan yang tinggal: `TestEmergencyPromoteToHeldCandidateWithRelayLog`: kandidat ditahan (replikasi berhenti, sisa relay log yang belum diterapkan, kedua bendera ON, catatan tahan dari D3), master dimatikan → `mysql.promote` darurat diterima dan tuntas, relay log diterapkan. **Berhenti dan lapor** bila agent menolak karena sebab selain penjaga yang menghentikan penerapnya (jalan keluar "master tumbang" butir 2 tidak ada).
  `go test ./internal/agent/drivers/mysql/ -run 'TestEmergencyPromoteToHeldCandidateWithRelayLog' -count=1 -timeout 9m`
- [ ] **Step 2: Periksa dulu.** (a) Daftar lengkap perintah agent yang menjalankan replikasi (`grep -n 'START REPLICA' internal/agent`): tulis di laporan, tiap baris dengan "tunduk" atau "dikecualikan (jalur 3, 4, 5)". (b) `promotingGuarded` dan `promotingRefusal` (`A/promoting_guard.go`): pastikan `mysql.startReplica` masih di dalamnya dan `Allow` memanggilnya sesudah tabel peran; bila bentuknya lain, sesuaikan tempat pengecualian, bukan aturannya. (c) **Jalan root P183 (R114 butir 1 (b)):** telusuri, pada server yang ditahan dengan catatan promote, langkah-langkah **Resync ulang** (`mysql.dropDatabases`/`mysql.dumpFrom`/`mysql.cloneFrom`/`mysql.configureReplication`) → P183; lalu sesudah `set-role quarantined` (pertanyaan yang dilihat root di kandidat adalah P57, petunjuk batalnya `set-role replica`; kedua catatan dan pin sumber **tetap**, D3; server karantina dikecualikan dari penolakan catatan promote dan dari `heldRefusal`): gerbang ketat meminta persetujuan root untuk tiap perintah pemuatan, dan `settleRebuilt` menghapus kedua catatan dan menulis pin replika. Lalu jalan batalnya: `set-role replica` sesudah `set-role quarantined` → kedua catatan masih ada, server ditahan lagi, pemuatan dijawab P183 lagi. **Berhenti dan lapor** bila jalan root itu tidak sampai ke permintaan persetujuan (P183 lalu menyebut jalan yang tidak ada). (d) Server yang ditahan **tanpa** catatan promote: langkah penutup **Resync ulang** yang menjalankan replikasi (`mysql.configureReplication`, `mysql.startReplica`) harus lolos `heldRefusal` lewat bukti; tulis di laporan langkah mana yang membawa akun master dan pastikan `mysql.configureReplication` di sana tidak memulai kanal sebelum bukti. **Berhenti dan lapor** bila ada langkah **Resync ulang** yang dijawab `heldRefusal` (P187) sebelum `mysql.startReplica` penutup: P136, P148, P171 dan P187 lalu menyebut tombol yang tidak sampai. (e) **Server unassigned yang masih membawa catatan** (hanya tercapai lewat `set-role unassigned` root, atau `mysql.releaseRole` pada server yang ditahan tanpa catatan promote; D3 membiarkan catatannya): dengan catatan promote, `set-role quarantined` dari sana diterima (pertanyaan C2) dan jalan P183 sama; tanpa catatan promote, telusuri **Buat replika** ke server itu: langkah-langkahnya harus sampai ke `mysql.startReplica` penutup yang membawa akun master (D5) tanpa dijawab P187 lebih dulu. **Berhenti dan lapor** bila **Buat replika** di sana berhenti di penolakan tanpa jalan keluar bernama: pengendali memutuskan apakah pelepasan peran tanpa catatan promote menghapus catatan tahan.
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestHeldRefusesEveryReplicationStart`: tiap perintah daftar Step 2 (a) × catatan terbaca / tidak terbaca → ditolak (P187 kata demi kata dengan nama perintahnya; `mysql.startReplica` tanpa `Source`: P138), tidak ada `START REPLICA` terkirim; `mysql.repoint`, `mysql.promote`, `mysql.stopReplica` tidak ditolak karena catatan tahan.
  - `TestStartReplicaOnHeldGoesToProofNotP107`: catatan tahan + catatan promote terbaca + `Source` → bukti; tanpa catatan tahan → P107 seperti hari ini; catatan promote tidak terbaca → P108.
  - `TestReleaseHoldMatrix`: tujuh baris tabel, teks P138, P162, P148, P161, P137, P171, P136 **kata demi kata**, urutan "yang pertama cocok"; di tiap penolakan kedua catatan tetap dan tidak ada `START REPLICA`.
  - `TestReleaseHoldSourceMustBePinned`; `TestReleaseHoldReadsRecordedAddress`.
  - `TestReleaseHoldClearsBothThenStarts`: urutan panggilan; jawaban `HoldReleased`.
  - `TestGuardStopsReplicationOnHeld`; `TestGuardLeavesHeldAloneWhilePromotePending`; `TestHeldNothingOnMasterOrQuarantined` (`heldRefusal` nil dan `guardHeld` tidak mengirim apa pun pada pin master dan karantina, catatan tahan tetap di berkas; pada karantina perintah pemuatan sampai ke gerbang ketat; R117/R2: pada karantina `mysql.startReplica` dengan `Source` sampai ke gerbang ketat (`needs_local_approval`) dan, sesudah disetujui, menjalankan `START REPLICA` tanpa memanggil `releaseHold`: tidak ada koneksi ke master yang dibuka, jawaban tanpa `HoldReleased`, berkas catatan tahan dan catatan promote sama byte demi byte).
  - `TestRepointOnHeldClearsBothWhenNoDiff`; `TestRepointOnHeldKeepsBothOnDiff`; `TestRepointFailureDoesNotRestartOldChannelOnHeld`.
  - Balik test D3: `TestHeldWithoutMarkerStartReplicaRunsToday` → `TestHeldWithoutMarkerStartReplicaRefused` (P138 tanpa akun; bukti dengan akun).
  - mysqld sungguhan, `TestHeldRealMysqld` (satu instance pasangan, subtest berurutan, di bawah 9 menit): ditahan → mysqld restart selagi agent berhenti → replikasi tidak berjalan sendiri (pengaman D0c, D3 aturan 10); replikasi yang lalu dijalankan dengan tangan (`START REPLICA` lewat klien MySQL) dihentikan lagi dalam satu putaran penjaga; bukti lolos dan replikasi berjalan; satu transaksi sendiri disisipkan (`sql_log_bin=1`, akun berhak) → P136; `mysql.repoint` pada server yang ditahan.
  - **Review Focus 1:** `TestHeldExitNamedByTextsWorks`: untuk tiap teks tabel di atas yang menyebut tombol, jalankan perintah agent yang dikirim tombol itu pada keadaan baris tersebut dan pastikan jawabannya menyebut langkah berikutnya yang bekerja: tanpa catatan promote tidak ada penolakan; dengan catatan promote jawabannya P183 kata demi kata, sesudah `set-role quarantined` perintah yang sama sampai ke gerbang ketat (`needs_local_approval`), tidak ke penolakan catatan promote, dan kedua catatan masih di berkas; sesudah `set-role replica` lagi (batal menurut P57) jawabannya P183 lagi dan **Start replika** masuk ke bukti. P187 dan P138: jalan keluar yang disebutnya (halaman replika: **Start replika** berbukti, **Resync ulang**) bekerja pada server yang ditahan tanpa catatan promote.
  `go test ./internal/agent/drivers/mysql/ -run 'TestHeld|TestStartReplicaOnHeld|TestReleaseHold|TestGuardStopsReplicationOnHeld|TestGuardLeavesHeldAlone|TestRepointOnHeld|TestRepointFailureDoesNotRestart' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. `TestHeldRealMysqld` sendiri: `-run 'TestHeldRealMysqld' -count=1 -timeout 9m`.
- [ ] **Step 4: Commit:** `feat(agent): enforce the hold; Start replika releases it only on proof`.

### Task D5: Panel: status "Ditahan sesudah promote batal" dan jalan keluarnya (butir 2, Perilaku 6 dan 7)

Rancangan butir 2, Perilaku 6 (status, D6), 7 (tabel), 8; teks P134 (D5,
a, b, c, k), P135 (D6), P140 (D11); P188 (R117/R2).

**Files:**
- Modify: `internal/panel/monitor/status.go` (kode status `:16-38`, penilaian "Berhenti"/"Berhenti (di luar panel)"), `monitor/alerts.go` (peringatan "replika berhenti"), `P/controls.go` (`StartReplica` `:41`), `P/create_replica.go` (`replicaConnect` `:1026`, `replicaVerify` `:1067`), `P/change_databases.go` (`:397`, `:425`), `P/tls.go` (`:683`, `restartReplica` `:768`), `P/promote_view.go` (alasan kandidat `:306-326`), `internal/panel/web/handlers_mysql.go` (`CanStart` `:1376`, halaman replika), `web/handlers_controls.go` (flash Start replika), templat halaman replika
- Create: `P/held.go`, `P/held_test.go`
- Test: `monitor/status_test.go`, `P/held_test.go`, `P/controls_test.go`, `web/web_mysql_test.go`

**Interfaces:**
- Consumes (D3, D4): `HealthSnapshot.HeldSince`, `MySQLStatus.HeldSince`, `proto.StartReplicaParams`, `ReplicaStatus.HoldReleased`. Consumes (ada): `HealthSnapshot.RolePin` (`internal/proto/health.go:45`), `store.RoleQuarantined`, `Runner.peerCred`, `Runner.LockRecords(masterID)`, `Runner.liveView`, `monitor.StatusDown`, `store.Replica`.
- Produces:
  ```go
  // monitor
  const StatusHeld = "Ditahan sesudah promote batal"
  // Status.HeldSince time.Time, from the live snapshot; zero when not
  // held, and zero when the report's RolePin is quarantined (R117/R2).

  // orchestrator
  type HeldExit int
  const (
      HeldExitNone       HeldExit = iota // the server has a running job: no sentence
      HeldExitStart                      // P134a
      HeldExitPromoteJob                 // P134b (JobID set)
      HeldExitMasterDown                 // P134c
      HeldExitNoChannel                  // P134k
  )
  // Not promoteHold / readPromoteHold (Task 23, P86): that is a sent
  // promote whose "Ulangi" can finish, read from job state. HeldView and
  // HeldSince are the agent's hold record (D3), read from the live report.
  type HeldView struct {
      Held  bool
      Since time.Time
      Exit  HeldExit
      JobID string // the promote job whose lock record stands for this server
      // Quarantined: the report carries HeldSince but its pin reads
      // quarantined. Held is false, Since is set, and the page shows P188
      // and no P134 sentence (R117/R2).
      Quarantined bool
  }
  // HeldView is what the replica page shows for serverID; it reads only
  // reports and records the panel already holds.
  func (r *Runner) HeldView(serverID int64) (HeldView, error)

  // StartReplica now reports whether the agent released a hold.
  func (r *Runner) StartReplica(ctx context.Context, serverID int64) (released bool, err error)

  // startReplicaParams is what every panel sender of mysql.startReplica
  // sends for serverID: Source set when the replica has a topology and
  // its account can be assembled, nil otherwise.
  func (r *Runner) startReplicaParams(serverID int64) proto.StartReplicaParams
  ```

Aturan:
- `StatusHeld` menggantikan "Berhenti" dan "Berhenti (di luar panel)" selama laporan membawa `HeldSince` **dan `RolePin`-nya bukan karantina**, dan **tetap** memicu peringatan "replika berhenti" yang ada (kunci peringatan tidak berubah).
- **Pin karantina** (R117/R2). `set-role quarantined` root tidak menghapus catatan tahan (D3), jadi laporan server itu tetap membawa `HeldSince`; tetapi di sana catatan tahan tidak ditegakkan dan **Start replika** tidak menjalankan bukti (D4). Laporan yang `RolePin`-nya `quarantined` karena itu **bukan** `StatusHeld`: `Status.HeldSince` nol, status dan peringatannya seperti hari ini, dan kandidat itu tidak dihitung "ditahan" (P135 di bawah, D6). `HeldView` untuk server itu: `Held` false, `Quarantined` true, `Since` dari laporan; halaman replika menampilkan **P188** dan tidak satu pun kalimat P134. Baris "Master lama (dikarantina)" tidak berubah.
- `HeldExit`, dari atas, yang pertama cocok: server punya pekerjaan berjalan → `None`; laporan tanpa kanal replikasi → `NoChannel`; catatan kunci promote terencana berdiri untuk master topologi itu dengan kandidat server ini (`LockRecords`) → `PromoteJob`; master `StatusDown`, agent master tidak tersambung, atau laporannya tidak segar → `MasterDown`; selain itu → `Start`.
- `StartReplica` **selalu** mengirim `StartReplicaParams{Source}` untuk replika yang punya topologi (akun replikasi topologi, alamat master seperti dijangkau replika: `peerCred`); akun tidak bisa disusun → dikirim tanpa `Source` dan agent menjawab P138 bila server ditahan. `released` → flash P140; selain itu flash hari ini.
- **Start replika** tampil pada server yang ditahan (`CanStart` hari ini sudah benar bila status "berhenti"; pastikan `StatusHeld` terhitung "berhenti" di `handlers_mysql.go`). Penolakan agent ditampilkan sebagai teks agent (`agentErrText`), utuh sampai batas baris flash yang ada; **periksa** P136 terpanjang (dua host:port + 200 byte set) tidak terpotong sebelum nama tombolnya, dan naikkan batas flash untuk tombol ini bila terpotong.
- Promote terencana: kandidat yang ditahan ditolak dengan alasan P135 (menggantikan "Berhenti dengan error"/"Dihentikan di luar panel" di `promote_view.go` untuk server itu). Mode darurat: D6.
- **Semua** pengirim `mysql.startReplica` di panel, untuk replika yang punya topologi, mengirim `StartReplicaParams{Source}` yang sama lewat satu pembantu (`startReplicaParams`): dengan begitu P138 hanya tercapai dari panel lama atau akun yang tidak bisa disusun, seperti kolom keadaannya di D4 (tanpa ini, pengirim tanpa `Source` pada server yang ditahan menampilkan "Perbarui panel" pada panel yang sudah baru). Pengirimnya, diukur di `b4b2fe2`: tombol (`P/controls.go:45`); langkah penutup **Buat replika** dan **Resync ulang**, yang berbagi langkah (`resyncReplicaSteps`, `P/resync.go:41`): `replicaConnect` (`P/create_replica.go:1026`) **dan** pengulangan di `replicaVerify` (`:1067`); pekerjaan ubah database (`P/change_databases.go:397`, `:425`); pekerjaan sertifikat TLS (`P/tls.go:683`, `restartReplica` `:768`). Pada server yang ditahan tanpa catatan promote, salinan penuh yang berhasil lalu dilepas lewat bukti agent (D4). Di pekerjaan mana pun, jawaban `HoldReleased` ditulis ke log pekerjaan dengan teks P140, dan penolakan bukti (P136, P137, …) menjadi galat langkah itu seperti galat agent lain. Pada server yang tidak ditahan agent mengabaikan `Source`.
- **Lepas replika** pada server pemegang catatan promote (R117/R1; diukur di `P/controls.go:119-133`). Dengan pilihan hentikan replikasi, `DetachReplica` mengirim `mysql.stopReplica`, `mysql.resetReplica`, lalu `mysql.releaseRole`. Agent menolak di **`mysql.resetReplica`**, yang sudah di `promotingGuarded` hari ini (pada server yang ditahan teksnya P183 dengan nama perintah itu; tanpa catatan tahan P182 sesudah D13a): pelepasan berhenti di sana, galatnya dikembalikan (`hapus pengaturan replikasi: …`) dan ditampilkan lewat flash yang ada (`shownError`, `web/handlers_controls.go:300`) dengan teks agent utuh, baris replika tetap, dan `mysql.releaseRole` tidak dikirim. Galat `mysql.releaseRole` **tetap hanya dicatat** seperti hari ini (`:131-133`): task ini **tidak mengubah** `DetachReplica`, dan panel tidak menambah penolakan sendiri. Tanpa pilihan itu tidak ada yang dikirim ke agent dan baris dihapus seperti hari ini. Jalan keluarnya kalimat P134 di halaman yang sama.
- Tidak dikerjakan: tombol "Lepas penahanan".
- **Koreksi tinjauan D5 (I1 sampai I4).** Dikerjakan di Step 4 dan 5, di atas kode D5 yang sudah ada. Agent tetap satu-satunya yang mengakhiri penahanan; panel hanya memilih kalimat dan menolak mengirim yang pasti ditolak.
  - **I1: kalimat dipilih dari keadaan baris dan dari tombol yang ditawarkan halaman itu.** `HeldView` membawa `RowState` (keadaan baris replika), dan halaman memilih kalimat sesudah `CanStart`, `CanResync`, `CanRepoint` dihitung; kalimat yang menyebut tombol hanya tampil bila tombol itu ditawarkan pada permintaan yang sama. Diukur di `2095ff2`: Start replika hanya pada `ready` dan `attention` (`controllableReplica`, `P/controls.go:89-103`); Resync ulang pada `ready`, `attention`, `failed`, `needs_rebuild` (`web/handlers_mysql.go:1391`), tidak pada baris yang peran panelnya karantina (`:1399-1402`); pada `needs_repoint` hanya "Arahkan sekarang" dan Lepas replika. Tabelnya:

    | Keadaan baris | `Exit` Start | PromoteJob | MasterDown | NoChannel | None (sibuk) |
    |---|---|---|---|---|---|
    | `ready`, `attention` | P134a | P134b | P134c | P134k | tanpa kalimat |
    | `failed`, `needs_rebuild` | **P234** | P134b | **P234** | P134k | tanpa kalimat |
    | `needs_repoint` | **P235** | P134b | **P235** | **P235** | tanpa kalimat |
    | `creating`, `resyncing`, `changing` | tanpa kalimat | P134b | tanpa kalimat | tanpa kalimat | tanpa kalimat |

    Tiga keadaan terakhir hanya ada selagi pekerjaannya belum berakhir (jalan keluarnya halaman pekerjaan itu); bila baris tertinggal di sana tanpa pekerjaan, halaman tetap menampilkan P134 tanpa kalimat jalan keluar: tidak ada kalimat yang bisa dijaminnya. Pada `needs_repoint` agent membuktikan terhadap master baru: pengarahan ulang yang bersih menghapus catatan tahan dan catatan promote sebelum `START REPLICA`; dengan transaksi sendiri pin sumber pindah dan baris menjadi `needs_rebuild` (`A/repoint.go:52-56`, `:195-248`), lalu baris kedua tabel berlaku.
  - **P188 dan tombolnya.** P188 hanya tampil bila `CanResync` benar pada permintaan itu. Laporan dengan `HeldSince` dan pin karantina pada baris yang tidak menawarkan Resync ulang (`needs_repoint`, `creating`, `resyncing`, `changing`) → **P236**. Baris yang peran **panel**-nya karantina (bekas master) tidak menampilkan P188 maupun P236: tindakannya di halaman server, seperti hari ini.
  - **I2: akun master tidak bisa disusun.** Pada server yang laporan langsungnya membawa penahanan (`HeldView.Held`), tombol **Start replika** tidak mengirim `mysql.startReplica` tanpa `Source`: panel menolak sendiri dengan **P239** (teks panel; penyebabnya ke log panel, tidak ke kalimat, karena galat `peerCred` bisa memuat teks agent). P138 dengan begitu hanya tercapai dari panel lama, atau bila laporan belum membawa penahanan saat tombol ditekan. Jalan keluarnya: penyebab sementara (agent master atau agent server ini tidak tersambung, sertifikat master belum terbaca) → tekan lagi. Penyebab tetap (kata sandi replikasi tersimpan tidak bisa dibuka, akun topologi tidak lengkap) → **tidak ada tombol yang bekerja**, untuk replika mana pun di topologi itu, ditahan atau tidak: Resync ulang berhenti di langkah salinnya sebelum menghapus apa pun (`P/create_replica.go:776`). P239 mengatakannya dan tidak menyebut Resync ulang sebagai jalan. Ini dibawa ke pemilik (butir "Tinjauan D5" di "Periksa diri"): panel tidak punya cara memasang ulang akun replikasi. Pengirim di dalam pekerjaan tidak diubah.
  - **I3: server yang ditahan tanpa baris replika.** Halaman **server** menampilkan **P237** bila laporan langsungnya membawa `HeldSince`, pinnya `replica` atau `unassigned`, dan server itu tidak punya baris replika (sesudah Lepas replika, Buat replika yang dibatalkan, atau server yang ditambahkan lagi sesudah Hapus server). `HeldView` tetap untuk baris replika; pembacaan baru `Runner.HeldWithoutRow(serverID) (since time.Time, held bool)` untuk halaman server. Pin karantina: tidak ada P237 (fakta pin di halaman itu sudah menyebut karantina, dan penahanan tidak ditegakkan di sana). Jalan keluar yang disebut P237 **diukur dulu** (Step 4).
  - **I4: Lepas replika dan Hapus server pada server yang ditahan tetap diizinkan**; panel tidak menambah penolakan (operator yang membuang server tidak boleh terkunci oleh penahanan yang tidak bisa ia akhiri). Yang diperbaiki teksnya: bila `HeldView.Held` benar saat permintaan Lepas replika dibaca, pemberitahuan sesudah berhasil adalah **P238**, untuk kedua pilihan (menggantikan "dilepas" dan "dilepas-henti" pada server itu). **Hapus server**: tidak berubah dan tidak ada teks baru; tidak ada teks di layarnya yang menjadi salah, dan server itu tidak lagi ada di panel. Bila ditambahkan lagi, P237 tampil di halaman servernya. Kalimat R117/R1 di atas "Jalan keluarnya kalimat P134 di halaman yang sama" berlaku selagi baris tetap ada (penolakan agent); sesudah baris dihapus jalan keluarnya P237.

Teks dan keadaan:

| Id | Teks | Keadaan (tabel Perilaku 7) | Jalan keluar yang disebut |
|---|---|---|---|
| P134 (D5) | status `Ditahan sesudah promote batal` / kalimat `Promote ke server ini dibatalkan pada %s. Sejak itu server ini tidak menerima data dari master. Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri. %s` | laporan membawa `HeldSince`; `%s` kedua = satu kalimat di bawah, atau kosong selagi server punya pekerjaan berjalan | menurut kalimatnya |
| P134a (D5a) | `Jalan keluarnya: "Start replika". Agent membandingkan dulu isi server ini dengan master; bila berbeda ia menolak, dan jalannya "Resync ulang".` | master terbaca, master tidak terkunci untuk server ini (dengan atau tanpa selisih) | **Start replika**; **Resync ulang** (dengan catatan promote: lalu P183) |
| P134b (D5b) | `Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote %s.` | catatan kunci promote ke server ini berdiri | pekerjaan promote: **Buka kunci promote**, atau kotak D11 |
| P134c (D5c) | `Master tidak tersambung. Bila master hidup lagi: "Start replika". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak %s tidak ikut.` | master tumbang atau tidak tersambung (tiga baris "master tumbang" tabel) | **Start replika**; Promote darurat (D6 menentukan kandidatnya; alasan P168 di daftar) |
| P134k (D5k) | `Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: "Resync ulang". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup.` | kanal replikasi tidak ada | **Resync ulang** (dengan catatan promote: lalu P183); perintah root |
| P188 (bukan dari rancangan; R117/R2) | `Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk membuang isinya dan menyalinnya ulang dari master: "Resync ulang" di halaman ini, disetujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak "Resync ulang" karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal".` | laporan membawa `HeldSince` **dan** `RolePin` karantina (root menjalankan `set-role quarantined` pada server yang ditahan); status seperti hari ini, bukan "Ditahan"; tidak ada kalimat P134 | **Resync ulang** dengan `approve` (kedua catatan tetap sampai `settleRebuilt`, D3 dan D4); batal: `set-role replica`, lalu baris "Ditahan" lagi |
| P135 (D6) | alasan di daftar kandidat promote terencana: `Ditahan sesudah promote batal: tekan "Start replika" di halaman replikanya dulu` | kandidat ditahan, mode terencana | **Start replika** |
| P140 (D11) | flash: `Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi.` | `mysql.startReplica` menjawab `HoldReleased` | tidak ada |
| P234 (bukan dari rancangan; tinjauan D5 I1) | `Jalan keluarnya: "Resync ulang", selagi master tersambung. Isi server ini disalin ulang dari master, lalu agent melepas penahanannya. Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan.` | ditahan, baris `failed` atau `needs_rebuild`, `Exit` Start atau MasterDown; Resync ulang ditawarkan | **Resync ulang** (dengan catatan promote: lalu P183); Promote darurat |
| P235 (bukan dari rancangan; tinjauan D5 I1) | `Master topologi ini sudah berganti. Jalan keluarnya: "Arahkan sekarang", selagi master baru tersambung. Agent membandingkan dulu isi server ini dengan master baru; bila berbeda, baris ini menjadi "perlu dibangun ulang" dan jalannya "Resync ulang".` | ditahan, baris `needs_repoint`, `Exit` selain PromoteJob dan None | **Arahkan sekarang**; lalu **Resync ulang** pada `needs_rebuild` (P234) |
| P236 (bukan dari rancangan; tinjauan D5 I1) | `Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal" dan halaman ini menunjukkan jalan keluarnya.` | keadaan P188, tetapi halaman tidak menawarkan Resync ulang | `set-role replica` (sama dengan P188), lalu kalimat P134 menurut tabel |
| P237 (bukan dari rancangan; tinjauan D5 I3) | halaman server: `Agent di server ini menahan replikasinya sejak promote yang dibatalkan pada %s, dan server ini tidak terdaftar sebagai replika di panel. Untuk memakainya lagi sebagai replika: "Buat replika" dari halaman master, dengan server ini sebagai tujuan; isinya disalin ulang dari master. Bila master mati dan server ini harus menggantikannya: Promote darurat tidak bisa memilih server yang tidak terdaftar sebagai replika, jadi hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master, jadi promote itu bisa menghasilkan master kedua yang ikut menerima tulisan. Untuk replika lain milik master lama panel tidak punya langkah di keadaan ini: hubungi administrator MySQL. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup.` | laporan langsung membawa `HeldSince`, pin `replica` atau `unassigned`, tidak ada baris replika | **Buat replika** (diukur di Step 4); perintah root (ukuran P134k, diperluas di Step 4) |
| P238 (bukan dari rancangan; tinjauan D5 I4) | pemberitahuan: `Replika dilepas. Agent di server ini masih menahan replikasinya sesudah promote yang dibatalkan; melepas replika tidak mengakhiri penahanan itu. Jalan keluarnya ada di halaman server ini.` | Lepas replika berhasil (kedua pilihan) pada server yang `HeldView.Held` | halaman server: P237 |
| P239 (bukan dari rancangan; tinjauan D5 I2) | flash: `Panel tidak bisa menyiapkan akun master yang dipakai agent untuk membandingkan server ini dengan master, jadi "Start replika" tidak dikirim dan server ini tetap ditahan. Pastikan agent master dan agent server ini tersambung, lalu tekan lagi. Bila tetap ditolak, "Resync ulang" juga tidak akan berjalan; penyebabnya tercatat di log layanan panel dan perlu ditangani administrator panel.` | Start replika pada server yang ditahan, akun master tidak bisa disusun | tekan lagi (penyebab sementara); penyebab tetap: tidak ada tombol, dibawa ke pemilik |

- [ ] **Step 1: Periksa dulu.** (a) Di mana "Berhenti" dan "Berhenti (di luar panel)" diputuskan di `monitor/status.go` dan peringatan mana yang dibuka dari keduanya; `StatusHeld` harus masuk ke himpunan yang sama (tulis nama fungsinya di laporan). (b) P134k menyebut `set-role master` lalu `unlock-master` pada server berpin replika: **ukur** di agent (test CLI yang ada atau satu test baru, tanpa mysqld bila seam memungkinkan) bahwa `set-role master` dari replika lalu `unlock-master` memang membuka server itu dan bahwa D3 menghapus kedua catatan di `set-role`. **Aturan berhenti:** bila urutan itu tidak bekerja, P134k menyebut jalan yang tidak ada: lapor sebelum menulis teksnya. (c) Pertanyaan 1 (b): P134a dan P134k dipakai kata demi kata; pada server yang ditahan **dengan** catatan promote **Resync ulang** dijawab agent dengan P183 (D4). Langkah **Start replika** penutup pekerjaan Resync mengirim akun master (`StartReplicaParams.Source`), sama seperti tombolnya. (d) Daftar pengirim `mysql.startReplica` di panel (`grep -rn '"mysql.startReplica"' internal/panel --include=*.go`, tanpa test): bila ada pengirim selain tujuh tempat di aturan, ia juga memakai `startReplicaParams`; tulis daftarnya di laporan. (e) P188 (R117/R2): pada baris replika yang `RolePin`-nya karantina dan tidak punya pekerjaan promote yang terkirim dan belum berakhir, **Resync ulang** ditawarkan halaman itu dan langkah pertamanya yang dijaga sampai ke permintaan persetujuan (kode `approve` tampil). **Berhenti dan lapor** bila tidak: P188 lalu menyebut jalan yang tidak ada. Dengan pekerjaan promote yang belum berakhir atau digantikan, penolakan panel yang ada yang menjawab (P110, P111; sesudah D17: P173, P185), dan D17 Step 2 (c) dengan e2e-nya menguji jalan itu sampai ujung.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestStatusHeldReplacesStopped` (kedua status); `TestStatusHeldKeepsReplicaStoppedAlert`; `TestStatusHeldNotOnQuarantinedPin` (laporan dengan `HeldSince` dan `RolePin` karantina: status dan peringatan sama dengan laporan yang sama tanpa `HeldSince`; `Status.HeldSince` nol).
  - `TestHeldViewRows`: tujuh baris tabel Perilaku 7 → `Exit` yang benar; server sibuk → `None`. `TestHeldViewQuarantinedPin`: `Held` false, `Quarantined` true, `Since` dari laporan.
  - `TestHeldSentences`: P134 dengan tiap kalimat, kata demi kata, `%s` waktu dalam format waktu halaman yang ada; P188 kata demi kata, tanpa `Start replika` di dalamnya. `TestQuarantinedHeldRowShowsP188NotP134` (halaman replika: P188 tampil, status bukan "Ditahan", tidak ada kalimat P134).
  - `TestStartReplicaSendsMasterAccount` (parameter yang diterima agent palsu); `TestStartReplicaNoCredentialSendsNone`; `TestStartReplicaReleasedFlashP140`; `TestStartReplicaRefusalShownWhole` (P136 terpanjang). `TestEveryStartReplicaSenderCarriesSource`: tiap pengirim di aturan (tombol; `replicaConnect`; pengulangan `replicaVerify`, lewat **Buat replika** dan lewat **Resync ulang**; kedua tempat ubah database; kedua tempat TLS), dengan agent palsu → parameter yang diterima membawa `Source` akun topologi; ditambah pemeriksaan sumber: tidak ada pemanggilan `"mysql.startReplica"` dengan parameter `nil` di `internal/panel` di luar test. `TestJobLogsP140WhenHoldReleased`.
  - `TestPlannedCandidateHeldReasonP135`; `TestStoppedNotHeldCandidateKeepsTodaysReason`.
  - `TestStartButtonShownOnHeld`; `TestDetachRefusedByAgentOnHeldShownWhole` (R117/R1: agent palsu menolak `mysql.resetReplica` dengan P183 → teks P183 tampil utuh di flash, baris replika tetap ada di panel, `mysql.releaseRole` **tidak** dikirim); `TestDetachWithoutStopSendsNothing` (tanpa pilihan hentikan replikasi: tidak ada perintah yang dikirim ke agent dan baris dihapus). Kedua test ini mengunci perilaku hari ini dan hijau sebelum implementasi: task ini tidak mengubah `DetachReplica`.
  - Versi campuran: `TestHeldFieldAbsentBehavesAsToday` (agent 0.2.0).
  `go test ./internal/panel/monitor/ ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestStatusHeld|TestHeldView|TestHeldSentences|TestQuarantinedHeldRow|TestStartReplica(Sends|NoCredential|Released|Refusal)|TestEveryStartReplicaSender|TestJobLogsP140|TestPlannedCandidateHeld|TestStoppedNotHeld|TestStartButtonShownOnHeld|TestDetachRefusedByAgentOnHeld|TestDetachWithoutStop|TestHeldFieldAbsent' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `feat(panel): show a held replica and its way out`.
- [ ] **Step 4: Koreksi tinjauan D5, ukur dulu** (test agent dengan mysqld; tidak ada teks yang ditulis sebelum ukurannya ada).
  (a) **Buat replika ke server yang ditahan tanpa baris replika**, tanpa catatan promote, dari master yang sama dengan pin sumbernya: sekali dengan pin `replica` (sesudah Lepas replika tanpa hentikan), sekali dengan pin `unassigned` tanpa kanal (sesudah Lepas replika dengan hentikan). Pekerjaan harus sampai ke `mysql.startReplica` penutup, jawabannya `HoldReleased`, dan kedua catatan hilang. **Aturan berhenti:** bila salah satu ditolak agent atau gerbang panel, P237 menyebut jalan yang tidak ada: lapor teks penolakannya sebelum menulis P237; kalimat "Buat replika" tidak dipakai untuk pin itu.
  (b) Yang sama **dengan** catatan promote di server itu: agent harus menjawab P183, dan jalan yang disebut P183 (`set-role quarantined`, lalu pemuatan dari panel dengan `approve`) harus sampai ujung lewat **Buat replika** pada server tanpa baris. **Aturan berhenti:** bila tidak, lapor; P237 lalu membutuhkan kalimat sendiri untuk keadaan itu.
  (c) `set-role master` lalu `unlock-master` dari pin `unassigned` yang ditahan (ukuran P134k hanya dari pin `replica`): membuka server dan menghapus kedua catatan. **Aturan berhenti:** bila tidak, kalimat perintah root P237 hanya tampil pada pin `replica`; lapor.
  (d) `mysql.repoint` pada server yang ditahan **tanpa kanal** (baris `needs_repoint`, `Exit` NoChannel): memasang kanal ke master baru dan melepas, atau menolak dengan teks yang menyebut jalan yang ada. **Aturan berhenti:** bila menolak tanpa jalan, sel `needs_repoint` × NoChannel tidak memakai P235: lapor teksnya.
  (e) Label tombol pengarahan ulang di halaman replika: P235 menyebut `"Arahkan sekarang"` (`monitor/explain.go:79`); bila halaman replika memakai label lain, lapor sebelum menulis P235.
- [ ] **Step 5:** Test gagal karena perilaku (bukan karena kompilasi), lalu implementasi:
  - `TestHeldSentenceByRowState`: tiap sel tabel I1 (empat kelompok keadaan × lima `Exit`) → id kalimat yang benar; `TestHeldSentenceNamesOnlyOfferedButtons`: untuk tiap sel, tiap nama tombol di kalimat yang tampil (`Start replika`, `Resync ulang`, `Arahkan sekarang`) ditawarkan halaman pada permintaan yang sama.
  - `TestQuarantinedHeldWithoutResyncShowsP236` (`needs_repoint`; P236 kata demi kata, tanpa `Resync ulang`); `TestPanelQuarantinedRowShowsNoHeldText`.
  - `TestStartReplicaHeldWithoutAccountRefusedByPanelP239` (agent palsu tidak menerima `mysql.startReplica`; flash P239 kata demi kata; penyebab di log, tidak di flash); `TestStartReplicaNotHeldWithoutAccountSendsAsToday`.
  - `TestServerPageShowsHeldWithoutRowP237` (pin `replica` dan `unassigned`; tidak tampil pada pin karantina, pada server yang punya baris replika, dan tanpa laporan langsung).
  - `TestDetachHeldNoticeP238` (kedua pilihan; server tidak ditahan → pemberitahuan hari ini). `TestDetachWithoutStopSendsNothing` tetap hijau.
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestHeldSentence|TestQuarantinedHeldWithoutResync|TestPanelQuarantinedRow|TestStartReplica(Held|NotHeld)WithoutAccount|TestServerPageShowsHeldWithoutRow|TestDetachHeldNotice|TestDetachWithoutStop' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Panduan dan README: D20.
- [ ] **Step 6: Commit:** `fix(panel): held texts follow the row state; hold without a replica row is shown`.

### Task D6: Panel: promote darurat ke server yang ditahan bila tidak ada replika lain yang terdaftar (butir 2, Perilaku 6)

Rancangan butir 2, Perilaku 6 (pelonggaran; jawaban pemilik A atas pertanyaan
2); U14; teks P163 (D42), P168 (D47).

**Files:**
- Modify: `P/promote_view.go` (`PromoteView` `:135`, alasan kandidat `:306-326`, `errantCount` `:444`), `P/promote_refuse.go` (`promoteRefusals` `:195`), `internal/panel/web/handlers_promote.go` dan templat dialog promote darurat
- Test: `P/promote_view_test.go`, `P/promote_test.go`, `web/web_promote_test.go`, `internal/panel/e2e_5b3b_test.go`

**Interfaces:**
- Consumes (D5): `monitor.StatusHeld`, `Status.HeldSince`. Consumes (ada): `Candidate`, `PromoteView`, `store.ReplicaNeedsRebuild` (nama status "Perlu dibangun ulang" di `internal/panel/store/topologies.go:83`), `Runner.pendingOldMaster`.
- Produces:
  ```go
  // Candidate gains:
  //   Held      bool      // its live report carries HeldSince
  //   HeldSince time.Time
  //   OwnCount  int       // transactions it holds that the master lacks (emergency: the master's own uuid not counted)
  //   Others    []string  // names of the other registered replicas that keep a held server from being promoted

  // otherRegisteredReplicas names every replica row of the topology but
  // self, whatever its agent, report or replication state, except rows in
  // state "Perlu dibangun ulang" and an old master still quarantined.
  func otherRegisteredReplicas(reps []store.Replica, srvs []store.Server, oldMasters []store.Server, self int64) []string
  ```

Aturan:
- Hanya mode **darurat**. Server yang ditahan layak **bila `otherRegisteredReplicas` kosong**. Baginya dua aturan tidak berlaku: "berhenti" dan "memuat transaksi di luar master". Semua aturan lain tetap: agent tersambung dan versinya sama, kunci start, keadaan replika siap atau perlu perhatian, laporan ada dan segar, MySQL menjawab.
- Ada replika lain yang terdaftar (juga yang agent-nya terputus atau laporannya basi) → tidak layak, alasan P168 dengan nama-namanya.
- Replika berhenti yang **tidak** ditahan tetap bukan kandidat, di mode mana pun.
- Aturan yang sama dihitung lagi **saat dikirim** (`promoteRefusals`, di bawah `startMu`): replika yang didaftarkan sesudah dialog dibuka membatalkan pengiriman dengan P168.
- Dialog promote darurat untuk kandidat yang ditahan menampilkan P163; kalimat keduanya hanya bila `OwnCount > 0`.
- Aturan "paling mutakhir" tidak disentuh.
- Tidak dikerjakan: pelonggaran apa pun untuk promote terencana; ukuran "layak" sebagai pengganti "terdaftar".

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P163 (D42) | `Server ini ditahan sejak %s dan tidak menerima data dari master sejak itu: semua tulisan ke master sesudahnya tidak ikut. Ia boleh dipromosikan karena tidak ada replika lain yang terdaftar di panel.` dan, bila ada: `Server ini memuat %d transaksi yang tidak ada di master; transaksi itu menjadi bagian master baru.` | dialog promote darurat, kandidat ditahan dan layak | melanjutkan dialog (kata sandi dan konfirmasi yang ada) atau menutupnya |
| P168 (D47) | `Ditahan sesudah promote batal, dan replika %s masih terdaftar di panel dan bisa memuat data yang lebih baru. Promosikan replika itu; bila belum bisa, alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa diperbaiki, lepaskan dulu dari panel dengan "Lepas replika" di halamannya, lalu buka halaman ini lagi.` (beberapa replika: nama-namanya disebut) | daftar kandidat promote darurat, kandidat ditahan, ada replika lain yang terdaftar | promosikan replika itu; atau **Lepas replika** pada replika lain itu (U14) |

- [ ] **Step 1: Ukur dulu U14** sebagai test panel dengan agent palsu, yang tinggal: `TestDetachOfflineReplicaWhileMasterDown`: master `StatusDown`, replika lain agent-nya terputus → **Lepas replika** tanpa menghentikan replikasi berhasil, tidak mengirim apa pun ke agent itu, dan sesudahnya server yang ditahan satu-satunya baris replika. Periksa juga tombolnya tampil di keadaan itu (`handlers_mysql.go:1381-1392`: `CanDetach` dan cabang `StatusDown`). **Berhenti dan lapor** bila tidak: P168 menyebut jalan yang tidak ada, dan pelonggaran tidak dibangun sebelum itu diputuskan.
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestDetachOfflineReplicaWhileMasterDown' -race -count=1`
- [ ] **Step 2: Periksa dulu.** (a) Penolakan Task 23 untuk **Lepas replika** (`detachable`, `refuseCandidateDetach`, `P/controls.go:157-195`) dan penolakan gelombang perbaikan (`refusePromoteUnfinished`): pastikan tidak satu pun menolak pelepasan replika **lain** di keadaan U14; bila menolak, lapor. (b) Apakah agent menerima `mysql.promote` darurat pada kandidat yang ditahan sesudah D4 (U11 sudah mengukurnya; pastikan penjaga D4 tidak menghentikan penerap selagi permintaan promote ada).
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestEmergencyHeldOnlyRowEligible`: dengan dan tanpa transaksi sendiri.
  - `TestEmergencyHeldWithOtherRegisteredNotEligible`: replika lain sehat; agent terputus; laporan basi → P168 dengan namanya; dua replika → kedua nama.
  - `TestEmergencyHeldOtherNeedsRebuildOrQuarantinedNotCounted`.
  - `TestEmergencyHeldEligibleAfterDetachOfOther`.
  - `TestEmergencyHeldKeepsOtherRules`: agent terputus, versi lain, laporan basi, MySQL tidak menjawab, kunci start → tetap tidak layak dengan alasan hari ini.
  - `TestStoppedNotHeldNeverCandidate` (kedua mode); `TestPlannedHeldNeverEligible`.
  - `TestEmergencyDialogP163`: dengan dan tanpa kalimat kedua, kata demi kata.
  - **Review Focus 4:** `TestEmergencyHeldRecheckedAtSend`: dialog dibuka selagi server itu satu-satunya baris; satu replika didaftarkan; kirim → ditolak P168, tidak ada `mysql.promote` terkirim.
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestEmergencyHeld|TestStoppedNotHeldNeverCandidate|TestPlannedHeldNeverEligible|TestEmergencyDialogP163' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Ujung ke ujung.** `TestE2EHeldThenEmergencyPromote` (`startE2EPromoteTopology`, satu replika): promote darurat dibatalkan dengan master tidak terbaca → server "Ditahan" → promote darurat baru dari halaman master berhasil, dialog memuat P163. `TestE2EResyncAndCreateReplicaLeaveNoHold`: **Resync ulang** dan **Buat replika** pada replika biasa tidak meninggalkan catatan tahan (`HeldSince` nol di laporan sesudahnya).
  `go test ./internal/panel/ -run 'TestE2EHeldThenEmergencyPromote|TestE2EResyncAndCreateReplicaLeaveNoHold' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5: Commit:** `feat(panel): emergency promote of a held replica when no other replica is registered`.

### Task D7: Tanda niat di kandidat (butir 1, Perilaku 0, 1, 2, 5, 6)

Rancangan butir 1, Perilaku 0, 1, 2, 5, 6, 7; U1 sampai U4; teks P130 (D1),
P131 (D2).

**Files:**
- Create: `A/sign.go`, `A/sign_test.go`
- Modify: `A/peer.go` (`ReadPeer` `:53`, `PeerState` `:32`), `A/promote_open.go` (`writeOpeningConn` `:104`, `sendWriteOpening` `:136`, `openSuper` `:182`, `finishWriteOpening` `:210`), `A/promote.go` (`openWrites` `:589`, `openOwnWrites` `:498`, `recheckOldSource` `:884`)
- Test: `A/sign_test.go`, `A/promote_sign_test.go` (baru), `A/peer_test.go`

**Interfaces:**
- Consumes (ada): `Host.Open`, `openExec`, `settleOpen`, `Promoting`, `Pins.WritePromoting`, `instanceBoot`, `promoteLockMargin`, `readPeer`.
- Produces:
  ```go
  const (
      signPromoteOpen   = "dbpanel_promote_open"   // held on the candidate
      signPromoteUnlock = "dbpanel_promote_unlock" // held on the master
  )

  // signConn is one MySQL session of its own holding a sign: closing it
  // ends the session (it never goes back to a pool), which is the only
  // way the sign is given up.
  type signConn struct{ /* db with one connection, the *sql.Conn, its id */ }

  // signHeldError: GET_LOCK(sign, 0) did not answer 1; Holder is
  // IS_USED_LOCK(sign) read right after (0 when it read NULL by then).
  type signHeldError struct {
      Sign   string
      Holder uint64
  }

  // takeSign opens a session on h and takes sign with GET_LOCK(sign, 0);
  // it never waits. On any error nothing is held and the session is closed.
  func takeSign(ctx context.Context, h Host, sign string) (*signConn, error)
  func (s *signConn) Conn() *sql.Conn
  func (s *signConn) ID() uint64 // CONNECTION_ID()
  func (s *signConn) Close() error

  // PeerState gains: SignHeld bool; SignHolder uint64.
  // ReadPeerSign is ReadPeer that first reads IS_USED_LOCK(sign) as a
  // statement of its own, then the flags and the GTID set, on the same
  // connection. readPeerSign is the test seam.
  func ReadPeerSign(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState

  // openingConn replaces writeOpeningConn's first half: the sign session
  // for the write-opening statements; the marker is written by
  // writeOpeningMarker(ctx, s, m) once the old master was read under it.
  func (d *Driver) openingConn(ctx context.Context, h Host) (*signConn, error)
  func (d *Driver) writeOpeningMarker(ctx context.Context, s *signConn, m Promoting) (Promoting, error)
  ```

Aturan:
- **Urutan tetap, kedua sisi (Perilaku 0):** tanda sisi lain dibaca dengan pernyataannya sendiri, **sebelum** bendera, pada sambungan yang sama. `ReadPeerSign` adalah satu-satunya fungsi yang membaca tanda sisi lain.
- **`openWrites`** (terencana dan darurat), urutan baru sesudah `applyRelayLog`: `openingConn` (`GET_LOCK('dbpanel_promote_open', 0)`; bukan 1 → `restore` dengan P130) → selagi tanda dipegang: pemeriksaan 2 menit dan pembacaan terakhir master lama (`recheckOldSource`, kini lewat `ReadPeerSign(…, signPromoteUnlock)`: `SignHeld` → `restore` dengan P131; baru bendera dan set GTID seperti sekarang). Promote darurat: probe terakhir seperti sekarang, tanpa pembacaan tanda (master tidak terjangkau). → `writeOpeningMarker` (id dan boot sambungan pemegang) → `STOP REPLICA` → pernyataan pembuka **pada `signConn.Conn()`**.
- **`openOwnWrites`**: `openingConn` lebih dulu (tidak dapat → galat P130 lewat `keep`-nya, tidak ada yang diubah); lalu pembacaan master lama dengan `ReadPeerSign` yang hari ini tidak ada di jalur itu: `SignHeld` → P131, tidak dibuka; master tidak lagi terbaca kedua bendera ON → tidak dibuka, teks `lockedVerdict` yang ada untuk keadaan itu. Tidak ada pemeriksaan 2 menit di jalur ini (R41). Baru `STOP REPLICA`, catatan, pernyataan pembuka.
- **Pernyataan pembuka hanya pada sambungan pemegang tanda**, tidak pernah diulang pada sambungan lain. Sambungan pengganti untuk pernyataan kedua sesudah hasil pertama dipastikan (`sendWriteOpening`, cabang `unknown`; `finishWriteOpening`) memanggil `openingConn` lagi (mengambil tanda dulu); tidak dapat → galat "tulis sudah terbuka, jalankan promote lagi" yang ada, dengan P130 sebagai sebabnya.
- Tanda dilepas **hanya** dengan `signConn.Close()`: sesudah `read_only` OFF (akhir `openSuper`), atau sesudah hasil pernyataan diketahui atau dipastikan `settleOpen` pada jalur batal.
- `GET_LOCK` selalu dengan 0 detik.
- Versi campuran: master 0.2.0 tidak pernah memegang tanda buka-kunci; `IS_USED_LOCK` di sana NULL dan perilakunya seperti hari ini.
- Tidak dikerjakan: margin lebih panjang; pernyataan pembuka yang memeriksa jam (pendekatan (b)); tanda untuk perintah root.

Teks dan keadaan (sebab batal di log pekerjaan, dari agent kandidat):

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P130 (D1) | `tanda "sedang membuka tulis" di MySQL server ini dipegang sambungan lain (id %s): perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini` | `GET_LOCK` bukan 1 di `openWrites`, `openOwnWrites`, sambungan pengganti, dan perintah tahan (D10) | ulangi; bila berulang, mulai ulang MySQL kandidat (mengakhiri setiap pernyataan pembuka beserta tandanya) |
| P131 (D2) | `tanda "sedang membuka kunci" di MySQL master lama %s sedang dipegang (sambungan id %d): agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini` | `ReadPeerSign` master lama menemukan tanda buka-kunci | promote batal lewat jalur yang ada (replikasi dijalankan lagi, atau ditahan D3); "Ulangi" sesudahnya |

`%s` P130 = id pemegang, atau `tidak diketahui` bila `IS_USED_LOCK` sudah NULL saat dibaca.

- [ ] **Step 1: Ukur dulu U1 sampai U4**, sebagai test mysqld sungguhan yang tinggal (`TestSignMeasurements`, subtest; satu instance, plus satu akun replikasi tanpa hak lain):
  - U1: dengan kedua bendera ON, `SELECT GET_LOCK('dbpanel_promote_open',0)` → 1 dan `SELECT IS_USED_LOCK(…)` → id sambungan; akun replikasi (hak `REPLICATION SLAVE` saja) boleh menjalankan `SELECT IS_USED_LOCK(…)` sebagai pernyataan sendiri. **Berhenti dan lapor bila tidak:** butir 1 tidak bisa dibangun seperti ini.
  - U2: pemegang menjalankan `SELECT SLEEP(30)`; (i) klien diputus di tengah pernyataan, (ii) `KILL QUERY`, (iii) `KILL` → pada tiap kasus tanda **tidak** terbaca lepas selagi pernyataan masih tercatat berjalan di `performance_schema.threads`/`processlist`. **Berhenti bila tanda bisa hilang lebih dulu:** protokolnya bukan bukti.
  - U3 (i): `signConn.Close()` → dari sambungan lain `IS_USED_LOCK` NULL **saat itu juga** dan id sambungan itu hilang dari `processlist` (ini **Review Focus 3**). Bila `Close` tidak bisa dijamin mengakhiri sesi: tanda dilepas dengan `RELEASE_LOCK` lalu ditutup, dan ditulis di laporan. U3 (ii): sesi pemegang dimatikan (`KILL`, dan `wait_timeout` 1 detik) → pernyataan berikutnya pada `signConn.Conn()` gagal dan **tidak** terkirim lewat sesi lain (hitung pernyataan di `performance_schema.events_statements_history_long` atau log umum). **Bila bisa terkirim lewat sesi lain:** ukur apakah `SET PERSIST read_only = IF(IS_USED_LOCK('dbpanel_promote_open') = CONNECTION_ID(), OFF, ON)` diterima; diterima → pakai bentuk itu untuk kedua pernyataan pembuka dan laporkan; tidak diterima → **berhenti dan lapor**.
  - U4: coba tiru `SET PERSIST read_only = OFF` yang tertahan di dalam mysqld (mysqld dihentikan dengan `SIGSTOP` lalu `SIGCONT` oleh rig test, hanya pada instance milik test; atau pernyataan di antrean sambungan di belakang `SLEEP`). Bisa → test Step 3 memakainya. Tidak bisa → laporan task menulis "belum terbukti: pernyataan yang tertahan di dalam mysqld", dan test memakai tiruan sambungan uji.
  `go test ./internal/agent/drivers/mysql/ -run 'TestSignMeasurements' -count=1 -timeout 9m`
- [ ] **Step 2: Periksa dulu.** (a) `Host.Open` memberi `*sql.DB` berkumpulan: tentukan cara `takeSign` mendapat sesi yang benar-benar berakhir saat ditutup (`sql.DB` sendiri dengan `SetMaxOpenConns(1)` yang ditutup, bukan `Conn.Close`). (b) Setiap tempat pernyataan pembuka dikirim (`openExec` di `A/promote_open.go`): daftar di laporan; tidak boleh ada yang di luar `signConn`. (c) `recheckOldSource` dan `verifyOldSource`: di mana `readPeer` dipanggil untuk master lama; hanya pembacaan **terakhir** sebelum membuka yang wajib `ReadPeerSign`, pembacaan lain boleh tetap.
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestCandidateTakesSignBeforeReadingMaster` (pelaksana palsu mencatat urutan: `GET_LOCK` → `IS_USED_LOCK` master → bendera master → catatan → `STOP REPLICA` → pembuka).
  - `TestPeerSignReadBeforeFlags`: sisi lain yang membuka dan melepas tandanya **di antara** pernyataan tanda dan pernyataan bendera tetap terlihat (tanda terbaca dipegang), dan dengan urutan terbalik test ini gagal (mutasi di seam).
  - `TestOpeningStatementsOnlyOnSignConn`: kedua pernyataan pembuka, juga sesudah `settleOpen`, pada id sambungan pemegang tanda.
  - `TestOpenSignHeldAbortsWithP130` (`openWrites`: `restore` dipanggil, replikasi dijalankan lagi; `openOwnWrites`: tidak ada yang diubah); `TestUnlockSignSeenAbortsWithP131`; keduanya kata demi kata.
  - `TestOpenOwnWritesRereadsOldMaster`: master lama tidak lagi kedua bendera ON → tidak dibuka.
  - `TestEmergencyReadsNoMasterSign`.
  - `TestSignHolderDiesBeforeStatement`: pernyataan gagal sebagai "hasil tidak diketahui" → `settleOpen` → baca-saja → batal.
  - `TestOldMasterAgentBehavesAsToday` (master palsu 0.2.0: tanda selalu NULL).
  - mysqld sungguhan, dua instance (`TestCandidateSignRealMysqld`, di bawah 9 menit): sesi samping memegang `dbpanel_promote_unlock` di master → promote terencana batal dengan P131 dan replikasi berjalan lagi; sesi samping memegang `dbpanel_promote_open` di kandidat → P130; sesi pemegang di-`KILL` sebelum pernyataan pembuka → kandidat tidak terbuka.
  `go test ./internal/agent/drivers/mysql/ -run 'TestCandidateTakesSign|TestPeerSignRead|TestOpeningStatementsOnlyOnSignConn|TestOpenSignHeld|TestUnlockSignSeen|TestOpenOwnWritesRereads|TestEmergencyReadsNoMasterSign|TestSignHolderDies|TestOldMasterAgentBehaves' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu `-run 'TestCandidateSignRealMysqld' -count=1 -timeout 9m`, dan regresi `-run 'TestPromote'` dengan `-timeout 9m` per pecahan pola (`TestPromotePlanned`, `TestPromoteEmergency`, `TestPromoteRerun|TestPromoteRollback|TestPromoteResumes`).
- [ ] **Step 4: Commit:** `feat(agent): the candidate opens writes only under its intent sign and reads the master's first`.

### Task D8: Tanda niat di master: penjaga dan `mysql.unlockPromote` (butir 1, Perilaku 3, 4)

Rancangan butir 1, Perilaku 3, 4, 5, 6; teks P132 (D3).

**Files:**
- Modify: `A/promote_lock.go` (`takeLock` `:291`, `unlockPromote` `:639`, `guardExpired` `:942` sampai pembukaannya, `readListed` `:523`, `listedVerdict` `:579` hanya untuk tanda), `A/promote_files.go` (`PromoteLock` `:114`, `lockJSON`)
- Test: `A/promote_lock_sign_test.go` (baru), `A/promote_lock_test.go`

**Interfaces:**
- Consumes (D7): `takeSign`, `signConn`, `signHeldError`, `ReadPeerSign`/`readPeerSign`, `signPromoteOpen`, `signPromoteUnlock`. Consumes (ada): `OpenWrites(ctx, exec)`, `flagExec`, `removeLockFile` (gelombang perbaikan: hapus berkas di bawah flock), `keepLock`, `lockRecheck`, `peerOwnWrites`, `candidateSetUnknown`.
- Produces:
  ```go
  // PromoteLock gains CandidateUUID (json "candidate_uuid,omitempty"): the
  // candidate's server_uuid read when the lock was set; "" in an older lock.
  CandidateUUID string

  // openUnderSign is the one way the master's lock is opened by the guard
  // and by mysql.unlockPromote: take the unlock sign, read the candidate
  // (sign first) and the listed replicas under it, send both opening
  // statements on the sign's connection, remove the lock file, then close.
  // check decides on the candidate's read (the guard's and the unlock's
  // rules differ); a non-nil error or kept=true leaves the lock.
  func (d *Driver) openUnderSign(ctx context.Context, h Host, l PromoteLock, cred proto.PeerCred,
      check func(st PeerState) error) (kept bool, err error)

  // textCandidateOpening is P132 for who ("kandidat" or "replika").
  func textCandidateOpening(who, key, readAt string, holder uint64) string
  ```

Aturan:
- **Tempat:** (a) penjaga, pada saat ia hendak membuka (dua pembacaan sudah baik dan replika dalam daftar sudah dibaca, tepat sebelum `OpenWrites` hari ini); (b) `mysql.unlockPromote`, sebelum pembacaan kandidatnya.
- **Di dalam `openUnderSign`:** `takeSign(…, signPromoteUnlock)`; bukan 1 → kunci dipertahankan putaran ini (penjaga: `keepLock` dengan alasan "tanda buka-kunci dipegang sambungan lain (id N)" dalam teks yang ada untuk kunci dipertahankan; `mysql.unlockPromote`: `ParamError` yang sama). Selagi dipegang: kandidat dibaca `readPeerSign(…, signPromoteOpen)` (oleh penjaga: **sekali lagi**, sesudah dua pembacaannya) dan harus: terjangkau; `ServerUUID` sama dengan `l.CandidateUUID` bila kunci mencatatnya (lain → dihitung "tidak terbaca"); `SignHeld` salah (benar → P132); kedua bendera ON; tanpa transaksi sendiri (aturan yang ada, termasuk P91). Lalu replika dalam daftar dengan pembacaan yang sama (yang tandanya dipegang dihitung "belum terbaca", alasan P132 dengan kata "replika"). Lalu berkas kunci dibaca ulang seperti hari ini; kedua pernyataan pembuka master dikirim **pada sambungan tanda** (`OpenWrites` dengan `flagExec` atas `signConn.Conn()`); berkas kunci dihapus (`removeLockFile`/`ClearLock` seperti hari ini); baru `Close`.
- **Perilaku 4:** setiap pembacaan kandidat oleh penjaga (juga dua pembacaan sebelum jeda) memakai `readPeerSign`; tanda buka-tulis terbaca → kunci dipertahankan, jeda diulang (`graceAt` nol), baca lagi `lockRecheck` kemudian, alasan P132.
- `takeLock` mencatat `CandidateUUID` dari pembacaan kandidat yang sudah dilakukan `lockForPromote` (`readPeer` sebelum kunci ditulis).
- Tanda master dipegang paling lama satu putaran: pembacaan 5 detik masing-masing (`peerTimeout`), pembukaan `unlockTimeout`. `selfQuarantine` dan semua cabang "dipertahankan" lain tidak berubah.
- Kegagalan: agent atau MySQL master mati selagi memegang tanda → pernyataan pembuka gagal, berkas kunci tetap, putaran berikutnya mengunci lagi (yang ada).
- Tidak dikerjakan: perubahan `listedVerdict` untuk replika tanpa uuid master; ukuran "pernyataan kunci pertama yang diterapkan terlambat" (lihat bagian atas).

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P132 (D3) | `kandidat %s (dibaca di %s) sedang membuka tulis, atau sambungan lain di MySQL-nya memegang tanda itu (id %d); kunci tidak dibuka` (untuk replika dalam daftar: kata `kandidat` diganti `replika`) | penjaga: alasan kunci dipertahankan; `mysql.unlockPromote`: penolakan | penjaga membaca lagi semenit kemudian; di panel ekor P133 (D9) atau T11 |

- [ ] **Step 1: Periksa dulu.** (a) Bentuk pembukaan penjaga sesudah gelombang perbaikan (baca ulang berkas, `OpenWrites` dan hapus di bawah flock; `removeLockFile`, hook `open-window`): `openUnderSign` membungkusnya, tidak menggandakannya. **Urutan kunci:** `promoteMu` → tanda → flock; pastikan tidak ada jalur yang mengambil flock lalu menunggu tanda. (b) `OpenWrites` menerima pelaksana atas `*sql.Conn` (`flagExec`); bila hanya `*sql.DB`, tambahkan pelaksana atas `Conn` tanpa mengubah pernyataannya. (c) Alasan `keepLock` masuk ke event panel dengan batas ukuran (SP-9): P132 terpanjang masih di bawah batas itu.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestGuardTakesUnlockSignThenReadsCandidate`: urutan `GET_LOCK` master → tanda kandidat → bendera kandidat → replika daftar → pembuka → hapus berkas → tutup.
  - `TestGuardKeepsLockWhenOpenSignHeld`: pada pembacaan pertama, kedua, dan pembacaan di bawah tanda → kunci tetap, jeda diulang, `nextRead` = +1 menit, alasan P132 kata demi kata.
  - `TestUnlockPromoteRefusesWhenOpenSignHeld` (P132); `TestListedReplicaWithSignCountsUnread` (kata "replika").
  - `TestOpenStatementsOnUnlockSignConn`; `TestUnlockSignNotAvailableKeepsLock`.
  - `TestCandidateUUIDRecordedAndChecked`: jawaban dari server ber-uuid lain → "tidak terbaca"; kunci lama tanpa uuid → tidak diperiksa.
  - `TestMasterDiesHoldingSignKeepsLock`.
  - `TestCandidateAgentBehavesAsToday` (kandidat palsu 0.2.0: tanda selalu NULL → perilaku hari ini).
  - mysqld sungguhan, dua instance (`TestMasterSignRealMysqld`): sesi samping memegang `dbpanel_promote_open` di kandidat → penjaga mempertahankan kunci lewat tenggat dan jeda, lalu membuka pada putaran sesudah tanda dilepas (waktu penjaga lewat `d.now` palsu, tanpa menunggu sungguhan).
  `go test ./internal/agent/drivers/mysql/ -run 'TestGuardTakesUnlockSign|TestGuardKeepsLockWhenOpenSignHeld|TestUnlockPromoteRefusesWhenOpenSignHeld|TestListedReplicaWithSign|TestOpenStatementsOnUnlockSignConn|TestUnlockSignNotAvailable|TestCandidateUUIDRecorded|TestMasterDiesHoldingSign|TestCandidateAgentBehavesAsToday' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu `-run 'TestMasterSignRealMysqld' -count=1 -timeout 9m`; regresi `-run 'TestGuard|TestUnlockPromote|TestLockForPromote'`.
- [ ] **Step 3: Ujung ke ujung.** `go test ./internal/panel/ -run 'TestE2EKeptPromoteLockThenUnlockLock|TestE2EUnlockOfferedOnOneZeroCandidate' -count=1 -timeout 9m` → tetap hijau (promote terencana yang ada).
- [ ] **Step 4: Commit:** `feat(agent): the master opens its promote lock only under its sign, after reading the candidate's`.

### Task D9: Panel: ekor "Buka kunci promote" selagi promote masih berjalan di kandidat (butir 1, D4)

Rancangan butir 1, teks P133 (D4). Satu-satunya perubahan panel butir 1.

**Files:**
- Modify: `P/promote_unlock.go` (`unlockRefusal` `:612`, teks `:32-140`)
- Test: `P/promote_unlock_test.go`

**Interfaces:**
- Consumes (ada): `proto.MySQLStatus.PromoteRequest`, `unlockCandidateRead`, `textUnlockRefused`, `textUnlockNoResync`, `unlockRefusalQuote`.
- Produces: `const textUnlockPromoteRunning` (P133).

Aturan: sesudah agent master menolak `mysql.unlockPromote`, panel sudah membaca `mysql.status` kandidat (`unlockRefusal`). Bila jawabannya membawa `PromoteRequest` = true, ekor T11 (`textUnlockNoResync`, yang menyebut `unlock-master`) diganti P133. Kalimat agent di depannya tetap. Di semua keadaan lain ekor hari ini (T11, T11c, T11d) tidak berubah.

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P133 (D4) | `Promote masih berjalan di kandidat %s: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi. Bila sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu tekan lagi.` | **Buka kunci promote** ditolak agent master dan `mysql.status` kandidat berkata "permintaan promote: ada" | tunggu dan tekan lagi; sesudah 15 menit mulai ulang MySQL kandidat (mengakhiri pernyataan pembuka dan tandanya), lalu tekan lagi |

- [ ] **Step 1: Periksa dulu.** (a) `unlockRefusal` masih membaca `mysql.status` kandidat sesudah penolakan dan di cabang mana ekor dipilih. (b) Tombol **Buka kunci promote** hanya untuk promote **tidak terkirim**; pastikan keadaan "permintaan promote: ada" tercapai di sana (permintaan lama yang masih di agent kandidat sesudah panel mencatat tidak terkirim; atau promote lain). Bila tidak tercapai dari kode, tulis di laporan dan tetap bangun (cabang mati yang aman), dengan test yang memaksanya lewat agent palsu.
- [ ] **Step 2:** Test gagal: `TestUnlockRefusedWhilePromoteRunsTailP133` (teks utuh: awal T11 + kalimat agent + P133, tanpa `unlock-master`); `TestUnlockRefusedTailsUnchangedOtherwise` (T11, T11c, T11d seperti hari ini; kandidat 0.2.0 tanpa field → T11).
  `go test ./internal/panel/orchestrator/ -run 'TestUnlockRefusedWhilePromoteRuns|TestUnlockRefusedTailsUnchanged' -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `fix(panel): do not name unlock-master while the candidate's promote still runs`.

### Task D10: Agent: perintah tahan, dan set GTID kandidat di `mysql.unlockPromote` (butir 5, Perilaku 2)

Rancangan butir 5, Perilaku 2 (bagian agent), 5; teks P153 (D32), P154 (D33).

**Files:**
- Create: `A/hold_command.go`, `A/hold_command_test.go`
- Modify: `A/promote_lock.go` (`registerPromote` `:107`, `unlockPromote` `:639`), `A/pins.go` (tabel peran `Allow`), `A/strict.go` (`strictCommands`), `internal/proto/mysql.go`
- Test: `A/hold_command_test.go`, `A/promote_lock_test.go`

**Interfaces:**
- Consumes (D3): `Pins.WriteHold`, `Hold`, `HoldCauseCommand`. Consumes (D7, D8): `takeSign`, `signPromoteOpen`, `signHeldError`, `openUnderSign`. Consumes (ada): `LockWrites`, `Driver.PromoteRequestPending`, `Pins.ReadPromoting`, `Pins.Source`.
- Produces:
  ```go
  // proto: mysql.holdCandidate takes no parameters.
  type HoldCandidateResult struct {
      ReadOnly      bool   `json:"read_only"`
      SuperReadOnly bool   `json:"super_read_only"`
      GTIDExecuted  string `json:"gtid_executed"`
      HeldSince     int64  `json:"held_since"` // unix seconds
  }
  // proto.UnlockPromoteParams gains:
  //   CandidateGTID string `json:"candidate_gtid,omitempty"`

  // holdCandidate is mysql.holdCandidate; it holds promoteMu itself.
  func (d *Driver) holdCandidate(ctx context.Context, h Host) (proto.HoldCandidateResult, error)
  ```

Aturan `mysql.holdCandidate` (kandidat), berurutan:
1. Pin bukan replika → P154 dengan sebab kedua. Ada permintaan promote di agent ini → P154 dengan sebab pertama. Tidak ada yang berubah.
2. `takeSign(…, signPromoteOpen)`; tidak dapat → P130 (D7), tidak ada yang berubah.
3. `STOP REPLICA`, **selalu**, juga bila kedua bendera sudah ON dan replikasi sudah berhenti (tanpa kanal: bukan galat).
4. Bila belum: kedua bendera ON tersimpan (`LockWrites` pada sambungan tanda).
5. `WriteHold{Cause: HoldCauseCommand, OldSource: catatan promote bila ada, selain itu sumber yang dipin}`.
6. Tanda dilepas (`Close`); jawab bendera dan set GTID yang dibaca **sesudah** langkah 3 dan 4, pada sambungan tanda sebelum ditutup.
- Diulang pada server yang sudah ditahan: tidak mengubah apa pun (`At` tetap, D3), jawabannya keadaan sekarang.
- Langkah 3 atau 4 gagal → galat; catatan tahan tidak ditulis; yang sudah dihentikan tidak dijalankan lagi.
- Peran: hanya replika (tabel peran); di server karantina ditolak tabel peran seperti perintah replika lain.

Aturan `mysql.unlockPromote` dengan `CandidateGTID` (master), di dalam `openUnderSign` (D8):
- Kandidat harus: terjangkau, tanda buka-tulis NULL, kedua bendera ON, dan set GTID-nya **sama persis** dengan `CandidateGTID` (`GTID_SUBTRACT(a, b)` dan `GTID_SUBTRACT(b, a)` keduanya kosong, dihitung di MySQL master) → tidak sama: P153. Bila sama: penolakan "memuat transaksi yang tidak ada di master" (`unlockOwnText`) dan P91 **tidak** dipakai; replika dalam daftar dibaca seperti sekarang; lalu dibuka.
- `CandidateGTID` yang bukan set GTID yang sah, atau kosong padahal field dikirim → `ParamError`, kunci tidak dibuka.
- Tanpa field: persis seperti hari ini (ditolak `unlockOwnText` bila kandidat memuat transaksi sendiri).
- Penjaga tidak berubah; `textOwnAdmin` tidak berubah.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P153 (D32) | `isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. Buka pekerjaan promote itu lagi dan periksa angkanya` | `mysql.unlockPromote` dengan field; set kandidat terbaca lain | buka lagi pekerjaan promote (kotak D11 dengan angka baru) |
| P154 (D33) | `server ini tidak ditahan: %s` dengan sebab `pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi` · `server ini dipin sebagai %s, bukan replika` | `mysql.holdCandidate` ditolak | tunggu dan tekan lagi; sebab kedua tidak punya tombol (D16b/D17: P143p menjelaskannya di kotak) |

- [ ] **Step 1: Periksa dulu.** (a) `LockWrites` atas `*sql.Conn` (seperti D8 (b)). (b) Tabel peran dan `strictCommands`: perintah baru harus didaftarkan di keduanya, atau agent menolaknya sebagai tidak dikenal di mode ketat; tulis kelasnya di laporan. (c) `promotingGuarded` (gelombang perbaikan): `mysql.holdCandidate` **tidak** masuk daftar itu (ia tidak membuang data dan tidak menjalankan replikasi). (d) `job.status`/`PromoteRequestPending` dibaca sebelum MySQL, seperti di `registerStatus`.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestHoldCandidateRefusals`: dua sebab P154 dan P130, kata demi kata; tidak ada pernyataan terkirim, tidak ada catatan.
  - `TestHoldCandidateStopsReplicationAlways` (kedua bendera sudah ON dan replikasi berjalan → `STOP REPLICA` tetap dikirim); `TestHoldCandidateLocksWritable` (OFF/OFF dan ON/OFF → ON/ON tersimpan); `TestHoldCandidateWritesHoldThenReleasesSign` (urutan); `TestHoldCandidateTwiceChangesNothing`; `TestHoldCandidateAnswerReadAfterStop`.
  - `TestHoldCandidateOnlyOnReplica` (master, quarantined, unassigned).
  - `TestUnlockWithCandidateGTIDMatrix`: field ada/tidak × bendera kandidat (ON/ON, ON/OFF, OFF) × tanda buka-tulis (NULL, dipegang) × set (sama, lebih, kurang, tidak sah) → dibuka hanya di (ada, ON/ON, NULL, sama); P153 kata demi kata; tanpa field tetap `unlockOwnText`.
  - `TestUnlockWithCandidateGTIDStillReadsListed`.
  - mysqld sungguhan, dua instance (`TestOpenMasterLeavingRealMysqld`): kandidat diberi satu transaksi sendiri, master dikunci → tahan + buka dengan set yang dijawab → master bisa ditulis; satu transaksi lagi disisipkan di antara → P153, master tetap terkunci; sama sesudah tenggat kunci lewat. Permintaan `mysql.promote` yang ditahan di titik uji (`crashPoint`/hook sebelum `openingConn`) dan dilepas sesudah master dibuka → kandidat **tidak** membuka (membaca master sesudah memasang tandanya dan menemukannya tidak terkunci).
  `go test ./internal/agent/drivers/mysql/ -run 'TestHoldCandidate|TestUnlockWithCandidateGTID' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu `-run 'TestOpenMasterLeavingRealMysqld' -count=1 -timeout 9m`.
- [ ] **Step 3: Commit:** `feat(agent): hold command for a candidate; unlockPromote opens beside an approved candidate set`.

### Task D11: Panel: kotak keputusan dan "Buka master" (butir 5, Perilaku 1, 2, 4, 5)

Rancangan butir 5, Perilaku 1, 2, 4, 5; U9; teks P149 (D28, a, b), P150 (D29),
P152 (D31), P155 (D34), P156 (D35), P157 (D36), P165 (D44), P166 (D45).

**Files:**
- Create: `P/promote_decide.go`, `P/promote_decide_test.go`
- Modify: `P/promote_unlock.go` (`UnlockLockOffered` `:733`, `lockStandsError` `:293`, `logUnlockRefusal` `:672`, `refusePlannedRetryWhileLockStands` `:814`), `P/promote.go` (`promoteUndo` `:1094`), `P/resync.go` (dialog), `internal/panel/web/handlers_promote.go`, `web/handlers_jobs.go`, `web/router.go`, templat halaman pekerjaan dan dialog Resync, audit (`web/audit*.go`)
- Test: `P/promote_decide_test.go`, `web/web_promote_decide_test.go` (baru), `internal/panel/e2e_5b3b_test.go`

**Interfaces:**
- Consumes (D10): `mysql.holdCandidate`, `proto.HoldCandidateResult`, `UnlockPromoteParams.CandidateGTID`. Consumes (D5): `HeldView`. Consumes (ada): `unlockChecks`, `promoteUnlockCred`, `sendUnlockPromote`, `storeLockOpened`, `unlockMarked`/`unlocking` (P11), `LockRecords`, `gtidSet`, `errantCount`, `agentOutdated`, pemeriksaan kata sandi dan token konfirmasi yang dipakai tindakan promote.
- Produces:
  ```go
  // UnsentBox is the decision box of a planned promote that failed or was
  // canceled, was not sent, whose lock record stands, and whose candidate
  // the panel just read with both flags ON holding transactions the master
  // lacks.
  type UnsentBox struct {
      Show            bool
      JobID           string
      Master          string
      Candidate       string
      OwnCount        int    // candidate's transactions the master lacks
      CandidateHasAll bool   // the master holds nothing the candidate lacks: P149a, else P149b
      OldAgent        string // set: P157 replaces the box (that server's agent is too old)
      CandidateGTID   string // the set the numbers were computed from
  }
  // UnsentDecision reads the candidate and the master live (10 s each).
  // Show is false whenever a read fails or the state is another one.
  func (r *Runner) UnsentDecision(ctx context.Context, jobID string) (UnsentBox, error)

  // OpenMasterLeaving is "Buka master": hold command to the candidate,
  // then mysql.unlockPromote with the candidate's set from its answer.
  func (r *Runner) OpenMasterLeaving(ctx context.Context, jobID, actor string) error

  // unsentBoxState reports, from records only (no agent call), whether
  // jobID is in the box state last time it was read; T12c/T15b use it.
  func (r *Runner) unsentBoxState(jobID string) bool
  ```

Aturan:
- **Kotak** menggantikan T12b dan tombol **Buka kunci promote** di halaman pekerjaan selagi keadaan `UnsentBox.Show`. Pembacaan langsung gagal → halaman seperti sekarang. Isinya P149 + P149a atau P149b.
- **"Buka master"** (kata sandi setiap kali, satu centang P150, diaudit dengan nama operator): (1) pemeriksaan `unlockChecks` yang ada (tidak terkirim, tidak digantikan, master tidak sibuk, P11 selagi berjalan); (2) `mysql.holdCandidate` ke kandidat. Ditolak (P154, P130) → teks agent, tidak ada yang berubah. Tidak dijawab → master **tidak** dibuka, kotak tetap; (3) `mysql.unlockPromote` dengan `CandidateGTID` = set dari jawaban langkah 2 (bukan dari pembacaan kotak). Agent master menolak → kandidat tetap ditahan, kotak tetap, jawaban = `textUnlockRefused` + kalimat agent + P165. Membuka → `storeLockOpened` dengan baris log P152.
- Sesudah dibuka: kandidat mengikuti butir 2 (halaman replikanya, D5); **Resync ulang** tidak lagi ditolak T15b karena catatan kunci sudah terbuka. Dialog **Resync ulang** pada server yang ditahan mendapat P155 (angka dari laporan terakhir; set tidak terbaca → bentuk kedua).
- **T17 → P156:** `promoteUndo`/`logUnlockRefusal` menulis P156, bukan P98, bila penolakan agent master adalah penolakan "kandidat memuat transaksi yang tidak ada di master" (dikenali dari keadaan yang dibaca panel sendiri: kandidat kedua bendera ON dengan selisih; bukan dari kalimat agent).
- **T12c dan T15b** (baris **tidak terkirim** saja; varian P112 sampai P115 tidak disentuh): di keadaan kotak, akhir `Tekan "Buka kunci promote" …` diganti P166.
- **Versi campuran:** agent master atau kandidat tidak mengenal `mysql.holdCandidate`/field (0.2.0, atau "perlu dimutakhirkan") → kotak diganti P157 dengan nama agent itu.
- Tidak dikerjakan: pembaruan kunci untuk kandidat yang sama (`f236a43`); perubahan `textOwnAdmin`; "Teruskan promote" (D12: sampai D12, kalimat P149a tetap ditampilkan dan tombolnya belum ada; D12 langsung menyusul dan keduanya tidak dirilis terpisah).

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P149 (D28) | `Master %s tetap terkunci: kandidat %s memuat %d transaksi yang tidak ada di master. Panel tidak memilih sendiri dan tidak mengubah apa pun. %s` | kotak | menurut kalimat bukti |
| P149a (D28a) | `%s sudah memuat semua isi master: "Teruskan promote" tidak meninggalkan data; "Buka master" meninggalkan transaksi itu di %s.` | `CandidateHasAll` | "Teruskan promote" (D12); "Buka master" |
| P149b (D28b) | `%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. "Buka master" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih.` | tidak `CandidateHasAll` | "Buka master"; administrator MySQL |
| P150 (D29) | tombol `Buka master %s; tinggalkan transaksi %s` / dialog `Buka master %s lagi? Aplikasi bisa menulis ke sana lagi. %d transaksi yang hanya ada di %s tidak ikut ke master: tetap tersimpan di %s sampai server itu di-Resync. Sesudah master dibuka, promote ke %s tidak bisa lagi dituntaskan, dan replikasinya ditahan.` / centang `Saya mengerti %d transaksi itu tidak ada di master.` | kotak | konfirmasi atau batal |
| P152 (D31) | log `Kunci master %s dibuka atas pilihan %s. %d transaksi yang hanya ada di %s tidak ikut ke master dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya.` | "Buka master" berhasil | halaman replika kandidat (D5) |
| P155 (D34) | dialog Resync: `Server ini memuat %d transaksi yang tidak ada di master; Resync menghapusnya.` (set tidak terbaca: `Server ini mungkin memuat transaksi yang tidak ada di master; Resync menghapusnya.`) | **Resync ulang** pada server yang ditahan | konfirmasi atau batal |
| P156 (D35) | log `Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini.` | promote gagal atau dibatalkan, tidak terkirim, pembukaan kunci ditolak karena selisih kandidat | kotak di halaman pekerjaan |
| P157 (D36) | `Kandidat %s memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri.` | keadaan kotak dengan agent lama di salah satu server | perbarui agent; atau perintah root dengan syaratnya |
| P165 (D44) | ekor `Master %s tetap terkunci dan %s tetap ditahan. Pilihan di halaman ini masih berlaku.` | "Buka master" ditolak agent master (P153, P132, replika daftar) | kotak yang sama |
| P166 (D45) | akhir T12c dan T15b: `Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu.` | promote terencana baru atau pemuatan ditolak catatan kunci **tidak terkirim** di keadaan kotak | kotak pekerjaan itu |

- [ ] **Step 1: Ukur dulu U9** sebagai test regresi panel (agent palsu) yang tinggal dan dibalik di Step 3: `TestOwnWritesCandidateDeadEndToday`: promote terencana tidak terkirim, kandidat kedua bendera ON memuat transaksi sendiri → **Buka kunci promote** ditolak (kalimat agent `unlockOwnText`), "Ulangi" tidak tersedia (T12b), **Resync ulang** kandidat ditolak (T15b). **Berhenti dan lapor** bila salah satu tidak terjadi.
  `go test ./internal/panel/orchestrator/ -run 'TestOwnWritesCandidateDeadEndToday' -race -count=1`
- [ ] **Step 2: Periksa dulu.** (a) `UnlockLockOffered` dan tempat T12b dirender: kotak memakai syarat yang sama ditambah pembacaan langsung. (b) Dari mana kedua set GTID dibaca (`mysql.status` kandidat dan master, `GTIDExecuted`); `errantCount` mode terencana. (c) Varian gelombang perbaikan (`lockStandsError`, `LockStandsError{Sent, Superseded}`): P166 hanya di cabang `!Sent`. (d) Batas kalimat agent di jawaban tombol (`maxUnlockRefusal` 1200): P153 dan `unlockOwnText` utuh. (e) Pertanyaan 1 (b): kandidat promote **tidak terkirim** tidak memegang catatan promote, jadi sesudah "Buka master" **Resync ulang**-nya berjalan dari panel tanpa langkah root; pastikan itu dengan test Step 4.
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestUnsentBoxOnlyInItsState`: tiap syarat dilepas satu per satu (terkirim; catatan kunci terbuka; kandidat ON/OFF; tanpa selisih; pembacaan gagal) → `Show` salah dan halaman seperti hari ini.
  - `TestUnsentBoxEvidenceSentences` (P149 + P149a / P149b kata demi kata).
  - `TestOpenMasterNeedsPasswordTokenAndTick`; `TestOpenMasterAudited`.
  - `TestOpenMasterSendsHoldThenUnlockWithAnsweredSet` (set dari jawaban tahan, bukan dari kotak).
  - `TestOpenMasterHoldRefusedChangesNothing`; `TestOpenMasterHoldUnansweredDoesNotUnlock` (jawaban hilang → `mysql.unlockPromote` tidak terkirim, kotak tetap).
  - `TestOpenMasterUnlockRefusedTailP165`; `TestOpenMasterOpenedLogsP152AndRecordsLockOpened`.
  - `TestResyncAllowedAfterOpenMaster`; `TestResyncDialogP155` (dua bentuk).
  - `TestUndoLogsP156InBoxState`; `TestUndoLogsT17Otherwise`.
  - `TestLockStandsTailsP166InBoxState` (T12c dan T15b tidak terkirim); `TestLockStandsSentVariantsUntouched` (P112 sampai P115).
  - `TestUnsentBoxOldAgentP157`: agent master lama; agent kandidat lama; keduanya baru.
  - Balik `TestOwnWritesCandidateDeadEndToday` → `TestOwnWritesCandidateShowsBox`.
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestUnsentBox|TestOpenMaster|TestResyncAllowedAfterOpenMaster|TestResyncDialogP155|TestUndoLogs|TestLockStands(Tails|SentVariants)|TestOwnWritesCandidateShowsBox' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Ujung ke ujung.** `TestE2EOpenMasterLeavingCandidateWrites`: promote terencana dihentikan di "Replika mengejar" dengan satu transaksi sendiri di kandidat → kotak → "Buka master" → master bisa ditulis, kandidat "Ditahan", lalu **Resync ulang** dari panel berjalan sampai selesai dan catatan tahan hilang.
  `go test ./internal/panel/ -run 'TestE2EOpenMasterLeavingCandidateWrites' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5: Commit:** `feat(panel): decision box for a master locked beside a candidate with its own transactions`.

### Task D12: Panel: "Teruskan promote" pada promote yang tidak terkirim (butir 5, Perilaku 3)

Rancangan butir 5, Perilaku 3 (jawaban pemilik A atas pertanyaan 3); U10;
teks P151 (D30); P172 (R114 butir 3).

**Files:**
- Modify: `P/promote_decide.go`, `P/promote.go` (langkah yang mengirim `mysql.promote` `:690-770`, `promoteFailed` `:1019`), `P/promote_sent.go` (`failSentOver` `:492`), `P/runner.go` (`Retry`), `internal/panel/web/handlers_promote.go`, templat kotak
- Test: `P/promote_decide_test.go`, `P/promote_test.go`, `internal/panel/e2e_5b3b_test.go`

**Interfaces:**
- Consumes (D11): `UnsentBox`, `UnsentDecision`. Consumes (ada): `markPromoteSending`, `runAgentJob`, `promoteSentVerdict`, `failSentOver`, `unlockSuperseded`, `liveView`, `Snap.RolePin`.
- Produces:
  ```go
  // ContinueUnsent is "Teruskan promote" of the box: it sends the job's
  // mysql.promote with the lock standing, without the steps "Kunci master"
  // and "Replika mengejar".
  func (r *Runner) ContinueUnsent(ctx context.Context, jobID, actor string) error

  // jobState gains: ContinueStanding bool `json:"continue_standing,omitempty"`
  // (this attempt was started by ContinueUnsent: skip lock and catch-up,
  // and skip the two candidate rules named below).

  // unsentBoxHolds reports whether the box of an unsent planned promote
  // (D11) applies to the job once it is recorded "not sent": failSentOver
  // then answers P172, whatever the candidate reports.
  func (r *Runner) unsentBoxHolds(jobID string) (bool, error)
  ```

Aturan:
- Ditawarkan hanya selagi `UnsentBox.CandidateHasAll` (P149a). Kata sandi setiap kali; diaudit.
- **Penjagaan panel sebelum mengirim (R114 butir 4), dibaca dalam permintaan yang sama:** master terbaca langsung berpin master (`RolePin`), kedua bendera ON; catatan kunci pekerjaan ini berdiri; tidak ada promosi yang lebih baru di topologi itu (`unlockSuperseded`); kandidat masih seperti di kotak. Salah satu tidak → tidak ada yang dikirim, halaman tampil lagi menurut keadaan.
- Mengirim `mysql.promote` pekerjaan itu dengan kunci yang berdiri. Untuk tindakan ini saja panel melewati **dua** aturannya: "memuat transaksi di luar master" dan "ditahan atau berhenti"; dan dua hal yang diukur U10: T12b dan umur konfirmasi 24 jam. Tidak ada aturan lain yang dilewati.
- Agent kandidat yang membuktikan (jalur `lockedVerdict` → `openOwnWrites` dengan tanda D7). Sisa waktu kunci tidak berperan.
- Berhasil → langkah promote yang ada (karantina dan seterusnya).
- Ditolak agent, atau tidak dijawab → pekerjaan berstatus terkirim ("selesai sebagian"); dicatat "tidak terkirim" lagi **hanya lewat bukti yang ada** (`promoteSentVerdict`: kandidat kedua bendera ON dan tidak ada permintaan promote di agent-nya), tidak dari penolakan itu sendiri. Bukti ada → kotak tampil lagi; kandidat terbaca bisa ditulis → aturan promote terkirim butir 3 (D16a, D16b; test-nya di D16b).
- **P172:** `failSentOver` pada pekerjaan yang keadaan kotaknya berlaku sesudah dicatat "tidak terkirim" (`unsentBoxHolds`) menjawab P172, bukan T13b, **apa pun yang dilaporkan agent kandidat** (juga bila kandidat sudah ditahan oleh "Buka master" yang lalu ditolak P153; R115/F2), dan `promoteUndo`-nya menulis P156 (D11). D15 memakai `unsentBoxHolds` untuk urutan yang sama.
- Versi campuran: seperti D11 (P157; tombol tidak ada).

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P151 (D30) | tombol `Teruskan promote ke %s` / dialog `Teruskan promote ke %s? %s menjadi master beserta %d transaksinya sendiri; %s menjadi master lama. Tidak ada data yang ditinggalkan.` | kotak dengan P149a | konfirmasi atau batal |
| P172 (bukan dari rancangan; R114 butir 3) | `Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini.` | "Ulangi" atau jalur gagal sesudah "Teruskan promote" ditolak, bukti "tidak mengubah apa pun" ada, keadaan kotak berlaku | kotak di halaman pekerjaan |

- [ ] **Step 1: Ukur dulu U10**, dua bagian. (a) Panel: telusuri jalur dari tombol sampai `runAgentJob(…, "mysql.promote", …)` dan daftar **setiap** pemeriksaan panel yang dilewati pengiriman itu (yang diketahui: transaksi di luar master; ditahan atau berhenti; T12b; umur konfirmasi 24 jam; penolakan gelombang perbaikan `refuseCandidateLoad` tidak menyangkut promote). **Bila ada pemeriksaan lain yang menolak: laporkan sebelum dilewati.** (b) Agent, test mysqld sungguhan yang tinggal: `TestPromoteContinuesOnHeldCandidatePastDeadline`: kandidat ditahan (D10), memuat satu transaksi sendiri dan semua isi master, master terkunci, tenggat kunci sudah lewat → `mysql.promote` terencana membuka kandidat. **Bila agent menolak:** "Teruskan promote" tidak dibangun, P149a diganti P149b untuk semua kandidat (bentuk jawaban B rancangan: kalimat `Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih.`), dan dilaporkan.
  `go test ./internal/agent/drivers/mysql/ -run 'TestPromoteContinuesOnHeldCandidatePastDeadline' -count=1 -timeout 9m`
- [ ] **Step 2: Periksa dulu.** (a) Penjaga catatan tahan D4 tidak menghentikan penerap selagi permintaan promote ada. (b) Catatan tahan pada kandidat: `finishPromote` menghapus keduanya (D3). (c) T13b (`textSentOverPlanned`, `P/promote_sent.go:264`) dan di mana `failSentOver` memilih teksnya; P172 dipakai seperti tertulis (R114 butir 3).
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestContinueUnsentOfferedOnlyWithP149a`; `TestContinueUnsentNeedsPasswordAndToken`; `TestContinueUnsentAudited`.
  - `TestContinueUnsentSendsNoLockNoCatchUp` (agent palsu master tidak menerima `mysql.lockForPromote`; tidak ada langkah "Replika mengejar").
  - `TestContinueUnsentSkipsOnlyNamedRules`: tiap aturan kandidat lain (agent terputus, versi lain, laporan basi, kunci start) tetap menolak.
  - `TestContinueUnsentPanelGuard`: master berpin karantina; master tidak kedua bendera ON; catatan kunci sudah terbuka; promosi lebih baru ada → tidak ada yang dikirim.
  - `TestContinueUnsentRefusalDoesNotRecordNotSent`: agent menolak → pekerjaan terkirim, "selesai sebagian"; baru sesudah `promoteSentVerdict` = over dicatat tidak terkirim.
  - `TestContinueRefusedThenOverShowsBoxNotT13b`: sesudah bukti, jawaban = P172 kata demi kata (tanpa `"Buka kunci promote"`), log P156, kotak tampil lagi. Sub-kasus (R115/F2): kandidat sudah ditahan ("Buka master" mengirim perintah tahan, lalu agent master menolak dengan P153) dan melaporkan `HeldSince` → jawabannya tetap P172, bukan teks "kandidat ditahan atau menyimpan catatan promote" (P186, D15).
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestContinueUnsent|TestContinueRefusedThenOver' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Ujung ke ujung.** `TestE2EContinuePromoteWithCandidateWrites`: keadaan D11 Step 4 → "Teruskan promote" → kandidat menjadi master dan transaksinya ada di sana; master lama dikarantina. Dan: sesudah "Buka master" yang ditolak P153 (transaksi disisipkan di antara), "Teruskan promote" pada kandidat yang sudah ditahan menuntaskan promote.
  `go test ./internal/panel/ -run 'TestE2EContinuePromoteWithCandidateWrites' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5: Commit:** `feat(panel): continue a planned promote whose candidate already holds everything`.

### Task D13a: Agent: tanda "terbuka" dan bukti kelanjutan; P107 dan P108 ditulis ulang (butir 3, Perilaku 1)

Rancangan butir 3, Perilaku 1 (tanda "terbuka" dan kelanjutan pada catatan
yang membuktikan); teks P182, P184 (sambungan butir 3; R115/B3). Aturan 1a
dan P158 di D13b: di task ini catatan yang **tidak** membuktikan tetap
ditolak seperti sesudah D0a-1, dan tidak ada penolakan yang menghapus catatan.

**Files:**
- Modify: `A/promote.go` (`checkResume` `:536`, `finishPromote` `:1048`), `A/promote_open.go` (`openSuper` `:182`, `finishWriteOpening` `:210`, `settleOpen` `:245`), `A/promote_files.go` (`Promoting`, `promotingJSON`), `A/hold.go` (badan tulis `WriteHold`/`WriteFoundHold`), `A/promoting_guard.go`
- Test: `A/promote_resume_test.go` (baru), `A/promoting_guard_test.go`, `A/hold_test.go`

**Interfaces:**
- Consumes (D3): `Pins.WriteHold`, `Pins.WriteFoundHold`, `recMu`, `Pins.ReadHold`, aturan "ditemukan agent" (`HoldCauseFound`) dengan urutan baca dan tulisnya. Consumes (D4): cabang P183 di `promotingRefusal` (catatan tahan ada). Consumes (ada): `Pins.ReadPromoting`, `Pins.WritePromoting`, `finishPromote`, `markerMaxAge`, `d.now`. Consumes (D0c, dipertahankan saat `checkResume` ditulis ulang di sini dan di D13b): nilai kembali tambahan `checkResume` (replikasi ditemukan berjalan dan dihentikan, dengan keadaan IO dan SQL-nya), pemanggilan `ensureReplicaStartOff` oleh pemanggilnya, dan P191 (D0c aturan 3).
- Produces:
  ```go
  // Promoting gains Opened (json "opened,omitempty"): this agent itself
  // saw read_only OFF as the outcome of its own opening statement.
  Opened bool

  // MarkPromotingOpened rewrites the marker on file with Opened set
  // (synced), under recMu (D3); an error when there is none or it cannot
  // be written.
  func (p *Pins) MarkPromotingOpened() error

  // resumeProof is checkResume's first half: whether the marker proves
  // that the promotion from key opened this server.
  //   proved: marker from key with Opened, or without it and younger
  //   than markerMaxAge.
  type resumeProof struct {
      Marker   Promoting
      HasMark  bool   // a marker from key is on file (any age)
      Proved   bool
      Cause    string // why not, for D13b's P158; "" when Proved
  }
  func (d *Driver) resumeProof(key string) (resumeProof, error)
  ```

Aturan:
- **Tanda:** `MarkPromotingOpened` dipanggil begitu agent ini melihat `read_only` OFF sebagai hasil pernyataannya sendiri: dijawab OK; dijawab galat tetapi terbaca terbuka; dipastikan `settleOpen` dalam pekerjaan yang sama. Badan tulis catatan tahan (D3: `WriteHold` dan `WriteFoundHold`) menghapus tanda itu dari catatan promote yang ada, di bawah `recMu` yang sama dengan `MarkPromotingOpened`. Aturan 4 D3 tidak pernah menghapus tanda milik promote yang sedang berjalan (R117/R3): `WriteFoundHold` membandingkan catatan di berkas **termasuk tanda** dengan yang dibaca penjaga, dan penjaga hanya menulis bila tidak ada permintaan promote sejak pembacaan itu.
- **`checkResume`:** catatan terbukti (`resumeProof.Proved`) → **tulis tanda lebih dulu** (bila belum), baru langkah penutup; tanda gagal ditulis → langkah penutup tidak dimasuki, pekerjaan gagal, tidak ada yang diubah. Catatan bertanda dilanjutkan pada umur berapa pun. **Tidak ada penolakan yang menghapus catatan.**
- **Catatan yang tidak membuktikan** (tanpa tanda dan lebih dari satu jam; tidak ada catatan dari master lama itu): ditolak dengan teks yang ada sesudah D0a-1 (catatan kedaluwarsa: P178; tanpa catatan: teks hari ini), catatan tetap. `resumeProof.Cause` sudah diisi (`tidak ada catatan promote` · `catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam`); D13b memakainya dan mengganti kedua penolakan itu.
- **P182 dan P184** (`A/promoting_guard.go`): lihat tabel. `textPromotingExits` dihapus. P183 (catatan tahan ada) dibangun D4; di sini cabang "tanpa catatan tahan". Penolakan `checkResume` atas catatan tidak terbaca memakai ekor P184 yang sama.
- Versi campuran: tidak ada field protokol atau perintah baru di task ini; catatan promote dari agent lama terbaca tanpa `opened` (dihitung "tanpa tanda").
- Tidak dikerjakan: aturan 1a dan P158 (D13b); perintah root `cancel-promote`; batas umur untuk catatan bertanda.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P182 (menggantikan P107 tanpa catatan tahan) | `server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada di halaman pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau digantikan, di halaman replika ini. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan` | perintah `promotingGuarded` (termasuk `mysql.setReplicationFilter` dan `mysql.releaseRole`) pada server berpin replika atau unassigned, catatan promote terbaca, **tanpa** catatan tahan. Sesudah D3 itu berarti: kandidat bisa ditulis atau setengah terkunci (promote belum tuntas, atau digantikan); promote sedang berjalan di agent ini; atau paling lama satu putaran penjaga sesudah kedua bendera ON (lalu ditahan: P183) | promote belum tuntas: halaman pekerjaan promote ("Ulangi", kotak, P120). Promote digantikan dan server masih bisa ditulis: halaman replika, **Kunci kembali** (lalu "Ditahan"; pemuatan: P185 di panel, P183 di agent) |
| P184 (menggantikan P108) | `catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis sebagai master baru dari promote yang belum selesai, jadi %s ditolak supaya tulisan itu tidak hilang. Selama berkas %s tidak terbaca, promote itu tidak bisa dituntaskan dan pemuatan tidak dijalankan. Periksa berkas itu di server ini (pemilik, izin, isinya); jangan menghapusnya. Bila tidak bisa dipulihkan, hubungi pengembang dbpanel` | catatan promote tidak terbaca: perintah `promotingGuarded` (`%s` kedua = `perintah <nama>`), dan `checkResume` (`%s` kedua = `promote`) | root memulihkan berkas; pengembang |

- [ ] **Step 1: Periksa dulu.** (a) Ketiga tempat agent melihat `read_only` OFF sebagai hasil pernyataannya (`openSuper`, `finishWriteOpening`, `settleOpen`): tulis di laporan baris tempat tanda dipasang. (b) `finishPromote` menghapus kanal (`RESET REPLICA ALL`) sebelum atau sesudah catatan: kelanjutan sesudah kanal dihapus harus selalu menemukan catatan bertanda. (c) D0a-1 sudah mencabut `ClearPromoting` di cabang kedaluwarsa `checkResume`; bila belum, cabut di sini. (d) Pemanggil `textPromotingHeld`/`textPromotingUnread` sesudah D4 (cabang catatan tahan → P183): P182 hanya untuk cabang tanpa catatan tahan. (e) Di unassigned, P107 hari ini disusul penolakan `set-source`; P182 tidak lagi menyebut jalan itu. (f) **Anak kalimat "di halaman replika ini":** pada kandidat promote yang **digantikan** dan masih bisa ditulis, halaman replikanya menawarkan **Kunci kembali** hari ini (`P/controls.go:56`, `controllableReplica`) dan `mysql.setReadOnly` on di sana menulis catatan tahan (D3 aturan 2). **Berhenti dan lapor** bila tombol itu tidak tampil atau ditolak di keadaan itu: P182 lalu menyebut halaman tanpa langkah.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestMarkOpenedOnEachOwnOpening` (tiga tempat); `TestWriteHoldClearsOpenedMark`. `TestFoundHoldNotAcrossPromote` (D3) mendapat satu kasus: di tahap `"before-hold"` promote yang berjalan menandai "terbuka" → tidak ada catatan tahan dan tanda tetap; `TestFoundHoldWriteOnlyOverSameMarker` mendapat kasus "catatan yang sama kecuali tanda" → `written` false.
  - `TestResumeProofMatrix`: catatan (tidak ada; dari master lain; bertanda; tanpa tanda muda; tanpa tanda lebih dari satu jam; tidak terbaca) → `HasMark`, `Proved`, `Cause`.
  - `TestResumeMarkedAtAnyAge` (dua jam, tiga hari; jam mundur).
  - `TestResumeProvedWritesMarkBeforeClosing`; `TestResumeMarkWriteFailsEntersNothing`.
  - `TestResumeUnprovedRefusedAsBeforeAndKept`: P178 dan teks "tanpa catatan" hari ini, kata demi kata; berkas catatan sama byte demi byte.
  - `TestPromotingRefusalTexts`: P182 (replika dan unassigned; tiap perintah `promotingGuarded`), P184, **kata demi kata**; tidak ada `set-role quarantined` sebagai jalan keluar di keduanya; dengan catatan tahan → P183 (D4), bukan P182; server karantina tetap dikecualikan.
  - `TestCheckResumeUnreadableMarkerP184`.
  - **Sambungan (R115/B2):** `TestQuarantineThenReplicaKeepsGuard`: kandidat pemegang catatan promote dan catatan tahan, kedua bendera ON; `set-role quarantined` lalu `set-role replica` (petunjuk batal P57) → kedua berkas sama byte demi byte; `mysql.startReplica` dengan akun master masuk ke bukti (bukan P182); `mysql.dropDatabases`, `mysql.cloneFrom`, `mysql.setReplicationFilter` dan `mysql.releaseRole` dijawab P183 kata demi kata; `mysql.promote` pada server baca-saja itu lewat jalur terverifikasi, tidak lewat `checkResume`. Varian tanpa catatan tahan sebelum `set-role quarantined`: sesudah `set-role replica`, satu putaran penjaga menulis catatan tahan (`HoldCauseFound`) dan menghapus tanda "terbuka"; sesudahnya sama.
  `go test ./internal/agent/drivers/mysql/ -run 'TestMarkOpened|TestWriteHoldClearsOpenedMark|TestFoundHoldNotAcrossPromote|TestFoundHoldWriteOnlyOverSameMarker|TestResumeProof|TestResume(Marked|Proved|MarkWrite|UnprovedRefused)|TestPromotingRefusalTexts|TestCheckResumeUnreadableMarker|TestQuarantineThenReplicaKeepsGuard' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu regresi mysqld sungguhan `-run 'TestPromoteResumes|TestPromoteRerun' -count=1 -timeout 9m`.
- [ ] **Step 3: Commit:** `feat(agent): mark a promote that opened this server; a marked promote resumes at any age`.

### Task D13b: Agent: aturan 1a dan P158 (butir 3, Perilaku 1a)

Rancangan butir 3, Perilaku 1a; U13; teks P158 (D37). D0a-1 menolak catatan
kedaluwarsa dengan teks sementara P178 dan D13a membiarkannya; task ini
mengganti P178 dan penolakan "tanpa catatan promote" dengan aturan 1a dan
P158.

**Files:**
- Modify: `A/promote.go` (`checkResume` `:536`, `lockedVerdict` `:424`, `openOwnWrites` `:498`, `verifyOldSource` `:759`, `applyRelayLog` `:908`, penutup `giveUp` `:961`, `finishPromote` `:1048`)
- Test: `A/promote_resume_test.go`, `A/promote_test.go`

**Interfaces:**
- Consumes (D13a): `resumeProof` (tipe dan fungsi; `Proved`, `HasMark`, `Cause`), `MarkPromotingOpened`. Consumes (D7): `ReadPeerSign`/`readPeerSign`, `signPromoteUnlock`, `openingConn`. Consumes (ada): `verifyOldSource`, `applyRelayLog`, `probePeer`, `emergencyProbes`, `probeSpacing`, `currentStatus`, `oldMasterAlive`, `textNoChannel`, `finishPromote`, `markerMaxAge`.
- Produces (tiga yang pertama **belum ada di kode**: Step 1 mengekstraknya, tanpa perubahan perilaku):
  ```go
  // probeOldSource is the emergency check's probes of the old master
  // (emergencyProbes times, probeSpacing apart, each logged), extracted
  // from verifyOldSource: answered reports whether one was answered.
  func probeOldSource(j *jobs.Job, old proto.PeerCred) (answered bool, err error)

  // receiverConnected is the emergency check's read of this server's own
  // channel, extracted from verifyOldSource: channel is false when there
  // is none; connected is IORunning "Yes"; state is IORunning as read.
  func receiverConnected(ctx context.Context, db *sql.DB) (connected, channel bool, state string, err error)

  // giveUp is applyRelayLog's closure as a function: the set that was not
  // applied is logged on the job and returned; the promote goes on.
  func giveUp(j *jobs.Job, before int64, why, left string, n int64) (int, string, error)

  // resumeUnproved is rule 1a: nil when the old master reads both flags
  // ON (i) or the whole emergency check passes (ii); else P158.
  func (d *Driver) resumeUnproved(ctx context.Context, db *sql.DB, p proto.PromoteParams, rp resumeProof) error
  ```
  Bila bentuk kode menuntut tanda tangan lain untuk ketiga ekstraksi itu, tanda tangan yang dipakai ditulis di laporan; namanya tetap.

Aturan:
- **Satu pemeriksaan darurat, bukan dua.** Aturan 1a (ii) memanggil `probeOldSource` dan `receiverConnected` yang sama dengan `verifyOldSource`; tidak ada salinan kedua (rancangan: "seluruh pemeriksaan promote darurat yang ada").
- **1a** (catatan tidak membuktikan, `!resumeProof.Proved`: tanpa tanda dan lebih dari satu jam, atau tidak ada catatan dari master lama itu): master lama diperiksa dengan akun dari permintaan dan urutan tanda D7. Dilanjutkan bila (i) master lama menjawab dan kedua benderanya ON; atau (ii) seluruh pemeriksaan promote darurat yang ada lolos (tiga probe tidak dijawab **dan** penerima replika server ini tidak tersambung), dengan satu beda: server tanpa kanal replikasi tidak ditolak karena itu **bila catatan promote dari master lama itu ada** (umur berapa pun); tanpa kanal dan tanpa catatan → P158. Selain itu → P158, tidak ada yang diubah, catatan tetap.
- Sebelum melanjutkan lewat 1a: sisa relay log diterapkan dengan aturan dan laporan pembukaan pertama; tanpa kanal → tidak ada yang diterapkan. **Penerap gagal:** `restore` **tidak** dijalankan; sisanya dilepas seperti `giveUp` (set yang tidak diterapkan dicatat di log pekerjaan dan dilaporkan di hasil), promote dituntaskan.
- 1a tidak pernah membuka `read_only`; bila `super_read_only` masih ON, pernyataan pembuka kedua dikirim seperti kelanjutan hari ini (di bawah tanda D7).
- Versi campuran: tidak ada field atau perintah baru di task ini.
- Tidak dikerjakan: perintah root `cancel-promote`; batas umur untuk catatan bertanda.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P158 (D37) | `server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s), dan master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel` | `checkResume`, catatan tidak membuktikan, 1a tidak lolos | halaman pekerjaan (D16b: P159 dengan ekornya, atau kotak P143t) |

Sebab P158 (`%s` kedua): `tidak ada catatan promote` · `catatan promote tertanggal %s tidak bertanda terbuka dan lebih dari satu jam`. Keadaan master lama (`%s` ketiga): `terbaca bisa ditulis` · `terkunci untuk aplikasi saja` · `sedang membuka kuncinya sendiri` · `menjawab tetapi tidak bisa dibaca (%s)` · `tidak menjawab dari server ini, tetapi penerima replika server ini masih tersambung ke sana` · `tidak menjawab dari server ini, dan server ini tidak punya kanal replikasi maupun catatan promote dari master itu`. P158 menggantikan kedua penolakan `checkResume` yang menyebut `mysql.setReadOnly on` dan teks sementara P178.

- [ ] **Step 1: Ekstraksi lebih dulu, tanpa perubahan perilaku.** `probeOldSource` dan `receiverConnected` dikeluarkan dari cabang darurat `verifyOldSource` (`A/promote.go:763-791`); `giveUp` dari penutup di `applyRelayLog` (`:961-964`). `verifyOldSource` dan `applyRelayLog` memanggilnya; teks log dan teks galat sama kata demi kata. Tidak ada test baru selain yang memaku teks itu bila belum ada. `go test ./internal/agent/drivers/mysql/ -race -count=1 -timeout 10m` (tanpa test mysqld sungguhan) dan `-run 'TestPromote' -count=1 -timeout 9m` hijau **sebelum dan sesudah**. Commit sendiri: `refactor(agent): extract the emergency probes and the relay give-up from promote`. **Berhenti dan lapor** bila ekstraksi itu tidak bisa dilakukan tanpa mengubah urutan baca atau teks.
- [ ] **Step 2: Ukur dulu U13**, test mysqld sungguhan yang tinggal (`TestResumeUnprovedMeasurements`, subtest (a) sampai (h), dua instance; jam agent lewat `d.now`). Kandidat bisa ditulis dengan catatan tanpa tanda berumur dua jam, dan master lama: (a) terkunci oleh kunci promote; (b) sudah mengkarantina dirinya; (c) dimatikan, penerima replika kandidat tidak tersambung; (d) seperti (c) dengan penerima masih tersambung ke master yang hidup; (e) seperti (a) dengan kanal kandidat sudah dihapus; (f) master dimatikan, kanal dihapus, catatan ada; (g) seperti (f) tanpa catatan; (h) master dibuka lalu dikunci lagi dengan `lock-master` (berkas kunci `cli`), lalu dikarantina panel. Hari ini semuanya ditolak `checkResume`; test ditulis dengan harapan **sesudah** task ini (tuntas di a, b, c, e, f, h; P158 di d, g) dan dijalankan dulu terhadap kode sekarang untuk mencatat sebab penolakannya. **Berhenti dan lapor** sesudah implementasi bila (a), (b), (c), (e) atau (f) ditolak karena sebab di luar pemeriksaan catatan (tabel Perilaku 4 lalu punya sel tanpa jalan). **(h):** ukur juga apakah `mysql.quarantine` diterima master yang berkas kuncinya `cli` dan apa yang menghapus berkas itu sesudahnya (D0a-2: `settleRebuilt` hanya menghapus kunci kandidat); bila (h) tidak bekerja, atau berkas `cli` mengganggu bangun ulang server itu tanpa jalan keluar bernama, **P143e kehilangan kalimat sesudah titik dua** (aturan rancangan) dan keadaannya dilaporkan.
  `go test ./internal/agent/drivers/mysql/ -run 'TestResumeUnprovedMeasurements' -count=1 -timeout 9m` (bila melewati 9 menit, pecah menjadi `…/(a|b|c|d)` dan `…/(e|f|g|h)`).
- [ ] **Step 3: Periksa dulu.** (a) D13a sudah ada: `resumeProof` mengisi `Cause`, dan cabang tidak membuktikan menolak dengan P178 atau teks "tanpa catatan"; task ini mengganti kedua cabang itu. (b) Tempat `lockedVerdict` dan `openOwnWrites` membaca master lama dengan urutan tanda D7: aturan 1a (i) memakai pembacaan yang sama. (c) Di jalur 1a tanpa kanal, `finishPromote` tidak mengandaikan kanal ada.
- [ ] **Step 4:** Test gagal, lalu implementasi:
  - `TestResumeUnprovedMatrix`: (tanpa tanda > 1 jam; tanpa catatan) × master lama (kedua bendera ON; tiga probe gagal, penerima tidak tersambung; tiga probe gagal, penerima tersambung; bisa ditulis; terkunci untuk aplikasi saja; tanda buka-kunci dipegang; menjawab tetapi tidak terbaca) × kanal (ada; tidak ada) × mode → dilanjutkan di dua yang pertama (dan tanpa kanal dengan catatan), P158 **kata demi kata** di sisanya dengan sebab dan keadaan yang benar; catatan **tidak dihapus** di semua penolakan.
  - `TestResumeUnprovedUsesSameEmergencyCheck`: `verifyOldSource` darurat dan aturan 1a (ii) memanggil `probeOldSource` dan `receiverConnected` yang sama (pencatat panggilan), jumlah probe sama.
  - `TestResumeUnprovedNeverOpensReadOnly`; `TestResumeUnprovedSendsSecondStatementUnderSign`.
  - `TestResumeUnprovedRelayFailureSkipsRestore`: tidak ada `START REPLICA`, catatan tetap, sisa dilaporkan, promote tuntas.
  - `TestResumeUnprovedNoChannelWithMarkerSkipsRelay`.
  - `TestP178Gone`: tidak ada lagi teks P178 maupun penolakan `checkResume` yang menyebut `mysql.setReadOnly on`.
  `go test ./internal/agent/drivers/mysql/ -run 'TestResumeUnproved(Matrix|Uses|Never|Sends|Relay|NoChannel)|TestP178Gone' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu U13 lagi (harapan Step 2 kini terpenuhi), dan regresi `-run 'TestPromoteResumes|TestPromoteRerun' -count=1 -timeout 9m`.
- [ ] **Step 5: Commit:** `feat(agent): finish a promote on a server that already took writes; a refusal keeps the marker`.

### Task D14: Agent: tiga field `mysql.status` (butir 3, Perilaku 1 dan 6)

Rancangan butir 3, Perilaku 1 (laporan), 6 (kunci promote berdiri); U16.

**Files:**
- Modify: `A/status.go` (`registerStatus` `:17`), `internal/proto/mysql.go` (`MySQLStatus`)
- Test: `A/status_test.go`, `internal/proto/mysql_test.go`

**Interfaces:**
- Consumes (D13a): `resumeProof`. Consumes (ada): `Pins.ReadLock`, `Pins.ReadPromoting`, `Pins.ReadPromoted`, `Pins.Role`, `PromoteRequestPending`.
- Produces (semua opsional; tidak ada di agent 0.2.0):
  ```go
  // PromoteOldSource: host:port of the old master in the promoting marker
  // on file; "" when there is none or it cannot be read.
  PromoteOldSource string `json:"promote_old_source,omitempty"`
  // OpenProved: whether this agent can prove the promotion from
  // PromoteOldSource opened this server (Promoting.Opened, or a marker
  // younger than an hour; also true once this server is pinned master by
  // a promotion from that old master). nil: not reported.
  OpenProved *bool `json:"open_proved,omitempty"`
  // PromoteLockStanding: whether a promote lock file stands on this
  // server (a candidate's or lock-master's), read BEFORE the flags in the
  // same call. nil: not reported (0.2.0), or the file cannot be read; the
  // panel counts nil as standing.
  PromoteLockStanding *bool `json:"promote_lock_standing,omitempty"`
  ```

Aturan:
- Urutan dalam satu panggilan: permintaan promote (yang ada) → berkas kunci → bendera MySQL. Pembacaan berkas kunci **tidak** menunggu `promoteMu` atau flock yang dipegang penjaga.
- `OpenProved` pada server berpin master: `true` bila catatan promosi (`ReadPromoted`) berasal dari master lama yang sama; tanpa catatan promote dan tanpa catatan promosi → field tidak diisi.
- Berkas kunci tidak terbaca → `PromoteLockStanding` nil dan galatnya dicatat.

- [ ] **Step 1: Ukur dulu U16** (unit, dengan penjaga yang ditahan di hook-nya): `TestStatusReadsLockFileBeforeFlagsWithoutWaiting`: selagi putaran penjaga memegang `promoteMu` dan flock berkas kunci, `mysql.status` menjawab dalam batas waktunya dan urutan bacanya berkas kunci → bendera. **Berhenti dan lapor** bila pembacaan itu tidak bisa mendahului bendera atau butuh lebih dari satu field: syarat kunci Perilaku 6 dicabut bersama P143w, dan D17 menulis jendela 5 detik itu sebagai risiko tersisa.
  `go test ./internal/agent/drivers/mysql/ -run 'TestStatusReadsLockFileBeforeFlagsWithoutWaiting' -race -count=1`
- [ ] **Step 2:** Test gagal, lalu implementasi: `TestStatusPromoteFieldsMatrix` (catatan: tidak ada / bertanda / tanpa tanda muda / tanpa tanda tua / tidak terbaca × pin replika / master dengan catatan promosi) ; `TestStatusLockStanding` (tidak ada berkas → `false`; kunci kandidat → `true`; kunci `cli` → `true`; tidak terbaca → nil); `TestStatusFieldsAbsentDecodeAsNil` (JSON 0.2.0).
  `go test ./internal/agent/drivers/mysql/ ./internal/proto/ -run 'TestStatusPromoteFields|TestStatusLockStanding|TestStatusFieldsAbsent' -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `feat(agent): report the promote marker's proof and the lock file in mysql.status`.

### Task D15: Panel: titik tak kembali dari hasil pekerjaan; bukti "master lama dibuka sesudah dikirim"; P186 (butir 3, Perilaku 2, 3, 5)

Rancangan butir 3, Perilaku 2, 3, 5; U12; teks P142 (D13), P160 (D39); P186
(sambungan butir 3; R115/B3, F2, N4).

**Files:**
- Modify: `P/promote.go` (`promoteFailed` `:1019`, baris `PastPoint = true` `:1035`; `:754` tetap), `P/promote_sent.go` (`settleSentRetry` `:441`, baris `:452`; `promoteSentVerdict` `:168`; `failSentOver` `:492`), `P/promote_lockrecord.go` (`storeLockGone`), `P/quarantine_retry.go` (`sendPendingQuarantine`), `P/jobstate.go` (atau tempat `jobState` didefinisikan), halaman pekerjaan dan halaman master (templat, `web/handlers_mysql.go`, `web/handlers_jobs.go`)
- Test: `P/promote_point_test.go` (baru), `P/promote_sent_test.go`, `web/web_promote_test.go`

**Interfaces:**
- Consumes (D3, D14): `MySQLStatus.HeldSince`, `PromoteOldSource`. Consumes (D12): `unsentBoxHolds`, P172 di `failSentOver`. Consumes (ada): `jobState.PromoteSent`, `PastPoint`, `SentAt`, `liveView`, `Snap.RolePin`, `markQuarantine`.
- Produces:
  ```go
  // jobState gains:
  //   OldMasterOpenedAt *time.Time `json:"old_master_opened_at,omitempty"`
  //     the evidence of Perilaku 3 for this send; cleared when the job is
  //     recorded "not sent".
  //   SawOldMasterRelocked bool `json:"saw_old_master_relocked,omitempty"`
  //     emergency only: T14u's tail applied once (the old master was back
  //     and read-only).
  // noteOldMaster stores the evidence from one read of the old master
  // (a live report or a direct read) taken after the send.
  func (r *Runner) noteOldMaster(jobID string, readOnly bool, at time.Time) error
  // OldMasterOpened reports the evidence for the job's page and the
  // master's page (P142).
  func (r *Runner) OldMasterOpened(jobID string) (bool, error)
  ```

Aturan:
- **Titik tak kembali** dicatat hanya dari hasil pekerjaan `mysql.promote` yang berhasil (`:754`). Dua pencatatan dari pembacaan bendera dihapus (`:1035`, `:452`). Selama belum dicatat: pekerjaan "selesai sebagian", kunci master tidak dibuka dari panel, tiap "Ulangi" membaca kandidat lagi. Baris log `Kandidat sudah menerima tulisan: promote dilanjutkan tanpa membuka kunci master.` tetap ditulis saat `mysql.promote` dikirim ke kandidat yang terbaca bisa ditulis.
- **Bukti** (`OldMasterOpenedAt`): promote terencana: laporan langsung atau pembacaan langsung master lama dengan `read_only` OFF sesudah `SentAt`, atau catatan kunci yang dihapus oleh laporan seperti itu (`storeLockGone`). Promote darurat: hanya bila `SawOldMasterRelocked` dan kemudian terbaca `read_only` OFF. Dihapus saat pekerjaan dicatat "tidak terkirim". Bertahan lintas restart panel (di keadaan pekerjaan).
- **P142** tampil di halaman pekerjaan dan halaman master selama bukti ada dan pekerjaan "selesai sebagian".
- **Karantina tertunda** dikirim seperti sekarang, tanpa pertanyaan; bila laporan langsung pertama master lama menunjukkan ia bisa ditulis, log pekerjaan mendapat P160.
- **Teks "sudah berakhir"** (`failSentOver`), yang pertama cocok: (1) keadaan kotak promote tidak terkirim berlaku sesudah pekerjaan dicatat "tidak terkirim" (`unsentBoxHolds`, D12) → **P172, apa pun yang dilaporkan kandidat** (R115/F2: di sana penahanan datang dari perintah tahan "Buka master", master tetap terkunci, dan pilihannya ada di kotak halaman pekerjaan); (2) pembacaan kandidat yang menjadi dasar "sudah berakhir" melaporkan pin karantina → **P186 bentuk karantina**; (3) pembacaan itu melaporkan `PromoteOldSource` tidak kosong atau `HeldSince` tidak nol → **P186**; (4) selain itu (juga agent 0.2.0) → T13/T13b seperti hari ini.
- Versi campuran: agent kandidat 0.2.0 menolak sesudah menjawab "pekerjaan dimulai" → pekerjaan tidak terkunci lewat titik tak kembali (D16b: P159 berekor "perbarui agent").
- Tidak dikerjakan: kotak dan tindakan (D16a, D16b, D17).

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P142 (D13) | `Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s.` | bukti ada, pekerjaan "selesai sebagian" | peringatan; kotak D16b saat kandidat terbaca |
| P160 (D39) | log: `Master lama %s terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini tidak ada di master %s; ambil lewat kotak "Master lama" di halaman server itu.` | karantina tertunda, laporan pertama master lama bisa ditulis | kotak "Master lama" |
| P186 (bukan dari rancangan; sambungan) | `Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.` | "Ulangi" atau jalur gagal membuktikan promote berakhir (kandidat kedua bendera ON, tanpa permintaan promote), keadaan kotak tidak berlaku, pin kandidat bukan karantina, dan kandidat melaporkan catatan promote atau penahanan | halaman replika kandidat: baris "Ditahan" (D5; agent menahan pemegang catatan promote yang terkunci paling lambat satu putaran penjaga kemudian, D3) dengan **Start replika** berbukti; pemuatan: P183 |
| P186, bentuk karantina | `Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja dan dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Untuk membuang isi %s dan menyalinnya ulang dari master: "Resync ulang" di halaman replikanya, disetujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu lihat halaman replikanya.` | seperti di atas, tetapi pin kandidat terbaca karantina (root menjalankan `set-role quarantined` di kandidat) | **Resync ulang** dengan `approve` (kedua catatan tetap sampai `settleRebuilt`, D3 dan D4); batal: `set-role replica`, lalu baris "Ditahan" (bila catatan promote ada) atau replika biasa |

- [ ] **Step 1: Ukur dulu U12.** Daftar test bagian A yang bersandar pada pencatatan titik tak kembali dari pembacaan bendera: `grep -rn 'PastPoint' internal/panel --include=*_test.go`, lalu jalankan `go test ./internal/panel/orchestrator/ -run 'TestPromote|TestSent' -race -count=1 -timeout 10m` dengan kedua baris dihapus sementara di pohon kerja; tulis di laporan tiap test yang gagal dan perilaku yang diujinya. **Berhenti dan lapor** bila ada **perilaku** bagian A (bukan hanya pernyataan test) yang butuh pencatatan awal: perubahan ini menyentuh spek 5b-3 bagian 5.2.
- [ ] **Step 2: Periksa dulu.** (a) Pembaca `PastPoint` di panel (`refuseCandidateLoad`, `promoteSupersededBy`, `Cancel` di `P/runner.go:1472-1476`, `promoteExitWorks`, `UnlockLockOffered`): tiap pembaca, apa yang berubah bila pekerjaan kini "terkirim, belum lewat titik"; tulis tabelnya di laporan. (b) **Pekerjaan lama** yang `PastPoint`-nya dicatat dari pembacaan bendera sebelum task ini tidak bisa dibedakan dari yang dicatat dari hasil: laporkan jumlah jalur yang bergantung padanya; tidak ada migrasi di task ini. (c) T14u (`textSentTailOldMaster`, P47) dipilih di mana: di sana `SawOldMasterRelocked` dipasang. (d) Di mana laporan langsung master lama tiba (`monitor` → `Runner`): tempat `noteOldMaster` dipanggil tanpa membaca view di bawah kunci Monitor.
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestPastPointOnlyFromJobResult`: kandidat terbaca bisa ditulis di "Ulangi" dan di jalur gagal → tidak dicatat; agent menolak sesudah "pekerjaan dimulai" → tidak dicatat, pekerjaan "selesai sebagian", "Ulangi" berikutnya membaca kandidat lagi; hasil berhasil → dicatat.
  - `TestSentLogLineStillWritten`.
  - `TestEvidencePlanned` (laporan langsung; pembacaan langsung; `storeLockGone`); `TestEvidenceEmergencyNeedsRelockedFirst`; `TestEvidenceNotBeforeSend`; `TestEvidenceSurvivesPanelRestart`; `TestEvidenceClearedOnNotSent`.
  - `TestP142ShownOnJobAndMasterPages` (kata demi kata; hilang saat pekerjaan berhasil atau "tidak terkirim").
  - `TestPendingQuarantineLogsP160WhenOldMasterWritable`; `TestPendingQuarantineSentWithoutQuestion`.
  - `TestSentOverTextTruthful`: kandidat melaporkan catatan promote atau `HeldSince` → P186 kata demi kata; pin karantina → P186 bentuk karantina kata demi kata (juga bila catatan promote dilaporkan bersamanya); tidak satu pun memuat "tidak ada yang berubah"; tanpa ketiganya → T13 (darurat) dan T13b (terencana) seperti hari ini. `TestSentOverBoxStateWinsP172` (R115/F2): keadaan kotak berlaku dan kandidat melaporkan `HeldSince` (dan, terpisah, `PromoteOldSource`) → P172 kata demi kata, bukan P186.
  - **Sambungan (S-1):** `TestQuarantinedCandidateUlangiEndsPromote`: promote darurat terkirim, kandidat bisa ditulis, lalu pin kandidat terbaca karantina dengan kedua bendera ON → "Ulangi" tidak mengirim `mysql.promote`, pekerjaan digagalkan dan dicatat "tidak terkirim" dengan P186 bentuk karantina, promosinya gagal, `refuseCandidateLoad` meloloskan pemuatan sesudahnya, dan promote baru di topologi itu tidak ditolak "promote sebelumnya belum tuntas".
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestPastPointOnlyFromJobResult|TestSentLogLineStillWritten|TestEvidence|TestP142|TestPendingQuarantine|TestSentOverTextTruthful|TestSentOverBoxStateWinsP172|TestQuarantinedCandidateUlangiEndsPromote' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS. Lalu regresi `./internal/panel/... -race -count=1 -timeout 10m` tanpa e2e.
- [ ] **Step 4: Commit:** `fix(panel): record the point of no return only from the promote job's result`.

### Task D16a: Panel: `decideSent`, tabel keputusan promote terkirim sebagai fungsi murni (butir 3, Perilaku 4, 6, 10)

Rancangan butir 3, Perilaku 4 (tabel), 6 (syarat "Batalkan promote"), 10
(agent lama). Task ini **murni**: tidak ada panggilan agent, tidak ada
halaman, tidak ada teks operator; ia mengembalikan id teks dan tindakan yang
ditawarkan. Ditinjau sebagai tabel terhadap Perilaku 4. Pembacaan server,
kotak dan tindakan di D16b dan D17.

**Files:**
- Create: `P/promote_sentdecide.go`, `P/promote_sentdecide_test.go`

**Interfaces:**
- Consumes: tidak ada (masukan disusun pemanggilnya di D16b).
- Produces:
  ```go
  type oldMasterRead int
  const (
      omUnset oldMasterRead = iota                 // 0: not filled in; not a row (Invalid)
      omQuarantinedElsewhere                       // row 1
      omUnreadable                                 // row 2
      omQuarantinedForCandidate                    // row 3
      omWritable                                   // row 4
      omBothOn                                     // row 5
      omAppsOnly                                   // row 6
  )
  type sentIn struct {
      Planned        bool
      OldMaster      oldMasterRead
      Proved         bool // OpenProved, candidate pinned master, or a 0.2.0 candidate agent
      Evidence       bool // Perilaku 3: the old master was opened after the send
      CandidatePin   string // "master", "replica", "quarantined", "unassigned": a live report's word;
                            // "": a live report says the pin cannot be used. With no live word on
                            // the pin the caller passes "replica" (D16b): the agent decides.
      CandidateOld   bool  // candidate agent 0.2.0 or flagged "needs upgrade"
      LockStanding   *bool // the old master agent's PromoteLockStanding; nil counts as standing
      OnlyMasterHas  int   // transactions the master holds and the candidate lacks; -1 unknown
      OnlyCandHas    int   // the other way; -1 unknown
  }
  type sentBox string // "", "P143", "P143t", "P143u", "P143k"
  type sentDecision struct {
      Invalid    bool   // OldMaster is not one of the six rows (a panel fault): nothing else is set
      Superseded bool   // row 1: the existing "digantikan" refusal answers; nothing else is set
      Box        sentBox
      Evidence   string // "P143a".."P143e", "P195"; "" without a box and in boxes P143k, P143u
      Continue   bool   // "Teruskan promote" offered
      Cancel     bool   // "Batalkan promote" offered
      NoCancel   string // "P196","P143p","P143v","P143w","P143q","P143m"; "" when offered or not applicable
                        // (P143w has two forms; the caller picks by LockStanding true or nil.
                        //  P196 has two forms; the caller picks by CandidatePin; with P196
                        //  neither action is offered.)
      Send       bool   // no box: mysql.promote is sent as today
      Notice     bool   // P181 shown on the job page before the send; never with a pin that gets P196
  }

  // plainEmergencyAsks is the owner's choice for ONE cell: old master
  // writable (row 4), opening proved, emergency promote without evidence.
  // false (ruling R114-5, the default): the promote is sent as today, with
  // notice P181. true: box P143 as for a planned promote, no notice.
  // decideSent reads it in exactly one condition.
  const plainEmergencyAsks = false

  // decideSent is the table of Perilaku 4: pure, first matching row.
  func decideSent(in sentIn) sentDecision
  ```

Aturan:
- `decideSent` dipanggil saat kandidat promote terkirim terbaca bisa ditulis; baris dibaca dari atas, yang pertama cocok berlaku:

  | Master lama | Terbukti | Tidak terbukti |
  |---|---|---|
  | 1 dikarantina untuk server lain | "Ulangi" ditolak pemeriksaan "digantikan" yang ada; tidak diubah | sama |
  | 2 tidak terbaca | tanpa bukti: dikirim. Dengan bukti: kotak P143u, hanya "Teruskan promote" | sama; agent menolak → P159 ekor pertama |
  | 3 dikarantina untuk kandidat ini | dikirim | dikirim (1a(i)) |
  | 4 bisa ditulis | terencana, atau darurat dengan bukti: kotak P143 ("Teruskan", "Batalkan" bila syaratnya). Darurat tanpa bukti: dikirim, dengan pemberitahuan P181 | kotak P143t, hanya "Batalkan" (bila syaratnya); tidak ada yang dikirim |
  | 5 kedua bendera ON | dikirim | dikirim (1a(i)) |
  | 6 terkunci untuk aplikasi saja | dikirim (sisipan P143k di bawah berlaku) | dikirim, berapa pun selisihnya; agent menolak → P159 ekor ketiga; **tidak ada tombol dan tidak ada kotak** |

  Sisipan di baris 3 dan 5 (kedua kolom) dan di baris 6 **kolom terbukti saja**: master lama memuat transaksi yang tidak ada di kandidat (terencana selalu; darurat hanya dengan bukti) → kotak P143k dulu, hanya "Teruskan promote". Syaratnya `(in.Planned || in.Evidence) && in.OnlyMasterHas != 0`, dan di baris 6 juga "terbukti": **jumlah yang tidak diketahui (`-1`) dihitung "mungkin memuat"** dan menanyakan kotak yang sama (baris yang paling hati-hati; "Teruskan promote" tetap ada, jadi bukan jalan buntu). Judul P143k menyebut angka, jadi untuk `-1` pemanggil memakai bentuk P197 dan dialog P198 (D16b). `OnlyCandHas` **tidak dibaca** di sisipan itu: satu-satunya tindakan di sana meneruskan promote, dan itu tidak meninggalkan apa pun yang dimuat kandidat. Darurat tanpa bukti: dikirim, berapa pun jumlahnya.
- **Baris 6, tidak terbukti: tidak pernah kotak** (koreksi sesudah tinjauan D16a; tabel dan sisipan tadinya saling bertentangan di sel ini, juga di rancangan). "Terbukti" di sini seperti di seluruh fungsi: `Proved`, `CandidateOld`, atau pin kandidat master. Untuk promote terencana, darurat dengan bukti, dan darurat tanpa bukti, dan untuk `OnlyMasterHas` > 0, = 0 dan -1: `sentDecision{Send: true}` saja; tanpa kotak, tanpa `Continue`, tanpa `Cancel`, tanpa `Notice`, tanpa `NoCancel`. Sebabnya: kandidat yang pembukaannya tidak terbukti hanya dilanjutkan agent bila master lama menjawab dengan **kedua** bendera ON (1a(i)) atau tidak menjawab sama sekali (1a(ii)); master yang terkunci untuk aplikasi saja menjawab dengan `super_read_only` OFF, jadi agent menolak `mysql.promote` itu dari mana pun datangnya. "Teruskan promote" di kotak P143k mengirim perintah yang sama: tombol itu hanya akan ditolak, tiap kali dengan kata sandi, dan judul P143k menjanjikan hasil yang tidak bisa terjadi. `Send` di sini bukan berarti agent menerima: agent menjawab penolakannya (P158), panel menampilkan P159 **ekor ketiga**, dan tidak ada yang berubah; kandidat tetap satu-satunya server yang menerima tulisan aplikasi. Itu jawaban yang benar untuk sel ini: satu klik "Ulangi" tanpa kata sandi, yang tiap kali membaca ulang kedua server dan membiarkan agent memeriksa master lama sendiri. **Jalan keluarnya** yang disebut ekor itu: administrator MySQL. Sel ini berakhir begitu master lama terbaca dengan kedua bendera ON (dikunci penuh di servernya): lalu baris 5 berlaku, 1a(i) terpenuhi, dan "Ulangi" menuntaskan promote, lewat kotak P143k dulu bila master lama memuat selisih (di baris 5 "Teruskan promote" diterima agent). Tidak ada tombol panel untuk mengunci penuh master lama di sel ini, dan task ini tidak menambahnya (rancangan: "Tidak ada tombol di sel ini"; ekor ketiga yang tidak menyebut perintah sudah dicatat sebagai N7 untuk pemilik).
- **Satu syarat untuk pertanyaan pemilik (R114 butir 5):** di baris 4, kolom terbukti, kotak P143 dipilih bila `in.Planned || in.Evidence || plainEmergencyAsks`; selain itu `Send` dan `Notice`. Konstanta itu tidak dibaca di tempat lain. Bila pemilik memilih "tambah kotak", perubahannya satu baris (`plainEmergencyAsks = true`) dan dua test D16b yang dibalik. **`Notice` tidak dipasang** bila pin kandidat di sel itu akan mendapat P196 di sebuah kotak (bukan `replica`, bukan `master`, agent versi panel): P181 berkata "Ulangi" menuntaskan promote, padahal agent menolak `mysql.promote` pada pin itu. Di sana hasilnya `Send` saja; "Ulangi" tetap satu klik, dan penolakan agent dijawab P159 dengan kalimat agent yang menyebut pinnya. Sel itu tercapai: root menjalankan `set-role unassigned` di kandidat (bertahan), atau `set-role quarantined` (beberapa detik, sampai penjaga karantina mengunci server itu).
- **"Batalkan promote" ditawarkan** hanya di P143 dan P143t, bila pin kandidat replika, agent kandidat versi panel, dan `LockStanding` = `false` (nil dihitung berdiri). Bila tidak, **tepat satu** kalimat (`NoCancel`), yang pertama cocok dari atas; urutannya dari penghalang yang tetap ke yang lewat sendiri, supaya kalimat yang tampil tidak menjanjikan tombol yang tidak akan pernah datang:
  1. di P143: pin kandidat master → P143p;
  2. di P143: agent kandidat lama (`CandidateOld`) → P143v. Sebelum butir 3, karena agent lama bisa tidak melaporkan pin sama sekali;
  3. di **semua kotak** (P143, P143t, P143k, P143u): pin kandidat bukan `replica` dan bukan `master` (`quarantined`, `unassigned`, atau "" tidak terbaca) **dan agent kandidat versi panel** (`CandidateOld` salah; agent lama tetap mengikuti tabel dan P159 ekor kedua) → **P196, dan tidak ada tindakan yang ditawarkan**: `Continue` dan `Cancel` keduanya salah. Agent menolak `mysql.promote` pada pin apa pun selain replika (`A/pins.go:965-968`; pada server karantina juga `A/strict.go:97`) dan menolak perintah tahan pada pin bukan replika (P154), jadi kedua tombol di sana hanya akan ditolak. P143p **tidak** dipakai untuk pin ini: kalimatnya ("sudah menyelesaikan promote di sisinya") hanya benar untuk pin master. Kotaknya bukan jalan buntu: P196 menyebut langkah berikutnya untuk tiap pin (D16b);
  4. di P143 dan P143t: `LockStanding` benar atau nil → P143w (dua bentuk);
  5. di P143k: P143q; di P143u: P143m (di dua kotak itu "Batalkan promote" tidak pernah ditawarkan).
  Di sel tanpa kotak (`Send`) pin kandidat tidak mengubah `Send`: `mysql.promote` dikirim, agent yang memutuskan, dan penolakannya dijawab P159. Satu-satunya yang dibaca dari pin di sana adalah `Notice` (butir "Satu syarat" di atas).
- **Kalimat bukti (`Evidence`)**, menurut `m` = `OnlyMasterHas` dan `c` = `OnlyCandHas`; tiap sel terisi:

  | Kotak | `m` < 0 atau `c` < 0 | `m` > 0, `c` > 0 | `m` > 0, `c` = 0 | `m` = 0, `c` > 0 | `m` = 0, `c` = 0 |
  |---|---|---|---|---|---|
  | P143 | P143d | P143c | P143a | P143b | **P195** |
  | P143t | P143d | P143e | P143a | P143e | **P195** |
  | P143k, P143u | "" | "" | "" | "" | "" |

  Set yang sama (`m` = 0 dan `c` = 0) tercapai pada promote terencana dengan kandidat yang sudah menyusul; tidak satu pun dari P143a sampai P143e benar di sana (P143e akan berkata "0 transaksi"), jadi kalimatnya P195. Kotaknya tetap tampil: dua server bisa ditulis, dan yang memilih tetap operator. Di P143k dan P143u rancangan tidak punya kalimat bukti (judulnya sendiri yang menyebut selisih atau master yang tidak terbaca): `Evidence` kosong di sana benar, dan D16b tidak merender kalimat bukti.
- **`OldMaster` di luar enam baris** (`omUnset`, atau nilai lain): `sentDecision{Invalid: true}` saja. **Bukan `Superseded`**: pemanggil lalu akan menampilkan penolakan "digantikan", yang di sana tidak benar. Tidak ada yang dikirim, tidak ada kotak, tidak ada tindakan; D16b menjawabnya dengan P199. Nilai nol tipe itu sengaja bukan sebuah baris, supaya `sentIn` yang lupa diisi tidak terbaca sebagai baris 1.
- Agent kandidat 0.2.0 atau "perlu dimutakhirkan" (`CandidateOld`): pemanggil mengisinya sebagai `Proved`; "Batalkan promote" tidak ditawarkan (P143v).
- Tidak dikerjakan: membaca server, merender, mengirim (D16b); tindakan "Batalkan promote" (D17).

- [ ] **Step 1: Periksa dulu.** Bandingkan tabel di atas, sel demi sel, dengan Perilaku 4 butir 3 di `docs/superpowers/specs/2026-12-06-rencana-5b-3b-tambahan-rancangan-design.md` (revisi 7), dan syarat "Batalkan promote" dengan Perilaku 6 di sana. **Berhenti dan lapor** bila ada sel yang berbeda dari rancangan selain yang ditandai di sini (pemberitahuan P181 di baris 4; konstanta `plainEmergencyAsks`; dan sel yang tidak dijawab rancangan dan ditetapkan di "Aturan" di atas: P195, P196 dan urutan kalimat, jumlah `-1`, `Invalid`).
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestDecideSentEveryCell`: enam baris × dua kolom × (terencana, darurat tanpa bukti, darurat dengan bukti) × agent kandidat (baru, 0.2.0): `Superseded`, kotak, kalimat bukti, tindakan yang ditawarkan, kalimat untuk yang tidak, `Send`, `Notice`. Sisipan P143k di baris 3 dan 5 (kedua kolom) dan di baris 6 kolom terbukti; baris 6 tidak terbukti → `Send` saja di ketiga jenis promote. Tabel test ditulis sebagai tabel yang bisa dibaca berdampingan dengan tabel di atas.
  - `TestCancelNeverOfferedUnlessOldMasterWritable` (properti atas semua masukan `decideSent`); `TestCancelNeedsLockNotStanding` (`true`, nil → `NoCancel` P143w; `false` → ditawarkan); `TestCancelNotOfferedForOldAgentOrMasterPin` (P143v, P143p).
  - `TestBoxNeverSends` (properti: `Box != ""` → `Send` salah; `Send` → tidak ada tindakan yang ditawarkan; `Invalid` → tidak ada medan lain yang terisi).
  - `TestDecideSentPlainEmergencyCellFollowsConstant`: sel baris 4, terbukti, darurat tanpa bukti → `Send` dan `Notice` selagi `plainEmergencyAsks` salah; satu-satunya sel yang hasilnya bergantung pada konstanta itu.
  - `TestDecideSentEvidenceSentences`: tabel kalimat bukti di atas, sel demi sel (lima kolom × P143, P143t; P143k dan P143u kosong); `m` = 0 dan `c` = 0 → P195 di kedua kotak, tidak pernah "" dan tidak pernah P143e.
  - `TestDecideSentInsertionCounts`: baris 3, 5, 6 × (terbukti, tidak terbukti) × `OnlyMasterHas` (-1, 0, 5) × `OnlyCandHas` (-1, 0, 5) × (terencana, darurat dengan bukti, darurat tanpa bukti): P143k bila `OnlyMasterHas` bukan 0 dan (terencana atau bukti); `OnlyCandHas` tidak mengubah hasil; darurat tanpa bukti selalu `Send`; **baris 6 tidak terbukti selalu `Send`**, berapa pun `OnlyMasterHas`.
  - `TestNoActionWhenCandidatePinNotReplicaOrMaster`: tiap kotak (P143, P143t, P143k, P143u) × pin (`quarantined`, `unassigned`, "", kata yang tidak dikenal) dengan agent versi panel → `Continue` salah, `Cancel` salah, `NoCancel` P196; tidak pernah P143p. Dengan `CandidateOld` → P143v di P143, dan tindakan kotak lain seperti tabel.
  - `TestNotOfferedSentenceOrder`: di P143, pin master dan agent lama dan kunci berdiri → P143p; agent lama dan kunci berdiri → P143v; pin `unassigned` dan kunci berdiri → P196; hanya kunci → P143w.
  - `TestDecideSentUnsetOrOutOfRangeIsInvalid`: `sentIn{}` (nilai nol) dan `OldMaster` di luar enam baris → hanya `Invalid`; `Superseded` salah, tidak ada kotak, tidak ada `Send`.
  - `TestRow6UnprovedNeverOffersAnything` (properti): `OldMaster` = `omAppsOnly`, tidak terbukti (`Proved` salah, agent versi panel, pin bukan master) × semua jenis promote × `OnlyMasterHas` dan `OnlyCandHas` (-1, 0, 5) × tiap pin × `LockStanding` → tepat `sentDecision{Send: true}`. Dengan `CandidateOld` atau pin master (dihitung terbukti) → sisipan berlaku seperti kolom terbukti.
  - `TestNoticeNotSetWhenPinGetsP196`: sel baris 4, terbukti, darurat tanpa bukti × pin (`quarantined`, `unassigned`, "") dengan agent versi panel → `Send` tanpa `Notice`; pin `replica` atau `master`, atau `CandidateOld` → `Send` dan `Notice`.
  `go test ./internal/panel/orchestrator/ -run 'TestDecideSent|TestCancelNeverOffered|TestCancelNeedsLockNotStanding|TestCancelNotOffered|TestBoxNeverSends|TestNoActionWhenCandidatePin|TestNotOfferedSentenceOrder|TestRow6UnprovedNeverOffers|TestNoticeNotSetWhenPin' -race -count=1` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Commit:** `feat(panel): the decision table for a sent promote whose candidate reads writable`. Bila tabel itu sudah di-commit sebelum sel di atas ditetapkan, sel itu menjadi commit lanjutan: `fix(panel): the cells of the sent-promote table the design left open`.

### Task D16b: Panel: kotak promote terkirim, "Teruskan promote", P159, P181 (butir 3, Perilaku 4, 7, 10)

Rancangan butir 3, Perilaku 4, 7, 10; teks P143 (D14 dan akhirannya), P145
(D16), P159 (D38); P181 (R114 butir 6). Keputusannya dari `decideSent`
(D16a); task ini membaca server, merender kotak dan mengirim. Tombol
"Batalkan promote" dan kalimatnya dirender di sini; tindakannya di D17.
**D16b dan D17 tidak dirilis terpisah.**

**Files:**
- Create: `P/promote_sentbox.go`, `P/promote_sentbox_test.go`
- Modify: `P/promote_sent.go` (`sentRetryVerdict` `:407`, `settleSentRetry` `:441`), `P/promote.go` (`promoteFailed` `:1019`, pengiriman `mysql.promote` `:690-770`), `P/runner.go` (`Retry`), `internal/panel/web/handlers_promote.go`, `web/handlers_jobs.go`, `web/router.go`, templat halaman pekerjaan, audit
- Test: `P/promote_sentbox_test.go`, `web/web_promote_sentbox_test.go` (baru), `internal/panel/e2e_5b3b_test.go`

**Interfaces:**
- Consumes (D16a), di `P/promote_sentdecide.go`:
  ```go
  // oldMasterRead: omUnset (0, not a row), omQuarantinedElsewhere,
  // omUnreadable, omQuarantinedForCandidate, omWritable, omBothOn,
  // omAppsOnly (rows 1-6).
  // sentIn{Planned, OldMaster, Proved, Evidence, CandidatePin, CandidateOld,
  //        LockStanding *bool, OnlyMasterHas, OnlyCandHas int}
  // sentDecision{Invalid, Superseded bool; Box sentBox; Evidence string;
  //        Continue, Cancel bool; NoCancel string; Send, Notice bool}
  func decideSent(in sentIn) sentDecision
  const plainEmergencyAsks = false // the owner's choice for the P181 cell
  ```
- Consumes (D14): `OpenProved`, `PromoteLockStanding`, `PromoteOldSource`. Consumes (D15): `OldMasterOpened`, `jobState.OldMasterOpenedAt`. Consumes (D11, D12): kotak promote tidak terkirim (`UnsentBox`, `ContinueUnsent`). Consumes (ada): `unlockSuperseded`/`supersededBy`, `errantCount`, `gtidSet`, `agentOutdated`, `Snap.RolePin`, `QuarantineID`/sumber karantina master lama, `agentErrText`, `maxLogLine`.
- Produces:
  ```go
  // SentBox reads the candidate and the old master live (10 s each) for a
  // sent, unfinished promote job whose candidate reads writable, builds
  // sentIn and returns decideSent's decision with the texts to render.
  func (r *Runner) SentBox(ctx context.Context, jobID string) (SentBoxView, error)

  // ContinueSent is "Teruskan promote" of P143, P143k, P143u.
  func (r *Runner) ContinueSent(ctx context.Context, jobID, actor string) error

  // jobState gains: ContinueChosen bool `json:"continue_chosen,omitempty"`
  // (the choice of this send; cleared when the job is recorded not sent).
  ```

Aturan:
- Di "Ulangi" dan di jalur gagal, saat kandidat terbaca bisa ditulis, panel membaca master lama (10 detik): bendera dan set GTID dalam satu pembacaan, dan pin perannya (dikarantina atau tidak, untuk master baru yang mana), menyusun `sentIn`, dan mengikuti `decideSent`: `Superseded` → penolakan "digantikan" yang ada, tidak diubah; `Box` → kotak; `Send` → `mysql.promote` dikirim seperti hari ini; `Notice` → P181.
- `Proved` = `OpenProved` kandidat benar, atau pin kandidat master, atau agent kandidat 0.2.0/"perlu dimutakhirkan" (`CandidateOld`).
- **`CandidatePin`** diisi dari **laporan langsung** agent kandidat (`liveView` dengan `live` benar dan `Snap` tidak nil), bukan dari teks agent, dan P196 hanya dipakai atas apa yang dikatakan laporan itu:
  - `Snap.PinError` kosong dan `Snap.RolePin` salah satu dari `master`, `replica`, `quarantined`, `unassigned` → kata itu.
  - `Snap.PinError` terisi (agent sendiri berkata pin perannya tidak bisa dipakai; ia lalu menolak tiap perintah yang dijaga pin), atau `RolePin` terisi dengan kata yang tidak dikenal panel → "" (P196 bentuk kedua, `tidak terbaca`).
  - **Tidak ada kata tentang pin**: tidak ada laporan langsung (agent baru tersambung, laporannya dari antrean atau lebih tua dari batas basi), atau laporan langsung dengan `RolePin` kosong **dan** `PinError` kosong (agent yang tidak menyimpan pin, atau terlalu lama untuk melaporkannya, `internal/proto/health.go:39-47`) → `CandidatePin` diisi `replica`. Panel di sana **tidak tahu** pinnya, dan "" akan menahan "Teruskan promote" yang mungkin diterima agent, di keadaan dengan dua server yang bisa ditulis, dengan kalimat P196 yang tidak benar. Tabel diikuti dan agent yang memutuskan: bila pinnya ternyata bukan replika, agent menolak `mysql.promote` (P159) atau perintah tahan (P154), dan tidak ada yang berubah.
  - Agent lama (0.2.0 atau "perlu dimutakhirkan"): `CandidateOld` benar; pin yang dilaporkannya, bila ada, diteruskan apa adanya dan tidak pernah menghasilkan P196 (D16a).
- **Yang dirender menurut keputusan, tanpa menebak:**
  - `Evidence` kosong (P143k, P143u) → tidak ada kalimat bukti.
  - `NoCancel` P196 → bentuk karantina bila `CandidatePin` = `quarantined`; selain itu bentuk kedua, dengan kata `tanpa peran (unassigned)` untuk `unassigned` dan `tidak terbaca` untuk "". Dengan P196 tidak ada tombol di kotak itu.
  - Kotak P143k dengan `OnlyMasterHas` < 0 → judul P197 menggantikan P143k, dan dialog serta centang P198 menggantikan bentuk P143k dari P145. P143q tetap.
  - Kalimat penutup kotak: `Panel tidak memilih sendiri dan tidak mengubah apa pun.` selalu; `Pilih tindakan di bawah.` **hanya bila ada tindakan yang ditawarkan** (`Continue` atau `Cancel`). Tanpa itu kotak P143t yang "Batalkan promote"-nya belum ditawarkan (P143w, P196) menyuruh memilih tindakan yang tidak ada (bukan dari rancangan, yang menulis kedua kalimat itu "selalu").
- **`Invalid`** (pembacaan master lama yang tidak menjadi salah satu dari enam baris; cacat panel, tidak tercapai bila `sentIn` disusun benar): `SentBox` mengembalikan galat berteks P199; "Ulangi" dan jalur gagal menjawab P199; tidak ada yang dikirim, keadaan pekerjaan tidak diubah, dan galat itu dicatat di log panel tingkat `Error` dengan nilai yang terbaca. Tidak pernah dijawab dengan penolakan "digantikan".
- **Kotak tidak mengirim apa pun**; pekerjaan tetap "selesai sebagian".
- **"Teruskan promote"** (kata sandi setiap kali, satu centang, diaudit): `ContinueChosen` disimpan untuk pengiriman ini dan tidak ditanyakan lagi; `mysql.promote` dikirim; titik tak kembali menurut D15. Agent menolak → P159 dengan **tepat satu** ekor (yang pertama cocok, dari pembacaan panel sendiri), dan kotak tampil lagi menurut keadaan.
- **P181** (pemberitahuan, tanpa kata sandi, tanpa centang): di halaman pekerjaan promote **darurat** terkirim yang belum tuntas, selagi `SentBox` mengembalikan `Notice` (kandidat bisa ditulis, master lama bisa ditulis, tanpa bukti: sel baris 4, kolom terbukti, darurat). "Ulangi" di sana tetap satu klik. Dengan agent kandidat 0.2.0 (dihitung terbukti) "Ulangi" yang disebut P181 bisa ditolak agent itu; jawabannya P159 ekor kedua ("perbarui agent"). P181 **tidak tampil** bila laporan langsung menunjukkan pin kandidat `quarantined`, `unassigned` atau tidak bisa dipakai (`decideSent` tidak memasang `Notice` di sana, D16a): kalimat "menuntaskan promote" tidak benar selagi agent menolak `mysql.promote` pada pin itu; "Ulangi" tetap satu klik dan dijawab P159.
- **Baris 6, tidak terbukti** (master lama terkunci untuk aplikasi saja; D16a): tidak ada kotak dan tidak ada tombol, berapa pun selisihnya. "Ulangi" mengirim `mysql.promote` tanpa kata sandi; agent menolak; jawabannya P159 **ekor ketiga**; tidak ada yang berubah. Sesudah master lama terbaca dengan kedua bendera ON, baris 5 berlaku pada "Ulangi" berikutnya (kotak P143k dulu bila master lama memuat selisih).
- Agent kandidat 0.2.0 atau "perlu dimutakhirkan": dihitung terbukti; penolakannya P159 ekor kedua; "Batalkan promote" tidak ditawarkan (P143v).
- **Sesudah "Teruskan promote" butir 5** (promote tidak terkirim, D12) ditolak agent atau tidak dijawab dan kandidat terbaca bisa ditulis: pekerjaan itu terkirim, dan "Ulangi" mengikuti aturan task ini (`decideSent`), bukan kotak promote tidak terkirim.
- Tidak dikerjakan: tindakan "Batalkan promote" (D17); tombol di sel baris 6 tidak terbukti; membuka master lama dari panel selagi kandidat tidak kembali.

Teks dan keadaan (judul kotak diikuti kalimat bukti di P143 dan P143t, lalu di semua kotak `Panel tidak memilih sendiri dan tidak mengubah apa pun.`, dan `Pilih tindakan di bawah.` hanya bila ada tindakan yang ditawarkan):

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P143 (D14) | `Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s (kandidat, dibuka oleh promote ini).` | baris 4, terbukti, terencana atau darurat dengan bukti | "Teruskan promote"; "Batalkan promote" |
| P143t (D14t) | `Dua server sekarang bisa ditulis: %s (master) dan %s (kandidat promote ini). Agent %s tidak bisa membuktikan bahwa promote ini yang membuka server itu, jadi promote ini tidak bisa diteruskan.` | baris 4, tidak terbukti | "Batalkan promote"; P143e menyebut jalan tangan |
| P143u (D14u) | `Kandidat %s bisa ditulis. Master %s tidak bisa dibaca sekarang; terakhir terbaca, ia bisa ditulis lagi sesudah promote ini dikirim.` | baris 2 dengan bukti | "Teruskan promote" |
| P143k (D14k) | `Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi memuat %d transaksi yang tidak ada di kandidat.` | sisipan baris 3 dan 5 (kedua kolom) dan baris 6 kolom terbukti, jumlahnya diketahui (bukan `-1`; untuk `-1`: P197) | "Teruskan promote" |
| P143a (D14a) | `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Batalkan promote" tidak meninggalkan data.` | P143, P143t: hanya master yang memuat selisih (`m` > 0, `c` = 0) | |
| P143b (D14b) | `Hanya %s yang memuat transaksi yang tidak ada di server satunya: "Teruskan promote" tidak meninggalkan data.` | P143: hanya kandidat (`m` = 0, `c` > 0) | |
| P143c (D14c) | `Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data.` | P143: keduanya (`m` > 0, `c` > 0) | |
| P143d (D14d) | `Isi kedua server belum bisa dibandingkan.` | P143, P143t: salah satu selisih tidak terbaca (`-1`) | |
| P143e (D14e) | `%s memuat %d transaksi yang tidak ada di %s: "Batalkan promote" meninggalkannya di server itu sampai di-Resync. Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih: promote ini bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini".` | P143t, kandidat memuat selisih (`c` > 0, berapa pun `m`; `%d` = `c`; tidak pernah dengan `c` = 0; kalimat sesudah titik dua dibuang bila U13 (h) gagal) | administrator MySQL; `lock-master` lalu "Ulangi" |
| P143q (D14q) | `"Batalkan promote" tidak ditawarkan: master %s tidak bisa ditulis aplikasi. Membatalkan berarti tidak ada server yang bisa ditulis aplikasi.` | P143k | |
| P143m (D14m) | `"Batalkan promote" tidak ditawarkan selagi master %s tidak bisa dibaca: bila master itu mati, sesudahnya tidak ada server yang menerima tulisan. Untuk membatalkan, buat master itu terbaca lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka halaman ini lagi; selama itu %s tetap menerima tulisan.` | P143u | buat master terbaca, buka lagi |
| P143w (D14w) | `"Batalkan promote" belum ditawarkan: agent master %s melaporkan kunci promote masih berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi.` · field tidak dilaporkan: `"Batalkan promote" belum ditawarkan: agent master %s tidak melaporkan keadaan kunci promotenya. Bila agent itu versi lama, perbarui; bila berkas kuncinya tidak terbaca, hubungi administrator MySQL. Lalu buka halaman ini lagi.` | P143, P143t; `LockStanding` true · nil | buka lagi; perbarui agent |
| P143p (D14p) | `"Batalkan promote" tidak ditawarkan: %s sudah menyelesaikan promote di sisinya.` | P143, pin kandidat master | "Teruskan promote" |
| P143v (D14v) | `"Batalkan promote" tidak ditawarkan: agent %s versi lama. Perbarui agent itu, lalu buka halaman ini lagi.` | P143, agent kandidat lama | perbarui agent |
| P195 (bukan dari rancangan; sel yang tidak dijawabnya) | `Saat dibaca tadi, kedua server memuat transaksi yang sama: tidak ada transaksi yang hanya ada di salah satunya. Keduanya masih bisa ditulis, jadi tulisan yang masuk sesudah pembacaan itu hanya ada di server yang menerimanya.` | kalimat bukti P143 dan P143t bila kedua selisih terbaca 0 | tindakan kotaknya |
| P196 (bukan dari rancangan; dua bentuk) | pin karantina: `Tidak ada tindakan yang ditawarkan di sini: %s dipin karantina di servernya, dan agent-nya menolak perintah promote maupun perintah tahan pada server karantina. Agent itu mengunci %s baca-saja dalam beberapa detik; sesudah itu tekan "Ulangi dari tahap ini" dan ikuti jawabannya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL.` · pin lain: `Tidak ada tindakan yang ditawarkan di sini: pin peran %s terbaca %s, bukan replika, dan agent-nya menolak perintah promote maupun perintah tahan pada server yang tidak berpin replika. Untuk memilih di halaman ini: jalankan di server itu sudo dbpanel agent set-role replica, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL.` dengan kata `tanpa peran (unassigned)` · `tidak terbaca` | kotak apa pun, pin kandidat bukan replika dan bukan master, agent kandidat versi panel. Pin karantina dengan kandidat masih bisa ditulis hanya bertahan beberapa detik (penjaga karantina); sesudah terkunci, "Ulangi" mengakhiri promote itu dengan P186 bentuk karantina (D15) | karantina: tunggu, "Ulangi"; batal: `set-role replica`. Lain: `set-role replica`, lalu kotak dengan tindakannya; bila agent lalu menolak karena pin sumber, penolakannya menyebut `set-source` (P159) |
| P197 (bukan dari rancangan; bentuk P143k tanpa angka) | `Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi isinya belum bisa dibandingkan dengan kandidat: master itu mungkin memuat transaksi yang tidak ada di kandidat.` | sisipan yang sama (baris 3 dan 5; baris 6 kolom terbukti) dengan `OnlyMasterHas` = `-1` | "Teruskan promote" |
| P198 (bukan dari rancangan; dialog dan centang P145 untuk P197) | dialog `Teruskan promote ke %s? Isi %s belum bisa dibandingkan dengan kandidat: transaksi yang hanya ada di %s, bila ada, tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / centang `Saya mengerti transaksi yang hanya ada di %s tidak ada di master baru.` | kotak P197 | konfirmasi atau batal |
| P199 (bukan dari rancangan) | `Panel tidak bisa menentukan keadaan master %s dari pembacaannya sendiri, jadi promote ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang diubah. Tekan "Ulangi dari tahap ini" lagi. Bila kalimat ini tetap tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini.` | `decideSent` mengembalikan `Invalid` | "Ulangi"; administrator MySQL |
| P145 (D16) | tombol `Teruskan promote ke %s` / dialog `Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / centang `Saya mengerti aplikasi yang masih menulis ke %s akan terhenti.` · di P143u kalimat kedua dialog: `%s dikarantina begitu agent-nya tersambung lagi, dan sampai saat itu masih bisa menerima tulisan.` · di P143k dialog dan centang: `Teruskan promote ke %s? %d transaksi yang hanya ada di %s tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak "Master lama".` / `Saya mengerti %d transaksi itu tidak ada di master baru.` | kotak P143, P143u, P143k | konfirmasi atau batal |
| P159 (D38) | `Kandidat %s bisa ditulis, tetapi promote ini tidak diteruskan: %s. Tidak ada yang diubah.` + tepat satu ekor: (master lama tidak terbaca) `Master %s tidak bisa dibaca panel sekarang (agent-nya tidak tersambung, atau MySQL-nya tidak menjawab). Sesudah master itu terbaca lagi, tekan "Ulangi dari tahap ini" lagi.` · (agent kandidat 0.2.0) `Agent %s versi lama. Perbarui agent itu, lalu tekan "Ulangi dari tahap ini" lagi.` · (terkunci untuk aplikasi saja) `Master %s terkunci untuk aplikasi saja (read_only aktif, super_read_only mati). Hubungi administrator MySQL dan bacakan kalimat di atas: promote ini bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini".` (%s pertama dan kedua: master) · (selain itu) `Tekan "Ulangi dari tahap ini" lagi sebentar lagi; bila tetap ditolak, bacakan kalimat agent di atas kepada administrator MySQL.` | "Ulangi" atau "Teruskan promote", agent menolak. Ekor ketiga adalah jawaban tetap sel baris 6 tidak terbukti (tanpa kotak, D16a) | menurut ekornya; ekor ketiga: administrator MySQL, dan sesudah master itu terbaca dengan kedua bendera ON "Ulangi" berjalan menurut baris 5 |
| P181 (bukan dari rancangan; R114 butir 6) | `Master lama %s hidup lagi dan bisa ditulis. "Ulangi dari tahap ini" menuntaskan promote ke %s, lalu mengkarantina %s: tulisan yang masuk ke %s sejak ia hidup lagi tidak ada di master baru, dan sesudahnya hanya bisa diambil lewat kotak "Master lama". Bila agent %s menolak karantina itu, pekerjaan ini berhenti "selesai sebagian" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel mengirimnya lagi saat agent itu tersambung ulang, atau tekan "Ulangi dari tahap ini".` | halaman pekerjaan promote darurat terkirim, kandidat bisa ditulis, master lama bisa ditulis, tanpa bukti, dan laporan langsung tidak menunjukkan pin kandidat `quarantined`, `unassigned` atau tidak bisa dipakai | "Ulangi dari tahap ini" |

Kalimat agent di P159 ditampilkan sebagai teks agent (`agentErrText`, batas `maxLogLine`).

- [ ] **Step 1: Periksa dulu.** (a) Bagaimana panel tahu "dikarantina untuk server mana" dari pembacaan master lama (pin peran dan sumber yang dipin di `mysql.status`/laporan): tulis field-nya; bila tidak dilaporkan, **berhenti dan lapor** (baris 1 dan 3 tidak bisa dibedakan). (b) Pemeriksaan "digantikan" (`P/promote.go:1147`, `P/runner.go` `Retry`): baris 1 tidak diubah. (c) Agent "perlu dimutakhirkan" sebagai kandidat promote terkirim: apakah keadaan itu tercapai (`agentOutdated`) dan apakah `mysql.promote` masih dikirim kepadanya; tulis di laporan. (d) Di mana penolakan agent atas `mysql.promote` menjadi teks pekerjaan hari ini; P159 menggantinya hanya bila kandidat terbaca bisa ditulis. (e) Pembaca `ContinueChosen`: dihapus bersama bukti saat "tidak terkirim" (D15). (f) Teks log `Karantina master lama gagal …` (`P/promote.go:813-817`) dan `sendPendingQuarantine` masih seperti yang dikatakan P181; bila tidak, P181 disesuaikan dan dilaporkan. (g) `plainEmergencyAsks` (D16a) masih `false`; bila pemilik sudah memilih "tambah kotak" dan konstanta itu `true`, P181 tidak dibangun dan dua test bertanda di Step 2 dibalik.
- [ ] **Step 2:** Test gagal, lalu implementasi:
  - `TestSentInBuiltFromReads`: tiap baris `oldMasterRead` dari pembacaan master lama (pin, sumber karantina, bendera, tidak terbaca); `Proved` dari `OpenProved`, pin master, agent 0.2.0; `Evidence` dari `OldMasterOpened`; selisih GTID dua arah (tidak terbaca → -1); `CandidatePin` dari laporan langsung: empat kata yang dikenal → kata itu; `PinError` terisi atau kata lain → ""; tanpa laporan langsung, atau `RolePin` dan `PinError` keduanya kosong → `replica` (kotak P143 lalu menawarkan tindakannya, bukan P196); agent lama → `CandidateOld`, tanpa P196.
  - `TestSentBoxSendsNothing`; `TestSentBoxTextsVerbatim` (P143 dan semua akhirannya, P145 tiga bentuk; P143w dua bentuk menurut `LockStanding` benar atau nil; P195; P196 dua bentuk menurut pin, dengan kedua kata panelnya; P197 dan P198 untuk `OnlyMasterHas` = -1). `TestSentBoxNoEvidenceSentenceInP143kAndP143u`. `TestSentBoxChooseSentenceOnlyWithAnAction` (`Pilih tindakan di bawah.` ada bila `Continue` atau `Cancel`; tidak ada di P143t dengan P143w dan di kotak apa pun dengan P196, dan di sana tidak ada tombol). `TestSentBoxInvalidSendsNothingP199` (galat P199 kata demi kata dari `SentBox` dan dari "Ulangi"; pencatat panggilan agent kosong; keadaan pekerjaan sama; tidak ada teks "digantikan").
  - `TestCancelOfferedWhilePanelLockRecordStandsButAgentReportsFalse`.
  - `TestContinueSentNeedsPasswordTokenTick`; `TestContinueSentAudited`; `TestContinueChosenNotAskedAgain`; `TestContinueSentAgentRefusesP159AndBoxAgain`.
  - `TestP159ExactlyOneTail` (empat ekor, urutan "yang pertama cocok").
  - `TestRow6UnprovedUlangiAnswersP159TailThree`: promote terencana, kandidat bisa ditulis dan tidak terbukti, master lama `read_only` ON dengan `super_read_only` OFF dan memuat 3 transaksi yang tidak ada di kandidat → halaman tanpa kotak dan tanpa tombol; "Ulangi" mengirim `mysql.promote` tanpa kata sandi; agent menolak → P159 dengan ekor ketiga kata demi kata; tidak ada perintah lain yang terkirim. Lalu master lama terbaca dengan kedua bendera ON → "Ulangi" menampilkan P143k dengan "Teruskan promote" (baris 5).
  - `TestPlainEmergencyStillOneClick` (baris 4, darurat tanpa bukti: `mysql.promote` dikirim tanpa kata sandi); `TestP181ShownBeforeUlangiBesideWritableOldMaster` (halaman pekerjaan memuat P181 kata demi kata sebelum "Ulangi" ditekan; tidak tampil di sel lain; tidak tampil bila laporan langsung menunjukkan pin kandidat `unassigned`, `quarantined` atau `PinError`, dan di sana "Ulangi" tetap satu klik dan dijawab P159; hilang saat pekerjaan berhasil). Kedua test ini yang dibalik bila `plainEmergencyAsks` menjadi benar.
  - `TestOldAgentCandidateCountsProved` (termasuk: "Ulangi" di sel P181 ditolak agent 0.2.0 → P159 ekor kedua).
  - `TestContinueUnsentCandidateWritableGoesToSentRules`: promote terencana tidak terkirim, "Teruskan promote" butir 5 ditolak agent sesudah kandidat terbuka → "Ulangi" memanggil `decideSent` (kotak P143/P143t atau kirim), bukan kotak promote tidak terkirim.
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestSentInBuiltFromReads|TestSentBox|TestCancelOfferedWhilePanelLockRecord|TestContinueSent|TestContinueChosen|TestP159|TestRow6Unproved|TestPlainEmergencyStillOneClick|TestP181|TestOldAgentCandidateCountsProved|TestContinueUnsentCandidateWritable' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Ujung ke ujung** (sesudah D17 ada; dijalankan dari D17 Step 4).
- [ ] **Step 4: Commit:** `feat(panel): stop and ask before finishing a promote beside an old master in use again`.

### Task D17: Panel: "Batalkan promote", "Kunci kembali", dan teks penolakan pemuatan (butir 3, Perilaku 6, 8; sambungan)

Rancangan butir 3, Perilaku 6, 8; U15; teks P144 (D15), P146 (D17), P167
(D46); P173, P185 (sambungan butir 3; R115/F4).

**Files:**
- Modify: `P/promote_sentbox.go`, `P/controls.go` (`Relock` `:56`), `P/promote_candidate.go` (`refuseCandidateLoad` `:65`, teks), `P/runner.go`, `internal/panel/web/handlers_promote.go`, `web/handlers_controls.go`, `web/router.go`, templat, audit
- Test: `P/promote_cancel_test.go` (baru), `P/controls_test.go`, `P/promote_candidate_test.go`, `internal/panel/e2e_5b3b_test.go`; `A/pins_test.go` (satu test ukur, Step 2 (d))

**Interfaces:**
- Consumes (D10): `mysql.holdCandidate`, `proto.HoldCandidateResult`. Consumes (D15, D16a, D16b): `decideSent` (`sentDecision.Cancel`, `NoCancel`), `SentBox`, `jobState.OldMasterOpenedAt`, `ContinueChosen`. Consumes (ada): `storeNotSent`/`failSentOver` (pencatatan "tidak terkirim"), `supersededBy`, `liveView`, `Snap.RolePin`.
- Produces:
  ```go
  // CancelSent is "Batalkan promote" of P143 and P143t. It touches the
  // candidate only: nothing is ever sent to the old master.
  func (r *Runner) CancelSent(ctx context.Context, jobID, actor string) error

  // jobState gains: CancelChosen bool `json:"cancel_chosen,omitempty"`
  // (the hold command went unanswered; nothing is concluded from it).

  // RelockRefusedError is P167: Relock on the candidate of a sent,
  // unfinished, not superseded promote that reads read_only OFF.
  type RelockRefusedError struct{ JobID string }
  ```

Aturan "Batalkan promote" (kata sandi setiap kali, diaudit), berurutan, **dalam satu permintaan**:
1. `SentBox` dibaca lagi: `decideSent(...).Cancel` harus masih benar (master lama terbaca bisa ditulis, tidak dikarantina, `PromoteLockStanding` = `false`, pin kandidat replika). Tidak → **tidak ada yang dikirim**; halaman tampil lagi menurut tabel.
2. `mysql.holdCandidate` ke agent kandidat. Ditolak (P154, P130) → teks agent, tidak ada yang berubah, kotak tetap.
3. Dijawab dengan kedua bendera ON → pekerjaan dan promosinya digagalkan, dicatat "tidak terkirim", bukti D15 dan `ContinueChosen` dihapus, log P146. Master tetap yang lama; kandidat mengikuti butir 2 (D5).
4. Tidak dijawab → `CancelChosen` disimpan dan tidak ada yang disimpulkan: `mysql.promote` pekerjaan itu tidak dikirim dan pekerjaan tidak digagalkan. Saat kandidat terbaca lagi: kedua bendera ON dan `HeldSince` tidak nol → langkah 3; masih bisa ditulis → kotak tampil lagi, dan pilihan lain di kotak menggantikan `CancelChosen`.
- **Kunci kembali** (`Relock`): pada kandidat promote terkirim, belum tuntas, **tidak digantikan**, yang terbaca `read_only` OFF → tidak mengirim apa pun, pada agent versi apa pun; jawaban P167. `read_only` ON dengan `super_read_only` OFF, atau promote yang digantikan → seperti hari ini.
- **`refuseCandidateLoad`:** teks P110 → P173. Untuk promote yang **digantikan**: bila pembacaan langsung kandidat (10 detik) menunjukkan pin `quarantined` yang terbaca, pemuatan diloloskan (agent lalu menuntut persetujuan root untuk tiap perintah; bila kandidat masih dipin mengikuti master lama, agent menolak pemuatan dari master sekarang dengan penolakan pin sumber yang ada, yang menyebut `set-source`); selain itu P185. Untuk promote yang tidak digantikan tidak ada pengecualian pin: jalannya "Ulangi" (D15 mengakhiri promote itu bila kandidat dikarantina root).
- Tidak dikerjakan: "Batalkan promote" yang juga membuka master lama; pembatalan selagi master lama tidak terbaca bisa ditulis; perintah root `cancel-promote`.

Teks dan keadaan:

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P144 (D15) | tombol `Batalkan promote: kunci lagi %s` / dialog `Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan. Master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync.` | kotak P143, P143t dengan syarat D16a | konfirmasi atau batal |
| P146 (D17) | log `Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya.` | langkah 3 | halaman replika kandidat (D5) |
| P167 (D46) | `Server ini kandidat promote %s yang belum tuntas. Menguncinya dari sini bisa berarti tidak ada server yang menerima tulisan. Buka pekerjaan promote itu; langkah berikutnya ada di sana.` | **Kunci kembali** pada kandidat promote terkirim, belum tuntas, tidak digantikan, `read_only` OFF | halaman pekerjaan promote |
| P173 (menggantikan P110) | `Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %s ditolak agar tulisan itu tidak hilang. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan; bila halaman itu menampilkan pilihan, pilih di sana.` | pemuatan pada kandidat promote terkirim, belum tuntas, tidak digantikan | "Ulangi"; kotak |
| P185 (menggantikan P111) | `Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan tidak pernah tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %s ditolak agar tulisan itu tidak hilang. Promote itu tidak bisa diulangi lagi. Bila tulisan di server itu memang hendak dibuang: bila ia masih bisa ditulis, tekan "Kunci kembali" di halaman replikanya; lalu jalankan di server itu sudo dbpanel agent set-role quarantined, ulangi %s dari panel, dan setujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu masih dipin mengikuti master lama, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, lalu ulangi.` | pemuatan pada kandidat promote terkirim yang **digantikan**, pin kandidat tidak terbaca karantina | **Kunci kembali**; root: `set-role quarantined` (pertanyaan P57; batal: `set-role replica`), lalu pemuatan dengan `approve`; `set-source <master sekarang>` bila pin sumbernya master lama |

- [ ] **Step 1: Ukur dulu U15** sebagai dua test regresi panel (agent palsu) yang tinggal; yang pertama dibalik di Step 3: `TestRelockOnWritableSentCandidateAcceptedToday` (tombol tampil dan diterima pada kandidat bisa ditulis dari promote "selesai sebagian"; dengan master lama dikarantina, sesudahnya tidak ada server yang menerima tulisan) dan `TestRelockOnHalfLockedSentCandidateAccepted` (`read_only` ON, `super_read_only` OFF → diterima; sesudahnya master lama terbuka lewat penjaga atau **Buka kunci promote**). **Yang pertama tidak terjadi:** P167 tidak diperlukan; lapor. **Yang kedua tidak terjadi:** tiga teks agent (`A/promote.go` penolakan "kunci kembali", `A/promote_lock.go` dua tempat) menyebut jalan yang tidak ada; **berhenti dan lapor**.
  `go test ./internal/panel/orchestrator/ -run 'TestRelockOn(Writable|HalfLocked)SentCandidate' -race -count=1`
- [ ] **Step 2: Periksa dulu.** (a) Fungsi yang mencatat pekerjaan "tidak terkirim" dan menggagalkan promosinya (`failSentOver`/`storeNotSent`): `CancelSent` memakainya, tidak menulis jalur kedua; pastikan sesudahnya `promote_refuse.go` tidak menolak promote baru ("promote sebelumnya belum tuntas"). (b) `Cancel` di `P/runner.go:1472-1476` (pekerjaan terkirim tidak pernah dibatalkan): `CancelSent` bukan jalur itu dan tidak melonggarkannya. (c) **Kunci kembali** pada kandidat promote yang digantikan dan bisa ditulis bekerja hari ini (`controllableReplica`) dan menulis catatan tahan (D3 aturan 2), dan `set-role quarantined` di sana diterima. Pertanyaan yang dilihat root pada kandidat (pin replika) adalah **P57** (`setRoleReplicaToQuarantined`, `internal/agent/cli.go:367-372`: "Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role replica."), bukan C2; batal itu mengembalikan server yang sama terjaganya (kedua catatan tetap, D3; ditahan lagi). **Berhenti dan lapor** bila **Kunci kembali** ditolak di keadaan itu atau `set-role quarantined` tidak diterima: P185 menyebut jalan yang tidak ada. (d) **Ukur dengan pin sungguhan** (R115/F4), test paket agent tanpa mysqld yang tinggal, `TestSupersededCandidateRootPathReachesApproval` (`A/pins_test.go`): kandidat promote **digantikan**: pin replika, pin sumber = master lama, catatan promote dan catatan tahan di berkas, sedangkan master topologi sekarang server lain. Jalankan jalan P185 kata demi kata: `set-role quarantined`; perintah pemuatan pertama **Resync ulang** yang menyebut master sekarang → catat jawabannya (yang diharapkan: penolakan pin sumber yang menyebut `sudo dbpanel agent set-source <host:port>`, `A/pins.go:236-271`); `set-source <master sekarang>` pada server karantina → catat apakah diterima dan apa pertanyaannya; perintah pemuatan lagi → gerbang ketat (`needs_local_approval`); sesudah persetujuan dan salinan, `settleRebuilt` mencocokkan sumber yang dipin (`A/pins.go:817-833`), menghapus kedua catatan dan menulis pin replika. Subtest kedua: pin sumber sudah sama dengan master sekarang (tanpa `set-source`). **Berhenti dan lapor** bila pemuatan tidak sampai ke permintaan persetujuan, `set-source` ditolak pada server karantina, atau `settleRebuilt` tidak mengakhiri karantina: P185 menyebut jalan yang tidak ada. Tulis juga langkah yang dikirim panel untuk **Resync ulang** pada baris yang ia simpan sebagai replika (laporan periksa ulang panel, kasus A, menelusuri kasus tidak-digantikan sampai berhasil).
  `go test ./internal/agent/drivers/mysql/ -run 'TestSupersededCandidateRootPathReachesApproval' -race -count=1`
- [ ] **Step 3:** Test gagal, lalu implementasi:
  - `TestCancelSentRereadsInSameRequest`: master lama tidak lagi bisa ditulis; sudah dikarantina; pin kandidat master → tidak ada yang dikirim; pin kandidat bukan replika (`unassigned`, `quarantined`, tidak terbaca) → tidak ada yang dikirim, halaman tampil dengan P196 (D16a); pin itu dari laporan langsung seperti di D16b, dan tanpa laporan langsung perintah tahan dikirim dan agent yang menolaknya bila pinnya bukan replika (P154).
  - **Review Focus 2:** `TestCancelSentNotSentWhenLockStandingAtReread`: kotak dirender dengan `PromoteLockStanding` = `false`; di antara render dan tekan, agent master melaporkan `true` (atau nil) → `mysql.holdCandidate` **tidak** terkirim, halaman tampil dengan P143w.
  - `TestCancelSentSendsNothingToOldMaster` (pencatat panggilan agent master kosong di semua cabang).
  - `TestCancelSentRefusedByAgentChangesNothing` (P154, P130); `TestCancelSentUnansweredConcludesNothing` (`CancelChosen`; `mysql.promote` tidak dikirim; pekerjaan tidak digagalkan); `TestCancelChosenFinishedWhenCandidateReadsHeld`; `TestCancelChosenReplacedByOtherChoice`.
  - `TestCancelSentRecordsNotSentAndLogsP146`: pekerjaan gagal, promosi gagal, bukti dan `ContinueChosen` hilang, promote baru di topologi itu tidak ditolak, `refuseCandidateLoad` nil.
  - `TestCancelSentNeedsPasswordAndToken`; `TestCancelSentAudited`.
  - `TestRelockWritableSentCandidateP167` (balik U15 pertama; agent 0.2.0 juga); `TestRelockHalfLockedOrSupersededAsToday`.
  - `TestCandidateLoadTexts`: P173, P185 kata demi kata (P185 memuat kalimat `set-source`); `TestSupersededCandidateLoadPassesWhenPinQuarantined` (pembacaan langsung; pin replika, tidak terbaca, agent terputus → P185); `TestUnsupersededCandidateLoadNoPinException`.
  - Tambahan D0b tetap hijau: `TestCandidateLoadRefusedWhilePromoteUnfinished` (sub-kasus `PastPoint`).
  `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestCancelSent|TestCancelChosen|TestRelock(WritableSentCandidate|HalfLockedOrSuperseded)|TestCandidateLoad|TestSupersededCandidateLoad|TestUnsupersededCandidateLoad' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Ujung ke ujung** (`internal/panel/e2e_5b3b_test.go`; tiap test dengan polanya sendiri, `-count=1 -timeout 9m`):
  - `TestE2ESilentContinuationStopsAndAsks` (keadaan bermasalah 2): promote terencana, mysqld kandidat dimatikan sesudah terbuka, `unlock-master` di master, tulis ke master, kandidat dinyalakan, "Ulangi" → P143; "Batalkan promote" ditawarkan saat itu juga, sebelum tenggat kunci lewat → master tetap, kandidat "Ditahan", tepat satu server bisa ditulis. Subtest: master dibuka lewat SQL tangan selagi berkas kunci berdiri → P143w, lalu master terkunci lagi. Subtest: "Teruskan promote" → promote tuntas.
  - `TestE2EUnprovedOpeningFinishes` (keadaan bermasalah 1): agent kandidat dihentikan di titik uji sesudah pernyataan pembuka dan sebelum tanda "terbuka"; jam agent dimajukan dua jam; kandidat dinyalakan; penjaga master lama mengkarantina servernya; "Ulangi" → tanpa kotak, promote tuntas, tepat satu server bisa ditulis. Subtest: agent master dimatikan sebelum "Ulangi".
  - **Sambungan (b), Review Focus 1:** `TestE2ECancelThenDiscardUnderRootApproval`: sesudah "Batalkan promote" di test pertama, **Resync ulang** kandidat dari panel → ditolak agent dengan P183 (D4); `set-role quarantined` di kandidat (CLI agent di rig; pertanyaannya P57) → halaman replika kandidat memuat P188 kata demi kata dan tidak berkata "Ditahan" (D5; R117/R2), lalu **batal** dengan `set-role replica` → kedua catatan masih ada, baris kandidat "Ditahan" lagi, **Resync ulang** dijawab P183 lagi dan **Lepas replika** dengan pilihan hentikan replikasi ditolak agent di `mysql.resetReplica` (P183 dengan nama perintah itu; baris tetap, R117/R1); `set-role quarantined` lagi, **Resync ulang** → menunggu persetujuan; `approve` → salinan selesai, kandidat replika biasa tanpa catatan tahan, tanpa catatan promote; transaksi sendirinya tidak ada lagi; promote terencana baru ke kandidat itu diterima.
  - **Sambungan (S-1):** `TestE2ERootQuarantinesOpenedCandidate`: promote darurat terkirim, agent kandidat dimatikan sesudah terbuka, master lama dinyalakan lagi bisa ditulis, agent kandidat dinyalakan; halaman pekerjaan memuat P181; `set-role quarantined` di kandidat; "Ulangi" → P186 bentuk karantina, pekerjaan gagal "tidak terkirim"; **Resync ulang** + `approve` berhasil; tepat satu server bisa ditulis sepanjang jalan sesudah `set-role quarantined`.
- [ ] **Step 5: Commit:** `feat(panel): cancel a sent promote by locking and holding its candidate`.

### Task D18: Agent: persetujuan bangun ulang yang sudah dipakai; permintaan akhiri bernama (butir 4, Perilaku 1, 3)

Rancangan butir 4, Perilaku 1, 3, 5; U7. Perilaku 2 sudah dibangun Task 24
(`endApprovalIfSame`, `A/snapshot.go:261`).

**Files:**
- Create: `A/rebuild_used.go`, `A/rebuild_used_test.go`
- Modify: `A/strict.go` (`strictGate` `:126`, `logApprovalUse` `:175`, `endRebuildApproval` `:209`), `A/driver.go` (`Register` `:215`), `A/rebuild_approval.go`, `A/snapshot.go` (`approvalID` `:233`), `internal/proto/mysql.go`
- Test: `A/rebuild_used_test.go`, `A/strict_test.go`

**Interfaces:**
- Consumes (ada): `approvalID`/`idOfApproval` (`Source|Approved` dalam RFC3339Nano), `Pins.ReadRebuildApproval`, `Pins.ClearRebuild`, `endApprovalIfSame`.
- Produces:
  ```go
  // RebuildUsedFile holds the id of the approval a protected command
  // already passed under; a file of its own: approve may be writing the
  // approval file.
  const RebuildUsedFile = "rebuild-approval-used"
  // MarkRebuildApprovalUsed writes id once (synced); a second call with
  // the same id writes nothing.
  func (p *Pins) MarkRebuildApprovalUsed(id string) error
  func (p *Pins) ReadRebuildApprovalUsed() (id string, ok bool, err error)
  // dropUsedApprovalAtStart removes the approval whose id equals the
  // used mark, with its request and the mark; a mark without a matching
  // approval is removed alone.
  func (p *Pins) dropUsedApprovalAtStart() (dropped bool, err error)

  // proto
  type EndRebuildApprovalParams struct {
      ApprovalID string `json:"approval_id,omitempty"`
  }
  // proto.RebuildApprovalResult gains:
  //   ApprovalID string `json:"approval_id,omitempty"`
  ```

Aturan:
- Perintah terlindung **pertama** yang lolos `strictGate` di bawah sebuah persetujuan mencatat id-nya (`MarkRebuildApprovalUsed`); gagal mencatat → perintah itu ditolak. Berkas persetujuan root tidak disentuh.
- Saat agent menyala: persetujuan yang id-nya sama dengan tanda "dipakai" dihapus bersama permintaannya. Yang belum dipakai, dan yang id-nya lain, tetap.
- `mysql.rebuildApproval` menjawab `ApprovalID` persetujuan yang ada.
- `mysql.endRebuildApproval` dengan `ApprovalID`: hanya menghapus persetujuan ber-id sama; menjawab "berakhir" juga bila yang ada sekarang persetujuan lain atau tidak ada. Tanpa field (panel 0.2.0): seperti sekarang.
- Tidak dikerjakan: satu persetujuan untuk satu pekerjaan salin (pendekatan (c)).

- [ ] **Step 1: Ukur dulu U7** (baca kode, lalu satu test unit yang tinggal): apakah pekerjaan salin (`mysql.dumpFrom`, `mysql.cloneFrom`) memeriksa lagi persetujuan selagi berjalan (`grep -n 'strictGate\|ReadRebuildApproval' A/*.go`). `TestCopyJobDoesNotRecheckApprovalMidRun` menegaskan jawabannya. **Bila ya:** tulis di laporan; D19 lalu membayar utang baru sesudah pekerjaan agent itu berakhir (aturannya sudah ditulis di D19).
- [ ] **Step 2: Periksa dulu.** (a) `SetRole` dan `approve batal` memanggil `ClearRebuild`: tanda "dipakai" ikut dihapus di sana. (b) Pekerjaan agent tidak bertahan melewati restart agent (dasar aturan "saat menyala"): tunjuk kodenya di laporan.
- [ ] **Step 3:** Test gagal, lalu implementasi: `TestUsedMarkWrittenOnceInOwnFile`; `TestUsedMarkWriteFailureRefusesCommand`; `TestStartDropsUsedApproval`; `TestStartKeepsUnusedApproval`; `TestStartKeepsApprovalWithOtherID`; `TestEndApprovalNamedOnlySameID` (lain atau tidak ada → "berakhir", tidak ada yang dihapus); `TestEndApprovalWithoutFieldAsToday`; `TestRebuildApprovalAnswersID`; `TestCopyEndingDoesNotDropNewerApproval` (regresi Task 24).
  `go test ./internal/agent/drivers/mysql/ ./internal/proto/ -run 'TestUsedMark|TestStart(Drops|Keeps)|TestEndApproval|TestRebuildApprovalAnswersID|TestCopyEndingDoesNotDrop|TestCopyJobDoesNotRecheck' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 4: Commit:** `fix(agent): drop a used rebuild approval at start; end only the approval named`.

### Task D19: Panel: utang "akhiri persetujuan" (butir 4, Perilaku 3, 4, 5)

Rancangan butir 4, Perilaku 3, 4, 5; teks P147 (D25), P164 (D43).

**Files:**
- Modify: `P/approval.go` (`requireRebuildApproval` `:114`, `endRebuildApproval` `:327`, `endApprovalAfter` `:353`), `P/runner.go` (jalur restart panel yang menggagalkan pekerjaan terpotong; `Retry`), `P/create_replica.go` (bangun ulang baru master lama), tempat agent tersambung (`Runner` pada `Hub` connect)
- Test: `P/approval_debt_test.go` (baru), `internal/panel/e2e_5b3b_test.go`

**Interfaces:**
- Consumes (D18): `proto.EndRebuildApprovalParams`, `RebuildApprovalResult.ApprovalID`. Consumes (ada): T21, T21b, P14 (teks yang ada, dipakai apa adanya), `agentOutdated`.
- Produces:
  ```go
  // jobState gains:
  //   ApprovalID      string `json:"approval_id,omitempty"`       // read when the attempt starts to use it
  //   ApprovalEndDebt bool   `json:"approval_end_debt,omitempty"` // "end the approval" is still owed
  // payApprovalDebt sends the named end request for jobID's server; it
  // clears the debt on "ended" (logging T21, or P14 on a canceled job)
  // and on an agent that does not know the request (T21b, as today).
  func (r *Runner) payApprovalDebt(ctx context.Context, jobID string) (paid bool, err error)
  ```

Aturan:
- Saat percobaan mulai memakai persetujuan, panel membaca `ApprovalID` dari agent dan menyimpannya di pekerjaan. Permintaan akhiri membawa id itu.
- Utang dicatat: saat panel menyala lagi dan menggagalkan bangun ulang master lama yang terpotong (log P147); dan setiap kali permintaan akhiri tidak dijawab "berakhir" (log T21b seperti hari ini).
- Utang dibayar pada yang pertama terjadi: agent itu tersambung; "Ulangi" pekerjaan itu; bangun ulang baru server itu. Selama belum terbayar, dua yang terakhir **tidak mengirim perintah terlindung** dan dijawab P164. Terbayar → T21 (P14 pada pekerjaan yang dibatalkan).
- Bila U7 menemukan pekerjaan salin memeriksa lagi persetujuan: utang dibayar baru sesudah pekerjaan agent itu berakhir.
- Versi campuran: agent 0.2.0 tidak mengenal permintaan → T21b, utang dihapus.

| Id | Teks | Keadaan | Jalan keluar yang disebut |
|---|---|---|---|
| P147 (D25) | log `Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri persetujuan root begitu agent itu tersambung.` | panel menyala lagi, bangun ulang master lama terpotong | tidak ada (panel membayar sendiri) |
| P164 (D43) | `Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di %s (%s), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung.` diikuti T21b | "Ulangi" atau bangun ulang baru selagi utang belum terbayar | coba lagi sesudah agent tersambung; T21b menyebut `approve batal` |

- [ ] **Step 1: Periksa dulu.** (a) Jalur restart di `P/runner.go` yang menggagalkan pekerjaan terpotong: hanya bangun ulang **master lama** (server karantina) yang mendapat utang. (b) T21b kata demi kata dan tempatnya; P164 menyusunnya, tidak menyalinnya. (c) Hook "agent tersambung" yang ada (dipakai `sendPendingQuarantine`): utang dibayar di sana tanpa menahan sambungan.
- [ ] **Step 2:** Test gagal, lalu implementasi: `TestRestartMidRebuildRecordsDebtAndLogsP147`; `TestDebtPaidOnAgentConnect`; `TestDebtPaidOnRetry`; `TestDebtPaidOnNewRebuild`; `TestRetryWithDebtSendsNoProtectedCommandP164` (teks utuh dengan T21b); `TestNewApprovalBeforeDebtPaidSurvives` (id lain → agent menjawab "berakhir", persetujuan baru tetap); `TestDebtClearedOnOldAgent`; `TestEndRequestCarriesStoredID`.
  `go test ./internal/panel/orchestrator/ -run 'TestRestartMidRebuild|TestDebt|TestRetryWithDebt|TestNewApprovalBeforeDebt|TestEndRequestCarriesStoredID' -race -count=1 -timeout 10m` → FAIL; implementasi; → PASS.
- [ ] **Step 3: Ujung ke ujung.** `TestE2EPanelRestartMidCopyNeedsNewApproval`: panel dimatikan di tengah salinan → dinyalakan → "Ulangi" berhenti di "menunggu persetujuan" dengan kode baru.
  `go test ./internal/panel/ -run 'TestE2EPanelRestartMidCopyNeedsNewApproval' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4: Commit:** `fix(panel): owe and pay the end of a rebuild approval after a restart`.

### Task D20: README, Panduan dan daftar teks pemilik (terakhir)

Satu putaran untuk setiap teks yang diubah gelombang perbaikan (P103 sampai
P122) dan task D0a-1 sampai D19. Tidak ada kode produk. D2 sudah mengganti
kalimat kunci start README dan R-201 spek; task ini tidak mengulangnya.

**Files:**
- Modify: `README.md`, `internal/panel/web/templates/panduan.html`, bagian "Teks baru untuk dibaca pemilik" di rencana ini
- Test: test prosa yang ada untuk README dan Panduan (cari `README.md` dan `panduan.html` di `*_test.go`); `internal/panel/web/` test Panduan

Aturan:
- **Cari teksnya, bukan nomor barisnya.** Nomor baris di bawah diukur peninjau di `b4b2fe2` dan bergeser.
- Setiap kutipan teks panel atau agent di README dan Panduan harus sama kata demi kata dengan konstanta di kode; di mana test prosa sudah menegakkannya, tambahkan kutipan baru ke test itu.
- Tidak ada janji baru: README hanya mengatakan apa yang dilakukan kode sesudah D0a-1 sampai D19.

Bagian yang disentuh:

| Bagian README / Panduan | Sebab | Isi baru |
|---|---|---|
| `README.md:1796-1800`, `:1932` ("di halaman server kandidat") | P45 → P120 | kutipan P120 |
| `README.md:393` | P74 → P121 | kutipan P121 |
| `README.md:362-364` (T28) | P70 → P122 | periksa urutan terhadap P122 |
| `README.md:1739-1742` (T12c), `:1746-1752` (T15b) | varian P113/P112 (terkirim), P115/P114 (digantikan); P166 di keadaan kotak (D11) | ketiga keadaan disebut |
| dekat `README.md:1752` ("Jangan Resync kandidat …") | P110 → P173, P111 → P185 (D17); "Lepas database" tanpa hapus data kini juga ditolak (D0b) | kutipan P173, P185; jalan root P185 |
| `README.md:1455` | P88; penolakan lain berakhir P119 | sebut P119 |
| `README.md:1908-1922` (P61, P86, P87) | P61 → P180 (D0b); P6 bisa menjawab Hapus server dan Lepas replika | kutipan P180 |
| `README.md:4045`, `panduan.html:98` (baris G10a) | kini tampil juga tanpa laporan | satu kalimat |
| `panduan.html:68`; `README.md:1675`, `:3906`, `:3913` ("pakai Buka kunci promote") | catatan terkirim: P117/P118; pekerjaan aktif: P179 (D0b); keadaan kotak: P149 (D11) | tiga keadaan itu |
| README, `unlock-master` (dekat `:957-960`) dan langkah tangan 4 "Ulangi promote" | P103, P104 (gelombang); P105 dihapus, P106 → P177, P174 sampai P176 (D0a-2) | `unlock-master` pada server bukan master hanya menghapus kunci lama sesudah bertanya; perubahan peran tidak menghapus kunci promote |
| README "Ulangi promote", keadaan 2 (`kandidat sudah bisa ditulis: promote diteruskan sampai selesai`, dekat `:1781`) | butir 3, Perilaku 9 | kalimat itu diikuti: `Pengecualian: bila master lama terbaca bisa ditulis, atau terbukti dibuka lagi sesudah perintah promote dikirim, panel berhenti dan menampilkan kotak pilihan.` |
| README, paragraf `Bila langkah 4 dijalankan selagi host kandidat mati, lalu host itu menyala lagi` (dekat `:1873-1880`) | butir 3, Perilaku 9 | akhir paragraf ("Jangan tekan Ulangi … hubungi administrator MySQL") diganti: `Jangan arahkan aplikasi ke server itu. Nyalakan agent-nya, pastikan agent master lama tersambung ke panel, lalu tekan "Ulangi dari tahap ini": panel tidak meneruskan sendiri dan menampilkan kotak pilihan. "Batalkan promote" mengunci lagi server itu tanpa menghapus data.` |
| README "Batas yang belum tertutup" | P111 → P185; sel tanpa tombol (R114 butir 5, pertanyaan untuk pemilik); keadaan sisa Task 23 | menurut jawaban pemilik; selama belum dijawab: seperti rancangan, dengan P181 |
| README, bagian replika (status) dan Panduan | butir 2: "Ditahan sesudah promote batal", empat kalimat jalan keluar P134a/b/c/k, **Start replika** berbukti; membuang tulisan server yang ditahan lewat root (P183; pertanyaan P57 dan batalnya); replika pemegang catatan promote yang terkunci ditahan agent apa pun keadaan replikasinya, dan **Lepas replika** dengan pilihan hentikan replikasi di sana ditolak agent (di `mysql.resetReplica`; D5); server yang ditahan lalu dipin karantina oleh root (P188); penolakan perintah lain pada server yang ditahan (P187) | bagian baru pendek |
| README, catatan pembaruan versi (cari "pembaruan"/"upgrade"; bila tidak ada, di bagian replika di baris atas) | harga B3 (R117/N7) | satu kalimat: sesudah agent diperbarui, tiap replika terkunci yang masih menyimpan catatan promote lama dihentikan replikasinya dalam satu putaran penjaga dan tampil "Ditahan sesudah promote batal"; jalan keluarnya **Start replika** di halaman replikanya, yang melepasnya bila server itu tidak memuat apa pun di luar masternya |
| README, promote ("Bila promote gagal"), bagian replika dan "Batas yang belum tertutup" (kalimat `persisted_globals_load=OFF`, dekat `README.md:5168`) | D0c | selama server memegang catatan promote atau catatan tahan, agent menyimpan `skip_replica_start` di MySQL-nya, jadi replikasinya tidak berjalan sendiri sesudah MySQL atau host menyala ulang; agent melepasnya sendiri sesudah catatan hilang (pada server berpin master: sesudah kanal replikasinya tidak ada). Bila nilai itu tertinggal (agent dicopot selagi nilai itu tersimpan, atau berkas pengamannya di direktori pin hilang), replika itu "Berhenti" **sesudah tiap kali MySQL menyala ulang**, dan **Start replika** menjalankannya lagi tiap kali, sampai `RESET PERSIST skip_replica_start` dijalankan dengan tangan. `skip_replica_start` yang disimpan operator sendiri sebelum agent memasangnya tidak disentuh; yang disimpan operator sesudahnya ikut terhapus saat agent melepas. Kutipan P190 dan P191. Batas baru: promote ditolak sebelum tulis dibuka (P190) pada server yang akun MySQL agent-nya tidak punya hak `SYSTEM_VARIABLES_ADMIN` dan `PERSIST_RO_VARIABLES_ADMIN`, atau yang memakai `persisted_globals_load=OFF`. Yang bisa mengalaminya: MySQL yang sudah ada sebelum dbpanel dan disambungkan lewat "Hubungkan MySQL" dengan akun buatan tangan yang haknya tidak lengkap, dan server yang operatornya memasang `persisted_globals_load=OFF`. **MySQL yang dipasang dbpanel tidak terkena.** Halaman server menampilkan GRANT yang kurang: lengkapi sebelum promote dibutuhkan, karena pada promote darurat tidak ada server yang bisa ditulis sampai hak itu diberi; cara memberinya pada replika yang terkunci ada di ekor P190 (empat pernyataan, oleh administrator MySQL; tidak ada perintah dbpanel untuk itu di luar server karantina). Pengaman ini **hanya diukur pada MySQL 8.0.46**; agent menerima 8.0.26 ke atas, 8.4 dan 9, dan pada seri lain penolakan yang tidak terduga berakhir di P190. `mysql.restart` dari panel ditolak pada pemegang catatan promote berpin replika atau unassigned; pada server berpin master tidak |
| README, promote terencana | butir 5: kotak P149, "Buka master", "Teruskan promote"; butir 1: P130 sampai P133 di "Bila promote gagal" | bagian baru pendek |
| README, bangun ulang master lama | butir 4: P147, P164; satu `approve` lagi sesudah panel atau agent restart | dua kalimat |
| README "Ulangi promote" | butir 3: tabel enam baris dalam kata operator; P181; P186 (dua bentuk); P196 (kotak tanpa tindakan selagi pin kandidat bukan replika, dengan langkah berikutnya); **Kunci kembali** pada kandidat promote (P167). Di baris P181: dengan agent kandidat versi lama (0.2.0) "Ulangi" yang disebut P181 bisa ditolak agent itu, dan jawabannya P159 berekor "perbarui agent". Keadaan sesudah host kandidat reboot ditulis menurut ukuran D3 Step 1 (c) | bagian diganti |

- [ ] **Step 1: Periksa dulu.** Untuk tiap baris tabel: temukan teksnya (`grep -n`), tulis nomor baris sekarang di laporan. **Berhenti dan lapor** bila kalimat yang diganti di dua baris Perilaku 9 tidak ditemukan. Kumpulkan dari laporan D0a-1 sampai D19 setiap teks yang berubah dari draf ini (aturan berhenti yang terpicu, ruling R114 dan R115, jawaban pemilik atas R114 butir 5).
- [ ] **Step 2:** Tulis perubahan README dan Panduan. Jalankan test prosa: `go test ./internal/panel/web/ ./internal/panel/... -run 'TestReadme|TestPanduan|TestGuide|Prose' -race -count=1` (sesuaikan pola dengan nama test yang ada; tulis polanya di laporan).
- [ ] **Step 3:** Perbarui bagian "Teks baru untuk dibaca pemilik" rencana dengan teks **seperti di kode** (`grep` tiap id), termasuk P234 sampai P239 (D5 Step 4 sampai 6), N4 dan N5 laporan periksa ulang panel dan catatan pertanyaan `set-role quarantined` (P57 pada kandidat; C2 dari unassigned) dari D17 Step 2 (c).
- [ ] **Step 4: Commit:** `docs: README and guide for the fix wave's and the addendum's texts`.

### Review Focus

Lima kegagalan yang paling mungkin mengenai operator dan tidak akan terlihat
dari test tiap task sendiri. Masing-masing dipaku satu test di task
pemiliknya.

1. **Teks menyebut tombol yang lalu ditolak penjaga lain** (server yang
   ditahan atau kandidat yang dibatalkan: "Resync ulang" melawan catatan
   promote agent dan penolakan pemuatan panel). D4:
   `TestHeldExitNamedByTextsWorks`; D17, ujung ke ujung:
   `TestE2ECancelThenDiscardUnderRootApproval`.
2. **"Batalkan promote" berpapasan dengan penjaga master lama yang mengunci
   lagi** (akhir tanpa server yang menerima tulisan). D17:
   `TestCancelSentNotSentWhenLockStandingAtReread`.
3. **Sambungan pemegang tanda kembali ke kumpulan dan tanda tetap dipegang**
   (promote berikutnya ditolak P130 selamanya, atau pernyataan pembuka
   terkirim lewat sesi lain). D7: `TestSignMeasurements`, U3 (i) dan (ii).
4. **Promote darurat ke server yang ditahan: replika lain didaftarkan di
   antara tampilan dialog dan pengiriman.** D6:
   `TestEmergencyHeldRecheckedAtSend`.
5. **Start yang melewati kunci terjadi selagi agent mati**; alasan "belum
   terjamin" harus tetap berdiri saat agent menyala. D2:
   `TestBypassReasonAfterAgentDownStartStillStands`.

Di luar lima itu, untuk peninjau: perubahan peran di tengah promote (D0a-2,
`TestOldMasterRelockedAfterRoleRoundTrip`); jalur root pada kandidat yang
sudah terbuka (D17, `TestE2ERootQuarantinesOpenedCandidate`); urutan baca
tanda sebelum bendera (D7, `TestPeerSignReadBeforeFlags`); catatan promote yang tetap menjaga
sesudah `set-role quarantined` lalu `set-role replica` (D13a,
`TestQuarantineThenReplicaKeepsGuard`); `mysql.releaseRole` pada pemegang
catatan promote (D3, `TestReleaseRoleRefusedWhilePromoteRecord`).

### Teks baru untuk dibaca pemilik

Teks rancangan (sudah disetujui bersama rancangan; hanya id-nya berganti):
P130 sampai P170, kata demi kata di tabel tiap task; padanan id lama di
"Penomoran teks". Teks berikut **bukan dari rancangan**:

- P171, tidak ada di spek (agent, Task D4; R114 butir 2): `set GTID server ini atau master %s kosong atau tidak memuat GTID, jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: "Resync ulang" di halaman replika ini`
- P172, tidak ada di spek (panel, Task D12; R114 butir 3): `Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini.`
- P173, menggantikan P110 (panel, Task D17): `Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %s ditolak agar tulisan itu tidak hilang. Buka pekerjaan itu dan tekan "Ulangi dari tahap ini" sampai pekerjaan itu berhasil atau digagalkan; bila halaman itu menampilkan pilihan, pilih di sana.`
- P174, P175, P176, tidak ada di spek (CLI agent `unlock-master` pada server bukan master, Task D0a-2): di tabel D0a-2.
- P177, menggantikan P106 (agent, Task D0a-2): di tabel D0a-2.
- P178, sementara, diganti P158 oleh D13b (agent, Task D0a-1): di tabel D0a-1.
- P179, tidak ada di spek (peringatan `master_locked`, Task D0b): di tabel D0b.
- P180, menggantikan P61 (panel, Task D0b): di tabel D0b.
- P181, tidak ada di spek (halaman pekerjaan, Task D16b; R114 butir 6): di tabel D16b.
- P182, menggantikan P107 tanpa catatan tahan (agent, Task D13a; diubah R115/B3: anak kalimat "bila pekerjaan itu sudah berakhir atau digantikan, di halaman replika ini"): di tabel D13a.
- P183, menggantikan P107 pada server yang ditahan (agent, Task D4; R114 butir 1 (b)): di tabel D4.
- P184, menggantikan P108 (agent, Task D13a): di tabel D13a.
- P185, menggantikan P111 (panel, Task D17; R114 butir 5; diubah R115/F4: kalimat `set-source`): di tabel D17.
- P186, tidak ada di spek, dua bentuk (panel, Task D15; diubah R115/B3 dan N4: "Master yang terdaftar tetap", kepala yang menyebut apa yang dilaporkan agent, bentuk kedua untuk pin karantina): di tabel D15.
- P187, tidak ada di spek (agent, Task D4; R115/F1): `replikasi server ini ditahan sesudah promote yang dibatalkan; perintah %s tidak dijalankan. Jalan keluarnya ada di halaman replika ini di panel`
- P188, tidak ada di spek (halaman replika, Task D5; R117/R2): `Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk membuang isinya dan menyalinnya ulang dari master: "Resync ulang" di halaman ini, disetujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak "Resync ulang" karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali "Ditahan sesudah promote batal".`
- P190, tidak ada di spek (agent, Task D0c; ekor ditulis ulang R124/F3, dan lima sebab yang mengisi `%s` ada di D0c aturan 2): `pengaman agar replikasi server ini tidak berjalan sendiri saat MySQL dinyalakan ulang (skip_replica_start) tidak bisa dipasang: %s; tulis belum dibuka. Jalankan promote lagi. Bila tetap gagal, sebabnya diperbaiki di server ini, bukan dari panel. Bila sebabnya hak akses yang kurang (MySQL menjawab "Access denied"): akun MySQL yang dipakai agent butuh hak SYSTEM_VARIABLES_ADMIN dan PERSIST_RO_VARIABLES_ADMIN; pernyataan GRANT untuk hak yang dilaporkan kurang, dengan nama akunnya, ada di halaman server ini di panel (klik Segarkan dulu). Pada server yang terkunci baca-saja, administrator MySQL menjalankan GRANT itu di server ini sebagai root MySQL, dalam satu sesi dan tanpa masuk log biner: SET SESSION sql_log_bin = 0; SET GLOBAL super_read_only = OFF; pernyataan GRANT itu; SET GLOBAL super_read_only = ON. Bila sebabnya persisted_globals_load=OFF: hapus pengaturan itu dari konfigurasi MySQL server ini, lalu restart MySQL di server ini. Sesudah itu jalankan promote lagi`
- P191, tidak ada di spek (agent, log pekerjaan, Task D0c; waktu ditambahkan R124/F5, dicetak juga bila penjaga yang lebih dulu menghentikan replikasi itu): `replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO: %s, SQL: %s, pada %s), biasanya karena MySQL dinyalakan ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan yang masuk ke master lama %s sesudah promote ini dimulai. Promote diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta administrator MySQL membandingkan isinya dengan master lama itu`
- P195, P196 (dua bentuk), P197, P198, P199, tidak ada di spek (panel, kotak promote terkirim, Task D16a dan D16b; sel tabel Perilaku 4 yang tidak dijawab rancangan): di tabel D16b. Juga di sana, bukan teks baru: `Pilih tindakan di bawah.` hanya tampil bila kotaknya menawarkan tindakan.
- Kalimat README di D2 dan D20 (dua kalimat Perilaku 9).
- Dihapus: P105.
- Untuk dilihat, tidak diubah task mana pun: pertanyaan `set-role quarantined` yang ditemui root di kandidat (P183, P185, P186 bentuk karantina) adalah **P57** ("Peran karantina biasanya hanya untuk master lama. Untuk membatalkan: sudo dbpanel agent set-role replica."); sesudah task D batal itu benar (server kembali ditahan dan terjaga), tetapi kalimat pertamanya tidak menyebut keadaan kandidat. Dari unassigned pertanyaannya C2, yang petunjuk batalnya (`set-role master`, lalu `unlock-master`) tidak cocok untuk bekas kandidat: `set-role master` di sana menghapus catatan promote dan catatan tahan (D3 aturan 5), dan root ditanya sekali lagi oleh C5. Tepi yang sama (R117/N5; hanya tercapai lewat `set-role unassigned` root; dibiarkan): pada server unassigned yang membawa catatan promote tanpa catatan tahan, P182 menunjuk "halaman replika ini", yang belum tentu ada di panel. P116 diikuti T14t (N4 laporan periksa ulang panel); P122 diikuti T28 (N5 laporan itu).

### Tidak dikerjakan

Dari "Ditunda ke rencana berikutnya" rancangan, tidak ada di task mana pun:

- Perintah root `cancel-promote` di kandidat; cap batal dan protokol "cap
  yang diusulkan".
- "Batalkan promote" yang juga membuka master lama; pembatalan selagi master
  lama tidak terbaca panel.
- Keluarga teks D18 rancangan (pengganti T14t dan T14u): T14t dan T14u tetap
  kata demi kata.
- Membatalkan promote yang sudah selesai di sisi kandidat; kata sandi pada
  **Kunci kembali**.
- Pengurangan pekerjaan operator yang diminta R48, R50, R51.
- Butir 6 bentuk penuh (catatan start dari proses MySQL; U17, U18 sebagai
  gerbang rilis); syarat tambahan Perilaku 2 butir 6 (`MYSQL_HOME` di
  lingkungan agent); dua pembaca lain `--print-defaults`; perubahan arti
  peringatan "belum terjamin".
- Butir 1: margin kunci lebih panjang; pernyataan pembuka yang memeriksa jam;
  tanda untuk perintah root.
- Butir 4: satu persetujuan untuk satu pekerjaan salin.
- Butir 5: pembaruan kunci untuk kandidat yang sama; perubahan `textOwnAdmin`.

Dari laporan periksa ulang gelombang perbaikan, tidak dikerjakan: Kecil N-5,
N-7, N-8 (agent) dan N3, N4, N5, N6 (panel); butir "LEFT" yang dinilai dapat
diterima di kedua laporan.

### Periksa diri

Diulang sesudah koreksi R114, R115 dan R117, sesudah D0c ditambahkan, dan sesudah koreksi R124 atas D0c.

- Cakupan rancangan: butir 6 → D1, D2; butir 2 → D3 sampai D6; butir 1 → D7
  sampai D9; butir 5 → D10 sampai D12; butir 3 → D13a, D13b, D14, D15, D16a,
  D16b, D17; butir 4 → D18, D19. Tiap U: U19 (D1, D2), U5 (D3), U11 (D4), U14
  (D6), U1 sampai U4 (D7), U9 (D11), U10 (D12), U13 (D13b), U16 (D14), U12
  (D15), U15 (D17), U7 (D18). U17 dan U18 ditunda bersama butir 6 bentuk
  penuh.
- Temuan periksa ulang gelombang perbaikan: N-1 → D0a-1 dan D0b; N-3 →
  D0a-1; N-2, N-6 → D0a-2; P4, P61, N2 → D0b; S-1, N-4, T13, lolos "sudah
  berakhir" → sambungan butir 3 (D3, D4, D13a, D15, D17).
- Temuan pemeriksaan rencana: B1 → D3 aturan 6 dan test-nya; B2 → D3 aturan
  5, D4 (karantina dan master tidak terkena), D13a
  (`TestQuarantineThenReplicaKeepsGuard`), D17 Step 2 (c) dan e2e; B3 → D3
  aturan 4 dan Step 1 (c), "Sambungan butir 3", P182, P186; F1 → P187 (D4);
  F2 → D12 (`unsentBoxHolds`), D15 aturan teks "sudah berakhir"; F3 → D13b
  Step 1; F4 → D17 Step 2 (c), (d), P185; F5 → D0a-1/D0a-2, D13a/D13b,
  D16a/D16b. Catatan N1 → D0a-2 (kalimat harga, jalur (f), test); N2 → test
  dipindah ke D16b; N3 → langkah terakhir D0a-1 dan D0b; N4 → P186; N5 → D16b
  dan baris README D20; N6 → pertanyaan untuk pemilik; N8 → P57 (D4, D17,
  daftar teks pemilik).
- Temuan periksa ulang rencana (R117): R1 → D5 (aturan dan test **Lepas
  replika**), D3 aturan 6 (kalimat harga) dan Step 2 (c), "Bacaan" B1; R2 →
  D4 (kalimat pin karantina dan test), D5 (P188, `HeldView.Quarantined`),
  "Sambungan" (b); R3 → D3 aturan 4 (urutan baca dan tulis,
  `WriteFoundHold`, `recMu`, `promoteRequestsSeen`), Step 2 (f),
  `TestFoundHoldNotAcrossPromote`, D13a (tanda); R4 → D3 Step 1 (c)(iii)
  dan "Sambungan" (reboot). Catatan: N1 → **tidak** diubah di sini (D0a-1
  sedang dibangun; pengendali meneruskannya ke pelaksananya); N2 → aturan 4
  urutan (2); N3 → D5 (semua pengirim `mysql.startReplica`, lebih luas
  daripada dua pengirim yang disebut catatan itu); N4 → butir di bawah; N5 →
  daftar teks pemilik; N6 → komentar di D5; N7 → baris D20.
- Jangan merilis build yang dipotong di antara task berikut (R117/N4): di
  antara D3 dan D13b teks sementara P178 masih berkata "kunci kembali …
  lalu ulangi promote", padahal sesudah D3 kunci kembali itu menulis catatan
  tahan dan promote terencana berikutnya menjawab P135; di antara D5 dan D17
  **Resync ulang** yang disebut P188 masih bisa dijawab P111 pada kandidat
  promote yang digantikan.
- Temuan pelaksana D0a-1 (MySQL pemegang catatan promote yang menyala
  ulang) → D0c: `mysql.restart` di `promotingGuarded` (pin replika dan
  unassigned); `skip_replica_start` tersimpan selama catatan promote ada
  (gerbang pembukaan, penjaga, P190, P191); D3 aturan 10 (catatan tahan) dan
  Step 1 (c)(iii); "Sambungan" (butir MySQL menyala ulang); D4
  `TestHeldRealMysqld`; baris D20. Yang tersisa dan dikatakan di D0c:
  kandidat yang dibuka sebelum agent diperbarui dan MySQL-nya menyala ulang
  sebelum putaran penjaga pertama.
- Pemeriksaan D0c (R124) → **B1:** catatan promote menolak `mysql.restart`
  hanya pada pin replika dan unassigned, tidak pada pin master (keputusan 1,
  aturan 1, baris P107, `TestRestartOnMasterNotRefusedByPromoteRecord`).
  **F1:** pada pin master nilai tersimpan dilepas hanya sesudah MySQL
  menjawab tidak ada kanal (D0c aturan 4a, D3 aturan 10 dan testnya).
  **F2:** satu kunci `replicaStartMu` dengan pembacaan ulang di dalamnya;
  tidak ada catatan "sudah dipastikan" di proses (aturan 4, dua test).
  **F3:** ekor P190 menyebut pernyataan yang dijalankan administrator MySQL
  pada replika yang terkunci (tidak ada perintah dbpanel untuk itu di luar
  server karantina); "Harganya" dan baris D20 menyebut instalasi yang bisa
  terkena dan bahwa MySQL yang dipasang dbpanel tidak. **F4:** Step 3 (a1)
  sampai (a5), (c) dan (e), dengan aturan berhenti yang bisa terjadi; D20:
  hanya 8.0.46 yang diukur. **F5:** aturan 5 mencatat penghentiannya di
  berkas pengaman dan aturan 3 mencetak P191 darinya; P191 mendapat waktu.
  Catatan: N1 (syarat jalan cadangan di aturan berhenti Step 3), N2
  (aturan 1 sebagai commit pertama, Step 1 dan 2), N4 ("Berlaku": D3 dan
  pelepasan langsung), N5 ("Consumes" D13a), N6 ("Sambungan"), N7
  ("tersimpan ON"), N8 ("sesudah tiap kali MySQL menyala ulang"). Tidak
  diambil: baris pilihan B1 (jawaban "sudah dipromosikan" ikut menghapus
  catatan promote yang tertinggal): dikatakan di "Yang tersisa" D0c.
- Laporan pelaksana D16a (sel `decideSent` yang tidak dijawab rancangan) →
  D16a "Aturan": kalimat bukti tiap sel (P195 untuk set yang sama, di P143
  dan P143t; kosong di P143k dan P143u); urutan kalimat "tidak ditawarkan"
  (P143p, P143v, P196, P143w); pin kandidat bukan replika dan bukan master →
  P196 dan tidak ada tindakan di kotak mana pun; jumlah `-1` di baris 3, 5,
  6 → P143k dalam bentuk P197/P198, `OnlyCandHas` tidak dibaca di sana;
  `OldMaster` di luar enam baris → `Invalid` (bukan `Superseded`), dijawab
  P199. D16b: pengisian `CandidatePin`, bentuk-bentuk itu, dan `Pilih
  tindakan di bawah.` hanya bila ada tindakan. D17: pembacaan ulang dengan
  pin bukan replika.
- Tinjauan D16a (I-1 dan daftar "tidak bisa diperiksa dari diff") → baris 6
  tidak terbukti tidak pernah mendapat kotak: `Send` saja untuk tiap jenis
  promote dan tiap selisih, jawabannya P159 ekor ketiga; sisipan P143k
  dibatasi ke baris 3 dan 5 dan ke baris 6 kolom terbukti (D16a tabel,
  sisipan, dua test; D16b aturan, baris P143k, P197, P159 dan satu test).
  `CandidatePin`: P196 hanya atas laporan langsung yang mengatakannya; tanpa
  kata tentang pin, tabel diikuti sebagai `replica` dan agent yang
  memutuskan (D16b, D17). `Notice` (P181) tidak dipasang bila pin kandidat
  mendapat P196 (D16a, D16b). Tidak ada teks baru.
- Tinjauan D5 (I1 sampai I4) → kalimat penahanan dipilih dari keadaan baris
  dan tombol yang ditawarkan (P234, P235, P236); Start replika pada server
  yang ditahan tanpa akun master ditolak panel (P239); penahanan tanpa baris
  replika tampil di halaman server (P237); Lepas replika dan Hapus server
  tetap diizinkan, pemberitahuan Lepas replika menjadi P238. Lima ukuran
  dengan aturan berhenti di D5 Step 4. **Terbuka untuk pemilik:** panel tidak
  punya cara memasang ulang akun replikasi topologi bila kata sandi
  tersimpannya tidak bisa dibuka; di keadaan itu tidak ada tombol replikasi
  yang bekerja, ditahan atau tidak (P239 mengatakannya).
- Catatan yang dibiarkan: **N7** (P159 ekor ketiga berakhir di "Hubungi
  administrator MySQL" tanpa perintah): itu teks rancangan revisi 7, bukan
  penyimpangan rencana; jalan `lock-master` lalu "Ulangi" sudah disebut P143e
  di sel sebelahnya dan bergantung pada U13 (h).
- Tepi yang dicatat, tidak dibangun: server **unassigned** yang masih
  membawa catatan promote atau catatan tahan hanya tercapai lewat `set-role
  unassigned` root (dan, tanpa catatan promote, lewat `mysql.releaseRole`
  pada server yang ditahan); aturan "ditemukan agent" hanya untuk pin
  replika. D4 Step 2 (e) menelusurinya dengan aturan berhenti; P182 dan P187
  di sana menunjuk "halaman replika ini" untuk server yang panel belum tentu
  simpan sebagai replika.
- Kepala task: setiap task `### Task <id>: <judul>` satu baris dengan id
  unik; teks tiap task lengkap sampai kepala `### ` berikutnya; aturan
  bersama (termasuk "Sambungan butir 3") ada di "Berlaku untuk semua task D".
- Nama yang dipakai lintas task: `WriteHold`/`WriteFoundHold`/`ReadHold`/`ClearHoldAndPromoting`, `recMu`,
  `HoldCauseFound` (D3 → D4, D10, D13a); `takeSign`/`signConn`/`ReadPeerSign`
  (D7 → D8, D10, D13b); `openUnderSign` (D8 → D10); `mysql.holdCandidate`
  (D10 → D11, D17); `UnsentBox` (D11 → D12); `unsentBoxHolds` (D12 → D15);
  `resumeProof`, `MarkPromotingOpened` (D13a → D13b, D14); `probeOldSource`,
  `receiverConnected`, `giveUp` (dihasilkan D13b sendiri); `OpenProved`,
  `PromoteLockStanding`, `PromoteOldSource` (D14 → D15, D16b);
  `OldMasterOpenedAt` (D15 → D16b, D17); `decideSent`, `sentIn`,
  `sentDecision`, `plainEmergencyAsks` (D16a → D16b, D17); `SentBox`,
  `ContinueChosen` (D16b → D17); `EndRebuildApprovalParams`, `ApprovalID`
  (D18 → D19).
- Pertanyaan A ("ditemukan agent" di tiap putaran penjaga) dikukuhkan R116:
  P182 (anak kalimat halaman replika), P186 (bentuk pertama) dan petunjuk
  batal P57 di D4 dan D17 benar seperti tertulis, paling lambat satu putaran
  penjaga sesudah server itu terkunci.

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


**Teks dari tambahan bagian B (P103 sampai P297, N4, N5), dari kode (Task D20)**

Daftar ini dibuat dari konstanta berkomentar id di kode, dikelompokkan menurut tempat operator bertemu teksnya, satu baris per konstanta. `%s`, `%v` dan `%d` adalah nilai yang diisi saat teks tampil. Id tanpa konstanta (teks dirakit di dalam fungsi atau hanya ada di komentar) tidak ada di sini; D20 menyebutnya di laporannya.

**Perintah agent di terminal (CLI)**
- P103 (`internal/agent/cli.go`, `unlockMasterRelocked`): "Kunci promosi sudah dihapus, tetapi MySQL server ini terkunci lagi sementara itu (read_only=%s, super_read_only=%s); jalankan lagi: sudo dbpanel agent unlock-master"
- P104 (`internal/agent/cli.go`, `unlockMasterFlagsUnread`): "Kunci promosi sudah dihapus, tetapi MySQL server ini tidak bisa dibaca untuk memastikan ia bisa ditulis (%v); jalankan lagi: sudo dbpanel agent unlock-master"
- P174 (`internal/agent/cli.go`, `unlockStaleLockAsk`): "Server ini dipin sebagai %s dan masih menyimpan kunci promote untuk kandidat %s (tenggat %s) dari saat ia menjadi master. Perintah ini hanya menghapus berkas kunci itu; MySQL server ini tidak dibuka dan tidak diubah. Sesudah kunci ini dihapus, server ini bisa dibuka tanpa pemeriksaan kandidat itu bila kelak dipin master lagi; bila kandidat itu sudah menjadi master, Anda lalu punya dua master yang bisa ditulis. Ketik ya untuk melanjutkan, atau apa saja untuk membatalkan: "
- P175 (`internal/agent/cli.go`, `unlockStaleLockDone`): "Kunci promote lama dihapus. MySQL server ini tidak diubah."
- P176 (`internal/agent/cli.go`, `unlockStaleLockYa`): "Perhatian: kunci promote untuk kandidat %s (tenggat %s) dihapus dari server yang dipin %s tanpa memeriksa kandidat itu; MySQL server ini tidak diubah."
- P194 (`internal/agent/cli.go`, `unlockStaleLockFailed`): "Kunci promote lama gagal dihapus (%v); MySQL server ini tidak diubah. Jalankan lagi: sudo dbpanel agent unlock-master"

**Log pekerjaan dan halaman pekerjaan di panel**
- P112 (`internal/panel/orchestrator/promote_unlock.go`, `textLoadLockStandsSent`): "Master %s mungkin masih terkunci oleh promote terencana sebelumnya yang sudah dikirim ke kandidat. %s tidak dijalankan selama itu: memuat data membuat replika bisa ditulis sebentar, dan penjaga kunci master bisa mengkarantina master. Buka pekerjaan promote %s dan tekan \"Ulangi dari tahap ini\": panel membaca kandidat lebih dulu."
- P113 (`internal/panel/orchestrator/promote_unlock.go`, `textPlannedLockStandsSent`): "Master %s masih terkunci, atau kunci promote terencana sebelumnya belum terbukti dibuka. Buka pekerjaan promote %s dan tekan \"Ulangi dari tahap ini\" sampai pekerjaan itu berhasil atau digagalkan, lalu periksa lagi halaman master sebelum memulai promote."
- P120 (`internal/panel/orchestrator/promote_sent.go`, `textSentHalfLocked`): "Kandidat %s terbaca terkunci hanya untuk aplikasi (read_only ON, super_read_only OFF), jadi panel belum tahu apakah promote sudah membukanya. Tidak ada yang diubah. Bila tidak ada yang menulis ke kandidat itu, tekan \"Kunci kembali\" di halaman replika kandidat (bila tombol itu belum ada, tunggu pekerjaan lain di kandidat itu selesai atau laporan berikutnya masuk), lalu tekan \"Ulangi dari tahap ini\" lagi."
- P121 (`internal/panel/orchestrator/snapshot.go`, `textDumpUnmatched`): "Panel tidak bisa mencocokkan peringatan agent master tentang akun dump ini dengan akun admin MySQL master yang tercatat, jadi perintahnya tidak ditampilkan. Buka halaman server master dan klik Segarkan; hak yang kurang lalu tampil di sana."
- P133 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockPromoteRunning`): "promote_running"
- P133 (`internal/panel/orchestrator/promote_unlock.go`, `textUnlockPromoteRunning`): "Promote masih berjalan di kandidat %s: jangan buka master ini. Tunggu sampai pekerjaan itu berakhir, lalu tekan tombol ini lagi. Bila sesudah 15 menit masih begini, mulai ulang MySQL di server kandidat, lalu tekan lagi."
- P135 (`internal/panel/orchestrator/promote_view.go`, `reasonHeldPlanned`): "Ditahan sesudah promote batal: tekan \"Start replika\" di halaman replikanya dulu"
- P140 (`internal/panel/orchestrator/held.go`, `textHoldReleased`): "Agent membuktikan server ini tidak memuat transaksi sendiri; replikasi dijalankan lagi."
- P143 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentAsk`): "Dua server sekarang bisa ditulis: %s (master, dibuka lagi sesudah promote ini dikirim) dan %s (kandidat, dibuka oleh promote ini)."
- P143a (`internal/panel/orchestrator/promote_sentbox.go`, `textSentOnlyMaster`): "Hanya %s yang memuat transaksi yang tidak ada di server satunya: \"Batalkan promote\" tidak meninggalkan data."
- P143b (`internal/panel/orchestrator/promote_sentbox.go`, `textSentOnlyCand`): "Hanya %s yang memuat transaksi yang tidak ada di server satunya: \"Teruskan promote\" tidak meninggalkan data."
- P143c (`internal/panel/orchestrator/promote_sentbox.go`, `textSentBoth`): "Keduanya memuat transaksi yang tidak ada di server satunya: pilihan mana pun meninggalkan sebagian data."
- P143d (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCompare`): "Isi kedua server belum bisa dibandingkan."
- P143e (`internal/panel/orchestrator/promote_sentbox.go`, `textSentCandHolds`): "%s memuat %d transaksi yang tidak ada di %s: \"Batalkan promote\" meninggalkannya di server itu sampai di-Resync. Bila transaksi itu diperlukan, hubungi administrator MySQL sebelum memilih: promote ini bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu \"Ulangi dari tahap ini\"."
- P143k (`internal/panel/orchestrator/promote_sentbox.go`, `textSentHold`): "Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi memuat %d transaksi yang tidak ada di kandidat."
- P143m (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelUnreadable`): "\"Batalkan promote\" tidak ditawarkan selagi master %s tidak bisa dibaca: bila master itu mati, sesudahnya tidak ada server yang menerima tulisan. Untuk membatalkan, buat master itu terbaca lagi (agent-nya tersambung dan MySQL-nya menjawab), lalu buka halaman ini lagi; selama itu %s tetap menerima tulisan."
- P143p (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelPinMaster`): "\"Batalkan promote\" tidak ditawarkan: %s sudah menyelesaikan promote di sisinya."
- P143q (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelHold`): "\"Batalkan promote\" tidak ditawarkan: master %s tidak bisa ditulis aplikasi. Membatalkan berarti tidak ada server yang bisa ditulis aplikasi."
- P143t (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoOp`): "Dua server sekarang bisa ditulis: %s (master) dan %s (kandidat promote ini). Agent %s tidak bisa membuktikan bahwa promote ini yang membuka server itu, jadi promote ini tidak bisa diteruskan."
- P143u (`internal/panel/orchestrator/promote_sentbox.go`, `textSentBoxUnreadable`): "Kandidat %s bisa ditulis. Master %s tidak bisa dibaca sekarang; terakhir terbaca, ia bisa ditulis lagi sesudah promote ini dikirim."
- P143v (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelOldAgent`): "\"Batalkan promote\" tidak ditawarkan: agent %s versi lama. Perbarui agent itu, lalu buka halaman ini lagi."
- P143w (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelLock`): "\"Batalkan promote\" belum ditawarkan: agent master %s melaporkan kunci promote masih berdiri di server itu, dan penjaganya mengunci lagi master itu dalam beberapa detik. Buka halaman ini lagi."
- P143w (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNoCancelLockUnknown`): "\"Batalkan promote\" belum ditawarkan: agent master %s tidak melaporkan keadaan kunci promotenya. Bila agent itu versi lama, perbarui; bila berkas kuncinya tidak terbaca, hubungi administrator MySQL. Lalu buka halaman ini lagi."
- P144 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentCancelConfirm`): "Kunci lagi %s dan batalkan promote ini? %s menjadi baca-saja dan replikasinya ditahan. Master tetap %s. Tulisan yang hanya ada di %s tidak ikut ke master, dan hilang bila server itu kemudian di-Resync."
- P144 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentCancelButton`): "Batalkan promote: kunci lagi %s"
- P145 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueConfirm`): "Teruskan promote ke %s? %s dikarantina dan berhenti menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak \"Master lama\"."
- P145 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueButton`): "Teruskan promote ke %s"
- P145 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueTick`): "Saya mengerti aplikasi yang masih menulis ke %s akan terhenti."
- P145, P143k (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueTickHold`): "Saya mengerti %d transaksi itu tidak ada di master baru."
- P145, P143k (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueConfirmHold`): "Teruskan promote ke %s? %d transaksi yang hanya ada di %s tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak \"Master lama\"."
- P145, P143u (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueConfirmUnreadable`): "Teruskan promote ke %s? %s dikarantina begitu agent-nya tersambung lagi, dan sampai saat itu masih bisa menerima tulisan. Tulisan yang masuk ke %s sejak dibuka lagi tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak \"Master lama\"."
- P146 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelLog`): "Promote ini dibatalkan atas pilihan %s: kandidat %s dikunci lagi dan ditahan. Master tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya."
- P147 (`internal/panel/orchestrator/approval.go`, `approvalRestartedText`): "Panel dimulai ulang selagi bangun ulang ini berjalan. Panel meminta agent server %s mengakhiri persetujuan root begitu agent itu tersambung."
- P149 (`internal/panel/orchestrator/promote_decide.go`, `textBoxLead`): "Master %s tetap terkunci: kandidat %s memuat %d transaksi yang tidak ada di master. Panel tidak memilih sendiri dan tidak mengubah apa pun. %s"
- P149a (`internal/panel/orchestrator/promote_decide.go`, `textBoxHasAll`): "%s sudah memuat semua isi master: \"Teruskan promote\" tidak meninggalkan data; \"Buka master\" meninggalkan transaksi itu di %s."
- P149b (`internal/panel/orchestrator/promote_decide.go`, `textBoxHasNotAll`): "%s belum memuat semua isi master, jadi promote ke sana belum bisa dituntaskan. \"Buka master\" meninggalkan transaksi itu di %s. Bila transaksi itu mungkin diperlukan, hubungi administrator MySQL sebelum memilih."
- P150 (`internal/panel/orchestrator/promote_decide.go`, `textOpenButton`): "Buka master %s; tinggalkan transaksi %s"
- P150 (`internal/panel/orchestrator/promote_decide.go`, `textOpenTick`): "Saya mengerti %d transaksi itu tidak ada di master."
- P150 (`internal/panel/orchestrator/promote_decide.go`, `textOpenConfirm`): "Buka master %s lagi? Aplikasi bisa menulis ke sana lagi. %d transaksi yang hanya ada di %s tidak ikut ke master: tetap tersimpan di %s sampai server itu di-Resync. Sesudah master dibuka, promote ke %s tidak bisa lagi dituntaskan, dan replikasinya ditahan."
- P151 (`internal/panel/orchestrator/promote_decide.go`, `textContinueButton`): "Teruskan promote ke %s"
- P151 (`internal/panel/orchestrator/promote_decide.go`, `textContinueConfirm`): "Teruskan promote ke %s? %s menjadi master beserta %d transaksinya sendiri; %s menjadi master lama. Tidak ada data yang ditinggalkan."
- P152 (`internal/panel/orchestrator/promote_decide.go`, `textOpenedLog`): "Kunci master %s dibuka atas pilihan %s. %d transaksi yang hanya ada di %s tidak ikut ke master dan tetap tersimpan di sana; replikasi %s ditahan. Langkah berikutnya untuk %s ada di halaman replikanya."
- P154, P130 (`internal/panel/orchestrator/promote_cancelsent.go`, `PromoteCancelHoldRefused`): "hold_refused"
- P154, P130 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockHoldRefused`): "hold_refused"
- P156 (`internal/panel/orchestrator/promote_decide.go`, `textUndoOwn`): "Kunci master tidak dibuka: kandidat %s memuat transaksi yang tidak ada di master. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
- P157 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockOldAgent`): "old_agent"
- P157 (`internal/panel/orchestrator/promote_decide.go`, `textBoxOldAgent`): "Kandidat %s memuat transaksi yang tidak ada di master, dan agent %s terlalu lama untuk membuka master dari panel. Perbarui agent itu lalu buka pekerjaan ini lagi; atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
- P157, P252, P253, P257 (`internal/panel/orchestrator/promote_decide.go`, `textRootClause`): "Atau hubungi administrator MySQL: master dibuka di servernya dengan sudo dbpanel agent unlock-master, hanya sesudah memastikan transaksi kandidat itu tidak diperlukan dan MySQL kandidat terbaca baca-saja di servernya sendiri."
- P159 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentTailOldAgent`): "Agent %s versi lama. Perbarui agent itu, lalu tekan \"Ulangi dari tahap ini\" lagi."
- P159 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentTailUnreadable`): "Master %s tidak bisa dibaca panel sekarang (agent-nya tidak tersambung, atau MySQL-nya tidak menjawab). Sesudah master itu terbaca lagi, tekan \"Ulangi dari tahap ini\" lagi."
- P159 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentTailAgain`): "Tekan \"Ulangi dari tahap ini\" lagi sebentar lagi; bila tetap ditolak, bacakan kalimat agent di atas kepada administrator MySQL."
- P159 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentTailAppsOnly`): "Master %s terkunci untuk aplikasi saja (read_only aktif, super_read_only mati). Hubungi administrator MySQL dan bacakan kalimat di atas: promote ini bisa dituntaskan sesudah master %s dikunci di servernya dengan sudo dbpanel agent lock-master, lalu "Ulangi dari tahap ini"."
- P159 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentRefused`): "Kandidat %s bisa ditulis, tetapi promote ini tidak diteruskan: %s. Tidak ada yang diubah."
- P160 (`internal/panel/orchestrator/promote_point.go`, `textOldMasterWritable`): "Master lama %s terbaca bisa ditulis saat agent-nya tersambung lagi; karantina dikirim sekarang. Tulisan yang masuk ke sana sesudah promote ini tidak ada di master %s; ambil lewat kotak \"Master lama\" di halaman server itu."
- P164, P203, P206 (`internal/panel/orchestrator/approval.go`, `approvalDebtText`): "Persetujuan root untuk percobaan sebelumnya belum bisa diakhiri di %s (%s), jadi percobaan baru belum dimulai. Coba lagi sesudah agent itu tersambung."
- P165 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockOpenRefused`): "open_refused"
- P165 (`internal/panel/orchestrator/promote_decide.go`, `textOpenRefusedTail`): "Master %s tetap terkunci dan %s tetap ditahan. Pilihan di halaman ini masih berlaku."
- P166 (`internal/panel/orchestrator/promote_decide.go`, `textBoxPointer`): "Buka pekerjaan promote %s dan pilih salah satu tindakan di sana dulu."
- P167 (`internal/panel/orchestrator/promote_cancelsent.go`, `textRelockRefused`): "Server ini kandidat promote %s yang belum tuntas. Menguncinya dari sini bisa berarti tidak ada server yang menerima tulisan. Buka pekerjaan promote itu; langkah berikutnya ada di sana."
- P168 (`internal/panel/orchestrator/promote_view.go`, `reasonHeldOthers`): "Ditahan sesudah promote batal, dan replika %s masih terdaftar di panel dan bisa memuat data yang lebih baru. Promosikan replika itu; bila belum bisa, alasannya ada di barisnya. Bila server itu sudah tidak ada atau tidak bisa diperbaiki, lepaskan dulu dari panel dengan \"Lepas replika\" di halamannya, lalu buka halaman ini lagi."
- P172 (`internal/panel/orchestrator/promote_sent.go`, `textSentOverPlannedBox`): "Promote ini belum mengganti master: kandidat %s masih baca-saja. Pekerjaan ini digagalkan. Master tetap terkunci, juga sesudah tenggat kunci. Pilihannya ada di halaman pekerjaan ini."
- P172 (`internal/panel/orchestrator/promote_sent.go`, `PromoteSentOverPlannedBox`): "over_planned_box"
- P173, P110 (`internal/panel/orchestrator/promote_candidate.go`, `msgCandidateLoad`): "Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan belum tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %s ditolak agar tulisan itu tidak hilang. Buka pekerjaan itu dan tekan \"Ulangi dari tahap ini\" sampai pekerjaan itu berhasil atau digagalkan; bila halaman itu menampilkan pilihan, pilih di sana."
- P180 (`internal/panel/orchestrator/controls.go`, `msgDeletePromoteUnfinished`): "Server ini belum bisa dihapus: promote di topologinya (pekerjaan %s) sudah dikirim dan belum tuntas. Buka pekerjaan itu dan tekan \"Ulangi dari tahap ini\" sampai pekerjaan itu berhasil atau digagalkan."
- P181 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentNotice`): "Master lama %s hidup lagi dan bisa ditulis. \"Ulangi dari tahap ini\" menuntaskan promote ke %s, lalu mengkarantina %s: tulisan yang masuk ke %s sejak ia hidup lagi tidak ada di master baru, dan sesudahnya hanya bisa diambil lewat kotak \"Master lama\". Bila agent %s menolak karantina itu, pekerjaan ini berhenti \"selesai sebagian\" dan kedua server tetap bisa ditulis sampai karantina itu berhasil; panel mengirimnya lagi saat agent itu tersambung ulang, atau tekan \"Ulangi dari tahap ini\"."
- P185, P111 (`internal/panel/orchestrator/promote_candidate.go`, `msgCandidateLoadSuperseded`): "Server ini kandidat promote (pekerjaan %s) yang sudah dikirim dan tidak pernah tuntas, dan mungkin sudah menerima tulisan sendiri sebagai master baru. %[2]s ditolak agar tulisan itu tidak hilang. Promote itu tidak bisa diulangi lagi. Bila tulisan di server itu memang hendak dibuang: bila ia masih bisa ditulis, tekan \"Kunci kembali\" di halaman replikanya; lalu jalankan di server itu sudo dbpanel agent set-role quarantined, ulangi %[2]s dari panel, dan setujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu masih dipin mengikuti master lama, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, lalu ulangi."
- P186 (`internal/panel/orchestrator/promote_sent.go`, `PromoteSentOverHeld`): "over_held"
- P186 (`internal/panel/orchestrator/promote_sent.go`, `textSentOverQuarantined`): "Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja dan dipin karantina di servernya, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Untuk membuang isi %s dan menyalinnya ulang dari master: \"Resync ulang\" di halaman replikanya, disetujui di server itu dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila agent server itu menolak karena server itu dipin karantina tanpa sumber, jalankan di server itu perintah sudo dbpanel agent set-source yang disebut penolakan itu, dengan alamat master sekarang, lalu ulangi. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu lihat halaman replikanya."
- P186 (`internal/panel/orchestrator/promote_sent.go`, `textSentOverHeld`): "Promote ini tidak dituntaskan: kandidat %s sekarang baca-saja, tetapi agent-nya melaporkan server itu ditahan atau menyimpan catatan promote, jadi ia mungkin memuat tulisan sendiri. Pekerjaan ini digagalkan. Master yang terdaftar tetap %s. Langkah berikutnya untuk %s ada di halaman replikanya."
- P195 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentSame`): "Saat dibaca tadi, kedua server memuat transaksi yang sama: tidak ada transaksi yang hanya ada di salah satunya. Keduanya masih bisa ditulis, jadi tulisan yang masuk sesudah pembacaan itu hanya ada di server yang menerimanya."
- P196 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentPinQuarantine`): "Tidak ada tindakan yang ditawarkan di sini: %s dipin karantina di servernya, dan agent-nya menolak perintah promote maupun perintah tahan pada server karantina. Agent itu mengunci %s baca-saja dalam beberapa detik; sesudah itu tekan \"Ulangi dari tahap ini\" dan ikuti jawabannya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server itu, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL."
- P196 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentPinOther`): "Tidak ada tindakan yang ditawarkan di sini: pin peran %s terbaca %s, bukan replika, dan agent-nya menolak perintah promote maupun perintah tahan pada server yang tidak berpin replika. Untuk memilih di halaman ini: jalankan di server itu sudo dbpanel agent set-role replica, lalu buka halaman ini lagi. Bila kalimat ini tetap tampil, hubungi administrator MySQL."
- P196 (`internal/panel/orchestrator/promote_sentbox.go`, `wordPinUnassigned`): "tanpa peran (unassigned)"
- P197, P143k (`internal/panel/orchestrator/promote_sentbox.go`, `textSentHoldUnknown`): "Kandidat %s bisa ditulis. Master %s sekarang tidak bisa ditulis aplikasi, tetapi isinya belum bisa dibandingkan dengan kandidat: master itu mungkin memuat transaksi yang tidak ada di kandidat."
- P198 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueTickUnknown`): "Saya mengerti transaksi yang hanya ada di %s tidak ada di master baru."
- P198, P197 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentContinueConfirmUnknown`): "Teruskan promote ke %s? Isi %s belum bisa dibandingkan dengan kandidat: transaksi yang hanya ada di %s, bila ada, tidak ada di master baru; sesudahnya hanya bisa diambil lewat kotak \"Master lama\"."
- P199 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentInvalid`): "Panel tidak bisa menentukan keadaan master %s dari pembacaannya sendiri, jadi promote ini tidak diteruskan: tidak ada yang dikirim dan tidak ada yang diubah. Tekan \"Ulangi dari tahap ini\" lagi. Bila kalimat ini tetap tampil, itu kesalahan di panel: hubungi administrator MySQL dan bacakan kalimat ini."
- P199, P278, P279 (`internal/panel/orchestrator/promote_sent.go`, `PromoteSentInvalid`): "invalid"
- P203 (`internal/panel/orchestrator/approval.go`, `approvalDebtNoAnswer`): "agent tidak menjawab"
- P204 (`internal/panel/orchestrator/approval.go`, `approvalDebtNotEnded`): "agent tidak mengakhirinya"
- P205 (`internal/panel/orchestrator/approval.go`, `approvalDebtStore`): "panel tidak bisa membaca atau menyimpan catatannya sendiri"
- P206 (`internal/panel/orchestrator/approval.go`, `approvalDebtRunning`): "pekerjaan sebelumnya belum selesai berakhir"
- P232 (`internal/panel/orchestrator/runner.go`, `textFixSQLIncomplete`): "daftar pernyataan di atas tidak lengkap: %d dari %d pernyataan tidak ditampilkan (terlalu panjang untuk satu baris, atau terlalu banyak); jangan jalankan sebagian dari daftar ini"
- P240 (`internal/panel/orchestrator/held.go`, `reasonHeldOther`): "Ditahan sesudah promote batal: jalan keluarnya ada di halaman replikanya"
- P252 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockHoldUnanswered`): "hold_unanswered"
- P253 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockOpenUnanswered`): "open_unanswered"
- P254 (`internal/panel/orchestrator/promote_decide.go`, `textBoxGone`): "Keadaan yang ditunjukkan kotak keputusan ini tidak terbaca atau sudah berubah, jadi master %s tidak dibuka dan tidak ada yang berubah. Muat ulang halaman pekerjaan ini."
- P254 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockNotBox`): "not_box"
- P256 (`internal/panel/orchestrator/promote_decide.go`, `textBoxUnknownPointer`): "Buka pekerjaan promote %s: tindakan yang tersedia ada di sana."
- P258 (`internal/panel/orchestrator/promote_decide.go`, `textCountChanged`): "Kandidat %s sesudah ditahan memuat %d transaksi yang tidak ada di master, bukan %d yang Anda setujui. Master %s tidak dibuka dan %s tetap ditahan. Kotak keputusan dengan angka yang baru masih berlaku: muat ulang halaman pekerjaan ini."
- P258, P259 (`internal/panel/orchestrator/promote_unlock.go`, `UnlockCountChanged`): "count_changed"
- P259 (`internal/panel/orchestrator/promote_decide.go`, `textCountGone`): "Kandidat %s sesudah ditahan tidak lagi memuat transaksi yang tidak ada di master (tadi %d yang Anda setujui). Master %s tidak dibuka dan %s tetap ditahan. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
- P260 (`internal/panel/orchestrator/promote_decide.go`, `textContinuedLog`): "Promote diteruskan atas pilihan %s: %s menjadi master beserta %d transaksinya sendiri, dengan kunci master %s sebagaimana adanya (tanpa mengunci lagi dan tanpa menunggu replika)."
- P261 (`internal/panel/orchestrator/promote_decide.go`, `textContinueSkipped`): "dilewati: master sudah terkunci dan kandidat sudah memuat semua isi master"
- P278 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentAsked`): "Promote ini tidak dikirim lagi: panel tidak memilih sendiri. Kotak di halaman pekerjaan ini menjelaskan keadaan dan tindakan yang tersedia. Tidak ada yang dikirim dan tidak ada yang diubah."
- P279 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentBoxChanged`): "Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak diteruskan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
- P281 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelChanged`): "Keadaan yang ditunjukkan kotak ini tidak terbaca atau sudah berubah, jadi promote ini tidak dibatalkan dan tidak ada yang diubah. Muat ulang halaman pekerjaan ini: tindakan yang tersedia ada di sana."
- P281, P146 (`internal/panel/orchestrator/promote_sent.go`, `PromoteSentCancelChanged`): "cancel_changed"
- P282 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelRefusedTail`): "Promote ini tidak dibatalkan dan tidak ada yang diubah. Pilihan di kotak halaman ini masih berlaku."
- P283 (`internal/panel/orchestrator/promote_cancelsent.go`, `PromoteCancelHoldUnanswered`): "hold_unanswered"
- P283 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelUnanswered`): "Agent kandidat %s tidak memberi jawaban yang bisa dipakai, jadi panel tidak tahu apakah server itu sudah dikunci dan ditahan. Promote ini belum dibatalkan dan tidak diteruskan, dan master %s tidak disentuh. Bila kandidat itu terbaca terkunci dan ditahan, tekan \"Ulangi dari tahap ini\": promote ini lalu diakhiri sebagai dibatalkan. Bila ia masih bisa ditulis, kotak di halaman ini tampil lagi dan pilihannya masih berlaku."
- P284 (`internal/panel/orchestrator/promote_cancelsent.go`, `PromoteCancelOldAgent`): "old_agent"
- P284 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelOldAgent`): "Agent %s terlalu lama untuk menahan kandidat dari panel, jadi promote ini tidak dibatalkan dan tidak ada yang diubah. Perbarui agent itu lalu buka halaman ini lagi."
- P285 (`internal/panel/orchestrator/promote_cancelsent.go`, `textCancelRefusedAfter`): "Penahanan dari penekanan sebelumnya tidak dijawab dan mungkin masih berjalan di kandidat. Promote ini tidak dibatalkan dan penekanan ini tidak mengubah apa pun. Pilihan di kotak halaman ini masih berlaku."

**Halaman panel (peramban)**
- P116 (`internal/panel/web/handlers_mysql.go`, `msgSentLockSuperseded`): "Promote ke kandidat %s sudah dikirim, tetapi pekerjaannya tidak bisa diulangi lagi, jadi panel tidak punya tombol untuk membuka kunci master ini."
- P119 (`internal/panel/web/handlers_settings.go`, `msgTokenDropped`): "Token bot yang Anda ketik tidak disimpan dan tidak ditampilkan lagi: ketik ulang token itu, lalu tekan Simpan pengaturan. Bila kolom token dibiarkan kosong, token bot tidak berubah."
- P134 (`internal/panel/web/handlers_held.go`, `textHeld`): "Promote ke server ini dibatalkan pada %s. Sejak itu server ini tidak menerima data dari master. Agent menahan replikasinya karena belum terbukti server ini tidak memuat transaksi sendiri. %s"
- P134a (`internal/panel/web/handlers_held.go`, `textHeldExitStart`): "Jalan keluarnya: \"Start replika\". Agent membandingkan dulu isi server ini dengan master; bila berbeda ia menolak, dan jalannya \"Resync ulang\"."
- P134b (`internal/panel/web/handlers_held.go`, `textHeldExitPromoteJob`): "Master masih terkunci oleh promote itu. Selesaikan dulu di halaman pekerjaan promote %s."
- P134c (`internal/panel/web/handlers_held.go`, `textHeldExitMasterDown`): "Master tidak tersambung. Bila master hidup lagi: \"Start replika\". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Bila server ini yang dipromosikan, tulisan yang masuk ke master sejak %s tidak ikut."
- P134k (`internal/panel/web/handlers_held.go`, `textHeldExitNoChannel`): "Pengaturan replikasi server ini sudah tidak ada. Selagi master menyala: \"Resync ulang\". Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan. Jalan terakhir, bila itu tidak bisa dipakai: hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama, dan halaman ini tidak punya langkah untuk menyamakan topologinya. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."
- P142 (`internal/panel/web/handlers_mysql.go`, `msgOldMasterOpened`): "Master %s sudah bisa ditulis lagi sesudah perintah promote ini dikirim. Bila kandidat %s menyala dan ternyata juga bisa ditulis, panel tidak meneruskan promote ini tanpa bertanya. Jangan arahkan aplikasi ke %s."
- P163 (`internal/panel/web/handlers_promote.go`, `textEmergencyHeld`): "Server ini ditahan sejak %s dan tidak menerima data dari master sejak itu: semua tulisan ke master sesudahnya tidak ikut. Ia boleh dipromosikan karena tidak ada replika lain yang terdaftar di panel."
- P163 (`internal/panel/web/handlers_promote.go`, `textEmergencyHeldOwn`): "Server ini memuat %d transaksi yang tidak ada di master; transaksi itu menjadi bagian master baru."
- P188, P134 (`internal/panel/web/handlers_held.go`, `textHeldQuarantined`): "Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk membuang isinya dan menyalinnya ulang dari master: \"Resync ulang\" di halaman ini, disetujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak \"Resync ulang\" karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali \"Ditahan sesudah promote batal\"."
- P234 (`internal/panel/web/handlers_held.go`, `textHeldExitResync`): "Jalan keluarnya: \"Resync ulang\", selagi master tersambung. Isi server ini disalin ulang dari master, lalu agent melepas penahanannya. Bila master memang mati: buka Promote darurat dari halaman master; halaman itu menunjukkan server mana yang bisa dipromosikan."
- P235 (`internal/panel/web/handlers_held.go`, `textHeldExitRepoint`): "Master topologi ini sudah berganti. Jalan keluarnya: \"Arahkan sekarang\", selagi master baru tersambung. Agent membandingkan dulu isi server ini dengan master baru; bila berbeda, baris ini menjadi \"perlu dibangun ulang\" dan jalannya \"Resync ulang\"."
- P236, P188 (`internal/panel/web/handlers_held.go`, `textHeldQuarantinedNoResync`): "Promote ke server ini dibatalkan pada %s, dan server ini sekarang dipin karantina di servernya. Untuk membatalkan karantina itu: sudo dbpanel agent set-role replica di server ini; sesudahnya baris ini kembali \"Ditahan sesudah promote batal\" dan halaman ini menunjukkan jalan keluarnya."
- P237 (`internal/panel/web/handlers_held.go`, `textHeldNoRow`): "Agent di server ini menahan replikasinya sejak promote yang dibatalkan pada %s, dan server ini tidak terdaftar sebagai replika di panel. Untuk memakainya lagi sebagai replika: \"Buat replika\" dari halaman master, dengan server ini sebagai tujuan; isinya disalin ulang dari master. Bila agent menolak karena server ini dipin ke master lain, jalankan dulu di server ini perintah set-source yang disebut penolakan itu, lalu ulangi. Bila master mati dan server ini harus menggantikannya: Promote darurat tidak bisa memilih server yang tidak terdaftar sebagai replika, jadi hubungi administrator MySQL; server ini dijadikan master di servernya dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master. Lewat jalan itu panel tidak tahu server ini sudah menjadi master dan tidak mengarantina master lama. Sesudah jalan itu jangan jalankan "Promote darurat" dari halaman master lama: panel tidak tahu server ini sudah menjadi master, jadi promote itu bisa menghasilkan master kedua yang ikut menerima tulisan. Untuk replika lain milik master lama panel tidak punya langkah di keadaan ini: hubungi administrator MySQL. Master lama jangan dipakai lagi sebagai master. Bila server master lama itu masih menyala, administrator itu menjalankan lebih dulu di server master lama, segera dan juga selagi MySQL-nya mati, sudo dbpanel agent set-role quarantined, dan baru sesudahnya di server ini perintah set-role master dan unlock-master di atas; bila urutannya dibalik dan MySQL di master lama menyala sendiri di antara dua langkah itu, dua server bisa ditulis sekaligus. Bila server master lama menyala tetapi perintah itu tidak bisa dijalankan di sana (jaringan terputus, server macet, atau agent-nya tidak menjawab): matikan server itu atau putuskan dari jaringan yang dipakai aplikasi, lalu ikuti kalimat berikut untuk server yang mati. Bila server master lama itu sendiri mati: jangan nyalakan dulu, dan jangan sambungkan ke jaringan yang dipakai aplikasi, sebelum Anda siap menjalankan perintah karantina itu saat itu juga, karena MySQL-nya bisa menyala sendiri dan bisa ditulis sebelum perintah itu sempat dijalankan. Bila MySQL di master lama sudah menyala, hentikan MySQL itu dulu, jalankan perintahnya, dan jauhkan aplikasi dari server itu. Hanya bila perintah karantina itu sudah dijalankan sebelum MySQL menyala, dan agent sudah memasang kunci start (dalam beberapa detik), MySQL itu baca-saja begitu hidup."
- P241 (`internal/panel/web/handlers_held.go`, `textHeldExitRepointNoChannel`): "Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. Jalan keluarnya tiga langkah: (1) \"Lepas replika\" di halaman ini; (2) di server ini jalankan sudo dbpanel agent set-source %s; (3) \"Buat replika\" dari halaman master baru dengan server ini sebagai tujuan; isinya disalin ulang dari master baru."
- P242, P241, P243 (`internal/panel/web/handlers_held.go`, `textHeldExitPromoteRecord`): "Bila agent menolak langkah 1 (pilihan \"Lepas dan hentikan replikasi\") atau langkah 3 dengan kalimat yang menyebut sudo dbpanel agent set-role quarantined, server ini masih menyimpan catatan promote yang belum selesai. Ikuti jalan yang disebut agent itu: jalankan di server ini sudo dbpanel agent set-role quarantined, lalu ulangi \"Buat replika\" dari halaman master baru dan setujui di server ini dengan sudo dbpanel agent approve yang ditampilkan panel."
- P243, P241 (`internal/panel/web/handlers_held.go`, `textHeldExitRepointNoChannelNoAddr`): "Master topologi ini sudah berganti dan server ini tidak punya kanal replikasi. Jalan keluarnya tiga langkah: (1) \"Lepas replika\" di halaman ini; (2) di server ini jalankan sudo dbpanel agent set-source dengan alamat master baru (host:port); alamat yang tersimpan di panel tidak berbentuk alamat yang sah, jadi panel tidak menuliskannya di sini: baca alamatnya di halaman master baru dan perbaiki di sana bila salah; (3) \"Buat replika\" dari halaman master baru dengan server ini sebagai tujuan; isinya disalin ulang dari master baru."
- P255 (`internal/panel/web/handlers_jobs.go`, `msgOpenMasterTick`): "Centang kotak persetujuan di bawah tombol \"Buka master\" untuk melanjutkan."
- P280 (`internal/panel/web/handlers_jobs.go`, `msgContinueSentTick`): "Centang kotak persetujuan di bawah tombol \"Teruskan promote\" untuk melanjutkan."

**Panel, lainnya**
- P117 (`internal/panel/monitor/alerts.go`, `masterLockedBySentPromote`): "Master ini dikunci oleh promote terencana (pekerjaan %s) yang sudah dikirim ke kandidat. Buka pekerjaan itu dan tekan \"Ulangi dari tahap ini\": panel membaca kandidat lebih dulu. Jalankan sudo dbpanel agent unlock-master di server master hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati."
- P118, P117 (`internal/panel/monitor/alerts.go`, `masterLockedBySupersededPromote`): "Master ini dikunci oleh promote terencana (pekerjaan %s) yang sudah dikirim ke kandidat dan tidak bisa diulangi lagi. Bila master masih terkunci, buka di server master: sudo dbpanel agent unlock-master, hanya sesudah Anda memastikan kandidat promote itu bukan master dan tidak akan menjadi master: MySQL-nya terbaca baca-saja di server kandidat itu sendiri, atau host-nya mati."
- P134 (`internal/panel/monitor/status.go`, `StatusHeld`): "Ditahan sesudah promote batal"
- P179, P117, P118 (`internal/panel/monitor/alerts.go`, `masterLockedByRunningPromote`): "Master ini dikunci oleh promote yang sedang berjalan (pekerjaan %s). Tunggu sampai pekerjaan itu berakhir, dan jangan jalankan sudo dbpanel agent unlock-master selama itu. Bila sesudah pekerjaan itu berakhir master masih terkunci, buka pekerjaan itu di panel dan ikuti petunjuknya."
- P231, P134 (`internal/panel/monitor/status.go`, `detailHeld`): "Replikasi ditahan agent sesudah promote yang dibatalkan; jalan keluarnya ada di halaman replika di panel"
- P233 (`internal/panel/grants/grants.go`, `TextLockedGrant`): "Server ini terkunci baca-saja (read_only dan super_read_only ON), jadi GRANT biasa ditolak MySQL (galat 1290). Jalankan perintah berikut di MySQL server ini (sebagai root), semuanya dalam satu sesi, lalu klik Segarkan:"

**Agent: jawaban ke panel dan log agent**
- P130 (`internal/agent/drivers/mysql/sign.go`, `textSignOpenHeld`): "tanda \"sedang membuka tulis\" di MySQL server ini dipegang sambungan lain (id %s): perintah pembuka tulis dari promote sebelumnya mungkin masih berjalan, atau sambungan lain memakai nama itu; tulis tidak dibuka. Bila ini berulang, mulai ulang MySQL di server ini"
- P131 (`internal/agent/drivers/mysql/sign.go`, `textUnlockSignSeen`): "tanda \"sedang membuka kunci\" di MySQL master lama %s sedang dipegang (sambungan id %d): agent master sedang membuka kuncinya sendiri, atau sambungan lain memakai nama itu; tulis tidak dibuka di server ini"
- P136 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldOwnWrites`): "server ini memuat transaksi yang tidak ada di master %s (%s); replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: \"Resync ulang\" di halaman replika ini. Bila \"Resync ulang\" ditolak karena master masih terkunci oleh promote, selesaikan dulu pekerjaan promote itu"
- P137 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldMasterUnread`): "master %s tidak bisa dibaca (%s), jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Coba lagi sesudah master itu terjangkau"
- P138 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldNoAccount`): "replikasi server ini ditahan sesudah promote yang dibatalkan, dan panel tidak mengirim akun untuk membandingkannya dengan master; replikasi tidak dijalankan. Perbarui panel, atau salin ulang server ini dengan \"Resync ulang\""
- P139 (`internal/agent/drivers/mysql/promote.go`, `textHeldExit`): "Replikasi server ini ditahan; jalan keluarnya ada di halaman replika ini di panel"
- P148 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldNoChannel`): "server ini ditahan dan konfigurasi replikasinya sudah tidak ada; replikasi tidak bisa dijalankan. Salin ulang server ini dari master: \"Resync ulang\" di halaman replika ini"
- P153 (`internal/agent/drivers/mysql/hold_command.go`, `textCandidateChanged`): "isi kandidat %s berubah sejak tindakan ini disetujui (set GTID-nya tidak lagi sama); kunci tidak dibuka. Buka pekerjaan promote itu lagi dan periksa angkanya"
- P154 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldRefused`): "server ini tidak ditahan: %s"
- P154 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldPromoteRunning`): "pekerjaan promote masih berjalan di server ini; tunggu sampai berakhir, lalu tekan lagi"
- P154 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldNotReplica`): "server ini dipin sebagai %s, bukan replika"
- P158 (`internal/agent/drivers/mysql/promote.go`, `textResumeUnproved`): "server ini bisa ditulis (read_only=OFF), agent ini tidak bisa membuktikan bahwa promote dari %s yang membukanya (%s), dan master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel"
- P161 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldNotLocked`): "server ini tidak terkunci penuh (%s); replikasi tidak dijalankan. Tekan \"Kunci kembali\" di halaman replika ini dulu (bila tombol itu menunjuk ke pekerjaan promote, selesaikan di sana), lalu \"Start replika\" lagi"
- P162 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldPromotePending`): "promote sedang berjalan di server ini; replikasi tidak dijalankan. Tunggu sampai pekerjaan promote itu berakhir, lalu tekan lagi"
- P169 (`internal/agent/drivers/mysql/startlock.go`, `bypassReasonFormat`): "Pada start terakhir yang dilihat agent, MySQL tidak menjalankan berkas kunci start, dan agent tidak menemukan sebabnya. Minta administrator MySQL memeriksa %s; alasan ini berakhir sesudah start berikutnya yang tidak terlihat melewati kunci, selagi agent berjalan"
- P170 (`internal/agent/drivers/mysql/startlock.go`, `baseDirTailFormat`): "; pemeriksaan ini ikut membaca '%s', yang bisa dibaca mysqld saat dijalankan mysqld_safe (misalnya saat boot)"
- P170 (`internal/agent/drivers/mysql/startlock.go`, `baseDirWords`): "my.cnf di direktori dasar MySQL"
- P171 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldSetUnknown`): "set GTID server ini atau master %s kosong atau tidak memuat GTID, jadi belum bisa dibuktikan server ini tidak memuat transaksi sendiri; replikasi tidak dijalankan dan server ini tetap ditahan. Isinya harus disalin ulang dari master: \"Resync ulang\" di halaman replika ini"
- P177, P106, P174 (`internal/agent/drivers/mysql/configure.go`, `textConfigureStaleLock`): "server ini dipin sebagai %s dan masih menyimpan kunci promote dari saat ia menjadi master; plugin clone tidak dipasang selama itu supaya server tetap tidak bisa ditulis. Hapus kunci lama itu di server ini dengan sudo dbpanel agent unlock-master (di server yang bukan master perintah itu bertanya dulu, hanya menghapus kunci, dan tidak membuka MySQL), lalu ulangi"
- P182, P107 (`internal/agent/drivers/mysql/promoting_guard.go`, `textPromotingHeld`): "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada di halaman pekerjaan promote itu di panel; bila pekerjaan itu sudah berakhir atau digantikan, di halaman replika ini. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan"
- P183 (`internal/agent/drivers/mysql/promoting_guard.go`, `textPromotingHeldHold`): "server ini ditahan sesudah promote yang tidak tuntas (master lama %s, sejak %s) dan mungkin memuat tulisan sendiri, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Bila tulisan itu memang hendak dibuang dan server ini dimuat ulang dari masternya, jalankan di server ini: sudo dbpanel agent set-role quarantined, lalu ulangi pemuatan dari panel dan setujui di server ini dengan perintah sudo dbpanel agent approve yang ditampilkan panel. Bila panel menolak pemuatan itu karena pekerjaan promotenya belum berakhir, ikuti dulu petunjuk penolakan itu"
- P184, P108 (`internal/agent/drivers/mysql/promoting_guard.go`, `textPromotingUnread`): "catatan promote di server ini tidak bisa dibaca (%v): server ini mungkin sudah menerima tulis sebagai master baru dari promote yang belum selesai, jadi %s ditolak supaya tulisan itu tidak hilang. Selama berkas %s tidak terbaca, promote itu tidak bisa dituntaskan dan pemuatan tidak dijalankan. Periksa berkas itu di server ini (pemilik, izin, isinya); jangan menghapusnya. Bila tidak bisa dipulihkan, hubungi pengembang dbpanel"
- P187 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldStarterRefused`): "replikasi server ini ditahan sesudah promote yang dibatalkan; perintah %s tidak dijalankan. Jalan keluarnya ada di halaman replika ini di panel"
- P189 (`internal/agent/drivers/mysql/startlock.go`, `textBaseDirAccountUser`): "opsi user yang dibaca akun layanan MySQL berbeda (%s, bukan %s); kunci start tidak bisa dipastikan"
- P190 (`internal/agent/drivers/mysql/replica_start.go`, `textReplicaStartOffHead`): "pengaman agar replikasi server ini tidak berjalan sendiri saat MySQL dinyalakan ulang (skip_replica_start) tidak bisa dipasang: %s; tulis belum dibuka"
- P190, P210, P211 (`internal/agent/drivers/mysql/preflight.go`, `lockedGrantHalfway`): "Catat dulu dua nilai yang dijawab pernyataan pertama (SELECT @@global.read_only, @@global.super_read_only): nilai pertama untuk read_only, nilai kedua untuk super_read_only. Bila satu pernyataan gagal di tengah jalan, tetap jalankan dua pernyataan terakhir di sesi yang sama. Bila sesinya terputus, kembalikan kedua nilai yang dicatat itu sebagai root di sesi baru: SET GLOBAL super_read_only = <nilai kedua>; SET GLOBAL read_only = <nilai pertama>. Bila yang dicatat 0 lalu 1, super_read_only berakhir 0, dan itu tidak apa-apa: aplikasi tetap bisa menulis seperti sebelumnya"
- P191 (`internal/agent/drivers/mysql/replica_start.go`, `textReplicationRanAgain`): "replikasi server ini ditemukan berjalan lagi di tengah promote ini (IO: %s, SQL: %s, pada %s), biasanya karena MySQL dinyalakan ulang, dan sudah dihentikan. Server ini mungkin sudah menerapkan tulisan yang masuk ke master lama %s sesudah promote ini dimulai. Promote diteruskan. Sebelum mengarahkan aplikasi ke server ini, minta administrator MySQL membandingkan isinya dengan master lama itu"
- P192 (`internal/agent/drivers/mysql/startlock.go`, `textBaseDirUnreadable`): "akun layanan MySQL %s tidak bisa membaca my.cnf di direktori dasar MySQL; kunci start tidak terjamin"
- P193 (`internal/agent/drivers/mysql/startlock.go`, `textBaseDirRootAccount`): "akun layanan MySQL %s adalah root; my.cnf di direktori dasar MySQL tidak diperiksa; kunci start tidak terjamin"
- P200 (`internal/agent/drivers/mysql/rebuild_used.go`, `usedMarkRefusal`): "server ini dikarantina (quarantined); perintah %s ditolak karena persetujuan root tidak bisa dicatat sebagai sudah dipakai: %v. Perbaiki folder pin agent di server ini (disk atau izin), lalu ulangi dari panel; bila panel menampilkan kode persetujuan, jalankan di server ini perintah approve dengan kode itu."
- P201 (`internal/agent/drivers/mysql/rebuild_used.go`, `usedAtStartInvalid`): "persetujuan ini dianggap sudah dipakai karena agent tidak bisa menghapusnya saat dimulai; root perlu memberi persetujuan baru di server ini dengan kode yang ditampilkan panel"
- P202 (`internal/agent/drivers/mysql/rebuild_used.go`, `approvalChangedRefusal`): "server ini dikarantina (quarantined); perintah %s ditolak karena persetujuan root di server ini berubah atau berakhir selagi perintah itu diperiksa. Ulangi dari panel; bila panel menampilkan kode persetujuan, jalankan di server ini perintah approve dengan kode itu."
- P211 (`internal/agent/drivers/mysql/preflight.go`, `grantsQuarantinedText`): "akun %s belum punya semua hak yang dibutuhkan. Jalankan di server ini: sudo dbpanel agent grant-admin, lalu tekan \"Ulangi dari tahap ini\" pada pekerjaan di panel."
- P225 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldUnrecorded`): "Server ini ditahan, tetapi catatan tahannya tidak bisa ditulis, jadi penahanan ini hanya diingat agent yang sedang berjalan: bila agent dinyalakan ulang sebelum catatan itu tertulis, jangan tekan \"Start replika\", tetapi salin ulang server ini dengan \"Resync ulang\" di halaman replika ini. Rinciannya: %s. MySQL server ini sudah diatur agar tidak menjalankan replikasi sendiri saat dinyalakan ulang (skip_replica_start tersimpan ON); jangan hapus nilai itu selama catatan tahan belum tertulis. Agent mencoba menulis catatan itu lagi di tiap putaran penjaga; perbaiki penyebabnya di server ini (%s; direktori %s). Bila agent dinyalakan ulang sebelum catatan itu tertulis, skip_replica_start tetap tersimpan ON sampai administrator MySQL menghapusnya dengan RESET PERSIST skip_replica_start sesudah server ini disalin ulang"
- P226, P225 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldUnrecordedNoSkip`): "Server ini ditahan, tetapi catatan tahannya tidak bisa ditulis dan MySQL server ini belum bisa diatur agar tidak menjalankan replikasi sendiri saat dinyalakan ulang, jadi penahanan ini hanya diingat agent yang sedang berjalan: perbaiki dulu penyebab catatan tahan tidak tertulis (di bawah), dan jangan nyalakan ulang MySQL atau agent di server ini sebelum catatan itu tertulis; bila agent dinyalakan ulang sebelum itu, jangan tekan \"Start replika\", tetapi salin ulang server ini dengan \"Resync ulang\" di halaman replika ini. Rinciannya: %s. Catatan tahan tidak bisa ditulis (%s; direktori %s); skip_replica_start tidak bisa dipasang (%s). Agent mencoba keduanya lagi di tiap putaran penjaga; sesudah catatan tahan tertulis, penjaga menghentikan replikasi yang dijalankan MySQL sendiri saat menyala"
- P227 (`internal/agent/drivers/mysql/hold_release.go`, `textHoldNoSourcePin`): "server ini ditahan dan tidak punya sumber replikasi yang dipin, jadi master untuk pembanding tidak bisa dipastikan; replikasi tidak dijalankan dan server ini tetap ditahan. Pin sumbernya dulu di server ini: sudo dbpanel agent set-source <host:port>, lalu tekan \"Start replika\" lagi"
- P228 (`internal/agent/drivers/mysql/promote.go`, `textHeldStopFailed`): "STOP REPLICA gagal (%s), jadi replikasi yang dijalankan langkah relay log mungkin masih berjalan sampai penjaga agent menghentikannya pada putaran berikutnya"
- P229 (`internal/agent/drivers/mysql/hold_release.go`, `textHeldWhileStarting`): "server ini ditahan saat perintah mysql.startReplica berjalan, jadi replikasi dihentikan lagi dan server ini tetap ditahan. Jalan keluarnya ada di halaman replika ini di panel"
- P230, P229 (`internal/agent/drivers/mysql/hold_release.go`, `textHeldWhileStartingNoStop`): "server ini ditahan saat perintah mysql.startReplica berjalan, dan replikasi yang baru dijalankan tidak bisa dihentikan lagi (%s); penjaga agent menghentikannya pada putaran berikutnya. Jalan keluarnya ada di halaman replika ini di panel"
- P245, P130 (`internal/agent/drivers/mysql/sign.go`, `textSignOpenHeldAfterOpen`): "tanda \"sedang membuka tulis\" di MySQL server ini dipegang sambungan lain (id %s), jadi perintah pembuka tulis berikutnya tidak dikirim"
- P246 (`internal/agent/drivers/mysql/sign.go`, `textSignUnlockHeld`): "tanda buka-kunci di MySQL master ini dipegang sambungan lain (id %s); kunci tidak dibuka"
- P247 (`internal/agent/drivers/mysql/promote_unlock_sign.go`, `textLockChanged`): "kunci promosi berubah selagi diperiksa; kunci tidak dibuka"
- P248 (`internal/agent/drivers/mysql/promote_unlock_sign.go`, `textCandidateOtherUUID`): "server di alamat kandidat ber-server_uuid %s, bukan %s yang tercatat saat kunci dipasang"
- P249, P245 (`internal/agent/drivers/mysql/sign.go`, `textSignOpenHeldRestart`): "Bila tanda itu tidak kunjung lepas, mulai ulang MySQL di server ini (semua sambungan berakhir)"
- P250 (`internal/agent/drivers/mysql/hold_command.go`, `textApprovedSetInvalid`): "set GTID kandidat yang disetujui tidak sah; kunci tidak dibuka"
- P251, P248 (`internal/agent/drivers/mysql/promote_unlock_sign.go`, `textCandidateElsewhere`): "kandidat tidak ditemukan di alamatnya: "
- P262, P263 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldLockHeld`): "sesi lain di MySQL server ini memegang kunci, jadi penguncian server ini menunggu %d detik lalu dibatalkan. Replikasi server ini sudah dihentikan. Tunggu sampai sesi itu berakhir (misalnya cadangan) lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu"
- P263 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldStopWaits`): "replikasi server ini belum berhenti: perintah berhentinya menunggu sesi lain di MySQL server ini yang memegang kunci (misalnya cadangan), dan sesudah %d detik tidak ditunggu lagi. Perintah itu tetap menunggu di server ini dan selesai sendiri begitu sesi itu berakhir; sebelum itu, penekanan lagi dijawab bahwa tanda pembuka tulis masih dipegang. Tunggu sampai sesi itu berakhir lalu tekan lagi, atau minta administrator MySQL mengakhiri sesi itu"
- P294 (`internal/agent/drivers/mysql/hold_command.go`, `textHoldSkipWarning`): "server ini sudah ditahan: replikasi dihentikan dan kunci baca-saja terpasang. Pengaman agar replikasi tidak berjalan sendiri sesudah MySQL dinyalakan ulang (skip_replica_start) tidak bisa disimpan: %s. Bila MySQL di server ini dinyalakan ulang, replikasinya berjalan lagi sampai penjaga agent menghentikannya pada putaran berikutnya". Tampil: peringatan (`warning`) di jawaban OK `mysql.holdCandidate`; benar untuk setiap sebab karena penjaga (`guardHeld`) menghentikan replikasi yang berjalan di replika yang ditahan di tiap putarannya.
- P295 (`internal/agent/drivers/mysql/hold_command.go`, `textRelockSkipWarning`): "server ini sudah dikunci baca-saja dan ditahan: penjaga agent menghentikan replikasinya bila berjalan. Pengaman agar replikasi tidak berjalan sendiri sesudah MySQL dinyalakan ulang (skip_replica_start) tidak bisa disimpan: %s. Bila MySQL di server ini dinyalakan ulang, replikasinya berjalan lagi sampai penjaga agent menghentikannya pada putaran berikutnya". Tampil: peringatan di jawaban OK `mysql.setReadOnly` on ("Kunci kembali") yang menahan replika dengan catatan promote.
- P296 (`internal/agent/drivers/mysql/promote.go`, `textSignHeldLeft`, baris log pekerjaan; berubah): "promote dibatalkan: %v. Promote ini tidak menjalankan penerimaan relay log kembali dan tidak mengubah atau menghapus catatan apa pun: server ini ditahan, punya catatan promote, atau catatannya tidak bisa dibaca" (+ akhiran bila thread SQL yang dijalankan relay log masih berjalan: ". Thread SQL yang dijalankan promote ini untuk menerapkan sisa relay log masih berjalan"). %v adalah P130. Tampil: promote menemukan tanda 'sedang membuka tulis' dipegang sambungan lain pada server yang ditahan atau punya catatan promote.
- P298 (`promote.go`, `textSignHeldPutBack`, log): "promote dibatalkan: %v. Promote ini sempat menghentikan penerimaan relay log (thread IO) dan sudah menjalankannya kembali; kunci, catatan dan bendera tidak diubah" (+ akhiran thread SQL). Tampil: tanda dipegang pada replika bersih (tanpa penahanan dan catatan promote, kedua bendera ON); hanya thread IO yang dijalankan kembali.
- P299 (`promote.go`, `textSignHeldPutBackFailed`, log): "promote dibatalkan: %v. Promote ini sempat menghentikan penerimaan relay log (thread IO), tetapi menjalankannya kembali gagal (%s): replikasi server ini berhenti. Tekan \"Start replika\" di halaman replika ini; bila hanya \"Hentikan\" yang tampil, tekan itu dulu" (+ akhiran thread SQL). Tampil: seperti P298 tetapi START REPLICA IO_THREAD gagal.
- P300 (`promote.go`, `textSignHeldNothingBack`, log): "promote dibatalkan: %v. Promote ini tidak menjalankan penerimaan relay log kembali: tidak ada yang dihentikannya yang bisa dikembalikan dengan aman (penerimaan sudah berhenti sebelum promote ini mulai, replikasi ikut dihentikan sesi lain, atau bendera baca-saja server ini tidak terbaca ON); tidak ada catatan yang diubah" (+ akhiran thread SQL). Tampil: tanda dipegang pada server tanpa penahanan dan catatan promote, tetapi salah satu syarat pengembalian tidak terpenuhi.
- P288 (`internal/agent/cli.go`, baris bantuan, berubah): `unlock-master [--ya] [--dir DIR]` kini "pada master: buka kunci master dan hapus kunci promosi; pada server lain: hanya hapus kunci promosi lama, sesudah bertanya; --ya: tanpa pertanyaan di bawah kunci promote sebuah kandidat". Tampil: `dbpanel agent` tanpa argumen atau dengan bantuan.
- P289 (`internal/agent/drivers/mysql/preflight.go`, `grantsReplicaText`): "akun %s belum punya semua hak yang dibutuhkan; jalankan pernyataan berikut sebagai root, semuanya dalam satu sesi (SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik replika ini sendiri), lalu periksa ulang". Tampil: pemeriksaan hak akun admin yang gagal pada server yang dipin sebagai replika, selagi GRANT biasa diterima MySQL (kedua bendera baca-saja tidak ON bersama); `FixSQL` diawali `SET SESSION sql_log_bin = 0`.
- P290 (`internal/panel/orchestrator/promote_decide.go`, `textHeldDespiteError`; baris log pekerjaan, level peringatan): "Agent menjawab dengan galat, tetapi server itu terbaca ditahan dan terkunci (kedua bendera ON, catatan tahan ada), jadi langkah ini dianggap selesai. Jawaban agent: %s" (%s: kalimat agent, diberi label "Pesan dari agent <server> (bukan dari panel)"). Muncul bila perintah tahan (`mysql.holdCandidate`: Batalkan promote, Buka master) atau penguncian ulang (`mysql.setReadOnly` dari Kunci kembali) dijawab galat oleh agent (P286, P287), dan pembacaan ulang kandidat di permintaan yang sama menunjukkan read_only dan super_read_only ON dan catatan tahan ada. Untuk Kunci kembali baris itu masuk ke log pekerjaan promote yang belum tuntas dengan kandidat itu, bila ada.
- P302 (`web/templates/server_detail.html`, kartu detail teknis server karantina; tidak ada di spek): "init_file milik operator berikut tidak dijalankan selama karantina (daftar dari agent <server>, bukan dari panel):" (sebelumnya tanpa kurung). Alasan "Kunci start: belum terjamin" dan kalimat agent tentang daftar koneksi yang tidak terbaca atau tidak lengkap kini diberi label "Pesan dari agent <server> (bukan dari panel): ".
- P331 (`internal/panel/web/handlers_oldmaster.go`, `msgConnsBusy`; daftar koneksi bila bacaan yang sama sedang berjalan, N5): `Daftar koneksi sedang dibaca oleh permintaan lain; muat ulang sebentar lagi.`
- P332 (`internal/panel/web/handlers_oldmaster.go`, `msgSalvageBusy`; daftar berkas data tertinggal bila bacaan yang sama sedang berjalan, N5): `Daftar berkas data tertinggal sedang dibaca oleh permintaan lain; muat ulang sebentar lagi.`
- P330 (`internal/panel/orchestrator/promote_refuse.go`, `textOtherOutside`; promote darurat ditolak karena server terdaftar di luar semua topologi, terikat pada master topologi ini, melaporkan pin master dan bisa ditulis, WB-3, N4 dan N9; nama server tiga kali; teks diubah dari bentuk pertama, lalu lagi untuk N9: Hapus server juga melepas pin peran): `Server %s terdaftar di panel tetapi bukan master atau replika topologi mana pun, melaporkan dirinya master (pin master) dan bisa ditulis, dan memuat transaksi dari master topologi ini, jadi mungkin sudah dijadikan master di luar panel; promote darurat ditolak agar tidak ada dua master yang bisa ditulis. Bila %s memang master baru yang dipakai aplikasi: jangan promote; memindahkan replika ke server itu dilakukan administrator MySQL, panel tidak punya langkah untuk itu. Bila %s bukan master baru dan tidak seharusnya terdaftar: tekan Hapus server di halaman server itu (kata sandi dan nama server diminta); server itu keluar dari panel, panel meminta agent-nya melepas pin perannya, dan MySQL-nya tidak diubah. Bila Anda root di server itu, ada jalan lain: sudo dbpanel agent set-role unassigned, yang hanya melepas pin. Kedua jalan itu tidak mengunci MySQL, jadi server itu tetap bisa ditulis, dan server tanpa pin boleh disiapkan ulang oleh panel (sesudah Hapus server: bila didaftarkan lagi), termasuk membuang semua datanya; jangan pakai keduanya di master yang dipakai aplikasi. Sesudah Hapus server, buka halaman ini lagi; sesudah perintah itu, tunggu laporan berikutnya dari agent-nya, lalu buka halaman ini lagi.`
- P333 (`internal/panel/web/handlers_promote.go`, `textOwnUnknown`; tidak ada di spek, N11; di baris kandidat dan di konfirmasi promote darurat bila panel tidak punya server uuid atau kumpulan transaksi master sehingga jumlah transaksi di luar master tidak bisa dihitung; peringatan, bukan penolakan): `Transaksi di luar master: tidak diketahui. Panel tidak punya server uuid atau kumpulan transaksi master, jadi tidak bisa memeriksa apakah replika ini memuat transaksi yang tidak ada di master; bila ada, transaksi itu menjadi bagian master baru.`
- P303 (`internal/panel/orchestrator/runner.go`, `textJobNotStored`; baris log pekerjaan dan teks job_update bila penyimpanan akhir pekerjaan gagal setelah 4 percobaan; tidak ada di spek): "Pekerjaan ini sudah berakhir, tetapi panel gagal mencatat akhirnya di penyimpanannya (disk penuh atau basis data panel terkunci). Sampai dicatat, panel masih menganggap pekerjaan ini berjalan dan menolak tombol yang menunggu pekerjaan ini selesai. Perbaiki penyimpanannya, lalu mulai ulang panel: sudo systemctl restart dbpanel-panel; sesudahnya pekerjaan ini ditandai gagal dan tombolnya kembali."
- P301 (`internal/panel/orchestrator/promote_sentbox.go`, `pinNotHostPort`; bentuk ketiga sumber pin di dalam P291, tidak ada di spek): "terbaca tetapi bukan alamat host:port yang sah (nilainya tidak ditampilkan)". Muncul bila sumber pin yang dilaporkan master lama bukan host:port yang sah (`orchestrator.HostPortPin`); teks agent itu tidak masuk ke kalimat panel.
- P291 (`internal/panel/orchestrator/promote_sentbox.go`, `textSentPinUnmatched`; kotak di halaman pekerjaan promote yang terkirim, dan jawaban "Ulangi dari tahap ini"): "Master lama %s dipin karantina di servernya, tetapi sumber pinnya %s, bukan %s (%s, alamat kandidat seperti yang dikenal panel); panel tidak menemukan promote yang lebih baru di topologi ini. Karena itu tidak ada tindakan yang ditawarkan di sini dan \"Ulangi dari tahap ini\" belum bisa menuntaskan promote ini. Bila sumber itu sebenarnya kandidat yang ditulis lain, atau belum diisi: jalankan di server %s sudo dbpanel agent set-source %s, lalu tekan \"Ulangi dari tahap ini\". Bila server lain sudah menjadi master di luar panel, hubungi administrator MySQL." (sumber pin: `tidak diisi`, `terbaca <host:port>` bila pin itu host:port yang sah, atau P301 di bawah). Muncul bila kandidat terbaca bisa ditulis, master lama terbaca dipin karantina dengan sumber yang tidak sama dengan kandidat (dibandingkan apa adanya; hanya alamat kandidat milik panel sendiri yang diterjemahkan ke alamat IP, nama yang dipilih agent tidak pernah diterjemahkan; port 0 sebagai 3306). Bila penyimpanan tidak bisa menjawab apakah ada promote yang lebih baru, kotak ini tidak tampil dan jawabannya P199, dan data panel tidak menyimpan promote yang lebih baru di topologi itu (bila ada, tetap "digantikan").
- P292 (`internal/panel/grants/grants.go`, `TextReplicaGrant`; halaman server, kotak hak MySQL yang kurang): "Akun admin MySQL ini kurang hak. Jalankan pernyataan berikut di MySQL server ini (sebagai root), semuanya dalam satu sesi (SET SESSION sql_log_bin = 0 menjaga GRANT itu di luar log biner, supaya tidak menjadi transaksi milik replika ini sendiri), lalu klik Segarkan:" disusul `SET SESSION sql_log_bin = 0;` dan pernyataan GRANT. Muncul bila laporan agent terbaru memuat pin peran replika, server itu tidak terkunci untuk semua (bukan kedua bendera ON), dan ada GRANT yang kurang; resep yang sama dengan pemeriksaan agent (P289). Server yang terkunci memakai resep terkunci (P233), yang sudah memuat pernyataan yang sama.
- P293 (`internal/panel/orchestrator/create_replica.go`, `textWipeMaybeGone`; baris log peringatan pada Resync ulang): "Salinan gagal sesudah agent mulai bekerja di replika: database replika lama yang disebut tadi (%s) mungkin sudah dibuang dari server itu, karena pembuangan berjalan sebelum salinan dimulai." (%s: daftar database yang akan dibuang). Muncul bila langkah salin gagal, Resync ulang dengan daftar buang tidak kosong, dan agent sudah mulai bekerja (pekerjaan agent dimulai atau disambung) atau jawaban atas perintah mulainya hilang sesudah dikirim (batas waktu atau sambungan putus); tidak muncul bila agent menolak perintahnya sebelum mulai, atau bila perintah itu tidak pernah terkirim karena agent sedang offline.
- P297 (`internal/panel/orchestrator/promote_decide.go`, `textHeldWarning`; baris log pekerjaan, level peringatan): "Agent menahan dan mengunci server itu, tetapi memberi peringatan. Peringatan agent: %s" (%s: kalimat peringatan agent, berlabel dan terpotong seperti teks agent lain). Muncul bila perintah tahan atau kunci kembali dijawab OK dengan peringatan (P294, P295): pada Batalkan promote, Buka master, Kunci kembali pada kandidat promote yang belum selesai, dan langkah mengunci tujuan pada Buat replika dan Resync ulang.
- P264, P158 (`internal/agent/drivers/mysql/promote.go`, `textLockedNoChannelUnproved`): "server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Langkah berikutnya ada di halaman pekerjaan promote itu di panel"
- P265, P182 (`internal/agent/drivers/mysql/promoting_guard.go`, `textPromotingHeldUnassigned`): "server ini menyimpan catatan promote yang belum selesai (master lama %s, sejak %s): server ini mungkin sudah menerima tulis sebagai master baru, jadi perintah %s ditolak supaya tulisan itu tidak hilang. Langkah berikutnya ada di halaman pekerjaan promote itu di panel. Jangan jalankan sudo dbpanel agent set-role quarantined di server ini selama promote itu belum berakhir di panel: sesudahnya promote itu tidak bisa dituntaskan"
- P266, P264 (`internal/agent/drivers/mysql/promote.go`, `oldStateSilent`): "tidak menjawab dari server ini"

**Id tanpa konstanta (tidak disalin di atas)**
- Teks dirakit di dalam fungsi atau ditulis langsung di panggilan log, bukan konstanta: P114, P115, P122, P132, P155, P238, P244, P239 (kalimat di `ErrHeldNoAccount`), P267 sampai P277. Teksnya ada di README di bagian Promote ("Bila promote gagal", "Replika yang ditahan").
- Id yang tidak punya teks sendiri di kode: P105, P109, P123 sampai P129, P141, P178, P207 sampai P209, P212 sampai P224, N4, N5.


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
