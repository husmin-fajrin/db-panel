# Plan 5b-3d: Candidate Claim on the Old Master and Root Consent for Former Replicas (AG2-1, AG2-2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A hostile panel (with or without one extra machine on the database
network) can no longer make two servers take writes: a former replica becomes
a writable master only after root's `sudo dbpanel agent set-role master` on
that server (part A), and a planned-promote candidate opens writes only after
it has claimed the old master's lock and read the old master's secret lease
free, while the old master opens itself only through the unbroken session
that holds that lease (part B); plus the four Low findings AG2-4, AG2-5, AG2-6
and PC2-1 (part C).

**Architecture:** Part A: the agent computes "former replica" evidence on an
`unassigned` server (E1 source pin, E2 new `former-replica` record, E3
replication channel, E4 read-only with foreign GTIDs; unreadable counts as
present) and refuses `mysql.configure{master}`, `mysql.setReadOnly{off}` and a
Bootstrap master pin while it stands; `set-role master` asks P394 and clears
E2. Part B: `lockForPromote` takes the MySQL named lock `dbp-sewa-<nonce>` on
a dedicated admin session (the lease) before writing the 64-character marker
`dbp-<uuid>-<nonce>-<boot>-u` and locking; a lease guard goroutine marks the
lock file `Claimed` and releases the lease the moment `dbpanel_promote_claim`
is held; every self-opening path runs its claim checks under the lock file's
flock and opens on the lease session only. The candidate takes
`dbpanel_promote_claim` on the old master, waits (≤ 20 s) for the lease to be
free, re-reads, writes its record, re-checks on the claim session and opens,
releasing the claim only after the opening statement. Root's `unlock-master`
writes `dbp-nobody` first and demands a free claim, with a typed
"buka paksa" last resort. The panel learns the claimed state from a new
status field and shows P403 instead of **Buka kunci promote**.

**Tech Stack:** Go 1.26, `CGO_ENABLED=0`, no new dependencies; MySQL 8.0.46
test server through `internal/agent/drivers/mysql/testmysql`; panel
end-to-end tests `internal/panel/e2e_*_test.go` (new file
`internal/panel/e2e_5b3d_test.go`).

**Spec:** `docs/superpowers/specs/2026-12-11-rencana-5b-3d-klaim-kandidat-dan-persetujuan-root-design.md`
(revision 5). Owner decisions of 2026-12-12 (all four "ya", binding):
(1) emergency promote stays without a root step and network impersonation of
the old master is an accepted, documented limit (R-D1); (2) a restart of the
old master's agent or MySQL, or loss of the lease session, during a promote
lock leaves it locked until **Ulangi dari tahap ini** or `unlock-master`;
(3) AG2-5: the promote is refused before locking when a listed replica
answers but refuses login (P405); (4) the root-only typed "buka paksa" last
resort is built. Binding sections: 2, 3, 5, 6, 7, 8, 9, 10, 12, 13; section
15 lists the mistakes the reviewers look for. Abbreviations as in the spec:
`A/` = `internal/agent/drivers/mysql/`, `P/` = `internal/panel/orchestrator/`,
`W/` = `web/templates/`. Code locations below were read at `b43007c`;
implementers re-check them before editing.

## Global Constraints

- Go 1.26, `CGO_ENABLED=0` for builds, no new dependencies.
- Languages: code, comments, test names, commit messages and agent/panel log
  lines (slog) are English; operator texts (agent texts shown in the panel,
  CLI output, UI, README, Panduan) are Indonesian, copied from the spec
  character for character.
- No model names, agent ids, session links, workspace, `.superpowers` or
  scratch paths in code, comments, documents or commit messages.
- **Trust model.** The agent is safe against a hostile panel and a hostile
  network: the panel's mTLS identity, every password the panel stores
  (`dbpanel_repl` included), any other machine on the database network, but
  no root on a database server. Text from the agent is untrusted in the panel
  (labelled "Pesan dari agent <server> (bukan dari panel): ", bounded,
  escaped, as today); the panel never branches on its words beyond what it
  does today. Root on a database server is trusted.
- **Never-outcomes** (a task that reaches one failed, whatever its tests say):
  two masters taking writes; data lost or diverged; a master left read-only
  with no working button and no named working command; a half-done promote
  that cannot be finished; an operator text that is false in a reachable
  state, or that names an exit that does not exist or does not work as typed.
- **Unreadable is never "none".** Evidence that cannot be read (pin, E2
  record, replica status, GTID set) counts as present (P392e). `IS_FREE_LOCK`
  / `IS_USED_LOCK` returning NULL or an error counts as "not free" and "not
  mine" at every check (U-D16). A lock file that cannot be read never leads
  to an opening.
- **No lift in a planned promote.** No path added by this plan lifts
  `super_read_only` on a locked old master; the only lift left in part B is
  root's `unlock-master` writing `dbp-nobody` through the existing `liftGate`.
- **Named locks are taken with timeout 0, never waited on.** The only new
  waits are the candidate's ≤ 20 s poll for the lease and the CLI's ≤ 30 s
  poll for the claim; neither holds `promoteMu`, the flock or a question.
  The lease guard never takes `promoteMu` and never waits for the flock.
- **Exact values from the spec:** lease name `dbp-sewa-<nonce>` (nonce 16
  lowercase hex, 25 characters); claim name `dbpanel_promote_claim`; marker
  `dbp-<uuid32>-<nonce16>-<boot8>-u` (64 characters; U-D3 fallback
  `<boot6>`, 62); lease session `SET SESSION wait_timeout = 31536000`, pinged
  every 10 s; lease guard every 250 ms (U-D4 fallback 1 s); candidate polls
  the lease every 250 ms for at most 20 s (U-D4 fallback 1 s); CLI waits for
  the claim at most 30 s; guard re-lock `SET SESSION lock_wait_timeout = 2`;
  leftover-marker retry every 30 s; `OpenNeedsRoot` cut to 300 bytes;
  used-nonce list: 1 MiB to use a new nonce, 8 MiB hard cap for cleanup;
  `set-role master` greeting probe bound 5 s; promote margin (2 min) checked
  only while the lease is held.
- **Text ids.** P392 … P418 as the spec fixes them (P406 unused). Each task
  names its ids and the spec line where the wording is; the implementer
  copies it from there verbatim. Ids this plan adds (not in the spec, pending
  the controller's answer under "Spec questions"): **P419** (E2 write
  failure), **P420** (claimed variant of the panel's lock-kept notice),
  **P421 onward** (post-claim variants of last-read texts). An implementer
  who must add another text takes the next free id after the highest used,
  marks it "not in the spec", lists it in the task report, and makes it true
  in every state it can appear in, naming only exits that work there.
- **Measure first, stop rule.** Task 1 measures before any product code. If a
  measurement contradicts the spec, the task stops, changes no product code
  and reports; nobody improvises a different mechanism. Which later tasks
  stop is stated in Task 1.
- **Real-mysqld tests:** every command that starts mysqld runs under `flock`
  on the shared mysqld test lock (path given in the dispatch, written below
  as `flock <lock>`), always with a `-run` pattern and `-timeout 9m`, one
  mysqld-using process at a time, foreground only. Never `pkill`/`killall`
  mysqld; never run the whole driver package (it takes over an hour). If the
  controller names a gate log, wait for its `EXIT=` line before starting any
  mysqld. Only MySQL 8.0.46.
- **Code exploration (project rule):** run `graphify query "<question>"`
  before the first grep, search or source read; read raw files only for
  lines the graph or an earlier read located; `graphify path "<A>" "<B>"`
  for relationships, `graphify explain "<concept>"` for concepts. After
  changing code: `graphify update .`. This rule is repeated in every
  subagent prompt that explores code.
- **Panel tests:** focused `-run` tests, then the whole of each panel package
  touched once without `-race`, and the new tests with `-race`. A new gate
  text must be quoted in `W/panduan.html` and in README ("Memperbaiki baris
  merah"); `internal/panel/web/guide_readme_test.go` enforces it.
- **Docs placement (decided):** gate-row texts go to README and Panduan in
  the task that adds the row (the guard test demands it: Task 5); every
  other README/Panduan change (P397b, P409, the "Memperbaiki baris merah"
  entries for P392 … P418, the lock-model sentence, the R-D1 limit) is done
  in the closing docs Task 18. Commands quoted there are first run by the
  writer on a trial mysqld in a temp dir; quoted texts are copied from code.
- **Mixed versions** (spec 6.6): new proto fields are optional
  (`omitempty`, pointers where "not reported" must differ from "false");
  `proto.HealthSnapshot` stays comparable with `==`. Panel 0.2.0 with a new
  agent and the reverse keep working.
- **CHANGELOG:** one version row per task; the controller writes it (Task N
  is 0.2.(109+N): Task 1 = 0.2.110 … Task 18 = 0.2.127). Implementers do not
  edit `CHANGELOG.md`.
- **One worker at a time;** each task leaves the tree green for its focused
  tests and never weaker than before it (each task says why where it
  matters). Small commits; no amend, no force-push; commit trailers are given
  by the controller. Long gates are the controller's, at checkpoints.
- **Gates (controller only):** after Task 5 (part A), Task 11 (part B core),
  Task 15 (part B panel) and Task 18:
  `go test ./internal/agent/... ./internal/proto/... -race -short -timeout 120m`,
  `go test ./internal/panel/... -race -timeout 60m`,
  `go test -tags e2e_browser -run 'TestE2EBrowser' -timeout 20m ./internal/panel/`;
  after Task 15 and Task 18 also `make test` and `make test-e2e`. A red gate
  goes back to the task that caused it. A test red once for timing is rerun
  once and noted; red twice is the task's.

## Review Focus

1. **Lease guard starved by flock contention.** The guard's bounded re-lock
   (`lock_wait_timeout = 2`), an opening path or the CLI holds the lock
   file's flock for a while each round while a candidate holds the claim.
   Expected: the lease is released (and `Claimed` written) well inside the
   candidate's 20 s, every time; a busy flock only skips one 250 ms round.
   Test: Task 9 `TestLeaseReleasedWithin20sUnderFlockContention`.
2. **First guard round after an agent restart runs before the start
   settle.** Expected: no opening path (guard deadline, `mysql.unlockPromote`)
   can run on a lock with `ClaimRule` before `Claimed` (cause `agent menyala
   ulang`) is on disk; the deadline open is refused P400. Test: Task 9
   `TestNoOpenBeforeStartSettle`.
3. **A claim that blips** (candidate takes `dbpanel_promote_claim` and its
   session drops within one guard interval, e.g. a network hiccup). Expected:
   the candidate cancels with P398 before opening; if the guard never saw the
   claim, the old master still holds its lease and **Buka kunci promote** /
   the deadline open it as today; if it saw it, P403/P400 exits apply. No
   state where neither works. Test: Task 11 `TestClaimBlipLeavesMasterSelfOpenable`.
4. **"Batalkan promote" or the automatic undo after the claim.** Expected:
   the refusal (P400/P402) leads the job page to the P403 box with
   **Ulangi dari tahap ini** still offered, never to a generic failure
   without exits, and never to a **Buka kunci promote** button. Test: Task
   15 `TestCancelAfterClaimShowsP403AndRetry`.
5. **The panel's view of `PromoteLockClaimed` is stale or nil** right after a
   claimed failure (report not yet in, or an agent that does not report it).
   Expected: "Ulangi" decides on a fresh `mysql.status` of the old master; a
   status that cannot be read fails the step with an existing retryable text
   and the old master stays locked; it never relocks over a claimed lock and
   never sends a lock deadline then. Test: Task 15
   `TestPromoteRetryUnknownClaimSafe`.

---

## Task overview

| Task | Version | Part | Title | Gated by |
|---|---|---|---|---|
| 1 | 0.2.110 | – | Measurements on real mysqld; reinstall check | – |
| 2 | 0.2.111 | A | Former-replica record (E2) and evidence reader | – |
| 3 | 0.2.112 | A | Former-replica refusals in configure, setReadOnly, claimRole, Bootstrap | – |
| 4 | 0.2.113 | A | `set-role master` with evidence (P394, P411, P412) | – |
| 5 | 0.2.114 | A | Panel part A: gate row "Bekas replika", P397a, P393 sentence | – |
| 6 | 0.2.115 | C | AG2-4: used-nonce list caps | – |
| 7 | 0.2.116 | B | `-u` marker form, lease and claim primitives | U-D1, U-D2, U-D15 |
| 8 | 0.2.117 | B | Candidate: claim, lease wait, final read, recheck (6.2) | U-D1, U-D2, U-D15 |
| 9 | 0.2.118 | B | Lock file claim fields, lease guard, start settle, bounded re-lock | U-D1, U-D2, U-D15 (U-D10 fallback) |
| 10 | 0.2.119 | B | `lockForPromote` takes the lease and writes `-u` (P415, P416, P408) | U-D1, U-D2, U-D15 (U-D3 form) |
| 11 | 0.2.120 | B | Every self-opening path on the old master (6.4 (a)–(d), P400–P402) | U-D1, U-D2, U-D14, U-D15 |
| 12 | 0.2.121 | C | AG2-5: refuse the lock when a listed replica refuses login (P405) | U-D5 table |
| 13 | 0.2.122 | B | CLI `unlock-master` with a candidate lock (P404, P413, P414, P417) | U-D1, U-D2, U-D9, U-D15 |
| 14 | 0.2.123 | B | Leftover `-u` marker: retry, P418, lock refusals | as Task 13 |
| 15 | 0.2.124 | B | Panel part B: `PromoteLockClaimed`, P403, no relock while claimed | as Task 11 |
| 16 | 0.2.125 | C | AG2-6: install files written whole or not at all | – |
| 17 | 0.2.126 | C | PC2-1: token spent only with the certificate, audited (P410) | – |
| 18 | 0.2.127 | – | README, Panduan, guard test | – |

---

### Task 1: Measurements on real mysqld 8.0.46 (no product code)

Spec 12 (U-D1 … U-D16 as it now lists them: U-D12 and U-D13 are void and
recorded as such), 14 item 1, and the two exit checks of 14 item 16 that
later texts depend on. Test-only task.

**Files:**
- Create: `A/claim_measure_test.go`
- Create: `internal/panel/web/reinstall_binary_test.go`

**Interfaces:**
- Consumes: `testmysql.Start` (`A/testmysql/instance.go`), the account set-up
  `createReplUser` uses (`REPLICATION SLAVE, BACKUP_ADMIN` on `dbpanel_repl`),
  `LockWrites`, `ResetReplica`, `liftGate`, `ReadPeer`.
- Produces: the measured facts in the report and as comments at the top of
  `A/claim_measure_test.go` (value, date, mysqld version); the tests stay as
  regression guards. Later tasks read the "Results" list the controller
  copies into their briefs.

- [ ] **Step 1: Write `TestClaimMeasurements`** with one subtest per item, each on an 8.0.46 instance, `dbpanel_repl` created as the agent creates it, admin = the agent's admin account:
  - `UD1_NamedLocksUnderSuperReadOnly`: with `read_only` and `super_read_only` ON: `dbpanel_repl` `SELECT GET_LOCK('dbpanel_promote_claim',0)` = 1; admin `GET_LOCK('dbp-sewa-0123456789abcdef',0)` = 1; `dbpanel_repl` `IS_FREE_LOCK('dbp-sewa-0123456789abcdef')` = 0 and `IS_USED_LOCK(...)` = admin's `CONNECTION_ID()`; admin `SELECT USER, HOST FROM information_schema.PROCESSLIST WHERE ID = <repl id>` = `dbpanel_repl`, non-empty host.
  - `UD2_OnlyHolderOrSessionEndReleases`: `dbpanel_repl` `RELEASE_LOCK('dbp-sewa-…')` = 0 on the admin's lock and the lock stays; `dbpanel_repl` `KILL <admin id>` fails (record the errno); the lock is free after the holder's `RELEASE_LOCK`, after its connection closes, after admin `KILL` of a third session holding it, and after a mysqld restart; a new session of the holder's user does not hold it. Also measured, not asserted: seconds until mysqld frees a lock whose client vanished without closing (a TCP proxy that stops forwarding; cap the wait at 3 minutes and record "> 180 s" if reached).
  - `UD3_SixtyFourCharMarker`: `SET SESSION sql_log_bin=0; GRANT SELECT ON \`dbp-<32 hex>-<16 hex>-<8 hex>-u\`.* TO dbpanel_repl@'%'` succeeds; a `dbpanel_repl` session with `sql_quote_show_create=ON, sql_mode=''` sees exactly that name in `SHOW GRANTS FOR CURRENT_USER()`; still there after restart; the 5b-3c `lockMarkerRe` does not match it.
  - `UD4_PollingLoad`: 20 s of admin `IS_USED_LOCK('dbpanel_promote_claim')` every 250 ms plus `dbpanel_repl` `IS_FREE_LOCK('dbp-sewa-…')` every 250 ms; `Threads_running` sampled each 250 ms; record max and mean against an idle baseline.
  - `UD5_AnsweredClassification`: `ReadPeer` against: wrong password (expect 1045), user without access to a named db if a db is in the DSN (1044), a server requiring TLS the client cannot satisfy (2061 or the TLS error), a TLS failure after the greeting, a closed port, a listener that sends non-MySQL bytes, a blackhole (timeout). Record each `Err` and whether a MySQL greeting or error packet was seen.
  - `UD6_ReplicaReadOnlyPersisted`: a replica configured as `mysql.configure{replica}` does it: is `read_only` in `performance_schema.persisted_variables`? Record.
  - `UD7_GTIDShapes`: record `@@gtid_executed` raw text with transactions from two server_uuids, several intervals, after a restart (newlines, case, ranges); these strings become Task 2's fixtures.
  - `UD8_CloneKeepsChannel`: after `CLONE` into a recipient that had a channel, record whether `SHOW REPLICA STATUS` has a row.
  - `UD9_BackupLockVsLift`: a `dbpanel_repl` session holds `LOCK INSTANCE FOR BACKUP`; through a real `liftGate`, a marker GRANT and the put-back of `super_read_only=ON`: record whether each blocks; assert the lift path returns (error or success) within 12 s.
  - `UD10_SuperReadOnlyWithOpenTxn`: a SUPER session with an open uncommitted transaction; another session `SET SESSION lock_wait_timeout=2; SET GLOBAL super_read_only=ON`: record elapsed and error; then record whether the open transaction can commit.
  - `UD11_ResetReplicaAllClearsRow`: `ResetReplica(h)` leaves `SHOW REPLICA STATUS` empty.
  - `UD14_PinnedConnNoReconnect`: on a `*sql.Conn` holding `GET_LOCK('dbp-sewa-…',0)`, admin `KILL <its id>`; the next two statements on the `*sql.Conn` both fail; `SELECT IS_USED_LOCK('dbp-sewa-…') = CONNECTION_ID()` on any new connection is not 1.
  - `UD15_PersistSurvivesRestart`: `@@GLOBAL.persisted_globals_load` = 1; after `LockWrites` and a mysqld restart both flags read ON.
  - `UD16_NullOnError`: record what `IS_FREE_LOCK` / `IS_USED_LOCK` return for `NULL`, `''` and a 65-character name (NULL or error).
  - `UD12_UD13_Void`: `t.Skip("void in spec revision 5: no lift in a planned promote")`.
- [ ] **Step 2: Write `TestReinstallScriptReplacesAgentBinary`** in `internal/panel/web/` (D16 exit check for P408): render the script the panel serves for **Pasang ulang agent** on an already paired server and assert that it downloads `/agent/bin/<arch>` and installs it over the existing agent program path (not only when the file is missing). Record PASS or FAIL; FAIL is not a bug to fix here.
- [ ] **Step 3: Run** `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestClaimMeasurements' -count=1 -v -timeout 9m` (split by subtest pattern if needed) and `go test ./internal/panel/web/ -run 'TestReinstallScriptReplacesAgentBinary' -count=1 -v`. Record every value.
- [ ] **Step 4: Apply the stop rules and fallbacks** (report only; no product code):
  - **U-D1 or U-D2 fails → part B stops.** Tasks 7, 8, 9, 10, 11, 13, 14, 15 are not dispatched. The controller asks the owner: "Kunci bernama MySQL tidak berperilaku seperti yang diandalkan rancangan bagian B (hasil: …). Bagian B tidak bisa dibangun seperti disetujui. Lanjutkan bagian A dan C saja, lalu rancang ulang bagian B?" Tasks 2–6, 12, 16, 17 and the part A/C half of 18 continue.
  - **U-D15 fails** (flags not ON after restart with `persisted_globals_load` ON) → part B stops the same way and the owner is asked the same question with this result: the "restart leaves it locked" decision (owner decision 2) rests on it.
  - **U-D9: the lift path does not return within 12 s** → Task 13 and Task 14 stop before code; the owner is asked whether the always-working exit (P413 → P417) may rely on a different bound. Other part B tasks continue.
  - U-D3: 64 rejected or cut → Task 7 uses `dbp-<uuid32>-<nonce16>-<boot6>-u` (62 characters, told apart by `-u`).
  - U-D4: visible load → Tasks 8 and 9 use 1 s for both polls.
  - U-D5: an error that cannot be classed → Task 12 counts it as "answered" (P405, master stays writable).
  - U-D6: selects which restart checks Task 5's e2e test runs.
  - U-D7: a shape the parser cannot read → Task 2 counts it as unreadable (P392e).
  - U-D10: waits past `lock_wait_timeout` → Task 9 runs the re-lock with a 5 s context and `KILL QUERY <own id>` through the admin account.
  - U-D11: row still there → no change (E3 stays present; E2 already written).
  - U-D14: silent reconnect → no change (Task 11's ownership check is built anyway).
  - `TestReinstallScriptReplacesAgentBinary` FAIL → Task 10 uses the P408 fallback (see Spec question 9).
- [ ] **Step 5: Commit** `test(agent): measure named locks, lease and claim behaviour on real mysqld`.

---

## Part A: former replicas (AG2-1, R-190)

### Task 2: Former-replica record (E2) and evidence reader

Spec 5.1, 5.4, 13 (first two bullets). Not weaker than today: only adds a
record and refusals of `releaseRole`/`resetReplica` when the record cannot be
written.

**Files:**
- Create: `A/former_replica.go`, `A/former_replica_test.go`
- Modify: `A/replication.go` (`mysql.resetReplica` and `mysql.releaseRole` handlers, `:215-252`), `A/pins.go` (`SetRole` `:547`, `PromoteToMaster` `:668`)

**Interfaces:**
- Consumes: `readTrustedFile`, `writePin`, `syncDir` (`A/pins.go`), `rowQuerier` (`A/promote_lock.go:697`), `gtidset.go` parsing, `Pins.Source`.
- Produces:
  ```go
  const FormerReplicaFile = "former-replica" // in the pin directory, pin-file trust and write rules
  type FormerReplica struct {
      Source        string    // host:port read when written; "" allowed
      At            time.Time
      CandidateUUID string    // set only when unlock-master removed a claimed lock (Task 13, P392d)
  }
  func (p *Pins) WriteFormerReplica(fr FormerReplica) error
  func (p *Pins) ReadFormerReplica() (FormerReplica, bool, error) // untrusted or corrupt: error
  func (p *Pins) removeFormerReplicaLocked() error              // caller holds p.mu

  type EvidenceKind int
  const (
      EvidenceNone EvidenceKind = iota
      EvidenceChannel     // E3
      EvidenceUnreadable  // P392e
      EvidenceClaimedLock // E2 with CandidateUUID (P392d)
      EvidenceSourcePin   // E1
      EvidenceRecord      // E2
      EvidenceForeignGTID // E4
  )
  type ReplicaEvidence struct {
      Kind          EvidenceKind // the first present, in the order of the constants above
      Source        string       // E1 pin or E2 source
      At            time.Time    // E2
      CandidateUUID string       // P392d
      Err           error        // EvidenceUnreadable
  }
  func (e ReplicaEvidence) Has() bool
  func readEvidence(ctx context.Context, q rowQuerier, p *Pins) ReplicaEvidence
  func ReadReplicaEvidence(ctx context.Context, h Host, p *Pins) ReplicaEvidence // the CLI's entry; MySQL that does not answer: EvidenceUnreadable
  func (p *Pins) evidenceFilesLocked() ReplicaEvidence                         // E1, E2 only; caller holds p.mu
  func foreignGTID(gtidExecuted, selfUUID string) (bool, error)
  ```
  Read order (spec 5.1): MySQL first (E3 `SHOW REPLICA STATUS` has a row; then `read_only`, `gtid_executed`, `server_uuid` for E4, which counts only while `read_only` is ON), then files (E1 source pin, E2). Any read that fails → `EvidenceUnreadable` with the error, unless E3 was already found.

- [ ] **Step 1: Write failing tests** in `A/former_replica_test.go`:
  - `TestFormerReplicaWrittenBeforeRelease`: `mysql.releaseRole` on a `replica` pin writes E2 (source = the pin) before the role changes; a seam that fails the write → refused with P419 (see Spec question 8) containing the cause, role still `replica`.
  - `TestFormerReplicaWrittenBeforeResetWhenChannel`: `mysql.resetReplica` on `replica` and `unassigned` with a channel writes E2 before `ResetReplica`; no channel → no write; role `master` → no write; write failure → refused P419, `ResetReplica` not called.
  - `TestFormerReplicaRemovedOnlyByMasterPaths`: `SetRole` to `replica`, `unassigned`, `quarantined`, `settleRebuilt` and a load (`dumpFrom` claim) keep E2; `PromoteToMaster` removes it; `SetRole(master)` removes it after the role is written; a removal failure there returns `RoleWrittenError` (P335 text, cause appended).
  - `TestEvidenceOrderMySQLThenFiles`: a fake querier logs statement order; file reads happen after the last MySQL read.
  - `TestEvidenceUnreadableCounts`: untrusted pin, corrupt E2, `SHOW REPLICA STATUS` error, unparsable `gtid_executed` each give `EvidenceUnreadable`.
  - `TestEvidenceE4OnlyWhenReadOnly`: foreign GTIDs with `read_only` OFF → none; ON → `EvidenceForeignGTID`.
  - `TestForeignGTID`: fixtures from U-D7 (own uuid only false; other uuid true; upper/lower case; multi-line; empty false; garbage error).
  - `TestEvidencePrecedence`: E3 with E1 present → `EvidenceChannel`; E2 with `CandidateUUID` and E1 → `EvidenceClaimedLock`.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestFormerReplica|TestEvidence|TestForeignGTID' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** the interfaces in `A/former_replica.go`; call `WriteFormerReplica` in the two handlers after `allow` and before any change; remove E2 in `SetRole(master)` (after `writeRole`, with the promote record) and `PromoteToMaster`.
- [ ] **Step 3: Run** the Step 1 command → PASS; then `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestFormerReplica|TestEvidence|TestReleaseRole|TestResetReplica' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): former-replica record and evidence reader`.

### Task 3: Former-replica refusals (configure, setReadOnly, claimRole, Bootstrap)

Spec 5.2, 5.4, 5.7 (test), 7 (third table), 13 bullets 1, 4, last.

**Files:**
- Create: `A/former_replica_rules.go`, `A/former_replica_rules_test.go`, `A/panel_commands_table_test.go`
- Modify: `A/configure.go` (`mysql.configure` handler `:41`, `mysql.setReadOnly` handler `:96`, `setReadOnlyWith` `:756`), `A/pins.go` (`claimRole` `:805`, `Bootstrap` `:763`), `A/status.go`, `internal/proto/mysql.go` (`MySQLStatus`)
- Test: `internal/panel/e2e_5b3d_test.go` (create)

**Interfaces:**
- Consumes: Task 2 `ReplicaEvidence`, `readEvidence`, `evidenceFilesLocked`.
- Produces:
  ```go
  func evidenceRefusal(ev ReplicaEvidence) *commands.ParamError // P392 (+ cause P392a/b/c), P392d form, P392e, P393
  func evidenceCause(ev ReplicaEvidence) string                 // P392a…d cause text, P392e %v, "" for E3
  // proto.MySQLStatus gains (spec 5.5; see Spec question 5 for the panel's use):
  OpenNeedsRoot     *string `json:"open_needs_root,omitempty"`      // nil: not reported (older agent); "" no evidence; else the cause, cut to 300 bytes
  OpenNeedsRootKind string  `json:"open_needs_root_kind,omitempty"` // "replica" (E1/E2/E4), "channel", "claimed", "unreadable"
  // setReadOnlyWith gains a hook run on the one connection that then runs OpenWrites:
  func setReadOnlyWith(ctx context.Context, h Host, on, checkSource bool, beforeLock func(context.Context, *sql.DB) error,
      beforeOpen func(context.Context, *sql.Conn) error) (warning string, err error)
  ```
- Texts (spec section 9, copy verbatim): P392 and causes P392a–P392d (line 998–1003), P392d's own form (line 1006), P392e (line 1008), P393 (line 1010).

- [ ] **Step 1: Write failing tests**:
  - `TestConfigureMasterRefusedWithEvidence`: on `unassigned`, each kind → refusal text verbatim (P392 with each cause, P392d form naming the uuid twice, P392e with the error, P393), and `writeConfigBlock` never called; `configure{replica}` passes.
  - `TestSetReadOnlyOffRefusedWithEvidenceSameConn`: evidence read on the connection that would run `OpenWrites` (fake conn identity), refusal before any statement; no evidence → opens as today.
  - `TestClaimRoleRereadsFilesUnderMu`: E2 written after the handler's check and before `claimRole(master)` → `claimRole` refuses and no role pin is written.
  - `TestBootstrapNoMasterPinWithEvidence`: hint master, evidence from the snapshot (`Replica`, `ReadOnly`, `GTIDExecuted`, `ServerUUID`) or files → no pin, one log line naming the cause; no evidence → pinned as today.
  - `TestStatusOpenNeedsRoot`: nil never sent by this agent; "" without evidence; cause cut to 300 bytes; kind set.
  - `TestPanelCommandTableKeepsEvidence` (`A/panel_commands_table_test.go`): enumerate every registered `mysql.*` command; a table in the test lists each one's spec 5.4 row; a command registered without a row fails the test; on a real `unassigned` former replica (E1 and E2), send each listed command that is valid there, then `configure{master}` and `setReadOnly{off}`: both still refused.
  - `TestNoPanelCommandStopsPinnedMaster` (spec 5.7): every registered command sent with plausible params to a pinned, configured master on real mysqld; mysqld still answers after each.
  - Update every existing test that prepares a master from a former replica without root to run `SetRole(master)` first; list them in the report.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestConfigureMasterRefused|TestSetReadOnlyOffRefused|TestClaimRoleRereads|TestBootstrapNoMaster|TestStatusOpenNeedsRoot' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** `A/former_replica_rules.go`; handler checks after `allow` and before `configure`; `setReadOnly{off}` on `unassigned` passes `beforeOpen` running `readEvidence` on that connection; `claimRole(master)` re-reads `evidenceFilesLocked` under `p.mu`; Bootstrap master branch skips the pin on evidence.
- [ ] **Step 3: Write `TestE2EHostileReleaseThenOpenRefused`** in `internal/panel/e2e_5b3d_test.go` (spec 13): raw agent commands to replica B (`stopReplica`, `resetReplica`, `releaseRole`, `configure{master}`, `setReadOnly{off}`): refused P392; only M writable. Variants: `monitor.configure` with a master hint; `dropDatabases` + `dumpFrom` from the pinned source; a hand-made replica without pin (E3 → P393, then E2 after reset → P392); E4 only (pins removed by root `set-role unassigned`).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPanelCommandTable|TestNoPanelCommandStops' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EHostileReleaseThenOpenRefused' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): refuse to make a former replica master without root`.

### Task 4: `set-role master` with evidence (P394, P411, P412)

Spec 5.3, 9 (P394, P411, P412), 13 bullet 3, N3.

**Files:**
- Create: `internal/agent/cli_setrole_evidence.go`, `internal/agent/cli_setrole_evidence_test.go`
- Modify: `internal/agent/cli.go` (`setRoleQuestion` `:440`, `mainSetRole` `:540`)

**Interfaces:**
- Consumes: Task 2 `mysql.ReadReplicaEvidence`, `mysql.ProbePeer`.
- Produces:
  ```go
  var probeSourceGreeting = func(ctx context.Context, host string, port int) error // mysql.ProbePeer with a 5 s bound
  func setRoleEvidenceText(ev mysql.ReplicaEvidence, answered bool) string        // [P411 +] P394 (or P392e first sentence, or P392d form) [+ P412]
  ```
  With evidence `set-role master` always asks (also when MySQL no longer follows), with this text in place of C5; `--ya` skips as today; the marker step (AW1) and other questions are unchanged.
- Texts (spec section 9): P394 (line 1018), its P392d form (line 1022), P411 (line 1025), P412 (line 1027); for unreadable evidence the first sentence of P392e (line 1008).

- [ ] **Step 1: Write failing tests**: `TestSetRoleMasterAsksP394WithEvidence` (each kind; no master name without a source pin), `TestSetRoleMasterP411OnlyWhenGreeted` (probe answered → P411 first; not answered or no pin → no P411), `TestSetRoleMasterP412WithChannel`, `TestSetRoleMasterP392dForm` (N3: names the candidate uuid, not "master lama"), `TestSetRoleMasterYaSkips`, `TestSetRoleMasterProbeBounded` (a blackholed pin returns within 6 s), `TestSetRoleMasterRemovesFormerReplica`, `TestSetRoleMasterFormerReplicaRemoveFailsP335`. Run `go test ./internal/agent/ -run 'TestSetRoleMaster' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** `setRoleEvidenceText`; `mainSetRole` reads evidence (bounded by `setRoleMySQLWait`), probes the source pin when there is one, and asks.
- [ ] **Step 3: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/ -run 'TestSetRole' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(cli): set-role master names former-replica evidence and asks`.

### Task 5: Panel part A: gate row "Bekas replika", P397a, P393 sentence

Spec 5.5, 5.6, 8 (last paragraph), 9 (P393 panel sentence, P395, P396,
P397a), 13 e2e `TestE2EDetachThenPrepareMasterNeedsRoot`, 14 item 16 (first
exit check). Row semantics follow the recommended reading of Spec question 5
unless the controller answers otherwise.

**Files:**
- Create: `P/gate_former_replica.go`, `P/gate_former_replica_test.go`
- Modify: `P/gate.go` (`gateRows[GatePrepareMaster]` `:301`, `rules` map `:362`), `P/prepare_master.go` (`masterConfigure` refusal display, for the P393 sentence), `W/replica_detail.html` (option **Lepas dan hentikan replikasi**), `W/panduan.html` and `README.md` ("Memperbaiki baris merah": P395, P396 rows only)
- Test: `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 3 `MySQLStatus.OpenNeedsRoot`, `OpenNeedsRootKind`; health `SourcePin`.
- Produces: `const keyFormerReplica = "former_replica"`, `labelFormerReplica = "Bekas replika"`; `func (c *gateCtx) formerReplicaRow() (GateRow, error)`.
  Row: red when `OpenNeedsRoot` is non-empty, or when it is nil (older agent) and `SourcePin` is set; kind `replica` (or older agent with a pin) → P395 with the cause (or `sumber yang dipin <SourcePin>`), plus P396 when that source is a connected master in the panel; other kinds → the agent's cause with the agent label (Spec question 5).
- Texts (spec section 9): P395 (line 1029), P396 (line 1032), P397a (line 1034), panel sentence after P393 (line 1012).

- [ ] **Step 1: Write `TestE2EDetachUnassignedCompletes`** (exit check for P393's panel sentence): a replica whose agent role is `unassigned` with a live channel; **Lepas replika** with **Lepas dan hentikan replikasi** finishes (job done, channel gone, E2 on disk). Run `flock <lock> go test ./internal/panel/ -run 'TestE2EDetachUnassignedCompletes' -count=1 -timeout 9m`. PASS → build the P393 sentence in Step 3; FAIL → do not build it, keep the test as `t.Skip` with the recorded reason, report.
- [ ] **Step 2: Write failing tests**: `TestFormerReplicaRowRed` (each kind; older agent with and without pin; P396 only for a connected master), `TestFormerReplicaRowNeverP395ForUnreadable`, `TestReplicaDetailDetachTextP397a`, `TestPrepareMasterP393PanelSentence` (only while the server is a replica in the panel; only if Step 1 passed). Run `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestFormerReplicaRow|TestReplicaDetailDetach|TestPrepareMasterP393' -count=1` → FAIL.
- [ ] **Step 3: Implement** the row, the template sentence, the P393 sentence; add P395 and P396 to Panduan and README "Memperbaiki baris merah".
- [ ] **Step 4: Write `TestE2EDetachThenPrepareMasterNeedsRoot`**: **Lepas replika** → **Siapkan master** gate red with P395 (and P396 while M is connected) → CLI `set-role master` via `nodeCLISeams` with `ya` (P394 printed) → **Siapkan master** done → **Buka kunci master** opens; the restart checks per U-D6.
- [ ] **Step 5: Run** Step 2 command → PASS; `go test ./internal/panel/web/ -run 'TestGuide' -count=1` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EDetach' -count=1 -timeout 9m` → PASS; whole `./internal/panel/orchestrator/` and `./internal/panel/web/` once without `-race`, new tests with `-race`.
- [ ] **Step 6:** `graphify update .`; commit `feat(panel): former-replica gate row and detach text`.

---

## Part C (first): AG2-4

### Task 6: AG2-4: used-nonce list caps

Spec 10 (AG2-4), 9 (P407, P407b are used by Task 8, not here). Not gated by
measurements.

**Files:**
- Modify: `A/promote_files.go` (`maxUsedNoncesSize` `:438`, reader `:445`, `NonceUsed` `:469`, `addUsedNonce` `:495`), `A/hold.go` (`ClearHoldAndPromoting` `:187`)
- Test: `A/promote_files_test.go`, `A/hold_test.go`

**Interfaces:**
- Produces:
  ```go
  const maxUsedNoncesSize = 1 << 20 // to USE a new nonce (record write, rekey)
  const maxUsedNoncesHard = 8 << 20 // read limit and cleanup limit
  func (p *Pins) UsedNoncesAtCap() (bool, error)            // size + one entry > maxUsedNoncesSize; unreadable: error
  func (p *Pins) addUsedNonceUpTo(nonce string, limit int) error
  ```
  Record writes and rekeys use `maxUsedNoncesSize`; `ClearHoldAndPromoting` uses `maxUsedNoncesHard`; the list is never pruned.

- [ ] **Step 1: Write failing tests**: `TestUsedNoncesCleanupPastSoftCap` (list at 1 MiB; `ClearHoldAndPromoting` still adds and deletes the record), `TestUsedNoncesReadUpToHardCap` (a 3 MiB list reads; > 8 MiB is an error), `TestUsedNoncesAtCap`, `TestUsedNoncesNeverPruned`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestUsedNonces|TestClearHoldAndPromoting' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** Step 1 command → PASS.
- [ ] **Step 4:** `graphify update .`; commit `fix(agent): used-nonce list cap never blocks cleanup (AG2-4)`.

---

## Part B: candidate claim and lease lock (AG2-2, A1)

Tasks 7–11 and 13–15 are dispatched only when Task 1 reports U-D1, U-D2 and
U-D15 as expected (Task 13/14 also U-D9). The order keeps every intermediate
tree no weaker than today: the candidate learns the claim path (Task 8)
before any master writes `-u` (Task 10); the lease guard exists (Task 9)
before any lease is held; until Task 11 the old master's opening paths behave
as today.

### Task 7: `-u` marker form, lease and claim primitives

Spec 6.1, 6.2 item 1 (form only), 9 (P399), 12 (U-D3, U-D14, U-D16). No
behaviour change: nothing writes `-u` yet, and a `-u` marker is refused by the
candidate's rules exactly as an unreadable one is today (P307).

**Files:**
- Create: `A/promote_lease.go`, `A/promote_lease_test.go`
- Modify: `A/promote_marker.go` (`promoteMarker` `:38`, `lockMarkerRe` `:52`, `lockMarkerName` `:55`, `parseMarkerName` `:165`), `A/peer.go` (`PeerState` `:31`, `readMarkedOn` `:246`), `A/promote_marker_rules.go` (`markerDescr` `:157`, `ruleCheck` `:286`)

**Interfaces:**
- Produces:
  ```go
  // promote_marker.go
  type promoteMarker struct {
      Kind  markerKind
      UUID  string
      Nonce string
      Boot  int64
      Lease bool // the "-u" form: the lease rule applies
  }
  func lockMarkerNameU(uuid, nonce string, boot int64) string // 64 characters (U-D3 fallback: 6 boot digits)

  // promote_lease.go
  const claimLockName = "dbpanel_promote_claim"
  func leaseLockName(nonce string) string                                           // "dbp-sewa-" + nonce
  func lockFree(ctx context.Context, q rowQuerier, name string) (bool, error)       // IS_FREE_LOCK = 1; NULL is false
  func lockHolder(ctx context.Context, q rowQuerier, name string) (uint64, bool, error) // IS_USED_LOCK; NULL: not held
  func ownsLock(ctx context.Context, c *sql.Conn, name string) (bool, error)        // IS_USED_LOCK(name) = CONNECTION_ID(); NULL is false
  func holderAccount(ctx context.Context, q rowQuerier, id uint64) (string, error)  // "user@host" from information_schema.PROCESSLIST

  type leaseSession struct{ /* own *sql.DB, one *sql.Conn, Name, ConnID */ }
  func openLease(ctx context.Context, h Host, nonce string) (*leaseSession, error) // wait_timeout=31536000, GET_LOCK(name,0) must be 1
  func (s *leaseSession) Ping(ctx context.Context) error
  func (s *leaseSession) Holds(ctx context.Context) (bool, error) // ownsLock on its own conn
  func (s *leaseSession) Conn() *sql.Conn
  func (s *leaseSession) Close()                                  // RELEASE_LOCK best effort, then close conn and pool

  type claimSession struct{ /* own pool to OldSource, one *sql.Conn, ConnID */ }
  func openClaim(ctx context.Context, old proto.PeerCred) (*claimSession, error) // dials as readPeerMarked does; GET_LOCK(claim,0) must be 1
  func (c *claimSession) WaitLeaseFree(ctx context.Context, lease string, every, budget time.Duration) (lastHolder uint64, err error)
  func (c *claimSession) FinalRead(ctx context.Context, sign, lease string) (PeerState, error)      // IS_FREE_LOCK(lease) first, then readMarkedOn
  func (c *claimSession) RecheckBeforeOpen(ctx context.Context, nonce, selfUUID string) error       // owns claim, marker -u with nonce for self, both flags ON
  func (c *claimSession) Close()

  // peer.go: PeerState gains, set by readMarkedOn when MarkerA is a -u marker (lease read after the first marker read):
  LeaseRead   bool
  LeaseFree   bool
  LeaseHolder uint64
  ```
- Texts: P399 glosses (spec line 1051–1053): `kunci untuk server ini` (`-u`), `kunci versi lama untuk server ini` (62-character form); P307's new cause `kunci sewa master lama masih dipegang saat diperiksa terakhir` (used from Task 8).

- [ ] **Step 1: Write failing tests**: `TestLockMarkerNameUShape` (64 characters, `-u` suffix, round trip with `Lease` true), `TestParseMarkerNameForms` (62-character → `Lease` false; `-u` → true; `-k`, uppercase hex, 7-digit boot → error), `TestLegacyRegexRejectsU`, `TestMarkerDescrGlossP399`, `TestLockFreeNullIsNotFree`, `TestOwnsLockNullIsFalse`, `TestUMarkerRefusedUntilClaimRules` (`ruleCheck` with a `-u` marker → the unreadable refusal, first and last form). Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockMarkerNameU|TestParseMarkerNameForms|TestLegacyRegex|TestMarkerDescrGloss|TestLockFreeNull|TestOwnsLockNull|TestUMarkerRefused' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld tests**: `TestLeaseSessionReal` (take, `Holds` true, admin `KILL` → `Holds` false or error and the next statement fails, `Close` frees), `TestClaimSessionReal` (`dbpanel_repl` takes the claim; a second `openClaim` fails; `FinalRead` issues `IS_FREE_LOCK` before `SHOW GRANTS` and the flags (statement log through a wrapping driver); `RecheckBeforeOpen` fails on each of: claim not own, marker changed, a flag OFF). Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLeaseSessionReal|TestClaimSessionReal|TestLockMarkerNameU|TestParseMarkerNameForms|TestLockFreeNull|TestOwnsLockNull|TestUMarkerRefused' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): lease marker form and named-lock primitives`.

### Task 8: Candidate: claim, lease wait, final read, recheck (spec 6.2)

Spec 6.2 (all), 6.5 (candidate row), 7 (candidate table), 9 (P398, P407,
P407b, P399), 10 (AG2-4 checks), 13 (claim bullets, C2, AG2-4). The 62-
character first-opening rule is unchanged here (Task 10 switches it to P408
together with the master's switch to `-u`).

**Files:**
- Create: `A/promote_claim.go`, `A/promote_claim_test.go`
- Modify: `A/promote.go` (`openWrites` `:1279`, `recheckOldSource` `:1697`, `openOwnWrites` `:721`, `ownWritesRecheck` `:769`, `openNoChannel` `:437`, `oldMasterProof` `:881`), `A/promote_open.go` (`sendWriteOpening` `:136`), `A/promote_marker_rules.go` (`firstOpeningCheck` `:187`, `finishingVerdict` `:231`, `rekeyIfStale` `:447`)

**Interfaces:**
- Consumes: Task 7 `openClaim`, `claimSession`, `PeerState.Lease*`, `leaseLockName`; Task 6 `UsedNoncesAtCap`.
- Produces:
  ```go
  const claimWaitBudget = 20 * time.Second
  var claimPollEvery = 250 * time.Millisecond // U-D4 fallback 1 s
  type openingClaim struct{ /* *claimSession, nonce, lease, key */ }
  func (d *Driver) claimForOpening(j *jobs.Job, p proto.PromoteParams, pre PeerState, rule markerRule, rec Promoting) (*openingClaim, PeerState, error) // steps 4–6
  func (oc *openingClaim) recheck(ctx context.Context) error // step 8
  func (oc *openingClaim) release()
  func textClaimFailed(key string, secs int, cause string) string // P398
  // sendWriteOpening gains beforeOpen (step 8, right before the opening statement) and releases the claim only after it:
  func (d *Driver) sendWriteOpening(j *jobs.Job, h Host, db *sql.DB, s *signConn, m Promoting, restore func(error) error, oc *openingClaim) error
  ```
  Order on every planned path that meets a `-u` marker for this server (first opening, finishing, after a rekey): (1) initial read; cap check (`UsedNoncesAtCap`: P407 while `LeaseFree` is false, P407b when true); (2) the candidate's own open sign (unchanged); (3) pre-claim check = today's last read, the 2-minute margin applied only while the lease is held (lease free: `lockBy` may be nil or past); (4) claim; (5) wait for the lease (`IS_FREE_LOCK` every `claimPollEvery`, ≤ 20 s; NULL or error = not free; timeout reads `IS_USED_LOCK` of the lease for P398c's id); (6) `FinalRead` on the claim session, lease free before marker and flags, no margin check, P306 on a changed GTID set; (7) promote record (cap re-checked: P407b); (8) `recheck` after the record write and again right before the opening statement; opening statement; then `release`. Every failure in 4–8: no opening, `restore`, P398 with cause P398a–P398f. Paths with a 62-character marker, or none, or emergency pass `oc == nil` and behave as today.
- Texts (spec section 9): P398 and causes P398a–P398f (line 1041–1048), P407 (line 1092), P407b (line 1098), P307 cause (line 1053). Post-claim last-read texts: see Spec question 6 (P421 onward).

- [ ] **Step 1: Write failing tests** (fake old master recording statements, `A/promote_claim_test.go`):
  - `TestClaimStepOrder`: pre-claim read → `GET_LOCK` claim → lease polls → `FinalRead` (`IS_FREE_LOCK` lease before grants and flags) → record write → recheck → recheck → opening statement → `RELEASE_LOCK` claim.
  - `TestClaimHeldByOtherP398`, `TestClaimTakeErrorP398e`, `TestClaimWaitTimeoutP398c` (holder id 77 in the cause text verbatim: `kunci sewa di master lama masih dipegang sambungan id 77 (bisa agent master lama, bisa sambungan lain)`), `TestClaimNobodyMidwayP398a`, `TestClaimNonceChangedP398a`, `TestClaimSessionDroppedP398b`.
  - `TestRecheckFailsEachCondition`: claim not own, marker changed or `nobody`, a flag OFF → no opening statement, `restore` ran, P398f.
  - `TestClaimReleasedOnlyAfterOpenStatement`.
  - `TestLeaseFreeSkipsMarginCheck` (C2): lease free with `lockBy` nil or past → passes; lease held with `lockBy` under 2 minutes → refused before any claim.
  - `TestCapFullBeforeClaim` (N4): P407 with lease held, P407b with lease free, list grows between 3 and 7 → P407b; no claim taken in the first two.
  - `TestFinishingRuleUViaClaim`, `TestRekeyContinuesWithClaim`, `TestClaimOrderEveryOpeningPath` (`openWrites`, `openOwnWrites`, `openNoChannel` each go through the claim on `-u`), `Test62CharFirstOpeningUnchanged`.
  - `TestPostClaimTextsNoPanelUnlockPromise` (spec 6.9 R209): every text that can be returned after step 4 contains neither `panel membuka` nor `Buka kunci promote`.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestClaim|TestRecheckFails|TestLeaseFreeSkips|TestCapFull|TestFinishingRuleU|TestRekeyContinues|Test62CharFirst|TestPostClaimTexts' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** `A/promote_claim.go` and the call sites.
- [ ] **Step 3: Real mysqld test** `TestClaimAgainstRealOldMaster`: the test plays the old master (writes a `-u` marker for the candidate through `markPromote`, holds the lease on an admin session, locks); the candidate's promote waits; the test releases the lease; the candidate opens; the claim is free after the opening; with the lease never released the candidate cancels P398 after 20 s and stays a replica. Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestClaimAgainstRealOldMaster|TestClaim|TestRecheckFails|TestLeaseFreeSkips|TestCapFull|TestFinishingRuleU|TestRekeyContinues|Test62CharFirst|TestPostClaimTexts' -race -count=1 -timeout 9m` → PASS; then `flock <lock> go test ./internal/panel/ -run 'TestE2EPromotePlanned$|TestE2EMarkerVariant1' -count=1 -timeout 9m` → PASS (62-character path unchanged).
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): candidate claims the old master before opening writes`.

### Task 9: Lock file claim fields, lease guard, start settle, bounded re-lock

Spec 6.1 (lock file fields), 6.3 (lease guard, bounded re-lock, honest price),
6.5 (guard row), 8 (`PromoteLockClaimed`), 12 (U-D10), 13 (lease bullets,
re-lock bullet). Nothing writes `ClaimRule` yet; tests write lock files
directly. No behaviour change for locks written today.

**Files:**
- Create: `A/promote_lease_guard.go`, `A/promote_lease_guard_test.go`
- Modify: `A/promote_files.go` (`PromoteLock` `:118`, `lockJSON` `:152`, `writeLockFile`, `ReadLock`, `flockLock` `:568`), `A/promote_lock.go` (`ensureLocked` `:1092`), `A/driver.go` (start, next to `settleLeftOpenAtStart` `:253`; lease fields), `A/status.go`, `internal/proto/mysql.go`, `internal/agent/monitor/monitor.go` (run beside `RunEvents`, `:393-401`)

**Interfaces:**
- Consumes: Task 7 `leaseSession`, `lockHolder`, `holderAccount`, `claimLockName`.
- Produces:
  ```go
  // PromoteLock gains (json omitempty; an older file reads ClaimRule 0):
  ClaimRule   int
  LeaseConn   uint64
  Claimed     bool
  ClaimedAt   time.Time
  ClaimCause  string // claimCauseClaimed | claimCauseLeaseLost | claimCauseRestart
  ClaimHolder string // "<id> user@host", for texts only
  const (
      claimCauseClaimed   = "diklaim"
      claimCauseLeaseLost = "sesi sewa putus"
      claimCauseRestart   = "agent menyala ulang"
  )
  func (p *Pins) tryFlockLock() (unlock func(), ok bool, err error) // never waits
  func (p *Pins) markClaimedLocked(nonce, cause, holder string, at time.Time) (changed bool, err error) // caller holds the flock; nonce must match the file
  // Driver
  func (d *Driver) setLease(s *leaseSession)      // d.leaseMu only
  func (d *Driver) leaseFor(nonce string) *leaseSession
  func (d *Driver) dropLease()                    // Close and forget
  func (d *Driver) RunLeaseGuard(ctx context.Context)
  func (d *Driver) leaseTick(ctx context.Context) error
  func (d *Driver) settleLeaseAtStart() error     // ClaimRule && !Claimed → Claimed, cause claimCauseRestart; runs before the monitor starts
  var leaseGuardEvery = 250 * time.Millisecond   // U-D4 fallback 1 s
  const leasePingEvery = 10 * time.Second
  // monitor
  type LeaseGuard interface{ RunLeaseGuard(ctx context.Context) }
  // proto.MySQLStatus gains:
  PromoteLockClaimed *bool `json:"promote_lock_claimed,omitempty"` // nil: no candidate lock with ClaimRule, or not reported
  ```
  `leaseTick`: lock file gone or another nonce → `dropLease`; claim free → nothing; claim held → `tryFlockLock` (busy: next round), re-read the file (same nonce as at the round's start, else stop), `markClaimedLocked(claimCauseClaimed, holder)`, then `RELEASE_LOCK` on the lease session and close it. Ping fails → lease lost; `Claimed` with `claimCauseLeaseLost` once the flock is had. Never `promoteMu`, never a write to MySQL, never retakes a lease. Read errors through `warnLimited`. `ensureLocked` runs `LockWrites` with `SET SESSION lock_wait_timeout = 2` on its connection (U-D10 fallback: 5 s context and `KILL QUERY` of its own id).

- [ ] **Step 1: Write failing tests**: `TestLockFileClaimFieldsRoundTrip`, `TestOldLockFileReadsClaimRuleZero`, `TestLeaseTickClaimHeldMarksClaimedThenReleases` (file written before `RELEASE_LOCK`), `TestLeaseTickFlockBusySkips` (returns in < 50 ms), `TestLeaseTickNonceChangedStops`, `TestLeaseTickLockGoneDropsLease`, `TestLeasePingFailureMarksClaimed`, `TestSettleLeaseAtStartMarksRestart`, `TestLeaseNeverRetaken`, `TestLeaseGuardWritesNoSQL` (statement log: only `IS_USED_LOCK`, `PROCESSLIST` read, ping, `RELEASE_LOCK`), `TestLeaseGuardIgnoresPromoteMu` (test holds `promoteMu`; tick still marks), `TestStatusPromoteLockClaimed`, `TestLeaseReleasedWithin20sUnderFlockContention` (Review Focus 1: a goroutine takes and releases the flock in 2 s holds with 10 ms gaps; claim held; `Claimed` and release within 20 s across 10 runs), `TestNoOpenBeforeStartSettle` (Review Focus 2: a lock file with `ClaimRule` 1, unclaimed, deadline past; driver start then the first `GuardTick`: no `OpenWrites` sent, file `Claimed` with `claimCauseRestart`). Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/monitor/ -run 'TestLockFileClaim|TestOldLockFile|TestLeaseTick|TestLeasePing|TestSettleLease|TestLeaseNever|TestLeaseGuard|TestStatusPromoteLockClaimed|TestLeaseReleasedWithin|TestNoOpenBeforeStartSettle' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld test** `TestEnsureLockedBoundedWait`: a SUPER session holds an open transaction; `ensureLocked` returns within 3 s with an error, `promoteMu` is not held longer than about 2 s, and the next round locks once the transaction ends. Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestEnsureLockedBoundedWait|TestLeaseTick|TestLeaseReleasedWithin|TestNoOpenBeforeStartSettle|TestGuardTick' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): lease guard and claim fields on the promote lock`.

### Task 10: `lockForPromote` takes the lease and writes `-u` (P415, P416, P408)

Spec 6.1 (marker form), 6.3 (`lockForPromote`/`takeLock`), 6.6, 9 (P408,
P415, P416a–c), 13 (sewa bullets), D16 (P408 check). From this task the
master writes only `-u`; the candidate refuses a 62-character first opening
with P408 in the same commit, so no tree has a `-u` master and a candidate
that opens on 62 characters without a claim. The opening paths still behave
as today until Task 11 (same as today: the master reads its candidate before
opening).

**Files:**
- Modify: `A/promote_lock.go` (`takeLock` `:338`, `writeLockMarker` `:1656`, `firstLockFailed` `:394`), `A/promote_marker_rules.go` (`firstOpeningCheck`, `finishingVerdict`)
- Test: `A/promote_lock_lease_test.go` (create), `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 7 `openLease`, `lockMarkerNameU`, `lockFree`, `lockHolder`, `holderAccount`; Task 9 `PromoteLock` fields, `setLease`, `dropLease`.
- Produces:
  ```go
  const textLockRefusedHead = "master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: " // P416 prefix
  func (d *Driver) lockPreflight(ctx context.Context, db *sql.DB) *commands.ParamError // inside the flock: claim free (P416a), persisted_globals_load ON (P416b)
  func textLeaseNotTaken(cause string) string                                          // P415
  ```
  Inside the one flock hold of `WriteLockIfNoneMarked`, in the `mark` callback: `lockPreflight` → a `-u` left without a lock file is replaced as 5b-3c replaces markers (failure: P416c with the backup-lock suffix when `performance_schema` shows a holder) → nonce → `openLease` (failure: P415) → `-u` marker; then the lock file with `ClaimRule: 1`, `LeaseConn`; then `LockWrites`. On failure after the lease: undo as today, lock file absent, **then** `dropLease` (m6). Every refusal above is `bad_params` (`lockStandsError` or `ParamError`) before anything is locked. Candidate: a 62-character marker → first opening refused P408; finishing with a live record of the same nonce accepted.
- Texts (spec section 9): P415 (line 1109), P416 prefix and P416a–c (line 1112–1121), P408 (line 1131; if Task 1's reinstall check failed, the fallback in Spec question 9).

- [ ] **Step 1: Write failing tests**: `TestLockForPromoteClaimHeldP416a` (MySQL writable, no lock file, no lease, no marker change), `TestLockForPromotePersistedOffP416b`, `TestLockForPromoteLeftoverUReplaced` and `…ReplaceFailsP416c` (with and without backup-lock suffix), `TestLockForPromoteLeaseTakenP415` (seam for `newLockNonce`; another session holds `dbp-sewa-<n>`), `TestLeaseBeforeMarkerAndLockWrites` (statement order: claim check, `persisted_globals_load`, `GET_LOCK` lease, GRANT `-u`, lock file, `LockWrites`), `TestLockFailureClosesLeaseLast` (m6), `TestCandidateRefuses62FirstOpeningP408`, `TestFinishing62WithNonceAccepted`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromote|TestLeaseBeforeMarker|TestLockFailureCloses|TestCandidateRefuses62|TestFinishing62' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E tests** in `internal/panel/e2e_5b3d_test.go`: `TestE2ELockRefusedWhileClaimHeld` (a `dbpanel_repl` session holds the claim before promote: refused P416a, M writable, no lock file, no lease), `TestE2ELockFailureReleasesLease` (`LockWrites` fails after the lease: no lock file, lease free, M writable), `TestE2EMixedOldMarkerRefused` (62-character marker on M: P408; a 5b-3c candidate simulated with the old parser refuses `-u`).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromoteReal|TestMarkPromoteReal|TestGuardTick' -race -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2ELockRefusedWhileClaimHeld|TestE2ELockFailureReleasesLease|TestE2EMixedOldMarkerRefused|TestE2EPromotePlanned$' -count=1 -timeout 9m` → PASS (the normal planned promote now goes through claim and lease).
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): promote lock holds a lease and writes the -u marker`.

### Task 11: Every self-opening path on the old master (6.4 (a)–(d), P400–P402)

Spec 6.3 (last two bullets), 6.4 (paths 1, 2, 3, 5, 6 and rules (a)–(d)),
6.5, 7 (old master table), 9 (P400, P401, P402), 12 (U-D14), 13 (opening
paths), 15 mistakes 5 and 6. The order after the opening follows Spec
question 3's recommended reading unless the controller answers otherwise.

**Files:**
- Create: `A/promote_claim_gate.go`, `A/promote_claim_gate_test.go`
- Modify: `A/promote_unlock_sign.go` (`openUnderSign` `:182`, `openAndRemove` `:241`, `markNobodyAfterOpen` `:277`), `A/promote_lock.go` (`unlockOpenRefusal` `:843`, `guardOpenResult` `:1321`), `A/configure.go` (`mysql.setReadOnly` handler: a candidate lock at any role)
- Test: `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 9 `leaseFor`, `dropLease`, `markClaimedLocked`, `PromoteLock` fields; Task 7 `lockHolder`, `holderAccount`, `ownsLock`.
- Produces:
  ```go
  func (d *Driver) claimGate(ctx context.Context, db *sql.DB, l PromoteLock) error // under the flock: (a) ClaimRule 0 → P401; (b) Claimed or no live lease in this process → write Claimed if not yet, P400; (c) claim held → write Claimed (holder), drop lease, P402; read error → P402 unreadable form (lease kept)
  func textLeaseGone(candUUID, why string) string // P400; why = "diklaim sambungan %s pada %s" | "sesi sewa terputus pada %s" | "agent menyala ulang pada %s"
  func textOldAgentLock(key string) string        // P401
  func textClaimHeld(id, account string) string   // P402 held form + P400 exit sentence from "Untuk menuntaskan …"
  func textClaimUnread(cause string, noRepl bool) string // P402 unreadable form (+ m5 sentence)
  ```
  `openAndRemove`: after the re-read, `claimGate`; then (d): `ownsLock(lease conn, lease name)` must be true (else P400), `OpenWrites` on the lease session's connection only; then `dbp-nobody` without a lift, then remove the lock file, then release the lease (Spec question 3: if `dbp-nobody` failed, the lease is kept and flagged for Task 14's retry; until Task 14 it stays held until the agent stops). Refused (a)–(c): the guard still runs its quarantine branch when the candidate reads writable. `mysql.setReadOnly{off}` with a candidate lock file at any role: no `ClaimRule` → P401, claimed → P400, claim held → P402, otherwise the existing `lockRefusal(l)`.
- Texts (spec section 9): P400 (line 1056–1060), P401 (line 1062), P402 both forms (line 1068–1069).

- [ ] **Step 1: Write failing tests**: `TestOpenPathClaimChecksInsideFlock` (spec mistake 5: a hook takes the claim between the candidate read and `OpenWrites` → P402, nothing opened), `TestOpenPathNoClaimRuleP401`, `TestOpenPathClaimedP400` (each `why` verbatim), `TestOpenPathLeaseConnDroppedNoOpen` (lease conn killed → the opening statement fails, nothing open; next attempt P400), `TestOpenPathReconnectCaught` (fake conn whose ownership check is 0 → P400, U-D14), `TestOpenWritesOnlyOnLeaseConn` (spec mistake 6), `TestOpenOrderNobodyFileLease`, `TestGuardQuarantinesWhenRefusedAndCandidateWritable`, `TestSetReadOnlyOffAnyRoleUnderCandidateLock` (master, unassigned, replica), `TestP402UnreadableNoRepl` (m5), `TestClaimBlipLeavesMasterSelfOpenable` (Review Focus 3, real mysqld: lease guard paused by a hook, a `dbpanel_repl` session takes and drops the claim; then `mysql.unlockPromote` opens M through the lease session; variant with the guard running: `Claimed`, P400, M stays locked). Run `go test ./internal/agent/drivers/mysql/ -run 'TestOpenPath|TestOpenWritesOnly|TestOpenOrder|TestGuardQuarantinesWhenRefused|TestSetReadOnlyOffAnyRole|TestP402Unreadable' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E tests**: `TestE2EFakeCandidateCannotReopenMaster` (spec 13, all variants: second mysqld F with B's server_uuid; `lockForPromote` for F; promote to real B: B claims, M releases, B opens; then `unlockPromote` and the deadline guard refused P400; M read-only; only B writable; F holding the claim itself; `dbpanel_repl` `RELEASE_LOCK` and `KILL` on the lease session fail, lease still held), `TestE2EMasterRestartAfterClaim`, `TestE2ENoLiftDuringPlannedPromote` (SUPER open transaction and `LOCK INSTANCE FOR BACKUP` by `dbpanel_repl`; `super_read_only` sampled every 100 ms never OFF until quarantine or opening; promote finishes), `TestE2ELeaseNameHeldByOther` (after M released the lease another session takes the name; candidate P398 naming that id).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestClaimBlipLeavesMasterSelfOpenable|TestOpenPath|TestUnlockPromote|TestGuardExpired' -race -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EFakeCandidateCannotReopenMaster|TestE2EMasterRestartAfterClaim|TestE2ENoLiftDuringPlannedPromote|TestE2ELeaseNameHeldByOther' -count=1 -timeout 9m` → PASS; then the 5b-3c e2e set `-run 'TestE2EMarker'` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): the old master opens itself only on its unbroken lease`.

**Checkpoint after Task 11** (controller gates).

### Task 12: AG2-5: refuse the lock when a listed replica refuses login (P405)

Spec 6.8, 7 (row P405), 12 (U-D5), 13 (AG2-5). Not gated by U-D1/U-D2: it
only refuses before anything is locked.

**Files:**
- Modify: `A/peer.go` (`PeerState`, `readPeerWith` `:80`), `A/promote_lock.go` (`readReachableAt` `:475`, `lockForPromote` `:221`)
- Test: `A/promote_lock_ag25_test.go` (create), `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Produces:
  ```go
  // PeerState gains:
  Answered bool // a MySQL greeting or a MySQL error packet came back (U-D5 table); unclassifiable errors count as answered
  type refusedReplica struct {
      Host  string // exactly as stored in the agent's replica list (forget-replica takes it as typed)
      Cause string
  }
  func readReachableAt(ctx context.Context, creds []proto.PeerCred) (list []string, at map[string]string, refused []refusedReplica)
  func textListedReplicaRefused(host, cause string) string // P405
  ```
  `lockForPromote` refuses with P405 (first refused replica) after the reads and before `takeLock`: no lock file, no marker, no lease, `read_only` untouched. Not answering at all: dropped as today.
- Texts: P405 (spec line 1086).

- [ ] **Step 1: Write failing tests**: `TestAnsweredClassification` (the U-D5 table), `TestLockForPromoteRefusedReplicaP405`, `TestUnreachableReplicaDroppedAsToday`, `TestP405HostTypedAsStored`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestAnsweredClassification|TestLockForPromoteRefusedReplica|TestUnreachableReplicaDropped|TestP405Host' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E** `TestE2EListedReplicaAuthRefusedNoLock`: a listed replica with a different `dbpanel_repl` password: promote refused P405, M writable, no lock file; `forget-replica <host from the text>` via `nodeCLISeams`; promote finishes.
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EListedReplicaAuthRefusedNoLock|TestE2EPromotePlanned$' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `fix(agent): refuse the promote lock when a listed replica refuses login (AG2-5)`.

### Task 13: CLI `unlock-master` with a candidate lock (P404, P413, P414, P417)

Spec 6.4 ("CLI `unlock-master` …" items 1–6, "Mengapa …" paragraphs, C3),
6.5 (CLI row), 6.7, 7, 9 (P392d via E2, P404, P413, P414, P417), 13 (CLI
bullets, C3, I4, M5). Dispatched only when U-D9 holds.

**Files:**
- Create: `A/cli_claim.go`, `A/cli_claim_test.go`, `internal/agent/cli_unlock_claimed.go`, `internal/agent/cli_unlock_claimed_test.go`
- Modify: `internal/agent/cli.go` (`mainUnlockMaster` `:1341`, `unlockStaleCandidateLock` `:1574`), `A/cli_marker.go` (`UnlockMasterMarker` `:36`)
- Test: `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 2 `WriteFormerReplica`; Task 9 lock fields and `markClaimedLocked`; Task 7 `lockFree`, `lockHolder`, `holderAccount`; `liftGate` via the existing CLI marker helpers; `ReplicaSeen` list for `seenHosts`.
- Produces:
  ```go
  // A/cli_claim.go (exported for the CLI)
  type ClaimState struct {
      Claimed       bool
      Cause         string   // P404 second %s
      CandidateUUID string
      PanelAddr     string   // the lock's Addr/Candidate, printed as "belum tentu benar"
      SeenHosts     []string // recorded by this agent; empty → "tidak ada"
      HolderID      uint64
      HolderAccount string
  }
  func ReadClaimState(ctx context.Context, db *sql.DB, p *Pins, l PromoteLock) (ClaimState, error) // caller holds the flock; claimed when ClaimRule 0, Claimed, claim held, or IS_USED_LOCK(lease) != LeaseConn
  func (p *Pins) MarkClaimedCLI(l PromoteLock, cs ClaimState) error
  func WriteNobodyFirst(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error // errNoReplAccount counts as done
  func WaitClaimFree(ctx context.Context, db *sql.DB, wait time.Duration) (holderID uint64, account string, free bool, err error)
  type CLIClaim struct{ /* the opening conn's claim */ }
  func TakeClaimCLI(ctx context.Context, c *sql.Conn) (*CLIClaim, error)     // GET_LOCK(claim, 0); 0 → error
  func (c *CLIClaim) Release()
  func BackupLockHolder(ctx context.Context, db *sql.DB) (id uint64, account string, ok bool, err error) // performance_schema
  const PromoteForcedFile = "promote-forced" // record only: never read for a decision, never removed by the agent
  func (p *Pins) AppendPromoteForced(at time.Time, holder string, nobodyWritten bool) error
  // internal/agent/cli_unlock_claimed.go
  const forceOpenAnswer = "buka paksa"
  func unlockCandidateLock(p *mysql.Pins, role string, l mysql.PromoteLock, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) int
  ```
  Steps exactly as spec 6.4 CLI 1–6: unlock sign (R213, P386/P387) → flock → state; claimed: write `Claimed`, release the flock, print P404 before the existing question (C9 on master, P174/P177 elsewhere); never ask under the flock. After "ya": flock again, re-read (changed → existing text, exit 1); `dbp-nobody` first (P413 on failure); claim free within 30 s (P414); `OpenWrites` (master) or remove the lock file (other roles; a claimed lock also writes E2 with `CandidateUUID`, P392d). With `--ya`, P413/P414 exit 1. Without `--ya`, P413/P414 are followed by P417 and only the exact answer `buka paksa` continues: flock, re-read, claim fence (free → take it on the opening connection and hold it until `OpenWrites` is done; held → must be the same id and `user@host` P417 showed; else P414, exit 1), step 5 without `dbp-nobody`, release the claim, log line and `promote-forced` record.
- Texts (spec section 9): P404 (line 1079–1084), P413 (line 1101–1103), P414 (line 1106), P417 (line 1124–1127), P392d cause (line 1003).

- [ ] **Step 1: Write failing tests** (`internal/agent/cli_unlock_claimed_test.go`, real mysqld where named): `TestUnlockClaimedP404EveryCause` (five causes; uuid from `CandidateUUID`; panel address printed apart; seen hosts or `tidak ada`), `TestUnlockNoQuestionUnderFlock`, `TestUnlockStateChangedAfterYaExits1`, `TestUnlockOrderNobodyClaimOpen` (spec mistake 8), `TestUnlockClaimHeldP414Exit1` (30 s seam shortened), `TestUnlockNoReplAccountCountsNobodyDone`, `TestUnlockYaNeverOffersForce` (P413/P414 name the run without `--ya`; exit 1), `TestForceOpenRequiresExactTyping` (`ya`, `Buka Paksa`, empty → stop, nothing opened), `TestForceOpenClaimFenceOtherHolderP414`, `TestForceOpenTakesClaimWhenFree`, `TestForceOpenRecordsPromoteForced`, `TestUnlockNonMasterClaimedWritesE2` (unassigned, replica, quarantined; then the agent refuses `setReadOnly{off}` on unassigned with P392d; on replica and quarantined the existing role refusal, see Spec question 4), `TestUnlockOldAgentLockP404Form`, `TestUnlockUnclaimedNobodyFirst`. Run `flock <lock> go test ./internal/agent/ -run 'TestUnlock|TestForceOpen' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E** `TestE2EUnlockMasterRaceWithCandidate` (spec 13, both hook points: between the final read and step 8, and between step 6 and the record write): `unlock-master` with `ya` refuses P414 while the candidate holds the claim; the candidate, released, reads `nobody` and cancels; the CLI run again opens M; never both writable.
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/ -run 'TestUnlockMaster|TestLockMaster' -count=1 -timeout 9m` → PASS (existing behaviour); `flock <lock> go test ./internal/panel/ -run 'TestE2EUnlockMasterRaceWithCandidate' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `feat(cli): unlock-master checks the candidate claim, with a typed last resort`.

### Task 14: Leftover `-u` marker: retry, P418, lock refusals

Spec 6.4 ("Tanda tertinggal …", m4, Mn5), 9 (P416c, P418), 13
(`TestE2EOpenKeepsLeaseUntilNobody`, the P418 parts of
`TestE2EForcedUnlockAgainstReconnectingHolder`, run in Task 15).

**Files:**
- Create: `A/promote_leftover_marker.go`, `A/promote_leftover_marker_test.go`
- Modify: `A/promote_lock.go` (`GuardTick` `:978`; `lockForPromote` uses the same check for P416c), `A/configure.go` (`setReadOnly{on}` on master, `configure{replica}`), the rebuild entry commands (`A/dump.go`, `A/clone.go` handlers on a master pin), `internal/agent/cli.go` (`mainLockMaster` `:1136`), `A/status.go`, `internal/proto/mysql.go`

**Interfaces:**
- Consumes: Task 11's lease kept for a failed `dbp-nobody`; Task 13's force-open outcome.
- Produces:
  ```go
  const leftoverMarkerEvery = 30 * time.Second
  func (d *Driver) leftoverMarker(ctx context.Context, db *sql.DB) (left bool, err error) // own marker is -u, no lock file, MySQL writable
  func (d *Driver) guardLeftoverMarker(ctx context.Context, h Host, now time.Time)        // from GuardTick, every 30 s: dbp-nobody without a lift; on success release a lease kept for it
  func (d *Driver) nobodyBeforeLock(ctx context.Context, db *sql.DB) error                // writes nobody (or the new marker) first; failure → P418 (P416c in lockForPromote)
  func NobodyBeforeLockCLI(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error // for lock-master
  func textMarkerLeft(err error) string // P418
  // proto.MySQLStatus gains:
  PromoteMarkerLeft string `json:"promote_marker_left,omitempty"` // P418 while it stands
  ```
  Quarantine is not checked (spec). Log the P418 warning through `warnLimited`.
- Texts: P418 (spec line 1129), P416c (line 1118).

- [ ] **Step 1: Write failing tests**: `TestLeftoverMarkerRetriedEvery30s`, `TestLeaseKeptUntilNobody` (m4: a candidate polling the lease never reads it free while the marker is `-u`), `TestLockPathsWriteNobodyFirst` (lockForPromote P416c with the backup-lock suffix; `setReadOnly{on}` P418; `configure{replica}` P418; `dumpFrom`/`cloneFrom` entry P418; CLI `lock-master` P418), `TestQuarantineNotCheckedForLeftover`, `TestStatusPromoteMarkerLeft`. Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/ -run 'TestLeftoverMarker|TestLeaseKeptUntilNobody|TestLockPathsWriteNobodyFirst|TestQuarantineNotCheckedForLeftover|TestStatusPromoteMarkerLeft' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E** `TestE2EOpenKeepsLeaseUntilNobody`: the agent's own `dbp-nobody` after its opening fails (a `dbpanel_repl` session holds `LOCK INSTANCE FOR BACKUP`); the lease stays held; a waiting candidate never reads it free while the marker is `-u`; after the backup lock is released, `nobody` lands within 30 s and the lease is released; P418 shown in status meanwhile.
- [ ] **Step 4: Run** Step 1 command with `flock <lock>` and `-race` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EOpenKeepsLeaseUntilNobody' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): retry a leftover lock marker and refuse to lock meanwhile`.

### Task 15: Panel part B: `PromoteLockClaimed`, P403, no relock while claimed

Spec 6.2 ("Panel di atas kunci yang diklaim", C2), 7, 8 (all), 9 (P403),
13 (C2, C3, panel e2e). Not weaker than today: when the status says nothing
(older agent), the panel behaves as today.

**Files:**
- Create: `P/promote_claimed.go`, `P/promote_claimed_test.go`
- Modify: `P/promote.go` (`relock` `:705`, `promoteCatchUp` `:717`, `promoteNewMaster` deadline fields `:790-797`), `P/promote_unlock.go` (refusal display, `UnlockPromoteLock` `:558`), `internal/panel/monitor/promote.go` (`textLockKeptUnlock` `:412`), `W/job_detail.html` (`:137`), `W/master_detail.html` (`:111`), `W/server_detail.html` (P418 line), `internal/panel/web/handlers_jobs.go`, `internal/panel/web/handlers_mysql.go`
- Test: `internal/panel/e2e_5b3d_test.go`, `internal/panel/web/web_jobs_test.go`

**Interfaces:**
- Consumes: Task 9 `MySQLStatus.PromoteLockClaimed`; Task 14 `PromoteMarkerLeft`.
- Produces:
  ```go
  func (jr *jobRun) oldMasterClaimed(ctx context.Context) (claimed, known bool) // fresh mysql.status of the old master; nil field → (false, true); call failed → (false, false)
  func textClaimedBox(master string) string                                   // P403
  const textLockKeptClaimed = /* P420, Spec question 7 */ ""
  ```
  When `claimed`: no `relock`, no catch-up, `mysql.promote` without `LockRemainingSec` and `LockDeadline`. When `!known`: the step fails with the existing retryable text, nothing sent. The job page and the master page show the P403 box instead of the **Buka kunci promote** form while the old master reports claimed; the lock-kept notice uses P420 for a claimed lock; the server page shows `PromoteMarkerLeft` with the agent label.
- Texts: P403 (spec line 1072); P420 (Spec question 7).

- [ ] **Step 1: Write failing tests**: `TestPromoteRetryClaimedNoRelockNoDeadline`, `TestPromoteRetryUnknownClaimSafe` (Review Focus 5), `TestJobPageClaimedShowsP403NoUnlockButton`, `TestMasterPageClaimedShowsP403`, `TestLockKeptNoticeClaimedP420`, `TestServerPageShowsP418`, `TestCancelAfterClaimShowsP403AndRetry` (Review Focus 4), `TestP403NamesNoReplicaPage` (C3). Run `go test ./internal/panel/orchestrator/ ./internal/panel/web/ ./internal/panel/monitor/ -run 'TestPromoteRetryClaimed|TestPromoteRetryUnknownClaim|TestJobPageClaimed|TestMasterPageClaimed|TestLockKeptNoticeClaimed|TestServerPageShowsP418|TestCancelAfterClaim|TestP403Names' -count=1` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E tests** (spec 13): `TestE2EAbortAfterClaimHasExits` (failure injected after the lease is free: P403 without the button; **Ulangi dari tahap ini** finishes; variant: `unlock-master` prints P404, `ya`, M writable, B replica), `TestE2EMasterRestartDuringLock` (MySQL M restart, and a variant with agent M restart, before the claim: `Claimed` with the cause, guard and **Buka kunci promote** do not open (P400); **Ulangi** finishes; variant `unlock-master` with `ya` opens M, B stays replica), `TestE2EClaimedPastDeadlineFinishes` (short lock timeout, failure after the lease is free, deadline passes, **Ulangi** finishes), `TestE2EUlangiAfterCapFull` (P407b, **Ulangi** prints P407b again, not P407; `unlock-master` opens M), `TestE2EForcedUnlockAgainstReconnectingHolder` (spec 13 in full: reconnecting claim holder and a backup-lock holder, candidate stopped; `--ya` exits 1 with P413 naming the last resort; without `--ya` P413 then P417, other answers refused, `buka paksa` opens M; after the backup lock is released `nobody` within 30 s and P418 gone; during P418 `lock-master` and panel locking refused; the candidate restarted with **Ulangi** refuses (M flags OFF); variant I1: while the CLI waits for `buka paksa`, **Ulangi** for a running candidate: whichever claims first wins, never both writable).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EAbortAfterClaimHasExits|TestE2EMasterRestartDuringLock|TestE2EClaimedPastDeadlineFinishes|TestE2EUlangiAfterCapFull|TestE2EForcedUnlockAgainstReconnectingHolder' -count=1 -timeout 9m` (split if over 9 min) → PASS; `go test -tags e2e_browser -run 'TestE2EBrowser' -timeout 20m ./internal/panel/` → PASS; whole touched panel packages once.
- [ ] **Step 5:** `graphify update .`; commit `feat(panel): show the claimed promote lock and finish it without a relock`.

**Checkpoint after Task 15** (controller gates incl. `make test`, `make test-e2e`).

---

## Part C (rest)

### Task 16: AG2-6: install files written whole or not at all

Spec 10 (AG2-6, M13), 13 (AG2-6).

**Files:**
- Modify: `internal/agent/config/config.go` (`Save` `:69`, `WriteFile` `:80`), `internal/agent/pair.go` (`:402-406`), `internal/agent/localpair.go`, `internal/agent/runtime.go` (start)
- Test: `internal/agent/config/staged_test.go` (create)

**Interfaces:**
- Produces:
  ```go
  const stagingDirName = ".pair-staging" // inside the config dir
  const stagingDoneName = "DONE"
  func WriteStaged(dir string, files map[string][]byte, cfg Config) error // write + fsync each into staging, DONE, then rename each into place with agent.yaml last, fsync dir
  func SettleStaged(dir string) (settled bool, err error)                // at start: DONE and every entry passes the pin-file trust rules (root-owned, not group/other-writable, not a symlink, regular file) → finish; otherwise remove the staging dir and keep the old files
  ```
- [ ] **Step 1: Write failing tests**: `TestWriteStagedCrashAtEveryPoint` (a seam fails at each write, fsync, DONE and each rename; then `SettleStaged`: the old pair or the new pair is whole, never mixed), `TestSettleStagedUntrustedDiscarded` (symlink, mode 0666, non-root owner through a uid seam), `TestSettleStagedWithoutDoneDiscarded`. Run `go test ./internal/agent/config/ -run 'TestWriteStaged|TestSettleStaged' -count=1` → FAIL.
- [ ] **Step 2: Implement**; `Pair` and the local pair use `WriteStaged`; agent start calls `SettleStaged` before loading the config.
- [ ] **Step 3: Run** Step 1 command → PASS; `go test ./internal/agent/ -run 'TestPair' -count=1 -timeout 9m` → PASS; `bash scripts/install_test.sh` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `fix(agent): write the pairing files whole or not at all (AG2-6)`.

### Task 17: PC2-1: token spent only with the certificate, audited (P410)

Spec 10 (PC2-1, M13), 9 (P410), 13 (PC2-1).

**Files:**
- Modify: `internal/panel/store/tokens.go` (`PeekPairToken` `:211`, `ConsumePairToken` `:224`), `internal/panel/store/servers.go` (`MarkPaired` `:182`), `internal/panel/agentapi/pair.go` (`PairHandler` `:101`, audit helpers `:255-279`)
- Test: `internal/panel/store/tokens_test.go`, `internal/panel/agentapi/pair_test.go`

**Interfaces:**
- Produces:
  ```go
  func (s *Store) ConsumePairTokenAndMarkPaired(token string, now time.Time, serverID int64, certSerial, address string) (PairToken, error) // one transaction: UPDATE … WHERE unused; rows affected must be 1, else rollback and ErrTokenUsed
  const textPairFailedAt = "pemasangan agent gagal di tahap %s: %s" // P410
  ```
  Order in `PairHandler`: peek (no spend) → sign the certificate → `ConsumePairTokenAndMarkPaired`. Every failure after a valid peek writes an `agent_pair` audit row with P410 (stage and cause).
- Texts: P410 (spec line 1135).
- [ ] **Step 1: Write failing tests**: `TestPairTokenSurvivesSignFailure`, `TestPairConcurrentSameTokenOneWins` (second: 0 rows, rollback, its certificate never recorded, P410 audit row), `TestPairAuditP410EachStage`, `TestPairTxRollbackLeavesTokenUnused`. Run `go test ./internal/panel/store/ ./internal/panel/agentapi/ -run 'TestPairToken|TestPairConcurrent|TestPairAudit|TestPairTx' -count=1` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** Step 1 command with `-race` → PASS; whole `./internal/panel/store/` and `./internal/panel/agentapi/` once.
- [ ] **Step 4:** `graphify update .`; commit `fix(panel): spend the pairing token only with the certificate (PC2-1)`.

---

### Task 18: README, Panduan, guard test

Spec 5.5 (P397b), 9 (P409, "README 'Memperbaiki baris merah' dan Panduan
mendapat P392 sampai P418 (tanpa P406)"), P416a's README reference (Mn1),
6.9 (lock-model sentence), 11 (R-D1 … R-D10 as operator-facing limits where
README lists limits), owner decision 1 (documented limit).

**Files:**
- Modify: `README.md` ("Memakai bekas replika sebagai server mandiri" `:6181`, "Pembaruan", "Memperbaiki baris merah", the promote lock model paragraph, the limits list), `W/panduan.html` (`#bekas-replika-mandiri` `:165`, `#baris-merah`), `internal/panel/web/guide_readme_test.go`

**Interfaces:**
- Consumes: every text constant added by Tasks 2–17 (copied from code, not from this plan).
- Produces: `TestGuideCoversClaimTexts` in `guide_readme_test.go`: each of P392 … P418 (no P406), P419, P420 and any P421+ appears in README and in the Panduan with an exit that exists.

- [ ] **Step 1: Write `TestGuideCoversClaimTexts`** listing the text constants; run `go test ./internal/panel/web/ -run 'TestGuideCoversClaimTexts' -count=1` → FAIL.
- [ ] **Step 2: Run every command the new docs quote** (`set-role master`, `unlock-master` with and without `--ya`, `forget-replica`, the P393 SQL, the P416b fix) on a trial mysqld in a temp dir under `flock <lock>`; note outputs in the report.
- [ ] **Step 3: Write the docs**: P397b replaces the SQL in "Memakai bekas replika sebagai server mandiri" (README and Panduan; `SET PERSIST` stays only for agent 0.2.0 or older); P409 paragraph in "Pembaruan" (spec line 1133); "Memperbaiki baris merah" entries for P392 … P418 (no P406) and P419/P420 with their exits; P416a's lasting fixes (block the host at this server's firewall, or change the `dbpanel_repl` password and point every replica at it again); the lock-model sentence of spec 6.9 (line 906–910) where README states the 5b-3c model; R-D1 as a documented limit (network impersonation of the old master; emergency promote without a root step).
- [ ] **Step 4: Run** `go test ./internal/panel/web/ -run 'TestGuide|TestReadme|TestScreensLinkToGuides' -count=1` → PASS.
- [ ] **Step 5:** commit `docs: candidate claim, root consent for former replicas, new exits`.

**Final checkpoint after Task 18** (controller gates incl. `make test`, `make test-e2e`).

---

## Self-review notes

- **Coverage.** Spec 5.1–5.7 → Tasks 2–5 (5.7 test in Task 3); 6.1–6.9 →
  Tasks 7–11, 13–15; 6.8 → Task 12; 10 → Tasks 6, 16, 17 (AG2-9 and AG2-12
  need no work); 12 → Task 1; every e2e test named in 13 is owned:
  HostileRelease (3), DetachThenPrepare (5), FakeCandidate (11), AbortAfterClaim
  (15), MasterRestartDuringLock (15), MasterRestartAfterClaim (11),
  UnlockMasterRace (13), MixedOldMarker (10), ListedReplicaAuthRefused (12),
  ClaimedPastDeadline (15), NoLiftDuringPlannedPromote (11), UlangiAfterCapFull
  (15), LockRefusedWhileClaimHeld (10), ForcedUnlock (15), LeaseNameHeldByOther
  (11), OpenKeepsLeaseUntilNobody (14), LockFailureReleasesLease (10); D16
  exit checks: P393 (Task 5 Step 1), P408 (Task 1 Step 2). "Yang harus tetap
  lulus" runs at the checkpoints.
- **Spec mistakes 15.1–15.8** each have a named test: 1 → Task 9
  `TestLeaseGuardIgnoresPromoteMu`, `TestLeaseTickFlockBusySkips`; 2 → Task 8
  `TestClaimStepOrder`, Task 11 e2e FakeCandidate; 3 → Task 2
  `TestEvidenceUnreadableCounts`, Task 3 table test; 4 → Task 8
  `TestPostClaimTextsNoPanelUnlockPromise`, Task 15 e2e; 5 → Task 11
  `TestOpenPathClaimChecksInsideFlock`; 6 → Task 11
  `TestOpenWritesOnlyOnLeaseConn`, Task 15 restart e2e; 7 → Task 8
  `TestClaimReleasedOnlyAfterOpenStatement`, Task 13 race e2e; 8 → Task 13
  `TestUnlockOrderNobodyClaimOpen`.
- **Types.** `ReplicaEvidence`/`EvidenceKind` (2) used in 3, 4, 13;
  `leaseSession`, `claimSession`, `lockFree`, `lockHolder`, `ownsLock`,
  `holderAccount` (7) used in 8–11, 13; `PromoteLock` claim fields and
  `markClaimedLocked` (9) used in 10, 11, 13; `PromoteLockClaimed` (9) used
  in 15; `PromoteMarkerLeft` (14) used in 15; `UsedNoncesAtCap` (6) used in 8.

## Spec questions for the controller

1. **`-k` marker.** The brief lists a "`-k` marker" for part B. The spec
   (revision 3 onward, 6.1 and 18 C1/N2) removed `-k`: the only new form is
   `-u`, and "Tidak ada bentuk `-k`". *Recommended:* build `-u` only (this
   plan); Task 7's parser rejects `-k`.
2. **Measurement list.** The brief says U-D1 … U-D13; the spec now voids
   U-D12 and U-D13 and adds U-D14, U-D15, U-D16, while section 14 item 1 names
   only "U-D1 sampai U-D11 dan U-D14" although 12 calls U-D15 "Diandalkan".
   *Recommended:* measure U-D1–U-D11 and U-D14–U-D16, record U-D12/13 as void
   (Task 1), and treat U-D15 as load-bearing for part B.
3. **Order after the old master's own opening when `dbp-nobody` fails.**
   6.4 (d) says "nobody, lalu sewa dilepas, lalu berkas kunci dihapus"; m4
   says the lease is kept until `nobody` is written. Read together, a failed
   `nobody` leaves the lock file on a writable master, and `ensureLocked`
   would lock it again on the next round (an opening the panel was told
   succeeded is undone). *Recommended:* `OpenWrites` on the lease session →
   `nobody` → remove the lock file → release the lease only once `nobody` is
   written (kept and released by Task 14's retry otherwise). Same success
   path, and the m4 guarantee holds.
4. **I4 test assertion (13).** "sesudah 'ya' menulis E2 sebab P392d; lalu
   `setReadOnly{off}` dari panel ditolak P392" is stated for `unassigned`,
   `replica` and `quarantined`; on `replica`/`quarantined` the existing role
   refusal (`replicaLike`) answers first. *Recommended:* assert P392d on
   `unassigned`; on the other two assert E2 written and the existing role
   refusal.
5. **Gate row "Bekas replika" text.** 5.5 says the row is red while
   `OpenNeedsRoot` is filled, with P395; 8 says P395 uses only the source pin
   from `Report` and shows only with a pin, and P392e is never summarised as
   P395. For E2-only, E4, E3 (needs STOP REPLICA first) and P392d (a former
   master) P395's words would be false. *Recommended (Tasks 3, 5):*
   `OpenNeedsRoot *string` (nil = older agent) carries the cause, a sibling
   `OpenNeedsRootKind` tells replica/channel/claimed/unreadable; the row is
   red for any kind; kind replica → P395 with the cause (+P396); other kinds →
   the agent's cause with the agent label and no P395 wording; older agent →
   P395 from the pin only.
6. **Last-read texts after the claim (6.9, R209).** The spec requires that no
   text printable after step 4 promises a panel unlock, but gives no
   replacement wording; at least the last-read forms P370
   (`textBootChangedLast`) and P385 (`textMarkerAbsentLast`) say the panel
   opens the lock or to press **Buka kunci promote** (P385 cannot follow a
   claim, since a claim needs a `-u` marker; P370 can). *Recommended:* new ids
   from P421, each the existing text with its exit sentence replaced by
   P407b's exit sentence ("Master lama sudah diklaim dan tetap terkunci. Untuk
   membatalkan promote: jalankan di master lama sudo dbpanel agent
   unlock-master; perintah itu menyebut server mana yang harus diperiksa dan
   bertanya dulu"), the owner to read them with the Task 8 report.
7. **Lock-kept notice while claimed (8).** "peringatan 'master terkunci'
   panel menyebut `unlock-master`, bukan tombol" has no text; T16
   (`textLockKeptUnlock`) names the button. *Recommended:* **P420** (not in
   the spec) = the T16 notice with its tail replaced by P403's three sentences
   from "Untuk menuntaskan promote: …" to "… bertanya dulu."
8. **E2 write failure text (5.1).** "Gagal menulis berarti perintah itu
   ditolak … (P392 dengan sebabnya)", but P392 speaks of making the server
   master or opening it, which is false for a refused `releaseRole` or
   `resetReplica`. *Recommended:* **P419** (not in the spec):
   `catatan bekas replika tidak bisa ditulis (%v), jadi perintah ini ditolak dan tidak ada yang diubah. Perbaiki sebabnya (lihat log agent), lalu ulangi langkah ini dari panel`.
9. **P408 fallback wording.** If Task 1's reinstall check fails, the spec
   says P408 names the README "Pembaruan" step instead of the button, without
   the words. *Recommended:* replace "(Pasang ulang agent di halaman
   servernya)" with "(langkah di README bagian Pembaruan)", nothing else.
