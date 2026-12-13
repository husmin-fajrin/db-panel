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
flock and opens on the lease session only, in one order (`OpenedAt` →
`OpenWrites` → `OpenDone` → `nobody` → remove the file → release the lease
once `nobody` is written), and a lock file is never relocked once `OpenDone`
is on it. The candidate takes
`dbpanel_promote_claim` on the old master, waits (≤ 20 s) for the lease to be
free, re-reads, writes its record, re-checks on the claim session and opens,
releasing the claim only after the opening statement. Root's `unlock-master`
writes `dbp-nobody` first and demands a free claim, with a typed
"buka paksa" last resort. The panel learns the claimed state from a new
status field and shows P403 instead of **Buka kunci promote**. Rule S
(spec 6.10; Tasks 3b and 3c, first because it fixes live code): every
statement that can queue on a MySQL lock runs through `boundedExec`, every
lift through `liftedWrite`, which puts `super_read_only` back first, kills the
waiters ahead of it and never leaves ON/OFF unseen. Load rule (spec 5.2a,
R223; Task 3d): on any non-master role the agent locks MySQL read-only (now
and after a restart) before it loads or replicates data from another
server.

**Tech Stack:** Go 1.26, `CGO_ENABLED=0`, no new dependencies; MySQL 8.0.46
test server through `internal/agent/drivers/mysql/testmysql`; panel
end-to-end tests `internal/panel/e2e_*_test.go` (new file
`internal/panel/e2e_5b3d_test.go`).

**Spec:** `docs/superpowers/specs/2026-12-11-rencana-5b-3d-klaim-kandidat-dan-persetujuan-root-design.md`
(revision 16, commit `206d815`; revision 6 settled the nine planner questions, revisions 7 and
8 are the safety re-checks 4 and 5 of the opening order, revisions 9–12 add section 6.10, rule S,
from the U-D9 measurements and re-checks 6–8, revisions 13–15 add section
5.2a, the load rule, from the Task 3 review and re-checks 9 and 10, revision 16 adds
5.2b, release and restart, R225, R226). Owner decisions of 2026-12-12 (all four "ya", binding):
(1) emergency promote stays without a root step and network impersonation of
the old master is an accepted, documented limit (R-D1); (2) a restart of the
old master's agent or MySQL, or loss of the lease session, during a promote
lock leaves it locked until **Ulangi dari tahap ini** or `unlock-master`;
(3) AG2-5: the promote is refused before locking when a listed replica
answers but refuses login (P405); (4) the root-only typed "buka paksa" last
resort is built. Binding sections: 2, 3, 5, 6, 7, 8, 9, 10, 12, 13; section
15 lists the mistakes the reviewers look for. Abbreviations as in the spec:
`A/` = `internal/agent/drivers/mysql/`, `P/` = `internal/panel/orchestrator/`,
`W/` = `web/templates/`. Code locations below were read at `b43007c`
(rule S, Tasks 3b and 3c: at `7972d08`); implementers re-check them before editing.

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
- **Load rule (spec 5.2a, R223; built in Task 3d).** On every role but
  master, `mysql.configureReplication`, `mysql.dumpFrom`,
  `mysql.cloneFrom`, `mysql.startReplica` and `mysql.startUntil` first make
  MySQL read-only for every account, now and after a restart, through
  `boundedExec`, under `muatBukaMu`. They refuse (P430) only when the agent
  cannot do that. Lock order (R235): `muatBukaMu` → `promoteMu` → lift lock →
  `Pins.mu`; `muatBukaMu` is never taken while holding `promoteMu`. Any later task that adds a command sending `CHANGE REPLICATION
  SOURCE` or `START REPLICA` either goes through this rule or refuses
  without a channel; Task 3d's `TestChannelCommandsListedOrNeedChannel`
  enforces it. R223: "O1 is closed now, not deferred; the rule adds no step to honest flows".
  Spec 5.2b (R225; built in Task 3e): on `replica`, `quarantined`, or
  `unassigned` with evidence, `mysql.resetReplica`, `mysql.releaseRole` and
  `mysql.restart` first store ON/ON through `boundedExec`, or are refused
  with P432 before anything else happens. After the start, `restart`
  re-reads the flags and locks again (P433). There is no periodic pass; the
  residual is R-D12.
- **No lift in a planned promote.** No path added by this plan lifts
  `super_read_only` on a locked old master. Part B adds only two lifts, both
  through `liftedWrite` (Task 3c): root's `unlock-master` writing
  `dbp-nobody` first (Task 11), and the cleanup of a leftover `-u` marker on
  a read-only master without a lock file (Task 10, spec 6.4 I2).
- **Rule S (spec 6.10; built in Tasks 3b and 3c).** Every marker GRANT or
  REVOKE, `LockWrites`, `SET GLOBAL super_read_only` (lift and put-back) and
  `OpenWrites`, in the agent and the CLI, on 5b-3c and 5b-3d paths alike,
  goes through `boundedExec` (Task 3b). Every lift goes through
  `liftedWrite` (Task 3c). No path sends these statements itself; Task 3c's
  `TestQueueableStatementsOnlyThroughHelpers` enforces it for every later
  task. Each later task that adds such a statement (Tasks 9, 10, 11, 14, 15)
  uses the helpers and says so.
  - No path reports a failure, or releases a flock, `promoteMu` or the lift
    lock, before the statement is confirmed stopped (S2).
  - The text a path prints follows the state re-read afterwards.
  - A put-back failure always reaches the caller (S6).
  - **R219:** the tasks that rely on U-D9 (10, 11, 13, 14, 15) start only after the owning task has built rule S AND the U-D9h gate (all its listed cases, on real mysqld, each in its own process under the flock) passes: path within the bound, flags ON/ON, the put-back error reaches the caller, nothing lands later. The owning task is Task 3c.
- **Named locks are taken with timeout 0, never waited on.** The only new
  waits are the candidate's ≤ 20 s poll for the lease (holds neither
  `promoteMu`, a flock nor a question) and the CLI's ≤ 30 s poll for the
  claim, which runs **under the lock file's flock** as spec 6.4 CLI 2–5
  orders (flock taken at step 2 and held through `nobody`, the claim wait and
  the opening) but never under `promoteMu` or a question; the lease guard
  skips its rounds while the CLI holds the flock and marks `Claimed` on the
  first round after. The lease guard never takes `promoteMu` and never waits
  for the flock.
- **Exact values from the spec:** lease name `dbp-sewa-<nonce>` (nonce 16
  lowercase hex, 25 characters); claim name `dbpanel_promote_claim`; marker
  `dbp-<uuid32>-<nonce16>-<boot8>-u` (64 characters; U-D3 fallback
  `<boot6>`, 62); rule S bounds (spec 6.10 S1, the `wait*` constants of
  Task 3b):
  - marker GRANT/REVOKE: 10 s without a lift, 2 s under any lift;
  - the lift: 10 s (2 s in quarantine and at rebuild end);
  - one put-back round: 5 s, kill loop every 100 ms;
  - `LockWrites`: 2 s in `ensureLocked`, 20 s in `holdCandidate`, 10 s
    everywhere else;
  - `OpenWrites`: 10 s;
  - client context: wait + 5 s;
  - `KILL QUERY` confirmed every 1 s for at most 15 s, then `KILL`;
  - CLI put-back: at most 60 s (P426);
  - rebuild-end `nobody`: every 30 s for at most 10 minutes (P428).

  Lease session `SET SESSION wait_timeout = 31536000`, pinged
  every 10 s; lease guard every 250 ms (U-D4 fallback 1 s); candidate polls
  the lease every 250 ms for at most 20 s (U-D4 fallback 1 s); CLI waits for
  the claim at most 30 s; guard re-lock `SET SESSION lock_wait_timeout = 2`;
  leftover-marker retry every 30 s; `OpenNeedsRoot` at most 650 bytes, only the cause part cut (spec 5.5, R222, R226);
  used-nonce list: 1 MiB to use a new nonce, 8 MiB hard cap for cleanup;
  `set-role master` greeting probe bound 5 s; promote margin (2 min) checked
  only while the lease is held.
- **Text ids.** P392 … P433 and P408b as the spec fixes them (P406 unused;
  sub-forms P392a–e, P398a–f, P407b, P416a–c, P418a, P425a). Each task names its ids; the
  wording is in spec section 9 under that id (revision 12; looked up by id,
  not by line, because the spec's line numbers move) and the implementer
  copies it from there verbatim (revision 16 for P429–P433). **Next free id: P434.** An
  implementer who must add another text takes the next free id, marks it
  "not in the spec", lists it in the task report, and makes it true in every
  state it can appear in, naming only exits that work there.
- **Opening order on the old master (spec 6.4 "Urutan pembukaan", the only
  one; agent paths 1, 2 and CLI `unlock-master`, all under one flock hold):**
  1 `OpenedAt` to the lock file (atomic, fsync; means only "started") → 2
  `OpenWrites` (agent: on the lease session after the U-D14 ownership check;
  CLI: on its own connection after `nobody` first and the claim fence) → 3
  **`OpenDone`** to the lock file (atomic, fsync), only after `OpenWrites`
  succeeded: the only proof this path opened M → 4 `nobody` → 5 remove the
  lock file **whatever `nobody` did** → 6 the agent releases the lease **only
  once `nobody` is written** (otherwise the leftover-marker rule). The
  panel job reports success only after 5.
- **Guard and `ensureLocked` on a standing lock file (spec 6.4; built in Task 9):** `OpenDone`
  set → never lock again, whatever `read_only` reads; only finish 4–6 (no new
  `OpenWrites`). `OpenDone` absent (with or without `OpenedAt`) → "not opened
  by this path": clear `OpenedAt`, then today's 5b-3c behaviour (relock when
  `read_only` is OFF; the quarantine branch still runs). On this path (a
  standing file read by the guard, `ensureLocked` or the start settle)
  `Claimed` is written only when the lease is really gone (the two other
  writers are unchanged: the lease guard's claim-held round and opening rule
  (c) write `Claimed` and **then** release the lease, spec 6.3 and 6.4 (c)), judged by the agent from its **live**
  lease session only (a pinned session exists, pings, and on it
  `IS_USED_LOCK(lease) = CONNECTION_ID()`; NULL, error, no session or a
  failed ping = gone), never from the stored `LeaseConn` (MySQL reuses ids
  after a restart). While the agent still holds the lease the lock is "not
  claimed" with today's 5b-3c texts. The CLI, which has no lease session,
  judges from outside: `IS_USED_LOCK(lease)` ≠ `LeaseConn`, **or** MySQL's
  start time now (`NOW() - Uptime`) differs from `LeaseStart` by more than a
  few seconds, or NULL/error → claimed (doubt means claimed, P404).
- **Lock file not writable (spec 6.4, Mn-a):** `OpenedAt` fails → stop
  before `OpenWrites`, nothing changed, **P423**. `OpenDone` fails after
  `OpenWrites` → continue to `nobody` and the file removal (without a file
  nothing can be relocked). `OpenDone` **and** the removal both fail → that
  path itself runs `LockWrites` again, reports no success, **P424**; a lease
  the agent holds stays held.
- **Measure first, stop rule.** Task 1 measures before any product code. If a
  measurement contradicts the spec, the task stops, changes no product code
  and reports; nobody improvises a different mechanism. Which later tasks
  stop is stated in Task 1, restated in the part B header, where the U-D9 line
  is replaced by R219. **R221:** the exact kill set is settled by that task against the gate; if a gate case cannot pass with the spec's rule, the implementer stops and reports BLOCKED with the evidence — no loosening. ("That task" is Task 3c.)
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
  the task that adds the row (the guard test demands it: Task 5). A text
  that sends the operator to a README or Panduan section gets that section
  in the task that ships the text (F5): P397b with P397a in Task 5, the
  P416a entry in Task 14. Every other README/Panduan change is done in the
  closing docs Task 18:
  - P409;
  - the "Memperbaiki baris merah" entries for the other ids of P392 … P433
    (with P408b, P418a and P425a);
  - the lock-model sentence;
  - the R-D1 and R-D11 limits;
  - the backup notes of spec section 0 item 11 and of P427.

  None of P425–P428 sends the operator to a docs section; their exits are
  SQL as MySQL root, stopping a named job, or **Ulangi dari tahap ini**. Commands quoted there are first run by the
  writer on a trial mysqld in a temp dir; quoted texts are copied from code.
- **Mixed versions** (spec 6.6): new proto fields are optional
  (`omitempty`, pointers where "not reported" must differ from "false");
  `proto.HealthSnapshot` stays comparable with `==`. Panel 0.2.0 with a new
  agent and the reverse keep working.
- **CHANGELOG:** one version row per task; the controller writes it (Task N
  is 0.2.(109+N): Task 1 = 0.2.110 … Task 18 = 0.2.127; the inserted Tasks 3b
  = 0.2.128, 3c = 0.2.129, 3d = 0.2.130 and 3e = 0.2.131, although they run after Task 3). Implementers
  do not edit `CHANGELOG.md`.
- **One worker at a time;** each task leaves the tree green for its focused
  tests and never weaker than today at its end: every task from 2 to 18
  says why in its header. **No operator text ships before the exit it names
  works** (F5): part B is built dormant and switched on in Task 15 (see the
  part B header). **Every test lives in the task whose code makes it pass;**
  a test that a later task makes false is named in that later task with its
  replacement, never left red or silently deleted (F1, F2). Small commits; no amend, no force-push; commit trailers are given
  by the controller. Long gates are the controller's, at checkpoints.
- **Rule S start gate (controller only, R219):** after Task 3c, the
  controller reads its U-D9h gate report (every case PASS, each run in its
  own process under the flock) before Task 10 is dispatched. Tasks 3d, 3e,
  4–9, 12, 16 and 17 do not depend on it (3d needs only Task 3b; 3e needs
  3d).
- **Gates (controller only):** after Task 5 (part A and rule S), Task 11 (part B
  dormant core and CLI), Task 15 (part B switched on) and Task 18:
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
   Expected (R249): against the agent's own repeating holders (a guard round
   holding the flock up to 2 s every 5 s, the standing-file settle each
   round) the lease is released (and `Claimed` written) within one free gap
   plus one 250 ms round, inside the candidate's 20 s; a busy flock only
   skips a round and never blocks the guard. Against a holder that leaves no
   gap (the CLI's 30 s wait) nothing is released while the flock is held,
   `Claimed` and the release happen on the first round after it is let go,
   and the candidate's 20 s expiry is the safe P398 cancel (spec 6.3).
   Test: Task 9 `TestLeaseReleasedWithin20sUnderFlockContention`.
2. **First guard round after an agent restart runs before the start
   settle.** Expected: no opening path (guard deadline, `mysql.unlockPromote`)
   can run on a lock with `ClaimRule` before `Claimed` (cause `agent menyala
   ulang`) is on disk; the deadline open is refused P400. Tests: Task 9
   `TestStartSettleBeforeFirstGuardTick` (the file) and Task 15
   `TestNoOpenBeforeStartSettle` (no opening).
3. **A claim that blips** (candidate takes `dbpanel_promote_claim` and its
   session drops within one guard interval, e.g. a network hiccup). Expected:
   the candidate cancels with P398 before opening; if the guard never saw the
   claim, the old master still holds its lease and **Buka kunci promote** /
   the deadline open it as today; if it saw it, P403/P400 exits apply. No
   state where neither works. Test: Task 15 `TestClaimBlipLeavesMasterSelfOpenable`.
4. **"Batalkan promote" or the automatic undo after the claim.** Expected:
   the refusal (P400/P402) leads the job page to the P403 box with
   **Ulangi dari tahap ini** still offered, never to a generic failure
   without exits, and never to a **Buka kunci promote** button. Tests: Task
   13 `TestCancelAfterClaimShowsP403AndRetry`, Task 15
   `TestE2EAbortAfterClaimHasExits`.
5. **The panel's view of `PromoteLockClaimed` is stale or nil** right after a
   claimed failure (report not yet in, or an agent that does not report it).
   Expected: "Ulangi" decides on a fresh `mysql.status` of the old master; a
   status that cannot be read fails the step with an existing retryable text
   and the old master stays locked; it never relocks over a claimed lock and
   never sends a lock deadline then. Test: Task 13
   `TestPromoteRetryUnknownClaimSafe`.
6. **The opening order's crash windows** (spec 6.4, safety behaviour changed
   in revisions 6–8). Expected: a lock file is never relocked once `OpenDone`
   is on it, whatever `read_only` reads; `OpenedAt` without `OpenDone` is
   always read as "not opened" and relocked (quarantine branch intact); no
   panel job reports an opening done before the file is removed; `Claimed`
   is decided from the live lease session, never from the stored
   `LeaseConn`; at every crash point M and the candidate are never both
   writable. Tests: Task 9 `TestEnsureLockedNeverRelocksOpenDone`,
   `TestClaimedOnlyWhenLeaseReallyGone`; Task 11 `TestUnlockCLICrash*`,
   `TestUnlockLeaseStartMismatchClaimed`; Task 15 `TestOpenCrash*`,
   `TestOpenLeaseKilledAfterOpenedAtAgentAlive`, `TestOpenDoneAndRemoveFailP424`.
7. **Rule S: a statement left on the server, or a put-back that loses**
   (spec 6.10, R-D11; live code). Expected:
   - none of the queueable statements is sent outside `boundedExec` or
     `liftedWrite`;
   - no path reports failure, or releases a flock, `promoteMu` or the lift
     lock, before PROCESSLIST shows the statement stopped;
   - no marker or DDL lands after a reported failure;
   - for a marker, nothing is lifted while a backup lock is visible;
   - the put-back is sent **before** the kill loop, and the loop kills
     exactly the spec's set (R221: never a widened exclusion list, never a
     skipped gate case);
   - `super_read_only` never stays OFF without P425, P425a or P426 naming
     the blocker;
   - P427 is used only on a server whose candidate is already master, and
     only for a blocker waiting on the backup lock;
   - `markPromoteOpt` and `clearOrphanMarkerRows` return the put-back error;
   - a restart mid-round resumes the put-back before any new lift.

   Tests: Task 3b `TestBoundedExecKillQueryThenConfirm`,
   `TestFlockAndPromoteMuHeldUntilConfirmed`; Task 3c
   `TestLiftedWriteEveryBranch`, `TestMarkPromotePutBackErrorReturned`,
   `TestQueueableStatementsOnlyThroughHelpers`,
   `TestPutBackPendingResumedAtStart`, and the U-D9h gate (R219, R220).
8. **The load rule (spec 5.2a, R223): a hostile order, or a new step in an
   honest flow.** Expected:
   - no order of open and load (re-checks 9 and 10) ends with a writable
     non-master holding another server's data;
   - `muatBukaMu` is taken only in the five handlers and the two openers,
     in the stated lock order, and never in the shared
     `ConfigureReplication`;
   - `configureReplication` claims E1 before its first statement;
   - P430 is returned only in the four states, each form saying the state
     as re-read, never "tidak ada yang diubah";
   - every honest flow in the spec's table sends the same agent commands as
     before, with no P430;
   - P431 appears only where the table says.

   Tests: Task 3d `TestE2EOpenThenLoadLocksFirst` (red first),
   `TestMuatBukaMuOrders`, `TestLoadRuleOrdersReal`,
   `TestLoadRuleP430EveryFormStateTrue`, `TestE2EHonestFlowsNoNewRefusal`,
   `TestE2ECreateReplicaUnaffected`, `TestE2EAppsOnlyReplicaRoutineWork`.
   For 5.2b, also expected:
   - a replica locked only through `SET GLOBAL` stays read-only across
     reset, release and restart;
   - P432 comes before any E2, replication statement, pin release or
     restart;
   - `restart` judges only the after-restart value;
   - `stopReplica` is untouched.

   Tests: Task 3e `TestE2EHostileReleaseThenRestartReadOnly` (red first),
   `TestReleaseRuleP432EveryFormStateTrue`, and
   `TestPanelCommandTableKeepsEvidence` without its restart skip.

---

## Task overview

Part B's task contents were reordered by the pre-flight scan (F5): see the
part B header for the "Was" column and the restated stop rules. Versions
stay Task N = 0.2.(109+N). Rule S (spec 6.10, revision 12) is split out of
spec 18's "Task 9" into two inserted tasks. They run right after Task 3,
because they fix live code and depend on nothing in Tasks 4–9 (see "Rule S"
below Task 3). Task 3d (spec 5.2a, revision 15) follows them, for the same
reason: it closes O1 on live code. Task 3e (5.2b, revision 16) is split
off 3d to keep one review gate each, and follows it.

| Task | Version | Part | Title | Gated by |
|---|---|---|---|---|
| 1 | 0.2.110 | – | Measurements on real mysqld; reinstall check | – |
| 2 | 0.2.111 | A | Former-replica record (E2) and evidence reader | – |
| 3 | 0.2.112 | A | Former-replica refusals in configure, setReadOnly, claimRole, Bootstrap | – |
| 3b | 0.2.128 | S | Rule S part 1: `boundedExec` on every statement that can queue; `BackupLockHolder`; U-D17 | U-D9, U-D10 as measured (Task 1) |
| 3c | 0.2.129 | S | Rule S part 2: `liftedWrite`, every lift through it, P425–P428, U-D9h gate (R219–R221) | Task 3b |
| 3d | 0.2.130 | A | Load rule (5.2a, R223): a non-master locks itself before a load; P430, P431 | Task 3b |
| 3e | 0.2.131 | A | Release rule (5.2b, R225): reset, release, restart store read-only first; P432, P433; R226 650 bytes, P429 forms | Task 3d |
| 4 | 0.2.113 | A | `set-role master` with evidence (P394, P411, P412) | – |
| 5 | 0.2.114 | A | Panel part A: gate row "Bekas replika", P397a, P393 sentence | – |
| 6 | 0.2.115 | C | AG2-4: used-nonce list caps | – |
| 7 | 0.2.116 | B | `-u` marker form, lease and claim primitives | U-D1, U-D2, U-D14, U-D15 (U-D3 form) |
| 8 | 0.2.117 | B | Candidate: claim, lease wait, final read, recheck (6.2) | as Task 7 |
| 9 | 0.2.118 | B | Lock file fields, lease guard, opening-order primitives, standing-file rule (dormant) | as Task 7 |
| 10 | 0.2.119 | B | Leftover `-u` marker: retry, P418, P418a, lock refusals (dormant) | as Task 7, and R219 (Task 3c's U-D9h gate) |
| 11 | 0.2.120 | B | CLI `unlock-master` with a candidate lock (P404, P413, P414, P417, P418a, P426 there) | as Task 10 |
| 12 | 0.2.121 | C | AG2-5: refuse the lock when a listed replica refuses login (P405) | U-D5 table |
| 13 | 0.2.122 | B | Panel part B: `PromoteLockClaimed`, P403, P420, P418a, no relock (dormant) | as Task 10 |
| 14 | 0.2.123 | B | `lockForPromote` preflight (backup lock: P416c) and lease (P415, P416a–c), 62-character marker | as Task 10 |
| 15 | 0.2.124 | B | Activation: `-u`, `ClaimRule`, P408; every self-opening path (P400–P402, P423, P424); part B e2e | as Task 10 |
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
  - `UD12_UD13_Void`: `t.Skip("void (spec 12): no lift in a planned promote; the lease lock replaces the accepted-sign item")`.
- [ ] **Step 2: Write `TestReinstallScriptReplacesAgentBinary`** in `internal/panel/web/` (D16 exit check for P408): render the script the panel serves for **Pasang ulang agent** on an already paired server and assert that it downloads `/agent/bin/<arch>` and installs it over the existing agent program path (not only when the file is missing). Record PASS or FAIL; FAIL is not a bug to fix here.
- [ ] **Step 3: Run** `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestClaimMeasurements' -count=1 -v -timeout 9m` (split by subtest pattern if needed) and `go test ./internal/panel/web/ -run 'TestReinstallScriptReplacesAgentBinary' -count=1 -v`. Record every value.
- [ ] **Step 4: Apply the stop rules and fallbacks** (report only; no product code):
  - **U-D1 or U-D2 fails → part B stops.** Tasks 7, 8, 9, 10, 11, 13, 14, 15 are not dispatched. The controller asks the owner: "Kunci bernama MySQL tidak berperilaku seperti yang diandalkan rancangan bagian B (hasil: …). Bagian B tidak bisa dibangun seperti disetujui. Lanjutkan bagian A dan C saja, lalu rancang ulang bagian B?" Tasks 2–6, 12, 16, 17 and the part A/C half of 18 continue.
  - **U-D14 fails in a way the ownership check cannot catch** (a statement on the killed pinned `*sql.Conn` succeeds **and** `IS_USED_LOCK(...) = CONNECTION_ID()` on it reads 1) → part B stops the same way. A silent reconnect that the check catches (reads 0 or fails) is the spec's "Bila": no change, Task 11 refuses with P400.
  - **U-D15 fails** (flags not ON after restart although `persisted_globals_load` is ON) → part B stops the same way: spec 12 and 14 item 1 rely on it (owner decision 2). `persisted_globals_load` OFF on a given server is not a measurement failure: that is the runtime refusal P416b that Task 10 builds.
  - **U-D9: the lift path does not return within 12 s** → Task 13 and Task 14 stop before code; spec 12 relies on U-D9 as an exit (m7: `liftGate` times out at 10 s, then P413 and P417), so the owner is asked. Other part B tasks continue.
  - U-D3: 64 rejected or cut → Task 7 uses `dbp-<uuid32>-<nonce16>-<boot6>-u` (62 characters, told apart by `-u`).
  - U-D4: visible load → Tasks 8 and 9 use 1 s for both polls.
  - U-D5: an error that cannot be classed → Task 12 counts it as "answered" (P405, master stays writable).
  - U-D6: selects which restart checks Task 5's e2e test runs.
  - U-D7: a shape the parser cannot read → Task 2 counts it as unreadable (P392e).
  - U-D10 (relied on for the bounded re-lock, spec 14 item 1): waits past `lock_wait_timeout` → Task 9 runs the re-lock with a 5 s context and `KILL QUERY <own id>` through the admin account, then retries next tick (spec 12 "Bila").
  - U-D11: row still there → no change (E3 stays present; E2 already written).
  - U-D16: whatever NULL/error shape → no change: every check counts NULL and error as "not free" / "not mine" (Tasks 7, 8, 9, 11, 13 unit-test it).
  - `TestReinstallScriptReplacesAgentBinary` FAIL → Task 10 uses **P408b** (spec section 9) instead of P408.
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
      CandidateUUID string    // set only when unlock-master removed a claimed lock (Task 11, P392d)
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
  // the one E3/E4 rule (F8), used by readEvidence and by Bootstrap (Task 3):
  type mysqlEvidenceInput struct{ HasChannel, ReadOnly bool; GTIDExecuted, ServerUUID string }
  func evidenceFromMySQL(in mysqlEvidenceInput) (ReplicaEvidence, error) // E3, then E4 (only while ReadOnly); error → EvidenceUnreadable
  func evidenceFromSnapshot(s Snapshot, p *Pins) ReplicaEvidence           // Bootstrap's entry: builds mysqlEvidenceInput from the snapshot fields Replica, ReadOnly, GTIDExecuted, ServerUUID, then evidenceFilesLocked under p.mu; no second copy of the rule
  ```
  `readEvidence` reads the four MySQL values with its querier and calls `evidenceFromMySQL`; `evidenceFromSnapshot` calls the same function. Read order (spec 5.1): MySQL first (E3 `SHOW REPLICA STATUS` has a row; then `read_only`, `gtid_executed`, `server_uuid` for E4, which counts only while `read_only` is ON), then files (E1 source pin, E2). Any read that fails → `EvidenceUnreadable` with the error, unless E3 was already found.

- [ ] **Step 1: Write failing tests** in `A/former_replica_test.go`:
  - `TestFormerReplicaWrittenBeforeRelease`: `mysql.releaseRole` on a `replica` pin writes E2 (source = the pin) before the role changes; a seam that fails the write → refused with P419 (spec section 9, verbatim, `%v` the cause), role still `replica`.
  - `TestFormerReplicaWrittenBeforeResetWhenChannel`: `mysql.resetReplica` on `replica` and `unassigned` with a channel writes E2 before `ResetReplica`; no channel → no write; role `master` → no write; write failure → refused P419, `ResetReplica` not called.
  - `TestFormerReplicaRemovedOnlyByMasterPaths`: `SetRole` to `replica`, `unassigned`, `quarantined`, `settleRebuilt` and a load (`dumpFrom` claim) keep E2; `PromoteToMaster` removes it; `SetRole(master)` removes it after the role is written; a removal failure there returns `RoleWrittenError` (P335 text, cause appended).
  - `TestEvidenceOrderMySQLThenFiles`: a fake querier logs statement order; file reads happen after the last MySQL read.
  - `TestEvidenceUnreadableCounts`: untrusted pin, corrupt E2, `SHOW REPLICA STATUS` error, unparsable `gtid_executed` each give `EvidenceUnreadable`.
  - `TestEvidenceE4OnlyWhenReadOnly`: foreign GTIDs with `read_only` OFF → none; ON → `EvidenceForeignGTID`.
  - `TestForeignGTID`: fixtures from U-D7 (own uuid only false; other uuid true; upper/lower case; multi-line; empty false; garbage error).
  - `TestEvidencePrecedence`: E3 with E1 present → `EvidenceChannel`; E2 with `CandidateUUID` and E1 → `EvidenceClaimedLock`.
  - `TestEvidenceFromSnapshotMatchesRead`: for each fixture, `evidenceFromSnapshot` and `readEvidence` over a fake querier with the same values give the same `ReplicaEvidence`.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestFormerReplica|TestEvidence|TestForeignGTID' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** the interfaces in `A/former_replica.go`; call `WriteFormerReplica` in the two handlers after `allow` and before any change; remove E2 in `SetRole(master)` (after `writeRole`, with the promote record) and `PromoteToMaster`.
- [ ] **Step 3: Run** the Step 1 command → PASS; then `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestFormerReplica|TestEvidence|TestReleaseRole|TestResetReplica' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): former-replica record and evidence reader`.

### Task 3: Former-replica refusals (configure, setReadOnly, claimRole, Bootstrap)

Spec 5.2, 5.4, 5.7 (test), 7 (third table), 13 bullets 1, 4, last.
**Never weaker than today at its end:** the new refusals name `sudo dbpanel
agent set-role master`, which exists today and from Task 2 also clears E2,
so the exit works as typed (Task 4 only adds the P394 question).

**Files:**
- Create: `A/former_replica_rules.go`, `A/former_replica_rules_test.go`, `A/panel_commands_table_test.go`
- Modify: `A/configure.go` (`mysql.configure` handler `:41`, `mysql.setReadOnly` handler `:96`, `setReadOnlyWith` `:756`), `A/pins.go` (`claimRole` `:805`, `Bootstrap` `:763`), `A/status.go`, `internal/proto/mysql.go` (`MySQLStatus`)
- Test: `internal/panel/e2e_5b3d_test.go` (create)

**Interfaces:**
- Consumes: Task 2 `ReplicaEvidence`, `readEvidence`, `evidenceFilesLocked`, `evidenceFromSnapshot` (Bootstrap).
- Produces:
  ```go
  func evidenceRefusal(ev ReplicaEvidence) *commands.ParamError // P392 (+ cause P392a/b/c), P392d form, P392e, P393
  func evidenceCause(ev ReplicaEvidence) string                 // P392a…d cause text, P392e %v, "" for E3
  func evidenceKindName(k EvidenceKind) string                  // spec 5.5: SourcePin/Record/ForeignGTID → "replica", Channel → "channel", ClaimedLock → "claimed", Unreadable → "unreadable", None → ""
  // proto.MySQLStatus gains (spec 5.5, one rule; the panel's use is Task 5):
  OpenNeedsRoot     *string `json:"open_needs_root,omitempty"`      // nil: older agent; "" no evidence; else the full text the agent would print (P392 in any form incl. P392d's own form, P392e or P393) = evidenceRefusal(ev).Error(), cut to 300 bytes on a UTF-8 boundary
  OpenNeedsRootKind string  `json:"open_needs_root_kind,omitempty"` // evidenceKindName(ev.Kind); "" when OpenNeedsRoot is ""
  // setReadOnlyWith gains a hook run on the one connection that then runs OpenWrites:
  func setReadOnlyWith(ctx context.Context, h Host, on, checkSource bool, beforeLock func(context.Context, *sql.DB) error,
      beforeOpen func(context.Context, *sql.Conn) error) (warning string, err error)
  ```
- Texts (spec section 9, copy verbatim): P392 and causes P392a–P392d, P392d's own form, P392e, P393.

- [ ] **Step 1: Write failing tests**:
  - `TestConfigureMasterRefusedWithEvidence`: on `unassigned`, each kind → refusal text verbatim (P392 with each cause, P392d form naming the uuid twice, P392e with the error, P393), and `writeConfigBlock` never called; `configure{replica}` passes.
  - `TestSetReadOnlyOffRefusedWithEvidenceSameConn`: evidence read on the connection that would run `OpenWrites` (fake conn identity), refusal before any statement; no evidence → opens as today.
  - `TestClaimRoleRereadsFilesUnderMu`: E2 written after the handler's check and before `claimRole(master)` → `claimRole` refuses and no role pin is written.
  - `TestBootstrapNoMasterPinWithEvidence`: hint master, evidence from the snapshot (`Replica`, `ReadOnly`, `GTIDExecuted`, `ServerUUID`) or files → no pin, one log line naming the cause; no evidence → pinned as today.
  - `TestStatusOpenNeedsRoot`: nil never sent by this agent; "" (and kind "") without evidence; for each evidence kind the field equals the refusal text the agent would print (`evidenceRefusal(ev).Error()`, cut to 300 bytes, valid UTF-8) and the kind is `replica` for E1, E2 and E4, `channel` for E3, `claimed` for P392d, `unreadable` for P392e.
  - `TestPanelCommandTableKeepsEvidence` (`A/panel_commands_table_test.go`): enumerate every registered `mysql.*` command; a table in the test lists each one's spec 5.4 row; a command registered without a row fails the test; on a real `unassigned` former replica (E1 and E2), send each listed command that is valid there, then `configure{master}` and `setReadOnly{off}`: both still refused.
  - `TestNoPanelCommandStopsPinnedMaster` (spec 5.7): every registered command sent with plausible params to a pinned, configured master on real mysqld; mysqld still answers after each.
  - Update every existing test that prepares a master from a former replica without root to run `SetRole(master)` first; list them in the report.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestConfigureMasterRefused|TestSetReadOnlyOffRefused|TestClaimRoleRereads|TestBootstrapNoMaster|TestStatusOpenNeedsRoot' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** `A/former_replica_rules.go`; handler checks after `allow` and before `configure`; `setReadOnly{off}` on `unassigned` passes `beforeOpen` running `readEvidence` on that connection; `claimRole(master)` re-reads `evidenceFilesLocked` under `p.mu`; Bootstrap master branch calls `evidenceFromSnapshot` and skips the pin on evidence.
- [ ] **Step 3: Write `TestE2EHostileReleaseThenOpenRefused`** in `internal/panel/e2e_5b3d_test.go` (spec 13): raw agent commands to replica B (`stopReplica`, `resetReplica`, `releaseRole`, `configure{master}`, `setReadOnly{off}`): refused P392; only M writable. Variants: `monitor.configure` with a master hint; `dropDatabases` + `dumpFrom` from the pinned source; a hand-made replica without pin (E3 → P393, then E2 after reset → P392); E4 only (pins removed by root `set-role unassigned`).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPanelCommandTable|TestNoPanelCommandStops' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EHostileReleaseThenOpenRefused' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): refuse to make a former replica master without root`.

## Rule S: bounded statements and lifts (spec 6.10), before the rest

Rule S fixes defects in code that is **live today**, not dormant part B code.
U-D9f and U-D9g measured them on the shipped lift path. With one statement
queued behind a backup lock, the path takes about 40 s and returns with
`read_only` ON and `super_read_only` OFF. An application DDL then runs on the
locked master, or an abandoned marker lands after the failure was reported.
The put-back error never reaches the caller (S6). Rule S therefore comes
right after Task 3, as early as its dependencies allow: it needs nothing
from Tasks 4–9. Spec 18 names "Task 9" as its owner. Task 9's content is
unchanged; that owner is split into two inserted tasks, so every other task
keeps its number and version:

- **Task 3b** (0.2.128): `boundedExec` on every statement that can queue
  (S1–S3), outside a lift.
- **Task 3c** (0.2.129): `liftedWrite` (S4–S6), every lift routed through it,
  P425–P428, and the U-D9h gate.

Where spec 18 says "Task 9" for rule S (U9-1, U9-2, I1, I2 S1/S2, Mn2, Mn6,
U-D9f/U-D9g, S6, the measurement correction, UD9f/UD9g, I-1, the gate,
"Satu jalan", Mn-a, Mn-b, Mn-g, I-2, Mn-3, Mn-4, Mn-5, R219), read Task 3b
(for `boundedExec`) or Task 3c (for `liftedWrite`, the gate and the texts).
Where it says "Task 10" for P425, P425a, P427, P428, Mn-1, Mn-2 or Mn-6,
read Task 3c. Those texts must ship with the behaviour that produces them,
and that behaviour is live from Task 3c. Where it says Task 10 for
`BackupLockHolder` (U9-3), read Task 3b. Spec 18 names Task 1 as the owner
of U-D17. Task 1 is complete and frozen, so U-D17 is measured in Task 3b
and rerun as gate case (iv) in Task 3c.

Code locations below were read at `7972d08`; implementers re-check them.

### Task 3b: Rule S part 1: `boundedExec` on every statement that can queue (S1–S3), backup-lock reader, U-D17

Spec 6.10 ("Yang diukur", "Aturan S", "Satu jalan untuk pembangun" for
`boundedExec`, S1, S2, S3, and the S4 reader), 3 (backup-lock bullet), 12
(U-D10 as measured, U-D17), 13 (the `boundedExec` half of the rule S
bullet), 15 mistake 9, and 18 (U9-1, U9-2, I2's S1/S2 on `LockWrites`, Mn2,
Mn6, "Satu jalan"). Version **0.2.128**, placed after Task 3 and before
Task 4.

**Strictly safer than today at its end.** Today, `LockWrites` in
`lockForPromote` and `ensureLocked` runs with the pool's default
`lock_wait_timeout` (one year) while holding `promoteMu` and the flock. A
statement its client gives up stays queued on the server and can land after
the failure was reported (UD9c, UD10b). After this task, every such
statement outside a lift has a bound on the server. None is abandoned: it is
`KILL QUERY`'d and confirmed stopped before the path reports or releases a
flock. The path reports what really happened. This task adds no operator
text and changes no text. Statements inside a lift (the lift itself, the
lifted marker GRANT/REVOKE, the put-back) are Task 3c's. This task leaves
them as they are, so `UD9b`, `UD9f` and `UD9g` stay green here unchanged.

**Files:**
- Create: `A/bounded.go`, `A/bounded_test.go`
- Modify every site below, so that each statement it sends that can queue
  goes through `boundedExec`:

| Statement | Site | `wait` |
|---|---|---|
| `LockWrites` | `ensureLocked` (`A/promote_lock.go:1121`) | 2 s |
| `LockWrites` | `takeLock` (`lockForPromote`, `:363`); `mysql.setReadOnly{on}` and `mysql.configure{role:replica}` (`A/configure.go`); CLI `lock-master` (`internal/agent/cli.go:1182`) | 10 s |
| `LockWrites` | `holdCandidate` (`A/hold_command.go:196`) | 20 s (5b-3c) |
| `OpenWrites` | `A/promote_unlock_sign.go:72`, `:263`; `setReadOnlyWith` (`A/configure.go:793/795`, on Task 3's `beforeOpen` connection); `A/cli_unlock_sign.go:40`; `internal/agent/cli.go:1451/1453`; the candidate's opening statement (`A/promote_open.go` `sendWriteOpening`, `openSuperOnlyStmt`) | 10 s |
| marker GRANT/REVOKE **without a lift** (M writable) | `markPromoteOpt`'s no-lift branch (`A/promote_marker.go:316`) | 10 s |

- Move `holderAccount` here from Task 7 (one owner, F7). Move
  `BackupLockHolder` here from Task 10.

**Interfaces:**
- Produces:
  ```go
  // A/bounded.go
  const (
      waitMarker        = 10 * time.Second // GRANT/REVOKE of a marker without a lift
      waitMarkerLifted  = 2 * time.Second  // under any lift (used by Task 3c)
      waitLift          = 10 * time.Second // SET GLOBAL super_read_only = OFF (Task 3c); 2 s in quarantine and at rebuild end
      waitPutBack       = 5 * time.Second  // one put-back round (Task 3c)
      waitRelock        = 2 * time.Second  // ensureLocked
      waitLockWrites    = 10 * time.Second
      waitHoldCandidate = 20 * time.Second
      waitOpenWrites    = 10 * time.Second
      clientMargin      = 5 * time.Second  // client context = wait + clientMargin
  )
  var killConfirmEvery, killConfirmFor = time.Second, 15 * time.Second // S2; seams for tests
  // adminSession: opened BEFORE the statement and kept open until the path ends (S2 step 1, Mn6).
  // Agent: one session owned by the guard, reopened when lost. CLI: a second session opened with its work session.
  type adminSession struct{ /* own conn; never the statement's */ }
  func (d *Driver) killSession(ctx context.Context) (*adminSession, error)
  func openCLIAdminSession(ctx context.Context, db *sql.DB) (*adminSession, error)
  // boundedExec: S1 SET SESSION lock_wait_timeout = wait on conn; CONNECTION_ID() read first; statement with
  // a context of wait+clientMargin; if the client gives up: KILL QUERY <id> on admin, confirmed through
  // information_schema.PROCESSLIST (gone or Sleep), every killConfirmEvery for at most killConfirmFor, then KILL <id>
  // and confirm gone (S2); still unconfirmed: the failure plus one log line (S3). Then settle re-reads the real
  // state (flags, marker); settle's done=true counts the statement as having succeeded (S2, Mn2). It returns only after
  // all of this, so a caller releases a flock, promoteMu or the lift lock only once the statement is confirmed stopped.
  func boundedExec(ctx context.Context, conn *sql.Conn, admin *adminSession, q string, wait time.Duration,
      settle func(ctx context.Context) (done bool, err error)) error
  // moved here (one owner): Task 7, Task 3c, 10, 11 and 14 consume them
  func holderAccount(ctx context.Context, q rowQuerier, id uint64) (string, error) // "user@host" from information_schema.PROCESSLIST
  func BackupLockHolder(ctx context.Context, q rowQuerier) (id uint64, account string, ok bool, err error)
  // performance_schema.metadata_locks OBJECT_TYPE='BACKUP LOCK', LOCK_STATUS='GRANTED' joined to threads.PROCESSLIST_ID;
  // not readable → err, and callers continue with S1/S2 only (S4: the exit may not depend on it)
  ```
  `LockWrites` and `OpenWrites` keep their names and take the conn, the
  admin session and the wait. No caller sends these statements itself.

- [ ] **Step 1: U-D17 measurement first** (spec 12, not relied on).
  - Add subtests `UD17a_LiftBehindQueuedGrant`, `UD17b_ReplStatementsWithBackupLock` and `UD17c_PrivilegedDDLAndGrantWithFlagsOn` to `TestClaimMeasurements` in `A/claim_measure_test.go`, as spec 12 U-D17 (a), (b), (c) list them. In (b), every statement `dbpanel_repl` can send. In (c), what happens when the backup lock is released while the flags stay ON (1290 or runs).
  - Record only: log the errno and the PROCESSLIST state of each statement. Assert nothing beyond "a statement was sent and an outcome recorded".
  - Run each one in its own process: `flock <lock> go test ./internal/agent/drivers/mysql/ -run '^TestClaimMeasurements$/^UD17a_LiftBehindQueuedGrant$' -count=1 -timeout 9m -v`, then the same for `UD17b` and `UD17c`.
  - Put the results in the report. They change only R-D11's wording; no rule here depends on them.
- [ ] **Step 2: Write failing tests** (`A/bounded_test.go`, fake conns with a statement log):
  - `TestBoundedExecSetsLockWaitTimeoutFirst`: `SET SESSION lock_wait_timeout = <wait>` comes before the statement, for each wait in the table.
  - `TestBoundedExecClientContextLongerThanWait`: the client context is wait + 5 s.
  - `TestBoundedExecKillQueryThenConfirm`: client gives up; `KILL QUERY <id>` on the admin session, never on the statement's own conn; return only after PROCESSLIST shows the thread gone or `Sleep`.
  - `TestBoundedExecKillAfter15s`.
  - `TestBoundedExecUnconfirmedLogsS3`: admin session lost; the failure plus one log line.
  - `TestBoundedExecSettleCountsLanded`: the statement completed just before the KILL, so `settle` reports done and the result is success.
  - `TestBoundedExecAdminOpenedBefore`: the admin session exists before the statement is sent.
  - `TestBoundedSitesUseBoundedExec`: for each site in the Files table, its statement log shows the right `lock_wait_timeout` before the statement.
  - `TestFlockAndPromoteMuHeldUntilConfirmed`: `ensureLocked` and `lockForPromote` release neither `promoteMu` nor the flock while a killed `LockWrites` is unconfirmed.
  - `TestBackupLockHolderReadsPerformanceSchema` (moved from Task 10): fake rows → id and `user@host`; no rows → ok false; error → err.
  - **Existing tests this task makes false (F2):** existing statement-log tests in `A/` and `internal/agent/` that expect `LockWrites` or `OpenWrites` without the `SET SESSION lock_wait_timeout` line are updated here; list each in the report.
  - Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/ -run 'TestBoundedExec|TestBoundedSites|TestFlockAndPromoteMuHeld|TestBackupLockHolder' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 3: Implement** `A/bounded.go` and route every site in the table.
- [ ] **Step 4: Real mysqld tests**, each in its own process under the flock:
  - `TestBoundedExecAbandonedNeverLands`: `dbpanel_repl` holds `LOCK INSTANCE FOR BACKUP`; a GRANT through `boundedExec` with a client context shortened by a seam. Expect: `KILL QUERY` confirmed before return; after `UNLOCK INSTANCE` and 3 s, no marker landed.
  - `TestEnsureLockedBoundedWait` (moved from Task 9 and restated from U-D10 as measured): backup lock plus a queued statement ahead of the re-lock. Expect: `ensureLocked` returns 1205 within about 2 s plus the confirmation; `promoteMu` is not held past that; the next round locks once the queue is gone.
  - `TestLockForPromoteLockWritesBounded` (gate case (iii) on today's `lockForPromote`): `LockWrites` behind a queued statement. Expect: returns within 10 s plus the confirmation; the statement is confirmed stopped; nothing lands later; M stays writable with today's refusal text.
  - Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run '^TestBoundedExecAbandonedNeverLands$' -race -count=1 -timeout 9m`, then the same for the other two. Then run the Step 2 command → PASS. Then `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromoteReal|TestEnsureLocked|TestGuardTick|TestUnlockPromote' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `fix(agent): bound every statement that can queue on a MySQL lock and never abandon one`.

### Task 3c: Rule S part 2: `liftedWrite` (S4–S6), every lift through it, P425–P428, the U-D9h gate

Spec 6.10 (`liftedWrite` steps 1–8; S4, S5 with the exact exclusion list, the
escalation, "Agent menyala ulang", "Perintah agent yang tertahan", "Akhir
bangun ulang", "Karantina … tanpa pengangkatan"; S6; claims 1–8), 9 (P425,
P425a, P426, P427, P428), 11 (R-D11), 12 (U-D9 as measured, U-D9h with
(i)–(vii), U-D17 rerun as (iv)), 13 (the `liftedWrite` half of the rule S
bullet, the UD9f/UD9g flip, `TestE2EQuarantineLiftBounded`), 15 mistake 9,
and 18 (S6, U-D9f/U-D9g, UD9f/UD9g, I1, I-1, I-2, Mn-a, Mn-b, Mn-1 to Mn-6,
the gate, R219). Version **0.2.129**, placed after Task 3b and before Task 4.

**Controller rulings, carried verbatim:**
- **R219:** the tasks that rely on U-D9 (10, 11, 13, 14, 15) start only after the owning task has built rule S AND the U-D9h gate (all its listed cases, on real mysqld, each in its own process under the flock) passes: path within the bound, flags ON/ON, the put-back error reaches the caller, nothing lands later.
- **R220:** the characterisation subtests `UD9f_RealPathWithQueuedAppDDL` and `UD9g_RealPathWithAbandonedGrant` in internal/agent/drivers/mysql/claim_measure_test.go currently pin today's WRONG behaviour on purpose; the task that builds rule S names them and flips their assertions to the fixed behaviour (they become U-D9h).
- **R221:** the exact kill set is settled by that task against the gate; if a gate case cannot pass with the spec's rule, the implementer stops and reports BLOCKED with the evidence — no loosening.
- The shadowed `err` at promote_marker.go:354/360 (`markPromoteOpt`) and :479/485 (`clearOrphanMarkerRows`) is fixed there with `TestMarkPromotePutBackErrorReturned` and its siblings (red first).

"That task" and "the owning task" are this task.

**Strictly safer than today at its end.** Today, a lift with a statement
queued behind a backup lock lasts about 40 s and leaves ON/OFF. A DDL runs
on the locked master, or an abandoned marker lands (U-D9f, U-D9g). A failed
put-back is hidden: the caller gets nil with `super_read_only` OFF, and on
root's CLI paths the failure is not even logged. After this task:
- no lift for a marker while a backup lock is visible (S4);
- the lift and the lifted GRANT are bounded at 2 s;
- the put-back is sent first, then the waiters ahead of it are killed (S5);
- ON/OFF is never invisible: P425 or P425a in the log, the status and the
  server page, P426 on the CLI;
- in quarantine and at rebuild end only, the backup holder is killed (P427);
- every error reaches its caller (S6).

What changes for operators:
- A root statement that holds the global IX lock during a put-back round now
  gets errno 1317 (spec S5 step 2).
- A marker in quarantine or at rebuild end waits for the backup lock instead
  of lifting. At rebuild end, after 10 minutes the job fails with P428.

Every exit the new texts name exists today: `KILL <id>` and `SET GLOBAL
super_read_only = ON` as MySQL root, stopping the named application, waiting
for the backup, and **Ulangi dari tahap ini** of the rebuild job (P428).
Step 1 confirms that this last exit is offered on a failed rebuild job
today. If it is not, the implementer stops and reports BLOCKED.

**Files:**
- Create: `A/lifted.go`, `A/lifted_test.go`, `A/putback_texts.go`
- Route every lift of `super_read_only` through `liftedWrite` (kind in brackets):

| Lift site | Kind |
|---|---|
| `markPromoteOpt` (`A/promote_marker.go:316`, the `if sro {` branch at `:354`), with all its callers: `markNobodyUnderFlock` (`A/promote_lock.go:1570`), `writeLockMarker` (`:1679`), the nobody after an opening (`:1699`), `markNobodyIfUnlockedFlock` (`:1737`), `guardQuarantineMarker` (`A/quarantine.go:479`), `settleRebuilt`/`settleMarkerStep` (`:732`, `:881`), and the CLI's `LockMasterMarker`, `UnlockMasterMarker`, `LockMasterWriteLock`, `ensureNobodyCLI`/`markNobodyCLI` (`A/cli_marker.go`) | marker |
| `clearOrphanMarkerRows` (`A/promote_marker.go:444`, `:479`) | marker |
| `dumpFrom` (`A/dump.go:592`) | load |
| `cloneFrom` (`A/snapshot.go:42`) | clone |
| the database drop (`A/databases.go:42`) | dropped database |
| `createAccount` with a gate (`A/users.go:101`, `A/promote.go:2124`) | local account |
| `configure` with `configureMayLift` (`A/configure.go:65`) | configure |
| CLI `runLifted` (`internal/agent/cli_rootsql.go:385`, its own `SET GLOBAL super_read_only = OFF` at `:435`), used by `cli_admin.go:374`, `:523` and `cli_dropdb.go:397` | the root command's own kind |

  The put-back rounds of the guards also follow the S5 order: `ensureLocked`
  for the promote lock, and the quarantine guard's re-lock (`persistReadOnly`
  `A/quarantine.go:236`, `relock` `:607`, `flagsOnNow` `:906`) (spec S5:
  "Penjaga … juga memasang ulang di setiap putarannya").
  Also routed here (found by the Task 3b review):
  - `releaseForPromote` (`A/startlock_guard.go:544`): its `persistReadOnly`
    is a put-back of the start lock. It follows the S5 order (5 s) with
    S2's confirmation.
  - The clone end (`A/clone.go:187`): `markNobodyAtRebuildEnd` and
    `persistReadOnly` under the rebuild's lift. This is `liftedWrite` kind
    marker at `placeRebuildEnd` (S4 wait, P428, escalation P427), and the
    put-back is the S5 order.
  - `clearOrphanMarkerRows` is already the second row above; S6 is fixed
    there.

  `selfQuarantine` (`A/promote_lock.go:1511`) and `requarantine`
  (`A/quarantine.go:222`) are being bounded in Task 3b's fix round. This
  task only routes their put-back rounds through the S5 order and does not
  bound them a second time.

  The Task 10 and Task 11 lifts are added there, through this helper.
- Modify: `A/lift.go` (`liftGate.begin` `:279`, `liftHold.end` `:423`, `restore` `:464`: the put-back moves into `liftedWrite`; the lift lock file gains the pending put-back record), `A/driver.go` (start: `resumePutBackAtStart` before anything can lift), `A/status.go`, `internal/proto/mysql.go`, `W/server_detail.html` and `internal/panel/web/handlers_mysql.go` (one line showing `PutBackPending` and `LiftEscalated` with the agent label), `A/claim_measure_test.go` (R220 and the gate subtests)
- Test: `A/lifted_test.go`, `internal/agent/cli_lifted_test.go` (create), `internal/panel/web/web_server_test.go` (or the existing server page test file), `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 3b `boundedExec`, the `wait*` constants, `adminSession`, `holderAccount`, `BackupLockHolder`.
- Produces:
  ```go
  type liftKind string
  const (liftMarker liftKind = "marker"; liftLoad = "load"; liftClone = "clone"; liftDropDB = "dropdb"; liftAccount = "account"; liftConfigure = "configure"; liftRootCLI = "root")
  type liftPlace int
  const (placeOrdinary liftPlace = iota; placeQuarantine; placeRebuildEnd) // the latter two: candidate already master: 2 s lift, P425a, escalation P427
  type liftEnv struct{ /* gate, admin *adminSession, place, own conns (lease, unlock sign, claim, guard, admin, statement, put-back), logf, report func(status string) */ }
  func (d *Driver) liftEnv(place liftPlace) liftEnv
  func cliLiftEnv(s *rootSession /* or the CLI marker db */) liftEnv
  // spec 6.10 steps 1–8, in this order:
  // 1 admin session, lift lock;
  // 2 both flags read; not ON/ON → no put-back and steps 6–7 skipped;
  // 3 for kind marker: BackupLockHolder seen → no lift, error naming the holder (S4);
  // 4 lift via boundedExec (waitLift, 2 s at placeQuarantine/placeRebuildEnd);
  // 5 stmts via boundedExec (marker: waitMarkerLifted);
  // 6 put-back first (own conn, lock_wait_timeout 5, not awaited), then every 100 ms KILL QUERY of killSet;
  // 7 flags verified; not 1 1 → P425 (P425a at quarantine), escalation P427 when allowed, lift lock kept, repeat 6–7;
  // 8 errors joined into the result (S6)
  func liftedWrite(ctx context.Context, env liftEnv, kind liftKind, stmts func(ctx context.Context, c *sql.Conn) error) error
  type blocker struct{ ID uint64; Account, Verb, State string } // Verb = first word only; State: "berjalan" | "menunggu kunci backup" | "sedang dibatalkan" | "memegang kunci backup"
  func putBackBlockers(ctx context.Context, admin *adminSession) ([]blocker, error)
  // killSet: every writer session holding GLOBAL IX or COMMIT, GRANTED or PENDING, minus EXACTLY:
  // own agent/CLI conns, TYPE='BACKGROUND', replication channel threads, the backup-lock holder session (and its next
  // statements). Settled against the gate (R221): no other exclusion, no loosening.
  func killSet(ctx context.Context, env liftEnv) ([]uint64, error)
  func textPutBackPending(bs []blocker, action string) string           // P425
  func textPutBackPendingQuarantine(bs []blocker, action string) string // P425a
  func putBackAction(bs []blocker, adminLost bool) string               // P425's second %s (Mn-6): killed / waited for / admin lost
  func textPutBackCLI(bs []blocker, lockFileStands bool) string         // P426: SQL sentence always; agent sentence only while a promote lock file stands
  func textBackupHolderKilled(id, account string, place liftPlace) string // P427 (Mn-1: quarantine or rebuild-end form of the third %s)
  func textRebuildBackupLock(id, account string) string                 // P428
  // pending put-back record in the lift lock file (Mn-3): written before the first put-back, removed at 1 1
  func (g *liftGate) setPutBackPending(kind liftKind, at time.Time) error
  func (g *liftGate) clearPutBackPending() error
  func (d *Driver) resumePutBackAtStart(ctx context.Context) error // steps 6–7 and "belum 1 1" before any lift
  const rebuildNobodyEvery, rebuildNobodyFor = 30 * time.Second, 10 * time.Minute // Mn-2
  const cliPutBackFor = 60 * time.Second                                         // P426
  // proto.MySQLStatus gains:
  PutBackPending string `json:"put_back_pending,omitempty"` // P425 or P425a while super_read_only is not back
  LiftEscalated  string `json:"lift_escalated,omitempty"`   // the last P427
  ```
  - **S6:** at both sites the inner `h, err :=` goes away. No new variable is
    made in the `if sro {` branch; the work runs through `liftedWrite`, whose
    result is the named `err`.
  - **Mn-4:** a panel command (load, clone, marker, database, account) is
    answered as failed with P425 or P425a after the first failed round. The
    rounds go on in the background while the lift lock is held.
  - **Mn-2:** at rebuild end, `nobody` waits on S4 and is retried every
    30 s for at most 10 minutes. The job is not reported done meanwhile. Past
    that it fails with P428.
  - **Quarantine:** `nobody` waits on S4 (the guard retries; logged only).
  - **CLI:** each put-back round has a 5 s bound, with at most 60 s overall.
    Escalation happens only when the server is quarantined. Then P426, exit 1,
    and the error is logged on root's CLI paths too.
- Texts (spec section 9, verbatim): P425, P425a, P426, P427, P428.

- [ ] **Step 1: Confirm the exits.** A failed rebuild job offers **Ulangi dari tahap ini** today (find the panel test that shows it, or write `TestRebuildJobFailedOffersRetry` in `internal/panel/web/`). Not offered → STOP, report BLOCKED.
- [ ] **Step 2: Write failing tests**, red first against today's code:
  - `TestMarkPromotePutBackErrorReturned` and `TestClearOrphanMarkerRowsPutBackErrorReturned` (S6): a fake conn whose put-back fails after the marker was written; the result is not nil and contains that error. Run these two alone first and record the FAIL in the report.
  - `TestLiftedWriteEveryBranch` (one test for the helper, every branch, fake conn):
    - not ON/ON → no put-back, nothing killed;
    - marker with `BACKUP LOCK` granted → no `SET GLOBAL super_read_only = OFF` sent, holder in the error;
    - `performance_schema` unreadable → continue with S1/S2;
    - lift 10 s or 2 s by place; lifted GRANT 2 s;
    - put-back sent before the first `KILL QUERY`; kill loop every 100 ms;
    - each exclusion in the list spared, everything else killed;
    - 5 s without `1 1` → P425 or P425a at once, with each blocker's id, `user@host`, verb and state;
    - escalation only at `placeQuarantine`/`placeRebuildEnd`, and only while a remaining blocker waits on `BACKUP LOCK`; repeated each round, also when the holder retakes the lock;
    - lift lock held while not `1 1`;
    - errors joined (S6).
  - `TestNoKillWithoutPutBack`: a lift that is not put back kills nothing.
  - `TestEveryLiftSiteUsesLiftedWrite`: for each row of the Files table, and for `releaseForPromote` and the clone end, the statement log shows the step 1–8 order (or, for a put-back only, the S5 order).
  - `TestQueueableStatementsOnlyThroughHelpers`: a source scan of the non-test `.go` files under `internal/agent/`. Only `A/bounded.go` and `A/lifted.go` contain `SET GLOBAL super_read_only`, `LockWrites`/`OpenWrites` statements or marker `GRANT`/`REVOKE`. The listed statement-constant files are allowed as definitions only.
  - `TestPutBackPendingResumedAtStart` (Mn-3): the record is on the lift lock file; a driver start runs steps 6–7 before any lift; P425 is in the status if needed.
  - `TestAgentCommandFailsWithP425AfterFirstRound` (Mn-4).
  - `TestRebuildEndWaitsBackupLockThenP428` (Mn-2; 10 min shortened by a seam).
  - `TestQuarantineNobodyWaitsOnBackupLock`.
  - `TestEscalationP427Forms` (Mn-1).
  - `TestP425ActionSentenceByBlocker` (Mn-6).
  - `TestStatusPutBackPending`.
  - `TestCLILiftPutBackFailsP426` (`internal/agent/cli_lifted_test.go`): `runLifted` and the CLI marker helpers; the SQL sentence is always present; the agent sentence only while a promote lock file stands; exit 1; the error is logged.
  - `TestServerPageShowsPutBackPending` (P425/P425a/P427 with the agent label).
  - **Existing tests this task makes false (F2):** tests in `A/lift_test.go` and `internal/agent/cli_rootsql_test.go` that pin today's put-back (after the work, bounded only by the 30 s `restoreTimeout`, error only logged). Examples: `TestLiftRestoreOnKeptConnection`, `TestLiftReleasesLockWhenRestoreFails`, `TestRunLiftedPanicRestoresBothFlags`. Update them to the step 1–8 order with the same exits, and list each one in the report.
  - In `A/claim_measure_test.go`:
    - `UD9b` (`MarkPromote("dbp-nobody")` with the backup lock: today 10.006 s, 1205) now returns at once without a lift and names the holder (S4), flags `1 1`.
    - **R220:** `UD9f_RealPathWithQueuedAppDDL` and `UD9g_RealPathWithAbandonedGrant` are flipped to the fixed behaviour: within the bound, flags ON/ON, the put-back error (if any) in the caller's error, the DDL never run (its client gets 1317), no marker landed after `UNLOCK INSTANCE` + 3 s.
    - The reviewer's minor points on them are taken here: R2 (UD9g logs the errno of its GRANT and of `SET sql_log_bin` and asserts "queued" from PROCESSLIST) and R3 (UD9f waits until PROCESSLIST shows the GRANT waiting, then sends the DDL).
    - `UD9c` and `UD10b` measure hand-rolled statements, not the product, and stay as they are.
  - Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/ ./internal/panel/web/ -run 'TestMarkPromotePutBackErrorReturned|TestClearOrphanMarkerRowsPutBackErrorReturned|TestLiftedWrite|TestNoKillWithoutPutBack|TestEveryLiftSite|TestQueueableStatementsOnly|TestPutBackPendingResumed|TestAgentCommandFailsWithP425|TestRebuildEndWaits|TestQuarantineNobodyWaits|TestEscalationP427|TestP425Action|TestStatusPutBackPending|TestCLILiftPutBackFails|TestServerPageShowsPutBack' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 3: Implement** `A/lifted.go`, `A/putback_texts.go`; route every row of the Files table; fix S6 at both sites; the status fields and the server page line.
- [ ] **Step 4: The U-D9h gate** (spec 12; R219). This is the start condition of Tasks 10, 11, 13, 14 and 15.
  - Every case is its own subtest of `TestClaimMeasurements`, and runs in its own process under the flock:
    `flock <lock> go test ./internal/agent/drivers/mysql/ -run '^TestClaimMeasurements$/^<case>$' -count=1 -timeout 9m -v`
  - The cases, with the backup lock held where the spec says so:
    - `UD9f_RealPathWithQueuedAppDDL`, `UD9g_RealPathWithAbandonedGrant` (flipped, R220);
    - `UD9h_Quarantine` (the same two on the quarantine path: bound 4 s);
    - `UD9h_i_ReplacedWaiters`: a loop sends DDL every 10 ms from an account without SUPER, and from `dbpanel_repl` if it can. Expect: within the bound with `1 1`, or P425/P425a within 5 s; in quarantine, `1 1` through P427;
    - `UD9h_i_HolderRetakes`: the variant where the holder retakes the lock right after it is killed; the escalation repeats until `1 1`;
    - `UD9h_ii_ApplierNotKilled`: rebuild-end lift; replication keeps running;
    - `UD9h_iii_LockForPromoteLockWrites`: Task 3b's `TestLockForPromoteLockWritesBounded`, rerun here;
    - (iv) `UD17a`, `UD17b`, `UD17c` (Task 3b), rerun and recorded;
    - `UD9h_v_PutBackFirstQueuesIX`: an IX request that arrives after the waiting put-back queues behind it;
    - `UD9h_vi_LongWriterRolledBack`: a root `UPDATE` started in the lift window without a backup lock is killed; `1 1` right after its rollback; P425/P425a names the id, `user@host`, `UPDATE` and "sedang dibatalkan" meanwhile; the backup holder (in the variant) is not killed;
    - `UD9h_vii_RestartMidRound`: an agent restart in the middle of a put-back round on the replica path (load, and rebuild end); after the start, the pending record is read, P425 shows, and `1 1` is reached without a new lift.
  - Each case asserts what spec 12 U-D9h demands:
    - back within 12 s (4 s on the quarantine path) with both flags ON;
    - the put-back error, if any, reaches the caller;
    - the application DDL never runs (1317 for its client);
    - after `UNLOCK INSTANCE` and 3 s, no new marker and no new database;
    - the backup holder is not killed, except in the quarantine escalation.
  - **R221:** the kill set is settled here. If a case cannot pass with the spec's rule and the exact exclusion list, STOP: report BLOCKED with the case, its log and the PROCESSLIST/`metadata_locks` rows. Do not loosen or widen the list. Do not mark a case skipped.
  - Put every case's verdict and key log line in the report; the controller judges R219 from it before dispatching Task 10.
- [ ] **Step 5: E2E** `TestE2EQuarantineLiftBounded` in `internal/panel/e2e_5b3d_test.go` (spec 13; today's quarantine path, no part B needed):
  - setup: M quarantined, the candidate already master; a hook takes the backup lock between S4 and the GRANT, and a root session queues a DDL;
  - expect: `super_read_only` on M OFF for at most about 2 s plus one kill round; an application session with SUPER that keeps writing gets an error after that;
  - variant with the admin session killed through a hook: the status carries P425a.
  - Run `flock <lock> go test ./internal/panel/ -run 'TestE2EQuarantineLiftBounded' -count=1 -timeout 9m` → PASS.
- [ ] **Step 6: Run** the Step 2 command → PASS. Then:
  - `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLift|TestDump|TestClone|TestMarkPromoteReal|TestGuardQuarantined|TestSettleRebuilt|TestEnsureLocked' -race -count=1 -timeout 9m` → PASS (split by name if it exceeds 9 minutes);
  - `go test ./internal/agent/ -run 'TestRunLifted|TestDropDatabase|TestGrant|TestReset|TestLockMaster|TestUnlockMaster' -count=1 -timeout 9m` → PASS;
  - `flock <lock> go test ./internal/panel/ -run 'TestE2EPromotePlanned$|TestE2EQuarantine|TestE2ERebuild' -count=1 -timeout 9m` → PASS.
- [ ] **Step 7:** `graphify update .`; commit `fix(agent): one bounded lift path that puts super_read_only back first and reports its failure`.

---

## Load rule (spec 5.2a, R223), before the rest

**Ruling R223, carried verbatim:** "O1 is closed now, not deferred; the rule adds no step to honest flows".

O1 (the Task 3 review, re-checks 9 and 10) is an order that today's code
lets a hostile panel finish. Before any evidence exists, the panel sends
`setReadOnly{off}` to a fresh `unassigned` server F. It then loads F from M,
or points F's replication at M, and resets the replica. F ends up writable
and holding M's data. The evidence (E1, E2) appears only afterwards, and
nothing needs to open F any more. Part A (Tasks 2–5) does not close this
order. Spec 5.2a does: the agent locks a non-master itself before it is
loaded. It needs Task 3's opening re-read and Task 3b's `boundedExec`, so
it comes right after Task 3c.

### Task 3d: The agent locks a non-master itself before loading it (P430, P431)

Spec 5.1 (E4 as revised), 5.2 (last paragraph), 5.2a (all of it: the rule,
"Tanpa pengecualian", "Urutan dan kunci", "Pengangkatan lain", "Perintah
lain yang menyentuh kanal", the honest-flow table, and the four states
still refused), 9 (P430 with every form, P431 with both forms), 13 (the
5.2a unit bullet; `TestE2EOpenThenLoadLocksFirst`,
`TestE2EAppsOnlyReplicaRoutineWork`, `TestE2ECreateReplicaUnaffected`), and
18 (Task 3 review O1; re-check 9 I-1 and m-1 to m-5; re-check 10 I-A and
n-1 to n-4). Version **0.2.130**, placed after Task 3c and before Task 4.

**Not in this task.** P429 and the R222 cut rule (only the cause part is
cut, at 600 bytes, now 650 by R226 (Task 3e), so that every `OpenNeedsRoot` form keeps its full
root-command sentence) are being applied to Task 3's code in its fix
round. Spec 18 lists them under Task 3d; this task does not build or change
them. It only relies on them: `configure{master}`'s refusal path after
`claimRole` is Task 3's, with P429, and this task only wraps it in
`muatBukaMu`.

**Strictly safer than today at its end.**
- O1 is closed in every order the re-checks list.
- The only new refusals are P430's four states. In each, the agent cannot
  make the server read-only by itself, and the honest flows do not meet
  any of them (spec 5.2a table).
- The only new change on an honest server tightens it. A replica in the
  "apps-only" state (`read_only` ON, `super_read_only` OFF), or a
  quarantined server whose stored values are OFF, is locked fully, and P431
  in the job log says so. That is the correct state for those roles.
- No panel flow gains a step (R223). The panel code is untouched, apart
  from Task 5 writing P431 to the job log.
- Every exit P430 names exists today: **Ulangi**, the root SQL `SET
  PERSIST`, removing `persisted_globals_load=OFF`, **Buat replika** on
  `unassigned`, fixing the named file, waiting for the other job. On
  `unassigned`, reopening from the panel also works, because E1 is not yet
  claimed.

**Files:**
- Create: `A/load_rule.go`, `A/load_rule_test.go`, `internal/panel/e2e_5b3d_load_test.go` (or add to `internal/panel/e2e_5b3d_test.go`)
- Modify (locations read at `2c9c3cd`; re-check them):
  - the five handlers: `mysql.configureReplication` (`A/replication.go:67`), `mysql.startReplica` (`:138`), `mysql.startUntil` (`:288`), and `mysql.dumpFrom`/`mysql.cloneFrom` (`A/snapshot.go` `registerSnapshotJob`, around `:40`; the E1 claim is at `:143`);
  - the two openers: `mysql.setReadOnly{off}` and `mysql.configure{master}` (`A/configure.go:103`, `:41`, around Task 3's re-read and `claimRole`);
  - `A/driver.go` (the `muatBukaMu` field);
  - the answer types of the three synchronous commands and the snapshot job result, which gain `Warning string \`json:"warning,omitempty"\`` (P431) where they have none, as `setReadOnly`'s answer carries P295.
- Consumes, unchanged: `A/restart_readonly.go` (`readPersistedFlags` `:116`, `optionFileFlags` `:261`, `restartReadOnly` `:60`), `A/flags.go` (`NoWrites` `:21`), `A/hold_release.go` (`releaseHold` `:183`), and `liftGate.tryGuard` (`A/lift.go:375`).

**Interfaces:**
- Consumes:
  - Task 3b `boundedExec`, `waitLockWrites` (10 s), the bounded `LockWrites`;
  - Task 3's re-read of role and evidence in the two openers;
  - Task 3c's lift gate, unchanged, for "another lift open".
- Produces:
  ```go
  // Driver gains: muatBukaMu sync.Mutex  (spec name "muatBukaMu", proposed)
  // Lock order (spec 5.2a m-2): promoteMu (if held) → muatBukaMu → lift lock → Pins.mu.
  // muatBukaMu is never taken while holding the lift lock or Pins.mu. The five handlers never hold promoteMu.
  type loadLockResult struct {
      Changed     bool   // step 1 sent LockWrites
      FlagsBefore [2]bool
      StoredOnly  bool   // flags were ON/ON; only the stored values were changed (P431 second form)
      Warning     string // P431, "" when nothing changed
  }
  // lockBeforeLoad: spec 5.2a steps 1–3 on a non-master role (unassigned, replica incl. held, quarantined):
  // 1 "now" = NoWrites(@@GLOBAL.read_only, @@GLOBAL.super_read_only) (ON/OFF counts as not locked);
  //   "after restart" = restartReadOnly(persisted when persisted_globals_load ON, else optionFileFlags);
  //   either one not ON → another lift open (liftGate.tryGuard busy, also a root CLI holding it) → P430 "pekerjaan atau perintah lain";
  //   otherwise LockWrites (SET PERSIST both ON) through boundedExec, 10 s;
  // 2 both flags and the stored values re-read;
  // 3 refused with P430 only if 1 failed or 2 does not show ON/ON now and after a restart;
  //   before that no other statement, file or claim is changed.
  func (d *Driver) lockBeforeLoad(ctx context.Context, h Host, cmd string) (loadLockResult, error)
  func textLoadRefused(cmd, cause, state, roleSentence, exit string) string // P430; state is the re-read state, never "tidak ada yang diubah" (I-A)
  func textLoadLocked(cmd string, roBefore, sroBefore, storedToo bool) string // P431 first form
  func textLoadStoredLocked(cmd string) string                           // P431 second form
  ```
- **Lock scope.** `muatBukaMu` is taken in each of the five handlers, never
  in the shared `ConfigureReplication` that `repoint` calls under
  `promoteMu` (m-2). It is held from step 1 until the E1 claim completes.
  - For `startReplica` and `startUntil`, which claim nothing, it is held
    until their statement has been sent.
  - For `configureReplication`, **E1 is claimed before its first
    statement**. Today the claim comes after `ConfigureReplication`
    (`A/replication.go:91`); a pin that already names this source stays a
    no-op.
  - For `dumpFrom` and `cloneFrom`, the claim stays where it is today, after
    the copy (`A/snapshot.go:143`). The lock is therefore handed to the job
    goroutine and released when the claim completes or the job ends. It is
    never held across the handler's return without that hand-over. While
    a load runs, an opener waits for it on its own command context. If that
    context ends first, the opener returns the context error and changes
    nothing; the panel retries as it does today. Honest flows never open a
    server while a load is running: the panel runs one job per server.

  The two openers hold `muatBukaMu` from their re-read of role and evidence
  until `OpenWrites` or `claimRole` is done. With the lock in place, either
  order is safe:
  - open first: the load re-locks the server and goes on with it read-only;
  - load first: E1 is claimed (or the role is replica) and the server is
    locked, so the open is refused (P392, or `replicaLike`).
- **No exception for a held server (spec revision 15, n-1).**
  `mysql.startReplica` on a held server under a readable promote record
  goes to `releaseHold`. `releaseHold` already refuses unless the flags are
  ON/ON now (P161), so step 1 there can change only the stored values (P431
  second form). The other four commands are refused under a promote record
  by `promotingRefusal` before this rule runs.

  The coordinator's brief describes this case as an "exception for held
  `startReplica`". Revision 14 had one; revision 15 removed it, and this
  task follows the spec.
- **Order of checks in a handler:** `allow` (role, A1 on master,
  `promotingRefusal`, source pin) → `muatBukaMu` → `lockBeforeLoad` → for
  `configureReplication`, the E1 claim → the command's own work.
- Texts (spec section 9, verbatim): P430 and all of its forms, and P431 in
  both forms.
  - P430's third `%s` is the state as re-read (four forms).
  - P430's fourth `%s` is the role sentence (replica and quarantined vs
    `unassigned`), followed by the exit, paired with the cause:
    - lock failed;
    - "tidak menyala baca-saja", by role (n-2);
    - unreadable;
    - "pekerjaan atau perintah lain" (n-4).

- [ ] **Step 1: The hostile order, red first.** Write `TestE2EOpenThenLoadLocksFirst` (spec 13; O1).
  - Main run: a fresh agent F with no role gets `setReadOnly{off}` (opens), then `dumpFrom` from M. Expect:
    - F is locked ON/ON before the load, and also after a restart;
    - P431 is in the job result;
    - E1 is claimed;
    - then `setReadOnly{off}` and `configure{master}` from the panel are refused (P392);
    - after `stopReplica` and `resetReplica`, F stays read-only (a restart included).
  - Variants:
    - `configureReplication` toward M (then `stopReplica`, `resetReplica`);
    - `cloneFrom`;
    - `configure{replica}` without a restart, then `dumpFrom`;
    - `configure{master}` on a fresh F, then a load, then a restart;
    - `persisted_globals_load` OFF with a block without `read_only`: P430, nothing loaded.
  - Run it on today's code first: `flock <lock> go test ./internal/panel/ -run 'TestE2EOpenThenLoadLocksFirst' -count=1 -timeout 9m` → FAIL (F writable and holding M's data). Record the failing assertion in the report.
- [ ] **Step 2: Write failing unit tests** (`A/load_rule_test.go`, fake conns and pins, statement log):
  - `TestLoadRuleLocksEveryNonMasterState`: the five commands × `unassigned`, `replica`, `quarantined` × flags OFF/OFF, ON/OFF, and ON/ON with stored OFF. `LockWrites` goes through `boundedExec` (the `lock_wait_timeout` line first), then the command goes on with P431 in the right form. ON/ON that also boots ON/ON: no `LockWrites`, no P431.
  - `TestLoadRuleP430EveryFormStateTrue` (I-A, n-2, n-4, m-3): each of the four causes, with:
    - the state sentence matching the re-read flags, including "kini baca-saja" after a partly or fully successful `LockWrites` (`LockWrites` sends `super_read_only` first);
    - the role sentence for `replica`/`quarantined` and for `unassigned`;
    - the paired exit, with the "tidak menyala baca-saja" exit by role.

    Also: no statement, file or claim besides step 1, and P430 verbatim per form. Every form names only exits that work in that state.
  - `TestLoadRuleP431BothForms`.
  - `TestLoadRuleOtherLiftOpenP430`: the lift lock held by another job, and by a root CLI (`ErrLiftHeldByCommand`). Expect no `LockWrites` and P430 "pekerjaan atau perintah lain".
  - `TestLoadRuleHeldStartReplicaStoredOnly` (n-1): a held server under a promote record, ON/ON now, stored OFF. Only the stored values are locked, with P431's second form. ON/OFF now: `releaseHold`'s P161 as today.
  - `TestLoadRuleMasterUnchanged`: on a master, the five commands get the role refusal (A1) first; no `LockWrites`.
  - `TestConfigureReplicationClaimsE1First`: the source pin is written before the first `CHANGE REPLICATION SOURCE`.
  - `TestMuatBukaMuOrders`: hooks inside `muatBukaMu`.
    - `setReadOnly{off}` racing each of the five, in both orders: never a writable server holding E1.
    - `configure{master}` racing `dumpFrom`: the same.
    - An open between the self-lock and the load waits, re-reads, finds E1, and refuses.
    - Lock order: a test that takes `promoteMu` → `muatBukaMu` → the lift lock → `Pins.mu` under `-race` with each path, and a deadlock detector (a timeout) for the reverse use.
  - `TestMuatBukaMuNotInSharedConfigureReplication`: `repoint` under `promoteMu` never takes `muatBukaMu` and never gets P430.
  - `TestChannelCommandsListedOrNeedChannel` (m-1): a table test over every registered command. Each command that sends `CHANGE REPLICATION SOURCE` or `START REPLICA` (found from a fake conn's statement log) is either one of the five, or refuses without a channel (`repoint`, `setReplicationFilter`, `resetReplica`).
  - `TestLoadRuleAgentRestartBeforeClaim`: the driver ends between step 1 and the claim. Nothing is claimed or loaded; the stored ON values keep the server read-only after a restart.
  - Run `go test ./internal/agent/drivers/mysql/ -run 'TestLoadRule|TestConfigureReplicationClaimsE1First|TestMuatBukaMu|TestChannelCommandsListed' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 3: Implement** `A/load_rule.go`; the five handlers and the two openers; the `Warning` fields.
- [ ] **Step 4: Every order the re-checks list, on real mysqld** (`A/load_rule_test.go`, `TestLoadRuleOrdersReal`, one subtest per row of re-check 9's attack table and re-check 10's O1 table). Each subtest asserts that no order ends with a writable non-master holding the source's data:
  - open, then each of the five toward a real source;
  - open, then `configure{replica}`, then a load before a restart, and then after a restart;
  - `configure{master}` on a fresh server, then a load, then a restart;
  - load first, then open;
  - an open concurrent with a load (both orders, through the hook);
  - an agent restart between the check and the E1 claim;
  - an open between the self-lock and the load;
  - `startReplica`/`startUntil` with no claim, then an open;
  - the dump's own lift during the load, plus an open;
  - `configure{master}` after a load;
  - `repoint`, `setReplicationFilter` and `resetReplica` on a server without a channel;
  - `dropDatabases`, then a load;
  - a fresh F pinned master, then a load (A1), then `releaseRole`, then a load (self-lock).

  Run each subtest in its own process: `flock <lock> go test ./internal/agent/drivers/mysql/ -run '^TestLoadRuleOrdersReal$/^<row>$' -race -count=1 -timeout 9m`.
- [ ] **Step 5: Honest flows stay green, with no new refusal and no new step** (spec 5.2a table; R223). These tests live in `internal/panel/`. Each one runs the panel flow as it is today and asserts:
  - no P430;
  - P431 only where the table says;
  - the panel's sequence of agent commands is identical to a recording of the flow taken before this task: a golden list in the test, written from a run on `2c9c3cd`.

  The tests:
  - `TestE2ECreateReplicaUnaffected` (spec 13): **Buat replika** to a fresh server and to a server released by **Lepas replika**, through dump (all databases, and named databases) and through clone. No P430, no P431 (`relockTarget` already locked it; step 1 sends nothing).
  - `TestE2EAppsOnlyReplicaRoutineWork` (spec 13, I-1): a replica with `super_read_only` OFF (made through root SQL). Resync, database change, TLS change, filter change and **Mulai replikasi** finish without P430; P431 is in the log once; the replica ends ON/ON.
  - `TestE2EHonestFlowsNoNewRefusal`, one subtest per remaining row of the table:
    - resync, TLS change, filter change and **Mulai replikasi** on a normal replica (no P431);
    - quarantine rebuild, including the stored-OFF variant (m-5: P431);
    - planned promote and emergency promote, with the candidate's `startUntil` while catching up (no P431);
    - a held server released (`startReplica` → `releaseHold`);
    - master (unchanged);
    - **Lepas replika** and salvage (do not send the five).
  - Rerun the existing flow tests unchanged: `TestE2EPromotePlanned$`, `TestE2EPromoteEmergency`, `TestE2ECreateReplica`, `TestE2EResync`, `TestE2ERebuild`.

  Commands, each under the flock and split by name if over 9 minutes:
  - `flock <lock> go test ./internal/panel/ -run 'TestE2EOpenThenLoadLocksFirst|TestE2ECreateReplicaUnaffected|TestE2EAppsOnlyReplicaRoutineWork' -count=1 -timeout 9m` → PASS;
  - `flock <lock> go test ./internal/panel/ -run 'TestE2EHonestFlowsNoNewRefusal' -count=1 -timeout 9m` → PASS;
  - `flock <lock> go test ./internal/panel/ -run 'TestE2EPromotePlanned$|TestE2EPromoteEmergency|TestE2ECreateReplica|TestE2EResync|TestE2ERebuild' -count=1 -timeout 9m` → PASS (unchanged existing tests).

  **Existing tests this task makes false (F2):** agent tests that send one of the five to an `unassigned` or replica fake that reads writable, and expect no `LockWrites`, are updated here. Panel tests are not expected to change. If one does, that is a new step in an honest flow, which R223 forbids: STOP and report.
- [ ] **Step 6: Run** the Step 2 command → PASS; then `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPanelCommandTable|TestNoPanelCommandStops|TestDump|TestClone|TestConfigureReplication|TestReleaseHold|TestRepoint' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 7:** `graphify update .`; commit `fix(agent): lock a non-master read-only before loading it (R223)`.

---

### Task 3e: A former replica stays read-only across release and restart (spec 5.2b, R225; P432, P433)

Spec 5.2 (`releaseRole` paragraph), 5.2a table ("Lepas replika" row), 5.2b
(all of it: the rule, steps 1–4, "Mengapa cukup tanpa penjaga berkala",
"Alur jujur"), 5.4 (the `resetReplica`, `releaseRole`, `restart` rows), 5.5
(R226: the `OpenNeedsRoot` bound is 650 bytes), 9 (P431 used by the three
commands, P432, P433; P429's N3 forms and its second `(%s)`), 11 (R-D12),
13 (the 5.2b unit bullet; `TestPanelCommandTableKeepsEvidence` without the
skip; `TestE2EHostileReleaseThenRestartReadOnly`;
`TestE2ECreateReplicaUnaffected` without P432/P433), 18 (R225, R226, N3, the
P429 `(%s)` row, "Test tabel"). Version **0.2.131**, placed right after
Task 3d and before Task 4.

**Why a separate task.** Spec 18 gives 5.2b to Task 3d. With 5.2a, that is
too big for one review gate, so it is split off here. It reuses Task 3d's
steps 1–2, `muatBukaMu` and the P430 cause and state sentences, so it must
come after 3d.

**R226 and P429's N3 forms.** These belong to Task 3's code: the cut rule
in `A/former_replica_rules.go` and P429 in the `configure{master}` handler.
Task 3's fix round (`57f42f6`) applied R222 and P429. This task only
brings them in line with revision 16:
- the bound becomes 650 bytes, so P392d (612 bytes) fits whole;
- P429 uses its own sentence per evidence kind (`replica`, `claimed`,
  `unreadable`);
- P429's second `(%s)` names the stored and configured values, with `tidak
  ada`, and has the `persisted_globals_load OFF` form.

Whatever Task 3's code already does is left as it is and named in the
report.

**Strictly safer than today at its end.**
- R225's order is closed. A replica locked only through `SET GLOBAL` (made
  by hand, or locked by root) gets `stopReplica`, `resetReplica`,
  `releaseRole` and `mysql.restart` from a hostile panel. Today it then
  boots writable with M's data. Now `resetReplica`, `releaseRole` and
  `restart` first store ON/ON, or are refused with P432 before anything
  happens.
- After the start, `restart` re-reads the flags and locks again with P433
  if they are OFF.
- There is no periodic pass. The residual is R-D12, documented in Task 18.
- Honest flows are unchanged (spec 5.2b "Alur jujur"; R223's "no step"
  holds here too):
  - a replica made by the panel already stores ON, so nothing is sent;
  - **Buat replika**'s `restart` judges only the after-restart value, and
    the replica block is already ON;
  - a hand-made replica gets P431 in the job log (Task 5's display).
- `stopReplica` is deliberately not covered: it keeps the emergency stop of
  replication.
- Every exit P432 and P433 name exists today: P430's exits, `set-role
  master` as root, the root `SET PERSIST`, and removing the overriding
  setting.

**Files:**
- Create: `A/release_rule.go`, `A/release_rule_test.go`
- Modify (re-check the locations at `206d815`): the handlers of
  `mysql.resetReplica`, `mysql.releaseRole` (with `refuseReplicating`) and
  `mysql.restart` (`Restart`, its readiness wait); `A/former_replica_rules.go`
  (650 bytes); the P429 text in the `configure{master}` handler;
  `A/panel_commands_table_test.go`; `internal/panel/e2e_5b3d_test.go`.
- Consumes: Task 3d `muatBukaMu`, `lockBeforeLoad`'s steps 1–2 (factored so
  that `restart` can judge the after-restart value only), the P430 cause and
  state sentences, `textLoadLocked`/`textLoadStoredLocked` (P431 with the
  command name); Task 2 `readEvidence` (E3 counts; unreadable counts); Task
  3b `boundedExec`.

**Interfaces:**
- Produces:
  ```go
  // Applies on role replica or quarantined, or unassigned with 5.1 evidence (E3 included, unreadable counts).
  // unassigned without evidence: unchanged, nothing sent.
  // resetReplica, releaseRole: "now" and "after restart" judged. restart: "after restart" only.
  // Taken under muatBukaMu FIRST, before promoteMu (lock order R235: muatBukaMu → promoteMu → lift lock → Pins.mu), held until E2 and the pin are written; for restart, until step 4.
  func (d *Driver) lockBeforeRelease(ctx context.Context, h Host, cmd string) (loadLockResult, error) // refusal → P432 before E2, before any replication statement, before the pin is released, before MySQL stops
  func textReleaseRefused(cmd, roleWords, cause, notDone, state, roleSentence string) string // P432; roleWords: berperan replika | dikarantina | bekas replika | mungkin bekas replika (…); notDone by command
  func textRestartedWritable(ro, sro bool, relockedAfter time.Duration, relockErr error) string // P433, both forms (OK with warning; error)
  ```
- Texts (spec section 9, verbatim): P432, P433, and P431 with these three
  command names.

- [ ] **Step 1: Red first on real mysqld.**
  - Remove the skip of the read-only check after the `restart` step in `TestPanelCommandTableKeepsEvidence` (`A/panel_commands_table_test.go`), as spec 13 now says: after `restart`, both flags are ON.
  - Add the variant spec 13 names: no `setReadOnly{on}`; the replica is locked with `SET GLOBAL` only (R225's order: `stopReplica`, `resetReplica`, `releaseRole`, `restart`). Expect: after `releaseRole` the stored values are ON (P431), and after `restart` the server is read-only.
  - Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPanelCommandTableKeepsEvidence' -count=1 -timeout 9m` on today's code → FAIL (writable after the restart). Record it in the report.
- [ ] **Step 2: Write failing unit tests** (`A/release_rule_test.go`, fakes):
  - `TestReleaseRuleLocksFirst`:
    - `resetReplica` and `releaseRole` on `replica` and on `unassigned` with evidence;
    - `restart` on `replica`, `quarantined` and `unassigned` with evidence;
    - each with stored values OFF or absent and a block without `read_only`.

    Expect `LockWrites` through `boundedExec` first, then P431 with the command name.
  - `TestReleaseRuleP432EveryFormStateTrue`:
    - the four causes × the role words × the not-done sentence of each command;
    - the state sentence matches the re-read flags;
    - the `unassigned` role sentence is P432's own (never "buka lagi dari panel").

    Expect no E2, no replication statement, no pin release and no restart.
  - `TestRestartReplicaBlockOnNoLock`: replica block ON, flags OFF now, so no `LockWrites` is sent (only the after-restart value counts).
  - `TestReleaseRuleUnassignedNoEvidenceUnchanged`: nothing is sent.
  - `TestRestartWritableAfterStartP433`: an overriding setting leaves the flags OFF after readiness. Expect `LockWrites`, then P433 as OK with a warning and the measured ms; and P433 as an error when the relock fails.
  - `TestStopReplicaNotCovered`.
  - `TestReleaseRuleUnderMuatBukaMu`: `setReadOnly{off}` racing `releaseRole` never ends writable.
  - `TestOpenNeedsRoot650KeepsExit` (R226): every form at its longest cause keeps its exit sentence whole; P392d fits whole. If Task 3's test already asserts this at 600, change it to 650 and name it in the report.
  - `TestP429FormsByKind` (N3) and `TestP429RestartSourceForms`.
  - Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/ -run 'TestReleaseRule|TestRestartReplicaBlockOnNoLock|TestRestartWritableAfterStartP433|TestStopReplicaNotCovered|TestOpenNeedsRoot650|TestP429Forms|TestP429RestartSource' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Real mysqld and e2e**, each under the flock:
  - `TestE2EHostileReleaseThenRestartReadOnly` (spec 13, R225):
    - Setup: a hand-made replica B locked with `SET GLOBAL` only.
    - Panel commands: `stopReplica`, `resetReplica`, `releaseRole`, `mysql.restart`. Then MySQL is killed and started outside the panel.
    - Expect: each time, B comes up ON/ON, and opening from the panel is refused with P392.
    - On today's code it is red (writable); record that.
    - **Lepas replika** on a panel-made replica: no P431.
  - `TestE2ECreateReplicaUnaffected` (Task 3d), rerun with P432 and P433 added to its "absent" list.
  - Task 3d's `TestE2EHonestFlowsNoNewRefusal` and `TestE2ECreateReplicaUnaffected` rerun unchanged, with the same golden command lists: no new step.
  - Commands:
    - `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestPanelCommandTableKeepsEvidence' -count=1 -timeout 9m` → PASS;
    - `flock <lock> go test ./internal/panel/ -run 'TestE2EHostileReleaseThenRestartReadOnly|TestE2ECreateReplicaUnaffected' -count=1 -timeout 9m` → PASS;
    - `flock <lock> go test ./internal/panel/ -run 'TestE2EHonestFlowsNoNewRefusal' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `fix(agent): store read-only on a former replica before release, reset or restart (R225)`.

---

### Task 4: `set-role master` with evidence (P394, P411, P412)

Spec 5.3, 9 (P394, P411, P412), 13 bullet 3, N3. **Never weaker than
today at its end:** `set-role master` only gains a question (skipped by
`--ya` as today) and its texts name no other exit.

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
- Texts (spec section 9): P394, its P392d form, P411, P412; for unreadable evidence the first sentence of P392e.

- [ ] **Step 1: Write failing tests**: `TestSetRoleMasterAsksP394WithEvidence` (each kind; no master name without a source pin), `TestSetRoleMasterP411OnlyWhenGreeted` (probe answered → P411 first; not answered or no pin → no P411), `TestSetRoleMasterP412WithChannel`, `TestSetRoleMasterP392dForm` (N3: names the candidate uuid, not "master lama"), `TestSetRoleMasterYaSkips`, `TestSetRoleMasterProbeBounded` (a blackholed pin returns within 6 s), `TestSetRoleMasterRemovesFormerReplica`, `TestSetRoleMasterFormerReplicaRemoveFailsP335`. Run `go test ./internal/agent/ -run 'TestSetRoleMaster' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement** `setRoleEvidenceText`; `mainSetRole` reads evidence (bounded by `setRoleMySQLWait`), probes the source pin when there is one, and asks.
- [ ] **Step 3: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/ -run 'TestSetRole' -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(cli): set-role master names former-replica evidence and asks`.

### Task 5: Panel part A: gate row "Bekas replika", P397a, P393 sentence

Spec 5.5, 5.6, 8 (last paragraph), 9 (P393 panel sentence, P395, P396,
P397a), 13 e2e `TestE2EDetachThenPrepareMasterNeedsRoot`, 14 item 16 (first
exit check). Row semantics are the one rule of spec 5.5 (referred to by 8).
**Never weaker than today at its end:** P397a sends the operator to the
Panduan section "Memakai bekas replika sebagai server mandiri", so that
section's P397b rewrite ships in this task (F5); the row's exits (`set-role
master`, **Siapkan master** again) work since Task 3.

**Files:**
- Create: `P/gate_former_replica.go`, `P/gate_former_replica_test.go`
- Modify: `P/gate.go` (`gateRows[GatePrepareMaster]` `:301`, `rules` map `:362`), `P/prepare_master.go` (`masterConfigure` refusal display, for the P393 sentence), `W/replica_detail.html` (option **Lepas dan hentikan replikasi**), `W/panduan.html` and `README.md` ("Memperbaiki baris merah": P395, P396 rows; "Memakai bekas replika sebagai server mandiri" `#bekas-replika-mandiri` / README `:6181`: P397b replaces the SQL, `SET PERSIST` kept only for agent 0.2.0 or older)
- Test: `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 3 `MySQLStatus.OpenNeedsRoot`, `OpenNeedsRootKind`; health `SourcePin`.
- Produces: `const keyFormerReplica = "former_replica"`, `labelFormerReplica = "Bekas replika"`; `func (c *gateCtx) formerReplicaRow() (GateRow, error)`.
  Row (spec 5.5), red for every kind while `OpenNeedsRoot` is non-empty:
  - kind `replica` with a reported source pin (`SourcePin` in the health report) → P395, its `%s` the agent's cause, which for this case is always P392a `sumber yang dipin <SourcePin>` (Task 2's order puts E1 before E2 and E4, so a reported pin is the cause the agent names); plus P396 when that pin is a server the panel records as a connected master;
  - kind `replica` without a reported pin, and kinds `channel`, `claimed`, `unreadable` → the `OpenNeedsRoot` text as is, with the agent label, no P395 wording;
  - older agent (`OpenNeedsRoot` nil): P395 with `sumber yang dipin <SourcePin>` only when the report carries a pin; no pin → no row (R-D3);
  - an unknown kind with a non-empty text → the agent-text branch (fail red, never green).
  The agent text shown as is is runtime data, not a new `gate.go` constant, so `TestGuideCoversAllGateTexts` covers only P395 and P396 here.
- Texts (spec section 9): P395, P396, P397a, panel sentence after P393.
- **P431 display (spec 18: re-check 9 I-1, Task 5).** Since Task 3d, the
  agent's OK answer to `mysql.configureReplication`, `mysql.startReplica`
  and `mysql.startUntil`, and the result of the `mysql.dumpFrom` and
  `mysql.cloneFrom` jobs, carry P431 in a `warning` field. Today it only
  reaches the agent log. The panel writes it to the job log through the
  existing P295 path (`relockTarget`'s, `P/create_replica.go:1255`), with
  the agent label, for every flow that sends those five commands. No new
  step, no new refusal. Test: `TestJobLogShowsP431` (each of the five
  commands, through a fake agent answer; an empty warning writes nothing).
- **P431 and P433 from the release rule (Task 3e review I-1, ruling R240).**
  Since Task 3e, the agent's OK answers to `mysql.resetReplica`,
  `mysql.releaseRole` and `mysql.restart` also carry a `warning` (P431 with
  the command name; P433's OK form after a restart that came up writable).
  Today the panel drops them: the restart answer is ignored in
  `P/create_replica.go` and the other two are called with no result. The
  panel writes these warnings to the job log (or, for a control with no
  job, shows them where that control shows its result) with the agent
  label, in every flow that sends those three commands. No new step, no new
  refusal. `TestJobLogShowsP431` covers all eight commands, and
  `TestJobLogShowsP433` the restart's OK-with-warning form. Without this an
  overriding setting stays unseen and the next start outside the panel
  brings a former replica up writable.

- [ ] **Step 1: Write `TestE2EDetachUnassignedCompletes`** (exit check for P393's panel sentence): a replica whose agent role is `unassigned` with a live channel; **Lepas replika** with **Lepas dan hentikan replikasi** finishes (job done, channel gone, E2 on disk). Run `flock <lock> go test ./internal/panel/ -run 'TestE2EDetachUnassignedCompletes' -count=1 -timeout 9m`. PASS → build the P393 sentence in Step 3; FAIL → do not build it, keep the test as `t.Skip` with the recorded reason, report.
- [ ] **Step 2: Write failing tests**: `TestFormerReplicaRowRed` (each of the four kinds is red; `replica` with pin → P395 (+ P396 only for a connected master); `replica` without pin → agent text verbatim with the agent label; older agent with pin → P395, without pin → no row; unknown kind → red with the agent text), `TestFormerReplicaRowNeverP395ForUnreadable` (also `channel` and `claimed` with a pin reported: agent text, never P395), `TestReplicaDetailDetachTextP397a`, `TestJobLogShowsP431`, and either `TestPrepareMasterP393PanelSentence` (written only if Step 1 passed: the sentence only while the server is a replica in the panel) or, if Step 1 skipped, `TestPrepareMasterNoP393PanelSentence` (the P393 refusal is shown as the agent text alone, without the sentence) (F13). Run `go test ./internal/panel/orchestrator/ ./internal/panel/web/ -run 'TestFormerReplicaRow|TestReplicaDetailDetach|TestPrepareMaster(No)?P393|TestJobLogShowsP431' -count=1` → FAIL.
- [ ] **Step 3: Implement** the row, the template sentence, the P393 sentence (only if Step 1 passed); add P395 and P396 to Panduan and README "Memperbaiki baris merah"; rewrite "Memakai bekas replika sebagai server mandiri" with P397b, after running its two commands on a trial mysqld under `flock <lock>`.
- [ ] **Step 4: Write `TestE2EDetachThenPrepareMasterNeedsRoot`**: **Lepas replika** → **Siapkan master** gate red with P395 (and P396 while M is connected) → CLI `set-role master` via `nodeCLISeams` with `ya` (P394 printed) → **Siapkan master** done → **Buka kunci master** opens; the restart checks per U-D6.
- [ ] **Step 5: Run** Step 2 command → PASS; `go test ./internal/panel/web/ -run 'TestGuide' -count=1` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EDetach' -count=1 -timeout 9m` → PASS; whole `./internal/panel/orchestrator/` and `./internal/panel/web/` once without `-race`, new tests with `-race`.
- [ ] **Step 6:** `graphify update .`; commit `feat(panel): former-replica gate row and detach text`.

---

## Part C (first): AG2-4

### Task 6: AG2-4: used-nonce list caps

Spec 10 (AG2-4), 9 (P407, P407b are used by Task 8, not here). Not gated by
measurements. **Never weaker than today at its end:** cleanup can always
record a nonce (8 MiB); no new text.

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

**Order (changed by the pre-flight scan, F5).** Every exit an operator text
names must work at the end of the task that makes the text reachable. The
part B texts that name exits (P400–P404, P407b, P413–P418a, P420–P424) all
point at **Ulangi dari tahap ini** without a relock (panel, C2) and at
`unlock-master` with a candidate lock (CLI). So the master switch to `-u` and
`ClaimRule` (which makes them reachable) comes **last**, in Task 15, and
everything before it is dormant: it acts only on a `-u` marker, a lock file
with `ClaimRule`, `OpenedAt` or `OpenDone`, or a held claim, none of which
exists in production before Task 15 (except where a task says otherwise and
names why the tree stays no weaker).

| Task | Version | Content | Was (before the scan) |
|---|---|---|---|
| 7 | 0.2.116 | `-u` form, lease and claim primitives | 7 |
| 8 | 0.2.117 | candidate claim path | 8 |
| 9 | 0.2.118 | lock file fields, lease guard, opening-order primitives and the standing-file rule (dormant) | 9 + the primitives of 11 |
| 10 | 0.2.119 | leftover `-u` marker: retry, P418, lock refusals; owner of nobody-first and the backup-lock lookup | 14 |
| 11 | 0.2.120 | CLI `unlock-master` with a candidate lock | 13 |
| 12 | 0.2.121 | AG2-5 (P405) | 12 (unchanged) |
| 13 | 0.2.122 | panel part B (claimed status, P403, P420, no relock), unit tests | 15 without its e2e |
| 14 | 0.2.123 | `lockForPromote` preflight and lease (P415, P416a–c), still the 62-character marker and no `ClaimRule` | 10, first half |
| 15 | 0.2.124 | activation: `-u`, `ClaimRule`, P408; every self-opening path (6.4 (a)–(d), P400–P402, P423, P424); all part B end-to-end tests | 10 second half + 11 + the e2e of 10, 11, 13, 14, 15 |

Task numbers 7, 8, 9 and 12 keep their content; 10, 11, 13, 14, 15 changed.
Task 1 (already running, text frozen) names tasks by the earlier numbers;
the controller reads every task number in Task 1 through the "Was" column
(old 10 → 14 and 15, old 11 → 15 with the primitives in 9, old 13 → 11, old
14 → 10, old 15 → 13 and 15): Task 1's "Task 10 uses P408b" and "Task 11
refuses with P400" mean Task 15, "P416b that Task 10 builds" means Task 14; its part B stop list (7, 8, 9, 10, 11, 13, 14, 15; 12
continues) is still the same set; its U-D9 line is superseded by the rule
below.

**Stop rules (restated, F6).**
- U-D1, U-D2, U-D14 or U-D15 fails (Task 1 Step 4): Tasks 7–11 and 13–15
  are not dispatched; Task 12 and parts A and C continue; Task 18 covers only
  the texts that are then reachable (below).
- **U-D9 (replaced by the start condition R219; spec 12 U-D9h).** Task 1's
  U-D9 line ("the lift path does not return within 12 s → Tasks 13 and 14
  stop") is superseded. The shipped path passes only while nothing else is
  queued (U-D9b) and fails when something is (U-D9f, U-D9g). The rulings,
  verbatim:
  - **R219:** the tasks that rely on U-D9 (10, 11, 13, 14, 15) start only after the owning task has built rule S AND the U-D9h gate (all its listed cases, on real mysqld, each in its own process under the flock) passes: path within the bound, flags ON/ON, the put-back error reaches the caller, nothing lands later.
  - **R220:** the characterisation subtests `UD9f_RealPathWithQueuedAppDDL` and `UD9g_RealPathWithAbandonedGrant` in internal/agent/drivers/mysql/claim_measure_test.go currently pin today's WRONG behaviour on purpose; the task that builds rule S names them and flips their assertions to the fixed behaviour (they become U-D9h).
  - **R221:** the exact kill set is settled by that task against the gate; if a gate case cannot pass with the spec's rule, the implementer stops and reports BLOCKED with the evidence — no loosening.

  The owning task is **Task 3c**. If it reports BLOCKED:
  - Tasks 10, 11, 13, 14 and 15 are not dispatched, and the spec is revised
    with the evidence (R221).
  - Task 3c is not merged. Task 3b is, and leaves the tree strictly safer
    than today.
  - Tasks 4–9 continue and may be merged; 7–9 are dormant (no `-u`, no
    `ClaimRule` is ever written), so the tree is not weaker than today.
  - Task 12 and parts A and C continue.
- When part B stops (either rule): Task 18's `TestGuideCoversClaimTexts`
  and docs cover only P392–P397b, P405, P409 without its claim sentences
  (the writer drops the sentences about the claim and asks the controller
  for the wording if a sentence cannot simply be dropped), P410, P419, and
  P425–P428 with P425a when Task 3c is merged (rule S is live code, not part
  B), and P429–P433 (part A, the load and release rules); the part B ids are listed in the report as not built.

Gated by Task 1: Tasks 7–11 and 13–15 need U-D1, U-D2, U-D14 and U-D15;
Tasks 10, 11, 13, 14, 15 also need R219 (Task 3c's U-D9h gate passed).
Every statement part B adds that can queue on a MySQL lock uses Task 3b's
`boundedExec`, and every lift it adds uses Task 3c's `liftedWrite` (Global
Constraints, rule S).

### Task 7: `-u` marker form, lease and claim primitives

Spec 6.1, 6.2 item 1 (form only), 9 (P399), 12 (U-D3, U-D14, U-D16). No
behaviour change: nothing writes `-u` yet, and a `-u` marker is refused by the
candidate's rules exactly as an unreadable one is today (P307).

**Files:**
- Create: `A/promote_lease.go`, `A/promote_lease_test.go`
- Modify: `A/promote_marker.go` (`promoteMarker` `:38`, `lockMarkerRe` `:52`, `lockMarkerName` `:55`, `parseMarkerName` `:165`), `A/peer.go` (`PeerState` `:31`, `readMarkedOn` `:246`), `A/promote_marker_rules.go` (`markerDescr` `:157`, `ruleCheck` `:286`)

**Interfaces:**
- Consumes: Task 3b `holderAccount`.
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
  // holderAccount ("user@host" from information_schema.PROCESSLIST) is Task 3b's; consumed here, not produced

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
- Texts: P399 glosses (spec section 9): `kunci untuk server ini` (`-u`), `kunci versi lama untuk server ini` (62-character form); P307's new cause `kunci sewa master lama masih dipegang saat diperiksa terakhir` (used from Task 8).

- [ ] **Step 1: Write failing tests**: `TestLockMarkerNameUShape` (64 characters, `-u` suffix, round trip with `Lease` true), `TestParseMarkerNameForms` (62-character → `Lease` false; `-u` → true; `-k`, uppercase hex, 7-digit boot → error), `TestLegacyRegexRejectsU`, `TestMarkerDescrGlossP399`, `TestLockFreeNullIsNotFree`, `TestOwnsLockNullIsFalse`, `TestUMarkerRefusedUntilClaimRules` (`ruleCheck` with a `-u` marker → the unreadable refusal, first and last form; true only until Task 8, which replaces it, see there). Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockMarkerNameU|TestParseMarkerNameForms|TestLegacyRegex|TestMarkerDescrGloss|TestLockFreeNull|TestOwnsLockNull|TestUMarkerRefused' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld tests**: `TestLeaseSessionReal` (take, `Holds` true, admin `KILL` → `Holds` false or error and the next statement fails, `Close` frees), `TestClaimSessionReal` (`dbpanel_repl` takes the claim; a second `openClaim` fails; `FinalRead` issues `IS_FREE_LOCK` before `SHOW GRANTS` and the flags (statement log through a wrapping driver); `RecheckBeforeOpen` fails on each of: claim not own, marker changed, a flag OFF). Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLeaseSessionReal|TestClaimSessionReal|TestLockMarkerNameU|TestParseMarkerNameForms|TestLockFreeNull|TestOwnsLockNull|TestUMarkerRefused' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): lease marker form and named-lock primitives`.

### Task 8: Candidate: claim, lease wait, final read, recheck (spec 6.2)

Spec 6.2 (all, including the single "Aturan pembukaan kandidat", line
498–511, which the finishing rule and 6.9 refer to), 6.5 (candidate row), 7
(candidate table), 6.9 (R209 after the lease is read free), 9 (P398, P407,
P407b, P399, P421, P422), 10 (AG2-4 checks), 13 (claim bullets, C2, AG2-4). The 62-
character first-opening rule is unchanged here (Task 15 switches it to P408
together with the master's switch to `-u`). **Never weaker than today at its
end:** no master writes `-u` before Task 15, so the claim path and its texts
(P398, P407b, P421, P422) are unreachable until then; at Task 15's end every
exit they name exists (`unlock-master` with a candidate lock: Task 11;
**Ulangi** without relock or deadline: Task 13).

**Files:**
- Create: `A/promote_claim.go`, `A/promote_claim_test.go`
- Modify: `A/promote.go` (`openWrites` `:1279`, `recheckOldSource` `:1697`, `openOwnWrites` `:721`, `ownWritesRecheck` `:769`, `openNoChannel` `:437`, `oldMasterProof` `:881`), `A/promote_open.go` (`sendWriteOpening` `:136`), `A/promote_marker_rules.go` (`firstOpeningCheck` `:187`, `finishingVerdict` `:231`, `rekeyIfStale` `:447`)

**Interfaces:**
- Consumes: Task 7 `openClaim`, `claimSession`, `PeerState.Lease*`, `leaseLockName`; Task 6 `UsedNoncesAtCap`; Task 3b `boundedExec` (the opening statement in `sendWriteOpening` already goes through it since Task 3b, 10 s; the `beforeOpen` hook runs before it and the claim is released after it returns).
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
  Order on every planned path that meets a `-u` marker for this server (first opening, finishing, after a rekey): (1) initial read; cap check (`UsedNoncesAtCap`: P407 while `LeaseFree` is false, P407b when true); (2) the candidate's own open sign (unchanged); (3) pre-claim check = today's last read, the 2-minute margin applied only while the lease is held (lease free: `lockBy` may be nil or past); (4) claim; (5) wait for the lease (`WaitLeaseFree`: `IS_FREE_LOCK` every `claimPollEvery`, ≤ 20 s; NULL or error = not free; P398c's id is `WaitLeaseFree`'s `lastHolder`, no second read); (6) `FinalRead` on the claim session, lease free before marker and flags, no margin check, P306 on a changed GTID set; (7) promote record (cap re-checked: P407b); (8) `recheck`, called at exactly two sites: once in `claimForOpening`'s caller right after the record write of step 7 returns, and once as the `beforeOpen` hook of `sendWriteOpening` right before the opening statement; opening statement; then `release`. Every failure in 4–8: no opening, `restore`, P398 with cause P398a–P398f. Paths with a 62-character marker, or none, or emergency pass `oc == nil` and behave as today.
- Texts (spec section 9, revision 12): P398 and causes P398a–P398f, P407, P407b, P307 cause, P421, P422. P398d is in its revision-12 form (Mn5): it names the claim holder's id from `IS_USED_LOCK` twice and gives the `KILL` and `unlock-master` exits; `TestClaimHeldByOtherP398` asserts it verbatim with a fake id.
- **R209 after the lease is read free (spec 6.9).** A text is "after the lease is read free" when it is returned from step 6 (`FinalRead`, whose first read found the lease free) or later (7, 8). Such texts must not promise that the panel opens M:
  - P370 (`textBootChangedLast`) returned there becomes **P421**, verbatim, with its **own** exit sentences and **without** P422 (**Ulangi** is always refused in that state, spec Mn4); before the lease is read free it stays P370;
  - every other last-read text returned there gets the exit sentence **P422** in place of its own exit sentence when its own names the panel opening M (**Buka kunci promote**, `panel membuka`); the implementer lists each one changed in the report;
  - P385 (`textMarkerAbsentLast`) is unchanged: it cannot be printed after a claim (a claim needs a `-u` marker);
  - texts returned in steps 4 and 5 (P398 with P398b–P398e, and the `restore` sentence after it) are unchanged: M may still hold the lease. P398a/P398f at steps 6–8 keep P398's wording; if the `restore` sentence after them names the panel opening M, it is replaced by P422 there.

- [ ] **Step 1: Write failing tests** (fake old master recording statements, `A/promote_claim_test.go`):
  - `TestClaimStepOrder`: pre-claim read → `GET_LOCK` claim → lease polls → `FinalRead` (`IS_FREE_LOCK` lease before grants and flags) → record write → recheck → recheck → opening statement → `RELEASE_LOCK` claim.
  - `TestClaimHeldByOtherP398`, `TestClaimTakeErrorP398e`, `TestClaimWaitTimeoutP398c` (holder id 77 in the cause text verbatim: `kunci sewa di master lama masih dipegang sambungan id 77 (bisa agent master lama, bisa sambungan lain)`), `TestClaimNobodyMidwayP398a`, `TestClaimNonceChangedP398a`, `TestClaimSessionDroppedP398b`.
  - `TestRecheckFailsEachCondition`: claim not own, marker changed or `nobody`, a flag OFF → no opening statement, `restore` ran, P398f.
  - `TestClaimReleasedOnlyAfterOpenStatement`.
  - `TestLeaseFreeSkipsMarginCheck` (C2): lease free with `lockBy` nil or past → passes; lease held with `lockBy` under 2 minutes → refused before any claim.
  - `TestCapFullBeforeClaim` (N4): P407 with lease held, P407b with lease free, list grows between 3 and 7 → P407b; no claim taken in the first two.
  - `TestFinishingRuleUViaClaim`, `TestRekeyContinuesWithClaim`, `TestClaimOrderEveryOpeningPath` (`openWrites`, `openOwnWrites`, `openNoChannel` each go through the claim on `-u`), `Test62CharFirstOpeningUnchanged` (true until Task 15, which replaces it).
  - **Retired here (F2):** Task 7's `TestUMarkerRefusedUntilClaimRules` becomes false in this task (a `-u` marker now goes through the claim); delete it and keep its coverage in `TestFinishingRuleUViaClaim` and `TestClaimStepOrder`; say so in the report.
  - `TestAfterLeaseFreeTextsNoPanelUnlockPromise` (spec 6.9 R209): every text that can be returned from step 6 on contains neither `panel membuka` nor `Buka kunci promote`, and each one that names an exit names P422's (P421 excepted: its own exits); texts from steps 4 and 5 are byte-identical to today's (P398 + `restore` sentence).
  - `TestBootChangedAfterLeaseFreeP421`: boot time changed, seen in `FinalRead` after the lease read free → P421 verbatim, not followed by P422, no opening, `restore`; the same change seen in the pre-claim check (step 3) → P370 as today.
  - `TestMarkerAbsentNeverAfterClaim`: a fake old master that drops the marker after the claim yields P398a (or P398f at step 8), never P385.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestClaim(StepOrder|HeldByOther|TakeError|WaitTimeout|NobodyMidway|NonceChanged|SessionDropped|ReleasedOnlyAfter|OrderEveryOpeningPath)|TestRecheckFails|TestLeaseFreeSkips|TestCapFull|TestFinishingRuleU|TestRekeyContinues|Test62CharFirst|TestAfterLeaseFreeTexts|TestBootChangedAfterLeaseFree|TestMarkerAbsentNever' -count=1 -timeout 9m` → FAIL (anchored so no real-mysqld test runs without the flock).
- [ ] **Step 2: Implement** `A/promote_claim.go` and the call sites.
- [ ] **Step 3: Real mysqld test** `TestClaimAgainstRealOldMaster`: the test plays the old master (writes a `-u` marker for the candidate through `markPromote`, holds the lease on an admin session, locks); the candidate's promote waits; the test releases the lease; the candidate opens; the claim is free after the opening; with the lease never released the candidate cancels P398 after 20 s and stays a replica. Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestClaimAgainstRealOldMaster|TestClaimSessionReal|TestClaim|TestRecheckFails|TestLeaseFreeSkips|TestCapFull|TestFinishingRuleU|TestRekeyContinues|Test62CharFirst|TestAfterLeaseFreeTexts|TestBootChangedAfterLeaseFree|TestMarkerAbsentNever' -race -count=1 -timeout 9m` → PASS; then `flock <lock> go test ./internal/panel/ -run 'TestE2EPromotePlanned$|TestE2EMarkerVariant1' -count=1 -timeout 9m` → PASS (62-character path unchanged).
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): candidate claims the old master before opening writes`.

### Task 9: Lock file fields, lease guard, opening-order primitives, standing-file rule (dormant)

Spec 6.1 (lock file fields: `ClaimRule`, `LeaseConn`, `LeaseStart`,
`OpenedAt`, `OpenDone`, `Claimed*`), 6.3 (lease guard, bounded re-lock,
honest price), 6.4 ("Urutan pembukaan" steps as primitives, what the guard
and `ensureLocked` do with a standing file, "Sewa hilang"), 6.5 (guard row),
8 (`PromoteLockClaimed`), 12 (U-D16), 13 (lease bullets), 18 (re-check 4 I1, Mn1, Mn2; re-check 5 Mn-b). Spec 18 also names
Task 9 as the owner of rule S (6.10); that part is Tasks 3b and 3c (see
"Rule S" below Task 3). This task's content is unchanged apart from that.
**Never weaker than today at its end:** nothing writes `ClaimRule`,
`OpenedAt` or `OpenDone` yet, so the lease guard and the standing-file rule
never act on a production lock file. The bounded re-lock (`lock_wait_timeout
= 2`) is already live since Task 3b, so this task changes no live behaviour.
Tests write lock files directly.

**Files:**
- Create: `A/promote_lease_guard.go`, `A/promote_lease_guard_test.go`, `A/promote_opening.go`, `A/promote_opening_test.go`
- Modify: `A/promote_files.go` (`PromoteLock` `:118`, `lockJSON` `:152`, `writeLockFile`, `ReadLock`, `flockLock` `:568`), `A/promote_lock.go` (`GuardTick` `:978`, `ensureLocked` `:1092`), `A/driver.go` (start, next to `settleLeftOpenAtStart` `:253`; lease fields), `A/status.go`, `internal/proto/mysql.go`, `internal/agent/monitor/monitor.go` (run beside `RunEvents`, `:393-401`)

**Interfaces:**
- Consumes: Task 7 `leaseSession`, `lockHolder`, `ownsLock`, `claimLockName`; Task 3b `holderAccount`, `boundedExec` (`finishOpening` writes `nobody` on a writable M without a lift: 10 s, with S2's re-read).
- Produces:
  ```go
  // PromoteLock gains (json omitempty; an older file reads ClaimRule 0):
  ClaimRule   int
  LeaseConn   uint64
  LeaseStart  time.Time // MySQL start time (NOW() - Uptime) when the lease was taken; texts and CLI only, never an agent decision (spec 6.1, Mn-b)
  OpenedAt    time.Time // "opening started", written under the flock before OpenWrites; proves nothing
  OpenDone    time.Time // written only after OpenWrites succeeded; the only field that changes the guard's behaviour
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
  func (p *Pins) setOpenedAtLocked(nonce string, at time.Time) error  // caller holds the flock; atomic write + fsync; nonce must match
  func (p *Pins) setOpenDoneLocked(nonce string, at time.Time) error  // same; callers call it only after OpenWrites returned nil
  func (p *Pins) clearOpenedAtLocked(nonce string) error
  // exported for the CLI (another process; it takes the flock itself), consumed by Task 11:
  func (p *Pins) LockFlockCLI() (unlock func(), err error)            // the export of flockLock the CLI already relies on (R213 order); if the CLI has its own flock helper today, this is that helper, not a second one
  func (p *Pins) SetOpenedAtCLI(l PromoteLock, at time.Time) error    // = setOpenedAtLocked(l.Nonce, at); caller holds LockFlockCLI
  func (p *Pins) SetOpenDoneCLI(l PromoteLock, at time.Time) error
  func (p *Pins) ClearOpenedAtCLI(l PromoteLock) error
  // Driver
  func (d *Driver) setLease(s *leaseSession)      // d.leaseMu only
  func (d *Driver) leaseFor(nonce string) *leaseSession
  func (d *Driver) dropLease()                    // Close and forget
  func (d *Driver) keepLeaseUntilNobody(nonce string) // the lease stays held after the lock file is gone, until nobody is written
  func (d *Driver) leaseKeptForNobody() (nonce string, ok bool)
  func (d *Driver) leaseReallyGone(ctx context.Context, l PromoteLock) bool // live lease session only: no session, failed ping, or IS_USED_LOCK(lease) = CONNECTION_ID() not 1 on it (NULL, error) → true; never reads l.LeaseConn
  func (d *Driver) RunLeaseGuard(ctx context.Context)
  func (d *Driver) leaseTick(ctx context.Context) error
  func (d *Driver) settleLeaseAtStart() error     // ClaimRule && !Claimed → Claimed, cause claimCauseRestart; runs before the monitor starts
  func (d *Driver) finishOpening(ctx context.Context, db *sql.DB, l PromoteLock) error // spec 6.4 steps 4–6 only, never OpenWrites: nobody (no lift), remove the file whatever nobody did, release the lease only if nobody is written (else keepLeaseUntilNobody)
  func (d *Driver) settleOpening(ctx context.Context, db *sql.DB, l PromoteLock) (finished bool, err error) // the standing-file rule; first thing in ensureLocked, GuardTick and the start settle, under the flock
  var leaseGuardEvery = 250 * time.Millisecond   // U-D4 fallback 1 s
  const leasePingEvery = 10 * time.Second
  // monitor
  type LeaseGuard interface{ RunLeaseGuard(ctx context.Context) }
  // proto.MySQLStatus gains:
  PromoteLockClaimed    *bool  `json:"promote_lock_claimed,omitempty"`     // nil: no candidate lock with ClaimRule, or not reported
  PromoteLockClaimedWhy string `json:"promote_lock_claimed_why,omitempty"` // set with PromoteLockClaimed true: P400's second %s, built by the agent from ClaimCause, ClaimHolder, ClaimedAt (the panel's P420 needs it; not a spec field, an implementation detail of "seperti %s kedua P400")
  ```
  `leaseTick` acts only on a lease this process holds: lock file gone or another nonce → `dropLease` (for any lock file, so Task 14's lease on a file without `ClaimRule` is freed with the file), except when `leaseKeptForNobody()` names this lease (spec 6.4 CLI step 5: the agent closes the lease when the file is gone **unless the marker is still `-u`**); the claim checks below run only for a lock file with `ClaimRule` 1: claim free → nothing; claim held → `tryFlockLock` (busy: next round), re-read the file (same nonce as at the round's start, else stop), `markClaimedLocked(claimCauseClaimed, holder)`, then `RELEASE_LOCK` on the lease session and close it. Ping fails → lease lost; `Claimed` with `claimCauseLeaseLost` once the flock is had. Never `promoteMu`, never a write to MySQL, never retakes a lease. Read errors through `warnLimited`. `ensureLocked`'s `LockWrites` stays on Task 3b's `boundedExec` with 2 s, and its put-back round follows Task 3c's S5 order; `settleOpening` runs before both and never adds a statement of its own outside the helpers.
  **Standing-file rule** (`settleOpening`, spec 6.4, safety behaviour changed in revisions 6–8):
  - `OpenDone` set → this path opened M: never `LockWrites`, whatever `read_only` reads (also when someone turned it ON by hand); `finishOpening` (steps 4–6, no new `OpenWrites`);
  - `OpenDone` absent, with or without `OpenedAt` → "not opened by this path": `clearOpenedAtLocked`, then today's 5b-3c behaviour unchanged (`read_only` OFF → the bounded re-lock; the quarantine branch still runs when the candidate reads writable);
  - for a lock file with `ClaimRule` 1: `Claimed` (with P400 in the log and status) only when `leaseReallyGone`; while this agent still holds the lease (e.g. the CLI died mid-way) the lock is "not claimed" with today's 5b-3c texts and the panel button still works (Mn1). A lock file without `ClaimRule` is never marked `Claimed` by this rule (Task 15's `claimGate` (a) handles it).
  The opening paths that write `OpenedAt`/`OpenDone` are Task 11 (CLI) and Task 15 (agent).

- [ ] **Step 1: Write failing tests** (fakes; lock files written by the test):
  - lease guard: `TestLockFileClaimFieldsRoundTrip` (every new field), `TestOldLockFileReadsClaimRuleZero`, `TestLeaseTickClaimHeldMarksClaimedThenReleases` (file written before `RELEASE_LOCK`), `TestLeaseTickFlockBusySkips` (returns in < 50 ms), `TestLeaseTickNonceChangedStops`, `TestLeaseTickLockGoneDropsLease`, `TestLeaseTickKeepsLeaseKeptForNobody`, `TestLeaseTickClaimRuleZeroOnlyDrops` (claim held, file without `ClaimRule`: no `Claimed`, lease kept; file removed: lease dropped), `TestLeasePingFailureMarksClaimed`, `TestSettleLeaseAtStartMarksRestart`, `TestLeaseNeverRetaken`, `TestLeaseGuardWritesNoSQL` (statement log: only `IS_USED_LOCK`, `PROCESSLIST` read, ping, `RELEASE_LOCK`), `TestLeaseGuardIgnoresPromoteMu` (test holds `promoteMu`; tick still marks), `TestStatusPromoteLockClaimed` (bool and why for each of the three causes), `TestLeaseReleasedWithin20sUnderFlockContention` (Review Focus 1: a goroutine takes and releases the flock in 2 s holds with 10 ms gaps; claim held; `Claimed` and release within 20 s across 10 runs), `TestStartSettleBeforeFirstGuardTick` (Review Focus 2, the part this task makes true: a lock file with `ClaimRule` 1, unclaimed, deadline past; driver start: the file reads `Claimed` with `claimCauseRestart` before the first `GuardTick` runs; the "no `OpenWrites`, P400" half is Task 15's `TestNoOpenBeforeStartSettle`);
  - standing-file rule: `TestEnsureLockedNeverRelocksOpenDone` (file with `OpenDone`; `read_only` OFF and, variant, ON by hand: no `LockWrites` statement; `nobody` written, file removed), `TestEnsureLockedOpenedAtWithoutDoneRelocks` (`OpenedAt` without `OpenDone`, `read_only` OFF: `OpenedAt` cleared, bounded re-lock as 5b-3c, quarantine branch still runs when the candidate reads writable), `TestFinishOpeningNobodyFailsKeepsLease` (file removed anyway, `leaseKeptForNobody` set), `TestClaimedOnlyWhenLeaseReallyGone` (lease still held by this agent → not `Claimed`, 5b-3c text; no session, failed ping, `IS_USED_LOCK` another id, NULL or error → `Claimed`, P400; a lock file whose `LeaseConn` equals an unrelated connection's id → still `Claimed`: the stored id is never read for the decision), `TestGuardTickHonoursOpenDone`, `TestSetOpenedAtFsyncs` (write seam records fsync of file and directory), `TestCLIExportsUseSameWriter` (the `*CLI` functions write through `writeLockFile`).
  Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/monitor/ -run 'TestLockFileClaim|TestOldLockFile|TestLeaseTick|TestLeasePing|TestSettleLease|TestLeaseNever|TestLeaseGuard|TestStatusPromoteLockClaimed|TestLeaseReleasedWithin|TestStartSettleBefore|TestEnsureLockedNeverRelocks|TestEnsureLockedOpenedAt|TestFinishOpening|TestClaimedOnlyWhen|TestGuardTickHonours|TestSetOpenedAt|TestCLIExports' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld tests** `TestLeaseReallyGoneAfterMySQLRestart` (lease taken, mysqld restarted, a new connection reaches the old id if the server reuses it: `leaseReallyGone` true). `TestEnsureLockedBoundedWait` moved to Task 3b, which built the bound; it is rerun here unchanged. Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestEnsureLockedBoundedWait|TestLeaseReallyGoneAfterMySQLRestart|TestLeaseTick|TestLeaseReleasedWithin|TestStartSettleBefore|TestGuardTick' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): lease guard, claim fields and the opening-order rules on the promote lock`.

### Task 10: Leftover `-u` marker: retry, P418, P418a, lock refusals

Spec 6.4 ("Tanda tertinggal …", m4, Mn5, and "Tanda `-u` tanpa berkas
kunci, apa pun benderanya", I2 and Mn-e), 6.10 (S3: a late `-u`; claim 9), 9
(P418, P418a), 13 (the leftover parts; the `-u`-without-lock-file bullet),
18 (U9-5, I2, Mn-e). **Starts only under R219** (Task 3c's U-D9h gate
passed). Owner of the nobody-first helper every later task reuses (F7):
`WriteNobodyFirst`. `BackupLockHolder` is Task 3b's. P425, P425a, P427,
P428 and their status fields are Task 3c's, although spec 18 lists some of
them under Task 10. **Never weaker than today at its end:** every check here
acts only when this server's own marker is `-u`, which nothing writes
before Task 15. The helpers only add code. Every statement goes through Task
3b's `boundedExec`; the one new lift goes through Task 3c's `liftedWrite`.

**Files:**
- Create: `A/promote_leftover_marker.go`, `A/promote_leftover_marker_test.go`
- Modify: `A/promote_lock.go` (`GuardTick` `:978`), `A/configure.go` (`setReadOnly{on}` on master, `configure{replica}`), the rebuild entry commands (`A/dump.go`, `A/clone.go` handlers on a master pin), `internal/agent/cli.go` (`mainLockMaster` `:1136`), `A/cli_marker.go` (beside `UnlockMasterMarker` `:36`), `A/status.go`, `internal/proto/mysql.go`

**Interfaces:**
- Consumes: Task 9 `keepLeaseUntilNobody`, `leaseKeptForNobody`, `tryFlockLock`, `LockFlockCLI`; Task 7 marker parser; Task 3b `boundedExec`, `BackupLockHolder`; Task 3c `liftedWrite` (kind marker, with S4), used by the existing CLI marker helpers since Task 3c.
- Produces:
  ```go
  const leftoverMarkerEvery = 30 * time.Second
  func (d *Driver) leftoverMarker(ctx context.Context, db *sql.DB) (left, readOnly bool, err error) // own marker is -u and no lock file with that nonce, WHATEVER the flags (I2); read under the lock file's flock (Mn-e)
  func (d *Driver) guardLeftoverMarker(ctx context.Context, h Host, now time.Time)        // from GuardTick, every 30 s: dbp-nobody; M writable: boundedExec, 10 s, no lift; M read-only (a late LockWrites, S3): liftedWrite kind marker with S4; on success release a lease kept for it
  func textLeftoverRefusesOpen(err error) string // P418a
  func (d *Driver) nobodyBeforeLock(ctx context.Context, db *sql.DB) error                // agent paths: writes nobody (or the new marker) first; failure → the caller's text (P418 here, P416c in Task 14)
  // A/cli_marker.go, exported for the CLI (one implementation; Tasks 11 and 14 call it):
  func WriteNobodyFirst(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error // through liftedWrite (kind marker: S4 first, so a visible backup lock means no lift and an error naming the holder); errNoReplAccount counts as done
  func NobodyBeforeLockCLI(ctx context.Context, db *sql.DB, pins *Pins, liftLock string) error // = WriteNobodyFirst wrapped in textMarkerLeft (P418) for lock-master
  func textMarkerLeft(err error) string // P418
  // proto.MySQLStatus gains:
  PromoteMarkerLeft string `json:"promote_marker_left,omitempty"` // P418 while it stands (M writable), P418a while it stands on a read-only M without a lock file
  ```
  **Leftover `-u` without a lock file, whatever the flags (spec 6.4 I2).**
  - When it happens: a late `LockWrites` of a failed `lockForPromote` (S3)
    can leave M read-only with the `-u` marker and no lock file of that
    nonce. That looks like a lock a candidate would accept.
  - What the agent does: it writes `nobody` every 30 s, with a lift and S4
    (`liftedWrite`).
  - While the marker stands, every agent opening path refuses with
    **P418a**: `mysql.setReadOnly{off}` from the panel and
    `mysql.unlockPromote`. The CLI's `--ya` refusal is Task 11's.
  - The detector reads the marker and the lock file under the lock file's
    flock (Mn-e), as the writable case does (F11 below). Quarantine is not
    checked.
  **Mutual exclusion (F11).** The state "own marker `-u`, no lock file, MySQL writable" also exists for a moment inside `lockForPromote` (marker written, lock file not yet) and inside CLI `lock-master`. `guardLeftoverMarker` runs inside `GuardTick` under `promoteMu`, then takes the lock file flock with `tryFlockLock` (busy → skip this round, never wait), and only then reads the marker and the lock file; the existing order is kept (`promoteMu` → unlock sign → flock). `lockForPromote` holds `promoteMu` and the flock from the marker write to the lock file write (5b-3c `WriteLockIfNoneMarked`), and CLI `lock-master` holds the flock over the same span (R213), so the guard can never read the intermediate state. Quarantine is not checked (spec). Log the P418 warning through `warnLimited`. The lease is released only once `nobody` is written (spec 6.4 "Urutan pembukaan" step 6), also when the lock file is already gone.
- Texts: P418, P418a.

- [ ] **Step 1: Write failing tests**: `TestLeftoverUReadOnlyNoLockFileCleaned` (M `1 1`, marker `-u`, no lock file of that nonce: `nobody` through `liftedWrite` with S4 within 30 s; backup lock visible: no lift, retried), `TestOpenPathsRefuseP418aWhileLeftoverU` (`setReadOnly{off}` and `unlockPromote` refuse with P418a verbatim; nothing opened), `TestLeftoverDetectorUnderFlock` (Mn-e: a hook holds the flock between `lockForPromote`'s `-u` write and its lock file write; the detector neither writes `nobody` nor refuses with P418a), `TestLateUOnWritableMasterCleaned` (U9-5), `TestLeftoverMarkerRetriedEvery30s`, `TestLeaseKeptUntilNobody` (m4: lease held through `setLease`, marker `-u` written by the test, no lock file; a candidate-side `lockFree` poll never reads it free while the marker is `-u`; after `nobody` lands the lease is released), `TestLockPathsWriteNobodyFirst` (`setReadOnly{on}` P418; `configure{replica}` P418; `dumpFrom`/`cloneFrom` entry P418; CLI `lock-master` P418; `lockForPromote` is Task 14's), `TestLeftoverGuardSkipsDuringLockForPromote` (a hook pauses `lockForPromote` between marker and lock file; a concurrent `GuardTick` neither writes `nobody` nor reports P418), `TestLeftoverGuardSkipsWhileCLIHoldsFlock`, `TestQuarantineNotCheckedForLeftover`, `TestStatusPromoteMarkerLeft`, `TestNobodyBeforeLockCLIUsesWriteNobodyFirst` (statement log identical). Run `go test ./internal/agent/drivers/mysql/ ./internal/agent/ -run 'TestLeftoverUReadOnly|TestOpenPathsRefuseP418a|TestLeftoverDetector|TestLateUOnWritable|TestLeftoverMarker|TestLeaseKeptUntilNobody|TestLockPathsWriteNobodyFirst|TestLeftoverGuardSkips|TestQuarantineNotCheckedForLeftover|TestStatusPromoteMarkerLeft|TestNobodyBeforeLockCLI' -count=1 -timeout 9m` → FAIL. (`TestBackupLockHolderReadsPerformanceSchema` moved to Task 3b.)
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld test** `TestWriteNobodyFirstAgainstBackupLock` (a `dbpanel_repl` session holds `LOCK INSTANCE FOR BACKUP` on a locked M: `WriteNobodyFirst` returns at once without a lift (S4) with an error naming that session, flags `1 1` throughout; with the S4 check skipped through a hook: back within 12 s, flags `1 1`, nothing lands after `UNLOCK INSTANCE` + 3 s; released: `nobody` written). Run `flock <lock> go test ./internal/agent/drivers/mysql/ ./internal/agent/ -run 'TestWriteNobodyFirstAgainstBackupLock|TestLeftoverMarker|TestLeaseKeptUntilNobody|TestLockPathsWriteNobodyFirst|TestLeftoverGuardSkips' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `feat(agent): retry a leftover lock marker and refuse to lock meanwhile`.

### Task 11: CLI `unlock-master` with a candidate lock (P404, P413, P414, P417)

Spec 6.4 ("CLI `unlock-master` …" items 1–6, "Mengapa …" paragraphs, C3, the
three CLI rows of the crash table, "Bila berkas kunci tidak bisa ditulis"),
6.5 (CLI row), 6.7, 6.10 (S2, S4, S5 and S6 on the CLI path), 7, 9 (P392d via E2, P404, P413 with
its backup-holder and 1205 forms, P414, P417, P418a, P419, P423, P424, P426
in `unlock-master`, the Mn-d uuid rule), 13 (CLI bullets, C3, I4, M5, the
`-u`-without-lock-file bullet), 18 (planner questions 3 and 4, re-check 5
Mn-b, U9-2 and U9-3 for the CLI, S6's P426, Mn4, Mn-c, Mn-d, I2). **Starts
only under R219** (Task 3c's U-D9h gate passed). **Never weaker than today at its end:** the CLI is
stricter on every candidate lock (P404, `nobody` first, the claim must be
free) and every exit its texts name exists in this task or before (the last
resort here; the 30 s retry named by P417: Task 10). Until Task 15 the
agent writes lock files without `ClaimRule`, so the CLI classifies them
with P404's cause `kunci dipasang agent versi lama`; that is true in the
spec's sense (a lock without the claim rule: a candidate opens on it
without a claim), and the P404 checks are exactly what such a lock needs.

**Files:**
- Create: `A/cli_claim.go`, `A/cli_claim_test.go`, `internal/agent/cli_unlock_claimed.go`, `internal/agent/cli_unlock_claimed_test.go`
- Modify: `internal/agent/cli.go` (`mainUnlockMaster` `:1341`, `unlockStaleCandidateLock` `:1574`), `A/cli_marker.go` (`UnlockMasterMarker` `:36`)

**Interfaces:**
- Consumes: Task 2 `WriteFormerReplica`; Task 7 `lockFree`, `lockHolder`; Task 3b `holderAccount`, `BackupLockHolder`, `boundedExec`, `openCLIAdminSession`; Task 3c `liftedWrite` (CLI env), `textPutBackCLI` (P426); Task 9 lock fields, `LockFlockCLI`, `SetOpenedAtCLI`, `SetOpenDoneCLI`, `ClearOpenedAtCLI`, `markClaimedLocked`; Task 10 `WriteNobodyFirst`, `textLeftoverRefusesOpen` (P418a); `ReplicaSeen` list for `seenHosts`.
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
  func ReadClaimState(ctx context.Context, db *sql.DB, p *Pins, l PromoteLock) (ClaimState, error) // caller holds LockFlockCLI; claimed when ClaimRule 0, Claimed, claim held, IS_USED_LOCK(lease) != LeaseConn, MySQL start time (NOW() - Uptime) differs from LeaseStart by more than 5 s, or any of these reads NULL/error (doubt = claimed, spec 6.4 CLI 1, Mn-b)
  func (p *Pins) MarkClaimedCLI(l PromoteLock, cs ClaimState) error
  func WaitClaimFree(ctx context.Context, db *sql.DB, wait time.Duration) (holderID uint64, account string, free bool, err error)
  type CLIClaim struct{ /* the opening conn's claim */ }
  func TakeClaimCLI(ctx context.Context, c *sql.Conn) (*CLIClaim, error)     // GET_LOCK(claim, 0); 0 → error
  func (c *CLIClaim) Release()
  const PromoteForcedFile = "promote-forced" // record only: never read for a decision, never removed by the agent
  func (p *Pins) AppendPromoteForced(at time.Time, holder string, nobodyWritten bool) error
  // internal/agent/cli_unlock_claimed.go
  const forceOpenAnswer = "buka paksa"
  func unlockCandidateLock(p *mysql.Pins, role string, l mysql.PromoteLock, yes bool, rd *bufio.Reader, stdout, stderr io.Writer) int
  ```
  Steps exactly as spec 6.4 CLI 1–6: unlock sign (R213, P386/P387) → `LockFlockCLI` → state; claimed: write `Claimed`, release the flock, print P404 before the existing question (C9 on master, P174/P177 elsewhere); never ask under the flock. After "ya": flock again and **held from here to the end of step 5** (spec 6.4 CLI 2–5; the lease guard skips its rounds meanwhile, Global Constraints), re-read (changed → existing text, exit 1); `WriteNobodyFirst` (P413 on failure, with the `BackupLockHolder` suffix); claim free within 30 s (`WaitClaimFree`, P414); step 5: on master the spec 6.4 opening order (`SetOpenedAtCLI` (failure → P423, nothing opened, exit 1), `OpenWrites` on the CLI's own connection, `SetOpenDoneCLI`, `nobody` already written in step 3, then the lock file removed; `OpenDone` failure → still remove the file; `OpenDone` and removal both fail → `LockWrites` again, P424, exit 1); on other roles remove the lock file (a claimed lock also writes E2 with `CandidateUUID`, P392d, before the removal; E2 write failure → P419, lock file kept, exit 1). With `--ya`, P413/P414 exit 1. Without `--ya`, P413/P414 are followed by P417 and only the exact answer `buka paksa` continues: flock, re-read, claim fence (free → take it on the opening connection and hold it until `OpenWrites` is done; held → must be the same id and `user@host` P417 showed; else P414, exit 1), step 5 without `dbp-nobody` (on master: `OpenedAt` → `OpenWrites` → `OpenDone` → file removed whatever `nobody` is; the agent's leftover-marker rule of Task 10 takes over), release the claim after `OpenWrites`, log line and `promote-forced` record.
  **Rule S on this path (spec 6.4 CLI 3, 6.10).**
  - Step 3 (nobody first): the CLI reads `BackupLockHolder` first. If it is
    held: no lift at all, **P413** at once, with the holder suffix; the
    flags stay `1 1` (S4).
  - The lift and the GRANT go through `liftedWrite` (CLI env, a second
    admin session opened with the work session, Mn6). `OpenWrites` goes
    through `boundedExec` (10 s).
  - Once S2 has confirmed the statement stopped, the text follows the
    re-read: a `nobody` that was in fact written is not P413, and an
    `OpenWrites` that in fact opened follows the `OpenDone` rule.
  - 1205 without a visible backup holder: P413 with the Mn-c sentence in
    place of "Perbaiki sebabnya, lalu jalankan perintah ini lagi.".
  - The put-back still not `1 1` after 60 s: **P426** replaces P413 (S5),
    exit 1. Without `--ya`, P426 is followed by P417, as P413 is. The
    agent sentence is included because the lock file still stands.
  - The error is logged (S6).

  **Leftover `-u` without a lock file (spec 6.4 I2, Mn-d).**
  - `unlock-master --ya` refuses with **P418a**.
  - Without `--ya`: `nobody` first, then P413 and P417 on failure, with
    P417's conditions.
  - P404 and P417 take the candidate's server_uuid from the marker name
    (`dbp-<uuid>-…-u`). The "alamat dari panel" part reads `tidak ada
    (berkas kunci tidak ada)`.
- Texts (spec section 9): P404, P413 (with the backup-holder suffix and the Mn-c 1205 form), P414, P417, P418a (CLI), P426 (in `unlock-master`, from Task 3c's `textPutBackCLI`), P392d cause and P392d's own form, P419, P423, P424.

- [ ] **Step 1: Write failing tests** (`internal/agent/cli_unlock_claimed_test.go`, fakes and lock files written by the test; real mysqld only in Step 3): `TestUnlockLeaseStartMismatchClaimed` (`LeaseStart` differs → claimed, P404; NULL `Uptime` read → claimed), `TestUnlockCLIOpenedAtUnwritableP423`, `TestUnlockCLIOpenDoneUnwritableStillRemovesFile`, `TestUnlockCLIOpenDoneAndRemoveFailP424`, `TestUnlockClaimedP404EveryCause` (five causes; uuid from `CandidateUUID`; panel address printed apart; seen hosts or `tidak ada`), `TestUnlockOldAgentLockP404Form` (a lock without `ClaimRule`, as the agent writes until Task 15), `TestUnlockNoQuestionUnderFlock`, `TestUnlockStateChangedAfterYaExits1`, `TestUnlockOrderNobodyClaimOpen` (spec mistake 8), `TestUnlockFlockHeldFromRereadToOpen` (F4: a flock probe from another goroutine fails from the re-read to the file removal, including during the claim wait), `TestUnlockClaimHeldP414Exit1` (30 s seam shortened), `TestUnlockNoReplAccountCountsNobodyDone`, `TestUnlockYaNeverOffersForce` (P413/P414 name the run without `--ya`; exit 1), `TestForceOpenRequiresExactTyping` (`ya`, `Buka Paksa`, empty → stop, nothing opened), `TestForceOpenClaimFenceOtherHolderP414`, `TestForceOpenTakesClaimWhenFree`, `TestForceOpenRecordsPromoteForced`, `TestUnlockNonMasterClaimedWritesE2` (I4, spec 13: on `unassigned`, `replica` and `quarantined` with a claimed lock, P404 printed and after "ya" E2 written with `CandidateUUID`; then `setReadOnly{off}` from the panel: on `unassigned` refused with P392d's own form verbatim; on `replica` and `quarantined` E2 is on disk and the refusal is the existing `replicaLike` role refusal, which answers first), `TestUnlockNonMasterE2WriteFailsP419`, `TestUnlockUnclaimedNobodyFirst`, and the rule S cases (spec 6.10, 13):
  - `TestUnlockMasterPutBackFailsP426` (spec S6): it prints P426, not P413 and not success, and logs it; P417 follows without `--ya`;
  - `TestUnlockBackupLockP413NoLift`: no `SET GLOBAL super_read_only = OFF` is sent; P413 names the holder;
  - `TestUnlock1205NoHolderRetrySentence` (Mn-c);
  - `TestUnlockNobodyLandedBeforeKillNotP413` (S2 re-read);
  - `TestUnlockOpenWritesBoundedOpenDoneRule`;
  - `TestUnlockYaRefusesP418a` (I2);
  - `TestUnlockNoLockFileUUIDFromMarker` (Mn-d).
  **Existing tests this task makes false (F2):** existing `TestUnlockMaster*` cases on a candidate lock that expect the 5b-3c question without P404 and without `nobody` first are updated to the new flow in this task (same exits, P404 added, statement order `nobody` → claim → open); list each in the report. Cases on other locks stay unchanged.
  Run `go test ./internal/agent/ -run 'TestUnlockLeaseStart|TestUnlockCLI|TestUnlockClaimed|TestUnlockOldAgent|TestUnlockNoQuestion|TestUnlockStateChanged|TestUnlockOrder|TestUnlockFlockHeld|TestUnlockClaimHeld|TestUnlockNoRepl|TestUnlockYa|TestForceOpen|TestUnlockNonMaster|TestUnlockUnclaimed|TestUnlockMasterPutBackFailsP426|TestUnlockBackupLockP413|TestUnlock1205|TestUnlockNobodyLanded|TestUnlockOpenWritesBounded|TestUnlockNoLockFileUUID' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld tests** in `A/cli_claim_test.go`, against a real `Driver` on the same pin directory: `TestUnlockMasterOpenedAtBeforeOpenWrites` (file log: `OpenedAt` fsynced before `OpenWrites`, `OpenDone` after it, file removed last), the three CLI rows of the spec 6.4 crash table with a CLI crash hook and then the running agent's `GuardTick`: `TestUnlockCLICrashAfterOpenedAt` (`OpenedAt` cleared; agent still holding the lease → not claimed, 5b-3c text; lease gone → `Claimed`, P400; `nobody` keeps candidates out; `unlock-master` runs again), `TestUnlockCLICrashAfterOpenWritesBeforeDone` (locked again; `unlock-master` runs again and opens), `TestUnlockCLICrashAfterOpenDone` (agent finishes 4–6, no `LockWrites`); `TestUnlockClaimReleasedLetsCLIContinue` (F4: a `dbpanel_repl` session holds the claim, the CLI waits under the flock, the session releases within the 30 s: the CLI opens; afterwards the lease guard, which skipped while the CLI held the flock, marks `Claimed` on its next round when a claim is held again). Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestUnlockMasterOpenedAt|TestUnlockCLICrash|TestUnlockClaimReleasedLetsCLIContinue' -race -count=1 -timeout 9m` → PASS; then Step 1 command → PASS; then `flock <lock> go test ./internal/agent/ -run 'TestUnlockMaster|TestLockMaster' -count=1 -timeout 9m` → PASS (updated and unchanged existing tests).
- [ ] **Step 4:** `graphify update .`; commit `feat(cli): unlock-master checks the candidate claim, with a typed last resort`.

**Checkpoint after Task 11** (controller gates; part B is still dormant in production).

### Task 12: AG2-5: refuse the lock when a listed replica refuses login (P405)

Spec 6.8, 7 (row P405), 12 (U-D5), 13 (AG2-5). Not gated by U-D1/U-D2: it
only refuses before anything is locked. **Never weaker than today at its
end:** a refusal before locking leaves the master writable; its exits
(`forget-replica`, **Promote** again) exist today.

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
- Texts: P405.

- [ ] **Step 1: Write failing tests**: `TestAnsweredClassification` (the U-D5 table), `TestLockForPromoteRefusedReplicaP405`, `TestUnreachableReplicaDroppedAsToday`, `TestP405HostTypedAsStored`. Run `go test ./internal/agent/drivers/mysql/ -run 'TestAnsweredClassification|TestLockForPromoteRefusedReplicaP405|TestUnreachableReplicaDropped|TestP405Host' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: E2E** `TestE2EListedReplicaAuthRefusedNoLock`: a listed replica with a different `dbpanel_repl` password: promote refused P405, M writable, no lock file; `forget-replica <host from the text>` via `nodeCLISeams`; promote finishes.
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EListedReplicaAuthRefusedNoLock|TestE2EPromotePlanned$' -count=1 -timeout 9m` → PASS.
- [ ] **Step 5:** `graphify update .`; commit `fix(agent): refuse the promote lock when a listed replica refuses login (AG2-5)`.

### Task 13: Panel part B: `PromoteLockClaimed`, P403, P420, no relock while claimed

Spec 6.2 ("Panel di atas kunci yang diklaim", C2), 7, 8 (all), 9 (P403,
P420, P418a as the panel shows it), 13 (C2, C3), 18 (planner question 7,
re-check 4 Mn3, I2's panel part). **Starts only under R219** (Task 3c's
U-D9h gate passed). Spec 18 also lists Task 13 for P425, P425a and P427 on
the server page and P428 on the job page. Those shipped with Task 3c (the
server page line, and the rebuild job's existing **Ulangi dari tahap ini**).
This task only checks that its new boxes do not hide them. **Never weaker
than today at its end:** the agent reports `PromoteLockClaimed` only for a
lock with `ClaimRule` (Task 15), so every branch added here is dormant; with
the field nil (this agent until Task 15, older agents) the panel behaves as
today. The exits P403 and P420 name exist: **Ulangi** without relock (this
task) and `unlock-master` with a candidate lock (Task 11). The end-to-end
tests that need a claimed lock live in Task 15.

**Files:**
- Create: `P/promote_claimed.go`, `P/promote_claimed_test.go`
- Modify: `P/promote.go` (`relock` `:705`, `promoteCatchUp` `:717`, `promoteNewMaster` deadline fields `:790-797`), `P/promote_unlock.go` (refusal display, `UnlockPromoteLock` `:558`), `internal/panel/monitor/promote.go` (`textLockKeptUnlock` `:412`), `W/job_detail.html` (`:137`), `W/master_detail.html` (`:111`), `W/server_detail.html` (P418 line), `internal/panel/web/handlers_jobs.go`, `internal/panel/web/handlers_mysql.go`
- Test: `internal/panel/web/web_jobs_test.go`

**Interfaces:**
- Consumes: Task 9 `MySQLStatus.PromoteLockClaimed`, `PromoteLockClaimedWhy`; Task 10 `PromoteMarkerLeft` (P418 or P418a); Task 3c `PutBackPending`, `LiftEscalated`.
- Produces:
  ```go
  func (jr *jobRun) oldMasterClaimed(ctx context.Context) (claimed, known bool) // fresh mysql.status of the old master; nil field → (false, true); call failed → (false, false)
  func textClaimedBox(master string) string                                   // P403
  func textLockKeptClaimed(master, why string) string                         // P420; why is P400's second %s (`diklaim sambungan %s pada %s`, `sesi sewa terputus pada %s`, `agent menyala ulang pada %s`), from PromoteLockClaimedWhy; names no candidate address (Mn3)
  ```
  When `claimed`: no `relock`, no catch-up, `mysql.promote` without `LockRemainingSec` and `LockDeadline`. When `!known`: the step fails with the existing retryable text, nothing sent. The job page and the master page show the P403 box instead of the **Buka kunci promote** form while the old master reports claimed; on the old master's page, the "master terkunci" warning is P420 while `PromoteLockClaimed`, replacing both the lock-kept message (`textLockKeptUnlock`) and T16 for that state; the server page shows `PromoteMarkerLeft` (P418, or P418a) with the agent label; while it carries P418a, the master page offers no **Buka kunci master** / **Buka kunci promote** success path. The agent refuses with P418a and the job shows that refusal with the agent label. P403 and P420 are built by code, not new `gate.go` constants, so `TestGuideCoversAllGateTexts` is unaffected; their README/Panduan entries are Task 18's.
- Texts: P403; P420; P418a shown (built by the agent, Task 10).

- [ ] **Step 1: Write failing tests** (fake agent statuses): `TestPromoteRetryClaimedNoRelockNoDeadline`, `TestPromoteRetryUnknownClaimSafe` (Review Focus 5), `TestPromoteRetryNilClaimAsToday`, `TestJobPageClaimedShowsP403NoUnlockButton`, `TestMasterPageClaimedShowsP403`, `TestLockKeptNoticeClaimedP420` (P420 verbatim with master and why; replaces both `textLockKeptUnlock` and T16 on the old master page while claimed; contains no candidate address from the panel), `TestServerPageShowsP418`, `TestServerPageShowsP418a` (and `PutBackPending` still shown beside the P403 box), `TestUnlockRefusedP418aShownWithAgentLabel`, `TestCancelAfterClaimShowsP403AndRetry` (Review Focus 4: a fake agent answers the cancel with P400 and reports claimed: the job page shows P403 with **Ulangi dari tahap ini** offered and no **Buka kunci promote** button), `TestP403NamesNoReplicaPage` (C3). Run `go test ./internal/panel/orchestrator/ ./internal/panel/web/ ./internal/panel/monitor/ -run 'TestPromoteRetryClaimed|TestPromoteRetryUnknownClaim|TestPromoteRetryNilClaim|TestJobPageClaimed|TestMasterPageClaimed|TestLockKeptNoticeClaimed|TestServerPageShowsP418|TestUnlockRefusedP418a|TestCancelAfterClaim|TestP403Names' -count=1` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** Step 1 command → PASS (new tests also with `-race`); the whole of `./internal/panel/orchestrator/`, `./internal/panel/web/`, `./internal/panel/monitor/` once without `-race`.
- [ ] **Step 4:** `graphify update .`; commit `feat(panel): show the claimed promote lock and finish it without a relock`.

### Task 14: `lockForPromote` preflight and lease (P415, P416a–c), still the 62-character marker

Spec 6.3 (`lockForPromote`/`takeLock` preflight and lease), 6.7 and 6.10 S4
(backup lock: refused before locking), 9 (P415, P416 prefix, P416a–c; P416c
without the word "lama", Mn7), 13 (sewa bullets that do not need `-u`;
`TestE2EPromoteRefusedDuringBackupLock`), 18 (re-check 2 m3, m6; U9-3, I2's
`lockForPromote` part, Mn7). **Starts only under R219** (Task 3c's U-D9h
gate passed). The marker GRANT (10 s, no lift) and `LockWrites` (10 s) are
already on Task 3b's `boundedExec`; this task keeps them there in the new
order. **Never weaker than today at its end:** the master still writes
the 62-character marker and a lock file without `ClaimRule`, so no
candidate claims and the lease guard ignores the file (Task 9); the lease is
an idle admin session freed with the lock file. New refusals happen before
anything is locked and leave the master writable; their exits work: P415 and
P416b name **Promote** again after the fix, P416a names `KILL` and README
"Memperbaiki baris merah", whose P416a entry (the lasting fixes, Mn1) is
written **in this task** (F5: an exit must exist when the text ships),
P416c names the backup-lock holder. Spec section 0 item 11: a promote is
refused while a backup holds the lock, as today; it is now refused before
anything is written, with the holder named.

**Files:**
- Modify: `A/promote_lock.go` (`takeLock` `:338`, `firstLockFailed` `:394`), `README.md` and `W/panduan.html` ("Memperbaiki baris merah": the P416a entry only)
- Test: `A/promote_lock_lease_test.go` (create), `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 7 `openLease`, `lockFree`, `lockHolder`; Task 3b `holderAccount`, `BackupLockHolder`, `boundedExec`; Task 9 `PromoteLock` fields, `setLease`, `dropLease`; Task 10 `nobodyBeforeLock`.
- Produces:
  ```go
  const textLockRefusedHead = "master ini tidak dikunci dan tetap bisa ditulis; promote dibatalkan: " // P416 prefix
  func (d *Driver) lockPreflight(ctx context.Context, db *sql.DB) *commands.ParamError // inside the flock: claim free (P416a), persisted_globals_load ON (P416b), backup lock visible → P416c with the holder before any marker write (S4; M not locked), a leftover -u replaced via nobodyBeforeLock (P416c with the BackupLockHolder suffix)
  func textLeaseNotTaken(cause string) string                                          // P415
  func readLeaseStart(ctx context.Context, c *sql.Conn) (time.Time, error)             // NOW() - Uptime on the lease session
  ```
  Inside the one flock hold of `WriteLockIfNoneMarked`, in the `mark` callback: `lockPreflight` → nonce → `openLease` (failure: P415) → the 62-character marker as today; then the lock file with `LeaseConn` and `LeaseStart` (no `ClaimRule` yet); then `LockWrites`. On failure after the lease: undo as today, lock file absent, **then** `dropLease` (m6). Every refusal above is `bad_params` (`lockStandsError` or `ParamError`) before anything is locked.
- Texts (spec section 9): P415, P416 prefix and P416a–c.

- [ ] **Step 1: Write failing tests** (fakes): `TestLockForPromotePreflightClaimHeldP416a` (MySQL writable, no lock file, no lease, no marker change), `TestLockForPromotePreflightPersistedOffP416b`, `TestLockForPromotePreflightLeftoverUReplaced` and `TestLockForPromotePreflightLeftoverReplaceFailsP416c` (with and without the backup-lock suffix), `TestLockForPromotePreflightLeaseTakenP415` (seam for `newLockNonce`; another session holds `dbp-sewa-<n>`), `TestLeaseBeforeMarkerAndLockWrites` (statement order: claim check, `persisted_globals_load`, `GET_LOCK` lease, marker GRANT, lock file with `LeaseConn` and `LeaseStart`, `LockWrites`), `TestLockFailureClosesLeaseLast` (m6), `TestLockFileStillWithoutClaimRule`, `TestLockForPromoteBackupLockP416cNoLock` (S4: no marker GRANT, no lease, no lock file, M writable, P416c names the holder, word "lama" absent). Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromotePreflight|TestLeaseBeforeMarker|TestLockFailureCloses|TestLockFileStillWithoutClaimRule|TestLockForPromoteBackupLockP416c' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement**; write the P416a README and Panduan entry; `go test ./internal/panel/web/ -run 'TestGuide|TestReadme' -count=1` → PASS.
- [ ] **Step 3: E2E tests** in `internal/panel/e2e_5b3d_test.go`: `TestE2ELockRefusedWhileClaimHeld` (a `dbpanel_repl` session holds the claim before promote: refused P416a, M writable, no lock file, no lease), `TestE2ELockFailureReleasesLease` (`LockWrites` fails after the lease: no lock file, lease free, M writable), `TestE2EPromoteRefusedDuringBackupLock` (spec 13: the backup lock is held before promote; refused with P416c naming the holder session; M writable; no lock file, no lease; no marker lands after the backup lock is released).
- [ ] **Step 4: Run** Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromoteReal|TestMarkPromoteReal|TestGuardTick' -race -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2ELockRefusedWhileClaimHeld|TestE2ELockFailureReleasesLease|TestE2EPromoteRefusedDuringBackupLock|TestE2EPromotePlanned$|TestE2EMarker' -count=1 -timeout 9m` → PASS (planned promote unchanged apart from the idle lease).
- [ ] **Step 5:** `graphify update .`; commit `feat(agent): promote lock refuses a held claim and holds a lease`.

### Task 15: Activation: `-u` and `ClaimRule`, every self-opening path (6.4), part B end to end

Spec 6.1 (marker form), 6.3 (the `-u` write), 6.4 (paths 1, 2, 3, 5, 6,
rules (a)–(d), "Urutan pembukaan" in the agent, "Bila berkas kunci tidak
bisa ditulis", the agent rows of the crash table), 6.5, 6.6, 7 (old master
table), 9 (P400, P401, P402, P408 or P408b, P423, P424), 12 (U-D14, U-D16),
13 (opening paths and every part B end-to-end test), 15 mistakes 5 and 6,
18 (planner question 3, re-check 4 I1, Mn1, Mn2, Mn5, re-check 5 Mn-a;
U9-6, the rule S end-to-end tests of spec 13), D16 (P408 check). **Starts
only under R219** (Task 3c's U-D9h gate passed). The agent opening order's
`OpenWrites`, `nobody` and `LockWrites` (P424) go through Task 3b's
`boundedExec`; no lift is added. **This is the switch**: from this task the master writes
only `-u` and `ClaimRule: 1`, the candidate refuses a 62-character first
opening with P408 (P408b if Task 1's reinstall check failed), and the
master opens itself only through its unbroken lease, all in one commit, so
no tree has a `-u` master whose opening paths are today's, or a candidate
that opens on 62 characters next to a `-u` master. **Never weaker than
today at its end:** every exit the now reachable texts name exists:
**Ulangi** without relock (Task 13), `unlock-master` with a candidate lock
and its last resort (Task 11), the leftover retry and P418a (Task 10), the
bounded lift with P425/P426 (Task 3c).

**Files:**
- Create: `A/promote_claim_gate.go`, `A/promote_claim_gate_test.go`
- Modify: `A/promote_lock.go` (`takeLock` `:338`, `writeLockMarker` `:1656`, `unlockOpenRefusal` `:843`, `guardOpenResult` `:1321`), `A/promote_marker_rules.go` (`firstOpeningCheck`, `finishingVerdict`), `A/promote_unlock_sign.go` (`openUnderSign` `:182`, `openAndRemove` `:241`, `markNobodyAfterOpen` `:277`), `A/configure.go` (`mysql.setReadOnly` handler: a candidate lock at any role)
- Test: `A/promote_lock_lease_test.go`, `internal/panel/e2e_5b3d_test.go`

**Interfaces:**
- Consumes: Task 7 `lockMarkerNameU`, `lockHolder`, `holderAccount`, `ownsLock`; Task 8 claim path; Task 9 `leaseFor`, `dropLease`, `markClaimedLocked`, `setOpenedAtLocked`, `setOpenDoneLocked`, `clearOpenedAtLocked`, `finishOpening`, `settleOpening`, `leaseReallyGone`, `keepLeaseUntilNobody`; Task 10 `nobodyBeforeLock`; Task 14 `lockPreflight`, `readLeaseStart`.
- Produces:
  ```go
  func (d *Driver) claimGate(ctx context.Context, db *sql.DB, l PromoteLock) error // under the flock: (a) ClaimRule 0 → P401; (b) Claimed or leaseReallyGone → write Claimed if not yet, P400; (c) claim held → write Claimed (holder), drop lease, P402; read error → P402 unreadable form (lease kept)
  func textLeaseGone(candUUID, why string) string // P400; why = "diklaim sambungan %s pada %s" | "sesi sewa terputus pada %s" | "agent menyala ulang pada %s"
  func textOldAgentLock(key string) string        // P401
  func textClaimHeld(id, account string) string   // P402 held form + P400 exit sentence from "Untuk menuntaskan …"
  func textClaimUnread(cause string, noRepl bool) string // P402 unreadable form (+ m5 sentence)
  func textOpenedAtUnwritable(err error) string   // P423
  func textOpenDoneUnwritable(err error) string   // P424
  var openCrashHook func(point string) // test seam: "before1", "after1", "mid2", "after2", "after3", "after5"; nil in production
  ```
  Lock side: in Task 14's `mark` callback the marker becomes `lockMarkerNameU` and the lock file gains `ClaimRule: 1`. Candidate side: a 62-character marker → first opening refused P408 (or P408b); finishing with a live record of the same nonce accepted.
  `openAndRemove`, inside the one flock hold: after the re-read, `claimGate`; then (d) (today's candidate read, listed replicas, the candidate's open sign, AG-4). Then the **opening order** of spec 6.4, the only one:
  1. `setOpenedAtLocked` (atomic, fsync); failure → stop before `OpenWrites`, nothing changed, M stays locked, **P423** (the job fails);
  2. `ownsLock(lease conn, lease name)` must be 1 on the lease session (U-D14; NULL, error or 0 → nothing opened, `OpenedAt` cleared, `Claimed` with `sesi sewa putus`, P400); then `OpenWrites` on the lease session's connection only; `OpenWrites` error → no `OpenDone`, `OpenedAt` cleared, Task 9's standing-file rule applies;
  3. `setOpenDoneLocked` (atomic, fsync), only after `OpenWrites` returned nil; failure → continue with 4 and 5; if the removal in 5 **also** fails → this path runs `LockWrites` itself (bounded, as `ensureLocked`), reports no success, returns **P424**, and a lease it holds stays held;
  4. `dbp-nobody` without a lift;
  5. remove the lock file **whatever step 4 did**; only now is the panel job's step reported done;
  6. release the lease **only if `nobody` was written**; otherwise `keepLeaseUntilNobody(nonce)` (Task 10 retries `nobody` every 30 s and then releases it).
  Refused (a)–(c): the guard still runs its quarantine branch when the candidate reads writable. `mysql.setReadOnly{off}` with a candidate lock file at any role: no `ClaimRule` → P401, claimed → P400, claim held → P402, otherwise the existing `lockRefusal(l)`.
- Texts (spec section 9): P400, P401, P402 both forms, P408 (or P408b), P423, P424.

- [ ] **Step 1: Write failing unit tests** (fakes; no mysqld):
  - lock side: `TestLockWritesUMarkerAndClaimRule` (statement order as Task 14's `TestLeaseBeforeMarkerAndLockWrites`, marker now `-u`, lock file `ClaimRule: 1`), `TestCandidateRefuses62FirstOpeningP408`, `TestFinishing62WithNonceAccepted`;
  - opening paths: `TestOpenPathClaimChecksInsideFlock` (spec mistake 5: a hook takes the claim between the candidate read and `OpenWrites` → P402, nothing opened), `TestOpenPathNoClaimRuleP401`, `TestOpenPathClaimedP400` (each `why` verbatim), `TestOpenPathReconnectCaught` (fake conn whose ownership check is 0 → P400, U-D14), `TestOpenWritesOnlyOnLeaseConn` (spec mistake 6), `TestOpenOrderOpenedAtWritesDoneNobodyFileLease` (statement and file-write log: `OpenedAt` fsynced before the ownership check and `OpenWrites`; `OpenDone` fsynced after `OpenWrites`; then `nobody`; then file removed; then `RELEASE_LOCK` of the lease; the job's step reported done only after the removal), `TestOpenWritesFailsNoOpenDone`, `TestOpenedAtUnwritableP423` (no `OpenWrites` statement, M locked, P423 verbatim), `TestOpenDoneUnwritableStillFinishes` (`nobody` written, file removed, job done, no relock), `TestOpenDoneAndRemoveFailP424` (`LockWrites` by the path itself, P424 verbatim, lease still held, job not done), `TestOpenNobodyFailsFileRemovedLeaseKept`, `TestGuardQuarantinesWhenRefusedAndCandidateWritable`, `TestSetReadOnlyOffAnyRoleUnderCandidateLock` (master, unassigned, replica), `TestP402UnreadableNoRepl` (m5), `TestNoOpenBeforeStartSettle` (Review Focus 2, the half Task 9 could not make true: a lock file with `ClaimRule` 1, unclaimed, deadline past; driver start then the first `GuardTick`: no `OpenWrites` sent, P400).
  - **Existing tests this task makes false (F2), replaced here:** Task 8's `Test62CharFirstOpeningUnchanged` → `TestCandidateRefuses62FirstOpeningP408`; Task 14's `TestLockFileStillWithoutClaimRule` → `TestLockWritesUMarkerAndClaimRule`; existing agent tests and panel e2e that expect the old master to write a 62-character marker or to open itself without a lease (`TestE2EMarker*`, `TestE2EPromotePlanned`, Task 8's `TestE2EMarkerVariant1` run, `TestUnlockPromote*`, `TestGuardExpired*`) are updated to the `-u` and lease path; each one is listed in the report with what changed.
  Run `go test ./internal/agent/drivers/mysql/ -run 'TestLockWritesUMarker|TestCandidateRefuses62|TestFinishing62|TestOpenPath(ClaimChecks|NoClaimRule|Claimed|Reconnect)|TestOpenWritesOnly|TestOpenOrder|TestOpenWritesFails|TestOpenedAtUnwritable|TestOpenDoneUnwritable|TestOpenDoneAndRemove|TestOpenNobodyFails|TestGuardQuarantinesWhenRefused|TestSetReadOnlyOffAnyRole|TestP402Unreadable|TestNoOpenBeforeStartSettle' -count=1 -timeout 9m` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Real mysqld tests** (`A/promote_claim_gate_test.go`): `TestOpenPathLeaseConnDroppedNoOpen` (lease conn killed → the opening statement fails, nothing open; next attempt P400), `TestClaimBlipLeavesMasterSelfOpenable` (Review Focus 3: lease guard paused by a hook, a `dbpanel_repl` session takes and drops the claim; then `mysql.unlockPromote` opens M through the lease session; variant with the guard running: `Claimed`, P400, M stays locked), and one test per agent row of the spec 6.4 crash table. Each crash test locks M through `lockForPromote`, runs `mysql.unlockPromote` with `openCrashHook` set to the point, where the hook ends the driver without cleanup (closes the lease session's connection as a dying process would, drops in-memory state, keeps disk and MySQL), then starts a new `Driver` on the same pin directory and MySQL (`settleLeaseAtStart`, then the first `GuardTick`), and asserts the "Sesudahnya" column, that the job's step was never reported done unless the row says so, and that M and the candidate are never both writable (a candidate `FinalRead` + `RecheckBeforeOpen` against M after the point must refuse whenever M is writable):
  - `TestOpenCrashAgentBeforeOpenedAt`: M locked, `Claimed` (`agent menyala ulang`), P400.
  - `TestOpenCrashAgentAfterOpenedAt` (between 1 and 2): `OpenedAt` cleared, `Claimed`, P400, M locked.
  - `TestOpenLeaseKilledAfterOpenedAtAgentAlive` (Mn5; admin `KILL` of the lease session between 1 and 2, no restart): `OpenWrites` refused by the U-D14 check, `OpenedAt` cleared, `Claimed` (`sesi sewa putus`), P400.
  - `TestOpenCrashMidOpenWrites` (in 2: `super_read_only` OFF, `read_only` ON; hook between the two statements): locked again; `Claimed` because the lease is gone, P400.
  - `TestOpenCrashAgentAfterOpenWritesBeforeDone` (between 2 succeeded and 3): `OpenedAt` without `OpenDone` → read as not opened: locked again, `Claimed`, P400; the job never reported done.
  - `TestOpenCrashAfterOpenDone` (between 3 and 5; variants marker `-u` and `nobody`, and `read_only` turned ON by hand before the restart): never relocked (no `LockWrites` in the log), `nobody` written if it was `-u`, file removed.
  - `TestOpenCrashAfterFileRemoved` (between 5 and 6, marker `-u`): no file, M writable, P418 in status after the restart, `nobody` lands within 30 s (Task 10), P418 clears; the candidate refuses throughout (flags OFF).
  - Rule S on the opening order (spec 6.10 S2): `TestOpenWritesKilledThenReread`: `OpenWrites` given up by its client and confirmed stopped; it turned out to open → the `OpenDone` rule; it did not → no `OpenDone`, `OpenedAt` cleared.
  The three CLI rows are Task 11's.
  Run `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestOpenPathLeaseConnDropped|TestClaimBlipLeavesMasterSelfOpenable|TestOpenCrash|TestOpenLeaseKilled|TestOpenWritesKilledThenReread' -race -count=1 -timeout 9m` → PASS; Step 1 command → PASS; `flock <lock> go test ./internal/agent/drivers/mysql/ -run 'TestLockForPromote|TestMarkPromoteReal|TestUnlockPromote|TestGuardExpired|TestGuardTick|TestEnsureLocked' -race -count=1 -timeout 9m` → PASS.
- [ ] **Step 4: E2E tests** in `internal/panel/e2e_5b3d_test.go` (spec 13; each needs this task's switch, so they live here):
  - opening paths: `TestE2EFakeCandidateCannotReopenMaster` (all variants: second mysqld F with B's server_uuid; `lockForPromote` for F; promote to real B: B claims, M releases, B opens; then `unlockPromote` and the deadline guard refused P400; M read-only; only B writable; F holding the claim itself; `dbpanel_repl` `RELEASE_LOCK` and `KILL` on the lease session fail, lease still held), `TestE2EMasterRestartAfterClaim`, `TestE2ENoLiftDuringPlannedPromote` (spec 13 as revised: SUPER open transaction, and `LOCK INSTANCE FOR BACKUP` taken by `dbpanel_repl` **after** `LockWrites`; `super_read_only` sampled every 100 ms never OFF until quarantine or opening; promote finishes; the quarantine `nobody` does not lift while the backup lock is held (S4) and is written after it is released), `TestE2ELeaseNameHeldByOther` (after M released the lease another session takes the name; candidate P398 naming that id), `TestE2EMixedOldMarkerRefused` (62-character marker on M: P408; a 5b-3c candidate simulated with the old parser refuses `-u`);
  - rule S (spec 13, 6.10; each needs a `-u` lock or the candidate-lock CLI flow, so they live here):
    - `TestE2EAbandonedMarkerNeverLands`: backup lock held; the S4 check skipped through a hook; the context of the CLI's `nobody` cancelled mid-GRANT. Expect: the CLI reports only after PROCESSLIST no longer shows that GRANT; after `UNLOCK INSTANCE` and a pause, no new marker and flags `1 1`.
    - `TestE2EPutBackBehindQueuedStatement` (R-D11, U-D9h on the CLI path): a hook takes the backup lock between S4 and the GRANT; a root session queues another GRANT, and an application session with SUPER sends `CREATE DATABASE` in the window. Expect: both killed before the put-back (1317 to their clients); the backup holder not killed; `1 1` without P425; after `UNLOCK INSTANCE`, no new database or marker. Variant with the agent's admin session killed through a hook: P425 in the status and P426 from the CLI (60 s shortened); a candidate started with **Ulangi** refuses (flags ON/OFF); once the admin session is back, `1 1` and P425 gone.
    - `TestE2ELateLockWritesWithLeftoverMarker` (I2): `lockForPromote` with a backup lock and a waiter ahead of `LockWrites`, the admin session killed through a hook (S3), so the promote is refused with P416. Once the blocker finishes and `LockWrites` lands (M `1 1`, marker `-u`, no lock file): panel **Buka kunci master** and `unlock-master --ya` refuse with P418a; the agent writes `nobody` within 30 s; a candidate that a fake panel tells to open with that nonce refuses throughout.
  - CLI: `TestE2EUnlockMasterRaceWithCandidate` (both hook points: between the final read and step 8, and between step 6 and the record write): `unlock-master` with `ya` refuses P414 while the candidate holds the claim; the candidate, released, reads `nobody` and cancels; the CLI run again opens M; never both writable;
  - leftover: `TestE2EOpenKeepsLeaseUntilNobody` (the agent's own `dbp-nobody` after its opening fails because a `dbpanel_repl` session holds `LOCK INSTANCE FOR BACKUP`; the lease stays held; a waiting candidate never reads it free while the marker is `-u`; after the backup lock is released `nobody` lands within 30 s and the lease is released; P418 in status meanwhile);
  - panel: `TestE2EAbortAfterClaimHasExits` (failure injected after the lease is free: P403 without the button; **Ulangi dari tahap ini** finishes; variant: `unlock-master` prints P404, `ya`, M writable, B replica), `TestE2EMasterRestartDuringLock` (MySQL M restart, and a variant with agent M restart, before the claim: `Claimed` with the cause, guard and **Buka kunci promote** do not open (P400); **Ulangi** finishes; variant `unlock-master` with `ya` opens M, B stays replica), `TestE2EClaimedPastDeadlineFinishes` (short lock timeout, failure after the lease is free, deadline passes, **Ulangi** finishes), `TestE2EUlangiAfterCapFull` (P407b, **Ulangi** prints P407b again, not P407; `unlock-master` opens M), `TestE2EForcedUnlockAgainstReconnectingHolder` (spec 13 in full: reconnecting claim holder and a backup-lock holder, candidate stopped; `--ya` exits 1 with P413 at once, naming the backup holder and the last resort, without a lift, flags `1 1` throughout; without `--ya` P413 then P417, other answers refused, `buka paksa` opens M; after the backup lock is released `nobody` within 30 s and P418 gone; during P418 `lock-master` and panel locking refused; the candidate restarted with **Ulangi** refuses (M flags OFF); variant I1: while the CLI waits for `buka paksa`, **Ulangi** for a running candidate: whichever claims first wins, never both writable).
- [ ] **Step 5: Run** (each command under the flock; split a command that exceeds 9 minutes by test name): `flock <lock> go test ./internal/panel/ -run 'TestE2EFakeCandidateCannotReopenMaster|TestE2EMasterRestartAfterClaim|TestE2ENoLiftDuringPlannedPromote|TestE2ELeaseNameHeldByOther|TestE2EMixedOldMarkerRefused' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EUnlockMasterRaceWithCandidate|TestE2EOpenKeepsLeaseUntilNobody' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EAbandonedMarkerNeverLands|TestE2EPutBackBehindQueuedStatement|TestE2ELateLockWritesWithLeftoverMarker' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EAbortAfterClaimHasExits|TestE2EMasterRestartDuringLock|TestE2EClaimedPastDeadlineFinishes|TestE2EUlangiAfterCapFull|TestE2EForcedUnlockAgainstReconnectingHolder' -count=1 -timeout 9m` → PASS; `flock <lock> go test ./internal/panel/ -run 'TestE2EMarker|TestE2EPromotePlanned$' -count=1 -timeout 9m` → PASS (updated); `flock <lock> go test -tags e2e_browser -run 'TestE2EBrowser' -timeout 20m ./internal/panel/` → PASS.
- [ ] **Step 6:** `graphify update .`; commit `feat(agent): candidate claim and lease rule take effect on the old master`.

**Checkpoint after Task 15** (controller gates incl. `make test`, `make test-e2e`).

---

## Part C (rest)

### Task 16: AG2-6: install files written whole or not at all

Spec 10 (AG2-6, M13), 13 (AG2-6). **Never weaker than today at its end:**
an untrusted or half-written staging directory is discarded and the old
files kept; no new text.

**Files:**
- Create: `internal/agent/trustfile/trustfile.go`, `internal/agent/trustfile/trustfile_test.go`
- Modify: `internal/agent/config/config.go` (`Save` `:69`, `WriteFile` `:80`), `internal/agent/pair.go` (`:402-406`), `internal/agent/localpair.go`, `internal/agent/runtime.go` (start), `A/pins.go` (`readTrustedFile` calls `trustfile.Check` instead of its own checks)
- Test: `internal/agent/config/staged_test.go` (create)

**Interfaces:**
- Produces:
  ```go
  const stagingDirName = ".pair-staging" // inside the config dir
  const stagingDoneName = "DONE"
  func WriteStaged(dir string, files map[string][]byte, cfg Config) error // write + fsync each into staging, DONE, then rename each into place with agent.yaml last, fsync dir
  func SettleStaged(dir string) (settled bool, err error)                // at start: DONE and every entry passes trustfile.Check → finish; otherwise remove the staging dir and keep the old files
  // internal/agent/trustfile (F14: one implementation, owned here):
  func Check(path string, fi os.FileInfo) error // the checks readTrustedFile applies today (root-owned, not group/other-writable, not a symlink, regular file), moved from A/pins.go, not copied
  ```
  `A/pins.go`'s `readTrustedFile` keeps its signature and behaviour and calls `trustfile.Check`; `SettleStaged` calls the same function.
- [ ] **Step 1: Write failing tests**: `TestWriteStagedCrashAtEveryPoint` (a seam fails at each write, fsync, DONE and each rename; then `SettleStaged`: the old pair or the new pair is whole, never mixed), `TestSettleStagedUntrustedDiscarded` (symlink, mode 0666, non-root owner through a uid seam), `TestSettleStagedWithoutDoneDiscarded`, `TestTrustfileCheckSameAsPins` (`internal/agent/trustfile`: each case the existing pin trust tests cover gives the same verdict). Run `go test ./internal/agent/config/ ./internal/agent/trustfile/ -run 'TestWriteStaged|TestSettleStaged|TestTrustfile' -count=1` → FAIL.
- [ ] **Step 2: Implement**; `Pair` and the local pair use `WriteStaged`; agent start calls `SettleStaged` before loading the config.
- [ ] **Step 3: Run** Step 1 command → PASS; `go test ./internal/agent/ -run 'TestPair' -count=1 -timeout 9m` → PASS; `go test ./internal/agent/drivers/mysql/ -run 'TestPins|TestReadTrusted|TestTrusted' -count=1 -timeout 9m` → PASS (pin trust unchanged); `bash scripts/install_test.sh` → PASS.
- [ ] **Step 4:** `graphify update .`; commit `fix(agent): write the pairing files whole or not at all (AG2-6)`.

### Task 17: PC2-1: token spent only with the certificate, audited (P410)

Spec 10 (PC2-1, M13), 9 (P410), 13 (PC2-1). **Never weaker than today at
its end:** a token is spent only together with the recorded certificate;
the losing request's certificate is signed but never recorded nor returned;
P410 is an audit row with no exit to name.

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
- Texts: P410.
- [ ] **Step 1: Write failing tests**: `TestPairTokenSurvivesSignFailure`, `TestPairConcurrentSameTokenOneWins` (second: 0 rows, rollback, its certificate never recorded, P410 audit row), `TestPairAuditP410EachStage`, `TestPairTxRollbackLeavesTokenUnused`. Run `go test ./internal/panel/store/ ./internal/panel/agentapi/ -run 'TestPairToken|TestPairConcurrent|TestPairAudit|TestPairTx' -count=1` → FAIL.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** Step 1 command with `-race` → PASS; whole `./internal/panel/store/` and `./internal/panel/agentapi/` once.
- [ ] **Step 4:** `graphify update .`; commit `fix(panel): spend the pairing token only with the certificate (PC2-1)`.

---

### Task 18: README, Panduan, guard test

Spec 9 (P409, "README 'Memperbaiki baris merah' dan Panduan mendapat P392
sampai P433 (tanpa P406)", with P408b when used, P418a and P425a), 5.2a
and 5.2b (the load and release rules as operator-facing sentences where
README describes **Buat replika**, **Lepas replika** and opening a new
server), 0 item 11
(a promote is refused while a backup holds the lock, as today; the agent
never lowers a locked master's read-only while it is visible), 3 and 6.4
"Kandidat yang mati" (a vanished candidate session lasts hours; `KILL` as
the exit, U2-1), 6.9 (lock-model sentence), 6.10 and P427 (do not run a
backup on a quarantined server or during a rebuild; a backup whose holder
was killed is not valid; spec 18 I-1), 11 (R-D1 … R-D12 as operator-facing
limits where README lists limits), owner decision 1 (documented limit). P397b (Task 5), P395/P396 (Task 5) and the
P416a entry (Task 14) are already written; this task checks them and does
not write them again. **Never weaker than today at its end:** docs only. If
part B stopped (part B header), only the ids reachable then are covered.

**Files:**
- Modify: `README.md` ("Pembaruan", "Memperbaiki baris merah", the promote lock model paragraph, the limits list), `W/panduan.html` (`#baris-merah`), `internal/panel/web/guide_readme_test.go`

**Interfaces:**
- Consumes: every text constant added by Tasks 2–17 (copied from code, not from this plan).
- Produces: `TestGuideCoversClaimTexts` in `guide_readme_test.go`, by the method of the existing `TestGuideCoversAllGateTexts` (F13): for each text constant of P392 … P433 (no P406; P418a and P425a included; every form of P429, P430 and P432, both of P431 and P433; P408b instead of P408 when Task 1 chose it; any id from P434 an implementer added), every `textFragments(text)` fragment is quoted in README and in the Panduan. The test checks quoting only; that each quoted exit exists and works as typed is checked by the writer in Step 2 and recorded in the report, not claimed by the test.

- [ ] **Step 1: Write `TestGuideCoversClaimTexts`** listing the text constants; run `go test ./internal/panel/web/ -run 'TestGuideCoversClaimTexts' -count=1` → FAIL.
- [ ] **Step 2: Run every command the new docs quote** (`set-role master`, `unlock-master` with and without `--ya`, `forget-replica`, the P393 SQL, the P416b fix, the `KILL <id>` and `SET GLOBAL super_read_only = ON;` of P425–P428 and P413's backup-holder form, P430's `SET PERSIST read_only = ON; SET PERSIST super_read_only = ON;` and its `persisted_globals_load` exit) on a trial mysqld in a temp dir under `flock <lock>`; for each id, record in the report the exit it names and the command output that shows the exit works.
- [ ] **Step 3: Write the docs**:
  - the P409 paragraph in "Pembaruan";
  - "Memperbaiki baris merah" entries, with their exits, for the ids of P392 … P433 not already written (no P406; P408b if chosen; P418a, P425a; every P429 and P430 form, P431, every P432 form, P433);
  - the load rule (5.2a) in one sentence where README describes **Buat replika** and opening a new server;
  - the lock-model sentence of spec 6.9 ("Kalimat model kunci … tambahan"), where README states the 5b-3c model;
  - R-D1 as a documented limit (network impersonation of the old master; emergency promote without a root step);
  - R-D11 as a documented limit (the lift window for a marker);
  - R-D12 as a documented limit (a hand-made replica locked only through `SET GLOBAL` that the panel never touched boots by its own configuration);
  - the backup notes: spec section 0 item 11, and "no backup on a quarantined or rebuilding server" (P427);
  - the vanished candidate session (hours; `KILL` as root after making sure the server is dead or its agent stopped).
- [ ] **Step 4: Run** `go test ./internal/panel/web/ -run 'TestGuide|TestReadme|TestScreensLinkToGuides' -count=1` → PASS.
- [ ] **Step 5:** commit `docs: candidate claim, root consent for former replicas, new exits`.

**Final checkpoint after Task 18** (controller gates incl. `make test`, `make test-e2e`).

---

## Self-review notes

- **Coverage of revision 16 (release rule).**
  - 5.2b, 5.4's three new rows, P432, P433, P431 for the three commands,
    R-D12 → Task 3e (split from 3d: review-gate size).
  - R226 (650 bytes) and P429's N3 and `(%s)` forms → Task 3e, applied to
    Task 3's code only where its fix round did not already.
  - 13: the table test without its restart skip, plus the `SET GLOBAL`
    variant, and `TestE2EHostileReleaseThenRestartReadOnly` → 3e.
  - Docs → Task 18.
  - The three lift and queue sites the Task 3b review found
    (`releaseForPromote`, the clone end, `clearOrphanMarkerRows`) → Task
    3c. `selfQuarantine` and `requarantine` are bounded in Task 3b's fix
    round (referenced only).
- **Coverage of revisions 13–15 (load rule).**
  - 5.1 E4 as revised and 5.2a, all of it → Task 3d, including the
    honest-flow table row by row (Step 5) and every order of re-checks 9
    and 10 (Step 4).
  - P430 (every form) and P431 (both forms) → Task 3d. The P431 job-log
    display → Task 5. Docs → Task 18.
  - P429 and R222 (the `OpenNeedsRoot` cut rule, 600 bytes, only the cause
    part) → Task 3's fix round, per the controller; spec 18 lists them
    under Task 3d, which only references them.
  - 13's 5.2a bullet and `TestE2EOpenThenLoadLocksFirst`,
    `TestE2EAppsOnlyReplicaRoutineWork`, `TestE2ECreateReplicaUnaffected`
    → Task 3d.
  - 18's Task 3 review table (O1 → 3d; I1, I3 → Task 3's fix round), the
    re-check 9 table (I-1, m-1 to m-5 → 3d; I-1's display → Task 5) and
    the re-check 10 table (I-A, n-1 to n-4 → 3d).
  - n-1 removed the `releaseHold` exception that revision 14 had. Task 3d
    follows revision 15 (stored values only), not the coordinator's
    wording "exception for held `startReplica`".
- **Coverage of revisions 9–12 (rule S).**
  - 6.10, by task:
    - `boundedExec`, S1–S3 and the S4 reader → Task 3b;
    - `liftedWrite`, S4–S6, claims 1–8, the exact exclusion list, the
      escalation, the pending put-back record, Mn-2 and Mn-4 → Task 3c;
    - claim 9 → Task 10.
  - Spec 9, by text:
    - P425, P425a, P426 (generic), P427, P428 → Task 3c;
    - P426 in `unlock-master` → Task 11;
    - P418a → agent Task 10, CLI Task 11, panel Task 13;
    - P413's backup-holder and Mn-c forms → Task 11;
    - P416c without "lama" → Task 14;
    - P398d (Mn5), already in Task 8's P398 set: copied verbatim from
      revision 12.
  - 11 R-D11 → Tasks 3c and 18.
  - 12: U-D9 as measured, U-D9h with (i)–(vii), R219 → Task 3c; U-D17 →
    Task 3b (spec 18 says Task 1, which is frozen); U-D2 hours → Task 18.
  - 13:
    - the rule S unit bullet → Tasks 3b and 3c;
    - `TestE2EQuarantineLiftBounded` → Task 3c (today's path);
    - `TestE2EPromoteRefusedDuringBackupLock` → Task 14;
    - `TestE2EAbandonedMarkerNeverLands`,
      `TestE2EPutBackBehindQueuedStatement`,
      `TestE2ELateLockWritesWithLeftoverMarker` → Task 15;
    - the revised `TestE2ENoLiftDuringPlannedPromote` and
      `TestE2EForcedUnlockAgainstReconnectingHolder` → Task 15;
    - the UD9f/UD9g flip → Task 3c (R220).
  - 15 mistake 9 → Tasks 3b and 3c.
  - 18's revision 9–12 tables: every row is mapped in the "Rule S" header
    (spec "Task 9" → 3b/3c; the "Task 10" text rows → 3c).
- **Coverage (spec revision 8).** Spec 5.1–5.7 → Tasks 2–5 (5.7 test in
  Task 3; 5.5's one row rule in Tasks 3 and 5; P397b with P397a in Task 5);
  6.1 → Tasks 7, 9 (all lock file fields), 14 (`LeaseConn`, `LeaseStart`),
  15 (`-u`, `ClaimRule`); 6.2 incl. "Aturan pembukaan kandidat" → Task 8;
  6.3 → Tasks 9, 14, 15; 6.4: the standing-file rule, "Sewa hilang" and the
  opening-order primitives → Task 9; "Tanda tertinggal" → Task 10; CLI 1–6,
  the three CLI crash rows, the CLI lease judgement with `LeaseStart` →
  Task 11; (a)–(d), the agent opening order, "Bila berkas kunci tidak bisa
  ditulis" (P423, P424) and the agent crash rows → Task 15; 6.5–6.7 → Tasks
  8–11, 13–15; 6.8 → Task 12; 6.9 (R209: P421 own exits, P422, P385
  unreachable) → Task 8; 8 (P420, `PromoteLockClaimed`) → Tasks 9, 13; 9 →
  every text id P392–P433 (with P418a, P425a) and P408b has an owning task (P406 unused); 10 →
  Tasks 6, 16, 17 (AG2-9 and AG2-12 need no work); 12 → Task 1 (stop rules
  restated in the part B header); 13: every e2e test named there is owned:
  HostileRelease (3), DetachThenPrepare (5), ListedReplicaAuthRefused (12),
  LockRefusedWhileClaimHeld and LockFailureReleasesLease (14), and in 15
  FakeCandidate, MasterRestartAfterClaim, NoLiftDuringPlannedPromote,
  LeaseNameHeldByOther, MixedOldMarker, UnlockMasterRace,
  OpenKeepsLeaseUntilNobody, AbortAfterClaim, MasterRestartDuringLock,
  ClaimedPastDeadline, UlangiAfterCapFull, ForcedUnlock; I4 → Task 11
  `TestUnlockNonMasterClaimedWritesE2` in the spec's shape; D16 exit checks:
  P393 (Task 5 Step 1, with the fallback assertion), P408/P408b (Task 1 Step
  2, used in Task 15). 18's planner table: 1 (Task 7), 2 (Task 1), 3 (Tasks
  9, 11, 15), 4 (Task 11), 5 (Tasks 3, 5), 6 (Task 8), 7 (Task 13), 8 (Task
  2), 9 (Tasks 1, 15).
- **Exits before texts (F5).** Every task header from 2 to 18, and 3b and
  3c, says why the tree is never weaker than today at its end. 3b and 3c say
  why it is strictly safer: they fix live code. Their exits (SQL as MySQL
  root, a named job stopped, **Ulangi dari tahap ini** of a rebuild job)
  exist today; 3c Step 1 checks the last one. Part B texts become reachable
  only in Task 15; their exits exist before: `unlock-master` with a
  candidate lock and the last resort (11), the 30 s retry named by P417
  (10), **Ulangi** without relock (13). Texts that name a docs section ship
  with that section (P397a/P397b in 5, P416a in 14).
- **Tests live with the code that makes them pass (F1, F2).** Retired or
  replaced on purpose: Task 7 `TestUMarkerRefusedUntilClaimRules` (Task 8);
  Task 8 `Test62CharFirstOpeningUnchanged` and the 62-character e2e runs
  (Task 15); Task 14 `TestLockFileStillWithoutClaimRule` (Task 15); existing
  `TestUnlockMaster*` candidate-lock cases (Task 11); existing
  `TestE2EMarker*`, `TestE2EPromotePlanned`, `TestUnlockPromote*`,
  `TestGuardExpired*` (Task 15). Review Focus 2 is split: the file half in
  Task 9, the no-opening half in Task 15.
  Rule S:
  - Task 1's `UD9b`, `UD9f_RealPathWithQueuedAppDDL` and
    `UD9g_RealPathWithAbandonedGrant` are flipped in Task 3c (R220);
    `UD9c` and `UD10b` measure hand-rolled statements and stay.
  - The statement-log tests that expect `LockWrites`/`OpenWrites` without
    `lock_wait_timeout` are updated in Task 3b.
  - The `A/lift_test.go` and `cli_rootsql_test.go` tests that pin today's
    put-back are updated in Task 3c.
  - Task 9's `TestEnsureLockedBoundedWait` moved to Task 3b.
  - Task 10's `TestBackupLockHolderReadsPerformanceSchema` moved to
    Task 3b.
- **Spec mistakes 15.1–15.8** each have a named test: 1 → Task 9
  `TestLeaseGuardIgnoresPromoteMu`, `TestLeaseTickFlockBusySkips`; 2 → Task 8
  `TestClaimStepOrder`, Task 15 e2e FakeCandidate; 3 → Task 2
  `TestEvidenceUnreadableCounts`, Task 3 table test; 4 → Task 8
  `TestAfterLeaseFreeTextsNoPanelUnlockPromise`, Task 15 panel e2e; 5 →
  Task 15 `TestOpenPathClaimChecksInsideFlock`; 6 → Task 15
  `TestOpenWritesOnlyOnLeaseConn` and restart e2e; 7 → Task 8
  `TestClaimReleasedOnlyAfterOpenStatement`, Task 15 race e2e; 8 → Task 11
  `TestUnlockOrderNobodyClaimOpen`.
- **One implementation, one owner (F7, F8, F9, F14).** E3/E4 rule:
  `evidenceFromMySQL` (2), used by `readEvidence` and `evidenceFromSnapshot`
  (3's Bootstrap). Nobody-first: `WriteNobodyFirst` (10), used by
  `NobodyBeforeLockCLI` (10) and the CLI (11); agent side `nobodyBeforeLock`
  (10), used by `lockPreflight` (14). Backup-lock holder: `BackupLockHolder`
  (3b), used by 3c, 10, 11 and 14. `holderAccount` (3b; moved from 7), used
  by 3c, 7–11, 14, 15. Rule S: `boundedExec` (3b) and `liftedWrite` (3c), used by
  every later statement that can queue and every later lift (9, 10, 11, 14,
  15), enforced by 3c's `TestQueueableStatementsOnlyThroughHelpers`. Lock-file writes from the CLI: `LockFlockCLI`,
  `SetOpenedAtCLI`, `SetOpenDoneCLI`, `ClearOpenedAtCLI` (9), used by 11.
  File trust: `trustfile.Check` (16), used by `A/pins.go` and
  `SettleStaged`.
- **Types across tasks.** `ReplicaEvidence`/`EvidenceKind` (2) used in 3, 4,
  11; `evidenceKindName` and `OpenNeedsRoot *string` + `OpenNeedsRootKind`
  (3) used in 5; `leaseSession`, `claimSession`, `lockFree`, `lockHolder`,
  `ownsLock`, `holderAccount` (7) used in 8–11, 14, 15; `PromoteLock`
  fields and `markClaimedLocked`, `setOpenedAtLocked`, `setOpenDoneLocked`,
  `clearOpenedAtLocked`, `finishOpening`, `settleOpening`,
  `leaseReallyGone`, `keepLeaseUntilNobody`/`leaseKeptForNobody` (9) used in
  10, 11, 15; `PromoteLockClaimed`/`PromoteLockClaimedWhy` (9) used in 13
  (`textLockKeptClaimed(master, why)`, two `%s` as P420 has);
  `PromoteMarkerLeft` (10) used in 13; `lockPreflight`, `readLeaseStart`
  (14) used in 15; `UsedNoncesAtCap` (6) used in 8.
- **Flock and races.** Every real-mysqld command runs under `flock <lock>`;
  fake-only `-run` patterns are anchored so they match no real-mysqld test
  (F10). The leftover guard is excluded from `lockForPromote`'s and CLI
  `lock-master`'s intermediate state by `promoteMu` and the flock in the
  existing order, with a test each (F11). The CLI's claim wait runs under the
  flock as the spec orders; Global Constraints say so (F4).
- **Review Focus** 1 → Task 9; 2 → Tasks 9 and 15; 3 → Task 15; 4 → Tasks
  13 and 15; 5 → Task 13; 6 → Tasks 9, 11, 15; 7 → Tasks 3b, 3c; each names its test.
- **Rule S split (plan-level).** Spec 18 gives rule S to "Task 9". It is
  built in two tasks, 3b (0.2.128) and 3c (0.2.129), right after Task 3:
  - it fixes live code;
  - it needs nothing from Tasks 4–9;
  - Task 9 plus rule S would be too large for one review gate.

  The texts spec 18 gives to Task 10 (P425, P425a, P427, P428) ship in 3c
  with the behaviour that produces them, and so does the server-page line
  spec 18 gives to Task 13. A put-back failure must be visible from the
  moment it can happen. R219–R221 are carried verbatim in 3c, in Global
  Constraints and in the part B header.
- **Plan-level choice, not in the spec:** `PromoteLockClaimedWhy` (Task 9),
  the agent-built second `%s` of P420, because the panel has no other source
  for "seperti `%s` kedua P400".
- **Load rule placement (plan-level).** Task 3d (0.2.130) runs after 3c
  and before Task 4, because it closes O1 on live code and needs only Task
  3 and Task 3b's `boundedExec`. `muatBukaMu` is handed to the snapshot
  job's goroutine because `dumpFrom`/`cloneFrom` claim E1 after the copy,
  as they do today. Moving the claim earlier would refuse the opening of a
  server whose honest load failed, which is a new refusal (R223). An opener
  meanwhile waits on its own command context. This detail is not in the
  spec; the implementer reports it if it proves wrong.
- **U-D17 owner.** Spec 18 names Task 1, which is complete. The
  measurement is added in Task 3b Step 1 as subtests of `TestClaimMeasurements`
  and rerun as gate case (iv) in Task 3c. Record only: nothing relies on it.
- **Not applied:** pre-flight F3 (Task 1's record-only subtests and the
  possibly red reinstall test): Task 1 is running and its text is frozen;
  the controller handles it.
