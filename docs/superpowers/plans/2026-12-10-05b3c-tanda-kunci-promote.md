# Plan 5b-3c: Promote Lock Marker (AG-1) and the Low Findings AG-2 … AG-8 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A hostile panel can no longer make two servers take writes as
master: the old master writes, in its own MySQL, which server may replace it
under one lock (a server_uuid, a random nonce and the MySQL start time), and
every candidate agent refuses to open writes unless that marker names it
under rules chosen by its own state; then the six small agent findings
AG-2, AG-4 … AG-8 are closed.

**Architecture:** The marker is a `GRANT SELECT` on a never-created schema
for `dbpanel_repl`, written by the old master's agent outside the binary log
under the promote lock file's flock, and read by the candidate with the
account it already uses (`SHOW GRANTS FOR CURRENT_USER()` on the same
connection as the flags, GTID set, `init_file`, `UNIX_TIMESTAMP()` and
`Uptime`). The candidate keeps its spent nonces on its own disk and carries
the current one in its promote record; whether it holds a live record of the
old master selects the finishing rule or the first-opening rule on every
path. Quarantine keeps the lock marker only when the old master's own agent
read the lock's candidate writable; every other quarantine leaves
`dbp-nobody`. No proto or panel code changes; on the panel side only README
and end-to-end tests change.

**Tech Stack:** Go 1.26, `CGO_ENABLED=0`, no new dependencies; MySQL 8.0.46
test server through `internal/agent/drivers/mysql/testmysql`; end-to-end
tests `internal/panel/e2e_*_test.go`.

**Spec:** `docs/superpowers/specs/2026-12-10-rencana-5b-3c-tanda-kunci-promote-design.md`
(revisi 4, approved by the owner 2026-12-10 with "ya" to both questions in
section 13: the start-time check is built, gated on U-AG1-5; AG-4 is built).
Binding: sections 2, 5, 6, 8, 9, 10, 12 and 14. The spec's line references
were read at head `e9f2ab4`; implementers re-check locations before editing.
Abbreviations as in the spec: `A/` = `internal/agent/drivers/mysql/`,
`P/` = `internal/panel/orchestrator/`.

## Global Constraints

- Go 1.26, `CGO_ENABLED=0` for builds, no new dependencies.
- Languages: code, comments, test names, commit messages and agent/panel
  log lines (slog and the English agent log sentences) are English;
  operator texts (agent texts shown in the panel, CLI output, README) are
  Indonesian, copied from the spec character for character.
- No model names, agent ids, session links, workspace or scratch paths in
  code, comments, documents or commit messages.
- **Trust model.** The agent enforces safety against a hostile panel (mTLS
  identity of the panel, no root on the server; it controls message order
  and timing and may replay any old planned promote to any server with any
  `OldSource`). Text from the agent is untrusted in the panel (labelled,
  bounded, escaped as today); the panel never branches on it beyond what it
  does today.
- **Never-outcomes** (a task that reaches one of these failed, whatever its
  tests say): two writable masters; data lost or diverged; a master left
  read-only with no working button and no named command; a half-done promote
  that cannot be finished; an operator text that is false in a reachable
  state or names an exit that does not exist there.
- **Unreadable is never "none".** Every read that fails or does not parse
  (marker grants, used-nonce list, promote record, lock file nonce, the
  quarantine keep bit) refuses or, for the keep bit, means "do not keep".
- **Text ids.** P264 (changed), P304 … P319, P321, P324 … P329, P334 as the
  spec reserves them (P327 was added while building C3); P320, P322, P323 and
  P330 … P333 are not used by this plan.
  Texts are copied verbatim from the spec into each task. A text an
  implementer must add beyond the plan gets the next free P id after P334,
  is listed in the task report, and must be true in every state it can
  appear in.
- **Measure first.** Task C1 measures U-AG1-1 … U-AG1-5 on real mysqld
  8.0.46 before any product code. **Stop rule:** if a measurement
  contradicts the spec, the task stops, changes no product code, and
  reports the measurement; nobody improvises a different mechanism.
- **Real-mysqld tests:** every command that starts mysqld runs under
  `flock` on the shared mysqld test lock
  (the shared mysqld test lock path given in the dispatch, written below as
  `flock <lock>`), always with a `-run` pattern,
  `-timeout 9m`, one mysqld-using process at a time, foreground only. Never
  `pkill`/`killall` mysqld; never run the whole driver package (it takes
  over an hour).
- **Code exploration (project rule):** run `graphify query "<question>"`
  before the first grep or source read; read raw files only for lines the
  graph or an earlier read located; `graphify path`/`graphify explain` for
  relationships and concepts. After changing code: `graphify update .`.
- **Changelog:** each finished task adds one row to `CHANGELOG.md` under a
  new heading `### Bagian C (tanda kunci promote)`, with the next free
  0.2.x number (the first is 0.2.83), the task id, and a one-line Indonesian
  summary; the summary table's "cabang kerja" range is moved up to match.
- **One worker at a time;** each task leaves the tree green for the focused
  tests it names and for the gates below. Small commits; no amend, no
  force-push, no push unless the controller says so; commit trailers are
  given by the controller.
- **Gates (controller only, at checkpoints):** after C10 (end of part 1)
  and after C14 (end of part 2): `go test ./internal/agent/... ./internal/proto/... -race -short -timeout 120m`,
  `go test ./internal/panel/... -race -timeout 60m`, then `make test` and
  `make test-e2e`. A red gate goes back to the task that caused it.

## Review Focus

1. **Rule chosen by call site instead of by state** (spec section 14,
   mistake 1). Expected: a live record of this old master selects the
   finishing rule on `lockedVerdict`, `verifyOldSource`, `recheckOldSource`,
   `ownWritesRecheck` and `openNoChannel` alike; a promote whose opening
   statement failed after its record was written passes on the rerun and
   never shows P319. Test: Task C6 (`TestMarkerRuleByStateEveryPath`,
   `TestRerunAfterFailedOpeningNeverShowsP319`), Task C9
   (`TestE2EMarkerRerunAfterFailedOpening`).
2. **Unreadable read as "none"** (mistake 2). Expected: a corrupt used-nonce
   list refuses with P325; a `dbp-` grant that matches no form, two markers,
   a different user, (a) ≠ (c), or an unreadable start time refuses with P307
   under both rules; an unreadable keep bit means "write `dbp-nobody`".
   Test: Task C3 (`TestUsedNoncesCorruptIsError`), Task C4
   (`TestPeerMarkerUnreadableCases`), Task C6
   (`TestFinishingRuleUnreadableRefuses`), Task C7
   (`TestGuardQuarantinedUnreadableBitWritesNobody`).
3. **Ordering and atomicity** (mistake 3). Expected: the nonce is spent only
   by the record write (one file write), the record is written after the
   last recheck right before the opening statement, `ClearHoldAndPromoting`
   moves the nonce to the used list before it deletes the record, marker
   GRANTs run inside the lock file's flock with a statement timeout, and
   every lift goes through `liftGate`. Test: Task C3
   (`TestClearHoldAndPromotingSpendsNonceFirst`), Task C2
   (`TestMarkPromoteTimesOutAndReleases`, `TestMarkPromoteLiftsOnlyThroughGate`),
   Task C5 (`TestLockMarkerAndFileUnderOneFlock`), Task C6
   (`TestRecordWrittenAfterLastRecheck`, `TestAgentDeathBetweenRecordAndOpening`).
4. **The master's clock steps between lock and opening** on a master whose
   `init_file` names the start lock. Expected: one P321 refusal, the panel
   unlocks, and "Ulangi dari tahap ini" locks again with a fresh start time
   and passes; a master without the start lock is never affected. Test:
   Task C6 (`TestFirstOpeningStartTimeTolerance`), Task C2
   (`TestBootEpochStableWithinTwoSeconds`).
5. **Mixed versions** (old master agent with no marker, candidate record
   without a nonce, quarantine pin without the keep bit). Expected: first
   opening beside a marker-less master refuses with P305; a live record
   without a nonce finishes only beside no marker; an old quarantine pin
   reads "do not keep". Test: Task C3 (`TestPromotingWithoutNonceReads`),
   Task C6 (`TestFinishingRuleOldRecordOnlyWithoutMarker`), Task C7
   (`TestOldQuarantinePinReadsNoKeep`).

---

## Part 1: the lock marker (AG-1)

### Task C1: Measure U-AG1-1 … U-AG1-5 on real mysqld (no product code)

Spec 12 "Tugas pertama bagian 1". Test-only task.

**Files:**
- Create: `A/promote_marker_measure_test.go`

**Interfaces:**
- Consumes: `testmysql.Start(t, testmysql.Options{…})` (`A/testmysql/instance.go:81`).
- Produces: nothing for later tasks except the measured facts in the report; the test stays as a regression guard.

- [ ] **Step 1: Write `TestMarkerMeasurements`** with subtests, each on one 8.0.46 instance, the account created as `createReplUser` does (`REPLICATION SLAVE, BACKUP_ADMIN` on `dbpanel_repl@'%'` plus one more host row), and the marker name `dbp-` + 32 hex + `-` + 16 hex + `-` + 8 hex (62 characters):
  - `U1_ShowGrantsReadsMarker`: after `SET SESSION sql_log_bin=0; GRANT SELECT ON \`<name>\`.* TO dbpanel_repl@'%'`, a `dbpanel_repl` session that first sets `sql_quote_show_create=ON, sql_mode=''` sees exactly one grant line containing `` ON `<name>`.* `` in `SHOW GRANTS FOR CURRENT_USER()`; repeated with global `sql_mode` including `ANSI_QUOTES` and global `sql_quote_show_create=OFF`.
  - `U2_ReplAndDumpCannotGrant`: `dbpanel_repl` and a dump account (as `createAccount` makes it) get error 1044, 1045, 1227 or 1410 on `GRANT` and on `REVOKE` of that name.
  - `U3_NoBinlogAndReadOnlyRules`: `gtid_executed` and `SHOW MASTER STATUS` position unchanged by the GRANT with `sql_log_bin=0`; the GRANT by the admin account fails with `super_read_only=ON`, succeeds with only `read_only=ON`.
  - `U4_SurvivesRestart`: the grant is there after a mysqld restart.
  - `U5_StartTimeAndInitFile`: `dbpanel_repl` reads `@@global.init_file`, `UNIX_TIMESTAMP()` and `SHOW GLOBAL STATUS LIKE 'Uptime'`; with an `init_file` line naming a file `dbpanel-start-lock.sql` at start, `@@global.init_file` names it, and still names it after the line is removed from the config without restart; `UNIX_TIMESTAMP() - Uptime` read 5 times over 10 s varies by at most 2 s, and changes after a restart.
- [ ] **Step 2: Run** `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestMarkerMeasurements' -count=1 -timeout 9m` and record every subtest result with the values read.
- [ ] **Step 3: Stop rule.** U1 fails → stop: the plan halts and the owner is asked again (spec fallback (d)). U2, U3 or U4 fails → stop and report. U5 fails → stop and report; the controller then drops the start-time check (P321, the `<nyala>` part of the marker) from C2, C4 and C6 per spec 12 before those tasks start. Change no product code either way.
- [ ] **Step 4: Commit** `test(agent): measure the promote lock marker on real mysqld`.

### Task C2: Marker primitives (`A/promote_marker.go`)

Spec 5.1 (forms), 5.3 opening paragraph (`markPromote`), 5.4.

**Files:**
- Create: `A/promote_marker.go`, `A/promote_marker_test.go`

**Interfaces:**
- Consumes: `liftGate` (`A/lift.go:251-370`: `begin`, `tryGuard`), `accountHosts`, `openAdmin`, `replUserName`.
- Produces:
  ```go
  type markerKind int
  const (
      markerAbsent markerKind = iota // no dbp- grant at all
      markerLock                     // dbp-<uuid>-<nonce>-<boot>
      markerNobody                   // dbp-nobody
  )
  type promoteMarker struct {
      Kind  markerKind
      UUID  string // 32 lowercase hex, markerLock only
      Nonce string // 16 lowercase hex, markerLock only
      Boot  int64  // Unix seconds, markerLock only
  }
  const nobodyMarkerName = "dbp-nobody"
  func lockMarkerName(uuid, nonce string, boot int64) string
  func newLockNonce() (string, error)                                  // crypto/rand, 16 lowercase hex
  func parseMarkerGrants(lines []string) (promoteMarker, error)        // error: two dbp- grants, or a dbp- name matching no form
  func readBootEpoch(ctx context.Context, q queryRower) (int64, error) // UNIX_TIMESTAMP() - Uptime, one connection
  func sameBoot(a, b int64) bool                                       // |a-b| <= 2
  func markPromote(ctx context.Context, db *sql.DB, g *liftGate, name string, logf func(level, format string, args ...any)) error
  func readOwnMarker(ctx context.Context, db *sql.DB) (promoteMarker, error) // the marker on every dbpanel_repl host row; differing rows are an error
  ```
  `queryRower` is the existing interface the driver uses for `*sql.DB`/`*sql.Conn`, or a new one-method interface with `QueryRowContext` if none exists.

Rules: the server_uuid in the name is lowercase without hyphens; `Boot` is written as 8 lowercase hex digits. `markPromote` uses one admin connection with `SET SESSION sql_log_bin=0`, `lock_wait_timeout` and `max_execution_time` equal to the guard's (`A/promote_lock.go`), lifts only through `g.begin` and only when `super_read_only` reads ON, GRANTs `name` on each `accountHosts(dbpanel_repl)` row first, then REVOKEs every other `dbp-*` grant read on each row (a failure in between leaves two markers, never none), then re-reads: exactly one marker equal to `name` on every row, else an error.

- [ ] **Step 1: Write failing unit tests** in `A/promote_marker_test.go`:
  - `TestLockMarkerNameShape`: 62 characters, `dbp-` prefix, round trip through `parseMarkerGrants`.
  - `TestParseMarkerGrants`: absent; one lock; `dbp-nobody`; two `dbp-` grants → error; `dbp-xyz`, uppercase hex, 15-hex nonce, 7-hex boot → error; unrelated grants ignored; quoted with backticks and (from C1's ANSI_QUOTES result) double quotes.
  - `TestSameBoot`: 0, ±2 true; ±3 false.
  - `TestMarkPromoteLiftsOnlyThroughGate` (fake executor): `super_read_only` OFF → no `begin`; ON → exactly one `begin`, statements inside the hold; statement order `sql_log_bin=0`, GRANT each host, REVOKE the others, re-read.
  - `TestMarkPromoteTimesOutAndReleases` (fake): a GRANT that exceeds the session timeout returns an error and releases the lift hold.
  - `TestMarkPromoteVerifiesEveryHost` (fake): a re-read missing one host → error.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockMarkerNameShape|TestParseMarkerGrants|TestSameBoot|TestMarkPromote' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** the interfaces above in `A/promote_marker.go`.
- [ ] **Step 3: Real mysqld:** `TestMarkPromoteReal` (writes a lock marker on a writable instance, then `dbp-nobody` under `super_read_only=ON` through a real `liftGate`, `readOwnMarker` and a `dbpanel_repl` `SHOW GRANTS` agree each time; `gtid_executed` unchanged); `TestBootEpochStableWithinTwoSeconds`. Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestMarkPromoteReal|TestBootEpochStable|TestLockMarkerNameShape|TestParseMarkerGrants|TestSameBoot|TestMarkPromote' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): promote lock marker primitives`.

### Task C3: Nonce in the promote record, used-nonce list, live record

Spec 5.1 ("Catatan promote membawa nomor", "Nomor terpakai", "Catatan hidup").

**Files:**
- Modify: `A/promote_files.go` (`Promoting`, `promotingJSON` `:194-275`, `Promoted`), `A/hold.go` (`ClearHoldAndPromoting` `:187`)
- Test: `A/promote_files_test.go`, `A/hold_test.go`

**Interfaces:**
- Consumes: none from earlier tasks.
- Produces:
  ```go
  // Promoting gains:
  Nonce string // json "nonce,omitempty"; "" for emergency and older agents
  const UsedNoncesFile = "promote-used-nonces"
  func (p *Pins) NonceUsed(nonce string) (bool, error)   // in the list, or the nonce of the record on file; a list that exists but does not parse is an error
  func (p *Pins) addUsedNonce(nonce string) error        // append, written like a pin file, never pruned
  func (p *Pins) LiveRecord(oldSource string) (Promoting, bool, error)
  ```
  `LiveRecord` is true only when the record exists, names `oldSource` (`peerKey` form, case-insensitive as today), the role is replica, and no `Promoted` record names the same old source with `At` equal or later than the record's `At`. A record or `Promoted` file that cannot be read is an error, never false.
- `ClearHoldAndPromoting` (all four callers: `finishPromote`, `clearHeld`, `SetRole(master)`, `settleRebuilt`): reads the record; if it carries a nonce, `addUsedNonce` first; on failure it returns the error and deletes nothing.

- [ ] **Step 1: Failing tests:** `TestPromotingWithoutNonceReads` (an older agent's record reads with `Nonce==""`); `TestNonceUsedFromRecordAndList`; `TestUsedNoncesMissingIsEmpty`; `TestUsedNoncesCorruptIsError`; `TestClearHoldAndPromotingSpendsNonceFirst` (list write fails → record still on disk, error returned; then succeeds → nonce in list, record gone); `TestLiveRecordCases` (missing, other old source, role master, `Promoted` same source newer, `Promoted` older, `Promoted` other source, unreadable record → error). Run `go test ./internal/agent/drivers/mysql/ -run 'TestPromotingWithoutNonce|TestNonceUsed|TestUsedNonces|TestClearHoldAndPromotingSpends|TestLiveRecordCases' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same command → PASS; regression `-run 'TestHold|TestPromoteFiles|TestPins' -count=1 -timeout 9m` (under the flock if any of them start mysqld).
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): promote record carries the lock nonce; spent nonces kept on disk`.

### Task C4: Marked peer read (`A/peer.go`)

Spec 5.2, first paragraph.

**Files:**
- Modify: `A/peer.go` (`readPeerWith` `:67`, `ReadPeerSign` `:173`, `PeerState`)
- Test: `A/peer_test.go`

**Interfaces:**
- Consumes (C2): `parseMarkerGrants`, `readBootEpoch`, `promoteMarker`.
- Produces:
  ```go
  // PeerState gains:
  MarkerA, MarkerC promoteMarker
  MarkerUser       string // CURRENT_USER() as read
  InitFile         string // @@global.init_file
  BootEpoch        int64  // UNIX_TIMESTAMP() - Uptime on the peer
  MarkerErr        error  // non-nil: the marker read is unreadable (see markerReadable)
  func readPeerMarked(ctx context.Context, c proto.PeerCred, timeout time.Duration, sign string) PeerState
  func (st PeerState) markerReadable() (promoteMarker, error) // MarkerErr, user not dbpanel_repl, A != C
  func startLockInitFile(initFile string) bool               // base name == StartLockFile
  ```
  Order on one connection: unlock sign (when `sign != ""`), marker (a), flags, GTID set, `init_file`, `UNIX_TIMESTAMP()`, `Uptime` (b), marker (c). Session set first: `sql_quote_show_create=ON`, `sql_mode=''`. Existing readers stay unchanged; later tasks switch the promote paths to `readPeerMarked`.

Cause strings for P307 come from here, verbatim from the spec: `dibaca dengan akun %s, bukan dbpanel_repl`, `dua pembacaan berbeda`, `lebih dari satu tanda`, `tanda rusak`, `waktu nyala MySQL tidak bisa dibaca`, or the read error.

- [ ] **Step 1: Failing tests** (fake MySQL or real, as `A/peer_test.go` does today): `TestPeerMarkerUnreadableCases` (each cause above gives `markerReadable` an error with that exact cause); `TestPeerMarkedReadsOneConnection` (one connection, the order above); `TestStartLockInitFile` (`/etc/mysql/dbpanel-start-lock.sql` true, `""` false, `/x/other.sql` false, `/x/dbpanel-start-lock.sql.bak` false). Run with the flock if real: `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPeerMarker|TestPeerMarked|TestStartLockInitFile' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression `-run 'TestPeer|TestReadPeer' -count=1 -timeout 9m`.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): read the old master's lock marker with its flags`.

### Task C4b: Clearing a record that is unreadable, or whose nonce cannot be listed

Spec 5.6 (Klarifikasi 2026-12-10). Builds on C3 (`ClearHoldAndPromoting`, `errPromoteRecordUnreadable`, `errUsedNoncesUnreadable`, P327 in `clearHeld`/`SetRole(master)`/`settleRebuilt`, P184 in `clearHeld`) and C4 (`readPeerMarked`).

**Files:**
- Modify: `A/promote.go` (`finishPromote` `:1652-1693`, the "sudah dipromosikan" path `:100-122` with `promotedSince` `:197`), `A/pins.go` (`SetRole` `:535-575`, `settleRebuilt` `:815-849`), `A/hold.go` (`ClearHoldAndPromoting` `:191`)
- Test: `A/promote_test.go`, `A/pins_test.go`, `A/hold_test.go`

**Interfaces:**
- Consumes (C3): `ClearHoldAndPromoting`, `addUsedNonce`, `errPromoteRecordUnreadable`, `errUsedNoncesUnreadable`, `usedNoncesText`; (C4): `readPeerMarked`, `markerReadable`; (C2): `markerLock`.
- Produces: `func (d *Driver) clearAfterPromote(ctx context.Context, p proto.PromoteParams, selfUUID string) error` — `ClearHoldAndPromoting`; on `errPromoteRecordUnreadable`, reads `p.OldSource`'s marker: lock marker for `selfUUID` → `addUsedNonce(nonce)` then remove the hold and the record without reading the record; `dbp-nobody`, absent, or a lock marker for another uuid → remove both; marker unreadable or old master unreachable → nothing removed, P328. `func (p *Pins) clearHoldAndPromotingUnread() error` (removes hold then record, no read; only `clearAfterPromote` calls it).

Rules:
- Case 1: `finishPromote` and the "sudah dipromosikan" path both call `clearAfterPromote` whenever a promote record is on file; a used-nonce list error returns P327 (`usedNoncesText`). The already-promoted answer otherwise stays as today.
- Case 2: as `clearAfterPromote` above, in both paths.
- Case 1 pairing (review I-1): on the "sudah dipromosikan" path an unreadable record is cleared through the marker only when its file mtime is not later than the promoted record's `At` (whole seconds) and a readable hold names the same old source; otherwise no marker is read, nothing is removed, P329. A readable record naming another old source is left with the hold. `finishPromote` keeps its binding to `p.OldSource`.
- P335 (not in the spec): `set-role master` that fails after the role is written (other than P329) prints `Peran server ini sudah master, tetapi menghapus catatan promote dan catatan tahan belum selesai: %v`.
- Case 3: `SetRole(master)` with an unreadable record: role already written, nothing removed, P329 (CLI prints it, exit 1).
- Case 4: `settleRebuilt` with an unreadable record: nothing removed, role stays quarantined, P334.
- **Stop and report** if re-running `sudo dbpanel agent set-role master` on a server already pinned master does not reach the clear again, or if neither "Ulangi dari tahap ini" on the failed job nor the button the job was started with ("Bangun ulang sebagai replika" for a rebuilt old master, "Resync ulang" for a held candidate) is offered again after a failed `settleRebuilt` (then P334 would name a false exit). Checked: a rebuilt old master is not offered "Resync ulang" (its replica page hides it), which is why P334 names both buttons.

| Id | Text |
|---|---|
| P328 | `promote ke server ini sudah tuntas dan server ini sudah master yang bisa ditulis, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), dan master lama %s tidak bisa dibaca (%s) untuk memastikan tanda kuncinya tidak lagi menunjuk server ini; catatan itu dibiarkan dan tidak ada yang dibatalkan. Bila master lama itu menyala lagi: tekan "Ulangi dari tahap ini" di halaman pekerjaan promote ini. Bila master lama itu tidak akan menyala lagi: di server ini sebagai root, pindahkan berkas itu ke luar direktori agent (jangan hapus isinya), lalu tekan "Ulangi dari tahap ini"` |
| P329 | `Peran server ini sudah master, tetapi catatan promote di server ini (berkas %s) tidak bisa dibaca (%v), jadi catatan itu dan catatan tahan dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu jalankan lagi: sudo dbpanel agent set-role master` |
| P334 | `Data server ini sudah disalin ulang, tetapi catatan promote lama di server ini (berkas %s) tidak bisa dibaca (%v), jadi server ini tetap dipin karantina dan catatan itu dibiarkan. Sebagai root di server ini: pindahkan berkas itu ke luar direktori agent (jangan hapus isinya; simpan untuk administrator), lalu ulangi pekerjaan yang tadi gagal: tekan "Ulangi dari tahap ini" di halaman pekerjaan itu, atau mulai lagi dari halaman server ini dengan tombol yang tadi dipakai ("Bangun ulang sebagai replika" atau "Resync ulang")` |

- [ ] **Step 1: Failing tests:** `TestFinishPromoteListUnreadableP327ThenRepeatClears` (list corrupt → P327, record kept; list repaired, promote repeated → the "sudah dipromosikan" path clears the record); `TestFinishPromoteRecordUnreadableSpendsMarkerNonce` (old master's marker lock(me, n) → n in the list, record and hold gone); `TestFinishPromoteRecordUnreadableNobodyClears` (`dbp-nobody`, absent, lock for another uuid → cleared, list unchanged); `TestFinishPromoteRecordUnreadableOldMasterUnreadableP328` (P328 verbatim, files unchanged); `TestAlreadyPromotedRetriesClear`; `TestSetRoleMasterRecordUnreadableP329` (role master, record and hold unchanged); `TestSettleRebuiltRecordUnreadableP334` (role quarantined, files unchanged); `TestNoSilentDropOfUnreadableRecord` (no path removes an unreadable record without the marker read). Run `go test ./internal/agent/drivers/mysql/ -run 'TestFinishPromote(List|Record)|TestAlreadyPromotedRetriesClear|TestSetRoleMasterRecordUnreadable|TestSettleRebuiltRecordUnreadable|TestNoSilentDrop' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPromoteResumes|TestPromoteRerun|TestSettleRebuilt|TestSetRole' -count=1 -timeout 9m`.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `fix(agent): an unreadable promote record is cleared only when its nonce cannot be replayed`.

### Task C5: Master writes the marker: lock and opening

Spec 5.3 items 1, 2 and "Satu aturan"; P310.

**Files:**
- Modify: `A/promote_lock.go` (`lockForPromote` `:215`, `takeLock` `:325`), `A/promote_files.go` (`PromoteLock`, `lockJSON` `:114-153`), `A/promote_unlock_sign.go` (`openUnderSign` `:124`)
- Test: `A/promote_lock_test.go`, `A/promote_lock_sign_test.go`

**Interfaces:**
- Consumes (C2): `newLockNonce`, `readBootEpoch`, `lockMarkerName`, `nobodyMarkerName`, `markPromote`.
- Produces: `PromoteLock.Nonce string` (json `nonce,omitempty`), `PromoteLock.Boot int64` (json `boot,omitempty`); `func (d *Driver) markNobodyIfUnlocked(ctx context.Context, db *sql.DB) error` (takes the lock file's flock, writes `dbp-nobody` only when no lock file stands; used by C5, C8).

Rules: in `takeLock`, after every existing refusal and inside one hold of the lock file's flock: new nonce, read the start time on the admin connection, `markPromote(lockMarkerName(candUUID, nonce, boot))`, then write the lock file with `Nonce` and `Boot`; release; then `LockWrites`. A marker error refuses with P310 before the lock file is written (the "bad_params means not locked" contract, `A/promote_lock.go:287-299`). `openUnderSign`: after `OpenWrites` and the lock file's removal, still holding the unlock sign, `markNobodyIfUnlocked`; its error is only logged.

| Id | Text | State | Exit named |
|---|---|---|---|
| P310 | `tanda kunci promote untuk kandidat %s tidak bisa dipasang di MySQL server ini (%s); master tidak dikunci` | lock marker cannot be written | job fails at the lock step; "Ulangi dari tahap ini" (exists) |

- [ ] **Step 1: Failing tests:** `TestLockWritesMarkerBeforeLockFile` (fake: marker GRANT precedes the lock file write; lock file holds nonce and boot; two locks give two nonces); `TestLockMarkerFailureRefusesP310` (P310 verbatim, no lock file, no `LockWrites`); `TestLockMarkerAndFileUnderOneFlock` (a concurrent `markNobodyIfUnlocked` cannot interleave between marker and lock file); `TestOpenUnderSignWritesNobody` (after open; an error is logged and the opening still succeeds; a new lock file present → no write). Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockWritesMarker|TestLockMarkerFailure|TestLockMarkerAndFile|TestOpenUnderSignWritesNobody' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromote|TestPromoteLock|TestUnlockPromote' -count=1 -timeout 9m`. Candidates do not read the marker yet, so every promote test stays green.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): the old master writes the promote lock marker with its lock`.

### Task C6a: Candidate rule selector and the first-opening rule

Spec 5.2 ("Pemilih", "Tidak ada catatan hidup"), texts P304, P305, P306, P307, P319, P321, P324, P325.

**Files:**
- Create: `A/promote_marker_rules.go`, `A/promote_marker_rules_test.go`
- Modify: `A/promote.go` (`lockedVerdict` `:556-582`, `verifyOldSource` `:1313-1330`, `recheckOldSource` `:1439-1456`)
- Test: `A/promote_test.go` (fake executors default to "lock marker for me, fresh nonce, no start lock")

**Interfaces:**
- Consumes (C3): `Pins.LiveRecord`, `Pins.NonceUsed`. (C4): `readPeerMarked`, `markerReadable`, `startLockInitFile`. (C2): `sameBoot`.
- Produces:
  ```go
  type markerRule int
  const (ruleFirstOpening markerRule = iota; ruleFinishing)
  // markerRuleFor reads the promote record once per run: ruleFinishing with
  // the record when it is live for p.OldSource, else ruleFirstOpening.
  func (d *Driver) markerRuleFor(p proto.PromoteParams) (markerRule, Promoting, error)
  // firstOpeningCheck is nil or the refusal text (P304, P305, P307, P319, P321, P324, P325).
  func (d *Driver) firstOpeningCheck(st PeerState, selfUUID, key string, lastRead bool) error
  ```
  `selfUUID` is this server's server_uuid, read once per run. `lastRead` selects P307's second form.

Rules: a planned `lockedVerdict`, `verifyOldSource` and `recheckOldSource` call `markerRuleFor` first and use `readPeerMarked`; under `ruleFirstOpening` they require all of: lock marker with this server's uuid (lock marker for another uuid → P304, `dbp-nobody` → P324, absent → P305, unreadable → P307), nonce not used (P319; list unreadable → P325), and, when `startLockInitFile(st.InitFile)`, `sameBoot(marker.Boot, st.BootEpoch)` (else P321). In `recheckOldSource`, any change between the first and the last read → P306, then the existing `restore`. `ruleFinishing` is wired in C6b; until then these three functions keep today's behaviour under it.

| Id | Text |
|---|---|
| P304 | `tanda kunci promote di master lama %s menunjuk %s, bukan server ini: master itu dikunci untuk promote ke server lain. Promote ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini: promote ke server lain itu mungkin sedang berjalan. Langkah berikutnya ada di halaman pekerjaan promote ini di panel` |
| P305 | `master lama %s terkunci, tetapi tidak menyimpan tanda kunci promote: agent di master itu versi lama, atau kuncinya dipasang sebelum agent itu diperbarui. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Perbarui agent di master lama itu (Pasang ulang agent di halaman servernya); bila halaman pekerjaan ini lalu menampilkan "Buka kunci promote", tekan tombol itu; sesudah itu jalankan promote terencana lagi` |
| P306 | `tanda kunci promote di master lama %s berubah saat diperiksa terakhir sebelum tulis dibuka (terbaca %s, lalu %s); promote dibatalkan` |
| P307 (first read) | `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote ditolak dan tidak ada yang diubah di server ini. Bila ini berulang, periksa agent dan MySQL di master lama itu; promote replika lain bisa dijalankan dari halaman masternya` |
| P307 (last read) | `tanda kunci promote di master lama %s tidak bisa dibaca (%s); promote dibatalkan` |
| P319 | `tanda kunci promote di master lama %s menyebut kunci yang sudah dipakai server ini untuk promote yang lebih dulu, yang sudah selesai atau dibatalkan; promote ditolak dan tidak ada yang diubah di server ini. Promote baru ke server ini membutuhkan kunci baru: jalankan promote terencana lagi dari halaman masternya. Bila master lama itu sudah dikarantina, server ini tidak dipromote darinya` |
| P321 | `MySQL master lama %s menyala ulang dengan kunci start karantina sesudah kunci promote ini dipasang: master itu kemungkinan sudah dikarantina. Promote terencana ke server ini ditolak dan tidak ada yang diubah di server ini. Jangan buka kunci master lama itu dengan tangan karena penolakan ini. Bila master itu memang masih master, panel membuka kuncinya (atau tekan "Buka kunci promote" bila ditawarkan), lalu "Ulangi dari tahap ini" memasang kunci baru` |
| P324 | `master lama %s tidak dikunci untuk server ini (tanda kunci promote-nya menunjuk tidak satu server pun): kunci promote-nya sudah dibuka, atau master itu sudah dikarantina karena server lain menjadi master. Promote ditolak; server ini tidak diubah dan tetap replika master lama itu. Bila master itu masih master: jalankan promote terencana lagi dari halaman masternya. Bila server lain sudah menjadi master lewat panel: buka halaman replika server ini; bila barisnya "Perlu diarahkan ulang", tekan "Arahkan sekarang". Bila server lain dijadikan master dengan perintah root di luar panel: hubungi administrator MySQL untuk menyambungkan server ini ke master baru itu. Jangan jadikan server ini master` |
| P325 | `daftar kunci promote yang sudah dipakai server ini (%s) tidak bisa dibaca (%v); tanpa daftar itu agent tidak bisa memastikan kunci ini belum pernah dipakai. Promote ditolak dan tidak ada yang diubah di server ini. Jangan hapus atau ganti berkas itu dengan salinan lama. Jalankan promote terencana ke replika lain dari halaman masternya, atau minta administrator memeriksa disk server ini` |

`%s` for a marker reads `kunci untuk server lain (server_uuid <uuid>)`, `kunci untuk server ini`, or `tidak satu server pun`; nonce and start time never appear.

- [ ] **Step 1: Failing tests:** `TestFirstOpeningCheckTable` (every marker form × nonce used/unused/list unreadable × init_file with/without start lock × boot same/±3 s → the exact text, verbatim); `TestFirstOpeningStartTimeTolerance` (±2 s pass, ±3 s P321, no start lock ignores boot); `TestVariantsRefusedFirstOpening` (AG-1 variants 1 and 2 with fakes: P304, P324); `TestRecheckMarkerChangeP306`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestFirstOpeningCheck|TestFirstOpeningStartTime|TestVariantsRefused|TestRecheckMarkerChange' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement;** switch every existing fake promote executor's default to the passing marker.
- [ ] **Step 3:** Same → PASS; regression `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPromotePlanned|TestPromoteSign|TestPromoteOpen' -count=1 -timeout 9m` (real masters now write markers, so real promotes pass).
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): a candidate opens writes only under a lock marker for itself`.

### Task C6b: Finishing rule, record placement, P264 and P308

Spec 5.2 ("Ada catatan hidup", "Kapan catatan ditulis", "Urutan yang harus lolos"), 5.5 S3/S5, texts P264 (changed), P308, P309.

**Files:**
- Modify: `A/promote.go` (`lockedVerdict`, `verifyOldSource`, `recheckOldSource`, `ownWritesRecheck` `:653-672`, `oldMasterProof` `:741-757`, `openNoChannel` `:391-423`, `openOwnWrites` `:605-644`, `openWrites` `:1160-1192`, `checkResume` `:880-930`, `textLockedNoChannelUnproved` `:696-698`), `A/promote_open.go` (`writeOpeningMarker` `:112`)
- Test: `A/promote_test.go`, `A/promote_resume_test.go`, `A/promote_open_test.go`

**Interfaces:**
- Consumes (C6a): `markerRuleFor`, `firstOpeningCheck`; (C3): `Promoting.Nonce`.
- Produces:
  ```go
  // finishingCheck: ok when the marker is a lock marker with selfUUID and rec.Nonce
  // (rec.Nonce != ""), or absent; else state is P309 (or the P308 marker %s).
  func finishingCheck(st PeerState, selfUUID string, rec Promoting) (ok bool, state string, err error)
  ```

Rules:
- The selector runs on every one of the five paths; under `ruleFinishing` neither the used list nor `init_file` is read.
- The promote record is written, with the nonce of the lock marker it passed, after the last read under the write-open sign passed and right before the opening statement, on every planned opening path. `openWrites` already does this (`:1175` after `recheckOldSource` `:1161`); the implementer checks `openNoChannel` and `openOwnWrites` and moves `writeOpeningMarker` only if it is earlier there. `openOwnWrites` and `openNoChannel` keep the existing record's nonce; emergency records carry `""`.
- `checkResume` writes the nonce of the marker when the marker names this server, never as a condition.
- Under `ruleFinishing`, an unreadable marker refuses with P307 on every path (own-writes branch and `openNoChannel` included), never P308 or P264 (spec 5.2, clarification 2026-12-10).

| Id | Text |
|---|---|
| P308 | `server ini memuat transaksi yang tidak ada di master lama %s (%s), dan tanda kunci promote master lama itu menunjuk %s, bukan kunci promote ini: kuncinya sudah dibuka, master itu sudah dikarantina, atau dikunci untuk server lain. Promote tidak dilanjutkan dan tidak ada yang diubah. Jangan kunci, buka kunci, atau jalankan replikasi di kedua server dengan tangan. Bila master lama itu sudah dikarantina dan tidak ada server lain yang menjadi master, server ini dijadikan master dengan jalan root di panduan panel "Replika yang ditahan sesudah promote batal"; bila tidak, hubungi administrator MySQL untuk mencocokkan data kedua server` |
| P309 (state inside P264) | `tidak lagi dikunci untuk promote ini (tanda kuncinya menunjuk %s)` |
| P264 (changed, whole) | `server ini terkunci (read_only=ON, super_read_only=ON) dan tidak punya kanal replikasi, tetapi menyimpan catatan promote dari %s; agent ini tidak bisa membuktikan bahwa promote itu boleh dituntaskan, karena master lama itu %s; promote tidak dilanjutkan dan tidak ada yang diubah. Bila server ini master baru (aplikasi sudah menulis ke sini) dan master lama itu sudah dikarantina: administrator MySQL menjadikan server ini master dengan sudo dbpanel agent set-role master, lalu sudo dbpanel agent unlock-master, di server ini; jangan pakai "Resync ulang", yang menyalin ulang server ini dari master yang dicatat panel dan membuang tulisan yang sudah masuk ke sini. Bila server lain yang menjadi master baru, ikuti jalan keluar di halaman replika server ini di panel ("Resync ulang" selagi master itu menyala)` |

- [ ] **Step 1: Failing tests:** `TestMarkerRuleByStateEveryPath` (for each of the five paths: live record present → finishing rule, absent → first-opening rule; a path that reads the used list under a live record fails the test); `TestRerunAfterFailedOpeningNeverShowsP319` (record with n written, opening statement fails with the keep text, rerun: `lockedVerdict` and `verifyOldSource` pass on lock(me, n)); `TestRecordWrittenAfterLastRecheck` (a `restore` after a failing last read leaves no record and n unused); `TestAgentDeathBetweenRecordAndOpening` (crash point `before-open`, restart, rerun finishes; P319 never appears); `TestFinishingRuleOldRecordOnlyWithoutMarker`; `TestFinishingRuleUnreadableRefuses` (each of the five paths, each P307 cause: P307 verbatim, no P308, no P264); `TestOpenNoChannelNobodyP264` (P264 whole, verbatim, with P309); `TestOwnWritesNobodyP308`; `TestCheckResumeStoresNonceNotRequired`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestMarkerRuleByState|TestRerunAfterFailedOpening|TestRecordWrittenAfterLastRecheck|TestAgentDeathBetween|TestFinishingRule|TestOpenNoChannelNobody|TestOwnWritesNobody|TestCheckResumeStoresNonce' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPromoteResumes|TestPromoteRerun|TestResumeUnproved|TestOpenNoChannel|TestOpenOwnWrites' -count=1 -timeout 9m`.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): a candidate with a live promote record finishes only under its own lock`.

### Task C6c: Re-key a never-opened candidate to the new lock (P326)

Spec 5.2 "Penggantian nomor (revisi 4)"; section 6 row 20.

**Files:**
- Modify: `A/promote_marker_rules.go`, `A/promote.go` (the selector's callers)
- Test: `A/promote_marker_rules_test.go`

**Interfaces:**
- Consumes (C3): `addUsedNonce`, `WritePromoting`; (C6a, C6b): `markerRuleFor`, `firstOpeningCheck`, `finishingCheck`; existing `ownWrites`.
- Produces: `func (d *Driver) rekeyRecord(j *jobs.Job, db *sql.DB, st PeerState, selfUUID string, rec Promoting, key string) (rekeyed bool, err error)`

Rules: state = live record with nonce n, lock marker for this server with nonce n2 ≠ n. Re-key only when, on the same read: n2 passes every first-opening condition; both local flags ON; `ownWrites` against the old master's GTID set just read is empty (old master unreadable → no re-key). Order: `addUsedNonce(n)`, then the record rewritten with n2 (one file write), then P326 in the job log at info. Either write failing → refuse with its error, old record kept. Then the run continues under the first-opening rule. Own transactions → P308 (C6b). Any other failed condition refuses with the first-opening rule's text for that cause: old master's GTID set or marker unreadable → P307; n2 used → P319; start time → P321; P304 never (spec 5.2, clarification 2026-12-10). Local flags not both ON on the re-key's own read (step 1, `resumeOpen`, already required both ON): the re-key does nothing (no nonce moved, record untouched) and the call is classified by the observed state as step 1 would: `read_only` ON with `super_read_only` OFF → `textPromoteAppsLocked` (existing, `A/promote.go:678-681`); writable → the existing `checkResume` / rule 1a path with its own text. Never P304 (spec 5.2, clarification 2026-12-10).

| Id | Text |
|---|---|
| P326 (job log, info) | `catatan promote dari master lama %s berasal dari kunci promote sebelumnya yang sudah dibuka; server ini masih baca-saja dan tidak memuat transaksi sendiri, jadi catatan itu dipindah ke kunci promote yang baru dan promote dilanjutkan sebagai promote baru` |

- [ ] **Step 1: Failing tests:** `TestRekeyNeverOpenedCandidate` (n into the list before the record write, P326 verbatim, then first opening passes); `TestRekeyRefusedWithOwnWrites` (P308); `TestRekeyRefusedOldMasterUnreadable` (P307 verbatim, never P304), `TestRekeyRefusedMarkerUnreadable` (P307), `TestRekeyRefusedUsedN2` (P319), `TestRekeyRefusedStartTime` (P321), `TestRekeyNeverShowsP304` (every refusal cell of the table); `TestRekeyFlagsAppsOnlyLockedRefuses` (`textPromoteAppsLocked`) and `TestRekeyFlagsWritableTakesResumePath` (`checkResume` / rule 1a), each asserting the promote record and the used-nonce list are unchanged; `TestRekeyWriteFailureKeepsRecord`; `TestReplayOldLockNoRekey` (marker still n → finishing rule, no re-key). Run `go test ./internal/agent/drivers/mysql/ -run 'TestRekey|TestReplayOldLockNoRekey' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): move a never-opened candidate's record to the new lock`.

### Task C7: Quarantine keeps or clears the marker

Spec 5.3 items 3, 4, 5; 5.4; section 6 rows 1, 5, 6, 10-12, 18.

**Files:**
- Modify: `A/promote_lock.go` (`guardPromotedStep` `:1173`, `selfQuarantine` `:1365-1397`, the listed-replica and both `quarantineNeeded` callers), `A/quarantine.go` (`quarantine` `:84-190`, `requarantine` `:194`, `guardQuarantined` `:293-450`), `A/pins.go` (`SetRole` `:535-575`, `settleRebuilt` `:815-840`), the rebuild caller of `settleRebuilt`
- Test: `A/quarantine_test.go`, `A/promote_lock_test.go`, `A/pins_test.go`

**Interfaces:**
- Consumes (C2): `markPromote`, `readOwnMarker`, `nobodyMarkerName`; (C5): `PromoteLock.Nonce`.
- Produces:
  ```go
  const QuarantineKeepMarkerFile = "quarantine-keep-marker"
  func (p *Pins) SetQuarantineKeepsMarker() error      // written after the quarantine role pin
  func (p *Pins) QuarantineKeepsMarker() (bool, error) // missing → false; unreadable → error (callers treat as false)
  func (p *Pins) clearQuarantineKeepsMarker() error    // before any role change away from quarantined, and in settleRebuilt
  func (d *Driver) selfQuarantine(ctx context.Context, newSource, addr string, keepMarker bool) (proto.StartLockState, error)
  ```

Rules:
- `keepMarker` is true only when M's own agent, with MySQL up, read the standing lock's candidate writable at the lock's recorded address with server_uuid equal to `CandidateUUID`: in `guardPromotedStep`, and in `mysql.quarantine` when `lockedFor` holds (`A/quarantine.go:97-110`) and the quarantine's own read of the new master at the lock address meets the same condition. Every other caller passes false.
- With `keepMarker`: role pin, then the bit, no marker write, no lift. Without: with MySQL up and M writable, `dbp-nobody` then `persistReadOnly`; M locked: `persistReadOnly` then `dbp-nobody` through `liftGate`. A marker error never fails the quarantine (logged).
- `guardQuarantined`, each round with MySQL answering and the lift gate free: bit missing, unreadable, or an older agent's pin, and marker is a lock marker or unreadable → `dbp-nobody` through `liftGate`; `dbp-nobody` and absent are left. The marker is read first, so a normal round neither writes nor lifts.
- Leaving quarantine (`SetRole` from quarantined, `settleRebuilt`) clears the bit; the end of a rebuild writes `dbp-nobody` while the rebuild's lift holds; errors are logged.

- [ ] **Step 1: Failing tests:** `TestGuardPromotedStepKeepsMarker`; `TestPanelQuarantineKeepsMarkerOnlyOnOwnRead` (lockedFor and candidate writable at lock address with lock uuid → keep; candidate read-only, other uuid, other address, MySQL down, no lock → `dbp-nobody`); `TestQuarantineOtherCallersWriteNobody` (listed replica, both `quarantineNeeded`, root `set-role quarantined`; writable M without lift, locked M through `liftGate`); `TestGuardQuarantinedUnreadableBitWritesNobody`; `TestOldQuarantinePinReadsNoKeep`; `TestGuardQuarantinedNormalRoundNoWrite`; `TestLeaveQuarantineClearsBit`; `TestRebuildEndWritesNobody`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestGuardPromotedStepKeeps|TestPanelQuarantineKeeps|TestQuarantineOtherCallers|TestGuardQuarantined(Unreadable|NormalRound)|TestOldQuarantinePin|TestLeaveQuarantine|TestRebuildEndWritesNobody' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; real: `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestQuarantine|TestSelfQuarantine|TestSettleRebuilt|TestRequarantine' -count=1 -timeout 9m`, and `TestMarkerQuarantineMySQLDownReal` (new: lock for A, MySQL down, quarantine under X, MySQL starts with the start lock: A's first opening gets P321 before the guard round, `dbp-nobody` after it).
- [ ] **Step 4: Keep the panel e2e green here, not later.** Run, one pattern per run under the flock, `TestE2ERootQuarantinesOpenedCandidate`, `TestE2ELockedCandidateWithoutChannelHasAnExit`, `TestE2EContinuePromoteWithCandidateWrites` in `./internal/panel/` with `-count=1 -timeout 9m`. A test that finished through the agent in a state of section 6 row 6 or 7 is changed in this task to take the root path its text names (P264 or P308), and the change is listed in the report.
- [ ] **Step 5:** `graphify update .`; CHANGELOG row; commit `feat(agent): quarantine keeps the lock marker only for the candidate it read writable`.

### Task C7b: No server keeps a lock marker its own agent did not write

Added during execution (review of C7, ruling R203). Spec 5.3 item 5 and the 6.1 row "Bekas karantina, dibangun ulang → nobody", extended to every copy of a donor's accounts.

**Files:**
- Modify: `A/rebuild_load.go`, `A/dump.go`, `A/clone.go` (the end of a load when the server is not quarantined), `A/quarantine.go` (`settleMarkerStep`), `A/pins.go` / `internal/agent/cli.go` (`SetRole` from quarantined by root)
- Test: `A/quarantine_marker_test.go`, `internal/agent/cli_test.go`

**Interfaces:**
- Consumes (C2): `readOwnMarker`, `markPromote`; (C7): `settleMarkerStep`, `markNobodyQuarantined`, the marker back-off.

Rules:
- A full dump or a clone copies the donor's `dbpanel_repl` grants, and with them the donor's marker. After every load that can copy accounts (first install of a replica, ordinary resync, rebuild; quarantined or not), the loaded server ends with `dbp-nobody` or no marker before the job reports success. The marker is read first; `dbp-nobody`, absent, or no `dbpanel_repl` account are left alone with no write and no lift; a lock marker or an unreadable marker is reset to `dbp-nobody` through the lift gate without the server ever being writable. A failed reset fails the job with a text that names a real exit (repeat the job; the server stays a non-writable replica), never a silent pass.
- If the agent dies between the load and the reset, the next run of the same job, or the replica's regular guard round, performs it; state which, and test it.
- Root `set-role` away from quarantined (to replica, master or unassigned) performs the same marker step first; on failure it prints the text and still follows the existing rule for whether the role changes (state which, and why that is safe).
- When the `dbpanel_repl` account is absent, privilege rows for a `dbp-` schema left without an account (which a later `CREATE USER` would inherit) are treated as an unreadable marker, not as "no marker".

- [ ] **Step 1: Failing tests:** `TestReplicaLoadEndsWithNoCopiedLockMarker` (full dump and clone of a never-quarantined replica whose donor carries a lock marker: end marker `dbp-nobody`, zero lifts when the donor carries `dbp-nobody`, the server never writable); `TestReplicaLoadMarkerResetFailureFailsJob`; `TestReplicaLoadDiedBeforeResetIsRepaired`; `TestRootSetRoleFromQuarantinedResetsMarker`; `TestOrphanMarkerRowsReadAsUnreadable`.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression: rebuild (dump, clone), settle, quarantine-marker and set-role groups, split to stay under 9 minutes each.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): a loaded server never keeps a lock marker copied from its donor`.

### Task C8: CLI `lock-master` and `unlock-master` write `dbp-nobody`

Spec 5.3 items 6, 7; 5.5 S4; texts P316, P317.

**Files:**
- Modify: `internal/agent/cli.go` (`lock-master` `:940-990`, `unlock-master` `:1020-1130`)
- Test: `internal/agent/cli_test.go`

**Interfaces:**
- Consumes (C5): `markNobodyIfUnlocked`; (C2): `markPromote`, `newLiftGate` path as the driver builds it.

Rules: `lock-master`: one flock hold: read the lock; a candidate lock stands → existing refusal, marker and flags untouched; else `dbp-nobody` (lift through `liftGate` only when `super_read_only` is already ON). Then `LockWrites` and `WriteLockIfNone` as today; a candidate lock that appeared in between is left with its marker (existing message, exit 1). A `dbp-nobody` error prints P317 and the lock is still taken. `unlock-master` on a master: after `OpenWrites` and the lock's removal, `markNobodyIfUnlocked`; an error prints P316 after the existing done message, the result is unchanged.

| Id | Text |
|---|---|
| P316 | `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); server ini tetap bisa ditulis. Tanda itu diganti saat server ini dikunci lagi.` |
| P317 | `Perhatian: tanda kunci promote di MySQL server ini tidak bisa dikosongkan (%v); kunci ini tetap dipasang. Selama kunci ini berdiri, server yang terakhir disebut tanda itu mungkin masih bisa membuka tulis sebagai master baru. Buka kunci ini dengan sudo dbpanel agent unlock-master bila tidak lagi diperlukan.` |

- [ ] **Step 1: Failing tests:** `TestLockMasterWritesNobodyInFlock`; `TestLockMasterLeavesCandidateLock` (lock standing at start: no marker write; lock appearing between the two flock holds: candidate marker kept, exit 1); `TestLockMasterMarkerErrorP317`; `TestUnlockMasterWritesNobodyP316`. Run `go test ./internal/agent/ -run 'TestLockMaster|TestUnlockMasterWritesNobody' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** Same → PASS; regression `go test ./internal/agent/ -run 'TestCLI|TestUnlockMaster|TestLockMaster' -count=1 -timeout 9m`.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `feat(agent): lock-master and unlock-master clear the promote lock marker`.

### Task C9: End to end on real mysqld (panel package)

Spec 12 "mysqld sungguhan bagian 1", "Ujung ke ujung yang harus tetap lulus", "Ujung ke ujung baru bagian 1".

**Files:**
- Create: `internal/panel/e2e_5b3c_test.go`
- Modify: none expected (C7 already moved any test that ends at the root path)

**Interfaces:**
- Consumes: the e2e helpers in `internal/panel/e2e_helpers_test.go`; every agent change from C2 … C8.

- [ ] **Step 1: Write the new tests** (each with M, A, B on the rig): `TestE2EMarkerVariant1` (lock M for A through the panel, `mysql.promote` planned straight to B → P304, nothing changed, promote to A finishes); `TestE2EMarkerVariant2` (after a finished promote to A and M's quarantine, B not repointed gets a direct planned promote → P324); `TestE2EMarkerS1` (A set `unassigned`, claimed again as replica of M, planned promote with `OldSource` M → P319); `TestE2EMarkerS2` (M locked for A, root `set-role quarantined` on M, one guard round: A → P324; after an emergency promote through the panel, A's row reads "Perlu diarahkan ulang" and "Arahkan sekarang" succeeds); `TestE2EMarkerS5` (B held without a channel, M quarantined with M's agent stopped: B → P264, the replica page shows P134k, the root path `set-role master` + `unlock-master` on B finishes); `TestE2EMarkerOldMasterWithoutMarker` (marker revoked to stand in for an old agent: P305, the panel unlocks M, "Ulangi dari tahap ini" finishes); `TestE2EMarkerRerunAfterFailedOpening` (D2: the opening statement fails after the record, rerun finishes, no P319); `TestE2EMarkerRekeyAfterUnlock` (section 6 row 20: restore holds A with its record, the panel unlocks M, "Ulangi dari tahap ini" relocks, A re-keys with P326 in the job log and finishes); `TestE2EMarkerPanelQuarantineThenContinue` (normal promote with the panel's quarantine first, A re-locked, "Teruskan promote" finishes through the agent); `TestE2EMarkerReusedMasterNoRestart` (a server rebuilt from quarantine, promoted, then locked again without a MySQL restart: the next promote passes).
- [ ] **Step 2: Run each** `flock <lock> go test ./internal/panel/ -run 'TestE2EMarker<Name>' -count=1 -timeout 9m`; all PASS.
- [ ] **Step 3: Must stay green:** `flock <lock> go test ./internal/panel/ -run '<pattern>' -count=1 -timeout 9m` for, one pattern per run: `TestE2EOpenMasterLeavingCandidateWrites|TestE2EContinuePromoteWithCandidateWrites`, `TestE2ESilentContinuationStopsAndAsks|TestE2ELockedCandidateWithoutChannelHasAnExit`, `TestE2ECancelThenDiscardUnderRootApproval|TestE2ERootQuarantinesOpenedCandidate`, `TestE2EUnprovedOpeningFinishes|TestE2EKeptPromoteLockThenUnlockLock`, `TestE2EMasterWithPersistedReadOnly|TestE2EUnlockOfferedOnOneZeroCandidate`, `TestE2EPromotePlanned|TestE2EPromoteEmergency`. A red one here goes back to the task that changed its behaviour.
- [ ] **Step 4:** CHANGELOG row; commit `test(panel): end-to-end checks for the promote lock marker`.

### Task C9b: "Teruskan promote" finishes when the old master is already quarantined

**Why:** found by Task C9 (`TestE2EMarkerPanelQuarantineThenContinue`, skipped). Spec 6 row 5 and spec 12: an ordinary promote whose old master M was quarantined first (by the panel's quarantine step or by M's own guard, the lock marker kept), with the candidate A locked again holding its own transactions, is finished by **Teruskan promote**. The agent finishes it (finishing rule; proven by `TestE2EMarkerPanelQuarantineThenAgentFinishes`), but the panel refuses the button with the gate row "Pin master" (text G2a, fix G2f "Jalankan Siapkan master"), because M's live report reads pin `quarantined`. A half-done promote then has no panel button, and the fix text names an exit that does not exist.

**Files:**
- Modify: `internal/panel/orchestrator/gate.go`, `internal/panel/orchestrator/promote_decide.go` (and `promote_sent.go` only if the same gate blocks the same state there)
- Test: `internal/panel/orchestrator/` unit tests next to the existing gate tests; `internal/panel/e2e_5b3c_test.go` (remove the skip)

**Required behaviour:**
- For the continuation of a promote job that was already sent to the candidate ("Teruskan promote", and "Ulangi dari tahap ini" of the same sent job if the same row blocks it), the row "Pin master" is not red when M's agent is connected, its report is live and its pin is `quarantined`. Every other verdict of that row is unchanged (agent away G10a, report not live T23b, pin empty, pin unknown, pin `replica`).
- For a promote that was not sent yet (a fresh planned or emergency promote, and every other gated action) the row is unchanged: a quarantined M stays red.
- Nothing else in the gate changes. No agent code changes. The agent stays the judge: with M quarantined by root (`dbp-nobody`) the candidate's own refusal (P324 and its exit) is what the operator sees.
- After the relaxed gate the job runs to the end: its quarantine step meets an M that is already quarantined and must not fail on that.
- No new operator text is expected. If one is unavoidable the next free id is P346.

**Tests:**
- Unit, gate level: sent-job continuation with M pin `quarantined`, live: row not red. The same with M away, report not live, pin empty, pin unknown, pin `replica`: red with the text it has today. Fresh planned promote and fresh emergency promote with M pin `quarantined`: red as today.
- `TestE2EMarkerPanelQuarantineThenContinue`: the `t.Skipf` branch is removed; the test passes plain and with `-race` (job succeeds, no P304/P319/P324 in the log, A promoted with row 71... as the test already asserts, M quarantined, exactly one writable server).
- Must stay green, each run alone: `TestE2EContinuePromoteWithCandidateWrites`, `TestE2EOpenMasterLeavingCandidateWrites`, `TestE2ESilentContinuationStopsAndAsks`, `TestE2EPromotePlanned`, the orchestrator package's gate and promote unit tests.

**Stop rule:** if finishing needs an agent change, or the relaxed row would let the panel send anything other than the same promote to the same candidate of the same job, stop and report instead of widening.

### Task C10: README "Pembaruan" (P318)

Spec 9 P318; section 8.

**Files:**
- Modify: `README.md` (`## Pembaruan` `:5724`)

- [ ] **Step 1:** Add P318 as a new paragraph in "Pembaruan", verbatim: `**Sesudah memperbarui ke versi dengan tanda kunci promote.** Master yang dikunci untuk promote terencana kini mencatat di MySQL-nya sendiri server mana yang boleh menggantikannya, untuk kunci itu saja, dan kandidat menolak naik bila catatan itu menyebut server lain, kunci yang sudah dipakai, atau tidak ada. Perbarui agent di setiap server database sebelum promote terencana pertama; baris Versi agent menahan promote terencana sampai itu selesai. Selesaikan promote terencana yang masih berjalan sebelum memperbarui. Promote yang kuncinya dipasang sebelum agent master diperbarui ditolak kandidat sekali, dengan kalimat yang menyebut langkahnya: panel membuka kunci itu (atau tekan Buka kunci promote bila ditawarkan), lalu Ulangi dari tahap ini.`
- [ ] **Step 2:** CHANGELOG row; commit `docs: README for the promote lock marker`.

**Checkpoint (controller):** the gates in Global Constraints, end of part 1.

## Part 2: AG-2, AG-4 … AG-8

AG-3 stays a residual (spec 10, R6); no task.

### Task C11: AG-2: `setReadOnly{on:false}` under the unlock sign (P311)

Spec 10 AG-2.

**Files:**
- Modify: `A/` the `mysql.setReadOnly` handler (graph query: "setReadOnly on false master"), `A/promote_unlock_sign.go`
- Test: the handler's test file, `A/promote_lock_sign_test.go`

**Interfaces:**
- Consumes: `promoteMu`, `signPromoteUnlock`, the lock file's flock, `OpenWrites` (existing).

Rules: on a master, `setReadOnly{on:false}` takes `promoteMu`, then the unlock sign without waiting (held by another connection → P311), then the lock file's flock, re-reads the lock (standing → the existing lock refusal), then `OpenWrites` on the sign's session. Without a lock and with the sign free it opens as today.

| Id | Text |
|---|---|
| P311 | `tanda "sedang membuka kunci" di MySQL server ini dipegang sambungan lain (id %d): agent sedang membuka kunci promote-nya sendiri, atau sambungan lain memakai nama itu; MySQL tidak dibuka. Coba lagi sebentar lagi; bila tetap ditolak, jalankan di server ini: sudo dbpanel agent unlock-master` |

- [ ] **Step 1: Failing tests:** `TestSetReadOnlyOffTakesSignAndFlock` (order), `TestSetReadOnlyOffSignHeldP311`, `TestSetReadOnlyOffLockAppearedRefuses`. `go test ./internal/agent/drivers/mysql/ -run 'TestSetReadOnlyOff' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EMasterWithPersistedReadOnly' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `fix(agent): opening a master's writes takes the unlock sign and the lock flock`.

### Task C12: AG-4: a writable listed replica keeps the lock unless the master has its own transactions (P312, P313)

Spec 10 AG-4 (owner: "ya").

**Files:**
- Modify: `A/promote_lock.go` (`listedVerdict`, the guard's keep path, `unlockPromote`)
- Test: `A/promote_lock_test.go`

Rules: `listedVerdict` gains "the master holds transactions of its own". Without them, a writable listed replica keeps the lock (guard: P312; `mysql.unlockPromote`: P313) and is not counted as a replica; the guard no longer opens on its own in that state.

| Id | Text |
|---|---|
| P312 | `replika %s terbaca bisa ditulis, dan master ini belum memuat transaksi sendiri, jadi tidak bisa dipastikan replika itu bukan master baru; kunci dipertahankan. Bila replika itu menjadi master lewat promote darurat, biarkan master ini terkunci dan karantina di server ini dengan: sudo dbpanel agent set-role quarantined. Bila bukan, kunci penuh replika itu ("Kunci kembali" di halaman replikanya bila terdaftar di panel), atau, bila server itu sudah tidak dipakai, hapus dari daftar di server ini dengan: sudo dbpanel agent forget-replica <host>; sesudah itu master ini membuka kuncinya sendiri pada pemeriksaan berikutnya (tiap menit)` |
| P313 | kepala dan dua kalimat tengah P312, dengan `kunci tidak dibuka` sebagai ganti `kunci dipertahankan`, dan penutup `; sesudah itu tekan "Buka kunci promote" lagi` (spec wording; the implementer builds it from P312 and quotes the result in the report) |

- [ ] **Step 1: Failing tests:** `TestListedWritableNoOwnTxKeepsLockP312`, `TestUnlockPromoteListedWritableP313`, `TestListedWritableWithOwnTxUnchanged`. `go test ./internal/agent/drivers/mysql/ -run 'TestListedWritable|TestUnlockPromoteListedWritable' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EKeptPromoteLockThenUnlockLock' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `fix(agent): a writable listed replica keeps the lock when the master has no writes of its own`.

### Task C13: AG-5 and AG-8: panel text cleaned in `Pair`; malformed-message warnings rate-limited

Spec 10 AG-5, AG-8.

**Files:**
- Modify: `internal/agent/pair.go`, `internal/agent/session.go` (`busyWarnEvery` `:104-128`)
- Test: `internal/agent/pair_test.go`, `internal/agent/session_test.go`

Rules: `Pair` removes control and bidi characters from the panel's error text and `resp.Status` and cuts them to the panel's `agentText` limit; malformed-message warnings use the same limiter as the busy warning.

- [ ] **Step 1: Failing tests:** `TestPairStripsControlAndBidi`, `TestPairCutsLongText`, `TestMalformedWarningRateLimited`. `go test ./internal/agent/ -run 'TestPairStrips|TestPairCuts|TestMalformedWarning' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `fix(agent): clean panel text in pairing and limit malformed-message warnings`.

### Task C14: AG-6 and AG-7: CLI `set-role` texts (P314, P315)

Spec 10 AG-6, AG-7.

**Files:**
- Modify: `internal/agent/cli.go` (`set-role`, `cliMySQLHost`, C2/C5 prompts)
- Test: `internal/agent/cli_test.go`

Rules: when `cliMySQLHost` fails, `set-role master` from `unassigned` asks C5 with P314 printed before C1; `--ya` still skips; MySQL that is not running is still not asked about. When the pin cannot be read, C2 is replaced by P315.

| Id | Text |
|---|---|
| P314 | `MySQL server ini tidak bisa diperiksa (%v), jadi tidak diketahui apakah ia masih mengikuti master lain.` |
| P315 | `Setelah perintah ini: dalam beberapa detik agent membuat MySQL server ini baca-saja (read-only) dan memasang kunci start; aplikasi tidak bisa menulis ke server ini, juga sesudah MySQL di-restart. Jalankan hanya di master lama, sesudah server lain menjadi master. Untuk membatalkan: kembalikan peran server ini seperti sebelumnya dengan sudo dbpanel agent set-role <peran>; jadikan master hanya bila server ini tidak mengikuti master lain.` |

- [ ] **Step 1: Failing tests:** `TestSetRoleMasterUnreadableMySQLAsksP314`, `TestSetRoleMasterYaSkipsP314`, `TestSetRoleQuarantinedUnreadablePinP315`. `go test ./internal/agent/ -run 'TestSetRoleMasterUnreadable|TestSetRoleMasterYa|TestSetRoleQuarantinedUnreadablePin' -race -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3:** → PASS.
- [ ] **Step 4:** `graphify update .`; CHANGELOG row; commit `fix(agent): set-role says when MySQL or the pin cannot be read`.

**Checkpoint (controller):** the gates in Global Constraints, end of part 2.

## Self-review

- **Spec coverage.** 5.1 → C2, C3; 5.6 → C4b; 5.2 → C4, C6a, C6b, C6c; 5.3 items 1-2 → C5, items 3-5 → C7, items 6-7 → C8; 5.4 → C2 (`liftGate` only), C7; 5.5 S1-S5 → C6a, C7, C8, C9; section 6 rows → C9; section 8 versions → Review Focus 5; section 9 texts → C5, C6a-c, C8, C10; section 10 → C11-C14 (AG-3 none); section 12 measurements → C1, unit → C2-C8, real/e2e → C9; section 14 → Review Focus 1-3 with named tests.
- **Proportion.** Signatures, rules, test names and assertions only; no bodies.
- **Open items:** none; O1 and O2 are settled by the spec's 5.2 clarifications of 2026-12-10.
