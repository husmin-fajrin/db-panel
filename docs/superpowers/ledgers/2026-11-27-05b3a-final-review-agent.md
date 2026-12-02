# Whole-branch review of plan 5b-3 part A — agent slice

Slice: `internal/agent/...`, `internal/proto/...`, range 8caee75..c66b1b9.
Reviewer's file. Nothing was run (no tests, no mysqld); every statement
below comes from reading.

## What I read

- **Fully:** the whole of `final-agent.diff` (4498 lines, every hunk).
- **Fully, from the tree (the diff's context was not enough):**
  `promote.go` (registration, `promote`, `lockedVerdict`, `openOwnWrites`,
  `checkResume`, `openWrites`, `restore`, `ownWritesHeld`, `verifyOldSource`,
  `recheckOldSource`, `applyRelayLog`, `finishPromote`), `promote_open.go`,
  `promote_pending.go`, `readonly.go`, `flags.go`, `promote_lock.go`
  (`lockForPromote`, `takeLock`, `unlockPromote`, `GuardTick`,
  `ensureLocked`, `guardExpired`, `keepLock`, `selfQuarantine`),
  `promote_files.go` (`WriteLock`, `WriteLockIfNone`, `ReadLock`,
  `ForgetLockHost`, `readJSON`), `peer.go`, `strict.go`, `quarantine.go`
  (`quarantine`, `newMasterRefusal`, `requarantine`), `lift.go` (`begin`,
  `finish`, `restore`), `pins.go` (`Allow`, `refusedByRole`, the refusals),
  `configure.go` (the `mysql.setReadOnly` and `mysql.configure` handlers,
  `configureMayLift`, `installClonePlugin`), `cli.go` (`mainSetRole`,
  `mainLockMaster`, `mainUnlockMaster`, `mainApprove`), `session.go`,
  `commands/registry.go` (`Dispatch`, `Track`), `monitor/changes.go`
  (`changed`).
- **Sampled:** `restart_readonly.go` (the rule and `restartReadOnlyNow` read
  fully; `optionFlagValue` and the option-file parsing only skimmed),
  `startlock.go`'s two hunks, `health.go`, `status.go`, `repoint.go`,
  `rebuild_approval.go` (outline and `approve`'s re-check only).
- **Across the seam (panel), only to check an exit an agent text names:**
  `orchestrator/promote_refuse.go:205-275`, `orchestrator/promote_view.go:270-325`,
  `monitor/status.go:168-207`, `orchestrator/promote_unlock.go:1-140`,
  `orchestrator/controls.go:56-100`, `orchestrator/promote.go:601-618`.
- **Tests:** not read, except a grep for `ReadableAt` (deferred Task 20 M2).

`graphify query` was run first, as the rules ask; its answer for the promote
path was cut at 60 of 2392 nodes and named no line the diff did not, so the
reading went from the diff.

## Strengths

- **One pair of statements for every lock and unlock** (`readonly.go:40-66`).
  `OpenWrites` stores both flags OFF and `LockWrites` both ON on every path I
  could find: `mysql.unlockPromote` (`promote_lock.go:644`), the guard's
  opening (`:909`), `mysql.setReadOnly{off}` (`configure.go:661`),
  `unlock-master` (`cli.go:1011`); `takeLock` (`promote_lock.go:280`),
  `ensureLocked` (`:797`), `lock-master` (`cli.go:903`). The quarantine, the
  start lock's `init_file`, `setReadOnly(true)` and the clone's re-persist
  store both ON with their own statements. No path takes a flag out of the
  persisted set any more.
- **Fail closed on a failed unlock.** Every caller of `OpenWrites` keeps the
  lock file on an error, so the guard's next round (5 s) locks again;
  `LockWrites` reports "locked" once `super_read_only` is ON and the callers
  never answer "not locked" while it is.
- **The write-opening statements' unknown outcome is settled, not guessed**
  (`promote_open.go`). The marker names the connection and the mysqld
  instance before the first statement leaves; an error packet is not taken
  as "nothing changed" (the flags are read); a timeout holds the job until
  the connection is gone from the process list; an agent that starts over
  such a marker runs the same settling before `mysql.status` says "no
  promote request". I walked the cases (answered and applied, answered and
  not applied, lost and applied, lost and killed, mysqld restarted, own
  connection id reused from the pool) and found no path that rolls back
  after writes opened or goes on while the statement can still land.
- **`promote_request` is counted without a gap** (`promote_pending.go`,
  `session.go:96-104`): the unit is added in the read loop, before the next
  request is read, and sessions run one at a time (`runtime.go:68`), so a
  request buffered on a dying connection is either counted before the next
  session answers a status or never dispatched. The handler adds the job's
  unit before it returns. `mysql.status` reads the count before MySQL's
  state.
- **The flag rule is applied in one direction everywhere the branch
  touched**: "still a replica / locked" needs both flags ON (`NoWrites`),
  "promoted / successor" needs `read_only` OFF (`AppsWrite`), and
  `read_only` ON with `super_read_only` OFF is treated as neither
  (`guardCandidateStep`, `listedVerdict`, `unlockCandidateRefusal`,
  `newMasterRefusal`, `oldSourceRefusal`, `verifyOldRefusal`,
  `recheckOldRefusal`, `resumeOpen`). Two old single-flag holes are closed
  by it: a listed replica with `read_only` OFF and `super_read_only` ON used
  to read as "replica" (the master could be opened beside it), and a replica
  in the middle of a lift used to read as "writable master" (a healthy
  master could quarantine itself).
- **The old master is never opened beside a candidate that holds
  transactions it lacks**: the guard (`promote_lock.go:827-840`) and
  `mysql.unlockPromote` (`:607-613`) compare the sets with `GTID_SUBTRACT`
  on the master before any flag decision, including for the
  applications-only state.
- **`notRefusal`** (`promote_lock.go:301-308`) makes "bad_params means the
  lock was not written by this request" true by construction, instead of by
  the care of whoever adds the next error.
- **`unlock-master` re-reads the role and the lock** (candidate and
  deadline) after the answer (`cli.go:999-1006`), and an empty stdin cancels
  with exit 1; `set-role` does the same for every new question.
- **`configureMayLift`** holds `promoteMu` from the check to the end of the
  lift, so `mysql.lockForPromote` cannot lock the master while the lift is
  open; the lock order (promoteMu, then the lift gate) matches the
  quarantine guard's.
- **Protocol:** the three additions are optional and comparable
  (`restart_read_only` bool, `promote_request` *bool on `MySQLStatus`, a new
  command answered `unknown_command` by an old agent — `Dispatch` checks the
  handler before the strict gate, `registry.go:176`). The lock file's
  `readable_at` and the marker's `conn_id`/`mysqld_boot` are ignored by an
  older agent (`readJSON` does not refuse unknown fields) and absent ones
  are read as before. The one agent sentence the 0.2.0 panel parses
  ("tidak dikunci untuk promosi") is unchanged.

## Issues

### Critical (must fix)

None found.

### Important (should fix)

**I-1. A rolled-back promote leaves replication stopped on every candidate
that was once a master, whenever the old master cannot be read — which in an
emergency is always — and the panel then refuses that candidate.**
`internal/agent/drivers/mysql/promote.go:546-553` (`restore`),
`:605-626` (`ownWritesHeld`), `:636-641` (`textOldUnread`).

- What is wrong. When the old master cannot be read, `ownWritesHeld` holds
  (no `START REPLICA`, text "hubungi administrator MySQL") if this server's
  `gtid_executed` contains its own `server_uuid`. That is not evidence of
  own writes: a clone or a dump load keeps the recipient's `auto.cnf`, so a
  former master rebuilt as a replica always carries its own uuid (the
  comment at `:631-632` says so). In a two-server installation that has
  switched over once, the replica is always such a server.
- Failure path. Master B dies. The operator starts an emergency promote of
  A (a former master). The run passes the three probes and
  `STOP REPLICA IO_THREAD`, then fails before writes open: an applier error
  in the relay log, the operator cancels during a long relay-log apply
  (`applyRelayLog` returns `ctx.Err()`), `STOP REPLICA` or the first
  write-opening statement fails. `restore` → B unreachable → own uuid
  present → hold. Before this branch `restore` ran `START REPLICA`, the
  receiver went back to "Connecting", and a new emergency promote worked.
  Now the receiver stays stopped; with `Last_IO_Errno` still set (or the
  applier stopped) the panel's status is "Berhenti" / "Berhenti (di luar
  panel)" (`panel/monitor/status.go:189-197`), the candidate is not
  eligible (`promote_view.go:309-312`), and both a new promote and "Ulangi"
  are refused for both modes (`promote_refuse.go:241`). The text says an
  administrator checks "begitu master lama bisa dibaca"; in an emergency it
  may never be readable, and it forbids the one button that would make the
  candidate eligible again ("Jangan jalankan replikasi kembali sendiri").
- What I checked and what I did not. The hold itself and the agent-level
  rerun are pinned by `TestPromoteRerunFromHoldWithOldMasterUnreadable`
  (`readonly_rule_test.go:668-696`: receiver not started, a second
  `mysql.promote` finishes), so the agent would accept the retry; it is the
  panel that never sends it. Not checked on a real mysqld: that
  `Last_IO_Errno` survives `STOP REPLICA IO_THREAD` (MySQL documents it as
  cleared by START or RESET, not by STOP). If it were cleared, a hold taken
  before the full `STOP REPLICA` with the applier still running would read
  "Terputus" and stay eligible; a hold after the full stop, or after an
  applier error, is not eligible either way.
- Why it matters. The spec's table "Yang dikerjakan operator lebih dari
  sekarang" gives the exit for this state as row 3: a new emergency promote.
  That exit does not exist here, and "contact a MySQL administrator" is a
  new step in the outage path that the table does not list (the plan's
  fourth anti-goal). The same false positive hits a planned promote whose
  old master becomes unreadable at step 4, although that very run proved
  `own == ""` seconds earlier (`lockedVerdict`, `pre`) and the server stayed
  read-only for every account since.
- The run itself cannot have created own writes: `restore` is only reached
  while the server was both-ON for the whole run (or the settling read it
  read-only). So restarting what was running before the run adds no risk
  that was not there a minute earlier.
- How to fix (agent only, no panel change): keep the precise check when the
  old master is readable. When it is not, hold only if this run found
  replication already stopped (the case R40(c) is about: an earlier run
  stopped it and may have opened writes); if the receiver or applier was
  running when `openWrites` read `currentStatus` (`:532`), or `pre` proved
  `own == ""`, put replication back as before. Then `textOldUnread` is
  reached only in the state it describes.
- With it, deferred O1: `restore` returns `held (cause)`, so the operator
  reads "replikasi tidak dijalankan kembali … (… replika ini dibiarkan
  seperti semula. Gunakan promote terencana …)" in one message
  (`:552` with `oldMasterAlive`, `:734-739`). The second half is false in
  that state and names an exit the old master's agent refuses (no Binlog
  Dump thread from a stopped candidate, `promote_lock.go:194-201`). Other
  causes carry "ulangi promote" the same way. Keep the cause in the job log
  (it is logged already) and put only a short cause without advice in the
  returned text. `done` at `:607` also says "catatan promote dibiarkan" when
  the run wrote no marker (every hold before `writeOpeningConn`).

**I-2. `mysql.unlockPromote`'s refusals promise that the master opens by
itself "about two minutes" / "at the next check" after the replica is locked
fully; before the lock's deadline, and after an agent restart, it does not.**
`internal/agent/drivers/mysql/promote_lock.go:664-666`
(`unlockCandidateRefusal`) and `:638-640` (listed replicas).

- What is wrong. The guard does nothing before the deadline
  (`GuardTick`, `:774`: `now.Before(l.Deadline)` returns), and nothing ever
  when the agent restarted since the lock (`guardExpired`, `:814-818`: no
  credential, lock kept). The sentences are true only in the guard's own
  kept reason (`:861-862`, `:898-899`), which is written past the deadline.
- Failure path. A planned promote fails or is canceled a minute after the
  lock (the panel asks for 1800 s). The operator presses "Buka kunci
  promote"; the candidate reads `read_only` ON, `super_read_only` OFF (a
  lift was open, or an agent died in one). The refusal says: lock the
  candidate fully, then press again or retry, "tanpa keduanya master ini
  membuka kuncinya sendiri sekitar dua menit sesudah kandidat terkunci
  penuh". The operator presses "Kunci kembali" and waits. The master stays
  read-only for up to about 30 minutes, or for good if the master's agent
  was restarted meanwhile.
- Why it matters. An operator text that is false in the state that usually
  reaches it, on a master applications cannot write to. The panel's own T17
  says "Pada tenggat kunci agent master membukanya sendiri", so the two
  texts also contradict each other.
- The same sentence names "ulangi promote ke kandidat itu" (deferred, Task
  24). I checked both states: for a promote not sent the panel answers
  T12b, which points at "Buka kunci promote"; for a sent one "Buka kunci
  promote" answers P1, which points at "Ulangi dari tahap ini". So one of
  the two named buttons works in each state and the other redirects to it;
  no one is stuck by that half.
- How to fix: in the two `unlockPromote` texts say when it is true, with the
  lock's own deadline (`l.Deadline` is in hand): "sesudah tenggat kunci
  (<waktu>) … bila agent master tidak dimulai ulang sejak kunci dipasang",
  and drop "atau ulangi promote ke kandidat itu" in the same edit.

### Minor

**M-1. The lift decides "was read-only" on `super_read_only` alone** —
`internal/agent/drivers/mysql/lift.go:287-293`, `:451-467` (not touched by
the branch; the rule in `flags.go:11-18` now applies to it). On a server
with `read_only` OFF and `super_read_only` ON (writable for every account;
`restart_readonly.go:39-41` says a start produces it) a lift records
"super was on", and its put-back `SET GLOBAL super_read_only = ON` turns
`read_only` ON too: a master that took writes is read-only after an account
was created on it, with no lock file. Reaching the mix needs a promoted
replica whose second write-opening statement was not stored and a restart,
so it is rare; "Buka kunci master" opens it. Fix: read both flags in `begin`
and treat `AppsWrite` as nothing to lift and nothing to put back. Related:
`promote`'s resume on both-OFF (`promote.go:259-279`) never sends the second
statement again, which is how the stored `super_read_only` stays missing;
sending `openSuper` there too would cost one idempotent statement.

**M-2. `restart_read_only` is not a change the agent reports at once** —
`internal/agent/monitor/changes.go:30-52`. `changed()` lists every other
field; the new one is missing, and the flags are OFF/OFF before and after
"Perbaiki pengaturan tersimpan". So the warning appears, and after the
repair disappears, only with the next summary (120 s by default, up to an
hour when the panel sets a longer interval). An operator who pressed the
repair and still sees T20 presses again. One line:
`prev.RestartReadOnly != cur.RestartReadOnly`. (Panel reviewers: unless the
panel asks for a fresh snapshot after the repair.)

**M-3. `unlock-master` opens without the question, and without a word,
when the lock file cannot be read** — `internal/agent/cli.go:959-1018`
(the question is at `:979`, `lerr == nil` only). On a pinned master with an
unreadable lock file the command goes straight to `OpenWrites` and
`ClearLock`. `ReadLock`'s own error text warns before sending root there,
but only for a file that parses and is invalid; a JSON error, a file too
large or not trusted says nothing. A lock that cannot be read may be a
candidate's: ask with a line saying so (as `set-role` does for unreadable
pins since R46).

**M-4. `takeLock` clears the lock file after a first lock statement whose
outcome is unknown** — `internal/agent/drivers/mysql/promote_lock.go:280-287`.
`LockWrites` returns `locked == false` for a timeout or lost connection
too; the statement may have been applied (and persisted). The file is
removed, so the master can be read-only with no lock and nothing automatic
opens it, against the comment at `:268-271`. The panel's T10b then names
"Buka kunci master", which works, so an exit exists. The branch settles
exactly this kind of outcome for the write-opening statements; here a read
of the flags after the error (keep the file unless both read OFF) would do.
Pre-existing in kind.

**M-5. `lockForPromote` replaces a lock written during its reads** —
`promote_lock.go:274` (`WriteLock`, "replacing any"; deferred O6). The reads
between `ReadLock` (`:183`) and the write take up to 60 s. A
`dbpanel agent lock-master` run in that window writes its lock with
`WriteLockIfNone`, and `takeLock` then overwrites it with a candidate's
lock, which the guard lifts at its deadline: root was told the master stays
locked until `unlock-master`. `WriteLockIfNone` in `takeLock` closes it.

**M-6. `unlock-master` and the guard can cross** — `cli.go:1011-1015`. The
guard reads the lock file, then MySQL's flags; if `unlock-master` opens
MySQL between the two and removes the file, the guard still locks
(`ensureLocked`), and the command has printed C7 ("bisa ditulis lagi") over
a master that is read-only with no lock file. The window is the guard's
connect time once per 5 s. Pre-existing; "Buka kunci master" opens it. A
re-read of the lock file in `ensureLocked` right before `LockWrites` would
close it.

**M-7. Texts that are imprecise in a state that reaches them** (for the
owner's text list where they are spec texts):
- `divergedText` (`flags.go:92-104`) is called with a local failure as
  `unread` (`promote.go:611`, `:620`) and then says "master lama … tidak
  bisa dibaca (bandingkan set GTID: …)" although the old master answered
  and this server's own MySQL failed.
- `errConfigureLocked` (`configure.go:213-214`) says "dikunci untuk promote"
  and "sesudah promote selesai" also for a `lock-master` lock.
- A1 (`pins.go:193-194`) gives "karena bisa membuang atau menimpa data
  master" as the reason for every role refusal on a master, including
  `mysql.setReadOnly{on}`, `mysql.promote`, `mysql.leftover` and
  `mysql.salvage`, which discard nothing. Spec text; the second sentence is
  the one that matters.
- C2 (`cli.go:365`) is shown for replica → quarantined and unassigned →
  quarantined too, and its "Untuk membatalkan: set-role master, lalu
  unlock-master" would then make a writable master of a server that never
  was one (replication is not stopped by either command). Spec text.
- `LockWrites`' comment (`readonly.go:49-55`) says a failed second statement
  leaves the server locked "also after a restart"; with an older stored
  `read_only=OFF` that depends on the order the two were stored in, which
  `restart_readonly.go:42-45` says cannot be seen. The guard would lock
  again within a round; it does not send the second statement again while
  the flags read ON/ON.

**M-8. `promote()` relies on `lockedVerdict` never returning "go on" for
the applications-only state** — `promote.go:243-290`. With
`step == openRefuse`, a `(false, _, nil)` answer would fall through both
branches into `finishPromote` (RESET REPLICA ALL, pin master) on a server
that is not writable. I enumerated `lockedVerdict` (`:364-411`) and it
cannot return that today; one explicit refusal for `openRefuse` after the
call would keep a later edit of the table from reaching it.

**M-9. Cost of the restart check** — `restart_readonly.go:124`,
`:131-162`. Every healthy pinned master runs `mysqld --print-defaults`
twice a minute for as long as the agent runs. Harmless, but the option
files change rarely; a longer TTL would do.

## Triage of the deferred list (agent slice)

Task 20a
- **M1 (WEIGH FIRST): can wait.** The verified planned path has had the
  same property since before the branch: it opens on any old master it is
  pinned to that reads read-only and that it has caught up with, whoever
  locked it or quarantined it. "Master in fact" adds no way to two masters
  that the verified path does not have. The lock-margin check it skips is
  not needed there: it opens within seconds of the read, a new agent on the
  old master never opens beside a candidate holding own transactions, and
  an old (0.2.0) guard needs two read-only reads 60 s apart, so the only
  overlap is the milliseconds between that guard's last read and its unlock
  (R41 ruled the same). Tying the candidate's opening to this promote's
  lock needs the two-sided protocol of R45(1): part B.
- M3: can wait. `unlockPromote` shows the cause when asked; one kept event
  for a comparison that keeps failing is small.
- M5: can wait. The panel requires GTIDs.
- M-A: can wait. The second half (opened as master in fact with no channel)
  is the wanted end of a promote that failed after RESET REPLICA ALL; the
  first half is a text.
- M-C: panel file, not this slice.
- **WEIGH FIRST (controller), first question** — failed, not past the
  point, candidate holds own transactions: on the agent every such state is
  consistent (caught up and old master locked → opened; otherwise refused
  untouched, and the old master's guard and unlock keep the lock). It is
  the true-divergence state; the root command is R42's exit. Owner, with
  R42. **Second question** — emergency past the point, old master back and
  quarantined under the candidate, candidate back to both-ON: I traced it.
  The rerun is refused by `verifyOldSource` (`promote.go:680`) before
  anything changes (there is no rollback on that path; a rollback happens
  only if the old master first answers at step 4). The text then names two
  exits that do not work in that state: "Gunakan promote terencana" (the
  old master is quarantined, so `mysql.lockForPromote` is refused) and
  `unlock-master` on the old master (refused on a quarantined server). No
  server takes writes and no button finishes it. It needs both write-opening
  statements to change the running value without storing it, then a MySQL
  restart: a double fault. **Can wait**, but it belongs in the risk
  inventory by name, because it is a promotion that cannot be finished.
- OWNER (R42): owner's decision; nothing to add from the code.

From Task 20a round 4
- **Unlock refusal cut at 300 characters (WEIGH FIRST): can wait.** An exit
  is visible in every state: with the candidate both-ON the panel's own
  tail names the root command; with it applications-only the panel says to
  lock the candidate first, after which the first case applies. What can be
  cut is the agent's condition "sesudah memastikan transaksi kandidat itu
  tidak diperlukan"; the first sentence ("memuat transaksi yang tidak ada
  di master ini … kedua server bisa berisi data yang berbeda") fits in 300
  characters for one or two GTID intervals, not for a long set. Cheap
  hardening on the agent: put the GTID set last in `candidateOwnHead`.
- Guard's kept reason not shown: panel, can wait.
- No GTID comparison for listed replicas: decided (R45 item 3).
- Cause in brackets after the hold: **fix before merge, with I-1**.
- Only the administrator named after the hold in an emergency: **fix
  before merge — this is I-1**; the agent-side fix removes the question put
  to part B.
- Withdrawn renewal: nothing to do.

From Task 20a re-review 4
- **O1 (WEIGH FIRST): fix before merge**, in the same change as I-1.
- O5: can wait (two words in a state that needs a corrupt lock file).
- O6: can wait; M-5 above gives the failure path and the one-call fix.
- Hold test checks only the start of the text: can wait; extend it when
  I-1 changes the text.

From Task 19
- M1, M2: can wait (a wrong warning is cleared by its repair; M2 is the
  owner's text). M-1 above is the behaviour behind M2's state.
- M3, M4: can wait (tests).
- Not verified (other MySQL versions, the repair dialog in a browser):
  still not verified by me.
- **Promote-lock refusal that names `unlock-master` (WEIGH FIRST,
  `pins.go:218-222`): fix before merge.** An honest panel does not send
  `mysql.setReadOnly{off}` while the promote job runs (`refuseBusy`), so
  the text is seen after a failed promote that left its lock. There the
  right exit is "Buka kunci promote" (not sent) or "Ulangi dari tahap ini"
  (sent); the agent's sentence names the one command that skips every
  check, with no condition, in every locked state, where the spec allows a
  root command as the exit in one state only. C9 now asks, which is why
  this is not graded higher. One sentence: for a candidate's lock point at
  the promote job in the panel; keep `unlock-master` for a `lock-master`
  lock (the function has `l.Candidate`).

From Task 20
- **M1 (WEIGH FIRST): can wait.** The lock file is written by the agent
  alone, atomically, root-owned; the wrapped `ReadLock` error names
  `unlock-master` when the file parses and is invalid. "supaya server tetap
  tidak bisa ditulis" is false only on a writable master with a corrupt
  file, where refusing the lift is still the safe answer. Reword with M-3.
- **M2 (WEIGH FIRST): can wait.** I confirmed the gap (no test reads the
  lock file `mysql.lockForPromote` wrote for `ReadableAt`) and confirmed
  the wiring by reading at c66b1b9: `takeLock` passes `ReadableAt` to
  `writeLock` (`promote_lock.go:274`) and `writeLockFile` stores it
  (`promote_files.go:276-282`). There is no defect today; the test is ten
  lines in an existing lock test and should be the first thing part B adds,
  because nothing else pins R-202 to production code.
- M3, M4: can wait.
- `selfQuarantine(ctx, writable, "")`: can wait; the lock now holds the
  address (`l.ReadableAt[writable]`), so passing it is one argument.
- R45 items 3 and 1: decided / part B.

From Task 21
- **Minor-1 (WEIGH FIRST): closed by R46(b), can wait.** If the filter
  read fails with a server error, `cliMySQLFollows` answers true and the
  question is asked (`cli.go:428-431`); if it returns no rows, the status
  row from `SHOW REPLICA STATUS` is still returned and the question is
  asked. Only a timeout or a driver error skips it, which is the spec's
  "MySQL yang tidak menjawab tidak menahan perintah".
- Minor-2, 3, 4, Minor-B: can wait. Minor-A: README, not this slice.

From Task 22
- M-2: can wait. The runner runs one job at a time; the worst case is one
  more `approve`, never a permission kept.
- M-3: can wait (the code's comment states the rule it follows).
- M-1, M-4, M-5 and the re-review item: panel or owner.

From Task 24
- **Unlock refusal "atau ulangi promote ke kandidat itu" (WEIGH FIRST):
  the retry half alone can wait** (each state has one working button and
  the other redirects to it); **the sentence is fixed before merge all the
  same, because its other half is I-2.**
- B1, N-5, N-6, M-9: owner's text list or the docs slice.
- **Owner's list, "Ulangi" after the root exit (WEIGH FIRST): can wait,
  owner.** On the agent the resume is bounded by the marker's age (one
  hour, `promote.go:489`); within it a candidate that boots writable is
  finished without reading the old master. A guard there has no good
  answer (refusing leaves a writable candidate half promoted), so it is a
  design item, as the list says.

## Declined to judge

- A `SET PERSIST read_only = OFF` that stalls on the candidate longer than
  the lock margin (10-minute read timeout against a 2-minute margin), so
  the old master's guard opens first: pre-existing, and on the risk list as
  R45 item 1.
- A compromised panel that locks the master and sends `mysql.unlockPromote`
  just before the candidate opens, or promotes a replica whose old master
  is quarantined under another server: pre-existing trust gap of the
  verified path (same as deferred M1), part B.
- `mysql.setReadOnly{off}` reads the lock file and then opens outside
  `promoteMu`, so it can cross a `mysql.lockForPromote`: pre-existing; the
  guard locks again within a round and the candidate's step 4 reads the old
  master again.
- A listed replica that is writable but holds no transaction of this
  master's uuid (a master that never wrote) reads as "not a successor":
  pre-existing rule, unchanged by the branch.
- `lock-master` on a replica leaves a lock file that locks the server again
  once it is promoted: root's own action, pre-existing.
- An emergency rerun refused with "replikasi tidak dikonfigurasi" after an
  earlier run reached RESET REPLICA ALL and a restart brought read-only
  back: pre-existing check, double fault.
- `settleOpenOnce` killing a connection of the agent's own account when
  mysqld restarted and the instance start could not be read (boot 0): needs
  the status read to fail on both sides.
- `information_schema.PROCESSLIST` on MySQL 8.4/9.x: not run by anyone.
- The replication credential offered to every address a recorded name
  resolves to (Task 20 M4's second half): pre-existing for reads by name.
- `mysql.configure` holding `promoteMu` while INSTALL PLUGIN runs (guard
  rounds are skipped, a lock request waits): bounded by the request
  timeout, and no promote lock stands then.
- Whether the panel treats `lockForPromote`'s "sudah dikunci" (bad_params,
  a lock stands) as "never locked": panel slice (`lockRefused`,
  `orchestrator/promote.go:608`); the agent's comment at
  `promote_lock.go:250-256` is true only for this request's lock.
- Whether "Kunci kembali" is offered in every state the agent's texts send
  the operator to it: I saw the alert that offers it and
  `controllableReplica`'s conditions, not every page.
- README, guides and panel texts.

## Assessment

**Ready to merge? With fixes.** The lock, unlock and write-opening paths are
sound: I found no path that opens two servers for writes or rolls back over
a candidate's own transactions, and every lock stores ON/ON and every unlock
OFF/OFF. Two things should change first: the rollback's hold (I-1) turns a
retriable emergency failure into a state the panel cannot leave for any
candidate that was once a master, and three agent sentences (I-2, O1 and the
promote-lock refusal) say something false or point at the check-skipping
root command in the state where the operator reads them.
